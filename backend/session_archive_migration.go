package backend

// Legacy archived-session migration (ADR-169 D7, the ADR-165 GC shape).
//
// Sessions archived under the OLD semantics are a database flag and nothing
// else: `sessions.archived = 1` while the entire disk footprint stayed live —
// the SessionDir artifacts (logs, LLM dumps, step dumps, images, plans, temp)
// and, for a managed session, the pinned worktree. The new model (ADR-169,
// implemented by the archive RPC paths) is "everything lives in the database
// + a clean disk": this sweep brings the legacy rows up to it.
//
// One trigger — startup, after the backend is ready — mirroring the
// dead-worktree vector GC (ADR-165): background (never blocking startup),
// single-flight, idempotent (a second run finds everything settled and
// reports zeros), and fail-soft PER SESSION (one session's failure is a Warn
// and the sweep continues; the next launch retries it).
//
// Per archived row the sweep: purges the SessionDir artifacts through the
// archive purge primitive (`config.RemoveSessionArtifactsExceptWorkspace`,
// keeping the CHAT `workspace/` — the one disk state the database cannot
// rebuild) and releases the row's managed tree when no LIVE row binds it
// anymore (ADR-169 D2: archived rows hold no claim) through the same
// `worktrees.Owner` release the delete/archive RPC paths use — the branch is
// never deleted. A dirty or locked tree is NEVER touched by a background
// process: it stays in place with a visible `runtime_error` note for manual
// resolution (the Git panel's DeleteWorktree, or unarchive-then-archive
// through the interactive protocol).
//
// Concurrency: the row is re-loaded before anything is touched (the
// enumeration may be stale — the user may have unarchived or deleted the
// session), an in-memory session is live by definition (archive evicts; only
// a mutating user-intent entry point restores), and the tree release counts
// live owners WITHOUT self-exclusion so the `archived = 0` filter doubles as
// the guard: a row the user unarchived mid-sweep counts as the live owner it
// now is and pins its tree. The release itself runs inside the
// adoption↔release critical section (`managedTreeMu`), re-counting owners.
//
// Projects are out of scope: no project archive existed before this change
// (ADR-169 D7 — the project-level migration is not legacy cleanup).
//
// See specs/decisions/169-archive-delete-semantics.md (D7),
// specs/decisions/165-dead-worktree-vector-index-gc.md (the GC shape) and
// specs/domains/session-lifecycle.md (§ Legacy Archive Migration).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/session"
)

// legacyArchiveMigrationErrCode is the runtime_error error_code of the
// dirty/locked-tree notice the migration raises (the note that a legacy
// archive's worktree was kept for manual resolution — the toast channel the
// storage-liveness advisory uses; specs/contracts/event-catalog.md).
const legacyArchiveMigrationErrCode = "session_archive_migration_blocked"

// legacyArchiveMigrationResult reports what one sweep actually did. The
// counts are the idempotency probe (a settled re-run reports zeros) and the
// honesty of the summary Info line: only sessions whose disk state changed
// this run count as migrated, exactly like the dead-worktree GC counts
// removals rather than candidates (ADR-165).
type legacyArchiveMigrationResult struct {
	// migrated counts sessions whose artifacts were purged this run.
	migrated int
	// blocked counts managed trees kept for manual resolution (dirty or
	// locked; the visible note was emitted).
	blocked int
	// failed counts per-session failures (Warn-logged, fail-soft).
	failed int
}

// runLegacyArchiveMigration is the startup sweep: enumerate the archived
// rows and bring each to the new archive semantics. Single-flighted — a
// concurrent run (there is no second trigger today; the guard exists so a
// future one cannot double-process) is a plain skip. A shutdown (the app
// context ending) stops the sweep between sessions; the next launch resumes
// it, idempotently. Unexported: the desktop startup adapter
// (StartLegacyArchiveMigrationBackground) and the in-package tests are the
// only callers — an exported FrontendAPI method would join the bound Wails
// RPC surface.
func (f *FrontendAPI) runLegacyArchiveMigration() legacyArchiveMigrationResult {
	f.seedAcquire()
	if !f.tryAcquireLegacyArchiveMigration() {
		return legacyArchiveMigrationResult{}
	}
	defer f.releaseLegacyArchiveMigration()

	if f.store == nil {
		return legacyArchiveMigrationResult{}
	}
	ctx, cancel := context.WithTimeout(f.ctx(), sessionStoreOpTimeout)
	sessions, err := f.store.ListSessions(ctx)
	cancel()
	if err != nil {
		f.log().Warn("legacy archive migration: cannot enumerate sessions; retrying on the next launch",
			"error", err)
		return legacyArchiveMigrationResult{}
	}

	var res legacyArchiveMigrationResult
	for i := range sessions {
		if !sessions[i].Archived {
			continue // live rows own their disk state; the sweep never touches them
		}
		if f.ctx().Err() != nil {
			f.log().Debug("legacy archive migration stopped: app shutting down")
			return res
		}
		migrated, blocked, err := f.migrateLegacyArchivedSession(sessions[i].ID)
		if err != nil {
			res.failed++
			f.log().Warn("legacy archive migration: session failed; retrying on the next launch (fail-soft)",
				"session_id", sessions[i].ID, "error", err)
			continue
		}
		if migrated {
			res.migrated++
		}
		if blocked {
			res.blocked++
		}
	}
	if res.migrated > 0 || res.blocked > 0 {
		f.log().Info("legacy archive migration: brought archived sessions to the new archive semantics",
			"migrated", res.migrated,
			"trees_kept_for_manual_resolution", res.blocked,
			"failed", res.failed)
	}
	return res
}

// tryAcquireLegacyArchiveMigration takes the migration's single-flight flag.
// Unlike the dead-worktree GC (two triggers, a waiting startup run) the
// migration has one trigger, so a contended call is a plain skip: true when
// the flag was taken, false when a sweep is already running.
func (f *FrontendAPI) tryAcquireLegacyArchiveMigration() bool {
	f.legacyArchiveMigrationMu.Lock()
	defer f.legacyArchiveMigrationMu.Unlock()
	if f.legacyArchiveMigrationInFlight {
		return false
	}
	f.legacyArchiveMigrationInFlight = true
	return true
}

// releaseLegacyArchiveMigration releases the single-flight flag.
func (f *FrontendAPI) releaseLegacyArchiveMigration() {
	f.legacyArchiveMigrationMu.Lock()
	f.legacyArchiveMigrationInFlight = false
	f.legacyArchiveMigrationMu.Unlock()
}

// migrateLegacyArchivedSession brings one archived row to the new archive
// semantics: release its managed tree when no live row binds it anymore,
// then purge the SessionDir artifacts (the CHAT `workspace/` kept). Returns
// (migrated, blocked, err): migrated reports that this run actually removed
// disk state; blocked reports a dirty/locked tree kept for manual
// resolution (the visible note was emitted — its SessionDir artifacts are
// still purged, only the tree stays); err is a per-session failure the
// caller logs and continues past (fail-soft).
func (f *FrontendAPI) migrateLegacyArchivedSession(id string) (migrated, blocked bool, err error) {
	f.seedAcquire()

	// Fresh row: the enumeration may be stale — the user may have unarchived
	// or deleted the session since the list was read. A live row owns its
	// disk state (unarchive is the flag flip and the session runs again); a
	// deleted row owns nothing (deletion removed the whole SessionDir).
	ctx, cancel := context.WithTimeout(f.ctx(), sessionStoreOpTimeout)
	info, err := f.store.LoadSession(ctx, id)
	cancel()
	if err != nil {
		return false, false, fmt.Errorf("reload archived session: %w", err)
	}
	if info == nil || !info.Archived {
		return false, false, nil
	}

	// In-memory = live: archive evicts the session, and only a mutating
	// user-intent entry point restores it — a row whose session the manager
	// holds is a session the user is actively using, never a migration
	// target.
	if cell := f.appCell(); cell != nil {
		if mgr := cell.Manager(); mgr != nil && mgr.HasSession(id) {
			f.log().Debug("legacy archive migration: session is live in memory; skipping",
				"session_id", id)
			return false, false, nil
		}
	}

	// The managed tree first — the same order as the archive RPC (release
	// before teardown), and a blocked tree must not block the artifact purge.
	treeCtx, treeCancel := context.WithTimeout(f.ctx(), managedProvisionTimeout)
	defer treeCancel()
	blockedTree, err := f.releaseLegacyArchivedSessionTree(treeCtx, info)
	if err != nil {
		return false, false, err
	}

	// Then the artifacts. The settled check first: a session whose artifacts
	// are already gone contributes nothing to the sweep's counts (the
	// idempotent re-run).
	artifacts, err := sessionArtifactsPresent(f.agentDir, info.ProjectID, id)
	if err != nil {
		return false, blockedTree != nil, err
	}
	if err := config.RemoveSessionArtifactsExceptWorkspace(f.agentDir, info.ProjectID, id); err != nil {
		return false, blockedTree != nil, fmt.Errorf("purge session artifacts: %w", err)
	}
	if blockedTree != nil {
		return false, true, nil
	}
	return artifacts, false, nil
}

// releaseLegacyArchivedSessionTree releases the managed tree an archived row
// pinned under the old semantics when no LIVE row binds it anymore
// (ADR-169 D2/D7), through the same `worktrees.Owner` release primitive the
// delete/archive RPC paths use — the branch is never deleted. A dirty or
// locked tree is skipped with the typed block surfaced as a visible note
// (returned to the caller for counting); nothing is removed from it. The
// no-op shapes: a tree with live co-owners stays (Debug); an already-gone
// tree settles through the release primitive's ErrWorktreeNotLinked path.
func (f *FrontendAPI) releaseLegacyArchivedSessionTree(ctx context.Context, info *session.SessionInfo) (blocked *SessionDeleteBlockedError, err error) {
	binding := info.WorkspaceBinding
	if binding == nil || binding.Kind != session.WorkspaceManagedWorktree {
		return nil, nil // CHAT/local sessions own no tree
	}

	// Live-owner count WITHOUT self-exclusion: the archived = 0 filter
	// already drops this row (an archived row holds no claim, ADR-169 D2),
	// and a row the user UNARCHIVED after the sweep's enumeration counts as
	// the live owner it now is — the count doubles as the concurrency guard.
	sharers, err := f.store.CountManagedWorktreeSessions(ctx, binding.WorktreeName, "")
	if err != nil {
		return nil, fmt.Errorf("count live owners of worktree %q: %w", binding.WorktreeName, err)
	}
	if sharers > 0 {
		f.log().Debug("legacy archive migration: live sessions still bind the worktree; keeping it",
			"session_id", info.ID, "worktree", binding.WorktreeName, "live_owners", sharers)
		return nil, nil
	}

	repoRoot, err := f.resolveProjectRoot(ctx, info.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("resolve project root to release worktree: %w", err)
	}

	// Decide the block FIRST, touching nothing (the probe the RPC paths
	// share): a dirty or locked tree is a user decision, and a background
	// process never discards uncommitted work.
	if blockErr := f.probeSessionTreeDeletionBlock(ctx, repoRoot, binding, SessionDeleteOptions{}); blockErr != nil {
		var typed *SessionDeleteBlockedError
		if errors.As(blockErr, &typed) {
			f.emitLegacyArchiveBlockedNote(info, binding, typed)
			return typed, nil
		}
		return nil, blockErr
	}

	// The release runs inside the adoption↔release critical section
	// (shared with bindAdoptedTree and the delete/archive pre-flights),
	// re-counting live owners: an adoption or unarchive that landed since
	// the first count pins the tree.
	f.managedTreeMu.Lock()
	sharers, err = f.store.CountManagedWorktreeSessions(ctx, binding.WorktreeName, "")
	var releaseErr error
	released := false
	if err == nil && sharers == 0 {
		releaseErr = f.releaseSessionTree(ctx, repoRoot, binding, SessionDeleteOptions{})
		released = releaseErr == nil
	} else if err == nil {
		f.log().Debug("legacy archive migration: a live owner appeared inside the release window; keeping the tree",
			"session_id", info.ID, "worktree", binding.WorktreeName, "live_owners", sharers)
	}
	f.managedTreeMu.Unlock()
	if err != nil {
		return nil, fmt.Errorf("re-count live owners of worktree %q: %w", binding.WorktreeName, err)
	}
	if releaseErr != nil {
		var typed *SessionDeleteBlockedError
		if errors.As(releaseErr, &typed) {
			// The tree turned dirty or locked inside the probe→release
			// window — the same skip + note.
			f.emitLegacyArchiveBlockedNote(info, binding, typed)
			return typed, nil
		}
		return nil, releaseErr
	}
	if released {
		// The tree is gone: drop its vector data too — unless it resurrected
		// (a racing adoption's Recreate), the released-tree cleanup the RPC
		// paths run after every release.
		f.cleanupReleasedTreeVectorData(repoRoot, info.ProjectID,
			binding.WorktreeName, binding.WorkspacePath)
	}
	return nil, nil
}

// emitLegacyArchiveBlockedNote raises the visible note for a tree the
// migration kept: the global runtime_error toast channel, the same shape as
// every other backend emitter (id, message, error_code), nil-guarded like
// the other early-startup emitters. The note repeats on every launch while
// the tree stays unresolved — the sweep is idempotent, and the persisted
// condition must stay visible until the user resolves it manually.
func (f *FrontendAPI) emitLegacyArchiveBlockedNote(info *session.SessionInfo, binding *session.WorkspaceBinding, blocked *SessionDeleteBlockedError) {
	if f.emitEvent == nil {
		return
	}
	detail := "the tree contains uncommitted changes"
	if blocked.Option == "unlock_locked_tree" {
		detail = "the tree is locked"
	}
	f.emitEvent(EventRuntimeError, map[string]string{
		"id": uuid.New().String(),
		"message": fmt.Sprintf("Archived session %q still pins its managed worktree %q (branch %q): %s. The startup cleanup never discards uncommitted work, so the tree was left in place — resolve it manually: remove the worktree from the Git panel, or unarchive the session and archive it again to confirm the loss (the branch is kept either way).",
			info.Name, binding.WorktreeName, binding.Branch, detail),
		"error_code": legacyArchiveMigrationErrCode,
	})
}

// sessionArtifactsPresent reports whether the session's SessionDir still
// holds ARTIFACT entries — anything but the surviving CHAT workspace
// segment. The settled re-run detector: a session whose artifacts are
// already gone contributes nothing to the sweep's counts.
func sessionArtifactsPresent(agentDir, projectID, sessionID string) (bool, error) {
	dir := config.SessionDir(agentDir, projectID, sessionID)
	// The not-a-directory probe runs BEFORE ReadDir: on Windows, ReadDir on
	// a regular file fails with ENOTDIR, which the Windows syscall tables
	// alias to ERROR_PATH_NOT_FOUND — an errno that satisfies
	// errors.Is(err, os.ErrNotExist) — so the "settled" branch below would
	// misread a file squatting on the dir path as a session with nothing
	// left to migrate. A regular file there must be a per-session failure
	// on every platform (the fail-soft contract the sweep pins).
	if fi, statErr := os.Stat(dir); statErr == nil && !fi.IsDir() {
		return false, fmt.Errorf("read session dir: %w", config.ErrNotDirectory)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("read session dir: %w", err)
	}
	for _, e := range entries {
		if e.Name() != config.NoProjectWorkspaceSegment {
			return true, nil
		}
	}
	return false, nil
}

// startLegacyArchiveMigrationBackground launches the legacy archive
// migration once after the backend is ready (mirroring
// startVectorDeadWorktreeGCBackground): detached, panic-contained — a
// migration failure degrades to a retry on the next launch, never a broken
// startup. See ADR-169 D7 and specs/domains/session-lifecycle.md (§ Legacy
// Archive Migration).
func startLegacyArchiveMigrationBackground(f *FrontendAPI, log *slog.Logger) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Error("legacy archive migration panicked", "panic", r)
			}
		}()
		f.runLegacyArchiveMigration()
	}()
}

// StartLegacyArchiveMigrationBackground forwards to
// startLegacyArchiveMigrationBackground for the desktop startup adapter.
func StartLegacyArchiveMigrationBackground(f *FrontendAPI, log *slog.Logger) {
	startLegacyArchiveMigrationBackground(f, log)
}
