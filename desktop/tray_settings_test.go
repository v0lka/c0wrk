// SPDX-License-Identifier: Apache-2.0
//
// tray_settings_test.go — the DESKTOP seam of the minimize-to-tray setting:
// the live-apply hook injected through the FrontendAPIConfig seam
// (OnMinimizeToTrayChanged, wired in buildFrontendAPI) and the atomic
// mirror seeded from window_state.json. The backend half of the contract —
// the fail-soft load, the RMW persist, the hook-after-persist ordering —
// lives in backend/frontend_api_tray_test.go.

package desktop

import (
	"context"
	"os"
	"testing"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
)

// newTrayFixture builds an App wired to a REAL FrontendAPI over a temp
// agent dir, mirroring buildFrontendAPI's tray wiring: the hook rides the
// FrontendAPIConfig seam (production hands it to Init inside
// buildFrontendAPI), the mirror is seeded from the same state file the RPCs
// read. The config is deliberately applyDefaults-free (no watcher dirs
// against the real user directories) — the newEmbeddedFixture pattern.
func newTrayFixture(t *testing.T) (app *App, agentDir string) {
	t.Helper()
	agentDir = t.TempDir()
	recorder := &emitRecorder{}
	cfg := &config.Config{}

	app = NewApp()
	app.logger = testLoggerForPhases()
	app.wailsEmit = recorder.emit
	app.FrontendAPI = backend.NewFrontendAPI(backend.FrontendAPIConfig{
		Config:                  cfg,
		AgentDir:                agentDir,
		Logger:                  app.logger,
		EmitEvent:               recorder.emit,
		AppCtx:                  context.Background,
		OnMinimizeToTrayChanged: app.applyMinimizeToTray,
		// Wired exactly as buildFrontendAPI wires it, so the tray tests
		// exercise the production-shaped pull seam (GetTrayCrashGuardNotice
		// → the App's stored notice).
		TrayCrashGuardNoticeProvider: func() *backend.TrayCrashGuardNotice {
			return app.trayCrashGuardNotice.Load()
		},
	})
	t.Cleanup(func() { app.Lifecycle().Cleanup() })
	app.seedMinimizeToTray(agentDir)
	return app, agentDir
}

// TestMinimizeToTray_MirrorSeededAndFlippedByRPC is the full cross-seam
// contract: the mirror is seeded from the persisted state at startup, and
// every SetMinimizeToTray flip drives the desktop hook (the atomic mirror)
// in the same call — no restart, no manual re-seed — while the state file
// and the RPC answer stay in agreement.
func TestMinimizeToTray_MirrorSeededAndFlippedByRPC(t *testing.T) {
	app, agentDir := newTrayFixture(t)

	// Fresh state: the seeded mirror is the default-off flag.
	if app.minimizeToTray.Load() {
		t.Fatal("fresh state: the mirror is armed, want the default-off flag")
	}

	// A persisted-on state seeds the mirror on the next startup pass.
	if err := os.WriteFile(config.WindowStatePath(agentDir),
		[]byte(`{"width":1600,"height":1000,"minimize_to_tray":true}`), 0o600); err != nil {
		t.Fatalf("seed persisted state: %v", err)
	}
	app.seedMinimizeToTray(agentDir)
	if !app.minimizeToTray.Load() {
		t.Fatal("persisted minimize_to_tray=true did not arm the mirror")
	}

	// The RPC flip drives the desktop hook: mirror follows the persisted
	// value through the injected function, in the same call.
	if _, err := app.SetMinimizeToTray(false); err != nil {
		t.Fatalf("SetMinimizeToTray(false): %v", err)
	}
	if app.minimizeToTray.Load() {
		t.Fatal("the mid-session disable did not reach the desktop mirror (the hook did not run)")
	}
	if backend.LoadWindowBounds(agentDir).MinimizeToTray {
		t.Fatal("the mid-session disable did not persist")
	}

	if _, err := app.SetMinimizeToTray(true); err != nil {
		t.Fatalf("SetMinimizeToTray(true): %v", err)
	}
	if !app.minimizeToTray.Load() {
		t.Fatal("the mid-session enable did not reach the desktop mirror (the hook did not run)")
	}
	if !backend.LoadWindowBounds(agentDir).MinimizeToTray {
		t.Fatal("the mid-session enable did not persist")
	}
}

// TestSeedMinimizeToTray_CorruptStateFileFailsSoft pins the startup half of
// the fail-soft contract: a corrupt window_state.json seeds the default-off
// mirror without erroring or panicking — it can never block startup.
func TestSeedMinimizeToTray_CorruptStateFileFailsSoft(t *testing.T) {
	app, agentDir := newTrayFixture(t)
	if err := os.WriteFile(config.WindowStatePath(agentDir), []byte("{not json"), 0o600); err != nil {
		t.Fatalf("write corrupt state: %v", err)
	}

	app.seedMinimizeToTray(agentDir)

	if app.minimizeToTray.Load() {
		t.Fatal("corrupt state file: the mirror is armed, want the default-off flag (fail-soft)")
	}
}
