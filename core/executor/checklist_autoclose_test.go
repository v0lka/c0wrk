package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// ============================================================================
// Checklist auto-close at finish + budget-edge stand-down of Enf-1/Enf-2
//
// Enf-1 (missing checklist) and Enf-2 (unchecked items) nudge by injecting a
// retry, which costs a step. On the budget edge — the step the current budget
// ends on (stepNum == effectiveMaxSteps) — both gates stand down and finish
// is accepted directly;
// the acceptance path then auto-closes any unchecked items of the last
// checklist through the StepTodoUpdateFunc seam.
// ============================================================================

// checklistCloseCapture records StepTodoUpdateFunc invocations made by the
// finish-time auto-close.
type checklistCloseCapture struct {
	calls  int
	stepID string
	items  []TodoItem
}

func newChecklistCloseCapture() *checklistCloseCapture { return &checklistCloseCapture{} }

func (c *checklistCloseCapture) update(stepID string, items []TodoItem) {
	c.calls++
	c.stepID = stepID
	c.items = items
}

// allChecked reports whether every captured item is checked.
func (c *checklistCloseCapture) allChecked() bool {
	for _, it := range c.items {
		if !it.Checked {
			return false
		}
	}
	return len(c.items) > 0
}

// successfulChecklistStep builds a successful update_checklist step with the
// given todo_list input and canned observation (the observation feeds
// lastChecklistUnchecked, the input feeds the auto-close).
func successfulChecklistStep(todo, observation string) Step {
	return Step{
		Action:      llm.ToolCall{Name: "update_checklist", Input: checklistInput(todo)},
		Observation: observation,
	}
}

// autocloseTestContext returns a ctx carrying the capture callback and a
// non-empty step ID, mirroring RunSubAgent's wiring.
func autocloseTestContext(capture *checklistCloseCapture) context.Context {
	ctx := context.Background()
	if capture != nil {
		ctx = WithStepTodoUpdateFunc(ctx, capture.update)
	}
	return WithStepID(ctx, "step_7")
}

// TestExecutor_ChecklistAutoClose_AtBudgetEdge_AcceptsAndCloses: finishing
// with a dirty checklist exactly on the last budgeted step is accepted — no
// nudge — and the callback closes every item with stepID from ctx.
func TestExecutor_ChecklistAutoClose_AtBudgetEdge_AcceptsAndCloses(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("Checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B\n- [ ] C")),
			llmResponseFinish("Done", "Budget is over, wrapping up."),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/3 done."}
	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor()}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true — budget-edge finish must be accepted without a nudge")
	}
	for _, s := range result.Steps {
		if s.UserNudge == fmt.Sprintf(executorChecklistUncheckedNudge, 2) {
			t.Error("Enf-2 nudge must stand down on the budget edge (stepNum == effectiveMaxSteps)")
		}
	}
	if diags.has("checklist_unchecked_nudge") {
		t.Error("unexpected checklist_unchecked_nudge diagnostic at the budget edge")
	}
	if !diags.has("checklist_autocompleted_at_finish") {
		t.Error("expected checklist_autocompleted_at_finish diagnostic")
	}
	if capture.calls != 1 {
		t.Fatalf("expected exactly one StepTodoUpdate call, got %d", capture.calls)
	}
	if capture.stepID != "step_7" {
		t.Errorf("expected stepID from ctx, got %q", capture.stepID)
	}
	if !capture.allChecked() {
		t.Errorf("expected all items closed, got %+v", capture.items)
	}
	if len(capture.items) != 3 || capture.items[0].Text != "A" || capture.items[1].Text != "B" || capture.items[2].Text != "C" {
		t.Errorf("expected original item texts preserved in order, got %+v", capture.items)
	}
}

// TestExecutor_ChecklistAutoClose_SubBudget_NudgeOnceThenClose: below the
// budget edge the Enf-2 nudge fires exactly once; the repeated finish is then
// accepted and the open items are auto-closed.
func TestExecutor_ChecklistAutoClose_SubBudget_NudgeOnceThenClose(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("Checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B\n- [ ] C")),
			llmResponseFinish("Done", "Finished with some items left."),
			llmResponseFinish("Still done", "Final answer."),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/3 done."}
	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor()}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true — repeated finish after the nudge must be accepted")
	}
	nudgeCount := 0
	for _, s := range result.Steps {
		if s.UserNudge == fmt.Sprintf(executorChecklistUncheckedNudge, 2) {
			nudgeCount++
		}
	}
	if nudgeCount != 1 {
		t.Errorf("expected exactly one unchecked nudge, got %d", nudgeCount)
	}
	if !diags.has("checklist_unchecked_nudge") {
		t.Error("expected checklist_unchecked_nudge diagnostic below the budget edge")
	}
	if !diags.has("checklist_autocompleted_at_finish") {
		t.Error("expected checklist_autocompleted_at_finish diagnostic on the accepted re-finish")
	}
	if capture.calls != 1 {
		t.Fatalf("expected exactly one StepTodoUpdate call, got %d", capture.calls)
	}
	if !capture.allChecked() {
		t.Errorf("expected all items closed on the accepted re-finish, got %+v", capture.items)
	}
}

// TestExecutor_ChecklistGate_BudgetEdge_NudgesWhenUnlimited: with
// unlimitedSteps the retry always fits the budget, so both gates stay active
// even at the nominal budget edge; without unlimited steps the same states
// are accepted directly.
func TestExecutor_ChecklistGate_BudgetEdge_NudgesWhenUnlimited(t *testing.T) {
	dirtySteps := func() []Step {
		return []Step{successfulChecklistStep("- [x] A\n- [ ] B", "Checklist updated: 1/2 done.")}
	}
	readSteps := func() []Step {
		return []Step{
			{Action: llm.ToolCall{Name: "read_file"}, Observation: "c1"},
			{Action: llm.ToolCall{Name: "read_file"}, Observation: "c2"},
			{Action: llm.ToolCall{Name: "read_file"}, Observation: "c3"},
		}
	}

	t.Run("enf2_unlimited_nudges", func(t *testing.T) {
		capture := newChecklistCloseCapture()
		diags := newDiagCapture()
		exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
		state := &runState{unlimitedSteps: true, stepNum: 2, effectiveMaxSteps: 2, checklistAvailable: true, allSteps: dirtySteps()}
		act := exec.handleFinishCall(autocloseTestContext(capture), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
		if act != actionBreak {
			t.Errorf("expected actionBreak (nudge), got %v", act)
		}
		if state.finishResult != nil {
			t.Error("finish must not be accepted while the Enf-2 nudge is armed (unlimitedSteps)")
		}
		if capture.calls != 0 {
			t.Errorf("auto-close must not run on a nudged finish, got %d calls", capture.calls)
		}
		if !diags.has("checklist_unchecked_nudge") || diags.has("checklist_autocompleted_at_finish") {
			t.Error("expected the Enf-2 nudge diagnostic and no auto-close diagnostic")
		}
	})

	t.Run("enf1_unlimited_nudges", func(t *testing.T) {
		diags := newDiagCapture()
		exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
		state := &runState{unlimitedSteps: true, stepNum: 2, effectiveMaxSteps: 2, checklistAvailable: true, allSteps: readSteps()}
		act := exec.handleFinishCall(autocloseTestContext(nil), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
		if act != actionBreak {
			t.Errorf("expected actionBreak (nudge), got %v", act)
		}
		if state.finishResult != nil {
			t.Error("finish must not be accepted while the Enf-1 nudge is armed (unlimitedSteps)")
		}
		if !diags.has("checklist_gate_nudge") {
			t.Error("expected the Enf-1 (checklist_gate_nudge) diagnostic under unlimitedSteps")
		}
	})

	t.Run("enf2_budget_edge_accepts_and_closes", func(t *testing.T) {
		capture := newChecklistCloseCapture()
		diags := newDiagCapture()
		exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
		state := &runState{stepNum: 2, effectiveMaxSteps: 2, checklistAvailable: true, allSteps: dirtySteps()}
		act := exec.handleFinishCall(autocloseTestContext(capture), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
		if act != actionBreak {
			t.Errorf("expected actionBreak (terminal), got %v", act)
		}
		if state.finishResult == nil || !state.finishResult.Finished {
			t.Error("budget-edge finish with a dirty checklist must be accepted")
		}
		if capture.calls != 1 || !capture.allChecked() {
			t.Errorf("expected one auto-close call with all items checked, got %d calls, items %+v", capture.calls, capture.items)
		}
		if diags.has("checklist_unchecked_nudge") {
			t.Error("Enf-2 must stand down on the budget edge without unlimitedSteps")
		}
	})
}

// TestExecutor_ChecklistGate_Enf1_AtBudgetEdge_AcceptsDirectly: a non-trivial
// step that never called update_checklist finishing exactly on the last
// budgeted step is accepted without the missing-checklist nudge — the gate
// must not demand a step the budget no longer has.
func TestExecutor_ChecklistGate_Enf1_AtBudgetEdge_AcceptsDirectly(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	readInput := []byte(`{"path": "/tmp/a.go"}`)
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("Reading 1", "read_file", readInput),
			llmResponseWithToolCall("Reading 2", "read_file", readInput),
			llmResponseWithToolCall("Reading 3", "read_file", readInput),
			llmResponseFinish("Done reading", "Summary of findings."),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["read_file"] = tools.ToolResult{Content: "content"}
	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 4, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{
		{Name: "read_file", Description: "read", Source: "core"},
		checklistToolDescriptor(),
	}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true — Enf-1 must stand down on the budget edge")
	}
	for _, s := range result.Steps {
		if s.UserNudge == executorChecklistMissingNudge {
			t.Error("Enf-1 nudge must stand down on the budget edge (stepNum == effectiveMaxSteps)")
		}
	}
	if diags.has("checklist_gate_nudge") || diags.has("checklist_autocompleted_at_finish") {
		t.Error("no checklist gate nudge and no auto-close expected (no checklist ever existed)")
	}
	if capture.calls != 0 {
		t.Errorf("auto-close must not run without a checklist, got %d calls", capture.calls)
	}
}

// TestExecutor_ChecklistAutoClose_GateDisabled_NoOp: the auto-close is part
// of the checklist gate — with the gate disabled nothing ever demanded the
// items closed, so an accepted finish with open items leaves the checklist
// untouched.
func TestExecutor_ChecklistAutoClose_GateDisabled_NoOp(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("Checklist", "update_checklist", checklistInput("- [x] A\n- [ ] B\n- [ ] C")),
			llmResponseFinish("Done", "Budget is over, wrapping up."),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = tools.ToolResult{Content: "Checklist updated: 1/3 done."}
	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.SetChecklistGateEnabled(false)

	result, err := exec.Run(autocloseTestContext(capture), []tools.ToolDescriptor{checklistToolDescriptor()}, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true — the gate being disabled does not block finish")
	}
	if capture.calls != 0 {
		t.Errorf("expected no auto-close while the checklist gate is disabled, got %d calls", capture.calls)
	}
	if diags.has("checklist_autocompleted_at_finish") {
		t.Error("auto-close diagnostic must not fire while the checklist gate is disabled")
	}
}

// TestExecutor_ChecklistAutoClose_NilCallback_NoOp: without a
// StepTodoUpdateFunc in the context the auto-close is a no-op — finish is
// still accepted and nothing panics.
func TestExecutor_ChecklistAutoClose_NilCallback_NoOp(t *testing.T) {
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	state := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps:           []Step{successfulChecklistStep("- [x] A\n- [ ] B", "Checklist updated: 1/2 done.")},
	}
	act := exec.handleFinishCall(WithStepID(context.Background(), "step_7"), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
	if act != actionBreak {
		t.Errorf("expected actionBreak (terminal), got %v", act)
	}
	if state.finishResult == nil || !state.finishResult.Finished {
		t.Error("finish must be accepted even with a nil StepTodoUpdateFunc")
	}
	if diags.has("checklist_autocompleted_at_finish") {
		t.Error("auto-close diagnostic must not fire when the callback is nil")
	}
}

// TestExecutor_ChecklistAutoClose_FailedUpdateNotClosed: a failed
// update_checklist call is never the auto-close source — the last successful
// checklist is consulted, and when it is already all-checked nothing is
// closed.
func TestExecutor_ChecklistAutoClose_FailedUpdateNotClosed(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	failed := successfulChecklistStep("- [ ] X", "Checklist updated: 0/1 done.")
	failed.IsError = true
	state := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps: []Step{
			successfulChecklistStep("- [x] A\n- [x] B", "Checklist updated: 2/2 done."),
			failed,
		},
	}
	act := exec.handleFinishCall(autocloseTestContext(capture), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
	if act != actionBreak {
		t.Errorf("expected actionBreak (terminal), got %v", act)
	}
	if state.finishResult == nil || !state.finishResult.Finished {
		t.Error("finish must be accepted — the last successful checklist is all-checked")
	}
	if capture.calls != 0 {
		t.Errorf("a failed checklist update must not trigger or become the auto-close, got %d calls", capture.calls)
	}
	if diags.has("checklist_autocompleted_at_finish") {
		t.Error("auto-close diagnostic must not fire for an already-clean checklist")
	}
}

// TestExecutor_ChecklistAutoClose_UnparseableInput_Skips: when the last
// successful checklist's input cannot be parsed back into the full item
// list, the auto-close is skipped rather than partially applied.
func TestExecutor_ChecklistAutoClose_UnparseableInput_Skips(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	state := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps:           []Step{successfulChecklistStep("just plain words, no checkboxes", "Checklist updated: 1/3 done.")},
	}
	act := exec.handleFinishCall(autocloseTestContext(capture), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
	if act != actionBreak {
		t.Errorf("expected actionBreak (terminal), got %v", act)
	}
	if state.finishResult == nil || !state.finishResult.Finished {
		t.Error("finish must still be accepted when the auto-close has nothing to rebuild")
	}
	if capture.calls != 0 {
		t.Errorf("unparseable checklist input must skip the auto-close, got %d calls", capture.calls)
	}
	if diags.has("checklist_autocompleted_at_finish") {
		t.Error("auto-close diagnostic must not fire for an unparseable checklist input")
	}
}

// TestExecutor_ChecklistAutoClose_MutationGateRejection_KeepsDirty: a finish
// accepted as NOT finished (mutation-gate rejection → Finished=false) does
// not auto-close — a failed step keeps its truthful unchecked items for the
// replan.
func TestExecutor_ChecklistAutoClose_MutationGateRejection_KeepsDirty(t *testing.T) {
	capture := newChecklistCloseCapture()
	diags := newDiagCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, diags, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	exec.mutationRequired = true
	exec.mutationNudgeAttempted = true // nudge already spent — this finish is accepted as unfinished
	state := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps:           []Step{successfulChecklistStep("- [x] A\n- [ ] B", "Checklist updated: 1/2 done.")},
	}
	act := exec.handleFinishCall(autocloseTestContext(capture), llm.ToolCall{Name: "finish", Input: []byte(`{"answer":"done"}`)}, 0, 0, true, llmResponseFinish("T", "A"), "T", 0, state, newMockContextManager())
	if act != actionBreak {
		t.Errorf("expected actionBreak (terminal), got %v", act)
	}
	if state.finishResult == nil {
		t.Fatal("expected a finish result (accepted as unfinished)")
	}
	if state.finishResult.Finished {
		t.Error("mutation-gate rejection must mark the step as not finished")
	}
	if state.finishResult.AbortReason == "" {
		t.Error("expected a structured AbortReason for the mutation-gate rejection")
	}
	if capture.calls != 0 {
		t.Errorf("auto-close must not run for a not-finished step, got %d calls", capture.calls)
	}
	if diags.has("checklist_autocompleted_at_finish") {
		t.Error("auto-close diagnostic must not fire for a not-finished step")
	}
}

// TestExecutor_ChecklistAutoClose_ExplicitStepID_Wins: the auto-close targets
// the step the checklist was persisted under — the located call's explicit
// step_id input when present (the update_checklist tool's own resolution),
// falling back to the execution-context step ID only when the input omits it.
func TestExecutor_ChecklistAutoClose_ExplicitStepID_Wins(t *testing.T) {
	capture := newChecklistCloseCapture()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 2, newDiagCapture(), false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	input, err := json.Marshal(map[string]string{"step_id": "step_9", "todo_list": "- [x] A\n- [ ] B"})
	if err != nil {
		t.Fatalf("input build: %v", err)
	}
	state := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps:           []Step{{Action: llm.ToolCall{Name: "update_checklist", Input: input}, Observation: "Checklist updated: 1/2 done."}},
	}
	finish := llmResponseFinish("T", "A")
	act := exec.handleFinishCall(autocloseTestContext(capture), finish.Message.ToolCalls[0], 0, 0, true, finish, "T", 0, state, newMockContextManager())
	if act != actionBreak {
		t.Fatalf("expected actionBreak (terminal), got %v", act)
	}
	if capture.calls != 1 || !capture.allChecked() {
		t.Fatalf("expected one all-checked auto-close call, got calls=%d items=%+v", capture.calls, capture.items)
	}
	if capture.stepID != "step_9" {
		t.Errorf("expected the close on the input's explicit step id, got %q", capture.stepID)
	}

	// Without an explicit input step_id the context id is used.
	fallback := newChecklistCloseCapture()
	state2 := &runState{
		stepNum:            2,
		effectiveMaxSteps:  2,
		checklistAvailable: true,
		allSteps:           []Step{{Action: llm.ToolCall{Name: "update_checklist", Input: checklistInput("- [x] A\n- [ ] B")}, Observation: "Checklist updated: 1/2 done."}},
	}
	finish2 := llmResponseFinish("T", "A")
	if act := exec.handleFinishCall(autocloseTestContext(fallback), finish2.Message.ToolCalls[0], 0, 0, true, finish2, "T", 0, state2, newMockContextManager()); act != actionBreak {
		t.Fatalf("expected actionBreak (terminal), got %v", act)
	}
	if fallback.stepID != "step_7" {
		t.Errorf("expected the context step id fallback, got %q", fallback.stepID)
	}
}
