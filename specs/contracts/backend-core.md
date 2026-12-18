# Contract: Backend <-> Core

## Boundary Rule

`backend` imports `core` and fl1nt directly. Desktop imports `backend`, `core`, and fl1nt directly (see ADR-008).

## Interfaces

| Type                  | Package        | Direction      | Purpose                               |
| --------------------- | -------------- | -------------- | ------------------------------------- |
| `OrchestratorBuilder` | core           | core → backend | Factory for per-session orchestrators |
| `Orchestrator`        | core           | core → backend | Per-session orchestration engine      |
| `BuilderConfig`       | core           | backend → core | Configuration transfer object         |
| `HandleResult`        | core           | core → backend | Orchestration output                  |
| `HandleOptions`       | core           | backend → core | Model override, reasoning effort, user skill overrides, user agent refs (`/agent`), user MCP server refs (`/server`, ADR-077), session plans dir, pending attachments (docs), pending images, review-mode flag, goal flag + budget override, E2S flag, task ID (continuation) |
| `Emitter`             | core           | backend → core | Event emission interface              |
| `TaskPersistence`     | core           | backend → core | Durable task state, including context-aware `PersistMCPMentions` / `LoadMCPMentions` |
| `Blackboard`          | github.com/v0lka/c0wrk/core/conductor (direct) | core → backend | Task state (for persistence)          |
| `RoutingDecision`     | github.com/v0lka/c0wrk/core/router | core → backend | Routing classification                |
| `Plan`, `PlanStep`    | github.com/v0lka/c0wrk/core/conductor (direct) | core → backend | Plan structure                        |
| `ToolPolicy`          | github.com/v0lka/fl1nt/tools      | backend → core | Security policy values                |
| `BuiltinToolsConfig`  | core/tools     | backend → core | Tool limits/config. Per-tool truncation lives in `BuilderConfig.ToolLimits.PerToolTruncation`, not `BuiltinToolsConfig`. |
| `StepDumpTracker`     | github.com/v0lka/c0wrk/core/conductor (direct) | backend → core | Per-step LLM dump file manager        |
| `Manager`             | core/vectorindex | core → backend | Vector index management (embedding, search, git monitoring) |
| `terminal.Manager`    | core/terminal  | core → backend | PTY/ConPTY lifecycle, shell env, I/O (Unix PTY or Windows ConPTY, selected by build tag)         |
| `Watcher`             | core/workspace | core → backend | Filesystem event watcher with debouncing |
| `FileNode`            | core/workspace | core → backend | File tree node (type alias in backend) |
| `GitStatusEntry`      | core/workspace | core → backend | Git porcelain status (type alias in backend) |

## Workspace Services (core/workspace)

Backend calls these stateless functions directly. Caching of `IsGitRepo` results
is a backend ViewModel concern (see `FrontendAPI.isGitRepo`).

| Function | Signature | Purpose |
| -------- | --------- | ------- |
| `IsGitRepo` | `(ctx context.Context, dir string) bool` | Check if dir is inside a git work tree |
| `IsGitTracked` | `(ctx context.Context, dir, relPath string) bool` | Check if a file is tracked by git |
| `GitStatus` | `(ctx context.Context, repoPath string) (map[string]GitStatusEntry, error)` | Parse `git status --porcelain` output |
| `GetFileDiff` | `(ctx context.Context, repoPath, relPath string) (string, error)` | Convenience wrapper: auto-detects repo and delegates |
| `GetFileDiffInRepo` | `(ctx context.Context, repoPath, relPath string) (string, error)` | Diff for git repos (caller guarantees repo) |
| `GetFileDiffNoRepo` | `(ctx context.Context, repoPath, relPath string) (string, error)` | Diff for non-repo workspaces (caller guarantees non-repo) |
| `GitIgnoredPaths` | `(ctx context.Context, dir string) (map[string]bool, error)` | Set of git-ignored absolute paths |
| `FilterGitIgnoredPaths` | `(ctx context.Context, repoPath string, paths []string) (map[string]bool, error)` | Batched `git check-ignore -z --stdin` verdicts for the listed paths (O(entries), pattern-only — a tracked path matching a rule is flagged too, since check-ignore never consults the index); exit 1 ("differences exist") is success, a non-repo degrades to no flags |
| `ListDirFlat` | `(absDir string, opts ...ListDirOption) ([]FileNode, error)` | Immediate children listing; ignore flags are applied by the caller via `FilterGitIgnoredPaths` |
| `ListDirRecursive` | `(absDir string, opts ...ListDirOption) ([]FileNode, error)` | Recursive flat listing; ignore flags are applied by the caller via `FilterGitIgnoredPaths` |
| `ListWorktrees` | `(ctx context.Context, repoRoot string) ([]WorktreeInfo, error)` | Structured worktree list (main/managed/external, locked/prunable state); fail-closed on malformed porcelain output |
| `AddWorktree` | `(ctx, repoRoot, target string, opts AddWorktreeOptions) (WorktreeInfo, error)` | Serialized linked-worktree creation with branch-occupancy and structural path validation; installs the `/.worktrees/` exclude for managed targets |
| `RecreateWorktree` | `(ctx, repoRoot, target, branch string) (WorktreeInfo, error)` | Session-restore guarantee: tree exists on the pinned branch (no-op / mismatch-refused / stale-metadata pruned); never creates branches |
| `RemoveWorktree` | `(ctx, repoRoot, target string, opts RemoveWorktreeOptions) error` | Explicit-decision removal (dirty/locked are typed failures unless Force/Unlock); NEVER deletes the branch |
| `PruneWorktrees` | `(ctx context.Context, repoRoot string) error` | Remove metadata of worktrees whose directories are gone |

Backend session-worktree ownership (provisioning/restore/release lifecycle for
`<repo>/.worktrees/<name>`) goes through the ownership coordinator
`backend/worktrees.Owner` — paths are always derived via
`config.ManagedWorktreePath` (never accepted from callers), external linked
worktrees are visible in listings but unreachable for mutation, and release
maps the primitive taxonomy onto caller decisions (dirty-loss confirmation,
locked-tree unlock). See [session-worktrees.md](../domains/session-worktrees.md).

## Config Adapter

Single conversion point: `backend/configadapter.go`. The load/save pipeline and the per-section fail-soft versus fail-closed doctrine are specified in [../domains/configuration.md](../domains/configuration.md).

```
config.Config (backend/config package)
         │
         ▼
ToBuilderConfig(cfg, modelProfilesCatalog, logger...) → core.BuilderConfig
         │
         ▼
core.NewOrchestratorBuilder(builderCfg, askUserFunc, planApprovalFunc, mcpInputFunc, logger)
```

The fourth function parameter is the MRTR elicitation seam (the desktop
`mcp_input` bridge, `backend.ApplicationConfig.MCPInputFunc`): a function
cannot travel through the data-only `ToBuilderConfig` conversions, so the
builder owns it write-once at construction and snapshots it into the MCP
gateway config ([ADR-151](../decisions/151-mrtr-elicitation-hitl.md)).

All config field mapping happens in this one function. The third parameter is
an optional variadic `logger ...*slog.Logger`: residual inconsistencies a
programmatic (load-bypassing) config can carry are logged instead of silently
ignored — the load pipeline already warns for the normal path. When adding config fields:

1. Add to `backend/config` struct (YAML parsing)
2. Add to `core.BuilderConfig` if it needs to reach core
3. Map in `backend/configadapter.go`

Exception: `BuilderConfig.MarkitdownPythonPath` (and its `BuiltinToolsConfig` pass-through) is a machine-local filesystem fact — the presence of the managed markitdown venv interpreter — not a user setting. It is injected as a closure in `backend/application.go`, deliberately absent from `config.yaml` and from `ToBuilderConfig`.

## Factory Pattern

Backend creates orchestrators through a closure factory:

```go
// backend/session/manager.go
type OrchestratorFactory func(
    emitter core.Emitter,
    logger *slog.Logger,
    workspacePath string,
    sddCheckoutPath string,
    bbFactory core.BlackboardFactory,
    dumpWriter io.Writer,
    stepDumpTracker *conductor.StepDumpTracker,
) (*core.Orchestrator, error)
```

The factory captures `*OrchestratorBuilder` and calls `Build()` per session.
`sddCheckoutPath` is the project CHECKOUT whose checkout-local SDD operator DSL
the builder's `SetSDDCatalog` seam reads for this session's skill discovery; it
stays the checkout for every session of the project (repository data) and an
empty value falls back to `workspacePath`, the CHAT shape that has no
checkout-local DSL. The `stepDumpTracker` is created by the session manager from the session's dump directory (`~/.c0wrk/projects/<pid>/<sid>/dumps/steps/`) when DEBUG-level logging is enabled. If nil, per-step dumps are a no-op.

`Build()` wires `OrchestratorConfig.MCPServerModesResolver` to the builder's
current MCP policy snapshot. `NewOrchestratorBuilder` initializes that snapshot
from the accepted config; `ReconfigureMCP` publishes an independent replacement
under the builder lock before waiting for gateway startup or reconciling network
connections, so accepted policy applies even when reconciliation fails. Existing
session orchestrators read the provider once at each new-task, continuation, or
resume entry. Catalog filtering and dispatch inherit that entry's context
snapshot throughout execution; subsequent settings changes apply at the next
entry without pushing overrides into session orchestrators. Direct constructors
with a nil resolver use `OrchestratorConfig.MCPServerModes` as a static fallback.

The `workspacePath` parameter is the session's **immutable execution workspace**
(ADR-080): the project checkout for `local` sessions, the session's managed
git worktree for `managed_worktree` sessions, or the CHAT per-session
directory. It is resolved from the persisted `WorkspaceBinding` at creation
and restore — never from the Git panel's focus target, which is a separate
`GitPanelTarget` ([../domains/session-worktrees.md](../domains/session-worktrees.md)).

## Session Manager Ownership

```
backend.Application
  └─ SessionManager
       ├─ Creates orchestrators (via factory)
       ├─ Routes SendMessage to correct session
       ├─ Manages session lifecycle (create/delete/rename)
       └─ Owns event persistence (SQLite)
```

`TaskPersistence.PersistMCPMentions(ctx, taskID, names)` atomically unions selected
server names; `LoadMCPMentions(ctx, taskID)` returns ordered durable intent and
propagates read failures. `TaskStoreAdapter` forwards the context and errors to
`TaskStore.SaveMCPMentions` / `LoadMCPMentions`. SQLite owns the additive
`task_mcp_mentions` table (task/server primary key, task FK cascade); forks copy
its rows under remapped task IDs in the fork transaction, independently of the
source. Deleting a task, including via session deletion, cascades its mention
rows. Names survive pause, continuation and restart; legacy tasks with no rows
load successfully as an empty set. Only names are persisted, not tool catalogs
or effective permissions; an in-memory cache is not authorization authority.

`TaskPersistence.PersistAgentMentions(ctx, taskID, names)` REPLACES the
subagents the task's latest request /-mentioned (after the
`mentionedAgentsForTask` filter; empty clears them) and
`LoadAgentMentions(ctx, taskID)` returns them ordered by name; `TaskStoreAdapter`
forwards to `TaskStore.SaveAgentMentions` / `LoadAgentMentions` over the
`task_agent_mentions` table (task/agent primary key, task FK cascade, not copied
by fork). `HandleMessage` persists them on every send; `Resume` reloads them,
re-filters them against the fresh capability snapshot and re-renders the
"Requested Subagents" directive with the roster. Unlike MCP mentions this is
advisory prompt state, not authorization: both calls are fail-soft (logged),
never block a send or a resume.

`prepareTaskMCP` uses the blackboard's actual task ID on both `HandleMessage`
and `Resume`: load intent, transactionally union accepted additions, reload the
committed union, then replace both mention and gate context values even when
empty. Persistence is synchronous and error-returning rather than queued
best-effort blackboard persistence. A persistent task always completes this
preparation before routing, any resumed plan/delegate wave, or an LLM turn;
explicitly nonpersistent orchestrators alone retain ephemeral task-local intent.

Each send/resume samples the builder's copied current mode snapshot once after
durable task-intent preparation. The wave and main loop share the resulting
context, including delegated subagents, E2S catalogs and independent verifiers;
accepted settings changes take effect at the next entry. The provider wiring
and direct-constructor fallback are defined in [Factory Pattern](#factory-pattern).

The session manager never touches core internals — it treats the Orchestrator as a black box with `HandleMessage()` and `Resume()` as its entry points.

**`TaskStoreAdapter` store-call deadline.** Most `core.TaskPersistence` methods take no ctx, so every such backend adapter store call MUST be deadline-bounded (`storeCallTimeout` in `backend/session/task_adapter.go`, the same bound the restore head-reads use): all calls share the app's single SQLite pool, and an unbounded pool-wait parks the synchronous terminal finalizers (`CompleteTask`/`FailTask`/`CancelTask`) — the task UI stays 'running' forever. `PersistMCPMentions` and `LoadMCPMentions` are the exception: the adapter forwards the caller's request context to `TaskStore.SaveMCPMentions` / `LoadMCPMentions`, so those two carry no adapter-imposed bound.

## Event Emission

Backend implements `core.Emitter`:

1. Receives lifecycle events from core during execution
2. Persists events to SQLite (`EventPersister`)
3. Emits to frontend via Wails `runtime.EventsEmit()`

The emitter implementation lives in `backend/session/` (not in core).

## Initialization

Wiring order at startup, from the process entry to a per-session orchestrator.
The phase map, the per-phase budgets and the background-vs-critical rule are
documented in [../architecture/data-flow.md](../architecture/data-flow.md);
this section states only the boundary crossings.

```
main.go → desktop.NewApp() → wails.Run{OnStartup: app.Startup}
  │
  ▼  desktop/startup.go Startup — numbered phases; the phase-call glue lives in
  │    desktop/startup_phases.go and the subsystem bodies in backend/startup_phases.go
  │    (reached through backend's exported Init/Start wrappers)
  │    Phase 0  resolve the agent directory (needed for logger paths)
  │    Phase 1  shell environment + logger            (initLogger)
  │    Phase 2  config + dependencies + tools         (initConfigAndDeps, initTools)
  │    Phase 3  database + terminal manager           (initDatabase, initTerminalManager)
  │    Phase 4  stores + project/session preload      (initStores)
  │    Phase 5  callbacks + Application + FrontendAPI (backend.NewApplication, then
  │             initEmbeddedLLM / initChatGPTAuth / initKimiAuth (backend) and
  │             initWebAccess (desktop))
  │    Phase 6  macOS power-state wake recovery, then the background starters
  │             (startMCPReadyNotifier (desktop), startUpdateCheckerBackground /
  │              startAutoFetchBackground (backend wrappers))
  ▼
config.Load / config.ResolveAndLoad          (backend/config, Phase 2)
  ▼
backend.NewApplication(ApplicationConfig)    (backend/application.go, Phase 5)
  │    step 1: the event persister (SQLite persistence, separate from UI
  │    emission); then the stores and the SessionManager
  ▼
ToBuilderConfig(cfg, modelProfilesCatalog, logger...)   (backend/configadapter.go — see Config Adapter)
  ▼
core.NewOrchestratorBuilder(builderCfg, askUserFunc, planApprovalFunc, mcpInputFunc, logger)
  ▼
OrchestratorFactory closure → Build() per session   (see Factory Pattern)
```

`desktop` supplies the callbacks the backend cannot own because they need the
Wails context (`UIEmitFunc`, `AskUserFunc`, `PlanApprovalFunc`, `ConfirmFunc`,
`HITLHandler`); `backend` supplies everything else and is the only layer that
constructs `core`. `BuilderConfig.MarkitdownPythonPath` is injected as a closure
in `backend/application.go` rather than mapped by `ToBuilderConfig` (see the
Config Adapter exception).

## Data Flow Across Boundary

| Data                   | Direction      | Form                                     |
| ---------------------- | -------------- | ---------------------------------------- |
| User message           | backend → core | `string` via `HandleMessage()`           |
| User-specified skills  | backend → core | `HandleOptions.UserSkills`               |
| User-specified agents  | backend → core | `HandleOptions.UserAgents` (`/agent` refs) |
| User-mentioned MCP servers | backend → core | `HandleOptions.UserMCPServers` (`/server` refs; task-wide per-server mode gating + the soft "Requested MCP Servers" directive, ADR-077) |
| Model override         | backend → core | `HandleOptions.ModelOverride`            |
| Reasoning effort       | backend → core | `HandleOptions.ReasoningEffort`          |
| Session plans dir      | backend → core | `HandleOptions.SessionPlansDir`          |
| Review mode            | backend → core | `HandleOptions.ReviewMode` (renders Code Review prompt section) |
| Goal mode              | backend → core | `HandleOptions.Goal` (dispatches to the goal loop) |
| Goal budget override   | backend → core | `HandleOptions.GoalBudgetOverride`       |
| Goal state on resume   | backend → core | `Resume(..., goalState *goal.GoalState, ...)` — the persisted `GoalState` the backend loads and passes through OPAQUELY (it never interprets the loop's fields). Its `PendingVerification` phase marker ([ADR-158](../decisions/158-pause-resume-continuity-execution-tree.md) §3) is what routes a resumed goal into the verifier continuation instead of the generator; the verifier's own trajectory lives in the task's unit ledger (`goal_verification` container), not on the state. Additive and omitted-when-nil, so a pre-ADR persisted state decodes unchanged and keeps the generator re-entry. |
| E2S mode              | backend → core | `HandleOptions.E2S` (dispatches to the E2S explicit-state loop instead of the route→Conductor flow; mutually exclusive with `Goal`, rejected explicitly when both are set) |
| Task ID (continuation) | backend → core | `HandleOptions.TaskID`                   |
| Pending attachments    | backend → core | `HandleOptions.PendingAttachments` (user-attached documents converted to markdown via `core/markitdown`; flushed into the blackboard once before execution — see [../domains/session-lifecycle.md](../domains/session-lifecycle.md)) |
| Pending image attachments | backend → core | `HandleOptions.PendingImages` (user-attached images, png/jpg/jpeg/gif/webp, as `[]llm.ContentBlock` base64 image blocks; injected into the context window as image content — NOT routed through the blackboard, which is markdown/text-only — see [../domains/session-lifecycle.md](../domains/session-lifecycle.md)) |
| Vision params for document conversion | core → backend | `Orchestrator.ResolveVisionOptions()` — per-call markitdown vision connection params for the model currently active on the session's router (nil when the model must not caption); called per document by the backend attachment flow. The in-task counterpart is a resolver attached to the task context by `prepareRequestContext`/`Resume` (see [../domains/session-lifecycle.md](../domains/session-lifecycle.md)) |
| Managed venv interpreter (vision conversion) | backend → core | `BuilderConfig.MarkitdownPythonPath` — closure over `toolmanager.VenvPythonPath`, injected in `backend/application.go` (NOT via `ToBuilderConfig`); lazily probed at first converter init because the tool-manager installs the venv asynchronously after startup |
| Available tools config | backend → core | `BuiltinToolsConfig`. Per-tool truncation via `BuilderConfig.ToolLimits.PerToolTruncation`. |
| No Project mode        | backend → core | `Orchestrator.SetNoProjectMode()` (disables `semantic_search` — no vector index without a project) |
| Tool cache config      | backend → core | `BuilderConfig.Executor.ToolResultBudget.CacheTTLSeconds` |
| Security policies (incl. the autonomy posture) | backend → core | `BuilderConfig.Security` (carries `Groups map[string]BuilderGroupPolicy` — the group-policy schema, ADR-024 — plus `AutonomyMode` — the `security.autonomy_mode` posture `standard`/`assisted`/`silent` that replaced the former Smart Approve / silent-master-switch booleans, ADR-053 — `SilentMode` (the sub-policy container, live only in `silent`), `AutoApproveWorkspaceWrites`, `InjectionDefenseEnabled`) |
| Execution result       | core → backend | `*HandleResult`                          |
| Lifecycle events       | core → backend | `Emitter` method calls                   |
| Blackboard state       | core → backend | `Blackboard` interface (for persistence) |

## Error Propagation

- Core returns `error` from `HandleMessage()` / `Resume()`
- Backend wraps with descriptive context (no `session %s:` prefix idiom — uses general `fmt.Errorf("failed to <action>: %w", err)`)
- Backend decides whether to emit error to frontend or retry
- `ErrMCPAuthorizationState` preserves the task for retry: durable load/write failures stop execution before any wave or LLM turn and are excluded from continuation-to-fresh fallback

## Breaking Change Checklist

- Adding a field to `BuilderConfig` → update `backend/configadapter.go`
- Adding a new per-tool truncation entry → update `backend/configadapter.go` `convertTruncationMap()` (maps to `BuilderConfig.ToolLimits.PerToolTruncation`, not `BuiltinToolsConfig`)
- Changing `TaskPersistence.PersistMCPMentions` / `LoadMCPMentions` → update `TaskStore.SaveMCPMentions` / `LoadMCPMentions`, `TaskStoreAdapter`, store implementations and test doubles; preserve synchronous errors, monotonic union, fork remapping and deletion cascades
- Changing MCP task preparation or mode-snapshot wiring → update [../domains/tool-system/mcp-gateway.md](../domains/tool-system/mcp-gateway.md) and [../domains/session-lifecycle.md](../domains/session-lifecycle.md); retain the shared gate before resumed execution and `ErrMCPAuthorizationState` exclusion from fresh fallback
- Changing `OrchestratorFactory` signature → update factory closure in `backend/application.go` and all test factory mocks
- Changing `HandleResult` fields → update session event emission in backend
- Changing `Emitter` interface → update backend emitter implementation
- Adding new `OrchestratorBuilder` method → update `backend/application.go` if exposed to frontend
- Changing tool config types → update the `BuiltinToolsConfig` fields in `core/tools/builtin_registration.go` (they name the fl1nt `builtins`/`sdktools` types directly; the struct carries no re-exports, ADR-008)
- `vectorindex.ManagerConfig` no longer accepts model-path fields (`ModelPath`, `TokenizerPath`, `LibraryPath`, `MaxSeqLength`, `HiddenDim`); caller is now responsible for embedder lifecycle via `EmbeddingFunc` + `CloseFn`
- `core/tools` AskUser* types are c0wrk-specific; import directly from `core/tools`
- Adding `SessionPlansDir` to `HandleOptions` → update session manager `HandleOptions` construction in `backend/session/manager_execution.go`
- Adding `PendingAttachments` to `HandleOptions` → update `backend/session/manager_execution.go` (snapshot + clear `session.pendingAttachments`, pass through both HandleMessage calls in `SendMessage`); attachments are flushed into the blackboard inside `core` (`Orchestrator.setupBlackboard`)
- Adding `PendingImages` to `HandleOptions` → update `backend/session/manager_execution.go` (snapshot + clear `session.pendingImageAttachments`, convert to `[]llm.ContentBlock` via `imageAttachmentsToContentBlocks`, pass through both `HandleMessage` calls in `SendMessage`); image blocks are injected into the context window as image content, not into the blackboard
- Adding `ReviewMode` to `HandleOptions` → thread a `reviewMode bool` through `backend/frontend_api_session.go` (`FrontendAPI.SendMessage`) + `backend/session/manager_execution.go` (`Manager.SendMessage`, both `HandleOptions` construction sites in the send goroutine); in core, `HandleMessage` sets `ReviewModeKey` so `buildSystemPrompt` renders the Code Review section (prompts `CodeReviewMode`). Also add a `, false` arg to all `Manager.SendMessage` test call sites, regenerate Wails bindings (`wails generate module`), and add the param to `frontend/src/api/chat.ts` (`sendMessage`) plus the review submit call site (`useReviewActions.handleSubmit`).
- Changing directories under `~/.c0wrk/` → update `backend/config/paths.go` (single source of truth); verify all callers use path functions, not direct `filepath.Join`
- Changing the session workspace model → keep `SessionInfo.WorkspaceBinding` the only binding carrier across the boundary; managed `.worktrees` paths come exclusively from `config.ManagedWorktreePath`, and Git-panel focus stays a `GitPanelTarget`, never a binding (ADR-080)
