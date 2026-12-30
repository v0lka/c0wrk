# Session Lifecycle

## Purpose

Manages the lifecycle of user sessions: creation, message handling, task execution, persistence, and resumption after failure.

## Key Files

- `backend/session/manager.go` — SessionManager (session CRUD, message routing, plan review state)
- `backend/session/manager_execution.go` — SendMessage (incl. the live-send branch + `ErrPausePending` pausing-window rejection), CancelTask execution flows
- `core/tools/declare_plan.go` — `declare_plan` tool (`present` / `await_approval` modes); under ADR-012 plan review is a Conductor-invoked tool, not a pipeline stage
- `backend/events.go` — `EventPlanApprovalResponse` constant (frontend → backend plan-approval decision event)
- `backend/config/paths.go` — centralized path functions (single source of truth for ~/.c0wrk/ directory structure); codec-extension model for session artifacts (`SessionArtifactExtension`, `SessionArtifactAlgorithmsInProbeOrder`, `SessionLogPathFor`/`SessionDumpPathFor`); `RemoveSessionArtifactsExceptWorkspace` (the archive purge: SessionDir artifacts minus the surviving CHAT workspace, ADR-169 D6)
- `internal/fsutil/fsutil.go` — `RemoveAll`, the read-only-tolerant tree removal behind every session/project purge (fast path `os.RemoveAll`; on failure every directory's owner-write bit is restored and the removal is retried once; symlinks never followed) — see § Session Archival, the purge primitive
- `backend/config/session_artifacts.go` — the `session_artifacts.compression` config section ([ADR-121](../decisions/121-session-artifact-compression.md)): closed enum none|gzip|zstd, zstd window bounds 10..27, fail-soft load normalization + fail-closed save gate
- `github.com/v0lka/fl1nt/appendcodec` — append-safe gzip/zstd codec layer behind the session artifacts (Flush-per-record durable writes, `DetectMagic` sniffing, same-descriptor TOCTOU-safe opens)
- `github.com/v0lka/c0wrk/core/conductor/step_dump_tracker.go` — StepDumpTracker (per-step LLM dump file management; takes the configured codec via `WithCodec`/`WithCodecWindowLog`)
- `backend/session/file_coherence.go` — FileCoherenceTracker (cross-session conflict detection)
- `backend/session/persistence.go` — SessionStore (SQLite persistence including plan review state); session list queries compute effective activity (newest persisted chat message / terminal command) — see § Session Activity Semantics
- `core/orchestrator_mcp_prepare.go` — `prepareTaskMCP`: synchronous durable mention preparation and one current-mode snapshot before any task execution or resume wave
- `backend/session/persistence_mcp.go` — atomic task-scoped mention union and ordered load; authorization-state errors propagate for retry
- `backend/session/persistence_fork.go` — `(*SQLiteSessionStore).ForkSession` deep-copy (messages, tasks + their steps/facts/attachments/trajectory/goal state/E2S state/delegations/MCP mentions, terminal commands, work directories) with regenerated identifiers in a single atomic transaction; `ForkSessionWithBinding` additionally commits a prepared managed fork binding
- `backend/session/persistence_promote.go` — `(*SQLiteSessionStore).PromoteSessionToProject`: one transaction re-parenting `sessions.project_id` (`__no_project__` → CODE project, archived cleared) and rewriting persisted metadata path prefixes (raw + JSON-escaped, longest first); see § Session Promotion
- `backend/session/manager_promote.go` — `Manager.EvictSession` (in-memory drop without fs changes, single-flight-aware) and `Manager.MoveSessionStorage`/`UndoMoveSessionStorage` (the two-hop rename move of the session directory + workspace lift, best-effort rollback)
- `backend/frontend_api_session_promote.go` — `FrontendAPI.PromoteSessionToProject`: guards, internal project creation, terminal stop → evict → move → store tx, pointer swap, fail-soft `git init`, compensation
- `frontend/src/components/layout/PromoteSessionDialog.tsx` + `frontend/src/api/sessions.ts` (`promoteSessionToProject`) — the chat-side promotion UX (ADR-less; see § Session Promotion)
- `backend/frontend_api_worktrees.go` — the Git lifecycle owner RPC surface for managed sessions (ADR-080/ADR-091): `SendMessage`'s send-time workspace binding (`bindSessionWorkspace`: provision/adopt → persist inside the fresh window → evict → lazily restore, compensated on failure), the restore `WorkspaceEnsurer` installed on the manager, `ForkSession`'s managed branch, and the `DeleteSession`/`DeleteSessionWithOptions`/`ArchiveSessionWithOptions` tree-release protocols
- `backend/session_archive_migration.go` — the legacy archive cleanup engine (ADR-169 D7 as amended by ADR-170): the sweep core (`runLegacyArchiveMigration` — SessionDir artifact purge with the workspace kept, ownerless-clean-tree release, dirty/locked-tree skip with the `session_archive_migration_blocked` note, every per-session failure reported with its id, name, SessionDir and error text) executed ONLY through the consent RPC; see § Legacy Archive Migration
- `backend/frontend_api_archive_migration.go` — the opt-in RPC surface (ADR-170): `GetLegacyArchiveMigrationStatus` (the pure scan driving the startup consent modal), `RunLegacyArchiveMigration` (the sweep's only trigger, synchronous, single-flighted with an explicit already-running refusal; its result carries the `failures` rows) and `RevealLegacyArchiveSessionDir` (the per-failure "show in file manager" reveal of an archived row's SessionDir, rebuilt server-side)
- `frontend/src/hooks/useLegacyArchiveCleanup.ts` + `frontend/src/stores/legacyArchiveCleanupStore.ts` + `frontend/src/components/layout/LegacyArchiveCleanupDialog.tsx` + `frontend/src/components/layout/LegacyArchiveFailureList.tsx` + `frontend/src/components/layout/LegacyArchiveCleanupBadge.tsx` + `frontend/src/api/legacyArchive.ts` — the frontend half: the mount/`backend:ready` status pull, the modal's state machine with the persisted "don't show again" dismissal and the persisted `attention` flag a failed run raises, the consent dialog with the honest loss copy, the result's per-failure list with its Reveal action, the status-bar badge that re-opens a failed run's report instead of the startup re-offer, and the RPC wrappers (the result boundary guard requires `failures`)
- `backend/session/workspace_binding.go` — typed immutable `WorkspaceBinding` (`local` / `managed_worktree` / nil for CHAT), `NormalizeWorkspaceBinding`, `SessionDraft` (the internal identity seam behind `Manager.CreateSession` and managed forks); see [session-worktrees.md](session-worktrees.md)
- `frontend/src/stores/sessionWorkspaceStore.ts` — the chat-side pending-choice state (ADR-091): a transient per-fresh-session `choices` map plus the single-slot `consumingFor` consumption window; cleared when the send settles (success consumes the choice; a bind refusal re-arms it)
- `frontend/src/components/chat/SessionWorkspaceSelector.tsx` — the chat toolbar's workspace selector: interactive `local` / `branch…` while the ACTIVE session is FRESH (confirmed-empty transcript, no task), the preparing hint while a send consumes the choice, and the read-only pinned display for an existing session
- `frontend/src/components/GitPanel/BranchPicker.tsx` — the switch-branch dialog with its intent-separated pick mode (`branchPickerMode: 'draft'`): rows record the pending workspace choice of the active FRESH session (remote-tracking rows too — a remote pick records a create-branch request from the remote-tracking start point); nothing provisions at pick time, and no in-place checkout ever runs
- `backend/session/workspace_context.go` — `ResolveSessionContexts`: project identity vs execution workspace vs Git-panel target (never interchangeable)
- `backend/session/persistence_binding.go` — `sessions.workspace_binding` migration + binding encode/decode shared by load/list queries
- `backend/session/events.go` — event data structs (session lifecycle + plan review)
- `backend/session/emitter.go` — EventEmitter (fans out to the Wails UI and persistence through the combined emitFunc built at Application init)
- `backend/session/event_persister.go` — EventPersister (persists events to SQLite)
- `backend/session/task_adapter.go` — task step/fact/attachment adapter for persistence
- `backend/session/manager_attachment.go` — file attachments: `AttachFiles`/`RemovePendingAttachment`/`GetSessionAttachments`, pending-attachment staging (documents + images), `attachments:changed` emission, image metadata persistence/restore
- `backend/session/image_processor.go` — image decode/resize/re-encode/thumbnail (png/jpeg/gif/webp via stdlib + `golang.org/x/image/webp`)
- `backend/session/clipboard.go` — cross-platform clipboard probe precedence (image → file URLs → text) and attachment staging
- `frontend/src/hooks/useFileDrop.ts` — native `files:dropped` subscription, drag overlay, and webview-navigation suppression
- `frontend/src/hooks/useStageAttachments.ts` — shared picker/drop attachment staging with vision filtering
- `backend/frontend_api_attachment.go` — FrontendAPI attachment RPC surface
- `core/markitdown/converter.go` — markdown conversion of attached files (shells out to the managed `markitdown` CLI, ADR-010); `core/markitdown/vision.go` + `driver.go` — optional vision-assisted conversion via the markitdown Python API (embedded stdlib-only OpenAI-compatible client; the CLI exposes no LLM flags), per-document `VisionOptions` resolved from the currently active model. markitdown 0.1.9 captions only pptx images internally, so the driver adds two passes: PDF-embedded-image extraction (pdfminer XObject walk + Pillow decode) appended as an `## Embedded images` section, and data-URI replacement for docx/html/epub (converts with `keep_data_uris=True`, captions each blob, strips the base64 from the output); `core/visionresolver.go` — model/provider → vision-params mapping (vision capability gate via `ModelRegistry.ResolveLocal`; anthropic_compatible proxies excluded — no OpenAI-compatible surface)
- `core/tools/read_file_doc.go` — read_file document wrapper; vision resolver attached to the task context by the Orchestrator, conversion cache key includes the vision identity
- `backend/session/title.go` — auto title generation via LLM
- `backend/frontend_api_session.go` — the FrontendAPI session RPC surface (create/fork/delete/list/rename/archive/pin, send, cancel, pause/resume, compaction, tokens, runtime status, history, blackboard/step-output reads, pending-message resolution)
- `backend/database.go` — `OpenDatabase`: the single shared `*sql.DB` (`modernc.org/sqlite`, CGO-free) opened in WAL with the per-connection `busy_timeout`/`foreign_keys` pragmas, handed to both the session and the project store
- `core/terminal/manager.go` + `backend/frontend_api_terminal.go` — the per-session PTY registry (`Start`/`Stop`/`StopAll`) and its RPC surface (`StartTerminal`/`StartTerminalInDir`/`StopTerminal`); see § Per-Session Terminal Lifetime
- `frontend/src/types/models.ts` + `frontend/src/types/guards.ts` — the frontend `SessionInfo`/`WorkspaceBinding` DTOs and the `isSessionInfo` boundary validator
- `frontend/src/types/messages.ts` + `frontend/src/lib/chatUtils.ts` — `ChatMessageUI`, the `DisplayItem` union and `groupMessages` (the kind catalog lives in [frontend/rendering.md](frontend/rendering.md))
- `frontend/src/lib/activeSessions.ts` — `deriveSessionStatus`/`effectiveUnfinishedStatus`: the single session-status derivation shared by the sidebar row and the live-sessions radar
- `backend/frontend_api_project.go` — project switch state persistence + destination session fallback; `SaveProjectActiveSession` (targeted saved-session write), `GetLastActiveProjectID` (restart restore)
- `backend/project/persistence.go` — `app_state` key-value table (`SaveAppState`/`LoadAppState`; holds `last_active_project_id`), `SaveSavedSessionID` (updates ONLY `saved_session_id`, preserving open tabs / active file)
- `frontend/src/lib/sessionRestore.ts` — shared restore resolver `resolveRestoreSession` (saved-first → latest non-archived by activity → null) used by both `useProjectSwitchState` and `useSessionLoader`
- `frontend/src/stores/sessionStore.ts` — `selectSession` (explicit user pick; persists `saved_session_id` immediately via `SaveProjectActiveSession`) vs `setActiveSessionId` (restore paths; never echoes to the backend)
- `frontend/src/hooks/useProjectLoader.ts` — startup restore of the last active project (`pickStartupRestoreTarget`, including No Project/CHAT) with the CODE-first fallback
- `frontend/src/hooks/useSessionLoader.ts` — session list load on project activation; saved-first restore via `resolveRestoreSession`, guarded to never override an already-active session
- `core/orchestrator.go` — Orchestrator.HandleMessage, Orchestrator.Resume, `installPauseSignal`/`PauseSession`/`newPauseChecker` (universal pause signal); live user-message queue (`QueueLiveUserMessage`/`DrainLiveUserMessages`/`TakeLiveUserMessages`/`DiscardLiveUserMessages`, wired into every conductor run via `ConductorConfig.UserMessageSource`)
- `backend/session/manager_execution.go` — `ErrPausePending`, `finishLiveLeftover` (follow-up task for undelivered live messages), `sendMessage(presented)` wrapper, `session.pausing` lifecycle
- `backend/session/manager_compaction.go` — manual context compaction flow (`CompactSessionContext`/`CancelSessionCompaction`, `ErrSessionCompacting`, `ErrCompactionInFlight`, compaction_started/compaction_finished events, context_compaction marker persistence + restore via `convertChatMessagesToLLM`) — see [memory/compaction.md](memory/compaction.md) § Manual Context Compaction
- `backend/session/manager_live_send_test.go` — live-send tests (queue-into-running-task, pausing-window rejection, goal/skill rejection, pausing-flag lifecycle)
- `backend/session/manager_wait_interrupt_test.go` — parked-wait interrupt tests (the stop-wait `InterruptWait` RPC and the live-send nudge both ending a parked wait early; request-scoped interrupter lifecycle)
- `frontend/src/lib/chatInputLock.ts` — pure input-lock matrix helpers (`computeChatInputDisabled`, `computeChatPlaceholder`) for the live-send affordance
- `core/orchestrator_goal.go` — goal mode (runGoalLoop, resumeGoalLoop, runGoalTurns, goalLoopResult mid-turn-pause mapping); see [goal-mode.md](goal-mode.md)
- `backend/session/manager_execution.go` — `PauseSession` (delegates to `Orchestrator.PauseSession`), `ResumeSession` (delegates to `ResumeTask`), `InterruptWait` (ends a wait the running task is parked in early — see § Live-send), `hasPausedUnfinishedTask` (nudge-resume router), `SessionRuntimeStatus.Paused`
- `backend/session/manager_goal.go` — SetGoalProposalResolver, ResolveGoalProposal
- `backend/frontend_api_session.go` — FrontendAPI.PauseSession/ResumeSession/InterruptWait (session-level pause/resume + stop-wait RPC surface)
- `backend/frontend_api_goal.go` — FrontendAPI.ConfirmGoal/CancelGoal (goal RPC surface)
- `core/toolnames.go` — NoProjectDisabledTools constants
- `backend/project/manager.go` — EnsureNoProject (pseudo-project lifecycle)

## Core Types

```go
// SessionInfo — session metadata returned to frontend
type SessionInfo struct {
    ID               string
    ProjectID        string
    WorkspaceBinding *WorkspaceBinding // `json:"workspace_binding,omitempty"` — the immutable execution workspace; nil for CHAT
    Name             string
    CreatedAt        string // RFC 3339
    LastActiveAt     string // RFC 3339
    Archived         bool
    Pinned           bool
    Active           bool
    TotalInputTokens  int
    TotalOutputTokens int
    Model            string
    Family           string
    FillPercent      float64 // context-fill percentage (stored in sessions.fill_percent)
    HasUnfinishedTask bool  // derived (not stored): EXISTS unfinished in_progress/paused/failed task; gates the fork button
    UnfinishedTaskStatus string // derived; filled ONLY by the list queries: the latest unfinished task's status, "" when none
}

// HandleOptions — user-specified skill overrides + per-message model/reasoning/goal/E2S/review toggles
type HandleOptions struct {
    TaskID             string                     // non-empty = continuation of existing task
    UserSkills         []string                   // explicitly requested by user via /skill refs (bypass router)
    UserAgents         []string                   // explicitly requested by user via /-mentions (plain or /agent:-qualified; drives the "Requested Subagents" prompt directive)
    UserMCPServers     []string                   // MCP servers explicitly mentioned by user via /-mentions (plain or /mcp:-qualified); enables manual-mode servers task-wide and drives the soft "Requested MCP Servers" prompt directive
    ModelOverride      string                     // non-empty → use this model for all LLM calls; empty → router default
    ReasoningEffort    string                     // non-empty → native reasoning value for all LLM calls; empty → use family default
    SessionPlansDir    string                     // directory for session-scoped plan files (used by declare_plan tool)
    PendingAttachments []conductor.Attachment     // staged document attachments flushed into the blackboard before execution
    PendingImages      []llm.ContentBlock         // staged image attachments (base64 image blocks) injected into the context window (not the blackboard)
    ReviewMode         bool                       // true = message carries code-review feedback the agent must act on (sets ReviewModeKey)
    Goal               bool                       // true = dispatch to runGoalLoop (goal mode)
    GoalBudgetOverride *goal.GoalBudget           // optional per-message turn cap; MaxTurns>0 caps turns, nil/0 = unlimited (no config-level defaults)
    E2S                bool                       // true = dispatch to runE2SLoop (explicit-execution-state mode); mutually exclusive with Goal — an explicit error, never a silent preference
}

// HandleResult — orchestration output
type HandleResult struct {
    Output          string                        `json:"output"`
    RoutingDecision *router.RoutingDecision       `json:"routing_decision"`
    Plan            *conductor.Plan               `json:"plan,omitempty"`
    Blackboard      conductor.Blackboard          `json:"-"`
    Reflections     []conductor.Reflection        `json:"reflections,omitempty"`
    Status          conductor.ExecutionStatus     `json:"status,omitempty"` // typed outcome: success | partial | failed | aborted | cancelled
    Err             error                         `json:"-"` // typed terminal cause of a DEGRADED outcome returned alongside a nil error (today: the goal loop's errored-turn halt), preserved so the manager's auto-retry classifier can errors.As the *llm.Error chain (ADR-065); JSON-omitted — the frontend contract is unchanged
}
```

## Flow

### Session Creation

```
CODE project — New Session creates the row EAGERLY (ADR-091):
User clicks "New Session"
  → Frontend: CreateSession RPC — a plain LOCAL session row + in-memory
    session (orchestrator built for the project checkout) right away:
    fast, nothing provisioned. The row is selected and persisted as the
    project's saved session; an abandoned click just leaves an empty
    local session, same as CHAT mode.
  → Chat toolbar shows the workspace selector while the session is FRESH
    (confirmed-empty transcript, no task): `local` (project working
    tree) or `branch…` (opens the BranchPicker in pick mode — selecting
    an existing branch or creating a new one RECORDS the pending choice
    in sessionWorkspaceStore; no checkout runs at pick time). The same
    choice can be preset by the "new session on branch X" gesture.
  → FIRST send carries the choice as SendMessage's `workspace` argument
    (a local choice — or none — sends null and stays the local session
    it already is):
      ├─ branch choice → bindSessionWorkspace: validate → provision (or
      │   adopt) the managed worktree → persist the binding inside the
      │   fresh window (one atomic statement) → stop the terminal →
      │   evict the in-memory session (staged attachments carried over),
      │   so the send's own access lazily restores an orchestrator built
      │   for the NEW workspace — compensated on failure; provisioning
      │   failures reject the send before any state is touched
      └─ null → the send proceeds in the checkout
    → on success the frontend refreshes the session row (the binding
      mirrors the backend FACT) and drops the consumed choice; a bind
      refusal keeps the session fresh and the choice armed for a resend
      (the reason surfaces as a transcript error card; a send refused while
      the consumption window is busy throws instead — the typed text is
      restored and the sendError hint names the reason — so the user can
      re-pick the branch and resend)
  → After the window closes the toolbar selector shows the session's
    pinned workspace read-only — branch/workspace is immutable for an
    existing session (workspace chosen once per fresh session)

CHAT (No Project) — the same eager creation:
User clicks "New Chat" (or first message in empty state)
  → Frontend: CreateSession()
  → Backend: FrontendAPI.CreateSession()
      ├─ Read active project ID + workspace path
      ├─ Call SessionManager.CreateSession(projectID, workspacePath)
      │   ├─ No Project (__no_project__): creates per-session workspace
      │   │   under ~/.c0wrk/projects/__no_project__/<id>/workspace
      │   ├─ Creates orchestrator via factory
      │   └─ No Project: calls orchestrator.SetNoProjectMode() to
      │       disable code tools and add bash command blacklist
      ├─ Persist to SQLite (sessions table; best-effort when store wired)
      ├─ Emit the global sessions:changed push AFTER the persist attempt, so
      │   the debounced re-read sees the new row
      └─ Return SessionInfo {id, project_id, name, created_at, workspace_binding, …}
  → Frontend: sessionStore.addSession() + selectSession(id, projectId)
      (activates the new session AND persists it as saved_session_id;
      implicit creation on send/paste/attach/terminal-mode goes through
      the same call)
```

#### BuilderConfig provider under FrontendAPI's configMu

The `BuilderConfig` for every new session's orchestrator must be produced under
FrontendAPI's `configMu` once `NewFrontendAPI` wires the provider
(`Application.SetBuilderConfigProvider` → `builderConfigProvider`, consumed by
`Application.sessionBuilderConfig` in `backend/application.go`): the session
factory runs on Wails call goroutines concurrently with Settings saves that
mutate the shared live config's maps in place under `configMu`, so converting
the live config pointer unlocked is a fatal concurrent-map-access crash.
`Init` wires the provider inside its critical section before raising
`seedPublished` (admitting guardless RPC readers); before that wiring the
startup config is converted directly and cannot race a save.

### Project Switch Session Restoration

```
User switches project
  → Frontend hook: useProjectSwitchState(nextProjectId)
      ├─ Save source project UI state (best-effort):
      │   SaveProjectSwitchState({project_id, saved_session_id, open_tabs, active_file})
      ├─ SwitchProject(nextProjectId)
      ├─ Reset session store for destination project
      ├─ GetProjectSwitchState(nextProjectId)
      ├─ Restore open tabs + active file in fileViewerStore
      └─ Resolve active session deterministically (archived sessions are
          skipped at every step):
          1) saved_session_id when it belongs to destination project and is not archived
          2) latest non-archived destination session by activity timestamp
          3) create new session for empty destination project

Backend SwitchProject path
  → persistCurrentProjectSwitchState(previousProjectID) (normalize/validate persisted source state)
  → switchProjectActivate(destination)
      └─ Persist last_active_project_id in app_state (best-effort; restored
         after app restart via GetLastActiveProjectID)
  → applySavedProjectSwitchState(destinationProjectID)
      ├─ resolveSavedSessionForProject(projectID, savedSessionID) (rejects archived)
      ├─ fallback to resolveLatestSessionForProject(projectID) (skips archived)
      └─ fallback to createSessionForProject(projectID)
  → Persist resolved saved_session_id in project_ui_state
```

Both frontend restore entry points — `useProjectSwitchState` (project switch,
mode toggle, initial activation) and `useSessionLoader` (initial session load +
`sessions:loaded` push) — resolve the target through the single shared helper
`resolveRestoreSession(sessions, savedId)` in `frontend/src/lib/sessionRestore.ts`.
"Activity timestamp" above means **effective activity** (§ Session Activity
Semantics): the newest persisted session event, exposed to the frontend as
`SessionInfo.last_active_at`.

The saved pointer stays authoritative because it is persisted at selection
time, not only at switch time: every session-activating flow — an explicit
pick (SessionList / SessionSelector `onSelect`), New Session, fork, and
implicit creation on send/paste/attach/terminal-mode — goes through
`sessionStore.selectSession(id, projectId)`, which updates the in-memory
active session AND fires `SaveProjectActiveSession` (fire-and-forget — a
failed persist never breaks selection; the next selection or the switch-away
snapshot repairs the value). The persisted project is the session's owning
project passed by the caller, never the global `activeProjectId`: mid-switch
the global already points at the destination while the visible list still
shows the source project's sessions. Restore paths call `setActiveSessionId`
instead: they apply an already-persisted value and must not echo it back to
the backend. `useSessionLoader` reads the saved id once per activation
(together with `listSessions`, both best-effort) and restores only while no
session is active yet, so an explicit selection in flight is never
overridden; a `sessions:loaded` push that arrives before that read settles
waits for it, so the saved branch is never skipped in favor of the
latest-activity fallback. On the initial (startup) activation the backend open-tabs
snapshot is stale (it is only written when switching *away* from a project)
and is NOT applied — the file viewer rehydrates its own localStorage-persisted
tabs instead; the saved session id is unaffected by that staleness and IS
restored.

When only the session selection changes inside an already-active project (no
project switch), the frontend calls `SaveProjectActiveSession(projectID,
sessionID)` (via `sessionStore.selectSession`) — a targeted write that updates
ONLY `saved_session_id` and never clobbers viewer-owned
`open_tabs`/`active_file`. The project is validated first (the
`project_ui_state` row has an FK to `projects`); a session id that resolution
rejects (unknown or archived) normalizes to empty so the next project switch
falls back to a live session. A failure of the ownership lookup itself
returns an error and writes nothing — normalizing to empty after a transient
store failure would clobber a valid saved pointer.

### Session Execution Workspace Binding

Every session carries a persisted, immutable workspace binding
(`SessionInfo.workspace_binding`, ADR-080; see [session-worktrees.md](session-worktrees.md)):

- `local` — the project checkout; execution path follows the project's
  current registered root.
- `managed_worktree` — a managed git worktree at its durable persisted path
  (new default: `~/.c0wrk/projects/<project-id>/worktrees/<name>`;
  `git.worktrees_root` overrides the projects base only for fresh trees;
  legacy `<repo>/.worktrees/<name>` paths remain unchanged), with the branch
  pinned at selection; since
  ADR-082 several sessions may share one tree (the release refcount is keyed
  by the globally unique tree name, across project rows).
- `nil` — CHAT (No Project) sessions keep their per-session workspace under
  `~/.c0wrk/projects/__no_project__/`, unchanged.

Creation always runs through `SessionDraft` (`NewSessionDraft` +
`Manager.CreateSession`) — the draft is the manager's internal identity seam,
not a user-facing state: it reserves the identity so a managed tree can be
provisioned before any orchestrator, log file, or persisted row exists (today
only the managed fork mints its identity that way — `ForkSessionWithBinding`).
The eager "New Session" RPC (`FrontendAPI.CreateSession`) creates a plain
LOCAL session directly. The branch/workspace choice belongs to the FIRST SEND
(ADR-091): `SendMessage`'s `workspace` argument drives `bindSessionWorkspace`
— look up the requested branch's holder (a managed tree is ADOPTED — the
session binds to the existing tree, ADR-082; the main checkout is a deliberate
no-op success: the session already executes exactly there; an external linked
tree is a typed refusal) → provision a fresh tree via `worktrees.Owner` when
nobody holds the branch (new branch at a start point, or checkout of an
existing one) → persist the binding inside the fresh window → stop the
session's terminal → evict the in-memory session (staged attachments carried
across), so the send's own access lazily restores an orchestrator built for
the new workspace. The persisted binding is REQUIRED before the eviction: a
store failure compensates the freshly provisioned tree away, and a failed
eviction rolls the binding back (a refused rollback keeps the tree — it is
still named by the persisted binding; adopted trees are never touched, the
created branch is kept — no path ever deletes branches). Staged attachments
cross the switch as a snapshot taken under the eviction's critical section
and re-staged after the restore (`Manager.RestorePendingAttachments`); when
that re-staging fails the send is REJECTED with an actionable error and
`Manager.EmitStagedAttachmentsLost` reports every snapshot item as a per-file
failure, so the UI drops the stale chips and the user re-attaches. The binding
stays committed — the workspace switch itself succeeded, and a silent retry
would start the task without the files. The fresh window is
enforced atomically by the store (no transcript, no task rows), one bind at a
time per session, and an already-bound window accepts only the SAME choice
again. Lazy restore and
`WorkspacePathFor` resolve the execution path from the stored binding — never
from the ambient active-project state. A managed session forks only through
`ForkSessionWithBinding` with a new tree name and derived branch; local forks
keep the local binding. The Git panel's focus is a separate value
(`GitPanelTarget`): it may point at the checkout or a managed tree of the same
project, and can never retarget a session's execution workspace.

**Managed restore (lazy).** `getOrRestoreSession` runs the installed
`WorkspaceEnsurer` (backend `ensureManagedWorkspace` → `worktrees.Owner.Recreate`)
inside the restore single-flight, before the orchestrator is built: a healthy
tree on the pinned branch is a no-op; a missing tree (or stale metadata) is
recreated from the pinned branch and the user is warned via a `service` event
(`phase: "orchestration"`, rendered as a chat row and persisted) that
uncommitted changes that lived only in the missing tree could not be
recovered; a missing branch or a tree checked out on a different branch is an
explicit restore failure. A managed restore NEVER falls back to the project
checkout, and without an ensurer configured it fails closed.

**Managed deletion.** `DeleteSession`/`DeleteSessionWithOptions` release the
session's managed tree BEFORE any session state is removed, in this order: join
the running task (`CancelTask` cancels and waits, so the task's final writes
are visible to the dirty recheck), stop the session terminal (its shell's
cwd lives inside the tree), then run the [count remaining owners → own-row
removal → release] protocol (`CountManagedWorktreeSessions`; while another
LIVE row still binds the tree — an archived row holds no claim, ADR-169 D2 —
the release is skipped and the deleting session's own row is removed inside
the same critical section, so a concurrent co-owner deletion observes it
gone and performs the release — two simultaneous deletions of the last two
owners can never both skip; the
[count → release] protocol shares the critical section with the adoption
commit, so a binding committed concurrently is either counted or rolled back
— ADR-082), then release
through `worktrees.Owner` — the
primitives recheck dirty/lock state at removal time, never from a stale
snapshot. A dirty tree without `confirm_uncommitted_loss`, or a locked tree
without `unlock_locked_tree`, fails with `*SessionDeleteBlockedError` and the
session stays fully intact and retryable — the retry is the user's explicit
confirmation: the frontend parks the blocked set and `SessionDeleteBlockedDialog`
(both session-list surfaces) shows the verbatim reason and offers both
consents as checkboxes, pre-ticking the option the refusal named; confirming
retries the parked set through `DeleteSessionWithOptions` with exactly the
ticked flags (a renewed refusal refreshes the park; cancel deletes nothing).
A tree that is no longer linked is
already gone (nothing to do); a tree classified non-managed (foreign) is
never removed. The branch is never deleted. Deletion never resurrects:
`Manager.DeleteSession` operates only on in-memory sessions (`HasSession`
gates the RPC path; store-only sessions go through the store fallback), so a
restore can never re-provision a tree the pre-flight just released.
Archiving runs the same pre-flight and releases the tree too — see
[Session Archival](#session-archival) and
[session-worktrees.md](session-worktrees.md) (§ Release).

### Session Activity Semantics

Session ordering and "latest session" resolution are based on **effective
activity**, computed at query time in `backend/session/persistence.go`
(`sessionEffectiveActivitySQL`):

```
effective_activity =
    MAX(last session_messages.created_at, last terminal_commands.created_at)
    → fallback: sessions.last_active_at (stored column)
    → fallback: sessions.created_at
```

- Effective activity is the timestamp of the session's most recent **persisted
  event** — a chat message or a terminal command — not merely the last
  SendMessage/selection time. A terminal-only session therefore ranks by its
  real usage.
- `ListSessions` and `ListSessionsByProject` expose the computed value as
  `SessionInfo.last_active_at`; the stored `last_active_at` column and its
  `UpdateSessionActivity` write path (explicit session selection) are
  unchanged. Both event subqueries are index-backed by composite
  `(session_id, created_at)` indexes (`idx_session_messages_session_created`,
  `idx_terminal_commands_session_created`), so each MAX probe is an
  index-only lookup instead of a per-session row scan.
- All timestamp writers store UTC (Z-suffixed) RFC3339, so the lexicographic
  string comparison used by the effective-activity expression and the list
  ORDER BY matches chronological order.
- List ordering is deterministic: `pinned DESC, effective_activity DESC,
  created_at DESC, id ASC`.
- The list RPCs do NOT filter archived sessions — the sidebar renders them in
  the collapsible "Archived" group and needs the rows for unarchive. Every
  auto-selection consumer (backend `resolveLatestSessionForProject`, frontend
  `pickLatestRestorableSession`) must skip archived rows itself.
- The frontend mirrors the same comparison wherever it picks a session:
  `sessionStore.sortByActivity` and `sessionRestore.getSessionActivityMs` both
  order by `last_active_at || created_at`.

### Startup Context Restoration

```
App start (after backend:ready)
  → Frontend hook: useProjectLoader
      ├─ listProjects()
      ├─ activeProjectId already set → skip (a project switch already ran)
      ├─ GetLastActiveProjectID() (best-effort; RPC failure → '')
      ├─ activeProjectId set while the RPC was in flight → abort (a manual
      │   project switch is never overridden by the startup restore)
      ├─ pickStartupRestoreTarget(projects, lastActiveId):
      │   ├─ id found in the project list → that project
      │   │   (including __no_project__ → CHAT mode)
      │   └─ empty id / project deleted while closed → null
      ├─ fallback: pickMostRecentRealProject (CODE-first; never No Project)
      └─ no real projects → Create Project dialog
  → switchProjectWithState(target.id) — continues as a normal project switch
     (§ Project Switch Session Restoration; initial activation: tabs from the
     file viewer's localStorage, saved session id restored)
```

A restart reopens exactly the context that was active at exit — a real project
(CODE) or No Project (CHAT) — because `SwitchProject` persists whatever it
activates, including the pseudo-project. The restore is best-effort and never
blocks startup: a failed RPC, an empty value, or a deleted project degrades to
the previous CODE-first default, and No Project is auto-selected on startup
ONLY through this persisted restore — never by the fallback.

### Message Handling

```
User sends message
  → Frontend: SendMessage(sessionId, text, activeSkills, activeAgents,
      activeMCPServers, modelOverride, reasoningEffort, goal, goalBudget, e2s,
      reviewMode, clientSendID, workspace)
      (clientSendID = the sender's optimistic-card id, echoed on
       message_received so the sender dedups by identity — internal sends pass
       ""; workspace = the ADR-091 first-send workspace choice, nil = no-op —
       see § Session Execution Workspace Binding)
  → Backend: FrontendAPI.SendMessage()
      ├─ Live-send gate: validate pause window / goal / E2S / skill-agent-MCP refs
      │   BEFORE persisting (a rejected send never reaches the store)
      ├─ E2S checks (before any side effect): e2s+goal rejected as mutually
      │   exclusive (incl. a leading /goal or /goal:N command); e2s rejected fail-closed
      │   while experimental.enabled is false
      ├─ Preprocess text for orchestrator:
      │   ├─ Strip resolved /skill, /agent and /server references (plain or qualified), catalog-gated and fail-closed
      │   └─ Convert @file references to fileref:// URIs (path-dialect rules
      │      in File Reference Path Semantics below; relative paths resolve
      │      against the session workspace)
      ├─ Get or create Orchestrator for session (via factory)
      ├─ Create emitter (EventEmitter over the combined emitFunc: UI + EventPersister)
      ├─ Enrich task context:
      │   ├─ WithWorkspacePath (project workspace)
      │   ├─ WithTempDir (session-specific temp directory)
      │   └─ WithCoherence (FileCoherenceTracker for cross-session conflict detection)
      ├─ Determine opts: {TaskID, UserSkills, UserAgents, UserMCPServers,
      │   ModelOverride, ReasoningEffort, SessionPlansDir, PendingAttachments,
      │   PendingImages, Goal, GoalBudgetOverride, E2S, ReviewMode}
      │   ├─ First message: TaskID=""
      │   └─ Continuation: TaskID=lastCompletedTaskID
      ├─ Call orchestrator.HandleMessage(ctx, preprocessedText, sessionId, opts)
      │   (executes asynchronously, events stream to frontend;
      │    prepareRequestContext — and Resume — attach the markitdown vision
      │    resolver to the task context, inherited by subagent delegations,
      │    so document conversions inside the task caption embedded images
      │    with the model active at conversion time)
      ├─ After dispatch: persist original text to DB (preserves /skill and
      │   @file refs) with the authoritative classification — is_nudge: true
      │   for live interjections and nudge-resumes, absent for fresh tasks
      ├─ On activation (single point in SendMessage, before the task
      │   goroutine launches; covers the fresh, goal, E2S, and
      │   continue-interrupted dispatches): emit task_started — the desktop
      │   layer mirrors it into the global sessions:changed push (see the
      │   task-lifecycle invariant below). The resume path announces itself
      │   via task_resumed + session_resumed instead
      ├─ On success: persist result, emit task_complete
      └─ On failure: emit task_failed_resumable or error
```

> **Per-continuation parameters.** `goal`, `modelOverride`, `reasoningEffort`,
> and `pendingAttachments` are **per-message** inputs: they are taken from the
> *current* send, not persisted from the prior task. A continuation message can
> therefore flip goal mode on (`/goal`/`/goal:N` prefix or the goal toggle), switch the
> model or reasoning effort, and stage a fresh set of attachments — all are
> applied to the continuation pass and override whatever the prior task used.
> `TaskID`, `UserSkills`, `SessionPlansDir`, `goalBudget`, and `reviewMode`
> behave the same way (per-message). Only the restored blackboard state (facts,
> plan/trajectory, conversation history, routing decision) and durable MCP server
> selections are *inherited* from the prior task; the per-message parameters
> above are applied on top of them. `UserMCPServers` carries additions from the
> current send: accepted additions are unioned monotonically into task-owned
> durable intent before execution, never replacing earlier selections. A fresh
> task has its own empty initial set; permission is derived anew from current
> modes at each entry (see [Task-scoped MCP authorization](#task-scoped-mcp-authorization)).

> If the session has an **unfinished (interrupted) task** *and the message
> requests neither goal nor E2S mode*, the execution goroutine takes the
> `tryContinueInterruptedTask` branch *before* `HandleMessage` and resumes the
> prior ReAct cycle instead of routing a new task. A goal request (`/goal` or
> `/goal:N` prefix, or the goal toggle) or an E2S request supersedes this
> branch — the interrupted task is abandoned
> (`abandonUnfinishedTaskForGoal` / `abandonUnfinishedTaskForE2S`) and the
> requested mode's loop runs instead (see [Continuing an interrupted task with a new message](#continuing-an-interrupted-task-with-a-new-message)).

### File Reference (`fileref://`) Path Semantics

The `@file` → `fileref://` conversion (`resolveFileRefPath` behind
`PreprocessMessageText` in `core/message_preprocess.go`) recognizes
absolute paths lexically and GOOS-independently via `core.IsAbsolutePath`
(`core/pathabs.go`): POSIX leading `/`, Windows drive-rooted
`^[A-Za-z]:[\\/]` (the required separator keeps drive-relative `C:x`
relative), and Windows UNC `^[\\/]{2}`. There is no OS-conditional
branching — a transcript is cross-platform data, and the URI is a logical
identifier, not an OS path.

| Input class                     | Emitted URI path                                                                                     |
| ------------------------------- | ---------------------------------------------------------------------------------------------------- |
| POSIX-absolute (`/a/b`)         | verbatim — never joined                                                                              |
| `~`-prefixed                    | verbatim (home expansion unchanged)                                                                  |
| Windows drive (`C:\Doc\f.md`)   | `C:/Doc/f.md` — canonicalized, never joined to the workspace, independent of `workspacePath` (chat mode included) |
| Windows UNC (`\\server\share\f.md`) | `//server/share/f.md` (the full URI literal carries four slashes: `fileref:////server/share/f.md`) |
| Relative (`src/a.ts`)           | joined with the session workspace when one exists; verbatim otherwise                                |

Rules:

- **The session workspace follows the session's binding.** The workspace a
  relative input joins is the session's OWN execution workspace: a
  `managed_worktree` session joins against its tree, a `local` session
  against the project checkout (the ADR-080/ADR-091 bindings) — the
  checkout is only the fallback for unbound sessions. The frontend
  click-resolution root (`resolveChatWorkspaceRoot()`) applies the same
  session-first rule to markdown links and tool-card paths (see
  [ADR-095](../decisions/095-chat-file-reference-path-semantics.md),
  Decision 6).
- **Canonical form is forward-slash.** Drive/UNC inputs pass through
  `core.NormalizeAbsPath`: backslashes become `/`, dot segments are
  removed, and `..` is clamped at the anchored root (filesystem root /
  drive root / UNC server-share pair) — never a plain `path.Clean`, which
  would pop across the anchor and collapse the UNC `//` marker. The
  frontend mirrors the same semantics (`isAbsolutePath` / `normalizePath`
  in `frontend/src/lib/localFileLink.ts`).
- **Line anchors survive canonicalization**: `@C:\Docs\f.md#L20-L36` →
  `fileref://C:/Docs/f.md#L20-L36`.
- **No database migration.** The rules are additive: POSIX-absolute, `~`,
  and relative inputs follow byte-for-byte historical paths, so persisted
  rows resolve as they always did; only Windows-dialect inputs change
  behavior.
- **Drive-relative paths are out of scope**: `C:x\f.md` stays relative
  (joins the workspace when one exists) — an accepted, documented
  limitation.

Quoted paths with spaces (`@'C:\My Docs\f.md'#L5`) follow the same rules
after quote stripping. See
[ADR-095](../decisions/095-chat-file-reference-path-semantics.md) for the
full decision record, and
[rendering.md](frontend/rendering.md) § Markdown Element Handling for how
the frontend consumes these URIs.

### File Attachments

The user attaches files which are made available to the agent. There are two attachment **kinds**, routed by file extension and kept on separate staging lists:

- **Documents** (pdf, docx, pptx, xlsx, odt, html, htm, md, txt, …) — converted to markdown via `core/markitdown`, staged on `session.pendingAttachments`, and flushed into the blackboard as read-only context (the `read_attachment` tool reads their content).
- **Images** (png, jpg, jpeg, gif, webp) — decoded (stdlib png/jpeg/gif + `golang.org/x/image/webp`), optionally downscaled to a 1568px long edge and re-encoded as JPEG (quality 90) when they exceed 5 MB or 8000×8000px, and staged on `session.pendingImageAttachments`. They are passed to the LLM as image content blocks, **not** through the blackboard (the blackboard is markdown/text-only). A 64px JPEG thumbnail (quality 70, data URI) is generated for UI chips.

Both kinds have the same two-phase lifecycle (pending → committed); see [memory/blackboard.md](memory/blackboard.md) for the document/blackboard side.

```
User clicks Attach (Paperclip) in the chat input toolbar
  → Frontend: pickAttachmentFiles() → native multi-select picker (App.PickAttachmentFiles,
      Wails context, two filters: "Supported documents" + "Images" png/jpg/jpeg/gif/webp)
  → Frontend vision gating (useAttachmentsInput): resolve the effective model's
      capability (ModelInfo.vision). When the model lacks vision, image files are
      filtered out before staging and an error banner is shown (the session's slice of attachmentsStore.imageErrorBySession);
      documents stage normally regardless of model capability.
  → Frontend: attachFiles(sessionId, paths) → RPC AttachFiles
  → Backend: Manager.AttachFiles(sessionID, paths) (manager_attachment.go)
      ├─ getOrRestoreSession (lazy restore)
      ├─ per file (routed by extension):
      │   ├─ IMAGE (png/jpg/jpeg/gif/webp):
      │   │     ├─ processImage: decode → optional resize/re-encode → base64 + thumbnail data URI
      │   │     ├─ write processed copy to config.SessionImagesDir(...)/<uuid>.<ext> (on-disk source of truth)
      │   │     └─ append ImageAttachment to session.pendingImageAttachments (guarded by mu)
      │   │         emit attachments:changed (incremental — chips appear one-by-one)
      │   └─ DOCUMENT:
      │       ├─ markitdown.IsSupported? no → record AttachmentFailure, skip
      │       ├─ converterOrInit() — lazily create core/markitdown.Converter
      │       │     (2min/file timeout; a single ≥5min budget covers the vision attempt
      │       │      AND its plain fallback; managed venv python path
      │       │      enables vision-assisted conversion)
      │       ├─ resolveSessionVision(session) — PER DOCUMENT: vision params for the
      │       │     model active on the session's router RIGHT NOW, or nil
      │       │     (non-vision model / unsupported endpoint / no orchestrator)
      │       ├─ os.Stat; converter.ConvertWithVision(ctx, path, vision) → markdown
      │       │     (nil/incomplete vision or driver failure degrades to plain CLI)
      │       └─ append conductor.Attachment to session.pendingAttachments (guarded by mu)
      │           emit attachments:changed (incremental — chips appear one-by-one)
      └─ if any failures: emit attachments:changed {failed: [...]} (UI toasts names)

User removes a chip:
  → Frontend: removeAttachment(sessionId, id) → RPC RemoveAttachment
  → Backend: Manager.RemovePendingAttachment — removes from pending (document or image) only
      (committed attachments untouched). Removing a pending image also deletes its on-disk copy.

SendMessage flushes pending attachments:
  → Manager.SendMessage snapshots session.pendingAttachments + session.pendingImageAttachments,
      clears both (flushed exactly once)
  → emits attachments:changed {attachments: []} so chips clear
  → passes PendingAttachments via HandleOptions → Orchestrator.setupBlackboard flushes the documents
      into the blackboard (bb.AddAttachment) in both fresh and restored paths
  → passes PendingImages via HandleOptions (as []llm.ContentBlock image blocks) → injected into the
      context window as image content (NOT the blackboard)
```

`AttachFiles` returns a non-nil `error` only for system-level failures (session not found). File-level failures (unsupported format, conversion/decode error, inaccessible file) are reported via the `attachments:changed` event payload's `failed` field — not as an error — so a partial success never discards the successfully attached files or triggers a generic error toast. Converted markdown content never reaches the UI: `AttachmentInfo` is metadata-only (image entries additionally carry `is_image: true` and a `thumbnail` data URI); the agent reads document content via the `read_attachment` tool, and image content reaches the LLM only as a content block.

Image attachments survive a backend restart. Before `SendMessage` snapshots and clears the pending image list, the frontend API persists a compact metadata blob into `ChatMessage.Metadata` (`Manager.PendingMessageMetadata` → `UserMessageMetadata`: the goal signal, one `StoredImageMetadata` record per image — thumbnail data URI + on-disk path + media type, never the full base64 — and document summaries; an image-only message keeps the legacy `{"images": [...]}` shape). On lazy session restore the image files are read from disk and re-encoded into `ContentBlock`s, matching what the live session saw.

#### Vision-assisted Document Conversion — Data Egress

When vision assistance is active (managed venv installed + the currently active model is vision-capable + provider credentials present), document conversion does not just produce local markdown: images **embedded in the document** are base64-encoded and sent to the active LLM provider's endpoint for captioning. Coverage per format (markitdown 0.1.9 captions only pptx internally, so the driver adds two post-processing passes):

- **pptx** — pictures captioned by markitdown's own `llm_caption` integration.
- **pdf** — markitdown's PDF converter is pure pdfminer text extraction and drops images entirely; the driver walks page XObjects itself (pdfminer + Pillow, both venv-resident; DCTDecode/JPXDecode pass-through, FlateDecode raw-sample reconstruction for DeviceGray/RGB/CMYK and ICCBased at 8bpc) and appends an `## Embedded images` section with one caption per unique image (content-hash deduplication).
- **docx / html / epub** — the conversion runs with `keep_data_uris=True` so embedded images survive as markdown data-URI images; the driver replaces each base64 blob in place with `![caption](embedded-image-N)`, so the captioned description reaches the context AND the raw base64 payload never does (without vision, markitdown truncates data URIs to inert stubs).

Two things to note about this egress:

- It applies to **both** conversion paths: user-staged attachments (`AttachFiles`) and the agent-driven `read_file` document wrapper. In the `read_file` case the user attached nothing — an agent merely reading a sensitive PDF implicitly sends that document's embedded images to the provider.
- With a **cloud** provider this is third-party egress of image content the user may not think of as "uploaded"; with a **local** model (LM Studio etc.) the captioning traffic stays on the machine. The connection honors the configured proxy. There is deliberately **no separate config toggle**: gating follows the active model's vision capability, exactly like explicit image attachments (which the user does choose). Disabling vision assistance wholesale is possible by pointing the session at a non-vision model.

Cost and abuse bounds, shared across markitdown's internal captioning and both driver passes: there is deliberately **no per-document caption cap** — every unique image is described (content-hash deduplication means identical images cost one caption), images smaller than 32px in either dimension are ignored as decorations, and every image is normalized (RGB JPEG, longest side ≤ 2048px) before upload. The remaining outer bound is the elevated per-file vision deadline shared with the plain-CLI fallback: a document whose captioning outlives that deadline degrades to plain conversion rather than hanging forever.

Failure containment: captioning failures are swallowed per image (markitdown internally, and by the driver's per-image guards — diagnostics go to stderr and the Go-side debug log), each driver pass is individually exception-guarded (a pass failure leaves the base markdown intact), a wholesale driver failure degrades to plain CLI conversion, and the vision attempt plus its fallback share one elevated per-file deadline — a hung vision endpoint can never make conversion worse (or slower) than the plain path bounded by a single budget.

#### Clipboard and Native File Drop

Clipboard paste is resolved by `PasteFromClipboard(sessionID, supportsVision)` in strict precedence order: image, copied file URLs, then plain text. A failed platform probe is logged and treated as absent so the next representation can be tried. An image present at the highest-priority representation returns an image result (or the explicit non-vision error) rather than falling through to lower-priority file/text representations. Copied files route through the same `AttachFiles` processing as the picker; plain text is returned to the editor without creating an attachment.

Native file drop is the sole path-delivery mechanism for drag-and-drop. Wails emits the global `files:dropped {paths, x, y}` event while webview-native file navigation is disabled. In chat input mode, `useFileDrop` validates the event and sends its paths through `useStageAttachments`, the same staging/vision-filtering pipeline used by the picker. Document files stage regardless of model capability; image paths are rejected before backend staging when the effective model lacks vision. HTML5 drag events only drive the overlay and call `preventDefault`; their `dataTransfer` is never trusted as the filesystem-path source.

### Agent-Read Images

The session images directory (`config.SessionImagesDir` → `<session-dir>/images`) serves two producers. User attachments (above) write their processed image there via `AttachFiles`; the agent's `read_file` image branch (ADR-138, [Image Read](tool-system/builtins.md#image-read-read_file-wrapper)) writes its normalized JPEG there too. Unlike user attachments, agent reads have no staging phase and no thumbnail: the tool writes the normalized bytes directly and returns the store path in the result caption, with the image block passed to the LLM on the `Images` channel of the tool result.

Wiring contract: the backend computes the store path per session and injects it into every task context (`core/tools.WithImagesDir`, on both the fresh-send and resume paths in `backend/session/manager_execution.go`, mirroring the session temp dir injection) — core never imports backend/config, so the path travels through the tool context. The context carrier flows through subagent delegations like every other task-context value, so delegated reads store into the same session store. The directory itself is created on demand by the tool (`safeio.MkdirAllRealWithin` with the agent dir as the containment boundary — the attachment path's contract: only real directories are created and a pre-existing link resolving outside the boundary is refused — and atomic writes); nothing is created eagerly at session start.

Vision gating follows the active model per call through the same resolver that drives vision-assisted document conversion (see [Vision-assisted Document Conversion — Data Egress](#vision-assisted-document-conversion--data-egress)); the same egress implication applies — reading an image with a vision-capable model sends that image's normalized bytes to the active LLM provider's endpoint — and there is no separate config toggle: a non-vision model simply refuses image reads with an actionable error.

**Persistence: externalized at the boundary.** Step image blocks (`agent.Step.Images`) carry inline base64 only in memory — base64 NEVER reaches SQLite. When the task adapter marshals steps for the store (`backend/session/task_adapter.go` → `task_adapter_images.go`), each inline image block's bytes are written to the owning session's images dir as `tool-<uuid>.<ext>` (next to attachment images; the UUID is content-derived — `uuid.NewSHA1` over the bytes — so re-persisting the same step or trajectory overwrites its file instead of accumulating orphans) and the stored JSON carries the reference only: path (a basename inside the session images dir), media type, decoded dimensions, byte size. A failed write fails the persist (the blackboard's `persistSafe` logs it) rather than letting base64 slip into the row or silently dropping the image. On restore (`LoadTaskState` / `LoadTrajectory`) the adapter re-encodes the blocks from disk; legacy rows written before externalization (inline `image_b64`, no path) load unchanged, and a missing or unreadable file — a WIRED adapter whose file is gone — or a file whose byte count contradicts the persisted reference (a truncated store file would otherwise silently re-encode into a corrupt image block riding into the LLM context) degrades to a `[image unavailable — image file missing: <name>]` / `[image unavailable — stored image file is corrupt: <name>]` placeholder appended to the step's observation; restore never fails because one image went bad. Externalization engages only on adapters wired with the session's images dir (`SetImagesDir` at both session-build sites in `backend/session/manager.go`, plus the resume-plane adapters in `ResumeTask` / `tryContinueInterruptedTask`, whose restored trajectory, task state and blackboard both READ and WRITE steps); the wired adapters also carry the containment root (`SetImagesDirRoot` with the agent dir) that bounds the store's creation, so a planted link resolving outside `~/.c0wrk` fails the persist instead of diverting tool images out of the operator tree. Unwired adapters keep the legacy inline marshal byte-for-byte, and on restore they skip externalized refs at Debug — a lookup-only adapter (status polls, blackboard-state reads) has no dir to resolve the basename against, so the file is not known to be missing and neither a placeholder nor a warning is fabricated.

**Live thumbnails.** The `tool_result` event carries an optional `images` payload — one entry per returned image block with media type, decoded width/height and a 64px JPEG data-URI thumbnail (the same shape as the persisted user-attachment metadata; never the full image bytes). The emitter implements fl1nt's optional `ToolResultImagesEvents` seam, which supersedes the kind-only seam when implemented (exactly one of Images → Kind → base per result), so the typed error class rides the same event (see `specs/contracts/event-catalog.md`, `tool_result`). Thumbnails are generated behind the same pre-decode bound as `image_processor.go`: the header-only `DecodeConfig` dimensions gate the full `image.Decode` at `maxDecodedPixels` (8000×8000), because tool-result image blocks — MCP-provided ones included — are untrusted and a crafted header declaring huge dimensions would otherwise allocate the full pixel buffer inside the emitter. A beyond-cap block keeps its declared dimensions and degrades to an empty thumbnail, exactly like an undecodable block; one bad block never drops the payload.

### Plan Review

Plan review is **not** a pipeline stage — under ADR-012 (Conductor pipeline) it is a tool call (`declare_plan`, `core/tools/declare_plan.go`) invoked by the Conductor at a point of its own choosing. The tool has two modes:

- `mode: "present"` (default) — the plan is published to the plan panel/blackboard and execution continues immediately.
- `mode: "await_approval"` — the tool **blocks** until the user approves, requests changes, or abandons. The Conductor decides when (and whether) to gate on approval; it is not driven by a `HandleOptions` flag.

```
Conductor calls declare_plan(tasks, mode="await_approval")
  → core/tools/declare_plan.go Execute()
      ├─ Publish the plan via the context's PlanPublisher
      ├─ mode != await_approval? → return immediately (present)
      └─ ApprovalFunc(ctx, planPath, planMarkdown)  (cfg.PlanApprovalFunc, wired in desktop/startup.go)
          ├─ Register a pending plan-approval entry (request_id → response channel)
          ├─ Emit plan_review_ready {request_id, plan_path, plan_content}
          │   (session-scoped event; persisted via EmitSessionEvent so it reappears on reload)
          └─ BLOCK on the channel until the user responds

User responds (frontend emits plan_approval_response):
  → desktop/event_handlers.go handlePlanApprovalResponse
      ├─ decision: "approve"     → tool returns; Conductor continues to implementation
      ├─ decision: "request_changes" → tool returns the feedback; Conductor revises
      │   the plan and calls declare_plan again (loop until approve/abandon)
      └─ decision: "abandon"     → tool returns; Conductor abandons the plan
```

There is **no dedicated plan-review RPC** (no `ApprovePlan`/`RejectPlan`): the decision flows back through the `plan_approval_response` event (`backend/events.go` `EventPlanApprovalResponse`) into the pending-approval resolver on the desktop `App`. Plan files are written to the session-scoped plans dir (`~/.c0wrk/projects/<pid>/<sid>/plans/`); previous plan files are not deleted on a revise/abandon — they remain as history.

**The reviewer's surface.** The pending `plan_review` card offers Approve, Request Changes, Abandon, and **Open in viewer**. The viewer opens the rendered Markdown. Selecting text reveals **Comment** by the selection. The draft captures the quote, and saving displays the comment with the corresponding step or introduction. A selection spanning steps anchors to its first step. The step key is the explicit id when available and `step-N` otherwise. A comment outside a step uses the plan-level anchor. Commenting leaves the file untouched. Saved comments can be edited or deleted in the viewer and in the Request Changes form. The form lists the comments in submission order. While a saved comment is being edited in either surface for that plan, the form blocks sending by button and Enter. Saving, cancelling, or closing the editor releases the shared edit lock.

The ephemeral `planNotesStore` ([stores.md](frontend/stores.md)) keeps a separate entry for each plan path. Switching to another plan and adding comments there preserves the original plan's comments. A card reads only the entry for its `plan_path`. A successful local response emit or a `hitl_resolved` broadcast clears the resolved entry. The response uses `emitChecked`, so an unavailable local transport leaves the review open with its comments for retry. The form's own text lives in `planFeedbackDraftStore`, keyed by `request_id`: switching chats keeps the open form and its text, and Cancel or the same resolution paths clear it.

**The assembled feedback.** `assemblePlanFeedback` (`frontend/src/lib/planFeedback.ts`) builds the `feedback` payload of `plan_approval_response`. With no notes it is the textarea text verbatim (the historical free-form form). With at least one note it is a structured document:

```
Plan review feedback: 2 notes + general remark

General remark:
<the textarea text, verbatim>

Notes:
- step-1 / whole_step — quote: «selected snippet»
  the note text
- step-2 / whole_step — quote: «another snippet»
  the note text
```

The first line counts the notes and states whether a General remark block follows; the remark block embeds the textarea text verbatim and is omitted when it is blank (whitespace-only counts as blank). Plan-level quotes carry the label `Plan`. Step note entries are ordered by the plan's step order, then whole_step → What → Where → How → Acceptance Criteria, then insertion order. Quotes are single-line (whitespace runs collapse to one space) and soft-capped at 300 characters plus an ellipsis; a blank quote renders as `no quote`. The note text rides verbatim, indented two spaces, so multi-line notes stay inside their list entry. Send (button or Enter) activates when the general text is non-empty or at least one note exists; a successful emit — and approve / abandon — clears the notes, while a failed emit keeps them for a retry.

### Task Resumption

Resume reconstructs the full prior ReAct trajectory from the task store and
re-enters the Conductor at that checkpoint. **A plan and a routing decision are
no longer required** — a persisted routing decision is reused if available
(the task is never re-routed), and when none was persisted the Conductor runs
in the default `general` domain. A plan-less task is handled by the Conductor's
standalone checklist.

```
User clicks "Resume" (after task_failed_resumable)
  → Frontend: ResumeTask(sessionId, modelOverride, reasoningEffort)
  → Backend: FrontendAPI.ResumeTask(id, modelOverride, reasoningEffort)
      ├─ Model Profiles goal gate (`goalResumeBlockedByModelProfiles`): refuse
      │   when the essential-tools narrowing is active AND the unfinished task
      │   carries a NON-terminal goal state — the exact condition
      │   Orchestrator.Resume uses to pick the goal loop. A task-store read
      │   failure fails OPEN here (the manager re-checks under the session
      │   lock and `resumeGoalLoop` is the ultimate authority).
      │   `ResumeSession` carries the same gate
      ├─ Resolve unfinished task via TaskStoreAdapter.GetUnfinishedTaskID
      ├─ Restore Blackboard from SQLite (RestoreBlackboard: facts + step results)
      ├─ Load persisted trajectory via LoadTrajectory(taskID) → resumeSteps
      ├─ Load persisted goal state via LoadGoalState(taskID) → goalState (nil for non-goal tasks)
      ├─ Plain-task resumes only (goalState nil after terminal-goal
      │   normalization): append the work-state summary as its own nudge-only
      │   step to resumeSteps (see "Work-state summary" below); a NON-terminal
      │   goal keeps resumeSteps verbatim
      ├─ Resolve routing decision (OPTIONAL — may be nil; defaults to "general")
      ├─ Emit task_resumed (resolves the resumable banner; sets UI active)
      └─ Call orchestrator.Resume(ctx, bb, routing, plansDir, resumeSteps,
          goalState, nudge)
          ├─ prepareTaskMCP: load durable server names, snapshot current modes once,
          │   and overwrite mention/gate context (empty values included);
          │   any load/write failure stops here with ErrMCPAuthorizationState
          ├─ attachCapabilitySnapshots, then enrichAgentContext: the auto-mode
          │   subagent roster plus the task's persisted requested subagents
          │   (LoadAgentMentions, re-filtered by mentionedAgentsForTask against
          │   the fresh snapshot) — the resumed Conductor sees the same
          │   "## Available Subagents" / "## Requested Subagents" sections as the
          │   original run; a load failure is logged and resumes without them
          ├─ resumePausedWork → resumeUnits: settle plan/delegate auto-resume wave
          │   using that prepared gate (before any main-loop branch or LLM turn)
          │   (the wave relaunches units directly through the launcher, so it
          │   carries runConductor's launcher context itself: the BB-backed
          │   stores, the agent resolver and the model-override validator — a
          │   resumed `agent:` unit resolves its Subagent Profile)
          ├─ IF a resumable E2S checkpoint exists:
          │   └─ resumeE2SLoop — consume prepared names outside model-controlled Σ
          ├─ IF goalState != nil && !goalState.Status.IsTerminal():
          │   └─ resumeGoalLoop — re-activates a paused goal to `active`, seeds
          │       resumeSteps into the first resumed turn, and continues the
          │       multi-turn goal loop (turn counter continues from goalState.TurnCount).
          │       See [goal-mode.md § Resume Continuity](goal-mode.md#resume-continuity).
          ├─ Seeds resumeSteps into the ContextManager (StepSeedable.SeedSteps)
          │   so they render as assistant+tool messages in BuildPrompt
          ├─ Seeds resumeSteps into the Executor (WithResumeSteps) so the step
          │   counter continues from len(resumeSteps)+1, the step budget counts
          │   only NEW steps (effectiveMaxSteps = maxSteps + len(resumeSteps) —
          │   the seeded trajectory is prior work, so a resume whose trajectory
          │   reached the budget still gets a full budget of new iterations
          │   and the step-limit HITL), and the full trajectory syncs to the
          │   TrajectoryStore (persisted on every Sync)
          └─ Conductor continues toward completion (no plan required)
```

**Error semantics.** `conductor.ErrExecutionIncomplete` carrying a non-nil
`ExecutionResult` returns a valid `*HandleResult` alongside the error (partial
success — e.g. a step limit): callers `errors.Is`-check and still consume the
result's partial output, plan state and blackboard. Any other error is a complete
failure: the task is marked failed and a nil result is returned. A cooperative
pause (`agent.ErrPaused`) is a clean checkpoint: the task persists as paused
(resumable), `session_paused` is emitted, and `Resume` returns a nil error with
`Status` = `ExecutionStatusPaused`.

#### Task trajectory persistence

`RunConductor` (`core/conductor.go`) wraps the in-memory `trajectoryHolder` in `compositeTrajectoryStore`: the holder serves the reflect tool synchronously, and every `Sync` additionally persists a full-snapshot upsert of the trajectory to the task DB — best-effort and non-blocking (at most one write outstanding; a `Sync` landing while a write is in flight is dropped, the next completed `Sync` carries a fresher snapshot; a final synchronous `Flush` after the ReAct loop stops persists the last state even when the final `Sync` was dropped). A **paused** run's result carries the executor's pending tail — appended after the executor's last loop-top `Sync` (ADR-160 §2) — so before that flush `RunConductor` syncs the paused result's steps into the holder (only when the result is longer than the holder; the holder stays length-monotonic): the persisted checkpoint a production `Resume` reloads ends with the pending step, never one step before the model's interrupted decision.

The holder's sync guard is **length-monotonic**: any sync shorter than what is already held is ignored. Subagent executors get their own holders (`subagentCtx` detaches the parent's — see [delegation.md](orchestration/delegation.md#subagent-context-narrowing)), so under normal wiring only the parent conductor syncs here; the guard is defense in depth against a mis-wired foreign executor (a resumed seed narrower than the held trajectory) erasing the task checkpoint — guarding empty syncs alone would not suffice, since a first non-empty single-step foreign sync would still shrink it.

On a resumed run (`deps.resumeSteps` non-empty), `RunConductor` **seeds the holder** with a defensive copy of the resumed steps before the loop starts. A resumed run is a continuation of the SAME trajectory, not a fresh one: a run whose loop never executes (or fails before its first `Sync` — e.g. the Conductor's `StepSeedable` fail-fast) would otherwise flush an EMPTY trajectory over the persisted checkpoint, destroying the only copy of the prior work and turning every later resume into a fresh start. The seed composes with the monotonic guard: the holder never holds fewer steps than the checkpoint the run resumed from, so the `Sync` writes and the final `Flush` leave at least the checkpoint persisted.

The composite store adds a second, independent **never-shrink persistence guard**: it captures the seeded length at construction and refuses (logs, swallows) any DB write whose snapshot is shorter than that floor. This is defense in depth at the persistence boundary — unreachable through the public API while the holder is seeded and monotonic, it stands between the run and the data loss if a future refactor breaks either. A **fresh run** (nil `resumeSteps`, empty holder) legitimately REPLACES the persisted trajectory with its own: that is the continuation semantics for a task whose new run owns the checkpoint from now on (the old run's outcome lives in the conversation history, not the trajectory), so the floor binds only seeded runs.

The per-Sync defensive copy is a shallow copy, safe for the async writer because the executor appends steps but never mutates an already-published step in place (the engine executor's trajectory lock); the shared slice/byte backing arrays are never written after publication. If that executor invariant ever changes, the snapshot must deep-copy the backing arrays.

#### Work-state summary

Both plain-task resume entry points (`ResumeTask`, and the message-driven
`tryContinueInterruptedTask`) inject a **work-state summary** into
`resumeSteps` as its own nudge-only step (`agent.Step{UserNudge}`, rendered as
a `{role:user}` message) so a restarted turn does not re-pay discovery. Built
by `buildWorkStateSummary` (`backend/session/work_state_summary.go`) BEFORE
`orchestrator.Resume`; the injected step seeds into the resumed run's first
prompt like the rest of the trajectory.

- **Sources — persisted state only.** The summary is a digest of the restored
  checkpoint: the last assistant message (final trajectory `Thought`, with the
  finish tool's `answer` as fallback), header lines of the last
  `workStateToolResultCount` (5) tool results (`name(compacted input) →
  first line of observation`, `[error]` marker on failed calls), the checklist
  state recovered from the last SUCCESSFUL `update_checklist` call's
  `todo_list` args (observation fallback), and the restored plan's progress
  (`N/M steps reached; remaining: …` via the blackboard step results). No
  fresh discovery I/O ever feeds the summary.
- **Untrusted spotlighting.** Every observation-derived fragment (the tool
  results' quoted first lines and the checklist observation fallback) is
  UNTRUSTED content — a re-echo of the previous run's tool output, which
  reached the model inside a fence originally. Each fragment is wrapped in
  `<untrusted-content source="work-state-digest">` (fl1nt
  `security.WrapUntrustedContent`: tag-escape sanitize + fence) inside the
  trusted framing lines, and the byte clamp is fence-aware — a cut never
  leaves a fence unclosed, so the spotlighting survives truncation. The
  assistant-message, checklist-args, tool-input and plan digests are the
  model's own persisted text and stay unwrapped.
- **Bounds.** Every section is independently truncated and the assembled text
  is hard-clamped at `workStateSummaryMaxBytes` (2048) with a truncation
  marker. An empty trajectory or one with nothing digestible produces NO step.
- **Position.** Always before the user's directive: on the continue path the
  summary step precedes the appended `UserNudge` message step; on the Resume
  path the user's nudge rides the conductor task message inside
  `orchestrator.Resume`, so the summary precedes it there too.
- **Goal-mode carve-out.** A NON-terminal goal's checkpoint is seeded into the
  goal loop verbatim — no summary step (the goal loop re-enters
  `resumeGoalLoop`, whose first resumed turn relies on the raw trajectory).
  A TERMINAL goal falls through to the plain path and gets the summary. The
  E2S loop does not consume `resumeSteps`, so an injected step is inert there.
- The re-route arming guards (`len(resumeSteps) == 0`) observe the
  PRE-injection length: the summary only ever appends to a non-empty
  trajectory, so a never-routed task still re-classifies on resume.

#### Task-scoped MCP authorization

`prepareTaskMCP` (`core/orchestrator_mcp_prepare.go`) is shared by
`HandleMessage` and `Resume`. After blackboard creation/restore it uses the
blackboard's actual task ID to load server names, atomically union accepted
`UserMCPServers` additions, and reload the committed union before any routing
or task execution. A legacy task with no mention rows loads successfully as
empty. Names survive pause, continuation and restart; a fresh task inherits
none of another task's selections.

The builder publishes a copied current mode map (per-context chat/code pairs)
on accepted reconfiguration before fallible gateway readiness/network
reconciliation. Preparation reads that map exactly once (direct constructors
without a resolver use the static mode map), resolves the session's capability
context — CHAT for No Project, CODE for a real project — and projects the
pairs onto that context's flat mode map, then derives the gated complement of
`auto ∪ (manual ∩ mentioned)` **in that context** and replaces both mention
and gate context values even when empty. Resume prepares before
`resumePausedWork` and `resumeUnits`; the wave, delegated subagents
(including `all` and MCP-group grants), E2S catalog, Conductor, verifier and
registry dispatch inherit one entry's gate. In-flight contexts stay unchanged;
settings changes (and a chat↔code promotion) take effect at the next entry,
and a persisted name does not override a `disabled` mode in the session's
context. Skills and agent profiles ride the same per-entry snapshots
(`attachCapabilitySnapshots`): manual stays mentionable, disabled mentions are
discarded and disabled agents refuse delegation (see
[capabilities.md](capabilities.md)).

Durable load, union-write or reload failures return `ErrMCPAuthorizationState`
before task work. The backend preserves the same task for retry and excludes
this error from continuation-to-fresh fallback; persistence failures never
fall back to an in-memory cache or to an empty authorization set. Only
explicitly nonpersistent orchestrators use ephemeral task-local intent.
Paused nudge-resume threads text, not new MCP selections (mirroring
`UserAgents`); live sends with MCP refs are rejected. See
[tool-system/mcp-gateway.md](tool-system/mcp-gateway.md#mention-gating-manual-mode)
and [../contracts/backend-core.md](../contracts/backend-core.md).

#### Goal resume

A task that was running a goal loop when it was paused (or interrupted) is
re-entered into the goal loop rather than the plain Conductor path. This
applies to the user-driven Pause/Resume flow (`FrontendAPI.ResumeSession` →
`Manager.ResumeSession` → `ResumeTask`) and to the app-restart recovery path (the
persisted non-terminal `GoalState` is loaded and passed to
`orchestrator.Resume`).

- `Orchestrator.Resume` guards on `goalState != nil && !goalState.Status.IsTerminal()`: a terminal goal (`met`/`exhausted`/`cancelled`) falls through to the normal resume path and is never re-entered.
- A cooperative session-pause leaves the goal `active` (pause is task-level), so on resume the turn loop's `for gs.Status == active` guard enters directly; a `blocked_idle` goal is re-activated to `active` first. A **turn-error halt** (bounded retries exhausted) also leaves the goal `active`, so the task is a resumable failure and Resume re-enters the loop and retries. The prior trajectory is seeded into the first resumed turn only (subsequent turns rely on the Conductor's accumulated trajectory).
- The universal pause signal is installed fresh for the resumed request (`installPauseSignal`) and cleared on exit, so a stale signal from the prior run cannot affect a future request.

See [goal-mode.md](goal-mode.md) for the full goal-mode lifecycle, budgets, anti-spin, and the [Pause is Session-Level](goal-mode.md#pause-is-session-level-universal-pause-signal) section.

#### Resume-side image-block re-injection

On resume paths (goal `resumeGoalLoop` and plain `Resume`) image blocks are
re-derived EVERY turn from the ORIGINAL request (`imageBlocksForRequest`,
`core/orchestrator_goal.go` / `core/orchestrator.go`): the helper matches by
exact content against the recorded history, and the history holds only the
original user message (nothing the resume adds to the task message — the
user's own nudge, never a system note — enters stored history) — the key must
be the original request (`bb.GetOriginalRequest`), otherwise a resumed
image-bearing task loses its images.

#### Unified recovery ledger

`Resume` recovers work from ONE durable record per execution unit — the **unit
ledger** ([`core/units`](../../core/units/units.go), persisted to the additive
`task_units` table). Every mainline plan step / delegated subagent and every
goal-verification delegate is written by a single writer (the `conductorLauncher`;
the verifier through its namespaced [`unitSink`](../../core/unit_sink.go)), and on
resume `resumePausedWork` → `resumeUnits` enumerates the ledger (merged with
legacy delegation specs for pre-ledger tasks) and settles every non-terminal unit
**uniformly** — `paused` → relaunch seeded from its checkpoint,
`not-started`/`running`/**`interrupted`** → relaunch fresh, `completed`/`failed`
→ replay, never re-run. An **interrupted** unit (abandoned by a crash/app exit)
is therefore relaunched rather than silently marked failed, and the goal
verifier's units survive a restart. The same ledger is surfaced to the UI as the
`work_units` field of `GetSessionRuntimeStatus` (below). See
[ADR-048](../decisions/048-unified-recovery-ledger.md) and
[delegation.md](orchestration/delegation.md#durable-unit-ledger-and-resume-relaunch).

The wave is the system-driven half of the pause invariant: everything paused
settles formally before the resumed task's first LLM call, with no model
decision involved, and its outcomes are returned **by id** for the pending
step's substitution ([ADR-160](../decisions/160-pause-resume-continuity-execution-tree.md) §1–§2,
`core/orchestrator_pending.go`). Its outcome contract (see
`resumePausedWork` / `resumeUnits`):

- **Pending-step substitution.** The checkpoint's pending step — the
  interrupted `delegate`/`execute_plan`/wait call the executor's pause arm
  recorded with no observation — receives the settled outcome as its real
  observation BEFORE the ContextManager is seeded and before the trajectory is
  persisted, so the model, the stored history and every later reader see the
  same substituted step: `delegate` → the same `buildDelegateToolResult` over
  the settled delegations (call order; `Status: completed` / `Status: failed`),
  `execute_plan` → the plan arm's per-step report (`buildExecutePlanResult`),
  `wait_for_one` / `wait_for_all` → re-executed against a registry seeded
  with the settled delegations (pure waits over registry state — nothing to
  substitute), the plain wall-clock `wait` → the neutral interrupted result
  like any other tool (its timer is never re-run inside Resume — that would
  re-pay up to the 600 s clamp before the first LLM call, unobservable to
  the pause), any other tool → the neutral *interrupted before completion,
  side effects possible* fact about the tool. The resumed Conductor's own
  delegation registry is seeded with the wave's settled units too
  (`tools.SeedSettledDelegations` from `RunConductor`), so a `wait_for_*` on
  a pre-pause async id resolves even when no pending call named it. A
  re-delegating parent's own checkpoint gets
  the same treatment: the children the deeper wave groups settled — and the
  ones already terminal before the pause, replayed into the by-parent view
  (`childrenByParent` over the terminal-seeded outcomes) — are
  substituted into ITS pending `delegate`/wait step before it relaunches
  (`substituteCheckpointPending`), never appended to its task text. The
  parent's next prompt therefore contains `delegate` + `Status: completed`
  exactly as if the call had returned, and **no text about the pause or the
  resume exists in the model's context**: no `## Auto-resumed …` summaries, no
  fallback note, no resume reference in the nudge heading. The substituted
  observation keeps the tool's untrusted stamp (ASI07).
- **Pause re-tripped mid-wave** (`pausedAgain=true`): a clean checkpoint, no
  LLM call, the in-flight units re-checkpointed and the pending step
  preserved untouched for the next resume (no substitution runs).
- **Failures.** A subagent failure surfaces as the substituted `Status: failed`
  result of the pending step — never as a wave error, never as a system note.
  Wave wiring failures for a task with nothing to reconstruct stay
  best-effort (logged, the caller falls through). A **reconstruction that is
  impossible** — a task id with no settled unit, an unparseable call, a plan
  arm that produced nothing — is an **explicit resumable error**
  (`tools.ErrPendingReconstruction`, which the session manager surfaces as
  `task_failed_resumable` with the cause), and the persisted checkpoint is
  left untouched — never a silent placeholder or a fallback to a summary.
- **Legacy checkpoints** (written before the pending marker existed) carry no
  pending step: a completed `delegate`/`execute_plan` step whose observation
  is the retired pause prose is converted in place (pending, no observation,
  the model's thought and action kept), and a checkpoint without the step at
  all has it **synthesized from the ledger specs** — the `delegate` arguments
  are rebuildable from the relaunchable top-level units' `Spec`, and a paused
  plan-step unit means an `execute_plan` call was in flight — so a pre-ADR
  paused task resumes with the same continuity.

`recordResumeOutcome` appends **only the assistant side** of the resumed
execution to the in-memory conversation history — no user/assistant pair is
recorded (the user message that spawned the task was already recorded when the
task first ran, or restored from the message store after a restart).

Under ADR-012 the router's `needs_clarification` flag is ignored
(`Router.NeedsClarification` is read only for logging in
`core/orchestrator_handle.go`): the Conductor handles clarification itself via
the `ask_user` tool during execution. A clarification never short-circuits the
pipeline, so there is no router-driven clarification branch to resume.

#### Resume wave: silent replay of completed steps

A terminal ledger unit is **replayed, never re-run** (above), and that replay
does not re-announce lifecycle events for inline plan steps
(issue [#99](https://github.com/v0lka/c0wrk/issues/99)). Before the resume
wave runs, `resumePausedWork` (`core/orchestrator.go`) seeds the fresh wave's
`inlineStepLifecycle` (`core/conductor.go`) via `seedCompletedFromBlackboard`:
every plan step with an error-free persisted `StepResult` on the blackboard
becomes `completed` **silently** — its terminal events were emitted by the run
that executed it, so the resumed run treats it as settled from the start (a
late checklist update cannot re-Start it, and neither the launcher's skip
branch nor the finish fallback re-announces it). Two defensive gates keep the
same silence if a restored-successful step still reaches them: the
`conductorLauncher.Execute` skip branch records the terminal state via
`markCompleted` and emits the synthesized `PlanStepStart` +
`PlanStepComplete(success)` pair ONLY when the plan was declared in the
CURRENT run (`planDeclaredThisRun()` reads `planRunState.isDeclared()`; the
continuable-resume activation does not count as a declare), and
`completeAll`'s never-started sweep applies the same gate to its replay pair.
The distinction the gate encodes: a plan **re-declared in a fresh run** resets
the plan panel to pending, so the synthesized pair is what visibly settles the
replayed step; a **continuation resume** (plan active without a re-declare)
inherits the history written by the run that executed the step — its terminal
events were already emitted and persisted, and re-announcing them would
duplicate completed plan-step blocks with retry badges (the emitter's
per-session dedupe sets start empty after an app relaunch, which is why a
same-process resume masked the bug while a post-restart resume exposed it).
Consistently, a pre-wave successful step is never re-run or re-announced by
the substitution either: when the checkpoint's pending `execute_plan` step is
completed with the plan arm's report, the arm's skip branch lists that step as
`completed` BY ITS EARLIER RESULT (no LLM call is served for it) — exactly the
live report's shape — and there is no summary layer that could grow the task
message with one factually wrong "settled by the system" line per completed
step. A genuinely FAILED step's re-run still opens a legitimate retry block,
and a forced re-run via `execute_plan` with explicit `step_ids` still shows as
retry — only durable successes are silenced.

#### Continuing an interrupted task with a new message

Sending a message to a session that has an **unfinished (interrupted) task**
does NOT start a new task: `Manager.tryContinueInterruptedTask` appends the
user message as a final **user-nudge** turn to the prior trajectory and resumes
the same ReAct cycle via `orchestrator.Resume` — **no routing, no new task, no
new conversation-history pair**. The nudge renders as a `{role:user}` message
positioned after the prior steps, so the agent sees the new instruction
immediately. Idle sessions (no unfinished task) behave exactly as before
(route → plan → execute).

> **Per-continuation parameters are applied on this path too.** Because the
> resume path bypasses `HandleMessage`, the model/reasoning override and
> staged attachments from the current send are applied **explicitly** inside
> `tryContinueInterruptedTask`: after the blackboard is restored it calls
> `orchestrator.ApplyRequestOverrides(ctx, modelOverride, reasoningEffort)`
> (the same step 0 `HandleMessage` runs) and flushes the snapshot of
> `pendingAttachments` into the restored blackboard via `bb.AddAttachment`.
> Both calls are no-ops when their arguments are empty. The `pendingAttachments`
> snapshot is taken (and `session.pendingAttachments` cleared) **before** the
> continue-check so both the resume path and the fresh-task path consume the
> staged attachments exactly once.

> **Goal mode supersedes the resume path.** The goal signal is detected
> (`/goal`/`/goal:N` prefix OR the goal toggle, one `DetectAndStripGoalMode` pass —
> [ADR-110](../decisions/110-goal-mode-chat-activation.md)) **before** the resume check. When goal
> mode is requested, the resume path is **skipped** and `abandonUnfinishedTaskForGoal`
> cancels the interrupted task (persisting the cancellation, resolving the
> `task_failed_resumable` banner, and emitting a service event) so it does not
> linger as resumable WIP; the goal loop then runs on the last **completed**
> task's blackboard (`lastTaskID`) — or fresh when there is none. In short: a
> goal request always wins over an interrupted task, discarding the WIP rather
> than silently resuming it as a non-goal task.

```
User sends a NON-GOAL message to session with unfinished task
  (a goal request would abandon the task via abandonUnfinishedTaskForGoal
   and run the goal loop instead — see "Goal mode supersedes the resume path" above)
  → Frontend: SendMessage(...) — optimistically sets task active
  → Backend: FrontendAPI.SendMessage() (goroutine)
      └─ tryContinueInterruptedTask(ctx, id, session, message, modelOverride, reasoningEffort, pendingAttachments)
          ├─ Snapshot pendingAttachments; clear session.pendingAttachments; emit attachments:changed
          ├─ Resolve unfinished task via TaskStoreAdapter.GetUnfinishedTaskID
          ├─ Restore Blackboard (facts + step results)
          ├─ ApplyRequestOverrides(ctx, modelOverride, reasoningEffort)
          ├─ for each staged attachment: bb.AddAttachment (persists to store)
          ├─ Load trajectory (its pre-injection length arms the re-route check)
          ├─ Resolve routing decision (OPTIONAL) + persisted goal state
          │   (best-effort: a load failure warns and continues as a plain task)
          ├─ Plain-task resumes (non-terminal goal excluded): append the
          │   work-state summary step, then append agent.Step{UserNudge: message}
          │   (the summary precedes the nudge — see "Work-state summary")
          ├─ Resolve the resumable banner (so it does not linger)
          └─ orchestrator.Resume(ctx, bb, routing, plansDir, resumeSteps,
              goalState, nudge="")
              (task ID preserved; lifecycle events stream normally)
```

### Discarding an Unfinished Task

```
User clicks "Cancel" on the resume prompt
  → Frontend: cancelUnfinishedTask(sessionId)
      └─ clears the stale live-session state so the session leaves the
         active-sessions radar immediately:
           useChatStore.setUnfinishedTaskStatus(sessionId, '')
           useActiveSessionsStore.clearUnfinishedTask(sessionId)
         then a debounced snapshot refresh reconciles against the DB
  → Backend: FrontendAPI.CancelUnfinishedTask()
      └─ TaskStoreAdapter.PersistCancellation(taskID)
          (marks the unfinished task as cancelled; no further resume prompt)
```

This path emits **no** terminal event (unlike the active-task/Stop-button
cancel, which emits `task_cancelled`) — the running goroutine is already gone.
A failed task also carries no live `taskActive`/`paused` flag, so the
active-sessions store's live-set refresh trigger does not fire for this
cancel; clearing the single live unfinished-task overlay
(`chatStore.unfinishedTaskStatus`) turns every status dot idle at once, and the
frontend also clears the snapshot entry (and the session-list busy
flag) itself instead of waiting for the 30s safety poll.

### Task Cancellation

```
User clicks "Cancel"
  → Frontend: CancelTask(sessionId)
  → Backend: FrontendAPI.CancelTask()
      └─ Cancel context → executor stops at next iteration
          → emit task_cancelled
```

`CancelTask` cancels the run's context and waits up to `Manager.stopTimeout`
(10 s) for the task goroutine to settle. A well-behaved goroutine settles well
within that (the ctx cancellation aborts an in-flight LLM request and, via the
per-tool watchdog, every in-flight tool). If the deadline expires the manager
calls `forceTerminateStuckTask`, which durably terminalizes the task and emits
the single `task_cancelled` + agent metrics:

- **Pending-HITL drain.** The cancelled run's pending prompts die with it:
  each desktop adapter's task-ctx.Done arm owns its pending entry
  (`LoadAndDelete` — a user answer that claimed the prompt first suppresses the
  settlement) and calls the shared `abandonPendingPrompt` funnel
  (`desktop/event_handlers.go`), which patches the persisted row
  (`ResolvePendingMessage`, `{resolved, stale}`; skipped for the transient
  `tool_confirm`/`mcp_input` kinds) and broadcasts an empty-decision
  `hitl_resolved` — every surface retires the card, a reload never resurfaces
  it as pending, and the answering goal RPC's structured not-ok result
  (`GoalDecisionResult {ok:false}`, no error) settles a still-clickable stale
  card instead of erroring (both goal panels share the `settleStaleGoalCard`
  neutral stale settlement). The broadcast lands BEFORE `task_cancelled` (the
  adapters unwind inside the task goroutine); the frontend's terminal handlers
  (`task_cancelled` / `error` / `task_failed_resumable`, active and background)
  run an idempotent sweep as the backstop for a missed broadcast, persisting
  each stale resolution fire-and-forget. `session_paused` never sweeps — a
  live task owns its prompts.

- **One terminal emission per run.** A `terminalEmitted` flag on the `Session`
  (reset when a NEW task launches, not on settle) is claimed by whichever path
  emits first — the forced path or the settling goroutine's own
  `emitTaskCancelledUnlessShuttingDown`. So a stuck goroutine that finally
  settles after a forced termination, or a repeated Stop click, cannot emit a
  second `task_cancelled` with zeroed step counters over the run's real metrics.
- **Shutdown wins.** Under `m.shuttingDown` the forced path neither persists nor
  emits, mirroring the goroutine's own terminal path, so a Stop racing app
  shutdown leaves the task `in_progress` and resumable.
- The session is deliberately NOT deactivated by the forced path (the goroutine
  really is still running), so `ActiveSessions` keeps listing it and the quit
  close guard flags it as **hung** — `stopRequestedAt` is recorded only by a
  **Stop** (never by a cooperative pause, which a long LLM call can legitimately
  delay) and `Hung` is set once `hungSessionThreshold` (10 s) elapses unanswered,
  so the exit modal can label that session "not responding" (see
  [../contracts/event-catalog.md](../contracts/event-catalog.md) `app:exit_requested`).
- A live message the user sends into that window — while the forced-cancelled
  goroutine is still settling — arrived AFTER the cancel was reported, so it
  belongs to the **next** task. The settling goroutine's `deactivateSessionTask`
  therefore KEEPS it queued (`liveActionNone` semantics) instead of discarding it
  with the dead run, so the follow-up does not silently vanish. A plain
  (non-forced) user cancel still discards the live queue.

At **shutdown**, `stopBackground` drains the tracked blackboards under a single
shared deadline (the same `stopTimeout` spent by the background-goroutine join).
Once it expires the loop abandons the remaining persistence workers with a WARN
(from the second pass on it words them "late-registered"; a first-pass abort —
the join consumed the whole budget — keeps the plain wording).

### Session Archival

Archive = everything lives in the database + a clean disk; delete = everything,
irreversibly ([ADR-169](../decisions/169-archive-delete-semantics.md)).
`FrontendAPI.ArchiveSession`/`ArchiveSessionWithOptions` toggle the archived
flag; the ARCHIVE direction is a full teardown, in this order:

1. the managed-worktree release pre-flight runs BEFORE any session state is
   touched — the same [join the running task → stop the terminal → count LIVE
   owners → release] protocol as deletion (a dirty or locked tree blocks with
   `*SessionDeleteBlockedError`; the retry carries the consents through
   `ArchiveSessionWithOptions` — see
   [session-worktrees.md](session-worktrees.md) § Release);
2. the session's PTY stops (nobody may keep a shell open in a read-only
   session) — the pre-flight already stopped it for managed trees;
3. `Manager.ArchiveSession` runs the shared teardown primitive
   (`teardownSession`, extracted from `DeleteSession`): cancel + join the
   running task and any in-flight compaction (flagged via `deleting`, so the
   compaction flow's auto-resume cannot resurrect the session), close the
   orchestrator/per-step-dump/log/LLM-dump handles, evict the session from
   memory, stop its blackboard persistence workers, purge file-tracker state,
   and remove the SessionDir ARTIFACTS — logs, LLM dumps, step dumps, images,
   plans, temp — through `config.RemoveSessionArtifactsExceptWorkspace`
   (each entry removed through `internal/fsutil.RemoveAll`, the purge
   primitive below), which keeps the per-session `workspace/` subdirectory a
   CHAT session carries: the one disk state the database cannot rebuild
   (ADR-169 D6);
   the unfinished task is discarded right after the join
   (`CancelUnfinishedTask` — an archived session keeps no resumable state);
4. the store row survives with `archived=1` (the manager flips it under its
   lock-fixed captured target — #114; the RPC applies its own captured target
   last, the same value in every sane interleave). Store-only sessions
   (never opened this run) skip the manager leg and get their disk artifacts
   purged directly from the row's ProjectID. The events: `session_archived`
   from the manager leg, `sessions:changed` from the RPC.

**The purge primitive.** Every on-disk removal these gestures perform — the
archive artifact purge (`RemoveSessionArtifactsExceptWorkspace`, one entry at
a time), the delete teardown's whole-SessionDir removal (`teardownSession`'s
`purgeSessionDir` mode), the store-only archive leg, the unrestorable-session
delete fallback (`DeleteSessionWithOptions`) and the project directory removal
(`project.Manager.DeleteProject`, both the internal and the stale-external
branch) — goes through `internal/fsutil.RemoveAll`: a fast-path
`os.RemoveAll`; on failure the tree is walked WITHOUT following symlinks,
every directory's owner-write bit is restored (`os.Chmod(dir, mode|0o200)`),
and the removal is retried once — the retry's error is the verdict, a
missing path is a no-op. The reason is residue: a tool run may leave a
Go-module-cache-shaped tree (directories 0555, files 0444) under a session's
`temp/`, which the stock removal refuses with `permission denied`; without
the primitive the purge degrades to a Warn plus a tree that every later
sweep retries forever. Symlinks are unlinked as links and never chmod-ed
through — a link's target outside the tree is not c0wrk's to make writable.

Unarchive is the flag flip ONLY (`archived=0`): messages, tasks, facts,
review state and bookmarks come back verbatim; the artifact directories
(logs, dumps, steps, temp, images) are recreated lazily on the next open or
send — the restore path already owns their creation; a managed tree is
recreated from the pinned branch with the data-loss warning; the CHAT
workspace never needed recreation (it survived on disk). The session
metadata RPCs gate on `HasSession` (§ Read-Path Restore Policy), so the
archive/unarchive toggle itself never resurrects an evicted session.
Deletion keeps its stricter contract — the whole SessionDir, `workspace/`
included (§ Invariants).

### Legacy Archive Migration (Opt-In Consent Cleanup)

Sessions archived before ADR-169 flipped only the database flag and left the
entire disk footprint live. Bringing those rows to the current semantics is
a bulk cleanup that is **opt-in** (ADR-170, amending ADR-169 D7): the sweep
never runs at startup — users who archived under the old version never saw
the new archive dialog's warning, so nothing is deleted until they consent.

The frontend half: `hooks/useLegacyArchiveCleanup` (App root) pulls
`GetLegacyArchiveMigrationStatus` on mount and on `backend:ready` — a PURE
scan (`backend/frontend_api_archive_migration.go`) that counts the archived
rows still holding SessionDir artifact entries (the sweep's settled-state
detector, `sessionArtifactsPresent`) and skips live rows and in-memory
sessions exactly as the run does; a failed pull is fail-soft (one Error
diagnostic on the frontend, the `backend:ready` retry covers the startup
race — the backend's per-row probe failure stays a Warn). A non-zero
count renders `components/layout/LegacyArchiveCleanupDialog` — the startup
consent modal
carrying the honest loss inventory of the single-session archive
confirmation, a "Clean up now" action wired to `RunLegacyArchiveMigration`
(the sweep's ONLY trigger), the run's result report
(`migrated`/`blocked`/`failed`, plus a `failures` row per per-session
failure — the session's id, name, SessionDir and the OS error text verbatim,
rendered by `LegacyArchiveFailureList` with a per-row Reveal action wired to
`RevealLegacyArchiveSessionDir`: the cause — permissions, a squatter file, a
locked dir — is resolved outside the app, so the row points the user at the
exact directory; a refused reveal surfaces inline on that row only), an
in-place retry for a refused or failed
run, and the "Don't show again" checkbox persisted in
`legacyArchiveCleanupStore` (`c0wrk-legacy-archive-cleanup-dismissed`,
localStorage — the backend never consults it; without the explicit run RPC
nothing is deleted). A plain "Not now" leaves the modal to re-offer itself
on the next launch while candidates > 0; a successful run settles the count
to zero and the modal never returns. **The re-offer rule changes once a run
ends with `failed > 0`**: the store raises its persisted `attention` flag
(with that run's report persisted alongside as its content), and from then
on the startup pull NO LONGER opens the modal by itself — the same report
on every launch is noise, not information. The re-entry is
`components/layout/LegacyArchiveCleanupBadge` instead: a warning icon button
in the STATUS BAR (`StatusBar`, after the goal indicator — the native-title
tooltip pattern of the bar's other indicators). It lives there rather than
in the sidebar header because the header has no room for a fourth icon
button at the default sidebar width (20% of the screen — 288px at 1440px),
and a cue that is width-guarded out of layout is no cue at all; the status
bar is width-independent, so the badge is ALWAYS in layout and owns a
leading separator that disappears with it (a hidden badge never leaves a
stray separator). A click re-opens the dialog in its
RESULT view (`openResult`): the summary, the failure list with its Reveal
actions, a "Try again" that re-runs the sweep through the same explicit RPC
(the result view stays up while the retry runs or is refused — the report
being retried from is the context), and the "Don't show again" checkbox,
which renders in every closable view and resets on each one (a pre-run tick
never dismisses behind the report). A clean re-run (`failed = 0`) lowers
the attention — the badge leaves with it; a dismissal lowers it too, with
the flag; an interrupted run (no report reached the frontend) raises no
attention, so the next launch still offers the cleanup as before.

The sweep itself (`runLegacyArchiveMigration`,
`backend/session_archive_migration.go`, executed by the RPC
synchronously): single-flighted (a concurrent RPC call fails with an
explicit "already running" error), idempotent (a settled re-run reports
zeros and touches nothing), fail-soft per session (one Warn, the sweep
continues, the failure is REPORTED — the result's `failures` row carries the
session's id, name, SessionDir path and error text — and the next run
retries), stopped by a shutdown between sessions,
and failed by an enumeration error — a run that cannot even list the
sessions returns an explicit error the modal surfaces for an in-place
retry, because nothing was touched and a zero-count report would claim a
successful cleanup that never looked. Projects are out of scope — no
project archive existed before ADR-169, so there is no legacy project
state to migrate.

`RevealLegacyArchiveSessionDir` is the per-row recovery affordance for that
failure list: it loads the row, REQUIRES it to still be archived (the
cleanup dialog's affordance, never a general reveal), rebuilds the directory
strictly through `config.SessionDir` from the stored row's project id — no
path crosses the wire, the `RevealInFileManager` boundary — and requires the
directory to exist (and be a directory) before invoking the shared launcher;
a live row, a missing row and a missing or squatted SessionDir are explicit
refusals, so the file manager never opens somewhere else. The modal is
global (the result may outlive the project switch that produced it), so no
active-project membership is required.

Per archived row, in order:

1. the row is re-loaded fresh (the enumeration may be stale — a session the
   user unarchived or deleted in the meantime owns its state again), and a
   session live in manager memory is skipped outright: archive evicts, only
   a mutating user-intent entry point restores, so an in-memory session is
   one the user is actively using;
2. a managed binding releases its tree when no LIVE row binds it anymore
   (ADR-169 D2 — the archived row holds no claim), through the same protocol
   as the archive RPC: live-owner count, dirty/locked probe, release inside
   the `managedTreeMu` critical section with a re-count, then the
   released-tree vector cleanup — the branch is always kept. The count is
   taken WITHOUT self-exclusion, so the `archived = 0` filter doubles as the
   concurrency guard: a row the user unarchived mid-sweep counts as the live
   owner it now is and pins its own tree;
3. a dirty or locked tree is skipped — the cleanup never discards
   uncommitted work — with ONE visible `runtime_error` toast per tree
   (`error_code: session_archive_migration_blocked`), naming the session,
   the tree, the branch and the manual resolution: the Git panel's
   `DeleteWorktree`, or unarchive-then-archive through the interactive
   protocol. The note fires on every cleanup run that still encounters the
   tree (a run that settles the row no longer sees it); with no automatic
   sweep there is no automatic re-fire, and the tree stays visible in the
   Git panel's worktree list — the durable surface for manual resolution;
4. the SessionDir artifacts are purged through
   `config.RemoveSessionArtifactsExceptWorkspace` (the CHAT `workspace/`
   kept) for every archived row — including the ones whose tree was kept,
   which still migrate their session state; only the tree stays for manual
   resolution. Each entry is removed through `internal/fsutil.RemoveAll`, so
   a read-only residue under `temp/` (the Go module cache's 0555/0444
   shape) migrates like any other artifact instead of counting as a
   per-session failure the modal would re-offer on every launch (§ Session
   Archival, the purge primitive).

### Read-Path Restore Policy (Memory-Only Lookups)

Read-path restore policy: status/metrics/display lookups resolve sessions via
the memory-only `sessionByID` funnel (`backend/session/manager_execution.go`) —
never `getOrRestoreSession` (`GetSessionRuntimeStatus` performs the identical
memory-only lookup inline): `emitAgentMetrics`, `ExecutionWindow`,
`GetSessionRuntimeStatus`, `LiveTokenSnapshot`, `GetBlackboardState`,
`ActiveSessions`, and the terminal-emission claim
(`emitTaskCancelledUnlessShuttingDown` → `claimTaskTerminal`) run from
task-terminal callbacks and frontend polls; a lazy restore there would
resurrect a just-deleted or merely-viewed session (the store row still
exists), rebuilding an orchestrator and reopening log/dump handles nobody
closes. Lazy restore runs only from mutating user-intent entry points — the
named four (`SendMessage`/`ResumeTask`/`CancelTask`/`PauseSession`), the
attachment/clipboard/compaction surfaces that share the same
`getOrRestoreSession` gate (attachment staging, `pasteImage`,
`PendingMessageMetadata`, `CompactSessionContext`), and the manager-level
metadata accessors (`Manager.GetSession`, `Manager.RenameSession`,
`Manager.ArchiveSession`, `Manager.PinSession`). The metadata RPCs never reach
those: `FrontendAPI.RenameSession`/`ArchiveSession`/`PinSession` gate on
`HasSession` (not the restoring `GetSession`) and write the store row
directly, so renaming, archiving or pinning a never-opened session keeps it
out of memory.

### Session Pause / Resume / Nudge

Pause/resume is a **session-level** control that applies uniformly to **all** tasks — goal and non-goal alike. There is no goal-specific pause; the universal pause signal (`Orchestrator.activePause`) is read by every conductor run's pause-checker at each step boundary. See [goal-mode.md § Pause is Session-Level](goal-mode.md#pause-is-session-level-universal-pause-signal).

**Pause (cooperative, mid-turn):**

```
User clicks "Pause"
  → Frontend: pauseSession(sessionId); sets ONLY the `pausing` in-flight flag
      (input locks for the window, activity label reads "Pausing")
  → Backend: FrontendAPI.PauseSession()
      └─ Manager.PauseSession() — sets session.pausing (under session.mu,
          only when a task is active) + Orchestrator.PauseSession() flips
          the active pause signal
      In-flight conductor run observes the signal at the next step boundary,
        or — while a TOOL call is in flight — at the next per-tool watchdog
        tick: the executor's watchdog polls the pause checker mid-call, so a
        long tool (bash_exec, a blocking delegate) reaches its pause
        checkpoint promptly instead of waiting for the step boundary. The
        pause is cooperative and mid-tool: the watchdog abandons the WAIT and
        cancels the tool's child context (a cooperative request — an
        uninterruptible or already-past-its-last-cancellation-check tool may
        still run to completion), so the in-flight tool's side effects must be
        treated as possibly occurred
        (see the per-tool-call ceiling in [orchestration/executor.md](orchestration/executor.md)); a paused
        run's checkpoint carries the flushed trajectory but NOT the in-flight
        call's step.
        → executor returns ErrPaused → Conductor maps to ExecutionStatusPaused
        → persistTaskOutcome: pbb.PauseTask() (task persisted as "paused")
        → emit session_paused (UI unlocks input; shows Resume + Stop)
        → request epilogue clears session.pausing; the input re-opens —
          sends now become nudge-resumes
        → request exits, releasing the single-flight lock
```

A cooperative pause is a **clean checkpoint, not a degraded completion** — the trajectory was already flushed, so the checkpoint is live. For a goal task, `runGoalTurns` breaks out of the loop and `goalLoopResult` maps the paused turn to `ExecutionStatusPaused` (the **goal stays `active`** — the pause is task-level).

**Resume:**

```
User clicks "Resume" (optionally with model/reasoning-effort overrides)
  → Frontend: a typed chat-mode draft routes through the SEND flow instead —
      the nudge-resume router below reaches ResumeSession carrying the text;
      an empty editor (or terminal mode, where the chat editor is hidden):
      resumeSession(sessionId, modelOverride, reasoningEffort, nudge="")
  → Backend: FrontendAPI.ResumeSession()
      └─ Manager.ResumeSession() → ResumeTask()
          └─ loads unfinished task + persisted state (trajectory, goal state)
          └─ emit task_resumed + session_resumed (UI re-locks input; shows Pause + Stop)
          └─ orchestrator.Resume → resumeGoalLoop (goal task) or plain Conductor
```

`ResumeSession(sessionID, modelOverride, reasoningEffort, nudge)` delegates to `ResumeTask`. The optional `nudge` is injected as a trailing user message into the first resumed turn (one-shot). An empty nudge resumes silently from the checkpoint. On the Conductor path the nudge rides on the reconstructed task message — under the neutral `## User follow-up` heading (the user's own words, never a system note about the resume; the wave's outcomes reach the model only through the substituted pending step, never ahead of the nudge) — and threads into every subagent the wave relaunches BEFORE wave work under the same heading (the Conductor itself sees it only at its first LLM call, after the wave). On the goal-loop path it lands as the final user message next to the pending tool result (`PendingUserInterjection`). `session_resumed` clears the UI's paused state (complementary to `session_paused`).

**Nudge-resume (sending a message into a paused session):**

```
User types a message while paused → Send
  → Frontend: marks the optimistic user message is_nudge=true; clears paused
  → Backend: sendMessage's nudge-resume router detects
      hasPausedUnfinishedTask(sessionID) == true (and the message requests
      neither goal nor E2S mode — the goal toggle OR a leading
      "/goal"/"/goal:N" prefix, detected on the processed text before the
      router exactly like before the interrupted-task resume check,
      [ADR-110](../decisions/110-goal-mode-chat-activation.md), plus the e2s
      flag; both SUPERSEDE a paused task and abandon it instead of resuming)
      → routes to ResumeSession(text, ...)
        → the user's text becomes the nudge, injected as a trailing user message
          into the first resumed turn
```

The nudge-resume path is how a user "steers" a paused agent: rather than starting a fresh task, the message resumes the paused one with the user's new input appended next to the pending tool result in the very first resumed LLM call. The nudge renders as a normal user message with a "Nudge" badge (see [frontend/rendering.md](frontend/rendering.md)). The badge is not sender-local: the `message_received` echo every surface watching the session receives carries the same `is_nudge` flag as the persisted row, so a card rendered on another connected surface (e.g. a browser tab via web access) shows the badge immediately, not only after a history reload. (The interrupted-task continuation — a send that resumes an unfinished-but-not-**paused** task — is classified fresh: no `is_nudge` stamp in the DB row, no flag in the echo, no badge.) The `is_nudge` stamp these messages carry (like live-send interjections, below) also feeds the prompt-suggestions generation filter: nudge-marked messages never enter a suggestion window (see [prompt-suggestions.md](prompt-suggestions.md)).

**Live-send (sending a message while a task is running):**

A message sent while a task is already executing does NOT pause the task and does NOT wait for completion — it is queued into the running request and delivered to the LLM in the very next request, exactly as a resume-with-nudge would land it. Its `message_received` echo carries `is_nudge: true` (the same stamp the persisted row gets), so surfaces other than the sender render the interjection with the Nudge badge live. The enqueue also breaks a wait the running request is parked in (`wait` / `wait_for_one` / `wait_for_all`, [ADR-136](../decisions/136-wait-tools.md)): the message is queued FIRST and the wait interrupted SECOND, so the wait tools' non-error interrupted result can truthfully announce "the message follows as the next user message" by the time the model reads it.

```
User types a message while a task runs → Send
  → Frontend: optimistic user message with is_nudge=true; the input stays
      open while a task runs (see the input-lock matrix below)
  → Backend: FrontendAPI.SendMessage — live checks before persisting:
      ├─ HasPendingAttachments → reject (attachments are task-start-only)
      └─ persists the message with is_nudge (interjection semantics)
  → Manager.SendMessage — live branch under session.mu (session.active):
      ├─ session.pausing → ErrPausePending (the pausing window)
      ├─ goal flag → reject (goal supersedes running work; needs idle)
      ├─ e2s flag → reject (E2S mirrors goal: its Σ is seeded only at task
      │   start, so it can never join a running task as an interjection)
      ├─ skills/agents refs → reject (they reshape task context at start)
      └─ otherwise → orchestrator.QueueLiveUserMessage(text);
          orchestrator.InterruptParkedWait("the user sent a message");
          emit message_received; return nil (no task started)
  → Delivery: the running request's executor polls the queue at every step
      boundary (right after the pause check, before the LLM call):
        ├─ message → appended to the trajectory as a nudge-only step +
        │   pushed to the ContextManager → renders as the FINAL {role:user}
        │   message of the next LLM request, next to the pending tool result
        └─ one message per boundary (FIFO); the rest stay queued
```

Invariants and edge cases:

- **Pausing window**: between `PauseSession` (sets `session.pausing` + flips the signal under `session.mu`) and the request epilogue (clears `pausing`), live sends are rejected with `ErrPausePending`. The UI locks the input for the window (`pausing` flag); once `session_paused` lands, sends become nudge-resumes instead.
- **Pause ownership**: `PauseSession` records `session.pauseOwner = user` on every call; task launch (fresh send or resume) resets it. The manual-compaction flow (see [memory/compaction.md](memory/compaction.md)) records itself as the owner when it arms a pause on a running task, and its auto-resume fires ONLY for a pause it still owns — a user-initiated pause is never stolen, whichever side paused first, so an explicit user pause always survives a compaction that raced it.
- **Cancel (Stop)**: the epilogue discards queued-but-undelivered messages (`DiscardLiveUserMessages`) — an undelivered message in a cancelled exchange does not leak into a future request.
- **Completion with leftovers**: when the task finishes successfully without delivering a queued message, the epilogue takes the leftovers atomically (`TakeLiveUserMessages` under the same lock that flipped `active=false`) and launches a follow-up continuation task carrying them (joined with `\n\n`). The message was already persisted/rendered at send time, so the follow-up re-enters the send path in "presented" mode (no duplicate `message_received`, no title regen).
- **Pause/resumable outcome**: leftovers stay queued; the resumed request drains them at its first step boundary.
- **Race-freedom**: queueing happens under `session.mu` while `active=true`; the epilogue's take happens under the same mutex as the `active=false` flip — a send racing the completion either joins the follow-up (queued before the flip) or starts a normal task (observed `active=false`), never both.
- **Terminal events follow the flip**: on EVERY normal terminal path — success, pause, each failure outcome (`error` → `agent_metrics(failed)` → `task_failed_resumable`, on the fresh-send, continue-interrupted and `ResumeTask` paths alike) and the plain user cancel (`task_cancelled` → `agent_metrics(cancelled)`) — `deactivateSessionTask` runs BEFORE the terminal events (`manager_execution.go`; `deactivateSessionTask`'s doc comment is the contract). A consumer reacting to any of them — the frontend unlocking the input, a Resume click on the banner, a test using `agent_metrics` as its settle signal — therefore already observes `active == false`, and the send or resume it issues is a fresh entry, never a live interjection of the run that just ended. Before this ordering a send landing between a failed run's `agent_metrics` and the deferred deactivation was classified live and — the failure epilogue keeping the queue (`liveActionNone`) — stayed stranded with no follow-up run to deliver it; it surfaced as a cross-platform test flake (the macOS, linux/amd64 and linux/arm64 CI legs within one week) and is pinned by `TestTerminalEventsObserveInactiveSession` and `TestSendInsideFailureWindowIsFreshNotLive`. Exceptions, by design: the forced-terminate path does not deactivate (the goroutine really is still running — see § Stuck cancel), and under shutdown nothing is discarded and the task stays `in_progress`/resumable.
- **Scope**: live delivery applies to the session's main Conductor run only (normal path, resume, every goal-loop turn). Subagent executors never receive live messages.
- **Parked-wait break**: the enqueue interrupts a wait the running request is parked in ([ADR-136](../decisions/136-wait-tools.md)) — queue FIRST, interrupt SECOND, so the wait tools' interrupted result ("Interrupted: the user sent a message. Not an error — the message follows as the next user message.") is true when the model reads it. No parked wait (and no request in flight) makes the interrupt a false-returning no-op; boundary delivery itself is unchanged (FIFO, one message per boundary).
- **Text-only**: attachments, `/goal`/`/goal:N` requests, and `/skill`/`/agent`/`/server` references are rejected on the live path (they are task-start concerns); the user is asked to wait for pause/completion.

**Interrupt-wait (the stop-wait button):** a running main-flow wait card carries an "Interrupt wait" header action (see [frontend/rendering.md](frontend/rendering.md) § Waiting-Tool Cards) backed by a dedicated RPC — a user lever between "wait it out" and "cancel the whole task":

```
User clicks "Interrupt wait" on a running wait card
  → Frontend: interruptWait(sessionId) → RPC InterruptWait (optimistic disable;
      a false answer silently re-enables — false is a normal outcome, not an error)
  → Backend: FrontendAPI.InterruptWait(sessionID) (bool, error)
      → Manager.InterruptWait — under session.mu, so the active-task check and
        the interrupt are atomic against the request epilogue's active=false flip;
        idle/paused sessions (no request in flight) → (false, nil), a clean no-op
      → orchestrator.InterruptParkedWait("") — the empty reason renders the wait
        tools' generic user-interrupt result ("Interrupted by the user. Not an
        error — proceed."; the nudge reason is reserved for the live-send path)
  → The parked wait ends early with a NON-error result and the task continues at
      its next step boundary. Nothing is cancelled and no dedicated event is
      emitted — the wait tool's own tool_result event flips the card.
```

**Input-lock matrix (frontend)**: `computeChatInputDisabled` (pure helper, `lib/chatInputLock.ts`): input is disabled iff `compacting || pausing || isNoProject`. A running (`taskActive`) or paused session keeps the input open — running sends interject live; paused sends nudge-resume. While compacting the whole input area (editor, toolbar buttons, selector cluster, send/pause/resume) locks — with one exception: **Stop stays available** (CancelTask carries no compacting guard, and terminating the in-flight request is the one user action that helps the flow's pause-wait land; the Pause/Resume flank is hidden for the window because the flow owns the pause signal). The placeholder advertises the affordance ("your message joins the next request to the model").

**Runtime status after restart / session switch:** `GetSessionRuntimeStatus` reports `Paused: true` when the resumable unfinished task is in the `"paused"` status. The frontend reconciles this on session activation (the switch-time fast restore `useTaskFlagRestore` plus `reconcileRuntimeStatus`, sharing `applyRuntimeTaskFlags`): it sets the `paused` flag and clears `taskActive` — so the chat toolbar shows Resume rather than a plain Send — and crucially does **not** inject a `task_failed_resumable` banner — a paused task resumes via the Resume button or a nudge, not a "did not finish" banner.

### Manual Context Compaction

```
User picks a strategy in the status-bar compact menu (left of the fill indicator)
  → Frontend: compactSessionContext(sessionId, strategy) → RPC CompactSessionContext
  → Backend: Manager.CompactSessionContext
      ├─ Validate strategy (fail fast) / reject ErrCompactionInFlight
      ├─ Set session.compacting (sends/resumes now fail with ErrSessionCompacting)
      ├─ Emit compaction_started {strategy}
      ├─ If a task runs: pausing window + orch.PauseSession() (identical to PauseSession)
      │    then wait on session.done for the cooperative checkpoint
      ├─ orch.CompactConversationHistory(compCtx, strategy) — rewrites o.conversationHistory
      │    (summarization runs through the session's tracking caller; last message kept)
      ├─ No-op (ErrNothingCompacted — dialogue already fits the limits): a SUCCESS
      │    with nothing_compacted=true and zero %; NO marker row. When a paused
      │    unfinished task waits for the auto-resume below, arm
      │    orch.RequestResumeCompaction(strategy) BEFORE resuming
      │    (deferred_to_resume=true) → the resumed run force-compacts the
      │    merged trajectory up front (CompactOnStart, ignores fill thresholds);
      │    the real numbers arrive as the executor's context_compaction card
      ├─ Persist marker row (compacted outcome only): role "context_compaction",
      │    metadata {strategy, before/after %, messages: compacted history snapshot}
      ├─ Clear compacting, then auto-resume the task this flow paused
      │    (ResumeTask — ONLY a pause the flow still owns: a user-initiated
      │    pause is never stolen, whichever side paused first, and is left
      │    paused; a FAILED auto-resume OR an honoured user pause sets
      │    paused_without_resume so the UI re-applies the paused state —
      │    session_paused was suppressed while compacting)
      └─ Emit compaction_finished {strategy, success|cancelled|error, resumed,
                                  paused_without_resume?, nothing_compacted?,
                                  deferred_to_resume?, compaction_availability?}

Cancel (CancelSessionCompaction):
  during pause-wait  → still waits for the checkpoint (unflipping the pause signal
                       mid-flight would race the executor), then skips the
                       compaction and auto-resumes
  during compaction  → aborts the summarize calls; history stays untouched
```

- The UI chat history is untouched — only the LLM-visible conversation history shrinks. The manual flow emits no `context_compaction` event: its live card is derived from `compaction_finished` (same display-basis percents), and the marker row renders as the card on reload. AUTO compactions (executor fill-trigger, conductor compact-on-start) DO emit `context_compaction`, which the event pipeline persists as a durable row — those cards survive session switches and restarts.
- A no-op outcome never writes a marker (nothing was compacted to snapshot). With a paused task waiting, the no-op defers to the resume instead: the one-shot resume-compaction request is armed strictly before the auto-resume, so the resumed run force-compacts the merged trajectory (checkpoint steps + the resumed run) up front with the user-selected strategy, regardless of fill thresholds — see [memory/compaction.md](memory/compaction.md) § Manual Context Compaction (the "Resume-side forced trajectory compaction" bullet). In the UI, `compaction_finished` with `nothing_compacted` and nothing to resume clears the "Compacting" activity at once (no card follows); `deferred_to_resume` keeps the label for the subsequent `task_resumed`, like `resumed`.
- History restore (`convertChatMessagesToLLM`): the LAST marker's `messages` snapshot seeds the restored history (conversational rows before it are dropped; later exchanges append on top).
- While compacting the UI shows the "Compacting" activity (where "Thinking" renders), locks the input area, and suppresses the `session_paused` paused affordances (the flow's own pause). `SessionRuntimeStatus.Compacting` reconciles this on session switch/restart.
- See [memory/compaction.md](memory/compaction.md) § Manual Context Compaction for the strategy semantics and the orchestrator-level behavior.

### Session Forking

A session can be deep-copied into an independent fork. The fork keeps the full
conversation and task history but starts with fresh runtime accounting; it
shares no rows with the original.

Creation and restoration bind the session router to the dialogue’s durable ID. A restored dialogue therefore reuses its [OpenCode Go identity](llm-providers.md#opencode-go); a new dialogue or fork uses the new session row’s ID, independently of any copied history. No additional identity field is persisted.

```
User clicks Fork (GitFork icon) in SessionSelector on a session item
  → Frontend: forkSession(id) → RPC ForkSession
      (button disabled whenever the row's derived status is not 'idle' —
       active, paused, failed, or pending)
  → Backend: FrontendAPI.ForkSession(id)
      ├─ Guard: store.GetUnfinishedTask(id)
      │   └─ non-nil → return error "cannot fork a session that has an unfinished task"
      ├─ Build optional ForkReviewCloner = reviewStore.CloneReviewTx
      │   (nil when no review store is wired)
      ├─ Managed source (workspace_binding.kind == managed_worktree):
      │   ├─ resolve repo root; inspect the source tree (missing tree → error)
      │   ├─ provision a NEW tree on branch <src branch>-fork-<short dst id>
      │   │   created at the source tree's COMMITTED HEAD — uncommitted
      │   │   changes are NOT copied and no uncommitted-copy claim is made;
      │   │   the source tree is left untouched
      │   └─ store.ForkSessionWithBinding(src, preallocated dst id, new binding,
      │       cloneReview); a store failure releases the fresh tree (its branch
      │       is kept)
      └─ Local/CHAT source: store.ForkSession(ctx, id, cloneReview)  (single transaction)
          ├─ INSERT new sessions row: same project, name "<src> (fork N)"
          │   (N = highest existing fork number + 1), runtime counters reset
          ├─ Copy session_messages (autoincrement id; JSON tool_call correlation
          │   preserved verbatim — no id rewriting)
          ├─ Copy terminal_commands (autoincrement id)
          ├─ Copy session_work_directories (regenerated UUID PK)
          ├─ For each task: new task id, copy tasks (NULL completed_at preserved)
          │   + task_steps + task_facts + task_attachments + task_trajectory
          │   + task_goal_state (preserves the task's goal history)
          │   + task_e2s_state (the fork's Σ snapshot matches its source task)
          │   + task_delegations (lets a Resume rebuild paused subagents)
          │   + task_mcp_mentions (server names copied under the new task ID;
          │     subsequent additions and deletion are independent of the source)
          │   (task_units, task_agent_mentions, session_bookmarks,
          │    prompt_suggestions and answer_presentations are NOT copied — a
          │    fork's tasks carry no unit-ledger rows and no requested-subagent
          │    directive, and the fork starts with no bookmarks, no prompt
          │    suggestions and no answer presentations)
          ├─ cloneReview(src, new) on the same tx (review_state + review_comments)
          └─ Commit (any error rolls back the whole fork; source untouched)
  → Frontend: sessionStore.addSession(forked) + selectSession(forked.id, forked.project_id)
      (activates the fork AND persists it as saved_session_id)
```

Forking is rejected when the source session has an unfinished
(`in_progress`, `paused` or `failed`) task — copying would duplicate a
half-completed execution state. The guard runs on the backend (authoritative); the frontend
also disables the fork button preemptively from the row's derived status (any
non-idle status — active, paused, failed, or pending — is busy).

After the fork commits, both fork paths (`FrontendAPI.ForkSession` and
`forkManagedSession`) call `Manager.ForkSessionImages(src, fork)`, which copies
the source session's externalized step images (`tool-*.png/jpg/gif/webp`, see
[Agent-Read Images](#agent-read-images)) into the fork's images dir. Persisted
step references are basenames resolved against the OWNING session's dir, so
without this copy every forked step image would degrade to a placeholder the
moment the source session (and its images dir) is deleted. The copy is
best-effort: a failure is logged Warn and the fork still works (the affected
images render placeholders on restore) — never a fork error. A symlinked
source entry is never followed: the entry check skips it with a Warn, and the
copy itself reads kernel-side no-follow (`safeio.ReadFileNoFollow`) — the
Lstat-then-read pattern would leave a window where a link swapped in after
the listing is dereferenced — so a planted or swapped link's target bytes
never enter the fork's store as a regular file the restore would re-encode;
the skipped entry's forked reference degrades to a placeholder. Attachment
images are NOT copied: user-message metadata stores their absolute source
paths, unchanged pre-existing behavior.

### Session Promotion (CHAT → CODE project)

A CHAT (No Project) session can be promoted into a CODE project with that
single session in it. This is a TRANSFORM, not a copy: the session keeps its
identity (id) and every artifact keyed by it — messages, tasks with their
steps/facts/attachments/trajectory/goal/E2S state, MCP mentions, terminal
history, work directories, review, frontend bookmarks — while its owner
changes and its on-disk state moves into the destination project's layout.

```
User clicks "Promote to project" (FolderOpen icon) on a CHAT SessionList row
  → Frontend: PromoteSessionDialog (name pre-filled with the session's name)
      → promoteSessionToProject(id, name) → RPC PromoteSessionToProject
        (action rendered ONLY when session.project_id == __no_project__;
         busy-gated from the row's derived status, same rule as fork)
  → Backend: FrontendAPI.PromoteSessionToProject(sessionID, projectName)
      ├─ Guards: store.LoadSession → owner == __no_project__;
      │   store.GetUnfinishedTask → nil (fork's exact rule)
      ├─ projectManager.CreateProject(name, "") — INTERNAL workspace
      ├─ stopSessionTerminal(id)   (PTY cwd sits inside the tree being moved;
      │   when a live PTY was stopped, the RPC emits session:<id>:terminal_exited —
      │   an explicit-stop exception to the terminal manager's silent rule,
      │   so the surviving xterm instance resurrects the shell in the promoted
      │   workspace instead of sitting frozen on the dead PTY)
      ├─ manager.EvictSession(id)  (close log/dump handles, purge trackers;
      │   refuses an active task or in-flight compaction; waits out any
      │   in-flight lazy restore so it cannot re-insert the session)
      ├─ manager.ReserveRestores(id) — parks NEW lazy restores for the whole
      │   evict → move → commit window; a parked GetSession restarts from
      │   scratch after the release, so it can never rebuild the session from
      │   the pre-commit store state or recreate the undo's source directory
      ├─ manager.MoveSessionStorage(id, __no_project__, dst) — two renames
      │   on one filesystem:
      │     projects/__no_project__/<sid>/        → projects/<dst>/<sid>/
      │     projects/<dst>/<sid>/workspace/       → projects/<dst>/Workspace/
      │   (missing source dir is not an error — a never-materialized session
      │    has nothing to move; a non-empty destination Workspace is refused)
      ├─ store.PromoteSessionToProject — ONE transaction:
      │   UPDATE sessions SET project_id = dst, archived = 0 (owner ==
      │   __no_project__ predicate doubles as the existence check) +
      │   rewrite persisted metadata path prefixes (image attachments)
      │   old session-dir/workspace → new, raw and JSON-escaped forms,
      │   longest prefix first; free message text is NOT rewritten
      └─ Best-effort tail: saved-session pointers swap (dst → session,
          __no_project__ → cleared) + fail-soft `git init` in the promoted
          Workspace (skipped when .git exists, Warn and continue on failure)
  → Frontend: useProjectSwitchState(project.id) — lands in the new CODE
      project with the promoted session active; the session's next lazy
      restore rebuilds the orchestrator WITHOUT NoProjectMode (derived from
      project_id) against the new workspace
```

Compensation: any failure inside the mutation core restores the prior state —
the inverse file move (`UndoMoveSessionStorage`) runs only when the forward
move completed, and the fresh project is deleted only once the files are
verifiably back home (the undo succeeded and the project tree demonstrably
holds no session directory — a failed in-move rollback looks the same to the
gate). When the undo fails, nothing is deleted: the fresh project row and its
directory stay in place for manual recovery and an Error names the paths — a
leftover project the user can see, never silently lost session files.

Invariants:
- The session's identity never changes; only `sessions.project_id` (and the
  archived flag, cleared) is rewritten, so every session-keyed artifact
  survives untouched.
- Machine-resolved path references (image attachment paths in message
  metadata) follow the files; historical message TEXT keeps its original
  absolute paths by design — the agent re-resolves stale paths on contact.
- `NoProjectMode` is never persisted, so flipping `project_id` alone restores
  the full CODE toolset at the next orchestrator build; the vector index for
  the new project comes up lazily on project activation.
- The promoted session lives and dies with its project (the sessions FK
  cascades on project deletion) — standard CODE semantics.
- Promotion is settled-only and CHAT-only; CODE sessions and busy sessions
  are refused fail-closed.

### Per-Session Terminal Lifetime

The terminal manager (`core/terminal.Manager`) owns at most one PTY per session ID. Switching the active session or project does not stop that PTY: the frontend keeps one xterm instance per session, and `StartTerminal(sessionID)` treats an already-active PTY as a successful reattach. Input, resize, output events, and command history remain session-keyed, so concurrent terminal sessions do not cross streams.

`StartTerminalInDir` is the explicit restart path: the requested working directory must be contained in the session workspace, then any existing PTY for that session is stopped and replaced. `StopTerminal` ends only the named session's PTY. Application shutdown calls `Manager.StopAll` through backend cleanup; terminal processes do not outlive the app.

Two flows stop a PTY whose session SURVIVES the stop — session promotion, and the send-time workspace bind on both its provisioned and adopted path (§ Session Execution Workspace Binding). In both, the session's xterm instance is keyed by the unchanged session ID and the terminal registry intentionally outlives project switches, so a silent stop would leave a frozen panel with no user-reachable restart. Both therefore emit `session:<id>:terminal_exited` right after `stopSessionTerminal` reports that a live PTY was stopped — the explicit-stop exception to the manager's silent rule — which arms the same lazy resurrection a natural shell exit uses: the shell respawns in the promoted or newly bound workspace on the session's next activation, scrollback preserved. A deletion's stop stays silent: the session and its panel are both going away.

### Session Export / Import (experimental)

Single-session transfer to a plain ZIP archive and back, gated fail-closed on `experimental.enabled` on every RPC. Decision record: [ADR-143](../decisions/143-session-export-import.md); RPC surface: [contracts/desktop-frontend.md](../contracts/desktop-frontend.md) (§ Session Transfer). Implementation: `backend/sessionexport/` (archive format + guards), `backend/session/export_source.go` / `backend/session/import_dest.go` (store reads/transactional write), `backend/review/persistence_transfer.go` (review buffer), `backend/frontend_api_session_transfer.go` + `desktop/session_transfer.go` (RPCs + native dialogs).

**Snapshot = fork parity + opt-in extras.** The archive always carries exactly the table set `ForkSession` copies — `session_messages`, `tasks` (+ `task_steps`, `task_facts`, `task_attachments`, `task_trajectory`, `task_goal_state`, `task_e2s_state`, `task_delegations`, `task_mcp_mentions`), `session_work_directories`, and the review clone — plus the session's on-disk `images/` store behind an opt-in checkbox (default on). `terminal_commands`, `session_bookmarks`, `prompt_suggestions`, and the DEBUG `dumps/` subtree (copied verbatim, never recompressed) are each opt-in, default off. `task_units` and `task_agent_mentions` never export. Message metadata carries no task-id references (enforced by a repository test — if a future persister writes one, import must grow a remap), which is what lets import mint fresh task ids while copying message rows verbatim, exactly like fork.

**Archive layout.** A ZIP: `manifest.json` (schema version with unknown-major refusal and higher-minor warning, app version, exported-at, source project name, session summary, per-table counts, options used), `session.json`, one JSON/JSONL file per table (`tasks.json` entries carry no steps — steps live only in `task_steps.jsonl`, correlated by source task id), and optional `images/` + `dumps/` subtrees mirrored byte-for-byte.

**The archive is untrusted input.** Open validates every entry before parsing: relative slash paths only (no traversal components, no NUL, no absolute path), regular files only (a symlink-mode entry refuses the whole archive fail-closed), per-entry/total/entry-count caps, declared-size lies caught by limit+1 reads and re-checked on the bytes actually decompressed — an entry must decompress to exactly its declared size and the running decompressed total must stay under the total cap, so the invariants hold even for an archive whose declared sizes lie. Platform-hostile names — filename characters the host cannot write (the full Win32 reserved set `<>:"|?*\` plus the C0 control bytes 0x00–0x1F on Windows), reserved DOS device names, trailing dots/spaces — are the RENAME class, not the refusal class: such a name stays contained on every platform, open warns that it will be renamed on import, and restore renames it instead of skipping. The restore runs two passes: legal entries restore byte-for-byte first with the historical overwrite semantics, then every entry dispatched to the Windows name authority (`windowsNameRules || !entryNamePlatformLegal(name)` — on a Windows host that is EVERY entry, because the sanitizer's rule set is broader than the open-time platform check: device names in non-final components, trailing dots/spaces) is rewritten by `sanitizeWindowsEntryName` component by component — forbidden characters (the full Win32 set) and C0 control bytes become `_`, trailing dots/spaces are truncated BEFORE the device-name check (so `CON ` cannot dodge it), a component whose stem before its first dot is a reserved device name (case-insensitive) gets the `_` prefix — and written under a collision-free name: a sanitized name occupied on the filesystem, by a legal entry's target or by an earlier rename takes the next `-N` suffix before its extension (`collisionSuffix`), so no entry and no pre-existing byte is silently overwritten or lost. Every rename lands in the import result's additive `renamed_files` report (`RenamedFile{original, restored, reason}` — archive-relative names, reason naming every rule that fired, collision included), capped like the warning channel — the first `MaxWarningsPerClass` entries verbatim, then one "... and N more renamed entries suppressed" summary appended to the warnings — for the same attacker-controlled-name reason; the two remaining skip classes — a component that sanitizes to empty (dots/spaces only; `.` and `..` themselves are refused as zip-slip) and a suffix search that outlives its cap — each warn, so no entry disappears silently. Without Windows rules (POSIX) such names import as ordinary files, byte-for-byte. Unknown top-level entries warn and are ignored. Before any insert, the snapshot validates fail-closed in three layers: payload JSON columns and timestamp columns — a malformed JSON payload or a malformed/missing timestamp on a column the readers scan back into `time.Time` (task, step, delegation, suggestion rows) refuses the import with an error naming the offending row (the same "never land a session its own loader cannot decode" rule as the JSON payloads; gracefully-read columns — session row, messages, the `task_*` JSON tables' `updated_at`, review buffer — parse only when non-empty); and row constraints — `validateSnapshotConstraints` refuses rows whose enum or identity columns would otherwise abort the transaction with a bare driver error: a `prompt_suggestions` kind/status outside its CHECK set, a repeated step_id within one task (the `(task_id, step_id)` key), and the review clone's identity rules (a second general comment, a second comment on one file, a repeated comment on one `(file, hunk)` pair, an unknown comment kind), each error naming the offending archive row. The one deliberate warnable: an out-of-range `review_state.status` warns and drops the review state (the comments still import) instead of failing the transaction. Payload JSON columns the readers decode into typed values (routing decision, plan, reflections, facts, attachments, trajectory/step JSON, goal state, E2S state, delegation specs) additionally decode into those exact reader types at import and refuse on error — `json.Valid` alone would admit wrong-typed payloads (`"plan": "x"`, `"routing_decision": []`) that commit and then hard-error their own loader (`LoadTaskState`/`LoadTrajectory`/`LoadE2SState`/`LoadDelegationSpecs`). Two fork-parity tables do NOT import: `session_work_directories` (an archive path would become a live tool-containment root on the target — the rows feed `sdktools.WithAllowedRoots` and the system prompt) and `task_mcp_mentions` (membership un-gates a `manual`-mode server) are skipped with a warning naming the count and re-established only through the target's own UI and `/`-mentions (ADR-084). The warning channel itself is capped per class (`sessionexport.WarningCollector`: the first 50 verbatim lines per class, then one "... and N more <class> warnings suppressed" summary) — entry names and rows are attacker-controlled, and the warnings travel into an RPC payload and a one-node-per-item dialog list. Image entries copy no-follow into the fresh session's store (per-entry failures warn; restore degrades to placeholders — the fork's image-copy rule).

**Import is a fresh identity.** One transaction inserts a new session row and mints fresh UUIDs for every task; `created_at`/`last_active_at` carry over, names are untouched, and re-importing the same archive produces a second independent copy. `in_progress` tasks normalize to `paused` (export is allowed for ANY session — the fork guard does not apply to a snapshot); `failed` stays failed (resume-after-failure is supported); an unknown status normalizes to `paused` with a warning, never an inert row no flow can resume or finish. `workspace_binding` rebinds to `{kind: local, workspace_path: <target project>}` — a source `managed_worktree` binding degrades to the same local binding, and a CHAT source imports as a project-bound session (the promotion direction). The target side mirrors the source: a No Project target is legal and stores NO binding (the empty-column CHAT shape of [session-worktrees.md](session-worktrees.md) — any source `local`/`managed_worktree` binding degrades to nil there; a local binding would fail closed in `NormalizeWorkspaceBinding`), with the workspace derived per-session rather than persisted; the import RPC creates it eagerly (`MkdirAllReal`, before the sessions-changed event) because the store-direct path bypasses `CreateSession`'s eager creation — fail-soft, since the session row is already committed and the next restore recreates the workspace. Bookmark `event_key`s of the `history-<rowId>` shape remap onto the fresh message row ids; an unmapped key is renamed under `history-unmapped-` (warned) rather than kept verbatim, so its stale numeric suffix can never alias an id this import mints, and every other key shape passes verbatim; prompt suggestions remap `task_id` (unknown refs drop with a warning). JSON columns the readers scan as non-null strings bind as `""` when absent — the shape `SaveTask` writes, never SQL NULL. The review buffer imports in the same transaction, regenerating comment row ids under the fresh session exactly like `CloneReviewTx`. File restore runs after the commit, and a whole-restore failure surfaces in the result's aggregated warnings, not only the log; the rename report (`renamed_files`, the Windows-hostile name class above) is additive wire data — logged at Info with its count and rendered by the import dialog's done phase, so the imported session's files stay findable under their new names.

**UI.** Export: the session row's hover action — in the session selector, and on every row (active and archived) of the flat CHAT session list (`SessionList`) → options dialog → `App.ExportSession`'s native save dialog (the `SaveMessageAsMarkdown` contract shape — default directory, `ResolveZipWritePath`'s `.zip` normalization guarantee, guarded write, `""` on cancel; ADR-143 §9). Import: the selector toolbar button and the project row's hover action → `App.PickSessionArchive` → inspect summary → target-project picker preselecting the name-matched project, else the invoking project when the import came from a project row, else inline `CreateProject` with the archive's name prefilled (ADR-143 §6; the prefill resolution — name match, caller prefill, create-new — runs exactly once per picked archive, so a projects-list refresh while the dialog is open cannot override a target the user already changed) → import; a failed attempt keeps the already-created project as the selected target so a retry imports into it instead of creating another one, and a failed archive pick offers re-picking. The review phase surfaces the archive's open warnings (platform-hostile entry names — flagged as "will be renamed on import" — and ignored unknown entries among them) plus a work-dirs note — the archive's work directories are not imported (the paths are machine-local and feed tool containment on the target), so the user re-adds the ones they need via Additional Work Directories. An import that returns warnings or a rename report holds the dialog open in the done phase until Close: the aggregated warnings render beside a "N entries restored with renaming" summary listing every `original → restored (reason)` pair, so the renamed files stay traceable; a clean result closes the dialog immediately. The CHAT list's header Import button skips that flow entirely: the dialog is fixed to the No Project target (`fixedProjectId` — no picker, no inline create, and the name-match preselect can never override the caller's target), importing straight into `__no_project__` under the no-binding rules above. The frontend selects the imported session — under its returned fresh id, No Project included — and the `sessions:changed` event re-reads the list. All surfaces hide while the gate is off, and the backend RPCs — including the export file-name helper — refuse even when called directly; the export and import dialogs themselves mount unconditionally — the gate gates the trigger, not the mount — so a live gate flip cannot unmount an open dialog mid-import.

### Session Persistence

Persisted in SQLite (`~/.c0wrk/database.db`) — schema defined in `backend/session/persistence.go` and `backend/project/persistence.go`. `backend/database.go` `OpenDatabase` opens ONE shared `*sql.DB` on the CGO-free `modernc.org/sqlite` driver (registered as `sqlite`) and hands the same handle to the session and project stores: WAL is enabled and confirmed at open, the pool is sized 8 open / 4 idle so read RPCs proceed beside a writer, and the per-connection `busy_timeout(5000)` / `foreign_keys(1)` pragmas ride the DSN so every pooled connection receives them. Hot-path event writes are additionally serialized through the single-writer `EventPersister`:

- `projects` — project roster (in `backend/project/persistence.go`)
- `project_ui_state` — project_id, saved_session_id, open_tabs (JSON), active_file, active_sdd, updated_at; stores per-project switch UI restoration state (the active SDD framework belongs to the Specs subsystem — see [specs.md](specs.md))
- `app_state` — key, value; app-level key-value state (in `backend/project/persistence.go`). Currently holds `last_active_project_id` (destination of the most recent `SwitchProject`, including `__no_project__`) for restart restore, and the manual-compaction EWMA forecast under `compaction_forecast` / `compaction_forecast:<model>`
- `sessions` — id, project_id, name, created_at, last_active_at (stored column, updated on explicit selection via `UpdateSessionActivity`), archived, pinned, total_input_tokens, total_output_tokens, model, family, fill_percent, plus `workspace_binding` (added by the additive migration in `backend/session/persistence_binding.go`, encoded/decoded by the helpers shared with the load and list queries). List queries expose the computed effective activity (§ Session Activity Semantics) as `SessionInfo.last_active_at` — the stored column is only a fallback there
- `session_messages` — id, session_id, role, content, reasoning_content, tool_calls, metadata (JSON), answer_id (durable final-answer identity — ADR-156), created_at
- `tasks` — id, session_id, original_request, routing_decision (JSON), plan (JSON), reflections (JSON), final_output, attempt_count, status, created_at, completed_at
- `task_steps` — step_id, task_id, summary, full_output, error_text, steps (JSON), created_at (PRIMARY KEY (task_id, step_id))
- `task_facts` — task_id, facts (JSON), updated_at
- `task_attachments` — task_id, attachments (JSON-marshaled `[]conductor.Attachment`), updated_at
- `task_trajectory` — task_id, steps (JSON), updated_at (persisted ReAct trajectory for resume)
- `task_mcp_mentions` — task_id, server_name (PRIMARY KEY (task_id, server_name), task FK ON DELETE CASCADE); additive migration, monotonic name union, ordered load, independent fork copies; task/session deletion cascades rows
- `task_agent_mentions` — task_id, agent_name (PRIMARY KEY (task_id, agent_name), task FK ON DELETE CASCADE); the subagents the task's LATEST request /-mentioned, replaced on every send to the task (a send without mentions clears it) and re-applied on resume; additive migration; NOT copied by fork and therefore not exported (forks only take finished tasks; an imported task resumes without the directive); task/session deletion cascades rows
- `task_goal_state` — task_id, goal_state (JSON), updated_at (goal-mode state for resume; see [goal-mode.md](goal-mode.md))
- `task_e2s_state` — task_id, e2s_state (JSON), updated_at (the E2S Σ plus bookkeeping, persisted after every applied state patch so an interrupted run resumes with the restored Σ; see [e2s.md](e2s.md))
- `task_delegations` — task_id, delegation_id, parent_id, depth, spec, created_at (PRIMARY KEY (task_id, delegation_id); durable delegation specs, merged with the unit ledger on resume for pre-ledger tasks)
- `task_units` — task_id, unit_id, namespace, kind, parent_id, depth, status, spec, steps (JSON), created_at, updated_at (PRIMARY KEY (task_id, namespace, unit_id); the durable per-unit recovery ledger of `core/units` — the namespace keeps a mainline ledger and an isolated one (the goal verifier) from colliding inside one task; see [ADR-048](../decisions/048-unified-recovery-ledger.md))
- `terminal_commands` — id, session_id, command, created_at
- `session_work_directories` — id, session_id, path, description, created_at (session-scoped additional work dirs; UNIQUE(session_id, path))
- `session_bookmarks` — id, session_id, event_key, title, created_at (chat-event bookmarks, UNIQUE per (session_id, event_key); `event_key` is the stable `groupMessages` DisplayItem key, so a bookmark maps back to its rendered chat item across history reloads)
- `prompt_suggestions` — id, session_id, task_id, kind (`next_task` | `goal_advance`), text, status (`active` | `accepted` | `dismissed` | `stale`), created_at (ADR-088 follow-up prompts; at most one active set per (session, kind); see [prompt-suggestions.md](prompt-suggestions.md))
- `answer_presentations` — session_id, answer_id (PRIMARY KEY (session_id, answer_id)), category, status (`generated` | `declined`), html, language, input_tokens, output_tokens, created_at, secondary_categories (ADR-154, re-keyed by ADR-156: the manual rich answer view; at most one row per (session, answer) — `SaveAnswerPresentation` atomically replaces it in a delete+insert transaction, so a Reformat overwrites and a same-second recency tie breaks on the fresh rowid; `LoadAnswerPresentations` serves the session's rows newest-first and `LoadAnswerPresentationByAnswerID` serves the artifact route; see [answer-presentation.md](answer-presentation.md))

Every `task_*` table carries `task_id … REFERENCES tasks(id) ON DELETE CASCADE`
and every session-scoped table carries `session_id … REFERENCES sessions(id) ON
DELETE CASCADE`, so a task or session deletion removes its dependent rows
(`foreign_keys(1)` is a per-connection pragma applied to the whole pool).

`SessionInfo.HasUnfinishedTask` is not a stored column — it is derived at query
time (`LoadSession`, `ListSessions`, `ListSessionsByProject`) via a correlated
`EXISTS` subquery over `tasks` with status `in_progress`, `paused` or `failed`
(the authoritative set `GetUnfinishedTask` defines; `ListSessions`/
`ListSessionsByProject` additionally fill `SessionInfo.UnfinishedTaskStatus`
with the latest such task's status via `unfinishedTaskStatusSQL`). The fork
guard (`ForkSession`) and the frontend fork-button disabled state consume it.

Blackboard state is reconstructed from `tasks` + `task_steps` + `task_facts` + `task_attachments` on resume (no dedicated `blackboard` column). Events are streamed via the Wails runtime and are NOT persisted to a standalone table — any event state that must survive restart is folded into `session_messages` or `tasks`/`task_steps` via `backend/session/event_persister.go`.

### SessionStore Interface

The `backend/session/persistence.go` defines the `SessionStore` interface:

| Method                                                       | Description                                                      |
| ------------------------------------------------------------ | ---------------------------------------------------------------- |
| `SaveSession(ctx, info)`                                     | Upsert session (INSERT OR REPLACE)                               |
| `BindSessionWorkspace(ctx, sessionID, projectID, binding)`   | The single sanctioned workspace-binding mutation, for a FRESH session only; the freshness guard is atomic in the UPDATE's WHERE (refusal: `ErrSessionNotFresh`) |
| `LoadSession(ctx, id)`                                       | Load session by ID (returns nil if not found)                    |
| `ListSessions(ctx)`                                          | List all sessions ordered by effective activity (§ Session Activity Semantics); archived rows included |
| `ListSessionsByProject(ctx, projectID)`                      | List sessions for a specific project (same ordering; archived rows included) |
| `DeleteSession(ctx, id)`                                     | Delete session and cascade messages                              |
| `ArchiveSession(ctx, id, archived)`                          | Set archived flag on session                                     |
| `PinSession(ctx, id, pinned)`                                | Set pinned flag on session                                       |
| `RenameSession(ctx, id, name)`                               | Update session name                                              |
| `UpdateSessionTokens(ctx, id, input, output, model, family, fillPercent)` | Update accumulated token counts, model info, and context-fill %  |
| `UpdateSessionActivity(ctx, id)`                             | Update last_active_at timestamp to now                           |
| `SaveMessage(ctx, msg)`                                      | Insert a new chat message                                        |
| `LoadMessages(ctx, sessionID)`                               | Load all messages for session (ordered by created_at) — used by history restore      |
| `LoadSessionHistory(ctx, sessionID)`                        | The session's full content history in ascending `(created_at, id)` order — every persisted row except the non-content activity roles (`thinking`, `step_done`) that the chat never renders. There is **no pagination** and **no numeric ceiling**: the caller loads the whole session in one call. DELIBERATE TRADE-OFF — the former default/max row limits (200/2000) were intentionally removed because the FULL set is required for plan-timeline restore, so the initial-load cost is deliberately unbounded |
| `DeleteMessages(ctx, sessionID)`                             | Delete all messages for session                                  |
| `ResolvePendingMessage(ctx, sessionID, role, matchField, matchValue, extra)` | Patch metadata of the most recent matching HITL message (tool_confirm/ask_user/step_limit/plan_review/goal_proposal/goal_suggestion) as resolved so it doesn't reappear as pending on reload. A missing match is a no-op, not an error — the two goal kinds are patched by the desktop resolvers, and the task-cancellation abandonment funnel patches the same five persisted kinds with `{resolved, stale}` (`tool_confirm`/`mcp_input` are transient: no durable row exists, so their abandonment is broadcast-only) |
| `ReplaceStepTodoUpdate(ctx, sessionID, stepID, msg)` | Replace the persisted `step_todo_update` message for `stepID`: every existing row for the same `(session, step_id)` is deleted and `msg` is inserted as a fresh row (new id / `created_at`, so the checklist takes the latest update's stream position instead of being pinned to the first). Rows are matched on `metadata.step_id` in Go (an empty `stepID` is a standalone checklist — all such updates collapse onto one row). The replace is **atomic** — the SELECT, the DELETEs and the INSERT run in one transaction, so a failed INSERT never leaves the step with no row. The Conductor emits one after every tool call, so this bounds `session_messages` growth at one row per step |
| `SaveTerminalCommand(ctx, sessionID, command)`               | Save terminal command to history                                 |
| `LoadTerminalCommands(ctx, sessionID, limit)`                | Load most recent terminal commands                               |
| `SaveSessionWorkDir(ctx, sessionID, rec)`                    | Insert a session-scoped work directory record                    |
| `ListSessionWorkDirs(ctx, sessionID)`                        | List session-scoped work directories                             |
| `UpdateSessionWorkDirDescription(ctx, sessionID, id, description)` | Update a work directory's description                      |
| `DeleteSessionWorkDir(ctx, sessionID, id)`                   | Delete a session-scoped work directory                           |
| `SaveBookmark(ctx, b)`                                       | Insert a chat-event bookmark (`SessionBookmark`), UNIQUE per `(session_id, event_key)` so one event is bookmarked once per session; returns the stored row |
| `ListBookmarks(ctx, sessionID)`                              | List a session's bookmarks oldest-first (`created_at ASC, id ASC`); an empty non-nil slice when none |
| `DeleteBookmark(ctx, sessionID, id)`                         | Delete one bookmark                                            |
| `RenameBookmark(ctx, sessionID, id, title)`                  | Retitle one bookmark                                           |
| `SavePromptSuggestions(ctx, suggs)`                          | Replace the active prompt-suggestion set of one `(session, kind)` atomically — previous active rows become `stale`, the new rows come in (ADR-088); returns the stored rows |
| `ListPromptSuggestions(ctx, sessionID)`                      | List the session's ACTIVE suggestion set (both kinds), newest generation first and insertion order within a generation |
| `SetPromptSuggestionStatus(ctx, id, status)`                 | Move one suggestion between `active`/`accepted`/`dismissed`/`stale` |
| `Close()`                                                    | Close the store (no-op for SQLite, lifecycle managed externally) |

### Conversation History

The orchestrator maintains an in-memory conversation history (`conversationHistory`)
that accumulates one user/assistant pair per exchange, without truncation:

- Updated centrally for EVERY terminal outcome of `HandleMessage` (via a
  `recordConversationOutcome` defer): success, partial success, clarification,
  failure (`[Task failed before completion: …]` note), and cancellation
  (`[Task was cancelled before completion]` note). `Orchestrator.Resume`
  (interrupted-task resume) appends the assistant-side outcome the same way.
- When the assistant output contains tool-call syntax printed as text (failure-mode
  detected by `agent.DetectToolCallSyntaxInContent` — e.g. `` ```bash_exec ``
  typed as prose, or a leaked JSON tool call such as `{"answer": "..."}` / `{"name":
  "...", "arguments": {...}}` typed instead of a `tool_use` block), the history records a
  `[Task failed before completion: task ended in failure-mode: model printed
  tool-call syntax as text instead of using tool_use blocks]` note instead of
  the hallucinated text. This ensures future routing/planning sees an honest
  failure, not the stuck-model artifact.
- A failed attempt retried with the same message (continuation fallback)
  replaces the failed pair instead of duplicating the user message.
- History sent to Router for context-aware classification (last
  `router.history_window` messages, default 10).
- Planning runs inside the Conductor: under ADR-012 the Conductor plans via
  `declare_plan` in its ReAct loop, consuming exactly the history injected
  into the Conductor (next bullet).
- History sent to the Conductor: `HandleMessage` and `Resume` inject the last
  `ConductorHistoryWindow` messages (default 20) into the Conductor's
  ContextManager as prior conversation (via the ContextManager's
  `SetPriorConversation` capability), so the LLM sees the dialogue context
  leading up to the current message. Without this, a follow-up like
  "implement variant a" has no referent. Both paths drop the failed exchange
  for the same request first (`dropFailedExchangeTail`), so a retried request
  never appears twice with a failure note in between; goal turns apply the
  same window without the drop.

On lazy session restore (`getOrRestoreSession`), the history is reconstructed
from the message store via `convertChatMessagesToLLM` to match what the live
session saw: user rows are re-preprocessed (`@file` → `fileref://`),
consecutive assistant rows (per-step `assistant_done` + final `task_complete`)
collapse to the most recent one, and `error`/`task_cancelled` rows become the
same assistant notes the orchestrator records live. The continuation anchor
(`lastCompletedTaskID`) is restored from the task store (`GetLatestTaskID`) so
the next message takes the continuation path after a backend restart.

### Auto Title Generation

When the first message is received for a session with the default auto-generated name:

- Backend calls LLM to generate session title from user message
- Emits `session_renamed` event
- Frontend updates session list

### LLM Dump Files (DEBUG mode)

When the global log level is set to `DEBUG`, the session manager creates LLM dump
files for all LLM calls within the session (names carry the configured
session_artifacts codec extension — see § Compressed Session Artifacts; the
default zstd form shown):

```
~/.c0wrk/projects/<projectID>/<sessionID>/dumps/
├── session_<id>_llm_dump.jsonl.zst   ← router, reflector, title gen, ToolJudge
└── steps/
    └── step_<stepID>.jsonl.zst       ← executor step (initial + retries append to same file)
```

Each dump file contains full, untruncated request/response pairs for every LLM
call, serialized as `dumpEntry` records (`ts`, `direction`, `data`, `error`). No
sampling or truncation is applied. Records are JSONL lines regardless of the
codec; a compressed file is read with the matching decoder (`zstd -dc`,
`gzip -dc`) followed by plain line reading.

The session-level file (`session_<id>_llm_dump.jsonl` + codec extension) is
written via `agent.NewDumpCaller` wrapping the main `llm.Router`. Per-step files are
created lazily by `StepDumpTracker` which manages file handles through the
orchestrator lifecycle and closes them all on session deletion or application
shutdown.

Dump file creation is controlled by `Manager.logLevel`. When not `DEBUG`:
`dumpFile` and `stepDumpTracker` are nil, and no files are created.

Cross-cutting LLM calls that don't pass through the per-step `CallerForStep`
pipeline (title generation, ToolJudge) receive the dump writer via
`context.Context` using `agent.WithDumpWriter(ctx, w)` (backed by an
unexported key type in `fl1nt/agent/context.go`; read back with
`agent.DumpWriterFromContext`). The writers are injected at
the call sites: `SendMessage` for title generation and
`backend/judge.go` for ToolJudge. Both receive the session's own
appendcodec wrapper (`Session.DumpWriter()`, an `io.Writer` view of the shared
per-path writer) — the caller never closes it: the codec footer belongs to the
session's close chain, and concurrent writes serialize on the wrapper's
mutex.

### Compressed Session Artifacts

The append-only session artifacts — the session log
`logs/session_<id>.log`, the session-level LLM dump and the per-step dumps
(the fixed scope above) — are written through
`github.com/v0lka/fl1nt/appendcodec` under the
`session_artifacts.compression` config section ([ADR-121](../decisions/121-session-artifact-compression.md)):

```
session_artifacts:
  compression:
    algorithm: "none" | "gzip" | "zstd"   # default zstd
    zstd_window_log: 10..27               # default 25 (32 MiB window); inert for non-zstd
```

Rules (enforced in `Manager.openSessionArtifact`, the one funnel for the
session log and the session-level dump; the tracker path adds rule 5):

1. **The codec is part of the file name**: `none` → `""`, `gzip` → `.gz`,
   `zstd` → `.zst` (`config.SessionArtifactExtension`; unknown names map to
   `""` so a stray value can never invent a path). Extensions are appended
   only by the central path helpers (`SessionLogPathFor` / `SessionDumpPathFor`).
2. **Open = probe + sniff + continue.** Candidates are probed in the fixed
   order `[plain, .gz, .zst]` (`config.SessionArtifactAlgorithmsInProbeOrder`);
   the first EXISTING file is sniffed (`appendcodec.DetectMagic` — refuses
   symlinks/non-regular files) and continued with its own codec. An empty
   existing file adopts its extension's codec. No candidate → the file is
   created under the configured algorithm's extension. A config flip never
   rewrites history: a session's artifacts are created once and continued
   forever in their birth codec.
3. **Fail-soft refusals disable, never fall back.** A sniff/open failure
   (planted symlink, non-regular file) warns and disables the artifact — it
   never falls through to creating the configured path, which would bypass the
   link. `appendcodec.OpenAppend` re-verifies the magic from the SAME
   descriptor it appends through (TOCTOU-safe) and refuses a mismatch.
4. **Writes are durable on return.** Every completed record is flushed before
   its `Write` returns, so a compressed artifact is always a decodable prefix
   on disk (live tail works; a crash before `Close` loses nothing already
   acknowledged). One writer object per path is c0wrk caller policy:
   `Session.DumpWriter()` hands every consumer a view of the same shared
   wrapper whose mutex serializes concurrent writes, and `openSessionArtifact`
   never issues a second `OpenAppend` for a live path. The appendcodec
   contract underneath: a same-process reopen of a live compressed path
   JOINS the one live encoder (refcounted handles — the codec footer and the
   advisory lock are released by the last `Close`), a different codec on the
   live path is refused (`ErrMagicMismatch`), and a cross-process conflict is
   refused (`ErrLocked`); plain (`CodecNone`) paths keep the pre-appendcodec
   fan-out semantics (no lock, no shared encoder — only the sniff guard).
   A file CONTINUED
   after an unclean crash is `[broken frame][new frames]`: a straight
   third-party decode stops at the broken frame (the frames completed before
   the crash stream out; `zstd -dc` exits 1 on the checksum mismatch and
   skips everything appended after the restart), and the appended tail is
   recovered by splitting the file at the frame magic that begins the
   appended section (`28 b5 2f fd` per zstd frame, `1f 8b` per gzip member)
   and decoding the parts separately.
5. **Per-step dumps follow the configured codec**: step files are new files at
   execution time, so the sniff-continue rule is reserved for artifacts that
   already exist at session open; `WithCodec`/`WithCodecWindowLog` carry the
   config values, and a mismatch at the exact path is still refused by the
   same-descriptor magic check.
6. **Config plumbing mirrors the section**: load-time normalization is
   fail-soft (unset → defaults via `ApplyDefaults`; invalid values → one
   warning + reset per knob), save-time validation is fail-closed
   (`validateSessionArtifactsForSave`); the window is validated even under
   non-zstd algorithms so the persisted shape stays canonical.

Migration of pre-compression plain artifacts is a manual operator step with
no shipped tooling: the app never rewrites existing artifacts, old plain
files are fully supported residents, and an operator who wants compression
on them converts them by hand with the standard CLIs (`zstd`/`gzip` produce
exactly the on-disk shape the app writes).

### Link-Safe Creation of Session File Artifacts

Session file artifacts (logs, LLM/step dumps, temp dirs, No-Project workspaces)
are created link-safe (`backend/session/manager.go`, via
`fl1nt/safeio`): directories as chains of REAL directories
(`safeio.MkdirAllReal`, or `safeio.MkdirAllRealWithin` with the agent dir —
not the session dir — as the containment boundary), the final file component
opened `O_NOFOLLOW` (`safeio.OpenFileNoFollow`) in `Manager.createSessionLogger`,
`openDumpArtifacts`, `getOrRestoreSession`, `CreateSessionFromDraft`. An
escaping planted symlink is refused and the operation
degrades (or aborts) — it never redirects output out of `~/.c0wrk`. There is
no Windows equivalent for `O_NOFOLLOW` (tempered by symlink creation requiring
elevated rights). In-tree links and a symlinked agent dir itself resolve as
operator intent (the boundary is the fully resolved root).

## Invariants

- One Orchestrator per session: `CreateSession` builds it eagerly via the factory; lazy creation applies only to the restart/restore path (`getOrRestoreSession`, on first access after a restart)
- `DeleteSession` cancels any running task, removes the in-memory session and cleans up the entire per-session
  directory (`~/.c0wrk/projects/__no_project__/<id>/`) for No Project
  sessions. The session temp directory is always cleaned up regardless —
  including a read-only residue the stock `os.RemoveAll` refuses
  (`internal/fsutil.RemoveAll`, § Session Archival's purge primitive).
  A managed session's tree is released first (join task → stop terminal →
  recheck-dirty release with explicit confirmation; see § Session Execution
  Workspace Binding), and deletion never resurrects: `Manager.DeleteSession`
  refuses sessions that are not live in memory instead of restoring them.
  Archival keeps the per-session CHAT workspace and removes only the
  SessionDir artifacts (§ Session Archival) — the two gestures stay crisp.
- Task-owned MCP server names accumulate monotonically in durable state and survive restart; legacy state is empty, fork copies are independent and task/session deletion cascades mention rows
- Every send/resume prepares durable MCP intent and one current mode snapshot — projected through the session's chat/code context — before task work, including the plan/delegate auto-resume wave; `ErrMCPAuthorizationState` preserves the task for retry without memory or fresh-task fallback
- Session state survives app restart (SQLite persistence)
- Project switch session restore order is deterministic: valid (non-archived) saved session for destination project, otherwise latest non-archived destination session, otherwise new destination session. Archived sessions are never auto-selected — a saved selection pointing at one resolves to empty and falls through to the latest-live fallback
- Destination project switch state always persists the resolved `saved_session_id` in `project_ui_state` when project persistence is wired
- `SwitchProject` persists the destination project id (including `__no_project__`) as `last_active_project_id` in `app_state` (best-effort, never aborts the switch); `GetLastActiveProjectID` exposes it for restart restore
- `SaveProjectActiveSession` writes ONLY `saved_session_id` (inserting a row with empty tabs when missing): previously persisted `open_tabs`/`active_file` always survive a session-only selection change
- Session activity for ordering and restore is the effective activity: the newest persisted chat message or terminal command, computed at query time and exposed as `SessionInfo.last_active_at`, falling back to the stored `last_active_at`, then `created_at`; the stored column and its `UpdateSessionActivity` write path are unchanged
- The session list RPCs never filter archived sessions; every auto-selection path (backend fallback resolution, frontend restore) skips archived rows itself — an archived session is never auto-selected, even when it carries the freshest activity
- The session list is refreshed by CONTENT, not by id list: `sessionStore.setSessions` no-ops only when the incoming rows are shallow-equal to the current ones (every field except the live `active` overlay, which no consumer reads). A reload that returns the same sessions still applies refreshed fields — notably `unfinished_task_status`/`has_unfinished_task`, which are the DB FALLBACK for the sidebar status dot and `isSessionBusy`. An id-only dedupe silently dropped such refreshes, leaving the sidebar's failure dot (and the busy flag) stale until an app restart
- **One live mechanism drives every session-status dot.** The sidebar session row, the live-sessions radar badge, and its dropdown rows all derive their colour from ONE function, `deriveSessionStatus` (`lib/activeSessions.ts`) — priority pending > failed > active > paused > idle over `(taskActive, paused, hasPendingHITL, archived, unfinishedStatus)`. `unfinishedStatus` is the EFFECTIVE unfinished-task status: the live overlay `chatStore.unfinishedTaskStatus[sessionId]` when present, else the DB snapshot's `unfinished_task_status` (`effectiveUnfinishedStatus`). Lifecycle events write the overlay — `task_complete`/`task_cancelled`/`error`/`CancelUnfinishedTask` → `''`, `task_failed_resumable` → `'failed'`, `session_paused` → `'paused'`, and any activation via `setTaskActive(true)` pins it to `''` (a running session supersedes a stale DB status). Both DB snapshots (`sessionStore.sessions` for the sidebar, `activeSessionsStore.sessions` for the radar) are FALLBACKS only, consulted when chatStore holds no live knowledge of the session (a webview reload); the switch-time runtime reconcile re-seeds the overlay from the authoritative status, using the EXACT persisted value reported by `SessionRuntimeStatus.unfinished_task_status` (so an orphaned `in_progress` stays green rather than collapsing to `failed`, keeping a visited session consistent with an unvisited sibling). Consequently EVERY dot repaints live, without a list refresh, and the sidebar and radar can never disagree. The superseded per-store mirror `sessionStore.setUnfinishedTask` was removed.
- **Task lifecycle refreshes every surface's session LIST, not just its dot.** Dot colour repaints live from the overlay (invariant above), but list membership, ordering (`last_active_at`), and the DB-snapshot fallback fields (`unfinished_task_status`, `has_unfinished_task`) move only when the list is re-read. The desktop emitter therefore mirrors every task lifecycle transition — `task_started`, `task_complete`, `task_cancelled`, `error`, `task_failed_resumable`, `session_paused`, `session_resumed` — into the global `sessions:changed` push through the event batcher's immediate-flush class (`buildUIEmitFunc`). `task_started` is emitted exactly once per activation at `SendMessage`'s single activation point (covering the fresh, goal, E2S, and continue-interrupted dispatches); the resume path announces itself via `task_resumed` + `session_resumed` and deliberately does NOT also emit `task_started`, so each transition yields exactly ONE push and the session-scoped stream is never doubled. Every surface's existing debounced re-reads (`useSessionLoader` 250 ms trailing debounce, `useActiveSessionsRefresh` 500 ms funnel into one shared `ListAllSessions`) converge within ≤500ms of a start/finish/pause/resume in ANY surface instead of waiting for the 30s safety poll.
- **"Busy" = any non-idle derived status.** Both the row's Fork guard (`SessionListItem`) and the non-render `isSessionBusy` used by archive/delete confirmation treat `active`/`paused`/`failed` **and** `pending` as busy: a task blocked on a HITL prompt is still running (`taskActive` true, DB task `in_progress`), so Fork would be server-rejected and archiving/deleting it would cancel live work.
- An optimistic fresh/nudge send or resume pins the live overlay to `''` via `setTaskActive(true)`; if the send/resume RPC is rejected, the caller restores the captured pre-send overlay value — passing `undefined` (the pre-send key was absent) DELETES the entry so the DB snapshot drives again, rather than fabricating a defined `''` that would mask a real unfinished task.
- Every session-activating flow (list pick, New Session, fork, implicit create on send/paste/attach/terminal) persists `saved_session_id` immediately (`sessionStore.selectSession` → `SaveProjectActiveSession`, fire-and-forget, keyed under the session's owning project id); restore paths apply the persisted value via `setActiveSessionId` and never echo it back to the backend
- In a CODE project, the New Session gesture eagerly creates a plain LOCAL session (ADR-091): one fast RPC, the row + in-memory session exist from the gesture onward, and an abandoned click leaves an empty local session exactly like CHAT mode. A managed worktree is NEVER provisioned by the gesture — the workspace belongs to the FIRST SEND, which carries the pending choice as SendMessage's `workspace` argument (a null choice sends as the local session it already is). Provisioning/adoption failures reject the send before any state is touched, leaving the session fresh and the choice armed for a corrected resend
- The session workspace is chosen once per fresh session: while the active session is FRESH (confirmed-empty transcript, no task) the toolbar selector is interactive (`local` / `branch…`); once the window closes (a persisted row, a task) it renders the pinned `local`/branch read-only, mirroring the immutable `WorkspaceBinding`. Frontend-only error cards of a rejected first send never close the window (the backend wrote nothing), so the selector stays armed alongside the re-armed choice
- The pending choice is transient (`sessionWorkspaceStore`): keyed per fresh session, dropped when its session is deleted, cleared by the consuming send's success teardown, and re-armed by the send-path catch on a bind refusal — it never persists across restarts (an un-sent choice has no durable meaning; the session row itself is local until the send)
- Startup restores the exact last active context: `useProjectLoader` reopens the `last_active_project_id` from `app_state` when the project still exists (including `__no_project__` → CHAT), otherwise falls back to the most recently active real project (CODE-first), then to the Create Project dialog; No Project is never auto-selected by the fallback, and a failed restore RPC never blocks startup
- User messages are persisted after the authoritative dispatch, not on receive: the `is_nudge` flag is written only once the live-send/fresh classification is known, and a rejected send (pause window, goal gate, attachment gate) never reaches the store
- Archived sessions are read-only history: `ErrSessionArchived` is the session-manager choke point's refusal for `SendMessage`, `ResumeTask` and `CompactSessionContext` until the session is unarchived. The same choke point rejects all three with a "session … is being deleted" error once `session.deleting` is set, so a teardown racing the compaction flow's auto-resume launches no ghost task
- Archiving a session that is running or has an unfinished task first joins and settles the running task, discards the unfinished task, and tears the session down to the database row: memory eviction, blackboard/file-tracker/PTY teardown, and the SessionDir artifact purge (workspace kept — § Session Archival, ADR-169 D6). The task goroutine join is bounded by `stopTimeout` exactly like deletion's; a session whose task cannot settle within the budget is still archived and evicted, with the join timeout warned
- An archived session is fully recoverable from the database: the row survives with `archived=1` and unarchive is the flag flip; artifact directories are recreated lazily on the next open or send, a managed tree from its pinned branch (with the recreation warning), and the CHAT `workspace/` survives on disk untouched across the whole cycle
- The legacy archive cleanup is opt-in (ADR-170, amending ADR-169 D7): the sweep NEVER runs at startup — a pure status scan (`GetLegacyArchiveMigrationStatus`, counting archived rows with artifacts present, live/in-memory rows skipped) drives a startup consent modal, and only the explicit `RunLegacyArchiveMigration` RPC (single-flight, idempotent, fail-soft per session) brings pre-ADR-169 archived rows to the current semantics; a dirty/locked tree is never touched and stays with a visible note per cleanup run, and the "don't show again" dismissal is frontend-persisted (the backend never consults it). A run with per-session failures raises a persisted frontend `attention` flag that stops the startup re-offer — the status-bar badge re-opens the report instead, and only a clean re-run or a dismissal lowers it (§ Legacy Archive Migration)
- Task state is checkpointed on each step completion (enables resume)
- Cancellation is cooperative (executor checks context at each iteration)
- An unfinished `in_progress` or `failed` task is continued by the next user
  message via `tryContinueInterruptedTask`: the message is appended as a
  user-nudge turn to the prior trajectory and `orchestrator.Resume` is invoked
  with **no re-routing, no new task, and no new conversation-history pair**
  (task ID preserved). A `paused` unfinished task takes the nudge-resume
  router instead (§ Session Pause / Resume / Nudge), and a goal or E2S request
  abandons the unfinished task rather than continuing it. Explicit
  `CancelUnfinishedTask` is the only path that closes it and lets the
  following message start fresh.
- `orchestrator.Resume` reconstructs the full prior trajectory (`resumeSteps`)
  and seeds it into both the ContextManager (`StepSeedable.SeedSteps`) and the
  Executor (`WithResumeSteps`): the step counter continues from
  `len(resumeSteps)+1` and the full trajectory syncs to the (persisted)
  TrajectoryStore on every step. A routing decision and a plan are **optional**
  — routing is reused if persisted (otherwise `general` domain), and a plan-less
  task runs the Conductor's standalone checklist. Exception: a task whose
  original run never got past routing (no persisted routing decision AND no
  execution state — the shape a fresh send leaves when the router's LLM call
  fails, e.g. a network error) is **re-classified on resume**. The session layer
  arms the one-shot `RequestResumeReroute` before `Resume` (in `ResumeTask` and
  in the nudge-resume path `tryContinueInterruptedTask`, only when `routing ==
  nil`, the loaded trajectory is empty, and no plan was persisted), and `Resume`
  re-runs the routing stage against the task's original request instead of
  defaulting to `general`. A task that WAS routed (or that has any execution
  state) keeps its decision — a resume never re-routes a continuation; the
  cancel/abandon paths drop an armed request (`clearResumeRequests`).
- Under ADR-012 the router's `needs_clarification` flag is ignored — the
  Conductor handles clarification itself via the `ask_user` tool, so a
  router clarification decision never short-circuits the pipeline or closes
  a task on its own.
- The Cancel button on the resume prompt is a hard discard: it persists
  cancellation on the unfinished task without launching the orchestrator. It
  emits no terminal event, so the frontend clears the stale live-session state
  itself (`chatStore.setUnfinishedTaskStatus(id, '')` +
  `activeSessionsStore.clearUnfinishedTask(id)`) — otherwise the session would
  keep showing on the active-sessions radar as a failed entry.
- Every cancellation path (CancelTask, mid-task ctx-cancel, resume-cancel)
  persists the task status as `cancelled` — never `completed` — so the
  persisted status always reflects the real outcome.
- Task outcome persistence follows the typed execution status
  (`conductor.ExecutionStatus` → `core.persistTaskOutcome`):
  `success` → `completed`; `partial` → left `in_progress` (resumable);
  `failed`/`aborted` → `failed` (resumable); `cancelled` → handled by the
  session manager's cancellation paths.
- **Continuation reactivation is a commit-point side effect.** A continuation
  (`HandleMessage` with a `TaskID`) flips its anchor task back to
  `in_progress` (`ReactivateTask`) only once the continuation has actually
  committed to executing — after routing succeeded (normal path) or the goal
  loop is entered (goal path; `core.reactivateContinuationTask`). A failure
  BEFORE that point (blackboard restore, routing error) leaves the anchor's
  prior terminal status intact, so the manager's fresh-workflow fallback
  (`Manager.shouldRetryContinuationFresh`) cannot orphan a reactivated row.
  `ErrMCPAuthorizationState` is always excluded from this fallback: durable
  authorization preparation failures preserve the anchor for retry, regardless
  of whether it was completed, paused or failed before the send.
  The guard classifies the failed attempt via a pre-send snapshot of the
  anchor's status: a terminal anchor that turns up unfinished after the
  attempt was reactivated by this send's own execution and failed mid-flight
  (no fresh retry — the resumable banner covers it), while an anchor that
  was already unfinished when the send began (a `lastCompletedTaskID`
  restored without a status check, pointing at a failed task whose resume
  path fell back on a restore error) retries fresh — the banner would
  dead-end on the same restore error, and the stale sweep below cancels the
  leftover row once the fresh run succeeds. This fixes the bug where a
  routing failure on a continuation reactivated the anchor and the fallback's
  fresh task left the anchor `in_progress` forever, pinning
  `has_unfinished_task=true` and re-injecting the "Task failed / Resume"
  banner after every restart over an otherwise completed session.
- **A successful completion sweeps stale unfinished rows.**
  `Manager.emitTaskComplete` on `success=true` cancels any leftover
  unfinished (`in_progress`/`paused`/`failed`) task rows in the session other
  than the just-completed task and resolves their persisted
  `task_failed_resumable` banners (`Manager.sweepStaleUnfinishedTasks`).
  Such rows are stale by construction — a session runs one task at a time
  and a fresh task starts only when nothing is unfinished — so this heals
  legacy databases already carrying orphaned rows. The sweep never runs on
  degraded completions, where the resumable banner is legitimate, and is
  skipped when the result carries no persistable blackboard (no completed
  task ID to shield from cancellation — an unfinished row may belong to the
  just-completed task, whose completion write raced). It is best-effort: the
  lookup returns one unfinished row at a time, so an older orphan sitting
  behind the just-completed task's own unfinished row stays for the next
  successful completion to cancel.
- Session forking deep-copies all dependent rows (messages, tasks and their
  steps/facts/attachments/trajectory/goal state/E2S state/delegations/MCP
  mentions, terminal commands, work directories, and review data —
  `task_goal_state` preserves the forked task's goal history and
  `task_e2s_state` its Σ snapshot) with freshly generated identifiers in a
  single atomic transaction, so the fork shares no rows with the original;
  `task_units`, `task_agent_mentions`, `session_bookmarks`,
  `prompt_suggestions` and `answer_presentations` stay with the source. A fork with any unfinished (`in_progress`, `paused` or `failed`)
  task is rejected by `FrontendAPI.ForkSession` (backend guard) and the
  frontend fork button is disabled preemptively via `has_unfinished_task`
  plus the live active status.
- `task_complete` carries the typed success contract (`success`,
  `completion`, `failed_steps`). A degraded completion (`success=false`) is
  always followed by `task_failed_resumable` or a `service` warning — never
  delivered as a silent visual success (`Manager.emitTaskComplete`).
- **A zero-progress resume reports honestly.** `Orchestrator.Resume` sets
  `HandleResult.NewSteps` on the plain Conductor path (final trajectory
  length minus the seeded checkpoint, nudge-only seeds excluded) and on the
  E2S path (applied state patches beyond the resumed checkpoint — only Σ
  survives a turn boundary, so an applied patch is E2S's unit of durable
  progress); both resume entry points (`ResumeTask`'s goroutine and the
  message-driven `tryContinueInterruptedTask`) run
  `Manager.markZeroProgressResume` on the result: a plain-task resume seeded
  with a checkpoint that degraded with `NewSteps == 0` and an EMPTY output
  gets its `Output` rewritten to a truthful no-progress notice before
  `emitTaskComplete`, so the persisted assistant row never reads as the
  empty-output `[Task completed]` placeholder over a run that did nothing.
  The rewrite is scoped to the empty output precisely: a degraded result
  that already carries output (the E2S step-limit / spin-stop notices, a
  partial's error text) keeps it — overwriting a path-specific notice would
  destroy information, and for the terminal spin-stop verdict it would
  contradict "cannot be resumed" with "resume again". A non-terminal goal
  takes the goal loop, which leaves `NewSteps` unset, and the guard skips
  it; the step-budget arithmetic makes a genuine zero-progress partial
  unreachable in practice — the guard is the visible regression tripwire,
  not an expected state.
- Recovery is ledger-driven: every execution unit (plan step, subagent,
  goal-verification delegate) has one durable record in the task's unit ledger
  (`core/units`); the `conductorLauncher` is its single writer and `Resume`
  settles every non-terminal **mainline** unit uniformly (paused → relaunch
  seeded, not-started/running/**interrupted** → relaunch fresh, terminal →
  replay), reconciling each ledger status against the blackboard outcome and any
  stored checkpoint first. An interrupted unit is never dropped. A unit recorded
  in an isolated context's namespace (the goal verifier's) is **not** relaunched
  by that funnel — the loop that owns it re-derives the pass — so an isolated
  outcome can never land on the live task blackboard and the isolated work is
  never duplicated.
  See [ADR-048](../decisions/048-unified-recovery-ledger.md).
- `GetSessionRuntimeStatus(sessionID)` exposes `{active,
  has_unfinished_task, unfinished_task_id?, unfinished_task_status?, paused,
  compacting, compaction_availability?, activity?, streaming, work_units?}`
  (`?` = `omitempty`, absent when empty); the frontend calls it after
  every history load to reconcile UI state (running/paused flags, resume banner,
  stale step_limit prompts, work units) instead of defaulting to idle.
  `compaction_availability` is the per-strategy manual-compaction prediction
  for the session's current conversation history, and it FAILS OPEN on the
  wire: the field is OMITTED entirely (never marshalled as JSON null — a nil
  slice carries `omitempty`) whenever the session or its orchestrator is not
  in memory, and the frontend validator admits absent/undefined/null/array
  alike (null and absent fail OPEN the same way). A status poll for a
  not-in-memory session is therefore a valid "no prediction" answer, not a
  shape rejection that would reduce the whole runtime reconcile to "unknown".
  `work_units` is the durable ledger snapshot for the session's resumable task
  (`[{step_id, kind?, status, parent_id?}]`, `status` a durable unit status);
  before returning it, an in-flight unit (`pending`/`running`) on a task that is
  **not** executing and is **not** cooperatively paused is explicitly settled
  `interrupted` (a transient `work_unit_settled` event plus a column-scoped
  conditional ledger write that touches only the status column, so it can never
  drop a checkpoint another writer set and racing pollers settle once) — a
  `paused` unit is a resumable checkpoint and is left untouched, a paused
  TASK settles nothing (its untouched tail units are exactly what `Resume`
  runs), a live task never settles, and container kinds (`task`,
  `goal_verification`) are excluded entirely (not relaunchable work, and the
  frontend has no block for them). The settle is idempotent. The reconcile maps
  this snapshot onto the replayed paused/interrupted delegate & plan-step chat
  blocks (`reconcileWorkUnits` + `groupMessages`' work-unit overlay) AND onto the
  execution plan panel (`planStore.applyWorkUnitStatuses`) so an abandoned unit
  never stays a misleading `running` block in either view; a live
  `subagent_launch`/`plan_step_start` for the same `step_id` clears the overlay
  entry, a live `work_unit_settled` outranks a snapshot read before it, and a
  snapshot that is ABSENT is treated as "no data" (leaving the overlay alone)
  rather than "no units". The `activity` /
  `streaming` fields are the backend-tracked live snapshot (emitter
  `activityState`): `activity` is the last user-facing phase label
  ("Thinking...", "Routing request...", ...) and `streaming` reports an open
  assistant stream. The reconcile uses them to replace a session's frozen
  activity label and clear stale streaming text after a session/project switch
  — events emitted while no frontend listener existed must not leave the UI
  showing "Routing request..." over a ReAct loop that long moved past it, nor a
  frozen partial answer from a stream that already finished in the background.
  A stale-snapshot guard bounds the reverse race: when a live event updates the
  activity label or streaming text after the frontend read the status snapshot
  (the event subscription mounts before the RPC resolves), the reconcile keeps
  the live label/stream and skips only that application; the running/paused
  flags and prompt resolution still come from the snapshot, which stays
  authoritative for them.
- `GetSessionTokens(sessionID)` overlays the live emitter token snapshot
  (used/max context-window tokens, fresh fill percent, model) over the
  persisted session row when the session is in memory, so the status bar's
  context-fill badge survives a switch back to a running session.
- Per-step context-fill badges (`stepContextFill`) are keyed by session then
  step id and survive session switches (A→B→A); `plan_generated` invalidates
  the session's fills because plan step ids are reused by every new plan in
  the same session.
- Clipboard paste resolves image → copied file URLs → plain text; platform probe failures fall through, while a present image remains authoritative even when vision support rejects it.
- Picker and native-drop paths share `useStageAttachments`; native `files:dropped` supplies filesystem paths while HTML5 drag/drop is limited to overlay state and navigation suppression.
- One PTY is active per session ID; session/project switches preserve it, `StartTerminal` reattaches, and only explicit stop/restart or application shutdown terminates it.
- A `plan_review_ready` event (emitted by `declare_plan` await_approval) is persisted to `session_messages` (role `plan_review`) so it reappears in history after a restart; the pending plan approval is also surfaced via `GetPendingActions` (`desktop/pending_actions.go` `PlanApprovals`)
- Goal-mode rows are content rows: every event→role mapping in `backend/session/event_persister.go` lands a row the frontend's history load re-renders — the proposal and suggestion pending cards (roles `goal_proposal` / `goal_suggestion`, patched resolved by the desktop resolvers), the goal-state snapshots (role `goal_status`), the verdict cards (role `goal_verdict` — `met`, `not_met` and `blocked` alike, ADR-161 D5) and the phase-marker timeline (role `goal_phase` — `derivation_started` … `goal_resumed`, ADR-161 D6); only `goal_progress` stays transient. The import's known-role vocabulary (`backend/session/import_dest.go` `knownMessageRoles`) names every one of them, so an archive carrying them imports verbatim with no unknown-role warning, and a role the persister does not map falls through to `event_unknown` with a logged schema-drift warning rather than a silent drop.
- Plan files live at `~/.c0wrk/projects/<pid>/<sid>/plans/` (written by `declare_plan`); previous plan files are not deleted when the Conductor revises (request_changes) or abandons
- `DeleteSession` closes all per-step dump files via `Orchestrator.Cleanup()` before closing the session-level log and dump files
- An existing session artifact (session log, session dump, per-step dump) always continues its own codec: opens probe the candidate extensions, sniff the first existing file's magic and append in kind — a config flip never rewrites history, and every acknowledged record is a decodable prefix on disk ([ADR-121](../decisions/121-session-artifact-compression.md))
- `Shutdown` marks shutdown before cancellation, waits for every live task goroutine — joined through `session.done`, a handle that outlives the session's `active` flip: a deactivated session's goroutine is still running its completion epilogue (agent metrics, prompt suggestions, the completion-persistence check and the stale-task sweep — store lookups), so `deactivateSessionTask` keeps the handle and the goroutine itself releases it on exit (`releaseTaskGoroutine`); clearing it at the flip let `Shutdown` return with the tail in flight, racing the store close ("sql: database is closed"). Pinned by `TestDeactivateSessionTask_KeepsDoneUntilGoroutineExits` and `TestManager_Shutdown_JoinsDeactivatedTaskGoroutine`. Then it converts every still-`in_progress` active task to a persisted `paused` checkpoint; already failed/completed tasks retain their terminal state. Before that, after cancelling its context, it joins manager-owned background goroutines (async ignore-resolver builds, deferred session temp-dir removals, best-effort title generation) via the background tracker and stops the persistence worker of every blackboard the manager built or restored — both bounded by one shared `stopTimeout` budget, with late spawn attempts refused so callers fall back or skip the work. It also closes all per-step dump files for every session via `Orchestrator.Cleanup()` before closing session resources.
- Pending attachments are flushed into the blackboard exactly once on `SendMessage`: the session manager snapshots and clears `session.pendingAttachments`, then passes them via `HandleOptions.PendingAttachments` (both HandleMessage calls in `SendMessage` receive the same snapshot)

## Configuration

| Parameter                          | Default                | Description                 |
| ---------------------------------- | ---------------------- | --------------------------- |
| `ConductorHistoryWindow` (internal default) | 20                     | Conversation history window injected into the Conductor context (`OrchestratorConfig`, applied when 0) |
| Database path                      | `~/.c0wrk/database.db` | SQLite file location        |
| `session_artifacts.compression.algorithm` | `zstd`                 | Codec of the append-only session artifacts (session log + LLM/step dumps): `none` \| `gzip` \| `zstd`; closed enum — invalid values warn + reset at load, refused at save; existing files keep their birth codec ([ADR-121](../decisions/121-session-artifact-compression.md)) |
| `session_artifacts.compression.zstd_window_log` | 25                     | log2 of the zstd window (2^N back-reference history), 10..27; memory scales linearly (decoder ~1×, encoder ~2× window); validated even under non-zstd algorithms |

## Extension Points

- **SessionStore interface**: replace SQLite with a different backend by implementing all methods in `backend/session/persistence.go`
- **Auto-title generation**: customize the LLM prompt or model used for title generation in `backend/session/title.go`
- **Preprocessing pipeline**: add custom message transforms (e.g., additional filter types) before orchestrator invocation in `FrontendAPI.SendMessage()`
- **Event persistence**: `EventPersister` is a concrete struct over the `SessionStore` interface — an alternative storage backend plugs in through `SessionStore`; the persisted-vs-transient event classification lives in `backend/session/event_persister.go`
- **Session metadata enrichment**: add custom fields to `SessionInfo` and populate them in `Manager.CreateSessionFromDraft` (the single commit point behind both `Manager.CreateSession` and the managed fork)
- **File coherence strategy**: replace `FileCoherenceTracker` in `backend/session/file_coherence.go` with an alternative conflict detection implementation (must satisfy `FileCoherenceChecker` interface from `github.com/v0lka/fl1nt/tools/coherence.go`)

## Related Specs

- [tool-system/mcp-gateway.md](tool-system/mcp-gateway.md) — durable task selections and current-mode authorization before resume waves
- [../decisions/084-per-capability-chat-code-activation-modes.md](../decisions/084-per-capability-chat-code-activation-modes.md) — per-capability chat/code activation modes resolved at each task entry
- [../decisions/077-explicit-mcp-server-mentions.md](../decisions/077-explicit-mcp-server-mentions.md) — task-wide MCP mentions (superseded by ADR-084 for the mode model; mention durability unchanged)
- [../domains/capabilities.md](capabilities.md) — cross-kind capability semantics
- [../contracts/backend-core.md](../contracts/backend-core.md) — synchronous task-intent persistence contract and retry-preserving errors
- [orchestration/README.md](orchestration/README.md) — orchestration cycle
- [memory/blackboard.md](memory/blackboard.md) — blackboard persistence
- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — session RPC methods
- [../contracts/event-catalog.md](../contracts/event-catalog.md) — task lifecycle events
- [prompt-suggestions.md](prompt-suggestions.md) — proactive chat-input follow-ups generated after task outcomes `full`/`partial`; they consume this domain's `is_nudge` stamp and the task-finish outcome gate
- [../decisions/030-session-context-restore.md](../decisions/030-session-context-restore.md) — saved-first restore, effective-activity semantics, archived exclusion, last-context startup restore
- [../decisions/095-chat-file-reference-path-semantics.md](../decisions/095-chat-file-reference-path-semantics.md) — `fileref://` URI emission: GOOS-independent drive/UNC detection, canonical forward-slash forms, no migration
- [../decisions/121-session-artifact-compression.md](../decisions/121-session-artifact-compression.md) — compressed session artifacts: config codec + per-file magic sniffing, zstd default, xz excluded (no streaming Flush)
