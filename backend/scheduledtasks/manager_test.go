package scheduledtasks

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core/conductor"

	_ "modernc.org/sqlite"
)

// ---------------------------------------------------------------------------
// Test seams: the real SQLite store (the production persistence path) with
// faked session-manager and backend-API surfaces.
// ---------------------------------------------------------------------------

const testProjectID = "sched-test-project"

// openStore opens the real in-memory SQLite store with the projects FK
// table and one project row (the session package's test-setup contract).
func openStore(t *testing.T) *session.SQLiteSessionStore {
	t.Helper()
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatalf("open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	ctx := context.Background()
	for _, pragma := range []string{"PRAGMA journal_mode=WAL", "PRAGMA foreign_keys=ON"} {
		if _, err := db.ExecContext(ctx, pragma); err != nil {
			t.Fatalf("%s: %v", pragma, err)
		}
	}
	if _, err := db.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS projects (
			id TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			workspace_path TEXT NOT NULL,
			is_external BOOLEAN NOT NULL DEFAULT 0,
			created_at TIMESTAMP NOT NULL,
			last_active_at TIMESTAMP
		);
	`); err != nil {
		t.Fatalf("create projects table: %v", err)
	}
	abs := filepath.Join(t.TempDir(), "ws")
	if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, name, workspace_path, created_at) VALUES (?, ?, ?, ?)`,
		testProjectID, "Test Project", abs, time.Now().Format(time.RFC3339)); err != nil {
		t.Fatalf("insert project: %v", err)
	}
	store, err := session.NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("create store: %v", err)
	}
	return store
}

// createdSession records one target-session creation.
type createdSession struct {
	info     session.SessionInfo
	taskID   string
	repoPath string
}

// seedCall records one attachment-seeding call.
type seedCall struct {
	sessionID string
	docs      []conductor.Attachment
	images    []session.ImageSeed
}

// unstaged records one attachment-unstaging call (the dispatch rollback).
type unstaged struct {
	sessionID    string
	attachmentID string
}

// fakeSessions fakes SessionAPI.
type fakeSessions struct {
	mu        sync.Mutex
	next      int
	created   []createdSession
	statuses  map[string]session.SessionRuntimeStatus
	seeded    []seedCall
	unstaged  []unstaged
	removeErr error
}

func (f *fakeSessions) CreateScheduledSession(projectID, repositoryPath, name, scheduledTaskID string, recurring bool) (*session.SessionInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.next++
	info := session.SessionInfo{
		ID:              fmt.Sprintf("sess-%d", f.next),
		ProjectID:       projectID,
		Name:            name,
		CreatedAt:       time.Now().Format(time.RFC3339),
		ScheduledTaskID: scheduledTaskID, ScheduledTaskRecurring: recurring,
	}
	f.created = append(f.created, createdSession{info: info, taskID: scheduledTaskID, repoPath: repositoryPath})
	return &info, nil
}

func (f *fakeSessions) GetSessionRuntimeStatus(sessionID string) (session.SessionRuntimeStatus, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if status, ok := f.statuses[sessionID]; ok {
		return status, nil
	}
	return session.SessionRuntimeStatus{}, nil
}

func (f *fakeSessions) SeedSessionPendingAttachments(sessionID string, docs []conductor.Attachment, images []session.ImageSeed) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seeded = append(f.seeded, seedCall{sessionID: sessionID, docs: docs, images: images})
	return nil
}

func (f *fakeSessions) RemovePendingAttachment(sessionID, attachmentID string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.removeErr != nil {
		return f.removeErr
	}
	f.unstaged = append(f.unstaged, unstaged{sessionID: sessionID, attachmentID: attachmentID})
	return nil
}

func (f *fakeSessions) unstagedIDs() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	ids := make([]string, 0, len(f.unstaged))
	for _, u := range f.unstaged {
		ids = append(ids, u.attachmentID)
	}
	return ids
}

// workdirCall records one workdir-insertion call.
type workdirCall struct {
	sessionID   string
	path        string
	description string
}

// removedTaskDir records one engine-side task-dir sweep.
type removedTaskDir struct {
	projectID string
	taskID    string
}

// fakeAPI fakes BackendAPI.
type fakeAPI struct {
	mu          sync.Mutex
	sends       []SendRequest
	sendErr     error
	sendHook    func(req SendRequest) error // runs before the default behavior when set
	roots       map[string]string
	rootErr     error
	bindErr     error
	boundRoot   string
	boundChoice FrozenWorkspace
	boundStore  *session.SQLiteSessionStore
	workdirs    []workdirCall
	workErr     error
	removedDirs []removedTaskDir
	schedN      int
	sessN       int
	appCtx      context.Context
}

func (*fakeAPI) ValidateMessage(string, []string, []string, []string) error { return nil }

func (f *fakeAPI) SendMessage(req SendRequest) error {
	f.mu.Lock()
	hook := f.sendHook
	f.mu.Unlock()
	if hook != nil {
		if err := hook(req); err != nil {
			return err
		}
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.sendErr != nil {
		return f.sendErr
	}
	f.sends = append(f.sends, req)
	return nil
}

func (f *fakeAPI) ProjectRoot(projectID string, _ *FrozenWorkspace) (string, error) {
	if f.rootErr != nil {
		return "", f.rootErr
	}
	if path, ok := f.roots[projectID]; ok {
		return path, nil
	}
	return "/test/repo", nil
}

func (f *fakeAPI) CreateWorkspaceSession(ctx context.Context, info session.SessionInfo, root string, choice FrozenWorkspace) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boundRoot, f.boundChoice = root, choice
	if f.bindErr != nil {
		return f.bindErr
	}
	return f.boundStore.SaveSession(ctx, info)
}

func (f *fakeAPI) InsertSessionWorkDir(sessionID, path, description string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.workErr != nil {
		return f.workErr
	}
	f.workdirs = append(f.workdirs, workdirCall{sessionID: sessionID, path: path, description: description})
	return nil
}

func (f *fakeAPI) RemoveTaskDir(projectID, taskID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removedDirs = append(f.removedDirs, removedTaskDir{projectID: projectID, taskID: taskID})
}

func (f *fakeAPI) removedDir(projectID, taskID string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, d := range f.removedDirs {
		if d.projectID == projectID && d.taskID == taskID {
			return true
		}
	}
	return false
}

func (f *fakeAPI) EmitScheduledChanged() {
	f.mu.Lock()
	f.schedN++
	f.mu.Unlock()
}

func (f *fakeAPI) EmitSessionsChanged() {
	f.mu.Lock()
	f.sessN++
	f.mu.Unlock()
}

func (f *fakeAPI) AppCtx() context.Context {
	if f.appCtx != nil {
		return f.appCtx
	}
	return context.Background()
}

// newEngine builds a Manager over the real store with the given seams.
func newEngine(t *testing.T, store *session.SQLiteSessionStore, sess *fakeSessions, api *fakeAPI, loc *time.Location) *Manager {
	t.Helper()
	mgr, err := NewManager(Deps{
		Store:    store,
		Sessions: sess,
		API:      api,
		Logger:   slog.New(slog.NewTextHandler(io.Discard, nil)),
		Location: loc,
	})
	if err != nil {
		t.Fatalf("NewManager: %v", err)
	}
	return mgr
}

// saveTask persists a task with the given schedule; a nil recurrence is a
// one-shot.
func saveTask(t *testing.T, store *session.SQLiteSessionStore, id string, nextRun time.Time, recurrence json.RawMessage) session.ScheduledTask {
	t.Helper()
	task := session.ScheduledTask{
		ID:            id,
		ProjectID:     testProjectID,
		Name:          "Task " + id,
		MessageText:   "run the checklist",
		NextRunAt:     &nextRun,
		Recurrence:    recurrence,
		SingleSession: false,
		CreatedAt:     time.Now().UTC(),
	}
	if err := store.SaveScheduledTask(context.Background(), task); err != nil {
		t.Fatalf("save task: %v", err)
	}
	return task
}

func mustLoadTask(t *testing.T, store *session.SQLiteSessionStore, id string) *session.ScheduledTask {
	t.Helper()
	task, err := store.LoadScheduledTask(context.Background(), id)
	if err != nil {
		t.Fatalf("load task: %v", err)
	}
	return task
}

func mustListRuns(t *testing.T, store *session.SQLiteSessionStore, taskID string) []session.ScheduledTaskRun {
	t.Helper()
	runs, err := store.ListScheduledTaskRuns(context.Background(), taskID)
	if err != nil {
		t.Fatalf("list runs: %v", err)
	}
	return runs
}

// ---------------------------------------------------------------------------
// Engine behavior
// ---------------------------------------------------------------------------

func TestTickIntervalCoalescesMissedWeeks(t *testing.T) {
	store := openStore(t)
	api := &fakeAPI{}
	mgr := newEngine(t, store, &fakeSessions{}, api, time.UTC)
	saveTask(t, store, "biweekly", at(2026, 3, 2, 9, 0, time.UTC),
		json.RawMessage(`{"kind":"weekly","time":"09:00","interval":2,"weekdays":[1,3]}`))
	now := at(2026, 3, 23, 10, 0, time.UTC)
	mgr.Tick(context.Background(), now)
	mgr.Tick(context.Background(), now.Add(time.Minute))
	if len(api.sends) != 1 || len(mustListRuns(t, store, "biweekly")) != 1 {
		t.Fatal("expected exactly one catch-up dispatch and ledger entry")
	}
	next := mustLoadTask(t, store, "biweekly").NextRunAt
	if next == nil || !next.Equal(at(2026, 3, 30, 9, 0, time.UTC)) {
		t.Fatalf("next = %v, want Monday March 30 at 09:00", next)
	}
}

func TestTickRecurringDailyAdvancesPastNow(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	// Daily 09:00, anchor Monday 09:00; the tick observes Friday 08:00 —
	// four missed firings collapse into one.
	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "daily-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	now := time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC)

	mgr.Tick(context.Background(), now)

	if got := len(api.sends); got != 1 {
		t.Fatalf("sends = %d, want 1 (missed intervals collapse)", got)
	}
	task := mustLoadTask(t, store, "daily-1")
	if task.NextRunAt == nil || !task.NextRunAt.Equal(time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)) {
		t.Errorf("next_run_at = %v, want 2026-03-06 09:00", task.NextRunAt)
	}
	if task.LastRunAt == nil || !task.LastRunAt.Equal(now) {
		t.Errorf("last_run_at = %v, want %v", task.LastRunAt, now)
	}

	// Run ledger: one dispatched row pointing at the created session.
	runs := mustListRuns(t, store, "daily-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunDispatched {
		t.Fatalf("runs = %+v, want one dispatched", runs)
	}
	if runs[0].SessionID != "sess-1" {
		t.Errorf("run session = %q, want sess-1", runs[0].SessionID)
	}
	if !runs[0].StartedAt.Equal(now) {
		t.Errorf("run started_at = %v, want %v", runs[0].StartedAt, now)
	}

	// The session was created named after the task, marked with the task id.
	if len(sess.created) != 1 {
		t.Fatalf("created sessions = %d, want 1", len(sess.created))
	}
	if sess.created[0].info.Name != "Task daily-1" || sess.created[0].taskID != "daily-1" {
		t.Errorf("created session = %+v, want named after the task and marked", sess.created[0])
	}

	// The change was announced.
	if api.schedN != 1 {
		t.Errorf("scheduled:changed emissions = %d, want 1", api.schedN)
	}
	if api.sessN != 1 {
		t.Errorf("sessions:changed emissions = %d, want 1", api.sessN)
	}

	// A second tick at the same instant fires nothing more.
	mgr.Tick(context.Background(), now)
	if len(api.sends) != 1 {
		t.Errorf("second tick sends = %d, want 1", len(api.sends))
	}
}

func TestTickAdvanceAcrossDST(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, nyc)

	// Daily 09:00 New York; the anchor sits before the 2026-03-08 spring
	// forward, the tick after it — the advance lands on the first post-now
	// 09:00 wall-clock, on the EDT side of the transition.
	anchor := time.Date(2026, 3, 6, 9, 0, 0, 0, nyc)
	saveTask(t, store, "dst-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	now := time.Date(2026, 3, 10, 7, 30, 0, 0, nyc)

	mgr.Tick(context.Background(), now)

	task := mustLoadTask(t, store, "dst-1")
	want := time.Date(2026, 3, 10, 9, 0, 0, 0, nyc)
	if task.NextRunAt == nil || !task.NextRunAt.Equal(want) {
		t.Errorf("next_run_at = %v, want %v (EDT)", task.NextRunAt, want)
	}
	if got := len(api.sends); got != 1 {
		t.Fatalf("sends = %d, want 1", got)
	}
}

func TestTickOneShotDispatchedAndDeleted(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "once-1", due, nil) // no recurrence = one-shot
	now := due.Add(30 * time.Second)

	mgr.Tick(context.Background(), now)

	if got := len(api.sends); got != 1 {
		t.Fatalf("sends = %d, want 1", got)
	}
	if got := len(sess.created); got != 1 {
		t.Fatalf("created sessions = %d, want 1", got)
	}
	// The task is gone (its run row cascades with it — the ledger of a
	// deleted one-shot is its session and the log).
	if task := mustLoadTask(t, store, "once-1"); task != nil {
		t.Error("one-shot still exists after firing, want deleted")
	}
	if got, err := store.LoadSession(t.Context(), sess.created[0].info.ID); err != nil || got == nil || got.ScheduledTaskID != "once-1" || got.ScheduledTaskRecurring {
		t.Fatalf("one-shot origin after automatic deletion: %+v, %v", got, err)
	}
	if runs := mustListRuns(t, store, "once-1"); len(runs) != 0 {
		t.Errorf("runs after delete = %d, want 0 (cascade)", len(runs))
	}
	if api.schedN != 1 {
		t.Errorf("scheduled:changed emissions = %d, want 1", api.schedN)
	}
}

func TestTickSingleSessionReusesDedicatedSession(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "ded-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	task := mustLoadTask(t, store, "ded-1")
	task.SingleSession = true
	if err := store.SaveScheduledTask(context.Background(), *task); err != nil {
		t.Fatalf("resave task: %v", err)
	}

	// First firing: no dedicated session — a named one is spawned and
	// marked (the marker makes the store's adoption read find it).
	now1 := anchor.Add(time.Minute)
	mgr.Tick(context.Background(), now1)
	if len(sess.created) != 1 {
		t.Fatalf("first firing created sessions = %d, want 1", len(sess.created))
	}
	dedicated := sess.created[0].info.ID
	if got, err := store.LoadSession(t.Context(), dedicated); err != nil || got == nil || got.ScheduledTaskID != "ded-1" || !got.ScheduledTaskRecurring {
		t.Fatalf("dedicated session origin: %+v, %v", got, err)
	}

	// Advance to the next firing with the dedicated session idle: the
	// firing reuses it — no new session, no workspace threading.
	task = mustLoadTask(t, store, "ded-1")
	now2 := *task.NextRunAt
	mgr.Tick(context.Background(), now2)
	if len(sess.created) != 1 {
		t.Errorf("second firing created sessions = %d, want 1 (reuse)", len(sess.created))
	}
	if got := len(api.sends); got != 2 {
		t.Errorf("sends = %d, want 2", got)
	}
	if api.sends[1].SessionID != dedicated {
		t.Errorf("second send session = %q, want the dedicated %q", api.sends[1].SessionID, dedicated)
	}

	// Third firing with the dedicated session busy: skipped — the ledger
	// records the skip with the session, nothing is sent, the schedule
	// still advances.
	sess.statuses = map[string]session.SessionRuntimeStatus{dedicated: {HasUnfinishedTask: true}}
	task = mustLoadTask(t, store, "ded-1")
	now3 := *task.NextRunAt
	mgr.Tick(context.Background(), now3)
	if got := len(api.sends); got != 2 {
		t.Errorf("sends after busy firing = %d, want 2 (skip sends nothing)", got)
	}
	runs := mustListRuns(t, store, "ded-1")
	if len(runs) != 3 || runs[0].Status != session.ScheduledRunSkipped {
		t.Fatalf("runs = %+v, want newest = skipped", runs)
	}
	if runs[0].SessionID != dedicated {
		t.Errorf("skipped run session = %q, want %q", runs[0].SessionID, dedicated)
	}
	if runs[0].Error == "" {
		t.Error("skipped run carries no reason")
	}
	task = mustLoadTask(t, store, "ded-1")
	if task.NextRunAt == nil || !task.NextRunAt.After(now3) {
		t.Fatalf("next_run_at = %v, want advanced past the skipped firing", task.NextRunAt)
	}

	// Live work can precede its first persisted task row.
	for _, status := range []session.SessionRuntimeStatus{{Active: true}, {Compacting: true}} {
		sess.statuses[dedicated] = status
		mgr.Tick(context.Background(), *task.NextRunAt)
		runs = mustListRuns(t, store, "ded-1")
		if len(api.sends) != 2 || runs[0].Status != session.ScheduledRunSkipped || !runs[0].StartedAt.Equal(*task.NextRunAt) {
			t.Fatalf("busy state %+v: sends=%d, latest=%+v", status, len(api.sends), runs[0])
		}
		task = mustLoadTask(t, store, "ded-1")
	}
}

func TestTickWorkspaceFailureRetriesBeforeDedicatedReuse(t *testing.T) {
	store := openStore(t)
	sess := &fakeSessions{}
	api := &fakeAPI{boundStore: store, bindErr: errors.New("branch busy")}
	mgr := newEngine(t, store, sess, api, time.UTC)
	due := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	task := saveTask(t, store, "bind-retry", due, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	task.SingleSession = true
	params, err := json.Marshal(FrozenSend{Workspace: &FrozenWorkspace{Branch: "topic"}})
	if err != nil {
		t.Fatal(err)
	}
	task.Params = params
	if err := store.SaveScheduledTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	mgr.Tick(t.Context(), due)
	if rows, err := store.ListSessionsByScheduledTask(t.Context(), task.ID); err != nil || len(rows) != 0 {
		t.Fatalf("failed bind left sessions: %+v, %v", rows, err)
	}
	if api.sessN != 0 || len(sess.created) != 0 || len(api.sends) != 0 || api.boundChoice.Branch != "topic" {
		t.Fatal("failed bind must neither publish nor send")
	}
	api.bindErr = nil
	for range 2 {
		mgr.Tick(t.Context(), *mustLoadTask(t, store, task.ID).NextRunAt)
	}
	if api.sessN != 1 || len(api.sends) != 2 || api.sends[0].SessionID != api.sends[1].SessionID || api.sends[1].Workspace != nil {
		t.Fatalf("retry and reuse: announcements=%d sends=%+v", api.sessN, api.sends)
	}
}

func TestTickThreadsFrozenParams(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	api.boundStore = store
	api.roots = map[string]string{testProjectID: "/repo/checkout"}
	mgr := newEngine(t, store, sess, api, time.UTC)

	due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	task := saveTask(t, store, "params-1", due, json.RawMessage(`{"kind":"weekly","time":"09:00","weekdays":[1]}`))
	params := FrozenSend{
		ActiveSkills:     []string{"research-plan"},
		ActiveAgents:     []string{"code-reviewer"},
		ActiveMCPServers: []string{"browsermcp"},
		ModelOverride:    "openai/gpt-5",
		ReasoningEffort:  "high",
		Workspace:        &FrozenWorkspace{Branch: "topic", StartPoint: "origin/topic"},
		WorkDirs:         []FrozenWorkDir{{Path: "/extra/root", Description: "frozen dir"}},
		Attachments: []conductor.Attachment{{
			ID: "doc-1", OriginalName: "notes.pdf", Format: "pdf",
			SizeBytes: 42, MarkdownContent: "converted",
		}},
		Images: []session.ImageSeed{{
			ID: "img-1", OriginalName: "shot.png", MediaType: "image/png",
			Base64Data: "aGk=", ThumbnailB64: "data:image/jpeg;base64,eA==", SizeBytes: 2,
		}},
	}
	blob, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	task.Params = blob
	if err := store.SaveScheduledTask(context.Background(), task); err != nil {
		t.Fatalf("resave task: %v", err)
	}

	mgr.Tick(context.Background(), due)

	if got := len(api.sends); got != 1 {
		t.Fatalf("sends = %d, want 1", got)
	}
	send := api.sends[0]
	if send.Text != task.MessageText {
		t.Errorf("text = %q, want the frozen message", send.Text)
	}
	if !slices.Equal(send.ActiveSkills, []string{"research-plan"}) ||
		!slices.Equal(send.ActiveAgents, []string{"code-reviewer"}) ||
		!slices.Equal(send.ActiveMCPServers, []string{"browsermcp"}) {
		t.Errorf("mentions = %v %v %v", send.ActiveSkills, send.ActiveAgents, send.ActiveMCPServers)
	}
	if send.ModelOverride != "openai/gpt-5" || send.ReasoningEffort != "high" {
		t.Errorf("model/reasoning = %q/%q", send.ModelOverride, send.ReasoningEffort)
	}
	if send.Workspace != nil {
		t.Errorf("must not re-bind the published session: %+v", send.Workspace)
	}
	// The project root fed the session creation.
	if api.boundRoot != "/repo/checkout" || api.boundChoice.Branch != "topic" || api.boundChoice.StartPoint != "origin/topic" {
		t.Errorf("workspace creation = %q %+v", api.boundRoot, api.boundChoice)
	}
	// Frozen attachments were seeded before the send.
	if len(sess.seeded) != 1 {
		t.Fatalf("seed calls = %d, want 1", len(sess.seeded))
	}
	if len(sess.seeded[0].docs) != 1 || sess.seeded[0].docs[0].MarkdownContent != "converted" {
		t.Errorf("seeded docs = %+v", sess.seeded[0].docs)
	}
	if len(sess.seeded[0].images) != 1 || sess.seeded[0].images[0].Base64Data != "aGk=" {
		t.Errorf("seeded images = %+v", sess.seeded[0].images)
	}
	if sess.seeded[0].sessionID != send.SessionID {
		t.Errorf("seed session = %q, want %q", sess.seeded[0].sessionID, send.SessionID)
	}
	// The frozen workdir was inserted into the target session.
	if len(api.workdirs) != 1 || api.workdirs[0].path != "/extra/root" || api.workdirs[0].sessionID != send.SessionID {
		t.Errorf("workdirs = %+v", api.workdirs)
	}
}

func TestTickWorkdirFailureDoesNotBlockDispatch(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{workErr: errors.New("work directory does not exist")}
	mgr := newEngine(t, store, sess, api, time.UTC)

	due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	task := saveTask(t, store, "wd-1", due, nil)
	task.Params = json.RawMessage(`{"workdirs":[{"path":"/gone","description":"stale"}]}`)
	if err := store.SaveScheduledTask(context.Background(), task); err != nil {
		t.Fatalf("resave task: %v", err)
	}

	mgr.Tick(context.Background(), due)

	if got := len(api.sends); got != 1 {
		t.Fatalf("sends = %d, want 1 — a stale workdir must not block the send", got)
	}
}

func TestTickInvalidRecurrenceParksTask(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "bad-1", due, json.RawMessage(`{"kind":"hourly","time":"09:00"}`))

	mgr.Tick(context.Background(), due)

	if got := len(api.sends); got != 0 {
		t.Fatalf("sends = %d, want 0", got)
	}
	task := mustLoadTask(t, store, "bad-1")
	if task == nil {
		t.Fatal("parked task deleted, want kept")
	}
	if task.NextRunAt != nil {
		t.Errorf("next_run_at = %v, want cleared (parked)", task.NextRunAt)
	}
	runs := mustListRuns(t, store, "bad-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunFailed || runs[0].Error == "" {
		t.Fatalf("runs = %+v, want one failed row with the reason", runs)
	}
}

func TestTickParamsDecodeFailureFailsButAdvances(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	// A failing dispatch still advances — a due task that stays due would
	// re-fire every tick.
	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	task := saveTask(t, store, "badparams-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	task.Params = json.RawMessage(`{not json`)
	if err := store.SaveScheduledTask(context.Background(), task); err != nil {
		t.Fatalf("resave task: %v", err)
	}
	now := time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC)

	mgr.Tick(context.Background(), now)

	if got := len(api.sends); got != 0 {
		t.Fatalf("sends = %d, want 0", got)
	}
	runs := mustListRuns(t, store, "badparams-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunFailed {
		t.Fatalf("runs = %+v, want one failed row", runs)
	}
	if runs[0].SessionID != "" || len(sess.created) != 0 {
		t.Error("invalid params should fail before session creation")
	}
	got := mustLoadTask(t, store, "badparams-1")
	if got.NextRunAt == nil || !got.NextRunAt.After(now) {
		t.Errorf("next_run_at = %v, want advanced past now", got.NextRunAt)
	}
}

func TestTickSendMessageFailureFailsButAdvances(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{sendErr: errors.New("session manager not initialized")}
	mgr := newEngine(t, store, sess, api, time.UTC)

	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "sendfail-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	now := time.Date(2026, 3, 6, 8, 0, 0, 0, time.UTC)

	mgr.Tick(context.Background(), now)

	runs := mustListRuns(t, store, "sendfail-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunFailed || runs[0].Error == "" {
		t.Fatalf("runs = %+v, want one failed row with the send error", runs)
	}
	got := mustLoadTask(t, store, "sendfail-1")
	if got.NextRunAt == nil || !got.NextRunAt.After(now) {
		t.Errorf("next_run_at = %v, want advanced (no re-fire storm)", got.NextRunAt)
	}
}

func TestTickFiresSoonestDueFirst(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	now := time.Date(2026, 3, 6, 9, 1, 0, 0, time.UTC)
	saveTask(t, store, "late-1", time.Date(2026, 3, 5, 9, 0, 0, 0, time.UTC), nil)
	saveTask(t, store, "early-1", time.Date(2026, 3, 4, 9, 0, 0, 0, time.UTC), nil)

	mgr.Tick(context.Background(), now)

	if got := len(api.sends); got != 2 {
		t.Fatalf("sends = %d, want 2", got)
	}
	// Both landed in fresh sessions named after their tasks; the
	// soonest-due task created the first session and sent first.
	if sess.created[0].info.Name != "Task early-1" || sess.created[1].info.Name != "Task late-1" {
		t.Errorf("dispatch order = %q then %q, want soonest due first",
			sess.created[0].info.Name, sess.created[1].info.Name)
	}
}

func TestTickCancelledContextStopsBetweenTasks(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	now := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "cancel-1", now, nil)

	mgr.Tick(ctx, now)

	if got := len(api.sends); got != 0 {
		t.Errorf("sends = %d, want 0 — a cancelled context stops the tick before the first task", got)
	}
}

func TestTickNotDueTaskNotFired(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	future := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "future-1", future, json.RawMessage(`{"kind":"daily","time":"09:00"}`))

	mgr.Tick(context.Background(), time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC))

	if got := len(api.sends); got != 0 {
		t.Errorf("sends = %d, want 0", got)
	}
	if task := mustLoadTask(t, store, "future-1"); task.LastRunAt != nil {
		t.Error("not-due task was touched")
	}
}

// TestTickStopDuringFiringStillRecordsBookkeeping pins the detached store
// context (firingOpCtx): a loop-context cancel landing MID-DISPATCH (the
// Stop path — the app context and database stay alive for the join) must
// not fail the firing's terminal writes. The ledger row, the recurring
// advance and the one-shot delete all land despite the cancelled context;
// with the writes derived from the loop context, each would fail with
// context.Canceled and the task would re-fire on the next launch.
func TestTickStopDuringFiringStillRecordsBookkeeping(t *testing.T) {
	t.Run("recurring", func(t *testing.T) {
		store := openStore(t)
		sess, api := &fakeSessions{}, &fakeAPI{}
		mgr := newEngine(t, store, sess, api, time.UTC)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		// The Stop signal lands while the dispatch is in flight.
		api.sendHook = func(SendRequest) error { cancel(); return nil }

		anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
		saveTask(t, store, "stopmid-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
		now := time.Date(2026, 3, 2, 9, 1, 0, 0, time.UTC)

		mgr.Tick(ctx, now)

		if got := len(api.sends); got != 1 {
			t.Fatalf("sends = %d, want 1 (the in-flight dispatch completed)", got)
		}
		runs := mustListRuns(t, store, "stopmid-1")
		if len(runs) != 1 || runs[0].Status != session.ScheduledRunDispatched {
			t.Fatalf("runs = %+v, want the dispatched ledger row written despite the cancel", runs)
		}
		task := mustLoadTask(t, store, "stopmid-1")
		if task.NextRunAt == nil || !task.NextRunAt.After(now) {
			t.Errorf("next_run_at = %v, want advanced past now despite the cancel", task.NextRunAt)
		}
		if task.LastRunAt == nil || !task.LastRunAt.Equal(now) {
			t.Errorf("last_run_at = %v, want %v despite the cancel", task.LastRunAt, now)
		}
	})

	t.Run("one-shot", func(t *testing.T) {
		store := openStore(t)
		sess, api := &fakeSessions{}, &fakeAPI{}
		mgr := newEngine(t, store, sess, api, time.UTC)

		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		api.sendHook = func(SendRequest) error { cancel(); return nil }

		due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
		saveTask(t, store, "stopmid-2", due, nil)

		mgr.Tick(ctx, due.Add(30*time.Second))

		// The one-shot's terminal bookkeeping is its DELETE (the run row
		// itself cascades away with the row by design — the ledger of a
		// deleted one-shot is its session and the log). A task still
		// present after the firing would re-fire on the next launch: with
		// the writes derived from the cancelled loop context, exactly that
		// would happen.
		if task := mustLoadTask(t, store, "stopmid-2"); task != nil {
			t.Error("one-shot still exists after the firing — it would re-fire on the next launch")
		}
		if !api.removedDir(testProjectID, "stopmid-2") {
			t.Error("the fired one-shot's dir sweep did not run despite the cancel")
		}
	})
}

// TestTickRescheduleUnderFiringWins pins the terminal write's
// compare-and-swap: a user reschedule landing between the engine's due
// snapshot and its terminal bookkeeping write is NOT clobbered — the
// user's fresh schedule stands and the occurrence simply does not advance.
func TestTickRescheduleUnderFiringWins(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "race-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	now := time.Date(2026, 3, 2, 9, 1, 0, 0, time.UTC)
	// The user reschedules the task while the firing dispatches.
	userChoice := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	api.sendHook = func(SendRequest) error {
		task := mustLoadTask(t, store, "race-1")
		task.NextRunAt = &userChoice
		if err := store.SaveScheduledTask(context.Background(), *task); err != nil {
			t.Errorf("resave in the send hook: %v", err)
		}
		return nil
	}

	mgr.Tick(context.Background(), now)

	task := mustLoadTask(t, store, "race-1")
	if task.NextRunAt == nil || !task.NextRunAt.Equal(userChoice) {
		t.Fatalf("next_run_at = %v, want the user's reschedule %v (the engine's advance must lose the race)", task.NextRunAt, userChoice)
	}
	runs := mustListRuns(t, store, "race-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunDispatched {
		t.Fatalf("runs = %+v, want the dispatched firing on the ledger", runs)
	}
}

func TestTickOneShotRescheduledDuringCatchUp(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)
	now := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	first := saveTask(t, store, "first", now.Add(-time.Minute), nil)
	second := saveTask(t, store, "second", now, nil)
	later := now.Add(time.Hour)
	api.sendHook = func(SendRequest) error {
		for _, task := range []session.ScheduledTask{first, second} {
			task.NextRunAt = &later
			if err := store.UpdateScheduledTaskRow(t.Context(), task); err != nil {
				t.Fatal(err)
			}
		}
		return nil
	}
	mgr.Tick(t.Context(), now)
	if len(api.sends) != 1 || len(sess.created) != 1 || len(api.removedDirs) != 0 {
		t.Fatalf("sends=%d sessions=%d removed=%v", len(api.sends), len(sess.created), api.removedDirs)
	}
	for _, id := range []string{first.ID, second.ID} {
		if task := mustLoadTask(t, store, id); task == nil || task.NextRunAt == nil || !task.NextRunAt.Equal(later) {
			t.Fatalf("lost reschedule: %+v", task)
		}
	}
}

func TestTickDispatchPanicDoesNotStarveOtherTasks(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)
	now := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	first := saveTask(t, store, "first", now.Add(-time.Minute), json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	saveTask(t, store, "second", now, nil)
	api.sendHook = func(SendRequest) error {
		api.sendHook = nil
		panic("dispatch")
	}
	mgr.Tick(t.Context(), now)
	runs := mustListRuns(t, store, first.ID)
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunFailed || len(api.sends) != 1 {
		t.Fatalf("runs=%+v sends=%d", runs, len(api.sends))
	}
	if task := mustLoadTask(t, store, first.ID); task.NextRunAt == nil || !task.NextRunAt.After(now) {
		t.Fatalf("panicking dispatch still due: %+v", task)
	}
}

// TestTickOneShotSweepsTaskDir pins the engine-side dir sweep: a fired
// one-shot's frozen-attachment directory is removed after the row delete
// (the explicit delete RPC's sweep, run by the common engine path), and a
// recurring firing never sweeps.
func TestTickOneShotSweepsTaskDir(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	due := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "sweep-1", due, nil)
	mgr.Tick(context.Background(), due.Add(time.Minute))

	if !api.removedDir(testProjectID, "sweep-1") {
		t.Error("the fired one-shot's task dir was not swept by the engine")
	}

	anchor := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "sweep-2", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	mgr.Tick(context.Background(), anchor.Add(time.Minute))
	if api.removedDir(testProjectID, "sweep-2") {
		t.Error("a recurring firing must not sweep the task dir (the task lives on)")
	}
}

// TestTickSendFailureUnstagesSeededAttachments pins the dispatch rollback:
// a send rejected at a pre-manager gate must not leave the frozen chips
// staged on the target session (they would otherwise flush into the next
// unrelated message sent there). The task is RECURRING so the failed run
// row survives on the ledger (a one-shot's row cascades with its task).
func TestTickSendFailureUnstagesSeededAttachments(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{}
	mgr := newEngine(t, store, sess, api, time.UTC)

	anchor := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	task := saveTask(t, store, "rollback-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	params := FrozenSend{
		Attachments: []conductor.Attachment{{ID: "doc-1", OriginalName: "notes.pdf", Format: "pdf", MarkdownContent: "converted"}},
		Images:      []session.ImageSeed{{ID: "img-1", OriginalName: "shot.png", MediaType: "image/png", Base64Data: "aGk="}},
	}
	blob, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal params: %v", err)
	}
	task.Params = blob
	task.SingleSession = true
	if err := store.SaveScheduledTask(t.Context(), task); err != nil {
		t.Fatal(err)
	}
	mgr.Tick(t.Context(), anchor)
	api.sendErr = errors.New("project is archived")
	mgr.Tick(t.Context(), anchor.AddDate(0, 0, 1))
	if len(sess.seeded) != 2 || sess.seeded[0].sessionID != sess.seeded[1].sessionID {
		t.Fatal("expected two firings in the same dedicated session")
	}
	prior, rejected := sess.seeded[0], sess.seeded[1]
	if prior.images[0].ID == rejected.images[0].ID || prior.docs[0].ID == rejected.docs[0].ID {
		t.Fatal("reused a previous message's attachment IDs")
	}
	want := []string{rejected.docs[0].ID, rejected.images[0].ID}
	if got := sess.unstagedIDs(); !slices.Equal(got, want) {
		t.Errorf("unstaged attachment IDs = %v, want %v", got, want)
	}
	runs := mustListRuns(t, store, task.ID)
	if len(runs) != 2 || runs[0].Status != session.ScheduledRunFailed || runs[1].Status != session.ScheduledRunDispatched {
		t.Fatalf("unexpected dispatch history: %+v", runs)
	}
}

func TestTickOneShotFailureLoggedBeforeDelete(t *testing.T) {
	store := openStore(t)
	api := &fakeAPI{rootErr: errors.New("missing branch")}
	mgr := newEngine(t, store, &fakeSessions{}, api, time.UTC)
	var log bytes.Buffer
	mgr.log = slog.New(slog.NewTextHandler(&log, nil))
	at := time.Date(2026, 3, 6, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "failed-once", at, nil)
	mgr.Tick(t.Context(), at)
	if mustLoadTask(t, store, "failed-once") != nil || bytes.Count(log.Bytes(), []byte("level=WARN")) != 1 ||
		!bytes.Contains(log.Bytes(), []byte("task_id=failed-once")) || !bytes.Contains(log.Bytes(), []byte("missing branch")) {
		t.Fatalf("expected deletion and one diagnostic identifying the failed attempt: %s", log.String())
	}
}

// TestTickProjectUnavailableFailsBeforeSession pins the fail-early rule:
// an unresolvable project (archived in production — the adapter's
// ProjectRoot refuses) fails the firing BEFORE any session is minted,
// persisted and announced, while the recurring schedule still advances.
func TestTickProjectUnavailableFailsBeforeSession(t *testing.T) {
	store := openStore(t)
	sess, api := &fakeSessions{}, &fakeAPI{rootErr: errors.New("project is archived")}
	mgr := newEngine(t, store, sess, api, time.UTC)

	anchor := time.Date(2026, 3, 2, 9, 0, 0, 0, time.UTC)
	saveTask(t, store, "arch-1", anchor, json.RawMessage(`{"kind":"daily","time":"09:00"}`))
	now := time.Date(2026, 3, 2, 9, 1, 0, 0, time.UTC)

	mgr.Tick(context.Background(), now)

	if got := len(sess.created); got != 0 {
		t.Fatalf("created sessions = %d, want 0 — an unavailable project must fail before session creation", got)
	}
	if got := api.sessN; got != 0 {
		t.Errorf("sessions:changed emissions = %d, want 0", got)
	}
	runs := mustListRuns(t, store, "arch-1")
	if len(runs) != 1 || runs[0].Status != session.ScheduledRunFailed || runs[0].SessionID != "" || runs[0].Error == "" {
		t.Fatalf("runs = %+v, want one failed row with the reason and no session", runs)
	}
	task := mustLoadTask(t, store, "arch-1")
	if task.NextRunAt == nil || !task.NextRunAt.After(now) {
		t.Errorf("next_run_at = %v, want advanced past now (no re-fire storm)", task.NextRunAt)
	}
}
