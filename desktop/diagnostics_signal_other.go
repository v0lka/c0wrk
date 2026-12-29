//go:build !darwin && !linux && !windows

package desktop

import "errors"

// installDiagnosticsSignalHandler is a no-op on platforms with neither the
// SIGUSR1 loop (darwin/linux) nor the Windows named-event channel: the
// DumpDiagnostics RPC is the only bundle writer there, and
// stopDiagnosticsSignalHandler's nil guard keeps Shutdown's release a no-op.
// See specs/domains/diagnostics.md.
func (a *App) installDiagnosticsSignalHandler() {}

// requestDiagnosticsDump mirrors the unix answer (desktop.RequestDiagnosticsDump
// dispatches to it): without an armed listener the flag cannot reach the
// live instance, so it answers with the recipe instead of a delivery.
func requestDiagnosticsDump() error {
	return errors.New("--dump-diagnostics delivers to a live instance on Windows only; " +
		"on this host send SIGUSR1 to the running app process instead: kill -USR1 <pid>")
}
