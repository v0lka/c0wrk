package session

import (
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

// scheduledTaskFixture builds a fully-populated task: every column set, the
// recurrence and params blobs non-trivial so the JSON round-trip is real.
func scheduledTaskFixture(id string, nextRun time.Time) ScheduledTask {
	last := nextRun.Add(-24 * time.Hour)
	return ScheduledTask{
		ID:            id,
		ProjectID:     testProjectID,
		Name:          "Morning report",
		MessageText:   "Сделай утренний отчёт по CI",
		NextRunAt:     &nextRun,
		Recurrence:    json.RawMessage(`{"kind":"daily","interval":2,"at":"09:30"}`),
		SingleSession: true,
		Params: json.RawMessage(`{"text":"Morning report","mentions":["github","deep-research"],` +
			`"model":"openai/gpt-5","reasoning":"high","workspace":{"kind":"local"},` +
			`"workdirs":["/repo/fl1nt"],"attachments":[{"id":"a1"}]}`),
		Pinned:    true,
		CreatedAt: time.Date(2026, 1, 1, 9, 0, 0, 0, time.UTC),
		LastRunAt: &last,
	}
}

// assertScheduledTaskEqual pins full row fidelity: identity, text, flags,
// the JSON blobs byte-for-byte, and the timestamps (Equal — the driver may
// re-materialize the zone) including their nil-ness.
func assertScheduledTaskEqual(t *testing.T, got, want ScheduledTask) {
	t.Helper()
	if got.ID != want.ID || got.ProjectID != want.ProjectID ||
		got.Name != want.Name || got.MessageText != want.MessageText {
		t.Errorf("task identity/text = %q/%q/%q/%q, want %q/%q/%q/%q",
			got.ID, got.ProjectID, got.Name, got.MessageText,
			want.ID, want.ProjectID, want.Name, want.MessageText)
	}
	if got.SingleSession != want.SingleSession || got.Pinned != want.Pinned {
		t.Errorf("task flags = single_session %v, pinned %v; want %v, %v",
			got.SingleSession, got.Pinned, want.SingleSession, want.Pinned)
	}
	if string(got.Recurrence) != string(want.Recurrence) {
		t.Errorf("recurrence JSON = %s, want %s", got.Recurrence, want.Recurrence)
	}
	if string(got.Params) != string(want.Params) {
		t.Errorf("params JSON = %s, want %s", got.Params, want.Params)
	}
	if !got.CreatedAt.Equal(want.CreatedAt) {
		t.Errorf("created_at = %v, want %v", got.CreatedAt, want.CreatedAt)
	}
	if (got.NextRunAt == nil) != (want.NextRunAt == nil) {
		t.Errorf("next_run_at nil-ness = %v, want %v", got.NextRunAt, want.NextRunAt)
	} else if got.NextRunAt != nil && !got.NextRunAt.Equal(*want.NextRunAt) {
		t.Errorf("next_run_at = %v, want %v", *got.NextRunAt, *want.NextRunAt)
	}
	if (got.LastRunAt == nil) != (want.LastRunAt == nil) {
		t.Errorf("last_run_at nil-ness = %v, want %v", got.LastRunAt, want.LastRunAt)
	} else if got.LastRunAt != nil && !got.LastRunAt.Equal(*want.LastRunAt) {
		t.Errorf("last_run_at = %v, want %v", *got.LastRunAt, *want.LastRunAt)
	}
}

func TestScheduledTaskCRUDRoundTrip(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()

	// Save + load: full field fidelity, JSON blobs included.
	nextRun := time.Date(2026, 3, 1, 9, 30, 0, 0, time.UTC)
	fixture := scheduledTaskFixture("stask-1", nextRun)
	if err := store.SaveScheduledTask(ctx, fixture); err != nil {
		t.Fatalf("SaveScheduledTask: %v", err)
	}
	loaded, err := store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask: %v", err)
	}
	if loaded == nil {
		t.Fatal("LoadScheduledTask = nil, want the saved row")
	}
	assertScheduledTaskEqual(t, *loaded, fixture)

	// Missing task → nil, nil.
	if got, err := store.LoadScheduledTask(ctx, "stask-missing"); err != nil || got != nil {
		t.Fatalf("LoadScheduledTask(missing) = %v, %v; want nil, nil", got, err)
	}

	// Empty identity is rejected up front.
	if err := store.SaveScheduledTask(ctx, ScheduledTask{ProjectID: testProjectID}); err == nil {
		t.Fatal("SaveScheduledTask with empty id = nil error, want an identity error")
	}

	// Upsert: the full row is replaced (message, params, schedule, flags).
	edited := fixture
	edited.Name = "Renamed report"
	edited.MessageText = "Новый текст"
	edited.SingleSession = false
	edited.Pinned = false
	edited.Params = json.RawMessage(`{"text":"Evening report","model":"anthropic/claude"}`)
	edited.Recurrence = json.RawMessage(`{"kind":"weekly","weekday":1}`)
	later := nextRun.Add(48 * time.Hour)
	edited.NextRunAt = &later
	if err := store.SaveScheduledTask(ctx, edited); err != nil {
		t.Fatalf("SaveScheduledTask (upsert): %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask (upsert): %v", err)
	}
	assertScheduledTaskEqual(t, *loaded, edited)

	// The project is immutable: a save that moves the task fails.
	moved := edited
	moved.ProjectID = "other-project"
	if err := store.SaveScheduledTask(ctx, moved); err == nil {
		t.Fatal("SaveScheduledTask moving the project = nil error, want the immutability refusal")
	}

	// Minimal task: nil blobs and nil timestamps load back as zero values.
	minimal := ScheduledTask{
		ID: "stask-min", ProjectID: testProjectID, Name: "One-shot",
		MessageText: "Единичный запуск", CreatedAt: time.Date(2026, 2, 2, 8, 0, 0, 0, time.UTC),
	}
	if err := store.SaveScheduledTask(ctx, minimal); err != nil {
		t.Fatalf("SaveScheduledTask (minimal): %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-min")
	if err != nil {
		t.Fatalf("LoadScheduledTask (minimal): %v", err)
	}
	assertScheduledTaskEqual(t, *loaded, minimal)

	// UpdateScheduledTaskSchedule advances the bookkeeping in one guarded
	// write: the CAS parameter is the row's CURRENT next_run_at (later).
	next := later.Add(24 * time.Hour)
	ran := time.Date(2026, 3, 3, 9, 30, 5, 0, time.UTC)
	if err := store.UpdateScheduledTaskSchedule(ctx, "stask-1", &later, &next, &ran); err != nil {
		t.Fatalf("UpdateScheduledTaskSchedule: %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask (schedule): %v", err)
	}
	if loaded.NextRunAt == nil || !loaded.NextRunAt.Equal(next) {
		t.Errorf("next_run_at after advance = %v, want %v", loaded.NextRunAt, next)
	}
	if loaded.LastRunAt == nil || !loaded.LastRunAt.Equal(ran) {
		t.Errorf("last_run_at after advance = %v, want %v", loaded.LastRunAt, ran)
	}
	// A stale fired instant (the row was rescheduled under the firing)
	// loses the CAS and reports the typed race error; the row is untouched.
	stale := later.Add(-time.Minute)
	if err := store.UpdateScheduledTaskSchedule(ctx, "stask-1", &stale, &next, &ran); err == nil {
		t.Fatal("UpdateScheduledTaskSchedule(stale firedAt) = nil error, want the race refusal")
	} else if !errors.Is(err, ErrScheduledTaskScheduleRace) {
		t.Errorf("UpdateScheduledTaskSchedule(stale firedAt) = %v, want ErrScheduledTaskScheduleRace", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask (after refused CAS): %v", err)
	}
	if !loaded.NextRunAt.Equal(next) || !loaded.LastRunAt.Equal(ran) {
		t.Errorf("row changed after a refused CAS: %+v", loaded)
	}
	// A missing task fails the same write.
	if err := store.UpdateScheduledTaskSchedule(ctx, "stask-gone", &next, &next, &ran); err == nil {
		t.Fatal("UpdateScheduledTaskSchedule(missing) = nil error, want not-found")
	}

	// RenameScheduledTask: targeted name write — bookkeeping untouched,
	// a missing task fails not-found.
	if err := store.RenameScheduledTask(ctx, "stask-1", "Renamed again"); err != nil {
		t.Fatalf("RenameScheduledTask: %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask (rename): %v", err)
	}
	if loaded.Name != "Renamed again" || !loaded.NextRunAt.Equal(next) || !loaded.LastRunAt.Equal(ran) {
		t.Errorf("rename changed more than the name: %+v", loaded)
	}
	if err := store.RenameScheduledTask(ctx, "stask-gone", "Ghost"); err == nil {
		t.Fatal("RenameScheduledTask(missing) = nil error, want not-found")
	}

	// UpdateScheduledTaskRow: the update-only author write (the update
	// RPC's path) — a row the engine deleted under an in-flight edit is NOT
	// resurrected.
	editedRow := *loaded
	editedRow.Name = "Row-rewritten"
	editedRow.MessageText = "rewritten message"
	if err := store.UpdateScheduledTaskRow(ctx, editedRow); err != nil {
		t.Fatalf("UpdateScheduledTaskRow: %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("LoadScheduledTask (row update): %v", err)
	}
	if loaded.Name != "Row-rewritten" || loaded.MessageText != "rewritten message" || !loaded.NextRunAt.Equal(next) {
		t.Errorf("row update = %+v, want the rewritten row with intact bookkeeping", loaded)
	}
	if err := store.UpdateScheduledTaskRow(ctx, ScheduledTask{ID: "stask-gone", ProjectID: testProjectID, Name: "Ghost", MessageText: "m", CreatedAt: time.Now().UTC()}); err == nil {
		t.Fatal("UpdateScheduledTaskRow(missing) = nil error, want not-found (never an insert)")
	}
	if got, err := store.LoadScheduledTask(ctx, "stask-gone"); err != nil || got != nil {
		t.Errorf("UpdateScheduledTaskRow resurrected a missing row: %v, %v", got, err)
	}

	// SetScheduledTaskPinned flips the list-ordering flag.
	if err := store.SetScheduledTaskPinned(ctx, "stask-min", true); err != nil {
		t.Fatalf("SetScheduledTaskPinned: %v", err)
	}
	loaded, err = store.LoadScheduledTask(ctx, "stask-min")
	if err != nil {
		t.Fatalf("LoadScheduledTask (pinned): %v", err)
	}
	if !loaded.Pinned {
		t.Error("pinned after SetScheduledTaskPinned = false, want true")
	}

	// List ordering: pinned first, then soonest next_run_at, unscheduled last.
	t1 := time.Date(2026, 3, 10, 9, 0, 0, 0, time.UTC)
	t2 := t1.Add(24 * time.Hour)
	t3 := t1.Add(48 * time.Hour)
	for _, task := range []ScheduledTask{
		{ID: "stask-soon", ProjectID: testProjectID, Name: "soon", MessageText: "m", NextRunAt: &t1, CreatedAt: t1},
		{ID: "stask-later", ProjectID: testProjectID, Name: "later", MessageText: "m", NextRunAt: &t2, CreatedAt: t2},
		{ID: "stask-hold", ProjectID: testProjectID, Name: "hold", MessageText: "m", CreatedAt: t3},
	} {
		if err := store.SaveScheduledTask(ctx, task); err != nil {
			t.Fatalf("SaveScheduledTask(%s): %v", task.ID, err)
		}
	}
	insertTestProject(t, store.db, "test-project-2")
	other := ScheduledTask{ID: "stask-other", ProjectID: "test-project-2", Name: "other", MessageText: "m", NextRunAt: &t1, CreatedAt: t1}
	if err := store.SaveScheduledTask(ctx, other); err != nil {
		t.Fatalf("SaveScheduledTask(other project): %v", err)
	}

	tasks, err := store.ListScheduledTasks(ctx)
	if err != nil {
		t.Fatalf("ListScheduledTasks: %v", err)
	}
	order := make([]string, 0, len(tasks))
	for _, task := range tasks {
		order = append(order, task.ID)
	}
	// Pinned first (stask-min), then soonest next_run_at: stask-1's advanced
	// firing (2026-03-04 09:30) beats the t1 block; stask-other and stask-soon
	// share t1 so the id tie-break orders them; unscheduled tasks sort last.
	want := []string{"stask-min", "stask-1", "stask-other", "stask-soon", "stask-later", "stask-hold"}
	if !equalStrings(order, want) {
		t.Errorf("ListScheduledTasks order = %v, want %v", order, want)
	}

	// Project scoping.
	scoped, err := store.ListScheduledTasksByProject(ctx, "test-project-2")
	if err != nil {
		t.Fatalf("ListScheduledTasksByProject: %v", err)
	}
	if len(scoped) != 1 || scoped[0].ID != "stask-other" {
		t.Errorf("ListScheduledTasksByProject(other) = %d rows, want exactly stask-other", len(scoped))
	}
	scoped, err = store.ListScheduledTasksByProject(ctx, testProjectID)
	if err != nil {
		t.Fatalf("ListScheduledTasksByProject: %v", err)
	}
	for _, task := range scoped {
		if task.ID == "stask-other" {
			t.Error("ListScheduledTasksByProject leaked a foreign project's task")
		}
	}

	// Due read: next_run_at set and <= at, soonest first (id tie-break on
	// equal firings — stask-other and stask-soon share t1; stask-1's advanced
	// firing 2026-03-04 09:30 is the earliest in the table).
	due, err := store.ListDueScheduledTasks(ctx, t2)
	if err != nil {
		t.Fatalf("ListDueScheduledTasks: %v", err)
	}
	dueOrder := make([]string, 0, len(due))
	for _, task := range due {
		dueOrder = append(dueOrder, task.ID)
	}
	if !equalStrings(dueOrder, []string{"stask-1", "stask-other", "stask-soon", "stask-later"}) {
		t.Errorf("ListDueScheduledTasks(t2) = %v, want [stask-1 stask-other stask-soon stask-later]", dueOrder)
	}
	// One minute before the earliest firing nothing is due; at the firing
	// minute exactly one task is (<= is inclusive).
	due, err = store.ListDueScheduledTasks(ctx, time.Date(2026, 3, 4, 9, 29, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListDueScheduledTasks: %v", err)
	}
	if len(due) != 0 {
		t.Errorf("ListDueScheduledTasks(before the earliest firing) = %d rows, want 0", len(due))
	}
	due, err = store.ListDueScheduledTasks(ctx, time.Date(2026, 3, 4, 9, 30, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("ListDueScheduledTasks: %v", err)
	}
	if len(due) != 1 || due[0].ID != "stask-1" {
		t.Errorf("ListDueScheduledTasks(at the earliest firing) = %d rows, want exactly stask-1", len(due))
	}

	// Delete: the row disappears; the run cascade is pinned in the runs test.
	if err := store.DeleteScheduledTask(ctx, "stask-min"); err != nil {
		t.Fatalf("DeleteScheduledTask: %v", err)
	}
	if got, err := store.LoadScheduledTask(ctx, "stask-min"); err != nil || got != nil {
		t.Fatalf("LoadScheduledTask(deleted) = %v, %v; want nil, nil", got, err)
	}
}

// equalStrings is the tiny slice equality the list tests need (slices.Equal
// is imported elsewhere; keeping this local avoids churn in shared helpers).
func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func TestScheduledTaskRunsRoundTrip(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	defer cleanup()
	ctx := t.Context()

	if err := store.SaveScheduledTask(ctx, ScheduledTask{
		ID: "stask-runs", ProjectID: testProjectID, Name: "Runs", MessageText: "m",
		NextRunAt: &time.Time{}, CreatedAt: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC),
	}); err != nil {
		t.Fatalf("SaveScheduledTask: %v", err)
	}

	s1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	s2 := s1.Add(time.Hour)
	s3 := s2.Add(time.Hour)
	runs := []ScheduledTaskRun{
		{ID: "run-1", TaskID: "stask-runs", SessionID: "", StartedAt: s1, Status: ScheduledRunSkipped, Error: ""},
		{ID: "run-2", TaskID: "stask-runs", SessionID: sessionID, StartedAt: s2, Status: ScheduledRunDispatched, Error: ""},
		{ID: "run-3", TaskID: "stask-runs", SessionID: "ghost-session", StartedAt: s3, Status: ScheduledRunFailed, Error: "no LLM provider configured"},
	}
	for _, run := range runs {
		if err := store.SaveScheduledTaskRun(ctx, run); err != nil {
			t.Fatalf("SaveScheduledTaskRun(%s): %v", run.ID, err)
		}
	}

	// A run for a missing task fails on the FK.
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{
		ID: "run-orphan", TaskID: "stask-missing", StartedAt: s1, Status: ScheduledRunDispatched,
	}); err == nil {
		t.Fatal("SaveScheduledTaskRun for a missing task = nil error, want an FK violation")
	}
	// Empty identity is rejected up front.
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{TaskID: "stask-runs", StartedAt: s1, Status: ScheduledRunDispatched}); err == nil {
		t.Fatal("SaveScheduledTaskRun with empty id = nil error, want an identity error")
	}
	// An unknown status is rejected by the CHECK constraint.
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{
		ID: "run-bad", TaskID: "stask-runs", StartedAt: s1, Status: "pending",
	}); err == nil {
		t.Fatal("SaveScheduledTaskRun with status pending = nil error, want a CHECK violation")
	}

	// Newest first, full field fidelity, empty session_id preserved.
	loaded, err := store.ListScheduledTaskRuns(ctx, "stask-runs")
	if err != nil {
		t.Fatalf("ListScheduledTaskRuns: %v", err)
	}
	if len(loaded) != 3 {
		t.Fatalf("ListScheduledTaskRuns = %d rows, want 3", len(loaded))
	}
	if loaded[0].ID != "run-3" || loaded[1].ID != "run-2" || loaded[2].ID != "run-1" {
		t.Errorf("run order = [%s %s %s], want [run-3 run-2 run-1] (newest first)",
			loaded[0].ID, loaded[1].ID, loaded[2].ID)
	}
	if loaded[0].SessionID != "ghost-session" || loaded[0].Status != ScheduledRunFailed || loaded[0].Error != "no LLM provider configured" {
		t.Errorf("run-3 round-trip = %+v, want full fidelity", loaded[0])
	}
	if !loaded[1].StartedAt.Equal(s2) {
		t.Errorf("run-2 started_at = %v, want %v", loaded[1].StartedAt, s2)
	}
	if loaded[2].SessionID != "" {
		t.Errorf("run-1 session_id = %q, want empty (the skip created no session)", loaded[2].SessionID)
	}

	// A dispatched run can fail afterwards; the update records why.
	if err := store.UpdateScheduledTaskRunStatus(ctx, "run-2", ScheduledRunFailed, "send rejected: session busy"); err != nil {
		t.Fatalf("UpdateScheduledTaskRunStatus: %v", err)
	}
	loaded, err = store.ListScheduledTaskRuns(ctx, "stask-runs")
	if err != nil {
		t.Fatalf("ListScheduledTaskRuns (update): %v", err)
	}
	var run2 *ScheduledTaskRun
	for i := range loaded {
		if loaded[i].ID == "run-2" {
			run2 = &loaded[i]
		}
	}
	if run2 == nil || run2.Status != ScheduledRunFailed || run2.Error != "send rejected: session busy" {
		t.Errorf("run-2 after update = %+v, want failed with the error text", run2)
	}
	// The update path enforces the status CHECK as well.
	if err := store.UpdateScheduledTaskRunStatus(ctx, "run-2", "queued", ""); err == nil {
		t.Fatal("UpdateScheduledTaskRunStatus to queued = nil error, want a CHECK violation")
	}

	// Deleting the session keeps the run rows: the ledger is task-owned
	// history (session_id is a soft reference, not an FK).
	if err := store.DeleteSession(ctx, sessionID); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	loaded, err = store.ListScheduledTaskRuns(ctx, "stask-runs")
	if err != nil {
		t.Fatalf("ListScheduledTaskRuns (session deleted): %v", err)
	}
	if len(loaded) != 3 {
		t.Errorf("runs after session deletion = %d, want 3 (history outlives the session)", len(loaded))
	}

	// Deleting the task cascades the runs but preserves the sessions' markers.
	markerTask := ScheduledTask{
		ID: "stask-marker", ProjectID: testProjectID, Name: "Marker", MessageText: "m",
		CreatedAt: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC),
	}
	if err := store.SaveScheduledTask(ctx, markerTask); err != nil {
		t.Fatalf("SaveScheduledTask(marker): %v", err)
	}
	if err := store.SaveSession(ctx, SessionInfo{
		ID: "sess-marker", ProjectID: testProjectID, Name: "Marker session", ScheduledTaskID: markerTask.ID,
		CreatedAt: "2026-03-01T09:00:00Z",
	}); err != nil {
		t.Fatalf("SaveSession(marker): %v", err)
	}
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{
		ID: "run-marker", TaskID: "stask-marker", SessionID: "sess-marker",
		StartedAt: s1, Status: ScheduledRunDispatched,
	}); err != nil {
		t.Fatalf("SaveScheduledTaskRun(marker): %v", err)
	}
	if err := store.DeleteScheduledTask(ctx, "stask-marker"); err != nil {
		t.Fatalf("DeleteScheduledTask: %v", err)
	}
	if runs, err := store.ListScheduledTaskRuns(ctx, "stask-marker"); err != nil || len(runs) != 0 {
		t.Errorf("runs after task deletion = %d, %v; want 0 (FK cascade)", len(runs), err)
	}
	if got, err := store.LoadSession(ctx, "sess-marker"); err != nil || got == nil || got.ScheduledTaskID != markerTask.ID || got.ScheduledTaskRecurring {
		t.Errorf("one-shot after task deletion = %+v, %v", got, err)
	}
}

func TestScheduledTaskRunSummaries(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()

	// Two tasks; one will carry a ledger, the other never runs.
	for _, id := range []string{"stask-sum-a", "stask-sum-b"} {
		if err := store.SaveScheduledTask(ctx, ScheduledTask{
			ID: id, ProjectID: testProjectID, Name: "Sum " + id, MessageText: "m",
			CreatedAt: time.Date(2026, 3, 1, 8, 0, 0, 0, time.UTC),
		}); err != nil {
			t.Fatalf("SaveScheduledTask(%s): %v", id, err)
		}
	}

	// Empty id list: no query, empty map.
	if got, err := store.ListScheduledTaskRunSummaries(ctx, nil); err != nil || len(got) != 0 {
		t.Fatalf("ListScheduledTaskRunSummaries(nil) = %v, %v; want an empty map", got, err)
	}
	// No runs yet: nothing appears (the caller seeds zero summaries).
	summaries, err := store.ListScheduledTaskRunSummaries(ctx, []string{"stask-sum-a", "stask-sum-b"})
	if err != nil {
		t.Fatalf("ListScheduledTaskRunSummaries: %v", err)
	}
	if len(summaries) != 0 {
		t.Fatalf("summaries for runless tasks = %d entries, want 0", len(summaries))
	}

	s1 := time.Date(2026, 3, 1, 9, 0, 0, 0, time.UTC)
	s2 := s1.Add(time.Hour)
	runs := []ScheduledTaskRun{
		{ID: "sum-run-1", TaskID: "stask-sum-a", StartedAt: s1, Status: ScheduledRunFailed, Error: "provider down"},
		{ID: "sum-run-2", TaskID: "stask-sum-a", SessionID: "sess-x", StartedAt: s2, Status: ScheduledRunDispatched},
		{ID: "sum-run-3", TaskID: "stask-sum-b", StartedAt: s1, Status: ScheduledRunSkipped, Error: "busy"},
	}
	for _, run := range runs {
		if err := store.SaveScheduledTaskRun(ctx, run); err != nil {
			t.Fatalf("SaveScheduledTaskRun(%s): %v", run.ID, err)
		}
	}

	summaries, err = store.ListScheduledTaskRunSummaries(ctx, []string{"stask-sum-a", "stask-sum-b", "stask-unknown"})
	if err != nil {
		t.Fatalf("ListScheduledTaskRunSummaries: %v", err)
	}
	a := summaries["stask-sum-a"]
	if a.TaskID != "stask-sum-a" || a.Total != 2 || a.Dispatched != 1 || a.Failed != 1 || a.Skipped != 0 {
		t.Errorf("task A summary = %+v, want total=2 dispatched=1 failed=1 skipped=0", a)
	}
	if a.Last == nil || a.Last.ID != "sum-run-2" || a.Last.Status != ScheduledRunDispatched ||
		a.Last.SessionID != "sess-x" || a.Last.TaskID != "stask-sum-a" {
		t.Errorf("task A last run = %+v, want sum-run-2 dispatched into sess-x", a.Last)
	}
	b := summaries["stask-sum-b"]
	if b.Total != 1 || b.Skipped != 1 || b.Last == nil || b.Last.ID != "sum-run-3" || b.Last.Error != "busy" {
		t.Errorf("task B summary = %+v, want one skipped run carrying its error", b)
	}
	if _, present := summaries["stask-unknown"]; present {
		t.Error("an id without a ledger must not appear in the summaries")
	}

	// The summary's "last" agrees with ListScheduledTaskRuns' first row
	// (the two reads share the newest-first ordering).
	runsA, err := store.ListScheduledTaskRuns(ctx, "stask-sum-a")
	if err != nil || len(runsA) == 0 || runsA[0].ID != a.Last.ID {
		t.Errorf("newest-run disagreement: ListScheduledTaskRuns[0]=%v, summary.Last=%v (err=%v)", runsA, a.Last, err)
	}
}

func TestSessionScheduledTaskMarker(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()

	// A session born from a dispatch carries the marker from creation.
	marked := SessionInfo{
		ID: "sess-marked", ProjectID: testProjectID, Name: "Scheduled session",
		CreatedAt: "2026-03-01T09:30:00Z", ScheduledTaskID: "stask-1", ScheduledTaskRecurring: true,
	}
	if err := store.SaveSession(ctx, marked); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	plain := SessionInfo{
		ID: "sess-plain", ProjectID: testProjectID, Name: "Plain session",
		CreatedAt: "2026-03-01T10:00:00Z",
	}
	if err := store.SaveSession(ctx, plain); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	// LoadSession carries the marker; ordinary sessions carry the empty one.
	loaded, err := store.LoadSession(ctx, "sess-marked")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if loaded.ScheduledTaskID != "stask-1" || !loaded.ScheduledTaskRecurring {
		t.Errorf("LoadSession marker = %q, want stask-1", loaded.ScheduledTaskID)
	}
	loaded, err = store.LoadSession(ctx, "sess-plain")
	if err != nil {
		t.Fatalf("LoadSession: %v", err)
	}
	if loaded.ScheduledTaskID != "" || loaded.ScheduledTaskRecurring {
		t.Errorf("LoadSession marker (plain) = %q, want empty", loaded.ScheduledTaskID)
	}

	// The list queries carry the marker.
	for name, list := range map[string]func() ([]SessionInfo, error){
		"ListSessions": func() ([]SessionInfo, error) { return store.ListSessions(ctx) },
		"ListSessionsByProject": func() ([]SessionInfo, error) {
			return store.ListSessionsByProject(ctx, testProjectID)
		},
	} {
		sessions, err := list()
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		byID := map[string]SessionInfo{}
		for _, info := range sessions {
			byID[info.ID] = info
		}
		if got := byID[marked.ID]; got.ScheduledTaskID != marked.ScheduledTaskID || !got.ScheduledTaskRecurring {
			t.Errorf("%s recurring origin = %+v", name, got)
		}
		if got, ok := byID[plain.ID]; !ok || got.ScheduledTaskID != "" || got.ScheduledTaskRecurring {
			t.Errorf("%s ordinary session = %+v", name, got)
		}
	}

	// A plain save of a loaded row preserves the marker (it is a
	// creation-time stamp, not an updatable field of SaveSession).
	reloaded, err := store.LoadSession(ctx, "sess-marked")
	if err != nil {
		t.Fatalf("LoadSession (resave): %v", err)
	}
	reloaded.ScheduledTaskID = ""
	reloaded.ScheduledTaskRecurring = false
	reloaded.Archived = true
	if err := store.SaveSession(ctx, *reloaded); err != nil {
		t.Fatalf("SaveSession (resave): %v", err)
	}
	loaded, err = store.LoadSession(ctx, "sess-marked")
	if err != nil {
		t.Fatalf("LoadSession (resave): %v", err)
	}
	if loaded.ScheduledTaskID != "stask-1" || !loaded.ScheduledTaskRecurring {
		t.Errorf("marker after plain resave = %q, want stask-1 (preserved)", loaded.ScheduledTaskID)
	}

	second := marked
	second.ID = "sess-second"
	if err := store.SaveSession(ctx, second); err != nil {
		t.Fatal(err)
	}
	adopted, err := store.ListSessionsByScheduledTask(ctx, "stask-1")
	if err != nil {
		t.Fatalf("ListSessionsByScheduledTask: %v", err)
	}
	if len(adopted) != 2 {
		t.Fatalf("ListSessionsByScheduledTask = %d sessions, want 2", len(adopted))
	}
	for _, info := range adopted {
		if info.ScheduledTaskID != "stask-1" || !info.ScheduledTaskRecurring {
			t.Errorf("adopted session %s marker = %q, want stask-1", info.ID, info.ScheduledTaskID)
		}
	}
	none, err := store.ListSessionsByScheduledTask(ctx, "stask-none")
	if err != nil {
		t.Fatalf("ListSessionsByScheduledTask(unknown): %v", err)
	}
	if len(none) != 0 {
		t.Errorf("ListSessionsByScheduledTask(unknown) = %d sessions, want 0", len(none))
	}
}

// TestScheduledTaskTimestampsAreZoneCanonical pins the MUST FIX
// zone-mismatch regression: every scheduled-feature timestamp is stored in
// ONE canonical zone-free form (UTC RFC3339), whatever zone the writer's
// time.Time carries, and the due filter's TEXT comparison stays
// chronological. Before the fix, the authoring path stored "+0000 UTC"
// driver strings while the engine wrote "+0300 MSK" ones, and
// `next_run_at <= ?` compared the zone suffixes instead of the instants —
// a MSK user's 09:00 one-shot fired at 06:00 local.
func TestScheduledTaskTimestampsAreZoneCanonical(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()

	msk := time.FixedZone("MSK", 3*3600)
	// A 09:00 MSK one-shot: written by the authoring path, whose parsed
	// RFC3339 instant carries the writer's zone here.
	firingMSK := time.Date(2026, 12, 30, 9, 0, 0, 0, msk)
	firingUTC := firingMSK.In(time.UTC) // 06:00Z — the same instant
	task := ScheduledTask{
		ID: "zone-1", ProjectID: testProjectID, Name: "Zone", MessageText: "m",
		NextRunAt: &firingMSK, CreatedAt: time.Date(2026, 12, 29, 9, 0, 0, 0, msk),
	}
	if err := store.SaveScheduledTask(ctx, task); err != nil {
		t.Fatalf("SaveScheduledTask: %v", err)
	}

	// The stored representation is canonical UTC RFC3339 (no zone suffix).
	var stored string
	if err := store.db.QueryRowContext(ctx, `SELECT CAST(next_run_at AS TEXT) FROM scheduled_tasks WHERE id = 'zone-1'`).Scan(&stored); err != nil {
		t.Fatalf("read stored next_run_at: %v", err)
	}
	if want := "2026-12-30T06:00:00.000000000Z"; stored != want {
		t.Fatalf("stored next_run_at = %q, want the canonical UTC RFC3339 %q", stored, want)
	}

	// The due read compares instants, not zone-labeled strings: an `at`
	// bound one minute before the firing (in ANY zone — local here) is
	// not due; at the firing it is.
	before := firingMSK.Add(-time.Minute).In(time.Local) // zone-mismatched bound
	due, err := store.ListDueScheduledTasks(ctx, before)
	if err != nil {
		t.Fatalf("ListDueScheduledTasks(before): %v", err)
	}
	if len(due) != 0 {
		t.Errorf("ListDueScheduledTasks(before the firing) = %d tasks, want 0 (a zone-suffix comparison would fire it early)", len(due))
	}
	due, err = store.ListDueScheduledTasks(ctx, firingUTC)
	if err != nil {
		t.Fatalf("ListDueScheduledTasks(at): %v", err)
	}
	if len(due) != 1 || due[0].ID != "zone-1" {
		t.Errorf("ListDueScheduledTasks(at the firing) = %v, want exactly zone-1", due)
	}

	// The engine's terminal write (local-labeled instants) lands in the
	// same canonical form, so the two writers never mix representations.
	nextLocal := time.Date(2026, 12, 31, 9, 0, 0, 0, time.Local)
	if err := store.UpdateScheduledTaskSchedule(ctx, "zone-1", &firingUTC, &nextLocal, &firingUTC); err != nil {
		t.Fatalf("UpdateScheduledTaskSchedule: %v", err)
	}
	if err := store.db.QueryRowContext(ctx, `SELECT CAST(next_run_at AS TEXT) FROM scheduled_tasks WHERE id = 'zone-1'`).Scan(&stored); err != nil {
		t.Fatalf("read stored next_run_at (advance): %v", err)
	}
	if want := nextLocal.UTC().Format(scheduledTimeLayout); stored != want {
		t.Fatalf("stored next_run_at after advance = %q, want the canonical %q", stored, want)
	}

	// The ledger's started_at shares the canonical form, so the
	// newest-first ordering compares chronologically across zones.
	runLocal := time.Date(2026, 12, 30, 9, 0, 0, 0, msk)
	if err := store.SaveScheduledTaskRun(ctx, ScheduledTaskRun{
		ID: "zone-run", TaskID: "zone-1", StartedAt: runLocal, Status: ScheduledRunDispatched,
	}); err != nil {
		t.Fatalf("SaveScheduledTaskRun: %v", err)
	}
	var runStored string
	if err := store.db.QueryRowContext(ctx, `SELECT CAST(started_at AS TEXT) FROM scheduled_task_runs WHERE id = 'zone-run'`).Scan(&runStored); err != nil {
		t.Fatalf("read stored started_at: %v", err)
	}
	if want := runLocal.UTC().Format(scheduledTimeLayout); runStored != want {
		t.Fatalf("stored started_at = %q, want the canonical %q", runStored, want)
	}
}

// TestScheduledTasksMigrationIdempotent pins the additive migration on a
// file-backed database shaped like a pre-scheduling install: the sessions
// table without the marker column and no scheduled-task tables. Reopening
// the store migrates (column + tables), a second reopening is a no-op, and
// the pre-existing row survives both with the empty marker.
func TestScheduledTasksMigrationIdempotent(t *testing.T) {
	dbPath := filepath.Join(runtimeTempDir(t), "scheduled-migration.db")
	dsn := "file:" + dbPath + "?_pragma=busy_timeout(2000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"

	// Open 1: a pre-scheduling install — sessions WITHOUT the marker column
	// (workspace_binding present: the release immediately before the feature).
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	if _, err := db.ExecContext(t.Context(), `
		CREATE TABLE sessions (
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
			workspace_binding TEXT NOT NULL DEFAULT ''
		);
		INSERT INTO sessions (id, project_id, name, created_at)
		VALUES ('sess-legacy', ?, 'Legacy session', '2026-02-01T10:00:00Z');
	`, testProjectID); err != nil {
		t.Fatalf("failed to seed pre-scheduling database: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	// Open 2: the store migrates — marker column added, tables created, and
	// the legacy row reads back with the empty marker.
	db, err = sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to reopen db: %v", err)
	}
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("reopening the store over a pre-scheduling database failed: %v", err)
	}
	if !store.columnExists("sessions", "scheduled_task_id") {
		t.Fatal("sessions.scheduled_task_id missing after migration")
	}
	legacy, err := store.LoadSession(t.Context(), "sess-legacy")
	if err != nil || legacy == nil {
		t.Fatalf("legacy session after migration = %v, %v; want the surviving row", legacy, err)
	}
	if legacy.ScheduledTaskID != "" || legacy.ScheduledTaskRecurring {
		t.Errorf("legacy session marker = %q, want empty (no scheduled origin)", legacy.ScheduledTaskID)
	}
	migrated := scheduledTaskFixture("stask-mig", time.Date(2026, 3, 5, 9, 30, 0, 0, time.UTC))
	if err := store.SaveScheduledTask(t.Context(), migrated); err != nil {
		t.Fatalf("SaveScheduledTask (migrated db): %v", err)
	}
	spawned := *legacy
	spawned.ID = "sess-migrated"
	spawned.ScheduledTaskID = migrated.ID
	spawned.ScheduledTaskRecurring = true
	if err := store.SaveSession(t.Context(), spawned); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	// Open 3: the migration is idempotent — no error, no data loss.
	db, err = sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to reopen db again: %v", err)
	}
	defer func() { _ = db.Close() }()
	reopened, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("reopening the migrated store failed: %v", err)
	}
	loaded, err := reopened.LoadScheduledTask(t.Context(), "stask-mig")
	if err != nil || loaded == nil {
		t.Fatalf("LoadScheduledTask after reopen = %v, %v; want the surviving row", loaded, err)
	}
	assertScheduledTaskEqual(t, *loaded, migrated)
	legacy, err = reopened.LoadSession(t.Context(), "sess-legacy")
	if err != nil || legacy == nil {
		t.Fatalf("legacy session after reopen = %v, %v; want the surviving row", legacy, err)
	}
	if legacy.ScheduledTaskID != "" || legacy.ScheduledTaskRecurring {
		t.Errorf("ordinary session changed: %+v", legacy)
	}
	if got, err := reopened.LoadSession(t.Context(), spawned.ID); err != nil || got == nil || got.ScheduledTaskID != migrated.ID || !got.ScheduledTaskRecurring {
		t.Fatalf("spawned after reopen = %+v, %v", got, err)
	}
	var markerIndexes int
	if err := db.QueryRowContext(t.Context(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_sessions_scheduled_task'`).Scan(&markerIndexes); err != nil {
		t.Fatalf("failed to query marker index: %v", err)
	}
	if markerIndexes != 1 {
		t.Errorf("idx_sessions_scheduled_task count = %d, want 1", markerIndexes)
	}
}

func TestScheduledOriginMigrationBackfillsOnlyOnce(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	ctx := t.Context()
	task := scheduledTaskFixture("daily", time.Now().UTC())
	task.Recurrence = json.RawMessage(`{"kind":"daily","time":"09:00"}`)
	if err := store.SaveScheduledTask(ctx, task); err != nil {
		t.Fatal(err)
	}
	broken := task
	broken.ID, broken.Recurrence = "broken", json.RawMessage(`not-json`)
	if err := store.SaveScheduledTask(ctx, broken); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{task.ID, broken.ID, "gone"} {
		if err := store.SaveSession(ctx, SessionInfo{ID: id, ProjectID: testProjectID, Name: id, CreatedAt: "2026-03-01T10:00:00Z", Archived: true, ScheduledTaskID: id}); err != nil {
			t.Fatal(err)
		}
	}
	// Recreate the intermediate schema that stored the ID alone.
	if _, err := store.db.ExecContext(ctx, `ALTER TABLE sessions DROP COLUMN scheduled_task_recurring`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		reopened, err := NewSQLiteSessionStore(store.db)
		if err != nil {
			t.Fatal(err)
		}
		for _, id := range []string{task.ID, broken.ID, "gone"} {
			got, err := reopened.LoadSession(ctx, id)
			if err != nil || got == nil || !got.Archived || got.ScheduledTaskID != id || got.ScheduledTaskRecurring != (id == task.ID) {
				t.Fatalf("migrated %s = %+v, %v", id, got, err)
			}
		}
		task.Recurrence = nil
		if err := reopened.SaveScheduledTask(ctx, task); err != nil {
			t.Fatal(err)
		}
	}
}
