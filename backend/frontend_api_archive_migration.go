package backend

// Frontend RPC surface of the legacy archive cleanup (ADR-169 D7 as amended
// by ADR-170): the bulk sweep over pre-ADR-169 archived rows is OPT-IN.
// Nothing runs at startup — the frontend pulls the status after
// `backend:ready` and renders the consent modal when there is work, and the
// sweep executes only through `RunLegacyArchiveMigration` (the modal's
// "clean up now"). The engine itself is `runLegacyArchiveMigration`
// (session_archive_migration.go); this file owns the bound Wails surface.
//
// The two halves:
//
//   - `GetLegacyArchiveMigrationStatus` is a PURE scan: it counts the
//     archived rows that still hold SessionDir artifact entries — the same
//     settled-state detector the sweep uses (`sessionArtifactsPresent`) —
//     and touches nothing on disk. Rows whose session is live in manager
//     memory are skipped (the sweep's own freshness guard: an in-memory
//     session is one the user is actively using, never a cleanup target) so
//     the count never advertises a row the run would skip. One row's probe
//     failure is a Warn and the count continues (fail-soft, per row): the
//     run re-probes and retries those rows itself.
//   - `RunLegacyArchiveMigration` executes the sweep synchronously (the
//     consented gesture; per session it is the same work
//     `ArchiveSessionWithOptions` already does) and reports what it did.
//     The sweep keeps its own contracts: single-flight (a concurrent call
//     fails with an explicit error instead of a silent skip), idempotent,
//     fail-soft per session, shutdown-resumable between sessions, an
//     enumeration failure returns an explicit error instead of a zero-count
//     success (nothing was touched — the modal surfaces the error for its
//     in-place retry), and a dirty or locked tree is never touched — it
//     stays in place with a visible `runtime_error` note for manual
//     resolution. The result carries one `failures` row per per-session
//     failure (session id, name, SessionDir path, error text) so the modal
//     can list them; `RevealLegacyArchiveSessionDir` is the per-row
//     "show in file manager" affordance.
//
// See specs/decisions/170-legacy-archive-cleanup-opt-in.md,
// specs/decisions/169-archive-delete-semantics.md (D7) and
// specs/domains/session-lifecycle.md (§ Legacy Archive Migration).

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/v0lka/c0wrk/backend/config"
)

// LegacyArchiveMigrationStatus is the pure-scan report that drives the
// startup consent modal: how many legacy archived sessions still hold disk
// artifacts to bring to the current archive semantics.
type LegacyArchiveMigrationStatus struct {
	// Candidates counts archived sessions whose SessionDir still holds
	// artifact entries (anything but the surviving CHAT workspace segment).
	// Zero means nothing to clean up — the modal does not render.
	Candidates int `json:"candidates"`
}

// LegacyArchiveMigrationFailure is the wire twin of one per-session failure
// (the engine's legacyArchiveMigrationFailure): the session's id and name,
// its SessionDir path and the error text as the OS/production primitive
// reported it — the cleanup result's per-row list, each row paired with the
// reveal affordance (`RevealLegacyArchiveSessionDir`).
type LegacyArchiveMigrationFailure struct {
	SessionID string `json:"session_id"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Error     string `json:"error"`
}

// LegacyArchiveMigrationResult reports what one cleanup run actually did —
// the wire twin of the engine's legacyArchiveMigrationResult counts plus
// its per-session failure records.
type LegacyArchiveMigrationResult struct {
	// Migrated counts sessions whose artifacts were purged this run.
	Migrated int `json:"migrated"`
	// Blocked counts managed trees kept for manual resolution (dirty or
	// locked; the visible runtime_error note was emitted).
	Blocked int `json:"blocked"`
	// Failed counts per-session failures (Warn-logged, fail-soft; the next
	// run retries them — an interrupted or partially failed cleanup leaves
	// candidates > 0, so the modal offers itself again on the next launch).
	Failed int `json:"failed"`
	// Failures carries one row per counted failure. ALWAYS an array on the
	// wire (empty when nothing failed) — the frontend's boundary guard
	// requires the field, so a stale payload without it is dropped rather
	// than rendered as "no failures".
	Failures []LegacyArchiveMigrationFailure `json:"failures"`
}

// GetLegacyArchiveMigrationStatus reports how many legacy archived sessions
// still hold disk artifacts, WITHOUT touching anything (the opt-in probe,
// ADR-170). Read-only by construction: the scan reads the session list and
// the SessionDir entries, never writes, and never joins or releases
// anything — the tree release stays part of the consented run. Called by the
// frontend on mount and on `backend:ready` (the tray-crash-guard-notice
// pull pattern), so an answer here never depends on event ordering.
func (f *FrontendAPI) GetLegacyArchiveMigrationStatus() (*LegacyArchiveMigrationStatus, error) {
	f.seedAcquire()
	if f.store == nil {
		return nil, errors.New("session store not initialized")
	}
	ctx, cancel := context.WithTimeout(f.ctx(), sessionStoreOpTimeout)
	sessions, err := f.store.ListSessions(ctx)
	cancel()
	if err != nil {
		return nil, fmt.Errorf("enumerate sessions: %w", err)
	}

	candidates := 0
	for i := range sessions {
		if !sessions[i].Archived {
			continue // live rows own their disk state; the cleanup never counts them
		}
		if f.legacyArchiveSessionLiveInMemory(sessions[i].ID) {
			continue // the sweep skips in-memory sessions; so must the count
		}
		present, err := sessionArtifactsPresent(f.agentDir, sessions[i].ProjectID, sessions[i].ID)
		if err != nil {
			f.log().Warn("legacy archive cleanup: cannot probe session artifacts; not counted (fail-soft)",
				"session_id", sessions[i].ID, "error", err)
			continue
		}
		if present {
			candidates++
		}
	}
	return &LegacyArchiveMigrationStatus{Candidates: candidates}, nil
}

// RunLegacyArchiveMigration executes the legacy archive cleanup — the
// consented bulk sweep bringing pre-ADR-169 archived rows to the current
// semantics (SessionDir artifact purge with the CHAT workspace kept,
// ownerless clean-tree release with the branch kept, dirty/locked trees
// skipped with a visible note). This RPC is the ONLY trigger (ADR-170): the
// sweep never runs at startup. Synchronous on purpose — the per-session
// work is what ArchiveSessionWithOptions already does on the RPC path, and
// the modal keeps its buttons disabled until the promise settles. A
// concurrent second call fails with an explicit error (the single-flight
// flag the engine's guard owns) rather than silently reporting zeros, and a
// session-enumeration failure fails the run the same way (mirroring
// GetLegacyArchiveMigrationStatus): nothing was touched, so a zero-count
// report would lie — the modal surfaces the error for an in-place retry.
func (f *FrontendAPI) RunLegacyArchiveMigration() (*LegacyArchiveMigrationResult, error) {
	f.seedAcquire()
	if f.store == nil {
		return nil, errors.New("session store not initialized")
	}
	if !f.tryAcquireLegacyArchiveMigration() {
		return nil, errors.New("legacy archive cleanup is already running")
	}
	defer f.releaseLegacyArchiveMigration()

	res, err := f.runLegacyArchiveMigration()
	if err != nil {
		return nil, err
	}
	// The slice is ALWAYS non-nil on the wire: an empty array, never JSON
	// null — the frontend guard requires the field (see the type doc).
	failures := make([]LegacyArchiveMigrationFailure, 0, len(res.failures))
	for _, fl := range res.failures {
		failures = append(failures, LegacyArchiveMigrationFailure(fl))
	}
	return &LegacyArchiveMigrationResult{
		Migrated: res.migrated,
		Blocked:  res.blocked,
		Failed:   res.failed,
		Failures: failures,
	}, nil
}

// RevealLegacyArchiveSessionDir opens the OS file manager at an ARCHIVED
// session's SessionDir — the per-row "show in file manager" affordance of
// the cleanup result's `failures` list, which carries this exact path. The
// directory is rebuilt strictly server-side through `config.SessionDir`
// from the STORED row (never a wire-supplied path — the same boundary as
// RevealInFileManager: raw app-internal paths never cross the wire), and
// the row must be ARCHIVED: this is the legacy-cleanup dialog's recovery
// affordance, not a general reveal. A missing row, a non-archived row and
// a missing (or non-directory) SessionDir are explicit refusals — never a
// silent open of some other location. The modal is global (the result may
// outlive the project switch that produced it), so no active-project
// membership is required: the archived row's own project id places the
// directory. The launcher is the shared `revealLauncher()` seam
// (DefaultRevealOpener in production).
func (f *FrontendAPI) RevealLegacyArchiveSessionDir(sessionID string) error {
	f.seedAcquire()
	if f.store == nil {
		return errors.New("session store not initialized")
	}
	if sessionID == "" {
		return errors.New("a session id is required")
	}
	ctx, cancel := context.WithTimeout(f.ctx(), sessionStoreOpTimeout)
	info, err := f.store.LoadSession(ctx, sessionID)
	cancel()
	if err != nil {
		return fmt.Errorf("load session %q: %w", sessionID, err)
	}
	if info == nil {
		return fmt.Errorf("session %q not found", sessionID)
	}
	if !info.Archived {
		return fmt.Errorf("session %q is not archived", sessionID)
	}
	dir := config.SessionDir(f.agentDir, info.ProjectID, info.ID)
	// The existence probe runs before the launch: the modal offers the
	// reveal for a directory the cleanup could not purge, so a missing dir
	// (already removed by hand, or a squatter file on the path) must be an
	// explicit refusal instead of the file manager opening somewhere else.
	if fi, statErr := os.Stat(dir); statErr != nil {
		return fmt.Errorf("session dir %q: %w", dir, statErr)
	} else if !fi.IsDir() {
		return fmt.Errorf("session dir %q: %w", dir, config.ErrNotDirectory)
	}
	return f.revealLauncher()(dir, "")
}
