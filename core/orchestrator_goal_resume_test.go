package core

// Verifier-pass resume continuity (ADR-158 §3): a pause inside the goal
// loop's independent verification pass suspends the request with the phase
// marker on the goal state, and the resume CONTINUES the verifier pass — the
// paused delegations relaunch in the isolated scope from their checkpoints,
// the pending delegate step is substituted, the pass's Conductor is seeded
// with the container checkpoint — with no generator turn and no budget
// re-charge. The mainline funnel keeps skipping the verifier's namespace.

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// verifierResumeFixture is the ledger shape a verifier pause leaves behind:
// the goal_verification container carrying the pass's own trajectory (ending
// in the pending `delegate` call the pause interrupted) and the paused
// delegation underneath it, checkpointed.
const (
	verifierResumeDelegateID = "del_v"
	verifierResumeTask       = "re-run the test suite read-only"
)

func pausedVerifierPassSteps() []agent.Step {
	return []agent.Step{
		{
			Thought:     "reading the report",
			Action:      llm.ToolCall{ID: "v1", Name: "read_final_result", Input: json.RawMessage(`{}`)},
			Observation: "THE WORK PRODUCT",
		},
		{
			Thought: "delegating the test re-run",
			Action: llm.ToolCall{ID: "v2", Name: "delegate", Input: json.RawMessage(
				`{"tasks":[{"id":"` + verifierResumeDelegateID + `","summary":"re-run the tests","task":"` + verifierResumeTask + `"}]}`)},
			Pending: true,
		},
	}
}

func pausedVerifierDelegateCheckpoint() []agent.Step {
	return []agent.Step{{
		Thought:     "started the re-run",
		Action:      llm.ToolCall{ID: "d1", Name: "bash_exec", Input: json.RawMessage(`{"command":"go test ./...","timeout":"5s"}`)},
		Observation: "ok",
	}}
}

// seedPausedVerifierPass records the paused pass's ledger shape: the container
// (checkpoint = the pass's own trajectory, status paused) and the paused child
// delegation (checkpoint = its partial trajectory), both in the verifier's
// isolated namespace and parent-linked.
func seedPausedVerifierPass(t *testing.T, bb *unitLedgerBB, pass, del []agent.Step) {
	t.Helper()
	seedLedgerUnit(t, bb, verifierUnitNamespace, verifierUnitID, units.UnitKindGoalVerification, units.UnitStatusPaused, "", 0,
		tools.DelegationTask{}, pass)
	seedLedgerUnit(t, bb, verifierUnitNamespace, verifierResumeDelegateID, units.UnitKindSubagent, units.UnitStatusPaused, verifierUnitID, 0,
		tools.DelegationTask{ID: verifierResumeDelegateID, Summary: "re-run the tests", Task: verifierResumeTask}, del)
}

// pausedGoalState is the goal state a verifier pause persists: the charged
// turn's met claim, the adjudicated scope carry, and the phase marker.
func pausedGoalState() *goal.GoalState {
	now := time.Now()
	return &goal.GoalState{
		Condition:        "the widget ships",
		VerifyClause:     "go test ./... passes",
		VerificationMode: goal.VerificationModeReDerivation,
		Status:           goal.StatusActive,
		TurnCount:        1,
		CreatedAt:        now,
		LastVerdict:      &goal.Verdict{Status: "met", Reason: "THE WORK PRODUCT", DeclaredAt: now},
		TurnScopeCarry:   &goal.GoalTurnScopeCarry{Paths: []string{"widget.go"}, GitUsable: true},
		PendingVerification: &goal.GoalPendingVerification{
			Turn:             1,
			Attempt:          0,
			VerificationMode: goal.VerificationModeReDerivation,
			PassMode:         goal.VerificationPassFull,
			StartedAt:        now,
		},
	}
}

// newVerifierResumeHarness builds the wave orchestrator (real delegate tool,
// recording context managers, launch recorder) with the verdict channel
// registered and a task store exposing an in-memory unit ledger — the
// durable shape the verifier's isolated sink writes through.
func newVerifierResumeHarness(t *testing.T, caller *pauseScriptLLM, taskID string) (*Orchestrator, *launchRecorder, *cmRecorder, *unitLedgerBB, *memUnitStore) {
	t.Helper()
	emitter := &launchRecorder{}
	rec := &cmRecorder{}
	o := newWaveOrchestrator(t, caller, emitter, rec)
	o.config.GoalLoop.Verification = "independent"
	// The verdict channel must be dispatchable: the resumed verifier declares
	// through declare_verification.
	o.toolRegistry.Register(tools.NewDeclareVerificationTool())
	memStore := newMemUnitStore()
	taskStore := &unitStoreTaskStore{us: memStore}
	o.SetTaskStore(taskStore)
	bb := newUnitLedgerBB(taskID, taskStore)
	// One durable store for both readers: the mainline funnel reads through
	// the blackboard's UnitStore (bb.us) while the verifier's isolated sink
	// reads through the task store's UnitStore — the production adapter
	// exposes the same table through both, so the harness must too.
	bb.us = memStore
	bb.SetOriginalRequest("ship the widget")
	return o, emitter, rec, bb, memStore
}

// forbidGeneratorRunner replaces the generator turn runner with one that
// fails the test if called — a verifier-phase resume must never run the
// generator before the verdict.
func forbidGeneratorRunner(t *testing.T, o *Orchestrator) {
	t.Helper()
	o.goalTurnRunner = func(context.Context, int, string, conductor.Blackboard, []sdktools.ToolDescriptor, string, []llm.Message, conductorDeps) (int, *conductor.ExecutionResult, error) {
		t.Errorf("the generator turn runner was called during a verifier-phase resume (want: the verifier pass continues, no generator turn)")
		return 0, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "must not run"}, nil
	}
}

// findSeededCM returns the recorded context manager whose seeded trajectory
// carries a step with the given tool name.
func findSeededCM(t *testing.T, rec *cmRecorder, tool string) *seedableRecordingCM {
	t.Helper()
	for _, cm := range rec.snapshot() {
		for _, s := range cm.SeededSteps() {
			if s.Action.Name == tool {
				return cm
			}
		}
	}
	t.Fatalf("no context manager was seeded with a %q step (recorded %d managers)", tool, len(rec.snapshot()))
	return nil
}

func verifierUnitRecord(t *testing.T, store *memUnitStore, taskID, id string) units.UnitRecord {
	t.Helper()
	recs, err := units.NewLedger(store, taskID, verifierUnitNamespace).List()
	if err != nil {
		t.Fatalf("ledger List: %v", err)
	}
	rec, ok := findUnit(recs, id)
	if !ok {
		t.Fatalf("unit %q not found in the verifier namespace (have %d units)", id, len(recs))
	}
	return rec
}

func decodeUnitSteps(t *testing.T, rec units.UnitRecord) []agent.Step {
	t.Helper()
	if len(rec.Steps) == 0 {
		return nil
	}
	var steps []agent.Step
	if err := json.Unmarshal(rec.Steps, &steps); err != nil {
		t.Fatalf("unmarshal %q checkpoint: %v", rec.ID, err)
	}
	return steps
}

// TestResumeGoalLoop_VerifierPhase_ContinuesPassFromCheckpoint is the
// headline acceptance test (ADR-158 §3): a goal paused inside its
// verification pass resumes by CONTINUING the pass —
//
//   - the paused verifier delegation relaunches from its checkpoint under the
//     SAME id, launched exactly once, its ContextManager seeded with the
//     checkpoint;
//   - the verifier's Conductor is seeded with the container checkpoint, the
//     pending delegate step SUBSTITUTED with the relaunched result (a live
//     call's shape, no pause text);
//   - the generator turn runner is never called and the LLM script carries
//     no generator call (no budget re-charge);
//   - the verdict settles exactly as on the ordinary path (confirmed → met);
//   - the isolation holds: nothing reached the live task blackboard, the
//     container is never relaunched, and the ledger records the relaunch.
func TestResumeGoalLoop_VerifierPhase_ContinuesPassFromCheckpoint(t *testing.T) {
	const taskID = "task-goal-verifier-resume"
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: del_v continues from its checkpoint and finishes.
		{respond: executorFinishResponse("all tests green")},
		// The resumed verifier: declares a confirmed verdict, then finishes.
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":true,"reason":"the re-run came back clean","evidence":[{"type":"command","ref":"go test ./...","summary":"ok"}]}`)},
		{respond: executorFinishResponse("verified")},
	}}
	o, emitter, rec, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success (the resumed pass confirmed the claim)", res.Status)
	}
	if gs.Status != goal.StatusMet {
		t.Fatalf("goal status = %q, want %q", gs.Status, goal.StatusMet)
	}
	if gs.PendingVerification != nil {
		t.Errorf("PendingVerification = %+v, want nil (the pass settled)", gs.PendingVerification)
	}
	if gs.TurnScopeCarry != nil {
		t.Errorf("TurnScopeCarry = %+v, want nil (consumed by the resumed pass, never leaked to a later turn)", gs.TurnScopeCarry)
	}
	if gs.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1 (no budget re-charge)", gs.TurnCount)
	}
	// No generator turn: exactly the wave call, the verdict and the finish.
	if n := caller.consumed(); n != 3 {
		t.Errorf("LLM calls = %d, want 3 (del_v, declare_verification, finish) — an extra call is a generator turn", n)
	}

	// The paused delegation relaunched under the SAME id, exactly once, and
	// its context manager was seeded from the checkpoint.
	if n := emitter.launchCount(verifierResumeDelegateID); n != 1 {
		t.Errorf("SubAgentLaunch for %s = %d, want 1 (relaunched from the checkpoint)", verifierResumeDelegateID, n)
	}
	delCM := findSeededCM(t, rec, "bash_exec")
	if got := seededStep(t, delCM, "bash_exec").Observation; got != "ok" {
		t.Errorf("del_v's seeded checkpoint observation = %q, want %q", got, "ok")
	}
	// The container is never relaunchable work — the ONLY launch under its id
	// is the resumed verifier pass's SYNTHETIC block open (ADR-159 D6: the
	// block continues under the unit id), never a relaunch by a funnel. The
	// block closes with a successful completion (the pass declared a verdict).
	if n := emitter.launchCountExcept(verifierUnitID, goalVerifierBlockDescription); n != 0 {
		t.Errorf("non-synthetic SubAgentLaunch for the verifier container = %d, want 0 (a container is never relaunchable)", n)
	}
	if n := emitter.launchCount(verifierUnitID); n != 1 {
		t.Errorf("synthetic goal_verification block launches = %d, want 1 (the resumed pass continues the same block)", n)
	}
	if n := emitter.completeCount(verifierUnitID); n != 1 {
		t.Errorf("goal_verification block completions = %d, want 1 (a declared verdict closes the block)", n)
	}

	// The verifier's Conductor was seeded with the container checkpoint and
	// the pending delegate step carries the relaunched result — a live call's
	// shape, no pause text.
	verifierCM := findSeededCM(t, rec, "delegate")
	seeded := verifierCM.SeededSteps()
	if len(seeded) != 2 {
		t.Fatalf("verifier seeded %d steps, want 2 (the container checkpoint)", len(seeded))
	}
	if seeded[0].Action.Name != "read_final_result" || seeded[0].Observation != "THE WORK PRODUCT" {
		t.Errorf("verifier seeded[0] = %+v, want the checkpoint's first step", seeded[0])
	}
	pending := seeded[1]
	if pending.Pending {
		t.Error("the pending delegate step was seeded UNSUBSTITUTED (Pending still set)")
	}
	if pending.Action.Name != "delegate" || pending.Action.ID != "v2" {
		t.Errorf("verifier seeded[1].Action = %+v, want the checkpoint's delegate call v2", pending.Action)
	}
	if !strings.Contains(pending.Observation, "Status: completed") || !strings.Contains(pending.Observation, "all tests green") {
		t.Errorf("the pending delegate step's observation = %q, want the relaunched result (Status: completed + del_v's output)", pending.Observation)
	}
	assertNoPauseText(t, "the seeded verifier trajectory", pending.Observation)

	// Isolation: the live task blackboard never received the isolated pass's
	// delegation state.
	if sr, ok := bb.GetStepResult(verifierResumeDelegateID); ok {
		t.Errorf("the live task blackboard received the verifier delegate's step result = %+v (isolation leak)", sr)
	}
	// The ledger follows the relaunch and the settled pass.
	if rec := verifierUnitRecord(t, memStore, taskID, verifierResumeDelegateID); rec.Status != units.UnitStatusCompleted {
		t.Errorf("del_v ledger status = %q, want %q", rec.Status, units.UnitStatusCompleted)
	}
	if rec := verifierUnitRecord(t, memStore, taskID, verifierUnitID); rec.Status != units.UnitStatusCompleted {
		t.Errorf("container ledger status = %q, want %q (the pass settled)", rec.Status, units.UnitStatusCompleted)
	}
	if rec := verifierUnitRecord(t, memStore, taskID, verifierUnitID); rec.Namespace != verifierUnitNamespace {
		t.Errorf("container namespace = %q, want %q", rec.Namespace, verifierUnitNamespace)
	}
}

// TestResumeGoalLoop_VerifierPhase_PausedAgainRecheckpoints covers the
// pause re-tripped inside the resumed pass's relaunch wave: the request
// suspends again (no LLM call from the verifier, no generator turn, no
// verdict), the phase stays on the goal state with Resumes incremented, and
// the container keeps its checkpoint — the pending step preserved untouched
// for the next resume, the in-flight delegation re-checkpointed.
func TestResumeGoalLoop_VerifierPhase_PausedAgainRecheckpoints(t *testing.T) {
	const taskID = "task-goal-verifier-paused-again"
	gated := pauseScriptStep{
		respond: assistantToolCall("d2", "bash_exec", `{"command":"go test ./...","timeout":"5s"}`),
		started: make(chan struct{}),
		gate:    make(chan struct{}),
	}
	caller := &pauseScriptLLM{script: []pauseScriptStep{gated}}
	o, emitter, _, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()

	type outcome struct {
		res *HandleResult
		err error
	}
	ch := make(chan outcome, 1)
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	go func() {
		res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
		ch <- outcome{res, err}
	}()

	select {
	case <-gated.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the relaunched del_v to reach its gated LLM call")
	}
	o.PauseSession()
	close(gated.gate)

	var out outcome
	select {
	case out = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for Resume to return after the re-tripped pause")
	}
	if out.err != nil {
		t.Fatalf("Resume: %v", out.err)
	}
	if out.res.Status != conductor.ExecutionStatusPaused {
		t.Fatalf("Resume status = %q, want %q (paused again, resumable)", out.res.Status, conductor.ExecutionStatusPaused)
	}
	if gs.Status != goal.StatusActive {
		t.Fatalf("goal status = %q, want %q (never terminalized on a paused-again pass)", gs.Status, goal.StatusActive)
	}
	if gs.PendingVerification == nil {
		t.Fatal("PendingVerification = nil, want the phase retained for the next resume")
	}
	if gs.PendingVerification.Resumes != 1 {
		t.Errorf("PendingVerification.Resumes = %d, want 1", gs.PendingVerification.Resumes)
	}
	if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" {
		t.Errorf("LastVerdict = %+v, want the met claim untouched (no verdict was declared)", gs.LastVerdict)
	}
	if len(gs.Rejections) != 0 {
		t.Errorf("Rejections = %+v, want none (a paused pass is never a rejection)", gs.Rejections)
	}
	if n := caller.consumed(); n != 1 {
		t.Errorf("LLM calls = %d, want 1 (only the relaunched del_v; the verifier never ran)", n)
	}
	if n := emitter.launchCount(verifierResumeDelegateID); n != 1 {
		t.Errorf("SubAgentLaunch for %s = %d, want 1", verifierResumeDelegateID, n)
	}

	// The container keeps its checkpoint with the pending step preserved.
	container := verifierUnitRecord(t, memStore, taskID, verifierUnitID)
	if container.Status != units.UnitStatusPaused {
		t.Errorf("container status = %q, want %q", container.Status, units.UnitStatusPaused)
	}
	steps := decodeUnitSteps(t, container)
	if len(steps) != 2 || !steps[1].Pending || steps[1].Observation != "" {
		t.Errorf("container checkpoint = %+v, want the 2-step pass trajectory with the pending delegate step untouched", steps)
	}
	// The in-flight delegation re-checkpointed as paused.
	del := verifierUnitRecord(t, memStore, taskID, verifierResumeDelegateID)
	if del.Status != units.UnitStatusPaused {
		t.Errorf("del_v status = %q, want %q", del.Status, units.UnitStatusPaused)
	}
	if got := decodeUnitSteps(t, del); len(got) < len(pausedVerifierDelegateCheckpoint()) {
		t.Errorf("del_v checkpoint = %+v, want at least its seeded steps (re-checkpointed)", got)
	}
	// Isolation holds on the paused-again path too.
	if sr, ok := bb.GetStepResult(verifierResumeDelegateID); ok {
		t.Errorf("the live task blackboard received the verifier delegate's step result = %+v (isolation leak)", sr)
	}

	// The phase timeline (ADR-159 D6): the re-activation, the resumed pass's
	// verification_started entry, then exactly one goal_paused — the marker
	// this branch used to omit, leaving the resumed pass looking as if it ran
	// straight through a resume it never had — and nothing after it (no
	// goal_resumed, no verdict). The pause cycle is counted on the goal state
	// and rides as the marker's attempt ordinal.
	want := []string{
		"goal_resumed|1|attempt=1",
		"verification_started|1|attempt=2|mode=re_derivation|pass_mode=full|resumed=true",
		"goal_paused|1|attempt=1",
	}
	if got := strings.Join(phaseSeq(emitter.goalPhases), "\n"); got != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", got, strings.Join(want, "\n"))
	}
	if gs.PauseCount != 1 || gs.ResumeCount != 1 {
		t.Errorf("PauseCount/ResumeCount = %d/%d, want 1/1", gs.PauseCount, gs.ResumeCount)
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestResumeGoalLoop_VerifierPhase_RejectionWithSpentBudgetExhausts: the
// resumed pass rejects the claim on a budget boundary — the adjudicated turn
// already spent MaxTurns. The remediation iteration would be a NEW charged
// turn the budget never granted, so the outcome is the one the identical
// rejection without a pause produces at the bottom of the loop: exhausted,
// NO generator call, the goal_status snapshot saying exhausted with the
// rejected marker (never a "retrying" line), the rejection still journaled.
func TestResumeGoalLoop_VerifierPhase_RejectionWithSpentBudgetExhausts(t *testing.T) {
	const taskID = "task-goal-verifier-reject-budget"
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: del_v continues and reports the failure.
		{respond: executorFinishResponse("the tests still fail")},
		// The resumed verifier rejects with a structured finding, then finishes.
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":false,"reason":"F1 is still open","findings":[{"id":"F1","ref":"widget_test.go","summary":"the test fails","expected":"it passes"}]}`)},
		{respond: executorFinishResponse("rejected")},
	}}
	o, _, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)
	statuses := &goalStatusCaptureEmitter{}
	o.emitter = statuses
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()
	gs.Budget.MaxTurns = 1 // turn 1 — the adjudicated turn — is the whole budget

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusFailed {
		t.Errorf("Resume status = %q, want %q (exhausted)", res.Status, conductor.ExecutionStatusFailed)
	}
	if gs.Status != goal.StatusExhausted {
		t.Fatalf("goal status = %q, want %q (no remediation turn past the budget)", gs.Status, goal.StatusExhausted)
	}
	if gs.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1 (no remediation turn charged)", gs.TurnCount)
	}
	if gs.PendingVerification != nil || gs.TurnScopeCarry != nil {
		t.Errorf("phase/carry after the settled pass = %+v / %+v, want nil / nil", gs.PendingVerification, gs.TurnScopeCarry)
	}
	if len(gs.Rejections) != 1 || gs.Rejections[0].Attempt != 1 || len(gs.Rejections[0].Findings) != 1 {
		t.Errorf("Rejections = %+v, want one entry for attempt 1 carrying F1", gs.Rejections)
	}
	if gs.Remediation == nil {
		t.Errorf("Remediation = nil, want the directive installed by the shared rejection body (a later resume can act on it)")
	}
	// The LLM script: del_v, the verdict, the finish — no generator LLM call.
	if n := caller.consumed(); n != 3 {
		t.Errorf("LLM calls = %d, want 3", n)
	}
	// Exactly one goal_status snapshot from the settle, and it is the
	// terminal one: exhausted + the rejected adjudication marker — never an
	// active "retrying" snapshot the budget contradicts.
	var settleSnapshots []map[string]any
	for _, s := range statuses.statuses {
		if s["verification"] == "rejected" {
			settleSnapshots = append(settleSnapshots, s)
		}
	}
	if len(settleSnapshots) != 1 {
		t.Fatalf("goal_status snapshots carrying the rejected marker = %d, want exactly 1: %+v", len(settleSnapshots), statuses.statuses)
	}
	if got := settleSnapshots[0]["status"]; got != string(goal.StatusExhausted) {
		t.Errorf("the rejection snapshot's status = %v, want %q", got, goal.StatusExhausted)
	}
}

// TestResumeGoalLoop_VerifierPhase_RejectionHandsOverToRemediation covers the
// resumed pass REJECTING the claim: the verdict settles through the ordinary
// body (journal entry, verdict message, remediation directive) and the loop
// hands over to the generator for the remediation iteration — a NEW charged
// turn (turn+1, not a continuation of the adjudicated one) whose task message
// is the remediation directive; the phase and the scope carry are cleared.
func TestResumeGoalLoop_VerifierPhase_RejectionHandsOverToRemediation(t *testing.T) {
	const taskID = "task-goal-verifier-reject"
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: del_v continues and reports the failure.
		{respond: executorFinishResponse("the tests still fail")},
		// The resumed verifier rejects with a structured finding, then finishes.
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":false,"reason":"F1 is still open","findings":[{"id":"F1","ref":"widget_test.go","summary":"the test fails","expected":"it passes"}]}`)},
		{respond: executorFinishResponse("rejected")},
	}}
	o, _, _, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())

	genCalls := 0
	var genTurn int
	var genMsg string
	o.goalTurnRunner = func(_ context.Context, turn int, msg string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, _ conductorDeps) (int, *conductor.ExecutionResult, error) {
		genCalls++
		genTurn, genMsg = turn, msg
		return 1, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "fixed F1"}, nil
	}
	// The remediation iteration's finish is adjudicated by the gate's verifier
	// (the injected seam — the resumed pass itself never consults it).
	o.goalVerifier = confirmingVerifierFn
	gs := pausedGoalState()

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success (the remediation turn's claim was confirmed)", res.Status)
	}
	if genCalls != 1 {
		t.Fatalf("generator turns = %d, want exactly 1 (the remediation iteration)", genCalls)
	}
	if genTurn != 2 {
		t.Errorf("remediation iteration turn = %d, want 2 (a NEW charged turn after the adjudicated turn 1)", genTurn)
	}
	if !strings.Contains(genMsg, "REMEDIATION iteration") || !strings.Contains(genMsg, "F1") {
		t.Errorf("remediation task message = %q, want the directive built from the resumed pass's rejection", genMsg)
	}
	if gs.Status != goal.StatusMet {
		t.Errorf("goal status = %q, want %q", gs.Status, goal.StatusMet)
	}
	if gs.TurnCount != 2 {
		t.Errorf("TurnCount = %d, want 2", gs.TurnCount)
	}
	if gs.PendingVerification != nil || gs.TurnScopeCarry != nil {
		t.Errorf("phase/carry after the settled pass = %+v / %+v, want nil / nil", gs.PendingVerification, gs.TurnScopeCarry)
	}
	if len(gs.Rejections) != 1 || gs.Rejections[0].Attempt != 1 || len(gs.Rejections[0].Findings) != 1 {
		t.Errorf("Rejections = %+v, want one entry for attempt 1 carrying F1", gs.Rejections)
	}
	if len(gs.Conversation) == 0 || !strings.Contains(gs.Conversation[len(gs.Conversation)-1].Content, "F1") {
		t.Errorf("the rejection's verdict message did not enter the accumulated trajectory: %+v", gs.Conversation)
	}
	if rec := verifierUnitRecord(t, memStore, taskID, verifierUnitID); rec.Status != units.UnitStatusCompleted {
		t.Errorf("container status = %q, want %q", rec.Status, units.UnitStatusCompleted)
	}
	// The LLM script: del_v, the verdict, the finish — no generator LLM call
	// (the mock runner stood in for the remediation turn).
	if n := caller.consumed(); n != 3 {
		t.Errorf("LLM calls = %d, want 3", n)
	}
}

// TestResumeGoalLoop_NoPhaseContinuesGeneratorTurn pins the legacy path: a
// goal state WITHOUT the phase marker (paused before ADR-158 §3, or paused
// in the generator) re-enters the generator — the first iteration CONTINUES
// the interrupted turn (same turn number, no re-charge), and the verifier
// seam is consulted only after that turn finishes, exactly as before.
func TestResumeGoalLoop_NoPhaseContinuesGeneratorTurn(t *testing.T) {
	const taskID = "task-goal-legacy-no-phase"
	caller := &pauseScriptLLM{} // no LLM call expected: the mock runner and the injected verifier never call the LLM
	o, _, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)

	genCalls := 0
	var genTurn int
	o.goalTurnRunner = func(_ context.Context, turn int, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, _ conductorDeps) (int, *conductor.ExecutionResult, error) {
		genCalls++
		genTurn = turn
		return 1, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "done"}, nil
	}
	verifierCalls := 0
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		return &tools.VerificationOutcome{Confirmed: true, Reason: "ok", DeclaredAt: time.Now()}, nil
	}
	gs := pausedGoalState()
	gs.PendingVerification = nil // the legacy shape

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}
	if genCalls != 1 || genTurn != 1 {
		t.Errorf("generator turns = %d at turn %d, want 1 turn continuing turn 1 (no re-charge)", genCalls, genTurn)
	}
	if verifierCalls != 1 {
		t.Errorf("verifier passes = %d, want 1 (the gate after the continued turn)", verifierCalls)
	}
	if gs.Status != goal.StatusMet || gs.TurnCount != 1 {
		t.Errorf("goal = %s after %d turns, want met after 1", gs.Status, gs.TurnCount)
	}
}

// TestResumeGoalLoop_StalePhaseWithoutClaimContinuesGenerator covers the
// defensive fallback: a phase marker whose claim is gone (no met verdict on
// the state) cannot continue a pass — there is nothing to adjudicate — so the
// marker is dropped and the generator re-enters instead of the loop failing.
func TestResumeGoalLoop_StalePhaseWithoutClaimContinuesGenerator(t *testing.T) {
	const taskID = "task-goal-stale-phase"
	caller := &pauseScriptLLM{}
	o, _, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)

	genCalls := 0
	o.goalTurnRunner = func(_ context.Context, turn int, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ string, _ []llm.Message, _ conductorDeps) (int, *conductor.ExecutionResult, error) {
		genCalls++
		return 1, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "done"}, nil
	}
	o.goalVerifier = confirmingVerifierFn
	gs := pausedGoalState()
	gs.LastVerdict = nil // the claim is gone — the phase is stale

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("Resume status = %q, want success", res.Status)
	}
	if genCalls != 1 {
		t.Errorf("generator turns = %d, want 1 (the stale phase falls back to the generator)", genCalls)
	}
	if gs.PendingVerification != nil {
		t.Errorf("PendingVerification = %+v, want nil (the stale marker was dropped)", gs.PendingVerification)
	}
}

// TestRunGoalVerifierPass_PauseCheckpointsContainer proves the pause half at
// the production pass: a cooperative pause inside a FRESH verifier pass
// writes the pass's own partial trajectory as the goal_verification
// container's checkpoint and settles the container `paused`, and reports the
// pause sentinel with no outcome — the durable shape the resume above reads.
func TestRunGoalVerifierPass_PauseCheckpointsContainer(t *testing.T) {
	const taskID = "task-goal-verifier-fresh-pause"
	gated := pauseScriptStep{
		respond: assistantToolCall("v1", "bash_exec", `{"command":"go test ./...","timeout":"5s"}`),
		started: make(chan struct{}),
		gate:    make(chan struct{}),
	}
	caller := &pauseScriptLLM{script: []pauseScriptStep{gated}}
	o, _, _, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	clearSignal := o.installPauseSignal()
	defer clearSignal()

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the widget ships",
		VerifyClause:     "go test ./... passes",
		VerificationMode: goal.VerificationModeExecutable,
	}
	deps := o.buildConductorDeps(nil, nil)
	available := o.toolRegistry.ListFiltered(nil)
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)

	type outcome struct {
		out *tools.VerificationOutcome
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		out, err := o.defaultGoalVerifier(ctx, gs, &goal.Verdict{Status: "met"}, "ship the widget", "THE WORK PRODUCT", bb, available, deps)
		ch <- outcome{out, err}
	}()
	select {
	case <-gated.started:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the verifier to reach its gated LLM call")
	}
	o.PauseSession()
	close(gated.gate)

	var out outcome
	select {
	case out = <-ch:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for the verifier pass to return")
	}
	if !isPaused(out.err) {
		t.Fatalf("verifier error = %v, want the pause sentinel", out.err)
	}
	if out.out != nil {
		t.Fatalf("verifier outcome = %+v, want nil (no verdict from an interrupted pass)", out.out)
	}
	container := verifierUnitRecord(t, memStore, taskID, verifierUnitID)
	if container.Status != units.UnitStatusPaused {
		t.Errorf("container status = %q, want %q", container.Status, units.UnitStatusPaused)
	}
	steps := decodeUnitSteps(t, container)
	if len(steps) != 1 || steps[0].Action.Name != "bash_exec" || steps[0].Observation == "" {
		t.Errorf("container checkpoint = %+v, want the pass's single completed bash_exec step", steps)
	}
}

// TestRunGoalTurns_VerifierPaused_InstallsPhase pins the gate's half: a
// verifier pause installs the phase marker naming the interrupted pass — its
// turn, the adjudication counter, and the shape the pass resolved (the mode,
// the pass mode) — alongside the scope carry. The gate's scope is COMPUTED
// from the turn (git ∪ mutation trace), so a mock turn with no traced work
// yields a complete empty scope: no escalation, and a repeat adjudication
// (a non-empty journal) runs the delta pass.
func TestRunGoalTurns_VerifierPaused_InstallsPhase(t *testing.T) {
	o := newVerificationTestOrchestrator()
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		return nil, agent.ErrPaused
	}
	runner := &mockGoalTurnRunner{turnFinishes: []string{"done"}, turnCalls: []int{2}}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "ship it",
		VerificationMode: goal.VerificationModeExecutable,
		Rejections:       []goal.GoalRejection{{Attempt: 0, Reason: "earlier"}},
	}
	bb := conductor.NewMapBlackboard()

	result, paused := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)
	if !paused {
		t.Fatal("paused = false, want true")
	}
	phase := result.PendingVerification
	if phase == nil {
		t.Fatal("PendingVerification = nil, want the phase marker for the interrupted pass")
	}
	if phase.Turn != 1 {
		t.Errorf("phase.Turn = %d, want 1", phase.Turn)
	}
	if phase.Attempt != 1 {
		t.Errorf("phase.Attempt = %d, want 1 (the journal length before this claim)", phase.Attempt)
	}
	if phase.VerificationMode != goal.VerificationModeExecutable || phase.Escalated {
		t.Errorf("phase.VerificationMode/Escalated = %q/%v, want %q/false (a complete scope escalates nothing)", phase.VerificationMode, phase.Escalated, goal.VerificationModeExecutable)
	}
	if phase.PassMode != goal.VerificationPassDelta {
		t.Errorf("phase.PassMode = %q, want %q (a repeat adjudication over the complete scope)", phase.PassMode, goal.VerificationPassDelta)
	}
	if phase.StartedAt.IsZero() {
		t.Error("phase.StartedAt is zero, want the pass start")
	}
	if result.TurnScopeCarry == nil {
		t.Error("TurnScopeCarry = nil, want the gate's computed scope carried for the resumed pass")
	}
	if phase.Resumes != 0 {
		t.Errorf("phase.Resumes = %d, want 0 on the first pause", phase.Resumes)
	}
}

// TestPendingVerificationFor_ShapeFollowsTheEscalation pins the shape
// resolution the gate's computed scope feeds: an incomplete scope forces the
// re_derivation escalation (escalated=true) and the full pass, whatever the
// goal's stored mode; a complete scope on a repeat adjudication keeps the
// stored mode and runs the delta pass.
func TestPendingVerificationFor_ShapeFollowsTheEscalation(t *testing.T) {
	gs := &goal.GoalState{VerificationMode: goal.VerificationModeExecutable, Rejections: []goal.GoalRejection{{Attempt: 0}}}
	incomplete := withGoalTurnScope(context.Background(), &goalTurnScope{Paths: []string{"a.go"}, Incomplete: true, BashUsed: true})
	phase := pendingVerificationFor(incomplete, gs, 3, time.Unix(1, 0))
	if phase.VerificationMode != goal.VerificationModeReDerivation || !phase.Escalated || phase.PassMode != goal.VerificationPassFull {
		t.Errorf("incomplete scope: phase = %+v, want re_derivation/escalated/full", phase)
	}
	if phase.Turn != 3 || phase.Attempt != 1 || !phase.StartedAt.Equal(time.Unix(1, 0)) {
		t.Errorf("phase identity = %+v, want turn 3 / attempt 1 / the pass start", phase)
	}
	complete := withGoalTurnScope(context.Background(), &goalTurnScope{Paths: []string{"a.go"}})
	phase = pendingVerificationFor(complete, gs, 3, time.Unix(1, 0))
	if phase.VerificationMode != goal.VerificationModeExecutable || phase.Escalated || phase.PassMode != goal.VerificationPassDelta {
		t.Errorf("complete scope: phase = %+v, want executable/not escalated/delta", phase)
	}
}
