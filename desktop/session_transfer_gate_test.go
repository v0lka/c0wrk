// SPDX-License-Identifier: Apache-2.0
//
// session_transfer_gate_test.go — the experimental gate over the session
// export/import dialog methods (ADR-143 Decision 8) at the DESKTOP surfaces:
// ExportSession and PickSessionArchive refuse on backend.SessionTransferAllowed
// (the pure desktop-side form of the RPC gate — the WebAccessMountAllowed
// precedent) BEFORE any native dialog opens, and keep the pre-Startup
// fail-fast context guard in front of it: the gate predicate reads the live
// config pointer without the seedAcquire the backend RPC gate performs, so a
// pre-Startup call must still hit the cheap context guard, never park on an
// unpublished seed.

package desktop

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// setWailsCtxForTest installs a startup-shaped context so the dialog
// methods' wailsCtx guard passes and the gate check itself becomes
// reachable — the same stateMu-guarded write Startup performs.
func setWailsCtxForTest(ctx context.Context, a *App) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.ctx = ctx
}

// TestSessionTransferDialogMethodsGateClosed pins the gate the task fixes:
// with the Wails context present but the experimental master gate closed —
// both the uncaptured-config degenerate (nil config fails closed) and an
// explicitly disabled config — both dialog methods return the backend's
// shared ErrSessionTransferDisabled instead of opening a native modal. The
// error is the same value the backend RPCs return, so callers (and tests)
// match it with errors.Is across both layers.
func TestSessionTransferDialogMethodsGateClosed(t *testing.T) {
	a := NewApp()
	setWailsCtxForTest(context.Background(), a)

	// No config captured yet (pre-Startup degenerate): fail closed.
	path, err := a.PickSessionArchive()
	if !errors.Is(err, backend.ErrSessionTransferDisabled) {
		t.Fatalf("PickSessionArchive behind a closed gate: %v, want ErrSessionTransferDisabled", err)
	}
	if path != "" {
		t.Fatalf("refused pick returned a path %q", path)
	}
	path, err = a.ExportSession("any-session", sessionexport.Options{})
	if !errors.Is(err, backend.ErrSessionTransferDisabled) {
		t.Fatalf("ExportSession behind a closed gate: %v, want ErrSessionTransferDisabled", err)
	}
	if path != "" {
		t.Fatalf("refused export returned a path %q", path)
	}

	// Explicitly captured config with the master switch off: same refusal —
	// what a closed experimental.enabled in the running app produces.
	a.setConfigRef(&config.Config{Experimental: config.ExperimentalConfig{Enabled: false}}, "")
	if _, err := a.PickSessionArchive(); !errors.Is(err, backend.ErrSessionTransferDisabled) {
		t.Fatalf("PickSessionArchive with experimental.enabled=false: %v", err)
	}
	if _, err := a.ExportSession("any-session", sessionexport.Options{}); !errors.Is(err, backend.ErrSessionTransferDisabled) {
		t.Fatalf("ExportSession with experimental.enabled=false: %v", err)
	}

	if !strings.Contains(backend.ErrSessionTransferDisabled.Error(), "experimental") {
		t.Fatalf("refusal must name the experimental gate: %v", backend.ErrSessionTransferDisabled)
	}
}

// TestSessionTransferDialogMethodsRefuseBeforeStartup pins the pre-Startup
// contract the zero-value FrontendAPI shell relies on: with no Wails context
// both dialog methods fail fast on the context guard. Any check that touched
// the backend gate here would park forever on the unpublished seed — the
// guard order (context first, gate second) is what keeps the degenerate
// call cheap instead of hung.
func TestSessionTransferDialogMethodsRefuseBeforeStartup(t *testing.T) {
	a := NewApp()

	path, err := a.PickSessionArchive()
	if err == nil || !strings.Contains(err.Error(), "application context is not initialized") || path != "" {
		t.Fatalf("PickSessionArchive before Startup: %q, %v", path, err)
	}
	path, err = a.ExportSession("any-session", sessionexport.Options{})
	if err == nil || !strings.Contains(err.Error(), "application context is not initialized") || path != "" {
		t.Fatalf("ExportSession before Startup: %q, %v", path, err)
	}
}
