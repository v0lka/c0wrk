package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// ============================================================================
// Graceful completion at the step-limit boundary
//
// A finish intercepted by a checklist gate (Enf-1/Enf-2) records its answer
// in runState.pendingFinishAnswer. When the budget then runs out at the
// step-limit boundary — a StepLimitDeny, or an OnStepLimit callback error —
// the recorded answer completes the run successfully (Finished=true) with
// the checklist auto-closed, instead of a partial, empty-output result.
// Breaker denials (truncation, parse errors, …) are never salvaged; a deny
// without a pending answer stays a resumable partial; a later finish-guard
// rejection invalidates the pending answer so the guard is never bypassed.
// ============================================================================

// salvageSearchDescriptor is the non-finish tool used to burn budgeted steps.
var salvageSearchDescriptor = tools.ToolDescriptor{Name: "search", Description: "search", Source: "core"}

// salvageResponses builds the response sequence for the salvage scenario: a
// dirty checklist, the finish the Enf-2 gate intercepts (below the budget
// edge, so the gate is active), and a follow-up non-finish step that burns
// the last budgeted step — leaving no room for the checklist retry.
func salvageResponses() []*llm.ChatResponse {
	return []*llm.ChatResponse{
		llmResponseWithToolCall("Updating checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B")),
		llmResponseFinish("Wrapping up", "Final answer text"),
		llmResponseWithToolCall("More work", "search", json.RawMessage(`{"q":"x"}`)),
	}
}

// newSalvageExecutor builds an executor over salvageResponses with the
// update_checklist canned observation reporting 1/2 done (one unchecked item).
func newSalvageExecutor(t *testing.T, maxSteps int, diags *diagCapture, responses []*llm.ChatResponse, hitl HITLHandler) *Executor {
	t.Helper()
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/2 done."}
	exec := newExecutorDefaultHITL(&mockLLMCaller{responses: responses}, mockTools, &mockTokenCounter{}, maxSteps, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.SetHITLHandler(hitl)
	return exec
}

// TestExecutor_BudgetDeny_AfterInterceptedFinish_GracefulCompletion: a
// finish intercepted by Enf-2 whose answer is still pending when the host
// denies a step extension completes the run with that answer (Finished=true)
// and auto-closes the checklist.
func TestExecutor_BudgetDeny_AfterInterceptedFinish_GracefulCompletion(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newSalvageExecutor(t, 3, diags, salvageResponses(), &testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor(), salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Errorf("expected Finished=true at the deny boundary with a pending intercepted finish, got Finished=false (output %q)", result.Output)
	}
	if result.Output != "Final answer text" {
		t.Errorf("expected the intercepted finish's answer as output, got %q", result.Output)
	}
	if !diags.has("graceful_completion_at_boundary") {
		t.Error("expected graceful_completion_at_boundary diagnostic")
	}
	if !diags.has("checklist_autocompleted_at_finish") {
		t.Error("expected the salvage to auto-close the checklist (checklist_autocompleted_at_finish)")
	}
	if capture.calls != 1 {
		t.Fatalf("expected exactly one StepTodoUpdate call from the auto-close, got %d", capture.calls)
	}
	if !capture.allChecked() {
		t.Errorf("expected all checklist items closed by the salvage, got %+v", capture.items)
	}
	if len(capture.items) != 2 || capture.items[0].Text != "A" || capture.items[1].Text != "B" {
		t.Errorf("expected original item texts preserved in order, got %+v", capture.items)
	}
}

// TestExecutor_OnStepLimitError_AfterInterceptedFinish_GracefulCompletion:
// the error branch of the boundary OnStepLimit call salvages the same way —
// the run ends successfully with the pending answer instead of the empty
// partial, and the callback error is not propagated (deny-by-error as
// before).
func TestExecutor_OnStepLimitError_AfterInterceptedFinish_GracefulCompletion(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newSalvageExecutor(t, 3, diags, salvageResponses(), &testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, errors.New("callback failure")
	}})

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor(), salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("callback error must not propagate out of Run, got: %v", err)
	}
	if !result.Finished {
		t.Errorf("expected Finished=true on the error-branch salvage, got Finished=false (output %q)", result.Output)
	}
	if result.Output != "Final answer text" {
		t.Errorf("expected the intercepted finish's answer as output, got %q", result.Output)
	}
	if !diags.has("graceful_completion_at_boundary") {
		t.Error("expected graceful_completion_at_boundary diagnostic on the error branch")
	}
	if !diags.has("checklist_autocompleted_at_finish") {
		t.Error("expected the salvage to auto-close the checklist on the error branch")
	}
	if capture.calls != 1 || !capture.allChecked() {
		t.Errorf("expected exactly one all-checked auto-close call, got calls=%d items=%+v", capture.calls, capture.items)
	}
}

// TestExecutor_BudgetDeny_WithoutPendingFinish_StaysPartial: a deny with no
// intercepted finish keeps the historical behavior — a partial,
// empty-output, Finished=false result (a resumable checkpoint) — and never
// emits the salvage diagnostic.
func TestExecutor_BudgetDeny_WithoutPendingFinish_StaysPartial(t *testing.T) {
	diags := newDiagCapture()
	responses := []*llm.ChatResponse{
		llmResponseWithToolCall("searching 1", "search", json.RawMessage(`{"q":"1"}`)),
		llmResponseWithToolCall("searching 2", "search", json.RawMessage(`{"q":"2"}`)),
	}
	exec := newSalvageExecutor(t, 2, diags, responses, &testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Finished {
		t.Error("expected Finished=false — deny without a pending finish must stay partial")
	}
	if result.Output != "" {
		t.Errorf("expected empty output, got %q", result.Output)
	}
	if len(result.Steps) == 0 {
		t.Error("expected the trajectory preserved for resumption")
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("graceful_completion_at_boundary must not fire without a pending intercepted finish")
	}
}

// TestExecutor_OnStepLimitError_WithoutPendingFinish_StaysPartial: the
// error branch without a pending answer keeps the historical empty partial
// result.
func TestExecutor_OnStepLimitError_WithoutPendingFinish_StaysPartial(t *testing.T) {
	diags := newDiagCapture()
	responses := []*llm.ChatResponse{
		llmResponseWithToolCall("searching 1", "search", json.RawMessage(`{"q":"1"}`)),
		llmResponseWithToolCall("searching 2", "search", json.RawMessage(`{"q":"2"}`)),
	}
	exec := newSalvageExecutor(t, 2, diags, responses, &testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, errors.New("callback failure")
	}})

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("callback error must not propagate out of Run, got: %v", err)
	}
	if result.Finished {
		t.Error("expected Finished=false — boundary callback error without a pending finish must stay partial")
	}
	if result.Output != "" {
		t.Errorf("expected empty output, got %q", result.Output)
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("graceful_completion_at_boundary must not fire without a pending intercepted finish")
	}
}

// TestExecutor_BudgetDeny_GuardRejection_InvalidatesPendingAnswer: a finish
// the guard rejects AFTER an intercepted one clears the pending answer — the
// deny boundary must not complete the run past the precondition the guard
// just enforced.
func TestExecutor_BudgetDeny_GuardRejection_InvalidatesPendingAnswer(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	responses := []*llm.ChatResponse{
		llmResponseWithToolCall("Updating checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B")),
		llmResponseFinish("Wrapping up", "Final answer text"), // Enf-2 intercept → recorded
		llmResponseFinish("Second attempt", "Later answer"),   // guard rejects → cleared
		llmResponseWithToolCall("More work", "search", json.RawMessage(`{"q":"x"}`)),
	}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/2 done."}
	exec := newExecutorDefaultHITL(&mockLLMCaller{responses: responses}, mockTools, &mockTokenCounter{}, 4, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	finishCalls := 0
	exec.SetFinishGuard(func(ctx context.Context) error {
		finishCalls++
		if finishCalls >= 2 {
			return errors.New("delegations still running")
		}
		return nil
	})
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor(), salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Finished {
		t.Error("expected Finished=false — a guard-rejected finish must invalidate the pending answer")
	}
	if result.Output != "" {
		t.Errorf("expected empty output, got %q", result.Output)
	}
	if !diags.has("finish_guard_rejected") {
		t.Error("expected finish_guard_rejected diagnostic for the second finish attempt")
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("the deny boundary must not salvage an answer the guard invalidated")
	}
	if capture.calls != 0 {
		t.Errorf("expected no auto-close when the salvage is invalidated, got %d calls", capture.calls)
	}
}

// TestExecutor_TruncationBreakerDeny_DoesNotSalvagePendingAnswer: the
// circuit-breaker call site of OnStepLimit (truncation abort) ignores a
// pending intercepted-finish answer — a pathological-run denial aborts, it
// does not become a graceful completion.
func TestExecutor_TruncationBreakerDeny_DoesNotSalvagePendingAnswer(t *testing.T) {
	cfg := CircuitBreakerConfig{
		RepeatNudgeThreshold:         3,
		RepeatAbortThreshold:         4,
		TruncationAbortThreshold:     2,
		ParseErrorAbortThreshold:     3,
		FruitlessNudgeThreshold:      50,
		FruitlessAbortThreshold:      60,
		FruitlessMaxResultLen:        32,
		SameToolRepeatNudgeThreshold: 50,
		SameToolRepeatAbortThreshold: 60,
		SameToolResultSizeDelta:      64,
	}
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, cfg)
	exec.consecutiveTruncationCount = 2
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(ctx context.Context, stepNum, effectiveMaxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	resp := &llm.ChatResponse{
		Message: llm.Message{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{
				{ID: "call_1", Name: "search", Input: []byte(`{"query":"test"}`)},
			},
		},
		Usage: llm.TokenUsage{InputTokens: 100, OutputTokens: 50},
	}
	state := &runState{effectiveMaxSteps: 10, pendingFinishAnswer: "salvage-me"}
	result, act := exec.handleTruncationStopReason(context.Background(), resp, "thinking", state, newMockContextManager())
	if result == nil {
		t.Fatal("expected non-nil result for truncation abort with StepLimitDeny")
	}
	if result.Finished {
		t.Error("breaker deny must not salvage the pending answer into a finished run")
	}
	if result.Output == "salvage-me" {
		t.Error("breaker deny output must not be the pending intercepted answer")
	}
	if act != actionNone {
		t.Errorf("expected actionNone, got %v", act)
	}
	if state.finishResult != nil {
		t.Error("breaker deny must not set a graceful finishResult on the run state")
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("graceful_completion_at_boundary must not fire at a breaker site")
	}
}

// TestExecutor_Enf1Intercept_RecordsPendingFinishAnswer: the Enf-1
// (missing checklist) intercept records the guard-passed answer too, so a
// later boundary deny can salvage it.
func TestExecutor_Enf1Intercept_RecordsPendingFinishAnswer(t *testing.T) {
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	state := &runState{effectiveMaxSteps: 10, stepNum: 4, checklistAvailable: true}
	for i := 0; i < checklistTrivialThreshold+1; i++ {
		state.allSteps = append(state.allSteps, Step{
			Action:      llm.ToolCall{Name: "search", Input: json.RawMessage(`{"q":"x"}`)},
			Observation: "ok",
		})
	}
	resp := llmResponseFinish("Wrapping up", "Enf1 answer")
	act := exec.handleFinishCall(autocloseTestContext(nil), resp.Message.ToolCalls[0], 0, 0, true, resp, "Wrapping up", 1, state, newMockContextManager())
	if act != actionBreak {
		t.Errorf("expected actionBreak from the Enf-1 intercept, got %v", act)
	}
	if !diags.has("checklist_gate_nudge") {
		t.Error("expected checklist_gate_nudge diagnostic from Enf-1")
	}
	if state.pendingFinishAnswer != "Enf1 answer" {
		t.Errorf("expected the Enf-1 intercept to record the pending answer, got %q", state.pendingFinishAnswer)
	}
}

// TestExecutor_GracefulSalvage_MarksAnswerInSteps: the salvaged result
// carries the full trajectory and the answer as its output — a consumer can
// tell a graceful boundary completion from an accepted in-loop finish only
// by the diagnostic.
func TestExecutor_GracefulSalvage_MarksAnswerInSteps(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newSalvageExecutor(t, 3, diags, salvageResponses(), &testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor(), salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(result.Output, "Final answer text") {
		t.Errorf("expected the answer preserved verbatim, got %q", result.Output)
	}
	hasChecklist := false
	hasSearch := false
	for _, s := range result.Steps {
		if s.Action.Name == "update_checklist" {
			hasChecklist = true
		}
		if s.Action.Name == "search" {
			hasSearch = true
		}
	}
	if !hasChecklist || !hasSearch {
		t.Errorf("expected the full trajectory in the salvaged result (checklist=%v search=%v)", hasChecklist, hasSearch)
	}
}

// TestExecutor_BudgetDeny_UnmetMutationGate_NoSalvage: a pending
// intercepted-finish answer cannot salvage past an unmet mutation gate. With
// mutationRequired and no successful mutation, the acceptance path would
// reject the same finish as Finished=false (the one-shot mutation nudge
// stops intercepting after its first attempt, which lets a later Enf-2
// record sit ahead of the still-unmet precondition) — the deny boundary
// must keep the historical resumable partial instead of promoting the run
// to a success.
func TestExecutor_BudgetDeny_UnmetMutationGate_NoSalvage(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	responses := []*llm.ChatResponse{
		llmResponseWithToolCall("Updating checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B")),
		llmResponseFinish("Wrapping up", "Final answer text"), // mutation-gate nudge → retry
		llmResponseFinish("Wrapping up", "Final answer text"), // Enf-2 intercept → answer recorded
		llmResponseWithToolCall("More work", "search", json.RawMessage(`{"q":"x"}`)),
		llmResponseWithToolCall("More work", "search", json.RawMessage(`{"q":"y"}`)),
	}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/2 done."}
	exec := newExecutorDefaultHITL(&mockLLMCaller{responses: responses}, mockTools, &mockTokenCounter{}, 5, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.mutationRequired = true
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(ctx context.Context, currentStep, maxSteps int, reason string) (StepLimitResponse, error) {
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor(), salvageSearchDescriptor}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result.Finished {
		t.Error("expected Finished=false — an unmet mutation gate must not be salvaged into a success")
	}
	if result.Output != "" {
		t.Errorf("expected empty output, got %q", result.Output)
	}
	if !diags.has("checklist_unchecked_nudge") {
		t.Error("expected the Enf-2 intercept to have fired (precondition of the scenario)")
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("graceful_completion_at_boundary must not fire while the mutation precondition is unmet")
	}
	if capture.calls != 0 {
		t.Errorf("expected no auto-close when the salvage is refused, got %d calls", capture.calls)
	}
	if len(result.Steps) == 0 {
		t.Error("expected the trajectory preserved for resumption")
	}
}

// TestExecutor_GracefulSalvage_FlushesPendingVerifyOnEdit: the salvage is a
// terminal return, so a verification left pending by the intercepted final
// response group is flushed into the salvaged output exactly as an accepted
// finish would carry it (the executor.md invariant flushes every pending run
// before a finish returns control), and the pending flag is cleared.
func TestExecutor_GracefulSalvage_FlushesPendingVerifyOnEdit(t *testing.T) {
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	var calls int32
	exec.SetVerifyOnEdit(func(context.Context) EditVerifyResult {
		atomic.AddInt32(&calls, 1)
		return EditVerifyResult{Output: "PASS: 3 tests ran", ExitCode: 0}
	}, 0)
	state := &runState{
		effectiveMaxSteps:   10,
		stepNum:             11,
		pendingFinishAnswer: "Final answer text",
		pendingVerifyEdit:   true,
		checklistAvailable:  true,
	}

	if !exec.gracefulCompletionAtBoundary(autocloseTestContext(nil), state) {
		t.Fatal("expected the salvage to complete the run")
	}
	if state.finishResult == nil || !state.finishResult.Finished {
		t.Fatal("expected a finished result from the salvage")
	}
	if atomic.LoadInt32(&calls) != 1 {
		t.Errorf("expected the pending verification to run exactly once, got %d calls", calls)
	}
	if !strings.Contains(state.finishResult.Output, "Final answer text") {
		t.Errorf("expected the intercepted answer preserved in the output, got %q", state.finishResult.Output)
	}
	if !strings.Contains(state.finishResult.Output, "[verify_on_edit]") || !strings.Contains(state.finishResult.Output, "PASS: 3 tests ran") {
		t.Errorf("expected the verification note appended to the salvaged output, got %q", state.finishResult.Output)
	}
	if state.pendingVerifyEdit {
		t.Error("expected the pending verify-on-edit flag to be cleared by the flush")
	}
}

// TestExecutor_GracefulSalvage_GuardRejection_Refuses: the salvage re-runs
// the finish guard at the boundary — preconditions that change after the
// intercept (e.g. async delegations launched by the nudged follow-up work)
// invalidate the record, the refusal clears it and leaves the historical
// partial standing, and a passing guard leaves the salvage intact.
func TestExecutor_GracefulSalvage_GuardRejection_Refuses(t *testing.T) {
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.SetFinishGuard(func(context.Context) error { return errors.New("delegations still running") })
	state := &runState{
		effectiveMaxSteps:   10,
		stepNum:             11,
		pendingFinishAnswer: "Final answer text",
		checklistAvailable:  true,
	}

	if exec.gracefulCompletionAtBoundary(autocloseTestContext(nil), state) {
		t.Fatal("expected the salvage to be refused while the guard rejects")
	}
	if state.pendingFinishAnswer != "" {
		t.Errorf("expected the refused record to be cleared, got %q", state.pendingFinishAnswer)
	}
	if state.finishResult != nil {
		t.Error("expected no finish result on a guard-refused salvage")
	}
	if diags.has("graceful_completion_at_boundary") {
		t.Error("graceful_completion_at_boundary must not fire on a guard-refused salvage")
	}

	passing := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, newDiagCapture(), false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	passing.SetFinishGuard(func(context.Context) error { return nil })
	salvageable := &runState{
		effectiveMaxSteps:   10,
		stepNum:             11,
		pendingFinishAnswer: "Final answer text",
		checklistAvailable:  true,
	}
	if !passing.gracefulCompletionAtBoundary(autocloseTestContext(nil), salvageable) {
		t.Fatal("expected the salvage to proceed while the guard passes")
	}
	if salvageable.finishResult == nil || !salvageable.finishResult.Finished {
		t.Fatal("expected a finished result from the salvage")
	}
	if salvageable.finishResult.Output != "Final answer text" {
		t.Errorf("expected the answer as output, got %q", salvageable.finishResult.Output)
	}
}
