# ADR-171: Permanent legacy archive cleanup failures

## Status

Accepted — amends [ADR-170](./170-legacy-archive-cleanup-opt-in.md)
decision 4 ("retry stays honest"): the unconditional next-launch re-offer
holds only until a run ends with `failed > 0`; from then on a persisted
frontend `attention` flag stops the startup re-offer and the sidebar-header
badge re-opens the failed run's report instead, while the read-only residue
that turned cleanup failures permanent is removed at the cause through
`internal/fsutil.RemoveAll`. ADR-170's other decisions stand.

## Context

ADR-170 D4 made the cleanup self-healing by re-offer: a partially failed or
interrupted run leaves candidates > 0, so the next launch offers the cleanup
again, idempotently. The rule presumes a failure is transient — that the
next run, or the next OS state, clears it. In practice the dominant failure
was permanent, and the rule turned into a loop with a predetermined outcome.

- **The cause — read-only residue.** A tool run may leave a
  Go-module-cache-shaped tree under a session's `temp/` (directories 0555,
  files 0444 — the layout the Go module cache writes). The stock
  `os.RemoveAll` refuses to unlink inside a directory that lacks the
  owner-write bit, so the sweep's artifact purge fails with
  `permission denied` on that session — every run, identically, because
  nothing between two runs changes the mode bits. The residue that
  motivated this ADR amounted to ~37 GB on one machine.
- **The symptom — a nag with no exit.** Under D4 each launch re-counted the
  row as a candidate and re-opened the consent modal; the user confirmed,
  the run failed on the same rows, the report showed the same failures,
  and the next launch asked again. That is the "nag loop the user cannot
  opt out of" ADR-170 rejected in its own alternatives, now reached
  through the failure path rather than the dismissal path. The row could
  never settle, so the "don't show again" checkbox was the only way out —
  and it hides the residue instead of removing it.
- **The visibility gap once the loop is broken.** If the re-offer simply
  stops after a failure, the failure becomes invisible: the report lived
  only in the modal's result view, and the modal was the only re-entry. A
  permanently failing cleanup nobody can see is worse than a nag — the user
  loses both the disk and the knowledge that the disk is still there.

Two properties are therefore needed together: failures of this class must
stop happening (fix the cause, not the report), and a failure that does
happen must stay visible and reachable without the modal re-offering itself
(break the loop, keep the surface).

## Decision

1. **Force-remove through `internal/fsutil.RemoveAll` — the purge primitive
   behind every c0wrk-owned removal.** The archive artifact purge
   (`RemoveSessionArtifactsExceptWorkspace`, one entry at a time), the
   delete teardown's whole-SessionDir removal, the store-only archive leg,
   the unrestorable-session delete fallback and the project directory
   removal all go through one primitive: a fast-path `os.RemoveAll`; on
   failure the tree is walked WITHOUT following symlinks, every directory
   — the root included — gets its owner-write bit restored
   (`os.Chmod(dir, mode|0o200)`), and `os.RemoveAll` is retried once. The
   retry's error is the verdict; a missing path is a no-op. Symlinks are
   unlinked as links and never chmod-ed through (a link's target outside
   the tree is not c0wrk's to make writable); the PARENT of the path is
   never chmod-ed (unlinking the path itself needs write permission on the
   parent, which the caller owns). Chmod and walk failures never abort the
   pass — they are joined into the retry's error. The legacy cleanup's
   artifact step therefore migrates a read-only residue under `temp/` like
   any other artifact instead of counting it as a per-session failure the
   modal would re-offer on every launch. The primitive is scoped by its
   callers, not by a policy of its own: every path handed to it is
   c0wrk-derived (`config.SessionDir` / the project dir), never a
   wire-supplied path, and the slow path runs only after the plain removal
   has already failed — a writable tree pays one walk and nothing else.
2. **A failed run is visible outside the modal — the persisted `attention`
   flag and the sidebar badge.** When a run ends with `failed > 0`,
   `legacyArchiveCleanupStore` raises its persisted `attention` flag with
   that run's report persisted alongside as its content (the storage key
   `c0wrk-legacy-archive-cleanup-dismissed` is kept so an existing
   dismissal survives the upgrade; the payload version is bumped 1 → 2 and
   every hydration runs the same normalization: the report is validated
   with the real `isLegacyArchiveCleanupResult` guard, a missing or
   malformed report can never leave the flag set, a dismissal always
   wins). While the flag stands, `LegacyArchiveCleanupBadge` renders in the
   STATUS BAR (`StatusBar`, after the goal indicator) — the native-title
   tooltip pattern of the bar's other indicators, always in layout: the
   status bar is width-independent, so the cue is never guarded out of
   sight (the badge owns a leading separator that disappears with it).
   A click re-opens the dialog in its RESULT view (`openResult`): the
   summary, the failure list with its per-row Reveal
   (`RevealLegacyArchiveSessionDir`), a "Try again" that re-runs the sweep
   through the same explicit RPC — the result view stays up while the
   retry runs or is refused, the report being retried from being the
   context — and the "Don't show again" checkbox, rendered in every
   closable view and reset on each one. The flag is lowered by exactly two
   events: a clean re-run (`failed = 0`) or a dismissal (which lowers it
   with the flag and drops the report). An interrupted run — no report
   reached the frontend — raises no attention, so the next launch still
   offers the cleanup as ADR-170 D4 describes.
3. **The automatic breaker — one failed run trips the startup re-offer.**
   The modal opens only for a fresh, dismissal-free, attention-free,
   untouched state: `pullStatus` opens it when
   `candidates > 0 && !dismissed && !attention && phase === 'idle'`. The
   trip condition is a single `failed > 0` — no threshold, no user setting,
   no backend state — because the modal's re-offer is per-launch and the
   cost of one more failed launch is exactly the noise being avoided: the
   same report on every launch is noise, not information. The breaker
   resets only through the two settling events of decision 2. ADR-170's
   safety property is untouched: the backend never consults the frontend
   flags, and nothing is deleted without the explicit run RPC — the badge
   re-opens a report, it never triggers a run by itself.

## Consequences

- The dominant permanent failure class disappears at the cause: a
  read-only Go-cache residue under `temp/` is removed like any other
  artifact, so that class of residue becomes purgeable and the row settles
  instead of failing forever.
- A failure that remains (a squatter file owned by another user, a locked
  directory, an immutable flag, a full disk) is a per-session failure row
  with its Reveal affordance — resolved outside the app — and it no longer
  costs a modal on every launch: one failed run flips the surface from
  push (modal per launch) to pull (badge until settled or dismissed).
- The failure outlives the restart: the report is persisted with the flag,
  so the badge has content after a relaunch; rehydration can never show a
  badge without a report, and a dismissal always wins over a stale flag.
- ADR-170 D4's re-offer is now conditional — it holds while no run has
  failed (including after an interrupted run) and yields to the badge
  after one has. The "don't show again" checkbox is no longer the only
  exit from a failing cleanup, and ticking it is a choice rather than an
  escape.
- The badge lives in the status bar rather than the sidebar header on
  purpose: the header row is at capacity with the Radar and the CHAT/CODE
  toggle (a fourth icon button only fits from ~312px of header content
  width, while the default sidebar is 20% of the screen — 288px at 1440px),
  so a header badge would be width-guarded out of layout on exactly the
  default-width setups that need the cue. The status bar has no width
  budget, so the attention cue is always visible; the cost is one icon
  button in the bar while attention stands.
- The removal primitive's blast radius grows by one chmod per directory on
  the slow path. Contained by construction: the slow path runs only after
  `os.RemoveAll` failed, only the owner-write bit is restored, only on
  directories inside the path, never through a symlink, never on the
  parent, and every caller passes a c0wrk-derived path.
- The frontend store carries a second persisted flag and a persisted
  report (payload version 2 with normalization on every hydration); the
  backend surface is unchanged — no new RPC, no schema change, no attempt
  bookkeeping.

## Alternatives Considered

- **Purgeability probe (pre-flight)** — count as a candidate only the rows
  a probe shows purgeable, so the modal never offers a run that is
  predetermined to fail. Rejected: a probe cannot predict the removal's
  outcome without doing the work — the residue sits deep in the tree, so
  an honest probe is a full walk per row, run twice (probe, then purge); a
  probe-pass is not a purge guarantee (the state can change in between);
  and worst of all, excluding a row from the count would report zero
  candidates while the residue stays on disk — hiding the very bytes the
  user wants gone. The cause is fixed by the removal primitive (decision
  1), not by predicting its failure.
- **Attempt counter in the database** — persist per-row attempt counts
  server-side and stop re-offering after N failures. Rejected: it moves a
  UI presentation policy into the backend — the reasoning ADR-170 applied
  to the dismissal flag (backend state implies backend action); a per-ROW
  counter conflates "this row failed" with "this user has seen the
  failure" and is not per user profile; it needs a schema migration for a
  presentation concern; and it still re-offers N times before stopping,
  where one predetermined failure already establishes that the next
  launch's offer is noise. The frontend `attention` flag is one persisted
  boolean living where the modal's state machine already lives.
- **Keep the automatic re-offer after a failure (ADR-170 D4 unchanged)** —
  rejected: that is the loop this ADR exists to break. A predetermined
  failure presented as a choice on every launch is not consent and trains
  reflexive confirming; the user's only exit was dismissing the modal,
  which hides the residue instead of removing it.
- **Chmod the whole tree before every removal** — rejected: a writable
  tree would pay a second full walk plus a chmod per directory for
  nothing; the fast path keeps the common case at one walk, and the slow
  path runs only when the plain removal has already failed.

## Related

- [ADR-170](./170-legacy-archive-cleanup-opt-in.md) — amended: decision 4's
  unconditional re-offer becomes conditional on a failed run; its opt-in
  trigger, consent modal, frontend-persisted dismissal and per-run
  blocked-tree note stand.
- [ADR-169](./169-archive-delete-semantics.md) — the archive semantics the
  cleanup converges rows to; the never-touch rule for dirty/locked trees
  is unchanged by this ADR.
- [ADR-165](./165-dead-worktree-vector-index-gc.md) — the GC shape the
  sweep borrowed; its fail-soft per-item reporting is what decision 2
  makes durable.
- [ADR-143](./143-session-export-import.md) — export-before-cleanup is the
  escape hatch for disk-only artifacts.
- [specs/domains/session-lifecycle.md](../domains/session-lifecycle.md)
  (§ Session Archival — the purge primitive; § Legacy Archive Migration) —
  the primitive's contract and the re-offer rule synchronized by the
  implementing steps.
- [specs/contracts/desktop-frontend.md](../contracts/desktop-frontend.md)
  (Session RPCs) — `RunLegacyArchiveMigration`'s `failures` rows and
  `RevealLegacyArchiveSessionDir`, the surfaces the badge re-opens.
- [specs/domains/frontend/stores.md](../domains/frontend/stores.md)
  (`legacyArchiveCleanupStore`) — the persisted `attention` flag, the
  `pullStatus` gate and `openResult`.
- `internal/fsutil/fsutil.go` (`RemoveAll`),
  `backend/session_archive_migration.go` (the sweep),
  `frontend/src/stores/legacyArchiveCleanupStore.ts`,
  `frontend/src/components/layout/LegacyArchiveCleanupBadge.tsx` and
  `frontend/src/components/layout/LegacyArchiveCleanupDialog.tsx` — the
  backend and frontend halves of the decision.
