// Package savedialog holds the pure filesystem decisions behind the native
// save-file dialog: the default-directory precedence, the .md and .zip
// normalization guarantees, and the overwrite guard for a name the
// normalization changed. The Wails bindings (desktop SaveMessageAsMarkdown
// and ExportSession) stay thin adapters that call into this package.
package savedialog

import (
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/v0lka/c0wrk/core/markitdown"
)

// pickSaveDialogDir chooses the save dialog's default directory: the active
// project directory when set and still existing, else the last used dialog
// directory (already validated by LoadDialogState). Both inputs may be "".
func pickSaveDialogDir(projectDir, lastDir string) string {
	if projectDir != "" {
		if info, err := os.Stat(projectDir); err == nil && info.IsDir() {
			return projectDir
		}
	}
	return lastDir
}

// ensureMarkdownExtension appends .md when the chosen path does not already
// end with it (case-insensitive) — platform save dialogs do not reliably
// append the filter extension, so the .md guarantee lives here.
func ensureMarkdownExtension(path string) string {
	if strings.HasSuffix(strings.ToLower(path), ".md") {
		return path
	}
	return path + ".md"
}

// ensureZipExtension appends .zip when the chosen path does not already end
// with it (case-insensitive) — platform save dialogs do not reliably append
// the filter extension, so the session-export .zip guarantee lives here too.
func ensureZipExtension(path string) string {
	if strings.HasSuffix(strings.ToLower(path), ".zip") {
		return path
	}
	return path + ".zip"
}

// ensureArtifactExtension returns the ext-appending normalizer for the
// answer-artifact export formats (".txt", ".json") — the same guarantee the
// .md and .zip normalizers give, parameterized on the format's extension.
func ensureArtifactExtension(ext string) func(string) string {
	return func(path string) string {
		if strings.HasSuffix(strings.ToLower(path), ext) {
			return path
		}
		return path + ext
	}
}

// resolveWithExtension guards the one case the dialog's overwrite
// confirmation cannot cover: when extension normalization CHANGES the name,
// the user confirmed the literal name, so an existing normalized file is
// never overwritten silently — the write fails and the user re-picks.
// A verbatim-confirmed name (including dialogs that appended the extension
// themselves) goes through, as does a normalized name that does not exist
// yet. ext is the suffix (".md", ".zip") named in the refusal error.
func resolveWithExtension(chosen string, ensureExtension func(string) string, ext string) (string, error) {
	normalized := ensureExtension(chosen)
	if normalized == chosen {
		return normalized, nil
	}
	if _, err := os.Stat(normalized); err == nil {
		return "", fmt.Errorf("refusing to overwrite %q: the %s-normalized name differs from the one confirmed in the save dialog — pick the %s name explicitly or choose another name", normalized, ext, ext)
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("failed to inspect save target: %w", err)
	}
	return normalized, nil
}

// resolveWritePath resolves a markdown save target under the .md
// normalization guarantee and the shared overwrite guard.
func resolveWritePath(chosen string) (string, error) {
	return resolveWithExtension(chosen, ensureMarkdownExtension, ".md")
}

// resolveZipWritePath resolves a session-archive save target under the .zip
// normalization guarantee and the same overwrite guard: "name.zip" is kept
// verbatim (case-insensitive), a bare name gains ".zip", and a name the
// normalization changed never lands on an existing file.
func resolveZipWritePath(chosen string) (string, error) {
	return resolveWithExtension(chosen, ensureZipExtension, ".zip")
}

// PickSaveDialogDir forwards to pickSaveDialogDir for the desktop dialog
// adapter.
func PickSaveDialogDir(projectDir, lastDir string) string {
	return pickSaveDialogDir(projectDir, lastDir)
}

// attachmentFilterPattern builds the Wails FileFilter pattern string for the
// markitdown supported extensions, using the conventional "*.ext" form (e.g.
// "*.pdf;*.docx;*.pptx"). This is the cross-platform Wails convention — on
// macOS the backend strips the "*." prefix internally and matches by extension.
func attachmentFilterPattern() string {
	exts := markitdown.SupportedExtensions()
	cleaned := make([]string, 0, len(exts))
	for _, ext := range exts {
		if e := strings.TrimPrefix(ext, "."); e != "" {
			cleaned = append(cleaned, "*."+e)
		}
	}
	return strings.Join(cleaned, ";")
}

// AttachmentFilterPattern forwards to attachmentFilterPattern for the desktop
// dialog adapter.
func AttachmentFilterPattern() string {
	return attachmentFilterPattern()
}

// ResolveWritePath forwards to resolveWritePath for the desktop dialog
// adapter.
func ResolveWritePath(chosen string) (string, error) {
	return resolveWritePath(chosen)
}

// ResolveZipWritePath forwards to resolveZipWritePath for the desktop dialog
// adapter.
func ResolveZipWritePath(chosen string) (string, error) {
	return resolveZipWritePath(chosen)
}

// ArtifactExtension resolves an answer-artifact export format token to its
// file extension ("text" → ".txt", "json" → ".json", "html" → ".html"). An
// unknown token is refused fail-closed: the format arrives from the renderer
// after the postMessage validator, but the binding re-validates it (the same
// never-trust-the-wire discipline the .md/.zip adapters apply via their
// fixed extensions).
func ArtifactExtension(format string) (string, error) {
	switch format {
	case "text":
		return ".txt", nil
	case "json":
		return ".json", nil
	case "html":
		return ".html", nil
	default:
		return "", fmt.Errorf("unknown artifact export format %q", format)
	}
}

// ResolveArtifactWritePath resolves an artifact export target under the
// format's extension normalization and the shared overwrite guard (the
// .md/.zip resolvers' contract, parameterized on the format's extension).
func ResolveArtifactWritePath(chosen, ext string) (string, error) {
	return resolveWithExtension(chosen, ensureArtifactExtension(ext), ext)
}
