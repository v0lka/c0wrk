# Capability Activation Modes (chat/code)

## Role

Defines the `capabilities:` config section that gives every mentionable capability kind — MCP servers, Subagents (agent profiles), and Skills — an **independent activation mode per session context**: a CHAT (No Project) session and a CODE (real project) session each get their own `auto` | `manual` | `disabled` value for every capability. The active slot is selected once per task entry from the session kind. Decision: [ADR-084](../decisions/084-per-capability-chat-code-activation-modes.md), which extends [ADR-077](../decisions/077-explicit-mcp-server-mentions.md)'s single per-server MCP mode to per-context pairs and to all three kinds (mention grammar, task-scoped mention durability, and the gated-complement rule carry over unchanged).

The Settings → Capabilities tab also owns the one non-mode knob of that surface: `mcp.path_extensions`, the directories prepended to the PATH of every stdio MCP server process, against which fl1nt resolves a bare stdio `command` at dial time (§ [PATH extensions](#path-extensions-mcppath_extensions)). It is persisted under `mcp:` next to the server definitions it applies to, and documented here because the Capabilities tab is where it is edited.

## Key Files

- `backend/config/config.go` — `CapabilitiesConfig` (`skills` / `agents` / `mcp` maps of `CapabilityModes{ChatMode, CodeMode}`, yaml/json `chat_mode`/`code_mode`, omitempty — empty = `auto`); `MCPServerConfig.Mode` retained only as the legacy YAML key (json `-`)
- `backend/config/mcp_mode.go` — legacy `mcp.servers.<name>.mode` migration (`migrateLegacyMCPServerModes`), load normalization (`normalizeCapabilities`), save-path gate (`ValidateCapabilities`)
- `backend/config/mcp_path.go` — the `mcp.path_extensions` gates: load normalization (`normalizeMCPPathExtensions`, fail-soft) and the save-path gate (`ValidateMCPPathExtensions`, fail-closed); `backend/config/config.go` carries the field as `MCPConfig.PathExtensions`
- `backend/configadapter.go` — `resolveMCPPathExtensions`: a leading `~` expands to the home directory, `${VAR}` stays verbatim for fl1nt's dial-time expansion
- `core/builder_mcp.go` — `composeStdioPATH` and the `configToGatewayConfig` PATH composition onto every stdio entry; `stdioPATHKey`/`setStdioPATH` resolve and overwrite the entry's PATH variable per platform (exact `PATH` key on Unix; case-insensitive on Windows, overwritten in place so exactly one spelling remains)
- `backend/frontend_api_mcp.go` — `GetMCPPathExtensions` / `UpdateMCPPathExtensions` (the latter reconfigures the gateway)
- `frontend/src/components/settings/MCPPathExtensionsEditor.tsx` + `frontend/src/lib/mcpPathExtensions.ts` — the "Executable PATH" block of the MCP Servers section and its client-side pre-flight mirror of the backend gate
- `backend/frontend_api_capabilities.go` — `GetCapabilityModes` / `UpdateCapabilityModes` RPCs over one configMu-coherent snapshot, their wire DTOs (`CapabilitiesInfo`, `CapabilityModesInfo`) and the section-id constants (`CapabilitySectionSkills` / `CapabilitySectionAgents` / `CapabilitySectionMCP`)
- `backend/frontend_api_mcp.go` — `GetMCPStatus` / `GetMCPMentionableServers` payloads carrying `chat_mode`/`code_mode` per server
- `backend/configadapter.go` — verbatim transfer of the modes: `capabilities.skills` / `capabilities.agents` into `BuilderConfig.Capabilities` (`capabilityModesToCore`), and `capabilities.mcp.<name>` onto each `BuilderMCPServer.ChatMode`/`CodeMode`; absent name = zero value (`auto`/`auto`)
- `core/builderconfig.go` — `core.CapabilityModes{ChatMode, CodeMode}` (string-compatible with the backend enum; core does not import backend/config), `BuilderConfig.Capabilities{Skills, Agents}`
- `core/builder_mcp.go` — gateway dial decision (`configToGatewayConfig`) and the MCP mode snapshot (`mcpServerModesFromConfig`)
- `core/builder_capabilities.go` — builder-level snapshots for all three sections: `capabilityModesFromConfig`, the cloning getters (`currentSkillModes` / `currentAgentModes`) the orchestrator resolvers read, and `UpdateCapabilities` (the whole-snapshot republish `UpdateCapabilityModes` performs on the live builder)
- `core/orchestrator_mcp.go` — session-kind resolution (`sessionCapabilityContext`), context projection (`capabilityModesForSession`), the per-context gated set
- `core/orchestrator_capabilities.go` — per-entry snapshot attachment (`attachCapabilitySnapshots`) and the mention filters (`mentionedSkillsForTask` / `mentionedAgentsForTask`)
- `frontend/src/lib/capabilityModes.ts` — mentionable predicates shared by `/`-completion and the send path (`isMentionableInContext`, `mentionableNamesInContext`, `sessionKindFromProjectId`)
- `frontend/src/lib/sessionKind.ts` — frontend session-kind resolution (`sessionKindForSession`, `activeSessionKind`)
- `core/capcatalog.go` — `CapabilityCatalog` ([ADR-168](../decisions/168-capability-catalog.md)): a read-only `SkillManager` / `AgentManager` cached per ordered directory set and shared by every session; per-directory generation-based invalidation; one injected watcher per existing directory (global dirs from startup, project/framework dirs on first lookup), missing directories re-probed on every read
- `backend/frontend_api_capcatalog.go` — the catalog wiring: `workspace.NewWatcher` as the watcher factory, the change handler that emits `skills:changed` / `agents:changed`, the startup registration of the global dirs, the workspace-watcher fallback (`invalidateCapabilitiesForPaths`) and the pack-gate invalidation
- `backend/frontend_api_skills.go` / `backend/frontend_api_agents.go` — `ListSkills`/`ListAgents` read the catalog (DTO conversion only — no listing cache in the backend) and the `RefreshSkills`/`RefreshAgents` manual re-discovery RPCs: an explicit per-directory invalidation of the discovery set plus a re-read, so every refresh call re-scans the skill/agent directories even when no watcher delivered the change
- `frontend/src/components/settings/CapabilitiesSettings.tsx` — the Settings → Capabilities surface (Subagents → MCP Servers → Skills); the Subagents/Skills headers carry MCP-style reload buttons wired to the refresh RPCs

## Behavior

### The three modes, per context

Every capability carries two independent slots — `chat_mode` and `code_mode`. A session reads **only** the slot of its context; the other slot is invisible to it.

| Mode | MCP server (in that context) | Subagent (in that context) | Skill (in that context) |
| ---- | ---------------------------- | -------------------------- | ----------------------- |
| `auto` (default; empty) | Dialed at gateway start/reconfigure; tools advertised to every agent, subagent, verifier; mention adds only the soft directive | In the implicit roster (`## Available Subagents`); delegable at the Conductor's discretion; mentionable | In the router catalog and restorable from persisted routing; mentionable |
| `manual` | Still **dialed** (warm on mention); tools advertised only after a `/`-mention; a mention enables it task-wide | Hidden from the implicit roster but **resolvable and delegable** via `/agent:` mention; mentionable | Hidden from the router catalog (a hallucinated match is dropped) but **activated** by an explicit mention; mentionable |
| `disabled` | Excluded from the active context's availability: mention discarded, tools gated. The **dial** decision is shared across contexts (below) | Removed from the roster; mention discarded; `buildSubAgentTask` refuses delegation fail-closed | Removed from the catalog; mention discarded; a persisted routing match does not reactivate it |

A `disabled`-in-one-context capability stays fully active in the other: the contexts never bleed. An absent config entry is `auto` in both contexts, so existing configs (and unlisted discovered capabilities) are unchanged.

### Session-kind context

- CHAT = a No Project session (`Orchestrator.isNoProject`); CODE = a real-project session (`sessionCapabilityContext`).
- The context is resolved **once per task entry** — in `prepareTaskMCP` and `attachCapabilitySnapshots`, on both the `HandleMessage` and `Resume` paths — and the entry's whole gate/snapshot set is derived from that one projection. In-flight executions keep their entry snapshot; a chat→code promotion takes effect at the next entry.
- `capabilityModesForSession` projects the two-slot map onto the flat name→mode map for the active context; entries that are empty in the selected slot are dropped (absent = `auto`), and a wholly empty map yields nil (every consumer treats a missing name as auto — zero regression with no `capabilities:` section).
- The frontend mirrors the same selection: `sessionKindFromProjectId` (empty/No-Project id → chat, real project id → code) and `sessionKindForSession` (a session resolves through its `project_id`; unknown falls back to the active project's context — the one a new session would be created in).

### MCP servers

- **Dial rule (shared, both contexts):** a server is omitted from `mcp.GatewayConfig` — never spawned, never connected — only when **both** slots are `disabled` (`configToGatewayConfig`). A server disabled in a single context stays dialed so the other context keeps instant access; its tools are hidden in the disabling context by the per-task gate. The dial decision is evaluated at gateway start and at `UpdateMCPServers`-triggered reconfigures; `UpdateCapabilityModes` deliberately does **not** reconfigure the gateway (the server set is unchanged) — a both-disabled flip stops the process at the next reconfigure or restart, while advertising respects the new mode from the next task entry.
- **Availability (per context):** the allowed set in the active context is `auto_ctx ∪ (manual_ctx ∩ mentioned)`, carried as the **gated complement** (manual-without-mention ∪ disabled, that context) — a name absent from the snapshot stays allowed. Mention durability (`task_mcp_mentions`), the gated-complement transport, the four gate layers, and `ErrMCPAuthorizationState` semantics are exactly the ADR-077 mechanics, now applied to the context-projected modes.
- **A mention never overrides the mode:** a qualified `/mcp:` mention of a server disabled **in the sending session's context** threads and strips like any ref, but the server stays gated. A mention always adds the soft `## Requested MCP Servers` directive.
- **Explicit-used surface:** the resolved mention set (durable union minus disabled-in-context) is emitted as the `mcp_servers_activated` session event on every routing path, right after the routing decision — the "Explicit used MCP: …" chat row next to "Skills activated"; an empty resolved set emits nothing (specs/contracts/event-catalog.md).
- **Status surface:** `MCPServerStatusInfo` carries `chat_mode`/`code_mode` (normalized, gateway-only names default to auto). The neutral disabled render is keyed on **both**-disabled — the only combination that never dials; a partially-disabled server keeps its live status. `GetMCPMentionableServers` returns `{name, chat_mode, code_mode}` (secret-free, stale names filtered); the visibility filter is applied frontend-side and hides a server only when it is disabled in the **active** context (`isMentionableInContext`), with the "mention to enable" hint keyed on manual in that same context.
- **Wire shape:** `MCPServerConfig` no longer carries a `mode` field over JSON; add/edit/delete/reload stay on `UpdateMCPServers`, and mode changes go through `UpdateCapabilityModes("mcp", …)` with the **full replacement section**.

### PATH extensions (`mcp.path_extensions`)

- **Why it exists:** a stdio server's bare `command` (`npx`, `node`, `uvx`) is resolved by Go's `exec.LookPath`, which searches the **app's** PATH — `cmd.Env` shapes only the child's environment, never the parent's lookup — so extending the child's PATH alone cannot make a missing binary spawnable. fl1nt builds the child PATH from the host's allowlisted `PATH` (an explicit per-server `env.PATH` *replaces* it wholesale), and on macOS the host PATH comes from the **login** shell (`config.LoadShellEnvironment` runs `-l`, never `.zshrc`) — so a runtime activated only in an interactive shell, such as an nvm Node under a custom `NVM_DIR`, is invisible to the app. The fix is split along the engine boundary: c0wrk **prepends** the list to the PATH of every stdio server process (so the child's own PATH — shebangs, grandchildren — resolves the runtime too), and fl1nt's stdio factory **resolves the bare `command` against that child PATH at dial time**, so the spawn itself works.
- **Config:** `mcp.path_extensions: []string`, one directory per item. A leading `~` expands against the user's home at builder time (`resolveMCPPathExtensions`); `${VAR}` expands from the app's launch environment — fl1nt expands the composed PATH value when the gateway (re)configures the server (`serverConfigFromEntry`, from `StartGateway`/`Reconfigure`) and resolves the bare command against that PATH at dial time, so a `${VAR}` entry is always expanded before the walk that consumes it. On macOS that launch environment comes from **login-shell files only**, so `${NVM_DIR}` works only when nvm's export lives in `.zprofile`/`.zshenv`: nvm's default installer writes `.zshrc`, which the app never sources, and the entry then silently expands to a nonexistent path — for a default nvm install prefer the literal `~` spelling. An entry carrying the OS path-list separator would silently split once joined onto PATH, so it is refused rather than accepted.

  ```yaml
  mcp:
    path_extensions:
      - "~/.nvm/versions/node/v20.11.0/bin"   # leading ~ → home, at builder time
      - "${NVM_DIR}/versions/node/v22/bin"    # ${VAR} → app launch env (login shell on macOS —
                                              #   works only if NVM_DIR is exported there, not in .zshrc)
  ```
- **Gates:** load is fail-soft (`normalizeMCPPathExtensions` — empty entries dropped, separator/NUL/newline-bearing entries warned + dropped, trimmed, deduped preserving first-seen order, an emptied list becomes nil); save is fail-closed (`ValidateMCPPathExtensions` — also refuses surrounding whitespace and duplicates, exactly what load would otherwise have to heal). `config.Save` runs the same gate, so no path can persist a list the next load would heal.
- **Composition (`configToGatewayConfig`):** for every stdio entry (transport `stdio` or the empty default) with a non-empty list, `Env` is cloned and the entry's PATH variable = `composeStdioPATH(list, base)` — `base` is the entry's own PATH value when the variable is set (even an explicitly empty one, which confines the server to the extensions alone) and the process PATH otherwise. `stdioPATHKey` resolves which Env key IS the PATH variable: the exact `PATH` spelling everywhere, plus case-variant matches on Windows, whose environment names are case-insensitive (`Path` is the process-typical spelling there; on Unix a `Path` key is NOT the PATH and is never picked up). The composed value is written back under that same key (`setStdioPATH`), dropping any other case-variant spelling first on Windows — leaving two would let exec's case-insensitive env dedup (last occurrence wins) resolve the child's PATH by Go's random map iteration order. HTTP entries are untouched; with no extensions `Env` is passed through as the very same map (zero regression). The list never reaches `os.Setenv`: the agent's own `bash_exec` PATH is unaffected.
- **Bare-command resolution (fl1nt, dial time):** c0wrk forwards the entry's `Command` **verbatim** — never rewritten at config time. fl1nt's stdio command factory (`tools/mcp/stdio_path.go` `resolveStdioCommand`, called with the merged child env at every spawn) resolves a bare command — no path separator, no drive — against the PATH the child will see, which by then is the composed one: first executable match in PATH order, mirroring exec's per-platform match rules (execute bit on Unix; on Windows existence plus the PATHEXT suffixes in exec's order, the name itself first when it already carries an extension), empty PATH elements and **relative elements skipped** — a relative element would resolve against the parent's cwd (ErrDot), i.e. a workspace-controlled launch, and would disagree with the child's own search — and the hit spawns as an absolute path with `argv[0]` preserved as the configured name. Resolution re-runs on every (re)connect, so dial-time environment changes apply, which a config-time rewrite would have frozen. A miss leaves the command exactly as configured — LookPath against the app's own PATH, today's error text — so a miss never turns a working server into a broken one; path-bearing commands and HTTP entries never resolve. Resolution applies to **every** stdio server, not only entries with `path_extensions`: a bare command under a per-server `env.PATH` is now looked up against that PATH instead of the app's (before the fl1nt v0.5.1 bump, exec always searched the app's PATH), the correct reading of "an explicit per-server `env.PATH` replaces it wholesale".
- **Editing:** Settings → Capabilities → MCP Servers → **Executable PATH** (`MCPPathExtensionsEditor` — a chip list with a batched Save). `UpdateMCPPathExtensions` validates, persists, then **reconfigures the gateway** outside `configMu` under `mcpReconfigureTimeout`. Unlike a mode edit, a PATH change is topology — the child environment changes — so every stdio server reconnects to pick it up; that is why the editor batches chip edits behind one Save instead of committing per chip.

### Subagents

- The implicit roster is **auto-only** (`filterRosterAgents` in `enrichAgentContext`): a `manual` agent is hidden from `## Available Subagents` yet resolves and delegates when mentioned; a `disabled` agent is absent and its mention is discarded.
- Delegation is refused fail-closed for a disabled agent (`buildSubAgentTask`: "disabled by capabilities.agents and cannot be delegated to") — mirroring the MCP registry gate; a manual agent delegates normally, and an absent snapshot blocks nothing.
- Mentioned agents pass the `mentionedAgentsForTask` filter (auto and manual pass, disabled is dropped) before `UserAgents` reaches any execution path (Conductor, E2S, Goal). The filtered set is persisted per task (`task_agent_mentions`, the latest request's set) and a resume re-applies it through the same filter against the fresh snapshot, so an agent disabled while the task was paused is dropped on resume.

### Skills

- The router catalog is **auto-only** (`implicitSkillDescriptors` in `routeAndActivateSkills` — the single catalog assembly point for the Conductor, Goal, and resume). A `manual` skill is absent from the catalog: a hallucinated router match of it is dropped (no `SkillsActivated`), while an explicit `UserSkills` mention activates it.
- Restored routing respects the same filter (`implicitSkillNames` in `reactivateSkills` and `collectActiveSkillDescriptors`): a disabled skill named by a persisted routing decision does not reactivate on resume.
- Mentioned skills pass the `mentionedSkillsForTask` filter (auto and manual pass, disabled is dropped).

### Capability catalog (discovery cache)

Skill and Subagent Profile discovery — listing, activation and resource resolution alike — is served by one process-wide `CapabilityCatalog` ([ADR-168](../decisions/168-capability-catalog.md)); the backend keeps no listing cache of its own.

- **One read-only manager per discovery set.** The cache key is the ordered directory set (`SkillDirsForWorkspace` / `AgentDirsForWorkspace`); the value is a `*SkillManager` / `*AgentManager` every session over that set shares. Discovery priority is the set's order (first occurrence wins), exactly as before. A builder without a catalog (zero-value, most tests) scans per call.
- **At most one scan per directory per set per change.** Fifteen session or project switches over one set cost one scan of each of its directories; a different set is a different entry (a shared global directory is scanned once per distinct set, and again only after a change in it).
- **Invalidation is per directory.** Each directory carries a generation; a change in it drops every entry built over it and nothing else. `RefreshSkills` / `RefreshAgents` are an explicit, silent per-directory invalidation of the discovery set plus a re-read.
- **One watcher per directory, for the life of the process.** Global directories are registered at startup and watched when they exist; project-local and framework directories on the first lookup that finds them. Each watches its root plus its immediate subdirectories (fsnotify is not recursive), re-registered before every scan and on every change, so a new skill directory is watched before its `SKILL.md` lands and a path whose kernel watch the watcher forgot on a Remove/Rename is re-issued. One debounced batch → one invalidation → one `skills:changed` / `agents:changed`; the rescan is lazy (next read), exactly one.
- **Unwatched subdirectories.** If the root watcher cannot watch a child (including a symlink outside the root), or a link is dangling, the catalog checks the relevant `SKILL.md` or `AGENT.md` metadata on lookup. A change in existence, file identity, size, mode or modification time invalidates every set sharing the root before reuse, including across project switches. This fallback emits no change event. Cached-only diagnostics never probe the filesystem.
- **Late directories are picked up on first access.** A directory missing at the earlier read is re-probed on every read of a set containing it; the first read that finds it watches it and rescans — whether or not a watcher can be created (a watcher whose creation failed is retried after a 10 s backoff). A directory that disappears bumps its generation and drops the sets built over it, so a cached set never keeps serving a deleted directory.
- **Consistency window.** A watched edit is visible at the first read after its watcher's debounced callback (≤ ~200 ms + OS delivery); the change event is the frontend's re-fetch signal and `Refresh*` the synchronous catch-up path.

### Config surface

```yaml
capabilities:
  mcp:
    filesystem:
      chat_mode: "manual"   # auto (default) | manual | disabled
      code_mode: "auto"
  agents:
    code-reviewer:
      code_mode: "manual"
  skills:
    research-deep:
      chat_mode: "disabled"
```

- **Legacy migration:** a `mcp.servers.<name>.mode` value folds into `capabilities.mcp.<name>` **both** contexts at load — but only when the target entry carries no explicit value of its own (an explicit entry wins, all-or-nothing). `Mode` is always erased and disappears from the YAML on the next save; the canonicalized fold survives round-trips.
- **Load normalization (fail-soft):** empty → `auto` silently; an unknown value emits a load warning naming the full key (`capabilities.<section>.<name>.<field>`) and is rewritten in place, so every downstream consumer sees a canonical enum; `capabilities.mcp` names outside `mcp.servers` are dropped silently; both-empty entries are dropped; warning order is deterministic (sections skills → agents → mcp, names sorted).
- **Save validation (strict):** `ValidateCapabilities` rejects any non-empty unknown value up front with the key path and the enum members; structural cleanup (stale names, both-empty entries) is load/normalize work, not a save error.

### Wire surface

- `GetCapabilityModes() CapabilitiesInfo` returns all three sections (`skills` / `agents` / `mcp`) normalized and non-nil — each a `map[string]CapabilityModesInfo` whose `chat_mode`/`code_mode` fields always carry a canonical enum string; `capabilities.mcp` names always resolve against `mcp.servers`.
- `UpdateCapabilityModes(kind ∈ {skills, agents, mcp}, modes map[string]CapabilityModesInfo)` **replaces the whole section** (never merges): strict enum validation, stale `mcp` names trimmed, both-empty entries dropped, persistence through the common atomic config pipeline (`config:updated`), then a republish to the live builder — still under `configMu`, so the pushed `BuilderConfig` is the one just persisted. `OrchestratorBuilder.UpdateCapabilities` rewrites all three immutable snapshots (`mcp` from `mcpServerModesFromConfig`, `skills` and `agents` from `capabilityModesFromConfig`) in one write-lock pass; a cleared section publishes nil and gates nothing. Orchestrators read those snapshots through the cloning resolver getters `Build()` wires (`MCPServerModesResolver` / `SkillModesResolver` / `AgentModesResolver`), so the saved modes reach the next task entry — new task, continuation or resume — with no orchestrator rebuild and no restart, while an in-flight execution keeps the context values its own entry attached. With no builder yet the push is a no-op: construction projects the persisted section. No gateway reconfigure (see the dial rule above).
- `GetMCPStatus` / `GetMCPMentionableServers` carry `chat_mode`/`code_mode` per server (see MCP above).
- `GetMCPPathExtensions() []string` returns the stored `mcp.path_extensions` list copied out of the config lock — always an array, never nil, on a nil config too. `UpdateMCPPathExtensions(paths []string) error` replaces it wholesale: the strict gate runs first (an invalid list mutates nothing and never reaches the gateway), the edit is persisted through the common atomic config pipeline, and `ReconfigureMCP` runs afterwards — outside `configMu`, bounded by `mcpReconfigureTimeout` — so the stdio servers restart with the new PATH. When the reconfigure fails the config stays persisted and the error is returned (the gateway catches up at the next reconfigure or restart), the same ordering as `UpdateMCPServers`. An empty payload clears the setting.

## Error Handling

- Load-path value errors are fail-soft: warning + in-place canonicalization; the capability never blocks startup or a server from dialing.
- Save-path value errors are fail-closed: the update is rejected with the offending key and the enum list, and the stored config is untouched.
- A disabled capability is never an error state: UI renders it neutrally, mentions are silently discarded (the model-side refusal names the gate — "disabled by capabilities.agents"), and gated MCP calls fail with an actionable error naming the server.

## Invariants

- Every capability mode is a per-context pair: a session reads exactly the slot of its context and never the other one
- The active context (CHAT = No Project, CODE = real project) is selected once per task entry — on sends and resumes alike — and the entry's snapshots stay immutable for the whole execution; in-flight tasks never observe a settings change mid-flight
- An absent capability entry is `auto` in both contexts, and a wholly empty capabilities section reproduces the pre-capabilities behavior exactly (zero regression)
- A server is never dialed only when both its slots are `disabled`; a single-context-disabled server stays dialed and is gated only in that context
- A `disabled`-in-context capability is invisible to implicit discovery in that context, and its mention is discarded — a mention can never activate it (fail-closed for subagent delegation and skill activation alike)
- A `manual`-in-context capability stays mentionable: MCP stays dialed, subagents stay resolvable by `/agent:`, skills stay activatable by explicit mention — each becomes available task-wide after the mention
- Mode changes apply at the next task entry without rebuilding orchestrators; a both-disabled dial flip catches up at the next gateway reconfigure or restart
- Every persisted mode value the load pipeline emits is a canonical enum member; unknown values cannot survive a load
- `UpdateCapabilityModes` replaces its section atomically and never merges with the stored one
- PATH extensions reach stdio server processes only, prepended in list order before the entry's own PATH value or the inherited PATH (the entry's PATH variable is matched case-insensitively on Windows, and exactly one spelling remains after composition); a bare `command` is resolved against that composed PATH at dial time by fl1nt's stdio factory (a miss falls back to the app's own PATH with today's error), c0wrk forwards `Command` verbatim, and an empty list leaves every server's `Env` untouched — while the agent's shell PATH never changes under any of it
- Every persisted `path_extensions` entry is a single directory — non-empty, trimmed, unique, free of the path-list separator — because the save gate refuses anything the load normalizer would have to heal
- A saved PATH change is followed by a gateway reconfigure, so it takes effect without an app restart; a rejected one changes nothing
- Every skill/agent discovery entry point (listing, activation, resource resolution) reads the same catalog entry for a given discovery set, so a skill cannot be visible without being callable, or vice versa; the managers a catalog hands out are shared and read-only (never `Scan()`ed by a holder)
- A directory is scanned at most once per discovery set until a change in it (its watcher's batch, a definition metadata change, or an explicit `Refresh*` / pack-gate invalidation) is observed; a change in one directory never invalidates an entry that does not contain it
- One change in a watched directory yields exactly one `skills:changed` / `agents:changed` and at most one rescan; the workspace watcher's fallback covers only catalog directories without a live watcher, so a change is never reported twice

## Related Specs

- [tool-system/mcp-gateway.md](tool-system/mcp-gateway.md) — MCP-specific wiring: dial/reconfigure lifecycle, status reporting, mention gating and its four gate layers
- [session-lifecycle.md](session-lifecycle.md) (§ Task-scoped MCP authorization) — durable mention state, per-entry preparation, `ErrMCPAuthorizationState`
- [frontend/README.md](frontend/README.md) (§ Settings → Capabilities) — the settings surface and the session-kind-aware mention filters
- [../decisions/084-per-capability-chat-code-activation-modes.md](../decisions/084-per-capability-chat-code-activation-modes.md) — the decision (supersedes the single-mode part of ADR-077)
- [../decisions/077-explicit-mcp-server-mentions.md](../decisions/077-explicit-mcp-server-mentions.md) — the superseded single-mode MCP decision; mention grammar and task-scoped durability carry over
- [../decisions/076-unified-slash-mentions.md](../decisions/076-unified-slash-mentions.md) — the unified `/`-mention grammar
