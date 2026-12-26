package desktop

import (
	"bytes"
	"context"
	"log/slog"
	"os"
	"path/filepath"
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
	m := buildAppMenu(appMenuName, appMenuHooks{}, true)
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
	m := buildAppMenu(appMenuName, counters.hooks(), true)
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
	m := buildAppMenu(appMenuName, appMenuHooks{}, true)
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
	root := newApplicationMenu(appMenuHooks{}, true)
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

// TestBuildAppMenuNoDarwinExtras pins the non-darwin submenu shape: About /
// separator / Hide / separator / Quit — the two AppKit-model items are
// gated behind darwinExtras and never render as dead entries elsewhere.
func TestBuildAppMenuNoDarwinExtras(t *testing.T) {
	counters := &appMenuCounters{}
	m := buildAppMenu(appMenuName, counters.hooks(), false)
	want := []struct {
		label     string
		separator bool
	}{
		{label: "About " + appMenuName},
		{separator: true},
		{label: "Hide " + appMenuName},
		{separator: true},
		{label: "Quit " + appMenuName},
	}
	if len(m.Items) != len(want) {
		t.Fatalf("non-darwin submenu has %d items, want %d: %+v", len(m.Items), len(want), m.Items)
	}
	for i, w := range want {
		item := m.Items[i]
		if w.separator {
			if item.Type != menu.SeparatorType {
				t.Errorf("item %d: type %q, want separator", i, item.Type)
			}
			continue
		}
		if item.Label != w.label || item.Type != menu.TextType {
			t.Errorf("item %d: (%q, %v), want (%q, text)", i, item.Label, item.Type, w.label)
		}
	}
	for _, item := range m.Items {
		if item.Label == "Hide Others" || item.Label == "Show All" {
			t.Errorf("darwin-only item %q rendered without darwinExtras", item.Label)
		}
	}
}

// withMenuBarConfigDir points the menuBarAgentDir seam at dir for the
// duration of t (fail-soft config reads resolve against it).
func withMenuBarConfigDir(t *testing.T, dir string) {
	t.Helper()
	orig := menuBarAgentDir
	menuBarAgentDir = func() string { return dir }
	t.Cleanup(func() { menuBarAgentDir = orig })
}

// menuBarConfigFixture writes a minimal VALID config.yaml (the loader
// validates — an llm.default_model resolving to a configured provider is
// required) optionally setting desktop.menu_bar.
func menuBarConfigFixture(t *testing.T, dir, value string) {
	t.Helper()
	body := `log_level: "INFO"
llm:
  default_model: "lmstudio/gpt-4"
  openai_compatible:
    lmstudio:
      base_url: "http://localhost:1234/v1"
      api_key: ""
      models:
        - "gpt-4"
`
	if value != "" {
		body += "desktop:\n  menu_bar: " + value + "\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte(body), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
}

// TestMenuBarEnabledPerOSDefault pins the knob defaults: no explicit value
// means on for Windows (the menu bar is the platform idiom) and off for
// Linux (the default UX stays unchanged) — darwin never consults it.
func TestMenuBarEnabledPerOSDefault(t *testing.T) {
	dir := t.TempDir()
	withMenuBarConfigDir(t, dir) // missing config file → ErrNotExist → silent default

	if menuBarEnabled("linux", slog.New(slog.DiscardHandler)) {
		t.Error("linux default = enabled, want off (the flag is the Linux opt-in)")
	}
	if !menuBarEnabled("windows", slog.New(slog.DiscardHandler)) {
		t.Error("windows default = disabled, want on")
	}
}

// TestMenuBarEnabledExplicitOverrides pins the tri-state override: an
// explicit desktop.menu_bar wins over the per-OS default on both platforms
// — including `false` on Windows, where it silences the platform-on default.
func TestMenuBarEnabledExplicitOverrides(t *testing.T) {
	for _, tc := range []struct {
		value string
		want  bool
	}{
		{value: "true", want: true},
		{value: "false", want: false},
	} {
		dir := t.TempDir()
		menuBarConfigFixture(t, dir, tc.value)
		withMenuBarConfigDir(t, dir)
		if got := menuBarEnabled("linux", slog.New(slog.DiscardHandler)); got != tc.want {
			t.Errorf("menu_bar: %s — linux = %v, want %v", tc.value, got, tc.want)
		}
		if got := menuBarEnabled("windows", slog.New(slog.DiscardHandler)); got != tc.want {
			t.Errorf("menu_bar: %s — windows = %v, want explicit %v", tc.value, got, tc.want)
		}
	}
}

// TestMenuBarEnabledUnreadableConfigWarnsAndDefaults pins the fail-soft
// contract: an unparseable config warns (expected diagnostic intercepted at
// the source, P6) and resolves to the per-OS default — exactly ONE warning
// per failed read (the resolver is stateless: every launch-time read that
// fails warns once, so a warning is counted per call, not per process). A
// missing file (fresh install) is the quiet path: default applies, nothing
// logged.
func TestMenuBarEnabledUnreadableConfigWarnsAndDefaults(t *testing.T) {
	dir := t.TempDir()
	withMenuBarConfigDir(t, dir)
	if err := os.WriteFile(filepath.Join(dir, "config.yaml"), []byte("desktop: [broken\n\tyaml"), 0o644); err != nil {
		t.Fatalf("WriteFile: %v", err)
	}
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelWarn}))

	if got := menuBarEnabled("linux", logger); got {
		t.Error("broken config — linux = enabled, want the off default")
	}
	if !strings.Contains(buf.String(), "application-menu flag unreadable") {
		t.Errorf("broken-config warning not logged; log output:\n%s", buf.String())
	}
	before := strings.Count(buf.String(), "application-menu flag unreadable")
	if got := menuBarEnabled("windows", logger); !got {
		t.Error("broken config — windows = disabled, want the on default")
	}
	if after := strings.Count(buf.String(), "application-menu flag unreadable"); after != before+1 {
		t.Errorf("second failed read logged %d new warnings, want exactly 1; log output:\n%s", after-before, buf.String())
	}

	// A missing config file is the quiet path: default applies, nothing
	// logged.
	buf.Reset()
	withMenuBarConfigDir(t, t.TempDir())
	if got := menuBarEnabled("windows", logger); !got {
		t.Error("missing config — windows = disabled, want the on default")
	}
	if buf.String() != "" {
		t.Errorf("missing config must stay silent; log output:\n%s", buf.String())
	}
}
