//go:build darwin

package desktop

import (
	"context"
	"testing"

	"github.com/wailsapp/wails/v2/pkg/menu"
)

func TestApplicationMenuAboutEmitsOpenSettings(t *testing.T) {
	app, events, payloads := newAppMenuTestApp(t)
	m := ApplicationMenu(app)
	if m == nil {
		t.Fatal("ApplicationMenu returned nil on darwin")
	}
	if len(m.Items) != 3 {
		t.Fatalf("application menu has %d top-level items, want 3", len(m.Items))
	}
	about := m.Items[0].SubMenu.Items[0]
	if about.Label != "About "+appMenuName {
		t.Fatalf("first app item %q, want %q", about.Label, "About "+appMenuName)
	}
	about.Click(&menu.CallbackData{MenuItem: about})
	if len(*events) != 1 || (*events)[0] != EventAppOpenSettings {
		t.Fatalf("About click emitted %v, want exactly [%s]", *events, EventAppOpenSettings)
	}
	p, ok := (*payloads)[0].(openSettingsPayload)
	if !ok || p.Tab != settingsTabAbout {
		t.Fatalf("About click payload %#v, want tab %q", (*payloads)[0], settingsTabAbout)
	}
}

func TestApplicationMenuQuitWiresAppMenuQuit(t *testing.T) {
	app, _, _ := newAppMenuTestApp(t)
	app.ctx = context.Background()
	quitCalls := 0
	app.quitFn = func(context.Context) { quitCalls++ }
	m := ApplicationMenu(app)
	quit := m.Items[0].SubMenu.Items[6]
	if quit.Label != "Quit "+appMenuName {
		t.Fatalf("last app item %q, want %q", quit.Label, "Quit "+appMenuName)
	}
	quit.Click(&menu.CallbackData{MenuItem: quit})
	if quitCalls != 1 {
		t.Errorf("menu Quit fired quitFn %d times, want 1", quitCalls)
	}
}

// TestApplicationMenuMirrorsWailsDefaultShape pins the darwin composition:
// the app submenu first, then the EditMenu/WindowMenu roles, which Wails
// expands natively on darwin. The roles are composed here and nowhere else
// — the non-darwin menu is the app submenu alone (appmenu_test.go).
func TestApplicationMenuMirrorsWailsDefaultShape(t *testing.T) {
	app, _, _ := newAppMenuTestApp(t)
	m := ApplicationMenu(app)
	if len(m.Items) != 3 {
		t.Fatalf("application menu has %d top-level items, want 3", len(m.Items))
	}
	if m.Items[0].Label != appMenuName || m.Items[0].SubMenu == nil {
		t.Errorf("item 0: label %q, submenu present = %v, want the c0wrk app submenu", m.Items[0].Label, m.Items[0].SubMenu != nil)
	}
	// Items 1 and 2 are Wails ROLE menu items: EditMenu()/WindowMenu()
	// return &MenuItem{Role: ...} with an empty label and no SubMenu —
	// the darwin side expands the roles natively (Role.h). Assert the
	// roles, not label/submenu.
	if m.Items[1].Role != menu.EditMenuRole {
		t.Errorf("item 1: role %v, want EditMenuRole", m.Items[1].Role)
	}
	if m.Items[2].Role != menu.WindowMenuRole {
		t.Errorf("item 2: role %v, want WindowMenuRole", m.Items[2].Role)
	}
}
