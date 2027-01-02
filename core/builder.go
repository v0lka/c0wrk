package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	oai "github.com/openai/openai-go"
	"github.com/openai/openai-go/option"

	"github.com/v0lka/c0wrk/core/conductor"
	sdkagent "github.com/v0lka/c0wrk/core/executor"
	coreprompts "github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/c0wrk/core/reflector"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/sdd"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmbudget"
	"github.com/v0lka/fl1nt/llmtls"
	sdkmemory "github.com/v0lka/fl1nt/memory"
	"github.com/v0lka/fl1nt/oneshot"
	"github.com/v0lka/fl1nt/prompt"
	"github.com/v0lka/fl1nt/proxy"
	"github.com/v0lka/fl1nt/skills"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// OrchestratorBuilder owns the shared tool registry, MCP gateway, and cached LLM
// router: Build() creates per-session Orchestrators and the Rebuild*/Reconfigure*
// methods apply runtime reconfiguration (specs/architecture/layers.md).
type OrchestratorBuilder struct {
	mu       sync.RWMutex
	mcpModes map[string]CapabilityModes // immutable snapshots published under mu
	// skillModes/agentModes: the same immutable-snapshot pattern as mcpModes for the
	// skill/agent catalogs, read only via the cloning currentSkillModes/currentAgentModes.
	skillModes map[string]CapabilityModes
	agentModes map[string]CapabilityModes
	// reconfigureMu serializes ReconfigureMCP end to end (two concurrent no-gateway
	// callers would each dial one and orphan the loser's stdio subprocesses); acquired
	// BEFORE mu, never the reverse.
	reconfigureMu sync.Mutex
	registry      *tools.ToolRegistry
	gateway       *mcp.Gateway
	// sessionRegistries tracks per-session registry clones so runtime security-policy
	// pushes reach open sessions (registerSessionRegistry / cleanup hook). Guarded by b.mu.
	sessionRegistries map[*tools.ToolRegistry]struct{}
	// sessionModelRegistries: the same live-set pattern for
	// UpdateModelOverrides metadata pushes. Guarded by b.mu.
	sessionModelRegistries map[*llm.ModelRegistry]struct{}
	// mcpWorkDir is recorded by SetMCPWorkDir and applied either at gateway
	// assignment (runMCPInit/publishMCPGateway) or immediately by
	// SetMCPWorkDir when a gateway is already live (record-and-apply, so
	// SetMCPWorkDir never blocks on MCP startup). Guarded by b.mu.
	mcpWorkDir    string
	llmRouter     *llm.Router
	modelRegistry *llm.ModelRegistry
	logger        *slog.Logger
	// serviceMetrics collects per-kind telemetry for the one-shot service calls; locks
	// internally (never b.mu), shared into every orchestrator via OrchestratorDeps.
	serviceMetrics *ServiceMetrics
	// serviceModels is the builder-level resolution of llm.service_models against
	// the cached llmRouter — consumed by the builder-level service calls (title,
	// commit_message, optimize_extract/optimize_rewrite, compaction_summarize,
	// prompt_suggest). Immutable once resolved; re-resolved against the current
	// router by Build and RebuildRouter (unknown providers fail soft at resolution,
	// never here). Guarded by b.mu.
	serviceModels *ServiceModelOverrides
	// serviceModelsWarnFingerprint fingerprints the last service-model resolution
	// whose diagnostics were logged (resolveServiceModels): the rebuild paths
	// re-resolve an unchanged section on every provider/model reconfiguration,
	// and an unchanged aggregated Warn is pure noise. Guarded by
	// serviceModelsWarnMu — a leaf lock, never held while taking b.mu (the
	// RebuildRouter resolution runs under b.mu).
	serviceModelsWarnMu          sync.Mutex
	serviceModelsWarnFingerprint string
	vectorSearchFunc             builtins.VectorSearchFunc
	// vectorSearchWaitFunc is the bounded readiness waiter paired with vectorSearchFunc:
	// the RAG-hint path waits under the same deadline as the search. Guarded by b.mu.
	vectorSearchWaitFunc builtins.VectorSearchWaitFunc
	// vectorSearchFuncStash / vectorSearchWaitFuncStash hold the closures
	// cleared by SetVectorSearchEnabled(false) so the matching enable
	// re-registers the SAME call-time-resolving closures (they late-bind
	// the per-root registry, so a rebuild would also work, but the stash
	// keeps the enable path self-contained on the builder). Guarded by b.mu.
	vectorSearchFuncStash     builtins.VectorSearchFunc
	vectorSearchWaitFuncStash builtins.VectorSearchWaitFunc
	// vectorSearchWaitTimeout bounds the RAG-hint wait; set alongside
	// vectorSearchFunc. Guarded by b.mu.
	vectorSearchWaitTimeout time.Duration
	// vectorSearchWaitDisabled carries an EXPLICIT fail-fast (search_wait_timeout_ms: 0):
	// zero alone is indistinguishable from "unset" (3s default). Guarded by b.mu.
	vectorSearchWaitDisabled bool
	baseSkillDirs            []string     // resolved skill dirs shared across sessions (highest priority first)
	baseAgentDirs            []string     // resolved Subagent Profile dirs shared across sessions (highest priority first)
	proxyClient              *http.Client // proxy-configured HTTP client (nil = direct connection)
	// providerProxyClients caches one proxy client per provider that sets a
	// proxy_url (ADR-180), each built with the global TLSCertDir, NO bypass
	// list and no env export. Rebuilt read-only-whole-map by buildRouter
	// from its cfg; readers snapshot the map pointer under b.mu.RLock (the
	// pattern of proxyClient). Guarded by b.mu.
	providerProxyClients map[string]providerProxyEntry
	// sddCatalog returns the framework catalog — built-ins MERGED with the
	// operator's global + checkout-local DSL definitions — whose
	// detect.skills.dirs join the session's skill discovery set. Nil (never
	// wired) falls back to the built-in catalog alone: the detection the
	// Specs panel runs and the discovery the sessions run must not diverge
	// because one reads the operator DSL and the other does not.
	sddCatalog func(workspacePath string) []sdd.Framework

	// capCatalog serves every skill/agent discovery entry point with
	// per-set cached read-only managers (ADR-168). Nil — a zero-value builder,
	// as in most tests — means the legacy path: scan on every call. Guarded by
	// b.mu; set once at startup before the first Build.
	capCatalog *CapabilityCatalog
	// subscriptionAuth: builder-level subscription-auth seam
	// (SetSubscriptionTokenSource); without it cached routers run signed-out. Guarded by b.mu.
	subscriptionAuth BuilderSubscriptionAuthConfig

	// providerKeyResolver: builder-level provider-credential seam (SetProviderKeyResolver)
	// — the per-request source static-key router entries follow, so a Settings key change
	// reaches routers this builder already built, live sessions included. nil = build-time
	// keys ride unchanged. Guarded by b.mu.
	providerKeyResolver ProviderKeyResolver

	// askUserFunc is the ask_user callback supplied at construction, retained so a runtime
	// silent-mode toggle can re-register live/nil (reconcileAskUser) without a restart.
	askUserFunc tools.AskUserFunc

	// elicitationFunc is the MRTR elicitation seam supplied at construction
	// (the desktop mcp_input bridge, already wrapped with the silent-mode
	// fail-fast gate). Builder-owned rather than BuilderConfig-carried
	// because a function cannot travel through the data-only config→builder
	// conversions — the gateway snapshot reads it under b.mu in runMCPInit
	// and ReconfigureMCP, gated by cfg.MCP.MRTR.Enabled (the fl1nt gateway
	// treats a nil⇄non-nil seam flip as reconnect-worthy). Guarded by b.mu;
	// never mutated after construction.
	elicitationFunc mcp.ElicitationFunc

	// reasoningEffort is the cached profile seed (applyModelProfilesPresets); per-request
	// overrides flow through HandleOptions.ReasoningEffort → Orchestrator.SetReasoningEffort.
	reasoningEffort string

	// goAsync dispatches fire-and-forget background work; tests override it to run detached
	// work synchronously. Nil falls back to real goroutines via asyncRunner.
	goAsync func(fn func())

	// Async init (specs/domains/tool-system/mcp-gateway.md): router + judge gate initDone;
	// the MCP gateway is decoupled on mcpDone so Build()/restore never blocks on server
	// discovery; MCP tools register live → early orchestrators don't advertise them.
	initDone   chan struct{}
	mcpDone    chan struct{}
	initErr    error
	gatewayErr error // non-nil if MCP gateway startup failed
	// mcpStopping marks builder shutdown: no gateway is published or reconfigured after
	// StopGateway's stop decision (specs/domains/tool-system/mcp-gateway.md). Guarded by b.mu.
	mcpStopping bool
	// mcpInitCtx parents runMCPInit's context so StopGateway can abort an in-flight startup
	// and join mcpDone promptly instead of waiting out a server spawn on the shutdown
	// thread. Set once (nil on a hand-built test literal — the cancel is skipped); never mutated.
	mcpInitCtx    context.Context
	mcpInitCancel context.CancelFunc
}

func (b *OrchestratorBuilder) log() *slog.Logger {
	if b.logger != nil {
		return b.logger
	}
	return slog.Default()
}

// ServiceMetricsSnapshot returns a copy of the per-kind telemetry for the
// one-shot service calls, keyed by ServiceKind
// (specs/domains/llm-providers.md). Nil-safe — a builder without a collector
// (hand-built test literal) yields an empty map.
func (b *OrchestratorBuilder) ServiceMetricsSnapshot() map[ServiceKind]ServiceKindMetrics {
	return b.serviceMetrics.Snapshot()
}

// asyncRunner returns the background-work dispatcher: b.goAsync (tests) or
// real goroutines, so tests run detached work synchronously and deterministically.
func (b *OrchestratorBuilder) asyncRunner() func(func()) {
	if b.goAsync != nil {
		return b.goAsync
	}
	return func(fn func()) { go fn() }
}

// NewOrchestratorBuilder creates the shared infrastructure (tool registry, built-in
// tools, MCP gateway, LLM router, tool judge) from cfg; runtime changes go through the
// Rebuild*/Reconfigure* methods (gateway/router init async, specs/domains/llm-providers.md).
func NewOrchestratorBuilder(cfg *BuilderConfig, askUserFunc tools.AskUserFunc, planApprovalFunc tools.ApprovalFunc, elicitationFunc mcp.ElicitationFunc, logger *slog.Logger) (*OrchestratorBuilder, error) {
	// Defensive default: no-op expander so downstream callers (proxy/MCP/LLM
	// config) never see a nil function pointer; the backend supplies the real one.
	if cfg.ExpandEnvVars == nil {
		cfg.ExpandEnvVars = func(s string) string { return s }
	}

	b := &OrchestratorBuilder{
		logger:         logger,
		initDone:       make(chan struct{}),
		mcpDone:        make(chan struct{}),
		mcpModes:       mcpServerModesFromConfig(cfg),
		skillModes:     capabilityModesFromConfig(cfg.Capabilities.Skills),
		agentModes:     capabilityModesFromConfig(cfg.Capabilities.Agents),
		serviceMetrics: newServiceMetrics(),
	}
	// Parent the MCP startup goroutine's context so StopGateway can abort an
	// in-flight startup and join it promptly at shutdown (see StopGateway).
	b.mcpInitCtx, b.mcpInitCancel = context.WithCancel(context.Background())

	// 0. Build proxy client (fast — no network, just config parsing)
	if cfg.Proxy.Enabled {
		proxyClient, err := proxy.BuildClient(cfg.Proxy, time.Duration(cfg.Timeouts.WebFetchProxyTimeout)*time.Second, logger)
		if err != nil {
			logger.Warn("failed to build proxy client, proceeding without proxy", "error", err)
		} else {
			b.proxyClient = proxyClient
			// Global env mutation (W-12): SetGlobalEnv defaults to true when the
			// proxy is enabled; credentials are stripped before export.
			if cfg.Proxy.SetGlobalEnv {
				proxy.SetEnvVars(cfg.Proxy)
			}
		}
	}

	// 1. Tool registry + built-in tools (fast — synchronous)
	b.registry = tools.NewToolRegistry()

	toolsCfg := configToBuiltinToolsConfig(cfg)
	toolsCfg.AskUserFunc = askUserFunc
	toolsCfg.PlanApprovalFunc = planApprovalFunc
	toolsCfg.HTTPClient = b.proxyClient
	toolsCfg.Logger = logger
	b.askUserFunc = askUserFunc
	// The elicitation seam is wrapped BEFORE the gateway snapshot: the
	// silent-mode gate must sit between the raw desktop bridge and fl1nt,
	// and the registry it consults exists only after the tool-registration
	// block below — so the wrap happens right after it (see
	// wrapElicitationSilentGate).
	if err := tools.RegisterBuiltinTools(b.registry, toolsCfg); err != nil {
		return nil, fmt.Errorf("registering built-in tools: %w", err)
	}
	b.elicitationFunc = b.wrapElicitationSilentGate(elicitationFunc)

	// 1a. read_skill_resource resolves over the skills activated on the current request
	// (ActiveSkills); per-session SkillManagers are lazy in Build, so local dirs don't race.
	b.registry.Register(skills.NewReadSkillResourceTool(activeSkillPathResolver))

	// 2. Security policies (fast — synchronous)
	b.applySecurityPolicies(cfg)

	// 2a. ModelProfiles: seed the builder-level reasoning-effort default when
	// the sampling variant is active (specs/domains/model-profiles.md).
	b.applyModelProfilesPresets(cfg)

	// 3. Slow init (async): MCP gateway (mcpDone), LLM router + judge (initDone).
	go b.runMCPInit(cfg)
	go b.runAsyncInit(cfg)

	return b, nil
}

// runMCPInit starts the MCP gateway in a dedicated goroutine, decoupled from initDone
// (specs/domains/tool-system/mcp-gateway.md); mcpDone closes on exit — failure or panic
// included — and a startup-window work dir is applied once assigned (record-and-apply).
func (b *OrchestratorBuilder) runMCPInit(cfg *BuilderConfig) {
	defer close(b.mcpDone)
	defer func() {
		if r := recover(); r != nil {
			b.log().Error("MCP gateway panicked", "panic", r)
			b.mu.Lock()
			b.gatewayErr = fmt.Errorf("mcp gateway panic: %v", r)
			b.mu.Unlock()
		}
	}()

	// Derive the startup context from the builder's cancellable parent so StopGateway
	// can abort an in-flight startup promptly (the timeout still caps a wedged connect).
	base := b.mcpInitCtx
	if base == nil {
		base = context.Background()
	}
	ctx, cancel := context.WithTimeout(base, 30*time.Second)
	defer cancel()

	// MCP Gateway (optional — failures are non-fatal)
	mcpCfg := configToGatewayConfig(cfg)
	// Under the lock: MCP startup is decoupled from initDone, so a
	// RebuildProxy past waitReady may write b.proxyClient concurrently.
	b.mu.RLock()
	mcpCfg.HTTPClient = b.proxyClient
	// The elicitation seam is builder-owned (set at construction, before this
	// goroutine starts) and snapshotted in the same critical section as the
	// proxy client so a concurrent reader never observes a torn pair; the
	// MRTR enabled flag rides the config — the settings-save path flips it
	// through ReconfigureMCP, where fl1nt treats the nil⇄non-nil seam flip
	// as reconnect-worthy (applyElicitationSeam).
	b.applyElicitationSeam(&mcpCfg, cfg)
	b.mu.RUnlock()
	gw, err := mcp.StartGateway(ctx, mcpCfg, b.registry.ToolRegistry, cfg.ExpandEnvVars, b.logger)
	if err != nil {
		b.log().Warn("MCP gateway startup failed", "error", err)
	}
	b.publishMCPGateway(gw, err)
}

// publishMCPGateway assigns the freshly built gateway (or its startup error), applying
// any startup-window work dir. False means the builder is shutting down: the gateway is
// stopped here, off the app-shutdown path (specs/domains/tool-system/mcp-gateway.md).
func (b *OrchestratorBuilder) publishMCPGateway(gw *mcp.Gateway, err error) bool {
	b.mu.Lock()
	if b.mcpStopping {
		b.mu.Unlock()
		if gw != nil {
			if stopErr := gw.Stop(); stopErr != nil {
				b.log().Warn("MCP gateway built during shutdown was stopped before publication", "error", stopErr)
			}
		}
		return false
	}
	b.gateway = gw
	b.gatewayErr = err
	if gw != nil && b.mcpWorkDir != "" {
		gw.SetDefaultWorkDir(b.mcpWorkDir)
	}
	b.mu.Unlock()
	return true
}

// runAsyncInit performs the slow network-dependent init gated by initDone:
// LLM router creation and the tool judge (specs/domains/llm-providers.md).
func (b *OrchestratorBuilder) runAsyncInit(cfg *BuilderConfig) {
	defer close(b.initDone)

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// LLM Router
	llmRouter, modelReg, err := b.buildRouter(ctx, cfg, nil)
	if err != nil {
		b.log().Warn("failed to initialize LLM router at startup", "error", err)
		b.initErr = err
	} else {
		b.mu.Lock()
		b.llmRouter = llmRouter
		b.modelRegistry = modelReg
		b.mu.Unlock()
	}

	// Tool judge
	b.rebuildJudgeInternal(cfg, b.llmRouter)
}

// waitReady blocks until async init completes or the context is cancelled. Unlike
// WaitReady it does NOT return initErr — callers proceeding with their own logic use
// this; RebuildRouter clears initErr on success itself.
func (b *OrchestratorBuilder) waitReady(ctx context.Context) error {
	select {
	case <-b.initDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// waitMCPReady blocks until the MCP startup goroutine completes (or the context is
// cancelled) — separate from waitReady because MCP startup is decoupled. Methods that
// must observe the gateway's final state call it; SetMCPWorkDir does not (record-and-apply).
func (b *OrchestratorBuilder) waitMCPReady(ctx context.Context) error {
	select {
	case <-b.mcpDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// WaitReady blocks until async init completes or the context is cancelled and returns
// the init error if the initial LLM router setup failed. A nil return only guarantees
// the LLM router — check MCPGatewayError() when MCP tools are required
// (gateway failures are intentionally non-fatal).
func (b *OrchestratorBuilder) WaitReady(ctx context.Context) error {
	select {
	case <-b.initDone:
		// Under the lock: RebuildRouter clears initErr under b.mu on success,
		// and close(initDone) ordering covers only runAsyncInit's own write.
		b.mu.RLock()
		err := b.initErr
		b.mu.RUnlock()
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// ToolRegistry returns the shared tool registry. The registry is set once during
// NewOrchestratorBuilder and never reassigned, so no lock is needed.
func (b *OrchestratorBuilder) ToolRegistry() *tools.ToolRegistry {
	return b.registry
}

// JudgeAvailable reports whether a strict OWASP ASI tool judge is configured on the
// shared registry (false when the registry or judge is nil); the frontend uses it to
// disable the Smart Approve toggle.
func (b *OrchestratorBuilder) JudgeAvailable() bool {
	if b.registry == nil {
		return false
	}
	return b.registry.GetJudge() != nil
}

// MCPGateway returns the MCP gateway (or nil), waiting up to 30 s for the startup
// goroutine (decoupled from initDone, so it may still be in flight at that point).
// BLOCKING variant for non-UI consumers that must observe the final gateway state —
// MUST NOT run on the UI path; GetMCPStatus uses the non-blocking
// MCPStartupDone() + MCPGatewayNoWait() pair instead.
func (b *OrchestratorBuilder) MCPGateway() *mcp.Gateway {
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	_ = b.waitMCPReady(waitCtx)
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.gateway
}

// MCPStartupDone reports whether the MCP startup goroutine has finished (non-blocking)
// — the UI status path's "still starting" discriminator; pair with MCPGatewayNoWait.
func (b *OrchestratorBuilder) MCPStartupDone() bool {
	select {
	case <-b.mcpDone:
		return true
	default:
		return false
	}
}

// WaitMCPStartup blocks until the MCP startup goroutine finishes or the context is
// cancelled — the blocking counterpart of MCPStartupDone, for the desktop layer's
// one-shot EventMCPReady notifier. Returns nil as soon as startup is over, success or
// failure; observe the outcome via MCPGatewayError()/MCPGatewayNoWait().
func (b *OrchestratorBuilder) WaitMCPStartup(ctx context.Context) error {
	select {
	case <-b.mcpDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// MCPGatewayNoWait returns the gateway WITHOUT blocking on mcpDone (nil while startup
// is in flight or on failure/no config) — pair with MCPStartupDone to distinguish
// "still starting" from "started and nil".
func (b *OrchestratorBuilder) MCPGatewayNoWait() *mcp.Gateway {
	select {
	case <-b.mcpDone:
	default:
		return nil
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.gateway
}

// MCPGatewayError returns the error from MCP gateway startup, if any.
// Returns "" if the gateway started successfully or hasn't been initialized yet.
func (b *OrchestratorBuilder) MCPGatewayError() string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	if b.gatewayErr != nil {
		return b.gatewayErr.Error()
	}
	return ""
}

// ModelRegistry returns the shared model registry.
func (b *OrchestratorBuilder) ModelRegistry() *llm.ModelRegistry {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.modelRegistry
}

// Build creates a per-session Orchestrator: a fresh LLM router, core agents and
// context factory per session, while the tool registry and MCP gateway are shared.
// A non-empty workspacePath prepends `<workspacePath>/.agents/skills` (highest
// priority) to this session's skill discovery dirs. sddCheckoutPath is the
// project's repository checkout — the root whose checkout-local SDD operator
// DSL (specs.yaml) the framework-catalog provider reads for this session's
// skill discovery; it is repository data and deliberately does not follow the
// session's execution workspace (a managed worktree). An empty value falls
// back to workspacePath.
func (b *OrchestratorBuilder) Build(
	cfg *BuilderConfig,
	emitter Emitter,
	logger *slog.Logger,
	workspacePath string,
	sddCheckoutPath string,
	bbFactory BlackboardFactory,
	hitlHandler agent.HITLHandler,
	dumpWriter io.Writer,
	stepDumpTracker *conductor.StepDumpTracker,
) (*Orchestrator, error) {
	buildStart := time.Now()
	waitCtx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	waitReadyStart := time.Now()
	if err := b.waitReady(waitCtx); err != nil {
		return nil, fmt.Errorf("orchestrator builder not ready: %w", err)
	}
	waitElapsed := time.Since(waitReadyStart)
	if waitElapsed > 50*time.Millisecond {
		b.log().Warn("build waited for async init", "elapsed_ms", waitElapsed.Milliseconds())
	}

	routerCtx := context.Background()
	if source, ok := emitter.(interface{ SessionID() string }); ok {
		routerCtx = WithOpenCodeGoSession(routerCtx, source.SessionID())
	}

	// Wrap emitter with logging
	emitter = NewLoggingEmitter(emitter, logger)

	// Per-session LLM router + model registry; the session-scoped
	// adaptive-budget table is created HERE, beside the UsageTracker that
	// feeds it (specs/decisions/071-adaptive-llm-request-budgets.md).
	routerStart := time.Now()
	var budgetTable *llmbudget.BudgetTable
	if cfg.Timeouts.AdaptiveBudgetEnabled {
		budgetTable = llmbudget.NewBudgetTable()
	}
	llmRouter, modelReg, err := b.buildRouter(routerCtx, cfg, budgetTable)
	if err != nil {
		return nil, fmt.Errorf("failed to build LLM router: %w", err)
	}
	// Track the model registry for runtime metadata pushes (registerSessionModelRegistry).
	// OnCleanup fires only when an orchestrator is actually returned, so release the
	// registry on every path that does not hand it to one — else the live set leaks it.
	modelRegOwned := false
	defer func() {
		if !modelRegOwned {
			b.unregisterSessionModelRegistry(modelReg)
		}
	}()
	b.registerSessionModelRegistry(modelReg)
	if d := time.Since(routerStart); d > 50*time.Millisecond {
		b.log().Warn("build_router slow", "elapsed_ms", d.Milliseconds())
	}
	hasModels := false
	for _, pc := range cfg.LLM.ProviderConfigs {
		if len(pc.Models) > 0 {
			hasModels = true
			break
		}
	}
	if !hasModels {
		return nil, errors.New("no active LLM provider configured - check your config.yaml")
	}

	// llm.service_models: resolve the configured service keys against THIS
	// builder's router once per build. Unknown providers warn (aggregated, once
	// per unchanged resolution — resolveServiceModels dedups the repeat across
	// rebuilds) and those keys fall back to that router's active model — the
	// session's current model on session builders, the global default on the
	// app-level builder — never a build failure.
	serviceModels := b.resolveServiceModels(llmRouter, cfg.LLM.ServiceModels, logger)
	// The builder-level service calls (GenerateTitle, GenerateCommitMessage,
	// OptimizePrompt, GeneratePromptSuggestions, the compaction summarize
	// closure) resolve their pins through the same set.
	b.mu.Lock()
	b.serviceModels = serviceModels
	b.mu.Unlock()

	usageTracker := llm.NewUsageTracker()
	// Adaptive request budget: budgetIngestCaller sits between tracker and router so each
	// sample's duration is the winning provider attempt; the table rides the session
	// lifetime, so no teardown (specs/decisions/071-adaptive-llm-request-budgets.md).
	var routerCaller llm.Caller = llmRouter
	if budgetTable != nil {
		routerCaller = &budgetIngestCaller{inner: llmRouter, table: budgetTable}
	}
	trackingCaller := llm.NewTrackingCaller(routerCaller, usageTracker)

	// Session token events: the preferred seam reports the median per-call
	// output-token rate and call duration from sliding windows plus the
	// session-cumulative prompt-cache totals (cache hits/writes, hit rate);
	// older emitters keep the plain-totals path
	// (specs/domains/llm-providers.md). The model is composed into the full
	// provider/model selector (compositeSessionModel) so the frontend's badge
	// comparison can tell providers apart (ADR-123 §7).
	switch te := emitter.(type) {
	case SessionTokenThroughputEmitter:
		throughput := newSessionThroughputWindow()
		usageTracker.AddTimedObserver(func(usage llm.TokenUsage, duration time.Duration, totalIn, totalOut int, model, family string) {
			stats := throughput.observe(usage, duration)
			te.EmitSessionTokensWithStats(totalIn, totalOut, compositeSessionModel(llmRouter, model), family, stats)
		})
	case SessionTokenEmitter:
		usageTracker.AddObserver(func(_ llm.TokenUsage, totalIn, totalOut int, model, family string) {
			te.EmitSessionTokens(totalIn, totalOut, compositeSessionModel(llmRouter, model), family)
		})
	}

	// Build context factory
	contextFactory := b.buildContextFactory(trackingCaller, cfg, modelReg, dumpWriter, llmRouter)

	// Build core agents (router, planner, reflector) with tracking caller;
	// service-model overrides pin routing/reflection calls per consumer.
	tokenCounter := llm.NewSimpleTokenCounter()
	coreRouter, coreReflector, err := b.buildCoreAgents(trackingCaller, cfg, emitter, logger, dumpWriter, serviceModels)
	if err != nil {
		return nil, fmt.Errorf("building core agents: %w", err)
	}
	if coreRouter == nil {
		return nil, errors.New("orchestrator dependencies not initialized: LLM router or router is nil")
	}

	// Resolve reasoning effort for step executors
	reasoningEffort := b.reasoningEffort

	// Model Profiles context-management override (no-op when off).
	exec := applyContextManagement(cfg.Executor, cfg.ModelProfiles)

	// Build orchestrator config
	orchConfig := OrchestratorConfig{
		KeepFirst: exec.Compaction.SlidingWindow.KeepFirst,
		KeepLast:  exec.Compaction.SlidingWindow.KeepLast,
		// Full compaction settings (Model Profiles overrides applied) for manual
		// conversation-history compaction.
		Compaction:                exec.Compaction,
		MaxDependencyContextChars: cfg.Orchestration.MaxDependencyContextChars,
		MaxRedelegationDepth:      cfg.Orchestration.MaxRedelegationDepth,
		MaxParallelSubagents:      cfg.Orchestration.MaxParallelSubagents,
		// ToolCallTimeout bounds a SINGLE tool call in the ReAct loop (0 = disabled),
		// threaded to the Conductor and every subagent executor.
		ToolCallTimeout: time.Duration(cfg.Timeouts.ToolCallTimeout) * time.Second,
		// The ceiling's exempt tool-name set (nil = fl1nt/agent's built-in default; an explicit
		// list replaces it wholesale — but fl1nt/agent's alwaysExemptWaitTools keeps the
		// wait tools exempt regardless). Rides the same path as ToolCallTimeout.
		ToolCallTimeoutExemptTools: cfg.Timeouts.ToolCallTimeoutExemptTools,
		// Model is for METADATA resolution (ModelRegistry.Resolve keys on the bare name),
		// not routing — strip the provider prefix.
		Model:                   llm.BareModel(llmRouter.ActiveModel()),
		ReasoningEffort:         reasoningEffort,
		HITLHandler:             hitlHandler,
		PreWarningPercent:       exec.Compaction.Thresholds.PreWarningPercent,
		InjectionDefenseEnabled: cfg.Security.InjectionDefenseEnabled,
		AgentsMDMaxBytes:        cfg.Security.AgentsMDMaxBytes,
		AgentsMDSearchPaths:     cfg.Security.AgentsMDSearchPaths,
		GoalLoop: GoalLoopSettings{
			Verification: cfg.GoalLoop.Verification,
			// Suggest arrives from the config layer with Enabled already resolved from
			// the pointer-bool (nil = on) — see ToBuilderConfig.
			Suggest: cfg.GoalLoop.Suggest,
		},
		E2S: E2SSettings{
			Enabled:                 cfg.E2S.Enabled,
			MaxSteps:                cfg.E2S.MaxSteps,
			StateByteLimit:          cfg.E2S.StateByteLimit,
			PatchRetries:            cfg.E2S.PatchRetries,
			MaxObservationChars:     cfg.E2S.MaxObservationChars,
			ObservationBudgetTokens: cfg.E2S.ObservationBudgetTokens,
			ObservationFillFraction: cfg.E2S.ObservationFillFraction,
			RepeatNudgeThreshold:    cfg.E2S.RepeatNudgeThreshold,
			RepeatAbortThreshold:    cfg.E2S.RepeatAbortThreshold,
			Tools: BuilderE2SToolsConfig{
				Preset: cfg.E2S.Tools.Preset,
				Allow:  cfg.E2S.Tools.Allow,
				Deny:   cfg.E2S.Tools.Deny,
			},
		},
		ModelProfiles: ModelProfilesSettingsFromBuilderConfig(cfg.ModelProfiles),
		// Per-server MCP modes drive task-level tool gating; empty map gates nothing
		// (specs/domains/capabilities.md).
		MCPServerModes:         mcpServerModesFromConfig(cfg),
		MCPServerModesResolver: b.currentMCPServerModes,
		// Skill/agent modes carry the same three-state semantics; empty maps gate nothing.
		SkillModes:         capabilityModesFromConfig(cfg.Capabilities.Skills),
		SkillModesResolver: b.currentSkillModes,
		AgentModes:         capabilityModesFromConfig(cfg.Capabilities.Agents),
		AgentModesResolver: b.currentAgentModes,
	}

	// Create tool result cache (per-session lifetime).
	cacheTTL := time.Duration(cfg.Executor.ToolResultBudget.CacheTTLSeconds) * time.Second
	toolCache := agent.NewToolResultCache(cacheTTL)

	// Convert per-tool truncation config from builder to agent types.
	perToolTruncation := make(map[string]agent.ToolTruncationConfig, len(cfg.ToolLimits.PerToolTruncation))
	for name, tc := range cfg.ToolLimits.PerToolTruncation {
		perToolTruncation[name] = agent.ToolTruncationConfig{
			MaxLines: tc.MaxLines,
			MaxBytes: tc.MaxBytes,
		}
	}

	// Token counter, budgets, circuit breaker
	toolResultBudget := agent.ToolResultBudget{
		HardCapTokens:   cfg.Executor.ToolResultBudget.HardCapTokens,
		MaxFillFraction: cfg.Executor.ToolResultBudget.MaxFillFraction,
	}
	circuitBreaker := agent.DefaultCircuitBreakerConfig()
	cb := cfg.Executor.CircuitBreaker
	circuitBreaker.RepeatNudgeThreshold = cb.RepeatNudgeThreshold
	circuitBreaker.RepeatAbortThreshold = cb.RepeatAbortThreshold
	circuitBreaker.TruncationAbortThreshold = cb.TruncationAbortThreshold
	circuitBreaker.ParseErrorAbortThreshold = cb.ParseErrorAbortThreshold
	circuitBreaker.FruitlessNudgeThreshold = cb.FruitlessNudgeThreshold
	circuitBreaker.FruitlessAbortThreshold = cb.FruitlessAbortThreshold
	circuitBreaker.FruitlessMaxResultLen = cb.FruitlessMaxResultLen
	circuitBreaker.SameToolRepeatNudgeThreshold = cb.SameToolRepeatNudgeThreshold
	circuitBreaker.SameToolRepeatAbortThreshold = cb.SameToolRepeatAbortThreshold
	circuitBreaker.SameToolResultSizeDelta = cb.SameToolResultSizeDelta

	// ModelProfiles loop hardening: tighter breaker thresholds when enabled
	// (specs/domains/model-profiles.md).
	circuitBreaker = applyLoopHardening(circuitBreaker, cfg.ModelProfiles)

	// Logged LLM caller for step execution (wraps trackingCaller)
	loggedLLM := sdkagent.NewLoggingLLMCaller(trackingCaller, cfg.LLM.DefaultProviderName(), logger)
	loggedLLM = sdkagent.NewDumpCaller(loggedLLM, dumpWriter, logger)

	// Session skill manager: the session's discovery SET (SkillDirsForWorkspace —
	// project-local .agents/skills first, then the detected SDD framework's
	// dirs, then the shared base dirs; the framework catalog is keyed on the
	// project checkout, not this execution workspace) resolves to the set's
	// SHARED read-only catalog manager (ADR-168). A scan-per-build manager
	// exists only on the no-catalog path (tests, builders wired without one).
	sessionSkillMgr := b.buildSessionSkillManager(workspacePath, sddCheckoutPath, logger)

	// Session agent manager: the agent half of the same funnel over
	// AgentDirsForWorkspace (project-local .agents/agents prepended; nil-safe
	// when no agent dirs are configured) — also the shared read-only catalog
	// instance when a catalog is wired.
	sessionAgentMgr := b.buildSessionAgentManager(workspacePath, logger)

	// Per-session ToolRegistry clone: runtime policy mutations must not leak across
	// sessions; the clone shares the fl1nt/tools registry but has its own groupPolicies view,
	// and registerSessionRegistry records it as live for the security push
	// (specs/architecture/security-model.md).
	sessionRegistry := b.registerSessionRegistry()

	// Mirror the per-tool-call ceiling onto the session registry so a user-confirmation
	// wait can be bounded just under it and yield a clean denial (the run continues)
	// instead of the executor's watchdog aborting on a slow human answer.
	sessionRegistry.SetToolCallTimeout(time.Duration(cfg.Timeouts.ToolCallTimeout) * time.Second)

	// Bind the session judge to the session's OWN router — even the first escalation is
	// judged on this session's provider/model, or on the llm.service_models.judge pin
	// when one resolved for this router (specs/decisions/028-session-pinned-judge.md).
	b.bindSessionJudge(cfg, llmRouter, serviceModels, sessionRegistry, usageTracker)

	// HITLHandler.OnToolCall runs before every tool call; PolicyUserConfirm tools fall
	// through to auto-execute when ConfirmFunc is nil — intended, the HITL handler already
	// intercepted at the executor level.

	totalElapsed := time.Since(buildStart)
	if totalElapsed > 100*time.Millisecond {
		b.log().Warn("orchestrator Build slow", "elapsed_ms", totalElapsed.Milliseconds(),
			"wait_ready_ms", waitElapsed.Milliseconds())
	}

	// Lazy local-model probe for this session, closing over the per-session model registry
	// so the discovered window lands where Resolve reads it
	// (specs/domains/llm-providers.md). onWindow pushes a late-arriving result into the
	// emitter's display window so the status bar corrects MID-task.
	localProbe := b.buildLocalModelProbe(cfg, modelReg, func(model string, window int) {
		if setter, ok := emitter.(DisplayContextWindowForModelSetter); ok {
			setter.SetDisplayContextWindowForModel(model, window)
		}
	})
	// Probe the session's default model once at construction so the first request
	// benefits from the real context window.
	if defaultModel := llm.BareModel(llmRouter.ActiveModel()); defaultModel != "" {
		localProbe(defaultModel)
	}

	// Mechanical edit verification (executor.verify_on_edit): armed only when enabled AND
	// a workspace is active — the runner is config-authored and runs via ExecuteUnattended
	// (specs/domains/verify-on-edit.md).
	var verifyOnEditRunner sdkagent.EditVerifyRunner
	if cfg.Executor.VerifyOnEdit.Enabled {
		switch {
		case strings.TrimSpace(cfg.Executor.VerifyOnEdit.Command) == "":
			// Documented as required when enabled; an empty one would
			// silently disable verification, so surface it.
			logger.Warn("verify-on-edit is enabled but executor.verify_on_edit.command is empty — verification is inactive until a command is configured")
		case workspacePath == "":
			logger.Debug("verify-on-edit enabled but no workspace is active — verification stays inactive for this orchestrator")
		}
		if workspacePath != "" {
			verifyOnEditRunner = buildEditVerifyRunner(
				sessionRegistry,
				workspacePath,
				cfg.Executor.VerifyOnEdit.Command,
				cfg.Executor.VerifyOnEdit.Timeout,
				time.Duration(cfg.Timeouts.BashMaxTimeout)*time.Second,
				logger,
			)
			if verifyOnEditRunner != nil {
				logger.Info("verify-on-edit enabled",
					"command", cfg.Executor.VerifyOnEdit.Command,
					"timeout", cfg.Executor.VerifyOnEdit.Timeout,
					"max_output_chars", cfg.Executor.VerifyOnEdit.MaxOutputChars)
			}
		}
	}

	// Ownership of the registry transfers to the orchestrator (via OnCleanup above) only
	// once construction returns, so even a panic inside NewOrchestrator releases the
	// registration below.
	orch := NewOrchestrator(orchConfig, OrchestratorDeps{
		Router:                coreRouter,
		LLM:                   loggedLLM,
		ModelSwitcher:         llmRouter,
		ServiceModels:         serviceModels,
		VisionResolver:        newMarkitdownVisionResolver(llmRouter, modelReg, cfg),
		ValidateModelOverride: modelOverrideValidator(llmRouter),
		ToolExec:              sessionRegistry,         // ToolExecutor (per-session policy view)
		ToolRegistry:          b.registry.ToolRegistry, // fl1nt/tools ToolRegistry (shared)
		TokenCounter:          tokenCounter,
		ContextFactory:        contextFactory,
		Reflector:             coreReflector,
		Logger:                logger,
		ServiceMetrics:        b.serviceMetrics,
		Emitter:               emitter,
		ModelRegistry:         modelReg,
		ToolResultBudget:      toolResultBudget,
		CircuitBreaker:        circuitBreaker,
		BBFactory:             bbFactory,
		TrackingCaller:        trackingCaller,
		VectorSearchFunc:      b.vectorSearchFunc,
		VectorSearchWaitFunc:  b.vectorSearchWaitFunc,
		// Raw configured value: 0 (fail-fast) is enforced by the desktop search closure
		// before this bound; an orchestrator zero → 3s default.
		VectorSearchWaitTimeout:  b.vectorSearchWaitTimeout,
		VectorSearchWaitDisabled: b.vectorSearchWaitDisabled,
		SkillManager:             sessionSkillMgr,
		AgentManager:             sessionAgentMgr,
		CoreToolRegistry:         sessionRegistry, // per-session registry (No-Project tool disabling)
		ToolCache:                toolCache,
		PerToolTruncation:        perToolTruncation,
		StepDumpTracker:          stepDumpTracker,
		ProviderName:             cfg.LLM.DefaultProviderName(),
		LocalModelProbe:          localProbe,
		// Mechanical edit verification runner (nil = disabled); inert in No-Project
		// (CHAT) mode and goal-loop turns.
		VerifyOnEdit:               verifyOnEditRunner,
		VerifyOnEditMaxOutputChars: cfg.Executor.VerifyOnEdit.MaxOutputChars,
		// Release the session registry's live-tracking entry on cleanup, so security
		// pushes stop reaching dead clones.
		OnCleanup: func() {
			b.unregisterSessionRegistry(sessionRegistry)
			b.unregisterSessionModelRegistry(modelReg)
		},
	})
	modelRegOwned = true
	return orch, nil
}

// RebuildRouter creates and caches a new LLM router from the given config (LLM settings
// changed at runtime); on success it clears initErr so session creation can proceed even
// if startup initialization had failed.
func (b *OrchestratorBuilder) RebuildRouter(cfg *BuilderConfig) error {
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.waitReady(waitCtx); err != nil {
		return err
	}
	llmRouter, modelReg, err := b.buildRouter(context.Background(), cfg, nil)
	if err != nil {
		return err
	}
	b.mu.Lock()
	b.llmRouter = llmRouter
	b.modelRegistry = modelReg
	// Re-resolve the builder-level service-model pins against the NEW router:
	// a provider the rebuild dropped must fall back to that router's active
	// model (fail-soft at resolution, with its aggregated warn — deduped while
	// the resolution outcome stays unchanged), not pin a call to a provider
	// that is no longer configured.
	b.serviceModels = b.resolveServiceModels(llmRouter, cfg.LLM.ServiceModels, b.log())
	b.initErr = nil
	b.mu.Unlock()
	return nil
}

// RebuildJudge recreates the tool judge from the given config.
// If router is nil, the cached router is used.
func (b *OrchestratorBuilder) RebuildJudge(cfg *BuilderConfig) {
	waitCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := b.waitReady(waitCtx); err != nil {
		b.log().Warn("rebuildJudge: builder not ready", "error", err)
		return
	}
	b.mu.RLock()
	llmRouter := b.llmRouter
	b.mu.RUnlock()
	b.rebuildJudgeInternal(cfg, llmRouter)
}

// ReconfigureMCP, StopGateway, SetMCPWorkDir, and configToGatewayConfig live
// in builder_mcp.go (W-16 file split).

// UpdateSecurityPolicies applies security policy overrides from config to the shared
// registry and every live session registry, so the change is in force for already-open
// sessions as well.
func (b *OrchestratorBuilder) UpdateSecurityPolicies(cfg *BuilderConfig) {
	b.applySecurityPolicies(cfg)
}

// UpdateShellBlocklist re-registers the shell-execution tool with the execute-group
// command blocklist and the shell_exec launch-shape override: the blocklist compiles
// into the tool and shapes its description, so runtime edits need re-registration; a
// compile failure keeps the previous tool.
func (b *OrchestratorBuilder) UpdateShellBlocklist(cfg *BuilderConfig) error {
	// Fail closed: an absent execute group or a never-materialized (nil) blocklist must
	// not re-register the shell tool with an empty list. ToBuilderConfig materializes an
	// explicit empty list, so production always arrives non-nil; an explicitly emptied
	// list is a deliberate clear.
	execGroup, ok := cfg.Security.Groups[string(sdktools.GroupExecute)]
	if !ok {
		return errors.New("security config is missing the execute group; refusing to compile an empty shell blocklist")
	}
	if execGroup.Blocklist == nil {
		return errors.New("security config execute group has no blocklist; refusing to compile an empty shell blocklist")
	}
	return tools.UpdateShellTool(b.registry, execGroup.Blocklist, builtins.BashTimeouts{
		MaxTimeout: time.Duration(cfg.Timeouts.BashMaxTimeout) * time.Second,
		WaitDelay:  time.Duration(cfg.Timeouts.BashWaitDelay) * time.Second,
	}, cfg.ShellExec.BashExec, cfg.ShellExec.PoshExec)
}

// UpdateSearchTool replaces or removes the web_search tool in the registry.
func (b *OrchestratorBuilder) UpdateSearchTool(cfg *BuilderConfig) error {
	apiKey := cfg.ExpandEnvVars(cfg.Search.APIKey)
	baseURL := cfg.ExpandEnvVars(cfg.Search.BaseURL)
	limits := builtins.WebSearchLimits{
		MaxResults: cfg.ToolLimits.WebSearchMaxResults,
		Timeout:    time.Duration(cfg.Timeouts.WebSearchTimeout) * time.Second,
	}
	b.mu.RLock()
	pc := b.proxyClient
	b.mu.RUnlock()
	return tools.UpdateSearchToolWithClient(b.registry, cfg.Search.Provider, apiKey, baseURL, limits, pc)
}

// RebuildProxy rebuilds the proxy HTTP client from the given config and propagates
// the new transport to all subsystems: web tools, MCP gateway, LLM router, and judge.
func (b *OrchestratorBuilder) RebuildProxy(ctx context.Context, cfg *BuilderConfig) error {
	if err := b.waitReady(ctx); err != nil {
		return err
	}

	if !cfg.Proxy.Enabled {
		b.mu.Lock()
		b.proxyClient = nil
		b.mu.Unlock()
		// Always clear global env on disable, regardless of SetGlobalEnv — the
		// user explicitly switched the proxy off; a stale HTTP_PROXY must not linger.
		proxy.ClearEnvVars()
	} else {
		proxyClient, err := proxy.BuildClient(cfg.Proxy, time.Duration(cfg.Timeouts.WebFetchProxyTimeout)*time.Second, b.logger)
		if err != nil {
			return fmt.Errorf("building proxy client: %w", err)
		}
		b.mu.Lock()
		b.proxyClient = proxyClient
		b.mu.Unlock()
		// Global env mutation (W-12). Never clear when the proxy is enabled —
		// the user may have set proxy env vars externally.
		if cfg.Proxy.SetGlobalEnv {
			proxy.SetEnvVars(cfg.Proxy)
		}
	}

	// Propagate to web tools
	if err := b.UpdateWebTools(cfg); err != nil {
		return fmt.Errorf("propagating web tools: %w", err)
	}

	// Propagate to MCP gateway (reconnects HTTP servers with new transport)
	if err := b.ReconfigureMCP(ctx, cfg); err != nil {
		b.log().Warn("failed to reconfigure MCP with new proxy", "error", err)
	}

	// Rebuild LLM router (new sessions will use the new proxy client)
	if err := b.RebuildRouter(cfg); err != nil {
		b.log().Warn("failed to rebuild router with new proxy", "error", err)
	}

	// Rebuild judge
	b.RebuildJudge(cfg)

	return nil
}

// UpdateWebTools re-registers web_fetch and web_search tools with the current proxy client.
func (b *OrchestratorBuilder) UpdateWebTools(cfg *BuilderConfig) error {
	fetchLimits := builtins.WebFetchLimits{
		Timeout: time.Duration(cfg.Timeouts.WebFetchTimeout) * time.Second,
		Retries: cfg.Timeouts.WebFetchRetries,
	}
	b.mu.RLock()
	pc := b.proxyClient
	b.mu.RUnlock()
	tools.UpdateWebFetchTool(b.registry, fetchLimits, pc)

	searchLimits := builtins.WebSearchLimits{
		MaxResults: cfg.ToolLimits.WebSearchMaxResults,
		Timeout:    time.Duration(cfg.Timeouts.WebSearchTimeout) * time.Second,
	}
	apiKey := cfg.ExpandEnvVars(cfg.Search.APIKey)
	baseURL := cfg.ExpandEnvVars(cfg.Search.BaseURL)
	return tools.UpdateSearchToolWithClient(b.registry, cfg.Search.Provider, apiKey, baseURL, searchLimits, pc)
}

// GenerateTitle generates a concise conversation title via the cached LLM router under
// the one-shot service policy (specs/domains/llm-providers.md): the parse never
// fails — an empty title is valid (the backend replaces it with fallback text), so no
// nudge loop engages; transport errors pass through as-is.
func (b *OrchestratorBuilder) GenerateTitle(ctx context.Context, userMessage string, activeSkills []string) (string, error) {
	if err := b.waitReady(ctx); err != nil {
		return "", err
	}

	b.mu.RLock()
	llmRouter := b.llmRouter
	// The set-taking seam applies the title pin inside (resolution precedes the
	// request build, so the reasoning tier resolves from the pin).
	serviceModels := b.serviceModels
	b.mu.RUnlock()

	if llmRouter == nil {
		return "", errors.New("llm router not available")
	}

	var caller oneshot.Caller = llmRouter
	if dw := agent.DumpWriterFromContext(ctx); dw != nil {
		caller = sdkagent.NewLoggingLLMCaller(caller, llmRouter.ActiveProviderName(), b.logger)
		caller = sdkagent.NewDumpCaller(caller, dw, b.logger)
	}
	return generateTitleWithCaller(ctx, caller, b.serviceMetrics, bareActiveModel(llmRouter), serviceModels, b.log(), userMessage, activeSkills)
}

// generateTitleWithCaller issues the title one-shot. It is a separate function so tests
// can inject a mock caller and verify the request shape deterministically; set carries
// the per-build llm.service_models resolution (nil = unconfigured — the builder
// router's active model; production invokes this on the app-level builder, so the
// fallback is the global default, not any session's model).
func generateTitleWithCaller(ctx context.Context, caller oneshot.Caller, metrics *ServiceMetrics, model string, set *ServiceModelOverrides, logger *slog.Logger, userMessage string, activeSkills []string) (string, error) {
	model, caller = applyServiceModelOverride(set, ServiceKindTitle, model, caller)
	systemPrompt := "Generate a concise title (3-7 words) describing the primary goal for a conversation that starts with the following user message. Output ONLY the title text, no quotes, no punctuation at the end."
	if len(activeSkills) > 0 {
		systemPrompt += "\n\nThe user has explicitly activated the following skills: " + strings.Join(activeSkills, ", ") + ". Consider these when determining the topic."
	}

	req := llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userMessage},
		},
		MaxTokens:       30,
		Temperature:     &oneshotTempTitle, // oneshot service policy — explicit value wins over any profile
		ReasoningEffort: serviceReasoningEffort(model, oneshotTierTitle),
		// Auxiliary text composition call — summarization class.
		CallPurpose: llm.CallPurposeSummarization,
	}
	return serviceCall(ctx, metrics, logger, ServiceKindTitle, model, caller, req, titleContent, oneshot.Options[string]{})
}

// titleContent passes the response content through unchanged: any content is a valid
// title (the backend falls back to first-words text), so the nudge loop has nothing to
// repair. The nil branch is unreachable defensive code — oneshot.Do itself treats
// (nil, nil) as a parse failure; transport errors are returned by Do.
func titleContent(resp *llm.ChatResponse) (string, error) {
	if resp == nil {
		return "", nil
	}
	return resp.Message.Content, nil
}

// conventionalCommitRe validates the Conventional Commits shape:
// <type>[scope]: <description> over feat/fix/docs/style/refactor/perf/test/
// build/ci/chore/revert; (?s) lets multi-line messages (with body) pass.
var conventionalCommitRe = regexp.MustCompile(
	`(?s)^(feat|fix|docs|style|refactor|perf|test|build|ci|chore|revert)(\([^)]*\))?: .+$`,
)

// isValidConventionalCommit checks the regex plus a lowercase first character
// of the description line (proper nouns mid-line like "GitHub" are allowed).
func isValidConventionalCommit(msg string) bool {
	if !conventionalCommitRe.MatchString(msg) {
		return false
	}
	idx := strings.IndexByte(msg, ':')
	if idx < 0 {
		return false
	}
	descLine := msg[idx+1:]
	if nl := strings.IndexByte(descLine, '\n'); nl >= 0 {
		descLine = descLine[:nl]
	}
	descLine = strings.TrimSpace(descLine)
	if descLine == "" {
		return false
	}
	return descLine[0] >= 'a' && descLine[0] <= 'z'
}

// extractCommitMessage extracts the best commit-message text via the oneshot toolkit
// (fence and preamble stripped) — covering small models that put the message into a
// reasoning field instead of Content. "" when nothing usable.
func extractCommitMessage(resp *llm.ChatResponse) string {
	return oneshot.Text(resp)
}

// optimizedPromptMarkerStart / optimizedPromptMarkerEnd are the unambiguous boundaries
// the rewrite prompt instructs the LLM to emit; extractOptimizedPrompt searches them
// first, falling back to the legacy heuristic when they are absent.
const (
	optimizedPromptMarkerStart = "### OPTIMIZED_PROMPT_START"
	optimizedPromptMarkerEnd   = "### OPTIMIZED_PROMPT_END"
)

// extractOptimizedPrompt extracts the optimized prompt in two phases: oneshot.Marked
// finds both markers (first candidate carrying both wins); with no markers at all, the
// oneshot heuristic strips fences and reasoning prefixes — marker-using models extract
// unambiguously, older models still work.
func extractOptimizedPrompt(resp *llm.ChatResponse) string {
	// Phase 1 — markers found: return what is between them (may be empty); do NOT
	// fall through to the heuristic.
	if extracted, ok := oneshot.Marked(resp, optimizedPromptMarkerStart, optimizedPromptMarkerEnd); ok {
		return extracted
	}

	// Phase 2 — heuristic fallback (models that don't use markers).
	for _, candidate := range oneshot.CandidateTexts(resp) {
		stripped := strings.TrimSpace(oneshot.StripReasoningPrefix(oneshot.StripFence(candidate)))
		if stripped != "" {
			return stripped
		}
	}

	return ""
}

// errCommitUnparseable marks commit-message parse failures so the final oneshot refusal
// (wrapping the last parse error) is recognized and re-surfaced with operator-facing advice.
var errCommitUnparseable = errors.New("commit message unparseable")

// commitMessageRetryHint restates the Conventional Commits contract inside the
// oneshot nudge; the failed output itself rides the assistant echo message.
const commitMessageRetryHint = "The previous output did not follow the Conventional Commits format.\n" +
	"Your output MUST start with a valid type prefix: feat, fix, docs, " +
	"style, refactor, perf, test, build, ci, chore, or revert.\n" +
	"Example: feat(auth): add token validation\n\n" +
	"DO NOT prefix with phrases like 'this commit', 'Here is the commit message:', " +
	"'Based on my analysis:', or similar."

// buildCommitMessageRequest constructs the commit-message request under the oneshot
// service policy (explicit sampling values win over any profile; summarization purpose
// for observability); the caller resolves the reasoning tier per active model.
func buildCommitMessageRequest(diff, reasoningEffort string) llm.ChatRequest {
	// Reasoning models count reasoning tokens against the output budget; 2048 covers
	// reasoning plus a short Conventional Commits message while capping runaway output
	// (non-reasoning models stop naturally earlier).
	const commitMsgMaxTokens = 2048

	return llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: coreprompts.CommitMessage},
			{Role: "user", Content: "## Staged Diff\n\n" + diff},
		},
		MaxTokens:       commitMsgMaxTokens,
		Temperature:     &oneshotTempCommit, // oneshot service policy — explicit value wins over any profile
		ReasoningEffort: reasoningEffort,
		// Auxiliary text composition call — summarization class.
		CallPurpose: llm.CallPurposeSummarization,
	}
}

// GenerateCommitMessage produces a Conventional Commits message from the
// staged diff via the cached LLM router (specs/domains/llm-providers.md,
// service calls): the caller owns the request timeout; the parse-retry loop
// belongs to the oneshot client and provider retry to the Router.
func (b *OrchestratorBuilder) GenerateCommitMessage(ctx context.Context, diff string) (string, error) {
	if err := b.waitReady(ctx); err != nil {
		b.log().Warn("commit message generation aborted: builder not ready",
			"err", err, "diff_bytes", len(diff))
		return "", err
	}

	b.mu.RLock()
	llmRouter := b.llmRouter
	b.mu.RUnlock()

	if llmRouter == nil {
		b.log().Error("commit message generation failed: llm router not available",
			"diff_bytes", len(diff))
		return "", errors.New("llm router not available")
	}

	var caller oneshot.Caller = llmRouter
	if dw := agent.DumpWriterFromContext(ctx); dw != nil {
		caller = sdkagent.NewLoggingLLMCaller(caller, llmRouter.ActiveProviderName(), b.logger)
		caller = sdkagent.NewDumpCaller(caller, dw, b.logger)
	}
	providerName := llmRouter.ActiveProviderName()
	b.log().Debug("generating commit message",
		"provider", providerName, "diff_bytes", len(diff))

	return b.generateCommitMessageWithCaller(ctx, caller, providerName, bareActiveModel(llmRouter), diff)
}

// generateCommitMessageWithCaller runs the commit-message one-shot. It is a separate
// method so tests can inject a mock caller and verify the client-owned retry behavior
// deterministically. The commit_message service-model pin (if resolved) is applied here
// — before the request is built, so the reasoning tier resolves from the pin.
func (b *OrchestratorBuilder) generateCommitMessageWithCaller(
	ctx context.Context,
	caller oneshot.Caller,
	providerName string,
	model string,
	diff string,
) (string, error) {
	model, caller = b.applyServiceModelOverride(ServiceKindCommitMessage, model, caller)
	req := buildCommitMessageRequest(diff, serviceReasoningEffort(model, oneshotTierCommit))

	message, err := serviceCall(ctx, b.serviceMetrics, b.log(), ServiceKindCommitMessage, model, caller, req, b.commitMessageParse(providerName, diff), oneshot.Options[string]{
		RetryHint: commitMessageRetryHint,
	})
	if err != nil {
		if errors.Is(err, errCommitUnparseable) {
			b.log().Warn("commit message generation failed validation after all retries",
				"diff_bytes", len(diff), "provider", providerName)
			return "", fmt.Errorf("the model produced an invalid commit message after "+
				"multiple attempts; try a different model or reduce the staged diff size: %w", err)
		}
		// Transport error — never retried here (the Router owns provider retry); classified
		// so operators can tell an oversized diff from a deadline or provider-side error —
		// the single place the cause is logged.
		switch {
		case errors.Is(err, llm.ErrContextWindowExceeded):
			b.log().Error("commit message generation failed: staged diff exceeds model context window",
				"err", err, "diff_bytes", len(diff), "provider", providerName)
		case errors.Is(err, context.DeadlineExceeded):
			b.log().Error("commit message generation failed: LLM call timed out",
				"err", err, "diff_bytes", len(diff), "provider", providerName)
		default:
			b.log().Error("commit message generation failed: LLM call error",
				"err", err, "diff_bytes", len(diff), "provider", providerName)
		}
		return "", err
	}
	return message, nil
}

// commitMessageParse extracts and validates the commit message; empty or invalid outputs
// are retryable parse failures surfaced via the assistant echo.
func (b *OrchestratorBuilder) commitMessageParse(providerName, diff string) oneshot.Parse[string] {
	return func(resp *llm.ChatResponse) (string, error) {
		message := extractCommitMessage(resp)
		if message == "" {
			// The call succeeded but produced no usable text — with a reasoning model a
			// too-small output budget is consumed by reasoning tokens; surface it instead
			// of a silent UI no-op.
			hasReasoning := resp != nil && (resp.Message.ReasoningContent != "" || resp.Reasoning != "")
			stopReason := ""
			if resp != nil {
				stopReason = resp.StopReason
			}
			b.log().Warn("commit message generation produced no usable output",
				"diff_bytes", len(diff), "provider", providerName,
				"stop_reason", stopReason, "has_reasoning", hasReasoning)
			if hasReasoning {
				return "", fmt.Errorf("%w: the model produced no commit message text "+
					"(its output budget was likely consumed by reasoning); "+
					"try a non-reasoning model, a smaller staged diff, or a larger model", errCommitUnparseable)
			}
			return "", fmt.Errorf("%w: the model produced an empty commit message; "+
				"try again or use a different model", errCommitUnparseable)
		}

		// Validate Conventional Commits format.
		if !isValidConventionalCommit(message) {
			b.log().Debug("commit message validation failed, will retry",
				"diff_bytes", len(diff), "provider", providerName)
			return "", fmt.Errorf("%w: output does not follow the Conventional Commits format "+
				"(a valid type prefix plus a lowercase description is required)", errCommitUnparseable)
		}
		return message, nil
	}
}

// ProviderModelsListing is display/prefill data for the settings UI.
// See specs/domains/llm-providers.md.
type ProviderModelsListing struct {
	Models        []string
	Metadata      map[string]llm.ModelMetadata // Detector metadata keyed by lowercased ID.
	ProtocolHints map[string]llm.APIProtocol   // OpenCode Go hints keyed by exact ID.
}

// ListProviderModels returns a provider's model listing for the settings UI:
// deduplicated names (LM Studio and multi-tenant gateways legitimately report
// the same ID twice) plus the detector-chain metadata parsed from the same
// raw listing entries — OpenAI-compatible endpoints only; other provider
// kinds carry names with nil metadata.
func (b *OrchestratorBuilder) ListProviderModels(ctx context.Context, provider string, cfg *BuilderConfig) (ProviderModelsListing, error) {
	listing, err := b.fetchProviderModels(ctx, provider, cfg)
	if err != nil {
		return ProviderModelsListing{}, err
	}
	listing.Models = dedupeModelNames(listing.Models)
	return listing, nil
}

// chatGPTProviderName is the fixed key of the typed ChatGPT provider
// (llm.chatgpt, specs/domains/llm-providers.md) — the name every
// ChatGPT-specific dial/auth shape branches on.
const chatGPTProviderName = "chatgpt"

// misconfiguredProxyTransport builds the dial-path dead end for a provider
// proxy_url whose client failed to build (ADR-180: a mis-typed URL takes its
// provider down at the next dial — fail visible, not silent). The transport
// keeps the *http.Transport shape llmtls pin-wrapping clones, but its Proxy
// function refuses every request with the build reason: no dial ever
// happens, so neither the global posture nor a direct route can mask the
// routing the operator asked for.
func misconfiguredProxyTransport(buildErr error) *http.Transport {
	return &http.Transport{
		Proxy: func(*http.Request) (*url.URL, error) {
			return nil, fmt.Errorf("provider proxy_url client failed to build; routing refused: %w", buildErr)
		},
	}
}

// MisconfiguredProxyClient wraps misconfiguredProxyTransport into a bounded
// client — the shared fail-closed shape for a per-provider proxy posture
// that cannot build: the builder's per-provider cache and the backend
// provider-auth instance dial path both hand it out.
func MisconfiguredProxyClient(buildErr error, timeout time.Duration) *http.Client {
	return &http.Client{Transport: misconfiguredProxyTransport(buildErr), Timeout: timeout}
}

// fetchProviderModels resolves the raw model-name list (built-in registry entries or an
// endpoint fetch; names sorted where the fetch produces them) plus, for
// OpenAI-compatible endpoints, the detector-chain metadata from the same
// listing; ListProviderModels dedupes before display.
func (b *OrchestratorBuilder) fetchProviderModels(ctx context.Context, provider string, cfg *BuilderConfig) (ProviderModelsListing, error) {
	// Snapshot the proxy client under the read lock so every listing branch honors the
	// same proxy as the chat path, without racing RebuildProxy; no lock across network calls.
	b.mu.RLock()
	proxyClient := b.proxyClient
	b.mu.RUnlock()
	// The bypass matcher mirrors the live proxy transport's Proxy func; both rebuild from
	// the same cfg, so a stale-matcher race self-corrects on the next rebuild — same
	// tolerance as every other cfg snapshot in this file.
	bypass := proxy.NewBypassMatcher(cfg.Proxy.BypassList)
	log := b.log()

	switch provider {
	case "anthropic":
		return ProviderModelsListing{Models: llm.BuiltInModelNames("anthropic-api")}, nil
	case chatGPTProviderName:
		pc, ok := cfg.LLM.ProviderConfigs[chatGPTProviderName]
		if !ok {
			return ProviderModelsListing{}, errors.New("ChatGPT provider not configured")
		}
		apiKey := cfg.ExpandEnvVars(pc.APIKey)
		if apiKey == "" {
			return ProviderModelsListing{}, errors.New("ChatGPT API key not configured")
		}
		// Fixed provider: no pin key exists (api.openai.com has a public certificate) —
		// this only threads the dial policy.
		ownClient := b.providerProxyClientFor(chatGPTProviderName, pc.ProxyURL, cfg, log)
		models, err := listOpenAIModels(ctx, "", apiKey, dialClientForTarget(proxyClient, ownClient, bypass, "api.openai.com", "", log))
		if err != nil {
			return ProviderModelsListing{}, err
		}
		return ProviderModelsListing{Models: filterKnownFamilyModels(models)}, nil
	default:
		// Type-based dispatch: look up the provider by name, then dispatch on ProviderType.
		pc, ok := cfg.LLM.ProviderConfigs[provider]
		if !ok {
			return ProviderModelsListing{}, fmt.Errorf("unknown provider: %s", provider)
		}
		switch pc.ProviderType {
		case "openai":
			baseURL := cfg.ExpandEnvVars(pc.BaseURL)
			apiKey := cfg.ExpandEnvVars(pc.APIKey)
			if baseURL == "" {
				return ProviderModelsListing{}, fmt.Errorf("openAI-compatible base URL not configured for provider %q", provider)
			}
			// Per-provider TLS pin enforced on the EFFECTIVE dial path — the
			// provider's own proxy wins strictly (no bypass list, ADR-180),
			// else the global posture with the pin applied to the tunneled
			// handshake too (partial supersession of ADR-054 §2). The
			// listing reaches self-signed endpoints exactly like the chat
			// path. The fallback leg is strict: a wrong URL or revoked key
			// on the Fetch Models surface must be actionable, unlike the
			// best-effort lazy probe. The user-attended surface also carries
			// the wider settingsListingTimeout per leg — the session-path 3s
			// probe budget must not decide a settings click's fate.
			ownClient := b.providerProxyClientFor(provider, pc.ProxyURL, cfg, log)
			client := dialClientForTarget(proxyClient, ownClient, bypass, baseURL, pc.TLSFingerprint, log)
			var entries []rawModelEntry
			var listing ProviderModelsListing
			var err error
			if isOpenCodeGoBaseURL(baseURL) {
				entries, listing.ProtocolHints, err = fetchOpenCodeGoCatalog(ctx, apiKey, client, settingsListingTimeout)
				if err != nil {
					return ProviderModelsListing{}, err
				}
				listing.Metadata = detectListingMetadata(entries)
			} else {
				entries, listing.Metadata, err = fetchListingEntries(ctx, baseURL, apiKey, "", client, log, true, settingsListingTimeout)
				if err != nil && len(entries) == 0 {
					return ProviderModelsListing{}, err
				}
				if err != nil {
					log.Warn("provider model listing fallback leg failed; serving native listing entries",
						"base_url", baseURL, "error", err)
				}
			}
			listing.Models = make([]string, 0, len(entries))
			for _, e := range entries {
				listing.Models = append(listing.Models, e.ID)
			}
			sort.Strings(listing.Models)
			return listing, nil
		case "anthropic":
			baseURL := cfg.ExpandEnvVars(pc.BaseURL)
			// Fixed "anthropic" provider (no BaseURL): built-in Claude list. An
			// anthropic_compatible entry queries /v1/models and falls back to the
			// built-in list on any error so the UI degrades gracefully.
			if baseURL == "" {
				return ProviderModelsListing{Models: llm.BuiltInModelNames("anthropic-api")}, nil
			}
			apiKey := cfg.ExpandEnvVars(pc.APIKey)
			ownClient := b.providerProxyClientFor(provider, pc.ProxyURL, cfg, log)
			names, err := listAnthropicModels(ctx, baseURL, apiKey, dialClientForTarget(proxyClient, ownClient, bypass, baseURL, pc.TLSFingerprint, log))
			if err != nil {
				log.Warn("anthropic-compatible model listing failed; falling back to built-in list",
					"provider", provider, "base_url", baseURL, "error", err)
				return ProviderModelsListing{Models: llm.BuiltInModelNames("anthropic-api")}, nil
			}
			return ProviderModelsListing{Models: names}, nil
		default:
			return ProviderModelsListing{}, fmt.Errorf("unsupported provider type %q for provider %q", pc.ProviderType, provider)
		}
	}
}

// filterKnownFamilyModels returns only models that belong to a recognized family.
func filterKnownFamilyModels(models []string) []string {
	result := make([]string, 0, len(models))
	for _, m := range models {
		if llm.DetectFamily(m) != llm.FamilyDefault {
			result = append(result, m)
		}
	}
	return result
}

// dedupeModelNames removes duplicates preserving first-occurrence order; no sortedness
// is assumed (registry lists and raw endpoint responses both flow through).
func dedupeModelNames(names []string) []string {
	if len(names) < 2 {
		return names
	}
	seen := make(map[string]struct{}, len(names))
	result := make([]string, 0, len(names))
	for _, n := range names {
		if _, dup := seen[n]; dup {
			continue
		}
		seen[n] = struct{}{}
		result = append(result, n)
	}
	return result
}

// SetSubscriptionTokenSource installs or withdraws one provider's builder-level
// subscription source. The historical zero value withdraws ChatGPT, the only
// provider that existed when that form was introduced. TokenSources replaces
// the complete map when supplied. RebuildRouter refreshes app-level routers;
// builder-default session routers observe auth changes on their next token call.
func (b *OrchestratorBuilder) SetSubscriptionTokenSource(cfg BuilderSubscriptionAuthConfig) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if cfg.TokenSources != nil {
		b.subscriptionAuth = BuilderSubscriptionAuthConfig{TokenSources: make(map[string]llm.TokenSource, len(cfg.TokenSources))}
		for name, source := range cfg.TokenSources {
			if name != "" && source != nil {
				b.subscriptionAuth.TokenSources[name] = source
			}
		}
		b.normalizeSubscriptionAuthLocked()
		return
	}
	if b.subscriptionAuth.TokenSources == nil {
		b.subscriptionAuth.TokenSources = make(map[string]llm.TokenSource)
	}
	// Preserve any legacy single-provider value before updating the map.
	if b.subscriptionAuth.ProviderName != "" && b.subscriptionAuth.TokenSource != nil {
		b.subscriptionAuth.TokenSources[b.subscriptionAuth.ProviderName] = b.subscriptionAuth.TokenSource
	}
	name := cfg.ProviderName
	if name == "" {
		name = chatGPTProviderName
	}
	if cfg.TokenSource == nil {
		delete(b.subscriptionAuth.TokenSources, name)
	} else {
		b.subscriptionAuth.TokenSources[name] = cfg.TokenSource
	}
	b.normalizeSubscriptionAuthLocked()
}

// normalizeSubscriptionAuthLocked keeps the legacy fields populated while
// exactly one source exists, preserving the original seam's read shape.
func (b *OrchestratorBuilder) normalizeSubscriptionAuthLocked() {
	b.subscriptionAuth.ProviderName = ""
	b.subscriptionAuth.TokenSource = nil
	if len(b.subscriptionAuth.TokenSources) == 0 {
		b.subscriptionAuth.TokenSources = nil
		return
	}
	if len(b.subscriptionAuth.TokenSources) == 1 {
		for name, source := range b.subscriptionAuth.TokenSources {
			b.subscriptionAuth.ProviderName = name
			b.subscriptionAuth.TokenSource = source
		}
	}
}

// subscriptionAuthSeam resolves the effective subscription-auth seam and
// marks whether request-time lookup should follow builder defaults.
func (b *OrchestratorBuilder) subscriptionAuthSeam(cfg *BuilderConfig) BuilderSubscriptionAuthConfig {
	if (cfg.SubscriptionAuth.TokenSource != nil && cfg.SubscriptionAuth.ProviderName != "") || cfg.SubscriptionAuth.TokenSources != nil {
		return snapshotSubscriptionAuth(cfg.SubscriptionAuth)
	}
	b.mu.RLock()
	defer b.mu.RUnlock()
	seam := snapshotSubscriptionAuth(b.subscriptionAuth)
	seam.followBuilderDefault = true
	return seam
}

func snapshotSubscriptionAuth(cfg BuilderSubscriptionAuthConfig) BuilderSubscriptionAuthConfig {
	out := cfg
	if cfg.TokenSources != nil {
		out.TokenSources = make(map[string]llm.TokenSource, len(cfg.TokenSources))
		for name, source := range cfg.TokenSources {
			out.TokenSources[name] = source
		}
	}
	return out
}

// RegisterVectorSearch adds the semantic_search tool to the shared registry (once the
// vector backend is available); waitFunc serves the RAG-hint path, which waits under the
// same deadline as the search. waitDisabled marks an EXPLICIT fail-fast (configured 0) —
// a zero waitTimeout alone would keep the 3s default.
func (b *OrchestratorBuilder) RegisterVectorSearch(searchFunc builtins.VectorSearchFunc, waitFunc builtins.VectorSearchWaitFunc, waitTimeout time.Duration, waitDisabled bool) {
	if searchFunc == nil {
		return
	}
	b.mu.Lock()
	b.vectorSearchFunc = searchFunc
	b.vectorSearchWaitFunc = waitFunc
	b.vectorSearchWaitTimeout = waitTimeout
	b.vectorSearchWaitDisabled = waitDisabled
	b.mu.Unlock()
	b.registry.Register(builtins.NewVectorSearchTool(searchFunc, waitFunc))
	if b.logger != nil {
		b.logger.Info("registered semantic_search tool")
	}
}

// SetVectorSearchEnabled live-applies the vector_index.enabled gate
// (UpdateIndexingSettings / a config that boots with indexing off).
//
// enabled=false unregisters the semantic_search tool from the shared
// registry — the fl1nt/tools registry underneath is shared by every per-session
// clone, so live sessions lose the tool too, not just future ones — and
// clears vectorSearchFunc/vectorSearchWaitFunc, which Build() forwards as
// nil OrchestratorDeps fields, disabling the RAG-hint injection for every
// session built afterwards. The cleared closures are stashed so a later
// enable restores the SAME call-time-resolving closures.
//
// enabled=true re-registers the tool from that stash and restores the RAG
// closures. With an empty stash (vector search never registered) it is a
// no-op. Both directions are idempotent.
func (b *OrchestratorBuilder) SetVectorSearchEnabled(enabled bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if enabled {
		if b.vectorSearchFuncStash == nil {
			return
		}
		b.vectorSearchFunc = b.vectorSearchFuncStash
		b.vectorSearchWaitFunc = b.vectorSearchWaitFuncStash
		b.vectorSearchFuncStash = nil
		b.vectorSearchWaitFuncStash = nil
		b.registry.Register(builtins.NewVectorSearchTool(b.vectorSearchFunc, b.vectorSearchWaitFunc))
		if b.logger != nil {
			b.logger.Info("registered semantic_search tool")
		}
		return
	}
	// Unregister even when nothing was stashed (a startup-disabled builder
	// has no closures to stash, but the tool — if any third party
	// registered one — still comes off): the shared registry’s Unregister is a no-op for
	// an absent name.
	b.registry.Unregister("semantic_search")
	if b.vectorSearchFunc == nil {
		return
	}
	b.vectorSearchFuncStash = b.vectorSearchFunc
	b.vectorSearchWaitFuncStash = b.vectorSearchWaitFunc
	b.vectorSearchFunc = nil
	b.vectorSearchWaitFunc = nil
}

// SetSkillDirs sets the base (shared) skill discovery directories; paths must already
// be absolute and expanded. The project-local directories — <ws>/.agents/skills and the
// SDD framework's declared skill dirs (e.g. <ws>/.claude/skills) — are derived per
// session by SkillDirsForWorkspace; do NOT include them.
func (b *OrchestratorBuilder) SetSkillDirs(dirs []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.baseSkillDirs = append([]string(nil), dirs...)
}

// GetBaseSkillDirs returns a copy of the base (shared) skill discovery directories.
func (b *OrchestratorBuilder) GetBaseSkillDirs() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]string(nil), b.baseSkillDirs...)
}

// SetCapabilityCatalog routes every skill/agent discovery entry point through
// c: per-set cached read-only managers, invalidated per directory by c's own
// watchers. Nil restores the scan-per-call behavior.
func (b *OrchestratorBuilder) SetCapabilityCatalog(c *CapabilityCatalog) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.capCatalog = c
}

// CapabilityCatalog returns the wired catalog, or nil when discovery scans
// directly.
func (b *OrchestratorBuilder) CapabilityCatalog() *CapabilityCatalog {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return b.capCatalog
}

// GetSkillDescriptors returns lightweight skill descriptors for an explicit
// discovery SET — the frontend ListSkills API's path. dirs is the complete
// ordered set (see SkillDirsForWorkspace); an empty set falls back to the
// shared base dirs, so a caller with no workspace still sees them. Served by
// the capability catalog when one is wired, scanned per call otherwise.
func (b *OrchestratorBuilder) GetSkillDescriptors(dirs []string) []skills.SkillDescriptor {
	scanDirs := dedupeSkillDirs(dirs)
	if len(scanDirs) == 0 {
		b.mu.RLock()
		scanDirs = append([]string(nil), b.baseSkillDirs...)
		b.mu.RUnlock()
	}

	if len(scanDirs) == 0 {
		return nil
	}

	if c := b.CapabilityCatalog(); c != nil {
		return c.SkillDescriptors(scanDirs)
	}
	sm := skills.NewSkillManager(scanDirs, b.log())
	if err := sm.Scan(); err != nil {
		b.log().Warn("GetSkillDescriptors scan failed", "error", err, "dirs", scanDirs)
	}
	return sm.List()
}

// SetAgentDirs sets the base (shared) Subagent Profile discovery directories;
// paths must already be absolute and expanded. The project-local directory is
// prepended automatically in AgentDirsForWorkspace — do NOT include it here.
func (b *OrchestratorBuilder) SetAgentDirs(dirs []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.baseAgentDirs = append([]string(nil), dirs...)
}

// GetBaseAgentDirs returns a copy of the base (shared) Subagent Profile
// discovery directories.
func (b *OrchestratorBuilder) GetBaseAgentDirs() []string {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return append([]string(nil), b.baseAgentDirs...)
}

// AgentDirsForWorkspace returns the ordered Subagent Profile discovery set for
// one workspace — <ws>/.agents/agents, then the shared base dirs — the
// counterpart of SkillDirsForWorkspace; "" (CHAT mode) yields the base dirs.
func (b *OrchestratorBuilder) AgentDirsForWorkspace(workspacePath string) []string {
	b.mu.RLock()
	baseDirs := append([]string(nil), b.baseAgentDirs...)
	b.mu.RUnlock()
	dirs := make([]string, 0, len(baseDirs)+1)
	if workspacePath != "" {
		dirs = append(dirs, filepath.Join(workspacePath, AgentsRelativePath))
	}
	dirs = append(dirs, baseDirs...)
	return dedupeSkillDirs(dirs)
}

// GetAgentDescriptors returns lightweight Subagent Profile descriptors for an
// explicit discovery set (AgentDirsForWorkspace), served by the capability
// catalog when one is wired and scanned per call otherwise. Unlike
// GetSkillDescriptors there is no base-dir fallback: an empty set returns
// nil.
func (b *OrchestratorBuilder) GetAgentDescriptors(dirs []string) []agents.AgentDescriptor {
	scanDirs := dedupeSkillDirs(dirs)
	if len(scanDirs) == 0 {
		return nil
	}
	if c := b.CapabilityCatalog(); c != nil {
		return c.AgentDescriptors(scanDirs)
	}
	am := agents.NewAgentManager(scanDirs, b.log())
	if err := am.Scan(); err != nil {
		b.log().Warn("GetAgentDescriptors scan failed", "error", err, "dirs", scanDirs)
	}
	return am.List()
}

// ResolveSkillResourcePath resolves a read_skill_resource (skill, path) call to the
// absolute file path the tool actually read — same discovery order as a session's
// SkillManager (SkillDirsForWorkspace: project-local first, first occurrence
// wins), same skills.SafeResolvePath traversal guard. Used by the frontend RPC
// so a tool-call card can open the resource in the viewer; errors fall back to
// rendering the path as plain text. workspacePath is the active project's
// workspace ("" in CHAT mode: the shared base dirs alone).
func (b *OrchestratorBuilder) ResolveSkillResourcePath(workspacePath, skillName, relPath string) (string, error) {
	if skillName == "" {
		return "", errors.New("skill name is required")
	}
	if relPath == "" {
		return "", errors.New("resource path is required")
	}

	// The caller resolves workspacePath to the project checkout
	// (activeProjectPath), so it serves as the operator-DSL root too.
	dirs := b.skillDirsForWorkspace(workspacePath, workspacePath, b.log())
	if len(dirs) == 0 {
		return "", errors.New("no skill directories configured")
	}

	sm := b.skillManagerFor(dirs, b.log())

	skillDir, ok := sm.SkillPath(skillName)
	if !ok {
		return "", fmt.Errorf("skill %q not found", skillName)
	}

	// context.TODO(): no session case-sensitivity flag exists on this path — IsWithinRoot
	// falls back to the case-sensitive check, the same behavior SafeResolvePath's
	// documented nil-ctx fallback gives.
	return skills.SafeResolvePath(context.TODO(), skillDir, relPath)
}

// skillManagerFor is the one skill-discovery funnel: the catalog's shared
// read-only manager for dirs when one is wired, a fresh scan otherwise.
// agentManagerFor mirrors it. The catalog logs scan diagnostics on its own
// logger; the per-session logger only reaches the legacy path. With a catalog
// the returned manager is shared by every session over the set and MUST NOT
// be Scan()ed (ADR-168) — the catalog owns its lifecycle.
func (b *OrchestratorBuilder) skillManagerFor(dirs []string, logger *slog.Logger) *skills.SkillManager {
	if c := b.CapabilityCatalog(); c != nil {
		return c.SkillManager(dirs)
	}
	sm := skills.NewSkillManager(dirs, logger)
	if err := sm.Scan(); err != nil {
		b.warnScan(logger, "skill scan failed", err, dirs)
	}
	return sm
}

func (b *OrchestratorBuilder) agentManagerFor(dirs []string, logger *slog.Logger) *agents.AgentManager {
	if c := b.CapabilityCatalog(); c != nil {
		return c.AgentManager(dirs)
	}
	am := agents.NewAgentManager(dirs, logger)
	if err := am.Scan(); err != nil {
		b.warnScan(logger, "agent scan failed", err, dirs)
	}
	return am
}

func (b *OrchestratorBuilder) warnScan(logger *slog.Logger, msg string, err error, dirs []string) {
	if logger != nil {
		logger.Warn(msg, "error", err, "dirs", dirs)
		return
	}
	b.log().Warn(msg, "error", err, "dirs", dirs)
}

// buildSessionSkillManager returns the session's SkillManager over the
// session's full discovery set — the project's .agents/skills, the detected SDD
// framework's skill directories (e.g. .claude/skills) and the shared base dirs
// (SkillDirsForWorkspace), so a skill installed outside .agents/skills is
// activatable by name. With a catalog the manager is the set's shared
// read-only instance (ADR-168); scan errors log and never abort startup.
func (b *OrchestratorBuilder) buildSessionSkillManager(workspacePath, sddCheckoutPath string, logger *slog.Logger) *skills.SkillManager {
	dirs := b.skillDirsForWorkspace(workspacePath, sddCheckoutPath, logger)
	if len(dirs) == 0 {
		return nil
	}
	return b.skillManagerFor(dirs, logger)
}

// buildSessionAgentManager returns the session's AgentManager over
// AgentDirsForWorkspace (.agents/agents prepended); mirrors
// buildSessionSkillManager.
func (b *OrchestratorBuilder) buildSessionAgentManager(workspacePath string, logger *slog.Logger) *agents.AgentManager {
	dirs := b.AgentDirsForWorkspace(workspacePath)
	if len(dirs) == 0 {
		return nil
	}
	return b.agentManagerFor(dirs, logger)
}

// activeSkillPathResolver resolves a skill name to its directory via the ActiveSkills
// request-context set: only skills the router activated on the current request are
// addressable.
func activeSkillPathResolver(ctx context.Context, skillName string) (string, bool) {
	as := ActiveSkillsFromContext(ctx)
	if as == nil {
		return "", false
	}
	for _, s := range as.Skills {
		if s != nil && s.Metadata.Name == skillName {
			return s.DirPath, true
		}
	}
	return "", false
}

// Internal helpers.

// modelOverridesFromConfig derives the tier-1 model-metadata override map; buildRouter
// and UpdateModelOverrides both derive through this one helper so the two writers cannot
// drift. Entries are seeded PARTIAL (unset = inherit; catalog values here would shadow
// the lazy probe), then pass through remapLocalGoogleProtocols and
// applyProviderOutputReserves (specs/domains/llm-providers.md).
func modelOverridesFromConfig(cfg *BuilderConfig) map[string]llm.ModelMetadata {
	overrides := make(map[string]llm.ModelMetadata)
	for name, override := range cfg.LLM.Models {
		entry := llm.ModelMetadata{
			ContextWindow: override.ContextWindow,
			OutputLimit:   override.OutputLimit,
			TokenizerType: override.TokenizerType,
			Family:        override.Family,
			Protocol:      llm.APIProtocol(override.Protocol),
			Capabilities:  override.Capabilities,
		}
		overrides[name] = entry
	}

	remapLocalGoogleProtocols(overrides, cfg.LLM.ProviderConfigs, cfg.ExpandEnvVars)
	applyProviderOutputReserves(overrides, cfg.LLM.ProviderConfigs)
	return overrides
}

// compositeSessionModel prefixes a provider-echoed model name with the
// session's active provider so session_tokens.model and the emitter's cached
// last-model carry the full "provider/model" selector the frontend's badge
// comparison needs (ADR-123 §7: a cross-provider pin sharing the session's
// bare model name must stay visible). The router's ACTIVE composite wins
// when it shares the echoed bare name: ProviderForModel is a first-match
// scan over every configured provider, so when two providers list the same
// bare name and the session switched to the second (composite SetModel),
// recomposing from the scan would attribute the report to the wrong
// provider — the badge would show a provider the session is not on and the
// ADR-123 §7 pin-vs-session comparison would silently pass exactly on the
// case it was introduced for. Ids that already contain "/"
// (OpenRouter-style echoed names) and models neither the active composite
// nor any provider lists pass through unchanged; the badge falls back to
// bare-name comparison for them.
func compositeSessionModel(llmRouter *llm.Router, model string) string {
	if llmRouter == nil || model == "" || strings.Contains(model, "/") {
		return model
	}
	// Usage reports echo bare names; the active composite is the
	// session-side attribution of record (SetModel/SetLastModel wrote it),
	// so it outranks the first-match scan.
	if active := llmRouter.ActiveModel(); active != "" && llm.BareModel(active) == model {
		return active
	}
	if provider, ok := llmRouter.ProviderForModel(model); ok && provider != "" {
		return provider + "/" + model
	}
	return model
}

// modelOverrideValidator closes over the router's read-only provider-for-model
// lookup (specs/domains/orchestration/delegation.md): a delegation's model
// override — an explicit task-level `model` (ADR-123) or a Subagent Profile's
// `model:` pin — MUST be a full composite "provider/model" identifier — bare
// names are rejected outright (ADR-122 mandatory-composite rule) — and must
// name a provider the router actually configured. Checked at delegate
// validation and again defensively at launch (mirrors the agent-name
// double-check), so a doomed subagent never starts and the error names the
// source ("profile <name>" / "task <id>"), the model, and the rule/providers.
// A composite with an EMPTY bare part ("provider/") is rejected for the same
// reason: NewModelProviderOverrideCaller would pin only the provider and let
// req.Model silently inherit the session's active model. The bare part may
// itself contain "/" (HF-style ids): ids split on the FIRST "/" only, so
// "local-llm/qwen/qwen3-coder-30b" names model "qwen/qwen3-coder-30b" at
// provider "local-llm". A nil router yields a nil validator (no pre-launch
// validation; the router's per-request provider miss remains the backstop).
func modelOverrideValidator(llmRouter *llm.Router) tools.ModelOverrideValidator {
	if llmRouter == nil {
		return nil
	}
	return func(source, model string) error {
		provider, bare, composite := llm.ParseCompositeModelID(model)
		if !composite {
			return fmt.Errorf(
				"%s: model override %q must be a full \"provider/model\" identifier — bare model names are not accepted (the model name itself may contain \"/\": the id splits on the first \"/\" only)",
				source, model)
		}
		if bare == "" {
			return fmt.Errorf(
				"%s: model override %q has an empty bare model — a composite id is \"provider/model\" and the part after \"/\" must name a model",
				source, model)
		}
		if _, ok := llmRouter.ProviderForModel(model); ok {
			return nil
		}
		return fmt.Errorf(
			"%s: model override %q names unknown provider %q — known providers: %s",
			source, model, provider, strings.Join(llmRouter.KnownProviders(), ", "))
	}
}

// buildRouter creates a fresh LLM Router + ModelRegistry from config;
// budgetTable is the session-scoped adaptive-budget sample table (ADR-071) —
// nil (builder-level routers) installs no budget transport on any entry.
func (b *OrchestratorBuilder) buildRouter(ctx context.Context, cfg *BuilderConfig, budgetTable *llmbudget.BudgetTable) (*llm.Router, *llm.ModelRegistry, error) {
	// Snapshot proxyClient under lock to avoid data races with RebuildProxy.
	b.mu.RLock()
	proxyClient := b.proxyClient
	b.mu.RUnlock()

	// Only config.yaml-derived user overrides are seeded at construction (tier 1);
	// local-server discovery is lazy, written via SetRuntimeMetadata above the catalog
	// so the observed runtime window wins over the spec but not over config
	// (specs/domains/llm-providers.md).
	overrides := modelOverridesFromConfig(cfg)

	modelRegistry := llm.NewModelRegistry(overrides)
	if proxyClient != nil {
		modelRegistry.SetHTTPClient(proxyClient)
	}

	// Dedicated HTTP client for LLM inference: without the finite timeout the SDK falls
	// back to http.DefaultClient (NO timeout) and a stalled upstream hangs the session.
	llmClient := buildLLMHTTPClient(proxyClient, cfg.Timeouts.LLMRequestTimeout)
	initialBackoff, err := time.ParseDuration(cfg.LLM.Retry.InitialBackoff)
	if err != nil && cfg.LLM.Retry.InitialBackoff != "" {
		b.log().Warn("invalid initial_backoff, using default", "value", cfg.LLM.Retry.InitialBackoff, "error", err)
	}
	maxBackoff, err := time.ParseDuration(cfg.LLM.Retry.MaxBackoff)
	if err != nil && cfg.LLM.Retry.MaxBackoff != "" {
		b.log().Warn("invalid max_backoff, using default", "value", cfg.LLM.Retry.MaxBackoff, "error", err)
	}

	// Build provider entries in a deterministic order (matching backend/config
	// allProviderEntries) so the first provider is predictable.
	subscription := b.subscriptionAuthSeam(cfg)
	// Adaptive request budget (specs/decisions/071-adaptive-llm-request-budgets.md):
	// budget RoundTripper on top of the TLS pin.
	budget := budgetWiringFromConfig(cfg, budgetTable)
	providers := make([]llm.ProviderEntry, 0, len(cfg.LLM.ProviderConfigs))
	// Per-provider proxy cache (ADR-180): rebuilt from this cfg so the cache
	// always mirrors the posture the entries below are built with; lookup
	// per provider resolves the own-proxy client (nil = global posture).
	b.rebuildProviderProxyClients(cfg)
	goSessionID := openCodeGoSessionFromContext(ctx)
	makeEntry := func(name string, pc BuilderProviderConfig) llm.ProviderEntry {
		ownClient := b.providerProxyClientFor(name, pc.ProxyURL, cfg, b.log())
		entry := providerEntryFromConfig(name, pc, llmClient, ownClient, cfg.Timeouts.LLMRequestTimeout, budget, subscription, cfg.ExpandEnvVars, b.log(), b)
		configureOpenCodeGoEntry(&entry, llmClient, pc.SubscriptionAuth, goSessionID)
		return entry
	}
	providerOrder := []string{"anthropic", chatGPTProviderName, "kimi"}
	for _, name := range providerOrder {
		pc, ok := cfg.LLM.ProviderConfigs[name]
		if !ok || len(pc.Models) == 0 {
			continue
		}
		providers = append(providers, makeEntry(name, pc))
	}
	// Also include any providers not in the standard order (e.g. future additions).
	// Collect unknown names and iterate in sorted order for determinism.
	var unknown []string
	for name, pc := range cfg.LLM.ProviderConfigs {
		if len(pc.Models) == 0 || slices.Contains(providerOrder, name) {
			continue
		}
		unknown = append(unknown, name)
	}
	sort.Strings(unknown)
	for _, name := range unknown {
		pc := cfg.LLM.ProviderConfigs[name]
		providers = append(providers, makeEntry(name, pc))
	}

	if err := ValidateOpenCodeGoModelIDs(providers, slices.Sorted(maps.Keys(overrides))); err != nil {
		return nil, nil, err
	}
	providers = b.attachProviderKeyFollowers(providers, overrides)

	// Model Profiles context-management override: keeps the router's token
	// budget in sync with the executor tightening applied in Build.
	exec := applyContextManagement(cfg.Executor, cfg.ModelProfiles)

	routerCfg := llm.RouterConfig{
		Providers:           providers,
		MaxRetries:          cfg.LLM.Retry.MaxRetries,
		InitialBackoff:      initialBackoff,
		MaxBackoff:          maxBackoff,
		SafetyMarginPercent: exec.Compaction.SafetyMarginPercent,
		OutputTokenReserve:  exec.OutputTokenReserve,
		HTTPClient:          llmClient,
		Logger:              b.logger,
		SamplingFunc:        resolveSamplingFunc(cfg.ModelProfiles),
	}
	llmRouter, err := llm.NewRouter(ctx, routerCfg, modelRegistry)
	if err != nil {
		return nil, nil, err
	}

	// Initialize the router to the default model.
	if cfg.LLM.DefaultModel != "" {
		if err := llmRouter.SetModel(ctx, cfg.LLM.DefaultModel); err != nil {
			return nil, nil, fmt.Errorf("default model %q: %w", cfg.LLM.DefaultModel, err)
		}
	}

	return llmRouter, modelRegistry, nil
}

func configureOpenCodeGoEntry(entry *llm.ProviderEntry, sharedClient *http.Client, subscriptionAuth bool, sessionID string) {
	if entry.ProviderType != "openai" || subscriptionAuth || !isOpenCodeGoBaseURL(entry.BaseURL) {
		return
	}
	client := entry.HTTPClient
	if client == nil {
		client = sharedClient
	}
	entry.HTTPClient = openCodeGoClient(client, sessionID)
}

// applyProviderOutputReserves seeds ModelMetadata.OutputLimit for every model served by
// a provider that sets output_token_reserve (specs/domains/llm-providers.md). An
// explicit per-model output_limit is never clobbered; unset/negative values are ignored;
// same model from two providers → lexicographically first wins (sorted). Idempotent.
func applyProviderOutputReserves(
	overrides map[string]llm.ModelMetadata,
	providerConfigs map[string]BuilderProviderConfig,
) {
	names := make([]string, 0, len(providerConfigs))
	for name := range providerConfigs {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		pc := providerConfigs[name]
		if pc.OutputTokenReserve <= 0 {
			continue
		}
		for _, model := range pc.Models {
			if model == "" {
				continue
			}
			entry, ok := overrides[model]
			if ok && entry.OutputLimit > 0 {
				continue // explicit per-model override (or an earlier provider) wins
			}
			entry.OutputLimit = pc.OutputTokenReserve
			overrides[model] = entry
		}
	}
}

// remapLocalGoogleProtocols rewrites the Google protocol to chat_completions for
// Google-named checkpoints on an OpenAI-compatible server, which cannot answer
// :generateContent (misleading 200 OK + empty body). PROTOCOL-ONLY override: zero
// scalars inherit from lower tiers; an explicit user protocol is never clobbered.
// See specs/domains/llm-providers.md (Local Google Protocol Remap).
func remapLocalGoogleProtocols(
	overrides map[string]llm.ModelMetadata,
	providerConfigs map[string]BuilderProviderConfig,
	expandEnv func(string) string,
) {
	for _, pc := range providerConfigs {
		if pc.ProviderType != "openai" {
			continue
		}
		for _, model := range pc.Models {
			// Respect an explicit user protocol override — never clobber.
			existing, hasEntry := overrides[model]
			if hasEntry && existing.Protocol != "" {
				continue
			}
			base, _ := llm.ResolveBuiltInModel(model)
			if base.Protocol != llm.ProtocolGoogle {
				continue
			}
			if hasEntry {
				// Partial user entry: pin the protocol, backfill Capabilities
				// only when unset, so the user's tier-1 fields survive.
				existing.Protocol = llm.ProtocolChatCompletions
				if existing.Capabilities == nil {
					existing.Capabilities = base.Capabilities
				}
				overrides[model] = existing
				continue
			}
			// Unset scalars inherit from lower tiers (rationale on the doc).
			overrides[model] = llm.ModelMetadata{
				Protocol:     llm.ProtocolChatCompletions,
				Capabilities: base.Capabilities,
			}
		}
	}
}

// buildLocalModelProbe returns a LocalModelProbe that locates the model's OpenAI-compatible
// provider and fires an async metadata probe into the per-session registry via
// SetRuntimeMetadata — ONLY the target model's record, even when the fetched
// listing carries other models (they are parsed for the target-skip check but
// never written; the settings Fetch Models surface is the full-listing
// metadata consumer); endpoint order in probeSelfHostedMetadata
// (specs/domains/llm-providers.md). Runs detached so it never blocks session
// creation; onWindow fires on the same goroutine for mid-task display refresh,
// scoped to the target model; tests override asyncRunner.
func (b *OrchestratorBuilder) buildLocalModelProbe(cfg *BuilderConfig, registry *llm.ModelRegistry, onWindow func(model string, window int)) LocalModelProbe {
	// Snapshot the proxy client once so the closure never touches b.mu.
	b.mu.RLock()
	proxyClient := b.proxyClient
	b.mu.RUnlock()
	log := b.log()
	expand := cfg.ExpandEnvVars
	goRun := b.asyncRunner()
	// Same rationale as fetchProviderModels: rebuilt from the same config
	// snapshot the probe reads its providers from.
	bypass := proxy.NewBypassMatcher(cfg.Proxy.BypassList)

	return func(model string) {
		if model == "" || registry == nil {
			return
		}
		providerName, pc, baseURL, ok := lookupOpenAIProviderBaseURL(cfg, model, expand)
		if !ok || isOpenCodeGoBaseURL(baseURL) {
			return
		}
		// Per-provider TLS pin enforced on the effective dial path (ADR-180):
		// the provider's own proxy wins strictly, else the global posture
		// with the pin applied to the tunneled handshake too. Resolved here
		// on the caller's goroutine (one brief RLock) so the detached probe
		// receives a ready client.
		ownClient := b.providerProxyClientFor(providerName, pc.ProxyURL, cfg, log)
		probeClient := dialClientForTarget(proxyClient, ownClient, bypass, baseURL, pc.TLSFingerprint, log)
		goRun(func() {
			metadata, err := probeSelfHostedMetadata(context.Background(), baseURL, expand(pc.APIKey), model, probeClient, log)
			if err != nil {
				log.Warn("lazy model probe failed", "model", model, "base_url", baseURL, "error", err)
			}
			// Tier 1.5: above the catalog (which would permanently shadow the
			// observed runtime window), below a config override
			// (specs/domains/llm-providers.md). Only the target model's
			// record is written: a probe of one model must never write (and
			// possibly clobber, SetRuntimeMetadata replaces wholesale) the
			// records of other models the listing happens to carry — an
			// id shared across endpoints or an earlier probe of another
			// model would silently drift the session's token budgets.
			//
			// OutputLimit mirrors the tier-5 fallback (32768), clamped to
			// window/4, only when the source declared none — a declared
			// limit strictly below the window wins as-is; the aggregator
			// detector normalizes a contradictory (output >= context) or
			// non-positive output to undeclared at the source, so listing
			// data cannot drive EffectiveMax zero-or-negative and disable
			// compaction.
			// TokenizerType/Family stay empty: a synthetic value would shadow
			// what the lower tiers carry.
			target, ok := metadata[strings.ToLower(model)]
			if !ok {
				return
			}
			if target.OutputLimit <= 0 && target.ContextWindow > 0 {
				target.OutputLimit = min(32768, target.ContextWindow/4)
			}
			registry.SetRuntimeMetadata(model, target)
			log.Debug("lazy model probe populated model metadata",
				"model", model, "context_window", target.ContextWindow)
			if target.ContextWindow > 0 && onWindow != nil {
				onWindow(model, target.ContextWindow)
			}
		})
	}
}

// lookupOpenAIProviderBaseURL finds the OpenAI-compatible provider serving `model`;
// false only when none serves it; names the provider, hands back its config
// (raw values — the caller expands what it needs, including proxy_url,
// ADR-180 — the caller resolves the effective dial client) and the expanded
// base_url. Host locality is deliberately NOT
// filtered — a public self-hosted server is probed like a local one.
//
// Subscription-auth (oauth) entries are EXCLUDED: probing them would stamp the retained
// static API key onto the vendor's keyless probe paths, leaking a key the operator
// believed unused. See specs/domains/llm-providers.md (Context Window Resolution).
func lookupOpenAIProviderBaseURL(cfg *BuilderConfig, model string, expand func(string) string) (providerName string, pc BuilderProviderConfig, expandedBaseURL string, ok bool) {
	for name, c := range cfg.LLM.ProviderConfigs {
		if c.ProviderType != "openai" {
			continue
		}
		if c.SubscriptionAuth {
			continue
		}
		enabled := false
		for _, m := range c.Models {
			if m == model {
				enabled = true
				break
			}
		}
		if !enabled {
			continue
		}
		raw := expand(c.BaseURL)
		if raw == "" {
			continue
		}
		return name, c, raw, true
	}
	return "", BuilderProviderConfig{}, "", false
}

// buildLLMHTTPClient creates an *http.Client dedicated to LLM inference; it
// always sets a finite Timeout. When proxyClient is non-nil, its transport
// (proxy, TLS, dialer settings) is reused with the LLM-specific timeout.
func buildLLMHTTPClient(proxyClient *http.Client, timeoutSec int) *http.Client {
	timeout := time.Duration(timeoutSec) * time.Second
	if timeout <= 0 {
		timeout = 10 * time.Minute
	}
	client := &http.Client{Timeout: timeout}
	if proxyClient != nil && proxyClient.Transport != nil {
		client.Transport = proxyClient.Transport
	}
	return client
}

// providerProxyEntry pairs a per-provider proxy client (ADR-180) with the
// expanded proxy URL it was built from, so draft-driven dial paths can tell
// a stale cached posture from the cfg's current one.
type providerProxyEntry struct {
	url    string
	client *http.Client
}

// providerProxyConfig compiles one per-provider proxy.Config (ADR-180): the
// provider's expanded URL, the global TLSCertDir CA set, and NOTHING else —
// no bypass list (a provider proxy_url is a strict route: every dial of this
// provider goes through it) and no env export. Disabled-shaped inputs never
// reach here (callers skip empty URLs first).
func providerProxyConfig(expandedURL string, cfg *BuilderConfig) proxy.Config {
	return proxy.Config{
		Enabled:    true,
		URL:        expandedURL,
		TLSCertDir: cfg.Proxy.TLSCertDir,
	}
}

// rebuildProviderProxyClients rebuilds the per-provider proxy-client cache
// from cfg — the pattern of b.proxyClient (built in Build/RebuildProxy,
// replaced read-only-whole-map under b.mu). A provider whose URL fails to
// build gets a REFUSING client (ADR-180, fail-closed): its dials fail with
// the build reason at the next dial instead of silently riding the global
// posture — "a mis-typed proxy_url takes its provider down at the next
// dial". Validation already fail-closes malformed proxy_url values at the
// config boundary, so this guards the runtime-drift shapes BuildClient can
// still fail on (an unreadable tls_cert_dir, env expansion drift).
func (b *OrchestratorBuilder) rebuildProviderProxyClients(cfg *BuilderConfig) {
	timeout := time.Duration(cfg.Timeouts.WebFetchProxyTimeout) * time.Second
	clients := make(map[string]providerProxyEntry)
	for name, pc := range cfg.LLM.ProviderConfigs {
		expanded := cfg.ExpandEnvVars(pc.ProxyURL)
		if expanded == "" {
			continue
		}
		client, err := proxy.BuildClient(providerProxyConfig(expanded, cfg), timeout, b.logger)
		if err != nil || client == nil {
			if err == nil {
				// BuildClient yields (nil, nil) only for a disabled or empty
				// posture; providerProxyConfig pins both, so treat the shape
				// as an invariant break rather than guessing a fallback.
				err = errors.New("proxy.BuildClient returned no client for a non-empty provider proxy_url")
			}
			b.log().Warn("failed to build the per-provider proxy client; the provider's dials refuse until the posture builds again",
				"provider", name, "error", err)
			clients[name] = providerProxyEntry{url: expanded, client: MisconfiguredProxyClient(err, timeout)}
			continue
		}
		clients[name] = providerProxyEntry{url: expanded, client: client}
	}
	b.mu.Lock()
	b.providerProxyClients = clients
	b.mu.Unlock()
}

// providerProxyClientFor resolves the per-provider proxy client for one
// dial path: the cached client while it was built from the same expanded URL
// the cfg still carries (the live router posture), else a one-off client
// from the cfg value — an unsaved draft or an edited proxy_url dials what
// the form says, not the last persisted spelling. Empty URL yields nil (the
// caller keeps its global posture); a build failure yields a REFUSING
// client (ADR-180 fail-closed) — the provider's dials fail with the build
// reason instead of silently riding the global posture.
func (b *OrchestratorBuilder) providerProxyClientFor(name, rawURL string, cfg *BuilderConfig, logger *slog.Logger) *http.Client {
	expanded := cfg.ExpandEnvVars(rawURL)
	if expanded == "" {
		return nil
	}
	b.mu.RLock()
	entry, ok := b.providerProxyClients[name]
	b.mu.RUnlock()
	if ok && entry.url == expanded {
		return entry.client
	}
	client, err := proxy.BuildClient(providerProxyConfig(expanded, cfg),
		time.Duration(cfg.Timeouts.WebFetchProxyTimeout)*time.Second, logger)
	if err != nil || client == nil {
		if err == nil {
			err = errors.New("proxy.BuildClient returned no client for a non-empty provider proxy_url")
		}
		if logger != nil {
			logger.Warn("failed to build one-off per-provider proxy client; the provider's dials refuse until the posture builds again",
				"provider", name, "error", err)
		}
		return MisconfiguredProxyClient(err, time.Duration(cfg.Timeouts.WebFetchProxyTimeout)*time.Second)
	}
	return client
}

// dialClientForTarget resolves one non-router dial client for a provider
// endpoint — the Fetch Models legs and the lazy context-window probe: the
// provider's own proxy wins strictly (no bypass list, ADR-180), else the
// global proxy posture applies. The pin is enforced on the EFFECTIVE dial
// path: through either proxy it matches the SPKI the CONNECT-tunnel
// handshake presents (ADR-180 partial supersession of ADR-054 §2), on a
// direct or bypassed dial it matches the endpoint as before.
func dialClientForTarget(globalClient, ownClient *http.Client, bypass proxy.BypassMatcher, targetURL, pin string, logger *slog.Logger) *http.Client {
	if ownClient != nil {
		return llmtls.Client(ownClient, pin, logger)
	}
	policy := dialPolicy(globalClient, bypass, targetURL)
	if policy.HostThroughProxy() {
		// llmtls.Client returns the proxy client verbatim when no pin is set.
		return llmtls.Client(globalClient, pin, logger)
	}
	return llmtls.DirectDialClient(globalClient, policy, pin, logger)
}

// llmBudgetWiring carries the adaptive per-model LLM request budget
// (specs/decisions/071-adaptive-llm-request-budgets.md) into
// providerEntryFromConfig; the zero value is the disabled posture.
type llmBudgetWiring struct {
	enabled bool
	// table is the session-scoped sample store shared by every entry
	// transport of one session; non-nil exactly when enabled.
	table *llmbudget.BudgetTable
	// global is timeouts.llmRequestTimeout: a positive value under the
	// kill-switch is a fixed, never-escalated override; 0 = "no opinion".
	global time.Duration
	// overrides are the raw llm.models entries, consulted per wire-extracted
	// model name for request_timeout and the output_limit reserve.
	overrides map[string]BuilderModelOverride
}

// budgetWiringFromConfig derives the wiring for one router build; a nil
// budgetTable (builder-level router) always disables the transport — those
// routers own their ctx deadlines (specs/domains/llm-providers.md).
func budgetWiringFromConfig(cfg *BuilderConfig, budgetTable *llmbudget.BudgetTable) llmBudgetWiring {
	if !cfg.Timeouts.AdaptiveBudgetEnabled || budgetTable == nil {
		return llmBudgetWiring{}
	}
	var global time.Duration
	if cfg.Timeouts.LLMRequestTimeout > 0 {
		global = time.Duration(cfg.Timeouts.LLMRequestTimeout) * time.Second
	}
	return llmBudgetWiring{
		enabled:   true,
		table:     budgetTable,
		global:    global,
		overrides: cfg.LLM.Models,
	}
}

// overridesFor resolves the per-model operator opinions for one wire-extracted model
// name: llm.models request_timeout as the fixed deadline, output_limit as the
// out-reserve ceiling. Unknown model → zero values ("no opinion").
func (w llmBudgetWiring) overridesFor(model string) llmbudget.ModelOverrides {
	ov, ok := w.overrides[model]
	if !ok {
		return llmbudget.ModelOverrides{}
	}
	mo := llmbudget.ModelOverrides{}
	if ov.RequestTimeout > 0 {
		mo.RequestTimeout = time.Duration(ov.RequestTimeout) * time.Second
	}
	if ov.OutputLimit > 0 {
		mo.OutputLimit = ov.OutputLimit
	}
	return mo
}

// budgetIngestCaller feeds the session-scoped adaptive-budget table with one sample per
// successful call, keyed by the model actually served. It sits BETWEEN the TrackingCaller
// and the router so the sample's duration is the winning provider attempt, not the
// retrying router call (specs/domains/llm-providers.md); no recorder → its own wall-clock.
type budgetIngestCaller struct {
	inner llm.Caller
	table *llmbudget.BudgetTable
	// now is the fallback time source (used only when the inner call carries no
	// transport attempt recorder). Nil — the production value — reads the wall
	// clock; a test pins a stepping clock so a "duration > 0" assertion needs
	// no sleep.
	now func() time.Time
}

// clock returns the caller's fallback time source: the injected seam when set,
// the wall clock otherwise.
func (c *budgetIngestCaller) clock() func() time.Time {
	if c.now != nil {
		return c.now
	}
	return time.Now
}

// Call delegates to the inner caller and, on success, ingests one timed
// sample (Ingest ignores an empty model or non-positive duration); failures
// record nothing, matching the successful-calls-only feed contract.
func (c *budgetIngestCaller) Call(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	rec := llmbudget.NewAttemptRecorder()
	now := c.clock()
	start := now()
	resp, err := c.inner.Call(llmbudget.WithAttemptRecorder(ctx, rec), req)
	if err != nil {
		return nil, err
	}
	d, ok := rec.Duration()
	if !ok {
		d = now().Sub(start)
	}
	c.table.Ingest(resp.Model, resp.Usage.InputTokens, resp.Usage.OutputTokens, d)
	return resp, nil
}

// budgetWire selects the model-extraction strategy for one provider entry: the URL wire
// is chosen only when EVERY enabled model carries an explicit "google" protocol override
// — a mixed provider keeps the JSON wire and its google-wire requests degrade to the
// provider-level budget key (specs/domains/llm-providers.md).
func budgetWire(pc BuilderProviderConfig, overrides map[string]BuilderModelOverride) llmbudget.WireFormat {
	if len(pc.Models) == 0 {
		return llmbudget.WireJSONModel
	}
	for _, model := range pc.Models {
		if ov, ok := overrides[model]; !ok || ov.Protocol != string(llm.ProtocolGoogle) {
			return llmbudget.WireJSONModel
		}
	}
	return llmbudget.WireURLModel
}

// attachBudgetClient wraps one entry's dial client with the adaptive budget RoundTripper
// — on TOP of the TLS pin (specs/decisions/071-adaptive-llm-request-budgets.md).
// Kill-switch off → untouched; enabled → an EXPLICIT client cloned from the pin path or
// the shared client (a plain nil would fall back to a transport-less
// RouterConfig.HTTPClient), with Client.Timeout = 0 — the transport's always-arm is the
// only cap.
func (w llmBudgetWiring) attachBudgetClient(
	client, sharedClient *http.Client,
	name, baseURL, timeoutClass string,
	wire llmbudget.WireFormat,
	logger *slog.Logger,
) *http.Client {
	if !w.enabled {
		return client
	}
	base := client
	if base == nil {
		base = sharedClient
	}
	if base == nil {
		// Defensive: no client to derive from (no pin, nil shared). Leave the
		// entry on the router-level fallback — the pre-adaptive posture.
		return client
	}
	class := llmbudget.Classify(baseURL, timeoutClass)
	clone := *base
	clone.Timeout = 0
	clone.Transport = llmbudget.NewTransport(base.Transport, llmbudget.TransportOptions{
		Table:                w.table,
		Class:                class,
		Wire:                 wire,
		ProviderName:         name,
		Overrides:            w.overridesFor,
		GlobalRequestTimeout: w.global,
		AdaptiveEnabled:      true,
		Logger:               logger,
	})
	return &clone
}

// providerEntryFromConfig builds one llm.ProviderEntry from a provider's BuilderConfig
// slice. Client resolution (ADR-180): a provider with its own proxy_url gets a
// guaranteed non-nil floor client carrying the global TLSCertDir CA set, the own
// proxy routing (strict — no bypass list) and the long LLM request timeout; the
// router-level fallback would silently dial the GLOBAL proxy, so it is never
// relied on here. Without an own proxy the load-bearing nil stays when no pin is
// set (the SDK falls back to RouterConfig.HTTPClient — the global proxy transport
// and the LLM timeout). The TLS pin is enforced on the EFFECTIVE dial path:
// through either proxy the pinned transport keeps the proxy routing, so the pin
// matches the SPKI the CONNECT-tunnel handshake presents — a partial supersession
// of ADR-054 §2, where a proxied connection left the pin inert. The budget
// transport attaches on top of the pin (order pin → budget preserved).
// Subscription auth resolves through the subscription seam
// (specs/domains/llm-providers.md).
func providerEntryFromConfig(
	name string,
	pc BuilderProviderConfig,
	sharedClient *http.Client,
	ownProxyClient *http.Client,
	llmTimeoutSec int,
	budget llmBudgetWiring,
	subscription BuilderSubscriptionAuthConfig,
	expand func(string) string,
	logger *slog.Logger,
	builder *OrchestratorBuilder,
) llm.ProviderEntry {
	resolvedBase := expand(pc.BaseURL)
	var client *http.Client
	if ownProxyClient != nil {
		// Own-proxy floor: the own proxy transport (proxy.BuildClient shape)
		// under the LLM request timeout — never the short webFetch proxy
		// timeout; a set pin rides the tunneled handshake. llmtls.Client
		// returns the floor itself when no effective pin is set.
		client = llmtls.Client(buildLLMHTTPClient(ownProxyClient, llmTimeoutSec), pc.TLSFingerprint, logger)
	} else {
		client = llmtls.Client(sharedClient, pc.TLSFingerprint, logger)
		if client == sharedClient {
			// No effective pin: keep the load-bearing nil — the router-level
			// fallback is the very same shared client (proxy transport, LLM
			// timeout), and a nil entry stays legible as "router fallback".
			client = nil
		}
	}
	// Wire from the same explicit protocol overrides the registry sees; class
	// from the operator override and the resolved loopback shape of base_url.
	client = budget.attachBudgetClient(client, sharedClient, name, resolvedBase,
		pc.TimeoutClass, budgetWire(pc, budget.overrides), logger)
	tokenSource, requireStreaming := subscriptionAuthEntry(name, pc, subscription, builder)
	return llm.ProviderEntry{
		Name:         name,
		ProviderType: pc.ProviderType,
		APIKey:       expand(pc.APIKey),
		BaseURL:      resolvedBase,
		Models:       pc.Models,
		HTTPClient:   client,
		// Subscription auth: the token source's per-request credentials override the
		// static APIKey, so a lingering config key can never act as a silent fallback.
		// RequireStreaming marks streaming-only entries.
		TokenSource:      tokenSource,
		RequireStreaming: requireStreaming,
	}
}

// subscriptionAuthEntry resolves one entry's auth shape from the marker and the
// seam. RequireStreaming is a ChatGPT Codex protocol constraint, not a generic
// OAuth constraint: Kimi retains the ordinary OpenAI streaming choice.
func subscriptionAuthEntry(name string, pc BuilderProviderConfig, seam BuilderSubscriptionAuthConfig, b *OrchestratorBuilder) (llm.TokenSource, bool) {
	if !pc.SubscriptionAuth {
		return nil, false
	}
	return &dynamicSubscriptionSource{
		builder: b, providerName: name, seam: seam, builderDefault: seam.followBuilderDefault,
	}, name == chatGPTProviderName
}

// errSignInRequired is retained as ChatGPT's signed-out sentinel for callers
// that match it with errors.Is.
var errSignInRequired = errors.New(
	"the chatgpt provider is set to ChatGPT subscription auth (llm.chatgpt.auth.mode: \"oauth\") " +
		"but no account is signed in — sign in with ChatGPT to send requests through it",
)

func subscriptionSignInRequired(providerName string) error {
	if providerName == chatGPTProviderName {
		return errSignInRequired
	}
	displayName := providerName
	if providerName == "kimi" {
		displayName = "Kimi"
	}
	return fmt.Errorf("the %s provider is set to subscription auth (llm.%s.auth.mode: \"oauth\") but no account is signed in — sign in with %s to send requests through it", providerName, providerName, displayName)
}

// dynamicSubscriptionSource follows builder defaults only for a default seam;
// an explicit per-build seam remains an isolated snapshot.
type dynamicSubscriptionSource struct {
	builder        *OrchestratorBuilder
	providerName   string
	seam           BuilderSubscriptionAuthConfig
	builderDefault bool
}

func (d *dynamicSubscriptionSource) Token(ctx context.Context) (llm.BearerToken, error) {
	seam := d.seam
	if d.builderDefault && d.builder != nil {
		seam = d.builder.builderSubscriptionSeam()
	}
	if source := seam.source(d.providerName); source != nil {
		return source.Token(ctx)
	}
	return llm.BearerToken{}, subscriptionSignInRequired(d.providerName)
}

// builderSubscriptionSeam snapshots the builder-level default seam for
// dynamicSubscriptionSource's per-Token resolution.
func (b *OrchestratorBuilder) builderSubscriptionSeam() BuilderSubscriptionAuthConfig {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return snapshotSubscriptionAuth(b.subscriptionAuth)
}

// dialPolicy derives the llmtls.DialPolicy for targetURL: proxy active when a
// client exists and the target is not bypassed; nil client → all dials direct.
func dialPolicy(proxyClient *http.Client, bypass proxy.BypassMatcher, targetURL string) llmtls.DialPolicy {
	if proxyClient == nil {
		return llmtls.ZeroDialPolicy
	}
	host := hostOf(targetURL)
	return llmtls.DialPolicy{
		ProxyActive:    true,
		TargetBypassed: bypass.Matches(host),
	}
}

// hostOf extracts the hostname (no port); an unparseable URL yields "" which matches
// nothing in the bypass list, so an unusual base URL simply keeps the proxy routing.
func hostOf(rawURL string) string {
	return llmtls.TargetHost(rawURL)
}

// buildCoreAgents creates the core Router and Reflector. The per-build
// service-model overrides (llm.service_models, resolved against the session
// router) pin routing and reflection calls onto their configured
// provider/model per consumer; an unconfigured key keeps the shared logged
// caller unwrapped, so behavior is byte-identical to the pre-override wiring
// (specs/domains/llm-providers.md).
func (b *OrchestratorBuilder) buildCoreAgents(
	caller agent.LLMCaller,
	cfg *BuilderConfig,
	emitter Emitter,
	logger *slog.Logger,
	dumpWriter io.Writer,
	serviceModels *ServiceModelOverrides,
) (*router.Router, *reflector.Reflector, error) {
	if caller == nil {
		return nil, nil, nil
	}
	providerName := cfg.LLM.DefaultProviderName()
	loggedCaller := sdkagent.NewLoggingLLMCaller(caller, providerName, logger)
	loggedCaller = sdkagent.NewDumpCaller(loggedCaller, dumpWriter, logger)
	coreRouter := router.NewCore(overrideWrap(loggedCaller, serviceModels, ServiceModelKeyRouter), cfg.Router.HistoryWindow, formatRouterContextSections)
	coreReflector := reflector.NewCore(overrideWrap(loggedCaller, serviceModels, ServiceModelKeyReflector))

	coreRouter.SetReasoningEffort(b.reasoningEffort)
	coreReflector.SetReasoningEffort(b.reasoningEffort)
	// For a pinned router/reflector the session effort above is inert on the
	// wire: the consumer's pinnedModelCaller wrap re-stamps the pin's own
	// tier-Off spelling onto every request (overrideWrap, ADR-131).

	return coreRouter, coreReflector, nil
}

// buildContextFactory creates a ContextManagerFactory using the tracking caller for
// compaction summarization (so those tokens count in session totals).
func (b *OrchestratorBuilder) buildContextFactory(caller *llm.TrackingCaller, cfg *BuilderConfig, modelRegistry *llm.ModelRegistry, dumpWriter io.Writer, llmRouter *llm.Router) ContextManagerFactory {
	var summarizeCaller agent.LLMCaller = caller
	summarizeCaller = sdkagent.NewDumpCaller(summarizeCaller, dumpWriter, b.logger)

	// Model Profiles context override: tightens the compaction strategy and pruning
	// baselines when both toggles are enabled; per-step pruning overrides (below) still
	// take precedence over the tightened baseline.
	exec := applyContextManagement(cfg.Executor, cfg.ModelProfiles)

	return func(systemPrompt string, modelMeta llm.ModelMetadata, compactionStrategy string, pruningOverrides ...conductor.PruningOverride) ContextManager {
		counter, err := llm.NewTokenCounter(modelMeta.TokenizerType)
		if err != nil {
			b.log().Warn("token counter fallback", "tokenizer", modelMeta.TokenizerType, "error", err)
			counter = llm.NewSimpleTokenCounter()
		}
		tracker := llm.NewContextTokenTracker(counter)

		strategy := sdkmemory.NewCompactionStrategy(compactionStrategy, sdkmemory.CompactionConfig{
			SlidingWindow: struct{ KeepFirst, KeepLast int }{
				KeepFirst: exec.Compaction.SlidingWindow.KeepFirst,
				KeepLast:  exec.Compaction.SlidingWindow.KeepLast,
			},
			Summarization: struct {
				BlockSize           int
				KeepLast            int
				ObservationTruncate int
			}{
				BlockSize:           exec.Compaction.Summarization.BlockSize,
				KeepLast:            exec.Compaction.Summarization.KeepLast,
				ObservationTruncate: cfg.Executor.Compaction.ObservationTruncate,
			},
			Hierarchical: struct{ DistantRatio, MiddleRatio, RecentRatio float64 }{
				DistantRatio: cfg.Executor.Compaction.Hierarchical.DistantRatio,
				MiddleRatio:  cfg.Executor.Compaction.Hierarchical.MiddleRatio,
				RecentRatio:  cfg.Executor.Compaction.Hierarchical.RecentRatio,
			},
		}, sdkmemory.CompactionDeps{
			TokenCounter:       counter,
			MaxSummarizeTokens: cfg.Executor.Compaction.MaxSummarizeTokens,
			Summarize: func(ctx context.Context, blockText string) (string, error) {
				if summarizeCaller == nil {
					return "", errors.New("compaction summarize: LLM caller not available")
				}
				// The compaction_summarize service-model pin rides the shared
				// seam (applied before the request is built, so the reasoning
				// tier resolves from the pin); the session set is read at call
				// time — RebuildRouter may have re-resolved it mid-session.
				b.mu.RLock()
				serviceModels := b.serviceModels
				b.mu.RUnlock()
				return compactionSummarizeWithCaller(ctx, serviceModels, summarizeCaller, b.serviceMetrics, b.log(), bareActiveModel(llmRouter), blockText)
			},
		})

		thresholds := sdkmemory.CompactionThresholds{
			PredictivePercent: exec.Compaction.Thresholds.PredictivePercent,
			WarningPercent:    cfg.Executor.Compaction.Thresholds.WarningPercent,
			EmergencyPercent:  cfg.Executor.Compaction.Thresholds.EmergencyPercent,
		}

		pruning := sdkmemory.ToolOutputPruning{
			KeepLastN:        exec.ToolOutputPruning.KeepLastN,
			ProtectedTools:   cfg.Executor.ToolOutputPruning.ProtectedTools,
			ThresholdPercent: cfg.Executor.ToolOutputPruning.ThresholdPercent,
			Logger:           b.logger,
		}
		// Apply per-step pruning overrides from StepConfig (via planner role assignment).
		if len(pruningOverrides) > 0 {
			po := pruningOverrides[0]
			if po.KeepLastN > 0 {
				pruning.KeepLastN = po.KeepLastN
			}
			if po.ProtectedTools != nil {
				pruning.ProtectedTools = po.ProtectedTools
			}
		}

		cw := sdkmemory.NewContextWindow(sdkmemory.ContextWindowConfig{
			SystemPrompt:            systemPrompt,
			ModelMeta:               modelMeta,
			Tracker:                 tracker,
			Thresholds:              thresholds,
			Strategy:                strategy,
			SafetyMarginPercent:     cfg.Executor.Compaction.SafetyMarginPercent,
			InjectionDefenseEnabled: cfg.Security.InjectionDefenseEnabled,
			Pruning:                 pruning,
		})
		cw.SetHistoryMutation(sdkmemory.HistoryMutation{
			ToolResultEvictionStep: cfg.Executor.HistoryMutation.ToolResultEvictionStep,
			CohortSize:             cfg.Executor.HistoryMutation.CohortSize,
			EvictStepStatus:        cfg.Executor.HistoryMutation.EvictStepStatus,
			DedupRepeatedReads:     cfg.Executor.HistoryMutation.DedupRepeatedReads,
			Logger:                 b.logger,
		})
		return NewCoreContextManager(cw)
	}
}

// newJudgeForRouter builds a ToolJudge riding the given router as a plain llm.Caller
// with NO model pinned — every call resolves to the ACTIVE provider/model, so model
// switches need no re-binding (specs/decisions/028-session-pinned-judge.md) — unless
// overrides resolves a "judge" pin for THIS router (llm.service_models.judge, checked
// by resolveServiceModelOverrides against llmRouter): the judge's caller is then
// wrapped in pinnedModelCaller, so every judge call rides the pinned provider/model
// and the judge's ActiveModel probe (reasoning spelling + advisory cache-key model)
// resolves from the constant pin instead of the session's switchable active model.
// usageTracker routes judge tokens into session accounting; nil router → nil
// ("keep the previous judge").
func (b *OrchestratorBuilder) newJudgeForRouter(cfg *BuilderConfig, llmRouter *llm.Router, overrides *ServiceModelOverrides, usageTracker *llm.UsageTracker) *tools.ToolJudge {
	if llmRouter == nil {
		return nil
	}

	debugEnabled := b.logger != nil && b.logger.Enabled(context.Background(), slog.LevelDebug)

	var caller llm.Caller = newJudgeDumpCaller(llmRouter, b.logger, debugEnabled)
	if override, ok := overrides.Lookup(ServiceModelKeyJudge); ok {
		caller = newPinnedModelCaller(caller, override.Provider, override.Model)
	}

	return tools.NewToolJudgeFromConfig(tools.JudgeConfig{
		Caller:       caller,
		UsageTracker: usageTracker,
		MaxCacheSize: cfg.Orchestration.MaxJudgeCacheSize,
	}, b.logger)
}

// rebuildJudgeInternal recreates the SHARED registry's judge — only a clone-time
// fallback for new sessions; a default-model change never re-binds a live session's
// judge, and the fallback judge is not usage-tracked
// (specs/architecture/security-model.md).
func (b *OrchestratorBuilder) rebuildJudgeInternal(cfg *BuilderConfig, llmRouter *llm.Router) {
	if b.registry == nil {
		return
	}

	if llmRouter == nil {
		newRouter, _, err := b.buildRouter(context.Background(), cfg, nil)
		if err == nil && newRouter != nil {
			llmRouter = newRouter
		} else if err != nil && b.logger != nil {
			b.logger.Warn("rebuildJudge: failed to build LLM router for judge", "error", err)
		}
	}

	// The shared fallback resolves its OWN llm.service_models view against the
	// router it hands the judge — the builder-level router (or the freshly
	// built one), never a session's.
	judge := b.newJudgeForRouter(cfg, llmRouter, b.resolveServiceModels(llmRouter, cfg.LLM.ServiceModels, b.logger), nil)

	if judge != nil {
		b.registry.SetJudge(judge)
		if b.logger != nil {
			b.logger.Info("tool judge rebuilt successfully")
		}
	} else if b.logger != nil {
		b.logger.Warn("tool judge rebuild failed: judge will not be available for on-demand evaluation")
	}
}

// bindSessionJudge binds the SESSION registry's judge to the session's OWN router,
// replacing the clone-inherited shared fallback — the session's model switches are
// followed with no re-binding, while a global default-model change rebuilds only the
// shared fallback (specs/decisions/028-session-pinned-judge.md). overrides is the
// llm.service_models resolution for THIS session's router (resolved once by Build
// against the same llmRouter); a resolved "judge" pin fixes the session judge's
// provider/model for the session's lifetime. A nil judge keeps the previous
// binding (a session never loses a judge it had).
func (b *OrchestratorBuilder) bindSessionJudge(cfg *BuilderConfig, llmRouter *llm.Router, overrides *ServiceModelOverrides, sessionRegistry *tools.ToolRegistry, usageTracker *llm.UsageTracker) {
	judge := b.newJudgeForRouter(cfg, llmRouter, overrides, usageTracker)
	if judge == nil {
		return
	}
	sessionRegistry.SetJudge(judge)
}

// judgeDumpCaller wraps the session router as the judge's llm.Caller with context-aware
// dump support (logging + dump layers under DEBUG with a DumpWriter). Forwards
// ActiveModel() so ToolJudge's activeModelSource probe keeps resolving reasoning
// spelling and advisory cache keys through it.
type judgeDumpCaller struct {
	router       *llm.Router
	logger       *slog.Logger
	debugEnabled bool
}

// newJudgeDumpCaller wraps the router for context-aware dump support; with debug
// disabled it degenerates to a pass-through (no layers constructed).
func newJudgeDumpCaller(llmRouter *llm.Router, logger *slog.Logger, debugEnabled bool) *judgeDumpCaller {
	return &judgeDumpCaller{router: llmRouter, logger: logger, debugEnabled: debugEnabled}
}

func (c *judgeDumpCaller) Call(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	var caller agent.LLMCaller = c.router
	if c.debugEnabled {
		if dw := agent.DumpWriterFromContext(ctx); dw != nil {
			caller = sdkagent.NewLoggingLLMCaller(caller, c.router.ActiveProviderName(), c.logger)
			caller = sdkagent.NewDumpCaller(caller, dw, c.logger)
		}
	}
	return caller.Call(withOpenCodeGoOperation(ctx), req)
}

// ActiveModel forwards the router's active model (composite id).
func (c *judgeDumpCaller) ActiveModel() string { return c.router.ActiveModel() }

// registerSessionRegistry clones the shared registry for a new session and records it
// live; clone + insert are atomic under b.mu, so a concurrent security push either is
// inherited by the clone or finds it already tracked. Released by
// unregisterSessionRegistry via the orchestrator cleanup hook.
func (b *OrchestratorBuilder) registerSessionRegistry() *tools.ToolRegistry {
	b.mu.Lock()
	defer b.mu.Unlock()
	clone := b.registry.Clone()
	if b.sessionRegistries == nil {
		b.sessionRegistries = make(map[*tools.ToolRegistry]struct{})
	}
	b.sessionRegistries[clone] = struct{}{}
	return clone
}

// unregisterSessionRegistry removes a session registry from the live set — the cleanup
// hook wired into every orchestrator Build creates, so tracked clones do not outlive
// their sessions.
func (b *OrchestratorBuilder) unregisterSessionRegistry(r *tools.ToolRegistry) {
	b.mu.Lock()
	delete(b.sessionRegistries, r)
	b.mu.Unlock()
}

// registerSessionModelRegistry records a per-session model registry in the live set so
// UpdateModelOverrides pushes reach it. One gap is accepted: the registry is constructed
// inside buildRouter, outside b.mu, a few statements before registration — a push landing
// there skips the session, which then re-syncs on the next push (only the motivating
// read-back push exists).
func (b *OrchestratorBuilder) registerSessionModelRegistry(reg *llm.ModelRegistry) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.sessionModelRegistries == nil {
		b.sessionModelRegistries = make(map[*llm.ModelRegistry]struct{})
	}
	b.sessionModelRegistries[reg] = struct{}{}
}

// unregisterSessionModelRegistry removes a session model registry from the live set,
// sharing the cleanup hook with unregisterSessionRegistry.
func (b *OrchestratorBuilder) unregisterSessionModelRegistry(reg *llm.ModelRegistry) {
	b.mu.Lock()
	delete(b.sessionModelRegistries, reg)
	b.mu.Unlock()
}

// UpdateModelOverrides pushes config-derived tier-1 model metadata into every live
// per-session model registry — the model-registry counterpart of the security push
// (specs/domains/llm-providers.md). Applies as an upsert; the builder-cached pair is
// untouched (RebuildRouter replaces it — the backend pairs the two calls).
func (b *OrchestratorBuilder) UpdateModelOverrides(cfg *BuilderConfig) {
	overrides := modelOverridesFromConfig(cfg)
	if len(overrides) == 0 {
		return
	}
	// Lock ordering is b.mu → registry mu, the same order the security push and
	// registerSessionModelRegistry use; the registries never call back into the builder.
	b.mu.Lock()
	defer b.mu.Unlock()
	for reg := range b.sessionModelRegistries {
		reg.ApplyOverrides(overrides)
	}
}

// applySecurityPolicies applies group-based security policies to the registry: every
// non-system tool resolves its policy from its capability GROUP, never its name
// (ADR-024); unknown names are skipped defensively.
//
// Split delivery (specs/architecture/security-model.md): the shared registry gets the
// FULL state; live clones get only group policies + auto-approval — the autonomy posture
// is pinned per task and re-synced at launch via RefreshAutonomyPosture, with
// de-escalations still reaching clones immediately (ApplyAutonomyPostureIfTightening).
// Also reconciles ask_user registration; holds b.mu so a racing Build cannot miss the
// new state.
func (b *OrchestratorBuilder) applySecurityPolicies(cfg *BuilderConfig) {
	groupPolicies := make(map[sdktools.ToolGroup]sdktools.ToolPolicy, len(cfg.Security.Groups))
	for name, group := range cfg.Security.Groups {
		g := sdktools.ToolGroup(name)
		if g == sdktools.GroupSystem || !sdktools.IsValidToolGroup(g) {
			if b.logger != nil {
				b.logger.Warn("ignoring unconfigurable or unknown security group", "group", name)
			}
			continue
		}
		groupPolicies[g] = parseGroupPolicy(group.Policy)
	}

	autoApprove := cfg.Security.AutoApproveWorkspaceWrites
	autonomyMode := cfg.Security.AutonomyMode
	silentMode := tools.SilentModeState{
		ToolConfirm: cfg.Security.SilentMode.ToolConfirm,
		UserConfirm: cfg.Security.SilentMode.UserConfirm,
		StepLimit:   cfg.Security.SilentMode.StepLimit,
		AskUser:     cfg.Security.SilentMode.AskUser,
	}

	// Lock ordering is b.mu → registry mu: registerSessionRegistry clones under b.mu
	// (same order) and registries never call back into the builder, so no reverse
	// order exists.
	b.mu.Lock()
	b.registry.ApplySecurityState(groupPolicies, autoApprove, autonomyMode, silentMode)
	for r := range b.sessionRegistries {
		// Group policies + auto-approval only; the posture is pinned per task. The one
		// mid-run exception is DE-ESCALATION: a revoked unattended posture must stop
		// auto-approving immediately.
		r.ApplyGroupPolicies(groupPolicies, autoApprove)
		r.ApplyAutonomyPostureIfTightening(autonomyMode, silentMode)
	}
	// ask_user lives in the shared fl1nt/tools registry the clones embed, so re-registering
	// reaches live sessions immediately — a runtime silent-mode toggle must not require
	// an app restart.
	b.reconcileAskUser(cfg)
	b.mu.Unlock()
}

// reconcileAskUser (re)registers ask_user on the shared registry with the callback the
// silent-mode sub-policy selects: "disable" registers a NIL callback (a call resolves
// the explicit "not available" result instead of a missing-tool error); turning silent
// mode off restores the live callback. The shared registry's tools are visible to every
// session clone. Callers hold b.mu.
func (b *OrchestratorBuilder) reconcileAskUser(cfg *BuilderConfig) {
	if b.askUserFunc == nil {
		return
	}
	askUser := b.askUserFunc
	if cfg.Security.AskUserDisabled() {
		askUser = nil
	}
	b.registry.Register(tools.NewAskUserTool(askUser))
}

// wrapElicitationSilentGate wraps the MRTR elicitation seam with the
// silent-mode fail-fast: when the shared registry's posture is silent AND
// the ask_user sub-policy is "disable" (the default), an elicitation
// question resolves to the explicit "not available" error instead of
// blocking an unattended task on a human answer — the same degradation
// ask_user itself takes (a nil callback resolving
// "ask_user is not available in this mode"). The check consults the SHARED
// registry, mirroring reconcileAskUser's live re-registration semantics
// (a posture flip reaches in-flight elicitations without a restart), while
// the confirmation gates stay pinned per task via RefreshAutonomyPosture —
// the two user-question channels move together, the gates keep their
// per-task contract. See specs/decisions/151-mrtr-elicitation-hitl.md.
// A nil fn wraps to nil (the seam was never installed).
func (b *OrchestratorBuilder) wrapElicitationSilentGate(fn mcp.ElicitationFunc) mcp.ElicitationFunc {
	if fn == nil {
		return nil
	}
	return func(ctx context.Context, question mcp.ElicitationQuestion) (mcp.ElicitationAnswer, error) {
		if b.registry != nil && b.registry.AskUserDisabled() {
			return mcp.ElicitationAnswer{}, errors.New("mcp_input is not available in this mode")
		}
		return fn(ctx, question)
	}
}

// parseGroupPolicy maps the security.groups.<group>.policy short enum onto sdktools
// policy values; it lives here because core never imports backend/config. Anything
// unrecognized — including empty — fails safe to user confirmation.
func parseGroupPolicy(policy string) sdktools.ToolPolicy {
	switch policy {
	case "allow":
		return sdktools.PolicyAlwaysAllow
	case "deny":
		return sdktools.PolicyAlwaysDeny
	default: // "user_confirm", "", unknown → fail safe
		return sdktools.PolicyUserConfirm
	}
}

// applyModelProfilesPresets seeds the builder-level reasoning-effort default when the
// ModelProfiles sampling variant is active; the other variant effects apply lazily in
// Build/buildRouter via the pure helpers (specs/domains/model-profiles.md).
func (b *OrchestratorBuilder) applyModelProfilesPresets(cfg *BuilderConfig) {
	if cfg.ModelProfiles.Enabled && cfg.ModelProfiles.Sampling.Enabled && cfg.ModelProfiles.Sampling.ReasoningEffort != "" {
		b.reasoningEffort = cfg.ModelProfiles.Sampling.ReasoningEffort
	}
}

// applyLoopHardening overrides circuit-breaker thresholds with the tighter ModelProfiles
// values (only thresholds present in the profile; disabled → unchanged) —
// specs/domains/model-profiles.md.
func applyLoopHardening(cb agent.CircuitBreakerConfig, s BuilderModelProfilesConfig) agent.CircuitBreakerConfig {
	if !s.Enabled || !s.LoopHardening.Enabled {
		return cb
	}
	lh := s.LoopHardening
	cb.RepeatNudgeThreshold = lh.RepeatNudgeThreshold
	cb.ParseErrorAbortThreshold = lh.ParseErrorAbortThreshold
	cb.FruitlessNudgeThreshold = lh.FruitlessNudgeThreshold
	cb.FruitlessAbortThreshold = lh.FruitlessAbortThreshold
	cb.SameToolRepeatNudgeThreshold = lh.SameToolRepeatNudgeThreshold
	return cb
}

// applyContextManagement tightens the executor's context-management knobs (compaction,
// pruning depth, output token reserve) when the ModelProfiles context variant is enabled;
// each knob overrides independently (zero = baseline), disabled → unchanged
// (specs/domains/model-profiles.md).
func applyContextManagement(exec BuilderExecutorConfig, s BuilderModelProfilesConfig) BuilderExecutorConfig {
	if !s.Enabled || !s.Context.Enabled {
		return exec
	}
	c := s.Context
	if c.Compaction.KeepLast > 0 {
		exec.Compaction.SlidingWindow.KeepLast = c.Compaction.KeepLast
	}
	if c.Compaction.BlockSize > 0 {
		exec.Compaction.Summarization.BlockSize = c.Compaction.BlockSize
	}
	if c.Compaction.TriggerPercent > 0 {
		exec.Compaction.Thresholds.PredictivePercent = c.Compaction.TriggerPercent
	}
	if c.ToolOutputKeepLastN > 0 {
		exec.ToolOutputPruning.KeepLastN = c.ToolOutputKeepLastN
	}
	if c.OutputTokenReserve > 0 {
		exec.OutputTokenReserve = c.OutputTokenReserve
	}
	return exec
}

// resolveSamplingFunc returns the router's SamplingFunc: the per-family
// vendor preset is always the base, and when the sampling variant is enabled
// only explicitly set (non-zero) fields override it — a fully-unset profile
// reproduces the vendor preset exactly (specs/domains/llm-providers.md).
// Conversion is field-by-field because llm cannot import prompt; MaxTokens is
// deliberately not forwarded (the router-level preset is sampling-only).
func resolveSamplingFunc(s BuilderModelProfilesConfig) llm.SamplingFunc {
	override := s.Enabled && s.Sampling.Enabled
	return func(family string) llm.SamplingDefaults {
		c := prompt.DefaultSampling(family)
		d := llm.SamplingDefaults{
			Temperature:       c.Temperature,
			TopP:              c.TopP,
			TopK:              c.TopK,
			RepetitionPenalty: c.RepetitionPenalty,
			PresencePenalty:   c.PresencePenalty,
		}
		if !override {
			return d
		}
		// Zero means "not set" — inherit the vendor preset instead of
		// clobbering it (see BuilderModelProfilesSampling field docs).
		if s.Sampling.Temperature > 0 {
			d.Temperature = &s.Sampling.Temperature
		}
		if s.Sampling.TopP > 0 {
			d.TopP = &s.Sampling.TopP
		}
		if s.Sampling.TopK > 0 {
			d.TopK = &s.Sampling.TopK
		}
		if s.Sampling.RepetitionPenalty > 0 {
			d.RepetitionPenalty = &s.Sampling.RepetitionPenalty
		}
		if s.Sampling.PresencePenalty > 0 {
			d.PresencePenalty = &s.Sampling.PresencePenalty
		}
		return d
	}
}

// Config conversion helpers.

// configToBuiltinToolsConfig maps BuilderConfig into the tool-registration
// config.
func configToBuiltinToolsConfig(cfg *BuilderConfig) tools.BuiltinToolsConfig {
	// The command blocklist comes from security.groups.execute.blocklist and compiles
	// into the shell-exec tool (a Judge match is a hard escalation naming the pattern) —
	// empty by default (specs/domains/tool-system/builtins.md).
	var shellBlocklist []string
	if execGroup, ok := cfg.Security.Groups[string(sdktools.GroupExecute)]; ok {
		shellBlocklist = execGroup.Blocklist
	}

	return tools.BuiltinToolsConfig{
		FileLimits: builtins.FileLimits{
			ReadDefaultLines: cfg.ToolLimits.ReadDefaultLines,
		},
		RipgrepLimits: builtins.RipgrepLimits{
			Timeout: time.Duration(cfg.Timeouts.RipgrepTimeout) * time.Second,
		},
		GlobLimits: builtins.GlobLimits{
			MaxEntries: cfg.ToolLimits.GlobMaxEntries,
			MaxResults: cfg.ToolLimits.GlobMaxResults,
			Timeout:    time.Duration(cfg.Timeouts.GlobTimeout) * time.Second,
		},
		GlobLimitsExplicit: cfg.ToolLimits.GlobLimitsExplicit,
		WebFetchLimits: builtins.WebFetchLimits{
			Timeout: time.Duration(cfg.Timeouts.WebFetchTimeout) * time.Second,
			Retries: cfg.Timeouts.WebFetchRetries,
		},
		WebSearchLimits: builtins.WebSearchLimits{
			MaxResults: cfg.ToolLimits.WebSearchMaxResults,
			Timeout:    time.Duration(cfg.Timeouts.WebSearchTimeout) * time.Second,
		},
		BashTimeouts: builtins.BashTimeouts{
			MaxTimeout: time.Duration(cfg.Timeouts.BashMaxTimeout) * time.Second,
			WaitDelay:  time.Duration(cfg.Timeouts.BashWaitDelay) * time.Second,
		},
		ShellBlocklist:      shellBlocklist,
		BashShellInvocation: cfg.ShellExec.BashExec,
		PoshShellInvocation: cfg.ShellExec.PoshExec,
		SearchProvider:      cfg.Search.Provider,
		SearchAPIKey:        cfg.ExpandEnvVars(cfg.Search.APIKey),
		SearchBaseURL:       cfg.ExpandEnvVars(cfg.Search.BaseURL),
		SearchTimeout:       time.Duration(cfg.Timeouts.WebSearchTimeout) * time.Second,

		SilentMode: tools.SilentModeState{
			ToolConfirm: cfg.Security.SilentMode.ToolConfirm,
			UserConfirm: cfg.Security.SilentMode.UserConfirm,
			StepLimit:   cfg.Security.SilentMode.StepLimit,
			AskUser:     cfg.Security.SilentMode.AskUser,
		},
		AutonomyMode: cfg.Security.AutonomyMode,

		MarkitdownPythonPath: cfg.MarkitdownPythonPath,
	}
}

// Standalone model listing helpers (no receiver state needed).

// maxModelsListBodyLen caps the buffered size of a models-listing response; anything
// larger is a misbehaving or hostile endpoint (same bounded-read rationale as
// lmstudio_probe.go). The 10s context bounds duration, not bytes — a loopback endpoint
// could otherwise push unbounded data into the heap.
const maxModelsListBodyLen = 1 << 20

// listOpenAIModels fetches model names from an OpenAI-compatible API; httpClient may be
// nil or carry the proxy / TLS pin so the listing reaches self-signed endpoints like the
// chat path. The transport gets a body-capping layer: the SDK buffers the whole response
// with a bare io.ReadAll, so the cap must sit beneath it.
func listOpenAIModels(ctx context.Context, baseURL, apiKey string, httpClient *http.Client) ([]string, error) {
	opts := []option.RequestOption{
		option.WithAPIKey(apiKey),
	}
	if baseURL != "" {
		opts = append(opts, option.WithBaseURL(baseURL))
	}
	// Copy the caller's client and cap its response bodies; a nil client gets
	// the default transport, capped the same way.
	bounded := http.Client{}
	if httpClient != nil {
		bounded = *httpClient
	}
	if bounded.Transport == nil {
		bounded.Transport = http.DefaultTransport
	}
	bounded.Transport = &boundedBodyTransport{inner: bounded.Transport, limit: maxModelsListBodyLen}
	opts = append(opts, option.WithHTTPClient(&bounded))

	client := oai.NewClient(opts...)

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	modelList, err := client.Models.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list models: %w", err)
	}

	names := make([]string, 0, len(modelList.Data))
	for _, m := range modelList.Data {
		names = append(names, m.ID)
	}
	sort.Strings(names)
	return names, nil
}

// boundedBodyTransport caps every response body at limit bytes: the SDK reads bodies
// with a bare io.ReadAll and offers no maximum-body option, so an oversized response
// from a UI-configurable endpoint would grow the heap unbounded.
type boundedBodyTransport struct {
	inner http.RoundTripper
	limit int64
}

func (t *boundedBodyTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.inner.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	if resp != nil && resp.Body != nil {
		resp.Body = &limitErrorBody{rc: resp.Body, limit: t.limit}
	}
	return resp, nil
}

// limitErrorBody wraps a response body and fails the read once more than limit bytes
// are consumed, so an oversized response surfaces as an actionable error instead of an
// unbounded allocation inside the caller's io.ReadAll.
type limitErrorBody struct {
	rc       io.ReadCloser
	limit    int64
	consumed int64
}

func (b *limitErrorBody) Read(p []byte) (int, error) {
	if b.consumed > b.limit {
		return 0, fmt.Errorf("response body exceeds %d bytes", b.limit)
	}
	n, err := b.rc.Read(p)
	b.consumed += int64(n)
	if b.consumed > b.limit && (err == nil || errors.Is(err, io.EOF)) {
		return n, fmt.Errorf("response body exceeds %d bytes", b.limit)
	}
	return n, err
}

func (b *limitErrorBody) Close() error { return b.rc.Close() }

// listAnthropicModels fetches model names via a raw GET to {baseURL}/v1/models
// (the go-anthropic SDK exposes no ListModels); honors an optional
// proxy/pinned httpClient, sends x-api-key/anthropic-version for a non-empty key.
func listAnthropicModels(ctx context.Context, baseURL, apiKey string, httpClient *http.Client) ([]string, error) {
	// Normalize the URL: ensure it ends with "/v1/models".
	endpoint := strings.TrimRight(baseURL, "/")
	if strings.HasSuffix(endpoint, "/v1") {
		endpoint += "/models"
	} else {
		endpoint += "/v1/models"
	}

	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, http.NoBody)
	if err != nil {
		return nil, fmt.Errorf("failed to build models request: %w", err)
	}
	if apiKey != "" {
		req.Header.Set("x-api-key", apiKey)
	}
	req.Header.Set("anthropic-version", "2023-06-01")
	req.Header.Set("Accept", "application/json")

	client := httpClient
	if client == nil {
		client = http.DefaultClient
	}

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("failed to list models: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("anthropic-compatible models endpoint returned %s", resp.Status)
	}

	// Cap+1 read: a body larger than the cap means a misbehaving or hostile endpoint —
	// refuse it with an actionable error instead of buffering an unbounded response.
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxModelsListBodyLen+1))
	if err != nil {
		return nil, fmt.Errorf("failed to read models response: %w", err)
	}
	if len(body) > maxModelsListBodyLen {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil, fmt.Errorf("models response exceeds %d bytes; refusing to buffer it", maxModelsListBodyLen)
	}

	var payload struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("failed to parse models response: %w", err)
	}

	names := make([]string, 0, len(payload.Data))
	for _, m := range payload.Data {
		if m.ID != "" {
			names = append(names, m.ID)
		}
	}
	sort.Strings(names)
	return names, nil
}
