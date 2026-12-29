package desktop

import (
	"github.com/v0lka/c0wrk/backend"
)

// diagnosticsDumpFn, when non-nil, replaces the backend write behind the
// armed diagnostics handler (the test seam for observing a signal- or
// event-driven dump without polling the diagnostics directory); production
// keeps it nil. A package var rather than an App field like reloadAppFn
// because the seam serves only these startup-window paths: a field would be
// declared in the untagged App struct but referenced nowhere on a platform
// whose handler file is excluded — dead code that platform's lint leg
// (golangci-lint unused) fails on.
var diagnosticsDumpFn func() (backend.DiagnosticsDump, error)

// dumpDiagnosticsOnTrigger is the armed handler's dump call — the shared
// write behind BOTH channels: the SIGUSR1 loop (darwin/linux, the "signal"
// trigger) and the Windows named-event loop (the "event" trigger). It runs
// the backend's non-RPC writer and never waits for the seed — a dump during
// startup degrades its sections instead (see
// backend.FrontendAPILifecycle.WriteDiagnostics). diagnosticsDumpFn (the
// test seam) takes precedence when set.
func (a *App) dumpDiagnosticsOnTrigger(trigger string) (backend.DiagnosticsDump, error) {
	if diagnosticsDumpFn != nil {
		return diagnosticsDumpFn()
	}
	return a.frontendAPI().Lifecycle().WriteDiagnostics(trigger)
}

// setDiagnosticsSignalStop records the handler's release function (Startup,
// once). Guarded by stateMu like every cross-goroutine App field.
func (a *App) setDiagnosticsSignalStop(stop func()) {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	a.diagnosticsSignalStop = stop
}

// RequestDiagnosticsDump is the CLI's --dump-diagnostics dispatch (main.go):
// ask the LIVE instance to write one diagnostics bundle now. Windows
// delivers the request through the named event the running app listens on
// (diagnostics_signal_windows.go); darwin/linux have no instance-targeted
// channel and answer with the SIGUSR1 recipe. The dump itself is
// asynchronous — the instance writes it on its own goroutine, so the caller
// reports the request's outcome, never the bundle's path.
func RequestDiagnosticsDump() error {
	return requestDiagnosticsDump()
}

// stopDiagnosticsSignalHandler releases the handler armed by
// installDiagnosticsSignalHandler (the darwin/linux SIGUSR1 loop and the
// Windows named-event loop; the other-platforms stub arms nothing) and joins
// its loop goroutine. Idempotent and nil-safe: a second call, or a call on a
// platform that never armed one, is a no-op. Untagged on purpose: Shutdown
// (every platform) calls it. Everything the armed channels consume — the
// dump call, its seam, the release recorder, the channel spelling — is
// untagged too, now that Windows arms a channel as well: an untagged
// declaration referenced only from build-tag-excluded files would be dead
// code on the excluded platform, which is what the lint legs catch
// (specs/domains/diagnostics.md).
func (a *App) stopDiagnosticsSignalHandler() {
	a.stateMu.Lock()
	stop := a.diagnosticsSignalStop
	a.diagnosticsSignalStop = nil
	a.stateMu.Unlock()
	if stop != nil {
		stop()
	}
}
