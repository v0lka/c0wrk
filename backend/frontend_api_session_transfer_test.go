package backend

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/review"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// transferHarness wires a FrontendAPI with real stores for the export/import
// RPC tests (the workDirsHarness shape; ADR-140 transfer surface).
type transferHarness struct {
	ctx       context.Context
	db        *sql.DB
	api       *FrontendAPI
	projectID string
	sessionID string
	secondID  string
	events    []string
}

func newTransferHarness(t *testing.T, experimental bool) *transferHarness {
	t.Helper()
	ctx := context.Background()
	db := openProjectSwitchTestDB(t)

	projStore, err := project.NewSQLiteProjectStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create project store: %v", err)
	}
	sessionStore, err := session.NewSQLiteSessionStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create session store: %v", err)
	}
	reviewStore, err := review.NewSQLiteReviewStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create review store: %v", err)
	}

	agentDir := t.TempDir()
	projectManager := project.NewManager(projStore, agentDir, nil)
	created, err := projectManager.CreateProject("Transfer Source", "")
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create source project: %v", err)
	}
	second, err := projectManager.CreateProject("Transfer Target", "")
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create target project: %v", err)
	}

	const sessionID = "transfer-session"
	if err := sessionStore.SaveSession(ctx, session.SessionInfo{
		ID:        sessionID,
		ProjectID: created.ID,
		Name:      "Transfer Session",
		CreatedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test session: %v", err)
	}
	if err := sessionStore.SaveMessage(ctx, session.ChatMessage{
		SessionID: sessionID, Role: "user", Content: "hello transfer",
		Metadata: []byte("{}"), CreatedAt: "2026-01-01T00:00:01Z",
	}); err != nil {
		_ = db.Close()
		t.Fatalf("failed to save test message: %v", err)
	}

	h := &transferHarness{
		ctx:       ctx,
		db:        db,
		projectID: created.ID,
		sessionID: sessionID,
		secondID:  second.ID,
	}
	h.api = &FrontendAPI{
		store:          sessionStore,
		projStore:      projStore,
		projectManager: projectManager,
		reviewStore:    reviewStore,
		agentDir:       agentDir,
		config: &config.Config{
			Experimental: config.ExperimentalConfig{Enabled: experimental},
		},
		appCtx: func() context.Context { return ctx },
		emitEvent: func(name string, _ ...any) {
			h.events = append(h.events, name)
		},
	}
	h.api.seedPublished.Store(true)
	t.Cleanup(func() { _ = db.Close() })
	return h
}

// seedImagesDir creates the session's images store with one real file.
func (h *transferHarness) seedImagesDir(t *testing.T) string {
	t.Helper()
	dir := config.SessionImagesDir(h.api.agentDir, h.projectID, h.sessionID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir images dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "tool-abc.png"), []byte("PNGDATA"), 0o644); err != nil {
		t.Fatalf("write test image: %v", err)
	}
	return dir
}

// seedDumpsDir creates the session's dumps store with one real file.
func (h *transferHarness) seedDumpsDir(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(config.SessionDir(h.api.agentDir, h.projectID, h.sessionID), "dumps")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir dumps dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "session_s_llm_dump.jsonl.zst"), []byte("ZSTDBODY"), 0o644); err != nil {
		t.Fatalf("write test dump: %v", err)
	}
	return dir
}

func TestSessionTransferRefusesWhenGateClosed(t *testing.T) {
	h := newTransferHarness(t, false)

	if _, err := h.api.InspectSessionArchive("whatever.zip"); err == nil {
		t.Fatal("inspect must refuse while the experimental gate is off")
	}
	if _, err := h.api.ImportSessionArchive("whatever.zip", h.projectID); err == nil {
		t.Fatal("import must refuse while the experimental gate is off")
	}
	// The newly-permitted No Project target is gated identically — the gate
	// fires before any project resolution (ADR-140 Decision 8).
	if _, err := h.api.ImportSessionArchive("whatever.zip", project.NoProjectID); err == nil {
		t.Fatal("import into No Project must refuse while the experimental gate is off")
	}
	if _, err := h.api.SessionExportFileName(h.sessionID); err == nil {
		t.Fatal("file-name lookup must refuse while the experimental gate is off")
	}
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{}, filepath.Join(t.TempDir(), "out.zip")); err == nil {
		t.Fatal("export must refuse while the experimental gate is off")
	}
	var want *string
	_ = want // no sentinel — the refusal text names the gate
}

func TestSessionExportToFileAndInspect(t *testing.T) {
	h := newTransferHarness(t, true)
	imagesDir := h.seedImagesDir(t)

	name, err := h.api.SessionExportFileName(h.sessionID)
	if err != nil {
		t.Fatalf("SessionExportFileName: %v", err)
	}
	if name != "Transfer Session" {
		t.Fatalf("default file name = %q, want the session name", name)
	}

	dest := filepath.Join(t.TempDir(), "session.zip")
	opts := sessionexport.Options{IncludeImages: true}
	if err := h.api.ExportSessionToFile(h.sessionID, opts, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("archive missing: %v", err)
	}
	if _, err := os.Stat(imagesDir); err != nil {
		t.Fatalf("images dir vanished: %v", err)
	}

	inspect, err := h.api.InspectSessionArchive(dest)
	if err != nil {
		t.Fatalf("InspectSessionArchive: %v", err)
	}
	if inspect.SourceProjectName != "Transfer Source" {
		t.Fatalf("source project = %q, want Transfer Source", inspect.SourceProjectName)
	}
	if inspect.SessionName != "Transfer Session" || inspect.SchemaVersion != sessionexport.SchemaVersion {
		t.Fatalf("inspect mismatch: %+v", inspect)
	}
	if inspect.Counts["messages"] != 1 {
		t.Fatalf("message count = %d, want 1", inspect.Counts["messages"])
	}
	if !inspect.Options.IncludeImages {
		t.Fatalf("manifest options not carried: %+v", inspect.Options)
	}
}

func TestImportSessionArchiveEndToEnd(t *testing.T) {
	h := newTransferHarness(t, true)
	h.seedImagesDir(t)

	dest := filepath.Join(t.TempDir(), "session.zip")
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{IncludeImages: true}, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}

	result, err := h.api.ImportSessionArchive(dest, h.secondID)
	if err != nil {
		t.Fatalf("ImportSessionArchive: %v", err)
	}
	if result.SessionID == h.sessionID || result.SessionID == "" {
		t.Fatalf("import must mint a fresh session id, got %q", result.SessionID)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("unexpected import warnings: %v", result.Warnings)
	}

	// The imported session lists under the target project.
	sessions, err := h.api.store.ListSessionsByProject(h.ctx, h.secondID)
	if err != nil {
		t.Fatalf("ListSessionsByProject: %v", err)
	}
	found := false
	for _, s := range sessions {
		if s.ID == result.SessionID {
			found = true
			if s.ProjectID != h.secondID {
				t.Fatalf("imported session points at %q, want %q", s.ProjectID, h.secondID)
			}
		}
	}
	if !found {
		t.Fatalf("imported session %q missing from the target project", result.SessionID)
	}

	// Images restored into the new session's store.
	restored := config.SessionImagesDir(h.api.agentDir, h.secondID, result.SessionID)
	data, err := os.ReadFile(filepath.Join(restored, "tool-abc.png"))
	if err != nil {
		t.Fatalf("restored image missing: %v", err)
	}
	if string(data) != "PNGDATA" {
		t.Fatalf("restored image body mismatch: %q", data)
	}

	// The sessions-changed event fired so open UIs refresh.
	if len(h.events) == 0 {
		t.Fatal("sessions-changed event not emitted")
	}
}

func TestImportSessionArchiveIntoNoProject(t *testing.T) {
	h := newTransferHarness(t, true)
	h.seedImagesDir(t)
	h.seedDumpsDir(t)

	dest := filepath.Join(t.TempDir(), "session.zip")
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{IncludeImages: true, IncludeDumps: true}, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}

	if _, err := h.api.projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("EnsureNoProject: %v", err)
	}
	result, err := h.api.ImportSessionArchive(dest, project.NoProjectID)
	if err != nil {
		t.Fatalf("ImportSessionArchive into No Project: %v", err)
	}
	if result.SessionID == "" || result.SessionID == h.sessionID {
		t.Fatalf("import must mint a fresh session id, got %q", result.SessionID)
	}
	if len(result.Warnings) != 0 {
		t.Fatalf("unexpected import warnings: %v", result.Warnings)
	}

	// The CHAT session's isolated workspace exists right after the import:
	// the store-direct import bypasses Manager.CreateSession's eager
	// creation, so the RPC had to make it itself.
	workspace := config.NoProjectSessionWorkspace(h.api.agentDir, result.SessionID)
	if info, err := os.Stat(workspace); err != nil || !info.IsDir() {
		t.Fatalf("imported session workspace missing: %v", err)
	}

	// Images restored into projects/__no_project__/<newID>/images.
	restoredImages := config.SessionImagesDir(h.api.agentDir, project.NoProjectID, result.SessionID)
	data, err := os.ReadFile(filepath.Join(restoredImages, "tool-abc.png"))
	if err != nil {
		t.Fatalf("restored image missing: %v", err)
	}
	if string(data) != "PNGDATA" {
		t.Fatalf("restored image body mismatch: %q", data)
	}

	// Dumps restored into projects/__no_project__/<newID>/dumps.
	restoredDumps := filepath.Join(config.SessionDir(h.api.agentDir, project.NoProjectID, result.SessionID), "dumps")
	data, err = os.ReadFile(filepath.Join(restoredDumps, "session_s_llm_dump.jsonl.zst"))
	if err != nil {
		t.Fatalf("restored dump missing: %v", err)
	}
	if string(data) != "ZSTDBODY" {
		t.Fatalf("restored dump body mismatch: %q", data)
	}

	// The imported session lists under No Project.
	sessions, err := h.api.store.ListSessionsByProject(h.ctx, project.NoProjectID)
	if err != nil {
		t.Fatalf("ListSessionsByProject: %v", err)
	}
	found := false
	for _, s := range sessions {
		if s.ID == result.SessionID {
			found = true
			if s.ProjectID != project.NoProjectID {
				t.Fatalf("imported session points at %q, want No Project", s.ProjectID)
			}
		}
	}
	if !found {
		t.Fatalf("imported session %q missing from No Project", result.SessionID)
	}

	if len(h.events) == 0 {
		t.Fatal("sessions-changed event not emitted")
	}
}

func TestSessionExportChatSourceImages(t *testing.T) {
	h := newTransferHarness(t, true)

	// A CHAT source session whose images live in the No Project on-disk
	// store (projects/__no_project__/<id>/images).
	if _, err := h.api.projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("EnsureNoProject: %v", err)
	}
	const chatID = "chat-source-session"
	if err := h.api.store.SaveSession(h.ctx, session.SessionInfo{
		ID:        chatID,
		ProjectID: project.NoProjectID,
		Name:      "Chat Source",
		CreatedAt: "2026-01-02T00:00:00Z",
	}); err != nil {
		t.Fatalf("failed to create CHAT session: %v", err)
	}
	if err := h.api.store.SaveMessage(h.ctx, session.ChatMessage{
		SessionID: chatID, Role: "user", Content: "hello chat",
		Metadata: []byte("{}"), CreatedAt: "2026-01-02T00:00:01Z",
	}); err != nil {
		t.Fatalf("failed to save CHAT message: %v", err)
	}
	chatImages := config.SessionImagesDir(h.api.agentDir, project.NoProjectID, chatID)
	if err := os.MkdirAll(chatImages, 0o755); err != nil {
		t.Fatalf("mkdir chat images dir: %v", err)
	}
	if err := os.WriteFile(filepath.Join(chatImages, "chat-tool.png"), []byte("CHATPNG"), 0o644); err != nil {
		t.Fatalf("write chat image: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "chat.zip")
	if err := h.api.ExportSessionToFile(chatID, sessionexport.Options{IncludeImages: true}, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}

	// The export collected the CHAT session's images from
	// projects/__no_project__/<id>/images: importing the archive into a
	// real project restores their bytes.
	result, err := h.api.ImportSessionArchive(dest, h.secondID)
	if err != nil {
		t.Fatalf("ImportSessionArchive: %v", err)
	}
	restored := config.SessionImagesDir(h.api.agentDir, h.secondID, result.SessionID)
	data, err := os.ReadFile(filepath.Join(restored, "chat-tool.png"))
	if err != nil {
		t.Fatalf("restored chat image missing: %v", err)
	}
	if string(data) != "CHATPNG" {
		t.Fatalf("restored chat image body mismatch: %q", data)
	}
}

func TestImportSessionArchiveRejectsUnknownProject(t *testing.T) {
	h := newTransferHarness(t, true)
	dest := filepath.Join(t.TempDir(), "session.zip")
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{}, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}
	_, err := h.api.ImportSessionArchive(dest, "no-such-project")
	if err == nil {
		t.Fatal("expected unknown-project refusal")
	}
	if !strings.Contains(err.Error(), "target project") {
		t.Fatalf("error should name the target project: %v", err)
	}
}

func TestSessionArchiveNotAZip(t *testing.T) {
	h := newTransferHarness(t, true)
	bad := filepath.Join(t.TempDir(), "bad.zip")
	if err := os.WriteFile(bad, []byte("definitely not a zip"), 0o644); err != nil {
		t.Fatalf("write bad archive: %v", err)
	}
	if _, err := h.api.InspectSessionArchive(bad); err == nil {
		t.Fatal("expected malformed-archive refusal")
	}
	if _, err := h.api.InspectSessionArchive(filepath.Join(t.TempDir(), "missing.zip")); err == nil {
		t.Fatal("expected missing-archive refusal")
	}
}

func TestSessionExportSanitizesFileName(t *testing.T) {
	h := newTransferHarness(t, true)
	// A name with path-hostile characters maps to dashes; the result must be
	// filesystem-safe. Rename through the store directly (the manager-backed
	// RPC needs an initialized session manager the harness does not carry).
	if err := h.api.store.RenameSession(h.ctx, h.sessionID, `weird/name:"x"`); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	name, err := h.api.SessionExportFileName(h.sessionID)
	if err != nil {
		t.Fatalf("SessionExportFileName: %v", err)
	}
	if strings.ContainsAny(name, `/\:"`) || strings.Contains(name, "  ") {
		t.Fatalf("file name not sanitized: %q", name)
	}

	// A long non-ASCII name truncates on rune boundaries (byte cutting
	// would end the suggestion mid-rune).
	long := strings.Repeat("й", 100)
	if err := h.api.store.RenameSession(h.ctx, h.sessionID, long); err != nil {
		t.Fatalf("RenameSession: %v", err)
	}
	name, err = h.api.SessionExportFileName(h.sessionID)
	if err != nil {
		t.Fatalf("SessionExportFileName: %v", err)
	}
	if got := []rune(name); len(got) != 80 {
		t.Fatalf("long name truncated to %d runes, want 80", len(got))
	}
	if !utf8.ValidString(name) {
		t.Fatalf("truncated name is not valid UTF-8: %q", name)
	}
}
