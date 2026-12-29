package backend

import (
	"path/filepath"
	"testing"
	"time"
)

// TestRefreshAgents_ForcesRediscovery verifies that RefreshAgents bypasses
// the catalog: every call rescans the Subagent Profile directories, returns
// the fresh roster, and keeps hidden profiles excluded — the manual
// re-discovery path behind the Capabilities tab's refresh button. A plain
// ListAgents in between stays cache-served.
func TestRefreshAgents_ForcesRediscovery(t *testing.T) {
	agentDir := t.TempDir()
	writeAgentMD(t, filepath.Join(agentDir, "code-reviewer"), "code-reviewer", "Reviews code.", false)
	writeAgentMD(t, filepath.Join(agentDir, "secret-agent"), "secret-agent", "Hidden profiles stay excluded.", true)
	f, cat, _ := catalogFrontend(t, false, nil, []string{agentDir})

	if got := f.ListAgents(); len(got) != 1 || got[0].Name != "code-reviewer" {
		t.Fatalf("ListAgents initial: got %v", got)
	}
	// A plain second ListAgents is served from the catalog.
	if got := f.ListAgents(); len(got) != 1 {
		t.Fatalf("ListAgents cached: got %v", got)
	}
	if n := cat.ScansFor(agentDir); n != 1 {
		t.Fatalf("expected 1 scan after cached reload, got %d", n)
	}

	// A profile appears on disk (no watcher in this catalog); RefreshAgents
	// must see it.
	writeAgentMD(t, filepath.Join(agentDir, "new-agent"), "new-agent", "Created after startup.", false)
	fresh := f.RefreshAgents()
	if n := cat.ScansFor(agentDir); n != 2 {
		t.Fatalf("expected RefreshAgents to re-scan (2 scans), got %d", n)
	}
	if len(fresh) != 2 || fresh[0].Name != "code-reviewer" || fresh[1].Name != "new-agent" {
		t.Fatalf("RefreshAgents: got %v", fresh)
	}
	// The re-scan result is cached: the next ListAgents is fresh too.
	if got := f.ListAgents(); len(got) != 2 || got[1].Name != "new-agent" {
		t.Fatalf("ListAgents after refresh: got %v", got)
	}
	if n := cat.ScansFor(agentDir); n != 2 {
		t.Fatalf("expected the refresh result to be cached (still 2 scans), got %d", n)
	}
}

// TestCapabilityCatalog_AgentEditEmitsOnce is the agents half of the watcher
// contract: one AGENT.md edit in a watched directory yields exactly one
// agents:changed event and one rescan on the next read.
func TestCapabilityCatalog_AgentEditEmitsOnce(t *testing.T) {
	agentDir := t.TempDir()
	profileDir := filepath.Join(agentDir, "code-reviewer")
	writeAgentMD(t, profileDir, "code-reviewer", "Before.", false)
	f, cat, events := catalogFrontend(t, true, nil, []string{agentDir})
	if got := f.ListAgents(); len(got) != 1 || got[0].Description != "Before." {
		t.Fatalf("ListAgents initial: got %v", got)
	}

	writeAgentMD(t, profileDir, "code-reviewer", "After.", false)
	events.awaitEvent(t, EventAgentsChanged)

	got := f.ListAgents()
	if len(got) != 1 || got[0].Description != "After." {
		t.Fatalf("ListAgents after change: got %v", got)
	}
	if n := cat.ScansFor(agentDir); n != 2 {
		t.Fatalf("scans of %s after the edit = %d, want exactly 2", agentDir, n)
	}
	// A skill-family event must not have leaked into the agents family, and
	// the agents family must have emitted exactly the one event: the quiet
	// window drains the channel, so the families are counted over the
	// recorder's log rather than re-read from it.
	events.awaitQuiet(t, EventAgentsChanged, 750*time.Millisecond)
	if n := events.count(EventSkillsChanged); n != 0 {
		t.Fatalf("skills:changed emitted %d times by an agent-directory change, want 0", n)
	}
	if n := events.count(EventAgentsChanged); n != 1 {
		t.Fatalf("agents:changed emitted %d times, want exactly 1", n)
	}
}
