package backend

import (
	"context"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/backend/project"
)

func TestGetSpecsStatus_FollowsActiveSession(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	seedGlobalSkill(t, h.agentDir, "vibespec-check")
	checkoutRoot := filepath.Join(h.project.WorkspacePath, "specs")

	// No sessions yet: the checkout fallback, with no tree.
	status, err := h.api.GetSpecsStatus(h.project.ID, "")
	if err != nil {
		t.Fatalf("GetSpecsStatus (no session): %v", err)
	}
	if status.TreePresent {
		t.Error("TreePresent = true, want false for the checkout fallback without a specs/ tree")
	}
	if status.Root != checkoutRoot {
		t.Errorf("Root = %q, want the checkout %q", status.Root, checkoutRoot)
	}

	// A managed session of the project: its tree carries the specs tree,
	// committed there — invisible to the checkout's HEAD.
	managed := h.api.mustManagedSession(t, "", true, "")
	tree := managed.WorkspaceBinding.WorkspacePath
	writeSpecsTree(t, tree)
	commitPathAtDate(t, tree, "specs", specsADRFixtureDate)
	sessionRoot := filepath.Join(tree, "specs")

	// Precondition: the worktree-only commit is NOT visible from the
	// checkout, so the dated decisions below prove the enrichment ran against
	// the worktree's git context.
	probeCtx, cancel := context.WithTimeout(context.Background(), gitCmdTimeout)
	dates := specsADRDates(probeCtx, nil, h.project.WorkspacePath, []string{"specs/decisions"})
	cancel()
	if len(dates) != 0 {
		t.Fatalf("precondition broken: the checkout's git log sees %v", dates)
	}

	status, err = h.api.GetSpecsStatus(h.project.ID, managed.ID)
	if err != nil {
		t.Fatalf("GetSpecsStatus (managed session): %v", err)
	}
	if !status.TreePresent {
		t.Fatal("TreePresent = false, want true for the session tree's specs/ root")
	}
	if status.Root != sessionRoot {
		t.Fatalf("Root = %q, want the session tree's %q", status.Root, sessionRoot)
	}
	dates = adrDateBySlug(status)
	if len(dates) == 0 {
		t.Fatal("no decision documents in the session tree")
	}
	for slug, date := range dates {
		if date != "2025-06-01" {
			t.Errorf("decision %q date = %q, want 2025-06-01 from the worktree's git context", slug, date)
		}
	}
	assertSDDWireShape(t, status)

	// With a saved worktree pointer, both an empty context and a local session still use checkout.
	local, err := h.manager.CreateSession(h.project.ID, h.project.WorkspacePath)
	if err != nil {
		t.Fatalf("CreateSession (local): %v", err)
	}
	if err := h.store.SaveSession(context.Background(), *local); err != nil {
		t.Fatalf("SaveSession (local): %v", err)
	}
	if err := h.api.SaveProjectActiveSession(h.project.ID, managed.ID); err != nil {
		t.Fatal(err)
	}
	for _, sessionID := range []string{"", local.ID} {
		status, err := h.api.GetSpecsStatus(h.project.ID, sessionID)
		if err != nil {
			t.Fatalf("GetSpecsStatus (checkout context): %v", err)
		}
		if status.TreePresent || status.Root != checkoutRoot {
			t.Errorf("checkout context returned tree_present=%v root=%q, want false and %q", status.TreePresent, status.Root, checkoutRoot)
		}
	}
}

func TestSpecsRPCs_RejectInvalidSessionContext(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	ctx := context.Background()
	id := h.project.ID
	seedGlobalSkill(t, h.agentDir, "vibespec-check")
	writeSpecsTree(t, h.project.WorkspacePath)
	if err := h.api.SetActiveSDD(id, "", "vibespec"); err != nil {
		t.Fatal(err)
	}
	live := h.api.mustManagedSession(t, "", true, "")
	if err := h.api.SaveProjectActiveSession(id, live.ID); err != nil {
		t.Fatal(err)
	}
	archived, err := h.manager.CreateSession(id, h.project.WorkspacePath)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveSession(ctx, *archived); err != nil {
		t.Fatal(err)
	}
	if err := h.store.ArchiveSession(ctx, archived.ID, true); err != nil {
		t.Fatal(err)
	}
	foreignDir := t.TempDir()
	foreign, err := h.api.projectManager.CreateProject("Foreign", foreignDir)
	if err != nil {
		t.Fatal(err)
	}
	other, err := h.manager.CreateSession(foreign.ID, foreignDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveSession(ctx, *other); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, sessionID string }{
		{"foreign", other.ID}, {"unknown", "missing-session"}, {"archived", archived.ID}, {"blank", " "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if status, err := h.api.GetSpecsStatus(id, tc.sessionID); err == nil || status != nil {
				t.Fatalf("GetSpecsStatus = (%+v, %v), want no status and an error", status, err)
			}
			for _, framework := range []string{"vibespec", ""} {
				if err := h.api.SetActiveSDD(id, tc.sessionID, framework); err == nil {
					t.Errorf("SetActiveSDD(%q) accepted invalid session context", framework)
				}
			}
			if saved := h.api.loadActiveSDD(id); saved != "vibespec" {
				t.Errorf("saved framework = %q, want vibespec", saved)
			}
		})
	}
}

// TestGetSpecsStatus_NoProjectNeutralWithLiveManager pins the No-Project
// contract against the LIVE stack: even with a real session manager holding
// sessions of real projects, the pseudo-project yields the neutral
// present=false state without an error — session resolution is never
// consulted for No Project.
func TestGetSpecsStatus_NoProjectNeutralWithLiveManager(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	// A real managed session exists, so the manager is live and resolvable.
	h.api.mustManagedSession(t, "", true, "")
	if err := h.api.projStore.SaveProject(context.Background(), project.ProjectInfo{
		ID:   project.NoProjectID,
		Name: "No Project",
	}); err != nil {
		t.Fatalf("SaveProject (No Project row): %v", err)
	}

	status, err := h.api.GetSpecsStatus(project.NoProjectID, "")
	if err != nil {
		t.Fatalf("GetSpecsStatus (No Project): %v", err)
	}
	if status.Present || status.TreePresent {
		t.Errorf("present=%v tree_present=%v, want the neutral false state", status.Present, status.TreePresent)
	}
	if status.Root != "" {
		t.Errorf("Root = %q, want \"\" for No Project", status.Root)
	}
	if status.Documents == nil || len(status.Documents) != 0 {
		t.Errorf("Documents = %v, want a non-nil empty slice", status.Documents)
	}
	if status.Findings == nil || len(status.Findings) != 0 {
		t.Errorf("Findings = %v, want a non-nil empty slice", status.Findings)
	}
	if status.Counts.FindingsByKind == nil || len(status.Counts.FindingsByKind) != 0 {
		t.Errorf("Counts.FindingsByKind = %v, want a non-nil empty map", status.Counts.FindingsByKind)
	}
	assertSDDWireShape(t, status)
}
