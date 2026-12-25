# Code Review — uncommitted local changes (ADR-169: archive/delete semantics)

**Scope:** all uncommitted changes in the working tree — 80 modified + 12 untracked
files (~2,938 inserted / 465 deleted lines in tracked files, plus the new files:
`backend/session_archive_migration.go`, `backend/frontend_api_project_archive_test.go`,
`backend/session_archive_migration_test.go`, `frontend/src/components/chat/ArchivedProject*`,
`frontend/src/components/layout/ProjectArchiveConfirmDialog*`,
`frontend/src/hooks/useProjectArchiveActions*`, `specs/decisions/169-archive-delete-semantics.md`,
`specs/domains/projects.md`).

**Methodology:** per the code-review skill — full diffs read, every changed production
file read in its entirety (backend: `frontend_api_project.go`, `frontend_api_session.go`,
`frontend_api_worktrees.go`, `session/manager.go`, `session/persistence_binding.go`,
`project/{manager,persistence,project}.go`, `config/paths.go`, `events.go`,
`frontend_api.go`, `desktop/startup.go`, `session_archive_migration.go`; frontend:
api wrappers, types/guards, `ProjectSelector`, `ChatArea{,Placeholder}`, `SidebarHeader`,
`useSessionActions`, `useProjectArchiveActions`, `useProjectLoader`, `useProjectSwitchState`,
session dialogs and banners; test files scanned for weakened assertions — none found,
all test changes pin the new ADR-169 contracts). Intent verified against
ADR-169, `specs/domains/projects.md` and the synchronized contract/spec diffs.

**Verdict:** no MUST FIX findings. The backend implementation is careful — the
archive pre-flight mirrors the deletion critical-section protocol (probe → join →
release under `managedTreeMu`), the toggle targets are captured from fresh row reads,
post-flag-flip failures are fail-soft, the legacy migration is single-flight,
idempotent, fail-soft per session, and never touches dirty/locked trees. The findings
below are SHOULD FIX: real correctness gaps in the frontend half of the feature.
**No fixes have been applied** — this file is the only working-tree addition.

---

## Findings

### [1] [SHOULD FIX] — A mid-group retry of a parked ARCHIVE silently un-archives already-archived members

In `confirmBlockedAction`, the plain-failure branch (`setBlockedActionError(message);
return`, [useSessionActions.ts:567](frontend/src/hooks/useSessionActions.ts#L567))
does not shrink `blockedAction.sessionIds` the way the blocked branch does
(`sessionIds.slice(index)`). Members that already succeeded in the retry loop stay
parked, so the next confirm re-issues `archiveSessionWithOptions(id)` for them — and
the backend RPC is a **toggle** (`archiving := !info.Archived`,
[frontend_api_session.go](backend/frontend_api_session.go) `ArchiveSessionWithOptions`):
an already-archived member flips back to **live**. The code then runs
`updateSession(id, { archived: true })`, so the frontend row claims archived while
the backend row is live until a `sessions:changed` re-read converges it.

**Why it is a problem:** branch group of ≥2 sessions; member A's dirty tree parks the
group; the user confirms with the consent → A archives; member B fails with a
transient non-blocked RPC error; the user retries → A is silently un-archived. The
end state contradicts the twice-confirmed "Archive" intent, with no error surfaced.

**Suggested fix:**
a) In the plain-failure branch, also shrink the park before setting the error:
`setBlockedAction({ kind, sessionIds: sessionIds.slice(index), sessionName, ... })`
(drop succeeded members, keep the failed one and the rest);
b) make the retry direction explicit (a directional archive RPC) instead of relying
on the backend toggle;
c) defense-in-frontend: in the retry loop, skip ids the store already reports
`archived: true`.

### [2] [SHOULD FIX] — Frontend switch-target resolvers fall back to ARCHIVED projects and dead-end

Two switch entry points were not taught the archived filter that the startup pickers
got ([useProjectLoader.ts](frontend/src/hooks/useProjectLoader.ts)
`pickMostRecentRealProject`/`pickStartupRestoreTarget` both filter `!p.archived`):

- The CHAT↔CODE toggle in [SidebarHeader.tsx:27,38-44](frontend/src/components/layout/SidebarHeader.tsx#L27):
  `hasRealProject` and both `lastRealProjectId`/first-real-project lookups only
  filter `is_no_project`.
- The delete fallback in [ProjectSelector.tsx:199](frontend/src/components/layout/ProjectSelector.tsx#L199):
  `switchProjectWithState(remaining[0]!.id)` — `remaining[0]` is the most-recent
  project regardless of archive state.

The backend now refuses `SwitchProject` into an archived project with the typed
`ErrProjectArchived` plus a toast ([frontend_api_project.go](backend/frontend_api_project.go)),
and both callers swallow the rejection.

**Why it is a problem:** archive the active project (`lastRealProjectId` keeps
pointing at it), toggle CHAT, toggle CODE back → the switch is refused and the user
is left in CHAT with only a toast. Same for deleting the active project when the most
recent remaining project is archived: the frontend has already flipped its
`activeProjectId` to the archived project and reset the session store before the RPC
throws, so it lands on the archived project's read-only view while the backend's
active marker is empty (and the catch logs "Failed to delete project" although the
delete succeeded — only the fallback switch failed).

**Suggested fix:**
a) add `&& !p.archived` to both lookups and to `hasRealProject` in SidebarHeader;
b) in `handleDelete`, pick the fallback from non-archived projects
(`remaining.find((p) => !p.is_no_project && !p.archived)`), and fall back to No
Project/empty state when none is live;
c) when no live real project remains, open the Create-Project dialog (mirror the
startup picker's null case).

### [3] [SHOULD FIX] — The archived-project read-only gate is skipped when no session is active

The null-session early return hard-codes the flag off:
[ChatArea.tsx:186](frontend/src/components/chat/ChatArea.tsx#L186)
`projectArchived={false}`, and [ChatAreaPlaceholder.tsx:29-37](frontend/src/components/chat/ChatAreaPlaceholder.tsx#L29-L37)
renders a bare `<ChatInput />` in its `!sessionId` branch regardless of
`projectArchived`. ADR-169 D5 and `specs/domains/projects.md` say the banner
replaces the input shell for an archived active project — with no session selected
the full send surface stays live.

**Why it is a problem:** archiving the active project while its session list has no
selection (e.g. the active session was deleted, or the archive lands in the window
before a session restore) leaves a live input in a read-only project. A send then
auto-creates a session that fails in `CreateSession` with the generic
"no active project — create or select a project first" error (the backend cleared
its active marker on archive) — a confusing refusal that does not even carry the
typed `archived` error the UI knows how to render.

**Suggested fix:**
a) pass `projectArchived={isProjectArchived}` in the null-session early return and
render `<ArchivedProjectBanner />` in ChatAreaPlaceholder's `!sessionId` branch when
`projectArchived` is true;
b) belt-and-braces: gate ChatInput's send/auto-create on the archived-project flag.

### [4] [SHOULD FIX] — Unarchiving the project you are looking at can leave the session list empty (reconcile switch races the 250 ms re-read)

After the unarchive flag flip, the only repopulation of the session list is the
debounced `sessions:changed` re-read ([useProjectArchiveActions.ts:60-87](frontend/src/hooks/useProjectArchiveActions.ts#L60-L87)):
`ListSessions` serves the **backend's** active project, which is still the empty
state (cleared when the project was archived). The reconcile switch runs the
already-active **light path** of `switchProjectWithState`
([useProjectSwitchState.ts:63-72](frontend/src/hooks/useProjectSwitchState.ts#L63-L72)),
which deliberately performs no session-list reload, and the `project:switched`
handler does not reload sessions either (by design — "sessions:changed owns the
refresh"). So the list repopulates only if the reconcile `SwitchProject` RPC
resolves **before** the 250 ms debounce fires.

**Why it is a problem:** unarchive the active archived project while a project
switch is in flight or the backend switch takes >250 ms (serialized behind the
switch chain, slow watcher restart): the re-read applies `[]` after the switch chain
has absorbed the reconcile, and no later trigger reloads — the sidebar shows an empty
session list for a live, active project until the user switches away and back.

**Suggested fix:**
a) in `unarchive`, after the reconcile switch resolves, explicitly re-read and apply
the session list (`listSessions()` + `setSessions`);
b) make the light path re-fetch sessions when it re-activates a project;
c) at minimum, dispatch a session-list refresh when the reconcile switch completes.

### [5] [SHOULD FIX] — `isProjectInfo` does not validate the new required `archived` field (type-guard hole that fails open)

`ProjectInfo.archived` is declared required
([models.ts](frontend/src/types/models.ts)), but the boundary guard used by
`listProjects` and project-event ingestion accepts objects without it
([guards.ts:87-96](frontend/src/types/guards.ts#L87-L96)). Every consumer reads the
flag truthily, so a missing field silently renders an archived project as **live**
(no ARCHIVED section, no read-only banner, live CODE toggle target) — the guard
fails open exactly where the feature's read-only safety depends on it. The same
file's convention for newer fields (`unfinished_task_status`,
`workspace_binding` in `isSessionInfo`) validates presence + type.

**Why it is a problem:** a payload from an older backend binary/dev bridge
predating the `projects.archived` column, or any malformed row, "validates" and
archived projects load as live. The project's own rule is type safety at
boundaries; the shipped Go struct always marshals the bool, so requiring it costs
nothing.

**Suggested fix:**
a) require it: `&& typeof v.archived === 'boolean'` (fail-closed, matching the
declared required field);
b) if backward compatibility is genuinely needed, keep it optional in the guard
(`!('archived' in v) || typeof v.archived === 'boolean'`) and normalize to `false`
in the `listProjects` wrapper — but then declare it optional in `types/models.ts`.

### [6] [SHOULD FIX] — ProjectArchiveConfirmDialog's closing clause contradicts its own loss statement

The dialog first states the loss honestly ("Disk artifacts are purged: each
session's images, dumps, step dumps and logs…"), then closes with
"artifacts and indices rebuild on demand after unarchive"
([ProjectArchiveConfirmDialog.tsx:47](frontend/src/components/layout/ProjectArchiveConfirmDialog.tsx#L47)).
The purged disk-only artifacts (images, LLM dumps, step dumps, logs) do **not**
rebuild — only the artifact *directories*, managed trees and the vector index do
(ADR-169 D6). The ADR's Consequences explicitly demand the archive confirmation
state the irreversibility; the reused word "artifacts" with two meanings invites
the reading that the purged data comes back. The session-level dialog
(`SessionActionConfirmDialog`) states it correctly ("…are lost").

**Why it is a problem:** a user reading the destructive confirmation can reasonably
conclude the disk-only data is recoverable after unarchive and archive without the
export-before-archive escape hatch ADR-169/ADR-143 provide.

**Suggested fix:**
a) reword the closing clause to "the artifact directories, managed trees and the
vector index rebuild on demand after unarchive";
b) mirror the session dialog's phrasing: "…images, dumps, step dumps and logs are
lost and not recoverable — export a session before archiving if you need them."

---

## Verified clean (notable)

- Backend archive/delete parity: `prepareManagedTreeArchive` mirrors
  `prepareManagedTreeDeletion` (probe-before-touch, `CancelTask` join, terminal
  stop, release under `managedTreeMu` with re-counted owners); the flip lands inside
  the critical section on the shared path and only after a successful release on the
  last-owner path, so a blocked release leaves the row live and retryable.
- `ArchiveProject` ordering, gates and fail-soft semantics match ADR-169 D1–D6 and
  `specs/domains/projects.md` (id validation before teardown, worktree release gate,
  vector release before removal, eviction, flag flip, sweep, active-state teardown
  after the commit point). The `released[0]` vector-release shape is copied verbatim
  from the pre-existing `DeleteProject` and is not a new regression.
- `CountManagedWorktreeSessions` (`archived = 0` filter) + the two concurrent-archive
  interleavings are pinned by tests
  (`TestArchiveSessionConcurrentDuplicatesStayArchived`,
  `TestDeleteManagedSession_ArchivedCoOwnerDropsClaim`,
  `TestLegacyArchiveMigration_SharedTreeLiveOwnerKeptThenReleased`).
- The legacy migration is single-flight, idempotent (settled re-run reports zeros),
  fail-soft per session, stops on app shutdown, never touches dirty/locked trees
  (visible `session_archive_migration_blocked` note), and skips live rows twice
  (fresh row reload + `HasSession`).
- Store discipline: the `projects.archived` column has exactly one writer (the
  targeted `ArchiveProject` UPDATE); `SaveProject`'s conflict-update never touches
  it; the migration is idempotent with a default of 0 (`TestArchivedMigration_IdempotentDefaultsZero`).
- Wails bindings (`App.{js,d.ts}`, `models.ts`) expose `ArchiveProject` /
  `ArchiveSessionWithOptions` / `ProjectInfo.archived`, consistent with the
  `frontend/src/api/*` wrappers; all new RPC goes through the wrappers.
- Zustand selectors added by the change return primitives; no selector allocates;
  no raw viewport units / `*-screen` utilities / raw pointer coordinates in the
  changed UI; `project:archived` payloads are guarded at ingestion
  (`isProjectArchived`).
- Spec/contract docs are synchronized with the implementation (event catalog
  carries `project_archived` and `session_archive_migration_blocked`;
  `desktop-frontend.md` RPC rows match the code).
- Frontend test changes are renames/fixture updates (`archived: false` /
  `overrides.archived ?? false`) plus new contract tests; no assertions were
  weakened.

**No fixes were applied to the working tree; the only added file is this review.**

---

## Post-review remediation (applied in the working tree after this review)

All six findings above were subsequently fixed; each fix is pinned by tests.

1. **Retry-park shrink** — [useSessionActions.ts](frontend/src/hooks/useSessionActions.ts)
   `confirmBlockedAction`'s plain-failure branch now shrinks the parked set to
   `sessionIds.slice(index)` (mirroring the renewed-refusal branch), so a
   retry never re-issues the toggle RPC for already-archived members.
   Pinned by `useSessionActions.test.tsx` ("a mid-group plain failure shrinks
   the park: the retry never re-issues for the already-archived member").
2. **Archived switch-target filter** —
   [SidebarHeader.tsx](frontend/src/components/layout/SidebarHeader.tsx)
   (`hasRealProject` + the CODE target resolution now filter `!p.archived`,
   reusing `pickMostRecentRealProject`; no live real project opens the
   create-project dialog) and
   [ProjectSelector.tsx](frontend/src/components/layout/ProjectSelector.tsx)
   `handleDelete` (fallback: most-recent live real project → No Project →
   none). Pinned by new tests in `SidebarHeader.test.tsx` and
   `ProjectSelector.test.tsx`.
3. **Null-session read-only gate** —
   [ChatArea.tsx](frontend/src/components/chat/ChatArea.tsx) passes
   `projectArchived={isProjectArchived}` in the null-session early return;
   [ChatAreaPlaceholder.tsx](frontend/src/components/chat/ChatAreaPlaceholder.tsx)
   hoists the input-shell derivation above both branches so the `!sessionId`
   branch renders `ArchivedProjectBanner`. Pinned by two new tests in
   `ChatArea.projectArchived.test.tsx`.
4. **Guaranteed session-list repopulation after unarchive** —
   [useProjectArchiveActions.ts](frontend/src/hooks/useProjectArchiveActions.ts)
   re-reads and applies the session list after the reconcile switch resolves,
   riding the shared fetch-generation discipline of `useSessionLoader`
   (`issueSessionListFetch` / `isSessionListFetchCurrent` /
   `releaseSessionListFetch`). Pinned by four new tests in
   `useProjectArchiveActions.test.tsx`.
5. **`isProjectInfo` requires `archived`** —
   [guards.ts](frontend/src/types/guards.ts) now requires
   `typeof v.archived === 'boolean'` (fail-closed, matching the required
   field in `models.ts`). Pinned by `guards.boundary.test.ts`; the raw
   `project:switched` fixtures in `GitConfigRiskToast.test.tsx` were updated
   to carry the field.
6. **Honest dialog closing clause** —
   [ProjectArchiveConfirmDialog.tsx](frontend/src/components/layout/ProjectArchiveConfirmDialog.tsx)
   now splits the loss statement: the purged images/dumps/step dumps/logs
   "are lost and not recoverable" (with the export-before-archive escape
   hatch), while ONLY "the managed worktrees and the vector index … rebuild
   on demand after unarchive". Pinned by the updated honest-copy tests in
   `ProjectArchiveConfirmDialog.test.tsx` and `ProjectSelector.test.tsx`.
