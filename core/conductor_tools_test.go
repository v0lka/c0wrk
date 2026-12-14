package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// subagentToolSet builds a representative registry descriptor list spanning
// every capability group, Conductor-only system tools, MCP tools, and an
// untagged tool (zero group — must match no group-based grant, fail-closed).
func subagentToolSet() []sdktools.ToolDescriptor {
	return []sdktools.ToolDescriptor{
		// local_read
		{Name: "read_file", Group: sdktools.GroupLocalRead},
		{Name: "list_directory", Group: sdktools.GroupLocalRead},
		{Name: "glob", Group: sdktools.GroupLocalRead},
		{Name: "ripgrep", Group: sdktools.GroupLocalRead},
		// remote_read
		{Name: "web_search", Group: sdktools.GroupRemoteRead},
		{Name: "web_fetch", Group: sdktools.GroupRemoteRead},
		// system
		{Name: "finish", Group: sdktools.GroupSystem},
		{Name: "store_fact", Group: sdktools.GroupSystem},
		{Name: "search_facts", Group: sdktools.GroupSystem},
		{Name: "read_step_output", Group: sdktools.GroupSystem},
		{Name: "tool_result_read", Group: sdktools.GroupSystem},
		{Name: "semantic_search", Group: sdktools.GroupSystem},
		{Name: "read_skill_resource", Group: sdktools.GroupSystem},
		{Name: "ask_user", Group: sdktools.GroupSystem},
		// system, waiting tools: plain wait reaches every agent (ADR-136)
		{Name: "wait", Group: sdktools.GroupSystem},
		// system, Conductor-only (stripped for every regular subagent)
		{Name: "delegate", Group: sdktools.GroupSystem},
		{Name: "cancel_delegation", Group: sdktools.GroupSystem},
		{Name: "wait_for_one", Group: sdktools.GroupSystem},
		{Name: "wait_for_all", Group: sdktools.GroupSystem},
		{Name: "declare_plan", Group: sdktools.GroupSystem},
		{Name: "execute_plan", Group: sdktools.GroupSystem},
		{Name: "declare_step_complete", Group: sdktools.GroupSystem},
		{Name: "reflect", Group: sdktools.GroupSystem},
		// system, goal-loop-only (stripped from EVERY subagent toolset: they
		// belong to the goal-loop Conductor and the independent verifier)
		{Name: "propose_goal", Group: sdktools.GroupSystem},
		{Name: "declare_verification", Group: sdktools.GroupSystem},
		// execute
		{Name: "bash_exec", Group: sdktools.GroupExecute},
		// local_write
		{Name: "edit_file", Group: sdktools.GroupLocalWrite},
		{Name: "write_file", Group: sdktools.GroupLocalWrite},
		{Name: "create_directory", Group: sdktools.GroupLocalWrite},
		// MCP
		{Name: "search_graph", Group: sdktools.GroupLocalMCP, SourceCategory: sdktools.SourceCategoryMCP},
		{Name: "get_code_snippet", Group: sdktools.GroupLocalMCP, SourceCategory: sdktools.SourceCategoryMCP},
		{Name: "mcp_write", Group: sdktools.GroupRemoteMCP, SourceCategory: sdktools.SourceCategoryMCP},
		// A tool that forgot to declare its group — matches no grant.
		{Name: "untagged_tool"},
	}
}

// systemOnlyNames are the system-group tools in subagentToolSet that a
// regular (non-redelegating) subagent keeps: everything except the
// conductor-only set (which the redelegating path re-adds explicitly — and
// which now includes declare_step_complete: a child must never terminate
// steps of the parent task's plan).
var systemOnlyNames = []string{
	"finish", "store_fact", "search_facts", "read_step_output",
	"tool_result_read", "semantic_search", "read_skill_resource",
	"ask_user",
	// plain wait reaches every subagent (ADR-136)
	"wait",
}

func descriptorNames(descs []sdktools.ToolDescriptor) map[string]struct{} {
	out := make(map[string]struct{}, len(descs))
	for _, d := range descs {
		out[d.Name] = struct{}{}
	}
	return out
}

// assertPresent / assertAbsent are the membership-check helpers used by the
// resolveTaskTools tests.
func assertPresent(t *testing.T, names map[string]struct{}, want []string) {
	t.Helper()
	for _, n := range want {
		if _, ok := names[n]; !ok {
			t.Errorf("expected tool %q in toolset, got %v", n, names)
		}
	}
}

func assertAbsent(t *testing.T, names map[string]struct{}, unwanted []string) {
	t.Helper()
	for _, n := range unwanted {
		if _, ok := names[n]; ok {
			t.Errorf("tool %q must NOT be in toolset, got %v", n, names)
		}
	}
}

// TestResolveTaskTools_DefaultGrantsAll verifies nil (the default) grants the
// full toolset minus Conductor-only tools — including the delegation-settle
// waits, while plain `wait` reaches every subagent (ADR-136).
func TestResolveTaskTools_DefaultGrantsAll(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: nil})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	assertPresent(t, names, []string{"read_file", "web_search", "finish", "bash_exec", "edit_file", "search_graph", "mcp_write", "untagged_tool", "wait"})
	assertAbsent(t, names, []string{"delegate", "cancel_delegation", "declare_plan", "execute_plan", "reflect", "wait_for_one", "wait_for_all"})
}

// TestResolveTaskTools_AllStringMatchesDefault verifies the explicit "all"
// (and "") strings behave identically to nil.
func TestResolveTaskTools_AllStringMatchesDefault(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	def, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: nil})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	for _, v := range []string{"all", ""} {
		got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: v})
		if err != nil {
			t.Fatalf("tools=%q: unexpected error: %v", v, err)
		}
		if len(got) != len(def) {
			t.Errorf("tools=%q: got %d tools, want %d (same as nil)", v, len(got), len(def))
		}
	}
}

// TestResolveTaskTools_EmptyArrayRejected verifies an empty tools array fails
// the delegation instead of resolving to a system-only toolset. A degenerate
// grant that strips every working tool is a caller error; the deliberate
// system-only grant is expressed as ["system"].
func TestResolveTaskTools_EmptyArrayRejected(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	for _, v := range []any{[]any{}, []string{}} {
		_, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: v})
		if err == nil {
			t.Errorf("resolveTaskTools(%#v) = nil error, want empty-array rejection", v)
			continue
		}
		if !strings.Contains(err.Error(), "empty array") {
			t.Errorf("resolveTaskTools(%#v) = %q, want message containing %q", v, err.Error(), "empty array")
		}
	}
}

// TestResolveTaskTools_ExplicitGroupsExactGrant is acceptance criterion 1: a
// grant of ["local-read","execute"] yields EXACTLY system ∪ local_read ∪
// execute — no hidden additions (no MCP, no remote_read, no local_write, no
// untagged tools) and the conductor-only system tools stay stripped.
func TestResolveTaskTools_ExplicitGroupsExactGrant(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: []any{"local-read", "execute"}})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)

	want := append([]string{"read_file", "list_directory", "glob", "ripgrep", "bash_exec"}, systemOnlyNames...)
	assertPresent(t, names, want)

	// No hidden additions: everything else in the registry must be absent.
	unwanted := []string{
		// remote_read not granted
		"web_search", "web_fetch",
		// local_write not granted
		"edit_file", "write_file", "create_directory",
		// MCP never implicit
		"search_graph", "get_code_snippet", "mcp_write",
		// untagged tools match no grant
		"untagged_tool",
		// conductor-only system tools stay stripped
		"delegate", "cancel_delegation", "wait_for_one", "wait_for_all", "declare_plan", "execute_plan", "reflect",
	}
	assertAbsent(t, names, unwanted)

	if len(got) != len(want) {
		t.Errorf("exact grant violated: got %d tools (%v), want exactly %d", len(got), names, len(want))
	}
}

// TestResolveTaskTools_ProfileLocalReadExecute wires the fl1nt/agents profile
// pipeline into the resolver: an AGENT.md-style profile declaring
// `tools: local-read, execute` must produce the exact system ∪ local_read ∪
// execute toolset (acceptance criterion 1, profile entry point).
func TestResolveTaskTools_ProfileLocalReadExecute(t *testing.T) {
	profile := &agents.Agent{Metadata: agents.AgentMetadata{Tools: "local-read, execute"}}
	pref, err := profile.ToolPreferenceWithError()
	if err != nil {
		t.Fatalf("ToolPreference() error = %v, want nil", err)
	}
	tokens, ok := pref.([]string)
	if !ok {
		t.Fatalf("ToolPreference() = %#v, want []string of group tokens", pref)
	}
	asAny := make([]any, 0, len(tokens))
	for _, tok := range tokens {
		asAny = append(asAny, tok)
	}

	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: asAny})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	want := append([]string{"read_file", "list_directory", "glob", "ripgrep", "bash_exec"}, systemOnlyNames...)
	assertPresent(t, names, want)
	assertAbsent(t, names, []string{"web_search", "edit_file", "search_graph", "mcp_write", "untagged_tool", "delegate", "declare_plan", "wait_for_one", "wait_for_all"})
	if len(got) != len(want) {
		t.Errorf("profile grant must be exact: got %d tools, want %d", len(got), len(want))
	}
}

// TestResolveTaskTools_ReadOnlyExcludesMCP is acceptance criterion 2 (and the
// regression test for it): "read-only" = system ∪ local_read ∪ remote_read
// and NOTHING else — MCP tools must not sneak in via SourceCategory.
func TestResolveTaskTools_ReadOnlyExcludesMCP(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: "read-only"})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)

	want := append([]string{"read_file", "list_directory", "glob", "ripgrep", "web_search", "web_fetch"}, systemOnlyNames...)
	assertPresent(t, names, want)
	assertAbsent(t, names, []string{
		// MCP must NOT be part of the read-only preset.
		"search_graph", "get_code_snippet", "mcp_write",
		// Mutating groups excluded.
		"bash_exec", "edit_file", "write_file", "create_directory",
		// Untagged excluded.
		"untagged_tool",
		// Conductor-only excluded.
		"delegate", "declare_plan", "execute_plan", "reflect", "cancel_delegation", "wait_for_one", "wait_for_all",
	})
	if len(got) != len(want) {
		t.Errorf("read-only preset must be exact: got %d tools, want %d", len(got), len(want))
	}
}

// TestResolveTaskTools_UnderscoreTokensAccepted verifies the underscore
// spelling of group tokens (the sdktools ToolGroup values) is accepted and
// canonicalized, mirroring agents.NormalizeToolGroupToken.
func TestResolveTaskTools_UnderscoreTokensAccepted(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: []any{"local_read", "execute"}})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	assertPresent(t, names, []string{"read_file", "bash_exec", "finish"})
	assertAbsent(t, names, []string{"web_search", "edit_file", "search_graph"})
}

// TestResolveTaskTools_UnknownInputsFailClosed is acceptance criterion 4:
// unknown group tokens, unknown strings, and unrecognized types all fail with
// a comprehensible error instead of silently granting anything.
func TestResolveTaskTools_UnknownInputsFailClosed(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}

	tests := []struct {
		name       string
		tools      any
		wantMsg    string
		wantGroups bool
	}{
		{name: "unknown group in list", tools: []any{"local-read", "edit_file"}, wantMsg: `unknown tool group "edit_file"`, wantGroups: true},
		{name: "unknown bare string", tools: "edit_file", wantMsg: `unknown tools value "edit_file"`, wantGroups: true},
		{name: "non-string item", tools: []any{"local-read", 42}, wantMsg: "group names must be strings"},
		{name: "unexpected type", tools: 42, wantMsg: "unexpected tools type"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: tt.tools})
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if !strings.Contains(err.Error(), tt.wantMsg) {
				t.Errorf("error %q does not contain %q", err.Error(), tt.wantMsg)
			}
			// Unknown-group messages must teach the valid groups
			// (comprehensible, not bare rejections).
			if tt.wantGroups && !strings.Contains(err.Error(), "local-mcp") {
				t.Errorf("error %q should list valid groups", err.Error())
			}
		})
	}
}

// TestResolveTaskTools_ChatModeDisabledDropped verifies mode-disabled tools
// are dropped even when their group is granted (e.g. glob/ripgrep/
// semantic_search in CHAT / No-Project mode).
func TestResolveTaskTools_ChatModeDisabledDropped(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{
		toolRegistry:  newSubagentTestRegistry(subagentToolSet()),
		disabledTools: map[string]bool{ToolGlob: true, ToolRipgrep: true, ToolSemanticSearch: true},
	}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: []any{"local-read"}})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	assertAbsent(t, names, []string{ToolGlob, ToolRipgrep, ToolSemanticSearch})
	assertPresent(t, names, []string{"read_file", "list_directory", "finish"})
}

// TestToolsByGroups_DeduplicatesByName verifies duplicate descriptor names
// collapse to one entry (duplicates make LLM providers reject the request
// with HTTP 400 "Tool names must be unique.").
func TestToolsByGroups_DeduplicatesByName(t *testing.T) {
	l := &conductorLauncher{}
	all := []sdktools.ToolDescriptor{
		{Name: "read_file", Group: sdktools.GroupLocalRead},
		{Name: "read_file", Group: sdktools.GroupLocalRead},
		{Name: "finish", Group: sdktools.GroupSystem},
		{Name: "edit_file", Group: sdktools.GroupLocalWrite},
	}
	got := l.toolsByGroups(all, map[sdktools.ToolGroup]struct{}{
		sdktools.GroupLocalRead: {},
		sdktools.GroupSystem:    {},
	})
	if len(got) != 2 {
		t.Errorf("expected dedup to 2 tools, got %d", len(got))
	}
}

// mockSubagentTool is a minimal sdktools.Tool used only to populate a registry
// for conductor tool-resolution tests.
type mockSubagentTool struct {
	name  string
	group sdktools.ToolGroup
}

func (m *mockSubagentTool) Name() string                 { return m.name }
func (m *mockSubagentTool) Description() string          { return "mock" }
func (m *mockSubagentTool) InputSchema() json.RawMessage { return json.RawMessage(`{}`) }
func (m *mockSubagentTool) Execute(context.Context, json.RawMessage) (sdktools.ToolResult, error) {
	return sdktools.ToolResult{}, nil
}
func (m *mockSubagentTool) DefaultPolicy() sdktools.ToolPolicy { return sdktools.PolicyAlwaysAllow }
func (m *mockSubagentTool) IsUntrusted() bool                  { return false }
func (m *mockSubagentTool) Group() sdktools.ToolGroup          { return m.group }

// newSubagentTestRegistry builds a real *sdktools.ToolRegistry whose List()
// reflects the given descriptor set (name, group, and SourceCategory), so
// conductorLauncher.allToolDescriptors works without the full app wiring.
func newSubagentTestRegistry(descs []sdktools.ToolDescriptor) *sdktools.ToolRegistry {
	r := sdktools.NewToolRegistry()
	for _, d := range descs {
		source := "core"
		if d.SourceCategory == sdktools.SourceCategoryMCP {
			source = "mcp:test"
		}
		_ = r.RegisterWithSourceCategory(&mockSubagentTool{name: d.Name, group: d.Group}, source, d.SourceCategory)
	}
	return r
}

// TestResolveTaskTools_GoalToolsNeverGranted verifies the goal-loop actor
// tools (propose_goal, declare_verification) never reach
// a delegated subagent in ANY branch: they ride the always-granted system
// group, but they belong to the goal-loop Conductor and the independent
// verifier (whose toolset is built by verifierToolFilter from the raw
// registry list, not via resolveTaskTools). A subagent that could call
// declare_verification would forge the goal loop's
// state-machine inputs; outside goal mode the tools would be advertised yet
// always error ("no sink in context"). The explicit "system" grant cases pin
// that even asking for the system group by name does not widen the strip.
func TestResolveTaskTools_GoalToolsNeverGranted(t *testing.T) {
	goalTools := []string{"propose_goal", "declare_verification"}
	for _, tc := range []struct {
		name  string
		tools any
	}{
		{name: "nil default", tools: nil},
		{name: "all string", tools: "all"},
		{name: "empty string", tools: ""},
		{name: "read-only preset", tools: "read-only"},
		{name: "kebab system grant", tools: []any{"system"}},
		{name: "full grant", tools: []any{"execute", "local-read", "local-write", "remote-read", "remote-write", "local-mcp", "remote-mcp"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
			got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: tc.tools})
			if err != nil {
				t.Fatalf("resolveTaskTools: unexpected error: %v", err)
			}
			assertAbsent(t, descriptorNames(got), goalTools)
		})
	}
}

// TestSubagentCtxClearsGoalSinks verifies the defense-in-depth layer behind
// the goal-tool strip: subagentCtx clears the verification sink so that even
// a hand-written or future mis-tagged system tool cannot write the goal
// loop's verdict channel from inside a delegation. The
// verifier is unaffected — it runs via a direct RunConductor call with its
// own fresh sink (defaultGoalVerifier), never through subagentCtx.
func TestSubagentCtxClearsGoalSinks(t *testing.T) {
	ctx := tools.WithVerificationSink(context.Background(), &memVerificationSink{})

	ctx = subagentCtx(ctx)

	if tools.VerificationSinkFrom(ctx) != nil {
		t.Error("verification sink must be cleared in subagent contexts")
	}
}

// TestResolveTaskTools_GatedMCPServersExcluded pins the launcher-side source
// filter: subagent toolsets are built from the RAW registry list, so the
// task's gated-off MCP servers (manual without a mention / disabled) must be
// re-filtered here via the ctx-carried gated set — otherwise they would ride
// the default full grant straight back into every subagent.
func TestResolveTaskTools_GatedMCPServersExcluded(t *testing.T) {
	r := sdktools.NewToolRegistry()
	_ = r.RegisterWithSourceCategory(&mockSubagentTool{name: "auto_tool", group: sdktools.GroupRemoteMCP}, "auto-srv", sdktools.SourceCategoryMCP)
	_ = r.RegisterWithSourceCategory(&mockSubagentTool{name: "manual_tool", group: sdktools.GroupRemoteMCP}, "manual-srv", sdktools.SourceCategoryMCP)
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: r}}

	// Without a gated set (default config) both MCP tools are granted.
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: nil})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	assertPresent(t, names, []string{"auto_tool", "manual_tool"})

	// With manual-srv gated off, its tool disappears from every grant branch.
	ctx := tools.WithGatedMCPServers(context.Background(), map[string]bool{"manual-srv": true})
	for _, grant := range []any{nil, "all", "read-only", []any{"remote-mcp"}} {
		got, err := l.resolveTaskTools(ctx, tools.DelegationTask{Tools: grant})
		if err != nil {
			t.Fatalf("resolveTaskTools(%v): unexpected error: %v", grant, err)
		}
		names := descriptorNames(got)
		if _, ok := names["manual_tool"]; ok {
			t.Errorf("grant %v: gated-off manual_tool must not reach subagents, got %v", grant, names)
		}
		if _, ok := names["auto_tool"]; grant != "read-only" && !ok {
			t.Errorf("grant %v: auto MCP tool must stay available, got %v", grant, names)
		}
	}
}

// --- F2: delegated-subagent dispatch catalog ---

// TestDelegationCatalogFor_MatchesAdvertisedSet pins the catalog contract: a
// regular subagent's dispatch catalog is exactly its advertised descriptor
// set — the conductor-only and goal-loop names the descriptor strip removed
// stay undispatchable even though the shared session registry still registers
// them.
func TestDelegationCatalogFor_MatchesAdvertisedSet(t *testing.T) {
	taskTools := stripSubagentTools(subagentToolSet())
	catalog := delegationCatalogFor(context.Background(), taskTools)

	for _, d := range taskTools {
		if !catalog.Allows(d.Name) {
			t.Errorf("catalog must allow advertised tool %q", d.Name)
		}
	}
	// Plain wait is a system tool every subagent keeps; the delegation-settle
	// waits are conductor-only and stay undispatchable without a launcher.
	if !catalog.Allows("wait") {
		t.Error("catalog must allow the plain wait tool for a regular subagent")
	}
	for _, name := range []string{"delegate", "cancel_delegation", "wait_for_one", "wait_for_all", "declare_plan", "execute_plan", "declare_step_complete", "reflect", "propose_goal", "declare_verification"} {
		if catalog.Allows(name) {
			t.Errorf("catalog must not allow stripped conductor-only/goal tool %q", name)
		}
	}
}

// TestDelegationCatalogFor_RedelegatingLauncherExtendsCatalog pins the
// redelegation extension: the delegation launcher in the task context — the
// same signal that makes delegate/cancel_delegation functional at all, and
// the exact names the redeleg path re-adds to the advertised set — extends
// the dispatch catalog by delegate, cancel_delegation and the two
// delegation-settle waits (which read the child registry the redelegating
// context carries).
func TestDelegationCatalogFor_RedelegatingLauncherExtendsCatalog(t *testing.T) {
	taskTools := stripSubagentTools(subagentToolSet())
	ctx := tools.WithDelegationLauncher(context.Background(), &conductorLauncher{})
	catalog := delegationCatalogFor(ctx, taskTools)

	for _, name := range []string{"delegate", "cancel_delegation", "wait_for_one", "wait_for_all"} {
		if !catalog.Allows(name) {
			t.Errorf("a redelegating context must keep %s dispatchable", name)
		}
	}
	if catalog.Allows("declare_plan") || catalog.Allows("execute_plan") || catalog.Allows("reflect") {
		t.Error("the launcher extension must not re-admit the other conductor-only tools")
	}
}

// TestDelegationCatalogToolExec_NestedVerifierChildKeepsOwnGrant pins the
// verifier→child catalog handoff end to end (Issue: verifier-delegated
// children dispatched under the verifier's catalog). Two defects produce
// that outcome, and both are pinned here: (1) the label the verifier's
// decorator writes onto its own `delegate` tool call INHERITS downward
// through Launch into the child's tool-call contexts — subagentCtx must
// strip it at the boundary; (2) the child's executor runs through TWO
// decorators (buildSubAgentTask wraps the already catalog-wrapped verifier
// executor) — with plain context-overwrite semantics the second wrap would
// overwrite the child's catalog, so the decorator must be
// first-writer-wins. With either mechanism broken the child dispatches under
// the VERIFIER's grant in both directions: a narrowed child could fire
// verifier-only names (secret_probe), and a full-grant child would lose
// names the verifier's set lacks (read_only_probe). The chain below
// dispatches through a REAL registry, so the assertions exercise Gate 2c
// exactly as production does.
func TestDelegationCatalogToolExec_NestedVerifierChildKeepsOwnGrant(t *testing.T) {
	var logs bytes.Buffer
	reg := tools.NewToolRegistry()
	reg.SetLogger(slog.New(slog.NewJSONHandler(&logs, nil)))
	reg.RegisterWithSource(newCatalogGateProbeTool("read_only_probe"), "core")
	reg.RegisterWithSource(newCatalogGateProbeTool("secret_probe"), "core")

	// The verifier's grant: its own probe plus the secret name; the child's
	// grant: the read-only probe only.
	verifierCatalog := tools.CatalogFromDescriptors([]sdktools.ToolDescriptor{
		{Name: "secret_probe", Group: sdktools.GroupSystem},
	})
	childCatalog := tools.CatalogFromDescriptors([]sdktools.ToolDescriptor{
		{Name: "read_only_probe", Group: sdktools.GroupSystem},
	})
	verifierExec := &delegationCatalogToolExec{inner: reg, catalog: verifierCatalog}
	childExec := &delegationCatalogToolExec{inner: verifierExec, catalog: childCatalog}

	// The REAL launch lineage: the verifier's delegate call context carries
	// the verifier's catalog (its decorator labeled it), and runRegularBlocking
	// narrows it through subagentCtx — the boundary strip must remove the
	// inherited label so the child's decorator starts from an empty context.
	delegateCallCtx := tools.WithDelegationCatalog(context.Background(), verifierCatalog)
	childRunCtx := subagentCtx(delegateCallCtx)

	// Over-permissive direction (the finding): the child's call for a name
	// only the VERIFIER's catalog carries must be blocked by Gate 2c — the
	// inherited label must not survive the boundary, and the inner wrap must
	// not overwrite the child's own grant.
	res, err := childExec.Execute(childRunCtx, "secret_probe", nil)
	if err != nil {
		t.Fatalf("child Execute(secret_probe) returned a hard error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("child Execute(secret_probe) = %+v, want blocked under the child's catalog", res)
	}
	if !strings.Contains(res.Content, "not part of this delegated subagent's tool catalog") {
		t.Errorf("blocked content = %q, want the catalog refusal", res.Content)
	}

	// Over-restrictive direction: the child's own grant must still dispatch
	// even though the verifier's catalog lacks the name — the child's
	// delegation stays functional.
	res, err = childExec.Execute(childRunCtx, "read_only_probe", nil)
	if err != nil {
		t.Fatalf("child Execute(read_only_probe): %v", err)
	}
	if res.IsError {
		t.Fatalf("child Execute(read_only_probe) = %+v, want success under the child's own grant", res)
	}
	if !strings.Contains(res.Content, "read_only_probe executed") {
		t.Errorf("child content = %q, want the executed probe", res.Content)
	}

	// The verifier's OWN pass (a single decorator, no boundary strip) keeps
	// its catalog: the secret name dispatches for the verifier itself.
	res, err = verifierExec.Execute(context.Background(), "secret_probe", nil)
	if err != nil {
		t.Fatalf("verifier Execute(secret_probe): %v", err)
	}
	if res.IsError {
		t.Fatalf("verifier Execute(secret_probe) = %+v, want success under the verifier's catalog", res)
	}

	// Exactly one security WARN total: the child's blocked secret_probe call
	// (the two successful dispatches stay silent).
	if n := strings.Count(logs.String(), `"level":"WARN"`); n != 1 {
		t.Errorf("security WARN emissions = %d, want exactly 1 (the blocked child call): %s", n, logs.String())
	}
}

// newCatalogGateProbeTool builds a minimal GroupSystem + AlwaysAllow probe:
// Gate 3 bypasses every policy check for it, so only the delegation-catalog
// gate (Gate 2c) can stop a call outside the catalog under test.
func newCatalogGateProbeTool(name string) *catalogGateProbeTool {
	return &catalogGateProbeTool{BaseTool: &sdktools.BaseTool{
		ToolGroup:       sdktools.GroupSystem,
		ToolName:        name,
		ToolDescription: "catalog gate probe",
		Schema:          json.RawMessage(`{"type":"object","additionalProperties":false}`),
		Policy:          sdktools.PolicyAlwaysAllow,
	}}
}

type catalogGateProbeTool struct{ *sdktools.BaseTool }

func (t *catalogGateProbeTool) Execute(ctx context.Context, raw json.RawMessage) (sdktools.ToolResult, error) {
	return sdktools.ToolResult{Content: t.Name() + " executed"}, nil
}

// stubCatalogToolExec is a minimal agent.ToolExecutor capturing the context
// each call arrives with.
type stubCatalogToolExec struct{ lastCtx context.Context }

func (s *stubCatalogToolExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	s.lastCtx = ctx
	return sdktools.ToolResult{Content: "ok"}, nil
}
func (s *stubCatalogToolExec) GetToolSource(name string) string { return "core" }
func (s *stubCatalogToolExec) IsToolUntrusted(name string) bool { return false }
func (s *stubCatalogToolExec) CacheStrategy(ctx context.Context, name string, input json.RawMessage) sdktools.CacheMode {
	return sdktools.CacheModeDefault
}

// TestDelegationCatalogToolExec_InjectsCatalog pins the wiring primitive: the
// per-subagent tool-executor decorator labels every call context with the
// catalog, so ToolRegistry's Gate 2c can enforce it however the call is made
// (model tool_calls, batch sub-calls, hidden-name attempts).
func TestDelegationCatalogToolExec_InjectsCatalog(t *testing.T) {
	inner := &stubCatalogToolExec{}
	d := &delegationCatalogToolExec{
		inner:   inner,
		catalog: tools.CatalogFromDescriptors([]sdktools.ToolDescriptor{{Name: "read_file", Group: sdktools.GroupLocalRead}}),
	}
	if _, err := d.Execute(context.Background(), "read_file", nil); err != nil {
		t.Fatalf("decorated Execute: %v", err)
	}
	catalog, ok := tools.DelegationCatalogFromContext(inner.lastCtx)
	if !ok {
		t.Fatal("the decorator must inject the catalog into the call context")
	}
	if !catalog.Allows("read_file") || catalog.Allows("delegate") {
		t.Errorf("injected catalog = %+v, want exactly the descriptor set", catalog)
	}
}

// ----------------------------------------------------------------------------
// Verification-context grant clamp (goal-mode read-only mandate)
// ----------------------------------------------------------------------------

// TestResolveTaskTools_VerificationClamp pins the read-only mandate's silent
// half: in a verification context — the verifier's sink directly in context,
// or the launch-side verification-delegation mark (the marker that survives
// subagentCtx, which strips the sink itself) — the RESOLVED grant is clamped
// to the verification set whatever the task asked for: the mutating groups
// and the mutating builtins drop, reads/execute/system/MCP stay.
func TestResolveTaskTools_VerificationClamp(t *testing.T) {
	mutating := []string{"edit_file", "write_file", "create_directory"}

	sinkCtx := func() context.Context {
		return tools.WithVerificationSink(context.Background(), &memVerificationSink{})
	}
	markCtx := func() context.Context {
		return tools.WithVerificationDelegation(context.Background())
	}
	// The mark set by Launch survives the subagent context builders (the
	// sink does not) — the clamp must hold on that path too.
	markAfterSubagentCtx := func() context.Context {
		return subagentCtx(markCtx())
	}

	for _, ctxCase := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "verifier sink", ctx: sinkCtx()},
		{name: "verification-delegation mark", ctx: markCtx()},
		{name: "mark surviving subagentCtx", ctx: markAfterSubagentCtx()},
	} {
		for _, grantCase := range []struct {
			grant any
			kept  []string
		}{
			// The full/default grant clamps down to the whole verification
			// set: reads, remote reads, execute, system, MCP.
			{grant: nil, kept: []string{"read_file", "web_search", "finish", "bash_exec", "search_graph", "mcp_write", "wait"}},
			{grant: "all", kept: []string{"read_file", "web_search", "finish", "bash_exec", "search_graph", "mcp_write", "wait"}},
			// A write-carrying array keeps what the verification set allows
			// of it: execute + local-read + system, no remote/MCP (never
			// granted), and local-write dropped by the clamp.
			{grant: []any{"execute", "local-read", "local-write"}, kept: []string{"read_file", "bash_exec", "finish", "wait"}},
			// read-only is already below the verification set: unchanged.
			{grant: "read-only", kept: []string{"read_file", "web_search", "finish", "wait"}},
		} {
			t.Run(ctxCase.name+"/"+fmtGrantLabel(grantCase.grant), func(t *testing.T) {
				l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
				got, err := l.resolveTaskTools(ctxCase.ctx, tools.DelegationTask{Tools: grantCase.grant})
				if err != nil {
					t.Fatalf("resolveTaskTools: unexpected error: %v", err)
				}
				names := descriptorNames(got)
				assertAbsent(t, names, mutating)
				assertPresent(t, names, grantCase.kept)
			})
		}
	}
}

// fmtGrantLabel renders a grant value compactly for subtest names.
func fmtGrantLabel(grant any) string {
	switch v := grant.(type) {
	case nil:
		return "default"
	case string:
		if v == "" {
			return "empty"
		}
		return v
	case []any:
		parts := make([]string, 0, len(v))
		for _, item := range v {
			parts = append(parts, fmt.Sprint(item))
		}
		return "array-" + strings.Join(parts, "+")
	default:
		return fmt.Sprint(v)
	}
}

// TestResolveTaskTools_OrdinaryDelegationKeepsWriteGrant is the regression
// acceptance criterion: OUTSIDE a verification context (no sink, no mark —
// the plain Conductor's delegation) a write-group grant resolves exactly as
// it always did.
func TestResolveTaskTools_OrdinaryDelegationKeepsWriteGrant(t *testing.T) {
	l := &conductorLauncher{deps: conductorDeps{toolRegistry: newSubagentTestRegistry(subagentToolSet())}}
	got, err := l.resolveTaskTools(context.Background(), tools.DelegationTask{Tools: []any{"execute", "local-read", "local-write"}})
	if err != nil {
		t.Fatalf("resolveTaskTools: unexpected error: %v", err)
	}
	names := descriptorNames(got)
	assertPresent(t, names, []string{"edit_file", "write_file", "bash_exec", "read_file", "finish"})
}

// TestVerificationDelegationMarkSurvivesSubagentCtx pins the marker contract
// the clamp depends on: subagentCtx strips the verification SINK (a child
// must never declare a verdict into it) but must keep the verification
// delegation MARK — otherwise the read-only mandate would end with the first
// generation of the verifier's delegates.
func TestVerificationDelegationMarkSurvivesSubagentCtx(t *testing.T) {
	ctx := tools.WithVerificationDelegation(tools.WithVerificationSink(context.Background(), &memVerificationSink{}))

	ctx = subagentCtx(ctx)

	if tools.VerificationSinkFrom(ctx) != nil {
		t.Error("the verification sink must stay cleared in subagent contexts")
	}
	if !tools.VerificationDelegationFrom(ctx) {
		t.Error("the verification-delegation mark must survive subagentCtx (the read-only mandate is transitive)")
	}
	// The redelegating path keeps the mark too.
	rCtx := (&conductorLauncher{}).redelegTaskCtx(ctx, tools.NewDelegationRegistry())
	if !tools.VerificationDelegationFrom(rCtx) {
		t.Error("the verification-delegation mark must survive redelegTaskCtx (a verifier child re-delegating keeps the mandate)")
	}
}

// TestBuildSubAgentTask_VerificationClampBindsEffectiveGrant pins that the
// clamp binds the EFFECTIVE grant, not the task field: a Subagent Profile
// whose tool preference explicitly carries a write group overrides the task's
// tools field BEFORE resolveTaskTools runs, and the clamp still drops the
// write groups from what the profile widened to — the launch-side narrowing
// is defense in depth exactly for grants that never went through the
// delegate tool's fail-closed validation (profile-derived ones).
func TestBuildSubAgentTask_VerificationClampBindsEffectiveGrant(t *testing.T) {
	profile := testAgentProfile("body", agents.AgentMetadata{Name: "reviewer", Tools: "local-write,execute"})
	caller := &mockLLMCaller{responses: []*llm.ChatResponse{executorFinishResponse("done")}}
	l := modelOverrideLauncher(captureMetaContextFactory(nil), nil, caller, nil)

	// The mark rides the context exactly the way Launch threads it; the
	// task's own tools field is "read-only", the profile widens it to
	// local-write+execute, and the clamp cuts the write back out.
	ctx := tools.WithVerificationDelegation(modelOverrideProfileCtx("reviewer", profile))

	st, err := l.buildSubAgentTask(ctx, tools.DelegationTask{ID: "d1", Summary: "s", Task: "do work", Tools: "read-only", Agent: "reviewer"}, tools.NewDelegationRegistry(), &agent.NoopEvents{})
	if err != nil {
		t.Fatalf("buildSubAgentTask: %v", err)
	}
	// The profile's local-write+execute preference clamps to execute+system
	// (it never granted the read groups; the task's own "read-only" field
	// was overridden away by the preference).
	names := descriptorNames(st.TaskTools)
	assertAbsent(t, names, []string{"edit_file", "write_file", "create_directory"})
	assertPresent(t, names, []string{"bash_exec", "finish"})
}
