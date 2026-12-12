package backend

import (
	"errors"
)

// GoalDecisionResult is the structured outcome of a goal decision RPC. Ok is
// true when the pending prompt/suggestion was found and resolved with the
// user's decision; false means the request_id had no live pending prompt — it
// was already settled, or its owning task died and the abandonment broadcast
// fired while the card sat unclicked. The frontend settles such a card stale
// instead of surfacing an error (settleStaleGoalCard; specs/domains/goal-mode.md).
type GoalDecisionResult struct {
	Ok bool `json:"ok"`
}

// ConfirmGoal resolves a pending goal proposal with the user's approval: the
// (possibly user-edited) condition/verify/verificationMode unblocks the derivation
// agent's propose_goal call so the goal loop proceeds. sessionID exists only for the
// Wails RPC binding shape. See specs/domains/goal-mode.md.
func (f *FrontendAPI) ConfirmGoal(sessionID, requestID, condition, verify, verificationMode string) (GoalDecisionResult, error) {
	if f.appCell() == nil || f.app.Manager() == nil {
		return GoalDecisionResult{}, errors.New("session manager not initialized")
	}
	if requestID == "" {
		return GoalDecisionResult{}, errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalProposal(requestID, "approve", condition, verify, verificationMode) {
		return GoalDecisionResult{}, nil
	}
	return GoalDecisionResult{Ok: true}, nil
}

// CancelGoal resolves a pending goal proposal with a cancellation: propose_goal exits
// the goal loop without committing. See specs/domains/goal-mode.md.
func (f *FrontendAPI) CancelGoal(sessionID, requestID string) (GoalDecisionResult, error) {
	if f.appCell() == nil || f.app.Manager() == nil {
		return GoalDecisionResult{}, errors.New("session manager not initialized")
	}
	if requestID == "" {
		return GoalDecisionResult{}, errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalProposal(requestID, "cancel", "", "", "") {
		return GoalDecisionResult{}, nil
	}
	return GoalDecisionResult{Ok: true}, nil
}

// AcceptGoalSuggestion unblocks the pending goal-mode suggestion; the task enters the
// goal loop before any work starts. See specs/domains/goal-mode.md.
func (f *FrontendAPI) AcceptGoalSuggestion(sessionID, requestID string) (GoalDecisionResult, error) {
	if f.appCell() == nil || f.app.Manager() == nil {
		return GoalDecisionResult{}, errors.New("session manager not initialized")
	}
	if requestID == "" {
		return GoalDecisionResult{}, errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalSuggestion(requestID, "accept") {
		return GoalDecisionResult{}, nil
	}
	return GoalDecisionResult{Ok: true}, nil
}

// DeclineGoalSuggestion continues the plain run and suppresses further suggestions for
// the session. See specs/domains/goal-mode.md.
func (f *FrontendAPI) DeclineGoalSuggestion(sessionID, requestID string) (GoalDecisionResult, error) {
	if f.appCell() == nil || f.app.Manager() == nil {
		return GoalDecisionResult{}, errors.New("session manager not initialized")
	}
	if requestID == "" {
		return GoalDecisionResult{}, errors.New("request_id is required")
	}
	if !f.app.Manager().ResolveGoalSuggestion(requestID, "decline") {
		return GoalDecisionResult{}, nil
	}
	return GoalDecisionResult{Ok: true}, nil
}
