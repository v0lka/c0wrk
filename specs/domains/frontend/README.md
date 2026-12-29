# Frontend

## Purpose

React 19 application providing the user interface for c0wrk: chat interaction, plan visualization, file viewing, and workspace management. Communicates with the Go backend through the `src/api/runtime.ts` transport seam: Wails IPC in the desktop webview; in a browser tab served by the web-access sidecar, `POST /api/rpc` + a WebSocket carrying the same event stream ([ADR-101](../../decisions/101-browser-web-access.md)) — identical behavior in both transports (see [loading-states.md](loading-states.md)).

## Key Files

- `frontend/src/App.tsx` — root component
- `frontend/src/stores/` — Zustand state management (49 stores; catalog in [stores.md](stores.md))
- `frontend/src/hooks/` — custom React hooks (event handlers, data loading)
- `frontend/src/api/` — backend RPC wrapper layer
- `frontend/src/lib/` — utilities (fuzzyMatch, parseReferences, markdown config + local image resolution, local file link detection, CodeMirror extensions, the UI-scale geometry helper `cursorMenuPosition`, and the `@floating-ui/dom` zoom compensation `floatingUiZoom`)
- `frontend/src/components/` — UI component tree
- `frontend/src/types/` — TypeScript type definitions
- `frontend/src/index.css` — design tokens (Tailwind v4 @theme), the `height: 100%` base-sizing chain, and the zoom-corrected `--ui-vh` primitive

## Core Types

```typescript
// SessionInfo — session metadata from backend
interface SessionInfo {
  id: string
  project_id: string
  name: string
  created_at: string
  last_active_at: string
  archived: boolean
  pinned: boolean
  active: boolean
  total_input_tokens: number
  total_output_tokens: number
  model: string
  family: string
  has_unfinished_task: boolean
  unfinished_task_status?: string   // "failed" | "in_progress" | "paused" | "" (list queries only)
  workspace_binding?: WorkspaceBinding  // immutable execution workspace (ADR-080); absent on CHAT sessions
}

// WorkspaceBinding — the execution workspace a CODE session is pinned to at creation
interface WorkspaceBinding {
  kind: 'local' | 'managed_worktree'
  workspace_path: string
  worktree_name?: string   // managed only
  branch?: string          // managed only: pinned at creation, not live HEAD
}

// ProjectInfo — project metadata from backend
interface ProjectInfo {
  id: string
  name: string
  workspace_path: string
  is_external: boolean
  is_no_project: boolean
  archived: boolean          // ADR-169 D1: read-only project; flag flip is the whole unarchive
  created_at: string
  last_active_at: string
}

// ProjectSwitchState — persisted per-project UI switch state
interface ProjectSwitchState {
  project_id: string
  saved_session_id: string
  open_tabs: string[]
  active_file: string
  updated_at: string
}

// FileEntry — file tree entry from backend
interface FileEntry {
  name: string
  path: string
  is_dir: boolean
  icon?: string
  icon_color?: string
  hidden?: boolean
  gitignored?: boolean
}
```

Note: Wails auto-generates TypeScript types from Go structs using snake_case JSON field names. Git status is stored separately in `fileTreeStore.gitStatus` (a `Record<string, GitStatusEntry>` keyed by absolute path), not as a field on each file entry. The frontend `ProjectInfo` mirror omits the Go payload's `research_pins` field: pinned research documents and hypothesis cards reach the UI through the research status payload (`researchStore.pinnedResearch`/`pinnedHypotheses`) and pinned papers through the library payload (`paperStore.pinned`).

## Stack

- React 19 + TypeScript ~5.7
- Vite 6 (build tool)
- Tailwind CSS v4 (utility-first styling)
- Zustand 5 (state management)
- shadcn/ui + Radix UI (component primitives)
- lucide-react (icons)
- CodeMirror 6 (file viewer + chat input editor, with Markdown mode and custom extensions)
- react-pdf 11 (`pdfjs-dist` engine) — PDF rendering in the viewer's document tab ([file-viewer.md](file-viewer.md))
- @silurus/ooxml + @silurus/ooxml-opendocument (Rust/WASM canvas engine) — Office Open XML and OpenDocument document tabs ([file-viewer.md](file-viewer.md))
- iwork-preview — embedded QuickLook preview-PDF extraction for the iWork document tab ([file-viewer.md](file-viewer.md))
- react-markdown 10 + remark/rehype plugins (markdown rendering)
- highlight.js 11 (syntax highlighting in rendered messages)
- Mermaid 11 (lazy-loaded diagrams), sanitized with DOMPurify 3 in `MermaidBlock`
- xterm.js 6 (`@xterm/xterm` + `@xterm/addon-fit`) — embedded terminal
- @tanstack/react-virtual 3 — virtualized lists (the viewer's Git History page)
- diff 9 (`diffWords`) — character-level diffs in `lib/diffParser.ts`
- hast-util-sanitize 5 — the paper HTML sanitize schema in `lib/paperHtmlSanitize.ts`

## Layout

Three-column panel layout (no router, single-page app). The file viewer can be pinned as the classic in-flow third column or unpinned as an overlay above the chat; unpinned floating mode is the default.

```
┌──────────────────────────────────────────────────────────────────┐
│  Sidebar (persisted) │  Main Chat Area  │  File Viewer           │
│  collapsible→40px    │                  │  pinned: docked column │
│                      │                  │  unpinned: chat overlay│
│                      │                  │  (collapses→40px rail) │
│  ┌─────────────┐  │  ┌────────────┐  │  ┌─────────────────────┐ │
│  │ Project sel │  │  │ Pinned msg │  │  │ Tab bar             │ │
│  │ Session sel │  │  │ Message    │  │  │ File content        │ │
│  │ Workspace   │  │  │ list       │  │  │ (syntax highlight   │ │
│  │             │  │  │            │  │  │  or diff view)      │ │
│  │             │  │  │ Activity   │  │  │                     │ │
│  │             │  │  │ indicator  │  │  │                     │ │
│  │             │  │  ├────────────┤  │  │                     │ │
│  │             │  │  │ Chat input │  │  │                     │ │
│  └─────────────┘  │  └────────────┘  │  └─────────────────────┘ │
└──────────────────────────────────────────────────────────────────┘
```

Resize handles (`components/ResizeHandle.tsx`, `w-1` = 0.25rem ⇒ 3.5px at the 14px root) sit between in-flow panels and on the floating viewer's left edge. Sidebar width/collapse, viewer width/collapse, and viewer pin preference persist through Zustand `persist`/localStorage; both widths are clamped in layout px — the sidebar to `SIDEBAR_MIN` 180 … `SIDEBAR_MAX` 500 (`uiStore.setSidebarWidth`), the viewer to `VIEWER_MIN` 250 … `VIEWER_MAX` 900 — and a collapsed panel renders at `COLLAPSED_WIDTH` 40. The unpinned expanded viewer is a right-aligned absolute overlay over the chat, auto-collapses when the pointer lands outside it or when keyboard focus leaves it (an outside `focusin` collapses only after the viewer itself held focus — Radix portal menus restore focus to their trigger a tick after an item's `onSelect` opened a file, and that focus-restore must not dismiss the freshly opened viewer; while a mounted modal Radix Dialog layer is seen the collapse is suspended — the layer is classified before every viewer heuristic (the full-screen overlay covers the panel's own region, so even a backdrop click landing over the viewer is a dialog event; popper portals spawned from inside the dialog belong to the layer; and `data-state="closed"` nodes still count while Radix animates the layer out), its events never recede the viewer, and unmounting the focused dialog content drops focus onto the document root, consumed once as a transient artefact rather than a focus exit — so a modal opened from inside the viewer, e.g. the Git History context menu's tag/hard-reset/branch-picker dialogs, keeps the panel under it alive; a dialog opened from outside has already collapsed the viewer via the opening outside interaction), and leaves a 40px in-flow rail for reopening; pinning keeps it as a permanently docked, resizable column. Collapsing unmounts the viewer content (the slim rail replaces it), so the reading position does not live in the DOM: `CodeMirrorFileViewer`/`MarkdownPreviewPane` save a per-file session-scope reading position into `fileViewerStore.scrollPositions` on unmount/tab re-target and restore it on the next mount/activation (`restoreScrollTop` scales the offset when the file changed in between; `highlightLine`'s open-at-line scroll runs after and wins), mirroring the chat's `ChatScrollManager`/`chatStore.scrollPositions` reading positions — the same file re-opened from the rail continues where reading stopped instead of jumping to the top. The viewer's tab strip is a horizontally scrolled, scrollbar-less row (`FileViewerTabBar`) that always follows the ACTIVE tab: activation rarely touches the strip itself (a chat/file-tree link, the all-files dropdown, a restored project, or a re-expanded viewer remounting the bar), and a freshly opened tab is appended past the right edge, so the reveal is keyed on `activeFile` rather than on a strip click — it also runs on mount, which is what re-reveals the active tab when a collapsed viewer is expanded again. The reveal writes the minimal `scrollLeft` delta that unclips the tab (nothing when it is already fully visible, so the strip never re-centres or jumps), computed against the scroller's own rect rather than `scrollIntoView`, which could drag ancestor scroll containers; the measured rects are VISUAL px while `scrollLeft`/`clientWidth` are LAYOUT px, so the delta is divided by the UI zoom factor first (the [ui-scale](ui-scale.md) coordinate model) and the target arithmetic lives in the pure `lib/tabStripScroll.revealSpanLeft`. A vertical wheel over the strip is remapped onto horizontal scrolling through a non-passive native listener (React 19's delegated `wheel` is passive, so `preventDefault` would be ignored). A middle-click (`auxclick`, `button === 1`) on a viewer tab closes that tab without activating it — browser-style semantics via the same `closeFile` path as the per-tab close button; the event is `preventDefault`-ed so the webview's autoscroll/selection does not kick in.

Above the main row sits the optional **workspace tab bar** (`components/layout/TabBar.tsx`): the outermost context layer of the shell, rendered only while the EFFECTIVE tabs flag is on — the persisted `uiStore.tabsEnabled` preference (Settings → Appearance, default off) ANDed with the transport gate by `selectEffectiveTabsEnabled` (`!webTransport && tabsEnabled`), so a page served by the web-access sidecar reads as tabs-off without ever writing the desktop preference ([ADR-101](../../decisions/101-browser-web-access.md)). The bar carries tab-scoped affordances — «+», close, and, while the strip overflows its viewport, the scroll-chevron pair that reveals one tab per click — while the sidebar header's Settings gear is unconditional in both flag states, [ADR-093](../../decisions/093-sidebar-gear-unconditional.md). The layer itself always lives — with the flag off it runs its "exactly one tab" special case as an invisible live mirror of the workspace, and the shell is byte-identical to the pre-tab UI. Every tab activation travels the single engine path (`lib/tabEngine`, snapshot/restore over the eight validated v2 slices of `lib/tabSnapshot.ts` `TabUIState`); the model, invariants, and edge handling live in [tabs.md](tabs.md).

The native desktop window separately persists validated width, height, and maximized state in `~/.c0wrk/window_state.json`. Frontend resize events debounce `PersistWindowBounds`; desktop shutdown performs a final best-effort save, and the next process launch uses valid stored dimensions (falling back to defaults for missing, malformed, or below-minimum values).

### Sidebar header

The header row (`components/layout/SidebarHeader.tsx`) is an `@container` holding, in order: the collapse button, a spacer, the live-sessions indicator, the CHAT/CODE segmented toggle, a spacer, the keyboard-shortcuts help button (circled question, opens the F1 modal — see [keyboard-help.md](keyboard-help.md)), and the Settings gear.

The CHAT/CODE segmented toggle:
- **CHAT**: switches to No Project (pseudo-project with semantic_search disabled, per-session workspaces)
- **CODE**: switches to `lastRealProjectId` when it is still LIVE (archived targets are never candidates — the backend refuses a switch into an archived project, ADR-169 D5), otherwise the most recently active live real project (`pickMostRecentRealProject`, the startup picker's shared resolver); with no LIVE real project in the list it opens the Create Project dialog instead of switching
- The toggle is hidden when no projects are loaded yet

### Project selector

`components/layout/ProjectSelector.tsx` is the header's project dropdown. Live (non-archived) real projects render as the plain rows; archived ones live in their own **Archived** section (ADR-169 D1) — a `CollapsibleSectionHeader` with the search-filtered count, COLLAPSED by default (`useCollapsibleSections`, the session selector's pattern; an active search force-expands it so matches stay reachable, and a search hiding every archived row hides the section whole). A search input (`MenuSearchInput`) appears once the list holds 5+ real projects and filters both lists. Every row carries the hover action overlay (`ItemAction`s): Import (experimental), Rename, **Archive/Unarchive** and Delete. Archiving arms `ProjectArchiveConfirmDialog` — the honest destructive copy stating the loss inventory (each session's images/dumps/step dumps/logs, the managed worktrees, the vector index) and the survivors (database history, the internal `Workspace/` or external checkout, per-session chat workspaces); unarchiving is the flag flip and never asks. Both gestures run through `hooks/useProjectArchiveActions.ts` — the `ArchiveProject` toggle RPC, the store delta, the `runtime_error` toast on failure (the worktree release gate's refusal surfaces verbatim), and — after unarchiving the project the user is looking at — the idempotent reconcile switch that re-establishes the backend's active marker plus the gesture's own session-list re-read and apply (repopulation is guaranteed by the gesture, not left to the `sessions:changed` debounce racing the switch chain). Clicking a row ALWAYS dispatches `switchProjectWithState`, archived rows included (the backend refuses the switch into an archived project with its own `project_archived` toast — the never-short-circuit invariant). `useProjectLoader` subscribes to `project:archived` and applies the `{id, archived}` delta to the project store, and its startup pickers (`pickStartupRestoreTarget`/`pickMostRecentRealProject`) skip archived projects.

### Live-sessions indicator

`components/layout/ActiveSessionsIndicator.tsx` is the global cross-project Radar button: a `Radar` glyph carrying the `ActiveSessionsBadge` dot cluster — one overlapping `size-2` dot per aggregated flag in the fixed order error (`bg-destructive`) → attention (`bg-warning`) → active (`bg-success`) → paused (`bg-muted-foreground`), anchored bottom-right with a `ring-background` ring. The button is `disabled` while nothing is live (`flags.anyLive`).

- **Pure consumer.** The component reads `activeSessionsStore` and never mounts the loader: `useActiveSessionsRefresh` lives at the App root (`App.tsx`) so the snapshot stays fresh while the sidebar — and therefore the indicator — is collapsed or unmounted. Opening the dropdown additionally calls `refreshNow()` and `sweepPendingActions()`.
- **Rows.** `sortedLiveRows` (`lib/activeSessions.ts`) folds the DB snapshot with the live flags (`deriveLiveSessionFlags` → `mergePendingOverride`) and lists every live session across ALL projects, urgent-first (`pending`/`failed` via `URGENT_STATUSES`), then `last_active_at` descending. The content is `min-w-80 max-w-[26.67rem]` and unvirtualized. A row whose session carries the `scheduled_task_id` marker uses `ScheduledSessionGlyph` in `ActiveSessionRow`. Like `SessionListItem` (including archived rows) and the [tray](../tray.md), it reads `SessionInfo.scheduled_task_recurring` directly: true means Repeat, false or absent means Clock. Neither project switches nor task deletion change the glyph; no task lookup is needed.
- **Navigation.** A row's `onSelect` preventDefaults; `handleSelect` switches project first through `useProjectSwitchState` when the session lives in another one, then calls `selectSession(id, project_id)`, and closes the dropdown only on success — a failed switch leaves the list open to retry.
- **Layout fit.** The button carries `hidden @min-[264px]:inline-flex`: below 264px of header CONTENT-box width (sidebar width − 17px for `px-2` + border) it leaves layout entirely, so the header stays intact at the 180px sidebar minimum. The threshold stays ≤264px because the 288px default sidebar width yields only 271px of queryable content box.
- **Shared aggregation.** The same chain (`deriveLiveSessionFlags`, `mergePendingOverride`, `aggregateBadgeFlags`, `SESSION_DOT_CLASSES`/`SESSION_DOT_TITLES`) paints the session selector's `BranchActivityDot`.

### Workspace panel

The sidebar body's lower region is `components/layout/WorkspacePanel.tsx`, a `SegmentedControl` over up to four panels selected by `uiStore.workspaceTabByProject`. The FIRST slot is mutually exclusive on the repository check: **Git** (`git`, `GitPanel`) in a git repository, **Explorer** (`explorer`, `FileTreePanel`) otherwise. The remaining slots render only while their gate is on — **Search** (`semantics`, `VectorStorePanel`) on `indexingEnabled` (`useIndexingSettings`), **Research** (`research`, `ResearchPanel`) on `researchEnabled` and **Specs** (`specs`, `SpecsPanel`) on `specsEnabled` AND a recognised SDD framework (both gates from `useSidebarPacks`, the Settings → General sidebar surface gates, [ADR-115](../../decisions/115-sidebar-pack-gates-reconcile-and-serialization.md); the detection half is [ADR-126](../../decisions/126-sdd-framework-dsl.md) — no detected framework means no Specs tab, and until a project's first answer lands the tab stays visible because unknown is not absent). A remembered tab value with no trigger in the current layout is remapped inline for the render (`effectiveTab` falls back to the first slot) and corrected in the store by an effect. `BranchPicker` mounts at this level so the chat toolbar's session-draft entry can open it from any workspace tab. CHAT mode renders a vertically resizable `ChatSidebarSplit` instead (flat session list above the explorer, ratio persisted as `uiStore.chatSessionListRatio`): the flat list (`components/layout/SessionList.tsx`) renders the active sessions, then the same collapsible SCHEDULED section as the CODE selector (the project's — here No Project's — scheduled tasks, expanded by default with a plain-button header in the flat styling, the same `ScheduledTaskRow` rows and Pin/Unpin·Rename·Delete actions, the click opening the task's detail view), then the collapsed-by-default Archived group.

### Main chat area

`components/chat/ChatArea.tsx` composes the middle column inside a `ScrollProvider`: `groupMessages` builds the `DisplayItem` tree and `stabilizeDisplayItems` preserves the identity of unchanged items so memoized blocks skip re-rendering; `ChatScrollManager` (keyed by `activeSessionId`, so it remounts per session) owns the smart auto-scroll contract and the per-session reading position; `ChatMessageRenderer` renders the items with `stickyUserMessages` (the pinned, collapsible last user message), `lastTurnActive`, `trailingContent` and `trailingFooter={<ActivityIndicator />}`. Below the transcript one `ErrorBoundary` wraps `ExecutionPanels` (the collapsible plan view, or the `ExecutionStatePanel` that REPLACES it for an E2S session — [../e2s.md](../e2s.md)), `BlackboardPanel` and `BookmarksPanel`; a second `ErrorBoundary` (reset on session/input-mode/archived/project-archived change) wraps the input shell — `ChatInput`, `ArchivedBanner` for a read-only archived session, or `ArchivedProjectBanner` when the ACTIVE project is archived (ADR-169 D5: the project banner takes priority over the session-level one, since restoring the project is the actionable gesture; the input shell is gone entirely, so the read-only session has no send surface — a racing send that still reaches the backend surfaces its typed `project is archived` refusal through the transcript error card). `ArchivedProjectBanner` renders in `ChatAreaPlaceholder`'s empty-session AND null-session branches too (ADR-169 D5 gates the read-only project with or without a selected session — the null-session branch's `isArchived` is always false, so only the project-level banner can apply there). With no active session, or no content and no streaming text, `ChatAreaPlaceholder` renders instead (carrying the history-in-flight state — [loading-states.md](loading-states.md)). `useTaskFlagRestore` restores `taskActive` independently of history loading, and bookmarks load per active session. The display-item pipeline, the sticky/pinned message rules and the auto-scroll threshold live in [rendering.md](rendering.md). Goal mode adds its own timeline to that stream: the shared `hooks/events/goalHandlers.ts` (subscribed by `useGoalEvents` for the active session and by `useBackgroundSessionWatcher` for every other live session) turns each `goal_phase` event into a persistent `goal_phase` marker row and each `goal_verdict` — `met` included — into a `goal_verdict` card, both with the backend's deterministic ids so the reloaded rows merge with the live ones; `splitTurnWork` pins both kinds outside the collapsible work blocks, `GoalPhaseMarker` / `GoalVerdictBlock` render them, and the verifier's pass rebuilds as one pinned `subagent` block (`goal_verification`) with its steps inside. A met goal therefore shows its "Met" verdict card with the work block collapsed — the former "Goal met" status notice is gone ([ADR-161](../../decisions/161-guaranteed-verifier-verdict-and-phase-markers.md)).

### Chat input

Chat input uses a CodeMirror 6 editor in Markdown mode (`@codemirror/lang-markdown`), providing syntax highlighting for Markdown constructs (headings, bold, italic, code, links) and kind-colored reference token decorations through the `referenceHighlighter` `StateField` (`lib/cmReferenceHighlighter.ts`): `/agent:` → `cm-ref-agent` (highlight), `/mcp:` → `cm-ref-mcp` (info), `/skill:` and a plain `/name` → `cm-ref-skill` (success), `@file` → `cm-ref-file` (info) — the same kind→color mapping the autocomplete rows and the chat chips use. Autocomplete is powered by `@codemirror/autocomplete` with two custom `CompletionSource` functions (`createChatAutocomplete` registers `override: [slashSource, fileSource]`): typing `/` at a word boundary triggers the fuzzy-filtered mention list — FOUR labelled sections, **Commands** (rank 0: the ADR-096 user commands plus the built-in `/goal`, which `visibleBuiltInCommands` hides whenever a visible catalog entry shadows the plain spelling), **Subagents** (1), **MCP Servers** (2) and **Skills** (3), every colliding name offered in its collision-qualified spelling (the applied text gains an `agent: ` / `skill: ` / `mcp: ` / `command: ` marker after the typed `/`) — and `@` triggers workspace file/directory suggestions. Open file viewer tabs are boosted to the top of file completions. On send, the `/`-refs are partitioned by kind into `activeSkills`, `activeAgents` and `activeMCPServers` (`lib/parseReferences.ts` → `sendMessage` args 3/4/5) and file refs are converted to `fileref://` URIs by the core preprocessor (see `core/message_preprocess.go`). An `@file` ref accepts an optional line anchor in GitHub-canonical forms — `#L20`, `#L20-36`, `#L20-L36`, or legacy bare-number `#20-36`; the anchor survives into the `fileref://` URI and positions the viewer on open. Paths containing spaces use the single-quoted form `@'my file.go'` — the canonical insert of the `@`-autocomplete and of the file viewer's "Add to chat" action (anchor allowed after the closing quote or inside it); the legacy backslash-escaped form `@my\ file.go` remains recognized. The `/` completion is session-kind-aware: it filters the three MENTION sections (Subagents, MCP Servers, Skills) through the active session's chat/code capability context — a capability `disabled` in that context is not offered, and a `manual`-in-context MCP server carries the "MCP server — mention to enable" detail (that wording is MCP-only: a subagent or skill row keeps its description in both modes); the Commands section carries no capability modes and is never kind-filtered (see [capabilities.md](../capabilities.md)).

The `/`-ref grammar is one contract implemented twice: the frontend extraction (`REF_BOUNDARY_SPACE_SOURCE`/`SLASH_REF_SOURCE` in `frontend/src/lib/parseReferences.ts`, shared with display parsing) and the Go preprocessor scanner (`isRefBoundarySpace` and the mention scanner in `core/message_preprocess.go`) implement the same grammar — the Go ASCII boundary set `[ \t\n\r\f]` rather than JavaScript's wider `\s`; names of ASCII word characters/hyphens; a collision-qualified `agent:`/`skill:`/`mcp:` marker tolerating zero or one space/tab after its colon; and a complete name that ends at a boundary or EOF with no backtracking into a shorter name or a plain marker (the TS side asserts EOF with `(?![\s\S])` because `$` also matches before a final Unicode line separator, which Go does not treat as a boundary). Grammar tests pin both sides — `parseReferences.test.ts` asserts the Go-compatible boundary set, whole qualified names, and no-backtracking finds; `message_preprocess_test.go` asserts the same boundary and qualified cases on the strip path — and a grammar change to one side lands together with the other.

Undo/redo in the chat input is layout-independent: `Ctrl+Z` (undo), `Ctrl+Shift+Z` / `Ctrl+Y` (redo) — `Cmd` replacing `Ctrl` on macOS, where the fallback additionally provides `Cmd+Y` = redo (the named history redo chord there is `Cmd+Shift+Z`) — always drive the editor's history regardless of the active keyboard layout. CodeMirror resolves a keydown in three layers: key-name bindings for `historyKeymap`'s `Mod-z` / `Mod-y` derived from `event.key`, which follows the ACTIVE layout (with a non-Latin layout active, Cyrillic `Ctrl+Z` arrives as `key='я'` and no key-name binding fires); an else-if physical fallback mapping `event.keyCode` onto a QWERTY key name and re-resolving the chord (how mac `Cmd+Shift+Z` still redoes on a Cyrillic layout); and, for every keydown no binding consumed, each keymap's `any` fallback. `createChatKeymap` (`frontend/src/lib/cmChatKeymap.ts`, the only `any`-carrying keymap of the chat extension set built in `frontend/src/lib/cmChatExtensions.ts`) recognizes the history chords in that last layer: it matches the lowercased `event.key` character FIRST — the same layout-following signal the key-name layer resolves bindings from, so a chord recomputes into the same action (on QWERTZ the printed-`y`-on-physical-`KeyZ` chord `Ctrl+Y` is redo and never undo) — and falls back to the layout-independent physical key (`event.code`) for layouts that print neither Z nor Y at all (Cyrillic `я`/`н`). A recognized chord is consumed exactly once — `any` returns true even when the history command no-ops on an empty stack, mirroring `historyKeymap`'s own bindings whose `preventDefault` defaults to true — so the physical-keyCode layer never re-interprets the same keydown as the opposite chord. Only the history chords are intercepted: AltGr (`Ctrl+Alt`) and IME composition never match, and an unrecognized keydown returns false so the remaining bindings and native behavior proceed unchanged.

The input panel's plate itself is tri-modal — `InputMode = 'chat' | 'terminal' | 'search'` in `inputModeStore`: the CodeMirror editor above, the embedded terminal, and — third — the transcript search plate (`SearchPanel`, the toolbar's Search segment). Search is a READ-ONLY overlay: it never sends, so the toolbar's send/optimize cluster (gated on `mode === 'chat'`) stays hidden while it is active. The pipeline it drives — corpus and areas over the rendered transcript, matching, wraparound match navigation, row + inline-mark annotations — lives in [chat-search.md](chat-search.md).

### Sidebar session selector

The CODE-mode session dropdown (`components/layout/SessionSelector.tsx`) has two display modes switched by the List⇄FolderTree toggle on the search-input line, positioned BEFORE the input (the FolderTree glyph is the git panel's tree-view icon; the toggle is a registered `DropdownMenuItem` whose `onSelect` preventDefaults, so switching never dismisses the menu, it renders even when the search input itself is hidden below the 5-session threshold, carries a hover affordance, and its `h-7 w-7` hit area with a `size-4` glyph matches the input's height; the icon shows the mode you switch to):

- **flat** (default) — the plain ordered session rows;
- **grouped** — `uiStore.sessionListGrouped` (persisted display-only flag, default off) renders Worktrees-section branch groups over the session grouping model `lib/sessionGroups.ts` (`buildSessionGroups`): each worktree branch renders a header row (chevron + GitBranch icon + branch name + the group's freshest member's relative time) whose selection (click or Enter) collapses/expands only that group's member sessions; groups themselves order **GROUP-pinned** branches first, then the group containing the **active session**, then by their freshest member — the options fed to `buildSessionGroups` are `pinnedBranches` (from the persisted `pinnedGroupsStore` — `c0wrk-pinned-worktree-groups`, keyed per project — the same per-project pin key orders the Archived section's branch groups) and `activeSessionId` (the session the user is currently viewing, read from `sessionStore`); member rows inside a group order **pinned → active → freshest** — the active session surfaces right below its group's pinned members, ahead of fresher siblings — and the Local section applies the same pinned → active → freshest order to its bucket, so an active local session leads Local. The active float is **live-sections-only** and pin-first: GROUP-pinned branches keep priority over the active-containing group, per-session pins keep priority over the active row, a null/undefined/unknown `activeSessionId` or a search that hides the active session degrades to the exact pre-active ordering, and nothing else moves — the Archived section (branch groups and local rows) keeps its plain pin → freshness rules, flat mode keeps pure store order, and the section order is untouched (only the visible grouped model carries the option; the unfiltered model behind group actions/prune stays order-unaware, so group actions keep keying on membership, not order); member rows inside a group carry extra left padding (`SessionItem`'s additive optional `indented` prop — `variant='dropdown'` only, the CHAT-mode flat list is untouched). The branch row also carries the group's **radar-style activity dot** (`BranchActivityDot`): ONE dot summarizing the members' live statuses through the radar's exact aggregation chain — `SessionGroupedList` derives the per-session flags ONCE per list render (`useLiveSessionFlags`: `deriveLiveSessionFlags` → `mergePendingOverride`, lib/activeSessions) and each row's dot narrows the shared map to its members via `aggregateBadgeFlags` — with the radar's precedence (failed → pending → active → paused), painted with the shared `SESSION_DOT_CLASSES` color and `SESSION_DOT_TITLES` wording — so a COLLAPSED group containing a live session stays visible; idle groups render no dot, and archived groups need none (archived sessions always derive idle).

Every one of the dropdown's controls — the mode toggle, the section headers, and every control of a worktree branch row (the collapse toggle plus the four actions of its hover overlay) — is a **registered Radix menu item** (never a plain button): Radix prevents Tab inside menu content and arrow-key navigation only visits the roving-focus collection, so an unregistered control would be unreachable for keyboard-only users (a section collapsed with the mouse could never be reopened from the keyboard). Arrow keys traverse them in DOM order, Enter/Space activate them through `onSelect`, and clicks run through the same `onSelect` — toggle logic lives in exactly one place.

**[Scheduled tasks](../scheduled-tasks.md).** Confirming the calendar arms the chat draft. Enter or the clock saves it without sending. The save captures a bound managed branch or pending CODE choice and session workdirs; project directories remain live. Editing the name or closing the dialog cancels any in-flight title request. Selecting a saved task opens an isolated editor. **Remove schedule** there restores the edits to a fresh unsent session before deleting the task; on a new armed draft it only disarms. See the [RPC sequence](../../contracts/desktop-frontend.md#scheduled-tasks).

The popup is a fixed wide `w-[28rem]`. Section headers ("Worktrees" / "Local", plus "Scheduled" and "Archived") are themselves collapsible menu items in the branch combo's section styling (`text-xs font-semibold uppercase tracking-wide` + leading chevron + hover), and grouped mode separates the Worktrees and Local sections with the same hairline divider (`DropdownMenuSeparator`) the branch combo draws between its Local/Remote/Worktrees sections — the divider belongs to the headers: it renders whenever both do (even with a section collapsed) and disappears with them in the lone-section flat view. The Worktrees/Local headers render only when BOTH sections are non-empty — a lone Local section IS the flat view, and a lone Worktrees section speaks through its branch rows alone — and a section's content renders unconditionally whenever its header is hidden. Collapse state is one ephemeral component-level set holding the stable `sessionGroups` keys (the Worktrees section's key VALUE stays `managed` after the section's rename — persisted collapse state survives — plus `local` / `scheduled` / `archived`; archived starts collapsed while scheduled starts EXPANDED), the live groups' `branch:<name>` keys, and the archived branch groups' namespaced `archived:<branch>` keys — a branch may hold both live and archived sessions, and the two toggle independently. An active search force-expands every section AND group (matches inside collapsed ones stay reachable) and groups left without members are hidden. The **SCHEDULED** section — the project's scheduled tasks from `scheduledStore` — renders in BOTH display modes between the live list and the Archived section: it holds task rows, never session rows, so the display mode does not apply. Each row is `components/layout/ScheduledTaskRow.tsx`: the task-kind glyph (Clock for a one-shot, Repeat for a recurring task — from the current rule, independent of the historical kind on spawned sessions), the pinned badge, the task name and the nearest firing's local time (`formatScheduledNextRun`, `lib/formatters` — the time alone for a firing later the same local day, `<short month> <day>, <time>` on any other day; a parked task with no `next_run_at` reads as the em dash), plus a hover action overlay carrying exactly **Pin/Unpin**, **Rename** and **Delete** (`hooks/useScheduledTaskActions.ts` → the `@/api/scheduled` wrappers; the list refresh rides the backend's `scheduled:changed` event, never a local echo, and a failed gesture surfaces through the `runtime_error` toast; Rename swaps the row for the shared inline editor). Selecting a task row opens the task's detail view through `selectScheduledTask` — which deselects the active session (the selection mutual exclusion) — and closes the dropdown exactly like a session row; the section's header count comes from the same search-filtered task list the rows render, so count and rows can never disagree, and the section hides whole when that count reaches 0. The **Archived** section renders the grouping model's archived buckets in BOTH display modes: archived managed-worktree sessions as collapsible branch rows mirroring the live ones (chevron + GitBranch + branch name + freshest-member time, selection toggles the group, members indented) but with their own THREE-action hover overlay — **Pin/Unpin** ("Pin group (branch)" — the same GROUP-level pin as the live rows, toggled in `pinnedGroupsStore` under the ACTIVE project's id by the branch name; preventDefaults so the menu stays open), **Restore** ("Restore sessions (branch)" — unarchives EVERY member through `handleUnarchiveGroup`, non-destructive so it never asks) and **Delete** ("Delete sessions (branch)" — `handleDeleteGroup`, always arms the branch-named (count-aware) `SessionActionConfirmDialog`; the backend completes/cancels any residual task per member) — then archived local sessions as flat rows. Its header count comes from the same search-filtered buckets (`archivedWorktrees` members + `archivedLocal` length), so count and rows can never disagree, and the section hides whole when that count reaches 0. Branch-header, section-header, and toggle selection never closes the dropdown (their `onSelect` preventDefaults — `CollapsibleSectionHeader` is shared with the branch combo's Local/Remote/Worktrees headers); selecting a session row still does.

Each worktree branch row carries a hover **action overlay** (`ItemActions`, see [row-actions.md](row-actions.md)) holding FOUR nested registered menu items — the row's actions, revealed on row hover/focus: **"+"** ("New session in this worktree (branch)"), **Pin/Unpin** ("Pin group (branch)" / "Unpin group (branch)" — the GROUP-level pin: toggling the branch name in the persisted `pinnedGroupsStore` floats the whole group above the unpinned ones in its section; member sessions' own pins are untouched), **Archive** ("Archive sessions (branch)") and **Delete** ("Delete sessions (branch)"). The "+" arms the ADR-091 per-branch gesture via `useSessionActions.handleNewSessionOnBranch`: it eagerly creates a plain LOCAL session and presets its fresh-window workspace choice with `createBranch=false` — the branch exists, so the session's FIRST send **adopts** the branch's existing managed worktree (ADR-082 shared trees) and the new session executes in the same tree; provisioning still happens only at that send (SendMessage's `workspace` argument). The gesture selects the new session (click or Enter equivalent), resets the search and closes the dropdown so the chat area's armed workspace picker becomes visible — the one overlay item whose `onSelect` does NOT preventDefault, so Radix's default select-close fires. Pin toggles `pinnedGroupsStore.togglePinnedBranch` (keyed by the active project via `useGroupPins`) and preventDefaults (a state flip keeps the menu open); Archive/Delete go through `handleArchiveGroup`/`handleDeleteGroup` and target EVERY member of the group — the branch's UNFILTERED membership (`fullBranchIds`, looked up from the no-search grouping model), so an active search cannot shrink what a group action destroys and the branch-group confirmation counts the true total (archived rows read their membership from the same unfiltered model) — Archive asks first whenever the group holds more than one member (one click would archive N sessions, busy or not) or the lone member is busy, Delete always asks, both through the branch-named `SessionActionConfirmDialog` copy — count-aware, so a single-member group reads "groups 1 session" rather than a branch name posing as a session name. The overlay stops click and Enter/Space key bubbles, so activating an action never toggles the row's collapse state; arrow keys still traverse toggle → actions (Radix registers the nested items in the same roving-focus collection). The overlay works on a collapsed row too. Live Worktrees branch rows and Archived branch rows are the only rows carrying an overlay — Local rows and flat mode have none (their sessions act per row).

### Legacy Archive Cleanup Consent Modal (ADR-170)

The bulk cleanup of sessions archived under the pre-ADR-169 semantics is opt-in: nothing runs at startup, and users who archived under the old version — who never saw the new archive dialog's warning — consent explicitly first. `hooks/useLegacyArchiveCleanup` (App root, beside the close guard) pulls `GetLegacyArchiveMigrationStatus` on mount and on `backend:ready` (fail-soft); a non-zero candidates count opens `components/layout/LegacyArchiveCleanupDialog` (main phase only) from `legacyArchiveCleanupStore`. The dialog carries the honest loss inventory of the single-session archive confirmation (disk-only artifacts — images, dumps, step dumps, plans, logs — go; database rows and the surviving workspaces stay; dirty/locked trees are never touched), a **"Don't show again"** checkbox persisting the dismissal (frontend localStorage — the backend never consults it), **"Clean up now"** wired to `RunLegacyArchiveMigration` (the sweep's only trigger; buttons disabled while in flight), the run's result report (migrated / kept trees / failures), and an in-place retry for a refused or failed run. A plain "Not now" leaves the modal to re-offer itself on the next launch while candidates > 0; a successful run settles the count to zero and it never returns. A run with per-session failures changes the re-offer rule: it raises the store's persisted `attention` flag, the startup pull stops opening the modal, and `components/layout/LegacyArchiveCleanupBadge` (the status bar, after the goal indicator) re-opens the report in the dialog's result view instead — the failure list, a **"Try again"** through the same RPC, and the checkbox (rendered in every closable view); a clean re-run or a dismissal lowers the flag (§ Legacy Archive Migration in [session-lifecycle.md](../session-lifecycle.md)).

### Settings → Capabilities

The former MCP settings tab is the **Capabilities** tab: three subsections in the completion-list order — **Subagents → MCP Servers → Skills** — each rendering every configured capability with **two chat/code mode selectors** (`auto` | `manual` | `disabled` per context, [ADR-084](../../decisions/084-per-capability-chat-code-activation-modes.md)):

- **MCP Servers** keeps add/edit/delete/reload on `updateMCPServers` (the wire format carries no mode key); mode edits go through `updateCapabilityModes('mcp', …)` with the **full replacement section**. A card renders its live gateway status except when **both** slots are disabled — the only never-dialed combination renders neutrally (a "disabled" badge, no red state); a partially-disabled server keeps its live status.
- The MCP Servers section also carries the **Executable PATH** block (`MCPPathExtensionsEditor`, settings-search unit `capabilities:mcp-path` — a second corpus unit of the same section, so `CapabilitiesSettings` mounts the section on *either* `capabilities:mcp-servers` or `capabilities:mcp-path` matching; a PATH-only query such as "executable" must not hide the very block it found, while the block itself still gates on its own unit): a numbered chip list of the `mcp.path_extensions` directories prepended to every stdio server's PATH ([../capabilities.md](../capabilities.md#path-extensions-mcppath_extensions)) — the knob that lets an nvm-managed Node resolve for `command: "npx"`. Edits are **batched** behind one Save (saving reconnects the stdio servers through `updateMCPPathExtensions` → `ReconfigureMCP`, so a per-chip commit would respawn them repeatedly); Reset drops the draft. Each chip is pre-flighted against the backend's rule — one directory per entry, no path-list separator, no duplicate (`lib/mcpPathExtensions.ts`, a UX mirror of `ValidateMCPPathExtensions`) — so a typo surfaces at the input, and a rejected save renders its message inline with the draft intact for a retry. The list loads on its own (`getMCPPathExtensions`): a failed load disables the editor without blanking the server cards. The block shares the section's `savingRef`/`isSaving` guard, so a PATH save and a server save never interleave.
- **Subagents** and **Skills** are view-only (existence is owned by `.agents/` profiles and the skills directories): name, description, and the two selectors — no add/edit/delete. The read-only card carries no per-card icon (the Bot/Sparkles catalog icons live on the section headers only; a both-disabled entry communicates through its "disabled" badge, the neutral `CircleOff` glyph is gone with the icon slot) and no per-context explanation captions (`Chat sessions:…` / `Code sessions:…` stay MCP-only); the two selectors stack vertically (CHAT above CODE, uppercase captions) so the description keeps the card's full width.
- Each of the two catalog sections carries an MCP-style reload button in its header (`Reload subagents` / `Reload skills`) that forces a **re-discovery** through the `RefreshAgents` / `RefreshSkills` RPCs (`backend/frontend_api_agents.go` / `frontend_api_skills.go`): the RPC invalidates the backend's catalog cache and re-scans the skill/agent directories — plain `ListAgents`/`ListSkills` are cache-served, and a directory created after startup is picked up on the next call (the capability catalog re-probes a missing directory on every read, ADR-168), so `Refresh*` is the synchronous catch-up for the watcher debounce window and for a directory whose watcher could not be created. A refresh swaps only that section's rendered list (the capabilities modes map is untouched, so a stale mode entry for a dropped name survives the next mode write — server-side unknown-name trimming is MCP-only; a stale skills/agents entry is inert and its stored preference revives if the name returns), disables only its own button while in flight, and surfaces a failure in the section's error banner without touching the catalogs.
- Mode state loads through `getCapabilityModes()`; a failed read leaves the selectors disabled rather than letting the UI write a half-known map (failing lists render, only mode editing is blocked).
- The `/`-completion and send-path filters read the same modes keyed on the active session's context (`lib/capabilityModes.ts` + `lib/sessionKind.ts`): a capability is mentionable unless `disabled` in that context; an unknown session falls open to the active project's context.

### Settings → General → Prompt Suggestions

The **Prompt Suggestions** section sits directly after **System Notifications** and carries the ADR-088 master gate (`components/settings/PromptSuggestionsSettings.tsx`): when it is off, the backend never spawns a suggestion pass, so the chat input's ↑/↓/→ suggestion mode stays silent (the subsystem is fail-open — absence is unobservable on the chat path).

- The value lives in backend config, not a frontend store: the section reads the effective gate through `getConfig().prompt_suggestions?.enabled` once on mount (a payload without the block reads as **on** — the backend's nil default = on; the backend reports `false` only for an explicit `enabled: false` or an unloaded config). The toggle stays disabled until that read answers.
- Writes go through `setPromptSuggestionsEnabled` from `@/api/suggestions` (the subsystem's RPC module — the toggle rides the same bridge as the chat-input read path). The backend persists AND applies in one call (the session manager's outcome gate flips without a restart), so the UI updates optimistically and rolls back to the previous value when the RPC rejects — a rejected write persists nothing and flips nothing, leaving the previous value authoritative everywhere.

### Settings → General → Answer Presentation

The **Answer Presentation** section sits directly after **Session Statistics** (`components/settings/AnswerPresentationSettings.tsx`) and carries the ADR-154 own gate. It is an **experimental surface**: the block renders only while the master experimental switch is on (the Session Statistics visibility pattern — gated in `SettingsModal`, not inside the component, so the whole block disappears with the switch; the search corpus unit `GENERAL_ANSWER_PRESENTATION_UNIT` carries the same `experimentalEnabled` gate). The own gate defaults off and the EFFECTIVE gate is the conjunction `answer_presentation.enabled ∧ experimental.enabled` — both switches must be on before any pass runs.

- The value lives in backend config (a plain bool, default off): the section reads it through `getConfig().answer_presentation?.enabled` once on mount (a payload without the block reads as **off** — the conservative default for a new executable-content surface, contrast the prompt-suggestions nil default). The toggle stays disabled until that read answers.
- Writes go through `setAnswerPresentationEnabled` from `@/api/answerPresent` — the backend persists AND applies in one call (the session manager's effective gate flips without a restart), so the UI updates optimistically and rolls back on rejection. A successful write also updates `answerPresentationsStore`'s gate flag, so the chat card's Format/Reformat controls follow live.
- **The row's token cost is visible** (the spec's "costs are visible" contract): below the toggle, the ACTIVE session's latest pass — `input_tokens` + `output_tokens`, read from `answerPresentationsStore` (kept current by `useAnswerPresentationsSync`); the line is absent when the active session has no row yet.

### Settings → General → Minimize to Tray

The **Minimize to Tray** section sits directly after **System Notifications** (and before **Prompt Suggestions**), grouping with the window/sound behavior blocks (`components/settings/TraySettings.tsx`): the `Minimize2`/`X` icon pair, a `HighlightedText` heading rendered from the `GENERAL_TRAY_UNIT` corpus title, and the `Toggle` from ModelProfilesControls with its Enabled/Disabled label, one-line description (the corpus string) and a full `SettingHint` tooltip explaining the close-to-tray behavior. The block renders on every host/transport — the search unit carries no gates.

- The value lives in the desktop state file, not backend config and not a frontend store: the flag is `window_state.json`'s `minimize_to_tray` (see [tray.md](../tray.md) — the domain owns the close-to-tray behavior and the native tray icon). Component-local state, the WebviewGpuPolicySettings discipline: one reader (this section), one writer (the same RPC), so a Zustand store would only add hydration plumbing.
- Reads go through `getTraySettings` from `@/api/tray` (`isTraySettings` boundary guard — a malformed bridge payload throws, never renders); the mount load is cancellation-guarded, and a failed load leaves the quiet default-off block usable (the read is fail-soft on the backend too: a corrupt state file resolves to flag-off, never an error).
- Writes go through `setMinimizeToTray` — the backend persists AND applies live in the same successful call (the tray icon mounts/dismounts through the `OnMinimizeToTrayChanged` desktop hook, no app restart), so the toggle flips optimistically and renders NO restart hint. While a write is in flight the control is busy-locked (a second flip racing the first persist could interleave two RPCs), and a rejected RPC rolls back to the persisted value with exactly one `logger.error` — the api layer propagates rejections without logging them, so the component owns the single diagnostic per failed call.

## Design System

One Dark is the default theme; a One Light override activates under `<html data-theme="light">`, and a user-imported custom theme injects its own token block scoped to `data-custom-theme` ([../theming.md](../theming.md), `themeStore`). All colors are Tailwind v4 `@theme` custom properties — the table lists the One Dark defaults, which the light and custom themes override token-by-token:

| Token                 | Value   | Usage          |
| --------------------- | ------- | -------------- |
| `--color-background`  | #282c34 | App background |
| `--color-foreground`  | #abb2bf | Default text   |
| `--color-primary`     | #abb2bf | Actions, links (dark theme; `--color-primary-rgb: 82,139,255` / `#528bff` is a separate rgba-helper token) |
| `--color-destructive` | #e06c75 | Errors, delete |
| `--color-success`     | #98c379 | Success states |
| `--color-warning`     | #d19a66 | Warnings       |
| `--color-info`        | #61afef | Information    |
| `--color-highlight`   | #e5c07b | Highlights     |

### Typography

Font sizes are relative: text is sized with the named Tailwind scale (`text-xs`, `text-sm`, `text-base`, `text-lg`, …), whose rem values resolve against the single absolute anchor — `html { font-size: 14px }` in `frontend/src/index.css` (deliberately not 16px — rem-based spacing and radii are tuned for it). Absolute (px) font sizes are forbidden everywhere else.

The scale is tokenized in the `@theme` block of `frontend/src/index.css` — values mirror the Tailwind defaults exactly (rem, like every other rem length behind the 14px root), so the `text-*` utilities render unchanged; component CSS sizes text through `var(--text-*)` instead of raw rem, so retuning the scale never means touching component rules.

| Token            | Value      | Line-height        | Utility      |
| ---------------- | ---------- | ------------------ | ------------ |
| `--text-xs`      | `0.75rem`  | `calc(1 / 0.75)`   | `text-xs`    |
| `--text-sm`      | `0.875rem` | `calc(1.25 / 0.875)` | `text-sm`  |
| `--text-base`    | `1rem`     | `calc(1.5 / 1)`    | `text-base`  |
| `--text-lg`      | `1.125rem` | `calc(1.75 / 1.125)` | `text-lg`  |

The guard pins these values to the Tailwind defaults; a deliberate scale retune is a two-place edit (`@theme` values + this table) that re-renders utilities and component CSS together.

Invariants:

- Text sizes come from the named scale only; arbitrary `text-[Npx]`/`text-[Nrem]` font sizes are forbidden — only color arbitrary values are legal in the `text-[…]` slot (enforced by `frontend/src/test/typeScaleInvariant.test.ts`).
- CSS carries no `font-size: Npx` outside the `html` root rule — every other CSS font size is rem (enforced by the same guard via brace-matched location of the root rule). Component CSS references the `--text-*` tokens instead of raw rem; the one non-token rem size left is `.cm-completion-nerd-icon`'s `0.8125rem` (icon optical sizing with no slot on the xs..lg scale).
- Inline TS/TSX font sizes are relative too: a bare number or a number/px string (`fontSize: 10`, `fontSize: '13px'`) is forbidden; rem strings (CodeMirror themes) stay legal (enforced by the same guard).
- Deliberate exceptions, bound to an external API or canvas geometry: the xterm constructor option in `Terminal.tsx` (a px number by API) and the SVG labels on the research DAG canvas (`ResearchDagCanvas.tsx`, fontSize 9/11).

Font families are tokenized the same way: `--font-sans`, `--font-mono` and `--font-icon` live in the `@theme` block of `frontend/src/index.css`, with a TS mirror in `frontend/src/lib/fonts.ts` for the non-CSS consumers (CodeMirror themes and the xterm constructor need a literal stack string, not a `var()` reference; CSS is the source of truth — keep both in sync).

- Every text surface rides one of the two text stacks: proportional UI text is `--font-sans` (the `html` base via Tailwind preflight; the Settings → Appearance font pickers override exactly this chain through inline `--font-sans`/`--font-mono` properties on `<html>`, see ADR-078), monospaced text is `--font-mono`. The same mono stack applies everywhere — file viewer, terminal, SHAs, IDs — no per-surface variants. The chat input's autocomplete tooltip is UI text (sans), not mono, despite being CodeMirror-rendered (see `specs/domains/frontend/fonts.md`).
- The icon font `--font-icon` (SauceCodePro NF, embedded via `@font-face`) carries Nerd Font glyphs ONLY — file-tree icons (`.nerd-font-icon`) and completion icons (`.cm-completion-nerd-icon`). Never for text: a text surface that needs a monospaced look uses `--font-mono`.
- The terminal runs on the plain `--font-mono` stack with no icon font — no Nerd Font glyphs in terminal output.
- Hardcoded font-family stacks are forbidden: CSS may only reference `var(--font-*)` (plus the `@font-face` declaration itself); TS may only use the `FONT_*_STACK` constants from `lib/fonts.ts` (or a `var(--font-…)` string) — enforced by `frontend/src/test/typeScaleInvariant.test.ts`.

`:root` declares `color-scheme: dark` and the `[data-theme="light"]` override declares `color-scheme: light`, so native form controls, scrollbars and UA chrome follow the active theme. Focus outlines globally suppressed. Custom scrollbar (8px, semi-transparent thumb).

## Flow

The frontend ↔ backend communication pattern:

```
┌──────────────────────────────────────────────────────────────┐
│                      Frontend                                │
│                                                              │
│  src/api/*.ts ──RPC──→ src/api/runtime.ts  (transport seam)  │
│       ↑                        │                             │
│  src/stores/* ←──Events──      ├─ desktop webview (Wails):   │
│       ↑                        │    window.go.desktop.App.*  │
│  src/hooks/* ←──handlers──     │    window.runtime.EventsOn()│
│       ↑                        └─ browser tab (ADR-101):     │
│  src/components/* ←── React renders ←── store selectors      │
│       (the seam picks the transport per environment:         │
│        POST /api/rpc/<Method> + /ws via the web-access       │
│        sidecar, or the Wails bridge in the webview)          │
└──────────────────────────────────────────────────────────────┘
```

Project switching is orchestrated by `useProjectSwitchState`: it saves source-project UI state through project RPC wrappers (`saveProjectSwitchState`), calls `switchProject`, restores destination tabs/files from `getProjectSwitchState`, and then applies session fallback (saved session → latest session → create session). The saved-session pointer is PROJECT-scoped (one value per project; the No Project pseudo-project is one bucket for all CHAT sessions) — when the switch is driven by the workspace tab engine, the engine re-selects the activating tab's own remembered session on top of whatever the pointer landed on (see [tabs.md](tabs.md) § Activation sequence).

## Invariants

- No direct imports from `wailsjs/go/desktop/App` in components — all through `@/api/*`
- No object/array allocation inside Zustand selectors (causes infinite re-render)
- No module-level side effects in store files
- Every selector returns referentially stable value (primitive or direct store property)
- Derived values computed with `useMemo` in custom hooks, not in selectors
- All backend calls are async (never blocking UI thread)
- Project-switch persistence and restoration is hook-driven (`useProjectSwitchState`) and uses best-effort source-state save plus deterministic destination session fallback
- Project switch flow preserves order: save source UI state before `switchProject`, then restore destination file/session state after switch
- Session restore fallback during project switch is deterministic: saved session for destination project, otherwise latest destination session, otherwise a new session
- `lastRealProjectId` always tracks the most recent non-No-Project project activated (updated in `setActiveProjectId` when switching to a real project; preserved when switching to No Project)
- CHAT/CODE toggle switches projects via `switchProject()`; CHAT selects No Project, CODE selects `lastRealProjectId` when it is still live (non-archived, ADR-169 D5) or the most recently active live real project, and opens the Create Project dialog when no live real project exists
- All projects created through the CreateProjectDialog always require an external workspace directory; internal workspaces are reserved for No Project auto-creation
- An unpinned expanded file viewer overlays the chat and auto-collapses on an outside pointerdown, or on focus leaving it once it held focus (a freshly expanded viewer ignores the Radix focus-restore that follows opening a file from a portal menu — e.g. the Research panel's "View artifacts" dropdown — and suspends the collapse entirely while a modal Dialog layer opened from the viewer is mounted, open or mid-exit-animation, so menu-spawned dialogs like the Git History tag/hard-reset/branch-picker ones never take the panel down with them — not through the layer's open life, its exit animation, or the single root-focus artefact its unmount leaves behind); a pinned viewer remains an in-flow resizable column
- Collapsing an unpinned viewer preserves the unpinned preference and renders a 40px in-flow reopen rail
- Persisted desktop window dimensions are accepted only at or above the minimum usable size; invalid state falls back to defaults
- The workspace tab layer always holds at least one tab, its ACTIVE tab always mirrors the live workspace context, and every activation travels the single engine path — the EFFECTIVE tabs flag (`selectEffectiveTabsEnabled`, `!webTransport && tabsEnabled`) gates only visibility (tab bar + tab-cycling hotkeys) and notification-click routing, never the layer itself; the sidebar Settings gear is unconditional in both flag states, [ADR-093](../../decisions/093-sidebar-gear-unconditional.md) (see [tabs.md](tabs.md))
- Tab arrangements are app-lifetime (`tabStore` never persists); only the `tabsEnabled` flag persists across restarts (`c0wrk-sidebar-collapsed` v8, default off)
- The frontend is **zoom-safe** under the app-wide UI Scale (`zoom` on `<html>`, see [ui-scale.md](ui-scale.md)): the shell and full-height containers size with percentages, viewport-derived sizes use the `--ui-vh` primitive, and pointer-anchored floating panels open at the cursor and fully inside the visible window at any scale — enforced by `frontend/src/test/zoomViewportInvariant.test.ts` plus the per-primitive guards
- Every enabled interactive element shows the pointer cursor and every disabled one shows `not-allowed` — a base-layer cursor policy in `frontend/src/index.css` covers native `button`/`input[type=…]`/`select`/`label`/`summary` and ARIA widget roles (`button`, `menuitem*`, `option`, `tab`, `checkbox`, `radio`, `switch`, `combobox`, `link`, `treeitem`); utility classes (e.g. `cursor-grab` on drag canvases) still override it for intentional exceptions, and `cursor-default` on clickable elements is forbidden outside the allowlist in `frontend/src/test/clickableCursorInvariant.test.ts` (Radix disabled menu items keep `pointer-events-none`, so their cursor stays the UA default)
- Typography is relative-scale-governed: text sizes come from the named Tailwind scale anchored at the 14px `html` root (see Design System); arbitrary `text-[Npx]`/`text-[Nrem]` utilities, px CSS font sizes outside the root rule, and absolute inline `fontSize` values fail the source-scan guard in `frontend/src/test/typeScaleInvariant.test.ts` (API-bound exceptions: the xterm constructor in `Terminal.tsx` and the research DAG canvas SVG labels)

## Configuration

Frontend configuration is derived from backend (no separate frontend config file):

| Source                          | Parameter          | Purpose                    |
| ------------------------------- | ------------------ | -------------------------- |
| `GetConfig()` RPC              | `default_model`    | Default model display      |
| `GetConfig()` RPC              | provider `.models` | Per-provider enabled models|
| `GetConfig()` RPC              | `experimental.enabled`, `vector_index.enabled`, `research.enabled`/`specs.enabled`, `model_profiles.*` | Frontend feature gates mirrored in `experimentalStore`, `indexingSettingsStore`, `sidebarPacksStore` and `modelProfilesGateStore` |
| `GetLogLevel()` RPC            | log level          | Console/log verbosity      |
| `GetSecuritySettings()` RPC    | `security.groups`, `security.autonomy_mode` + `security.silent_mode` | Tool-group policy UI state (per-group policy + execute blacklist, ADR-024) and the autonomy posture mirrored in `autonomyStore` (hydrated by `useAutonomyLoader`, re-read on `backend:ready`/`config:updated`) |
| `GetCapabilityModes()` RPC     | `capabilities.*`   | Capability chat/code activation modes UI (ADR-084) |
| `ListSkills()` RPC             | skills             | `/` completion — the Skills section |
| `localStorage`                 | sidebar width + collapsed state | Persistent left-panel layout |
| `localStorage`                 | file-viewer width + collapsed + pinned state | Persistent docked/floating right-panel layout |
| `~/.c0wrk/window_state.json`   | window width, height, maximized | Native desktop geometry across process restarts |
| `localStorage`                 | input mode + panel geometry | Chat/terminal input mode, panel height, expanded state (`c0wrk-input-mode` v4) |
| `localStorage`                 | selected model + reasoning effort | Per-message model override and reasoning-effort selection |
| `localStorage`                 | E2S arming (`e2sEnabled`) | Per-message E2S execution-mode toggle — persisted, and mutually exclusive with the in-memory goal-mode arming |
| `localStorage`                 | UI preferences | Theme (`c0wrk-theme` v3), fonts (`c0wrk-fonts`), UI scale (`c0wrk-ui-scale`), sound (`c0wrk-sound`), system notifications (`c0wrk-system-notifications`), pinned branch groups (`c0wrk-pinned-worktree-groups`), specs tree expansion (`c0wrk-specs-view`), vector search mode (`c0wrk-vector-index`), review buffer (`c0wrk-review`), git-panel prefs (`git-panel-settings`), sidebar/shell prefs (`c0wrk-sidebar-collapsed` v8) — per-store detail in [stores.md](stores.md) |

## Extension Points

- **New RPC wrapper**: add module in `frontend/src/api/` when backend exposes a new method
- **Project-switch persistence wrapper updates**: when project switch-state RPC names or payload fields change, update method probing (`Save/GetProjectSwitchState`, `Save/GetProjectUIState`) and guards in `frontend/src/api/projects.ts` + `frontend/src/types/guards.ts`
- **New store**: create in `frontend/src/stores/`, register in the store initialization sequence
- **New tab snapshot slice**: extend `TabUIState` in `frontend/src/lib/tabSnapshot.ts` with fail-closed sanitization (`sanitizeTabUI`) and `isSameTabUI` content equality — a deliberate v2 composition change per [tabs.md](tabs.md)
- **New event handler hook**: add to `frontend/src/hooks/` with type guard and store update logic
- **Project-switch orchestration changes**: extend `frontend/src/hooks/useProjectSwitchState.ts` to keep save-before-switch and restore-after-switch ordering stable
- **New display item type**: extend `groupMessages()` in `frontend/src/lib/chatUtils.ts` and add renderer in `ChatMessageRenderer.tsx`
- **New tool card**: add a `CardConfig` entry in `frontend/src/components/chat/toolCards/toolCardRegistry.ts` and (optionally) a body component in `toolCards/bodies/`
- **Custom autocomplete**: add a new `CompletionSource` in `frontend/src/lib/cmChatAutocomplete.ts` and register it in the `autocompletion({ override: [...] })` array

## Related Specs

- [ui-scale.md](ui-scale.md) — UI scale feature and the zoom-safety invariant
- [../capabilities.md](../capabilities.md) — capability activation-mode semantics the Capabilities settings surface and the mention filters consume
- [fonts.md](fonts.md) — user font selection: UI/mono family pickers (free text + detected + installed options) plus per-scope select-only smoothing pickers over the persisted `fontStore`, once-per-launch dual system-font detection, and the inline `--font-sans`/`--font-mono` `@theme`-token + `--font-smoothing-*` delivery on `<html>` ([ADR-078](../../decisions/078-user-font-selection.md), [ADR-079](../../decisions/079-font-smoothing-selection.md))
- [../theming.md](../theming.md) — the theme system behind the Design System tokens: the two built-in palettes (Default Dark / One Dark, Default Light / One Light), user-imported custom themes (sanitized `:root` token blocks scoped to `data-custom-theme`), and the anti-FOUC pre-paint apply
- [button-tooltips.md](button-tooltips.md) — the button tooltip convention: a `title=`, a Radix `TooltipTrigger` wrapper, or a statically visible label on every button — exactly one, the channels never combine (both AST guards flag a `title` under a `TooltipTrigger`); buttons that may hide their label always carry a `title`, always-labeled buttons never carry an echo, picker triggers follow the heading rule
- [row-actions.md](row-actions.md) — the shared hover action-overlay primitives (`ItemAction`/`ItemActions`) behind the project, session and worktree-branch row actions
- [branch-list.md](branch-list.md) — the one shared `BranchList` rendering the Git panel's `BranchDropdown`/`BranchPicker` branch lists in flat or `/`-slash tree mode
- [stores.md](stores.md) — Zustand store catalog
- [../specs.md](../specs.md) — the Specs subsystem, framework-aware: the sidebar's fourth workspace tab (`specs`, after `research`) rendering `SpecsPanel` over the ACTIVE SDD framework's declared tree in the active session's workspace — declared view sections, declared actions (a framework with no declared action has no gesture), findings and a git-derived date column, dispatch of the DECLARED skill, and the per-project framework selector ([../sdd-dsl.md](../sdd-dsl.md), [ADR-126](../../decisions/126-sdd-framework-dsl.md), [ADR-109](../../decisions/109-specs-panel-simplification.md))
- [loading-states.md](loading-states.md) — the three loading states (pre-React boot loader in `index.html`, chat-history spinner over `chatStore.historyLoaded`, session-list skeleton/loading row over the `sessions === null` sentinel), their markers and single-writer rules, and the cross-cutting invariants: CSP legality (no inline scripts, inline `<style>` allowed), zoom-safe overlay sizing, honest `null`-vs-`[]`/cancelled semantics, identical behavior in both transports (wails webview + web-access sidecar)
- [tabs.md](tabs.md) — the workspace tab layer: always-live model, `tabsEnabled` flag scope, single activation engine, snapshot slices ([ADR-085](../../decisions/085-workspace-tabs-single-engine.md))
- [keyboard-help.md](keyboard-help.md) — the F1 keyboard-shortcuts help modal: curated chord catalog (the non-guessable app-level shortcuts), plain-F1 toggle with terminal yield, platform columns, tabs-section gate
- [git-operation-console.md](git-operation-console.md) — the footer log of the last git mutation result (button tint, anchored popover, per-project scope, acknowledge semantics)
- [git-changes-list.md](git-changes-list.md) — the Changes tab file list: porcelain-axis sections, flat name-first rows, tree basename rows, full-path tooltips
- [git-history.md](git-history.md) — Git History: the Git panel's right-edge icon-button (the History glyph) opening the viewer's `c0wrk:graph` Git-graph page (expandable commit cards: full message, changed files, per-file diffs in the shared unified/split mode; refs on the author line collapsing into a «+N» badge on measured overflow) over one shared paginated source — deterministic heights, `title` on icon-only buttons, lazy per-SHA RPCs
- [file-viewer.md](file-viewer.md) — the viewer pane's content dispatch: pseudo-path pages, image pan/zoom, the document engines (PDF / Office Open XML / OpenDocument / iWork — canvas-only untrusted-document rendering, bytes fetched only on an explicit open, extension-list backend↔frontend sync, bytes never persisted), the plan editor and the CodeMirror text/diff fallthrough
- [sound-notifications.md](sound-notifications.md) — the audible notification channel: Web Audio-synthesized cues (no assets), webview autoplay-suspension recovery, and the persisted master toggle
- [system-notifications.md](system-notifications.md) — the visual notification channel: native OS banners raised from the same cued session events, plus banner-click routing back to the session
- [events.md](events.md) — event handling architecture
- [rendering.md](rendering.md) — message display pipeline
- [plan-dag-graph.md](plan-dag-graph.md) — the Execution plan panel's SVG lane gutter: scheduler-agreeing display order (`orderPlanItems` — rows follow the wave echo, every declared `depends_on` edge is drawn), owner-checked lane assignment, fork/merge fan stacking, honest lane continuations keyed on path reachability (genuinely unrelated occupants render broken with a visible gap), and the deterministic geometry shared with the step rows
- [../../contracts/desktop-frontend.md](../../contracts/desktop-frontend.md) — RPC surface
- [../../contracts/event-catalog.md](../../contracts/event-catalog.md) — event types
