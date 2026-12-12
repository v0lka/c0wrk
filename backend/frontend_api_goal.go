package backend

import (
	"errors"
	"fmt"
)

// errNoPendingGoal is the stable sentinel wrapped by every goal-RPC rejection
// that means "this request_id has no live pending prompt/suggestion". The
// frontend matches its message prefix to settle an already-abandoned card as
// stale instead of surfacing an error (GoalProposalPanel.tsx;
// specs/domains/goal-mode.md).
var errNoPendingGoal = errors.New("no pending goal")

// ConfirmGoal resolves a pending goal proposal with the user's approval: the
// (possibly user-edited) condition/verify/verificationMode unblocks the derivation
// agent's propose_goal call so the goal loop proceeds. sessionID exists only for the
// Wails RPC binding shape. See specs/domains/goal-mode.md.
func (f *FrontendAPI) ConfirmGoal(sessionID, requestID, condition, verify, verificationMode string) error {
	if f.appCell() == nil || f.app.Manager() == nil {
		return errors.New("session manager not initialized")
	}
	if requestID == "" {
		return errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalProposal(requestID, "approve", condition, verify, verificationMode) {
		return fmt.Errorf("%w proposal for request_id %q", errNoPendingGoal, requestID)
	}
	return nil
}

// CancelGoal resolves a pending goal proposal with a cancellation: propose_goal exits
// the goal loop without committing. See specs/domains/goal-mode.md.
func (f *FrontendAPI) CancelGoal(sessionID, requestID string) error {
	if f.appCell() == nil || f.app.Manager() == nil {
		return errors.New("session manager not initialized")
	}
	if requestID == "" {
		return errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalProposal(requestID, "cancel", "", "", "") {
		return fmt.Errorf("%w proposal for request_id %q", errNoPendingGoal, requestID)
	}
	return nil
}

// AcceptGoalSuggestion unblocks the pending goal-mode suggestion; the task enters the
// goal loop before any work starts. See specs/domains/goal-mode.md.
func (f *FrontendAPI) AcceptGoalSuggestion(sessionID, requestID string) error {
	if f.appCell() == nil || f.app.Manager() == nil {
		return errors.New("session manager not initialized")
	}
	if requestID == "" {
		return errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalSuggestion(requestID, "accept") {
		return fmt.Errorf("%w suggestion for request_id %q", errNoPendingGoal, requestID)
	}
	return nil
}

// DeclineGoalSuggestion continues the plain run and suppresses further suggestions for
// the session. See specs/domains/goal-mode.md.
func (f *FrontendAPI) DeclineGoalSuggestion(sessionID, requestID string) error {
	if f.appCell() == nil || f.app.Manager() == nil {
		return errors.New("session manager not initialized")
	}
	if requestID == "" {
		return errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalSuggestion(requestID, "decline") {
		return fmt.Errorf("%w suggestion for request_id %q", errNoPendingGoal, requestID)
	}
	return nil
}
