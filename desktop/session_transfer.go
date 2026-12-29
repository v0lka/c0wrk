package desktop

import (
	"errors"
	"fmt"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/sessionexport"
	"github.com/v0lka/c0wrk/core/savedialog"
)

// ExportSession opens the native save dialog (the SaveMessageAsMarkdown
// contract: default directory, overwrite guard, "" on cancel), resolving the
// chosen path through ResolveZipWritePath so the archive keeps its .zip name
// instead of gaining the markdown extension. This must
// remain on App — it requires the Wails context, and the native dialog is
// itself the user's consent for the write. The experimental gate runs HERE,
// before the dialog (backend.SessionTransferAllowed, the pure desktop-side
// form of the RPC gate), and again inside the backend writer. See
// specs/decisions/143-session-export-import.md.
func (a *App) ExportSession(sessionID string, opts sessionexport.Options) (string, error) {
	if a.wailsCtx() == nil {
		return "", errors.New("ExportSession: application context is not initialized")
	}
	if cfg, _ := a.configRef(); !backend.SessionTransferAllowed(cfg) {
		return "", backend.ErrSessionTransferDisabled
	}
	baseName, err := a.SessionExportFileName(sessionID)
	if err != nil {
		return "", err
	}

	options := wailsRuntime.SaveDialogOptions{
		Title:           "Export Session",
		DefaultFilename: baseName + ".zip",
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "c0wrk session archive (*.zip)", Pattern: "*.zip"},
		},
	}
	if dir := savedialog.PickSaveDialogDir(a.ActiveProjectDir(), backend.LoadDialogState(a.agentDir()).LastDirectory); dir != "" {
		options.DefaultDirectory = dir
	}

	path, err := showNativeDialog(a, wailsRuntime.SaveFileDialog, options, "")
	if err != nil {
		return "", fmt.Errorf("save dialog failed: %w", err)
	}
	if path == "" {
		return "", nil
	}

	path, err = savedialog.ResolveZipWritePath(path)
	if err != nil {
		return "", err
	}
	if err := a.ExportSessionToFile(sessionID, opts, path); err != nil {
		return "", err
	}
	return path, nil
}

// PickSessionArchive opens the native single-select file picker backing the
// import flow; on cancel OpenFileDialog returns ("", nil) — returned as-is so
// the frontend distinguishes "user cancelled" from a failure. Must remain on
// App (specs/contracts/desktop-frontend.md). The experimental gate runs
// HERE, before the dialog opens — the inspect/import RPCs behind it are
// gated too, but the native modal must not appear behind a closed gate
// (ADR-143 Decision 8: refuse before any file work, dialogs included).
func (a *App) PickSessionArchive() (string, error) {
	if a.wailsCtx() == nil {
		return "", errors.New("PickSessionArchive: application context is not initialized")
	}
	if cfg, _ := a.configRef(); !backend.SessionTransferAllowed(cfg) {
		return "", backend.ErrSessionTransferDisabled
	}
	return showNativeDialog(a, wailsRuntime.OpenFileDialog, wailsRuntime.OpenDialogOptions{
		Title: "Import a c0wrk session archive",
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "c0wrk session archive (*.zip)", Pattern: "*.zip"},
		},
	}, "")
}
