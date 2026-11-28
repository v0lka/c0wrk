package core

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/sp4rk/agent/router"
	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/orchestration"
	sdktools "github.com/v0lka/sp4rk/tools"
)

// modelProfilesNarrowingOn / modelProfilesNarrowingOff are the two ModelProfilesSettings shapes the goal
// guard keys on: both the master toggle and the essential-tools variant.
func modelProfilesNarrowingOn() ModelProfilesSettings {
	return ModelProfilesSettings{Enabled: true, EssentialTools: ModelProfilesEssentialSettings{Enabled: true}}
}

// TestModelProfilesEssentialToolsEnabled_Combinations pins the predicate the guard uses:
// only master-on AND variant-on is "narrowing active". Every other combination
// leaves goal mode untouched (behavior unchanged).
func TestModelProfilesEssentialToolsEnabled_Combinations(t *testing.T) {
	cases := []struct {
		name          string
		modelProfiles ModelProfilesSettings
		want          bool
	}{
		{"master off, variant on", ModelProfilesSettings{Enabled: false, EssentialTools: ModelProfilesEssentialSettings{Enabled: true}}, false},
		{"master on, variant off", ModelProfilesSettings{Enabled: true, EssentialTools: ModelProfilesEssentialSettings{Enabled: false}}, false},
		{"both off", ModelProfilesSettings{}, false},
		{"both on", modelProfilesNarrowingOn(), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: tc.modelProfiles}}
			if got := o.modelProfilesEssentialToolsEnabled(); got != tc.want {
				t.Errorf("modelProfilesEssentialToolsEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
}

// TestHandleMessage_GoalBlockedByModelProfiles verifies the core defense-in-depth: a
// fresh goal request is refused with ErrGoalBlockedByModelProfiles while the Model Profiles
// essential-tools narrowing is active — before any LLM work runs.
func TestHandleMessage_GoalBlockedByModelProfiles(t *testing.T) {
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{Message: llm.Message{Role: "assistant", Content: "should never run"}}, nil
		},
	}
	o := newE2STestOrchestrator(mockLLM, createTestRegistry(), nil, nil)
	o.config.ModelProfiles = modelProfilesNarrowingOn()

	result, err := o.HandleMessage(context.Background(), "achieve something", "session-modelProfiles-goal", HandleOptions{Goal: true})
	if !errors.Is(err, ErrGoalBlockedByModelProfiles) {
		t.Fatalf("HandleMessage error = %v, want ErrGoalBlockedByModelProfiles", err)
	}
	if result != nil {
		t.Errorf("HandleMessage result = %+v, want nil on the block", result)
	}
	mockLLM.mu.Lock()
	calls := len(mockLLM.calls)
	mockLLM.mu.Unlock()
	if calls != 0 {
		t.Errorf("LLM calls = %d, want 0 — the block must precede any goal work", calls)
	}
}

// TestResumeGoalLoop_BlockedByModelProfiles verifies the paused-goal defense-in-depth:
// re-entering the goal loop is refused with ErrGoalBlockedByModelProfiles while the
// narrowing is active, before the turn runner runs or the goal status is
// mutated.
func TestResumeGoalLoop_BlockedByModelProfiles(t *testing.T) {
	o := newGoalTestOrchestrator()
	o.config.ModelProfiles = modelProfilesNarrowingOn()
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	pausedGS := &goal.GoalState{
		Condition:    "ship the feature",
		VerifyClause: "go test ./...",
		TurnCount:    2,
		Status:       goal.StatusActive,
		CreatedAt:    time.Now(),
	}

	result, err := o.resumeGoalLoop(
		context.Background(), "resume the goal", orchestration.NewMapBlackboard(), nil, "",
		&router.RoutingDecision{Domain: "general", Complexity: 3}, pausedGS, nil, "", "",
	)
	if !errors.Is(err, ErrGoalBlockedByModelProfiles) {
		t.Fatalf("resumeGoalLoop error = %v, want ErrGoalBlockedByModelProfiles", err)
	}
	if result != nil {
		t.Errorf("resumeGoalLoop result = %+v, want nil on the block", result)
	}
	if recorder.turns != 0 {
		t.Errorf("turn runner invoked %d times, want 0 — the block must precede the loop", recorder.turns)
	}
}

// TestResumeGoalLoop_NarrowingOff_Proceeds pins "behavior unchanged when ModelProfiles
// is off": with the master toggle off (variant on), a paused goal resumes into
// the goal loop exactly as before.
func TestResumeGoalLoop_NarrowingOff_Proceeds(t *testing.T) {
	o := newGoalTestOrchestrator()
	o.config.ModelProfiles = ModelProfilesSettings{Enabled: false, EssentialTools: ModelProfilesEssentialSettings{Enabled: true}}
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	pausedGS := &goal.GoalState{
		Condition:    "ship the feature",
		VerifyClause: "go test ./...",
		TurnCount:    2,
		Status:       goal.StatusActive,
		CreatedAt:    time.Now(),
	}
	if _, err := o.resumeGoalLoop(
		context.Background(), "resume the goal", orchestration.NewMapBlackboard(), nil, "",
		nil, pausedGS, nil, "", "",
	); err != nil {
		t.Fatalf("resumeGoalLoop failed: %v", err)
	}
	if recorder.turns != 1 {
		t.Fatalf("turn runner called %d times, want 1 (the loop must re-enter)", recorder.turns)
	}
}

// TestResumeGoalLoop_EssentialToolsOff_Proceeds pins "behavior unchanged when
// the essential-tools variant is off": master on but variant off leaves the
// goal resume path untouched.
func TestResumeGoalLoop_EssentialToolsOff_Proceeds(t *testing.T) {
	o := newGoalTestOrchestrator()
	o.config.ModelProfiles = ModelProfilesSettings{Enabled: true, EssentialTools: ModelProfilesEssentialSettings{Enabled: false}}
	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	pausedGS := &goal.GoalState{
		Condition:    "ship the feature",
		VerifyClause: "go test ./...",
		TurnCount:    2,
		Status:       goal.StatusActive,
		CreatedAt:    time.Now(),
	}
	if _, err := o.resumeGoalLoop(
		context.Background(), "resume the goal", orchestration.NewMapBlackboard(), nil, "",
		nil, pausedGS, nil, "", "",
	); err != nil {
		t.Fatalf("resumeGoalLoop failed: %v", err)
	}
	if recorder.turns != 1 {
		t.Fatalf("turn runner called %d times, want 1 (the loop must re-enter)", recorder.turns)
	}
}

// TestOrchestrator_SetModelProfilesSettings_OverridesBuildTimeSnapshot pins the runtime
// override contract (mirroring TestOrchestrator_SetE2SSettings_OverridesBuildTimeGate):
// an orchestrator built with the narrowing OFF must honor a later
// SetModelProfilesSettings(narrowing ON) — and, crucially, a later SetModelProfilesSettings(narrowing
// OFF) must clear it again — without a rebuild. This is the recovery path the
// documented error message promises ("disable the Model Profiles profile ... to use
// goal mode") for an already-live session.
func TestOrchestrator_SetModelProfilesSettings_OverridesBuildTimeSnapshot(t *testing.T) {
	o := newGoalTestOrchestrator()
	o.config.ModelProfiles = ModelProfilesSettings{} // built with the narrowing off

	if o.modelProfilesEssentialToolsEnabled() {
		t.Fatal("precondition: narrowing must read off at build time")
	}

	// A runtime toggle turns the narrowing ON: the guard must now fire.
	o.SetModelProfilesSettings(modelProfilesNarrowingOn())
	if !o.modelProfilesEssentialToolsEnabled() {
		t.Fatal("SetModelProfilesSettings did not take effect: narrowing still reads off")
	}
	pausedGS := &goal.GoalState{Condition: "x", Status: goal.StatusActive, CreatedAt: time.Now()}
	if _, err := o.resumeGoalLoop(
		context.Background(), "resume", orchestration.NewMapBlackboard(), nil, "",
		nil, pausedGS, nil, "", "",
	); !errors.Is(err, ErrGoalBlockedByModelProfiles) {
		t.Fatalf("resumeGoalLoop error = %v, want ErrGoalBlockedByModelProfiles after runtime narrowing ON", err)
	}

	// Turning it back OFF must also take effect: the recovery path works for a
	// live orchestrator (no restart, no rebuild).
	o.SetModelProfilesSettings(ModelProfilesSettings{})
	if o.modelProfilesEssentialToolsEnabled() {
		t.Fatal("SetModelProfilesSettings did not clear the narrowing")
	}
}

// TestHandleMessage_GoalBlockedByModelProfiles_RuntimeNarrowingOn verifies HandleMessage's
// goal guard reads the runtime override, not the stale build-time snapshot: an
// orchestrator built with ModelProfiles off that a later SetModelProfilesSettings narrows must
// refuse a goal before any LLM work runs.
func TestHandleMessage_GoalBlockedByModelProfiles_RuntimeNarrowingOn(t *testing.T) {
	mockLLM := &mockLLMCaller{
		callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
			return &llm.ChatResponse{Message: llm.Message{Role: "assistant", Content: "should never run"}}, nil
		},
	}
	o := newE2STestOrchestrator(mockLLM, createTestRegistry(), nil, nil)
	// Built with ModelProfiles off (zero value) — goal allowed at build time.
	o.SetModelProfilesSettings(modelProfilesNarrowingOn())

	result, err := o.HandleMessage(context.Background(), "achieve something", "session-modelProfiles-goal-runtime", HandleOptions{Goal: true})
	if !errors.Is(err, ErrGoalBlockedByModelProfiles) {
		t.Fatalf("HandleMessage error = %v, want ErrGoalBlockedByModelProfiles after runtime narrowing ON", err)
	}
	if result != nil {
		t.Errorf("HandleMessage result = %+v, want nil on the block", result)
	}
	mockLLM.mu.Lock()
	calls := len(mockLLM.calls)
	mockLLM.mu.Unlock()
	if calls != 0 {
		t.Errorf("LLM calls = %d, want 0 — the block must precede any goal work", calls)
	}
}

// TestApplyModelProfilesPromptProfile_LiteGatesOnEffectiveSettings pins that the helper
// shared by prepareRequestContext AND Resume (the Issue 7 fix) carries the Lite
// profile into the context from the effective settings — including the runtime
// override — so a resumed goal's specialized verifier run gets the same Lite
// directive the fresh path did.
func TestApplyModelProfilesPromptProfile_LiteGatesOnEffectiveSettings(t *testing.T) {
	o := &Orchestrator{}

	if modelProfilesLiteFromCtx(o.applyModelProfilesPromptProfile(context.Background())) {
		t.Fatal("lite must be off with a zero ModelProfiles config")
	}

	o.SetModelProfilesSettings(ModelProfilesSettings{
		Enabled:      true,
		SystemPrompt: ModelProfilesSystemPromptSettings{Lite: true, FewShot: true, ReasoningScaffold: true},
	})
	ctx := o.applyModelProfilesPromptProfile(context.Background())
	if !modelProfilesLiteFromCtx(ctx) {
		t.Fatal("applyModelProfilesPromptProfile did not set the lite key from the effective settings")
	}
	p, ok := modelProfilesPromptProfileFromCtx(ctx)
	if !ok || !p.FewShot || !p.ReasoningScaffold {
		t.Fatalf("lite sub-toggle flags not carried: %+v (ok=%v)", p, ok)
	}

	// Master off → lite off even with the variant on (defense-in-depth).
	o.SetModelProfilesSettings(ModelProfilesSettings{Enabled: false, SystemPrompt: ModelProfilesSystemPromptSettings{Lite: true}})
	if modelProfilesLiteFromCtx(o.applyModelProfilesPromptProfile(context.Background())) {
		t.Fatal("lite must be off when the master toggle is off")
	}
}

// ----------------------------------------------------------------------------
// wait-tools knob on the never-narrowed goal path (specs/domains/model-profiles.md)
// ----------------------------------------------------------------------------

// goalWaitStripInput is a goal-run tool list: ordinary tools, the goal-loop
// tooling that must survive untouched, and the three wait tools the knob
// removes.
func goalWaitStripInput() []sdktools.ToolDescriptor {
	return []sdktools.ToolDescriptor{
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore},
		{Name: ToolWait, SourceCategory: sdktools.SourceCategoryCore},
		{Name: "declare_goal_status", SourceCategory: sdktools.SourceCategoryCore},
		{Name: ToolWaitForOne, SourceCategory: sdktools.SourceCategoryCore},
		{Name: "bash_exec", SourceCategory: sdktools.SourceCategoryCore},
		{Name: ToolWaitForAll, SourceCategory: sdktools.SourceCategoryCore},
	}
}

// goalToolListRecorder captures the tool list handed to the FIRST goal turn and
// declares a "met" verdict so the loop exits after that turn.
type goalToolListRecorder struct {
	mu      sync.Mutex
	turns   int
	toolLen int
	names   []string
}

func (r *goalToolListRecorder) run(
	ctx context.Context,
	_ int,
	_ string,
	_ orchestration.Blackboard,
	toolList []sdktools.ToolDescriptor,
	_ string,
	_ []llm.Message,
	_ conductorDeps,
) (int, *orchestration.ExecutionResult, error) {
	r.mu.Lock()
	r.turns++
	if r.turns == 1 {
		r.toolLen = len(toolList)
		for _, d := range toolList {
			r.names = append(r.names, d.Name)
		}
		slices.Sort(r.names)
	}
	r.mu.Unlock()
	if sink := tools.GoalStatusSinkFrom(ctx); sink != nil {
		sink.Declare(*metVerdict("goal met"))
	}
	return 2, &orchestration.ExecutionResult{}, nil
}

// assertGoalToolList checks the recorded first-turn tool list against the
// knob's expected effect: with the knob off exactly the wait tools are gone
// and the goal-loop tooling is intact; with the knob on nothing is removed.
func assertGoalToolList(t *testing.T, recorder *goalToolListRecorder, waitTools bool) {
	t.Helper()
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	if recorder.turns == 0 {
		t.Fatal("turn runner never invoked — the goal loop did not reach runGoalTurns")
	}
	for _, wait := range []string{ToolWait, ToolWaitForOne, ToolWaitForAll} {
		if got := slices.Contains(recorder.names, wait); got != waitTools {
			t.Errorf("tool %q present = %v, want %v (first-turn tools: %v)", wait, got, waitTools, recorder.names)
		}
	}
	// Narrowing is never applied on the goal path — SelectTools would have
	// dropped the unpinned bash_exec/declare_goal_status.
	for _, want := range []string{"read_file", "bash_exec", "declare_goal_status"} {
		if !slices.Contains(recorder.names, want) {
			t.Errorf("goal-loop tool %q missing from the first-turn list %v — only the wait strip may run here", want, recorder.names)
		}
	}
}

// TestApplyModelProfilesWaitStrip_Combinations pins the narrowing-independent
// helper: master off → the input slice itself regardless of the knob; master
// on + knob on → untouched; master on + knob off → exactly the three wait
// tools removed with the rest intact and in order, whether or not the
// tool-subset narrowing variant is on.
func TestApplyModelProfilesWaitStrip_Combinations(t *testing.T) {
	in := goalWaitStripInput()
	settings := func(enabled, narrowing, waitTools bool) ModelProfilesSettings {
		return ModelProfilesSettings{Enabled: enabled, EssentialTools: ModelProfilesEssentialSettings{
			Enabled: narrowing, WaitTools: waitTools,
		}}
	}

	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: settings(false, true, false)}}
	got := o.applyModelProfilesWaitStrip(in)
	if len(got) != len(in) || &got[0] != &in[0] {
		t.Errorf("master OFF: must return the input slice itself, got %d tools", len(got))
	}
	o = &Orchestrator{config: OrchestratorConfig{ModelProfiles: settings(true, true, true)}}
	got = o.applyModelProfilesWaitStrip(in)
	if len(got) != len(in) || &got[0] != &in[0] {
		t.Errorf("knob ON: must return the input slice itself, got %d tools", len(got))
	}

	for _, narrowing := range []bool{false, true} {
		o = &Orchestrator{config: OrchestratorConfig{ModelProfiles: settings(true, narrowing, false)}}
		got = o.applyModelProfilesWaitStrip(in)
		if names := orderedToolNames(got); !equalNames([]string{"read_file", "declare_goal_status", "bash_exec"}, names) {
			t.Errorf("narrowing=%v + knob OFF: got %v, want exactly the non-wait tools in order", narrowing, names)
		}
	}
}

// TestResumeGoalLoop_WaitToolsKnobOff_StripsWaitTools pins the RESUMED goal
// entry: with master on, narrowing off (the only shape that reaches the loop)
// and `wait_tools: false`, the goal turn's tool list carries none of the wait
// tools while the goal-loop tooling stays intact — the operator's explicit
// disable must bind here exactly as on the Conductor path. The knob-on
// control proves the strip (not the path) removes them.
func TestResumeGoalLoop_WaitToolsKnobOff_StripsWaitTools(t *testing.T) {
	for _, tc := range []struct {
		name      string
		waitTools bool
	}{
		{"knob off strips the wait tools", false},
		{"knob on keeps them", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := newGoalTestOrchestrator()
			o.config.ModelProfiles = ModelProfilesSettings{Enabled: true, EssentialTools: ModelProfilesEssentialSettings{Enabled: false, WaitTools: tc.waitTools}}
			recorder := &goalToolListRecorder{}
			o.goalTurnRunner = recorder.run
			pausedGS := &goal.GoalState{Condition: "ship it", VerifyClause: "go test ./...", Status: goal.StatusActive, CreatedAt: time.Now()}

			if _, err := o.resumeGoalLoop(
				context.Background(), "resume the goal", orchestration.NewMapBlackboard(), goalWaitStripInput(), "",
				nil, pausedGS, nil, "", "",
			); err != nil {
				t.Fatalf("resumeGoalLoop failed: %v", err)
			}
			assertGoalToolList(t, recorder, tc.waitTools)
		})
	}
}

// TestRunGoalLoopRouted_WaitToolsKnobOff_StripsWaitTools pins the FRESH goal
// entry through the real post-routing body (derivation conductor included):
// the wait strip runs at the top of runGoalLoopRouted, so the derivation sees
// a wait-free tool list and so does every goal turn. Knob-on control included.
func TestRunGoalLoopRouted_WaitToolsKnobOff_StripsWaitTools(t *testing.T) {
	for _, tc := range []struct {
		name      string
		waitTools bool
	}{
		{"knob off strips the wait tools", false},
		{"knob on keeps them", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			callIdx := 0
			mockLLM := &mockLLMCaller{callFn: func(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
				callIdx++
				if callIdx == 1 { // derivation conductor turn 1 → propose_goal
					return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
						ID: "pg1", Name: "propose_goal",
						Input: json.RawMessage(`{"condition":"ship it","verify":"go test ./..."}`),
					}}}, StopReason: "tool_use"}, nil
				}
				return &llm.ChatResponse{Message: llm.Message{Role: "assistant", ToolCalls: []llm.ToolCall{{
					ID: "fn1", Name: "finish", Input: json.RawMessage(`{"answer":"goal derived"}`),
				}}}, StopReason: "tool_use"}, nil
			}}
			registry := createTestRegistry()
			registry.Register(tools.NewProposeGoalTool())
			o := NewOrchestrator(OrchestratorConfig{
				ModelProfiles: ModelProfilesSettings{Enabled: true, EssentialTools: ModelProfilesEssentialSettings{Enabled: false, WaitTools: tc.waitTools}},
				GoalLoop:      GoalLoopSettings{Verification: "off"},
			}, OrchestratorDeps{
				Router:         newCoreRouter(mockLLM, 5),
				LLM:            mockLLM,
				ToolExec:       registry,
				ToolRegistry:   registry,
				TokenCounter:   llm.NewSimpleTokenCounter(),
				ContextFactory: testContextFactory,
				Emitter:        &spyEmitter{},
				CircuitBreaker: defaultCircuitBreakerConfig,
			})
			o.SetGoalProposer(&mockProposer{response: tools.GoalProposalResponse{Decision: "approve", Condition: "ship it", Verify: "go test ./..."}})
			recorder := &goalToolListRecorder{}
			o.goalTurnRunner = recorder.run

			ctx := sdktools.WithWorkspacePath(context.Background(), t.TempDir())
			if _, _, err := o.runGoalLoopRouted(
				ctx, "ship it", HandleOptions{}, orchestration.NewMapBlackboard(), goalWaitStripInput(), "",
				&router.RoutingDecision{Domain: "general", Complexity: 3}, false,
			); err != nil {
				t.Fatalf("runGoalLoopRouted failed: %v", err)
			}
			assertGoalToolList(t, recorder, tc.waitTools)
		})
	}
}
