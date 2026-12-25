# Projects

## Purpose

The projects domain owns the lifecycle of a c0wrk project — the outermost
container of sessions, workspaces, and per-project state: creation (internal
vs external workspace), renaming, archive/unarchive with the ADR-169
semantics, deletion, and the read-only gates an archived project enforces on
its sessions. The session-level lifecycle (including the session's own
archive flag) is [session-lifecycle.md](session-lifecycle.md); this spec is
the project-level view.

## Key Files

- `backend/project/manager.go` — `Manager`: CreateProject (internal/external), DeleteProject, RenameProject, and the flag-only `ArchiveProject` (the manager owns the flag; the disk sweep, eviction, and terminal stops belong to the RPC layer)
- `backend/project/project.go` — `ProjectInfo` (with the `Archived` flag), the `ProjectStore` interface, `ErrProjectArchived`, `NoProjectID`, `AppStateKeyLastActiveProjectID`
- `backend/project/persistence.go` — `SQLiteProjectStore`: the `projects` table, the idempotent `archived` column migration, the INSERT-only upsert discipline, the targeted `ArchiveProject` UPDATE
- `backend/frontend_api_project.go` — the RPC layer: `CreateProject`, `DeleteProject`, `RenameProject`, `ArchiveProject` (the ordered teardown + sweep), `SwitchProject` (the archived-project refusal), `GetLastActiveProjectID` (the startup-restore skip), `sweepArchivedProjectDir`, `emitProjectArchived`
- `backend/frontend_api_session.go` — `rejectSendToArchivedProject` (the typed send/resume gate) and the `ListAllSessions` archived-project exclusion
- `backend/session/manager.go` — `EvictProjectSessions`: the project-archive eviction through the shared archival teardown primitive
- `backend/session_archive_migration.go` — the legacy archive migration (session rows only; projects are out of scope by construction — see § Legacy Archive Migration)
- `backend/events.go` — the `project:created` / `project:deleted` / `project:renamed` / `project:archived` / `project:switched` event constants
- `backend/config/paths.go` — `ProjectDir`, `ProjectWorkspacePath`, `ProjectVectorIndexPath`, `NewManagedWorktreesDir`, `CheckProjectWorktreesReleased`, `RemoveSessionArtifactsExceptWorkspace`
- `desktop/startup.go` — `EnsureNoProject` at startup (the legacy archive cleanup no longer launches here — it is opt-in through the consent RPC, ADR-170)
- `frontend/src/components/layout/ProjectSelector.tsx` — the project dropdown with the ARCHIVED section, search, and row actions
- `frontend/src/hooks/useProjectArchiveActions.ts` — the archive/unarchive gesture funnel (RPC toggle, store delta, failure toast, reconcile switch)
- `frontend/src/hooks/useProjectLoader.ts` — the `project:archived` subscription and the startup pickers that skip archived projects
- `frontend/src/components/chat/ArchivedProjectBanner.tsx` — the read-only input-shell replacement for an archived active project

## Core Types

```sql
-- backend/project/persistence.go (createTables)
CREATE TABLE IF NOT EXISTS projects (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	workspace_path TEXT NOT NULL,
	is_external BOOLEAN NOT NULL DEFAULT 0,
	archived BOOLEAN NOT NULL DEFAULT 0,   -- ADR-169 D1: the project-level archive flag
	created_at TIMESTAMP NOT NULL,
	last_active_at TIMESTAMP
);
```

```go
// backend/project/project.go
type ProjectInfo struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	WorkspacePath string `json:"workspace_path"`
	IsExternal    bool   `json:"is_external"`
	IsNoProject   bool   `json:"is_no_project"`
	Archived      bool   `json:"archived"`   // read-only gate (ADR-169 D1/D5)
	ResearchPins  ResearchPins `json:"research_pins"`
	CreatedAt     string `json:"created_at"`
	LastActiveAt  string `json:"last_active_at"`
}

// ErrProjectArchived: the typed read-only refusal for mutating RPCs
// (SendMessage, ResumeTask, SwitchProject) on an archived project.
var ErrProjectArchived = errors.New("project is archived: unarchive it before sending messages, resuming tasks, or switching into it")
```

```go
// backend/project/project.go (ProjectStore — the archive-relevant subset)
ArchiveProject(ctx context.Context, id string, archived bool) error
// The targeted UPDATE `projects SET archived = ?` — the column's ONLY
// writer. SaveProject writes `archived` on INSERT only: the conflict-update
// never touches it, so a full-row upsert from a stale snapshot preserves the
// flag in both directions (no resurrect, no un-archive).
```

## Flow

```
             CreateProject                 sends / resumes / switches
  (nothing) ───────────────▶ LIVE ───────────────────────────────▶ active use
                             │  ▲                                     │
              archive (D1)   │  │ unarchive (the flag flip)           │
                             ▼  │                                     ▼
                          ARCHIVED ── read-only gates (D5) ──       DELETE
                          (row + internal                                │
                           Workspace/)                                   ▼
                                                          rows cascade, ProjectDir
                                                          removed whole (internal)
```

### Project Creation

`FrontendAPI.CreateProject(name, externalPath)` → `Manager.CreateProject`:

- an **internal** project (empty `externalPath`) gets
  `config.ProjectWorkspacePath(agentDir, id)` created through
  `safeio.MkdirAllReal` (a planted or swapped-in link at the workspace root
  fails instead of redirecting it); the **No Project** pseudo-project and
  `PromoteSessionToProject` also create internal workspaces, the UI's
  Create-Project dialog always supplies an external path;
- an **external** project validates the path exists and uses it as-is — the
  workspace is user property;
- both branches canonicalize the stored path (`pathutil.CanonicalPath`:
  absolute, cleaned, symlink-resolved, on-disk-cased — containment and the
  git worktree primitives compare stored paths against RESOLVED forms,
  [ADR-158](../decisions/158-canonical-path-identity-on-disk-case.md));
- the row persists through `SaveProject` (INSERT) with `archived = 0`;
  `project:created` carries the `ProjectInfo`.

`EnsureNoProject` (desktop/startup.go, re-checked on the first config save)
creates the `__no_project__` pseudo-project with the projects directory
itself as `WorkspacePath` — it is always live: never archived, deleted, or
renamed (both layers validate the id before any destructive work).

### Project Archive (ADR-169 D1/D3/D4/D6)

`FrontendAPI.ArchiveProject(id)` toggles the flag; the ARCHIVE direction is
the full teardown, ordered like `DeleteProject`:

1. the id validates BEFORE any destructive work (empty or No Project is
   refused — the terminal sweep and ProjectDir cleanup never run for them);
2. the toggle target is captured ONCE from a fresh row read, so concurrent
   duplicates apply the same idempotent flip (#114, mirroring
   `ArchiveSessionWithOptions`);
3. `config.CheckProjectWorktreesReleased` refuses while managed worktrees
   sit in the project's container — the user archives/deletes the
   tree-owning sessions first, each through its own dirty/locked protocol
   (the recursive sweep never bypasses the explicit removal/confirmation
   protocol);
4. the project's per-root vector managers release and their data deletes
   BEFORE any directory removal (open Windows handles drop first);
5. `projectSessionIDs` snapshots every session (live and store-only, without
   restoring anything) and each session's terminal stops;
6. `Manager.EvictProjectSessions` evicts every LIVE session through the
   shared archival teardown primitive — join the running task, close
   handles, evict from memory, purge the SessionDir artifacts — while
   session rows, their own archived flags, and unfinished tasks stay
   untouched (the per-session CHAT `workspace/` survives, D6; see
   [session-lifecycle.md](session-lifecycle.md#session-archival));
7. the flag flips (`projects.archived = 1`, the targeted UPDATE) — read-only
   from here on; errors past this point are fail-soft (the flag is the
   truth, the residue is lazily rebuilt, and a surfaced error would invite
   a retry that toggles the project back);
8. `sweepArchivedProjectDir` removes each session's artifact directory (the
   per-session CHAT `workspace/` kept), the managed-worktrees container
   (marker-only or missing after the release gate), and the vector-index
   storage — the internal `Workspace/` survives (D3) and an external
   workspace is never reached (D4: the sweep touches only c0wrk-owned
   ProjectDir content and the worktrees container);
9. archiving the ACTIVE project clears the active state (§ Active-Project
   Teardown);
10. `project:archived` `{id, archived: true}` and `sessions:changed` (the
    sessions left the cross-project lists) fire.

### Project Unarchive

The flag flip ONLY (`archived = 0`): lists, flags, and unfinished tasks
return exactly as they were; the artifact directories, managed trees, and
the vector index rebuild on demand at the next open/send. The events:
`project:archived` `{id, archived: false}` + `sessions:changed`. Unarchiving
the project the user is looking at triggers an idempotent reconcile switch
from the frontend (`useProjectArchiveActions`) that re-establishes the
backend's active marker, then re-reads and applies the session list itself —
the repopulation does not depend on the `sessions:changed` re-read winning
the race against the switch chain (the already-active light path reloads
nothing by design, and the debounced re-read serves the backend's active
project — still the empty state while the switch is in flight).

### Project Deletion

`FrontendAPI.DeleteProject(id)`:

1. the id validates BEFORE any destructive work (empty or No Project is
   refused);
2. the same `CheckProjectWorktreesReleased` gate;
3. the same vector-manager release + data delete before removal;
4. every LIVE in-memory session deletes through `Manager.DeleteSession`
   (the full session teardown — the whole SessionDir, `workspace/`
   included);
5. `Manager.DeleteProject` removes the row (the FK cascade deletes
   sessions, messages, tasks, and UI state);
6. the internal `ProjectDir` removes whole; an external project removes a
   stale ProjectDir if one exists — the external workspace is never touched
   (D4);
7. the active state clears when it was the active project (§ below);
   `project:deleted` + `sessions:changed` fire.

### Read-Only Gates for an Archived Project (D5)

- `SendMessage` and `ResumeTask` refuse through `rejectSendToArchivedProject`
  BEFORE any side effect — no workspace binding (which would provision a
  tree), no activity bump, no persisted message row, no task — with the
  typed `project.ErrProjectArchived`. The session's project resolves
  without restoring anything (in-memory identity first, then the store
  row); an unresolvable session or an unreadable project row fails OPEN
  (the manager's own not-found/live-send gates own those failures);
- `SwitchProject` refuses an archived project with the typed
  `ErrProjectArchived` plus one `runtime_error` toast (`error_code`
  `project_archived`) — the frontend treats the rejected RPC as "switch did
  not happen";
- `GetLastActiveProjectID` returns `""` when the persisted last-active
  project is archived, so the startup restore skips it (the ADR-030
  archived-skip extension); the frontend's startup pickers
  (`pickStartupRestoreTarget`/`pickMostRecentRealProject`) skip archived
  projects too;
- `ListAllSessions` excludes the sessions of archived projects (they return
  on unarchive); a project-list read failure fails open — the typed send
  gate stays authoritative;
- the archive itself stops the project's terminals and evicts its in-memory
  sessions (metadata RPCs never resurrect them);
- the frontend renders the ARCHIVED project read-only: the project banner
  (`ArchivedProjectBanner`) replaces the input shell (priority over the
  session-level banner), and a racing send surfaces the backend's typed
  refusal through the transcript error card — see
  [frontend/README.md](frontend/README.md#project-selector).

### Active-Project Teardown

Archiving or deleting the ACTIVE project clears the active state to the
empty state: `activeProjectID`/`activeProjectPath`, the session-following
tracked roots (research/papers/comparisons), the Git caches
(`invalidateAllGitCaches` — a stale Git-panel focus must not resolve remote
git RPCs into the archived project's tree), and the workspace watcher close.
The clear happens AFTER the flag flip / successful deletion (the same
commit-point discipline: a failed archive leaves the active marker intact).

### Legacy Archive Migration

The legacy archive cleanup is opt-in
([session-lifecycle.md](session-lifecycle.md#legacy-archive-migration-opt-in-consent-cleanup)):
it never runs at startup — the user consents through the startup modal's
explicit run RPC (ADR-170). The cleanup covers SESSION rows only: no
project archive existed before ADR-169, so there is no legacy project state
to migrate — a project archived under the current semantics is already at
the end state by construction. The consented run never touches project
rows; its dirty/locked-tree notice (`session_archive_migration_blocked`)
names sessions and their trees, not projects.

## Invariants

- The `projects.archived` column is written by the targeted `ArchiveProject`
  UPDATE alone; a full-row `SaveProject` upsert writes the flag on INSERT
  only and preserves it on conflict in both directions.
- Archiving a project leaves every session row's own archived flag
  untouched; the project flag is the single read-only gate, read at the use
  sites (send, resume, switch, restore, list).
- Unarchiving is the flag flip only; every database row returns exactly as
  it was, and disk artifacts rebuild lazily.
- The internal `Workspace/` survives project archive; project deletion
  removes the whole internal `ProjectDir`.
- An external workspace is always preserved by both archive and delete;
  c0wrk's lifecycle reach ends at its own `ProjectDir` and the worktrees
  container (ADR-169 D4).
- Archiving a project purges its c0wrk-owned disk footprint — each session's
  artifacts (the per-session CHAT `workspace/` surviving), the
  managed-worktrees container, and the vector-index storage — with the
  per-root vector managers released before any removal so open handles drop
  first.
- An archived project is read-only: sends and task resumes refuse with the
  typed `ErrProjectArchived` before any side effect, project switches and
  the startup restore skip it, its sessions stay out of the cross-project
  lists, and its terminals stop.
- The managed-worktrees release gate (`CheckProjectWorktreesReleased`)
  always precedes recursive project cleanup (archive and delete alike);
  worktree removal keeps its explicit dirty/lock confirmation protocol.
- Post-flag-flip archive failures are fail-soft: the archived flag is the
  truth, the residue is idempotent, and a surfaced error never invites a
  retry that toggles the project back.
- The No Project pseudo-project is always live: archive, delete, and rename
  refuse it at both layers, validating the id before any destructive work.
- Stored workspace paths are canonical (absolute, symlink-resolved,
  on-disk-cased) at creation time, so containment and git primitives match
  the resolved forms.
- The projects directory and internal workspace roots are created through
  real-directory semantics: a planted link fails closed at construction, and
  every manager operation fails closed for the process lifetime (the failure
  is re-evaluated only at the next startup).
- Every project-store round-trip is bounded by a 15 s deadline
  (`storeOpTimeout`); the project-switch critical section derives its store
  reads from one switch-scoped deadline instead of stacking per-op bounds.
- Concurrent duplicate archive/unarchive calls apply the same idempotent
  flip: the toggle target is captured from a fresh row read before any
  work.
- Archiving or deleting the active project clears the active state, tracked
  roots, Git caches, and the watcher to the empty state — after the commit
  point, never before.

## Configuration

The projects domain reads no `config.yaml` section. Its on-disk layout
derives from the agent directory (`~/.c0wrk`, `config.DefaultAgentDir` —
see [configuration.md](configuration.md)); the 15 s store round-trip bound
and the switch-scoped deadline are code constants
([workspace.md](workspace.md) documents the switch-section stacking).

## Extension Points

- **A new project-level mutation** follows the ordering discipline:
  validate the id before any destructive work, capture the toggle/row state
  from a fresh read, run every fallible step before the commit point, then
  flip the store and emit the list-affecting events
  (`project:<verb>` + `sessions:changed` when sessions are affected).
- **A new read-only gate for archived projects** reads the flag at its own
  use site (the `rejectSendToArchivedProject` pattern — resolve the project
  without restoring, fail open on unreadable rows, refuse typed before side
  effects); no gate re-reads the flag through the session manager.
- **A new project-store column** ships with an idempotent
  `columnExists`-guarded `ALTER TABLE` migration in
  `backend/project/persistence.go` and a `ProjectStore` method whose writer
  matches the column's mutation surface (the `ArchiveProject` targeted
  UPDATE is the reference for single-column flags).
- **A new disk footprint under ProjectDir** joins the archive sweep
  (`sweepArchivedProjectDir`) and the delete path together — a reversible
  gesture keeps only what the database can rebuild.

## Related Specs

- [ADR-169](../decisions/169-archive-delete-semantics.md) — the archive/delete semantics this domain implements (D1/D3/D4/D5/D6/D7).
- [session-lifecycle.md](session-lifecycle.md) — the session-level lifecycle: § Session Archival (the shared teardown primitive), § Legacy Archive Migration (the opt-in consent cleanup, ADR-170), § Session Promotion (CHAT → CODE project).
- [session-worktrees.md](session-worktrees.md) — the managed-worktree release protocol both project cleanup paths gate on.
- [workspace.md](workspace.md) — the workspace/watcher/vector side of the project switch and teardown (the storage-side invariants of the archive sweep).
- [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the Projects RPC surface (`CreateProject`/`DeleteProject`/`RenameProject`/`ArchiveProject`/`ListProjects`/`SwitchProject`/`GetLastActiveProjectID`).
- [contracts/event-catalog.md](../contracts/event-catalog.md) — `project:created`/`project:deleted`/`project:renamed`/`project:archived`/`project:switched`, and the `runtime_error` codes `project_archived` and `session_archive_migration_blocked`.
- [frontend/README.md](frontend/README.md) — § Project selector (the ARCHIVED section, search, row actions, the click invariant) and § Main chat area (the read-only banner).
- [ADR-030](../decisions/030-session-context-restore.md) — the startup restore whose archived-skip rule covers archived projects (extended by ADR-169).
- [ADR-081](../decisions/081-vector-per-root-registry.md) — the per-root vector manager registry released before archive/delete removals.
- [ADR-082](../decisions/082-shared-managed-worktrees.md) — the shared-worktree owner counting the release gate protects.
