//go:build !darwin && !linux

package desktop

// installDiagnosticsSignalHandler is a no-op on platforms without SIGUSR1
// (Windows): the DumpDiagnostics RPC is the only bundle writer there, and
// stopDiagnosticsSignalHandler's nil guard keeps Shutdown's release a no-op.
// See specs/domains/diagnostics.md.
func (a *App) installDiagnosticsSignalHandler() {}
