package tools

import (
	"context"
	"sync"
)

// WaitInterruptNudgeReason is the interrupt reason a caller passes when the
// user sent a message while a wait was in flight: the wait ends early and
// the message is delivered as the next user message. The wait tools render
// this cause with a shape that tells the model the message follows; any
// other reason (including empty — the stop/interrupt button) renders the
// generic user-interrupt shape that claims nothing about why the user
// acted.
const WaitInterruptNudgeReason = "the user sent a message"

// WaitInterrupter lets user actions end an in-flight wait early. The run's
// executor owns one interrupter for the whole task and attaches it to the
// tool context (WithWaitInterrupter); the wait tools register themselves
// while parked and select on the registration's channel, and the backend
// calls Interrupt when the user stops the wait or sends a message into it.
// A run wired without an interrupter keeps the legacy behavior — the tools
// see a nil channel that never fires.
// See specs/domains/tool-system/builtins.md (Waiting tools) and ADR-136.
type WaitInterrupter struct {
	mu    sync.Mutex
	waits map[*WaitRegistration]struct{}
}

// NewWaitInterrupter creates an empty interrupter with no active waits.
func NewWaitInterrupter() *WaitInterrupter {
	return &WaitInterrupter{waits: make(map[*WaitRegistration]struct{})}
}

// WaitRegistration is one in-flight wait's registration with a
// WaitInterrupter. The wait parks on Signal while registered; once the
// channel closes (Interrupt fired) it may read Reason — the cause was
// recorded before the close, so any read that follows the signal observes
// it, and the internal mutex also makes an early read race-free.
type WaitRegistration struct {
	mu     sync.Mutex
	ch     chan struct{}
	reason string
}

// Signal returns the registration's wake-up channel. It blocks until
// Interrupt fires while this registration is active, and closes exactly
// once — released waits are removed from the active set, so a released
// registration's channel never closes and cannot consume a later
// Interrupt.
func (r *WaitRegistration) Signal() <-chan struct{} {
	if r == nil {
		return nil
	}
	return r.ch
}

// Reason returns the cause recorded when the interrupt fired ("" for the
// generic user action). Safe before the signal too — it just returns "".
func (r *WaitRegistration) Reason() string {
	if r == nil {
		return ""
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reason
}

// RegisterWait adds an in-flight wait to the active set and returns its
// registration plus the release func that removes it again — Execute defers
// the release so a finished wait never consumes a later Interrupt. The
// returned funcs are idempotent. A nil interrupter registers nothing and
// returns a nil registration with a no-op release.
func (w *WaitInterrupter) RegisterWait() (reg *WaitRegistration, release func()) {
	if w == nil {
		return nil, func() {}
	}
	reg = &WaitRegistration{ch: make(chan struct{})}
	w.mu.Lock()
	w.waits[reg] = struct{}{}
	w.mu.Unlock()
	var once sync.Once
	release = func() {
		once.Do(func() {
			w.mu.Lock()
			delete(w.waits, reg)
			w.mu.Unlock()
		})
	}
	return reg, release
}

// Interrupt ends every active wait early, recording cause as the reason the
// wait tools report in their results. It returns true when at least one
// wait was interrupted and false when nothing was waiting (a wait that
// already finished deregistered itself, so it cannot be interrupted after
// the fact). The reason is recorded before the signal channel closes, so a
// waking wait observes it; Interrupt itself never blocks a run that is not
// waiting.
func (w *WaitInterrupter) Interrupt(reason string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.waits) == 0 {
		return false
	}
	for reg := range w.waits {
		reg.mu.Lock()
		reg.reason = reason
		reg.mu.Unlock()
		close(reg.ch)
	}
	clear(w.waits)
	return true
}

// --- Context plumbing (mirrors WithDelegationRegistry) ---

type waitInterrupterKey struct{}

// WithWaitInterrupter returns a new context with the interrupter attached.
func WithWaitInterrupter(ctx context.Context, interrupter *WaitInterrupter) context.Context {
	return context.WithValue(ctx, waitInterrupterKey{}, interrupter)
}

// WaitInterrupterFrom extracts the interrupter from the context, or returns
// nil — a run wired without one keeps the wait tools' legacy behavior.
func WaitInterrupterFrom(ctx context.Context) *WaitInterrupter {
	if v, ok := ctx.Value(waitInterrupterKey{}).(*WaitInterrupter); ok {
		return v
	}
	return nil
}
