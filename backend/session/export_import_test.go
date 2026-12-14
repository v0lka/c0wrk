package session

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/review"
	"github.com/v0lka/c0wrk/backend/sessionexport"
	"github.com/v0lka/c0wrk/core"
)

// setupTransferStore opens one database carrying the session store, the
// review store and the projects table — the shape an export/import needs.
func setupTransferStore(t *testing.T) (store *SQLiteSessionStore, reviewStore *review.SQLiteReviewStore, ws string, cleanup func()) {
	t.Helper()

	db := openTestDB(t)
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)

	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test session store: %v", err)
	}
	reviewStore, err = review.NewSQLiteReviewStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create test review store: %v", err)
	}

	if err := db.QueryRowContext(context.Background(),
		`SELECT workspace_path FROM projects WHERE id = ?`, testProjectID).Scan(&ws); err != nil {
		_ = db.Close()
		t.Fatalf("read project workspace: %v", err)
	}

	cleanup = func() { _ = db.Close() }
	return store, reviewStore, ws, cleanup
}

// seedSourceSession fills sess-1 with one of every transferable row kind.
func seedSourceSession(ctx context.Context, t *testing.T, store *SQLiteSessionStore, reviewStore *review.SQLiteReviewStore, ws string) {
	t.Helper()

	if err := store.SaveSession(ctx, SessionInfo{
		ID: "sess-1", ProjectID: testProjectID, Name: "Source",
		CreatedAt: "2026-01-02T03:04:05Z", LastActiveAt: "2026-01-02T04:04:05Z",
		TotalInputTokens: 111, TotalOutputTokens: 222, Model: "model-x", Family: "fam",
		FillPercent:      0.25,
		WorkspaceBinding: &WorkspaceBinding{Kind: WorkspaceLocal, WorkspacePath: ws},
	}); err != nil {
		t.Fatalf("save source session: %v", err)
	}

	msgs := []ChatMessage{
		{SessionID: "sess-1", Role: "user", Content: "please do the thing", Metadata: []byte("{}"), CreatedAt: "2026-01-02T03:04:06Z"},
		{SessionID: "sess-1", Role: "assistant", Content: "doing", Metadata: []byte(`{"step_id":"s1"}`), CreatedAt: "2026-01-02T03:04:07Z"},
		{SessionID: "sess-1", Role: "assistant", Content: "done", Metadata: []byte("{}"), CreatedAt: "2026-01-02T03:04:08Z"},
	}
	for i := range msgs {
		if err := store.SaveMessage(ctx, msgs[i]); err != nil {
			t.Fatalf("save source message %d: %v", i, err)
		}
	}

	if err := store.SaveTask(ctx, TaskRecord{
		ID: "task-1", SessionID: "sess-1", OriginalRequest: "do the thing",
		RoutingDecision: []byte(`{"domain":"code","complexity":3}`), Plan: []byte(`{"steps":[{"id":"s1","summary":"do it"}]}`),
		Status: "in_progress", CreatedAt: time.Date(2026, 1, 2, 3, 4, 9, 0, time.UTC),
	}); err != nil {
		t.Fatalf("save source task: %v", err)
	}
	if err := store.SaveTaskStep(ctx, "task-1", TaskStepRecord{
		StepID: "step-1", TaskID: "task-1", Summary: "sum", FullOutput: "full",
		Steps: []byte(`[{"role":"assistant"}]`), CreatedAt: time.Date(2026, 1, 2, 3, 4, 10, 0, time.UTC),
	}); err != nil {
		t.Fatalf("save source step: %v", err)
	}
	if err := store.SaveFacts(ctx, "task-1", []byte(`[{"content":"fact","keywords":["k"]}]`)); err != nil {
		t.Fatalf("save source facts: %v", err)
	}
	if err := store.SaveAttachments(ctx, "task-1", []byte(`[]`)); err != nil {
		t.Fatalf("save source attachments: %v", err)
	}
	if err := store.SaveTrajectory(ctx, "task-1", []byte(`[]`)); err != nil {
		t.Fatalf("save source trajectory: %v", err)
	}
	if err := store.SaveGoalState(ctx, "task-1", []byte(`{"goal":"g"}`)); err != nil {
		t.Fatalf("save source goal state: %v", err)
	}
	if err := store.SaveE2SState(ctx, "task-1", []byte(`{"sigma":{}}`)); err != nil {
		t.Fatalf("save source e2s state: %v", err)
	}
	if err := store.SaveMCPMentions(ctx, "task-1", []string{"github", "files"}); err != nil {
		t.Fatalf("save source mentions: %v", err)
	}
	if err := store.SaveDelegationSpec(ctx, "task-1", TaskDelegationRecord{
		DelegationID: "del-1", TaskID: "task-1", ParentID: "step-1", Depth: 1,
		Spec: []byte(`{"agent":"research"}`), CreatedAt: time.Date(2026, 1, 2, 3, 4, 11, 0, time.UTC),
	}); err != nil {
		t.Fatalf("save source delegation: %v", err)
	}
	if err := store.SaveSessionWorkDir(ctx, "sess-1", project.WorkDirectoryRecord{
		Path: ws, Description: "extra root", CreatedAt: "2026-01-02T03:04:12Z",
	}); err != nil {
		t.Fatalf("save source work dir: %v", err)
	}
	if err := store.SaveTerminalCommand(ctx, "sess-1", "go test ./..."); err != nil {
		t.Fatalf("save source terminal command: %v", err)
	}

	history, err := store.LoadMessages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("load source messages: %v", err)
	}
	if len(history) != 3 {
		t.Fatalf("source message count = %d, want 3", len(history))
	}
	if _, err := store.SaveBookmark(ctx, SessionBookmark{
		SessionID: "sess-1", EventKey: "history-" + strconv.FormatInt(history[0].ID, 10), Title: "pin",
	}); err != nil {
		t.Fatalf("save source bookmark: %v", err)
	}
	if _, err := store.SavePromptSuggestions(ctx, []core.PromptSuggestion{{
		SessionID: "sess-1", TaskID: "task-1", Kind: core.SuggestionKindNextTask, Text: "run the follow-up", Status: "active",
	}}); err != nil {
		t.Fatalf("save source suggestion: %v", err)
	}
	if err := reviewStore.UpsertGeneralComment(ctx, "sess-1", "review note"); err != nil {
		t.Fatalf("save source review comment: %v", err)
	}
	if err := reviewStore.SetReviewStatus(ctx, "sess-1", review.StatusActive); err != nil {
		t.Fatalf("save source review status: %v", err)
	}
}

// exportImportRoundtrip exports sess-1 through a real ZIP and imports it
// back, returning the import result and the parsed archive snapshot.
func exportImportRoundtrip(ctx context.Context, t *testing.T, store *SQLiteSessionStore, reviewStore *review.SQLiteReviewStore, imagesDir, dumpsDir string, opts sessionexport.Options) (*sessionexport.ImportResult, *sessionexport.Snapshot) {
	t.Helper()

	snap, err := store.ExportSnapshot(ctx, "sess-1", opts, func(ctx context.Context, tx *sql.Tx, sessionID string) (*sessionexport.ReviewSnapshot, error) {
		return reviewStore.ExportReviewSnapshotTx(ctx, tx, sessionID)
	})
	if err != nil {
		t.Fatalf("ExportSnapshot: %v", err)
	}
	var buf bytes.Buffer
	if _, warnings, err := sessionexport.WriteArchive(&buf, snap, sessionexport.SourceDirs{Images: imagesDir, Dumps: dumpsDir}); err != nil {
		t.Fatalf("WriteArchive: %v", err)
	} else if len(warnings) != 0 {
		t.Fatalf("unexpected archive warnings: %v", warnings)
	}

	a, err := sessionexport.OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	imported, err := a.Snapshot()
	if err != nil {
		t.Fatalf("archive Snapshot: %v", err)
	}
	if a.Manifest().SourceProject.Name != "Test Project" {
		t.Fatalf("source project name = %q, want Test Project", a.Manifest().SourceProject.Name)
	}

	result, err := store.ImportSnapshot(ctx, imported, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, imported.Review)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	return result, imported
}

// ws2 reads the project workspace path through the store's own helper — the
// same value the import's binding rebind must point at.
func ws2(t *testing.T, store *SQLiteSessionStore) string {
	t.Helper()
	var ws string
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT workspace_path FROM projects WHERE id = ?`, testProjectID).Scan(&ws); err != nil {
		t.Fatalf("read project workspace: %v", err)
	}
	return ws
}

func TestExportImportRoundtrip(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()
	seedSourceSession(ctx, t, store, reviewStore, ws2(t, store))

	images := t.TempDir()
	dumps := t.TempDir()
	opts := sessionexport.Options{
		IncludeImages: true, IncludeTerminal: true, IncludeBookmarks: true,
		IncludeSuggestions: true, IncludeDumps: true,
	}
	result, imported := exportImportRoundtrip(ctx, t, store, reviewStore, images, dumps, opts)

	if result.SessionID == "sess-1" || result.SessionID == "" {
		t.Fatalf("import must mint a fresh session id, got %q", result.SessionID)
	}
	newTaskID, ok := result.TaskIDs["task-1"]
	if !ok || newTaskID == "task-1" {
		t.Fatalf("task id map missing or unmapped: %v", result.TaskIDs)
	}

	// Session row — display fields and timestamps carried over.
	info, err := store.LoadSession(ctx, result.SessionID)
	if err != nil || info == nil {
		t.Fatalf("load imported session: %v", err)
	}
	if info.Name != "Source" || info.ProjectID != testProjectID || info.TotalInputTokens != 111 {
		t.Fatalf("imported session row mismatch: %+v", info)
	}
	if info.CreatedAt != "2026-01-02T03:04:05Z" || info.LastActiveAt != "2026-01-02T04:04:05Z" {
		t.Fatalf("imported timestamps mismatch: %q / %q", info.CreatedAt, info.LastActiveAt)
	}
	if info.WorkspaceBinding == nil || info.WorkspaceBinding.Kind != WorkspaceLocal || info.WorkspaceBinding.WorkspacePath != ws2(t, store) {
		t.Fatalf("imported binding not rebound to the target project: %+v", info.WorkspaceBinding)
	}

	// Messages — same content, fresh row ids, map consistent.
	msgs, err := store.LoadMessages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("load imported messages: %v", err)
	}
	if len(msgs) != 3 {
		t.Fatalf("imported message count = %d, want 3", len(msgs))
	}
	if msgs[0].Content != "please do the thing" {
		t.Fatalf("imported first message mismatch: %+v", msgs[0])
	}
	for i := range msgs {
		if msgs[i].ID == imported.Messages[i].SourceID {
			t.Fatalf("imported message %d reused the source row id %d", i, msgs[i].ID)
		}
		if got := result.MessageIDs[imported.Messages[i].SourceID]; got != msgs[i].ID {
			t.Fatalf("message id map mismatch at %d: %d != %d", i, got, msgs[i].ID)
		}
	}
	// Empty metadata normalized to "{}" by the writer side; the source
	// carried "{}" already — verify it survived verbatim.
	if string(msgs[0].Metadata) != "{}" {
		t.Fatalf("imported metadata mismatch: %s", msgs[0].Metadata)
	}

	// Task state — in_progress normalized to paused and unfinished-visible.
	unfinished, err := store.GetUnfinishedTask(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("GetUnfinishedTask: %v", err)
	}
	if unfinished == nil {
		t.Fatal("imported unfinished task missing")
	}
	if unfinished.ID != newTaskID || unfinished.Status != "paused" {
		t.Fatalf("imported task status mismatch: %s (want paused), id %s", unfinished.Status, unfinished.ID)
	}
	steps, err := store.LoadTaskSteps(ctx, newTaskID)
	if err != nil || len(steps) != 1 || steps[0].StepID != "step-1" {
		t.Fatalf("imported steps mismatch: %v / %v", steps, err)
	}
	facts, err := store.LoadFacts(ctx, newTaskID)
	if err != nil || string(facts) != `[{"content":"fact","keywords":["k"]}]` {
		t.Fatalf("imported facts mismatch: %s / %v", facts, err)
	}
	traj, err := store.LoadTrajectory(ctx, newTaskID)
	if err != nil || string(traj) != `[]` {
		t.Fatalf("imported trajectory mismatch: %s / %v", traj, err)
	}
	goal, err := store.LoadGoalState(ctx, newTaskID)
	if err != nil || string(goal) != `{"goal":"g"}` {
		t.Fatalf("imported goal state mismatch: %s / %v", goal, err)
	}
	e2s, err := store.LoadE2SState(ctx, newTaskID)
	if err != nil || string(e2s) != `{"sigma":{}}` {
		t.Fatalf("imported e2s state mismatch: %s / %v", e2s, err)
	}
	// MCP mentions do NOT import (ADR-143 review #2): a mention row would
	// un-gate a manual-mode server; the intent must be re-issued by the user
	// on this machine. The skip is warned, naming the task and the count.
	mentions, err := store.LoadMCPMentions(ctx, newTaskID)
	if err != nil || len(mentions) != 0 {
		t.Fatalf("MCP mentions must not import, got %v / %v", mentions, err)
	}
	delegations, err := store.LoadDelegationSpecs(ctx, newTaskID)
	if err != nil || len(delegations) != 1 || delegations[0].DelegationID != "del-1" {
		t.Fatalf("imported delegations mismatch: %+v / %v", delegations, err)
	}

	// Fork-parity extras. Work directories do NOT import either (ADR-143
	// review #1): an archive path would become a live tool-containment root.
	workDirs, err := store.ListSessionWorkDirs(ctx, result.SessionID)
	if err != nil || len(workDirs) != 0 {
		t.Fatalf("work directories must not import, got %+v / %v", workDirs, err)
	}
	var mentionWarned, workDirWarned bool
	for _, w := range result.Warnings {
		if strings.Contains(w, "tasks[0] carries 2 MCP server mention(s)") && strings.Contains(w, "NOT imported") {
			mentionWarned = true
		}
		if strings.Contains(w, "1 work directory") && strings.Contains(w, "NOT imported") {
			workDirWarned = true
		}
	}
	if !mentionWarned || !workDirWarned {
		t.Fatalf("skip warnings missing: mention=%v workDirs=%v (warnings: %v)", mentionWarned, workDirWarned, result.Warnings)
	}
	terminal, err := store.LoadTerminalCommands(ctx, result.SessionID, 10)
	if err != nil || len(terminal) != 1 || terminal[0].Command != "go test ./..." {
		t.Fatalf("imported terminal commands mismatch: %+v / %v", terminal, err)
	}

	// Bookmarks — the history-<rowId> key remaps onto the fresh message id.
	bookmarks, err := store.ListBookmarks(ctx, result.SessionID)
	if err != nil || len(bookmarks) != 1 {
		t.Fatalf("imported bookmarks mismatch: %+v / %v", bookmarks, err)
	}
	wantKey := "history-" + strconv.FormatInt(msgs[0].ID, 10)
	if bookmarks[0].EventKey != wantKey {
		t.Fatalf("bookmark key = %q, want %q", bookmarks[0].EventKey, wantKey)
	}

	// Prompt suggestions — the task reference remaps.
	suggestions, err := store.ListPromptSuggestions(ctx, result.SessionID)
	if err != nil || len(suggestions) != 1 {
		t.Fatalf("imported suggestions mismatch: %+v / %v", suggestions, err)
	}
	if suggestions[0].TaskID != newTaskID || suggestions[0].Text != "run the follow-up" {
		t.Fatalf("imported suggestion mismatch: %+v", suggestions[0])
	}

	// Review buffer — status + comment cloned under the fresh session.
	rv, err := reviewStore.GetReview(ctx, result.SessionID)
	if err != nil || rv == nil || rv.Status != review.StatusActive || rv.GeneralComment != "review note" {
		t.Fatalf("imported review mismatch: %+v / %v", rv, err)
	}

	// Re-import — a second independent copy (fresh ids again).
	result2, err := store.ImportSnapshot(ctx, imported, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, imported.Review)
	})
	if err != nil {
		t.Fatalf("second ImportSnapshot: %v", err)
	}
	if result2.SessionID == result.SessionID {
		t.Fatalf("re-import reused session id %s", result2.SessionID)
	}
	both, err := store.ListSessionsByProject(ctx, testProjectID)
	if err != nil {
		t.Fatalf("list sessions: %v", err)
	}
	importedCount := 0
	for _, s := range both {
		if s.ID == result.SessionID || s.ID == result2.SessionID {
			importedCount++
		}
	}
	if importedCount != 2 {
		t.Fatalf("expected both imported sessions listed, got %d", importedCount)
	}
}

// TestImportMessageToolCallsStayText pins the storage-class parity of the
// imported messages' JSON columns: SaveMessage/fork bind tool_calls as TEXT
// (absent → NULL) and reasoning_content as TEXT (*string dereferences; nil →
// NULL), while a raw []byte binding would ride the driver as a BLOB and
// permanently stamp imported rows with typeof()='blob' — diverging them from
// every app-created row in typeof()/IS NULL comparisons forever.
func TestImportMessageToolCallsStayText(t *testing.T) {
	store, _, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	toolCalls := json.RawMessage(`[{"id":"c1","name":"read_file","input":{"path":"a.go"}}]`)
	reasoning := "thinking out loud"
	if err := store.SaveSession(ctx, SessionInfo{
		ID: "sess-cols", ProjectID: testProjectID, Name: "Cols",
		CreatedAt: "2026-01-02T03:04:05Z",
	}); err != nil {
		t.Fatalf("save source session: %v", err)
	}
	if err := store.SaveMessage(ctx, ChatMessage{
		SessionID: "sess-cols", Role: "assistant", Content: "with tools",
		ReasoningContent: &reasoning, ToolCalls: &toolCalls,
		Metadata: json.RawMessage(`{"k":"v"}`), CreatedAt: "2026-01-02T03:04:06Z",
	}); err != nil {
		t.Fatalf("save assistant message: %v", err)
	}
	if err := store.SaveMessage(ctx, ChatMessage{
		SessionID: "sess-cols", Role: "user", Content: "plain",
		Metadata: []byte("{}"), CreatedAt: "2026-01-02T03:04:07Z",
	}); err != nil {
		t.Fatalf("save plain message: %v", err)
	}

	snap, err := store.ExportSnapshot(ctx, "sess-cols", sessionexport.Options{}, nil)
	if err != nil {
		t.Fatalf("ExportSnapshot: %v", err)
	}
	var buf bytes.Buffer
	if _, warnings, err := sessionexport.WriteArchive(&buf, snap, sessionexport.SourceDirs{}); err != nil {
		t.Fatalf("WriteArchive: %v", err)
	} else if len(warnings) != 0 {
		t.Fatalf("unexpected archive warnings: %v", warnings)
	}
	a, err := sessionexport.OpenArchive(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatalf("OpenArchive: %v", err)
	}
	imported, err := a.Snapshot()
	if err != nil {
		t.Fatalf("archive Snapshot: %v", err)
	}
	result, err := store.ImportSnapshot(ctx, imported, testProjectID, ws2(t, store), nil)
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}

	// Storage classes must agree row-for-row with the SaveMessage-written
	// source: tool_calls text when carried and NULL when absent,
	// reasoning_content text on the carrying row, metadata text everywhere.
	rows, err := store.db.QueryContext(ctx, `
		SELECT content, typeof(tool_calls), typeof(reasoning_content), typeof(metadata)
		FROM session_messages WHERE session_id IN (?, ?) ORDER BY created_at, session_id`,
		"sess-cols", result.SessionID)
	if err != nil {
		t.Fatalf("query message storage classes: %v", err)
	}
	defer func() { _ = rows.Close() }()
	type rowClass struct {
		content, toolCalls, reasoning, metadata string
	}
	var got []rowClass
	for rows.Next() {
		var r rowClass
		if err := rows.Scan(&r.content, &r.toolCalls, &r.reasoning, &r.metadata); err != nil {
			t.Fatalf("scan storage classes: %v", err)
		}
		got = append(got, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate storage classes: %v", err)
	}
	// Two source rows + two imported rows, source first (earlier session_id
	// tiebreak not guaranteed) — group by content instead.
	byContent := make(map[string][]rowClass, 4)
	for _, r := range got {
		byContent[r.content] = append(byContent[r.content], r)
	}
	if len(got) != 4 || len(byContent) != 2 {
		t.Fatalf("expected 2 source + 2 imported rows, got %d: %v", len(got), got)
	}
	for _, r := range byContent["with tools"] {
		if r.toolCalls != "text" || r.reasoning != "text" || r.metadata != "text" {
			t.Fatalf("carrying row storage classes = %+v, want all text", r)
		}
	}
	if len(byContent["with tools"]) != 2 {
		t.Fatalf("carrying rows = %d, want source + imported", len(byContent["with tools"]))
	}
	for _, r := range byContent["plain"] {
		if r.toolCalls != "null" {
			t.Fatalf("absent tool_calls must stay NULL like SaveMessage writes, got %+v", r)
		}
		if r.metadata != "text" {
			t.Fatalf("metadata storage class = %q, want text", r.metadata)
		}
	}

	// Value fidelity: the imported assistant message carries the same
	// tool_calls JSON and reasoning text.
	msgs, err := store.LoadMessages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("load imported messages: %v", err)
	}
	if len(msgs) != 2 {
		t.Fatalf("imported message count = %d, want 2", len(msgs))
	}
	if msgs[0].ToolCalls == nil || string(*msgs[0].ToolCalls) != string(toolCalls) {
		t.Fatalf("imported tool_calls mismatch: %v", msgs[0].ToolCalls)
	}
	if msgs[0].ReasoningContent == nil || *msgs[0].ReasoningContent != reasoning {
		t.Fatalf("imported reasoning_content mismatch: %v", msgs[0].ReasoningContent)
	}
	if msgs[1].ToolCalls != nil || msgs[1].ReasoningContent != nil {
		t.Fatalf("absence must read back as nil like SaveMessage rows, got %+v / %+v", msgs[1].ToolCalls, msgs[1].ReasoningContent)
	}
}

// TestImportNormalizesUnknownTaskStatus pins the status-normalization
// contract: in_progress → paused (ADR-143 Decision 3), the known vocabulary
// travels verbatim, and an unknown value normalizes to paused with a warning
// — the row must land in a state the app's task queries understand, never as
// an inert status no flow can resume or finish.
func TestImportNormalizesUnknownTaskStatus(t *testing.T) {
	store, _, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name   string
		status string
		want   string
		warned bool
	}{
		{"in_progress normalizes to paused", "in_progress", "paused", false},
		{"paused travels verbatim", "paused", "paused", false},
		{"failed travels verbatim", "failed", "failed", false},
		{"completed travels verbatim", "completed", "completed", false},
		{"cancelled travels verbatim", "cancelled", "cancelled", false},
		{"unknown normalizes to paused", "actve", "paused", true},
		{"empty normalizes to paused", "", "paused", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{
					Name: "Status import", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
				},
				Tasks: []sessionexport.TaskSnapshot{{
					SourceTaskID: "task-1",
					Task:         sessionexport.TaskRow{OriginalRequest: "r", Status: tc.status, CreatedAt: ts20260102},
				}},
			}
			result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(context.Context, *sql.Tx, string) error {
				return nil
			})
			if err != nil {
				t.Fatalf("ImportSnapshot: %v", err)
			}
			var status string
			if err := store.db.QueryRowContext(ctx,
				`SELECT status FROM tasks WHERE id = ?`, result.TaskIDs["task-1"]).Scan(&status); err != nil {
				t.Fatalf("read imported task status: %v", err)
			}
			if status != tc.want {
				t.Fatalf("imported status = %q, want %q", status, tc.want)
			}
			warned := false
			for _, w := range result.Warnings {
				if strings.Contains(w, `tasks[0].status`) {
					warned = true
				}
			}
			if warned != tc.warned {
				t.Fatalf("status warning present = %v, want %v (warnings: %v)", warned, tc.warned, result.Warnings)
			}
		})
	}
}

func TestImportDropsDanglingReferences(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Hand-built", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Messages: []sessionexport.MessageRow{
			{SourceID: 7, Role: "user", Content: "hi", CreatedAt: "2026-01-02T00:00:01Z"},
		},
		Bookmarks: []sessionexport.BookmarkRow{
			{EventKey: "history-99999", Title: "dangling", CreatedAt: "2026-01-02T00:00:02Z"},
			{EventKey: "routing-1767312000", Title: "stable shape", CreatedAt: "2026-01-02T00:00:03Z"},
		},
		Suggestions: []sessionexport.SuggestionRow{
			{SourceTaskID: "ghost-task", Kind: "next_task", Text: "x", Status: "active", CreatedAt: "2026-01-02T00:00:04Z"},
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}

	bookmarks, err := store.ListBookmarks(ctx, result.SessionID)
	if err != nil || len(bookmarks) != 2 {
		t.Fatalf("bookmarks mismatch: %+v / %v", bookmarks, err)
	}
	if bookmarks[0].EventKey != "history-unmapped-99999" {
		t.Fatalf("dangling bookmark key should be renamed out of the history namespace, got %q", bookmarks[0].EventKey)
	}
	if bookmarks[1].EventKey != "routing-1767312000" {
		t.Fatalf("stable-shape bookmark key must survive verbatim, got %q", bookmarks[1].EventKey)
	}
	warned := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "history-99999") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("dangling bookmark key not warned: %v", result.Warnings)
	}

	suggestions, err := store.ListPromptSuggestions(ctx, result.SessionID)
	if err != nil || len(suggestions) != 0 {
		t.Fatalf("dangling suggestion must be dropped: %+v / %v", suggestions, err)
	}
	warned = false
	for _, w := range result.Warnings {
		if strings.Contains(w, "ghost-task") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("dangling suggestion not warned: %v", result.Warnings)
	}
}

// TestImportSnapshotIntoNoProjectStoresNoBinding pins the CHAT-target
// shape: the No Project pseudo-project hosts CHAT sessions, whose identity
// carries no workspace binding (specs/domains/session-worktrees.md) — a
// local rebind there would fail closed in NormalizeWorkspaceBinding and
// refuse every import into CHAT. The stored shape matches SaveSession's
// CHAT rows: the empty string, which decodeWorkspaceBinding reads back as
// no binding.
func TestImportSnapshotIntoNoProjectStoresNoBinding(t *testing.T) {
	store, _, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()
	// sessionBindingJSON resolves the target project row; the CHAT target
	// carries one like any other project.
	insertTestProject(t, store.db, project.NoProjectID)

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Chat import", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Messages: []sessionexport.MessageRow{
			{SourceID: 1, Role: "user", Content: "hi", CreatedAt: "2026-01-02T00:00:01Z"},
		},
	}
	noopReview := func(context.Context, *sql.Tx, string) error { return nil }
	result, err := store.ImportSnapshot(ctx, snap, project.NoProjectID, "", noopReview)
	if err != nil {
		t.Fatalf("ImportSnapshot into No Project: %v", err)
	}

	var raw sql.NullString
	if err := store.db.QueryRowContext(ctx,
		`SELECT workspace_binding FROM sessions WHERE id = ?`, result.SessionID).Scan(&raw); err != nil {
		t.Fatalf("read imported session row: %v", err)
	}
	if !raw.Valid || raw.String != "" {
		t.Fatalf("CHAT-target binding = valid=%v %q, want the empty string SaveSession writes for CHAT rows", raw.Valid, raw.String)
	}
	info, err := store.LoadSession(ctx, result.SessionID)
	if err != nil || info == nil {
		t.Fatalf("load imported session: %v", err)
	}
	if info.ProjectID != project.NoProjectID || info.WorkspaceBinding != nil {
		t.Fatalf("imported CHAT session mismatch: project %q binding %+v", info.ProjectID, info.WorkspaceBinding)
	}
	msgs, err := store.LoadMessages(ctx, result.SessionID)
	if err != nil || len(msgs) != 1 || msgs[0].Content != "hi" {
		t.Fatalf("imported messages mismatch: %+v / %v", msgs, err)
	}
}

func TestExportSnapshotMissingSession(t *testing.T) {
	store, _, _, cleanup := setupTransferStore(t)
	defer cleanup()
	if _, err := store.ExportSnapshot(context.Background(), "nope", sessionexport.Options{}, func(context.Context, *sql.Tx, string) (*sessionexport.ReviewSnapshot, error) {
		return nil, nil // never called: the session row query fails first
	}); err == nil {
		t.Fatal("expected missing-session error")
	}
}

// TestImportSnapshotRejectsInvalidJSONPayloads pins the import's fail-closed
// JSON validation: the archive is untrusted input and its payload columns
// are scanned back as structured values on the read path (ChatMessage
// marshaling, task plan/reflection decodes, step payloads), so one malformed
// value must refuse the import with an error naming the offending payload —
// never silently land a session its own loader can no longer decode.
func TestImportSnapshotRejectsInvalidJSONPayloads(t *testing.T) {
	store, _, ws, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	noopReview := func(context.Context, *sql.Tx, string) error { return nil }
	base := func() *sessionexport.Snapshot {
		return &sessionexport.Snapshot{
			Session: sessionexport.SessionRow{
				Name: "Tainted", CreatedAt: "2026-01-02T03:04:05Z", LastActiveAt: "2026-01-02T04:04:05Z",
			},
			Messages: []sessionexport.MessageRow{
				{Role: "user", Content: "hi", Metadata: json.RawMessage(`{}`)},
			},
		}
	}
	taintedTask := func(mut func(*sessionexport.TaskSnapshot)) sessionexport.TaskSnapshot {
		ts := sessionexport.TaskSnapshot{
			SourceTaskID: "task-1",
			Task:         sessionexport.TaskRow{OriginalRequest: "r", Status: "paused", CreatedAt: "2026-01-02T03:04:05Z"},
		}
		mut(&ts)
		return ts
	}

	cases := []struct {
		name    string
		tainted func(snap *sessionexport.Snapshot)
	}{
		{"message_metadata", func(snap *sessionexport.Snapshot) {
			snap.Messages[0].Metadata = json.RawMessage(`{"broken":`)
		}},
		{"message_tool_calls", func(snap *sessionexport.Snapshot) {
			snap.Messages[0].ToolCalls = json.RawMessage(`[{"name":`)
		}},
		{"task_plan", func(snap *sessionexport.Snapshot) {
			snap.Tasks = append(snap.Tasks, taintedTask(func(ts *sessionexport.TaskSnapshot) {
				ts.Task.Plan = json.RawMessage(`{"steps":[`)
			}))
		}},
		{"task_step_payload", func(snap *sessionexport.Snapshot) {
			snap.Tasks = append(snap.Tasks, taintedTask(func(ts *sessionexport.TaskSnapshot) {
				ts.Steps = []sessionexport.TaskStepRow{{
					StepID: "step-1", Summary: "s", Steps: json.RawMessage(`{"tip":`), CreatedAt: "2026-01-02T03:04:05Z",
				}}
			}))
		}},
		{"task_facts_payload", func(snap *sessionexport.Snapshot) {
			snap.Tasks = append(snap.Tasks, taintedTask(func(ts *sessionexport.TaskSnapshot) {
				ts.Facts = &sessionexport.JSONRow{Payload: json.RawMessage(`{nope`), UpdatedAt: "2026-01-02T03:04:05Z"}
			}))
		}},
		{"delegation_spec", func(snap *sessionexport.Snapshot) {
			snap.Tasks = append(snap.Tasks, taintedTask(func(ts *sessionexport.TaskSnapshot) {
				ts.Delegations = []sessionexport.DelegationRow{{
					DelegationID: "del-1", Depth: 0, Spec: `{"task":`, CreatedAt: "2026-01-02T03:04:05Z",
				}}
			}))
		}},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := base()
			tc.tainted(snap)
			result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws, noopReview)
			if err == nil {
				t.Fatalf("import must refuse an invalid JSON payload, imported session %q", result.SessionID)
			}
			if !strings.Contains(err.Error(), "invalid JSON in archive payload") {
				t.Fatalf("error must name the offending payload, got: %v", err)
			}
		})
	}
}

// TestImportSnapshotRejectsInvalidTimestamps pins the import's fail-closed
// timestamp validation: task/step/delegation rows are scanned back into
// time.Time and suggestions parse created_at with an error, so a malformed
// value would import cleanly and then permanently break loading (or
// resuming) the imported session. Missing and malformed values refuse the
// import with an error naming the offending row; the gracefully-read
// columns (messages, session row, opt-in tables) tolerate empty but not
// malformed strings.
func TestImportSnapshotRejectsInvalidTimestamps(t *testing.T) {
	store, _, ws, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	noopReview := func(context.Context, *sql.Tx, string) error { return nil }
	const good = "2026-01-02T03:04:05Z"
	base := func() *sessionexport.Snapshot {
		return &sessionexport.Snapshot{
			Session: sessionexport.SessionRow{
				Name: "Tainted", CreatedAt: good, LastActiveAt: good,
			},
			Messages: []sessionexport.MessageRow{
				{Role: "user", Content: "hi", Metadata: json.RawMessage(`{}`), CreatedAt: good},
			},
			Tasks: []sessionexport.TaskSnapshot{{
				SourceTaskID: "task-1",
				Task:         sessionexport.TaskRow{OriginalRequest: "r", Status: "paused", CreatedAt: good},
				Steps: []sessionexport.TaskStepRow{{
					StepID: "step-1", Summary: "s", Steps: json.RawMessage(`[]`), CreatedAt: good,
				}},
				Delegations: []sessionexport.DelegationRow{{
					DelegationID: "del-1", Spec: `{}`, CreatedAt: good,
				}},
			}},
			Suggestions: []sessionexport.SuggestionRow{{
				Kind: "next_task", Text: "x", Status: "active", CreatedAt: good,
			}},
		}
	}

	cases := []struct {
		name    string
		tainted func(snap *sessionexport.Snapshot)
		wantErr string
	}{
		{"task_created_at_empty", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Task.CreatedAt = ""
		}, "missing timestamp in archive tasks[0].task.created_at"},
		{"task_created_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Task.CreatedAt = "not-a-timestamp"
		}, "invalid timestamp in archive tasks[0].task.created_at"},
		{"task_completed_at_garbage", func(snap *sessionexport.Snapshot) {
			bad := "2026-13-45T99:99:99Z"
			snap.Tasks[0].Task.CompletedAt = &bad
		}, "invalid timestamp in archive tasks[0].task.completed_at"},
		{"step_created_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Steps[0].CreatedAt = ""
		}, "missing timestamp in archive tasks[0].steps[0].created_at"},
		{"delegation_created_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Delegations[0].CreatedAt = "02.01.2026"
		}, "invalid timestamp in archive tasks[0].delegations[0].created_at"},
		{"suggestion_created_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Suggestions[0].CreatedAt = "yesterday"
		}, "invalid timestamp in archive suggestions[0].created_at"},
		{"message_created_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Messages[0].CreatedAt = "nope"
		}, "invalid timestamp in archive messages[0].created_at"},
		{"session_last_active_garbage", func(snap *sessionexport.Snapshot) {
			snap.Session.LastActiveAt = "0000"
		}, "invalid timestamp in archive session.last_active_at"},
		{"facts_updated_at_garbage", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Facts = &sessionexport.JSONRow{Payload: json.RawMessage(`[]`), UpdatedAt: "bogus"}
		}, "invalid timestamp in archive tasks[0].task_facts.updated_at"},
		{"facts_updated_at_empty_passes", func(snap *sessionexport.Snapshot) {
			snap.Tasks[0].Facts = &sessionexport.JSONRow{Payload: json.RawMessage(`[]`), UpdatedAt: ""}
		}, ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			snap := base()
			tc.tainted(snap)
			result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws, noopReview)
			if tc.wantErr == "" {
				if err != nil {
					t.Fatalf("empty optional timestamp must import, got: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("import must refuse a broken timestamp, imported session %q", result.SessionID)
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error must name the offending row %q, got: %v", tc.wantErr, err)
			}
		})
	}
}

// TestMessageMetadataCarriesNoTaskReferences pins the fork-parity proof the
// import's verbatim task-id strategy rests on: no persisted message metadata
// names a task id, so minting fresh task ids without rewriting message rows
// stays correct (fork already relies on this). If a future persister starts
// writing task ids into metadata, the import — and the fork — must grow a
// remap, and this test fails first.
func TestMessageMetadataCarriesNoTaskReferences(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()
	seedSourceSession(ctx, t, store, reviewStore, ws2(t, store))

	msgs, err := store.LoadMessages(ctx, "sess-1")
	if err != nil {
		t.Fatalf("load messages: %v", err)
	}
	for _, m := range msgs {
		if len(m.Metadata) == 0 {
			continue
		}
		var meta map[string]any
		if err := json.Unmarshal(m.Metadata, &meta); err != nil {
			continue // non-object metadata carries no keys at all
		}
		for _, key := range []string{"task_id", "taskID", "taskId"} {
			if _, ok := meta[key]; ok {
				t.Fatalf("message %d metadata carries %q — import needs a task-id remap", m.ID, key)
			}
		}
	}
}

// ts20260102 is the shared timestamp for hand-built constraint-test rows.
const ts20260102 = "2026-01-02T00:00:05Z"

// TestImportRejectsUnknownSuggestionEnum pins the upfront enum validation: a
// suggestion whose kind or status violates the prompt_suggestions CHECKs
// must fail closed with an archive-row label, not a bare driver error at
// insert time.
func TestImportRejectsUnknownSuggestionEnum(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		kind    string
		status  string
		wantErr string
	}{
		{"bad kind", "bogus", "active", `suggestions[0].kind "bogus"`},
		{"bad status", "next_task", "archived", `suggestions[0].status "archived"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{
					Name: "Enum", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
				},
				Suggestions: []sessionexport.SuggestionRow{
					{Kind: tc.kind, Text: "x", Status: tc.status, CreatedAt: ts20260102},
				},
			}
			_, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
				return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
			})
			if err == nil {
				t.Fatal("expected the enum violation to fail the import")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the archive row: %v", err)
			}
		})
	}
}

// TestImportRejectsDuplicateStepID pins the (task_id, step_id) guard: two
// archive steps sharing an id inside one task collide on the composite
// primary key, so the import must refuse them with an archive-row label.
func TestImportRejectsDuplicateStepID(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Dup step", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Tasks: []sessionexport.TaskSnapshot{{
			SourceTaskID: "task-1",
			Task:         sessionexport.TaskRow{OriginalRequest: "x", CreatedAt: ts20260102},
			Steps: []sessionexport.TaskStepRow{
				{StepID: "st1", Summary: "first", CreatedAt: ts20260102},
				{StepID: "st1", Summary: "second", CreatedAt: ts20260102},
			},
		}},
	}
	_, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err == nil {
		t.Fatal("expected the duplicate step id to fail the import")
	}
	if !strings.Contains(err.Error(), `tasks[0].steps[1].step_id "st1"`) {
		t.Fatalf("error should name the archive row: %v", err)
	}
}

// TestImportRejectsCollidingReviewComments pins the review clone identity
// guards: the deterministic clone ids (one general comment per session, one
// file comment per file), the (session, file, hunk) unique index and the
// review_comments kind CHECK must all fail closed with archive-row labels
// before the transaction opens.
func TestImportRejectsCollidingReviewComments(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name     string
		comments []sessionexport.ReviewCommentRow
		wantErr  string
	}{
		{
			name: "second general comment",
			comments: []sessionexport.ReviewCommentRow{
				{Kind: "general", Body: "a", CreatedAt: ts20260102},
				{Kind: "general", Body: "b", CreatedAt: ts20260102},
			},
			wantErr: "second general comment",
		},
		{
			name: "second comment on the same file",
			comments: []sessionexport.ReviewCommentRow{
				{Kind: "file", FilePath: "a.go", Body: "a", CreatedAt: ts20260102},
				{Kind: "file", FilePath: "a.go", Body: "b", CreatedAt: ts20260102},
			},
			wantErr: `second comment on "a.go"`,
		},
		{
			name: "second hunk comment on the same hunk",
			comments: []sessionexport.ReviewCommentRow{
				{Kind: "hunk", FilePath: "a.go", HunkID: "h1", Body: "a", CreatedAt: ts20260102},
				{Kind: "hunk", FilePath: "a.go", HunkID: "h1", Body: "b", CreatedAt: ts20260102},
			},
			wantErr: "second hunk comment",
		},
		{
			name: "unknown kind",
			comments: []sessionexport.ReviewCommentRow{
				{Kind: "sticky", Body: "a", CreatedAt: ts20260102},
			},
			wantErr: `review.comments[0].kind "sticky"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{
					Name: "Review dup", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
				},
				Review: &sessionexport.ReviewSnapshot{Comments: tc.comments},
			}
			_, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
				return reviewStore.ImportReviewTx(ctx, tx, dst, snap.Review)
			})
			if err == nil {
				t.Fatal("expected the colliding review comment to fail the import")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the archive row: %v", err)
			}
		})
	}
}

// TestImportRenamesDanglingHistoryBookmarks covers the remap's unmapped
// outcomes: a dangling numeric suffix is renamed under history-unmapped-
// (where it can never alias a fresh row id), while a non-numeric suffix
// passes verbatim — fresh keys are always history-<decimal>, so it cannot
// resolve to any message either.
func TestImportRenamesDanglingHistoryBookmarks(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Bookmark renames", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Bookmarks: []sessionexport.BookmarkRow{
			{EventKey: "history-99999", Title: "dangling", CreatedAt: "2026-01-02T00:00:02Z"},
			{EventKey: "history-unmapped-7", Title: "crafted", CreatedAt: "2026-01-02T00:00:03Z"},
			{EventKey: "history-abc", Title: "non-numeric", CreatedAt: "2026-01-02T00:00:04Z"},
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	bookmarks, err := store.ListBookmarks(ctx, result.SessionID)
	if err != nil || len(bookmarks) != 3 {
		t.Fatalf("bookmarks mismatch: %+v / %v", bookmarks, err)
	}
	got := make(map[string]string, len(bookmarks))
	for _, b := range bookmarks {
		got[b.Title] = b.EventKey
	}
	if got["dangling"] != "history-unmapped-99999" {
		t.Fatalf("dangling key = %q, want history-unmapped-99999", got["dangling"])
	}
	// The non-numeric suffix never had a numeric target, so it passes
	// verbatim — and never resolves, exactly like the renamed key.
	if got["crafted"] != "history-unmapped-7" || got["non-numeric"] != "history-abc" {
		t.Fatalf("verbatim keys drifted: %+v", got)
	}
	warned := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "history-99999") {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("renamed dangling key not warned: %v", result.Warnings)
	}
}

// TestImportRejectsCollidingBookmarkKeys pins the (session_id, event_key)
// unique-index guard: two archive rows resolving to the same final key after
// the remap — a duplicated key, a duplicated transferred history-<id>, or a
// dangling history-<id> colliding with a verbatim history-unmapped-<id> row
// — must fail closed with an archive-row label, not a bare driver error at
// insert time.
func TestImportRejectsCollidingBookmarkKeys(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name      string
		messages  []sessionexport.MessageRow
		bookmarks []sessionexport.BookmarkRow
		wantErr   string
	}{
		{
			name: "verbatim duplicate",
			bookmarks: []sessionexport.BookmarkRow{
				{EventKey: "routing-42", Title: "a", CreatedAt: ts20260102},
				{EventKey: "routing-42", Title: "b", CreatedAt: ts20260102},
			},
			wantErr: `bookmarks[1] event key "routing-42"`,
		},
		{
			name: "two rows for the same transferred message",
			messages: []sessionexport.MessageRow{
				{SourceID: 5, Role: "user", Content: "x", CreatedAt: ts20260102},
			},
			bookmarks: []sessionexport.BookmarkRow{
				{EventKey: "history-5", Title: "a", CreatedAt: ts20260102},
				{EventKey: "history-5", Title: "b", CreatedAt: ts20260102},
			},
			wantErr: `bookmarks[1] event key "history-5"`,
		},
		{
			name: "dangling key collides with a verbatim unmapped row",
			bookmarks: []sessionexport.BookmarkRow{
				{EventKey: "history-99999", Title: "dangling", CreatedAt: ts20260102},
				{EventKey: "history-unmapped-99999", Title: "crafted", CreatedAt: ts20260102},
			},
			wantErr: `bookmarks[1] event key "history-unmapped-99999"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			snap := &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{
					Name: "Bookmark dup", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
				},
				Messages:  tc.messages,
				Bookmarks: tc.bookmarks,
			}
			_, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
				return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
			})
			if err == nil {
				t.Fatal("expected the colliding bookmark keys to fail the import")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the archive row: %v", err)
			}
		})
	}
}

// TestImportWarnsAndDropsInvalidReviewStatus pins the review-state guard: a
// status outside the review_state CHECK ('active','submitted','approved')
// must warn and drop the state row instead of aborting the whole import
// with a bare driver error mid-transaction — the comments still import.
func TestImportWarnsAndDropsInvalidReviewStatus(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Bad review status", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Review: &sessionexport.ReviewSnapshot{
			HasState: true, Status: "bogus", UpdatedAt: ts20260102,
			Comments: []sessionexport.ReviewCommentRow{
				{Kind: "general", Body: "note", CreatedAt: ts20260102},
			},
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, snap.Review)
	})
	if err != nil {
		t.Fatalf("invalid review status must warn, not fail the import: %v", err)
	}
	warned := false
	for _, w := range result.Warnings {
		if strings.Contains(w, `review status "bogus"`) {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("warning should name the offending status: %v", result.Warnings)
	}

	// The CHECK-constrained state row is dropped...
	var stateRows int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM review_state WHERE session_id = ?`, result.SessionID).Scan(&stateRows); err != nil {
		t.Fatalf("count review state rows: %v", err)
	}
	if stateRows != 0 {
		t.Fatalf("review state rows = %d, want 0 — the invalid status must not land", stateRows)
	}
	// ...while the comments still import.
	rev, err := reviewStore.GetReview(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("GetReview: %v", err)
	}
	if rev.GeneralComment != "note" {
		t.Fatalf("general comment = %q, want the imported comment", rev.GeneralComment)
	}
}

// TestImportWarnsOnUnknownMessageRole pins the role guard's fail-open shape:
// a role outside the persisted vocabulary must warn (naming the offending
// row) and still land the row — a role minted by a newer exporting build
// must not refuse the import on an older one, and the read path renders
// unknown roles as nothing (groupMessages drops them).
func TestImportWarnsOnUnknownMessageRole(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Unknown role", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Messages: []sessionexport.MessageRow{
			{SourceID: 1, Role: "user", Content: "known", CreatedAt: ts20260102},
			{SourceID: 2, Role: "bogus", Content: "fabricated", CreatedAt: ts20260102},
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("unknown role must warn, not fail the import: %v", err)
	}
	warned := false
	for _, w := range result.Warnings {
		if strings.Contains(w, `messages[1].role "bogus"`) {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("warning should name the offending row and role: %v", result.Warnings)
	}

	// Both rows land verbatim; the known role draws no warning.
	var n int
	if err := store.db.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM session_messages WHERE session_id = ?`, result.SessionID).Scan(&n); err != nil {
		t.Fatalf("count imported messages: %v", err)
	}
	if n != 2 {
		t.Fatalf("imported message rows = %d, want 2 — the unknown role imports as is", n)
	}
}

// TestImportSnapshotIsAtomic pins the transaction boundary: a failure after
// rows have been inserted (the review import runs last, inside the same
// transaction) must leave nothing behind — no session, no messages, no
// review rows.
func TestImportSnapshotIsAtomic(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{
			Name: "Atomic", CreatedAt: "2026-01-02T00:00:00Z", LastActiveAt: "2026-01-02T00:00:00Z",
		},
		Messages: []sessionexport.MessageRow{
			{SourceID: 1, Role: "user", Content: "hello", Metadata: []byte("{}"), CreatedAt: ts20260102},
		},
		Review: &sessionexport.ReviewSnapshot{
			HasState: true, Status: "active", UpdatedAt: ts20260102,
			Comments: []sessionexport.ReviewCommentRow{
				{Kind: "general", Body: "note", CreatedAt: ts20260102},
			},
		},
	}
	_, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		if dst == "" {
			return reviewStore.ImportReviewTx(ctx, tx, dst, snap.Review)
		}
		return errors.New("seeded review failure")
	})
	if err == nil {
		t.Fatal("expected the seeded review failure to fail the import")
	}
	if !strings.Contains(err.Error(), "import review") {
		t.Fatalf("error should trace to the review import: %v", err)
	}

	for _, check := range []struct{ table, what string }{
		{"sessions", "sessions"},
		{"session_messages", "messages"},
		{"review_state", "review state"},
		{"review_comments", "review comments"},
	} {
		var n int
		if err := store.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM `+check.table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", check.what, err)
		}
		if n != 0 {
			t.Fatalf("%s rows = %d after the failed import, want 0 — the transaction must roll back", check.what, n)
		}
	}
}

// TestImportRejectsDuplicateKeys pins the duplicate-key guards over the
// source→fresh remap maps and the unique keys the remaps cannot express:
// a repeated message or task source_id would silently re-pin every row
// keyed by it (last-write wins in the map), and a repeated delegation id or
// work-directory path would die as a bare driver error mid-transaction —
// all four must refuse with an archive-row label instead.
func TestImportRejectsDuplicateKeys(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	for _, tc := range []struct {
		name    string
		snap    *sessionexport.Snapshot
		wantErr string
	}{
		{
			name: "repeated message source_id",
			snap: &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{Name: "Dup msg", CreatedAt: ts20260102, LastActiveAt: ts20260102},
				Messages: []sessionexport.MessageRow{
					{SourceID: 5, Role: "user", Content: "first", CreatedAt: ts20260102},
					{SourceID: 5, Role: "user", Content: "second", CreatedAt: ts20260102},
				},
			},
			wantErr: `messages[1] repeats source_id 5`,
		},
		{
			name: "repeated task source_id",
			snap: &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{Name: "Dup task", CreatedAt: ts20260102, LastActiveAt: ts20260102},
				Tasks: []sessionexport.TaskSnapshot{
					{SourceTaskID: "task-1", Task: sessionexport.TaskRow{OriginalRequest: "a", CreatedAt: ts20260102}},
					{SourceTaskID: "task-1", Task: sessionexport.TaskRow{OriginalRequest: "b", CreatedAt: ts20260102}},
				},
			},
			wantErr: `tasks[1] repeats source_id "task-1"`,
		},
		{
			name: "repeated delegation id",
			snap: &sessionexport.Snapshot{
				Session: sessionexport.SessionRow{Name: "Dup deleg", CreatedAt: ts20260102, LastActiveAt: ts20260102},
				Tasks: []sessionexport.TaskSnapshot{{
					SourceTaskID: "task-1",
					Task:         sessionexport.TaskRow{OriginalRequest: "x", CreatedAt: ts20260102},
					Delegations: []sessionexport.DelegationRow{
						{DelegationID: "d1", Spec: "{}", CreatedAt: ts20260102},
						{DelegationID: "d1", Spec: "{}", CreatedAt: ts20260102},
					},
				}},
			},
			wantErr: `delegations[1] repeats delegation_id "d1"`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.ImportSnapshot(ctx, tc.snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
				return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
			})
			if err == nil {
				t.Fatal("expected the duplicate key to fail the import")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the archive row: %v", err)
			}
		})
	}
}

// TestImportDanglingStepWarningCarriesIndex pins the warning's shape: a
// task_steps row referencing a task outside tasks.json is skipped with a
// warning that names the row index, so several orphans are distinguishable.
func TestImportDanglingStepWarningCarriesIndex(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	base := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{Name: "Orphan", CreatedAt: ts20260102, LastActiveAt: ts20260102},
		Tasks: []sessionexport.TaskSnapshot{{
			SourceTaskID: "task-1",
			Task:         sessionexport.TaskRow{OriginalRequest: "x", CreatedAt: ts20260102},
		}},
	}
	src := danglingStepSource{snapshotImportSource{snap: base}}
	result, err := store.ImportStream(ctx, src, sessionexport.Options{}, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string, _ *sessionexport.ReviewSnapshot) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("ImportStream: %v", err)
	}
	found := false
	for _, w := range result.Warnings {
		if strings.Contains(w, "task_steps[2] references unknown task: ghost-task") {
			found = true
		}
	}
	if !found {
		t.Fatalf("indexed dangling-step warning missing: %v", result.Warnings)
	}
}

// danglingStepSource feeds three step rows whose task references resolve
// against the adapted snapshot — two known, one dangling — driving the
// unknown-task warning path with a nonzero index.
type danglingStepSource struct{ snapshotImportSource }

func (d danglingStepSource) EachTaskStep(fn func(string, sessionexport.TaskStepRow, int) error) error {
	refs := []string{"task-1", "task-1", "ghost-task"}
	for i, ref := range refs {
		st := sessionexport.TaskStepRow{StepID: strconv.Itoa(i), CreatedAt: ts20260102}
		if err := fn(ref, st, i); err != nil {
			return err
		}
	}
	return nil
}

// TestImportRefusesWrongTypedPayloads pins the review-#3 fix: every payload
// column the readers decode into a typed value must decode at import — the
// json.Valid gate alone admitted wrong-typed payloads that committed and
// then hard-errored their own loader (LoadTaskState, LoadTrajectory,
// LoadE2SState, LoadDelegationSpecs). Each case corrupts exactly one
// column; the refusal names it.
func TestImportRefusesWrongTypedPayloads(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	ts := ts20260102
	snapWithTasks := func(mutate func(*sessionexport.TaskSnapshot)) *sessionexport.Snapshot {
		tsk := sessionexport.TaskSnapshot{
			SourceTaskID: "task-1",
			Task:         sessionexport.TaskRow{OriginalRequest: "x", CreatedAt: ts},
		}
		mutate(&tsk)
		return &sessionexport.Snapshot{
			Session: sessionexport.SessionRow{Name: "Typed", CreatedAt: ts, LastActiveAt: ts},
			Tasks:   []sessionexport.TaskSnapshot{tsk},
		}
	}
	cases := []struct {
		name    string
		snap    *sessionexport.Snapshot
		wantErr string
	}{
		{
			name:    "plan carries a JSON string",
			snap:    snapWithTasks(func(t *sessionexport.TaskSnapshot) { t.Task.Plan = []byte(`"x"`) }),
			wantErr: "invalid JSON in archive payload tasks[0].plan",
		},
		{
			name:    "routing decision carries a JSON array",
			snap:    snapWithTasks(func(t *sessionexport.TaskSnapshot) { t.Task.RoutingDecision = []byte(`[]`) }),
			wantErr: "invalid JSON in archive payload tasks[0].routing_decision",
		},
		{
			name:    "reflections carry a JSON object",
			snap:    snapWithTasks(func(t *sessionexport.TaskSnapshot) { t.Task.Reflections = []byte(`{}`) }),
			wantErr: "invalid JSON in archive payload tasks[0].reflections",
		},
		{
			name: "facts carry a JSON object",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Facts = &sessionexport.JSONRow{Payload: []byte(`{"a":1}`), UpdatedAt: ts}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].task_facts.facts",
		},
		{
			name: "attachments carry a JSON string",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Attachments = &sessionexport.JSONRow{Payload: []byte(`"x"`), UpdatedAt: ts}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].task_attachments.attachments",
		},
		{
			name: "trajectory carries the wrapped object shape",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Trajectory = &sessionexport.JSONRow{Payload: []byte(`{"steps":[]}`), UpdatedAt: ts}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].task_trajectory.steps",
		},
		{
			name: "goal state carries a JSON array",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.GoalState = &sessionexport.JSONRow{Payload: []byte(`[]`), UpdatedAt: ts}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].task_goal_state.goal_state",
		},
		{
			name: "e2s state carries a JSON string",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.E2SState = &sessionexport.JSONRow{Payload: []byte(`"s"`), UpdatedAt: ts}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].task_e2s_state.e2s_state",
		},
		{
			name: "delegation spec is empty",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Delegations = []sessionexport.DelegationRow{{DelegationID: "d1", Spec: "", CreatedAt: ts}}
			}),
			wantErr: "missing delegation spec in archive tasks[0].delegations[0]",
		},
		{
			name: "delegation spec carries a JSON string",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Delegations = []sessionexport.DelegationRow{{DelegationID: "d1", Spec: `"x"`, CreatedAt: ts}}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].delegations[0].spec",
		},
		{
			name: "task step steps carry a JSON object",
			snap: snapWithTasks(func(t *sessionexport.TaskSnapshot) {
				t.Steps = []sessionexport.TaskStepRow{{StepID: "st-1", Steps: []byte(`{}`), CreatedAt: ts}}
			}),
			wantErr: "invalid JSON in archive payload tasks[0].steps[0].steps",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := store.ImportSnapshot(ctx, tc.snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
				return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
			})
			if err == nil {
				t.Fatal("expected the wrong-typed payload to fail the import")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error should name the offending archive column: %v", err)
			}
		})
	}
}

// TestImportAcceptsRawPassthroughPayloads pins the boundary of the typed
// decode: messages.tool_calls is read back raw (no Go loader can break on
// it), so a well-formed but wrong-typed payload still imports there — the
// syntax check is deliberately the only gate on raw-passthrough columns.
func TestImportAcceptsRawPassthroughPayloads(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{Name: "Raw", CreatedAt: ts20260102, LastActiveAt: ts20260102},
		Messages: []sessionexport.MessageRow{
			{Role: "assistant", Content: "m", ToolCalls: json.RawMessage(`"weird but valid"`), CreatedAt: ts20260102},
		},
	}
	if _, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	}); err != nil {
		t.Fatalf("raw-passthrough column must not be type-checked: %v", err)
	}
}

// TestImportWarningsCapPerClass pins the review-#4 fix on the import side:
// a warning class that fires once per attacker-controlled row keeps the
// first MaxWarningsPerClass lines verbatim and collapses the rest into one
// "... and N more" summary, so the channel stays bounded no matter the row
// count the archive carries.
func TestImportWarningsCapPerClass(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	msgs := make([]sessionexport.MessageRow, 0, sessionexport.MaxWarningsPerClass+10)
	for i := 0; i < sessionexport.MaxWarningsPerClass+10; i++ {
		msgs = append(msgs, sessionexport.MessageRow{Role: "zzz", Content: "m", CreatedAt: ts20260102})
	}
	snap := &sessionexport.Snapshot{
		Session:  sessionexport.SessionRow{Name: "Cap", CreatedAt: ts20260102, LastActiveAt: ts20260102},
		Messages: msgs,
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	if want := sessionexport.MaxWarningsPerClass + 1; len(result.Warnings) != want {
		t.Fatalf("warnings = %d lines, want %d (cap verbatim + 1 summary): %v", len(result.Warnings), want, result.Warnings)
	}
	summary := result.Warnings[len(result.Warnings)-1]
	if !strings.Contains(summary, "... and 10 more unknown message role warnings suppressed") {
		t.Fatalf("summary line missing or wrong: %q", summary)
	}
	for i, w := range result.Warnings[:sessionexport.MaxWarningsPerClass] {
		if !strings.Contains(w, "archive messages[") {
			t.Fatalf("kept warning %d is not a verbatim role warning: %q", i, w)
		}
	}
}

// TestImportSkipsWorkDirsAndMentionsWithoutRefusing pins the skip semantics
// of the two enforcement-input tables: repeated rows and arbitrary payloads
// no longer refuse (the rows are dropped, not written), the import
// succeeds, and one warning per table names the counts.
func TestImportSkipsWorkDirsAndMentionsWithoutRefusing(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	ts := ts20260102
	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{Name: "Skips", CreatedAt: ts, LastActiveAt: ts},
		Tasks: []sessionexport.TaskSnapshot{{
			SourceTaskID: "task-1",
			Task:         sessionexport.TaskRow{OriginalRequest: "x", CreatedAt: ts},
			Mentions:     []string{"github", "github", "files"},
		}},
		WorkDirs: []sessionexport.WorkDirRow{
			{Path: "/w", CreatedAt: ts},
			{Path: "/w", CreatedAt: ts}, // would collide on the unique index if written
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("skipped tables must not refuse the import: %v", err)
	}
	workDirs, err := store.ListSessionWorkDirs(ctx, result.SessionID)
	if err != nil || len(workDirs) != 0 {
		t.Fatalf("work directories must not import: %+v / %v", workDirs, err)
	}
	mentions, err := store.LoadMCPMentions(ctx, result.TaskIDs["task-1"])
	if err != nil || len(mentions) != 0 {
		t.Fatalf("MCP mentions must not import: %v / %v", mentions, err)
	}
	var workDirWarned, mentionWarned bool
	for _, w := range result.Warnings {
		if strings.Contains(w, "archive carries 2 work directories") && strings.Contains(w, "NOT imported") {
			workDirWarned = true
		}
		if strings.Contains(w, "carries 3 MCP server mention(s)") && strings.Contains(w, "NOT imported") {
			mentionWarned = true
		}
	}
	if !workDirWarned || !mentionWarned {
		t.Fatalf("skip warnings missing: workDirs=%v mentions=%v (warnings: %v)", workDirWarned, mentionWarned, result.Warnings)
	}
}

// TestExportImportCarriesAnswerIdentity pins the answer-id half of the
// transfer parity (ADR-156): the export snapshot carries a final answer's
// answer id, and the import stamps a FRESH one onto the imported row (answer
// ids are globally unique and the artifact route resolves a presentation by
// answer id alone). Non-answer rows import with the empty default.
func TestExportImportCarriesAnswerIdentity(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()
	createAnswerSession(t, store, "ans-export-src")

	if err := store.SaveMessage(ctx, ChatMessage{
		SessionID: "ans-export-src", Role: "user", Content: "q",
		Metadata: []byte(`{}`), CreatedAt: "2026-01-02T00:00:01Z",
	}); err != nil {
		t.Fatalf("SaveMessage(user): %v", err)
	}
	if err := store.SaveMessage(ctx, ChatMessage{
		SessionID: "ans-export-src", Role: "assistant", Content: "final",
		Metadata: []byte(`{}`), AnswerID: "src-answer", CreatedAt: "2026-01-02T00:00:02Z",
	}); err != nil {
		t.Fatalf("SaveMessage(assistant): %v", err)
	}

	snap, err := store.ExportSnapshot(ctx, "ans-export-src", sessionexport.Options{}, func(ctx context.Context, tx *sql.Tx, sessionID string) (*sessionexport.ReviewSnapshot, error) {
		return reviewStore.ExportReviewSnapshotTx(ctx, tx, sessionID)
	})
	if err != nil {
		t.Fatalf("ExportSnapshot: %v", err)
	}
	exported := false
	for _, m := range snap.Messages {
		if m.Content != "final" {
			continue
		}
		exported = true
		if m.AnswerID != "src-answer" {
			t.Errorf("exported answer_id = %q, want src-answer", m.AnswerID)
		}
	}
	if !exported {
		t.Fatal("final answer missing from the export snapshot")
	}

	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, snap.Review)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	msgs, err := store.LoadMessages(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("LoadMessages(imported): %v", err)
	}
	var sawFinal, sawUser bool
	for _, m := range msgs {
		switch m.Content {
		case "final":
			sawFinal = true
			switch m.AnswerID {
			case "":
				t.Error("imported final answer lost its answer id")
			case "src-answer":
				t.Errorf("imported answer id = %q, want a fresh id", m.AnswerID)
			}
		case "q":
			sawUser = true
			if m.AnswerID != "" {
				t.Errorf("imported user row answer_id = %q, want empty", m.AnswerID)
			}
		}
	}
	if !sawFinal || !sawUser {
		t.Fatalf("imported messages missing: final=%v user=%v", sawFinal, sawUser)
	}
}
