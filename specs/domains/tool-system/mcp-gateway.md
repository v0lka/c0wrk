# MCP Gateway

## Role

c0wrk wires fl1nt's MCP (Model Context Protocol) gateway into the orchestration builder: it starts configured MCP servers at startup, discovers their tools, and registers them into the core tool registry. The `Gateway`, `Server`, and `mcp.Tool` lifecycle, transports, and schema sanitization are **fl1nt** primitives — see [the fl1nt mcp-gateway spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/mcp-gateway.md).

## Key Files

- `core/builder.go` — `NewOrchestratorBuilder` starts the gateway in `runMCPInit()` (a dedicated goroutine, gated by `mcpDone`, decoupled from `runAsyncInit`) and registers discovered tools into the core registry
- `core/builder_mcp.go` — `ReconfigureMCP` / `StopGateway` (both guarded by `mcpStopping`), `configToGatewayConfig` (the both-contexts-`disabled` dial skip and the stdio PATH composition) with `composeStdioPATH`, and `mcpServerModesFromConfig` (the builder's immutable mode snapshot)
- `backend/frontend_api_mcp.go` — `GetMCPStatus` (live per-server status; `isMCPStartupPlaceholder` suppresses the config merge behind the synthetic `_gateway` entry) / `GetMCPMentionableServers` / `UpdateMCPServers` (persist config + hot-reload, which calls `OrchestratorBuilder.ReconfigureMCP`) / `GetMCPPathExtensions` / `UpdateMCPPathExtensions` (persist + hot-reload, same topology rule) surface for the frontend MCP management UI
- `backend/config/mcp_mode.go` — the shared `auto`/`manual`/`disabled` enum, the legacy `mcp.servers.<name>.mode` fold, load normalization and the strict save gate
- `backend/config/mcp_path.go` — the `mcp.path_extensions` gates: load normalization (fail-soft: trim, drop empty/duplicate, warn + drop separator-bearing entries) and the fail-closed Save gate (also refuses surrounding whitespace)
- `backend/config/mcp_timeout.go` — `timeout` / `call_timeout` parsing, fallback resolution and the load-warning channel
- `backend/config/mcp_mrtr.go` — the `mcp.mrtr` validation and resolvers: load fail-soft (warn + reset), the fail-closed Save gate, and the shared `core/mcpinput` bounds
- `backend/config/mcp_tasks.go` — the `mcp.tasks` validation and resolver (the `mcp_mrtr.go` twin): load fail-soft, the fail-closed Save gate, the same shared bounds
- `core/mcpinput/limits.go` — the numeric bounds shared across the layer boundary (the shared-ceiling doctrine): MRTR elicitation (15m / 3 round-trips, [1s, 24h] / [1, 10] — the 10 mirroring fl1nt's clamp) and the task channel (30m default, [1m, 24h])
- `desktop/startup_phases.go` — `buildMCPInputCallback`: the mcp_input bridge (the ask-user callback shape, host-bound `input_timeout`)
- `desktop/event_handlers.go` — `handleMCPInputResponse`: the answer path (delete-before-deliver, hitlwire validation, `hitl_resolved` convergence)
- `core/orchestrator_mcp_prepare.go` — synchronous durable intent preparation before send/resume execution
- `core/orchestrator_mcp.go` — session-kind context resolution, per-context mode projection, and the gated set
- `core/tools/mcp_gate.go` — `WithGatedMCPServers` / `GatedMCPServersFromContext`: the gated-complement carrier consulted by dispatch Gate 2b
- `core/orchestrator_capabilities.go` — the skill/agent half of the same per-entry capability-snapshot machinery (`attachCapabilitySnapshots`, the mention filters); the MCP projection the gate consumes lives in `core/orchestrator_mcp.go`
- `backend/session/persistence_mcp.go` — transactional monotonic name union and ordered load; adapter and fork preserve task ownership
- `core/tools/registry.go` — exposes the wrapped fl1nt `ToolRegistry` (via `r.ToolRegistry`) on which the fl1nt gateway registers MCP tools (see below)

Engine files (`github.com/v0lka/fl1nt/tools/mcp/gateway.go` `Gateway`, `server.go` `Server`, `mcptool.go` `mcp.Tool`) are documented in [the fl1nt mcp-gateway spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/mcp-gateway.md).

## c0wrk Wiring

### Lifecycle

```
NewOrchestratorBuilder()
│
├─ runMCPInit() (dedicated goroutine, gated by mcpDone; decoupled from initDone):
│   └─ mcp.StartGateway(ctx, cfg, b.registry.ToolRegistry, …)  // Connect + DiscoverTools + RegisterTools (RegisterWithSourceCategory with SourceCategoryMCP; partial failure = non-fatal)
│
├─ Application running...
│   ├─ Tool execution: mcp.Tool.Execute() → server.CallTool(name, input)
│   └─ UpdateMCPServers() → persist + ReconfigureMCP → gateway.Reconfigure (atomic: unregister old, stop, start new)
│
└─ Shutdown:
    └─ StopGateway() → gateway.Stop() → close all server connections
```

`EventBackendReady` fires without waiting for the MCP gateway's async init; MCP tools become available asynchronously. The dedicated `EventMCPReady` (`mcp:ready`) event fires once the startup goroutine completes (success or failure).

`StopGateway` bounds its wait for an in-flight startup: it aborts the startup goroutine (cancelling its context), which stops the not-yet-published gateway it owns and joins within a short grace — so a quit during the first seconds of startup neither stalls the shutdown thread nor leaves MCP server processes orphaned. Once the stop decision is made, no gateway is published or reconfigured (`mcpStopping` guards both, and a stopped `mcp.Gateway` refuses `Reconfigure`).

### Registration into the Core Registry

MCP tools are wrapped in fl1nt `mcp.Tool` (implements the `Tool` interface) and registered by the fl1nt gateway via `RegisterWithSourceCategory(mcpTool, serverName, SourceCategoryMCP)` on the embedded fl1nt `ToolRegistry` (`b.registry.ToolRegistry`):

- `DefaultPolicy()` → `PolicyUserConfirm` (external tools, conservative default)
- `IsUntrusted()` → `true` (all MCP tool output is wrapped in `&lt;untrusted-content>` tags)
- Source tag: the MCP server's name (e.g. `filesystem`); source category `SourceCategoryMCP`

### Status Reporting (frontend UI)

`gateway.Status()` returns per-server `ServerStatus` (`Name`, `Transport`, `Connected`, `Unhealthy`, `Starting`, `ToolCount`, `Tools`, `Error`, `ProtocolVersion` — the negotiated protocol revision, see [Protocol era negotiation](#protocol-era-negotiation-layer-1)). The frontend MCP management UI consumes it via `GetMCPStatus`, whose payload wraps each entry in `MCPServerStatusInfo` — the gateway status plus the configured per-context activation modes `chat_mode`/`code_mode` (`auto` | `manual` | `disabled` each; gateway-only names default to `auto` in both contexts).

Every **configured** server is always visible in the settings UI, unavailable ones rendered with a red indicator:

- `Gateway.Status()` includes configured servers whose connection/discovery failed (`Connected: false` + last error; kept in the gateway's separate `failedServers` map, never in the live connection map).
- `FrontendAPI.GetMCPStatus` additionally merges names present in the stored config but absent from the gateway status (gateway missing or failed to start, config ahead of a failed reconfigure) as disconnected entries with error `unavailable`.
- A **both-disabled** server (the only combination that is never dialed) renders NEUTRALLY in both shapes: a configured-but-absent name is synthesized WITHOUT the `unavailable` error (absence from the gateway is exactly what "never dialed" produces), and a name a stale gateway still reports (a failed mid-flight reconfigure can leave the old connection behind) is neutralized — the config mode is authoritative, so `Connected`/`Unhealthy`/`Starting`/`Tools`/`Error` are cleared and the UI renders the entry by its modes instead of a live-looking or red state. A **partially** disabled server (disabled in one context only) keeps its live status — the other context still dials it — with the disabled context conveyed by its `chat_mode`/`code_mode` fields, not by the health state.
- While the gateway startup placeholder (`_gateway`, `Starting: true`) is active, the merge is suppressed — availability is unknown; the UI shows "Starting…" and refreshes on `mcp:ready`.

`GetMCPMentionableServers` complements the status surface with a secret-free `{name, chat_mode, code_mode}` listing of every configured server (name-sorted, modes normalized; stale names filtered) for the chat-input `/`-completion and the send path — it carries no transport details and no credentials by construction. The visibility filter is applied frontend-side and reads the **active session's context column** (`isMentionableInContext`): a server is mentionable in a context unless it is `disabled` there, and a `manual`-in-context entry carries the "mention to enable" detail — the same single source the completion sections and the mention partition consume (see [capabilities.md](../capabilities.md)).

### Protocol era negotiation (Layer 1)

MCP revision `2026-07-28` introduced the stateless core: negotiation through
`server/discover`, every request carrying the negotiated revision and a
client-capability declaration in `_meta`, `Mcp-Method`/`Mcp-Name` headers on
the wire. Earlier revisions keep the initialize/initialized handshake. Which
era a connection speaks is a **fl1nt primitive**: the engine's `Initialize`
probes `server/discover`, falls back to the handshake, pins no revision, and
mirrors the negotiated value into `ServerStatus.ProtocolVersion`
([fl1nt ADR-018](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/018-mcp-go-v1-protocol-2026-07-28.md)).
c0wrk carries no per-era configuration and adds no protocol code of its own:
`MCPServerStatusInfo` embeds `mcp.ServerStatus`, so the revision reaches the
frontend through `GetMCPStatus` as the optional `protocol_version` field
(`omitempty` — filled by `Server.Status()` from the live connection, reset on
every close path, omitted for a server that never completed its handshake:
never-connected `failedServers` entries and the config-only entries the status
merge synthesizes). The field is informational — the MCP settings UI renders
it as a small secondary badge beside the transport badge on the server card
(`frontend/src/components/settings/MCPServerCard.tsx`, the Layer 2 render of
the Layer 1 wire field, landed with the same wave; an omitted field renders no
badge). This is Layer 1 of the layered adoption
([ADR-150](../../decisions/150-mcp-2026-07-28-layered-adoption.md)).

**MRTR/elicitation is wired (Layer 2, first wave).** The stateless era also
carries server-initiated round-trips (MRTR — elicitation). The elicitation
wave landed as the `mcp_input` HITL action behind the `mcp.mrtr` section
(default on): c0wrk installs the host elicitation seam
(`mcp.GatewayConfig.ElicitationFunc`) and a modern-era server's
`input_required` result round-trips through the user — see
[MRTR elicitation](#mrtr-elicitation-mcpmrtr-layer-2) and
[ADR-151](../../decisions/151-mrtr-elicitation-hitl.md). With
`mcp.mrtr.enabled: false` the behavior is exactly Layer 1: no elicitation
capability is declared to servers, and an `input_required` result fails the
call with the clean missing-handler error — no hang, no unhealthy streak, no
prompt surfaced.

**The Layer 2 waves** ([ADR-150](../../decisions/150-mcp-2026-07-28-layered-adoption.md)):
MRTR elicitation ([ADR-151](../../decisions/151-mrtr-elicitation-hitl.md)) and
MCP tasks ([ADR-152](../../decisions/152-mcp-tasks.md), the section below) have
landed; cache hints arrive as a separate wave with its own design and ADR
(fl1nt's raw path answers a cache-hint result with a clean not-supported error
until then).

The SSE fallback leg stays until the protocol's announced deprecation horizon
(~2027-07) materializes in the ecosystem — dropping it is future work with its
own decision, not part of the era adoption.

### MRTR elicitation (`mcp.mrtr`, Layer 2)

A modern-era (2026-07-28+) server may answer a `tools/call` with
`input_required` and form-mode elicitation questions. The engine's raw
`tools/call` path (fl1nt ADR-019) drives the retries, enforces the
per-request caps (≤8 questions, message ≤8KiB, schema ≤64KiB, form-mode
only, schema required) and the round-trip budget, and calls the host seam
once per question with the CALLER's context — deliberately without a
per-leg deadline, because the human wait is the host's budget to bind.
c0wrk's half ([ADR-151](../../decisions/151-mrtr-elicitation-hitl.md)):

- **Injection.** `desktop/startup_phases.go buildMCPInputCallback` (the
  ask-user callback shape: guards, UUID request ID, buffered-1 channel in
  `App.pendingMCPInput`, a transient `mcp_input` session event,
  `select{ch, ctx, wailsCtx}`) → `backend.ApplicationConfig.MCPInputFunc` →
  `core.NewOrchestratorBuilder`'s fourth function parameter → the
  builder-owned `b.elicitationFunc`, wrapped with the silent-mode fail-fast
  gate. `applyElicitationSeam` (`core/builder_mcp.go`) snapshots the seam
  into `mcp.GatewayConfig.ElicitationFunc` in `runMCPInit` and
  `ReconfigureMCP` alike, gated by `cfg.MCP.MRTR.Enabled`; the
  `ElicitationMaxRoundTrips` budget rides `configToGatewayConfig` (pure
  data). The seam is builder-owned because a function cannot travel through
  the data-only `ToBuilderConfig` conversions — every conversion product
  would silently drop it.
- **The wait budget.** `mcp.mrtr.input_timeout` (default 15m, bounds
  [1s, 24h] from `core/mcpinput`) wraps the caller's context in the desktop
  bridge, which resolves it ONCE at app startup and captures it in the
  elicitation closure; expiry fails the blocked call with the named budget
  AND broadcasts the settlement (`hitl_resolved`, kind `mcp_input`, empty
  decision) through the same emitter funnel as the prompt — the task is
  still live at that moment, so without the broadcast no event would retire
  the card on non-answering surfaces, and a late answer would hit the
  no-pending warn path and be dropped while the card's own surface paints
  it "Answered". The expiry arm cannot race away an in-time answer: it
  drains the answer channel before declaring the timeout and claims the
  pending entry compare-and-delete style (mirroring the response handler's
  own ownership gate), so a delivered answer WINS — it is returned to the
  agent and the handler's effective-action broadcast is the one settlement
  — while the empty-decision broadcast fires only from a still-unconsumed
  entry: exactly one settlement per card for every interleaving.
  The round-trip legs themselves keep their per-call ADR-063 budgets — only
  the human wait between legs is charged to `input_timeout`. The executor's
  generic per-tool-call ceiling (`timeouts.toolCallTimeout`, default 300s)
  does NOT bound this wait: both watchdogs (`core/executor` and `core/e2s`)
  exempt MCP-sourced calls by tool source, so `input_timeout` is the
  operative bound of the human wait — without the exemption the 300s default
  would sit below the documented 15m budget and fail a healthy wait at
  minute five.
- **Self-sufficiency.** No per-mode wiring: E2S, the verifier, and
  subagents all dispatch through `ToolRegistry.Execute` → `mcp.Tool.Execute`
  → `Server.CallTool` → the raw path → the seam, with the session ID
  already in the caller's context.
- **Degradation.** Silent mode (`security.autonomy_mode: "silent"` with the
  `ask_user` sub-policy `disable`) fail-fasts the seam with the explicit
  "mcp_input is not available in this mode" error — the same posture
  ask_user itself takes. A nil injected callback (a headless embedder)
  leaves the seam nil regardless of the enabled flag.
- **Reconnect semantics.** A nil⇄non-nil seam flip (the `mcp.mrtr.enabled`
  toggle riding a settings save into `ReconfigureMCP`) is reconnect-worthy
  in fl1nt's `configChanged`; the round-trip budget normalizes through the
  same resolver on both sides.

### Tasks (`mcp.tasks`, Layer 2)

A modern-era (2026-07-28+) server MAY answer a `tools/call` with a flat
asynchronous task handle (SEP-2663) instead of a final result. The engine
drives the task to its terminal state — observation-driven `tasks/get`
polling at the server's advertised interval, `input_required` prompts
reusing the MRTR elicitation seam (the same `mcp_input` cards, caps, and
round-trip budget), a typed cancelled error, and cooperative `tasks/cancel`
on context cancellation — all engine mechanics
([fl1nt ADR-019](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/019-mrtr-elicitation-raw-call-path.md)).
c0wrk's half ([ADR-152](../../decisions/152-mcp-tasks.md)):

- **Wiring (pure data, no host seam).** `backend/configadapter.go` resolves
  the section into `core.BuilderTasksConfig{Enabled, Timeout}`;
  `configToGatewayConfig` projects BOTH onto EVERY `mcp.ServerEntry`
  (`TasksEnabled`, `TaskTimeout`) — c0wrk exposes no per-server task
  override: one master switch, one budget (the MRTR posture). The budget is resolved at the
  `ToBuilderConfig` boundary (`ResolveTaskTimeout`, 30m default) before it
  travels, so an entry never carries the engine's raw zero fallback (fl1nt
  answers a zero `TaskTimeout` with its own 60s `defaultMCPTimeout` — the
  safety net for a hand-built `BuilderConfig`'s raw zero, unreachable from
  c0wrk's wiring).
- **The budget owns the machine time, never the human time.**
  `mcp.tasks.timeout` bounds the OVERALL lifetime of one task — the polling
  loop, its interval waits, and every `tasks/get`/`tasks/update`/
  `tasks/cancel` leg together; the human wait for an `input_required` prompt
  between legs stays `mcp.mrtr.input_timeout`'s own budget. Unlike
  `call_timeout` it does NOT inherit the per-server handshake `timeout` —
  a task legitimately outlives a handshake bound. Expiry is a typed timeout
  error that does not grow the unhealthy streak.
- **The kill-switch is a wire-form contract.** `mcp.tasks.enabled: false`
  leaves the extension undeclared (the per-request
  `_meta.clientCapabilities.extensions` entry is its single handshake
  point): a task server then answers the spec's JSON-RPC **-32021**
  (`MISSING_REQUIRED_CLIENT_CAPABILITY`, naming the undeclared extension),
  which maps to a typed clean error; a spec-violating server that returns a
  task handle anyway fails with the engine's clean capability-contract
  error. Either way: a clean error tool result — no hang, no retry loop, no
  unhealthy mark. The raw path itself stays active while `mcp.mrtr.enabled`
  is on (the elicitation seam), so the disabled state is observable on the
  wire as "elicitations declared, tasks not".
- **Cooperative cancellation is structural.** The executor's tool-call
  watchdog (`core/executor/tool_watchdog.go`, mirrored in E2S) runs every
  tool call on a context derived from the run context and cancels it on
  every abandon arm — UI Stop (`Manager.CancelTask` → `session.cancel()`),
  UI Pause (the universal pause signal observed by the 250 ms watchdog
  poll; the deferred `cancelCall()` dismisses the in-flight call), and the
  tool-call timeout ceiling (host-native tools only: MCP-sourced calls are
  ceiling-exempt by tool source — the engine's own per-leg/elicitation/task
  budgets bound them, and the 300s default sits below the documented 15m/30m
  budgets). That derived context is the context the fl1nt
  tool chain threads into `runTask`, whose `ctx.Done` arm fires the engine's
  best-effort `tasks/cancel` and fails the call with the caller's context
  error (mapped to the cooperative pause checkpoint by
  `pauseManifestedAsCancel`). No task-specific cancellation code exists in
  c0wrk — the existing chain covers every arm.
- **Reconnect semantics.** fl1nt's `configChanged` diffs `TasksEnabled` and
  the resolved `TaskTimeout` (the same normalization `Server.Connect`
  applies), so an effective flip of either knob riding a settings save into
  `ReconfigureMCP` reconnects the affected servers while an equivalent
  no-op edit does not churn the connection.

## Configuration

From `config.yaml`:

```yaml
mcp:
  servers:
    filesystem:
      transport: stdio
      command: "npx"
      args: ["-y", "@modelcontextprotocol/server-filesystem", "/path"]
      env:
        NODE_PATH: "/usr/local/lib/node_modules"
      timeout: "60s"       # handshake + default per-call bound
      call_timeout: "30s"  # optional per-call override

    remote-api:
      transport: http
      url: "http://localhost:8080/mcp"
      headers:
        Authorization: "Bearer ${MCP_TOKEN}"

  # MRTR elicitation (default on; see the MRTR section and ADR-151)
  mrtr:
    enabled: true
    input_timeout: "15m"
    max_round_trips: 3

  # Asynchronous tasks (default on; see the Tasks section and ADR-152)
  tasks:
    enabled: true
    timeout: "30m"

  # Directories prepended to the PATH of every stdio server process (see
  # "PATH extensions" below)
  path_extensions:
    - "~/.nvm/versions/node/v20.11.0/bin"
```

Env vars are expanded as `${VAR}`. Transport types (stdio/http), schema sanitization, and server connection behavior are engine concerns — see [the fl1nt mcp-gateway spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/mcp-gateway.md).

### PATH extensions (`mcp.path_extensions`)

A stdio server's bare `command` is resolved by Go's `exec.LookPath` against the **app's** PATH — `cmd.Env` shapes only the child's environment, never the parent's lookup — so extending the child's PATH alone cannot make a missing binary spawnable. fl1nt builds that environment from an allowlisted subset of the host's (`PATH` included) plus the entry's explicit `env` applied last — so a per-server `env.PATH` **replaces** the inherited PATH wholesale, and there is no engine-level way to *extend* it. `mcp.path_extensions` closes the gap from both sides of the engine boundary: c0wrk **prepends** the list to the PATH of every stdio entry — `configToGatewayConfig` (`core/builder_mcp.go`) composes `composeStdioPATH(list, base)`, where `base` is the entry's own PATH value when the variable is set and the process PATH otherwise — and forwards `Command` **verbatim**, never rewriting it; fl1nt's stdio command factory (`tools/mcp/stdio_path.go` `resolveStdioCommand`) resolves the bare command at **dial time** against the PATH the merged child env carries, which by then is the composed one — first executable match in PATH order mirroring exec's match rules (execute bit on Unix; PATHEXT suffixes on Windows, the `${VAR}` entries in the PATH value already expanded when the gateway (re)configured the server — `serverConfigFromEntry`, from `StartGateway`/`Reconfigure` — ahead of the dial-time walk), empty and relative elements skipped (a relative element would resolve against the parent's cwd — ErrDot, a workspace-controlled launch), the hit spawned as an absolute path with `argv[0]` preserved — and a miss leaving the command exactly as configured, falling back to the app's own PATH with today's error text. Dial-time resolution also re-runs on every (re)connect, so environment changes between dials apply rather than being frozen into a config-time rewrite. The PATH variable is matched case-insensitively on Windows (`Path` counts, per `stdioPATHKey`) and the composed value overwrites that same key, so exactly one spelling remains. The entry's `Env` map is cloned first, so the config is never mutated; HTTP entries get no PATH and no resolution; an empty list leaves every `Env` untouched.

The motivating case is macOS: `config.LoadShellEnvironment` sources the **login** shell (`-l`), never `.zshrc`, so an nvm activation that lives there — or an `NVM_DIR` in a custom location — never reaches `npx`. A leading `~` expands at builder time (`backend/configadapter.go` `resolveMCPPathExtensions`); `${VAR}` expands from the app's launch environment, which on macOS is login-shell files only — `${NVM_DIR}` therefore works only when nvm's export lives in `.zprofile`/`.zshenv` (its installer writes `.zshrc`, so the default install should use the literal `~/.nvm/...` spelling). One directory per list item (an entry carrying the path-list separator is refused, load fail-soft / save fail-closed — `backend/config/mcp_path.go`). The list is edited from Settings → Capabilities → MCP Servers ("Executable PATH"); `UpdateMCPPathExtensions` persists and then reconfigures the gateway, because the changed child environment only reaches a stdio server through a reconnect. Full contract: [capabilities.md](../capabilities.md#path-extensions-mcppath_extensions).

### MRTR elicitation knobs (`mcp.mrtr`)

Three keys gate and bound the elicitation channel ([ADR-151](../../decisions/151-mrtr-elicitation-hitl.md)):

- `enabled` — the master switch (default **true**; an absent section resolves on). `false` keeps Layer-1 behavior: no elicitation capability is declared, and an `input_required` result fails with the clean missing-handler error.
- `input_timeout` — a Go duration string bounding the human wait for ONE elicitation answer. Default **15m**; bounds **[1s, 24h]** (`core/mcpinput`). Invalid values fail soft at load (warned, default applied) and are refused at save. Resolved once by the desktop bridge at startup (`desktop/startup.go`) and captured in the elicitation closure — the section is config-file-only (no settings-UI surface), so a change applies at the next app start, unlike `enabled`/`max_round_trips`, which ride the live gateway reconfigure.
- `max_round_trips` — bounds the elicitation round-trips one `tools/call` may take before failing with "exceeded the elicitation round-trip budget". Default **3**; bounds **[1, 10]** — the same ceiling the fl1nt engine clamps.

### Task channel knobs (`mcp.tasks`)

Two keys gate and bound the asynchronous task channel ([ADR-152](../../decisions/152-mcp-tasks.md)):

- `enabled` — the master switch (default **true**; an absent section resolves on). `false` leaves the tasks extension undeclared on the wire: task-serving servers answer the spec's **-32021** (`MISSING_REQUIRED_CLIENT_CAPABILITY`) — a clean mapped error — and a task handle returned anyway fails with the clean capability-contract error. No hang, no unhealthy mark.
- `timeout` — a Go duration string bounding the OVERALL lifetime of ONE task (the polling loop and every task leg together; the human `input_required` wait is `mcp.mrtr.input_timeout`'s budget, never charged here). Default **30m**; bounds **[1m, 24h]** (`core/mcpinput`). Invalid values fail soft at load (warned, default applied) and are refused at save.

Both knobs are global — projected onto every server entry (`ServerEntry.TasksEnabled` / `ServerEntry.TaskTimeout`); there is no per-server override.

### Per-server timeouts

Each server entry accepts two optional duration keys (Go duration strings — a unit suffix is required, e.g. `60s`, `2m`, `500ms`; [ADR-063](../../decisions/063-mcp-tool-timeouts.md)):

- `timeout` — bounds the server's **initialization handshake** (era negotiation + `tools/list`; the `server/discover` probe runs inside the same handshake-bounded `Initialize`, so a server that holds every request spends at most twice the bound before `Connect` fails) and is the **default bound for every `tools/call`** on that server. Default **60s**.
- `call_timeout` — optional **per-call override** for a single `tools/call`; unset inherits `timeout`, so a per-call wire timeout is always in effect.

A key that is omitted, empty, unparseable, or non-positive resolves to its fallback: `timeout` to the built-in **60s** default, and `call_timeout` to the resolved `timeout` (so a bad `call_timeout` under `timeout: 5m` yields 5m, not 60s; 60s only when `timeout` is itself unset). The UI save path rejects an invalid value up front; on the load path a bad value **fails soft** to that fallback with a load warning — surfaced through the config load-warnings channel (`configLoadErrors`) and logged at WARN — so it never prevents the server from starting. The resolved bounds are captured at connect time, so editing a timeout re-applies it by reconnecting that server (a timeout-only change is reconnect-worthy). The bound mechanics and the unhealthy flag are engine concerns — see [the fl1nt mcp-gateway spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/mcp-gateway.md).

### Per-context capability modes

Activation modes live in the top-level `capabilities:` section, keyed per capability name with an independent slot per session context (see [capabilities.md](../capabilities.md) for the cross-kind semantics):

```yaml
capabilities:
  mcp:
    filesystem:
      chat_mode: "manual"   # auto (default) | manual | disabled
      code_mode: "auto"
```

For MCP servers the slots mean:

- `auto` (the effective value for an omitted or empty slot) — connect whenever the gateway starts or reconfigures, and advertise to every agent, subagent, and verifier: the behavior of every server before modes existed.
- `manual` — the server stays **dialed** at gateway start/reconfigure (so its tools are warm the moment they are mentioned), and in a context whose slot is `manual` it surfaces as **mentionable** (`GetMCPMentionableServers`) for the chat-input completion / send flow instead of being advertised outright. The gating applies to which toolset is **advertised** in that context (see [Mention gating](#mention-gating-manual-mode)).
- `disabled` — inactive in that context: the server's tools are gated there (mentions discarded, dispatch rejected). The **dial** decision is shared across contexts: the server is omitted from the gateway config entirely (`configToGatewayConfig`) — no process spawned, no connection opened, at startup or reconfigure — only when **both** slots are `disabled`. A single-context-disabled server stays dialed for its other context; that context's task gate hides its tools. The settings UI renders a both-disabled server neutrally (never as an error — see [Status Reporting](#status-reporting-frontend-ui)).

The UI save path rejects an unrecognized value up front (`ValidateCapabilities`); on the load path it **fails soft** — the value is reset to `auto` with a load warning through the same channel as the timeout fallbacks — and the canonicalized value is **rewritten in place**, so every consumer downstream of the load pipeline (the config→builder adapter, the status merge, the mentionable RPC, the frontend) sees a canonical enum value without re-normalizing. `manual` and `disabled` survive config round-trips unchanged; `BuilderMCPServer` carries `ChatMode`/`CodeMode` verbatim and `core` skips only a both-disabled server when building the gateway config. A legacy `mcp.servers.<name>.mode` key migrates into `capabilities.mcp.<name>` at load (folded into both contexts unless an explicit entry exists) and disappears from the YAML on the next save. Mode edits go through `UpdateCapabilityModes("mcp", …)` — a whole-section replacement with no gateway reconfigure: the server set is unchanged, advertising re-derives per task entry from the builder snapshot, and the dial set catches up at the next `UpdateMCPServers`-triggered reconfigure or restart.

### Mention gating (`manual` mode)

Which servers' tools a task may see is decided by the **allowed set**
`auto ∪ (manual ∩ mentioned)` evaluated **in the session's context** — the
chat or code slot of each server's capability modes ([ADR-084](../../decisions/084-per-capability-chat-code-activation-modes.md);
`disabled` in that context is never allowed, mention or not). The set is
computed per task (`core/orchestrator_mcp.go` `gatedMCPServerSet`) and carried
as the **gated complement** — manual-without-mention ∪ disabled, that context —
attached at each task launch or resume boundary to the execution context
(`core/tools/mcp_gate.go` `WithGatedMCPServers`). Carrying the complement, not
an allowlist, is deliberate: a server absent from the mode map (a gateway-only
registration, or one added by a config change while the task runs) stays
**allowed** instead of being silently dropped by a snapshot.

The resolved mention set is surfaced once per routing as the
`mcp_servers_activated` session event — the "Explicit used MCP: …" chat row
next to "Skills activated" (mentioned set minus disabled-in-context; an empty
resolved set emits no row). See specs/contracts/event-catalog.md.

The builder owns the current immutable mode map (per-context pairs, both-empty
entries dropped), initialized from accepted configuration and replaced by
`ReconfigureMCP` before gateway readiness/network work — and by
`UpdateCapabilities`, the whole-snapshot republish `UpdateCapabilityModes`
performs on a mode edit, which touches no gateway. `Build()` gives every
session orchestrator a live snapshot provider
(`OrchestratorConfig.MCPServerModesResolver`); direct constructors without a
provider retain their static `MCPServerModes` fallback. The session's
capability context — CHAT for a No Project session, CODE for a real project —
is resolved once per entry (`sessionCapabilityContext`), and
`capabilityModesForSession` projects the pairs onto the flat name→mode map of
that context before the gate is derived. At each new-task, continuation, or
resume entry, `prepareTaskMCP` reads the provider exactly once and derives the
gated complement from that context projection and the task's mentions;
in-flight executions keep their entry projection, and a chat→code promotion
takes effect at the next entry.
The resulting context remains stable throughout that execution, including all
catalogs, delegation, verifier, and dispatch gates. An accepted auto→manual or
manual→auto settings change therefore affects the next entry in an existing
session without rebuilding its orchestrator or mutating a running task's gate;
a failed gateway reconciliation leaves the accepted mode policy authoritative.

**Mentions are task-scoped, monotonic, and durable.** The common
`prepareTaskMCP` helper uses the blackboard's actual task ID to load selected
server names and transactionally union accepted additions before execution,
then reload the committed union (including concurrent accepted additions).
`TaskPersistence.PersistMCPMentions` / `LoadMCPMentions` are required,
context-aware, error-returning methods; `TaskStoreAdapter` forwards them to
`TaskStore.SaveMCPMentions` / `LoadMCPMentions`. The synchronous preparation is
separate from best-effort blackboard write queues; in-memory state is not the
authority for a persistent task.
`task_mcp_mentions` stores one task/server pair per row, with task deletion
cascade (including session deletion); fork copies the rows in the fork
transaction under independent remapped task IDs. Empty legacy
state is a successful empty load, while persistence failures return
`ErrMCPAuthorizationState`, stop all execution, and preserve the task for retry
without continuation-to-fresh fallback. Explicitly nonpersistent orchestrators
retain an ephemeral task-local set; persistent tasks never downgrade to it.

Selections survive pause→resume, continuation and app restart. The builder
publishes immutable current mode snapshots on accepted reconfiguration before
fallible gateway reconciliation; every task entry snapshots modes once and
computes permissions from names, not persisted tool or permission snapshots.
Both mention and gate context values are overwritten, including empty values.
Resume prepares before its system-driven plan/delegate auto-resume wave and uses
the same context for the wave and main loop. E2S consumes the prepared names
outside model-controlled Σ. In-flight contexts remain unchanged.

Mirroring the other mention kinds: a mention sent while a task is
**running** is rejected (`liveSendRejectionLocked` — same guard as
skill/agent refs, "cannot be sent while a task is running"), and a mention
nudged into a **paused** task is not threaded into Resume (the nudge-resume
path never carried `UserAgents` either).

**Where the gate bites** — four layers, all keying on the tool's MCP source
tag (the server name), never on tool names:

1. the orchestrator's fresh and resume paths filter the advertised descriptor
   list and attach the task gate **before any execution**, including the
   auto-resume wave, so the filter propagates to resumed plan steps/delegates,
   the Conductor, the E2S tool catalog, and the verifier;
2. the delegation launcher (`conductor.go` `resolveTaskTools`) strips gated
   sources from the **raw registry list** across every grant branch (`all`,
   `read-only`, group lists, profile lists) — a gated server cannot ride an
   "all tools" or `local_mcp`/`remote_mcp` group grant back into a subagent;
3. the registry's `Execute` dispatch gate (Gate 2b, defense-in-depth) rejects
   a call whose server is gated — including a hallucinated or stale-name
   call — with an actionable error naming the server, before the
   system-group bypass;
4. the gated set rides the task context, so everything derived from it
   (executor, subagents, verifier, E2S loop) inherits the same boundary.

With no manual/disabled servers configured the descriptor filter is a no-op.
The context still carries explicit empty values so a caller-supplied stale gate
or mention set cannot cross task boundaries.

**Mention syntax and surfaces** (the third namespace of the unified `/`
grammar, [ADR-076](../../decisions/076-unified-slash-mentions.md)): the
plain form `/server-name` is partitioned at send time against the three
catalogs (agents / skills / MCP servers — a name in more than one is an
ambiguous no-op with a hint); the collision-qualified form `/mcp: <id>`
(spaced canonical, `/mcp:<id>` accepted) is always valid input. The frontend
threads mentions as `activeMCPServers` (`sendMessage` arg 5 → Go
`SendMessage` → `HandleOptions.UserMCPServers`), and
`PreprocessMessageText` strips plain and qualified MCP refs from the message
text, catalog-gated and fail-closed like the other kinds. The `/` completion
list renders an **MCP Servers** section between Subagents and Skills (section
ranks: Commands 0 → Subagents 1 → MCP Servers 2 → Skills 3, ADR-096), listing
the servers mentionable **in the active session's context** — every server not
`disabled` there (a manual-in-context entry carries a "mention to enable"
detail; a server disabled in the active context is hidden even when
mentionable in the other).

**Soft directive.** When one or more servers are mentioned, the system
prompt gains a `## Requested MCP Servers` section (Conductor and E2S prompts
alike; absent otherwise): the user explicitly selected these servers, their
tools are in the toolset, "prefer them … a preference, not an obligation" —
deliberately soft wording, unlike the Requested-Subagents MUST. Mentioning
an `auto` server adds only the directive (its tools were already available).
A mention can never override the mode: a qualified mention of a server
`disabled` **in the sending session's context** threads and strips like any
qualified ref, but the gate keys on the config modes of that context, so
context-disabled means never.

Capability-group policy ([ADR-024](../../decisions/024-group-policies.md)) is
unchanged and still applies **on top** of the server gate.

## Invariants

- MCP gateway failure is non-fatal (application starts without MCP tools)
- MCP tools always carry source category `SourceCategoryMCP` (source tag = the server name)
- MCP tools default to `PolicyUserConfirm` (never auto-execute untrusted external tools)
- All MCP tools are untrusted (`IsUntrusted()` returns `true`)
- `ReconfigureMCP()` is atomic: old servers stopped before new ones started
- Every MCP server has a bounded initialization handshake (era negotiation + `tools/list`) and a bounded per-call wire timeout; both default to 60s, and an unset `call_timeout` inherits `timeout` — a server never operates with an unbounded handshake or call
- A server is marked `Unhealthy` after **3 consecutive** `tools/call` timeouts; the mark is advisory and never disconnects the server (a timeout does not kill or close the connection), and a clean call clears it
- Timeout errors surface to the agent loop as a typed error (never swallowed); the server stays connected
- A server speaks the wire era its negotiated protocol revision implies — `2026-07-28` and later use the stateless core, earlier revisions keep the initialize handshake — with the era negotiated per connection by the engine and no c0wrk-side per-era configuration
- The negotiated revision reaches the frontend through `GetMCPStatus` as the optional `protocol_version` field of the embedded `ServerStatus`: `Server.Status()` fills it from the live connection, every close path resets it, and a never-connected entry omits it
- A tool result of `input_required` resolves through the MRTR loop when `mcp.mrtr.enabled` is on (the default): the host elicitation seam is installed on the gateway, the server's form-mode question surfaces as a pending `mcp_input` action bounded by `mcp.mrtr.input_timeout`, and the retry budget is `mcp.mrtr.max_round_trips` (default 3, ceiling 10). With the switch off — or no host callback injected — the Layer-1 contract holds: the call fails as a tool error naming the missing round-trip handler, never a prompt surfaced, never an unhealthy mark
- The elicitation payload is untrusted server input: fl1nt's caps (≤8 questions, message ≤8KiB, schema ≤64KiB, form-mode only, schema required) validate BEFORE the host seam is called, and the answer path (hitlwire) rejects unknown actions, accept-without-content, and accept content that is not valid JSON or exceeds the 64KiB cap (`hitlwire.MaxAnswerContentBytes`, mirroring the engine's schema cap — the response event rides the network-reachable web-inbound whitelist) at the parse boundary — a malformed response never consumes the pending card
- In the silent posture with the `ask_user` sub-policy `disable`, the elicitation seam fail-fasts with the explicit "mcp_input is not available in this mode" error — an unattended run never blocks on a server's question
- A `task`-shaped `tools/call` result is driven to its terminal state only when `mcp.tasks.enabled` (the default) declared the tasks extension on the wire; with the switch off the extension is never declared, a task server's **-32021** answer surfaces as the typed `MISSING_REQUIRED_CLIENT_CAPABILITY` error, and a task handle returned without the declaration fails with the clean capability-contract error — never a hang, never a silent drop, never an unhealthy mark
- One task's OVERALL lifetime is bounded by `mcp.tasks.timeout` (default 30m, bounds [1m, 24h] from `core/mcpinput`; load fail-soft, save fail-closed) — the polling loop and every task leg together, while the human `input_required` wait between legs stays `mcp.mrtr.input_timeout`'s own budget; the task budget never inherits a per-server handshake or call bound, and its expiry does not grow the unhealthy streak
- Session pause and stop reach every in-flight task cooperatively: the executor's tool-call watchdog cancels the derived tool-call context (Stop via `session.cancel()`, Pause via the pause-signal poll's deferred dismiss), and that context is the one the engine's task loop observes to send its best-effort `tasks/cancel` — no task-specific cancellation path exists in c0wrk
- A server is never dialed only when **both** of its context slots are `disabled`: it never appears in `mcp.GatewayConfig`, so the gateway neither spawns its process nor opens its connection — at startup and on every reconfigure alike; a single-context-disabled server stays dialed for its other context and is gated only in the disabling one
- `mcp.path_extensions` reaches only a stdio entry's PATH variable: the list is prepended in order before the entry's own PATH value when the variable is set (an explicitly empty one included; on Windows it is matched case-insensitively and exactly one spelling remains after composition) and before the inherited process PATH otherwise; HTTP entries and the agent's shell PATH are never touched, and an empty list passes every `Env` map through as the same map
- An unrecognized capability mode value never prevents a server from starting: the load path resets it to `auto` with a warning (and a legacy `mcp.servers.<name>.mode` migrates into `capabilities.mcp.<name>` at load), and the save path rejects it up front
- A task's allowed MCP set is `auto ∪ (manual ∩ mentioned)` evaluated in the session's context, carried as the **gated complement** — a server absent from the mode map (gateway-only or added mid-task) stays allowed
- Every task entry in an existing session resolves its chat/code context once and uses one live builder mode snapshot projected through it; all catalogs and dispatch gates retain that projection throughout execution, in-flight tasks never observe a settings change, and accepted settings changes apply at the next entry even if gateway reconciliation fails
- A gated server's tools appear in **no** advertised catalog (main agent, delegated subagents, verifier, E2S) and a dispatched call to them is rejected at the registry gate with an error naming the server (fail-closed in depth)
- The gate keys on the tool's MCP source tag (the server name), never on tool names
- MCP mentions accumulate monotonically in durable task state and survive restart; the current context modes determine permissions at each entry, so a mentioned server disabled in the session's context stays gated
- Durable intent preparation completes before every resume wave; a persistence failure runs no task work and remains a visible retryable authorization-state error

## Related Specs

- [fl1nt mcp-gateway](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/mcp-gateway.md) — canonical Gateway/Server/mcp.Tool lifecycle, transports, schema sanitization
- [fl1nt ADR-018](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/018-mcp-go-v1-protocol-2026-07-28.md) — the engine-side mcp-go v1.8.0 bump: era negotiation, wire decoration, the unwired MRTR seam
- [fl1nt ADR-019](https://github.com/v0lka/fl1nt/blob/main/specs/decisions/019-mrtr-elicitation-raw-call-path.md) — the engine-side raw `tools/call` MRTR loop, caps, budgets and the host seam this wiring bridges (its tasks block: the SEP-2663 polling loop, budgets, cooperative cancellation, the capability contract)
- [ADR-150](../../decisions/150-mcp-2026-07-28-layered-adoption.md) — the layered adoption decision: Layer 1 (the wire) now, Layer 2 waves each with its own ADR — MRTR→HITL (ADR-151) and tasks (ADR-152) landed in the same change set, while cache hints and the SSE-fallback removal remain future work
- [ADR-151](../../decisions/151-mrtr-elicitation-hitl.md) — the MRTR→HITL wiring: the mcp_input action, the builder-owned seam, the wait/retry budgets, the silent-mode degradation, the untrusted-channel controls
- [ADR-152](../../decisions/152-mcp-tasks.md) — the tasks-channel wiring: the `mcp.tasks` kill-switch and budget, the pure-data projection onto every server entry, the verified cooperative-cancellation chain
- [ADR-084](../../decisions/084-per-capability-chat-code-activation-modes.md) — the per-context capability-mode decision governing the modes this page documents
- [ADR-077](../../decisions/077-explicit-mcp-server-mentions.md) — the superseded single-mode decision; its mention grammar, task-scoped mention durability, and gated-complement mechanics carry over unchanged
- [ADR-063](../../decisions/063-mcp-tool-timeouts.md) — the per-server `timeout` / `call_timeout` decision and its unhealthy-mark policy
- [../capabilities.md](../capabilities.md) — the cross-kind capability semantics (all three kinds, per chat/code context)
- [../../decisions/076-unified-slash-mentions.md](../../decisions/076-unified-slash-mentions.md) — the unified `/`-mention grammar the MCP namespace joins
- [README.md](README.md) — tool system overview
- [../../architecture/security-model.md](../../architecture/security-model.md) — MCP tool policies
- [../../contracts/backend-core.md](../../contracts/backend-core.md) — ReconfigureMCP wiring
