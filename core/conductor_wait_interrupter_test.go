package core

// Per-request WaitInterrupter lifecycle (ADR-136): the orchestrator installs
// one interrupter per request next to the pause signal, RunConductor injects
// it into the run context (and the E2S loop wiring does the same, bypassing
// RunConductor), while subagentCtx / redelegTaskCtx / the goal verifier strip
// it — a subagent never receives live messages, so its waits stay
// non-interruptible. InterruptParkedWait is the user-action entry; with no
// request in flight it is a no-op. Context-strip tests follow
// conductor_ctx_hygiene_test.go.

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/router"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// probeParkSeconds selects the deterministic park leg of parkWaitTool: the
// input {"seconds":300} parks through the registration handshake below;
// every other input passes through to the REAL wait tool untouched (the
// {"seconds":0.3} legs exercise the real tool's normal completion inside the
// same run).
const probeParkSeconds = 300

// parkWaitTool registers under the wait name in a test registry. The 300s
// leg is the deterministic park handshake: it registers with the interrupter
// the dispatched context carried FIRST (exactly the real wait tool's
// protocol — registering before the park is what makes a close-broadcast
// interrupt land), THEN signals the test, then selects on the registration
// signal. The test can therefore interrupt race-free: the registration is
// causally before the park signal. The result content replicates the real
// tool's interrupted shape; the real tool's exact strings are pinned by
// core/tools and its normal-completion path runs in the 0.3s legs.
type parkWaitTool struct {
	*coretools.WaitTool
	park chan struct{}
	once sync.Once
	mu   sync.Mutex
	iv   *coretools.WaitInterrupter
}

func (t *parkWaitTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params struct {
		Seconds *float64 `json:"seconds"`
	}
	if err := json.Unmarshal(input, &params); err != nil || params.Seconds == nil || *params.Seconds != probeParkSeconds {
		return t.WaitTool.Execute(ctx, input)
	}

	iv := coretools.WaitInterrupterFrom(ctx)
	t.mu.Lock()
	t.iv = iv
	t.mu.Unlock()
	if iv == nil {
		// A missing interrupter would park forever — fail the run loudly
		// instead of hanging it.
		return sdktools.ToolResult{Content: "probe: no wait interrupter in context", IsError: true}, nil
	}
	reg, release := iv.RegisterWait()
	defer release()
	t.once.Do(func() { close(t.park) })
	select {
	case <-reg.Signal():
		return sdktools.ToolResult{
			Content: "Waited 0s of 300s. Interrupted: the user sent a message. Not an error — the message follows as the next user message.",
		}, nil
	case <-ctx.Done():
		return sdktools.ToolResult{}, ctx.Err()
	}
}

func (t *parkWaitTool) observedIV() *coretools.WaitInterrupter {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.iv
}

// requestText returns every message content of a recorded request, joined.
func requestText(req llm.ChatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// --- context hygiene: the subagent boundaries strip the interrupter ---

// TestSubagentCtxAndRedelegTaskCtx_StripsWaitInterrupter pins the
// wait-interruption boundary: a child's waits must stay non-interruptible —
// subagents never receive live messages (session-lifecycle.md), so an
// inherited interrupter would let the MAIN request's InterruptParkedWait wake
// a child parked in wait/wait_for_*. Both context builders that build child
// contexts must clear it (mirrors the delegation-catalog strip).
func TestSubagentCtxAndRedelegTaskCtx_StripsWaitInterrupter(t *testing.T) {
	iv := coretools.NewWaitInterrupter()
	ctx := coretools.WithWaitInterrupter(context.Background(), iv)

	if got := coretools.WaitInterrupterFrom(ctx); got != iv {
		t.Fatal("fixture: the parent context must carry the interrupter before the boundary")
	}

	sub := subagentCtx(ctx)
	if got := coretools.WaitInterrupterFrom(sub); got != nil {
		t.Fatalf("subagentCtx must strip the wait interrupter, got %T", got)
	}
	// The stripped context keeps the legacy behavior: a nil interrupter
	// registers nothing, so nothing can fire (nil-receiver safety, step 1).
	reg, release := coretools.WaitInterrupterFrom(sub).RegisterWait()
	if reg != nil {
		t.Error("a nil interrupter must return a nil registration")
	}
	release()

	// The redelegating boundary keeps the child delegation machinery but
	// strips the interrupter the same way.
	l := &conductorLauncher{}
	childReg := coretools.NewDelegationRegistryWithDepth(1)
	redelegCtx := l.redelegTaskCtx(coretools.WithWaitInterrupter(context.Background(), iv), childReg)
	if got := coretools.WaitInterrupterFrom(redelegCtx); got != nil {
		t.Fatalf("redelegTaskCtx must strip the wait interrupter, got %T", got)
	}
	if reg := coretools.DelegationRegistryFrom(redelegCtx); reg != childReg {
		t.Error("the interrupter strip must not remove the re-injected child delegation registry")
	}
}

// --- InterruptParkedWait idle semantics ---

// TestInterruptParkedWait_NoopWithoutRequest pins the no-op contract: with no
// request in flight (fresh orchestrator, or after the request-scoped clear)
// InterruptParkedWait returns false and never panics.
func TestInterruptParkedWait_NoopWithoutRequest(t *testing.T) {
	o := newGoalTestOrchestrator()

	if o.InterruptParkedWait("the user sent a message") {
		t.Error("a fresh orchestrator has no active interrupter — must answer false")
	}

	// The same holds after the request-scoped clear ran (defer on request exit).
	release := o.installWaitInterrupter()
	if o.activeWaitInterrupter.Load() == nil {
		t.Fatal("fixture: the interrupter must be installed before the clear")
	}
	release()
	if o.InterruptParkedWait("late") {
		t.Error("after the request-scoped clear InterruptParkedWait must answer false")
	}
}

// --- the Conductor run reaches the interrupter ---

// TestRunConductor_InterruptReachesParkedWait is the end-to-end acceptance
// criterion: a wait parked inside a real Conductor run is ended early by
// InterruptParkedWait — the tool's dispatched context carries the REQUEST's
// interrupter, the interrupted observation reaches the model as the tool
// result, the run continues (a later real wait completes normally — the
// interrupt did not poison the interrupter or the wiring), and the run
// finishes instead of blocking out the clock.
func TestRunConductor_InterruptReachesParkedWait(t *testing.T) {
	registry := createTestRegistry()
	probe := &parkWaitTool{WaitTool: coretools.NewWaitTool(), park: make(chan struct{})}
	registry.Register(probe)

	caller := &mockLLMCaller{responses: []*llm.ChatResponse{
		assistantToolCall("w1", "wait", `{"seconds":300}`),
		assistantToolCall("w2", "wait", `{"seconds":0.3}`),
		executorFinishResponse("done waiting"),
	}}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		LLM:            caller,
		ToolExec:       registry,
		ToolRegistry:   registry,
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	// Request entry: install the interrupter (HandleMessage/Resume do this via
	// defer; the test mirrors the protocol directly), THEN build the deps the
	// request would build.
	release := o.installWaitInterrupter()
	defer release()
	iv := o.activeWaitInterrupter.Load()

	deps1 := o.buildConductorDeps(nil, nil)
	if deps1.waitInterrupter != iv {
		t.Fatal("deps built inside the request must carry the request's interrupter")
	}

	availableTools := registry.ListFiltered(nil)
	bb := conductor.NewMapBlackboard()
	ctx := WithComplexity(WithDomain(context.Background(), "general"), 2)

	type runOutcome struct {
		result *conductor.ExecutionResult
		err    error
	}
	outCh := make(chan runOutcome, 1)
	go func() {
		result, err := RunConductor(ctx, "wait for the build to warm up", bb, availableTools, deps1, "")
		outCh <- runOutcome{result, err}
	}()

	select {
	case <-probe.park:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the wait tool to park")
	}
	if got := probe.observedIV(); got != iv {
		t.Fatalf("the dispatched wait context carried %T, want the request's interrupter (pointer equality)", got)
	}
	if !o.InterruptParkedWait("the user sent a message") {
		t.Fatal("InterruptParkedWait must return true while a wait is parked")
	}

	var out runOutcome
	select {
	case out = <-outCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the interrupted run to finish")
	}
	if out.err != nil {
		t.Fatalf("run error = %v, want nil (an interrupted wait is not an error)", out.err)
	}
	if out.result == nil || out.result.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("run status = %+v, want success", out.result)
	}
	// The interrupted observation reached the trajectory as the tool result:
	// the second step carries the non-error interrupted wording with the cause.
	if len(out.result.Steps) < 2 {
		t.Fatalf("run steps = %d, want the interrupted wait and the follow-up wait", len(out.result.Steps))
	}
	if obs := out.result.Steps[0].Observation; !strings.Contains(obs, "Interrupted: the user sent a message") {
		t.Errorf("step 0 observation = %.300s, want the interrupted wording", obs)
	}
	// The follow-up real wait completed normally: the interrupt consumed only
	// the parked wait, and the wiring still serves later waits.
	if obs := out.result.Steps[1].Observation; !strings.Contains(obs, "Waited 0.3s") {
		t.Errorf("step 1 observation = %.300s, want the follow-up wait's normal completion", obs)
	}

	// A finished wait deregistered itself: nothing left to interrupt while the
	// request is technically still "in flight" under the manually installed
	// signal (the real request lifecycle clears the pointer on exit — covered
	// by the E2S test and the no-op test above).
	if o.InterruptParkedWait("late") {
		t.Error("a finished wait must not be interruptable after the fact")
	}
}

// --- the goal loop reaches the interrupter ---

// TestGoalLoopTurns_CarryRequestWaitInterrupter pins the goal-loop reach: the
// loop builds FRESH per-turn deps inside the request (orchestrator_goal.go
// per-turn buildConductorDeps), so every goal turn's Conductor run —
// derivation, executor turns — carries the request's interrupter, and a wait
// parked in a goal turn is interruptable exactly like a plain run's.
func TestGoalLoopTurns_CarryRequestWaitInterrupter(t *testing.T) {
	o := newGoalTestOrchestrator()

	release := o.installWaitInterrupter()
	defer release()
	iv := o.activeWaitInterrupter.Load()

	recorder := &goalSeedRecorder{}
	o.goalTurnRunner = recorder.run

	gs := &goal.GoalState{
		Condition: "ship it",
		Status:    goal.StatusActive,
		CreatedAt: time.Now(),
	}
	bb := conductor.NewMapBlackboard()
	routing := &router.RoutingDecision{Domain: "general", Complexity: 3}

	result, err := o.resumeGoalLoop(
		context.Background(), "work the goal", bb, nil, "", routing, gs, nil, "", "",
	)
	if err != nil {
		t.Fatalf("resumeGoalLoop failed: %v", err)
	}
	if result == nil || result.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("result status = %+v, want success", result)
	}
	if recorder.turns != 1 {
		t.Fatalf("turn runner ran %d times, want 1", recorder.turns)
	}
	if got := recorder.turn1Deps.waitInterrupter; got != iv {
		t.Fatalf("the goal turn's deps carried %T, want the request's interrupter (pointer equality)", got)
	}
}

// --- the goal verifier is stripped ---

// ivRecordingExec records the interrupter every dispatched context carried —
// a stand-in executor so the verifier pass can be driven without a real park.
type ivRecordingExec struct {
	mu  sync.Mutex
	saw map[string]*coretools.WaitInterrupter
	// declare, when non-nil, routes declare_verification dispatches through
	// the real verdict tool so the pass's context sink records the outcome —
	// the recorder itself only observes the dispatch contexts.
	declare *coretools.DeclareVerificationTool
}

func (e *ivRecordingExec) Execute(ctx context.Context, name string, args json.RawMessage) (sdktools.ToolResult, error) {
	e.mu.Lock()
	if e.saw == nil {
		e.saw = make(map[string]*coretools.WaitInterrupter)
	}
	e.saw[name] = coretools.WaitInterrupterFrom(ctx)
	e.mu.Unlock()
	if name == "declare_verification" && e.declare != nil {
		return e.declare.Execute(ctx, args)
	}
	return sdktools.ToolResult{Content: "ok:" + name}, nil
}

func (e *ivRecordingExec) GetToolSource(string) string { return "core" }
func (e *ivRecordingExec) IsToolUntrusted(string) bool { return false }
func (e *ivRecordingExec) CacheStrategy(context.Context, string, json.RawMessage) sdktools.CacheMode {
	return sdktools.CacheModeDefault
}

func (e *ivRecordingExec) sawIV(name string) *coretools.WaitInterrupter {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.saw[name]
}

// TestDefaultGoalVerifier_StripsWaitInterrupter pins the verifier strip: the
// pass is a subagent conduit (its re-derivation children run through
// subagentCtx), so its own tool contexts — a parked wait included — must carry
// NO interrupter even though the caller handed it goal-loop deps that had one.
func TestDefaultGoalVerifier_StripsWaitInterrupter(t *testing.T) {
	exec := &ivRecordingExec{declare: coretools.NewDeclareVerificationTool()}
	caller := &mockLLMCaller{responses: []*llm.ChatResponse{
		assistantToolCall("v1", "wait", `{"seconds":300}`),
		assistantToolCall("v2", "declare_verification",
			`{"confirmed":true,"reason":"clean","evidence":[{"type":"command","ref":"go test ./...","summary":"ok"}]}`),
		executorFinishResponse("verified"),
	}}
	o := NewOrchestrator(OrchestratorConfig{}, OrchestratorDeps{
		LLM:            caller,
		ToolExec:       exec,
		ToolRegistry:   createTestRegistry(),
		TokenCounter:   llm.NewSimpleTokenCounter(),
		ContextFactory: testContextFactory,
		Emitter:        &mockEmitter{},
		CircuitBreaker: defaultCircuitBreakerConfig,
	})

	release := o.installWaitInterrupter()
	defer release()

	// The fixture hands the verifier the goal loop's own per-turn deps — built
	// inside the request, so they DO carry the interrupter.
	deps := o.buildConductorDeps(nil, nil)
	if deps.waitInterrupter == nil {
		t.Fatal("fixture: the goal-loop deps must carry the interrupter before the verifier strips it")
	}

	gs := &goal.GoalState{
		Status:           goal.StatusActive,
		Condition:        "the bug is fixed",
		VerifyClause:     "no error",
		VerificationMode: goal.VerificationModeExecutable,
	}
	available := []sdktools.ToolDescriptor{
		{Name: "wait", Group: sdktools.GroupSystem},
		{Name: "declare_verification", Group: sdktools.GroupSystem},
		{Name: "finish", Group: sdktools.GroupSystem},
	}
	outcome, err := o.defaultGoalVerifier(
		WithComplexity(context.Background(), 1), gs, &goal.Verdict{Status: "met"},
		"msg", "work", conductor.NewMapBlackboard(), available, deps,
	)
	if err != nil {
		t.Fatalf("defaultGoalVerifier returned error: %v", err)
	}
	if outcome == nil {
		t.Fatal("expected a non-nil outcome (the declared verdict)")
	}
	if got := exec.sawIV("wait"); got != nil {
		t.Fatalf("the verifier's wait context carried %T, want nil — its waits must stay non-interruptible", got)
	}
}

// --- the E2S loop reaches the interrupter ---

// TestHandleMessage_E2S_InterruptReachesParkedWait is the E2S acceptance
// criterion: the loop bypasses RunConductor, so runE2SWithState injects the
// request's interrupter itself — a wait parked inside an E2S action dispatch
// is ended early by InterruptParkedWait, a later real wait completes
// normally, and the request-scoped clear on HandleMessage exit makes a late
// interrupt a no-op.
func TestHandleMessage_E2S_InterruptReachesParkedWait(t *testing.T) {
	registry := sdktools.NewToolRegistry()
	probe := &parkWaitTool{WaitTool: coretools.NewWaitTool(), park: make(chan struct{})}
	registry.Register(probe)

	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		e2sStepResponse("e2s-w1", `{}`, "wait", `{"seconds":300}`),
		e2sStepResponse("e2s-w2", `{}`, "wait", `{"seconds":0.3}`),
		e2sFinishResponse("e2s-w3", "done"),
	}}
	o := newE2STestOrchestrator(mockLLM, registry, &mockEmitter{}, nil)

	type runOutcome struct {
		result *HandleResult
		err    error
	}
	outCh := make(chan runOutcome, 1)
	go func() {
		result, err := o.HandleMessage(context.Background(), "wait a bit in e2s mode", "session-e2s-wait", HandleOptions{E2S: true})
		outCh <- runOutcome{result, err}
	}()

	select {
	case <-probe.park:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the E2S wait action to park")
	}
	iv := o.activeWaitInterrupter.Load()
	if iv == nil {
		t.Fatal("no interrupter installed while the E2S request is in flight")
	}
	if got := probe.observedIV(); got != iv {
		t.Fatalf("the E2S-dispatched wait context carried %T, want the request's interrupter (pointer equality)", got)
	}
	if !o.InterruptParkedWait("the user sent a message") {
		t.Fatal("InterruptParkedWait must return true while the E2S wait is parked")
	}

	var out runOutcome
	select {
	case out = <-outCh:
	case <-time.After(5 * time.Second):
		t.Fatal("timeout waiting for the interrupted E2S run to finish")
	}
	if out.err != nil {
		t.Fatalf("HandleMessage error = %v, want nil (an interrupted wait is not an error)", out.err)
	}
	if out.result == nil || out.result.Status != conductor.ExecutionStatusSuccess {
		t.Fatalf("HandleResult status = %+v, want success", out.result)
	}
	if len(mockLLM.calls) < 2 {
		t.Fatalf("LLM calls = %d, want the interrupted observation to reach the next turn", len(mockLLM.calls))
	}
	if text := requestText(mockLLM.calls[1]); !strings.Contains(text, "Interrupted: the user sent a message") {
		t.Errorf("the second turn does not carry the interrupted observation, got: %.300s", text)
	}
	// The follow-up real wait completed normally inside the same loop.
	if len(mockLLM.calls) < 3 {
		t.Fatalf("LLM calls = %d, want the follow-up wait to reach a third turn", len(mockLLM.calls))
	}
	if text := requestText(mockLLM.calls[2]); !strings.Contains(text, "Waited 0.3s") {
		t.Errorf("the third turn does not carry the follow-up wait's normal completion, got: %.300s", text)
	}

	// The request exited: its deferred clear ran, so a late interrupt is a no-op.
	if o.InterruptParkedWait("late") {
		t.Error("after HandleMessage returned the interrupter must be cleared (a late interrupt is a no-op)")
	}
}
