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
