package core

import (
	"context"
	"errors"
	"slices"
	"sort"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/v0lka/c0wrk/core/modelprofiles"
	"github.com/v0lka/sp4rk/agent/router"
	"github.com/v0lka/sp4rk/llm"
	sdktools "github.com/v0lka/sp4rk/tools"
)

// modelProfilesTestTools is a compact tool set exercising pinned, orchestration,
// protected, and MCP tools. Note: search_facts / ask_user / update_checklist
// (also protected) are intentionally ABSENT to prove the filter keeps only the
// protected tools that actually exist in the input.
func modelProfilesTestTools() []sdktools.ToolDescriptor {
	return []sdktools.ToolDescriptor{
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "write_file", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "bash_exec", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "web_search", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "finish", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "store_fact", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "delegate", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "declare_plan", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "reflect", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "mcp_linter", SourceCategory: sdktools.SourceCategoryMCP},
	}
}

// TestApplyModelProfilesToolFilter_OffPassthrough verifies that when the profile is
// disabled (master toggle OR essential-tools variant), the tool set is returned
// UNTOUCHED — zero behavior change. Master OFF returns the input slice itself
// (same backing array) regardless of the wait-tools knob.
func TestApplyModelProfilesToolFilter_OffPassthrough(t *testing.T) {
	in := modelProfilesTestTools()

	// Master toggle off — even with the wait-tools knob off and the variant
	// on, nothing is touched (the strip is master-gated).
	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: false,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:       true,
			AlwaysPresent: []string{"read_file"},
			WaitTools:     false,
		},
	}}}
	got := o.applyModelProfilesToolFilter(in)
	if len(got) != len(in) {
		t.Errorf("master OFF: expected %d tools (untouched), got %d", len(in), len(got))
	}
	if len(in) > 0 && &got[0] != &in[0] {
		t.Error("master OFF: must return the input slice itself (same backing array)")
	}

	// Essential-tools variant off (wait tools kept): full passthrough.
	o2 := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: true,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:   false,
			WaitTools: true,
		},
	}}}
	got2 := o2.applyModelProfilesToolFilter(in)
	if len(got2) != len(in) {
		t.Errorf("variant OFF: expected %d tools (untouched), got %d", len(in), len(got2))
	}
}

// TestApplyModelProfilesToolFilter_StaticSelection verifies the core SelectTools
// contract routed through the orchestrator: the kept set is exactly the
// user's always-present pins ∪ the protected orchestration tools ∪ every MCP
// tool — no slot budget, no router matching — while unpinned core tools and
// conductor-only orchestration tools are dropped.
func TestApplyModelProfilesToolFilter_StaticSelection(t *testing.T) {
	in := modelProfilesTestTools()
	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: true,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:       true,
			AlwaysPresent: []string{"web_search"},
		},
	}}}

	got := o.applyModelProfilesToolFilter(in)

	// Exactly pins ∪ protected (finish, store_fact) ∪ MCP: the unpinned core
	// tools (read_file, write_file, bash_exec) are dropped alongside the
	// conductor-only orchestration tools.
	want := []string{"finish", "mcp_linter", "store_fact", "web_search"}
	if have := sortedToolNames(got); !equalNames(want, have) {
		t.Errorf("static selection mismatch: got %v, want %v", have, want)
	}
}

// waitToolsTestInput interleaves the three wait tools with ordinary core
// tools and one MCP tool so the strip's order preservation and its "nothing
// else changes" contract are both observable.
func waitToolsTestInput() []sdktools.ToolDescriptor {
	return []sdktools.ToolDescriptor{
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "wait", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "write_file", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "wait_for_one", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "bash_exec", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "wait_for_all", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "finish", SourceCategory: sdktools.SourceCategoryCore},
		{Name: "mcp_linter", SourceCategory: sdktools.SourceCategoryMCP},
	}
}

func orderedToolNames(descs []sdktools.ToolDescriptor) []string {
	names := make([]string, 0, len(descs))
	for _, d := range descs {
		names = append(names, d.Name)
	}
	return names
}

// TestApplyModelProfilesToolFilter_WaitTools pins the essential_tools.wait_tools
// contract (specs/domains/model-profiles.md): master-gated (off → identity,
// regardless of the knob), narrowing-independent (off + knob off → exactly the
// three wait tools removed, every other descriptor identical in order),
// pin-overriding (narrowing on + `wait` pinned in always_present → still
// absent), and inert when on (tools present with narrowing on or off).
func TestApplyModelProfilesToolFilter_WaitTools(t *testing.T) {
	in := waitToolsTestInput()
	inputNames := orderedToolNames(in)
	withoutWait := []string{"read_file", "write_file", "bash_exec", "finish", "mcp_linter"}
	orchestrator := func(enabled, narrowing, waitTools bool, pins []string) *Orchestrator {
		return &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
			Enabled: enabled,
			EssentialTools: ModelProfilesEssentialSettings{
				Enabled:       narrowing,
				AlwaysPresent: pins,
				WaitTools:     waitTools,
			},
		}}}
	}

	// Master ON, narrowing OFF, knob OFF: exactly the wait tools are gone and
	// the input slice itself is untouched (the strip allocates).
	o := orchestrator(true, false, false, nil)
	got := o.applyModelProfilesToolFilter(in)
	if names := orderedToolNames(got); !equalNames(withoutWait, names) {
		t.Errorf("narrowing OFF + wait_tools OFF: got %v, want %v", names, withoutWait)
	}
	if diff := cmp.Diff(inputNames, orderedToolNames(in)); diff != "" {
		t.Errorf("the input slice must be left untouched:\n%s", diff)
	}

	// Master ON, narrowing ON, knob OFF, `wait` explicitly pinned: the strip
	// runs AFTER SelectTools, so the pin cannot resurrect the tool.
	o = orchestrator(true, true, false, []string{"wait", "wait_for_all", "bash_exec", "read_file"})
	got = o.applyModelProfilesToolFilter(in)
	// SelectTools keeps pins ∪ protected (finish) ∪ MCP; the strip then
	// removes both pinned wait tools.
	wantNarrowed := []string{"read_file", "bash_exec", "finish", "mcp_linter"}
	if names := orderedToolNames(got); !equalNames(wantNarrowed, names) {
		t.Errorf("narrowing ON + pinned wait tools + wait_tools OFF: got %v, want %v", names, wantNarrowed)
	}

	// Knob ON: the wait tools stay, with narrowing off (full passthrough)…
	o = orchestrator(true, false, true, nil)
	got = o.applyModelProfilesToolFilter(in)
	if names := orderedToolNames(got); !equalNames(inputNames, names) {
		t.Errorf("narrowing OFF + wait_tools ON: got %v, want the full input %v", names, inputNames)
	}
	// …and with narrowing on when pinned (SelectTools keeps them like any pin).
	o = orchestrator(true, true, true, []string{"wait", "wait_for_one", "wait_for_all", "read_file"})
	got = o.applyModelProfilesToolFilter(in)
	wantKept := []string{"read_file", "wait", "wait_for_one", "wait_for_all", "finish", "mcp_linter"}
	if names := orderedToolNames(got); !equalNames(wantKept, names) {
		t.Errorf("narrowing ON + pinned wait tools + wait_tools ON: got %v, want %v", names, wantKept)
	}

	// The wait tool names are the single source in core/modelprofiles: the
	// registry constants must stay in lockstep with it.
	wantNames := []string{ToolWait, ToolWaitForOne, ToolWaitForAll}
	slices.Sort(wantNames)
	if diff := cmp.Diff(wantNames, modelprofiles.WaitToolNames()); diff != "" {
		t.Errorf("modelprofiles.WaitToolNames() must mirror core.ToolWait*:\n%s", diff)
	}
}

// TestApplyModelProfilesToolFilter_EmitsNoToolEvents verifies the UI contract: the
// narrowing is a silent, deterministic background step — it must not emit any
// service diagnostics or tool-assignment cards into the chat.
func TestApplyModelProfilesToolFilter_EmitsNoToolEvents(t *testing.T) {
	spy := &spyEmitter{}
	o := &Orchestrator{
		config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
			Enabled: true,
			EssentialTools: ModelProfilesEssentialSettings{
				Enabled:       true,
				AlwaysPresent: []string{"read_file"},
			},
		}},
		emitter: spy,
	}

	_ = o.applyModelProfilesToolFilter(modelProfilesTestTools())

	if len(spy.calls) != 0 {
		t.Errorf("tool narrowing must emit no events; got %d", len(spy.calls))
	}
}

// stubRouterCaller is an agent.LLMCaller that always answers with the same
// (deliberately unparseable) content, driving the router's built-in repair
// cycle to exhaustion.
type stubRouterCaller struct{ content string }

func (s *stubRouterCaller) Call(_ context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	return &llm.ChatResponse{Message: llm.Message{Role: "assistant", Content: s.content}}, nil
}

// TestRouteAndActivateSkills_RoutingParseErrorFallsBackUnderModelProfiles covers
// the exhausted routing-JSON repair cycle: with the model-profile profile active,
// an unparseable routing decision must degrade to default routing (general /
// defaultResumeComplexity) instead of failing the task.
func TestRouteAndActivateSkills_RoutingParseErrorFallsBackUnderModelProfiles(t *testing.T) {
	spy := &spyEmitter{}
	o := &Orchestrator{
		router: router.New(&stubRouterCaller{content: "definitely not json <<<"}, router.Config{
			SystemPrompt:  "Tools: {{AVAILABLE-TOOLS}}\nMatching: {{TOOL-MATCHING}}",
			HistoryWindow: 5,
		}),
		config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
			Enabled: true,
			EssentialTools: ModelProfilesEssentialSettings{
				Enabled:       true,
				AlwaysPresent: []string{"read_file"},
			},
		}},
		emitter: spy,
	}
	_, routing, _, _, err := o.routeAndActivateSkills(
		context.Background(), "fix the failing test", HandleOptions{}, nil, modelProfilesTestTools())
	if err != nil {
		t.Fatalf("routing parse error must not fail the task under the model-profile essential-tools narrowing: %v", err)
	}
	if routing == nil || routing.Domain != "general" || routing.Complexity != defaultResumeComplexity {
		t.Errorf("expected default routing decision (general/%d), got %+v", defaultResumeComplexity, routing)
	}
	assertFallbackDiagnostic(t, spy, "routing_parse")
}

// TestRouteAndActivateSkills_RoutingParseErrorStillFailsWhenProfileOff is the
// no-regression guard: without the model-profile profile the routing parse error
// keeps failing the task exactly as before.
func TestRouteAndActivateSkills_RoutingParseErrorStillFailsWhenProfileOff(t *testing.T) {
	o := &Orchestrator{
		router: router.New(&stubRouterCaller{content: "definitely not json <<<"}, router.Config{
			SystemPrompt:  "Tools: {{AVAILABLE-TOOLS}}\nMatching: {{TOOL-MATCHING}}",
			HistoryWindow: 5,
		}),
		config:  OrchestratorConfig{}, // profile off (default)
		emitter: &spyEmitter{},
	}

	_, _, _, _, err := o.routeAndActivateSkills(
		context.Background(), "fix the failing test", HandleOptions{}, nil, modelProfilesTestTools())
	if err == nil {
		t.Fatal("routing parse error must still fail the task when the model-profile profile is off")
	}
	if !errors.Is(err, router.ErrRoutingParse) {
		t.Errorf("error should wrap router.ErrRoutingParse, got: %v", err)
	}
}

func equalNames(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func assertFallbackDiagnostic(t *testing.T, spy *spyEmitter, fallback string) {
	t.Helper()
	for _, c := range spy.calls {
		if c.method != "ServiceWithMeta" {
			continue
		}
		if len(c.args) > 1 {
			if meta, ok := c.args[1].(map[string]any); ok && meta["fallback"] == fallback {
				return
			}
		}
	}
	t.Errorf("fallback must emit a ServiceWithMeta diagnostic with fallback=%s", fallback)
}

// TestApplyModelProfilesToolFilter_CompactsDescriptions verifies that description
// compaction applies to the static selection: known builtins carry their
// compact one-liners while unknown (MCP) tools keep their original
// descriptions.
func TestApplyModelProfilesToolFilter_CompactsDescriptions(t *testing.T) {
	in := modelProfilesTestTools()
	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: true,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:             true,
			AlwaysPresent:       []string{"read_file"},
			CompactDescriptions: true,
		},
	}}}

	got := o.applyModelProfilesToolFilter(in)

	byName := map[string]string{}
	for _, d := range got {
		byName[d.Name] = d.Description
	}
	if want := modelprofiles.CompactDescription("read_file"); byName["read_file"] != want {
		t.Errorf("known builtin must carry its compact description: got %q, want %q", byName["read_file"], want)
	}
	if byName["mcp_linter"] != "" {
		t.Errorf("unknown (MCP) tool description must be untouched, got %q", byName["mcp_linter"])
	}
}

// TestApplyModelProfilesToolFilter_RequestedAgentsGuaranteeDelegate verifies the
// turn-scoped delegate guarantee: with narrowing active and an explicit
// #agent mention threaded into the context (enrichAgentContext →
// WithUserAgents), the delegate tool survives the filter even though it is
// neither pinned, nor protected, nor MCP-sourced — the "## Requested
// Subagents" directive in the Conductor's prompt must never reference a tool
// the model cannot call. The call mirrors the production wiring in
// HandleMessage's task flow exactly.
func TestApplyModelProfilesToolFilter_RequestedAgentsGuaranteeDelegate(t *testing.T) {
	in := modelProfilesTestTools()
	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: true,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:       true,
			AlwaysPresent: []string{"read_file"},
		},
	}}}

	ctx := WithUserAgents(context.Background(), []string{"x"})
	got := o.applyModelProfilesToolFilter(in, modelProfilesAgentGuaranteedTools(ctx)...)
	names := sortedToolNames(got)

	if !containsToolName(names, "delegate") {
		t.Errorf("requested subagents must guarantee delegate in the narrowed set; got %v", names)
	}
	// Only delegate is turn-guaranteed: unrelated orchestration tools stay
	// excluded.
	for _, drop := range []string{"declare_plan", "reflect"} {
		if containsToolName(names, drop) {
			t.Errorf("only delegate is turn-guaranteed; %q must stay excluded; got %v", drop, names)
		}
	}
}

// TestApplyModelProfilesToolFilter_NoRequestedAgentsExcludesDelegate is the
// no-regression guard for the turn-scoped guarantee: without explicit
// #mentions the helper yields no extra guarantees, so the filtered set is
// identical to the extra-free call and delegate stays a conductor-only,
// excluded tool.
func TestApplyModelProfilesToolFilter_NoRequestedAgentsExcludesDelegate(t *testing.T) {
	in := modelProfilesTestTools()
	o := &Orchestrator{config: OrchestratorConfig{ModelProfiles: ModelProfilesSettings{
		Enabled: true,
		EssentialTools: ModelProfilesEssentialSettings{
			Enabled:       true,
			AlwaysPresent: []string{"read_file"},
		},
	}}}

	if got := modelProfilesAgentGuaranteedTools(context.Background()); got != nil {
		t.Errorf("no requested agents must yield no extra guarantees, got %v", got)
	}

	base := o.applyModelProfilesToolFilter(in)
	withCtx := o.applyModelProfilesToolFilter(in, modelProfilesAgentGuaranteedTools(context.Background())...)
	if !equalNames(sortedToolNames(base), sortedToolNames(withCtx)) {
		t.Errorf("empty UserAgents must not change the filtered set: got %v, want %v",
			sortedToolNames(withCtx), sortedToolNames(base))
	}
	if containsToolName(sortedToolNames(withCtx), "delegate") {
		t.Error("without requested agents delegate must stay excluded")
	}
}

func sortedToolNames(descs []sdktools.ToolDescriptor) []string {
	names := make([]string, 0, len(descs))
	for _, d := range descs {
		names = append(names, d.Name)
	}
	sort.Strings(names)
	return names
}

func containsToolName(haystack []string, needle string) bool {
	for _, s := range haystack {
		if s == needle {
			return true
		}
	}
	return false
}
