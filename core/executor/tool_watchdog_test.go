package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// blockingToolExecutor is a ToolExecutor whose Execute blocks until release is
// closed (or ctx is cancelled), signalling started the first time it runs. It
// exists to prove that a tool which never returns cannot block the ReAct loop:
// the tool-call watchdog abandons the wait and the run completes.
type blockingToolExecutor struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
	runs    atomic.Int32
}

func newBlockingToolExecutor() *blockingToolExecutor {
	return &blockingToolExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (b *blockingToolExecutor) Execute(ctx context.Context, _ string, _ json.RawMessage) (tools.ToolResult, error) {
	b.runs.Add(1)
	b.once.Do(func() { close(b.started) })
	select {
	case <-b.release:
		return tools.ToolResult{Content: "released"}, nil
	case <-ctx.Done():
		return tools.ToolResult{}, ctx.Err()
	}
}

func (b *blockingToolExecutor) GetToolSource(string) string { return "core" }

func (b *blockingToolExecutor) IsToolUntrusted(string) bool { return false }

func (b *blockingToolExecutor) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// delayedToolExecutor returns successfully once the test releases its gate,
// modelling a slow-but-finite tool. Used to prove the watchdog is opt-in: with
// no timeout the run still completes normally. The tool parks on a channel the
// test closes — "slow" is an explicit release, not a wall-clock delay.
type delayedToolExecutor struct {
	started chan struct{} // signalled when the tool enters its execution
	gate    chan struct{} // closed by the test to release the answer
	result  tools.ToolResult
	runs    atomic.Int32
}

func (d *delayedToolExecutor) Execute(ctx context.Context, _ string, _ json.RawMessage) (tools.ToolResult, error) {
	d.runs.Add(1)
	if d.started != nil {
		select {
		case d.started <- struct{}{}:
		default:
		}
	}
	select {
	case <-d.gate:
		return d.result, nil
	case <-ctx.Done():
		return tools.ToolResult{}, ctx.Err()
	}
}

func (d *delayedToolExecutor) GetToolSource(string) string { return "core" }

func (d *delayedToolExecutor) IsToolUntrusted(string) bool { return false }

func (d *delayedToolExecutor) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// blockToolDescriptors is the single-tool catalog handed to Run by the watchdog
// tests.
func blockToolDescriptors() []tools.ToolDescriptor {
	return []tools.ToolDescriptor{{Name: "block_tool", Description: "blocks forever", Source: "core"}}
}

// runExecutorBounded runs exec.Run in a goroutine and fails the test if it does
// not return within the deadline. It proves the executor loop cannot be wedged
// by a stuck tool (no goroutine-driven hang).
func runExecutorBounded(ctx context.Context, t *testing.T, exec *Executor, defs []tools.ToolDescriptor) (*ExecutorResult, error) {
	t.Helper()
	type outcome struct {
		result *ExecutorResult
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		res, err := exec.Run(ctx, defs, newMockContextManager())
		done <- outcome{result: res, err: err}
	}()
	select {
	case out := <-done:
		return out.result, out.err
	case <-time.After(10 * time.Second):
		t.Fatal("Run did not return despite a blocking tool — the ReAct loop is wedged")
		return nil, nil
	}
}

func TestExecutor_Run_ToolCallTimeout_BlockingToolReturns(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) }) // unblock the detached goroutine

	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{}`)),
		},
	}
	exec := newExecutorDefaultHITL(mockLLM, blocking, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))
	exec.SetToolCallTimeout(40 * time.Millisecond)

	result, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())

	if !errors.Is(err, ErrToolTimeout) {
		t.Fatalf("expected ErrToolTimeout, got %v", err)
	}
	if result != nil {
		t.Errorf("expected a nil result on a tool-call timeout, got %+v", result)
	}
	if !strings.Contains(err.Error(), "block_tool") {
		t.Errorf("timeout error should name the tool, got %q", err.Error())
	}
	if got := blocking.runs.Load(); got != 1 {
		t.Errorf("blocking tool executed %d times, want 1", got)
	}
}

func TestExecutor_Run_ToolCallWatchdog_PauseWhileToolBlocked(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{}`)),
		},
	}
	exec := newExecutorDefaultHITL(mockLLM, blocking, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))

	// The checker only trips once the tool has actually started, so the
	// step-boundary check (which runs BEFORE dispatch) cannot fire first —
	// this proves the pause is observed mid-tool-call, not merely at a
	// boundary. c0wrk pause does not cancel ctx, so this is the only path
	// that can observe it while a tool is stuck.
	var tripped atomic.Bool
	exec.SetPauseChecker(func(context.Context) bool {
		select {
		case <-blocking.started:
			tripped.Store(true)
			return true
		default:
			return false
		}
	})

	result, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())

	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if result == nil {
		t.Fatal("expected a non-nil paused checkpoint")
	}
	if result.Finished {
		t.Error("expected Finished=false for a paused checkpoint")
	}
	if !tripped.Load() {
		t.Error("expected the pause checker to have tripped while the tool was in flight")
	}
}

func TestExecutor_Run_ToolCallTimeoutDisabled_RunCompletes(t *testing.T) {
	// With no timeout configured (the default) a tool that is still blocked
	// must run to completion: the watchdog is strictly opt-in. The test
	// releases the tool through its gate once the tool is in flight — no
	// wall-clock delay stands in for "the tool is slow".
	gate := make(chan struct{})
	delayed := &delayedToolExecutor{
		started: make(chan struct{}, 1),
		gate:    gate,
		result:  tools.ToolResult{Content: "hello world"},
	}
	go func() {
		<-delayed.started
		close(gate)
	}()
	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("read", "read_file", json.RawMessage(`{"path": "/tmp/x"}`)),
			llmResponseFinish("got it", "file content here"),
		},
	}
	exec := newExecutorDefaultHITL(mockLLM, delayed, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))
	// Deliberately no SetToolCallTimeout: the zero value disables the ceiling.

	result, err := runExecutorBounded(context.Background(), t, exec, []tools.ToolDescriptor{
		{Name: "read_file", Description: "read a file", Source: "core"},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !result.Finished {
		t.Error("expected Finished=true")
	}
	if result.Output != "file content here" {
		t.Errorf("Output = %q, want %q", result.Output, "file content here")
	}
	if got := delayed.runs.Load(); got != 1 {
		t.Errorf("slow tool executed %d times, want 1", got)
	}
}

func TestExecutor_ExecuteToolCall_ContextCancellationUnblocks(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	exec := NewExecutor(&mockLLMCaller{}, blocking, 10)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	go func() {
		<-blocking.started
		cancel()
	}()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

// TestExecutor_ExecuteToolCall_CancelWinsOverPauseTick pins the watchdog's
// cancellation outcome for an UNTRIPPED pause signal: when a tool is in
// flight and the context is cancelled while the checker stays false (a
// genuine stop), the run must report the cancellation, never a resumable
// pause — mirroring the step-boundary check. Every select outcome converges
// on it: the dead-context classification consults the checker, and an
// untripped checker never translates. (A CANCELED context with a TRIPPED
// signal is the opposite case: the pause's abandonment manifestation, covered
// by TestExecutor_ExecuteToolCall_CanceledWhilePauseTripped. A DEADLINE death
// with a tripped signal — the remaining load-bearing case of the tick arm's
// ctx-first check — is pinned by
// TestExecutor_ExecuteToolCall_DeadlineBeatsTrippedPauseTick.)
func TestExecutor_ExecuteToolCall_CancelWinsOverPauseTick(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	exec := NewExecutor(&mockLLMCaller{}, blocking, 10, withToolWatchdogInterval(2*time.Millisecond))
	// A checker installed but never tripped: the pause tick is armed (the
	// ticker runs) yet the signal stays false, so cancellation keeps its
	// authority through every arm.
	exec.SetPauseChecker(func(context.Context) bool { return false })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-blocking.started
		cancel()
	}()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation must win over an untripped pause tick: got %v, want context.Canceled", err)
	}
}

// TestExecutor_ExecuteToolCall_DeadlineBeatsTrippedPauseTick pins the tick
// arm's remaining load-bearing ctx-first case: a deadline-exceeded run
// context is a budget death that stays loud even when the pause checker is
// tripped — the tripped tick must never mask it as a resumable pause. (A
// CANCELED death with a tripped signal is the opposite case: the abandonment
// manifestation, checkpointing as ErrPaused.) Every select outcome converges
// on this result: the ctx.Done arm and the tick arm's ctx-first check resolve
// through pauseManifestedAsCancel, which deliberately excludes
// DeadlineExceeded, and a deadline echo passes through resolveAbandonedDrain's
// Canceled-only gate untouched.
func TestExecutor_ExecuteToolCall_DeadlineBeatsTrippedPauseTick(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	exec := NewExecutor(&mockLLMCaller{}, blocking, 10, withToolWatchdogInterval(time.Millisecond))
	// A checker installed and always tripped: without the ctx-first check in
	// the tick arm this deadline-exceeded run would be reported as a plain
	// ErrPaused — the exact regression this test guards.
	exec.SetPauseChecker(func(context.Context) bool { return true })

	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("a deadline-exceeded run must stay loud even with a tripped pause signal: got %v, want context.DeadlineExceeded", err)
	}
	if errors.Is(err, ErrPaused) {
		t.Fatalf("the tripped tick must never mask a budget death as a pause: %v", err)
	}
}

// TestExecutor_ExecuteToolCall_CanceledWhilePauseTripped_CheckpointsAsPause
// pins the abandonment manifestation: a CANCELED context while the pause
// signal is tripped is the pause reaching this executor through an abandoned
// ancestor context (a host dismissed a blocking tool on pause — e.g. a
// delegate wave), so executeToolCall reports the cooperative ErrPaused instead
// of the bare cancellation that would fail the subagent with "context
// canceled". The tool is deliberately context-oblivious (like a stuck syscall
// or the blocking delegate wave itself): a context-respecting tool would echo
// the cancellation through its own exit and be classified instead by
// resolveAbandonedDrain.
func TestExecutor_ExecuteToolCall_CanceledWhilePauseTripped_CheckpointsAsPause(t *testing.T) {
	oblivious := &ctxObliviousBlockingTool{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
	t.Cleanup(func() { close(oblivious.release) })

	exec := NewExecutor(&mockLLMCaller{}, oblivious, 10)
	exec.SetPauseChecker(func(context.Context) bool { return true })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-oblivious.started
		cancel()
	}()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("a canceled context with a tripped pause signal must checkpoint as ErrPaused, got %v", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("the abandonment manifestation must surface as ErrPaused, not the bare cancellation: %v", err)
	}
}

// TestExecutor_ExecuteToolCall_ContextRespectingToolEcho_CheckpointsAsPause
// pins the drained-outcome classification: a tool that respects its context
// returns the cancellation through its own exit, and that drained outcome is
// the abandonment echo — with a tripped pause signal it must checkpoint as
// ErrPaused, not surface the bare "context canceled" as the tool result.
func TestExecutor_ExecuteToolCall_ContextRespectingToolEcho_CheckpointsAsPause(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	exec := NewExecutor(&mockLLMCaller{}, blocking, 10)
	exec.SetPauseChecker(func(context.Context) bool { return true })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-blocking.started
		cancel()
	}()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("the abandonment echo of a context-respecting tool must checkpoint as ErrPaused, got %v", err)
	}
	if errors.Is(err, context.Canceled) {
		t.Fatalf("the abandonment echo must surface as ErrPaused, not the bare cancellation: %v", err)
	}
}

// ctxObliviousBlockingTool blocks until release regardless of context
// cancellation — the stand-in for a stuck syscall or a blocking delegate wave
// that cannot observe its derived context dying.
type ctxObliviousBlockingTool struct {
	started   chan struct{}
	release   chan struct{}
	onceStart sync.Once
	runs      atomic.Int32
}

func (b *ctxObliviousBlockingTool) Execute(_ context.Context, _ string, _ json.RawMessage) (tools.ToolResult, error) {
	b.runs.Add(1)
	b.onceStart.Do(func() { close(b.started) })
	<-b.release
	return tools.ToolResult{Content: "released"}, nil
}

func (b *ctxObliviousBlockingTool) GetToolSource(string) string { return "core" }

func (b *ctxObliviousBlockingTool) IsToolUntrusted(string) bool { return false }

func (b *ctxObliviousBlockingTool) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// TestExecutor_ExecuteToolCall_CancelWinsOverTimeoutArm pins the timeout arm's
// cancellation precedence: a run cancelled while a tool is in flight must report
// the cancellation, not ErrToolTimeout, even when the per-call ceiling fires on
// the same selection (mirroring the pause-tick arm).
func TestExecutor_ExecuteToolCall_CancelWinsOverTimeoutArm(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	exec := NewExecutor(&mockLLMCaller{}, blocking, 10, withToolWatchdogInterval(time.Millisecond))
	exec.SetToolCallTimeout(time.Millisecond)
	// A checker installed but never tripped: the pause tick is armed yet the
	// signal stays false, so the cancellation keeps its authority over the
	// timeout arm. (A tripped signal with a canceled context is the pause's
	// abandonment manifestation and checkpoints as ErrPaused instead — that
	// precedence is pinned separately.)
	exec.SetPauseChecker(func(context.Context) bool { return false })

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-blocking.started
		cancel()
	}()

	_, err := exec.executeToolCall(ctx, "block_tool", json.RawMessage(`{}`))
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation must win over a simultaneously-ready timeout arm: got %v, want context.Canceled", err)
	}
}

func TestNewExecutor_ToolCallTimeoutSurface(t *testing.T) {
	if DefaultToolCallTimeout != 5*time.Minute {
		t.Fatalf("DefaultToolCallTimeout = %v, want 5m", DefaultToolCallTimeout)
	}
	exec := NewExecutor(&mockLLMCaller{}, newMockToolExecutor(), 5, WithToolCallTimeout(2*time.Second))
	if exec.toolCallTimeout != 2*time.Second {
		t.Fatalf("WithToolCallTimeout wiring: toolCallTimeout = %v, want 2s", exec.toolCallTimeout)
	}
	exec.SetToolCallTimeout(0)
	if exec.toolCallTimeout != 0 {
		t.Fatalf("SetToolCallTimeout(0) must disable the ceiling, got %v", exec.toolCallTimeout)
	}
}

// --- Exemption set ----------------------------------------------------------

// TestNewExecutor_ToolCallTimeoutExemptDefault pins the built-in default: a
// fresh executor exempts exactly the documented orchestration tools and
// nothing else.
func TestNewExecutor_ToolCallTimeoutExemptDefault(t *testing.T) {
	exec := NewExecutor(&mockLLMCaller{}, newMockToolExecutor(), 5)
	for _, name := range DefaultToolCallTimeoutExemptTools() {
		if !exec.isToolCallTimeoutExempt(name) {
			t.Errorf("new executor must exempt %q by default", name)
		}
	}
	if exec.isToolCallTimeoutExempt("any_mcp_tool") {
		t.Error("a tool outside the default set must not be exempt by default")
	}
}

// TestExecutor_WaitToolsCeilingExempt pins the wait tools' exemption from the
// per-call ceiling by name: they block on the delegations they await by
// design, so a ceiling would fail a healthy poll.
func TestExecutor_WaitToolsCeilingExempt(t *testing.T) {
	exec := NewExecutor(&mockLLMCaller{}, newMockToolExecutor(), 5)
	for _, name := range []string{"wait", "wait_for_one", "wait_for_all"} {
		if !exec.isToolCallTimeoutExempt(name) {
			t.Errorf("isToolCallTimeoutExempt(%q) = false, want true", name)
		}
	}
	if exec.isToolCallTimeoutExempt("wait_for_nothing") {
		t.Error("a name outside the exempt set must not be exempt")
	}
}

// TestExecutor_WaitToolsExemptRegardlessOfReplacementSet pins the
// unconditional half of the wait tools' ceiling exemption: replacing the set
// wholesale — or clearing it entirely — bounds ordinary tools again but must
// never hand the wait tools to the ceiling. Parking the loop on a wall clock
// is the waits' entire purpose (their own clamp bounds them), so the
// exemption is their functional contract, not a tunable default.
func TestExecutor_WaitToolsExemptRegardlessOfReplacementSet(t *testing.T) {
	exec := NewExecutor(&mockLLMCaller{}, newMockToolExecutor(), 5)

	// A replacement set that names a host tool but omits the waits must not
	// un-exempt the waits.
	exec.SetToolCallTimeoutExempt("some_host_tool", "ask_user")
	for _, name := range []string{"wait", "wait_for_one", "wait_for_all"} {
		if !exec.isToolCallTimeoutExempt(name) {
			t.Errorf("replacement set without %q must still exempt it", name)
		}
	}
	if !exec.isToolCallTimeoutExempt("some_host_tool") {
		t.Error("the replacement set must exempt the host tool it names")
	}

	// Clearing the set entirely bounds ordinary tools again but never the waits.
	exec.SetToolCallTimeoutExempt()
	for _, name := range []string{"wait", "wait_for_one", "wait_for_all"} {
		if !exec.isToolCallTimeoutExempt(name) {
			t.Errorf("cleared set must still exempt %q", name)
		}
	}
	if exec.isToolCallTimeoutExempt("some_host_tool") {
		t.Error("a cleared set must stop exempting host tools")
	}
	if exec.isToolCallTimeoutExempt("any_mcp_tool") {
		t.Error("a cleared set must not exempt tools nobody named")
	}
	// A default non-wait name stops being exempt once the set is cleared: the
	// instance set alone governs everything but the waits, so an erroneous
	// non-wait entry in alwaysExemptWaitTools would surface here.
	if exec.isToolCallTimeoutExempt("ask_user") {
		t.Error("a cleared set must stop exempting ask_user: non-wait names are governed by the instance set alone")
	}
}

// TestExecutor_SetToolCallTimeoutExempt_ExemptToolSurvivesCeiling pins the
// host extension point: a tool named in the replacement set is never bounded,
// even with a ceiling far below the tool's run time — the scenario of an
// MCP-backed tool that legitimately waits on a slow server.
func TestExecutor_SetToolCallTimeoutExempt_ExemptToolSurvivesCeiling(t *testing.T) {
	blocking := newBlockingToolExecutor()
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(blocking.release) }) })

	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{}`)),
			llmResponseFinish("done", "finished"),
		},
	}
	exec := NewExecutor(mockLLM, blocking, 10)
	exec.SetToolCallTimeout(20 * time.Millisecond)
	// The extension the setter exists for: cover this host's own long-running
	// tool. Without it the 20ms ceiling abandons the call and fails the run.
	exec.SetToolCallTimeoutExempt("block_tool")

	// Release the tool as soon as it is in flight; ordering is channel-driven
	// (no sleeps), so the ceiling can only fire if the exemption is broken.
	go func() {
		<-blocking.started
		releaseOnce.Do(func() { close(blocking.release) })
	}()

	result, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())
	if err != nil {
		t.Fatalf("exempt tool must not be bounded by the ceiling: %v", err)
	}
	released := false
	for _, s := range result.Steps {
		if strings.Contains(s.Observation, "released") {
			released = true
			break
		}
	}
	if !released {
		t.Error("expected the exempt blocking tool's result in the trajectory")
	}
}

// mcpSourcedBlockingTool wraps the blocking executor with an MCP source tag —
// the registry shape a gateway-registered tool has (any non-core source; the
// MCP gateway is the only RegisterWithSource caller in production).
type mcpSourcedBlockingTool struct {
	*blockingToolExecutor
}

func (m *mcpSourcedBlockingTool) GetToolSource(string) string { return "weather" }

// TestExecutor_ToolCallTimeout_MCPSourcedCallUnbounded pins the MCP-source
// ceiling exemption (ADR-151/149 budget composition): an MCP-sourced call
// blocking on the server — an elicitation human wait or a long-running task
// — must NOT be failed by the generic tool-call ceiling. The engine's own
// budgets bound it — the human-wait budgets (mcp.mrtr.input_timeout default
// 15m, mcp.tasks.timeout default 30m) sit above the ceiling's 300s default,
// and the per-leg call_timeout (default 60s) already sits below the ceiling
// and bounds ordinary legs — so applying the ceiling would make the human
// budgets unreachable at the default configuration. The name is NOT in the
// exempt set: the source tag alone must keep the ceiling off. The release
// barrier fires AFTER the ceiling would have: with the exemption intact the
// call survives and completes at release time, while a broken exemption
// fails the call at the 20ms ceiling (the negative control
// TestExecutor_Run_ToolCallTimeout_BlockingToolReturns shows a core-sourced
// block_tool IS bounded); pause and stop stay live for these calls (the
// other watchdog arms are unaffected).
func TestExecutor_ToolCallTimeout_MCPSourcedCallUnbounded(t *testing.T) {
	blocking := &mcpSourcedBlockingTool{blockingToolExecutor: newBlockingToolExecutor()}
	var releaseOnce sync.Once
	t.Cleanup(func() { releaseOnce.Do(func() { close(blocking.release) }) })

	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{}`)),
			llmResponseFinish("done", "finished"),
		},
	}
	exec := NewExecutor(mockLLM, blocking, 10)
	exec.SetToolCallTimeout(20 * time.Millisecond)
	// Deliberately NO name exemption: the MCP source alone must un-bound the
	// call (the extension point of the sibling test stays untouched).

	// Release the blocking tool AFTER the ceiling would have fired, the same
	// sanctioned two-case barrier as the E2S twin
	// (TestRun_MCPSourcedToolNotBoundedByTimeout): the 80ms deadline either
	// passes and the release fires, or the test ends. An immediate release
	// would race the 20ms ceiling instead of crossing it — the test must
	// observe the call surviving past the point where the timer fires, so
	// deleting the exemption fails it (ErrToolTimeout at 20ms).
	go func() {
		select {
		case <-time.After(80 * time.Millisecond):
			releaseOnce.Do(func() { close(blocking.release) })
		case <-t.Context().Done():
		}
	}()

	result, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())
	if err != nil {
		t.Fatalf("MCP-sourced tool must not be bounded by the ceiling: %v", err)
	}
	released := false
	for _, s := range result.Steps {
		if strings.Contains(s.Observation, "released") {
			released = true
			break
		}
	}
	if !released {
		t.Error("expected the MCP-sourced blocking tool's result in the trajectory")
	}
}

// TestExecutor_SetToolCallTimeoutExempt_ClearRestoresBound: clearing the set
// (no names) bounds every ordinary tool again — the wait tools stay exempt
// unconditionally (see alwaysExemptWaitTools), so this test's block_tool is
// the ordinary-tool witness.
func TestExecutor_SetToolCallTimeoutExempt_ClearRestoresBound(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	mockLLM := &mockLLMCaller{
		responses: []*llm.ChatResponse{
			llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{}`)),
			llmResponseFinish("done", "finished"),
		},
	}
	exec := NewExecutor(mockLLM, blocking, 10)
	exec.SetToolCallTimeout(20 * time.Millisecond)
	exec.SetToolCallTimeoutExempt("block_tool")
	exec.SetToolCallTimeoutExempt() // clear

	_, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())
	if !errors.Is(err, ErrToolTimeout) {
		t.Fatalf("cleared exemption must restore the ceiling: got %v, want ErrToolTimeout", err)
	}
}
