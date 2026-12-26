# ADR-168: Capability Catalog — Per-Set Cached Skill/Agent Discovery With Per-Directory Watchers

## Status

Accepted. Records the discovery-cache mechanics referenced by [capabilities.md](../domains/capabilities.md) (§ Capability catalog) and [workspace.md](../domains/workspace.md) (§ Filesystem Watcher). It changes no discovery priority and no activation rule (ADR-084 stands untouched); it changes only how often skill and Subagent Profile directories are scanned, and what notices a change in them.

## Context

Every skill/agent discovery entry point used to build a fresh `skills.SkillManager` / `agents.AgentManager` and scan it: `GetSkillDescriptors` on every `ListSkills`, `buildSessionSkillManager` / `buildSessionAgentManager` on every orchestrator `Build()`, `ResolveSkillResourcePath` on every tool-call card. Three caches tried to hide that cost, each with its own invalidation:

- `FrontendAPI` kept DTO caches for `ListSkills` / `ListAgents`, invalidated on **every** project switch and on **every** workspace-watcher batch — any file change anywhere in the workspace, not only under `.agents/`.
- The backend restarted one watcher per global skill/agent directory, watching the directory and its immediate subdirectories; a directory that did not exist at startup was skipped "until an app restart", and `RefreshSkills` / `RefreshAgents` were documented as the only catch-up path.
- Nothing cached the per-session managers, so fifteen session or project switches meant fifteen full scans of every directory in every set.

Two constraints shaped the design. Discovery priority — project-local `.agents/skills`, then the detected SDD framework's directories, then the shared base dirs, first occurrence wins — is a tested invariant (`core/skilldirs_test.go`) and must not move. And fl1nt's managers expose no merge API: their skill/agent maps are unexported, so a `*SkillManager` over a SET of directories can only be produced by `Scan()` over that set. A third, structural one: `core/workspace` imports `core`, so package `core` cannot construct the workspace watcher it wants to reuse.

## Decision

**D1 — One catalog, keyed on the ordered directory set.** `core/capcatalog.go` (`CapabilityCatalog`) caches a read-only `*skills.SkillManager` / `*agents.AgentManager` per ordered directory set — the key is the ordered list, exactly what `SkillDirsForWorkspace` / `AgentDirsForWorkspace` return. When a builder carries a catalog, every discovery entry point (`GetSkillDescriptors`, `GetAgentDescriptors`, `buildSessionSkillManager`, `buildSessionAgentManager`, `ResolveSkillResourcePath`) goes through it; a zero-value builder with no catalog keeps the scan-per-call behavior (the legacy path most tests exercise). The returned managers are **shared across sessions and must be treated as read-only** — production code never calls `Scan()` on them; only the catalog's own construction does.

**D2 — Invalidation is per directory.** Every directory known to the catalog carries a generation; a set entry snapshots the generations of its directories *before* its scan and is valid while all of them still match (an invalidation landing mid-scan leaves the entry stale — one extra scan — never serving pre-change content). A change in one directory drops every entry built over it; a sibling set that shares the directory rebuilds too, so a directory is scanned **at most once per set per change** — once per set until a change in it is observed (its watcher's batch, or an explicit `Refresh*` / pack-gate invalidation), never per switch. `InvalidateSkillDirs` / `InvalidateAgentDirs` bump silently — the `Refresh*` RPCs return the fresh result themselves.

**D3 — One watcher per directory, for the life of the process.** Global directories are registered at startup (`WatchSkillDirs` / `WatchAgentDirs`) and watched when they exist; project-local and framework directories are watched on the first lookup that finds them. Each directory watches its root plus its immediate subdirectories — fsnotify is not recursive and `<dir>/<name>/SKILL.md` edits are invisible from `<dir>` alone — re-registered before every scan and on every change, so a skill directory created after the last scan is watched before its `SKILL.md` lands, and a path whose kernel watch the watcher forgot on a Remove/Rename is re-issued (`WatchDir` is a no-op for a path still watched). One debounced batch yields one generation bump and one `onChange(kind, dir)` → one `skills:changed` / `agents:changed`; the rescan is lazy (the next read) and therefore exactly one. A directory that does not exist yet is probed (`os.Stat`) on every read of a set containing it and watched from the first read that finds it — its appearance bumps its generation, so sets built while it was missing go stale, whether or not a watcher could be armed. A deleted directory releases its dead watcher and bumps its generation on the next probe or change, so a cached set stops serving it; a watcher that cannot be created is retried after a 10 s backoff on those reads and never blocks discovery.

**D4 — The watcher is injected.** The catalog drives a `DirWatcher` (`WatchDir` / `Close`) created by a `DirWatcherFactory`; the backend wires `workspace.NewWatcher` (its debounce, pure-Chmod and directory-Write filters carry over). A nil factory yields a catalog that caches but never observes changes — the deterministic shape the core unit tests use.

**D5 — The backend holds no listing cache of its own.** `ListSkills` / `ListAgents` read the catalog and convert to DTOs; `RefreshSkills` / `RefreshAgents` are `Invalidate*Dirs(discovery set)` plus a re-read. The catalog's change handler emits the events. A project switch invalidates nothing — a different set is a different entry, the same set is a hit (pinned by `backend/frontend_api_skills_test.go`'s `TestCapabilityCatalog_ListSkillsScansOnceAcrossSwitches`, which drives the switch through `switchProjectActivate`). The sidebar pack-gate toggle explicitly invalidates the two seeded global directories, because its own RPC answer must not wait on a watcher debounce.

**D6 — The workspace watcher keeps a scoped fallback.** The CODE and No-Project watcher callbacks hand each change batch to `InvalidatePaths`, which acts only on **known** catalog directories (`.agents/skills`, `.agents/agents`, framework directories, global directories) that have **no live watcher**, and returns their families so the backend emits the event for exactly those. A watched directory is skipped — its own fsnotify callback is the single invalidation and event source, so one change never produces a double event or a double scan. Custom commands (ADR-096) are not catalog-managed and keep their unconditional invalidation.

**D7 — Eventual consistency within the debounce.** An edit to a watched directory is visible at the first read after its debounced callback (≤ ~200 ms plus OS delivery); `skills:changed` / `agents:changed` is the frontend's re-fetch signal, and `Refresh*` remains the synchronous catch-up path. This replaces the previous "never cached" read of `GetSpecsStatus`'s callable-skill detection, which now rides the same catalog and the same event.

## Consequences

**Positive:**

- Fifteen session or project switches cost at most one scan of each directory per distinct set — not fifteen.
- Workspace churn outside skill/agent directories never rescans them.
- A directory created after startup is picked up on first access and watched from then on.
- One watcher per directory for the whole process; the backend's DTO caches, generation counters and watcher slices are gone — one cache, one invalidation protocol.
- Discovery priorities and the first-occurrence rule are unchanged (pinned through the catalog by `core/capcatalog_test.go`).

**Negative / trade-offs:**

- The set key means a directory shared by N distinct sets (the global dirs across N projects) is scanned N times over the process — bounded by the number of distinct projects, not switches.
- An edit becomes visible only after the watcher debounce, or immediately through `Refresh*`.
- The shared managers' read-only nature is a convention enforced by review and by the fact that only the catalog constructs them, not by the type system.

## Alternatives Considered

- **Per-directory managers with a merged view** (a strict one-scan-per-directory-per-process guarantee). Rejected: fl1nt exposes no merge, a merged `*SkillManager` can only come from `Scan()` over the set, and populating unexported maps through `unsafe` was rejected outright.
- **Keep the backend DTO caches on top of the catalog.** Rejected: a second cache would hide a late-created directory behind a stale DTO listing and keep two invalidation protocols coherent for no gain — the catalog already serves a set from one cached read-only manager (no rescan, no new manager per read; a read still probes the set's missing directories with `os.Stat`, D3, which is the price of the late-creation pickup this record keeps).
- **Place the catalog in `core/workspace` or a `core/` sub-package.** Rejected: `core/workspace` imports `core` (import cycle), and a sub-package importing `core/workspace` would close the same cycle through the builder.
- **A recursive `WatchTree` per skill directory.** Rejected: discovery reads only `<dir>/<name>/SKILL.md` (and `AGENT.md`); a recursive watch would follow vendored trees inside a skill for nothing.

## Related

- [capabilities.md](../domains/capabilities.md) — § Capability catalog (behavior), § Invariants
- [workspace.md](../domains/workspace.md) — § Filesystem Watcher (the catalog's per-directory watches and the scoped fallback)
- [desktop-frontend.md](../contracts/desktop-frontend.md) — `ListSkills` / `RefreshSkills` / `ListAgents` / `RefreshAgents`
- [ADR-084](./084-per-capability-chat-code-activation-modes.md) — activation modes, unchanged by this record
- [ADR-096](./096-custom-commands.md) — custom commands stay on the backend's own cache and watchers
