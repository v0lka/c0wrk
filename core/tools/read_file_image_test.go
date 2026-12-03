package tools

// read_file_image_test.go — the read_file image branch (ADR-138): vision-gated
// interception, normalization into the session image store, gate symmetry
// with the inner read_file, and the ignored-range/invalid-call contracts.

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/markitdown"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// visionResolverStub returns a non-nil options resolver: the active model is
// vision-capable (the local decision — no provider is ever contacted).
func visionResolverStub() markitdown.VisionResolver {
	return func() *markitdown.VisionOptions {
		return &markitdown.VisionOptions{APIKey: "k", BaseURL: "http://127.0.0.1:1", Model: "vision-model"}
	}
}

// nilVisionResolverStub returns a resolver that reports the active model as
// NOT vision-capable (resolver attached, options nil).
func nilVisionResolverStub() markitdown.VisionResolver {
	return func() *markitdown.VisionOptions { return nil }
}

// writeTestPNG writes a WxH RGBA PNG (opaque red) into dir and returns its
// workspace-relative name.
func writeTestPNG(t *testing.T, dir, name string, w, h int) {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for x := 0; x < w; x++ {
		for y := 0; y < h; y++ {
			img.Set(x, y, color.RGBA{R: 200, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("png.Encode: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), buf.Bytes(), 0o644); err != nil {
		t.Fatalf("write PNG fixture: %v", err)
	}
}

// imageTestContext wires a workspace, an images store (rooted in its own
// temp dir, like the backend's session-scoped store under the agent dir) and
// a vision-capable active model into one context.
func imageTestContext(t *testing.T, ws, imagesDir string) context.Context {
	t.Helper()
	ctx := sdktools.WithWorkspacePath(context.Background(), ws)
	ctx = WithImagesDir(ctx, imagesDir, imagesDir)
	return markitdown.WithVisionResolver(ctx, visionResolverStub())
}

// --- Happy path: vision-capable model → block + caption + stored bytes ---

func TestExecute_ImageRead_ReturnsBlockAndStoresBytes(t *testing.T) {
	ws := t.TempDir()
	imagesDir := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 64, 48)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	result, err := tool.Execute(imageTestContext(t, ws, imagesDir), []byte(`{"path": "photo.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if result.IsError {
		t.Fatalf("unexpected error result: %s", result.Content)
	}
	if len(result.Images) != 1 {
		t.Fatalf("len(Images) = %d, want 1", len(result.Images))
	}
	blk := result.Images[0]
	if blk.Type != "image" || blk.MediaType != "image/jpeg" {
		t.Errorf("block = %s/%s, want image/image/jpeg (uniform normalized type)", blk.Type, blk.MediaType)
	}
	raw, err := base64.StdEncoding.DecodeString(blk.ImageB64)
	if err != nil {
		t.Fatalf("block ImageB64 is not valid base64: %v", err)
	}
	img, format, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		t.Fatalf("stored image does not decode: %v", err)
	}
	if format != "jpeg" {
		t.Errorf("normalized format = %s, want jpeg", format)
	}
	if b := img.Bounds(); b.Dx() != 64 || b.Dy() != 48 {
		t.Errorf("normalized dims = %dx%d, want 64x48", b.Dx(), b.Dy())
	}

	// Caption carries name, source dims, normalized media type and the store path.
	var storedPath string
	for _, want := range []string{"photo.png", "64x48", "image/jpeg"} {
		if !strings.Contains(result.Content, want) {
			t.Errorf("caption %q lacks %q", result.Content, want)
		}
	}
	if idx := strings.Index(result.Content, "saved to "); idx >= 0 {
		storedPath = strings.TrimSpace(result.Content[idx+len("saved to "):])
		storedPath = strings.TrimSuffix(storedPath, "]")
		if !strings.HasPrefix(storedPath, imagesDir) {
			t.Errorf("caption path %q is not inside the images store %q", storedPath, imagesDir)
		}
	} else {
		t.Fatalf("caption lacks the store path: %s", result.Content)
	}

	// The stored bytes exist on disk and are the normalized JPEG.
	data, err := os.ReadFile(storedPath)
	if err != nil {
		t.Fatalf("stored image not readable: %v", err)
	}
	if _, format, err := image.Decode(bytes.NewReader(data)); err != nil || format != "jpeg" {
		t.Errorf("on-disk store entry does not decode as jpeg: %v (%s)", err, format)
	}
}

// Re-reading the same unchanged file rewrites the SAME store entry.
func TestExecute_ImageRead_DeterministicStoreName(t *testing.T) {
	ws := t.TempDir()
	imagesDir := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := imageTestContext(t, ws, imagesDir)
	for i := 0; i < 2; i++ {
		result, err := tool.Execute(ctx, []byte(`{"path": "photo.png"}`))
		if err != nil || result.IsError {
			t.Fatalf("read %d failed: %v / %s", i, err, result.Content)
		}
	}
	entries, err := os.ReadDir(imagesDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Errorf("store holds %d entries after two identical reads, want 1 (deterministic name)", len(entries))
	}
}

// JPEG sources normalize too (extension interception covers the whole set).
func TestExecute_ImageRead_JPEGSource(t *testing.T) {
	ws := t.TempDir()
	imagesDir := t.TempDir()
	img := image.NewRGBA(image.Rect(0, 0, 20, 10))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "shot.jpg"), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	result, err := tool.Execute(imageTestContext(t, ws, imagesDir), []byte(`{"path": "shot.jpg"}`))
	if err != nil || result.IsError {
		t.Fatalf("read failed: %v / %s", err, result.Content)
	}
	if len(result.Images) != 1 || !strings.Contains(result.Content, "jpeg") {
		t.Errorf("expected one jpeg block + caption, got %d blocks / %s", len(result.Images), result.Content)
	}
}

// --- Vision gate: non-vision model → execution-class refusal, no images ---

func TestExecute_ImageRead_VisionGate_NilResolver(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := sdktools.WithWorkspacePath(context.Background(), ws)
	store := t.TempDir()
	ctx = WithImagesDir(ctx, store, store)
	// No vision resolver attached at all.

	result, err := tool.Execute(ctx, []byte(`{"path": "photo.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected an error result for a non-vision model")
	}
	if result.ErrorKind != "" {
		t.Errorf("ErrorKind = %q, want the zero execution class", result.ErrorKind)
	}
	if len(result.Images) != 0 {
		t.Errorf("a vision refusal must not carry image blocks, got %d", len(result.Images))
	}
	if !strings.Contains(result.Content, "vision") || !strings.Contains(result.Content, "model") {
		t.Errorf("refusal %q is not actionable (must name vision and the model switch)", result.Content)
	}
}

func TestExecute_ImageRead_VisionGate_ResolverReturnsNil(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := sdktools.WithWorkspacePath(context.Background(), ws)
	store := t.TempDir()
	ctx = WithImagesDir(ctx, store, store)
	ctx = markitdown.WithVisionResolver(ctx, nilVisionResolverStub())

	result, err := tool.Execute(ctx, []byte(`{"path": "photo.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError || len(result.Images) != 0 || result.ErrorKind != "" {
		t.Errorf("expected a plain execution-class refusal without images, got isError=%v kind=%q images=%d",
			result.IsError, result.ErrorKind, len(result.Images))
	}
}

// The vision gate must NOT shadow the path gates: an escaped-workspace path
// fails identically to the inner read_file, on vision and non-vision models
// alike.
func TestExecute_ImageRead_GateSymmetry_EscapedWorkspace(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "keep.txt"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}

	inner := builtins.NewReadFileTool()
	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)

	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{"vision", imageTestContext(t, ws, t.TempDir())},
		{"non-vision", func() context.Context {
			store := t.TempDir()
			return WithImagesDir(sdktools.WithWorkspacePath(context.Background(), ws), store, store)
		}()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := []byte(`{"path": "../escaped.png"}`)
			got, err := tool.Execute(tc.ctx, input)
			if err != nil {
				t.Fatalf("Execute returned error: %v", err)
			}
			want, err := inner.Execute(tc.ctx, input)
			if err != nil {
				t.Fatalf("inner Execute returned error: %v", err)
			}
			if !got.IsError {
				t.Fatalf("expected an error result, got: %s", got.Content)
			}
			if got.Content != want.Content {
				t.Errorf("gate result diverges from inner read_file:\n got: %s\nwant: %s", got.Content, want.Content)
			}
			if got.ErrorKind != want.ErrorKind {
				t.Errorf("ErrorKind = %q, want inner's %q", got.ErrorKind, want.ErrorKind)
			}
		})
	}
}

// A relative symlink whose target escapes the workspace is refused by the
// resolver exactly as for a plain read (the fail-closed direction).
func TestExecute_ImageRead_GateSymmetry_EscapingSymlink(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	writeTestPNG(t, outside, "secret.png", 4, 4)
	if err := os.Symlink(filepath.Join(outside, "secret.png"), filepath.Join(ws, "link.png")); err != nil {
		t.Fatal(err)
	}

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	result, err := tool.Execute(imageTestContext(t, ws, t.TempDir()), []byte(`{"path": "link.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError {
		t.Fatalf("an escaping symlink must be refused, got: %s", result.Content)
	}
	if len(result.Images) != 0 {
		t.Errorf("a refused read must not carry image blocks, got %d", len(result.Images))
	}
}

// A missing file surfaces the same "failed to read" shape as the inner tool
// (vision gate passes first — the model is vision-capable — then the read
// fails on existence, not on authorization).
func TestExecute_ImageRead_MissingFile_FailsLikeReadFile(t *testing.T) {
	ws := t.TempDir()
	inner := builtins.NewReadFileTool()
	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := imageTestContext(t, ws, t.TempDir())

	input := []byte(`{"path": "ghost.png"}`)
	got, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	want, err := inner.Execute(ctx, input)
	if err != nil {
		t.Fatalf("inner Execute returned error: %v", err)
	}
	if !got.IsError {
		t.Fatalf("expected an error result, got: %s", got.Content)
	}
	if !strings.Contains(got.Content, "failed to read") || !strings.Contains(want.Content, "failed to read") {
		t.Errorf("missing-file shape diverges: got %q, inner %q", got.Content, want.Content)
	}
}

// Image content that does not sniff as an image is refused.
func TestExecute_ImageRead_NonImagePayload(t *testing.T) {
	ws := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "fake.png"), []byte("definitely not an image payload"), 0o644); err != nil {
		t.Fatal(err)
	}

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	result, err := tool.Execute(imageTestContext(t, ws, t.TempDir()), []byte(`{"path": "fake.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "not an image file") {
		t.Errorf("expected a not-an-image refusal, got isError=%v: %s", result.IsError, result.Content)
	}
	if len(result.Images) != 0 {
		t.Errorf("a refused read must not carry image blocks, got %d", len(result.Images))
	}
}

// --- Line-range contract: valid ranges ignored with an explicit note ---

func TestExecute_ImageRead_LineRangeIgnoredWithNote(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	result, err := tool.Execute(imageTestContext(t, ws, t.TempDir()), []byte(`{"path": "photo.png", "start_line": 2, "end_line": 3}`))
	if err != nil || result.IsError {
		t.Fatalf("ranged image read must succeed, got %v / %s", err, result.Content)
	}
	if !strings.Contains(result.Content, "ignored for image files") {
		t.Errorf("caption must note the ignored range: %s", result.Content)
	}
	if len(result.Images) != 1 {
		t.Errorf("expected the image block despite the range, got %d", len(result.Images))
	}
}

// Malformed ranges keep the inner invalid_call class even for images.
func TestExecute_ImageRead_InvalidRangeInvalidCall(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := imageTestContext(t, ws, t.TempDir())

	input, _ := json.Marshal(map[string]any{"path": "photo.png", "start_line": 10, "end_line": 5})
	result, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError || result.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("inverted range = isError=%v kind=%q, want invalid_call", result.IsError, result.ErrorKind)
	}
}

// --- Store contract: missing images dir is an explicit failure ---

func TestExecute_ImageRead_MissingImagesDir(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := markitdown.WithVisionResolver(sdktools.WithWorkspacePath(context.Background(), ws), visionResolverStub())
	// No WithImagesDir — the backend did not deliver a store.

	result, err := tool.Execute(ctx, []byte(`{"path": "photo.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError || !strings.Contains(result.Content, "image store") {
		t.Errorf("expected a store-missing refusal, got isError=%v: %s", result.IsError, result.Content)
	}
}

// --- Content-backed caching: the caption is what replays ---

func TestIsContentBacked_ImageFormats(t *testing.T) {
	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	for _, f := range []string{"photo.png", "shot.jpg", "shot.JPEG", "anim.gif", "pic.webp"} {
		input, _ := json.Marshal(map[string]string{"path": f})
		if !tool.IsContentBacked(context.Background(), input) {
			t.Errorf("IsContentBacked(%q) = false, want true (caption caches, images ride the block channel)", f)
		}
	}
	for _, f := range []string{"notes.txt", "main.go"} {
		input, _ := json.Marshal(map[string]string{"path": f})
		if tool.IsContentBacked(context.Background(), input) {
			t.Errorf("IsContentBacked(%q) = true, want false", f)
		}
	}
}

// --- Group stays local_read through the wrapper ---

func TestReadFileDocTool_GroupStaysLocalRead(t *testing.T) {
	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	if tool.ToolGroup != sdktools.GroupLocalRead {
		t.Errorf("wrapper ToolGroup = %q, want %q (inherited from the inner tool)", tool.ToolGroup, sdktools.GroupLocalRead)
	}
}

// --- Context carrier ---

func TestImagesDirCarrier(t *testing.T) {
	if got := ImagesDirFrom(context.Background()); got != "" {
		t.Errorf("ImagesDirFrom(empty ctx) = %q, want \"\"", got)
	}
	if WithImagesDir(context.Background(), "", "/store") != context.Background() {
		t.Error("WithImagesDir with an empty root must leave ctx unchanged (fail closed)")
	}
	if WithImagesDir(context.Background(), "/agent", "") != context.Background() {
		t.Error("WithImagesDir with an empty dir must leave ctx unchanged")
	}
	ctx := WithImagesDir(context.Background(), "/agent", "/store")
	if got := ImagesDirFrom(ctx); got != "/store" {
		t.Errorf("ImagesDirFrom = %q, want %q", got, "/store")
	}
}

// A planted link at the store path resolving OUTSIDE the containment root
// must refuse the store creation: WithImagesDir carries the agent-dir
// boundary and the store is created through MkdirAllRealWithin (the
// attachment path's contract), so a symlinked store can never divert the
// tool's persisted images outside the operator tree.
func TestExecute_ImageRead_PlantedStoreLinkOutsideRootRefused(t *testing.T) {
	ws := t.TempDir()
	writeTestPNG(t, ws, "photo.png", 8, 8)

	root := t.TempDir()
	store := filepath.Join(root, "projects", "p", "sessions", "s", "images")
	if err := os.MkdirAll(filepath.Dir(store), 0o755); err != nil {
		t.Fatalf("create session tree: %v", err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, store); err != nil {
		t.Fatalf("plant link: %v", err)
	}

	tool := NewReadFileDocTool(builtins.DefaultFileLimits(), nil, nil)
	ctx := sdktools.WithWorkspacePath(context.Background(), ws)
	ctx = WithImagesDir(ctx, root, store)
	ctx = markitdown.WithVisionResolver(ctx, visionResolverStub())

	result, err := tool.Execute(ctx, []byte(`{"path": "photo.png"}`))
	if err != nil {
		t.Fatalf("Execute returned error: %v", err)
	}
	if !result.IsError {
		t.Fatal("expected an execution-class failure for the planted store link")
	}
	if !strings.Contains(result.Content, "create session image store") {
		t.Errorf("failure %q does not name the store-creation refusal", result.Content)
	}
	// The refused write must not have landed through the link.
	if entries, err := os.ReadDir(outside); err != nil || len(entries) != 0 {
		t.Errorf("the outside directory must stay empty, got %v (%v)", entries, err)
	}
}
