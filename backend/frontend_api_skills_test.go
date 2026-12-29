package backend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/project"
)

// writeSkillMD writes a minimal valid SKILL.md into dir.
func writeSkillMD(t *testing.T, dir, name, desc string) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatalf("MkdirAll %s: %v", dir, err)
	}
	content := "---\nname: " + name + "\ndescription: \"" + desc + "\"\n---\n\nBody.\n"
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte(content), 0o644); err != nil {
		t.Fatalf("WriteFile SKILL.md: %v", err)
	}
}

// TestCapabilityCatalog_ListSkillsScansOnceAcrossSwitches pins the
// project-switch contract (ADR-168 D5): the switch sequence calls ListSkills
// for the newly active project and invalidates nothing — a different
// discovery set is a different cache entry, the same set is a hit. Fifteen
// reads spread over repeated switches between two projects cost ONE scan of
// each project directory, and the shared global directory is scanned once per
// distinct set — never once per switch.
func TestCapabilityCatalog_ListSkillsScansOnceAcrossSwitches(t *testing.T) {
	wsA := t.TempDir()
	wsB := t.TempDir()
	dirA := filepath.Join(wsA, ".agents", "skills")
	dirB := filepath.Join(wsB, ".agents", "skills")
	writeSkillMD(t, filepath.Join(dirA, "skill-a"), "skill-a", "Project A.")
	writeSkillMD(t, filepath.Join(dirB, "skill-b"), "skill-b", "Project B.")
	globalDir := t.TempDir()
	writeSkillMD(t, filepath.Join(globalDir, "global-skill"), "global-skill", "Global.")
	f, cat, _ := catalogFrontend(t, false, []string{globalDir}, nil)

	projects := []*project.ProjectInfo{
		{ID: "project-a", WorkspacePath: wsA},
		{ID: "project-b", WorkspacePath: wsB},
	}
	wantNames := [][]string{
		{"global-skill", "skill-a"},
		{"global-skill", "skill-b"},
	}
	for i := 0; i < 15; i++ {
		which := i % len(projects)
		// switchProjectActivate is the step of a project switch that used to
		// invalidate the skill/agent listings; it must leave the catalog alone.
		f.switchProjectActivate(context.Background(), projects[which], "", false)
		got := f.ListSkills()
		names := make([]string, 0, len(got))
		for _, d := range got {
			names = append(names, d.Name)
		}
		if !reflect.DeepEqual(names, wantNames[which]) {
			t.Fatalf("ListSkills after switch %d: got %v, want %v", i+1, names, wantNames[which])
		}
	}
	if n := cat.ScansFor(dirA); n != 1 {
		t.Fatalf("scans of %s after 15 switches = %d, want 1", dirA, n)
	}
	if n := cat.ScansFor(dirB); n != 1 {
		t.Fatalf("scans of %s after 15 switches = %d, want 1", dirB, n)
	}
	// The global directory belongs to both distinct sets: one scan each, and
	// none of the switches added another.
	if n := cat.ScansFor(globalDir); n != 2 {
		t.Fatalf("scans of the shared %s after 15 switches = %d, want 2 (once per distinct set)", globalDir, n)
	}
}

// TestCapabilityCatalog_SkillEditRescansOnceAndEmitsOnce is the watcher
// contract: one SKILL.md edit in a watched directory yields exactly one
// skills:changed event and exactly one rescan of that directory on the next
// read — no duplicate batch, no second scan.
func TestCapabilityCatalog_SkillEditRescansOnceAndEmitsOnce(t *testing.T) {
	skillDir := t.TempDir()
	skillSubdir := filepath.Join(skillDir, "my-skill")
	writeSkillMD(t, skillSubdir, "my-skill", "Before.")
	f, cat, events := catalogFrontend(t, true, []string{skillDir}, nil)
	if got := f.ListSkills(); len(got) != 1 || got[0].Description != "Before." {
		t.Fatalf("ListSkills initial: got %v", got)
	}

	writeSkillMD(t, skillSubdir, "my-skill", "After.")
	events.awaitEvent(t, EventSkillsChanged)

	got := f.ListSkills()
	if len(got) != 1 || got[0].Description != "After." {
		t.Fatalf("ListSkills after change: got %v", got)
	}
	if n := cat.ScansFor(skillDir); n != 2 {
		t.Fatalf("scans of %s after the edit = %d, want exactly 2 (initial + one rescan)", skillDir, n)
	}

	// The window spans several debounce periods: a second batch would have
	// landed in it, and a second invalidation would have made the next read
	// scan again.
	events.awaitQuiet(t, EventSkillsChanged, 750*time.Millisecond)
	_ = f.ListSkills()
	if n := cat.ScansFor(skillDir); n != 2 {
		t.Fatalf("scans of %s after the quiet window = %d, want still 2", skillDir, n)
	}
}

// TestCapabilityCatalog_LateGlobalDirPickedUpOnFirstAccess: a global dir
// that does not exist at startup is not an error, and the first read after it
// appears sees its content — then it is watched like any other.
func TestCapabilityCatalog_LateGlobalDirPickedUpOnFirstAccess(t *testing.T) {
	skillDir := filepath.Join(t.TempDir(), "skills") // does not exist yet
	f, cat, events := catalogFrontend(t, true, []string{skillDir}, nil)

	if got := f.ListSkills(); len(got) != 0 {
		t.Fatalf("ListSkills before the dir exists: got %v, want none", got)
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("scans of the missing %s = %d, want 1", skillDir, n)
	}

	writeSkillMD(t, filepath.Join(skillDir, "late"), "late", "Created after startup.")
	got := f.ListSkills()
	if len(got) != 1 || got[0].Name != "late" {
		t.Fatalf("ListSkills after the dir appeared: got %v, want the late skill", got)
	}
	if n := cat.ScansFor(skillDir); n != 2 {
		t.Fatalf("scans of %s after it appeared = %d, want 2", skillDir, n)
	}

	// Watched from the read that found it: a later edit is reported.
	writeSkillMD(t, filepath.Join(skillDir, "late"), "late", "Edited.")
	events.awaitEvent(t, EventSkillsChanged)
}

// TestRefreshSkills_ForcesRediscovery verifies that RefreshSkills bypasses
// the catalog: every call rescans the skill directories and returns the fresh
// descriptors even when no watcher fired — the manual re-discovery path
// behind the Capabilities tab's refresh button. A plain ListSkills in between
// stays cache-served.
func TestRefreshSkills_ForcesRediscovery(t *testing.T) {
	skillDir := t.TempDir()
	writeSkillMD(t, filepath.Join(skillDir, "my-skill"), "my-skill", "A test skill.")
	f, cat, _ := catalogFrontend(t, false, []string{skillDir}, nil)

	if got := f.ListSkills(); len(got) != 1 || got[0].Name != "my-skill" {
		t.Fatalf("ListSkills initial: got %v", got)
	}
	// A plain second ListSkills is served from the catalog.
	if got := f.ListSkills(); len(got) != 1 {
		t.Fatalf("ListSkills cached: got %v", got)
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("expected 1 scan after cached reload, got %d", n)
	}

	// A skill appears on disk (no watcher in this catalog); the plain read
	// stays cached and RefreshSkills must see it.
	writeSkillMD(t, filepath.Join(skillDir, "new-skill"), "new-skill", "Created after startup.")
	fresh := f.RefreshSkills()
	if n := cat.ScansFor(skillDir); n != 2 {
		t.Fatalf("expected RefreshSkills to re-scan (2 scans), got %d", n)
	}
	if len(fresh) != 2 || fresh[1].Name != "new-skill" {
		t.Fatalf("RefreshSkills: got %v", fresh)
	}
	// The re-scan result is cached: the next ListSkills is fresh too, at no
	// further scan.
	if got := f.ListSkills(); len(got) != 2 || got[1].Name != "new-skill" {
		t.Fatalf("ListSkills after refresh: got %v", got)
	}
	if n := cat.ScansFor(skillDir); n != 2 {
		t.Fatalf("expected the refresh result to be cached (still 2 scans), got %d", n)
	}
}

// TestCloseCapabilityWatchers_Idempotent verifies that
// closeCapabilityWatchers can be called multiple times safely and leaves the
// catalog serving correct (uncached) listings afterwards.
func TestCloseCapabilityWatchers_Idempotent(t *testing.T) {
	skillDir := t.TempDir()
	writeSkillMD(t, filepath.Join(skillDir, "my-skill"), "my-skill", "A test skill.")
	f, cat, _ := catalogFrontend(t, true, []string{skillDir}, nil)
	if got := f.ListSkills(); len(got) != 1 || got[0].Name != "my-skill" {
		t.Fatalf("ListSkills before close: got %v", got)
	}

	f.closeCapabilityWatchers()
	f.closeCapabilityWatchers() // must not panic
	if got := f.ListSkills(); len(got) != 1 || got[0].Name != "my-skill" {
		t.Fatalf("ListSkills after close: got %v, want the skill still served", got)
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("scans after close = %d, want 1 (the post-close read is uncached and uncounted)", n)
	}
}

// TestListSkills_DiscoverySet pins the RPC layer's side of the multi-directory
// discovery: ListSkills forwards the workspace's whole discovery set (the
// builder's SkillDirsForWorkspace — project .agents/skills plus the SDD
// framework's declared dirs such as .claude/skills), every directory of the
// set is scanned once, and a project change that alters the set scans the new
// set's project directories without touching the shared ones' count more than
// once per set.
func TestListSkills_DiscoverySet(t *testing.T) {
	wsOne := t.TempDir()
	wsTwo := t.TempDir()
	writeSkillMD(t, filepath.Join(wsOne, ".agents", "skills", "project-skill"), "project-skill", "Project local")
	writeSkillMD(t, filepath.Join(wsOne, ".claude", "skills", "openspec-propose"), "openspec-propose", "Propose a change")
	writeSkillMD(t, filepath.Join(wsTwo, ".agents", "skills", "other-skill"), "other-skill", "Other project")
	globalSkills := t.TempDir()
	writeSkillMD(t, filepath.Join(globalSkills, "global-skill"), "global-skill", "Global")

	f, cat, _ := catalogFrontend(t, false, []string{globalSkills}, nil)
	f.activeProjectPath = wsOne

	got := f.ListSkills()
	if len(got) != 3 {
		t.Fatalf("ListSkills: got %v, want the .agents/skills, .claude/skills and global entries", got)
	}
	oneProjectDir := filepath.Join(wsOne, ".agents", "skills")
	oneFrameworkDir := filepath.Join(wsOne, ".claude", "skills")
	for _, dir := range []string{oneProjectDir, oneFrameworkDir, globalSkills} {
		if n := cat.ScansFor(dir); n != 1 {
			t.Fatalf("scans of %s = %d, want 1", dir, n)
		}
	}
	// Second call is cache-served: same set, no invalidation.
	f.ListSkills()
	if n := cat.ScansFor(oneProjectDir); n != 1 {
		t.Fatalf("expected the second ListSkills to be cached (1 scan), got %d", n)
	}

	// A different project contributes a different set — a new cache entry.
	f.activeProjectPath = wsTwo
	if got := f.ListSkills(); len(got) != 2 {
		t.Fatalf("ListSkills (second project): got %v, want its project skill and the global one", got)
	}
	twoProjectDir := filepath.Join(wsTwo, ".agents", "skills")
	if n := cat.ScansFor(twoProjectDir); n != 1 {
		t.Fatalf("scans of %s = %d, want 1", twoProjectDir, n)
	}
	// Switching back is a cache hit on the first set: nothing is rescanned.
	f.activeProjectPath = wsOne
	f.ListSkills()
	if n := cat.ScansFor(oneProjectDir); n != 1 {
		t.Fatalf("expected switching back to reuse the first set (1 scan), got %d", n)
	}
}

// TestResolveSkillResourcePath_RPCWiring verifies the RPC-level wiring: the
// builder receives the active project's WORKSPACE (the same snapshot ListSkills
// uses — the workspace's full ordered discovery set resolves inside the
// builder) plus the raw (skill, path) arguments, and its result and error are
// propagated verbatim. The catalog resolution itself (precedence, framework
// dirs + SafeResolvePath) is covered by the core builder test
// TestOrchestratorBuilder_ResolveSkillResourcePath.
func TestResolveSkillResourcePath_RPCWiring(t *testing.T) {
	t.Run("no builder", func(t *testing.T) {
		f := &FrontendAPI{emitEvent: func(string, ...any) {}}
		f.seedPublished.Store(true)
		_, err := f.ResolveSkillResourcePath("my-skill", "references/api.md")
		if err == nil {
			t.Fatal("expected an error when the backend is not ready")
		}
	})

	t.Run("with active project", func(t *testing.T) {
		mock := &mockBuilder{resolveSkillResourceRes: "/skills/my-skill/references/api.md"}
		f := &FrontendAPI{emitEvent: func(string, ...any) {}}
		f.seedPublished.Store(true)
		f.builderOverride = mock
		f.activeProjectPath = string(filepath.Separator) + filepath.Join("tmp", "ws")

		got, err := f.ResolveSkillResourcePath("my-skill", "references/api.md")
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if got != "/skills/my-skill/references/api.md" {
			t.Fatalf("result not propagated: %q", got)
		}
		if mock.resolveSkillResourceCalls != 1 {
			t.Fatalf("expected 1 builder call, got %d", mock.resolveSkillResourceCalls)
		}
		if mock.resolveSkillResourceArgs[0] != f.activeProjectPath {
			t.Errorf("workspace = %q, want %q", mock.resolveSkillResourceArgs[0], f.activeProjectPath)
		}
		if mock.resolveSkillResourceArgs[1] != "my-skill" || mock.resolveSkillResourceArgs[2] != "references/api.md" {
			t.Errorf("args = %v, want [workspace my-skill references/api.md]", mock.resolveSkillResourceArgs)
		}
	})

	t.Run("without active project", func(t *testing.T) {
		mock := &mockBuilder{resolveSkillResourceRes: "/global/my-skill/SKILL.md"}
		f := &FrontendAPI{emitEvent: func(string, ...any) {}}
		f.seedPublished.Store(true)
		f.builderOverride = mock

		if _, err := f.ResolveSkillResourcePath("my-skill", "SKILL.md"); err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if mock.resolveSkillResourceArgs[0] != "" {
			t.Errorf("projectSkillDir = %q, want empty", mock.resolveSkillResourceArgs[0])
		}
	})

	t.Run("builder error propagates", func(t *testing.T) {
		wantErr := errors.New(`skill "nope" not found`)
		mock := &mockBuilder{resolveSkillResourceErr: wantErr}
		f := &FrontendAPI{emitEvent: func(string, ...any) {}}
		f.seedPublished.Store(true)
		f.builderOverride = mock

		_, err := f.ResolveSkillResourcePath("nope", "references/api.md")
		if !errors.Is(err, wantErr) {
			t.Fatalf("error = %v, want %v", err, wantErr)
		}
	})
}

// TestCapabilityCatalog_ResolveSkillResourcePathIsCached: the tool-card
// resolver rides the same catalog entry as ListSkills — resolving adds no
// scan of its own once the listing RPC has built the set.
func TestCapabilityCatalog_ResolveSkillResourcePathIsCached(t *testing.T) {
	skillDir := t.TempDir()
	writeSkillMD(t, filepath.Join(skillDir, "my-skill"), "my-skill", "A test skill.")
	f, cat, _ := catalogFrontend(t, false, []string{skillDir}, nil)

	// ListSkills builds the set's entry: one scan.
	if got := f.ListSkills(); len(got) != 1 || got[0].Name != "my-skill" {
		t.Fatalf("ListSkills: got %v", got)
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("scans of %s after ListSkills = %d, want 1", skillDir, n)
	}

	got, err := f.ResolveSkillResourcePath("my-skill", "SKILL.md")
	if err != nil {
		t.Fatalf("ResolveSkillResourcePath: %v", err)
	}
	// The manager resolves through symlink-free paths on macOS temp dirs
	// (/var → /private/var); compare both sides resolved.
	want, err := filepath.EvalSymlinks(filepath.Join(skillDir, "my-skill", "SKILL.md"))
	if err != nil {
		t.Fatalf("EvalSymlinks: %v", err)
	}
	if got != want {
		gotResolved, _ := filepath.EvalSymlinks(got)
		if gotResolved != want {
			t.Fatalf("resolved %q, want %q", got, want)
		}
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("scans of %s after resolve = %d, want still 1 (resolve shares the ListSkills entry)", skillDir, n)
	}

	// A second resolve through the same set entry costs no scan either.
	if _, err := f.ResolveSkillResourcePath("my-skill", "SKILL.md"); err != nil {
		t.Fatalf("second ResolveSkillResourcePath: %v", err)
	}
	if n := cat.ScansFor(skillDir); n != 1 {
		t.Fatalf("scans of %s after a second resolve = %d, want still 1", skillDir, n)
	}
}
