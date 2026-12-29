package session

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// TestEventEmitterImplementsInterface verifies EventEmitter satisfies core.Emitter at compile time.
func TestEventEmitterImplementsInterface(t *testing.T) {
	var _ core.Emitter = (*EventEmitter)(nil)
}

// TestEventEmitterRouting verifies Routing emits correct event.
func TestEventEmitterRouting(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.Routing("react", "code", "3")

	if received.SessionID != "test-session" {
		t.Errorf("expected session_id 'test-session', got %q", received.SessionID)
	}
	if received.Type != "routing" {
		t.Errorf("expected type 'routing', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["mode"] != "react" {
		t.Errorf("expected mode 'react', got %q", data["mode"])
	}
	if data["domain"] != "code" {
		t.Errorf("expected domain 'code', got %q", data["domain"])
	}
	if data["complexity"] != "3" {
		t.Errorf("expected complexity '3', got %q", data["complexity"])
	}
}

// TestEventEmitterPlanGenerated verifies PlanGenerated emits correct event.
func TestEventEmitterPlanGenerated(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanGenerated(5, []conductor.PlanStepEvent{
		{Description: "Step 1", Status: "pending"},
	})

	if received.Type != "plan_generated" {
		t.Errorf("expected type 'plan_generated', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_count"] != 5 {
		t.Errorf("expected step_count 5, got %v", data["step_count"])
	}
}

// TestEventEmitterStepStart verifies StepStart emits correct event.
func TestEventEmitterStepStart(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.StepStart(1)

	if received.Type != "step_start" {
		t.Errorf("expected type 'step_start', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_num"] != 1 {
		t.Errorf("expected step_num 1, got %d", data["step_num"])
	}
}

// TestEventEmitterThought verifies Thought emits correct event.
func TestEventEmitterThought(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.Thought(1, "I need to analyze this problem", "deep reasoning here")

	if received.SessionID != "test-session" {
		t.Errorf("expected session_id 'test-session', got %q", received.SessionID)
	}
	if received.Type != "thought" {
		t.Errorf("expected type 'thought', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_num"] != 1 {
		t.Errorf("expected step_num 1, got %v", data["step_num"])
	}
	if data["content"] != "I need to analyze this problem" {
		t.Errorf("expected content 'I need to analyze this problem', got %v", data["content"])
	}
	if data["reasoning"] != "deep reasoning here" {
		t.Errorf("expected reasoning 'deep reasoning here', got %v", data["reasoning"])
	}
}

// TestEventEmitterToolCall verifies ToolCall emits correct event.
func TestEventEmitterToolCall(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ToolCall(2, 0, "bash", "ls -la", "core")

	if received.Type != "tool_call" {
		t.Errorf("expected type 'tool_call', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step"] != 2 {
		t.Errorf("expected step 2, got %v", data["step"])
	}
	if data["tool"] != "bash" {
		t.Errorf("expected tool 'bash', got %v", data["tool"])
	}
	if data["args"] != "ls -la" {
		t.Errorf("expected args 'ls -la', got %v", data["args"])
	}
}

// TestEventEmitterToolCall_AttachmentNameEnriched verifies that a
// read_attachment tool_call event is enriched with attachment_name when a
// resolver is wired and resolves the attachment_id.
func TestEventEmitterToolCall_AttachmentNameEnriched(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }
	emitter := NewEventEmitter("test-session", emit)
	emitter.SetAttachmentNameResolver(func(id string) string {
		if id == "att-42" {
			return "report.pdf"
		}
		return ""
	})

	emitter.ToolCall(1, 0, "read_attachment", `{"attachment_id":"att-42"}`, "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if name, _ := data["attachment_name"].(string); name != "report.pdf" {
		t.Errorf("attachment_name = %q, want %q", name, "report.pdf")
	}
}

// TestEventEmitterToolCall_AttachmentNameOmittedForOtherTools verifies that
// attachment_name is only added for read_attachment, never for other tools.
func TestEventEmitterToolCall_AttachmentNameOmittedForOtherTools(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }
	emitter := NewEventEmitter("test-session", emit)
	emitter.SetAttachmentNameResolver(func(string) string { return "report.pdf" })

	emitter.ToolCall(1, 0, "bash", `{"attachment_id":"att-42"}`, "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["attachment_name"]; exists {
		t.Error("attachment_name should not be present for non-read_attachment tools")
	}
}

// TestEventEmitterToolCall_AttachmentNameOmittedWhenUnknown verifies that no
// attachment_name is added when the resolver returns "" (unknown id).
func TestEventEmitterToolCall_AttachmentNameOmittedWhenUnknown(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }
	emitter := NewEventEmitter("test-session", emit)
	emitter.SetAttachmentNameResolver(func(string) string { return "" })

	emitter.ToolCall(1, 0, "read_attachment", `{"attachment_id":"missing"}`, "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["attachment_name"]; exists {
		t.Error("attachment_name should be absent when resolver returns empty")
	}
}

// TestEventEmitterToolCall_AttachmentNameOmittedWhenNoResolver verifies that
// without a wired resolver, read_attachment events are unchanged (the frontend
// falls back to its own name cache / the id).
func TestEventEmitterToolCall_AttachmentNameOmittedWhenNoResolver(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }
	emitter := NewEventEmitter("test-session", emit)

	emitter.ToolCall(1, 0, "read_attachment", `{"attachment_id":"att-1"}`, "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["attachment_name"]; exists {
		t.Error("attachment_name should be absent when no resolver is wired")
	}
}

// TestEventEmitterSetAttachmentNameResolver_InheritedByScopedCopy verifies the
// resolver propagates to WithPlanStepID copies so subagent read_attachment
// calls resolve names against the shared blackboard.
func TestEventEmitterSetAttachmentNameResolver_InheritedByScopedCopy(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }
	base := NewEventEmitter("test-session", emit)
	base.SetAttachmentNameResolver(func(id string) string {
		if id == "att-1" {
			return "doc.md"
		}
		return ""
	})

	scoped, ok := base.WithPlanStepID("step-1").(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}
	scoped.ToolCall(1, 0, "read_attachment", `{"attachment_id":"att-1"}`, "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if name, _ := data["attachment_name"].(string); name != "doc.md" {
		t.Errorf("scoped copy attachment_name = %q, want %q", name, "doc.md")
	}
}

// TestReadAttachmentID verifies the helper extracts the attachment_id from
// parsed_args first, then falls back to parsing the raw args JSON.
func TestReadAttachmentID(t *testing.T) {
	tests := []struct {
		name string
		data map[string]any
		want string
	}{
		{"from parsed_args", map[string]any{"parsed_args": map[string]any{"attachment_id": "att-1"}}, "att-1"},
		{"fallback to raw args", map[string]any{"args": `{"attachment_id":"att-2"}`}, "att-2"},
		{"parsed_args preferred", map[string]any{"parsed_args": map[string]any{"attachment_id": "att-a"}, "args": `{"attachment_id":"att-b"}`}, "att-a"},
		{"missing id", map[string]any{"args": `{}`}, ""},
		{"empty", map[string]any{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := readAttachmentID(tt.data); got != tt.want {
				t.Errorf("readAttachmentID = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestEventEmitterToolResult verifies ToolResult emits correct event.
func TestEventEmitterToolResult(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ToolResult(2, 0, 1024, "preview content", false)

	if received.Type != "tool_result" {
		t.Errorf("expected type 'tool_result', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step"] != 2 {
		t.Errorf("expected step 2, got %v", data["step"])
	}
	if data["result_len"] != 1024 {
		t.Errorf("expected result_len 1024, got %v", data["result_len"])
	}
	if data["result"] != "preview content" {
		t.Errorf("expected result 'preview content', got %v", data["result"])
	}
}

// TestEventEmitterStepComplete verifies StepComplete emits correct event.
func TestEventEmitterStepComplete(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	duration := 1500 * time.Millisecond
	emitter.StepComplete(1, duration)

	if received.Type != "step_complete" {
		t.Errorf("expected type 'step_complete', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_num"] != 1 {
		t.Errorf("expected step_num 1, got %v", data["step_num"])
	}
	// Duration should be in milliseconds
	if data["duration"] != int64(1500) {
		t.Errorf("expected duration 1500, got %v", data["duration"])
	}
}

// TestEventEmitterSubAgentLaunch verifies SubAgentLaunch emits correct event.
func TestEventEmitterSubAgentLaunch(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.SubAgentLaunch("step_1", "Install dependencies", "local-llm/qwen3:8b")

	if received.Type != "subagent_launch" {
		t.Errorf("expected type 'subagent_launch', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]string)
	if !ok {
		t.Fatalf("expected map[string]string data, got %T", received.Data)
	}
	if data["step_id"] != "step_1" {
		t.Errorf("expected step_id 'step_1', got %q", data["step_id"])
	}
	if data["description"] != "Install dependencies" {
		t.Errorf("expected description 'Install dependencies', got %q", data["description"])
	}
	if data["model"] != "local-llm/qwen3:8b" {
		t.Errorf("expected model 'local-llm/qwen3:8b', got %q", data["model"])
	}
}

// TestEventEmitterSubAgentLaunch_EmptyModelOmitsKey verifies the no-badge
// launch (empty model) omits the additive "model" key entirely instead of
// carrying an empty string — the same omit-when-empty placement the
// plan_step_start translator uses and the shape isSubAgentLaunchData's
// absent-key path accepts.
func TestEventEmitterSubAgentLaunch_EmptyModelOmitsKey(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.SubAgentLaunch("step_1", "Do something", "")

	data, ok := received.Data.(map[string]string)
	if !ok {
		t.Fatalf("expected map[string]string data, got %T", received.Data)
	}
	if _, exists := data["model"]; exists {
		t.Error("empty model must omit the model key instead of emitting an empty string")
	}
}

// TestEventEmitterSubAgentComplete verifies SubAgentComplete emits correct event.
func TestEventEmitterSubAgentComplete(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	duration := 5 * time.Second
	emitter.SubAgentComplete("step_1", true, duration, "")

	if received.Type != "subagent_complete" {
		t.Errorf("expected type 'subagent_complete', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_id"] != "step_1" {
		t.Errorf("expected step_id 'step_1', got %v", data["step_id"])
	}
	if data["success"] != true {
		t.Errorf("expected success true, got %v", data["success"])
	}
	if data["duration"] != int64(5000) {
		t.Errorf("expected duration 5000, got %v", data["duration"])
	}
	// A successful subagent must NOT carry an "error" field.
	if _, ok := data["error"]; ok {
		t.Errorf("expected no 'error' field on success, got %v", data["error"])
	}
}

// TestEventEmitterSubAgentComplete_WithError verifies that a failed
// SubAgentComplete surfaces the failure reason as the "error" field, mirroring
// PlanStepComplete.
func TestEventEmitterSubAgentComplete_WithError(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.SubAgentComplete("step_1", false, 2*time.Second, "subagent blew up")

	if received.Type != "subagent_complete" {
		t.Errorf("expected type 'subagent_complete', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["success"] != false {
		t.Errorf("expected success false, got %v", data["success"])
	}
	if data["error"] != "subagent blew up" {
		t.Errorf("expected error 'subagent blew up', got %v", data["error"])
	}
}

func emitCheckedReflection(t *testing.T, emitter *EventEmitter, reflection *conductor.Reflection) {
	t.Helper()
	var logs bytes.Buffer
	previous := emitter.logger
	emitter.logger = slog.New(slog.NewJSONHandler(&logs, nil))
	emitter.Reflection(reflection, 1, 3)
	emitter.logger = previous

	// Unmarshal the whole buffer: a missing or extra record must fail too.
	var record struct {
		Level, Msg, SessionID, Summary string
		Attempt                        int
		MaxAttempts                    int `json:"max_attempts"`
	}
	if err := json.Unmarshal(logs.Bytes(), &record); err != nil {
		t.Fatalf("Reflection: want one log record, got %q: %v", logs.String(), err)
	}
	if record.Level != "INFO" || record.Msg != "emitter: reflection completed" || record.SessionID != emitter.sessionID ||
		record.Summary != reflection.Summary || record.Attempt != 1 || record.MaxAttempts != 3 {
		t.Errorf("Reflection(%q): unexpected record %+v", reflection.Summary, record)
	}
}

// TestEventEmitterReflection verifies Reflection emits correct event.
func TestEventEmitterReflection(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitCheckedReflection(t, emitter, &conductor.Reflection{Summary: "Test failed due to missing dependency", Hypotheses: []string{"Missing import"}})

	if received.Type != "reflection" {
		t.Errorf("expected type 'reflection', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["summary"] != "Test failed due to missing dependency" {
		t.Errorf("expected summary 'Test failed due to missing dependency', got %v", data["summary"])
	}
}

// TestEventEmitterRetry verifies Retry emits correct event.
func TestEventEmitterRetry(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.Retry(2, 3)

	if received.Type != "retry" {
		t.Errorf("expected type 'retry', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]int)
	if !ok {
		t.Fatalf("expected map[string]int data, got %T", received.Data)
	}
	if data["attempt"] != 2 {
		t.Errorf("expected attempt 2, got %d", data["attempt"])
	}
	if data["max_attempts"] != 3 {
		t.Errorf("expected max_attempts 3, got %d", data["max_attempts"])
	}
}

// TestEventEmitterContextFill verifies ContextFill emits correct event.
func TestEventEmitterContextFill(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ContextFill(75.5, 75500, 100000, "compact", "step_1")

	if received.SessionID != "test-session" {
		t.Errorf("expected session_id 'test-session', got %q", received.SessionID)
	}
	if received.Type != "context_fill" {
		t.Errorf("expected type 'context_fill', got %q", received.Type)
	}

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData data, got %T", received.Data)
	}
	if data.FillPercent != 75.5 {
		t.Errorf("expected FillPercent 75.5, got %v", data.FillPercent)
	}
	if data.UsedTokens != 75500 {
		t.Errorf("expected UsedTokens 75500, got %v", data.UsedTokens)
	}
	if data.MaxTokens != 100000 {
		t.Errorf("expected MaxTokens 100000, got %v", data.MaxTokens)
	}
	if data.Status != "compact" {
		t.Errorf("expected Status 'compact', got %v", data.Status)
	}
	if data.PlanStepID != "step_1" {
		t.Errorf("expected PlanStepID 'step_1', got %v", data.PlanStepID)
	}
}

// TestEventEmitterContextFillDynamicStepScope verifies that an inline
// Conductor step's context_fill carries the dynamically-set plan-step id:
// the executor passes an empty stepID (only delegated subagent executors get
// SetPlanContext), so the emitter must fall back to its own current scope
// (SetCurrentStepID). Without the fallback the event arrived session-root and
// the frontend's per-step context-fill badge never populated.
func TestEventEmitterContextFillDynamicStepScope(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetCurrentStepID("step_2")
	// The executor loop passes e.planStepID, which is empty for the inline
	// Conductor executor (SetPlanContext is never called on it).
	emitter.ContextFill(42.0, 4200, 10000, "ok", "")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.PlanStepID != "step_2" {
		t.Errorf("expected PlanStepID 'step_2' from the emitter's dynamic scope, got %q", data.PlanStepID)
	}
}

// TestEventEmitterContextFillNoScopeStaysSessionRoot verifies the fallback
// does not invent a scope: with no dynamic step set, an empty caller stepID
// keeps the event session-root (planning/idle emissions between steps).
func TestEventEmitterContextFillNoScopeStaysSessionRoot(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.ContextFill(10.0, 1000, 10000, "ok", "")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.PlanStepID != "" {
		t.Errorf("expected empty PlanStepID (session-root), got %q", data.PlanStepID)
	}
}

// TestEventEmitterContextFillRootMirrorFlagOnDynamicScope verifies the
// session_root_mirror flag is set exactly on the load-bearing combination:
// the ROOT conductor emitter (isSessionRoot) emitting a step-scoped fill via
// its dynamic inline-step scope. The frontend mirrors such fills to the
// session-level status bar immediately — the session_tokens re-broadcast
// lags one executor iteration (EmitSessionTokens fires before ContextFill
// within one iteration).
func TestEventEmitterContextFillRootMirrorFlagOnDynamicScope(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetCurrentStepID("step_2")
	emitter.ContextFill(42.0, 4200, 10000, "ok", "")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if !data.SessionRootMirror {
		t.Error("expected SessionRootMirror true on a root-emitter dynamic-scope fill")
	}
	if data.PlanStepID != "step_2" {
		t.Errorf("expected PlanStepID 'step_2', got %q", data.PlanStepID)
	}
}

// TestEventEmitterContextFillNoMirrorFlagSessionRoot verifies session-root
// events (planning/idle emissions between steps) carry no mirror flag: the
// frontend's session-root branch already applies them directly.
func TestEventEmitterContextFillNoMirrorFlagSessionRoot(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.ContextFill(10.0, 1000, 10000, "ok", "")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.SessionRootMirror {
		t.Error("expected SessionRootMirror false on a session-root fill")
	}
}

// TestEventEmitterContextFillNoMirrorForSubagentCopy verifies subagent
// isolation is preserved by the flag: a WithPlanStepID-scoped copy (delegated
// subagent executor) never sets session_root_mirror, so a subagent's own fill
// can never clobber the conductor's session-level status-bar fill on the
// frontend.
func TestEventEmitterContextFillNoMirrorForSubagentCopy(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	root := NewEventEmitter("test-session", emit)
	sub := root.WithPlanStepID("step_9")
	sub.ContextFill(55.0, 5500, 20000, "ok", "step_9")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.SessionRootMirror {
		t.Error("expected SessionRootMirror false on a subagent-scoped fill")
	}
	if data.PlanStepID != "step_9" {
		t.Errorf("expected PlanStepID 'step_9', got %q", data.PlanStepID)
	}
}

// TestEventEmitterContextFillDisplayWindow verifies that when a display context
// window is injected, ContextFill recomputes the fill percent and max relative
// to the real advertised window — not the executor's internal effective max.
//
// Scenario: a 1 000 000-token model with an effective max of 822 000 reports
// 600 000 used tokens. Internally that is ~73% of 822K; the display must show
// ~60% of 1M.
func TestEventEmitterContextFillDisplayWindow(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetDisplayContextWindow(1_000_000)
	// Executor reports fill relative to its internal effective max (822K).
	emitter.ContextFill(73.0, 600_000, 822_000, "warning", "")

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.MaxTokens != 1_000_000 {
		t.Errorf("expected display MaxTokens 1000000 (real window), got %v", data.MaxTokens)
	}
	wantPercent := float64(600_000) / float64(1_000_000) * 100 // 60.0
	if data.FillPercent != wantPercent {
		t.Errorf("expected display FillPercent %v (real-window basis), got %v", wantPercent, data.FillPercent)
	}
	if data.UsedTokens != 600_000 {
		t.Errorf("expected UsedTokens unchanged 600000, got %v", data.UsedTokens)
	}
}

// TestEventEmitterContextFillNoDisplayWindowFallback verifies that without an
// injected display window the emitter falls back to the executor-reported max,
// preserving the original behaviour.
func TestEventEmitterContextFillNoDisplayWindowFallback(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.ContextFill(75.5, 75500, 100000, "compact", "")

	data, _ := received.Data.(ContextFillEventData)
	if data.MaxTokens != 100000 {
		t.Errorf("expected fallback MaxTokens 100000, got %v", data.MaxTokens)
	}
	if data.FillPercent != 75.5 {
		t.Errorf("expected fallback FillPercent 75.5, got %v", data.FillPercent)
	}
}

// TestEventEmitterEmitSessionTokensForwardsDisplayFill verifies that
// EmitSessionTokens forwards the display-corrected fill cached by ContextFill.
func TestEventEmitterEmitSessionTokensForwardsDisplayFill(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetDisplayContextWindow(1_000_000)
	emitter.ContextFill(73.0, 600_000, 822_000, "warning", "")
	emitter.EmitSessionTokens(1000, 500, "glm-5.2", "glm")

	data, ok := received.Data.(SessionTokensEventData)
	if !ok {
		t.Fatalf("expected SessionTokensEventData, got %T", received.Data)
	}
	if data.MaxTokens != 1_000_000 {
		t.Errorf("expected forwarded display MaxTokens 1000000, got %v", data.MaxTokens)
	}
	wantPercent := float64(600_000) / float64(1_000_000) * 100
	if data.FillPercent != wantPercent {
		t.Errorf("expected forwarded display FillPercent %v, got %v", wantPercent, data.FillPercent)
	}
}

// TestEventEmitterSetDisplayContextWindowForModel_MidTaskRefresh verifies the
// late-arriving probe refresh: after a fill was reported on the pre-probe
// (catalog) basis, the model-scoped correction swaps the display window and
// re-broadcasts a context_fill on the corrected basis, so an idle status bar
// shows the observed runtime window without waiting for the next message.
func TestEventEmitterSetDisplayContextWindowForModel_MidTaskRefresh(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetLastModel("qwen/qwen3.6-35b-a3b", "qwen")
	// Pre-probe fill on the catalog basis (262144).
	emitter.SetDisplayContextWindow(262_144)
	emitter.ContextFill(15.0, 40_000, 190_000, "ok", "step_1")

	// The LM Studio probe observes the runtime window (32768).
	emitter.SetDisplayContextWindowForModel("qwen/qwen3.6-35b-a3b", 32_768)

	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected re-broadcast ContextFillEventData, got %T", received.Data)
	}
	if data.MaxTokens != 32_768 {
		t.Errorf("re-broadcast MaxTokens = %v, want 32768", data.MaxTokens)
	}
	wantPercent := float64(40_000) / float64(32_768) * 100
	if data.FillPercent != wantPercent {
		t.Errorf("re-broadcast FillPercent = %v, want %v (runtime basis)", data.FillPercent, wantPercent)
	}
	if data.UsedTokens != 40_000 {
		t.Errorf("re-broadcast UsedTokens = %v, want 40000", data.UsedTokens)
	}
	if data.Model != "qwen/qwen3.6-35b-a3b" {
		t.Errorf("re-broadcast Model = %q, want qwen/qwen3.6-35b-a3b", data.Model)
	}

	// A subsequent executor fill on the OLD internal basis is recomputed
	// against the refreshed display window.
	emitter.ContextFill(50.0, 20_000, 25_000, "ok", "step_2")
	data, ok = received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.MaxTokens != 32_768 {
		t.Errorf("post-refresh fill MaxTokens = %v, want 32768", data.MaxTokens)
	}
}

// TestEventEmitterSetDisplayContextWindowForModel_StaleModelDropped verifies
// the model guard: a probe result for a model the user has already switched
// away from must NOT corrupt the current model's display window.
func TestEventEmitterSetDisplayContextWindowForModel_StaleModelDropped(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetLastModel("glm-5.2", "glm")
	emitter.SetDisplayContextWindow(200_000)
	emitter.ContextFill(10.0, 20_000, 180_000, "ok", "")

	// Late probe result for the PREVIOUS model arrives after the switch.
	emitter.SetDisplayContextWindowForModel("qwen/qwen3.6-35b-a3b", 32_768)

	// No re-broadcast, and the display basis stays on the current model's window.
	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.MaxTokens != 200_000 {
		t.Errorf("stale probe corrupted display window: MaxTokens = %v, want 200000", data.MaxTokens)
	}

	emitter.ContextFill(10.0, 20_000, 180_000, "ok", "")
	data, _ = received.Data.(ContextFillEventData)
	if data.MaxTokens != 200_000 {
		t.Errorf("display basis changed by stale probe: MaxTokens = %v, want 200000", data.MaxTokens)
	}
}

// TestEventEmitterSetDisplayContextWindowForModel_NoFillNoRebroadcast verifies
// that when no fill has been reported yet (used == 0, e.g. the probe lands
// before the first LLM call), the window is applied silently without emitting
// a bogus 0%-fill event; the first real ContextFill then uses the corrected
// basis.
func TestEventEmitterSetDisplayContextWindowForModel_NoFillNoRebroadcast(t *testing.T) {
	var received Event
	var emits int
	emit := func(e Event) { received = e; emits++ }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetDisplayContextWindowForModel("qwen/qwen3.6-35b-a3b", 32_768)

	if emits != 0 {
		t.Fatalf("expected no event emission on empty fill cache, got %d", emits)
	}

	emitter.ContextFill(25.0, 8_000, 24_000, "ok", "")
	data, ok := received.Data.(ContextFillEventData)
	if !ok {
		t.Fatalf("expected ContextFillEventData, got %T", received.Data)
	}
	if data.MaxTokens != 32_768 {
		t.Errorf("MaxTokens = %v, want corrected 32768", data.MaxTokens)
	}
}

// TestEventEmitterContextCompactionScaling verifies that compaction before/after
// percentages are scaled from the internal effective-max basis to the display
// (real window) basis so the "compacted from X% to Y%" message is consistent
// with the status bar.
func TestEventEmitterContextCompactionScaling(t *testing.T) {
	var received Event
	emit := func(e Event) { received = e }

	emitter := NewEventEmitter("test-session", emit)
	emitter.SetDisplayContextWindow(1_000_000)
	// Prime the effective-max / display-max cache via ContextFill.
	emitter.ContextFill(85.0, 698_700, 822_000, "emergency", "")

	// Compaction reports 85% → 30% on the internal 822K basis.
	emitter.ContextCompaction(85.0, 30.0, "step_1")

	data, ok := received.Data.(ContextCompactionEventData)
	if !ok {
		t.Fatalf("expected ContextCompactionEventData, got %T", received.Data)
	}
	scale := float64(822_000) / float64(1_000_000) // 0.822
	wantBefore := 85.0 * scale
	wantAfter := 30.0 * scale
	if data.BeforePercent != wantBefore {
		t.Errorf("expected scaled BeforePercent %v, got %v", wantBefore, data.BeforePercent)
	}
	if data.AfterPercent != wantAfter {
		t.Errorf("expected scaled AfterPercent %v, got %v", wantAfter, data.AfterPercent)
	}
}

// TestEventEmitterEmitSessionTokensForwardFill verifies that EmitSessionTokens
// forwards the cached context-window fill (percent + used/max tokens) populated
// by a prior session-root ContextFill, so the status bar can render "N of M".
func TestEventEmitterEmitSessionTokensForwardFill(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	// Populate the session-root fill cache.
	emitter.ContextFill(75.5, 75500, 100000, "compact", "")
	// EmitSessionTokens should forward the cached fill alongside token totals.
	emitter.EmitSessionTokens(1000, 500, "gpt-4", "openai")

	if received.Type != "session_tokens" {
		t.Fatalf("expected type 'session_tokens', got %q", received.Type)
	}

	data, ok := received.Data.(SessionTokensEventData)
	if !ok {
		t.Fatalf("expected SessionTokensEventData data, got %T", received.Data)
	}
	if data.FillPercent != 75.5 {
		t.Errorf("expected FillPercent 75.5, got %v", data.FillPercent)
	}
	if data.UsedTokens != 75500 {
		t.Errorf("expected UsedTokens 75500, got %v", data.UsedTokens)
	}
	if data.MaxTokens != 100000 {
		t.Errorf("expected MaxTokens 100000, got %v", data.MaxTokens)
	}
	if data.SessionInputTokens != 1000 {
		t.Errorf("expected SessionInputTokens 1000, got %v", data.SessionInputTokens)
	}
	if data.SessionOutputTokens != 500 {
		t.Errorf("expected SessionOutputTokens 500, got %v", data.SessionOutputTokens)
	}
}

// TestEventEmitterThreadSafety verifies concurrent calls don't panic.
func TestEventEmitterThreadSafety(t *testing.T) {
	var events []Event
	var mu sync.Mutex
	emit := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)

	var wg sync.WaitGroup
	for i := 0; i < 100; i++ {
		wg.Add(1)
		go func(step int) {
			defer wg.Done()
			emitter.StepStart(step)
			emitter.ToolCall(step, 0, "bash", "echo test", "core")
			emitter.StepComplete(step, time.Second)
		}(i)
	}
	wg.Wait()

	mu.Lock()
	if len(events) != 300 {
		t.Errorf("expected 300 events, got %d", len(events))
	}
	mu.Unlock()
}

// TestEventEmitterAllMethods verifies all interface methods can be called.
func TestEventEmitterAllMethods(t *testing.T) {
	var events []Event
	var mu sync.Mutex
	emit := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)

	// Call all methods
	emitter.Routing("react", "code", "3")
	emitter.PlanGenerated(5, []conductor.PlanStepEvent{{Description: "Step 1", Status: "pending"}})
	emitter.StepStart(1)
	emitter.Thought(1, "I need to think about this", "")
	emitter.ToolCall(1, 0, "bash", "ls", "core")
	emitter.ToolResult(1, 0, 100, "", false)
	emitter.StepComplete(1, time.Second)
	emitter.SubAgentLaunch("step_1", "Do something", "")
	emitter.SubAgentComplete("step_1", true, time.Second, "")
	emitCheckedReflection(t, emitter, &conductor.Reflection{Summary: "Something went wrong", Hypotheses: []string{"Issue found"}})
	emitter.Retry(2, 3)
	emitter.ContextFill(75.5, 75500, 100000, "compact", "step_1")

	mu.Lock()
	if len(events) != 12 {
		t.Errorf("expected 12 events, got %d", len(events))
	}

	// Verify all event types
	expectedTypes := map[string]bool{
		"routing":           false,
		"plan_generated":    false,
		"step_start":        false,
		"thought":           false,
		"tool_call":         false,
		"tool_result":       false,
		"step_complete":     false,
		"subagent_launch":   false,
		"subagent_complete": false,
		"reflection":        false,
		"retry":             false,
		"context_fill":      false,
	}

	for _, e := range events {
		if _, ok := expectedTypes[e.Type]; ok {
			expectedTypes[e.Type] = true
		}
	}

	for typ, found := range expectedTypes {
		if !found {
			t.Errorf("event type %q not found", typ)
		}
	}
	mu.Unlock()
}

// TestEventEmitterWithPlanStepID verifies WithPlanStepID returns a scoped emitter
// that injects plan_step_id into map[string]any event data.
func TestEventEmitterWithPlanStepID(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	scoped := base.WithPlanStepID("step-42")

	// Use the scoped emitter (type-assert to *EventEmitter for method access)
	scopedEmitter, ok := scoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}

	// PlanGenerated emits map[string]any so plan_step_id should be injected
	scopedEmitter.PlanGenerated(2, []conductor.PlanStepEvent{
		{Description: "Do stuff", Status: "pending"},
	})

	if received.SessionID != "test-session" {
		t.Errorf("expected session_id 'test-session', got %q", received.SessionID)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["plan_step_id"] != "step-42" {
		t.Errorf("expected plan_step_id 'step-42', got %v", data["plan_step_id"])
	}
}

// TestEventEmitterWithPlanStepID_NonMapData verifies that when Data is not
// map[string]any, plan_step_id injection is skipped without error.
func TestEventEmitterWithPlanStepID_NonMapData(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	scoped := base.WithPlanStepID("step-99")

	// SubAgentLaunch emits map[string]string (not map[string]any),
	// so plan_step_id injection should be skipped.
	scopedEmitter, ok := scoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}
	scopedEmitter.SubAgentLaunch("step_1", "Install dependencies", "")

	data, ok := received.Data.(map[string]string)
	if !ok {
		t.Fatalf("expected map[string]string data, got %T", received.Data)
	}
	// plan_step_id should NOT be injected because data is map[string]string
	if _, exists := data["plan_step_id"]; exists {
		t.Error("plan_step_id should not be injected into map[string]string data")
	}
}

// TestEventEmitterSetCurrentStepID verifies that SetCurrentStepID dynamically
// injects plan_step_id into subsequent events emitted by the same receiver,
// and that clearing with an empty string stops injection. This is used by the
// inline Conductor execution path to scope executor events to the current
// plan step without creating emitter copies.
func TestEventEmitterSetCurrentStepID(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)

	// Before scoping — no plan_step_id.
	base.Thought(1, "thinking", "")
	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["plan_step_id"]; exists {
		t.Error("plan_step_id should NOT be injected before SetCurrentStepID")
	}

	// After scoping — plan_step_id injected.
	base.SetCurrentStepID("step-inline")
	base.Thought(2, "working", "")
	data, ok = received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["plan_step_id"] != "step-inline" {
		t.Errorf("expected plan_step_id 'step-inline', got %v", data["plan_step_id"])
	}

	// After clearing — no plan_step_id.
	base.SetCurrentStepID("")
	base.Thought(3, "done", "")
	data, ok = received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["plan_step_id"]; exists {
		t.Error("plan_step_id should NOT be injected after SetCurrentStepID('')")
	}
}

// TestEventEmitterSetCurrentStepID_DoesNotAffectScopedCopies verifies that
// SetCurrentStepID on the original emitter does not change the planStepID of
// copies created by WithPlanStepID. Subagent emitters have their own fixed
// scope and must not be affected by the Conductor's dynamic inline scoping.
func TestEventEmitterSetCurrentStepID_DoesNotAffectScopedCopies(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	subScoped := base.WithPlanStepID("step-subagent")
	subEmitter, ok := subScoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}

	// Dynamically scope the original (Conductor inline path).
	base.SetCurrentStepID("step-inline")

	// The subagent copy must still inject its own fixed plan_step_id.
	subEmitter.Thought(1, "subagent work", "")
	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["plan_step_id"] != "step-subagent" {
		t.Errorf("subagent copy should keep its own plan_step_id 'step-subagent', got %v", data["plan_step_id"])
	}

	// The original should use the dynamically-set plan_step_id.
	base.Thought(2, "conductor work", "")
	data, ok = received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["plan_step_id"] != "step-inline" {
		t.Errorf("original should use dynamic plan_step_id 'step-inline', got %v", data["plan_step_id"])
	}
}

// TestEventEmitterPlanStepStart verifies PlanStepStart emits correct event with progress.
func TestEventEmitterPlanStepStart(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanStepStart("step-1", "Install dependencies", "Install deps", "")

	if received.SessionID != "test-session" {
		t.Errorf("expected session_id 'test-session', got %q", received.SessionID)
	}
	if received.Type != "plan_step_start" {
		t.Errorf("expected type 'plan_step_start', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_id"] != "step-1" {
		t.Errorf("expected step_id 'step-1', got %v", data["step_id"])
	}
	if data["description"] != "Install dependencies" {
		t.Errorf("expected description 'Install dependencies', got %v", data["description"])
	}
	// Progress fields should be present
	if data["completed_count"] != 0 {
		t.Errorf("expected completed_count 0, got %v", data["completed_count"])
	}
	if data["current_step_index"] != 0 {
		t.Errorf("expected current_step_index 0, got %v", data["current_step_index"])
	}
	// The additive model key is ABSENT for an empty pin (inline steps /
	// synthesized starts) — the payload shape predates the key.
	if _, present := data["model"]; present {
		t.Errorf("expected no model key for an empty pin, got %v", data["model"])
	}
}

// TestEventEmitterPlanStepStart_ModelBadge verifies the additive `model` key:
// a delegated step's honored profile pin is emitted on plan_step_start so the
// UI can render the same "Forced model" badge as a plain delegate launch.
func TestEventEmitterPlanStepStart_ModelBadge(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanStepStart("step-1", "Review the diff", "Review", "local-llm/qwen3:8b")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["model"] != "local-llm/qwen3:8b" {
		t.Errorf("expected model 'local-llm/qwen3:8b', got %v", data["model"])
	}
	if data["step_id"] != "step-1" {
		t.Errorf("expected step_id 'step-1', got %v", data["step_id"])
	}
}

// TestEventEmitterPlanStepComplete verifies PlanStepComplete emits correct event with progress.
func TestEventEmitterPlanStepComplete(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	duration := 2500 * time.Millisecond
	emitter.PlanStepComplete("step-1", true, duration, "")

	if received.Type != "plan_step_complete" {
		t.Errorf("expected type 'plan_step_complete', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_id"] != "step-1" {
		t.Errorf("expected step_id 'step-1', got %v", data["step_id"])
	}
	if data["success"] != true {
		t.Errorf("expected success true, got %v", data["success"])
	}
	if data["duration"] != int64(2500) {
		t.Errorf("expected duration 2500, got %v", data["duration"])
	}
	// Progress fields should be present
	if data["completed_count"] != 1 {
		t.Errorf("expected completed_count 1, got %v", data["completed_count"])
	}
	if data["current_step_index"] != -1 {
		t.Errorf("expected current_step_index -1, got %v", data["current_step_index"])
	}
}

// TestEventEmitterPlanStepStartDuplicateSuppressed verifies that calling
// PlanStepStart twice for the same step only emits one event.
func TestEventEmitterPlanStepStartDuplicateSuppressed(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanStepStart("step-1", "Do thing", "Do", "")
	emitter.PlanStepStart("step-1", "Do thing again", "Do2", "")

	planStarts := 0
	for _, e := range events {
		if e.Type == "plan_step_start" {
			planStarts++
		}
	}
	if planStarts != 1 {
		t.Errorf("expected 1 plan_step_start event, got %d", planStarts)
	}
}

// TestEventEmitterPlanStepStartAfterPlanGenerated verifies that PlanGenerated
// resets the started-set so steps can start again after a new plan.
func TestEventEmitterPlanStepStartAfterPlanGenerated(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanStepStart("step-1", "First", "F", "")
	emitter.PlanGenerated(1, nil)
	emitter.PlanStepStart("step-1", "Second", "S", "")

	planStarts := 0
	for _, e := range events {
		if e.Type == "plan_step_start" {
			planStarts++
		}
	}
	if planStarts != 2 {
		t.Errorf("expected 2 plan_step_start events (before and after PlanGenerated), got %d", planStarts)
	}
}

// countPlanStepStarts counts plan_step_start events in an accumulated slice.
func countPlanStepStarts(events []Event) int {
	n := 0
	for _, e := range events {
		if e.Type == "plan_step_start" {
			n++
		}
	}
	return n
}

// TestEventEmitterPlanStepStartAfterPauseReEmitted verifies that PlanStepPaused
// releases the step from the started-set so the resumed run's PlanStepStart for
// the re-entered step reaches the UI. The emitter outlives individual runs (one
// instance per session), so without the release the resumed start would be
// suppressed as a duplicate and the plan panel/chat block would stay "paused"
// until the final completion.
func TestEventEmitterPlanStepStartAfterPauseReEmitted(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanGenerated(2, nil)
	emitter.PlanStepStart("step-1", "Do thing", "Do", "")
	emitter.PlanStepPaused("step-1", 1500*time.Millisecond, "")
	emitter.PlanStepStart("step-1", "Do thing", "Do", "") // resumed run re-enters the step

	if got := countPlanStepStarts(events); got != 2 {
		t.Errorf("expected 2 plan_step_start events (pre-pause and post-resume), got %d", got)
	}
}

// TestEventEmitterPlanStepStartAfterFailureReEmitted verifies that a failed
// completion releases the step from the started-set so a later re-run (same-run
// execute_plan retry or a continuable resume re-running failed steps) emits a
// fresh start instead of being suppressed while the step shows "failed".
func TestEventEmitterPlanStepStartAfterFailureReEmitted(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanGenerated(2, nil)
	emitter.PlanStepStart("step-1", "Do thing", "Do", "")
	emitter.PlanStepComplete("step-1", false, time.Second, "boom")
	emitter.PlanStepStart("step-1", "Do thing", "Do", "") // re-run of the failed step

	if got := countPlanStepStarts(events); got != 2 {
		t.Errorf("expected 2 plan_step_start events (initial and re-run), got %d", got)
	}
}

// TestEventEmitterPlanStepStartAfterSuccessStillSuppressed pins the completed
// side of the dedupe: a successful completion does NOT release the step from
// the started-set — re-declared or skipped steps synthesize their own pair, and
// double starts for a still-completed step would only churn the UI.
func TestEventEmitterPlanStepStartAfterSuccessStillSuppressed(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanGenerated(1, nil)
	emitter.PlanStepStart("step-1", "Do thing", "Do", "")
	emitter.PlanStepComplete("step-1", true, time.Second, "")
	emitter.PlanStepStart("step-1", "Do thing again", "Do2", "")

	if got := countPlanStepStarts(events); got != 1 {
		t.Errorf("expected 1 plan_step_start event (success keeps the dedupe), got %d", got)
	}
}

// TestEventEmitterPlanStepPaused verifies PlanStepPaused emits the pause event
// with the pause payload: no "success" field (a pause is not a completion) and
// completed_count untouched (planCompletedSet is only updated by completions).
func TestEventEmitterPlanStepPaused(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.PlanGenerated(2, nil)
	emitter.PlanStepStart("step-1", "Do thing", "Do", "")
	emitter.PlanStepComplete("step-1", true, time.Second, "")
	emitter.PlanStepStart("step-2", "Do more", "More", "")
	emitter.PlanStepPaused("step-2", 2500*time.Millisecond, "user requested pause")

	if received.Type != "plan_step_paused" {
		t.Fatalf("expected type 'plan_step_paused', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["step_id"] != "step-2" {
		t.Errorf("expected step_id 'step-2', got %v", data["step_id"])
	}
	if data["duration"] != int64(2500) {
		t.Errorf("expected duration 2500, got %v", data["duration"])
	}
	if data["error"] != "user requested pause" {
		t.Errorf("expected error 'user requested pause', got %v", data["error"])
	}
	// A pause is not a completion: no success field, completed_count stays 1.
	if _, has := data["success"]; has {
		t.Errorf("plan_step_paused must not carry a success field, got %v", data["success"])
	}
	if data["completed_count"] != 1 {
		t.Errorf("expected completed_count 1 (untouched by the pause), got %v", data["completed_count"])
	}
	if data["current_step_index"] != -1 {
		t.Errorf("expected current_step_index -1, got %v", data["current_step_index"])
	}
}

// TestEventEmitterAssistantChunk verifies AssistantChunk emits correct event.
func TestEventEmitterAssistantChunk(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.AssistantChunk("Hello, how can")

	if received.Type != "assistant_chunk" {
		t.Errorf("expected type 'assistant_chunk', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["content"] != "Hello, how can" {
		t.Errorf("expected content 'Hello, how can', got %v", data["content"])
	}
}

// TestEventEmitterAssistantDone verifies AssistantDone emits correct event.
func TestEventEmitterAssistantDone(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.AssistantDone("Full response content", 150, 200)

	if received.Type != "assistant_done" {
		t.Errorf("expected type 'assistant_done', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["content"] != "Full response content" {
		t.Errorf("expected content 'Full response content', got %v", data["content"])
	}
	if data["input_tokens"] != 150 {
		t.Errorf("expected input_tokens 150, got %v", data["input_tokens"])
	}
	if data["output_tokens"] != 200 {
		t.Errorf("expected output_tokens 200, got %v", data["output_tokens"])
	}
}

// TestEventEmitterService verifies Service emits correct event.
func TestEventEmitterService(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.Service("Context compaction triggered")

	if received.Type != "service" {
		t.Errorf("expected type 'service', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["content"] != "Context compaction triggered" {
		t.Errorf("expected content 'Context compaction triggered', got %v", data["content"])
	}
}

// TestEventEmitterServiceWithMeta verifies ServiceWithMeta emits correct event with metadata.
func TestEventEmitterServiceWithMeta(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	meta := map[string]any{
		"compaction_type": "sliding",
		"tokens_freed":    5000,
	}
	emitter.ServiceWithMeta("Compaction complete", meta)

	if received.Type != "service" {
		t.Errorf("expected type 'service', got %q", received.Type)
	}

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["content"] != "Compaction complete" {
		t.Errorf("expected content 'Compaction complete', got %v", data["content"])
	}
	if data["compaction_type"] != "sliding" {
		t.Errorf("expected compaction_type 'sliding', got %v", data["compaction_type"])
	}
	if data["tokens_freed"] != 5000 {
		t.Errorf("expected tokens_freed 5000, got %v", data["tokens_freed"])
	}
}

// TestEventEmitterServiceWithMeta_NilMeta verifies ServiceWithMeta works with nil metadata.
func TestEventEmitterServiceWithMeta_NilMeta(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ServiceWithMeta("Simple service msg", nil)

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]interface{} data, got %T", received.Data)
	}
	if data["content"] != "Simple service msg" {
		t.Errorf("expected content 'Simple service msg', got %v", data["content"])
	}
}

// TestEventEmitterWithRetryAttempt verifies WithRetryAttempt returns a scoped emitter
// that injects retry_attempt into map[string]any event data.
func TestEventEmitterWithRetryAttempt(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	scoped := base.WithRetryAttempt(2)

	scopedEmitter, ok := scoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithRetryAttempt")
	}

	// ToolCall emits map[string]any so retry_attempt should be injected
	scopedEmitter.ToolCall(1, 0, "bash", "echo test", "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["retry_attempt"] != 2 {
		t.Errorf("expected retry_attempt 2, got %v", data["retry_attempt"])
	}
}

// TestEventEmitterWithRetryAttempt_ZeroOmitted verifies retry_attempt is not injected when 0.
func TestEventEmitterWithRetryAttempt_ZeroOmitted(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	// No WithRetryAttempt call; retryAttempt defaults to 0
	base.ToolCall(1, 0, "bash", "echo test", "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["retry_attempt"]; exists {
		t.Error("retry_attempt should not be present when retryAttempt is 0")
	}
}

// TestEventEmitterToolCallID verifies ToolCall events contain tool_call_id and
// ToolResult events contain the matching tool_call_id.
func TestEventEmitterToolCallID(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ToolCall(1, 0, "bash", "ls -la", "core")
	emitter.ToolResult(1, 0, 100, "file listing", false)

	if len(events) != 2 {
		t.Fatalf("expected 2 events, got %d", len(events))
	}

	// Verify ToolCall has tool_call_id
	callData, ok := events[0].Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", events[0].Data)
	}
	toolCallID, ok := callData["tool_call_id"].(string)
	if !ok || toolCallID == "" {
		t.Fatal("expected non-empty tool_call_id in tool_call event")
	}

	// Verify ToolResult has matching tool_call_id
	resultData, ok := events[1].Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", events[1].Data)
	}
	resultToolCallID, ok := resultData["tool_call_id"].(string)
	if !ok || resultToolCallID == "" {
		t.Fatal("expected non-empty tool_call_id in tool_result event")
	}
	if resultToolCallID != toolCallID {
		t.Errorf("tool_call_id mismatch: call=%q result=%q", toolCallID, resultToolCallID)
	}
}

// TestEventEmitterToolCallID_UniquePerCall verifies different (stepNum, callIdx)
// pairs get different tool_call_id values.
func TestEventEmitterToolCallID_UniquePerCall(t *testing.T) {
	var events []Event
	emit := func(e Event) {
		events = append(events, e)
	}

	emitter := NewEventEmitter("test-session", emit)
	emitter.ToolCall(1, 0, "bash", "ls", "core")
	emitter.ToolCall(1, 1, "bash", "pwd", "core")
	emitter.ToolCall(2, 0, "bash", "cat", "core")

	ids := make(map[string]bool)
	for _, evt := range events {
		data, ok := evt.Data.(map[string]any)
		if !ok {
			t.Fatal("expected Data to be map[string]any")
		}
		id, ok := data["tool_call_id"].(string)
		if !ok {
			t.Fatal("expected tool_call_id to be string")
		}
		if ids[id] {
			t.Errorf("duplicate tool_call_id: %q", id)
		}
		ids[id] = true
	}
	if len(ids) != 3 {
		t.Errorf("expected 3 unique IDs, got %d", len(ids))
	}
}

// TestEventEmitterToolCallID_SharedAcrossScopes verifies scoped copies share the
// same counter so IDs are globally unique within a session.
func TestEventEmitterToolCallID_SharedAcrossScopes(t *testing.T) {
	var events []Event
	var mu sync.Mutex
	emit := func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	}

	base := NewEventEmitter("test-session", emit)

	// Create scoped copies
	stepScoped, ok := base.WithPlanStepID("step-1").(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}
	retryScoped, ok := base.WithRetryAttempt(2).(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithRetryAttempt")
	}

	// Emit from different scopes
	base.ToolCall(1, 0, "bash", "ls", "core")
	stepScoped.ToolCall(1, 0, "bash", "pwd", "core")
	retryScoped.ToolCall(1, 0, "bash", "cat", "core")

	mu.Lock()
	defer mu.Unlock()

	ids := make(map[string]bool)
	for _, evt := range events {
		data, ok := evt.Data.(map[string]any)
		if !ok {
			t.Fatal("expected Data to be map[string]any")
		}
		id, ok := data["tool_call_id"].(string)
		if !ok {
			t.Fatal("expected tool_call_id to be string")
		}
		if ids[id] {
			t.Errorf("duplicate tool_call_id across scopes: %q", id)
		}
		ids[id] = true
	}
	if len(ids) != 3 {
		t.Errorf("expected 3 unique IDs across scopes, got %d", len(ids))
	}
}

// TestEventEmitterToolResult_NoToolCallID verifies ToolResult without prior
// ToolCall omits tool_call_id rather than including empty string.
func TestEventEmitterToolResult_NoToolCallID(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	emitter := NewEventEmitter("test-session", emit)
	// Call ToolResult without prior ToolCall for this (step, callIdx)
	emitter.ToolResult(99, 0, 50, "orphan result", false)

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if _, exists := data["tool_call_id"]; exists {
		t.Error("tool_call_id should not be present when no prior ToolCall was made")
	}
}

// TestEventEmitterToolCallIDSink verifies that the post-ToolCall sink receives
// the tool name and the exact tool_call_id emitted in the tool_call event. The
// Manager uses this to let the desktop confirm callback attach the matching
// tool_call_id to the tool_confirm payload.
func TestEventEmitterToolCallIDSink(t *testing.T) {
	var events []Event
	emit := func(e Event) { events = append(events, e) }
	emitter := NewEventEmitter("test-session", emit)

	var sinkTool, sinkID string
	emitter.SetToolCallIDSink(func(tool, toolCallID string) {
		sinkTool, sinkID = tool, toolCallID
	})

	emitter.ToolCall(1, 0, "bash_exec", `{"command":"ls"}`, "core")

	if sinkTool != "bash_exec" {
		t.Errorf("sink tool = %q, want bash_exec", sinkTool)
	}
	data, ok := events[0].Data.(map[string]any)
	if !ok {
		t.Fatal("expected map[string]any data")
	}
	eventID, _ := data["tool_call_id"].(string)
	if sinkID == "" {
		t.Fatal("sink did not receive a tool_call_id")
	}
	if sinkID != eventID {
		t.Errorf("sink id %q != event tool_call_id %q", sinkID, eventID)
	}
}

// TestEventEmitterToolCallIDSink_NoSink verifies ToolCall is a no-op (no panic)
// when no sink is registered.
func TestEventEmitterToolCallIDSink_NoSink(t *testing.T) {
	emit := func(Event) {}
	emitter := NewEventEmitter("test-session", emit)
	// No SetToolCallIDSink — must not panic.
	emitter.ToolCall(1, 0, "bash", "ls", "core")
}

// TestEventEmitterWithRetryAttempt_PreservedByWithPlanStepID verifies that
// retryAttempt is preserved when creating a plan-step-scoped copy.
func TestEventEmitterWithRetryAttempt_PreservedByWithPlanStepID(t *testing.T) {
	var received Event
	emit := func(e Event) {
		received = e
	}

	base := NewEventEmitter("test-session", emit)
	retryScoped := base.WithRetryAttempt(3)

	// Now scope by plan step — retryAttempt should be preserved
	retryEmitter, ok := retryScoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithRetryAttempt")
	}
	stepScoped := retryEmitter.WithPlanStepID("step-42")

	stepEmitter, ok := stepScoped.(*EventEmitter)
	if !ok {
		t.Fatal("expected *EventEmitter from WithPlanStepID")
	}

	stepEmitter.ToolCall(1, 0, "bash", "echo test", "core")

	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("expected map[string]any data, got %T", received.Data)
	}
	if data["plan_step_id"] != "step-42" {
		t.Errorf("expected plan_step_id 'step-42', got %v", data["plan_step_id"])
	}
	if data["retry_attempt"] != 3 {
		t.Errorf("expected retry_attempt 3, got %v", data["retry_attempt"])
	}
}
