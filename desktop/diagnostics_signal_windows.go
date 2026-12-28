//go:build windows

package desktop

import (
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"

	"github.com/v0lka/c0wrk/backend"
	"golang.org/x/sys/windows"
)

// diagnosticsEventName is the named kernel event the live instance creates
// and the CLI's --dump-diagnostics dispatch signals (specs/domains/cli.md).
// The name is fixed on purpose: the single-instance lock (ADR-075) keeps
// exactly one live app process, so one listener owns the name — a
// PID-qualified spelling would need the CLI to discover the PID first.
//
// It is a variable only so the windows tests can substitute a per-test
// unique name (the same seam pattern as diagnosticsDumpFn) and stay
// deterministic on a machine with a live c0wrk instance; production never
// overrides the fixed default.
var diagnosticsEventName = `Local\c0wrk-diagnostics-dump`

// installDiagnosticsSignalHandler arms the Windows half of the on-demand
// dump recipe: it creates the named auto-reset, initially-nonsignaled event
// and starts the listener loop that turns every SetEvent into a dump
// (trigger "event" — the same bundle the DumpDiagnostics RPC writes).
// Armed early in Startup, right after the logger exists — the same startup
// window the darwin/linux SIGUSR1 loop covers: a hang in a later phase is
// exactly when the goroutine dump matters, and the backend writer tolerates
// an unpublished seed. Released by Shutdown through
// stopDiagnosticsSignalHandler. A CreateEvent failure is fail-soft: the RPC
// stays the only writer, and the Warn names the loss.
func (a *App) installDiagnosticsSignalHandler() {
	namePtr, err := windows.UTF16PtrFromString(diagnosticsEventName)
	if err == nil {
		var event windows.Handle
		event, err = windows.CreateEvent(nil, 0, 0, namePtr)
		if err == nil {
			trigger := backend.DiagnosticsTriggerEvent
			a.setDiagnosticsSignalStop(startDiagnosticsEventHandler(event,
				func() (backend.DiagnosticsDump, error) { return a.dumpDiagnosticsOnTrigger(trigger) },
				a.log,
			))
			return
		}
	}
	a.log().Warn("diagnostics event: handler not armed; the DumpDiagnostics RPC stays the only writer",
		"event", diagnosticsEventName, "error", err)
}

// startDiagnosticsEventHandler relays a SetEvent on the named event to dump
// until the returned stop function runs — the Windows twin of
// startDiagnosticsSignalHandler, with the event handle standing in for the
// signal channel. A request arriving while a dump is in flight is coalesced
// (the auto-reset event parks exactly one wake-up: the next dump runs once
// the current one returns). A failed dump logs at Warn and never stops the
// loop. log is an accessor read at each record so a later logger re-init is
// observed. The stop is idempotent and joins the loop goroutine before
// returning, so no handler outlives the App it was armed on.
func startDiagnosticsEventHandler(event windows.Handle, dump func() (backend.DiagnosticsDump, error), log func() *slog.Logger) (stop func()) {
	var stopping atomic.Bool
	done := make(chan struct{})
	go func() {
		defer close(done)
		for {
			// The wait can only return on the event itself (INFINITE rules
			// out WAIT_TIMEOUT) or on error, so the event code carries no
			// information and the error is the whole branch.
			if _, err := windows.WaitForSingleObject(event, windows.INFINITE); err != nil {
				// The handle stays valid for the handler's whole life (the
				// stop closes it only after joining), so a wait failure is a
				// broken channel rather than a transient: log loudly and
				// retire the loop — the RPC remains the writer.
				log().Error("diagnostics event: wait failed; listener retiring",
					"event", diagnosticsEventName, "error", err)
				return
			}
			// The stop's own SetEvent lands here too: the flag turns that
			// wake into a return instead of a dump.
			if stopping.Load() {
				return
			}
			res, err := dump()
			if err != nil {
				log().Warn("diagnostics event: bundle not written",
					"event", diagnosticsEventName, "error", err)
				continue
			}
			log().Info("diagnostics bundle written on event",
				"event", diagnosticsEventName, "path", res.Path, "bytes", res.Bytes, "dump_truncated", res.Truncated)
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			// The flag must be set BEFORE the wake-up SetEvent, so the
			// listener's next wake (whether parked in the wait now or
			// finishing one in-flight dump — that dump still runs, bounded,
			// like the unix loop's parked signal) sees the stop instead of
			// dumping again; the join returns once the loop has exited.
			stopping.Store(true)
			_ = windows.SetEvent(event)
			<-done
			_ = windows.CloseHandle(event)
		})
	}
}

// requestDiagnosticsDump is the CLI side of the Windows recipe (the
// RequestDiagnosticsDump dispatch): re-attach to the launching terminal's
// console, signal the live instance's named event, and return. The instance
// writes the bundle asynchronously — the request's outcome is all the CLI
// can report; the bundle's path appears only in the instance's UI/log.
func requestDiagnosticsDump() error {
	attachConsoleForCLI()
	namePtr, err := windows.UTF16PtrFromString(diagnosticsEventName)
	if err != nil {
		return fmt.Errorf("diagnostics event name: %w", err)
	}
	// EVENT_MODIFY_STATE only: the CLI signals, it never waits on the event.
	event, err := windows.OpenEvent(windows.EVENT_MODIFY_STATE, false, namePtr)
	if err != nil {
		return fmt.Errorf("no live c0wrk instance found (the %s event does not exist): "+
			"start the app, then rerun --dump-diagnostics", diagnosticsEventName)
	}
	if err := windows.SetEvent(event); err != nil {
		_ = windows.CloseHandle(event)
		return fmt.Errorf("signal the live c0wrk instance: %w", err)
	}
	if err := windows.CloseHandle(event); err != nil {
		return fmt.Errorf("release the event handle: %w", err)
	}
	return nil
}

// attachConsoleForCLI re-attaches the process to the terminal that launched
// it and rewires os.Stdout/os.Stderr onto the fresh handles, so main.go's
// success and failure messages reach the operator: the release binary is
// GUI-subsystem (wails build adds -H windowsgui), and a GUI-subsystem child
// launched from a terminal owns no usable std handles until AttachConsole.
// Best-effort and silent by design: an attach failure means there is no
// console to reach (a GUI launch, an already-attached process — including
// every `go test` run) and the current handles stay untouched.
func attachConsoleForCLI() {
	// x/sys/windows does not wrap AttachConsole; kernel32!AttachConsole with
	// ATTACH_PARENT_PROCESS ((DWORD)-1) is the whole contract.
	attach := windows.NewLazySystemDLL("kernel32.dll").NewProc("AttachConsole")
	if err := attach.Find(); err != nil {
		return
	}
	if r, _, _ := attach.Call(uintptr(0xFFFFFFFF)); r == 0 {
		return // no parent console, or the process already owns one
	}
	// A fresh console hands out fresh std handles; the os.File values the
	// runtime captured at init still point at the old (invalid) ones, so the
	// rewire is what actually makes the writes visible.
	if h, err := windows.GetStdHandle(windows.STD_OUTPUT_HANDLE); err == nil && h != 0 {
		os.Stdout = os.NewFile(uintptr(h), "stdout")
	}
	if h, err := windows.GetStdHandle(windows.STD_ERROR_HANDLE); err == nil && h != 0 {
		os.Stderr = os.NewFile(uintptr(h), "stderr")
	}
}
