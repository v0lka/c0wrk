package session

import (
	"context"
	"testing"

	"github.com/v0lka/c0wrk/core"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// TestInjectSkillResourceRoots covers the skills.allow_resource_roots gate at
// the task-context build seam (both taskCtx sites call this injector next to
// injectWorkDirectories): an unwired manager — nil, the test default — keeps
// the context absence = enabled default; an explicit true/false threads
// through core.WithSkillResourceRoots; a nil reset restores the absence
// posture. The value is read back through core's exported twin
// (SkillResourceRootsAllowed).
func TestInjectSkillResourceRoots(t *testing.T) {
	base := context.Background()
	m, _, _ := testManager(t)

	if !core.SkillResourceRootsAllowed(m.injectSkillResourceRoots(base)) {
		t.Error("unwired manager: gate = false, want the default-on posture (context absence)")
	}

	falseV := false
	m.SetSkillResourceRoots(&falseV)
	if core.SkillResourceRootsAllowed(m.injectSkillResourceRoots(base)) {
		t.Error("explicit false: gate = true, want false (confirmation-gated skill reads)")
	}

	trueV := true
	m.SetSkillResourceRoots(&trueV)
	if !core.SkillResourceRootsAllowed(m.injectSkillResourceRoots(base)) {
		t.Error("explicit true: gate = false, want true")
	}

	// Resetting to nil restores the absence posture.
	m.SetSkillResourceRoots(nil)
	if !core.SkillResourceRootsAllowed(m.injectSkillResourceRoots(base)) {
		t.Error("nil after a set value: gate = false, want the default-on posture")
	}
}

// TestInjectSkillResourceRoots_PreservesAllowedRoots pins the call-site
// order at both taskCtx builds: the gate rides on top of the allowed roots
// (orthogonal context keys), so threading it after injectWorkDirectories
// never narrows the containment roots already installed — a disabled gate
// removes only the skill-directory extension core would otherwise add.
func TestInjectSkillResourceRoots_PreservesAllowedRoots(t *testing.T) {
	m, _, _ := testManager(t)
	falseV := false
	m.SetSkillResourceRoots(&falseV)

	workRoot := t.TempDir()
	ctx := sdktools.WithAllowedRoots(context.Background(), []string{workRoot})
	ctx = m.injectSkillResourceRoots(ctx)

	roots := sdktools.AllowedRootsFrom(ctx)
	if len(roots) != 1 || roots[0] != workRoot {
		t.Errorf("allowed roots = %v, want exactly the pre-injected %q", roots, workRoot)
	}
	if core.SkillResourceRootsAllowed(ctx) {
		t.Error("explicit false: gate = true, want false")
	}
}
