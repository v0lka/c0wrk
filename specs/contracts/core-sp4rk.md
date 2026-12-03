# Contract: Core <-> sp4rk

> **Status**: Boundary rule superseded by [ADR-008](../decisions/008-backend-sp4rk-direct-import.md). The interface tables below remain valid — `core/`, `backend/`, and `desktop/` all consume these types directly (no aliases).
>
> **fl1nt extraction ([ADR-140](../decisions/140-fl1nt-extraction.md), release window №1)**: the **primitive** packages — the agent-loop types and interfaces, `llm`, `tools` (incl. `builtins`, `websearch`, `mcp`), `memory`, and the leaf libraries (`pathutil`, `safeio`, `strutil`, `sysproc`, `appendcodec`, `ignore`, `security`, `prompt`, `oneshot`, `skills`, `agents`) — live in the standalone module **`github.com/v0lka/fl1nt`** and are imported from there directly by every c0wrk layer. The tables below mark each package **fl1nt (primitive)** or **sp4rk (engine — stays until Ф3)**. sp4rk's `agent` package keeps a temporary source-compatibility bridge (`agent/fl1nt.go`) for the historical `agent.*` spellings, retired at the next breaking release; c0wrk imports the primitives from `fl1nt/agent` directly and uses `sp4rk/agent` only for engine material (executor, subagents).

## Boundary Rule

`core/`, `backend/`, and `desktop/` all import sp4rk packages directly. No convenience re-export layers exist. See ADR-008.

sp4rk (module `github.com/v0lka/sp4rk`) lives in its [own repository](https://github.com/v0lka/sp4rk) and is a separate Go module (per ADR-015). The root module (`github.com/v0lka/c0wrk`) depends on it as a normal external dependency (`require github.com/v0lka/sp4rk`, no `replace` directive). The module boundary provides compile-time enforcement of the import prohibition: the sp4rk module cannot import `core/`, `backend/`, or `desktop/`. External consumers can import `github.com/v0lka/sp4rk` independently.

fl1nt (module `github.com/v0lka/fl1nt`, [own repository](https://github.com/v0lka/fl1nt)) follows the same rules (ADR-140): a pinned external dependency of both c0wrk and sp4rk (`require github.com/v0lka/fl1nt`, no `replace` directive), direct imports from every c0wrk layer under the ADR-008 no-alias rule, and it never imports `sp4rk`, `flowsh` or `c0wrk` — the dependency direction is c0wrk → sp4rk → fl1nt and c0wrk → fl1nt. sp4rk's primitives all arrive from fl1nt; its `agent` package re-exports the historical agent-loop spellings through a temporary alias bridge (`agent/fl1nt.go`) that is deleted at the next breaking release.

## Interfaces

### Consumed from `github.com/v0lka/fl1nt/agent` (primitives — direct imports)

| Interface / Type       | Package                          | Consumed By                                  | Purpose                               |
| ---------------------- | -------------------------------- | -------------------------------------------- | ------------------------------------- |
| `LLMCaller`            | github.com/v0lka/fl1nt/agent     | core/orchestrator, github.com/v0lka/sp4rk/planner | LLM call interface                    |
| `ToolExecutor`         | github.com/v0lka/fl1nt/agent     | core/orchestrator                            | Tool execution interface              |
| `CompactionStrategy`   | github.com/v0lka/fl1nt/agent     | core/builder (context factory resolves it via `memory.NewCompactionStrategy`) | Memory compaction                     |
| `Events`               | github.com/v0lka/fl1nt/agent     | core/types (embedded in Emitter)             | Lifecycle event hooks                 |
| `ContextManager`       | github.com/v0lka/fl1nt/agent     | core/types (extended)                        | Context window management             |
| `HITLHandler`          | github.com/v0lka/fl1nt/agent     | core/orchestrator config                     | Human-in-the-loop handler (OnStepLimit + OnToolCall) |
| `Step`                 | github.com/v0lka/fl1nt/agent     | core/conductor, core/orchestrator, core/persistent_blackboard, core/unit_sink, backend/session | Single ReAct iteration (incl. IsUntrusted flag) |
| `CircuitBreakerConfig` | github.com/v0lka/fl1nt/agent     | core/orchestrator                            | Circuit breaker thresholds            |
| `ToolResultBudget`     | github.com/v0lka/fl1nt/agent     | core/orchestrator                            | Tool result truncation (Stage 2)     |
| `ToolResultCache`      | github.com/v0lka/fl1nt/agent     | core/orchestrator, core/builder              | Full result cache keyed by short hash |
| `ToolTruncationConfig` | github.com/v0lka/fl1nt/agent     | core/orchestrator config                     | Per-tool Stage 1 truncation limits   |
| `ToolCacheMeta`        | github.com/v0lka/fl1nt/agent     | github.com/v0lka/sp4rk/agent (executor)      | Cache entry metadata (paths, mtime)  |
| `TodoItem`             | github.com/v0lka/fl1nt/agent     | core/types (adapter)                         | Step todo item                        |
| `Step.UserNudge`           | github.com/v0lka/fl1nt/agent     | backend/session (`tryContinueInterruptedTask`) | User message appended to a resumed trajectory; rendered as a `{role:user}` turn |
| `agent.DefaultToolCallTimeoutExemptTools` | github.com/v0lka/fl1nt/agent | sp4rk agent (executor construction); documented in `backend/config` (field doc, prose) | Sorted copy of the built-in exempt set — ask_user, declare_plan, execute_plan, propose_goal, delegate, wait, wait_for_one, wait_for_all; the default of `timeouts.toolCallTimeoutExemptTools` (nil knob = this set, resolved inside sp4rk at executor construction; the knob is deliberately never materialized into config.yaml, so a save cannot freeze the default). The three wait names in it are documentation, not load-bearing: they stay exempt even under a replaced or cleared set (`alwaysExemptWaitTools`) |
| `ErrToolTimeout`, `DefaultToolCallTimeout` | github.com/v0lka/fl1nt/agent | `ErrToolTimeout`: core/e2s (`tool_watchdog.go` re-exports it as `e2s.ErrToolTimeout`); `DefaultToolCallTimeout`: backend/configadapter | Ceiling sentinel + recommended default surfaced to config |

### Consumed from `github.com/v0lka/sp4rk/agent` (engine — stays until Ф3)

| Interface / Type       | Package                          | Consumed By                                  | Purpose                               |
| ---------------------- | -------------------------------- | -------------------------------------------- | ------------------------------------- |
| `Executor.AddNonCacheableTools` | github.com/v0lka/sp4rk/agent | core/conductor                          | Extends the non-cacheable tool set with consumer-specific meta-tools (delegate, declare_plan, reflect, etc.) |
| `WithResumeSteps` (Option) | github.com/v0lka/sp4rk/agent     | core/conductor (`buildSubAgentTask`)         | Seeds prior ReAct steps into the Executor so the step counter resumes from `len(steps)+1` and the full trajectory syncs to the TrajectoryStore |
| `Executor.SetToolCallTimeout` | github.com/v0lka/sp4rk/agent  | core/conductor (`configureExecutor`)         | Per-tool-call wall-clock ceiling on every subagent executor; the main executor rides `ConductorConfig.ToolCallTimeout`; `0` disables |
| `Executor.SetToolCallTimeoutExempt` | github.com/v0lka/sp4rk/agent | core/conductor | Replaces the ceiling's exempt tool-NAME set wholesale; threaded from `timeouts.toolCallTimeoutExemptTools` (subagent executors). The wait tools are exempt unconditionally (`alwaysExemptWaitTools`) regardless of the set |

### Consumed from `github.com/v0lka/sp4rk/orchestration` (engine — stays until Ф3)

| Interface / Type   | Package                              | Consumed By                                   | Purpose                    |
| ------------------ | ------------------------------------ | --------------------------------------------- | -------------------------- |
| `Reflector`        | github.com/v0lka/sp4rk/orchestration | core/reflector_adapter (the `agent/reflector.Reflector` it builds satisfies this interface) | Failure analysis interface |
| `Blackboard`       | github.com/v0lka/sp4rk/orchestration | core/types (direct)                           | Shared task state          |
| `Conductor`       | github.com/v0lka/sp4rk/orchestration | core/conductor (`RunConductor`)               | DAG execution engine (built via `orchestration.NewConductor(cfg ConductorConfig)`) |
| `StepSeedable`     | github.com/v0lka/sp4rk/orchestration | core/conductor                                | Optional `ContextManager` capability (`SeedSteps`) used to resume an executor from a checkpoint |
| `ConductorConfig.ResumeSteps` | github.com/v0lka/sp4rk/orchestration | core/orchestrator (`runConductor`)    | Prior ReAct steps seeded into the ContextManager + Executor on resume |
| `ConductorConfig`  | github.com/v0lka/sp4rk/orchestration | core/conductor (`RunConductor`)           | Engine configuration (incl. `ToolCache`, `PerToolTruncation`, `NonCacheableTools`, `ResumeSteps`) |
| `ConductorConfig.NonCacheableTools` | github.com/v0lka/sp4rk/orchestration | core/conductor | Lists consumer-specific non-cacheable tool names passed to the sp4rk Conductor's executor |
| `ConductorConfig.ToolCallTimeout` | github.com/v0lka/sp4rk/orchestration | core/conductor | Per-tool-call ceiling threaded to the main and every subagent executor (`0` disables) |
| `ConductorConfig.ToolCallTimeoutExemptTools` | github.com/v0lka/sp4rk/orchestration | core/conductor | Exempt tool-name set for the main executor's ceiling (nil = sp4rk's built-in default set; non-nil — possibly empty — replaces it wholesale; the wait tools stay exempt regardless via sp4rk's `alwaysExemptWaitTools`) |
| `Plan`, `PlanStep` | github.com/v0lka/sp4rk/orchestration | core/types, core/conductor, core/plan_serializer | Plan data structures       |
| `Reflection`       | github.com/v0lka/sp4rk/orchestration | core/types (direct)                           | Reflector output           |
| `PruningOverride`  | github.com/v0lka/sp4rk/orchestration | core/orchestrator (`ContextManagerFactory`), core/conductor (`adaptContextFactory`), core/builder | Per-step pruning config    |
| `StepDumpTracker`  | github.com/v0lka/sp4rk/orchestration | core/orchestrator, core/builder, backend/session | Per-step LLM dump file manager |

### Consumed from `github.com/v0lka/fl1nt/llm` (primitives — direct imports)

| Interface / Type  | Package                       | Consumed By                         | Purpose                |
| ----------------- | ----------------------------- | ----------------------------------- | ---------------------- |
| `Provider`        | github.com/v0lka/fl1nt/llm    | core/builder (via Router)           | LLM provider interface |
| `Router`          | github.com/v0lka/fl1nt/llm    | core/builder                        | Multi-provider routing |
| `ModelRegistry`   | github.com/v0lka/fl1nt/llm    | core/builder, core/orchestrator, core/conductor, core/visionresolver | Model metadata         |
| `TokenCounter`    | github.com/v0lka/fl1nt/llm    | core/builder (passed to sp4rk)      | Token counting         |
| `TrackingCaller`  | github.com/v0lka/fl1nt/llm    | core/orchestrator, core/conductor   | Usage tracking wrapper |
| `Message`         | github.com/v0lka/fl1nt/llm    | core/orchestrator, core/conductor, core/builder | LLM message type       |
| `ChatRequest`     | github.com/v0lka/fl1nt/llm    | core/builder, core/e2s, core/prompt_suggest, core/goal_suggest | LLM request            |
| `ChatRequest.ReasoningEffort` | github.com/v0lka/fl1nt/llm | core/orchestrator config       | Reasoning level (a plain `string` field, not a named type) |
| `ModelMetadata`   | github.com/v0lka/fl1nt/llm    | core/builder, core/conductor, core/systemprompt | Model capabilities     |

### Consumed from `github.com/v0lka/fl1nt/tools` (primitives — direct imports)

| Interface / Type       | Package                        | Consumed By                    | Purpose                                        |
| ---------------------- | ------------------------------ | ------------------------------ | ---------------------------------------------- |
| `Tool`                 | github.com/v0lka/fl1nt/tools   | core/tools (embedded registry) | Tool interface (incl. IsUntrusted())          |
| `BaseTool`             | github.com/v0lka/fl1nt/tools   | core/tools (every c0wrk tool constructor), MCP tools | Base impl with `Untrusted` and `ToolGroup` fields |
| `builtins.GlobLimits`, `DefaultGlobLimits`, `NewGlobToolWithLimits`, `NewGlobToolWithLimitsOverride` | github.com/v0lka/fl1nt/tools/builtins | core/tools (`RegisterBuiltinTools`), backend/configadapter | Bounded glob walk (entries / results / wall-clock); `NewGlobToolWithLimits` substitutes defaults for a completely zero `GlobLimits`, `NewGlobToolWithLimitsOverride` honours it verbatim |
| `ContentBackedReader`  | github.com/v0lka/fl1nt/tools   | core/tools (`read_file_doc.go`) | Optional interface; `IsContentBacked` opts document-format `read_file` reads into content-backed caching |
| `ToolRegistry`         | github.com/v0lka/fl1nt/tools   | core/tools (embedded)          | Tool store; SDK `Execute` adds pre-dispatch input validation + policy enforcement (shadowed by the core wrapper) |
| `ValidateToolInput`    | github.com/v0lka/fl1nt/tools   | core/tools (registry Gate 1 in `Execute`/`ExecuteUnattended`), core/e2s (pre-dispatch action-args validation) | Recursive structural tool-input validator (closed-set schemas, fail-open on unmodeled constructs) |
| `ToolRegistry.ListFiltered` | github.com/v0lka/fl1nt/tools | core/orchestrator              | Method on `ToolRegistry` — `ListFiltered(excludeNames map[string]bool) []ToolDescriptor`; filtered tool listing (e.g., exclude disabled tools) |
| `ToolDescriptor`       | github.com/v0lka/fl1nt/tools   | core/orchestrator, core/conductor, core/types | Tool metadata                                 |
| `ToolPolicy`           | github.com/v0lka/fl1nt/tools   | core/tools                     | Policy enum                                   |
| `ToolResult`           | github.com/v0lka/fl1nt/tools   | core/tools                     | Execution result                              |
| `ConfirmFunc`          | github.com/v0lka/fl1nt/tools   | core/tools, backend, desktop   | User confirmation callback                    |
| `ConfirmationRequest`  | github.com/v0lka/fl1nt/tools   | core/tools, backend, desktop   | Confirmation request payload                  |
| `ConfirmationResponse` | github.com/v0lka/fl1nt/tools   | core/tools, backend, desktop   | Confirmation response enum (`ConfirmAllowOnce`, `ConfirmDeny`, `ConfirmDenyAndStop`) |
| `ToolJudger`           | github.com/v0lka/fl1nt/tools   | core/tools, github.com/v0lka/fl1nt/tools/mcp | Tool self-judging interface                   |
| `StripParamsFromSchema` | github.com/v0lka/fl1nt/tools  | host-supplied `mcp.GatewayConfig.SchemaSanitizer` hook — c0wrk leaves it nil, so MCP schemas pass through unmodified | Strips auto-injected params (e.g. `project`) from MCP tool input schemas |
| `FileCoherenceChecker` | github.com/v0lka/fl1nt/tools   | backend/session (`file_coherence.go`, implemented by `FileCoherenceTracker`; injected via `sdktools.WithCoherence`) | Cross-session file conflict detection          |
| `FileSig`              | github.com/v0lka/fl1nt/tools   | backend/session (`file_coherence.go`) | File signature (mtime + size) for coherence    |
| `CoherenceConflict`    | github.com/v0lka/fl1nt/tools   | backend/session (`file_coherence.go`) | Conflict record with session and timing detail |

AskUser types (`AskUserFunc`, `AskUserRequest`, `AskUserResponse`, `AskUserQuestion`, `AskUserAnswer`, `AskUserOption`) moved to `core/tools/` as c0wrk-specific UI types. The `ask_user` tool implementation also lives in `core/tools/askuser.go`.

### Consumed from `core/proxy`

Proxy configuration moved from sp4rk to core/ per architectural extraction (c0wrk-specific infrastructure).

| Interface / Type | Package    | Consumed By                                      | Purpose                              |
| ---------------- | ---------- | ------------------------------------------------ | ------------------------------------ |
| `Config`         | core/proxy | core/builderconfig, backend/configadapter        | HTTP proxy settings (URL, bypass, TLS certs, env vars) |
| `BuildTransport` | core/proxy | `proxy.BuildClient` (same package)             | Build proxy-configured `*http.Transport`     |
| `BuildClient`    | core/proxy | core/builder, core/updater, backend/frontend_api_provider_auth, backend/frontend_api_updater | Build proxy-configured `*http.Client`         |
| `SetEnvVars`     | core/proxy | core/builder (on SetGlobalEnv opt-in)            | Export `HTTP_PROXY`/`HTTPS_PROXY`/`NO_PROXY`/`SSL_CERT_DIR` for child processes |
| `ClearEnvVars`   | core/proxy | core/builder (on proxy disable)                  | Remove proxy environment variables            |
| `MaskURL`        | core/proxy | backend/frontend_api_config                      | Mask proxy URL password for UI display        |

### Consumed from `github.com/v0lka/fl1nt/memory` (primitives — direct imports)

| Interface / Type | Package                         | Consumed By                      | Purpose                        |
| ---------------- | ------------------------------- | -------------------------------- | ------------------------------ |
| `ContextWindow`  | github.com/v0lka/fl1nt/memory   | core (via ContextManagerFactory) | Token tracking + compaction (implements `StepSeedable.SeedSteps` for resume)    |
| Strategy impls   | github.com/v0lka/fl1nt/memory   | core/builder (wired in factory)  | Sliding, summary, hierarchical |

## Imports Pattern

All layers above sp4rk/fl1nt import source packages directly, e.g.:

```go
// desktop/startup_phases.go
import "github.com/v0lka/fl1nt/agent"   // → agent.HITLHandler, agent.StepLimitDeny, ...
import "github.com/v0lka/fl1nt/safeio"  // → safeio hardened I/O
import sdktools "github.com/v0lka/fl1nt/tools" // → sdktools.ConfirmFunc, ...
import "github.com/v0lka/c0wrk/core/tools" // → coretools.AskUserFunc, coretools.WithNoProject

// backend/configadapter.go
import "github.com/v0lka/c0wrk/core/proxy"      // → proxy.Config, proxy.MaskURL
// backend/frontend_api_config.go
import "github.com/v0lka/c0wrk/core/proxy"      // → proxy.MaskURL (for UI display)
// backend/application.go
import "github.com/v0lka/fl1nt/agent"       // → agent.HITLHandler
import sdktools "github.com/v0lka/fl1nt/tools"      // → sdktools.ConfirmFunc, sdktools.EnvInfo, ...
import "github.com/v0lka/fl1nt/tools/mcp"  // → mcp.ServerStatus
import "github.com/v0lka/sp4rk/orchestration" // → orchestration (engine)
import "github.com/v0lka/c0wrk/core/tools"       // → coretools.AskUserFunc
```

## Initialization

`core/builder.go` → `NewOrchestratorBuilder`:

1. Creates the `core/tools.ToolRegistry` wrapper (`coretools.NewToolRegistry()`), which embeds a `github.com/v0lka/fl1nt/tools.ToolRegistry` built by `sdktools.NewToolRegistry()`. MCP tool input schemas reach the model unsanitized — `configToGatewayConfig` leaves `mcp.GatewayConfig.SchemaSanitizer` nil; OpenAI-compatible schemas are sanitized by the provider via `llm.SanitizeSchemaForOpenAI`
2. Registers built-in tools through `core/tools.RegisterBuiltinTools` (`core/tools/builtin_registration.go`) — the `github.com/v0lka/fl1nt/tools/builtins` constructors plus the c0wrk-specific tools — then registers `skills.NewReadSkillResourceTool`, then maps `BuilderConfig.Security.Groups` onto `sdktools.ToolPolicy` values with `applySecurityPolicies` (the reserved `system` group is skipped, so it bypasses policy)
3. Starts MCP gateway (async)
4. `Build()` creates the per-session `agent.ToolResultCache` from `BuilderConfig.Executor.ToolResultBudget.CacheTTLSeconds` and passes per-tool truncation to orchestrator config
5. Creates a `github.com/v0lka/fl1nt/llm.Router` with providers (async)
6. `Build()` creates per-session `Orchestrator` which internally builds a `github.com/v0lka/sp4rk/orchestration.Conductor` (via `core/conductor.go` `RunConductor` → `orchestration.NewConductor(cfg)`)

## Adapter Pattern

Core bridges c0wrk-specific configuration into sp4rk engine components via small factory/adapter functions:

- `newCoreRouter` (`core/router_adapter.go`) — builds a `github.com/v0lka/sp4rk/agent/router.Router` wired with the c0wrk routing system prompt and AGENTS.md context sections.
- `newCoreReflector` (`core/reflector_adapter.go`) — builds a `github.com/v0lka/sp4rk/agent/reflector.Reflector` wired with the c0wrk reflection system prompt.
- `adaptContextFactory` (`core/conductor.go`) — adapts core's `ContextManagerFactory` (returns a core `ContextManager`) to `github.com/v0lka/sp4rk/orchestration.ContextManagerFactory` (returns an `agent.ContextManager`).
- `core.Emitter` needs **no adapter**: it embeds `agent.Events` directly and is passed to the engine Conductor (which accepts `agent.Events`).

> The plan-execute-reflect pipeline — including `Planner.Plan()`, the `plannerSp4rkAdapter`, and the `emitterEventsAdapter` — was removed in [ADR-012](../decisions/012-conductor-orchestration-pipeline.md). The Conductor now plans via the LLM + `declare_plan`; `Plan`/`PlanStep` survive only as DAG library types, consumed by `core/conductor.go` (`conductorPublisher.Publish`, `planStepsWellFormed`, the plan wave loop) and `core/plan_serializer.go` — c0wrk imports neither `github.com/v0lka/sp4rk/planner` nor `orchestration.FindReadySteps`.

## Data Flow Across Boundary

> The `Form` column follows the tables above: `llm.*`, `tools.*` and the memory/context types are **fl1nt primitives**; the orchestration, plan and lifecycle rows are **sp4rk engine**. The runtime flows themselves are unchanged by the extraction — the sp4rk executor and Conductor still mediate every flow, now consuming the primitives from fl1nt.

| Data                    | Direction     | Form                                                |
| ----------------------- | ------------- | --------------------------------------------------- |
| LLM request             | core → sp4rk  | `llm.ChatRequest` via `Router.Call()`               |
| LLM response            | sp4rk → core  | `llm.ChatResponse`                                  |
| Tool execution request  | core → sp4rk  | `tools.Tool.Execute()`                              |
| Tool result             | sp4rk → core  | `tools.ToolResult`                                  |
| Tool cache store        | sp4rk → sp4rk | `ToolResultCache.Store(name, content, meta)` — returns a short hash (git-style abbreviated SHA256 prefix, unique per session) |
| Tool cache lookup       | sp4rk ← sp4rk | `tool_result_read(hash, start_line, num_lines)` — fragment (hash is the short hash, full hash, or any unique prefix) |
| File coherence state    | sp4rk ↔ core  | `FileCoherenceChecker` (injected via context)       |
| Compaction trigger      | core → sp4rk  | `CompactionStrategy.Compact()`                      |
| Compacted messages      | sp4rk → core  | `[]llm.Message`                                     |
| Plan structure          | sp4rk → core  | `orchestration.Plan` (direct)                       |
| Orchestration lifecycle | core → sp4rk  | `core.Emitter` (embeds `agent.Events`; passed directly to the engine) |
| Blackboard state        | sp4rk ↔ core  | `orchestration.Blackboard` (direct, shared)         |
| Context window status   | sp4rk → core  | `ContextManager.FillPercent()` / `AvailableTokens()` / `OutputLimit()` |
| CompactionResult        | sp4rk → core  | `CompactionResult{BeforePercent, AfterPercent}` (no `Strategy` field) |

## Error Propagation

- sp4rk errors bubble up through core as-is (no re-wrapping at this boundary)
- Core adds context when the error's origin is ambiguous: `fmt.Errorf("routing failed: %w", err)`
- sp4rk never returns core-specific error types

## Breaking Change Checklist

- If you modify a `github.com/v0lka/sp4rk/orchestration` interface → update `core/orchestrator.go` (`ContextManagerFactory`) and the `adaptContextFactory` adapter in `core/conductor.go`
- If you add a field to `github.com/v0lka/sp4rk/orchestration.ConductorConfig` → update `RunConductor` in `core/conductor.go`
- If you modify `github.com/v0lka/fl1nt/agent.Events` → update `core.Emitter` interface AND `noopEmitter`
- If you change the `github.com/v0lka/fl1nt/tools.Tool` interface → update `github.com/v0lka/fl1nt/tools/mcp/mcptool.go`, ALL builtins, AND all test mocks implementing `Tool`
- If you add a new sp4rk or fl1nt type that backend or desktop needs → import directly from the source package
- If you modify `github.com/v0lka/fl1nt/tools.FileCoherenceChecker` → update the `FileCoherenceTracker` implementation in `backend/session/file_coherence.go`
- If you change path-containment context helpers (`SessionRoots`, `WithAllowedRoots`/`AllowedRootsFrom`, `AllPathsInSessionRoots`, `WithWorkspacePath`/`WithWorkspacePathNoProbe`, `WithTempDir`, `WithCoherence`) → update `core/tools/registry_symlink.go` and `core/tools/registry_worktrees.go` (session-root containment), `backend/session/manager_execution.go` (context injection), and the security-model spec
- If you change `IsUntrusted()` semantics → update ALL built-in tool registrations (`github.com/v0lka/fl1nt/tools/builtins/*.go`) AND `github.com/v0lka/fl1nt/security/wrap.go`

## Related Specs

- [sp4rk agent-execution contract](https://github.com/v0lka/sp4rk/blob/main/specs/contracts/agent-execution.md) - canonical contract for what an embedding application provides (events, HITL, ToolExecutor)
- [sp4rk tools contract](https://github.com/v0lka/sp4rk/blob/main/specs/contracts/tools.md) - canonical `Tool`/`ToolRegistry`/`ToolPolicy`/`ToolJudger` definitions — carries a **moved to fl1nt** pointer (the definitions live in `github.com/v0lka/fl1nt/tools`; full spec transfer is Ф5)
- [sp4rk llm-providers contract](https://github.com/v0lka/sp4rk/blob/main/specs/contracts/llm-providers.md) - canonical `Provider`/`Router`/`ModelRegistry` definitions — carries a **moved to fl1nt** pointer (the definitions live in `github.com/v0lka/fl1nt/llm`; full spec transfer is Ф5)
- [ADR-008](../decisions/008-backend-sp4rk-direct-import.md) - backend may import sp4rk directly
- [ADR-015](../decisions/015-sp4rk-external-module-dependency.md) - sp4rk as an external module dependency
