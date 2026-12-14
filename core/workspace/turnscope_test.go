package workspace

// Change-scope probe tests: the git half of the goal loop's per-turn scope
// against real repositories — the three detection scenarios (new file,
// tracked-file modification, repeated modification of an already-dirty file),
// the non-git degradation, and the pure diff rules.

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/internal/gittest"
)

// TestGitScopeProbe_DetectsTurnChanges is the temporary-git-repo acceptance
// test: a turn that creates a new untracked file, modifies a clean tracked
// file, and re-modifies a file that was ALREADY dirty before the turn — all
// three must be detected by Snapshot×Changed, while an already-dirty file
// the turn never touches stays unreported.
func TestGitScopeProbe_DetectsTurnChanges(t *testing.T) {
	isolateHome(t)
	repo := gittest.InitRepo(t, filepath.Join(t.TempDir(), "repo"), "file base\n")
	// A clean tracked file the turn will modify, and a second tracked file
	// that will be already-dirty (and untouched) before the turn.
	repo.Write(t, "clean.txt", "clean base\n")
	repo.Write(t, "control.txt", "control base\n")
	repo.Git(t, "add", ".")
	repo.Git(t, "commit", "-m", "seed tracked files")

	// Pre-turn state: file.txt becomes already-dirty, control.txt too — the
	// control must survive the diff untouched.
	repo.Write(t, "file.txt", "dirty one\n")
	repo.Write(t, "control.txt", "control dirty\n")

	ctx := context.Background()
	probe := NewGoalGitScopeProbe()
	before, ok := probe.Snapshot(ctx, repo.Root)
	if !ok {
		t.Fatalf("Snapshot(before) ok = false, want true (a real repository)")
	}
	beforeDirty := before.Files[filepath.Join(repo.Root, "file.txt")]
	if beforeDirty.Hash == "" {
		t.Fatalf("before-snapshot hash of the already-dirty file.txt is empty, want a content hash (the re-modification detector needs it)")
	}
	if _, seen := before.Files[filepath.Join(repo.Root, "clean.txt")]; seen {
		t.Fatalf("before-snapshot lists clean.txt, want it absent (it was clean)")
	}

	// --- the turn ---
	repo.Write(t, "new.txt", "brand new file\n")                   // new untracked file
	repo.Write(t, "clean.txt", "clean modified with more bytes\n") // modification of a tracked file
	repo.Write(t, "file.txt", "dirty two with even more bytes\n")  // repeated modification of an already-dirty file

	after, ok := probe.Snapshot(ctx, repo.Root)
	if !ok {
		t.Fatalf("Snapshot(after) ok = false, want true")
	}
	changed := probe.Changed(before, after)
	changedSet := make(map[string]struct{}, len(changed))
	for _, p := range changed {
		changedSet[p] = struct{}{}
	}

	for _, name := range []string{"new.txt", "clean.txt", "file.txt"} {
		abs := filepath.Join(repo.Root, name)
		if _, detected := changedSet[abs]; !detected {
			t.Errorf("%s was not detected as touched by the turn (changed = %v)", name, changed)
		}
	}
	if _, detected := changedSet[filepath.Join(repo.Root, "control.txt")]; detected {
		t.Errorf("control.txt (dirty before, untouched by the turn) reported as touched — same-status, same-hash files must stay unreported")
	}
}

// TestGitScopeProbe_NonGitDir — the degradation contract: no repository (or
// empty root) yields ok=false, so the caller's scope falls back to the tool
// trace.
func TestGitScopeProbe_NonGitDir(t *testing.T) {
	probe := NewGoalGitScopeProbe()
	if snap, ok := probe.Snapshot(context.Background(), gittest.TempDir(t)); ok {
		t.Errorf("Snapshot(non-git dir) ok = true, want false (snap = %+v)", snap)
	}
	if snap, ok := probe.Snapshot(context.Background(), ""); ok {
		t.Errorf("Snapshot(empty root) ok = true, want false (snap = %+v)", snap)
	}
}

// TestGitScopeProbe_Changed pins the pure diff rules over synthetic
// snapshots: newly dirty, status transition, hash change (the re-modified
// case), dirty-state disappearance (reverted/committed), both-unknown hashes
// staying unreported, and one-side-unknown hashes reporting (the
// conservative direction).
func TestGitScopeProbe_Changed(t *testing.T) {
	probe := NewGoalGitScopeProbe()
	abs := func(name string) string { return "/ws/" + name }
	before := core.GoalGitSnapshot{Files: map[string]core.GoalGitFileState{
		abs("re-modified.txt"):   {IndexStatus: "", WorkTreeStatus: "M", Hash: "h1"},
		abs("status-moved.txt"):  {IndexStatus: "", WorkTreeStatus: "M", Hash: "h2"},
		abs("gone-dirty.txt"):    {IndexStatus: "A", WorkTreeStatus: "", Hash: "h3"},
		abs("unknown-both.txt"):  {IndexStatus: "", WorkTreeStatus: "M", Hash: ""},
		abs("unknown-after.txt"): {IndexStatus: "", WorkTreeStatus: "M", Hash: "h4"},
	}}
	after := core.GoalGitSnapshot{Files: map[string]core.GoalGitFileState{
		abs("re-modified.txt"):   {IndexStatus: "", WorkTreeStatus: "M", Hash: "h1b"},
		abs("status-moved.txt"):  {IndexStatus: "M", WorkTreeStatus: "M", Hash: "h2"},
		abs("unknown-both.txt"):  {IndexStatus: "", WorkTreeStatus: "M", Hash: ""},
		abs("unknown-after.txt"): {IndexStatus: "", WorkTreeStatus: "M", Hash: ""},
		abs("created.txt"):       {IndexStatus: "?", WorkTreeStatus: "?", Hash: "h5"},
	}}

	changed := probe.Changed(before, after)
	set := make(map[string]struct{}, len(changed))
	for _, p := range changed {
		set[p] = struct{}{}
	}
	want := []string{
		abs("re-modified.txt"),   // hash moved under an unchanged status
		abs("status-moved.txt"),  // porcelain axis changed
		abs("gone-dirty.txt"),    // dirty state disappeared
		abs("unknown-after.txt"), // hash known before, unknown after — conservative
		abs("created.txt"),       // newly dirty
	}
	for _, p := range want {
		if _, detected := set[p]; !detected {
			t.Errorf("Changed missed %q (changed = %v)", p, changed)
		}
	}
	if _, detected := set[abs("unknown-both.txt")]; detected {
		t.Errorf("Changed reported %q, want unreported (hash unknown on both sides, status unchanged)", abs("unknown-both.txt"))
	}
	if len(set) != len(want) {
		t.Errorf("Changed = %v, want exactly %v", changed, want)
	}
}
