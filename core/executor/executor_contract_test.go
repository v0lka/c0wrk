package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// ============================================================================
// Builtin-level contract-rejection tracker (checkContractRejections)
//
// ErrorKind=invalid_call results that are neither parse errors nor
// schema-validation rejections — a builtin's own argument contract rejecting
// the input — previously produced no escalating remedy: the model saw the
// same rejection text repeatedly with no escalation and no quote of what
// actually arrived. These tests pin the tracker: escalating nudge quoting
// the rejection and the raw arguments, class ownership (parse/validation/
// legacy do not count), per-tool streak keying, and the abort ladder.
// ============================================================================

// contractRejectAction is the tool call shape used across the tracker tests.
func contractRejectAction() llm.ToolCall {
	return llm.ToolCall{
		ID:    "call_1",
		Name:  "update_checklist",
		Input: json.RawMessage(`{"todo_list":"[\"- [ ] A\"]"}`),
	}
}

// contractRejection is the builtin-level invalid_call rejection used across
// the tracker tests (the shape from the field: update_checklist's format
// validation rejecting a double-encoded todo_list).
func contractRejection() tools.ToolResult {
	return tools.InvalidCallResult("Invalid checklist format. line 1: each non-empty line must be a checkbox item starting with '- [ ] ' or '- [x] '.")
}

// TestContractRejectionNudge_EscalatesAndQuotes pins the nudge itself:
// consecutive contract rejections append the escalating hint quoting the
// tool's own rejection text and the raw arguments as sent; a success resets
// the tracker; an execution-class error neither counts nor resets.
func TestContractRejectionNudge_EscalatesAndQuotes(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 0})
	exec.emitter = &NoopEvents{}
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()
	action := contractRejectAction()
	rejection := contractRejection()

	for i := 1; i <= 3; i++ {
		got, act, execResult, err := exec.checkContractRejections(context.Background(), action, 0, rejection.Content, rejection, state, cw)
		if err != nil || execResult != nil || act != actionNone {
			t.Fatalf("rejection %d must pass through: act=%v execResult=%v err=%v", i, act, execResult, err)
		}
		if !strings.Contains(got, fmt.Sprintf("rejected your call arguments %d times in a row", i)) {
			t.Errorf("rejection %d must append the escalating nudge, got %q", i, got)
		}
		if !strings.Contains(got, "Invalid checklist format. line 1") {
			t.Errorf("nudge must quote the tool's own rejection text, got %q", got)
		}
		if !strings.Contains(got, `"todo_list"`) {
			t.Errorf("nudge must quote the raw arguments as sent, got %q", got)
		}
		if !strings.Contains(got, "(truncated to ~300 chars)") {
			t.Errorf("nudge must bound the raw-arguments excerpt, got %q", got)
		}
	}

	// A subsequent success resets the tracker.
	if _, _, _, err := exec.checkContractRejections(context.Background(), action, 0, "ok result", tools.ToolResult{Content: "ok"}, state, cw); err != nil {
		t.Fatalf("unexpected error on success: %v", err)
	}
	if exec.consecutiveContractRejectCount != 0 || exec.consecutiveContractRejectTool != "" {
		t.Errorf("success must reset the tracker, got tool=%q count=%d", exec.consecutiveContractRejectTool, exec.consecutiveContractRejectCount)
	}

	// An execution-class error neither counts nor resets.
	execErr := tools.ToolResult{Content: "boom", IsError: true, ErrorKind: tools.ToolErrorExecution}
	if _, _, _, err := exec.checkContractRejections(context.Background(), action, 0, execErr.Content, execErr, state, cw); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if exec.consecutiveContractRejectCount != 0 {
		t.Errorf("execution error must not count toward the contract streak, got %d", exec.consecutiveContractRejectCount)
	}
}

// TestContractRejectionOwnership pins the class decomposition: parse-error
// and schema-validation observations belong to their own trackers and must
// NOT count toward the contract tracker; a legacy ErrorResult (ErrorKind "")
// is unclassified and must not count either. Owned observations pass through
// unmodified — no nudge, no counting.
func TestContractRejectionOwnership(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})
	exec.emitter = &NoopEvents{}
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()
	action := contractRejectAction()

	tests := []struct {
		name   string
		result tools.ToolResult
	}{
		{"parse error", tools.InvalidCallResult("failed to parse input: unexpected end of JSON input")},
		{"schema validation", tools.InvalidCallResult(`input for "update_checklist" is invalid: missing required parameter "todo_list"; Required parameters: todo_list (string). Minimal example: {"todo_list":"<string>"}`)},
		{"tool not found", tools.InvalidCallResult("tool not found: functions.echo")},
		{"legacy error", tools.ErrorResult("boom")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, act, execResult, err := exec.checkContractRejections(context.Background(), action, 0, tt.result.Content, tt.result, state, cw)
			if err != nil || act != actionNone || execResult != nil {
				t.Fatalf("must pass through untouched: act=%v execResult=%v err=%v", act, execResult, err)
			}
			if got != tt.result.Content {
				t.Errorf("observation must pass through unmodified, got %q", got)
			}
			if exec.consecutiveContractRejectCount != 0 {
				t.Errorf("%s must not count toward the contract streak, got %d", tt.name, exec.consecutiveContractRejectCount)
			}
		})
	}
}

// TestContractRejectionPerToolStreaks pins the per-tool keying: rejections of
// DIFFERENT tools are separate streaks (switching tools restarts the count),
// mirroring the parse-error tracker.
func TestContractRejectionPerToolStreaks(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 5})
	exec.emitter = &NoopEvents{}
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()
	rejection := contractRejection()

	toolA := llm.ToolCall{ID: "call_a1", Name: "tool_a", Input: json.RawMessage(`{"x":1}`)}
	toolB := llm.ToolCall{ID: "call_b1", Name: "tool_b", Input: json.RawMessage(`{"y":2}`)}

	// Two rejections of tool A: streak of 2.
	for i := 1; i <= 2; i++ {
		got, _, _, err := exec.checkContractRejections(context.Background(), toolA, 0, rejection.Content, rejection, state, cw)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !strings.Contains(got, fmt.Sprintf("%d times in a row", i)) {
			t.Errorf("rejection %d of tool A must carry its streak count, got %q", i, got)
		}
	}

	// Switching to tool B restarts the streak at 1.
	got, _, _, err := exec.checkContractRejections(context.Background(), toolB, 0, rejection.Content, rejection, state, cw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, "1 times in a row") || !strings.Contains(got, "'tool_b'") {
		t.Errorf("tool B rejection must start its own streak naming tool_b, got %q", got)
	}

	// Back to tool A: a fresh streak again.
	got, _, _, err = exec.checkContractRejections(context.Background(), toolA, 0, rejection.Content, rejection, state, cw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(got, "1 times in a row") {
		t.Errorf("returning to tool A must restart its streak, got %q", got)
	}
	if exec.consecutiveContractRejectCount != 1 || exec.consecutiveContractRejectTool != "tool_a" {
		t.Errorf("tracker keyed on tool_a at 1, got tool=%q count=%d", exec.consecutiveContractRejectTool, exec.consecutiveContractRejectCount)
	}
}

// TestContractRejectionBreaker_AbortOnDeny pins the abort ladder: the third
// consecutive same-tool rejection trips the breaker (threshold 3); with the
// step-limit hook denying, the run stops unfinished with the abort summary.
func TestContractRejectionBreaker_AbortOnDeny(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})
	exec.emitter = &NoopEvents{}
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()
	action := contractRejectAction()
	rejection := contractRejection()

	for i := 1; i <= 2; i++ {
		if _, act, execResult, err := exec.checkContractRejections(context.Background(), action, 0, rejection.Content, rejection, state, cw); err != nil || act != actionNone || execResult != nil {
			t.Fatalf("rejection %d must pass through: act=%v execResult=%v err=%v", i, act, execResult, err)
		}
	}
	got, act, execResult, err := exec.checkContractRejections(context.Background(), action, 0, rejection.Content, rejection, state, cw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if act != actionNone || execResult == nil {
		t.Fatalf("third rejection must abort: act=%v execResult=%v", act, execResult)
	}
	if execResult.Finished {
		t.Error("contract-rejection abort is an unfinished stop, Finished must be false")
	}
	if !strings.Contains(execResult.Output, "Aborted: tool 'update_checklist' failed its input contract 3 times consecutively") {
		t.Errorf("abort output mismatch: %q", execResult.Output)
	}
	if got != rejection.Content {
		t.Errorf("abort must return the rejection observation unmodified, got %q", got)
	}
}

// TestContractRejectionBreaker_OnStepLimitReprieve pins the reprieve arm:
// StepLimitAllowOnce resets the count, appends the acknowledgment nudge and
// breaks the loop without aborting.
func TestContractRejectionBreaker_OnStepLimitReprieve(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})
	exec.emitter = &NoopEvents{}
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(ctx context.Context, stepNum, effectiveMaxSteps int, reason string) (StepLimitResponse, error) {
		if !strings.Contains(reason, "failed its input contract") {
			t.Errorf("reprieve reason must name the contract failure: %q", reason)
		}
		return StepLimitAllowOnce, nil
	}})
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()
	action := contractRejectAction()
	rejection := contractRejection()

	for i := 1; i <= 2; i++ {
		if _, _, _, err := exec.checkContractRejections(context.Background(), action, 0, rejection.Content, rejection, state, cw); err != nil {
			t.Fatalf("rejection %d must pass through: %v", i, err)
		}
	}
	_, act, execResult, err := exec.checkContractRejections(context.Background(), action, 0, rejection.Content, rejection, state, cw)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if execResult != nil || act != actionBreak || !state.circuitBreakerTriggered {
		t.Fatalf("reprieve must break the loop without aborting: act=%v execResult=%v triggered=%v", act, execResult, state.circuitBreakerTriggered)
	}
	if exec.consecutiveContractRejectCount != 0 {
		t.Errorf("count = %d after the reprieve, want 0 (reset)", exec.consecutiveContractRejectCount)
	}
	last := state.allSteps[len(state.allSteps)-1]
	if !strings.Contains(last.UserNudge, "contract-rejection circuit breaker") || !strings.Contains(last.UserNudge, "ONE more chance") {
		t.Errorf("reprieve nudge mismatch: %q", last.UserNudge)
	}
}

// TestContractRejectionPipeline pins the full single-call wiring: a mock tool
// returning a builtin-level invalid_call rejection twice produces the
// escalating nudge on the step observation (with the rejection text and the
// raw arguments quoted) and the contract_reject_nudge diagnostic, while the
// tool itself still executes on every call.
func TestContractRejectionPipeline(t *testing.T) {
	diags := newDiagCapture()
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = contractRejection()
	cfg := CircuitBreakerConfig{
		// Repeat detection disabled to isolate the contract tracker.
		RepeatNudgeThreshold: 0,
		RepeatAbortThreshold: 0,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, cfg)

	input := json.RawMessage(`{"todo_list":"[\"- [ ] A\"]"}`)
	resp := llmResponseWithToolCall("Updating the checklist", "update_checklist", input)
	action := resp.Message.ToolCalls[0]
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	for i := 1; i <= 2; i++ {
		if execResult, act, err := exec.processSingleToolCall(context.Background(), action, 0, resp.Message.ToolCalls, resp, "thinking", state, cw); err != nil || act != actionNone || execResult != nil {
			t.Fatalf("call %d must pass through: act=%v execResult=%v err=%v", i, act, execResult, err)
		}
		step := state.allSteps[len(state.allSteps)-1]
		if !step.IsError {
			t.Fatalf("call %d step must be an error step", i)
		}
		if !strings.Contains(step.Observation, fmt.Sprintf("rejected your call arguments %d times in a row", i)) {
			t.Errorf("call %d observation must carry the escalating nudge, got %q", i, step.Observation)
		}
		if !strings.Contains(step.Observation, `"todo_list"`) {
			t.Errorf("call %d observation must quote the raw arguments, got %q", i, step.Observation)
		}
	}
	if !diags.found["contract_reject_nudge"] {
		t.Errorf("contract_reject_nudge diagnostic must be emitted, got %v", diags.found)
	}
	if len(mockTools.calls) != 2 {
		t.Errorf("the tool must still execute on every call, got %d executions", len(mockTools.calls))
	}
}

// TestExecutor_Run_ContractRejection_Abort_StepLimitAllowAlways pins the
// disable arm, mirroring the sibling breakers' AllowAlways run tests
// (TestExecutor_Run_ConsecutiveParseErrors_Abort_StepLimitAllowAlways and
// friends): the third consecutive same-tool contract rejection trips the
// breaker, the step-limit hook overrides it once (AllowAlways), and the run
// continues past the remaining rejections — executing every call without a
// second trip — and finishes normally with the override nudge on the
// trajectory.
func TestExecutor_Run_ContractRejection_Abort_StepLimitAllowAlways(t *testing.T) {
	responses := make([]*llm.ChatResponse, 5)
	for i := 0; i < 4; i++ {
		responses[i] = llmResponseWithToolCall(
			fmt.Sprintf("attempt %d", i+1),
			"update_checklist",
			json.RawMessage(fmt.Sprintf(`{"todo_list":"[\"- [ ] A%d\"]"}`, i+1)),
		)
	}
	responses[4] = llmResponseFinish("done", "completed")

	mockLLM := &mockLLMCaller{responses: responses}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = contractRejection()

	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})

	callCount := 0
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(ctx context.Context, currentStep int, maxSteps int, reason string) (StepLimitResponse, error) {
		callCount++
		return StepLimitAllowAlways, nil
	}})

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{
		{Name: "update_checklist", Description: "update the checklist", Source: "core"},
	}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true after AllowAlways → finish")
	}
	if callCount != 1 {
		t.Errorf("expected OnStepLimit to be called once (breaker disabled after AllowAlways), got %d", callCount)
	}
	if len(mockTools.calls) != 4 {
		t.Errorf("expected all 4 failing calls to execute, got %d", len(mockTools.calls))
	}
	overrideSeen := false
	for _, step := range result.Steps {
		if strings.Contains(step.UserNudge, "overridden the contract-rejection circuit breaker") {
			overrideSeen = true
		}
	}
	if !overrideSeen {
		t.Error("AllowAlways must append the override nudge to the trajectory")
	}
}
