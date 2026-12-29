package backend

import (
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
)

// catalogEventRecorder captures emitted global event names on a buffered channel.
// Synchronization in the catalog tests is event-driven, never a fixed sleep:
// positive assertions await the debounced change event (a watchdog bounds
// kernel delivery + the watcher's debounce); the one negative assertion
// (no duplicate event) waits out a window longer than that debounce — a
// bounded watchdog cannot prove absence.
//
// Every emission is also logged by name, so a test can count a family's
// events over a window instead of only observing what is still queued: an
// awaitQuiet that drains the channel would otherwise hide a leaked event from
// a check issued afterwards.
type catalogEventRecorder struct {
	events chan string

	mu   sync.Mutex
	logs []string
}

func newCatalogEventRecorder() *catalogEventRecorder {
	return &catalogEventRecorder{events: make(chan string, 64)}
}

func (r *catalogEventRecorder) emit(name string, _ ...any) {
	r.mu.Lock()
	r.logs = append(r.logs, name)
	r.mu.Unlock()
	select {
	case r.events <- name:
	default:
	}
}

// count reports how many times name was emitted so far.
func (r *catalogEventRecorder) count(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := 0
	for _, got := range r.logs {
		if got == name {
			n++
		}
	}
	return n
}

// awaitEvent waits (bounded) for one emission of name, draining others.
func (r *catalogEventRecorder) awaitEvent(t *testing.T, name string) {
	t.Helper()
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case got := <-r.events:
			if got == name {
				return
			}
		case <-timer.C:
			t.Fatalf("event %s not emitted within 5s", name)
		}
	}
}

// awaitQuiet fails if name is emitted within the window.
func (r *catalogEventRecorder) awaitQuiet(t *testing.T, name string, within time.Duration) {
	t.Helper()
	timer := time.NewTimer(within)
	defer timer.Stop()
	for {
		select {
		case got := <-r.events:
			if got == name {
				t.Fatalf("unexpected %s event within %s", name, within)
			}
		case <-timer.C:
			return
		}
	}
}

// catalogFrontend wires a FrontendAPI over a REAL builder carrying a
// capability catalog — the production shape (ADR-168). watch=false builds a
// catalog without a watcher factory, so only the explicit Invalidate*/Refresh*
// paths can invalidate (deterministic tests of the forced rescan); watch=true
// uses the production fsnotify factory. The global dirs are registered the
// way Init does (installCapabilityChangeHandler, then
// startCapabilityWatchers).
func catalogFrontend(t *testing.T, watch bool, skillDirs, agentDirs []string) (*FrontendAPI, *core.CapabilityCatalog, *catalogEventRecorder) {
	t.Helper()
	var cat *core.CapabilityCatalog
	if watch {
		cat = newCapabilityCatalog(quietCatalogLogger())
	} else {
		cat = core.NewCapabilityCatalog(quietCatalogLogger(), nil)
	}
	b := &core.OrchestratorBuilder{}
	b.SetSkillDirs(skillDirs)
	b.SetAgentDirs(agentDirs)
	b.SetCapabilityCatalog(cat)

	rec := newCatalogEventRecorder()
	f := &FrontendAPI{emitEvent: rec.emit}
	f.seedPublished.Store(true)
	f.builderOverride = b
	f.installCapabilityChangeHandler()
	f.startCapabilityWatchers(skillDirs, agentDirs)
	t.Cleanup(f.closeCapabilityWatchers)
	return f, cat, rec
}

// quietCatalogLogger keeps fl1nt's per-scan INFO lines out of the test output;
// the catalog's own diagnostics are asserted through behavior, not logs.
func quietCatalogLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// writeAgentMD writes a minimal AGENT.md profile into dir.
func writeAgentMD(t *testing.T, dir, name, desc string, hidden bool) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", dir, err)
	}
	front := "---\nname: " + name + "\ndescription: \"" + desc + "\"\n"
	if hidden {
		front += "hidden: true\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "AGENT.md"), []byte(front+"---\n\nBody.\n"), 0o644); err != nil {
		t.Fatalf("WriteFile AGENT.md: %v", err)
	}
}

// The workspace watcher rejects external targets. A cold scan for project B
// must not mask a change from project A's previously cached managers.
func TestCapabilityCatalog_ExternalLinksAcrossProjects(t *testing.T) {
	skills, agents, source := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(desc string) {
		writeSkillMD(t, filepath.Join(source, "review"), "review", desc)
		writeAgentMD(t, filepath.Join(source, "reviewer"), "reviewer", desc, false)
	}
	write("Original")
	for root, name := range map[string]string{skills: "review", agents: "reviewer"} {
		if err := os.Symlink(filepath.Join(source, name), filepath.Join(root, name)); err != nil {
			t.Skipf("directory symlinks unavailable: %v", err)
		}
	}
	f, cat, _ := catalogFrontend(t, true, []string{skills}, []string{agents})
	check := func(ws, want string) {
		t.Helper()
		f.activeProjectPath = ws
		if got := f.ListSkills(); len(got) != 1 || got[0].Description != want {
			t.Errorf("ListSkills in %s = %v, want %q", ws, got, want)
		}
		if got := f.ListAgents(); len(got) != 1 || got[0].Description != want {
			t.Errorf("ListAgents in %s = %v, want %q", ws, got, want)
		}
	}
	a, b := t.TempDir(), t.TempDir()
	check(a, "Original")
	write("Updated outside the workspace")
	check(b, "Updated outside the workspace")
	check(a, "Updated outside the workspace")
	check(b, "Updated outside the workspace")
	check(a, "Updated outside the workspace")
	for _, root := range []string{skills, agents} {
		if n := cat.ScansFor(root); n != 3 {
			t.Errorf("%s scanned %d times, want one initial scan per project and one refresh of A", root, n)
		}
	}
}
