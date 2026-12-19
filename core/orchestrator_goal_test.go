package core

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/skills"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// mockProposer is a test double for tools.GoalProposer. It records the
// proposal it received and returns a preset response (and optional error),
// simulating the desktop approval flow without any real I/O.
type mockProposer struct {
	response tools.GoalProposalResponse
	err      error
	got      tools.GoalProposal
	calls    int
}

func (m *mockProposer) Propose(_ context.Context, p tools.GoalProposal) (tools.GoalProposalResponse, error) {
	m.got = p
	m.calls++
	return m.response, m.err
}

func TestCapturingProposer_CapturesProposalAndReturnsEditedResponse(t *testing.T) {
	// The mock simulates a user who edited both fields on approval.
	mock := &mockProposer{
		response: tools.GoalProposalResponse{
			Decision:  "approve",
			Condition: "all goal-package tests pass with -race",
			Verify:    "go test -race ./core/goal/...",
		},
	}
	capturer := &capturingProposer{delegate: mock}

	// Simulate the agent proposing its original wording.
	original := tools.GoalProposal{
		Condition: "improve the goal system",
		Verify:    "tests pass",
	}
	resp, err := capturer.Propose(context.Background(), original)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// The delegate (mock) received the agent's ORIGINAL proposal.
	if mock.got.Condition != original.Condition || mock.got.Verify != original.Verify {
		t.Errorf("delegate did not receive the agent's proposal: got %+v, want %+v", mock.got, original)
	}
	if mock.calls != 1 {
		t.Errorf("expected delegate called once, got %d", mock.calls)
	}

	// The caller (propose_goal tool) received the user's EDITED response.
	if resp.Condition != mock.response.Condition || resp.Verify != mock.response.Verify {
		t.Errorf("caller did not receive the edited response: got %+v", resp)
	}

	// The capturer recorded both for post-run reconstruction.
	gotProposal, gotResponse, captured := capturer.outcome()
	if !captured {
		t.Fatal("expected proposal to be captured")
	}
	if gotProposal.Condition != original.Condition {
		t.Errorf("captured proposal condition = %q, want %q", gotProposal.Condition, original.Condition)
	}
	if gotResponse.Decision != "approve" || gotResponse.Condition != mock.response.Condition {
		t.Errorf("captured response = %+v, want edited approve", gotResponse)
	}
}

func TestBuildGoalState_ApproveWithEditsUsesEditedValues(t *testing.T) {
	proposal := tools.GoalProposal{
		Condition: "original condition",
		Verify:    "original verify",
	}
	resp := tools.GoalProposalResponse{
		Decision:  "approve",
		Condition: "edited condition",
		Verify:    "edited verify",
	}
	now := time.Date(2026, 7, 18, 12, 0, 0, 0, time.UTC)

	gs, err := buildGoalState(proposal, resp, now)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gs.Condition != "edited condition" {
		t.Errorf("Condition = %q, want edited %q", gs.Condition, "edited condition")
	}
	if gs.VerifyClause != "edited verify" {
		t.Errorf("VerifyClause = %q, want edited %q", gs.VerifyClause, "edited verify")
	}
	if gs.Status != goal.StatusActive {
		t.Errorf("Status = %q, want %q", gs.Status, goal.StatusActive)
	}
	if gs.Budget.IsUnlimited() == false {
		t.Error("expected unlimited budget at derivation time")
	}
	if !gs.CreatedAt.Equal(now) {
		t.Errorf("CreatedAt = %v, want %v", gs.CreatedAt, now)
	}
}

func TestBuildGoalState_ApproveWithoutEditsFallsBackToProposal(t *testing.T) {
	// When the user approves without editing, the response carries empty
	// condition/verify and the GoalState must fall back to the agent's wording.
	proposal := tools.GoalProposal{
		Condition: "agent condition",
		Verify:    "agent verify",
	}
	resp := tools.GoalProposalResponse{Decision: "approve"}

	gs, err := buildGoalState(proposal, resp, time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gs.Condition != "agent condition" {
		t.Errorf("Condition = %q, want proposal fallback %q", gs.Condition, "agent condition")
	}
	if gs.VerifyClause != "agent verify" {
		t.Errorf("VerifyClause = %q, want proposal fallback %q", gs.VerifyClause, "agent verify")
	}
}

func TestBuildGoalState_CancelReturnsError(t *testing.T) {
	proposal := tools.GoalProposal{Condition: "c", Verify: "v"}
	resp := tools.GoalProposalResponse{Decision: "cancel"}

	gs, err := buildGoalState(proposal, resp, time.Now())
	if err == nil {
		t.Fatalf("expected error for cancel, got GoalState %+v", gs)
	}
	if gs != nil {
		t.Errorf("expected nil GoalState on cancel, got %+v", gs)
	}
	// The cancel error must be the typed sentinel: callers classify the
	// outcome with errors.Is (a cancel is a CONTROLLED clean exit, never a
	// derivation failure that could ride a plain-path fallback).
	if !errors.Is(err, errGoalDerivationCancelled) {
		t.Errorf("buildGoalState(cancel) error = %v, want errGoalDerivationCancelled (errors.Is)", err)
	}
}

func TestBuildGoalState_UnknownDecisionReturnsError(t *testing.T) {
	proposal := tools.GoalProposal{Condition: "c", Verify: "v"}
	resp := tools.GoalProposalResponse{Decision: "bogus"}

	_, err := buildGoalState(proposal, resp, time.Now())
	if err == nil {
		t.Fatal("expected error for unknown decision")
	}
}

// --- verification_mode round-trip through buildGoalState ---

func TestBuildGoalState_VerificationModeDefaultsToExecutable(t *testing.T) {
	// Neither the proposal nor the response sets a mode; the GoalState must
	// default to executable.
	proposal := tools.GoalProposal{Condition: "c", Verify: "v"}
	resp := tools.GoalProposalResponse{Decision: "approve"}

	gs, err := buildGoalState(proposal, resp, time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gs.VerificationMode != goal.VerificationModeExecutable {
		t.Errorf("VerificationMode = %q, want default %q",
			gs.VerificationMode, goal.VerificationModeExecutable)
	}
}

func TestBuildGoalState_VerificationModeUserEditPreferredOverProposal(t *testing.T) {
	// The user edits the mode at sign-off: the response's value wins over the
	// agent-proposed one.
	proposal := tools.GoalProposal{
		Condition:        "c",
		Verify:           "v",
		VerificationMode: goal.VerificationModeExecutable,
	}
	resp := tools.GoalProposalResponse{
		Decision:         "approve",
		VerificationMode: goal.VerificationModeReDerivation,
	}

	gs, err := buildGoalState(proposal, resp, time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gs.VerificationMode != goal.VerificationModeReDerivation {
		t.Errorf("VerificationMode = %q, want user-edited %q",
			gs.VerificationMode, goal.VerificationModeReDerivation)
	}
}

func TestBuildGoalState_VerificationModeFallsBackToProposal(t *testing.T) {
	// The user approves without editing the mode; the proposal's value is kept.
	proposal := tools.GoalProposal{
		Condition:        "c",
		Verify:           "v",
		VerificationMode: goal.VerificationModeReDerivation,
	}
	resp := tools.GoalProposalResponse{Decision: "approve"}

	gs, err := buildGoalState(proposal, resp, time.Now())
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if gs.VerificationMode != goal.VerificationModeReDerivation {
		t.Errorf("VerificationMode = %q, want proposal fallback %q",
			gs.VerificationMode, goal.VerificationModeReDerivation)
	}
}

// TestDeriveGoal_MockProposerCapturesAndReturnsEditedGoal exercises the full
// capture + reconstruction path end-to-end (without the conductor): a mock
// proposer stands in for the desktop approval flow, the capturingProposer
// records the agent's proposal, and buildGoalState turns the edited approve
// response into a GoalState. This verifies the acceptance criterion: "a unit
// test with a mock proposer verifies the proposal is captured and an edited
// response is returned."
func TestDeriveGoal_MockProposerCapturesAndReturnsEditedGoal(t *testing.T) {
	mock := &mockProposer{
		response: tools.GoalProposalResponse{
			Decision:  "approve",
			Condition: "the derived goal ships green",
			Verify:    "go test ./core/goal/...",
		},
	}
	capturer := &capturingProposer{delegate: mock}

	// Simulate the agent calling propose_goal after investigation.
	agentProposal := tools.GoalProposal{
		Condition: "make the goal system work",
		Verify:    "tests pass",
	}
	if _, err := capturer.Propose(context.Background(), agentProposal); err != nil {
		t.Fatalf("unexpected proposer error: %v", err)
	}

	// Reconstruct the goal the way deriveGoal does after the conductor run.
	proposal, response, captured := capturer.outcome()
	if !captured {
		t.Fatal("deriveGoal expected the agent to have called propose_goal")
	}
	gs, err := buildGoalState(proposal, response, time.Now())
	if err != nil {
		t.Fatalf("buildGoalState: %v", err)
	}

	// The proposal was captured verbatim (the agent's original wording).
	if proposal.Condition != agentProposal.Condition {
		t.Errorf("captured proposal condition = %q, want %q", proposal.Condition, agentProposal.Condition)
	}
	// The returned GoalState reflects the user's EDITED values.
	if gs.Condition != mock.response.Condition {
		t.Errorf("GoalState.Condition = %q, want edited %q", gs.Condition, mock.response.Condition)
	}
	if gs.VerifyClause != mock.response.Verify {
		t.Errorf("GoalState.VerifyClause = %q, want edited %q", gs.VerifyClause, mock.response.Verify)
	}
}

func TestDeriveGoal_NilProposerReturnsError(t *testing.T) {
	o := &Orchestrator{}
	_, err := o.deriveGoal(context.Background(), "msg", nil, nil, conductorDeps{})
	if err == nil {
		t.Fatal("expected error when deps.goalProposer is nil")
	}
}

func TestEnsureProposeGoalTool_AddsWhenMissing(t *testing.T) {
	registry := sdktools.NewToolRegistry()
	registry.Register(tools.NewProposeGoalTool())
	base := []sdktools.ToolDescriptor{{Name: "read_file"}, {Name: "finish"}}
	got := ensureProposeGoalTool(base, registry)
	if len(got) != len(base)+1 {
		t.Fatalf("expected %d tools, got %d", len(base)+1, len(got))
	}
	var found bool
	for _, td := range got {
		if td.Name == "propose_goal" {
			found = true
			if td.Description == "" {
				t.Error("propose_goal descriptor has empty description")
			}
		}
	}
	if !found {
		t.Error("propose_goal was not appended")
	}
}

func TestEnsureProposeGoalTool_NoopWhenPresent(t *testing.T) {
	base := []sdktools.ToolDescriptor{{Name: "read_file"}, {Name: "propose_goal"}}
	got := ensureProposeGoalTool(base, sdktools.NewToolRegistry())
	if len(got) != len(base) {
		t.Fatalf("expected no change (%d), got %d", len(base), len(got))
	}
}

func TestEnsureProposeGoalTool_NoopWhenNotRegistered(t *testing.T) {
	base := []sdktools.ToolDescriptor{{Name: "read_file"}}
	// Empty registry (propose_goal not registered): list returned unchanged.
	got := ensureProposeGoalTool(base, sdktools.NewToolRegistry())
	if len(got) != len(base) {
		t.Fatalf("expected no change when tool unregistered (%d), got %d", len(base), len(got))
	}
}

func TestCapturingProposer_DelegateErrorIsPropagated(t *testing.T) {
	wantErr := errors.New("approval channel closed")
	mock := &mockProposer{err: wantErr}
	capturer := &capturingProposer{delegate: mock}

	_, err := capturer.Propose(context.Background(), tools.GoalProposal{Condition: "c", Verify: "v"})
	if !errors.Is(err, wantErr) {
		t.Errorf("expected delegate error propagated, got %v", err)
	}
}

// ----------------------------------------------------------------------------
// runGoalTurns unit tests
// ----------------------------------------------------------------------------

// newGoalTestOrchestrator builds a minimal Orchestrator wired with a mock
// emitter so the loop's ServiceWithMeta event emissions don't panic. All other
// fields are zero — the mock turn runner never touches the real Conductor
// stack, so LLM/tool/context dependencies are not needed.
//
// Verification is set to "off" so these turn-mechanics tests reproduce today's
// behavior exactly (a "met" verdict terminates immediately, no verifier
// invoked). Tests that exercise the verification gate use
// newVerificationTestOrchestrator (orchestrator_verification_gating_test.go),
// which enables "independent" mode and injects a verifier.
func newGoalTestOrchestrator() *Orchestrator {
	return &Orchestrator{
		emitter: &mockEmitter{},
		config: OrchestratorConfig{
			GoalLoop: GoalLoopSettings{Verification: "off"},
		},
	}
}

// mockGoalTurnRunner is a configurable stand-in for the Conductor turn. It
// simulates the agent's behaviour per turn: optionally making tool calls
// (reported as toolCallCount) and/or ending the turn via `finish` (reported
// as an ExecutionStatusSuccess result carrying the finish report as Output).
// The turnFinishes/turnCalls slices are indexed by turn (1-based), defaulting
// to a no-op idle turn when exhausted.
type mockGoalTurnRunner struct {
	turnFinishes []string // finish report for turn N (1-based); empty/absent = the turn ran out of steps without finishing
	turnCalls    []int    // tool-call count to report on turn N (1-based)
	// turnErrs, when a non-nil entry exists for a turn (1-based), makes that
	// turn return the error — simulating an LLM/provider/transport or execution
	// failure. errAllTurns, when true, makes EVERY turn return a generic error.
	turnErrs    []error
	errAllTurns bool
	// pauseAtTurn, when > 0, makes that turn (1-based) return a paused
	// ExecutionResult — simulating the universal pause signal tripping the
	// conductor's executor mid-turn (ExecutionStatusPaused).
	pauseAtTurn int
	// onTurn, when set, is invoked at the end of every turn — the hook a test
	// uses to change the world between turns (e.g. cancel the context after a
	// turn so the loop's next top-of-loop check observes it).
	onTurn func(turn int)
	calls  int
}

func (m *mockGoalTurnRunner) run(
	ctx context.Context,
	turn int,
	_ string,
	_ conductor.Blackboard,
	_ []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	_ conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	m.calls++
	// Report the configured tool-call count (default 0 = idle).
	toolCalls := 0
	if turn-1 < len(m.turnCalls) {
		toolCalls = m.turnCalls[turn-1]
	}
	if m.onTurn != nil {
		defer m.onTurn(turn)
	}
	// Simulate a turn error (an LLM/provider/transport or execution failure).
	if m.errAllTurns {
		return toolCalls, &conductor.ExecutionResult{Status: conductor.ExecutionStatusFailed}, errors.New("turn failed: provider unavailable")
	}
	if turn-1 < len(m.turnErrs) && m.turnErrs[turn-1] != nil {
		return toolCalls, &conductor.ExecutionResult{Status: conductor.ExecutionStatusFailed}, m.turnErrs[turn-1]
	}
	// Simulate the conductor pausing mid-turn at the configured turn.
	if m.pauseAtTurn > 0 && turn == m.pauseAtTurn {
		return toolCalls, &conductor.ExecutionResult{Status: conductor.ExecutionStatusPaused}, nil
	}
	// A configured report ends the turn via `finish` (the executor terminal);
	// absent/empty = the turn ran out of its step budget without finishing.
	if turn-1 < len(m.turnFinishes) && m.turnFinishes[turn-1] != "" {
		return toolCalls, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: m.turnFinishes[turn-1]}, nil
	}
	return toolCalls, &conductor.ExecutionResult{}, nil
}

// TestRunGoalTurns_FinishExitsAfterTurn1 verifies the core acceptance
// criterion: when a mock turn ends via `finish` (its report as the run
// output), the loop exits after turn 1 with Status == met — verification off
// means the claim is taken on its word.
func TestRunGoalTurns_FinishExitsAfterTurn1(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"done"},
		turnCalls:    []int{2},
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q", result.Status, goal.StatusMet)
	}
	if runner.calls != 1 {
		t.Errorf("expected exactly 1 turn, got %d", runner.calls)
	}
	if result.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1", result.TurnCount)
	}
	if result.LastVerdict == nil || result.LastVerdict.Status != "met" {
		t.Errorf("LastVerdict = %+v, want met", result.LastVerdict)
	}
	if result.LastVerdict == nil || result.LastVerdict.Reason != "done" {
		t.Errorf("LastVerdict.Reason = %+v, want the finish report \"done\"", result.LastVerdict)
	}
}

// TestRunGoalTurns_ZeroToolTurnBlockedIdle verifies the anti-spin criterion:
// a turn that makes ZERO tool calls WITHOUT finishing transitions to
// blocked_idle.
func TestRunGoalTurns_ZeroToolTurnBlockedIdle(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnCalls: []int{0}, // idle: no tools, no verdict
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "stuck"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q", result.Status, goal.StatusBlockedIdle)
	}
	if runner.calls != 1 {
		t.Errorf("expected exactly 1 turn before halt, got %d", runner.calls)
	}
}

// TestRunGoalTurns_WorkingTurnThenFinish verifies the loop continues across
// turns: a step-limited iteration WITH working tool calls and no finish does
// not terminate (and is not idle), and a subsequent turn that finishes does.
func TestRunGoalTurns_WorkingTurnThenFinish(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"", "now done"},
		turnCalls:    []int{3, 2},
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "iterate"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q", result.Status, goal.StatusMet)
	}
	if runner.calls != 2 {
		t.Errorf("expected 2 turns, got %d", runner.calls)
	}
	if result.TurnCount != 2 {
		t.Errorf("TurnCount = %d, want 2", result.TurnCount)
	}
}

// TestRunGoalTurns_TurnBudgetExhausted verifies the budget criterion: when the
// turn count reaches MaxTurns without a finished claim, the loop halts exhausted.
func TestRunGoalTurns_TurnBudgetExhausted(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnCalls: []int{1, 1}, // working but never finishing
	}
	gs := &goal.GoalState{
		Status: goal.StatusActive,
		Budget: goal.GoalBudget{MaxTurns: 2},
	}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusExhausted {
		t.Fatalf("Status = %q, want %q", result.Status, goal.StatusExhausted)
	}
	if result.TurnCount != 2 {
		t.Errorf("TurnCount = %d, want 2", result.TurnCount)
	}
}

// TestRunGoalTurns_PausedMidTurnBreaks verifies the pause criterion under the
// universal (conductor-level) pause mechanism: when a turn's conductor run is
// paused mid-turn, it returns ExecutionStatusPaused, and the loop breaks
// WITHOUT changing the goal status — the goal stays ACTIVE so resume
// re-enters and continues the interrupted turn. (The former top-of-turn
// signal poll was removed; pausing now trips at a step boundary inside the
// conductor.)
func TestRunGoalTurns_PausedMidTurnBreaks(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnCalls:   []int{1}, // turn 1 makes progress before pausing
		pauseAtTurn: 1,        // turn 1's conductor returns ExecutionStatusPaused
	}
	gs := &goal.GoalState{Status: goal.StatusActive}
	bb := conductor.NewMapBlackboard()

	result, paused := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusActive {
		t.Fatalf("Status = %q, want %q (goal stays active on pause)", result.Status, goal.StatusActive)
	}
	if !paused {
		t.Errorf("paused = false, want true (mid-turn pause must surface to goalLoopResult)")
	}
	if runner.calls != 1 {
		t.Errorf("expected 1 turn (paused mid-turn 1), got %d", runner.calls)
	}
	if result.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1", result.TurnCount)
	}
}

// TestRunGoalTurns_FinishWithoutWorkAfterRejectIsBlockedIdle verifies the
// anti-spin v2 rule: a finish with ZERO working tool calls immediately after
// a REJECTED claim halts as blocked_idle instead of burning the remaining
// turns re-submitting the same no-work report. Turn 1 finishes with work and
// is rejected; turn 2 re-finishes without doing anything in between.
func TestRunGoalTurns_FinishWithoutWorkAfterRejectIsBlockedIdle(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: false, Reason: "condition does not hold", DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "claimed done again"},
		turnCalls:    []int{2, 0}, // turn 2 re-finishes with NO work between
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q (a no-work re-finish after a reject is a spin loop)", result.Status, goal.StatusBlockedIdle)
	}
	if runner.calls != 2 {
		t.Errorf("expected 2 agent turns (claim, then the spin re-finish), got %d", runner.calls)
	}
}

// TestRunGoalTurns_FinishWithWorkAfterRejectRetriesVerification pins the
// contrast: the anti-spin v2 rule is scoped to a NO-WORK re-finish. A finish
// with real work between the reject and the re-finish goes back through the
// verification gate (the verifier runs again), not to blocked_idle.
func TestRunGoalTurns_FinishWithWorkAfterRejectRetriesVerification(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{Confirmed: false, Reason: "condition does not hold yet", DeclaredAt: time.Now()}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "condition now holds", DeclaredAt: time.Now()}, nil
	}

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "fixed and re-checked"},
		turnCalls:    []int{2, 3}, // turn 2 does real work before re-finishing
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (a worked re-finish passes the verification gate)", result.Status, goal.StatusMet)
	}
	if verifierCalls != 2 {
		t.Errorf("verifier called %d times, want 2 (one per finish report)", verifierCalls)
	}
	if runner.calls != 2 {
		t.Errorf("expected 2 agent turns, got %d", runner.calls)
	}
}

// TestRunGoalTurns_RejectionFindingsThreadThrough pins the structured-findings
// data flow END-TO-END: a verifier reject carrying findings (1) journals them
// on the GoalState — persisted with the goal state (the JSON round-trip is
// pinned in core/goal/types_test.go) and restored on resume; (2) renders them
// as the verdict message's numbered checklist in the accumulated trajectory —
// the addressable fix list the next iteration sees; and (3) carries them in
// the goal_verdict payload and every goal_status snapshot's journal.
func TestRunGoalTurns_RejectionFindingsThreadThrough(t *testing.T) {
	emitter := &goalStatusCaptureEmitter{}
	o := newVerificationTestOrchestrator()
	o.emitter = emitter
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		if verifierCalls == 1 {
			return &tools.VerificationOutcome{
				Confirmed: false,
				Reason:    "the empty-query path fails",
				Findings: []goal.GoalFinding{
					{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
					{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
				},
				DeclaredAt: time.Now(),
			}, nil
		}
		return &tools.VerificationOutcome{Confirmed: true, Reason: "green", DeclaredAt: time.Now()}, nil
	}

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"claimed done", "fixed and re-checked"},
		turnCalls:    []int{2, 3},
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "search works"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want met (second claim confirmed)", result.Status)
	}
	if verifierCalls != 2 {
		t.Errorf("verifier called %d times, want 2 (reject, then confirm)", verifierCalls)
	}

	// (1) The journal entry carries the outcome's findings verbatim — the
	// persisted rejection is structured, not prose-only.
	if len(result.Rejections) != 1 {
		t.Fatalf("len(Rejections) = %d, want 1", len(result.Rejections))
	}
	journalFindings := result.Rejections[0].Findings
	if len(journalFindings) != 2 || journalFindings[0].ID != "F1" || journalFindings[1].ID != "F2" {
		t.Fatalf("journal findings = %+v, want the outcome's F1/F2 verbatim", journalFindings)
	}
	if journalFindings[0].Expected != "200 with an empty result set" || journalFindings[1].Expected != "" {
		t.Errorf("journal findings = %+v, want expected preserved verbatim", journalFindings)
	}

	// (2) The trajectory's verdict message (user role, between the two
	// answers) renders the numbered checklist with ids.
	if len(result.Conversation) != 3 {
		t.Fatalf("Conversation = %d entries, want 3 (answer, verdict message, answer), got %+v", len(result.Conversation), result.Conversation)
	}
	verdictMsg := result.Conversation[1]
	if verdictMsg.Role != "user" {
		t.Fatalf("Conversation[1].Role = %q, want user (the verdict message)", verdictMsg.Role)
	}
	for _, want := range []string{"1. [F1] returns 500 on an empty query (api/search.go)", "2. [F2] no test pins the empty-query behavior"} {
		if !strings.Contains(verdictMsg.Content, want) {
			t.Errorf("verdict message missing %q:\n%s", want, verdictMsg.Content)
		}
	}

	// (3) The goal_verdict payload carries the findings array and the
	// checklist text — and the adjudication is journaled for EVERY verdict
	// (ADR-161 D5): the rejection first, then the `met` card for the
	// confirmed second claim (same payload shape, same deterministic id
	// family — the pinned "met" card replaces the former status notice).
	if len(emitter.verdicts) != 2 {
		t.Fatalf("GoalVerdict emissions = %d, want 2 (not_met, then met)", len(emitter.verdicts))
	}
	v := emitter.verdicts[0]
	if got := v["verdict"]; got != "not_met" {
		t.Errorf("first goal_verdict verdict = %v, want not_met", got)
	}
	if got, ok := v["findings"].([]goal.GoalFinding); !ok || len(got) != 2 || got[0].ID != "F1" {
		t.Errorf("goal_verdict findings = %v (%T), want two findings starting F1", v["findings"], v["findings"])
	}
	if text, _ := v["text"].(string); !strings.Contains(text, "1. [F1]") {
		t.Errorf("goal_verdict text missing the checklist: %q", text)
	}
	met := emitter.verdicts[1]
	if got := met["verdict"]; got != "met" {
		t.Errorf("second goal_verdict verdict = %v, want met (a confirmed claim is adjudicated too)", got)
	}
	if got := met["attempt"]; got != 2 {
		t.Errorf("met goal_verdict attempt = %v, want 2 (the adjudicated turn)", got)
	}
	if text, _ := met["text"].(string); !strings.Contains(text, "confirmed attempt 2") || !strings.Contains(text, "green") {
		t.Errorf("met goal_verdict text = %q, want the confirmation message carrying the verifier's reason", text)
	}

	// And every goal_status snapshot's journal entry carries them (the final
	// met snapshot included — the journal rides every snapshot so the goal
	// store rebuilds it on reload).
	var lastWithJournal map[string]any
	for _, s := range emitter.statuses {
		if s["rejections"] != nil {
			lastWithJournal = s
		}
	}
	if lastWithJournal == nil {
		t.Fatalf("no goal_status snapshot carried the rejection journal; snapshots: %+v", emitter.statuses)
	}
	journal, ok := lastWithJournal["rejections"].([]map[string]any)
	if !ok || len(journal) != 1 {
		t.Fatalf("goal_status rejections = %v (%T), want one journal entry", lastWithJournal["rejections"], lastWithJournal["rejections"])
	}
	if got, ok := journal[0]["findings"].([]goal.GoalFinding); !ok || len(got) != 2 || got[1].ID != "F2" {
		t.Errorf("goal_status journal findings = %v (%T), want two findings ending F2", journal[0]["findings"], journal[0]["findings"])
	}
}

// TestRunGoalTurns_FinishWithoutWorkNoPriorRejectStillVerified pins that the
// anti-spin v2 rule is REJECT-scoped: a first-turn finish with zero tool
// calls (no prior rejection) still goes to the verification gate — an
// independent verifier may legitimately confirm work done before the turn
// was counted.
func TestRunGoalTurns_FinishWithoutWorkNoPriorRejectStillVerified(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: true, Reason: "condition already holds", DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"already done before this turn"},
		turnCalls:    []int{0},
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (a no-work finish without a prior reject still reaches the verifier)", result.Status, goal.StatusMet)
	}
	if !verifier.called {
		t.Error("expected the verifier to be invoked for the finish report")
	}
}

// TestRunGoalTurns_ResumeNoWorkFinishAfterRejectReachesVerifier pins the
// anti-spin v2 resume exception: a RESUMED loop whose first turn finishes
// with zero POST-resume tool calls right after a rejected claim must NOT be
// classified as a spin — the per-invocation tally cannot see the interrupted
// turn's pre-pause work, so the zero count is a resume artifact. The claim
// goes to the verifier instead. Regression: the misclassification made every
// Resume re-halt as blocked_idle, an inescapable pause↔resume loop.
func TestRunGoalTurns_ResumeNoWorkFinishAfterRejectReachesVerifier(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifier := &recordingVerifier{
		outcome: &tools.VerificationOutcome{Confirmed: true, Reason: "condition holds (pre-pause work)", DeclaredAt: time.Now()},
	}
	o.goalVerifier = verifier.fn

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"", "fixed pre-pause; re-submitting the report"},
		turnCalls:    []int{2, 0}, // the resumed turn 2 reports zero POST-resume calls
	}
	gs := &goal.GoalState{
		Status:     goal.StatusActive,
		Condition:  "ship it",
		TurnCount:  2, // the interrupted turn (already charged pre-pause)
		Rejections: []goal.GoalRejection{{Attempt: 1, Reason: "condition does not hold", At: time.Now()}},
	}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run, withResumeContinuation())

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (the resumed claim must be adjudicated, not spin-halted)", result.Status, goal.StatusMet)
	}
	if !verifier.called {
		t.Error("expected the verifier to adjudicate the resumed finish claim")
	}
	if runner.calls != 1 {
		t.Errorf("runner.calls = %d, want 1 (only the resumed turn runs)", runner.calls)
	}
}

// TestRunGoalTurns_ResumeSpinExemptionIsOneTurnBounded pins that the
// anti-spin v2 resume exemption is bounded to the FIRST resumed turn: when
// the verifier rejects the resumed claim (the journal grows) and the NEXT
// turn again finishes with zero working tool calls, the spin rule re-arms
// and halts as blocked_idle — one adjudication per resume, not an unguarded
// spin.
func TestRunGoalTurns_ResumeSpinExemptionIsOneTurnBounded(t *testing.T) {
	o := newVerificationTestOrchestrator()
	verifierCalls := 0
	o.goalVerifier = func(_ context.Context, _ *goal.GoalState, _ *goal.Verdict, _, _ string, _ conductor.Blackboard, _ []sdktools.ToolDescriptor, _ conductorDeps) (*tools.VerificationOutcome, error) {
		verifierCalls++
		return &tools.VerificationOutcome{Confirmed: false, Reason: "condition still does not hold", DeclaredAt: time.Now()}, nil
	}

	runner := &mockGoalTurnRunner{
		turnFinishes: []string{"", "claim again", "claim again"},
		turnCalls:    []int{2, 0, 0},
	}
	gs := &goal.GoalState{
		Status:     goal.StatusActive,
		Condition:  "ship it",
		TurnCount:  2,
		Rejections: []goal.GoalRejection{{Attempt: 1, Reason: "condition does not hold", At: time.Now()}},
	}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(context.Background(), "msg", bb, nil, "", nil, gs, runner.run, withResumeContinuation())

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q (a second no-work finish must re-trip the spin rule)", result.Status, goal.StatusBlockedIdle)
	}
	if verifierCalls != 1 {
		t.Errorf("verifierCalls = %d, want 1 (the exempted resumed claim is adjudicated once)", verifierCalls)
	}
	if runner.calls != 2 {
		t.Errorf("runner.calls = %d, want 2 (the resumed turn, then the spin re-finish)", runner.calls)
	}
}

// TestRunGoalTurns_TurnErrorHaltsAsResumableFailure verifies the core acceptance
// criterion: a turn that ERRORS (LLM/provider/transport or execution failure)
// must NOT be misclassified as an idle turn (blocked_idle). The loop retries a
// bounded number of times, then halts leaving the goal ACTIVE (non-terminal) so
// the task is a resumable failure, recording the reason on gs.LastError.
func TestRunGoalTurns_TurnErrorHaltsAsResumableFailure(t *testing.T) {
	o := newGoalTestOrchestrator()
	// Idle tool/verdict shape: 0 tool calls and no verdict — exactly the shape
	// the anti-spin check would otherwise turn into blocked_idle.
	runner := &mockGoalTurnRunner{errAllTurns: true}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, paused := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusActive {
		t.Fatalf("Status = %q, want %q (an errored turn must not be terminal, blocked_idle, or partial)", result.Status, goal.StatusActive)
	}
	if result.Status == goal.StatusBlockedIdle {
		t.Fatalf("Status = %q — an errored turn must never become blocked_idle", result.Status)
	}
	if paused {
		t.Error("paused = true, want false (an error is not a cooperative pause)")
	}
	if result.LastError == "" {
		t.Error("LastError is empty, want the turn error reason so goalLoopResult can surface it")
	}
	// The bounded retry: 1 initial attempt + goalTurnMaxErrorRetries retries.
	if want := 1 + goalTurnMaxErrorRetries; runner.calls != want {
		t.Errorf("turn attempts = %d, want %d (bounded retry)", runner.calls, want)
	}
}

// TestRunGoalTurns_TurnErrorRetriesThenRecovers verifies the bounded retry
// actually retries: a transient turn error is followed by a later turn that
// succeeds, so the loop recovers in place instead of halting.
func TestRunGoalTurns_TurnErrorRetriesThenRecovers(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		// Turn 1 errors; turn 2 finishes.
		turnErrs:     []error{errors.New("transient provider error")},
		turnFinishes: []string{"", "recovered"},
		turnCalls:    []int{0, 2},
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (the retry must let the loop recover)", result.Status, goal.StatusMet)
	}
	if runner.calls != 2 {
		t.Errorf("turn attempts = %d, want 2 (one error retried, then a finished turn)", runner.calls)
	}
	if result.LastError != "" {
		t.Errorf("LastError = %q, want empty after a clean turn", result.LastError)
	}
}

// TestRunGoalTurns_ErroredTurnIsNotAFinish verifies the error branch runs
// BEFORE the finish logic: a turn that errors is retried and halted active —
// its would-be finish report can never terminate the goal as met, and the
// goal never flips to blocked_idle.
func TestRunGoalTurns_ErroredTurnIsNotAFinish(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		// Every turn would finish — but every turn errors, and the error wins.
		errAllTurns:  true,
		turnFinishes: []string{"done"},
		turnCalls:    []int{2},
	}
	gs := &goal.GoalState{Status: goal.StatusActive}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusActive {
		t.Fatalf("Status = %q, want %q (an errored turn's finish report must not win)", result.Status, goal.StatusActive)
	}
	if result.Status == goal.StatusBlockedIdle {
		t.Fatal("an errored turn must never become blocked_idle")
	}
	if result.Status == goal.StatusMet {
		t.Fatal("an errored turn must never terminate the goal as met")
	}
	if result.LastVerdict != nil {
		t.Errorf("LastVerdict = %+v, want nil (an errored turn produces no finish claim)", result.LastVerdict)
	}
}

// TestRunGoalTurns_IdleTurnWithoutErrorIsBlockedIdle pins the contrast with the
// turn-error cases: a genuinely idle turn (0 tool calls, no finish, NO error)
// still halts as blocked_idle.
func TestRunGoalTurns_IdleTurnWithoutErrorIsBlockedIdle(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{turnCalls: []int{0}} // no error
	gs := &goal.GoalState{Status: goal.StatusActive}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q (an idle turn with no error still goes blocked_idle)", result.Status, goal.StatusBlockedIdle)
	}
	if result.LastError != "" {
		t.Errorf("LastError = %q, want empty (no error occurred)", result.LastError)
	}
	if runner.calls != 1 {
		t.Errorf("turn attempts = %d, want 1 (no retry without an error)", runner.calls)
	}
}

// ----------------------------------------------------------------------------
// Issue #94 regression tests: resume continuity
// ----------------------------------------------------------------------------

// TestRunGoalTurns_ResumeToleratesIdleFirstTurn is the Issue #94 AC1 regression:
// a resumed loop whose FIRST turn looks idle (zero tool calls, no finish — the
// resume-artifact shape) must NOT halt as blocked_idle. It continues, and the
// goal is reached on the next turn.
func TestRunGoalTurns_ResumeToleratesIdleFirstTurn(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{
		turnCalls:    []int{0, 3},            // turn 1: idle; turn 2: works
		turnFinishes: []string{"", "ok now"}, // turn 2 finishes
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", TurnCount: 1, Budget: goal.GoalBudget{MaxTurns: 5}}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run, withResumeContinuation(),
	)

	if result.Status == goal.StatusBlockedIdle {
		t.Fatalf("Status = blocked_idle — an idle first RESUMED turn must be tolerated, not halt the loop")
	}
	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (the loop must continue past the idle resumed turn)", result.Status, goal.StatusMet)
	}
	if runner.calls != 2 {
		t.Errorf("runner.calls = %d, want 2 (idle turn tolerated, then met)", runner.calls)
	}
}

// TestRunGoalTurns_FreshIdleFirstTurnStillBlockedIdle pins the contrast: the SAME
// idle-turn shape on a FRESH (non-resumed) run still halts as blocked_idle — the
// Issue #94 tolerance is scoped to a resume re-entry only.
func TestRunGoalTurns_FreshIdleFirstTurnStillBlockedIdle(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{turnCalls: []int{0}}
	gs := &goal.GoalState{Status: goal.StatusActive, TurnCount: 1, Budget: goal.GoalBudget{MaxTurns: 5}}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run, // no resume option
	)

	if result.Status != goal.StatusBlockedIdle {
		t.Fatalf("Status = %q, want %q (a fresh idle turn still halts)", result.Status, goal.StatusBlockedIdle)
	}
}

// TestRunGoalTurns_ResumeContinuesInterruptedTurnWithoutRecharge is the Issue #94
// AC2 regression: the first resumed turn CONTINUES the interrupted turn — it
// re-uses gs.TurnCount (no extra budgeted turn burned) and the loop then advances
// normally.
func TestRunGoalTurns_ResumeContinuesInterruptedTurnWithoutRecharge(t *testing.T) {
	o := newGoalTestOrchestrator()
	var seen []int
	runner := &mockGoalTurnRunner{
		turnCalls: []int{1, 1, 1, 1},
		turnFinishes: []string{
			"",
			"",
			"", // step-limited iterations keep working
			"done",
		},
		onTurn: func(turn int) { seen = append(seen, turn) },
	}
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", TurnCount: 3, Budget: goal.GoalBudget{MaxTurns: 4}}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run, withResumeContinuation(),
	)

	if len(seen) == 0 || seen[0] != 3 {
		t.Fatalf("observed turns = %v, want the first resumed turn to be 3 (the interrupted turn, not re-charged)", seen)
	}
	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q", result.Status, goal.StatusMet)
	}
}

// TestRunGoalTurns_ResumeIdleWithNoBudgetHeadroomExhausts verifies the tolerance
// is bounded by the budget: an idle resumed turn with NO headroom (TurnCount ==
// MaxTurns) terminates as exhausted rather than being tolerated (which would let
// repeated resumes spin).
func TestRunGoalTurns_ResumeIdleWithNoBudgetHeadroomExhausts(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{turnCalls: []int{0}}
	gs := &goal.GoalState{Status: goal.StatusActive, TurnCount: 2, Budget: goal.GoalBudget{MaxTurns: 2}}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run, withResumeContinuation(),
	)

	if result.Status != goal.StatusExhausted {
		t.Fatalf("Status = %q, want %q (no budget headroom on a resumed idle turn)", result.Status, goal.StatusExhausted)
	}
}

// TestGoalLoopResult_BlockedIdleIsSuspensionNotFailure is the Issue #94 AC3
// regression: a blocked_idle goal halt maps to a resumable SUSPENSION
// (ExecutionStatusPaused), never to a failure — so the session is not painted
// failed and no task_failed_resumable banner is produced.
func TestGoalLoopResult_BlockedIdleIsSuspensionNotFailure(t *testing.T) {
	o := newGoalTestOrchestrator()
	res := o.goalLoopResult("out", conductor.NewMapBlackboard(), nil, goal.StatusBlockedIdle, "cond", false, nil)
	if res == nil {
		t.Fatal("goalLoopResult returned nil")
	}
	if res.Status != conductor.ExecutionStatusPaused {
		t.Fatalf("Status = %q, want %q (blocked_idle is a resumable suspension, not a failure)", res.Status, conductor.ExecutionStatusPaused)
	}
}

// TestResolveGoalBudget verifies the turn-only resolution: a non-zero
// override sets MaxTurns; nil or a zero MaxTurns means unlimited.
func TestResolveGoalBudget(t *testing.T) {
	t.Run("nil override is unlimited", func(t *testing.T) {
		got := resolveGoalBudget(nil)
		if !got.IsUnlimited() {
			t.Errorf("got %+v, want unlimited", got)
		}
	})
	t.Run("override wins for set turns", func(t *testing.T) {
		ovr := &goal.GoalBudget{MaxTurns: 2}
		got := resolveGoalBudget(ovr)
		if got.MaxTurns != 2 {
			t.Errorf("MaxTurns = %d, want 2 (overridden)", got.MaxTurns)
		}
	})
	t.Run("zero override is unlimited", func(t *testing.T) {
		ovr := &goal.GoalBudget{MaxTurns: 0}
		got := resolveGoalBudget(ovr)
		if !got.IsUnlimited() {
			t.Errorf("got %+v, want unlimited (zero override)", got)
		}
	})
}

// TestDetectAndStripGoalMode verifies the /goal prefix detection used by the
// backend to plumb the Goal flag and the /goal:N turn budget.
func TestDetectAndStripGoalMode(t *testing.T) {
	cases := []struct {
		name      string
		input     string
		wantMsg   string
		wantGoal  bool
		wantTurns int
	}{
		{"plain goal command", "/goal make tests pass", "make tests pass", true, 0},
		{"goal at end", "/goal", "", true, 0},
		{"budgeted command", "/goal:5 ship the release", "ship the release", true, 5},
		{"budget without message", "/goal:3", "", true, 3},
		{"budget leading zeros", "/goal:007 x", "x", true, 7},
		{"budget tab boundary", "/goal:5\tx", "x", true, 5},
		// Invalid budget forms are inert: no activation, text verbatim.
		{"zero budget", "/goal:0 ship it", "/goal:0 ship it", false, 0},
		{"colon without number", "/goal: ship it", "/goal: ship it", false, 0},
		{"non-numeric budget", "/goal:abc ship it", "/goal:abc ship it", false, 0},
		{"space after colon", "/goal: 5 ship it", "/goal: 5 ship it", false, 0},
		{"overflow budget", "/goal:99999999999999999999 x", "/goal:99999999999999999999 x", false, 0},
		{"budget glued to word", "/goal:12more", "/goal:12more", false, 0},
		{"no goal prefix", "make tests pass", "make tests pass", false, 0},
		{"does not match goals-report", "/goals-report run", "/goals-report run", false, 0},
		{"digits glued to bare goal", "/goal5 and count", "/goal5 and count", false, 0},
		// Note: the backend preprocesses (trims) the message before detection,
		// so /goal must be at the start; leading whitespace is not matched.
		{"leading whitespace not matched", "  /goal do x", "  /goal do x", false, 0},
		{"mid-text budget not matched", "do /goal:5 now", "do /goal:5 now", false, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// DetectAndStripGoalMode matches against the raw text; trim for
			// the leading-spaces case consistency.
			gotMsg, gotGoal, gotTurns := DetectAndStripGoalMode(tc.input)
			if gotGoal != tc.wantGoal {
				t.Errorf("isGoal = %v, want %v", gotGoal, tc.wantGoal)
			}
			if gotMsg != tc.wantMsg {
				t.Errorf("cleaned = %q, want %q", gotMsg, tc.wantMsg)
			}
			if gotTurns != tc.wantTurns {
				t.Errorf("budgetTurns = %d, want %d", gotTurns, tc.wantTurns)
			}
		})
	}
}

// TestCountingToolExec_Counts verifies the anti-spin counting wrapper tallies
// Execute calls.
func TestCountingToolExec_Counts(t *testing.T) {
	noop := &noopToolExec{}
	counter := &turnUsageCounter{}
	wrapped := &countingToolExec{inner: noop, counter: counter}
	for i := 0; i < 3; i++ {
		if _, err := wrapped.Execute(context.Background(), "read_file", json.RawMessage(`{}`)); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
	}
	if counter.toolCalls.Load() != 3 {
		t.Errorf("toolCalls = %d, want 3", counter.toolCalls.Load())
	}
}

// noopToolExec is a minimal ToolExecutor for testing the counting wrapper.
type noopToolExec struct{}

func (n *noopToolExec) Execute(_ context.Context, _ string, _ json.RawMessage) (sdktools.ToolResult, error) {
	return sdktools.ToolResult{Content: "ok"}, nil
}
func (n *noopToolExec) GetToolSource(_ string) string { return "test" }
func (n *noopToolExec) IsToolUntrusted(_ string) bool { return false }
func (n *noopToolExec) CacheStrategy(_ context.Context, _ string, _ json.RawMessage) sdktools.CacheMode {
	return sdktools.CacheModeDefault
}

// ----------------------------------------------------------------------------
// resumeGoalLoop unit tests (acceptance criterion #3: a paused goal resumes
// into the goal loop with executor steps re-seeded)
// ----------------------------------------------------------------------------

// goalSeedRecorder is a turn runner that captures the deps it receives so the
// test can assert the resumed trajectory was seeded into the executor on turn 1.
// It finishes on turn 1 so the loop exits after one turn.
type goalSeedRecorder struct {
	mu        sync.Mutex
	turns     int
	turn1Deps conductorDeps
}

func (r *goalSeedRecorder) run(
	_ context.Context,
	turn int,
	_ string,
	_ conductor.Blackboard,
	_ []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	deps conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	r.mu.Lock()
	r.turns++
	// Capture the deps of the FIRST resumed turn. The turn counter continues
	// from gs.TurnCount (so the first resumed turn is not necessarily 1); a
	// once-capture handles that regardless of the absolute turn number.
	if r.turns == 1 {
		r.turn1Deps = deps
	}
	r.mu.Unlock()
	// End the turn via finish so the loop exits after this turn.
	return 2, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "resumed goal met"}, nil
}

// TestResumeGoalLoop_PausedResumesAndSeedsSteps is the acceptance test: a
// paused GoalState is re-activated, the goal loop re-enters (turn runner
// called), and the prior trajectory (resumeSteps) is seeded into the executor
// deps on turn 1.
func TestResumeGoalLoop_PausedResumesAndSeedsSteps(t *testing.T) {
	o := newGoalTestOrchestrator()
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	seedSteps := []agent.Step{
		{Thought: "prior turn 1", Observation: "did something"},
		{Thought: "prior turn 2", Observation: "did more"},
	}
	pausedGS := &goal.GoalState{
		Condition:    "ship the feature",
		VerifyClause: "go test ./...",
		Budget:       goal.GoalBudget{MaxTurns: 10},
		TurnCount:    2,
		Status:       goal.StatusActive, // paused goals stay active
		CreatedAt:    time.Now(),
	}
	bb := conductor.NewMapBlackboard()
	routing := &router.RoutingDecision{Domain: "general", Complexity: 3}

	result, err := o.resumeGoalLoop(
		context.Background(), "resume the goal", bb, nil, "", routing, pausedGS, seedSteps, "", "",
	)
	if err != nil {
		t.Fatalf("resumeGoalLoop failed: %v", err)
	}

	// The loop re-entered (turn runner called exactly once before the met verdict).
	if recorder.turns != 1 {
		t.Fatalf("expected turn runner called once, got %d", recorder.turns)
	}

	// The resumed trajectory was seeded into turn 1's executor deps.
	recorder.mu.Lock()
	gotDeps := recorder.turn1Deps
	recorder.mu.Unlock()
	if len(gotDeps.resumeSteps) != len(seedSteps) {
		t.Fatalf("expected %d seeded resumeSteps on turn 1, got %d", len(seedSteps), len(gotDeps.resumeSteps))
	}
	if gotDeps.resumeSteps[0].Thought != seedSteps[0].Thought {
		t.Errorf("seeded step[0].Thought = %q, want %q", gotDeps.resumeSteps[0].Thought, seedSteps[0].Thought)
	}

	// The paused goal was re-activated and then marked met by the verdict.
	if result.Status != conductor.ExecutionStatusSuccess {
		t.Errorf("result status = %q, want success", result.Status)
	}
}

// TestResumeGoalLoop_ActiveGoalResumes verifies a still-active (non-paused)
// goal also re-enters the loop — both non-terminal statuses resume.
func TestResumeGoalLoop_ActiveGoalResumes(t *testing.T) {
	o := newGoalTestOrchestrator()
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	activeGS := &goal.GoalState{
		Condition: "active goal",
		Status:    goal.StatusActive,
		CreatedAt: time.Now(),
	}
	bb := conductor.NewMapBlackboard()
	routing := &router.RoutingDecision{Domain: "general", Complexity: 3}

	result, err := o.resumeGoalLoop(
		context.Background(), "continue", bb, nil, "", routing, activeGS, nil, "", "",
	)
	if err != nil {
		t.Fatalf("resumeGoalLoop failed: %v", err)
	}
	if recorder.turns != 1 {
		t.Fatalf("expected turn runner called once for active goal, got %d", recorder.turns)
	}
	if result.Status != conductor.ExecutionStatusSuccess {
		t.Errorf("result status = %q, want success", result.Status)
	}
}

// TestResumeGoalLoop_TurnErrorSurfacesResumableFailure is the end-to-end
// acceptance test for the errored-turn contract on the resume path: a goal
// whose turns keep erroring returns a RESUMABLE FAILURE (ExecutionStatusFailed,
// not "partial" and never blocked_idle), leaves the goal non-terminal (active)
// so a later Resume re-enters the loop, and carries the concrete error reason
// as the output. A subsequent resume with a healthy turn runner then recovers.
func TestResumeGoalLoop_TurnErrorSurfacesResumableFailure(t *testing.T) {
	o := newGoalTestOrchestrator()
	o.goalTurnRunner = (&mockGoalTurnRunner{errAllTurns: true}).run

	gs := &goal.GoalState{
		Condition: "ship it",
		Status:    goal.StatusActive,
		CreatedAt: time.Now(),
	}
	bb := conductor.NewMapBlackboard()
	routing := &router.RoutingDecision{Domain: "general", Complexity: 3}

	result, err := o.resumeGoalLoop(
		context.Background(), "continue", bb, nil, "", routing, gs, nil, "", "",
	)
	if err != nil {
		t.Fatalf("resumeGoalLoop returned error: %v", err)
	}
	if result.Status != conductor.ExecutionStatusFailed {
		t.Fatalf("result.Status = %q, want %q (a resumable failure — never partial/blocked_idle)", result.Status, conductor.ExecutionStatusFailed)
	}
	if !strings.Contains(result.Output, "provider unavailable") {
		t.Errorf("result.Output = %q, want it to carry the turn error reason", result.Output)
	}
	// The goal stays non-terminal (active) so Resume re-enters the loop.
	if gs.Status != goal.StatusActive {
		t.Errorf("goal status = %q, want %q (non-terminal, so Resume re-enters)", gs.Status, goal.StatusActive)
	}
	if gs.LastError == "" {
		t.Error("gs.LastError is empty, want the recorded turn error")
	}

	// Resume recovers: with a healthy turn runner the loop re-enters and reaches
	// "met" — the goal was left active, so the `for gs.Status == active` guard
	// enters directly.
	o.goalTurnRunner = (&goalSeedRecorder{}).run
	recovered, err := o.resumeGoalLoop(
		context.Background(), "continue", bb, nil, "", routing, gs, nil, "", "",
	)
	if err != nil {
		t.Fatalf("second resumeGoalLoop returned error: %v", err)
	}
	if recovered.Status != conductor.ExecutionStatusSuccess {
		t.Errorf("recovered.Status = %q, want %q (Resume must recover the errored goal)", recovered.Status, conductor.ExecutionStatusSuccess)
	}
}

// TestResume_DelegatesToGoalLoopForPausedGoal verifies that Resume threads a
// non-terminal goal state into resumeGoalLoop (the public Resume path that
// ResumeTask calls), rather than the plain Conductor path. With a mock turn
// runner installed, the goal loop runs without the full Conductor stack.
func TestResume_DelegatesToGoalLoopForPausedGoal(t *testing.T) {
	o := newGoalTestOrchestrator()
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run
	// A tool registry is required because Resume computes availableTools before
	// branching; an empty registry is fine since the mock runner ignores tools.
	o.toolRegistry = sdktools.NewToolRegistry()

	seedSteps := []agent.Step{{Thought: "checkpoint", Observation: "prior"}}
	pausedGS := &goal.GoalState{
		Condition: "goal via resume",
		Status:    goal.StatusActive, // paused goals stay active
		CreatedAt: time.Now(),
	}
	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("resume the paused goal")

	result, err := o.Resume(
		context.Background(), bb, nil, "", seedSteps, pausedGS, "",
	)
	if err != nil {
		t.Fatalf("Resume failed: %v", err)
	}
	// The goal loop ran (turn runner invoked) and the verdict marked it met.
	if recorder.turns != 1 {
		t.Fatalf("expected goal loop turn runner called once, got %d (Resume may have taken the plain Conductor path)", recorder.turns)
	}
	recorder.mu.Lock()
	gotDeps := recorder.turn1Deps
	recorder.mu.Unlock()
	if len(gotDeps.resumeSteps) != len(seedSteps) {
		t.Fatalf("expected resumeSteps seeded into turn 1, got %d", len(gotDeps.resumeSteps))
	}
	if result.Status != conductor.ExecutionStatusSuccess {
		t.Errorf("result status = %q, want success", result.Status)
	}
}

// TestResume_FallsThroughForTerminalGoal verifies that a terminal goal state
// (e.g. met) does NOT re-enter the goal loop — Resume falls through to the
// normal Conductor path. The key assertion is that the goal turn runner is
// never called.
func TestResume_FallsThroughForTerminalGoal(t *testing.T) {
	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		executorFinishResponse("already met"),
	}}
	emitter := &spyEmitter{}
	o := newResumeTestOrchestrator(t, mockLLM, emitter, nil)
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	metGS := &goal.GoalState{Condition: "already done", Status: goal.StatusMet, CreatedAt: time.Now()}
	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("a finished goal task")

	// A terminal goal must NOT enter the goal loop; Resume falls through to the
	// plain Conductor path (which finishes via the mock LLM).
	if _, err := o.Resume(context.Background(), bb, nil, "", nil, metGS, ""); err != nil {
		t.Fatalf("Resume failed: %v", err)
	}

	if recorder.turns != 0 {
		t.Fatalf("expected goal loop NOT entered for terminal goal, but turn runner called %d times", recorder.turns)
	}
}

// ----------------------------------------------------------------------------
// defaultGoalTurnRunner regression tests (Issue #1: anti-spin count read order)
// ----------------------------------------------------------------------------

// TestDefaultGoalTurnRunner_ReadsCountAfterRun is the regression test for the
// tool-call count read-order bug. The original implementation read
// ce.counter.toolCalls BEFORE calling RunConductor; since runGoalTurns installs
// a fresh turnUsageCounter (starting at zero) each turn and countingToolExec
// only increments it DURING the run, the pre-run read always yielded 0 — making
// the anti-spin safety net non-functional in production. The fix reads the
// count AFTER RunConductor returns.
//
// This test runs the REAL defaultGoalTurnRunner over a real Conductor stack
// (mock LLM makes one tool call, then finishes) and asserts the returned count
// reflects the tool call made during the run (1), proving the count is read
// post-run, not pre-run.
func TestDefaultGoalTurnRunner_ReadsCountAfterRun(t *testing.T) {
	callIdx := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			callIdx++
			switch callIdx {
			case 1: // Executor turn 1: make one tool call (bash_exec)
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "c1",
							Name:  "bash_exec",
							Input: json.RawMessage(`{"command":"echo hi","timeout":"5s"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			case 2: // Executor turn 2: finish
				return executorFinishResponse("done"), nil
			default:
				return executorFinishResponse("done"), nil
			}
		},
	}
	emitter := &spyEmitter{}
	o := newResumeTestOrchestrator(t, mockLLM, emitter, nil)

	// Build the deps the way runGoalTurns does: buildConductorDeps then wrap
	// the tool executor in a countingToolExec backed by a fresh counter.
	counter := &turnUsageCounter{}
	deps := o.buildConductorDeps(nil, nil)
	deps.toolExec = &countingToolExec{inner: deps.toolExec, counter: counter}

	// Provide the bash_exec tool descriptor the LLM will call. The finish tool
	// is injected by the executor itself.
	availableTools := []sdktools.ToolDescriptor{
		{Name: "bash_exec", Description: "run", InputSchema: json.RawMessage(`{"type":"object"}`), Source: "test"},
	}

	bb := conductor.NewMapBlackboard()
	bb.SetOriginalRequest("goal task")
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 3)

	toolCalls, _, err := o.defaultGoalTurnRunner(
		ctx, 1, "goal task", bb, availableTools, "", nil, deps,
	)
	if err != nil {
		t.Fatalf("defaultGoalTurnRunner returned error: %v", err)
	}

	// Regression assertion: the count is read AFTER the run, so it reflects
	// the one tool call the conductor made (1), not the pre-run zero. Before
	// the fix this would have been 0 — making the anti-spin check fire on the
	// first turn and misclassifying a productive turn as blocked_idle.
	if toolCalls != 1 {
		t.Errorf("toolCalls = %d, want 1 (count must be read AFTER the run; pre-run read bug would yield 0)", toolCalls)
	}
	// Sanity: the counter was actually incremented during the run.
	if counter.toolCalls.Load() != 1 {
		t.Errorf("counter.toolCalls = %d, want 1 (the conductor should have made one tool call)", counter.toolCalls.Load())
	}
}

// TestRunGoalTurns_LoopReadsPostRunCount is the loop-level companion to the
// above: a turn runner that increments the loop-installed counter DURING its
// execution (mimicking what the real Conductor does via countingToolExec) and
// reports the post-run count. The loop must NOT misclassify this productive
// turn as blocked_idle. This guards the read-order contract at the integration
// seam where the loop feeds the anti-spin check.
func TestRunGoalTurns_LoopReadsPostRunCount(t *testing.T) {
	o := newGoalTestOrchestrator()

	// A turn runner that faithfully mimics defaultGoalTurnRunner's contract:
	// it performs work that increments the shared counter DURING the run, then
	// reads deps.toolExec.counter AFTER. The loop reads the returned count.
	countingRunner := func(
		_ context.Context,
		_ int,
		_ string,
		_ conductor.Blackboard,
		_ []sdktools.ToolDescriptor,
		_ string,
		_ []llm.Message,
		deps conductorDeps,
	) (int, *conductor.ExecutionResult, error) {
		// Simulate two tool calls happening DURING the turn (what the real
		// Conductor does via countingToolExec.Execute).
		if ce, ok := deps.toolExec.(*countingToolExec); ok {
			ce.counter.toolCalls.Add(2)
		}
		// Read AFTER the simulated run — mirroring the fixed defaultGoalTurnRunner.
		toolCalls := 0
		if ce, ok := deps.toolExec.(*countingToolExec); ok {
			toolCalls = int(ce.counter.toolCalls.Load())
		}
		// End the turn via finish so the loop exits after this turn.
		return toolCalls, &conductor.ExecutionResult{Status: conductor.ExecutionStatusSuccess, Output: "done with tool calls"}, nil
	}

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "ship it"}
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, countingRunner,
	)

	// The productive turn must be classified as MET (via the finish), NOT
	// blocked_idle. Before the fix, a pre-run read would have seen 0 tool
	// calls; combined with no finish, the anti-spin path could have
	// fired. Here the turn DOES finish, so the primary assertion is that
	// the loop reached the met path at all.
	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (productive turn must not be misclassified)", result.Status, goal.StatusMet)
	}
	if result.TurnCount != 1 {
		t.Errorf("TurnCount = %d, want 1", result.TurnCount)
	}
}

// ----------------------------------------------------------------------------
// Counting wrapper + PauseGoal + token-budget coverage tests
// ----------------------------------------------------------------------------

// TestCountingToolExec_Delegates verifies the non-Execute delegate methods pass
// through to the inner executor.
func TestCountingToolExec_Delegates(t *testing.T) {
	inner := &noopToolExec{}
	counter := &turnUsageCounter{}
	wrapped := &countingToolExec{inner: inner, counter: counter}

	if got := wrapped.GetToolSource("x"); got != "test" {
		t.Errorf("GetToolSource = %q, want test", got)
	}
	if wrapped.IsToolUntrusted("x") {
		t.Error("IsToolUntrusted = true, want false")
	}
	if got := wrapped.CacheStrategy(context.Background(), "x", nil); got != sdktools.CacheModeDefault {
		t.Errorf("CacheStrategy = %v, want CacheModeDefault", got)
	}
}

// TestPauseSession_SignalFlipsWhenSet verifies PauseSession flips the active
// pause signal so a running conductor (any mode) suspends at the next step
// boundary.
func TestPauseSession_SignalFlipsWhenSet(t *testing.T) {
	o := newGoalTestOrchestrator()
	pause := &atomic.Bool{}
	o.activePause.Store(pause)
	t.Cleanup(func() { o.activePause.Store(nil) })

	if pause.Load() {
		t.Fatal("pause signal should start false")
	}
	o.PauseSession()
	if !pause.Load() {
		t.Error("PauseSession did not set the pause signal to true")
	}
}

// TestPauseSession_NoopWithoutSignal verifies PauseSession is a safe no-op when
// no request is in flight (activePause is nil).
func TestPauseSession_NoopWithoutSignal(t *testing.T) {
	o := newGoalTestOrchestrator()
	// activePause is nil — must not panic.
	o.PauseSession()
}

// TestNewPauseChecker_ReflectsActiveSignal verifies the universal pause-checker
// closure (wired into every conductor run via buildConductorDeps) reads the
// active request's pause signal live: false until PauseSession flips it, then
// true. With no signal installed it stays false (default non-pausing).
func TestNewPauseChecker_ReflectsActiveSignal(t *testing.T) {
	o := newGoalTestOrchestrator()
	checker := o.newPauseChecker()

	// No signal installed → never pauses.
	if checker(context.Background()) {
		t.Fatal("checker should be false with no signal installed")
	}

	// Install the request signal and re-bind the checker (the closure reads
	// o.activePause live, so a fresh closure sees the installed signal).
	release := o.installPauseSignal()
	defer release()
	checker = o.newPauseChecker()
	if checker(context.Background()) {
		t.Fatal("checker should be false before PauseSession")
	}

	o.PauseSession()
	if !checker(context.Background()) {
		t.Fatal("checker should be true after PauseSession flips the signal")
	}
}

// TestRunGoalTurns_UnlimitedBudgetNotCapped verifies that an unlimited goal
// (Budget.MaxTurns == 0) is NOT subject to any internal turn ceiling: it
// iterates past the former 50-turn hard ceiling and terminates only via a
// finish. The user controls an unlimited goal via pause/stop, not a hidden cap.
func TestRunGoalTurns_UnlimitedBudgetNotCapped(t *testing.T) {
	o := newGoalTestOrchestrator()
	// More turns than the former goalLoopMaxTurns (50) hard ceiling.
	const workingTurns = 60
	finishes := make([]string, workingTurns+1)
	calls := make([]int, workingTurns+1)
	for i := range workingTurns {
		calls[i] = 1 // working, step-limited iterations — no finish yet
	}
	// Final turn finishes — the loop must reach it, not halt earlier at a
	// hidden cap.
	finishes[workingTurns] = "done"
	calls[workingTurns] = 1
	runner := &mockGoalTurnRunner{turnFinishes: finishes, turnCalls: calls}
	gs := &goal.GoalState{Status: goal.StatusActive} // unlimited budget
	bb := conductor.NewMapBlackboard()

	result, _ := o.runGoalTurns(
		context.Background(), "msg", bb, nil, "", nil, gs, runner.run,
	)
	if result.Status != goal.StatusMet {
		t.Fatalf("Status = %q, want %q (unlimited budget must not be capped before a finished turn)", result.Status, goal.StatusMet)
	}
	if result.TurnCount != workingTurns+1 {
		t.Errorf("TurnCount = %d, want %d (ran past the former ceiling)", result.TurnCount, workingTurns+1)
	}
}

// TestRunGoalTurns_ContextCancelledLeavesGoalActive verifies that a cancelled
// context (user cancel via CancelTask, or app shutdown) does NOT terminalize
// the goal — it stays active so the manager layer decides: a user cancel
// abandons the goal, a shutdown leaves it resumable. The orchestrator cannot
// distinguish the two (no access to the manager's shuttingDown flag).
func TestRunGoalTurns_ContextCancelledLeavesGoalActive(t *testing.T) {
	o := newGoalTestOrchestrator()
	runner := &mockGoalTurnRunner{turnCalls: []int{1}}
	gs := &goal.GoalState{Status: goal.StatusActive}
	bb := conductor.NewMapBlackboard()

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // pre-cancelled

	result, _ := o.runGoalTurns(ctx, "msg", bb, nil, "", nil, gs, runner.run)
	if result.Status != goal.StatusActive {
		t.Fatalf("Status = %q, want %q (cancelled context leaves goal active for the manager to decide)", result.Status, goal.StatusActive)
	}
	if runner.calls != 0 {
		t.Errorf("expected 0 turns (context cancelled before turn 1), got %d", runner.calls)
	}
}

// TestGoalLoopResult_MapsStatus verifies goalLoopResult maps goal statuses to
// execution statuses correctly.
func TestGoalLoopResult_MapsStatus(t *testing.T) {
	o := newGoalTestOrchestrator()
	bb := conductor.NewMapBlackboard()
	cases := []struct {
		status goal.GoalStatus
		want   conductor.ExecutionStatus
	}{
		{goal.StatusMet, conductor.ExecutionStatusSuccess},
		{goal.StatusExhausted, conductor.ExecutionStatusFailed},
		{goal.StatusCancelled, conductor.ExecutionStatusCancelled},
		{goal.StatusActive, conductor.ExecutionStatusPartial},
		// A blocked_idle halt is a resumable SUSPENSION, not a failure (Issue #94
		// AC3): it maps to paused so every status surface shows a resumable
		// session instead of the failed framing the former Partial mapping gave.
		{goal.StatusBlockedIdle, conductor.ExecutionStatusPaused},
	}
	for _, tc := range cases {
		result := o.goalLoopResult("out", bb, nil, tc.status, "cond", false, nil)
		if result.Status != tc.want {
			t.Errorf("goalLoopResult(%q).Status = %q, want %q", tc.status, result.Status, tc.want)
		}
	}

	// A cooperative mid-turn pause (paused=true) overrides the active→partial
	// default so the task is persisted as paused (resumable) and the manager
	// emits session_paused instead of a degraded task_complete/resumable banner.
	pausedResult := o.goalLoopResult("out", bb, nil, goal.StatusActive, "cond", true, nil)
	if pausedResult.Status != conductor.ExecutionStatusPaused {
		t.Errorf("goalLoopResult(active, paused=true).Status = %q, want %q", pausedResult.Status, conductor.ExecutionStatusPaused)
	}

	// A turn error (turnErr non-empty) on a non-terminal goal overrides the
	// active→partial default to a RESUMABLE FAILURE (failed), never "partial",
	// and carries the concrete cause as the task output.
	errResult := o.goalLoopResult("out", bb, nil, goal.StatusActive, "cond", false, errors.New("provider unavailable"))
	if errResult.Status != conductor.ExecutionStatusFailed {
		t.Errorf("goalLoopResult(active, turnErr set).Status = %q, want %q", errResult.Status, conductor.ExecutionStatusFailed)
	}
	if !strings.Contains(errResult.Output, "provider unavailable") {
		t.Errorf("goalLoopResult(active, turnErr set).Output = %q, want it to carry the error reason", errResult.Output)
	}
	// The typed cause must survive on HandleResult.Err for the session
	// manager's auto-retry classifier (errors.As on *llm.Error, ADR-065):
	// a degraded completion (nil returned error) loses the classification
	// without this. Every non-errored outcome leaves it nil.
	if errResult.Err == nil || errResult.Err.Error() != "provider unavailable" {
		t.Errorf("goalLoopResult(active, turnErr set).Err = %v, want the typed turn error", errResult.Err)
	}
	if pausedResult.Err != nil {
		t.Errorf("goalLoopResult(active, paused).Err = %v, want nil (a pause is not an error)", pausedResult.Err)
	}
}

// TestEmitGoalStatus_AllFields verifies emitGoalStatus includes verdict
// metadata when present, and surfaces the agent's verdict evidence so a
// verdict is never a bare assertion.
func TestEmitGoalStatus_AllFields(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}
	verdictEvidence := []goal.GoalEvidence{
		{Type: goal.EvidenceTypeFile, Ref: "core/x.go", Summary: "changed"},
	}
	gs := &goal.GoalState{
		Status:      goal.StatusActive,
		TurnCount:   3,
		Condition:   "ship it",
		Budget:      goal.GoalBudget{MaxTurns: 10},
		LastVerdict: &goal.Verdict{Status: "not_met", Reason: "wip", Evidence: verdictEvidence},
	}
	o.emitGoalStatus(context.Background(), gs, nil)
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	c := emitter.calls[0]
	if c.method != "GoalStatus" {
		t.Errorf("method = %q, want GoalStatus", c.method)
	}
	meta, ok := c.args[0].(map[string]any)
	if !ok {
		t.Fatalf("args[0] is %T, want map[string]any", c.args[0])
	}
	if got := meta["verdict"]; got != "not_met" {
		t.Errorf("meta[verdict] = %v, want not_met", got)
	}
	if got := meta["reason"]; got != "wip" {
		t.Errorf("meta[reason] = %v, want wip", got)
	}
	gotEvidence, ok := meta["evidence"].([]goal.GoalEvidence)
	if !ok {
		t.Fatalf("meta[evidence] is %T, want []goal.GoalEvidence", meta["evidence"])
	}
	if len(gotEvidence) != 1 || gotEvidence[0].Ref != "core/x.go" {
		t.Errorf("meta[evidence] = %+v, want one entry ref=core/x.go", gotEvidence)
	}
}

// TestEmitGoalStatus_RejectionJournalAndAttempt verifies the goal_status wire
// contract carries the rejection journal and the adjudication counter: the
// journal (one entry per rejected "met" claim, oldest first, with the
// per-attempt findings) and the attempt count (the journal's length — the
// "rejected K" progress line's K). A goal without rejections carries attempt 0
// and omits the journal key entirely.
func TestEmitGoalStatus_RejectionJournalAndAttempt(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}
	at := time.Unix(1724073600, 0)
	gs := &goal.GoalState{
		Status:    goal.StatusActive,
		TurnCount: 3,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 10},
		Rejections: []goal.GoalRejection{
			{
				Attempt: 1,
				Reason:  "build is red",
				Evidence: []goal.GoalEvidence{
					{Type: goal.EvidenceTypeCommand, Ref: "go build ./...", Summary: "fails"},
				},
				Findings: []goal.GoalFinding{
					{ID: "F1", Ref: "core/x.go", Summary: "undefined: helper", Expected: "compiles"},
					{ID: "F2", Ref: "core/x_test.go", Summary: "missing case"},
				},
				At: at,
			},
			{Attempt: 2, Reason: "tests fail", At: at.Add(time.Minute)},
		},
	}
	o.emitGoalStatus(context.Background(), gs, nil)
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	meta, ok := emitter.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("args[0] is %T, want map[string]any", emitter.calls[0].args[0])
	}
	if got := meta["attempt"]; got != 2 {
		t.Errorf("meta[attempt] = %v, want 2 (the journal length)", got)
	}
	journal, ok := meta["rejections"].([]map[string]any)
	if !ok {
		t.Fatalf("meta[rejections] is %T, want []map[string]any", meta["rejections"])
	}
	if len(journal) != 2 {
		t.Fatalf("len(journal) = %d, want 2", len(journal))
	}
	if journal[0]["attempt"] != 1 || journal[0]["reason"] != "build is red" {
		t.Errorf("journal[0] = %v, want attempt 1 / build is red", journal[0])
	}
	if journal[0]["at"] != at.UnixMilli() {
		t.Errorf("journal[0][at] = %v, want %d", journal[0]["at"], at.UnixMilli())
	}
	entryEvidence, ok := journal[0]["evidence"].([]goal.GoalEvidence)
	if !ok {
		t.Fatalf("journal[0][evidence] is %T, want []goal.GoalEvidence", journal[0]["evidence"])
	}
	if len(entryEvidence) != 1 || entryEvidence[0].Ref != "go build ./..." {
		t.Errorf("journal[0][evidence] = %+v, want one entry ref=go build ./...", entryEvidence)
	}
	// An entry without evidence omits the key (not a null placeholder).
	if _, present := journal[1]["evidence"]; present {
		t.Errorf("journal[1][evidence] should be omitted for an empty evidence slice, got %v", journal[1]["evidence"])
	}
	// Structured findings ride the journal entry additively: the same
	// []goal.GoalFinding slice the state holds, keyed under "findings".
	entryFindings, ok := journal[0]["findings"].([]goal.GoalFinding)
	if !ok {
		t.Fatalf("journal[0][findings] is %T, want []goal.GoalFinding", journal[0]["findings"])
	}
	if len(entryFindings) != 2 || entryFindings[0].ID != "F1" || entryFindings[1].ID != "F2" {
		t.Errorf("journal[0][findings] = %+v, want two findings id F1/F2", entryFindings)
	}
	if entryFindings[0].Expected != "compiles" || entryFindings[1].Expected != "" {
		t.Errorf("journal[0][findings] expected fields = %+v, want preserved verbatim", entryFindings)
	}
	// An entry without findings omits the key (additive — legacy/prose-only
	// rejections keep their exact pre-findings wire shape).
	if _, present := journal[1]["findings"]; present {
		t.Errorf("journal[1][findings] should be omitted for a findings-less rejection, got %v", journal[1]["findings"])
	}

	// No rejections: the counter is 0 and the journal key is absent (older
	// consumers treat absent/null identically — "no evidence").
	emitter2 := &spyEmitter{}
	o2 := &Orchestrator{emitter: emitter2}
	o2.emitGoalStatus(context.Background(), &goal.GoalState{
		Status:    goal.StatusActive,
		TurnCount: 1,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 5},
	}, nil)
	meta2, ok := emitter2.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter2.calls[0].args[0])
	}
	if got := meta2["attempt"]; got != 0 {
		t.Errorf("meta[attempt] = %v, want 0 for a fresh goal", got)
	}
	if _, present := meta2["rejections"]; present {
		t.Errorf("meta[rejections] should be omitted when the journal is empty, got %v", meta2["rejections"])
	}
}

// TestGoalVerdictMessageText_FindingsChecklist pins the verdict message's
// structured-findings rendering: a rejection with findings renders a NUMBERED
// checklist keyed by each finding's id — the addressable "fix F1, F2, …" list
// the next iteration works through — with the ref and the expected state per
// entry. A findings-less (prose-only) rejection keeps the legacy shape: no
// numbered entries at all.
func TestGoalVerdictMessageText_FindingsChecklist(t *testing.T) {
	r := goal.GoalRejection{
		Attempt: 2,
		Reason:  "the empty-query path fails",
		Evidence: []goal.GoalEvidence{
			{Type: goal.EvidenceTypeCommand, Ref: "go test ./...", Summary: "1 test failed"},
		},
		Findings: []goal.GoalFinding{
			{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
			{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
		},
	}
	text := goalVerdictMessageText(r)

	for _, want := range []string{
		"The independent verifier rejected attempt 2",
		"the empty-query path fails",
		"\n1. [F1] returns 500 on an empty query (api/search.go) — expected: 200 with an empty result set",
		"\n2. [F2] no test pins the empty-query behavior (api/search_test.go)",
		"\n- command go test ./... — 1 test failed",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("verdict message missing %q:\n%s", want, text)
		}
	}

	// Findings-less rejection: the legacy prose shape — no numbered entries.
	legacy := goalVerdictMessageText(goal.GoalRejection{Attempt: 1, Reason: "prose only"})
	if strings.Contains(legacy, "1. [") {
		t.Errorf("findings-less verdict message must not render a checklist, got:\n%s", legacy)
	}
	if !strings.Contains(legacy, "The independent verifier rejected attempt 1: prose only") {
		t.Errorf("findings-less verdict message lost its prose header, got:\n%s", legacy)
	}
}

// TestEmitGoalVerdict_FindingsInPayload pins the goal_verdict wire contract
// for structured findings: the payload carries the rejection's findings
// (additive — omitted for a findings-less verdict) next to the rendered
// message text, so the frontend can key per-finding UI off the array while
// the text remains the single rendering source.
func TestEmitGoalVerdict_FindingsInPayload(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}
	gs := &goal.GoalState{
		Status:    goal.StatusActive,
		TurnCount: 2,
		Condition: "search works",
		CreatedAt: time.Unix(1724073600, 0),
	}
	r := goal.GoalRejection{
		Attempt: 2,
		Reason:  "the empty-query path fails",
		Findings: []goal.GoalFinding{
			{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
			{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
		},
		At: time.Unix(1724073660, 0),
	}

	o.emitGoalVerdict(gs, r, "not_met")
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	meta, ok := emitter.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("args[0] is %T, want map[string]any", emitter.calls[0].args[0])
	}
	gotFindings, ok := meta["findings"].([]goal.GoalFinding)
	if !ok {
		t.Fatalf("meta[findings] is %T, want []goal.GoalFinding", meta["findings"])
	}
	if len(gotFindings) != 2 || gotFindings[0].ID != "F1" || gotFindings[1].ID != "F2" {
		t.Errorf("meta[findings] = %+v, want two findings id F1/F2", gotFindings)
	}
	if text, _ := meta["text"].(string); !strings.Contains(text, "1. [F1]") || !strings.Contains(text, "2. [F2]") {
		t.Errorf("meta[text] = %q, want the numbered checklist with ids", text)
	}

	// Additive: a findings-less verdict omits the key entirely.
	emitter2 := &spyEmitter{}
	o2 := &Orchestrator{emitter: emitter2}
	o2.emitGoalVerdict(gs, goal.GoalRejection{Attempt: 1, Reason: "prose only", At: time.Now()}, "not_met")
	meta2, ok := emitter2.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter2.calls[0].args[0])
	}
	if _, present := meta2["findings"]; present {
		t.Errorf("meta[findings] should be omitted for a findings-less verdict, got %v", meta2["findings"])
	}
}

// TestEmitGoalStatus_CreatedAtIdentity verifies the goal_status wire contract
// carries the per-run identity (created_at) the frontend uses to order
// snapshots across consecutive goal runs — turn counts reset per run, so a turn
// comparison alone cannot discriminate them. A zero CreatedAt (pre-field state)
// omits the key so the frontend falls back to its turn-only heuristic.
func TestEmitGoalStatus_CreatedAtIdentity(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}

	createdAt := time.Unix(1724073600, 123456789)
	gs := &goal.GoalState{
		Status:    goal.StatusActive,
		TurnCount: 1,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 5},
		CreatedAt: createdAt,
	}
	o.emitGoalStatus(context.Background(), gs, nil)
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	meta, ok := emitter.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter.calls[0].args[0])
	}
	if got := meta["created_at"]; got != createdAt.UnixMilli() {
		t.Errorf("meta[created_at] = %v, want %d", got, createdAt.UnixMilli())
	}

	// A zero CreatedAt must omit the key (older/unscheduled state) rather than
	// emit a nonsense epoch value.
	emitter2 := &spyEmitter{}
	o2 := &Orchestrator{emitter: emitter2}
	o2.emitGoalStatus(context.Background(), &goal.GoalState{
		Status:    goal.StatusActive,
		TurnCount: 1,
		Condition: "ship it",
		Budget:    goal.GoalBudget{MaxTurns: 5},
	}, nil)
	meta2, ok := emitter2.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter2.calls[0].args[0])
	}
	if _, present := meta2["created_at"]; present {
		t.Errorf("meta[created_at] should be omitted for a zero CreatedAt, got %v", meta2["created_at"])
	}
}

// TestEmitGoalStatus_VerificationConfirmed verifies that when the independent
// verifier confirmed the goal, emitGoalStatus surfaces the verifier's reason
// and evidence alongside the "confirmed" marker.
func TestEmitGoalStatus_VerificationConfirmed(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}
	verifierEvidence := []goal.GoalEvidence{
		{Type: goal.EvidenceTypeCommand, Ref: "go test ./...", Summary: "all pass"},
	}
	gs := &goal.GoalState{
		Status:      goal.StatusMet,
		TurnCount:   2,
		Condition:   "ship it",
		Budget:      goal.GoalBudget{MaxTurns: 10},
		LastVerdict: &goal.Verdict{Status: "met", Reason: "done"},
	}
	o.emitGoalStatus(context.Background(), gs, &goalVerification{
		marker:   "confirmed",
		reason:   "independent verifier: tests green",
		evidence: verifierEvidence,
	})
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	meta, ok := emitter.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter.calls[0].args[0])
	}
	if got := meta["verification"]; got != "confirmed" {
		t.Errorf("meta[verification] = %v, want confirmed", got)
	}
	if got := meta["verification_reason"]; got != "independent verifier: tests green" {
		t.Errorf("meta[verification_reason] = %v, want the verifier reason", got)
	}
	gotEvidence, ok := meta["verification_evidence"].([]goal.GoalEvidence)
	if !ok {
		t.Fatalf("meta[verification_evidence] is %T, want []goal.GoalEvidence", meta["verification_evidence"])
	}
	if len(gotEvidence) != 1 || gotEvidence[0].Ref != "go test ./..." {
		t.Errorf("meta[verification_evidence] = %+v, want one entry ref=go test ./...", gotEvidence)
	}
}

// TestEmitGoalStatus_VerifierlessMarkers: the two met paths that bypass the
// verifier carry their own honest markers — "off" for
// `goal_loop.verification: off`, "no_verifier" for the defensive nil-seam
// branch (never "confirmed": no verifier ran, so no verdict card exists and
// the frontend keeps the "Goal met" status notice). Neither carries a
// verification_reason/evidence, and an unknown marker is not serialized.
func TestEmitGoalStatus_VerifierlessMarkers(t *testing.T) {
	gs := &goal.GoalState{
		Status:      goal.StatusMet,
		TurnCount:   2,
		Condition:   "ship it",
		Budget:      goal.GoalBudget{MaxTurns: 10},
		LastVerdict: &goal.Verdict{Status: "met", Reason: "done"},
	}
	for _, tc := range []struct {
		marker string
		want   any
	}{
		{marker: "off", want: "off"},
		{marker: "no_verifier", want: "no_verifier"},
		{marker: "something_new", want: nil},
	} {
		emitter := &spyEmitter{}
		o := &Orchestrator{emitter: emitter}
		o.emitGoalStatus(context.Background(), gs, &goalVerification{marker: tc.marker})
		if len(emitter.calls) != 1 {
			t.Fatalf("%s: expected 1 emission, got %d", tc.marker, len(emitter.calls))
		}
		meta, ok := emitter.calls[0].args[0].(map[string]any)
		if !ok {
			t.Fatalf("%s: emission args[0] is %T, want map[string]any", tc.marker, emitter.calls[0].args[0])
		}
		if got := meta["verification"]; got != tc.want {
			t.Errorf("%s: meta[verification] = %v, want %v", tc.marker, got, tc.want)
		}
		if _, has := meta["verification_reason"]; has {
			t.Errorf("%s: a verifier-less marker must not carry verification_reason", tc.marker)
		}
	}
}

// TestEmitGoalStatus_VerificationEvidenceJSONShape guards the wire contract
// between the Go emitter and the TypeScript frontend. The unit test above
// (TestEmitGoalStatus_VerificationConfirmed) asserts the raw Go value in the
// meta map; this test asserts the value survives encoding/json as a JSON array
// of {type,ref,summary} objects — exactly what crosses the Wails boundary and
// what GoalProposalPanel deserializes. If someone renames a json tag or drops
// the slice, this catches it before it ships a silent frontend regression.
func TestEmitGoalStatus_VerificationEvidenceJSONShape(t *testing.T) {
	emitter := &spyEmitter{}
	o := &Orchestrator{emitter: emitter}
	verifierEvidence := []goal.GoalEvidence{
		{Type: goal.EvidenceTypeCommand, Ref: "go test ./...", Summary: "all pass"},
	}
	gs := &goal.GoalState{
		Status:      goal.StatusMet,
		TurnCount:   2,
		Condition:   "ship it",
		Budget:      goal.GoalBudget{MaxTurns: 10},
		LastVerdict: &goal.Verdict{Status: "met", Reason: "done"},
	}
	o.emitGoalStatus(context.Background(), gs, &goalVerification{
		marker:   "confirmed",
		reason:   "independent verifier: tests green",
		evidence: verifierEvidence,
	})
	if len(emitter.calls) != 1 {
		t.Fatalf("expected 1 emission, got %d", len(emitter.calls))
	}
	meta, ok := emitter.calls[0].args[0].(map[string]any)
	if !ok {
		t.Fatalf("emission args[0] is %T, want map[string]any", emitter.calls[0].args[0])
	}

	// Serialize the whole meta map the same way the Wails bridge would before
	// pushing it over the event channel, then decode just the evidence key.
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatalf("json.Marshal(meta) failed: %v", err)
	}
	var decoded struct {
		Evidence []struct {
			Type    string `json:"type"`
			Ref     string `json:"ref"`
			Summary string `json:"summary"`
		} `json:"verification_evidence"`
	}
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal failed: %v", err)
	}
	if len(decoded.Evidence) != 1 {
		t.Fatalf("json[verification_evidence] = %d items, want 1", len(decoded.Evidence))
	}
	e := decoded.Evidence[0]
	if e.Type != goal.EvidenceTypeCommand {
		t.Errorf("json[verification_evidence][0].type = %q, want %q", e.Type, goal.EvidenceTypeCommand)
	}
	if e.Ref != "go test ./..." {
		t.Errorf("json[verification_evidence][0].ref = %q, want %q", e.Ref, "go test ./...")
	}
	if e.Summary != "all pass" {
		t.Errorf("json[verification_evidence][0].summary = %q, want %q", e.Summary, "all pass")
	}
}

// ----------------------------------------------------------------------------
// runGoalLoop integration regression (step_3): routing runs BEFORE derivation
// and the real routing flows through to derivation + turns.
// ----------------------------------------------------------------------------

const (
	// goalRoutingSkillMarker is embedded in the temp skill's body. Its presence
	// in the DERIVATION system prompt proves routeAndActivateSkills set
	// WithActiveSkills BEFORE deriveGoal built its prompt.
	goalRoutingSkillMarker = "ROUTING-BEFORE-DERIVATION-SKILL-MARKER-9f3a"
	// goalRoutingAgentsMarker is embedded in the workspace AGENTS.md. Its
	// presence in the derivation prompt proves buildSpecializedSystemPrompt
	// renders the shared prefix (AGENTS.md) under goal mode.
	goalRoutingAgentsMarker = "ROUTING-BEFORE-DERIVATION-AGENTS-MARKER-7c2e"
)

// goalRoutingSpyTurnRunner is a spy for the goal turn runner. It captures the
// ctx it receives (so the test can assert routing reached the turn loop) and
// finishes on turn 1 so runGoalTurns terminates immediately.
type goalRoutingSpyTurnRunner struct {
	mu     sync.Mutex
	calls  int
	gotCtx context.Context
}

func (s *goalRoutingSpyTurnRunner) run(
	ctx context.Context,
	_ int,
	_ string,
	_ conductor.Blackboard,
	_ []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	_ conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	s.mu.Lock()
	s.calls++
	s.gotCtx = ctx
	s.mu.Unlock()
	// Report a non-zero tool-call count so the anti-spin guard sees a
	// productive turn (the finish already terminates the loop, but this keeps
	// the assertion faithful to a real turn).
	return 2, &conductor.ExecutionResult{
		Status: conductor.ExecutionStatusSuccess,
		Output: "routing-before-derivation wiring verified end-to-end",
	}, nil
}

// TestRunGoalLoop_RoutingBeforeDerivation is the headline integration
// regression for the goal-mode routing fix. It wires the full
// HandleMessage → runGoalLoop path with a temp skill (distinctive body marker),
// an AGENTS.md in the workspace, a mock goal proposer (auto-approve), and a SPY
// turn runner, then drives HandleMessage with Goal=true and asserts:
//
//  1. The DERIVATION conductor's system prompt contains the active-skill marker
//     — only possible if routeAndActivateSkills (which sets WithActiveSkills)
//     ran BEFORE deriveGoal built its prompt (the core ordering fix).
//  2. The derivation prompt also contains AGENTS.md / workspace context,
//     proving buildSpecializedSystemPrompt's shared prefix renders under goal mode.
//  3. The observed routing is the router's REAL decision (domain=code,
//     complexity=4), not the old general/3 placeholder.
//  4. The spy turn runner's ctx carries domain=code + complexity=4, proving the
//     enriched ctx reached the turn loop.
//  5. The spy turn runner was called and the goal reached StatusMet, verifying
//     the wiring end-to-end (anti-spin/termination).
//
// On the OLD code (no routeAndActivateSkills in runGoalLoop; placeholder routing
// general/3), subtests 1, 3, and 4 fail: no skill marker reaches the derivation
// prompt, no Routing event is emitted, and no routing reaches the turn ctx.
func TestRunGoalLoop_RoutingBeforeDerivation(t *testing.T) {
	// --- temp workspace with AGENTS.md (shared-prefix proof) ---
	wsDir := t.TempDir()
	agentsContent := "# Project Instructions\n" + goalRoutingAgentsMarker + "\nRun go test before committing."
	if err := os.WriteFile(filepath.Join(wsDir, "AGENTS.md"), []byte(agentsContent), 0o644); err != nil {
		t.Fatalf("write AGENTS.md: %v", err)
	}

	// --- temp skill whose body carries a distinctive marker ---
	skillDir := t.TempDir()
	const skillName = "goal-routing-skill"
	skillPath := filepath.Join(skillDir, skillName)
	if err := os.MkdirAll(skillPath, 0o755); err != nil {
		t.Fatalf("mkdir skill dir: %v", err)
	}
	skillMD := "---\nname: " + skillName + "\ndescription: Skill exercising goal-mode routing\n---\n" +
		"When activated, follow these steps. " + goalRoutingSkillMarker + "\n"
	if err := os.WriteFile(filepath.Join(skillPath, "SKILL.md"), []byte(skillMD), 0o644); err != nil {
		t.Fatalf("write SKILL.md: %v", err)
	}
	sm := skills.NewSkillManager([]string{skillDir}, nil)
	if err := sm.Scan(); err != nil {
		t.Fatalf("skill scan: %v", err)
	}

	// --- mock LLM ---
	// call 1 = router classification; call 2 = derivation conductor turn 1
	// (propose_goal tool_use); call >= 3 = finish. The derivation system prompt
	// is captured from the call-2 ChatRequest's first (system) message.
	var derivationSystemPrompt string
	callIdx := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
			callIdx++
			switch callIdx {
			case 1: // router classification
				return &llm.ChatResponse{
					Message: llm.Message{
						Role:    "assistant",
						Content: `{"domain": "code", "complexity": 4, "needs_clarification": false, "matched_skills": ["` + skillName + `"]}`,
					},
					StopReason: "end_turn",
				}, nil
			case 2: // derivation conductor turn 1 → propose_goal
				if len(req.Messages) > 0 && req.Messages[0].Role == "system" {
					derivationSystemPrompt = req.Messages[0].Content
				}
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "pg1",
							Name:  "propose_goal",
							Input: json.RawMessage(`{"condition":"ship the routing-before-derivation fix","verify":"go test ./core/... passes"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			default: // derivation conductor turn >= 2 → finish
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "fn1",
							Name:  "finish",
							Input: json.RawMessage(`{"answer":"goal derived"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			}
		},
	}

	// --- registry: mock bash_exec + propose_goal (so the derivation conductor
	// can execute propose_goal; ensureProposeGoalTool also needs it registered). ---
	registry := createTestRegistry()
	registry.Register(tools.NewProposeGoalTool())

	emitter := &spyEmitter{}

	orchestrator := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        emitter,
		CircuitBreaker: defaultCircuitBreakerConfig,
		SkillManager:   sm,
	})
	// Auto-approving proposer so derivation completes without real I/O.
	orchestrator.SetGoalProposer(&mockProposer{
		response: tools.GoalProposalResponse{
			Decision:  "approve",
			Condition: "ship the routing-before-derivation fix",
			Verify:    "go test ./core/... passes",
		},
	})
	spy := &goalRoutingSpyTurnRunner{}
	orchestrator.goalTurnRunner = spy.run
	// Inject a confirming verifier so the spy's met verdict passes the
	// independent-verification gate and terminates the loop on turn 1. This test
	// exercises routing/continuation wiring, not verification — a real verifier
	// would need the full Conductor stack. Confirms every met claim immediately.
	orchestrator.goalVerifier = confirmingVerifierFn

	ctx := sdktools.WithWorkspacePath(context.Background(), wsDir)
	result, err := orchestrator.HandleMessage(ctx, "achieve the routing-before-derivation goal", "session-goal-routing", HandleOptions{Goal: true})
	if err != nil {
		t.Fatalf("HandleMessage failed: %v", err)
	}

	// --- subtests: each maps to one acceptance criterion ---

	t.Run("derivation prompt contains active-skill marker (routing ran before derivation)", func(t *testing.T) {
		if derivationSystemPrompt == "" {
			t.Fatal("derivation conductor system prompt was not captured (call 2 did not run)")
		}
		if !strings.Contains(derivationSystemPrompt, goalRoutingSkillMarker) {
			t.Errorf("derivation prompt must contain the active-skill marker %q — only possible if routeAndActivateSkills set WithActiveSkills BEFORE deriveGoal built its prompt", goalRoutingSkillMarker)
		}
	})

	t.Run("derivation prompt contains AGENTS.md/workspace shared prefix", func(t *testing.T) {
		if derivationSystemPrompt == "" {
			t.Fatal("derivation conductor system prompt was not captured")
		}
		if !strings.Contains(derivationSystemPrompt, goalRoutingAgentsMarker) {
			t.Errorf("derivation prompt must contain AGENTS.md content %q — proves buildSpecializedSystemPrompt renders the shared prefix under goal mode", goalRoutingAgentsMarker)
		}
		if !strings.Contains(derivationSystemPrompt, "## Workspace") {
			t.Error("derivation prompt should contain the shared-prefix ## Workspace section")
		}
	})

	t.Run("observed routing is the router's real decision (not placeholder)", func(t *testing.T) {
		mode, domain, complexity, ok := routingCall(emitter)
		if !ok {
			t.Fatal("no Routing event emitted — routeAndActivateSkills did not run in goal mode (old code path emitted no routing)")
		}
		if domain != "code" {
			t.Errorf("routing domain = %q (mode=%q), want code (the router's real decision, not the general placeholder)", domain, mode)
		}
		if complexity != "4" {
			t.Errorf("routing complexity = %q, want 4 (the router's real decision, not the placeholder)", complexity)
		}
	})

	t.Run("turn runner ctx carries domain and complexity", func(t *testing.T) {
		spy.mu.Lock()
		gotCtx := spy.gotCtx
		calls := spy.calls
		spy.mu.Unlock()
		if calls == 0 {
			t.Fatal("spy turn runner was never called — the goal loop did not reach runGoalTurns")
		}
		if gotCtx == nil {
			t.Fatal("spy turn runner captured a nil ctx")
		}
		if got := DomainFromContext(gotCtx); got != "code" {
			t.Errorf("DomainFromContext(turn ctx) = %q, want code", got)
		}
		if got := ComplexityFromContext(gotCtx); got != 4 {
			t.Errorf("ComplexityFromContext(turn ctx) = %d, want 4", got)
		}
	})

	t.Run("goal reached met (termination wiring end-to-end)", func(t *testing.T) {
		spy.mu.Lock()
		calls := spy.calls
		spy.mu.Unlock()
		if calls != 1 {
			t.Errorf("expected spy turn runner called exactly once (met verdict on turn 1 terminates the loop), got %d", calls)
		}
		if result == nil || result.Status != conductor.ExecutionStatusSuccess {
			got := conductor.ExecutionStatus("")
			if result != nil {
				got = result.Status
			}
			t.Errorf("HandleResult.Status = %q, want %q (StatusMet maps to success)", got, conductor.ExecutionStatusSuccess)
		}
	})
}

// TestRunGoalLoop_DerivationFailurePreservesRouting is the regression for the
// nil-routing-clobber bug: when derivation fails (the agent finishes without
// calling propose_goal), the derivation-failure path of runGoalLoop must pass
// the REAL routing decision to goalLoopResult so finalizeResult does not
// overwrite the routing persisted at the top of runGoalLoop with nil. On the
// buggy code HandleResult.RoutingDecision was nil (clobbering the persisted
// routing and forcing a full re-route on continuation); on the fixed code it
// carries the router's real decision (domain=code, complexity=4).
func TestRunGoalLoop_DerivationFailurePreservesRouting(t *testing.T) {
	wsDir := t.TempDir()

	callIdx := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			callIdx++
			switch callIdx {
			case 1: // router classification → real routing (code/4)
				return &llm.ChatResponse{
					Message: llm.Message{
						Role:    "assistant",
						Content: `{"domain": "code", "complexity": 4, "needs_clarification": false}`,
					},
					StopReason: "end_turn",
				}, nil
			default: // derivation conductor → finish WITHOUT propose_goal
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "fn1",
							Name:  "finish",
							Input: json.RawMessage(`{"answer":"done without proposing a goal"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			}
		},
	}

	registry := createTestRegistry()
	registry.Register(tools.NewProposeGoalTool())

	emitter := &spyEmitter{}

	orchestrator := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        emitter,
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	// Proposer must be non-nil so deriveGoal starts; it is never consulted
	// because the agent finishes without proposing.
	orchestrator.SetGoalProposer(&mockProposer{})

	ctx := sdktools.WithWorkspacePath(context.Background(), wsDir)
	result, err := orchestrator.HandleMessage(ctx, "achieve something", "session-derive-fail", HandleOptions{Goal: true})
	if err != nil {
		t.Fatalf("HandleMessage failed: %v", err)
	}

	// Routing ran before derivation (proves routeOrContinue executed).
	if _, domain, complexity, ok := routingCall(emitter); !ok {
		t.Fatal("no Routing event emitted — routing did not run before the failed derivation")
	} else if domain != "code" || complexity != "4" {
		t.Errorf("routing = %s/%s, want code/4", domain, complexity)
	}

	// Headline regression: the derivation-failure path must preserve the real
	// routing decision, not clobber it with nil.
	if result == nil {
		t.Fatal("HandleMessage returned nil result")
	}
	if result.RoutingDecision == nil {
		t.Fatal("RoutingDecision is nil — the derivation-failure path clobbered the persisted routing (regression)")
	}
	if result.RoutingDecision.Domain != "code" {
		t.Errorf("RoutingDecision.Domain = %q, want code", result.RoutingDecision.Domain)
	}
	if result.RoutingDecision.Complexity != 4 {
		t.Errorf("RoutingDecision.Complexity = %d, want 4", result.RoutingDecision.Complexity)
	}
}

// ----------------------------------------------------------------------------
// runGoalLoop continuation regression (step_5): goal mode activates on a
// CONTINUATION (Goal=true + TaskID != "") and the restored blackboard (with
// the prior task's inherited facts) is available to the goal loop — derivation
// runs and the turn runner sees the inherited facts.
// ----------------------------------------------------------------------------

const (
	// goalContinuationFactMarker is embedded in the restored task's facts. Its
	// presence in the spy turn runner's blackboard proves the inherited facts
	// reached the goal loop's turns.
	goalContinuationFactMarker = "INHERITED-FACT-FROM-PRIOR-TASK-2b1d"
	// goalContinuationTaskID is the restored prior task whose blackboard
	// carries the inherited fact.
	goalContinuationTaskID = "task-goal-cont-1"
)

// goalContinuationSpyTurnRunner captures the blackboard it receives so the
// test can assert the inherited facts reached the goal loop's turn runner. It
// finishes on turn 1 so runGoalTurns terminates immediately.
type goalContinuationSpyTurnRunner struct {
	mu    sync.Mutex
	calls int
	gotBB conductor.Blackboard
}

func (s *goalContinuationSpyTurnRunner) run(
	_ context.Context,
	_ int,
	_ string,
	bb conductor.Blackboard,
	_ []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	_ conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	s.mu.Lock()
	s.calls++
	s.gotBB = bb
	s.mu.Unlock()
	// Report a non-zero tool-call count so the anti-spin guard sees a
	// productive turn (the finish already terminates the loop).
	return 2, &conductor.ExecutionResult{
		Status: conductor.ExecutionStatusSuccess,
		Output: "continuation goal loop saw the inherited blackboard",
	}, nil
}

// TestRunGoalLoop_ContinuationInheritsRestoredBlackboard verifies that goal
// mode activates on a continuation (Goal=true + TaskID != "") and the restored
// blackboard (with the prior task's facts) is available to the goal loop. It
// drives the full HandleMessage → setupBlackboard (restore) → runGoalLoop path
// with a mock task store carrying an inherited fact, an auto-approving
// proposer, and a spy turn runner, then asserts:
//
//  1. setupBlackboard restored the prior task's blackboard — a MemoryRead event
//     is emitted (setupBlackboard emits it when the restored blackboard has facts).
//  2. The goal loop ran — the spy turn runner was called (on the OLD code Goal
//     && TaskID != "" fell through to route→Conductor and the spy is never hit).
//  3. The inherited fact reached the turn runner — bb.GetFacts() contains the
//     marker (derivation + every turn inherit the SAME restored blackboard).
//  4. The goal reached StatusMet end-to-end (termination wiring).
//
// On the OLD code (gate: opts.Goal && opts.TaskID == ""), HandleMessage with
// Goal=true + TaskID != "" would fall through to the normal route→Conductor
// flow, the spy turn runner would never be called, and no goal verdict would
// be declared.
func TestRunGoalLoop_ContinuationInheritsRestoredBlackboard(t *testing.T) {
	// --- restored prior task state carrying an inherited fact ---
	mockStore := &mockTaskStore{taskState: &TaskState{
		TaskID:          goalContinuationTaskID,
		SessionID:       "session-goal-cont",
		OriginalRequest: "prior task that stored a fact",
		Status:          "completed",
		Plan: &conductor.Plan{
			Steps: []conductor.PlanStep{
				{ID: "step_1", Description: "prior step"},
			},
		},
		Facts: []conductor.Fact{
			{Keywords: []string{"inherited", "fact"}, Content: goalContinuationFactMarker, Author: "step_1"},
		},
	}}

	// --- mock LLM: router (call 1), derivation propose_goal (call 2), finish (>=3) ---
	callIdx := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			callIdx++
			switch callIdx {
			case 1: // router classification — routeOrContinue runs the full router
				// because the restored blackboard's Routing() is nil.
				return &llm.ChatResponse{
					Message: llm.Message{
						Role:    "assistant",
						Content: `{"domain": "code", "complexity": 3, "needs_clarification": false}`,
					},
					StopReason: "end_turn",
				}, nil
			case 2: // derivation conductor turn 1 → propose_goal
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "pg1",
							Name:  "propose_goal",
							Input: json.RawMessage(`{"condition":"continue toward the goal on the restored blackboard","verify":"turn runner sees inherited facts"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			default: // derivation conductor turn >= 2 → finish
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "fn1",
							Name:  "finish",
							Input: json.RawMessage(`{"answer":"goal derived on continuation"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			}
		},
	}

	registry := createTestRegistry()
	registry.Register(tools.NewProposeGoalTool())

	emitter := &spyEmitter{}

	orchestrator := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        emitter,
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	orchestrator.SetTaskStore(mockStore)
	orchestrator.SetBlackboardRestoreFunc(testBlackboardRestoreFunc())
	// Auto-approving proposer so derivation completes without real I/O.
	orchestrator.SetGoalProposer(&mockProposer{
		response: tools.GoalProposalResponse{
			Decision:  "approve",
			Condition: "continue on restored blackboard",
			Verify:    "turn runner sees inherited facts",
		},
	})
	spy := &goalContinuationSpyTurnRunner{}
	orchestrator.goalTurnRunner = spy.run
	// Inject a confirming verifier so the spy's met verdict passes the
	// independent-verification gate and terminates the loop on turn 1. This test
	// exercises blackboard-restore/continuation wiring, not verification.
	orchestrator.goalVerifier = confirmingVerifierFn

	ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
	result, err := orchestrator.HandleMessage(ctx, "achieve the next goal", "session-goal-cont", HandleOptions{
		Goal:   true,
		TaskID: goalContinuationTaskID,
	})
	if err != nil {
		t.Fatalf("HandleMessage failed: %v", err)
	}

	t.Run("setupBlackboard restored the prior task's facts (MemoryRead emitted)", func(t *testing.T) {
		for _, c := range emitter.calls {
			if c.method == "MemoryRead" {
				return
			}
		}
		t.Error("expected a MemoryRead event — setupBlackboard emits it when the restored blackboard has facts")
	})

	t.Run("goal loop ran (spy turn runner was called)", func(t *testing.T) {
		spy.mu.Lock()
		calls := spy.calls
		spy.mu.Unlock()
		if calls == 0 {
			t.Fatal("spy turn runner was never called — the goal loop did not run on the continuation (on old code Goal+TaskID falls through to route→Conductor)")
		}
	})

	t.Run("inherited facts reached the turn runner", func(t *testing.T) {
		spy.mu.Lock()
		gotBB := spy.gotBB
		spy.mu.Unlock()
		if gotBB == nil {
			t.Fatal("spy turn runner captured a nil blackboard")
		}
		for _, f := range gotBB.GetFacts() {
			if strings.Contains(f.Content, goalContinuationFactMarker) {
				return
			}
		}
		t.Errorf("inherited fact marker %q not found in the turn runner's blackboard facts — the restored blackboard did not reach the goal loop's turns", goalContinuationFactMarker)
	})

	t.Run("goal reached met (termination wiring end-to-end)", func(t *testing.T) {
		spy.mu.Lock()
		calls := spy.calls
		spy.mu.Unlock()
		if calls != 1 {
			t.Errorf("expected spy turn runner called exactly once (met verdict on turn 1 terminates the loop), got %d", calls)
		}
		got := conductor.ExecutionStatus("")
		if result != nil {
			got = result.Status
		}
		if got != conductor.ExecutionStatusSuccess {
			t.Errorf("HandleResult.Status = %q, want %q (StatusMet maps to success)", got, conductor.ExecutionStatusSuccess)
		}
	})
}

// TestRunConductor_FinishEndsGoalTurn proves the executor-level turn boundary
// under the finish protocol: the run ENDS the moment the agent calls `finish`
// — the model is never called again and no later tool call is executed — even
// though the (mock) model would happily keep working. This is what makes a
// goal turn one bounded attempt: finish is the turn's terminal, and the goal
// loop's verification branch fires on the returned Success result.
func TestRunConductor_FinishEndsGoalTurn(t *testing.T) {
	registry := createTestRegistry()

	llmCalls := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			llmCalls++
			if llmCalls == 1 {
				return &llm.ChatResponse{
					Message: llm.Message{
						Role: "assistant",
						ToolCalls: []llm.ToolCall{{
							ID:    "f1",
							Name:  "finish",
							Input: json.RawMessage(`{"answer":"the goal work is done"}`),
						}},
					},
					StopReason: "tool_use",
				}, nil
			}
			// The loop must NOT reach this call: it would keep working forever.
			return &llm.ChatResponse{
				Message: llm.Message{
					Role: "assistant",
					ToolCalls: []llm.ToolCall{{
						ID:    "b1",
						Name:  "bash_exec",
						Input: json.RawMessage(`{"command":"echo should-not-run"}`),
					}},
				},
				StopReason: "tool_use",
			}, nil
		},
	}

	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "the turn boundary holds"}
	ctx := WithComplexity(WithDomain(sdktools.WithWorkspacePath(context.Background(), t.TempDir()), "general"), 3)
	ctx = WithGoalState(ctx, gs)

	deps := o.buildConductorDeps(nil, nil)

	bb := conductor.NewMapBlackboard()
	result, err := RunConductor(ctx, "work the goal", bb, registry.ListFiltered(nil), deps, "")
	if err != nil {
		t.Fatalf("RunConductor: %v", err)
	}
	if llmCalls != 1 {
		t.Errorf("LLM called %d times, want 1 — the run must end on finish, not continue to another step", llmCalls)
	}
	if result == nil || result.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("result = %+v, want Status=%q (a finish call terminates the run as a success)", result, conductor.ExecutionStatusSuccess)
	}
	if !strings.Contains(result.Output, "the goal work is done") {
		t.Errorf("result.Output = %q, want it to carry the finish answer", result.Output)
	}
}

// TestExecResultOutput_PrefersSummary verifies the independent verifier's seed
// (lastTurnOutput) is the turn's modeled output: a host stop-tool run's Output
// holds only the tool's short confirmation while the model's final text is
// preserved in Summary, so the seed must prefer Summary — falling back to
// Output, which carries the `finish` answer on a finish-terminated run.
func TestExecResultOutput_PrefersFinishAnswer(t *testing.T) {
	tests := []struct {
		name string
		in   *conductor.ExecutionResult
		want string
	}{
		{"nil result yields empty", nil, ""},
		// The finish answer IS the work product: a non-empty Output wins even
		// when a Summary is present — the Summary is the preamble text that
		// precedes a stop-tool call, never a substitute for the final report.
		{"finish answer wins over a summary preamble", &conductor.ExecutionResult{
			Output:  "FINAL REPORT: the flake is fixed; go test exits 0 across three runs",
			Summary: "I think I fixed the flake, running the tests now",
		}, "FINAL REPORT: the flake is fixed; go test exits 0 across three runs"},
		{"falls back to summary when output is empty (host stop-tool run)", &conductor.ExecutionResult{
			Output:  "",
			Summary: "the model's own final text on a stop-tool run",
		}, "the model's own final text on a stop-tool run"},
		{"bare output passes through (finish path)", &conductor.ExecutionResult{
			Output: "the finish answer",
		}, "the finish answer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := execResultOutput(tt.in); got != tt.want {
				t.Errorf("execResultOutput = %q, want %q", got, tt.want)
			}
		})
	}
}
