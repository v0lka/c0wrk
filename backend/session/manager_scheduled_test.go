package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/conductor"
)

// findEvent scans the buffered event channel for an event of the given
// type (the testManager channel is buffered, so the emitter never blocks).
func findEvent(t *testing.T, events chan Event, eventType string) (Event, bool) {
	t.Helper()
	for {
		select {
		case ev := <-events:
			if ev.Type == eventType {
				return ev, true
			}
		default:
			return Event{}, false
		}
	}
}

// TestCreateScheduledSession_NamedAndMarkedAtBirth pins the scheduler's
// session-creation seam: the task's name replaces the default at creation,
// the returned row carries the scheduled_task_id marker, and the standard
// rename notification corrects the session_created event's default name.
func TestCreateScheduledSession_NamedAndMarkedAtBirth(t *testing.T) {
	mgr, events, _ := testManager(t)

	info, err := mgr.CreateScheduledSession(testProjectID, runtimeTempDir(t), "Nightly report", "stask-1", true)
	if err != nil {
		t.Fatalf("CreateScheduledSession: %v", err)
	}
	if info.Name != "Nightly report" {
		t.Errorf("info.Name = %q, want the task name", info.Name)
	}
	if info.ScheduledTaskID != "stask-1" || !info.ScheduledTaskRecurring {
		t.Errorf("info.ScheduledTaskID = %q, want stask-1", info.ScheduledTaskID)
	}

	if rows := mgr.ListSessions(); len(rows) != 1 || rows[0].ScheduledTaskID != info.ScheduledTaskID || !rows[0].ScheduledTaskRecurring {
		t.Fatalf("in-memory marker: %+v", rows)
	}
	// The in-memory session carries the name.
	sess, ok := mgr.GetSession(info.ID)
	if !ok {
		t.Fatal("session not resident after creation")
	}
	sess.mu.Lock()
	name := sess.Name
	sess.mu.Unlock()
	if name != "Nightly report" {
		t.Errorf("in-memory Name = %q, want the task name", name)
	}

	// The rename notification corrects the session_created default name.
	if _, ok := findEvent(t, events, "session_created"); !ok {
		t.Error("session_created not emitted")
	}
	renamed, ok := findEvent(t, events, "session_renamed")
	if !ok {
		t.Fatal("session_renamed not emitted")
	}
	data, isData := renamed.Data.(SessionRenamedData)
	if !isData || data.NewName != "Nightly report" {
		t.Errorf("session_renamed payload = %+v, want NewName=Nightly report", renamed.Data)
	}

	// The caller's SaveSession persists the birth marker; the row reloads
	// with the marker (the insert-only stamp).
	store, cleanup := setupTestStore(t)
	t.Cleanup(cleanup)
	if err := store.SaveSession(context.Background(), *info); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	loaded, err := store.LoadSession(context.Background(), info.ID)
	if err != nil || loaded == nil {
		t.Fatalf("LoadSession: %v %v", loaded, err)
	}
	if loaded.ScheduledTaskID != "stask-1" || !loaded.ScheduledTaskRecurring {
		t.Errorf("loaded marker = %q, want stask-1", loaded.ScheduledTaskID)
	}
	if loaded.Name != "Nightly report" {
		t.Errorf("loaded name = %q, want the task name", loaded.Name)
	}
}

// TestCreateScheduledSession_EmptyNameKeepsDefault — an unnamed task still
// spawns a session; the default name stays and the marker still stamps.
func TestCreateScheduledSession_EmptyNameKeepsDefault(t *testing.T) {
	mgr, _, _ := testManager(t)

	info, err := mgr.CreateScheduledSession(testProjectID, runtimeTempDir(t), "", "stask-2", false)
	if err != nil {
		t.Fatalf("CreateScheduledSession: %v", err)
	}
	if info.Name == "" {
		t.Error("info.Name empty, want the default name")
	}
	if info.ScheduledTaskID != "stask-2" || info.ScheduledTaskRecurring {
		t.Errorf("info.ScheduledTaskID = %q, want stask-2", info.ScheduledTaskID)
	}
}

// TestSeedSessionPendingAttachments stages frozen documents and images: the
// docs carry their pre-converted markdown, the image seeds write their
// on-disk copies into the session's images directory, both land on the
// pending lists, and the concluding attachments:changed carries the full
// staged list.
func TestSeedSessionPendingAttachments(t *testing.T) {
	mgr, events, agentDir := testManager(t)

	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	docs := []conductor.Attachment{{
		ID: "doc-1", OriginalName: "spec.pdf", OriginalPath: "/gone/spec.pdf",
		Format: "pdf", SizeBytes: 10, MarkdownContent: "# Spec", AttachedAt: time.Now(),
	}}
	imgBytes := []byte("processed-image-bytes")
	images := []ImageSeed{{
		ID: "img-1", OriginalName: "shot.png", MediaType: "image/png",
		Base64Data:   base64.StdEncoding.EncodeToString(imgBytes),
		ThumbnailB64: "data:image/jpeg;base64,eA==", SizeBytes: int64(len(imgBytes)),
	}}

	if err := mgr.SeedSessionPendingAttachments(info.ID, docs, images); err != nil {
		t.Fatalf("SeedSessionPendingAttachments: %v", err)
	}

	// Metadata-only view: the doc chip plus the image chip with its path.
	infos, err := mgr.GetSessionAttachments(info.ID)
	if err != nil {
		t.Fatalf("GetSessionAttachments: %v", err)
	}
	if len(infos) != 2 {
		t.Fatalf("staged = %d, want 2", len(infos))
	}
	if infos[0].ID != "doc-1" || infos[0].IsImage {
		t.Errorf("doc chip = %+v", infos[0])
	}
	if infos[1].ID != "img-1" || !infos[1].IsImage || infos[1].MediaType != "image/png" {
		t.Errorf("image chip = %+v", infos[1])
	}

	// The image's on-disk copy lives in the session's images directory and
	// holds the frozen bytes.
	imgPath := filepath.Join(config.SessionImagesDir(agentDir, testProjectID, info.ID), "img-1.png")
	got, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatalf("read staged image file: %v", err)
	}
	if !bytes.Equal(got, imgBytes) {
		t.Errorf("staged image bytes = %q, want the frozen payload", got)
	}

	// The in-memory form carries the base64 data for the LLM content
	// blocks (the send-time snapshot).
	sess, ok := mgr.GetSession(info.ID)
	if !ok {
		t.Fatal("session not resident")
	}
	sess.mu.Lock()
	docsN, imagesN := len(sess.pendingAttachments), len(sess.pendingImageAttachments)
	b64 := ""
	if imagesN > 0 {
		b64 = sess.pendingImageAttachments[0].Base64Data
	}
	sess.mu.Unlock()
	if docsN != 1 || imagesN != 1 {
		t.Fatalf("pending lists = %d docs / %d images, want 1/1", docsN, imagesN)
	}
	if want := base64.StdEncoding.EncodeToString(imgBytes); b64 != want {
		t.Errorf("in-memory base64 = %q, want the frozen form", b64)
	}

	ev, ok := findEvent(t, events, "attachments:changed")
	if !ok {
		t.Fatal("attachments:changed not emitted")
	}
	data, isData := ev.Data.(AttachmentsChangedData)
	if !isData || len(data.Attachments) != 2 || len(data.Failed) != 0 {
		t.Errorf("attachments:changed payload = %+v, want the full staged list", ev.Data)
	}

	// Re-seeding the same IDs is idempotent (the held-ID dedupe).
	if err := mgr.SeedSessionPendingAttachments(info.ID, docs, images); err != nil {
		t.Fatalf("re-seed: %v", err)
	}
	infos, err = mgr.GetSessionAttachments(info.ID)
	if err != nil || len(infos) != 2 {
		t.Fatalf("after re-seed: infos=%v err=%v, want 2", infos, err)
	}
}

// TestSeedSessionPendingAttachments_SessionNotFound — seeding an unknown
// session fails closed.
func TestSeedSessionPendingAttachments_SessionNotFound(t *testing.T) {
	mgr, _, _ := testManager(t)
	if err := mgr.SeedSessionPendingAttachments("no-such-session", nil, nil); err == nil {
		t.Fatal("seeding an unknown session must fail")
	}
}

func TestSeedSessionPendingAttachments_RollbackPartialBatch(t *testing.T) {
	mgr, _, agentDir := testManager(t)
	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatal(err)
	}
	kept := ImageSeed{ID: "kept", MediaType: "image/png", Base64Data: base64.StdEncoding.EncodeToString([]byte("original"))}
	if err := mgr.SeedSessionPendingAttachments(info.ID, nil, []ImageSeed{kept}); err != nil {
		t.Fatal(err)
	}
	dir := config.SessionImagesDir(agentDir, testProjectID, info.ID)
	for _, id := range []string{"first", "second", "collision"} {
		good := ImageSeed{ID: id, MediaType: "image/png", Base64Data: base64.StdEncoding.EncodeToString([]byte("new"))}
		bad := ImageSeed{ID: "broken", MediaType: "image/png", Base64Data: "!!!"}
		if id == "collision" {
			bad = good
			bad.ID = "history"
			if err := os.Mkdir(filepath.Join(dir, "history.png"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
		if err := mgr.SeedSessionPendingAttachments(info.ID, nil, []ImageSeed{good, bad}); err == nil {
			t.Fatalf("%s: expected second image to fail", id)
		}
		if _, err := os.Stat(filepath.Join(dir, id+".png")); !os.IsNotExist(err) {
			t.Errorf("%s: unreferenced image remains: %v", id, err)
		}
		if got, err := os.ReadFile(filepath.Join(dir, "kept.png")); err != nil || string(got) != "original" {
			t.Fatalf("%s: prior file = %q, err=%v", id, got, err)
		}
		if chips, err := mgr.GetSessionAttachments(info.ID); err != nil || len(chips) != 1 || chips[0].ID != kept.ID {
			t.Fatalf("%s: prior attachments changed: %+v, err=%v", id, chips, err)
		}
	}
}

// TestSeedSessionPendingAttachments_BadImageFails — an undecodable image
// seed fails the seeding before anything is staged.
func TestSeedSessionPendingAttachments_BadImageFails(t *testing.T) {
	mgr, _, _ := testManager(t)
	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	bad := []ImageSeed{{
		ID: "img-bad", OriginalName: "broken.png", MediaType: "image/png",
		Base64Data: "!!!not base64!!!", SizeBytes: 1,
	}}
	if err := mgr.SeedSessionPendingAttachments(info.ID, nil, bad); err == nil {
		t.Fatal("an undecodable image seed must fail the seeding")
	}
	if mgr.HasPendingAttachments(info.ID) {
		t.Error("nothing must be staged after a failed seed")
	}
}

// stageFrozenOrigin stages one pending document and one pending image
// directly on the session — the test stand-in for the AttachFiles staging
// the freeze exports. The image carries the in-memory processed base64 every
// real staging producer sets.
func stageFrozenOrigin(t *testing.T, mgr *Manager, sessionID string, imgBytes []byte) {
	t.Helper()
	sess, ok := mgr.GetSession(sessionID)
	if !ok {
		t.Fatalf("session %s not resident", sessionID)
	}
	sess.mu.Lock()
	sess.pendingAttachments = append(sess.pendingAttachments, conductor.Attachment{
		ID: "o-doc", OriginalName: "notes.md", Format: "md",
		SizeBytes: 42, MarkdownContent: "# Notes", AttachedAt: time.Now(),
	})
	sess.pendingImageAttachments = append(sess.pendingImageAttachments, ImageAttachment{
		ID: "o-img", OriginalName: "shot.png", MediaType: "image/png",
		Base64Data:   base64.StdEncoding.EncodeToString(imgBytes),
		ThumbnailB64: "data:image/jpeg;base64,eA==",
		FilePath:     "/gone/shot.png", SizeBytes: int64(len(imgBytes)),
	})
	sess.mu.Unlock()
}

func TestFreezeScheduledTaskAttachments_OriginSnapshotAndDirCopy(t *testing.T) {
	mgr, _, agentDir := testManager(t)
	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	imgBytes := pngBytes(t)
	stageFrozenOrigin(t, mgr, info.ID, imgBytes)
	destDir := config.ProjectScheduledDir(agentDir, testProjectID, "stask-freeze-1")

	frozen, failures := mgr.FreezeScheduledTaskAttachments(t.Context(), FrozenAttachments{}, info.ID, nil)
	if len(failures) != 0 {
		t.Fatalf("failures = %+v, want none", failures)
	}
	if len(frozen.Docs) != 1 || frozen.Docs[0].ID != "o-doc" || frozen.Docs[0].MarkdownContent != "# Notes" {
		t.Fatalf("frozen docs = %+v, want the origin doc with its markdown", frozen.Docs)
	}
	if len(frozen.Images) != 1 {
		t.Fatalf("frozen images = %d, want 1", len(frozen.Images))
	}
	seed := frozen.Images[0]
	if seed.ID != "o-img" || seed.MediaType != "image/png" || seed.OriginalName != "shot.png" {
		t.Fatalf("frozen seed = %+v, want the origin image's identity", seed)
	}
	if seed.Base64Data != base64.StdEncoding.EncodeToString(imgBytes) {
		t.Error("frozen seed base64 must carry the processed bytes")
	}

	if _, err := os.Stat(destDir); !os.IsNotExist(err) {
		t.Fatalf("freeze touched task dir: %v", err)
	}
	mgr.ReconcileFrozenImageDir(frozen.Images, destDir)
	// The task-owned durable copy holds the frozen bytes.
	got, err := os.ReadFile(filepath.Join(destDir, "o-img.png"))
	if err != nil {
		t.Fatalf("read scheduled dir copy: %v", err)
	}
	if !bytes.Equal(got, imgBytes) {
		t.Errorf("scheduled dir copy = %q, want the frozen bytes", got)
	}

	// The export is read-only: the origin session keeps its pending list.
	if !mgr.HasPendingAttachments(info.ID) {
		t.Error("the origin session must keep its staged attachments after the freeze")
	}
}

// TestFreezeScheduledTaskAttachments_NewImageConverts pins the new-path
// half: an image path converts through the AttachFiles pipeline
// (processImage) into a seed whose bytes land in the scheduled dir —
// no session is involved or staged.
func TestFreezeScheduledTaskAttachments_NewImageConverts(t *testing.T) {
	mgr, _, agentDir := testManager(t)
	imgPath := filepath.Join(runtimeTempDir(t), "new-shot.png")
	if err := os.WriteFile(imgPath, pngBytes(t), 0o644); err != nil {
		t.Fatalf("write source image: %v", err)
	}
	destDir := config.ProjectScheduledDir(agentDir, testProjectID, "stask-freeze-2")

	frozen, failures := mgr.FreezeScheduledTaskAttachments(t.Context(), FrozenAttachments{}, "", []string{imgPath})
	if len(failures) != 0 {
		t.Fatalf("failures = %+v, want none", failures)
	}
	if len(frozen.Docs) != 0 || len(frozen.Images) != 1 {
		t.Fatalf("frozen = %d docs / %d images, want 0/1", len(frozen.Docs), len(frozen.Images))
	}
	seed := frozen.Images[0]
	if seed.MediaType != "image/png" || seed.Base64Data == "" || seed.ThumbnailB64 == "" {
		t.Fatalf("seed = %+v, want a processed png with thumbnail", seed)
	}
	decoded, err := base64.StdEncoding.DecodeString(seed.Base64Data)
	if err != nil {
		t.Fatalf("decode seed base64: %v", err)
	}
	if !bytes.Equal(decoded, pngBytes(t)) {
		t.Error("a within-limit png must freeze byte-identical (no re-encode)")
	}
	if _, err := os.Stat(destDir); !os.IsNotExist(err) {
		t.Fatalf("freeze touched task dir: %v", err)
	}
	mgr.ReconcileFrozenImageDir(frozen.Images, destDir)
	got, err := os.ReadFile(filepath.Join(destDir, seed.ID+".png"))
	if err != nil {
		t.Fatalf("read scheduled dir copy: %v", err)
	}
	if !bytes.Equal(got, decoded) {
		t.Errorf("scheduled dir copy = %d bytes, want the processed bytes (%d)", len(got), len(decoded))
	}
}

// TestFreezeScheduledTaskAttachments_NewPathFailures pins the per-file
// failure contract: an unsupported document format and a missing file both
// ride the failures list (partial success — nothing is staged, nothing
// fatal), with the AttachFiles message texts.
func TestFreezeScheduledTaskAttachments_NewPathFailures(t *testing.T) {
	mgr, _, _ := testManager(t)

	dir := runtimeTempDir(t)
	missing := filepath.Join(dir, "missing.png")
	// The OS supplies the missing-file message, which varies by platform and locale.
	_, readErr := os.ReadFile(missing)
	if !os.IsNotExist(readErr) {
		t.Fatalf("os.ReadFile(%q) error = %v, want file not found", missing, readErr)
	}

	frozen, failures := mgr.FreezeScheduledTaskAttachments(t.Context(), FrozenAttachments{}, "",
		[]string{filepath.Join(dir, "doc.xyz"), missing})
	if len(frozen.Docs) != 0 || len(frozen.Images) != 0 {
		t.Fatalf("frozen = %+v, want nothing from failed picks", frozen)
	}
	if len(failures) != 2 {
		t.Fatalf("failures = %d, want 2 (one per bad path)", len(failures))
	}
	if failures[0].Error != "unsupported file format" {
		t.Errorf("doc failure = %q, want the unsupported-format message", failures[0].Error)
	}
	if got, want := failures[1].Error, "read image: "+readErr.Error(); got != want {
		t.Errorf("FreezeScheduledTaskAttachments(%q) image error = %q, want %q", missing, got, want)
	}
}

func TestFreezeScheduledTaskAttachments_RetainedMergePostCommitSweep(t *testing.T) {
	mgr, _, agentDir := testManager(t)
	destDir := config.ProjectScheduledDir(agentDir, testProjectID, "stask-freeze-4")
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		t.Fatalf("seed destDir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(destDir, "orphan-junk.png"), []byte("junk"), 0o644); err != nil {
		t.Fatalf("seed orphan: %v", err)
	}

	retainedBytes := []byte("retained-image-bytes")
	retained := FrozenAttachments{
		Docs: []conductor.Attachment{{ID: "r-doc", OriginalName: "r.md", Format: "md", MarkdownContent: "# R"}},
		Images: []ImageSeed{{
			ID: "r-img", OriginalName: "r.png", MediaType: "image/png",
			Base64Data: base64.StdEncoding.EncodeToString(retainedBytes), SizeBytes: int64(len(retainedBytes)),
		}},
	}

	frozen, failures := mgr.FreezeScheduledTaskAttachments(t.Context(), retained, "", nil)
	if len(failures) != 0 {
		t.Fatalf("failures = %+v, want none", failures)
	}
	if len(frozen.Docs) != 1 || frozen.Docs[0].ID != "r-doc" || len(frozen.Images) != 1 || frozen.Images[0].ID != "r-img" {
		t.Fatalf("frozen = %+v, want the retained set verbatim", frozen)
	}

	entries, err := os.ReadDir(destDir)
	if err != nil || len(entries) != 1 || entries[0].Name() != "orphan-junk.png" {
		t.Fatalf("freeze changed existing directory: %v, %v", entries, err)
	}
	mgr.ReconcileFrozenImageDir(frozen.Images, destDir)
	got, err := os.ReadFile(filepath.Join(destDir, "r-img.png"))
	if err != nil {
		t.Fatalf("read retained dir copy: %v", err)
	}
	if !bytes.Equal(got, retainedBytes) {
		t.Errorf("retained dir copy = %q, want the frozen bytes", got)
	}

	entries, err = os.ReadDir(destDir)
	if err != nil {
		t.Fatalf("read destDir (post-commit): %v", err)
	}
	if len(entries) != 1 || entries[0].Name() != "r-img.png" {
		t.Fatalf("destDir after the reconcile = %v, want exactly the merged image set (orphan swept)", entries)
	}
}

// TestFreezeScheduledTaskAttachments_NonResidentOriginContributesNothing —
// the pending lists are memory-only; a non-resident origin session freezes
// nothing (and never errors), matching the memory-only read contract.
func TestFreezeScheduledTaskAttachments_NonResidentOriginContributesNothing(t *testing.T) {
	mgr, _, agentDir := testManager(t)
	destDir := config.ProjectScheduledDir(agentDir, testProjectID, "stask-freeze-5")

	frozen, failures := mgr.FreezeScheduledTaskAttachments(t.Context(), FrozenAttachments{}, "no-such-session", nil)
	if len(failures) != 0 || len(frozen.Docs) != 0 || len(frozen.Images) != 0 {
		t.Fatalf("frozen = %+v failures = %+v, want an empty freeze", frozen, failures)
	}
	if _, err := os.Stat(destDir); !os.IsNotExist(err) {
		t.Errorf("an empty freeze must not create the scheduled dir (stat err = %v)", err)
	}
}

// TestFreezeScheduledTaskAttachments_DedupesById pins the merge order:
// retained entries win over an origin snapshot's same-ID entries — a
// re-freeze of the same pending attachments is idempotent.
func TestFreezeScheduledTaskAttachments_DedupesById(t *testing.T) {
	mgr, _, _ := testManager(t)
	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	imgBytes := pngBytes(t)
	stageFrozenOrigin(t, mgr, info.ID, imgBytes)

	retained := FrozenAttachments{
		Docs:   []conductor.Attachment{{ID: "o-doc", OriginalName: "kept.md", Format: "md", MarkdownContent: "# Kept"}},
		Images: []ImageSeed{{ID: "o-img", OriginalName: "kept.png", MediaType: "image/png", Base64Data: base64.StdEncoding.EncodeToString(imgBytes)}},
	}
	frozen, _ := mgr.FreezeScheduledTaskAttachments(t.Context(), retained, info.ID, nil)
	if len(frozen.Docs) != 1 || frozen.Docs[0].MarkdownContent != "# Kept" {
		t.Fatalf("docs = %+v, want the retained doc to win the ID dedupe", frozen.Docs)
	}
	if len(frozen.Images) != 1 || frozen.Images[0].OriginalName != "kept.png" {
		t.Fatalf("images = %+v, want the retained image to win the ID dedupe", frozen.Images)
	}
}
