package desktop

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/savedialog"
	"github.com/v0lka/fl1nt/safeio"
)

// SaveMessageAsMarkdown opens a native save-file dialog and writes content as
// a Markdown document: the dialog defaults to the active project directory
// (else the last used location) with a .md filename pre-filled, and the chosen
// path is normalized to end in .md — a normalization that changed the
// confirmed name never overwrites an existing file silently (the dialog's
// overwrite prompt covered only the literal name; see resolveWritePath).
// Returns the written path, or "" on cancel (PickDirectory's contract). This
// must remain on App (it requires the Wails context); the native dialog is
// itself the user's consent for the write, so no extra confirmation gate
// applies.
func (a *App) SaveMessageAsMarkdown(content string) (string, error) {
	if a.wailsCtx() == nil {
		return "", errors.New("SaveMessageAsMarkdown: application context is not initialized")
	}

	options := wailsRuntime.SaveDialogOptions{
		Title:           "Save Message as Markdown",
		DefaultFilename: "message.md",
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Markdown (*.md)", Pattern: "*.md"},
		},
	}
	// DefaultDirectory must exist or the runtime errors without showing any
	// dialog; savedialog.PickSaveDialogDir only returns verified-existing paths.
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

	path, err = savedialog.ResolveWritePath(path)
	if err != nil {
		return "", err
	}
	// Guarded write (safeio.OpenFile): the open is non-blocking and fstat-
	// checked for regularity, so a FIFO planted at the chosen path is refused
	// instead of blocking this Wails RPC goroutine inside open(2). A symlink
	// keeps its historical follow-through: the picker is the user's explicit
	// choice of target.
	f, err := safeio.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", fmt.Errorf("failed to write markdown file: %w", err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("failed to write markdown file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to write markdown file: %w", err)
	}

	// Remember the directory so the next native dialog opens where the user
	// last worked (the same UX memory PickDirectory maintains); best-effort.
	backend.RememberDialogDirectory(a.agentDir(), filepath.Dir(path), a.log())
	return path, nil
}

// SaveAnswerArtifactExport opens a native save-file dialog for an answer
// artifact's export payload (the sandboxed artifact frame's postMessage
// 'export' handler, specs/domains/answer-presentation.md) and writes the
// chosen file. format is the message's payload kind: "text" saves as .txt,
// "json" as .json — every other value is refused fail-closed (the renderer
// validates the same token before calling, but the binding re-checks it,
// the never-trust-the-wire discipline). Like SaveMessageAsMarkdown the
// native dialog is the user's consent for the write, so no extra
// confirmation gate applies; the payload is at most 64 KiB by the
// postMessage protocol. Returns the written path, or "" on cancel
// (PickDirectory's contract). This must remain on App (it requires the
// Wails context).
func (a *App) SaveAnswerArtifactExport(format, content string) (string, error) {
	if a.wailsCtx() == nil {
		return "", errors.New("SaveAnswerArtifactExport: application context is not initialized")
	}

	ext, err := savedialog.ArtifactExtension(format)
	if err != nil {
		return "", err
	}

	options := wailsRuntime.SaveDialogOptions{
		Title:           "Save Answer Artifact",
		DefaultFilename: "artifact" + ext,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "Export (*" + ext + ")", Pattern: "*" + ext},
		},
	}
	// DefaultDirectory must exist or the runtime errors without showing any
	// dialog; savedialog.PickSaveDialogDir only returns verified-existing paths.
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

	path, err = savedialog.ResolveArtifactWritePath(path, ext)
	if err != nil {
		return "", err
	}
	// Guarded write (safeio.OpenFile): the open is non-blocking and fstat-
	// checked for regularity, so a FIFO planted at the chosen path is refused
	// instead of blocking this Wails RPC goroutine inside open(2). A symlink
	// keeps its historical follow-through: the picker is the user's explicit
	// choice of target.
	f, err := safeio.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", fmt.Errorf("failed to write artifact export file: %w", err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("failed to write artifact export file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to write artifact export file: %w", err)
	}

	// Remember the directory so the next native dialog opens where the user
	// last worked (the same UX memory SaveMessageAsMarkdown maintains).
	backend.RememberDialogDirectory(a.agentDir(), filepath.Dir(path), a.log())
	return path, nil
}

// SaveAnswerArtifactHTML opens a native save-file dialog for one final
// answer's composed HTML artifact — OUR wrapper (theme, kit, postMessage
// bridge) plus the lint-verified fragment, exactly the document the artifact
// route serves — and writes it as a standalone .html file. The composition
// runs here (desktop owns it) with the ACTIVE theme so the saved file opens
// in a browser with the same look. Returns the written path, or "" on cancel
// (the SaveMessageAsMarkdown contract).
func (a *App) SaveAnswerArtifactHTML(answerID, themeID string) (string, error) {
	if a.wailsCtx() == nil {
		return "", errors.New("SaveAnswerArtifactHTML: application context is not initialized")
	}
	answerID = strings.TrimSpace(answerID)
	if answerID == "" {
		return "", errors.New("SaveAnswerArtifactHTML: answer id is required")
	}
	lookup := backend.AnswerArtifactFragmentLookup(a.FrontendAPI)
	fragment, found := lookup(context.Background(), answerID)
	if !found {
		return "", errors.New("SaveAnswerArtifactHTML: the artifact was not found")
	}
	themeCSS, kind := backend.ArtifactThemeCSS(config.ThemesDir(a.agentDir()), themeID)
	content := composeArtifactDocument(fragment, themeCSS, kind)

	ext, err := savedialog.ArtifactExtension("html")
	if err != nil {
		return "", err
	}
	options := wailsRuntime.SaveDialogOptions{
		Title:           "Save Answer Artifact",
		DefaultFilename: "answer" + ext,
		Filters: []wailsRuntime.FileFilter{
			{DisplayName: "HTML (*" + ext + ")", Pattern: "*" + ext},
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
	path, err = savedialog.ResolveArtifactWritePath(path, ext)
	if err != nil {
		return "", err
	}
	f, err := safeio.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return "", fmt.Errorf("failed to write artifact html file: %w", err)
	}
	if _, err := f.WriteString(content); err != nil {
		_ = f.Close()
		return "", fmt.Errorf("failed to write artifact html file: %w", err)
	}
	if err := f.Close(); err != nil {
		return "", fmt.Errorf("failed to write artifact html file: %w", err)
	}
	backend.RememberDialogDirectory(a.agentDir(), filepath.Dir(path), a.log())
	return path, nil
}
