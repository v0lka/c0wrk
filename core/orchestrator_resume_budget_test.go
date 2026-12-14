package core

import (
	"context"
	"errors"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/fl1nt/llm"
)

// TestResume_TrajectoryBeyondBudget_PersistsCheckpointAndFailsHonestly is the
// end-to-end core regression for the amnesic-resume data loss: a persisted
// trajectory LONGER than the resumed budget (95 seeded steps vs. maxSteps 90 =
// defaultResumeComplexity 3 × stepsPerComplexity 30) with an LLM that fails
// unrecoverably on its first call. The old budget arithmetic never entered the
// loop (startStep sat beyond effectiveMaxSteps+1), so nothing synced, and the
// final Flush wrote an EMPTY trajectory over the persisted checkpoint —
// destroying the only copy of the prior work and turning every later resume
// into a fresh start. Now the loop enters, the LLM failure propagates as a
// real error (not a silent zero-step partial), and the flushed trajectory
// still contains every seeded step.
func TestResume_TrajectoryBeyondBudget_PersistsCheckpointAndFailsHonestly(t *testing.T) {
	store := &trajectoryTaskStore{}
	mockLLM := &mockLLMCaller{err: errors.New("llm: unrecoverable provider failure (500)")}
	emitter := &spyEmitter{}
	orch := newResumeTestOrchestrator(t, mockLLM, emitter, nil)
	orch.SetTaskStore(store)

	bb := &testPersistableBlackboard{
		MapBlackboard: conductor.NewMapBlackboard(),
		taskID:        "task-amnesia",
		store:         store,
	}
	bb.SetOriginalRequest("debug blackboard fact display bug")

	// 95 > 90: the seeded trajectory exceeds the whole step budget — the
	// exact threshold condition from the production incident.
	const seeded = 95
	steps := resumeStepsFixture(seeded)
	_, err := orch.Resume(context.Background(), bb, nil, "", steps, nil, "")
	if err == nil {
		t.Fatal("Resume returned nil error, want the LLM failure to propagate instead of a silent zero-step partial")
	}

	// The persisted trajectory must still hold every seeded step: the
	// composite store was seeded, and the final Flush wrote it.
	last := store.lastSaved()
	if len(last) != seeded {
		t.Fatalf("persisted trajectory = %d steps, want %d (the checkpoint must never shrink on a resumed run)", len(last), seeded)
	}
	if got, want := last[0].Action.ID, steps[0].Action.ID; got != want {
		t.Errorf("persisted step[0].Action.ID = %q, want %q", got, want)
	}
	if got, want := last[seeded-1].Action.ID, steps[seeded-1].Action.ID; got != want {
		t.Errorf("persisted step[%d].Action.ID = %q, want %q", seeded-1, got, want)
	}
}

// TestResume_NonSeedableContextManager_StillPersistsCheckpoint pins fix 1 in
// isolation: when the Conductor fails fast because the ContextManager lacks
// StepSeedable, the ReAct loop never runs and never Syncs — the seeded
// trajectory holder is then the ONLY thing standing between the final Flush
// and the checkpoint's destruction. Without the seeding, this path flushes an
// EMPTY trajectory over the persisted prior work (the amnesic-resume data
// loss, through a different front door than the budget no-op).
func TestResume_NonSeedableContextManager_StillPersistsCheckpoint(t *testing.T) {
	store := &trajectoryTaskStore{}
	// The LLM must never be called: the run fails at the StepSeedable gate.
	mockLLM := &mockLLMCaller{err: errors.New("unreachable: the run must fail before any LLM call")}
	registry := createTestRegistry()
	orch := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory, // plain mockContextManager: NO SeedSteps
		Emitter:        &spyEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	orch.SetTaskStore(store)

	bb := &testPersistableBlackboard{
		MapBlackboard: conductor.NewMapBlackboard(),
		taskID:        "task-failfast",
		store:         store,
	}
	bb.SetOriginalRequest("long running task")

	const seeded = 3
	steps := resumeStepsFixture(seeded)
	_, err := orch.Resume(context.Background(), bb, nil, "", steps, nil, "")
	if err == nil {
		t.Fatal("Resume returned nil error, want the StepSeedable fail-fast error")
	}
	if got := len(mockLLM.calls); got != 0 {
		t.Fatalf("LLM calls = %d, want 0 (the run must fail before any LLM call)", got)
	}

	// The checkpoint survived the failed run: the Flush wrote the seeded
	// holder, so the store still holds every prior step.
	assertStepsEqual(t, store.lastSaved(), steps)
}

// TestResume_ReportsNewStepsBeyondCheckpoint pins HandleResult.NewSteps — the
// number of steps the resumed run itself executed (final trajectory minus the
// seeded checkpoint) — so the session manager can report a zero-progress
// resume honestly instead of an empty-output "[Task completed]" placeholder.
func TestResume_ReportsNewStepsBeyondCheckpoint(t *testing.T) {
	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		executorFinishResponse("resumed output"),
	}}
	emitter := &spyEmitter{}
	var cm *seedableRecordingCM
	orch := newResumeTestOrchestrator(t, mockLLM, emitter, &cm)

	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("long running task")

	steps := resumeStepsFixture(2)
	result, err := orch.Resume(context.Background(), bb, nil, "", steps, nil, "")
	if err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	if result.Output != "resumed output" {
		t.Fatalf("result.Output = %q, want %q", result.Output, "resumed output")
	}
	// 2 seeded steps + 1 new finish step → the run executed exactly 1 step.
	if got, want := result.NewSteps, 1; got != want {
		t.Errorf("result.NewSteps = %d, want %d (steps executed by this run beyond the checkpoint)", got, want)
	}
}
