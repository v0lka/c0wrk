package tools

// read_file_image.go — the image branch of the read_file wrapper
// (ReadFileDocTool): png/jpg/jpeg/gif/webp files are intercepted before the
// document/plain-text branches, normalized through sp4rk's shared imageutil
// (decode → white-composite → downscale → RGB JPEG), stored in the session
// images store, and returned as a vision content block plus a short textual
// caption. The session store path is delivered through the tool context by
// the backend (core may not import backend/config — the same pattern as the
// research root in mode.go and the session temp dir in sp4rk's tools).
// Vision gating resolves the ACTIVE model's vision capability through the
// existing per-call markitdown vision resolver from the task context, so a
// mid-session model switch applies to the very next read.
//
// Path gates are intentionally identical to the inner read_file: resolution
// happens through the same SDK resolver (symlink handling and workspace
// containment included) BEFORE the vision gate, so a containment or
// unresolvable-workspace failure surfaces exactly as it would for a plain
// read. The judge policy is untouched — the wrapper inherits GroupLocalRead.
//
// See specs/domains/tool-system/builtins.md (Image Read) and ADR-138.

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/c0wrk/core/markitdown"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/safeio"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// imagesDirKey carries the session images store directory (backend-computed
// `config.SessionImagesDir`) plus its containment root (the agent dir), so
// the store's creation is bound to the operator tree exactly like the
// attachment path (backend/session/manager_attachment.go): MkdirAllRealWithin
// only creates real directories and REFUSES a pre-existing link resolving
// outside the root — links inside the tree and a symlinked agent dir stay
// operator intent. Set alongside the session temp dir on every task context.
// An empty root or dir means the store is unavailable (an empty root fails
// closed: without a boundary the store would be creatable through a planted
// link to anywhere on disk).
type imagesDirKey struct{}

// WithImagesDir attaches the session images store directory and its
// containment root to ctx; an empty dir or root leaves ctx unchanged.
func WithImagesDir(ctx context.Context, root, dir string) context.Context {
	if dir == "" || root == "" {
		return ctx
	}
	return context.WithValue(ctx, imagesDirKey{}, imagesDirScope{root: root, dir: dir})
}

// imagesDirScope is the ctx payload: the store directory plus the boundary
// its creation must stay within.
type imagesDirScope struct {
	root string
	dir  string
}

// ImagesDirFrom extracts the session images store directory from ctx, or ""
// when none is attached.
func ImagesDirFrom(ctx context.Context) string {
	if v, ok := imagesDirScopeFrom(ctx); ok {
		return v.dir
	}
	return ""
}

// imagesDirScopeFrom extracts the wired scope from ctx.
func imagesDirScopeFrom(ctx context.Context) (imagesDirScope, bool) {
	if ctx == nil {
		return imagesDirScope{}, false
	}
	if v, ok := ctx.Value(imagesDirKey{}).(imagesDirScope); ok {
		return v, true
	}
	return imagesDirScope{}, false
}

// imageExts holds the image extensions intercepted by the read_file wrapper.
// Disjoint from docExts — an image read never reaches markitdown.
var imageExts = map[string]struct{}{
	"png":  {},
	"jpg":  {},
	"jpeg": {},
	"gif":  {},
	"webp": {},
}

// isImageExt reports whether the file at path has an image extension that the
// read_file wrapper intercepts.
func isImageExt(path string) bool {
	ext := strings.ToLower(strings.TrimPrefix(filepath.Ext(path), "."))
	_, ok := imageExts[ext]
	return ok
}

// executeImageRead is the image branch of ReadFileDocTool.Execute. Ordering:
// input validation (identical classes to the inner read_file) → SDK path
// resolution (gate-identical failures delegate to the inner tool) → vision
// gate (active model, resolved per call) → coherence read-record → bounded
// read → sniff + normalize → store write → caption + one image block.
//
// Every failure after resolution is execution-class (the call was well-formed;
// the environment — the model's vision capability, the payload, the store —
// could not serve it), mirroring the inner read_file's plain error results.
func (t *ReadFileDocTool) executeImageRead(ctx context.Context, params builtins.ReadFileInput, input json.RawMessage) (sdktools.ToolResult, error) {
	// Range validation mirrors the inner read_file and the document branch:
	// a malformed call keeps its invalid_call class even though valid ranges
	// are ignored for images.
	if params.StartLine < 0 {
		return sdktools.InvalidCallResult("validation error: start_line must be >= 1, got %d", params.StartLine), nil
	}
	if params.EndLine < 0 {
		return sdktools.InvalidCallResult("validation error: end_line must be >= 1, got %d", params.EndLine), nil
	}
	if params.StartLine > 0 && params.EndLine > 0 && params.StartLine > params.EndLine {
		return sdktools.InvalidCallResult("validation error: start_line (%d) must not exceed end_line (%d)", params.StartLine, params.EndLine), nil
	}

	// Resolve via the SDK resolver, identical to the inner read_file including
	// symlink handling, so containment stays consistent across all branches.
	absPath := builtins.ResolvePath(ctx, params.Path)
	if absPath == "" {
		// Escaped workspace or unresolvable workspace root: the inner tool
		// produces the proper error.
		return t.ReadFileTool.Execute(ctx, input)
	}

	// Vision gate: the image block is useless — and, for providers that
	// reject image content, fatal — when the ACTIVE model cannot receive
	// images. The resolver re-reads the active model on every call, so a
	// mid-session switch applies to the next read. A nil resolver or nil
	// options means the model must not receive images (not vision-capable,
	// no usable provider surface, or no credentials): refuse before any
	// provider call with an actionable message.
	resolver := markitdown.VisionResolverFrom(ctx)
	if resolver == nil || resolver() == nil {
		return sdktools.ToolResult{
			Content: "the active model does not support vision: reading image files requires a vision-capable model — switch to a vision-capable model and retry",
			IsError: true,
		}, nil
	}

	// Coherence check, identical to the inner read_file: record the read so a
	// later cross-session write conflict is detected, and surface the same
	// warning line.
	var coherenceWarning string
	if checker := sdktools.CoherenceFrom(ctx); checker != nil {
		checker.Lock(absPath)
		if conflict := checker.CheckRead(ctx, absPath); conflict != nil {
			coherenceWarning = fmt.Sprintf(
				"[!] This file was modified by %q since your last read. Review carefully.\n",
				conflict.ModifiedBy,
			)
		}
		checker.Unlock(absPath)
	}

	// Stat before reading: the mtime+size feed the deterministic store name.
	info, err := os.Stat(absPath)
	if err != nil {
		return t.imageFailure(absPath, fmt.Errorf("failed to read file: %w", err))
	}

	limits := builtins.DefaultImageLimits()
	data, err := safeio.ReadFileLimited(absPath, int64(limits.MaxBytes))
	if err != nil {
		return t.imageFailure(absPath, fmt.Errorf("failed to read file: %w", err))
	}

	format := builtins.SniffImageFormat(data)
	if format == "" {
		return t.imageFailure(absPath, fmt.Errorf(
			"not an image file: %s carries an image extension but its content does not match png/jpeg/gif/webp",
			filepath.Base(absPath)))
	}

	norm, err := builtins.NormalizeImage(data, limits)
	if err != nil {
		return t.imageFailure(absPath, fmt.Errorf("failed to process image (%s, %d bytes): %w", format, len(data), err))
	}

	// Persist the normalized bytes into the session images store under a
	// deterministic name (path+mtime+size), so re-reading an unchanged file
	// rewrites the same entry instead of accumulating duplicates. The store's
	// creation is bound to its containment root (the agent dir) exactly like
	// the attachment path: MkdirAllRealWithin refuses a planted link
	// resolving outside the operator tree, so a store write can never land
	// beyond it (mirrors backend/session/manager_attachment.go).
	scope, ok := imagesDirScopeFrom(ctx)
	if !ok {
		return t.imageFailure(absPath, errors.New("session image store is not available"))
	}
	if err := safeio.MkdirAllRealWithin(scope.root, scope.dir, 0o755); err != nil {
		return t.imageFailure(absPath, fmt.Errorf("failed to create session image store: %w", err))
	}
	target := filepath.Join(scope.dir, fmt.Sprintf("read_%s.jpg", imageStoreKey(absPath, info)))
	if err := atomicWriteFile(target, norm.JPEG, 0o644); err != nil {
		return t.imageFailure(absPath, fmt.Errorf("failed to write the normalized image to the session image store: %w", err))
	}

	block := llm.ContentBlock{
		Type:      "image",
		MediaType: "image/jpeg",
		ImageB64:  base64.StdEncoding.EncodeToString(norm.JPEG),
	}

	content := fmt.Sprintf(
		"[Image: %s | %s %dx%d → normalized to image/jpeg %dx%d | saved to %s]",
		filepath.Base(absPath), format, norm.SrcW, norm.SrcH, norm.OutW, norm.OutH, target,
	)
	// Line-range parameters address text windows; for images they are
	// ignored — say so explicitly rather than silently.
	if params.StartLine > 0 || params.EndLine > 0 {
		content += "\n[Note: start_line/end_line are ignored for image files — the image is returned whole.]"
	}
	if coherenceWarning != "" {
		content = coherenceWarning + content
	}

	t.log.Debug("read_file image branch returned a vision block",
		"path", absPath, "format", format, "out", fmt.Sprintf("%dx%d", norm.OutW, norm.OutH), "stored", target)

	return sdktools.ToolResult{Content: content, Images: []llm.ContentBlock{block}}, nil
}

// imageFailure renders an execution-class failure for the image branch: a
// plain error result whose text names the source file and the concrete
// reason (the call was well-formed — the environment refused it).
func (t *ReadFileDocTool) imageFailure(absPath string, err error) (sdktools.ToolResult, error) {
	t.log.Debug("read_file image branch failed", "path", absPath, "err", err)
	return sdktools.ToolResult{Content: fmt.Sprintf("[Image read failed for %s: %v]", filepath.Base(absPath), err), IsError: true}, nil
}

// imageStoreKey derives the deterministic store-file key over the resolved
// source path, mtime and size, so the key changes when the file changes.
func imageStoreKey(absPath string, info os.FileInfo) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%s\x00%d\x00%d", absPath, info.ModTime().UnixNano(), info.Size())))
	return hex.EncodeToString(h[:16])
}
