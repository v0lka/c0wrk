// Package session provides session-scoped event emission and persistence for the desktop UI.
package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core"
	"modernc.org/sqlite"
	sqlite3 "modernc.org/sqlite/lib"
)

// SessionInfo is the public-facing session metadata.
type SessionInfo struct {
	ID                string            `json:"id"`
	ProjectID         string            `json:"project_id"`
	WorkspaceBinding  *WorkspaceBinding `json:"workspace_binding,omitempty"`
	Name              string            `json:"name"`
	CreatedAt         string            `json:"created_at"`     // RFC 3339 formatted timestamp
	LastActiveAt      string            `json:"last_active_at"` // RFC 3339 formatted timestamp
	Archived          bool              `json:"archived"`
	Pinned            bool              `json:"pinned"`
	Active            bool              `json:"active"`
	TotalInputTokens  int               `json:"total_input_tokens"`
	TotalOutputTokens int               `json:"total_output_tokens"`
	Model             string            `json:"model"`
	Family            string            `json:"family"`
	FillPercent       float64           `json:"fill_percent"`
	// HasUnfinishedTask marks a session with an in-progress/paused/failed
	// task (the fork guard); UnfinishedTaskStatus carries which one for the
	// UI. GetUnfinishedTask defines the authoritative status list the SQL
	// subqueries must mirror. See specs/domains/session-lifecycle.md.
	HasUnfinishedTask bool `json:"has_unfinished_task"`
	// UnfinishedTaskStatus is filled only by the session list queries; other
	// readers leave it "".
	UnfinishedTaskStatus string `json:"unfinished_task_status"`
	// Insert-only origin (specs/domains/scheduled-tasks.md). No ID means
	// ordinary; a marked session without the recurring flag is a one-shot.
	ScheduledTaskID        string `json:"scheduled_task_id,omitempty"`
	ScheduledTaskRecurring bool   `json:"scheduled_task_recurring,omitempty"`
}

// ChatMessage represents a stored chat message.
type ChatMessage struct {
	ID               int64            `json:"id"`
	SessionID        string           `json:"session_id"`
	Role             string           `json:"role"` // "user", "assistant", "tool_call", "tool_result", "routing", "eval", "reflection", "error"
	Content          string           `json:"content"`
	ReasoningContent *string          `json:"reasoning_content,omitempty"` // chain-of-thought / reasoning content (DeepSeek)
	ToolCalls        *json.RawMessage `json:"tool_calls,omitempty"`        // JSON-encoded tool calls (for assistant)
	Metadata         json.RawMessage  `json:"metadata"`                    // JSON blob for extra data
	// AnswerID is the durable final-answer identity (ADR-156) stamped on a
	// task's final assistant row: a session's continuations reuse one task
	// row, so each completion mints its own answer id and the presentation
	// layer keys on it. Empty for every non-answer row.
	AnswerID  string `json:"answer_id,omitempty"`
	CreatedAt string `json:"created_at"` // RFC 3339 formatted timestamp
}

// TerminalCommand represents a stored terminal command.
type TerminalCommand struct {
	ID        int64  `json:"id"`
	SessionID string `json:"session_id"`
	Command   string `json:"command"`
	CreatedAt string `json:"created_at"` // RFC 3339 formatted timestamp
}

// SessionBookmark represents a user bookmark pinning a chat event within a
// session. EventKey is the stable DisplayItem key produced by the frontend's
// groupMessages (see frontend/src/lib/chatUtils — getItemKey semantics), so it
// survives history reloads and maps back to the rendered chat item for
// navigation and preview.
type SessionBookmark struct {
	ID        string `json:"id"`
	SessionID string `json:"session_id"`
	EventKey  string `json:"event_key"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"` // RFC 3339 formatted timestamp
}

// SessionStore provides persistent storage for sessions and messages.
type SessionStore interface {
	// Session CRUD
	SaveSession(ctx context.Context, info SessionInfo) error
	// BindSessionWorkspace is the single sanctioned binding mutation for a
	// FRESH session; the freshness guard is atomic in the UPDATE's WHERE
	// (refusal: ErrSessionNotFresh). See specs/domains/session-lifecycle.md.
	BindSessionWorkspace(ctx context.Context, sessionID, projectID string, binding *WorkspaceBinding) error
	LoadSession(ctx context.Context, id string) (*SessionInfo, error)
	ListSessions(ctx context.Context) ([]SessionInfo, error)
	ListSessionsByProject(ctx context.Context, projectID string) ([]SessionInfo, error)
	DeleteSession(ctx context.Context, id string) error
	ArchiveSession(ctx context.Context, id string, archived bool) error
	PinSession(ctx context.Context, id string, pinned bool) error
	RenameSession(ctx context.Context, id, name string) error

	// Token tracking
	UpdateSessionTokens(ctx context.Context, id string, inputTokens, outputTokens int, model, family string, fillPercent float64) error

	// Activity tracking
	UpdateSessionActivity(ctx context.Context, id string) error

	// Message operations
	SaveMessage(ctx context.Context, msg ChatMessage) error
	// ReplaceStepTodoUpdate persists a step_todo_update message with replace
	// semantics (one row per (session, step_id)). See
	// specs/domains/session-lifecycle.md.
	ReplaceStepTodoUpdate(ctx context.Context, sessionID, stepID string, msg ChatMessage) error
	LoadMessages(ctx context.Context, sessionID string) ([]ChatMessage, error)
	// LoadSessionHistory returns the full content history in one unpaginated
	// call. See specs/domains/session-lifecycle.md.
	LoadSessionHistory(ctx context.Context, sessionID string) (messages []ChatMessage, err error)
	DeleteMessages(ctx context.Context, sessionID string) error
	// ResolvePendingMessage marks a HITL message resolved by patching its
	// metadata (most recent match wins). See
	// specs/domains/session-lifecycle.md.
	ResolvePendingMessage(ctx context.Context, sessionID, role, matchField, matchValue string, extra map[string]any) error

	// Terminal command history
	SaveTerminalCommand(ctx context.Context, sessionID, command string) error
	LoadTerminalCommands(ctx context.Context, sessionID string, limit int) ([]TerminalCommand, error)

	// Session-scoped work directories
	SaveSessionWorkDir(ctx context.Context, sessionID string, rec project.WorkDirectoryRecord) error
	ListSessionWorkDirs(ctx context.Context, sessionID string) ([]project.WorkDirectoryRecord, error)
	UpdateSessionWorkDirDescription(ctx context.Context, sessionID, id, description string) error
	DeleteSessionWorkDir(ctx context.Context, sessionID, id string) error

	// Session bookmarks (chat-event bookmarks, isolated per session)
	SaveBookmark(ctx context.Context, b SessionBookmark) (SessionBookmark, error)
	ListBookmarks(ctx context.Context, sessionID string) ([]SessionBookmark, error)
	DeleteBookmark(ctx context.Context, sessionID, id string) error
	RenameBookmark(ctx context.Context, sessionID, id, title string) error

	// Prompt suggestions (ADR-088: generated follow-up prompts offered in the
	// chat input; one active set per (session, kind))
	SavePromptSuggestions(ctx context.Context, suggs []core.PromptSuggestion) ([]core.PromptSuggestion, error)
	ListPromptSuggestions(ctx context.Context, sessionID string) ([]core.PromptSuggestion, error)
	SetPromptSuggestionStatus(ctx context.Context, id, status string) error

	// Answer presentations (ADR-154, ADR-156: the rich answer view; one
	// atomically replaced row per (session, answer))
	SaveAnswerPresentation(ctx context.Context, sessionID string, p core.AnswerPresentation) (*AnswerPresentationRecord, error)
	LoadAnswerPresentations(ctx context.Context, sessionID string) ([]*AnswerPresentationRecord, error)
	// LoadAnswerPresentationByAnswerID is the artifact route's per-answer
	// read (the route carries no session identity).
	LoadAnswerPresentationByAnswerID(ctx context.Context, answerID string) (*AnswerPresentationRecord, error)

	// Lifecycle
	Close() error
}

// SQLiteSessionStore implements SessionStore using SQLite.
type SQLiteSessionStore struct {
	db     *sql.DB
	logger *slog.Logger
}

// log returns the store's logger, falling back to slog.Default().
func (s *SQLiteSessionStore) log() *slog.Logger {
	if s.logger != nil {
		return s.logger
	}
	return slog.Default()
}

// SetLogger sets the logger for the session store.
func (s *SQLiteSessionStore) SetLogger(l *slog.Logger) {
	s.logger = l
}

// NewSQLiteSessionStore wraps an existing *sql.DB and auto-creates tables.
// The caller is responsible for opening the DB and applying pragmas (WAL, foreign_keys).
// The projects table must be created before calling this (sessions has FK to projects).
func NewSQLiteSessionStore(db *sql.DB) (*SQLiteSessionStore, error) {
	store := &SQLiteSessionStore{db: db}

	if err := store.createTables(); err != nil {
		return nil, fmt.Errorf("failed to create tables: %w", err)
	}

	return store, nil
}

// createTables creates the necessary tables and indexes.
func (s *SQLiteSessionStore) createTables() error {
	schema := `
	CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		project_id TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		name TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL,
		last_active_at TIMESTAMP,
		archived BOOLEAN DEFAULT FALSE,
		pinned BOOLEAN DEFAULT FALSE,
		total_input_tokens INTEGER DEFAULT 0,
		total_output_tokens INTEGER DEFAULT 0,
		model TEXT DEFAULT '',
		family TEXT DEFAULT '',
		fill_percent REAL DEFAULT 0,
		scheduled_task_id TEXT NOT NULL DEFAULT '',
		scheduled_task_recurring BOOLEAN NOT NULL DEFAULT FALSE
	);

	CREATE TABLE IF NOT EXISTS session_messages (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		role TEXT NOT NULL,
		content TEXT NOT NULL,
		metadata TEXT DEFAULT '',
		answer_id TEXT NOT NULL DEFAULT '',
		created_at TIMESTAMP NOT NULL
	);

	CREATE INDEX IF NOT EXISTS idx_session_messages_session_id ON session_messages(session_id);
	CREATE INDEX IF NOT EXISTS idx_session_messages_session_role ON session_messages(session_id, role);
	CREATE INDEX IF NOT EXISTS idx_sessions_project_id ON sessions(project_id);
	-- Composite indexes let the effective-activity MAX(created_at) probes in
	-- sessionEffectiveActivitySQL resolve index-only (O(log n) per session)
	-- instead of scanning every row of each session on every list call.
	CREATE INDEX IF NOT EXISTS idx_session_messages_session_created ON session_messages(session_id, created_at);

	CREATE TABLE IF NOT EXISTS tasks (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		original_request TEXT NOT NULL,
		routing_decision TEXT DEFAULT '{}',
		plan TEXT DEFAULT '{}',
		reflections TEXT DEFAULT '[]',
		final_output TEXT DEFAULT '',
		attempt_count INTEGER DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'in_progress',
		created_at TIMESTAMP NOT NULL,
		completed_at TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_tasks_session_id ON tasks(session_id);

	CREATE TABLE IF NOT EXISTS task_steps (
		step_id TEXT NOT NULL,
		task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		summary TEXT DEFAULT '',
		full_output TEXT DEFAULT '',
		error_text TEXT DEFAULT '',
		steps TEXT DEFAULT '[]',
		created_at TIMESTAMP NOT NULL,
		PRIMARY KEY (task_id, step_id)
	);

	CREATE TABLE IF NOT EXISTS task_mcp_mentions (
		task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		server_name TEXT NOT NULL,
		PRIMARY KEY (task_id, server_name)
	);

	CREATE TABLE IF NOT EXISTS task_agent_mentions (
		task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		agent_name TEXT NOT NULL,
		PRIMARY KEY (task_id, agent_name)
	);

	CREATE TABLE IF NOT EXISTS task_facts (
		task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		facts TEXT DEFAULT '[]',
		updated_at TIMESTAMP NOT NULL
	);

	CREATE TABLE IF NOT EXISTS task_attachments (
		task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		attachments TEXT DEFAULT '[]',
		updated_at TIMESTAMP NOT NULL
	);

	CREATE TABLE IF NOT EXISTS task_trajectory (
		task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		steps TEXT NOT NULL,
		updated_at TIMESTAMP NOT NULL
	);

	CREATE TABLE IF NOT EXISTS task_goal_state (
		task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		goal_state TEXT NOT NULL,
		updated_at TIMESTAMP NOT NULL
	);

	-- task_e2s_state mirrors task_goal_state for the E2S (explicit-state)
	-- execution mode: the JSON-marshaled e2s.E2SState (Σ + bookkeeping) of a
	-- task, persisted after every applied state patch so an interrupted run
	-- survives app restart and resumes with the restored Σ. The CREATE TABLE
	-- IF NOT EXISTS is the migration for databases created before E2S existed:
	-- it adds the table on the next open without touching any existing row.
	CREATE TABLE IF NOT EXISTS task_e2s_state (
		task_id TEXT PRIMARY KEY REFERENCES tasks(id) ON DELETE CASCADE,
		e2s_state TEXT NOT NULL,
		updated_at TIMESTAMP NOT NULL
	);

	CREATE TABLE IF NOT EXISTS task_delegations (
		task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		delegation_id TEXT NOT NULL,
		parent_id TEXT DEFAULT '',
		depth INTEGER DEFAULT 0,
		spec TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL,
		PRIMARY KEY (task_id, delegation_id)
	);

	-- task_units is the durable per-unit ledger (core/units). A unit is one
	-- execution unit — a plan step, a delegated subagent, a goal-verification
	-- pass — carrying its kind, topology (parent/depth), lifecycle status, a
	-- rebuild spec and a resume checkpoint. It is keyed by task + namespace +
	-- unit id so a mainline ledger and an isolated ledger (e.g. the goal
	-- verifier) can share one task without their ids colliding. The CREATE
	-- TABLE IF NOT EXISTS is the migration for databases created before the
	-- unit ledger existed: it adds the table on the next open without touching
	-- any existing row (additive only).
	CREATE TABLE IF NOT EXISTS task_units (
		task_id TEXT NOT NULL REFERENCES tasks(id) ON DELETE CASCADE,
		unit_id TEXT NOT NULL,
		namespace TEXT NOT NULL DEFAULT '',
		kind TEXT NOT NULL DEFAULT '',
		parent_id TEXT NOT NULL DEFAULT '',
		depth INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT 'pending',
		spec TEXT NOT NULL DEFAULT '',
		steps TEXT NOT NULL DEFAULT '[]',
		created_at TIMESTAMP NOT NULL,
		updated_at TIMESTAMP NOT NULL,
		PRIMARY KEY (task_id, namespace, unit_id)
	);
	CREATE INDEX IF NOT EXISTS idx_task_units_task_id ON task_units(task_id);

	CREATE TABLE IF NOT EXISTS terminal_commands (
		id INTEGER PRIMARY KEY AUTOINCREMENT,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		command TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_terminal_commands_session_id ON terminal_commands(session_id);
	CREATE INDEX IF NOT EXISTS idx_terminal_commands_session_created ON terminal_commands(session_id, created_at);

	CREATE TABLE IF NOT EXISTS session_work_directories (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		path TEXT NOT NULL,
		description TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_session_work_dirs ON session_work_directories(session_id);
	CREATE UNIQUE INDEX IF NOT EXISTS idx_session_work_dirs_unique ON session_work_directories(session_id, path);

	CREATE TABLE IF NOT EXISTS session_bookmarks (
		id TEXT PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		event_key TEXT NOT NULL,
		title TEXT NOT NULL,
		created_at TIMESTAMP NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_session_bookmarks_session_id ON session_bookmarks(session_id);
	CREATE INDEX IF NOT EXISTS idx_session_bookmarks_session_created ON session_bookmarks(session_id, created_at);


	-- prompt_suggestions holds the generated follow-up prompts (ADR-088) the
	-- chat input offers after a task finishes with outcome full or partial.
	-- One row per suggestion; SavePromptSuggestions replaces the active set of
	-- one (session, kind) atomically (previous active rows → stale, new rows
	-- in), so at most one active set per (session, kind) exists. The CREATE
	-- TABLE IF NOT EXISTS is the additive migration for databases created
	-- before prompt suggestions existed — it adds the table on the next open
	-- without touching any existing row. Session deletion cascades via the FK;
	-- a fork does not copy the rows.
	CREATE TABLE IF NOT EXISTS prompt_suggestions (
		id         TEXT PRIMARY KEY,
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		task_id    TEXT NOT NULL DEFAULT '',
		kind       TEXT NOT NULL CHECK (kind IN ('next_task','goal_advance')),
		text       TEXT NOT NULL,
		status     TEXT NOT NULL DEFAULT 'active'
		           CHECK (status IN ('active','accepted','dismissed','stale')),
		created_at TIMESTAMP NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_prompt_suggestions_session
		ON prompt_suggestions(session_id, status);

	-- answer_presentations holds the rich answer view (ADR-154, re-keyed by
	-- ADR-156): one row per (session, ANSWER) — the composite PK — atomically
	-- replaced by SaveAnswerPresentation on every pass (a Reformat overwrites
	-- the row, never adds a second one). The key is the answer id, NOT the
	-- task id: a session's continuations reuse one task row while each
	-- produces its own final answer, so each final answer owns its artifact.
	-- status records what the pass produced: "generated" (a lint-verified
	-- fragment) or "declined" (category prose, empty html — the fail-safe
	-- outcome of an unparseable response). The category is ALWAYS set; the
	-- html column stays empty on a decline, and a generated row never
	-- persists without its fragment. secondary_categories stores the
	-- SECONDARY marker's category→sections assignments as the strict JSON
	-- array of core.AnswerCategoryAssignment records; the canonical empty is
	-- '[]' — a pass with no secondaries (the missing marker, the prose
	-- decline, the fail-safe fallback) and every pre-migration row all read
	-- back as none. The column sits LAST.
	-- TEXT↔typed conversion happens only at this boundary (category/status
	-- strings, RFC3339 created_at, INTEGER token counts, the secondary
	-- categories' JSON). Session deletion cascades via the FK; a fork does
	-- not copy the rows (the prompt_suggestions contract).
	CREATE TABLE IF NOT EXISTS answer_presentations (
		session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		answer_id     TEXT NOT NULL,
		category      TEXT NOT NULL,
		status        TEXT NOT NULL CHECK (status IN ('generated','declined')),
		html          TEXT NOT NULL DEFAULT '',
		language      TEXT NOT NULL DEFAULT '',
		input_tokens  INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		created_at    TIMESTAMP NOT NULL,
		secondary_categories TEXT NOT NULL DEFAULT '[]',
		PRIMARY KEY (session_id, answer_id)
	);
	CREATE INDEX IF NOT EXISTS idx_answer_presentations_session
		ON answer_presentations(session_id, created_at);

	-- scheduled_tasks holds the user-authored scheduled messages (the
	-- scheduler's frozen sends): one row per task — the message text, the
	-- frozen send params (mentions/model/reasoning/workspace/workdirs/
	-- attachments, an opaque JSON blob), the recurrence rule (JSON) and the
	-- firing bookkeeping (next_run_at/last_run_at, NULL = not scheduled /
	-- never run). single_session marks a task whose every firing reuses one
	-- session instead of minting a fresh one; pinned mirrors the sessions
	-- flag for list ordering. Project deletion cascades via the FK (the
	-- projects row always exists — the No Project pseudo-project is seeded).
	-- The CREATE TABLE IF NOT EXISTS is the additive migration for databases
	-- created before scheduled tasks existed: it adds the table on the next
	-- open without touching any existing row.
	CREATE TABLE IF NOT EXISTS scheduled_tasks (
		id             TEXT PRIMARY KEY,
		project_id     TEXT NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
		name           TEXT NOT NULL,
		message_text   TEXT NOT NULL,
		next_run_at    TIMESTAMP,
		recurrence     TEXT NOT NULL DEFAULT '{}',
		single_session BOOLEAN NOT NULL DEFAULT FALSE,
		params         TEXT NOT NULL DEFAULT '{}',
		pinned         BOOLEAN NOT NULL DEFAULT FALSE,
		created_at     TIMESTAMP NOT NULL,
		last_run_at    TIMESTAMP
	);
	CREATE INDEX IF NOT EXISTS idx_scheduled_tasks_project ON scheduled_tasks(project_id);
	CREATE INDEX IF NOT EXISTS idx_scheduled_tasks_next_run ON scheduled_tasks(next_run_at);

	-- scheduled_task_runs is the per-firing ledger of a scheduled task: one
	-- row per dispatch attempt with the session it landed in (empty when
	-- none was created), the attempt's status and its error text on a
	-- failure. session_id is deliberately NOT a foreign key: a run is
	-- task-owned history and outlives its session's deletion; task deletion
	-- cascades the runs via the FK. The CREATE TABLE IF NOT EXISTS is the
	-- additive migration for databases created before the run ledger
	-- existed (same contract as scheduled_tasks).
	CREATE TABLE IF NOT EXISTS scheduled_task_runs (
		id         TEXT PRIMARY KEY,
		task_id    TEXT NOT NULL REFERENCES scheduled_tasks(id) ON DELETE CASCADE,
		session_id TEXT NOT NULL DEFAULT '',
		started_at TIMESTAMP NOT NULL,
		status     TEXT NOT NULL CHECK (status IN ('dispatched','failed','skipped')),
		error      TEXT NOT NULL DEFAULT ''
	);
	CREATE INDEX IF NOT EXISTS idx_scheduled_task_runs_task ON scheduled_task_runs(task_id, started_at);

	`
	_, err := s.db.ExecContext(context.Background(), schema)
	if err != nil {
		return err
	}

	// Only pre-uniqueness databases can contain duplicate bookmarks.
	ctx := context.Background()
	var indexed bool
	if err := s.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master
		WHERE type='index' AND name='idx_session_bookmarks_session_event')`).Scan(&indexed); err != nil {
		return err
	}
	if !indexed {
		if _, err := s.db.ExecContext(ctx, `
			DELETE FROM session_bookmarks WHERE rowid NOT IN (
				SELECT MIN(rowid) FROM session_bookmarks GROUP BY session_id, event_key
			);
			CREATE UNIQUE INDEX IF NOT EXISTS idx_session_bookmarks_session_event ON session_bookmarks(session_id, event_key);
		`); err != nil {
			return err
		}
	}

	// Migration: add reasoning_content and tool_calls columns for preserving
	// chain-of-thought reasoning and tool call metadata across app restarts.
	for _, col := range []struct {
		name string
		def  string
	}{
		{"reasoning_content", "TEXT"},
		{"tool_calls", "TEXT"},
	} {
		if s.columnExists("session_messages", col.name) {
			continue
		}

		var lastErr error
		for attempt := range 3 {
			_, lastErr = s.db.ExecContext(context.Background(),
				fmt.Sprintf("ALTER TABLE session_messages ADD COLUMN %s %s", col.name, col.def))
			if lastErr == nil {
				break
			}
			if !strings.Contains(lastErr.Error(), "database is locked") {
				break
			}
			if attempt < 2 {
				time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
			}
		}
		if lastErr != nil {
			s.log().Warn("migration ALTER TABLE failed", "table", "session_messages", "column", col.name, "error", lastErr)
		}
	}

	// Migration: add fill_percent column to sessions for persisting the
	// conductor's context-window fill across app restarts.
	if !s.columnExists("sessions", "fill_percent") {
		var lastErr error
		for attempt := range 3 {
			_, lastErr = s.db.ExecContext(context.Background(),
				`ALTER TABLE sessions ADD COLUMN fill_percent REAL DEFAULT 0`)
			if lastErr == nil {
				break
			}
			if !strings.Contains(lastErr.Error(), "database is locked") {
				break
			}
			if attempt < 2 {
				time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
			}
		}
		if lastErr != nil {
			s.log().Warn("migration ALTER TABLE failed", "table", "sessions", "column", "fill_percent", "error", lastErr)
		}
	}

	// Migration: add pinned column to sessions for persisting the pinned flag
	// across app restarts.
	if !s.columnExists("sessions", "pinned") {
		var lastErr error
		for attempt := range 3 {
			_, lastErr = s.db.ExecContext(context.Background(),
				`ALTER TABLE sessions ADD COLUMN pinned BOOLEAN DEFAULT FALSE`)
			if lastErr == nil {
				break
			}
			if !strings.Contains(lastErr.Error(), "database is locked") {
				break
			}
			if attempt < 2 {
				time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
			}
		}
		if lastErr != nil {
			s.log().Warn("migration ALTER TABLE failed", "table", "sessions", "column", "pinned", "error", lastErr)
		}
	}

	// Migration: add the secondary_categories column to answer_presentations
	// for the SECONDARY marker's category→sections assignments. The feature
	// is uncommitted, but a dev database from a prior session may already
	// hold rows under the old schema — the additive ALTER appends the column
	// (matching the CREATE TABLE order) with the canonical '[]' default, so
	// every pre-existing row reads back as no secondaries. NOT NULL with a
	// non-null default is the shape SQLite's ADD COLUMN accepts.
	if !s.columnExists("answer_presentations", "secondary_categories") {
		var lastErr error
		for attempt := range 3 {
			_, lastErr = s.db.ExecContext(context.Background(),
				`ALTER TABLE answer_presentations ADD COLUMN secondary_categories TEXT NOT NULL DEFAULT '[]'`)
			if lastErr == nil {
				break
			}
			if !strings.Contains(lastErr.Error(), "database is locked") {
				break
			}
			if attempt < 2 {
				time.Sleep(time.Duration(attempt+1) * 100 * time.Millisecond)
			}
		}
		if lastErr != nil {
			s.log().Warn("migration ALTER TABLE failed", "table", "answer_presentations", "column", "secondary_categories", "error", lastErr)
		}
	}

	// Migration: add the answer_id column to session_messages (ADR-156 — the
	// durable per-final-answer identity the presentation layer keys on; a
	// continuation reuses one task row but mints its own answer id). The
	// additive ALTER mirrors the CREATE TABLE column order; every existing
	// row reads back with the empty answer_id, which simply has no
	// presentation.
	if !s.columnExists("session_messages", "answer_id") {
		if _, err := s.db.ExecContext(context.Background(),
			`ALTER TABLE session_messages ADD COLUMN answer_id TEXT NOT NULL DEFAULT ''`); err != nil {
			s.log().Warn("migration ALTER TABLE failed", "table", "session_messages", "column", "answer_id", "error", err)
		}
	}
	if _, err := s.db.ExecContext(context.Background(),
		`CREATE INDEX IF NOT EXISTS idx_session_messages_session_answer ON session_messages(session_id, answer_id)`); err != nil {
		s.log().Warn("migration CREATE INDEX failed", "index", "idx_session_messages_session_answer", "error", err)
	}

	// Migration: rebuild answer_presentations when it predates the answer-id
	// key (ADR-156). The old table was keyed by (session, task), which
	// collapsed every continuation's answer into one row; the new key is
	// (session, answer_id). Presentations are regenerable derivatives, so a
	// pre-keying database loses only regenerable rows — the rebuild drops
	// the stale table and recreates it under the current schema.
	if !s.columnExists("answer_presentations", "answer_id") {
		if _, err := s.db.ExecContext(context.Background(), `
			DROP TABLE IF EXISTS answer_presentations;
			CREATE TABLE answer_presentations (
				session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
				answer_id     TEXT NOT NULL,
				category      TEXT NOT NULL,
				status        TEXT NOT NULL CHECK (status IN ('generated','declined')),
				html          TEXT NOT NULL DEFAULT '',
				language      TEXT NOT NULL DEFAULT '',
				input_tokens  INTEGER NOT NULL DEFAULT 0,
				output_tokens INTEGER NOT NULL DEFAULT 0,
				created_at    TIMESTAMP NOT NULL,
				secondary_categories TEXT NOT NULL DEFAULT '[]',
				PRIMARY KEY (session_id, answer_id)
			);
			CREATE INDEX IF NOT EXISTS idx_answer_presentations_session
				ON answer_presentations(session_id, created_at);
			CREATE INDEX IF NOT EXISTS idx_answer_presentations_answer
				ON answer_presentations(answer_id);
		`); err != nil {
			s.log().Warn("migration rebuild of answer_presentations failed", "error", err)
		}
	}

	if _, err := s.db.ExecContext(context.Background(),
		`CREATE INDEX IF NOT EXISTS idx_answer_presentations_answer ON answer_presentations(answer_id)`); err != nil {
		s.log().Warn("migration CREATE INDEX failed", "index", "idx_answer_presentations_answer", "error", err)
	}

	if err := s.migrateScheduledOrigin(ctx); err != nil {
		return fmt.Errorf("migrate scheduled session origin: %w", err)
	}
	if _, err := s.db.ExecContext(context.Background(),
		`CREATE INDEX IF NOT EXISTS idx_sessions_scheduled_task ON sessions(scheduled_task_id)`); err != nil {
		s.log().Warn("migration CREATE INDEX failed", "index", "idx_sessions_scheduled_task", "error", err)
	}

	// Legacy offsets break lexicographic ordering (specs/domains/session-lifecycle.md).
	if err := s.normalizeMessageTimes(ctx); err != nil {
		s.log().Warn("failed to normalize session_messages.created_at to UTC RFC3339", "error", err)
	}

	// Migration: one-shot backfill of session_messages.answer_id for final
	// assistant rows persisted before ADR-156 (runs after the created_at
	// normalization so the ordered scan sees canonical timestamps). Fail-open
	// — a failed backfill leaves the presentation controls absent until a
	// later start succeeds.
	if err := s.migrateAnswerIDs(); err != nil {
		s.log().Warn("answer id backfill migration failed", "error", err)
	}

	if err := s.migrateWorkspaceBindings(); err != nil {
		return err
	}
	return s.migrateSharedManagedWorktrees()
}

// Install tracking and repair existing history atomically. Missing triggers mean
// writes could have escaped tracking, so repeat the covering scan in that case.
func (s *SQLiteSessionStore) normalizeMessageTimes(ctx context.Context) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var tracked bool
	if err := tx.QueryRowContext(ctx, `SELECT count(*) = 3 FROM sqlite_master WHERE
		(type='table' AND name='pending_message_times') OR
		(type='trigger' AND tbl_name='session_messages' AND name IN ('message_time_insert','message_time_update'))`).Scan(&tracked); err != nil {
		return err
	}
	repair := normalizePendingTimesSQL
	if !tracked {
		if _, err := tx.ExecContext(ctx, `
			CREATE TABLE IF NOT EXISTS pending_message_times(id INTEGER PRIMARY KEY);
			CREATE TRIGGER IF NOT EXISTS message_time_insert AFTER INSERT ON session_messages
			WHEN NEW.created_at <> strftime('%Y-%m-%dT%H:%M:%SZ', NEW.created_at)
			BEGIN INSERT INTO pending_message_times VALUES(NEW.id) ON CONFLICT DO NOTHING; END;
			CREATE TRIGGER IF NOT EXISTS message_time_update AFTER UPDATE OF created_at, id ON session_messages
			WHEN NEW.created_at <> strftime('%Y-%m-%dT%H:%M:%SZ', NEW.created_at)
			BEGIN INSERT INTO pending_message_times VALUES(NEW.id) ON CONFLICT DO NOTHING; END;
		`); err != nil {
			return err
		}
		repair = normalizeMessageTimesSQL
	}
	if _, err := tx.ExecContext(ctx, repair); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM pending_message_times`); err != nil {
		return err
	}
	return tx.Commit()
}

// A queued row may have changed again or disappeared before reopen.
const normalizePendingTimesSQL = `
	UPDATE session_messages SET created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at)
	WHERE id IN (SELECT id FROM pending_message_times)
	  AND created_at <> strftime('%Y-%m-%dT%H:%M:%SZ', created_at)
`

const normalizeMessageTimesSQL = `
	UPDATE session_messages
	SET created_at = strftime('%Y-%m-%dT%H:%M:%SZ', created_at)
	WHERE id IN (
		SELECT id FROM session_messages INDEXED BY idx_session_messages_session_created
		WHERE created_at <> strftime('%Y-%m-%dT%H:%M:%SZ', created_at)
	)
`

// columnExists checks whether a column exists in a table using PRAGMA table_info.
func (s *SQLiteSessionStore) columnExists(table, column string) bool {
	rows, err := s.db.QueryContext(context.Background(),
		"SELECT 1 FROM pragma_table_info(?) WHERE name = ?", table, column)
	if err != nil {
		return false
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close pragma rows", "error", cerr)
		}
	}()
	return rows.Next()
}

// SaveSession saves or updates a session.
func (s *SQLiteSessionStore) SaveSession(ctx context.Context, info SessionInfo) error {
	if info.ID == "" {
		return errors.New("session identity is required")
	}
	bindingJSON, err := s.sessionBindingJSON(ctx, info)
	if err != nil {
		return fmt.Errorf("validate session binding: %w", err)
	}
	lastActiveAt := info.LastActiveAt
	if lastActiveAt == "" {
		lastActiveAt = info.CreatedAt
	}
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO sessions (id, project_id, name, created_at, last_active_at, archived, pinned, total_input_tokens, total_output_tokens, model, family, fill_percent, scheduled_task_id, scheduled_task_recurring, workspace_binding)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name = excluded.name,
			last_active_at = excluded.last_active_at,
			archived = excluded.archived,
			pinned = excluded.pinned,
			total_input_tokens = excluded.total_input_tokens,
			total_output_tokens = excluded.total_output_tokens,
			model = excluded.model,
			family = excluded.family,
			fill_percent = excluded.fill_percent
		WHERE sessions.project_id = excluded.project_id
		  AND CASE WHEN sessions.workspace_binding = '' THEN '' ELSE json_extract(sessions.workspace_binding, '$.kind') END
		    = CASE WHEN excluded.workspace_binding = '' THEN '' ELSE json_extract(excluded.workspace_binding, '$.kind') END
		  AND CASE WHEN sessions.workspace_binding = '' THEN '' ELSE COALESCE(json_extract(sessions.workspace_binding, '$.worktree_name'), '') END
		    = CASE WHEN excluded.workspace_binding = '' THEN '' ELSE COALESCE(json_extract(excluded.workspace_binding, '$.worktree_name'), '') END
		  AND CASE WHEN sessions.workspace_binding = '' THEN '' ELSE COALESCE(json_extract(sessions.workspace_binding, '$.branch'), '') END
		    = CASE WHEN excluded.workspace_binding = '' THEN '' ELSE COALESCE(json_extract(excluded.workspace_binding, '$.branch'), '') END`,
		info.ID, info.ProjectID, info.Name, info.CreatedAt, lastActiveAt, info.Archived, info.Pinned, info.TotalInputTokens, info.TotalOutputTokens, info.Model, info.Family, info.FillPercent, info.ScheduledTaskID, info.ScheduledTaskID != "" && info.ScheduledTaskRecurring, bindingJSON,
	)
	if err != nil {
		return fmt.Errorf("failed to save session: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("check saved session: %w", err)
	}
	if changed == 0 {
		return errors.New("session project and workspace binding are immutable")
	}
	return nil
}

// LoadSession loads a session by ID.
func (s *SQLiteSessionStore) LoadSession(ctx context.Context, id string) (*SessionInfo, error) {
	var info SessionInfo
	var rawBinding, projectRoot string
	err := s.db.QueryRowContext(ctx, `
		SELECT id, project_id, name, created_at, COALESCE(last_active_at, created_at), archived, COALESCE(pinned, 0), COALESCE(total_input_tokens, 0), COALESCE(total_output_tokens, 0), COALESCE(model, ''), COALESCE(family, ''), COALESCE(fill_percent, 0), scheduled_task_id, scheduled_task_recurring,
		EXISTS(SELECT 1 FROM tasks WHERE tasks.session_id = sessions.id AND tasks.status IN ('in_progress', 'paused', 'failed')), `+sessionBindingColumns+`
		FROM sessions WHERE id = ?`,
		id,
	).Scan(&info.ID, &info.ProjectID, &info.Name, &info.CreatedAt, &info.LastActiveAt, &info.Archived, &info.Pinned, &info.TotalInputTokens, &info.TotalOutputTokens, &info.Model, &info.Family, &info.FillPercent, &info.ScheduledTaskID, &info.ScheduledTaskRecurring, &info.HasUnfinishedTask, &rawBinding, &projectRoot)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load session: %w", err)
	}

	info.WorkspaceBinding, err = decodeWorkspaceBinding(rawBinding, info.ProjectID, projectRoot)
	if err != nil {
		return nil, fmt.Errorf("invalid stored session binding: %w", err)
	}
	return &info, nil
}

// sessionEffectiveActivitySQL is the shared effective-activity expression of
// the session list queries (newest persisted chat message / terminal command,
// falling back to last_active_at, then created_at). The outer aggregate MAX is
// required because SQLite's scalar max(a, b) returns NULL when any argument is
// NULL. See specs/domains/session-lifecycle.md (§ Session Activity Semantics).
const sessionEffectiveActivitySQL = `COALESCE(
			(SELECT MAX(ts) FROM (
				SELECT MAX(sm.created_at) AS ts FROM session_messages sm WHERE sm.session_id = sessions.id
				UNION ALL
				SELECT MAX(tc.created_at) FROM terminal_commands tc WHERE tc.session_id = sessions.id
			)),
			sessions.last_active_at,
			sessions.created_at
		)`

// sessionListOrderSQL orders session lists by pinned first, then by effective
// activity (newest first), with a deterministic tie-break on created_at DESC,
// id ASC so equal timestamps always yield the same order.
const sessionListOrderSQL = `ORDER BY pinned DESC, effective_activity DESC, created_at DESC, id ASC`

// unfinishedTaskStatusSQL is the scalar companion of the HasUnfinishedTask
// EXISTS-probe: the latest unfinished task's status, or "" when none.
// COALESCE is required — a scalar subquery over zero rows yields NULL, which
// cannot be scanned into a Go string.
const unfinishedTaskStatusSQL = `COALESCE((SELECT tasks.status FROM tasks WHERE tasks.session_id = sessions.id AND tasks.status IN ('in_progress', 'paused', 'failed') ORDER BY tasks.created_at DESC LIMIT 1), '')`

// ListSessions returns all sessions ordered by effective activity (newest
// first); SessionInfo.LastActiveAt carries the computed value and the stored
// column is untouched. See specs/domains/session-lifecycle.md.
func (s *SQLiteSessionStore) ListSessions(ctx context.Context) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, project_id, name, created_at,
		       `+sessionEffectiveActivitySQL+` AS effective_activity,
		       archived,
		       COALESCE(pinned, 0),
		       COALESCE(total_input_tokens, 0),
		       COALESCE(total_output_tokens, 0),
		       COALESCE(model, ''),
		       COALESCE(family, ''),
		       COALESCE(fill_percent, 0),
		       scheduled_task_id, scheduled_task_recurring,
		       EXISTS(SELECT 1 FROM tasks WHERE tasks.session_id = sessions.id AND tasks.status IN ('in_progress', 'paused', 'failed')),
		       `+unfinishedTaskStatusSQL+`, `+sessionBindingColumns+`
		FROM sessions
		`+sessionListOrderSQL)
	if err != nil {
		return nil, fmt.Errorf("failed to list sessions: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var sessions []SessionInfo
	for rows.Next() {
		var info SessionInfo
		var rawBinding, projectRoot string
		if err := rows.Scan(&info.ID, &info.ProjectID, &info.Name, &info.CreatedAt, &info.LastActiveAt, &info.Archived, &info.Pinned, &info.TotalInputTokens, &info.TotalOutputTokens, &info.Model, &info.Family, &info.FillPercent, &info.ScheduledTaskID, &info.ScheduledTaskRecurring, &info.HasUnfinishedTask, &info.UnfinishedTaskStatus, &rawBinding, &projectRoot); err != nil {
			return nil, fmt.Errorf("failed to scan session: %w", err)
		}
		info.WorkspaceBinding, err = decodeWorkspaceBinding(rawBinding, info.ProjectID, projectRoot)
		if err != nil {
			return nil, fmt.Errorf("invalid stored session binding: %w", err)
		}
		sessions = append(sessions, info)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating sessions: %w", err)
	}

	// Return empty slice instead of nil for consistency
	if sessions == nil {
		sessions = []SessionInfo{}
	}

	return sessions, nil
}

// ListSessionsByProject returns all sessions for a given project, ordered by
// effective activity (newest first) — see ListSessions for the definition.
func (s *SQLiteSessionStore) ListSessionsByProject(ctx context.Context, projectID string) ([]SessionInfo, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, project_id, name, created_at,
		       `+sessionEffectiveActivitySQL+` AS effective_activity,
		       archived, COALESCE(pinned, 0), COALESCE(total_input_tokens, 0), COALESCE(total_output_tokens, 0), COALESCE(model, ''), COALESCE(family, ''), COALESCE(fill_percent, 0), scheduled_task_id, scheduled_task_recurring,
		EXISTS(SELECT 1 FROM tasks WHERE tasks.session_id = sessions.id AND tasks.status IN ('in_progress', 'paused', 'failed')),
		`+unfinishedTaskStatusSQL+`, `+sessionBindingColumns+`
		FROM sessions
		WHERE project_id = ?
		`+sessionListOrderSQL, projectID)
	if err != nil {
		return nil, fmt.Errorf("failed to list sessions by project: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var sessions []SessionInfo
	for rows.Next() {
		var info SessionInfo
		var rawBinding, projectRoot string
		if err := rows.Scan(&info.ID, &info.ProjectID, &info.Name, &info.CreatedAt, &info.LastActiveAt, &info.Archived, &info.Pinned, &info.TotalInputTokens, &info.TotalOutputTokens, &info.Model, &info.Family, &info.FillPercent, &info.ScheduledTaskID, &info.ScheduledTaskRecurring, &info.HasUnfinishedTask, &info.UnfinishedTaskStatus, &rawBinding, &projectRoot); err != nil {
			return nil, fmt.Errorf("failed to scan session: %w", err)
		}
		info.WorkspaceBinding, err = decodeWorkspaceBinding(rawBinding, info.ProjectID, projectRoot)
		if err != nil {
			return nil, fmt.Errorf("invalid stored session binding: %w", err)
		}
		sessions = append(sessions, info)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating sessions: %w", err)
	}

	if sessions == nil {
		sessions = []SessionInfo{}
	}
	return sessions, nil
}

// DeleteSession deletes a session and all its messages (cascade).
func (s *SQLiteSessionStore) DeleteSession(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("failed to delete session: %w", err)
	}
	return nil
}

// ArchiveSession sets the archived flag on a session.
func (s *SQLiteSessionStore) ArchiveSession(ctx context.Context, id string, archived bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET archived = ? WHERE id = ?`, archived, id)
	if err != nil {
		return fmt.Errorf("failed to archive session: %w", err)
	}
	return nil
}

// PinSession sets the pinned flag on a session.
func (s *SQLiteSessionStore) PinSession(ctx context.Context, id string, pinned bool) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET pinned = ? WHERE id = ?`, pinned, id)
	if err != nil {
		return fmt.Errorf("failed to pin session: %w", err)
	}
	return nil
}

// RenameSession updates a session's name.
func (s *SQLiteSessionStore) RenameSession(ctx context.Context, id, name string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE sessions SET name = ? WHERE id = ?`, name, id)
	if err != nil {
		return fmt.Errorf("failed to rename session: %w", err)
	}
	return nil
}

// UpdateSessionTokens updates the accumulated token counts, model info, and
// context-window fill percent for a session.
func (s *SQLiteSessionStore) UpdateSessionTokens(ctx context.Context, id string, inputTokens, outputTokens int, model, family string, fillPercent float64) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET total_input_tokens = ?, total_output_tokens = ?, model = ?, family = ?, fill_percent = ? WHERE id = ?`,
		inputTokens, outputTokens, model, family, fillPercent, id,
	)
	if err != nil {
		return fmt.Errorf("failed to update session tokens: %w", err)
	}
	return nil
}

// UpdateSessionActivity updates the last_active_at timestamp for a session.
func (s *SQLiteSessionStore) UpdateSessionActivity(ctx context.Context, id string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		UPDATE sessions SET last_active_at = ? WHERE id = ?`,
		now, id,
	)
	if err != nil {
		return fmt.Errorf("failed to update session activity: %w", err)
	}
	return nil
}

// execer is the minimal exec surface shared by *sql.DB and *sql.Tx, so the
// message INSERT can run inside a transaction (ReplaceStepTodoUpdate) or
// autocommit (SaveMessage) without duplicating the SQL.
type execer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

// insertMessage writes the chat message INSERT through ex. It is the shared
// body of SaveMessage and the transactional ReplaceStepTodoUpdate path.
func (s *SQLiteSessionStore) insertMessage(ctx context.Context, ex execer, msg ChatMessage) error {
	var reasoningVal, toolCallsVal any
	if msg.ReasoningContent != nil {
		reasoningVal = *msg.ReasoningContent
	}
	if msg.ToolCalls != nil && len(*msg.ToolCalls) > 0 {
		toolCallsVal = string(*msg.ToolCalls)
	}
	_, err := ex.ExecContext(ctx, `
		INSERT INTO session_messages (session_id, role, content, reasoning_content, tool_calls, metadata, answer_id, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
		msg.SessionID, msg.Role, msg.Content, reasoningVal, toolCallsVal, string(msg.Metadata), msg.AnswerID, msg.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save message: %w", err)
	}
	return nil
}

// SaveMessage saves a chat message.
func (s *SQLiteSessionStore) SaveMessage(ctx context.Context, msg ChatMessage) error {
	return s.insertMessage(ctx, s.db, msg)
}

// ReplaceStepTodoUpdate persists a step_todo_update message with replace
// semantics (one row per (session, step_id); atomic single transaction).
// Matching runs on metadata.step_id in Go (no JSON1 dependency); an empty
// stepID is a standalone checklist — all such updates collapse onto one row.
// See specs/domains/session-lifecycle.md.
func (s *SQLiteSessionStore) ReplaceStepTodoUpdate(ctx context.Context, sessionID, stepID string, msg ChatMessage) error {
	// BEGIN IMMEDIATE prevents SQLITE_BUSY_SNAPSHOT on a deferred→write
	// upgrade in WAL mode (busy_timeout does NOT retry it): a deferred BEGIN
	// takes only a read snapshot, and a concurrent commit before the first
	// write — the PersistentBlackboard persister is a real concurrent writer
	// — would roll back the replace and drop the row. The raw BEGIN/COMMIT is
	// pinned to one pooled connection (s.db.Conn) so the whole replace runs
	// on the lock-holding connection (mirroring AddTaskReflection).
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire step_todo_update connection: %w", err)
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil {
			s.log().Warn("failed to release step_todo_update connection", "error", cerr)
		}
	}()

	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("failed to begin step_todo_update replace transaction: %w", err)
	}
	//nolint:errcheck // Rollback on error is best-effort.
	defer func() {
		if err != nil {
			conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	rows, err := conn.QueryContext(ctx, `
		SELECT id, metadata FROM session_messages
		WHERE session_id = ? AND role = 'step_todo_update'`,
		sessionID,
	)
	if err != nil {
		return fmt.Errorf("failed to query step_todo_update messages: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close database rows", "error", cerr)
		}
	}()

	var staleIDs []int64
	for rows.Next() {
		var id int64
		var metadataStr string
		if err = rows.Scan(&id, &metadataStr); err != nil {
			return fmt.Errorf("failed to scan step_todo_update message: %w", err)
		}
		var meta map[string]any
		if err = json.Unmarshal([]byte(metadataStr), &meta); err != nil {
			continue
		}
		if v, ok := meta["step_id"].(string); ok && v == stepID {
			staleIDs = append(staleIDs, id)
		}
	}
	if err = rows.Err(); err != nil {
		return fmt.Errorf("error iterating step_todo_update messages: %w", err)
	}
	// Release the read cursor before the DELETEs/INSERT/COMMIT below: the
	// deferred Close above is an idempotent safety net, but the single
	// connection must be free of the open cursor before it writes and commits.
	if cerr := rows.Close(); cerr != nil {
		s.log().Warn("failed to close database rows", "error", cerr)
	}

	for _, id := range staleIDs {
		if _, err = conn.ExecContext(ctx, `DELETE FROM session_messages WHERE id = ?`, id); err != nil {
			return fmt.Errorf("failed to delete stale step_todo_update message: %w", err)
		}
	}

	// Assign to the OUTER err (no :=): the deferred ROLLBACK above observes
	// this variable, so an INSERT failure must land here or the connection is
	// returned to the pool with the BEGIN IMMEDIATE transaction still open.
	if insertErr := s.insertMessage(ctx, conn, msg); insertErr != nil {
		err = insertErr // the deferred ROLLBACK observes the OUTER err variable
		return insertErr
	}

	if _, err = conn.ExecContext(ctx, "COMMIT"); err != nil {
		return fmt.Errorf("failed to commit step_todo_update replace: %w", err)
	}
	return nil
}

// LoadMessages loads all messages ordered by creation time; the auto-increment
// id breaks ties for same-second inserts (order matters — e.g. a compaction
// marker must precede the resumed task's first row).
func (s *SQLiteSessionStore) LoadMessages(ctx context.Context, sessionID string) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, role, content, reasoning_content, tool_calls, metadata, answer_id, created_at
		FROM session_messages
		WHERE session_id = ?
		ORDER BY created_at ASC, id ASC`,
		sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load messages: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var messages []ChatMessage
	for rows.Next() {
		var msg ChatMessage
		var metadataStr string
		var reasoningStr, toolCallsStr sql.NullString
		if err := rows.Scan(&msg.ID, &msg.SessionID, &msg.Role, &msg.Content, &reasoningStr, &toolCallsStr, &metadataStr, &msg.AnswerID, &msg.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan message: %w", err)
		}
		if reasoningStr.Valid && reasoningStr.String != "" {
			v := reasoningStr.String
			msg.ReasoningContent = &v
		}
		if toolCallsStr.Valid && toolCallsStr.String != "" {
			raw := json.RawMessage(toolCallsStr.String)
			msg.ToolCalls = &raw
		}
		if metadataStr != "" {
			msg.Metadata = json.RawMessage(metadataStr)
		} else {
			msg.Metadata = json.RawMessage("{}")
		}
		messages = append(messages, msg)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating messages: %w", err)
	}

	// Return empty slice instead of nil for consistency
	if messages == nil {
		messages = []ChatMessage{}
	}

	return messages, nil
}

// nonContentMessageRolesSQL lists the persisted roles that never produce a
// display item (frontend groupMessages drops both). They are still persisted
// — only the read path drops them.
const nonContentMessageRolesSQL = `('thinking', 'step_done')`

// LoadSessionHistory returns the session's full content history, excluding
// the non-content activity roles; id breaks same-second ties.
//
// DELIBERATE TRADE-OFF — no numeric bound: the former 200/2000 limits were
// removed because plan-timeline restore needs the FULL row set on first
// paint. Re-introducing one must preserve timeline restore, not re-add a
// blind LIMIT. See specs/domains/session-lifecycle.md.
func (s *SQLiteSessionStore) LoadSessionHistory(ctx context.Context, sessionID string) ([]ChatMessage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, role, content, reasoning_content, tool_calls, metadata, answer_id, created_at
		FROM session_messages
		WHERE session_id = ? AND role NOT IN `+nonContentMessageRolesSQL+`
		ORDER BY created_at ASC, id ASC`,
		sessionID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load session history: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close database rows", "error", cerr)
		}
	}()

	messages := []ChatMessage{}
	for rows.Next() {
		var msg ChatMessage
		var metadataStr string
		var reasoningStr, toolCallsStr sql.NullString
		if err := rows.Scan(&msg.ID, &msg.SessionID, &msg.Role, &msg.Content, &reasoningStr, &toolCallsStr, &metadataStr, &msg.AnswerID, &msg.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan message: %w", err)
		}
		if reasoningStr.Valid && reasoningStr.String != "" {
			v := reasoningStr.String
			msg.ReasoningContent = &v
		}
		if toolCallsStr.Valid && toolCallsStr.String != "" {
			raw := json.RawMessage(toolCallsStr.String)
			msg.ToolCalls = &raw
		}
		if metadataStr != "" {
			msg.Metadata = json.RawMessage(metadataStr)
		} else {
			msg.Metadata = json.RawMessage("{}")
		}
		messages = append(messages, msg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating session history: %w", err)
	}
	return messages, nil
}

// DeleteMessages deletes all messages for a session.
func (s *SQLiteSessionStore) DeleteMessages(ctx context.Context, sessionID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM session_messages WHERE session_id = ?`, sessionID)
	if err != nil {
		return fmt.Errorf("failed to delete messages: %w", err)
	}
	return nil
}

// ResolvePendingMessage patches the metadata of the most recent matching
// message; a missing match is a no-op, not an error (the message may never
// have been persisted or may already be resolved). See
// specs/domains/session-lifecycle.md.
func (s *SQLiteSessionStore) ResolvePendingMessage(ctx context.Context, sessionID, role, matchField, matchValue string, extra map[string]any) error {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, metadata FROM session_messages
		WHERE session_id = ? AND role = ?
		ORDER BY created_at DESC`,
		sessionID, role,
	)
	if err != nil {
		return fmt.Errorf("failed to query pending messages: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close database rows", "error", cerr)
		}
	}()

	var targetID int64
	var targetMeta map[string]any
	for rows.Next() {
		var id int64
		var metadataStr string
		if err := rows.Scan(&id, &metadataStr); err != nil {
			return fmt.Errorf("failed to scan message: %w", err)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(metadataStr), &meta); err != nil {
			continue
		}
		if v, ok := meta[matchField].(string); ok && v == matchValue {
			targetID = id
			targetMeta = meta
			break
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("error iterating messages: %w", err)
	}
	// Release the read cursor before the UPDATE so the pool connection is not
	// held through the write; the deferred Close is an idempotent safety net.
	if cerr := rows.Close(); cerr != nil {
		s.log().Warn("failed to close database rows", "error", cerr)
	}

	if targetID == 0 {
		return nil
	}

	for k, v := range extra {
		targetMeta[k] = v
	}
	updated, err := json.Marshal(targetMeta)
	if err != nil {
		return fmt.Errorf("failed to marshal updated metadata: %w", err)
	}

	if _, err := s.db.ExecContext(ctx, `
		UPDATE session_messages SET metadata = ? WHERE id = ?`,
		string(updated), targetID,
	); err != nil {
		return fmt.Errorf("failed to update message metadata: %w", err)
	}
	return nil
}

// SaveTerminalCommand saves a terminal command to the history.
func (s *SQLiteSessionStore) SaveTerminalCommand(ctx context.Context, sessionID, command string) error {
	now := time.Now().UTC().Format(time.RFC3339)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO terminal_commands (session_id, command, created_at)
		VALUES (?, ?, ?)`,
		sessionID, command, now,
	)
	if err != nil {
		return fmt.Errorf("failed to save terminal command: %w", err)
	}
	return nil
}

// LoadTerminalCommands loads the most recent terminal commands for a session.
func (s *SQLiteSessionStore) LoadTerminalCommands(ctx context.Context, sessionID string, limit int) ([]TerminalCommand, error) {
	if limit <= 0 {
		limit = 100
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, command, created_at
		FROM terminal_commands
		WHERE session_id = ?
		ORDER BY created_at DESC
		LIMIT ?`,
		sessionID, limit,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load terminal commands: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var commands []TerminalCommand
	for rows.Next() {
		var cmd TerminalCommand
		if err := rows.Scan(&cmd.ID, &cmd.SessionID, &cmd.Command, &cmd.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan terminal command: %w", err)
		}
		commands = append(commands, cmd)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating terminal commands: %w", err)
	}

	if commands == nil {
		commands = []TerminalCommand{}
	}

	return commands, nil
}

// SaveSessionWorkDir inserts a session-scoped work directory record (UUID and
// timestamp generated when empty; existing ID is an error — no upsert, mutate
// via UpdateSessionWorkDirDescription).
// isUniqueConstraintError reports whether err is a SQLite UNIQUE-constraint
// violation (extended code SQLITE_CONSTRAINT_UNIQUE = 2067). Used to translate
// duplicate (owner, path) inserts into project.ErrWorkDirAlreadyExists.
func isUniqueConstraintError(err error) bool {
	var sqliteErr *sqlite.Error
	if errors.As(err, &sqliteErr) {
		return sqliteErr.Code() == sqlite3.SQLITE_CONSTRAINT_UNIQUE
	}
	return false
}

func (s *SQLiteSessionStore) SaveSessionWorkDir(ctx context.Context, sessionID string, rec project.WorkDirectoryRecord) error {
	if rec.ID == "" {
		rec.ID = uuid.New().String()
	}
	if rec.CreatedAt == "" {
		rec.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO session_work_directories (id, session_id, path, description, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		rec.ID, sessionID, rec.Path, rec.Description, rec.CreatedAt,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return project.ErrWorkDirAlreadyExists
		}
		return fmt.Errorf("failed to save session work directory: %w", err)
	}
	return nil
}

// ListSessionWorkDirs returns all work directories for a session, ordered by
// creation time (oldest first). Returns an empty (non-nil) slice when none exist.
func (s *SQLiteSessionStore) ListSessionWorkDirs(ctx context.Context, sessionID string) ([]project.WorkDirectoryRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, path, description, created_at
		FROM session_work_directories
		WHERE session_id = ?
		ORDER BY created_at ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to list session work directories: %w", err)
	}
	defer func() { _ = rows.Close() }()

	var recs []project.WorkDirectoryRecord
	for rows.Next() {
		var rec project.WorkDirectoryRecord
		if err := rows.Scan(&rec.ID, &rec.Path, &rec.Description, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan session work directory: %w", err)
		}
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating session work directories: %w", err)
	}
	if recs == nil {
		recs = []project.WorkDirectoryRecord{}
	}
	return recs, nil
}

// UpdateSessionWorkDirDescription updates the human-readable description of a
// session-scoped work directory by ID. sessionID is required as a scope guard:
// only a record owned by that session can be mutated.
func (s *SQLiteSessionStore) UpdateSessionWorkDirDescription(ctx context.Context, sessionID, id, description string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE session_work_directories SET description = ? WHERE id = ? AND session_id = ?`,
		description, id, sessionID)
	if err != nil {
		return fmt.Errorf("failed to update session work directory description: %w", err)
	}
	return nil
}

// DeleteSessionWorkDir removes a session-scoped work directory by ID. sessionID
// is required as a scope guard so a cross-scope ID cannot delete another
// session's record.
func (s *SQLiteSessionStore) DeleteSessionWorkDir(ctx context.Context, sessionID, id string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM session_work_directories WHERE id = ? AND session_id = ?`, id, sessionID)
	if err != nil {
		return fmt.Errorf("failed to delete session work directory: %w", err)
	}
	return nil
}

// SaveBookmark inserts a chat-event bookmark and returns the persisted record
// so callers observe the generated ID/CreatedAt without a follow-up read.
func (s *SQLiteSessionStore) SaveBookmark(ctx context.Context, b SessionBookmark) (SessionBookmark, error) {
	if b.ID == "" {
		b.ID = uuid.New().String()
	}
	if b.CreatedAt == "" {
		b.CreatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO session_bookmarks (id, session_id, event_key, title, created_at)
		VALUES (?, ?, ?, ?, ?)`,
		b.ID, b.SessionID, b.EventKey, b.Title, b.CreatedAt,
	)
	if err != nil {
		return SessionBookmark{}, fmt.Errorf("failed to save bookmark: %w", err)
	}
	return b, nil
}

// ListBookmarks returns all bookmarks for a session, ordered by creation time
// (oldest first). Returns an empty (non-nil) slice when none exist.
func (s *SQLiteSessionStore) ListBookmarks(ctx context.Context, sessionID string) ([]SessionBookmark, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, event_key, title, created_at
		FROM session_bookmarks
		WHERE session_id = ?
		ORDER BY created_at ASC, id ASC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to list bookmarks: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var bookmarks []SessionBookmark
	for rows.Next() {
		var b SessionBookmark
		if err := rows.Scan(&b.ID, &b.SessionID, &b.EventKey, &b.Title, &b.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan bookmark: %w", err)
		}
		bookmarks = append(bookmarks, b)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating bookmarks: %w", err)
	}
	if bookmarks == nil {
		bookmarks = []SessionBookmark{}
	}
	return bookmarks, nil
}

// DeleteBookmark removes a bookmark by ID. sessionID is required as a scope
// guard so a cross-scope ID cannot delete another session's bookmark.
func (s *SQLiteSessionStore) DeleteBookmark(ctx context.Context, sessionID, id string) error {
	_, err := s.db.ExecContext(ctx,
		`DELETE FROM session_bookmarks WHERE id = ? AND session_id = ?`, id, sessionID)
	if err != nil {
		return fmt.Errorf("failed to delete bookmark: %w", err)
	}
	return nil
}

// RenameBookmark updates a bookmark's title by ID. sessionID is required as a
// scope guard so a cross-scope ID cannot rename another session's bookmark.
func (s *SQLiteSessionStore) RenameBookmark(ctx context.Context, sessionID, id, title string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE session_bookmarks SET title = ? WHERE id = ? AND session_id = ?`, title, id, sessionID)
	if err != nil {
		return fmt.Errorf("failed to rename bookmark: %w", err)
	}
	return nil
}

// PromptSuggestion rows (ADR-088 D7) hang off their session (delete cascades;
// a fork does not copy them). This store is the persistence boundary: SQLite
// keeps kind/status/created_at as TEXT, so the save path formats and the list
// path parses — callers always see core types. See
// specs/domains/prompt-suggestions.md.

// Lifecycle statuses of a prompt suggestion row (ADR-088 D7).
const (
	SuggestionStatusActive    = "active"    // the set the chat input offers
	SuggestionStatusAccepted  = "accepted"  // terminal outcome reported by the frontend
	SuggestionStatusDismissed = "dismissed" // terminal outcome reported by the frontend
	SuggestionStatusStale     = "stale"     // replaced by a fresher pass; pruned on the next replace
)

// isValidSuggestionKind reports whether kind is one of the two suggestion
// kinds (ADR-088 D1).
func isValidSuggestionKind(kind core.SuggestionKind) bool {
	return kind == core.SuggestionKindNextTask || kind == core.SuggestionKindGoalAdvance
}

// SavePromptSuggestions atomically replaces the active suggestion set of one
// (session, kind): the previous stale generation is deleted, the previous
// active rows are staled, the new rows inserted — at most one active set per
// (session, kind), and terminal accepted/dismissed rows are never touched.
// suggs is one generation pass: same non-empty SessionID, one valid Kind,
// non-empty Texts; an empty set is rejected (the per-pass size cap is the
// caller's contract). IDs are regenerated, Status forced active, CreatedAt
// normalized to one pass timestamp; the returned slice holds the rows as
// persisted. See specs/domains/prompt-suggestions.md.
func (s *SQLiteSessionStore) SavePromptSuggestions(ctx context.Context, suggs []core.PromptSuggestion) ([]core.PromptSuggestion, error) {
	if len(suggs) == 0 {
		return nil, errors.New("prompt suggestion set is empty")
	}
	sessionID := suggs[0].SessionID
	if sessionID == "" {
		return nil, errors.New("session identity is required")
	}
	kind := suggs[0].Kind
	if !isValidSuggestionKind(kind) {
		return nil, fmt.Errorf("invalid prompt suggestion kind %q", string(kind))
	}
	createdAt := suggs[0].CreatedAt
	if createdAt.IsZero() {
		createdAt = time.Now().UTC()
	}
	for i := range suggs {
		if suggs[i].SessionID != sessionID {
			return nil, fmt.Errorf("prompt suggestion set spans sessions: %q vs %q", sessionID, suggs[i].SessionID)
		}
		if suggs[i].Kind != kind {
			return nil, fmt.Errorf("prompt suggestion set spans kinds: %q vs %q", string(kind), string(suggs[i].Kind))
		}
		if strings.TrimSpace(suggs[i].Text) == "" {
			return nil, fmt.Errorf("prompt suggestion %d has empty text", i)
		}
	}

	persisted := make([]core.PromptSuggestion, 0, len(suggs))
	for i := range suggs {
		persisted = append(persisted, core.PromptSuggestion{
			ID:        uuid.NewString(),
			SessionID: sessionID,
			TaskID:    suggs[i].TaskID,
			Kind:      kind,
			Text:      suggs[i].Text,
			Status:    SuggestionStatusActive,
			CreatedAt: createdAt,
		})
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin prompt-suggestion transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// Drop the previous stale generation BEFORE staling the current set, so
	// exactly one stale generation exists per (session, kind).
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM prompt_suggestions
		WHERE session_id = ? AND kind = ? AND status = ?`,
		sessionID, kind, SuggestionStatusStale,
	); err != nil {
		return nil, fmt.Errorf("failed to prune stale prompt suggestions: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE prompt_suggestions SET status = ?
		WHERE session_id = ? AND kind = ? AND status = ?`,
		SuggestionStatusStale, sessionID, kind, SuggestionStatusActive,
	); err != nil {
		return nil, fmt.Errorf("failed to stale previous prompt suggestions: %w", err)
	}
	for i := range persisted {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO prompt_suggestions (id, session_id, task_id, kind, text, status, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`,
			persisted[i].ID, persisted[i].SessionID, persisted[i].TaskID, string(persisted[i].Kind), persisted[i].Text, persisted[i].Status, persisted[i].CreatedAt.UTC().Format(time.RFC3339),
		); err != nil {
			return nil, fmt.Errorf("failed to insert prompt suggestion: %w", err)
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit prompt suggestions: %w", err)
	}
	return persisted, nil
}

// ListPromptSuggestions returns the session's active suggestion set — both
// kinds — newest generation first, insertion order within a generation (the
// order the chat input's cycle keys assume). An unparseable timestamp fails
// the whole read (callers fail open to no suggestions). See
// specs/domains/prompt-suggestions.md.
func (s *SQLiteSessionStore) ListPromptSuggestions(ctx context.Context, sessionID string) ([]core.PromptSuggestion, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, session_id, task_id, kind, text, status, created_at
		FROM prompt_suggestions
		WHERE session_id = ? AND status = ?
		ORDER BY created_at DESC, rowid ASC`, sessionID, SuggestionStatusActive)
	if err != nil {
		return nil, fmt.Errorf("failed to list prompt suggestions: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var suggestions []core.PromptSuggestion
	for rows.Next() {
		var sg core.PromptSuggestion
		var createdAt string
		if err := rows.Scan(&sg.ID, &sg.SessionID, &sg.TaskID, &sg.Kind, &sg.Text, &sg.Status, &createdAt); err != nil {
			return nil, fmt.Errorf("failed to scan prompt suggestion: %w", err)
		}
		parsed, err := time.Parse(time.RFC3339, createdAt)
		if err != nil {
			return nil, fmt.Errorf("failed to parse prompt suggestion created_at %q: %w", createdAt, err)
		}
		sg.CreatedAt = parsed
		suggestions = append(suggestions, sg)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating prompt suggestions: %w", err)
	}
	if suggestions == nil {
		suggestions = []core.PromptSuggestion{}
	}
	return suggestions, nil
}

// SetPromptSuggestionStatus persists a terminal per-row outcome (accepted or
// dismissed), guarded on the row still being active — a stale generation's
// report or an unknown id is a silent no-op, per the fail-open contract.
// See specs/domains/prompt-suggestions.md.
func (s *SQLiteSessionStore) SetPromptSuggestionStatus(ctx context.Context, id, status string) error {
	if status != SuggestionStatusAccepted && status != SuggestionStatusDismissed {
		return fmt.Errorf("invalid prompt suggestion status %q: only accepted or dismissed can be reported", status)
	}
	if _, err := s.db.ExecContext(ctx, `
		UPDATE prompt_suggestions SET status = ?
		WHERE id = ? AND status = ?`,
		status, id, SuggestionStatusActive,
	); err != nil {
		return fmt.Errorf("failed to update prompt suggestion status: %w", err)
	}
	return nil
}

// SaveAnswerPresentation atomically replaces the presentation row of one
// (session, answer) (ADR-154, keyed by ADR-156): a single transaction that
// deletes the pair's previous row and inserts the new pass, so a Reformat
// overwrites in place and at most one row ever exists per pair — idempotent
// by construction (the composite PK backs the same guarantee). The
// delete-then-insert shape (not an in-place upsert) keeps the row's rowid
// fresh, which the list read's recency tie-break uses — the
// SavePromptSuggestions discipline. The store stamps the row identity
// (session_id, created_at) and enforces the fail-closed content floor the
// core lint guarantees upstream: only "generated"/"declined" statuses, a
// decline carries no fragment, a generated row carries one. The secondary
// categories serialize to the row's strict JSON column ('[]' when the pass
// carries none — the decline included); a marshal failure fails the save
// before any write.
// See specs/domains/answer-presentation.md.
func (s *SQLiteSessionStore) SaveAnswerPresentation(ctx context.Context, sessionID string, p core.AnswerPresentation) (*AnswerPresentationRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("answer presentation save: session id is required")
	}
	if strings.TrimSpace(p.AnswerID) == "" {
		return nil, errors.New("answer presentation save: answer id is required")
	}
	switch p.Status {
	case core.AnswerStatusGenerated:
		if strings.TrimSpace(p.HTML) == "" {
			return nil, fmt.Errorf("answer presentation save: generated row for answer %q carries no fragment", p.AnswerID)
		}
	case core.AnswerStatusDeclined:
		if p.HTML != "" {
			return nil, fmt.Errorf("answer presentation save: declined row for answer %q carries a fragment", p.AnswerID)
		}
	default:
		return nil, fmt.Errorf("answer presentation save: invalid status %q", p.Status)
	}

	// Second precision on the wire (the prompt-suggestions TIMESTAMP
	// discipline); recency ordering rides the fresh rowid, so the truncated
	// stored value and the returned record stay identical.
	createdAt := time.Now().UTC().Truncate(time.Second)
	secondaryJSON, err := marshalAnswerSecondaryCategories(p.SecondaryCategories)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to begin answer-presentation transaction: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM answer_presentations
		WHERE session_id = ? AND answer_id = ?`,
		sessionID, p.AnswerID,
	); err != nil {
		return nil, fmt.Errorf("failed to replace the previous answer presentation: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO answer_presentations (session_id, answer_id, category, status, html, language, input_tokens, output_tokens, created_at, secondary_categories)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		sessionID, p.AnswerID, string(p.Category), p.Status, p.HTML, p.Language, p.InputTokens, p.OutputTokens, createdAt.Format(time.RFC3339), secondaryJSON,
	); err != nil {
		return nil, fmt.Errorf("failed to insert the answer presentation: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("failed to commit the answer presentation: %w", err)
	}
	return newAnswerPresentationRecord(sessionID, p, createdAt), nil
}

// LoadAnswerPresentations returns every presentation row of one session,
// newest first (created_at DESC with the fresh rowid as the same-second
// tie-break). The chat maps each row to its final answer by answer_id, so a
// session with several continuations sees each answer's own artifact. An
// unparseable timestamp or secondary_categories JSON fails the whole read
// (callers fail open to no presentations). See
// specs/domains/answer-presentation.md.
func (s *SQLiteSessionStore) LoadAnswerPresentations(ctx context.Context, sessionID string) ([]*AnswerPresentationRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT session_id, answer_id, category, status, html, language, input_tokens, output_tokens, created_at, secondary_categories
		FROM answer_presentations
		WHERE session_id = ?
		ORDER BY created_at DESC, rowid DESC`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("failed to load answer presentations: %w", err)
	}
	defer func() {
		if cerr := rows.Close(); cerr != nil {
			s.log().Warn("failed to close answer presentation rows", "error", cerr)
		}
	}()
	var out []*AnswerPresentationRecord
	for rows.Next() {
		rec, err := scanAnswerPresentation(rows)
		if err != nil {
			return nil, fmt.Errorf("failed to scan answer presentation: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate answer presentations: %w", err)
	}
	return out, nil
}

// LoadAnswerPresentationByAnswerID returns the presentation row of one
// answer id, or nil when no row exists for it. The artifact route
// (/c0wrk-artifact/<answer_id>, backend.AnswerArtifactFragmentLookup)
// carries no session identity, so the lookup is by answer id alone; answer
// ids are minted unique per completion. The created_at DESC + rowid DESC
// recency order makes a pathological duplicate deterministic (the newest
// pass wins). An unparseable timestamp or secondary_categories JSON fails
// the read (the route fails open to 404). See
// specs/domains/answer-presentation.md.
func (s *SQLiteSessionStore) LoadAnswerPresentationByAnswerID(ctx context.Context, answerID string) (*AnswerPresentationRecord, error) {
	if strings.TrimSpace(answerID) == "" {
		return nil, nil
	}
	row := s.db.QueryRowContext(ctx, `
		SELECT session_id, answer_id, category, status, html, language, input_tokens, output_tokens, created_at, secondary_categories
		FROM answer_presentations
		WHERE answer_id = ?
		ORDER BY created_at DESC, rowid DESC
		LIMIT 1`, answerID)
	rec, err := scanAnswerPresentation(row)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to load answer presentation by answer: %w", err)
	}
	return rec, nil
}

// AnnotateLatestAssistantAnswerID stamps the answer id onto the session's
// most recently persisted assistant row. The event persister uses it on the
// task_complete dedup path: the implicit text-only finish already wrote the
// assistant row from assistant_done (which carries no answer id), so the
// completion's answer id is attached to that row afterwards. The write runs
// through the persister's single-writer queue, so the row is guaranteed to
// exist when this executes.
func (s *SQLiteSessionStore) AnnotateLatestAssistantAnswerID(ctx context.Context, sessionID, answerID string) error {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(answerID) == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE session_messages
		SET answer_id = ?
		WHERE id = (
			SELECT id FROM session_messages
			WHERE session_id = ? AND role = 'assistant'
			ORDER BY id DESC
			LIMIT 1
		)`, answerID, sessionID)
	if err != nil {
		return fmt.Errorf("failed to annotate the assistant answer id: %w", err)
	}
	return nil
}

// LoadAnswerTextByAnswerID returns the text of the final answer carrying
// answerID in sessionID, or "" when no such answer row exists. The manual
// presentation pass reads its input through this lookup so the persisted
// finish text stays the sole authority (the renderer never supplies the
// content).
func (s *SQLiteSessionStore) LoadAnswerTextByAnswerID(ctx context.Context, sessionID, answerID string) (string, error) {
	if strings.TrimSpace(sessionID) == "" || strings.TrimSpace(answerID) == "" {
		return "", nil
	}
	var content string
	err := s.db.QueryRowContext(ctx, `
		SELECT content FROM session_messages
		WHERE session_id = ? AND answer_id = ?
		ORDER BY id DESC
		LIMIT 1`, sessionID, answerID).Scan(&content)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", fmt.Errorf("failed to load answer text: %w", err)
	}
	return content, nil
}

// marshalAnswerSecondaryCategories serializes the SECONDARY marker's
// category→sections assignments for the row's TEXT column: the strict JSON
// array of core.AnswerCategoryAssignment records. A pass with no secondaries
// (the missing marker, the prose decline, the fail-safe fallback — nil or
// empty alike) stores the canonical '[]', never "null", so the empty state
// is one value on disk. json.Marshal cannot fail on this shape (string
// fields and []string only) — the error return is the boundary's defensive
// floor, and a save fails closed on it rather than persisting a wrong row.
func marshalAnswerSecondaryCategories(assignments []core.AnswerCategoryAssignment) (string, error) {
	if len(assignments) == 0 {
		return "[]", nil
	}
	b, err := json.Marshal(assignments)
	if err != nil {
		return "", fmt.Errorf("failed to marshal answer presentation secondary categories: %w", err)
	}
	return string(b), nil
}

// unmarshalAnswerSecondaryCategories decodes the row's secondary_categories
// TEXT back into the typed assignments. An unparseable value fails the read
// outright (the created_at discipline: the RPC degrades to "no
// presentation", the artifact route to 404) — a half-decoded row is never
// served. The canonical empty '[]' reads back as nil, the core-canonical
// "no secondaries" shape, so an empty pass round-trips identically (null on
// the wire, never an empty array).
func unmarshalAnswerSecondaryCategories(raw string) ([]core.AnswerCategoryAssignment, error) {
	var assignments []core.AnswerCategoryAssignment
	if err := json.Unmarshal([]byte(raw), &assignments); err != nil {
		return nil, fmt.Errorf("failed to parse answer presentation secondary_categories %q: %w", raw, err)
	}
	if len(assignments) == 0 {
		return nil, nil
	}
	return assignments, nil
}

// scanAnswerPresentation decodes one answer_presentations row from the
// TEXT↔typed boundary: category/status strings, RFC3339 created_at,
// INTEGER token counts, and the secondary categories' JSON array.
func scanAnswerPresentation(row interface{ Scan(dest ...any) error }) (*AnswerPresentationRecord, error) {
	var rec AnswerPresentationRecord
	var category, status, createdAt string
	var answerID, html, language, secondaryJSON string
	var inputTokens, outputTokens int
	if err := row.Scan(&rec.SessionID, &answerID, &category, &status, &html, &language, &inputTokens, &outputTokens, &createdAt, &secondaryJSON); err != nil {
		return nil, err
	}
	parsed, err := time.Parse(time.RFC3339, createdAt)
	if err != nil {
		return nil, fmt.Errorf("failed to parse answer presentation created_at %q: %w", createdAt, err)
	}
	secondary, err := unmarshalAnswerSecondaryCategories(secondaryJSON)
	if err != nil {
		return nil, err
	}
	return newAnswerPresentationRecord(rec.SessionID, core.AnswerPresentation{
		AnswerID:            answerID,
		Category:            core.AnswerCategory(category),
		Status:              status,
		HTML:                html,
		Language:            language,
		InputTokens:         inputTokens,
		OutputTokens:        outputTokens,
		SecondaryCategories: secondary,
	}, parsed), nil
}

// Close is a no-op — the DB lifecycle is managed externally.
func (s *SQLiteSessionStore) Close() error {
	return nil
}

// ---------------------------------------------------------------------------
// Task persistence types
// ---------------------------------------------------------------------------

// TaskRecord represents a persisted task (one per Orchestrator.Handle call).
type TaskRecord struct {
	ID              string          `json:"id"`
	SessionID       string          `json:"session_id"`
	OriginalRequest string          `json:"original_request"`
	RoutingDecision json.RawMessage `json:"routing_decision"`
	Plan            json.RawMessage `json:"plan"`
	Reflections     json.RawMessage `json:"reflections"`
	FinalOutput     string          `json:"final_output"`
	AttemptCount    int             `json:"attempt_count"`
	Status          string          `json:"status"` // "in_progress", "completed", "failed", "cancelled", "paused"
	CreatedAt       time.Time       `json:"created_at"`
	CompletedAt     *time.Time      `json:"completed_at,omitempty"`
}

// TaskStepRecord represents a persisted step result.
type TaskStepRecord struct {
	StepID     string          `json:"step_id"`
	TaskID     string          `json:"task_id"`
	Summary    string          `json:"summary"`
	FullOutput string          `json:"full_output"`
	ErrorText  string          `json:"error_text"`
	Steps      json.RawMessage `json:"steps"` // JSON array of executor steps
	CreatedAt  time.Time       `json:"created_at"`
}

// TaskDelegationRecord represents a persisted delegation spec — everything
// needed to rebuild a subagent after a pause (task text, tools, agent profile,
// mode, deps) plus the re-delegation topology (parent step ID and depth).
type TaskDelegationRecord struct {
	DelegationID string          `json:"delegation_id"`
	TaskID       string          `json:"task_id"`
	ParentID     string          `json:"parent_id"`
	Depth        int             `json:"depth"`
	Spec         json.RawMessage `json:"spec"` // JSON-marshaled tools.DelegationSpec
	CreatedAt    time.Time       `json:"created_at"`
}

// TaskUnitRecord is a persisted durable unit (core/units.UnitRecord);
// namespace keeps a mainline and an isolated (goal-verifier) ledger from
// colliding on unit ids. See specs/domains/orchestration/delegation.md.
type TaskUnitRecord struct {
	TaskID    string          `json:"task_id"`
	UnitID    string          `json:"unit_id"`
	Namespace string          `json:"namespace"`
	Kind      string          `json:"kind"`
	ParentID  string          `json:"parent_id"`
	Depth     int             `json:"depth"`
	Status    string          `json:"status"`
	Spec      json.RawMessage `json:"spec"`
	Steps     json.RawMessage `json:"steps"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

// ---------------------------------------------------------------------------
// TaskStore interface
// ---------------------------------------------------------------------------

// TaskStore provides persistent storage for orchestration tasks and step results.
type TaskStore interface {
	// SaveMCPMentions atomically unions server names into the task's durable intent.
	SaveMCPMentions(ctx context.Context, taskID string, names []string) error
	// LoadMCPMentions returns names ordered by server name, including empty legacy state.
	LoadMCPMentions(ctx context.Context, taskID string) ([]string, error)
	// SaveAgentMentions replaces the subagents the task's latest request
	// /-mentioned (empty clears them), so a resume re-applies them.
	SaveAgentMentions(ctx context.Context, taskID string, names []string) error
	// LoadAgentMentions returns them ordered by name; legacy tasks load empty.
	LoadAgentMentions(ctx context.Context, taskID string) ([]string, error)
	SaveTask(ctx context.Context, task TaskRecord) error
	UpdateTaskPlan(ctx context.Context, taskID string, plan json.RawMessage) error
	UpdateTaskRouting(ctx context.Context, taskID string, routing json.RawMessage) error
	SaveTaskStep(ctx context.Context, taskID string, step TaskStepRecord) error
	AddTaskReflection(ctx context.Context, taskID string, reflectionJSON json.RawMessage) error
	CompleteTask(ctx context.Context, taskID, finalOutput string, attemptCount int) error
	FailTask(ctx context.Context, taskID string) error
	CancelTask(ctx context.Context, taskID string) error
	// PauseTask marks an in-progress task as paused so it survives app restart
	// as a resumable checkpoint (GetUnfinishedTask matches the paused status).
	PauseTask(ctx context.Context, taskID string) error
	LoadTask(ctx context.Context, taskID string) (*TaskRecord, error)
	LoadTaskSteps(ctx context.Context, taskID string) ([]TaskStepRecord, error)
	SaveFacts(ctx context.Context, taskID string, factsJSON json.RawMessage) error
	LoadFacts(ctx context.Context, taskID string) (json.RawMessage, error)
	// SaveAttachments inserts or replaces the attachments JSON blob
	// (JSON-marshaled []conductor.Attachment) for a task.
	SaveAttachments(ctx context.Context, taskID string, attachmentsJSON json.RawMessage) error
	// LoadAttachments loads the attachments JSON blob for a task.
	// Returns nil, nil when no attachments have been persisted.
	LoadAttachments(ctx context.Context, taskID string) (json.RawMessage, error)
	// SaveTrajectory inserts or replaces the full Conductor step trajectory
	// (JSON-marshaled []agent.Step) for a task.
	SaveTrajectory(ctx context.Context, taskID string, stepsJSON json.RawMessage) error
	// LoadTrajectory loads the Conductor step trajectory for a task.
	// Returns nil, nil when no trajectory has been persisted.
	LoadTrajectory(ctx context.Context, taskID string) (json.RawMessage, error)
	// SaveGoalState inserts or replaces the goal-loop state
	// (JSON-marshaled goal.GoalState) for a task.
	SaveGoalState(ctx context.Context, taskID string, goalStateJSON json.RawMessage) error
	// LoadGoalState loads the goal-loop state for a task.
	// Returns nil, nil when no goal state has been persisted.
	LoadGoalState(ctx context.Context, taskID string) (json.RawMessage, error)
	// SaveE2SState inserts or replaces the E2S execution state
	// (JSON-marshaled e2s.E2SState) for a task.
	SaveE2SState(ctx context.Context, taskID string, e2sStateJSON json.RawMessage) error
	// LoadE2SState loads the E2S execution state for a task.
	// Returns nil, nil when no E2S state has been persisted.
	LoadE2SState(ctx context.Context, taskID string) (json.RawMessage, error)
	// SaveDelegationSpec inserts or replaces a delegation spec for a task.
	SaveDelegationSpec(ctx context.Context, taskID string, rec TaskDelegationRecord) error
	// LoadDelegationSpecs loads all delegation specs for a task, ordered by
	// creation time. Returns an empty slice when none have been persisted.
	LoadDelegationSpecs(ctx context.Context, taskID string) ([]TaskDelegationRecord, error)
	GetUnfinishedTask(ctx context.Context, sessionID string) (*TaskRecord, error)
	GetLatestTaskID(ctx context.Context, sessionID string) (string, error)
	ReactivateTask(ctx context.Context, taskID string) error
}

// compile-time checks
var _ SessionStore = (*SQLiteSessionStore)(nil)
var _ TaskStore = (*SQLiteSessionStore)(nil)

// ---------------------------------------------------------------------------
// TaskStore implementation on SQLiteSessionStore
// ---------------------------------------------------------------------------

// SaveTask inserts a new task record.
func (s *SQLiteSessionStore) SaveTask(ctx context.Context, task TaskRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO tasks (id, session_id, original_request, routing_decision, plan, reflections, final_output, attempt_count, status, created_at, completed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		task.ID, task.SessionID, task.OriginalRequest,
		string(task.RoutingDecision), string(task.Plan),
		string(task.Reflections),
		task.FinalOutput, task.AttemptCount, task.Status,
		task.CreatedAt, task.CompletedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save task: %w", err)
	}
	return nil
}

// UpdateTaskPlan updates the plan JSON for a task.
func (s *SQLiteSessionStore) UpdateTaskPlan(ctx context.Context, taskID string, plan json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET plan = ? WHERE id = ?`, string(plan), taskID)
	if err != nil {
		return fmt.Errorf("failed to update task plan: %w", err)
	}
	return nil
}

// UpdateTaskRouting updates the routing decision JSON for a task.
func (s *SQLiteSessionStore) UpdateTaskRouting(ctx context.Context, taskID string, routing json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `UPDATE tasks SET routing_decision = ? WHERE id = ?`, string(routing), taskID)
	if err != nil {
		return fmt.Errorf("failed to update task routing: %w", err)
	}
	return nil
}

// SaveTaskStep inserts or replaces a task step record.
func (s *SQLiteSessionStore) SaveTaskStep(ctx context.Context, taskID string, step TaskStepRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_steps (step_id, task_id, summary, full_output, error_text, steps, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		step.StepID, taskID, step.Summary, step.FullOutput, step.ErrorText,
		string(step.Steps), step.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save task step: %w", err)
	}
	return nil
}

// AddTaskReflection appends a reflection JSON object to the task's reflections array.
func (s *SQLiteSessionStore) AddTaskReflection(ctx context.Context, taskID string, reflectionJSON json.RawMessage) error {
	// BEGIN IMMEDIATE prevents SQLITE_BUSY from deferred->write upgrade in WAL mode.
	// The raw BEGIN/COMMIT is pinned to a single pooled connection via s.db.Conn:
	// with a multi-connection pool (see backend.OpenDatabase) a bare
	// ExecContext("BEGIN IMMEDIATE") could run on one connection while the SELECT
	// and UPDATE run on others, splitting the transaction. BEGIN IMMEDIATE (over
	// a deferred *sql.Tx) takes the write lock up front so the follow-up UPDATE
	// cannot fail with SQLITE_BUSY on a deferred->write upgrade.
	conn, err := s.db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("failed to acquire connection: %w", err)
	}
	defer func() {
		if cerr := conn.Close(); cerr != nil {
			s.log().Warn("failed to release task reflection connection", "error", cerr)
		}
	}()

	if _, err = conn.ExecContext(ctx, "BEGIN IMMEDIATE"); err != nil {
		return fmt.Errorf("failed to begin transaction: %w", err)
	}
	//nolint:errcheck // Rollback on error is best-effort.
	defer func() {
		if err != nil {
			conn.ExecContext(context.Background(), "ROLLBACK")
		}
	}()

	// Read current reflections, append, write back.
	var current string
	err = conn.QueryRowContext(ctx, `SELECT reflections FROM tasks WHERE id = ?`, taskID).Scan(&current)
	if err != nil {
		return fmt.Errorf("failed to read task reflections: %w", err)
	}

	var arr []json.RawMessage //nolint:prealloc // dynamic append from JSON unmarshal
	if current != "" && current != "[]" {
		if err = json.Unmarshal([]byte(current), &arr); err != nil {
			return fmt.Errorf("failed to unmarshal task reflections: %w", err)
		}
	}
	arr = append(arr, reflectionJSON)

	updated, mErr := json.Marshal(arr)
	if mErr != nil {
		err = fmt.Errorf("failed to marshal task reflections: %w", mErr)
		return err
	}

	_, err = conn.ExecContext(ctx, `UPDATE tasks SET reflections = ? WHERE id = ?`, string(updated), taskID)
	if err != nil {
		return fmt.Errorf("failed to update task reflections: %w", err)
	}

	_, err = conn.ExecContext(ctx, "COMMIT")
	if err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}
	return nil
}

// CompleteTask marks a task as completed with final output.
func (s *SQLiteSessionStore) CompleteTask(ctx context.Context, taskID, finalOutput string, attemptCount int) error {
	now := time.Now()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = 'completed', final_output = ?, attempt_count = ?, completed_at = ? WHERE id = ?`,
		finalOutput, attemptCount, now, taskID,
	)
	if err != nil {
		return fmt.Errorf("failed to complete task: %w", err)
	}
	return nil
}

// FailTask marks a task as failed.
func (s *SQLiteSessionStore) FailTask(ctx context.Context, taskID string) error {
	now := time.Now()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = 'failed', completed_at = ? WHERE id = ?`,
		now, taskID,
	)
	if err != nil {
		return fmt.Errorf("failed to fail task: %w", err)
	}
	return nil
}

// CancelTask marks a task as cancelled.
func (s *SQLiteSessionStore) CancelTask(ctx context.Context, taskID string) error {
	now := time.Now()
	_, err := s.db.ExecContext(ctx, `
		UPDATE tasks SET status = 'cancelled', completed_at = ? WHERE id = ?`,
		now, taskID,
	)
	if err != nil {
		return fmt.Errorf("failed to cancel task: %w", err)
	}
	return nil
}

// PauseTask marks an in-progress task paused: completed_at is cleared and
// GetUnfinishedTask matches it, so it survives restart as a resumable
// checkpoint.
func (s *SQLiteSessionStore) PauseTask(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = 'paused', completed_at = NULL WHERE id = ?`,
		taskID,
	)
	if err != nil {
		return fmt.Errorf("failed to pause task: %w", err)
	}
	return nil
}

// ReactivateTask reactivates a completed task back to in_progress.
func (s *SQLiteSessionStore) ReactivateTask(ctx context.Context, taskID string) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE tasks SET status = 'in_progress', completed_at = NULL WHERE id = ?`,
		taskID,
	)
	if err != nil {
		return fmt.Errorf("failed to reactivate task: %w", err)
	}
	return nil
}

// LoadTask loads a task by ID. Returns nil, nil if not found.
func (s *SQLiteSessionStore) LoadTask(ctx context.Context, taskID string) (*TaskRecord, error) {
	var task TaskRecord
	var routingDec, plan, reflections string
	var completedAt sql.NullTime

	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, original_request, routing_decision, plan, reflections, final_output, attempt_count, status, created_at, completed_at
		FROM tasks WHERE id = ?`,
		taskID,
	).Scan(&task.ID, &task.SessionID, &task.OriginalRequest,
		&routingDec, &plan, &reflections,
		&task.FinalOutput, &task.AttemptCount, &task.Status,
		&task.CreatedAt, &completedAt,
	)

	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load task: %w", err)
	}

	task.RoutingDecision = json.RawMessage(routingDec)
	task.Plan = json.RawMessage(plan)
	task.Reflections = json.RawMessage(reflections)
	if completedAt.Valid {
		task.CompletedAt = &completedAt.Time
	}

	return &task, nil
}

// LoadTaskSteps loads all step records for a task ordered by creation time.
func (s *SQLiteSessionStore) LoadTaskSteps(ctx context.Context, taskID string) ([]TaskStepRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT step_id, task_id, summary, full_output, error_text, steps, created_at
		FROM task_steps
		WHERE task_id = ?
		ORDER BY created_at ASC`,
		taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load task steps: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var steps []TaskStepRecord
	for rows.Next() {
		var step TaskStepRecord
		var stepsJSON string
		if err := rows.Scan(&step.StepID, &step.TaskID, &step.Summary, &step.FullOutput, &step.ErrorText, &stepsJSON, &step.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan task step: %w", err)
		}
		if stepsJSON != "" {
			step.Steps = json.RawMessage(stepsJSON)
		} else {
			step.Steps = json.RawMessage("[]")
		}
		steps = append(steps, step)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("error iterating task steps: %w", err)
	}

	if steps == nil {
		steps = []TaskStepRecord{}
	}

	return steps, nil
}

// GetUnfinishedTask returns the session's most recent unfinished (in-progress,
// paused, or failed) task, or nil if none.
func (s *SQLiteSessionStore) GetUnfinishedTask(ctx context.Context, sessionID string) (*TaskRecord, error) {
	var task TaskRecord
	var routingDec, plan, reflections string
	var completedAt sql.NullTime

	err := s.db.QueryRowContext(ctx, `
		SELECT id, session_id, original_request, routing_decision, plan, reflections, final_output, attempt_count, status, created_at, completed_at
		FROM tasks
		WHERE session_id = ? AND status IN ('in_progress', 'paused', 'failed')
		ORDER BY created_at DESC LIMIT 1`,
		sessionID,
	).Scan(&task.ID, &task.SessionID, &task.OriginalRequest,
		&routingDec, &plan, &reflections,
		&task.FinalOutput, &task.AttemptCount, &task.Status,
		&task.CreatedAt, &completedAt,
	)

	if err == sql.ErrNoRows {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to get unfinished task: %w", err)
	}

	task.RoutingDecision = json.RawMessage(routingDec)
	task.Plan = json.RawMessage(plan)
	task.Reflections = json.RawMessage(reflections)
	if completedAt.Valid {
		task.CompletedAt = &completedAt.Time
	}

	return &task, nil
}

// GetLatestTaskID returns the ID of the most recent task for a session, regardless of status.
// Returns "", nil if no tasks exist.
func (s *SQLiteSessionStore) GetLatestTaskID(ctx context.Context, sessionID string) (string, error) {
	var taskID string
	err := s.db.QueryRowContext(ctx, `
		SELECT id FROM tasks WHERE session_id = ? ORDER BY created_at DESC LIMIT 1`,
		sessionID,
	).Scan(&taskID)

	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("failed to get latest task ID: %w", err)
	}
	return taskID, nil
}

// SaveFacts inserts or replaces the facts JSON blob for a task.
func (s *SQLiteSessionStore) SaveFacts(ctx context.Context, taskID string, factsJSON json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_facts (task_id, facts, updated_at)
		VALUES (?, ?, ?)`,
		taskID, string(factsJSON), time.Now(),
	)
	if err != nil {
		return fmt.Errorf("failed to save facts: %w", err)
	}
	return nil
}

// LoadFacts loads the facts JSON blob for a task. Returns nil if not found.
func (s *SQLiteSessionStore) LoadFacts(ctx context.Context, taskID string) (json.RawMessage, error) {
	var factsStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT facts FROM task_facts WHERE task_id = ?`, taskID,
	).Scan(&factsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load facts: %w", err)
	}
	if factsStr == "" || factsStr == "[]" {
		return nil, nil
	}
	return json.RawMessage(factsStr), nil
}

// SaveAttachments inserts or replaces the attachments JSON blob for a task.
func (s *SQLiteSessionStore) SaveAttachments(ctx context.Context, taskID string, attachmentsJSON json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_attachments (task_id, attachments, updated_at)
		VALUES (?, ?, ?)`,
		taskID, string(attachmentsJSON), time.Now(),
	)
	if err != nil {
		return fmt.Errorf("failed to save attachments: %w", err)
	}
	return nil
}

// LoadAttachments loads the attachments JSON blob for a task.
// Returns nil, nil when no attachments have been persisted.
func (s *SQLiteSessionStore) LoadAttachments(ctx context.Context, taskID string) (json.RawMessage, error) {
	var attachmentsStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT attachments FROM task_attachments WHERE task_id = ?`, taskID,
	).Scan(&attachmentsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load attachments: %w", err)
	}
	if attachmentsStr == "" || attachmentsStr == "[]" {
		return nil, nil
	}
	return json.RawMessage(attachmentsStr), nil
}

// SaveTrajectory inserts or replaces the full Conductor step trajectory
// (JSON-marshaled []agent.Step) for a task.
func (s *SQLiteSessionStore) SaveTrajectory(ctx context.Context, taskID string, stepsJSON json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_trajectory (task_id, steps, updated_at)
		VALUES (?, ?, ?)`,
		taskID, string(stepsJSON), time.Now(),
	)
	if err != nil {
		return fmt.Errorf("failed to save trajectory: %w", err)
	}
	return nil
}

// LoadTrajectory loads the Conductor step trajectory for a task.
// Returns nil, nil when no trajectory has been persisted.
func (s *SQLiteSessionStore) LoadTrajectory(ctx context.Context, taskID string) (json.RawMessage, error) {
	var stepsStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT steps FROM task_trajectory WHERE task_id = ?`, taskID,
	).Scan(&stepsStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load trajectory: %w", err)
	}
	return json.RawMessage(stepsStr), nil
}

// SaveGoalState inserts or replaces the goal-loop state for a task.
func (s *SQLiteSessionStore) SaveGoalState(ctx context.Context, taskID string, goalStateJSON json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_goal_state (task_id, goal_state, updated_at)
		VALUES (?, ?, ?)`,
		taskID, string(goalStateJSON), time.Now(),
	)
	if err != nil {
		return fmt.Errorf("failed to save goal state: %w", err)
	}
	return nil
}

// LoadGoalState loads the goal-loop state for a task.
// Returns nil, nil when no goal state has been persisted.
func (s *SQLiteSessionStore) LoadGoalState(ctx context.Context, taskID string) (json.RawMessage, error) {
	var goalStateStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT goal_state FROM task_goal_state WHERE task_id = ?`, taskID,
	).Scan(&goalStateStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load goal state: %w", err)
	}
	return json.RawMessage(goalStateStr), nil
}

// SaveE2SState inserts or replaces the E2S execution state for a task.
func (s *SQLiteSessionStore) SaveE2SState(ctx context.Context, taskID string, e2sStateJSON json.RawMessage) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_e2s_state (task_id, e2s_state, updated_at)
		VALUES (?, ?, ?)`,
		taskID, string(e2sStateJSON), time.Now(),
	)
	if err != nil {
		return fmt.Errorf("failed to save e2s state: %w", err)
	}
	return nil
}

// LoadE2SState loads the E2S execution state for a task.
// Returns nil, nil when no E2S state has been persisted.
func (s *SQLiteSessionStore) LoadE2SState(ctx context.Context, taskID string) (json.RawMessage, error) {
	var e2sStateStr string
	err := s.db.QueryRowContext(ctx, `
		SELECT e2s_state FROM task_e2s_state WHERE task_id = ?`, taskID,
	).Scan(&e2sStateStr)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("failed to load e2s state: %w", err)
	}
	return json.RawMessage(e2sStateStr), nil
}

// SaveDelegationSpec inserts or replaces a delegation spec for a task.
func (s *SQLiteSessionStore) SaveDelegationSpec(ctx context.Context, taskID string, rec TaskDelegationRecord) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_delegations (task_id, delegation_id, parent_id, depth, spec, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		taskID, rec.DelegationID, rec.ParentID, rec.Depth, string(rec.Spec), rec.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save delegation spec: %w", err)
	}
	return nil
}

// LoadDelegationSpecs loads all delegation specs for a task in creation
// order. Returns an empty slice when none have been persisted.
func (s *SQLiteSessionStore) LoadDelegationSpecs(ctx context.Context, taskID string) ([]TaskDelegationRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT delegation_id, task_id, parent_id, depth, spec, created_at
		FROM task_delegations WHERE task_id = ? ORDER BY created_at, delegation_id`, taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load delegation specs: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var recs []TaskDelegationRecord
	for rows.Next() {
		var rec TaskDelegationRecord
		var specStr string
		if err := rows.Scan(&rec.DelegationID, &rec.TaskID, &rec.ParentID, &rec.Depth, &specStr, &rec.CreatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan delegation spec: %w", err)
		}
		rec.Spec = json.RawMessage(specStr)
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate delegation specs: %w", err)
	}
	return recs, nil
}

// SaveTaskUnit inserts or replaces a durable unit keyed by task + namespace +
// unit id; an empty checkpoint is coerced to a valid empty JSON array.
func (s *SQLiteSessionStore) SaveTaskUnit(ctx context.Context, rec TaskUnitRecord) error {
	steps := rec.Steps
	if len(steps) == 0 {
		steps = emptyJSONArray
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT OR REPLACE INTO task_units
			(task_id, unit_id, namespace, kind, parent_id, depth, status, spec, steps, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		rec.TaskID, rec.UnitID, rec.Namespace, rec.Kind, rec.ParentID, rec.Depth,
		rec.Status, string(rec.Spec), string(steps), rec.CreatedAt, rec.UpdatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to save task unit: %w", err)
	}
	return nil
}

// SettleTaskUnitStatusIfInFlight transitions a unit ONLY while in flight
// (pending/running), leaving spec/steps/created_at untouched; the bool gives
// concurrent settlers of one abandoned unit exactly one winner. The in-flight
// set mirrors units.UnitStatus.InFlight.
func (s *SQLiteSessionStore) SettleTaskUnitStatusIfInFlight(ctx context.Context, taskID, namespace, unitID, status string) (bool, error) {
	res, err := s.db.ExecContext(ctx, `
		UPDATE task_units SET status = ?, updated_at = ?
		WHERE task_id = ? AND namespace = ? AND unit_id = ? AND status IN ('pending', 'running')`,
		status, time.Now().UTC(), taskID, namespace, unitID,
	)
	if err != nil {
		return false, fmt.Errorf("failed to settle task unit status: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("failed to read task unit settle result: %w", err)
	}
	return n > 0, nil
}

// LoadTaskUnits loads every durable unit persisted under a task, ordered by
// creation time. Returns an empty slice when none have been persisted.
func (s *SQLiteSessionStore) LoadTaskUnits(ctx context.Context, taskID string) ([]TaskUnitRecord, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT task_id, unit_id, namespace, kind, parent_id, depth, status, spec, steps, created_at, updated_at
		FROM task_units WHERE task_id = ? ORDER BY created_at, unit_id`, taskID,
	)
	if err != nil {
		return nil, fmt.Errorf("failed to load task units: %w", err)
	}
	defer func() {
		if err := rows.Close(); err != nil {
			s.log().Warn("failed to close database rows", "error", err)
		}
	}()

	var recs []TaskUnitRecord
	for rows.Next() {
		var rec TaskUnitRecord
		var specStr, stepsStr string
		if err := rows.Scan(&rec.TaskID, &rec.UnitID, &rec.Namespace, &rec.Kind, &rec.ParentID, &rec.Depth,
			&rec.Status, &specStr, &stepsStr, &rec.CreatedAt, &rec.UpdatedAt); err != nil {
			return nil, fmt.Errorf("failed to scan task unit: %w", err)
		}
		rec.Spec = json.RawMessage(specStr)
		rec.Steps = json.RawMessage(stepsStr)
		recs = append(recs, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("failed to iterate task units: %w", err)
	}
	return recs, nil
}
