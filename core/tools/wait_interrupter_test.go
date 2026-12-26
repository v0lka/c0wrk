package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

// --- WaitInterrupter unit contract ---

// TestWaitInterrupter_InterruptWithNoActiveWaitsIsFalse: an interrupt with
// nothing in flight — never registered, or already released — must report
// false, so the caller can tell "ended a wait" from "nothing to end".
func TestWaitInterrupter_InterruptWithNoActiveWaitsIsFalse(t *testing.T) {
	w := NewWaitInterrupter()
	if w.Interrupt("") {
		t.Fatal("Interrupt on an empty interrupter must return false")
	}
	reg, release := w.RegisterWait()
	release()
	release() // idempotent: a double release must not panic or resurrect
	if w.Interrupt("") {
		t.Fatal("Interrupt after the wait was released must return false")
	}
	if reg.Reason() != "" {
		t.Errorf("released registration Reason = %q, want \"\"", reg.Reason())
	}
}

// TestWaitInterrupter_NilReceiverIsSafe: the tools guard on
// WaitInterrupterFrom, but the interrupter itself must also tolerate a nil
// receiver so wiring mistakes fail soft instead of panicking.
func TestWaitInterrupter_NilReceiverIsSafe(t *testing.T) {
	var w *WaitInterrupter
	if w.Interrupt("reason") {
		t.Fatal("nil interrupter Interrupt must return false")
	}
	reg, release := w.RegisterWait()
	if reg != nil {
		t.Fatalf("nil interrupter RegisterWait = %v, want nil", reg)
	}
	release() // must be a callable no-op
}

// TestWaitInterrupter_InterruptClosesSignalAndRecordsReason: the signal
// channel closes exactly once, the reason is observable after the signal,
// and a second Interrupt finds no active wait.
func TestWaitInterrupter_InterruptClosesSignalAndRecordsReason(t *testing.T) {
	w := NewWaitInterrupter()
	reg, release := w.RegisterWait()
	defer release()
	if reg.Reason() != "" {
		t.Errorf("pre-interrupt Reason = %q, want \"\"", reg.Reason())
	}
	if !w.Interrupt(WaitInterruptNudgeReason) {
		t.Fatal("Interrupt with an active wait must return true")
	}
	select {
	case <-reg.Signal():
	default:
		t.Fatal("the registration signal must be closed after Interrupt")
	}
	if reg.Reason() != WaitInterruptNudgeReason {
		t.Errorf("Reason = %q, want %q", reg.Reason(), WaitInterruptNudgeReason)
	}
	if w.Interrupt("") {
		t.Fatal("a second Interrupt must find no active wait and return false")
	}
}

// TestWaitInterrupter_InterruptReachesAllActiveWaits: one Interrupt ends
// every wait parked on the interrupter (the backend has one cause, not one
// per tool).
func TestWaitInterrupter_InterruptReachesAllActiveWaits(t *testing.T) {
	w := NewWaitInterrupter()
	regA, releaseA := w.RegisterWait()
	defer releaseA()
	regB, releaseB := w.RegisterWait()
	defer releaseB()
	if !w.Interrupt("") {
		t.Fatal("Interrupt with active waits must return true")
	}
	for name, reg := range map[string]*WaitRegistration{"a": regA, "b": regB} {
		select {
		case <-reg.Signal():
		default:
			t.Errorf("registration %s: signal not closed by Interrupt", name)
		}
	}
}

// TestWaitInterrupter_ContextRoundTrip pins the context plumbing against the
// delegation-registry pattern: absent → nil, attached → the same pointer.
func TestWaitInterrupter_ContextRoundTrip(t *testing.T) {
	if got := WaitInterrupterFrom(context.Background()); got != nil {
		t.Fatalf("WaitInterrupterFrom on a bare context = %v, want nil", got)
	}
	w := NewWaitInterrupter()
	if got := WaitInterrupterFrom(WithWaitInterrupter(context.Background(), w)); got != w {
		t.Fatalf("WaitInterrupterFrom lost the interrupter: got %v, want %v", got, w)
	}
}

// --- wait ---

// TestWait_InterruptBeforeWaitIsMissedKeepsLegacyResult: an interrupt fired
// before any wait registered has nothing to end (false), and the following
// wait runs its full course with the legacy result.
func TestWait_InterruptBeforeWaitIsMissedKeepsLegacyResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(context.Background(), w)
		if w.Interrupt("") {
			t.Fatal("an interrupt before any registration must return false")
		}
		start := time.Now()
		res, err := executeWait(ctx, t, waitJSON(t, "2"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("returned after %v, want the full 2s", elapsed)
		}
		if res.Content != "Waited 2s." {
			t.Errorf("content = %q, want the legacy %q", res.Content, "Waited 2s.")
		}
	})
}

// TestWait_InterruptAfterWaitCompletedIsMissed: a finished wait deregisters
// itself, so a later Interrupt reports false and cannot retroactively
// rewrite the result the model already received.
func TestWait_InterruptAfterWaitCompletedIsMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(context.Background(), w)
		res, err := executeWait(ctx, t, waitJSON(t, "2"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if res.Content != "Waited 2s." {
			t.Fatalf("content = %q, want the legacy %q", res.Content, "Waited 2s.")
		}
		if w.Interrupt("") {
			t.Error("a finished wait must not consume a later Interrupt")
		}
	})
}

// TestWait_InterruptDuringWaitButtonShape: a user action ends the wait
// early; the result is a NON-error naming elapsed and requested seconds and
// pinning the exact button wording — only the facts (user action,
// not-an-error), no claim about why or about the awaited event.
func TestWait_InterruptDuringWaitButtonShape(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(context.Background(), w)
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(12 * time.Second)
			hit <- w.Interrupt("")
		}()
		start := time.Now()
		res, err := executeWait(ctx, t, waitJSON(t, "300"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if !<-hit {
			t.Error("Interrupt must report true while the wait was in flight")
		}
		if elapsed := time.Since(start); elapsed != 12*time.Second {
			t.Errorf("returned after %v, want 12s (the interrupt point)", elapsed)
		}
		if res.IsError {
			t.Fatalf("an interrupted wait is NOT an error, got IsError result %q", res.Content)
		}
		if res.ErrorKind != "" {
			t.Errorf("ErrorKind = %q, want the zero kind for a non-error result", res.ErrorKind)
		}
		want := "Waited 12s of 300s. Interrupted by the user. Not an error — proceed."
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
	})
}

// TestWait_InterruptDuringWaitNudgeShape: the message-nudge cause renders
// the shape that tells the model the message follows as the next user
// message — still a non-error, still no claim about the awaited event.
func TestWait_InterruptDuringWaitNudgeShape(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(context.Background(), w)
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(12 * time.Second)
			hit <- w.Interrupt(WaitInterruptNudgeReason)
		}()
		res, err := executeWait(ctx, t, waitJSON(t, "300"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if !<-hit {
			t.Error("Interrupt must report true while the wait was in flight")
		}
		if res.IsError {
			t.Fatalf("an interrupted wait is NOT an error, got IsError result %q", res.Content)
		}
		want := "Waited 12s of 300s. Interrupted: the user sent a message. Not an error — the message follows as the next user message."
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
	})
}

// TestWait_InterruptWithClampNamesAppliedCapAndRequested: an over-cap
// request interrupted early reports the applied (post-clamp) duration it was
// waiting out and keeps the clamp note, so the model still learns it did not
// get the full request.
func TestWait_InterruptWithClampNamesAppliedCapAndRequested(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(context.Background(), w)
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(5 * time.Second)
			hit <- w.Interrupt("")
		}()
		res, err := executeWait(ctx, t, waitJSON(t, "1000"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if !<-hit {
			t.Error("Interrupt must report true while the wait was in flight")
		}
		if res.IsError {
			t.Fatalf("an interrupted wait is NOT an error, got %q", res.Content)
		}
		want := "Waited 5s of 600s. Interrupted by the user. Not an error — proceed. (clamped from 1000s to the 600s maximum)"
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
	})
}

// TestWait_InterrupterPresentNoFireKeepsLegacyResult: wiring an interrupter
// alone must not change anything — an unfired wait returns the exact legacy
// result.
func TestWait_InterrupterPresentNoFireKeepsLegacyResult(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := WithWaitInterrupter(context.Background(), NewWaitInterrupter())
		res, err := executeWait(ctx, t, waitJSON(t, "2"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if res.IsError || res.Content != "Waited 2s." {
			t.Errorf("content = %q IsError=%v, want the legacy %q", res.Content, res.IsError, "Waited 2s.")
		}
	})
}

// TestWait_CancelledContextBeatsInterrupt: stop keeps priority. Both the
// cancellation and the interrupt land in the same instant — whichever case
// select picks, the result must be ctx.Err(), never a wait result.
func TestWait_CancelledContextBeatsInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		w := NewWaitInterrupter()
		ctx, cancel := context.WithCancel(WithWaitInterrupter(context.Background(), w))
		defer cancel()
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(2 * time.Second)
			cancel()
			hit <- w.Interrupt("")
		}()
		res, err := executeWait(ctx, t, waitJSON(t, "5"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Content != "" || res.IsError {
			t.Errorf("a cancelled wait must return an empty result, got %+v", res)
		}
		if !<-hit {
			t.Error("the interrupt did fire; the stop must still take priority")
		}
	})
}

// --- wait_for_one / wait_for_all ---

// TestWaitForOne_InterruptedDuringWaitReturnsInterruptListing: the shared
// wait loop honors the interrupter; the result is the timeout listing behind
// the exact interrupt prefix, non-error, and nothing was cancelled.
func TestWaitForOne_InterruptedDuringWaitReturnsInterruptListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(waitContext(r), w)
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(2 * time.Second)
			hit <- w.Interrupt("")
		}()
		start := time.Now()
		res, err := NewWaitForOneTool().Execute(ctx, json.RawMessage(`{"delegate_id":"del_1","timeout":60}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if !<-hit {
			t.Error("Interrupt must report true while the wait was in flight")
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("returned after %v, want 2s (the interrupt point)", elapsed)
		}
		if res.IsError {
			t.Fatalf("an interrupted wait is NOT an error, got %q", res.Content)
		}
		want := "Interrupted by the user after 2s. Not an error — the delegations keep running. Still running after 2s: del_1 (running). Call wait_for_one again to keep waiting, or cancel_delegation to stop a delegation that is no longer wanted."
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
	})
}

// TestWaitForAll_InterruptedDuringWaitReturnsInterruptListing: same contract
// through wait_for_all, with every still-running id named in request order.
func TestWaitForAll_InterruptedDuringWaitReturnsInterruptListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1", "del_2")
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(waitContext(r), w)
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(2 * time.Second)
			hit <- w.Interrupt("")
		}()
		res, err := NewWaitForAllTool().Execute(ctx, json.RawMessage(`{"delegates":["del_1","del_2"],"timeout":60}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if !<-hit {
			t.Error("Interrupt must report true while the wait was in flight")
		}
		if res.IsError {
			t.Fatalf("an interrupted wait is NOT an error, got %q", res.Content)
		}
		want := "Interrupted by the user after 2s. Not an error — the delegations keep running. Still running after 2s: del_1 (running), del_2 (running). Call wait_for_all again to keep waiting, or cancel_delegation to stop a delegation that is no longer wanted."
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
	})
}

// TestWaitForOne_InterruptAfterSettleIsMissed: a settled wait returned its
// results and deregistered; the later interrupt finds nothing and must not
// have altered the delivered result.
func TestWaitForOne_InterruptAfterSettleIsMissed(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		w := NewWaitInterrupter()
		ctx := WithWaitInterrupter(waitContext(r), w)
		go func() {
			time.Sleep(time.Second)
			r.Complete("del_1", "done work", nil, nil)
		}()
		res, err := NewWaitForOneTool().Execute(ctx, json.RawMessage(`{"delegate_id":"del_1","timeout":60}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if res.IsError || !strings.Contains(res.Content, "Status: completed") {
			t.Fatalf("content = %q, want the completed listing", res.Content)
		}
		if w.Interrupt("") {
			t.Error("a finished wait must not consume a later Interrupt")
		}
	})
}

// TestWaitForAll_CancelledContextBeatsInterrupt: the delegation wait loop
// keeps the same stop priority — cancel and interrupt together surface
// ctx.Err(), never a listing.
func TestWaitForAll_CancelledContextBeatsInterrupt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		w := NewWaitInterrupter()
		ctx, cancel := context.WithCancel(WithWaitInterrupter(waitContext(r), w))
		defer cancel()
		hit := make(chan bool, 1)
		go func() {
			time.Sleep(time.Second)
			cancel()
			hit <- w.Interrupt("")
		}()
		res, err := NewWaitForAllTool().Execute(ctx, json.RawMessage(`{"delegates":["del_1"],"timeout":60}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Content != "" {
			t.Errorf("a cancelled wait must return an empty result, got %q", res.Content)
		}
		if !<-hit {
			t.Error("the interrupt did fire; the stop must still take priority")
		}
	})
}

// TestInterruptedDelegationsResult_AllSettledDegradesToSettledListing pins
// the render guard: when every delegation settled between the interrupt
// branch's terminal re-check and the render, the prefix is dropped and the
// settled listing stands alone — an "Interrupted … keep running" line on top
// of completed results would contradict them.
func TestInterruptedDelegationsResult_AllSettledDegradesToSettledListing(t *testing.T) {
	r := newWaitRegistry(t, "del_1", "del_2")
	r.Complete("del_1", "first", nil, nil)
	r.Complete("del_2", "second", nil, nil)

	res := interruptedDelegationsResult("wait_for_all", r, []string{"del_1", "del_2"}, 5*time.Second)
	if res.IsError {
		t.Fatalf("a fully settled list must not be an error result, got %q", res.Content)
	}
	if strings.Contains(res.Content, "Interrupted") {
		t.Errorf("content %q must not carry the interrupt prefix over a settled listing", res.Content)
	}
	for _, want := range []string{"### del_1", "Status: completed", "first", "### del_2", "second"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content %q lacks %q", res.Content, want)
		}
	}
}
