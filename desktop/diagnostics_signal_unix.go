//go:build darwin || linux

package desktop

import (
	"errors"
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

// installDiagnosticsSignalHandler arms the SIGUSR1 → diagnostics-bundle loop.
// Armed early in Startup, right after the logger exists: a hang in a later
// startup phase is exactly when the goroutine dump matters, and the backend
// writer tolerates an unpublished seed. The logger is passed as an accessor
// (a.log), not a value: Phase 2's maybeReinitLogger swaps the App logger and
// closes the bootstrap sink, so a captured value would send every record to a
// closed file. Released by Shutdown through stopDiagnosticsSignalHandler.
func (a *App) installDiagnosticsSignalHandler() {
	trigger := backend.DiagnosticsTriggerSignal
	a.setDiagnosticsSignalStop(startDiagnosticsSignalHandler(
		func() (backend.DiagnosticsDump, error) { return a.dumpDiagnosticsOnTrigger(trigger) },
		a.log,
	))
}

// requestDiagnosticsDump answers the CLI's --dump-diagnostics dispatch
// (desktop.RequestDiagnosticsDump): darwin/linux have no instance-targeted
// request channel — the operator's recipe is a direct SIGUSR1 to the app
// process — so the flag answers with that recipe instead of a delivery
// (specs/domains/diagnostics.md, specs/domains/cli.md).
func requestDiagnosticsDump() error {
	return errors.New("--dump-diagnostics delivers to a live instance on Windows only; " +
		"on this host send SIGUSR1 to the running app process instead: kill -USR1 <pid>")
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
