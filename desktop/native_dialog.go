package desktop

import "context"

// Only the caller that opened the dialog may use the selected paths.
func showNativeDialog[Options, Result any](
	a *App, show func(context.Context, Options) (Result, error), options Options, cancelled Result,
) (Result, error) {
	if !a.nativeDialogMu.TryLock() {
		a.log().Debug("native dialog request ignored while another dialog is open")
		return cancelled, nil
	}
	defer a.nativeDialogMu.Unlock()
	return show(a.wailsCtx(), options)
}
