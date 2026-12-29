package backend

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/core/version"
)

// The three triggers that land in the app-level diagnostics writer. The
// bundle header records which one produced it, so a file found on a user's
// machine says whether the user clicked, sent the signal, or ran the CLI
// flag.
const (
	// DiagnosticsTriggerRPC is the Settings → General "Collect diagnostics"
	// action (the DumpDiagnostics RPC).
	DiagnosticsTriggerRPC = "rpc"
	// DiagnosticsTriggerSignal is the SIGUSR1 handler (darwin/linux,
	// desktop/diagnostics_signal_unix.go).
	DiagnosticsTriggerSignal = "signal"
	// DiagnosticsTriggerEvent is the Windows named-event channel
	// (desktop/diagnostics_signal_windows.go): the CLI --dump-diagnostics
	// dispatch signals the live instance, which writes the same bundle.
	DiagnosticsTriggerEvent = "event"
)

// DiagnosticsDump is the result of DumpDiagnostics: one on-demand app-level
// diagnostics bundle the backend wrote to disk. See
// specs/contracts/desktop-frontend.md and specs/domains/diagnostics.md.
type DiagnosticsDump struct {
	// Path is the bundle file the backend wrote (under
	// <agentDir>/diagnostics/, a UTC-nanosecond-stamped name).
	Path string `json:"path"`
	// Bytes is the bundle size in bytes.
	Bytes int64 `json:"bytes"`
	// Truncated reports the goroutine dump hit its 512 KiB cap — the stack
	// evidence is complete for the captured prefix only.
	Truncated bool `json:"truncated"`
	// Trigger names the writer's entry point: "rpc", "signal", or "event".
	Trigger string `json:"trigger"`
}

// DumpDiagnostics writes one app-level diagnostics bundle and returns where it
// landed: the all-goroutine stack dump paired with a JSON snapshot of the
// running app — process/version facts, the active project, every session
// with its live-work flags, the projects, the MCP servers' gateway status,
// the skill/agent catalog bookkeeping, and the per-root vector-index registry
// (focus, live and draining roots, per-root indexing status). Nothing here
// is automatic; the writers are this RPC and the armed on-demand channels
// (SIGUSR1 on darwin/linux, the Windows named event).
//
// Available in No Project mode too — the app-level view is exactly what a
// CHAT-mode user can offer support. Every section is always present and
// best-effort: a section whose source is unavailable (a backend that has not
// finished initializing, a store already closed) carries an `error` field
// instead of failing the bundle (the seed-backed sections are empty with
// `error: "backend not ready"` until Init publishes the seed, while `app` and
// `vector_roots` are read without the seed). Every lock-taking section runs
// under a bounded timeout, so a backend lock hang — the case the signal
// handler exists for — still yields a bundle (the timed-out section carries
// `error: "section timed out"`), and the goroutine dump is captured first and
// can never block.
func (f *FrontendAPI) DumpDiagnostics() (DiagnosticsDump, error) {
	f.seedAcquire()
	return f.writeDiagnosticsBundle(DiagnosticsTriggerRPC)
}

// WriteDiagnostics is the non-RPC entry point — the desktop on-demand
// channels (the darwin/linux SIGUSR1 loop, the Windows named-event loop)
// write the same bundle with their trigger recorded. Unlike the RPC it
// does NOT wait for the seed: a hang DURING startup is precisely when the
// goroutine dump matters most, so the snapshot degrades section by section
// (see diagnosticsSnapshot) instead of blocking. On the Lifecycle to stay
// off the Wails RPC surface.
func (l *FrontendAPILifecycle) WriteDiagnostics(trigger string) (DiagnosticsDump, error) {
	return l.f.writeDiagnosticsBundle(trigger)
}

// SetDiagnosticsAgentDir records the agent directory the pre-Init signal path
// writes its bundle under, since the seed field agentDir only exists once Init
// runs. desktop Startup calls it right after Phase 0 resolves the directory
// (config.AgentDir()) and before the SIGUSR1 handler is armed, so a signal
// during the startup window still writes a bundle. On the Lifecycle to stay
// off the Wails RPC surface.
func (l *FrontendAPILifecycle) SetDiagnosticsAgentDir(dir string) {
	l.f.diagnosticsPreSeedDir = dir
}

// diagnosticsAgentDir resolves the diagnostics output directory. With the seed
// published it reads the seed field f.agentDir under configMu (the
// seedPublished happens-before edge). Before Init it falls back to the
// dedicated pre-seed directory set before the signal handler was armed. Empty
// means there is nowhere to write.
func (f *FrontendAPI) diagnosticsAgentDir() string {
	if f.seedPublished.Load() {
		f.configMu.RLock()
		dir := f.agentDir
		f.configMu.RUnlock()
		return dir
	}
	return f.diagnosticsPreSeedDir
}

// writeDiagnosticsBundle is the one writer behind both triggers: goroutine
// dump, snapshot, render, write 0600 under config.DiagnosticsDir.
func (f *FrontendAPI) writeDiagnosticsBundle(trigger string) (DiagnosticsDump, error) {
	agentDir := f.diagnosticsAgentDir()
	if agentDir == "" {
		return DiagnosticsDump{}, errors.New("agent directory not set")
	}
	// Capture the goroutine dump FIRST: it is a pure runtime.Stack and can
	// never block, while the snapshot sections take backend locks that may be
	// the very hang this bundle exists to diagnose. See diagnosticsSnapshot
	// for the per-section timeout.
	dump, truncated := vectorindex.GoroutineDump()
	snap := f.diagnosticsSnapshot(trigger, agentDir)
	bundle := diagnosticsBundle(snap, dump, truncated)

	dir := config.DiagnosticsDir(agentDir)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return DiagnosticsDump{}, fmt.Errorf("create diagnostics directory: %w", err)
	}
	// Nanosecond timestamp: two collections inside one second must not
	// collide. O_EXCL keeps the 0600 guarantee honest — the mode applies to
	// a file this call creates, never to a pre-existing one — and evidence
	// is never overwritten.
	name := "c0wrk-" + time.Now().UTC().Format("20060102T150405.000000000Z") + ".txt"
	path := filepath.Join(dir, name)
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return DiagnosticsDump{}, fmt.Errorf("create diagnostics bundle: %w", err)
	}
	if _, err := file.Write(bundle); err != nil {
		_ = file.Close()
		return DiagnosticsDump{}, fmt.Errorf("write diagnostics bundle: %w", err)
	}
	if err := file.Close(); err != nil {
		return DiagnosticsDump{}, fmt.Errorf("close diagnostics bundle: %w", err)
	}

	f.diagnosticsLogger().Info("diagnostics bundle written",
		"trigger", trigger, "path", path, "bytes", len(bundle), "dump_truncated", truncated)
	return DiagnosticsDump{Path: path, Bytes: int64(len(bundle)), Truncated: truncated, Trigger: trigger}, nil
}

// diagnosticsLogger is the seed-free logger for the diagnostics writer: the
// signal path may run before Init published the seed, where f.log()'s
// seedAcquire would park the handler goroutine for the whole startup. With
// the seed published the read is ordered exactly like f.log(); without it
// there is no session log to write into yet, so the default logger (stderr,
// captured by crashlog) is the honest destination.
func (f *FrontendAPI) diagnosticsLogger() *slog.Logger {
	if f.seedPublished.Load() {
		return f.log()
	}
	return slog.Default()
}

// --- snapshot sections -------------------------------------------------------

// diagnosticsSnapshot is the machine part of the bundle: one JSON object per
// section, rendered under its own heading. The header-only fields (collected,
// trigger, the ready flag) drive the human header; collected and the ready
// flag ALSO ride the app section so the machine part is self-describing.
type diagnosticsSnapshot struct {
	Collected     time.Time
	Trigger       string
	SectionsReady bool

	App          diagnosticsApp          `json:"app"`
	Sessions     diagnosticsSessions     `json:"sessions"`
	Projects     diagnosticsProjects     `json:"projects"`
	MCP          diagnosticsMCP          `json:"mcp"`
	Capabilities diagnosticsCapabilities `json:"capability_catalog"`
	VectorRoots  VectorRootsDiagnostics  `json:"vector_roots"`
}

// diagnosticsApp is the process-level header: build identity, runtime facts,
// memory, and the active project.
type diagnosticsApp struct {
	Version   string `json:"version"`
	GitCommit string `json:"git_commit"`
	BuildDate string `json:"build_date"`
	PID       int    `json:"pid"`
	GoVersion string `json:"go_version"`
	GOOS      string `json:"goos"`
	GOArch    string `json:"go_arch"`
	// Collected is the snapshot's UTC instant; SectionsReady reports whether
	// the seed-backed sections (sessions, projects, MCP, capabilities) were
	// read from a published seed — false means they carry an explicit
	// "backend not ready" error instead.
	Collected     time.Time `json:"collected"`
	SectionsReady bool      `json:"sections_ready"`
	NumGoroutine  int       `json:"num_goroutine"`
	// HeapAlloc / Sys / NumGC come from one runtime.ReadMemStats call.
	HeapAlloc uint64 `json:"heap_alloc_bytes"`
	Sys       uint64 `json:"sys_bytes"`
	NumGC     uint32 `json:"num_gc"`
	AgentDir  string `json:"agent_dir"`
	// ConfigPath and LogLevel are seed fields: empty before Init.
	ConfigPath string `json:"config_path,omitempty"`
	LogLevel   string `json:"log_level,omitempty"`
	// ActiveProject is nil until the seed is published.
	ActiveProject *diagnosticsActiveProject `json:"active_project"`
	// Error records a bounded section that did not settle in time (a backend
	// lock hang): the section renders with its process facts only.
	Error string `json:"error,omitempty"`
}

// diagnosticsActiveProject identifies the project the backend is switched to.
type diagnosticsActiveProject struct {
	ID        string `json:"id"`
	Name      string `json:"name,omitempty"`
	Path      string `json:"path,omitempty"`
	NoProject bool   `json:"no_project"`
}

// diagnosticsSessions lists every session with its persisted status flags and
// the manager's live-work view (a running task, a compaction, a hung stop).
type diagnosticsSessions struct {
	Count      int                  `json:"count"`
	Active     int                  `json:"active"`
	Unfinished int                  `json:"unfinished"`
	Hung       int                  `json:"hung"`
	Sessions   []diagnosticsSession `json:"sessions"`
	Error      string               `json:"error,omitempty"`
}

// diagnosticsSession is one session row.
type diagnosticsSession struct {
	ID                   string `json:"id"`
	ProjectID            string `json:"project_id"`
	Name                 string `json:"name"`
	Active               bool   `json:"active"`
	Archived             bool   `json:"archived"`
	Pinned               bool   `json:"pinned"`
	HasUnfinishedTask    bool   `json:"has_unfinished_task"`
	UnfinishedTaskStatus string `json:"unfinished_task_status,omitempty"`
	Model                string `json:"model,omitempty"`
	LastActiveAt         string `json:"last_active_at"`
	// Compacting / Hung come from the manager's in-memory active-session
	// view (sessions with live background work only).
	Compacting bool `json:"compacting,omitempty"`
	Hung       bool `json:"hung,omitempty"`
}

// diagnosticsProject is one registered project.
type diagnosticsProject struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	WorkspacePath string `json:"workspace_path,omitempty"`
	IsExternal    bool   `json:"is_external"`
	IsNoProject   bool   `json:"is_no_project"`
	Active        bool   `json:"active"`
}

// diagnosticsProjects is the projects section: the registered projects plus an
// explicit error when the source is unavailable (unpublished seed, a failing
// list). Without the error an empty list would be indistinguishable from "no
// projects configured".
type diagnosticsProjects struct {
	Projects []diagnosticsProject `json:"projects"`
	Error    string               `json:"error,omitempty"`
}

// diagnosticsMCP is the MCP gateway status — the same secret-free wire shape
// GetMCPStatus serves (name, transport, connection state, tool names, error,
// per-context modes; never args, env or headers). Error marks an unavailable
// source (unpublished seed, timed-out section) so an empty server list is not
// read as "nothing configured".
type diagnosticsMCP struct {
	Servers []MCPServerStatusInfo `json:"servers"`
	Error   string                `json:"error,omitempty"`
}

// diagnosticsCapabilities is the skill/agent half: the active workspace's
// discovery sets with the resolved names, plus the catalog's bookkeeping.
type diagnosticsCapabilities struct {
	Workspace string   `json:"workspace,omitempty"`
	SkillDirs []string `json:"skill_dirs"`
	AgentDirs []string `json:"agent_dirs"`
	Skills    []string `json:"skills"`
	Agents    []string `json:"agents"`
	// Catalog is nil when discovery scans without a catalog (bare builders).
	Catalog *core.CapabilityCatalogDiagnostics `json:"catalog,omitempty"`
	Error   string                             `json:"error,omitempty"`
}

// diagnosticsSectionTimeout bounds each snapshot section so a backend lock
// hang (the case the signal handler exists for) cannot silence the bundle.
// A variable so tests can shorten it.
var diagnosticsSectionTimeout = 2 * time.Second

// diagnosticsSectionTimeoutError is the error recorded on a section whose
// builder did not settle within diagnosticsSectionTimeout.
const diagnosticsSectionTimeoutError = "section timed out"

// boundedDiagnosticsSection runs build in its own goroutine and returns its
// result when it settles within diagnosticsSectionTimeout; on timeout it
// returns onTimeout. The timed-out goroutine is left parked on whatever lock
// it was waiting for — sections are read-only, so it has no write side — and
// never blocks the bundle.
func boundedDiagnosticsSection[T any](build, onTimeout func() T) T {
	done := make(chan T, 1)
	go func() { done <- build() }()
	timer := time.NewTimer(diagnosticsSectionTimeout)
	defer timer.Stop()
	select {
	case v := <-done:
		return v
	case <-timer.C:
		return onTimeout()
	}
}

// diagnosticsSnapshot assembles the bundle's machine part. The app header and
// the vector registry are read without the seed (the registry's own lock
// guards it); the seed-backed sections (sessions, projects, MCP, capabilities)
// are filled only once the seed is published and carry an explicit "backend
// not ready" error otherwise — the signal path must never block on
// seedAcquire, and it must never read a seed field without the happens-before
// edge. Each section runs under a bounded timeout (boundedDiagnosticsSection)
// so a backend lock hang cannot silence the bundle; a timed-out section
// carries `error: "section timed out"`.
func (f *FrontendAPI) diagnosticsSnapshot(trigger, agentDir string) diagnosticsSnapshot {
	ready := f.seedPublished.Load()
	collected := time.Now().UTC()
	snap := diagnosticsSnapshot{
		Collected:     collected,
		Trigger:       trigger,
		SectionsReady: ready,
	}

	// App facts are read first; on timeout render what remains of the header
	// with the process-level collected instant and ready flag.
	snap.App = boundedDiagnosticsSection(
		func() diagnosticsApp { return f.diagnosticsAppSection(collected, ready, agentDir) },
		func() diagnosticsApp {
			return diagnosticsApp{Collected: collected, SectionsReady: ready, Error: diagnosticsSectionTimeoutError}
		},
	)

	// The registry pointer is guarded by vectorRootsMu; a registry that was
	// never constructed leaves the zero snapshot (the method is nil-safe).
	snap.VectorRoots = boundedDiagnosticsSection(
		func() VectorRootsDiagnostics {
			f.vectorRootsMu.Lock()
			vr := f.vectorRoots
			f.vectorRootsMu.Unlock()
			return vr.Diagnostics()
		},
		func() VectorRootsDiagnostics {
			return VectorRootsDiagnostics{Live: []VectorRootDiagnostics{}, Closing: []string{}, Error: diagnosticsSectionTimeoutError}
		},
	)

	if !ready {
		snap.Sessions = diagnosticsSessions{Sessions: []diagnosticsSession{}, Error: "backend not ready"}
		snap.Projects = diagnosticsProjects{Projects: []diagnosticsProject{}, Error: "backend not ready"}
		snap.MCP = diagnosticsMCP{Servers: []MCPServerStatusInfo{}, Error: "backend not ready"}
		snap.Capabilities = diagnosticsCapabilities{SkillDirs: []string{}, AgentDirs: []string{}, Skills: []string{}, Agents: []string{}, Error: "backend not ready"}
		return snap
	}
	snap.Projects = boundedDiagnosticsSection(
		func() diagnosticsProjects { return f.diagnosticsProjectsSection() },
		func() diagnosticsProjects {
			return diagnosticsProjects{Projects: []diagnosticsProject{}, Error: diagnosticsSectionTimeoutError}
		},
	)
	snap.Sessions = boundedDiagnosticsSection(
		func() diagnosticsSessions { return f.diagnosticsSessionsSection() },
		func() diagnosticsSessions {
			return diagnosticsSessions{Sessions: []diagnosticsSession{}, Error: diagnosticsSectionTimeoutError}
		},
	)
	snap.MCP = boundedDiagnosticsSection(
		func() diagnosticsMCP { return f.diagnosticsMCPSection() },
		func() diagnosticsMCP {
			return diagnosticsMCP{Servers: []MCPServerStatusInfo{}, Error: diagnosticsSectionTimeoutError}
		},
	)
	snap.Capabilities = boundedDiagnosticsSection(
		func() diagnosticsCapabilities { return f.diagnosticsCapabilitiesSection() },
		func() diagnosticsCapabilities {
			return diagnosticsCapabilities{SkillDirs: []string{}, AgentDirs: []string{}, Skills: []string{}, Agents: []string{}, Error: diagnosticsSectionTimeoutError}
		},
	)
	f.fillActiveProjectName(&snap)
	return snap
}

// diagnosticsAppSection reads the process facts. Seed fields (config path,
// log level, active project) are included only with the seed published. The
// agent directory is the resolved value the writer already read under the
// seedPublished edge (or the pre-seed directory), so the section reports the
// same directory the bundle is written under.
func (f *FrontendAPI) diagnosticsAppSection(collected time.Time, ready bool, agentDir string) diagnosticsApp {
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	app := diagnosticsApp{
		Version:       version.Version,
		GitCommit:     version.GitCommit,
		BuildDate:     version.BuildDate,
		PID:           os.Getpid(),
		GoVersion:     runtime.Version(),
		GOOS:          runtime.GOOS,
		GOArch:        runtime.GOARCH,
		Collected:     collected,
		SectionsReady: ready,
		NumGoroutine:  runtime.NumGoroutine(),
		HeapAlloc:     ms.HeapAlloc,
		Sys:           ms.Sys,
		NumGC:         ms.NumGC,
		AgentDir:      agentDir,
	}
	if !ready {
		return app
	}
	f.configMu.RLock()
	if f.config != nil {
		app.LogLevel = f.config.LogLevel
	}
	f.configMu.RUnlock()
	app.ConfigPath = f.configPath
	f.activeProjectMu.RLock()
	id, path := f.activeProjectID, f.activeProjectPath
	f.activeProjectMu.RUnlock()
	app.ActiveProject = &diagnosticsActiveProject{ID: id, Path: path, NoProject: id == project.NoProjectID}
	return app
}

// diagnosticsProjectsSection lists the registered projects with the active
// one flagged. A missing manager (No Project only before provisioning, or a
// failed startup) yields an empty list; a ListProjects failure records its
// cause in the section's error field rather than a synthetic row.
func (f *FrontendAPI) diagnosticsProjectsSection() diagnosticsProjects {
	out := diagnosticsProjects{Projects: []diagnosticsProject{}}
	if f.projectManager == nil {
		return out
	}
	projects, err := f.projectManager.ListProjects()
	if err != nil {
		out.Error = err.Error()
		return out
	}
	f.activeProjectMu.RLock()
	activeID := f.activeProjectID
	f.activeProjectMu.RUnlock()
	for _, p := range projects {
		out.Projects = append(out.Projects, diagnosticsProject{
			ID:            p.ID,
			Name:          p.Name,
			WorkspacePath: p.WorkspacePath,
			IsExternal:    p.IsExternal,
			IsNoProject:   p.IsNoProject,
			Active:        p.ID == activeID,
		})
	}
	return out
}

// diagnosticsSessionsSection joins the persisted session list with the
// manager's in-memory live-work view. A store error is recorded, not fatal.
func (f *FrontendAPI) diagnosticsSessionsSection() diagnosticsSessions {
	out := diagnosticsSessions{Sessions: []diagnosticsSession{}}
	sessions, err := f.ListAllSessions()
	if err != nil {
		out.Error = err.Error()
	}
	live := make(map[string]session.ActiveSessionInfo)
	if f.appCell() != nil && f.app.Manager() != nil {
		for _, a := range f.app.Manager().ActiveSessions() {
			live[a.ID] = a
		}
	}
	for _, s := range sessions {
		row := diagnosticsSession{
			ID:                   s.ID,
			ProjectID:            s.ProjectID,
			Name:                 s.Name,
			Active:               s.Active,
			Archived:             s.Archived,
			Pinned:               s.Pinned,
			HasUnfinishedTask:    s.HasUnfinishedTask,
			UnfinishedTaskStatus: s.UnfinishedTaskStatus,
			Model:                s.Model,
			LastActiveAt:         s.LastActiveAt,
		}
		if a, ok := live[s.ID]; ok {
			row.Compacting = a.Compacting
			row.Hung = a.Hung
		}
		if s.Active {
			out.Active++
		}
		if s.HasUnfinishedTask {
			out.Unfinished++
		}
		if row.Hung {
			out.Hung++
		}
		out.Sessions = append(out.Sessions, row)
	}
	out.Count = len(out.Sessions)
	return out
}

// diagnosticsMCPSection is GetMCPStatus verbatim — already secret-free.
func (f *FrontendAPI) diagnosticsMCPSection() diagnosticsMCP {
	servers := f.GetMCPStatus()
	if servers == nil {
		servers = []MCPServerStatusInfo{}
	}
	return diagnosticsMCP{Servers: servers}
}

// diagnosticsCapabilitiesSection snapshots the active workspace's discovery
// sets and the catalog bookkeeping WITHOUT building, probing, scanning or
// arming anything through the catalog: a diagnostics dump must not change the
// state it reports (specs/domains/diagnostics.md). With a wired catalog the
// skill/agent lists come from its already-cached sets only, and a cold or
// stale cache leaves the list empty with an explicit cold error; bare
// builders (no catalog, tests) fall back to the direct descriptor getters.
// The lists are the RPCs' public rosters: `hidden: true` Subagent Profiles
// are excluded, the way ListAgents excludes them.
// Called only with the seed published, so f.builder()'s seedAcquire is a
// single atomic load.
func (f *FrontendAPI) diagnosticsCapabilitiesSection() diagnosticsCapabilities {
	out := diagnosticsCapabilities{SkillDirs: []string{}, AgentDirs: []string{}, Skills: []string{}, Agents: []string{}}
	f.activeProjectMu.RLock()
	out.Workspace = f.activeProjectPath
	f.activeProjectMu.RUnlock()
	b := f.builder()
	if b == nil {
		out.Error = "orchestrator builder not available"
		return out
	}
	out.SkillDirs = b.SkillDirsForWorkspace(out.Workspace, out.Workspace)
	out.AgentDirs = b.AgentDirsForWorkspace(out.Workspace)
	cat := b.CapabilityCatalog()
	if cat == nil {
		for _, d := range b.GetSkillDescriptors(out.SkillDirs) {
			out.Skills = append(out.Skills, d.Name)
		}
		for _, d := range b.GetAgentDescriptors(out.AgentDirs) {
			if d.Hidden {
				continue // the public roster, as ListAgents serves it
			}
			out.Agents = append(out.Agents, d.Name)
		}
		return out
	}
	// Snapshot the catalog FIRST (a pure read), then serve the descriptor
	// lists from its cached sets only — no probe, scan, watch or build.
	snapshot := cat.Diagnostics()
	out.Catalog = &snapshot
	cold := false
	if ds, ok := cat.CachedSkillDescriptors(out.SkillDirs); ok {
		for _, d := range ds {
			out.Skills = append(out.Skills, d.Name)
		}
	} else {
		cold = true
	}
	if ds, ok := cat.CachedAgentDescriptors(out.AgentDirs); ok {
		for _, d := range ds {
			if d.Hidden {
				continue // the public roster, as ListAgents serves it
			}
			out.Agents = append(out.Agents, d.Name)
		}
	} else {
		cold = true
	}
	if cold {
		out.Error = "catalog cold: skill/agent sets not cached"
	}
	return out
}

// fillActiveProjectName resolves the active project's display name from the
// projects section (one list read serves both).
func (f *FrontendAPI) fillActiveProjectName(snap *diagnosticsSnapshot) {
	if snap.App.ActiveProject == nil {
		return
	}
	for _, p := range snap.Projects.Projects {
		if p.ID == snap.App.ActiveProject.ID {
			snap.App.ActiveProject.Name = p.Name
			return
		}
	}
}

// --- rendering ---------------------------------------------------------------

// diagnosticsBundle renders the bundle file: a human header (the trigger, the
// build identity, the truncated flag), one JSON block per snapshot section,
// then the all-goroutine stack dump — the same dump the vector-index bundle
// and the stall watchdog carry.
func diagnosticsBundle(snap diagnosticsSnapshot, dump string, truncated bool) []byte {
	var sb strings.Builder
	sb.WriteString("c0wrk diagnostics\n")
	sb.WriteString("collected: " + snap.Collected.Format(time.RFC3339Nano) + "\n")
	sb.WriteString("trigger: " + snap.Trigger + "\n")
	fmt.Fprintf(&sb, "version: %s (commit %s, built %s)\n", snap.App.Version, snap.App.GitCommit, snap.App.BuildDate)
	fmt.Fprintf(&sb, "pid: %d, goroutines: %d\n", snap.App.PID, snap.App.NumGoroutine)
	if !snap.SectionsReady {
		sb.WriteString("sections: PARTIAL — the backend had not finished initializing (seed unpublished); sessions/projects/mcp/capability_catalog are empty or not-ready, app and vector_roots are read without the seed\n")
	}
	if truncated {
		sb.WriteString("goroutine dump: TRUNCATED at the 512 KiB cap\n")
	}
	writeDiagnosticsSection(&sb, "app", snap.App)
	writeDiagnosticsSection(&sb, "sessions", snap.Sessions)
	writeDiagnosticsSection(&sb, "projects", snap.Projects)
	writeDiagnosticsSection(&sb, "mcp", snap.MCP)
	writeDiagnosticsSection(&sb, "capability_catalog", snap.Capabilities)
	writeDiagnosticsSection(&sb, "vector_roots", snap.VectorRoots)
	sb.WriteString("\n## goroutines\n")
	sb.WriteString(dump)
	if !strings.HasSuffix(dump, "\n") {
		sb.WriteString("\n")
	}
	return []byte(sb.String())
}

// writeDiagnosticsSection renders one `## <name>` heading followed by the
// section's indented JSON (a marshal failure is recorded in place — the
// bundle still carries every other section).
func writeDiagnosticsSection(sb *strings.Builder, name string, v any) {
	fmt.Fprintf(sb, "\n## %s\n", name)
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Fprintf(sb, "(marshal failed: %v)\n", err)
		return
	}
	sb.Write(b)
	sb.WriteByte('\n')
}
