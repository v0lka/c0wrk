package desktop

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
	core "github.com/v0lka/c0wrk/core"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// Tests for the task-cancellation abandonment funnel: a pending HITL prompt
// whose owning task died settles as consumed-without-a-user-answer — an
// empty-decision hitl_resolved broadcast per kind, the pending entry
// released, and (for the persisted kinds) the row patched {resolved, stale}.
// specs/contracts/event-catalog.md (hitl_resolved); CancelTask drain
// contract in specs/domains/session-lifecycle.md.

// assertAbandonment drains the event batcher, then asserts exactly one
// hitl_resolved carrying the kind, the prompt's id, and an empty decision.
func assertAbandonment(t *testing.T, a *App, rec *emitRecorder, wantKind session.HitlResolvedKind, wantID string) {
	t.Helper()
	// Deterministic drain: the batcher delivers barrier events (hitl_resolved
	// included) from its flusher goroutine — join it before snapshotting
	// (see hitlResolvedEvents).
	a.stopEventBatcher()
	count := 0
	for _, ev := range flattenEmittedBatches(t, rec.snapshot()) {
		if !strings.HasSuffix(ev.Name, ":hitl_resolved") {
			continue
		}
		count++
		if len(ev.Data) != 1 {
			t.Fatalf("hitl_resolved carries %d data args, want 1", len(ev.Data))
		}
		resolved, ok := ev.Data[0].(session.HitlResolvedData)
		if !ok {
			t.Fatalf("hitl_resolved payload type = %T, want HitlResolvedData", ev.Data[0])
		}
		if resolved.Kind != wantKind || resolved.ID != wantID || resolved.Decision != "" {
			t.Errorf("settlement = %+v, want kind %q, id %q, empty decision", resolved, wantKind, wantID)
		}
	}
	if count != 1 {
		t.Fatalf("got %d hitl_resolved events, want exactly 1", count)
	}
}

// promptEvent receives one prompt event from the collector — the barrier
// proving the wait armed; the test asserts the payload type it expects (the
// id source the settlement must echo).
func promptEvent(t *testing.T, events chan session.Event) session.Event {
	t.Helper()
	return <-events
}

// TestAbandonPendingPrompt_BroadcastsEmptyDecision pins the helper's
// settlement shape for every kind: one broadcast, the kind, empty decision.
func TestAbandonPendingPrompt_BroadcastsEmptyDecision(t *testing.T) {
	kinds := []session.HitlResolvedKind{
		session.HitlResolvedToolConfirm,
		session.HitlResolvedAskUser,
		session.HitlResolvedStepLimit,
		session.HitlResolvedPlanReview,
		session.HitlResolvedGoalProposal,
		session.HitlResolvedGoalSuggestion,
		session.HitlResolvedMCPInput,
	}
	for _, kind := range kinds {
		a := &App{}
		rec := &emitRecorder{}
		a.wailsEmit = rec.emit
		a.abandonPendingPrompt("sess-1", "role", "field", "id-"+string(kind), kind)
		assertAbandonment(t, a, rec, kind, "id-"+string(kind))
	}
}

// TestAbandonPendingPrompt_EmptyGuards pins the guard: an empty session or id
// emits nothing (the settlement needs both to address a card).
func TestAbandonPendingPrompt_EmptyGuards(t *testing.T) {
	a := &App{}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	a.abandonPendingPrompt("", "role", "field", "id-1", session.HitlResolvedAskUser)
	a.abandonPendingPrompt("sess-1", "role", "field", "", session.HitlResolvedAskUser)
	if got := len(rec.snapshot()); got != 0 {
		t.Fatalf("got %d events for guarded calls, want 0", got)
	}
}

func TestBuildAskUserCallback_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	uiEmit := func(e session.Event) { events <- e }
	cb := a.buildAskUserCallback(uiEmit)

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-au"))
	cancel()
	_, err := cb(ctx, coretools.AskUserRequest{})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	payload, ok := promptEvent(t, events).Data.(session.AskUserPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.AskUserPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedAskUser, payload.RequestID)
	if _, still := a.pendingAskUser.Load(payload.RequestID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

func TestGoalProposerAdapter_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	g := &goalProposerAdapter{ctx: context.Background(), app: a, uiEmit: func(e session.Event) { events <- e }}

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-gp"))
	cancel()
	_, err := g.Propose(ctx, coretools.GoalProposal{Condition: "c", Verify: "v"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	payload, ok := promptEvent(t, events).Data.(session.GoalProposalPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.GoalProposalPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedGoalProposal, payload.RequestID)
	if _, still := a.pendingGoalProposals.Load(payload.RequestID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

func TestGoalSuggestionAdapter_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	g := &goalSuggestionAdapter{ctx: context.Background(), app: a, uiEmit: func(e session.Event) { events <- e }}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	accepted, err := g.ProposeGoalSuggestion(ctx, "sess-gs", core.GoalSuggestion{Reason: "why"})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if accepted {
		t.Fatal("a cancelled offer must not read as accepted")
	}

	payload, ok := promptEvent(t, events).Data.(session.GoalSuggestionPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.GoalSuggestionPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedGoalSuggestion, payload.RequestID)
	if _, still := a.pendingGoalSuggestions.Load(payload.RequestID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

func TestBuildPlanApprovalCallback_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	uiEmit := func(e session.Event) { events <- e }
	cb := a.buildPlanApprovalCallback(uiEmit)

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-pa"))
	cancel()
	_, _, err := cb(ctx, "", "# Plan")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}

	payload, ok := promptEvent(t, events).Data.(session.PlanApprovalPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.PlanApprovalPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedPlanReview, payload.RequestID)
	if _, still := a.pendingPlanApprovals.Load(payload.RequestID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

func TestBuildConfirmCallback_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	uiEmit := func(e session.Event) { events <- e }
	cb := a.buildConfirmCallback(uiEmit)

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-cf"))
	cancel()
	resp, err := cb(ctx, sdktools.ConfirmationRequest{ToolName: "bash_exec", Input: []byte(`{"command":"ls"}`)})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if resp != sdktools.ConfirmDenyAndStop {
		t.Fatalf("resp = %v, want ConfirmDenyAndStop", resp)
	}

	payload, ok := promptEvent(t, events).Data.(session.ToolConfirmPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.ToolConfirmPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedToolConfirm, payload.ConfirmID)
	if _, still := a.pendingConfirmations.Load(payload.ConfirmID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

func TestStepLimitAdapter_ContextCancelAbandons(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 1)
	adapter := &stepLimitHITLAdapter{
		ctx:              context.Background(),
		pendingStepLimit: &a.pendingStepLimit,
		uiEmit:           func(e session.Event) { events <- e },
		app:              a,
	}

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-sl"))
	cancel()
	resp, err := adapter.OnStepLimit(ctx, 10, 10, "output truncated")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if resp != agent.StepLimitDeny {
		t.Fatalf("resp = %v, want StepLimitDeny", resp)
	}

	payload, ok := promptEvent(t, events).Data.(session.StepLimitPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.StepLimitPayload", payload)
	}
	assertAbandonment(t, a, rec, session.HitlResolvedStepLimit, payload.RequestID)
	if _, still := a.pendingStepLimit.Load(payload.RequestID); still {
		t.Error("cancellation left the pending entry in the map")
	}
}

// TestBuildMCPInputCallback_TimeoutStillBroadcastsViaUIEmit guards the
// pre-existing timeout arm: the input-budget expiry settles through the
// adapter's own uiEmit with an empty decision and does NOT double-broadcast
// through the abandonment funnel.
func TestBuildMCPInputCallback_TimeoutStillBroadcastsViaUIEmit(t *testing.T) {
	a := &App{ctx: context.Background()}
	rec := &emitRecorder{}
	a.wailsEmit = rec.emit
	events := make(chan session.Event, 2)
	uiEmit := func(e session.Event) { events <- e }
	cb := a.buildMCPInputCallback(uiEmit, time.Millisecond)

	ctx := session.ContextWithSessionID(context.Background(), "sess-to")
	_, err := cb(ctx, mcp.ElicitationQuestion{Server: "srv"})
	if err == nil || !strings.Contains(err.Error(), "timed out") {
		t.Fatalf("err = %v, want the input-timeout error", err)
	}

	// Exactly one settlement — the adapter's own uiEmit broadcast (the
	// timeout path predates the abandonment funnel and owns its settlement).
	<-events // the prompt
	settlement := <-events
	resolved, ok := settlement.Data.(session.HitlResolvedData)
	if !ok {
		t.Fatalf("settlement data type = %T, want session.HitlResolvedData", settlement.Data)
	}
	if resolved.Kind != session.HitlResolvedMCPInput || resolved.Decision != "" {
		t.Errorf("timeout settlement = %+v, want mcp_input with empty decision", resolved)
	}
	if got := len(rec.snapshot()); got != 0 {
		t.Fatalf("abandonment funnel fired %d events on the timeout path, want 0", got)
	}
}

// TestStepLimitAdapter_NilAppStillDeletes pins the nil-app escape: a
// hand-built test adapter without the app funnel still releases the pending
// entry on cancellation (no settlement, no panic).
func TestStepLimitAdapter_NilAppStillDeletes(t *testing.T) {
	a := &App{ctx: context.Background()}
	events := make(chan session.Event, 1)
	adapter := &stepLimitHITLAdapter{
		ctx:              context.Background(),
		pendingStepLimit: &a.pendingStepLimit,
		uiEmit:           func(e session.Event) { events <- e },
	}

	ctx, cancel := context.WithCancel(session.ContextWithSessionID(context.Background(), "sess-nila"))
	cancel()
	resp, err := adapter.OnStepLimit(ctx, 3, 3, "budget")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if resp != agent.StepLimitDeny {
		t.Fatalf("resp = %v, want StepLimitDeny", resp)
	}
	payload, ok := promptEvent(t, events).Data.(session.StepLimitPayload)
	if !ok {
		t.Fatalf("prompt data type = %T, want session.StepLimitPayload", payload)
	}
	if _, still := a.pendingStepLimit.Load(payload.RequestID); still {
		t.Error("nil-app cancellation left the pending entry in the map")
	}
}
