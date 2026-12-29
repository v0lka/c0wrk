package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core"
)

// diagnosticsFixture builds a FrontendAPI over a REAL builder carrying a
// capability catalog (the production discovery shape, ADR-168) with the
// diagnostics writer's two inputs: an agent directory and the No Project
// pseudo-project as the active one. The seed is published, so the RPC path's
// sections are all live; the app itself is absent (no sessions, no MCP
// gateway), which is exactly the No Project shape the AC names.
func diagnosticsFixture(t *testing.T, skillDirs, agentDirs []string) (*FrontendAPI, *agentDirFixture) {
	t.Helper()
	f, _, _ := catalogFrontend(t, false, skillDirs, agentDirs)
	agentDir := t.TempDir()
	f.agentDir = agentDir
	f.activeProjectID = project.NoProjectID
	f.logger = quietCatalogLogger()
	return f, &agentDirFixture{dir: agentDir}
}

// agentDirFixture is the diagnostics writer's on-disk anchor for assertions.
type agentDirFixture struct {
	dir string
}

// assertBundle pins the file-level contract both triggers share: the path
// sits under <agentDir>/diagnostics/ with the c0wrk-<UTC-ns>.txt name, the
// file is 0600 (POSIX), the reported byte count matches, and the content
// carries the header plus every section heading and the goroutine dump.
func (a *agentDirFixture) assertBundle(t *testing.T, res DiagnosticsDump, wantTrigger string) string {
	t.Helper()
	diagDir := config.DiagnosticsDir(a.dir)
	if filepath.Dir(res.Path) != diagDir {
		t.Errorf("bundle path %q outside the diagnostics dir %q", res.Path, diagDir)
	}
	base := filepath.Base(res.Path)
	if !strings.HasPrefix(base, "c0wrk-") || !strings.HasSuffix(base, ".txt") {
		t.Errorf("bundle name %q misses the c0wrk- prefix/.txt suffix", base)
	}
	if err := parseDiagnosticsStamp(base); err != nil {
		t.Errorf("bundle name timestamp not UTC-stamped: %v", err)
	}
	if res.Trigger != wantTrigger {
		t.Errorf("Trigger = %q, want %q", res.Trigger, wantTrigger)
	}
	if res.Truncated {
		t.Error("a live test process must not exhaust the dump cap")
	}
	info, err := os.Stat(res.Path)
	if err != nil {
		t.Fatalf("stat bundle: %v", err)
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		// POSIX-only evidence: Windows files carry no POSIX permission bits.
		t.Errorf("bundle permissions = %v, want 0600 (owner-only evidence)", info.Mode().Perm())
	}
	raw, err := os.ReadFile(res.Path)
	if err != nil {
		t.Fatalf("read bundle: %v", err)
	}
	if int64(len(raw)) != res.Bytes {
		t.Errorf("reported bytes = %d, file has %d", res.Bytes, len(raw))
	}
	content := string(raw)
	for _, want := range []string{
		"c0wrk diagnostics\n",
		"collected: ",
		"trigger: " + wantTrigger + "\n",
		"version: ",
		"\n## app\n",
		"\n## sessions\n",
		"\n## projects\n",
		"\n## mcp\n",
		"\n## capability_catalog\n",
		"\n## vector_roots\n",
		"\n## goroutines\n",
		"goroutine ",
	} {
		if !strings.Contains(content, want) {
			t.Errorf("bundle missing %q", want)
		}
	}
	return content
}

// parseDiagnosticsStamp strips the name prefix/suffix and parses the UTC
// nanosecond stamp the writer embeds.
func parseDiagnosticsStamp(base string) error {
	stamp := strings.TrimSuffix(strings.TrimPrefix(base, "c0wrk-"), ".txt")
	if _, err := time.Parse("20060102T150405.000000000Z", stamp); err != nil {
		return fmt.Errorf("stamp %q: %w", stamp, err)
	}
	return nil
}

// TestDumpDiagnostics_NoProjectWritesBundle pins the AC: the RPC works in No
// Project and returns a path whose bundle carries the goroutine section — a
// 0600 file under <agentDir>/diagnostics/ with the live sections filled
// (the No Project active project, the skill/agent catalog snapshot) and the
// all-goroutine stack dump last. Nothing is automatic: before the RPC the
// diagnostics directory does not exist.
func TestDumpDiagnostics_NoProjectWritesBundle(t *testing.T) {
	skillDir := t.TempDir()
	writeSkillMD(t, filepath.Join(skillDir, "diag-skill"), "diag-skill", "A diagnostics fixture skill.")
	agentDir := t.TempDir()
	writeAgentMD(t, filepath.Join(agentDir, "diag-agent"), "diag-agent", "A diagnostics fixture agent.", false)
	f, fx := diagnosticsFixture(t, []string{skillDir}, []string{agentDir})
	cat := f.builder().CapabilityCatalog()

	if _, statErr := os.Stat(config.DiagnosticsDir(fx.dir)); !os.IsNotExist(statErr) {
		t.Fatalf("diagnostics directory %s exists before any collection (err=%v)", config.DiagnosticsDir(fx.dir), statErr)
	}

	// Pre-warm the catalog the way the Capabilities tab does, then capture the
	// scan counts: the dump's read-only contract is that it leaves them
	// UNCHANGED (a cold dump must never count its own scan).
	f.ListSkills()
	f.ListAgents()
	skillScansBefore := cat.ScansFor(skillDir)
	agentScansBefore := cat.ScansFor(agentDir)
	if skillScansBefore == 0 || agentScansBefore == 0 {
		t.Fatalf("pre-warm did not scan the fixture dirs: skill=%d agent=%d", skillScansBefore, agentScansBefore)
	}

	res, err := f.DumpDiagnostics()
	if err != nil {
		t.Fatalf("DumpDiagnostics: %v", err)
	}
	content := fx.assertBundle(t, res, DiagnosticsTriggerRPC)

	// The machine part parses section by section: the JSON under each
	// heading is the wire shape the spec documents.
	app := sectionJSON(t, content, "app")
	ap, ok := app["active_project"].(map[string]any)
	if !ok || ap["no_project"] != true {
		t.Errorf("app.active_project = %v, want the No Project pseudo-project", app["active_project"])
	}
	if app["agent_dir"] != fx.dir || app["pid"] != float64(os.Getpid()) {
		t.Errorf("app facts = %v, want agent_dir %q and pid %d", app, fx.dir, os.Getpid())
	}
	caps := sectionJSON(t, content, "capability_catalog")
	if err := jsonListHas(caps["skills"], "diag-skill"); err != nil {
		t.Errorf("capability_catalog.skills = %v: %v", caps["skills"], err)
	}
	if err := jsonListHas(caps["agents"], "diag-agent"); err != nil {
		t.Errorf("capability_catalog.agents = %v: %v", caps["agents"], err)
	}
	if caps["catalog"] == nil {
		t.Fatal("capability_catalog.catalog missing with a wired catalog")
	}
	if n := cat.ScansFor(skillDir); n != skillScansBefore {
		t.Errorf("the dump scanned the skill catalog: scans of %s before %d, after %d", skillDir, skillScansBefore, n)
	}
	if n := cat.ScansFor(agentDir); n != agentScansBefore {
		t.Errorf("the dump scanned the agent catalog: scans of %s before %d, after %d", agentDir, agentScansBefore, n)
	}
	if !strings.Contains(content, `"sections_ready": true`) {
		t.Error("a seeded backend must report sections_ready=true")
	}
	// The goroutine section is last and non-empty.
	if idx := strings.Index(content, "\n## goroutines\n"); idx == -1 || idx < strings.Index(content, "\n## vector_roots\n") {
		t.Error("goroutine section missing or not after the machine sections")
	}
}

// TestWriteDiagnostics_SignalTriggerBeforeSeedWritesPartialBundle pins the
// SIGUSR1 path's defining property: a dump during startup — the seed not yet
// published, no logger, no app — must not block and must still land the
// goroutine dump, with the seed-backed sections degrading to an explicit
// "backend not ready" error instead of a racy read. The shape is the
// production pre-seed shell: the zero-value FrontendAPI with the Phase 0 agent
// directory handed over via SetDiagnosticsAgentDir before arming the handler.
func TestWriteDiagnostics_SignalTriggerBeforeSeedWritesPartialBundle(t *testing.T) {
	agentDir := t.TempDir()
	f := &FrontendAPI{}
	f.Lifecycle().SetDiagnosticsAgentDir(agentDir)
	// Before the seed there is no instance logger: the writer's success
	// record goes to slog.Default(). Keep it out of the test output.
	prevDefault := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(func() { slog.SetDefault(prevDefault) })

	res, err := f.Lifecycle().WriteDiagnostics(DiagnosticsTriggerSignal)
	if err != nil {
		t.Fatalf("WriteDiagnostics before the seed: %v", err)
	}
	fx := &agentDirFixture{dir: agentDir}
	content := fx.assertBundle(t, res, DiagnosticsTriggerSignal)

	for _, want := range []string{
		"sections: PARTIAL",
		`"sections_ready": false`,
		`"active_project": null`,
		`"error": "backend not ready"`,
	} {
		if !strings.Contains(content, want) {
			t.Errorf("partial bundle missing %q", want)
		}
	}
	if strings.Contains(content, `"config_path"`) {
		t.Error("partial bundle leaked a seed field (config_path) without the seed")
	}
	sessions := sectionJSON(t, content, "sessions")
	if sessions["error"] != "backend not ready" || sessions["count"] != float64(0) {
		t.Errorf("sessions section = %v, want the explicit not-ready error and an empty list", sessions)
	}
	caps := sectionJSON(t, content, "capability_catalog")
	if caps["error"] != "backend not ready" {
		t.Errorf("capability_catalog section = %v, want the explicit not-ready error", caps)
	}
	projects := sectionJSON(t, content, "projects")
	if projects["error"] != "backend not ready" {
		t.Errorf("projects section = %v, want the explicit not-ready error", projects)
	}
	mcp := sectionJSON(t, content, "mcp")
	if mcp["error"] != "backend not ready" {
		t.Errorf("mcp section = %v, want the explicit not-ready error", mcp)
	}
}

// TestDiagnosticsCapabilitiesSection_HiddenProfilesExcluded pins which roster
// the bundle carries: the public one. A `hidden: true` Subagent Profile is
// absent from capability_catalog.agents, exactly as ListAgents excludes it
// (specs/domains/diagnostics.md).
func TestDiagnosticsCapabilitiesSection_HiddenProfilesExcluded(t *testing.T) {
	agentDir := t.TempDir()
	writeAgentMD(t, filepath.Join(agentDir, "public-agent"), "public-agent", "Public.", false)
	writeAgentMD(t, filepath.Join(agentDir, "hidden-agent"), "hidden-agent", "Hidden.", true)

	t.Run("cached catalog", func(t *testing.T) {
		f, _ := diagnosticsFixture(t, nil, []string{agentDir})
		if got := f.ListAgents(); len(got) != 1 || got[0].Name != "public-agent" {
			t.Fatalf("ListAgents: got %v, want only the public profile", got)
		}
		caps := f.diagnosticsCapabilitiesSection()
		if len(caps.Agents) != 1 || caps.Agents[0] != "public-agent" {
			t.Fatalf("capability_catalog.agents = %v, want only the public profile", caps.Agents)
		}
	})

	t.Run("no catalog", func(t *testing.T) {
		b := &core.OrchestratorBuilder{}
		b.SetAgentDirs([]string{agentDir})
		f := &FrontendAPI{builderOverride: b, emitEvent: func(string, ...any) {}}
		f.seedPublished.Store(true)
		caps := f.diagnosticsCapabilitiesSection()
		if len(caps.Agents) != 1 || caps.Agents[0] != "public-agent" {
			t.Fatalf("capability_catalog.agents = %v, want only the public profile", caps.Agents)
		}
	})
}

// TestDiagnosticsCapabilitiesSection_ColdCatalogDoesNotScan pins the read-only
// contract on a cold catalog: the capability_catalog section reads only the
// catalog's cached sets — it never probes, scans, watches or builds — so the
// lists are empty with an explicit cold error and the scan counts stay at 0.
func TestDiagnosticsCapabilitiesSection_ColdCatalogDoesNotScan(t *testing.T) {
	skillDir := t.TempDir()
	writeSkillMD(t, filepath.Join(skillDir, "cold-skill"), "cold-skill", "A cold-catalog fixture skill.")
	agentDir := t.TempDir()
	writeAgentMD(t, filepath.Join(agentDir, "cold-agent"), "cold-agent", "A cold-catalog fixture agent.", false)
	f, _ := diagnosticsFixture(t, []string{skillDir}, []string{agentDir})
	cat := f.builder().CapabilityCatalog()

	caps := f.diagnosticsCapabilitiesSection()
	if len(caps.Skills) != 0 || len(caps.Agents) != 0 {
		t.Errorf("cold dump filled lists (skills=%v agents=%v); a cold catalog must not be built", caps.Skills, caps.Agents)
	}
	if !strings.Contains(caps.Error, "cold") {
		t.Errorf("caps.Error = %q, want an explicit cold marker", caps.Error)
	}
	if caps.Catalog == nil {
		t.Error("cold dump omitted the catalog bookkeeping snapshot")
	}
	if n := cat.ScansFor(skillDir); n != 0 {
		t.Errorf("cold dump scanned the skill catalog: scans of %s = %d, want 0", skillDir, n)
	}
	if n := cat.ScansFor(agentDir); n != 0 {
		t.Errorf("cold dump scanned the agent catalog: scans of %s = %d, want 0", agentDir, n)
	}
}

// TestDiagnosticsAgentDir_ReadsSeedUnderEdge pins the happens-before edge: the
// writer reads agentDir under configMu once the seed is published, so a
// concurrent Init publication cannot race it (run under -race).
func TestDiagnosticsAgentDir_ReadsSeedUnderEdge(t *testing.T) {
	const (
		preDir  = "pre-seed-dir"
		seedDir = "seed-dir"
	)
	f := &FrontendAPI{}
	f.Lifecycle().SetDiagnosticsAgentDir(preDir)
	if got := f.diagnosticsAgentDir(); got != preDir {
		t.Fatalf("pre-seed diagnosticsAgentDir = %q, want %q", got, preDir)
	}

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 100; i++ {
			_ = f.diagnosticsAgentDir()
		}
	}()
	// The Init publication shape: write the seed field under configMu, then
	// raise seedPublished inside the same critical section.
	f.configMu.Lock()
	f.agentDir = seedDir
	f.seedPublished.Store(true)
	f.configMu.Unlock()
	wg.Wait()

	if got := f.diagnosticsAgentDir(); got != seedDir {
		t.Errorf("post-seed diagnosticsAgentDir = %q, want %q", got, seedDir)
	}
}

// TestBoundedDiagnosticsSection_TimesOut pins the per-section bound: a builder
// that blocks past diagnosticsSectionTimeout yields the timeout fallback
// instead of parking the bundle. The blocked builder is released at cleanup.
func TestBoundedDiagnosticsSection_TimesOut(t *testing.T) {
	prev := diagnosticsSectionTimeout
	diagnosticsSectionTimeout = 20 * time.Millisecond
	t.Cleanup(func() { diagnosticsSectionTimeout = prev })

	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	got := boundedDiagnosticsSection(
		func() string {
			<-release
			return "late"
		},
		func() string { return diagnosticsSectionTimeoutError },
	)
	if got != diagnosticsSectionTimeoutError {
		t.Errorf("bounded section = %q, want the timeout fallback %q", got, diagnosticsSectionTimeoutError)
	}
}

// TestWriteDiagnostics_NoAgentDirRefuses pins the one hard refusal: without
// an agent directory there is nowhere to write, and the caller gets the
// cause instead of a bundle in the working directory.
func TestWriteDiagnostics_NoAgentDirRefuses(t *testing.T) {
	f := &FrontendAPI{}
	if _, err := f.Lifecycle().WriteDiagnostics(DiagnosticsTriggerRPC); err == nil || !strings.Contains(err.Error(), "agent directory not set") {
		t.Fatalf("expected the agent-directory refusal, got %v", err)
	}
}

// TestWriteDiagnostics_TwoCollectionsTwoFiles pins the never-overwrite rule:
// every collection is its own timestamped file, so two dumps leave two
// bundles and the first one's bytes are untouched.
func TestWriteDiagnostics_TwoCollectionsTwoFiles(t *testing.T) {
	f, fx := diagnosticsFixture(t, nil, nil)
	first, err := f.Lifecycle().WriteDiagnostics(DiagnosticsTriggerRPC)
	if err != nil {
		t.Fatalf("first dump: %v", err)
	}
	before, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatalf("read first bundle: %v", err)
	}
	second, err := f.Lifecycle().WriteDiagnostics(DiagnosticsTriggerSignal)
	if err != nil {
		t.Fatalf("second dump: %v", err)
	}
	if first.Path == second.Path {
		t.Fatalf("two collections wrote the same file %q", first.Path)
	}
	entries, err := os.ReadDir(config.DiagnosticsDir(fx.dir))
	if err != nil {
		t.Fatalf("readdir diagnostics: %v", err)
	}
	if len(entries) != 2 {
		t.Errorf("diagnostics dir holds %d entries after two collections, want 2", len(entries))
	}
	after, err := os.ReadFile(first.Path)
	if err != nil {
		t.Fatalf("re-read first bundle: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Error("the first bundle changed under the second collection")
	}
}

// sectionJSON extracts the JSON object under one `## <name>` heading (up to
// the next heading or the goroutine section) and decodes it.
func sectionJSON(t *testing.T, content, name string) map[string]any {
	t.Helper()
	start := strings.Index(content, "\n## "+name+"\n")
	if start == -1 {
		t.Fatalf("section %q missing", name)
	}
	body := content[start+len("\n## "+name+"\n"):]
	end := strings.Index(body, "\n## ")
	if end != -1 {
		body = body[:end]
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(strings.TrimSpace(body)), &out); err != nil {
		t.Fatalf("section %q is not a JSON object: %v\n%s", name, err, body)
	}
	return out
}

// jsonListHas reports whether v (a JSON array of strings) holds want.
func jsonListHas(v any, want string) error {
	items, ok := v.([]any)
	if !ok {
		return errors.New("not a JSON array")
	}
	for _, it := range items {
		if s, ok := it.(string); ok && s == want {
			return nil
		}
	}
	return fmt.Errorf("%q not in %v", want, v)
}

// TestVectorRootsDiagnostics pins the registry snapshot: an untouched
// registry reports no focus, no factory and empty non-nil collections; a nil
// registry (never constructed) is safe; a focused registry with a live
// manager reports the focus root, its project and the manager's status.
func TestVectorRootsDiagnostics(t *testing.T) {
	var nilRegistry *VectorRoots
	if d := nilRegistry.Diagnostics(); d.Live == nil || d.Closing == nil || len(d.Live) != 0 || len(d.Closing) != 0 {
		t.Errorf("nil registry snapshot = %+v, want empty non-nil collections", d)
	}

	api := newVectorStatusAPI(t)
	vr := api.vectorRootsRegistry()
	t.Cleanup(vr.ShutdownAll)
	vr.LeaveFocus()
	empty := vr.Diagnostics()
	if empty.Focus != "" || empty.FactoryReady || empty.Disabled || empty.Shutdown || empty.Capacity != vectorRootsCapacity {
		t.Errorf("empty registry flags = %+v", empty)
	}
	if empty.Live == nil || empty.Closing == nil || len(empty.Live) != 0 || len(empty.Closing) != 0 {
		t.Errorf("empty registry collections = %+v, want empty non-nil", empty)
	}

	h := newVectorWorktreeHarness(t)
	if err := h.api.SetGitPanelFocus(""); err != nil {
		t.Fatalf("SetGitPanelFocus reset: %v", err)
	}
	mgr, err := h.roots.FocusManager(context.Background())
	if err != nil {
		t.Fatalf("focus manager: %v", err)
	}
	// Let the manager's init settle: WaitReady flips when the collection
	// opens, while the init's background indexing pass is still in flight —
	// and Diagnostics copies each manager's Indexing() outside the registry
	// lock, so a snapshot taken while the pass runs races the later
	// comparison against Manager.Indexing(). Park on the manager's own idle
	// signal (the background pass's count drop wakes the wait) so the
	// snapshot is taken over a quiescent manager; the context bounds a
	// hang, it is not a retry.
	waitForVectorBranch(t, mgr, "main")
	idleCtx, cancelIdle := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancelIdle()
	if err := mgr.WaitIndexingIdle(idleCtx); err != nil {
		t.Fatalf("manager never settled its indexing pass: %v", err)
	}
	live := h.roots.Diagnostics()
	focus := canonicalRoot(h.proj.WorkspacePath)
	if live.Focus != focus || !live.FactoryReady || live.Disabled || live.Shutdown {
		t.Errorf("live registry flags = %+v, want focus %q and a ready factory", live, focus)
	}
	if len(live.Closing) != 0 {
		t.Errorf("Closing = %v, want none", live.Closing)
	}
	if len(live.Live) != 1 {
		t.Fatalf("Live = %+v, want exactly the focus root", live.Live)
	}
	root := live.Live[0]
	if root.Root != focus || !root.Focus || root.ProjectID != h.proj.ID {
		t.Errorf("live root = %+v, want root %q focused under project %q", root, focus, h.proj.ID)
	}
	if root.Status.State == "" {
		t.Errorf("live root carries no status: %+v", root)
	}
	if root.Indexing || mgr.Indexing() {
		t.Errorf("Indexing = %v (Manager.Indexing() = %v), want false over the settled manager", root.Indexing, mgr.Indexing())
	}
	if root.LastUsed.IsZero() {
		t.Error("live root has a zero LastUsed")
	}
}

// TestDiagnosticsBundle_Rendering pins the human header flags and the
// marshal-failure fallback: a truncated dump and an unready backend are
// announced before the machine sections, and a section whose value cannot
// marshal is recorded in place instead of failing the whole bundle.
func TestDiagnosticsBundle_Rendering(t *testing.T) {
	snap := diagnosticsSnapshot{
		Trigger:       DiagnosticsTriggerSignal,
		SectionsReady: false,
		App:           diagnosticsApp{Version: "v1", GitCommit: "abc", BuildDate: "2026-01-01T00:00:00Z", PID: 42, NumGoroutine: 7},
	}
	bundle := string(diagnosticsBundle(snap, "goroutine 1 [running]:\n", true))
	for _, want := range []string{
		"trigger: signal\n",
		"version: v1 (commit abc, built 2026-01-01T00:00:00Z)\n",
		"pid: 42, goroutines: 7\n",
		"sections: PARTIAL",
		"goroutine dump: TRUNCATED at the 512 KiB cap\n",
	} {
		if !strings.Contains(bundle, want) {
			t.Errorf("header missing %q", want)
		}
	}
	if !strings.HasSuffix(bundle, "\n## goroutines\ngoroutine 1 [running]:\n") {
		t.Error("goroutine dump not rendered last with a trailing newline")
	}

	var sb strings.Builder
	writeDiagnosticsSection(&sb, "odd", make(chan int))
	if !strings.Contains(sb.String(), "(marshal failed:") {
		t.Errorf("marshal failure not recorded in place: %q", sb.String())
	}
}
