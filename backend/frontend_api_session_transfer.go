package backend

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/safeio"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/backend/sessionexport"
	"github.com/v0lka/c0wrk/core/version"
)

// sessionTransferTimeout bounds the export/import snapshot work: like the
// session fork it is store work over an unbounded row set (a big session's
// messages/tasks/blackboard reads or its transactional import), so it gets
// the fork's dedicated budget (sessionForkTimeout) instead of one
// storeOpCtx round-trip budget. Derived from f.ctx() so app shutdown
// cancels it.
const sessionTransferTimeout = 60 * time.Second

// transferOpCtx returns the request context bounded by sessionTransferTimeout.
func (f *FrontendAPI) transferOpCtx() (context.Context, context.CancelFunc) {
	return context.WithTimeout(f.ctx(), sessionTransferTimeout)
}

// SessionArchiveInspect is the import dialog's summary card: what the
// archive carries, keyed off manifest.json alone (no table parse).
// See specs/decisions/143-session-export-import.md.
type SessionArchiveInspect struct {
	SchemaVersion     int                   `json:"schema_version"`
	SourceProjectName string                `json:"source_project_name"`
	SessionName       string                `json:"session_name"`
	SessionCreatedAt  string                `json:"session_created_at"`
	SessionLastActive string                `json:"session_last_active_at"`
	Model             string                `json:"model"`
	Family            string                `json:"family"`
	Counts            map[string]int        `json:"counts"`
	Options           sessionexport.Options `json:"options"`
	Warnings          []string              `json:"warnings,omitempty"`
}

// SessionImportResult reports the fresh session, every non-fatal warning
// (archive-level, import-level, file-restore) for the completion toast, and
// the restore-side rename report: entries whose Windows-hostile (or
// colliding) archive names were written under sanitized names — additive,
// empty when the archive restored every name verbatim.
type SessionImportResult struct {
	SessionID    string                      `json:"session_id"`
	Warnings     []string                    `json:"warnings,omitempty"`
	RenamedFiles []sessionexport.RenamedFile `json:"renamed_files,omitempty"`
}

// ErrSessionTransferDisabled is the refusal every gated session-transfer
// entry returns while the experimental master gate is closed (ADR-143
// Decision 8). Single-sourced so the backend RPCs and the desktop dialog
// methods return the identical, errors.Is-comparable error.
var ErrSessionTransferDisabled = errors.New("session export/import is experimental and disabled (experimental.enabled)")

// SessionTransferAllowed reports whether the session export/import surface
// is usable: the experimental master gate only (ADR-143 Decision 8). The
// pure desktop-side form of sessionTransferGate (the WebAccessMountAllowed
// precedent): desktop's dialog methods (ExportSession / PickSessionArchive)
// refuse on it before any native dialog opens, without growing the
// renderer-callable RPC surface with a gate-getter method and without the
// seedAcquire the RPC gate performs — a pre-Startup call stays fail-fast.
func SessionTransferAllowed(cfg *config.Config) bool {
	return cfg != nil && cfg.Experimental.Enabled
}

// sessionTransferGate is the experimental gate: fail-closed on both transfer
// RPCs before any file work happens (ADR-143 Decision 8).
func (f *FrontendAPI) sessionTransferGate() error {
	f.seedAcquire()
	if !f.experimentalFeaturesEnabled() {
		return ErrSessionTransferDisabled
	}
	return nil
}

// SessionExportFileName returns the archive's default file name: the
// sanitized session name (or "session"), extension added by the caller.
// Gated fail-closed like the rest of the transfer surface (ADR-143
// Decision 8).
func (f *FrontendAPI) SessionExportFileName(sessionID string) (string, error) {
	if err := f.sessionTransferGate(); err != nil {
		return "", err
	}
	if f.store == nil {
		return "", errors.New("session store not initialized")
	}
	ctx, cancel := f.storeOpCtx()
	defer cancel()
	src, err := f.store.LoadSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("failed to load source session: %w", err)
	}
	if src == nil {
		return "", fmt.Errorf("source session %q not found", sessionID)
	}
	name := strings.Map(func(r rune) rune {
		switch {
		case r == '/' || r == '\\' || r == ':' || r < 0x20:
			return '-'
		case strings.ContainsRune(`<>|"*?`, r):
			return '-'
		}
		return r
	}, strings.TrimSpace(src.Name))
	name = strings.Trim(name, "-. ")
	if name == "" {
		name = "session"
	}
	// Windows reserves a set of device names case-insensitively and
	// independently of any extension — some Win32 file APIs refuse to create
	// "CON.zip". A suggested default the save dialog cannot even create
	// turns the first click into a confusing error, so a session whose
	// pre-extension component names a device gets the "session-" prefix
	// (the same fallback family as the empty-name case) instead.
	if windowsReservedDeviceName(name) {
		name = "session-" + name
	}
	// Cut by runes, not bytes — a truncated multi-byte rune in the
	// suggested file name renders as garbage.
	if runes := []rune(name); len(runes) > 80 {
		name = string(runes[:80])
	}
	return name, nil
}

// windowsReservedDeviceName reports whether the name's pre-extension
// component is a Win32 reserved device name (case-insensitive): CON, PRN,
// AUX, NUL, COM0-9 and LPT0-9. The reserved match is on the component before
// the first dot — the caller appends the archive extension, so "CON" here is
// what would become "CON.zip".
func windowsReservedDeviceName(name string) bool {
	comp := name
	if i := strings.IndexByte(name, '.'); i >= 0 {
		comp = name[:i]
	}
	upper := strings.ToUpper(comp)
	switch upper {
	case "CON", "PRN", "AUX", "NUL":
		return true
	}
	if len(upper) == 4 {
		family, digit := upper[:3], upper[3]
		if (family == "COM" || family == "LPT") && digit >= '0' && digit <= '9' {
			return true
		}
	}
	return false
}

// ExportSessionToFile writes sessionID's snapshot archive to destPath (the
// native save dialog already resolved and consented to the path). The
// optional subtrees come from the session's on-disk store under agentDir.
func (f *FrontendAPI) ExportSessionToFile(sessionID string, opts sessionexport.Options, destPath string) error {
	if err := f.sessionTransferGate(); err != nil {
		return err
	}
	if f.store == nil {
		return errors.New("session store not initialized")
	}
	if strings.TrimSpace(destPath) == "" {
		return errors.New("destination path is required")
	}

	ctx, cancel := f.transferOpCtx()
	defer cancel()

	var reviewReader session.ExportReviewReader
	if f.reviewStore != nil {
		reviewReader = func(ctx context.Context, tx *sql.Tx, sessionID string) (*sessionexport.ReviewSnapshot, error) {
			return f.reviewStore.ExportReviewSnapshotTx(ctx, tx, sessionID)
		}
	}
	snap, err := f.store.ExportSnapshot(ctx, sessionID, opts, reviewReader)
	if err != nil {
		return fmt.Errorf("failed to build session snapshot: %w", err)
	}
	snap.Manifest.App = sessionexport.AppInfo{Version: version.Version, Commit: version.GitCommit}

	src, err := f.store.LoadSession(ctx, sessionID)
	if err != nil {
		return fmt.Errorf("failed to load source session: %w", err)
	}
	if src == nil {
		// LoadSession's contract is (nil, nil) for a missing session: the
		// snapshot above may have taken seconds on a big session, so the
		// row can vanish underneath us (user deleted it mid-export).
		return fmt.Errorf("source session %q not found (deleted during export?)", sessionID)
	}
	dirs := sessionexport.SourceDirs{
		Images: config.SessionImagesDir(f.agentDir, src.ProjectID, sessionID),
		Dumps:  filepath.Join(config.SessionDir(f.agentDir, src.ProjectID, sessionID), "dumps"),
		Temp:   config.SessionTempDir(f.agentDir, src.ProjectID, sessionID),
		Plans:  config.SessionPlansDir(f.agentDir, src.ProjectID, sessionID),
		Logs:   config.SessionLogsDir(f.agentDir, src.ProjectID, sessionID),
	}
	// The isolated per-session workspace exists only for a No Project (CHAT)
	// source; a CODE session's workspace is the real project tree and is
	// never mirrored.
	if src.ProjectID == project.NoProjectID {
		dirs.Workspace = config.NoProjectSessionWorkspace(f.agentDir, sessionID)
	}

	out, err := safeio.OpenFile(destPath, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("open archive destination: %w", err)
	}
	written, warnings, writeErr := sessionexport.WriteArchive(out, snap, dirs)
	if closeErr := out.Close(); writeErr == nil {
		writeErr = closeErr
	}
	if writeErr != nil {
		_ = os.Remove(destPath)
		return fmt.Errorf("write session archive: %w", writeErr)
	}
	f.log().Debug("session exported", "session", sessionID, "bytes", written, "warnings", warnings)
	return nil
}

// InspectSessionArchive reads an archive's manifest for the import dialog.
// The path comes from the native open dialog on desktop.App.
func (f *FrontendAPI) InspectSessionArchive(archivePath string) (*SessionArchiveInspect, error) {
	if err := f.sessionTransferGate(); err != nil {
		return nil, err
	}
	a, closeFn, err := openArchiveFile(archivePath)
	if err != nil {
		return nil, err
	}
	defer closeFn()

	m := a.Manifest()
	return &SessionArchiveInspect{
		SchemaVersion:     m.SchemaVersion,
		SourceProjectName: m.SourceProject.Name,
		SessionName:       m.Session.Name,
		SessionCreatedAt:  m.Session.CreatedAt,
		SessionLastActive: m.Session.LastActiveAt,
		Model:             m.Session.Model,
		Family:            m.Session.Family,
		Counts:            m.Counts,
		Options:           m.Options,
		Warnings:          a.Warnings(),
	}, nil
}

// ImportSessionArchive imports archivePath as a NEW session of projectID
// (fresh ids, rebind, status normalization per ADR-143) and restores the
// archive's mirrored file subtrees into the new session's on-disk store
// (images/dumps/temp/plans/logs, plus workspace/ for a No Project target).
// The archive STREAMS row-wise into the transaction — rows decode one at a
// time against bounded readers, so the import's peak memory is the current
// row and no table entry ever materializes whole. selection filters the
// optional parts: the fork-parity core (messages, tasks + children, work
// dirs, review) always imports; an unchecked optional table is never read
// off the stream, and an unchecked subtree gets no restore destination, so
// its entries are never written to disk. The isolated workspace is a No
// Project (CHAT) concept — selecting it against a real-project target skips
// the workspace subtree with a warning instead of materializing archive
// files inside the project tree. A No Project (CHAT) target is allowed too:
// the store-direct import bypasses Manager.CreateSession, which is what
// eagerly creates a CHAT session's isolated workspace, so the RPC creates it
// itself (see the target.IsNoProject branch below).
func (f *FrontendAPI) ImportSessionArchive(archivePath, projectID string, selection sessionexport.Options) (*SessionImportResult, error) {
	if err := f.sessionTransferGate(); err != nil {
		return nil, err
	}
	if f.store == nil || f.projectManager == nil {
		return nil, errors.New("session subsystem not initialized")
	}
	target, err := f.projectManager.GetProject(projectID)
	if err != nil {
		return nil, fmt.Errorf("resolve target project: %w", err)
	}
	if target == nil {
		return nil, fmt.Errorf("target project %q not found", projectID)
	}

	a, closeFn, err := openArchiveFile(archivePath)
	if err != nil {
		return nil, err
	}
	defer closeFn()

	ctx, cancel := f.transferOpCtx()
	defer cancel()

	var reviewImporter func(context.Context, *sql.Tx, string, *sessionexport.ReviewSnapshot) error
	if f.reviewStore != nil {
		reviewImporter = func(ctx context.Context, tx *sql.Tx, dst string, review *sessionexport.ReviewSnapshot) error {
			return f.reviewStore.ImportReviewTx(ctx, tx, dst, review)
		}
	}
	// Row-wise streaming import (see ImportStream): the selection gates the
	// optional tables at the stream, the fork-parity core always imports,
	// and any per-row refusal rolls the whole transaction back.
	result, err := f.store.ImportStream(ctx, a, selection, projectID, target.WorkspacePath, reviewImporter)
	if err != nil {
		return nil, fmt.Errorf("failed to import session: %w", err)
	}
	// Manifest-count cross-check over the streamed passes — the same
	// corruption signal the materialized Snapshot path surfaces.
	a.CheckManifestCounts()

	// Restore the mirrored subtrees the selection asks for into the fresh
	// session's on-disk store. An empty destination skips its subtree —
	// RestoreFiles' selectivity mechanism — so an unchecked part is never
	// restored to disk. The isolated workspace destination exists only for
	// a No Project (CHAT) target: a workspace/ subtree imported into a CODE
	// project is skipped (with a warning when the archive actually carried
	// entries) rather than materialized inside the real project tree.
	dsts := make(map[string]string, 6)
	if selection.IncludeImages {
		dsts[sessionexport.ImagesDirName] = config.SessionImagesDir(f.agentDir, projectID, result.SessionID)
	}
	if selection.IncludeDumps {
		dsts[sessionexport.DumpsDirName] = filepath.Join(config.SessionDir(f.agentDir, projectID, result.SessionID), "dumps")
	}
	if selection.IncludeTemp {
		dsts[sessionexport.TempDirName] = config.SessionTempDir(f.agentDir, projectID, result.SessionID)
	}
	if selection.IncludePlans {
		dsts[sessionexport.PlansDirName] = config.SessionPlansDir(f.agentDir, projectID, result.SessionID)
	}
	if selection.IncludeLogs {
		dsts[sessionexport.LogsDirName] = config.SessionLogsDir(f.agentDir, projectID, result.SessionID)
	}
	var selectionWarnings []string
	if selection.IncludeWorkspace {
		if target.IsNoProject {
			dsts[sessionexport.WorkspaceDirName] = config.NoProjectSessionWorkspace(f.agentDir, result.SessionID)
		} else if a.HasSubtree(sessionexport.WorkspaceDirName) {
			selectionWarnings = append(selectionWarnings,
				"workspace entries skipped: project sessions have no isolated workspace")
		}
	}
	restored, renamed, restoreWarnings, restoreErr := a.RestoreFiles(f.agentDir, dsts)
	if restoreErr != nil {
		f.log().Warn("session archive file restore failed", "error", restoreErr, "session", result.SessionID)
		// Practically unreachable behind OpenArchive's entry validation, but
		// a refusal that did land must surface in the result, not only in
		// the log — the per-entry warnings below are the user-visible
		// channel, and this path bypasses them entirely.
		selectionWarnings = append(selectionWarnings, fmt.Sprintf("session archive file restore failed: %v", restoreErr))
	} else if restored > 0 {
		f.log().Debug("session archive files restored", "session", result.SessionID, "count", restored)
	}
	if len(renamed) > 0 {
		// Every rename is user-visible data movement: the imported session
		// references files under names the archive does not carry, so the
		// report travels in the RPC result (and the log) rather than
		// degrading to a warning line.
		f.log().Info("session archive entries restored under sanitized names", "session", result.SessionID, "count", len(renamed))
	}

	// CHAT target: the store-direct ImportStream never runs
	// Manager.CreateSession, so the per-session isolated workspace no one
	// else created eagerly must be created here — after the restore above
	// (a selected workspace/ subtree lands first: RestoreFiles creates the
	// directory on demand, and MkdirAllReal is idempotent on the real
	// directory it already made — EEXIST on a real dir is tolerated, a
	// swapped-in symlink is refused), and before the sessions-changed event
	// makes the session visible to open UIs. Same MkdirAllReal discipline
	// as CreateSession (refuse a dangling or swapped-in symlink, review
	// finding #101); fail-soft like getOrRestoreSession, whose next run
	// recreates the workspace, because the session row is already committed.
	if target.IsNoProject {
		ws := config.NoProjectSessionWorkspace(f.agentDir, result.SessionID)
		if mkErr := safeio.MkdirAllReal(ws, 0o755); mkErr != nil {
			f.log().Warn("failed to create imported session workspace", "session", result.SessionID, "error", mkErr)
		} else {
			f.log().Debug("imported session workspace created", "session", result.SessionID, "workspace", ws)
		}
	}

	warnings := append(append([]string{}, a.Warnings()...), result.Warnings...)
	warnings = append(warnings, restoreWarnings...)
	warnings = append(warnings, selectionWarnings...)
	f.emitSessionsChanged()
	return &SessionImportResult{SessionID: result.SessionID, Warnings: warnings, RenamedFiles: renamed}, nil
}

// openArchiveFile opens and validates an archive at a filesystem path;
// the returned closeFn releases the file handle.
func openArchiveFile(archivePath string) (*sessionexport.Archive, func(), error) {
	if strings.TrimSpace(archivePath) == "" {
		return nil, nil, errors.New("archive path is required")
	}
	file, err := os.Open(archivePath)
	if err != nil {
		return nil, nil, fmt.Errorf("open session archive: %w", err)
	}
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, nil, fmt.Errorf("stat session archive: %w", err)
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, nil, fmt.Errorf("session archive %q is not a regular file", archivePath)
	}
	a, err := sessionexport.OpenArchive(file, info.Size())
	if err != nil {
		_ = file.Close()
		return nil, nil, err
	}
	return a, func() { _ = file.Close() }, nil
}
