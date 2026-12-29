package core

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/v0lka/fl1nt/skills"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// skillsRootsAbsDir returns a host-absolute directory (t.TempDir is absolute
// on every CI platform; a literal "/x" is not on Windows).
func skillsRootsAbsDir(t *testing.T) string {
	t.Helper()
	return t.TempDir()
}

// skillsRootsSkill builds a minimal skill pinned to a directory.
func skillsRootsSkill(name, dir string) *skills.Skill {
	return &skills.Skill{Metadata: skills.SkillMetadata{Name: name}, DirPath: dir}
}

// skillsRootsCount counts occurrences of want in a root slice.
func skillsRootsCount(roots []string, want string) int {
	n := 0
	for _, r := range roots {
		if r == want {
			n++
		}
	}
	return n
}

// TestWithSkillResourceRoots_Defaults covers the gate's absence-means-enabled
// contract: a context that never wrote the gate (every context derived from
// the task context — subagents, E2S, the verifier — before any config
// threading) stays enabled; only an explicit false disables it.
func TestWithSkillResourceRoots_Defaults(t *testing.T) {
	if !skillResourceRootsAllowed(context.Background()) {
		t.Error("absent gate: skillResourceRootsAllowed = false, want true")
	}
	if !skillResourceRootsAllowed(WithSkillResourceRoots(context.Background(), true)) {
		t.Error("explicit true: skillResourceRootsAllowed = false, want true")
	}
	if skillResourceRootsAllowed(WithSkillResourceRoots(context.Background(), false)) {
		t.Error("explicit false: skillResourceRootsAllowed = true, want false")
	}
}

// TestAttachActiveSkills_AddsSkillDirsAsAllowedRoots covers the gate-on path
// (both the absence default and an explicit true): every absolute skill
// directory joins the allowed roots, the pre-existing roots (work
// directories, implicit temp roots) survive, and the ActiveSkills carrier is
// attached by reference.
func TestAttachActiveSkills_AddsSkillDirsAsAllowedRoots(t *testing.T) {
	workRoot, tempRoot := skillsRootsAbsDir(t), skillsRootsAbsDir(t)
	skillA, skillB := skillsRootsAbsDir(t), skillsRootsAbsDir(t)
	as := &ActiveSkills{Skills: []*skills.Skill{
		skillsRootsSkill("alpha", skillA),
		skillsRootsSkill("beta", skillB),
	}}

	for name, gate := range map[string]func(context.Context) context.Context{
		"default":     func(c context.Context) context.Context { return c },
		"explicit-on": func(c context.Context) context.Context { return WithSkillResourceRoots(c, true) },
	} {
		t.Run(name, func(t *testing.T) {
			ctx := sdktools.WithAllowedRoots(context.Background(), []string{workRoot, tempRoot})
			ctx = gate(ctx)
			ctx = attachActiveSkills(ctx, as)

			roots := sdktools.AllowedRootsFrom(ctx)
			if skillsRootsCount(roots, skillA) != 1 || skillsRootsCount(roots, skillB) != 1 {
				t.Errorf("roots = %v, want exactly one entry each for %q and %q", roots, skillA, skillB)
			}
			if skillsRootsCount(roots, workRoot) != 1 || skillsRootsCount(roots, tempRoot) != 1 {
				t.Errorf("roots = %v, want existing roots %q and %q preserved", roots, workRoot, tempRoot)
			}
			if len(roots) != 4 {
				t.Errorf("len(roots) = %d, want 4 (two existing + two skill dirs)", len(roots))
			}
			if got := ActiveSkillsFromContext(ctx); got != as {
				t.Errorf("ActiveSkillsFromContext = %v, want the attached instance by reference", got)
			}
		})
	}
}

// TestAttachActiveSkills_GateDisabledSkipsRootExtension covers the
// skills.allow_resource_roots = off path: skill directories never join the
// roots (the existing root set is untouched), while the skills themselves
// still attach — the gate governs only the containment-root extension.
func TestAttachActiveSkills_GateDisabledSkipsRootExtension(t *testing.T) {
	workRoot, skillDir := skillsRootsAbsDir(t), skillsRootsAbsDir(t)
	as := &ActiveSkills{Skills: []*skills.Skill{skillsRootsSkill("alpha", skillDir)}}

	ctx := sdktools.WithAllowedRoots(context.Background(), []string{workRoot})
	ctx = WithSkillResourceRoots(ctx, false)
	ctx = attachActiveSkills(ctx, as)

	roots := sdktools.AllowedRootsFrom(ctx)
	if skillsRootsCount(roots, skillDir) != 0 {
		t.Errorf("roots = %v, want no entry for the skill dir %q with the gate off", roots, skillDir)
	}
	if skillsRootsCount(roots, workRoot) != 1 || len(roots) != 1 {
		t.Errorf("roots = %v, want the existing root %q alone", roots, workRoot)
	}
	if got := ActiveSkillsFromContext(ctx); got != as {
		t.Errorf("ActiveSkillsFromContext = %v, want the attached instance (the gate must not block skill attachment)", got)
	}
}

// TestAttachActiveSkills_DeduplicatesRoots covers dedup against the existing
// root set and within the skill list: a skill directory already allowed (or
// shared by two skills) is appended exactly once.
func TestAttachActiveSkills_DeduplicatesRoots(t *testing.T) {
	sharedDir := skillsRootsAbsDir(t)
	otherDir := skillsRootsAbsDir(t)
	as := &ActiveSkills{Skills: []*skills.Skill{
		skillsRootsSkill("alpha", sharedDir),
		skillsRootsSkill("beta", sharedDir),
		skillsRootsSkill("gamma", otherDir),
	}}

	ctx := sdktools.WithAllowedRoots(context.Background(), []string{sharedDir})
	ctx = attachActiveSkills(ctx, as)

	roots := sdktools.AllowedRootsFrom(ctx)
	if skillsRootsCount(roots, sharedDir) != 1 {
		t.Errorf("roots = %v, want %q exactly once (dedup against existing roots and within the skill set)", roots, sharedDir)
	}
	if skillsRootsCount(roots, otherDir) != 1 {
		t.Errorf("roots = %v, want %q exactly once", roots, otherDir)
	}
}

// TestAttachActiveSkills_NonAbsoluteDirSkipped covers the containment-root
// contract: allowed roots must be absolute, so a skill carrying a relative
// DirPath is skipped without failing the call or blocking the other skills.
func TestAttachActiveSkills_NonAbsoluteDirSkipped(t *testing.T) {
	absDir := skillsRootsAbsDir(t)
	as := &ActiveSkills{Skills: []*skills.Skill{
		skillsRootsSkill("relative", filepath.Join("relative", "skill-dir")),
		skillsRootsSkill("absolute", absDir),
	}}

	ctx := attachActiveSkills(context.Background(), as)

	roots := sdktools.AllowedRootsFrom(ctx)
	if skillsRootsCount(roots, absDir) != 1 {
		t.Errorf("roots = %v, want the absolute skill dir %q", roots, absDir)
	}
	if len(roots) != 1 {
		t.Errorf("len(roots) = %d, want 1 (the relative DirPath is skipped), roots = %v", len(roots), roots)
	}
	if got := ActiveSkillsFromContext(ctx); got != as {
		t.Errorf("ActiveSkillsFromContext = %v, want the attached instance", got)
	}
}

// TestAttachActiveSkills_Idempotent covers repeated application — the
// activeSkillsToolExec decorator re-attaches on every tool call: a second
// attachActiveSkills adds no duplicates and keeps the root set stable.
func TestAttachActiveSkills_Idempotent(t *testing.T) {
	workRoot, skillDir := skillsRootsAbsDir(t), skillsRootsAbsDir(t)
	as := &ActiveSkills{Skills: []*skills.Skill{skillsRootsSkill("alpha", skillDir)}}

	ctx := sdktools.WithAllowedRoots(context.Background(), []string{workRoot})
	ctx = attachActiveSkills(ctx, as)
	ctx = attachActiveSkills(ctx, as)

	roots := sdktools.AllowedRootsFrom(ctx)
	if skillsRootsCount(roots, skillDir) != 1 {
		t.Errorf("roots = %v, want %q exactly once after two attachments", roots, skillDir)
	}
	if len(roots) != 2 {
		t.Errorf("len(roots) = %d, want 2 (existing root + skill dir), roots = %v", len(roots), roots)
	}
}

// TestAttachActiveSkills_NilAndEmptyNoOp covers the guard clauses: a nil
// ActiveSkills (the E2S attach passes nil for a request without skills)
// returns the input context unchanged, and an empty skill set attaches the
// carrier without touching the roots — no empty root slice where there was
// none.
func TestAttachActiveSkills_NilAndEmptyNoOp(t *testing.T) {
	ctx := context.Background()
	if got := attachActiveSkills(ctx, nil); got != ctx {
		t.Error("nil ActiveSkills: context changed, want the input context unchanged")
	}
	if got := ActiveSkillsFromContext(attachActiveSkills(ctx, nil)); got != nil {
		t.Errorf("nil ActiveSkills: ActiveSkillsFromContext = %v, want nil", got)
	}

	got := attachActiveSkills(ctx, &ActiveSkills{})
	if roots := sdktools.AllowedRootsFrom(got); roots != nil {
		t.Errorf("empty skill set: AllowedRootsFrom = %v, want nil (no root rewrite)", roots)
	}
	if active := ActiveSkillsFromContext(got); active == nil {
		t.Error("empty skill set: ActiveSkillsFromContext = nil, want the attached instance")
	}
}
