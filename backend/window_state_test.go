package backend

import (
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

func TestLoadWindowBounds_MissingFileReturnsDefaults(t *testing.T) {
	agentDir := t.TempDir()
	got := LoadWindowBounds(agentDir)
	want := defaultWindowBounds()
	if got != want {
		t.Fatalf("expected defaults %+v, got %+v", want, got)
	}
}

func TestLoadWindowBounds_MalformedFileReturnsDefaults(t *testing.T) {
	agentDir := t.TempDir()
	if err := os.WriteFile(config.WindowStatePath(agentDir), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := LoadWindowBounds(agentDir)
	if got != defaultWindowBounds() {
		t.Fatalf("expected defaults for malformed file, got %+v", got)
	}
}

func TestLoadWindowBounds_OutOfRangeFallsBackToDefaults(t *testing.T) {
	agentDir := t.TempDir()
	// Width/height below the minimum must be rejected in favor of defaults.
	if err := writeWindowBounds(agentDir, WindowBounds{Width: 100, Height: 100, Maximized: true}); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := LoadWindowBounds(agentDir)
	if got.Width != defaultWindowWidth || got.Height != defaultWindowHeight {
		t.Fatalf("expected default dimensions, got width=%d height=%d", got.Width, got.Height)
	}
	// Maximized is adopted regardless of dimension validity.
	if !got.Maximized {
		t.Fatalf("expected maximized flag to be preserved")
	}
}

// TestLoadWindowBounds_AdoptsTrayFlagRegardlessOfDimensions pins the
// adoption rule for the tray flag: like Maximized, minimize_to_tray is a
// plain flag that cannot strand the window, so it is carried over even when
// the persisted dimensions fail validation and fall back to defaults.
func TestLoadWindowBounds_AdoptsTrayFlagRegardlessOfDimensions(t *testing.T) {
	agentDir := t.TempDir()
	if err := writeWindowBounds(agentDir, WindowBounds{Width: 100, Height: 100, MinimizeToTray: true}); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := LoadWindowBounds(agentDir)
	if got.Width != defaultWindowWidth || got.Height != defaultWindowHeight {
		t.Fatalf("expected default dimensions, got width=%d height=%d", got.Width, got.Height)
	}
	if !got.MinimizeToTray {
		t.Fatal("expected minimize_to_tray flag to be preserved alongside defaulted dimensions")
	}
}

func TestLoadWriteWindowBounds_RoundTrip(t *testing.T) {
	agentDir := t.TempDir()
	want := WindowBounds{Width: 1600, Height: 1000, Maximized: false, MinimizeToTray: true}
	if err := writeWindowBounds(agentDir, want); err != nil {
		t.Fatalf("write: %v", err)
	}
	got := LoadWindowBounds(agentDir)
	if got != want {
		t.Fatalf("round-trip mismatch: want %+v, got %+v", want, got)
	}
}

// TestWriteResolvedWindowBounds_MaximizedPreservesRect pins the maximized
// rule: while maximized, only the Maximized flag updates and the last
// non-maximized Width/Height is preserved, so un-maximizing restores the
// user's chosen rectangle.
func TestWriteResolvedWindowBounds_MaximizedPreservesRect(t *testing.T) {
	agentDir := t.TempDir()
	prev := WindowBounds{Width: 1600, Height: 1000}
	if err := writeWindowBounds(agentDir, prev); err != nil {
		t.Fatalf("seed prev: %v", err)
	}

	writeResolvedWindowBounds(agentDir, WindowBounds{Width: 2560, Height: 1440, Maximized: true}, testLogger())

	got := LoadWindowBounds(agentDir)
	if !got.Maximized {
		t.Fatal("expected the maximized flag to be persisted")
	}
	if got.Width != 1600 || got.Height != 1000 {
		t.Fatalf("persisted bounds = %+v, want the pre-maximize rectangle 1600x1000", got)
	}
}

// TestWriteResolvedWindowBounds_PreservesTrayFlag pins the RMW reason the
// geometry persist funnels through UpdateWindowState: a whole-file rewrite
// that reset every field it does not know about would drop a just-chosen
// minimize_to_tray flag (the zero value is "off") on every debounced resize
// save. The flag must survive every geometry write.
func TestWriteResolvedWindowBounds_PreservesTrayFlag(t *testing.T) {
	agentDir := t.TempDir()
	seed := WindowBounds{Width: 1600, Height: 1000, MinimizeToTray: true}
	if err := writeWindowBounds(agentDir, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}

	writeResolvedWindowBounds(agentDir, WindowBounds{Width: 1920, Height: 1200}, testLogger())

	got := LoadWindowBounds(agentDir)
	if !got.MinimizeToTray {
		t.Fatal("the geometry persist dropped the minimize_to_tray flag")
	}
	if got.Width != 1920 || got.Height != 1200 {
		t.Fatalf("persisted bounds = %+v, want the fresh geometry 1920x1200", got)
	}
}

// TestUpdateWindowState_ConcurrentRMWNoLostUpdates pins the lock discipline
// itself (the UpdateWebviewGpuState contract, applied to window_state.json):
// concurrent read-modify-write cycles must serialize, so no increment is
// lost — an unlocked last-writer-wins implementation drops most of them.
func TestUpdateWindowState_ConcurrentRMWNoLostUpdates(t *testing.T) {
	agentDir := t.TempDir()
	const base = 1024 // at/above the load-time minimum, so validation never clamps
	if err := writeWindowBounds(agentDir, WindowBounds{Width: base, Height: 768}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	const goroutines, iters = 8, 25
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				if err := UpdateWindowState(agentDir, func(state *WindowBounds) {
					state.Width++
				}); err != nil {
					t.Errorf("UpdateWindowState: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()

	got := LoadWindowBounds(agentDir)
	if want := base + goroutines*iters; got.Width != want {
		t.Fatalf("lost updates: width = %d, want %d — the RMW lock must serialize every writer", got.Width, want)
	}
}

// TestUpdateWindowStateNotifying_CallbackHoldsTheRMWLock pins the
// notifying variant's ordering contract: the post-persist callback runs
// INSIDE the RMW critical section, so a concurrent plain writer (the
// geometry persist) cannot interleave between the first writer's persist
// and its still-running callback. That serialization is what keeps the
// live-apply order equal to the persist order for concurrent tray flips —
// a callback moved outside the lock would let a second writer's persist
// slip under the first's apply.
func TestUpdateWindowStateNotifying_CallbackHoldsTheRMWLock(t *testing.T) {
	agentDir := t.TempDir()
	if err := writeWindowBounds(agentDir, WindowBounds{Width: 1400, Height: 900}); err != nil {
		t.Fatalf("seed: %v", err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	rpcDone := make(chan error, 1)
	go func() {
		rpcDone <- UpdateWindowStateNotifying(agentDir, func(state *WindowBounds) {
			state.Maximized = true
		}, func(WindowBounds) {
			close(entered)
			<-release // park mid-callback, holding the RMW lock
		})
	}()
	<-entered

	// A concurrent plain writer must not complete while the callback is
	// parked: the non-blocking probe is safe either way, because geoDone
	// only closes after the write lands.
	geoStarted := make(chan struct{})
	geoDone := make(chan struct{})
	go func() {
		close(geoStarted)
		if err := UpdateWindowState(agentDir, func(state *WindowBounds) {
			state.Width = 1500
		}); err != nil {
			t.Errorf("concurrent write: %v", err)
		}
		close(geoDone)
	}()
	<-geoStarted
	select {
	case <-geoDone:
		t.Error("a concurrent window-state write completed while the post-persist callback was still running — the callback must hold the RMW lock")
	default:
	}

	close(release)
	if err := <-rpcDone; err != nil {
		t.Fatalf("notifying update failed: %v", err)
	}
	<-geoDone
	got := LoadWindowBounds(agentDir)
	if !got.Maximized || got.Width != 1500 {
		t.Fatalf("final state = %+v, want Maximized=true (the notifying write's mutation) and Width=1500 (the concurrent write, not lost)", got)
	}
}

func TestWindowStatePath_UnderAgentDir(t *testing.T) {
	agentDir := filepath.Join("home", ".c0wrk")
	got := config.WindowStatePath(agentDir)
	want := filepath.Join(agentDir, "window_state.json")
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

func TestDialogStatePath_UnderAgentDir(t *testing.T) {
	agentDir := filepath.Join("home", ".c0wrk")
	got := config.DialogStatePath(agentDir)
	want := filepath.Join(agentDir, "dialog_state.json")
	if got != want {
		t.Fatalf("expected %q, got %q", want, got)
	}
}

// TestWriteWindowBounds_ReplacesSymlinkInsteadOfTarget pins the #65 fix: a
// symlink planted at the fixed window_state.json path must be REPLACED by the
// atomic rename, never written through — the link target keeps its contents
// and the state file ends up a regular file at the expected path.
func TestWriteWindowBounds_ReplacesSymlinkInsteadOfTarget(t *testing.T) {
	agentDir := t.TempDir()
	victimDir := t.TempDir()
	victim := filepath.Join(victimDir, "authorized_keys")
	if err := os.WriteFile(victim, []byte("keep me"), 0o600); err != nil {
		t.Fatalf("seed victim: %v", err)
	}
	path := config.WindowStatePath(agentDir)
	if err := os.Symlink(victim, path); err != nil {
		t.Skipf("symlinks unavailable on this platform: %v", err)
	}

	if err := writeWindowBounds(agentDir, WindowBounds{Width: 1600, Height: 1000}); err != nil {
		t.Fatalf("writeWindowBounds: %v", err)
	}

	data, err := os.ReadFile(victim)
	if err != nil {
		t.Fatalf("read victim: %v", err)
	}
	if string(data) != "keep me" {
		t.Fatalf("symlink target was overwritten: %q", data)
	}
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatalf("lstat state file: %v", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		t.Fatal("state file is still a symlink; the rename did not replace it")
	}
	if !fi.Mode().IsRegular() {
		t.Fatalf("state file is not a regular file: %v", fi.Mode())
	}
}
