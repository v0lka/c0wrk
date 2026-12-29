// Package sessionexport implements the experimental session export/import
// archive: a plain ZIP carrying manifest.json, one JSON/JSONL file per
// session-scoped table, and optional images/ and dumps/ subtrees.
//
// The snapshot table set is fork parity (specs/domains/session-lifecycle.md,
// § Session Forking) plus opt-in extras; the archive is untrusted input on
// import and passes the traversal/symlink/size guards of SECURITY.md
// (ASI04/ASI05). Decision record: specs/decisions/143-session-export-import.md.
package sessionexport

import (
	"encoding/json"
	"errors"
)

// SchemaVersion is the archive manifest version this build writes. Import
// refuses a different major version fail-closed and warns on a higher minor.
const SchemaVersion = 1

// SchemaMinor is the forward-compatible minor version this build writes.
// v1.1 added the temp/, plans/, logs/ and workspace/ subtree mirrors and
// their manifest file counts; OpenArchive warns on a higher minor and
// ignores the additions it does not know. Archives from older builds carry
// no minor (0) and open without a warning.
const SchemaMinor = 1

// Archive size/entry caps — the whole-file bound of the "bounded untrusted
// sizes" rule (SECURITY.md, Secure Coding Guidelines); an archive beyond a
// cap is refused as a whole, never partially imported.
const (
	// MaxTotalUncompressed bounds the summed uncompressed size of all entries.
	MaxTotalUncompressed = int64(8) << 30
	// MaxEntryUncompressed bounds a single entry's uncompressed size.
	MaxEntryUncompressed = int64(2) << 30
	// MaxEntries bounds the entry count of one archive.
	MaxEntries = 100_000
	// MaxManifestBytes bounds manifest.json alone (it is parsed before any
	// table entry, so its own cap is tighter than MaxEntryUncompressed).
	MaxManifestBytes = 1 << 20
	// MaxJSONDocBytes bounds a buffered single-document table entry
	// (session.json, review.json) the same way: a row-shaped JSON document
	// is never legitimately near MaxEntryUncompressed, and a crafted entry
	// must not inflate one import's RSS through the read-then-unmarshal
	// double buffer.
	MaxJSONDocBytes = 16 << 20
	// MaxMirrorFileSize bounds ONE mirrored-subtree file, on both sides: the
	// write side refuses a larger source file, the read side bounds one
	// subtree entry's restore. Matched to MaxEntryUncompressed so the
	// archive can carry any entry it is able to restore — mirrored files
	// stream in bounded chunks, so the cap bounds archive size, not memory.
	MaxMirrorFileSize = MaxEntryUncompressed
)

// Errors returned by the archive reader; errors.Is-able sentinels so the RPC
// layer can map them to actionable UI messages.
var (
	// ErrUnsupportedSchema — the manifest's major schema version is unknown
	// to this build; the archive is refused.
	ErrUnsupportedSchema = errors.New("session archive schema version is not supported by this build")
	// ErrSymlinkEntry — an archive entry carries a symlink (or other
	// non-regular) mode; import refuses the whole archive fail-closed.
	ErrSymlinkEntry = errors.New("session archive carries a non-regular file entry")
	// ErrEntryName — an entry path is absolute, escapes its subtree or
	// carries traversal components (zip-slip guard).
	ErrEntryName = errors.New("session archive entry name is not a safe relative path")
	// ErrMalformedManifest — manifest.json is missing, oversized or does not
	// parse into the v1 shape.
	ErrMalformedManifest = errors.New("session archive manifest is missing or malformed")
)

// Archive entry names. Tables are one JSON file (single row/object shape) or
// one JSONL file (one row per line); images/ and dumps/ mirror on-disk
// subtrees byte-for-byte.
const (
	ManifestFileName    = "manifest.json"
	SessionFileName     = "session.json"
	MessagesFileName    = "messages.jsonl"
	TasksFileName       = "tasks.json"
	TaskStepsFileName   = "task_steps.jsonl"
	WorkDirsFileName    = "work_dirs.jsonl"
	TerminalFileName    = "terminal_commands.jsonl"
	BookmarksFileName   = "bookmarks.jsonl"
	SuggestionsFileName = "suggestions.jsonl"
	ReviewFileName      = "review.json"
	ImagesDirName       = "images"
	DumpsDirName        = "dumps"
	TempDirName         = "temp"
	PlansDirName        = "plans"
	LogsDirName         = "logs"
	WorkspaceDirName    = "workspace"
)

// Options selects the optional parts of a snapshot. The fork-parity core
// (messages, tasks + children, work dirs, review) is always exported.
type Options struct {
	IncludeImages      bool `json:"include_images"`
	IncludeTerminal    bool `json:"include_terminal"`
	IncludeBookmarks   bool `json:"include_bookmarks"`
	IncludeSuggestions bool `json:"include_suggestions"`
	IncludeDumps       bool `json:"include_dumps"`
	IncludeTemp        bool `json:"include_temp"`
	IncludePlans       bool `json:"include_plans"`
	IncludeLogs        bool `json:"include_logs"`
	IncludeWorkspace   bool `json:"include_workspace"`
}

// SourceDirs names the on-disk subtrees WriteArchive mirrors into the
// archive, one per mirrored prefix (images/, dumps/, temp/, plans/, logs/,
// workspace/). An empty member simply mirrors nothing — the RPC layer only
// fills the ones the exporting session actually has (e.g. the isolated
// workspace exists for a No Project session, never for a CODE session).
type SourceDirs struct {
	Images    string
	Dumps     string
	Temp      string
	Plans     string
	Logs      string
	Workspace string
}

// AppInfo identifies the producing build; informational only.
type AppInfo struct {
	Version string `json:"version"`
	Commit  string `json:"commit"`
}

// SourceProject names the project the session lived in on the exporting
// machine. Name is the import dialog's preselection key (IDs are
// machine-local and are never matched).
type SourceProject struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// SessionSummary mirrors the session row's display fields for the import
// dialog's summary card.
type SessionSummary struct {
	Name         string `json:"name"`
	CreatedAt    string `json:"created_at"`
	LastActiveAt string `json:"last_active_at"`
	Model        string `json:"model"`
	Family       string `json:"family"`
}

// Manifest is the archive's self-description, parsed before any table entry.
// SchemaMinor carries forward-compatible additions within the same major
// version; an unknown minor warns instead of refusing.
type Manifest struct {
	SchemaVersion int            `json:"schema_version"`
	SchemaMinor   int            `json:"schema_minor,omitempty"`
	App           AppInfo        `json:"app"`
	ExportedAt    string         `json:"exported_at"`
	SourceProject SourceProject  `json:"source_project"`
	Session       SessionSummary `json:"session"`
	Counts        map[string]int `json:"counts"`
	Options       Options        `json:"options"`
}

// SessionRow is the sessions row minus the identity and project columns the
// importer re-mints (ID/ProjectID stay machine-local; created_at and the
// runtime accounting carry over).
type SessionRow struct {
	Name              string          `json:"name"`
	CreatedAt         string          `json:"created_at"`
	LastActiveAt      string          `json:"last_active_at"`
	Archived          bool            `json:"archived"`
	Pinned            bool            `json:"pinned"`
	TotalInputTokens  int             `json:"total_input_tokens"`
	TotalOutputTokens int             `json:"total_output_tokens"`
	Model             string          `json:"model"`
	Family            string          `json:"family"`
	FillPercent       float64         `json:"fill_percent"`
	WorkspaceBinding  json.RawMessage `json:"workspace_binding,omitempty"`
}

// MessageRow is one session_messages row; the autoincrement ID is dropped
// (import mints fresh row ids and records the old→new map for bookmark
// event-key remapping — history-<dbId> keys embed the row id).
type MessageRow struct {
	SourceID         int64           `json:"source_id"`
	Role             string          `json:"role"`
	Content          string          `json:"content"`
	ReasoningContent *string         `json:"reasoning_content,omitempty"`
	ToolCalls        json.RawMessage `json:"tool_calls,omitempty"`
	Metadata         json.RawMessage `json:"metadata"`
	// AnswerID marks a message that is a task's final answer (ADR-156). An
	// archive carries the source's value so an import knows which rows were
	// final answers; the importer mints fresh ids (answer ids are globally
	// unique and the artifact route resolves a presentation by answer id
	// alone). Older archives omit it.
	AnswerID  string `json:"answer_id,omitempty"`
	CreatedAt string `json:"created_at"`
}

// TaskRow is the tasks row minus identity; Status travels verbatim and is
// normalized at import (in_progress → paused, since the import cannot carry
// a live run; an unknown value normalizes to paused with a warning; see
// ADR-143 Decision 3).
type TaskRow struct {
	OriginalRequest string          `json:"original_request"`
	RoutingDecision json.RawMessage `json:"routing_decision,omitempty"`
	Plan            json.RawMessage `json:"plan,omitempty"`
	Reflections     json.RawMessage `json:"reflections,omitempty"`
	FinalOutput     string          `json:"final_output"`
	AttemptCount    int             `json:"attempt_count"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	CompletedAt     *string         `json:"completed_at,omitempty"`
}

// TaskStepRow is one task_steps row; StepID is the stable step identifier
// (composite PK with the task id) and survives verbatim.
type TaskStepRow struct {
	StepID     string          `json:"step_id"`
	Summary    string          `json:"summary"`
	FullOutput string          `json:"full_output"`
	ErrorText  string          `json:"error_text"`
	Steps      json.RawMessage `json:"steps"`
	CreatedAt  string          `json:"created_at"`
}

// JSONRow is a single-JSON-payload task table row (task_facts,
// task_attachments, task_trajectory, task_goal_state, task_e2s_state — all
// PK task_id + payload + updated_at).
type JSONRow struct {
	Payload   json.RawMessage `json:"payload"`
	UpdatedAt string          `json:"updated_at"`
}

// DelegationRow is one task_delegations row; delegation ids and the step ids
// inside Spec survive verbatim (the resume wave correlates through them).
type DelegationRow struct {
	DelegationID string `json:"delegation_id"`
	ParentID     string `json:"parent_id"`
	Depth        int    `json:"depth"`
	Spec         string `json:"spec"`
	CreatedAt    string `json:"created_at"`
}

// WorkDirRow is one session_work_directories row. Paths point at the source
// machine and travel as inert metadata (ADR-143, accepted trade-off).
type WorkDirRow struct {
	Path        string `json:"path"`
	Description string `json:"description"`
	CreatedAt   string `json:"created_at"`
}

// TerminalRow is one terminal_commands row (opt-in).
type TerminalRow struct {
	Command   string `json:"command"`
	CreatedAt string `json:"created_at"`
}

// BookmarkRow is one session_bookmarks row (opt-in). EventKey travels
// verbatim except for the history-<dbId> shape, which import remaps through
// the fresh message row ids.
type BookmarkRow struct {
	EventKey  string `json:"event_key"`
	Title     string `json:"title"`
	CreatedAt string `json:"created_at"`
}

// SuggestionRow is one prompt_suggestions row (opt-in); SourceTaskID is
// remapped onto the fresh task id at import, rows whose task is unknown are
// dropped with a warning.
type SuggestionRow struct {
	SourceTaskID string `json:"source_task_id"`
	Kind         string `json:"kind"`
	Text         string `json:"text"`
	Status       string `json:"status"`
	CreatedAt    string `json:"created_at"`
}

// ReviewSnapshot carries the review buffer (review_state + review_comments)
// as raw field values; import regenerates comment row ids under the fresh
// session exactly like the fork's review clone.
type ReviewSnapshot struct {
	Status    string             `json:"status"`
	UpdatedAt string             `json:"updated_at"`
	HasState  bool               `json:"has_state"`
	Comments  []ReviewCommentRow `json:"comments"`
}

// ReviewCommentRow is one review_comments row minus the session-owned row id.
type ReviewCommentRow struct {
	Kind      string `json:"kind"`
	FilePath  string `json:"file_path,omitempty"`
	HunkID    string `json:"hunk_id,omitempty"`
	Body      string `json:"body"`
	CreatedAt string `json:"created_at"`
}

// TaskSnapshot is one source task plus every dependent row, keyed by the
// source task id so import can remap references (prompt_suggestions.task_id).
type TaskSnapshot struct {
	SourceTaskID string          `json:"source_task_id"`
	Task         TaskRow         `json:"task"`
	Steps        []TaskStepRow   `json:"steps"`
	Facts        *JSONRow        `json:"facts,omitempty"`
	Attachments  *JSONRow        `json:"attachments,omitempty"`
	Trajectory   *JSONRow        `json:"trajectory,omitempty"`
	GoalState    *JSONRow        `json:"goal_state,omitempty"`
	E2SState     *JSONRow        `json:"e2s_state,omitempty"`
	Mentions     []string        `json:"mentions,omitempty"`
	Delegations  []DelegationRow `json:"delegations,omitempty"`
}

// Snapshot is the in-memory session export. Review is nil when the source
// session carries no review state.
type Snapshot struct {
	Manifest    Manifest        `json:"-"`
	Session     SessionRow      `json:"session"`
	Messages    []MessageRow    `json:"messages"`
	Tasks       []TaskSnapshot  `json:"tasks"`
	WorkDirs    []WorkDirRow    `json:"work_dirs"`
	Terminal    []TerminalRow   `json:"terminal,omitempty"`
	Bookmarks   []BookmarkRow   `json:"bookmarks,omitempty"`
	Suggestions []SuggestionRow `json:"suggestions,omitempty"`
	Review      *ReviewSnapshot `json:"review,omitempty"`
}

// RenamedFile reports one restore-side rename: an archive entry whose name
// the restoring platform could not write — a Windows-hostile name (forbidden
// characters, a reserved device name, trailing dots/spaces — see
// sanitizeWindowsEntryName) or a collision with an already-occupied restore
// target — restored under a sanitized, collision-free name instead of being
// skipped. Original and Restored are archive-relative entry names
// (subtree prefix included) so the report is self-describing; Reason names
// every rule that fired, joined with ";".
type RenamedFile struct {
	Original string `json:"original"`
	Restored string `json:"restored"`
	Reason   string `json:"reason"`
}

// ImportResult reports what one archive import produced: the fresh session
// id, the source→fresh task id map, and the source→fresh message row id map
// (bookmark event-key remapping), plus non-fatal warnings surfaced to the UI.
type ImportResult struct {
	SessionID  string            `json:"session_id"`
	TaskIDs    map[string]string `json:"-"`
	MessageIDs map[int64]int64   `json:"-"`
	Warnings   []string          `json:"warnings,omitempty"`
}
