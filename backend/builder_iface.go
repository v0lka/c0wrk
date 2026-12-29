package backend

import (
	"context"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/skills"
)

// appBuilder captures the subset of *core.OrchestratorBuilder used by FrontendAPI
// so tests can substitute a fake builder without the real LLM router, proxy stack,
// or MCP gateway; the compile-time assertion below pins the real builder.
type appBuilder interface {
	RebuildJudge(*core.BuilderConfig)
	RebuildRouter(*core.BuilderConfig) error
	RebuildProxy(context.Context, *core.BuilderConfig) error
	UpdateModelOverrides(*core.BuilderConfig)
	UpdateSearchTool(*core.BuilderConfig) error
	UpdateSecurityPolicies(*core.BuilderConfig)
	UpdateCapabilities(*core.BuilderConfig)
	SetVectorSearchEnabled(enabled bool)
	UpdateShellBlocklist(*core.BuilderConfig) error
	ReconfigureMCP(context.Context, *core.BuilderConfig) error
	ListProviderModels(context.Context, string, *core.BuilderConfig) (core.ProviderModelsListing, error)
	SetMCPWorkDir(string)
	SetSubscriptionTokenSource(core.BuilderSubscriptionAuthConfig)
	OptimizePrompt(context.Context, string) (*core.OptimizePromptResult, error)
	GenerateCommitMessage(context.Context, string) (string, error)
	GetBaseSkillDirs() []string
	// SkillDirsForWorkspace returns the complete ordered skill discovery set for
	// one session workspace (project-local + SDD framework dirs + base dirs).
	// sddCheckoutPath is the project's repository checkout whose checkout-local
	// SDD operator DSL merges into the detection catalog (never the session
	// tree); an empty value falls back to workspacePath.
	SkillDirsForWorkspace(workspacePath, sddCheckoutPath string) []string
	// GetSkillDescriptors lists an explicit skill discovery set (the same set
	// SkillDirsForWorkspace returns) — served by the capability catalog.
	GetSkillDescriptors(dirs []string) []skills.SkillDescriptor
	// ResolveSkillResourcePath resolves a read_skill_resource (skill, path)
	// call over the workspace's FULL ordered discovery set (the same set
	// SkillDirsForWorkspace returns for workspacePath — "" in CHAT mode).
	ResolveSkillResourcePath(workspacePath, skillName, relPath string) (string, error)
	GetBaseAgentDirs() []string
	// AgentDirsForWorkspace returns the ordered Subagent Profile discovery set
	// for one workspace (project-local .agents/agents + base dirs).
	AgentDirsForWorkspace(workspacePath string) []string
	// GetAgentDescriptors lists an explicit Subagent Profile discovery set
	// (AgentDirsForWorkspace) — served by the capability catalog.
	GetAgentDescriptors(dirs []string) []agents.AgentDescriptor
	// CapabilityCatalog returns the process-wide skill/agent catalog, or nil
	// when discovery scans directly (bare test builders).
	CapabilityCatalog() *core.CapabilityCatalog
	ModelRegistry() *llm.ModelRegistry
	JudgeAvailable() bool
}

// builder returns the appBuilder used by FrontendAPI: f.builderOverride in tests,
// otherwise the wrapped *core.OrchestratorBuilder. Nil when neither exists, so
// callers must nil-check.
func (f *FrontendAPI) builder() appBuilder {
	if f.builderOverride != nil {
		return f.builderOverride
	}
	// seedAcquire, NOT appCell: callers already hold configMu (write- and RLock
	// paths alike) and sync.RWMutex is not reentrant — an RLock would self-deadlock.
	// seedAcquire gives the same happens-before edge for the plain f.app read.
	f.seedAcquire()
	if f.app == nil {
		return nil
	}
	// Box only a NON-nil concrete builder: a nil *OrchestratorBuilder assigned
	// to the interface would be a typed nil (≠ nil interface) and slip past
	// every caller's nil-check, panicking on the first receiver dereference.
	if b := f.app.Builder(); b != nil {
		return b
	}
	return nil
}

// Compile-time assertion that *core.OrchestratorBuilder satisfies appBuilder.
var _ appBuilder = (*core.OrchestratorBuilder)(nil)
