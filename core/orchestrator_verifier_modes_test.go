package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/v0lka/c0wrk/core/router"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	ctools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// Keep ctools referenced (the verifier's declare_verification tool lives there)
// and sdktools for ToolResult / ToolDescriptor.
var (
	_ = ctools.NewDeclareVerificationTool
	_ sdktools.ToolDescriptor
)

// These tests exercise defaultGoalVerifier's isolation + work-product-seeding
// fix and its mode branching (directive + toolset selection). They run the
// production defaultGoalVerifier against a mock LLM + a recording tool executor
// so they assert on the ACTUAL Conductor run (fresh blackboard, seeded work
// product, directive selection) rather than a mocked seam.
//
// Verdict harness (ADR-161): a verification pass cannot end without a verdict
// anymore — its finish guard bounces a verdict-less finish, and a pass that
// still ends without one is a typed failure (ErrVerificationNoVerdict), never
// a reject. So the scripted passes here CLOSE with a declaration:
// verifierScriptLLM plays the scripted calls, then declares a confirmed
// verdict once, then finishes; verifierDeclaringExec routes that declaration
// to the REAL declare_verification tool so it reaches the pass's sink.

// verifierDeclaringExec routes declare_verification to the real tool (the
// mock executor cannot record a verdict into the pass's sink) and forwards
// every other call to the inner executor.
type verifierDeclaringExec struct {
	agent.ToolExecutor
}

func (v verifierDeclaringExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	if name == "declare_verification" {
		return ctools.NewDeclareVerificationTool().Execute(ctx, input)
	}
	return v.ToolExecutor.Execute(ctx, name, input)
}

// verifierConfirmDeclaration is the pass-closing verdict the scripted passes
// declare once their scripted calls are exhausted.
func verifierConfirmDeclaration(id string) *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role:      "assistant",
			ToolCalls: []llm.ToolCall{{ID: id, Name: "declare_verification", Input: json.RawMessage(`{"confirmed":true,"reason":"the scripted pass confirmed the claim","evidence":[{"type":"qualitative","ref":"scripted check","summary":"the scripted pass confirmed the claim"}]}`)}},
		},
		StopReason: "tool_use",
	}
}

// verifierToolCallResponse wraps a single tool call as the model's response.
func verifierToolCallResponse(tc llm.ToolCall) *llm.ChatResponse {
	return &llm.ChatResponse{
		Message:    llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{tc}},
		StopReason: "tool_use",
	}
}

func verifierFinishResponse() *llm.ChatResponse {
	return verifierToolCallResponse(llm.ToolCall{ID: "fin", Name: "finish", Input: json.RawMessage(`{}`)})
}

// newVerifierScriptLLM plays the scripted tool calls in order, then declares
// a confirmed verdict once, then finishes for every further call.
func newVerifierScriptLLM(toolCalls []llm.ToolCall) *mockLLMCaller {
	step := 0
	return &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			if step < len(toolCalls) {
				tc := toolCalls[step]
				step++
				return verifierToolCallResponse(tc), nil
			}
			if step == len(toolCalls) {
				step++
				return verifierConfirmDeclaration("verdict"), nil
			}
			return verifierFinishResponse(), nil
		},
	}
}

// newVerifierTestOrchestrator builds an orchestrator whose LLM drives exactly
// the requested tool-call sequence, then declares a confirmed verdict and
// finishes. It captures the tools the verifier actually called so tests can
// assert on the work-product path; declare_verification is routed to the real
// tool so the scripted declaration reaches the pass's sink.
func newVerifierTestOrchestrator(t *testing.T, toolCalls []llm.ToolCall, exec agent.ToolExecutor) *Orchestrator {
	t.Helper()
	mockLLM := newVerifierScriptLLM(toolCalls)
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		return &mockContextManager{systemPrompt: systemPrompt}
	}
	return NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: exec},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
}

// TestDefaultGoalVerifier_ExecutableMode_SeedsWorkProductAndConfirms runs the
// production defaultGoalVerifier in executable mode with a met turn that
// produced a work product ("the real fix"). The verifier's mock LLM reads the
// seeded work product via read_final_result, then confirms. This proves:
//  1. The verifier runs on a FRESH blackboard (its read_final_result returns
//     the seeded work product, not "no final result recorded").
//  2. executable mode (the default, empty VerificationMode) selects the
//     executable directive + toolset (read_final_result available).
//
// TestDefaultGoalVerifier_ExecutableMode_SeedsWorkProductOnFreshBlackboard
// verifies the work-product fix: defaultGoalVerifier runs on a FRESH blackboard
// (not the goal loop's bb) and seeds it with lastTurnOutput via SetFinalResult.
// We prove the seeding by capturing the blackboard the Conductor's tool layer
// sees: a mock executor records the read_final_result result it receives, which
// — because RunConductor binds the FinalResultStore to the verifier's fresh
// blackboard — is the seeded value, not "no final result recorded". The fresh
// blackboard is decoupled from the goal loop's bb (here left untouched: it never
// receives the seeded work product).
func TestDefaultGoalVerifier_ExecutableMode_SeedsWorkProductOnFreshBlackboard(t *testing.T) {
	// The verifier reads the work product via read_final_result. The executor
	// observes the value bound to the verifier's (fresh, seeded) blackboard.
	var readFinalResultValue string
	var readFinalResultCalled bool
	exec := &mockToolExecutor{
		results: map[string]sdktools.ToolResult{},
		executeFn: func(ctx context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
			if name == "read_final_result" {
				readFinalResultCalled = true
				// Mirror the real tool: read the value from the context-bound
				// FinalResultStore (RunConductor wires it to the verifier's
				// fresh blackboard). If the blackboard were not seeded, this
				// returns the "no final result recorded" error — proving the fix.
				if store := finalResultStoreFromCtx(ctx); store != nil {
					if v, ok := store.GetFinalResult(); ok {
						readFinalResultValue = v
						return sdktools.ToolResult{Content: v}, nil
					}
				}
				return sdktools.ToolResult{Content: "No final result is recorded on the blackboard", IsError: true}, nil
			}
			return sdktools.ToolResult{Content: "ok"}, nil
		},
	}
	// Script the LLM: read_final_result, then the harness's closing confirmed
	// declaration (the real tool records it) and finish.
	calls := []llm.ToolCall{
		{ID: "c1", Name: "read_final_result", Input: json.RawMessage(`{}`)},
	}
	o := newVerifierTestOrchestrator(t, calls, exec)
	// Provide the verdict channel so the verifier CAN report (the read-only
	// toolset includes it); the fresh-blackboard + seeding is what we assert.
	available := []sdktools.ToolDescriptor{
		{Name: "read_final_result"}, {Name: "declare_verification"}, {Name: "finish"},
	}

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the bug is fixed",
		VerifyClause:     "no error",
		VerificationMode: goal.VerificationModeExecutable,
	}
	goalLoopBB := conductor.NewMapBlackboard() // the ACTIVE goal task's bb — must stay untouched

	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met", Reason: "done"}, "msg", "THE REAL WORK PRODUCT (final answer)", goalLoopBB, available, deps)
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	// The verifier read the seeded work product off its FRESH blackboard.
	if !readFinalResultCalled {
		t.Fatal("expected the verifier to call read_final_result")
	}
	if readFinalResultValue != "THE REAL WORK PRODUCT (final answer)" {
		t.Errorf("read_final_result returned %q, want the seeded work product — the fresh blackboard must be seeded via SetFinalResult", readFinalResultValue)
	}
	// The goal loop's blackboard is decoupled: it was NOT seeded with the work
	// product (the verifier seeded its OWN fresh blackboard, not the shared one).
	if got := goalLoopBB.GetFinalResult(); got != "" {
		t.Errorf("goal loop blackboard was mutated: GetFinalResult()=%q, want empty (the verifier must run on a SEPARATE blackboard)", got)
	}
	// The closing declaration reached the sink through the real tool: the pass
	// ended in a CONFIRMED verdict, not a verdict-less exit.
	if outcome == nil || !outcome.Confirmed || outcome.Reason == "" {
		t.Fatalf("expected the declared CONFIRMED verdict with a reason, got %+v", outcome)
	}
}

// finalResultStoreFromCtx mirrors agent.FinalResultStoreFromContext for the
// test's executor path, returning the minimal read interface the seeding
// assertion uses. The store is bound by RunConductor to the verifier's FRESH
// blackboard — so a value here proves the fresh blackboard was seeded.
func finalResultStoreFromCtx(ctx context.Context) finalResultStoreProbe {
	if s := agent.FinalResultStoreFromContext(ctx); s != nil {
		return s
	}
	return nil
}

// finalResultStoreProbe is the minimal read interface the seeding assertion uses.
type finalResultStoreProbe interface {
	GetFinalResult() (string, bool)
}

// TestDefaultGoalVerifier_NoVerdictFinish_ReturnsTypedError pins ADR-161's
// guarantee on the production pass: a verifier that only ever calls finish
// never gets its finish accepted — the no-verdict guard bounces each attempt
// with a nudge naming declare_verification — and the pass ends at its step
// budget as the typed ErrVerificationNoVerdict with a NIL outcome: never a
// synthesized rejection, so the gate retries/halts instead of journaling a
// verdict nobody issued.
func TestDefaultGoalVerifier_NoVerdictFinish_ReturnsTypedError(t *testing.T) {
	// The verifier calls finish on every turn; nothing ever declares.
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			return verifierFinishResponse(), nil
		},
	}
	var cms []*mockContextManager
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		cm := &mockContextManager{systemPrompt: systemPrompt}
		cms = append(cms, cm)
		return cm
	}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       &mockToolExecutor{results: map[string]sdktools.ToolResult{}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	// Complexity 1 bounds the nudged loop to one complexity budget (30 steps)
	// — the default zero would run the full 80-step fallback budget.
	ctx := WithComplexity(context.Background(), 1)

	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", VerifyClause: "y"}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(ctx, gs, &goal.Verdict{Status: "met"}, "msg", "", conductor.NewMapBlackboard(), []sdktools.ToolDescriptor{{Name: "finish"}, {Name: "declare_verification"}}, deps)
	if !errors.Is(err, ErrVerificationNoVerdict) {
		t.Fatalf("err = %v, want ErrVerificationNoVerdict (a verdict-less pass is a typed failure, never a reject)", err)
	}
	if outcome != nil {
		t.Fatalf("outcome = %+v, want nil (no verdict was declared — none may be synthesized)", outcome)
	}
	// Every finish was bounced by the guard: the nudge names the way out, and
	// the pass's trajectory never accepted a finish (it ended on the budget).
	var nudges int
	for _, cm := range cms {
		for _, s := range cm.steps {
			if strings.Contains(s.UserNudge, "call declare_verification") {
				nudges++
			}
		}
	}
	if nudges == 0 {
		t.Fatal("expected the no-verdict finish guard's nudge in the pass's trajectory")
	}
	if len(mockLLM.calls) < 2 {
		t.Fatalf("expected the guard-bounced finish to be retried (the loop continues), got %d LLM calls", len(mockLLM.calls))
	}
}

// TestDefaultGoalVerifier_FinishWithoutVerdict_NudgedThenDeclares drives the
// acceptance end to end: a verifier that tries to finish FIRST is bounced by
// the no-verdict guard (the nudge names declare_verification), declares on
// its next turn, and its subsequent finish is accepted — the pass ends in
// the declared verdict.
func TestDefaultGoalVerifier_FinishWithoutVerdict_NudgedThenDeclares(t *testing.T) {
	// Turn 1: finish (bounced). Turn 2: declare confirmed. Turn 3+: finish
	// (accepted — the sink holds the verdict).
	step := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			step++
			switch step {
			case 1:
				return verifierFinishResponse(), nil
			case 2:
				return verifierConfirmDeclaration("v1"), nil
			default:
				return verifierFinishResponse(), nil
			}
		},
	}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: &mockToolExecutor{results: map[string]sdktools.ToolResult{}}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", VerifyClause: "y"}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "", conductor.NewMapBlackboard(), []sdktools.ToolDescriptor{{Name: "finish"}, {Name: "declare_verification"}}, deps)
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	if outcome == nil || !outcome.Confirmed {
		t.Fatalf("outcome = %+v, want the declared CONFIRMED verdict", outcome)
	}
	// The pass ended on the ACCEPTED finish right after the declaration —
	// exactly three LLM turns, not a run to the step budget.
	if got := len(mockLLM.calls); got != 3 {
		t.Fatalf("LLM calls = %d, want 3 (finish bounced, declare, finish accepted)", got)
	}
}

// TestDefaultGoalVerifier_PassError_ReturnsWrappedError pins the errored-pass
// branch: the verifier's own LLM call fails, so the pass returns its error
// wrapped in verificationPassError — errors.Is reaches the cause (the
// manager's auto-retry classifier sees the provider chain) — with a NIL
// outcome: an errored pass judged nothing and is never a rejection.
func TestDefaultGoalVerifier_PassError_ReturnsWrappedError(t *testing.T) {
	cause := errors.New("adaptive request budget expired")
	mockLLM := &mockLLMCaller{err: cause}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       &mockToolExecutor{results: map[string]sdktools.ToolResult{}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	gs := &goal.GoalState{Status: goal.StatusActive, Condition: "x", VerifyClause: "y"}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "", conductor.NewMapBlackboard(), nil, deps)
	if !errors.Is(err, cause) {
		t.Fatalf("err = %v, want the pass error wrapping %v", err, cause)
	}
	if !isVerificationFailure(err) || isVerificationFailure(cause) {
		t.Fatalf("isVerificationFailure(err) = %v, want true for the wrapped pass error and false for a bare cause", isVerificationFailure(err))
	}
	if outcome != nil {
		t.Fatalf("outcome = %+v, want nil (an errored pass is not a verdict)", outcome)
	}
}

// TestDefaultGoalVerifier_ReDerivationMode_SelectsReDerivationDirectiveAndToolset
// verifies the mode-branching delta: with VerificationMode == re_derivation,
// defaultGoalVerifier builds the toolset via verifierReDerivationToolFilter
// (delegate available) and selects the GoalReDerivation directive. It captures
// the system prompt the fresh CM received and asserts it contains the
// re-derivation directive's signature ("Re-derivation Mode").
func TestDefaultGoalVerifier_ReDerivationMode_SelectsReDerivationDirectiveAndToolset(t *testing.T) {
	// A CM that captures the system prompt handed to RunConductor.
	var gotSystemPrompt string
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		gotSystemPrompt = systemPrompt
		return &mockContextManager{systemPrompt: systemPrompt}
	}
	// Verifier declares confirmed after one (scripted) read.
	calls := []llm.ToolCall{
		{ID: "c1", Name: "declare_verification", Input: json.RawMessage(`{"confirmed":true,"reason":"fresh run clean","evidence":[{"type":"qualitative","ref":"delegated run","summary":"re-derivation came back clean"}]}`)},
	}
	step := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			if step >= len(calls) {
				return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "fin", Name: "finish", Input: json.RawMessage(`{}`)}}}, StopReason: "tool_use"}, nil
			}
			tc := calls[step]
			step++
			return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{tc}}, StopReason: "tool_use"}, nil
		},
	}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: &mockToolExecutor{results: map[string]sdktools.ToolResult{}}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	// Full fixture including delegate, so the re_derivation toolset is non-empty.
	available := verifierFixtureDescriptors()
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the design is sound",
		VerifyClause:     "fresh re-derivation is clean",
		VerificationMode: goal.VerificationModeReDerivation,
	}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met", Reason: "done"}, "msg", "work product", conductor.NewMapBlackboard(), available, deps)
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	// The directive selection is what we assert here (the verdict round-trip is
	// covered by the runGoalTurns gating tests); the scripted declaration
	// reached the real sink, so the pass ended in the declared verdict.
	if outcome == nil || !outcome.Confirmed {
		t.Fatalf("expected the declared CONFIRMED verdict, got %+v", outcome)
	}
	// The directive selected was the re-derivation one (its title carries the
	// mode signature), proving the branch picked GoalReDerivation over
	// GoalVerification.
	if !strings.Contains(gotSystemPrompt, "Re-derivation Mode") {
		t.Errorf("expected the re-derivation directive in the system prompt, got (first 200 chars): %s", truncate(gotSystemPrompt, 200))
	}
}

// TestDefaultGoalVerifier_ExecutableMode_SelectsExecutableDirective is the
// counterpart assertion for executable mode: the directive selected is
// GoalVerification, not GoalReDerivation. It must NOT carry the re-derivation
// signature, and it should carry the executable signature ("re-run the verify
// clause").
func TestDefaultGoalVerifier_ExecutableMode_SelectsExecutableDirective(t *testing.T) {
	var gotSystemPrompt string
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		gotSystemPrompt = systemPrompt
		return &mockContextManager{systemPrompt: systemPrompt}
	}
	calls := []llm.ToolCall{
		{ID: "c1", Name: "declare_verification", Input: json.RawMessage(`{"confirmed":true,"reason":"ok","evidence":[{"type":"qualitative","ref":"verify clause","summary":"passed"}]}`)},
	}
	step := 0
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			if step >= len(calls) {
				return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{ID: "fin", Name: "finish", Input: json.RawMessage(`{}`)}}}, StopReason: "tool_use"}, nil
			}
			tc := calls[step]
			step++
			return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{tc}}, StopReason: "tool_use"}, nil
		},
	}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: &mockToolExecutor{results: map[string]sdktools.ToolResult{}}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	available := verifierFixtureDescriptors()
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "x",
		VerifyClause:     "y",
		VerificationMode: goal.VerificationModeExecutable,
	}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "", conductor.NewMapBlackboard(), available, deps)
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	// Directive selection is what we assert; the scripted declaration reached
	// the real sink, so the pass ended in the declared verdict.
	if outcome == nil || !outcome.Confirmed {
		t.Fatalf("expected the declared CONFIRMED verdict, got %+v", outcome)
	}
	if strings.Contains(gotSystemPrompt, "Re-derivation Mode") {
		t.Errorf("executable mode must NOT select the re-derivation directive")
	}
	if !strings.Contains(gotSystemPrompt, "Re-run the verify clause") {
		t.Errorf("expected the executable directive signature in the prompt, got (first 200 chars): %s", truncate(gotSystemPrompt, 200))
	}
}

// TestDefaultGoalVerifier_PausedRunReturnsPauseSentinel verifies the pause
// exception in the production independent verifier: when the verifier's
// isolated Conductor pass ends in a COOPERATIVE PAUSE (the universal pause
// signal trips at a step boundary), defaultGoalVerifier reports the pause
// sentinel with a NIL outcome — it does NOT synthesize a not_met reject. This
// is the verifier-side half of the contract runGoalTurns maps to a pause of the
// request (goal stays ACTIVE) instead of a rejected met verdict.
func TestDefaultGoalVerifier_PausedRunReturnsPauseSentinel(t *testing.T) {
	// Arm the pause signal before the run: the executor checks it at the FIRST
	// step boundary (before its first LLM call), so the pass pauses immediately
	// and no LLM/tool scripting is needed.
	o := newVerifierTestOrchestrator(t, nil, &mockToolExecutor{results: map[string]sdktools.ToolResult{}})
	release := o.installPauseSignal()
	defer release()
	o.PauseSession()

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the bug is fixed",
		VerifyClause:     "no error",
		VerificationMode: goal.VerificationModeExecutable,
	}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "work product", conductor.NewMapBlackboard(), nil, deps)

	if !isPaused(err) {
		t.Fatalf("err = %v, want the cooperative-pause sentinel (a paused pass must report a pause, not a reject)", err)
	}
	if outcome != nil {
		t.Fatalf("outcome = %+v, want nil (a paused pass must not synthesize a verdict)", outcome)
	}
}

// TestDefaultGoalVerifier_ConfirmedWinsOverTrailingPause pins the ordering
// inside defaultGoalVerifier: a CONFIRMED verdict is returned even when a
// cooperative pause trips right after the declaration (at the next step
// boundary). A trailing pause must not discard a completed verification. The
// complementary rule — a non-confirmed outcome declared just before a pause is
// NOT surfaced as a rejected verdict — is pinned by the pause-sentinel test
// above (a paused pass returns the pause sentinel, not a reject).
func TestDefaultGoalVerifier_ConfirmedWinsOverTrailingPause(t *testing.T) {
	var o *Orchestrator
	exec := &mockToolExecutor{
		results: map[string]sdktools.ToolResult{},
		executeFn: func(ctx context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
			if name == "declare_verification" {
				if sink := ctools.VerificationSinkFrom(ctx); sink != nil {
					sink.Declare(ctools.VerificationOutcome{Confirmed: true, Reason: "verified independently"})
				}
				// Arm the pause so it trips at the NEXT step boundary — AFTER the
				// declaration. The confirmation must still win.
				o.PauseSession()
			}
			return sdktools.ToolResult{Content: "ok"}, nil
		},
	}
	o = newVerifierTestOrchestrator(t, []llm.ToolCall{
		{ID: "c1", Name: "declare_verification", Input: json.RawMessage(`{"confirmed":true,"reason":"verified independently"}`)},
	}, exec)
	release := o.installPauseSignal()
	defer release()

	available := []sdktools.ToolDescriptor{
		{Name: "declare_verification"}, {Name: "finish"},
	}
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the bug is fixed",
		VerifyClause:     "no error",
		VerificationMode: goal.VerificationModeExecutable,
	}
	deps := o.buildConductorDeps(nil, nil)
	outcome, err := o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "work", conductor.NewMapBlackboard(), available, deps)

	if err != nil {
		t.Fatalf("err = %v, want nil (a confirmed verdict must win over a trailing pause)", err)
	}
	if outcome == nil || !outcome.Confirmed {
		t.Fatalf("outcome = %+v, want a CONFIRMED verdict", outcome)
	}
}

// truncate returns the first n runes of s, with an ellipsis if truncated.
func truncate(s string, n int) string {
	if len([]rune(s)) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "…"
}

// TestDefaultGoalVerifier_DirectiveCarriesFullReportAndPriorRejections pins
// the verifier's seeding at the wiring level: the system prompt the isolated
// pass receives contains the executor's FULL final report (the claimed
// verdict's reason — the finish answer itself, not a summary preamble), the
// goal's prior-rejections journal (attempt, reason, evidence refs), and the
// blocked verdict's legitimacy rule; the fresh blackboard's read_final_result
// returns the same full report via the SetFinalResult seed.
func TestDefaultGoalVerifier_DirectiveCarriesFullReportAndPriorRejections(t *testing.T) {
	const fullReport = "FINAL REPORT: I eliminated the flake by moving the fixture setup out of the shared path; go test ./core/... exits 0 across three consecutive runs."

	// Capture the system prompt RunConductor hands the verifier's conductor.
	var gotSystemPrompt string
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		gotSystemPrompt = systemPrompt
		return &mockContextManager{systemPrompt: systemPrompt}
	}
	// read_final_result, then the harness's closing confirmed declaration
	// (recorded by the real tool through the declaring executor), then finish.
	mockLLM := newVerifierScriptLLM([]llm.ToolCall{{ID: "c1", Name: "read_final_result", Input: json.RawMessage(`{}`)}})

	// The read_final_result observation proves the seed: it reads the value
	// bound to the verifier's fresh (seeded) blackboard.
	var readFinalResultValue string
	exec := &mockToolExecutor{
		results: map[string]sdktools.ToolResult{},
		executeFn: func(ctx context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
			if name == "read_final_result" {
				if store := agent.FinalResultStoreFromContext(ctx); store != nil {
					if v, ok := store.GetFinalResult(); ok {
						readFinalResultValue = v
						return sdktools.ToolResult{Content: v}, nil
					}
				}
				return sdktools.ToolResult{Content: "No final result is recorded on the blackboard", IsError: true}, nil
			}
			return sdktools.ToolResult{Content: "ok"}, nil
		},
	}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: exec},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the flaky test is fixed",
		VerifyClause:     "go test ./core/... passes",
		VerificationMode: goal.VerificationModeExecutable,
		Rejections: []goal.GoalRejection{
			{Attempt: 1, Reason: "the test still flakes under -count=3", Evidence: []goal.GoalEvidence{{Type: goal.EvidenceTypeCommand, Ref: "go test -count=3", Summary: "1 failure on run 2"}}, At: time.Now()},
			{Attempt: 2, Reason: "the fixture is still shared", At: time.Now()},
		},
	}
	// The claimed verdict the loop synthesizes: Reason carries the FULL finish
	// answer (execResultOutput → Output), and the seed is the same value.
	claim := &goal.Verdict{Status: "met", Reason: fullReport, DeclaredAt: time.Now()}

	available := []sdktools.ToolDescriptor{
		{Name: "read_final_result", Group: sdktools.GroupSystem},
		{Name: "declare_verification", Group: sdktools.GroupSystem},
		{Name: "finish", Group: sdktools.GroupSystem},
	}
	deps := o.buildConductorDeps(nil, nil)
	if _, err := o.defaultGoalVerifier(context.Background(), gs, claim, "msg", fullReport, conductor.NewMapBlackboard(), available, deps); err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}

	// The full final report is in the directive (the reported-reason section
	// carries it) AND seeded onto the fresh blackboard.
	if !strings.Contains(gotSystemPrompt, fullReport) {
		t.Errorf("verifier directive missing the FULL final report, got (first 300 chars): %s", truncate(gotSystemPrompt, 300))
	}
	if readFinalResultValue != fullReport {
		t.Errorf("read_final_result = %q, want the seeded full final report", readFinalResultValue)
	}

	// The prior-rejections journal: both entries with reasons and the
	// evidence reference, under the dedicated section.
	if !strings.Contains(gotSystemPrompt, "Prior Rejections") {
		t.Errorf("verifier directive missing the Prior Rejections section, got (first 300 chars): %s", truncate(gotSystemPrompt, 300))
	}
	if !strings.Contains(gotSystemPrompt, "Attempt 1 rejected: the test still flakes under -count=3") ||
		!strings.Contains(gotSystemPrompt, "Attempt 2 rejected: the fixture is still shared") {
		t.Errorf("verifier directive missing the journal entries, got (first 300 chars): %s", truncate(gotSystemPrompt, 300))
	}
	if !strings.Contains(gotSystemPrompt, "go test -count=3") {
		t.Errorf("verifier directive missing the journal's evidence reference")
	}

	// The blocked verdict's legitimacy rule rides the directive (both the
	// verdict bullet and the never-blocked-for-incompleteness carve-out).
	if !strings.Contains(gotSystemPrompt, "unachievable as formulated") {
		t.Errorf("verifier directive missing the blocked verdict rule")
	}
	if !strings.Contains(gotSystemPrompt, "never a blocked") && !strings.Contains(gotSystemPrompt, "is a **reject**, never a blocked") {
		t.Errorf("verifier directive missing the not-out-of-time carve-out for blocked")
	}
}

// Ensure fmt is referenced (used by error formatting in a richer future test).
var _ = fmt.Sprintf

// --- Finding В: the verifier conduit is catalog-gated ---

// TestDefaultGoalVerifier_DispatchSurfaceMatchesAdvertisedSet pins the
// verifier-side catalog label: defaultGoalVerifier wraps the shared
// deps.ToolExec with the delegation-catalog decorator built from the
// verifier's advertised descriptor set, so every call the verifier's
// Conductor pass dispatches carries a catalog and the registry's Gate 2c can
// refuse names outside the grant. Executable mode excludes the mutating
// builtins: a smuggled write_file call arrives labeled with a catalog that
// does not allow it, while the advertised read_final_result stays
// dispatchable. The registry-level refusal itself is pinned by the Gate 2c
// registry tests; this test pins that the verifier conduit is labeled at
// all — without the label its calls bypass the grant mechanism entirely.
func TestDefaultGoalVerifier_DispatchSurfaceMatchesAdvertisedSet(t *testing.T) {
	var smuggledCatalog, legitCatalog ctools.DelegationCatalog
	var smuggledLabeled, legitLabeled bool
	exec := &mockToolExecutor{
		results: map[string]sdktools.ToolResult{},
		executeFn: func(ctx context.Context, name string, _ json.RawMessage) (sdktools.ToolResult, error) {
			catalog, ok := ctools.DelegationCatalogFromContext(ctx)
			switch name {
			case "write_file":
				smuggledLabeled = ok
				smuggledCatalog = catalog
			case "read_final_result":
				legitLabeled = ok
				legitCatalog = catalog
			}
			return sdktools.ToolResult{Content: "ok"}, nil
		},
	}
	calls := []llm.ToolCall{
		{ID: "c1", Name: "write_file", Input: json.RawMessage(`{"path":"x","content":"y"}`)},
		{ID: "c2", Name: "read_final_result", Input: json.RawMessage(`{}`)},
	}
	o := newVerifierTestOrchestrator(t, calls, exec)
	// write_file is group-tagged into the mutating set; read_final_result and
	// finish ride the system include group — undeclared (zero) groups match
	// no include criterion, so the fixture tags them explicitly.
	available := []sdktools.ToolDescriptor{
		{Name: "write_file", Group: sdktools.GroupLocalWrite},
		{Name: "read_final_result", Group: sdktools.GroupSystem},
		{Name: "declare_verification", Group: sdktools.GroupSystem},
		{Name: "finish", Group: sdktools.GroupSystem},
	}

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "x",
		VerifyClause:     "y",
		VerificationMode: goal.VerificationModeExecutable,
	}
	deps := o.buildConductorDeps(nil, nil)
	_, _ = o.defaultGoalVerifier(context.Background(), gs, &goal.Verdict{Status: "met"}, "msg", "work", conductor.NewMapBlackboard(), available, deps)

	if !smuggledLabeled {
		t.Fatal("smuggled write_file call carried no catalog — the verifier conduit is unlabeled and bypasses the grant mechanism")
	}
	if smuggledCatalog.Allows("write_file") {
		t.Error("the verifier catalog must not allow the executable-mode-excluded write_file")
	}
	if !legitLabeled {
		t.Fatal("read_final_result call carried no catalog")
	}
	if !legitCatalog.Allows("read_final_result") {
		t.Error("the verifier catalog must allow the advertised read_final_result")
	}
	if legitCatalog.Allows("write_file") {
		t.Error("the verifier catalog must exclude write_file from the advertised set")
	}
}

// ----------------------------------------------------------------------------
// Verification pass-mode tests (full vs delta).
//
// The pass mode selects the DIRECTIVE for one adjudication: full on the first
// adjudication of the chain (an empty rejection journal) or an escalated pass
// (an incomplete change scope), delta on a repeat adjudication over a
// complete scope. These tests run the production defaultGoalVerifier (mock
// LLM + prompt-capturing Context Factory) so they assert on the actual
// directive the isolated Conductor pass received.
// ----------------------------------------------------------------------------

// newPromptCapturingVerifierOrchestrator builds an orchestrator whose Context
// Factory captures the system prompt RunConductor hands the verifier pass,
// and whose mock LLM declares a confirmed verdict immediately and then
// finishes (no scripted tool calls; the verdict itself is irrelevant to the
// directive branch). The returned pointer reads the captured prompt after the
// pass.
func newPromptCapturingVerifierOrchestrator(t *testing.T) (o *Orchestrator, prompt *string) {
	t.Helper()
	var gotSystemPrompt string
	cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) ContextManager {
		gotSystemPrompt = systemPrompt
		return &mockContextManager{systemPrompt: systemPrompt}
	}
	mockLLM := newVerifierScriptLLM(nil)
	o = NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		Router:         router.NewCore(mockLLM, 5, formatRouterContextSections),
		LLM:            mockLLM,
		ToolExec:       verifierDeclaringExec{ToolExecutor: &mockToolExecutor{results: map[string]sdktools.ToolResult{}}},
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: cf,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})
	return o, &gotSystemPrompt
}

// deltaPassFixture builds the goal state of a REPEAT adjudication: one prior
// rejection whose structured findings are the delta checklist.
func deltaPassFixture() *goal.GoalState {
	return &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the goal findings ride the rejection journal",
		VerifyClause:     "go test ./core/goal/... passes",
		VerificationMode: goal.VerificationModeExecutable,
		Rejections: []goal.GoalRejection{
			{
				Attempt: 1,
				Reason:  "the findings checklist is not rendered into the verifier directive",
				Findings: []goal.GoalFinding{
					{ID: "F1", Ref: "core/goal/types.go", Summary: "GoalRejection carries no findings field", Expected: "findings ride the journal entry"},
					{ID: "F2", Ref: "go test -count=3", Summary: "still one flaky failure on run 2"},
				},
				At: time.Now(),
			},
		},
	}
}

// completeScopeFixture is a complete turn scope: git observed the turn, no
// shell use.
func completeScopeFixture() *goalTurnScope {
	return &goalTurnScope{
		Root:      "/ws",
		GitPaths:  []string{"/ws/core/goal/types.go"},
		GitUsable: true,
		Paths:     []string{"/ws/core/goal/types.go", "/ws/core/goal/types_test.go"},
	}
}

// runVerifierPass drives the production defaultGoalVerifier once and asserts
// the isolated pass received a system prompt.
func runVerifierPass(ctx context.Context, t *testing.T, o *Orchestrator, prompt *string, gs *goal.GoalState) {
	t.Helper()
	deps := o.buildConductorDeps(nil, nil)
	if _, err := o.defaultGoalVerifier(ctx, gs, &goal.Verdict{Status: "met", Reason: "done"}, "msg", "work product", conductor.NewMapBlackboard(), verifierFixtureDescriptors(), deps); err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	if *prompt == "" {
		t.Fatal("the verifier pass received no system prompt")
	}
}

// TestDefaultGoalVerifier_FirstAdjudication_SelectsFullDirective — the FIRST
// adjudication of the chain (an empty rejection journal) selects the FULL
// directive: the executable "Re-run the verify clause" signature, never the
// delta one, even with a complete scope in the context.
func TestDefaultGoalVerifier_FirstAdjudication_SelectsFullDirective(t *testing.T) {
	o, prompt := newPromptCapturingVerifierOrchestrator(t)
	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "x",
		VerifyClause:     "y",
		VerificationMode: goal.VerificationModeExecutable,
	}
	ctx := withGoalTurnScope(context.Background(), completeScopeFixture())
	runVerifierPass(ctx, t, o, prompt, gs)

	if !strings.Contains(*prompt, "Re-run the verify clause") {
		t.Errorf("first adjudication must select the FULL executable directive, got (first 300 chars): %s", truncate(*prompt, 300))
	}
	if strings.Contains(*prompt, "Delta Pass") {
		t.Error("first adjudication must NOT select the delta directive")
	}
}

// TestDefaultGoalVerifier_DeltaPass_SelectsDeltaDirectiveWithFindingsAndScope
// — a REPEAT adjudication (a prior rejection with structured findings) over a
// COMPLETE scope selects the delta directive, and the substitution carries
// the findings checklist (ids, refs, expected) and the scope paths.
func TestDefaultGoalVerifier_DeltaPass_SelectsDeltaDirectiveWithFindingsAndScope(t *testing.T) {
	o, prompt := newPromptCapturingVerifierOrchestrator(t)
	gs := deltaPassFixture()
	ctx := withGoalTurnScope(context.Background(), completeScopeFixture())
	runVerifierPass(ctx, t, o, prompt, gs)

	if !strings.Contains(*prompt, "Delta Pass") {
		t.Errorf("a repeat adjudication over a complete scope must select the DELTA directive, got (first 300 chars): %s", truncate(*prompt, 300))
	}
	if strings.Contains(*prompt, "Re-run the verify clause") {
		t.Error("the delta directive must not carry the full-executable step signature")
	}
	// The findings checklist rides the substitution: both ids with their refs,
	// and the expected state where declared.
	for _, want := range []string{"F1 — core/goal/types.go", "findings ride the journal entry", "F2 — go test -count=3"} {
		if !strings.Contains(*prompt, want) {
			t.Errorf("delta directive missing the finding %q, got (first 400 chars): %s", want, truncate(*prompt, 400))
		}
	}
	// The change scope rides the substitution: both touched paths.
	for _, want := range []string{"/ws/core/goal/types.go", "/ws/core/goal/types_test.go"} {
		if !strings.Contains(*prompt, want) {
			t.Errorf("delta directive missing the scope path %q, got (first 400 chars): %s", want, truncate(*prompt, 400))
		}
	}
	// The delta contract wording: every finding closed before confirm; a
	// reject carries the updated findings.
	if !strings.Contains(*prompt, "must be closed") {
		t.Errorf("delta directive missing the every-finding-closed confirm rule")
	}
	if !strings.Contains(*prompt, "UPDATED findings") {
		t.Errorf("delta directive missing the updated-findings reject rule")
	}
	for _, ph := range []string{"{unresolved_findings}", "{change_scope}", "{prior_rejections}"} {
		if strings.Contains(*prompt, ph) {
			t.Errorf("delta directive carries the unresolved placeholder %s", ph)
		}
	}
}

// TestDefaultGoalVerifier_IncompleteScopeAfterRejection_SelectsFullDirective
// — the incomplete-scope escalation flag forces the FULL pass: a repeat
// adjudication whose turn scope is incomplete (shell used while git could not
// observe the workspace) escalates to the full re-derivation directive, never
// the delta one — the verifier must not anchor a delta on a scope it knows is
// partial.
func TestDefaultGoalVerifier_IncompleteScopeAfterRejection_SelectsFullDirective(t *testing.T) {
	o, prompt := newPromptCapturingVerifierOrchestrator(t)
	gs := deltaPassFixture()
	gs.VerificationMode = goal.VerificationModeExecutable
	scope := &goalTurnScope{
		Root:       "/ws",
		BashUsed:   true,
		Incomplete: true,
		Paths:      []string{"/ws/known.go"},
	}
	ctx := withGoalTurnScope(context.Background(), scope)
	runVerifierPass(ctx, t, o, prompt, gs)

	if !strings.Contains(*prompt, "Re-derivation Mode") {
		t.Errorf("an incomplete scope must escalate to the re_derivation mode directive, got (first 300 chars): %s", truncate(*prompt, 300))
	}
	if strings.Contains(*prompt, "Delta Pass") {
		t.Error("an incomplete scope must NOT select the delta directive (the delta anchor would be partial)")
	}
	// The incompleteness warning rides the scope section — the verifier is
	// told WHY the pass is full.
	if !strings.Contains(*prompt, "INCOMPLETE") {
		t.Errorf("the incomplete-scope warning is missing from the directive, got (first 400 chars): %s", truncate(*prompt, 400))
	}
}

// TestDefaultGoalVerifier_DeltaReDerivation_SelectsScopedRecheckDirective — a
// repeat adjudication in re_derivation mode over a complete scope selects the
// delta re-derivation directive: the delegation is a SCOPED re-check of the
// unresolved findings and the change scope, not a fresh full re-execution.
func TestDefaultGoalVerifier_DeltaReDerivation_SelectsScopedRecheckDirective(t *testing.T) {
	o, prompt := newPromptCapturingVerifierOrchestrator(t)
	gs := deltaPassFixture()
	gs.VerificationMode = goal.VerificationModeReDerivation
	ctx := withGoalTurnScope(context.Background(), completeScopeFixture())
	runVerifierPass(ctx, t, o, prompt, gs)

	if !strings.Contains(*prompt, "Re-derivation Mode") || !strings.Contains(*prompt, "Delta Pass") {
		t.Errorf("a repeat re_derivation adjudication must select the delta re-derivation directive, got (first 300 chars): %s", truncate(*prompt, 300))
	}
	if !strings.Contains(*prompt, "SCOPED, read-only re-check") {
		t.Errorf("the delta re-derivation directive must instruct a SCOPED re-check, not a full re-execution, got (first 400 chars): %s", truncate(*prompt, 400))
	}
	if !strings.Contains(*prompt, "F1 — core/goal/types.go") || !strings.Contains(*prompt, "/ws/core/goal/types.go") {
		t.Errorf("the scoped re-check directive must carry the findings checklist and the scope paths")
	}
}
