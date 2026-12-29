import { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react'
import { useSessionStore } from '@/stores/sessionStore'
import { useProjectStore } from '@/stores/projectStore'
import { useChatStore } from '@/stores/chatStore'
import { useInputModeStore, type InputMode } from '@/stores/inputModeStore'
import { useChatInputStore, getInputState, NULL_SESSION_KEY } from '@/stores/chatInputStore'
import { useAttachmentsStore, useHasActiveUploads } from '@/stores/attachmentsStore'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { useScheduledStore } from '@/stores/scheduledStore'
import { useMessageSender } from '@/hooks/useMessageSender'
import { useChatEditor, type ChatEditorAPI, type ChatSuggestionNavAction } from '@/hooks/useChatEditor'
import { usePasteHandler } from '@/hooks/usePasteHandler'
import { extractRefs, partitionRefs, type PartitionedRefs } from '@/lib/parseReferences'
import { fetchMentionCatalog } from '@/lib/mentionCatalog'
import { listCommands } from '@/api/commands'
import { parseLeadingCommandToken, resolveLeadingCommand, expandCommand } from '@/lib/commandsExpand'
import { buildRecurrence, computeNextRunAt } from '@/lib/scheduleDraft'
import { resolveUnfinishedStatus } from '@/lib/activeSessions'
import { optimizePrompt } from '@/api/prompt'
import { pauseSession, resumeSession } from '@/api/chat'
import { createScheduledTask, updateScheduledTask } from '@/api/scheduled'
import { listSessionWorkDirectories } from '@/api/workdirs'
import { pendingWorkspaceToWire, useSessionWorkspaceStore } from '@/stores/sessionWorkspaceStore'
import { NO_PROJECT_ID } from '@/types/models'
import {
  buildSuggestionPlaceholderNode,
  computeChatInputDisabled,
  computeChatPlaceholder,
  isChatSessionIdle,
  isSuggestionPlaceholderActive,
  suggestionPositionLabel,
  suggestionPreviewText,
} from '@/lib/chatInputLock'
import { usePromptSuggestions, usePromptSelectedIndex, usePromptSuggestionsStore } from '@/stores/promptSuggestionsStore'
import { usePromptSuggestionsSync } from '@/hooks/usePromptSuggestionsSync'
import { ensureActiveSession } from '@/lib/ensureActiveSession'
import { listAgents } from '@/api/agents'
import { logger } from '@/lib/logger'
import type { ScheduledTaskInput } from '@/types/models'

/** Partition a message's /-refs for a scheduled-task save — the send path's
 *  partitioning rules (the shared fail-open catalog fetch, the
 *  session-kind-aware capability filter) WITHOUT the custom-command
 *  expansion: a scheduled message freezes verbatim, and the backend strips
 *  the threaded mentions at dispatch time. Ambiguous plain refs stay in the
 *  result's `ambiguous` list for the caller to surface and abort on. */
export async function partitionScheduleMentions(text: string, originSessionId: string | null): Promise<PartitionedRefs> {
  const refs = extractRefs(text)
  let agentNames: string[] = []
  let skillNames: string[] = []
  let mcpNames: string[] = []
  if (refs.some((r) => !r.qualified)) {
    const catalog = await fetchMentionCatalog(originSessionId)
    agentNames = catalog.agentNames
    skillNames = catalog.skillNames
    mcpNames = catalog.mcpNames
  }
  return partitionRefs(refs, agentNames, skillNames, mcpNames)
}

// useChatInputController owns the editor lifecycle, send/optimize state and
// auto-dismiss for the chat input. The component (ChatInput.tsx) becomes a
// thin composition layer over this hook plus the toolbar/pane subcomponents.
//
// Returned shape exposes only what the view needs; internal refs/effects are
// hidden inside the hook.
export interface ChatInputController {
  // Editor instance returned by useChatEditor (containerRef + commands).
  editor: ChatEditorAPI

  // Status flags for rendering
  hasContent: boolean
  isOptimizing: boolean
  optimizeError: string | null
  sendError: string | null
  showCancel: boolean
  isInputDisabled: boolean
  isNoProject: boolean
  taskActive: boolean
  paused: boolean
  pausing: boolean
  compacting: boolean
  /** Attachment uploads in flight for the active session (send is locked). */
  attachmentsUploading: boolean
  /** True while a scheduled-task save (Create/UpdateScheduledTask) is in
   *  flight — the morphed save button renders a spinner. */
  scheduleSaving: boolean
  /** Present only on the session-free scheduled task editor. */
  taskEdit?: { id: string; pickFiles: () => Promise<void>; removeSchedule: () => Promise<void> }

  // Mode
  mode: InputMode
  setMode: (m: InputMode) => void

  // Resize and expand
  height: number
  setHeight: (h: number) => void
  isExpanded: boolean
  toggleExpanded: () => void

  // Active session id (used by terminal panel)
  activeSessionId: string | null

  // Actions (async actions return their promise for callers that need to
  // await settlement; UI onClick handlers may ignore it).
  handleSend: () => Promise<void>
  handleOptimize: () => Promise<void>
  /** Save the armed schedule (the toolbar's morphed Send→Clock button) —
   *  Create/UpdateScheduledTask, bypassing the send flow entirely. */
  handleScheduleSave: () => Promise<void>
  handlePause: () => void
  handleResume: () => void
  cancel: () => void
}

/**
 * useChatInputController encapsulates the chat input's stateful logic:
 * editor lifecycle, send-flow, optimize-flow with transient error UX, mode
 * toggles and resize. Splitting the concern out of the JSX keeps the
 * presentation component slim and unit-testable.
 */
export function useChatInputController(): ChatInputController {
  const activeSessionId = useSessionStore((s) => s.activeSessionId)
  const activeProjectId = useProjectStore((s) => s.activeProjectId)
  // Prompt-suggestions sync (ADR-088): refetches the store on session/project
  // switches (session creation selects the new session, so it rides the same
  // trigger) and on the backend's `prompt_suggestions` event; resets the store
  // without an active session. Mounted here — the one surface that already
  // knows both identities.
  usePromptSuggestionsSync(activeSessionId, activeProjectId)
  const taskActive = useChatStore((s) => (activeSessionId ? s.taskActive[activeSessionId] ?? false : false))
  // `paused` drives the toolbar's Resume (vs Send) affordance, so it MUST agree
  // with the sidebar dot / radar — which resolve the effective unfinished-task
  // status as "the live chatStore overlay when known, else the DB snapshot's
  // `unfinished_task_status`" (see lib/activeSessions `resolveUnfinishedStatus`
  // and useSessionStatusIndicator). The toolbar used to read the LIVE `paused`
  // flag alone: when chatStore held no live knowledge of the session (e.g. the
  // session-load runtime-status RPC failed or was suppressed), the sidebar still
  // painted the persisted 'paused' from the DB fallback while the toolbar showed
  // a plain Send button. Mirror the SAME fallback here: the live boolean OR an
  // effective status of 'paused' (live overlay if present — a live `''`
  // correctly overrides a stale DB 'paused' — otherwise the DB snapshot).
  const livePaused = useChatStore((s) => (activeSessionId ? s.paused[activeSessionId] ?? false : false))
  const liveUnfinished = useChatStore((s) =>
    activeSessionId ? s.unfinishedTaskStatus[activeSessionId] : undefined,
  )
  const dbUnfinished = useSessionStore((s) => {
    if (!activeSessionId || !s.sessions) return ''
    return s.sessions.find((sess) => sess.id === activeSessionId)?.unfinished_task_status ?? ''
  })
  const paused = livePaused || resolveUnfinishedStatus(liveUnfinished, dbUnfinished) === 'paused'
  const pausing = useChatStore((s) => (activeSessionId ? s.pausing[activeSessionId] ?? false : false))
  const compacting = useChatStore((s) => (activeSessionId ? s.compacting[activeSessionId] ?? false : false))
  // In-flight attachment uploads for the ACTIVE session lock the send action
  // (primitive selector — re-renders only when the flag actually flips).
  const attachmentsUploading = useHasActiveUploads(activeSessionId)

  // Per-session input state (draft / optimize flag / optimize + send errors)
  // lives in chatInputStore so it survives session switches and async results
  // always target the session captured at action time. All selectors return
  // primitives — referentially stable by construction.
  const draft = useChatInputStore((s) => getInputState(s.inputs, activeSessionId).draft)
  const isOptimizing = useChatInputStore((s) => getInputState(s.inputs, activeSessionId).isOptimizing)
  const optimizeError = useChatInputStore((s) => getInputState(s.inputs, activeSessionId).optimizeError)
  const sendError = useChatInputStore((s) => getInputState(s.inputs, activeSessionId).sendError)
  const hasContent = draft.length > 0

  const mode = useInputModeStore((s) => s.mode)
  const height = useInputModeStore((s) => s.height)
  const isExpanded = useInputModeStore((s) => s.isExpanded)
  const pendingInsertion = useInputModeStore((s) => s.pendingInsertion)
  const storeSetMode = useInputModeStore((s) => s.setMode)
  const setHeight = useInputModeStore((s) => s.setHeight)
  const toggleExpanded = useInputModeStore((s) => s.toggleExpanded)
  const clearPendingInsertion = useInputModeStore((s) => s.clearPendingInsertion)

  // Wrapped setMode that implicitly creates a session when switching to
  // terminal mode so the user never sees "Start a conversation…". The
  // no-session fallback is a plain LOCAL session (ADR-091): the terminal
  // needs a PTY in a workspace, and a fresh local row is the cheapest one —
  // never a worktree provisioning.
  const setMode = useCallback(async (newMode: InputMode) => {
    if (newMode === 'terminal') {
      const sid = useSessionStore.getState().activeSessionId
      if (!sid) {
        try {
          await ensureActiveSession()
        } catch (err) {
          logger.error('Failed to implicitly create session for terminal:', err)
          // Keyed to the origin context (no session was active — that is why
          // creation was attempted), never to whatever becomes active later.
          useChatInputStore
            .getState()
            .setSendError(sid ?? NULL_SESSION_KEY, 'Failed to create session — please create one first.')
          return // stay in current mode
        }
      }
    }
    storeSetMode(newMode)
  }, [storeSetMode])

  const { send, cancel, isProcessing } = useMessageSender()

  const isNoProject = !activeProjectId
  // Input lock policy + placeholder live in the pure helpers (chatInputLock)
  // so the matrix is unit-testable without the editor harness:
  //  - taskActive alone does NOT lock the input: a message sent while a task
  //    runs is live-delivered to the running request's next LLM call.
  //  - The pausing window (Pause clicked → session_paused received) DOES
  //    lock it: a send in that window races the pause→paused transition, so
  //    the backend rejects it and the UI mirrors that by disabling input.
  //  - A cooperatively paused task sets taskActive=false, so the input is
  //    unlocked on pause — letting the user send a nudge-resume.
  //  - Manual compaction locks the ENTIRE input area (editor + toolbar +
  //    action buttons): the flow owns the session from pause-wait through
  //    auto-resume, and the backend rejects sends with ErrSessionCompacting.
  const lockInput = { taskActive, paused, pausing, isNoProject, compacting }
  const isInputDisabled = computeChatInputDisabled(lockInput)
  // Stop (cancel) is available whenever a task is running, paused, or a send
  // is in flight; Pause/Resume flank it depending on the active vs paused
  // state. Also shown while compacting: CancelTask carries no compacting
  // guard, and terminating the in-flight request is the one user action that
  // helps the flow's pause-wait land (the request goroutine exits → its done
  // channel closes → the flow proceeds; a no-op for an idle compaction).
  // The toolbar hides the Pause/Resume flank for that window — the compaction
  // flow owns the pause signal, and the compact button's cancel affordance
  // owns aborting the compaction itself.
  const showCancel = taskActive || paused || isProcessing || compacting

  // Prompt suggestions (ADR-088): the store's single-slot snapshot, keyed to
  // the active session — or, while NO session is active in a real project
  // (the eager flow still has session-less states: fresh app start, last
  // session deleted), to the backend's new-session surface under the empty
  // key (see usePromptSuggestionsSync). Selectors return the stable empty
  // set / -1 while the store still holds another context's snapshot. A
  // non-empty set in the idle state takes over the placeholder (the
  // multi-line browse hint); the refs feed the arrow keymap below.
  const suggestionKey = activeSessionId ?? ''
  const suggestions = usePromptSuggestions(suggestionKey)
  const selectedIndex = usePromptSelectedIndex(suggestionKey)

  // The placeholder: the plain state matrix, or — in the idle state with a
  // non-empty suggestion set — the prompt-suggestion hint surface as a DOM
  // node (previewed row with its position marker, a blank-line separator,
  // the italic usage hints). The CM placeholder compartment reconfigures on
  // options.placeholder IDENTITY (string value / node identity), so the node
  // is memoized on the PRIMITIVE inputs below — a fresh node every render
  // would dispatch a reconfigure on every render.
  const suggestionPreview = isSuggestionPlaceholderActive(lockInput, suggestions)
    ? (suggestionPreviewText(suggestions, selectedIndex) ?? '')
    : null
  const suggestionPosition = suggestionPreview !== null
    ? suggestionPositionLabel(selectedIndex, suggestions.length)
    : ''
  const placeholder = useMemo(
    () =>
      suggestionPreview !== null
        ? buildSuggestionPlaceholderNode(suggestionPreview, suggestionPosition)
        : computeChatPlaceholder({ taskActive, paused, pausing, isNoProject, compacting }),
    [suggestionPreview, suggestionPosition, taskActive, paused, pausing, isNoProject, compacting],
  )

  // The editor needs a stable onSend reference, but handleSend captures the
  // editor itself. We resolve the cycle by holding the latest handleSend in a
  // closure that the editor invokes via a ref. The forward reference is set
  // immediately after handleSend is defined below.
  const handleSendHolder: { current: () => void } = { current: () => {} }

  // Same forward-reference trick for onPaste: usePasteHandler needs the editor,
  // and useChatEditor accepts onPaste. We hand the editor a holder that is
  // populated right after both are created, so the (mount-once) CM paste
  // extension always invokes the latest handler via its internal ref.
  const onPasteHolder: { current: (data: DataTransfer) => Promise<void> } = {
    current: async () => {},
  }

  // Same forward-reference trick for the suggestion-nav keymap: the real
  // handler needs the editor (→ inserts into it), which only exists after
  // the hook returns. The mount-once keymap reads the holder fresh on every
  // keydown, so the assignment below is picked up immediately.
  const onSuggestionNavHolder: { current: (action: ChatSuggestionNavAction) => boolean } = {
    current: () => false,
  }

  const editor = useChatEditor({
    disabled: isInputDisabled,
    placeholder,
    // Mount-only initial document: the stored draft of the (freshly) active
    // session. The draft-swap layout effect covers subsequent switches, but
    // on mount it runs before the editor view exists — initialText makes the
    // remount case (CHAT↔CODE) independent of effect ordering.
    initialText: draft,
    onSend: () => handleSendHolder.current(),
    // Every keystroke (or programmatic doc change) persists the full text as
    // the active session's draft. `editor.setText` calls echo the same value
    // back through here — setDraft bails on no-op writes, so there is no
    // state churn.
    onContentChange: (text: string) => {
      useChatInputStore.getState().setDraft(activeSessionId ?? NULL_SESSION_KEY, text)
    },
    onPaste: (data: DataTransfer) => onPasteHolder.current(data),
    onSuggestionNav: (action: ChatSuggestionNavAction) => onSuggestionNavHolder.current(action),
  })

  // Suggestion keyboard navigation (ADR-088): armed only while the ACTIVE
  // context's suggestion set (the active session's, or the session-less
  // project surface the backend serves under the empty key) is non-empty AND
  // the input is in the same idle state
  // whose placeholder carries the browse hint — the keys do
  // exactly what the placeholder says, nothing more (a compacting/pausing/
  // working window keeps its own placeholder and must never let → inject
  // text into a locked editor). The keymap's own guards handle the
  // empty-input / modifier / IME / autocomplete cases. ↑↓ move the store's
  // clamped selection; → inserts the previewed row — exactly what the
  // placeholder is showing — as REAL editor content (insertAtCursor's
  // dispatch persists the draft via the update listener; nothing is sent).
  // The selection rests back on the top row afterwards — the placeholder
  // keeps previewing it.
  onSuggestionNavHolder.current = (action: ChatSuggestionNavAction): boolean => {
    if (!isChatSessionIdle(lockInput)) return false
    const st = usePromptSuggestionsStore.getState()
    if (st.sessionId !== suggestionKey || st.suggestions.length === 0) return false
    if (action === 'up' || action === 'down') {
      st.moveSelection(action === 'up' ? -1 : 1)
      return true
    }
    // The store contract keeps a non-empty set's selection ON a row, so the
    // index is always valid here; `!row` stays as the fail-closed backstop.
    const row = st.suggestions[st.selectedIndex]
    if (!row) return false
    editor.insertAtCursor(row.text)
    st.clearSelection()
    return true
  }

  // Per-session draft swap: when the active session changes, the editor's
  // current text is saved under the session we are LEAVING and the newly
  // active session's draft is loaded into the editor. The cleanup closure
  // still sees the previous activeSessionId (React runs it before the next
  // effect body), so the save lands under the correct key even though the
  // store's active id has already moved on. Runs on unmount too, persisting
  // the last session's draft (e.g. CHAT↔CODE mode switches).
  //
  // useLayoutEffect (not useEffect): the swap must complete synchronously
  // inside the commit that switched the session. With a passive effect, an
  // async result (optimize/send) settling between that commit and the
  // passive-effects flush would write the leaving session's slice via
  // writeTextToSession — and this cleanup would then clobber it with the
  // editor's pre-swap text. Synchronous execution closes that window (and
  // removes the one-frame flash of the leaving session's text).
  useLayoutEffect(() => {
    // A real session becoming active retires any NULL_SESSION_KEY
    // image-error banner: the rejection was raised against the no-session
    // scratch input, and the sentinel slot must not resurface it the next
    // time no session is active.
    if (activeSessionId !== null) {
      useAttachmentsStore.getState().setImageError(NULL_SESSION_KEY, null)
    }
    const inputs = useChatInputStore.getState().inputs
    editor.setText(getInputState(inputs, activeSessionId).draft)
    return () => {
      useChatInputStore
        .getState()
        .setDraft(activeSessionId ?? NULL_SESSION_KEY, editor.getText())
    }
    // editor is a stable useMemo'd API object, so this effect only re-runs
    // when the active session actually changes.
  }, [activeSessionId, editor])

  // Non-fast-path paste routing (images / copied files). The editor takes the
  // fast path for pure text; everything else flows through here.
  const { onPaste } = usePasteHandler(editor)
  onPasteHolder.current = onPaste

  // Programmatic text insertion: each pendingInsertion is consumed once.
  useEffect(() => {
    if (pendingInsertion === null) return
    editor.insertAtCursor(pendingInsertion)
    clearPendingInsertion()
  }, [pendingInsertion, editor, clearPendingInsertion])

  // Write text to the session an action ORIGINATED from, regardless of what
  // is active when the async action settles. When the user still views the
  // origin session, the editor is updated in place (its onContentChange then
  // persists the draft); otherwise the draft is written straight into the
  // origin session's store slice, so it shows up when the user returns — and
  // can never clobber the editor of an unrelated session.
  const writeTextToSession = useCallback(
    (originSessionId: string | null, text: string) => {
      const originKey = originSessionId ?? NULL_SESSION_KEY
      const activeNow = useSessionStore.getState().activeSessionId
      if (originKey === (activeNow ?? NULL_SESSION_KEY)) {
        editor.setText(text)
      } else {
        useChatInputStore.getState().setDraft(originKey, text)
      }
    },
    [editor],
  )

  const handleSend = useCallback(async () => {
    const originSessionId = activeSessionId
    const messageText = editor.getText().trim()
    if (!messageText) return
    // Attachments still processing → the send must wait: sending now would
    // start the task without them (the send-flush would drop them from the
    // pending list). The toolbar mirrors this with a disabled send button;
    // this guard covers the Enter key path and surfaces WHY it is a no-op
    // (the hint auto-dismisses like any send error once uploads settle).
    if (
      originSessionId !== null &&
      (useAttachmentsStore.getState().uploadsBySession[originSessionId]?.length ?? 0) > 0
    ) {
      useChatInputStore
        .getState()
        .setSendError(originSessionId, 'Processing attachments — send unlocks when they finish')
      return
    }
    // Unified /-refs (issue #110 + the MCP mention flow): extract every slash
    // ref (plain and collision-qualified), then partition them against the
    // three catalogs. A leading custom-command token (ADR-096) is resolved
    // separately below — it is an invocation that REPLACES the message, not
    // a mention.
    let refs = extractRefs(messageText)
    // ADR-096: parse the leading command token structurally (pure, no I/O);
    // the catalog fetches below resolve it.
    const leadingCommand = parseLeadingCommandToken(messageText)
    // Clear the editor SYNCHRONOUSLY before any async work. A message with
    // plain /-refs awaits the catalogs below; clearing first means a second
    // Enter press during that fetch reads an empty editor and returns early
    // instead of duplicating the message/task (the catch — and the ambiguity
    // no-op — restore text on failure).
    editor.clear()
    useChatInputStore.getState().setSendError(originSessionId ?? NULL_SESSION_KEY, null)
    // Partitioning plain refs needs ALL THREE catalogs (kind resolution +
    // collision detection across agents, skills and MCP servers). Qualified
    // refs carry an explicit kind and skip the fetch. The fetch is gated on a
    // non-empty plain-ref list so the common no-mention send adds no
    // round-trip; all three RPCs are cheap (two server-cached, one
    // secret-free name+mode listing).
    //
    // The catalogs are SESSION-KIND-AWARE: the origin session's kind (its
    // project_id — No Project → chat, a real project → code) picks the
    // capabilities column, so a capability disabled there is filtered out and
    // a plain ref never partitions into a mention it could not enable — the
    // same view the completion offered for this input (the backend drops
    // disabled mentions anyway; this keeps the client honest about it).
    // fetchMentionCatalog (lib/mentionCatalog) is the shared fail-open fetch
    // — the scheduled-task save partitions refs through the same rules.
    let agentNames: string[] = []
    let skillNames: string[] = []
    let mcpNames: string[] = []
    if (refs.some((r) => !r.qualified)) {
      const catalog = await fetchMentionCatalog(originSessionId)
      agentNames = catalog.agentNames
      skillNames = catalog.skillNames
      mcpNames = catalog.mcpNames
    }
    // ADR-096: leading-command invocation. A token at the very start that
    // resolves to a command REPLACES the message with the expanded template
    // (frontmatter agent → an extra requested subagent, model → the fallback
    // model override); a collision with a mention catalog stays the ADR-076
    // visible no-op; anything else falls through to the mention pipeline
    // unchanged.
    let effectiveText = messageText
    let commandAgent = ''
    let commandModel = ''
    if (leadingCommand !== null) {
      const commands = await listCommands().catch((err) => {
        logger.warn('Could not load the command catalog; command invocation skipped:', err)
        return []
      })
      const resolution = resolveLeadingCommand(leadingCommand, {
        commands: new Map(commands.map((c) => [c.name, c])),
        agentNames: new Set(agentNames),
        skillNames: new Set(skillNames),
        mcpNames: new Set(mcpNames),
      })
      if (resolution.kind === 'ambiguous') {
        if (resolution.catalogs.includes('command')) {
          // A command-involved collision is new here — partitionRefs below
          // cannot see the command catalog, so this no-op is owned locally
          // (a mention-only collision keeps the standard hint path).
          const q = resolution.name
          useChatInputStore.getState().setSendError(
            originSessionId ?? NULL_SESSION_KEY,
            `Ambiguous mention: /${q} matches more than one catalog (${resolution.catalogs.join(', ')}) — use /agent: ${q}, /skill: ${q}, /mcp: ${q} or /command: ${q}`,
          )
          writeTextToSession(originSessionId, messageText)
          return
        }
        // Mention-only collision: partitionRefs reports it with the standard
        // hint whether or not the token led the message.
      } else if (resolution.kind === 'command') {
        const expansion = expandCommand(resolution.command, resolution.args)
        if (!expansion.text.trim()) {
          useChatInputStore.getState().setSendError(
            originSessionId ?? NULL_SESSION_KEY,
            `Command /${resolution.command.name} expanded to an empty prompt — add a template body to the command file`,
          )
          writeTextToSession(originSessionId, messageText)
          return
        }
        effectiveText = expansion.text
        commandModel = expansion.model
        // The frontmatter agent binding is explicit, so it validates against
        // the FULL agent catalog — not the kind-filtered mentionable set a
        // plain /agent mention resolves through: hidden and capability-
        // disabled profiles stay bindable, but a typo (or a renamed profile)
        // must not ride into the task as a requested subagent the Conductor
        // cannot delegate to (ADR-037 resolves catalog references fail-
        // closed). On a miss the binding is dropped with a warning and the
        // message sends without it; a failed catalog fetch is fail-closed
        // the same way (fetch already warned).
        if (expansion.agent !== '') {
          const catalog = await listAgents().catch((err) => {
            logger.warn('Could not load the agent catalog to validate the command agent; sending without the binding:', err)
            return null
          })
          if (catalog?.some((a) => a.name === expansion.agent)) {
            commandAgent = expansion.agent
          } else if (catalog !== null) {
            logger.warn(
              `Command /${resolution.command.name} declares agent "${expansion.agent}" which is not in the agent catalog — sending without the binding`,
            )
          }
        }
        // The template replaced the leading token: re-extract so mentions
        // INSIDE the template (skills/agents/MCP servers) partition normally.
        refs = extractRefs(effectiveText)
      }
    }
    const { agents, skills, mcpServers, ambiguous } = partitionRefs(refs, agentNames, skillNames, mcpNames)
    // A plain /name present in MORE THAN ONE catalog cannot be partitioned
    // without guessing. The send is a no-op: nothing is activated or
    // requested, the text is preserved verbatim, and a hint points at the
    // qualified form (the user re-sends after qualifying). Mirrors the
    // attachment-lock no-op: surface WHY via the dismissible send-error
    // hint, restore text.
    if (ambiguous.length > 0) {
      const list = ambiguous.map((name) => `/${name}`).join(', ')
      useChatInputStore.getState().setSendError(
        originSessionId ?? NULL_SESSION_KEY,
        `Ambiguous mention: ${list} matches more than one catalog — use /agent: ${ambiguous[0]}, /skill: ${ambiguous[0]}, /mcp: ${ambiguous[0]} or /command: ${ambiguous[0]}`,
      )
      writeTextToSession(originSessionId, messageText)
      return
    }
    try {
      // Pin the send to the ORIGIN session: the catalog await above means
      // the user may have switched sessions since pressing Enter — sending
      // into the now-active session would misroute the message (and bypass
      // the origin's in-flight-uploads guard checked above). A command
      // frontmatter model rides along as a FALLBACK override — the user's
      // explicit toolbar selection still wins (ADR-096). The options
      // argument is passed only when a binding exists so a plain send keeps
      // its historical shape.
      const mergedAgents =
        commandAgent !== '' && !agents.includes(commandAgent) ? [...agents, commandAgent] : agents
      if (commandModel !== '') {
        await send(effectiveText, skills, mergedAgents, mcpServers, originSessionId, { commandModel })
      } else {
        await send(effectiveText, skills, mergedAgents, mcpServers, originSessionId)
      }

    } catch (err) {
      const message = err instanceof Error ? err.message : String(err)
      // Both the error and the restored text are keyed to the session the
      // send ORIGINATED from (the no-session scratch when origin is null:
      // the only failure that escapes send() is the auto-create RPC, and
      // when it fails no session was created to own the message). Keying by
      // origin keeps the failure out of an unrelated session the user may
      // have switched to while the request was in flight.
      useChatInputStore.getState().setSendError(originSessionId ?? NULL_SESSION_KEY, message)
      writeTextToSession(originSessionId, messageText)
    }
  }, [editor, send, activeSessionId, writeTextToSession])

  // Cooperatively pause the running task. The executor stops at the next step
  // boundary, so the pause is NOT instantaneous — the ReAct loop keeps
  // emitting events until it lands. We therefore set ONLY the `pausing`
  // in-flight flag (never `paused` optimistically): the Pause button renders
  // as a non-clickable spinner, the activity label reads "Pausing", and the
  // input stays locked (taskActive is still true — no premature nudge-resume).
  // The real paused state (unlocked input, Resume/Stop) is entered only on the
  // backend's session_paused event; a terminal event (task_complete/cancelled/
  // error) or the reconcile on session switch clears a stale flag.
  const handlePause = useCallback(async () => {
    if (!activeSessionId) return
    const store = useChatStore.getState()
    if (store.taskActive[activeSessionId] !== true) return
    store.setPausing(activeSessionId, true)
    store.setActivityStatus(activeSessionId, 'Pausing')
    try {
      await pauseSession(activeSessionId)
    } catch (err) {
      logger.error('Failed to pause session:', err)
      // The pause request failed — the task keeps running, so the in-flight
      // flag and label must not linger. Progress events will restore the
      // normal activity status on the next step.
      store.setPausing(activeSessionId, false)
      store.setActivityStatus(activeSessionId, null)
    }
  }, [activeSessionId])

  // Resume a paused task. Text typed into the (unlocked, visible) chat input
  // is NOT dropped: a Resume click with a draft is a nudge-resume — it routes
  // through the normal send flow (handleSend → SendMessage), which the backend
  // detects as a paused task and resumes with the text as a trailing user
  // turn (persisted with is_nudge metadata), exactly like pressing Enter. An
  // empty input (or terminal mode, where the chat editor is hidden) resumes
  // without a nudge; the backend's session_resumed/task_resumed events
  // reconcile. The user's current model/reasoning selection is forwarded
  // so a switch made before resuming is honored (same semantics as a fresh send).
  // In-flight guard: a second Resume activation while the first (nudge-send
  // or plain resume RPC) is still pending must be a no-op. Without it, a
  // double activation could take the plain-resume branch (the first
  // activation clears the editor synchronously), and when the backend then
  // rejected the second resume (the task is no longer paused) its catch
  // restored paused=true / taskActive=false — transiently contradicting the
  // first activation's optimistic state until the next backend event
  // reconciled. Same pattern as restartingRef in Terminal.tsx.
  const resumingRef = useRef(false)
  const handleResume = useCallback(async () => {
    if (!activeSessionId || resumingRef.current) return
    resumingRef.current = true
    try {
      if (mode === 'chat' && editor.getText().trim()) {
        // Delegate to the send flow so the optimistic user card + nudge badge,
        // the editor clearing, the attachment in-flight guard and the failure
        // rollback (text restored, paused state re-entered) all match an Enter
        // send exactly. Passing the text as resumeSession's nudge instead would
        // skip persistence (the message would vanish on reload) and duplicate
        // the optimistic-UI/rollback logic.
        await handleSend()
        return
      }
      const modelOverride = useInputModeStore.getState().selectedModel ?? ''
      const reasoningOverride = useInputModeStore.getState().selectedReasoning ?? ''
      // Snapshot the live unfinished-task overlay before the optimistic
      // activation pins it to '' (a running session has no unfinished task).
      // A rejected resume must restore it so the pre-resume state survives on
      // every status surface + the busy guard (mirrors useMessageSender).
      const prevUnfinished = useChatStore.getState().unfinishedTaskStatus[activeSessionId]
      useChatStore.getState().setPaused(activeSessionId, false)
      useChatStore.getState().setTaskActive(activeSessionId, true)
      try {
        await resumeSession(activeSessionId, modelOverride, reasoningOverride, '')
      } catch (err) {
        logger.error('Failed to resume session:', err)
        useChatStore.getState().setPaused(activeSessionId, true)
        useChatStore.getState().setTaskActive(activeSessionId, false)
        // Restore the overlay the optimistic activation cleared. `undefined`
        // deletes the key, restoring "no live knowledge" for the DB fallback;
        // a defined value (e.g. 'paused') is put back verbatim.
        useChatStore.getState().setUnfinishedTaskStatus(activeSessionId, prevUnfinished)
      }
    } finally {
      resumingRef.current = false
    }
  }, [activeSessionId, mode, editor, handleSend])

  const handleOptimize = useCallback(async () => {
    // Capture the origin session at click time: every store write below —
    // the in-flight flag, the result draft, the error, the restored text —
    // targets THIS session, so completing after a session switch can never
    // land text in another session's editor.
    const originSessionId = useSessionStore.getState().activeSessionId
    const originKey = originSessionId ?? NULL_SESSION_KEY
    const text = editor.getText().trim()
    if (!text) return
    if (useChatInputStore.getState().inputs[originKey]?.isOptimizing) return
    const store = useChatInputStore.getState()
    store.setOptimizing(originKey, true)
    store.setOptimizeError(originKey, null)
    try {
      const result = await optimizePrompt(text, originSessionId)
      writeTextToSession(originSessionId, result.optimized_prompt)
    } catch (error) {
      logger.error('Failed to optimize prompt:', error)
      // Restore the original prompt text so the user doesn't lose it.
      writeTextToSession(originSessionId, text)
      // Set a dismissible banner error on the origin session (W-34).
      const message = error instanceof Error && error.message
        ? `Optimization failed: ${error.message}`
        : 'Optimization failed — try again.'
      useChatInputStore.getState().setOptimizeError(originKey, message)
    } finally {
      useChatInputStore.getState().setOptimizing(originKey, false)
    }
  }, [editor, writeTextToSession])

  // Save the armed schedule — the toolbar's morphed Send→Clock button. This
  // BYPASSES handleSend entirely: no task starts, no optimistic user card.
  // For a NEW task the current draft text, its partitioned mentions, the
  // toolbar's model/reasoning selections and the origin session's pending
  // attachments freeze into the task (the backend's scheduled:changed event
  // then refreshes the Scheduled list); the input clears — the draft was
  // consumed by the freeze. For an EDIT the task's own frozen send
  // round-trips (message, mentions, model pin, workspace, workdirs,
  // attachments by ID) and only the schedule fields change. Failures land on
  // the dismissible send-error line (keyed to the origin session for a new
  // arm, the active session for an edit) and the arm SURVIVES so the user
  // can retry after fixing the cause.
  const scheduleSavingRef = useRef(false)
  const [scheduleSaving, setScheduleSaving] = useState(false)
  const handleScheduleSave = useCallback(async () => {
    const armed = useScheduleDraftStore.getState().armed
    if (armed === null || scheduleSavingRef.current) return
    scheduleSavingRef.current = true
    setScheduleSaving(true)
    // Error key: the origin session for a new arm (the same convention as
    // send errors — a mid-await session switch keeps the failure out of an
    // unrelated session's input); the active session for an edit arm (the
    // edit flow owns no session context of its own).
    const errorKey =
      armed.kind === 'new'
        ? armed.originSessionId ?? NULL_SESSION_KEY
        : useSessionStore.getState().activeSessionId ?? NULL_SESSION_KEY
    const setScheduleError = (message: string) => {
      useChatInputStore.getState().setSendError(errorKey, message)
    }
    try {
      let input: ScheduledTaskInput
      if (armed.kind === 'new') {
        const messageText = editor.getText().trim()
        if (messageText === '') {
          setScheduleError('Nothing to schedule — the draft is empty')
          return
        }
        if (
          armed.originSessionId !== null &&
          (useAttachmentsStore.getState().uploadsBySession[armed.originSessionId]?.length ?? 0) > 0
        ) {
          setScheduleError('Processing attachments — save unlocks when they finish')
          return
        }
        const projectId = useProjectStore.getState().activeProjectId
        if (projectId === null) {
          setScheduleError('Select or create a project before scheduling')
          return
        }
        const origin = armed.originSessionId
        const { selectedModel, selectedReasoning } = useInputModeStore.getState()
        const binding = useSessionStore.getState().sessions?.find((s) => s.id === origin)?.workspace_binding
        const pending = origin ? useSessionWorkspaceStore.getState().choices[origin] : undefined
        const workspace = binding?.kind === 'managed_worktree' && binding.branch
          ? { branch: binding.branch, create_branch: false, start_point: '' }
          : pendingWorkspaceToWire(pending) ?? undefined
        const [partitioned, dirs] = await Promise.all([
          partitionScheduleMentions(messageText, origin),
          origin ? listSessionWorkDirectories(origin) : [],
        ])
        if (useScheduleDraftStore.getState().armed !== armed) return
        if (partitioned.ambiguous.length > 0) {
          const list = partitioned.ambiguous.map((name) => `/${name}`).join(', ')
          setScheduleError(
            `Ambiguous mention: ${list} matches more than one catalog — use /agent: ${partitioned.ambiguous[0]}, /skill: ${partitioned.ambiguous[0]}, /mcp: ${partitioned.ambiguous[0]} or /command: ${partitioned.ambiguous[0]}`,
          )
          return
        }
        input = {
          project_id: projectId,
          name: armed.schedule.name.trim(),
          message_text: messageText,
          next_run_at: computeNextRunAt(armed.schedule),
          recurrence: buildRecurrence(armed.schedule),
          single_session: armed.schedule.singleSession,
          active_skills: partitioned.skills,
          active_agents: partitioned.agents,
          active_mcp_servers: partitioned.mcpServers,
          model_override: selectedModel ?? '',
          reasoning_effort: selectedReasoning ?? '',
          workspace: projectId === NO_PROJECT_ID ? undefined : workspace,
          workdirs: dirs.map(({ path, description }) => ({ path, description })),
          // The origin session's pending attachments freeze with the task
          // (the backend's read-only export); the session's own staged list
          // is left untouched.
          origin_session_id: armed.originSessionId ?? undefined,
        }
        const result = await createScheduledTask(input)
        // Partial success by design (the AttachFiles contract): surface
        // per-file freeze failures on the dismissible line — the task stands
        // with the successfully frozen set.
        const failures = result.failed_attachments ?? []
        if (failures.length > 0) {
          setScheduleError(
            `Attachment freeze failed: ${failures.map((f) => `${f.path} (${f.error})`).join('; ')}`,
          )
        }
        // Clear the input — the draft was consumed by the freeze. Routed
        // through writeTextToSession so the ORIGIN session's slice is
        // cleared even if the user switched sessions mid-await.
        writeTextToSession(armed.originSessionId, '')
      } else {
        const task = useScheduledStore.getState().taskById[armed.taskId ?? '']
        if (task === undefined) {
          setScheduleError('The scheduled task is not loaded — reopen the Scheduled list and try again')
          return
        }
        input = {
          project_id: task.project_id,
          name: armed.schedule.name.trim(),
          message_text: task.message_text,
          next_run_at: computeNextRunAt(armed.schedule),
          recurrence: buildRecurrence(armed.schedule),
          single_session: armed.schedule.singleSession,
          active_skills: [...task.params.active_skills],
          active_agents: [...task.params.active_agents],
          active_mcp_servers: [...task.params.active_mcp_servers],
          model_override: task.params.model_override,
          reasoning_effort: task.params.reasoning_effort,
          workspace: task.params.workspace,
          workdirs: [...task.params.workdirs],
          keep_attachment_ids: task.params.attachments.map((a) => a.id),
        }
        await updateScheduledTask(armed.taskId ?? '', input)
      }
      const drafts = useScheduleDraftStore.getState()
      if (drafts.armed === armed) drafts.disarm()
    } catch (err) {
      logger.error('Failed to save the scheduled task:', err)
      const message = err instanceof Error ? err.message : String(err)
      useChatInputStore.getState().setSendError(errorKey, message)
    } finally {
      scheduleSavingRef.current = false
      setScheduleSaving(false)
    }
  }, [editor, writeTextToSession])

  const submit = useCallback(() => useScheduleDraftStore.getState().armed
    ? handleScheduleSave()
    : handleSend(), [handleScheduleSave, handleSend])
  handleSendHolder.current = submit

  // Auto-dismiss the optimize error (inline + banner) after a few seconds.
  // The timeout clears the ACTIVE session's error only; a stale error on a
  // background session is cleared the same way once its session is active.
  useEffect(() => {
    if (!optimizeError) return
    const sid = activeSessionId
    const handle = window.setTimeout(() => {
      useChatInputStore.getState().setOptimizeError(sid ?? NULL_SESSION_KEY, null)
    }, 4000)
    return () => window.clearTimeout(handle)
  }, [optimizeError, activeSessionId])

  // Auto-dismiss the send error after a few seconds. The timeout clears the
  // ACTIVE session's error only; a stale error on a background session is
  // cleared the same way once its session is active.
  useEffect(() => {
    if (!sendError) return
    const sid = activeSessionId
    const handle = window.setTimeout(() => {
      useChatInputStore.getState().setSendError(sid ?? NULL_SESSION_KEY, null)
    }, 6000)
    return () => window.clearTimeout(handle)
  }, [sendError, activeSessionId])

  // Refocus the editor when switching back to chat mode.
  useEffect(() => {
    if (mode === 'chat') {
      editor.focus()
    }
  }, [mode, editor])

  return {
    editor,
    hasContent,
    isOptimizing,
    optimizeError,
    sendError,
    showCancel,
    isInputDisabled,
    isNoProject,
    taskActive,
    paused,
    pausing,
    compacting,
    attachmentsUploading,
    scheduleSaving,
    mode,
    setMode,
    height,
    setHeight,
    isExpanded,
    toggleExpanded,
    activeSessionId,
    handleSend: submit,
    handleOptimize,
    handleScheduleSave,
    handlePause,
    handleResume,
    cancel,
  }
}
