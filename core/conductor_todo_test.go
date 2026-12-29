package core

import (
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/fl1nt/agent"
)

func TestInlineStepLifecycle_OnChecklistUpdate_EmitsStepTodoUpdateAndInferredPlanStepStart(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{
			{ID: "step_1", Summary: "Do thing", Description: "Do the thing well"},
		},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	lc.onChecklistUpdate("step_1", []agent.TodoItem{
		{Text: "First", Checked: false},
		{Text: "Second", Checked: false},
	})

	if len(emitter.stepTodoUpdates) != 1 {
		t.Fatalf("expected 1 StepTodoUpdate, got %d", len(emitter.stepTodoUpdates))
	}
	if emitter.stepTodoUpdates[0].stepID != "step_1" {
		t.Errorf("expected step_id 'step_1', got %q", emitter.stepTodoUpdates[0].stepID)
	}
	if len(emitter.stepTodoUpdates[0].items) != 2 {
		t.Errorf("expected 2 items, got %d", len(emitter.stepTodoUpdates[0].items))
	}

	if len(emitter.planStepStarts) != 1 {
		t.Fatalf("expected 1 inferred PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	if emitter.planStepStarts[0].stepID != "step_1" {
		t.Errorf("expected step_id 'step_1', got %q", emitter.planStepStarts[0].stepID)
	}
	if emitter.planStepStarts[0].description != "Do the thing well" {
		t.Errorf("expected description from plan, got %q", emitter.planStepStarts[0].description)
	}

	// Checklist update must NOT emit PlanStepComplete (lifecycle is decoupled).
	if len(emitter.planStepCompletes) != 0 {
		t.Errorf("expected 0 PlanStepComplete from checklist update, got %d", len(emitter.planStepCompletes))
	}

	// PlanStepStart must be emitted before StepTodoUpdate so the frontend
	// opens the step container before the checklist arrives (nesting).
	// SetCurrentStepID is called first to scope subsequent executor events.
	if len(emitter.eventOrder) != 3 ||
		emitter.eventOrder[0] != "set_current_step_id" ||
		emitter.eventOrder[1] != "plan_step_start" ||
		emitter.eventOrder[2] != "step_todo_update" {
		t.Errorf("expected [set_current_step_id, plan_step_start, step_todo_update], got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_PlanStepStartEmittedOncePerStep(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// First update → inferred start.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	// Second update (item checked off) → no duplicate start.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: true}})

	if len(emitter.planStepStarts) != 1 {
		t.Fatalf("expected 1 PlanStepStart (deduped), got %d", len(emitter.planStepStarts))
	}
	if len(emitter.stepTodoUpdates) != 2 {
		t.Fatalf("expected 2 StepTodoUpdate, got %d", len(emitter.stepTodoUpdates))
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_StandaloneEmitsOnlyStepTodoUpdate(t *testing.T) {
	emitter := &mockEmitter{}
	lc := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())

	// Empty stepID = standalone checklist (Conductor without a plan).
	lc.onChecklistUpdate("", []agent.TodoItem{
		{Text: "Standalone task", Checked: false},
	})

	if len(emitter.stepTodoUpdates) != 1 {
		t.Fatalf("expected 1 StepTodoUpdate, got %d", len(emitter.stepTodoUpdates))
	}
	if emitter.stepTodoUpdates[0].stepID != "" {
		t.Errorf("expected empty step_id for standalone, got %q", emitter.stepTodoUpdates[0].stepID)
	}
	if len(emitter.planStepStarts) != 0 {
		t.Errorf("standalone checklist should NOT emit PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	if len(emitter.planStepCompletes) != 0 {
		t.Errorf("standalone checklist should NOT emit PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if len(emitter.eventOrder) != 1 || emitter.eventOrder[0] != "step_todo_update" {
		t.Errorf("standalone should emit only [step_todo_update], got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_CompleteStep_EmitsPlanStepComplete(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_2", Summary: "Finish", Description: "Finish it"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// Start the step via checklist update.
	lc.onChecklistUpdate("step_2", []agent.TodoItem{{Text: "A", Checked: true}})
	// Explicitly complete it.
	lc.completeStep("step_2", true, "")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if emitter.planStepCompletes[0].stepID != "step_2" {
		t.Errorf("expected step_id 'step_2', got %q", emitter.planStepCompletes[0].stepID)
	}
	if !emitter.planStepCompletes[0].success {
		t.Error("expected success=true")
	}
}

func TestInlineStepLifecycle_CompleteStep_StartedStepReportsNonZeroDuration(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.now = stepClock(time.Unix(1_700_000_000, 0))

	// Start the step, then advance the injected clock: the duration is exact,
	// not a measurement of a sleep.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeStep("step_1", true, "")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if d := emitter.planStepCompletes[0].duration; d <= 0 {
		t.Errorf("expected positive duration for a started step, got %v", d)
	}
}

func TestInlineStepLifecycle_CompleteStep_NeverStartedStepReportsZeroDuration(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// No inferred start — completeStep synthesizes one. The real start time
	// is unknown, so duration must be 0 (not a bogus huge value).
	lc.completeStep("step_1", true, "")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if d := emitter.planStepCompletes[0].duration; d != 0 {
		t.Errorf("expected zero duration for a synthesized (never-started) step, got %v", d)
	}
}

func TestInlineStepLifecycle_CompleteAll_StartedStepReportsNonZeroDuration(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.now = stepClock(time.Unix(1_700_000_000, 0))

	// Start the step, then let the finish fallback auto-complete it.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeAll(true, "")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if d := emitter.planStepCompletes[0].duration; d <= 0 {
		t.Errorf("expected positive duration for a started step, got %v", d)
	}
}

func TestInlineStepLifecycle_CompleteStep_UnknownStepNotInPlanIsNoop(t *testing.T) {
	emitter := &mockEmitter{}
	lc := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())

	// Complete a step that is not in any declared plan — should be a no-op
	// (no plan panel entry to update, nothing to synthesize).
	lc.completeStep("unknown_step", true, "")

	if len(emitter.planStepCompletes) != 0 {
		t.Errorf("expected 0 PlanStepComplete for unknown step, got %d", len(emitter.planStepCompletes))
	}
	if len(emitter.planStepStarts) != 0 {
		t.Errorf("expected 0 PlanStepStart for unknown step, got %d", len(emitter.planStepStarts))
	}
}

func TestInlineStepLifecycle_CompleteStep_NotStartedInPlanSynthesizesStartAndComplete(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_4", Summary: "Verify build", Description: "Verify build, tests, lint"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// The Conductor finished the step inline but forgot update_checklist, so
	// PlanStepStart was never inferred. completeStep must synthesize it so
	// the step transitions pending→running→completed instead of being stuck.
	lc.completeStep("step_4", true, "")

	if len(emitter.planStepStarts) != 1 {
		t.Fatalf("expected 1 synthesized PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	if emitter.planStepStarts[0].stepID != "step_4" {
		t.Errorf("expected step_id 'step_4', got %q", emitter.planStepStarts[0].stepID)
	}
	if emitter.planStepStarts[0].description != "Verify build, tests, lint" {
		t.Errorf("expected description from plan, got %q", emitter.planStepStarts[0].description)
	}
	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if emitter.planStepCompletes[0].stepID != "step_4" || !emitter.planStepCompletes[0].success {
		t.Errorf("expected step_4 success=true, got %q success=%v",
			emitter.planStepCompletes[0].stepID, emitter.planStepCompletes[0].success)
	}
	// Start must be emitted before complete so the frontend opens the step
	// container before the terminal status arrives. The scope is cleared
	// after the complete.
	if len(emitter.eventOrder) != 3 ||
		emitter.eventOrder[0] != "plan_step_start" ||
		emitter.eventOrder[1] != "plan_step_complete" ||
		emitter.eventOrder[2] != "set_current_step_id" {
		t.Errorf("expected [plan_step_start, plan_step_complete, set_current_step_id], got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_CompleteStep_NotStartedThenCompleteAllDoesNotDoubleComplete(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_4", Summary: "Verify", Description: "Verify"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	// Synthesized-complete a never-started step, then run the finish fallback.
	lc.completeStep("step_4", true, "")
	lc.completeAll(true, "")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete (no double-complete), got %d", len(emitter.planStepCompletes))
	}
	if len(emitter.planStepStarts) != 1 {
		t.Fatalf("expected 1 PlanStepStart (no double-start), got %d", len(emitter.planStepStarts))
	}
}

func TestInlineStepLifecycle_CompleteAll_AutoCompletesRemainingSteps(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{
			{ID: "step_1", Summary: "A", Description: "A"},
			{ID: "step_2", Summary: "B", Description: "B"},
		},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// Start both steps.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.onChecklistUpdate("step_2", []agent.TodoItem{{Text: "B", Checked: false}})
	// Explicitly complete step_1.
	lc.completeStep("step_1", true, "")
	// Finish fallback — step_2 is still running.
	lc.completeAll(true, "")

	if len(emitter.planStepCompletes) != 2 {
		t.Fatalf("expected 2 PlanStepComplete (1 explicit + 1 fallback), got %d", len(emitter.planStepCompletes))
	}
}

func TestInlineStepLifecycle_CompleteAll_AfterExplicitCompleteIsNoop(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "A", Description: "A"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: true}})
	lc.completeStep("step_1", true, "")
	lc.completeAll(true, "") // should not double-complete

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete (no double-complete), got %d", len(emitter.planStepCompletes))
	}
}

func TestInlineStepLifecycle_CompleteAll_AutoCompletesNeverStartedPlanSteps(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{
			{ID: "step_1", Summary: "A", Description: "Desc A"},
			{ID: "step_2", Summary: "B", Description: "Desc B"},
			{ID: "step_3", Summary: "C", Description: "Desc C"},
		},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// None of the steps were started (the Conductor forgot update_checklist
	// for all of them and never called declare_step_complete). The finish
	// fallback must synthesize start+complete for every plan step so none
	// are left stuck in "pending".
	lc.completeAll(true, "")

	if len(emitter.planStepCompletes) != 3 {
		t.Fatalf("expected 3 PlanStepComplete (one per plan step), got %d", len(emitter.planStepCompletes))
	}
	if len(emitter.planStepStarts) != 3 {
		t.Fatalf("expected 3 synthesized PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	// Each synthesized start must carry the step's plan description and be
	// immediately followed by its complete.
	for i, s := range emitter.planStepStarts {
		if s.description == "" {
			t.Errorf("planStepStart[%d] (%q): expected description from plan, got empty", i, s.stepID)
		}
	}
	// eventOrder must alternate start→complete for each step, with a
	// trailing set_current_step_id (the scope clear from completeAll).
	pairs := len(emitter.planStepStarts)
	for i := 0; i < pairs; i++ {
		idx := i * 2
		if emitter.eventOrder[idx] != "plan_step_start" || emitter.eventOrder[idx+1] != "plan_step_complete" {
			t.Errorf("expected plan_step_start→plan_step_complete pair at index %d, got %v", idx, emitter.eventOrder)
		}
	}
}

func TestInlineStepLifecycle_CompleteAll_MixedStartedAndNeverStartedSteps(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{
			{ID: "step_1", Summary: "A", Description: "A"},
			{ID: "step_2", Summary: "B", Description: "B"},
			{ID: "step_3", Summary: "C", Description: "C"},
		},
	})

	lc := newInlineStepLifecycle(emitter, bb)

	// step_1 was started via checklist; step_2 and step_3 were never touched.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeAll(true, "")

	// 3 completes total: step_1 (from startedPending) + step_2, step_3 (synthesized).
	if len(emitter.planStepCompletes) != 3 {
		t.Fatalf("expected 3 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	// 3 starts total: step_1 (from checklist) + step_2, step_3 (synthesized).
	// completeAll must NOT synthesize a start for step_1 — it was already started.
	if len(emitter.planStepStarts) != 3 {
		t.Fatalf("expected 3 PlanStepStart (1 checklist + 2 synthesized), got %d", len(emitter.planStepStarts))
	}
	// The first start is step_1's, emitted before its step_todo_update (from
	// the checklist), proving it is not a completeAll synthesis. SetCurrentStepID
	// precedes the start to scope subsequent events.
	if emitter.planStepStarts[0].stepID != "step_1" {
		t.Errorf("expected first start to be step_1 (from checklist), got %q", emitter.planStepStarts[0].stepID)
	}
	if len(emitter.eventOrder) < 3 || emitter.eventOrder[0] != "set_current_step_id" || emitter.eventOrder[1] != "plan_step_start" || emitter.eventOrder[2] != "step_todo_update" {
		t.Errorf("expected step_1 [set_current_step_id, plan_step_start, step_todo_update], got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_CompleteAll_PropagatesErrorMessageOnFailure(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "A", Description: "A"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	// Finish fallback on failure — error message must propagate.
	lc.completeAll(false, "context canceled")

	if len(emitter.planStepCompletes) != 1 {
		t.Fatalf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
	if emitter.planStepCompletes[0].success {
		t.Errorf("expected success=false, got true")
	}
	if emitter.planStepCompletes[0].errMsg != "context canceled" {
		t.Errorf("expected errMsg 'context canceled', got %q", emitter.planStepCompletes[0].errMsg)
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_AfterCompleteDoesNotRestart(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeStep("step_1", true, "")
	// A late checklist update arriving after completion must not re-Start
	// the step (which would otherwise leave it in started and cause
	// completeAll to double-complete it).
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: true}})

	if len(emitter.planStepStarts) != 1 {
		t.Errorf("expected 1 PlanStepStart (no re-start after complete), got %d", len(emitter.planStepStarts))
	}
	if len(emitter.planStepCompletes) != 1 {
		t.Errorf("expected 1 PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
}

func TestInlineStepLifecycle_NilEmitterIsSafe(t *testing.T) {
	lc := newInlineStepLifecycle(nil, conductor.NewMapBlackboard())
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A"}})
	lc.completeStep("step_1", true, "")
	lc.completeAll(true, "")
}

func TestSubagentTodoCallback_EmitsOnlyStepTodoUpdate(t *testing.T) {
	emitter := &mockEmitter{}

	fn := subagentTodoCallback(emitter)
	if fn == nil {
		t.Fatal("expected non-nil callback")
	}

	fn("step_42", []agent.TodoItem{
		{Text: "Task", Checked: false},
	})

	if len(emitter.stepTodoUpdates) != 1 {
		t.Fatalf("expected 1 StepTodoUpdate, got %d", len(emitter.stepTodoUpdates))
	}
	if emitter.stepTodoUpdates[0].stepID != "step_42" {
		t.Errorf("expected step_id 'step_42', got %q", emitter.stepTodoUpdates[0].stepID)
	}

	if len(emitter.planStepStarts) != 0 {
		t.Errorf("subagent callback should NOT emit PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	if len(emitter.planStepCompletes) != 0 {
		t.Errorf("subagent callback should NOT emit PlanStepComplete, got %d", len(emitter.planStepCompletes))
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_SetsCurrentStepIDBeforePlanStepStart(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})

	if len(emitter.setCurrentStepIDs) != 1 {
		t.Fatalf("expected 1 SetCurrentStepID call, got %d", len(emitter.setCurrentStepIDs))
	}
	if emitter.setCurrentStepIDs[0] != "step_1" {
		t.Errorf("expected SetCurrentStepID('step_1'), got %q", emitter.setCurrentStepIDs[0])
	}
	// SetCurrentStepID must be called BEFORE PlanStepStart so that subsequent
	// executor events (and even the PlanStepStart itself) carry plan_step_id.
	if len(emitter.eventOrder) != 3 ||
		emitter.eventOrder[0] != "set_current_step_id" ||
		emitter.eventOrder[1] != "plan_step_start" ||
		emitter.eventOrder[2] != "step_todo_update" {
		t.Errorf("expected [set_current_step_id, plan_step_start, step_todo_update], got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_SecondUpdateDoesNotResetScope(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: true}})

	// Only the first checklist update for a step sets the scope — subsequent
	// updates (item checked off) must not call SetCurrentStepID again.
	if len(emitter.setCurrentStepIDs) != 1 {
		t.Errorf("expected 1 SetCurrentStepID (deduped on second update), got %d", len(emitter.setCurrentStepIDs))
	}
}

func TestInlineStepLifecycle_OnChecklistUpdate_StandaloneDoesNotSetScope(t *testing.T) {
	emitter := &mockEmitter{}
	lc := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())

	lc.onChecklistUpdate("", []agent.TodoItem{{Text: "Standalone", Checked: false}})

	if len(emitter.setCurrentStepIDs) != 0 {
		t.Errorf("standalone checklist should NOT call SetCurrentStepID, got %d calls", len(emitter.setCurrentStepIDs))
	}
}

func TestInlineStepLifecycle_CompleteStep_ClearsCurrentStepID(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "S", Description: "D"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeStep("step_1", true, "")

	// After completion: [set step_1, plan_step_start, step_todo_update, plan_step_complete, set ""].
	if len(emitter.setCurrentStepIDs) != 2 {
		t.Fatalf("expected 2 SetCurrentStepID calls (set + clear), got %d", len(emitter.setCurrentStepIDs))
	}
	if emitter.setCurrentStepIDs[0] != "step_1" {
		t.Errorf("expected first SetCurrentStepID('step_1'), got %q", emitter.setCurrentStepIDs[0])
	}
	if emitter.setCurrentStepIDs[1] != "" {
		t.Errorf("expected second SetCurrentStepID('') to clear, got %q", emitter.setCurrentStepIDs[1])
	}
	// The clear must happen AFTER PlanStepComplete so the complete event
	// itself is still scoped (harmless either way, but consistent ordering).
	if emitter.eventOrder[len(emitter.eventOrder)-1] != "set_current_step_id" {
		t.Errorf("expected set_current_step_id last (after plan_step_complete), got %v", emitter.eventOrder)
	}
}

func TestInlineStepLifecycle_CompleteStep_NotStartedInPlanStillClearsScope(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_4", Summary: "V", Description: "V"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	// Step was never started via checklist — completeStep synthesizes start
	// then complete. The scope should still be cleared afterwards.
	lc.completeStep("step_4", true, "")

	if len(emitter.setCurrentStepIDs) != 1 {
		t.Fatalf("expected 1 SetCurrentStepID (clear only, no start), got %d", len(emitter.setCurrentStepIDs))
	}
	if emitter.setCurrentStepIDs[0] != "" {
		t.Errorf("expected SetCurrentStepID('') to clear, got %q", emitter.setCurrentStepIDs[0])
	}
}

func TestInlineStepLifecycle_CompleteAll_ClearsCurrentStepID(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{{ID: "step_1", Summary: "A", Description: "A"}},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeAll(true, "")

	// [set step_1, plan_step_start, step_todo_update, plan_step_complete, set ""]
	if len(emitter.setCurrentStepIDs) != 2 {
		t.Fatalf("expected 2 SetCurrentStepID calls (set + clear), got %d", len(emitter.setCurrentStepIDs))
	}
	if emitter.setCurrentStepIDs[len(emitter.setCurrentStepIDs)-1] != "" {
		t.Errorf("expected last SetCurrentStepID('') to clear after completeAll, got %q",
			emitter.setCurrentStepIDs[len(emitter.setCurrentStepIDs)-1])
	}
}

func TestInlineStepLifecycle_StepTransition_UpdatesScopePerStep(t *testing.T) {
	emitter := &mockEmitter{}
	bb := conductor.NewMapBlackboard()
	bb.SetPlan(&conductor.Plan{
		Steps: []conductor.PlanStep{
			{ID: "step_1", Summary: "A", Description: "A"},
			{ID: "step_2", Summary: "B", Description: "B"},
		},
	})

	lc := newInlineStepLifecycle(emitter, bb)
	// Start and complete step_1, then start step_2.
	lc.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "A", Checked: false}})
	lc.completeStep("step_1", true, "")
	lc.onChecklistUpdate("step_2", []agent.TodoItem{{Text: "B", Checked: false}})

	// Expected SetCurrentStepID sequence: "step_1", "", "step_2".
	want := []string{"step_1", "", "step_2"}
	if len(emitter.setCurrentStepIDs) != len(want) {
		t.Fatalf("expected %d SetCurrentStepID calls, got %d: %v", len(want), len(emitter.setCurrentStepIDs), emitter.setCurrentStepIDs)
	}
	for i, w := range want {
		if emitter.setCurrentStepIDs[i] != w {
			t.Errorf("SetCurrentStepID[%d] = %q, want %q", i, emitter.setCurrentStepIDs[i], w)
		}
	}
}

// wantStandaloneRejection is the exact message newChecklistGuard returns for a
// rejected standalone checklist. Kept verbatim so the guard's model-facing
// wording is pinned by the tests.
const wantStandaloneRejection = "a plan has been declared; a standalone checklist (without step_id) is only valid for plan-less tasks — pass the step_id of the plan step you are executing, and do not list plan steps as checklist items (a checklist tracks sub-tasks within a single step)"

// TestNewChecklistGuard_Matrix pins the guard decision table: an empty step_id
// is rejected only while the plan workflow is active AND no standalone checklist
// was emitted earlier in the run. A non-empty step_id is always allowed, and an
// inactive run always allows a standalone checklist.
func TestNewChecklistGuard_Matrix(t *testing.T) {
	tests := []struct {
		name         string
		declared     bool
		continuable  bool
		standalone   bool
		stepID       string
		wantRejected bool
	}{
		{
			name:         "active_declared_without_standalone_rejects_empty",
			declared:     true,
			stepID:       "",
			wantRejected: true,
		},
		{
			name:         "active_continuable_without_standalone_rejects_empty",
			continuable:  true,
			stepID:       "",
			wantRejected: true,
		},
		{
			name:         "active_declared_with_standalone_allows_empty",
			declared:     true,
			standalone:   true,
			stepID:       "",
			wantRejected: false,
		},
		{
			name:         "inactive_without_standalone_allows_empty",
			stepID:       "",
			wantRejected: false,
		},
		{
			name:         "inactive_with_standalone_allows_empty",
			standalone:   true,
			stepID:       "",
			wantRejected: false,
		},
		{
			name:         "active_step_id_always_allowed",
			declared:     true,
			stepID:       "step_1",
			wantRejected: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ps := newPlanRunState(tc.continuable)
			if tc.declared {
				ps.markDeclared()
			}
			if tc.standalone {
				ps.markStandaloneChecklist()
			}
			guard := newChecklistGuard(ps)

			got := guard(tc.stepID)
			if tc.wantRejected {
				if got != wantStandaloneRejection {
					t.Errorf("expected standalone rejection message, got %q", got)
				}
				return
			}
			if got != "" {
				t.Errorf("expected the call to be allowed, got rejection %q", got)
			}
		})
	}
}

// TestNewChecklistGuard_NilPlanStateAllowsStandalone documents the defensive
// nil branch: with no plan state (direct/test construction) a standalone
// checklist is always allowed.
func TestNewChecklistGuard_NilPlanStateAllowsStandalone(t *testing.T) {
	guard := newChecklistGuard(nil)
	if got := guard(""); got != "" {
		t.Errorf("expected standalone allowed with nil planState, got rejection %q", got)
	}
	if got := guard("step_1"); got != "" {
		t.Errorf("expected step-scoped allowed with nil planState, got rejection %q", got)
	}
}

// TestInlineStepLifecycle_OnChecklistUpdate_StandaloneSetsFlag verifies that an
// empty-step_id update records the standalone flag on planState, while a
// step-scoped update does not — and that a nil planState (direct construction)
// is tolerated.
func TestInlineStepLifecycle_OnChecklistUpdate_StandaloneSetsFlag(t *testing.T) {
	emitter := &mockEmitter{}

	// Empty step_id → flag set.
	ps := newPlanRunState(false)
	lc := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())
	lc.planState = ps
	lc.onChecklistUpdate("", []agent.TodoItem{{Text: "Standalone", Checked: false}})
	if !ps.hasStandaloneChecklist() {
		t.Fatal("expected standalone checklist flag set after an empty step_id update")
	}

	// Step-scoped update → flag untouched.
	ps2 := newPlanRunState(false)
	lc2 := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())
	lc2.planState = ps2
	lc2.onChecklistUpdate("step_1", []agent.TodoItem{{Text: "Step", Checked: false}})
	if ps2.hasStandaloneChecklist() {
		t.Error("a step-scoped update must not set the standalone checklist flag")
	}

	// Nil planState must not panic (direct construction path).
	lc3 := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())
	lc3.onChecklistUpdate("", []agent.TodoItem{{Text: "Standalone", Checked: false}})
}

// TestChecklistGuard_StandaloneBeforeDeclareThenDeclareScenario covers the
// motivating scenario: the model emits a standalone checklist, THEN declares a
// plan in the same run. The subsequent empty-step_id update must still be
// accepted (the standalone checklist existed at declaration time), while the
// standalone lifecycle behavior (no PlanStepStart, no SetCurrentStepID) is
// unchanged.
func TestChecklistGuard_StandaloneBeforeDeclareThenDeclareScenario(t *testing.T) {
	emitter := &mockEmitter{}
	ps := newPlanRunState(false)
	lc := newInlineStepLifecycle(emitter, conductor.NewMapBlackboard())
	lc.planState = ps
	guard := newChecklistGuard(ps)

	// 1. Before any plan: standalone is allowed and gets recorded.
	if msg := guard(""); msg != "" {
		t.Fatalf("inactive run must allow a standalone checklist, got %q", msg)
	}
	lc.onChecklistUpdate("", []agent.TodoItem{{Text: "Plan-less first", Checked: false}})

	// 2. Declare a plan in the SAME run.
	ps.markDeclared()

	// 3. The follow-up empty-step_id update is still accepted.
	if msg := guard(""); msg != "" {
		t.Fatalf("standalone emitted before declare must stay accepted after declare, got %q", msg)
	}
	lc.onChecklistUpdate("", []agent.TodoItem{{Text: "Plan-less first", Checked: true}})

	// 4. Step-scoped updates remain accepted.
	if msg := guard("step_1"); msg != "" {
		t.Errorf("step-scoped update must be allowed, got %q", msg)
	}

	// Standalone lifecycle is unchanged: two standalone updates, both emit only
	// StepTodoUpdate — no PlanStepStart, no SetCurrentStepID.
	if len(emitter.stepTodoUpdates) != 2 {
		t.Fatalf("expected 2 StepTodoUpdate (one per standalone call), got %d", len(emitter.stepTodoUpdates))
	}
	for i, u := range emitter.stepTodoUpdates {
		if u.stepID != "" {
			t.Errorf("stepTodoUpdates[%d]: expected empty step_id, got %q", i, u.stepID)
		}
	}
	if len(emitter.planStepStarts) != 0 {
		t.Errorf("standalone checklists must NOT emit PlanStepStart, got %d", len(emitter.planStepStarts))
	}
	if len(emitter.setCurrentStepIDs) != 0 {
		t.Errorf("standalone checklists must NOT call SetCurrentStepID, got %d", len(emitter.setCurrentStepIDs))
	}
}

// TestChecklistGuard_DeclareFirstRejectsStandalone is the negative counterpart:
// when a plan is declared with NO prior standalone checklist, a subsequent
// empty-step_id update is rejected.
func TestChecklistGuard_DeclareFirstRejectsStandalone(t *testing.T) {
	ps := newPlanRunState(false)
	guard := newChecklistGuard(ps)

	// Declare first — no standalone checklist was ever emitted.
	ps.markDeclared()

	got := guard("")
	if got != wantStandaloneRejection {
		t.Fatalf("declare-first run must reject a standalone checklist, got %q", got)
	}
}

// stepClock returns a deterministic clock that advances one second per read, so
// a step started on one call and completed on the next has a one-second
// duration without the test sleeping for it.
func stepClock(base time.Time) func() time.Time {
	var reads int
	return func() time.Time {
		reads++
		return base.Add(time.Duration(reads) * time.Second)
	}
}
