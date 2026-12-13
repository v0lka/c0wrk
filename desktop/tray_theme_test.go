package desktop

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	"github.com/godbus/dbus/v5"
	"github.com/gogpu/systray"
)

// TestTrayVariantForColorScheme pins the color-scheme → variant mapping
// (specs/domains/tray.md, "Icons and the status fill").
func TestTrayVariantForColorScheme(t *testing.T) {
	for _, tc := range []struct {
		scheme uint32
		want   trayIconVariant
		why    string
	}{
		{0, trayVariantLight, "no preference — the dark-panel default"},
		{1, trayVariantLight, "prefer-dark — a dark tray surface"},
		{2, trayVariantDark, "prefer-light — a light tray surface"},
		{42, trayVariantLight, "unrecognized — fail-soft to the default"},
	} {
		if got := trayVariantForColorScheme(tc.scheme); got != tc.want {
			t.Errorf("trayVariantForColorScheme(%d) = %d, want %d (%s)",
				tc.scheme, int(got), int(tc.want), tc.why)
		}
	}
}

// TestTrayVariantForAppearance pins the appearance→ink mapping both ways —
// the shared source both darwin legs read through (the native pushIcon and
// the gogpu branch), so an inversion fails here instead of shipping
// invisible ink (black on a dark bar).
func TestTrayVariantForAppearance(t *testing.T) {
	for _, tc := range []struct {
		dark bool
		want trayIconVariant
		why  string
	}{
		{false, trayVariantDark, "a light bar takes the dark ink"},
		{true, trayVariantLight, "a dark bar takes the light ink"},
	} {
		if got := trayVariantForAppearance(tc.dark); got != tc.want {
			t.Errorf("trayVariantForAppearance(%v) = %d, want %d (%s)",
				tc.dark, int(got), int(tc.want), tc.why)
		}
	}
}

// fakeThemeStart is a test double for themeWatch.startFn: it records the
// onScheme callback, optionally delivers an initial scheme, and reports
// its stop calls.
type fakeThemeStart struct {
	mu       sync.Mutex
	onScheme func(scheme uint32)
	stops    int
	starts   int
	// initial, ok are the values the fake Start reports (ok=false models
	// a host with no portal).
	initial uint32
	ok      bool
}

func (f *fakeThemeStart) start(onScheme func(scheme uint32)) (stop func(), ok bool) {
	f.mu.Lock()
	f.starts++
	f.onScheme = onScheme
	f.mu.Unlock()
	if !f.ok {
		return nil, false
	}
	onScheme(f.initial)
	var once sync.Once
	return func() {
		once.Do(func() {
			f.mu.Lock()
			f.stops++
			f.mu.Unlock()
		})
	}, true
}

// deliver forwards a live scheme change through the recorded callback.
func (f *fakeThemeStart) deliver(scheme uint32) {
	f.mu.Lock()
	onScheme := f.onScheme
	f.mu.Unlock()
	if onScheme != nil {
		onScheme(scheme)
	}
}

func (f *fakeThemeStart) counts() (starts, stops int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.starts, f.stops
}

// TestThemeWatch_Lifecycle pins the watcher lifecycle contract: Start is
// once-only while running, Stop idempotent, a Start after Stop fresh, a
// no-portal start retryable, the zero value inert.
func TestThemeWatch_Lifecycle(t *testing.T) {
	t.Run("start once while running", func(t *testing.T) {
		fake := &fakeThemeStart{ok: true, initial: 1}
		w := themeWatch{startFn: fake.start}
		w.Start(func(uint32) {})
		w.Start(func(uint32) {})
		starts, _ := fake.counts()
		if starts != 1 {
			t.Errorf("second Start while running started again: %d starts, want 1", starts)
		}
		w.Stop()
		w.Stop()
		_, stops := fake.counts()
		if stops != 1 {
			t.Errorf("double Stop stopped twice: %d stops, want 1 (idempotent)", stops)
		}
	})

	t.Run("restart after stop", func(t *testing.T) {
		fake := &fakeThemeStart{ok: true, initial: 1}
		w := themeWatch{startFn: fake.start}
		w.Start(func(uint32) {})
		w.Stop()
		w.Start(func(uint32) {})
		starts, stops := fake.counts()
		if starts != 2 || stops != 1 {
			t.Errorf("after Stop+Start: %d starts, %d stops, want 2 starts 1 stop", starts, stops)
		}
		w.Stop()
	})

	t.Run("no portal leaves nothing to stop and allows retry", func(t *testing.T) {
		fake := &fakeThemeStart{ok: false}
		w := themeWatch{startFn: fake.start}
		w.Start(func(uint32) {})
		// Not running: a second Start must retry (a portal that appears
		// later is picked up on the next Mount).
		fake.ok = true
		fake.initial = 2
		w.Start(func(uint32) {})
		starts, _ := fake.counts()
		if starts != 2 {
			t.Errorf("Start after a no-portal start did not retry: %d starts, want 2", starts)
		}
		w.Stop()
	})

	t.Run("initial scheme delivered at start", func(t *testing.T) {
		fake := &fakeThemeStart{ok: true, initial: 2}
		got := make(chan uint32, 1)
		w := themeWatch{startFn: fake.start}
		w.Start(func(s uint32) { got <- s })
		select {
		case s := <-got:
			if s != 2 {
				t.Errorf("initial scheme = %d, want 2", s)
			}
		default:
			t.Fatal("the watcher never delivered its initial scheme")
		}
		w.Stop()
	})

	t.Run("live change delivered through the callback", func(t *testing.T) {
		fake := &fakeThemeStart{ok: true, initial: 0}
		got := make(chan uint32, 4)
		w := themeWatch{startFn: fake.start}
		w.Start(func(s uint32) { got <- s })
		// Drain the initial delivery first so the read below sees the
		// live change, not the start's initial value.
		select {
		case <-got:
		default:
			t.Fatal("the watcher never delivered its initial scheme")
		}
		fake.deliver(2)
		select {
		case s := <-got:
			if s != 2 {
				t.Errorf("live change = %d, want 2", s)
			}
		default:
			t.Fatal("the watcher never delivered the live scheme change")
		}
		w.Stop()
	})

	t.Run("zero value is inert", func(t *testing.T) {
		var w themeWatch
		w.Start(func(uint32) {}) // must not panic (nil startFn)
		w.Stop()                 // must not panic (never started)
	})
}

// TestStartLinuxThemeWatcher_MissingBusFailsSoft: the dial seam is
// injected with a guaranteed failure, so the fail-soft branch (ok=false,
// no stop, no panic) runs deterministically on every host — a real
// Linux workstation would otherwise flip the test into the success path.
func TestStartLinuxThemeWatcher_MissingBusFailsSoft(t *testing.T) {
	prev := trayDialSessionBus
	trayDialSessionBus = func(...dbus.ConnOption) (*dbus.Conn, error) {
		return nil, errors.New("no session bus (test injection)")
	}
	t.Cleanup(func() { trayDialSessionBus = prev })
	stop, ok := startLinuxThemeWatcher(slog.New(slog.DiscardHandler), func(uint32) {})
	if ok {
		t.Fatal("startLinuxThemeWatcher succeeded despite the dial seam failing; fail-soft is broken")
	}
	if stop != nil {
		t.Fatal("startLinuxThemeWatcher returned a stop despite reporting no watcher; the caller would own an unaccounted teardown")
	}
}

// newThemeWatcherForTest builds a watcher around scripted reads: every
// read blocks until the test queues a result, every applied scheme lands
// on applied in delivery order. The unbuffered reads channel keeps the
// assertions deterministic.
func newThemeWatcherForTest(t *testing.T) (w *linuxThemeWatcher, reads, applied chan uint32, signals chan *dbus.Signal) {
	t.Helper()
	reads = make(chan uint32)
	applied = make(chan uint32, 8)
	signals = make(chan *dbus.Signal, 8)
	w = &linuxThemeWatcher{
		log: slog.New(slog.DiscardHandler),
		readScheme: func(context.Context) (uint32, error) {
			return <-reads, nil
		},
		signals:  signals,
		onScheme: func(s uint32) { applied <- s },
		ready:    make(chan struct{}),
		finished: make(chan struct{}),
	}
	return w, reads, applied, signals
}

// TestLinuxThemeWatcher_DeliversFreshReadsInOrder pins the delivery
// contract (specs/domains/tray.md, "Icons and the status fill"): the
// initial pass applies before ready closes, a signal queued before that
// read is served after it and re-reads — the stale payload never
// regresses the applied variant.
func TestLinuxThemeWatcher_DeliversFreshReadsInOrder(t *testing.T) {
	w, reads, applied, signals := newThemeWatcherForTest(t)
	ctx, cancel := context.WithCancel(context.Background())
	// Release the watcher's goroutine before the test returns: cancel
	// alone never ends run's loop (it exits on the signal channel's
	// close), so the cleanup closes the channel and joins on finished —
	// with a hang watchdog, never a bare blocking wait.
	t.Cleanup(func() {
		cancel()
		close(signals)
		select {
		case <-w.finished:
		case <-time.After(2 * time.Second):
			t.Error("the watcher's goroutine never finished after the signal channel closed; the test would leak it")
		}
	})
	stale := &dbus.Signal{
		Name: portalSettingChanged,
		Body: []any{portalAppearanceNS, portalColorSchemeKey, dbus.MakeVariant(uint32(1))},
	}
	signals <- stale // queued before run's initial read
	go w.run(ctx)

	reads <- 2 // the initial read's result
	select {
	case <-w.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("ready never closed after the initial pass; the watcher's start would wedge its caller")
	}
	if s := <-applied; s != 2 {
		t.Fatalf("initial apply = %d, want 2", s)
	}

	// The queued signal's delivery re-reads: the fresh result (2) is
	// applied, the signal's own payload (1) never is.
	reads <- 2
	select {
	case s := <-applied:
		if s != 2 {
			t.Fatalf("the queued signal's delivery applied %d, want 2 — a stale payload regressed the variant", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the queued signal never triggered a delivery")
	}

	// A later live change follows the same rule.
	signals <- stale
	reads <- 2
	select {
	case s := <-applied:
		if s != 2 {
			t.Fatalf("the live signal's delivery applied %d, want 2 — a stale payload regressed the variant", s)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the live signal never triggered a delivery")
	}
	if got := len(applied); got != 0 {
		t.Errorf("the deliveries produced %d extra applies, want none", got)
	}
}

// TestLinuxThemeWatcher_IgnoresNonColorSchemeSignals pins the filter:
// signals other than the appearance color-scheme change trigger no read
// and no apply; closing the channel ends the loop.
func TestLinuxThemeWatcher_IgnoresNonColorSchemeSignals(t *testing.T) {
	var reads atomic.Int32
	applied := make(chan uint32, 8)
	signals := make(chan *dbus.Signal, 8)
	w := &linuxThemeWatcher{
		log: slog.New(slog.DiscardHandler),
		readScheme: func(context.Context) (uint32, error) {
			reads.Add(1)
			return 2, nil
		},
		signals:  signals,
		onScheme: func(s uint32) { applied <- s },
		ready:    make(chan struct{}),
		finished: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.run(ctx)
	<-w.ready

	signals <- &dbus.Signal{Name: portalSettingChanged, Body: []any{"org.some.other.namespace", portalColorSchemeKey, dbus.MakeVariant(uint32(1))}}
	signals <- &dbus.Signal{Name: portalSettingChanged, Body: []any{portalAppearanceNS, "accent-color", dbus.MakeVariant(uint32(1))}}
	signals <- &dbus.Signal{Name: "org.freedesktop.portal.Settings.SomeOtherMember", Body: []any{portalAppearanceNS, portalColorSchemeKey}}
	signals <- &dbus.Signal{Name: portalSettingChanged, Body: []any{}}
	close(signals)
	select {
	case <-w.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("the loop never exited after the signal channel closed")
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("non-matching signals triggered %d reads, want 1 (the initial pass only)", got)
	}
	if got := len(applied); got != 1 {
		t.Errorf("non-matching signals produced %d applies, want 1 (the initial pass only)", got)
	}
}

// TestLinuxThemeWatcher_CancelAbortsInFlightReadAndJoins pins the stop
// contract: a read already in flight (readStarted fired) keeps finished
// open until the stop's two legs — cancel and closing the signal channel
// — settle the goroutine, with no apply from the aborted read. The waits
// carry bounded watchdogs, not sleeps.
func TestLinuxThemeWatcher_CancelAbortsInFlightReadAndJoins(t *testing.T) {
	readStarted := make(chan struct{})
	applied := make(chan uint32, 8)
	signals := make(chan *dbus.Signal, 1)
	w := &linuxThemeWatcher{
		log: slog.New(slog.DiscardHandler),
		readScheme: func(ctx context.Context) (uint32, error) {
			close(readStarted)
			<-ctx.Done() // blocks until the lifecycle is canceled
			return 0, ctx.Err()
		},
		signals:  signals,
		onScheme: func(s uint32) { applied <- s },
		ready:    make(chan struct{}),
		finished: make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go w.run(ctx)
	<-readStarted

	select {
	case <-w.finished:
		t.Fatal("finished closed while a read is in flight; stop's join would return before the last delivery finished")
	default:
	}
	cancel()       // stop's first leg: abort the in-flight read
	close(signals) // stop's second leg: terminate the channel (conn.Close)
	select {
	case <-w.ready:
	case <-time.After(2 * time.Second):
		t.Fatal("ready never closed after the aborted initial read; the watcher's start would wedge its caller")
	}
	select {
	case <-w.finished:
	case <-time.After(2 * time.Second):
		t.Fatal("finished never closed after cancel+close; the stop would hang on an in-flight read")
	}
	select {
	case s := <-applied:
		t.Fatalf("an aborted read still applied %d", s)
	default:
	}
}

// fakePortalObject is a scripted dbus.BusObject for readPortalScheme
// tests: each method maps to a reply (a completed Call), every call is
// recorded. The other members panic — the read path only uses
// CallWithContext.
type fakePortalObject struct {
	mu      sync.Mutex
	calls   []string
	replies map[string]*dbus.Call
}

func (f *fakePortalObject) CallWithContext(_ context.Context, method string, _ dbus.Flags, _ ...any) *dbus.Call {
	f.mu.Lock()
	f.calls = append(f.calls, method)
	reply, ok := f.replies[method]
	f.mu.Unlock()
	if !ok {
		return &dbus.Call{Err: dbus.Error{Name: dbusErrUnknownMethod}}
	}
	return reply
}

func (f *fakePortalObject) called(method string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.calls {
		if m == method {
			return true
		}
	}
	return false
}

func (f *fakePortalObject) Call(method string, flags dbus.Flags, args ...any) *dbus.Call {
	return f.CallWithContext(context.Background(), method, flags, args...)
}

func (f *fakePortalObject) Go(method string, flags dbus.Flags, ch chan *dbus.Call, args ...any) *dbus.Call {
	panic("fakePortalObject: Go is not part of the read path")
}

func (f *fakePortalObject) GoWithContext(ctx context.Context, method string, flags dbus.Flags, ch chan *dbus.Call, args ...any) *dbus.Call {
	panic("fakePortalObject: GoWithContext is not part of the read path")
}

func (f *fakePortalObject) AddMatchSignal(iface, member string, options ...dbus.MatchOption) *dbus.Call {
	panic("fakePortalObject: AddMatchSignal is not part of the read path")
}

func (f *fakePortalObject) RemoveMatchSignal(iface, member string, options ...dbus.MatchOption) *dbus.Call {
	panic("fakePortalObject: RemoveMatchSignal is not part of the read path")
}

func (f *fakePortalObject) GetProperty(p string) (dbus.Variant, error) {
	panic("fakePortalObject: GetProperty is not part of the read path")
}

func (f *fakePortalObject) StoreProperty(p string, value any) error {
	panic("fakePortalObject: StoreProperty is not part of the read path")
}

func (f *fakePortalObject) SetProperty(p string, v any) error {
	panic("fakePortalObject: SetProperty is not part of the read path")
}

func (f *fakePortalObject) Destination() string   { return portalBusName }
func (f *fakePortalObject) Path() dbus.ObjectPath { return portalObjectPath }

// TestReadPortalScheme_ReadAndFallback pins the portal read's compat
// contract: ReadOne on modern portals; the deprecated, double-wrapped
// Read as the UnknownMethod fallback for portals older than interface
// version 2 (the pre-2023 LTS population); any other ReadOne error
// propagates without a fallback attempt.
func TestReadPortalScheme_ReadAndFallback(t *testing.T) {
	errUnknown := &dbus.Call{Err: dbus.Error{Name: dbusErrUnknownMethod}}
	errOther := &dbus.Call{Err: dbus.Error{Name: "org.freedesktop.portal.Error.NotFound"}}
	for _, tc := range []struct {
		name     string
		replies  map[string]*dbus.Call
		want     uint32
		wantErr  bool
		readUsed bool
	}{
		{
			name:    "read one on a modern portal",
			replies: map[string]*dbus.Call{portalReadOne: {Body: []any{dbus.MakeVariant(uint32(2))}}},
			want:    2,
		},
		{
			name: "unknown method falls back to the double-wrapped read",
			replies: map[string]*dbus.Call{
				portalReadOne: errUnknown,
				portalRead:    {Body: []any{dbus.MakeVariant(dbus.MakeVariant(uint32(1)))}},
			},
			want:     1,
			readUsed: true,
		},
		{
			name: "the fallback tolerates a single-wrapped read reply",
			replies: map[string]*dbus.Call{
				portalReadOne: errUnknown,
				portalRead:    {Body: []any{dbus.MakeVariant(uint32(2))}},
			},
			want:     2,
			readUsed: true,
		},
		{
			name:    "other errors propagate without a fallback",
			replies: map[string]*dbus.Call{portalReadOne: errOther},
			wantErr: true,
		},
		{
			name: "the fallback's own error propagates",
			replies: map[string]*dbus.Call{
				portalReadOne: errUnknown,
				portalRead:    errOther,
			},
			wantErr:  true,
			readUsed: true,
		},
		{
			name: "the fallback's wrong-typed reply fails",
			replies: map[string]*dbus.Call{
				portalReadOne: errUnknown,
				portalRead:    {Body: []any{dbus.MakeVariant(dbus.MakeVariant("nope"))}},
			},
			wantErr:  true,
			readUsed: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obj := &fakePortalObject{replies: tc.replies}
			got, err := readPortalScheme(context.Background(), obj)
			switch {
			case tc.wantErr && err == nil:
				t.Fatalf("readPortalScheme returned %d, want an error", got)
			case !tc.wantErr && err != nil:
				t.Fatalf("readPortalScheme: %v", err)
			case !tc.wantErr && got != tc.want:
				t.Fatalf("readPortalScheme = %d, want %d", got, tc.want)
			}
			if used := obj.called(portalRead); used != tc.readUsed {
				t.Fatalf("the deprecated Read was used = %v, want %v", used, tc.readUsed)
			}
		})
	}
}

// ── the controller's theme wiring (the traySurface seam) ────────────────

// fakeTraySurface is the traySurface seam's recording double: icon pushes
// keep the exact PNG bytes (assertions compare against composeTrayIconPNG
// output), lifecycle calls are counted, the method-call ORDER is recorded
// (orderedCalls — the Windows pair's push order is load-bearing), and the
// chaining returns are nil (the controller discards them).
type fakeTraySurface struct {
	mu        sync.Mutex
	icons     [][]byte
	darkIcons [][]byte
	tooltips  []string
	shows     int
	hides     int
	removes   int
	menus     int
	calls     []string
}

func (f *fakeTraySurface) Show() *systray.SystemTray {
	f.mu.Lock()
	f.shows++
	f.calls = append(f.calls, "Show")
	f.mu.Unlock()
	return nil
}

func (f *fakeTraySurface) Hide() *systray.SystemTray {
	f.mu.Lock()
	f.hides++
	f.calls = append(f.calls, "Hide")
	f.mu.Unlock()
	return nil
}

func (f *fakeTraySurface) Remove() {
	f.mu.Lock()
	f.removes++
	f.calls = append(f.calls, "Remove")
	f.mu.Unlock()
}

func (f *fakeTraySurface) SetTooltip(text string) *systray.SystemTray {
	f.mu.Lock()
	f.tooltips = append(f.tooltips, text)
	f.calls = append(f.calls, "SetTooltip")
	f.mu.Unlock()
	return nil
}

func (f *fakeTraySurface) SetIcon(png []byte) *systray.SystemTray {
	f.mu.Lock()
	f.icons = append(f.icons, png)
	f.calls = append(f.calls, "SetIcon")
	f.mu.Unlock()
	return nil
}

func (f *fakeTraySurface) SetDarkModeIcon(png []byte) *systray.SystemTray {
	f.mu.Lock()
	f.darkIcons = append(f.darkIcons, png)
	f.calls = append(f.calls, "SetDarkModeIcon")
	f.mu.Unlock()
	return nil
}

func (f *fakeTraySurface) SetMenu(menu *systray.Menu) *systray.SystemTray {
	f.mu.Lock()
	f.menus++
	f.calls = append(f.calls, "SetMenu")
	f.mu.Unlock()
	return nil
}

// orderedCalls returns the surface's method-call sequence: the Windows
// pair's push order is load-bearing (gogpu applies SetIcon unconditionally
// but SetDarkModeIcon only under a dark system), so the fake records the
// order the per-method counters cannot express.
func (f *fakeTraySurface) orderedCalls() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

// iconAt/darkIconAt return the i-th recorded push (nil when out of
// range — a failed count assertion names the count).
func (f *fakeTraySurface) iconAt(i int) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.icons) {
		return nil
	}
	return f.icons[i]
}

func (f *fakeTraySurface) darkIconAt(i int) []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if i >= len(f.darkIcons) {
		return nil
	}
	return f.darkIcons[i]
}

func (f *fakeTraySurface) iconCounts() (icons, darkIcons int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.icons), len(f.darkIcons)
}

func (f *fakeTraySurface) lifecycleCounts() (shows, hides, removes, tooltips, menus int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.shows, f.hides, f.removes, len(f.tooltips), f.menus
}

// newTestSystrayController builds the controller over the recording
// surface with INLINE dispatch — the shape its production contexts have
// (trayOnMain is inline on Linux/Windows), so the wiring tests are
// deterministic on every host. The start fn wires themeWatch as in the
// constructor (nil leaves it inert).
func newTestSystrayController(surface *fakeTraySurface, start func(onScheme func(scheme uint32)) (stop func(), ok bool)) *systrayController {
	return &systrayController{
		tray:       surface,
		log:        slog.Default(),
		themeWatch: themeWatch{startFn: start},
		dispatch:   func(fn func()) { fn() },
	}
}

// runWithHangWatchdog fails the test when fn does not return within the
// budget: the iconMu re-acquire regression class HANGS rather than
// crashes, and a hang must fail this test instead of waiting out the
// suite's timeout.
func runWithHangWatchdog(t *testing.T, fn func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("the controller path hung (a nested iconMu re-acquire?)")
	}
}

// mustCompose is composeTrayIconPNG's test-side form: the test constants
// are always valid, so a compose error is a fixture bug, not a behavior.
func mustCompose(t *testing.T, variant trayIconVariant, dot trayDotStatus) []byte {
	t.Helper()
	png, err := composeTrayIconPNG(variant, dot)
	if err != nil {
		t.Fatalf("composing the expected icon: %v", err)
	}
	return png
}

// TestSystrayController_ThemeDeliverySwapsInkVariant pins the watcher's
// controller-side delivery on the Linux branch: a scheme change
// re-composes with the CURRENT status fill, a repeat delivery is a no-op
// (the changed-guard — one push per actual flip, not one per portal
// signal), and each push is exactly the composed PNG for the
// (variant, status) pair.
func TestSystrayController_ThemeDeliverySwapsInkVariant(t *testing.T) {
	prevPlatform := trayPlatform
	trayPlatform = "linux"
	t.Cleanup(func() { trayPlatform = prevPlatform })

	surface := &fakeTraySurface{}
	c := newTestSystrayController(surface, nil)

	deliver := func(scheme uint32) {
		runWithHangWatchdog(t, func() { c.onColorScheme(scheme) })
	}

	// The seed frame: no preference keeps the light ink (the single-glyph
	// era's default).
	runWithHangWatchdog(t, func() { c.pushIcons(trayDotOK) })
	if light, dark := surface.iconCounts(); light != 1 || dark != 0 {
		t.Fatalf("the initial push produced (%d, %d) icon(s), want (1, 0)", light, dark)
	}
	if got := surface.iconAt(0); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotOK)) {
		t.Fatal("the initial push must be the light-ink glyph with the OK fill")
	}

	// prefer-light flips the tray surface light → the dark ink, SAME fill.
	deliver(2)
	if light, _ := surface.iconCounts(); light != 2 {
		t.Fatalf("a scheme flip re-pushed %d icon(s), want 2", light)
	}
	if got := surface.iconAt(1); !bytes.Equal(got, mustCompose(t, trayVariantDark, trayDotOK)) {
		t.Fatal("the flip re-compose must be the dark-ink glyph with the SAME OK fill")
	}

	// A repeat delivery changes nothing (the changed-guard).
	deliver(2)
	if light, _ := surface.iconCounts(); light != 2 {
		t.Fatalf("a repeated scheme re-pushed: %d icon(s), want 2", light)
	}

	// A newer status supersedes; a later flip re-composes with IT.
	runWithHangWatchdog(t, func() { c.pushIcons(trayDotError) })
	if got := surface.iconAt(2); !bytes.Equal(got, mustCompose(t, trayVariantDark, trayDotError)) {
		t.Fatal("the status push must compose the current variant with the new fill")
	}
	deliver(1)
	if light, _ := surface.iconCounts(); light != 4 {
		t.Fatalf("the second flip re-pushed %d icon(s), want 4", light)
	}
	if got := surface.iconAt(3); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotError)) {
		t.Fatal("the theme-only flip must keep the CURRENT fill (the error dot)")
	}
}

// TestSystrayController_WindowsPushesTheAutoSwitchingPair pins the
// Windows branch's pair contract — SetIcon carries the light-theme glyph
// (dark ink) and SetDarkModeIcon the dark-theme one (light ink), in that
// ORDER: gogpu applies SetIcon unconditionally but SetDarkModeIcon only
// when the system is currently dark, so a reversed order would leave the
// light glyph under a dark system — and the branch's indifference to the
// portal scheme cache (never armed on Windows in production, and never
// consulted when it does fire).
func TestSystrayController_WindowsPushesTheAutoSwitchingPair(t *testing.T) {
	prevPlatform := trayPlatform
	trayPlatform = "windows"
	t.Cleanup(func() { trayPlatform = prevPlatform })

	surface := &fakeTraySurface{}
	c := newTestSystrayController(surface, nil)

	runWithHangWatchdog(t, func() { c.pushIcons(trayDotOK) })
	darkInk := mustCompose(t, trayVariantDark, trayDotOK)
	lightInk := mustCompose(t, trayVariantLight, trayDotOK)
	if light, dark := surface.iconCounts(); light != 1 || dark != 1 {
		t.Fatalf("the push produced (%d, %d) icon(s), want the pair (1, 1)", light, dark)
	}
	if got := surface.iconAt(0); !bytes.Equal(got, darkInk) {
		t.Fatal("SetIcon must carry the light-theme glyph (dark ink)")
	}
	if got := surface.darkIconAt(0); !bytes.Equal(got, lightInk) {
		t.Fatal("SetDarkModeIcon must carry the dark-theme glyph (light ink)")
	}
	if calls := surface.orderedCalls(); len(calls) < 2 || calls[0] != "SetIcon" || calls[1] != "SetDarkModeIcon" {
		t.Fatalf("the pair must be assigned SetIcon first, SetDarkModeIcon second: got %v", calls)
	}

	// A portal-style delivery re-composes the PAIR, never a scheme variant.
	runWithHangWatchdog(t, func() { c.onColorScheme(2) })
	if light, dark := surface.iconCounts(); light != 2 || dark != 2 {
		t.Fatalf("the delivery re-pushed (%d, %d) icon(s), want the pair (2, 2)", light, dark)
	}
	if got := surface.iconAt(1); !bytes.Equal(got, darkInk) {
		t.Fatal("the re-pushed light-theme glyph must ignore the portal scheme")
	}
	if got := surface.darkIconAt(1); !bytes.Equal(got, lightInk) {
		t.Fatal("the re-pushed dark-theme glyph must ignore the portal scheme")
	}
	if calls := surface.orderedCalls(); len(calls) != 4 || calls[2] != "SetIcon" || calls[3] != "SetDarkModeIcon" {
		t.Fatalf("the re-pushed pair must keep the SetIcon-first order: got %v", calls)
	}
}

// TestSystrayController_DarwinPushesAppearanceVariant pins the darwin
// branch: every push re-reads the bar's appearance through the seam (no
// cache — the native backend's KVO flip is the live-following there; this
// branch never misses a re-read), composes the SINGLE glyph (never the
// auto-switching pair), keeps the CURRENT status fill across an appearance
// flip, and a portal-style delivery is scheme-indifferent (the re-compose
// reads the appearance, not the scheme cache — never armed on darwin in
// production, never consulted when one does fire). The branch is
// production-dormant (darwin installs the native controller); the pin
// keeps it honest anyway — an inverted mapping ships invisible ink.
func TestSystrayController_DarwinPushesAppearanceVariant(t *testing.T) {
	prevProbe := trayMountProbeFn
	trayMountProbeFn = func() error { return nil }
	t.Cleanup(func() { trayMountProbeFn = prevProbe })

	prevPlatform := trayPlatform
	trayPlatform = "darwin"
	t.Cleanup(func() { trayPlatform = prevPlatform })

	// The bar's answer flips mid-test: the branch must re-read it on every
	// push (the seam's production default is the platform read).
	barDark := false
	prevAppearance := trayAppearanceDarkFn
	trayAppearanceDarkFn = func(unsafe.Pointer) bool { return barDark }
	t.Cleanup(func() { trayAppearanceDarkFn = prevAppearance })

	fake := &fakeThemeStart{ok: true, initial: 2}
	surface := &fakeTraySurface{}
	c := newTestSystrayController(surface, fake.start)

	// Mount reveals the tray and never arms the portal watcher on darwin.
	if err := c.Mount(); err != nil {
		t.Fatalf("Mount: %v", err)
	}
	if starts, _ := fake.counts(); starts != 0 {
		t.Fatalf("darwin Mount armed the portal watcher: %d start(s), want 0", starts)
	}
	if shows, _, _, tooltips, _ := surface.lifecycleCounts(); shows != 1 || tooltips != 1 {
		t.Fatalf("Mount revealed the tray %d time(s) with %d tooltip(s), want (1, 1)", shows, tooltips)
	}

	// A light bar takes the dark ink, as the single glyph.
	runWithHangWatchdog(t, func() { c.pushIcons(trayDotOK) })
	if light, darkIcons := surface.iconCounts(); light != 1 || darkIcons != 0 {
		t.Fatalf("the push produced (%d, %d) icon(s), want the single glyph (1, 0)", light, darkIcons)
	}
	if got := surface.iconAt(0); !bytes.Equal(got, mustCompose(t, trayVariantDark, trayDotOK)) {
		t.Fatal("a light bar must take the dark ink with the OK fill")
	}

	// The bar flips dark: the NEXT push re-reads it and keeps the fill.
	barDark = true
	runWithHangWatchdog(t, func() { c.pushIcons(trayDotOK) })
	if light, darkIcons := surface.iconCounts(); light != 2 || darkIcons != 0 {
		t.Fatalf("the re-push produced (%d, %d) icon(s), want (2, 0)", light, darkIcons)
	}
	if got := surface.iconAt(1); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotOK)) {
		t.Fatal("a dark bar must take the light ink with the SAME OK fill")
	}

	// A portal-style delivery re-composes from the APPEARANCE, not the
	// scheme cache.
	runWithHangWatchdog(t, func() { c.onColorScheme(2) })
	if light, darkIcons := surface.iconCounts(); light != 3 || darkIcons != 0 {
		t.Fatalf("the delivery re-pushed (%d, %d) icon(s), want (3, 0)", light, darkIcons)
	}
	if got := surface.iconAt(2); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotOK)) {
		t.Fatal("the delivery's re-compose must read the appearance, not the portal scheme")
	}
}

// TestSystrayController_LifecycleOwnsTheThemeWatcher pins the lifecycle
// wiring the teardown guarantee stands on: Mount starts the watcher on
// Linux only (the Windows leg never arms it), the start's initial
// delivery composes the first frame's variant before the reveal, a
// re-Mount while running never double-starts, Unmount stops, a later
// Mount restarts with a fresh read, and Destroy removes the tray.
func TestSystrayController_LifecycleOwnsTheThemeWatcher(t *testing.T) {
	prevProbe := trayMountProbeFn
	trayMountProbeFn = func() error { return nil }
	t.Cleanup(func() { trayMountProbeFn = prevProbe })

	t.Run("linux", func(t *testing.T) {
		prevPlatform := trayPlatform
		trayPlatform = "linux"
		t.Cleanup(func() { trayPlatform = prevPlatform })

		fake := &fakeThemeStart{ok: true, initial: 2}
		surface := &fakeTraySurface{}
		c := newTestSystrayController(surface, fake.start)

		if err := c.Mount(); err != nil {
			t.Fatalf("Mount: %v", err)
		}
		// The first frame carries the INITIAL scheme's variant (prefer-light
		// → dark ink, the none fill of the pre-mount state).
		if starts, _ := fake.counts(); starts != 1 {
			t.Fatalf("Mount started the watcher %d time(s), want 1", starts)
		}
		if light, _ := surface.iconCounts(); light != 1 {
			t.Fatalf("the mount pushed %d icon(s), want the initial frame", light)
		}
		if got := surface.iconAt(0); !bytes.Equal(got, mustCompose(t, trayVariantDark, trayDotNone)) {
			t.Fatal("the first frame must be the initial scheme's variant (dark ink)")
		}
		if shows, _, _, tooltips, _ := surface.lifecycleCounts(); shows != 1 || tooltips != 1 {
			t.Fatalf("Mount revealed the tray %d time(s) and set %d tooltip(s), want (1, 1)", shows, tooltips)
		}

		// A re-Mount while running never double-starts.
		if err := c.Mount(); err != nil {
			t.Fatalf("the second Mount: %v", err)
		}
		if starts, _ := fake.counts(); starts != 1 {
			t.Fatalf("a re-Mount double-started the watcher: %d start(s), want 1", starts)
		}

		// Unmount stops; a later Mount restarts with a fresh read, and a
		// theme that flipped while unmounted re-composes (the cached
		// scheme survives the unmount — only an actual change re-pushes).
		c.Unmount()
		if starts, stops := fake.counts(); starts != 1 || stops != 1 {
			t.Fatalf("after Unmount: (%d start(s), %d stop(s)), want (1, 1)", starts, stops)
		}
		fake.initial = 1 // the theme flipped to prefer-dark while unmounted
		if err := c.Mount(); err != nil {
			t.Fatalf("the post-unmount Mount: %v", err)
		}
		if starts, stops := fake.counts(); starts != 2 || stops != 1 {
			t.Fatalf("a later Mount must restart the watcher: (%d, %d), want (2, 1)", starts, stops)
		}
		if light, _ := surface.iconCounts(); light != 2 {
			t.Fatalf("the flipped theme re-composed %d icon(s), want a second push", light)
		}
		if got := surface.iconAt(1); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotNone)) {
			t.Fatal("the re-mounted frame must carry the flipped theme's variant (light ink)")
		}

		c.Destroy()
		if _, stops := fake.counts(); stops != 2 {
			t.Fatalf("Destroy must stop the restarted watcher: %d stop(s), want 2", stops)
		}
		if _, _, removes, _, _ := surface.lifecycleCounts(); removes != 1 {
			t.Fatalf("Destroy removed the tray %d time(s), want 1", removes)
		}
	})

	t.Run("windows never arms the watcher", func(t *testing.T) {
		prevPlatform := trayPlatform
		trayPlatform = "windows"
		t.Cleanup(func() { trayPlatform = prevPlatform })

		fake := &fakeThemeStart{ok: true, initial: 2}
		surface := &fakeTraySurface{}
		c := newTestSystrayController(surface, fake.start)

		if err := c.Mount(); err != nil {
			t.Fatalf("Mount: %v", err)
		}
		if starts, _ := fake.counts(); starts != 0 {
			t.Fatalf("Windows Mount armed the portal watcher: %d start(s), want 0", starts)
		}
		if light, _ := surface.iconCounts(); light != 0 {
			t.Fatalf("Windows Mount pushed %d watcher icon(s), want 0", light)
		}
		c.Unmount()
		c.Destroy()
		if _, stops := fake.counts(); stops != 0 {
			t.Fatalf("stopping a never-started watcher: %d stop(s), want 0", stops)
		}
	})
}

// TestSystrayController_RepushNeverRegressesStatusOrVariant pins the
// invariant the iconMu choreography promises under concurrency: with
// status pushes racing the watcher's deliveries, the final icon equals
// the composed PNG for the controller's final (scheme, dot) — a repush
// reading a STALE dot or variant would leave the last icon off the final
// pair. The race detector (the stress leg) catches any unsynchronized
// access.
func TestSystrayController_RepushNeverRegressesStatusOrVariant(t *testing.T) {
	prevPlatform := trayPlatform
	trayPlatform = "linux"
	t.Cleanup(func() { trayPlatform = prevPlatform })

	surface := &fakeTraySurface{}
	c := newTestSystrayController(surface, nil)

	const deliveries = 50
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		for i := range deliveries {
			c.pushIcons(trayDotStatus(i % 5))
		}
	}()
	go func() {
		defer wg.Done()
		for i := range deliveries {
			c.onColorScheme(uint32(i % 3))
		}
	}()
	wg.Wait()

	// Every push composes under one iconMu hold, and the last mutating
	// event — whichever side it was — pushed with the state it had just
	// written, so the final icon matches the final state.
	c.iconMu.Lock()
	dot, scheme := c.dot, c.scheme
	c.iconMu.Unlock()
	light, _ := surface.iconCounts()
	if light == 0 {
		t.Fatal("the race produced no icon pushes")
	}
	if got := surface.iconAt(light - 1); !bytes.Equal(got, mustCompose(t, trayVariantForColorScheme(scheme), dot)) {
		t.Fatalf("the final icon does not match the final state (scheme %d, dot %d)", scheme, int(dot))
	}
}

// TestSystrayController_ApplySwapsMenuAndIcon pins Apply's controller
// side: one dispatch carries BOTH the rebuilt menu and the recomposed
// icon, so a status change never leaves the stale glyph under the new
// menu (and the menu build itself stays pure Go — no native call).
func TestSystrayController_ApplySwapsMenuAndIcon(t *testing.T) {
	prevPlatform := trayPlatform
	trayPlatform = "linux"
	t.Cleanup(func() { trayPlatform = prevPlatform })

	surface := &fakeTraySurface{}
	c := newTestSystrayController(surface, nil)

	if err := c.Apply(trayMenuModel{Rows: []trayMenuRow{{Label: "s1", SessionID: "sid", ProjectID: "pid"}}}, trayDotOK, trayMenuHooks{}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if icons, darkIcons := surface.iconCounts(); icons != 1 || darkIcons != 0 {
		t.Fatalf("Apply pushed (%d, %d) icon(s), want the composed glyph (1, 0)", icons, darkIcons)
	}
	if got := surface.iconAt(0); !bytes.Equal(got, mustCompose(t, trayVariantLight, trayDotOK)) {
		t.Fatal("Apply must push the icon composed for the delivered status")
	}
	if _, _, _, _, menus := surface.lifecycleCounts(); menus != 1 {
		t.Fatalf("Apply attached %d menu(s), want the rebuilt menu", menus)
	}
}
