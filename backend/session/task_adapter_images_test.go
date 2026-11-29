package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"io"
	"log/slog"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/sp4rk/agent"
	"github.com/v0lka/sp4rk/llm"
	"github.com/v0lka/sp4rk/safeio"
	sdktools "github.com/v0lka/sp4rk/tools"
)

// makeTestStepImage encodes a WxH opaque PNG as a realistic tool-returned
// image payload; withNoise fills every pixel with pseudo-random color so the
// compressed bytes (and their base64) are large enough for row-size asserts.
func makeTestStepImage(t *testing.T, w, h int, withNoise bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			if withNoise {
				img.Set(x, y, color.RGBA{R: uint8(rand.IntN(256)), G: uint8(rand.IntN(256)), B: uint8(rand.IntN(256)), A: 255})
			} else {
				img.Set(x, y, color.RGBA{R: 200, G: 30, B: 40, A: 255})
			}
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode test png: %v", err)
	}
	return buf.Bytes()
}

func newImageWiredAdapter(store *SQLiteSessionStore, root, imagesDir string) *TaskStoreAdapter {
	a := NewTaskStoreAdapter(store)
	a.SetLogger(testLogger(io.Discard))
	a.SetImagesDir(func() string { return imagesDir })
	// root is an existing agent-dir stand-in containing imagesDir — the
	// manager's exact wiring (MkdirAllRealWithin demands an existing
	// boundary).
	a.SetImagesDirRoot(root)
	return a
}

// TestStepImagesNeverReachSQLite verifies the core persistence invariant:
// marshaling a step that carries an image block writes the bytes to the
// session images dir as tool-<uuid>.<ext>, persists only the reference
// (path + media type + dimensions), and the stored row carries no base64
// blob — the row size stays bounded regardless of the image payload.
func TestStepImagesNeverReachSQLite(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()

	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, testProjectID, sessionID)
	adapter := newImageWiredAdapter(store, agentDir, imagesDir)
	taskID := "task-img-ext"
	if err := adapter.PersistNewTask(taskID, sessionID, "externalize images"); err != nil {
		t.Fatalf("PersistNewTask: %v", err)
	}

	raw := makeTestStepImage(t, 128, 128, true)
	b64 := base64.StdEncoding.EncodeToString(raw)
	steps := []agent.Step{{
		Observation: "screenshot taken",
		Images:      []llm.ContentBlock{{Type: "image", ImageB64: b64, MediaType: "image/png"}},
	}}
	if err := adapter.PersistStepResult(taskID, "step_1", "sum", "full", "", steps); err != nil {
		t.Fatalf("PersistStepResult: %v", err)
	}

	// The stored row: no base64 blob, small bounded row, reference fields present.
	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	recs, err := store.LoadTaskSteps(ctx, taskID)
	if err != nil {
		t.Fatalf("LoadTaskSteps: %v", err)
	}
	if len(recs) != 1 {
		t.Fatalf("stored %d step records, want 1", len(recs))
	}
	stored := string(recs[0].Steps)
	if strings.Contains(stored, "image_b64") || strings.Contains(stored, b64) {
		t.Fatalf("stored steps JSON carries inline base64: %d bytes, prefix %q", len(stored), stored[:min(120, len(stored))])
	}
	if len(stored) > 2048 {
		t.Fatalf("stored steps row = %d bytes; must stay bounded regardless of image size", len(stored))
	}
	for _, want := range []string{`"path":"tool-`, `"media_type":"image/png"`, `"width":128`, `"height":128`} {
		if !strings.Contains(stored, want) {
			t.Errorf("stored steps JSON missing %s in: %s", want, stored)
		}
	}

	// The bytes live on disk under tool-<uuid>.<ext>, exactly one file.
	entries, err := os.ReadDir(imagesDir)
	if err != nil {
		t.Fatalf("read images dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("images dir holds %d entries, want exactly the one tool image", len(entries))
	}
	name := entries[0].Name()
	if !strings.HasPrefix(name, "tool-") || filepath.Ext(name) != ".png" {
		t.Errorf("image file name = %q, want tool-<uuid>.png", name)
	}
	onDisk, err := os.ReadFile(filepath.Join(imagesDir, name))
	if err != nil {
		t.Fatalf("read externalized image: %v", err)
	}
	if !bytes.Equal(onDisk, raw) {
		t.Error("on-disk bytes differ from the original image payload")
	}

	// Re-persisting the same content is content-addressed: no duplicate files.
	if err := adapter.PersistStepResult(taskID, "step_1", "sum", "full", "", steps); err != nil {
		t.Fatalf("re-persist: %v", err)
	}
	entries, err = os.ReadDir(imagesDir)
	if err != nil {
		t.Fatalf("re-read images dir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("re-persist produced %d files, want 1 (content-addressed name)", len(entries))
	}
}

// TestStepImagesRestoreReencodesFromDisk simulates an app restart: a fresh
// adapter over the same store re-encodes the persisted references back into
// image blocks with the original bytes, for both LoadTaskState and
// LoadTrajectory.
func TestStepImagesRestoreReencodesFromDisk(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()

	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, testProjectID, sessionID)
	writer := newImageWiredAdapter(store, agentDir, imagesDir)
	taskID := "task-img-restore"
	if err := writer.PersistNewTask(taskID, sessionID, "restore images"); err != nil {
		t.Fatalf("PersistNewTask: %v", err)
	}

	raw := makeTestStepImage(t, 6, 4, false)
	b64 := base64.StdEncoding.EncodeToString(raw)
	steps := []agent.Step{{
		Observation: "shot",
		Images:      []llm.ContentBlock{{Type: "image", ImageB64: b64, MediaType: "image/png"}},
	}}
	if err := writer.PersistStepResult(taskID, "step_1", "sum", "full", "", steps); err != nil {
		t.Fatalf("PersistStepResult: %v", err)
	}
	if err := writer.SaveTrajectory(taskID, steps); err != nil {
		t.Fatalf("SaveTrajectory: %v", err)
	}

	// Fresh adapter = post-restart reader over the same DB and dir.
	reader := newImageWiredAdapter(store, agentDir, imagesDir)

	state, err := reader.LoadTaskState(taskID)
	if err != nil {
		t.Fatalf("LoadTaskState: %v", err)
	}
	got, ok := state.StepResults["step_1"]
	if !ok {
		t.Fatal("restored state has no step_1 result")
	}
	if len(got.Steps) != 1 || len(got.Steps[0].Images) != 1 {
		t.Fatalf("restored step images = %v, want one re-encoded block", got.Steps[0].Images)
	}
	block := got.Steps[0].Images[0]
	if block.ImageB64 != b64 || block.MediaType != "image/png" {
		t.Errorf("re-encoded block = media %q b64 len %d, want original png payload", block.MediaType, len(block.ImageB64))
	}

	traj, err := reader.LoadTrajectory(taskID)
	if err != nil {
		t.Fatalf("LoadTrajectory: %v", err)
	}
	if len(traj) != 1 || len(traj[0].Images) != 1 || traj[0].Images[0].ImageB64 != b64 {
		t.Fatalf("restored trajectory images wrong: %+v", traj)
	}
}

// TestStepImagesMissingFileRestoresPlaceholder proves a vanished image file
// cannot break restore: LoadTaskState succeeds, the step carries no image
// block, and the observation gains the placeholder note. An unwired adapter
// (no images dir resolver) degrades the same way.
func TestStepImagesMissingFileRestoresPlaceholder(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()

	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, testProjectID, sessionID)
	writer := newImageWiredAdapter(store, agentDir, imagesDir)
	taskID := "task-img-missing"
	if err := writer.PersistNewTask(taskID, sessionID, "missing image"); err != nil {
		t.Fatalf("PersistNewTask: %v", err)
	}

	raw := makeTestStepImage(t, 3, 3, false)
	steps := []agent.Step{{
		Observation: "shot",
		Images:      []llm.ContentBlock{{Type: "image", ImageB64: base64.StdEncoding.EncodeToString(raw), MediaType: "image/png"}},
	}}
	if err := writer.PersistStepResult(taskID, "step_1", "sum", "full", "", steps); err != nil {
		t.Fatalf("PersistStepResult: %v", err)
	}

	entries, err := os.ReadDir(imagesDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected exactly one externalized file (err=%v, n=%d)", err, len(entries))
	}
	if err := os.Remove(filepath.Join(imagesDir, entries[0].Name())); err != nil {
		t.Fatalf("remove image file: %v", err)
	}

	reader := newImageWiredAdapter(store, agentDir, imagesDir)
	state, err := reader.LoadTaskState(taskID)
	if err != nil {
		t.Fatalf("restore with missing image file must not fail: %v", err)
	}
	got := state.StepResults["step_1"]
	if len(got.Steps) != 1 || len(got.Steps[0].Images) != 0 {
		t.Fatalf("restored step = %+v, want no image blocks after the file vanished", got.Steps)
	}
	if !strings.Contains(got.Steps[0].Observation, "image file missing") {
		t.Errorf("observation = %q, want the placeholder note", got.Steps[0].Observation)
	}

	// A bare (unwired) adapter is a lookup flow: no dir to resolve against,
	// so the block is skipped QUIETLY — no placeholder note is fabricated
	// (the file is not known to be missing), only a Debug trace.
	bare := NewTaskStoreAdapter(store)
	bare.SetLogger(testLogger(io.Discard))
	state2, err := bare.LoadTaskState(taskID)
	if err != nil {
		t.Fatalf("bare-adapter restore must not fail: %v", err)
	}
	got2 := state2.StepResults["step_1"]
	if len(got2.Steps[0].Images) != 0 {
		t.Errorf("bare restore = %+v, want no image blocks on an unwired adapter", got2.Steps[0])
	}
	if strings.Contains(got2.Steps[0].Observation, "image file missing") {
		t.Errorf("bare restore observation = %q, want no missing-file placeholder (the file exists — only the dir lookup is unwired)", got2.Steps[0].Observation)
	}
}

// TestStepImageRefRejectsNonBasenamePaths proves the restore path cannot be
// turned into an arbitrary-file read by a corrupt or hand-edited DB row: the
// writer only ever persists tool-<uuid>.<ext> basenames, so a reference
// carrying separators or a "."/".." component is rejected before the join —
// a wired adapter degrades it to the ordinary missing-file placeholder, and
// bytes living outside the session images dir never reach the restored step.
// The secret file sits at the traversal TARGET of the images dir (a sibling
// of it), so the assertions are discriminating: with the validation removed,
// ../escape.png resolves to a real readable file whose bytes would surface
// in the restored step instead of a placeholder.
func TestStepImageRefRejectsNonBasenamePaths(t *testing.T) {
	base := t.TempDir()
	imagesDir := filepath.Join(base, "images")
	if err := os.MkdirAll(imagesDir, 0o755); err != nil {
		t.Fatalf("mkdir images dir: %v", err)
	}
	outsidePayload := []byte("secret-bytes-outside-images-dir")
	if err := os.WriteFile(filepath.Join(base, "escape.png"), outsidePayload, 0o644); err != nil {
		t.Fatalf("write outside file: %v", err)
	}

	for _, name := range []string{"../escape.png", "../../escape.png", "sub/escape.png", "..", "."} {
		raw, err := readStepImageFile(name, imagesDir)
		if err == nil {
			t.Fatalf("readStepImageFile(%q) must reject a non-basename ref", name)
		}
		if !strings.Contains(err.Error(), "not a plain basename") {
			t.Errorf("readStepImageFile(%q) error = %v, want the basename-validation error", name, err)
		}
		if len(raw) != 0 {
			t.Errorf("readStepImageFile(%q) returned %d bytes, want none", name, len(raw))
		}
	}

	// A well-formed basename still resolves inside the dir.
	if err := os.WriteFile(filepath.Join(imagesDir, "tool-x.png"), outsidePayload, 0o644); err != nil {
		t.Fatalf("write inside file: %v", err)
	}
	raw, err := readStepImageFile("tool-x.png", imagesDir)
	if err != nil || string(raw) != string(outsidePayload) {
		t.Fatalf("basename ref must still resolve: raw=%q err=%v", raw, err)
	}

	// End-to-end: a tampered row (traversal path pointing at the REAL sibling
	// file) degrades to the placeholder instead of inlining the outside
	// bytes — with the validation removed, this row would restore the secret
	// as a live image block.
	tampered := `[{"observation":"shot","images":[{"type":"image","media_type":"image/png","path":"../escape.png"}]}]`
	steps, err := unmarshalStepsReified([]byte(tampered), imagesDir, testLogger(io.Discard))
	if err != nil {
		t.Fatalf("tampered row must not fail restore: %v", err)
	}
	if len(steps) != 1 || len(steps[0].Images) != 0 {
		t.Fatalf("tampered row restored images = %v, want none", steps[0].Images)
	}
	if !strings.Contains(steps[0].Observation, "image file missing") {
		t.Errorf("observation = %q, want the missing-file placeholder", steps[0].Observation)
	}
	if strings.Contains(steps[0].Observation, string(outsidePayload)) {
		t.Error("outside bytes leaked into the restored step")
	}
}

// TestStepImagesLegacyInlineRowsStillLoad pins backward compatibility: rows
// written before externalization (inline base64, no path) load unchanged
// through the wired adapter.
func TestStepImagesLegacyInlineRowsStillLoad(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()

	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, testProjectID, sessionID)
	adapter := newImageWiredAdapter(store, agentDir, imagesDir)
	taskID := "task-img-legacy"
	if err := adapter.PersistNewTask(taskID, sessionID, "legacy"); err != nil {
		t.Fatalf("PersistNewTask: %v", err)
	}

	raw := makeTestStepImage(t, 5, 5, false)
	b64 := base64.StdEncoding.EncodeToString(raw)
	legacy, err := marshalStepsExternalized([]agent.Step{{
		Observation: "legacy shot",
		Images:      []llm.ContentBlock{{Type: "image", ImageB64: b64, MediaType: "image/png"}},
	}}, "", "", testLogger(io.Discard)) // empty images dir = legacy inline marshal
	if err != nil {
		t.Fatalf("marshal legacy steps: %v", err)
	}
	if !strings.Contains(string(legacy), "image_b64") {
		t.Fatal("legacy marshal must keep the inline form")
	}

	ctx, cancel := context.WithTimeout(context.Background(), storeCallTimeout)
	defer cancel()
	if err := store.SaveTaskStep(ctx, taskID, TaskStepRecord{
		StepID:    "step_legacy",
		TaskID:    taskID,
		Steps:     legacy,
		CreatedAt: time.Now(),
	}); err != nil {
		t.Fatalf("SaveTaskStep: %v", err)
	}

	state, err := adapter.LoadTaskState(taskID)
	if err != nil {
		t.Fatalf("LoadTaskState: %v", err)
	}
	got := state.StepResults["step_legacy"]
	if len(got.Steps) != 1 || len(got.Steps[0].Images) != 1 || got.Steps[0].Images[0].ImageB64 != b64 {
		t.Fatalf("legacy inline row did not pass through: %+v", got.Steps)
	}
	if strings.Contains(got.Steps[0].Observation, "image file missing") {
		t.Error("legacy inline row must not gain a placeholder note")
	}
}

// TestForkSessionImagesCopiesToolImages verifies the fork half: only the
// tool-externalized step images are copied into the fork's images dir, and
// the fork's freshly wired adapter re-encodes from its own copy.
func TestForkSessionImagesCopiesToolImages(t *testing.T) {
	m := NewManager(nil, func(Event) {}, t.TempDir())
	m.stopTimeout = 5 * time.Second
	t.Cleanup(m.Shutdown)

	const srcSession, dstSession = "fork-img-src", "fork-img-dst"
	raw := makeTestStepImage(t, 4, 4, false)
	srcDir := config.SessionImagesDir(m.agentDir, testProjectID, srcSession)
	if err := safeio.MkdirAllReal(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src images dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "tool-src-1.png"), raw, 0o644); err != nil {
		t.Fatalf("write src tool image: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "attachment-not-tool.png"), raw, 0o644); err != nil {
		t.Fatalf("write src attachment image: %v", err)
	}

	if err := m.ForkSessionImages(testProjectID, srcSession, dstSession); err != nil {
		t.Fatalf("ForkSessionImages: %v", err)
	}

	dstDir := config.SessionImagesDir(m.agentDir, testProjectID, dstSession)
	entries, err := os.ReadDir(dstDir)
	if err != nil {
		t.Fatalf("read fork images dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "tool-src-1.png" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("fork images dir = %v, want exactly [tool-src-1.png]", names)
	}
	copied, err := os.ReadFile(filepath.Join(dstDir, "tool-src-1.png"))
	if err != nil {
		t.Fatalf("read copied image: %v", err)
	}
	if !bytes.Equal(copied, raw) {
		t.Error("copied bytes differ from the source image")
	}

	// Idempotent re-copy (fork of a fork flows re-run it) stays consistent.
	if err := m.ForkSessionImages(testProjectID, srcSession, dstSession); err != nil {
		t.Fatalf("re-copy: %v", err)
	}
	entries, _ = os.ReadDir(dstDir)
	if len(entries) != 1 {
		t.Errorf("re-copy produced %d entries, want 1", len(entries))
	}

	// A missing source dir is not an error (nothing to copy).
	if err := m.ForkSessionImages(testProjectID, "fork-img-none", dstSession); err != nil {
		t.Errorf("fork with no source images dir = %v, want nil", err)
	}
}

// TestForkSessionImagesSkipsSymlinks proves the fork never follows a symlink
// in the source images store: a planted or stray tool-* symlink is skipped
// with a WARN (its target's bytes must not enter the fork's store as a
// regular file the restore would re-encode into the model context — the
// same invariant readStepImageFile enforces at restore), real tool files
// copy normally, and the fork itself does not fail. Even a benign target
// pointing inside the store is not dereferenced.
func TestForkSessionImagesSkipsSymlinks(t *testing.T) {
	m := NewManager(nil, func(Event) {}, t.TempDir())
	m.stopTimeout = 5 * time.Second
	t.Cleanup(m.Shutdown)

	const srcSession, dstSession = "fork-sym-src", "fork-sym-dst"
	raw := makeTestStepImage(t, 4, 4, false)
	srcDir := config.SessionImagesDir(m.agentDir, testProjectID, srcSession)
	if err := safeio.MkdirAllReal(srcDir, 0o755); err != nil {
		t.Fatalf("mkdir src images dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcDir, "tool-real.png"), raw, 0o644); err != nil {
		t.Fatalf("write real tool image: %v", err)
	}
	if err := os.Symlink(filepath.Join(srcDir, "tool-real.png"), filepath.Join(srcDir, "tool-link.png")); err != nil {
		t.Fatalf("create symlink: %v", err)
	}

	// Intercept the expected WARN at its source: the skip is part of the
	// behavior under test, not noise.
	var logBuf bytes.Buffer
	m.SetLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))

	if err := m.ForkSessionImages(testProjectID, srcSession, dstSession); err != nil {
		t.Fatalf("ForkSessionImages: %v", err)
	}

	dstDir := config.SessionImagesDir(m.agentDir, testProjectID, dstSession)
	entries, err := os.ReadDir(dstDir)
	if err != nil {
		t.Fatalf("read fork images dir: %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "tool-real.png" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Fatalf("fork images dir = %v, want exactly [tool-real.png] (symlink skipped)", names)
	}
	if !strings.Contains(logBuf.String(), "symlink") {
		t.Errorf("expected the symlink-skip WARN in the captured log, got %q", logBuf.String())
	}
}

// TestEventEmitterToolResultWithImages_ThumbnailPayload verifies the
// tool_result event carries the 64px data-URI thumbnail (StoredImageMetadata
// pattern — dimensions + media type, never full bytes) and omits the key
// entirely when the result had no images.
func TestEventEmitterToolResultWithImages_ThumbnailPayload(t *testing.T) {
	var received Event
	emitter := NewEventEmitter("sess-img", func(e Event) { received = e })

	raw := makeTestStepImage(t, 8, 6, false)
	emitter.ToolResultWithImages(1, 0, 12, "preview", false, "", []llm.ContentBlock{
		{Type: "image", ImageB64: base64.StdEncoding.EncodeToString(raw), MediaType: "image/png"},
	})
	if received.Type != "tool_result" {
		t.Fatalf("event type = %q, want tool_result", received.Type)
	}
	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("data type = %T, want map[string]any", received.Data)
	}
	imgs, ok := data["images"].([]toolResultImageInfo)
	if !ok || len(imgs) != 1 {
		t.Fatalf("images payload = %T (%v), want one toolResultImageInfo", data["images"], data["images"])
	}
	if imgs[0].MediaType != "image/png" || imgs[0].Width != 8 || imgs[0].Height != 6 {
		t.Errorf("image info = %+v, want media image/png 8x6", imgs[0])
	}
	if !strings.HasPrefix(imgs[0].Thumbnail, "data:image/jpeg;base64,") {
		t.Fatalf("thumbnail = %.40q, want a JPEG data URI", imgs[0].Thumbnail)
	}
	// The thumbnail decodes as a real (small) JPEG.
	payload, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(imgs[0].Thumbnail, "data:image/jpeg;base64,"))
	if err != nil {
		t.Fatalf("decode thumbnail: %v", err)
	}
	decoded, format, err := image.Decode(bytes.NewReader(payload))
	if err != nil {
		t.Fatalf("thumbnail is not a decodable image: %v", err)
	}
	if format != "jpeg" {
		t.Errorf("thumbnail format = %q, want jpeg", format)
	}
	if bounds := decoded.Bounds(); bounds.Dx() > thumbnailSize && bounds.Dy() > thumbnailSize {
		t.Errorf("thumbnail bounds = %v, long edge must be capped at %dpx", bounds, thumbnailSize)
	}

	// No images → no key on the wire.
	emitter.ToolResultWithImages(2, 0, 5, "plain", false, "", nil)
	data2, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("second data type = %T, want map[string]any", received.Data)
	}
	if step, ok := data2["step"].(int); !ok || step != 2 {
		t.Fatalf("second event step = %v, want 2", data2["step"])
	}
	if _, present := data2["images"]; present {
		t.Error("images key present on an image-less result")
	}

	// Error results keep the typed class alongside the images payload.
	emitter.ToolResultWithImages(3, 0, 7, "bad", true, sdktools.ToolErrorInvalidCall, []llm.ContentBlock{
		{Type: "image", ImageB64: base64.StdEncoding.EncodeToString(raw), MediaType: "image/png"},
	})
	errData, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("third data type = %T, want map[string]any", received.Data)
	}
	if errData["error_kind"] != string(sdktools.ToolErrorInvalidCall) {
		t.Errorf("error_kind = %v, want %q", errData["error_kind"], sdktools.ToolErrorInvalidCall)
	}
	if _, present := errData["images"]; !present {
		t.Error("images payload dropped on an error result")
	}
}

// TestStepImagesTruncatedFileRestoresPlaceholder proves the corrupt-file
// twin of the missing-file case is handled: a store file whose byte count
// contradicts the persisted reference (a truncated file) must not silently
// re-encode into a corrupt image block riding into the LLM context — the
// restore degrades exactly like a vanished file (Warn + placeholder note,
// no image block). The WARN is part of the contract under test and is
// asserted at its source.
func TestStepImagesTruncatedFileRestoresPlaceholder(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()

	agentDir := t.TempDir()
	imagesDir := config.SessionImagesDir(agentDir, testProjectID, sessionID)
	writer := newImageWiredAdapter(store, agentDir, imagesDir)
	taskID := "task-img-truncated"
	if err := writer.PersistNewTask(taskID, sessionID, "truncated image"); err != nil {
		t.Fatalf("PersistNewTask: %v", err)
	}

	raw := makeTestStepImage(t, 16, 16, true)
	steps := []agent.Step{{
		Observation: "shot",
		Images:      []llm.ContentBlock{{Type: "image", ImageB64: base64.StdEncoding.EncodeToString(raw), MediaType: "image/png"}},
	}}
	if err := writer.PersistStepResult(taskID, "step_1", "sum", "full", "", steps); err != nil {
		t.Fatalf("PersistStepResult: %v", err)
	}

	entries, err := os.ReadDir(imagesDir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("expected exactly one externalized file (err=%v, n=%d)", err, len(entries))
	}
	name := entries[0].Name()
	// Corrupt the store file in place: keep roughly half the bytes so the
	// on-disk size no longer matches the persisted reference.
	onDisk, err := os.ReadFile(filepath.Join(imagesDir, name))
	if err != nil {
		t.Fatalf("read externalized image: %v", err)
	}
	if err := os.WriteFile(filepath.Join(imagesDir, name), onDisk[:len(onDisk)/2], 0o644); err != nil {
		t.Fatalf("truncate image file: %v", err)
	}

	// Intercept the expected WARN at its source instead of letting it leak
	// into the test log: the size-mismatch Warn is part of the behavior.
	var logBuf bytes.Buffer
	reader := NewTaskStoreAdapter(store)
	reader.SetLogger(slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelWarn})))
	reader.SetImagesDir(func() string { return imagesDir })
	reader.SetImagesDirRoot(agentDir)

	state, err := reader.LoadTaskState(taskID)
	if err != nil {
		t.Fatalf("restore with a truncated image file must not fail: %v", err)
	}
	got := state.StepResults["step_1"]
	if len(got.Steps) != 1 || len(got.Steps[0].Images) != 0 {
		t.Fatalf("restored step = %+v, want no image blocks after corruption", got.Steps)
	}
	if !strings.Contains(got.Steps[0].Observation, "stored image file is corrupt") {
		t.Errorf("observation = %q, want the corrupt-file placeholder note", got.Steps[0].Observation)
	}
	if !strings.Contains(logBuf.String(), "size mismatch") {
		t.Errorf("expected WARN log not captured; log = %q", logBuf.String())
	}
}
