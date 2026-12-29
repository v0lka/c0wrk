package core

// The verification gate's error branch (ADR-161 §1): a verification pass
// that ERRORS or ends WITHOUT a verdict judged nothing, so the gate retries
// the pass (bounded, from its checkpoint) and then halts as a resumable
// failure — never a not_met, never a journal entry, never a remediation
// iteration. A cancel during the pass is neither.

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// verdictCountingEmitter counts the goal_verdict emissions — the artifact
// that must NOT appear when the verifier failed (a verdict nobody issued).
type verdictCountingEmitter struct {
	mockEmitter
	verdicts int
}

func (m *verdictCountingEmitter) GoalVerdict(_ map[string]any) { m.verdicts++ }

// verifierErrorCases are the two typed shapes a failed pass reports (ADR-161
// §1): its own error wrapped, and the no-verdict sentinel (the step budget ran
// out or the guard bounced every finish).
var verifierErrorCases = []struct {
	name string
	err  func(cause error) error
}{
	{"errored pass (wrapped)", func(cause error) error { return &verificationPassError{cause: cause} }},
	{"no verdict (sentinel)", func(cause error) error {
		return fmt.Errorf("%w: the pass ended after 30 step(s): %w", ErrVerificationNoVerdict, cause)
	}},
}

// TestRunGoalTurns_VerifierError_RetriesThePassThenHaltsAsResumableFailure is
// the acceptance test for the error branch: the pass keeps failing, the gate
// retries it exactly goalVerificationMaxErrorRetries times, then halts with
// the typed cause on gs.LastError and the goal ACTIVE — no goal_verdict, no
// not_met, no journal entry, no remediation directive, no remediation turn;
// the phase marker and the scope carry stay so a later Resume continues the
// pass; goalLoopResult maps the halt to ExecutionStatusFailed with the typed
// error on HandleResult.Err.
func TestRunGoalTurns_VerifierError_RetriesThePassThenHaltsAsResumableFailure(t *testing.T) {
	for _, tc := range verifierErrorCases {
		t.Run(tc.name, func(t *testing.T) {
			o := newVerificationTestOrchestrator()
			emitter := &verdictCountingEmitter{}
			o.emitter = emitter
			cause := errors.New("provider: connection reset")
			calls := 0
			o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
				calls++
				return nil, tc.err(cause)
			}
			runner := &mockGoalTurnRunner{
				turnFinishes: []string{"THE WORK PRODUCT"},
				turnCalls:    []int{2},
			}
			gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", VerifyClause: "go test ./... passes"}
			bb := conductor.NewMapBlackboard()

			o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

			// One attempt plus the bounded retries — no more.
			if want := 1 + goalVerificationMaxErrorRetries; calls != want {
				t.Fatalf("verifier calls = %d, want %d (1 attempt + %d retries)", calls, want, goalVerificationMaxErrorRetries)
			}
			// The remediation iteration never ran: the generator ran its one
			// charged turn and nothing else.
			if runner.calls != 1 {
				t.Fatalf("generator turns = %d, want 1 (a verification failure launches no remediation turn)", runner.calls)
			}
			// Never a verdict: the claim stands untouched, nothing journaled,
			// no verdict message, no directive, no goal_verdict row.
			if gs.Status != goal.StatusActive {
				t.Errorf("goal status = %q, want %q (a resumable failure leaves the goal active)", gs.Status, goal.StatusActive)
			}
			if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" || gs.LastVerdict.Reason != "THE WORK PRODUCT" {
				t.Errorf("LastVerdict = %+v, want the met claim untouched (no synthesized not_met)", gs.LastVerdict)
			}
			if len(gs.Rejections) != 0 {
				t.Errorf("Rejections = %+v, want none (a failed pass judged nothing)", gs.Rejections)
			}
			if gs.Remediation != nil {
				t.Errorf("Remediation = %+v, want nil (no remediation directive from a verification failure)", gs.Remediation)
			}
			if emitter.verdicts != 0 {
				t.Errorf("goal_verdict emissions = %d, want 0 (no verdict was issued)", emitter.verdicts)
			}
			for _, m := range gs.Conversation {
				if m.Role == "user" && strings.Contains(m.Content, "rejected attempt") {
					t.Errorf("a verdict message entered the trajectory: %q", m.Content)
				}
			}
			// The typed cause, for goalLoopResult → HandleResult.Err.
			if !errors.Is(gs.LastErrorTyped, cause) || !isVerificationFailure(gs.LastErrorTyped) {
				t.Errorf("LastErrorTyped = %v, want the typed verification failure wrapping %v", gs.LastErrorTyped, cause)
			}
			if gs.LastError == "" {
				t.Error("LastError is empty, want the cause recorded")
			}
			// Resumable: the phase keeps the adjudication pending and the
			// gate's scope carries, so a later Resume continues the pass.
			if gs.PendingVerification == nil {
				t.Fatal("PendingVerification = nil, want the phase retained (Resume re-enters the pass)")
			}
			if gs.PendingVerification.Turn != gs.TurnCount || gs.PendingVerification.Attempt != 0 {
				t.Errorf("phase = %+v, want the adjudicated turn %d / attempt 0", gs.PendingVerification, gs.TurnCount)
			}
			if gs.TurnScopeCarry == nil {
				t.Error("TurnScopeCarry = nil, want the gate's computed scope carried to the resumed pass")
			}

			// The loop's result: a resumable FAILURE carrying the typed cause
			// — never a verdict, never blocked_idle/partial.
			res := o.goalLoopResult(goalTaskOutput(bb, gs), bb, &router.RoutingDecision{Domain: "general"}, gs.Status, gs.Condition, false, gs.LastErrorTyped)
			if res.Status != conductor.ExecutionStatusFailed {
				t.Errorf("status = %q, want %q", res.Status, conductor.ExecutionStatusFailed)
			}
			if !errors.Is(res.Err, cause) || !isVerificationFailure(res.Err) {
				t.Errorf("Err = %v, want the typed verification failure", res.Err)
			}
			if !strings.Contains(res.Output, "stopped after a verification error") {
				t.Errorf("output = %q, want the verification-error halt named", res.Output)
			}
		})
	}
}

// TestRunGoalTurns_VerifierError_RetryRecovers pins the retry's positive
// side: an attempt that errors once and then reaches a verdict settles that
// verdict exactly as an first-try verdict would — confirmed → met with no
// error marker and no phase left behind; a declared rejection after a
// no-verdict attempt → ONE journal entry (the declared one), the verdict
// message and the remediation directive — the loop continues.
func TestRunGoalTurns_VerifierError_RetryRecovers(t *testing.T) {
	t.Run("errored then confirmed", func(t *testing.T) {
		o := newVerificationTestOrchestrator()
		o.emitter = &verdictCountingEmitter{}
		calls := 0
		o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
			calls++
			if calls == 1 {
				return nil, &verificationPassError{cause: errors.New("budget expired")}
			}
			return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
		}
		runner := &mockGoalTurnRunner{turnFinishes: []string{"done"}, turnCalls: []int{2}}
		gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
		o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)

		if calls != 2 {
			t.Fatalf("verifier calls = %d, want 2", calls)
		}
		if gs.Status != goal.StatusMet {
			t.Fatalf("status = %q, want met (the retried pass confirmed)", gs.Status)
		}
		if gs.LastError != "" || gs.LastErrorTyped != nil {
			t.Errorf("LastError = %q / %v, want both cleared by the settled verdict", gs.LastError, gs.LastErrorTyped)
		}
		if gs.PendingVerification != nil {
			t.Errorf("PendingVerification = %+v, want nil (the adjudication settled)", gs.PendingVerification)
		}
	})

	t.Run("no verdict then a declared rejection", func(t *testing.T) {
		o := newVerificationTestOrchestrator()
		emitter := &verdictCountingEmitter{}
		o.emitter = emitter
		calls := 0
		o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
			calls++
			if calls == 1 {
				return nil, fmt.Errorf("%w: the pass ended after 30 step(s)", ErrVerificationNoVerdict)
			}
			return &tools.VerificationOutcome{Reason: "the test fails", Findings: []goal.GoalFinding{{ID: "F1", Ref: "a.go", Summary: "wrong"}}, DeclaredAt: time.Now()}, nil
		}
		runner := &mockGoalTurnRunner{turnFinishes: []string{"done"}, turnCalls: []int{2}}
		gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", Budget: goal.GoalBudget{MaxTurns: 1}}
		o.runGoalTurns(context.Background(), "msg", conductor.NewMapBlackboard(), nil, "", nil, gs, runner.run)

		if calls != 2 {
			t.Fatalf("verifier calls = %d, want 2", calls)
		}
		// Exactly the DECLARED rejection is journaled — the no-verdict attempt
		// contributed nothing.
		if len(gs.Rejections) != 1 || gs.Rejections[0].Reason != "the test fails" {
			t.Fatalf("Rejections = %+v, want exactly the declared rejection", gs.Rejections)
		}
		if emitter.verdicts != 1 {
			t.Errorf("goal_verdict emissions = %d, want 1 (the declared rejection only)", emitter.verdicts)
		}
		if gs.LastVerdict == nil || gs.LastVerdict.Status != "not_met" || gs.LastVerdict.Reason != "the test fails" {
			t.Errorf("LastVerdict = %+v, want the declared not_met with the verifier's reason", gs.LastVerdict)
		}
		if gs.LastError != "" || gs.PendingVerification != nil {
			t.Errorf("LastError = %q, PendingVerification = %+v — want both retired by the settled verdict", gs.LastError, gs.PendingVerification)
		}
	})
}

// TestRunGoalTurns_VerifierCancelled_NoVerdictNoRetryNoFailure pins the
// cancel contract: a cancel (or shutdown) during the pass is neither a verdict
// nor a failure — one attempt, no retry, no journal entry, no error marker,
// no goal_verdict; the phase stays so a later Resume continues the pass, and
// the loop's result is not a failure row.
func TestRunGoalTurns_VerifierCancelled_NoVerdictNoRetryNoFailure(t *testing.T) {
	o := newVerificationTestOrchestrator()
	emitter := &verdictCountingEmitter{}
	o.emitter = emitter
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	calls := 0
	o.goalVerifier = func(context.Context, *goal.GoalState, *goal.Verdict, string, string, conductor.Blackboard, []sdktools.ToolDescriptor, conductorDeps) (*tools.VerificationOutcome, error) {
		calls++
		cancel() // the user pressed Stop (or the app shut down) mid-pass
		return nil, &verificationPassError{cause: context.Canceled}
	}
	runner := &mockGoalTurnRunner{turnFinishes: []string{"done"}, turnCalls: []int{2}}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	o.runGoalTurns(ctx, "msg", bb, nil, "", nil, gs, runner.run)

	if calls != 1 {
		t.Fatalf("verifier calls = %d, want 1 (a cancelled pass is never retried)", calls)
	}
	if gs.Status != goal.StatusActive {
		t.Errorf("status = %q, want active", gs.Status)
	}
	if len(gs.Rejections) != 0 || emitter.verdicts != 0 {
		t.Errorf("Rejections = %+v, goal_verdict emissions = %d — want none (no erroneous verdict)", gs.Rejections, emitter.verdicts)
	}
	if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" {
		t.Errorf("LastVerdict = %+v, want the met claim untouched", gs.LastVerdict)
	}
	if gs.LastError != "" || gs.LastErrorTyped != nil {
		t.Errorf("LastError = %q / %v, want both clear (no failure row for a cancel)", gs.LastError, gs.LastErrorTyped)
	}
	if gs.PendingVerification == nil {
		t.Error("PendingVerification = nil, want the phase retained (Resume continues the pass)")
	}
	res := o.goalLoopResult(goalTaskOutput(bb, gs), bb, &router.RoutingDecision{Domain: "general"}, gs.Status, gs.Condition, false, gs.LastErrorTyped)
	if res.Status == conductor.ExecutionStatusFailed || res.Err != nil {
		t.Errorf("result = status %q err %v, want no failure (a cancel is not a failed verification)", res.Status, res.Err)
	}
}

// TestResumeGoalLoop_VerifierPhase_PassError_RetriesThenResumableFailure is
// the resumed-pass counterpart: a PendingVerification phase whose pass keeps
// erroring on its LLM call is retried goalVerificationMaxErrorRetries times
// (each attempt the SAME resumed pass, no generator turn, no budget
// re-charge), then surfaces as the resumable failure — never a raw error, a
// verdict or a journal entry — with the phase and the container checkpoint
// kept so the next Resume continues the pass.
func TestResumeGoalLoop_VerifierPhase_PassError_RetriesThenResumableFailure(t *testing.T) {
	const taskID = "task-goal-verifier-pass-error"
	cause := errors.New("provider: connection reset")
	script := make([]pauseScriptStep, 0, 2+goalVerificationMaxErrorRetries)
	script = append(script, pauseScriptStep{
		// The relaunch wave: del_v continues from its checkpoint and finishes.
		respond: executorFinishResponse("all tests green"),
	})
	// One attempt plus the bounded retries, each erroring on the verifier's
	// own LLM call.
	for i := 0; i < 1+goalVerificationMaxErrorRetries; i++ {
		script = append(script, pauseScriptStep{err: cause})
	}
	caller := &pauseScriptLLM{script: script}
	o, _, _, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume returned an error (%v) — the exhausted retries must surface as the resumable-failure HandleResult, not a raw error", err)
	}
	if n := caller.consumed(); n != len(script) {
		t.Errorf("LLM calls = %d, want %d (the wave + one attempt + %d retries)", n, len(script), goalVerificationMaxErrorRetries)
	}
	if res.Status != conductor.ExecutionStatusFailed {
		t.Errorf("status = %q, want %q (a resumable failure)", res.Status, conductor.ExecutionStatusFailed)
	}
	if !errors.Is(res.Err, cause) || !isVerificationFailure(res.Err) {
		t.Errorf("Err = %v, want the typed verification failure wrapping %v", res.Err, cause)
	}
	if !strings.Contains(res.Output, "stopped after a verification error") {
		t.Errorf("output = %q, want the verification-error halt named", res.Output)
	}
	// No verdict, no journal entry, the claim untouched, the goal active.
	if gs.Status != goal.StatusActive {
		t.Errorf("goal status = %q, want active", gs.Status)
	}
	if len(gs.Rejections) != 0 {
		t.Errorf("Rejections = %+v, want none", gs.Rejections)
	}
	if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" {
		t.Errorf("LastVerdict = %+v, want the met claim untouched", gs.LastVerdict)
	}
	if !errors.Is(gs.LastErrorTyped, cause) {
		t.Errorf("LastErrorTyped = %v, want the cause", gs.LastErrorTyped)
	}
	// Resumable: the phase stays (with the retries counted as resumes) and
	// the container keeps a checkpoint under the paused status.
	if gs.PendingVerification == nil {
		t.Fatal("PendingVerification = nil, want the phase retained for the next Resume")
	}
	if want := 1 + goalVerificationMaxErrorRetries; gs.PendingVerification.Resumes != want {
		t.Errorf("phase.Resumes = %d, want %d (the entry resume + one per retry)", gs.PendingVerification.Resumes, want)
	}
	if rec := verifierUnitRecord(t, memStore, taskID, verifierUnitID); rec.Status != units.UnitStatusPaused {
		t.Errorf("container ledger status = %q, want %q (interrupted before a verdict — resumable)", rec.Status, units.UnitStatusPaused)
	} else if len(decodeUnitSteps(t, rec)) == 0 {
		t.Error("container carries no checkpoint — the errored pass must checkpoint its own trajectory for the retry/resume")
	}
	if gs.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1 (no budget re-charge)", gs.TurnCount)
	}
}

// TestResumeGoalLoop_VerifierPhase_PassError_RetryRecovers: the resumed pass
// errors once and then declares — the verdict settles exactly as on the
// ordinary resumed path (met), the phase is consumed, no error marker.
func TestResumeGoalLoop_VerifierPhase_PassError_RetryRecovers(t *testing.T) {
	const taskID = "task-goal-verifier-pass-error-recovers"
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("all tests green")}, // the wave
		{err: errors.New("adaptive budget expired")},         // attempt 1 errors
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":true,"reason":"the re-run came back clean","evidence":[{"type":"command","ref":"go test ./...","summary":"ok"}]}`)},
		{respond: executorFinishResponse("verified")},
	}}
	o, _, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()

	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume: %v", err)
	}
	if res.Status != conductor.ExecutionStatusSuccess || gs.Status != goal.StatusMet {
		t.Fatalf("status = %q / goal %q, want success / met (the retried pass confirmed)", res.Status, gs.Status)
	}
	if n := caller.consumed(); n != 4 {
		t.Errorf("LLM calls = %d, want 4 (wave, errored attempt, declare, finish)", n)
	}
	if gs.PendingVerification != nil || gs.LastError != "" || gs.LastErrorTyped != nil {
		t.Errorf("phase = %+v, LastError = %q / %v — want all retired by the settled verdict", gs.PendingVerification, gs.LastError, gs.LastErrorTyped)
	}
}

// TestDefaultGoalVerifier_RetryResumesTheErroredPassFromItsCheckpoint pins
// what a gate retry IS on the production seam: the errored attempt checkpoints
// its own trajectory (the container settles paused with the checkpoint), and
// the next attempt — the same defaultGoalVerifier, now with the phase marker
// on the goal state — is the SAME pass continued from that checkpoint (its
// Conductor is seeded with the interrupted trajectory, exactly as a resumed
// pass is, ADR-160 §3), never a fresh re-derivation.
func TestDefaultGoalVerifier_RetryResumesTheErroredPassFromItsCheckpoint(t *testing.T) {
	const taskID = "task-goal-verifier-retry-checkpoint"
	cause := errors.New("adaptive budget expired")
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		// Attempt 1: one step of real verification work, then the LLM errors.
		{respond: assistantToolCall("v1", "read_final_result", `{}`)},
		{err: cause},
		// Attempt 2 (the retry, resumed from the checkpoint): declare, finish.
		{respond: assistantToolCall("v3", "declare_verification",
			`{"confirmed":true,"reason":"the report checks out","evidence":[{"type":"qualitative","ref":"report","summary":"the seeded report matches the claim"}]}`)},
		{respond: executorFinishResponse("verified")},
	}}
	o, _, rec, bb, memStore := newVerifierResumeHarness(t, caller, taskID)
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the widget ships",
		VerifyClause:     "the report checks out",
		VerificationMode: goal.VerificationModeExecutable,
		TurnCount:        1,
		LastVerdict:      &goal.Verdict{Status: "met", Reason: "THE WORK PRODUCT", DeclaredAt: time.Now()},
	}
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 1)
	available := verifierFixtureDescriptors()

	// Attempt 1: the fresh gate pass errors after its first step.
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(ctx, gs, gs.LastVerdict, "ship the widget", "THE WORK PRODUCT", bb, available, deps)
	if !errors.Is(err, cause) || outcome != nil {
		t.Fatalf("attempt 1 = (%+v, %v), want (nil, the wrapped pass error)", outcome, err)
	}
	// The errored pass checkpointed its own trajectory and stayed resumable.
	container := verifierUnitRecord(t, memStore, taskID, verifierUnitID)
	if container.Status != units.UnitStatusPaused {
		t.Fatalf("container status after the errored attempt = %q, want %q", container.Status, units.UnitStatusPaused)
	}
	checkpoint := decodeUnitSteps(t, container)
	if len(checkpoint) != 1 || checkpoint[0].Action.Name != "read_final_result" {
		t.Fatalf("container checkpoint = %+v, want the errored attempt's read_final_result step", checkpoint)
	}

	// Attempt 2: the gate's retry — the phase marker on the goal state makes
	// the same seam a RESUMED pass.
	gs.PendingVerification = &goal.GoalPendingVerification{
		Turn: 1, VerificationMode: goal.VerificationModeExecutable, PassMode: goal.VerificationPassFull,
		StartedAt: time.Now(), Resumes: 1,
	}
	deps = o.buildConductorDeps(nil, nil)
	outcome, err = o.defaultGoalVerifier(ctx, gs, gs.LastVerdict, "ship the widget", "THE WORK PRODUCT", bb, available, deps)
	if err != nil || outcome == nil || !outcome.Confirmed {
		t.Fatalf("attempt 2 = (%+v, %v), want the declared CONFIRMED verdict", outcome, err)
	}
	// The retry's Conductor was seeded with the checkpoint — the interrupted
	// pass continued, it did not re-derive from scratch.
	seededCM := findSeededCM(t, rec, "read_final_result")
	if seeded := seededCM.SeededSteps(); len(seeded) != 1 || seeded[0].Action.ID != "v1" {
		t.Errorf("the retry's seeded trajectory = %+v, want the errored attempt's v1 step", seeded)
	}
	// The settled pass completes the container.
	if container := verifierUnitRecord(t, memStore, taskID, verifierUnitID); container.Status != units.UnitStatusCompleted {
		t.Errorf("container status after the settled retry = %q, want %q", container.Status, units.UnitStatusCompleted)
	}
}

// TestResumeGoalLoop_VerifierPhase_Cancelled_NoVerdictNoRetryNoFailure: a
// cancel (or shutdown) during a resumed pass is neither a verdict nor a
// failure — one attempt, no retry, no journal entry, no error marker, the
// phase retained for the next Resume, and a non-failure HandleResult.
func TestResumeGoalLoop_VerifierPhase_Cancelled_NoVerdictNoRetryNoFailure(t *testing.T) {
	const taskID = "task-goal-verifier-cancel"
	ctx, cancel := context.WithCancel(WithComplexity(WithDomain(context.Background(), "general"), 1))
	defer cancel()
	caller := &pauseScriptLLM{script: []pauseScriptStep{
		{respond: executorFinishResponse("all tests green")}, // the wave
		// The verifier's own LLM call is abandoned by the cancellation the
		// step itself arms — the executor returns the cancellation as the
		// run's error.
		{err: context.Canceled, onCall: cancel},
	}}
	o, _, _, bb, _ := newVerifierResumeHarness(t, caller, taskID)
	seedPausedVerifierPass(t, bb, pausedVerifierPassSteps(), pausedVerifierDelegateCheckpoint())
	forbidGeneratorRunner(t, o)
	gs := pausedGoalState()

	res, err := o.Resume(ctx, bb, nil, t.TempDir(), nil, gs, "")
	if err != nil {
		t.Fatalf("Resume returned an error (%v) — a cancel during the pass is neither a verdict nor a failure", err)
	}
	if n := caller.consumed(); n != 2 {
		t.Errorf("LLM calls = %d, want 2 (the wave + ONE attempt — a cancelled pass is never retried)", n)
	}
	if res.Status == conductor.ExecutionStatusFailed || res.Err != nil {
		t.Errorf("result = status %q err %v, want no failure row", res.Status, res.Err)
	}
	if gs.Status != goal.StatusActive || len(gs.Rejections) != 0 {
		t.Errorf("goal status = %q, Rejections = %+v — want active with no journal entry", gs.Status, gs.Rejections)
	}
	if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" {
		t.Errorf("LastVerdict = %+v, want the met claim untouched", gs.LastVerdict)
	}
	if gs.LastError != "" || gs.LastErrorTyped != nil {
		t.Errorf("LastError = %q / %v, want both clear", gs.LastError, gs.LastErrorTyped)
	}
	if gs.PendingVerification == nil {
		t.Error("PendingVerification = nil, want the phase retained for the next Resume")
	}
}
