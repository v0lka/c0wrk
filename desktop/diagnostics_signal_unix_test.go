//go:build darwin || linux

package desktop

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
)

// sendDiagnosticsSignal delivers the REAL SIGUSR1 to this test process — the
// handler under test must be armed first, since the signal's default
// disposition terminates the process. One helper for every test so the
// arming-before-sending rule is stated once.
func sendDiagnosticsSignal(t *testing.T) {
	t.Helper()
	if err := syscall.Kill(os.Getpid(), syscall.SIGUSR1); err != nil {
		t.Fatalf("send SIGUSR1: %v", err)
	}
}

// awaitSignalDump waits (bounded) for the handler to relay the n-th signal
// to the dump function.
func awaitSignalDump(t *testing.T, calls <-chan int, want int) {
	t.Helper()
	select {
	case got := <-calls:
		if got != want {
			t.Fatalf("relayed dump #%d, want #%d", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("SIGUSR1 #%d was not relayed to the dump within 10s", want)
	}
}

// TestStartDiagnosticsSignalHandler_RelaySIGUSR1AndStop pins the loop's
// contract: every delivered SIGUSR1 becomes exactly one dump call, each
// success logs the written path, and the stop is idempotent and joins the
// loop (a second stop returns at once).
func TestStartDiagnosticsSignalHandler_RelaySIGUSR1AndStop(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	calls := make(chan int, 4)
	count := 0
	stop := startDiagnosticsSignalHandler(func() (backend.DiagnosticsDump, error) {
		count++
		calls <- count
		return backend.DiagnosticsDump{Path: "/tmp/diagnostics-bundle.txt", Bytes: 12, Trigger: backend.DiagnosticsTriggerSignal}, nil
	}, func() *slog.Logger { return log })
	t.Cleanup(stop)

	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 1)
	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 2)

	stop()
	stop() // idempotent: a second release must not panic or block

	if count != 2 {
		t.Errorf("dump calls = %d, want 2", count)
	}
	out := logs.String()
	if n := strings.Count(out, "diagnostics bundle written on signal"); n != 2 {
		t.Errorf("success log lines = %d, want 2:\n%s", n, out)
	}
	for _, want := range []string{"signal=SIGUSR1", "path=/tmp/diagnostics-bundle.txt"} {
		if !strings.Contains(out, want) {
			t.Errorf("log missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "bundle not written") {
		t.Errorf("a successful dump logged a failure:\n%s", out)
	}
}

// TestStartDiagnosticsSignalHandler_DumpErrorKeepsLoop pins the failure
// policy: a dump that cannot write (no agent directory — the startup shape)
// logs at Warn with the cause and the loop keeps serving later signals.
// The log is asserted after stop() joins the loop, so the second dump's
// success line is guaranteed to have landed.
func TestStartDiagnosticsSignalHandler_DumpErrorKeepsLoop(t *testing.T) {
	var logs bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logs, nil))
	calls := make(chan int, 4)
	count := 0
	stop := startDiagnosticsSignalHandler(func() (backend.DiagnosticsDump, error) {
		count++
		calls <- count
		if count == 1 {
			return backend.DiagnosticsDump{}, errors.New("agent directory not set")
		}
		return backend.DiagnosticsDump{Path: "/tmp/second.txt", Bytes: 2, Trigger: backend.DiagnosticsTriggerSignal}, nil
	}, func() *slog.Logger { return log })
	t.Cleanup(stop)

	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 1)
	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 2)
	stop()

	out := logs.String()
	if !strings.Contains(out, "level=WARN") || !strings.Contains(out, "diagnostics signal: bundle not written") || !strings.Contains(out, "agent directory not set") {
		t.Errorf("the failed dump's Warn line is missing:\n%s", out)
	}
	if !strings.Contains(out, "path=/tmp/second.txt") {
		t.Errorf("the loop did not survive the failure — second dump not logged:\n%s", out)
	}
}

// notifyBuffer is a bytes.Buffer that signals on each write, so a test can
// await a log record landing without polling or sleeping.
type notifyBuffer struct {
	mu   sync.Mutex
	buf  bytes.Buffer
	note chan struct{}
}

func (b *notifyBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	n, err := b.buf.Write(p)
	b.mu.Unlock()
	select {
	case b.note <- struct{}{}:
	default:
	}
	return n, err
}

func (b *notifyBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// awaitLog waits (bounded) for one write notification on note.
func awaitLog(t *testing.T, note <-chan struct{}) {
	t.Helper()
	select {
	case <-note:
	case <-time.After(10 * time.Second):
		t.Fatal("log record did not land within 10s")
	}
}

// TestStartDiagnosticsSignalHandler_LoggerAccessorFollowsReinit pins the
// accessor contract: the loop reads the logger through the accessor at each
// record, so a logger swap after Startup's maybeReinitLogger (which closes the
// bootstrap sink) still routes the record to the new sink. A value captured
// before the reinit would write to the closed bootstrap file and drop the
// line.
func TestStartDiagnosticsSignalHandler_LoggerAccessorFollowsReinit(t *testing.T) {
	first := &notifyBuffer{note: make(chan struct{}, 8)}
	second := &notifyBuffer{note: make(chan struct{}, 8)}
	l1 := slog.New(slog.NewTextHandler(first, nil))
	l2 := slog.New(slog.NewTextHandler(second, nil))
	var mu sync.Mutex
	current := l1
	accessor := func() *slog.Logger {
		mu.Lock()
		defer mu.Unlock()
		return current
	}
	calls := make(chan int, 4)
	count := 0
	stop := startDiagnosticsSignalHandler(func() (backend.DiagnosticsDump, error) {
		count++
		calls <- count
		return backend.DiagnosticsDump{Path: "/tmp/swap.txt", Bytes: 4, Trigger: backend.DiagnosticsTriggerSignal}, nil
	}, accessor)
	t.Cleanup(stop)

	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 1)
	awaitLog(t, first.note) // the first dump's record landed in the first sink

	// The reinit shape: swap the logger and retire the first sink.
	mu.Lock()
	current = l2
	mu.Unlock()

	sendDiagnosticsSignal(t)
	awaitSignalDump(t, calls, 2)
	awaitLog(t, second.note) // the second dump observed the swapped logger
	stop()

	if n := strings.Count(first.String(), "diagnostics bundle written on signal"); n != 1 {
		t.Errorf("first sink lines = %d, want 1:\n%s", n, first.String())
	}
	if !strings.Contains(second.String(), "diagnostics bundle written on signal") {
		t.Errorf("second sink did not receive the post-reinit record:\n%s", second.String())
	}
}

// TestDiagnosticsSignalHandler_AppWritesBundleBeforeInit pins the startup
// window: the SIGUSR1 handler is armed before Init (Startup Phase 1), and a
// bundle must still land — under the Phase 0 agent directory handed to the
// writer via SetDiagnosticsAgentDir — even though the seed is not published
// and the zero-value shell has no seed fields.
func TestDiagnosticsSignalHandler_AppWritesBundleBeforeInit(t *testing.T) {
	agentDir := t.TempDir()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	// The production startup shell: the zero-value FrontendAPI (Init has not
	// run, the seed is unpublished). Startup resolves the agent directory in
	// Phase 0 and hands it over before arming the handler.
	a := &App{FrontendAPI: &backend.FrontendAPI{}}
	a.setLogger(quiet)
	a.frontendAPI().Lifecycle().SetDiagnosticsAgentDir(agentDir)
	// Before the seed there is no instance logger: the writer's success record
	// goes to slog.Default(); keep it out of the test output.
	prevDefault := slog.Default()
	slog.SetDefault(quiet)
	t.Cleanup(func() { slog.SetDefault(prevDefault) })

	written := make(chan backend.DiagnosticsDump, 1)
	origDump := diagnosticsDumpFn
	diagnosticsDumpFn = func() (backend.DiagnosticsDump, error) {
		res, err := a.frontendAPI().Lifecycle().WriteDiagnostics(backend.DiagnosticsTriggerSignal)
		if err == nil {
			written <- res
		}
		return res, err
	}
	t.Cleanup(func() { diagnosticsDumpFn = origDump })
	a.installDiagnosticsSignalHandler()
	t.Cleanup(a.stopDiagnosticsSignalHandler)

	sendDiagnosticsSignal(t)
	var res backend.DiagnosticsDump
	select {
	case res = <-written:
	case <-time.After(10 * time.Second):
		t.Fatal("SIGUSR1 did not produce a pre-Init diagnostics bundle within 10s")
	}

	if filepath.Dir(res.Path) != config.DiagnosticsDir(agentDir) {
		t.Errorf("bundle path %q outside the diagnostics dir %q", res.Path, config.DiagnosticsDir(agentDir))
	}
	if res.Trigger != backend.DiagnosticsTriggerSignal {
		t.Errorf("Trigger = %q, want %q", res.Trigger, backend.DiagnosticsTriggerSignal)
	}
	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	content := string(raw)
	for _, want := range []string{
		"trigger: signal\n",
		"sections: PARTIAL",
		"## goroutines\n",
		"goroutine ",
		`"sections_ready": false`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("pre-Init bundle missing %q", want)
		}
	}
}

// TestDiagnosticsSignalHandler_AppWritesBundleOnSIGUSR1 pins the AC end to
// end: the App-level handler turns a real SIGUSR1 into the SAME bundle the
// RPC writes — a 0600 file under <agentDir>/diagnostics/ with the signal
// trigger and the goroutine section — through the backend's non-RPC writer.
func TestDiagnosticsSignalHandler_AppWritesBundleOnSIGUSR1(t *testing.T) {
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
		res, err := a.frontendAPI().Lifecycle().WriteDiagnostics(backend.DiagnosticsTriggerSignal)
		if err == nil {
			written <- res
		}
		return res, err
	}
	t.Cleanup(func() { diagnosticsDumpFn = origDump })
	a.installDiagnosticsSignalHandler()
	t.Cleanup(a.stopDiagnosticsSignalHandler)

	sendDiagnosticsSignal(t)
	var res backend.DiagnosticsDump
	select {
	case res = <-written:
	case <-time.After(10 * time.Second):
		t.Fatal("SIGUSR1 did not produce a diagnostics bundle within 10s")
	}

	if filepath.Dir(res.Path) != config.DiagnosticsDir(agentDir) {
		t.Errorf("bundle path %q outside the diagnostics dir %q", res.Path, config.DiagnosticsDir(agentDir))
	}
	if res.Trigger != backend.DiagnosticsTriggerSignal {
		t.Errorf("Trigger = %q, want %q", res.Trigger, backend.DiagnosticsTriggerSignal)
	}
	info, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("bundle permissions = %v, want 0600", info.Mode().Perm())
	}
	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	content := string(raw)
	for _, want := range []string{"trigger: signal\n", "## goroutines\n", "goroutine "} {
		if !strings.Contains(content, want) {
			t.Errorf("bundle missing %q", want)
		}
	}
}

// TestDiagnosticsSignalHandler_AppStopIsNilSafeAndIdempotent pins the
// Shutdown-side release: a stop before arming, and repeated stops after
// arming, are no-ops that leave no handler behind.
func TestDiagnosticsSignalHandler_AppStopIsNilSafeAndIdempotent(t *testing.T) {
	a := &App{FrontendAPI: backend.NewFrontendAPI(backend.FrontendAPIConfig{
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		AppCtx: context.Background,
	})}
	a.stopDiagnosticsSignalHandler() // never armed: nil-safe

	a.installDiagnosticsSignalHandler()
	a.stateMu.RLock()
	armed := a.diagnosticsSignalStop != nil
	a.stateMu.RUnlock()
	if !armed {
		t.Fatal("installDiagnosticsSignalHandler did not record a release function")
	}

	a.stopDiagnosticsSignalHandler()
	a.stopDiagnosticsSignalHandler()
	a.stateMu.RLock()
	left := a.diagnosticsSignalStop != nil
	a.stateMu.RUnlock()
	if left {
		t.Error("a released handler is still recorded")
	}
}
