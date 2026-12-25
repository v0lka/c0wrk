package backend

// Legacy archived-session migration tests (ADR-169 D7,
// session_archive_migration.go): the sweep runs synchronously against the
// same wtHarness stack as the sibling session-lifecycle tests — real git
// worktrees through the production primitives. Fixtures construct the state
// the OLD archive left behind: the row flagged archived with its whole disk
// footprint (artifacts, CHAT workspace, managed tree) still on disk.

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
)

// runtimeEventRecorder captures frontend events (the toast channel) for
// assertions; thread-safe — the background launcher calls the emit seam
// from its own goroutine.
type runtimeEventRecorder struct {
	mu     sync.Mutex
	events []map[string]string
}

func (r *runtimeEventRecorder) record(_ string, data ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, d := range data {
		if m, ok := d.(map[string]string); ok {
			r.events = append(r.events, m)
		}
	}
}

// notes returns the captured events carrying the given error_code.
func (r *runtimeEventRecorder) notes(errCode string) []map[string]string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []map[string]string
	for _, e := range r.events {
		if e["error_code"] == errCode {
			out = append(out, e)
		}
	}
	return out
}

// legacyArchivedChatSession persists a CHAT (No Project) session exactly the
// way the OLD archive left it: the row flagged archived while its whole disk
// footprint stays live — the per-session workspace (the one state the
// database cannot rebuild) plus artifact directories — with one persisted
// message. Returns the row and the workspace file that must survive.
func legacyArchivedChatSession(t *testing.T, h *wtHarness) (row session.SessionInfo, workspaceFile string) {
	t.Helper()
	ctx := context.Background()
	// The No Project pseudo-project row the binding validation resolves.
	if _, err := h.api.projectManager.EnsureNoProject(); err != nil {
		t.Fatalf("ensure no-project row: %v", err)
	}
	row = session.SessionInfo{
		ID:        uuid.NewString(),
		ProjectID: project.NoProjectID,
		Name:      "Legacy Chat " + shortIdentity(uuid.NewString()),
		CreatedAt: time.Now().Format(time.RFC3339),
		Archived:  true,
	}
	if err := h.store.SaveSession(ctx, row); err != nil {
		t.Fatalf("save legacy chat session: %v", err)
	}
	if err := h.store.SaveMessage(ctx, session.ChatMessage{
		SessionID: row.ID,
		Role:      "user",
		Content:   "legacy chat message",
	}); err != nil {
		t.Fatalf("save legacy chat message: %v", err)
	}
	dir := config.SessionDir(h.agentDir, project.NoProjectID, row.ID)
	workspace := filepath.Join(dir, config.NoProjectWorkspaceSegment)
	workspaceFile = filepath.Join(workspace, "scratch.py")
	if err := os.MkdirAll(workspace, 0o750); err != nil {
		t.Fatalf("mkdir workspace: %v", err)
	}
	if err := os.WriteFile(workspaceFile, []byte("print(1)"), 0o640); err != nil {
		t.Fatalf("write workspace file: %v", err)
	}
	images := filepath.Join(dir, "images", "img_1.jpg")
	if err := os.MkdirAll(filepath.Dir(images), 0o750); err != nil {
		t.Fatalf("mkdir images: %v", err)
	}
	if err := os.WriteFile(images, []byte("jpeg-bytes"), 0o640); err != nil {
		t.Fatalf("write image: %v", err)
	}
	return row, workspaceFile
}

// legacyArchivedLocalSession creates a plain CODE session through the
// production flow (its eager creation writes the log artifacts), evicts it
// from memory, and flags the row — the store-only, flagged, artifacts-on-disk
// state the old archive left.
func legacyArchivedLocalSession(t *testing.T, h *wtHarness) *session.SessionInfo {
	t.Helper()
	fresh := newFreshLocalSession(t, h)
	if err := h.store.SaveMessage(context.Background(), session.ChatMessage{
		SessionID: fresh.ID, Role: "user", Content: "local legacy message",
	}); err != nil {
		t.Fatalf("save local legacy message: %v", err)
	}
	if err := h.manager.EvictSession(fresh.ID); err != nil {
		t.Fatalf("evict local session: %v", err)
	}
	if err := h.store.ArchiveSession(context.Background(), fresh.ID, true); err != nil {
		t.Fatalf("legacy archive flip: %v", err)
	}
	return fresh
}

// legacyArchivedManagedSession binds a fresh CODE session to a managed
// worktree (provisioning the tree), evicts it, and flags the row: the tree
// stays pinned on disk, exactly the old semantics.
func legacyArchivedManagedSession(t *testing.T, h *wtHarness, branch string, createBranch bool) *session.SessionInfo {
	t.Helper()
	info := h.api.mustManagedSession(t, branch, createBranch, "")
	if err := h.store.SaveMessage(context.Background(), session.ChatMessage{
		SessionID: info.ID, Role: "user", Content: "managed legacy message",
	}); err != nil {
		t.Fatalf("save managed legacy message: %v", err)
	}
	if err := h.store.ArchiveSession(context.Background(), info.ID, true); err != nil {
		t.Fatalf("legacy archive flip: %v", err)
	}
	return info
}

// TestLegacyArchiveMigration_PurgesArtifactsKeepsChatWorkspaceAndHistory
// pins the sweep's core contract on legacy rows of both flavors: the
// SessionDir artifacts are purged, the CHAT workspace survives untouched,
// and the database row plus message history stay intact (archive = the
// database is the state).
func TestLegacyArchiveMigration_PurgesArtifactsKeepsChatWorkspaceAndHistory(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	rec := &runtimeEventRecorder{}
	h.api.emitEvent = rec.record

	chat, workspaceFile := legacyArchivedChatSession(t, h)
	local := legacyArchivedLocalSession(t, h)
	chatDir := config.SessionDir(h.agentDir, project.NoProjectID, chat.ID)
	localLogDir := config.SessionLogsDir(h.agentDir, local.ProjectID, local.ID)
	if _, err := os.Stat(localLogDir); err != nil {
		t.Fatalf("fixture: local session artifacts must exist before the sweep: %v", err)
	}

	res := h.api.runLegacyArchiveMigration()

	if res.migrated != 2 || res.blocked != 0 || res.failed != 0 {
		t.Fatalf("sweep result = %+v, want migrated=2 blocked=0 failed=0", res)
	}
	// The CHAT session: artifacts gone, workspace kept, row + history intact.
	if _, err := os.Stat(filepath.Join(chatDir, "images")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("chat artifact dir must be purged (stat err=%v)", err)
	}
	if _, err := os.Stat(workspaceFile); err != nil {
		t.Fatalf("chat workspace file must survive the sweep: %v", err)
	}
	assertRowAndHistoryIntact(t, h, chat.ID, true)
	// The CODE local session: its log artifacts are gone, the row survives.
	if _, err := os.Stat(localLogDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("local session artifacts must be purged (stat err=%v)", err)
	}
	assertRowAndHistoryIntact(t, h, local.ID, true)
	// A clean sweep emits no blocked-tree note.
	if got := len(rec.notes(legacyArchiveMigrationErrCode)); got != 0 {
		t.Fatalf("clean sweep must not emit blocked-tree notes, got %d", got)
	}
}

// TestLegacyArchiveMigration_ReleasesOrphanedCleanTree pins the managed leg:
// an archived row is no tree owner (ADR-169 D2), so a tree whose owners are
// all archived releases — through the same worktrees.Owner primitive as the
// RPC paths, keeping the branch — and the row plus message history survive.
func TestLegacyArchiveMigration_ReleasesOrphanedCleanTree(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	info := legacyArchivedManagedSession(t, h, "", true)
	binding := info.WorkspaceBinding
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry == nil {
		t.Fatal("fixture: the managed tree must exist before the sweep")
	}

	res := h.api.runLegacyArchiveMigration()

	if res.migrated != 1 || res.blocked != 0 || res.failed != 0 {
		t.Fatalf("sweep result = %+v, want migrated=1 blocked=0 failed=0", res)
	}
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry != nil {
		t.Fatal("a tree whose owners are all archived must be released")
	}
	if !branchExists(t, h.repoRoot, binding.Branch) {
		t.Fatal("releasing a tree must never delete its branch")
	}
	if _, err := os.Stat(config.SessionLogsDir(h.agentDir, info.ProjectID, info.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the released session's artifacts must be purged (stat err=%v)", err)
	}
	assertRowAndHistoryIntact(t, h, info.ID, true)
}

// TestLegacyArchiveMigration_DirtyTreeKeptWithNote pins the never-silent
// boundary: a dirty (or locked) legacy tree is kept — uncommitted work is
// user property a background process never discards — with ONE visible
// runtime_error note naming the session, tree and the manual resolution; the
// session's own artifacts still migrate, and the sweep does not fail.
func TestLegacyArchiveMigration_DirtyTreeKeptWithNote(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	rec := &runtimeEventRecorder{}
	h.api.emitEvent = rec.record
	info := legacyArchivedManagedSession(t, h, "", true)
	binding := info.WorkspaceBinding
	uncommitted := filepath.Join(binding.WorkspacePath, "dirty.txt")
	if err := os.WriteFile(uncommitted, []byte("uncommitted"), 0o640); err != nil {
		t.Fatal(err)
	}

	res := h.api.runLegacyArchiveMigration()

	if res.blocked != 1 || res.migrated != 0 || res.failed != 0 {
		t.Fatalf("sweep result = %+v, want blocked=1 migrated=0 failed=0", res)
	}
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry == nil {
		t.Fatal("a dirty legacy tree must be kept")
	}
	if _, err := os.Stat(uncommitted); err != nil {
		t.Fatalf("uncommitted work must survive the sweep: %v", err)
	}
	if !branchExists(t, h.repoRoot, binding.Branch) {
		t.Fatal("the branch must never be touched")
	}
	// The session itself still migrated: its artifacts are purged.
	if _, err := os.Stat(config.SessionLogsDir(h.agentDir, info.ProjectID, info.ID)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the blocked session's artifacts must still be purged (stat err=%v)", err)
	}
	assertRowAndHistoryIntact(t, h, info.ID, true)
	// Exactly one visible note, naming the tree and the resolution paths.
	notes := rec.notes(legacyArchiveMigrationErrCode)
	if len(notes) != 1 {
		t.Fatalf("blocked-tree notes = %d, want 1 (got %v)", len(notes), notes)
	}
	msg := notes[0]["message"]
	for _, needle := range []string{binding.WorktreeName, "Git panel", "unarchive"} {
		if !strings.Contains(msg, needle) {
			t.Fatalf("note must mention %q: %q", needle, msg)
		}
	}
}

// TestLegacyArchiveMigration_IdempotentSecondRunIsNoOp pins the re-run: with
// every legacy row settled, the second sweep reports zeros and changes
// nothing on disk or in the database.
func TestLegacyArchiveMigration_IdempotentSecondRunIsNoOp(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	rec := &runtimeEventRecorder{}
	h.api.emitEvent = rec.record
	managed := legacyArchivedManagedSession(t, h, "", true)
	chat, workspaceFile := legacyArchivedChatSession(t, h)
	binding := managed.WorkspaceBinding

	first := h.api.runLegacyArchiveMigration()
	if first.migrated != 2 || first.blocked != 0 || first.failed != 0 {
		t.Fatalf("first sweep = %+v, want migrated=2", first)
	}

	second := h.api.runLegacyArchiveMigration()
	if second != (legacyArchiveMigrationResult{}) {
		t.Fatalf("second sweep must be a no-op, got %+v", second)
	}
	// The settled state is exactly the first sweep's outcome.
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry != nil {
		t.Fatal("the released tree must stay released")
	}
	if !branchExists(t, h.repoRoot, binding.Branch) {
		t.Fatal("the branch must stay")
	}
	if _, err := os.Stat(workspaceFile); err != nil {
		t.Fatalf("the chat workspace must stay: %v", err)
	}
	assertRowAndHistoryIntact(t, h, managed.ID, true)
	assertRowAndHistoryIntact(t, h, chat.ID, true)
	if got := len(rec.notes(legacyArchiveMigrationErrCode)); got != 0 {
		t.Fatalf("clean re-run must not emit notes, got %d", got)
	}
}

// TestLegacyArchiveMigration_SharedTreeLiveOwnerKeptThenReleased pins the
// live-owner recount (ADR-169 D2): archived rows are not owners, so a shared
// tree stays while a LIVE co-owner binds it and releases once the last live
// owner becomes archived.
func TestLegacyArchiveMigration_SharedTreeLiveOwnerKeptThenReleased(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	wtGit(t, h.repoRoot, "branch", "feature/legacy-shared")
	holder := legacyArchivedManagedSession(t, h, "feature/legacy-shared", false)
	binding := holder.WorkspaceBinding

	// A second, LIVE session adopts the same tree.
	fresh := newFreshLocalSession(t, h)
	if err := h.api.bindSessionWorkspace(context.Background(), fresh.ID, &SessionWorkspaceChoice{Branch: "feature/legacy-shared"}); err != nil {
		t.Fatalf("bind co-owner: %v", err)
	}

	res := h.api.runLegacyArchiveMigration()
	if res.migrated != 1 || res.failed != 0 {
		t.Fatalf("first sweep = %+v, want migrated=1 (holder artifacts)", res)
	}
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry == nil {
		t.Fatal("the tree must stay while a live co-owner binds it")
	}

	// The last live owner becomes archived (the old gesture): the tree now
	// has no owners and releases.
	if err := h.store.ArchiveSession(context.Background(), fresh.ID, true); err != nil {
		t.Fatalf("legacy archive flip of the co-owner: %v", err)
	}
	res = h.api.runLegacyArchiveMigration()
	if res.migrated != 1 || res.blocked != 0 || res.failed != 0 {
		t.Fatalf("second sweep = %+v, want migrated=1 (co-owner artifacts + release)", res)
	}
	if entry := treeEntry(t, h.project.WorkspacePath, binding.WorkspacePath); entry != nil {
		t.Fatal("the tree must release once every owner is archived")
	}
	if !branchExists(t, h.repoRoot, "feature/legacy-shared") {
		t.Fatal("the shared branch must never be deleted")
	}
}

// TestLegacyArchiveMigration_FailSoftContinuesPerSession pins the fail-soft
// contract: one session's failure is a Warn and the sweep continues with the
// rest; nothing panics, the failed session is retried on the next launch.
func TestLegacyArchiveMigration_FailSoftContinuesPerSession(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, workspaceFile := legacyArchivedChatSession(t, h)

	// A poison row: a regular FILE where the SessionDir must be — every
	// artifact read on that path fails (ENOTDIR), taking the session's
	// migration down while the sweep itself survives.
	poison := session.SessionInfo{
		ID:        uuid.NewString(),
		ProjectID: h.project.ID,
		Name:      "Poison",
		CreatedAt: time.Now().Format(time.RFC3339),
		Archived:  true,
	}
	if err := h.store.SaveSession(context.Background(), poison); err != nil {
		t.Fatalf("save poison session: %v", err)
	}
	poisonPath := config.SessionDir(h.agentDir, h.project.ID, poison.ID)
	if err := os.MkdirAll(filepath.Dir(poisonPath), 0o750); err != nil {
		t.Fatalf("mkdir poison parent: %v", err)
	}
	if err := os.WriteFile(poisonPath, []byte("in the way"), 0o640); err != nil {
		t.Fatalf("write poison file: %v", err)
	}

	var logBuf bytes.Buffer
	h.api.logger = slog.New(slog.NewTextHandler(&logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	res := h.api.runLegacyArchiveMigration()

	if res.failed != 1 || res.migrated != 1 || res.blocked != 0 {
		t.Fatalf("sweep result = %+v, want failed=1 migrated=1 blocked=0", res)
	}
	if !strings.Contains(logBuf.String(), "legacy archive migration: session failed") {
		t.Fatalf("the failed session must be Warn-logged, got:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), poison.ID) {
		t.Fatalf("the Warn must name the failed session, got:\n%s", logBuf.String())
	}
	// The healthy session still migrated.
	if _, err := os.Stat(filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the healthy session must still migrate (stat err=%v)", err)
	}
	if _, err := os.Stat(workspaceFile); err != nil {
		t.Fatalf("the healthy session's workspace must survive: %v", err)
	}
}

// TestLegacyArchiveMigration_LiveSessionsAreNeverTargets pins the two
// freshness guards: a LIVE row owns its disk state (nothing is touched), and
// an archived row whose session is live in memory is skipped — the manager
// holds it, so the user is using it.
func TestLegacyArchiveMigration_LiveSessionsAreNeverTargets(t *testing.T) {
	h := newWTHarness(t, wtFactory())

	// A live session with artifacts on disk: never a migration target.
	live := newFreshLocalSession(t, h)
	liveLogs := config.SessionLogsDir(h.agentDir, live.ProjectID, live.ID)

	// An in-memory session whose row says archived (the state a racing
	// unarchive-and-open leaves): skipped, its artifacts stay.
	raced := newFreshLocalSession(t, h)
	if err := h.store.ArchiveSession(context.Background(), raced.ID, true); err != nil {
		t.Fatalf("flip raced row: %v", err)
	}
	racedLogs := config.SessionLogsDir(h.agentDir, raced.ProjectID, raced.ID)

	res := h.api.runLegacyArchiveMigration()

	if res != (legacyArchiveMigrationResult{}) {
		t.Fatalf("no session may be migrated, got %+v", res)
	}
	for _, dir := range []string{liveLogs, racedLogs} {
		if _, err := os.Stat(dir); err != nil {
			t.Fatalf("live/in-memory session artifacts must be untouched: %v", err)
		}
	}
	if row, err := h.store.LoadSession(context.Background(), raced.ID); err != nil || row == nil || !row.Archived {
		t.Fatalf("the raced row must keep its flag (err=%v row=%v)", err, row)
	}
}

// TestLegacyArchiveMigration_SingleFlight pins the guard: a sweep already in
// flight absorbs the concurrent trigger — nothing runs, nothing changes.
func TestLegacyArchiveMigration_SingleFlight(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, _ := legacyArchivedChatSession(t, h)
	chatImages := filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")

	if !h.api.tryAcquireLegacyArchiveMigration() {
		t.Fatal("fixture: the single-flight flag must be free")
	}
	res := h.api.runLegacyArchiveMigration()
	if res != (legacyArchiveMigrationResult{}) {
		t.Fatalf("a contended sweep must be a plain skip, got %+v", res)
	}
	if _, err := os.Stat(chatImages); err != nil {
		t.Fatalf("the contended sweep must not touch anything: %v", err)
	}
	h.api.releaseLegacyArchiveMigration()

	res = h.api.runLegacyArchiveMigration()
	if res.migrated != 1 || res.failed != 0 {
		t.Fatalf("the released flag must let the sweep run, got %+v", res)
	}
	if _, err := os.Stat(chatImages); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the uncontended sweep must migrate the session (stat err=%v)", err)
	}
}

// TestLegacyArchiveMigration_ShutdownContextStops pins the shutdown path: a
// cancelled app context stops the sweep before any state is touched (the
// next launch resumes it, idempotently).
func TestLegacyArchiveMigration_ShutdownContextStops(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, _ := legacyArchivedChatSession(t, h)
	chatImages := filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")

	shutdown, cancel := context.WithCancel(context.Background())
	cancel()
	h.api.appCtx = func() context.Context { return shutdown }

	res := h.api.runLegacyArchiveMigration()

	if res != (legacyArchiveMigrationResult{}) {
		t.Fatalf("a shut-down app must stop the sweep, got %+v", res)
	}
	if _, err := os.Stat(chatImages); err != nil {
		t.Fatalf("a shut-down sweep must not touch anything: %v", err)
	}
}

// summarySignalHandler is a slog.Handler that closes its channel when the
// migration's summary Info line arrives — the sweep's completion barrier for
// the background-launcher test (a lifecycle barrier, never a poll: the
// summary fires after every session has settled, so receiving it means the
// whole sweep is done).
type summarySignalHandler struct {
	ch   chan struct{}
	once sync.Once
}

func (h *summarySignalHandler) Enabled(_ context.Context, level slog.Level) bool {
	return level == slog.LevelInfo
}

func (h *summarySignalHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level == slog.LevelInfo && strings.Contains(r.Message, "legacy archive migration: brought") {
		h.once.Do(func() { close(h.ch) })
	}
	return nil
}

func (h *summarySignalHandler) WithAttrs(_ []slog.Attr) slog.Handler { return h }

func (h *summarySignalHandler) WithGroup(_ string) slog.Handler { return h }

// TestStartLegacyArchiveMigrationBackground_CompletesInBackground pins the
// launcher: the sweep runs detached on its own goroutine (the caller's
// startup path never waits for it) and settles the legacy state — joined
// through the sweep's summary line, with a bounded watchdog.
func TestStartLegacyArchiveMigrationBackground_CompletesInBackground(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, workspaceFile := legacyArchivedChatSession(t, h)
	chatImages := filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")

	done := make(chan struct{})
	h.api.logger = slog.New(&summarySignalHandler{ch: done})

	startLegacyArchiveMigrationBackground(h.api, slog.New(slog.DiscardHandler))

	select {
	case <-done:
		// The summary line arrived: every legacy session settled.
	case <-time.After(20 * time.Second):
		t.Fatal("the background migration did not complete in time")
	}

	if _, err := os.Stat(chatImages); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the background sweep must purge the artifacts (stat err=%v)", err)
	}
	if _, err := os.Stat(workspaceFile); err != nil {
		t.Fatalf("the background sweep must keep the chat workspace: %v", err)
	}
	assertRowAndHistoryIntact(t, h, chat.ID, true)
}

// assertRowAndHistoryIntact pins the archive invariant on a migrated row:
// the row survives with its archived flag and the message history is
// verbatim.
func assertRowAndHistoryIntact(t *testing.T, h *wtHarness, id string, archived bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	row, err := h.store.LoadSession(ctx, id)
	if err != nil || row == nil {
		t.Fatalf("row %s must survive the sweep (err=%v row=%v)", id, err, row)
	}
	if row.Archived != archived {
		t.Fatalf("row %s archived = %v, want %v", id, row.Archived, archived)
	}
	messages, err := h.store.LoadMessages(ctx, id)
	if err != nil {
		t.Fatalf("load messages of %s: %v", id, err)
	}
	if len(messages) == 0 {
		t.Fatalf("message history of %s must survive the sweep", id)
	}
}
