package backend

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// newTrayTestAPI builds a FrontendAPI over a temp agent dir with the given
// live-apply hook — the FrontendAPIConfig seam desktop wires in
// buildFrontendAPI. The bare zero config keeps Init off the real user
// directories (no skill/agent watcher dirs, applyDefaults-free).
func newTrayTestAPI(t *testing.T, agentDir string, log *slog.Logger, hook func(bool)) *FrontendAPI {
	t.Helper()
	if log == nil {
		log = testLogger()
	}
	f := NewFrontendAPI(FrontendAPIConfig{
		Config:                  &config.Config{},
		AgentDir:                agentDir,
		Logger:                  log,
		OnMinimizeToTrayChanged: hook,
	})
	t.Cleanup(func() { f.Lifecycle().Cleanup() })
	return f
}

// TestTraySettings_RoundTrip is the Get/Set contract: fresh state reads the
// default-off flag, Set persists both directions, and Get (plus the state
// file itself) agrees with the RPC answer. The nil hook also proves the
// no-desktop-wiring case stays a pure state-file operation.
func TestTraySettings_RoundTrip(t *testing.T) {
	agentDir := t.TempDir()
	f := newTrayTestAPI(t, agentDir, nil, nil)

	if got := f.GetTraySettings(); got.MinimizeToTray {
		t.Fatal("fresh state: minimize_to_tray = true, want the default false")
	}

	got, err := f.SetMinimizeToTray(true)
	if err != nil {
		t.Fatalf("SetMinimizeToTray(true): %v", err)
	}
	if !got.MinimizeToTray {
		t.Fatal("SetMinimizeToTray(true) answered minimize_to_tray = false")
	}
	if got := f.GetTraySettings(); !got.MinimizeToTray {
		t.Fatal("GetTraySettings after enable: minimize_to_tray = false")
	}
	if state := LoadWindowBounds(agentDir); !state.MinimizeToTray {
		t.Fatal("persisted state after enable: minimize_to_tray = false")
	}

	got, err = f.SetMinimizeToTray(false)
	if err != nil {
		t.Fatalf("SetMinimizeToTray(false): %v", err)
	}
	if got.MinimizeToTray {
		t.Fatal("SetMinimizeToTray(false) answered minimize_to_tray = true")
	}
	if state := LoadWindowBounds(agentDir); state.MinimizeToTray {
		t.Fatal("persisted state after disable: minimize_to_tray = true")
	}
}

// TestSetMinimizeToTray_PreservesGeometry pins the other half of the RMW
// contract: the tray flip rewrites the whole state file and must carry the
// persisted geometry through, exactly as the geometry persist carries the
// tray flag.
func TestSetMinimizeToTray_PreservesGeometry(t *testing.T) {
	agentDir := t.TempDir()
	seed := WindowBounds{Width: 1600, Height: 1000, Maximized: true}
	if err := writeWindowBounds(agentDir, seed); err != nil {
		t.Fatalf("seed: %v", err)
	}
	f := newTrayTestAPI(t, agentDir, nil, nil)

	if _, err := f.SetMinimizeToTray(true); err != nil {
		t.Fatalf("SetMinimizeToTray(true): %v", err)
	}

	got := LoadWindowBounds(agentDir)
	if got.Width != seed.Width || got.Height != seed.Height || !got.Maximized {
		t.Fatalf("the tray flip clobbered geometry: got %+v, want %+v", got, seed)
	}
	if !got.MinimizeToTray {
		t.Fatal("the tray flip did not persist the flag")
	}
}

// TestGetTraySettings_CorruptStateFileFailsSoft pins the fail-soft load: a
// malformed window_state.json resolves to the default-off flag — never an
// error, never a startup blocker — and the next successful Set heals the
// file (the RMW loads the defaults, mutates, persists).
func TestGetTraySettings_CorruptStateFileFailsSoft(t *testing.T) {
	agentDir := t.TempDir()
	if err := os.WriteFile(config.WindowStatePath(agentDir), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}
	f := newTrayTestAPI(t, agentDir, nil, nil)

	if got := f.GetTraySettings(); got.MinimizeToTray {
		t.Fatal("corrupt state file: minimize_to_tray = true, want the default false (fail-soft)")
	}

	if _, err := f.SetMinimizeToTray(true); err != nil {
		t.Fatalf("SetMinimizeToTray over a corrupt file: %v", err)
	}
	if got := f.GetTraySettings(); !got.MinimizeToTray {
		t.Fatal("GetTraySettings after the healing write: minimize_to_tray = false")
	}
}

// TestSetMinimizeToTray_InvokesLiveApplyHook is the flip-calls-hook
// criterion: the desktop-injected function runs once per successful flip,
// synchronously, with the persisted value — the live-apply contract that
// mounts/dismounts the tray without a restart.
func TestSetMinimizeToTray_InvokesLiveApplyHook(t *testing.T) {
	agentDir := t.TempDir()
	var calls []bool
	f := newTrayTestAPI(t, agentDir, nil, func(enabled bool) { calls = append(calls, enabled) })

	if _, err := f.SetMinimizeToTray(true); err != nil {
		t.Fatalf("SetMinimizeToTray(true): %v", err)
	}
	if _, err := f.SetMinimizeToTray(false); err != nil {
		t.Fatalf("SetMinimizeToTray(false): %v", err)
	}

	if len(calls) != 2 || calls[0] != true || calls[1] != false {
		t.Fatalf("live-apply hook calls = %v, want exactly [true false]", calls)
	}
}

// TestSetMinimizeToTray_ConcurrentOppositeFlipsStayConsistent: Wails runs
// each binding call on its own goroutine, so two opposite flips can race
// (the desktop UI and the web-access reflection surface, two tabs). The
// persist and the live-apply hook run in ONE window-state critical
// section, so the apply order always equals the persist order: after both
// RPCs return, the LAST applied hook value equals the persisted flag —
// the "live tray never diverges from the file" contract.
func TestSetMinimizeToTray_ConcurrentOppositeFlipsStayConsistent(t *testing.T) {
	agentDir := t.TempDir()
	applied := make(chan bool, 2)
	f := newTrayTestAPI(t, agentDir, nil, func(enabled bool) { applied <- enabled })

	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		if _, err := f.SetMinimizeToTray(true); err != nil {
			t.Errorf("concurrent enable: %v", err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := f.SetMinimizeToTray(false); err != nil {
			t.Errorf("concurrent disable: %v", err)
		}
	}()
	wg.Wait()

	first, second := <-applied, <-applied
	persisted := LoadWindowBounds(agentDir).MinimizeToTray
	if second != persisted {
		t.Errorf("the live apply diverged from the file under concurrent opposite flips: applied %v then %v, file = %v", first, second, persisted)
	}
}

// TestSetMinimizeToTray_PersistFailureSkipsHook pins the ordering: the hook
// fires only after a SUCCESSFUL persist. A directory planted at the
// state-file path fails the atomic rename (rename(2) of a file onto a
// directory is EISDIR) while the load stays fail-soft — the failure is an
// error return plus one Warn record, never a hook run on an unpersisted
// flip.
func TestSetMinimizeToTray_PersistFailureSkipsHook(t *testing.T) {
	agentDir := t.TempDir()
	if err := os.Mkdir(config.WindowStatePath(agentDir), 0o755); err != nil {
		t.Fatalf("mkdir at the state-file path: %v", err)
	}

	var buf bytes.Buffer
	log := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))
	hookCalls := 0
	f := newTrayTestAPI(t, agentDir, log, func(bool) { hookCalls++ })

	_, err := f.SetMinimizeToTray(true)
	if err == nil {
		t.Fatal("SetMinimizeToTray over an unwritable state path: expected an error")
	}
	if !strings.Contains(err.Error(), "persisting minimize_to_tray setting") {
		t.Errorf("the error does not name the setting: %v", err)
	}
	if hookCalls != 0 {
		t.Fatalf("the live-apply hook ran %d times after a FAILED persist; it must fire only on success", hookCalls)
	}
	if !strings.Contains(buf.String(), "failed to persist minimize_to_tray setting") {
		t.Errorf("the persist failure must leave a Warn record, got:\n%s", buf.String())
	}
	if strings.Contains(buf.String(), "minimize to tray setting changed") {
		t.Errorf("the success Info record fired despite the failed persist:\n%s", buf.String())
	}
}

// TestTraySettings_WireContract pins the RPC wire shape: one boolean field,
// minimize_to_tray, in both directions — the frontend binding surface
// (specs/contracts/desktop-frontend.md) must not drift silently.
func TestTraySettings_WireContract(t *testing.T) {
	data, err := json.Marshal(TraySettings{MinimizeToTray: true})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(data) != `{"minimize_to_tray":true}` {
		t.Fatalf("wire shape drifted: %s", data)
	}

	var s TraySettings
	if err := json.Unmarshal([]byte(`{"minimize_to_tray":false}`), &s); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if s.MinimizeToTray {
		t.Fatalf("unmarshaled minimize_to_tray = true, want false")
	}
}

// TestGetTrayCrashGuardNotice is the pull contract behind the crash-loop
// self-heal toast: the getter returns VERBATIM whatever the desktop
// provider holds — the stored notice when the guard fired, nil when it did
// not (clean run, flag off) — and a nil provider (every fixture without
// desktop wiring) degrades to a plain nil answer, never a panic. The
// pull-based shape is the point: the mid-Startup runtime_error emit races
// the webview subscription, so this RPC is the reliable delivery path.
func TestGetTrayCrashGuardNotice(t *testing.T) {
	agentDir := t.TempDir()

	// No provider wired (the no-desktop-wiring case): plain nil.
	bare := newTrayTestAPI(t, agentDir, nil, nil)
	if got := bare.GetTrayCrashGuardNotice(); got != nil {
		t.Fatalf("nil provider: GetTrayCrashGuardNotice() = %+v, want nil", got)
	}

	// The provider wired as buildFrontendAPI wires it, over the notice
	// desktop stores: nil before the guard fires, the notice afterwards.
	stored := &TrayCrashGuardNotice{
		ID:        "notice-1",
		Message:   "The previous c0wrk run crashed while the system tray was enabled.",
		ErrorCode: "tray_crash_loop_guard",
	}
	f := NewFrontendAPI(FrontendAPIConfig{
		Config:                       &config.Config{},
		AgentDir:                     agentDir,
		Logger:                       testLogger(),
		TrayCrashGuardNoticeProvider: func() *TrayCrashGuardNotice { return stored },
	})
	t.Cleanup(func() { f.Lifecycle().Cleanup() })

	if got := f.GetTrayCrashGuardNotice(); got != stored {
		t.Fatalf("provider wired: GetTrayCrashGuardNotice() = %+v, want the stored notice verbatim", got)
	}

	empty := NewFrontendAPI(FrontendAPIConfig{
		Config:                       &config.Config{},
		AgentDir:                     agentDir,
		Logger:                       testLogger(),
		TrayCrashGuardNoticeProvider: func() *TrayCrashGuardNotice { return nil },
	})
	t.Cleanup(func() { empty.Lifecycle().Cleanup() })
	if got := empty.GetTrayCrashGuardNotice(); got != nil {
		t.Fatalf("provider reporting no notice: GetTrayCrashGuardNotice() = %+v, want nil", got)
	}
}

// TestTrayCrashGuardNotice_WireContract pins the RPC wire shape: the same
// three fields the runtime_error toast payload carries (id, message,
// error_code), in both directions — the frontend binding surface
// (specs/contracts/desktop-frontend.md) must not drift silently.
func TestTrayCrashGuardNotice_WireContract(t *testing.T) {
	data, err := json.Marshal(TrayCrashGuardNotice{
		ID:        "n-1",
		Message:   "m",
		ErrorCode: "tray_crash_loop_guard",
	})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if string(data) != `{"id":"n-1","message":"m","error_code":"tray_crash_loop_guard"}` {
		t.Fatalf("wire shape drifted: %s", data)
	}

	var n TrayCrashGuardNotice
	if err := json.Unmarshal([]byte(`{"id":"n-2","message":"m2","error_code":"tray_crash_loop_guard"}`), &n); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if n.ID != "n-2" || n.Message != "m2" || n.ErrorCode != "tray_crash_loop_guard" {
		t.Fatalf("unmarshaled notice = %+v", n)
	}
}
