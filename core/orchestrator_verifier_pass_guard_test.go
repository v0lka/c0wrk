package core

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// --- verifierPassGuardToolExec (the wrapper) ---

// recordingInnerExec records every call that REACHES the inner executor, so a
// test can assert whether a guard let a call through.
type recordingInnerExec struct {
	mu    sync.Mutex
	names []string
}

func (r *recordingInnerExec) Execute(_ context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
	r.mu.Lock()
	r.names = append(r.names, name)
	r.mu.Unlock()
	return sdktools.ToolResult{Content: "inner executed " + name}, nil
}

func (r *recordingInnerExec) called() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.names...)
}

func (r *recordingInnerExec) GetToolSource(string) string { return "core" }
func (r *recordingInnerExec) IsToolUntrusted(string) bool { return false }
func (r *recordingInnerExec) CacheStrategy(context.Context, string, json.RawMessage) sdktools.CacheMode {
	return sdktools.CacheModeDefault
}

// verdictSink returns a pass sink that already holds a verdict.
func verdictSink(confirmed bool) *memVerificationSink {
	s := &memVerificationSink{}
	s.Declare(coretools.VerificationOutcome{Confirmed: confirmed, Reason: "scripted verdict"})
	return s
}

// TestVerifierPassGuardToolExec_PostVerdictRefusesEveryCallButThePoll pins the
// post-verdict guard: once the pass holds a recorded verdict, every tool call
// other than read_step_output comes back as the call-finish nudge and never
// reaches the inner executor — a delegate is not launched, a second
// declaration cannot overwrite the recorded verdict, evidence is not
// re-gathered.
func TestVerifierPassGuardToolExec_PostVerdictRefusesEveryCallButThePoll(t *testing.T) {
	for _, name := range []string{ToolDelegate, ToolUpdateChecklist, "declare_verification", ToolReadFile, ToolBashExec, ToolBatch, ToolReadFinalResult} {
		t.Run(name, func(t *testing.T) {
			inner := &recordingInnerExec{}
			g := &verifierPassGuardToolExec{inner: inner, delegateCap: verifierDelegateCapPerPass}
			ctx := coretools.WithVerificationSink(context.Background(), verdictSink(false))
			res, err := g.Execute(ctx, name, json.RawMessage(`{}`))
			if err != nil {
				t.Fatalf("Execute(%q) after a verdict returned error %v, want an in-band refusal", name, err)
			}
			if !res.IsError {
				t.Fatalf("Execute(%q) after a verdict = %+v, want an error result carrying the call-finish nudge", name, res)
			}
			for _, want := range []string{"finish", "verdict", name} {
				if !strings.Contains(res.Content, want) {
					t.Errorf("refusal %q must name %q", res.Content, want)
				}
			}
			if got := inner.called(); len(got) != 0 {
				t.Errorf("Execute(%q) after a verdict reached the inner executor: %v, want nothing", name, got)
			}
		})
	}
}

// TestVerifierPassGuardToolExec_PostVerdictPollPasses pins the one exception:
// read_step_output — the pending-async join guard's sanctioned poll — still
// passes after a verdict, so a verdict declared over an in-flight async
// delegation can let it settle and finish.
func TestVerifierPassGuardToolExec_PostVerdictPollPasses(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: verifierDelegateCapPerPass}
	ctx := coretools.WithVerificationSink(context.Background(), verdictSink(false))
	res, err := g.Execute(ctx, ToolReadStepOutput, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("Execute(read_step_output) after a verdict returned error %v", err)
	}
	if res.IsError {
		t.Fatalf("Execute(read_step_output) after a verdict = %+v, want a pass-through", res)
	}
	if got := inner.called(); len(got) != 1 || got[0] != ToolReadStepOutput {
		t.Errorf("inner executor calls = %v, want exactly [read_step_output]", got)
	}
}

// TestVerifierPassGuardToolExec_NoSinkPassesThrough pins the scoping rule: a
// call whose context carries NO sink — a delegated child's (the launcher
// clears the sink), the resume wave's — is not the verifier's own call and
// passes through untouched, even past a zero cap, so the decorator can never
// narrow a child's toolset or count a child's re-delegation against the pass.
func TestVerifierPassGuardToolExec_NoSinkPassesThrough(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: 0}
	for i := 0; i < 3; i++ {
		res, err := g.Execute(context.Background(), ToolDelegate, json.RawMessage(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("delegate without a sink in context (call %d) = %+v, %v; want a pass-through", i, res, err)
		}
	}
	if got := inner.called(); len(got) != 3 {
		t.Errorf("inner executor calls = %v, want 3 pass-through delegates", got)
	}
	// The pass-through calls did not consume the pass's own budget: the very
	// next verifier-own delegate is the first one counted.
	sink := &memVerificationSink{}
	ctx := coretools.WithVerificationSink(context.Background(), sink)
	if res, _ := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`)); !res.IsError {
		t.Errorf("with a zero cap the verifier's own delegate must be refused, got %+v", res)
	}
}

// TestVerifierPassGuardToolExec_NoVerdictYetPasses pins the pre-verdict
// behavior: before any verdict the pass works normally — a delegate is
// launched (and counted), bookkeeping passes.
func TestVerifierPassGuardToolExec_NoVerdictYetPasses(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: verifierDelegateCapPerPass}
	ctx := coretools.WithVerificationSink(context.Background(), &memVerificationSink{})
	for _, name := range []string{ToolDelegate, ToolUpdateChecklist, ToolReadFile, "declare_verification"} {
		res, err := g.Execute(ctx, name, json.RawMessage(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("Execute(%q) before a verdict = %+v, %v; want a pass-through", name, res, err)
		}
	}
	if got := inner.called(); len(got) != 4 {
		t.Errorf("inner executor calls = %v, want 4 pass-through calls", got)
	}
}

// TestVerifierPassGuardToolExec_DelegateCapNotResetByInterleaving pins the
// anti-spin half: the delegate count is per pass and NEVER reset by interleaved
// calls. The executor's same-tool detector needs CONSECUTIVE same-tool calls
// with similarly sized results, so a read_step_output or update_checklist
// between delegates hid the observed loop from it; here the interleaving
// pattern of the production incident (delegate → read_step_output →
// update_checklist → delegate …) still trips the cap at the (cap+1)th
// delegate, while every interleaved call passes.
func TestVerifierPassGuardToolExec_DelegateCapNotResetByInterleaving(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: 3}
	ctx := coretools.WithVerificationSink(context.Background(), &memVerificationSink{})

	type step struct {
		name  string
		refed bool
	}
	steps := []step{
		{ToolDelegate, false}, {ToolReadStepOutput, false}, {ToolDelegate, false},
		{ToolUpdateChecklist, false}, {ToolReadFile, false}, {ToolDelegate, false},
		{ToolDelegate, true}, {ToolReadStepOutput, false}, {ToolDelegate, true},
	}
	for i, s := range steps {
		res, err := g.Execute(ctx, s.name, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("step %d Execute(%q) returned error %v", i, s.name, err)
		}
		if res.IsError != s.refed {
			t.Errorf("step %d Execute(%q) refused=%v, want %v (res %+v)", i, s.name, res.IsError, s.refed, res)
		}
		if s.refed {
			for _, want := range []string{"3 allowed fresh run", "declare_verification", "finish"} {
				if !strings.Contains(res.Content, want) {
					t.Errorf("cap refusal %q must name %q", res.Content, want)
				}
			}
		}
	}
	wantInner := []string{ToolDelegate, ToolReadStepOutput, ToolDelegate, ToolUpdateChecklist, ToolReadFile, ToolDelegate, ToolReadStepOutput}
	if got := inner.called(); strings.Join(got, ",") != strings.Join(wantInner, ",") {
		t.Errorf("inner executor calls = %v, want %v (the three allowed delegates plus every interleaved call)", got, wantInner)
	}
}

// scriptDelegateExec scripts the inner executor's delegate results: the
// first refuseFirst delegate calls come back as the delegate tool's own
// pre-launch invalid_call refusals, every later call succeeds — so a test
// can mix refused and launched delegates and pin which of them the cap
// counts.
type scriptDelegateExec struct {
	recordingInnerExec
	refuseFirst int
	delegates   int
}

func (s *scriptDelegateExec) Execute(_ context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
	s.mu.Lock()
	s.names = append(s.names, name)
	isDelegate := name == ToolDelegate
	if isDelegate {
		s.delegates++
	}
	n := s.delegates
	s.mu.Unlock()
	if isDelegate && n <= s.refuseFirst {
		return sdktools.InvalidCallResult("validation error: tasks array must not be empty"), nil
	}
	return sdktools.ToolResult{Content: "inner executed " + name}, nil
}

// TestVerifierPassGuardToolExec_InvalidDelegateCallsDoNotConsumeCap pins the
// cap's launch semantics: a delegate the tool refuses as invalid_call
// (malformed tasks, a task/agent/model validation failure, the write-grant
// refusal — all reported BEFORE any launch) launched nothing, so it is
// refunded and the budget stays whole. Three refused calls under a cap of 3
// leave room for three real launches; only the launch past those trips the
// cap — a malformed call must not burn the budget the cap reserves for the
// corrected relaunch.
func TestVerifierPassGuardToolExec_InvalidDelegateCallsDoNotConsumeCap(t *testing.T) {
	inner := &scriptDelegateExec{refuseFirst: 3}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: 3}
	ctx := coretools.WithVerificationSink(context.Background(), &memVerificationSink{})

	// Three malformed delegate calls: the tool refuses each as invalid_call
	// before any launch, and the guard passes the refusal through unchanged.
	for i := 0; i < 3; i++ {
		res, err := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`))
		if err != nil {
			t.Fatalf("malformed delegate %d returned error %v, want an in-band refusal", i, err)
		}
		if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
			t.Fatalf("malformed delegate %d = %+v, want an invalid_call error result", i, res)
		}
	}

	// Nothing was launched, so the budget is intact: three valid delegates
	// still pass under the cap of 3.
	for i := 0; i < 3; i++ {
		res, err := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`))
		if err != nil || res.IsError {
			t.Fatalf("valid delegate %d after the refunded refusals = %+v, %v; want a pass (the budget is whole)", i, res, err)
		}
	}

	// The three launches consumed the cap: the next delegate never reaches
	// the tool and is refused with the declare-now nudge.
	res, err := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("delegate past the cap returned error %v, want an in-band refusal", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "allowed fresh run") {
		t.Fatalf("delegate past the cap = %+v, want the per-pass cap refusal", res)
	}
	if got := len(inner.called()); got != 6 {
		t.Errorf("inner executor calls = %d, want 6 (three refused as invalid_call, three launched; the capped call never reached it)", got)
	}
}

// TestVerifierPassGuardToolExec_PostVerdictOutranksCap pins the precedence
// between the two rules: once a verdict is recorded, a delegate is refused
// with the call-finish nudge (the pass is over), not the cap's declare-now
// nudge — the model is pointed at finish, never at a declaration that already
// exists.
func TestVerifierPassGuardToolExec_PostVerdictOutranksCap(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: 1}
	ctx := coretools.WithVerificationSink(context.Background(), &memVerificationSink{})
	if res, _ := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`)); res.IsError {
		t.Fatalf("the first delegate under a cap of 1 must pass, got %+v", res)
	}
	sink := verdictSink(false)
	ctx = coretools.WithVerificationSink(context.Background(), sink)
	res, _ := g.Execute(ctx, ToolDelegate, json.RawMessage(`{}`))
	if !res.IsError {
		t.Fatal("a delegate after the verdict must be refused")
	}
	if !strings.Contains(res.Content, "already recorded") || strings.Contains(res.Content, "allowed fresh run") {
		t.Errorf("refusal after the verdict = %q, want the post-verdict nudge (not the cap's)", res.Content)
	}
}

// TestVerifierPassGuardToolExec_MetadataPassthrough pins the decorator's
// passthrough shape: the registry-facing metadata queries forward to the
// inner executor unchanged.
func TestVerifierPassGuardToolExec_MetadataPassthrough(t *testing.T) {
	inner := &recordingInnerExec{}
	g := &verifierPassGuardToolExec{inner: inner, delegateCap: 1}
	if got := g.GetToolSource(ToolDelegate); got != "core" {
		t.Errorf("GetToolSource = %q, want the inner's %q", got, "core")
	}
	if g.IsToolUntrusted(ToolDelegate) {
		t.Error("IsToolUntrusted must forward the inner's false")
	}
	if got := g.CacheStrategy(context.Background(), ToolDelegate, nil); got != sdktools.CacheModeDefault {
		t.Errorf("CacheStrategy = %v, want the inner's default", got)
	}
}

// --- arming ---

// TestArmVerifierToolExec_GuardIsOutermost pins the wiring: the pass guard is
// the OUTERMOST decorator (first to see each call), outside the shell guard,
// outside the catalog decorator, over the shared executor — and it is armed
// with the per-pass delegate cap and live against a sink-carrying context.
func TestArmVerifierToolExec_GuardIsOutermost(t *testing.T) {
	stub := &recordingInnerExec{}
	var o Orchestrator
	deps := conductorDeps{toolExec: stub}
	o.armVerifierToolExec(&deps, nil)

	guard, ok := deps.toolExec.(*verifierPassGuardToolExec)
	if !ok {
		t.Fatalf("outermost toolExec = %T, want *verifierPassGuardToolExec", deps.toolExec)
	}
	if guard.delegateCap != verifierDelegateCapPerPass {
		t.Errorf("armed delegateCap = %d, want %d", guard.delegateCap, verifierDelegateCapPerPass)
	}
	shell, ok := guard.inner.(*verificationReadonlyToolExec)
	if !ok {
		t.Fatalf("guard.inner = %T, want *verificationReadonlyToolExec", guard.inner)
	}
	catalog, ok := shell.inner.(*delegationCatalogToolExec)
	if !ok {
		t.Fatalf("shell guard.inner = %T, want *delegationCatalogToolExec", shell.inner)
	}
	if catalog.inner != agent.ToolExecutor(stub) {
		t.Errorf("innermost executor = %T, want the shared stub", catalog.inner)
	}
	// Live: a verdict-bearing context is refused before any inner decorator.
	ctx := coretools.WithVerificationSink(context.Background(), verdictSink(false))
	if res, _ := deps.toolExec.Execute(ctx, ToolDelegate, json.RawMessage(`{}`)); !res.IsError {
		t.Errorf("armed chain let a post-verdict delegate through: %+v", res)
	}
	if got := stub.called(); len(got) != 0 {
		t.Errorf("the stub executor was reached: %v, want nothing", got)
	}
}

// --- the production pass, end to end ---

// recordingVerifierExec is the pass's base executor for the end-to-end test:
// it records every call that reaches it and routes declare_verification to
// the REAL tool so the scripted declaration lands in the pass's sink.
type recordingVerifierExec struct {
	recordingInnerExec
}

func (r *recordingVerifierExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	r.mu.Lock()
	r.names = append(r.names, name)
	r.mu.Unlock()
	if name == "declare_verification" {
		return coretools.NewDeclareVerificationTool().Execute(ctx, input)
	}
	return sdktools.ToolResult{Content: "executed " + name}, nil
}

// TestRunGoalVerifierPass_PostVerdictCallsRefusedAndFinishAccepted runs the
// production verifier pass end to end through the observed failure shape: the
// verifier records a REJECT, then tries to launch another run and update its
// checklist — the exact continuation that burned sixteen delegations in one
// pass — and finally finishes. The pass guard refuses both continued calls
// before they reach the executor (no delegate is launched, nothing runs), the
// finish is accepted on its first attempt (the sink holds the verdict), and the
// declared reject is the pass's outcome.
func TestRunGoalVerifierPass_PostVerdictCallsRefusedAndFinishAccepted(t *testing.T) {
	llmCalls := 0
	mockLLM := &mockLLMCaller{callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
		llmCalls++
		switch llmCalls {
		case 1:
			return verifierToolCallResponse(llm.ToolCall{ID: "verdict", Name: "declare_verification", Input: json.RawMessage(`{"confirmed":false,"reason":"F1 still open","findings":[{"id":"F1","ref":"code-review.md","summary":"MUST item unaddressed"}]}`)}), nil
		case 2:
			return verifierToolCallResponse(llm.ToolCall{ID: "relaunch", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"again","summary":"one more run","task":"re-review the same tree"}]}`)}), nil
		case 3:
			return verifierToolCallResponse(llm.ToolCall{ID: "cl", Name: "update_checklist", Input: json.RawMessage(`{"todo_list":"- [ ] obtain a new independent result"}`)}), nil
		default:
			return verifierFinishResponse(), nil
		}
	}}
	exec := &recordingVerifierExec{}
	o := newE2STestOrchestrator(mockLLM, createTestRegistry(), &mockEmitter{}, nil)
	o.toolExec = exec

	ctx := sdktools.WithWorkspacePath(context.Background(), "/ws")
	gs := &goal.GoalState{
		Condition:        "CODE-REVIEW-COMPLETE",
		VerifyClause:     "a fresh read-only review finds nothing new",
		VerificationMode: goal.VerificationModeReDerivation,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}
	outcome, err := o.defaultGoalVerifier(ctx, gs, nil, "verify the goal", "THE WORK PRODUCT", conductor.NewMapBlackboard(), verifierFixtureDescriptors(), conductorDeps{})
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	if outcome == nil || outcome.Confirmed || outcome.Blocked {
		t.Fatalf("outcome = %+v, want the declared plain reject", outcome)
	}
	if outcome.Reason != "F1 still open" || len(outcome.Findings) != 1 {
		t.Errorf("outcome = %+v, want the scripted reason and one finding (the recorded verdict, not a re-declaration)", outcome)
	}

	// Nothing but the declaration reached the executor: the relaunch was
	// never launched, the checklist never written.
	if got := exec.called(); strings.Join(got, ",") != "declare_verification" {
		t.Errorf("executor calls = %v, want exactly [declare_verification]", got)
	}
	// Four model steps: declare → delegate (refused) → update_checklist
	// (refused) → finish (accepted first time — no finish-guard bounce).
	if llmCalls != 4 {
		t.Errorf("LLM calls = %d, want 4 (declare, refused delegate, refused checklist, accepted finish)", llmCalls)
	}
}
