package backend

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/project"
)

func TestSDDSelection_MultipleConfirmedFormats(t *testing.T) {
	const id = "proj-1"
	api, workspaces, agentDir := sddTestFrontend(t, project.ProjectInfo{ID: id, Name: "P"})
	ws := workspaces[id]
	seedGlobalSkill(t, agentDir, "vibespec-check")
	seedGlobalSkill(t, agentDir, "speckit-specify")
	seedProjectSkill(t, ws, "openspec-propose")
	seedProjectSkill(t, ws, "openspec-apply-change")
	// Persist a choice while there is no signature to contradict it.
	if err := api.SetActiveSDD(id, "", "openspec"); err != nil {
		t.Fatal(err)
	}
	writeSpecsTree(t, ws)
	writeSpecsFile(t, ws, "specs/001-feature/spec.md", "# Feature\n")
	writeSpecsFile(t, ws, ".specify/memory/constitution.md", "# Constitution\n")

	status := assertSDDSelection(t, api, id, "", "vibespec", true, "vibespec", "spec-kit")
	if got := detectedIDs(status); !slices.Equal(got, []string{"openspec", "spec-kit", "vibespec"}) {
		t.Errorf("detected = %v, want all three installed frameworks", got)
	}
	if got := api.loadActiveSDD(id); got != "openspec" {
		t.Errorf("stored selection = %q, want openspec preserved", got)
	}
	if err := api.SetActiveSDD(id, "", "spec-kit"); err != nil {
		t.Fatal(err)
	}
	assertSDDSelection(t, api, id, "", "spec-kit", false, "vibespec", "spec-kit")
	if err := api.SetActiveSDD(id, "", ""); err != nil {
		t.Fatal(err)
	}
	assertSDDSelection(t, api, id, "", "vibespec", true, "vibespec", "spec-kit")

	// The first OpenSpec change is selectable even before any spec is archived.
	writeSpecsFile(t, ws, "openspec/changes/feature/proposal.md", "# First change\n")
	assertSDDSelection(t, api, id, "", "openspec", true, "openspec", "vibespec", "spec-kit")
}

func TestSDDSelection_ConfirmedFormatWithoutSkills(t *testing.T) {
	const id = "proj-1"
	api, workspaces, agentDir := sddTestFrontend(t, project.ProjectInfo{ID: id, Name: "P"})
	writeSpecsFile(t, workspaces[id], "openspec/changes/feature/proposal.md", "# First change\n")

	status := assertSDDSelection(t, api, id, "", "", false)
	if status.Present || len(status.Detected) != 0 {
		t.Fatalf("signature without skills must not make Specs visible: %+v", status)
	}
	seedGlobalSkill(t, agentDir, "vibespec-check")
	status = assertSDDSelection(t, api, id, "", "", false)
	if !status.Present || !slices.Equal(detectedIDs(status), []string{"vibespec"}) {
		t.Fatalf("unrelated skills must still make Specs visible: %+v", status)
	}
	if status.Active != nil || status.TreePresent || status.Root != "" || len(status.Actions) != 0 || len(status.Documents) != 0 {
		t.Errorf("status parsed or offered actions from an unrelated framework: %+v", status)
	}
	warnings := strings.Join(status.Warnings, "\n")
	if !strings.Contains(warnings, `format "openspec" is confirmed`) || !strings.Contains(warnings, "skills are not installed") {
		t.Errorf("missing skill warning: %v", status.Warnings)
	}
	for _, fw := range []string{"vibespec", "openspec"} {
		if err := api.SetActiveSDD(id, "", fw); err == nil {
			t.Errorf("SetActiveSDD accepted %q with no selectable format", fw)
		}
	}
	if err := api.SetActiveSDD(id, "", ""); err != nil {
		t.Errorf("SetActiveSDD(clear) with no selectable format: %v", err)
	}
	assertSDDWireShape(t, status)
}

func TestSDDSelection_FollowsActiveWorktree(t *testing.T) {
	h := newWTHarness(t, wtFactory())
	id, checkout := h.project.ID, h.project.WorkspacePath
	seedGlobalSkill(t, h.agentDir, "vibespec-check")
	seedGlobalSkill(t, h.agentDir, "openspec-propose")
	seedGlobalSkill(t, h.agentDir, "openspec-apply-change")
	writeSpecsTree(t, checkout)
	assertSDDSelection(t, h.api, id, "", "vibespec", false, "vibespec")
	if err := h.api.SetActiveSDD(id, "", "vibespec"); err != nil {
		t.Fatal(err)
	}

	managed := h.api.mustManagedSession(t, "", true, "")
	ws := managed.WorkspaceBinding.WorkspacePath
	writeSpecsFile(t, ws, "openspec/specs/feature/spec.md", "# Feature\n")
	if err := h.api.SaveProjectActiveSession(id, managed.ID); err != nil {
		t.Fatal(err)
	}
	status := assertSDDSelection(t, h.api, id, managed.ID, "openspec", false, "openspec")
	if status.Workspace != ws || !strings.Contains(strings.Join(status.Warnings, "\n"), `"vibespec" does not match`) {
		t.Errorf("want worktree and warning for incompatible saved choice: %+v", status)
	}
	if err := h.api.SetActiveSDD(id, managed.ID, "vibespec"); err == nil {
		t.Error("SetActiveSDD accepted a framework confirmed only in the checkout")
	}
	local, err := h.manager.CreateSession(id, checkout)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.store.SaveSession(context.Background(), *local); err != nil {
		t.Fatal(err)
	}
	if err := h.api.SaveProjectActiveSession(id, local.ID); err != nil {
		t.Fatal(err)
	}
	status = assertSDDSelection(t, h.api, id, local.ID, "vibespec", false, "vibespec")
	if status.Workspace != checkout || len(status.Warnings) != 0 || h.api.loadActiveSDD(id) != "vibespec" {
		t.Errorf("want checkout and restored selection: %+v", status)
	}
}

func assertSDDSelection(t *testing.T, api *FrontendAPI, projectID, sessionID, active string, selector bool, selectable ...string) *SpecsStatusDTO {
	t.Helper()
	status, err := api.GetSpecsStatus(projectID, sessionID)
	if err != nil {
		t.Fatal(err)
	}
	if status.ActiveID != active || status.SelectorNeeded != selector || !slices.Equal(status.SelectableIDs, selectable) {
		t.Fatalf("active=%q selector=%v selectable=%v, want %q %v %v (warnings: %v)",
			status.ActiveID, status.SelectorNeeded, status.SelectableIDs, active, selector, selectable, status.Warnings)
	}
	return status
}
