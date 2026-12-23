package desktop

// stopDiagnosticsSignalHandler releases the handler armed by
// installDiagnosticsSignalHandler (the unix builds; the !darwin/!linux stub
// arms nothing) and joins its loop goroutine. Idempotent and nil-safe: a
// second call, or a call on a platform that never armed one, is a no-op.
// The one untagged piece of the signal path on purpose: Shutdown (every
// platform) calls it, while everything only the unix handler consumes — the
// dump call, its seam, the release recorder, the signal spelling — lives in
// diagnostics_signal_unix.go, so no untagged declaration is left dead on the
// platforms that file is excluded from (specs/domains/diagnostics.md).
func (a *App) stopDiagnosticsSignalHandler() {
	a.stateMu.Lock()
	stop := a.diagnosticsSignalStop
	a.diagnosticsSignalStop = nil
	a.stateMu.Unlock()
	if stop != nil {
		stop()
	}
}
