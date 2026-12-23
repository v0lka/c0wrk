//go:build darwin || linux

package desktop

import (
	"log/slog"
	"os"
	"os/signal"
	"sync"
	"syscall"

	"github.com/v0lka/c0wrk/backend"
)

// diagnosticsSignal is the on-demand app-level diagnostics trigger: SIGUSR1
// writes the same bundle the DumpDiagnostics RPC writes
// (specs/domains/diagnostics.md). The signal is free in this process —
// crashlog owns SIGTERM/SIGINT/SIGHUP and leaves SIGQUIT to the runtime's
// own dump — and its default disposition (terminate) is nothing a desktop
// user relies on.
const diagnosticsSignal = syscall.SIGUSR1

// diagnosticsSignalName is the log spelling of the diagnostics signal (the
// os.Signal String is "user defined signal 1", which no one greps for).
const diagnosticsSignalName = "SIGUSR1"

// diagnosticsDumpFn, when non-nil, replaces the backend write behind the
// SIGUSR1 handler (the test seam for observing a signal-driven dump without
// polling the diagnostics directory); production keeps it nil. A package
// var rather than an App field like reloadAppFn because the seam serves only
// this unix-only path: a field would be declared in the untagged App struct
// but referenced nowhere on the platforms this file is excluded from — dead
// code their lint leg (golangci-lint unused) fails on.
var diagnosticsDumpFn func() (backend.DiagnosticsDump, error)

// dumpDiagnosticsOnSignal is the handler's dump call: the backend's non-RPC
// writer with the signal trigger recorded. It never waits for the seed —
// a dump during startup degrades its sections instead (see
// backend.FrontendAPILifecycle.WriteDiagnostics). diagnosticsDumpFn (the
// test seam) takes precedence when set.
func (a *App) dumpDiagnosticsOnSignal() (backend.DiagnosticsDump, error) {
	if diagnosticsDumpFn != nil {
		return diagnosticsDumpFn()
	}
	return a.frontendAPI().Lifecycle().WriteDiagnostics(backend.DiagnosticsTriggerSignal)
}

// setDiagnosticsSignalStop records the handler's release function (Startup,
// once). Guarded by stateMu like every cross-goroutine App field.
func (a *App) setDiagnosticsSignalStop(stop func()) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.diagnosticsSignalStop = stop
}

// installDiagnosticsSignalHandler arms the SIGUSR1 → diagnostics-bundle loop.
// Armed early in Startup, right after the logger exists: a hang in a later
// startup phase is exactly when the goroutine dump matters, and the backend
// writer tolerates an unpublished seed. The logger is passed as an accessor
// (a.log), not a value: Phase 2's maybeReinitLogger swaps the App logger and
// closes the bootstrap sink, so a captured value would send every record to a
// closed file. Released by Shutdown through stopDiagnosticsSignalHandler.
func (a *App) installDiagnosticsSignalHandler() {
	a.setDiagnosticsSignalStop(startDiagnosticsSignalHandler(a.dumpDiagnosticsOnSignal, a.log))
}

// startDiagnosticsSignalHandler relays diagnosticsSignal to dump until the
// returned stop function runs. A signal arriving while a dump is in flight
// is coalesced (a buffer of one: the next dump runs once the current one
// returns; further ones are dropped — a stack dump of the same moment adds
// nothing). A failed dump logs at Warn and never stops the loop. log is an
// accessor read at each record so a later logger re-init is observed. The
// stop is idempotent and joins the loop goroutine before returning, so no
// handler outlives the App it was armed on.
func startDiagnosticsSignalHandler(dump func() (backend.DiagnosticsDump, error), log func() *slog.Logger) (stop func()) {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, diagnosticsSignal)
	stopCh := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			select {
			case <-ch:
				res, err := dump()
				if err != nil {
					log().Warn("diagnostics signal: bundle not written", "signal", diagnosticsSignalName, "error", err)
					continue
				}
				log().Info("diagnostics bundle written on signal",
					"signal", diagnosticsSignalName, "path", res.Path, "bytes", res.Bytes, "dump_truncated", res.Truncated)
			case <-stopCh:
				return
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			// Stop guarantees no further delivery to ch, so the loop's only
			// possible wake-up from here is stopCh (a signal already parked
			// in the buffer may still run ONE last dump — bounded, and the
			// join below waits for it); the join returns once the loop has
			// exited.
			signal.Stop(ch)
			close(stopCh)
			<-done
		})
	}
}
