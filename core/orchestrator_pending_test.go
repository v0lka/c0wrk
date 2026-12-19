package core

// Pending-step substitution tests (ADR-158 §1–§2,
// specs/decisions/158-pause-resume-continuity-execution-tree.md): the resume
// wave settles the paused work before the first LLM call and the checkpoint's
// pending step receives that outcome as its real observation — before the
// trajectory is seeded into the context manager and before it is persisted.
// Covers the legacy checkpoint forms (no pending marker), the registry waits
// (re-executed) and the plain wait (neutral — its timer is never re-run),
// the neutral result for every other tool, the explicit resumable error when
// reconstruction is impossible, the neutral nudge heading and the persisted
// trajectory.

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
)

// trajectoryRecordingStore records every SaveTrajectory snapshot on top of
// the delegation-spec recorder, so a test can read what the resumed run
// persisted as its checkpoint.
type trajectoryRecordingStore struct {
	specRecordingStore
	mu       sync.Mutex
	saved    [][]agent.Step
	saveErr  error
	saveHook func([]agent.Step)
}

func (s *trajectoryRecordingStore) SaveTrajectory(taskID string, steps []agent.Step) error {
	s.mu.Lock()
	cp := append([]agent.Step(nil), steps...)
	s.saved = append(s.saved, cp)
	s.mu.Unlock()
	if s.saveHook != nil {
		s.saveHook(cp)
	}
	return s.saveErr
}

func (s *trajectoryRecordingStore) lastSaved() []agent.Step {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.saved) == 0 {
		return nil
	}
	return s.saved[len(s.saved)-1]
}

func (s *trajectoryRecordingStore) savedCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.saved)
}

// pausedDelegateBB seeds the standard "one paused delegate + its spec" shape
// the tests below resume from, on a blackboard with the given id.
func pausedDelegateBB(t *testing.T, taskID string, store TaskPersistence) *delegSpecBB {
	t.Helper()
	bb := newDelegSpecBB(taskID, store)
	bb.SetOriginalRequest("delegate the work")
	bb.SetStepResult("del_1", "", agent.ErrPaused, []agent.Step{{
		Thought:     "partially done",
		Action:      llm.ToolCall{ID: "p1", Name: "bash_exec", Input: json.RawMessage(`{"command":"echo part1","timeout":"5s"}`)},
		Observation: "part1",
	}})
	bb.specs = []coretools.DelegationSpec{{
		Task: coretools.DelegationTask{ID: "del_1", Summary: "s", Task: "do work"},
	}}
	return bb
}

// TestResumePending_LegacyCompletedStepConvertedInPlace: a pre-ADR checkpoint
// recorded the delegate call as a COMPLETED step whose observation was the
// retired pause prose. Resume converts that step into the pending form and
// substitutes the relaunch's real result in place — no second delegate step,
// no pause text, and the caller's trajectory slice is never mutated.
func TestResumePending_LegacyCompletedStepConvertedInPlace(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("del_1 done")}, // wave: del_1 continues from its checkpoint
		{respond: executorFinishResponse("all done")},   // the conductor's only LLM call
	}}
	o, _, rec, store := newFunnelOrchestrator(t, caller)
	bb := pausedDelegateBB(t, "task-legacy-inplace", store)

	// The pre-ADR-158 delegate result for a paused unit: a normal (non-error)
	// result whose only content described the mechanism.
	legacyProse := "## Delegations paused\n\n- del_1 (paused by the user at a step boundary; its partial trajectory is checkpointed and the system resumes it automatically when the task resumes)\n\n"
	resumeSteps := []agent.Step{{
		Thought:     "delegating the work",
		Action:      llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_1","summary":"s","task":"do work"}]}`)},
		Observation: legacyProse,
		IsUntrusted: true,
	}, {
		UserNudge: "work-state summary",
	}}
	original := append([]agent.Step(nil), resumeSteps...)

	res, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}

	// The caller's slice is untouched: the legacy step keeps its prose and
	// its completed shape (the substitution works on a copy).
	if resumeSteps[0].Pending || resumeSteps[0].Observation != legacyProse {
		t.Errorf("caller's trajectory was mutated: %+v", resumeSteps[0])
	}
	if len(resumeSteps) != len(original) {
		t.Errorf("caller's trajectory length = %d, want %d (no step inserted for the in-place form)", len(resumeSteps), len(original))
	}

	cms := rec.snapshot()
	conductorCM := cms[len(cms)-1]
	seeded := conductorCM.SeededSteps()
	if len(seeded) != 2 {
		t.Fatalf("seeded trajectory = %d steps, want 2 (the converted step + the nudge step): %+v", len(seeded), seeded)
	}
	step := seeded[0]
	if step.Action.Name != "delegate" || step.Action.ID != "c1" || step.Thought != "delegating the work" {
		t.Errorf("converted step lost the model's call: %+v", step)
	}
	if step.Pending || step.IsError {
		t.Errorf("converted step still pending/error after substitution: pending=%v isError=%v", step.Pending, step.IsError)
	}
	for _, want := range []string{"### del_1", "Status: completed", "del_1 done"} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("substituted observation lacks %q:\n%s", want, step.Observation)
		}
	}
	if !step.IsUntrusted {
		t.Errorf("converted delegate step lost its untrusted stamp (ASI07): %+v", step)
	}
	assertNoPauseText(t, "substituted observation", step.Observation)
	if seeded[1].UserNudge != "work-state summary" {
		t.Errorf("nudge step after the converted step = %+v, want the work-state summary preserved", seeded[1])
	}
	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

// TestResumePending_LegacySynthesizedFromLedgerSpecs: a legacy checkpoint with
// NO orchestration step at all (the executor once abandoned the interrupted
// call without recording it) is rebuilt from the ledger specs — a delegate
// step carrying the relaunchable top-level units' registered tasks is
// inserted after the last action step and before the trailing nudge steps,
// then substituted with the relaunches' outcomes.
func TestResumePending_LegacySynthesizedFromLedgerSpecs(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("unit done")}, // wave: del_1 (checkpoint) and del_2 (fresh), in parallel
		{respond: executorFinishResponse("unit done")},
		{respond: executorFinishResponse("all done")}, // the conductor's only LLM call
	}}
	o, emitter, rec, store := newFunnelOrchestrator(t, caller)

	bb := newUnitLedgerBB("task-legacy-synth", store)
	bb.SetOriginalRequest("do the delegated work")
	checkpoint := []agent.Step{{
		Thought:     "prior",
		Action:      llm.ToolCall{ID: "c1", Name: "bash_exec", Input: json.RawMessage(`{"command":"echo hi","timeout":"5s"}`)},
		Observation: "hi",
	}}
	// del_1 paused with a checkpoint; del_2 interrupted without one (fresh).
	seedLedgerUnit(t, bb, "", "del_1", units.UnitKindSubagent, units.UnitStatusPaused, "", 0,
		coretools.DelegationTask{ID: "del_1", Summary: "first", Task: "do the first thing"}, checkpoint)
	bb.SetStepResult("del_1", "", agent.ErrPaused, checkpoint)
	seedLedgerUnit(t, bb, "", "del_2", units.UnitKindSubagent, units.UnitStatusInterrupted, "", 0,
		coretools.DelegationTask{ID: "del_2", Summary: "second", Task: "do the second thing", Mode: "async"}, nil)

	// A trajectory with no delegate step: an ordinary step plus the two
	// trailing nudge-only steps the session manager appends after a checkpoint.
	resumeSteps := []agent.Step{
		{Thought: "reading", Action: llm.ToolCall{ID: "r1", Name: "read_file", Input: json.RawMessage(`{"path":"a.go"}`)}, Observation: "contents"},
		{UserNudge: "work-state summary"},
		{UserNudge: "please continue"},
	}
	original := append([]agent.Step(nil), resumeSteps...)

	res, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}
	if len(resumeSteps) != len(original) {
		t.Errorf("caller's trajectory length = %d, want %d (the synthesized step never lands in the caller's slice)", len(resumeSteps), len(original))
	}
	for _, id := range []string{"del_1", "del_2"} {
		if n := emitter.launchCount(id); n != 1 {
			t.Errorf("SubAgentLaunch for %s = %d, want 1 (the wave relaunch)", id, n)
		}
	}

	cms := rec.snapshot()
	seeded := cms[len(cms)-1].SeededSteps()
	if len(seeded) != 4 {
		t.Fatalf("seeded trajectory = %d steps, want 4 (read_file + synthesized delegate + 2 nudges): %+v", len(seeded), seeded)
	}
	if seeded[0].Action.Name != "read_file" || seeded[2].UserNudge != "work-state summary" || seeded[3].UserNudge != "please continue" {
		t.Errorf("synthesized step was not inserted between the last action and the nudges: %+v", seeded)
	}
	step := seeded[1]
	if step.Action.Name != "delegate" || step.Action.ID == "" {
		t.Fatalf("synthesized step = %+v, want a delegate action with a tool-call id", step)
	}
	var params struct {
		Tasks []coretools.DelegationTask `json:"tasks"`
	}
	if err := json.Unmarshal(step.Action.Input, &params); err != nil {
		t.Fatalf("synthesized delegate input is unparseable: %v", err)
	}
	if len(params.Tasks) != 2 || params.Tasks[0].ID != "del_1" || params.Tasks[1].ID != "del_2" || params.Tasks[1].Mode != "async" {
		t.Errorf("synthesized delegate tasks = %+v, want the ledger's top-level specs in ledger order", params.Tasks)
	}
	if step.Pending {
		t.Errorf("synthesized step still carries the pending marker: %+v", step)
	}
	for _, want := range []string{"### del_1", "### del_2", "Status: completed", "unit done"} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("substituted observation lacks %q:\n%s", want, step.Observation)
		}
	}
	assertNoPauseText(t, "substituted observation", step.Observation)
	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

// TestResumePending_LegacyExecutePlanSynthesizedFromPausedPlanStep: a legacy
// checkpoint paused mid-execute_plan carries a paused PLAN-STEP unit in the
// ledger but no execute_plan step; the step is synthesized (`{}`), the plan
// arm runs (s1 from its checkpoint, s2 fresh) and the substituted report
// lists both steps completed.
func TestResumePending_LegacyExecutePlanSynthesizedFromPausedPlanStep(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("s1 done")}, // wave: s1 continues from its checkpoint
		{respond: executorFinishResponse("s2 done")},
		{respond: executorFinishResponse("all done")}, // the conductor's only LLM call
	}}
	o, _, rec, store := newFunnelOrchestrator(t, caller)

	bb := newUnitLedgerBB("task-legacy-plan", store)
	bb.SetOriginalRequest("build it")
	bb.SetPlan(&conductor.Plan{Steps: []conductor.PlanStep{
		{ID: "s1", Summary: "Do the groundwork", Description: "What: groundwork\nHow: tools\nWhere: repo\nAcceptance Criteria: done"},
		{ID: "s2", Summary: "Wrap up", Description: "What: wrap\nHow: tools\nWhere: repo\nAcceptance Criteria: done", DependsOn: []string{"s1"}},
	}})
	checkpoint := []agent.Step{{
		Thought:     "prior",
		Action:      llm.ToolCall{ID: "c1", Name: "bash_exec", Input: json.RawMessage(`{"command":"echo hi","timeout":"5s"}`)},
		Observation: "hi",
	}}
	seedLedgerUnit(t, bb, "", "s1", units.UnitKindPlanStep, units.UnitStatusPaused, "", 0,
		coretools.DelegationTask{ID: "s1", Summary: "Do the groundwork", Task: "groundwork"}, checkpoint)
	bb.SetStepResult("s1", "", agent.ErrPaused, checkpoint)

	resumeSteps := []agent.Step{
		{Thought: "declared", Action: llm.ToolCall{ID: "d1", Name: "declare_plan", Input: json.RawMessage(`{}`)}, Observation: "Plan declared"},
	}
	res, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}
	for _, step := range []struct{ id, want string }{{"s1", "s1 done"}, {"s2", "s2 done"}} {
		if sr, ok := bb.GetStepResult(step.id); !ok || sr.Error != nil || sr.FullOutput != step.want {
			t.Errorf("%s after resume = %+v (ok=%v), want successful %q", step.id, sr, ok, step.want)
		}
	}
	cms := rec.snapshot()
	seeded := cms[len(cms)-1].SeededSteps()
	if len(seeded) != 2 || seeded[0].Action.Name != "declare_plan" || seeded[1].Action.Name != "execute_plan" {
		t.Fatalf("seeded trajectory = %+v, want [declare_plan, synthesized execute_plan]", seeded)
	}
	step := seeded[1]
	if step.Pending || step.Action.ID == "" {
		t.Errorf("synthesized execute_plan step = %+v, want a non-pending step with a tool-call id", step)
	}
	for _, want := range []string{"Plan execution completed — 2 step(s) succeeded.", "[s1] Do the groundwork — completed", "[s2] Wrap up — completed"} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("substituted execute_plan observation lacks %q:\n%s", want, step.Observation)
		}
	}
	assertNoPauseText(t, "substituted execute_plan observation", step.Observation)
	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

// TestResumePending_WaitReExecuted: a pending wait_for_one is re-executed
// against a registry seeded with the wave's settled delegations and returns
// the live wait's settled block (Status + Output), untrusted-stamped like the
// tool; a pending plain wait is NOT re-run — its wall-clock timer would park
// Resume for up to the 600 s clamp before the first LLM call — and resolves
// to the neutral interrupted fact (the wait never returned).
func TestResumePending_WaitReExecuted(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("del_1 done")}, // wave: del_1 settles
		{respond: executorFinishResponse("all done")},   // the conductor's only LLM call
	}}
	o, _, rec, store := newFunnelOrchestrator(t, caller)
	// The real wait tool, so the substituted step carries its Untrusted stamp
	// (ASI07) exactly as a live wait result would.
	o.toolRegistry.Register(coretools.NewWaitForOneTool())
	bb := pausedDelegateBB(t, "task-pending-wait", store)

	resumeSteps := []agent.Step{
		{Thought: "launching", Action: llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_1","summary":"s","task":"do work","mode":"async"}]}`)}, Observation: "## Async delegations launched\n\n- del_1 (running in background)"},
		{Thought: "waiting", Action: llm.ToolCall{ID: "c2", Name: "wait_for_one", Input: json.RawMessage(`{"delegate_id":"del_1"}`)}, Pending: true},
		// A long plain wait: re-running it would stall the resume for the
		// full request. The run is bounded by a 5 s deadline instead of a
		// post-hoc elapsed check — a regression that re-runs the timer fails
		// fast here (the wait tool returns ctx.Err() and Resume surfaces it),
		// never after parking for the 600 s clamp.
		{Thought: "pausing", Action: llm.ToolCall{ID: "c3", Name: "wait", Input: json.RawMessage(`{"seconds":600}`)}, Pending: true},
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := o.Resume(ctx, bb, nil, t.TempDir(), resumeSteps, nil, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	cms := rec.snapshot()
	seeded := cms[len(cms)-1].SeededSteps()
	if len(seeded) != 3 {
		t.Fatalf("seeded trajectory = %d steps, want 3: %+v", len(seeded), seeded)
	}
	waitOne := seeded[1]
	if waitOne.Pending || waitOne.IsError {
		t.Errorf("wait_for_one step = pending %v isError %v, want substituted", waitOne.Pending, waitOne.IsError)
	}
	for _, want := range []string{"### del_1", "Status: completed", "del_1 done"} {
		if !strings.Contains(waitOne.Observation, want) {
			t.Errorf("re-executed wait_for_one observation lacks %q:\n%s", want, waitOne.Observation)
		}
	}
	if !waitOne.IsUntrusted {
		t.Errorf("re-executed wait_for_one lost the tool's untrusted stamp (ASI07): %+v", waitOne)
	}
	assertNoPauseText(t, "re-executed wait_for_one observation", waitOne.Observation)

	wait := seeded[2]
	if wait.Pending || wait.IsError || wait.Observation != coretools.InterruptedCallObservation {
		t.Errorf("plain wait step = %+v, want the neutral interrupted result (its timer is never re-run)", wait)
	}
	if wait.Observation == "Waited 600s." {
		t.Errorf("plain wait re-ran its wall-clock timer inside Resume")
	}
	if want := o.toolRegistry.IsToolUntrusted("wait"); wait.IsUntrusted != want {
		t.Errorf("plain wait untrusted stamp = %v, want the tool's %v", wait.IsUntrusted, want)
	}
	assertNoPauseText(t, "neutral wait observation", wait.Observation)
	if got := caller.consumed(); got != len(caller.script) {
		t.Errorf("script consumed %d/%d — the run deviated", got, len(caller.script))
	}
}

// TestResumePending_OtherToolGetsNeutralInterruptedResult: a pending call
// outside the orchestration/wait set cannot be given a real result; it gets
// the neutral fact about the tool (interrupted, side effects possible), with
// the tool's own untrusted stamp and no error flag.
func TestResumePending_OtherToolGetsNeutralInterruptedResult(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("all done")},
	}}
	o, _, rec, store := newFunnelOrchestrator(t, caller)
	bb := newDelegSpecBB("task-pending-neutral", store)
	bb.SetOriginalRequest("run a command")

	resumeSteps := []agent.Step{{
		Thought: "running",
		Action:  llm.ToolCall{ID: "c1", Name: "bash_exec", Input: json.RawMessage(`{"command":"make build","timeout":"5s"}`)},
		Pending: true,
	}}
	if _, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	cms := rec.snapshot()
	seeded := cms[len(cms)-1].SeededSteps()
	if len(seeded) != 1 {
		t.Fatalf("seeded trajectory = %+v, want the single pending step", seeded)
	}
	step := seeded[0]
	if step.Pending || step.IsError || step.Observation != coretools.InterruptedCallObservation {
		t.Errorf("neutral substitution = %+v", step)
	}
	if want := o.toolRegistry.IsToolUntrusted("bash_exec"); step.IsUntrusted != want {
		t.Errorf("neutral substitution untrusted stamp = %v, want the tool's %v", step.IsUntrusted, want)
	}
	if strings.Contains(step.Observation, "paus") {
		t.Errorf("neutral result speaks about the pause: %q", step.Observation)
	}
}

// TestResumePending_ReconstructionImpossibleIsResumableError: a pending call
// whose units the wave cannot settle fails the resume EXPLICITLY with an
// error wrapping tools.ErrPendingReconstruction — never a placeholder — and
// leaves the caller's checkpoint untouched (the session manager turns the
// error into task_failed_resumable).
func TestResumePending_ReconstructionImpossibleIsResumableError(t *testing.T) {
	t.Run("delegate names an unknown unit", func(t *testing.T) {
		caller := &pauseScriptLLM{script: []pauseScriptStep{}} // nothing to settle, no LLM call may happen
		o, _, _, store := newFunnelOrchestrator(t, caller)
		bb := newDelegSpecBB("task-pending-unknown", store)
		bb.SetOriginalRequest("delegate the work")

		resumeSteps := []agent.Step{{
			Thought:     "delegating",
			Action:      llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_x","summary":"s","task":"do work"}]}`)},
			Pending:     true,
			IsUntrusted: true,
		}}
		_, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "")
		if !errors.Is(err, coretools.ErrPendingReconstruction) {
			t.Fatalf("Resume error = %v, want an error wrapping ErrPendingReconstruction", err)
		}
		if !strings.Contains(err.Error(), "del_x") {
			t.Errorf("Resume error does not name the unreconstructable unit: %v", err)
		}
		if resumeSteps[0].Pending != true || resumeSteps[0].Observation != "" {
			t.Errorf("caller's checkpoint was mutated on a failed reconstruction: %+v", resumeSteps[0])
		}
		if got := caller.consumed(); got != 0 {
			t.Errorf("script consumed %d entries, want 0 (no LLM call before an explicit failure)", got)
		}
	})
	t.Run("execute_plan without a plan", func(t *testing.T) {
		caller := &pauseScriptLLM{script: []pauseScriptStep{}}
		o, _, _, store := newFunnelOrchestrator(t, caller)
		bb := newDelegSpecBB("task-pending-noplan", store)
		bb.SetOriginalRequest("run the plan")

		resumeSteps := []agent.Step{{
			Action:  llm.ToolCall{ID: "c1", Name: "execute_plan", Input: json.RawMessage(`{}`)},
			Pending: true,
		}}
		_, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "")
		if !errors.Is(err, coretools.ErrPendingReconstruction) {
			t.Fatalf("Resume error = %v, want an error wrapping ErrPendingReconstruction", err)
		}
		if got := caller.consumed(); got != 0 {
			t.Errorf("script consumed %d entries, want 0", got)
		}
	})
}

// TestResumePending_NudgeUsesNeutralHeading: the user's nudge reaches the
// conductor task message and every relaunched subagent under "##
// User follow-up" — the user's own words, no "on resume" reference.
func TestResumePending_NudgeUsesNeutralHeading(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("del_1 done")},
		{respond: executorFinishResponse("all done")},
	}}
	o, _, rec, store := newFunnelOrchestrator(t, caller)
	bb := pausedDelegateBB(t, "task-pending-nudge", store)
	resumeSteps := []agent.Step{{
		Action:  llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_1","summary":"s","task":"do work"}]}`)},
		Pending: true,
	}}
	if _, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, "also check the tests"); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	cms := rec.snapshot()
	conductorTask := cms[len(cms)-1].taskDefinition
	if want := "delegate the work\n\n## User follow-up\n\nalso check the tests"; conductorTask != want {
		t.Errorf("conductor task message = %q, want %q", conductorTask, want)
	}
	assertNoPauseText(t, "conductor task message", conductorTask)

	var subagentTask string
	for _, cm := range cms {
		if strings.Contains(cm.taskDefinition, "do work") {
			subagentTask = cm.taskDefinition
		}
	}
	if !strings.Contains(subagentTask, "## User follow-up\n\nalso check the tests") {
		t.Errorf("relaunched subagent task text lacks the nudge under the neutral heading: %q", subagentTask)
	}
	assertNoPauseText(t, "subagent task text", subagentTask)
}

// TestResumePending_PersistedTrajectoryCarriesSubstitutedStep: the
// substitution happens BEFORE the trajectory is persisted — the checkpoint
// the resumed run writes (its final flush) carries the delegate step with the
// settled observation and no pending marker, so a later reader (history
// rebuild, the next resume's work-state digest) sees the same step the model
// saw.
func TestResumePending_PersistedTrajectoryCarriesSubstitutedStep(t *testing.T) {
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("del_1 done")},
		{respond: executorFinishResponse("all done")},
	}}
	o, _, _, _ := newFunnelOrchestrator(t, caller)
	store := &trajectoryRecordingStore{}
	o.SetTaskStore(store)
	bb := pausedDelegateBB(t, "task-pending-persist", store)

	resumeSteps := []agent.Step{{
		Action:  llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_1","summary":"s","task":"do work"}]}`)},
		Pending: true,
	}}
	if _, err := o.Resume(context.Background(), bb, nil, t.TempDir(), resumeSteps, nil, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	saved := store.lastSaved()
	if len(saved) < 1 || store.savedCount() == 0 {
		t.Fatalf("no trajectory was persisted (saved %d snapshots)", store.savedCount())
	}
	step := saved[0]
	if step.Action.Name != "delegate" || step.Pending {
		t.Errorf("persisted delegate step = %+v, want the substituted (non-pending) step", step)
	}
	for _, want := range []string{"### del_1", "Status: completed", "del_1 done"} {
		if !strings.Contains(step.Observation, want) {
			t.Errorf("persisted observation lacks %q:\n%s", want, step.Observation)
		}
	}
	if resumeSteps[0].Pending != true {
		t.Errorf("caller's checkpoint was mutated: %+v", resumeSteps[0])
	}
}
