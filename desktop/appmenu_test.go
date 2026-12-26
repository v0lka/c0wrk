package desktop

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/wailsapp/wails/v2/pkg/menu"
	"github.com/wailsapp/wails/v2/pkg/menu/keys"
)

// appMenuCounters records how often each app-menu hook fired.
type appMenuCounters struct {
	about      int
	hide       int
	hideOthers int
	showAll    int
	quit       int
}

func (c *appMenuCounters) hooks() appMenuHooks {
	return appMenuHooks{
		about:      func() { c.about++ },
		hide:       func() { c.hide++ },
		hideOthers: func() { c.hideOthers++ },
		showAll:    func() { c.showAll++ },
		quit:       func() { c.quit++ },
	}
}

// acceleratorKeyMod extracts the accelerator's key and modifiers for
// comparison; a nil accelerator maps to empty strings.
func acceleratorKeyMod(a *keys.Accelerator) (string, []keys.Modifier) {
	if a == nil {
		return "", nil
	}
	return a.Key, a.Modifiers
}

func TestBuildAppMenuItemOrderAndAccelerators(t *testing.T) {
	m := buildAppMenu(appMenuName, appMenuHooks{})
	items := m.Items
	want := []struct {
		label     string
		separator bool
		key       string
		mods      []keys.Modifier
	}{
		{label: "About " + appMenuName},
		{separator: true},
		{label: "Hide " + appMenuName, key: "h", mods: []keys.Modifier{keys.CmdOrCtrlKey}},
		{label: "Hide Others", key: "h", mods: []keys.Modifier{keys.OptionOrAltKey, keys.CmdOrCtrlKey}},
		{label: "Show All"},
		{separator: true},
		{label: "Quit " + appMenuName, key: "q", mods: []keys.Modifier{keys.CmdOrCtrlKey}},
	}
	if len(items) != len(want) {
		t.Fatalf("app submenu has %d items, want %d", len(items), len(want))
	}
	for i, w := range want {
		item := items[i]
		if w.separator {
			if item.Type != menu.SeparatorType {
				t.Errorf("item %d: type %q, want separator", i, item.Type)
			}
			continue
		}
		if item.Label != w.label {
			t.Errorf("item %d: label %q, want %q", i, item.Label, w.label)
		}
		key, mods := acceleratorKeyMod(item.Accelerator)
		if key != w.key {
			t.Errorf("item %d (%s): accelerator key %q, want %q", i, w.label, key, w.key)
		}
		if len(mods) != len(w.mods) {
			t.Errorf("item %d (%s): %d modifiers, want %d", i, w.label, len(mods), len(w.mods))
			continue
		}
		for j, mod := range w.mods {
			if mods[j] != mod {
				t.Errorf("item %d (%s): modifier %d = %q, want %q", i, w.label, j, mods[j], mod)
			}
		}
	}
}

func TestBuildAppMenuHooksFireOnce(t *testing.T) {
	counters := &appMenuCounters{}
	m := buildAppMenu(appMenuName, counters.hooks())
	for i, item := range m.Items {
		if item.Type == menu.SeparatorType {
			continue // separators carry no Click by design
		}
		if item.Click == nil {
			t.Errorf("item %d: Click is nil; built hooks must never be nil", i)
			continue
		}
		item.Click(&menu.CallbackData{MenuItem: item})
	}
	if counters.about != 1 || counters.hide != 1 || counters.hideOthers != 1 ||
		counters.showAll != 1 || counters.quit != 1 {
		t.Fatalf("hooks fired about=%d hide=%d hideOthers=%d showAll=%d quit=%d, want all 1",
			counters.about, counters.hide, counters.hideOthers, counters.showAll, counters.quit)
	}
}

func TestBuildAppMenuNilHooksAreNoOps(t *testing.T) {
	m := buildAppMenu(appMenuName, appMenuHooks{})
	for i, item := range m.Items {
		if item.Type == menu.SeparatorType {
			continue
		}
		if item.Click == nil {
			t.Errorf("item %d: Click is nil; nil hooks must yield a no-op Click", i)
			continue
		}
		item.Click(&menu.CallbackData{MenuItem: item}) // must not panic
	}
}

func TestNewApplicationMenuMirrorsWailsDefault(t *testing.T) {
	root := newApplicationMenu(appMenuHooks{})
	if len(root.Items) != 3 {
		t.Fatalf("application menu has %d top-level items, want 3", len(root.Items))
	}
	appItem := root.Items[0]
	if appItem.Label != appMenuName {
		t.Errorf("item 0: label %q, want %q", appItem.Label, appMenuName)
	}
	if appItem.SubMenu == nil {
		t.Fatalf("item 0: app submenu is nil")
	}
	if len(appItem.SubMenu.Items) != 7 {
		t.Errorf("app submenu has %d items, want 7", len(appItem.SubMenu.Items))
	}
	// Items 1 and 2 are Wails ROLE menu items: EditMenu()/WindowMenu()
	// return &MenuItem{Role: ...} with an empty label and no SubMenu —
	// the darwin side expands the roles natively (Role.h). Assert the
	// roles, not label/submenu.
	if root.Items[1].Role != menu.EditMenuRole {
		t.Errorf("item 1: role %v, want EditMenuRole", root.Items[1].Role)
	}
	if root.Items[2].Role != menu.WindowMenuRole {
		t.Errorf("item 2: role %v, want WindowMenuRole", root.Items[2].Role)
	}
}

// newAppMenuTestApp returns an App wired for emit-observation tests.
func newAppMenuTestApp(t *testing.T) (app *App, events *[]string, payloads *[]any) {
	t.Helper()
	app = NewApp()
	evs := []string{}
	pls := []any{}
	app.wailsEmit = func(name string, data ...any) {
		evs = append(evs, name)
		if len(data) > 0 {
			pls = append(pls, data[0])
		} else {
			pls = append(pls, nil)
		}
	}
	return app, &evs, &pls
}

func TestRequestOpenSettingsEmitsGlobalEvent(t *testing.T) {
	app, events, payloads := newAppMenuTestApp(t)
	app.requestOpenSettings(settingsTabAbout)
	if len(*events) != 1 || (*events)[0] != EventAppOpenSettings {
		t.Fatalf("emitted %v, want exactly [%s]", *events, EventAppOpenSettings)
	}
	p, ok := (*payloads)[0].(openSettingsPayload)
	if !ok {
		t.Fatalf("payload type %T, want openSettingsPayload", (*payloads)[0])
	}
	if p.Tab != settingsTabAbout {
		t.Errorf("payload tab %q, want %q", p.Tab, settingsTabAbout)
	}
}

func TestAppMenuQuitNilContextWarnsAndSkipsQuit(t *testing.T) {
	var buf bytes.Buffer
	app, _, _ := newAppMenuTestApp(t)
	app.logger = slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))
	app.quitFn = func(context.Context) { t.Error("quitFn must not be called with a nil Wails context") }
	app.appMenuQuit()
	if !strings.Contains(buf.String(), "app menu Quit clicked before the Wails context exists") {
		t.Errorf("nil-ctx warning not logged; log output:\n%s", buf.String())
	}
}

func TestAppMenuQuitUsesQuitFnSeam(t *testing.T) {
	app, _, _ := newAppMenuTestApp(t)
	app.ctx = context.Background()
	calls := 0
	var gotCtx context.Context
	app.quitFn = func(ctx context.Context) { calls++; gotCtx = ctx }
	app.appMenuQuit()
	if calls != 1 {
		t.Fatalf("quitFn called %d times, want 1", calls)
	}
	if gotCtx != app.ctx {
		t.Errorf("quitFn received ctx %v, want the app context", gotCtx)
	}
}

func TestHideApplicationUsesSeamAndToleratesNilCtx(t *testing.T) {
	app, _, _ := newAppMenuTestApp(t)
	app.hideAppFn = func() {}
	called := false
	app.hideAppFn = func() { called = true }
	app.hideApplication()
	if !called {
		t.Error("hideAppFn seam not used by hideApplication")
	}
	// Without the seam and without a Wails context the call must be a
	// harmless no-op (no panic, no runtime traffic).
	app2, _, _ := newAppMenuTestApp(t)
	app2.hideApplication()
}
