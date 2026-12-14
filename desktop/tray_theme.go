package desktop

// Linux tray-theme following: the XDG desktop portal's color-scheme
// preference drives the tray icon's ink variant, live. Strategy, delivery
// ordering and the teardown contract are specified in
// specs/domains/tray.md, "Icons and the status fill" (Linux bullet).

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

// The XDG settings portal's coordinates on the session bus, and the
// org.freedesktop.appearance color-scheme key (value semantics: the spec
// above).
const (
	portalBusName        = "org.freedesktop.portal.Desktop"
	portalObjectPath     = dbus.ObjectPath("/org/freedesktop/portal/desktop")
	portalSettingsIface  = "org.freedesktop.portal.Settings"
	portalAppearanceNS   = "org.freedesktop.appearance"
	portalColorSchemeKey = "color-scheme"
	portalReadOne        = portalSettingsIface + ".ReadOne"
	portalRead           = portalSettingsIface + ".Read"
	portalSettingChanged = portalSettingsIface + ".SettingChanged"
)

// dbusErrUnknownMethod is the bus reply for a method the object does not
// export — the signature of a portal predating ReadOne (interface
// version 2, xdg-desktop-portal 1.17.1: the pre-2023 LTS population).
const dbusErrUnknownMethod = "org.freedesktop.DBus.Error.UnknownMethod"

// trayPortalReadTimeout bounds every portal read — the spec's
// wedged-portal guard (the initial read runs inside Mount's transition).
const trayPortalReadTimeout = 5 * time.Second

// trayDialSessionBus is the tray watcher's dial seam (the trayPlatform
// pattern) so the missing-bus fail-soft path is testable on every host;
// tray-scoped because the linux-only notifications seam of the same idea
// must not share the name (one build context, one declaration).
var trayDialSessionBus = dbus.ConnectSessionBus

// trayVariantForColorScheme maps the portal preference to the glyph
// variant; the mapping itself is specified in specs/domains/tray.md,
// "Icons and the status fill".
func trayVariantForColorScheme(scheme uint32) trayIconVariant {
	if scheme == 2 {
		return trayVariantDark
	}
	return trayVariantLight
}

// themeWatch owns a watcher lifecycle behind idempotent Start/Stop
// (started at Mount, stopped at Unmount/Destroy; the start function is a
// field so tests inject a fake). mu serializes Start against Stop: Start
// holds it across the whole start — which waits out the initial read —
// and callers serialize Start/Stop externally (the manager's
// transitionMu), so a Start cannot escape a concurrent Stop's join.
type themeWatch struct {
	startFn func(onScheme func(scheme uint32)) (stop func(), ok bool)

	mu   sync.Mutex
	stop func()
}

// Start begins watching; a no-op when already running or unwired, and a
// no-start when the host cannot be watched (ok=false — a later Start
// retries).
func (w *themeWatch) Start(onScheme func(scheme uint32)) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.stop != nil || w.startFn == nil {
		return
	}
	stop, ok := w.startFn(onScheme)
	if !ok {
		return
	}
	w.stop = stop
}

// Stop tears the watcher down; idempotent. The production stop joins the
// delivery goroutine, so once it returns no onScheme callback is running
// or can start (the guarantee Unmount/Destroy rely on; see the spec).
func (w *themeWatch) Stop() {
	w.mu.Lock()
	stop := w.stop
	w.stop = nil
	w.mu.Unlock()
	if stop != nil {
		stop()
	}
}

// linuxThemeWatcher is the watcher's runtime: every delivery — the
// initial read and each signal-triggered refresh — runs on its single
// goroutine, in order, applying the preference as read NOW (the spec's
// ordering contract). ready/finished are its two completion edges.
type linuxThemeWatcher struct {
	log        *slog.Logger
	readScheme func(ctx context.Context) (uint32, error) // test seam; production reads the portal
	signals    <-chan *dbus.Signal
	onScheme   func(scheme uint32)
	// ready closes once the initial pass applied (or failed soft);
	// finished closes once run returned. The stop joins on finished.
	ready    chan struct{}
	finished chan struct{}
}

// run serves the post-subscription initial read (the spec's probe-to-
// match-coverage rationale), then the signals until the channel closes.
func (w *linuxThemeWatcher) run(ctx context.Context) {
	defer close(w.finished)
	w.refresh(ctx)
	close(w.ready)
	for sig := range w.signals {
		if isAppearanceColorSchemeSignal(sig) {
			w.refresh(ctx)
		}
	}
}

// refresh reads and applies; only run calls it, sequentially, so a
// signal queued before a newer read can never regress the variant.
func (w *linuxThemeWatcher) refresh(ctx context.Context) {
	scheme, err := w.readScheme(ctx)
	if err != nil {
		if ctx.Err() == nil {
			w.log.Debug("reading the portal color-scheme failed; keeping the current variant", "error", err)
		}
		return
	}
	w.onScheme(scheme)
}

// isAppearanceColorSchemeSignal matches the appearance color-scheme
// signal; the payload is never trusted (refresh re-reads).
func isAppearanceColorSchemeSignal(sig *dbus.Signal) bool {
	if sig.Name != portalSettingChanged || len(sig.Body) < 2 {
		return false
	}
	ns, _ := sig.Body[0].(string)
	key, _ := sig.Body[1].(string)
	return ns == portalAppearanceNS && key == portalColorSchemeKey
}

// startLinuxThemeWatcher connects the settings portal and watches the
// color-scheme preference: onScheme receives the initial value and every
// live change, sequenced per the spec (single delivery goroutine,
// fail-soft without a portal). The returned stop cancels the lifecycle,
// closes the connection and JOINS the delivery goroutine.
func startLinuxThemeWatcher(log *slog.Logger, onScheme func(scheme uint32)) (stop func(), ok bool) {
	conn, err := trayDialSessionBus()
	if err != nil {
		log.Debug("session bus unavailable; the tray icon keeps the default variant", "error", err)
		return nil, false
	}
	ctx, cancel := context.WithCancel(context.Background())
	obj := conn.Object(portalBusName, portalObjectPath)
	// The liveness probe, bounded: a portal that cannot serve a read
	// cannot be watched either, so the whole attempt fails soft.
	if _, err := readPortalScheme(ctx, obj); err != nil {
		cancel()
		_ = conn.Close()
		log.Debug("settings portal unavailable; the tray icon keeps the default variant", "error", err)
		return nil, false
	}
	if err := conn.AddMatchSignal(
		dbus.WithMatchObjectPath(portalObjectPath),
		dbus.WithMatchInterface(portalSettingsIface),
		// arg0/arg1 narrow the subscription to the appearance
		// color-scheme alone.
		dbus.WithMatchOption("arg0", portalAppearanceNS),
		dbus.WithMatchOption("arg1", portalColorSchemeKey),
	); err != nil {
		cancel()
		_ = conn.Close()
		log.Debug("subscribing to portal settings changes failed; the tray icon keeps the current variant", "error", err)
		return nil, false
	}
	signals := make(chan *dbus.Signal, 4)
	conn.Signal(signals)
	w := &linuxThemeWatcher{
		log:        log,
		readScheme: func(ctx context.Context) (uint32, error) { return readPortalScheme(ctx, obj) },
		signals:    signals,
		onScheme:   onScheme,
		ready:      make(chan struct{}),
		finished:   make(chan struct{}),
	}
	go w.run(ctx)
	// The initial pass completes before the watcher is reported up (the
	// spec's first-frame guarantee).
	<-w.ready
	var stopOnce sync.Once
	return func() {
		stopOnce.Do(func() {
			cancel()         // aborts an in-flight read
			_ = conn.Close() // terminates the signal channel
			<-w.finished     // join: the last delivery completed
		})
	}, true
}

// readPortalScheme reads the color-scheme preference once under the read
// budget; ctx carries the watcher's lifecycle, so stop aborts a mid-read.
// ReadOne exists only since portal interface version 2 — on older portals
// the read falls back to the deprecated Read (see the spec's Linux
// bullet).
func readPortalScheme(ctx context.Context, obj dbus.BusObject) (uint32, error) {
	ctx, cancel := context.WithTimeout(ctx, trayPortalReadTimeout)
	defer cancel()
	var scheme uint32
	if err := obj.CallWithContext(ctx, portalReadOne, 0, portalAppearanceNS, portalColorSchemeKey).Store(&scheme); err != nil {
		if !isUnknownMethod(err) {
			return 0, err
		}
		return readPortalSchemeLegacy(ctx, obj)
	}
	return scheme, nil
}

// readPortalSchemeLegacy reads the preference through the deprecated
// Read, whose reply wraps the value in an extra variant layer (Read's
// documented quirk; a single layer is tolerated too).
func readPortalSchemeLegacy(ctx context.Context, obj dbus.BusObject) (uint32, error) {
	var wrapped dbus.Variant
	if err := obj.CallWithContext(ctx, portalRead, 0, portalAppearanceNS, portalColorSchemeKey).Store(&wrapped); err != nil {
		return 0, err
	}
	for range 3 {
		switch v := wrapped.Value().(type) {
		case uint32:
			return v, nil
		case dbus.Variant:
			wrapped = v
		default:
			return 0, fmt.Errorf("portal color-scheme reply carried %T, want uint32", wrapped.Value())
		}
	}
	return 0, errors.New("portal color-scheme reply nesting exceeds three variant layers")
}

// isUnknownMethod reports whether a call error is the bus's
// unknown-method reply (a missing ReadOne).
func isUnknownMethod(err error) bool {
	var dbusErr dbus.Error
	return errors.As(err, &dbusErr) && dbusErr.Name == dbusErrUnknownMethod
}
