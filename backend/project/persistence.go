package project

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// SQLiteProjectStore implements ProjectStore using SQLite.
type SQLiteProjectStore struct {
	db *sql.DB
}

// NewSQLiteProjectStore wraps an existing *sql.DB and creates the projects table.
// The caller is responsible for opening the DB and applying pragmas (WAL, foreign_keys).
func NewSQLiteProjectStore(db *sql.DB) (*SQLiteProjectStore, error) {
	store := &SQLiteProjectStore{db: db}
	if err := store.createTables(); err != nil {
		return nil, fmt.Errorf("failed to create project tables: %w", err)
	}
	return store, nil
}

// createTables creates the projects table and indexes.
func (s *SQLiteProjectStore) createTables() error {
	schema := `
	CREATE TABLE IF NOT EXISTS projects (
		id TEXT PRIMARY KEY,
		name TEXT NOT NULL,
		workspace_path TEXT NOT NULL,
		is_external BOOLEAN NOT NULL DEFAULT 0,
		archived BOOLEAN NOT NULL DEFAULT 0,
		created_at TIMESTAMP NOT NULL,
		last_active_at TIMESTAMP
	);

	CREATE TABLE IF NOT EXISTS project_ui_state (
		project_id TEXT PRIMARY KEY REFERENCES projects(id) ON DELETE CASCADE,
		saved_session_id TEXT DEFAULT '',
		open_tabs TEXT NOT NULL DEFAULT '[]',
		active_file TEXT DEFAULT '',
		active_sdd TEXT DEFAULT '',
		updated_at TIMESTAMP NOT NULL
	);

	CREATE TABLE IF NOT EXISTS app_state (
		key TEXT PRIMARY KEY,
		value TEXT NOT NULL DEFAULT ''
	);

	CREATE TABLE IF NOT EXISTS project_work_directories (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		path TEXT NOT NULL,
		description TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_project_work_dirs ON project_work_directories(project_id);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_project_work_dirs_unique ON project_work_directories(project_id, path);
	`
	_, err := s.db.ExecContext(context.Background(), schema)
	if err != nil {
		return err
	}

	// The legacy research_root column is retained physically: a DROP is
	// destructive and fail-hard, the DTO no longer touches it, and keeping
	// it costs nothing while preserving downgrade compatibility.

	// Migration: nullable research_pins column (per-project pinned research
	// artifacts as JSON); idempotent.
	if !s.columnExists("projects", "research_pins") {
		if _, err := s.db.ExecContext(context.Background(),
			`ALTER TABLE projects ADD COLUMN research_pins TEXT`); err != nil {
			return fmt.Errorf("failed to migrate projects.research_pins: %w", err)
		}
	}

	// Migration: archived column (the project-level archive flag, ADR-169
	// D1); idempotent, and a fresh DB already carries it from the CREATE
	// TABLE above.
	if !s.columnExists("projects", "archived") {
		if _, err := s.db.ExecContext(context.Background(),
			`ALTER TABLE projects ADD COLUMN archived BOOLEAN NOT NULL DEFAULT 0`); err != nil {
			return fmt.Errorf("failed to migrate projects.archived: %w", err)
		}
	}

	// Migration: active_sdd column (the operator's selected SDD framework
	// per project, "" = the detection default); idempotent, and a fresh DB
	// already carries it from the CREATE TABLE above.
	if !s.columnExists("project_ui_state", "active_sdd") {
		if _, err := s.db.ExecContext(context.Background(),
			`ALTER TABLE project_ui_state ADD COLUMN active_sdd TEXT DEFAULT ''`); err != nil {
			return fmt.Errorf("failed to migrate project_ui_state.active_sdd: %w", err)
		}
	}

	return nil
}

// columnExists checks whether a column exists in a table using PRAGMA table_info.
func (s *SQLiteProjectStore) columnExists(table, column string) bool {
	rows, err := s.db.QueryContext(context.Background(),
		"SELECT 1 FROM pragma_table_info(?) WHERE name = ?", table, column)
	if err != nil {
		return false
	}
	defer func() { _ = rows.Close() }()
	return rows.Next()
}

// researchPinsValue serializes pins for the research_pins column; an empty
// set maps to nil so the column stores NULL.
func researchPinsValue(pins ResearchPins) (any, error) {
	if len(pins.Research) == 0 && len(pins.Hypotheses) == 0 && len(pins.Papers) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(pins)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal research pins: %w", err)
	}
	return string(data), nil
}

// parseResearchPins decodes the research_pins column value. An empty string
// (NULL coalesced on read) yields the zero ResearchPins.
func parseResearchPins(value string) (ResearchPins, error) {
	if value == "" {
		return ResearchPins{}, nil
	}
	var pins ResearchPins
	if err := json.Unmarshal([]byte(value), &pins); err != nil {
		return ResearchPins{}, fmt.Errorf("failed to unmarshal research pins: %w", err)
	}
	return pins, nil
}

// SaveProject inserts or updates a project (upsert). The archived column is
// written on INSERT only: the conflict-update deliberately never touches it,
// so a full-row save from a stale snapshot cannot resurrect or un-archive a
// project — the targeted ArchiveProject UPDATE is the flag's only writer
// (ADR-169 D1).
func (s *SQLiteProjectStore) SaveProject(ctx context.Context, info ProjectInfo) error {
	lastActiveAt := info.LastActiveAt
	if lastActiveAt == "" {
		lastActiveAt = info.CreatedAt
	}
	pinsJSON, err := researchPinsValue(info.ResearchPins)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO projects (id, name, workspace_path, is_external, archived, research_pins, created_at, last_active_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			workspace_path = excluded.workspace_path,
			is_external = excluded.is_external,
			research_pins = excluded.research_pins,
			last_active_at = excluded.last_active_at`,
		info.ID, info.Name, info.WorkspacePath, info.IsExternal,
		info.Archived,
		pinsJSON,
		info.CreatedAt, lastActiveAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save project: %w", err)
	}
	return nil
}

// LoadProject loads a project by ID. Returns nil if not found.
func (s *SQLiteProjectStore) LoadProject(ctx context.Context, id string) (*ProjectInfo, error) {
	var info ProjectInfo
	var researchPinsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, name, workspace_path, is_external, archived, COALESCE(research_pins, ''), created_at, COALESCE(last_active_at, created_at)
		FROM projects WHERE id = ?`,
		id,
	).Scan(&info.ID, &info.Name, &info.WorkspacePath, &info.IsExternal, &info.Archived, &researchPinsJSON, &info.CreatedAt, &info.LastActiveAt)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load project: %w", err)
	}
	pins, err := parseResearchPins(researchPinsJSON)
	if err != nil {
		return nil, err
	}
	info.ResearchPins = pins
	info.IsNoProject = info.ID == NoProjectID
	return &info, nil
}

// ListProjects returns all projects ordered by last activity (newest first).
func (s *SQLiteProjectStore) ListProjects(ctx context.Context) ([]ProjectInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, workspace_path, is_external, archived, COALESCE(research_pins, ''), created_at, COALESCE(last_active_at, created_at)
		FROM projects
		ORDER BY COALESCE(last_active_at, created_at) DESC`)
	if err != nil {
		return nil, fmt.Errorf("failed to list projects: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var projects []ProjectInfo
	for rows.Next() {
		var info ProjectInfo
		var researchPinsJSON string
		if err := rows.Scan(&info.ID, &info.Name, &info.WorkspacePath, &info.IsExternal, &info.Archived, &researchPinsJSON, &info.CreatedAt, &info.LastActiveAt); err != nil {
			return nil, fmt.Errorf("failed to scan project: %w", err)
		}
		pins, err := parseResearchPins(researchPinsJSON)
		if err != nil {
			return nil, err
		}
		info.ResearchPins = pins
		info.IsNoProject = info.ID == NoProjectID
		projects = append(projects, info)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating projects: %w", err)
	}

	// Return empty slice instead of nil for consistency
	if projects == nil {
		projects = []ProjectInfo{}
	}
	return projects, nil
}

// DeleteProject deletes a project by ID. FK cascade handles sessions.
func (s *SQLiteProjectStore) DeleteProject(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("failed to delete project: %w", err)
	}
	return nil
}

// RenameProject updates a project's name.
func (s *SQLiteProjectStore) RenameProject(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return fmt.Errorf("failed to rename project: %w", err)
	}
	return nil
}

// ArchiveProject sets the project's archived flag (ADR-169 D1). The targeted
// UPDATE is the column's only writer — SaveProject's conflict-update never
// touches it — so full-row saves from stale snapshots cannot resurrect or
// un-archive a project. Unknown IDs update nothing and report success; the
// manager layer owns the not-found refusal.
func (s *SQLiteProjectStore) ArchiveProject(ctx context.Context, id string, archived bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET archived = ? WHERE id = ?`, archived, id)
	if err != nil {
		return fmt.Errorf("failed to archive project: %w", err)
	}
	return nil
}

// UpdateProjectActivity updates the last_active_at timestamp to now.
func (s *SQLiteProjectStore) UpdateProjectActivity(ctx context.Context, id string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `UPDATE projects SET last_active_at = ? WHERE id = ?`, now, id)
	if err != nil {
		return fmt.Errorf("failed to update project activity: %w", err)
	}
	return nil
}

// SaveUIState saves per-project switch state (open files + selected session).
func (s *SQLiteProjectStore) SaveUIState(ctx context.Context, state ProjectUIState) error {
	openTabsJSON, err := json.Marshal(state.OpenTabs)
	if err != nil {
		return fmt.Errorf("failed to marshal open tabs: %w", err)
	}

	updatedAt := state.UpdatedAt
	if updatedAt == "" {
		updatedAt = time.Now().UTC().Format(time.RFC3339)
	}

	_, err = s.db.ExecContext(ctx, `
		INSERT INTO project_ui_state (project_id, saved_session_id, open_tabs, active_file, active_sdd, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET
			saved_session_id = excluded.saved_session_id,
			open_tabs = excluded.open_tabs,
			active_file = excluded.active_file,
			updated_at = excluded.updated_at`,
		state.ProjectID, state.SavedSessionID, string(openTabsJSON), state.ActiveFile, state.ActiveSDD, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save project UI state: %w", err)
	}
	return nil
}

// LoadUIState loads per-project switch state. Returns nil if not found.
func (s *SQLiteProjectStore) LoadUIState(ctx context.Context, projectID string) (*ProjectUIState, error) {
	var state ProjectUIState
	var openTabsJSON string
	err := s.db.QueryRowContext(ctx, `
		SELECT project_id, COALESCE(saved_session_id, ''), COALESCE(open_tabs, '[]'), COALESCE(active_file, ''), COALESCE(active_sdd, ''), updated_at
		FROM project_ui_state
		WHERE project_id = ?`,
		projectID,
	).Scan(&state.ProjectID, &state.SavedSessionID, &openTabsJSON, &state.ActiveFile, &state.ActiveSDD, &state.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load project UI state: %w", err)
	}

	if err := json.Unmarshal([]byte(openTabsJSON), &state.OpenTabs); err != nil {
		return nil, fmt.Errorf("failed to unmarshal project open tabs: %w", err)
	}
	if state.OpenTabs == nil {
		state.OpenTabs = []string{}
	}

	return &state, nil
}

// SaveSavedSessionID updates ONLY saved_session_id, preserving any persisted
// open_tabs/active_file; with no row yet it inserts one with empty tabs.
func (s *SQLiteProjectStore) SaveSavedSessionID(ctx context.Context, projectID, sessionID string) error {
	updatedAt := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_ui_state (project_id, saved_session_id, open_tabs, active_file, updated_at)
		VALUES (?, ?, '[]', '', ?)
		ON CONFLICT(project_id) DO UPDATE SET
			saved_session_id = excluded.saved_session_id,
			updated_at = excluded.updated_at`,
		projectID, sessionID, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save project saved session id: %w", err)
	}
	return nil
}

// SaveActiveSDD updates ONLY active_sdd, preserving any persisted
// saved_session_id/open_tabs/active_file; with no row yet it inserts one with
// empty tabs. An empty sddID clears the selection (stored as "").
func (s *SQLiteProjectStore) SaveActiveSDD(ctx context.Context, projectID, sddID string) error {
	updatedAt := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_ui_state (project_id, saved_session_id, open_tabs, active_file, active_sdd, updated_at)
		VALUES (?, '', '[]', '', ?, ?)
		ON CONFLICT(project_id) DO UPDATE SET
			active_sdd = excluded.active_sdd,
			updated_at = excluded.updated_at`,
		projectID, sddID, updatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save project active SDD: %w", err)
	}
	return nil
}

// LoadActiveSDD returns the persisted active SDD framework id for a project,
// "" when the project has no UI-state row or no selection.
func (s *SQLiteProjectStore) LoadActiveSDD(ctx context.Context, projectID string) (string, error) {
	var sddID string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(active_sdd, '')
		FROM project_ui_state
		WHERE project_id = ?`,
		projectID,
	).Scan(&sddID)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to load project active SDD: %w", err)
	}
	return sddID, nil
}

// SaveAppState upserts an app-level key-value pair into the app_state table.
func (s *SQLiteProjectStore) SaveAppState(ctx context.Context, key, value string) error {
	if key == "" {
		return errors.New("app state key is required")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO app_state (key, value)
		VALUES (?, ?)
		ON CONFLICT(key) DO UPDATE SET
			value = excluded.value`,
		key, value,
	)
	if err != nil {
		return fmt.Errorf("failed to save app state %q: %w", key, err)
	}
	return nil
}

// LoadAppState reads an app-level value from the app_state table. It returns
// an empty string (and no error) when the key has never been written.
func (s *SQLiteProjectStore) LoadAppState(ctx context.Context, key string) (string, error) {
	if key == "" {
		return "", errors.New("app state key is required")
	}
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM app_state WHERE key = ?`, key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to load app state %q: %w", key, err)
	}
	return value, nil
}

// Close is a no-op — the DB lifecycle is managed externally.
func (s *SQLiteProjectStore) Close() error {
	return nil
}

// isUniqueConstraintError reports a SQLite UNIQUE violation (extended code
// 2067) so duplicate work-directory inserts map to ErrWorkDirAlreadyExists.
func isUniqueConstraintError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
	}
	return false
}

// SaveProjectWorkDir inserts a project-scoped record, generating ID/CreatedAt
// when empty. An existing ID is an error (no upsert — mutate via
// UpdateProjectWorkDirDescription).
func (s *SQLiteProjectStore) SaveProjectWorkDir(ctx context.Context, projectID string, rec WorkDirectoryRecord) error {
	if rec.ID == "" {
		rec.ID = uuid.New().String()
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO project_work_directories (id, project_id, path, description, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		rec.ID, projectID, rec.Path, rec.Description, rec.CreatedAt,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return ErrWorkDirAlreadyExists
		}
		return fmt.Errorf("failed to save project work directory: %w", err)
	}
	return nil
}

// ListProjectWorkDirs returns all work directories for a project, ordered by
// creation time (oldest first). Returns an empty (non-nil) slice when none exist.
func (s *SQLiteProjectStore) ListProjectWorkDirs(ctx context.Context, projectID string) ([]WorkDirectoryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, path, description, created_at
		FROM project_work_directories
		WHERE project_id = ?
		ORDER BY created_at ASC`, projectID)
	if err != nil {
		return nil, fmt.Errorf("failed to list project work directories: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var recs []WorkDirectoryRecord
	for rows.Next() {
		var rec WorkDirectoryRecord
		if err := rows.Scan(&rec.ID, &rec.Path, &rec.Description, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan project work directory: %w", err)
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating project work directories: %w", err)
	}
	if recs == nil {
		recs = []WorkDirectoryRecord{}
	}
	return recs, nil
}

// UpdateProjectWorkDirDescription updates a work directory's description;
// projectID is the scope guard — a cross-scope ID cannot touch another
// project's row.
func (s *SQLiteProjectStore) UpdateProjectWorkDirDescription(ctx context.Context, projectID, id, description string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE project_work_directories SET description = ? WHERE id = ? AND project_id = ?`,
		description, id, projectID)
	if err != nil {
		return fmt.Errorf("failed to update project work directory description: %w", err)
	}
	return nil
}

// DeleteProjectWorkDir removes a work directory by ID; projectID is the
// scope guard against cross-scope deletes.
func (s *SQLiteProjectStore) DeleteProjectWorkDir(ctx context.Context, projectID, id string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM project_work_directories WHERE id = ? AND project_id = ?`, id, projectID)
	if err != nil {
		return fmt.Errorf("failed to delete project work directory: %w", err)
	}
	return nil
}
