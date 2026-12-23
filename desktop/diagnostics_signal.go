package desktop

import (
	"github.com/v0lka/c0wrk/backend"
)

// diagnosticsSignalName is the log spelling of the diagnostics signal (the
// os.Signal String is "user defined signal 1", which no one greps for).
const diagnosticsSignalName = "SIGUSR1"

// dumpDiagnosticsOnSignal is the handler's dump call: the backend's non-RPC
// writer with the signal trigger recorded. It never waits for the seed —
// a dump during startup degrades its sections instead (see
// backend.FrontendAPILifecycle.WriteDiagnostics). diagnosticsDumpFn (the
// test seam) takes precedence when set.
func (a *App) dumpDiagnosticsOnSignal() (backend.DiagnosticsDump, error) {
	if a.diagnosticsDumpFn != nil {
		return a.diagnosticsDumpFn()
	}
	return a.frontendAPI().Lifecycle().WriteDiagnostics(backend.DiagnosticsTriggerSignal)
}

// stopDiagnosticsSignalHandler releases the handler armed by
// installDiagnosticsSignalHandler and joins its loop goroutine. Idempotent
// and nil-safe: a second call, or a call on a platform that never armed one,
// is a no-op.
func (a *App) stopDiagnosticsSignalHandler() {
	a.stateMu.Lock()
	stop := a.diagnosticsSignalStop
	a.diagnosticsSignalStop = nil
	a.stateMu.Unlock()
	if stop != nil {
		stop()
	}
}

// setDiagnosticsSignalStop records the handler's release function (Startup,
// once). Guarded by stateMu like every cross-goroutine App field.
func (a *App) setDiagnosticsSignalStop(stop func()) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.diagnosticsSignalStop = stop
}
