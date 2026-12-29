# Data Flow

## Context

Understanding how data moves through c0wrk is essential for safely modifying any layer. This spec traces the major flows from initiation to completion.

## Request Lifecycle

A user message travels through the full stack:

```
User types message in frontend
         │
         ▼
Frontend: hooks/useMessageSender.ts → api/chat.ts sendMessage(...)
         │
         ▼
RPC: window.go.desktop.App.SendMessage(id, text, activeSkills, activeAgents, activeMCPServers, modelOverride, reasoningEffort, goal, goalBudget, e2s, reviewMode, clientSendID, workspace)
         │
         ▼
backend/frontend_api_session.go: FrontendAPI.SendMessage()
         │
         ▼
backend/session/manager_execution.go: Manager.SendMessage()
  ├─ The single-return form of Manager.SendMessageClassified(), which also
  │   returns the SendClassification (fresh / live nudge / paused resume)
  ├─ Creates/reuses Orchestrator for session
  ├─ Uses the combined emitFunc built once at Application init
  │   (backend/application.go: cfg.UIEmitFunc + session.NewEventPersister);
  │   the Manager's EventEmitter fans out to UI + persistence through it
  └─ Calls orchestrator.HandleMessage()
         │
         ▼
core/orchestrator.go: Orchestrator.HandleMessage(ctx, msg, sessionID, opts)
  │
  ├─ 0. SETUP: setupBlackboard()
  │      ├─ New task: create Blackboard via bbFactory(taskID) (PersistentBlackboard
  │      │   wraps MapBlackboard + SQLite store); set original request; flush attachments
  │      └─ Continuation (opts.TaskID set): restore Blackboard from persistence,
  │          emit MemoryRead for restored facts, reactivate task
  │
  ├─ 0b. ALTERNATIVE LOOPS (early returns, before routing):
  │      ├─ opts.E2S → runE2SLoop — the explicit-execution-state loop
  │      │   (externalized state Σ patched every turn via the e2s_step
  │      │   meta-tool, fresh one-shot [system, user] per turn; see
  │      │   specs/domains/e2s.md). Mutually exclusive with Goal.
  │      └─ opts.Goal → runGoalLoop (see specs/domains/goal-mode.md)
  │
  ├─ 1. ROUTE (routeOrContinue):
  │      ├─ Continuation fast-path: restored plan + routing → router is skipped,
  │      │   existing RoutingDecision is reused
  │      └─ Otherwise: Router.Route(ctx, msg, tools, history, skills)
  │           → RoutingDecision {domain, complexity, matchedSkills}
  │           → Emitter.Routing("conductor", domain, complexity)
  │           → Activate matched skills (skills narrow the available toolset;
             policy comes from security.groups only — ADR-024)
  │
  ├─ 1b. GOAL SUGGESTION GATE (ADR-086): on an eligible fresh plain task, after
  │      routing and before execution, an accepted goal-suggestion offer diverts
  │      the task into runGoalLoopRouted reusing THIS routing; a declined offer
  │      or a failed derivation continues on the plain Conductor path
  │
  ├─ 2. CONDUCTOR: runConductor() — a single ReAct loop owns the task end-to-end
  │      ├─ Executor drives the Conductor: LLM ↔ tool-call ↔ observe ↔ repeat
  │      ├─ Planning (declare_plan), delegation (delegate), reflection (reflect),
  │      │   and user interaction (ask_user) are TOOL CALLS inside the loop —
  │      │   NOT separate pipeline phases
  │      └─ Emitter: AssistantChunk, ToolCall, ToolResult, PlanStep, Reflection, etc.
  │
  └─ 3. RETURN: finalizeResult() → HandleResult
         {output, routingDecision, plan, blackboard, reflections, status,
          err (typed degraded cause; JSON-omitted)}
         │
         ▼
backend/session/manager_execution.go: Manager.emitTaskComplete()
  → task_complete carrying TaskCompleteData{output, success, completion,
    routingDecision, plan}; the combined emitFunc hands it to the UI callback
  → and to the EventPersister, then drains the write + token queues because
    task_complete is a terminal persistence type
         │
         ▼
Frontend: event handler receives session:${id}:task_complete
         → chatStore updates, activity indicator stops
```

## Event Flow

Events stream from backend to frontend in real-time during task execution:

```
core/Orchestrator (via Emitter interface)
         │
         ▼
backend/session/emitter.go: EventEmitter
  ├─ Formats event data as typed struct
  └─ Calls the combined emitFunc → UI emit callback + EventPersister
         │
         ▼
desktop/startup_phases.go: buildUIEmitFunc()
  ├─ Names the event session:${sessionId}:${type}
  └─ App.emitBatchedEvent → backend/event_batcher.go: EventBatcher
       (desktop glue — sessionEventBatcher/emitBatchedEvent/stopEventBatcher —
        lives in desktop/event_batcher.go)
       ├─ Coalesces transient streaming events (latest-wins, keyed by
       │   session + event type + stream discriminator)
       ├─ Barrier events (task_complete, tool_confirm, ask_user, step_limit, …)
       │   flush immediately
       ├─ Mirrors task-lifecycle events into the global sessions:changed push
       └─ Flushes one envelope → App.emit → runtime.EventsEmit
         │
         ▼
Wails runtime (IPC bridge) — envelope event name: c0wrk:events:batch
         │
         ▼
frontend: api/runtime.ts subscribe(eventName, handler)
  ├─ installBatchListener() owns the single envelope listener;
  │   dispatchEnvelope() fans each entry back out to its per-event handlers
  │   (an individually emitted event reaches the same handlers unchanged)
  ├─ useSessionEvents hook dispatches to type-specific hooks
  ├─ Type guard validates payload
  └─ Updates Zustand store (chatStore, planStore, etc.)
         │
         ▼
React re-renders affected components
```

Persistence is a **separate concern** from event emission. Task state (step results, facts, reflections) is persisted by `PersistentBlackboard` on each write. Chat messages are persisted by `FrontendAPI.SendMessage()` after the dispatch/classification returns — deliberately ordered so the `is_nudge` flag matches the actual decision (live/nudge vs fresh) and a rejected send never reaches the store. Token counts are persisted via a callback wired through `emitter.SetTokenPersist()`. The emitter itself only emits — it does not write to SQLite.

Event naming:

- Session-scoped: `session:${sessionId}:${eventType}` (e.g., `session:abc123:assistant_chunk`)
- Global: bare name (e.g., `backend:ready`, `workspace:tree_changed`)

## Configuration Flow

The load pipeline (migrations → defaults → per-section normalization → fail-closed validation), the fail-soft/fail-closed doctrine and the atomic save discipline are specified in [configuration.md](../domains/configuration.md); this section traces how the resolved config reaches the builder.

```
~/.c0wrk/config.yaml (user-edited)
         │
         ▼
backend/config/: config.Load()
  ├─ YAML parse
  ├─ Environment variable expansion (${VAR})
  └─ Apply defaults (backend/config/defaults.go)
         │
         ▼
backend/configadapter.go: ToBuilderConfig(cfg, modelProfilesCatalog, logger...)
  → Converts config.Config → core.BuilderConfig
  → Builds ProviderConfigs map from all providers (including those with no models enabled)
  → Resolves the effective model profile against the catalog
    (callers with an agent dir build it via config.LoadModelProfilesCatalog)
  → Sets DefaultModel (cross-provider, resolves to owning provider)
  → Single conversion point (all config mapping here)
         │
         ▼
core/builder.go: NewOrchestratorBuilder(builderCfg, askUserFunc, planApprovalFunc, logger)
  ├─ Synchronous: proxy client, tool registry, built-in tools, security policies
  ├─ Async initDone goroutine: LLM router, model registry, tool judge
  └─ Async mcpDone goroutine: MCP gateway (separately gated, intentionally decoupled from initDone — graceful degradation)
         │
         ▼
core/builder.go: Build() → per-session Orchestrator
  → Blocks until initDone completes (LLM router, model registry, tool judge ready)
  → Does NOT block on MCP gateway (mcpDone): MCP servers are discovered in the background; a server still connecting is simply not yet registered rather than blocking session creation
  → Creates ToolResultCache with executor.tool_result_budget.cacheTTLSeconds (per-session lifetime)
  → Converts perToolTruncation map to per-tool truncation config
```

Vector index initialization is separate from the builder pipeline:

```
desktop/startup.go: vectorLauncher.Launch() — a background goroutine started
  after emitBackendReady, and re-run by the UpdateIndexingSettings enabled hook;
  the launcher itself lives in backend/vector_launcher.go
  → backend/vector_launcher.go: vectorIndexLauncher.Launch /
    ApplyEnabledChange(enabled bool)
     ├─ vector_index.enabled false → the ONNX runtime is never loaded and every
     │   routing path fails fast with the disabled error (the RPC parks the
     │   per-root registry itself right after the hook returns)
     ├─ Load the ONNX embedder + tokenizer from disk (~500-2000ms); missing
     │   model files or a load failure → emit vector_index:status
     │   {available: false, reason}
     └─ Wire the per-root registry (ADR-081) through
        Lifecycle().SetVectorRootsFactory(factory, ready, closeEmbedder) —
        epoch-guarded in wireIfCurrent, so a superseded or disabled launch
        wires nothing and closes its own embedder
  → backend/vector_roots.go then builds one vectorindex.Manager per root on
    demand through that factory and streams vector_index:status
    (indexing → ready) for the focused root only
```

`EventBackendReady` fires without waiting for vector index or MCP gateway async init. The frontend receives projects/sessions immediately; vector search becomes available asynchronously.

## Startup Sequence

Application startup follows a phased approach. **The window is created visible — never with `StartHidden`.** Wails applies `StartHidden` by queueing a hide on the platform UI loop *after* the webview starts loading, while `OnStartup` already runs concurrently on its own goroutine. A fast backend start therefore gets its `WindowShow` calls queued ahead of that hide, the hide executes last, and the window stays withdrawn for the life of the process — a clean startup log and no window. Starting visible removes the race: Wails maps the window synchronously before its UI loop begins.

The reveals below all remain, but as idempotent safety nets rather than the moment the window appears. `OnDomReady` is the one that carries a guarantee: it fires after window setup has finished, so unlike the reveals issued from the `OnStartup` goroutine it can never be overtaken by that setup.

```
main.go:
  ├─ LoadWindowBounds(~/.c0wrk/window_state.json)
  │   └─ valid width/height + maximized state seed Wails options;
  │      missing/malformed/below-minimum dimensions use defaults
  └─ wails.Run(options.App{  // no StartHidden — see the race note above
       OnStartup:  app.Startup,
       OnDomReady: app.DomReady,   → showWindow() — post-window-setup guarantee
       OnShutdown: app.Shutdown,
       Menu: desktop.ApplicationMenu(app),  // darwin: custom app menu (appmenu_darwin.go) —
       // "About c0wrk" emits app:open_settings and the frontend opens Settings on its
       // About tab; Linux/Windows build the same frame minus the AppKit-only
       // items gated by desktop.menu_bar (Windows on, Linux off by default) —
       // nil there means NO menu bar (Wails builds no default outside darwin)
       Mac: &mac.Options{},  // darwin: non-nil is load-bearing — a nil Mac greys
       ...})                 // out the green zoom/fullscreen button (wails#5519)
  ↓
Phase 0: resolve agent directory
Phase 1: shell env + logger (<50ms)
  └─ a.installDiagnosticsSignalHandler() — SIGUSR1 → on-demand diagnostics bundle,
     armed BEFORE Phase 2 on purpose so a hung first-run install still answers
     the signal (the writer degrades its sections until the seed is published;
     specs/domains/diagnostics.md); released at the end of Shutdown
Phase 2: config + tools (parallel, up to 3-10 min on first run)
  │
  ├─ config.ResolveAndLoad() — YAML parse + env expansion + defaults
  └─ initTools()  (reconcileToolsWithSplash — ADR-100)
      ├─ a.showWindow(ctx) — idempotent safety net; the window is already
      │   visible, so this only matters if something else hid it
      ├─ Manager.NeedsInstall() — quick check (.versions + binary existence)
      ├─ if tools needed (or the check errored — unknown counts as missing):
      │     emit tool_manager:start(tools)  → frontend shows splash
      ├─ PASS 1 EnsureCriticalTools(AllowNetwork:false)  (always runs;
      │     strictly local: probes + installs from cached verified archives,
      │     no network I/O)
      ├─ all Ready → emit tool_manager:done(counts) → splash resolves;
      │     startup continues (offline steady state: zero network I/O)
      ├─ structural failure over a COMPLETE install (nothing positively
      │     missing) → emit tool_manager:done(0,0) + single runtime_error
      │     toast; no network pass, no blocking
      └─ tools not Ready / positively missing → PASS 2: BLOCKING network
            EnsureCriticalTools(AllowNetwork:true) under the splash
            ├─ per-tool progress: emit tool_manager:progress(stage,
            │   bytes_done, bytes_total, detail?, error?, tools_total) —
            │   download bytes, extract, verify (post-install probe),
            │   python_bootstrap sub-steps; every install ends in a terminal
            │   done or failed event
            ├─ emit tool_manager:done(counts) — exactly once per launch, on
            │   the deciding pass, before any fatal modal
            ├─ structural network failure → native fatal modal (error text)
            │   + quit; startup aborts
            └─ tools still not Ready → native fatal modal naming the failed
                tools + quit; startup aborts
  ↓
Phase 3: database + terminal (parallel, ~100ms)
Phase 4: stores + preload (~100ms)
Phase 5: application + frontend API (~150ms)
  ↓
emitBackendReady():
  ├─ showWindow(ctx)  (last idempotent safety net; the window is created
  │   visible and initTools already re-showed it, so this is always a no-op)
  └─ emit backend:ready
  ↓
Web access sidecar (browser mirror, ADR-101): initWebAccess — mounted right
  after emitBackendReady, only while BOTH experimental.enabled and
  web_access.enabled are on (a closed gate is a quiet Debug skip). A
  mid-session flip applies live — SetWebAccessEnabled, or the
  WebAccessService.ApplyExperimental hook fired by UpdateExperimentalFeatures
  strictly after a successful persist — no app restart (details:
  specs/domains/web-access.md)
  ↓
log "startup complete — backend ready" (with total_elapsed_ms)
  ↓
Phase 6: macOS power-state wake recovery (registerPowerWakeObserver)
  → on macOS 26 the webview render surface is left blank after a wake; the
    wake observer catches SUSPENSION, an injected hook catches DEATH
    (ADR-018, which supersedes ADR-017). A wake callback is debounced 10s
    (one wake can post both NSWorkspaceDidWake and NSWorkspaceScreensDidWake)
    and runs deferredWakeReload — re-navigates the frontend after a 1.5s
    context-cancellable delay. Non-macOS: a no-op stub
  ↓
Background goroutines (after the "startup complete — backend ready" log):
  MCP Ready notifier, vector-index launch (vectorLauncher.launch(), see the
  vector section above), update check, git auto-fetch ticker
```

**Background-vs-critical rule** (normative): new startup subsystems MUST go in a BACKGROUND phase unless they absolutely require completion before `EventBackendReady`; any change that adds >50ms to a critical phase MUST be justified in a code review comment. Per-phase timing is visible with `LOG_LEVEL=INFO`.

**Frontend state machine** during startup:
- `splash` (initial): renders `<ToolInstallSplash />` if `tool_manager:start` received, otherwise a minimal spinner
- `tool_manager:done` → `waiting_ready` (spinner with "Starting c0wrk…")
- `backend:ready` → `main` (`<AppLayout />`)

**Window and shutdown state flow:**

- `AppLayout` debounces native resize events into `PersistWindowBounds`; `desktop.App.Shutdown` performs a final best-effort geometry save before teardown.
- Shutdown first marks the session manager as shutting down, cancels in-flight task contexts, waits for their goroutines, and persists every task still `in_progress` as `paused`. Completed/failed outcomes that won the race retain their actual state.
- Pending HITL channels are resolved with their stop/abandon/cancel outcomes, vector/frontend resources and terminals are cleaned up, judge goroutines drain, and the database closes last.
- The next launch restores validated width, height, and maximized state and exposes paused tasks through normal runtime-status/resume flow.

## Tool Execution Flow

```
Executor decides to call a tool
         │
         ▼
github.com/v0lka/c0wrk/core/executor/executor.go: injects ToolResultCache into context
         │
         ▼
github.com/v0lka/c0wrk/core/executor/executor.go: calls ToolExecutor.Execute(ctx, name, input)
         │
         ▼
core/tools/registry.go: ToolRegistry.Execute(ctx, name, input)
  │
  ├─ 1. Lookup tool by name
  ├─ 2. Structural input validation (sdktools.ValidateToolInput, defense-in-depth) —
  │      reject inputs violating the tool's JSON schema: required keys, declared
  │      types, unknown keys, recursively into nested objects and array items
  ├─ 3. Disabled-tools check (No Project mode) — applies to ALL tools, including system-group
  ├─ 3b. Per-server MCP activation gate — a tool whose MCP source server sits in the
  │      task's gated set (manual mode without a mention, or disabled) fails closed
  │      here, before the system-group bypass (ADR-084)
  ├─ 3c. Delegated-subagent catalog gate (registry "Gate 2c") — a call arriving from a
  │      labeled subagent or goal-verifier context whose tool name falls outside the
  │      advertised descriptor catalog fails closed, ahead of the system-group bypass
  ├─ 4. Tool's group == system? → execute immediately, bypass policy/judge (the disabled,
  │      MCP-activation and catalog gates above still apply)
  ├─ 5. Register PostExecuteHook (deferred, runs on every non-early return path)
  ├─ 6. PreExecuteHook? → call (may block for indexing gate)
  ├─ 7. Group policy == deny? → return error result (hard block, names the group)
  ├─ 8. Attach the flowsh digest once (AttachShellAnalysisForTool), then gather safety
  │      signals: ToolJudger outcome (hard: blocklist match, a flowsh criterion, SSRF;
  │      soft: path containment, credential access) + symlink analysis (escape = hard;
  │      resolution staying inside the roots = not a concern; expansion suspicion removed — dynamic constructs are flowsh's domain, ADR-055).
  │      splitSafetyReasons folds them into at most one hard + one soft reason; the
  │      managed-worktree traversal gate joins after the fold as an independent hard
  │      canonical signal (ADR-080)
  └─ 9. Branch on the tool's GROUP policy (security.groups, ADR-024; unconfigured
         group → fail-safe user_confirm):
       ├─ allow → hard reason ⇒ smartApproveOrConfirm (Hard) — unified funnel
       │          (ADR-026) gated by the autonomy mode (security.autonomy_mode,
       │          ADR-053): strict judge consulted (hard-bias); a canonical
       │          reason (blacklist, SSRF, symlink escape, unassessable input)
       │          is backstopped to confirm even on ALLOW on the interactive
       │          paths (silent judge mode: the judge's ALLOW is final, audited),
       │          a non-canonical hard reason may be cleared by a strict ALLOW;
       │          soft reason ⇒ assisted mode may allow, else confirm; clean ⇒ execute
       ├─ deny → return error result (step 7)
       └─ user_confirm → confirmFunc() blocks until user responds
                (local_write + auto_approve_workspace_writes + Judge.Allow ⇒ execute;
                 hard reason ⇒ smartApproveOrConfirm (Hard) — same funnel +
                 canonical backstop; otherwise the autonomy gate decides:
                 assisted — strict ALLOW ⇒ execute, strict DENY ⇒ terminate
                 (audited), anything else ⇒ confirm; standard ⇒ plain confirm;
                 silent ⇒ terminal execute-or-deny; the opt-in
                 user_confirm: escalate may instead open the card)
                │
                ▼ (if confirmed)
         tool.Execute(ctx, input)
                │
                ▼
         ToolResult {Content, IsError}
                │
                ▼ (back in executor)
github.com/v0lka/c0wrk/core/executor/executor.go: cache + two-stage truncation
  │
  ├─ Skip if tool is non-cacheable (c0wrk executor defaults: tool_result_read, finish, batch, etc.; extended via AddNonCacheableTools)
  ├─ Store full result in ToolResultCache; key is a short hash — the shortest unique prefix (from 4 chars) of SHA256(toolName + "\x00" + content)
  │    ├─ File-backed entries (file tools): hash is SHA256(toolName + "\x00" + filePath + "\x00" + mtime + "\x00" + size) — derived from file metadata, not content
  │    └─ Metadata: file path+mtime+size (file tools) or TTL (MCP tools)
  ├─ Stage 1: Apply per-tool line/byte truncation (configurable per tool)
  │    └─ Append fragmentation nudge with hash: "[truncated... tool_result_read(hash=...)]"
  └─ Stage 2: Apply ToolResultBudget (token-based hard cap)
```

## Blackboard Flow

The Blackboard is shared state for the Conductor loop (plan steps from `declare_plan`, delegated subagent outputs, facts, and reflections all live here):

```
Orchestrator.HandleMessage()
  │
  ├─ Creates Blackboard via bbFactory(taskID)
  │   (PersistentBlackboard wraps MapBlackboard + SQLite store)
  │
  ├─ Conductor stores plan on Blackboard (via declare_plan tool call)
  │
  ├─ Each plan step (executed inline or via a delegated subagent):
  │   ├─ Reads dependency outputs: bb.GetStepResult(depID)
  │   ├─ Writes own result: bb.SetStepResult(stepID, output, err, steps)
  │   └─ Stores facts: bb.StoreFact(fact)
  │
  ├─ reflect tool reads: bb.GetAllStepResults(), bb.GetReflections()
  │
  └─ Final: bb.SetFinalResult(output)  (in-memory only — does not persist)
       → bb.CompleteTask(attemptCount) persists final output + task completion to SQLite (PersistCompletion)
```

## Invariants

- Every user message passes through the full stack (no shortcuts from frontend to core)
- Chat-visible (and resume-critical) events are both persisted AND emitted to frontend (dual write); transient UI-state events (`session_tokens`, `attachments:changed`, `goal_progress`, pin/archive toggles) are emit-only and intentionally not persisted (see `backend/session/event_persister.go`)
- Config changes require explicit reload (no hot-watching of config file)
- Blackboard is created per-task, never shared across tasks
- Async init in builder (LLM router, model registry, tool judge — gated by `initDone`) MUST complete before any Build() call returns; MCP gateway init (`mcpDone`) is intentionally decoupled and does NOT block Build() or session restore
- Native window geometry is saved on debounced resize and final shutdown; only dimensions at or above the minimum usable size are restored
- Graceful application shutdown converts each still-running `in_progress` task into a persisted `paused` checkpoint after its execution goroutine stops

## Anti-Patterns

### ❌ Frontend bypassing the backend

The data flow requires all requests to go through Wails RPC → backend → core (which consumes fl1nt primitives). Skipping layers breaks security, event tracking, and session isolation.

### ❌ Bypassing config adapter

Never read `config.yaml` directly from core or fl1nt packages. All config flows through `backend/configadapter.go → core.BuilderConfig`. Adding a field to config requires updates to all three layers.

### ❌ Emitting events without persisting

Every piece of task state must be both emitted to the frontend for live updates AND persisted to SQLite for resume. Event emission (via EventEmitter) handles the frontend channel; persistence happens through PersistentBlackboard (step results, facts), SessionStore (messages, tokens), and TaskStore (task lifecycle). Adding a new event that carries resume-critical data requires adding corresponding persistence logic.

### ❌ Sharing Blackboard across tasks

The Blackboard is per-task, lifecycle-tied to a single `HandleMessage()` invocation. Reusing a Blackboard across tasks corrupts step dependency resolution and reflection data.

### ❌ Tight coupling between frontend stores and event format

Stores should depend on the semantic meaning of events, not the raw payload structure. If an event payload changes, only the event handler hook should need updating — not the store or the component that renders it.

### ❌ Blocking the UI thread for backend RPCs

All Wails RPC calls return Promises. Never `await` in the component render path; always dispatch async state updates through hooks that set loading flags.

## Related Specs

- [domains/orchestration/README.md](../domains/orchestration/README.md) - Orchestration cycle details
- [contracts/event-catalog.md](../contracts/event-catalog.md) - Complete event reference
- [contracts/backend-core.md](../contracts/backend-core.md) - Config adapter details
