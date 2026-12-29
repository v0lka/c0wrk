package backend

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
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

// FrontendAPI.InterruptWait RPC tests: the stop-wait button's wire entry.
// The happy path runs a REAL request to completion — the session manager's
// orchestrator installs its wait interrupter per request, so only an actual
// HandleMessage run can present a parked wait — using a wait-shaped tool
// that parks until the RPC's interrupt fires (the same handshake the
// session-package manager tests use). The guard cases cover the RPC
// contract: nil manager, unknown session, and idle sessions are clean
// no-ops/errors, never panics.

// interruptWaitParkTool is a wait-shaped test tool: it registers with the
// request's wait interrupter, closes park AFTER the registration (register
// first, then signal — race-free handshake), and parks until an interrupt
// fires. The observed interrupt reason is recorded for assertion.
type interruptWaitParkTool struct {
	*sdktools.BaseTool
	park chan struct{}
	once sync.Once
	mu   sync.Mutex
	reas string
}

func newInterruptWaitParkTool() *interruptWaitParkTool {
	return &interruptWaitParkTool{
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

func (p *interruptWaitParkTool) Execute(ctx context.Context, _ json.RawMessage) (sdktools.ToolResult, error) {
	iv := coretools.WaitInterrupterFrom(ctx)
	if iv == nil {
		// A missing interrupter would park forever — fail the run loudly.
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

func (p *interruptWaitParkTool) observedReason() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.reas
}

// interruptWaitParkCallResponse builds an executor response invoking the park tool.
func interruptWaitParkCallResponse() *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role:      "assistant",
			Content:   "parking on the background result",
			ToolCalls: []llm.ToolCall{{ID: "wp1", Name: "probe_park", Input: json.RawMessage(`{}`)}},
		},
		StopReason: "tool_use",
	}
}

// interruptWaitParkFactory builds a real orchestrator WITH a router and the
// park tool registered, so the normal route → execute path parks mid-run.
func interruptWaitParkFactory(caller agent.LLMCaller, park *interruptWaitParkTool) session.OrchestratorFactory {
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

// TestInterruptWaitRPC_BreaksParkedWait drives the wire entry end-to-end:
// a session parked inside a running request reports true from
// InterruptWait, the parked wait ends early with the button (generic) cause,
// and the task still completes normally — an interrupted wait is a non-error
// result, not a cancel. After the request finished the same RPC is a clean
// no-op answering false.
func TestInterruptWaitRPC_BreaksParkedWait(t *testing.T) {
	park := newInterruptWaitParkTool()
	h := newNudgeStampHarnessWithFactory(t, false, func(_ session.OrchestratorFactory, caller agent.LLMCaller) session.OrchestratorFactory {
		return interruptWaitParkFactory(caller, park)
	})
	h.caller.setScript(
		routingTestJSONResponse("software_engineering", 1),
		interruptWaitParkCallResponse(),
		finishTestResponse("done-after-rpc-interrupt"),
	)
	id := h.newSession(t, "interrupt-wait-rpc")

	sendErr := make(chan error, 1)
	go func() {
		sendErr <- h.api.SendMessage(id, "long running task", nil, nil, nil, "", "", false, "", false, false, "", nil)
	}()

	select {
	case <-park.park:
	case <-time.After(10 * time.Second):
		t.Fatal("timeout waiting for the request to park on its wait interrupter")
	}

	interrupted, err := h.api.InterruptWait(id)
	if err != nil {
		t.Fatalf("InterruptWait failed: %v", err)
	}
	if !interrupted {
		t.Error("InterruptWait must report true while a wait is parked")
	}

	waitForEventType(t, h.events, "task_complete", 10*time.Second)
	if err := <-sendErr; err != nil {
		t.Fatalf("fresh SendMessage failed: %v", err)
	}
	if got := park.observedReason(); got != "" {
		t.Errorf("RPC (button) interrupt reason = %q, want the empty generic cause", got)
	}

	interrupted, err = h.api.InterruptWait(id)
	if err != nil || interrupted {
		t.Errorf("post-completion InterruptWait = (%v, %v), want (false, nil)", interrupted, err)
	}
}

// TestInterruptWaitRPC_Guards pins the RPC's guard contract: a nil session
// manager errors, an unknown session errors, and an idle (never-active)
// session is a clean no-op answering false — no panic anywhere.
func TestInterruptWaitRPC_Guards(t *testing.T) {
	// A zero-value API has no published app → "session manager not initialized".
	nilManagerAPI := &FrontendAPI{}
	if _, err := nilManagerAPI.InterruptWait("any"); err == nil {
		t.Error("expected an error with no session manager initialized")
	}

	h := newNudgeStampHarness(t, false)
	if _, err := h.api.InterruptWait("missing-session"); err == nil {
		t.Error("expected an error for an unknown session")
	}

	idle := h.newSession(t, "idle-session")
	interrupted, err := h.api.InterruptWait(idle)
	if err != nil || interrupted {
		t.Errorf("idle session = (%v, %v), want (false, nil)", interrupted, err)
	}
}
