package core

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// ----------------------------------------------------------------------------
// runGoalTurns remediation-directive tests (goal-loop remediation step)
//
// The iteration immediately after a journaled rejection threads the
// remediation directive (built from the rejection's reason + findings) as its
// TASK MESSAGE instead of the original request. These tests capture the task
// message each mock iteration received and assert the swap — plus its
// lifecycle: one directive per rejection, consumed by the iteration it
// directs, restored on resume, and invisible to the turn budget/anti-spin
// machinery (which keeps operating exactly as before).
// ----------------------------------------------------------------------------

// messageRecordingRunner wraps a turn-runner function, recording the task
// message each turn received — the seam the remediation-directive tests
// assert on (which message the loop threads per iteration).
type messageRecordingRunner struct {
	inner    func(ctx context.Context, turn int, message string, bb conductor.Blackboard, availableTools []sdktools.ToolDescriptor, plansDir string, conversationHistory []llm.Message, deps conductorDeps) (toolCallCount int, result *conductor.ExecutionResult, err error)
	messages []string
	turns    []int
}

func (r *messageRecordingRunner) run(
	ctx context.Context,
	turn int,
	message string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	conversationHistory []llm.Message,
	deps conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	r.messages = append(r.messages, message)
	r.turns = append(r.turns, turn)
	return r.inner(ctx, turn, message, bb, availableTools, plansDir, conversationHistory, deps)
}

// remediationFindings is the shared findings fixture: two structured
// findings, one with an expectation, one without.
var remediationFindings = []goal.GoalFinding{
	{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
	{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
}

// TestGoalRemediationDirective pins the directive renderer directly: with
// findings it renders the addressable checklist (the verdict message's
// format), the no-self-verification mandate and the early-finish
// encouragement; a prose-only rejection directs the iteration at its reason
// instead of a checklist.
func TestGoalRemediationDirective(t *testing.T) {
	withFindings := goalRemediationDirective(goal.GoalRejection{
		Attempt:  2,
		Reason:   "the empty-query path fails",
		Findings: remediationFindings,
		At:       time.Now(),
	})
	for _, want := range []string{
		"REMEDIATION iteration",
		"attempt 2",
		"the empty-query path fails",
		"1. [F1] returns 500 on an empty query (api/search.go) — expected: 200 with an empty result set",
		"2. [F2] no test pins the empty-query behavior (api/search_test.go)",
		"not to re-verify the goal",
		"your job is the fix, not the verdict",
		"call `finish` EARLY",
	} {
		if !strings.Contains(withFindings, want) {
			t.Errorf("directive missing %q:\n%s", want, withFindings)
		}
	}

	proseOnly := goalRemediationDirective(goal.GoalRejection{
		Attempt: 3,
		Reason:  "the condition does not hold",
		At:      time.Now(),
	})
	if !strings.Contains(proseOnly, "no structured findings") || !strings.Contains(proseOnly, "the condition does not hold") {
		t.Errorf("prose-only directive should direct the iteration at the rejection reason:\n%s", proseOnly)
	}
	if strings.Contains(proseOnly, "[F1]") {
		t.Errorf("prose-only directive must not render a checklist:\n%s", proseOnly)
	}
}

// TestRunGoalTurns_RemediationMessageThreadsAfterReject is the headline
// criterion: the iteration immediately after a reject receives the
// remediation directive (reason + findings checklist) as its task message —
// NOT the original request — and the directive is consumed (cleared) once
// that iteration completes.
func TestRunGoalTurns_RemediationMessageThreadsAfterReject(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	verifierMessages := []string{}
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, message, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		verifierMessages = append(verifierMessages, message)
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{
				Confirmed:  false,
				Reason:     "the empty-query path fails",
				Findings:   remediationFindings,
				DeclaredAt: time.Now(),
			}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "fixed the findings"},
		turnCalls:    []int{2, 3},
	}
	runner := &messageRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "search works"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met (second claim confirmed)", result.Status)
	}
	if len(runner.messages) != 2 {
		t.Fatalf("iterations run = %d, want 2", len(runner.messages))
	}
	// Iteration 1 (before any verdict) receives the ORIGINAL request.
	if runner.messages[0] != "msg" {
		t.Errorf("iteration 1 task message = %q, want the original request %q", runner.messages[0], "msg")
	}
	// Iteration 2 (immediately after the reject) receives the remediation
	// directive — the fix list, not the original request.
	second := runner.messages[1]
	if second == "msg" {
		t.Fatal("iteration 2 task message = the original request, want the remediation directive")
	}
	for _, want := range []string{
		"REMEDIATION iteration",
		"attempt 1",
		"the empty-query path fails",
		"1. [F1] returns 500 on an empty query (api/search.go)",
		"2. [F2] no test pins the empty-query behavior",
		"not to re-verify the goal",
		"call `finish` EARLY",
	} {
		if !strings.Contains(second, want) {
			t.Errorf("remediation message missing %q:\n%s", want, second)
		}
	}
	// The directive is consumed: the goal ended met with no directive left.
	if result.Remediation != nil {
		t.Errorf("Remediation = %+v after the remediation iteration completed, want nil (consumed)", result.Remediation)
	}
	// The verifier (and everything else outside the remediation iteration's
	// task message) keeps receiving the ORIGINAL request — the swap never
	// reaches the verifier's context, the blackboard or the task output.
	for i, m := range verifierMessages {
		if m != "msg" {
			t.Errorf("verifier call %d received %q, want the original request %q", i+1, m, "msg")
		}
	}
}

// TestRunGoalTurns_NormalMessageWithoutRejection pins the complement: with
// no journaled rejection — a confirmed verdict (loop ends met) or a blocked
// verdict (resumable halt) on the first finish — every turn-runner call
// receives the ORIGINAL request, and blocked installs no remediation
// directive (it is not a journaled rejection; a resumed blocked goal threads
// the original request).
func TestRunGoalTurns_NormalMessageWithoutRejection(t *testing.T) {
	for _, tc := range []struct {
		name    string
		outcome tools.VerificationOutcome
	}{
		{"confirmed", tools.VerificationOutcome{Confirmed: true, Reason: "holds", Evidence: []goal.GoalEvidence{{Type: "command", Ref: "go test ./...", Summary: "ok"}}, DeclaredAt: time.Now()}},
		{"blocked", tools.VerificationOutcome{Blocked: true, Reason: "unachievable", DeclaredAt: time.Now()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newVerificationTestOrchestrator()
			verifier := &recordingVerifier{outcome: &tc.outcome}
			o.goalVerifier = verifier.fn

			mock := &mockGoalTurnRunner{
				turnFinishes: []string{"first report"},
				turnCalls:    []int{2},
			}
			runner := &messageRecordingRunner{inner: mock.run}
			gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
			bb := conductor.NewMapBlackboard()

			result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

			if len(runner.messages) != 1 || runner.messages[0] != "msg" {
				t.Fatalf("task messages = %q, want exactly the original request %q", runner.messages, "msg")
			}
			if result.Remediation != nil {
				t.Errorf("Remediation = %+v, want nil (a %s verdict installs no directive)", result.Remediation, tc.name)
			}
		})
	}
}

// TestRunGoalTurns_RemediationChargesOneTurnAndSpinPreserved pins the budget
// and anti-spin invariants under the remediation swap: the remediation
// iteration is a REAL turn (charged exactly one), and a remediation
// iteration that re-finishes with ZERO working tool calls right after the
// reject is still the finish→reject→finish spin loop — blocked_idle, exactly
// as before the remediation directive existed.
func TestRunGoalTurns_RemediationChargesOneTurnAndSpinPreserved(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: false, Reason: "condition does not hold", DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "claimed done again"},
		turnCalls:    []int{2, 0}, // the remediation iteration re-finishes with NO work
	}
	runner := &messageRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it", Budget: goal.GoalBudget{MaxTurns: 5}}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q (a no-work re-finish after a reject is a spin loop, remediation or not)", result.Status, goal.StatusBlockedIdle)
	}
	if result.TurnCount != 2 {
		t.Errorf("TurnCount = %d, want 2 (the remediation iteration charges exactly one turn)", result.TurnCount)
	}
	if len(runner.messages) != 2 || runner.messages[0] != "msg" {
		t.Fatalf("task messages = %q, want [original, remediation]", runner.messages)
	}
	if !strings.Contains(runner.messages[1], "REMEDIATION iteration") {
		t.Errorf("the spin re-finish ran during a remediation iteration, so its task message should be the directive: %q", runner.messages[1])
	}
}

// TestRunGoalTurns_RemediationClearedAfterConsumedIteration pins the
// consumption semantics: the directive directs exactly the iteration after
// the reject. A step-limited remediation iteration (real work, no finish)
// consumes it, so the NEXT iteration threads the ORIGINAL request again —
// the verdict message (with its findings) stays in the accumulated
// trajectory.
func TestRunGoalTurns_RemediationClearedAfterConsumedIteration(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "not done yet", Findings: remediationFindings, DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}

	mock := &mockGoalTurnRunner{
		// Turn 1 finishes (rejected); turn 2 (remediation) step-limits with
		// real work; turn 3 finishes (confirmed).
		turnFinishes: []string{"first report", "", "third report"},
		turnCalls:    []int{2, 3, 2},
	}
	runner := &messageRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if len(runner.messages) != 3 {
		t.Fatalf("iterations run = %d, want 3", len(runner.messages))
	}
	if runner.messages[0] != "msg" || runner.messages[2] != "msg" {
		t.Errorf("iterations 1 and 3 should thread the original request, got %q / %q", runner.messages[0], runner.messages[2])
	}
	if !strings.Contains(runner.messages[1], "REMEDIATION iteration") {
		t.Errorf("iteration 2 (immediately after the reject) should thread the directive, got %q", runner.messages[1])
	}
}

// TestRunGoalTurns_SecondRejectInstallsFreshDirective pins the replacement
// semantics: every new rejection installs a FRESH directive built from ITS
// findings — the remediation message names the latest rejected attempt, not
// a stale one.
func TestRunGoalTurns_SecondRejectInstallsFreshDirective(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		switch verifierCalls {
		case 1:
			return &tools.VerificationOutcome{Confirmed: false, Reason: "first failure", Findings: []goal.GoalFinding{{ID: "F1", Ref: "a.go", Summary: "first finding"}}, DeclaredAt: time.Now()}, nil
		case 2:
			return &tools.VerificationOutcome{Confirmed: false, Reason: "second failure", Findings: []goal.GoalFinding{{ID: "G1", Ref: "b.go", Summary: "second finding"}}, DeclaredAt: time.Now()}, nil
		default:
			return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
		}
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"one", "two", "three"},
		turnCalls:    []int{2, 2, 2},
	}
	runner := &messageRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if len(runner.messages) != 3 {
		t.Fatalf("iterations run = %d, want 3", len(runner.messages))
	}
	if !strings.Contains(runner.messages[1], "attempt 1") || !strings.Contains(runner.messages[1], "1. [F1] first finding") {
		t.Errorf("iteration 2 should thread the FIRST rejection's directive, got %q", runner.messages[1])
	}
	if !strings.Contains(runner.messages[2], "attempt 2") || !strings.Contains(runner.messages[2], "1. [G1] second finding") {
		t.Errorf("iteration 3 should thread the FRESH directive from the SECOND rejection, got %q", runner.messages[2])
	}
	if runner.messages[1] == runner.messages[2] {
		t.Error("the second rejection must replace the directive, not reuse the first")
	}
}

// TestRunGoalTurns_RemediationRetainedAcrossErrorRetry pins the retry
// semantics: a remediation iteration that ERRORS is not a consumption — the
// bounded retry (and a later resume of the halted loop) re-renders the SAME
// remediation directive, because the clear sits after the error branch.
func TestRunGoalTurns_RemediationRetainedAcrossErrorRetry(t *testing.T) {
	o := newVerificationTestOrchestrator()

	// The first verdict rejects (with findings); the (retried) remediation
	// iteration's claim confirms.
	confirming := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: true, Reason: "green", Evidence: []goal.GoalEvidence{{Type: "command", Ref: "go test ./...", Summary: "ok"}}, DeclaredAt: time.Now()},
	}
	rejecting := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: false, Reason: "condition does not hold", Findings: remediationFindings, DeclaredAt: time.Now()},
	}
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return rejecting.outcome, nil
		}
		return confirming.outcome, nil
	}

	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "", "fixed the findings"},
		turnCalls:    []int{2, 1, 2},
		// Turn 2 — the remediation iteration — errors once (the retry is the
		// loop's bounded error retry, not a new iteration).
		turnErrs: []error{nil, errors.New("provider unavailable"), nil},
	}
	runner := &messageRecordingRunner{inner: mock.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met (the retried remediation iteration's claim confirms)", result.Status)
	}
	if len(runner.messages) != 3 {
		t.Fatalf("iterations run = %d, want 3 (claim, errored remediation, retried remediation)", len(runner.messages))
	}
	// BOTH the errored remediation iteration and its retry thread the
	// directive — the error did not consume it.
	for i := 1; i <= 2; i++ {
		if !strings.Contains(runner.messages[i], "REMEDIATION iteration") {
			t.Errorf("remediation iteration %d (errored/retry) lost the directive, got %q", i, runner.messages[i])
		}
	}
}

// TestRunGoalTurns_RemediationSurvivesPauseAndResume pins the pause/resume
// contract: a pause DURING the remediation iteration leaves the directive
// set (it was not consumed), so the RESUMED loop's first continued iteration
// re-renders the remediation message — and continues the interrupted turn's
// number without re-charging it.
func TestRunGoalTurns_RemediationSurvivesPauseAndResume(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: false, Reason: "condition does not hold", Findings: remediationFindings, DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn

	// Turn 1 finishes (rejected); turn 2 — the remediation iteration —
	// pauses mid-turn.
	first := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done"},
		turnCalls:    []int{2},
		pauseAtTurn:  2,
	}
	runner := &messageRecordingRunner{inner: first.run}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, paused := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)
	if !paused || result.Status != goal.StatusActive {
		t.Fatalf("first invocation: paused=%v Status=%q, want paused=true Status=active", paused, result.Status)
	}
	if result.Remediation == nil {
		t.Fatal("directive lost across the mid-remediation pause, want it set (the iteration was not consumed)")
	}

	// Resume: the first continued iteration re-renders the remediation
	// message, continues turn 2 without re-charging it, finishes, and the
	// verifier confirms. (The mock's slices are 1-based by TURN NUMBER, and
	// the continued iteration runs as turn 2 — hence the padding at index 0.)
	confirming := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: true, Reason: "green", Evidence: []goal.GoalEvidence{{Type: "command", Ref: "go test ./...", Summary: "ok"}}, DeclaredAt: time.Now()},
	}
	o.goalVerifier = confirming.fn
	resumed := &mockGoalTurnRunner{
		turnFinishes: []string{"", "fixed the findings"},
		turnCalls:    []int{0, 2},
	}
	resumeRunner := &messageRecordingRunner{inner: resumed.run}

	final, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, result, resumeRunner.run, withResumeContinuation())

	if final.Status != goal.StatusMet {
		t.Fatalf("Status after resume = %q, want met", final.Status)
	}
	if len(resumeRunner.messages) != 1 {
		t.Fatalf("resumed iterations = %d, want 1", len(resumeRunner.messages))
	}
	if !strings.Contains(resumeRunner.messages[0], "REMEDIATION iteration") || !strings.Contains(resumeRunner.messages[0], "1. [F1]") {
		t.Errorf("the resumed (continued) iteration must re-render the remediation directive, got %q", resumeRunner.messages[0])
	}
	if resumeRunner.turns[0] != 2 {
		t.Errorf("resumed iteration turn = %d, want 2 (the interrupted turn continues without re-charge)", resumeRunner.turns[0])
	}
	if final.Remediation != nil {
		t.Errorf("Remediation = %+v after the consumed remediation iteration, want nil", final.Remediation)
	}
}

// TestRunGoalTurns_RemediationRestoredFromPersistedState pins the
// persistence boundary: a goal state carrying the remediation directive
// round-trips through JSON the way PersistGoalState/LoadGoalState do, and
// the restored loop's first iteration threads the round-tripped directive
// verbatim — a pause between the reject and the remediation iteration (or an
// app restart mid-iteration) loses nothing.
func TestRunGoalTurns_RemediationRestoredFromPersistedState(t *testing.T) {
	original := &goal.GoalState{
		Status:     goal.StatusActive,
		Condition:  "search works",
		TurnCount:  2,
		Rejections: []goal.GoalRejection{{Attempt: 2, Reason: "the empty-query path fails", Findings: remediationFindings, At: time.Unix(1724073600, 0)}},
		Remediation: &goal.GoalRemediation{
			Attempt: 2,
			Message: goalRemediationDirective(goal.GoalRejection{
				Attempt:  2,
				Reason:   "the empty-query path fails",
				Findings: remediationFindings,
				At:       time.Unix(1724073600, 0),
			}),
		},
	}
	raw, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal goal state: %v", err)
	}
	restored := &goal.GoalState{}
	if err := json.Unmarshal(raw, restored); err != nil {
		t.Fatalf("unmarshal goal state: %v", err)
	}
	if restored.Remediation == nil || restored.Remediation.Message != original.Remediation.Message {
		t.Fatalf("remediation directive did not survive the round-trip: %+v", restored.Remediation)
	}

	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: true, Reason: "green", Evidence: []goal.GoalEvidence{{Type: "command", Ref: "go test ./...", Summary: "ok"}}, DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn
	// The restored loop's first iteration CONTINUES turn 2 (withResume-
	// Continuation), so the mock's 1-based-by-turn slices carry a padding
	// entry at index 0.
	mock := &mockGoalTurnRunner{
		turnFinishes: []string{"", "fixed the findings"},
		turnCalls:    []int{0, 2},
	}
	runner := &messageRecordingRunner{inner: mock.run}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, restored, runner.run, withResumeContinuation())

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met", result.Status)
	}
	if len(runner.messages) != 1 || !strings.Contains(runner.messages[0], "REMEDIATION iteration") || !strings.Contains(runner.messages[0], "1. [F1]") {
		t.Fatalf("the first iteration after restore must thread the round-tripped directive, got %q", runner.messages)
	}
}
