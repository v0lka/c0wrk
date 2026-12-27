# ADR-170: Legacy archive cleanup is opt-in

## Status

Accepted — amended by [ADR-171](./171-permanent-legacy-cleanup-failures.md):
decision 4's "the next launch offers the cleanup again" holds only until a
run ends with `failed > 0` — from then on a persisted frontend `attention`
flag stops the startup re-offer and the status-bar badge re-opens the
failed run's report, while the read-only residue behind such failures is
removed at the cause through `internal/fsutil.RemoveAll`; the other
decisions stand. Amends [ADR-169](./169-archive-delete-semantics.md)
decision 7 — the launch-time background sweep over pre-ADR-169 archived rows
is replaced by an explicit consent flow; the sweep's per-row semantics
(artifact purge with the CHAT workspace kept, ownerless clean-tree release,
the never-touch rule for dirty/locked trees) stand unchanged, as do
ADR-169's other six decisions.

## Context

ADR-169 D7 converged pre-ADR-169 archived rows to the new archive semantics
automatically: a background sweep launched after backend readiness purged
the legacy rows' SessionDir artifacts (and released their ownerless trees)
on every startup, idempotently, fail-soft per session.

The gap is consent. The new single-session archive gesture warns about the
irreversible artifact loss in a confirmation dialog — but users who
archived sessions under the OLD version never saw that dialog and never
agreed to anything: on their first launch of the new build, the migration
silently deleted their images, plans, LLM dumps, step dumps and logs. The
dirty-worktree case got a visible note and manual resolution (D7's
"never discard uncommitted work" rule), but every OTHER disk artifact of a
legacy archive was destroyed without a prompt. That is the same failure
class ADR-169 rejected in its alternatives — "a background process silently
deleting uncommitted work at startup" — extended from trees to artifacts:
a startup process destroying user data the user cannot see being destroyed,
with export-before-archive (ADR-143) as the unadvertised escape hatch that
only helps if invoked BEFORE the first launch.

## Decision

The bulk cleanup of legacy archives is **opt-in**: the sweep never runs at
startup, and nothing on disk changes until the user explicitly consents.

1. **One trigger — the explicit RPC.** `RunLegacyArchiveMigration`
   (`backend/frontend_api_archive_migration.go`) executes the sweep
   synchronously and reports what it did
   (`migrated` / `blocked` / `failed`). The startup launch
   (`StartLegacyArchiveMigrationBackground` from `desktop/startup.go`) is
   removed; the sweep engine (`runLegacyArchiveMigration`,
   `backend/session_archive_migration.go`) keeps its contracts —
   single-flight (a concurrent RPC fails with an explicit "already
   running"), idempotent, fail-soft per session, shutdown-resumable between
   sessions, and the dirty/locked-tree never-touch rule with its visible
   note.
2. **A pure status scan drives a startup consent modal.**
   `GetLegacyArchiveMigrationStatus` counts the archived rows that still
   hold SessionDir artifact entries — the sweep's own settled-state
   detector (`sessionArtifactsPresent`) — without touching anything, and
   skips live rows and in-memory sessions exactly as the run does. The
   frontend pulls it on mount and on `backend:ready`
   (`hooks/useLegacyArchiveCleanup`) and renders the consent modal
   (`components/layout/LegacyArchiveCleanupDialog`) when candidates > 0:
   the honest loss inventory of the single-session archive confirmation
   (what is deleted, what survives, that dirty trees are never touched,
   that a cancelled cleanup leaves everything as-is), a "Clean up now"
   action wired to the run RPC, the run's result report, and an in-place
   retry for a refused or failed run.
3. **"Don't show again" is frontend-persisted.** The checkbox persists the
   dismissal to localStorage
   (`c0wrk-legacy-archive-cleanup-dismissed`, the `legacyArchiveCleanupStore`
   partialized state) — a desktop UX preference in the soundStore/themeStore
   convention, deliberately NOT backend config: the backend never consults
   it, because the safety property is structural — without the explicit run
   RPC nothing is deleted, with or without a dismissal. A plain "Not now"
   leaves the modal to re-offer itself on the next launch while candidates
   > 0.
4. **Retry stays honest.** A partially failed or interrupted run leaves
   candidates > 0, so the next launch offers the cleanup again
   (idempotently — settled rows contribute nothing); a successful run
   settles the count to zero and the modal never returns.
5. **The blocked-tree note fires per cleanup run** (a run that still
   encounters the tree emits it), replacing D7's "repeats on every launch":
   with no automatic sweep there is no automatic re-fire. The tree stays
   visible in the Git panel's worktree list, which is the durable surface
   for manual resolution.

## Consequences

- Users who archived sessions under the old version see the same honest
  warning the new archive dialog gives, before anything is deleted; their
  data survives until they consent (or forever, if they dismiss).
- Legacy rows keep their old-semantics disk footprint while unconsented —
  disk usage is traded for consent. A legacy row even retains MORE
  exportable data than a new-archived one (disk-only extras are still
  present); export-before-cleanup remains the escape hatch, now with a
  window to use it.
- Unarchive of an unconsented legacy row behaves exactly as before (the
  artifacts are still on disk); re-archiving it goes through the new
  interactive dialog with its own confirmation — the row converges to the
  new semantics through normal use, no migration needed.
- The modal adds one startup RPC pull (pure, fail-soft, `backend:ready`
  retry — the tray-crash-guard-notice pattern) and one App-root store; the
  backend gains a two-method RPC surface and loses the background launcher.
- The every-launch re-fire of the dirty-tree note is gone (see decision 5);
  the note's content and channel (`runtime_error`,
  `session_archive_migration_blocked`) are unchanged.

## Alternatives Considered

- **Keep the automatic sweep, add a startup notification** — rejected: a
  notification after the fact does not restore deleted artifacts, and a
  notification before the fact IS a consent modal without the opt-out
  plumbing; the destructive action is the part that needs gating, not the
  messaging around it.
- **Persist the dismissal in backend `config.yaml`** — rejected: the flag
  gates a UI presentation only, and putting it in config implies the
  backend could act on it; keeping it frontend-side makes the safety
  property structural (no RPC, no deletion — the dismissal cannot
  accidentally become a "run silently" switch).
- **Run the sweep automatically but only after the user's first explicit
  archive gesture in the new version** — rejected: implicit state transfer
  ("you used the new archive once, so the old ones are fair game") is not
  consent; the artifacts being deleted belong to different sessions than
  the one just archived.
- **Re-prompt on every launch with no dismissal option** — rejected: a nag
  loop the user cannot opt out of trains reflexive confirming, the opposite
  of informed consent; the checkbox keeps the choice reversible (clearing
  the localStorage key re-arms the modal).

## Related

- [ADR-169](./169-archive-delete-semantics.md) — amended: decision 7's
  launch-time sweep becomes the opt-in consent cleanup; D6's archive
  semantics and the never-touch rule for dirty trees are what the modal
  copy states.
- [ADR-143](./143-session-export-import.md) — export-before-cleanup is the
  escape hatch for disk-only artifacts.
- [ADR-165](./165-dead-worktree-vector-index-gc.md) — the GC shape D7
  borrowed; the launch-time trigger is what this ADR removes for the
  archive cleanup.
- [specs/domains/session-lifecycle.md](../domains/session-lifecycle.md)
  (§ Legacy Archive Migration) and
  [specs/contracts/desktop-frontend.md](../contracts/desktop-frontend.md) —
  the domain spec and RPC contract synchronized by the implementing steps.
