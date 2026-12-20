package backend

// Case-aliased path spellings: on a case-insensitive filesystem (macOS
// APFS, Windows NTFS) a directory keeps the letter case it was created with
// while every other casing resolves to it, and filepath.EvalSymlinks
// preserves the CALLER's spelling. The user registers "…/Flawgate"; git
// reports "…/flawgate" in worktree listings and .git pointers; the two
// strings name one directory. These tests pin that the vector routing, the
// git trust inheritance, and the Git-panel focus all compare LOCATIONS, not
// spellings — the exact defects reported on a project whose registered row
// kept the user's casing. See backend/vector_roots.go (canonicalRoot,
// pickRootProject), backend/frontend_api_git_focus.go (SetGitPanelFocus,
// ListProjectWorktrees), backend/frontend_api_gitconfig_risk.go
// (trustEntryMatchesPath) and core/gittrust (registryKey).

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core/gittrust"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/core/workspace"
	"github.com/v0lka/c0wrk/internal/gittest"
	"github.com/v0lka/fl1nt/pathutil"
)

// skipUnlessCaseInsensitiveFS skips a scenario that needs two letter-case
// spellings of one directory to resolve to the same entry.
func skipUnlessCaseInsensitiveFS(t *testing.T) {
	t.Helper()
	if !pathutil.DetectCaseInsensitive(t.TempDir()) {
		t.Skip("filesystem is case-sensitive: a differently-cased spelling denotes a different directory here")
	}
}

// caseAliasOf returns a different-case spelling of path's LAST component
// (the parent chain stays as given) — on a case-insensitive filesystem the
// result names the same on-disk entry.
func caseAliasOf(t *testing.T, path string) string {
	t.Helper()
	dir, base := filepath.Split(path)
	alias := swapASCIICase(base)
	if alias == base {
		t.Fatalf("caseAliasOf(%q): the last component has no letter to re-case", path)
	}
	return filepath.Join(dir, alias)
}

// swapASCIICase inverts every ASCII letter in s.
func swapASCIICase(s string) string {
	b := []byte(s)
	for i, c := range b {
		switch {
		case c >= 'a' && c <= 'z':
			b[i] = c - 'a' + 'A'
		case c >= 'A' && c <= 'Z':
			b[i] = c + 'a' - 'A'
		}
	}
	return string(b)
}

// TestVectorRoots_CaseAliasedLegacyRowRoutesToProject pins the routing half
// of bug 1 against the data a real installation carries: a project row
// registered in the user's casing ("…/Flawgate") while git and the Git
// panel's own listing hand over the on-disk casing ("…/flawgate"). Both
// spellings must route to that one project — the checkout directly, and a
// managed worktree through the container whose marker names the other
// spelling — and share ONE registry key (a second manager over the same
// storage is what the one canonical key prevents).
func TestVectorRoots_CaseAliasedLegacyRowRoutesToProject(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	h := newVectorWorktreeHarness(t)
	ctx := context.Background()

	onDisk := h.proj.WorkspacePath // CreateProject stored the on-disk casing
	legacySpelled := caseAliasOf(t, onDisk)
	// Model the legacy row: stored before registration re-spelled letter
	// case, and cached in the Git-panel seams' active-project slot.
	legacy := *h.proj
	legacy.WorkspacePath = legacySpelled
	if err := h.api.projStore.SaveProject(ctx, legacy); err != nil {
		t.Fatalf("save the legacy-spelled project row: %v", err)
	}
	h.api.activeProjectMu.Lock()
	h.api.activeProjectPath = legacySpelled
	h.api.activeProjectMu.Unlock()

	// git's spelling of the checkout routes to the legacy row's project.
	projectID, storage, cache, err := h.api.resolveRootPlan(ctx, onDisk)
	if err != nil {
		t.Fatalf("resolveRootPlan(on-disk spelling %q): %v", onDisk, err)
	}
	if projectID != h.proj.ID {
		t.Fatalf("on-disk spelling routed to project %q, want %q", projectID, h.proj.ID)
	}
	if want := config.ProjectVectorIndexPath(h.agentDir, h.proj.ID); storage != want {
		t.Errorf("storage = %q, want the project store %q", storage, want)
	}
	if want := config.ProjectEmbeddingCachePath(h.agentDir, h.proj.ID); cache != want {
		t.Errorf("cache = %q, want the project cache %q", cache, want)
	}

	// The registered spelling routes to the same project and the SAME
	// manager — one registry key for both spellings.
	mgr, err := h.roots.ManagerForRoot(ctx, onDisk)
	if err != nil {
		t.Fatalf("ManagerForRoot(on-disk spelling): %v", err)
	}
	if state := mgr.GetIndexStatus().State; state == vectorindex.IndexStateUnavailable {
		t.Fatalf("manager for the on-disk spelling reports unavailable: %+v", mgr.GetIndexStatus())
	}
	waitForVectorBranch(t, mgr, "main")
	legacyMgr, err := h.roots.ManagerForRoot(ctx, legacySpelled)
	if err != nil {
		t.Fatalf("ManagerForRoot(legacy spelling %q): %v", legacySpelled, err)
	}
	if legacyMgr != mgr {
		t.Error("the two spellings must resolve to ONE manager")
	}
	if got := h.roots.liveRootsForTest(); got != 1 {
		t.Errorf("live roots = %d, want 1 (a case alias must not fork a second manager)", got)
	}

	// A managed worktree of the legacy-spelled checkout still belongs to
	// the project: Pass 2 recognizes the container whose marker carries the
	// registered spelling while the root arrives in git's.
	tree := h.addManagedWorktree(t, "s-case", "feature-case")
	treeID, treeStorage, _, err := h.api.resolveRootPlan(ctx, tree)
	if err != nil {
		t.Fatalf("resolveRootPlan(managed tree %q): %v", tree, err)
	}
	if treeID != h.proj.ID {
		t.Fatalf("managed tree routed to project %q, want %q", treeID, h.proj.ID)
	}
	if want := config.ProjectVectorIndexPath(h.agentDir, h.proj.ID); treeStorage != want {
		t.Errorf("managed tree storage = %q, want the shared project store %q", treeStorage, want)
	}
}

// TestTrustGitRepo_CaseAliasedRootCoversWorktreeWithoutDuplicate pins bug 2
// end to end: a trust decision recorded under ONE spelling of the
// repository root is inherited by a linked worktree whose .git pointer and
// listing carry the OTHER spelling — the backend trust list (commit gate)
// and the spawn registry both — re-trusting from the worktree adds no
// duplicate record, and a drift eviction arriving in the second spelling
// removes the entry the first one registered (no zombie key). Lookup is not
// the whole story: the semantic fingerprint recorded in the user's casing
// is the one a scan in git's casing reproduces, and real git operations
// arriving in the second spelling (the checkout and the worktree) spawn
// RAW with the production drift handler wired — no eviction, no risk event.
func TestTrustGitRepo_CaseAliasedRootCoversWorktreeWithoutDuplicate(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	gittrust.Clear()
	gittrust.SetDriftHandler(nil)
	t.Cleanup(func() {
		gittrust.SetDriftHandler(nil)
		gittrust.Clear()
	})

	root := filepath.Join(gittest.TempDir(t), "Flawgate")
	repo := gittest.InitRepo(t, root, "hello\n")
	wt := filepath.Join(gittest.TempDir(t), "wt")
	repo.Git(t, "worktree", "add", wt, "-b", "wtbranch")

	f, _, _ := newTestAPI(t)
	// Trust under the alias of the on-disk root: the form a user's own
	// casing (or any tool's) may carry, deliberately NOT git's spelling.
	aliased := caseAliasOf(t, repo.Root)
	if err := f.TrustGitRepo(aliased); err != nil {
		t.Fatalf("TrustGitRepo(%q): %v", aliased, err)
	}
	if got := f.GetTrustedGitRepos(); len(got) != 1 {
		t.Fatalf("trusted repos after one trust = %v, want exactly one record", got)
	}

	// The worktree (git's spelling through its .git pointer) inherits.
	if !f.gitRepoTrusted(wt) {
		t.Fatal("gitRepoTrusted(worktree) = false — the commit gate must honor the trust recorded under the other spelling")
	}
	if !f.gitRepoTrusted(repo.Root) {
		t.Fatal("gitRepoTrusted(on-disk root) = false — the entry denotes this repository")
	}
	if !gittrust.IsTrusted(repo.Root) {
		t.Fatal("the spawn registry must honor the trust under the on-disk root")
	}
	if !trustReachableFrom(wt) {
		t.Fatal("no trust probe path of the worktree resolves to a registry entry — the spawn layer would harden every git call from it")
	}

	// Re-trusting from the worktree — the Commit-withheld dialog's Trust
	// action — must find the existing record, not append a second spelling.
	if err := f.TrustGitRepo(wt); err != nil {
		t.Fatalf("TrustGitRepo(worktree): %v", err)
	}
	if got := f.GetTrustedGitRepos(); len(got) != 1 {
		t.Fatalf("trusted repos after re-trusting from the worktree = %v, want still exactly one record", got)
	}

	// The identity comparison behind the lookup, not the lookup alone: the
	// registry finds the entry from either spelling because its key is
	// canonical, but the spawn layer's recheck rescans in the ARRIVING
	// spelling, so the fingerprint recorded under the user's casing must be
	// the one a scan in git's casing reproduces. The path-free semantic
	// fingerprint is what makes that hold; a path-bearing identity read the
	// spelling difference as drift on the first cross-spelling operation
	// (the report: trust granted, then revoked by the next git operation).
	stored, ok := gittrust.SemanticFingerprint(aliased)
	if !ok || stored == "" {
		t.Fatalf("the registry entry registered under %q carries no semantic fingerprint", aliased)
	}
	for _, spelling := range []string{aliased, repo.Root} {
		info, err := workspace.ScanGitConfig(spelling)
		if err != nil {
			t.Fatalf("ScanGitConfig(%q): %v", spelling, err)
		}
		info.ResolveIncludes()
		if got := info.SemanticFingerprint(); got != stored {
			t.Errorf("the semantic fingerprint scanned under %q = %s, want the recorded %s — the spawn recheck would read this as drift", spelling, got, stored)
		}
	}

	// The end-to-end half, with the production drift handler wired: git
	// operations arriving in git's spelling — the main checkout and the
	// linked worktree — run RAW under the trust recorded in the user's
	// casing, the registry entry and the config record survive, and no
	// spawn-drift risk event fires.
	gittrust.SetDriftHandler(f.onGitTrustDrift)
	rec := newRiskRecorder(t, f)
	for _, spawn := range []string{repo.Root, wt} {
		cmd, err := workspace.GitCmdInRepo(context.Background(), spawn, "status", "--porcelain")
		if err != nil {
			t.Fatalf("GitCmdInRepo(spawn under %q): %v", spawn, err)
		}
		if want := []string{"git", "status", "--porcelain"}; !slices.Equal(cmd.Args, want) {
			t.Errorf("argv for a spawn under %q = %q, want raw %q — the other spelling's trust must not read as drift", spawn, cmd.Args, want)
		}
		if slices.Contains(cmd.Env, "GIT_EDITOR=true") {
			t.Errorf("the spawn under %q carries the hardened GIT_EDITOR pin: %q", spawn, cmd.Env)
		}
	}
	if rec.fired {
		t.Errorf("a spawn under the other spelling emitted %s (source %q, reason %q) — a path spelling must not revoke the trust as drift", EventGitConfigRisk, rec.data.Source, rec.data.Reason)
	}
	if !gittrust.IsTrusted(aliased) || !gittrust.IsTrusted(repo.Root) {
		t.Error("the spawns under the other spelling evicted the registry entry")
	}
	if got := f.GetTrustedGitRepos(); len(got) != 1 {
		t.Errorf("trusted repos after the cross-spelling spawns = %v, want still exactly one record", got)
	}
	// The eviction stage below exercises the registry alone, as before.
	gittrust.SetDriftHandler(nil)

	// A drift eviction arriving in the OTHER spelling removes the decision.
	if !gittrust.EvictDrifted(repo.Root) {
		t.Fatal("EvictDrifted(on-disk spelling) must find the entry registered under the alias")
	}
	if gittrust.IsTrusted(aliased) || gittrust.IsTrusted(repo.Root) {
		t.Fatal("the eviction left a zombie trust key under another spelling")
	}
	if trustReachableFrom(wt) {
		t.Fatal("the eviction left the worktree's probe paths reaching a trust entry")
	}
}

// trustReachableFrom mirrors the spawn layer's lookup (core/workspace
// git.go): a path is trusted when ANY of its trust probe paths hits the
// registry. The registry is keyed on the trust ROOT, never on a worktree.
func trustReachableFrom(path string) bool {
	for _, probe := range workspace.TrustProbePaths(path) {
		if gittrust.IsTrusted(probe) {
			return true
		}
	}
	return false
}

// TestSetGitPanelFocus_MainCheckoutStoresRegisteredPath pins the stickiness
// half of bug 1: focusing the listing's main-checkout row (git's spelling)
// stores the REGISTERED project path, so the session-default re-apply
// (which arrives in the registered spelling) finds the focus already
// correct, the focus payload reports the registered path, and the listing
// flags the main row as focused through a case-aliased registration.
func TestSetGitPanelFocus_MainCheckoutStoresRegisteredPath(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	h := newWTHarness(t, wtFactory())

	// Model the legacy registration: the Git-panel seams read the cached
	// active project path, here in a casing the listing does not carry.
	registered := caseAliasOf(t, h.repoRoot)
	h.api.activeProjectMu.Lock()
	h.api.activeProjectPath = registered
	h.api.activeProjectMu.Unlock()

	// The switcher's "local checkout" row carries git's spelling.
	if err := h.api.SetGitPanelFocus(h.repoRoot); err != nil {
		t.Fatalf("SetGitPanelFocus(git's main spelling %q): %v", h.repoRoot, err)
	}
	if got := h.api.gitFocusPathSnapshot(); got != registered {
		t.Fatalf("stored focus = %q, want the registered checkout path %q", got, registered)
	}

	focus, err := h.api.GetGitPanelFocus()
	if err != nil {
		t.Fatalf("GetGitPanelFocus: %v", err)
	}
	if focus.Path != registered || focus.Kind != string(workspace.WorktreeMain) {
		t.Fatalf("focus payload = %+v, want the registered checkout %q as main", focus, registered)
	}

	trees, err := h.api.ListProjectWorktrees()
	if err != nil {
		t.Fatalf("ListProjectWorktrees: %v", err)
	}
	mainRows, focused := 0, 0
	for _, w := range trees {
		if w.Kind != string(workspace.WorktreeMain) {
			continue
		}
		mainRows++
		if w.IsFocus {
			focused++
		}
	}
	if mainRows != 1 || focused != 1 {
		t.Fatalf("main rows = %d, focused = %d; want exactly one main row flagged as the focus: %+v", mainRows, focused, trees)
	}

	// The session-default re-apply in the registered spelling is a no-op
	// on the focus (it already IS that path) and still succeeds.
	if err := h.api.SetGitPanelFocus(registered); err != nil {
		t.Fatalf("SetGitPanelFocus(registered spelling): %v", err)
	}
	if got := h.api.gitFocusPathSnapshot(); got != registered {
		t.Fatalf("focus after the registered-spelling re-apply = %q, want %q", got, registered)
	}
}

// TestGetGitPanelFocus_LegacyMainFocusReportsRegisteredPath pins the
// read side: a main-checkout focus stored BEFORE the fix carries git's
// spelling (SetGitPanelFocus used to keep the listing entry's path). The
// payload still reports the REGISTERED checkout path — the form the
// session bindings re-apply and the switcher flags by location — so a
// legacy focus never leaks git's spelling into the frontend's keying.
func TestGetGitPanelFocus_LegacyMainFocusReportsRegisteredPath(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	h := newWTHarness(t, wtFactory())

	registered := caseAliasOf(t, h.repoRoot)
	h.api.activeProjectMu.Lock()
	h.api.activeProjectPath = registered
	h.api.activeProjectMu.Unlock()
	// The pre-fix stored main focus: the listing's spelling.
	h.api.gitFocusMu.Lock()
	h.api.gitFocusPath = h.repoRoot
	h.api.gitFocusMu.Unlock()

	focus, err := h.api.GetGitPanelFocus()
	if err != nil {
		t.Fatalf("GetGitPanelFocus: %v", err)
	}
	if focus.Path != registered || focus.Kind != string(workspace.WorktreeMain) {
		t.Fatalf("focus payload = %+v, want the registered checkout %q as main", focus, registered)
	}
}

// trustedGitRepoDedupMessage is the Warn surface for collapsed duplicate
// trust records (frontend_api_gitconfig_risk.go dedupeTrustedGitRepos).
const trustedGitRepoDedupMessage = "trusted git repositories: collapsed duplicate records naming one repository under different spellings"

// TestDedupeTrustedGitRepos_CollapsesCaseAliasedDuplicates pins the startup
// reconciliation of the trust list: two records spelling ONE repository
// differently (the residue the pre-ADR-158 re-trust-from-worktree path
// could leave behind) collapse to one — the record carrying a verifiable
// semantic identity survives — while a genuinely different repository is
// untouched, a second run is a no-op, and each collapse is reported at
// Warn with the dropped/kept counts (the data defect's only surface).
func TestDedupeTrustedGitRepos_CollapsesCaseAliasedDuplicates(t *testing.T) {
	skipUnlessCaseInsensitiveFS(t)
	gittrust.Clear()
	gittrust.SetDriftHandler(nil)
	t.Cleanup(func() {
		gittrust.SetDriftHandler(nil)
		gittrust.Clear()
	})

	root := filepath.Join(gittest.TempDir(t), "Flawgate")
	repo := gittest.InitRepo(t, root, "hello\n")
	aliased := caseAliasOf(t, repo.Root)
	other := gittest.InitRepo(t, filepath.Join(gittest.TempDir(t), "Other"), "x\n").Root

	f, _, _ := newTestAPI(t)
	captureMiscDiagnostics(t, f,
		miscExpectedDiagnostic{message: trustedGitRepoDedupMessage, attrs: map[string]string{"dropped": "1", "kept": "2"}},
		miscExpectedDiagnostic{message: trustedGitRepoDedupMessage, attrs: map[string]string{"dropped": "1", "kept": "1"}},
	)
	f.configMu.Lock()
	f.config.Security.TrustedGitRepos = []config.TrustedGitRepo{
		{Path: aliased, Fingerprint: "raw-user", SemanticFingerprint: "sem-user"},
		{Path: repo.Root, Fingerprint: "raw-git"},
		{Path: other, Fingerprint: "raw-other", SemanticFingerprint: "sem-other"},
	}
	f.configMu.Unlock()

	f.dedupeTrustedGitRepos()

	got := f.GetTrustedGitRepos()
	if len(got) != 2 {
		t.Fatalf("trusted repos after dedup = %v, want 2 (the alias pair collapsed, the other repository kept)", got)
	}
	if !slices.Contains(got, aliased) || slices.Contains(got, repo.Root) {
		t.Errorf("trusted repos after dedup = %v, want the first record %q kept and its case alias %q dropped", got, aliased, repo.Root)
	}
	if !slices.Contains(got, other) {
		t.Errorf("trusted repos after dedup = %v, want the distinct repository %q kept", got, other)
	}
	f.configMu.RLock()
	kept := f.config.Security.TrustedGitRepos
	if len(kept) != 2 || kept[0].SemanticFingerprint != "sem-user" || kept[0].Fingerprint != "raw-user" {
		t.Errorf("kept records = %+v, want the identity-bearing record to survive", kept)
	}
	f.configMu.RUnlock()

	// Reverse order: the identity-less record comes first; the later
	// record's identity is adopted into the surviving slot.
	f.configMu.Lock()
	f.config.Security.TrustedGitRepos = []config.TrustedGitRepo{
		{Path: repo.Root, Fingerprint: "raw-git"},
		{Path: aliased, Fingerprint: "raw-user", SemanticFingerprint: "sem-user"},
	}
	f.configMu.Unlock()
	f.dedupeTrustedGitRepos()
	f.configMu.RLock()
	kept = f.config.Security.TrustedGitRepos
	f.configMu.RUnlock()
	if len(kept) != 1 || kept[0].SemanticFingerprint != "sem-user" {
		t.Errorf("kept records after the reversed dedup = %+v, want one record carrying the semantic identity", kept)
	}

	// Idempotent: a clean list is left untouched (byte-for-byte).
	f.dedupeTrustedGitRepos()
	f.configMu.RLock()
	kept = f.config.Security.TrustedGitRepos
	f.configMu.RUnlock()
	if len(kept) != 1 {
		t.Errorf("a second dedup changed the list: %+v", kept)
	}
}

// TestPickRootProject_CaseAliasMatchesThroughCanonicalForm pins that the
// routing decision compares canonical forms and nothing more. A case alias
// of an EXISTING checkout matches it on a case-insensitive filesystem
// (CanonicalPath re-spells it in its on-disk case) and does not on a
// case-sensitive one, where the two spellings are two directories. Runs
// everywhere; on a case-insensitive filesystem it asserts the alias matches.
func TestPickRootProject_CaseAliasMatchesThroughCanonicalForm(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	aliased := caseAliasOf(t, h.proj.WorkspacePath)

	picked, ok := h.api.pickRootProject(aliased, []project.ProjectInfo{*h.proj})
	if pathutil.DetectCaseInsensitive(h.proj.WorkspacePath) {
		if !ok || picked.ID != h.proj.ID {
			t.Fatalf("pickRootProject(case alias) = %q, %v; want project %q on a case-insensitive filesystem", picked.ID, ok, h.proj.ID)
		}
		return
	}
	if ok {
		t.Fatalf("pickRootProject(case alias) matched project %q on a case-SENSITIVE filesystem; the spellings are different directories", picked.ID)
	}
	if !strings.EqualFold(h.proj.WorkspacePath, aliased) {
		t.Fatal("test setup: the alias must differ only by letter case")
	}
}

// TestPickRootProject_VanishedRootIsNotFoldedOntoARow pins the fail-closed
// half: a root whose canonical form cannot be derived — a vanished
// checkout, so neither spelling has an on-disk case — is NOT matched onto a
// row by letter case, on any filesystem. Folding there would need the
// DetectCaseInsensitive probe per routing decision (ManagerForRoot,
// ApplyFocus, Release, prune), which the identity paths must never run; the
// exact spelling still matches, so the comparison is canonical-form
// equality, not a refusal of non-existent roots.
func TestPickRootProject_VanishedRootIsNotFoldedOntoARow(t *testing.T) {
	h := newVectorWorktreeHarness(t)
	vanished := filepath.Join(h.proj.WorkspacePath, "Vanished", "Repo")
	aliased := filepath.Join(h.proj.WorkspacePath, "vanished", "repo")
	row := *h.proj
	row.WorkspacePath = vanished
	row.ID = "vanished-row"

	if picked, ok := h.api.pickRootProject(aliased, []project.ProjectInfo{row}); ok {
		t.Fatalf("pickRootProject(%q) matched the vanished row %q by letter case; want no match (fail-closed)", aliased, picked.ID)
	}
	if picked, ok := h.api.pickRootProject(vanished, []project.ProjectInfo{row}); !ok || picked.ID != row.ID {
		t.Fatalf("pickRootProject(exact spelling of the vanished root) = %q, %v; want the row %q", picked.ID, ok, row.ID)
	}
}
