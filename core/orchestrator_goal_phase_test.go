package core

// Goal-loop phase markers (ADR-159 D6) and the verifier's scoped block.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// phaseMarkerID derives the frontend's deterministic marker id from a
// goal_phase payload — the formula specs/contracts/event-catalog.md publishes
// (goal-phase-{created_at}-{phase}-{turn}[-{attempt}]) — so the tests assert
// the backend emits every input the id needs and that ids never collide.
func phaseMarkerID(p map[string]any) string {
	id := fmt.Sprintf("goal-phase-%v-%v-%v", p["created_at"], p["phase"], p["turn"])
	if a, ok := p["attempt"]; ok {
		id += fmt.Sprintf("-%v", a)
	}
	return id
}

// phaseSeq renders the recorded phase markers as a comparable sequence —
// phase|turn|fields — so a test pins the exact one-marker-per-entry order.
func phaseSeq(phases []map[string]any) []string {
	out := make([]string, 0, len(phases))
	for _, p := range phases {
		s := fmt.Sprintf("%v|%v", p["phase"], p["turn"])
		if r, ok := p["remediation"]; ok {
			s += fmt.Sprintf("|remediation=%v", r)
		}
		if a, ok := p["attempt"]; ok {
			s += fmt.Sprintf("|attempt=%v", a)
		}
		if m, ok := p["mode"]; ok {
			s += fmt.Sprintf("|mode=%v|pass_mode=%v|resumed=%v", m, p["pass_mode"], p["resumed"])
		}
		out = append(out, s)
	}
	return out
}

// assertPhaseMarkerIdentity checks the invariants every goal_phase payload
// carries: the kind, the run's identity stamp and the condition — the inputs
// of the deterministic id — plus the uniqueness of the ids in the sequence.
func assertPhaseMarkerIdentity(t *testing.T, phases []map[string]any, gs *goal.GoalState) {
	t.Helper()
	seen := make(map[string]struct{}, len(phases))
	for i, p := range phases {
		if got := p["kind"]; got != "goal_phase" {
			t.Errorf("phase[%d].kind = %v, want goal_phase", i, got)
		}
		if got, want := p["created_at"], gs.CreatedAt.UnixMilli(); got != want {
			t.Errorf("phase[%d] (%v).created_at = %v, want the goal run's stamp %v", i, p["phase"], got, want)
		}
		if got, want := p["condition"], gs.Condition; got != want {
			t.Errorf("phase[%d] (%v).condition = %v, want %q", i, p["phase"], got, want)
		}
		id := phaseMarkerID(p)
		if _, dup := seen[id]; dup {
			t.Errorf("deterministic marker id %q emitted twice — live and reloaded rows would merge two distinct entries; sequence: %v", id, phaseSeq(phases))
		}
		seen[id] = struct{}{}
	}
}

// TestRunGoalTurns_PhaseMarkers_FreshRejectThenConfirm pins the marker
// sequence of a fresh run adjudicated twice: one turn_started per generator
// turn (the post-rejection one flagged remediation), one claim_submitted per
// finish report, one verification_started per pass — each claim's attempt
// ordinal advancing with the journal — and no pause/resume markers on a run
// that never paused (goal_phase marks ENTRIES; goal_status carries the state).
func TestRunGoalTurns_PhaseMarkers_FreshRejectThenConfirm(t *testing.T) {
	o := newVerificationTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "not yet", DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}
	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "fixed and re-checked"},
		turnCalls:    []int{2, 3},
	}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "search works",
		VerificationMode: goal.VerificationModeExecutable,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}

	result, paused := o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if paused {
		t.Error("paused = true, want false")
	}
	want := []string{
		"turn_started|1|remediation=false",
		"claim_submitted|1|attempt=1",
		"verification_started|1|attempt=1|mode=executable|pass_mode=full|resumed=false",
		"turn_started|2|remediation=true",
		"claim_submitted|2|attempt=2",
		// The second claim's pass is a repeat adjudication over a complete
		// scope → the delta pass mode; its attempt ordinal restarts at 1 —
		// it counts THIS adjudication's pass attempts (the turn already
		// discriminates the adjudication in the id).
		"verification_started|2|attempt=1|mode=executable|pass_mode=delta|resumed=false",
	}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestRunGoalTurns_PhaseMarkers_ErroredTurnRetryIsANewTurnEntry pins the
// retry of an errored generator turn: the retry spends a real turn (the
// counter advances), so it is a NEW turn entry with its own turn_started
// marker — exactly one per loop-top entry, ids never colliding — and the
// errored turn leaves no pause marker (a failure is not a pause).
func TestRunGoalTurns_PhaseMarkers_ErroredTurnRetryIsANewTurnEntry(t *testing.T) {
	o := newVerificationTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	calls := 0
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		calls++
		if calls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "not yet", DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}
	runner := &mockGoalTurnRunner{
		turnErrs:     []error{nil, errors.New("transient provider failure"), nil}, // turn 2 errors once
		turnFinishes: []string{"first claim", "", "second claim"},
		turnCalls:    []int{2, 2, 2},
	}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "c",
		VerificationMode: goal.VerificationModeExecutable,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}

	result, _ := o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)
	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met (the errored turn retried clean)", result.Status)
	}
	want := []string{
		"turn_started|1|remediation=false",
		"claim_submitted|1|attempt=1",
		"verification_started|1|attempt=1|mode=executable|pass_mode=full|resumed=false",
		// The rejected claim installed the remediation directive; the
		// remediation iteration errors — no claim, no pause marker — and the
		// retry is a NEW charged turn that re-renders the directive (the
		// directive is consumed only by a clean turn).
		"turn_started|2|remediation=true",
		"turn_started|3|remediation=true",
		"claim_submitted|3|attempt=2",
		"verification_started|3|attempt=1|mode=executable|pass_mode=delta|resumed=false",
	}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestRunGoalTurns_PhaseMarkers_MidTurnPause covers the pause marker for the
// cooperative pause tripping inside a generator turn: exactly one goal_paused
// at the interrupted turn, emitted after the turn's start marker and before
// the loop returns.
func TestRunGoalTurns_PhaseMarkers_MidTurnPause(t *testing.T) {
	o := newGoalTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	runner := &mockGoalTurnRunner{turnCalls: []int{2}, pauseAtTurn: 1}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "c", CreatedAt: time.UnixMilli(1_700_000_000_000)}

	_, paused := o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)
	if !paused {
		t.Fatal("paused = false, want true")
	}
	want := []string{"turn_started|1|remediation=false", "goal_paused|1|attempt=1"}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence = %v, want %v", got, want)
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestRunGoalTurns_PhaseMarkers_VerifierPause covers the pause marker for a
// cooperative pause inside the verification pass: the claim and the pass
// start are marked, then one goal_paused — and the phase marker on the goal
// state records the interrupted pass for the resume (ADR-158 §3).
func TestRunGoalTurns_PhaseMarkers_VerifierPause(t *testing.T) {
	o := newVerificationTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		return nil, agent.ErrPaused
	}
	runner := &mockGoalTurnRunner{turnFinishes: []string{"claimed done"}, turnCalls: []int{2}}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "c",
		VerificationMode: goal.VerificationModeExecutable,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}

	_, paused := o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)
	if !paused {
		t.Fatal("paused = false, want true (the verifier pass paused)")
	}
	if gs.PendingVerification == nil {
		t.Fatal("PendingVerification = nil, want the interrupted pass's phase marker")
	}
	want := []string{
		"turn_started|1|remediation=false",
		"claim_submitted|1|attempt=1",
		"verification_started|1|attempt=1|mode=executable|pass_mode=full|resumed=false",
		"goal_paused|1|attempt=1",
	}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestRunGoalTurns_PhaseMarkers_VerifierErrorRetriesAreResumedPasses pins the
// pass marker under the bounded error retry (ADR-159 §1): one
// verification_started per attempt, the first fresh (resumed=false) and every
// retry a resumed continuation of the same pass (resumed=true, attempt
// advancing) — and no pause marker, since a failure is not a pause.
func TestRunGoalTurns_PhaseMarkers_VerifierErrorRetriesAreResumedPasses(t *testing.T) {
	o := newVerificationTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	calls := 0
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		calls++
		return nil, errors.New("provider down")
	}
	runner := &mockGoalTurnRunner{turnFinishes: []string{"claimed done"}, turnCalls: []int{2}}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "c",
		VerificationMode: goal.VerificationModeExecutable,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}

	result, _ := o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)
	if result.Status != goal.StatusActive {
		t.Fatalf("Status = %q, want active (a resumable failure, never a terminal state)", result.Status)
	}
	want := []string{
		"turn_started|1|remediation=false",
		"claim_submitted|1|attempt=1",
		"verification_started|1|attempt=1|mode=executable|pass_mode=full|resumed=false",
		"verification_started|1|attempt=2|mode=executable|pass_mode=full|resumed=true",
		"verification_started|1|attempt=3|mode=executable|pass_mode=full|resumed=true",
	}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestResumeGoalLoop_PhaseMarkers_GeneratorContinuation pins the resume
// entry of a GENERATOR-phase resume: one goal_resumed at the re-activation
// (the interrupted turn's number), then turn_continued for the first
// iteration that continues the interrupted turn (ADR-158) — never a
// turn_started for that first iteration.
func TestResumeGoalLoop_PhaseMarkers_GeneratorContinuation(t *testing.T) {
	o := newGoalTestOrchestrator()
	emitter := &mockEmitter{}
	o.emitter = emitter
	o.goalTurnRunner = func(context.Context, int, string, conductor.Blackboard, []sdktools.ToolDescriptor, string, []llm.Message, conductorDeps) (int, *conductor.ExecutionResult, error) {
		return 2, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "resumed goal met"}, nil
	}
	pausedGS := &goal.GoalState{
		Condition: "ship the feature",
		Status:    goal.StatusActive,
		TurnCount: 2,
		CreatedAt: time.UnixMilli(1_700_000_000_000),
	}

	if _, err := o.resumeGoalLoop(context.Background(), "resume", conductor.NewMapBlackboard(), nil, "", nil, pausedGS, []agent.Step{{Thought: "prior"}}, "", ""); err != nil {
		t.Fatalf("resumeGoalLoop: %v", err)
	}
	// The continued turn finishes → its claim is submitted too (attempt 1 —
	// the run's first adjudication); with verification off no pass marker
	// follows (the loop terminates as met on the agent's word).
	want := []string{"goal_resumed|2|attempt=1", "turn_continued|2", "claim_submitted|2|attempt=1"}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence = %v, want %v", got, want)
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, pausedGS)
}

// TestResumeGoalLoop_PhaseMarkers_VerifierPhaseContinuation pins the resume
// entry of a VERIFIER-phase resume (ADR-158 §3): goal_resumed, then one
// verification_started for the continued pass — resumed=true, carrying the
// interrupted pass's shape (mode/pass_mode from the phase marker) and an
// attempt ordinal past the gate's (Resumes+1), so it never collides with the
// interrupted pass's own marker. The generator is never entered: no
// turn_started / turn_continued.
func TestResumeGoalLoop_PhaseMarkers_VerifierPhaseContinuation(t *testing.T) {
	const taskID = "task-goal-phase-verifier-resume"
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Wave: del_v continues from its checkpoint and finishes.
		{respond: executorFinishResponse("all tests green")},
		// The resumed verifier: declares a confirmed verdict, then finishes.
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":true,"reason":"clean","evidence":[{"type":"command","ref":"go test ./...","summary":"ok"}]}`)},
		{respond: executorFinishResponse("verified")},
	}}
	o, emitter, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)
	gs := pausedGoalState()
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	if _, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, ""); err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if gs.Status != goal.StatusMet {
		t.Fatalf("goal status = %q, want met", gs.Status)
	}
	want := []string{
		"goal_resumed|1|attempt=1",
		"verification_started|1|attempt=2|mode=re_derivation|pass_mode=full|resumed=true",
	}
	if got := phaseSeq(emitter.goalPhases); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("phase sequence =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	assertPhaseMarkerIdentity(t, emitter.goalPhases, gs)
}

// TestDeriveGoal_PhaseMarker_MintsTheRunStamp pins the derivation marker: it
// is the run's FIRST marker (before the derivation conductor runs), carries
// turn 0, and mints the identity stamp the approved goal state then carries —
// every later marker of the run shares it, so the whole timeline keys on one
// created_at.
func TestDeriveGoal_PhaseMarker_MintsTheRunStamp(t *testing.T) {
	capture := &biasCaptureLLM{}
	o := newGoalSuggestionBiasOrchestrator(t, capture)
	emitter := &mockEmitter{}
	o.emitter = emitter

	ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
	gs, err := o.deriveGoal(ctx, "polish the code until the review is clean", conductor.NewMapBlackboard(), nil, o.buildConductorDeps(nil, nil))
	if err != nil {
		t.Fatalf("deriveGoal: %v", err)
	}
	if gs == nil {
		t.Fatal("deriveGoal returned a nil goal state")
	}
	if len(emitter.goalPhases) != 1 {
		t.Fatalf("goal_phase emissions during derivation = %d, want exactly 1 (derivation_started): %v", len(emitter.goalPhases), emitter.goalPhases)
	}
	p := emitter.goalPhases[0]
	if got := p["phase"]; got != goalPhaseDerivationStarted {
		t.Errorf("phase = %v, want %q", got, goalPhaseDerivationStarted)
	}
	if got := p["turn"]; got != 0 {
		t.Errorf("turn = %v, want 0 (no generator turn exists yet)", got)
	}
	if got, want := p["created_at"], gs.CreatedAt.UnixMilli(); got != want {
		t.Errorf("derivation marker created_at = %v, want the approved state's stamp %v (one identity per run)", got, want)
	}
	if gs.CreatedAt.IsZero() {
		t.Error("the approved goal state carries a zero CreatedAt — the run stamp was not threaded through buildGoalState")
	}
	if got := p["condition"]; got != "" {
		t.Errorf("derivation marker condition = %v, want empty (the condition does not exist until the proposal is approved)", got)
	}
}

// TestDeriveGoal_PhaseMarker_EmittedBeforeAFastFailure pins that the marker
// is the phase ENTRY, emitted before deriveGoal can fail fast: a cancelled
// proposal still leaves exactly one derivation_started marker (with a
// non-zero stamp — the marker is the only record of that run attempt).
func TestDeriveGoal_PhaseMarker_EmittedBeforeAFastFailure(t *testing.T) {
	o := newGoalSuggestionBiasOrchestrator(t, &biasCaptureLLM{})
	o.SetGoalProposer(&mockProposer{response: tools.GoalProposalResponse{Decision: "cancel"}})
	emitter := &mockEmitter{}
	o.emitter = emitter

	ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
	gs, err := o.deriveGoal(ctx, "frame this", conductor.NewMapBlackboard(), nil, o.buildConductorDeps(nil, nil))
	if gs != nil || !errors.Is(err, errGoalDerivationCancelled) {
		t.Fatalf("deriveGoal = (%v, %v), want (nil, errGoalDerivationCancelled)", gs, err)
	}
	if len(emitter.goalPhases) != 1 {
		t.Fatalf("goal_phase emissions = %d, want exactly 1: %v", len(emitter.goalPhases), emitter.goalPhases)
	}
	if got := emitter.goalPhases[0]["phase"]; got != goalPhaseDerivationStarted {
		t.Errorf("phase = %v, want %q", got, goalPhaseDerivationStarted)
	}
	if got, ok := emitter.goalPhases[0]["created_at"].(int64); !ok || got == 0 {
		t.Errorf("created_at = %v (%T), want a non-zero Unix-millisecond stamp", emitter.goalPhases[0]["created_at"], emitter.goalPhases[0]["created_at"])
	}
}

// ---------------------------------------------------------------------------
// The verifier's scoped block (ADR-159 D6)
// ---------------------------------------------------------------------------

// scopedEvent is one lifecycle event with the plan-step scope its emitting
// emitter copy carried ("" = the root).
type scopedEvent struct{ scope, kind, detail string }

// scopeLog is the shared record behind a scopeRecordingEmitter and its
// WithPlanStepID copies.
type scopeLog struct {
	mu     sync.Mutex
	events []scopedEvent
}

func (l *scopeLog) snapshot() []scopedEvent {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]scopedEvent(nil), l.events...)
}

// scopeRecordingEmitter records, for every lifecycle event it sees, the
// plan-step scope the emitting copy carried: WithPlanStepID returns a scoped
// copy sharing the log, exactly like the session emitter's copies share
// their state — so a test can assert the verifier pass's conductor events
// were emitted under plan_step_id = goal_verification while the synthetic
// block pair rode the root.
type scopeRecordingEmitter struct {
	mockEmitter
	log   *scopeLog
	scope string
}

func newScopeRecordingEmitter() *scopeRecordingEmitter {
	return &scopeRecordingEmitter{log: &scopeLog{}}
}

func (s *scopeRecordingEmitter) record(kind, detail string) {
	s.log.mu.Lock()
	defer s.log.mu.Unlock()
	s.log.events = append(s.log.events, scopedEvent{scope: s.scope, kind: kind, detail: detail})
}

func (s *scopeRecordingEmitter) WithPlanStepID(id string) Emitter {
	return &scopeRecordingEmitter{log: s.log, scope: id}
}

func (s *scopeRecordingEmitter) SubAgentLaunch(id, description, _ string) {
	s.record("subagent_launch", id+"|"+description)
}

func (s *scopeRecordingEmitter) SubAgentComplete(id string, ok bool, _ time.Duration, errMsg string) {
	s.record("subagent_complete", fmt.Sprintf("%s|success=%v|%s", id, ok, errMsg))
}

func (s *scopeRecordingEmitter) SubAgentPaused(id string, _ time.Duration) {
	s.record("subagent_paused", id)
}

func (s *scopeRecordingEmitter) ToolCall(_, _ int, _, name, _ string) { s.record("tool_call", name) }

func (s *scopeRecordingEmitter) AssistantDone(content string, _, _ int) {
	s.record("assistant_done", content)
}

// TestRunGoalVerifierPass_EventsScopedUnderVerifierBlock runs the production
// verifier pass end to end (ADR-159 D6): its conductor events — the tool
// calls it makes, its own text — are emitted under
// plan_step_id = goal_verification, opened and closed by exactly one
// synthetic subagent_launch / subagent_complete pair for the unit on the ROOT
// emitter (the pair itself carries no scope, like a real launch), so the
// frontend renders the pass as one pinned block. A declared verdict closes
// the block successfully.
func TestRunGoalVerifierPass_EventsScopedUnderVerifierBlock(t *testing.T) {
	mockLLM := newVerifierScriptLLM([]llm.ToolCall{
		{ID: "rfr", Name: "read_final_result", Input: json.RawMessage(`{}`)},
	})
	rec := newScopeRecordingEmitter()
	o := newE2STestOrchestrator(mockLLM, createTestRegistry(), rec, nil)
	o.toolExec = verifierDeclaringExec{ToolExecutor: o.toolExec}

	ctx := sdktools.WithWorkspacePath(context.Background(), "/ws")
	gs := &goal.GoalState{
		Condition:        "CONDITION-SCOPED",
		VerifyClause:     "go test ./...",
		VerificationMode: goal.VerificationModeExecutable,
		CreatedAt:        time.UnixMilli(1_700_000_000_000),
	}
	outcome, err := o.defaultGoalVerifier(ctx, gs, nil, "verify the goal", "THE WORK PRODUCT", conductor.NewMapBlackboard(), nil, conductorDeps{})
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	if outcome == nil || !outcome.Confirmed {
		t.Fatalf("outcome = %+v, want a confirmed verdict", outcome)
	}

	events := rec.log.snapshot()
	var launches, completes, toolCalls, scopedToolCalls int
	for _, e := range events {
		switch e.kind {
		case "subagent_launch":
			launches++
			if e.scope != "" {
				t.Errorf("synthetic launch carried scope %q, want the root (a real launch is emitted on the root emitter)", e.scope)
			}
			if want := verifierUnitID + "|" + goalVerifierBlockDescription; e.detail != want {
				t.Errorf("synthetic launch = %q, want %q", e.detail, want)
			}
		case "subagent_complete":
			completes++
			if want := verifierUnitID + "|success=true|"; e.detail != want {
				t.Errorf("synthetic complete = %q, want %q (a declared verdict closes the block successfully)", e.detail, want)
			}
		case "tool_call":
			toolCalls++
			if e.scope == verifierUnitID {
				scopedToolCalls++
			}
		case "subagent_paused":
			t.Errorf("a declared verdict must not close the block as paused: %+v", e)
		}
	}
	if launches != 1 || completes != 1 {
		t.Errorf("synthetic block pair = %d launches / %d completes, want exactly 1 / 1", launches, completes)
	}
	if toolCalls == 0 {
		t.Fatal("the verifier pass emitted no tool_call events — the script did not run")
	}
	if scopedToolCalls != toolCalls {
		t.Errorf("tool calls scoped under %q = %d of %d, want ALL (the verifier's steps nest under its block)", verifierUnitID, scopedToolCalls, toolCalls)
	}
}

// TestEmitVerifierBlockClose_MapsExitShapes pins the block's close mapping
// on its own: a pause sentinel → subagent_paused (resumable), a declared
// verdict → a successful completion, an errored or no-verdict exit → a failed
// completion carrying the cause.
func TestEmitVerifierBlockClose_MapsExitShapes(t *testing.T) {
	cases := []struct {
		name    string
		outcome *tools.VerificationOutcome
		err     error
		want    string
	}{
		{name: "pause", err: agent.ErrPaused, want: "subagent_paused|goal_verification"},
		{name: "confirmed", outcome: &tools.VerificationOutcome{Confirmed: true}, want: "subagent_complete|goal_verification|success=true|"},
		{name: "rejected", outcome: &tools.VerificationOutcome{Reason: "no"}, want: "subagent_complete|goal_verification|success=true|"},
		{name: "pass error", err: &verificationPassError{cause: errors.New("provider down")}, want: "subagent_complete|goal_verification|success=false|verification pass failed: provider down"},
		{name: "no verdict", err: fmt.Errorf("%w: after 30 steps", ErrVerificationNoVerdict), want: "subagent_complete|goal_verification|success=false|verification pass ended without a verdict: after 30 steps"},
		{name: "nil error nil outcome", want: "subagent_complete|goal_verification|success=false|the verification pass ended without a verdict"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			rec := newScopeRecordingEmitter()
			emitVerifierBlockClose(rec, time.Second, tc.outcome, tc.err)
			events := rec.log.snapshot()
			if len(events) != 1 {
				t.Fatalf("close emitted %d events, want 1: %+v", len(events), events)
			}
			if got := events[0].kind + "|" + events[0].detail; got != tc.want {
				t.Errorf("close = %q, want %q", got, tc.want)
			}
		})
	}
}

// TestScopeVerifierEvents_NilAndUnscopableEmitters pins the fallbacks: a nil
// emitter and an emitter without PlanStepScopable pass through unchanged, so
// the core test mocks and emitter-less runs never panic or lose their emitter.
func TestScopeVerifierEvents_NilAndUnscopableEmitters(t *testing.T) {
	if got := scopeVerifierEvents(nil); got != nil {
		t.Errorf("scopeVerifierEvents(nil) = %v, want nil", got)
	}
	plain := &mockEmitter{}
	if got := scopeVerifierEvents(plain); got != Emitter(plain) {
		t.Errorf("scopeVerifierEvents(unscopable) = %v, want the emitter unchanged", got)
	}
	emitVerifierBlockLaunch(nil)
	emitVerifierBlockClose(nil, 0, nil, nil) // must not panic
}
