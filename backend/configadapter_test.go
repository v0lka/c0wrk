package backend

import (
	"bytes"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/mcpinput"
	coretools "github.com/v0lka/c0wrk/core/tools"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// TestAgentsMDSearchPaths verifies that agentsMDSearchPaths resolves the global
// and c0wrk-specific AGENTS.md paths relative to the user home directory in the
// documented priority order (global first, c0wrk second).
func TestAgentsMDSearchPaths(t *testing.T) {
	// os.UserHomeDir reads $HOME on Unix and %USERPROFILE% on Windows
	// (not %HOME%); override both to a temp dir for a deterministic result
	// on every platform Go supports.
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	got := agentsMDSearchPaths()
	want := []string{
		filepath.Join(tmpHome, ".agents", "AGENTS.md"),
		filepath.Join(tmpHome, ".c0wrk", ".agents", "AGENTS.md"),
	}
	if len(got) != len(want) {
		t.Fatalf("expected %d paths, got %d: %v", len(want), len(got), got)
	}
	for i, w := range want {
		if got[i] != w {
			t.Errorf("path[%d]: got %q, want %q", i, got[i], w)
		}
	}
}

// TestAgentsMDSearchPaths_NoHomeDir verifies that a failure to resolve the home
// directory yields nil (no search paths) rather than panicking.
func TestAgentsMDSearchPaths_NoHomeDir(t *testing.T) {
	// Unset HOME and USERPROFILE so os.UserHomeDir returns an error.
	t.Setenv("HOME", "")
	t.Setenv("USERPROFILE", "")

	got := agentsMDSearchPaths()
	if got != nil {
		t.Errorf("expected nil when home dir is unavailable, got %v", got)
	}
}

// modelProfilesTestCatalog returns the predefined catalog plus one custom profile
// ("test-profile") carrying fully-on variant values, for ToBuilderConfig
// mapping tests: the effective profile is resolved from the catalog, so test
// values live in a profile with cfg.ModelProfiles.ActiveProfile pointing at it.
func modelProfilesTestCatalog() []config.ModelProfile {
	customCfg := config.ModelProfileConfig{
		SystemPrompt: config.SystemPromptConfig{Lite: true, FewShot: true, ReasoningScaffold: true},
		Context: config.ModelProfilesContextConfig{
			Enabled:             true,
			Compaction:          config.ModelProfilesCompactionConfig{KeepLast: 6, BlockSize: 5, TriggerPercent: 80},
			ToolOutputKeepLastN: 2,
			OutputTokenReserve:  8192,
		},
	}
	custom, err := config.NewModelProfile("test-profile", "Test Profile", config.ModelProfileKindCustom, customCfg)
	if err != nil {
		panic(err)
	}
	return append(config.PredefinedModelProfiles(), custom)
}

// TestToBuilderConfig_ModelProfilesSystemPrompt verifies the config→builder mapping
// for the prompt-simplification variant: the active profile's
// SystemPrompt.{Lite, FewShot, ReasoningScaffold} all flow into
// BuilderModelProfilesSystemPromptConfig so a profile change takes effect on rebuild.
func TestToBuilderConfig_ModelProfilesSystemPrompt(t *testing.T) {
	cfg := &config.Config{}
	cfg.Experimental.Enabled = true
	cfg.ModelProfiles.Enabled = true
	cfg.ModelProfiles.ActiveProfile = "test-profile"

	bc := ToBuilderConfig(cfg, modelProfilesTestCatalog())

	if !bc.ModelProfiles.Enabled {
		t.Error("ModelProfiles.Enabled not mapped")
	}
	// Lite is the SystemPrompt variant master toggle (there is no separate
	// Enabled field in config/builder — see SystemPromptConfig). It must map
	// straight through so a profile change takes effect on rebuild.
	if !bc.ModelProfiles.SystemPrompt.Lite {
		t.Error("SystemPrompt.Lite not mapped")
	}
	if !bc.ModelProfiles.SystemPrompt.FewShot {
		t.Error("SystemPrompt.FewShot not mapped")
	}
	if !bc.ModelProfiles.SystemPrompt.ReasoningScaffold {
		t.Error("SystemPrompt.ReasoningScaffold not mapped")
	}

	// Master off — even with Lite true, Enabled carries the master gate only.
	cfg.ModelProfiles.Enabled = false
	bc = ToBuilderConfig(cfg, modelProfilesTestCatalog())
	if bc.ModelProfiles.Enabled {
		t.Error("master Enabled should be false")
	}
	// The variant sub-toggle still reflects the profile value (master gating is
	// applied at runtime, not stripped at the mapping layer).
	if !bc.ModelProfiles.SystemPrompt.Lite {
		t.Error("SystemPrompt.Lite should still map the profile value")
	}
}

// TestToBuilderConfig_ModelProfilesContext verifies the config→builder mapping for
// the context-management variant: the active profile's Context.{Enabled,
// Compaction, ToolOutputKeepLastN, OutputTokenReserve} all flow into
// BuilderModelProfilesContext so a profile change takes effect on rebuild.
func TestToBuilderConfig_ModelProfilesContext(t *testing.T) {
	cfg := &config.Config{}
	cfg.Experimental.Enabled = true
	cfg.ModelProfiles.Enabled = true
	cfg.ModelProfiles.ActiveProfile = "test-profile"

	bc := ToBuilderConfig(cfg, modelProfilesTestCatalog())

	if !bc.ModelProfiles.Context.Enabled {
		t.Error("Context.Enabled not mapped")
	}
	if bc.ModelProfiles.Context.Compaction.KeepLast != 6 {
		t.Errorf("Context.Compaction.KeepLast = %d, want 6", bc.ModelProfiles.Context.Compaction.KeepLast)
	}
	if bc.ModelProfiles.Context.Compaction.BlockSize != 5 {
		t.Errorf("Context.Compaction.BlockSize = %d, want 5", bc.ModelProfiles.Context.Compaction.BlockSize)
	}
	if bc.ModelProfiles.Context.Compaction.TriggerPercent != 80 {
		t.Errorf("Context.Compaction.TriggerPercent = %d, want 80", bc.ModelProfiles.Context.Compaction.TriggerPercent)
	}
	if bc.ModelProfiles.Context.ToolOutputKeepLastN != 2 {
		t.Errorf("Context.ToolOutputKeepLastN = %d, want 2", bc.ModelProfiles.Context.ToolOutputKeepLastN)
	}
	if bc.ModelProfiles.Context.OutputTokenReserve != 8192 {
		t.Errorf("Context.OutputTokenReserve = %d, want 8192", bc.ModelProfiles.Context.OutputTokenReserve)
	}

	// Master off — Enabled carries the master gate only; the variant values
	// still map through (gating is applied at runtime by
	// applyContextManagement, not stripped at the mapping layer).
	cfg.ModelProfiles.Enabled = false
	bc = ToBuilderConfig(cfg, modelProfilesTestCatalog())
	if bc.ModelProfiles.Enabled {
		t.Error("master Enabled should be false")
	}
	if !bc.ModelProfiles.Context.Enabled {
		t.Error("Context.Enabled should still map the profile value")
	}
}

// TestToBuilderConfig_ModelProfilesSamplingReasoningEffortDefault verifies the
// seeded reasoning-effort default (external-evidence review R3: the qwen
// vendor default xhigh measured 22,276 reasoning tokens / 21 min on a
// trivial SVG vs 3,715 tokens / 137 s with thinking off)
// end to end on the c0wrk side: a freshly defaulted config (active profile
// "generic") with the sampling variant enabled resolves to reasoning effort
// "medium" in the builder config. applyModelProfilesPresets (core) then seeds it as
// the builder-level default, and fl1nt/llm's qwen mapping sends the native
// reasoning_effort parameter per request.
func TestToBuilderConfig_ModelProfilesSamplingReasoningEffortDefault(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	cfg.Experimental.Enabled = true
	cfg.ModelProfiles.Enabled = true
	// Enable the sampling variant on a writable copy of the generic profile so
	// the variant is actually active (values are profile-owned now).
	catalog := config.PredefinedModelProfiles()
	for i := range catalog {
		if catalog[i].ID != config.ModelProfilesGenericProfileID {
			continue
		}
		variantCfg := catalog[i].Config
		variantCfg.Sampling.Enabled = true
		withSampling, err := config.NewModelProfile(catalog[i].ID, catalog[i].Name, catalog[i].Kind, variantCfg)
		if err != nil {
			t.Fatalf("NewModelProfile: %v", err)
		}
		catalog[i] = withSampling
		break
	}

	bc := ToBuilderConfig(cfg, catalog)

	if got := bc.ModelProfiles.Sampling.ReasoningEffort; got != "medium" {
		t.Errorf("fresh config with the sampling variant enabled resolves ReasoningEffort = %q, want the seeded default %q", got, "medium")
	}
}

// TestToBuilderConfig_ModelProfilesNotGatedByExperimental verifies Model Profiles
// is no longer gated by the experimental master switch: the stored
// ModelProfiles.Enabled flows through ToBuilderConfig verbatim regardless of
// whether experimental features are on — the master toggle alone decides.
func TestToBuilderConfig_ModelProfilesNotGatedByExperimental(t *testing.T) {
	cfg := &config.Config{}
	cfg.ModelProfiles.Enabled = true

	// Experimental off (zero value) → the stored Model Profiles master still flows through.
	if bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles()); !bc.ModelProfiles.Enabled {
		t.Error("experimental off must not clear ModelProfiles.Enabled")
	}

	// Experimental on → the stored Model Profiles master flows through too.
	cfg.Experimental.Enabled = true
	if bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles()); !bc.ModelProfiles.Enabled {
		t.Error("experimental on should preserve ModelProfiles.Enabled true")
	}

	// Master off → false regardless of the experimental gate.
	cfg.ModelProfiles.Enabled = false
	if bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles()); bc.ModelProfiles.Enabled {
		t.Error("master off must keep ModelProfiles.Enabled false")
	}
}

// TestToBuilderConfig_ModelProfilesWaitTools verifies the wait-tools knob flows
// through the config→builder mirror: an active custom profile with an explicit
// `wait_tools: false` reaches BuilderModelProfilesEssentialConfig.WaitTools as
// false (independent of the narrowing sub-toggle and of the master toggle —
// both gate application in the orchestrator, not the copied value), while the
// predefined catalog and an absent key resolve to true.
func TestToBuilderConfig_ModelProfilesWaitTools(t *testing.T) {
	noWait := config.ModelProfileConfig{EssentialTools: config.EssentialToolsConfig{WaitTools: modelProfilesBoolPtr(false)}}
	noWaitProfile, err := config.NewModelProfile("no-wait", "No Wait", config.ModelProfileKindCustom, noWait)
	if err != nil {
		t.Fatalf("NewModelProfile: %v", err)
	}
	legacy := config.ModelProfileConfig{EssentialTools: config.EssentialToolsConfig{Enabled: true}} // wait_tools absent
	legacyProfile, err := config.NewModelProfile("legacy", "Legacy", config.ModelProfileKindCustom, legacy)
	if err != nil {
		t.Fatalf("NewModelProfile: %v", err)
	}
	catalog := append(config.PredefinedModelProfiles(), noWaitProfile, legacyProfile)

	cases := []struct {
		name       string
		master     bool
		active     string
		wantWait   bool
		wantNarrow bool
	}{
		{"explicit false, master on, narrowing off", true, "no-wait", false, false},
		{"explicit false, master off", false, "no-wait", false, false},
		{"absent key → true, narrowing on", true, "legacy", true, true},
		{"predefined → true", true, "qwen3.8-27b", true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.ModelProfiles.Enabled = tc.master
			cfg.ModelProfiles.ActiveProfile = tc.active
			essential := ToBuilderConfig(cfg, catalog).ModelProfiles.EssentialTools
			if essential.WaitTools != tc.wantWait {
				t.Errorf("BuilderModelProfilesEssentialConfig.WaitTools = %v, want %v", essential.WaitTools, tc.wantWait)
			}
			if essential.Enabled != tc.wantNarrow {
				t.Errorf("BuilderModelProfilesEssentialConfig.Enabled = %v, want %v", essential.Enabled, tc.wantNarrow)
			}
		})
	}
}

// TestToBuilderConfig_ProviderOutputTokenReserve verifies the per-provider
// output_token_reserve plumbing (D4): provider-level values flow into
// BuilderProviderConfig.
func TestToBuilderConfig_ProviderOutputTokenReserve(t *testing.T) {
	cfg := &config.Config{}
	cfg.LLM.Anthropic = map[string]config.AnthropicConfig{"anthropic": {OutputTokenReserve: 12288}}
	cfg.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {
			BaseURL:            "http://localhost:1234/v1",
			Models:             []string{"qwen/qwen3-coder-30b"},
			OutputTokenReserve: 8192,
		},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	if got := bc.LLM.ProviderConfigs["anthropic"].OutputTokenReserve; got != 12288 {
		t.Errorf("anthropic OutputTokenReserve = %d, want 12288", got)
	}
	if got := bc.LLM.ProviderConfigs["lmstudio"].OutputTokenReserve; got != 8192 {
		t.Errorf("lmstudio OutputTokenReserve = %d, want 8192", got)
	}
	// Providers without an explicit reserve must map zero (inherit), not
	// accidentally inherit some other provider's value.
	cfg.LLM.OpenAICompatible["other"] = config.OpenAICompatibleConfig{Models: []string{"m"}}
	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if got := bc.LLM.ProviderConfigs["other"].OutputTokenReserve; got != 0 {
		t.Errorf("other OutputTokenReserve = %d, want 0 (inherit)", got)
	}
}

// TestToBuilderConfig_MCPTimeouts verifies the per-server MCP timeout /
// call_timeout duration strings are parsed into BuilderMCPServer, with empty
// and invalid values falling back to 0 (the fl1nt MCP gateway default) rather than
// erroring. The adapter deliberately does NOT log an invalid value — the
// production load path (normalizeMCPTimeouts → config.ResolveAndLoad) is its
// single surfacing point — so the test also pins that no WARN is emitted here,
// which would otherwise duplicate the load-path warning on every start.
func TestToBuilderConfig_MCPTimeouts(t *testing.T) {
	cfg := &config.Config{}
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"valid":   {Command: "cmd", Timeout: "30s", CallTimeout: "2m"},
		"empty":   {Command: "cmd"},
		"invalid": {Command: "cmd", Timeout: "abc", CallTimeout: "0s"},
	}

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, nil))
	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles(), log)

	valid := bc.MCP.Servers["valid"]
	if valid.Timeout != 30*time.Second {
		t.Errorf("valid Timeout = %v, want 30s", valid.Timeout)
	}
	if valid.CallTimeout != 2*time.Minute {
		t.Errorf("valid CallTimeout = %v, want 2m", valid.CallTimeout)
	}

	empty := bc.MCP.Servers["empty"]
	if empty.Timeout != 0 || empty.CallTimeout != 0 {
		t.Errorf("empty durations = (%v, %v), want (0, 0)", empty.Timeout, empty.CallTimeout)
	}

	invalid := bc.MCP.Servers["invalid"]
	if invalid.Timeout != 0 || invalid.CallTimeout != 0 {
		t.Errorf("invalid durations = (%v, %v), want (0, 0) fallback", invalid.Timeout, invalid.CallTimeout)
	}
	// The adapter must not log the invalid value: config.ResolveAndLoad owns
	// that WARN (via normalizeMCPTimeouts), so logging here would double it.
	if strings.Contains(buf.String(), "invalid MCP server duration") {
		t.Errorf("adapter must not log an invalid MCP duration (the load path owns that warning), got log %q", buf.String())
	}
}

// TestToBuilderConfig_MCPCapabilityModes verifies the per-context activation
// modes are carried verbatim from capabilities.mcp into BuilderMCPServer's
// ChatMode/CodeMode. The adapter deliberately does NOT normalize (folding the
// legacy key into capabilities and canonicalizing values is owned by the load
// pipeline's migrateLegacyMCPServerModes + normalizeCapabilities; the frontend
// rebuild paths start from that validated config), and core only skips a
// BOTH-contexts-disabled server when building the gateway config — every
// other value, including empty, behaves as "auto" there by construction. A
// name absent from the section maps to the zero CapabilityModes, and a
// residual legacy Mode (a programmatic config that bypassed the load
// pipeline) is ignored: the capabilities section is the only source read.
func TestToBuilderConfig_MCPCapabilityModes(t *testing.T) {
	cfg := &config.Config{}
	cfg.MCP.Servers = map[string]config.MCPServerConfig{
		"autoMode":     {Command: "cmd"},
		"manualMode":   {Command: "cmd"},
		"splitMode":    {Command: "cmd"},
		"disabledBoth": {Command: "cmd"},
		"absentCaps":   {Command: "cmd"},
		"legacyOnly":   {Command: "cmd", Mode: config.MCPServerModeManual},
	}
	cfg.Capabilities.MCP = map[string]config.CapabilityModes{
		"autoMode":     {ChatMode: config.MCPServerModeAuto, CodeMode: config.MCPServerModeAuto},
		"manualMode":   {ChatMode: config.MCPServerModeManual, CodeMode: config.MCPServerModeManual},
		"splitMode":    {ChatMode: config.MCPServerModeDisabled, CodeMode: config.MCPServerModeManual},
		"disabledBoth": {ChatMode: config.MCPServerModeDisabled, CodeMode: config.MCPServerModeDisabled},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	want := map[string]core.CapabilityModes{
		"autoMode":     {ChatMode: config.MCPServerModeAuto, CodeMode: config.MCPServerModeAuto},
		"manualMode":   {ChatMode: config.MCPServerModeManual, CodeMode: config.MCPServerModeManual},
		"splitMode":    {ChatMode: config.MCPServerModeDisabled, CodeMode: config.MCPServerModeManual},
		"disabledBoth": {ChatMode: config.MCPServerModeDisabled, CodeMode: config.MCPServerModeDisabled},
		"absentCaps":   {},
		"legacyOnly":   {},
	}
	for name, modes := range want {
		got, ok := bc.MCP.Servers[name]
		if !ok {
			t.Fatalf("server %q missing from BuilderConfig.MCP.Servers", name)
		}
		if got.ChatMode != modes.ChatMode || got.CodeMode != modes.CodeMode {
			t.Errorf("BuilderMCPServer(%q) = {%q, %q}, want {%q, %q} (verbatim carry)",
				name, got.ChatMode, got.CodeMode, modes.ChatMode, modes.CodeMode)
		}
	}
}

// TestToBuilderConfig_MCPPathExtensions verifies mcp.path_extensions is
// carried into BuilderMCPConfig.PathExtensions with a leading `~` expanded
// to the user's home directory, `${VAR}` references left verbatim for fl1nt's
// dial-time Env expansion, order preserved, an empty list mapping to nil (so
// core's zero-regression path holds), and the result never aliasing the
// config's slice.
func TestToBuilderConfig_MCPPathExtensions(t *testing.T) {
	tmpHome := t.TempDir()
	t.Setenv("HOME", tmpHome)
	t.Setenv("USERPROFILE", tmpHome)

	cfg := &config.Config{}
	cfg.MCP.PathExtensions = []string{
		"~/.nvm/versions/node/v20/bin",
		"/opt/tools/bin",
		"${NVM_DIR}/versions/node/v22/bin",
	}
	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	want := []string{
		filepath.Join(tmpHome, ".nvm", "versions", "node", "v20", "bin"),
		"/opt/tools/bin",
		"${NVM_DIR}/versions/node/v22/bin", // resolved by fl1nt at dial time, not here
	}
	if !slices.Equal(bc.MCP.PathExtensions, want) {
		t.Errorf("PathExtensions = %q, want %q", bc.MCP.PathExtensions, want)
	}
	// The builder list is a copy: mutating it must not leak into the config.
	bc.MCP.PathExtensions[1] = "/mutated"
	if cfg.MCP.PathExtensions[1] != "/opt/tools/bin" {
		t.Errorf("config list aliased the builder list: cfg entry = %q", cfg.MCP.PathExtensions[1])
	}

	cfg.MCP.PathExtensions = []string{}
	if got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).MCP.PathExtensions; got != nil {
		t.Errorf("empty list mapped to %q, want nil", got)
	}
	cfg.MCP.PathExtensions = nil
	if got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).MCP.PathExtensions; got != nil {
		t.Errorf("nil list mapped to %q, want nil", got)
	}
}

// TestToBuilderConfig_SkillAgentCapabilities verifies the config→builder
// mapping for capabilities.skills / capabilities.agents: entries are carried
// value-for-value into the core mirror type, and an absent section maps to
// nil (everything auto — zero regression).
func TestToBuilderConfig_SkillAgentCapabilities(t *testing.T) {
	cfg := &config.Config{}
	cfg.Capabilities.Skills = map[string]config.CapabilityModes{
		"study":  {ChatMode: config.MCPServerModeManual, CodeMode: config.MCPServerModeManual},
		"split":  {ChatMode: config.MCPServerModeDisabled, CodeMode: config.MCPServerModeManual},
		"absent": {},
	}
	cfg.Capabilities.Agents = map[string]config.CapabilityModes{
		"reviewer": {ChatMode: config.MCPServerModeAuto, CodeMode: config.MCPServerModeDisabled},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	if len(bc.Capabilities.Skills) != 3 {
		t.Fatalf("Capabilities.Skills = %v, want 3 entries carried verbatim", bc.Capabilities.Skills)
	}
	if got := bc.Capabilities.Skills["study"]; got != (core.CapabilityModes{ChatMode: "manual", CodeMode: "manual"}) {
		t.Errorf("Capabilities.Skills[study] = %v, want {manual, manual}", got)
	}
	if got := bc.Capabilities.Skills["split"]; got != (core.CapabilityModes{ChatMode: "disabled", CodeMode: "manual"}) {
		t.Errorf("Capabilities.Skills[split] = %v, want {disabled, manual}", got)
	}
	if got := bc.Capabilities.Agents["reviewer"]; got != (core.CapabilityModes{ChatMode: "auto", CodeMode: "disabled"}) {
		t.Errorf("Capabilities.Agents[reviewer] = %v, want {auto, disabled}", got)
	}

	empty := ToBuilderConfig(&config.Config{}, config.PredefinedModelProfiles())
	if empty.Capabilities.Skills != nil || empty.Capabilities.Agents != nil {
		t.Errorf("absent sections = (%v, %v), want nil (everything auto)", empty.Capabilities.Skills, empty.Capabilities.Agents)
	}
}

// TestToBuilderConfig_WebFetchTimeouts verifies the config→builder mapping for
// the web fetch timeout/retry knobs: the proxy-path timeout and the retry
// count flow into BuilderTimeoutsConfig so both reach the fl1nt web_fetch tool
// (each retry doubles the effective client timeout).
func TestToBuilderConfig_WebFetchTimeouts(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if got := bc.Timeouts.WebFetchTimeout; got != 30 {
		t.Errorf("WebFetchTimeout default = %d, want 30", got)
	}
	if got := bc.Timeouts.WebFetchProxyTimeout; got != 30 {
		t.Errorf("WebFetchProxyTimeout default = %d, want 30", got)
	}
	if got := bc.Timeouts.WebFetchRetries; got != 2 {
		t.Errorf("WebFetchRetries default = %d, want 2", got)
	}

	cfg.Timeouts.WebFetchProxyTimeout = 45
	cfg.Timeouts.WebFetchRetries = 3

	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if got := bc.Timeouts.WebFetchProxyTimeout; got != 45 {
		t.Errorf("WebFetchProxyTimeout = %d, want 45", got)
	}
	if got := bc.Timeouts.WebFetchRetries; got != 3 {
		t.Errorf("WebFetchRetries = %d, want 3", got)
	}
}

// TestToBuilderConfig_GlobLimitsAndToolCallTimeout verifies the config→builder
// mapping for the glob budgets and the tool-call ceiling: toolLimits
// globMaxEntries/globMaxResults and timeouts globTimeout/toolCallTimeout flow
// into BuilderToolLimitsConfig / BuilderTimeoutsConfig, from where core builds
// the glob tool's GlobLimits and threads the timeout to the executors.
func TestToBuilderConfig_GlobLimitsAndToolCallTimeout(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if got := bc.ToolLimits.GlobMaxEntries; got != 500000 {
		t.Errorf("GlobMaxEntries default = %d, want 500000", got)
	}
	if got := bc.ToolLimits.GlobMaxResults; got != 10000 {
		t.Errorf("GlobMaxResults default = %d, want 10000", got)
	}
	if got := bc.Timeouts.GlobTimeout; got != 30 {
		t.Errorf("GlobTimeout default = %d, want 30", got)
	}
	if got := bc.Timeouts.ToolCallTimeout; got != 300 {
		t.Errorf("ToolCallTimeout default = %d, want 300", got)
	}
	if bc.ToolLimits.GlobLimitsExplicit {
		t.Error("a fully-unset glob config must keep GlobLimitsExplicit=false (zero-struct→defaults fallback)")
	}

	ptr := func(v int) *int { return &v }
	cfg.ToolLimits.GlobMaxEntries = ptr(123)
	cfg.ToolLimits.GlobMaxResults = ptr(7)
	cfg.Timeouts.GlobTimeout = ptr(11)
	cfg.Timeouts.ToolCallTimeout = ptr(42)

	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if got := bc.ToolLimits.GlobMaxEntries; got != 123 {
		t.Errorf("GlobMaxEntries = %d, want 123", got)
	}
	if got := bc.ToolLimits.GlobMaxResults; got != 7 {
		t.Errorf("GlobMaxResults = %d, want 7", got)
	}
	if got := bc.Timeouts.GlobTimeout; got != 11 {
		t.Errorf("GlobTimeout = %d, want 11", got)
	}
	if got := bc.Timeouts.ToolCallTimeout; got != 42 {
		t.Errorf("ToolCallTimeout = %d, want 42", got)
	}
	if !bc.ToolLimits.GlobLimitsExplicit {
		t.Error("an explicitly customized glob config must set GlobLimitsExplicit=true")
	}

	// An explicit 0 must mean "disabled/no budget", NOT the default — the
	// documented contract that a plain int (which cannot tell absent from 0)
	// could not honor. *int + ApplyDefaults (nil = default) make it reachable.
	cfg.ToolLimits.GlobMaxEntries = ptr(0)
	cfg.ToolLimits.GlobMaxResults = ptr(0)
	cfg.Timeouts.GlobTimeout = ptr(0)
	cfg.Timeouts.ToolCallTimeout = ptr(0)

	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if bc.ToolLimits.GlobMaxEntries != 0 || bc.ToolLimits.GlobMaxResults != 0 {
		t.Errorf("explicit 0 glob budgets must reach the builder as 0, got entries=%d results=%d",
			bc.ToolLimits.GlobMaxEntries, bc.ToolLimits.GlobMaxResults)
	}
	if bc.Timeouts.GlobTimeout != 0 || bc.Timeouts.ToolCallTimeout != 0 {
		t.Errorf("explicit 0 timeouts must reach the builder as 0, got glob=%d toolCall=%d",
			bc.Timeouts.GlobTimeout, bc.Timeouts.ToolCallTimeout)
	}
	if !bc.ToolLimits.GlobLimitsExplicit {
		t.Error("an explicitly all-zero glob config must set GlobLimitsExplicit=true so the no-fallback constructor honors the zeros verbatim")
	}
}

// TestToBuilderConfig_ToolCallTimeoutExemptTools verifies the exempt tool-name
// set for the per-tool-call ceiling: an absent knob stays nil through
// ApplyDefaults AND the adapter (fl1nt/agent then applies its own built-in set at
// execution time — materializing the default here would persist it into
// config.yaml on the first save and freeze it against fl1nt/agent updates), an
// explicit list threads through verbatim, and an explicit empty list survives
// as "no exemptions" (a non-nil empty slice) instead of collapsing into the
// default. The threading is value-level: fl1nt/agent's alwaysExemptWaitTools keeps
// the wait tools exempt at execution time regardless of the threaded slice.
func TestToBuilderConfig_ToolCallTimeoutExemptTools(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	if cfg.Timeouts.ToolCallTimeoutExemptTools != nil {
		t.Errorf("ApplyDefaults materialized the exempt set (%v); the absent knob must stay nil so a config save never freezes today's default into config.yaml",
			cfg.Timeouts.ToolCallTimeoutExemptTools)
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if bc.Timeouts.ToolCallTimeoutExemptTools != nil {
		t.Errorf("absent knob must thread through as nil (fl1nt/agent resolves its built-in default at execution time), got %v",
			bc.Timeouts.ToolCallTimeoutExemptTools)
	}

	cfg.Timeouts.ToolCallTimeoutExemptTools = config.YAMLNilAwareList{"my_slow_mcp_tool", "ask_user"}
	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if want := []string{"my_slow_mcp_tool", "ask_user"}; !slices.Equal(bc.Timeouts.ToolCallTimeoutExemptTools, want) {
		t.Errorf("explicit exempt set = %v, want %v", bc.Timeouts.ToolCallTimeoutExemptTools, want)
	}

	cfg.Timeouts.ToolCallTimeoutExemptTools = config.YAMLNilAwareList{}
	bc = ToBuilderConfig(cfg, config.PredefinedModelProfiles())
	if bc.Timeouts.ToolCallTimeoutExemptTools == nil || len(bc.Timeouts.ToolCallTimeoutExemptTools) != 0 {
		t.Errorf("explicit empty exempt set = %#v, want a non-nil empty slice (\"no exemptions\")", bc.Timeouts.ToolCallTimeoutExemptTools)
	}
}

// TestE2SConfigExperimentalGate pins the fail-closed gate for the E2S
// execution mode: core's BuilderE2SConfig.Enabled is exactly the experimental
// master switch (there is no separate e2s toggle), while the numeric knobs
// pass through regardless so tuning survives the gate.
func TestE2SConfigExperimentalGate(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	cfg.E2S.MaxSteps = 42

	// Fail-closed: the experimental gate off disables E2S.
	cfg.Experimental.Enabled = false
	if ToBuilderConfig(cfg, config.PredefinedModelProfiles()).E2S.Enabled {
		t.Error("BuilderE2SConfig.Enabled must be false while the experimental gate is off")
	}

	// Gate on: E2S is available and the stored knobs pass through verbatim.
	cfg.Experimental.Enabled = true
	got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).E2S
	if !got.Enabled {
		t.Error("BuilderE2SConfig.Enabled must follow the experimental gate")
	}
	if got.MaxSteps != 42 {
		t.Errorf("BuilderE2SConfig.MaxSteps = %d, want 42 (values pass through)", got.MaxSteps)
	}
}

// TestToBuilderConfig_ServiceModelsExperimentalGate pins the fail-closed gate
// for the experimental llm.service_models section (ADR-131): with the gate off
// the adapter maps it to nil — every pin consumer (session router overrides,
// the judge/router/reflector overrides) resolves nothing and every one-shot
// call falls back to the session default — while the persisted section itself
// stays untouched, so flipping the switch back restores the pins at the next
// config rebuild.
func TestToBuilderConfig_ServiceModelsExperimentalGate(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	pins := map[string]string{
		config.ServiceModelJudge: "anthropic/claude-3-haiku",
		config.ServiceModelTitle: "openai/gpt-4o-mini",
	}
	cfg.LLM.ServiceModels = pins

	// Fail-closed: gate off (the zero value) → no overrides reach the builder.
	cfg.Experimental.Enabled = false
	if got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ServiceModels; got != nil {
		t.Errorf("BuilderLLMConfig.ServiceModels = %v, want nil while the experimental gate is off", got)
	}
	// The closed gate must not mutate the persisted section.
	if len(cfg.LLM.ServiceModels) != 2 {
		t.Errorf("persisted ServiceModels = %v, want the two entries intact", cfg.LLM.ServiceModels)
	}

	// Gate on: the entries flow through, CLONED — a builder-side mutation
	// must never alias the loaded config map.
	cfg.Experimental.Enabled = true
	got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).LLM.ServiceModels
	if len(got) != 2 || got[config.ServiceModelJudge] != "anthropic/claude-3-haiku" ||
		got[config.ServiceModelTitle] != "openai/gpt-4o-mini" {
		t.Errorf("BuilderLLMConfig.ServiceModels = %v, want both pins through the open gate", got)
	}
	got[config.ServiceModelJudge] = "mutated"
	if cfg.LLM.ServiceModels[config.ServiceModelJudge] != "anthropic/claude-3-haiku" {
		t.Errorf("builder config aliases the loaded map: persisted judge pin mutated to %q",
			cfg.LLM.ServiceModels[config.ServiceModelJudge])
	}
}

// TestServiceModelKeysInLockstep pins core's local spelling of the three
// service-model keys it wires (judge, router, reflector) against
// backend/config's canonical set: core cannot import config, so its constants
// are mirrors, and a typo on either side would silently drop the pin at
// resolution (core.ServiceModelOverrides.Lookup answers ok=false, the call
// falls back to the session model). ADR-131.
func TestServiceModelKeysInLockstep(t *testing.T) {
	for _, pair := range []struct {
		name string
		core string
		cfg  string
	}{
		{"judge", core.ServiceModelKeyJudge, config.ServiceModelJudge},
		{"router", core.ServiceModelKeyRouter, config.ServiceModelRouter},
		{"reflector", core.ServiceModelKeyReflector, config.ServiceModelReflector},
		{"answer_present", string(core.ServiceKindAnswerPresent), config.ServiceModelAnswerPresent},
	} {
		if pair.core != pair.cfg {
			t.Errorf("service-model key %s drifted: core %q != config %q — a pin under this key would silently fall back to the session model",
				pair.name, pair.core, pair.cfg)
		}
	}
}

// TestAnswerPresentationEnabled pins the compound gate (ADR-154 D6): the
// presenter generates only while experimental.enabled AND
// answer_presentation.enabled are BOTH on — the own flag defaults off, the
// experimental switch keeps the rollout quiet, and a nil config resolves
// off (fail-closed), mirroring the service-models gate resolution above.
func TestAnswerPresentationEnabled(t *testing.T) {
	for _, tc := range []struct {
		name         string
		experimental bool
		own          bool
		want         bool
	}{
		{"both on", true, true, true},
		{"own on, experimental off", false, true, false},
		{"own off, experimental on", true, false, false},
		{"both off", false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &config.Config{}
			cfg.Experimental.Enabled = tc.experimental
			cfg.AnswerPresentation.Enabled = tc.own
			if got := AnswerPresentationEnabled(cfg); got != tc.want {
				t.Errorf("AnswerPresentationEnabled() = %v, want %v", got, tc.want)
			}
		})
	}
	t.Run("nil config resolves off", func(t *testing.T) {
		if AnswerPresentationEnabled(nil) {
			t.Error("AnswerPresentationEnabled(nil) = true, want false")
		}
	})
}

// TestToBuilderConfig_E2SObservationBudget pins that the token-proportional
// observation-budget knobs reach the core layer: e2s.observation_budget_tokens
// and e2s.observation_fill_fraction pass through to BuilderE2SConfig (from
// where the orchestrator bridge copies them into e2s.Config next to the
// MaxObservationChars char fallback) — seeded defaults included.
func TestToBuilderConfig_E2SObservationBudget(t *testing.T) {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)

	got := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).E2S
	if got.ObservationBudgetTokens != 8192 {
		t.Errorf("default ObservationBudgetTokens = %d, want 8192", got.ObservationBudgetTokens)
	}
	if got.ObservationFillFraction != 0.4 {
		t.Errorf("default ObservationFillFraction = %v, want 0.4", got.ObservationFillFraction)
	}

	cfg.E2S.ObservationBudgetTokens = 4096
	cfg.E2S.ObservationFillFraction = 0.25
	cfg.E2S.ObservationTruncate = 1234
	got = ToBuilderConfig(cfg, config.PredefinedModelProfiles()).E2S
	if got.ObservationBudgetTokens != 4096 || got.ObservationFillFraction != 0.25 || got.MaxObservationChars != 1234 {
		t.Errorf("observation knobs must pass through verbatim: %+v", got)
	}
}

// The per-provider TLS pin (ADR-054) must reach the builder layer; the core
// dial paths read it from BuilderProviderConfig. Providers without a pin must
// map to the empty string (system verification), never to a neighbour's pin;
// empty typed sections contribute no implicit fixed entries.
func TestToBuilderConfig_ProviderTLSFingerprint(t *testing.T) {
	const openaiPin = "k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g="
	const anthropicPin = "Zm9vYmFyYmF6cXV1eDEyMzQ1Njc4OWFiY2RlZmdoaT0="

	cfg := &config.Config{}
	cfg.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"selfhosted": {
			BaseURL:        "https://llm.lan:8443/v1",
			Models:         []string{"qwen3"},
			TLSFingerprint: openaiPin,
		},
		"plain": {
			BaseURL: "http://127.0.0.1:1234/v1",
			Models:  []string{"llama"},
		},
	}
	cfg.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"gateway": {
			BaseURL:        "https://claude.lan:8443",
			Models:         []string{"claude-sonnet-4-20250514"},
			TLSFingerprint: anthropicPin,
		},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	want := map[string]string{
		"selfhosted": openaiPin,
		"gateway":    anthropicPin,
		"plain":      "",
	}
	for name, wantPin := range want {
		pc, ok := bc.LLM.ProviderConfigs[name]
		if !ok {
			t.Errorf("provider %q missing from BuilderConfig", name)
			continue
		}
		if pc.TLSFingerprint != wantPin {
			t.Errorf("ProviderConfigs[%q].TLSFingerprint = %q, want %q", name, pc.TLSFingerprint, wantPin)
		}
	}
	// Implicit fixed providers no longer exist: with the typed sections
	// empty, no anthropic/chatgpt entry may appear (and inherit a pin).
	for _, absent := range []string{"anthropic", "chatgpt"} {
		if pc, ok := bc.LLM.ProviderConfigs[absent]; ok {
			t.Errorf("ProviderConfigs[%q] = %+v, want absent (no implicit fixed providers)", absent, pc)
		}
	}
}

// TestToBuilderConfig_SilentModeEnumPin pins the silent-mode mode vocabulary
// shared by backend/config and core. The mode strings travel verbatim through
// ToBuilderConfig into core's silent-mode posture (BuilderSilentModeConfig →
// tools.SilentModeState), where core interprets them against its own constants
// (the silentToolTerminal switch and the AskUserDisabled predicates). core
// cannot import backend/config, so this package is the only layer that sees
// BOTH dictionaries: a config-side rename that core does not follow would make
// every tool_confirm mode silently fall back to the judge default and keep
// ask_user registered in unattended runs — a security-posture regression no
// core-side test can catch (core tests spell core's literals, config tests
// spell config's).
func TestToBuilderConfig_SilentModeEnumPin(t *testing.T) {
	// Direct dictionary comparison: the config enum constants must equal the
	// core vocabulary constants the registry interprets them with.
	if config.SilentToolConfirmJudge != coretools.SilentToolConfirmJudge ||
		config.SilentToolConfirmAllow != coretools.SilentToolConfirmAllow ||
		config.SilentToolConfirmDeny != coretools.SilentToolConfirmDeny {
		t.Fatalf(
			"silent-mode tool_confirm enum desynchronized: config(judge=%q, allow=%q, deny=%q) vs core(judge=%q, allow=%q, deny=%q) — rename both sides together",
			config.SilentToolConfirmJudge, config.SilentToolConfirmAllow, config.SilentToolConfirmDeny,
			coretools.SilentToolConfirmJudge, coretools.SilentToolConfirmAllow, coretools.SilentToolConfirmDeny,
		)
	}
	if config.SilentAskUserDisable != coretools.SilentAskUserDisable {
		t.Fatalf(
			"silent-mode ask_user enum desynchronized: config=%q vs core=%q — rename both sides together",
			config.SilentAskUserDisable, coretools.SilentAskUserDisable,
		)
	}
	if config.SilentUserConfirmConfirm != coretools.SilentUserConfirmConfirm ||
		config.SilentUserConfirmDeny != coretools.SilentUserConfirmDeny ||
		config.SilentUserConfirmEscalate != coretools.SilentUserConfirmEscalate {
		t.Fatalf(
			"silent-mode user_confirm enum desynchronized: config(confirm=%q, deny=%q, escalate=%q) vs core(confirm=%q, deny=%q, escalate=%q) — rename both sides together",
			config.SilentUserConfirmConfirm, config.SilentUserConfirmDeny, config.SilentUserConfirmEscalate,
			coretools.SilentUserConfirmConfirm, coretools.SilentUserConfirmDeny, coretools.SilentUserConfirmEscalate,
		)
	}
	// Same pin for the unified autonomy-mode vocabulary: config re-declares
	// core's constants (core never imports backend/config), so a one-sided
	// rename would silently strand the posture on the loader's fail-safe
	// "standard".
	if config.AutonomyModeStandard != core.AutonomyModeStandard ||
		config.AutonomyModeAssisted != core.AutonomyModeAssisted ||
		config.AutonomyModeSilent != core.AutonomyModeSilent {
		t.Fatalf(
			"autonomy-mode enum desynchronized: config(standard=%q, assisted=%q, silent=%q) vs core(standard=%q, assisted=%q, silent=%q) — rename both sides together",
			config.AutonomyModeStandard, config.AutonomyModeAssisted, config.AutonomyModeSilent,
			core.AutonomyModeStandard, core.AutonomyModeAssisted, core.AutonomyModeSilent,
		)
	}

	// Through the real adapter: the config enums must flow into the builder
	// posture verbatim (core/builder.go copies these strings unchanged into
	// tools.SilentModeState, which core interprets with its constants).
	cfg := &config.Config{}
	cfg.Security.AutonomyMode = config.AutonomyModeSilent
	cfg.Security.SilentMode = config.SilentModeConfig{
		ToolConfirm: config.SilentSubPolicyConfig{Mode: config.SilentToolConfirmDeny},
		UserConfirm: config.SilentSubPolicyConfig{Mode: config.SilentUserConfirmEscalate},
		StepLimit:   config.SilentSubPolicyConfig{Mode: config.SilentStepLimitStop},
		AskUser:     config.SilentSubPolicyConfig{Mode: config.SilentAskUserDisable},
	}
	builderSecurity := ToBuilderConfig(cfg, config.PredefinedModelProfiles()).Security
	posture := builderSecurity.SilentMode
	if posture.ToolConfirm != coretools.SilentToolConfirmDeny || posture.UserConfirm != coretools.SilentUserConfirmEscalate || posture.AskUser != coretools.SilentAskUserDisable {
		t.Fatalf("ToBuilderConfig must pass the silent-mode modes through verbatim, got %+v", posture)
	}
	if builderSecurity.AutonomyMode != config.AutonomyModeSilent {
		t.Fatalf("ToBuilderConfig must carry autonomy_mode verbatim, got %q", builderSecurity.AutonomyMode)
	}

	// Behaviorally: both ask_user predicates (the registration config and its
	// builder mirror) must recognize the config enum value the adapter
	// forwards — a drifted "disable" spelling would leave ask_user live in
	// unattended runs.
	if !(coretools.BuiltinToolsConfig{
		AutonomyMode: coretools.AutonomyModeSilent,
		SilentMode:   coretools.SilentModeState{AskUser: config.SilentAskUserDisable},
	}).AskUserDisabled() {
		t.Error("tools.BuiltinToolsConfig.AskUserDisabled must recognize the silent autonomy mode plus config.SilentAskUserDisable")
	}
	if !builderSecurity.AskUserDisabled() {
		t.Error("core.BuilderSecurityConfig.AskUserDisabled must recognize the silent autonomy mode plus config.SilentAskUserDisable")
	}
	if builderSecurity.SilentModeEnabled() != true || builderSecurity.SmartApproveEnabled() != true {
		t.Error("the silent autonomy mode must derive SilentModeEnabled and SmartApproveEnabled")
	}
	// The assisted mode derives only Smart Approve; standard derives neither.
	assistCfg := &config.Config{}
	assistCfg.Security.AutonomyMode = config.AutonomyModeAssisted
	assistSecurity := ToBuilderConfig(assistCfg, config.PredefinedModelProfiles()).Security
	if assistSecurity.SmartApproveEnabled() != true || assistSecurity.SilentModeEnabled() != false {
		t.Error("the assisted autonomy mode must derive SmartApproveEnabled only")
	}
	stdCfg := &config.Config{}
	stdCfg.Security.AutonomyMode = config.AutonomyModeStandard
	stdSecurity := ToBuilderConfig(stdCfg, config.PredefinedModelProfiles()).Security
	if stdSecurity.SmartApproveEnabled() || stdSecurity.SilentModeEnabled() {
		t.Error("the standard autonomy mode must derive neither flag")
	}
}

// TestToBuilderConfig_ShellExecOverride verifies the config→builder mapping of
// the shell_exec launch-shape override: an active entry maps to a validated
// fl1nt/tools ShellInvocation with the declared kind, an inactive entry maps to nil
// (built-in default), and a programmatic config that bypassed the load
// pipeline's fail-soft normalization degrades to nil instead of erroring.
func TestToBuilderConfig_ShellExecOverride(t *testing.T) {
	cfg := &config.Config{}
	cfg.ShellExec.BashExec = config.ShellExecToolConfig{
		Command: []string{"/opt/homebrew/bin/zsh", "-c", config.ShellCommandPlaceholder},
		Shell:   config.ShellKindZsh,
	}
	cfg.ShellExec.PoshExec = config.ShellExecToolConfig{
		Command: []string{"pwsh.exe", "-NoProfile", "-Command", config.ShellCommandPlaceholder},
		Shell:   config.ShellKindPwsh,
	}

	bc := ToBuilderConfig(cfg, nil)

	if bc.ShellExec.BashExec == nil {
		t.Fatal("bash_exec override not mapped")
	}
	if bc.ShellExec.BashExec.Binary != "/opt/homebrew/bin/zsh" || bc.ShellExec.BashExec.Kind != sdktools.ShellKindZsh {
		t.Errorf("bash invocation = %+v", bc.ShellExec.BashExec)
	}
	if bc.ShellExec.PoshExec == nil || bc.ShellExec.PoshExec.Kind != sdktools.ShellKindPwsh {
		t.Errorf("posh invocation not mapped correctly: %+v", bc.ShellExec.PoshExec)
	}

	// Inactive entries map to nil.
	empty := ToBuilderConfig(&config.Config{}, nil)
	if empty.ShellExec.BashExec != nil || empty.ShellExec.PoshExec != nil {
		t.Errorf("inactive overrides must map to nil, got %+v", empty.ShellExec)
	}

	// A config that bypassed load normalization (invalid kind) degrades to
	// nil — the conversion never errors the whole build.
	broken := &config.Config{}
	broken.ShellExec.BashExec = config.ShellExecToolConfig{
		Command: []string{"/usr/bin/fish", "-c", config.ShellCommandPlaceholder},
		Shell:   "fish",
	}
	bc = ToBuilderConfig(broken, nil)
	if bc.ShellExec.BashExec != nil {
		t.Errorf("an invalid override must degrade to nil, got %+v", bc.ShellExec.BashExec)
	}
}

// TestActiveModelProfile_UnownedStoredIDSoftFallback verifies the
// metrics-identity path tracks the value path: a stored id no catalog entry
// owns — a retired predefined spelling (the catalog carries no legacy alias
// table) or any other unknown id — soft-falls back to the generic profile,
// never to a fabricated or empty identity, while a custom profile that owns
// the id keeps it (see TestResolveModelProfilesConfig_UnownedIDSoftFallback
// for the value path).
func TestActiveModelProfile_UnownedStoredIDSoftFallback(t *testing.T) {
	catalog := config.PredefinedModelProfiles()

	p := activeModelProfile(config.ModelProfilesPersistConfig{ActiveProfile: "retired-profile-id"}, catalog)
	if p.ID != config.ModelProfilesGenericProfileID || p.Kind != config.ModelProfileKindPredefined {
		t.Errorf("unowned id resolved to %q (%s), want the predefined generic entry", p.ID, p.Kind)
	}

	customCfg := config.ModelProfileConfig{}
	custom, err := config.NewModelProfile("retired-profile-id", "Retired", config.ModelProfileKindCustom, customCfg)
	if err != nil {
		t.Fatalf("NewModelProfile: %v", err)
	}
	p = activeModelProfile(
		config.ModelProfilesPersistConfig{ActiveProfile: "retired-profile-id"},
		append(config.PredefinedModelProfiles(), custom))
	if p.ID != "retired-profile-id" || p.Kind != config.ModelProfileKindCustom {
		t.Errorf("unowned id resolved to %q (%s), want the custom profile that owns the id", p.ID, p.Kind)
	}
}

// TestToBuilderConfig_E2SToolsMapping verifies the config→builder mapping for
// the E2S tool-catalog narrowing: preset, allow, and deny flow into
// BuilderE2SToolsConfig so the orchestrator's filter sees the operator's
// e2s.tools section (core never imports backend/config — the field-by-field
// copy in ToBuilderConfig IS the seam).
func TestToBuilderConfig_E2SToolsMapping(t *testing.T) {
	cfg := &config.Config{}
	cfg.E2S.Tools.Preset = config.E2SToolsPresetAll
	cfg.E2S.Tools.Allow = []string{"semantic_search", "read_skill_resource"}
	cfg.E2S.Tools.Deny = []string{"web_search"}

	bc := ToBuilderConfig(cfg, nil)

	if bc.E2S.Tools.Preset != config.E2SToolsPresetAll {
		t.Errorf("E2S.Tools.Preset = %q, want %q", bc.E2S.Tools.Preset, config.E2SToolsPresetAll)
	}
	if len(bc.E2S.Tools.Allow) != 2 || bc.E2S.Tools.Allow[0] != "semantic_search" {
		t.Errorf("E2S.Tools.Allow = %v, want [semantic_search read_skill_resource]", bc.E2S.Tools.Allow)
	}
	if len(bc.E2S.Tools.Deny) != 1 || bc.E2S.Tools.Deny[0] != "web_search" {
		t.Errorf("E2S.Tools.Deny = %v, want [web_search]", bc.E2S.Tools.Deny)
	}
}

// TestToBuilderConfig_MRTR pins the mcp.mrtr mapping: the master switch
// resolves the nil-as-true default polarity, and the max_round_trips knob
// resolves through the shared core/mcpinput figures — both layers must
// agree by construction (shared constants, never duplicated figures; see
// specs/decisions/151-mrtr-elicitation-hitl.md). input_timeout is NOT
// mapped: the desktop host bridge resolves it once at startup (ADR-151
// decision 3), so a set value in the config is valid but builder-invisible.
func TestToBuilderConfig_MRTR(t *testing.T) {
	// Absent section: enabled (the default posture), resolver defaults.
	cfg := &config.Config{}
	got := ToBuilderConfig(cfg, nil, nil)
	if !got.MCP.MRTR.Enabled {
		t.Error("MCP.MRTR.Enabled = false for an absent section, want true (the default posture)")
	}
	if got.MCP.MRTR.MaxRoundTrips != mcpinput.DefaultMaxRoundTrips {
		t.Errorf("MCP.MRTR.MaxRoundTrips = %d, want %d", got.MCP.MRTR.MaxRoundTrips, mcpinput.DefaultMaxRoundTrips)
	}

	// Explicit values travel through the resolvers.
	disabled := false
	cfg = &config.Config{MCP: config.MCPConfig{MRTR: config.MRTRConfig{
		Enabled:       &disabled,
		InputTimeout:  "90s",
		MaxRoundTrips: 5,
	}}}
	got = ToBuilderConfig(cfg, nil, nil)
	if got.MCP.MRTR.Enabled {
		t.Error("MCP.MRTR.Enabled = true for an explicit false, want false")
	}
	if got.MCP.MRTR.MaxRoundTrips != 5 {
		t.Errorf("MCP.MRTR.MaxRoundTrips = %d, want 5", got.MCP.MRTR.MaxRoundTrips)
	}
}

// TestToBuilderConfig_Tasks pins the mcp.tasks mapping: the master switch
// resolves the nil-as-true default polarity, and the timeout resolves
// through the shared core/mcpinput figures — both layers must agree by
// construction (shared constants, never duplicated figures; see
// specs/decisions/152-mcp-tasks.md).
func TestToBuilderConfig_Tasks(t *testing.T) {
	// Absent section: enabled (the default posture), resolver default.
	cfg := &config.Config{}
	got := ToBuilderConfig(cfg, nil, nil)
	if !got.MCP.Tasks.Enabled {
		t.Error("MCP.Tasks.Enabled = false for an absent section, want true (the default posture)")
	}
	if got.MCP.Tasks.Timeout != mcpinput.DefaultTaskTimeout {
		t.Errorf("MCP.Tasks.Timeout = %v, want the %v default", got.MCP.Tasks.Timeout, mcpinput.DefaultTaskTimeout)
	}

	// Explicit values travel through the resolver; an invalid one resolves
	// to the default (the safety net for hand-built configs).
	disabled := false
	cfg = &config.Config{MCP: config.MCPConfig{Tasks: config.TasksConfig{
		Enabled: &disabled,
		Timeout: "2h",
	}}}
	got = ToBuilderConfig(cfg, nil, nil)
	if got.MCP.Tasks.Enabled {
		t.Error("MCP.Tasks.Enabled = true for an explicit false, want false")
	}
	if got.MCP.Tasks.Timeout != 2*time.Hour {
		t.Errorf("MCP.Tasks.Timeout = %v, want 2h", got.MCP.Tasks.Timeout)
	}

	cfg = &config.Config{MCP: config.MCPConfig{Tasks: config.TasksConfig{Timeout: "bogus"}}}
	got = ToBuilderConfig(cfg, nil, nil)
	if got.MCP.Tasks.Timeout != mcpinput.DefaultTaskTimeout {
		t.Errorf("MCP.Tasks.Timeout = %v for an unparseable value, want the %v default", got.MCP.Tasks.Timeout, mcpinput.DefaultTaskTimeout)
	}
}

// The per-provider proxy override (ADR-180) must reach the builder layer
// RAW — ${VAR} expansion happens at consumption, when the builder compiles
// the per-provider proxy client. Providers without an override map to ""
// (the global proxy posture), never to a neighbour's URL; every family that
// carries proxy_url (ADR-180) is enumerated.
func TestToBuilderConfig_ProviderProxyURL(t *testing.T) {
	cfg := &config.Config{}
	cfg.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"selfhosted": {
			BaseURL:  "https://llm.lan:8443/v1",
			Models:   []string{"qwen3"},
			ProxyURL: "${C0WRK_TEST_PROVIDER_PROXY}",
		},
		"plain": {
			BaseURL: "http://127.0.0.1:1234/v1",
			Models:  []string{"llama"},
		},
	}
	cfg.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"gateway": {
			BaseURL:  "https://claude.lan:8443",
			Models:   []string{"claude-sonnet-4-20250514"},
			ProxyURL: "socks5://gate.lan:1080",
		},
	}
	cfg.LLM.Kimi = map[string]config.KimiConfig{
		"kimi-main": {ProxyURL: "http://kimi-proxy.lan:3128"},
	}

	bc := ToBuilderConfig(cfg, config.PredefinedModelProfiles())

	want := map[string]string{
		"selfhosted": "${C0WRK_TEST_PROVIDER_PROXY}", // raw — expansion is the builder's job
		"gateway":    "socks5://gate.lan:1080",
		"kimi-main":  "http://kimi-proxy.lan:3128",
		"plain":      "",
	}
	for name, wantURL := range want {
		pc, ok := bc.LLM.ProviderConfigs[name]
		if !ok {
			t.Errorf("provider %q missing from BuilderConfig", name)
			continue
		}
		if pc.ProxyURL != wantURL {
			t.Errorf("ProviderConfigs[%q].ProxyURL = %q, want %q", name, pc.ProxyURL, wantURL)
		}
	}
}
