# ADR-169: Archive and delete semantics for sessions and projects

## Status

Accepted (amended by [ADR-170](./170-legacy-archive-cleanup-opt-in.md):
decision 7's launch-time background sweep is replaced by the opt-in consent
cleanup — a pure status scan, a startup consent modal, and an explicit run
RPC; the sweep's per-row semantics and the other decisions stand). Amends
[ADR-080](./080-session-worktrees.md) (the session-tree
lifecycle's "archiving retains the tree" clause — archiving now releases the
tree, and unarchive reuses the ADR-080 restore mechanism to recreate it) and
[ADR-082](./082-shared-managed-worktrees.md) (the owner count's "archived rows
included" reading and the same retention clause — an archived row no longer
keeps a shared tree open; the sharing rule, the reference-counted release and
the critical-section protocol stand); extends
[ADR-030](./030-session-context-restore.md) (the archived-skip rule of the
restore/switch resolvers covers archived projects, not only archived
sessions).

## Context

Archive and delete had grown into two half-implemented semantics:

- **Session archive was a database flag and nothing else.** `sessions.archived`
  flipped to 1 while the session's entire disk footprint stayed live: the
  `SessionDir` (logs, LLM dumps, step dumps, images, plans, and — for CHAT
  sessions — the per-session workspace), the managed worktree (ADR-082 counted
  archived rows as owners, "an archived session can be unarchived and runs in
  its tree again", so the tree and its uncommitted state stayed pinned), and
  the PTY terminal. Only the running task was cancelled and the session temp
  dir removed; sends refused with the typed `ErrSessionArchived`. The code
  said it plainly: "ArchiveSession keeps these files so an archived session
  restores."
- **Session delete already matched the intended end state** — the whole
  `SessionDir` (workspace included), memory eviction, blackboard stop, FK
  cascade, terminal stop, and the managed-worktree release protocol with its
  dirty/locked typed block.
- **Projects had no archive at all.** Delete removed the internal `ProjectDir`
  (never the external workspace) and cascaded session rows; "archive a
  project" was not expressible.

Two problems drove the decision. A reversible gesture pinned expensive state
indefinitely — a worktree nobody could use, a terminal nobody could type
into, disk artifacts that only a running session needs. And the two entities
gave no symmetric, honest answer to "what survives this action?" — the user
could not predict what archive keeps and what delete destroys.

## Decision

The uniform model: **archive = everything lives in the database + a clean
disk + an ARCHIVED section; delete = everything, irreversibly.** Seven
decisions implement it.

1. **Project archive is one flag on the project row; sessions are not
   cascaded.** A new `projects.archived` column gates the project; every
   session row keeps its own archived flag untouched. Archiving a project
   purges its on-disk footprint — each session's artifact directories (per
   decision 6), `worktrees/`, the project's vector-index data — but not the
   internal `Workspace/` (decision 3). Unarchive is the flag flip: lists and
   flags return exactly as they were, indices rebuild on demand.

2. **Session archive releases the managed worktree** (amends ADR-080/ADR-082
   "archiving retains the tree"). Archive runs the same release pre-flight as
   deletion — join the task, stop the terminal, count the tree's owners, then
   release — and archived rows stop counting as owners: the last live owner
   archiving releases the tree (the branch is kept, as everywhere); earlier
   owners just drop their claim. A dirty or locked tree blocks archive with
   the existing typed refusal and an explicit user confirmation retry, exactly
   like the delete path. Unarchive recreates the tree lazily from the pinned
   branch through ADR-080's restore mechanism, with its data-loss warning
   intact.

3. **The internal `Workspace/` survives project archive.** For an internal
   project the workspace is the user's project code; a reversible action
   preserves it. Project deletion keeps its existing behavior — the internal
   `ProjectDir` removed whole.

4. **The external workspace is never touched** — by archive or delete, at
   session or project level. `research/`, `papers/` and the repository's own
   state under the user's checkout are user property; c0wrk's archive and
   delete reach ends at its own `ProjectDir`. Deletion already behaved this
   way; this decision fixes it as an invariant covering archive too.

5. **Archived entities are read-only.** Sending into an archived session
   refuses with the typed `ErrSessionArchived`; sending into any session of
   an archived project refuses with a typed `ErrProjectArchived`. Archiving
   stops the entity's terminals and cancels its running tasks; restore and
   switch resolvers skip archived projects (the ADR-030 extension), and
   session lists render archived entities in their own ARCHIVED section.

6. **Unarchive restores from the database only; the CHAT per-session
   workspace is the one disk exception.** Session archive purges the
   `SessionDir` artifacts — logs, LLM dumps, step dumps, images, plans, temp —
   evicts the session from memory (metadata RPCs never resurrect it), stops
   its PTY, and cancels its task; the row stays with `archived=1`. The
   `workspace/` subdirectory (which only CHAT sessions carry; CODE sessions
   execute in the project workspace or a managed tree) survives, because it
   is the one piece of session state the database cannot reconstruct.
   Messages, tasks, facts, review state and bookmarks come back verbatim on
   unarchive; artifact directories are recreated lazily on the next open or
   send. Deletion removes everything, `workspace/` included — the two
   gestures stay crisp.

7. **Legacy archives migrate in the background at startup**, following the
   ADR-165 GC shape: background, never blocking startup, single-flight,
   idempotent, fail-soft per item. Sessions archived under the old semantics
   get their `SessionDir` artifacts purged (the CHAT `workspace/` kept). A
   managed tree whose owners are all archived is clean → released (branch
   kept); dirty or locked → skipped with a visible notice for manual
   resolution — the Git panel's `DeleteWorktree`, or unarchive-then-archive
   through the interactive protocol. A background process never silently
   deletes uncommitted work.

## Consequences

- Archiving frees what only a running session needs: trees return to the
  branch pool, terminals stop, the disk footprint collapses to the DB row.
  The ADR-082 owner count shrinks (archived rows excluded), so a shared tree
  releases when its last live owner archives.
- Archive is honest about irreversibility: database data survives verbatim,
  disk-only artifacts (images, LLM dumps, step dumps, logs) do not. The
  archive confirmation must state the loss explicitly, and exporting an
  already-archived session degrades — the disk-only extras of the ADR-143
  export are gone; export-before-archive is the escape hatch.
- A dirty worktree can no longer be parked away by archiving: the user
  commits, discards, or confirms through the typed, retryable block — the
  same parking dialog the delete path uses.
- The CHAT workspace surviving archive means No-Project sessions resume with
  their files intact; a project archive keeps the internal `Workspace/` and
  the per-session CHAT workspaces, while worktrees and vector indices rebuild
  on demand.
- ADR-030's resolvers gain the archived-project skip, symmetric to the
  existing archived-session skip: startup restore and project switches fall
  back to a non-archived project.
- The domain specs (`session-lifecycle.md`, `session-worktrees.md`, and the
  projects domain spec) are synchronized by the implementing steps; this ADR
  records the semantics, not the wiring.

## Alternatives Considered

- **Retain the worktree on archive** (the ADR-080/ADR-082 clause as written) —
  rejected: a reversible gesture pinned an expensive checkout plus its
  uncommitted state forever, and archived rows as owners kept shared trees
  alive with nobody running; the tree is recoverable from the pinned branch
  through the ADR-080 restore mechanism, so retention bought nothing the
  branch does not already provide.
- **Cascade the archived flag from the project to its sessions** — rejected:
  two flags on two row sets drift apart, and unarchive becomes an ordering
  puzzle (project first or sessions first?); a single project-level gate read
  at the use sites expresses read-only with one flag, while each session's
  own archive state stays independently meaningful.
- **Purge the internal `Workspace/` on project archive** — rejected: for an
  internal project the workspace is the user's code; destroying code on a
  reversible action is neither reversible nor honest.
- **Purge the per-session CHAT `workspace/` on session archive** (the first
  draft of this decision) — rejected: the workspace is the only CHAT-session
  state the database cannot rebuild; deletion keeps full removal so the
  archive/delete distinction stays meaningful.
- **Touch the external workspace** (for instance cleaning `research/` or
  `papers/` when their project is archived) — rejected: the external
  repository is user property; c0wrk's lifecycle actions stay contained to
  the directories c0wrk owns.
- **Silently delete dirty legacy trees during the migration** — rejected: a
  background process destroying uncommitted work at startup is the worst
  failure mode this feature could have; dirty and locked trees are skipped
  with a visible notice and left for explicit manual resolution.

## Related

- [ADR-080](./080-session-worktrees.md) — amended: archiving releases the
  tree; the pinned-branch restore mechanism is what unarchive reuses.
- [ADR-082](./082-shared-managed-worktrees.md) — amended: archived rows no
  longer count as owners; the release protocol and critical section stand.
- [ADR-030](./030-session-context-restore.md) — extended: restore and switch
  resolvers skip archived projects.
- [ADR-165](./165-dead-worktree-vector-index-gc.md) — the background-GC
  shape the legacy-archive migration follows.
- [ADR-143](./143-session-export-import.md) — export is the escape hatch for
  disk-only artifacts before archiving.
- [specs/domains/session-lifecycle.md](../domains/session-lifecycle.md) and
  [specs/domains/session-worktrees.md](../domains/session-worktrees.md) — the
  domain specs the implementing steps synchronize with this ADR.
