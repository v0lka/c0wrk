package backend

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/review"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/backend/sessionexport"
	"github.com/v0lka/c0wrk/core"
)

// transferHarness wires a FrontendAPI with real stores for the export/import
// RPC tests (the workDirsHarness shape; ADR-143 transfer surface).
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

// seedSubtreeDir creates a subtree under the source session's on-disk store
// with one real file; name is one of the sessionexport subtree constants.
func (h *transferHarness) seedSubtreeDir(t *testing.T, name string) string {
	t.Helper()
	var dir string
	switch name {
	case sessionexport.TempDirName:
		dir = config.SessionTempDir(h.api.agentDir, h.projectID, h.sessionID)
	case sessionexport.PlansDirName:
		dir = config.SessionPlansDir(h.api.agentDir, h.projectID, h.sessionID)
	case sessionexport.LogsDirName:
		dir = config.SessionLogsDir(h.api.agentDir, h.projectID, h.sessionID)
	default:
		t.Fatalf("unsupported subtree %q", name)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("mkdir %s dir: %v", name, err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+"-file.bin"), []byte(name+"-payload"), 0o644); err != nil {
		t.Fatalf("write test %s file: %v", name, err)
	}
	return dir
}

// seedOptionalTables writes one terminal command, one bookmark and one prompt
// suggestion into the source session.
func (h *transferHarness) seedOptionalTables(t *testing.T) {
	t.Helper()
	if err := h.api.store.SaveTerminalCommand(h.ctx, h.sessionID, "go test ./backend"); err != nil {
		t.Fatalf("SaveTerminalCommand: %v", err)
	}
	if _, err := h.api.store.SaveBookmark(h.ctx, session.SessionBookmark{
		SessionID: h.sessionID, EventKey: "history-1", Title: "kept",
	}); err != nil {
		t.Fatalf("SaveBookmark: %v", err)
	}
	if _, err := h.api.store.SavePromptSuggestions(h.ctx, []core.PromptSuggestion{{
		SessionID: h.sessionID, Kind: core.SuggestionKindNextTask, Text: "follow up",
	}}); err != nil {
		t.Fatalf("SavePromptSuggestions: %v", err)
	}
}

func TestSessionTransferRefusesWhenGateClosed(t *testing.T) {
	h := newTransferHarness(t, false)

	// Every refusal must be the gate's own, not an incidental lookup
	// failure — assert the message names the experimental gate (ADR-143
	// Decision 8), the way the unknown-project test names its refusal.
	if _, err := h.api.InspectSessionArchive("whatever.zip"); err == nil {
		t.Fatal("inspect must refuse while the experimental gate is off")
	} else if !strings.Contains(err.Error(), "experimental") {
		t.Fatalf("inspect refusal should name the experimental gate: %v", err)
	}
	if _, err := h.api.ImportSessionArchive("whatever.zip", h.projectID, sessionexport.Options{}); err == nil {
		t.Fatal("import must refuse while the experimental gate is off")
	} else if !strings.Contains(err.Error(), "experimental") {
		t.Fatalf("import refusal should name the experimental gate: %v", err)
	}
	// The newly-permitted No Project target is gated identically — the gate
	// fires before any project resolution (ADR-143 Decision 8).
	if _, err := h.api.ImportSessionArchive("whatever.zip", project.NoProjectID, sessionexport.Options{}); err == nil {
		t.Fatal("import into No Project must refuse while the experimental gate is off")
	} else if !strings.Contains(err.Error(), "experimental") {
		t.Fatalf("No Project import refusal should name the experimental gate: %v", err)
	}
	if _, err := h.api.SessionExportFileName(h.sessionID); err == nil {
		t.Fatal("file-name lookup must refuse while the experimental gate is off")
	}
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{}, filepath.Join(t.TempDir(), "out.zip")); err == nil {
		t.Fatal("export must refuse while the experimental gate is off")
	}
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

	result, err := h.api.ImportSessionArchive(dest, h.secondID, sessionexport.Options{IncludeImages: true})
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
	if !slices.Contains(h.events, EventSessionsChanged) {
		t.Fatalf("sessions-changed event not emitted, got %v", h.events)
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
	result, err := h.api.ImportSessionArchive(dest, project.NoProjectID, sessionexport.Options{IncludeImages: true, IncludeDumps: true})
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

	if !slices.Contains(h.events, EventSessionsChanged) {
		t.Fatalf("sessions-changed event not emitted, got %v", h.events)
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
	result, err := h.api.ImportSessionArchive(dest, h.secondID, sessionexport.Options{IncludeImages: true})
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
	_, err := h.api.ImportSessionArchive(dest, "no-such-project", sessionexport.Options{})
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

// TestSessionExportFileNameAvoidsReservedDeviceNames pins the Windows
// reserved-name guard: a session whose pre-extension component names a
// Win32 device (CON, PRN, AUX, NUL, COM0-9, LPT0-9 — case-insensitively)
// gets the "session-" prefix, because some Win32 file APIs refuse to create
// "CON.zip" outright and the suggestion must be creatable everywhere. A
// name that merely contains a reserved word is left alone.
func TestSessionExportFileNameAvoidsReservedDeviceNames(t *testing.T) {
	h := newTransferHarness(t, true)

	for _, tc := range []struct {
		session string
		want    string
	}{
		{"CON", "session-CON"},
		{"con", "session-con"},
		{"Com1", "session-Com1"},
		{"lpt7", "session-lpt7"},
		{"COM0", "session-COM0"},
		{"NUL", "session-NUL"},
		{"aux.png", "session-aux.png"},
		{"CON.zip", "session-CON.zip"},
		{"CONSOLE", "CONSOLE"},
		{"my CON", "my CON"},
		{"COM10", "COM10"},
		{"", "session"},
	} {
		t.Run(tc.session, func(t *testing.T) {
			if err := h.api.store.RenameSession(h.ctx, h.sessionID, tc.session); err != nil {
				t.Fatalf("RenameSession: %v", err)
			}
			name, err := h.api.SessionExportFileName(h.sessionID)
			if err != nil {
				t.Fatalf("SessionExportFileName: %v", err)
			}
			if name != tc.want {
				t.Fatalf("suggested name = %q, want %q", name, tc.want)
			}
		})
	}
}

// TestImportSessionArchiveSelectionFiltersTables verifies the store-level
// effect of the import selection: unchecked optional tables land zero rows
// while checked ones transfer, and the fork-parity core is never filterable
// (it has no selection flag at all).
func TestImportSessionArchiveSelectionFiltersTables(t *testing.T) {
	h := newTransferHarness(t, true)
	h.seedOptionalTables(t)

	dest := filepath.Join(t.TempDir(), "session.zip")
	opts := sessionexport.Options{
		IncludeTerminal:    true,
		IncludeBookmarks:   true,
		IncludeSuggestions: true,
	}
	if err := h.api.ExportSessionToFile(h.sessionID, opts, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}
	inspect, err := h.api.InspectSessionArchive(dest)
	if err != nil {
		t.Fatalf("InspectSessionArchive: %v", err)
	}
	if inspect.Counts["terminal"] != 1 || inspect.Counts["bookmarks"] != 1 || inspect.Counts["suggestions"] != 1 {
		t.Fatalf("archive must carry one row per optional table: %+v", inspect.Counts)
	}

	// Everything unchecked: the optional tables are absent from the imported
	// session at the store level, while the core (messages) still imports.
	result, err := h.api.ImportSessionArchive(dest, h.secondID, sessionexport.Options{})
	if err != nil {
		t.Fatalf("ImportSessionArchive (nothing optional): %v", err)
	}
	ctx := h.ctx
	terminal, err := h.api.store.LoadTerminalCommands(ctx, result.SessionID, 100)
	if err != nil {
		t.Fatalf("LoadTerminalCommands: %v", err)
	}
	if len(terminal) != 0 {
		t.Fatalf("unchecked terminal table imported %d rows, want 0", len(terminal))
	}
	bookmarks, err := h.api.store.ListBookmarks(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("ListBookmarks: %v", err)
	}
	if len(bookmarks) != 0 {
		t.Fatalf("unchecked bookmarks table imported %d rows, want 0", len(bookmarks))
	}
	suggestions, err := h.api.store.ListPromptSuggestions(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("ListPromptSuggestions: %v", err)
	}
	if len(suggestions) != 0 {
		t.Fatalf("unchecked suggestions table imported %d rows, want 0", len(suggestions))
	}
	messages, err := h.api.store.LoadMessages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("LoadMessages (core must always import): %v", err)
	}
	if len(messages) != 1 {
		t.Fatalf("core messages = %d, want 1 (core is never filterable)", len(messages))
	}

	// Everything checked: all three optional tables transfer.
	result, err = h.api.ImportSessionArchive(dest, h.secondID, opts)
	if err != nil {
		t.Fatalf("ImportSessionArchive (all optional): %v", err)
	}
	terminal, err = h.api.store.LoadTerminalCommands(ctx, result.SessionID, 100)
	if err != nil {
		t.Fatalf("LoadTerminalCommands: %v", err)
	}
	if len(terminal) != 1 || terminal[0].Command != "go test ./backend" {
		t.Fatalf("checked terminal rows = %+v, want the seeded command", terminal)
	}
	bookmarks, err = h.api.store.ListBookmarks(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("ListBookmarks: %v", err)
	}
	if len(bookmarks) != 1 || bookmarks[0].Title != "kept" {
		t.Fatalf("checked bookmark rows = %+v, want the seeded bookmark", bookmarks)
	}
	suggestions, err = h.api.store.ListPromptSuggestions(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("ListPromptSuggestions: %v", err)
	}
	if len(suggestions) != 1 || suggestions[0].Text != "follow up" {
		t.Fatalf("checked suggestion rows = %+v, want the seeded suggestion", suggestions)
	}
}

// TestImportSessionArchiveSelectionSkipsSubtrees verifies that an unchecked
// mirrored subtree is never restored to disk, while a checked one is.
func TestImportSessionArchiveSelectionSkipsSubtrees(t *testing.T) {
	h := newTransferHarness(t, true)
	h.seedImagesDir(t)
	for _, name := range []string{sessionexport.TempDirName, sessionexport.PlansDirName, sessionexport.LogsDirName} {
		h.seedSubtreeDir(t, name)
	}

	dest := filepath.Join(t.TempDir(), "session.zip")
	opts := sessionexport.Options{
		IncludeImages: true,
		IncludeTemp:   true,
		IncludePlans:  true,
		IncludeLogs:   true,
	}
	if err := h.api.ExportSessionToFile(h.sessionID, opts, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}

	// Only images selected: temp/plans/logs entries must not materialize.
	result, err := h.api.ImportSessionArchive(dest, h.secondID, sessionexport.Options{IncludeImages: true})
	if err != nil {
		t.Fatalf("ImportSessionArchive: %v", err)
	}
	if data, err := os.ReadFile(filepath.Join(config.SessionImagesDir(h.api.agentDir, h.secondID, result.SessionID), "tool-abc.png")); err != nil || string(data) != "PNGDATA" {
		t.Fatalf("checked images subtree must restore: %v (%q)", err, data)
	}
	sessionDir := config.SessionDir(h.api.agentDir, h.secondID, result.SessionID)
	for _, name := range []string{sessionexport.TempDirName, sessionexport.PlansDirName, sessionexport.LogsDirName} {
		skipped := filepath.Join(sessionDir, name, name+"-file.bin")
		if _, err := os.Stat(skipped); !os.IsNotExist(err) {
			t.Fatalf("unchecked %s subtree must not restore (%s exists: %v)", name, skipped, err)
		}
	}

	// Everything selected: all four subtrees restore.
	result, err = h.api.ImportSessionArchive(dest, h.secondID, opts)
	if err != nil {
		t.Fatalf("ImportSessionArchive (all selected): %v", err)
	}
	sessionDir = config.SessionDir(h.api.agentDir, h.secondID, result.SessionID)
	for _, name := range []string{sessionexport.TempDirName, sessionexport.PlansDirName, sessionexport.LogsDirName} {
		restored := filepath.Join(sessionDir, name, name+"-file.bin")
		data, err := os.ReadFile(restored)
		if err != nil || string(data) != name+"-payload" {
			t.Fatalf("checked %s subtree must restore byte-identically: %v (%q)", name, err, data)
		}
	}
}

// TestImportSessionArchiveWorkspaceSelection verifies the workspace special
// case: a workspace/ subtree restores only into a No Project (CHAT) target —
// into the fresh session's isolated workspace — while a CODE target warns
// and skips without failing the import.
func TestImportSessionArchiveWorkspaceSelection(t *testing.T) {
	h := newTransferHarness(t, true)
	if _, err := h.api.projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("EnsureNoProject: %v", err)
	}
	// A CHAT source session whose isolated workspace carries one file.
	const chatID = "chat-workspace-source"
	if err := h.api.store.SaveSession(h.ctx, session.SessionInfo{
		ID:        chatID,
		ProjectID: project.NoProjectID,
		Name:      "Chat Workspace Source",
		CreatedAt: "2026-01-03T00:00:00Z",
	}); err != nil {
		t.Fatalf("failed to create CHAT session: %v", err)
	}
	if err := h.api.store.SaveMessage(h.ctx, session.ChatMessage{
		SessionID: chatID, Role: "user", Content: "workspace hello",
		Metadata: []byte("{}"), CreatedAt: "2026-01-03T00:00:01Z",
	}); err != nil {
		t.Fatalf("failed to save CHAT message: %v", err)
	}
	srcWorkspace := config.NoProjectSessionWorkspace(h.api.agentDir, chatID)
	if err := os.MkdirAll(filepath.Join(srcWorkspace, "notes"), 0o755); err != nil {
		t.Fatalf("mkdir source workspace: %v", err)
	}
	if err := os.WriteFile(filepath.Join(srcWorkspace, "notes", "idea.md"), []byte("IDEA"), 0o644); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}

	dest := filepath.Join(t.TempDir(), "chat-workspace.zip")
	if err := h.api.ExportSessionToFile(chatID, sessionexport.Options{IncludeWorkspace: true}, dest); err != nil {
		t.Fatalf("ExportSessionToFile: %v", err)
	}

	// CODE target: the workspace selection is skipped with a warning and the
	// archive's workspace entries never materialize in the project tree.
	result, err := h.api.ImportSessionArchive(dest, h.secondID, sessionexport.Options{IncludeWorkspace: true})
	if err != nil {
		t.Fatalf("ImportSessionArchive into CODE with workspace: %v", err)
	}
	found := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "workspace entries skipped: project sessions have no isolated workspace") {
			found = true
		}
	}
	if !found {
		t.Fatalf("CODE import must warn about skipped workspace entries, got %v", result.Warnings)
	}
	sessionDir := config.SessionDir(h.api.agentDir, h.secondID, result.SessionID)
	_ = filepath.WalkDir(sessionDir, func(p string, _ fs.DirEntry, _ error) error {
		if strings.HasSuffix(p, "idea.md") {
			t.Fatalf("workspace entry materialized inside the CODE project tree: %s", p)
		}
		return nil
	})

	// CHAT target with the workspace selected: the entries land in the fresh
	// session's isolated workspace, which the eager creation left intact.
	result, err = h.api.ImportSessionArchive(dest, project.NoProjectID, sessionexport.Options{IncludeWorkspace: true})
	if err != nil {
		t.Fatalf("ImportSessionArchive into No Project with workspace: %v", err)
	}
	for _, w := range result.Warnings {
		if strings.Contains(w, "workspace entries skipped") {
			t.Fatalf("CHAT import must not skip workspace entries, got %v", result.Warnings)
		}
	}
	chatWorkspace := config.NoProjectSessionWorkspace(h.api.agentDir, result.SessionID)
	if info, err := os.Stat(chatWorkspace); err != nil || !info.IsDir() {
		t.Fatalf("imported CHAT workspace missing: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(chatWorkspace, "notes", "idea.md"))
	if err != nil || string(data) != "IDEA" {
		t.Fatalf("workspace entry must restore into the fresh CHAT workspace: %v (%q)", err, data)
	}

	// CHAT target with the workspace unchecked: no entries restore, but the
	// session's own isolated workspace is still created eagerly.
	result, err = h.api.ImportSessionArchive(dest, project.NoProjectID, sessionexport.Options{})
	if err != nil {
		t.Fatalf("ImportSessionArchive into No Project without workspace: %v", err)
	}
	chatWorkspace = config.NoProjectSessionWorkspace(h.api.agentDir, result.SessionID)
	if info, err := os.Stat(chatWorkspace); err != nil || !info.IsDir() {
		t.Fatalf("unchecked workspace must still create the session workspace: %v", err)
	}
	if _, err := os.Stat(filepath.Join(chatWorkspace, "notes", "idea.md")); !os.IsNotExist(err) {
		t.Fatalf("unchecked workspace entries must not restore: %v", err)
	}
}

// TestSessionTransferGateErrorContract pins the shared refusal shape: every
// gated entry returns the SAME errors.Is-comparable error (the desktop
// dialog methods return it verbatim after their pure SessionTransferAllowed
// check), and the pure predicate agrees with the RPC gate on both sides of
// the switch — fail-closed on a nil config too.
func TestSessionTransferGateErrorContract(t *testing.T) {
	closed := newTransferHarness(t, false)
	if _, err := closed.api.InspectSessionArchive("whatever.zip"); !errors.Is(err, ErrSessionTransferDisabled) {
		t.Fatalf("gate refusal is not ErrSessionTransferDisabled: %v", err)
	}
	if SessionTransferAllowed(closed.api.config) {
		t.Fatal("SessionTransferAllowed must be false behind a closed gate")
	}
	if SessionTransferAllowed(nil) {
		t.Fatal("SessionTransferAllowed must fail closed on a nil config")
	}
	if err := closed.api.sessionTransferGate(); !errors.Is(err, ErrSessionTransferDisabled) {
		t.Fatalf("sessionTransferGate behind a closed gate: %v", err)
	}

	open := newTransferHarness(t, true)
	if !SessionTransferAllowed(open.api.config) {
		t.Fatal("SessionTransferAllowed must be true behind an open gate")
	}
	if err := open.api.sessionTransferGate(); err != nil {
		t.Fatalf("sessionTransferGate behind an open gate: %v", err)
	}
}

// TestSessionTransferRefusesEmptyPaths pins the path guards the transfer RPCs
// own before any file work: a blank path is a refusal naming the missing
// path, not an os.Open error surface.
func TestSessionTransferRefusesEmptyPaths(t *testing.T) {
	h := newTransferHarness(t, true)

	if _, err := h.api.InspectSessionArchive(""); err == nil || !strings.Contains(err.Error(), "archive path is required") {
		t.Fatalf("empty inspect path: %v", err)
	}
	if _, err := h.api.InspectSessionArchive("   "); err == nil || !strings.Contains(err.Error(), "archive path is required") {
		t.Fatalf("blank inspect path: %v", err)
	}
	if _, err := h.api.ImportSessionArchive("", h.projectID, sessionexport.Options{}); err == nil || !strings.Contains(err.Error(), "archive path is required") {
		t.Fatalf("empty import path: %v", err)
	}
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{}, ""); err == nil || !strings.Contains(err.Error(), "destination path is required") {
		t.Fatalf("empty destination path: %v", err)
	}
	if err := h.api.ExportSessionToFile(h.sessionID, sessionexport.Options{}, "   "); err == nil || !strings.Contains(err.Error(), "destination path is required") {
		t.Fatalf("blank destination path: %v", err)
	}
}

// TestSessionTransferRefusesNonRegularArchive pins the stat guard: a
// directory (any non-regular file) at the archive path refuses both
// inspect and import before OpenArchive reads a byte.
func TestSessionTransferRefusesNonRegularArchive(t *testing.T) {
	h := newTransferHarness(t, true)
	dir := t.TempDir()

	if _, err := h.api.InspectSessionArchive(dir); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("inspect a directory: %v", err)
	}
	if _, err := h.api.ImportSessionArchive(dir, h.projectID, sessionexport.Options{}); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("import a directory: %v", err)
	}
}

// TestSessionExportFileNameTruncatesByRunesKeepingPrefix pins the cap order:
// a >80-rune name that already carries the reserved "session-" prefix is cut
// BY RUNES (no torn multi-byte tail) and the prefix survives the cut — the
// suggestion stays in the same fallback family the device-name case relies
// on even at the cap.
func TestSessionExportFileNameTruncatesByRunesKeepingPrefix(t *testing.T) {
	h := newTransferHarness(t, true)
	ctx := context.Background()

	long := "session-" + strings.Repeat("а", 90) // Cyrillic а: 2 bytes per rune
	if err := h.api.store.SaveSession(ctx, session.SessionInfo{
		ID: "long-name", ProjectID: h.projectID, Name: long,
		CreatedAt: "2026-01-01T00:00:00Z",
	}); err != nil {
		t.Fatalf("save long-named session: %v", err)
	}
	name, err := h.api.SessionExportFileName("long-name")
	if err != nil {
		t.Fatalf("SessionExportFileName: %v", err)
	}
	if runes := []rune(name); len(runes) != 80 {
		t.Fatalf("name length = %d runes, want 80", len(runes))
	}
	if !strings.HasPrefix(name, "session-") {
		t.Fatalf("truncation dropped the reserved prefix: %q", name)
	}
	if !utf8.ValidString(name) {
		t.Fatalf("truncated name is not valid UTF-8: %q", name)
	}

	// Same cap without the prefix: still a clean rune cut.
	cyrillic := strings.Repeat("б", 90)
	if err := h.api.store.SaveSession(ctx, session.SessionInfo{
		ID: "cyrillic-name", ProjectID: h.projectID, Name: cyrillic,
		CreatedAt: "2026-01-01T00:00:01Z",
	}); err != nil {
		t.Fatalf("save cyrillic-named session: %v", err)
	}
	name, err = h.api.SessionExportFileName("cyrillic-name")
	if err != nil {
		t.Fatalf("SessionExportFileName (cyrillic): %v", err)
	}
	if runes := []rune(name); len(runes) != 80 || !utf8.ValidString(name) {
		t.Fatalf("cyrillic cut = %d runes, valid=%v, want 80/true", len(runes), utf8.ValidString(name))
	}
	if strings.HasPrefix(name, "session-") {
		t.Fatalf("non-reserved name must not gain the prefix: %q", name)
	}
}
