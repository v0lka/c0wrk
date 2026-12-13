package executor

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// budgetResumeSteps builds n prior ReAct steps with distinct tool-call IDs
// and inputs, mirroring a long-running task's persisted trajectory (distinct
// payloads keep the circuit-breaker repeat detector out of the picture).
func budgetResumeSteps(n int) []Step {
	steps := make([]Step, 0, n)
	for i := range n {
		id := "budget-" + strconv.Itoa(i)
		steps = append(steps, Step{
			Thought:     "prior thought " + strconv.Itoa(i),
			Action:      llm.ToolCall{ID: id, Name: "read_file", Input: json.RawMessage(`{}`)},
			Observation: "prior obs " + strconv.Itoa(i),
		})
	}
	return steps
}

// firstStepStart returns the first "StepStart:N" event recorded by the
// emitter, or "" when none fired.
func firstStepStart(events *recordingEvents) string {
	for _, e := range events.events {
		if strings.HasPrefix(e, "StepStart:") {
			return e
		}
	}
	return ""
}

// TestExecutor_Run_WithResumeSteps_TrajectoryBeyondBudget_ExecutesNewSteps is
// the threshold regression behind the amnesic resume: a persisted trajectory
// LONGER than the step budget (here 5 seeded steps vs. maxSteps 3) used to
// make the resumed loop a structural no-op — startStep sat beyond
// effectiveMaxSteps+1, the loop body never ran (no LLM call, no step-limit
// HITL), and the run "finished" partial with zero executed work. The budget
// now counts only NEW steps, so the loop must enter and execute the finish.
func TestExecutor_Run_WithResumeSteps_TrajectoryBeyondBudget_ExecutesNewSteps(t *testing.T) {
	resumeSteps := budgetResumeSteps(5)
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseFinish("wrapping up", "resumed output"),
		},
	}
	events := &recordingEvents{}
	cm := newMockContextManager()
	exec := newResumingExecutor(mockLLM, newMockToolExecutor(), &mockTokenCounter{}, 3, events, resumeSteps)

	result, err := exec.Run(context.Background(), nil, cm)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Fatal("Finished = false, want true (the resumed loop must execute the finish step)")
	}
	// The loop MUST have called the LLM — the old no-op executed zero calls.
	if got := len(mockLLM.calls); got != 1 {
		t.Errorf("LLM calls = %d, want 1 (a resume whose trajectory reached the budget must still run)", got)
	}
	// 5 seeded steps + 1 finish step.
	if got, want := len(result.Steps), len(resumeSteps)+1; got != want {
		t.Errorf("len(result.Steps) = %d, want %d", got, want)
	}
	// Step numbering still continues from len(resumeSteps)+1.
	if got, want := firstStepStart(events), "StepStart:6"; got != want {
		t.Errorf("first StepStart event = %q, want %q (resume continues at step 6)", got, want)
	}
}

// TestExecutor_Run_WithResumeSteps_BudgetCountsOnlyNewSteps verifies the
// budget arithmetic on a resumed run: with 3 seeded steps and maxSteps 2,
// exactly TWO new iterations execute (two LLM calls), then the step-limit
// boundary fires at stepNum 6 against effectiveMaxSteps 5 — both continuing
// the seeded numbering — and surfaces the HITL confirmation instead of a
// silent no-op finish. A deny leaves the run unfinished (partial), with the
// full trajectory preserved in the result.
func TestExecutor_Run_WithResumeSteps_BudgetCountsOnlyNewSteps(t *testing.T) {
	resumeSteps := budgetResumeSteps(3)
	// Two tool-call responses, then the boundary denies further steps.
	toolInputA := json.RawMessage(`{"path":"/tmp/a"}`)
	toolInputB := json.RawMessage(`{"path":"/tmp/b"}`)
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("new step one", "read_file", toolInputA),
			llmResponseWithToolCall("new step two", "read_file", toolInputB),
		},
	}
	mockTools := newMockToolExecutor()
	mockTools.results["read_file"] = tools.ToolResult{Content: "contents"}

	var hitlMu sync.Mutex
	hitlStep, hitlMax := 0, 0
	exec := newResumingExecutor(mockLLM, mockTools, &mockTokenCounter{}, 2, &recordingEvents{}, resumeSteps)
	exec.SetHITLHandler(&testStepLimitAdapter{fn: func(_ context.Context, stepNum, maxSteps int, _ string) (StepLimitResponse, error) {
		hitlMu.Lock()
		hitlStep, hitlMax = stepNum, maxSteps
		hitlMu.Unlock()
		return StepLimitDeny, nil
	}})

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{
		{Name: "read_file", Description: "read a file", Source: "core"},
	}, newMockContextManager())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("result = nil, want a partial result")
	}
	if result.Finished {
		t.Error("Finished = true, want false (a boundary deny must not finish the run)")
	}
	// Exactly maxSteps NEW iterations ran before the boundary.
	if got, want := len(mockLLM.calls), 2; got != want {
		t.Errorf("LLM calls = %d, want %d (exactly maxSteps new iterations before the boundary)", got, want)
	}
	// The seeded trajectory is preserved in the unfinished result, plus the
	// two new tool steps (a wrap-up nudge step may add one more).
	if got, wantMin := len(result.Steps), len(resumeSteps)+2; got < wantMin {
		t.Errorf("len(result.Steps) = %d, want >= %d (seeded + new steps)", got, wantMin)
	}
	for i, s := range resumeSteps {
		if got, want := result.Steps[i].Action.ID, s.Action.ID; got != want {
			t.Errorf("result.Steps[%d].Action.ID = %q, want %q (the seeded prefix must be preserved)", i, got, want)
		}
	}
	hitlMu.Lock()
	gotStep, gotMax := hitlStep, hitlMax
	hitlMu.Unlock()
	if gotStep != 6 {
		t.Errorf("OnStepLimit stepNum = %d, want 6 (len(resumeSteps)+maxSteps+1)", gotStep)
	}
	if gotMax != 5 {
		t.Errorf("OnStepLimit effectiveMaxSteps = %d, want 5 (maxSteps+len(resumeSteps))", gotMax)
	}
}
