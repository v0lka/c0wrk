package main

import (
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime/debug"
	"time"

	"github.com/wailsapp/wails/v2"
	wailslogger "github.com/wailsapp/wails/v2/pkg/logger"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
	"github.com/wailsapp/wails/v2/pkg/options/mac"

	"github.com/v0lka/c0wrk/backend"
	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/crashlog"
	"github.com/v0lka/c0wrk/core/cli"
	"github.com/v0lka/c0wrk/core/instancelock"
	"github.com/v0lka/c0wrk/core/shutdown"
	"github.com/v0lka/c0wrk/core/updater"
	"github.com/v0lka/c0wrk/core/webviewgpu"
	"github.com/v0lka/c0wrk/desktop"
)

//go:embed all:frontend/dist
var assets embed.FS

// activeCapture holds the process-wide crash capture installed by mainImpl.
// Package-level because main() must reach it after mainImpl returns to log
// the exit code; nil-tolerant methods make the zero state safe.
var activeCapture *crashlog.Capture

func main() {
	code := mainImpl()
	activeCapture.LogExit(code)
	os.Exit(code)
}

// gpuRelaunchHandoverBudget resolves the relaunched child's handover budget
// from the CONFIGURED shutdown deadline — the same config.yaml the quitting
// instance read — so the child waits exactly as long as the predecessor is
// legitimately allowed to tear down (plus margin). Best-effort and
// read-only: a missing or unreadable file falls back to the built-in
// default.
func gpuRelaunchHandoverBudget(agentDir string) time.Duration {
	budget := backend.GpuRelaunchHandoverBudget(shutdown.EffectiveShutdownDeadline(0))
	cfg, err := config.Load(config.ConfigPath(agentDir))
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			slog.Warn("GPU-fallback relaunch: config unreadable; handover budget sized from the default shutdown deadline", "error", err)
		}
		return budget
	}
	return backend.GpuRelaunchHandoverBudget(shutdown.EffectiveShutdownDeadline(cfg.Shutdown.HardDeadline))
}

func mainImpl() int {
	// The command line is parsed exactly once, here, before anything else in
	// the process runs. The ordering is load-bearing — see
	// specs/domains/cli.md (startup ordering): diagnostics must reach the
	// real stdout/stderr, a diagnostic exit must not touch app state, and
	// the self-update re-exec path must not start the Wails lifecycle.
	req, parseErr := cli.Parse(os.Args[1:])
	if parseErr != nil {
		fmt.Fprintf(os.Stderr, "c0wrk: %v\n", parseErr)
		cli.PrintHelp(os.Stderr)
		return 2
	}
	switch req.Action {
	case cli.ActionHelp:
		cli.PrintHelp(os.Stdout)
		return 0
	case cli.ActionVersion:
		cli.PrintVersion(os.Stdout)
		return 0
	case cli.ActionSelfUpdate:
		// The staging updater captures its diagnostics itself: on macOS it is
		// launched through LaunchServices, which cannot inherit descriptors
		// from the quitting app, so the updater redirects its own stdio to
		// the staging log before anything runs. Append: on Linux/Windows the
		// launcher also passes the same path, and both writers coexist
		// harmlessly.
		if logFile, logErr := os.OpenFile(filepath.Join(req.SelfUpdate.Stage, "updater-output.log"),
			os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644); logErr == nil {
			os.Stdout = logFile
			os.Stderr = logFile
		}
		// An explicit logger, not slog.Default(): the default logger is
		// created lazily and cached, and any earlier touch (a package init)
		// would have bound it to the original stderr — this way the handler
		// is guaranteed to hold the redirected file.
		updLog := slog.New(slog.NewTextHandler(os.Stderr, nil))
		if applyErr := updater.ApplySelfUpdate(*req.SelfUpdate, updLog); applyErr != nil {
			fmt.Fprintf(os.Stderr, "c0wrk self-update failed: %v\n", applyErr)
			return 1
		}
		return 0
	case cli.ActionDumpDiagnostics:
		// Same ordering discipline as the diagnostic exits above, and for the
		// same reason (specs/domains/cli.md): the dispatch talks to the
		// ALREADY-RUNNING instance, so it must precede the GPU-relaunch
		// handover wait and the single-instance gate — this process is never
		// a competing app instance — and its messages must reach the REAL
		// stdout/stderr, not crash capture's redirected fds. On Windows the
		// request rides the named event (desktop.RequestDiagnosticsDump);
		// the other hosts answer with the SIGUSR1 recipe. The dump itself is
		// written asynchronously by the instance, so the CLI reports the
		// request's outcome, never the bundle's path.
		if err := desktop.RequestDiagnosticsDump(); err != nil {
			fmt.Fprintf(os.Stderr, "c0wrk: %v\n", err)
			return 1
		}
		_, _ = fmt.Fprintf(os.Stdout, "c0wrk: diagnostics dump requested; the running instance is writing the bundle under ~/.c0wrk/diagnostics/\n")
		return 0
	}

	// Normal startup: reap orphaned updater artifacts left by a previous
	// update (notably Windows, where a running updater .exe cannot
	// self-delete). MUST happen only after the single-instance gate below
	// and only in the owning instance: the sweep RemoveAll's every
	// c0wrk-update-* / c0wrk-extract-* staging in os.TempDir() older than
	// the 24 h bound (updater.cleanupStaleMaxAge), so fresh staging of an
	// in-flight self-update is never touched, and a transient second launch
	// can never race a mid-flight relaunch's use of its staging (review
	// finding #37).

	// Top-level panic recovery captures any unrecovered panic in the main
	// goroutine (e.g. a nil dereference in a goroutine without its own
	// recover), logging the stack before the process exits.
	defer func() {
		if r := recover(); r != nil {
			slog.Error("unrecovered panic in main goroutine",
				"panic", r,
				"stack", string(debug.Stack()),
			)
			panic(r) // re-panic to preserve default crash behavior after logging
		}
	}()

	agentDir := config.AgentDir()
	logDir := config.LogsDir(agentDir)

	// GPU-fallback relaunch ordering (issue #34): the relaunched child waits
	// for the quitting instance's advisory lock before starting up —
	// specs/domains/webview-gpu-policy.md (the relaunch handover): the
	// budget is sized from the configured shutdown deadline, and expiry is
	// TERMINAL (starting anyway would relay this launch to the
	// still-quitting instance and lose the replacement window).
	if os.Getenv(backend.GpuRelaunchWaitEnvVar) == "1" {
		_ = os.Unsetenv(backend.GpuRelaunchWaitEnvVar)
		if err := backend.WaitForGpuRelaunchHandover(config.SingleInstanceLockPath(agentDir), gpuRelaunchHandoverBudget(agentDir), slog.Default()); err != nil {
			slog.Error("GPU-fallback relaunch: not starting after the failed handover "+
				"(the fallback is persisted; the next manual start applies it)", "error", err)
			return 1
		}
	}

	// Single-instance gate (issue #98): take the app-level lock BEFORE any
	// shared state is touched — specs/decisions/075-single-instance-lock.md
	// (D3): a second process stays read-only toward ~/.c0wrk and skips crash
	// capture entirely (marker churn would poison the running instance's
	// forensics); setup failures fail open to "first instance"; enforcement
	// itself is the Wails option below.
	instanceLock, firstInstance, lockErr := instancelock.AcquireSingleInstanceLock(config.SingleInstanceLockPath(agentDir))
	if lockErr != nil {
		slog.Warn("single-instance lock file unavailable; crash-capture forensics ungated for this run",
			"error", lockErr)
	}
	// Held for the process lifetime: closing it would release the lock, so
	// the defer both pins it and releases it on the one clean-return path.
	// The second instance never returns from wails.Run (it exits inside the
	// relay), where the OS drops the lock anyway.
	defer func() { _ = instanceLock.Close() }()

	// Reap only now that the app-level lock is held, and only in the first
	// instance — the exact gate the crash capture below uses (see above).
	if firstInstance {
		updater.CleanupStaleUpdaters(slog.Default())
	}

	// Arm crash capture before anything else can fail
	// (specs/domains/crash-logging.md): fd 1/2 are redirected into
	// <logDir>/stderr.log; C0WRK_DISABLE_CRASH_CAPTURE=1 opts out; a second
	// instance skips installation entirely (ADR-075).
	//
	// The outcome also decides the webview GPU resolution — the DMABUF
	// watchdog reads ONLY the captured stderr, so an unobserved run pins
	// fresh-auto to never (specs/domains/webview-gpu-policy.md, review
	// finding #155.2).
	var stderrObserved bool
	if os.Getenv("C0WRK_DISABLE_CRASH_CAPTURE") != "1" && firstInstance {
		capture, err := crashlog.Install(logDir)
		if err != nil {
			slog.Warn("crash capture unavailable; panics may leave no trace and the webview GPU watchdog cannot observe this run", "error", err)
		} else {
			activeCapture = capture
			stderrObserved = true
		}
	}

	wlog, wlogErr := desktop.NewWailsLogger(logDir)
	if wlogErr != nil {
		slog.Warn("failed to create wails log file, Wails errors may be lost", "error", wlogErr)
	}
	// Wails substitutes its default logger only when options.Logger is a nil
	// INTERFACE. wlog is a concrete *wailsLogAdapter, so a plain
	// `Logger: wlog` would store a typed nil inside a non-nil interface,
	// defeat the guard, and panic on the first Wails log call. Convert the
	// failure to a genuine nil interface so Wails' default logger takes over.
	var wailsLogger wailslogger.Logger
	if wlog != nil {
		wailsLogger = wlog
	}

	app := desktop.NewApp()
	app.SetWailsLogger(wlog)
	// Record the stderr-observation outcome BEFORE the startup phases read it:
	// the FrontendAPI init derives the Settings RPC's running-policy snapshot
	// from the same fact the wails.Run options below consume.
	app.SetWebviewGpuStderrObserved(stderrObserved)
	// Next-start post-mortem: a previous fresh-auto run that GDK killed on a
	// fatal Wayland protocol error never reached the watchdog's DomReady
	// scan; persist the fallback now, before the policy below is resolved.
	backend.ApplyWebviewGpuCrashFallback(agentDir, logDir, stderrObserved, slog.Default())
	// NVIDIA Wayland explicit sync breaks GTK3's mixed GL/shm surface under
	// the accelerated policy (fatal protocol error before DomReady); must be
	// set before wails.Run initializes GTK/EGL.
	webviewgpu.ApplyNvidiaExplicitSyncWorkaround(slog.Default())
	// Arm the Linux DMABUF-failure watchdog (issue #34) after crash capture —
	// the stderr offset snapshot needs the redirected fds — and before
	// wails.Run, whose webview must not render first. Nil off Linux and
	// whenever detection does not apply.
	app.SetWebviewGpuWatchdog(desktop.NewWebviewGpuWatchdogHost(backend.NewWebviewGpuWatchdog(agentDir, logDir, stderrObserved, slog.Default())))

	// Hand the web-access sidecar (ADR-101) the same SPA tree the Wails
	// asset server serves, resolved once here where the embed lives.
	// Best-effort: a missing tree only degrades the sidecar to API+WS; it
	// must never block the desktop app.
	if dist, subErr := fs.Sub(assets, "frontend/dist"); subErr == nil {
		app.SetWebAccessStaticFS(dist)
	} else {
		slog.Warn("web access: embedded frontend tree unavailable; sidecar will serve API/WS only", "error", subErr)
	}

	// Build the platform tray controller BEFORE wails.Run, on this (main,
	// locked) OS thread — the library backend's only creation window; the
	// darwin backend merely probes the host here and creates its status
	// item at Mount, on the AppKit main thread. The tray starts hidden and
	// Startup's initTrayRuntime mounts it when the minimize_to_tray flag
	// is on. A missing tray host degrades to a Warn, never a boot failure
	// (desktop/tray.go, InitTrayHost).
	app.InitTrayHost()

	// Restore the persisted window size (written on resize/shutdown) so the
	// app reopens at the size the user left it; first run returns the
	// built-in 1400x900 default. The maximized flag is re-applied in Startup
	// once the Wails context exists.
	windowBounds := backend.LoadWindowBounds(agentDir)

	runErr := wails.Run(&options.App{
		Title:            "c0wrk",
		Width:            windowBounds.Width,
		Height:           windowBounds.Height,
		MinWidth:         1024,
		MinHeight:        600,
		BackgroundColour: options.NewRGB(40, 44, 52),
		// The window is deliberately NOT created hidden: Wails queues the
		// StartHidden hide on the platform UI loop *after* the webview starts
		// loading, while OnStartup already runs concurrently — a fast backend
		// start's WindowShow queues ahead of the hide, the hide executes
		// last, and the window stays withdrawn for the life of the process.
		// Starting visible removes the race.
		AssetServer: &assetserver.Options{
			Assets: assets,
			// Strict CSP on every asset response (production builds only —
			// the dev variant in desktop/csp_dev.go is a no-op so it never
			// breaks the Vite/HMR pipeline). Defense in depth for injected
			// theme CSS: even a future sanitizer bypass cannot fetch anything.
			// Path-aware since ADR-154: /c0wrk-artifact/ responses carry the
			// artifact route's own no-egress policy.
			Middleware: desktop.CSPMiddleware(),
			// The artifact route (ADR-154): a GET that misses the static
			// tree falls through to this handler — /c0wrk-artifact/<task_id>
			// deterministically composes OUR wrapper head (charset, CSP meta,
			// theme variables, zoom bootstrap, postMessage bridge) plus the
			// task's lint-verified presentation fragment, verbatim.
			// The FrontendAPI pointer is captured safely here: NewApp seeds
			// it once and Startup initializes it in place (desktop/app.go).
			Handler: desktop.ArtifactRoute(
				backend.AnswerArtifactFragmentLookup(app.FrontendAPI),
				config.ThemesDir(agentDir),
				slog.Default(),
			),
		},
		// Native file-drop emits dropped files' absolute paths to the frontend
		// (files:dropped, wired in Startup). DisableWebViewDrop prevents the
		// webview from navigating to/opening the dropped file — paths ride
		// only the Go event, never a navigation target.
		DragAndDrop: &options.DragAndDrop{
			EnableFileDrop:     true,
			DisableWebViewDrop: true,
		},
		// Linux-only webview GPU policy; resolution order and the auto
		// demotion rules: specs/domains/webview-gpu-policy.md. Env override
		// → persisted Settings choice (webview_state.json) → auto
		// (on-demand; never-fallback when the watchdog persisted one or this
		// run's stderr is unobservable). Nil on macOS.
		Linux: desktop.WebviewGpuPolicyOptions(agentDir, stderrObserved, slog.Default()),
		// Windows: the same resolution formula collapsed onto WebView2's
		// binary GPU switch (never → WebviewGpuIsDisabled — the operator
		// lever for WebView2 GPU-rendering failures). The Linux-only layers
		// (env override, fresh-auto demotion) are inert there. Nil on
		// macOS/Linux. See specs/domains/webview-gpu-policy.md.
		Windows: desktop.WebviewGpuWindowsOptions(agentDir, stderrObserved, slog.Default()),
		// macOS: a NON-NIL Mac block is load-bearing, not decoration. Wails
		// v2's darwin window.go derives `zoomable` from Mac.DisableZoom only
		// inside `if Mac != nil`; a nil Mac leaves it at its zero value and
		// WailsContext.m then explicitly disables NSWindowZoomButton — the
		// green traffic-light button greys out, so native fullscreen is
		// reachable only through Window → Full Screen and leaving it needs
		// the menu or Mission Control (wails#5519). An empty block changes
		// nothing else: every other Mac setting keeps its zero-value default.
		Mac: &mac.Options{},
		// macOS-only + Linux/Windows application menu (desktop/appmenu*.go):
		// replaces the Wails default App-menu role so "About c0wrk" emits
		// app:open_settings to the frontend instead of Wails' hardcoded
		// NSAlert popup (which mac.Options.About used to feed — that data
		// is gone). Linux/Windows build the same frame minus the
		// AppKit-only items, gated by desktop.menu_bar (Windows on by
		// default, Linux off by default); nil leaves options.Menu unset —
		// on those platforms Wails builds NO default menu, so nil means
		// no menu bar. See specs/domains/appmenu.md.
		Menu: desktop.ApplicationMenu(app),
		// Single instance (issue #98, ADR-075): a LaunchServices-triggered
		// second open must relay to THIS instance and exit, never boot a
		// full second app over the same SQLite DB and watchers. The relay
		// focuses the existing window; the notification's session routing is
		// not recoverable on this path.
		SingleInstanceLock: desktop.SingleInstanceOptions(app),
		OnStartup:          app.Startup,
		OnDomReady:         app.DomReady,
		OnShutdown:         app.Shutdown,
		// Close guard: every quit path funnels through this hook; with live
		// session work it intercepts the quit (app:exit_requested → frontend
		// confirmation modal; ConfirmExit re-issues with a bypass flag).
		// See desktop/exit_guard.go.
		OnBeforeClose: app.ShouldPreventClose,
		Bind: []any{
			app,
		},
		Debug: options.Debug{
			OpenInspectorOnStartup: os.Getenv("C0WRK_DEBUG") != "",
		},
		Logger:   wailsLogger,
		LogLevel: 2, // TRACE to capture all Wails messages
	})
	if runErr != nil {
		slog.Error("failed to start Wails application", "error", runErr)
	}
	if wlog != nil {
		_ = wlog.Close()
	}
	// Clean-exit point for the liveness marker: reached on every normal
	// return (graceful quit, wails.Run error). A panic escaping mainImpl
	// skips this — deliberately, so the next start reports the crash.
	activeCapture.RemoveMarker()
	if runErr != nil {
		return 1
	}
	return 0
}
