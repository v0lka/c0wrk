package desktop

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/session"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// TestGetPendingActions_EmptyReturnsNonNilSlices guards against the Go
// nil-slice JSON gotcha: a nil slice marshals to `null`, which the frontend
// shape guard (isPendingActionsResponse) rejects — silently disabling HITL
// reconciliation on session switch. Every kind must serialize to `[]` (not
// null) even when no pending actions of that kind exist.
func TestGetPendingActions_EmptyReturnsNonNilSlices(t *testing.T) {
	a := &App{}

	resp, err := a.GetPendingActions("sess-1")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if resp.ToolConfirms == nil || resp.StepLimits == nil || resp.PlanApprovals == nil || resp.AskUser == nil || resp.MCPInput == nil || resp.GoalProposals == nil || resp.GoalSuggestions == nil {
		t.Fatalf("expected all slices non-nil, got %+v", resp)
	}
	if len(resp.ToolConfirms) != 0 || len(resp.StepLimits) != 0 ||
		len(resp.PlanApprovals) != 0 || len(resp.AskUser) != 0 || len(resp.MCPInput) != 0 ||
		len(resp.GoalProposals) != 0 || len(resp.GoalSuggestions) != 0 {
		t.Fatalf("expected all slices empty, got %+v", resp)
	}

	// The critical assertion: empty kinds marshal to JSON `[]`, never `null`.
	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	asString := string(raw)
	for _, want := range []string{`"tool_confirms":[]`, `"step_limits":[]`, `"plan_approvals":[]`, `"ask_user":[]`, `"mcp_input":[]`, `"goal_proposals":[]`, `"goal_suggestions":[]`} {
		if !strings.Contains(asString, want) {
			t.Errorf("expected %s in JSON, got %s", want, asString)
		}
	}
}

// TestGetPendingActions_PartialKeepsEmptyKindsNonNil verifies that a session
// with only one kind of pending action (the common case) still returns
// non-nil empty slices for the other kinds — otherwise the frontend would
// reject the whole response and drop the live pending prompt.
func TestGetPendingActions_PartialKeepsEmptyKindsNonNil(t *testing.T) {
	a := &App{}
	const sid = "sess-1"

	a.pendingAskUser.Store("req-1", &pendingAskUserEntry{
		ch:        make(chan coretools.AskUserResponse, 1),
		sessionID: sid,
		payload: session.AskUserPayload{
			RequestID: "req-1",
			Questions: []coretools.AskUserQuestion{
				{ID: "q1", Question: "Pick one", Options: []coretools.AskUserOption{{Label: "A", Value: "a"}}},
			},
		},
	})
	t.Cleanup(func() { a.pendingAskUser.Delete("req-1") })

	resp, err := a.GetPendingActions(sid)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if len(resp.AskUser) != 1 || resp.AskUser[0].RequestID != "req-1" {
		t.Fatalf("expected one ask_user (req-1), got %+v", resp.AskUser)
	}
	// The bug: these were nil (→ JSON null) when no entries of the kind exist.
	if resp.ToolConfirms == nil || resp.StepLimits == nil || resp.PlanApprovals == nil || resp.MCPInput == nil || resp.GoalProposals == nil || resp.GoalSuggestions == nil {
		t.Fatalf("expected empty (non-nil) slices for absent kinds, got %+v", resp)
	}

	raw, err := json.Marshal(resp)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	// The empty kinds must serialize to `[]`, never `null` (the bug). Check
	// each absent kind explicitly rather than substring-matching "null", which
	// would falsely fail if a value (e.g. args/plan_content) legitimately
	// contained that substring.
	for _, want := range []string{`"tool_confirms":[]`, `"step_limits":[]`, `"plan_approvals":[]`, `"mcp_input":[]`, `"goal_proposals":[]`, `"goal_suggestions":[]`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("expected %s in JSON, got %s", want, raw)
		}
	}
}

// TestGetPendingActions_FiltersBySession ensures entries from other sessions
// are excluded.
func TestGetPendingActions_FiltersBySession(t *testing.T) {
	a := &App{}
	a.pendingAskUser.Store("req-other", &pendingAskUserEntry{
		ch:        make(chan coretools.AskUserResponse, 1),
		sessionID: "other-session",
		payload:   session.AskUserPayload{RequestID: "req-other"},
	})
	t.Cleanup(func() { a.pendingAskUser.Delete("req-other") })

	resp, err := a.GetPendingActions("this-session")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.AskUser) != 0 {
		t.Errorf("expected no ask_user for this-session, got %+v", resp.AskUser)
	}
}

// TestGetPendingActions_MCPInputSweep pins the mcp_input resurfacing path:
// the sweep lists the session's pending elicitation cards (the reload path —
// the prompt event itself is transient) and filters other sessions out.
func TestGetPendingActions_MCPInputSweep(t *testing.T) {
	a := &App{}
	a.pendingMCPInput.Store("mi-1", &pendingMCPInputEntry{
		ch:        make(chan mcp.ElicitationAnswer, 1),
		sessionID: "sess-1",
		payload: session.MCPInputPayload{
			RequestID: "mi-1", Server: "srv-x", Message: "City?", Schema: `{"type":"string"}`,
		},
	})
	t.Cleanup(func() { a.pendingMCPInput.Delete("mi-1") })
	a.pendingMCPInput.Store("mi-other", &pendingMCPInputEntry{
		ch:        make(chan mcp.ElicitationAnswer, 1),
		sessionID: "sess-other",
		payload:   session.MCPInputPayload{RequestID: "mi-other"},
	})
	t.Cleanup(func() { a.pendingMCPInput.Delete("mi-other") })

	resp, err := a.GetPendingActions("sess-1")
	if err != nil {
		t.Fatalf("GetPendingActions: %v", err)
	}
	if len(resp.MCPInput) != 1 {
		t.Fatalf("MCPInput = %d entries, want 1 (the other session's card filtered)", len(resp.MCPInput))
	}
	card := resp.MCPInput[0]
	if card.RequestID != "mi-1" || card.Server != "srv-x" || card.Message != "City?" || card.Schema != `{"type":"string"}` {
		t.Errorf("card = %+v, want the full payload mirrored", card)
	}
}
