package core

import (
	"context"
	"reflect"
	"testing"

	"github.com/v0lka/c0wrk/core/router"
)

// mcpsActivatedCalls collects the server lists of every MCPServersActivated
// emission on the spy, in order.
func mcpsActivatedCalls(spy *spyEmitter) [][]string {
	var out [][]string
	for _, c := range spy.calls {
		if c.method != "MCPServersActivated" || len(c.args) < 1 {
			continue
		}
		if servers, ok := c.args[0].([]string); ok {
			out = append(out, servers)
		}
	}
	return out
}

// assertEmittedAfterRouting pins the chat-row order: the "Explicit used MCP"
// event must land after the routing decision so the row renders next to
// "Skills activated".
func assertEmittedAfterRouting(t *testing.T, spy *spyEmitter) {
	t.Helper()
	routingIdx, mcpIdx := -1, -1
	for i, c := range spy.calls {
		switch c.method {
		case "Routing":
			if routingIdx == -1 {
				routingIdx = i
			}
		case "MCPServersActivated":
			if mcpIdx == -1 {
				mcpIdx = i
			}
		}
	}
	if mcpIdx == -1 {
		t.Fatal("no MCPServersActivated emitted")
	}
	if routingIdx == -1 {
		t.Fatal("no Routing event emitted")
	}
	if mcpIdx < routingIdx {
		t.Errorf("MCPServersActivated (idx %d) must follow Routing (idx %d)", mcpIdx, routingIdx)
	}
}

// TestExplicitMCPServersForDisplay pins the display set: every explicitly
// mentioned name survives unless its mode in the session context is
// "disabled"; names absent from the mode map stay allowed (the gated
// complement rule); output is sorted.
func TestExplicitMCPServersForDisplay(t *testing.T) {
	modes := map[string]string{
		"auto-srv":   mcpModeAuto,
		"manual-srv": mcpModeManual,
		"off-srv":    mcpModeDisabled,
	}
	got := explicitMCPServersForDisplay(modes, []string{"manual-srv", "off-srv", "auto-srv", "absent-srv"})
	want := []string{"absent-srv", "auto-srv", "manual-srv"}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("explicitMCPServersForDisplay = %v, want %v", got, want)
	}

	// All-auto world (nil modes): nothing is filtered.
	if got := explicitMCPServersForDisplay(nil, []string{"b", "a"}); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("explicitMCPServersForDisplay(nil modes) = %v, want sorted [a b]", got)
	}

	// Only-disabled mentions resolve to an empty set (no row).
	if got := explicitMCPServersForDisplay(map[string]string{"off": mcpModeDisabled}, []string{"off"}); len(got) != 0 {
		t.Errorf("explicitMCPServersForDisplay(disabled only) = %v, want empty", got)
	}
}

// TestRouteOrContinue_ExplicitUsedMCP_FreshRouting covers the fresh routing
// path: the mention set rides the context into routeAndActivateSkills and is
// emitted right after the routing decision. A mentioned auto-mode server is
// displayed alongside the manual one — the mention is what makes it explicit.
func TestRouteOrContinue_ExplicitUsedMCP_FreshRouting(t *testing.T) {
	caller := &countingRouterCaller{content: fastPathRoutingJSON}
	spy := &spyEmitter{}
	o := &Orchestrator{
		router: router.New(caller, router.Config{
			SystemPrompt:  "Tools: {{AVAILABLE-TOOLS}}\nMatching: {{TOOL-MATCHING}}",
			HistoryWindow: 5,
		}),
		emitter: spy,
		config: OrchestratorConfig{MCPServerModes: map[string]CapabilityModes{
			"manual-srv": bothCtxModes(mcpModeManual),
			"auto-srv":   bothCtxModes(mcpModeAuto),
		}},
	}
	ctx := WithUserMCPServers(context.Background(), []string{"manual-srv", "auto-srv"})
	if _, _, _, _, err := o.routeOrContinue(
		ctx, "fix the failing test", "sess-mcp", HandleOptions{}, nil, nil); err != nil {
		t.Fatalf("routing failed: %v", err)
	}
	assertEmittedAfterRouting(t, spy)
	calls := mcpsActivatedCalls(spy)
	if len(calls) != 1 {
		t.Fatalf("MCPServersActivated emissions = %d, want 1", len(calls))
	}
	if want := []string{"auto-srv", "manual-srv"}; !reflect.DeepEqual(calls[0], want) {
		t.Errorf("emitted servers = %v, want %v", calls[0], want)
	}
}

// TestRouteOrContinue_ExplicitUsedMCP_DisabledMentionFiltered pins the mode
// override rule: a mention never pulls a disabled server into the display set.
func TestRouteOrContinue_ExplicitUsedMCP_DisabledMentionFiltered(t *testing.T) {
	caller := &countingRouterCaller{content: fastPathRoutingJSON}
	spy := &spyEmitter{}
	o := &Orchestrator{
		router: router.New(caller, router.Config{
			SystemPrompt:  "Tools: {{AVAILABLE-TOOLS}}\nMatching: {{TOOL-MATCHING}}",
			HistoryWindow: 5,
		}),
		emitter: spy,
		config: OrchestratorConfig{MCPServerModes: map[string]CapabilityModes{
			"gone": bothCtxModes(mcpModeDisabled),
		}},
	}
	ctx := WithUserMCPServers(context.Background(), []string{"github", "gone"})
	if _, _, _, _, err := o.routeOrContinue(
		ctx, "fix the failing test", "sess-mcp", HandleOptions{}, nil, nil); err != nil {
		t.Fatalf("routing failed: %v", err)
	}
	calls := mcpsActivatedCalls(spy)
	if len(calls) != 1 {
		t.Fatalf("MCPServersActivated emissions = %d, want 1", len(calls))
	}
	if want := []string{"github"}; !reflect.DeepEqual(calls[0], want) {
		t.Errorf("emitted servers = %v, want %v (disabled mention filtered)", calls[0], want)
	}
}

// TestRouteOrContinue_ExplicitUsedMCP_ContinuationFastPath covers the
// heuristic fast-path: the cached-verdict route re-emits the mention set
// through reactivateSkills without a router call.
func TestRouteOrContinue_ExplicitUsedMCP_ContinuationFastPath(t *testing.T) {
	o, caller, spy := newFastPathOrchestrator(fastPathRoutingJSON)
	mctx := func() context.Context { return WithUserMCPServers(context.Background(), []string{"github"}) }

	if _, _, _, _, err := o.routeOrContinue(
		mctx(), "fix the failing test", "sess-mcp", HandleOptions{}, nil, nil); err != nil {
		t.Fatalf("initial routing failed: %v", err)
	}
	if _, _, _, _, err := o.routeOrContinue(
		mctx(), "ok", "sess-mcp", HandleOptions{}, nil, nil); err != nil {
		t.Fatalf("fast-path routing failed: %v", err)
	}
	if got := caller.callCount(); got != 1 {
		t.Fatalf("router calls = %d, want 1 (fast-path must skip the router)", got)
	}
	calls := mcpsActivatedCalls(spy)
	if len(calls) != 2 {
		t.Fatalf("MCPServersActivated emissions = %d, want 2 (fresh + fast-path)", len(calls))
	}
	for i, servers := range calls {
		if want := []string{"github"}; !reflect.DeepEqual(servers, want) {
			t.Errorf("emission %d servers = %v, want %v", i, servers, want)
		}
	}
}

// TestReactivateSkills_ExplicitUsedMCP_EmittedWithoutSkills pins the
// independent gating: the mention set emits even when no skills match (the
// skills block early-returns) — an MCP-only mention still gets its row.
func TestReactivateSkills_ExplicitUsedMCP_EmittedWithoutSkills(t *testing.T) {
	spy := &spyEmitter{}
	o := &Orchestrator{emitter: spy} // no skillManager: skills path early-returns
	ctx := WithUserMCPServers(context.Background(), []string{"github"})
	o.reactivateSkills(ctx, &router.RoutingDecision{MatchedSkills: []string{"no-such-skill"}}, nil)

	calls := mcpsActivatedCalls(spy)
	if len(calls) != 1 || !reflect.DeepEqual(calls[0], []string{"github"}) {
		t.Fatalf("MCPServersActivated emissions = %v, want [[github]]", calls)
	}
	for _, c := range spy.calls {
		if c.method == "SkillsActivated" {
			t.Error("SkillsActivated must not fire without matching skills")
		}
	}
}

// TestReactivateSkills_ExplicitUsedMCP_EmptyMentionsSilent pins the no-row
// case: no mentions (auto-only world) emit nothing.
func TestReactivateSkills_ExplicitUsedMCP_EmptyMentionsSilent(t *testing.T) {
	spy := &spyEmitter{}
	o := &Orchestrator{emitter: spy}
	o.reactivateSkills(context.Background(), &router.RoutingDecision{}, nil)
	if calls := mcpsActivatedCalls(spy); len(calls) != 0 {
		t.Fatalf("MCPServersActivated emissions = %v, want none", calls)
	}
}
