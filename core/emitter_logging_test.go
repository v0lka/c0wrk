package core

import (
	"bytes"
	"log/slog"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// spyEmitter records all method calls for assertion.
type spyEmitter struct {
	calls []spyCall
}

type spyCall struct {
	method string
	args   []any
}

func (s *spyEmitter) record(method string, args ...any) {
	s.calls = append(s.calls, spyCall{method: method, args: args})
}

func (s *spyEmitter) StepStart(n int)                      { s.record("StepStart", n) }
func (s *spyEmitter) Thought(n int, c, r string)           { s.record("Thought", n, c, r) }
func (s *spyEmitter) ToolCall(n, ci int, t, a, src string) { s.record("ToolCall", n, ci, t, a, src) }
func (s *spyEmitter) ToolResult(n, ci, l int, p string, e bool) {
	s.record("ToolResult", n, ci, l, p, e)
}
func (s *spyEmitter) StepComplete(n int, d time.Duration) { s.record("StepComplete", n, d) }
func (s *spyEmitter) SubAgentLaunch(id, desc, model string) {
	s.record("SubAgentLaunch", id, desc, model)
}
func (s *spyEmitter) SubAgentComplete(id string, ok bool, d time.Duration, errMsg string) {
	s.record("SubAgentComplete", id, ok, d, errMsg)
}
func (s *spyEmitter) SubAgentPaused(id string, d time.Duration) {
	s.record("SubAgentPaused", id, d)
}
func (s *spyEmitter) AssistantChunk(c string)             { s.record("AssistantChunk", c) }
func (s *spyEmitter) AssistantDone(c string, in, out int) { s.record("AssistantDone", c, in, out) }
func (s *spyEmitter) ContextFill(p float64, u, m int, st, id string) {
	s.record("ContextFill", p, u, m, st, id)
}
func (s *spyEmitter) ContextCompaction(before, after float64, id string) {
	s.record("ContextCompaction", before, after, id)
}
func (s *spyEmitter) Finishing(n int, summary string) { s.record("Finishing", n, summary) }
func (s *spyEmitter) ExecutorDiagnostic(n int, e string, d map[string]any) {
	s.record("ExecutorDiagnostic", n, e, d)
}
func (s *spyEmitter) Routing(m, d, c string) { s.record("Routing", m, d, c) }
func (s *spyEmitter) PlanGenerated(n int, steps []conductor.PlanStepEvent) {
	s.record("PlanGenerated", n, steps)
}
func (s *spyEmitter) PlanStepStart(id, desc, summary, model string) {
	s.record("PlanStepStart", id, desc, summary, model)
}
func (s *spyEmitter) PlanStepComplete(id string, ok bool, d time.Duration, errMsg string) {
	s.record("PlanStepComplete", id, ok, d, errMsg)
}
func (s *spyEmitter) PlanStepPaused(id string, d time.Duration, errMsg string) {
	s.record("PlanStepPaused", id, d, errMsg)
}
func (s *spyEmitter) Reflection(r *conductor.Reflection, a, m int) {
	s.record("Reflection", r, a, m)
}
func (s *spyEmitter) Retry(a, m int)                             { s.record("Retry", a, m) }
func (s *spyEmitter) StepRetry(id string, a, m int)              { s.record("StepRetry", id, a, m) }
func (s *spyEmitter) Service(c string)                           { s.record("Service", c) }
func (s *spyEmitter) ServiceWithMeta(c string, m map[string]any) { s.record("ServiceWithMeta", c, m) }
func (s *spyEmitter) GoalStatus(m map[string]any)                { s.record("GoalStatus", m) }
func (s *spyEmitter) GoalVerdict(m map[string]any)               { s.record("GoalVerdict", m) }
func (s *spyEmitter) GoalProgress(m map[string]any)              { s.record("GoalProgress", m) }
func (s *spyEmitter) GoalPhase(m map[string]any)                 { s.record("GoalPhase", m) }
func (s *spyEmitter) E2SState(m map[string]any)                  { s.record("E2SState", m) }
func (s *spyEmitter) ReplanFailed(e error)                       { s.record("ReplanFailed", e) }
func (s *spyEmitter) SkillsActivated(skills []string)            { s.record("SkillsActivated", skills) }
func (s *spyEmitter) MCPServersActivated(servers []string)       { s.record("MCPServersActivated", servers) }
func (s *spyEmitter) EmitSessionTokens(totalIn, totalOut int, model, family string) {
	s.record("EmitSessionTokens", totalIn, totalOut, model, family)
}
func (s *spyEmitter) EmitSessionTokensWithStats(totalIn, totalOut int, model, family string, stats SessionTokenCallStats) {
	s.record("EmitSessionTokensWithStats", totalIn, totalOut, model, family, stats)
}
func (s *spyEmitter) StepTodoUpdate(stepID string, items []agent.TodoItem) {
	s.record("StepTodoUpdate", stepID, items)
}
func (s *spyEmitter) MemoryRead(stepNum int, content string) {
	s.record("MemoryRead", stepNum, content)
}

// SetDisplayContextWindow records the call so tests can assert the orchestrator
// injected the model's advertised context window.
func (s *spyEmitter) SetDisplayContextWindow(window int) {
	s.record("SetDisplayContextWindow", window)
}

// SetLastModel records the call so tests can assert the orchestrator
// synchronized the emitter's cached model on a per-request override.
func (s *spyEmitter) SetLastModel(model, family string) {
	s.record("SetLastModel", model, family)
}

// scopableSpyEmitter extends spyEmitter with scoping support.
type scopableSpyEmitter struct {
	spyEmitter
}

func (s *scopableSpyEmitter) WithPlanStepID(id string) Emitter {
	return &scopableSpyEmitter{spyEmitter: spyEmitter{}}
}

func (s *scopableSpyEmitter) SetCurrentStepID(id string) {
	s.record("SetCurrentStepID", id)
}

var _ Emitter = (*spyEmitter)(nil)
var _ Emitter = (*scopableSpyEmitter)(nil)
var _ PlanStepScopable = (*scopableSpyEmitter)(nil)
var _ CurrentStepScopable = (*scopableSpyEmitter)(nil)
var _ DisplayContextWindowSetter = (*spyEmitter)(nil)
var _ LastModelSetter = (*spyEmitter)(nil)

func TestNewLoggingEmitter_NilLogger_ReturnsInner(t *testing.T) {
	inner := &spyEmitter{}
	got := NewLoggingEmitter(inner, nil)
	if got != inner {
		t.Fatal("expected NewLoggingEmitter with nil logger to return inner unchanged")
	}
}

func TestLoggingEmitter_DelegatesToInner(t *testing.T) {
	dur := 42 * time.Millisecond
	meta := map[string]any{"k": "v"}
	details := map[string]any{"d": 1}
	steps := []conductor.PlanStepEvent{{ID: "s1"}}

	tests := []struct {
		name   string
		invoke func(e Emitter)
		want   string
	}{
		{"StepStart", func(e Emitter) { e.StepStart(1) }, "StepStart"},
		{"Thought", func(e Emitter) { e.Thought(1, "c", "r") }, "Thought"},
		{"ToolCall", func(e Emitter) { e.ToolCall(1, 0, "bash", "ls", "core") }, "ToolCall"},
		{"ToolResult", func(e Emitter) { e.ToolResult(1, 0, 100, "ok", false) }, "ToolResult"},
		{"StepComplete", func(e Emitter) { e.StepComplete(1, dur) }, "StepComplete"},
		{"SubAgentLaunch", func(e Emitter) { e.SubAgentLaunch("s1", "desc", "m") }, "SubAgentLaunch"},
		{"SubAgentComplete", func(e Emitter) { e.SubAgentComplete("s1", true, dur, "") }, "SubAgentComplete"},
		{"SubAgentPaused", func(e Emitter) { e.SubAgentPaused("s1", dur) }, "SubAgentPaused"},
		{"AssistantChunk", func(e Emitter) { e.AssistantChunk("hi") }, "AssistantChunk"},
		{"AssistantDone", func(e Emitter) { e.AssistantDone("hi", 10, 20) }, "AssistantDone"},
		{"ContextFill", func(e Emitter) { e.ContextFill(0.5, 500, 1000, "ok", "s1") }, "ContextFill"},
		{"ContextCompaction", func(e Emitter) { e.ContextCompaction(85.0, 30.0, "s1") }, "ContextCompaction"},
		{"ExecutorDiagnostic", func(e Emitter) { e.ExecutorDiagnostic(1, "nudge", details) }, "ExecutorDiagnostic"},
		{"Finishing", func(e Emitter) { e.Finishing(1, "done") }, "Finishing"},
		{"Routing", func(e Emitter) { e.Routing("plan", "code", "3") }, "Routing"},
		{"PlanGenerated", func(e Emitter) { e.PlanGenerated(1, steps) }, "PlanGenerated"},
		{"PlanStepStart", func(e Emitter) { e.PlanStepStart("s1", "do it", "summary", "") }, "PlanStepStart"},
		{"PlanStepComplete", func(e Emitter) { e.PlanStepComplete("s1", true, dur, "") }, "PlanStepComplete"},
		{"PlanStepPaused", func(e Emitter) { e.PlanStepPaused("s1", dur, "") }, "PlanStepPaused"},
		{"Reflection", func(e Emitter) { e.Reflection(&conductor.Reflection{Summary: "sum"}, 1, 3) }, "Reflection"},
		{"Retry", func(e Emitter) { e.Retry(1, 3) }, "Retry"},
		{"StepRetry", func(e Emitter) { e.StepRetry("s1", 1, 3) }, "StepRetry"},
		{"Service", func(e Emitter) { e.Service("msg") }, "Service"},
		{"ServiceWithMeta", func(e Emitter) { e.ServiceWithMeta("msg", meta) }, "ServiceWithMeta"},
		{"ReplanFailed", func(e Emitter) { e.ReplanFailed(nil) }, "ReplanFailed"},
		{"SkillsActivated", func(e Emitter) { e.SkillsActivated([]string{"pdf"}) }, "SkillsActivated"},
		{"MCPServersActivated", func(e Emitter) { e.MCPServersActivated([]string{"github"}) }, "MCPServersActivated"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spy := &spyEmitter{}
			logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
			le := NewLoggingEmitter(spy, logger)

			tt.invoke(le)

			if len(spy.calls) != 1 {
				t.Fatalf("expected 1 call to inner, got %d", len(spy.calls))
			}
			if spy.calls[0].method != tt.want {
				t.Errorf("expected method %q, got %q", tt.want, spy.calls[0].method)
			}
		})
	}
}

func TestLoggingEmitter_SubAgentComplete_BoundsErrMsgPreview(t *testing.T) {
	spy := &spyEmitter{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(spy, logger)

	// errMsg can be raw model prose / file-derived content (the SDK falls back
	// to result.Output) — it must never reach the persisted log unbounded.
	reason := strings.Repeat("secret-bearing prose ", 200) // 4200 bytes

	le.SubAgentComplete("step_1", false, time.Second, reason)

	logged := buf.String()
	if strings.Contains(logged, reason) {
		t.Fatal("expected full errMsg NOT to be logged verbatim")
	}
	if want := "errMsgLen=" + strconv.Itoa(len(reason)); !strings.Contains(logged, want) {
		t.Errorf("expected %s in log output; got: %s", want, logged)
	}
	if !strings.Contains(logged, "…") {
		t.Errorf("expected truncated errMsgPreview with ellipsis marker in log output; got: %s", logged)
	}
	// The inner emitter still receives the untruncated reason.
	if len(spy.calls) != 1 || spy.calls[0].method != "SubAgentComplete" {
		t.Fatalf("expected 1 SubAgentComplete call to inner, got %d", len(spy.calls))
	}
	if got, ok := spy.calls[0].args[3].(string); !ok || got != reason {
		t.Errorf("expected inner to receive full errMsg, got %v", spy.calls[0].args[3])
	}
}

func TestLoggingEmitter_EmitSessionTokens_ForwardsToInner(t *testing.T) {
	spy := &spyEmitter{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(spy, logger)

	// The type assertion used in builder.go must succeed on the logging wrapper.
	type tokenEmitter interface {
		EmitSessionTokens(totalIn, totalOut int, model, family string)
	}
	te, ok := le.(tokenEmitter)
	if !ok {
		t.Fatal("expected loggingEmitter to satisfy EmitSessionTokens interface")
	}
	te.EmitSessionTokens(100, 50, "gpt-4o", "openai")

	if len(spy.calls) != 1 {
		t.Fatalf("expected 1 call to inner, got %d", len(spy.calls))
	}
	if spy.calls[0].method != "EmitSessionTokens" {
		t.Errorf("expected method EmitSessionTokens, got %q", spy.calls[0].method)
	}
}

// legacyTokenInner is an Emitter that supports ONLY the plain session-token
// seam — the shape every emitter had before the throughput seam existed. It
// exists to pin the degraded forwarding path.
type legacyTokenInner struct {
	*noopEmitter
	plainCalls int
	lastIn     int
	lastOut    int
}

func (l *legacyTokenInner) EmitSessionTokens(totalIn, totalOut int, _, _ string) {
	l.plainCalls++
	l.lastIn = totalIn
	l.lastOut = totalOut
}

func TestLoggingEmitter_EmitSessionTokensWithStats_ForwardsToInner(t *testing.T) {
	spy := &spyEmitter{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(spy, logger)

	// The type assertion used in builder.go must succeed on the logging wrapper.
	te, ok := le.(SessionTokenThroughputEmitter)
	if !ok {
		t.Fatal("expected loggingEmitter to satisfy SessionTokenThroughputEmitter")
	}
	stats := SessionTokenCallStats{
		MedianOutputTokPerSec:  37.5,
		TokSSamples:            4,
		MedianCallMillis:       910.5,
		MeanCallMillis:         980.25,
		MaxCallMillis:          1200,
		CallCount:              7,
		CachedInputTokensTotal: 5400,
		CacheHitPercent:        62.5,
	}
	te.EmitSessionTokensWithStats(100, 50, "gpt-4o", "openai", stats)

	if len(spy.calls) != 1 {
		t.Fatalf("expected 1 call to inner, got %d", len(spy.calls))
	}
	call := spy.calls[0]
	if call.method != "EmitSessionTokensWithStats" {
		t.Fatalf("expected method EmitSessionTokensWithStats, got %q", call.method)
	}
	wantArgs := []any{100, 50, "gpt-4o", "openai", stats}
	if len(call.args) != len(wantArgs) {
		t.Fatalf("expected %d args, got %d (%v)", len(wantArgs), len(call.args), call.args)
	}
	for i, want := range wantArgs {
		if call.args[i] != want {
			t.Errorf("arg %d = %v, want %v", i, call.args[i], want)
		}
	}
}

func TestLoggingEmitter_EmitSessionTokensWithStats_FallsBackToPlain(t *testing.T) {
	inner := &legacyTokenInner{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	te, ok := le.(SessionTokenThroughputEmitter)
	if !ok {
		t.Fatal("expected loggingEmitter to satisfy SessionTokenThroughputEmitter regardless of inner")
	}
	te.EmitSessionTokensWithStats(210, 90, "glm-5.2", "glm", SessionTokenCallStats{
		MedianOutputTokPerSec: 12.5,
		TokSSamples:           64,
		CallCount:             64,
	})

	if inner.plainCalls != 1 {
		t.Fatalf("expected degraded forward to inner EmitSessionTokens once, got %d", inner.plainCalls)
	}
	if inner.lastIn != 210 || inner.lastOut != 90 {
		t.Errorf("degraded totals = %d/%d, want 210/90", inner.lastIn, inner.lastOut)
	}
}

func TestLoggingEmitter_WithPlanStepID_ScopesInner(t *testing.T) {
	inner := &scopableSpyEmitter{}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	scoped, ok := le.(PlanStepScopable)
	if !ok {
		t.Fatal("expected loggingEmitter to implement PlanStepScopable")
	}
	scopedEmitter := scoped.WithPlanStepID("step_42")

	// Verify scoped emitter is a loggingEmitter wrapping the scoped inner
	scopedLE, ok := scopedEmitter.(*loggingEmitter)
	if !ok {
		t.Fatal("expected scoped emitter to be *loggingEmitter")
	}
	if _, ok := scopedLE.inner.(*scopableSpyEmitter); !ok {
		t.Fatal("expected inner to be scoped spy emitter")
	}

	// Verify the logger has planStepID attribute
	scopedEmitter.Routing("plan", "code", "3")
	logged := buf.String()
	if !bytes.Contains([]byte(logged), []byte("planStepID=step_42")) {
		t.Errorf("expected planStepID in log output; got: %s", logged)
	}
}

func TestLoggingEmitter_SetCurrentStepID_DelegatesToInner(t *testing.T) {
	inner := &scopableSpyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	scoper, ok := le.(CurrentStepScopable)
	if !ok {
		t.Fatal("expected loggingEmitter to implement CurrentStepScopable")
	}
	scoper.SetCurrentStepID("step_inline")

	if len(inner.calls) != 1 {
		t.Fatalf("expected 1 call to inner, got %d", len(inner.calls))
	}
	if inner.calls[0].method != "SetCurrentStepID" {
		t.Errorf("expected method SetCurrentStepID, got %q", inner.calls[0].method)
	}
}

func TestLoggingEmitter_SetCurrentStepID_NoopWhenInnerNotScopable(t *testing.T) {
	// spyEmitter does NOT implement CurrentStepScopable — the call must be
	// a graceful no-op (no panic, no call recorded).
	inner := &spyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	scoper, ok := le.(CurrentStepScopable)
	if !ok {
		t.Fatal("expected loggingEmitter to implement CurrentStepScopable")
	}
	scoper.SetCurrentStepID("step_inline") // must not panic

	if len(inner.calls) != 0 {
		t.Errorf("expected 0 calls to non-scopable inner, got %d", len(inner.calls))
	}
}

// kindSpyEmitter is a spyEmitter whose host side implements fl1nt/agent's optional
// ToolResultKindEvents seam, like backend/session.EventEmitter does.
type kindSpyEmitter struct {
	spyEmitter
}

func (s *kindSpyEmitter) ToolResultWithKind(n, ci, l int, p string, e bool, kind tools.ToolErrorKind) {
	s.record("ToolResultWithKind", n, ci, l, p, e, kind)
}

var _ agent.ToolResultKindEvents = (*kindSpyEmitter)(nil)
var _ agent.ToolResultKindEvents = (*loggingEmitter)(nil)

// TestLoggingEmitter_ToolResultWithKind_ForwardsToKindAwareInner pins the
// wrapper's half of ADR-137: the executor checks the OUTERMOST emitter for
// the kind seam, so the wrapper must both implement it and hand the class to
// a kind-aware inner — exactly one call, through the kind-bearing method,
// never the base call.
func TestLoggingEmitter_ToolResultWithKind_ForwardsToKindAwareInner(t *testing.T) {
	inner := &kindSpyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	kindLe, ok := le.(agent.ToolResultKindEvents)
	if !ok {
		t.Fatal("the logging wrapper must implement agent.ToolResultKindEvents")
	}
	kindLe.ToolResultWithKind(3, 1, 42, "preview", true, tools.ToolErrorInvalidCall)

	if len(inner.calls) != 1 {
		t.Fatalf("expected exactly 1 call to inner, got %d (%+v)", len(inner.calls), inner.calls)
	}
	call := inner.calls[0]
	if call.method != "ToolResultWithKind" {
		t.Fatalf("inner method = %q, want ToolResultWithKind (the class must not be dropped to the base call)", call.method)
	}
	want := []any{3, 1, 42, "preview", true, tools.ToolErrorInvalidCall}
	for i := range want {
		if call.args[i] != want[i] {
			t.Errorf("arg[%d] = %v, want %v", i, call.args[i], want[i])
		}
	}
}

// TestLoggingEmitter_ToolResultWithKind_DegradesToBaseCall pins the fallback:
// a kind-less inner emitter keeps receiving the base ToolResult call with the
// same payload (the wrapper never fabricates a method the host lacks).
func TestLoggingEmitter_ToolResultWithKind_DegradesToBaseCall(t *testing.T) {
	inner := &spyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	kindLe, ok := le.(agent.ToolResultKindEvents)
	if !ok {
		t.Fatal("the logging wrapper must implement agent.ToolResultKindEvents")
	}
	kindLe.ToolResultWithKind(3, 1, 42, "preview", true, tools.ToolErrorInvalidCall)

	if len(inner.calls) != 1 {
		t.Fatalf("expected exactly 1 call to inner, got %d (%+v)", len(inner.calls), inner.calls)
	}
	call := inner.calls[0]
	if call.method != "ToolResult" {
		t.Fatalf("inner method = %q, want ToolResult", call.method)
	}
	want := []any{3, 1, 42, "preview", true}
	for i := range want {
		if call.args[i] != want[i] {
			t.Errorf("arg[%d] = %v, want %v", i, call.args[i], want[i])
		}
	}
}

// imagesSpyEmitter is a spyEmitter whose host side implements fl1nt/agent's richest
// result seam (ToolResultImagesEvents), like backend/session.EventEmitter.
type imagesSpyEmitter struct {
	spyEmitter
}

func (s *imagesSpyEmitter) ToolResultWithImages(n, ci, l int, p string, e bool, kind tools.ToolErrorKind, images []llm.ContentBlock) {
	s.record("ToolResultWithImages", n, ci, l, p, e, kind, images)
}

var _ agent.ToolResultImagesEvents = (*imagesSpyEmitter)(nil)

var testImages = []llm.ContentBlock{
	{Type: "image", MediaType: "image/png", ImageB64: "iVBOR"},
}

// TestLoggingEmitter_ToolResultWithImages_ForwardsToImagesAwareInner pins the
// wrapper's half of ADR-138: the executor checks the OUTERMOST emitter for the
// richest seam, so the wrapper must both implement it and hand class + images
// to an images-aware inner — exactly one call, through the images-bearing
// method, never a lossy degradation.
func TestLoggingEmitter_ToolResultWithImages_ForwardsToImagesAwareInner(t *testing.T) {
	inner := &imagesSpyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	imagesLe, ok := le.(agent.ToolResultImagesEvents)
	if !ok {
		t.Fatal("the logging wrapper must implement agent.ToolResultImagesEvents")
	}
	imagesLe.ToolResultWithImages(3, 1, 42, "preview", false, "", testImages)

	if len(inner.calls) != 1 {
		t.Fatalf("expected exactly 1 call to inner, got %d (%+v)", len(inner.calls), inner.calls)
	}
	call := inner.calls[0]
	if call.method != "ToolResultWithImages" {
		t.Fatalf("inner method = %q, want ToolResultWithImages (images must not be dropped)", call.method)
	}
	want := []any{3, 1, 42, "preview", false, tools.ToolErrorKind(""), testImages}
	for i := range want {
		if !reflect.DeepEqual(call.args[i], want[i]) {
			t.Errorf("arg[%d] = %v, want %v", i, call.args[i], want[i])
		}
	}
}

// TestLoggingEmitter_ToolResultWithImages_DegradesToKindAwareInner pins the
// middle fallback: a kind-only inner keeps receiving the class through the
// kind seam — the wrapper must not silently fall past it to the base call.
func TestLoggingEmitter_ToolResultWithImages_DegradesToKindAwareInner(t *testing.T) {
	inner := &kindSpyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	imagesLe, ok := le.(agent.ToolResultImagesEvents)
	if !ok {
		t.Fatal("the logging wrapper must implement agent.ToolResultImagesEvents")
	}
	imagesLe.ToolResultWithImages(3, 1, 42, "preview", true, tools.ToolErrorInvalidCall, testImages)

	if len(inner.calls) != 1 {
		t.Fatalf("expected exactly 1 call to inner, got %d (%+v)", len(inner.calls), inner.calls)
	}
	if inner.calls[0].method != "ToolResultWithKind" {
		t.Fatalf("inner method = %q, want ToolResultWithKind", inner.calls[0].method)
	}
}

// TestLoggingEmitter_ToolResultWithImages_DegradesToBaseCall pins the last
// fallback: a seam-less inner keeps receiving the base ToolResult call.
func TestLoggingEmitter_ToolResultWithImages_DegradesToBaseCall(t *testing.T) {
	inner := &spyEmitter{}
	logger := slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	le := NewLoggingEmitter(inner, logger)

	imagesLe, ok := le.(agent.ToolResultImagesEvents)
	if !ok {
		t.Fatal("the logging wrapper must implement agent.ToolResultImagesEvents")
	}
	imagesLe.ToolResultWithImages(3, 1, 42, "preview", false, "", testImages)

	if len(inner.calls) != 1 {
		t.Fatalf("expected exactly 1 call to inner, got %d (%+v)", len(inner.calls), inner.calls)
	}
	if inner.calls[0].method != "ToolResult" {
		t.Fatalf("inner method = %q, want ToolResult", inner.calls[0].method)
	}
}
