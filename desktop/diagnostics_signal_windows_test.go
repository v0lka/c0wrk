//go:build windows

package desktop

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
	"golang.org/x/sys/windows"
)

// useTestDiagnosticsEventName points the channel under test at a per-test
// unique event name instead of the fixed production one, so the suite never
// collides with a live c0wrk instance (which owns the fixed name: a
// CreateEvent on it returns ERROR_ALREADY_EXISTS, while OpenEvent succeeds).
// The default is restored after the test's own cleanups — t.Cleanup is LIFO,
// so a handler stop registered after this call joins its loop first, and the
// listener never observes the restore.
func useTestDiagnosticsEventName(t *testing.T) string {
	t.Helper()
	name := fmt.Sprintf(`Local\c0wrk-diagnostics-test-%d-%s`,
		os.Getpid(), strings.ReplaceAll(t.Name(), "/", "-"))
	orig := diagnosticsEventName
	diagnosticsEventName = name
	t.Cleanup(func() { diagnosticsEventName = orig })
	return name
}

// signalDiagnosticsEvent performs the CLI side of the contract from a second
// goroutine: open the named event with EVENT_MODIFY_STATE — exactly what the
// --dump-diagnostics dispatch does — and signal it. Bounded, hard-failing.
func signalDiagnosticsEvent(t *testing.T) {
	t.Helper()
	errCh := make(chan error, 1)
	go func() {
		namePtr, err := windows.UTF16PtrFromString(diagnosticsEventName)
		if err != nil {
			errCh <- err
			return
		}
		h, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, namePtr)
		if err != nil {
			errCh <- err
			return
		}
		if err := windows.SetEvent(h); err != nil {
			_ = windows.CloseHandle(h)
			errCh <- err
			return
		}
		errCh <- windows.CloseHandle(h)
	}()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("the CLI-side SetEvent failed: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the named event was not openable within 10s")
	}
}

// awaitEventDump waits (bounded) for the handler to relay the SetEvent to the
// dump function.
func awaitEventDump(t *testing.T, calls <-chan string) {
	t.Helper()
	select {
	case <-calls:
	case <-time.After(10 * time.Second):
		t.Fatal("SetEvent was not relayed to the dump within 10s")
	}
}

// TestDiagnosticsEventHandler_RoundTripSetEventToDump pins the Windows
// circle: the armed listener's named event round-trips a CLI-side
// OpenEvent → SetEvent (from a second goroutine) into exactly one dump call,
// and the release is idempotent, joins the loop, and clears the recorded
// stop — the App-level twin of the SIGUSR1 loop's contract.
func TestDiagnosticsEventHandler_RoundTripSetEventToDump(t *testing.T) {
	useTestDiagnosticsEventName(t)
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &App{FrontendAPI: backend.NewFrontendAPI(backend.FrontendAPIConfig{
		Logger: quiet,
		AppCtx: context.Background,
	})}
	a.setLogger(quiet)
	a.stopDiagnosticsSignalHandler() // never armed: nil-safe

	calls := make(chan string, 4)
	origDump := diagnosticsDumpFn
	diagnosticsDumpFn = func() (backend.DiagnosticsDump, error) {
		calls <- "dump"
		return backend.DiagnosticsDump{Path: `C:\diagnostics\bundle.txt`, Bytes: 1, Trigger: backend.DiagnosticsTriggerEvent}, nil
	}
	t.Cleanup(func() { diagnosticsDumpFn = origDump })
	a.installDiagnosticsSignalHandler()
	t.Cleanup(a.stopDiagnosticsSignalHandler)
	a.stateMu.RLock()
	armed := a.diagnosticsSignalStop != nil
	a.stateMu.RUnlock()
	if !armed {
		t.Fatal("installDiagnosticsSignalHandler did not record a release function")
	}

	signalDiagnosticsEvent(t)
	awaitEventDump(t, calls)

	a.stopDiagnosticsSignalHandler()
	a.stopDiagnosticsSignalHandler() // idempotent: a second release must not panic or block
	a.stateMu.RLock()
	left := a.diagnosticsSignalStop != nil
	a.stateMu.RUnlock()
	if left {
		t.Error("a released handler is still recorded")
	}
}

// TestDiagnosticsEventHandler_AppWritesBundleOnSetEvent pins the AC end to
// end: the App-level handler turns a CLI-side SetEvent into the SAME bundle
// the RPC writes — a file under <agentDir>/diagnostics/ with the EVENT
// trigger and the goroutine section — through the backend's non-RPC writer.
// The writer's 0600 create mode is pinned by the untagged contract test
// (backend/frontend_api_diagnostics_test.go); Windows files carry no POSIX
// permission bits, so here the bundle is only asserted writable.
func TestDiagnosticsEventHandler_AppWritesBundleOnSetEvent(t *testing.T) {
	useTestDiagnosticsEventName(t)
	agentDir := t.TempDir()
	// Both loggers discard: the handler's success record goes to the App
	// logger, the writer's to the FrontendAPI's — neither belongs in the
	// test output.
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	a := &App{FrontendAPI: backend.NewFrontendAPI(backend.FrontendAPIConfig{
		Logger:   quiet,
		AgentDir: agentDir,
		AppCtx:   context.Background,
	})}
	a.setLogger(quiet)
	// The seam observes the dump instead of polling the directory: the
	// closure runs the REAL backend write and hands the result to the test.
	written := make(chan backend.DiagnosticsDump, 1)
	origDump := diagnosticsDumpFn
	diagnosticsDumpFn = func() (backend.DiagnosticsDump, error) {
		res, err := a.frontendAPI().Lifecycle().WriteDiagnostics(backend.DiagnosticsTriggerEvent)
		if err == nil {
			written <- res
		}
		return res, err
	}
	t.Cleanup(func() { diagnosticsDumpFn = origDump })
	a.installDiagnosticsSignalHandler()
	t.Cleanup(a.stopDiagnosticsSignalHandler)

	signalDiagnosticsEvent(t)
	var res backend.DiagnosticsDump
	select {
	case res = <-written:
	case <-time.After(10 * time.Second):
		t.Fatal("SetEvent did not produce a diagnostics bundle within 10s")
	}

	if filepath.Dir(res.Path) != config.DiagnosticsDir(agentDir) {
		t.Errorf("bundle path %q outside the diagnostics dir %q", res.Path, config.DiagnosticsDir(agentDir))
	}
	if res.Trigger != backend.DiagnosticsTriggerEvent {
		t.Errorf("Trigger = %q, want %q", res.Trigger, backend.DiagnosticsTriggerEvent)
	}
	info, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	// Windows files carry no POSIX permission bits: os.Stat derives the mode
	// from FILE_ATTRIBUTE_READONLY (0444 when set, else 0666), and the
	// writer's 0600 create never sets that attribute. Pin only what the
	// platform can report — the bundle must not be read-only.
	if info.Mode().Perm()&0o200 == 0 {
		t.Errorf("bundle is read-only (mode %v), want a writable file (the 0600 create never sets the read-only attribute)", info.Mode().Perm())
	}
	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"trigger: event\n", "## goroutines\n", "goroutine "} {
		if !strings.Contains(content, want) {
			t.Errorf("bundle missing %q", want)
		}
	}
}

// TestRequestDiagnosticsDump_MissingInstance pins the CLI's failure shape:
// with no live instance the event name does not resolve, OpenEvent fails,
// and the dispatch reports an actionable error naming the event instead of a
// silent success. The per-test unique name guarantees no instance owns it,
// so the test is deterministic even on a machine with a live c0wrk.
func TestRequestDiagnosticsDump_MissingInstance(t *testing.T) {
	name := useTestDiagnosticsEventName(t)
	err := requestDiagnosticsDump()
	if err == nil {
		t.Fatal("requestDiagnosticsDump succeeded without a live instance")
	}
	if !strings.Contains(err.Error(), name) {
		t.Errorf("the missing-instance error does not name the event %q: %v", name, err)
	}
}
