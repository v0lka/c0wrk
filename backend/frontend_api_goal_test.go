package backend

import (
	"io"
	"log/slog"
	"testing"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// goalTestApp builds a minimal Application + FrontendAPI wired with a real
// session.Manager (whose orchestrator factory returns nil — the goal RPCs
// don't execute tasks, they only resolve pending proposals). The manager's
// goal-proposal resolver can be set by the test to capture arguments.
func goalTestApp(t *testing.T) *FrontendAPI {
	t.Helper()
	emitFunc := func(session.Event) {}
	factory := func(coreEmitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		return nil, nil
	}
	mgr := session.NewManager(factory, emitFunc, t.TempDir())
	app := &Application{manager: mgr}
	return seedPublishedAPI(&FrontendAPI{app: app})
}

// TestConfirmGoal_DelegatesToResolver verifies ConfirmGoal forwards the
// approve decision with the condition/verify/verification_mode values.
func TestConfirmGoal_DelegatesToResolver(t *testing.T) {
	f := goalTestApp(t)
	var gotDecision, gotCond, gotVerify, gotMode string
	f.app.manager.SetGoalProposalResolver(func(_, decision, cond, verify, mode string) bool {
		gotDecision, gotCond, gotVerify, gotMode = decision, cond, verify, mode
		return true
	})
	res, err := f.ConfirmGoal("s", "req-1", "cond", "ver", "executable")
	if err != nil {
		t.Fatalf("ConfirmGoal error = %v", err)
	}
	if !res.Ok {
		t.Error("ConfirmGoal Ok = false, want true for a live proposal")
	}
	if gotDecision != "approve" || gotCond != "cond" || gotVerify != "ver" || gotMode != "executable" {
		t.Errorf("resolver got (%q,%q,%q,%q), want (approve,cond,ver,executable)", gotDecision, gotCond, gotVerify, gotMode)
	}
}

// TestCancelGoal_DelegatesToResolver verifies CancelGoal forwards decision=cancel.
func TestCancelGoal_DelegatesToResolver(t *testing.T) {
	f := goalTestApp(t)
	var gotDecision string
	f.app.manager.SetGoalProposalResolver(func(_, decision, _, _, _ string) bool {
		gotDecision = decision
		return true
	})
	if res, err := f.CancelGoal("s", "req-3"); err != nil {
		t.Fatalf("CancelGoal error = %v", err)
	} else if !res.Ok {
		t.Error("CancelGoal Ok = false, want true for a live proposal")
	}
	if gotDecision != "cancel" {
		t.Errorf("resolver decision = %q, want cancel", gotDecision)
	}
}

// TestGoalSuggestionRPCs_DelegateToResolver verifies Accept/DeclineGoalSuggestion
// forward accept/decline to the resolver and report a structured ok result on a
// live suggestion.
func TestGoalSuggestionRPCs_DelegateToResolver(t *testing.T) {
	f := goalTestApp(t)
	var gotDecision string
	f.app.manager.SetGoalSuggestionResolver(func(_, decision string) bool {
		gotDecision = decision
		return true
	})
	if res, err := f.AcceptGoalSuggestion("s", "req-2"); err != nil {
		t.Fatalf("AcceptGoalSuggestion error = %v", err)
	} else if !res.Ok {
		t.Error("AcceptGoalSuggestion Ok = false, want true for a live suggestion")
	}
	if gotDecision != "accept" {
		t.Errorf("resolver decision = %q, want accept", gotDecision)
	}
	gotDecision = ""
	if res, err := f.DeclineGoalSuggestion("s", "req-4"); err != nil {
		t.Fatalf("DeclineGoalSuggestion error = %v", err)
	} else if !res.Ok {
		t.Error("DeclineGoalSuggestion Ok = false, want true for a live suggestion")
	}
	if gotDecision != "decline" {
		t.Errorf("resolver decision = %q, want decline", gotDecision)
	}
}

// TestGoalRPCs_NoResolverReportsNotOk verifies the goal RPCs report a
// structured not-ok result WITHOUT an error when the resolver finds no pending
// prompt — a dead card settles stale on the frontend (ok=false), it does not
// surface an error (frontend_api_goal.go GoalDecisionResult).
func TestGoalRPCs_NoResolverReportsNotOk(t *testing.T) {
	f := goalTestApp(t)
	// No resolver installed — ResolveGoalProposal/ResolveGoalSuggestion return false.
	if res, err := f.ConfirmGoal("s", "req-x", "c", "v", "executable"); err != nil || res.Ok {
		t.Errorf("ConfirmGoal = (%+v, %v), want ({Ok:false}, nil)", res, err)
	}
	if res, err := f.CancelGoal("s", "req-x"); err != nil || res.Ok {
		t.Errorf("CancelGoal = (%+v, %v), want ({Ok:false}, nil)", res, err)
	}
	if res, err := f.AcceptGoalSuggestion("s", "req-x"); err != nil || res.Ok {
		t.Errorf("AcceptGoalSuggestion = (%+v, %v), want ({Ok:false}, nil)", res, err)
	}
	if res, err := f.DeclineGoalSuggestion("s", "req-x"); err != nil || res.Ok {
		t.Errorf("DeclineGoalSuggestion = (%+v, %v), want ({Ok:false}, nil)", res, err)
	}
}

// TestGoalRPCs_EmptyRequestID verifies the validation guard.
func TestGoalRPCs_EmptyRequestID(t *testing.T) {
	f := goalTestApp(t)
	if _, err := f.ConfirmGoal("s", "", "c", "v", "executable"); err == nil {
		t.Error("ConfirmGoal with empty requestID should error")
	}
	if _, err := f.CancelGoal("s", ""); err == nil {
		t.Error("CancelGoal with empty requestID should error")
	}
}

// TestGoalRPCs_NoManagerReturnsError verifies the guard when the app/manager
// isn't initialized.
func TestGoalRPCs_NoManagerReturnsError(t *testing.T) {
	f := &FrontendAPI{} // no app
	f.seedPublished.Store(true)
	if _, err := f.ConfirmGoal("s", "r", "c", "v", "executable"); err == nil {
		t.Error("ConfirmGoal expected error when manager is not initialized")
	}
	if _, err := f.CancelGoal("s", "r"); err == nil {
		t.Error("CancelGoal expected error when manager is not initialized")
	}
	if _, err := f.AcceptGoalSuggestion("s", "r"); err == nil {
		t.Error("AcceptGoalSuggestion expected error when manager is not initialized")
	}
	if _, err := f.DeclineGoalSuggestion("s", "r"); err == nil {
		t.Error("DeclineGoalSuggestion expected error when manager is not initialized")
	}
}
