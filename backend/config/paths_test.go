package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/internal/sysproc"
)

var testAgentDir = filepath.Join("home", "user", ".c0wrk")

func TestConfigPath(t *testing.T) {
	got := ConfigPath(testAgentDir)
	want := filepath.Join(testAgentDir, "config.yaml")
	if got != want {
		t.Errorf("ConfigPath: got %q, want %q", got, want)
	}
}

func TestDeviceIDPath(t *testing.T) {
	got := DeviceIDPath(testAgentDir)
	want := filepath.Join(testAgentDir, "device_id")
	if got != want {
		t.Errorf("DeviceIDPath: got %q, want %q", got, want)
	}
}

func TestKimiAuthRegionRejectionPath(t *testing.T) {
	got := KimiAuthRegionRejectionPath(testAgentDir)
	want := filepath.Join(testAgentDir, "kimi_auth_region_rejection.json")
	if got != want {
		t.Errorf("KimiAuthRegionRejectionPath: got %q, want %q", got, want)
	}
}

// TestKimiAuthRegionInstanceRejectionPath pins the per-instance marker
// path: the instance segment rides the validated provider-instance name
// contract, so the derived filename stays inside agentDir — an invalid
// name fails closed instead of returning a path.
func TestKimiAuthRegionInstanceRejectionPath(t *testing.T) {
	got, err := KimiAuthRegionInstanceRejectionPath(testAgentDir, "kimi-eu_2")
	if err != nil {
		t.Fatalf("KimiAuthRegionInstanceRejectionPath(valid): %v", err)
	}
	want := filepath.Join(testAgentDir, "kimi_auth_region_rejection_kimi-eu_2.json")
	if got != want {
		t.Errorf("KimiAuthRegionInstanceRejectionPath: got %q, want %q", got, want)
	}
	if _, err := KimiAuthRegionInstanceRejectionPath(testAgentDir, "../evil"); err == nil {
		t.Error("an invalid instance name must fail the path helper closed")
	}
}

// TestValidProviderInstanceName pins the exported gate the per-instance
// artifact paths (and the config sections) share.
func TestValidProviderInstanceName(t *testing.T) {
	for name, want := range map[string]bool{
		"chatgpt": true, "kimi-eu_2": true, "A": true,
		"": false, "1abc": false, "-lead": false, "a b": false, "../evil": false, "ключ": false,
	} {
		if got := ValidProviderInstanceName(name); got != want {
			t.Errorf("ValidProviderInstanceName(%q) = %t, want %t", name, got, want)
		}
	}
}

func TestDatabasePath(t *testing.T) {
	got := DatabasePath(testAgentDir)
	want := filepath.Join(testAgentDir, "database.db")
	if got != want {
		t.Errorf("DatabasePath: got %q, want %q", got, want)
	}
}

func TestWebAccessCertAndKeyPath(t *testing.T) {
	// ADR-102: the app-owned TLS pair is ONE fixed location — the generate
	// action writes here and persists the paths into web_access.tls.
	if got, want := WebAccessCertPath(testAgentDir), filepath.Join(testAgentDir, "web-access.crt"); got != want {
		t.Errorf("WebAccessCertPath: got %q, want %q", got, want)
	}
	if got, want := WebAccessKeyPath(testAgentDir), filepath.Join(testAgentDir, "web-access.key"); got != want {
		t.Errorf("WebAccessKeyPath: got %q, want %q", got, want)
	}
}

func TestLogsDir(t *testing.T) {
	got := LogsDir(testAgentDir)
	want := filepath.Join(testAgentDir, "logs")
	if got != want {
		t.Errorf("LogsDir: got %q, want %q", got, want)
	}
}

func TestSkillsDir(t *testing.T) {
	got := SkillsDir(testAgentDir)
	want := filepath.Join(testAgentDir, ".agents", "skills")
	if got != want {
		t.Errorf("SkillsDir: got %q, want %q", got, want)
	}
}

func TestAgentsDir(t *testing.T) {
	got := AgentsDir(testAgentDir)
	want := filepath.Join(testAgentDir, ".agents", "agents")
	if got != want {
		t.Errorf("AgentsDir: got %q, want %q", got, want)
	}
}

func TestProjectsDir(t *testing.T) {
	got := ProjectsDir(testAgentDir)
	want := filepath.Join(testAgentDir, "projects")
	if got != want {
		t.Errorf("ProjectsDir: got %q, want %q", got, want)
	}
}

func TestModelsDir(t *testing.T) {
	got := ModelsDir(testAgentDir)
	want := filepath.Join(testAgentDir, "models")
	if got != want {
		t.Errorf("ModelsDir: got %q, want %q", got, want)
	}
}

func TestProjectDir(t *testing.T) {
	got := ProjectDir(testAgentDir, "proj-123")
	want := filepath.Join(testAgentDir, "projects", "proj-123")
	if got != want {
		t.Errorf("ProjectDir: got %q, want %q", got, want)
	}
}

func TestProjectWorkspacePath(t *testing.T) {
	got := ProjectWorkspacePath(testAgentDir, "proj-123")
	want := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment)
	if got != want {
		t.Errorf("ProjectWorkspacePath: got %q, want %q", got, want)
	}
}

func TestProjectVectorIndexPath(t *testing.T) {
	got := ProjectVectorIndexPath(testAgentDir, "proj-123")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "vector_index")
	if got != want {
		t.Errorf("ProjectVectorIndexPath: got %q, want %q", got, want)
	}
}

func TestProjectEmbeddingCachePath(t *testing.T) {
	got := ProjectEmbeddingCachePath(testAgentDir, "proj-123")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "vector_index", "embedding_cache")
	if got != want {
		t.Errorf("ProjectEmbeddingCachePath: got %q, want %q", got, want)
	}
}

func TestWorktreeEmbeddingCachePath(t *testing.T) {
	got, err := WorktreeEmbeddingCachePath(testAgentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("WorktreeEmbeddingCachePath: %v", err)
	}
	want := filepath.Join(testAgentDir, "projects", "proj-123", "vector_index", "worktrees", "s-abc123", "embedding_cache")
	if got != want {
		t.Errorf("WorktreeEmbeddingCachePath: got %q, want %q", got, want)
	}
}

// TestWorktreeEmbeddingCachePath_InsideWorktreeVectorStorage pins the
// containment contract with core/vectorindex: Service.SetProject enables a
// persistent embedding cache only when its root sits inside the storage root
// the service was opened for (it fails closed to a disabled cache otherwise),
// so a per-tree cache outside WorktreeVectorIndexPath silently turns every
// worktree's first index pass into a full cold ONNX re-run — the issue #137
// step 1 bug. The sibling location used before the fix
// (embedding_cache-worktrees/<name>) must never come back.
func TestWorktreeEmbeddingCachePath_InsideWorktreeVectorStorage(t *testing.T) {
	agentDir := t.TempDir()
	storage, err := WorktreeVectorIndexPath(agentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("WorktreeVectorIndexPath: %v", err)
	}
	cache, err := WorktreeEmbeddingCachePath(agentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("WorktreeEmbeddingCachePath: %v", err)
	}
	within, err := IsWithinPath(storage, cache)
	if err != nil {
		t.Fatalf("IsWithinPath: %v", err)
	}
	if !within {
		t.Fatalf("worktree embedding cache %q must live inside its storage root %q", cache, storage)
	}
}

// TestWorktreeEmbeddingCachePath_NoNestedCacheRoots pins the accounting
// invariant: one live cache root must never contain another (scanCacheTree
// walks its own root recursively and would corrupt a nested root's size
// accounting), so the checkout's cache and every tree's cache must stay
// disjoint subtrees.
func TestWorktreeEmbeddingCachePath_NoNestedCacheRoots(t *testing.T) {
	agentDir := t.TempDir()
	checkout := ProjectEmbeddingCachePath(agentDir, "proj-123")
	cache, err := WorktreeEmbeddingCachePath(agentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("WorktreeEmbeddingCachePath: %v", err)
	}
	for _, pair := range [][2]string{{checkout, cache}, {cache, checkout}} {
		within, err := IsWithinPath(pair[0], pair[1])
		if err != nil {
			t.Fatalf("IsWithinPath(%q, %q): %v", pair[0], pair[1], err)
		}
		if within {
			t.Fatalf("cache roots must be disjoint: %q contains %q", pair[0], pair[1])
		}
	}
}

func TestLegacyWorktreeEmbeddingCachePath(t *testing.T) {
	agentDir := t.TempDir()
	got, err := LegacyWorktreeEmbeddingCachePath(agentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("LegacyWorktreeEmbeddingCachePath: %v", err)
	}
	want := filepath.Join(agentDir, "projects", "proj-123", "vector_index", "embedding_cache-worktrees", "s-abc123")
	if got != want {
		t.Errorf("LegacyWorktreeEmbeddingCachePath: got %q, want %q", got, want)
	}
	// The legacy location must stay OUTSIDE the tree's storage root: that is
	// exactly why core/vectorindex refused it and the layout moved inside.
	storage, err := WorktreeVectorIndexPath(agentDir, "proj-123", "s-abc123")
	if err != nil {
		t.Fatalf("WorktreeVectorIndexPath: %v", err)
	}
	within, err := IsWithinPath(storage, got)
	if err != nil {
		t.Fatalf("IsWithinPath: %v", err)
	}
	if within {
		t.Fatalf("legacy cache path %q must stay outside the tree storage %q", got, storage)
	}
}

func TestSessionDir(t *testing.T) {
	got := SessionDir(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456")
	if got != want {
		t.Errorf("SessionDir: got %q, want %q", got, want)
	}
}

func TestSessionLogsDir(t *testing.T) {
	got := SessionLogsDir(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "logs")
	if got != want {
		t.Errorf("SessionLogsDir: got %q, want %q", got, want)
	}
}

func TestSessionLogPath(t *testing.T) {
	got := SessionLogPath(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "logs", "session_sess-456.log")
	if got != want {
		t.Errorf("SessionLogPath: got %q, want %q", got, want)
	}
}

func TestSessionDumpPath(t *testing.T) {
	got := SessionDumpPath(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "dumps", "session_sess-456_llm_dump.jsonl")
	if got != want {
		t.Errorf("SessionDumpPath: got %q, want %q", got, want)
	}
}

// TestSessionArtifactExtension pins the codec→extension table: the extension
// is part of the artifact filename contract (ADR-121) and unknown algorithms
// must map to the plain form rather than invent a path.
func TestSessionArtifactExtension(t *testing.T) {
	for _, tc := range []struct {
		algorithm string
		want      string
	}{
		{SessionCompressionNone, ""},
		{SessionCompressionGzip, ".gz"},
		{SessionCompressionZstd, ".zst"},
		{"", ""},
		{"brotli", ""},
	} {
		if got := SessionArtifactExtension(tc.algorithm); got != tc.want {
			t.Errorf("SessionArtifactExtension(%q): got %q, want %q", tc.algorithm, got, tc.want)
		}
	}
}

// TestSessionArtifactAlgorithmsInProbeOrder pins the probe order openers rely
// on for determinism: plain base first (pre-codec files), then gzip, zstd.
func TestSessionArtifactAlgorithmsInProbeOrder(t *testing.T) {
	got := SessionArtifactAlgorithmsInProbeOrder()
	want := []string{SessionCompressionNone, SessionCompressionGzip, SessionCompressionZstd}
	if len(got) != len(want) {
		t.Fatalf("SessionArtifactAlgorithmsInProbeOrder: got %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("SessionArtifactAlgorithmsInProbeOrder: got %v, want %v", got, want)
		}
	}
}

// TestSessionArtifactPathFor pins that the *For helpers append the codec
// extension themselves (callers never hand-join it).
func TestSessionArtifactPathFor(t *testing.T) {
	logZstd := SessionLogPathFor(testAgentDir, "proj-123", "sess-456", SessionCompressionZstd)
	wantLog := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "logs", "session_sess-456.log.zst")
	if logZstd != wantLog {
		t.Errorf("SessionLogPathFor(zstd): got %q, want %q", logZstd, wantLog)
	}
	logPlain := SessionLogPathFor(testAgentDir, "proj-123", "sess-456", SessionCompressionNone)
	if logPlain != SessionLogPath(testAgentDir, "proj-123", "sess-456") {
		t.Errorf("SessionLogPathFor(none): got %q, want the plain base path", logPlain)
	}
	dumpGzip := SessionDumpPathFor(testAgentDir, "proj-123", "sess-456", SessionCompressionGzip)
	wantDump := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "dumps", "session_sess-456_llm_dump.jsonl.gz")
	if dumpGzip != wantDump {
		t.Errorf("SessionDumpPathFor(gzip): got %q, want %q", dumpGzip, wantDump)
	}
	// An unrecognized algorithm degrades to the plain form.
	if got := SessionLogPathFor(testAgentDir, "proj-123", "sess-456", "xz"); got !=
		SessionLogPath(testAgentDir, "proj-123", "sess-456") {
		t.Errorf("SessionLogPathFor(xz): got %q, want the plain base path", got)
	}
}

func TestSessionTempDir(t *testing.T) {
	got := SessionTempDir(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "temp")
	if got != want {
		t.Errorf("SessionTempDir: got %q, want %q", got, want)
	}
}

func TestSessionPlansDir(t *testing.T) {
	got := SessionPlansDir(testAgentDir, "proj-123", "sess-456")
	want := filepath.Join(testAgentDir, "projects", "proj-123", "sess-456", "plans")
	if got != want {
		t.Errorf("SessionPlansDir: got %q, want %q", got, want)
	}
}

func TestNoProjectSessionWorkspace(t *testing.T) {
	got := NoProjectSessionWorkspace(testAgentDir, "sess-456")
	want := filepath.Join(testAgentDir, "projects", noProjectID, "sess-456", NoProjectWorkspaceSegment)
	if got != want {
		t.Errorf("NoProjectSessionWorkspace: got %q, want %q", got, want)
	}
}

func TestSessionWorkspaceRoot(t *testing.T) {
	t.Run("regular project", func(t *testing.T) {
		got := SessionWorkspaceRoot(testAgentDir, "proj-1", "sess-1")
		want := filepath.Join(testAgentDir, "projects", "proj-1", WorkspaceSegment)
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
	t.Run("no project", func(t *testing.T) {
		got := SessionWorkspaceRoot(testAgentDir, noProjectID, "sess-1")
		want := filepath.Join(testAgentDir, "projects", noProjectID, "sess-1", NoProjectWorkspaceSegment)
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	})
}

func TestProjectResearchPath(t *testing.T) {
	ws := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment)
	got := ProjectResearchPath(ws)
	want := filepath.Join(ws, ResearchRootSegment)
	if got != want {
		t.Errorf("ProjectResearchPath: got %q, want %q", got, want)
	}
}

// TestLegacyProjectResearchPath pins the pre-rename hidden root: the legacy
// helpers exist for detection/migration of data written by older builds and
// must stay distinct from the live root.
func TestLegacyProjectResearchPath(t *testing.T) {
	ws := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment)
	got := LegacyProjectResearchPath(ws)
	want := filepath.Join(ws, LegacyResearchRootSegment)
	if got != want {
		t.Errorf("LegacyProjectResearchPath: got %q, want %q", got, want)
	}
	if got == ProjectResearchPath(ws) {
		t.Fatal("legacy and current research roots must differ")
	}
}

func TestPaperLibraryPath(t *testing.T) {
	ws := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment)
	got := PaperLibraryPath(ws)
	want := filepath.Join(ws, "research", "papers")
	if got != want {
		t.Errorf("PaperLibraryPath: got %q, want %q", got, want)
	}
}

func TestComparisonsPath(t *testing.T) {
	ws := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment)
	got := ComparisonsPath(ws)
	want := filepath.Join(ws, "research", "comparisons")
	if got != want {
		t.Errorf("ComparisonsPath: got %q, want %q", got, want)
	}
}

func TestComparisonsPathIn(t *testing.T) {
	researchRoot := filepath.Join(testAgentDir, "projects", "proj-123", WorkspaceSegment, "research")
	got := ComparisonsPathIn(researchRoot)
	want := filepath.Join(researchRoot, "comparisons")
	if got != want {
		t.Errorf("ComparisonsPathIn: got %q, want %q", got, want)
	}
	// The comparisons directory sits beside the paper library (both are direct
	// children of the research root), not inside any paper directory.
	if filepath.Dir(got) != researchRoot {
		t.Errorf("ComparisonsPathIn: %q is not a direct child of the research root %q", got, researchRoot)
	}
	if got == PaperLibraryPathIn(researchRoot) {
		t.Errorf("ComparisonsPathIn: must not collide with the paper library %q", got)
	}
}

func TestValidateWithinSessionWorkspace(t *testing.T) {
	agentDir := t.TempDir()
	t.Run("path within session workspace", func(t *testing.T) {
		wsRoot := SessionWorkspaceRoot(agentDir, noProjectID, "sess-1")
		absPath := filepath.Join(wsRoot, "file.txt")
		if err := ValidateWithinSessionWorkspace(agentDir, noProjectID, "sess-1", absPath); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})
	t.Run("path outside session workspace", func(t *testing.T) {
		wsRoot := SessionWorkspaceRoot(agentDir, noProjectID, "sess-1")
		absPath := filepath.Join(wsRoot, "..", "sess-2", NoProjectWorkspaceSegment, "file.txt")
		if err := ValidateWithinSessionWorkspace(agentDir, noProjectID, "sess-1", absPath); err == nil {
			t.Error("expected error for path outside session workspace")
		}
	})
	t.Run("path to other session logs", func(t *testing.T) {
		absPath := filepath.Join(agentDir, "projects", noProjectID, "sess-1", "logs", "session.log")
		if err := ValidateWithinSessionWorkspace(agentDir, noProjectID, "sess-1", absPath); err == nil {
			t.Error("expected error for path to session logs")
		}
	})
	t.Run("regular project validates against project workspace", func(t *testing.T) {
		wsRoot := SessionWorkspaceRoot(agentDir, "proj-1", "sess-1")
		absPath := filepath.Join(wsRoot, "file.txt")
		if err := ValidateWithinSessionWorkspace(agentDir, "proj-1", "sess-1", absPath); err != nil {
			t.Errorf("unexpected error: %v", err)
		}
	})
}

// TestDefaultAgentDirMirrorsSysproc pins the duplicated agent-dir literal in
// internal/sysproc (which cannot import backend/config) to this package's
// canonical DefaultAgentDir, so the safe git hooks directory created by
// sysproc.GitCmd always lives under ~/.c0wrk.
func TestDefaultAgentDirMirrorsSysproc(t *testing.T) {
	if sysproc.DefaultAgentDirName != DefaultAgentDir {
		t.Errorf("sysproc.DefaultAgentDirName = %q, want DefaultAgentDir %q", sysproc.DefaultAgentDirName, DefaultAgentDir)
	}
}

// TestIsSessionInfraPath classifies the session-infra admission shape on
// every supported platform. Regression for #146: the classifier used to
// pre-convert rel with filepath.ToSlash before handing it to
// pathutil.SplitPathComponents, which splits on filepath.Separator — a
// COMPILE-TIME per-OS constant ('\'). On Windows a slash-joined path split
// on '\' yields ONE component, len(parts) >= 2 never held, and every
// session-infra write (plan editor auto-save, temp inspection) was rejected.
// The plans/temp cases below failed on the Windows CI leg while passing on
// Linux/macOS before the fix.
func TestIsSessionInfraPath(t *testing.T) {
	base := t.TempDir()
	projectDir := filepath.Join(base, "projects", "proj-1")
	if err := os.MkdirAll(filepath.Join(projectDir, "Workspace"), 0o755); err != nil {
		t.Fatalf("mkdir project tree: %v", err)
	}

	tests := []struct {
		name string
		rel  []string
		want bool
	}{
		{"plans under session", []string{"sess-1", "plans", "plan.md"}, true},
		{"temp under session", []string{"sess-1", "temp", "dump.bin"}, true},
		{"deep under plans", []string{"sess-1", "plans", "sub", "plan.md"}, true},
		{"deep under temp", []string{"sess-1", "temp", "run", "out.txt"}, true},
		{"workspace is not infra", []string{"Workspace", "src", "main.go"}, false},
		{"session root is not infra", []string{"sess-1", "notes.txt"}, false},
		{"other segment under session", []string{"sess-1", "images", "x.png"}, false},
		{"plans at project root is not <sid>/plans", []string{"plans", "plan.md"}, false},
		{"project dir itself", nil, false},
	}
	for _, tt := range tests {
		absPath := projectDir
		for _, seg := range tt.rel {
			absPath = filepath.Join(absPath, seg)
		}
		if got := IsSessionInfraPath(projectDir, absPath); got != tt.want {
			t.Errorf("IsSessionInfraPath(%q, %q) = %v, want %v", projectDir, absPath, got, tt.want)
		}
	}

	// A directory whose name merely extends the project dir's last component
	// is a sibling, never a child — the containment prefix test must reject it.
	siblingDir := filepath.Join(base, "projects", "proj-1-sibling")
	if err := os.MkdirAll(filepath.Join(siblingDir, "sess-1", "plans"), 0o755); err != nil {
		t.Fatalf("mkdir sibling tree: %v", err)
	}
	siblingPath := filepath.Join(siblingDir, "sess-1", "plans", "plan.md")
	if IsSessionInfraPath(projectDir, siblingPath) {
		t.Errorf("IsSessionInfraPath(%q, %q) = true, want false (sibling prefix)", projectDir, siblingPath)
	}
}

// TestIsWithinPath_ExistingParentNonExistentTail pins the pathutil semantics
// the session-infra admission relies on (#146): a child whose tail does not
// exist yet is contained by a fully existing parent on every supported OS —
// ResolveExistingPrefix resolves the longest existing prefix and rejoins the
// raw remainder. Confirmed on the Windows CI leg by the #146 trace.
func TestIsWithinPath_ExistingParentNonExistentTail(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "projects", "proj-1")
	if err := os.MkdirAll(parent, 0o755); err != nil {
		t.Fatalf("mkdir parent: %v", err)
	}

	// Nothing below parent exists yet — exactly the admission-time shape.
	child := filepath.Join(parent, "sess-1", "plans", "plan.md")
	ok, err := IsWithinPath(parent, child)
	if err != nil {
		t.Fatalf("IsWithinPath(%q, %q) error: %v", parent, child, err)
	}
	if !ok {
		t.Errorf("IsWithinPath(%q, %q) = false, want true (non-existent tail under existing parent)", parent, child)
	}

	// A prefix-sibling directory is not contained, tails included.
	sibling := filepath.Join(base, "projects", "proj-1-sibling", "plans", "plan.md")
	ok, err = IsWithinPath(parent, sibling)
	if err != nil {
		t.Fatalf("IsWithinPath(%q, %q) error: %v", parent, sibling, err)
	}
	if ok {
		t.Errorf("IsWithinPath(%q, %q) = true, want false (prefix-sibling)", parent, sibling)
	}
}
