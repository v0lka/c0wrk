package core

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"reflect"
	"testing"
)

// TestCapabilityCatalog_Diagnostics pins the read-only snapshot the
// app-level diagnostics bundle carries (specs/domains/diagnostics.md): every
// known directory with its kinds, watcher state, generation and scan count,
// sorted by path, plus the cached set counts — and the closed state after
// Close. The snapshot must not itself scan, probe or watch anything.
func TestCapabilityCatalog_Diagnostics(t *testing.T) {
	ff := newFakeWatcherFactory()
	cat, _ := newTestCatalog(t, ff)

	skillDir := t.TempDir()
	writeTestSkill(t, skillDir, "s", "v1")
	agentDir := t.TempDir()
	writeTestAgent(t, agentDir, "a", "desc")
	missing := filepath.Join(t.TempDir(), "missing") // never created
	failing := t.TempDir()
	writeTestSkill(t, failing, "f", "v1")
	ff.mu.Lock()
	ff.failFor[failing] = errors.New("watch boom")
	ff.mu.Unlock()

	cat.WatchSkillDirs([]string{skillDir, missing})
	if names := cat.SkillDescriptors([]string{skillDir}); len(names) != 1 {
		t.Fatalf("skill scan: got %v", names)
	}
	if names := cat.AgentDescriptors([]string{agentDir}); len(names) != 1 {
		t.Fatalf("agent scan: got %v", names)
	}
	// A set over the directory whose watcher fails: the scan still runs
	// (caching without watching), the watcher stays unarmed.
	cat.SkillDescriptors([]string{failing})

	d := cat.Diagnostics()
	if d.Closed {
		t.Error("Closed = true before Close")
	}
	if d.SkillSets != 2 || d.AgentSets != 1 {
		t.Errorf("sets = %d skills / %d agents, want 2 / 1", d.SkillSets, d.AgentSets)
	}
	gotDirs := make([]string, 0, len(d.Directories))
	for _, entry := range d.Directories {
		gotDirs = append(gotDirs, entry.Dir)
	}
	// Every touched directory present (the missing one too)…
	wantDirs := []string{agentDir, failing, missing, skillDir}
	if !sameSet(gotDirs, wantDirs) {
		t.Fatalf("directories = %v, want the set %v", gotDirs, wantDirs)
	}
	// …in sorted order.
	for i := 1; i < len(gotDirs); i++ {
		if gotDirs[i-1] > gotDirs[i] {
			t.Fatalf("directories not sorted: %v", gotDirs)
		}
	}
	byDir := map[string]CapabilityCatalogDirDiagnostics{}
	for _, entry := range d.Directories {
		byDir[entry.Dir] = entry
	}

	skill := byDir[skillDir]
	if !reflect.DeepEqual(skill.Kinds, []string{"skills"}) || !skill.Existed || !skill.Watched || skill.WatchFailed {
		t.Errorf("skill dir record = %+v", skill)
	}
	if skill.Scans != 1 || skill.Generation < 1 {
		t.Errorf("skill dir scans/generation = %d/%d, want 1/>=1", skill.Scans, skill.Generation)
	}
	agent := byDir[agentDir]
	if !reflect.DeepEqual(agent.Kinds, []string{"agents"}) || !agent.Existed || !agent.Watched || agent.Scans != 1 || agent.Generation < 1 {
		t.Errorf("agent dir record = %+v", agent)
	}
	miss := byDir[missing]
	if !reflect.DeepEqual(miss.Kinds, []string{"skills"}) || miss.Existed || miss.Watched || miss.WatchFailed {
		t.Errorf("missing dir record = %+v, want probed-but-absent with no watch failure", miss)
	}
	if miss.Scans != 0 || miss.Generation != 0 {
		t.Errorf("missing dir scans/generation = %d/%d, want 0/0 (never in a set)", miss.Scans, miss.Generation)
	}
	fail := byDir[failing]
	if !reflect.DeepEqual(fail.Kinds, []string{"skills"}) || fail.Watched || !fail.WatchFailed {
		t.Errorf("failing dir record = %+v, want unwatched with the failure flagged", fail)
	}
	if fail.Scans != 1 {
		t.Errorf("failing dir scans = %d, want 1 (the set still scanned it)", fail.Scans)
	}

	// The snapshot is a pure read: nothing was scanned, armed or probed by
	// Diagnostics itself.
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Errorf("Diagnostics triggered a scan: skill dir scans = %d, want 1", n)
	}
	if w := ff.watcher(skillDir); w == nil || len(w.watchedDirs()) == 0 {
		t.Error("the fake watcher on the skill dir vanished or was never armed")
	}

	// After Close: closed flag set, bookkeeping dropped (scans are process
	// lifetime and stay), lookups still serve.
	cat.Close()
	d = cat.Diagnostics()
	if !d.Closed || len(d.Directories) != 0 || d.SkillSets != 0 || d.AgentSets != 0 {
		t.Errorf("closed snapshot = %+v, want closed with dropped bookkeeping", d)
	}
	if d.Directories == nil {
		t.Error("closed snapshot Directories must be non-nil for JSON `[]`")
	}
}

// sameSet reports whether a and b hold the same elements regardless of order.
func sameSet(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	seen := make(map[string]int, len(a))
	for _, s := range a {
		seen[s]++
	}
	for _, s := range b {
		seen[s]--
	}
	for _, n := range seen {
		if n != 0 {
			return false
		}
	}
	return true
}

// TestCapabilityCatalog_DiagnosticsDirectoryRecordIsJSONSafe pins that the
// snapshot marshals into the bundle's section without unmarshalable values
// (no channels, no funcs, no time.Time the Wails generator cannot resolve).
func TestCapabilityCatalog_DiagnosticsDirectoryRecordIsJSONSafe(t *testing.T) {
	cat := NewCapabilityCatalog(quietLogger(), nil)
	t.Cleanup(cat.Close)
	dir := t.TempDir()
	writeTestSkill(t, dir, "s", "v1")
	cat.SkillDescriptors([]string{dir})

	raw, err := json.Marshal(cat.Diagnostics())
	if err != nil {
		t.Fatalf("marshal snapshot: %v", err)
	}
	if len(raw) == 0 || raw[0] != '{' {
		t.Fatalf("snapshot JSON = %s", raw)
	}
}
