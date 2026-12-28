package session

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/c0wrk/core/router"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/memory"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// Parked-wait interrupt tests: the two user-action entries into
// Orchestrator.InterruptParkedWait (ADR-136) — the stop-wait button
// (Manager.InterruptWait) and a live user message (sendMessage's live-send
// branch, which queues the nudge FIRST and interrupts with the nudge reason
// SECOND). The full request runs through a real orchestrator because the
// interrupter is request-scoped (installed at HandleMessage entry, cleared on
// exit): the park tool registers with it exactly like the real wait tools.

// parkTool is a wait-shaped test tool: it registers with the request's wait
// interrupter, closes park AFTER the registration (register first, then
// signal — the same race-free handshake as core's conductor wait tests, so
// the test's interrupt can never race the registration), and parks on the
// registration channel until an interrupt fires. The observed interrupt
// reason is recorded for assertion.
type parkTool struct {
	*sdktools.BaseTool
	park chan struct{}
	mu   sync.Mutex
	once sync.Once
	reas string
}

func newParkTool() *parkTool {
	return &parkTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupExecute,
			ToolName:        "probe_park",
			ToolDescription: "Parks on the wait interrupter (test stub)",
			Schema:          json.RawMessage(`{"type":"object"}`),
			Policy:          sdktools.PolicyAlwaysAllow,
		},
		park: make(chan struct{}),
	}
}

func (p *parkTool) Execute(ctx context.Context, _ json.RawMessage) (sdktools.ToolResult, error) {
	iv := coretools.WaitInterrupterFrom(ctx)
	if iv == nil {
		// A missing interrupter would park forever — fail the run loudly
		// instead of hanging it.
		return sdktools.ToolResult{Content: "probe: no wait interrupter in context", IsError: true}, nil
	}
	reg, release := iv.RegisterWait()
	defer release()
	p.once.Do(func() { close(p.park) }) // parked: registration recorded first
	select {
	case <-reg.Signal():
		p.mu.Lock()
		p.reas = reg.Reason()
		p.mu.Unlock()
		return sdktools.ToolResult{Content: "Waited 0s of 300s. Interrupted. Not an error — proceed."}, nil
	case <-ctx.Done():
		return sdktools.ToolResult{}, ctx.Err()
	}
}

// observedReason returns the interrupt reason the parked wait saw ("" for the
// generic button cause). Safe while parked too — it just reads "".
func (p *parkTool) observedReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reas
}

// parkToolCallResponse builds an executor response that invokes the park tool.
func parkToolCallResponse() *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role:      "assistant",
			Content:   "parking on the background result",
			ToolCalls: []llm.ToolCall{{ID: "wp1", Name: "probe_park", Input: json.RawMessage(`{}`)}},
		},
		StopReason: "tool_use",
	}
}

// parkWaitFactory builds a real orchestrator WITH a router (the normal
// route → execute path) and the park tool registered, so a full request can
// park on its request-scoped wait interrupter mid-run exactly like a real
// wait tool would.
func parkWaitFactory(caller agent.LLMCaller, park *parkTool) OrchestratorFactory {
	return func(emitter core.Emitter, _ *slog.Logger, _ string, _ string, bbFactory core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		registry := sdktools.NewToolRegistry()
		registry.Register(park)
		cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) core.ContextManager {
			cw := memory.NewContextWindow(memory.ContextWindowConfig{
				SystemPrompt: systemPrompt,
				ModelMeta:    llm.ModelMetadata{ContextWindow: 128000, OutputLimit: 4096},
			})
			return core.NewCoreContextManager(cw)
		}
		rtr := router.New(caller, router.Config{
			SystemPrompt:  prompts.RouterSystem,
			HistoryWindow: 5,
		})
		return core.NewOrchestrator(core.OrchestratorConfig{}, core.OrchestratorDeps{
			LLM:            caller,
			Router:         rtr,
			BBFactory:      bbFactory,
			ToolExec:       registry,
			ToolRegistry:   registry,
			TokenCounter:   llm.NewSimpleTokenCounter(),
			ContextFactory: cf,
			Emitter:        emitter,
			CircuitBreaker: agent.CircuitBreakerConfig{RepeatNudgeThreshold: 3, RepeatAbortThreshold: 4},
		}), nil
	}
}

// launchParkedTask sends the fresh message that starts the request and waits
// for the park handshake (the tool signals once it has registered with the
// request's wait interrupter). Returns the manager session.
func launchParkedTask(t *testing.T, mgr *Manager, id string, park *parkTool) *Session {
	t.Helper()
	if err := mgr.SendMessage(context.Background(), id, "long running task", nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("fresh SendMessage failed: %v", err)
	}
	select {
	case <-park.park:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for the request to park on its wait interrupter")
	}
	sess, _ := mgr.GetSession(id)
	if sess == nil {
		t.Fatal("session not in manager")
	}
	return sess
}

// TestInterruptWait_LiveSendNudgeInterruptsParkedWait is the central
// acceptance criterion: a live user message into a session parked on a wait
// (1) breaks the parked wait with the nudge cause — the wait tool's result
// shape that tells the model a message follows — and (2) the nudge lands as
// the FINAL user message of the next LLM request (boundary delivery: FIFO,
// one message per boundary, unchanged). A late interrupt after the wait
// finished must answer false.
func TestInterruptWait_LiveSendNudgeInterruptsParkedWait(t *testing.T) {
	const nudge = "stop waiting, check the result now"

	park := newParkTool()
	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		routingJSONResponse("general", 1),
		parkToolCallResponse(),
		finishResponse("done-after-nudge"),
	}}
	eventChan := make(chan Event, 100)
	mgr := NewManager(parkWaitFactory(caller, park), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed

	info, err := mgr.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	launchParkedTask(t, mgr, info.ID, park)

	// Live send: queues the nudge, then breaks the parked wait. The public
	// SendMessage returns only error — the SendLive classification shows up
	// as the IsNudge echo; the queue side is asserted below.
	err = mgr.SendMessage(context.Background(), info.ID, nudge, nil, nil, nil, "", "", false, "", false, false)
	if err != nil {
		t.Fatalf("live SendMessage failed: %v", err)
	}

	if _, ok := waitForEvent(eventChan, "task_complete", 10*time.Second); !ok {
		t.Fatal("timeout waiting for task_complete after the nudge interrupt")
	}

	// The parked wait ended early with the nudge cause.
	if got := park.observedReason(); got != coretools.WaitInterruptNudgeReason {
		t.Errorf("parked wait observed reason %q, want the nudge reason %q", got, coretools.WaitInterruptNudgeReason)
	}

	// The nudge was delivered at the next step boundary as the final user
	// message of the next LLM request (router + park + finish).
	calls := caller.Calls()
	if len(calls) < 3 {
		t.Fatalf("expected at least 3 LLM calls (router + park + finish), got %d", len(calls))
	}
	tail := lastMessage(calls[len(calls)-1].Messages)
	if tail.Role != "user" || tail.Content != nudge {
		t.Errorf("final request's last message = (%s, %q), want the nudge (user, %q)", tail.Role, tail.Content, nudge)
	}

	// Boundary delivery is one-shot: the queue drained, nothing is left to
	// become a follow-up, and a late interrupt finds nothing parked — the
	// wait deregistered itself and the request-scoped interrupter cleared.
	sess, _ := mgr.GetSession(info.ID)
	if sess == nil {
		t.Fatal("session not in manager after completion")
	}
	orch := sess.GetOrchestrator()
	if orch == nil {
		t.Fatal("orchestrator gone after task completion")
	}
	if left := orch.TakeLiveUserMessages(); len(left) != 0 {
		t.Errorf("live queue holds %v after boundary delivery, want empty", left)
	}
	if orch.InterruptParkedWait("late") {
		t.Error("a late interrupt after the wait finished must return false")
	}
}

// TestInterruptWait_ButtonInterruptsParkedWait pins the stop-wait button's
// entry: Manager.InterruptWait reports true while a wait is parked, the wait
// tool observes the empty (generic user-interrupt) cause, and the task still
// completes normally — an interrupted wait is a non-error result, not a
// cancel. After the request finished the same call is a clean no-op (false).
func TestInterruptWait_ButtonInterruptsParkedWait(t *testing.T) {
	park := newParkTool()
	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		routingJSONResponse("general", 1),
		parkToolCallResponse(),
		finishResponse("done-after-button"),
	}}
	eventChan := make(chan Event, 100)
	mgr := NewManager(parkWaitFactory(caller, park), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)

	info, err := mgr.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	launchParkedTask(t, mgr, info.ID, park)

	interrupted, err := mgr.InterruptWait(info.ID)
	if err != nil {
		t.Fatalf("InterruptWait failed: %v", err)
	}
	if !interrupted {
		t.Error("InterruptWait must report true while a wait is parked")
	}

	if _, ok := waitForEvent(eventChan, "task_complete", 10*time.Second); !ok {
		t.Fatal("timeout waiting for task_complete after the button interrupt")
	}
	if got := park.observedReason(); got != "" {
		t.Errorf("button interrupt reason = %q, want the empty generic cause", got)
	}

	interrupted, err = mgr.InterruptWait(info.ID)
	if err != nil || interrupted {
		t.Errorf("post-completion InterruptWait = (%v, %v), want (false, nil)", interrupted, err)
	}
}

// TestInterruptWait_NoParkedWaitIsCleanNoop verifies the guard half: an
// interrupt with nothing parked answers false without panicking, and idle or
// paused sessions (no active task) are a clean no-op. An unknown session
// errors like the other lifecycle entries.
func TestInterruptWait_NoParkedWaitIsCleanNoop(t *testing.T) {
	manager, sess, _, _ := liveTestSession(t) // active session + orchestrator, nothing parked

	// Active session, no parked wait: false, no panic.
	interrupted, err := manager.InterruptWait(sess.ID)
	if err != nil || interrupted {
		t.Errorf("active without a parked wait = (%v, %v), want (false, nil)", interrupted, err)
	}

	// Idle session (no active task): clean no-op.
	sess.mu.Lock()
	sess.active = false
	sess.mu.Unlock()
	interrupted, err = manager.InterruptWait(sess.ID)
	if err != nil || interrupted {
		t.Errorf("idle session = (%v, %v), want (false, nil)", interrupted, err)
	}

	// Paused session: inactive too (pause landed → active=false), same no-op.
	interrupted, err = manager.InterruptWait(sess.ID)
	if err != nil || interrupted {
		t.Errorf("paused session = (%v, %v), want (false, nil)", interrupted, err)
	}

	// Unknown session: an error, mirroring the other lifecycle entries.
	if _, err := manager.InterruptWait("does-not-exist"); err == nil {
		t.Error("expected an error for an unknown session")
	}
}
