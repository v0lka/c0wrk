package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// stubGoalSuggestionProposer records the proposal and returns scripted answers.
type stubGoalSuggestionProposer struct {
	accepted bool
	err      error
	calls    int
}

func (s *stubGoalSuggestionProposer) ProposeGoalSuggestion(context.Context, string, GoalSuggestion) (bool, error) {
	s.calls++
	return s.accepted, s.err
}

// TestGoalSuggestionApplicable covers the LLM-free preconditions of the
// post-routing gate: only fresh, plain, non-review tasks on an enabled config
// with a wired proposer and no session suppression qualify.
func TestGoalSuggestionApplicable(t *testing.T) {
	base := OrchestratorConfig{GoalLoop: GoalLoopSettings{Suggest: GoalSuggestSettings{Enabled: true, MinComplexity: 2}}}
	wired := &stubGoalSuggestionProposer{accepted: true}

	tests := []struct {
		name string
		mut  func(o *Orchestrator, opts *HandleOptions)
		want bool
	}{
		{"fresh plain task", func(o *Orchestrator, opts *HandleOptions) { o.goalSuggestionProposer = wired }, true},
		{"explicit goal", func(o *Orchestrator, opts *HandleOptions) {
			o.goalSuggestionProposer = wired
			opts.Goal = true
		}, false},
		{"review mode", func(o *Orchestrator, opts *HandleOptions) {
			o.goalSuggestionProposer = wired
			opts.ReviewMode = true
		}, false},
		{"continuation", func(o *Orchestrator, opts *HandleOptions) {
			o.goalSuggestionProposer = wired
			opts.TaskID = "task-1"
		}, false},
		{"feature disabled", func(o *Orchestrator, _ *HandleOptions) {
			o.goalSuggestionProposer = wired
			o.config.GoalLoop.Suggest.Enabled = false
		}, false},
		{"session suppressed", func(o *Orchestrator, _ *HandleOptions) {
			o.goalSuggestionProposer = wired
			o.goalSuggestionDeclined.Store(true)
		}, false},
		{"no proposer wired", func(_ *Orchestrator, _ *HandleOptions) {}, false},
		{"model profiles narrowing", func(o *Orchestrator, _ *HandleOptions) {
			o.goalSuggestionProposer = wired
			o.config.ModelProfiles = ModelProfilesSettings{
				Enabled:        true,
				EssentialTools: ModelProfilesEssentialSettings{Enabled: true},
			}
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := &Orchestrator{config: base}
			opts := HandleOptions{}
			tt.mut(o, &opts)
			if got := o.goalSuggestionApplicable(opts); got != tt.want {
				t.Errorf("goalSuggestionApplicable() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestGoalSuggestRoutingEligible covers the advisory routing preconditions:
// general-domain and below-floor-complexity messages never reach the
// classifier.
func TestGoalSuggestRoutingEligible(t *testing.T) {
	o := &Orchestrator{config: OrchestratorConfig{GoalLoop: GoalLoopSettings{Suggest: GoalSuggestSettings{Enabled: true, MinComplexity: 2}}}}
	tests := []struct {
		name    string
		routing *router.RoutingDecision
		want    bool
	}{
		{"nil routing", nil, false},
		{"general domain", &router.RoutingDecision{Domain: router.DomainGeneral, Complexity: 5}, false},
		{"below floor", &router.RoutingDecision{Domain: router.DomainCode, Complexity: 1}, false},
		{"at floor", &router.RoutingDecision{Domain: router.DomainCode, Complexity: 2}, true},
		{"research high", &router.RoutingDecision{Domain: router.DomainResearch, Complexity: 4}, true},
		{"mixed", &router.RoutingDecision{Domain: router.DomainMixed, Complexity: 3}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := o.goalSuggestRoutingEligible(tt.routing); got != tt.want {
				t.Errorf("goalSuggestRoutingEligible() = %v, want %v", got, tt.want)
			}
		})
	}
}

// TestRunGoalSuggestionGate_Outcomes drives the gate's decision matrix with a
// stubbed classifier and proposer: accept (returns the predicted
// verification mode for the derivation bias), decline (suppresses),
// classifier failure (fail open, no suppression), proposer failure (fail
// open, no suppression), a not-suited verdict (no suppression), a suggested
// verdict without explicitly stated criteria (no suppression), and the
// verification-shape floor — the offer is reserved for re_derivation-shaped
// requests, so an executable, unknown, or missing shape never reaches the
// proposer (runnable-criterion messages do not get the goal-mode offer).
func TestRunGoalSuggestionGate_Outcomes(t *testing.T) {
	routing := &router.RoutingDecision{Domain: router.DomainCode, Complexity: 4}
	tests := []struct {
		name          string
		suggestion    GoalSuggestion
		suggestErr    error
		proposer      *stubGoalSuggestionProposer
		want          goalSuggestGateOutcome
		wantBias      string
		wantSupressed bool
		wantProposals int
	}{
		{
			name: "accepted returns the predicted mode for the derivation bias",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				VerificationShape: goal.VerificationModeReDerivation, Reason: "review-shaped finish line",
			},
			proposer:      &stubGoalSuggestionProposer{accepted: true},
			want:          gateAccepted,
			wantBias:      goal.VerificationModeReDerivation,
			wantProposals: 1,
		},
		{
			name: "declined suppresses the session",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				VerificationShape: goal.VerificationModeReDerivation, Reason: "obvious goal",
			},
			proposer:      &stubGoalSuggestionProposer{accepted: false},
			want:          gateDeclined,
			wantSupressed: true,
			wantProposals: 1,
		},
		{
			name:       "classifier error fails open without suppression",
			suggestErr: errors.New("llm down"),
			proposer:   &stubGoalSuggestionProposer{accepted: true},
			want:       gateNoSuggestion,
		},
		{
			name: "proposer error fails open without suppression",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				VerificationShape: goal.VerificationModeReDerivation, Reason: "obvious goal",
			},
			proposer:      &stubGoalSuggestionProposer{err: errors.New("ui gone")},
			want:          gateNoSuggestion,
			wantProposals: 1,
		},
		{
			name:       "not suited never reaches the proposer",
			suggestion: GoalSuggestion{Suggest: false},
			proposer:   &stubGoalSuggestionProposer{accepted: true},
			want:       gateNoSuggestion,
		},
		{
			name:          "suggested without explicit criteria never reaches the proposer",
			suggestion:    GoalSuggestion{Suggest: true, ExplicitCriteria: false, Reason: "implicit goal"},
			proposer:      &stubGoalSuggestionProposer{accepted: true},
			want:          gateNoSuggestion,
			wantProposals: 0,
		},
		{
			name: "runnable (executable) criterion never reaches the proposer",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				VerificationShape: goal.VerificationModeExecutable, Reason: "until tests are green",
			},
			proposer:      &stubGoalSuggestionProposer{accepted: true},
			want:          gateNoSuggestion,
			wantProposals: 0,
		},
		{
			name: "unknown verification shape never reaches the proposer",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				VerificationShape: "bogus", Reason: "garbage shape",
			},
			proposer:      &stubGoalSuggestionProposer{accepted: true},
			want:          gateNoSuggestion,
			wantProposals: 0,
		},
		{
			name: "missing verification shape never reaches the proposer",
			suggestion: GoalSuggestion{
				Suggest: true, ExplicitCriteria: true,
				Reason: "no shape",
			},
			proposer:      &stubGoalSuggestionProposer{accepted: true},
			want:          gateNoSuggestion,
			wantProposals: 0,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := newGoalTestOrchestrator()
			o.goalSuggestionProposer = tt.proposer
			o.goalSuggester = func(context.Context, string, *router.RoutingDecision) (GoalSuggestion, error) {
				return tt.suggestion, tt.suggestErr
			}
			got, bias := o.runGoalSuggestionGate(context.Background(), "sess-1", "build the feature", routing)
			if got != tt.want {
				t.Errorf("gate outcome = %v, want %v", got, tt.want)
			}
			if bias != tt.wantBias {
				t.Errorf("gate bias mode = %q, want %q", bias, tt.wantBias)
			}
			if tt.proposer != nil && tt.proposer.calls != tt.wantProposals {
				t.Errorf("proposer calls = %d, want %d", tt.proposer.calls, tt.wantProposals)
			}
			if o.goalSuggestionDeclined.Load() != tt.wantSupressed {
				t.Errorf("suppression = %v, want %v", o.goalSuggestionDeclined.Load(), tt.wantSupressed)
			}
		})
	}
}

// TestRunGoalLoopRouted_DeriveFailureFork pins the fallbackOnDeriveFailure
// contract: the suggested entry (true) surfaces deriveFailed=true with no
// result and no task-outcome persist, while the explicit entry (false) keeps
// the historical clean-exit result. deriveGoal fails fast on a nil goal
// proposer, which is exactly the deterministic failure this fork branches on.
func TestRunGoalLoopRouted_DeriveFailureFork(t *testing.T) {
	o := newGoalTestOrchestrator()
	routing := &router.RoutingDecision{Domain: router.DomainCode, Complexity: 3}
	bb := conductor.NewMapBlackboard()

	result, deriveFailed, err := o.runGoalLoopRouted(
		context.Background(), "implement the feature", HandleOptions{}, bb,
		nil, "", routing, true,
	)
	if err != nil {
		t.Fatalf("fallback entry: err = %v, want nil", err)
	}
	if !deriveFailed {
		t.Fatal("fallback entry: deriveFailed = false, want true")
	}
	if result != nil {
		t.Fatalf("fallback entry: result = %+v, want nil (no task-outcome persist before the plain-path fallback)", result)
	}

	result, deriveFailed, err = o.runGoalLoopRouted(
		context.Background(), "implement the feature", HandleOptions{}, bb,
		nil, "", routing, false,
	)
	if err != nil {
		t.Fatalf("explicit entry: err = %v, want nil (clean exit)", err)
	}
	if deriveFailed {
		t.Fatal("explicit entry: deriveFailed = true, want false")
	}
	if result == nil {
		t.Fatal("explicit entry: result = nil, want the historical clean-exit result")
	}
}

// TestClassifyDerivationFailure pins the derivation-failure fork's
// classification — in particular that a USER CANCEL is a clean exit in BOTH
// entry modes, even on the suggested entry whose fallback would otherwise run
// the whole task as a plain Conductor pass after the user just declined the
// goal framing.
func TestClassifyDerivationFailure(t *testing.T) {
	genuine := errors.New("deriveGoal: agent completed without calling propose_goal")
	tests := []struct {
		name     string
		derr     error
		fallback bool
		want     derivationFailureOutcome
	}{
		{"context cancel bubbles", context.Canceled, true, derivationBubble},
		{"deadline exceeds bubbles", context.DeadlineExceeded, false, derivationBubble},
		{"user cancel is a clean exit on the suggested entry", errGoalDerivationCancelled, true, derivationCleanExit},
		{"user cancel is a clean exit on the explicit entry", errGoalDerivationCancelled, false, derivationCleanExit},
		{
			"cancel wrapped by the double-failure wrap still classifies as cancel",
			fmt.Errorf("%w (conductor run also errored: %w)", errGoalDerivationCancelled, errors.New("boom")),
			true, derivationCleanExit,
		},
		{"genuine failure falls back on the suggested entry", genuine, true, derivationFallbackPlain},
		{"genuine failure is a clean exit on the explicit entry", genuine, false, derivationCleanExit},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := classifyDerivationFailure(tt.derr, tt.fallback); got != tt.want {
				t.Errorf("classifyDerivationFailure(%v, %v) = %v, want %v", tt.derr, tt.fallback, got, tt.want)
			}
		})
	}
}

// biasCaptureLLM is a mock LLM that records the DERIVATION conductor's system
// prompt (the request whose system message carries the Goal Derivation
// directive) while scripting the derivation pass: turn 1 proposes the goal,
// turn 2 finishes. routerJSON, when non-empty, is returned for the routing
// call so the harness can drive the full HandleMessage flow.
type biasCaptureLLM struct {
	derivationPrompt string
	routerJSON       string
	calls            int
}

func (c *biasCaptureLLM) callFn(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	c.calls++
	if c.routerJSON != "" && c.calls == 1 {
		return &llm.ChatResponse{Message: llm.Message{Role: "assistant", Content: c.routerJSON}, StopReason: "end_turn"}, nil
	}
	for _, m := range req.Messages {
		if m.Role == "system" && strings.Contains(m.Content, "Goal Derivation Agent") {
			c.derivationPrompt = m.Content
		}
	}
	if c.calls <= 2 { // derivation turn 1 → propose_goal
		return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
			ID:    "pg-bias-1",
			Name:  "propose_goal",
			Input: json.RawMessage(`{"condition":"the review comes back clean","verify":"re-run the review and find nothing"}`),
		}}}, StopReason: "tool_use"}, nil
	}
	return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
		ID:    "fn-bias-1",
		Name:  "finish",
		Input: json.RawMessage(`{"answer":"goal derived"}`),
	}}}, StopReason: "tool_use"}, nil
}

// newGoalSuggestionBiasOrchestrator wires the full HandleMessage harness for
// the derivation-bias tests: a routing+derivation LLM (mockLLMCaller over the
// capture's callFn), the propose_goal tool, an approving goal proposer, a
// suggestion classifier stub, and a turn runner that pauses on turn 1 (the
// assertions are about the DERIVATION prompt, not the turn loop — a paused
// first turn ends the loop immediately through the stable pause contract,
// with no dependency on the turn runner's verdict mechanics).
func newGoalSuggestionBiasOrchestrator(t *testing.T, capture *biasCaptureLLM) *Orchestrator {
	t.Helper()
	registry := createTestRegistry()
	registry.Register(tools.NewProposeGoalTool())
	mockLLM := &mockLLMCaller{callFn: capture.callFn}
	o := NewOrchestrator(OrchestratorConfig{
		GoalLoop: GoalLoopSettings{
			Suggest:      GoalSuggestSettings{Enabled: true, MinComplexity: 3},
			Verification: "off",
		},
	}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &spyEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	o.SetGoalProposer(&mockProposer{response: tools.GoalProposalResponse{
		Decision: "approve", Condition: "the review comes back clean", Verify: "re-run the review and find nothing",
	}})
	o.goalTurnRunner = func(context.Context, int, string, conductor.Blackboard, []sdktools.ToolDescriptor, string, []llm.Message, conductorDeps) (int, *conductor.ExecutionResult, error) {
		return 0, &conductor.ExecutionResult{Status: conductor.ExecutionStatusPaused}, nil
	}
	return o
}

// TestHandleMessage_AcceptedSuggestionBiasesDerivationPrompt pins the full
// bias threading: an ACCEPTED re_derivation suggestion makes HandleMessage
// thread the predicted mode into the goal entry's context, from which
// deriveGoal substitutes the advisory note into the derivation conductor's
// system prompt at the {verification_mode_bias} point — with no raw marker
// residue. This is the accepted-suggestion half of the contract; the runnable
// (executable-shape) half — no offer at all — is pinned by the gate matrix.
func TestHandleMessage_AcceptedSuggestionBiasesDerivationPrompt(t *testing.T) {
	capture := &biasCaptureLLM{routerJSON: `{"domain": "code", "complexity": 4, "needs_clarification": false, "matched_skills": []}`}
	o := newGoalSuggestionBiasOrchestrator(t, capture)
	o.goalSuggester = func(context.Context, string, *router.RoutingDecision) (GoalSuggestion, error) {
		return GoalSuggestion{
			Suggest: true, ExplicitCriteria: true,
			VerificationShape: goal.VerificationModeReDerivation, Reason: "review-shaped finish line",
		}, nil
	}
	o.goalSuggestionProposer = &stubGoalSuggestionProposer{accepted: true}

	ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
	if _, err := o.HandleMessage(ctx, "polish the code and do not stop until the review is clean", "sess-bias-accept", HandleOptions{}); err != nil {
		t.Fatalf("HandleMessage failed: %v", err)
	}
	if capture.derivationPrompt == "" {
		t.Fatal("no derivation conductor system prompt was captured — the goal loop never ran a derivation pass")
	}
	if want := prompts.GoalDerivationModeBiasNote(goal.VerificationModeReDerivation); !strings.Contains(capture.derivationPrompt, want) {
		t.Errorf("derivation prompt does not carry the accepted-suggestion bias note:\n%s", capture.derivationPrompt)
	}
	if strings.Contains(capture.derivationPrompt, prompts.GoalDerivationBiasPlaceholder) {
		t.Error("derivation prompt leaked the raw {verification_mode_bias} marker")
	}
}

// TestDeriveGoal_NoAcceptedSuggestion_KeepsPublishedDirective is the control:
// without an accepted suggestion (the explicit /goal entry path — no bias on
// the context), the derivation prompt keeps the published directive — no
// advisory note and no marker residue.
func TestDeriveGoal_NoAcceptedSuggestion_KeepsPublishedDirective(t *testing.T) {
	capture := &biasCaptureLLM{}
	o := newGoalSuggestionBiasOrchestrator(t, capture)

	ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
	gs, err := o.deriveGoal(ctx, "polish the code until the review is clean",
		conductor.NewMapBlackboard(), nil, o.buildConductorDeps(nil, nil))
	if err != nil {
		t.Fatalf("deriveGoal failed: %v", err)
	}
	if gs == nil {
		t.Fatal("deriveGoal returned a nil goal state")
	}
	if capture.derivationPrompt == "" {
		t.Fatal("no derivation conductor system prompt was captured")
	}
	if strings.Contains(capture.derivationPrompt, prompts.GoalDerivationModeBiasNote(goal.VerificationModeReDerivation)) {
		t.Error("derivation prompt carries the bias note without an accepted suggestion")
	}
	if strings.Contains(capture.derivationPrompt, prompts.GoalDerivationBiasPlaceholder) {
		t.Error("derivation prompt leaked the raw {verification_mode_bias} marker")
	}
}
