package backend

import (
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/v0lka/c0wrk/backend/session"
)

// newListingFixture builds a FrontendAPI over a non-git workspace with the
// session Manager wired, the way the desktop wires it for the file tree. The
// git repo probe is pre-seed so a listing never spawns git: the fixture runs
// inside a synctest bubble, which must stay free of real subprocess waits.
func newListingFixture(t *testing.T) (*FrontendAPI, *session.Manager, string) {
	t.Helper()
	agentDir := t.TempDir()
	ws := filepath.Join(agentDir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	mgr := session.NewManager(nil, func(session.Event) {}, agentDir)
	mgr.SetLogger(slog.New(slog.DiscardHandler)) // the cleanup Shutdown record must not reach the test output
	t.Cleanup(mgr.Shutdown)
	f := &FrontendAPI{agentDir: agentDir, app: &Application{manager: mgr}}
	f.seedPublished.Store(true)
	f.activeProjectMu.Lock()
	f.activeProjectID = "test-project"
	f.activeProjectPath = ws
	f.activeProjectMu.Unlock()
	f.gitRepoCache = map[string]gitRepoCacheEntry{ws: {isRepo: false, expiry: time.Now().Add(time.Hour)}}
	return f, mgr, ws
}

// listingFlags lists ws and returns name → gitIgnored.
func listingFlags(t *testing.T, f *FrontendAPI, ws string) map[string]bool {
	t.Helper()
	nodes, err := f.ListDirectory(ws, false)
	if err != nil {
		t.Fatalf("ListDirectory: %v", err)
	}
	flags := make(map[string]bool, len(nodes))
	for _, n := range nodes {
		flags[n.Name] = n.GitIgnored
	}
	return flags
}

// TestListDirectory_SharesManagerResolver_ForwardedEditIsVisible pins both
// halves of the file tree's resolver contract (specs/domains/workspace.md,
// lazy per-root ignore resolvers):
//
//   - the listing's .aiignore flags come from the session Manager's resolver
//     — the same one the agent path uses. An unforwarded edit is still served
//     stale to the listing, because the synctest bubble freezes the
//     resolver's clock so its TTL cannot expire; a per-call build would
//     already answer with the edit.
//   - an ignore-file change forwarded through Manager.InvalidateIgnoreDir —
//     exactly what the workspace watcher callback does — is visible to the
//     very next listing.
//
// No wall-clock sleeps: the bubble's clock advances only where a test says so.
func TestListDirectory_SharesManagerResolver_ForwardedEditIsVisible(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f, mgr, ws := newListingFixture(t)
		aiignore := filepath.Join(ws, ".aiignore")
		if err := os.WriteFile(aiignore, []byte("secret.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"secret.txt", "normal.txt"} {
			if err := os.WriteFile(filepath.Join(ws, name), []byte("x"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		// Warm the shared resolver exactly as the agent path (a SendMessage)
		// would.
		if _, err := mgr.IgnoreResolver(ws); err != nil {
			t.Fatalf("warm IgnoreResolver: %v", err)
		}

		first := listingFlags(t, f, ws)
		if !first["secret.txt"] || first["normal.txt"] {
			t.Fatalf("first listing flags = %v, want secret.txt flagged and normal.txt not", first)
		}

		if err := os.WriteFile(aiignore, []byte("normal.txt\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		stale := listingFlags(t, f, ws)
		if !stale["secret.txt"] || stale["normal.txt"] {
			t.Fatalf("the listing must be served by the manager's cached resolver, got flags %v", stale)
		}

		// The workspace watcher's forwarding for exactly this change.
		mgr.InvalidateIgnoreDir([]string{aiignore})

		fresh := listingFlags(t, f, ws)
		if fresh["secret.txt"] || !fresh["normal.txt"] {
			t.Fatalf("forwarded .aiignore edit must reach the next listing, got flags %v", fresh)
		}
	})
}

// TestListDirectory_WithoutManagerBuildsResolverDirectly keeps the
// manager-less fallback (tests and embedders without a session Manager) on
// the resolver path: the listing still carries .aiignore flags.
func TestListDirectory_WithoutManagerBuildsResolverDirectly(t *testing.T) {
	agentDir := t.TempDir()
	ws := filepath.Join(agentDir, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, ".aiignore"), []byte("secret.txt\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"secret.txt", "normal.txt"} {
		if err := os.WriteFile(filepath.Join(ws, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	f := &FrontendAPI{agentDir: agentDir}
	f.seedPublished.Store(true)
	f.activeProjectMu.Lock()
	f.activeProjectID = "test-project"
	f.activeProjectPath = ws
	f.activeProjectMu.Unlock()

	flags := listingFlags(t, f, ws)
	if !flags["secret.txt"] {
		t.Errorf("secret.txt must be flagged, got %v", flags)
	}
	if flags["normal.txt"] {
		t.Errorf("normal.txt must not be flagged, got %v", flags)
	}
}
