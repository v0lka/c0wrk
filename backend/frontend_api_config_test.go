package backend

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmtls"
	"github.com/v0lka/fl1nt/proxy"
	"github.com/v0lka/fl1nt/skills"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins/websearch"
	_ "modernc.org/sqlite"
)

// mockBuilder records calls to appBuilder methods for test assertions.
type mockBuilder struct {
	mu                        sync.Mutex
	rebuildJudgeCalls         int
	rebuildRouterCalls        int
	updateModelOverridesCalls int
	rebuildProxyCalls         int
	updateSearchToolCalls     int
	updateSecPolicyCalls      int
	updateCapabilitiesCalls   int
	updateShellBlocklistCalls int
	reconfigureMCPCalls       int
	listProviderModelsCalls   int
	setMCPWorkDirCalls        int
	optimizePromptCalls       int
	getBaseSkillDirsCalls     int
	generateCommitMsgCalls    int
	getBaseAgentDirsCalls     int

	// subscriptionSeam captures the most recent SetSubscriptionTokenSource
	// argument, and subscriptionSeamSets how many times it was pushed, so
	// tests can assert the builder-level default follows the live ChatGPT
	// auth state (live manager when signed in, zero value when signed out).
	subscriptionSeam     core.BuilderSubscriptionAuthConfig
	subscriptionSeamSets int

	// updateSecPolicyLastCfg captures the most recent BuilderConfig passed to
	// UpdateSecurityPolicies so tests can assert the runtime push forwards the
	// intended security state (e.g. silent mode) to the live registries.
	updateSecPolicyLastCfg *core.BuilderConfig

	// updateCapabilitiesLastCfg captures the most recent BuilderConfig passed
	// to UpdateCapabilities so tests can assert the runtime push carries the
	// just-saved capability modes to the live builder.
	updateCapabilitiesLastCfg *core.BuilderConfig

	// setVectorSearchEnabledCalls records the enabled flags passed to
	// SetVectorSearchEnabled (UpdateIndexingSettings transitions), in call
	// order (guarded by m.mu).
	setVectorSearchEnabledCalls []bool

	// Configurable return values for methods that have them.
	rebuildRouterErr        error
	rebuildProxyErr         error
	reconfigureMCPErr       error
	updateShellBlocklistErr error
	listProviderModelsRes   core.ProviderModelsListing
	listProviderModelsErr   error
	// listProviderModelsLastProvider / LastCfg capture the most recent
	// ListProviderModels arguments so tests can assert draft-credential merges.
	listProviderModelsLastProvider string
	listProviderModelsLastCfg      *core.BuilderConfig
	optimizePromptRes              *core.OptimizePromptResult
	optimizePromptErr              error
	generateCommitMsgRes           string
	generateCommitMsgErr           error
	generateCommitMsgDiff          string

	// rebuildProxyHook, when non-nil, runs inside RebuildProxy. Tests use it
	// to hold the propagation phase open and assert that readers/writers are
	// not convoyed behind it. It must not call back into mockBuilder methods
	// that take m.mu.
	rebuildProxyHook func(*core.BuilderConfig)

	// rebuildProxyCtx records the context handed to the most recent
	// RebuildProxy call, so tests can assert the propagation phase is
	// bounded (guarded by m.mu).
	rebuildProxyCtx context.Context

	// reconfigureMCPHook, when non-nil, runs inside ReconfigureMCP after the
	// call is recorded. Tests use it to hold the propagation phase open and
	// assert that readers are not convoyed behind it. It must not call back
	// into mockBuilder methods that take m.mu.
	reconfigureMCPHook func()

	// reconfigureMCPCtx records the context handed to the most recent
	// ReconfigureMCP call, so tests can assert the propagation phase is
	// bounded (guarded by m.mu).
	reconfigureMCPCtx context.Context

	// rebuildRouterHook, when non-nil, runs inside RebuildRouter while the
	// call is being recorded. Tests use it to block the rebuild phase (e.g.
	// to assert readers are not convoyed behind it) or to observe ordering.
	// It must not call back into mockBuilder methods that take m.mu.
	rebuildRouterHook func(*core.BuilderConfig)

	// rebuildRouterCfgs records the default model of each config passed to
	// RebuildRouter, in call order (guarded by m.mu).
	rebuildRouterCfgs []string

	getSkillDescriptorsCalls int
	getSkillDescriptorsRes   []skills.SkillDescriptor
	// skillDirsRes is what SkillDirsForWorkspace returns (the per-workspace
	// discovery set the RPC layer forwards to GetSkillDescriptors), and
	// getSkillDescriptorsDirs captures the set the last scan was handed.
	skillDirsRes              []string
	getSkillDescriptorsDirs   []string
	resolveSkillResourceCalls int
	// resolveSkillResourceArgs captures the last call's
	// (projectSkillDir, skillName, relPath) for wiring assertions.
	resolveSkillResourceArgs [3]string
	resolveSkillResourceRes  string
	resolveSkillResourceErr  error

	getAgentDescriptorsCalls int
	getAgentDescriptorsRes   []agents.AgentDescriptor
	// agentDirsRes is what AgentDirsForWorkspace returns (the per-workspace
	// Subagent Profile discovery set the RPC layer forwards).
	agentDirsRes []string

	// registry, when non-nil, is returned by ModelRegistry so tests can
	// exercise the metadata-enrichment path of GetConfig/collectAllModels.
	registry *llm.ModelRegistry
}

func (m *mockBuilder) RebuildJudge(_ *core.BuilderConfig) {
	m.mu.Lock()
	m.rebuildJudgeCalls++
	m.mu.Unlock()
}
func (m *mockBuilder) RebuildRouter(cfg *core.BuilderConfig) error {
	m.mu.Lock()
	m.rebuildRouterCalls++
	m.rebuildRouterCfgs = append(m.rebuildRouterCfgs, cfg.LLM.DefaultModel)
	m.mu.Unlock()
	if m.rebuildRouterHook != nil {
		m.rebuildRouterHook(cfg)
	}
	return m.rebuildRouterErr
}

// routerCfgSnapshot returns a copy of the default models passed to
// RebuildRouter so far, in call order. Safe for concurrent use.
func (m *mockBuilder) routerCfgSnapshot() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]string, len(m.rebuildRouterCfgs))
	copy(out, m.rebuildRouterCfgs)
	return out
}

// rebuildRouterCallsSnapshot reads the RebuildRouter counter under the mock's
// lock, for tests whose rebuilds run on a background goroutine (the ChatGPT
// auth lifecycle) and must not race the assertion.
func (m *mockBuilder) rebuildRouterCallsSnapshot() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rebuildRouterCalls
}
func (m *mockBuilder) UpdateModelOverrides(_ *core.BuilderConfig) {
	m.mu.Lock()
	m.updateModelOverridesCalls++
	m.mu.Unlock()
}
func (m *mockBuilder) RebuildProxy(ctx context.Context, cfg *core.BuilderConfig) error {
	m.mu.Lock()
	m.rebuildProxyCalls++
	m.rebuildProxyCtx = ctx
	m.mu.Unlock()
	if m.rebuildProxyHook != nil {
		m.rebuildProxyHook(cfg)
	}
	return m.rebuildProxyErr
}

// RebuildProxyCalls reads the counter under the mock's lock, for tests that
// run UpdateProxySettings concurrently.
func (m *mockBuilder) RebuildProxyCalls() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rebuildProxyCalls
}

// RebuildProxyCtx returns the context of the most recent RebuildProxy call.
func (m *mockBuilder) RebuildProxyCtx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.rebuildProxyCtx
}
func (m *mockBuilder) UpdateSearchTool(_ *core.BuilderConfig) error {
	m.mu.Lock()
	m.updateSearchToolCalls++
	m.mu.Unlock()
	return nil
}
func (m *mockBuilder) UpdateSecurityPolicies(cfg *core.BuilderConfig) {
	m.mu.Lock()
	m.updateSecPolicyCalls++
	m.updateSecPolicyLastCfg = cfg
	m.mu.Unlock()
}
func (m *mockBuilder) UpdateCapabilities(cfg *core.BuilderConfig) {
	m.mu.Lock()
	m.updateCapabilitiesCalls++
	m.updateCapabilitiesLastCfg = cfg
	m.mu.Unlock()
}
func (m *mockBuilder) SetVectorSearchEnabled(enabled bool) {
	m.mu.Lock()
	m.setVectorSearchEnabledCalls = append(m.setVectorSearchEnabledCalls, enabled)
	m.mu.Unlock()
}

// setVectorSearchEnabledSnapshot returns the recorded SetVectorSearchEnabled
// calls in order. Safe for concurrent use.
func (m *mockBuilder) setVectorSearchEnabledSnapshot() []bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.setVectorSearchEnabledCalls)
}
func (m *mockBuilder) UpdateShellBlocklist(_ *core.BuilderConfig) error {
	m.mu.Lock()
	m.updateShellBlocklistCalls++
	m.mu.Unlock()
	return m.updateShellBlocklistErr
}
func (m *mockBuilder) ReconfigureMCP(ctx context.Context, _ *core.BuilderConfig) error {
	m.mu.Lock()
	m.reconfigureMCPCalls++
	m.reconfigureMCPCtx = ctx
	m.mu.Unlock()
	if m.reconfigureMCPHook != nil {
		m.reconfigureMCPHook()
	}
	return m.reconfigureMCPErr
}

// ReconfigureMCPCtx returns the context of the most recent ReconfigureMCP
// call. Safe for concurrent use.
func (m *mockBuilder) ReconfigureMCPCtx() context.Context {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.reconfigureMCPCtx
}
func (m *mockBuilder) ListProviderModels(_ context.Context, provider string, cfg *core.BuilderConfig) (core.ProviderModelsListing, error) {
	m.mu.Lock()
	m.listProviderModelsCalls++
	m.listProviderModelsLastProvider = provider
	m.listProviderModelsLastCfg = cfg
	m.mu.Unlock()
	return m.listProviderModelsRes, m.listProviderModelsErr
}
func (m *mockBuilder) SetMCPWorkDir(_ string) {
	m.mu.Lock()
	m.setMCPWorkDirCalls++
	m.mu.Unlock()
}

// roundTripFunc adapts a function to http.RoundTripper.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (fn roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return fn(r) }

func (m *mockBuilder) SetSubscriptionTokenSource(cfg core.BuilderSubscriptionAuthConfig) {
	m.mu.Lock()
	m.subscriptionSeam = cfg
	m.subscriptionSeamSets++
	m.mu.Unlock()
}

// lastSubscriptionSeam reports the most recently pushed builder-level
// subscription-auth seam.
func (m *mockBuilder) lastSubscriptionSeam() (seam core.BuilderSubscriptionAuthConfig, sets int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.subscriptionSeam, m.subscriptionSeamSets
}

func (m *mockBuilder) OptimizePrompt(_ context.Context, _ string) (*core.OptimizePromptResult, error) {
	m.mu.Lock()
	m.optimizePromptCalls++
	m.mu.Unlock()
	return m.optimizePromptRes, m.optimizePromptErr
}

func (m *mockBuilder) GenerateCommitMessage(_ context.Context, diff string) (string, error) {
	m.mu.Lock()
	m.generateCommitMsgCalls++
	m.generateCommitMsgDiff = diff
	m.mu.Unlock()
	return m.generateCommitMsgRes, m.generateCommitMsgErr
}

func (m *mockBuilder) GetBaseSkillDirs() []string {
	m.mu.Lock()
	m.getBaseSkillDirsCalls++
	m.mu.Unlock()
	return nil
}
func (m *mockBuilder) SkillDirsForWorkspace(string, string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.skillDirsRes
}
func (m *mockBuilder) GetSkillDescriptors(dirs []string) []skills.SkillDescriptor {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getSkillDescriptorsCalls++
	m.getSkillDescriptorsDirs = append([]string(nil), dirs...)
	return m.getSkillDescriptorsRes
}
func (m *mockBuilder) ResolveSkillResourcePath(projectSkillDir, skillName, relPath string) (string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.resolveSkillResourceCalls++
	m.resolveSkillResourceArgs = [3]string{projectSkillDir, skillName, relPath}
	return m.resolveSkillResourceRes, m.resolveSkillResourceErr
}
func (m *mockBuilder) GetBaseAgentDirs() []string {
	m.mu.Lock()
	m.getBaseAgentDirsCalls++
	m.mu.Unlock()
	return nil
}
func (m *mockBuilder) GetAgentDescriptors([]string) []agents.AgentDescriptor {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.getAgentDescriptorsCalls++
	return m.getAgentDescriptorsRes
}
func (m *mockBuilder) AgentDirsForWorkspace(workspacePath string) []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.agentDirsRes...)
}
func (m *mockBuilder) CapabilityCatalog() *core.CapabilityCatalog { return nil }
func (m *mockBuilder) ModelRegistry() *llm.ModelRegistry {
	// Tests that exercise the metadata-enrichment path (GetConfig AllModels)
	// set m.registry; the default nil mirrors the pre-init startup window.
	return m.registry
}

func (m *mockBuilder) JudgeAvailable() bool {
	return false
}

// activateCustomModelProfile creates a writable custom ModelProfiles profile in f's
// agent-dir store and makes it the active one, mirroring the production state
// where knob edits target the active custom profile (predefined profiles are
// read-only). Returns the activated profile.
func activateCustomModelProfile(t *testing.T, f *FrontendAPI) config.ModelProfile {
	t.Helper()
	profile, err := config.CreateCustomModelProfile("Test Tuned", config.ModelProfileConfig{}, nil)
	if err != nil {
		t.Fatalf("CreateCustomModelProfile: %v", err)
	}
	if err := config.SaveCustomModelProfiles(config.ModelProfilesPath(f.agentDir), []config.ModelProfile{profile}); err != nil {
		t.Fatalf("SaveCustomModelProfiles: %v", err)
	}
	f.config.ModelProfiles.ActiveProfile = profile.ID
	return profile
}

// newTestAPI creates a FrontendAPI backed by a mock builder and a temp config.
func newTestAPI(t *testing.T) (*FrontendAPI, *mockBuilder, string) {
	t.Helper()
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	cfg.LLM.DefaultModel = "anthropic/claude-3-opus"
	cfg.LLM.Anthropic = map[string]config.AnthropicConfig{
		"anthropic": {APIKey: "sk-test-original", Models: []string{"claude-3-opus"}},
	}

	mock := &mockBuilder{}
	f := &FrontendAPI{
		config:          cfg,
		configPath:      cfgPath,
		agentDir:        dir,
		builderOverride: mock,
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	// Knob values live in the active profile: activate a writable custom one
	// so ModelProfiles profile mutations have an editable target (the default "generic" active
	// profile is predefined/read-only).
	activateCustomModelProfile(t, f)
	return f, mock, cfgPath
}

// newTestAPIWithApp is newTestAPI with a real Application attached, for tests
// that exercise the app-owned atomic snapshots (the auto-retry interval
// snapshot republished by UpdateLLMConfig, ADR-065).
func newTestAPIWithApp(t *testing.T) (*FrontendAPI, *mockBuilder, string, *Application) {
	t.Helper()
	f, mock, cfgPath := newTestAPI(t)
	app := &Application{}
	app.publishAutoRetryIntervals(f.config)
	f.app = app
	return f, mock, cfgPath, app
}

// --- UpdateLLMConfig ---

// TestUpdateLLMConfig_RepublishesAutoRetryIntervals verifies the atomic
// snapshot contract (ADR-065): UpdateLLMConfig republishes the
// provider→auto_retry_seconds snapshot after committing the candidate, so the
// lock-free session-layer resolver observes Settings changes for the next
// armed failure — without ever reading the live config maps (which would race
// the map replacement under configMu). A rejected update (unresolvable
// default model) must leave the snapshot untouched.
func TestUpdateLLMConfig_RepublishesAutoRetryIntervals(t *testing.T) {
	f, _, _, app := newTestAPIWithApp(t)
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {Models: []string{"qwen3-6"}, AutoRetrySeconds: 30},
		"vllm":     {Models: []string{"llama-4"}, AutoRetrySeconds: 0},
	}
	f.configMu.Unlock()
	app.publishAutoRetryIntervals(f.config)

	interval := func() int { return app.autoRetryIntervalSnapshot()["lmstudio"] }
	if got := interval(); got != 30 {
		t.Fatalf("pre-update snapshot lmstudio interval = %d, want 30", got)
	}

	// Commit an update that changes lmstudio's interval to 60 (nil keeps 30,
	// so pass the value explicitly) and drops the provider entirely for vllm.
	sixty := 60
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, AutoRetrySeconds: &sixty},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	snapshot := app.autoRetryIntervalSnapshot()
	if snapshot == nil {
		t.Fatal("snapshot missing after UpdateLLMConfig")
	}
	if got := snapshot["lmstudio"]; got != 60 {
		t.Errorf("post-update lmstudio interval = %d, want 60", got)
	}
	if got, ok := snapshot["vllm"]; ok && got != 0 {
		t.Errorf("dropped provider vllm still resolves to %d (present=%t), want absent/0", got, ok)
	}

	// A rejected update (default model unresolvable) must not touch the
	// snapshot: the candidate never commits.
	before := app.autoRetryIntervals.Load()
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "nope/missing-model",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, AutoRetrySeconds: &sixty},
		},
	})
	if err == nil {
		t.Fatal("expected an error for an unresolvable default model")
	}
	if app.autoRetryIntervals.Load() != before {
		t.Error("rejected update changed the snapshot pointer")
	}
}

// TestUpdateLLMConfig_RepublishesProviderCredentials verifies the
// provider-credential snapshot contract: UpdateLLMConfig republishes the
// provider→expanded-key snapshot after committing the candidate, so live
// routers' per-request key resolution observes a Settings key change without
// a rebuild. A rejected update (unresolvable default model) and a failed
// persist (rollback) must leave — or restore — the previously published keys.
func TestUpdateLLMConfig_RepublishesProviderCredentials(t *testing.T) {
	f, _, cfgPath, app := newTestAPIWithApp(t)
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {Models: []string{"qwen3-6"}, APIKey: "old-key"},
	}
	f.configMu.Unlock()
	app.publishProviderCredentials(f.config)

	if got, ok := app.providerCredentialResolver("lmstudio"); !ok || got != "old-key" {
		t.Fatalf("pre-update lmstudio key = %q (present %t), want old-key", got, ok)
	}
	if got, ok := app.providerCredentialResolver("absent"); ok || got != "" {
		t.Fatalf("unknown provider resolved to %q (present %t), want empty/absent", got, ok)
	}

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, APIKey: "fresh-key"},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "fresh-key" {
		t.Errorf("post-update lmstudio key = %q, want fresh-key", got)
	}

	// An emptied API key in a candidate KEEPS the committed key: the
	// debounced full-form save sends masked/empty keys for every configured
	// provider, so treating "" as a clear would wipe keys on every save
	// (ProviderConfigRequest masked-keep contract; the Settings wire cannot
	// clear a configured key — removal happens by deleting the provider,
	// tombstoned below). The snapshot must mirror the committed config.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig (empty key keeps): %v", err)
	}
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "fresh-key" {
		t.Errorf("lmstudio after empty-key candidate = %q, want the kept fresh-key", got)
	}

	// Deleting a provider tombstones it: the name is carried forward from
	// the previous snapshot as an empty value, so already-built routers'
	// followers strip the stale credential until the entry is rebuilt away.
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}},
			"temp":     {Models: &[]string{"m1"}, APIKey: "temp-key"},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig (add temp): %v", err)
	}
	if got, _ := app.providerCredentialResolver("temp"); got != "temp-key" {
		t.Errorf("temp key = %q, want temp-key", got)
	}
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig (delete temp): %v", err)
	}
	if got, ok := app.providerCredentialResolver("temp"); !ok || got != "" {
		t.Errorf("deleted temp = %q (present %t), want the empty tombstone", got, ok)
	}
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "fresh-key" {
		t.Errorf("lmstudio after temp legs = %q, want the kept fresh-key", got)
	}

	// A rejected update (the candidate never commits) must not touch the
	// snapshot: live routers keep the committed keys.
	before := app.providerCredentials.Load()
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "nope/missing-model",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, APIKey: "sneaky-key"},
		},
	})
	if err == nil {
		t.Fatal("expected an error for an unresolvable default model")
	}
	if app.providerCredentials.Load() != before {
		t.Error("rejected update changed the credential snapshot pointer")
	}

	// A failed persist rolls the in-memory config back and republishes the
	// restored state on the same route — live routers must not see the
	// uncommitted key.
	f.configPath = filepath.Join(filepath.Dir(cfgPath), "missing", "config.yaml")
	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, APIKey: "rolled-back-key"},
		},
	})
	if err == nil {
		t.Fatal("expected persist failure")
	}
	if !f.configMu.TryLock() {
		t.Fatal("configMu still held after failed persist")
	}
	f.configMu.Unlock()
	// The rollback republishes the restored (last committed) state: the kept
	// lmstudio key comes back and the temp tombstone survives the failed
	// candidate — the uncommitted key never reaches the snapshot.
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "fresh-key" {
		t.Errorf("lmstudio key after failed persist = %q, want the restored committed fresh-key", got)
	}
	if got, ok := app.providerCredentialResolver("temp"); !ok || got != "" {
		t.Errorf("temp tombstone after failed persist = %q (present %t), want the empty tombstone", got, ok)
	}
}

// TestUpdateLLMConfig_RollbackTombstonesCandidateProvider pins the rollback
// diff property of the tombstone carry-forward: when a candidate that ADDS a
// provider fails to persist, the rollback republishes the restored config and
// the candidate-only name drops out of that publish's config iteration — so
// it is tombstoned as an empty value. Harmless (no built router references a
// provider that never committed) and bounded to process memory; the
// committed providers' values are restored verbatim (ADR-148).
func TestUpdateLLMConfig_RollbackTombstonesCandidateProvider(t *testing.T) {
	f, _, cfgPath, app := newTestAPIWithApp(t)
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {Models: []string{"qwen3-6"}, APIKey: "kept-key"},
	}
	f.configMu.Unlock()
	app.publishProviderCredentials(f.config)

	f.configPath = filepath.Join(filepath.Dir(cfgPath), "missing", "config.yaml")
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, APIKey: "kept-key"},
			"newp":     {Models: &[]string{"m1"}, APIKey: "uncommitted-key"},
		},
	})
	if err == nil {
		t.Fatal("expected persist failure")
	}
	if !f.configMu.TryLock() {
		t.Fatal("configMu still held after failed persist")
	}
	f.configMu.Unlock()
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "kept-key" {
		t.Errorf("lmstudio after failed persist = %q, want the committed kept-key", got)
	}
	if got, ok := app.providerCredentialResolver("newp"); !ok || got != "" {
		t.Errorf("candidate-only newp = %q (present %t), want the empty rollback tombstone", got, ok)
	}
}

// TestPublishProviderCredentialsExpandsEnvVars pins the ${VAR} rule: keys are
// expanded at publish time with the same helper the router build uses, so the
// resolver hands out ready-to-send credentials.
func TestPublishProviderCredentialsExpandsEnvVars(t *testing.T) {
	t.Setenv("C0WRK_TEST_PROVIDER_KEY", "expanded-key")
	f, _, _, app := newTestAPIWithApp(t)
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {Models: []string{"qwen3-6"}, APIKey: "${C0WRK_TEST_PROVIDER_KEY}"},
		"keyless":  {Models: []string{"m"}},
	}
	f.configMu.Unlock()

	app.publishProviderCredentials(f.config)
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "expanded-key" {
		t.Errorf("lmstudio key = %q, want the expanded env value", got)
	}
	// A keyless provider stays a KNOWN provider: the snapshot stores its
	// empty value so a live follower strips the build-time credential
	// instead of riding the no-op (ADR-148).
	if got, ok := app.providerCredentialResolver("keyless"); !ok || got != "" {
		t.Errorf("keyless provider = %q (present %t), want empty/present (known-but-keyless)", got, ok)
	}
}

// TestProviderCredentialSnapshotMatchesEntryConfig pins the name-collision
// contract behind the follower: the credential snapshot and the builder
// entries derive from the SAME GetAllProviderConfigs iteration, so a custom
// provider shadowing a fixed one (a user openai_compatible record named
// "anthropic") must resolve to the same winning record on both sides —
// otherwise the follower's per-request key and the entry's build-time key
// would silently drift apart (ADR-148).
func TestProviderCredentialSnapshotMatchesEntryConfig(t *testing.T) {
	f, _, _, app := newTestAPIWithApp(t)
	f.configMu.Lock()
	f.config.LLM.Anthropic["anthropic"] = config.AnthropicConfig{APIKey: "fixed-anthropic-key", Models: []string{"claude-x"}}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		// A same-named compatible record: shadowed by the typed instance —
		// hidden from the enumeration, so neither side may resolve to it.
		"anthropic": {Models: []string{"qwen3-6"}, APIKey: "custom-shadow-key"},
		"lmstudio":  {Models: []string{"qwen3-6"}, APIKey: "lm-key"},
	}
	f.configMu.Unlock()

	app.publishProviderCredentials(f.config)
	bc := ToBuilderConfig(f.config, nil)

	snapKey, ok := app.providerCredentialResolver("anthropic")
	entryKey := bc.LLM.ProviderConfigs["anthropic"].APIKey
	if !ok || snapKey != "fixed-anthropic-key" || entryKey != "fixed-anthropic-key" {
		t.Errorf("typed-instance \"anthropic\": snapshot = %q (present %t), entry = %q; both sides must resolve to the same winning record (fixed-anthropic-key)", snapKey, ok, entryKey)
	}
	if got, _ := app.providerCredentialResolver("lmstudio"); got != "lm-key" {
		t.Errorf("unshadowed lmstudio snapshot key = %q, want lm-key", got)
	}
	if got := bc.LLM.ProviderConfigs["lmstudio"].APIKey; got != "lm-key" {
		t.Errorf("unshadowed lmstudio entry key = %q, want lm-key", got)
	}
}

// TestUpdateLLMConfig_RepublishesNetworkAutoRetryInterval pins the ADR-128
// wiring on the Settings path: the global network-class interval rides the
// SAME published snapshot (a nil config pointer resolves to the materialized
// default), survives a provider-only UpdateLLMConfig commit — the candidate
// starts from the previous section, so the RPC-carried surface (which has no
// field for the key) can never drop it — and the kill-switch posture
// propagates on the next publish.
func TestUpdateLLMConfig_RepublishesNetworkAutoRetryInterval(t *testing.T) {
	f, _, _, app := newTestAPIWithApp(t)
	if got := app.networkAutoRetryIntervalSnapshot(); got != config.DefaultNetworkAutoRetrySeconds() {
		t.Fatalf("pre-update network interval = %d, want the materialized default %d", got, config.DefaultNetworkAutoRetrySeconds())
	}

	sixty := 60
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {Models: &[]string{"qwen3-6"}, AutoRetrySeconds: &sixty},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	if got := app.networkAutoRetryIntervalSnapshot(); got != config.DefaultNetworkAutoRetrySeconds() {
		t.Errorf("post-update network interval = %d, want %d (the section key must survive a provider-only commit)", got, config.DefaultNetworkAutoRetrySeconds())
	}
	if got := app.autoRetryIntervalSnapshot()["lmstudio"]; got != 60 {
		t.Errorf("post-update lmstudio interval = %d, want 60 (the provider map must keep republishing)", got)
	}

	// The kill-switch posture propagates on the next publish.
	zero := 0
	f.configMu.Lock()
	f.config.LLM.NetworkAutoRetrySeconds = &zero
	f.configMu.Unlock()
	app.publishAutoRetryIntervals(f.config)
	if got := app.networkAutoRetryIntervalSnapshot(); got != 0 {
		t.Errorf("kill-switch posture = %d, want 0", got)
	}
}

// TestUpdateLLMConfig_SaveKeepsWebAccessWarnings pins the config-error
// channel contract: the post-save rebuild replaces stale migration-style
// warnings and computes the live shadowing warnings, but must NOT wipe the
// web-access exposure warnings sharing the same channel — a persistent
// condition an LLM save neither reads nor writes (the surgical one-section
// pattern of RefreshWebAccessLoadWarnings; a wholesale replacement would
// silently clear a security-relevant banner until the next web-access
// mutation or restart).
func TestUpdateLLMConfig_SaveKeepsWebAccessWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)

	// A warning-condition web-access state: experimental gate on, bound
	// off-loopback, plaintext, insecure-LAN allowed — the exact shape
	// WebAccessLoadWarnings warns about.
	f.configMu.Lock()
	f.config.Experimental.Enabled = true
	f.config.WebAccess.Enabled = true
	f.config.WebAccess.Bind = "0.0.0.0"
	f.config.WebAccess.AllowInsecureLAN = true
	// A pre-existing migration-style warning must drop (the save persists
	// its normalized values) while the exposure warning is recomputed.
	f.configLoadErrors = []string{"llm.anthropic carries a legacy singleton form; it was rewritten"}
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-x",
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {Models: &[]string{"claude-x"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.Lock()
	got := f.configLoadErrors
	f.configMu.Unlock()
	joined := strings.Join(got, "\n")
	if !strings.Contains(joined, "web_access: bind") {
		t.Errorf("post-save config errors lost the web-access exposure warning: %q", joined)
	}
	// The stale migration-style warning did not survive the save.
	if strings.Contains(joined, "legacy singleton") {
		t.Errorf("post-save config errors kept the stale migration warning: %q", joined)
	}
}

// TestUpdateLLMConfig_SaveKeepsMCPTimeoutWarnings pins the MCP-timeout half
// of the post-save rebuild: an invalid mcp.servers duration is warned about
// and deliberately LEFT UNTOUCHED (the builder adapter resolves it), so this
// very save re-persists the raw invalid value verbatim — the rebuild must
// recompute the warning from the live config instead of letting it drop
// until the next restart (specs/decisions/063-mcp-tool-timeouts.md).
func TestUpdateLLMConfig_SaveKeepsMCPTimeoutWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)

	f.configMu.Lock()
	f.config.MCP.Servers = map[string]config.MCPServerConfig{
		"typo": {Timeout: "not-a-duration"},
	}
	// A pre-existing migration-style warning must still drop (the save
	// persists its normalized values) while the MCP-timeout warning is
	// recomputed.
	f.configLoadErrors = []string{"llm.anthropic carries a legacy singleton form; it was rewritten"}
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-x",
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {Models: &[]string{"claude-x"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.Lock()
	got := strings.Join(f.configLoadErrors, "\n")
	f.configMu.Unlock()
	if !strings.Contains(got, "mcp.servers.typo.timeout ignored") {
		t.Errorf("post-save config errors lost the MCP-timeout warning (the invalid duration is re-persisted verbatim): %q", got)
	}
	if strings.Contains(got, "legacy singleton") {
		t.Errorf("post-save config errors kept the stale migration warning: %q", got)
	}
}

// TestSetModelConfig_KeepsPersistentWarnings pins the error-channel contract
// on the model-override path: the save heals no persistent condition, so the
// channel is rebuilt from the live config — the old wholesale wipe would
// silently hide an active MCP-timeout warning until the next restart (the
// web-access half of the same contract is pinned by
// TestUpdateLLMConfig_SaveKeepsWebAccessWarnings).
func TestSetModelConfig_KeepsPersistentWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.MCP.Servers = map[string]config.MCPServerConfig{
		"typo": {Timeout: "not-a-duration"},
	}
	f.configMu.Unlock()

	if err := f.SetModelConfig("gpt-4o", ModelConfigRequest{ContextWindow: 1000, OutputLimit: 1000}); err != nil {
		t.Fatalf("SetModelConfig: %v", err)
	}

	f.configMu.Lock()
	got := strings.Join(f.configLoadErrors, "\n")
	f.configMu.Unlock()
	if !strings.Contains(got, "mcp.servers.typo.timeout ignored") {
		t.Errorf("SetModelConfig wiped the MCP-timeout warning: %q", got)
	}
}

// TestApplyModelProfilesChange_KeepsPersistentWarnings pins the shared
// profile-tail contract: a profile CRUD heals no persistent condition, so
// the post-mutation tail rebuilds the channel from the live config instead
// of clearing it — the old wholesale nil hid active warnings until the next
// restart.
func TestApplyModelProfilesChange_KeepsPersistentWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.MCP.Servers = map[string]config.MCPServerConfig{
		"typo": {Timeout: "not-a-duration"},
	}
	f.applyModelProfilesChange()
	f.configMu.Unlock()

	f.configMu.Lock()
	got := strings.Join(f.configLoadErrors, "\n")
	f.configMu.Unlock()
	if !strings.Contains(got, "mcp.servers.typo.timeout ignored") {
		t.Errorf("applyModelProfilesChange wiped the MCP-timeout warning: %q", got)
	}
}

// TestUpdateLLMConfig_SaveKeepsServiceModelsShadowPinWarnings pins the
// fourth persistent-condition class of the post-save rebuild: a
// service-models pin targeting a compatible provider shadowed by the typed
// instance of the same name is KEPT (the pin still resolves, to the typed
// instance) with a load advisory — and the save heals nothing here
// (CarryShadowedCompatible rides the shadowed record through,
// CleanServiceModels drops only format-invalid pins), so the rebuild must
// recompute the advisory instead of letting it drop until the next restart.
func TestUpdateLLMConfig_SaveKeepsServiceModelsShadowPinWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.Anthropic["work"] = config.AnthropicConfig{Models: []string{"claude-x"}, APIKey: "typed-key"}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"work": {BaseURL: "http://localhost:9/v1", Models: []string{"m1"}, APIKey: "shadowed-key"},
	}
	f.config.LLM.ServiceModels = map[string]string{"judge": "work/m1"}
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "work/claude-x",
		Anthropic: map[string]ProviderConfigRequest{
			"work": {APIKey: maskedAPIKey, Models: &[]string{"claude-x"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.Lock()
	got := strings.Join(f.configLoadErrors, "\n")
	f.configMu.Unlock()
	if !strings.Contains(got, "llm.service_models.judge kept") || !strings.Contains(got, "targets the compatible provider shadowed") {
		t.Errorf("post-save config errors lost the service-models shadow-pin advisory: %q", got)
	}
}

// TestUpdateLLMConfig_SaveKeepsDefaultModelShadowPinWarnings is the
// default_model twin of the service-models advisory pin: a default_model
// whose provider a typed instance shadowed but that still resolves (to the
// typed instance) is kept with the attention-needed advisory — and the save
// heals nothing here (CarryShadowedCompatible rides the shadowed record
// through, the pin itself survives every save), so the rebuild must
// recompute the advisory instead of letting it drop until the next restart.
func TestUpdateLLMConfig_SaveKeepsDefaultModelShadowPinWarnings(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.Anthropic["work"] = config.AnthropicConfig{Models: []string{"claude-x"}, APIKey: "typed-key"}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"work": {BaseURL: "http://localhost:9/v1", Models: []string{"m1"}, APIKey: "shadowed-key"},
	}
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "work/claude-x",
		Anthropic: map[string]ProviderConfigRequest{
			"work": {APIKey: maskedAPIKey, Models: &[]string{"claude-x"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.Lock()
	got := strings.Join(f.configLoadErrors, "\n")
	f.configMu.Unlock()
	if !strings.Contains(got, "llm.default_model kept") || !strings.Contains(got, "verify the pin still targets the intended provider") {
		t.Errorf("post-save config errors lost the default_model shadow-pin advisory: %q", got)
	}
}

// TestUpdateLLMConfig_FreshCompatibleNameNeverPersistsMaskedKey pins the
// masked-placeholder contract on the compatible sections: the mask is a UI
// round-trip of another instance's redacted key, so under a FRESH name —
// where there is no old key to keep — it degrades to an empty key (the
// renamed instance asks the UI for its key again; the same
// resolveTypedAPIKey contract the typed sections apply) instead of
// persisting the literal placeholder into config.yaml and the Bearer
// header. Under an EXISTING name the mask keeps the persisted key.
func TestUpdateLLMConfig_FreshCompatibleNameNeverPersistsMaskedKey(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"existing": {BaseURL: "http://localhost:9/v1", Models: []string{"m1"}, APIKey: "real-openai-key"},
	}
	f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"existing-a": {BaseURL: "http://localhost:9/v1", Models: []string{"m1"}, APIKey: "real-anthropic-key"},
	}
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		OpenAICompatible: map[string]ProviderConfigRequest{
			"existing": {BaseURL: "http://localhost:9/v1", Models: &[]string{"m1"}, APIKey: maskedAPIKey},
			"fresh":    {BaseURL: "http://localhost:9/v1", Models: &[]string{"m1"}, APIKey: maskedAPIKey},
		},
		AnthropicCompatible: map[string]ProviderConfigRequest{
			"existing-a": {BaseURL: "http://localhost:9/v1", Models: &[]string{"m1"}, APIKey: maskedAPIKey},
			"fresh-a":    {BaseURL: "http://localhost:9/v1", Models: &[]string{"m1"}, APIKey: maskedAPIKey},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	f.configMu.Lock()
	oc, ac := f.config.LLM.OpenAICompatible, f.config.LLM.AnthropicCompatible
	f.configMu.Unlock()
	if got := oc["existing"].APIKey; got != "real-openai-key" {
		t.Errorf("existing openai_compatible key = %q, want the kept real-openai-key", got)
	}
	if got := oc["fresh"].APIKey; got != "" {
		t.Errorf("fresh openai_compatible key = %q, want empty (the placeholder is never persisted under a fresh name)", got)
	}
	if got := ac["existing-a"].APIKey; got != "real-anthropic-key" {
		t.Errorf("existing anthropic_compatible key = %q, want the kept real-anthropic-key", got)
	}
	if got := ac["fresh-a"].APIKey; got != "" {
		t.Errorf("fresh anthropic_compatible key = %q, want empty", got)
	}
}

// TestGetConfig_HidesShadowedCompatibleRecords pins the settings-draft half
// of the shadowing contract: a compatible record shadowed by a typed
// instance of the same name is hidden from EVERY enumeration, the settings
// draft included — serving it would let the UI delete a record the save's
// ride-through silently resurrects (a UI ghost). Unshadowed records and the
// typed sections are unaffected.
func TestGetConfig_HidesShadowedCompatibleRecords(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.Anthropic["work"] = config.AnthropicConfig{Models: []string{"claude-x"}, APIKey: "typed-key"}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"work":     {BaseURL: "http://localhost:9/v1", Models: []string{"m1"}, APIKey: "shadowed-key"},
		"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: []string{"m2"}, APIKey: "lm-key"},
	}
	f.configMu.Unlock()

	resp := f.GetConfig()
	if _, present := resp.LLM.OpenAICompatible["work"]; present {
		t.Error("GetConfig served the shadowed openai_compatible \"work\" record; it must stay hidden from the settings draft")
	}
	lm, present := resp.LLM.OpenAICompatible["lmstudio"]
	if !present || lm.APIKey != maskAPIKey("lm-key") {
		t.Errorf("unshadowed lmstudio = %+v (present %t), want served with a masked key", lm, present)
	}
	if typed, present := resp.LLM.Anthropic["work"]; !present || typed.APIKey != maskAPIKey("typed-key") {
		t.Errorf("typed anthropic \"work\" = %+v (present %t), want served (typed wins the name)", typed, present)
	}
}

func TestUpdateLLMConfig_PersistsAndRebuilds(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-3-sonnet",
		Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet", "claude-3-opus"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Assert builder calls.
	if mock.rebuildJudgeCalls != 1 {
		t.Errorf("RebuildJudge called %d times, want 1", mock.rebuildJudgeCalls)
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// Assert config persisted.
	if _, err := os.Stat(cfgPath); os.IsNotExist(err) {
		t.Fatal("config file not persisted")
	}

	// Assert in-memory config updated.
	if f.config.LLM.DefaultModel != "anthropic/claude-3-sonnet" {
		t.Errorf("default_model = %q, want anthropic/claude-3-sonnet", f.config.LLM.DefaultModel)
	}
}

func TestUpdateLLMConfig_MaskedKeyNotOverwritten(t *testing.T) {
	f, _, _ := newTestAPI(t)
	original := f.config.LLM.Anthropic["anthropic"].APIKey

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-3-sonnet",
		Anthropic:    map[string]ProviderConfigRequest{"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-sonnet"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if got := f.config.LLM.Anthropic["anthropic"].APIKey; got != original {
		t.Errorf("API key was overwritten by masked value: got %q", got)
	}
}

// TestUpdateLLMConfig_PreservesServiceModels pins the section-safety rule for
// llm.service_models: the UI draft carries no service_models field (the
// request replaces providers, never the pins), so a save must carry the
// previously configured section through the candidate := previous copy — in
// memory AND in the persisted YAML. A save that dropped the section would
// silently unpin every one-shot service call until the next hand-edit.
func TestUpdateLLMConfig_PreservesServiceModels(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	pins := map[string]string{
		config.ServiceModelTitle:         "openai/gpt-4o",
		config.ServiceModelCommitMessage: "local-llm/qwen/qwen3-coder-30b",
	}
	f.configMu.Lock()
	f.config.LLM.ServiceModels = pins
	f.configMu.Unlock()

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-3-sonnet",
		Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	f.configMu.RLock()
	got := f.config.LLM.ServiceModels
	f.configMu.RUnlock()
	if len(got) != len(pins) || got[config.ServiceModelTitle] != pins[config.ServiceModelTitle] ||
		got[config.ServiceModelCommitMessage] != pins[config.ServiceModelCommitMessage] {
		t.Errorf("service_models = %v, want %v preserved verbatim by the UI draft", got, pins)
	}

	data, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read persisted config: %v", err)
	}
	for _, want := range []string{"service_models:", "title: openai/gpt-4o", "commit_message: local-llm/qwen/qwen3-coder-30b"} {
		if !strings.Contains(string(data), want) {
			t.Errorf("persisted config is missing %q:\n%s", want, data)
		}
	}
}

// TestUpdateLLMConfig_ReplacesServiceModels pins the UI-draft contract for
// llm.service_models (ADR-131): a non-nil request field REPLACES the whole
// section ({} clears it — the empty map survives serialization because the
// request field carries no omitempty), entries are cleaned with the load
// pipeline's format rule (invalid drop fail-soft, valid persist), and a nil
// field keeps the preserved-verbatim behavior of the test above.
func TestUpdateLLMConfig_ReplacesServiceModels(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	persistedDefault := func() LLMFullConfigRequest {
		return LLMFullConfigRequest{
			DefaultModel: "anthropic/claude-3-sonnet",
			Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
		}
	}
	readPins := func() map[string]string {
		f.configMu.RLock()
		defer f.configMu.RUnlock()
		return f.config.LLM.ServiceModels
	}

	t.Run("replaces the section with the request map", func(t *testing.T) {
		f.configMu.Lock()
		f.config.LLM.ServiceModels = map[string]string{config.ServiceModelTitle: "openai/gpt-4o"}
		f.configMu.Unlock()

		req := persistedDefault()
		req.ServiceModels = map[string]string{config.ServiceModelJudge: "anthropic/claude-3-haiku"}
		if err := f.UpdateLLMConfig(req); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := readPins()
		if len(got) != 1 || got[config.ServiceModelJudge] != "anthropic/claude-3-haiku" {
			t.Errorf("service_models = %v, want the section replaced wholesale", got)
		}
	})

	t.Run("clears the section with an explicitly empty map", func(t *testing.T) {
		req := persistedDefault()
		req.ServiceModels = map[string]string{}
		if err := f.UpdateLLMConfig(req); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got := readPins(); got != nil {
			t.Errorf("service_models = %v, want nil after the explicit clear", got)
		}
		data, err := os.ReadFile(cfgPath)
		if err != nil {
			t.Fatalf("read persisted config: %v", err)
		}
		if strings.Contains(string(data), "service_models:") {
			t.Errorf("persisted config still carries service_models after the clear:\n%s", data)
		}
	})

	t.Run("drops invalid entries fail-soft and keeps valid ones", func(t *testing.T) {
		// The two drop warnings ARE the fail-soft behavior under test:
		// intercept them at their source (severity, message, payload, count)
		// instead of letting them leak to the test output.
		var logBuf bytes.Buffer
		f.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))
		t.Cleanup(func() { f.logger = nil })

		req := persistedDefault()
		req.ServiceModels = map[string]string{
			config.ServiceModelTitle: "openai/gpt-4o",            // valid
			"future_thing":           "anthropic/claude-3-haiku", // unknown key
			config.ServiceModelJudge: "no-slash",                 // malformed value
		}
		if err := f.UpdateLLMConfig(req); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := readPins()
		if len(got) != 1 || got[config.ServiceModelTitle] != "openai/gpt-4o" {
			t.Errorf("service_models = %v, want only the valid title entry", got)
		}
		logs := logBuf.String()
		if n := strings.Count(logs, "level=WARN"); n != 2 {
			t.Fatalf("got %d WARN records, want exactly 2 (one per dropped entry):\n%s", n, logs)
		}
		if n := strings.Count(logs, "service-model override dropped"); n != 2 {
			t.Errorf("got %d drop records, want 2:\n%s", n, logs)
		}
		for _, want := range []string{"future_thing", "no-slash"} {
			if !strings.Contains(logs, want) {
				t.Errorf("the drop records must name the dropped entry %s, got:\n%s", want, logs)
			}
		}
	})

	t.Run("nil field still preserves (the pre-UI contract)", func(t *testing.T) {
		f.configMu.Lock()
		f.config.LLM.ServiceModels = map[string]string{config.ServiceModelTitle: "openai/gpt-4o"}
		f.configMu.Unlock()

		if err := f.UpdateLLMConfig(persistedDefault()); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got := readPins()
		if len(got) != 1 || got[config.ServiceModelTitle] != "openai/gpt-4o" {
			t.Errorf("service_models = %v, want preserved by the nil field", got)
		}
	})
}

// TestGetConfig_ExposesServiceModels pins the GetConfig half of the UI
// round-trip: the sanitized LLM response carries the persisted section so the
// settings draft can load hand-edited pins, and the response map is a CLONE —
// mutating it must never alias the live config.
func TestGetConfig_ExposesServiceModels(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.ServiceModels = map[string]string{
		config.ServiceModelCommitMessage: "local-llm/qwen/qwen3-coder-30b",
	}
	f.configMu.Unlock()

	resp := f.GetConfig()
	got := resp.LLM.ServiceModels
	if len(got) != 1 || got[config.ServiceModelCommitMessage] != "local-llm/qwen/qwen3-coder-30b" {
		t.Errorf("GetConfig service_models = %v, want the persisted commit_message pin", got)
	}
	got[config.ServiceModelCommitMessage] = "mutated"
	f.configMu.RLock()
	live := f.config.LLM.ServiceModels[config.ServiceModelCommitMessage]
	f.configMu.RUnlock()
	if live != "local-llm/qwen/qwen3-coder-30b" {
		t.Errorf("GetConfig aliases the live map: pin mutated to %q", live)
	}
}

func TestUpdateLLMConfig_AnthropicCompatible(t *testing.T) {
	t.Run("adds provider and persists", func(t *testing.T) {
		f, _, _ := newTestAPI(t)

		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "my-proxy/claude-sonnet-4-20250514",
			AnthropicCompatible: map[string]ProviderConfigRequest{
				"my-proxy": {
					BaseURL: "https://my-anthropic-proxy.example.com",
					APIKey:  "proxy-key",
					Models:  &[]string{"claude-sonnet-4-20250514"},
				},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		got, ok := f.config.LLM.AnthropicCompatible["my-proxy"]
		if !ok {
			t.Fatal("expected 'my-proxy' in anthropic_compatible after update")
		}
		if got.BaseURL != "https://my-anthropic-proxy.example.com" {
			t.Errorf("base_url = %q, want 'https://my-anthropic-proxy.example.com'", got.BaseURL)
		}
		if got.APIKey != "proxy-key" {
			t.Errorf("api_key = %q, want 'proxy-key'", got.APIKey)
		}
		if len(got.Models) != 1 || got.Models[0] != "claude-sonnet-4-20250514" {
			t.Errorf("models = %v, want [claude-sonnet-4-20250514]", got.Models)
		}
	})

	t.Run("masked key preserves existing value", func(t *testing.T) {
		f, _, _ := newTestAPI(t)
		// Seed an existing anthropic_compatible provider with a real key.
		f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
			"my-proxy": {APIKey: "real-proxy-key", BaseURL: "https://proxy.example.com", Models: []string{"claude-sonnet-4-20250514"}},
		}

		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			AnthropicCompatible: map[string]ProviderConfigRequest{
				"my-proxy": {APIKey: maskedAPIKey, BaseURL: "https://proxy.example.com", Models: &[]string{"claude-sonnet-4-20250514"}},
			},
		})
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if f.config.LLM.AnthropicCompatible["my-proxy"].APIKey != "real-proxy-key" {
			t.Errorf("api key overwritten by masked sentinel: got %q", f.config.LLM.AnthropicCompatible["my-proxy"].APIKey)
		}
	})
}

func TestUpdateLLMConfig_PerProviderFields(t *testing.T) {
	tests := []struct {
		provider string
		req      LLMFullConfigRequest
	}{
		{"openai_compatible", LLMFullConfigRequest{OpenAICompatible: map[string]ProviderConfigRequest{"openai_compatible": {Models: &[]string{"test-model"}}}}},
		{"chatgpt", LLMFullConfigRequest{ChatGPT: map[string]ProviderConfigRequest{"chatgpt": {Models: &[]string{"test-model"}}}}},
	}
	for _, tt := range tests {
		t.Run(tt.provider, func(t *testing.T) {
			f, mock, _ := newTestAPI(t)
			err := f.UpdateLLMConfig(tt.req)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if mock.rebuildJudgeCalls != 1 {
				t.Errorf("RebuildJudge not called for provider %s", tt.provider)
			}
		})
	}
}

func TestUpdateLLMConfig_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	err := f.UpdateLLMConfig(LLMFullConfigRequest{DefaultModel: "anthropic/claude-3-sonnet"})
	if err == nil {
		t.Fatal("expected error when config is nil")
	}
}

func TestUpdateLLMConfig_RollsBackWhenPersistFails(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	f.configPath = filepath.Join(filepath.Dir(cfgPath), "missing", "config.yaml")

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-3-sonnet",
		Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
	})
	if err == nil {
		t.Fatal("expected persist failure")
	}
	// The persist-failure path must release configMu: a stuck lock deadlocks
	// every GetConfig/Settings RPC after the first failed disk write.
	if !f.configMu.TryLock() {
		t.Fatal("configMu still held after failed persist")
	}
	f.configMu.Unlock()
	if got := f.config.LLM.DefaultModel; got != "anthropic/claude-3-opus" {
		t.Errorf("default_model after failed persist = %q, want claude-3-opus", got)
	}
	if got := f.config.LLM.Anthropic["anthropic"].Models; !slices.Equal(got, []string{"claude-3-opus"}) {
		t.Errorf("anthropic models after failed persist = %v, want [claude-3-opus]", got)
	}
	if mock.rebuildJudgeCalls != 0 {
		t.Errorf("RebuildJudge calls after failed persist = %d, want 0", mock.rebuildJudgeCalls)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter calls after failed persist = %d, want 0", mock.rebuildRouterCalls)
	}
}

// TestUpdateLLMConfig_RejectsOutOfRangeAutoRetry verifies the Settings RPC
// trust boundary for per-provider auto_retry_seconds (ADR-065): the UI clamps
// its own input, but the RPC accepts arbitrary values, so negative and
// oversized intervals are rejected before any state mutation.
func TestUpdateLLMConfig_RejectsOutOfRangeAutoRetry(t *testing.T) {
	for name, seconds := range map[string]int{
		"negative":  -30,
		"oversized": 3601,
	} {
		t.Run("openai_compatible "+name, func(t *testing.T) {
			f, _, _ := newTestAPI(t)
			v := seconds
			err := f.UpdateLLMConfig(LLMFullConfigRequest{
				OpenAICompatible: map[string]ProviderConfigRequest{
					"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"test-model"}, AutoRetrySeconds: &v},
				},
			})
			if err == nil {
				t.Errorf("UpdateLLMConfig accepted auto_retry_seconds %d, want rejection", seconds)
			}
			f.configMu.RLock()
			got := f.config.LLM.OpenAICompatible["lmstudio"].AutoRetrySeconds
			f.configMu.RUnlock()
			if got != 0 {
				t.Errorf("config mutated to auto_retry_seconds %d despite rejection", got)
			}
		})
		t.Run("anthropic_compatible "+name, func(t *testing.T) {
			f, _, _ := newTestAPI(t)
			v := seconds
			err := f.UpdateLLMConfig(LLMFullConfigRequest{
				AnthropicCompatible: map[string]ProviderConfigRequest{
					"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"test-model"}, AutoRetrySeconds: &v},
				},
			})
			if err == nil {
				t.Errorf("UpdateLLMConfig accepted auto_retry_seconds %d, want rejection", seconds)
			}
			f.configMu.RLock()
			got := f.config.LLM.AnthropicCompatible["gateway"].AutoRetrySeconds
			f.configMu.RUnlock()
			if got != 0 {
				t.Errorf("config mutated to auto_retry_seconds %d despite rejection", got)
			}
		})
	}
}

// TestUpdateLLMConfig_RejectsInvalidTimeoutClass pins the ADR-071 D3 trust
// boundary: an invalid timeout_class must be rejected here, because Save does
// not run validate() and a persisted bad value would fail the next Load, which
// rolls the ENTIRE config back to defaults.
func TestUpdateLLMConfig_RejectsInvalidTimeoutClass(t *testing.T) {
	bad := "bogus"
	t.Run("openai_compatible", func(t *testing.T) {
		f, _, _ := newTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			OpenAICompatible: map[string]ProviderConfigRequest{
				"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"test-model"}, TimeoutClass: &bad},
			},
		})
		if err == nil {
			t.Fatal("UpdateLLMConfig accepted timeout_class \"bogus\", want rejection")
		}
		f.configMu.RLock()
		got := f.config.LLM.OpenAICompatible["lmstudio"].TimeoutClass
		f.configMu.RUnlock()
		if got != "" {
			t.Errorf("config mutated to timeout_class %q despite rejection", got)
		}
	})
	t.Run("anthropic_compatible", func(t *testing.T) {
		f, _, _ := newTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			AnthropicCompatible: map[string]ProviderConfigRequest{
				"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"test-model"}, TimeoutClass: &bad},
			},
		})
		if err == nil {
			t.Fatal("UpdateLLMConfig accepted timeout_class \"bogus\", want rejection")
		}
		f.configMu.RLock()
		got := f.config.LLM.AnthropicCompatible["gateway"].TimeoutClass
		f.configMu.RUnlock()
		if got != "" {
			t.Errorf("config mutated to timeout_class %q despite rejection", got)
		}
	})
}

// TestUpdateLLMConfig_RejectsDanglingDefaultOnProviderRemoval verifies that
// deleting the provider that owns an already-valid default model without a
// replacement is rejected before it can mutate memory, YAML, or the router.
func TestUpdateLLMConfig_RejectsDanglingDefaultOnProviderRemoval(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	// Seed a persisted, valid composite default whose provider is about to be
	// removed. A byte-for-byte YAML comparison catches an accidental save.
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: []string{"gpt-4"}},
	}
	f.config.LLM.DefaultModel = "lmstudio/gpt-4"
	if err := config.Save(f.config, cfgPath); err != nil {
		t.Fatalf("failed to save initial config: %v", err)
	}
	beforeYAML, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("failed to read initial config: %v", err)
	}

	err = f.UpdateLLMConfig(LLMFullConfigRequest{
		OpenAICompatible: map[string]ProviderConfigRequest{},
	})
	if err == nil {
		t.Fatal("expected dangling default replacement to be rejected")
	}
	if !strings.Contains(err.Error(), "default_model") {
		t.Errorf("UpdateLLMConfig(provider removal) error = %q, want diagnostic mentioning default_model", err)
	}

	if got := f.config.LLM.DefaultModel; got != "lmstudio/gpt-4" {
		t.Errorf("default_model after rejected provider removal = %q, want lmstudio/gpt-4", got)
	}
	if _, ok := f.config.LLM.OpenAICompatible["lmstudio"]; !ok {
		t.Error("openai_compatible provider was removed despite rejected update")
	}
	if mock.rebuildJudgeCalls != 0 {
		t.Errorf("RebuildJudge calls after rejected provider removal = %d, want 0", mock.rebuildJudgeCalls)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter calls after rejected provider removal = %d, want 0", mock.rebuildRouterCalls)
	}
	afterYAML, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("failed to read config after rejected update: %v", err)
	}
	if !slices.Equal(afterYAML, beforeYAML) {
		t.Error("config YAML changed after rejected provider removal")
	}
}

// TestUpdateLLMConfig_RejectsDanglingDefaultOnModelDisabled verifies that
// removing the model behind an existing default without a replacement is
// rejected atomically.
func TestUpdateLLMConfig_RejectsDanglingDefaultOnModelDisabled(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
	})
	if err == nil {
		t.Fatal("expected disabling the default model to be rejected")
	}
	if got := f.config.LLM.DefaultModel; got != "anthropic/claude-3-opus" {
		t.Errorf("default_model after rejected model replacement = %q, want claude-3-opus", got)
	}
	if got := f.config.LLM.Anthropic["anthropic"].Models; !slices.Equal(got, []string{"claude-3-opus"}) {
		t.Errorf("anthropic models after rejected model replacement = %v, want [claude-3-opus]", got)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter calls after rejected model replacement = %d, want 0", mock.rebuildRouterCalls)
	}
}

// TestUpdateLLMConfig_AcceptsReplacementDefaultWithNewModels verifies that a
// single request can replace an existing default and its backing models.
func TestUpdateLLMConfig_AcceptsReplacementDefaultWithNewModels(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "anthropic/claude-3-sonnet",
		Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig(replacement default) unexpected error: %v", err)
	}
	if got := f.config.LLM.DefaultModel; got != "anthropic/claude-3-sonnet" {
		t.Errorf("default_model after replacement = %q, want anthropic/claude-3-sonnet", got)
	}
	if got := f.config.LLM.Anthropic["anthropic"].Models; !slices.Equal(got, []string{"claude-3-sonnet"}) {
		t.Errorf("anthropic models after replacement = %v, want [claude-3-sonnet]", got)
	}
	if mock.rebuildJudgeCalls != 1 {
		t.Errorf("RebuildJudge calls after replacement = %d, want 1", mock.rebuildJudgeCalls)
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter calls after replacement = %d, want 1", mock.rebuildRouterCalls)
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to load persisted replacement config: %v", err)
	}
	if got := persisted.LLM.DefaultModel; got != "anthropic/claude-3-sonnet" {
		t.Errorf("persisted default_model after replacement = %q, want anthropic/claude-3-sonnet", got)
	}
}

// TestUpdateLLMConfig_AllowsInitialEmptyDefault verifies that first-run
// partial setup remains allowed until a user selects a default model.
func TestUpdateLLMConfig_AllowsInitialEmptyDefault(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config.LLM.DefaultModel = ""

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig(initial empty default) unexpected error: %v", err)
	}
	if got := f.config.LLM.DefaultModel; got != "" {
		t.Errorf("default_model after initial partial setup = %q, want empty", got)
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter calls for initial partial setup = %d, want 1", mock.rebuildRouterCalls)
	}
}

// TestUpdateLLMConfig_PreservesDefaultWhenStillResolvable ensures the
// re-validation step does NOT clear a default that still resolves (e.g. when
// only API keys change), guarding against a regression that wipes valid state.
func TestUpdateLLMConfig_PreservesDefaultWhenStillResolvable(t *testing.T) {
	f, _, _ := newTestAPI(t)
	want := f.config.LLM.DefaultModel

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{"anthropic": {APIKey: "sk-new", Models: &[]string{"claude-3-opus"}}},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if f.config.LLM.DefaultModel != want {
		t.Errorf("default_model = %q, want %q (should be preserved)", f.config.LLM.DefaultModel, want)
	}
}

// --- GetModelConfig ---

func TestGetModelConfig_KnownModelNoOverride(t *testing.T) {
	f, _, _ := newTestAPI(t)

	// gpt-4o is a stable built-in entry: ContextWindow=128000, OutputLimit=16384.
	resp, err := f.GetModelConfig("gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.HasOverride {
		t.Error("expected HasOverride=false for a model with no config entry")
	}
	if resp.ContextWindow != 128000 {
		t.Errorf("ContextWindow = %d, want 128000", resp.ContextWindow)
	}
	if resp.OutputLimit != 16384 {
		t.Errorf("OutputLimit = %d, want 16384", resp.OutputLimit)
	}
	if resp.DefaultContextWindow != 128000 {
		t.Errorf("DefaultContextWindow = %d, want 128000", resp.DefaultContextWindow)
	}
	if resp.DefaultOutputLimit != 16384 {
		t.Errorf("DefaultOutputLimit = %d, want 16384", resp.DefaultOutputLimit)
	}
}

func TestGetModelConfig_UnknownModel(t *testing.T) {
	f, _, _ := newTestAPI(t)

	resp, err := f.GetModelConfig("acme-unknown-model-xyz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unknown model → fallback defaults (128000/32768), both effective and default.
	if resp.ContextWindow != 128000 {
		t.Errorf("ContextWindow = %d, want fallback 128000", resp.ContextWindow)
	}
	if resp.OutputLimit != 32768 {
		t.Errorf("OutputLimit = %d, want fallback 32768", resp.OutputLimit)
	}
}

func TestGetModelConfig_WithOverride(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// Seed a partial override: only context window set, output limit 0 = inherit.
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {ContextWindow: 200000, OutputLimit: 0},
	}

	resp, err := f.GetModelConfig("gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !resp.HasOverride {
		t.Error("expected HasOverride=true when a config entry exists")
	}
	// Effective context window is the override value.
	if resp.ContextWindow != 200000 {
		t.Errorf("ContextWindow = %d, want override 200000", resp.ContextWindow)
	}
	// Output limit 0 inherits the built-in default (16384).
	if resp.OutputLimit != 16384 {
		t.Errorf("OutputLimit = %d, want inherited default 16384", resp.OutputLimit)
	}
	// Defaults are still the built-in values.
	if resp.DefaultContextWindow != 128000 || resp.DefaultOutputLimit != 16384 {
		t.Errorf("defaults = %d/%d, want 128000/16384", resp.DefaultContextWindow, resp.DefaultOutputLimit)
	}
}

func TestGetModelConfig_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	if _, err := f.GetModelConfig("gpt-4o"); err == nil {
		t.Fatal("expected error when config is nil")
	}
}

// --- GetBuiltinModelNames ---

func TestGetBuiltinModelNames(t *testing.T) {
	f, _, _ := newTestAPI(t)

	names := f.GetBuiltinModelNames()
	if len(names) == 0 {
		t.Fatal("expected a non-empty list of built-in model names")
	}
	if !slices.IsSorted(names) {
		t.Errorf("built-in model names are not sorted: first=%q last=%q", names[0], names[len(names)-1])
	}
	// gpt-4o is a stable built-in registry entry (llm.makeBuiltInRegistry).
	if !slices.Contains(names, "gpt-4o") {
		t.Error(`expected "gpt-4o" in the built-in model list`)
	}
	// Registry keys are bare model ids — no entry may be empty.
	for _, n := range names {
		if n == "" {
			t.Error("found an empty model name in the built-in list")
		}
	}
}

// --- SetModelConfig ---

func TestSetModelConfig_BothFieldsNonDefault(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 200000,
		OutputLimit:   99999,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// In-memory override stores both values.
	override, ok := f.config.LLM.Models["gpt-4o"]
	if !ok {
		t.Fatal("expected gpt-4o override entry after set")
	}
	if override.ContextWindow != 200000 {
		t.Errorf("ContextWindow = %d, want 200000", override.ContextWindow)
	}
	if override.OutputLimit != 99999 {
		t.Errorf("OutputLimit = %d, want 99999", override.OutputLimit)
	}

	// Router was rebuilt so the override takes effect.
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// Persisted to disk: re-read and verify field-level values.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
	got, ok := reloaded.LLM.Models["gpt-4o"]
	if !ok {
		t.Fatal("expected gpt-4o override in persisted config")
	}
	if got.ContextWindow != 200000 || got.OutputLimit != 99999 {
		t.Errorf("persisted override = %+v, want {200000 99999}", got)
	}
}

// TestSetModelConfig_RejectsContextWindowAboveCeiling pins the upper bound:
// config.validate() refuses a context_window above MaxModelContextWindow at
// LOAD time, but Save does not validate — so an out-of-range value persisted
// here would only surface on the next launch, where the failed validation
// discards the whole config and the next save overwrites it with defaults
// (total data loss). The RPC is the enforcement boundary and must refuse.
func TestSetModelConfig_RejectsContextWindowAboveCeiling(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: config.MaxModelContextWindow + 1,
		OutputLimit:   4096,
	})
	if err == nil {
		t.Fatal("expected an out-of-ceiling context window to be rejected")
	}
	if !strings.Contains(err.Error(), "context window") {
		t.Errorf("error %q does not name the offending field", err.Error())
	}

	// Nothing was stored in memory...
	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("the rejected override was stored in memory")
	}
	// ...nor persisted: a rejected save must not create or rewrite the file
	// (the harness starts with no config.yaml on disk).
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Error("the rejected save touched the persisted config file")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times after a rejection, want 0", mock.rebuildRouterCalls)
	}
}

// TestSetModelConfig_RejectsNonPositiveContextWindow pins the lower bound of
// the same boundary: the RPC range is the conjunction of the positive-int
// guard (ContextWindow/OutputLimit < 1) and the MaxModelContextWindow
// ceiling, i.e. [1, Max] — strictly tighter than the load-time validator's
// [0, Max] (0 = unset/inherit is a legal STORED value but not a meaningful
// request value; the dialog always sends concrete positive ints). A negative
// window therefore cannot reach the persisted config, the router rebuild, or
// the context-fill arithmetic through this boundary.
func TestSetModelConfig_RejectsNonPositiveContextWindow(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	for name, req := range map[string]ModelConfigRequest{
		"negative context window": {ContextWindow: -1, OutputLimit: 4096},
		"zero context window":     {ContextWindow: 0, OutputLimit: 4096},
		"negative output limit":   {ContextWindow: 128000, OutputLimit: -1},
	} {
		err := f.SetModelConfig("gpt-4o", req)
		if err == nil {
			t.Fatalf("%s: expected a non-positive window to be rejected", name)
		}
		if !strings.Contains(err.Error(), "positive integers") {
			t.Errorf("%s: error %q does not name the positive-int guard", name, err.Error())
		}
	}

	// Nothing was stored in memory...
	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("a rejected override was stored in memory")
	}
	// ...nor persisted...
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Error("a rejected save touched the persisted config file")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times after rejections, want 0", mock.rebuildRouterCalls)
	}
}

func TestSetModelConfig_PartialOverrideOmitsDefaultField(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	// Set only output limit to a non-default value; context window equals the
	// built-in default (128000) so it must be stored as 0 / omitted.
	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 128000, // == built-in default → stored as 0
		OutputLimit:   50000,  // != default → stored
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	override := f.config.LLM.Models["gpt-4o"]
	if override.ContextWindow != 0 {
		t.Errorf("ContextWindow = %d, want 0 (default omitted)", override.ContextWindow)
	}
	if override.OutputLimit != 50000 {
		t.Errorf("OutputLimit = %d, want 50000", override.OutputLimit)
	}

	// Persisted file reflects the omission: context_window absent, only
	// output_limit present.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
	got := reloaded.LLM.Models["gpt-4o"]
	if got.ContextWindow != 0 {
		t.Errorf("persisted ContextWindow = %d, want 0 (omitempty)", got.ContextWindow)
	}
	if got.OutputLimit != 50000 {
		t.Errorf("persisted OutputLimit = %d, want 50000", got.OutputLimit)
	}
}

func TestSetModelConfig_AllDefaultsRemovesEntry(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	// Seed an existing override that will be cleared.
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {ContextWindow: 200000, OutputLimit: 99999},
	}

	// Setting both fields to the built-in default must remove the entry.
	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 128000,
		OutputLimit:   16384,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("expected gpt-4o override entry removed when all fields match defaults")
	}

	// Persisted file no longer contains the model key.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
	if _, ok := reloaded.LLM.Models["gpt-4o"]; ok {
		t.Error("expected gpt-4o override absent from persisted config")
	}
}

// request_timeout is a hand-edited config.yaml key (ADR-071 D5) with no editor
// in the Configure dialog, so SetModelConfig must carry the persisted value
// through: both when another field changes, and when it is the entry's ONLY
// field (the "everything matches the default" branch would otherwise delete the
// whole entry).
func TestSetModelConfig_PreservesRequestTimeout(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {RequestTimeout: 900},
	}

	// A save that matches every editable default must keep the entry: the
	// request_timeout override is still set.
	if err := f.SetModelConfig("gpt-4o", ModelConfigRequest{ContextWindow: 128000, OutputLimit: 16384}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got, ok := f.config.LLM.Models["gpt-4o"]
	if !ok {
		t.Fatal("an entry carrying only request_timeout was deleted")
	}
	if got.RequestTimeout != 900 {
		t.Fatalf("request_timeout = %d, want 900", got.RequestTimeout)
	}

	// A save that changes another field must also keep request_timeout.
	if err := f.SetModelConfig("gpt-4o", ModelConfigRequest{ContextWindow: 64000, OutputLimit: 4096}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	got = f.config.LLM.Models["gpt-4o"]
	if got.RequestTimeout != 900 || got.ContextWindow != 64000 {
		t.Fatalf("entry = %+v, want request_timeout 900 preserved with context_window 64000", got)
	}
}

func TestSetModelConfig_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{ContextWindow: 200000})
	if err == nil {
		t.Fatal("expected error when config is nil")
	}
}

func TestSetModelConfig_RejectsNonPositiveValues(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	// Both fields are independently validated: a zero/negative on either is
	// rejected before any mutation or persistence happens.
	for _, tc := range []struct {
		name string
		req  ModelConfigRequest
	}{
		{"zero context window", ModelConfigRequest{ContextWindow: 0, OutputLimit: 4096}},
		{"negative context window", ModelConfigRequest{ContextWindow: -1, OutputLimit: 4096}},
		{"zero output limit", ModelConfigRequest{ContextWindow: 128000, OutputLimit: 0}},
		{"negative output limit", ModelConfigRequest{ContextWindow: 128000, OutputLimit: -5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.SetModelConfig("gpt-4o", tc.req)
			if err == nil {
				t.Fatal("expected error for non-positive model config value")
			}
		})
	}

	// Nothing was mutated, persisted, or rebuilt.
	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("expected no override entry written on validation failure")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

// --- Metadata fields (TokenizerType / Family / Protocol / Capabilities) ---

func TestGetModelConfig_KnownModelReturnsBuiltInMetadata(t *testing.T) {
	f, _, _ := newTestAPI(t)

	resp, err := f.GetModelConfig("gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// gpt-4o built-in: tok=tiktoken/o200k_base, family=openai_flagship,
	// protocol=chat_completions (detected), caps={Attachment, Temperature, ToolCall}.
	if resp.TokenizerType != "tiktoken/o200k_base" {
		t.Errorf("TokenizerType = %q, want tiktoken/o200k_base", resp.TokenizerType)
	}
	if resp.Family != "openai_flagship" {
		t.Errorf("Family = %q, want openai_flagship", resp.Family)
	}
	if resp.Protocol != "chat_completions" {
		t.Errorf("Protocol = %q, want chat_completions", resp.Protocol)
	}
	if !resp.Capabilities.Attachment || resp.Capabilities.Reasoning ||
		!resp.Capabilities.Temperature || !resp.Capabilities.ToolCall {
		t.Errorf("Capabilities = %+v, want {Attachment Temperature ToolCall}", resp.Capabilities)
	}
	// Defaults mirror effective (no override).
	if resp.DefaultTokenizerType != resp.TokenizerType {
		t.Errorf("DefaultTokenizerType = %q, want %q", resp.DefaultTokenizerType, resp.TokenizerType)
	}
	if resp.DefaultFamily != resp.Family {
		t.Errorf("DefaultFamily = %q, want %q", resp.DefaultFamily, resp.Family)
	}
}

func TestGetModelConfig_UnknownModelSurfacesDetectedMetadata(t *testing.T) {
	f, _, _ := newTestAPI(t)

	resp, err := f.GetModelConfig("acme-unknown-model-xyz")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	// Unknown model → fallback defaults + detected family ("default") and
	// protocol ("chat_completions").
	if resp.TokenizerType != "approximate" {
		t.Errorf("TokenizerType = %q, want approximate", resp.TokenizerType)
	}
	if resp.Family != "default" {
		t.Errorf("Family = %q, want default (detected)", resp.Family)
	}
	if resp.Protocol != "chat_completions" {
		t.Errorf("Protocol = %q, want chat_completions (detected)", resp.Protocol)
	}
}

func TestGetModelConfig_ProtocolOverrideMatchingDefault(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {Protocol: "chat_completions"},
	}

	resp, err := f.GetModelConfig("gpt-4o")
	if err != nil {
		t.Fatal(err)
	}
	if !resp.HasProtocolOverride || resp.Protocol != resp.DefaultProtocol {
		t.Errorf("GetModelConfig(gpt-4o) = %q (default %q), explicit %t; want explicit factory protocol", resp.Protocol, resp.DefaultProtocol, resp.HasProtocolOverride)
	}
}

func TestGetModelConfig_WithMetadataOverride(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// Override tokenizer, family, protocol, and capabilities.
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {
			TokenizerType: "approximate",
			Family:        "anthropic",
			Protocol:      "anthropic",
			Capabilities:  &llm.ModelCapabilities{Attachment: false, Reasoning: true, Temperature: false, ToolCall: false},
		},
	}

	resp, err := f.GetModelConfig("gpt-4o")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if resp.TokenizerType != "approximate" {
		t.Errorf("TokenizerType = %q, want override approximate", resp.TokenizerType)
	}
	if resp.Family != "anthropic" {
		t.Errorf("Family = %q, want override anthropic", resp.Family)
	}
	if resp.Protocol != "anthropic" {
		t.Errorf("Protocol = %q, want override anthropic", resp.Protocol)
	}
	if resp.Capabilities.Reasoning != true || resp.Capabilities.Attachment != false {
		t.Errorf("Capabilities = %+v, want {Reasoning}", resp.Capabilities)
	}
	// Defaults still the built-in values.
	if resp.DefaultTokenizerType != "tiktoken/o200k_base" {
		t.Errorf("DefaultTokenizerType = %q, want tiktoken/o200k_base", resp.DefaultTokenizerType)
	}
}

func TestSetModelConfig_MetaDataFieldsNonDefault(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 128000, // == default → omitted
		OutputLimit:   16384,  // == default → omitted
		TokenizerType: "approximate",
		Family:        "mistral",
		Protocol:      "responses",
		Capabilities:  &llm.ModelCapabilities{Attachment: false, Reasoning: false, Temperature: false, ToolCall: true},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	override := f.config.LLM.Models["gpt-4o"]
	if override.ContextWindow != 0 || override.OutputLimit != 0 {
		t.Errorf("CW/OL = %d/%d, want 0/0 (defaults omitted)", override.ContextWindow, override.OutputLimit)
	}
	if override.TokenizerType != "approximate" {
		t.Errorf("TokenizerType = %q, want approximate", override.TokenizerType)
	}
	if override.Family != "mistral" {
		t.Errorf("Family = %q, want mistral", override.Family)
	}
	if override.Protocol != "responses" {
		t.Errorf("Protocol = %q, want responses", override.Protocol)
	}
	if override.Capabilities == nil {
		t.Fatal("expected non-nil Capabilities override")
	}
	if override.Capabilities.ToolCall != true || override.Capabilities.Attachment != false {
		t.Errorf("Capabilities = %+v, want {ToolCall}", *override.Capabilities)
	}

	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// Persisted round-trip.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to reload config: %v", err)
	}
	got := reloaded.LLM.Models["gpt-4o"]
	if got.TokenizerType != "approximate" {
		t.Errorf("persisted TokenizerType = %q, want approximate", got.TokenizerType)
	}
	if got.Family != "mistral" {
		t.Errorf("persisted Family = %q, want mistral", got.Family)
	}
	if got.Protocol != "responses" {
		t.Errorf("persisted Protocol = %q, want responses", got.Protocol)
	}
	if got.Capabilities == nil {
		t.Fatal("expected persisted non-nil Capabilities")
	}
}

func TestSetModelConfig_MetaDataFieldsDefaultOmitted(t *testing.T) {
	f, _, _ := newTestAPI(t)

	// Send the built-in default values for the metadata fields → they must
	// NOT be stored (sentinel "" / nil = inherit default).
	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 200000,                                                                                        // != default → stored
		OutputLimit:   16384,                                                                                         // == default → omitted
		TokenizerType: "tiktoken/o200k_base",                                                                         // == default → omitted
		Family:        "openai_flagship",                                                                             // == default → omitted
		Capabilities:  &llm.ModelCapabilities{Attachment: true, Reasoning: false, Temperature: true, ToolCall: true}, // == default → omitted
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	override := f.config.LLM.Models["gpt-4o"]
	if override.TokenizerType != "" {
		t.Errorf("TokenizerType = %q, want \"\" (default omitted)", override.TokenizerType)
	}
	if override.Family != "" {
		t.Errorf("Family = %q, want \"\" (default omitted)", override.Family)
	}
	if override.Protocol != "" {
		t.Errorf("Protocol = %q, want \"\" (default omitted)", override.Protocol)
	}
	if override.Capabilities != nil {
		t.Errorf("Capabilities = %+v, want nil (default omitted)", override.Capabilities)
	}
	// Only context window differs.
	if override.ContextWindow != 200000 {
		t.Errorf("ContextWindow = %d, want 200000", override.ContextWindow)
	}
}

func TestSetModelConfig_RejectsInvalidEnumValues(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	for _, tc := range []struct {
		name string
		req  ModelConfigRequest
	}{
		{"invalid tokenizer", ModelConfigRequest{
			ContextWindow: 128000, OutputLimit: 16384, TokenizerType: "bogus-tok",
		}},
		{"invalid family", ModelConfigRequest{
			ContextWindow: 128000, OutputLimit: 16384, Family: "bogus-family",
		}},
		{"invalid protocol", ModelConfigRequest{
			ContextWindow: 128000, OutputLimit: 16384, Protocol: "bogus-proto",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := f.SetModelConfig("gpt-4o", tc.req)
			if err == nil {
				t.Fatal("expected error for invalid enum value")
			}
		})
	}

	// Nothing was mutated or rebuilt.
	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("expected no override entry on validation failure")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

func TestSetModelConfig_AllMetadataDefaultsRemovesEntry(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// Seed an entry with metadata overrides, including a factory-valued pin.
	f.config.LLM.Models = map[string]config.ModelOverride{
		"gpt-4o": {TokenizerType: "approximate", Family: "mistral", Protocol: "chat_completions"},
	}

	// Reset sends an empty protocol to inherit.
	err := f.SetModelConfig("gpt-4o", ModelConfigRequest{
		ContextWindow: 128000,
		OutputLimit:   16384,
		TokenizerType: "tiktoken/o200k_base",
		Family:        "openai_flagship",
		Capabilities:  &llm.ModelCapabilities{Attachment: true, Reasoning: false, Temperature: true, ToolCall: true},
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if _, ok := f.config.LLM.Models["gpt-4o"]; ok {
		t.Error("expected gpt-4o override removed when all fields match defaults")
	}
}

func TestSetModelConfig_FactoryProtocolPinRoundTrip(t *testing.T) {
	f, _, path := newTestAPI(t)
	const model = "gpt-4o"
	cfg, err := f.GetModelConfig(model)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DefaultProtocol == "" {
		t.Fatalf("GetModelConfig(%q) returned an empty factory protocol", model)
	}
	req := ModelConfigRequest{
		ContextWindow: cfg.DefaultContextWindow,
		OutputLimit:   cfg.DefaultOutputLimit,
	}
	for _, step := range []struct {
		name     string
		protocol string
	}{
		{name: "accept factory-valued suggestion", protocol: cfg.DefaultProtocol},
		{name: "save existing pin", protocol: cfg.DefaultProtocol},
		{name: "reset to inheritance"},
	} {
		t.Run(step.name, func(t *testing.T) {
			req.Protocol = step.protocol
			if err := f.SetModelConfig(model, req); err != nil {
				t.Fatalf("SetModelConfig(%q, protocol=%q): %v", model, req.Protocol, err)
			}
			reloaded, err := config.Load(path)
			if err != nil {
				t.Fatalf("reload config: %v", err)
			}
			f.config = reloaded
			got, err := f.GetModelConfig(model)
			if err != nil {
				t.Fatal(err)
			}
			wantPin := req.Protocol != ""
			if got.Protocol != cfg.DefaultProtocol || got.HasProtocolOverride != wantPin || got.HasOverride != wantPin {
				t.Errorf("GetModelConfig(%q) after reload: protocol=%q, protocol override=%v, entry=%v; want %q, %v, %v",
					model, got.Protocol, got.HasProtocolOverride, got.HasOverride, cfg.DefaultProtocol, wantPin, wantPin)
			}
		})
	}
}

// --- UpdateSearchSettings ---

func TestUpdateSearchSettings_PersistsAndRebuilds(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	err := f.UpdateSearchSettings(SearchSettingsRequest{Provider: "exa", APIKey: "key"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.updateSearchToolCalls != 1 {
		t.Errorf("UpdateSearchTool called %d times, want 1", mock.updateSearchToolCalls)
	}
	if f.config.Search.Provider != "exa" {
		t.Errorf("provider = %q, want exa", f.config.Search.Provider)
	}
}

// TestUpdateSearchSettings_SearxngSeedsDefaultBaseURL verifies that selecting
// the searxng provider with an empty instance URL seeds the sensible
// local-instance default (mirroring config.ApplyDefaults), rebuilds the web
// search tool, and serves the value back through GetConfig.
func TestUpdateSearchSettings_SearxngSeedsDefaultBaseURL(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	err := f.UpdateSearchSettings(SearchSettingsRequest{Provider: "searxng", BaseURL: ""})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.updateSearchToolCalls != 1 {
		t.Errorf("UpdateSearchTool called %d times, want 1", mock.updateSearchToolCalls)
	}
	if got := f.config.Search.BaseURL; got != websearch.DefaultSearxngBaseURL {
		t.Errorf("base_url = %q, want the default %q", got, websearch.DefaultSearxngBaseURL)
	}
	if got := f.GetConfig().Search.BaseURL; got != websearch.DefaultSearxngBaseURL {
		t.Errorf("GetConfig().search.base_url = %q, want the default %q", got, websearch.DefaultSearxngBaseURL)
	}
}

// TestUpdateSearchSettings_SearxngInvalidBaseURLRejected verifies a malformed
// instance URL is rejected BEFORE any mutation or rebuild: the error names
// search.base_url, the in-memory config is untouched, and the web search tool
// is not rebuilt.
func TestUpdateSearchSettings_SearxngInvalidBaseURLRejected(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	err := f.UpdateSearchSettings(SearchSettingsRequest{Provider: "searxng", BaseURL: "not a url"})
	if err == nil {
		t.Fatal("expected an error for a malformed searxng base_url, got nil")
	}
	if !strings.Contains(err.Error(), "search.base_url") {
		t.Errorf("error = %q, want it to name search.base_url", err.Error())
	}
	if mock.updateSearchToolCalls != 0 {
		t.Errorf("UpdateSearchTool called %d times, want 0 (validation must precede the rebuild)", mock.updateSearchToolCalls)
	}
	if f.config.Search.Provider != "tavily" || f.config.Search.BaseURL != "" {
		t.Errorf("config mutated on a rejected request: provider=%q base_url=%q, want tavily/empty", f.config.Search.Provider, f.config.Search.BaseURL)
	}
}

// --- UpdateVectorIndexSettings ---

// TestUpdateVectorIndexSettings_PersistsAndRoundTrips verifies that a valid
// update mutates the in-memory config, survives a Load round-trip from disk,
// and is served back by GetConfig's vector_index block.
func TestUpdateVectorIndexSettings_PersistsAndRoundTrips(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	err := f.UpdateVectorIndexSettings(VectorIndexSettingsResponse{
		ExecutionProvider: config.VectorIndexProviderCUDA,
		DeviceID:          2,
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// In-memory state applied.
	if got := f.config.VectorIndex.ExecutionProvider; got != config.VectorIndexProviderCUDA {
		t.Errorf("in-memory execution_provider = %q, want %q", got, config.VectorIndexProviderCUDA)
	}
	if got := f.config.VectorIndex.DeviceID; got != 2 {
		t.Errorf("in-memory device_id = %d, want 2", got)
	}

	// Persisted file round-trips through Load.
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to reload persisted config: %v", err)
	}
	if got := reloaded.VectorIndex.ExecutionProvider; got != config.VectorIndexProviderCUDA {
		t.Errorf("persisted execution_provider = %q, want %q", got, config.VectorIndexProviderCUDA)
	}
	if got := reloaded.VectorIndex.DeviceID; got != 2 {
		t.Errorf("persisted device_id = %d, want 2", got)
	}

	// GetConfig exposes the vector_index block.
	resp := f.GetConfig()
	if got := resp.VectorIndex.ExecutionProvider; got != config.VectorIndexProviderCUDA {
		t.Errorf("GetConfig execution_provider = %q, want %q", got, config.VectorIndexProviderCUDA)
	}
	if got := resp.VectorIndex.DeviceID; got != 2 {
		t.Errorf("GetConfig device_id = %d, want 2", got)
	}
}

// TestUpdateVectorIndexSettings_AcceptsEveryValidProvider pins the RPC-level
// acceptance of every valid execution_provider value — openvino and coreml
// follow the same contract as cuda (same validation point, same persistence),
// only the names differ. Each accepted value must land in the in-memory
// config; the full round-trip is pinned separately for cuda. The set must
// mirror the load-time validate() enum — a value load accepts but this RPC
// rejects would make the settings UI unable to save its own option.
func TestUpdateVectorIndexSettings_AcceptsEveryValidProvider(t *testing.T) {
	f, _, _ := newTestAPI(t)

	for _, p := range []string{
		config.VectorIndexProviderAuto,
		config.VectorIndexProviderCPU,
		config.VectorIndexProviderCUDA,
		config.VectorIndexProviderOpenVINO,
		config.VectorIndexProviderCoreML,
		config.VectorIndexProviderDirectML,
	} {
		if err := f.UpdateVectorIndexSettings(VectorIndexSettingsResponse{
			ExecutionProvider: p,
			DeviceID:          0,
		}); err != nil {
			t.Errorf("UpdateVectorIndexSettings(%q) error = %v, want nil", p, err)
			continue
		}
		if got := f.config.VectorIndex.ExecutionProvider; got != p {
			t.Errorf("in-memory execution_provider = %q, want %q", got, p)
		}
	}
}

// TestUpdateVectorIndexSettings_InvalidValuesRejectedBeforeWrite verifies
// that an invalid provider or a negative device id is rejected BEFORE any
// mutation or disk write: the in-memory config keeps its prior values and
// the persisted file remains loadable with those prior values (a restart
// can never brick the app on a rejected request).
func TestUpdateVectorIndexSettings_InvalidValuesRejectedBeforeWrite(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	// Seed a known-good persisted state first.
	if err := f.UpdateVectorIndexSettings(VectorIndexSettingsResponse{
		ExecutionProvider: config.VectorIndexProviderCPU,
		DeviceID:          1,
	}); err != nil {
		t.Fatalf("failed to seed valid state: %v", err)
	}

	tests := []struct {
		name     string
		req      VectorIndexSettingsResponse
		wantPart string
	}{
		{
			name:     "unknown provider",
			req:      VectorIndexSettingsResponse{ExecutionProvider: "tpu", DeviceID: 1},
			wantPart: "vector_index.execution_provider",
		},
		{
			name:     "empty provider",
			req:      VectorIndexSettingsResponse{ExecutionProvider: "", DeviceID: 1},
			wantPart: "vector_index.execution_provider",
		},
		{
			name:     "negative device id",
			req:      VectorIndexSettingsResponse{ExecutionProvider: config.VectorIndexProviderCUDA, DeviceID: -1},
			wantPart: "vector_index.device_id",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := f.UpdateVectorIndexSettings(tt.req)
			if err == nil {
				t.Fatal("expected error for invalid settings")
			}
			if !strings.Contains(err.Error(), tt.wantPart) {
				t.Errorf("error %q does not mention %q", err.Error(), tt.wantPart)
			}

			// In-memory state untouched.
			if got := f.config.VectorIndex.ExecutionProvider; got != config.VectorIndexProviderCPU {
				t.Errorf("in-memory execution_provider mutated to %q, want %q", got, config.VectorIndexProviderCPU)
			}
			if got := f.config.VectorIndex.DeviceID; got != 1 {
				t.Errorf("in-memory device_id mutated to %d, want 1", got)
			}

			// Persisted file still loads cleanly with the prior values.
			reloaded, loadErr := config.Load(cfgPath)
			if loadErr != nil {
				t.Fatalf("persisted config no longer loadable after rejected update: %v", loadErr)
			}
			if got := reloaded.VectorIndex.ExecutionProvider; got != config.VectorIndexProviderCPU {
				t.Errorf("persisted execution_provider = %q, want %q (unchanged)", got, config.VectorIndexProviderCPU)
			}
			if got := reloaded.VectorIndex.DeviceID; got != 1 {
				t.Errorf("persisted device_id = %d, want 1 (unchanged)", got)
			}
		})
	}
}

func TestUpdateVectorIndexSettings_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	err := f.UpdateVectorIndexSettings(VectorIndexSettingsResponse{
		ExecutionProvider: config.VectorIndexProviderCPU,
	})
	if err == nil {
		t.Fatal("expected error when config is nil")
	}
}

// --- UpdateProxySettings ---

func TestUpdateProxySettings_PersistsAndRebuilds(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	err := f.UpdateProxySettings(ProxySettingsRequest{
		Enabled: true,
		URL:     "http://proxy:3128",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.rebuildProxyCalls != 1 {
		t.Errorf("RebuildProxy called %d times, want 1", mock.rebuildProxyCalls)
	}
	if !f.config.Proxy.Enabled {
		t.Error("Proxy.Enabled not set")
	}
}

func TestUpdateProxySettings_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: true})
	if err == nil {
		t.Fatal("expected error when config is nil")
	}
}

// TestUpdateProxySettings_MaskedURLPreserved verifies that round-tripping the
// masked proxy URL (proxy.MaskURL replaces the password with "***") does NOT
// overwrite the real, password-bearing URL. The frontend stores the displayed
// (masked) URL and sends it back when only another field is edited; without
// the preserve guard the real password would be silently replaced with "***".
func TestUpdateProxySettings_MaskedURLPreserved(t *testing.T) {
	f, _, _ := newTestAPI(t)
	const realURL = "http://user:secret@proxy.example.com:8080"
	f.config.Proxy.URL = realURL

	if err := f.UpdateProxySettings(ProxySettingsRequest{
		Enabled: true,
		URL:     proxy.MaskURL(realURL),
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if f.config.Proxy.URL != realURL {
		t.Errorf("proxy URL overwritten with masked value: got %q want %q", f.config.Proxy.URL, realURL)
	}
}

// TestUpdateProxySettings_NewURLApplied verifies a genuinely different URL is
// still applied (the preserve guard only skips the masked form).
func TestUpdateProxySettings_NewURLApplied(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.config.Proxy.URL = "http://user:secret@old.example.com:8080"
	const newURL = "http://user:newpass@proxy.example.com:3128"

	if err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: true, URL: newURL}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if f.config.Proxy.URL != newURL {
		t.Errorf("proxy URL not updated: got %q want %q", f.config.Proxy.URL, newURL)
	}
}

// TestUpdateProxySettings_EmptiedURLClearsTheProxy pins the clearing path:
// an empty incoming URL is NOT the masked round-trip form (MaskURL("") is ""),
// so it must clear the stored URL instead of being swallowed as
// "preserve the password-bearing value". Otherwise a user who clears the
// field keeps the old credentials persisted and dialing while the frontend
// reports the proxy inactive.
func TestUpdateProxySettings_EmptiedURLClearsTheProxy(t *testing.T) {
	f, _, _ := newTestAPI(t)
	const realURL = "http://user:secret@proxy.example.com:8080"
	f.config.Proxy.URL = realURL

	if err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: false, URL: ""}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if f.config.Proxy.URL != "" {
		t.Errorf("emptied proxy URL was not cleared: got %q, want \"\"", f.config.Proxy.URL)
	}

	// The cleared value is persisted too (the next load must not resurrect it).
	reloaded, err := config.Load(f.configPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if reloaded.Proxy.URL != "" {
		t.Errorf("persisted proxy URL = %q, want cleared", reloaded.Proxy.URL)
	}
}

// --- Per-provider proxy_url: masked serve + round-trip (ADR-179) ---

// TestGetConfig_MasksProviderProxyURL verifies that the per-provider proxy
// override is served through proxy.MaskURL in every one of the five provider
// families — credentials (the userinfo password) never leave the backend,
// the same discipline as the global proxy URL and the masked API key.
func TestGetConfig_MasksProviderProxyURL(t *testing.T) {
	f, _, _ := newTestAPI(t)
	const (
		httpRaw  = "http://user:secret@proxy.lan:3128"
		socksRaw = "socks5://user:secret@proxy.lan:1080"
	)
	f.configMu.Lock()
	anthroInst := f.config.LLM.Anthropic["anthropic"]
	anthroInst.ProxyURL = httpRaw
	f.config.LLM.Anthropic["anthropic"] = anthroInst
	f.config.LLM.ChatGPT = map[string]config.ChatGPTConfig{
		"gpt": {APIKey: "k", Models: []string{"gpt-5"}, ProxyURL: httpRaw},
	}
	f.config.LLM.Kimi = map[string]config.KimiConfig{
		"kimi": {APIKey: "k", Models: []string{"k2"}, ProxyURL: socksRaw},
	}
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {BaseURL: "http://localhost:1234/v1", APIKey: "k", Models: []string{"qwen3"}, ProxyURL: httpRaw},
	}
	f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"selfhost": {BaseURL: "http://localhost:8080/v1", APIKey: "k", Models: []string{"glm"}, ProxyURL: httpRaw},
	}
	f.configMu.Unlock()

	resp := f.GetConfig()
	for _, tc := range []struct {
		family string
		served string
		raw    string
	}{
		{"anthropic", resp.LLM.Anthropic["anthropic"].ProxyURL, httpRaw},
		{"chatgpt", resp.LLM.ChatGPT["gpt"].ProxyURL, httpRaw},
		{"kimi", resp.LLM.Kimi["kimi"].ProxyURL, socksRaw},
		{"openai_compatible", resp.LLM.OpenAICompatible["lmstudio"].ProxyURL, httpRaw},
		{"anthropic_compatible", resp.LLM.AnthropicCompatible["selfhost"].ProxyURL, httpRaw},
	} {
		if want := proxy.MaskURL(tc.raw); tc.served != want {
			t.Errorf("%s proxy_url served = %q, want the masked form %q", tc.family, tc.served, want)
		}
		if tc.served == tc.raw {
			t.Errorf("%s proxy_url served the raw credential-bearing URL", tc.family)
		}
		// The credential itself must never appear (MaskURL replaces the
		// password before url.String serializes it, so the mask lands
		// percent-encoded: %2A%2A%2A).
		if strings.Contains(tc.served, "secret") {
			t.Errorf("%s proxy_url served leaked the credential: %q", tc.family, tc.served)
		}
	}
}

// TestUpdateLLMConfig_MaskedProviderProxyURLPreserved verifies the masked
// round-trip on a typed instance: the UI drafts from GetConfig (which serves
// the *** mask) and sends the displayed URL back when only another field is
// edited — the save must keep the real, password-bearing URL, in memory and
// on disk. A crooked URL is still rejected fail-closed with a full rollback.
func TestUpdateLLMConfig_MaskedProviderProxyURLPreserved(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	const realURL = "http://user:secret@proxy.example.com:8080"
	f.configMu.Lock()
	anthroInst := f.config.LLM.Anthropic["anthropic"]
	anthroInst.ProxyURL = realURL
	f.config.LLM.Anthropic["anthropic"] = anthroInst
	f.configMu.Unlock()

	masked := f.GetConfig().LLM.Anthropic["anthropic"].ProxyURL
	if masked == realURL {
		t.Fatal("GetConfig served the raw credential-bearing proxy_url")
	}

	req := func(proxyURL *string) LLMFullConfigRequest {
		return LLMFullConfigRequest{
			DefaultModel: "anthropic/claude-3-opus",
			Anthropic: map[string]ProviderConfigRequest{
				"anthropic": {APIKey: maskedAPIKey, Models: &[]string{"claude-3-opus"}, ProxyURL: proxyURL},
			},
		}
	}
	if err := f.UpdateLLMConfig(req(&masked)); err != nil {
		t.Fatalf("UpdateLLMConfig with the masked round-trip: %v", err)
	}
	f.configMu.RLock()
	if got := f.config.LLM.Anthropic["anthropic"].ProxyURL; got != realURL {
		f.configMu.RUnlock()
		t.Fatalf("proxy_url overwritten with the masked form: got %q want %q", got, realURL)
	}
	f.configMu.RUnlock()

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.LLM.Anthropic["anthropic"].ProxyURL; got != realURL {
		t.Errorf("persisted proxy_url = %q, want %q", got, realURL)
	}

	// A crooked URL never commits — the boundary gate rejects the whole
	// save and the persisted value survives untouched.
	crooked := "ftp://proxy.lan:3128"
	if err := f.UpdateLLMConfig(req(&crooked)); err == nil {
		t.Fatal("UpdateLLMConfig accepted a proxy_url with a non-http/https/socks5 scheme")
	}
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	if got := f.config.LLM.Anthropic["anthropic"].ProxyURL; got != realURL {
		t.Errorf("proxy_url after a rejected save = %q, want %q (rollback)", got, realURL)
	}
}

// TestUpdateLLMConfig_EmptiedProviderProxyURLClears pins the clearing path on
// a compatible instance: an explicit "" is NOT the masked round-trip form
// (MaskURL("") is ""), so it must clear the override — the provider returns
// to the global proxy posture — instead of being swallowed as "preserve the
// password-bearing value".
func TestUpdateLLMConfig_EmptiedProviderProxyURLClears(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	seedProxyProvider(t, f, "http://user:secret@proxy.example.com:8080")

	cleared := ""
	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "lmstudio/qwen3-6",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"lmstudio": {BaseURL: "http://localhost:1234/v1", Models: &[]string{"qwen3-6"}, ProxyURL: &cleared},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	f.configMu.RLock()
	if got := f.config.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != "" {
		f.configMu.RUnlock()
		t.Fatalf("emptied proxy_url was not cleared: got %q, want \"\"", got)
	}
	f.configMu.RUnlock()

	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if got := reloaded.LLM.OpenAICompatible["lmstudio"].ProxyURL; got != "" {
		t.Errorf("persisted proxy_url = %q, want cleared", got)
	}
}

// TestResolveProxyURL pins the resolver contract: the pointer sentinel
// (nil = keep), the masked round-trip keep, and the explicit clear — the
// per-provider counterpart of TestResolveTLSFingerprint.
func TestResolveProxyURL(t *testing.T) {
	const persisted = "http://user:secret@proxy.lan:3128"
	masked := proxy.MaskURL(persisted)
	if masked == persisted {
		t.Fatalf("MaskURL must alter a credential-bearing URL: %q", persisted)
	}
	tests := []struct {
		name      string
		requested *string
		persisted string
		exists    bool
		want      string
	}{
		{"nil keeps persisted", nil, persisted, true, persisted},
		{"nil on a new provider yields empty", nil, "", false, ""},
		{"nil ignores a stale persisted value for a new provider", nil, persisted, false, ""},
		{"the masked round-trip keeps the persisted URL", strPtr(masked), persisted, true, persisted},
		{"a credential-free round-trip is an identity", strPtr("http://proxy.lan:3128"), "http://proxy.lan:3128", true, "http://proxy.lan:3128"},
		{"explicit empty clears", strPtr(""), persisted, true, ""},
		{"explicit empty on a new provider stays empty", strPtr(""), "", false, ""},
		{"explicit value wins", strPtr("socks5://proxy.lan:1080"), persisted, true, "socks5://proxy.lan:1080"},
		{"a hand-edited masked form applies verbatim", strPtr("http://user:***@other.lan:3128"), persisted, true, "http://user:***@other.lan:3128"},
		{"a masked form under a fresh name flows verbatim", strPtr(masked), "", false, masked},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveProxyURL(tc.requested, tc.persisted, tc.exists); got != tc.want {
				t.Errorf("resolveProxyURL = %q, want %q", got, tc.want)
			}
		})
	}
}

// --- UpdateSecuritySettings ---

// fullGroupPayload returns a COMPLETE seven-group payload (the contract
// UpdateSecuritySettings enforces: the map replaces the stored one, so every
// configurable group must be present) with the given overrides applied on
// top of safe defaults.
func fullGroupPayload(overrides map[string]GroupPolicyResponse) map[string]GroupPolicyResponse {
	groups := map[string]GroupPolicyResponse{
		config.ToolGroupExecute:     {Policy: config.GroupPolicyUserConfirm},
		config.ToolGroupLocalRead:   {Policy: config.GroupPolicyAllow},
		config.ToolGroupRemoteRead:  {Policy: config.GroupPolicyAllow},
		config.ToolGroupLocalWrite:  {Policy: config.GroupPolicyUserConfirm},
		config.ToolGroupLocalMCP:    {Policy: config.GroupPolicyUserConfirm},
		config.ToolGroupRemoteMCP:   {Policy: config.GroupPolicyUserConfirm},
		config.ToolGroupRemoteWrite: {Policy: config.GroupPolicyUserConfirm},
	}
	for name, g := range overrides {
		groups[name] = g
	}
	return groups
}

func TestUpdateSecuritySettings_AppliesGroups(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: fullGroupPayload(map[string]GroupPolicyResponse{
			config.ToolGroupExecute:    {Policy: config.GroupPolicyUserConfirm, Blocklist: []string{`rm\s+-rf`}},
			config.ToolGroupLocalWrite: {Policy: config.GroupPolicyDeny},
		}),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.updateSecPolicyCalls != 1 {
		t.Errorf("UpdateSecurityPolicies called %d times, want 1", mock.updateSecPolicyCalls)
	}
	got := f.config.Security.Groups[config.ToolGroupExecute]
	if got.Policy != config.GroupPolicyUserConfirm {
		t.Errorf("execute policy = %q, want user_confirm", got.Policy)
	}
	if len(got.Blocklist) != 1 || got.Blocklist[0] != `rm\s+-rf` {
		t.Errorf("execute blocklist = %v, want [rm\\s+-rf]", got.Blocklist)
	}
	if got := f.config.Security.Groups[config.ToolGroupLocalWrite].Policy; got != config.GroupPolicyDeny {
		t.Errorf("local_write policy = %q, want deny", got)
	}
	// The payload changed the execute blocklist, so the shell tool must be
	// re-registered for the edit to apply without a restart.
	if mock.updateShellBlocklistCalls != 1 {
		t.Errorf("UpdateShellBlocklist called %d times, want 1", mock.updateShellBlocklistCalls)
	}
}

// TestUpdateSecuritySettings_NoShellReregistrationWhenBlocklistUnchanged
// verifies that a policy-only update leaves the shell tool alone: the
// blocklist is compiled into the tool instance, so re-registration is
// reserved for actual blocklist edits.
func TestUpdateSecuritySettings_NoShellReregistrationWhenBlocklistUnchanged(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	before := f.config.Security.Groups[config.ToolGroupExecute].Blocklist

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: fullGroupPayload(map[string]GroupPolicyResponse{
			config.ToolGroupExecute:    {Policy: config.GroupPolicyAllow, Blocklist: before},
			config.ToolGroupLocalWrite: {Policy: config.GroupPolicyDeny},
		}),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.updateSecPolicyCalls != 1 {
		t.Errorf("UpdateSecurityPolicies called %d times, want 1", mock.updateSecPolicyCalls)
	}
	if mock.updateShellBlocklistCalls != 0 {
		t.Errorf("UpdateShellBlocklist called %d times, want 0 for an unchanged blocklist", mock.updateShellBlocklistCalls)
	}
}

// TestUpdateSecuritySettings_RejectsSystemGroup verifies the reserved system
// group cannot be configured from the UI (mirroring config-file validation)
// and that an invalid payload mutates nothing.
func TestUpdateSecuritySettings_RejectsSystemGroup(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	before := f.config.Security.Groups[config.ToolGroupExecute].Policy

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: map[string]GroupPolicyResponse{
			config.ToolGroupSystem: {Policy: config.GroupPolicyAllow},
		},
	})
	if err == nil {
		t.Fatal("expected error for the reserved system group")
	}
	if mock.updateSecPolicyCalls != 0 {
		t.Error("UpdateSecurityPolicies must not be called on an invalid payload")
	}
	if got := f.config.Security.Groups[config.ToolGroupExecute].Policy; got != before {
		t.Errorf("config mutated by a rejected payload: %q -> %q", before, got)
	}
}

// TestUpdateSecuritySettings_RejectsPartialGroups verifies the completeness
// contract: the groups map REPLACES the stored one, so a payload omitting a
// configurable group is rejected instead of silently weakening it (an
// omitted deny downgrades live to user_confirm; omitting execute would strip
// the live shell blocklist). The error must teach the missing group names.
func TestUpdateSecuritySettings_RejectsPartialGroups(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	// local_read is configured to deny — a partial update missing it must
	// not silently downgrade the live policy.
	f.config.Security.Groups[config.ToolGroupLocalRead] = config.GroupPolicyConfig{Policy: config.GroupPolicyDeny}
	before := f.config.Security.Groups

	groups := fullGroupPayload(nil)
	delete(groups, config.ToolGroupLocalRead) // omit one of the seven
	delete(groups, config.ToolGroupRemoteMCP) // omit another

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{Groups: groups})
	if err == nil {
		t.Fatal("expected error for a partial groups payload")
	}
	if !strings.Contains(err.Error(), "missing: local_read, remote_mcp") {
		t.Errorf("error %q should name the missing groups", err)
	}
	if mock.updateSecPolicyCalls != 0 || mock.updateShellBlocklistCalls != 0 {
		t.Error("no builder method may run for a rejected payload")
	}
	if got := f.config.Security.Groups[config.ToolGroupLocalRead].Policy; got != config.GroupPolicyDeny {
		t.Errorf("local_read policy downgraded by rejected payload: got %q, want deny", got)
	}
	if len(f.config.Security.Groups) != len(before) {
		t.Errorf("group set mutated by rejected payload: got %d groups, want %d", len(f.config.Security.Groups), len(before))
	}
}

// TestUpdateSecuritySettings_ExplicitEmptyBlocklistStaysEmpty verifies that
// clearing the blocklist in the UI is an intentional choice: an explicit
// empty list is stored verbatim as a non-nil empty list. No shell
// re-registration fires: nil (unset) and [] both mean "no patterns", so
// toggling between them is not a real change — only a pattern edit is.
func TestUpdateSecuritySettings_ExplicitEmptyBlocklistStaysEmpty(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: fullGroupPayload(map[string]GroupPolicyResponse{
			config.ToolGroupExecute: {Policy: config.GroupPolicyUserConfirm, Blocklist: []string{}},
		}),
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	stored := f.config.Security.Groups[config.ToolGroupExecute].Blocklist
	if stored == nil || len(stored) != 0 {
		t.Errorf("explicit empty blocklist must persist as a non-nil empty list, got %v (nil=%t)", stored, stored == nil)
	}
	if mock.updateShellBlocklistCalls != 0 {
		t.Errorf("UpdateShellBlocklist called %d times, want 0 (nil and [] both mean no patterns)", mock.updateShellBlocklistCalls)
	}
	if got := f.GetSecuritySettings().Groups[config.ToolGroupExecute].Blocklist; len(got) != 0 {
		t.Errorf("GetSecuritySettings execute blocklist = %v, want empty", got)
	}
}

// TestSecuritySettings_ExplicitEmptyBlocklistRoundTrip verifies that an
// explicitly emptied execute blocklist survives a get -> update -> get
// cycle: the response encodes [] (not an omitted field), the echoed update
// stores a non-nil empty list, and the effective blocklist stays empty.
// This is exactly the settings-UI pattern — every save echoes
// GetSecuritySettings output back into UpdateSecuritySettings.
func TestSecuritySettings_ExplicitEmptyBlocklistRoundTrip(t *testing.T) {
	f, _, _ := newTestAPI(t)
	if err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: fullGroupPayload(map[string]GroupPolicyResponse{
			config.ToolGroupExecute: {Policy: config.GroupPolicyUserConfirm, Blocklist: []string{}},
		}),
	}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	echo := f.GetSecuritySettings()
	got := echo.Groups[config.ToolGroupExecute].Blocklist
	if got == nil || len(got) != 0 {
		t.Fatalf("get must report an explicit empty execute blocklist (non-nil []), got %v (nil=%t)", got, got == nil)
	}
	if err := f.UpdateSecuritySettings(echo); err != nil {
		t.Fatalf("unexpected error re-saving the echoed settings: %v", err)
	}
	stored := f.config.Security.Groups[config.ToolGroupExecute].Blocklist
	if stored == nil || len(stored) != 0 {
		t.Errorf("explicit empty blocklist reverted to %v (nil=%t) after the echo round trip — the user's choice must survive", stored, stored == nil)
	}
	if got := f.GetSecuritySettings().Groups[config.ToolGroupExecute].Blocklist; len(got) != 0 {
		t.Errorf("effective execute blocklist after round trip = %v, want empty", got)
	}
}

// TestUpdateSecuritySettings_ShellBlocklistFailureRollsBack verifies the
// failure atomicity of a blocklist edit: UpdateShellBlocklist runs BEFORE
// the policy application, and when it fails the whole replacement is rolled
// back — the previous groups stay in force and UpdateSecurityPolicies is
// never called, so the live registry and the stored config never diverge.
func TestUpdateSecuritySettings_ShellBlocklistFailureRollsBack(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	mock.updateShellBlocklistErr = errors.New("blocklist compile failure")
	prevGroups := f.config.Security.Groups
	prevBlocklist := prevGroups[config.ToolGroupExecute].Blocklist
	f.config.Security.AutonomyMode = config.AutonomyModeStandard

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups: fullGroupPayload(map[string]GroupPolicyResponse{
			config.ToolGroupExecute: {Policy: config.GroupPolicyDeny, Blocklist: []string{`mkfs`}},
		}),
		AutonomyMode: config.AutonomyModeAssisted,
	})
	if err == nil {
		t.Fatal("expected error when the shell re-registration fails")
	}
	if mock.updateSecPolicyCalls != 0 {
		t.Error("UpdateSecurityPolicies must not run when the shell re-registration fails")
	}
	if got := f.config.Security.Groups[config.ToolGroupExecute].Policy; got != prevGroups[config.ToolGroupExecute].Policy {
		t.Errorf("execute policy not rolled back: got %q, want %q", got, prevGroups[config.ToolGroupExecute].Policy)
	}
	if got := f.config.Security.Groups[config.ToolGroupExecute].Blocklist; !slices.Equal(got, prevBlocklist) {
		t.Errorf("execute blocklist not rolled back: got %v, want %v", got, prevBlocklist)
	}
	if f.config.Security.AutonomyMode != config.AutonomyModeStandard {
		t.Error("autonomy mode not rolled back")
	}
	if len(f.config.Security.Groups) != len(prevGroups) {
		t.Errorf("group set not fully restored: got %d groups, want %d", len(f.config.Security.Groups), len(prevGroups))
	}
}

func TestUpdateSecuritySettings_RejectsInvalidPayloads(t *testing.T) {
	f, _, _ := newTestAPI(t)
	cases := []struct {
		name    string
		groups  map[string]GroupPolicyResponse
		wantErr bool
	}{
		{
			name: "bad policy enum",
			groups: map[string]GroupPolicyResponse{
				config.ToolGroupLocalRead: {Policy: "always_allow"},
			},
			wantErr: true,
		},
		{
			name: "unknown group name",
			groups: map[string]GroupPolicyResponse{
				"totally_fake": {Policy: config.GroupPolicyAllow},
			},
			wantErr: true,
		},
		{
			name: "blocklist pattern does not compile",
			groups: map[string]GroupPolicyResponse{
				config.ToolGroupExecute: {Policy: config.GroupPolicyAllow, Blocklist: []string{"("}},
			},
			wantErr: true,
		},
		{
			name: "blocklist outside execute",
			groups: map[string]GroupPolicyResponse{
				config.ToolGroupLocalWrite: {Policy: config.GroupPolicyAllow, Blocklist: []string{"x"}},
			},
			wantErr: true,
		},
		{
			name: "partial payload (six of seven groups)",
			groups: func() map[string]GroupPolicyResponse {
				g := fullGroupPayload(nil)
				delete(g, config.ToolGroupLocalRead)
				return g
			}(),
			wantErr: true,
		},
		{
			name: "valid full group set",
			groups: fullGroupPayload(map[string]GroupPolicyResponse{
				config.ToolGroupExecute: {Policy: config.GroupPolicyAllow, Blocklist: []string{`sudo\s+`}},
			}),
			wantErr: false,
		},
	}
	for _, tt := range cases {
		t.Run(tt.name, func(t *testing.T) {
			err := f.UpdateSecuritySettings(SecuritySettingsResponse{Groups: tt.groups})
			if (err != nil) != tt.wantErr {
				t.Fatalf("error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

// TestUpdateSecuritySettings_RejectsUnknownAutonomyMode verifies the enum
// validation on the unified autonomy posture: an explicit value outside
// {standard, assisted, silent} is rejected and mutates nothing, while an
// EMPTY value keeps the stored posture (transitional tolerance for frontends
// predating the enum — see responseToAutonomyMode).
func TestUpdateSecuritySettings_RejectsUnknownAutonomyMode(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.config.Security.AutonomyMode = config.AutonomyModeSilent

	err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups:       fullGroupPayload(nil),
		AutonomyMode: "turbo",
	})
	if err == nil {
		t.Fatal("expected an error for an unknown autonomy mode")
	}
	if f.config.Security.AutonomyMode != config.AutonomyModeSilent {
		t.Errorf("an invalid payload must mutate nothing, got autonomy_mode %q", f.config.Security.AutonomyMode)
	}

	// Empty payload mode keeps the stored posture.
	if err := f.UpdateSecuritySettings(SecuritySettingsResponse{
		Groups:       fullGroupPayload(nil),
		AutonomyMode: "",
	}); err != nil {
		t.Fatalf("empty autonomy mode must be tolerated: %v", err)
	}
	if f.config.Security.AutonomyMode != config.AutonomyModeSilent {
		t.Errorf("empty autonomy mode must keep the stored posture, got %q", f.config.Security.AutonomyMode)
	}
}

// TestGetUpdateSecuritySettings_GroupsRoundTrip verifies a get -> set -> get
// cycle returns the same group set (policies and the execute blocklist) and
// that the autonomy mode propagates to the shared tool registry via
// UpdateSecurityPolicies.
func TestGetUpdateSecuritySettings_GroupsRoundTrip(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config.Security.AutonomyMode = config.AutonomyModeStandard

	// Default mode is exposed as stored.
	if got := f.GetSecuritySettings().AutonomyMode; got != config.AutonomyModeStandard {
		t.Fatalf("autonomy_mode = %q, want %q by default", got, config.AutonomyModeStandard)
	}

	in := SecuritySettingsResponse{
		Groups: map[string]GroupPolicyResponse{
			config.ToolGroupExecute:     {Policy: config.GroupPolicyDeny, Blocklist: []string{`mkfs`}},
			config.ToolGroupLocalRead:   {Policy: config.GroupPolicyAllow},
			config.ToolGroupRemoteRead:  {Policy: config.GroupPolicyAllow},
			config.ToolGroupLocalWrite:  {Policy: config.GroupPolicyUserConfirm},
			config.ToolGroupLocalMCP:    {Policy: config.GroupPolicyUserConfirm},
			config.ToolGroupRemoteMCP:   {Policy: config.GroupPolicyUserConfirm},
			config.ToolGroupRemoteWrite: {Policy: config.GroupPolicyUserConfirm},
		},
		AutonomyMode: config.AutonomyModeAssisted,
	}
	if err := f.UpdateSecuritySettings(in); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if f.config.Security.AutonomyMode != config.AutonomyModeAssisted {
		t.Error("autonomy mode not persisted to config")
	}
	if mock.updateSecPolicyCalls != 1 {
		t.Errorf("UpdateSecurityPolicies called %d times, want 1", mock.updateSecPolicyCalls)
	}

	got := f.GetSecuritySettings()
	if got.AutonomyMode != config.AutonomyModeAssisted {
		t.Error("autonomy mode not reflected in GetSecuritySettings")
	}
	for name, want := range in.Groups {
		g, ok := got.Groups[name]
		if !ok {
			t.Errorf("group %q missing from GetSecuritySettings", name)
			continue
		}
		if g.Policy != want.Policy {
			t.Errorf("group %q policy = %q, want %q", name, g.Policy, want.Policy)
		}
		if len(g.Blocklist) != len(want.Blocklist) {
			t.Errorf("group %q blocklist = %v, want %v", name, g.Blocklist, want.Blocklist)
		}
	}
}

// TestGetSecuritySettings_NoConfigDefaults verifies the nil-config branch
// still hands the UI a complete, editable default group set.
func TestGetSecuritySettings_NoConfigDefaults(t *testing.T) {
	f := &FrontendAPI{} // f.config == nil
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	got := f.GetSecuritySettings()
	if len(got.Groups) != 7 {
		t.Fatalf("expected the 7 configurable groups from defaults, got %d: %v", len(got.Groups), got.Groups)
	}
	if got.Groups[config.ToolGroupExecute].Policy != config.GroupPolicyUserConfirm {
		t.Errorf("default execute policy = %q, want user_confirm", got.Groups[config.ToolGroupExecute].Policy)
	}
	// No predefined blocklist exists any more: the execute group reports an
	// empty list on every branch.
	if got := got.Groups[config.ToolGroupExecute].Blocklist; len(got) != 0 {
		t.Errorf("default execute blocklist = %v, want empty (no predefined patterns)", got)
	}
}

// --- ModelProfilesConfig ---

// validModelProfilesConfig is a profile that passes all validation rules. It is the
// baseline used by the happy-path tests; individual cases mutate copies.
func validModelProfilesValues() ModelProfileValues {
	return ModelProfileValues{
		EssentialTools: ModelProfilesEssentialToolsValues{
			Enabled:       true,
			AlwaysPresent: []string{"read_file", "edit_file"},
		},
		SystemPrompt: ModelProfilesSystemPromptResp{Lite: true},
		Sampling: ModelProfilesSamplingResp{
			Enabled:     true,
			Temperature: 0.1,
			TopP:        0.9,
		},
		LoopHardening: ModelProfilesLoopHardeningResp{
			Enabled:                      true,
			RepeatNudgeThreshold:         2,
			ParseErrorAbortThreshold:     3,
			FruitlessNudgeThreshold:      3,
			FruitlessAbortThreshold:      5,
			SameToolRepeatNudgeThreshold: 4,
		},
		Context: ModelProfilesContextResp{
			Enabled: true,
			Compaction: ModelProfilesCompactionResp{
				KeepLast:       6,
				BlockSize:      5,
				TriggerPercent: 80,
			},
			ToolOutputKeepLastN: 2,
			OutputTokenReserve:  8192,
		},
	}
}

// modelProfilesConfigReq wraps a copy of v into a values-only update request.
func modelProfilesConfigReq(v ModelProfileValues) ModelProfileUpdateRequest {
	cfg := v
	return ModelProfileUpdateRequest{Config: &cfg}
}

// modelProfilesFindProfile locates a profile DTO by id in a GetModelProfiles response.
func modelProfilesFindProfile(t *testing.T, resp ModelProfilesResponse, id string) ModelProfileDTO {
	t.Helper()
	for _, p := range resp.Profiles {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("profile %q not found in the GetModelProfiles response", id)
	return ModelProfileDTO{}
}

// modelProfilesStoredProfile reads the custom store under f's agent dir.
func modelProfilesStoredProfile(t *testing.T, f *FrontendAPI, id string) config.ModelProfile {
	t.Helper()
	profiles, _ := config.LoadCustomModelProfiles(config.ModelProfilesPath(f.agentDir))
	for _, p := range profiles {
		if p.ID == id {
			return p
		}
	}
	t.Fatalf("custom profile %q not found in the store", id)
	return config.ModelProfile{}
}

// --- GetModelProfiles ---

func TestGetModelProfiles_ReturnsCatalog(t *testing.T) {
	f, _, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	// Push distinctive values through the public write path.
	want := validModelProfilesValues()
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(want)); err != nil {
		t.Fatalf("UpdateModelProfile: %v", err)
	}

	got := f.GetModelProfiles()

	if got.ActiveID != active.ID {
		t.Errorf("ActiveID = %q, want %q", got.ActiveID, active.ID)
	}
	// The full catalog: 5 predefined + the custom(s) created above.
	nPredefined := 0
	nCustom := 0
	for _, p := range got.Profiles {
		switch p.Kind {
		case "predefined":
			nPredefined++
			if p.Name == "" {
				t.Errorf("predefined profile %q has an empty name", p.ID)
			}
		case "custom":
			nCustom++
		default:
			t.Errorf("profile %q has unexpected kind %q", p.ID, p.Kind)
		}
	}
	if nPredefined != len(config.PredefinedModelProfiles()) {
		t.Errorf("predefined profiles = %d, want %d", nPredefined, len(config.PredefinedModelProfiles()))
	}
	if nCustom == 0 {
		t.Error("no custom profiles in the catalog despite the activated store profile")
	}

	// The active profile's values round-trip through the DTO.
	dto := modelProfilesFindProfile(t, got, active.ID)
	if !dto.Values.EssentialTools.Enabled || len(dto.Values.EssentialTools.AlwaysPresent) != 2 {
		t.Errorf("active profile values did not round-trip: %+v", dto.Values.EssentialTools)
	}
	if !dto.Values.Sampling.Enabled || dto.Values.Sampling.Temperature != 0.1 {
		t.Errorf("sampling values did not round-trip: %+v", dto.Values.Sampling)
	}
	// AlwaysPresent must be a non-nil slice (JSON [] not null).
	if dto.Values.EssentialTools.AlwaysPresent == nil {
		t.Error("AlwaysPresent is nil, want non-nil")
	}
}

func TestGetModelProfiles_NilConfigReturnsCatalogAndUniverse(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	got := f.GetModelProfiles()
	if got.ActiveID != "" {
		t.Errorf("ActiveID = %q, want empty for nil config", got.ActiveID)
	}
	if got.Enabled {
		t.Error("Enabled = true, want false for nil config")
	}
	if got.SuggestedProfileID != nil {
		t.Errorf("SuggestedProfileID = %v, want nil for nil config", *got.SuggestedProfileID)
	}
	if len(got.Profiles) != len(config.PredefinedModelProfiles()) {
		t.Errorf("profiles = %d, want the %d predefined entries (catalog is config-independent)",
			len(got.Profiles), len(config.PredefinedModelProfiles()))
	}
	if got.BuiltinTools == nil || got.ToolGroups == nil || got.Warnings == nil || got.Profiles == nil {
		t.Error("slices must be non-nil (JSON [] not null) even without an app/config")
	}
}

// TestGetModelProfiles_ReportsStoredEnabled verifies the master toggle is echoed
// verbatim from config.yaml (model_profiles.enabled) — it is not a per-profile value.
func TestGetModelProfiles_ReportsStoredEnabled(t *testing.T) {
	f, _, _ := newTestAPI(t)

	f.config.ModelProfiles.Enabled = true
	if got := f.GetModelProfiles(); !got.Enabled {
		t.Error("Enabled = false, want true when model_profiles.enabled is true")
	}

	f.config.ModelProfiles.Enabled = false
	if got := f.GetModelProfiles(); got.Enabled {
		t.Error("Enabled = true, want false when model_profiles.enabled is false")
	}
}

func TestGetModelProfiles_PickerAlwaysNonNil(t *testing.T) {
	f := &FrontendAPI{} // no app: registry unavailable
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	got := f.GetModelProfiles()
	if got.BuiltinTools == nil || len(got.BuiltinTools) != 0 {
		t.Errorf("BuiltinTools = %v, want empty non-nil when the registry is unavailable", got.BuiltinTools)
	}
	if got.ToolGroups == nil || len(got.ToolGroups) != 0 {
		t.Errorf("ToolGroups = %v, want empty non-nil when the registry is unavailable", got.ToolGroups)
	}
}

func TestGetModelProfiles_SuggestedFromDefaultModel(t *testing.T) {
	cases := []struct {
		defaultModel string
		want         string // "" means nil (no suggestion)
	}{
		{"qwen3.8-27b", "qwen3.8-27b"},
		{"Qwen/Qwen3.8-27B", "qwen3.8-27b"},
		{"Qwen/Qwen3.8-27B-Instruct", "qwen3.8-27b"},
		{"gemma-4-26b-a4b-it", "gemma-4-26b-a4b-it"},
		{"my-custom-model", ""},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.defaultModel, func(t *testing.T) {
			f, _, _ := newTestAPI(t)
			f.config.LLM.DefaultModel = tc.defaultModel
			got := f.GetModelProfiles()
			if tc.want == "" {
				if got.SuggestedProfileID != nil {
					t.Fatalf("SuggestedProfileID = %q, want nil", *got.SuggestedProfileID)
				}
				return
			}
			if got.SuggestedProfileID == nil {
				t.Fatalf("SuggestedProfileID = nil, want %q", tc.want)
			}
			if *got.SuggestedProfileID != tc.want {
				t.Fatalf("SuggestedProfileID = %q, want %q", *got.SuggestedProfileID, tc.want)
			}
		})
	}
}

// TestSuggestModelProfileID_Normalization exercises the pure matcher: provider
// prefixes are stripped ("Qwen/", "openrouter/qwen/", ":" keys), trailing
// marketing suffixes collapse ("-instruct", "-it", ":free"), separators are
// irrelevant, "generic" is never suggested, and unknown/custom names yield no
// match.
func TestSuggestModelProfileID_Normalization(t *testing.T) {
	cases := []struct{ model, want string }{
		{"qwen3.8-27b", "qwen3.8-27b"},
		{"Qwen/Qwen3.8-27B", "qwen3.8-27b"},
		{"qwen3.8-27b-instruct-2507", "qwen3.8-27b"},
		{"Qwen/Qwen3.6-35B-A3B-Instruct", "qwen3.6-35b-a3b"},
		{"openrouter/qwen/qwen3.6-35b-a3b:free", "qwen3.6-35b-a3b"},
		{"google/gemma-4-26b-a4b-it", "gemma-4-26b-a4b-it"},
		{"gemma-4-31b-it", "gemma-4-31b-it"},
		{"qwen3_8_27b", "qwen3.8-27b"},
		// No matches.
		{"claude-sonnet-4", ""},
		{"my-tuned-model", ""},
		{"Test Tuned", ""},
		{"   ", ""},
	}
	for _, tc := range cases {
		if got := suggestModelProfileID(tc.model); got != tc.want {
			t.Errorf("suggestModelProfileID(%q) = %q, want %q", tc.model, got, tc.want)
		}
	}
}

// TestGetModelProfiles_SuggestionIsHintOnly pins the hint-only invariant on
// the RPC surface: with a default model that matches a predefined slug,
// GetModelProfiles reports the suggestion while the stored master toggle and
// the active profile come back exactly as persisted — the suggestion is never
// auto-applied.
func TestGetModelProfiles_SuggestionIsHintOnly(t *testing.T) {
	f, _, _ := newTestAPI(t)
	wantActive := f.config.ModelProfiles.ActiveProfile
	wantEnabled := f.config.ModelProfiles.Enabled
	f.config.LLM.DefaultModel = "qwen/qwen3.8-27b"

	got := f.GetModelProfiles()
	if got.SuggestedProfileID == nil || *got.SuggestedProfileID != "qwen3.8-27b" {
		t.Fatalf("SuggestedProfileID = %v, want \"qwen3.8-27b\"", got.SuggestedProfileID)
	}
	if got.Enabled != wantEnabled {
		t.Errorf("Enabled = %v, want the stored %v (the hint must not enable Model Profiles)", got.Enabled, wantEnabled)
	}
	if got.ActiveID != wantActive {
		t.Errorf("ActiveID = %q, want the stored %q (the hint must not switch profiles)", got.ActiveID, wantActive)
	}
	if f.config.ModelProfiles.Enabled != wantEnabled || f.config.ModelProfiles.ActiveProfile != wantActive {
		t.Errorf("config ModelProfiles = {enabled:%v active:%q}, want {enabled:%v active:%q}",
			f.config.ModelProfiles.Enabled, f.config.ModelProfiles.ActiveProfile, wantEnabled, wantActive)
	}
}

func TestGetModelProfiles_DanglingActiveWarns(t *testing.T) {
	f, _, _ := newTestAPI(t)
	captureAPIDiagnostic(t, f, "model-profile profile warning", "warning", "ghost-profile")
	f.config.ModelProfiles.ActiveProfile = "ghost-profile"

	got := f.GetModelProfiles()
	if got.ActiveID != "ghost-profile" {
		t.Errorf("ActiveID = %q, want the stored (dangling) id", got.ActiveID)
	}
	if len(got.Warnings) == 0 {
		t.Fatal("expected a resolver warning for the dangling active id")
	}
}

// TestBuiltinToolInfos_ExcludesNonNarrowable verifies the always-present picker
// universe helper: MCP-sourced tools are excluded (the selection always keeps
// them implicitly, so pinning one is a no-op) and goal-mode-only tools too (they
// are stripped from every non-goal run before the selection runs and the
// selection is not applied in goal mode), while every remaining built-in —
// including the reserved system/orchestration group — is included, sorted by
// name for a stable UI list, each carrying its registry description.
func TestBuiltinToolInfos_ExcludesNonNarrowable(t *testing.T) {
	descriptors := []sdktools.ToolDescriptor{
		{Name: "web_search", SourceCategory: sdktools.SourceCategoryCore, Description: "search the web"},
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore, Description: "read a file"},
		{Name: "delegate", SourceCategory: sdktools.SourceCategoryCore, Description: "run a subagent"},
		{Name: "finish", SourceCategory: sdktools.SourceCategoryCore, Description: "finish the task"},
		{Name: "mcp_linter", SourceCategory: sdktools.SourceCategoryMCP, Description: "lint"},
		{Name: "propose_goal", SourceCategory: sdktools.SourceCategoryCore, Description: "propose a goal"},
		{Name: "declare_verification", SourceCategory: sdktools.SourceCategoryCore, Description: "verify"},
	}

	got := builtinToolInfos(descriptors)
	wantNames := []string{"delegate", "finish", "read_file", "web_search"}
	gotNames := make([]string, 0, len(got))
	for _, g := range got {
		if g.Description == "" {
			t.Errorf("tool %q has an empty description", g.Name)
		}
		gotNames = append(gotNames, g.Name)
	}
	if !slices.Equal(gotNames, wantNames) {
		t.Errorf("builtinToolInfos names = %v, want %v (narrowable built-ins only, sorted)", gotNames, wantNames)
	}
	for _, g := range got {
		if g.Name == "mcp_linter" {
			t.Error("MCP-sourced tool leaked into the built-in tool universe")
		}
		if coretools.IsGoalModeTool(g.Name) {
			t.Errorf("goal-mode-only tool %q leaked into the built-in tool universe", g.Name)
		}
	}
}

// TestModelProfilesPicker_NeverOffersWaitTools pins the picker rule that
// GetModelProfiles applies to `builtin_tools`/`tool_groups` (the
// registry-backed path needs a live app, so the projection is exercised on a
// descriptor list exactly as GetModelProfiles does): the three wait tools are
// knob-governed, never pin-governed — `essential_tools.wait_tools` alone
// decides whether they are advertised (with the knob on the narrowing keeps
// them unpinned; with it off the strip removes them pinned or not), so
// offering them would be an inert control in every master/knob/narrowing
// state. They are omitted like the MCP and goal-mode-only tools, and the
// Subagents cluster loses wait_for_one/wait_for_all with them.
func TestModelProfilesPicker_NeverOffersWaitTools(t *testing.T) {
	// The projection on a registry slice carrying the wait tools, the rest
	// of the Subagents cluster and a goal tool.
	descriptors := []sdktools.ToolDescriptor{
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore, Description: "read"},
		{Name: "wait", SourceCategory: sdktools.SourceCategoryCore, Description: "sleep"},
		{Name: "delegate", SourceCategory: sdktools.SourceCategoryCore, Description: "delegate"},
		{Name: "cancel_delegation", SourceCategory: sdktools.SourceCategoryCore, Description: "cancel"},
		{Name: "wait_for_one", SourceCategory: sdktools.SourceCategoryCore, Description: "await one"},
		{Name: "wait_for_all", SourceCategory: sdktools.SourceCategoryCore, Description: "await all"},
		{Name: "read_step_output", SourceCategory: sdktools.SourceCategoryCore, Description: "read step"},
		{Name: "reflect", SourceCategory: sdktools.SourceCategoryCore, Description: "reflect"},
		{Name: "propose_goal", SourceCategory: sdktools.SourceCategoryCore, Description: "goal"},
		{Name: "mcp_linter", SourceCategory: sdktools.SourceCategoryMCP, Description: "mcp"},
	}
	tools := builtinToolInfos(descriptors)
	names := make([]string, 0, len(tools))
	for _, tool := range tools {
		names = append(names, tool.Name)
	}
	wantNames := []string{"cancel_delegation", "delegate", "read_file", "read_step_output", "reflect"}
	if !slices.Equal(names, wantNames) {
		t.Errorf("builtin_tools = %v, want %v (no wait tools, no MCP, no goal tools)", names, wantNames)
	}
	groups := map[string][]string{}
	for _, g := range modelProfilesToolGroups(tools) {
		groups[g.ID] = g.Tools
	}
	if want := []string{"delegate", "cancel_delegation", "read_step_output", "reflect"}; !slices.Equal(groups["subagents"], want) {
		t.Errorf("subagents cluster = %v, want %v", groups["subagents"], want)
	}
	// Freshly allocated and non-nil for an empty registry (JSON [] not null).
	if empty := builtinToolInfos(nil); empty == nil || len(empty) != 0 {
		t.Errorf("builtinToolInfos(nil) = %v, want empty non-nil", empty)
	}
}

// TestModelProfilesToolGroups_FilteredToRegistered verifies the cluster projection:
// member names absent from the picker universe are dropped, a cluster left with
// no surviving member is omitted, and the surviving members keep catalog order.
func TestModelProfilesToolGroups_FilteredToRegistered(t *testing.T) {
	// A subset of the plan cluster plus a delegate tool is in the universe, so
	// the subagents cluster keeps only delegate and the plan cluster only its two
	// present members.
	universe := []ModelProfilesBuiltinTool{
		{Name: "declare_plan"},
		{Name: "update_checklist"},
		{Name: "delegate"},
		{Name: "unrelated_tool"},
	}

	got := modelProfilesToolGroups(universe)
	byID := make(map[string]ModelProfilesToolGroup, len(got))
	for _, g := range got {
		byID[g.ID] = g
	}

	plan, ok := byID["plan"]
	if !ok {
		t.Fatal("plan cluster missing despite two present members")
	}
	if want := []string{"declare_plan", "update_checklist"}; !slices.Equal(plan.Tools, want) {
		t.Errorf("plan members = %v, want %v (present only, catalog order)", plan.Tools, want)
	}
	if plan.Title == "" || plan.Description == "" {
		t.Error("plan cluster is missing title/description")
	}

	subagents, ok := byID["subagents"]
	if !ok {
		t.Fatal("subagents cluster missing despite delegate being present")
	}
	if want := []string{"delegate"}; !slices.Equal(subagents.Tools, want) {
		t.Errorf("subagents members = %v, want %v (only delegate is present)", subagents.Tools, want)
	}

	if len(got) != 2 {
		t.Errorf("got %d clusters, want 2 (plan and subagents)", len(got))
	}

	// A cluster whose members are all absent from the universe is dropped: with
	// only a plan member present, the subagents cluster has no surviving member.
	onlyPlan := modelProfilesToolGroups([]ModelProfilesBuiltinTool{{Name: "execute_plan"}})
	if len(onlyPlan) != 1 || onlyPlan[0].ID != "plan" {
		t.Errorf("clusters = %v, want just plan (subagents has no present member)", onlyPlan)
	}
}

// --- CreateModelProfile ---

func TestCreateModelProfile_FromPredefinedBase(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	id, err := f.CreateModelProfile("qwen3.8-27b", "My Qwen")
	if err != nil {
		t.Fatalf("CreateModelProfile: %v", err)
	}
	if id != "my-qwen" {
		t.Errorf("generated id = %q, want my-qwen", id)
	}

	// Values copied from the base, kind custom, active unchanged.
	created := modelProfilesStoredProfile(t, f, id)
	base, _ := config.FindPredefinedModelProfile("qwen3.8-27b")
	if !reflect.DeepEqual(created.Config, base.Config) {
		t.Errorf("created values differ from the base profile")
	}
	if f.config.ModelProfiles.ActiveProfile != active.ID {
		t.Errorf("active profile changed to %q, create must not select", f.config.ModelProfiles.ActiveProfile)
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}
}

func TestCreateModelProfile_EmptyBaseMeansGeneric(t *testing.T) {
	f, _, _ := newTestAPI(t)

	id, err := f.CreateModelProfile("", "From Generic")
	if err != nil {
		t.Fatalf("CreateModelProfile: %v", err)
	}
	created := modelProfilesStoredProfile(t, f, id)
	generic, _ := config.FindPredefinedModelProfile(config.ModelProfilesGenericProfileID)
	if !reflect.DeepEqual(created.Config, generic.Config) {
		t.Error("created values differ from the generic base")
	}
}

func TestCreateModelProfile_UnknownBaseRejected(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	if _, err := f.CreateModelProfile("no-such-profile", "X"); err == nil {
		t.Fatal("expected error for an unknown base id")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

func TestCreateModelProfile_NameCollisionsRejected(t *testing.T) {
	f, _, _ := newTestAPI(t)

	predefined := config.PredefinedModelProfiles()[0]
	cases := []struct {
		name   string
		reason string
	}{
		{predefined.Name, "collides with a predefined profile name"},
		{"Test Tuned", "collides with an existing custom profile name"},
		{"   ", "empty after trim"},
	}
	for _, tc := range cases {
		if _, err := f.CreateModelProfile("generic", tc.name); err == nil {
			t.Errorf("expected error for a name that %s, got nil", tc.reason)
		}
	}
	// The store is untouched by the rejected creates.
	profiles, _ := config.LoadCustomModelProfiles(config.ModelProfilesPath(f.agentDir))
	if len(profiles) != 1 {
		t.Errorf("custom store = %d profiles, want 1 (untouched)", len(profiles))
	}
}

// --- UpdateModelProfile ---

func TestUpdateModelProfile_PersistsAndRebuilds(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(validModelProfilesValues())); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	// Router rebuilt so changes apply without restart.
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}
	// Values persisted in the store.
	stored := modelProfilesStoredProfile(t, f, active.ID)
	if !stored.Config.EssentialTools.Enabled {
		t.Error("stored values were not applied")
	}
}

func TestUpdateModelProfile_NilConfig(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	err := f.UpdateModelProfile("any", modelProfilesConfigReq(validModelProfilesValues()))
	if err == nil {
		t.Fatal("expected error when config is nil")
	}
}

// TestUpdateModelProfile_PredefinedRejected verifies the read-only semantics:
// predefined profiles are hard-coded, so an update is rejected before any
// mutation of config.yaml or the profile store.
func TestUpdateModelProfile_PredefinedRejected(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	err := f.UpdateModelProfile(config.ModelProfilesGenericProfileID, modelProfilesConfigReq(validModelProfilesValues()))
	if err == nil {
		t.Fatal("expected error for a predefined profile id")
	}
	if !strings.Contains(err.Error(), "predefined") {
		t.Errorf("error must explain the read-only predefined profile, got: %v", err)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0 (nothing was applied)", mock.rebuildRouterCalls)
	}
	// The custom store must be untouched.
	if err := f.UpdateModelProfile("unknown-id", modelProfilesConfigReq(validModelProfilesValues())); err == nil {
		t.Fatal("expected error for an unknown profile id")
	}
	profiles, _ := config.LoadCustomModelProfiles(config.ModelProfilesPath(f.agentDir))
	if len(profiles) == 0 {
		t.Fatal("custom store lost its profiles from rejected updates")
	}
	_ = active
}

func TestUpdateModelProfile_UnknownIDRejected(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	if err := f.UpdateModelProfile("ghost", modelProfilesConfigReq(validModelProfilesValues())); err == nil {
		t.Fatal("expected error for an unknown profile id")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

func TestUpdateModelProfile_Rename(t *testing.T) {
	f, _, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	// Seed non-zero knob values first: the helper activates with a zero
	// ModelProfileConfig, which would make the preservation check below
	// vacuous against a regression that re-persists a zeroed config on the
	// name-only path.
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(validModelProfilesValues())); err != nil {
		t.Fatalf("seed values: %v", err)
	}
	// Snapshot the stored profile before the rename so BOTH invariants of the
	// name-only update path are pinned independently: the id stays stable and
	// the stored values are preserved verbatim.
	before := modelProfilesStoredProfile(t, f, active.ID)

	newName := "Renamed Tuned"
	if err := f.UpdateModelProfile(active.ID, ModelProfileUpdateRequest{Name: &newName}); err != nil {
		t.Fatalf("rename: %v", err)
	}
	stored := modelProfilesStoredProfile(t, f, active.ID)
	if stored.Name != newName {
		t.Errorf("stored name = %q, want %q", stored.Name, newName)
	}
	if stored.ID != active.ID {
		t.Errorf("stored id = %q, want %q (rename must keep the id stable)", stored.ID, active.ID)
	}
	if diff := cmp.Diff(before.Config, stored.Config); diff != "" {
		t.Errorf("rename must keep the stored values stable (-before +after):\n%s", diff)
	}
}

// TestUpdateModelProfile_RenameCollisionRejected: a rename that lands on a
// predefined name or another custom profile's name is rejected without a
// write; renaming to the profile's own name is a no-op and allowed.
func TestUpdateModelProfile_RenameCollisionRejected(t *testing.T) {
	f, _, _ := newTestAPI(t)
	first := activateCustomModelProfile(t, f) // "Test Tuned"
	secondID, err := f.CreateModelProfile("generic", "Second Profile")
	if err != nil {
		t.Fatalf("CreateModelProfile: %v", err)
	}

	predefinedName := config.PredefinedModelProfiles()[0].Name
	for _, tc := range []struct{ name, why string }{
		{predefinedName, "predefined name"},
		{first.Name, "another custom profile's name"},
		{"  ", "empty after trim"},
	} {
		name := tc.name
		if err := f.UpdateModelProfile(secondID, ModelProfileUpdateRequest{Name: &name}); err == nil {
			t.Errorf("rename to %s (%q) must be rejected", tc.why, tc.name)
		}
	}
	// Store unchanged: both profiles keep their names.
	if got := modelProfilesStoredProfile(t, f, secondID).Name; got != "Second Profile" {
		t.Errorf("rejected rename leaked: second profile name = %q, want Second Profile", got)
	}
	// Renaming to the own name is allowed (no-op).
	own := "Second Profile"
	if err := f.UpdateModelProfile(secondID, ModelProfileUpdateRequest{Name: &own}); err != nil {
		t.Fatalf("rename to the own name must be allowed, got: %v", err)
	}
}

func TestUpdateModelProfile_PartialFields(t *testing.T) {
	f, _, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	// Baseline values.
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(validModelProfilesValues())); err != nil {
		t.Fatalf("baseline: %v", err)
	}
	// Name-only update keeps the values.
	newName := "Only Renamed"
	if err := f.UpdateModelProfile(active.ID, ModelProfileUpdateRequest{Name: &newName}); err != nil {
		t.Fatalf("name-only update: %v", err)
	}
	stored := modelProfilesStoredProfile(t, f, active.ID)
	if stored.Name != newName || !stored.Config.EssentialTools.Enabled {
		t.Errorf("name-only update must keep values: name=%q essential=%v", stored.Name, stored.Config.EssentialTools.Enabled)
	}
	// Values-only update keeps the name.
	other := validModelProfilesValues()
	other.Sampling.Temperature = 0.3
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(other)); err != nil {
		t.Fatalf("values-only update: %v", err)
	}
	stored = modelProfilesStoredProfile(t, f, active.ID)
	if stored.Name != newName || stored.Config.Sampling.Temperature != 0.3 {
		t.Errorf("values-only update must keep the name: name=%q temp=%v", stored.Name, stored.Config.Sampling.Temperature)
	}
	// Empty request is a no-op.
	if err := f.UpdateModelProfile(active.ID, ModelProfileUpdateRequest{}); err != nil {
		t.Fatalf("empty request must be a no-op, got: %v", err)
	}
}

// TestUpdateModelProfile_InvalidValuesRejectedWithoutWrite: every invalid value
// is rejected before any mutation — the store keeps its previous content and
// no router rebuild happens.
func TestUpdateModelProfile_InvalidValuesRejectedWithoutWrite(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(*ModelProfileValues)
	}{
		{"negative loop threshold", func(v *ModelProfileValues) { v.LoopHardening.FruitlessAbortThreshold = -5 }},
		{"zero loop threshold while enabled", func(v *ModelProfileValues) { v.LoopHardening.RepeatNudgeThreshold = 0 }},
		{"keep_last below 2", func(v *ModelProfileValues) { v.Context.Compaction.KeepLast = 1 }},
		{"trigger_percent 100", func(v *ModelProfileValues) { v.Context.Compaction.TriggerPercent = 100 }},
		{"trigger_percent zero", func(v *ModelProfileValues) { v.Context.Compaction.TriggerPercent = 0 }},
		{"block_size below 2", func(v *ModelProfileValues) { v.Context.Compaction.BlockSize = 1 }},
		{"tool_output_keep_last_n zero", func(v *ModelProfileValues) { v.Context.ToolOutputKeepLastN = 0 }},
		{"output_token_reserve zero", func(v *ModelProfileValues) { v.Context.OutputTokenReserve = 0 }},
		{"negative temperature", func(v *ModelProfileValues) { v.Sampling.Temperature = -0.5 }},
		{"top_p above 1", func(v *ModelProfileValues) { v.Sampling.TopP = 1.5 }},
		{"top_k negative", func(v *ModelProfileValues) { v.Sampling.TopK = -3 }},
		{"repetition_penalty below 1", func(v *ModelProfileValues) { v.Sampling.RepetitionPenalty = 0.5 }},
		{"presence_penalty above 2", func(v *ModelProfileValues) { v.Sampling.PresencePenalty = 2.5 }},
		{"invalid reasoning effort", func(v *ModelProfileValues) { v.Sampling.ReasoningEffort = "ultra" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, mock, _ := newTestAPI(t)
			active := activateCustomModelProfile(t, f)

			values := validModelProfilesValues()
			tc.mutate(&values)

			if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(values)); err == nil {
				t.Fatal("expected validation error")
			}
			// Rejected without a write: the store keeps the zero-valued
			// profile created by the helper.
			stored := modelProfilesStoredProfile(t, f, active.ID)
			if stored.Config.EssentialTools.Enabled {
				t.Error("rejected update leaked into the profile store")
			}
			if mock.rebuildRouterCalls != 0 {
				t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
			}
		})
	}
}

func TestUpdateModelProfile_ZeroSentinelsAndDisabledVariants(t *testing.T) {
	f, _, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	// Zero sampling numerics mean "inherit the vendor preset" — valid.
	values := validModelProfilesValues()
	values.Sampling.Temperature = 0
	values.Sampling.TopP = 0
	values.Sampling.TopK = 0
	values.Sampling.RepetitionPenalty = 0
	values.Sampling.PresencePenalty = 0
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(values)); err != nil {
		t.Fatalf("zero sampling sentinels must be accepted, got: %v", err)
	}
	// All variants disabled: zero values are acceptable (variant logic inert).
	empty := ModelProfileValues{}
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(empty)); err != nil {
		t.Fatalf("all-variants-off payload must be accepted, got: %v", err)
	}
	// Empty always_present is valid: protected/MCP tools are kept implicitly.
	noPins := ModelProfileValues{EssentialTools: ModelProfilesEssentialToolsValues{Enabled: true}}
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(noPins)); err != nil {
		t.Fatalf("empty always_present must be accepted, got: %v", err)
	}
}

// TestUpdateModelProfile_StoreWriteFailureLeavesStateUntouched forces the store
// write to fail and verifies nothing changed. The store persists with an
// atomic randomized-temp-file-then-rename (safeio.WriteFileAtomic — the old
// fixed <store>.tmp sibling no longer exists by design, so occupying it
// cannot inject a failure; see the save_safety tests). The write is blocked
// per platform instead: on POSIX the agent dir loses its write bit (the
// temp-file creation fails with EACCES, while reads — which need only the
// search bit — keep working, so the untouched-state witness stays readable);
// on Windows MoveFileEx(REPLACE_EXISTING) refuses to replace a read-only
// file, so the final rename fails with the store itself left readable.
func TestUpdateModelProfile_StoreWriteFailureLeavesStateUntouched(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)
	before := modelProfilesStoredProfile(t, f, active.ID)

	storePath := config.ModelProfilesPath(f.agentDir)
	if runtime.GOOS == "windows" {
		if err := os.Chmod(storePath, 0o444); err != nil {
			t.Fatalf("cannot make the store read-only: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(storePath, 0o644) })
	} else {
		if err := os.Chmod(f.agentDir, 0o500); err != nil {
			t.Fatalf("cannot make the agent dir read-only: %v", err)
		}
		t.Cleanup(func() { _ = os.Chmod(f.agentDir, 0o755) })
	}

	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(validModelProfilesValues())); err == nil {
		t.Fatal("expected error when the store write fails")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0 (nothing was applied)", mock.rebuildRouterCalls)
	}
	after := modelProfilesStoredProfile(t, f, active.ID)
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("failed store write changed the persisted profile (-before +after):\n%s", diff)
	}
}

// --- DeleteModelProfile ---

func TestDeleteModelProfile_NonActiveCustom(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)
	victim, err := f.CreateModelProfile("generic", "Doomed Copy")
	if err != nil {
		t.Fatalf("CreateModelProfile: %v", err)
	}

	if err := f.DeleteModelProfile(victim); err != nil {
		t.Fatalf("DeleteModelProfile: %v", err)
	}
	profiles, _ := config.LoadCustomModelProfiles(config.ModelProfilesPath(f.agentDir))
	for _, p := range profiles {
		if p.ID == victim {
			t.Fatal("deleted profile still in the store")
		}
	}
	if f.config.ModelProfiles.ActiveProfile != active.ID {
		t.Errorf("active profile changed to %q; deleting a non-active profile must not touch it", f.config.ModelProfiles.ActiveProfile)
	}
	if mock.rebuildRouterCalls != 2 { // 1 create + 1 delete
		t.Errorf("RebuildRouter called %d times, want 2", mock.rebuildRouterCalls)
	}
}

func TestDeleteModelProfile_PredefinedRejected(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	for _, p := range config.PredefinedModelProfiles() {
		if err := f.DeleteModelProfile(p.ID); err == nil {
			t.Fatalf("expected error deleting the predefined profile %q", p.ID)
		}
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

func TestDeleteModelProfile_UnknownIDRejected(t *testing.T) {
	f, _, _ := newTestAPI(t)
	if err := f.DeleteModelProfile("ghost"); err == nil {
		t.Fatal("expected error for an unknown profile id")
	}
}

// TestDeleteModelProfile_ActiveCustomFallsBackToGeneric is the acceptance
// scenario: deleting the ACTIVE custom profile switches the active id to
// generic in memory AND in config.yaml, and the NEXT GetModelProfiles reports
// the generic active id plus a one-shot warning explaining the switch (the
// second Get no longer carries the notice).
func TestDeleteModelProfile_ActiveCustomFallsBackToGeneric(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	// Make the store hold exactly one active custom profile.
	f.config.ModelProfiles.ActiveProfile = ""
	active := activateCustomModelProfile(t, f)

	if err := f.DeleteModelProfile(active.ID); err != nil {
		t.Fatalf("DeleteModelProfile(active): %v", err)
	}

	// In-memory and persisted active id is generic.
	if f.config.ModelProfiles.ActiveProfile != config.ModelProfilesGenericProfileID {
		t.Errorf("in-memory active = %q, want generic", f.config.ModelProfiles.ActiveProfile)
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if persisted.ModelProfiles.ActiveProfile != config.ModelProfilesGenericProfileID {
		t.Errorf("persisted active = %q, want generic", persisted.ModelProfiles.ActiveProfile)
	}
	// The profile is gone from the store.
	profiles, _ := config.LoadCustomModelProfiles(config.ModelProfilesPath(f.agentDir))
	for _, p := range profiles {
		if p.ID == active.ID {
			t.Fatal("deleted profile still in the store")
		}
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// The next Get reports generic as active plus the one-shot warning.
	got := f.GetModelProfiles()
	if got.ActiveID != config.ModelProfilesGenericProfileID {
		t.Errorf("GetModelProfiles active = %q, want generic", got.ActiveID)
	}
	found := false
	for _, w := range got.Warnings {
		if strings.Contains(w, "was deleted") {
			found = true
		}
	}
	if !found {
		t.Errorf("next Get must carry the delete notice, got warnings: %v", got.Warnings)
	}
	// The notice is one-shot.
	again := f.GetModelProfiles()
	for _, w := range again.Warnings {
		if strings.Contains(w, "was deleted") {
			t.Errorf("the delete notice must not repeat, got warnings: %v", again.Warnings)
		}
	}
}

// TestGetConfigModelProfilesIdentityIsNonConsuming pins the property that
// keeps the deletion notice reachable by Settings: the ConfigResponse
// model_profiles block carries the active/suggested profile identity as PURE
// in-memory reads and never drains the one-shot notices. The background gate
// refresh (config:updated → GetConfig) therefore cannot swallow the
// explanation that a later GetModelProfiles — Settings reloading after the
// same mutation — is meant to display.
func TestGetConfigModelProfilesIdentityIsNonConsuming(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// A default model whose name matches a predefined slug makes the advisory
	// suggestion deterministic.
	f.config.LLM.DefaultModel = "qwen/qwen3.8-27b"
	f.config.ModelProfiles.ActiveProfile = ""
	active := activateCustomModelProfile(t, f)
	// The helper writes the active id directly (no RPC), so refresh the gate
	// cache the way a config load or Model Profiles mutation would — otherwise
	// the cached resolved id keeps its construction-time value.
	f.configMu.Lock()
	f.refreshModelProfilesGateLocked()
	f.configMu.Unlock()

	// Before the mutation: the identity half rides GetConfig — the stored
	// active id verbatim, and the default model's dedicated suggestion.
	cfg := f.GetConfig()
	if cfg.ModelProfiles.ActiveProfileID != active.ID {
		t.Fatalf("GetConfig model_profiles.active_profile = %q, want the custom id %q",
			cfg.ModelProfiles.ActiveProfileID, active.ID)
	}
	if cfg.ModelProfiles.ResolvedProfileID != active.ID {
		t.Fatalf("GetConfig model_profiles.resolved_profile_id = %q, want the same direct-hit id %q",
			cfg.ModelProfiles.ResolvedProfileID, active.ID)
	}
	if cfg.ModelProfiles.SuggestedProfileID == nil || *cfg.ModelProfiles.SuggestedProfileID != "qwen3.8-27b" {
		t.Fatalf("GetConfig model_profiles.suggested_profile_id = %v, want the default model's suggestion %q",
			cfg.ModelProfiles.SuggestedProfileID, "qwen3.8-27b")
	}

	if err := f.DeleteModelProfile(active.ID); err != nil {
		t.Fatalf("DeleteModelProfile(active): %v", err)
	}

	// The background refresh shape: a GetConfig after the mutation reflects
	// the generic fallback WITHOUT consuming the notice...
	cfg = f.GetConfig()
	if cfg.ModelProfiles.ActiveProfileID != config.ModelProfilesGenericProfileID {
		t.Fatalf("GetConfig model_profiles.active_profile = %q, want generic after the delete",
			cfg.ModelProfiles.ActiveProfileID)
	}
	if cfg.ModelProfiles.ResolvedProfileID != config.ModelProfilesGenericProfileID {
		t.Fatalf("GetConfig model_profiles.resolved_profile_id = %q, want generic after the delete",
			cfg.ModelProfiles.ResolvedProfileID)
	}
	// ...which Settings' subsequent GetModelProfiles still receives.
	got := f.GetModelProfiles()
	if got.ActiveID != config.ModelProfilesGenericProfileID {
		t.Fatalf("GetModelProfiles active = %q, want generic", got.ActiveID)
	}
	found := false
	for _, w := range got.Warnings {
		if strings.Contains(w, "was deleted") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the delete notice must survive a GetConfig refresh, got warnings: %v", got.Warnings)
	}
}

// TestGetConfigModelProfilesResolvedIDUnownedStoredIDResolvesGeneric pins the
// resolved-id half of the gate block for a stored id no catalog entry owns: a
// config loaded from disk (the only way such an id can be stored —
// SelectModelProfile validates ids against the catalog) keeps the verbatim id
// visible in active_profile while ResolvedProfileID already names the generic
// soft fallback, so value-wise consumers key on the profile that actually
// serves instead of on an unknown id.
func TestGetConfigModelProfilesResolvedIDUnownedStoredIDResolvesGeneric(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// A stale config.yaml: an id no catalog entry owns. Set it the way
	// construction would (direct field write + gate refresh under the lock) —
	// the RPC path would reject the unknown id outright.
	f.configMu.Lock()
	f.config.ModelProfiles.ActiveProfile = "retired-profile-id"
	f.refreshModelProfilesGateLocked()
	f.configMu.Unlock()

	cfg := f.GetConfig()
	if cfg.ModelProfiles.ActiveProfileID != "retired-profile-id" {
		t.Fatalf("GetConfig model_profiles.active_profile = %q, want the stored id verbatim",
			cfg.ModelProfiles.ActiveProfileID)
	}
	if cfg.ModelProfiles.ResolvedProfileID != config.ModelProfilesGenericProfileID {
		t.Fatalf("GetConfig model_profiles.resolved_profile_id = %q, want the generic soft fallback %q",
			cfg.ModelProfiles.ResolvedProfileID, config.ModelProfilesGenericProfileID)
	}
}

// TestDeleteModelProfile_ActiveConfigPersistFailureRollsBack: when config.yaml
// cannot be written, the delete aborts — the profile stays in the store and
// the active id keeps pointing at it.
func TestDeleteModelProfile_ActiveConfigPersistFailureRollsBack(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config.ModelProfiles.ActiveProfile = ""
	active := activateCustomModelProfile(t, f)

	f.configPath = "" // force the config.yaml persist to fail

	if err := f.DeleteModelProfile(active.ID); err == nil {
		t.Fatal("expected error when the config persist fails")
	}
	if f.config.ModelProfiles.ActiveProfile != active.ID {
		t.Errorf("active id = %q, want %q (rolled back)", f.config.ModelProfiles.ActiveProfile, active.ID)
	}
	modelProfilesStoredProfile(t, f, active.ID) // still in the store
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

// --- SelectModelProfile ---

func TestSelectModelProfile_PersistsActiveID(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	if err := f.SelectModelProfile("qwen3.8-27b"); err != nil {
		t.Fatalf("SelectModelProfile: %v", err)
	}
	if f.config.ModelProfiles.ActiveProfile != "qwen3.8-27b" {
		t.Errorf("in-memory active = %q, want qwen3.8-27b", f.config.ModelProfiles.ActiveProfile)
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if persisted.ModelProfiles.ActiveProfile != "qwen3.8-27b" {
		t.Errorf("persisted active = %q, want qwen3.8-27b", persisted.ModelProfiles.ActiveProfile)
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// Selecting a custom profile works the same way.
	if err := f.SelectModelProfile(active.ID); err != nil {
		t.Fatalf("SelectModelProfile(custom): %v", err)
	}
	if f.config.ModelProfiles.ActiveProfile != active.ID {
		t.Errorf("active = %q, want %q", f.config.ModelProfiles.ActiveProfile, active.ID)
	}
}

func TestSelectModelProfile_AlreadyActiveNoop(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	if err := f.SelectModelProfile(active.ID); err != nil {
		t.Fatalf("SelectModelProfile: %v", err)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0 (no-op)", mock.rebuildRouterCalls)
	}
}

func TestSelectModelProfile_UnknownAndEmptyRejected(t *testing.T) {
	f, _, _ := newTestAPI(t)

	for _, id := range []string{"ghost", ""} {
		if err := f.SelectModelProfile(id); err == nil {
			t.Errorf("expected error for profile id %q", id)
		}
	}
	if f.config.ModelProfiles.ActiveProfile == "ghost" {
		t.Error("rejected selection must not change the active id")
	}
}

// TestSelectModelProfile_PersistFailureRollsBack: a failed config.yaml write
// restores the previous active id so the rejected selection is
// indistinguishable from a rejected request.
func TestSelectModelProfile_PersistFailureRollsBack(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	prev := f.config.ModelProfiles.ActiveProfile

	f.configPath = ""
	if err := f.SelectModelProfile("qwen3.8-27b"); err == nil {
		t.Fatal("expected error when the config persist fails")
	}
	if f.config.ModelProfiles.ActiveProfile != prev {
		t.Errorf("active id = %q, want %q (rolled back)", f.config.ModelProfiles.ActiveProfile, prev)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

// --- SetModelProfilesEnabled ---

// TestSetModelProfilesEnabled_PersistsAndApplies verifies the master toggle is written to
// config.yaml, flips the in-memory value, and runs the shared ModelProfiles
// post-mutation tail (router rebuild) so the change takes effect for new
// sessions without a restart — in both directions.
func TestSetModelProfilesEnabled_PersistsAndApplies(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	if err := f.SetModelProfilesEnabled(true); err != nil {
		t.Fatalf("SetModelProfilesEnabled(true): %v", err)
	}
	if !f.config.ModelProfiles.Enabled {
		t.Error("in-memory ModelProfiles.Enabled = false, want true")
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !persisted.ModelProfiles.Enabled {
		t.Error("persisted ModelProfiles.Enabled = false, want true")
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}

	// Disabling persists false and rebuilds again (allowed regardless of gate).
	if err := f.SetModelProfilesEnabled(false); err != nil {
		t.Fatalf("SetModelProfilesEnabled(false): %v", err)
	}
	if f.config.ModelProfiles.Enabled {
		t.Error("in-memory ModelProfiles.Enabled = true, want false")
	}
	persisted, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if persisted.ModelProfiles.Enabled {
		t.Error("persisted ModelProfiles.Enabled = true, want false")
	}
	if mock.rebuildRouterCalls != 2 {
		t.Errorf("RebuildRouter called %d times, want 2", mock.rebuildRouterCalls)
	}
}

// TestSetModelProfilesEnabled_EnableWithoutExperimental verifies enabling succeeds with
// the experimental gate off: the master toggle is the only switch, so the enable
// flips the in-memory value, persists it, and runs the shared Model Profiles
// post-mutation tail (router rebuild).
func TestSetModelProfilesEnabled_EnableWithoutExperimental(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t) // experimental defaults to false

	if err := f.SetModelProfilesEnabled(true); err != nil {
		t.Fatalf("SetModelProfilesEnabled(true) with experimental off: %v", err)
	}
	if !f.config.ModelProfiles.Enabled {
		t.Error("in-memory ModelProfiles.Enabled = false, want true")
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !persisted.ModelProfiles.Enabled {
		t.Error("persisted ModelProfiles.Enabled = false, want true")
	}
	if mock.rebuildRouterCalls != 1 {
		t.Errorf("RebuildRouter called %d times, want 1", mock.rebuildRouterCalls)
	}
}

// TestSetModelProfilesEnabled_NoopWhenUnchanged verifies a request matching the stored
// value is a true no-op: no persist, no router rebuild.
func TestSetModelProfilesEnabled_NoopWhenUnchanged(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config.ModelProfiles.Enabled = true

	if err := f.SetModelProfilesEnabled(true); err != nil {
		t.Fatalf("SetModelProfilesEnabled(true): %v", err)
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0 (no-op)", mock.rebuildRouterCalls)
	}
}

// TestSetModelProfilesEnabled_PersistFailureRollsBack verifies a failed config.yaml write
// restores the previous value so the rejected toggle is indistinguishable from
// a rejected request.
func TestSetModelProfilesEnabled_PersistFailureRollsBack(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	f.configPath = filepath.Join(filepath.Dir(cfgPath), "missing", "config.yaml")

	if err := f.SetModelProfilesEnabled(true); err == nil {
		t.Fatal("expected an error when the config persist fails")
	}
	if f.config.ModelProfiles.Enabled {
		t.Error("ModelProfiles.Enabled = true, want false (rolled back)")
	}
	if mock.rebuildRouterCalls != 0 {
		t.Errorf("RebuildRouter called %d times, want 0", mock.rebuildRouterCalls)
	}
}

// TestSetModelProfilesEnabled_EmptyPathRejected verifies the config-path guard precedes
// any mutation.
func TestSetModelProfilesEnabled_EmptyPathRejected(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configPath = ""

	if err := f.SetModelProfilesEnabled(true); err == nil {
		t.Fatal("expected an error when the config path is not set")
	}
	if f.config.ModelProfiles.Enabled {
		t.Error("ModelProfiles.Enabled must not change when the path is missing")
	}
}

// TestSetModelProfilesEnabled_EmitsConfigUpdated verifies the (asynchronous)
// config:updated announcement so frontend consumers re-read the config without
// an app restart.
func TestSetModelProfilesEnabled_EmitsConfigUpdated(t *testing.T) {
	f, _, rec, db := newUpdateLLMConfigProjectHarness(t)
	defer func() { _ = db.Close() }()

	if err := f.SetModelProfilesEnabled(true); err != nil {
		t.Fatalf("SetModelProfilesEnabled(true): %v", err)
	}
	rec.waitFor(t, EventConfigUpdated)
}

// TestModelProfilesNilConfigRejected verifies the nil-config guard on every mutation.
func TestModelProfilesNilConfigRejected(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	name := "X"
	if _, err := f.CreateModelProfile("generic", "X"); err == nil {
		t.Error("CreateModelProfile must fail on nil config")
	}
	if err := f.UpdateModelProfile("any", ModelProfileUpdateRequest{Name: &name}); err == nil {
		t.Error("UpdateModelProfile must fail on nil config")
	}
	if err := f.DeleteModelProfile("any"); err == nil {
		t.Error("DeleteModelProfile must fail on nil config")
	}
	if err := f.SelectModelProfile("any"); err == nil {
		t.Error("SelectModelProfile must fail on nil config")
	}
	if err := f.SetModelProfilesEnabled(true); err == nil {
		t.Error("SetModelProfilesEnabled must fail on nil config")
	}
}

// TestModelProfileValues_RoundTrip_FullProfileLossless is the round-trip
// integration test: a fully-populated values payload written via
// UpdateModelProfile and read back via GetModelProfiles must survive losslessly.
// This exercises the converter pair (modelProfileConfigToValues /
// modelProfilesValuesToProfileConfig) end-to-end through the public API surface and the
// store persist path, covering EVERY field — including the ones the
// happy-path test omits (FewShot, ReasoningScaffold, ReasoningEffort, and all
// five loop-hardening thresholds) — so a future converter change that drops a
// field is caught.
func TestModelProfileValues_RoundTrip_FullProfileLossless(t *testing.T) {
	f, _, _ := newTestAPI(t)
	active := activateCustomModelProfile(t, f)

	want := ModelProfileValues{
		EssentialTools: ModelProfilesEssentialToolsValues{
			Enabled:       true,
			AlwaysPresent: []string{"read_file", "edit_file", "bash_exec", "semantic_search"},
			// Both non-default: the lossless claim covers the wait-tools knob too.
			CompactDescriptions: true,
			WaitTools:           false,
		},
		SystemPrompt: ModelProfilesSystemPromptResp{
			Lite:              true,
			FewShot:           true,
			ReasoningScaffold: true,
		},
		Sampling: ModelProfilesSamplingResp{
			Enabled:           true,
			Temperature:       0.15,
			TopP:              0.85,
			TopK:              40,
			RepetitionPenalty: 1.15,
			PresencePenalty:   1.5,
			ReasoningEffort:   "low",
		},
		LoopHardening: ModelProfilesLoopHardeningResp{
			Enabled:                      true,
			RepeatNudgeThreshold:         2,
			ParseErrorAbortThreshold:     3,
			FruitlessNudgeThreshold:      4,
			FruitlessAbortThreshold:      6,
			SameToolRepeatNudgeThreshold: 5,
		},
		Context: ModelProfilesContextResp{
			Enabled: true,
			Compaction: ModelProfilesCompactionResp{
				KeepLast:       6,
				BlockSize:      5,
				TriggerPercent: 80,
			},
			ToolOutputKeepLastN: 2,
			OutputTokenReserve:  8192,
		},
	}

	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(want)); err != nil {
		t.Fatalf("UpdateModelProfile failed: %v", err)
	}

	got := modelProfilesFindProfile(t, f.GetModelProfiles(), active.ID).Values

	if !reflect.DeepEqual(got.EssentialTools, want.EssentialTools) {
		t.Errorf("EssentialTools round-trip mismatch:\n got %+v\nwant %+v", got.EssentialTools, want.EssentialTools)
	}
	if got.EssentialTools.AlwaysPresent == nil {
		t.Error("AlwaysPresent is nil, want non-nil (normalized to [])")
	}
	// The write path stores wait_tools EXPLICITLY (never nil): the DTO carries
	// the resolved bool, so a saved custom profile never depends on the
	// nil-means-true load default.
	stored := modelProfilesStoredProfile(t, f, active.ID)
	if stored.Config.EssentialTools.WaitTools == nil || *stored.Config.EssentialTools.WaitTools {
		t.Errorf("stored wait_tools = %v, want an explicit false pointer", stored.Config.EssentialTools.WaitTools)
	}
	if got.SystemPrompt != want.SystemPrompt {
		t.Errorf("SystemPrompt round-trip mismatch:\n got %+v\nwant %+v", got.SystemPrompt, want.SystemPrompt)
	}
	if got.Sampling != want.Sampling {
		t.Errorf("Sampling round-trip mismatch:\n got %+v\nwant %+v", got.Sampling, want.Sampling)
	}
	if got.LoopHardening != want.LoopHardening {
		t.Errorf("LoopHardening round-trip mismatch:\n got %+v\nwant %+v", got.LoopHardening, want.LoopHardening)
	}
	if got.Context != want.Context {
		t.Errorf("Context round-trip mismatch:\n got %+v\nwant %+v", got.Context, want.Context)
	}
}

// --- GetConfig / maskAPIKey ---

func TestGetConfig_MasksAPIKeys(t *testing.T) {
	f, _, _ := newTestAPI(t)
	resp := f.GetConfig()
	if !resp.Loaded {
		t.Fatal("expected Loaded=true")
	}
	if resp.LLM.Anthropic["anthropic"].APIKey != maskedAPIKey {
		t.Errorf("API key not masked: got %q", resp.LLM.Anthropic["anthropic"].APIKey)
	}
}

func TestGetConfig_AnthropicCompatibleExposed(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"my-proxy": {APIKey: "real-proxy-key", BaseURL: "https://proxy.example.com", Models: []string{"claude-sonnet-4-20250514"}},
	}
	resp := f.GetConfig()
	if resp.LLM.AnthropicCompatible == nil {
		t.Fatal("expected non-nil anthropic_compatible map in response")
	}
	got, ok := resp.LLM.AnthropicCompatible["my-proxy"]
	if !ok {
		t.Fatal("expected 'my-proxy' in anthropic_compatible response")
	}
	if got.APIKey != maskedAPIKey {
		t.Errorf("anthropic_compatible API key not masked: got %q", got.APIKey)
	}
	if got.BaseURL != "https://proxy.example.com" {
		t.Errorf("anthropic_compatible base_url = %q, want 'https://proxy.example.com'", got.BaseURL)
	}
	if len(got.Models) != 1 || got.Models[0] != "claude-sonnet-4-20250514" {
		t.Errorf("anthropic_compatible models = %v, want [claude-sonnet-4-20250514]", got.Models)
	}
}

// countingTransport is the network canary for GetConfig's network-free
// guarantee: it counts every HTTP round trip attempted through it and fails
// each one immediately.
type countingTransport struct {
	calls atomic.Int32
}

func (t *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	t.calls.Add(1)
	return nil, errors.New("network access is forbidden in GetConfig")
}

// TestGetConfig_UnknownModelNoNetwork pins the network-free contract of
// GetConfig: with a live ModelRegistry wired and an enabled model unknown to
// every local tier, the call resolves from memory alone — no HuggingFace
// probe, no registered sources, no per-model latency. Before the switch to
// ResolveLocal this path fired an HTTP lookup (10s client timeout) per
// unknown model on every settings open.
func TestGetConfig_UnknownModelNoNetwork(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	transport := &countingTransport{}
	reg := llm.NewModelRegistry(nil)
	reg.SetHTTPClient(&http.Client{Transport: transport, Timeout: 10 * time.Second})
	mock.registry = reg

	// One known model per provider plus an unknown one: covers both the
	// metadata hit and the fallback path in a single GetConfig call.
	anthropicInst := f.config.LLM.Anthropic["anthropic"]
	anthropicInst.Models = []string{"claude-3-opus", "acme-unknown-model-xyz"}
	f.config.LLM.Anthropic["anthropic"] = anthropicInst
	f.config.LLM.ChatGPT = map[string]config.ChatGPTConfig{"chatgpt": {Models: []string{"gpt-4o"}}}

	start := time.Now()
	resp := f.GetConfig()
	elapsed := time.Since(start)

	if !resp.LLM.ModelsReady {
		t.Fatal("expected ModelsReady=true with a live registry wired")
	}
	if got := transport.calls.Load(); got != 0 {
		t.Fatalf("GetConfig attempted %d HTTP round trip(s); collectAllModels must resolve network-free", got)
	}
	// One accidental probe burns the registry's 10s HTTP timeout, far above
	// this budget; a memory-only read lands in the microseconds.
	if elapsed > 2*time.Second {
		t.Fatalf("GetConfig with an unknown model enabled took %v; expected an instant in-memory read", elapsed)
	}

	// Composition is unchanged: every enabled model appears, in provider
	// order (anthropic, then chatgpt), and known models keep their family
	// metadata.
	wantOrder := []struct{ name, provider string }{
		{"claude-3-opus", "anthropic"},
		{"acme-unknown-model-xyz", "anthropic"},
		{"gpt-4o", "chatgpt"},
	}
	if len(resp.LLM.AllModels) != len(wantOrder) {
		t.Fatalf("AllModels length = %d, want %d: %+v", len(resp.LLM.AllModels), len(wantOrder), resp.LLM.AllModels)
	}
	for i, want := range wantOrder {
		got := resp.LLM.AllModels[i]
		if got.Name != want.name || got.Provider != want.provider {
			t.Errorf("AllModels[%d] = {Name: %q, Provider: %q}, want {Name: %q, Provider: %q}", i, got.Name, got.Provider, want.name, want.provider)
		}
	}
	if got := resp.LLM.AllModels[2]; got.Family != "openai_flagship" {
		t.Errorf("gpt-4o family = %q, want openai_flagship (built-in metadata must still enrich known models)", got.Family)
	}
}

// TestGetConfig_NoRegistryKeepsModelsVisible guards the pre-init window: with
// no registry wired (ModelsReady=false) the configured models still appear so
// the model picker is never empty.
func TestGetConfig_NoRegistryKeepsModelsVisible(t *testing.T) {
	f, _, _ := newTestAPI(t)

	start := time.Now()
	resp := f.GetConfig()
	elapsed := time.Since(start)

	if resp.LLM.ModelsReady {
		t.Fatal("expected ModelsReady=false when no registry is wired")
	}
	if len(resp.LLM.AllModels) != 1 || resp.LLM.AllModels[0].Name != "claude-3-opus" {
		t.Fatalf("AllModels = %+v, want the single configured model", resp.LLM.AllModels)
	}
	if elapsed > 2*time.Second {
		t.Fatalf("GetConfig without a registry took %v; expected an instant in-memory read", elapsed)
	}
}

func TestMaskAPIKey_EnvVarPreserved(t *testing.T) {
	if got := maskAPIKey("${ANTHROPIC_API_KEY}"); got != "${ANTHROPIC_API_KEY}" {
		t.Errorf("env var reference should not be masked, got %q", got)
	}
}

func TestMaskAPIKey_Empty(t *testing.T) {
	if got := maskAPIKey(""); got != "" {
		t.Errorf("empty key should return empty, got %q", got)
	}
}

// --- SetLogLevel ---

func TestSetLogLevel_ValidLevels(t *testing.T) {
	f, _, _ := newTestAPI(t)
	for _, level := range []string{"debug", "INFO", "Warn", "ERROR"} {
		if err := f.SetLogLevel(level); err != nil {
			t.Errorf("SetLogLevel(%q) returned error: %v", level, err)
		}
	}
}

func TestSetLogLevel_InvalidLevel(t *testing.T) {
	f, _, _ := newTestAPI(t)
	err := f.SetLogLevel("TRACE")
	if err == nil {
		t.Fatal("expected error for invalid level")
	}
}

// --- ListProviderModels ---

func TestListProviderModels_OpenCodeGoCatalogDTO(t *testing.T) {
	entries := []string{
		`{"id":"Model","api":{"responses":{}}}`,
		`{"id":"model","api":{"chat-completions":{}}}`,
		`{"id":"MODEL"}`,
		`{"id":"Model"}`,
		`{"id":"Model","api":{"responses":{}}}`,
		`{"id":"conflict","api":{"responses":{}},"max_model_len":512000}`,
		`{"id":"conflict","api":{"chat-completions":{}}}`,
		`{"id":"mixed","api":{"responses":{},"chat-completions":{}}}`,
		`{"id":"mixed","api":{"responses":{}}}`,
		`{"id":"unsupported","api":{"chat-completions":{}}}`,
		`{"id":"unsupported","api":{"messages":{}}}`,
	}
	want := ProviderModelsResponse{
		Models: []string{"MODEL", "Model", "conflict", "mixed", "model", "unsupported"},
		Metadata: map[string]ModelMetadataInfo{
			"Model":    {Protocol: "responses"},
			"model":    {Protocol: "chat_completions"},
			"conflict": {ContextWindow: 512000},
		},
	}
	f, _, _ := newTestAPI(t)
	f.builderOverride = &core.OrchestratorBuilder{}
	req := ListProviderModelsRequest{
		Provider: "fixture-go", Type: "openai", APIKey: "fixture-key",
		BaseURL: "https://opencode.ai/inference/go/openai/v1",
	}

	// Keep serial while replacing the default transport used by the direct client.
	originalTransport := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = originalTransport })
	for _, order := range []string{"forward", "reversed"} {
		t.Run(order, func(t *testing.T) {
			body := `{"data":[` + strings.Join(entries, ",") + `]}`
			http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != http.MethodGet || r.URL.String() != "https://opencode.ai/inference/go/v1/models" {
					t.Errorf("ListProviderModels request = %s %s, want GET on the official catalog", r.Method, r.URL)
					return nil, errors.New("unexpected catalog request")
				}
				return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			got, err := f.ListProviderModels(req)
			if err != nil {
				t.Fatalf("ListProviderModels(%q): %v", req.Provider, err)
			}
			if diff := cmp.Diff(want, got); diff != "" {
				t.Errorf("ListProviderModels(%q) DTO mismatch (-want +got):\n%s", req.Provider, diff)
			}
		})
		slices.Reverse(entries)
	}
}

func TestListProviderModels_Delegates(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	mock.listProviderModelsRes = core.ProviderModelsListing{
		Models: []string{"model-a", "model-b"},
		Metadata: map[string]llm.ModelMetadata{
			"model-a": {ContextWindow: 512000},
		},
	}

	resp, err := f.ListProviderModels(ListProviderModelsRequest{Provider: "anthropic"})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if mock.listProviderModelsCalls != 1 {
		t.Errorf("ListProviderModels called %d times, want 1", mock.listProviderModelsCalls)
	}
	if len(resp.Models) != 2 || resp.Models[0] != "model-a" || resp.Models[1] != "model-b" {
		t.Errorf("models = %v, want [model-a model-b]", resp.Models)
	}
	// Metadata must be re-keyed from the builder's lowercased ids to the
	// exact names in Models.
	info, ok := resp.Metadata["model-a"]
	if !ok {
		t.Fatalf("metadata[model-a] missing: %+v", resp.Metadata)
	}
	if info.ContextWindow != 512000 {
		t.Errorf("metadata[model-a].context_window = %d, want 512000", info.ContextWindow)
	}
	if _, present := resp.Metadata["model-b"]; present {
		t.Errorf("metadata[model-b] present, want absent (no detector match)")
	}
}

// TestListProviderModels_DraftCompatibleProvider verifies that an unsaved
// OpenAI-compatible provider (not yet in config.yaml) can still fetch models
// when the settings UI supplies draft base_url / api_key / type. Without this
// merge, Fetch Models fails with "unknown provider" during first-run setup
// where saves are blocked until a default_model is chosen.
func TestListProviderModels_DraftCompatibleProvider(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	mock.listProviderModelsRes = core.ProviderModelsListing{Models: []string{"gpt-custom"}}

	resp, err := f.ListProviderModels(ListProviderModelsRequest{
		Provider: "custom",
		APIKey:   "sk-draft",
		BaseURL:  "https://api-llm.example.com/v1",
		Type:     "openai",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if len(resp.Models) != 1 || resp.Models[0] != "gpt-custom" {
		t.Errorf("models = %v, want [gpt-custom]", resp.Models)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	if mock.listProviderModelsLastProvider != "custom" {
		t.Errorf("provider = %q, want custom", mock.listProviderModelsLastProvider)
	}
	pc, ok := mock.listProviderModelsLastCfg.LLM.ProviderConfigs["custom"]
	if !ok {
		t.Fatal("expected custom to be injected into BuilderConfig")
	}
	if pc.ProviderType != "openai" {
		t.Errorf("ProviderType = %q, want openai", pc.ProviderType)
	}
	if pc.APIKey != "sk-draft" {
		t.Errorf("APIKey = %q, want sk-draft", pc.APIKey)
	}
	if pc.BaseURL != "https://api-llm.example.com/v1" {
		t.Errorf("BaseURL = %q, want https://api-llm.example.com/v1", pc.BaseURL)
	}
}

// TestListProviderModels_MaskedKeyFallsBackToSaved verifies that a masked
// sentinel from the UI does not wipe a saved API key when re-fetching models.
func TestListProviderModels_MaskedKeyFallsBackToSaved(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"lmstudio": {
			APIKey:  "sk-saved",
			BaseURL: "http://localhost:1234/v1",
			Models:  []string{"local"},
		},
	}
	mock.listProviderModelsRes = core.ProviderModelsListing{Models: []string{"local"}}

	_, err := f.ListProviderModels(ListProviderModelsRequest{
		Provider: "lmstudio",
		APIKey:   maskedAPIKey,
		BaseURL:  "http://localhost:1234/v1",
	})
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	mock.mu.Lock()
	defer mock.mu.Unlock()
	pc := mock.listProviderModelsLastCfg.LLM.ProviderConfigs["lmstudio"]
	if pc.APIKey != "sk-saved" {
		t.Errorf("APIKey = %q, want sk-saved (masked sentinel must fall back)", pc.APIKey)
	}
}

func TestListProviderModels_UnknownWithoutBaseURL(t *testing.T) {
	f, _, _ := newTestAPI(t)
	// The compatible-draft contract sends the explicit transport; the
	// base-URL advice only fits that shape.
	_, err := f.ListProviderModels(ListProviderModelsRequest{Provider: "ghost", Type: "openai"})
	if err == nil {
		t.Fatal("expected error for unknown provider without base URL")
	}
	if !strings.Contains(err.Error(), "unknown provider") {
		t.Errorf("error = %q, want mention of unknown provider", err)
	}
	if !strings.Contains(err.Error(), "set a base URL") {
		t.Errorf("error = %q, want the compatible-provider base-URL advice", err)
	}
}

// TestListProviderModels_UnknownTypedInstance pins the typed-instance branch:
// a draft typed instance carries no request type (the transport derives from
// the addressed instance) and has no base URL to set, so the guidance must
// point at saving rather than a base URL.
func TestListProviderModels_UnknownTypedInstance(t *testing.T) {
	f, _, _ := newTestAPI(t)
	_, err := f.ListProviderModels(ListProviderModelsRequest{Provider: "ghost"})
	if err == nil {
		t.Fatal("expected error for an unknown typed instance")
	}
	if !strings.Contains(err.Error(), "unknown provider") {
		t.Errorf("error = %q, want mention of unknown provider", err)
	}
	if !strings.Contains(err.Error(), "save the provider before fetching models") {
		t.Errorf("error = %q, want the typed-instance save-first advice", err)
	}
	if strings.Contains(err.Error(), "set a base URL") {
		t.Errorf("error = %q, typed instances have no base URL to set", err)
	}
}

func TestListProviderModels_EmptyProvider(t *testing.T) {
	f, _, _ := newTestAPI(t)
	_, err := f.ListProviderModels(ListProviderModelsRequest{})
	if err == nil {
		t.Fatal("expected error for empty provider")
	}
}

// --- UpdateLLMConfig: project-switch regression ---

// eventRecorder captures emitted event names in order.
type eventRecorder struct {
	mu     sync.Mutex
	events []string
	// emitted is closed and replaced under mu by every recorded event, so a
	// waiter is woken by the emission itself instead of polling for it.
	emitted chan struct{}
}

func (r *eventRecorder) emit(name string, _ ...any) {
	r.mu.Lock()
	r.events = append(r.events, name)
	prev := r.emitted
	r.emitted = make(chan struct{})
	r.mu.Unlock()
	if prev != nil {
		close(prev)
	}
}

// nextEvent returns a channel closed by the next recorded event. Callers take
// it BEFORE inspecting the recorded names, so an emission in between closes
// the channel they hold instead of being lost.
func (r *eventRecorder) nextEvent() <-chan struct{} {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.emitted == nil {
		r.emitted = make(chan struct{})
	}
	return r.emitted
}

func (r *eventRecorder) has(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, e := range r.events {
		if e == name {
			return true
		}
	}
	return false
}

// names returns a copy of the captured event names (for failure messages).
func (r *eventRecorder) names() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events...)
}

// waitFor blocks until the named event has been recorded. config:updated is
// dispatched asynchronously (emitConfigUpdated spawns a goroutine so the
// Wails dispatch never runs under configMu), so tests asserting it must
// synchronize on the emission — the recorder broadcasts one wake-up per
// recorded event, behind a hang watchdog that never decides absence.
func (r *eventRecorder) waitFor(t *testing.T, name string) {
	t.Helper()
	watchdog := time.NewTimer(10 * time.Second)
	defer watchdog.Stop()
	for {
		next := r.nextEvent()
		if r.has(name) {
			return
		}
		select {
		case <-next:
		case <-watchdog.C:
			t.Fatalf("timed out waiting for event %q; captured events: %v", name, r.names())
		}
	}
}

// newUpdateLLMConfigProjectHarness builds a FrontendAPI wired to a real
// project store + manager, a temp config file, a mock builder, and an
// event recorder. The returned project is a freshly created real project
// (not No Project). activeProjectID is left unset; callers set it as needed.
func newUpdateLLMConfigProjectHarness(t *testing.T) (*FrontendAPI, *project.ProjectInfo, *eventRecorder, *sql.DB) {
	t.Helper()
	ctx := context.Background()
	db := openProjectSwitchTestDB(t)

	projStore, err := project.NewSQLiteProjectStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create project store: %v", err)
	}
	agentDir := t.TempDir()
	projectManager := project.NewManager(projStore, agentDir, nil)
	createdProject, err := projectManager.CreateProject("Active Project", "")
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test project: %v", err)
	}

	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "config.yaml")
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	// Configure the provider backing the default model so the default is
	// resolvable (matches a valid post-save state). Without this, the
	// re-validation invariant in UpdateLLMConfig would clear a dangling
	// default before EnsureNoProject runs.
	cfg.LLM.DefaultModel = "anthropic/claude-3-opus"
	cfg.LLM.Anthropic = map[string]config.AnthropicConfig{
		"anthropic": {APIKey: "sk-test", Models: []string{"claude-3-opus"}},
	}

	rec := &eventRecorder{}
	f := &FrontendAPI{
		config:          cfg,
		configPath:      cfgPath,
		builderOverride: &mockBuilder{},
		projectManager:  projectManager,
		projStore:       projStore,
		agentDir:        agentDir,
		emitEvent:       rec.emit,
		appCtx:          func() context.Context { return ctx },
	}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	_ = ctx
	return f, createdProject, rec, db
}

// TestUpdateExperimentalFeatures_EmitsConfigUpdated verifies the
// config:updated announcement: every config mutation funneling through
// persistConfig emits it (asynchronously) so frontend consumers that are
// still in the "unknown/not latched" state — e.g. the experimental-features
// switch whose initial GetConfig landed during the startup race — can
// re-read the config without an app restart.
func TestUpdateExperimentalFeatures_EmitsConfigUpdated(t *testing.T) {
	f, _, rec, db := newUpdateLLMConfigProjectHarness(t)
	defer func() { _ = db.Close() }()

	if err := f.UpdateExperimentalFeatures(true); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	rec.waitFor(t, EventConfigUpdated)

	// The toggle itself must be reflected in the served config.
	if !f.experimentalFeaturesEnabled() {
		t.Fatal("expected experimental features to be enabled after the update")
	}
}

// TestUpdateExperimentalFeatures_DoesNotClearModelProfilesEnabled verifies that
// toggling the experimental gate leaves the Model Profiles master toggle
// untouched in both directions: Model Profiles is not gated by the
// experimental-features switch, so disabling the gate keeps the stored value.
func TestUpdateExperimentalFeatures_DoesNotClearModelProfilesEnabled(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	// Start from the "both on" state.
	f.config.Experimental.Enabled = true
	f.config.ModelProfiles.Enabled = true

	if err := f.UpdateExperimentalFeatures(false); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(false): %v", err)
	}
	if !f.config.ModelProfiles.Enabled {
		t.Error("in-memory ModelProfiles.Enabled = false, want it untouched (true) after disabling experimental features")
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !persisted.ModelProfiles.Enabled {
		t.Error("persisted ModelProfiles.Enabled = false, want it untouched (true)")
	}

	// Re-enabling the gate must not disturb it either.
	if err := f.UpdateExperimentalFeatures(true); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(true): %v", err)
	}
	if !f.config.ModelProfiles.Enabled {
		t.Error("in-memory ModelProfiles.Enabled = false after re-enabling experimental features, want true")
	}
	persisted, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("config.Load: %v", err)
	}
	if !persisted.ModelProfiles.Enabled {
		t.Error("persisted ModelProfiles.Enabled = false after re-enabling experimental features, want true")
	}
}

// TestUpdateExperimentalFeatures_InvokesHookAfterPersist verifies the desktop
// hook contract (ADR-101): the hook carried through the FrontendAPIConfig
// seam fires once per toggle, in both directions, and
// strictly AFTER the persist landed — the sidecar transition it drives must
// be the visible consequence of the persisted gate, never of an in-memory
// flip that failed to reach disk.
func TestUpdateExperimentalFeatures_InvokesHookAfterPersist(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	var calls []bool
	f.onExperimentalChanged = func(enabled bool) {
		persisted, err := config.Load(cfgPath)
		if err != nil {
			t.Errorf("config.Load inside the hook: %v", err)
			return
		}
		if persisted.Experimental.Enabled != enabled {
			t.Errorf("hook fired before the persist landed: persisted experimental.enabled = %v, want %v",
				persisted.Experimental.Enabled, enabled)
		}
		calls = append(calls, enabled)
	}

	if err := f.UpdateExperimentalFeatures(true); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(true): %v", err)
	}
	if err := f.UpdateExperimentalFeatures(false); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(false): %v", err)
	}
	if len(calls) != 2 || calls[0] != true || calls[1] != false {
		t.Fatalf("hook calls = %v, want [true false] in order", calls)
	}
}

// TestUpdateExperimentalFeatures_PersistFailureSkipsHook pins the negative
// half of the hook contract: a rejected disk write must not fire the desktop
// hook (the sidecar lifecycle follows PERSISTED operator intent), and the
// in-memory gate is rolled back so the applied gate never diverges from the
// persisted state — the failure surfaces as a returned error. The Warn is
// intercepted at its source (severity, message, payload) instead of leaking
// to the test output.
func TestUpdateExperimentalFeatures_PersistFailureSkipsHook(t *testing.T) {
	f, _, _ := newTestAPI(t)

	var logBuf bytes.Buffer
	f.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	hookRan := false
	f.onExperimentalChanged = func(bool) { hookRan = true }

	// Point the config at an unwritable path: the parent directory does not
	// exist, so the atomic write fails and the persist is rejected.
	f.configMu.Lock()
	f.configPath = filepath.Join(f.configPath, "missing-dir", "config.yaml")
	f.configMu.Unlock()

	err := f.UpdateExperimentalFeatures(true)
	if err == nil {
		t.Fatal("a failed persist must be returned as an error, not swallowed")
	}
	if !strings.Contains(err.Error(), "persisting experimental features toggle") {
		t.Errorf("error = %v, want it to name the failed persist", err)
	}
	// The missing-parent cause is classified structurally (fs.ErrNotExist
	// through the wrap chain), never by matching the logged strerror: OS-
	// localized messages ("no such file or directory" vs Windows' "The
	// system cannot find the file specified.") would fail the windows-latest
	// CI leg deterministically.
	if !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("error = %v, want it to wrap fs.ErrNotExist", err)
	}
	if hookRan {
		t.Error("the desktop hook fired despite the failed persist — it must follow persisted intent only")
	}
	if f.experimentalFeaturesEnabled() {
		t.Error("in-memory gate must be rolled back on a failed persist (no divergence from the persisted state)")
	}

	// Exactly one intercepted WARN names the failed persist.
	logs := logBuf.String()
	if n := strings.Count(logs, "level=WARN"); n != 1 {
		t.Fatalf("got %d WARN records, want exactly 1:\n%s", n, logs)
	}
	if !strings.Contains(logs, "failed to persist experimental features toggle") {
		t.Errorf("the WARN record must name the failed persist, got:\n%s", logs)
	}
}

// activeProjectIDOf reads f.activeProjectID under its lock.
func activeProjectIDOf(f *FrontendAPI) string {
	f.activeProjectMu.RLock()
	defer f.activeProjectMu.RUnlock()
	return f.activeProjectID
}

// TestUpdateLLMConfig_DoesNotSwitchAwayFromActiveProject verifies that
// saving LLM config while a real project is active never tears it down
// or emits project:switched. Previously UpdateLLMConfig unconditionally
// called SwitchProject(NoProjectID), yanking the user out of CODE mode
// mid-session on every debounced save.
func TestUpdateLLMConfig_DoesNotSwitchAwayFromActiveProject(t *testing.T) {
	f, activeProj, rec, db := newUpdateLLMConfigProjectHarness(t)
	defer func() { _ = db.Close() }()

	f.activeProjectMu.Lock()
	f.activeProjectID = activeProj.ID
	f.activeProjectPath = activeProj.WorkspacePath
	f.activeProjectMu.Unlock()

	if err := f.UpdateLLMConfig(LLMFullConfigRequest{DefaultModel: "anthropic/claude-3-opus"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if got := activeProjectIDOf(f); got != activeProj.ID {
		t.Fatalf("active project switched: got %q, want %q (must stay on the active real project)", got, activeProj.ID)
	}
	if rec.has(EventProjectSwitched) {
		t.Fatal("project:switched must not be emitted when a real project is active")
	}
}

// TestUpdateLLMConfig_EmitsBackendReadyOnlyWhenNoProjectFirstCreated
// verifies the first-run provisioning path: when No Project does not yet
// exist and no project is active, saving a valid LLM config emits
// backend:ready so the frontend refreshes its project list with the new
// No Project entry (its startup fallback lands CODE onboarding — it never
// auto-enters No Project) — but the backend still does not force a
// project:switched event.
func TestUpdateLLMConfig_EmitsBackendReadyOnlyWhenNoProjectFirstCreated(t *testing.T) {
	f, _, rec, db := newUpdateLLMConfigProjectHarness(t)
	defer func() { _ = db.Close() }()

	// No project active and No Project does not exist yet → first-run.
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{DefaultModel: "anthropic/claude-3-opus"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !rec.has(EventBackendReady) {
		t.Fatal("expected backend:ready on first-run No Project creation")
	}
	if rec.has(EventProjectSwitched) {
		t.Fatal("project:switched must not be emitted; the frontend's loadAndActivate refreshes the list without a forced switch — entering No Project stays the user's choice")
	}
	if got := activeProjectIDOf(f); got != "" {
		t.Fatalf("active project unexpectedly changed to %q; backend must not force-switch", got)
	}
}

// TestUpdateLLMConfig_NoEmitWhenNoProjectAlreadyExists verifies that
// mid-session config edits emit nothing once No Project already exists:
// the project list is unchanged, so re-emitting backend:ready would just
// cause redundant frontend work.
func TestUpdateLLMConfig_NoEmitWhenNoProjectAlreadyExists(t *testing.T) {
	f, activeProj, rec, db := newUpdateLLMConfigProjectHarness(t)
	defer func() { _ = db.Close() }()

	// Provision No Project up front so the config-save path has nothing to create.
	if _, err := f.projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("failed to seed No Project: %v", err)
	}

	f.activeProjectMu.Lock()
	f.activeProjectID = activeProj.ID
	f.activeProjectPath = activeProj.WorkspacePath
	f.activeProjectMu.Unlock()

	if err := f.UpdateLLMConfig(LLMFullConfigRequest{DefaultModel: "anthropic/claude-3-opus"}); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if rec.has(EventBackendReady) {
		t.Fatal("backend:ready must not be re-emitted when No Project already exists")
	}
	if rec.has(EventProjectSwitched) {
		t.Fatal("project:switched must not be emitted on mid-session config edits")
	}
	if got := activeProjectIDOf(f); got != activeProj.ID {
		t.Fatalf("active project switched: got %q, want %q", got, activeProj.ID)
	}
}

// --- UpdateLLMConfig: lock-convoy regression ---

// TestUpdateLLMConfig_ReadersNotBlockedDuringRebuild verifies that GetConfig
// (a configMu.RLock reader) completes while UpdateLLMConfig is inside its slow
// rebuild phase. Previously the whole update held configMu.Lock across the
// YAML persist and the router rebuild, convoying every reader behind the
// rebuild. The rebuild hook blocks RebuildRouter, so a passing reader proves
// configMu is released during the heavy phase.
func TestUpdateLLMConfig_ReadersNotBlockedDuringRebuild(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	rebuildStarted := make(chan struct{})
	release := make(chan struct{})
	mock.rebuildRouterHook = func(*core.BuilderConfig) {
		select {
		case <-rebuildStarted:
		default:
			close(rebuildStarted)
		}
		<-release // hold the rebuild phase open until the test lets go
	}

	updateDone := make(chan error, 1)
	go func() {
		updateDone <- f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "anthropic/claude-3-sonnet",
			Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
		})
	}()

	select {
	case <-rebuildStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("rebuild phase never started")
	}

	// The update is now blocked inside RebuildRouter. GetConfig must return
	// promptly: it takes configMu.RLock, which must be free during the heavy
	// phase. It must also observe the freshly applied (already mutated) config.
	type readerResult struct {
		resp ConfigResponse
		ok   bool
	}
	readerDone := make(chan readerResult, 1)
	go func() {
		resp := f.GetConfig()
		readerDone <- readerResult{resp: resp, ok: true}
	}()

	select {
	case res := <-readerDone:
		if !res.resp.Loaded {
			t.Error("GetConfig returned unloaded config during rebuild")
		}
		if res.resp.LLM.DefaultModel != "anthropic/claude-3-sonnet" {
			t.Errorf("GetConfig default_model = %q, want anthropic/claude-3-sonnet (mutation applied before rebuild)", res.resp.LLM.DefaultModel)
		}
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("GetConfig blocked while UpdateLLMConfig was in its rebuild phase — configMu lock convoy present")
	}

	close(release)
	if err := <-updateDone; err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
}

// TestUpdateLLMConfig_DeferredSavesSerializedInOrder verifies that overlapping
// (debounced) saves apply strictly in submission order under saveMu: while the
// first save is still mid-rebuild, a second save must not yet have mutated the
// in-memory config, and once both settle the router rebuilds happened in
// submission order and the persisted file matches the final in-memory state
// (the first save's persist can never overwrite the second save's state).
func TestUpdateLLMConfig_DeferredSavesSerializedInOrder(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	const (
		first      = "anthropic/claude-3-sonnet"
		second     = "anthropic/claude-3-haiku"
		firstBare  = "claude-3-sonnet"
		secondBare = "claude-3-haiku"
	)

	firstRebuildStarted := make(chan struct{})
	releaseFirst := make(chan struct{})
	// Entry hook: each save reports that it reached its serialization point
	// (before saveMu.Lock), so the mid-flight check below is a handshake
	// instead of a wall-clock sample.
	saveEnters := make(chan struct{}, 4)
	f.configEnterHook = func(name string) {
		if name != "UpdateLLMConfig" {
			return
		}
		select {
		case saveEnters <- struct{}{}:
		default:
		}
	}
	awaitSaveEnter := func() {
		t.Helper()
		watchdog := time.NewTimer(10 * time.Second)
		defer watchdog.Stop()
		select {
		case <-saveEnters:
		case <-watchdog.C:
			t.Fatal("hang: a save never reached its serialization point")
		}
	}
	mock.rebuildRouterHook = func(cfg *core.BuilderConfig) {
		if cfg.LLM.DefaultModel == first {
			select {
			case <-firstRebuildStarted:
			default:
				close(firstRebuildStarted)
			}
			<-releaseFirst
		}
	}

	saveErrs := make(chan error, 2)
	go func() {
		saveErrs <- f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: first,
			Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{firstBare}}},
		})
	}()

	// Wait until the first save is parked inside its rebuild phase.
	awaitSaveEnter()
	select {
	case <-firstRebuildStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("first save never reached its rebuild phase")
	}

	// Submit the second save; it must queue on saveMu behind the first.
	go func() {
		saveErrs <- f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: second,
			Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{secondBare}}},
		})
	}()

	// The second save has reached UpdateLLMConfig and can only mutate the
	// config after acquiring saveMu, which the first save holds until
	// releaseFirst — so the config must still reflect only the first save.
	awaitSaveEnter()
	f.configMu.RLock()
	mid := f.config.LLM.DefaultModel
	f.configMu.RUnlock()
	if mid != first {
		close(releaseFirst)
		t.Fatalf("second save mutated config before the first save completed: got %q, want %q", mid, first)
	}

	close(releaseFirst)
	for i := 0; i < 2; i++ {
		if err := <-saveErrs; err != nil {
			t.Fatalf("unexpected error from save %d: %v", i+1, err)
		}
	}

	if got := mock.routerCfgSnapshot(); len(got) != 2 || got[0] != first || got[1] != second {
		t.Fatalf("RebuildRouter order = %v, want [%s %s]", got, first, second)
	}

	// The persisted file must match the final in-memory state: serialization
	// prevents the first save's persist from landing after the second's.
	f.configMu.RLock()
	inMemory := f.config.LLM.DefaultModel
	f.configMu.RUnlock()
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to load persisted config: %v", err)
	}
	if persisted.LLM.DefaultModel != inMemory {
		t.Fatalf("persisted default_model = %q, want %q (in-memory final state)", persisted.LLM.DefaultModel, inMemory)
	}
}

// TestUpdateLLMConfig_RebuildNotRevertedByConcurrentConfigWriter verifies that
// the router rebuild in UpdateLLMConfig cannot roll back changes made by a
// config writer that mutates and rebuilds under configMu.Lock
// (SelectModelProfile, SetModelConfig). The rebuild must re-snapshot the
// config and hold configMu.RLock across snapshot + rebuild, so a concurrent
// writer's mutate+rebuild can never interleave between them and leave the
// router on a snapshot that predates its changes.
//
// The hook parks the FIRST RebuildRouter call (UpdateLLMConfig's) and records
// the essential-tools variant of each rebuild snapshot in application
// (completion) order: the active profile starts as a zero-valued custom one
// (variant off) and the concurrent SelectModelProfile(generic) switches to the
// generic profile (variant on). With the fix the order is [false (LLM save),
// true (profile switch)] — the switch's rebuild lands last and wins; without
// it the stale LLM-save rebuild completes after it and the router is left on
// [.., false].
func TestUpdateLLMConfig_RebuildNotRevertedByConcurrentConfigWriter(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	firstEntered := make(chan struct{})
	releaseFirst := make(chan struct{})
	var orderMu sync.Mutex
	calls := 0
	applied := make([]bool, 0, 2)
	mock.rebuildRouterHook = func(cfg *core.BuilderConfig) {
		orderMu.Lock()
		calls++
		mine := calls
		orderMu.Unlock()
		if mine == 1 {
			close(firstEntered)
			<-releaseFirst // hold the LLM save's rebuild open
		}
		orderMu.Lock()
		applied = append(applied, cfg.ModelProfiles.EssentialTools.Enabled)
		orderMu.Unlock()
	}

	aDone := make(chan error, 1)
	go func() {
		aDone <- f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "anthropic/claude-3-sonnet",
			Anthropic:    map[string]ProviderConfigRequest{"anthropic": {Models: &[]string{"claude-3-sonnet"}}},
		})
	}()

	// Wait until the LLM save is parked inside its rebuild phase.
	select {
	case <-firstEntered:
	case <-time.After(10 * time.Second):
		t.Fatal("LLM save never reached its rebuild phase")
	}

	// A config writer that is NOT serialized by saveMu races here. With the
	// fix it must block on configMu until the LLM save's rebuild completes.
	// The entry hook tells us the goroutine actually reached SelectModelProfile
	// (before its configMu.Lock), so "it cannot have completed" is observed at
	// a known point instead of after a wall-clock sample.
	profileEnters := make(chan struct{}, 1)
	f.configEnterHook = func(name string) {
		if name != "SelectModelProfile" {
			return
		}
		select {
		case profileEnters <- struct{}{}:
		default:
		}
	}
	bDone := make(chan error, 1)
	go func() {
		bDone <- f.SelectModelProfile(config.ModelProfilesGenericProfileID)
	}()
	enterWatchdog := time.NewTimer(10 * time.Second)
	defer enterWatchdog.Stop()
	select {
	case <-profileEnters:
	case <-enterWatchdog.C:
		close(releaseFirst)
		t.Fatal("hang: SelectModelProfile never reached its serialization point")
	}
	select {
	case err := <-bDone:
		close(releaseFirst)
		t.Fatalf("SelectModelProfile completed while UpdateLLMConfig was inside its rebuild phase — the rebuild snapshot can be stale (err=%v)", err)
	default:
		// Still blocked on configMu: expected under the fix.
	}

	close(releaseFirst)
	if err := <-aDone; err != nil {
		t.Fatalf("unexpected error from UpdateLLMConfig: %v", err)
	}
	if err := <-bDone; err != nil {
		t.Fatalf("unexpected error from SelectModelProfile: %v", err)
	}

	orderMu.Lock()
	got := append([]bool(nil), applied...)
	orderMu.Unlock()
	if len(got) != 2 || got[0] || !got[1] {
		t.Fatalf("router rebuild application order = %v, want [false true]: the router was left on a snapshot predating the concurrent model-profile update", got)
	}

	// Sanity: the profile switch survived in memory and on disk.
	f.configMu.RLock()
	inMemory := f.config.ModelProfiles.ActiveProfile
	f.configMu.RUnlock()
	if inMemory != config.ModelProfilesGenericProfileID {
		t.Fatalf("in-memory active profile = %q, want generic", inMemory)
	}
	persisted, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("failed to load persisted config: %v", err)
	}
	if persisted.ModelProfiles.ActiveProfile != config.ModelProfilesGenericProfileID {
		t.Fatal("persisted config lost the selected model-profile profile")
	}
}

// TestHasDefaultModel verifies the cheap default-model probe used by the
// settings close check: nil config reports false, an empty default_model
// reports false, and any configured default reports true — without touching
// the model registry or the network.
func TestHasDefaultModel(t *testing.T) {
	tests := []struct {
		name string
		api  *FrontendAPI
		want bool
	}{
		{name: "nil config", api: &FrontendAPI{}, want: false},
		{name: "empty default model", api: &FrontendAPI{config: &config.Config{}}, want: false},
		{name: "configured default model", api: &FrontendAPI{config: &config.Config{LLM: config.LLMConfig{DefaultModel: "anthropic/claude-sonnet-4"}}}, want: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.api.HasDefaultModel(); got != tc.want {
				t.Errorf("HasDefaultModel() = %v, want %v", got, tc.want)
			}
		})
	}
}

// --- Per-provider TLS pin (ADR-054) ---

// tlsPinFixture is a well-formed (base64 of 32 bytes) pin.
const tlsPinFixture = "k3J9vQ1Z0mF7hD2xS8pL4wR6tY5uI3oP1aE9cX0bN7g="

func strPtr(s string) *string { return &s }

// newPinnedTestAPI returns a test API whose config already holds one pinned
// openai-compatible provider and one pinned anthropic-compatible provider.
func newPinnedTestAPI(t *testing.T) (*FrontendAPI, *mockBuilder) {
	t.Helper()
	f, mock, _ := newTestAPI(t)
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"selfhosted": {
			BaseURL:        "https://llm.lan:8443/v1",
			APIKey:         "oc-key",
			Models:         []string{"qwen3"},
			TLSFingerprint: tlsPinFixture,
		},
	}
	f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"gateway": {
			BaseURL:        "https://claude.lan:8443",
			APIKey:         "ac-key",
			Models:         []string{"claude-3-opus"},
			TLSFingerprint: tlsPinFixture,
		},
	}
	return f, mock
}

// GetConfig must round-trip the persisted pin so the settings form can show
// it; providers without a pin report the empty string.
func TestGetConfig_ExposesTLSFingerprint(t *testing.T) {
	f, _ := newPinnedTestAPI(t)
	f.config.LLM.OpenAICompatible["plain"] = config.OpenAICompatibleConfig{
		BaseURL: "http://127.0.0.1:1234/v1", APIKey: "k", Models: []string{"llama"},
	}

	resp := f.buildLLMResponse()

	if got := resp.OpenAICompatible["selfhosted"].TLSFingerprint; got != tlsPinFixture {
		t.Errorf("openai_compatible pin = %q, want %q", got, tlsPinFixture)
	}
	if got := resp.AnthropicCompatible["gateway"].TLSFingerprint; got != tlsPinFixture {
		t.Errorf("anthropic_compatible pin = %q, want %q", got, tlsPinFixture)
	}
	if got := resp.OpenAICompatible["plain"].TLSFingerprint; got != "" {
		t.Errorf("unpinned provider pin = %q, want empty", got)
	}
	// The pin is not a secret, but the key next to it still must be masked.
	if resp.OpenAICompatible["selfhosted"].APIKey == "oc-key" {
		t.Error("API key must be masked in the config response")
	}
}

// The pointer sentinel: nil keeps the persisted pin. The settings dialog
// saves on a debounce with partial payloads, so a save that only touched the
// model list must not clear the pin.
func TestUpdateLLMConfig_NilTLSFingerprintKeepsPersistedPin(t *testing.T) {
	f, _ := newPinnedTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "selfhosted/qwen3",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"selfhosted": {
				BaseURL: "https://llm.lan:8443/v1",
				Models:  &[]string{"qwen3"},
				// TLSFingerprint omitted (nil) — only the model list changed.
			},
		},
		AnthropicCompatible: map[string]ProviderConfigRequest{
			"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"claude-3-opus"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	if got := f.config.LLM.OpenAICompatible["selfhosted"].TLSFingerprint; got != tlsPinFixture {
		t.Errorf("openai pin = %q, want the persisted %q preserved", got, tlsPinFixture)
	}
	if got := f.config.LLM.AnthropicCompatible["gateway"].TLSFingerprint; got != tlsPinFixture {
		t.Errorf("anthropic pin = %q, want the persisted %q preserved", got, tlsPinFixture)
	}
}

// A non-nil pointer applies verbatim: an explicit empty string CLEARS the pin
// (the user emptied the field), and a new value replaces the old one.
func TestUpdateLLMConfig_ExplicitTLSFingerprintAppliesVerbatim(t *testing.T) {
	const replacement = "Zm9vYmFyYmF6cXV1eDEyMzQ1Njc4OWFiY2RlZmdoaT0="

	t.Run("empty string clears the pin", func(t *testing.T) {
		f, _ := newPinnedTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, TLSFingerprint: strPtr("")},
			},
			AnthropicCompatible: map[string]ProviderConfigRequest{
				"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"claude-3-opus"}, TLSFingerprint: strPtr("")},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		if got := f.config.LLM.OpenAICompatible["selfhosted"].TLSFingerprint; got != "" {
			t.Errorf("openai pin = %q, want cleared", got)
		}
		if got := f.config.LLM.AnthropicCompatible["gateway"].TLSFingerprint; got != "" {
			t.Errorf("anthropic pin = %q, want cleared", got)
		}
	})

	t.Run("new value replaces the old pin", func(t *testing.T) {
		f, _ := newPinnedTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, TLSFingerprint: strPtr(replacement)},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		if got := f.config.LLM.OpenAICompatible["selfhosted"].TLSFingerprint; got != replacement {
			t.Errorf("openai pin = %q, want %q", got, replacement)
		}
	})

	t.Run("pin persists to disk", func(t *testing.T) {
		f, _, cfgPath := newTestAPI(t)
		f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
			"selfhosted": {BaseURL: "https://llm.lan:8443/v1", APIKey: "k", Models: []string{"qwen3"}},
		}
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, TLSFingerprint: strPtr(tlsPinFixture)},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		reloaded, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("reloading persisted config: %v", err)
		}
		if got := reloaded.LLM.OpenAICompatible["selfhosted"].TLSFingerprint; got != tlsPinFixture {
			t.Errorf("persisted pin = %q, want %q", got, tlsPinFixture)
		}
	})
}

// A brand-new (not yet persisted) provider with no pin must land with an
// empty pin, never inherit one.
func TestUpdateLLMConfig_NewProviderWithoutPin(t *testing.T) {
	f, _ := newPinnedTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "selfhosted/qwen3",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}},
			"brandnew":   {BaseURL: "http://127.0.0.1:1234/v1", Models: &[]string{"llama"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}
	if got := f.config.LLM.OpenAICompatible["brandnew"].TLSFingerprint; got != "" {
		t.Errorf("new provider pin = %q, want empty", got)
	}
}

func TestResolveTLSFingerprint(t *testing.T) {
	tests := []struct {
		name      string
		requested *string
		persisted string
		exists    bool
		want      string
	}{
		{"nil keeps persisted", nil, tlsPinFixture, true, tlsPinFixture},
		{"nil on a new provider yields empty", nil, "", false, ""},
		{"nil ignores a stale persisted value for a new provider", nil, tlsPinFixture, false, ""},
		{"explicit empty clears", strPtr(""), tlsPinFixture, true, ""},
		{"explicit value wins", strPtr("new"), tlsPinFixture, true, "new"},
		{"explicit value on a new provider", strPtr("new"), "", false, "new"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveTLSFingerprint(tc.requested, tc.persisted, tc.exists); got != tc.want {
				t.Errorf("resolveTLSFingerprint = %q, want %q", got, tc.want)
			}
		})
	}
}

// --- Per-provider auto-retry interval ---

func intPtr(i int) *int { return &i }

// newAutoRetryTestAPI returns a test API whose config already holds one
// openai-compatible and one anthropic-compatible provider with a persisted
// auto-retry interval, plus fixed providers with the default-off interval.
func newAutoRetryTestAPI(t *testing.T) (*FrontendAPI, *mockBuilder) {
	t.Helper()
	f, mock, _ := newTestAPI(t)
	f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
		"selfhosted": {
			BaseURL:          "https://llm.lan:8443/v1",
			APIKey:           "oc-key",
			Models:           []string{"qwen3"},
			AutoRetrySeconds: 30,
		},
	}
	f.config.LLM.AnthropicCompatible = map[string]config.AnthropicCompatibleConfig{
		"gateway": {
			BaseURL:          "https://claude.lan:8443",
			APIKey:           "ac-key",
			Models:           []string{"claude-3-opus"},
			AutoRetrySeconds: 45,
		},
	}
	return f, mock
}

// GetConfig (buildLLMResponse) must round-trip the persisted interval for
// providers so the settings form can show it; providers without an interval
// report the default 0.
func TestGetConfig_ExposesAutoRetrySeconds(t *testing.T) {
	f, _ := newAutoRetryTestAPI(t)
	f.config.LLM.OpenAICompatible["plain"] = config.OpenAICompatibleConfig{
		BaseURL: "http://127.0.0.1:1234/v1", APIKey: "k", Models: []string{"llama"},
	}

	resp := f.buildLLMResponse()

	if got := resp.OpenAICompatible["selfhosted"].AutoRetrySeconds; got != 30 {
		t.Errorf("openai_compatible interval = %d, want 30", got)
	}
	if got := resp.AnthropicCompatible["gateway"].AutoRetrySeconds; got != 45 {
		t.Errorf("anthropic_compatible interval = %d, want 45", got)
	}
	if got := resp.OpenAICompatible["plain"].AutoRetrySeconds; got != 0 {
		t.Errorf("unconfigured provider interval = %d, want 0", got)
	}
	// The untouched fixed providers retain the default-off interval.
	if got := resp.Anthropic["anthropic"].AutoRetrySeconds; got != 0 {
		t.Errorf("fixed anthropic interval = %d, want 0", got)
	}
	if got := resp.ChatGPT["chatgpt"].AutoRetrySeconds; got != 0 {
		t.Errorf("fixed chatgpt interval = %d, want 0", got)
	}
	// The clamping bound travels with the response so the Settings form
	// clamps against the backend's actual limit (single source of truth —
	// must equal config.MaxAutoRetrySeconds, the value validate() enforces).
	if got := resp.AutoRetryMaxSeconds; got != config.MaxAutoRetrySeconds() || got <= 0 {
		t.Errorf("auto_retry_max_seconds = %d, want %d", got, config.MaxAutoRetrySeconds())
	}
}

// The pointer sentinel: nil keeps the persisted interval. The settings dialog
// saves on a debounce with partial payloads, so a save that only touched the
// model list must not reset the retry timer.
func TestUpdateLLMConfig_NilAutoRetrySecondsKeepsPersistedInterval(t *testing.T) {
	f, _ := newAutoRetryTestAPI(t)

	err := f.UpdateLLMConfig(LLMFullConfigRequest{
		DefaultModel: "selfhosted/qwen3",
		OpenAICompatible: map[string]ProviderConfigRequest{
			"selfhosted": {
				BaseURL: "https://llm.lan:8443/v1",
				Models:  &[]string{"qwen3"},
				// AutoRetrySeconds omitted (nil) — only the model list changed.
			},
		},
		AnthropicCompatible: map[string]ProviderConfigRequest{
			"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"claude-3-opus"}},
		},
	})
	if err != nil {
		t.Fatalf("UpdateLLMConfig: %v", err)
	}

	if got := f.config.LLM.OpenAICompatible["selfhosted"].AutoRetrySeconds; got != 30 {
		t.Errorf("openai interval = %d, want the persisted 30 preserved", got)
	}
	if got := f.config.LLM.AnthropicCompatible["gateway"].AutoRetrySeconds; got != 45 {
		t.Errorf("anthropic interval = %d, want the persisted 45 preserved", got)
	}
}

// A non-nil pointer applies verbatim: an explicit 0 DISABLES the retry timer
// (the user cleared the field), and a new value replaces the old one. A
// brand-new provider never inherits a stale interval.
func TestUpdateLLMConfig_ExplicitAutoRetrySecondsAppliesVerbatim(t *testing.T) {
	t.Run("explicit zero disables the timer", func(t *testing.T) {
		f, _ := newAutoRetryTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, AutoRetrySeconds: intPtr(0)},
			},
			AnthropicCompatible: map[string]ProviderConfigRequest{
				"gateway": {BaseURL: "https://claude.lan:8443", Models: &[]string{"claude-3-opus"}, AutoRetrySeconds: intPtr(0)},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		if got := f.config.LLM.OpenAICompatible["selfhosted"].AutoRetrySeconds; got != 0 {
			t.Errorf("openai interval = %d, want disabled (0)", got)
		}
		if got := f.config.LLM.AnthropicCompatible["gateway"].AutoRetrySeconds; got != 0 {
			t.Errorf("anthropic interval = %d, want disabled (0)", got)
		}
	})

	t.Run("new value replaces the old interval", func(t *testing.T) {
		f, _ := newAutoRetryTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, AutoRetrySeconds: intPtr(120)},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		if got := f.config.LLM.OpenAICompatible["selfhosted"].AutoRetrySeconds; got != 120 {
			t.Errorf("openai interval = %d, want 120", got)
		}
		// The untouched compatible provider keeps its own persisted interval.
		if got := f.config.LLM.AnthropicCompatible["gateway"].AutoRetrySeconds; got != 45 {
			t.Errorf("anthropic interval = %d, want the persisted 45 preserved", got)
		}
	})

	t.Run("new provider never inherits an interval", func(t *testing.T) {
		f, _ := newAutoRetryTestAPI(t)
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}},
				"brandnew":   {BaseURL: "http://127.0.0.1:1234/v1", Models: &[]string{"llama"}},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		if got := f.config.LLM.OpenAICompatible["brandnew"].AutoRetrySeconds; got != 0 {
			t.Errorf("new provider interval = %d, want 0", got)
		}
	})

	t.Run("interval persists to disk", func(t *testing.T) {
		f, _, cfgPath := newTestAPI(t)
		f.config.LLM.OpenAICompatible = map[string]config.OpenAICompatibleConfig{
			"selfhosted": {BaseURL: "https://llm.lan:8443/v1", APIKey: "k", Models: []string{"qwen3"}},
		}
		err := f.UpdateLLMConfig(LLMFullConfigRequest{
			DefaultModel: "selfhosted/qwen3",
			OpenAICompatible: map[string]ProviderConfigRequest{
				"selfhosted": {BaseURL: "https://llm.lan:8443/v1", Models: &[]string{"qwen3"}, AutoRetrySeconds: intPtr(30)},
			},
		})
		if err != nil {
			t.Fatalf("UpdateLLMConfig: %v", err)
		}
		reloaded, err := config.Load(cfgPath)
		if err != nil {
			t.Fatalf("reloading persisted config: %v", err)
		}
		if got := reloaded.LLM.OpenAICompatible["selfhosted"].AutoRetrySeconds; got != 30 {
			t.Errorf("persisted interval = %d, want 30", got)
		}
	})
}

func TestResolveAutoRetrySeconds(t *testing.T) {
	tests := []struct {
		name      string
		requested *int
		persisted int
		exists    bool
		want      int
	}{
		{"nil keeps persisted", nil, 30, true, 30},
		{"nil on a new provider yields 0", nil, 0, false, 0},
		{"nil ignores a stale persisted value for a new provider", nil, 30, false, 0},
		{"explicit zero disables", intPtr(0), 30, true, 0},
		{"explicit value wins", intPtr(120), 30, true, 120},
		{"explicit value on a new provider", intPtr(60), 0, false, 60},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := resolveAutoRetrySeconds(tc.requested, tc.persisted, tc.exists); got != tc.want {
				t.Errorf("resolveAutoRetrySeconds = %d, want %d", got, tc.want)
			}
		})
	}
}

func TestApplyListProviderModelsOverrides_TLSFingerprintSentinel(t *testing.T) {
	newCfg := func(pin string) *core.BuilderConfig {
		return &core.BuilderConfig{
			LLM: core.BuilderLLMConfig{
				ProviderConfigs: map[string]core.BuilderProviderConfig{
					"selfhosted": {
						ProviderType:   "openai",
						APIKey:         "saved-key",
						BaseURL:        "https://llm.lan:8443/v1",
						Models:         []string{"qwen3"},
						TLSFingerprint: pin,
					},
				},
			},
			ExpandEnvVars: func(s string) string { return s },
		}
	}

	t.Run("nil keeps the saved pin", func(t *testing.T) {
		cfg := newCfg(tlsPinFixture)
		if err := applyListProviderModelsOverrides(cfg, ListProviderModelsRequest{Provider: "selfhosted"}); err != nil {
			t.Fatalf("applyListProviderModelsOverrides: %v", err)
		}
		if got := cfg.LLM.ProviderConfigs["selfhosted"].TLSFingerprint; got != tlsPinFixture {
			t.Errorf("pin = %q, want the saved %q", got, tlsPinFixture)
		}
	})

	t.Run("explicit draft empty wins over the saved pin", func(t *testing.T) {
		cfg := newCfg(tlsPinFixture)
		req := ListProviderModelsRequest{Provider: "selfhosted", TLSFingerprint: strPtr("")}
		if err := applyListProviderModelsOverrides(cfg, req); err != nil {
			t.Fatalf("applyListProviderModelsOverrides: %v", err)
		}
		if got := cfg.LLM.ProviderConfigs["selfhosted"].TLSFingerprint; got != "" {
			t.Errorf("pin = %q, want the draft empty value to win", got)
		}
	})

	t.Run("draft pin reaches an unsaved provider", func(t *testing.T) {
		cfg := newCfg("")
		req := ListProviderModelsRequest{
			Provider:       "brandnew",
			BaseURL:        "https://new.lan:8443/v1",
			APIKey:         "k",
			TLSFingerprint: strPtr(tlsPinFixture),
		}
		if err := applyListProviderModelsOverrides(cfg, req); err != nil {
			t.Fatalf("applyListProviderModelsOverrides: %v", err)
		}
		if got := cfg.LLM.ProviderConfigs["brandnew"].TLSFingerprint; got != tlsPinFixture {
			t.Errorf("pin = %q, want the draft %q", got, tlsPinFixture)
		}
	})
}

// --- GetProviderTLSCertificate ---

func TestGetProviderTLSCertificate_ReturnsServerSPKI(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	f, _ := newPinnedTestAPI(t)
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
	if err != nil {
		t.Fatalf("GetProviderTLSCertificate: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

// The "Get" button is unconditional with respect to the configured pin: the
// result is identical whether the provider is unpinned, correctly pinned, or
// pinned to a value that does not match the server at all.
func TestGetProviderTLSCertificate_IndependentOfConfiguredPin(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	for _, pin := range []string{"", tlsPinFixture, want} {
		f, _ := newPinnedTestAPI(t)
		f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
			BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"}, TLSFingerprint: pin,
		}

		resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
		if err != nil {
			t.Fatalf("configured pin %q: GetProviderTLSCertificate: %v", pin, err)
		}
		if resp.Fingerprint != want {
			t.Errorf("configured pin %q: fingerprint = %q, want %q", pin, resp.Fingerprint, want)
		}
	}
}

// --- Notification banner timeout ---

func TestNotificationBannerTimeout_RoundTrip(t *testing.T) {
	f, _, _ := newTestAPI(t)

	// The two sentinels plus an explicit lifetime must all persist and read
	// back unchanged — especially 0, which is a real value ("never expire"),
	// not an unset field.
	for _, seconds := range []int{
		config.NotificationBannerTimeoutDaemonDefault,
		config.NotificationBannerTimeoutNever,
		30,
		config.NotificationBannerTimeoutMaxSeconds,
	} {
		if err := f.SetNotificationBannerTimeout(seconds); err != nil {
			t.Fatalf("SetNotificationBannerTimeout(%d): %v", seconds, err)
		}
		if got := f.GetNotificationBannerTimeout(); got != seconds {
			t.Errorf("GetNotificationBannerTimeout() = %d, want %d", got, seconds)
		}
	}
}

// The draft base URL from the settings form wins over the persisted one, so
// "Get" works on an endpoint the user just typed and has not saved.
func TestGetProviderTLSCertificate_DraftBaseURLWins(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	f, _ := newPinnedTestAPI(t)
	// The persisted base URL points nowhere reachable; the draft must win.
	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "selfhosted",
		BaseURL:  srv.URL + "/v1",
	})
	if err != nil {
		t.Fatalf("GetProviderTLSCertificate: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

// ${VAR} in a base URL is expanded like on every other dial path; a literal
// "${...}" would fail url.Parse.
func TestGetProviderTLSCertificate_ExpandsEnvVars(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	t.Setenv("C0WRK_TEST_LLM_BASE_URL", srv.URL+"/v1")

	f, _ := newPinnedTestAPI(t)
	f.config.LLM.OpenAICompatible["envprovider"] = config.OpenAICompatibleConfig{
		BaseURL: "${C0WRK_TEST_LLM_BASE_URL}", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "envprovider"})
	if err != nil {
		t.Fatalf("GetProviderTLSCertificate: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

// ADR-179 removes the old direct-only gate: the probe now follows the
// EFFECTIVE dial path, so a global proxy carries the handshake through a
// CONNECT tunnel and returns exactly the SPKI a saved pin will be verified
// against on that same path. The bypass list is set to something that does
// NOT match the endpoint so the re-arm rule (ADR-054) does not kick in —
// see TestGetProviderTLSCertificate_BypassedHostAllowed for the bypassed
// case.
func TestGetProviderTLSCertificate_TunnelsThroughGlobalProxy(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())
	proxySrv := newConnectProxy(t)

	f, _ := newPinnedTestAPI(t)
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = proxySrv.URL
	f.config.Proxy.BypassList = []string{"internal.corp"} // does not match srv's host
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
	if err != nil {
		t.Fatalf("GetProviderTLSCertificate through the global proxy: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

// The provider's draft proxy_url wins STRICTLY over the global posture
// (ADR-179): the global proxy here is a dead port, so success proves the
// tunnel went through the DRAFT proxy, and a dead DRAFT proxy must fail
// (no silent fallback to the global one).
func TestGetProviderTLSCertificate_DraftProxyURLWins(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())
	proxySrv := newConnectProxy(t)

	f, _ := newPinnedTestAPI(t)
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://127.0.0.1:1" // dead: the draft must supersede it
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &proxySrv.URL,
	})
	if err != nil {
		t.Fatalf("GetProviderTLSCertificate through the draft proxy: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}

	// The mirrored negative: a dead draft proxy_url fails — the probe never
	// falls back to the (working) global posture, because the provider's
	// own proxy is the strict route.
	deadDraft := "http://127.0.0.1:1"
	_, err = f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &deadDraft,
	})
	if err == nil {
		t.Fatal("a dead draft proxy_url must fail the probe (strict route, no global fallback)")
	}
}

// The probe must never bless a URL the save boundary would reject: the raw
// draft proxy_url passes the same ValidateProviderProxyURL gate
// UpdateLLMConfig enforces (ADR-179 decision 4) — a scheme-less spelling the
// runtime would silently normalize fails here with the save's exact error,
// so a fetched fingerprint always pins a persistable path.
func TestGetProviderTLSCertificate_DraftProxyURLPassesSaveGate(t *testing.T) {
	srv := newCertificateProbeServer(t)

	f, _ := newPinnedTestAPI(t)
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	schemeless := "proxy.lan:3128"
	_, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &schemeless,
	})
	if err == nil || !strings.Contains(err.Error(), "must use the http, https or socks5 scheme") {
		t.Fatalf("scheme-less draft proxy_url error = %v, want the save gate's scheme error", err)
	}

	// The gate is the save gate verbatim, so its other rejections surface
	// identically — an unsupported scheme never reaches the tunnel either.
	badScheme := "ftp://proxy.lan:3128"
	_, err = f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &badScheme,
	})
	if err == nil || !strings.Contains(err.Error(), "must use the http, https or socks5 scheme") {
		t.Fatalf("ftp draft proxy_url error = %v, want the save gate's scheme error", err)
	}

	// A ${VAR} reference passes the same gate it would pass at save time and
	// expands for the dial; with the variable unset here it expands to an
	// empty override, so the probe reports the no-proxy dial path by falling
	// through to the direct handshake rather than a gate error.
	t.Setenv("PROBE_PROXY_VAR", "")
	// (The expansion-empties-override case is dial-path behavior, asserted by
	// the builder tests; here we only pin that the gate itself lets the
	// reference through without the save gate's scheme error.)
	envRef := "${PROBE_PROXY_VAR}"
	if _, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &envRef,
	}); err != nil && strings.Contains(err.Error(), "must use the http, https or socks5 scheme") {
		t.Fatalf("env-referencing draft proxy_url must pass the gate, got: %v", err)
	}
}

// The probe request's proxy_url rides the pointer sentinel (ADR-179), the
// same contract the ListProviderModels drafts use: nil = the field was
// untouched, the persisted override stays in effect; an explicit "" = the
// operator CLEARED the field, so the probe must dial the global posture and
// must NOT resurrect the persisted URL the upcoming save will drop — the
// fingerprint it returns stays exactly what the post-save dial path will
// verify a pin against.
func TestGetProviderTLSCertificate_ProxyURLSentinel(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())
	proxySrv := newConnectProxy(t) // the working persisted override

	f, _ := newPinnedTestAPI(t)
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://127.0.0.1:1" // dead global posture
	// Clear the default bypass list: the "" leg must actually attempt the
	// (dead) global proxy, not classify the loopback target as bypassed.
	f.config.Proxy.BypassList = []string{}
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
		ProxyURL: proxySrv.URL,
	}

	// nil: the untouched field keeps the persisted override — the strict
	// route through it succeeds (the dead global posture is ignored).
	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
	if err != nil {
		t.Fatalf("nil draft must keep the persisted proxy: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}

	// Explicit "": the cleared field must not resurrect the persisted URL —
	// the probe falls to the global posture, whose dead port fails it.
	_, err = f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: strPtr(""),
	})
	if err == nil {
		t.Fatal(`an explicit "" draft must clear the persisted proxy (the probe resurrected it instead of falling to the global posture)`)
	}
}

// tls_cert_dir is expanded at use time like every other env-referenced
// dial-path input: the proxied leg trusts the CA pool the directory defines,
// so an https CONNECT proxy signed by that CA is reachable exactly like the
// chat path — and a broken expansion (the var unset) fails it closed with a
// handshake error instead of silently trusting the system pool.
func TestGetProviderTLSCertificate_ExpandsEnvRefCertDir(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())
	certDir := t.TempDir()
	proxySrv := newTLSConnectProxy(t, writeProxyCA(t, certDir))

	newAPI := func(certDirRef string) *FrontendAPI {
		f, _ := newPinnedTestAPI(t)
		f.config.Proxy.Enabled = true
		f.config.Proxy.TLSCertDir = certDirRef
		f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
			BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
		}
		return f
	}
	draft := proxySrv.URL

	// The env reference resolves: the proxy leg trusts the CA and succeeds.
	t.Setenv("C0WRK_TEST_TLS_CERT_DIR", certDir)
	resp, err := newAPI("${C0WRK_TEST_TLS_CERT_DIR}").GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &draft,
	})
	if err != nil {
		t.Fatalf("probe through the https proxy with the env-ref cert dir: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}

	// A broken expansion (the variable absent — t.Setenv above lives for the
	// whole test, so the negative uses its own reference) must not silently
	// fall back to the system pool: the operator pointed the dial path at
	// anchors it then cannot load — the probe fails so the operator sees it.
	_, err = newAPI("${C0WRK_TEST_TLS_CERT_DIR_ABSENT}").GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
		Provider: "probe",
		ProxyURL: &draft,
	})
	if err == nil {
		t.Fatal("a broken cert-dir expansion must fail the https-proxy leg (it fell back to the system CA pool)")
	}
}

// Bypass re-arms the pin (ADR-054): for a host on proxy.bypass_list the dial
// is direct, so the Get probe is meaningful again and must be allowed — the
// fingerprint it fetches applies once saved.
func TestGetProviderTLSCertificate_BypassedHostAllowed(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	f, _ := newPinnedTestAPI(t)
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = "http://proxy.lan:3128"
	host, _ := url.Parse(srv.URL)
	f.config.Proxy.BypassList = []string{host.Hostname()}
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
	if err != nil {
		t.Fatalf("a bypassed host must keep the Get probe available: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

// An enabled-but-empty proxy URL dials directly (the proxy.BuildTransport
// rule), so the pin stays meaningful and the button keeps working.
func TestGetProviderTLSCertificate_EnabledButEmptyProxyURLStillWorks(t *testing.T) {
	srv := newCertificateProbeServer(t)
	want := llmtls.SPKIFingerprint(srv.Certificate())

	f, _ := newPinnedTestAPI(t)
	f.config.Proxy.Enabled = true
	f.config.Proxy.URL = ""
	f.config.LLM.OpenAICompatible["probe"] = config.OpenAICompatibleConfig{
		BaseURL: srv.URL + "/v1", APIKey: "k", Models: []string{"m"},
	}

	resp, err := f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{Provider: "probe"})
	if err != nil {
		t.Fatalf("an enabled-but-empty proxy must not block the probe: %v", err)
	}
	if resp.Fingerprint != want {
		t.Errorf("fingerprint = %q, want %q", resp.Fingerprint, want)
	}
}

func TestGetProviderTLSCertificate_Errors(t *testing.T) {
	f, _ := newPinnedTestAPI(t)
	// A fixed provider has no base_url at all.
	f.config.LLM.OpenAICompatible["nourl"] = config.OpenAICompatibleConfig{APIKey: "k", Models: []string{"m"}}

	tests := []struct {
		name string
		req  GetProviderTLSCertificateRequest
	}{
		{"empty provider", GetProviderTLSCertificateRequest{}},
		{"provider without a base URL", GetProviderTLSCertificateRequest{Provider: "nourl"}},
		{"fixed provider", GetProviderTLSCertificateRequest{Provider: "anthropic"}},
		{"unknown provider", GetProviderTLSCertificateRequest{Provider: "nope"}},
		{"unreachable draft URL", GetProviderTLSCertificateRequest{Provider: "selfhosted", BaseURL: "https://127.0.0.1:1/v1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := f.GetProviderTLSCertificate(tc.req)
			if err == nil {
				t.Fatalf("expected an error, got fingerprint %q", resp.Fingerprint)
			}
			if resp.Fingerprint != "" {
				t.Errorf("fingerprint must be empty on error, got %q", resp.Fingerprint)
			}
		})
	}
}

// The probe must not hold configMu across its network call.
//
// The assertion contends with a WRITER, not a reader: the probe takes a READ
// lock, and two readers never block each other, so a concurrent GetConfig
// cannot detect the regression. A writer can — and a parked reader plus one
// waiting writer is exactly the chain that freezes the settings dialog,
// because Go's RWMutex blocks every new reader once a writer is queued.
//
// The dial below accepts the TCP connection and never completes the
// handshake, so the probe is parked inside the network call for the duration
// of the assertion.
func TestGetProviderTLSCertificate_DoesNotHoldConfigMuAcrossDial(t *testing.T) {
	handshakeStarted := make(chan struct{})
	release := make(chan struct{})

	var lc net.ListenConfig
	listener, err := lc.Listen(context.Background(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	defer func() { _ = listener.Close() }()

	go func() {
		conn, aerr := listener.Accept()
		if aerr != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		// Accept the TCP connection but never complete the TLS handshake,
		// so FetchFingerprint is parked inside the network call.
		close(handshakeStarted)
		<-release
	}()

	f, _ := newPinnedTestAPI(t)
	probeDone := make(chan struct{})
	go func() {
		defer close(probeDone)
		_, _ = f.GetProviderTLSCertificate(GetProviderTLSCertificateRequest{
			Provider: "selfhosted",
			BaseURL:  "https://" + listener.Addr().String() + "/v1",
		})
	}()

	select {
	case <-handshakeStarted:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("the probe never reached the network")
	}

	// configMu must be fully free while the handshake is parked: a writer
	// has to be able to take it. A held read lock would block this.
	writeDone := make(chan struct{})
	go func() {
		defer close(writeDone)
		f.configMu.Lock()
		f.config.LLM.DefaultModel = "written-under-lock"
		f.configMu.Unlock()
	}()
	select {
	case <-writeDone:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("a concurrent config write blocked: configMu is held across the TLS dial")
	}

	// And with no writer queued, readers stay responsive too.
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		f.configMu.RLock()
		_ = f.config.LLM.DefaultModel
		f.configMu.RUnlock()
	}()
	select {
	case <-readDone:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("a concurrent config read blocked")
	}

	close(release)
	select {
	case <-probeDone:
	case <-time.After(llmtls.FetchFingerprintTimeout + 3*time.Second):
		t.Fatal("the probe did not return")
	}
}

// --- UpdateProxySettings locking ---

// TestUpdateProxySettings_ReadersNotBlockedDuringRebuild verifies that
// GetConfig completes while UpdateProxySettings is inside its propagation
// phase. That phase (RebuildProxy) restarts the MCP gateway and rebuilds the
// router and judge, each waiting on builder readiness with its own
// 30-second budget; the whole update used to hold configMu.Lock across it,
// convoying every reader — the settings dialog froze for as long as the
// rebuild took. Mirrors TestUpdateLLMConfig_ReadersNotBlockedDuringRebuild.
func TestUpdateProxySettings_ReadersNotBlockedDuringRebuild(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	rebuildStarted := make(chan struct{})
	release := make(chan struct{})
	mock.rebuildProxyHook = func(*core.BuilderConfig) {
		select {
		case <-rebuildStarted:
		default:
			close(rebuildStarted)
		}
		<-release // hold the propagation phase open
	}

	updateDone := make(chan error, 1)
	go func() {
		updateDone <- f.UpdateProxySettings(ProxySettingsRequest{
			Enabled: true,
			URL:     "http://proxy.lan:3128",
		})
	}()

	select {
	case <-rebuildStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("proxy rebuild phase never started")
	}

	// A reader must return promptly and observe the already-applied mutation.
	readerDone := make(chan ConfigResponse, 1)
	go func() { readerDone <- f.GetConfig() }()

	select {
	case resp := <-readerDone:
		if !resp.Proxy.Enabled {
			t.Error("GetConfig did not observe the applied proxy mutation")
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("GetConfig blocked while UpdateProxySettings was in its rebuild phase — configMu lock convoy present")
	}

	// A WRITER must get in too. This is the assertion that actually catches
	// the regression: two readers never block each other, but a queued writer
	// also stops every subsequent reader, which is what froze the dialog.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		f.configMu.Lock()
		f.configLoadErrors = nil
		f.configMu.Unlock()
	}()
	select {
	case <-writerDone:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("a config writer blocked while UpdateProxySettings was in its rebuild phase")
	}

	close(release)
	select {
	case err := <-updateDone:
		if err != nil {
			t.Fatalf("UpdateProxySettings: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("UpdateProxySettings did not return")
	}
	if got := mock.RebuildProxyCalls(); got != 1 {
		t.Errorf("RebuildProxy called %d times, want 1", got)
	}
}

// saveMu serializes whole save sequences, so two concurrent proxy saves
// apply strictly one after the other: the second must not enter its
// propagation phase while the first is still inside it. Without saveMu the
// hook below would observe overlapping calls.
func TestUpdateProxySettings_ConcurrentSavesSerialized(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	var inFlight atomic.Int32
	var maxInFlight atomic.Int32
	firstEntered := make(chan struct{})
	release := make(chan struct{})
	var once sync.Once
	// Entry hook: each save reports that it reached UpdateProxySettings (before
	// saveMu.Lock), so the test knows both saves are queued at the
	// serialization point instead of sampling the wall clock.
	entries := make(chan struct{}, 2)
	f.configEnterHook = func(name string) {
		if name != "UpdateProxySettings" {
			return
		}
		select {
		case entries <- struct{}{}:
		default:
		}
	}

	mock.rebuildProxyHook = func(*core.BuilderConfig) {
		cur := inFlight.Add(1)
		for {
			prev := maxInFlight.Load()
			if cur <= prev || maxInFlight.CompareAndSwap(prev, cur) {
				break
			}
		}
		once.Do(func() {
			close(firstEntered)
			<-release // only the first call holds the phase open
		})
		inFlight.Add(-1)
	}

	var wg sync.WaitGroup
	errs := make([]error, 2)
	for i := range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs[i] = f.UpdateProxySettings(ProxySettingsRequest{
				Enabled: true,
				URL:     "http://proxy.lan:3128",
			})
		}()
	}

	select {
	case <-firstEntered:
	case <-time.After(10 * time.Second):
		close(release)
		wg.Wait()
		t.Fatal("no proxy rebuild started")
	}
	// Both saves have entered UpdateProxySettings. The first holds saveMu for
	// its whole sequence, so the second can only reach the rebuild hook after
	// release closes — an unserialized pair would overlap while we hold the
	// first inside its propagation phase.
	enterWatchdog := time.NewTimer(10 * time.Second)
	defer enterWatchdog.Stop()
	for range 2 {
		select {
		case <-entries:
		case <-enterWatchdog.C:
			close(release)
			wg.Wait()
			t.Fatal("hang: an UpdateProxySettings call never reached its serialization point")
		}
	}
	if got := maxInFlight.Load(); got != 1 {
		close(release)
		wg.Wait()
		t.Fatalf("max concurrent RebuildProxy calls while saveMu is held = %d, want 1", got)
	}
	close(release)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Errorf("save %d: %v", i, err)
		}
	}
	if got := maxInFlight.Load(); got != 1 {
		t.Errorf("max concurrent RebuildProxy calls = %d, want 1 (saveMu must serialize save sequences)", got)
	}
	if got := mock.RebuildProxyCalls(); got != 2 {
		t.Errorf("RebuildProxy called %d times, want 2", got)
	}
}

// The persisted file and the in-memory config must agree after the update,
// and the rebuild must receive the NEW proxy settings (the snapshot is taken
// after the mutation, while the lock is still held).
func TestUpdateProxySettings_PersistsAndPropagatesNewSettings(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)

	var seenEnabled bool
	var seenURL string
	mock.rebuildProxyHook = func(cfg *core.BuilderConfig) {
		seenEnabled = cfg.Proxy.Enabled
		seenURL = cfg.Proxy.URL
	}

	err := f.UpdateProxySettings(ProxySettingsRequest{
		Enabled:    true,
		URL:        "http://proxy.lan:3128",
		BypassList: []string{"localhost"},
		TLSCertDir: "/etc/ssl/corp",
	})
	if err != nil {
		t.Fatalf("UpdateProxySettings: %v", err)
	}

	if !seenEnabled || seenURL != "http://proxy.lan:3128" {
		t.Errorf("rebuild saw enabled=%v url=%q, want the new settings", seenEnabled, seenURL)
	}
	reloaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reloading persisted config: %v", err)
	}
	if !reloaded.Proxy.Enabled || reloaded.Proxy.URL != "http://proxy.lan:3128" {
		t.Errorf("persisted proxy = %+v, want the new settings", reloaded.Proxy)
	}
	if reloaded.Proxy.TLSCertDir != "/etc/ssl/corp" {
		t.Errorf("persisted tls_cert_dir = %q, want /etc/ssl/corp", reloaded.Proxy.TLSCertDir)
	}
}

// A rebuild failure still surfaces to the caller after the lock split.
func TestUpdateProxySettings_RebuildErrorSurfaces(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	captureAPIDiagnostic(t, f, "failed to rebuild proxy after settings update", "error", "boom")
	mock.rebuildProxyErr = errors.New("boom")

	err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: true, URL: "http://proxy.lan:3128"})
	if err == nil {
		t.Fatal("expected the rebuild error to surface")
	}
	if !strings.Contains(err.Error(), "proxy rebuild failed") {
		t.Errorf("error = %v, want it to mention the proxy rebuild", err)
	}
	// The mutation is still applied and persisted: only propagation failed.
	f.configMu.RLock()
	enabled := f.config.Proxy.Enabled
	f.configMu.RUnlock()
	if !enabled {
		t.Error("the proxy mutation must remain applied when only the rebuild failed")
	}
}

// The propagation phase must be bounded. RebuildProxy hands its context to the
// MCP gateway reconfigure, which reconnects changed servers AND retries
// previously-failed ones — a failed HTTP server is retried with no deadline of
// its own, so an endpoint that went unreachable while the proxy was on could
// otherwise stall the propagation indefinitely (observed at 169 seconds in the
// field with context.Background()).
func TestUpdateProxySettings_PropagationIsBounded(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	if err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: true, URL: "http://proxy.lan:3128"}); err != nil {
		t.Fatalf("UpdateProxySettings: %v", err)
	}

	ctx := mock.RebuildProxyCtx()
	if ctx == nil {
		t.Fatal("RebuildProxy received no context")
	}
	deadline, ok := ctx.Deadline()
	if !ok {
		t.Fatal("RebuildProxy received a context with no deadline — one unreachable MCP endpoint can stall the propagation for minutes")
	}
	if remaining := time.Until(deadline); remaining <= 0 || remaining > proxyRebuildTimeout+time.Second {
		t.Errorf("deadline is %v away, want (0, %v]", remaining, proxyRebuildTimeout)
	}
}

// The context must be cancelled once the call returns, so its timer is
// released rather than left to fire later.
func TestUpdateProxySettings_PropagationContextCancelled(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	if err := f.UpdateProxySettings(ProxySettingsRequest{Enabled: true, URL: "http://proxy.lan:3128"}); err != nil {
		t.Fatalf("UpdateProxySettings: %v", err)
	}

	ctx := mock.RebuildProxyCtx()
	if ctx == nil {
		t.Fatal("RebuildProxy received no context")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Error("the propagation context was not cancelled after UpdateProxySettings returned")
	}
}

func TestNotificationBannerTimeout_RejectsOutOfRange(t *testing.T) {
	f, _, _ := newTestAPI(t)
	for _, seconds := range []int{-2, -100, config.NotificationBannerTimeoutMaxSeconds + 1} {
		if err := f.SetNotificationBannerTimeout(seconds); err == nil {
			t.Errorf("SetNotificationBannerTimeout(%d) accepted an out-of-range value", seconds)
		}
	}
}

// TestNotificationBannerTimeout_UnloadedConfigIsSafe pins the fail-safe: with
// no config the getter must answer -1 (the daemon default), never the Go zero
// value 0 — which would silently mean "banners never go away".
func TestNotificationBannerTimeout_UnloadedConfigIsSafe(t *testing.T) {
	f := &FrontendAPI{}
	f.seedPublished.Store(true)
	f.seedPublished.Store(true)
	if got := f.GetNotificationBannerTimeout(); got != config.NotificationBannerTimeoutDaemonDefault {
		t.Errorf("GetNotificationBannerTimeout() on an unloaded config = %d, want %d",
			got, config.NotificationBannerTimeoutDaemonDefault)
	}
	if err := f.SetNotificationBannerTimeout(30); err == nil {
		t.Error("SetNotificationBannerTimeout succeeded with no config loaded")
	}
}

// --- Model Profiles picker wiring (wait tools) ---

// TestGetModelProfiles_NeverOffersWaitTools exercises the RPC WIRING the
// helper-level test above cannot reach (the live picker reads
// f.app.ListTools): with a descriptor source injected through the test seam,
// GetModelProfiles itself omits the wait tools from builtin_tools and the
// Subagents cluster in EVERY state — master off, master on with the knob off,
// master on with the knob on — because the knob alone governs them and a pin
// would be an inert control. Removing the wait-tools exclusion from
// builtinToolInfos must fail this test.
func TestGetModelProfiles_NeverOffersWaitTools(t *testing.T) {
	descriptors := []sdktools.ToolDescriptor{
		{Name: "read_file", SourceCategory: sdktools.SourceCategoryCore, Description: "read"},
		{Name: "wait", SourceCategory: sdktools.SourceCategoryCore, Description: "sleep"},
		{Name: "delegate", SourceCategory: sdktools.SourceCategoryCore, Description: "delegate"},
		{Name: "cancel_delegation", SourceCategory: sdktools.SourceCategoryCore, Description: "cancel"},
		{Name: "wait_for_one", SourceCategory: sdktools.SourceCategoryCore, Description: "await one"},
		{Name: "wait_for_all", SourceCategory: sdktools.SourceCategoryCore, Description: "await all"},
		{Name: "read_step_output", SourceCategory: sdktools.SourceCategoryCore, Description: "read step"},
		{Name: "reflect", SourceCategory: sdktools.SourceCategoryCore, Description: "reflect"},
	}
	f, _, _ := newTestAPI(t)
	f.modelProfilesPickerDescriptors = func() []sdktools.ToolDescriptor { return descriptors }
	pick := func() (tools, subagents []string) {
		got := f.GetModelProfiles()
		for _, tool := range got.BuiltinTools {
			tools = append(tools, tool.Name)
		}
		for _, g := range got.ToolGroups {
			if g.ID == "subagents" {
				subagents = g.Tools
			}
		}
		return tools, subagents
	}
	wantTools := []string{"cancel_delegation", "delegate", "read_file", "read_step_output", "reflect"}
	wantSubagents := []string{"delegate", "cancel_delegation", "read_step_output", "reflect"}
	assertOmitted := func(state string) {
		t.Helper()
		if tools, subagents := pick(); !slices.Equal(tools, wantTools) || !slices.Equal(subagents, wantSubagents) {
			t.Errorf("%s: builtin_tools = %v subagents = %v, want %v / %v", state, tools, subagents, wantTools, wantSubagents)
		}
	}

	// Master off (default).
	assertOmitted("master off")

	// Master on with a custom profile whose knob is off (narrowing off).
	active := activateCustomModelProfile(t, f)
	want := validModelProfilesValues()
	want.EssentialTools.Enabled = false
	want.EssentialTools.WaitTools = false
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(want)); err != nil {
		t.Fatalf("UpdateModelProfile: %v", err)
	}
	f.config.ModelProfiles.Enabled = true
	assertOmitted("knob off")

	// Knob on, narrowing on: still knob-governed, never offered.
	want.EssentialTools.WaitTools = true
	want.EssentialTools.Enabled = true
	if err := f.UpdateModelProfile(active.ID, modelProfilesConfigReq(want)); err != nil {
		t.Fatalf("UpdateModelProfile: %v", err)
	}
	assertOmitted("knob on, narrowing on")
}

// TestUpdateLLMConfig_ModelsSentinel pins the models pointer sentinel: a
// request record without models — a debounced partial save — keeps the
// persisted list, while an explicit [] clears it. A nil that wiped the list
// would silently drop operator data and, when default_model pins one of the
// cleared models, fail the next save with an unrelated dangling-pin error.
// Both saves replace the whole anthropic section, so both carry the pinned
// instance too (full-replacement contract) — "side" is the instance under
// test, "anthropic" only keeps the default_model pin resolving.
func TestUpdateLLMConfig_ModelsSentinel(t *testing.T) {
	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.LLM.DefaultModel = "anthropic/claude-a"
	f.config.LLM.Anthropic = map[string]config.AnthropicConfig{
		"anthropic": {APIKey: "ak", Models: []string{"claude-a", "claude-b"}},
		"side":      {APIKey: "ak2", Models: []string{"claude-side"}},
	}
	f.configMu.Unlock()

	// Partial save: the record omits models entirely.
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {APIKey: maskedAPIKey},
			"side":      {APIKey: maskedAPIKey},
		},
	}); err != nil {
		t.Fatalf("UpdateLLMConfig (partial, no models): %v", err)
	}
	f.configMu.RLock()
	mainModels, sideModels := f.config.LLM.Anthropic["anthropic"].Models, f.config.LLM.Anthropic["side"].Models
	f.configMu.RUnlock()
	if !slices.Equal(mainModels, []string{"claude-a", "claude-b"}) {
		t.Fatalf("anthropic models after a partial save = %v, want the persisted list kept", mainModels)
	}
	if !slices.Equal(sideModels, []string{"claude-side"}) {
		t.Fatalf("side models after a partial save = %v, want the persisted list kept", sideModels)
	}

	// Explicit [] clears the list.
	empty := []string{}
	if err := f.UpdateLLMConfig(LLMFullConfigRequest{
		Anthropic: map[string]ProviderConfigRequest{
			"anthropic": {APIKey: maskedAPIKey},
			"side":      {APIKey: maskedAPIKey, Models: &empty},
		},
	}); err != nil {
		t.Fatalf("UpdateLLMConfig (explicit []): %v", err)
	}
	f.configMu.RLock()
	mainModels, sideModels = f.config.LLM.Anthropic["anthropic"].Models, f.config.LLM.Anthropic["side"].Models
	f.configMu.RUnlock()
	if !slices.Equal(mainModels, []string{"claude-a", "claude-b"}) {
		t.Fatalf("anthropic models after the explicit [] = %v, want the pinned instance untouched", mainModels)
	}
	if len(sideModels) != 0 {
		t.Fatalf("side models after an explicit [] = %v, want cleared", sideModels)
	}
}
