package project

import (
	"context"
	"database/sql"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	_ "modernc.org/sqlite"
)

// openTestDB opens an in-memory SQLite database with required pragmas.
func openTestDB(t *testing.T) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA journal_mode=WAL"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable WAL: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable foreign keys: %v", err)
	}
	return db
}

func setupTestStore(t *testing.T) (store *SQLiteProjectStore, db *sql.DB, cleanup func()) {
	t.Helper()
	db = openTestDB(t)

	var err error
	store, err = NewSQLiteProjectStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create project store: %v", err)
	}

	cleanup = func() {
		_ = db.Close()
	}
	return
}

func TestSaveAndLoadProject(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-1",
		Name:          "Test Project",
		WorkspacePath: "/tmp/test",
		IsExternal:    false,
		CreatedAt:     "2024-01-15T10:30:00Z",
	}

	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded project should not be nil")
	}
	if loaded.ID != proj.ID {
		t.Errorf("ID mismatch: got %q, want %q", loaded.ID, proj.ID)
	}
	if loaded.Name != proj.Name {
		t.Errorf("Name mismatch: got %q, want %q", loaded.Name, proj.Name)
	}
	if loaded.WorkspacePath != proj.WorkspacePath {
		t.Errorf("WorkspacePath mismatch: got %q, want %q", loaded.WorkspacePath, proj.WorkspacePath)
	}
	if loaded.IsExternal != proj.IsExternal {
		t.Errorf("IsExternal mismatch: got %v, want %v", loaded.IsExternal, proj.IsExternal)
	}
	// LastActiveAt should fall back to CreatedAt
	if loaded.LastActiveAt != proj.CreatedAt {
		t.Errorf("LastActiveAt should fall back to CreatedAt: got %q, want %q", loaded.LastActiveAt, proj.CreatedAt)
	}

	// Load non-existent project
	notFound, err := store.LoadProject(context.Background(), "non-existent")
	if err != nil {
		t.Fatalf("error loading non-existent project: %v", err)
	}
	if notFound != nil {
		t.Error("non-existent project should return nil")
	}
}

func TestSaveProjectUpsert(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "upsert-proj",
		Name:          "Original",
		WorkspacePath: "/tmp/original",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	// Update via upsert
	proj.Name = "Updated"
	proj.WorkspacePath = "/tmp/updated"
	proj.LastActiveAt = "2024-06-01T15:00:00Z"
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to upsert project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if loaded.Name != "Updated" {
		t.Errorf("name should be updated: got %q", loaded.Name)
	}
	if loaded.WorkspacePath != "/tmp/updated" {
		t.Errorf("workspace_path should be updated: got %q", loaded.WorkspacePath)
	}
	if loaded.LastActiveAt != "2024-06-01T15:00:00Z" {
		t.Errorf("last_active_at should be updated: got %q", loaded.LastActiveAt)
	}
}

func TestListProjects(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	projects := []ProjectInfo{
		{ID: "old", Name: "Old", WorkspacePath: "/old", CreatedAt: "2024-01-01T10:00:00Z", LastActiveAt: "2024-01-01T10:00:00Z"},
		{ID: "newest", Name: "Newest", WorkspacePath: "/newest", CreatedAt: "2024-01-01T09:00:00Z", LastActiveAt: "2024-06-15T20:00:00Z"},
		{ID: "mid", Name: "Mid", WorkspacePath: "/mid", CreatedAt: "2024-03-01T10:00:00Z", LastActiveAt: "2024-03-01T10:00:00Z"},
	}
	for _, p := range projects {
		if err := store.SaveProject(context.Background(), p); err != nil {
			t.Fatalf("failed to save project: %v", err)
		}
	}

	listed, err := store.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("failed to list projects: %v", err)
	}
	if len(listed) != 3 {
		t.Fatalf("expected 3 projects, got %d", len(listed))
	}

	// Should be ordered by last_active_at DESC
	if listed[0].ID != "newest" {
		t.Errorf("first should be 'newest', got %q", listed[0].ID)
	}
	if listed[1].ID != "mid" {
		t.Errorf("second should be 'mid', got %q", listed[1].ID)
	}
	if listed[2].ID != "old" {
		t.Errorf("third should be 'old', got %q", listed[2].ID)
	}
}

func TestEmptyListProjects(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	projects, err := store.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("failed to list empty projects: %v", err)
	}
	if len(projects) != 0 {
		t.Errorf("expected empty list, got %d", len(projects))
	}
	if projects == nil {
		t.Error("projects should not be nil")
	}
}

func TestDeleteProject(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "delete-test",
		Name:          "Delete Test",
		WorkspacePath: "/tmp/delete",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	if err := store.DeleteProject(context.Background(), proj.ID); err != nil {
		t.Fatalf("failed to delete project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("error loading deleted project: %v", err)
	}
	if loaded != nil {
		t.Error("deleted project should be nil")
	}
}

// TestArchivedMigration_IdempotentDefaultsZero upgrades a PRE-archive
// database (the projects table as it existed before ADR-169 D1) through
// NewSQLiteProjectStore and pins both migration properties: the column is
// added with existing rows reading archived=0 (an upgrade never archives
// anyone), and re-running the constructor succeeds (idempotent — the
// columnExists guard must skip the ALTER on the second pass).
func TestArchivedMigration_IdempotentDefaultsZero(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	// The pre-archive schema: no archived column.
	preArchive := `
	CREATE TABLE projects (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		is_external BOOLEAN NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL,
		last_active_at TIMESTAMP
	);`
	if _, err := db.ExecContext(context.Background(), preArchive); err != nil {
		t.Fatalf("create pre-archive schema: %v", err)
	}
	seed := `INSERT INTO projects (id, name, workspace_path, is_external, created_at)
		VALUES ('legacy-1', 'Legacy', '/tmp/legacy', 0, '2024-01-01T00:00:00Z')`
	if _, err := db.ExecContext(context.Background(), seed); err != nil {
		t.Fatalf("seed legacy row: %v", err)
	}

	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("first NewSQLiteProjectStore (migration): %v", err)
	}
	loaded, err := store.LoadProject(context.Background(), "legacy-1")
	if err != nil {
		t.Fatalf("load legacy project: %v", err)
	}
	if loaded == nil {
		t.Fatal("legacy project must survive the migration")
	}
	if loaded.Archived {
		t.Error("an existing project must not become archived by the migration")
	}

	// Idempotency: a second constructor run over the migrated table succeeds.
	if _, err := NewSQLiteProjectStore(db); err != nil {
		t.Fatalf("second NewSQLiteProjectStore (idempotency): %v", err)
	}
}

// TestArchiveProject_FlagRoundTrip pins the store-level toggle: the targeted
// UPDATE flips the flag both ways and both read paths (LoadProject,
// ListProjects) observe it.
func TestArchiveProject_FlagRoundTrip(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "archive-rt",
		Name:          "Archive Round Trip",
		WorkspacePath: "/tmp/archive-rt",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("save project: %v", err)
	}

	if err := store.ArchiveProject(context.Background(), proj.ID, true); err != nil {
		t.Fatalf("archive project: %v", err)
	}
	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil || loaded == nil {
		t.Fatalf("load archived project: %v %v", loaded, err)
	}
	if !loaded.Archived {
		t.Error("LoadProject must report archived=true after the flip")
	}

	if err := store.ArchiveProject(context.Background(), proj.ID, false); err != nil {
		t.Fatalf("unarchive project: %v", err)
	}
	projects, err := store.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("list projects: %v", err)
	}
	var found *ProjectInfo
	for i := range projects {
		if projects[i].ID == proj.ID {
			found = &projects[i]
		}
	}
	if found == nil {
		t.Fatal("ListProjects must include the unarchived project")
	}
	if found.Archived {
		t.Error("ListProjects must report archived=false after unarchive")
	}
}

// TestSaveProject_NeverClobbersArchivedFlag pins the lost-update guard: the
// archived column's only writer is the targeted ArchiveProject UPDATE, so a
// full-row SaveProject from a stale (pre-archive) snapshot cannot resurrect
// or un-archive a project — the research-pin RPCs save full rows exactly
// that way.
func TestSaveProject_NeverClobbersArchivedFlag(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "clobber-guard",
		Name:          "Clobber Guard",
		WorkspacePath: "/tmp/clobber",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("save project: %v", err)
	}
	if err := store.ArchiveProject(context.Background(), proj.ID, true); err != nil {
		t.Fatalf("archive project: %v", err)
	}

	// Stale full-row save: the snapshot predates the flip (Archived=false).
	stale := proj
	stale.Name = "Clobber Guard Renamed"
	if err := store.SaveProject(context.Background(), stale); err != nil {
		t.Fatalf("stale full-row save: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil || loaded == nil {
		t.Fatalf("load project: %v %v", loaded, err)
	}
	if !loaded.Archived {
		t.Error("a full-row save from a stale snapshot must not un-archive the project")
	}
	if loaded.Name != "Clobber Guard Renamed" {
		t.Errorf("the upsert must still update the row's own columns, got name %q", loaded.Name)
	}
}

func TestRenameProject(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "rename-test",
		Name:          "Original",
		WorkspacePath: "/tmp/rename",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	if err := store.RenameProject(context.Background(), proj.ID, "Renamed"); err != nil {
		t.Fatalf("failed to rename project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if loaded.Name != "Renamed" {
		t.Errorf("name should be 'Renamed', got %q", loaded.Name)
	}
}

func TestUpdateProjectActivity(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "activity-test",
		Name:          "Activity Test",
		WorkspacePath: "/tmp/activity",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	before, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	originalLastActive := before.LastActiveAt
	if originalLastActive != "2024-01-15T10:00:00Z" {
		t.Fatalf("stored activity fixture = %q, want fixed 2024 timestamp", originalLastActive)
	}

	if err := store.UpdateProjectActivity(context.Background(), proj.ID); err != nil {
		t.Fatalf("failed to update project activity: %v", err)
	}

	after, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project after update: %v", err)
	}
	updated, err := time.Parse(time.RFC3339, after.LastActiveAt)
	if err != nil {
		t.Fatalf("updated activity %q is invalid: %v", after.LastActiveAt, err)
	}
	initial, err := time.Parse(time.RFC3339, originalLastActive)
	if err != nil {
		t.Fatal(err)
	}
	if !updated.After(initial) {
		t.Error("last_active_at should have changed after UpdateProjectActivity")
	}
}

func TestCloseIsNoOp(t *testing.T) {
	store, db, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "close-test",
		Name:          "Close Test",
		WorkspacePath: "/tmp/close",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	// Close should be a no-op
	if err := store.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	// DB should still be usable
	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("DB should still work after Close: %v", err)
	}
	if loaded == nil || loaded.ID != proj.ID {
		t.Error("expected to still load project after Close")
	}
	_ = db // referenced via cleanup
}

func TestSaveProjectWithExternalFlag(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "external-test",
		Name:          "External Project",
		WorkspacePath: "/external/path",
		IsExternal:    true,
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if !loaded.IsExternal {
		t.Error("IsExternal should be true")
	}
}

func TestSaveProjectLastActiveAtFallback(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "fallback-test",
		Name:          "Fallback Test",
		WorkspacePath: "/tmp/fallback",
		CreatedAt:     "2024-01-15T10:00:00Z",
		LastActiveAt:  "", // empty
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if loaded.LastActiveAt != "2024-01-15T10:00:00Z" {
		t.Errorf("expected last_active_at to fall back to created_at, got %q", loaded.LastActiveAt)
	}
}

func TestCreateTablesMigrationResearchPinsIdempotent(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	// First call creates tables + migrates the column in.
	store1, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("first NewSQLiteProjectStore: %v", err)
	}
	if !store1.columnExists("projects", "research_pins") {
		t.Fatal("research_pins column should exist after migration")
	}

	// Second construction must be a no-op (idempotent) — not error.
	store2, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("second NewSQLiteProjectStore should be idempotent, got: %v", err)
	}
	if !store2.columnExists("projects", "research_pins") {
		t.Fatal("research_pins column should still exist after re-migration")
	}

	// The migrated column must round-trip correctly after re-migration.
	proj := ProjectInfo{
		ID:            "idempotent-pins",
		Name:          "Idempotent Pins",
		WorkspacePath: "/tmp/idem-pins",
		ResearchPins: ResearchPins{
			Research:   []string{"R-001/report.md"},
			Hypotheses: map[string][]string{"H-001": {"R-001/report.md"}},
		},
		CreatedAt: "2024-01-15T10:00:00Z",
	}
	if err := store2.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}
	loaded, err := store2.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if !reflect.DeepEqual(loaded.ResearchPins, proj.ResearchPins) {
		t.Errorf("ResearchPins round-trip after re-migration: got %+v, want %+v", loaded.ResearchPins, proj.ResearchPins)
	}
}

func TestSaveProjectResearchPins_RoundTrip(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-pins",
		Name:          "Pins Project",
		WorkspacePath: "/tmp/pins",
		ResearchPins: ResearchPins{
			Research: []string{"R-001/report.md", "R-002/brief.md"},
			Hypotheses: map[string][]string{
				"H-001": {"R-001/cards/c-1.md"},
				"H-002": {"R-002/report.md", "R-002/cards/c-2.md"},
			},
		},
		CreatedAt: "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded project should not be nil")
	}
	if !reflect.DeepEqual(loaded.ResearchPins, proj.ResearchPins) {
		t.Errorf("ResearchPins mismatch: got %+v, want %+v", loaded.ResearchPins, proj.ResearchPins)
	}

	// ListProjects must carry the same pins.
	listed, err := store.ListProjects(context.Background())
	if err != nil {
		t.Fatalf("failed to list projects: %v", err)
	}
	found := false
	for _, p := range listed {
		if p.ID != proj.ID {
			continue
		}
		found = true
		if !reflect.DeepEqual(p.ResearchPins, proj.ResearchPins) {
			t.Errorf("ListProjects ResearchPins mismatch: got %+v, want %+v", p.ResearchPins, proj.ResearchPins)
		}
	}
	if !found {
		t.Fatalf("project %q missing from ListProjects", proj.ID)
	}
}

func TestSaveProjectResearchPins_EmptyStoresNull(t *testing.T) {
	store, db, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-no-pins",
		Name:          "No Pins",
		WorkspacePath: "/tmp/no-pins",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	// The column stores NULL, not an empty JSON blob.
	var stored sql.NullString
	if err := db.QueryRowContext(context.Background(),
		`SELECT research_pins FROM projects WHERE id = ?`, proj.ID).Scan(&stored); err != nil {
		t.Fatalf("failed to read research_pins: %v", err)
	}
	if stored.Valid {
		t.Errorf("research_pins should be NULL for empty pins, got %q", stored.String)
	}

	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if !reflect.DeepEqual(loaded.ResearchPins, ResearchPins{}) {
		t.Errorf("ResearchPins should be the zero value, got %+v", loaded.ResearchPins)
	}
}

func TestSaveProjectResearchPins_Upsert(t *testing.T) {
	store, db, cleanup := setupTestStore(t)
	defer cleanup()

	// Create without pins.
	proj := ProjectInfo{
		ID:            "upsert-pins",
		Name:          "Upsert Pins",
		WorkspacePath: "/tmp/upsert-pins",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	// Upsert: pin a research document and a hypothesis card.
	proj.ResearchPins = ResearchPins{
		Research:   []string{"R-001/report.md"},
		Hypotheses: map[string][]string{"H-001": {"R-001/cards/c-1.md"}},
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to upsert project with pins: %v", err)
	}
	loaded, err := store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project: %v", err)
	}
	if !reflect.DeepEqual(loaded.ResearchPins, proj.ResearchPins) {
		t.Errorf("ResearchPins after pin: got %+v, want %+v", loaded.ResearchPins, proj.ResearchPins)
	}

	// Upsert again: clear all pins — the column must fall back to NULL.
	proj.ResearchPins = ResearchPins{}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to upsert project to clear pins: %v", err)
	}
	loaded, err = store.LoadProject(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load project after clear: %v", err)
	}
	if !reflect.DeepEqual(loaded.ResearchPins, ResearchPins{}) {
		t.Errorf("ResearchPins should be zero after clear, got %+v", loaded.ResearchPins)
	}
	var stored sql.NullString
	if err := db.QueryRowContext(context.Background(),
		`SELECT research_pins FROM projects WHERE id = ?`, proj.ID).Scan(&stored); err != nil {
		t.Fatalf("failed to read research_pins after clear: %v", err)
	}
	if stored.Valid {
		t.Errorf("research_pins should be NULL after clearing pins, got %q", stored.String)
	}
}

func TestSaveAndLoadProjectUIState(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-ui-state",
		Name:          "UI State",
		WorkspacePath: "/tmp/ui-state",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	state := ProjectUIState{
		ProjectID:      proj.ID,
		SavedSessionID: "session-123",
		OpenTabs:       []string{"a.go", "dir/b.go"},
		ActiveFile:     "dir/b.go",
		UpdatedAt:      "2024-06-01T12:00:00Z",
	}
	if err := store.SaveUIState(context.Background(), state); err != nil {
		t.Fatalf("failed to save UI state: %v", err)
	}

	loaded, err := store.LoadUIState(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load UI state: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded UI state should not be nil")
	}
	if loaded.ProjectID != proj.ID {
		t.Errorf("ProjectID mismatch: got %q, want %q", loaded.ProjectID, proj.ID)
	}
	if loaded.SavedSessionID != "session-123" {
		t.Errorf("SavedSessionID mismatch: got %q", loaded.SavedSessionID)
	}
	if len(loaded.OpenTabs) != 2 || loaded.OpenTabs[0] != "a.go" || loaded.OpenTabs[1] != "dir/b.go" {
		t.Errorf("OpenTabs mismatch: got %#v", loaded.OpenTabs)
	}
	if loaded.ActiveFile != "dir/b.go" {
		t.Errorf("ActiveFile mismatch: got %q", loaded.ActiveFile)
	}
	if loaded.UpdatedAt != "2024-06-01T12:00:00Z" {
		t.Errorf("UpdatedAt mismatch: got %q", loaded.UpdatedAt)
	}
}

func TestSaveProjectUIState_UpsertAndDefaults(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-ui-upsert",
		Name:          "UI Upsert",
		WorkspacePath: "/tmp/ui-upsert",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	if err := store.SaveUIState(context.Background(), ProjectUIState{
		ProjectID:      proj.ID,
		SavedSessionID: "first-session",
		OpenTabs:       []string{"first.go"},
		ActiveFile:     "first.go",
	}); err != nil {
		t.Fatalf("failed to save initial UI state: %v", err)
	}

	if err := store.SaveUIState(context.Background(), ProjectUIState{
		ProjectID:      proj.ID,
		SavedSessionID: "",
		OpenTabs:       []string{},
		ActiveFile:     "",
	}); err != nil {
		t.Fatalf("failed to upsert UI state: %v", err)
	}

	loaded, err := store.LoadUIState(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load UI state: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded UI state should not be nil")
	}
	if loaded.SavedSessionID != "" {
		t.Errorf("SavedSessionID should be empty after overwrite, got %q", loaded.SavedSessionID)
	}
	if len(loaded.OpenTabs) != 0 {
		t.Errorf("OpenTabs should be empty after overwrite, got %#v", loaded.OpenTabs)
	}
	if loaded.ActiveFile != "" {
		t.Errorf("ActiveFile should be empty after overwrite, got %q", loaded.ActiveFile)
	}
	if loaded.UpdatedAt == "" {
		t.Error("UpdatedAt should be auto-populated when omitted")
	}
}

func TestLoadProjectUIState_NotFound(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	loaded, err := store.LoadUIState(context.Background(), "missing-project")
	if err != nil {
		t.Fatalf("failed to load missing UI state: %v", err)
	}
	if loaded != nil {
		t.Error("missing UI state should return nil")
	}
}

// TestSaveSavedSessionID_PreservesOpenTabsAndActiveFile pins the targeted
// update contract: writing a new saved session must NOT clobber previously
// persisted open_tabs/active_file.
func TestSaveSavedSessionID_PreservesOpenTabsAndActiveFile(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-targeted-session",
		Name:          "Targeted Session",
		WorkspacePath: "/tmp/targeted-session",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	if err := store.SaveUIState(context.Background(), ProjectUIState{
		ProjectID:      proj.ID,
		SavedSessionID: "session-old",
		OpenTabs:       []string{"a.go", "dir/b.go"},
		ActiveFile:     "dir/b.go",
	}); err != nil {
		t.Fatalf("failed to save initial UI state: %v", err)
	}

	if err := store.SaveSavedSessionID(context.Background(), proj.ID, "session-new"); err != nil {
		t.Fatalf("failed to save saved session id: %v", err)
	}

	loaded, err := store.LoadUIState(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load UI state: %v", err)
	}
	if loaded == nil {
		t.Fatal("loaded UI state should not be nil")
	}
	if loaded.SavedSessionID != "session-new" {
		t.Errorf("SavedSessionID mismatch: got %q, want %q", loaded.SavedSessionID, "session-new")
	}
	if len(loaded.OpenTabs) != 2 || loaded.OpenTabs[0] != "a.go" || loaded.OpenTabs[1] != "dir/b.go" {
		t.Errorf("OpenTabs must be preserved, got %#v", loaded.OpenTabs)
	}
	if loaded.ActiveFile != "dir/b.go" {
		t.Errorf("ActiveFile must be preserved, got %q", loaded.ActiveFile)
	}
}

// TestSaveSavedSessionID_InsertsRowWhenMissing verifies the insert path: with
// no prior UI-state row, a new one is created with empty open tabs and no
// active file.
func TestSaveSavedSessionID_InsertsRowWhenMissing(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := ProjectInfo{
		ID:            "proj-targeted-insert",
		Name:          "Targeted Insert",
		WorkspacePath: "/tmp/targeted-insert",
		CreatedAt:     time.Now().Format(time.RFC3339),
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}

	if err := store.SaveSavedSessionID(context.Background(), proj.ID, "session-fresh"); err != nil {
		t.Fatalf("failed to save saved session id: %v", err)
	}

	loaded, err := store.LoadUIState(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to load UI state: %v", err)
	}
	if loaded == nil {
		t.Fatal("expected a UI-state row to be inserted")
	}
	if loaded.SavedSessionID != "session-fresh" {
		t.Errorf("SavedSessionID mismatch: got %q", loaded.SavedSessionID)
	}
	if len(loaded.OpenTabs) != 0 {
		t.Errorf("OpenTabs should default to empty, got %#v", loaded.OpenTabs)
	}
	if loaded.ActiveFile != "" {
		t.Errorf("ActiveFile should default to empty, got %q", loaded.ActiveFile)
	}
	if loaded.UpdatedAt == "" {
		t.Error("UpdatedAt should be populated")
	}
}

// TestAppState_RoundTripAcrossReopen verifies app_state survives closing and
// reopening the database (the restart restore path).
func TestAppState_RoundTripAcrossReopen(t *testing.T) {
	dbPath := filepath.Join(t.TempDir(), "app_state.db")

	openStore := func(t *testing.T) (*SQLiteProjectStore, *sql.DB) {
		t.Helper()
		db, err := sql.Open("sqlite", dbPath)
		if err != nil {
			t.Fatalf("failed to open db: %v", err)
		}
		db.SetMaxOpenConns(1)
		for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
			if _, err := db.ExecContext(context.Background(), pragma); err != nil {
				_ = db.Close()
				t.Fatalf("failed to apply %q: %v", pragma, err)
			}
		}
		store, err := NewSQLiteProjectStore(db)
		if err != nil {
			_ = db.Close()
			t.Fatalf("failed to create project store: %v", err)
		}
		return store, db
	}

	store, db := openStore(t)
	if err := store.SaveAppState(context.Background(), AppStateKeyLastActiveProjectID, "proj-1"); err != nil {
		t.Fatalf("failed to save app state: %v", err)
	}
	// Upsert over the same key (including the No Project pseudo-project id).
	if err := store.SaveAppState(context.Background(), AppStateKeyLastActiveProjectID, NoProjectID); err != nil {
		t.Fatalf("failed to upsert app state: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	// Reopen through a brand-new DB handle (simulated app restart).
	reopened, db2 := openStore(t)
	defer func() { _ = db2.Close() }()

	got, err := reopened.LoadAppState(context.Background(), AppStateKeyLastActiveProjectID)
	if err != nil {
		t.Fatalf("failed to load app state after reopen: %v", err)
	}
	if got != NoProjectID {
		t.Errorf("last active project id mismatch after reopen: got %q, want %q", got, NoProjectID)
	}
}

// TestAppState_LoadMissingKeyReturnsEmpty verifies a never-written key reads
// back as an empty string without an error.
func TestAppState_LoadMissingKeyReturnsEmpty(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	got, err := store.LoadAppState(context.Background(), "never-written")
	if err != nil {
		t.Fatalf("missing key should not error: %v", err)
	}
	if got != "" {
		t.Errorf("missing key should return empty string, got %q", got)
	}
}

// ---------------------------------------------------------------------------
// Project work directories
// ---------------------------------------------------------------------------

// saveTestProject saves and returns a minimal project for work-directory tests.
func saveTestProject(t *testing.T, store *SQLiteProjectStore, id string) ProjectInfo {
	t.Helper()
	proj := ProjectInfo{
		ID:            id,
		Name:          "Work Dir Project",
		WorkspacePath: "/tmp/workdirs",
		CreatedAt:     "2024-01-15T10:00:00Z",
	}
	if err := store.SaveProject(context.Background(), proj); err != nil {
		t.Fatalf("failed to save project: %v", err)
	}
	return proj
}

func TestProjectWorkDir_SaveListUpdateDelete(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := saveTestProject(t, store, "proj-workdir-1")

	// rec1 has an explicit older timestamp; rec2 auto-generates id + created_at
	// (now). Ordered ASC by created_at, rec1 comes first.
	rec1 := WorkDirectoryRecord{
		ID:          "explicit-id",
		Path:        "/tmp/dir1",
		Description: "build output",
		CreatedAt:   "2024-06-01T12:00:00Z",
	}
	rec2 := WorkDirectoryRecord{Path: "/tmp/dir2", Description: "logs"}
	for _, rec := range []WorkDirectoryRecord{rec1, rec2} {
		if err := store.SaveProjectWorkDir(context.Background(), proj.ID, rec); err != nil {
			t.Fatalf("failed to save work dir: %v", err)
		}
	}

	// List returns both, ordered oldest-first.
	listed, err := store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list work dirs: %v", err)
	}
	if len(listed) != 2 {
		t.Fatalf("expected 2 work dirs, got %d", len(listed))
	}
	// Explicit id + created_at preserved on the oldest row.
	if listed[0].ID != "explicit-id" {
		t.Errorf("ID mismatch: got %q, want explicit-id", listed[0].ID)
	}
	if listed[0].CreatedAt != "2024-06-01T12:00:00Z" {
		t.Errorf("CreatedAt mismatch: got %q", listed[0].CreatedAt)
	}
	if listed[0].Path != "/tmp/dir1" {
		t.Errorf("Path mismatch on oldest: got %q, want /tmp/dir1", listed[0].Path)
	}
	// Auto-generated id + created_at should be populated on the newer row.
	if listed[1].ID == "" {
		t.Error("auto-generated ID should not be empty")
	}
	if listed[1].CreatedAt == "" {
		t.Error("auto-generated CreatedAt should not be empty")
	}

	// Update description on the explicit-id row.
	if err := store.UpdateProjectWorkDirDescription(context.Background(), proj.ID, "explicit-id", "updated description"); err != nil {
		t.Fatalf("failed to update description: %v", err)
	}
	listed, err = store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list after update: %v", err)
	}
	if listed[0].Description != "updated description" {
		t.Errorf("description should be updated, got %q", listed[0].Description)
	}

	// Delete the explicit-id row.
	if err := store.DeleteProjectWorkDir(context.Background(), proj.ID, "explicit-id"); err != nil {
		t.Fatalf("failed to delete work dir: %v", err)
	}
	listed, err = store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list after delete: %v", err)
	}
	if len(listed) != 1 || listed[0].ID == "explicit-id" {
		t.Errorf("expected only the auto-generated row to remain, got %#v", listed)
	}
}

func TestProjectWorkDir_ListEmptyReturnsNonNilSlice(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := saveTestProject(t, store, "proj-workdir-empty")

	listed, err := store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list empty work dirs: %v", err)
	}
	if listed == nil {
		t.Fatal("expected non-nil slice for empty result")
	}
	if len(listed) != 0 {
		t.Errorf("expected empty slice, got %d items", len(listed))
	}
}

func TestProjectWorkDir_CascadeOnProjectDelete(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	proj := saveTestProject(t, store, "proj-workdir-cascade")
	if err := store.SaveProjectWorkDir(context.Background(), proj.ID, WorkDirectoryRecord{
		Path:        "/tmp/cascade",
		Description: "should be removed",
	}); err != nil {
		t.Fatalf("failed to save work dir: %v", err)
	}

	// Confirm it exists.
	listed, err := store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list before delete: %v", err)
	}
	if len(listed) != 1 {
		t.Fatalf("expected 1 work dir before cascade, got %d", len(listed))
	}

	// Delete the project — FK cascade must remove the work dir row.
	if err := store.DeleteProject(context.Background(), proj.ID); err != nil {
		t.Fatalf("failed to delete project: %v", err)
	}

	listed, err = store.ListProjectWorkDirs(context.Background(), proj.ID)
	if err != nil {
		t.Fatalf("failed to list after project delete: %v", err)
	}
	if len(listed) != 0 {
		t.Errorf("expected work dirs to cascade-delete with project, got %d", len(listed))
	}
}

func TestProjectWorkDir_IsolationByProject(t *testing.T) {
	store, _, cleanup := setupTestStore(t)
	defer cleanup()

	projA := saveTestProject(t, store, "proj-workdir-a")
	projB := saveTestProject(t, store, "proj-workdir-b")

	if err := store.SaveProjectWorkDir(context.Background(), projA.ID, WorkDirectoryRecord{Path: "/tmp/a", Description: "a"}); err != nil {
		t.Fatalf("failed to save work dir for A: %v", err)
	}
	if err := store.SaveProjectWorkDir(context.Background(), projB.ID, WorkDirectoryRecord{Path: "/tmp/b", Description: "b"}); err != nil {
		t.Fatalf("failed to save work dir for B: %v", err)
	}

	aDirs, err := store.ListProjectWorkDirs(context.Background(), projA.ID)
	if err != nil {
		t.Fatalf("failed to list A work dirs: %v", err)
	}
	if len(aDirs) != 1 || aDirs[0].Path != "/tmp/a" {
		t.Errorf("project A should only see its own work dir, got %#v", aDirs)
	}
	bDirs, err := store.ListProjectWorkDirs(context.Background(), projB.ID)
	if err != nil {
		t.Fatalf("failed to list B work dirs: %v", err)
	}
	if len(bDirs) != 1 || bDirs[0].Path != "/tmp/b" {
		t.Errorf("project B should only see its own work dir, got %#v", bDirs)
	}
}

func TestCreateTablesRetainsLegacyResearchRootColumn(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	// Simulate a database written by an older build that still had the
	// research_root column.
	if _, err := db.ExecContext(context.Background(), `
		CREATE TABLE projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			workspace_path TEXT NOT NULL,
			is_external BOOLEAN NOT NULL DEFAULT 0,
			research_root TEXT,
			created_at TIMESTAMP NOT NULL,
			last_active_at TIMESTAMP
		);`); err != nil {
		t.Fatalf("failed to create legacy projects table: %v", err)
	}
	if !(&SQLiteProjectStore{db: db}).columnExists("projects", "research_root") {
		t.Fatal("research_root column should exist before construction")
	}

	// Construction must leave the column alone: the destructive DROP was
	// removed, so research_root is retained physically (the DTO no longer
	// reads or writes it, but keeping it costs nothing and preserves
	// backward/forward compatibility).
	store1, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("first NewSQLiteProjectStore: %v", err)
	}
	if !store1.columnExists("projects", "research_root") {
		t.Fatal("research_root column must be retained (no destructive DROP migration)")
	}

	// Second construction must be a no-op (idempotent) — not error.
	store2, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("second NewSQLiteProjectStore should be idempotent, got: %v", err)
	}
	if !store2.columnExists("projects", "research_root") {
		t.Fatal("research_root column must still be present after re-construction")
	}
}

func TestCreateTablesMigrationResearchPins_LegacyTableUpgraded(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	// Simulate a database written by an older build: the projects table
	// predates the research_pins column and still carries the legacy
	// research_root column, which is now retained physically (no DROP
	// migration).
	const legacySchema = `
	CREATE TABLE projects (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		is_external BOOLEAN NOT NULL DEFAULT 0,
		research_root TEXT,
		created_at TIMESTAMP NOT NULL,
		last_active_at TIMESTAMP
	);`
	if _, err := db.ExecContext(context.Background(), legacySchema); err != nil {
		t.Fatalf("failed to create legacy projects table: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), `
		INSERT INTO projects (id, name, workspace_path, is_external, research_root, created_at, last_active_at)
		VALUES (?, ?, ?, 0, ?, ?, ?)`,
		"legacy-proj", "Legacy", "/tmp/legacy", "/tmp/legacy/.research",
		"2024-01-01T10:00:00Z", "2024-01-02T10:00:00Z"); err != nil {
		t.Fatalf("failed to seed legacy project: %v", err)
	}

	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteProjectStore on legacy db: %v", err)
	}
	if !store.columnExists("projects", "research_pins") {
		t.Fatal("research_pins column should exist after migrating a legacy table")
	}
	if !store.columnExists("projects", "research_root") {
		t.Fatal("research_root column must be retained (the destructive DROP migration was removed)")
	}

	// Existing rows survive the migration; pins coalesce to the zero value
	// from NULL.
	loaded, err := store.LoadProject(context.Background(), "legacy-proj")
	if err != nil {
		t.Fatalf("failed to load legacy project: %v", err)
	}
	if loaded == nil {
		t.Fatal("legacy project should survive migration")
	}
	if loaded.Name != "Legacy" || loaded.WorkspacePath != "/tmp/legacy" {
		t.Errorf("legacy project fields not preserved: %+v", loaded)
	}
	if !reflect.DeepEqual(loaded.ResearchPins, ResearchPins{}) {
		t.Errorf("legacy project should have zero ResearchPins, got %+v", loaded.ResearchPins)
	}
}

// TestCreateTablesMigrationActiveSDD_LegacyTableUpgraded pins the
// active_sdd migration: a project_ui_state table written by an older build
// (no active_sdd column) is upgraded in place, existing rows survive with an
// empty selection, and SaveActiveSDD/LoadActiveSDD round-trip without
// disturbing the other columns.
func TestCreateTablesMigrationActiveSDD_LegacyTableUpgraded(t *testing.T) {
	db := openTestDB(t)
	defer func() { _ = db.Close() }()

	if _, err := db.ExecContext(context.Background(), `
	CREATE TABLE projects (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		is_external BOOLEAN NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL,
		last_active_at TIMESTAMP
	);
	CREATE TABLE project_ui_state (
		project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
		saved_session_id TEXT DEFAULT '',
		open_tabs TEXT NOT NULL DEFAULT '[]',
		active_file TEXT DEFAULT '',
		updated_at TIMESTAMP NOT NULL
	);
	INSERT INTO projects (id, name, workspace_path, is_external, created_at, last_active_at)
	VALUES ('legacy-proj', 'Legacy', '/tmp/legacy', 0, '2024-01-01T10:00:00Z', '2024-01-02T10:00:00Z');
	INSERT INTO project_ui_state (project_id, saved_session_id, open_tabs, active_file, updated_at)
	VALUES ('legacy-proj', 'session-1', '["a.md"]', 'a.md', '2024-01-02T10:00:00Z');
	`); err != nil {
		t.Fatalf("create legacy schema: %v", err)
	}

	store, err := NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteProjectStore on legacy db: %v", err)
	}
	if !store.columnExists("project_ui_state", "active_sdd") {
		t.Fatal("active_sdd column should exist after migrating a legacy table")
	}

	// The existing row survives with an empty selection.
	got, err := store.LoadActiveSDD(context.Background(), "legacy-proj")
	if err != nil {
		t.Fatalf("LoadActiveSDD (legacy row): %v", err)
	}
	if got != "" {
		t.Errorf("legacy row active_sdd = %q, want \"\"", got)
	}

	// Save only touches active_sdd.
	if err := store.SaveActiveSDD(context.Background(), "legacy-proj", "openspec"); err != nil {
		t.Fatalf("SaveActiveSDD: %v", err)
	}
	state, err := store.LoadUIState(context.Background(), "legacy-proj")
	if err != nil {
		t.Fatalf("LoadUIState: %v", err)
	}
	if state == nil {
		t.Fatal("LoadUIState = nil after the migration")
	}
	if state.ActiveSDD != "openspec" {
		t.Errorf("ActiveSDD = %q, want openspec", state.ActiveSDD)
	}
	if state.SavedSessionID != "session-1" || state.ActiveFile != "a.md" {
		t.Errorf("SaveActiveSDD disturbed other columns: %+v", state)
	}

	// A full UI-state save must not clobber the selection.
	state.ActiveSDD = ""
	if err := store.SaveUIState(context.Background(), *state); err != nil {
		t.Fatalf("SaveUIState: %v", err)
	}
	got, err = store.LoadActiveSDD(context.Background(), "legacy-proj")
	if err != nil {
		t.Fatalf("LoadActiveSDD after SaveUIState: %v", err)
	}
	if got != "openspec" {
		t.Errorf("active_sdd after SaveUIState = %q, want the preserved openspec", got)
	}

	// An idempotent second open re-runs the migration cleanly.
	if _, err := NewSQLiteProjectStore(db); err != nil {
		t.Fatalf("re-open after migration: %v", err)
	}
}
