package backend

// RPC-surface tests for the legacy archive cleanup's opt-in halves
// (frontend_api_archive_migration.go, ADR-170): the status scan is PURE
// (counts the rows the run would settle, touches nothing on disk), the run
// RPC is the sweep's only trigger, the per-row reveal rebuilds an archived
// row's SessionDir server-side and refuses a live/missing row or dir, and
// all three refuse cleanly on an unseeded store. The sweep's own behavior
// is pinned by session_archive_migration_test.go; these tests pin the
// surface contract around it.

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
)

// TestLegacyArchiveStatus_PureScanCountsAndSettles pins the scan's purity
// and its coupling to the run: before the consented cleanup, every legacy
// row with artifacts on disk is counted and nothing is touched; after the
// run settles them, the scan reports zero — the modal's own re-arm signal
// (an interrupted or partial run leaves candidates > 0, so the next launch
// offers the cleanup again).
func TestLegacyArchiveStatus_PureScanCountsAndSettles(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, workspaceFile := legacyArchivedChatSession(t, h)
	local := legacyArchivedLocalSession(t, h)
	chatImages := filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")
	localLogDir := config.SessionLogsDir(h.agentDir, local.ProjectID, local.ID)

	status, err := h.api.GetLegacyArchiveMigrationStatus()
	if err != nil {
		t.Fatalf("status scan: %v", err)
	}
	if status.Candidates != 2 {
		t.Fatalf("candidates = %d, want 2 (chat + local legacy rows)", status.Candidates)
	}
	// The scan is read-only: every artifact and the surviving workspace are
	// exactly where the fixtures left them.
	if _, statErr := os.Stat(chatImages); statErr != nil {
		t.Fatalf("the status scan must not purge chat artifacts: %v", statErr)
	}
	if _, statErr := os.Stat(localLogDir); statErr != nil {
		t.Fatalf("the status scan must not purge local artifacts: %v", statErr)
	}
	if _, statErr := os.Stat(workspaceFile); statErr != nil {
		t.Fatalf("the status scan must not touch the chat workspace: %v", statErr)
	}

	res, err := h.api.RunLegacyArchiveMigration()
	if err != nil {
		t.Fatalf("cleanup run: %v", err)
	}
	if res.Migrated != 2 {
		t.Fatalf("cleanup migrated = %d, want 2", res.Migrated)
	}

	status, err = h.api.GetLegacyArchiveMigrationStatus()
	if err != nil {
		t.Fatalf("post-run status scan: %v", err)
	}
	if status.Candidates != 0 {
		t.Fatalf("settled state must report candidates = 0, got %d", status.Candidates)
	}
}

// TestLegacyArchiveStatus_SkipsLiveAndInMemoryRows pins the count's two
// freshness guards — the same ones the run applies: a LIVE row owns its disk
// state (never counted), and an archived row whose session is live in
// manager memory is skipped (an in-memory session is one the user is
// actively using). Without the second guard the modal would nag while every
// consented run settles nothing.
func TestLegacyArchiveStatus_SkipsLiveAndInMemoryRows(t *testing.T) {
	h := newWTHarness(t, wtFactory())

	live := newFreshLocalSession(t, h)
	raced := newFreshLocalSession(t, h)
	if err := h.store.ArchiveSession(context.Background(), raced.ID, true); err != nil {
		t.Fatalf("flip raced row: %v", err)
	}

	status, err := h.api.GetLegacyArchiveMigrationStatus()
	if err != nil {
		t.Fatalf("status scan: %v", err)
	}
	if status.Candidates != 0 {
		t.Fatalf("candidates = %d, want 0 (live and in-memory rows are never cleanup targets)", status.Candidates)
	}
	for _, id := range []string{live.ID, raced.ID} {
		if _, statErr := os.Stat(config.SessionLogsDir(h.agentDir, h.project.ID, id)); statErr != nil {
			t.Fatalf("live/in-memory session artifacts must be untouched: %v", statErr)
		}
	}
}

// TestLegacyArchiveStatus_FailSoftPoisonRow pins the scan's per-row
// fail-soft: a row whose SessionDir cannot be probed (a regular file
// squatting on the dir path) is Warn-logged and NOT counted — the count
// stays honest about what it knows, and the run re-probes and retries the
// row itself.
func TestLegacyArchiveStatus_FailSoftPoisonRow(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, _ := legacyArchivedChatSession(t, h)
	chatImages := filepath.Join(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID), "images")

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

	status, err := h.api.GetLegacyArchiveMigrationStatus()
	if err != nil {
		t.Fatalf("status scan: %v", err)
	}
	if status.Candidates != 1 {
		t.Fatalf("candidates = %d, want 1 (the poison row is not counted, the healthy one is)", status.Candidates)
	}
	if !strings.Contains(logBuf.String(), "cannot probe session artifacts") {
		t.Fatalf("the skipped row must be Warn-logged, got:\n%s", logBuf.String())
	}
	if !strings.Contains(logBuf.String(), poison.ID) {
		t.Fatalf("the Warn must name the skipped session, got:\n%s", logBuf.String())
	}
	if _, statErr := os.Stat(chatImages); statErr != nil {
		t.Fatalf("the healthy row's artifacts must be untouched by the scan: %v", statErr)
	}
}

// TestLegacyArchiveRPC_UnseededStoreRefuses pins the guard both RPCs share:
// an API whose store never initialized (a pre-seed call, or a broken Init)
// refuses with an explicit error instead of reporting a silently-empty
// answer — the modal must never learn "nothing to clean up" from a backend
// that cannot look.
func TestLegacyArchiveRPC_UnseededStoreRefuses(t *testing.T) {
	api := &FrontendAPI{}
	api.seedPublished.Store(true)

	if _, err := api.GetLegacyArchiveMigrationStatus(); err == nil || !strings.Contains(err.Error(), "session store not initialized") {
		t.Fatalf("the status scan must refuse without a store, got err=%v", err)
	}
	if _, err := api.RunLegacyArchiveMigration(); err == nil || !strings.Contains(err.Error(), "session store not initialized") {
		t.Fatalf("the cleanup run must refuse without a store, got err=%v", err)
	}
	if err := api.RevealLegacyArchiveSessionDir("sess-1"); err == nil || !strings.Contains(err.Error(), "session store not initialized") {
		t.Fatalf("the reveal must refuse without a store, got err=%v", err)
	}
}

// TestLegacyArchiveReveal_ArchivedSessionDir pins the per-row reveal: the
// directory is rebuilt from the STORED row through config.SessionDir and
// handed to the shared launcher seam (DefaultRevealOpener in production)
// without a selection — exactly the path the result's `failures` row
// carries, so "show in Finder" lands on the directory the cleanup could not
// purge.
func TestLegacyArchiveReveal_ArchivedSessionDir(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	chat, _ := legacyArchivedChatSession(t, h)
	rec := &recordingReveal{}
	h.api.revealOpener = rec.open

	if err := h.api.RevealLegacyArchiveSessionDir(chat.ID); err != nil {
		t.Fatalf("reveal: %v", err)
	}
	if got := rec.count(); got != 1 {
		t.Fatalf("launcher calls = %d, want 1", got)
	}
	want := config.SessionDir(h.agentDir, project.NoProjectID, chat.ID)
	if call := rec.last(); call.revealDir != want || call.selectPath != "" {
		t.Fatalf("launcher call = %+v, want dir %q without selection", call, want)
	}
}

// TestLegacyArchiveReveal_RefusesNonArchivedAndMissing pins the explicit
// refusals: a LIVE row (this is the cleanup dialog's affordance, never a
// general reveal), a row that does not exist, an archived row whose dir is
// gone, a regular file squatting on the dir path, and an empty id all
// refuse — and the launcher is never touched, so the file manager never
// opens somewhere else.
func TestLegacyArchiveReveal_RefusesNonArchivedAndMissing(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	live := newFreshLocalSession(t, h)
	chat, _ := legacyArchivedChatSession(t, h)
	if err := os.RemoveAll(config.SessionDir(h.agentDir, project.NoProjectID, chat.ID)); err != nil {
		t.Fatalf("remove chat dir: %v", err)
	}
	// An archived row with a regular FILE where its SessionDir must be.
	squatter := session.SessionInfo{
		ID:        uuid.NewString(),
		ProjectID: h.project.ID,
		Name:      "Squatter",
		CreatedAt: time.Now().Format(time.RFC3339),
		Archived:  true,
	}
	if err := h.store.SaveSession(context.Background(), squatter); err != nil {
		t.Fatalf("save squatter session: %v", err)
	}
	squatterPath := config.SessionDir(h.agentDir, h.project.ID, squatter.ID)
	if err := os.MkdirAll(filepath.Dir(squatterPath), 0o750); err != nil {
		t.Fatalf("mkdir squatter parent: %v", err)
	}
	if err := os.WriteFile(squatterPath, []byte("in the way"), 0o640); err != nil {
		t.Fatalf("write squatter file: %v", err)
	}
	rec := &recordingReveal{}
	h.api.revealOpener = rec.open

	cases := []struct {
		name, id, want string
	}{
		{"live row", live.ID, "is not archived"},
		{"missing row", uuid.NewString(), "not found"},
		{"missing dir", chat.ID, "session dir"},
		{"squatter file", squatter.ID, "not a directory"},
		{"empty id", "", "a session id is required"},
	}
	for _, tc := range cases {
		err := h.api.RevealLegacyArchiveSessionDir(tc.id)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%s: want a refusal containing %q, got err=%v", tc.name, tc.want, err)
		}
	}
	if got := rec.count(); got != 0 {
		t.Fatalf("a refused reveal must never launch the file manager, got %d calls", got)
	}
}
