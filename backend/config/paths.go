// Package config provides configuration loading and validation for the agent.
package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/internal/fsutil"
	"github.com/v0lka/fl1nt/pathutil"
)

// noProjectID is the well-known identifier for the "No Project"
// pseudo-project, defined here to avoid importing project (circular dep) or
// core (config stays low-level).
const noProjectID = "__no_project__"

// ManagedWorktreesDir returns the LEGACY checkout-local container; new
// provisioning uses NewManagedWorktreesDir. See
// specs/domains/session-worktrees.md.
func ManagedWorktreesDir(repoRoot string) string {
	return filepath.Join(repoRoot, core.WorktreesRelativePath)
}

// ManagedWorktreePath validates a portable single-component identity and derives
// its path. Existing symlinks cannot redirect the container or tree.
func ManagedWorktreePath(repoRoot, name string) (string, error) {
	if !filepath.IsAbs(repoRoot) || filepath.Clean(repoRoot) != repoRoot {
		return "", errors.New("worktree repository root must be an absolute clean path")
	}
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	container := ManagedWorktreesDir(repoRoot)
	path := filepath.Join(container, name)
	for _, candidate := range []string{container, path} {
		fi, err := os.Lstat(candidate)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("inspect managed worktree path: %w", err)
		}
		if err == nil && (fi.Mode()&os.ModeSymlink != 0 || !fi.IsDir()) {
			return "", errors.New("managed worktree path must be a directory, not a symlink")
		}
		within, err := IsWithinPath(repoRoot, candidate)
		if err != nil {
			return "", fmt.Errorf("validate managed worktree containment: %w", err)
		}
		if !within {
			return "", errors.New("managed worktree escapes repository")
		}
	}
	return path, nil
}

// ManagedWorktreeLegacyPath derives the historical checkout-local path
// (<repo>/.worktrees/<name>) from the portable name alone, WITHOUT
// inspecting the container — proposed/pre-durable bindings are validated
// lexically; on-disk hardening lives in ManagedWorktreePath.
func ManagedWorktreeLegacyPath(repoRoot, name string) (string, error) {
	if !filepath.IsAbs(repoRoot) || filepath.Clean(repoRoot) != repoRoot {
		return "", errors.New("worktree repository root must be an absolute clean path")
	}
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	return filepath.Join(ManagedWorktreesDir(repoRoot), name), nil
}

// ValidateManagedWorktreeName enforces the portable single-component
// identity rules everywhere a worktree name meets a path — the name ALONE,
// no filesystem state, so resolution is never gated by an unrelated
// container's on-disk state.
func ValidateManagedWorktreeName(name string) error {
	if name == "" || len(name) > 120 || name[0] == '.' || name[0] == '-' || strings.HasSuffix(name, ".") {
		return errors.New("invalid managed worktree name")
	}
	for _, c := range name {
		isAlnum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlnum && c != '-' && c != '_' && c != '.' {
			return errors.New("invalid managed worktree name")
		}
	}
	// Windows device names are invalid even on a Unix creator: persisted
	// identities must remain portable across supported desktop platforms.
	stem := strings.ToUpper(strings.SplitN(name, ".", 2)[0])
	if stem == "CON" || stem == "PRN" || stem == "AUX" || stem == "NUL" ||
		(len(stem) == 4 && (strings.HasPrefix(stem, "COM") || strings.HasPrefix(stem, "LPT")) && stem[3] >= '1' && stem[3] <= '9') {
		return errors.New("reserved managed worktree name")
	}
	return nil
}

// NewManagedWorktreesDir resolves the container for newly created trees only.
// The override replaces the projects base, not project identity or tree names.
func NewManagedWorktreesDir(agentDir, projectID, override string) (string, error) {
	if err := ValidateManagedWorktreeName(projectID); err != nil {
		return "", fmt.Errorf("invalid worktree project id: %w", err)
	}
	base := override
	if base == "" {
		base = ProjectsDir(agentDir)
	}
	if !filepath.IsAbs(base) || filepath.Clean(base) != base {
		return "", errors.New("git.worktrees_root must be an absolute clean path")
	}
	// Resolve existing operator/system prefixes once. Every descendant is
	// subsequently validated against this concrete container.
	base = pathutil.ResolveExistingPrefix(base)
	container := filepath.Join(base, projectID, core.ProjectWorktreesSegment)
	if err := core.ValidateWorktreeContainerPath(container, filepath.Join(container, "probe")); err != nil {
		return "", err
	}
	return container, nil
}

// CheckProjectWorktreesReleased prevents recursive project-data cleanup from
// bypassing the explicit worktree removal/dirty-loss confirmation protocol.
func CheckProjectWorktreesReleased(agentDir, projectID string) error {
	container, err := NewManagedWorktreesDir(agentDir, projectID, "")
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(container)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect project worktrees before deletion: %w", err)
	}
	for _, entry := range entries {
		if entry.Name() != core.WorktreeRepositoryMarker {
			return errors.New("project still contains managed worktrees; remove them explicitly before deleting the project")
		}
	}
	return nil
}

// WorktreePathInContainer constructs a portable tree identity within a container.
func WorktreePathInContainer(container, name string) (string, error) {
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	path := filepath.Join(container, name)
	if err := core.ValidateWorktreeContainerPath(container, path); err != nil {
		return "", err
	}
	return path, nil
}

// ManagedWorktreeNameFromPath recognizes legacy and repository-marked containers,
// independently of current configuration. A missing tree remains recognizable.
func ManagedWorktreeNameFromPath(repoRoot, ws string) (string, error) {
	if !filepath.IsAbs(repoRoot) || filepath.Clean(repoRoot) != repoRoot {
		return "", errors.New("worktree repository root must be an absolute clean path")
	}
	name := filepath.Base(ws)
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	if !core.IsManagedWorktreePath(repoRoot, ws) {
		return "", errors.New("path is not in a managed worktree container of this repository")
	}
	return name, nil
}

// ManagedWorktreeNameFromPathProject recognizes a durable managed tree of
// the given project independently of the on-disk repository marker and of
// current configuration (legacy checkout-local, repository-marked, or
// project-scoped layout): recorded identities the app wrote must stay
// decodable, so recognition never depends on a mutable marker file; foreign
// paths are still refused. See specs/domains/session-worktrees.md.
func ManagedWorktreeNameFromPathProject(repoRoot, projectID, ws string) (string, error) {
	if !filepath.IsAbs(repoRoot) || filepath.Clean(repoRoot) != repoRoot {
		return "", errors.New("worktree repository root must be an absolute clean path")
	}
	name := filepath.Base(ws)
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	if core.IsManagedWorktreePath(repoRoot, ws) {
		return name, nil
	}
	if ValidateManagedWorktreeName(projectID) == nil && core.IsProjectScopedWorktreePath(projectID, ws) {
		// A new-container tree is always outside the checkout (provisioning
		// enforces it); a recorded path that lands inside the repository is
		// inconsistent with every legitimate binding and is refused.
		if within, err := IsWithinPath(repoRoot, ws); err == nil && within {
			return "", errors.New("managed worktree path must be outside the repository")
		}
		return name, nil
	}
	return "", errors.New("path is not in a managed worktree container of this repository")
}

// ManagedWorktreeRootForPath finds a managed ancestor and validates the whole
// descendant path with symlink-aware containment; no foreign roots admitted.
func ManagedWorktreeRootForPath(repoRoot, path string) (string, bool) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", false
	}
	for candidate := path; ; candidate = filepath.Dir(candidate) {
		if _, err := ManagedWorktreeNameFromPath(repoRoot, candidate); err == nil {
			within, err := IsWithinPath(candidate, path)
			return candidate, err == nil && within
		}
		if filepath.Dir(candidate) == candidate {
			break
		}
	}
	return "", false
}

// WorktreeVectorIndexPath returns a managed worktree's LEGACY vector-index
// storage root: <project vector index>/worktrees/<name>. New attaches never
// derive a live store from it — since ADR-104 stage 2 (owner/view), a
// worktree shares the PROJECT's store: snapshot-keyed corpora (read-only)
// plus its per-root overlay keyed by the tree's root fingerprint inside the
// shared tree (see core/vectorindex overlayRootKey). The path survives for
// CLEANUP ONLY: deleteWorktreeVectorIndex removes a released tree's legacy
// root (pre-shared-store builds) on tree deletion; project deletion removes
// the whole project vector dir, legacy roots included. See
// specs/decisions/104-content-addressed-vector-store.md and
// specs/domains/session-worktrees.md.
func WorktreeVectorIndexPath(agentDir, projectID, name string) (string, error) {
	if projectID == "" {
		return "", errors.New("project id is required for a worktree vector index path")
	}
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	return filepath.Join(ProjectVectorIndexPath(agentDir, projectID), "worktrees", name), nil
}

// WorktreeEmbeddingCachePath returns a managed worktree's LEGACY per-tree
// content-addressed embedding-cache dir, INSIDE the tree's legacy storage
// root (<project vector index>/worktrees/<name>/embedding_cache). Since
// ADR-104 stage 2, a worktree's manager uses the PROJECT's shared cache
// (ProjectEmbeddingCachePath) — the content-addressed cache is keyed by
// embedding-era + text hash and needs no per-tree copies. This path
// survives for CLEANUP ONLY (deleteWorktreeVectorIndex on tree release).
// The pre-fix sibling location is cleaned up via
// LegacyWorktreeEmbeddingCachePath. See specs/decisions/104-content-addressed-vector-store.md
// and specs/domains/session-worktrees.md.
func WorktreeEmbeddingCachePath(agentDir, projectID, name string) (string, error) {
	if projectID == "" {
		return "", errors.New("project id is required for a worktree embedding cache path")
	}
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	storage, err := WorktreeVectorIndexPath(agentDir, projectID, name)
	if err != nil {
		return "", err
	}
	return filepath.Join(storage, "embedding_cache"), nil
}

// LegacyWorktreeEmbeddingCacheDir returns the pre-containment-fix per-tree
// cache CONTAINER — the `-worktrees` sibling of the checkout's cache dir.
// Nothing derives a live cache root from it; the dead-worktree GC
// (backend/vector_dead_worktrees.go) enumerates its entries as recorded
// tree names and removes the empty container once no live tree references
// it (ADR-165).
func LegacyWorktreeEmbeddingCacheDir(agentDir, projectID string) string {
	if projectID == "" {
		return ""
	}
	projectCache := ProjectEmbeddingCachePath(agentDir, projectID)
	return filepath.Join(filepath.Dir(projectCache), filepath.Base(projectCache)+"-worktrees")
}

// LegacyWorktreeEmbeddingCachePath returns the pre-containment-fix per-tree
// cache location — a sibling of the checkout's cache dir that
// core/vectorindex always refused, so entries there were never read or
// written. Cleanup-only (deleteWorktreeVectorIndex on tree release); never
// derive a live cache root from it.
func LegacyWorktreeEmbeddingCachePath(agentDir, projectID, name string) (string, error) {
	if projectID == "" {
		return "", errors.New("project id is required for a worktree embedding cache path")
	}
	if err := ValidateManagedWorktreeName(name); err != nil {
		return "", err
	}
	return filepath.Join(LegacyWorktreeEmbeddingCacheDir(agentDir, projectID), name), nil
}

// WorkspaceSegment is the workspace directory name ("Workspace" under the
// project dir; No Project uses NoProjectWorkspaceSegment per session).
const WorkspaceSegment = "Workspace"

// NoProjectWorkspaceSegment is the directory name for per-session No Project
// workspace directories (<sessionID>/workspace/).
const NoProjectWorkspaceSegment = "workspace"

// --- Top-level ~/.c0wrk/ paths ---------------------------------------------

// AgentDir returns the canonical agent data directory (~/.c0wrk), falling
// back to "./" + DefaultAgentDir without a home. Single source of truth —
// every other helper takes the returned value as its agentDir argument;
// never recompute it inline.
func AgentDir() string {
	homeDir, err := os.UserHomeDir()
	if err != nil {
		homeDir = "."
	}
	return filepath.Join(homeDir, DefaultAgentDir)
}

// ConfigPath returns the path to config.yaml within the agent directory.
func ConfigPath(agentDir string) string {
	return filepath.Join(agentDir, "config.yaml")
}

// DeviceIDPath returns the stable, non-secret Device Authorization Grant identifier path.
func DeviceIDPath(agentDir string) string {
	return filepath.Join(agentDir, "device_id")
}

// KimiAuthRegionRejectionPath returns the non-secret durable region-mismatch
// marker of the pre-instances single kimi subscription.
func KimiAuthRegionRejectionPath(agentDir string) string {
	return filepath.Join(agentDir, "kimi_auth_region_rejection.json")
}

// KimiAuthRegionInstanceRejectionPath returns the per-instance durable
// region-mismatch marker for kimi instance <instance>. The instance segment
// feeds a filename, so it must match the provider-instance name contract
// (ValidProviderInstanceName) — an invalid name fails closed instead of
// returning a path that escapes the marker's agentDir scoping; the config
// boundary validates every name at load and save, this re-check keeps every
// future caller honest.
func KimiAuthRegionInstanceRejectionPath(agentDir, instance string) (string, error) {
	if !ValidProviderInstanceName(instance) {
		return "", fmt.Errorf("kimi region-rejection instance name %q is not a valid provider-instance name", instance)
	}
	return filepath.Join(agentDir, "kimi_auth_region_rejection_"+instance+".json"), nil
}

// ValidProviderInstanceName reports whether s is a legal typed-instance
// name (an ASCII letter followed by letters, digits, underscores or
// hyphens) — the contract ValidateProviderInstanceNames enforces on the
// config sections and every per-instance artifact path derives from.
func ValidProviderInstanceName(s string) bool {
	return validProviderInstanceName(s)
}

// DatabasePath returns the fixed SQLite database path.
func DatabasePath(agentDir string) string {
	return filepath.Join(agentDir, "database.db")
}

// WebAccessCertPath returns the sidecar's app-owned self-signed certificate
// location — the only path the Generate control writes (ADR-102 decision 3);
// operator-authored certs are hand-authored via web_access.tls.cert. See
// specs/domains/web-access.md.
func WebAccessCertPath(agentDir string) string {
	return filepath.Join(agentDir, "web-access.crt")
}

// WebAccessKeyPath returns the private-key half of the app-owned pair
// WebAccessCertPath names. See specs/domains/web-access.md.
func WebAccessKeyPath(agentDir string) string {
	return filepath.Join(agentDir, "web-access.key")
}

// LogsDir returns the app-level logs directory (session-*.log files).
func LogsDir(agentDir string) string {
	return filepath.Join(agentDir, "logs")
}

// SkillsDir returns the global agent skills directory.
func SkillsDir(agentDir string) string {
	return filepath.Join(agentDir, ".agents", "skills")
}

// AgentsDir returns the global agent Subagent Profile directory
// (~/.c0wrk/.agents/agents). It mirrors SkillsDir for the agents package's
// AGENT.md discovery.
func AgentsDir(agentDir string) string {
	return filepath.Join(agentDir, ".agents", "agents")
}

// ProjectsDir returns the base projects directory.
func ProjectsDir(agentDir string) string {
	return filepath.Join(agentDir, "projects")
}

// ModelsDir returns the user models directory (embedding model files).
func ModelsDir(agentDir string) string {
	return filepath.Join(agentDir, "models")
}

// ToolsDir returns the managed external tools directory (~/.c0wrk/tools/).
func ToolsDir(agentDir string) string {
	return filepath.Join(agentDir, "tools")
}

// ThemesDir returns the user themes directory (~/.c0wrk/themes/); each theme
// is a standalone *.css file whose name doubles as its stable identifier.
func ThemesDir(agentDir string) string {
	return filepath.Join(agentDir, "themes")
}

// ToolsBinDir returns the directory for static binaries managed by the
// tool-manager (~/.c0wrk/tools/bin/).
func ToolsBinDir(agentDir string) string {
	return filepath.Join(ToolsDir(agentDir), "bin")
}

// ToolsPythonDir returns the directory for Python installations managed by
// the tool-manager (~/.c0wrk/tools/python/).
func ToolsPythonDir(agentDir string) string {
	return filepath.Join(ToolsDir(agentDir), "python")
}

// UpdateStagingDir returns the self-updater's staging directory: release
// archives land here atomically and are SHA256-verified before the swap.
func UpdateStagingDir(agentDir string) string {
	return filepath.Join(agentDir, "update-staging")
}

// UpdateStatePath returns the auto-checker's runtime state (last check,
// skipped version) — deliberately not config.yaml, which holds all update
// configuration under the updates section.
func UpdateStatePath(agentDir string) string {
	return filepath.Join(agentDir, "update_state.json")
}

// SingleInstanceLockPath returns the app-level lock file, flock-held for
// the process lifetime by main before any shared state is touched (ADR-075);
// runtime state, not config — there is no single-instance toggle.
func SingleInstanceLockPath(agentDir string) string {
	return filepath.Join(agentDir, "app.lock")
}

// WindowStatePath returns the persisted OS-level window geometry — runtime
// state, deliberately not config.yaml (the update_state.json split).
func WindowStatePath(agentDir string) string {
	return filepath.Join(agentDir, "window_state.json")
}

// WebviewStatePath returns the persisted webview GPU policy plus the
// watchdog's auto-mode fallback record; deliberately not config.yaml — it
// must be readable BEFORE wails.Run creates the webview, while config.yaml
// loads only in app.Startup after the window exists.
func WebviewStatePath(agentDir string) string {
	return filepath.Join(agentDir, "webview_state.json")
}

// DialogStatePath returns the last directory chosen in a native picker so
// the next dialog reopens there — runtime state, not config.yaml.
func DialogStatePath(agentDir string) string {
	return filepath.Join(agentDir, "dialog_state.json")
}

// ModelProfilesPath returns the operator-authored custom model profiles —
// user data with independent lifecycle, created lazily by the first save.
// See model_profiles_store.go for the format.
func ModelProfilesPath(agentDir string) string {
	return filepath.Join(agentDir, "model-profiles.yaml")
}

// GitConfigSnapshotsDir stores per-repository .git/config snapshots with a
// fingerprint on the trusted entry in config.yaml, so later scans detect
// config drift after the trust decision; lazily created by the writer.
func GitConfigSnapshotsDir(agentDir string) string {
	return filepath.Join(agentDir, "git-config-snapshots")
}

// DiagnosticsDir stores on-demand diagnostic bundles the user explicitly
// collected: the app-level bundle (the Settings → General "Collect
// diagnostics" action, the DumpDiagnostics RPC, or SIGUSR1 — see
// specs/domains/diagnostics.md) and the vector-index "Collect diagnostics"
// action. Evidence the user asked for, never automatic output; lazily created
// by the writer (0755). Files carry a UTC timestamp in the name, are written
// 0600 and are owned by the user.
func DiagnosticsDir(agentDir string) string {
	return filepath.Join(agentDir, "diagnostics")
}

// --- Per-project paths (agentDir + projectID) -------------------------------

// ProjectDir returns the per-project directory within ~/.c0wrk/projects/.
func ProjectDir(agentDir, projectID string) string {
	return filepath.Join(ProjectsDir(agentDir), projectID)
}

// ProjectWorkspacePath returns the internal workspace directory for a project.
func ProjectWorkspacePath(agentDir, projectID string) string {
	return filepath.Join(ProjectDir(agentDir, projectID), WorkspaceSegment)
}

// ProjectVectorIndexPath returns the vector index storage for a project.
func ProjectVectorIndexPath(agentDir, projectID string) string {
	return filepath.Join(ProjectDir(agentDir, projectID), "vector_index")
}

// ProjectEmbeddingCachePath returns the content-addressed embedding cache
// directory inside a project's vector-index storage.
func ProjectEmbeddingCachePath(agentDir, projectID string) string {
	return filepath.Join(ProjectVectorIndexPath(agentDir, projectID), "embedding_cache")
}

// ProjectScheduledDir returns the per-scheduled-task directory that holds
// the task's frozen image attachments — a task-owned durable copy under
// <project>/scheduled/<taskID>, independent of any session's images
// directory. The freeze (task save) writes the processed image bytes here;
// the dispatch re-stages them into the target session's images dir from the
// params blob's self-contained seeds. Project deletion removes the whole
// project dir, frozen copies included.
func ProjectScheduledDir(agentDir, projectID, taskID string) string {
	return filepath.Join(ProjectDir(agentDir, projectID), "scheduled", taskID)
}

// --- Per-session paths (agentDir + projectID + sessionID) -------------------

// SessionDir returns the per-session directory.
func SessionDir(agentDir, projectID, sessionID string) string {
	return filepath.Join(ProjectDir(agentDir, projectID), sessionID)
}

// SessionLogsDir returns the session-specific logs directory.
func SessionLogsDir(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionDir(agentDir, projectID, sessionID), "logs")
}

// SessionLogPath returns the session log file path — the plain,
// extension-less base name (see SessionDumpPath for the codec-extension
// model).
func SessionLogPath(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionLogsDir(agentDir, projectID, sessionID),
		"session_"+sessionID+".log")
}

// SessionDumpPath returns the LLM dump file path — the plain, extension-less
// base name. Compressed variants carry the session_artifacts.compression
// extension (SessionLogPathFor / SessionDumpPathFor); the plain path stays a
// first-class probe candidate so pre-codec files keep their codec
// (specs/domains/session-lifecycle.md, § Compressed Session Artifacts).
func SessionDumpPath(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionDir(agentDir, projectID, sessionID), "dumps",
		"session_"+sessionID+"_llm_dump.jsonl")
}

// --- Session artifact compression extensions -------------------------------
//
// session_artifacts.compression names a codec for the per-session file
// artifacts (session log, LLM dump, per-step dumps). The codec is part of the
// FILE NAME (an extension), and an existing file always keeps its own codec:
// openers probe the candidate paths in SessionArtifactAlgorithmsInProbeOrder
// order, sniff the first existing file's magic, and continue with that codec;
// only when no candidate exists is the file created under the configured
// algorithm's extension (ADR-121).

// SessionArtifactExtension returns the filename extension that the
// session_artifacts.compression algorithm appends to a session artifact's
// base name: none → "", gzip → ".gz", zstd → ".zst". An unrecognized name
// maps to "" — the plain form — so a stray value can never invent a path;
// callers pass only loader-normalized algorithms or appendcodec codec names.
func SessionArtifactExtension(algorithm string) string {
	switch algorithm {
	case SessionCompressionGzip:
		return ".gz"
	case SessionCompressionZstd:
		return ".zst"
	default:
		return ""
	}
}

// SessionArtifactAlgorithmsInProbeOrder lists the compression algorithms in
// the fixed order session artifact openers probe existing files: the plain
// base form first (pre-codec files), then gzip, then zstd. The order is a
// determinism contract, not a preference: when several candidates exist
// (manual rotation, hand copies) the same file is resumed on every launch.
func SessionArtifactAlgorithmsInProbeOrder() []string {
	return []string{SessionCompressionNone, SessionCompressionGzip, SessionCompressionZstd}
}

// SessionLogPathFor returns the session log path for a session_artifacts
// compression algorithm — the extension is appended here, never by callers.
func SessionLogPathFor(agentDir, projectID, sessionID, algorithm string) string {
	return SessionLogPath(agentDir, projectID, sessionID) +
		SessionArtifactExtension(algorithm)
}

// SessionDumpPathFor returns the LLM dump path for a session_artifacts
// compression algorithm — the extension is appended here, never by callers.
func SessionDumpPathFor(agentDir, projectID, sessionID, algorithm string) string {
	return SessionDumpPath(agentDir, projectID, sessionID) +
		SessionArtifactExtension(algorithm)
}

// SessionTempDir returns the session temp directory.
func SessionTempDir(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionDir(agentDir, projectID, sessionID), "temp")
}

// SessionPlansDir returns the plans directory for a session.
func SessionPlansDir(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionDir(agentDir, projectID, sessionID), "plans")
}

// SessionImagesDir returns the per-session images directory used to store
// processed image attachments (resized base64-encoded copies and thumbnails).
func SessionImagesDir(agentDir, projectID, sessionID string) string {
	return filepath.Join(SessionDir(agentDir, projectID, sessionID), "images")
}

// ErrNotDirectory is the cause wrapped when a path that must be a directory
// is occupied by a regular file or another non-directory entry.
var ErrNotDirectory = errors.New("not a directory")

// RemoveSessionArtifactsExceptWorkspace removes the session's on-disk
// ARTIFACT state while keeping the per-session workspace: every entry of the
// SessionDir (logs, LLM dumps, step dumps, images, plans, temp) is removed,
// except the workspace subdirectory (NoProjectWorkspaceSegment) a CHAT
// session carries — the one piece of session state the database cannot
// rebuild, so ARCHIVE keeps it (ADR-169 D6) while deletion removes the whole
// SessionDir. A missing SessionDir is a settled no-op. Containment is
// structural: only direct children of the SessionDir are considered, and the
// workspace is matched by its exact segment name.
//
// Each entry is removed through fsutil.RemoveAll: a temp directory a tool
// run left in the Go module cache's shape (directories 0555, files 0444)
// must not turn the purge into a "permission denied" Warn and a permanently
// retrying residue — the primitive restores the directory write bits and
// retries (specs/domains/session-lifecycle.md § Session Archival).
func RemoveSessionArtifactsExceptWorkspace(agentDir, projectID, sessionID string) error {
	sessionDir := SessionDir(agentDir, projectID, sessionID)
	// The not-a-directory probe runs BEFORE ReadDir: on Windows, ReadDir on
	// a regular file fails with ENOTDIR, which the Windows syscall tables
	// alias to ERROR_PATH_NOT_FOUND — an errno that satisfies
	// errors.Is(err, os.ErrNotExist) — so the "already settled" branch
	// below would swallow a file squatting on the SessionDir path as a
	// clean no-op instead of surfacing the corruption.
	if fi, statErr := os.Stat(sessionDir); statErr == nil && !fi.IsDir() {
		return fmt.Errorf("read session directory %s: %w", sessionDir, ErrNotDirectory)
	}
	entries, err := os.ReadDir(sessionDir)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil // already settled: archive is idempotent on disk state
		}
		return fmt.Errorf("read session directory %s: %w", sessionDir, err)
	}
	var firstErr error
	for _, entry := range entries {
		if entry.Name() == NoProjectWorkspaceSegment {
			continue // the surviving CHAT workspace (ADR-169 D6)
		}
		if rmErr := fsutil.RemoveAll(filepath.Join(sessionDir, entry.Name())); rmErr != nil && firstErr == nil {
			firstErr = fmt.Errorf("remove session artifact %s: %w", entry.Name(), rmErr)
		}
	}
	return firstErr
}

// --- No-Project paths --------------------------------------------------------

// NoProjectSessionWorkspace returns the isolated workspace for a No-Project session.
func NoProjectSessionWorkspace(agentDir, sessionID string) string {
	return filepath.Join(ProjectDir(agentDir, noProjectID), sessionID, NoProjectWorkspaceSegment)
}

// SessionWorkspaceRoot returns a session's workspace root: the project
// workspace for regular projects, the isolated <sessionID>/workspace/ for
// No Project.
func SessionWorkspaceRoot(agentDir, projectID, sessionID string) string {
	if projectID == noProjectID {
		return NoProjectSessionWorkspace(agentDir, sessionID)
	}
	return ProjectWorkspacePath(agentDir, projectID)
}

// ValidateWithinSessionWorkspace checks absPath is inside the session's
// workspace; for No Project this enforces the <sessionID>/workspace/
// isolation boundary. Delegates to pathutil.IsWithinPath
// (symlink-resolving).
func ValidateWithinSessionWorkspace(agentDir, projectID, sessionID, absPath string) error {
	wsRoot := SessionWorkspaceRoot(agentDir, projectID, sessionID)
	ok, err := pathutil.IsWithinPath(wsRoot, absPath)
	if err != nil {
		return fmt.Errorf("cannot resolve path relative to workspace: %w", err)
	}
	if !ok {
		return fmt.Errorf("path %q is outside session workspace %q", absPath, wsRoot)
	}
	return nil
}

// ValidateNoProjectSessionPath checks that absDir is either the No Project
// project directory itself or a <sessionID>/workspace/... subdirectory.
func ValidateNoProjectSessionPath(projectDir, absDir string) error {
	ok, err := pathutil.IsWithinPath(projectDir, absDir)
	if err != nil {
		return fmt.Errorf("cannot resolve path relative to No Project dir: %w", err)
	}
	if !ok {
		return fmt.Errorf("path %q is outside No Project directory %q", absDir, projectDir)
	}
	// filepath.Rel is for path-component analysis only — containment is
	// already verified above via pathutil.IsWithinPath.
	rel, err := filepath.Rel(projectDir, absDir)
	if err != nil {
		return fmt.Errorf("cannot compute relative path: %w", err)
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	// Paths directly under the project dir (UUID session directories)
	// must follow the <sessionID>/workspace/... pattern.
	if len(parts) >= 1 && parts[0] != "." {
		if len(parts) < 2 || parts[1] != NoProjectWorkspaceSegment {
			return errors.New("access denied: path under session must be <sessionID>/workspace")
		}
	}
	return nil
}

// --- Path containment and session-infra helpers ------------------------------

// IsWithinPath wraps pathutil.IsWithinPath so all backend containment
// checks share a single import.
func IsWithinPath(parent, child string) (bool, error) {
	return pathutil.IsWithinPath(parent, child)
}

// IsSessionInfraPath reports whether absPath is within a session's plans/
// or temp/ subdirectory under the project data dir — outside the workspace
// but allowed for file-viewer access (plan review, temp inspection).
func IsSessionInfraPath(projectDir, absPath string) bool {
	ok, err := pathutil.IsWithinPath(projectDir, absPath)
	if err != nil || !ok {
		return false
	}
	// filepath.Rel is path-component analysis, not containment — already
	// verified above via pathutil.IsWithinPath.
	rel, err := filepath.Rel(projectDir, absPath)
	if err != nil {
		return false
	}
	// rel stays platform-native: SplitPathComponents splits on
	// filepath.Separator, a COMPILE-TIME per-OS constant — pre-converting
	// with filepath.ToSlash made the slash-joined path ONE component on
	// Windows, so every session-infra path was rejected (#146).
	parts := pathutil.SplitPathComponents(rel)
	// Structure: <sessionID>/plans/... or <sessionID>/temp/...
	return len(parts) >= 2 && (parts[1] == "plans" || parts[1] == "temp")
}

// ProjectSkillsPath returns the project-local agent skills directory.
// This is <workspacePath>/.agents/skills.
func ProjectSkillsPath(workspacePath string) string {
	return filepath.Join(workspacePath, ".agents", "skills")
}

// ProjectAgentsPath returns the project-local Subagent Profiles directory
// (<workspacePath>/.agents/agents), mirroring ProjectSkillsPath.
func ProjectAgentsPath(workspacePath string) string {
	return filepath.Join(workspacePath, ".agents", "agents")
}

// ProjectCommandsPath returns the project-local custom commands directory
// (<workspacePath>/.agents/commands), mirroring ProjectSkillsPath (ADR-096).
func ProjectCommandsPath(workspacePath string) string {
	return filepath.Join(workspacePath, ".agents", "commands")
}

// ProjectSpecsPath names the conventional project-local specs root
// (<workspacePath>/specs). It is NOT the authority on where a framework's
// tree lives any more: the SDD surface parses whatever root the active
// framework declares in its DSL document (core/sdd), and this helper is
// retained for callers that need the convention (and for the c0wrk specs
// framework's own declaration, whose root path is exactly this directory).
// The path is only ever READ — a missing tree is the neutral state and is
// never created here.
func ProjectSpecsPath(workspacePath string) string {
	return filepath.Join(workspacePath, "specs")
}

// ResearchRootSegment is the workspace-relative research-root directory
// name (<workspace>/research) — always on for real projects, created lazily
// by the writing layer. See specs/domains/research.md.
const ResearchRootSegment = "research"

// LegacyResearchRootSegment is the pre-rename hidden research-root directory
// name (<workspace>/.research) written by older builds — DETECTION/MIGRATION
// ONLY: never derive a live research root from it.
const LegacyResearchRootSegment = ".research"

// ProjectResearchPath returns the project-local research root
// (<workspacePath>/research). See specs/domains/research.md.
func ProjectResearchPath(workspacePath string) string {
	return filepath.Join(workspacePath, ResearchRootSegment)
}

// LegacyProjectResearchPath returns the pre-rename hidden research root
// (<workspacePath>/.research) written by older builds — DETECTION/MIGRATION
// ONLY: recognizing or relocating pre-rename data; never derive a live
// research root from it.
func LegacyProjectResearchPath(workspacePath string) string {
	return filepath.Join(workspacePath, LegacyResearchRootSegment)
}

// IsResearchPath reports whether absPath is within the research root; used
// by the workspace watcher to filter events to research artifacts.
func IsResearchPath(researchRoot, absPath string) bool {
	ok, err := pathutil.IsWithinPath(researchRoot, absPath)
	if err != nil {
		return false
	}
	return ok
}

// PaperLibraryPathIn returns the papers library inside a research root
// (<researchRoot>/papers) — a GLOBAL subdir holding every paper card
// regardless of how many R-NNN projects exist, outliving any single one;
// lazily created by the writer layer. See specs/domains/papers.md.
func PaperLibraryPathIn(researchRoot string) string {
	return filepath.Join(researchRoot, "papers")
}

// PaperLibraryPath returns the project-local papers library
// (<workspacePath>/research/papers) — PaperLibraryPathIn applied to the
// default research root. See specs/domains/papers.md.
func PaperLibraryPath(workspacePath string) string {
	return PaperLibraryPathIn(ProjectResearchPath(workspacePath))
}

// ComparisonDirName is the research-root subdir for multi-paper comparison
// artifacts — beside papers/ because a comparison spans the library and
// belongs to no single paper. See specs/domains/papers.md.
const ComparisonDirName = "comparisons"

// ComparisonsPathIn returns the comparisons dir inside a research root
// (<researchRoot>/comparisons), one <slug>.md artifact per comparison set,
// lazily created by whoever writes it. See specs/domains/papers.md.
func ComparisonsPathIn(researchRoot string) string {
	return filepath.Join(researchRoot, ComparisonDirName)
}

// ComparisonsPath returns the project-local comparisons dir
// (<workspacePath>/research/comparisons) — ComparisonsPathIn applied to the
// default research root. See specs/domains/papers.md.
func ComparisonsPath(workspacePath string) string {
	return ComparisonsPathIn(ProjectResearchPath(workspacePath))
}

// SessionStepDumpDir returns the per-step dump directory for a session,
// derived from the session's LLM dump path. The directory name is
// codec-independent — the codec extension lives on the FILES the
// StepDumpTracker creates inside it (step_<id>.jsonl[.gz|.zst]).
func SessionStepDumpDir(agentDir, projectID, sessionID string) string {
	dumpPath := SessionDumpPath(agentDir, projectID, sessionID)
	return filepath.Join(filepath.Dir(dumpPath), "steps")
}
