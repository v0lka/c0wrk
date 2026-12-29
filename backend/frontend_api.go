package backend

import (
	"context"
	"log/slog"
	"net/http"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/logger"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/review"
	"github.com/v0lka/c0wrk/backend/scheduledtasks"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/gittrust"
	"github.com/v0lka/c0wrk/core/papers"
	"github.com/v0lka/c0wrk/core/updater"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/core/workspace"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// FrontendAPI holds state and methods that are exposed to the Wails frontend.
// It is embedded into the desktop.App struct so that promoted methods appear
// as direct methods of App to the Wails binding generator.
type FrontendAPI struct {
	app    *Application
	logger *slog.Logger

	// Config state
	config   *config.Config
	configMu sync.RWMutex
	// seedPublished is the Init-publication flag guardless seed-field readers
	// wait on via seedAcquire; the atomic pair — not the RWMutex barrier — is
	// what orders them against Init's writes. Full protocol at Init.
	seedPublished    atomic.Bool
	configPath       string
	configLoadErrors []string
	// modelProfilesGateResp caches the EFFECTIVE Model Profiles gate
	// (ConfigResponse.model_profiles): the two toggles plus the resolved
	// active id, refreshed on every Model Profiles mutation so GetConfig
	// stays a pure in-memory read; the identity half (verbatim active/suggested
	// ids) is filled fresh by GetConfig. Guarded by configMu.
	// See specs/domains/model-profiles.md.
	modelProfilesGateResp ModelProfilesSettingsResponse
	// modelProfilesNotices carries one-shot Model Profiles profile notices
	// (e.g. "the active profile was deleted; switched to generic") for the
	// NEXT GetModelProfiles call. Guarded by configMu; drained on read.
	modelProfilesNotices []string
	// modelProfilesPickerDescriptors, when non-nil, is the descriptor source
	// the Model Profiles picker universe is built from instead of the live
	// app registry (f.app.ListTools) — a test seam that lets GetModelProfiles'
	// picker projection (the MCP / goal-mode / wait-tools exclusions and the
	// cluster re-restriction) be exercised end to end without a Wails-bound app.
	// Nil in production; set once before the first Get, never mutated after.
	modelProfilesPickerDescriptors func() []sdktools.ToolDescriptor
	// saveMu serializes full config-save sequences for writers that must not
	// hold configMu across slow work (persist → No-Project provisioning →
	// judge/router rebuild, currently UpdateLLMConfig). It guards save ORDER
	// (acquired BEFORE configMu: saveMu → configMu) so debounced updates apply
	// strictly sequentially, and is never taken by readers.
	saveMu sync.Mutex

	// Persistence stores
	store       *session.SQLiteSessionStore
	projStore   *project.SQLiteProjectStore
	reviewStore *review.SQLiteReviewStore

	// Session
	sessionLogger *logger.SessionLogger
	logLevel      string

	// webviewGpuRunning/Source capture what THIS launch resolved (canonical
	// policy and the deciding layer), derived once in Init from the same
	// DeriveWebviewGpuRun inputs main.go's wails.Run options used. "Restart
	// required" is the pending-vs-running delta. Written once under configMu;
	// readers snapshot both under configMu.RLock.
	// See specs/domains/webview-gpu-policy.md.
	webviewGpuRunning       string
	webviewGpuRunningSource string

	// Workspace
	watcher        *workspace.Watcher
	watcherMu      sync.Mutex
	gitRepoCache   map[string]gitRepoCacheEntry
	gitRepoCacheMu sync.Mutex
	// gitStatusCache / gitStatusLiteCache / gitIgnoredFlagsCache memoize the
	// heavy per-repo git subprocesses behind GetGitStatus / GetGitStatusLite /
	// ListDirectory — snapshot caches with singleflight, stale-while-revalidate
	// (status) and synchronous revalidation (flags). See
	// frontend_api_gitcache.go and specs/domains/workspace.md.
	gitStatusCacheMu     sync.Mutex
	gitStatusCache       *gitSnapshotCache[map[string]GitStatusEntry, GitStatusEntry]
	gitStatusLiteCache   *gitSnapshotCache[map[string]GitStatusEntry, GitStatusEntry]
	gitIgnoredFlagsCache *gitSnapshotCache[map[string]bool, bool]
	// gitBgWG tracks the detached background git refreshes behind
	// GetGitStatus / GetGitStatusLite / ListDirectory; backend.JoinGitBackground
	// drains it during teardown while gitBgStopped stops admitting new ones.
	// gitBgMu pairs the stopped check with WaitGroup.Add so an admission can
	// never race the shutdown Wait (Add after Wait returned would leak the
	// goroutine past the join).
	gitBgMu      sync.Mutex
	gitBgWG      sync.WaitGroup
	gitBgStopped atomic.Bool
	// gitStatusFn / gitStatusLiteFn / gitIgnoredFlagsFn are test seams
	// overriding the workspace git helpers; nil in production, where the real
	// workspace functions run.
	gitStatusFn       func(root string) (map[string]GitStatusEntry, error)
	gitStatusLiteFn   func(root string) (map[string]GitStatusEntry, error)
	gitIgnoredFlagsFn func(root, dir, scope string, paths []string) (map[string]bool, error)
	// revealOpener is the reveal-RPC launcher seam; nil in production, where
	// DefaultRevealOpener spawns the OS file manager.
	revealOpener RevealOpener
	// gitRefreshSettled, when non-nil, runs after every background git refresh
	// settles — test hook for deterministic awaits (nil in production),
	// mirroring gitStatusFn.
	gitRefreshSettled func(key string, err error)
	// readProcessRSSFn, when non-nil, overrides the resident-set-size read
	// behind GetProcessMemory. Test-only seam (nil in production), mirroring
	// gitStatusFn.
	readProcessRSSFn func() (uint64, error)
	// readSystemFontsFn, when non-nil, overrides the desktop-environment font
	// reads behind GetSystemFonts. Test-only seam (nil in production),
	// mirroring readProcessRSSFn.
	readSystemFontsFn func() (systemFontPair, error)
	// listFontFamiliesFn, when non-nil, overrides the installed-font-family
	// enumeration behind ListFontFamilies. Test-only seam (nil in production),
	// mirroring readProcessRSSFn.
	listFontFamiliesFn func(monospace bool) ([]string, error)
	// fetchPaperOriginalFn, when non-nil, replaces the papers.FetchOriginalHTML
	// call behind FetchPaperOriginal. Test-only seam (nil in production),
	// mirroring gitStatusFn, so the RPC's plumbing is testable without the
	// network.
	fetchPaperOriginalFn func(ctx context.Context, client *http.Client, libraryRoot string, rec papers.PaperRecord) papers.FetchResult
	// remoteOpMu serializes remote git operations (pull/push/fetch) so that
	// only one network operation runs at a time per app instance.
	remoteOpMu sync.Mutex

	// Auto-fetch funnel state (see frontend_api_git_autofetch.go and
	// specs/domains/git-auto-fetch.md). autoFetchMu guards lastAutoFetchAt —
	// the shared min-interval stamp, taken on every attempt that passes the
	// static gates, whatever the outcome — so a burst of triggers can never
	// hammer the remote.
	autoFetchMu     sync.Mutex
	lastAutoFetchAt time.Time

	// Periodic auto-fetch ticker lifecycle (see frontend_api_git_autofetch.go
	// and specs/domains/git-auto-fetch.md). autoFetchLoopMu guards
	// autoFetchLoopCancel / autoFetchLoopDone so StartAutoFetch starts at
	// most one loop and Cleanup can stop it from any goroutine — separate
	// from autoFetchMu (the min-interval stamp).
	autoFetchLoopMu     sync.Mutex
	autoFetchLoopCancel context.CancelFunc
	autoFetchLoopDone   chan struct{}

	// Scheduled-task trigger engine (see backend/scheduledtasks and the
	// backend/scheduledtasks_bridge.go wiring). scheduledTasksMu guards the
	// engine handle so StartScheduledTasksBackground starts at most one
	// engine and the shutdown join (JoinScheduledTasksBackground) can stop
	// it from any goroutine.
	scheduledTasksMu sync.Mutex
	scheduledTasks   *scheduledtasks.Manager

	// Serialize each row write through its image reconciliation. After a
	// delete, cleanup waits out any committed writer; later edits are
	// update-only, so they cannot recreate the directory.
	scheduledImagesMu sync.Mutex

	// Only the suggesting RPC removes its request ID, even during cancellation.
	scheduledTitleCancels sync.Map // request ID -> context.CancelFunc

	// autoFetchIntervalOverride, when > 0, replaces the configured
	// git.auto_fetch_interval in autoFetchInterval. Test-only seam (0 in
	// production), mirroring switchLockTimeoutOverride.
	autoFetchIntervalOverride time.Duration

	// autoFetchDisabledRecheckOverride, when > 0, replaces the parked-state
	// re-check cadence (autoFetchDisabledRecheck) in autoFetchLoop. Test-only
	// seam (0 in production), mirroring autoFetchIntervalOverride.
	autoFetchDisabledRecheckOverride time.Duration

	// autoFetchTickFn, when non-nil, replaces the autoFetchOnce call made by
	// the periodic ticker loop. Test-only seam (nil in production).
	autoFetchTickFn func(trigger string)

	// autoFetchLaunchHook, when non-nil, is called synchronously in the caller
	// goroutine at the project-switch launch point — BEFORE the fire-and-forget
	// goroutine starts. A test that asserts "the already-active early return
	// launched nothing" observes this synchronously instead of sleeping for a
	// wrongly started goroutine to show up. Test-only seam (nil in production).
	autoFetchLaunchHook func(trigger string)

	// Tool-install status store: the transport-neutral, RPC-recoverable twin
	// of the startup tool-install splash (specs/contracts/desktop-frontend.md,
	// GetToolInstallStatus). Wails drops events emitted before the webview
	// subscribes, so tool_manager:start can be lost — this store lets the
	// frontend re-read the pending list over RPC instead. Written by
	// SetToolInstallPending (the desktop host binds backend.ToolPhaseDeps's
	// SetPendingTools hook here) next to every tool_manager:start /
	// tool_manager:done emission — i.e. during Phase 2, long before Init
	// publishes the seed — and read by GetToolInstallStatus, which therefore
	// deliberately does NOT seedAcquire. Guarded by toolInstallMu; readers
	// receive copies. The zero value is the steady state (inactive, empty).
	toolInstallMu      sync.Mutex
	toolInstallActive  bool
	toolInstallPending []ToolInstallPendingToolDTO
	toolInstallTotal   int64

	// Project
	projectManager *project.Manager
	agentDir       string
	// diagnosticsPreSeedDir is the diagnostics output directory resolved
	// before Init runs (Phase 0 of desktop Startup computes it and hands it
	// over through FrontendAPILifecycle.SetDiagnosticsAgentDir before the
	// SIGUSR1 handler is armed), so a signal arriving during the startup
	// window can still write a bundle. NOT a seed field: written once before
	// the signal goroutine exists (ordered by creation) and read only on the
	// pre-seed signal path; once the seed is published the seed field
	// agentDir (read under configMu, behind the seedPublished edge) is
	// authoritative. See specs/domains/diagnostics.md.
	diagnosticsPreSeedDir string
	activeProjectID       string
	activeProjectPath     string
	activeProjectMu       sync.RWMutex

	// Git-panel focus target (ADR-080's GitPanelTarget consumption): the
	// worktree every git RPC operates on; empty = the project checkout. Set
	// only through SetGitPanelFocus, which validates membership in the active
	// project's worktree list (the focus model is specified in
	// specs/domains/session-worktrees.md). Guarded by gitFocusMu, separate
	// from activeProjectMu: different change cadences, neither write ever
	// holds both.
	gitFocusMu   sync.RWMutex
	gitFocusPath string

	// managedTreeMu serializes the shared-worktree critical sections (ADR-082):
	// the deletion's [count co-owners → own-row removal → release tree] and the
	// adoption's [commit binding → re-validate tree] must not interleave — see
	// specs/decisions/082-shared-managed-worktrees.md. Held only across the DB
	// count/writes plus one or two git calls, never across task cancellation,
	// terminal stops, or vector cleanup; a wait is bounded in practice (the
	// adoption side holds it under managedProvisionTimeout), so a wedged git
	// delays but never deadlocks.
	managedTreeMu sync.Mutex
	// bindInFlight holds the session ids with a workspace bind currently in
	// flight (the send-time consumption window): a second concurrent send
	// carrying a workspace choice is refused (ErrBindInProgress) instead of
	// racing the same fresh window — the backend backstop to the frontend's
	// own refusal. Zero-value-ready (sync.Map).
	bindInFlight sync.Map

	// switchMu serializes the whole SwitchProject body (teardown → vector →
	// watcher → activate → event). Wails runs each binding call in its own
	// goroutine, so without it a slower earlier switch could overwrite
	// activeProjectID after a later switch completed — the backend ends on
	// the older project while the frontend (whose switch chain is serialized)
	// believes the newer; every ListDirectory then fails containment and
	// @-file completions stay empty until an app restart. Acquisition is
	// bounded (switchLockTimeout, see acquireSwitchLock); the section hold by
	// switchSectionTimeout.
	switchMu sync.Mutex

	// switchLockTimeoutOverride, when > 0, replaces switchLockTimeout as the
	// deadline for acquiring switchMu. Test-only seam (0 in production).
	switchLockTimeoutOverride time.Duration

	// researchSeedMu serializes every c0wrk-owned pack mutation — seeding
	// AND unseeding: the launch seed (seedGlobalPacks) and the research
	// surface gate RPC's apply (applyResearchPacksLocked in
	// frontend_api_packgates.go) each run their whole pack pass under it, so
	// a toggle's writes never interleave with the launch seed's (a
	// concurrent writer would race the pack staging swap); pack passes are
	// millisecond-scale local IO. Lock order: configMu → researchSeedMu —
	// the apply runs while its RPC holds configMu, and seedGlobalPacks reads
	// the gate under configMu BEFORE taking researchSeedMu, so the nesting
	// never inverts. The SPECS surface holds no pack and takes no part.
	// See specs/decisions/056-research-always-on-global-seeding.md and
	// specs/decisions/115-sidebar-pack-gates-reconcile-and-serialization.md.
	researchSeedMu sync.Mutex

	// packGateResearch mirrors the EFFECTIVE research surface gate
	// (research.enabled) under researchSeedMu: written by the toggle RPC's
	// apply before its disk pass and re-read by seedGlobalPacks INSIDE its
	// critical section — configMu cannot be taken there (the apply holds
	// configMu while waiting for researchSeedMu), so the mirror is what lets
	// the launch seed honor a toggle landing between its pre-lock gate read
	// and the lock, instead of acting on a stale snapshot and resurrecting
	// just-unseeded packs. nil (no toggle has run this session) leaves the
	// config snapshot the launch seed reads under configMu authoritative; the
	// gate itself always lives in f.config.
	packGateResearch *bool

	// switchInProgressHook is a test-only seam invoked inside SwitchProject
	// while switchMu is held (i.e. mid-switch). Nil in production.
	switchInProgressHook func(id string)

	// switchEnterHook is a test-only seam invoked at the top of SwitchProject,
	// BEFORE the switch lock is acquired: a concurrency test parks on it to
	// know a switch reached the serialization point instead of sampling the
	// wall clock. Nil in production.
	switchEnterHook func(id string)

	// configEnterHook is a test-only seam invoked at the top of the config
	// RPCs that serialize on saveMu/configMu, BEFORE any lock is taken. A
	// concurrency test parks on it to know the goroutine reached its
	// serialization point instead of sampling the wall clock. Nil in
	// production; installed before the goroutines it observes are launched.
	configEnterHook func(name string)

	// switchProjectSetupVectorFn, when non-nil, overrides
	// switchProjectSetupVector from SwitchProject. Test-only seam (nil in
	// production) letting a test drive the fallible pre-watcher step to
	// verify the switch stays atomic when it fails.
	switchProjectSetupVectorFn func(ctx context.Context, p *project.ProjectInfo) error

	// Active research root path (empty for the No Project pseudo-project).
	// Guarded by activeProjectMu so it stays in sync with project switches.
	activeResearchRoot string

	// activePapersRoot holds the active paper-library root path
	// (<research-root>/papers; empty for the No Project pseudo-project).
	// Tracked separately from activeResearchRoot because the papers library is
	// a global subdirectory that always exists at the canonical research root
	// of a real project, even before any R-NNN project exists.
	// Guarded by activeProjectMu so it stays in sync with project switches.
	activePapersRoot string

	// activeComparisonsRoot holds the active multi-paper comparison root path
	// (<research-root>/comparisons; empty for the No Project pseudo-project).
	// Like the paper library it is a global subdirectory of the research root
	// and must be watched for every real project, so a comparison artifact
	// written before any R-NNN exists still refreshes the UI.
	// Guarded by activeProjectMu so it stays in sync with project switches.
	activeComparisonsRoot string

	// Research hypothesis mutations. researchRootsMu guards researchRootMus —
	// one mutex per research root path, each serializing the whole
	// load→mutate→write chain of the UpdateHypothesis / CreateHypothesis RPCs
	// (no lost updates, no duplicated max+1 H-NNN id); per-root granularity
	// keeps unrelated projects concurrent. In-process only — no cross-process
	// lock against a second app instance on the same workspace.
	researchRootsMu sync.Mutex
	researchRootMus map[string]*sync.Mutex

	// Skill discovery is served by the capability catalog (ADR-168,
	// core/capcatalog.go): one read-only manager per discovery set, shared
	// across sessions, invalidated per directory by its own watcher. The
	// backend holds no listing cache of its own.

	// Command cache (invalidated on project switch). The skill and agent
	// listings are served by the capability catalog; commands are scanned
	// by the backend alone.
	commandCache            []CommandDescriptorDTO
	commandCacheGen         uint64 // atomic — bumped to invalidate
	commandCacheGenSnapshot uint64
	commandCacheProjectDir  string
	commandCacheMu          sync.Mutex

	// commandDirs holds the resolved global command directories (the same
	// list the watchers get), stored once at startup; guarded by
	// commandWatchersMu.
	commandDirs []string

	// Command directory watchers monitor global command dirs (outside any
	// workspace). Commands keep the backend's own pre-catalog shape (ADR-096;
	// outside the capability catalog's scope — ADR-168): one watcher per
	// EXISTING directory, started at Init, so a directory created later stays
	// unwatched until an app restart.
	commandWatchers   []*workspace.Watcher
	commandWatchersMu sync.Mutex

	// Vector search: the per-root registry (ADR-081) — one manager per
	// workspace root, created on demand through the late-bound factory; the
	// registry's routing split (sessions via the executor context, user RPCs
	// via the Git-panel focus) is specified in
	// specs/decisions/081-vector-per-root-registry.md. vectorRootsMu guards
	// the lazy construction of the registry itself.
	vectorRoots   *VectorRoots
	vectorRootsMu sync.Mutex

	// pruneStaleBranchesInFlight single-flights the background stale-branch
	// index cleanup (pruneAbsentBranchVectorIndexes): rapid project toggles
	// each fire a detached goroutine, and a second concurrent sweep would only
	// duplicate work (the skip is silent; the running sweep reads fresh git
	// state anyway).
	pruneStaleBranchesInFlight atomic.Bool

	// deadWorktreeGCInFlight single-flights the dead-worktree vector GC
	// (sweepDeadWorktreeVectorIndexes on the switch seam,
	// runStartupDeadWorktreeGC after startup — vector_dead_worktrees.go,
	// ADR-165). deadWorktreeGCStateMu guards the flag together with the
	// channel the startup sweep waits on: the switch trigger skips when a
	// sweep is in flight, while the startup run — the only trigger that
	// covers every registered project — waits for the in-flight sweep to
	// release the flag instead of being dropped.
	deadWorktreeGCStateMu  sync.Mutex
	deadWorktreeGCInFlight bool
	deadWorktreeGCDone     chan struct{}

	// deadWorktreeGCWaitHook, when set (tests only), runs right before the
	// startup sweep parks on the single-flight flag, so a test can prove
	// deterministically that the sweep is waiting before it releases the flag.
	deadWorktreeGCWaitHook func()

	// legacyArchiveMigrationInFlight single-flights the legacy archived-session
	// cleanup (runLegacyArchiveMigration — session_archive_migration.go, the
	// consent RPC RunLegacyArchiveMigration as amended by ADR-170). The RPC is
	// the only trigger, and a contended call surfaces there as the explicit
	// "already running" refusal (no waiter channel, unlike the dead-worktree
	// GC's two triggers). legacyArchiveMigrationMu guards the flag.
	legacyArchiveMigrationMu       sync.Mutex
	legacyArchiveMigrationInFlight bool

	// purgeBranchLaunchFn is a test seam (nil in production) overriding the
	// launch of the detached delete-triggered branch purge; tests swap it for
	// a synchronous call so the purge completes before the RPC returns.
	purgeBranchLaunchFn func(fn func())

	// storageAdvisoryNotified records the keys whose storage-liveness
	// advisory already fired this session — project ids under a "project:"
	// prefix plus the config-dir sentinel — so a storage-class note is
	// raised at most once per project (and once for the config directory)
	// per app run. Zero-value-ready (sync.Map). See
	// frontend_api_storageprobe.go and specs/domains/workspace.md.
	storageAdvisoryNotified sync.Map

	// vectorSetupMu guards deferredVectorProject — the handshake that applies a
	// switch whose vector setup was skipped (factory not yet wired) later, via
	// SetVectorRootsFactory. Acquired OUTSIDE vectorRootsMu and switchMu
	// (vectorSetupMu last) to keep one global lock order.
	vectorSetupMu sync.Mutex
	// deferredVectorProject is the project whose vector-index setup was
	// skipped because the factory was not ready yet; drained once by
	// InitVectorIndexForActiveProject. Nil when nothing is pending.
	deferredVectorProject *project.ProjectInfo

	// vectorEmbedderInfo records the embedder's execution-provider facts
	// (effective/requested provider, CUDA verdict) for vector-index status
	// payloads. Written once by desktop's background init, read by every
	// status producer; guarded by vectorRootsMu to avoid a third lock.
	vectorEmbedderInfo VectorEmbedderInfo

	// vectorIndexEnabledHook is the desktop-side seam behind
	// UpdateIndexingSettings: enabled=false must invalidate any in-flight
	// ONNX init BEFORE VectorRoots.Disable runs (a late SetFactory would
	// resurrect a factory after Disable unwound it), and enabled=true must
	// RELAUNCH that init (a new embedder + factory + ready channel — the
	// embedder is created once per launch, not once per process). Set once
	// by desktop startup via SetVectorIndexEnabledHook; nil in tests, where
	// the RPC skips the desktop leg.
	vectorIndexEnabledHook atomic.Pointer[func(enabled bool)]

	// Self-update state: updateMu guards lastCheckResult and
	// downloadedArchivePath across the stateful
	// CheckForUpdates → DownloadUpdate → ApplyUpdate RPC sequence.
	updateMu              sync.Mutex
	lastCheckResult       *updater.Result
	downloadedArchivePath string

	// Per-instance subscription-auth states restored by the shared
	// lifecycle: one state per typed instance (the config llm.chatgpt /
	// llm.kimi map keys), each with its own keychain record, browser flow
	// and region posture.
	chatgptAuths providerAuthStates
	kimiAuths    providerAuthStates

	// Terminal
	terminalManager TerminalManager

	// managedForkCommit, when non-nil, replaces the store fork call used by
	// ForkSession's managed branch. Test-only seam (nil in production)
	// letting rollback tests fail persistence after the fork tree was
	// provisioned; mirrors gitStatusFn and friends.
	managedForkCommit func(ctx context.Context, srcID, dstID string, binding *session.WorkspaceBinding, cloner session.ForkReviewCloner) (*session.SessionInfo, error)

	// bindEvictHook, when non-nil, replaces the in-memory eviction both bind
	// paths perform after persisting the workspace binding. Test-only seam
	// (nil in production) replaying the interleavings the guards exclude: an
	// eviction refusal after the persist, and the adoption↔deletion losing
	// race. Same pattern as managedForkCommit and gitStatusFn.
	bindEvictHook func(id string) (*session.PendingAttachmentSnapshot, error)

	// Injected Wails callbacks (set by desktop during construction).
	emitEvent func(string, ...any)
	appCtx    func() context.Context
	// quitApp triggers a graceful Wails quit (wailsRuntime.Quit). Used by
	// ApplyUpdate after launching the self-update re-exec. Nil in tests.
	quitApp func()
	// onExperimentalChanged is the desktop hook invoked by
	// UpdateExperimentalFeatures after a SUCCESSFUL experimental-gate persist
	// (ADR-101) — the web-access sidecar mount follows the master gate live.
	// Installed inside Init alongside the other seed fields, before the
	// seedPublished flag. Nil keeps the toggle a pure config+router
	// operation. See specs/decisions/101-browser-web-access.md.
	onExperimentalChanged func(enabled bool)
	// onMinimizeToTrayChanged is the desktop hook invoked by
	// SetMinimizeToTray after a SUCCESSFUL window-state persist — the
	// minimize-to-tray flip applies live (the desktop layer mirrors it and
	// mounts/dismounts the tray) instead of waiting for the next launch.
	// Installed inside Init alongside the other seed fields, before the
	// seedPublished flag; nil keeps the toggle a pure window_state.json
	// operation.
	onMinimizeToTrayChanged func(enabled bool)

	// trayCrashGuardNoticeProvider is the desktop seam behind
	// GetTrayCrashGuardNotice (see FrontendAPIConfig.
	// TrayCrashGuardNoticeProvider). Assigned inside Init's seed critical
	// section — callers that passed seedAcquire read it unlocked, like
	// onMinimizeToTrayChanged.
	trayCrashGuardNoticeProvider func() *TrayCrashGuardNotice

	// builderOverride, when non-nil, replaces f.app.Builder() in the builder
	// accessor. Test-only seam substituting a fake appBuilder so config/MCP
	// mutations are verifiable without the real router or gateway.
	builderOverride appBuilder
}

// TerminalManager is the interface for the terminal subsystem.
type TerminalManager interface {
	Start(sessionID, workDir string) error
	Write(sessionID string, data []byte) error
	Resize(sessionID string, cols, rows int) error
	Stop(sessionID string) error
	StopAll()
	IsActive(sessionID string) bool
}

// FrontendAPIConfig holds all parameters needed to construct a FrontendAPI.
type FrontendAPIConfig struct {
	App             *Application
	Logger          *slog.Logger
	Config          *config.Config
	ConfigPath      string
	Store           *session.SQLiteSessionStore
	ProjStore       *project.SQLiteProjectStore
	ReviewStore     *review.SQLiteReviewStore
	SessionLogger   *logger.SessionLogger
	LogLevel        string
	Watcher         *workspace.Watcher
	ProjectManager  *project.Manager
	AgentDir        string
	TerminalManager TerminalManager
	EmitEvent       func(string, ...any)
	AppCtx          func() context.Context
	// QuitApp triggers a graceful application quit (wired to wailsRuntime.Quit
	// in desktop), used by ApplyUpdate after launching the self-update re-exec
	// so the updater process — which waits for the parent PID to die — can
	// proceed while Wails Shutdown hooks run. Nil in tests (no-op).
	QuitApp func()
	// OnExperimentalChanged is the desktop hook invoked by
	// UpdateExperimentalFeatures after a SUCCESSFUL experimental-gate persist
	// (ADR-101) — the web-access sidecar mount follows the master gate live.
	// Rides the same construction seam as AppCtx/QuitApp, consumed by Init
	// with the other seed fields, so the write is ordered before the
	// seedPublished flag. Nil keeps the toggle a pure config+router
	// operation. See specs/decisions/101-browser-web-access.md.
	OnExperimentalChanged func(enabled bool)
	// OnMinimizeToTrayChanged is the desktop hook invoked by
	// SetMinimizeToTray after a SUCCESSFUL minimize_to_tray persist
	// (window_state.json): the flip applies without an app restart — the
	// desktop layer mirrors the setting and mounts/dismounts the tray.
	// Rides the same construction seam as OnExperimentalChanged, consumed
	// by Init with the other seed fields, so the write is ordered before
	// the seedPublished flag. Nil keeps the toggle a pure state-file
	// operation.
	OnMinimizeToTrayChanged func(enabled bool)
	// TrayCrashGuardNoticeProvider is the desktop seam read by
	// GetTrayCrashGuardNotice: it returns the crash-loop self-heal notice
	// the desktop layer stored during Startup (nil when the guard did not
	// fire) — a getter, not a hook, because the frontend PULLS the notice:
	// its runtime_error emit happens mid-Startup, where Wails drops events
	// emitted before the webview subscribes (the toolSplashTotal drop
	// class), so the pull is the reliable delivery path. Rides the same
	// construction seam as OnMinimizeToTrayChanged, consumed by Init with
	// the other seed fields. Nil makes the RPC a plain nil answer (the
	// notice read degrades, never blocks).
	TrayCrashGuardNoticeProvider func() *TrayCrashGuardNotice
	// WebviewGpuStderrObserved mirrors what main.go resolved at launch: the
	// crash capture installed (and was not opted out of). The Init
	// running-policy snapshot must consume the SAME fact the wails.Run
	// options did, or the Settings report would name a policy this launch
	// does not run with. Zero value (false) is the safe direction (an
	// unobserved run demotes fresh auto to never).
	// See specs/domains/webview-gpu-policy.md.
	WebviewGpuStderrObserved bool
}

// NewFrontendAPI creates a new FrontendAPI with the given configuration.
func NewFrontendAPI(cfg FrontendAPIConfig) *FrontendAPI {
	return (&FrontendAPI{}).Lifecycle().Init(cfg)
}

// warnIfSeedDirUndiscovered warns at startup when the compiled-in global
// directory the c0wrk packs are seeded into is NOT among the effective
// configured discovery dirs the skill/agent watchers use — a custom list
// that omits it silently orphans every seeded pack. Best-effort, non-fatal;
// an empty seedDir (nothing seeded) is a no-op.
func warnIfSeedDirUndiscovered(lg *slog.Logger, kind, seedDir string, discovered []string) {
	if lg == nil || seedDir == "" {
		return
	}
	seed := filepath.Clean(seedDir)
	for _, d := range discovered {
		if filepath.Clean(d) == seed {
			return
		}
	}
	lg.Warn("c0wrk packs are seeded into a global directory that is absent from the configured discovery dirs; the seeded packs may be undiscoverable — add the directory to the dirs list",
		"kind", kind, "seed_dir", seedDir, "discovered_dirs", discovered)
}

// FrontendAPILifecycle holds infrastructure/lifecycle methods that must NOT
// be exposed as Wails RPC methods (Init and SetConfigLoadState included).
// FrontendAPI owns a pointer; desktop reaches it via FrontendAPI.Lifecycle(),
// a benign RPC getter — Wails does not recursively bind methods on returned
// struct pointers.
type FrontendAPILifecycle struct {
	f *FrontendAPI
}

// Lifecycle returns the accessor for infrastructure methods that must not be
// directly callable from the frontend.
func (f *FrontendAPI) Lifecycle() *FrontendAPILifecycle {
	return &FrontendAPILifecycle{f: f}
}

// appCell reads the app seed field under configMu — the nil guard of the
// guarded RPC entry points (see Init for the publication invariant).
func (f *FrontendAPI) appCell() *Application {
	f.configMu.RLock()
	defer f.configMu.RUnlock()
	return f.app
}

// seedAcquire performs the Init-publication acquire for entry points that
// read seed fields without an app nil guard — it waits on the seedPublished
// flag (see Init). Single atomic load in steady state.
func (f *FrontendAPI) seedAcquire() {
	for !f.seedPublished.Load() {
		// Park briefly instead of a hot Gosched spin: the WAIT is unbounded
		// by design (a guardless RPC cannot proceed without the seed, and
		// first-run tool installs legitimately take minutes), but waiting
		// must not pin a whole core for that duration.
		time.Sleep(200 * time.Microsecond)
	}
}

// Init wires an already-allocated FrontendAPI in place and returns it. It
// lives on FrontendAPILifecycle because every exported FrontendAPI method is
// bound as a frontend-callable Wails RPC, and Init is startup-only
// infrastructure. The desktop App embeds a *FrontendAPI seed whose pointer
// the binding dispatch re-reads on every call, so startup must INITIALIZE
// that seed in place instead of swapping the pointer — no reader may observe
// two distinct values (review finding #52). Standalone instances use
// NewFrontendAPI.
func (l *FrontendAPILifecycle) Init(cfg FrontendAPIConfig) *FrontendAPI {
	f := l.f
	// Publish every seed field under ONE configMu critical section, then raise
	// seedPublished. THIS instance is already reachable when Init runs (the App
	// embeds this seed from NewApp onward), so a Wails binding goroutine may
	// serve an RPC while Startup is still here — a structural happens-before is
	// not achievable, so the ordering rests on two explicit synchronization
	// points:
	//
	//   - Guarded entries read through appCell(): before Init the nil guard
	//     errors out WITHOUT touching other seed fields; after this section,
	//     appCell's RLock is ordered after the Unlock below, so every plain
	//     seed-field read later in the call chain is ordered too.
	//   - Guardless entries call seedAcquire(): it waits on the seedPublished
	//     flag stored immediately after this Unlock; the atomic pair is the
	//     happens-before edge for the caller's subsequent plain reads. The
	//     flag goes up BEFORE the rest of Init (wiring, trust registry, pack
	//     seeding, watchers): those steps only READ seed fields on the Init
	//     goroutine, and goroutines created from here inherit the ordering by
	//     creation.
	//
	// Every Wails RPC entry point performs one of the two acquires before its
	// first seed-field read; helpers touching seed fields carry the same
	// acquire; non-RPC goroutines are ordered by creation. Cleanup re-checks
	// seedPublished with a bare Load, deliberately NOT a blocking seedAcquire,
	// because shutdown may run on a different goroutine than Startup.
	//
	// Except config/logLevel (written under configMu) and watcher (watcherMu),
	// the seed fields are written ONLY here, exactly once; test-constructed
	// FrontendAPI values never race an Init.
	f.configMu.Lock()
	f.app = cfg.App
	f.logger = cfg.Logger
	f.config = cfg.Config
	f.configPath = cfg.ConfigPath
	f.store = cfg.Store
	f.projStore = cfg.ProjStore
	f.reviewStore = cfg.ReviewStore
	f.sessionLogger = cfg.SessionLogger
	f.logLevel = cfg.LogLevel
	f.watcher = cfg.Watcher
	f.projectManager = cfg.ProjectManager
	f.agentDir = cfg.AgentDir
	// Derive the webview GPU run snapshot inside the same critical section
	// (issue #34): the running policy must reflect the state file as it was
	// at launch, not after any Settings write; the stderr-observation flag
	// comes from desktop so the snapshot matches the wails.Run resolution.
	// See specs/domains/webview-gpu-policy.md.
	run := DeriveWebviewGpuRun(runtime.GOOS, cfg.AgentDir, cfg.WebviewGpuStderrObserved, f.logger)
	f.webviewGpuRunning, f.webviewGpuRunningSource = run.Policy, run.Source
	f.terminalManager = cfg.TerminalManager
	f.emitEvent = cfg.EmitEvent
	f.appCtx = cfg.AppCtx
	f.quitApp = cfg.QuitApp
	f.onExperimentalChanged = cfg.OnExperimentalChanged
	f.onMinimizeToTrayChanged = cfg.OnMinimizeToTrayChanged
	f.trayCrashGuardNoticeProvider = cfg.TrayCrashGuardNoticeProvider
	// Wire the session-orchestrator factory's config source to a
	// lock-respecting conversion: the factory runs on Wails call goroutines,
	// concurrently with Settings saves that mutate f.config's maps IN PLACE
	// under configMu, so it must convert under the same lock instead of
	// ranging the live maps unlocked.
	//
	// The wiring MUST happen inside this critical section, BEFORE the
	// seedPublished store below: an early CreateSession between the store and
	// a post-Unlock wiring would take the factory's unlocked startup-config
	// fallback — ranging the live maps while a settings save mutates them.
	// SetBuilderConfigProvider itself is a lock-free atomic store, so holding
	// configMu here cannot deadlock it.
	if cfg.App != nil {
		f.app.SetBuilderConfigProvider(func() *core.BuilderConfig {
			f.configMu.RLock()
			defer f.configMu.RUnlock()
			if f.config == nil {
				return nil
			}
			return f.toBuilderConfigLocked()
		})
	}
	// Publication point for seedAcquire: raised as soon as the sixteen seed
	// fields are written — BEFORE the remaining in-critical-section work —
	// so helpers Init itself calls (which pass their own seedAcquire) do not
	// deadlock on a flag only Init can raise. Readers released here see every
	// seed field above.
	f.seedPublished.Store(true)

	// Seed the effective Model Profiles gate cache (ConfigResponse.model_profiles)
	// so GetConfig stays a pure in-memory read; every later Model Profiles
	// mutation refreshes it. Folded into the same critical section as the
	// seed publication (the refresh reads f.config). See
	// specs/domains/model-profiles.md.
	f.refreshModelProfilesGateLocked()
	f.configMu.Unlock()

	// Register the spawn-layer drift handler BEFORE the registry mirror: a
	// drift the first raw-eligible spawn catches must be able to remove its
	// config record (onGitTrustDrift), or the next registry sync would
	// resurrect the evicted trust. Registration must precede syncGitTrustRegistry
	// for the same reason — from that call on, raw-eligible entries exist.
	// See specs/decisions/070-git-semantic-trust.md (spawn-path recheck).
	gittrust.SetDriftHandler(f.onGitTrustDrift)

	// Collapse differently-spelled duplicate trust records (ADR-158) BEFORE
	// the first mirror, so the registry and every later recheck see one
	// record per repository. Fail-soft.
	f.dedupeTrustedGitRepos()

	// Rewrite records whose semantic fingerprint predates the path-free
	// identity (the SHA-256 of the path-bearing snapshot) BEFORE the first
	// mirror: that old identity is one no live scan can reproduce, so the
	// first raw-eligible spawn would evict every such trust at once. Fail-soft.
	f.migratePathBearingSemanticFingerprints()

	// Mirror the trusted-repo list into the process-wide git trust registry
	// (core/gittrust) — fail-closed when config is nil or the list is empty.
	f.syncGitTrustRegistry()

	// Install the capability catalog's change handler BEFORE anything can arm
	// a directory watcher: seedGlobalPacks (below) invalidates the c0wrk-owned
	// pack directories, which registers them and arms their watchers — an
	// event observed while the handler is still nil would be dropped.
	f.installCapabilityChangeHandler()

	// Reconcile the c0wrk-owned packs in the GLOBAL agent directories with
	// their sidebar surface gates BEFORE the directory watchers are created,
	// so the reconciled directories are watched on this launch: enabled
	// surfaces seed (idempotent, user-owned dirs preserved), disabled
	// surfaces unseed — converging the disk to the config. See
	// specs/decisions/056-research-always-on-global-seeding.md.
	f.seedGlobalPacks()

	// Discovery and the watchers below follow the CONFIGURED dir lists; warn
	// when the compiled-in seed dir is absent (see warnIfSeedDirUndiscovered).
	seedSkillsDir, seedAgentsDir := "", ""
	if cfg.AgentDir != "" {
		seedSkillsDir = config.SkillsDir(cfg.AgentDir)
		seedAgentsDir = config.AgentsDir(cfg.AgentDir)
	}

	// Register the global skill/agent directories with the capability
	// catalog (watched from startup when they exist; project and framework
	// directories follow on first lookup). A watched change emits
	// skills:changed / agents:changed so the frontend refreshes without an
	// app restart.
	var skillDirs, agentDirs []string
	if cfg.Config != nil && len(cfg.Config.Skills.Dirs) > 0 {
		skillDirs = resolveCatalogDirs(cfg.Config.Skills.Dirs, cfg.AgentDir, config.ExpandEnvVars, f.logger)
	}
	warnIfSeedDirUndiscovered(f.logger, "skills", seedSkillsDir, skillDirs)
	if cfg.Config != nil && len(cfg.Config.Agents.Dirs) > 0 {
		agentDirs = resolveCatalogDirs(cfg.Config.Agents.Dirs, cfg.AgentDir, config.ExpandEnvVars, f.logger)
	}
	warnIfSeedDirUndiscovered(f.logger, "agents", seedAgentsDir, agentDirs)
	f.startCapabilityWatchers(skillDirs, agentDirs)

	// Start watchers for global custom command directories (ADR-096) — the
	// backend's own startup-only watchers: commands stay out of the capability
	// catalog (ADR-168), so unlike skills/agents a command directory created
	// after startup is not picked up until an app restart. Changes invalidate
	// the command cache and emit commands:changed. The resolved list also
	// seeds ListCommands's discovery — the backend owns command scanning
	// (core never consumes commands).
	if cfg.Config != nil && len(cfg.Config.Commands.Dirs) > 0 {
		dirs := resolveCatalogDirs(cfg.Config.Commands.Dirs, cfg.AgentDir, config.ExpandEnvVars, f.logger)
		f.setCommandBaseDirs(dirs)
		f.startCommandsWatchers(dirs)
	} else {
		f.setCommandBaseDirs(nil)
	}

	// Wire the managed-worktree lifecycle owner into the session manager's
	// lazy restore: managed sessions fail closed (never fall back to the
	// project checkout) until this ensurer guarantees their tree exists.
	f.installWorkspaceEnsurer()

	return f
}

// SetConfigLoadState sets the config loading state for display by GetConfig.
// Called by desktop after initial config loading; on the Lifecycle like Init
// to stay off the Wails RPC surface.
func (l *FrontendAPILifecycle) SetConfigLoadState(errors []string) {
	// OnStartup runs on its own Wails goroutine while bound RPCs may already
	// be served — this writer takes the same configMu lock every other
	// configLoadErrors writer holds.
	l.f.configMu.Lock()
	l.f.configLoadErrors = errors
	l.f.configMu.Unlock()
}

// webAccessLoadWarningPrefix is the shared prefix of every warning the
// web_access section produces — the exact cut the refresh below replaces on;
// no other section's warning carries it.
const webAccessLoadWarningPrefix = "web_access"

// RefreshWebAccessLoadWarnings recomputes the web_access section's warnings
// in the config-load-warning channel so the Settings banner live-follows the
// transport (ADR-102): every webAccessLoadWarningPrefix entry is dropped and
// the CURRENT state's warnings are appended — a surgical one-section
// replacement, never a clear-all. The desktop control RPCs MUST invoke it
// OUTSIDE webAccessMu (it takes configMu; UpdateExperimentalFeatures holds
// configMu while taking webAccessMu, so the reverse order is an ABBA cycle).
// A concurrent GetConfig across the mutation+refresh gap can see the new
// section beside the old warning — the staleness this method bounds.
// See specs/domains/web-access.md.
func (l *FrontendAPILifecycle) RefreshWebAccessLoadWarnings() {
	l.f.configMu.Lock()
	defer l.f.configMu.Unlock()

	if l.f.config == nil {
		return
	}
	fresh := config.WebAccessLoadWarnings(l.f.config.WebAccess, l.f.config.Experimental.Enabled)
	kept := make([]string, 0, len(l.f.configLoadErrors)+len(fresh))
	for _, w := range l.f.configLoadErrors {
		if strings.HasPrefix(w, webAccessLoadWarningPrefix) {
			continue
		}
		kept = append(kept, w)
	}
	kept = append(kept, fresh...)
	l.f.configLoadErrors = kept
}

// ctx returns the application context, falling back to context.Background()
// when appCtx is not configured (tests).
func (f *FrontendAPI) ctx() context.Context {
	f.seedAcquire()
	if f.appCtx != nil {
		return f.appCtx()
	}
	return context.Background()
}

// serviceLLMTimeout returns the configured timeout for one-shot "service"
// LLM requests (session title, commit message, prompt optimization) —
// never part of the main chat loop. Falls back to 600s when config is unset
// or zero, so the frontend never hangs on an unresponsive provider.
func (f *FrontendAPI) serviceLLMTimeout() time.Duration {
	f.configMu.RLock()
	cfg := f.config
	f.configMu.RUnlock()
	if cfg != nil && cfg.Timeouts.ServiceLLMRequestTimeout > 0 {
		return time.Duration(cfg.Timeouts.ServiceLLMRequestTimeout) * time.Second
	}
	return 600 * time.Second
}

// EmitSessionEvent emits a session-scoped event through the combined UI +
// persistence path (delegates to Application) — used by desktop-layer
// callbacks (e.g. plan approval) so events survive app restarts.
func (f *FrontendAPI) EmitSessionEvent(evt session.Event) {
	f.seedAcquire()
	if f.app != nil {
		f.app.EmitSessionEvent(evt)
	}
}

// switchLockTimeout bounds how long SwitchProject waits to acquire switchMu
// before failing with errSwitchLockTimeout instead of blocking indefinitely
// behind an in-flight switch.
const switchLockTimeout = 5 * time.Second

// switchSectionTimeout bounds how long a switch may HOLD switchMu once
// acquired: the section runs a SEQUENCE of soft-failing ops, so per-op store
// deadlines alone would let holds stack under a saturated machine — every
// store round-trip in it derives from one ctx carrying this deadline. The
// only wait inside the section not derived from it is createSessionForProject's
// deadline-less orchestrator build (pre-checked; may hold past this): the
// vector leg flips the status source and arms the deferred build without
// building, and the LRU-eviction drain wait it used to pay now belongs to the
// routed-request / deferred-build path (refreshFocusStatus → ManagerForRoot),
// which holds no switchMu.
// Overruns still surface as a WARN at switchHeldWarnThreshold, letting the
// next bounded acquireSwitchLock recover the UI.
const switchSectionTimeout = 30 * time.Second

// switchHeldWarnThreshold is the hold duration at or above which
// SwitchProject logs a WARN after releasing switchMu.
const switchHeldWarnThreshold = 3 * time.Second

const gitRepoCacheTTL = 30 * time.Second

const gitRepoCacheMaxSize = 100

// gitRepoCacheEntry holds a cached IsGitRepo result with expiry.
type gitRepoCacheEntry struct {
	isRepo bool
	expiry time.Time
}

// isGitRepo reports whether dir is inside a git work tree, cached for
// gitRepoCacheTTL to avoid repeated git spawning during rapid file-tree
// refresh cycles (see specs/domains/git-auto-fetch.md). Returns false for
// No Project.
func (f *FrontendAPI) isGitRepo(dir string) bool {
	if f.isNoProject() {
		return false
	}
	now := time.Now()

	f.gitRepoCacheMu.Lock()
	if e, ok := f.gitRepoCache[dir]; ok && now.Before(e.expiry) {
		f.gitRepoCacheMu.Unlock()
		return e.isRepo
	}
	// Lightweight sweep: remove expired entries when the cache grows large.
	// If all entries are still valid (within TTL), evict the oldest to bound memory.
	if len(f.gitRepoCache) > gitRepoCacheMaxSize {
		type cacheEntry struct {
			key    string
			expiry time.Time
		}
		entries := make([]cacheEntry, 0, len(f.gitRepoCache))
		for k, e := range f.gitRepoCache {
			entries = append(entries, cacheEntry{key: k, expiry: e.expiry})
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].expiry.Before(entries[j].expiry) })
		toDelete := len(f.gitRepoCache) - gitRepoCacheMaxSize
		for i := 0; i < toDelete; i++ {
			delete(f.gitRepoCache, entries[i].key)
		}
	}
	f.gitRepoCacheMu.Unlock()

	isRepo := workspace.IsGitRepo(f.ctx(), dir)

	f.gitRepoCacheMu.Lock()
	if f.gitRepoCache == nil {
		f.gitRepoCache = make(map[string]gitRepoCacheEntry)
	}
	f.gitRepoCache[dir] = gitRepoCacheEntry{isRepo: isRepo, expiry: now.Add(gitRepoCacheTTL)}
	f.gitRepoCacheMu.Unlock()

	return isRepo
}

// isNoProject reports whether the active project is the "No Project"
// pseudo-project.
func (f *FrontendAPI) isNoProject() bool {
	f.activeProjectMu.RLock()
	defer f.activeProjectMu.RUnlock()
	return f.activeProjectID == project.NoProjectID
}

// Cleanup releases resources owned by FrontendAPI (desktop.Shutdown; on the
// Lifecycle to stay off the Wails RPC surface). Every step logs its duration
// — this runs on the main goroutine, so a slow step is a frozen app and the
// per-step records make it attributable. NOTE: f.sessionLogger is
// deliberately NOT closed here — desktop owns it and closes it at the very
// end of App.Shutdown; closing it here silenced every later shutdown record.
func (l *FrontendAPILifecycle) Cleanup() {
	// Deliberately NOT seedAcquire: a blocking wait would hang Shutdown on
	// any seed Init never published (a quit racing a slow startup phase, or
	// a hand-constructed test instance). Unpublished seed = nothing to clean
	// up and no seed fields read; a true reading orders every plain read
	// below exactly like seedAcquire does.
	if !l.f.seedPublished.Load() {
		return
	}
	f := l.f
	cleanupStart := time.Now()
	cleanupStep := func(name string) {
		f.log().Info("cleanup step complete",
			"step", name,
			"step_ms", time.Since(cleanupStart).Milliseconds())
	}
	// Cancel every instance's in-flight browser sign-ins FIRST: ChatGPT's
	// loopback listener and the providers' goroutines must not outlive
	// teardown. Requested stops close with quiet cancelled events and never
	// block cleanup.
	for _, state := range f.chatgptAuths.all() {
		_ = f.cancelProviderSignIn(state)
	}
	for _, state := range f.kimiAuths.all() {
		_ = f.cancelProviderSignIn(state)
	}
	// Stop the periodic auto-fetch ticker first so no new background fetch
	// starts while the rest of the backend tears down (non-blocking; an
	// in-flight fetch is bounded by remoteGitCmdTimeout — see
	// specs/domains/git-auto-fetch.md).
	f.stopAutoFetchLoop()
	cleanupStep("stopAutoFetchLoop")
	if f.terminalManager != nil {
		f.terminalManager.StopAll()
	}
	cleanupStep("terminalStopAll")
	f.vectorRootsRegistry().ShutdownAll()
	cleanupStep("vectorShutdown")
	f.watcherMu.Lock()
	if f.watcher != nil {
		if err := f.watcher.Close(); err != nil {
			f.log().Error("failed to close workspace watcher", "error", err)
		}
		f.watcher = nil
	}
	f.watcherMu.Unlock()
	cleanupStep("workspaceWatcherClose")
	f.closeCapabilityWatchers()
	f.closeCommandsWatchers()
	cleanupStep("capabilityWatchersClose")
	if f.store != nil {
		if err := f.store.Close(); err != nil {
			f.log().Error("failed to close session store", "error", err)
		}
	}
	if f.projStore != nil {
		if err := f.projStore.Close(); err != nil {
			f.log().Error("failed to close project store", "error", err)
		}
	}
	if f.reviewStore != nil {
		if err := f.reviewStore.Close(); err != nil {
			f.log().Error("failed to close review store", "error", err)
		}
	}
	cleanupStep("storeClose")
}

// log returns the instance logger, falling back to slog.Default() when nil.
func (f *FrontendAPI) log() *slog.Logger {
	f.seedAcquire()
	if f.logger != nil {
		return f.logger
	}
	return slog.Default()
}

// vectorRootsRegistry returns the per-root vector-index registry, creating
// it on first use (tests may pre-set f.vectorRoots).
func (f *FrontendAPI) vectorRootsRegistry() *VectorRoots {
	f.vectorRootsMu.Lock()
	defer f.vectorRootsMu.Unlock()
	if f.vectorRoots == nil {
		f.vectorRoots = newVectorRoots(f)
	}
	return f.vectorRoots
}

// SetVectorRootsFactory wires the manager factory the desktop background
// ONNX init produced, together with the readiness channel (closed once the
// init settles) and the once-guarded embedder close run by ShutdownAll.
// On the Lifecycle to stay off the Wails RPC surface.
func (l *FrontendAPILifecycle) SetVectorRootsFactory(factory func() (*vectorindex.Manager, error), ready <-chan struct{}, closeEmbedder func() error) {
	l.f.vectorRootsRegistry().SetFactory(factory, ready, closeEmbedder)
}

// SetVectorIndexEnabledHook wires the desktop-side seam behind
// UpdateIndexingSettings's enabled transitions: the hook receives false to
// invalidate any in-flight background ONNX init (it must run BEFORE the RPC
// calls VectorRoots.Disable) and true to relaunch that init (fresh embedder,
// factory, and ready channel, ending in SetVectorRootsFactory +
// InitVectorIndexForActiveProject). Registered once by desktop startup; nil
// (a no-op RPC leg) in tests.
// Moved to FrontendAPILifecycle to avoid exposure on the Wails RPC surface.
func (l *FrontendAPILifecycle) SetVectorIndexEnabledHook(fn func(enabled bool)) {
	l.f.vectorIndexEnabledHook.Store(&fn)
}

// VectorIndexConfigSnapshot returns a copy of the live vector_index config
// section, read under configMu. The restartable desktop init (startup launch
// and every UpdateIndexingSettings enabled=true relaunch) reads its knobs
// through here so it never races a Settings save mutating the shared config
// in place. The exclude list is cloned for the same reason.
// Moved to FrontendAPILifecycle to avoid exposure on the Wails RPC surface.
func (l *FrontendAPILifecycle) VectorIndexConfigSnapshot() config.VectorIndexConfig {
	l.f.configMu.RLock()
	defer l.f.configMu.RUnlock()
	if l.f.config == nil {
		return config.VectorIndexConfig{}
	}
	vi := l.f.config.VectorIndex
	vi.ExcludePatterns = slices.Clone(vi.ExcludePatterns)
	return vi
}

// VectorIndexingPolicySnapshot returns the resolved indexing policy (honoured
// ignore files, exclude patterns, submodule walking) from the LIVE config,
// under configMu. The desktop manager factory calls this per manager build,
// so managers created after an UpdateIndexingSettings save carry the new
// policy without an app restart.
// Moved to FrontendAPILifecycle to avoid exposure on the Wails RPC surface.
func (l *FrontendAPILifecycle) VectorIndexingPolicySnapshot() VectorIndexingPolicy {
	l.f.configMu.RLock()
	defer l.f.configMu.RUnlock()
	return l.f.indexingPolicySnapshotLocked()
}

// VectorRoots exposes the per-root registry for desktop-side wiring (the
// Application's late-bound router needs the same instance).
func (l *FrontendAPILifecycle) VectorRoots() *VectorRoots {
	return l.f.vectorRootsRegistry()
}

// VectorCorpusRegistry exposes the process-level shared-corpus registry for
// the desktop manager factory (ManagerConfig.Corpus). Nil before the
// registry is constructed.
// Moved to FrontendAPILifecycle to avoid exposure on the Wails RPC surface.
func (l *FrontendAPILifecycle) VectorCorpusRegistry() *vectorindex.CorpusRegistry {
	return l.f.vectorCorpusRegistry()
}

// NotifyVectorFileChange triggers debounced incremental re-indexing on the
// manager of the given workspace root ("" = the focus root) — the
// file-mutating post-execute hook's entry point; a root with no live manager
// is a no-op (it indexes from scratch when next routed to).
func (l *FrontendAPILifecycle) NotifyVectorFileChange(root string) {
	l.f.vectorRootsRegistry().NotifyFileChangeForRoot(root)
}

// SetVectorEmbedderInfo records the embedder's execution-provider facts for
// every subsequent VectorIndexStatus payload. Called once by desktop's
// background vector init — including the unavailable paths, where the info
// makes the failure self-explanatory in the status. After init the facts are
// mutated only by ApplyVectorProviderDegrade (the runtime provider slide).
func (l *FrontendAPILifecycle) SetVectorEmbedderInfo(info VectorEmbedderInfo) {
	l.f.vectorRootsMu.Lock()
	l.f.vectorEmbedderInfo = info
	l.f.vectorRootsMu.Unlock()
}

// ApplyVectorProviderDegrade folds a runtime hardware→CPU provider slide
// (embedding.EmbedderConfig.OnProviderDegrade) into the
// stored embedder facts: the effective provider becomes `to`, the runtime
// cause replaces FallbackReason (the slide is the last, decisive divergence
// from the requested provider), and the hardware-path verification verdicts
// are dropped — they describe the provider that just died, and a stale
// `cuda_verified: true` beside `execution_provider: "cpu"` would lie. Every
// status producer reads these facts, so the requested/effective pair
// (ADR-045) stays honest after the slide without any dedicated re-emit.
//
// ok=false reports "no embedder facts recorded": a slide during the init-time
// warmup probes lands before SetVectorEmbedderInfo — there is nothing to
// mutate, and the init path re-reads the provider after the probes, so the
// recorded facts are honest without this call. Never fails otherwise.
func (l *FrontendAPILifecycle) ApplyVectorProviderDegrade(to, cause string) (VectorEmbedderInfo, bool) {
	l.f.vectorRootsMu.Lock()
	defer l.f.vectorRootsMu.Unlock()
	info := l.f.vectorEmbedderInfo
	if info.IsZero() {
		return info, false
	}
	info.EffectiveProvider = to
	info.FallbackReason = cause
	info.CUDAVerified = nil
	info.OVDevice = ""
	l.f.vectorEmbedderInfo = info
	return info, true
}

// applyEmbedderInfo fills the execution-provider fields of a
// VectorIndexStatus from the stored embedder info; called by every status
// producer before emitting so the facts stay consistent across variants.
// Zero-value fields stay empty and are omitted from the JSON payload.
func (f *FrontendAPI) applyEmbedderInfo(st *VectorIndexStatus) {
	f.vectorRootsMu.Lock()
	info := f.vectorEmbedderInfo
	f.vectorRootsMu.Unlock()
	if info.IsZero() {
		return
	}
	st.ExecutionProvider = info.EffectiveProvider
	st.RequestedExecutionProvider = info.RequestedProvider
	st.ProviderFallbackReason = info.FallbackReason
	st.CUDAVerified = info.CUDAVerified
	st.OVDevice = info.OVDevice
	st.DeviceID = info.DeviceID
}

// InitVectorIndexForActiveProject drains the project-switch vector setup
// deferred while the manager factory was still being built (see
// deferredVectorProject and specs/decisions/081-vector-per-root-registry.md).
// The frontend's first SwitchProject on backend:ready usually beats the
// background ONNX init, so switchProjectSetupVector skips and defers; this is
// called right after the factory lands. It serializes with SwitchProject via
// switchMu — it runs entirely before the in-flight switch (empty deferred
// slot; the switch's own setup sees the ready registry) or after it (the slot
// holds the destination and is applied here). No-op when nothing was
// deferred, for No Project, and when no project is active.
func (l *FrontendAPILifecycle) InitVectorIndexForActiveProject() {
	f := l.f
	if f == nil || !f.vectorRootsRegistry().FactoryReady() {
		return
	}

	f.switchMu.Lock()
	defer f.switchMu.Unlock()

	f.vectorSetupMu.Lock()
	p := f.deferredVectorProject
	f.deferredVectorProject = nil
	f.vectorSetupMu.Unlock()
	if p == nil {
		return
	}

	// Only apply when the deferred project is still the active one: a
	// superseding switch (serialized behind switchMu above) would already
	// have run its own setup and cleared the deferred slot.
	f.activeProjectMu.RLock()
	activeID := f.activeProjectID
	f.activeProjectMu.RUnlock()
	if p.ID != activeID {
		return
	}

	if err := f.switchProjectSetupVector(context.Background(), p); err != nil {
		f.log().Warn("deferred vector index setup failed", "project", p.ID, "error", err)
	}
}
