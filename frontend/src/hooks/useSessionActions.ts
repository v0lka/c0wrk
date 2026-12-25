// Shared session CRUD + rename logic for sidebar session lists.
//
// Both the dropdown SessionSelector (CODE mode) and the flat SessionList
// (CHAT mode) need the same operations: create / delete / archive / pin /
// fork / rename. Extracting them here keeps a single source of truth and
// avoids duplicating the API wiring and error handling.
//
// Rename is stateful: callers render the rename input themselves (the
// dropdown replaces itself with an input; the flat list renders the input
// inline in the row). This hook owns only the state + async commit.
//
// Archive/delete are gated on confirmation for busy sessions: a session with
// a running, paused, unfinished (resumable), or HITL-blocked ('pending') task
// has its task cancelled by the backend first, which is destructive to the
// resumable state, so we ask first.

import { useState, useRef, useCallback } from 'react'
import type { RefObject } from 'react'
import { useSessionStore } from '@/stores/sessionStore'
import { useProjectStore, selectIsNoProject } from '@/stores/projectStore'
import { useSessionWorkspaceStore } from '@/stores/sessionWorkspaceStore'
import { useChatStore } from '@/stores/chatStore'
import { useTerminalRegistryStore } from '@/stores/terminalRegistryStore'
import { useChatInputStore } from '@/stores/chatInputStore'
import { useAttachmentsStore } from '@/stores/attachmentsStore'
import { useBookmarkStore } from '@/stores/bookmarkStore'
import { useE2SStore } from '@/stores/e2sStore'
import { isSessionBusy } from '@/hooks/useSessionStatusIndicator'
import {
  createSession,
  renameSession,
  archiveSession,
  archiveSessionWithOptions,
  deleteSession,
  deleteSessionWithOptions,
  forkSession,
  pinSession,
} from '@/api/sessions'
import { parseSessionDeleteBlock, type SessionDeleteBlock } from '@/lib/sessionDeleteBlock'
import type { SessionDeleteOptionsUI } from '@/types/api'
import { emit } from '@/api/runtime'
import { logger } from '@/lib/logger'

/** A destructive action held for user confirmation before execution. */
export interface PendingSessionAction {
  kind: 'archive' | 'delete'
  sessionId: string
  sessionName: string
  /** Current archived state — only meaningful for 'archive' (false = archiving). */
  isArchived: boolean
  /**
   * Group targeting (branch-group actions): when set, confirmation applies the
   * operation to EVERY id here; `sessionName` is the group label — the branch
   * name — and `sessionId` is just the first member (kept for compatibility).
   */
  sessionIds?: string[]
}

/**
 * A destructive action the backend refused until an explicit decision about
 * the session's managed worktree is made — `kind` names which gesture was
 * refused (delete or archive; ADR-169 D2 gave archiving the same release
 * pre-flight and typed block as deletion). The refused session (plus, for a
 * group confirmation, every member still pending when the refusal hit) is
 * parked here — NOTHING has been deleted or archived; the whole set stays
 * intact and retryable with the named decision. Cleared by {@link
 * SessionActions.confirmBlockedAction} on success or {@link
 * SessionActions.cancelBlockedAction} on dismiss.
 */
export interface BlockedSessionAction {
  /** Which gesture was refused — drives the dialog copy and the retry RPC. */
  kind: 'delete' | 'archive'
  /** Sessions still to act on — the refused one first. */
  sessionIds: string[]
  /** Display label: the session name, or the branch name for a group action. */
  sessionName: string
  /** The backend's human-readable refusal explanation. */
  reason: string
  /** Names the decision that unblocks (`confirm_uncommitted_loss` or
   *  `unlock_locked_tree`) — the `SessionDeleteOptionsUI` field to set true. */
  option: string
}

export interface SessionActions {
  /** Last session-creation error, surfaced inline in the list header. */
  createError: string | null
  clearCreateError: () => void
  /** Id of the session currently being renamed, or null. */
  renamingId: string | null
  renameValue: string
  setRenameValue: (value: string) => void
  /** Ref to attach to whichever rename input is currently mounted. */
  renameRef: RefObject<HTMLInputElement | null>
  startRename: (id: string, currentName: string) => void
  commitRename: () => Promise<void>
  cancelRename: () => void
  handleNewSession: () => Promise<void>
  /**
   * Arm a New-Session draft pinned to an existing managed branch (the
   * session selector's grouped view offers this per branch row). No-op
   * outside CODE projects.
   */
  handleNewSessionOnBranch: (branch: string) => void
  handleDelete: (id: string) => Promise<void>
  handleArchive: (id: string, isArchived: boolean) => Promise<void>
  handlePin: (id: string, isPinned: boolean) => Promise<void>
  handleFork: (id: string) => Promise<void>
  /**
   * Archive every member of a branch group; arms confirmation whenever the
   * group holds more than one member (one click would archive N sessions) or
   * the lone member is busy.
   */
  handleArchiveGroup: (branch: string, ids: string[]) => Promise<void>
  /** Restore (unarchive) every member of an ARCHIVED branch group — non-destructive, never asks. */
  handleUnarchiveGroup: (branch: string, ids: string[]) => Promise<void>
  /** Delete every member of a branch group; always asks first. */
  handleDeleteGroup: (branch: string, ids: string[]) => Promise<void>
  /** Pending destructive action awaiting confirmation, or null. */
  pendingAction: PendingSessionAction | null
  /** Execute the pending action (user confirmed). */
  confirmPendingAction: () => Promise<void>
  /** Dismiss the pending action (user cancelled). */
  cancelPendingAction: () => void
  /**
   * A destructive action the backend refused pending an explicit worktree
   * decision (`session deletion blocked: …` — the typed block shared by
   * deletion and archiving, ADR-169 D2), parked with everything still to act
   * on — null when nothing is parked. The parking never touches the session
   * list: a blocked refusal deletes and archives nothing.
   */
  blockedAction: BlockedSessionAction | null
  /**
   * Message of the last NON-blocked failure during
   * {@link confirmBlockedAction} — surfaced inline; the parked state stays so
   * the user can retry or cancel. Reset on the next confirm/cancel/park.
   */
  blockedActionError: string | null
  /** Re-issue the parked action carrying the user's explicit decisions.
   *  Each success runs the same finalization as the plain gesture (delete:
   *  full teardown; archive: the read-only flag flip); a renewed refusal
   *  refreshes the parked reason/option; any other failure parks an inline
   *  {@link blockedActionError}. */
  confirmBlockedAction: (options: SessionDeleteOptionsUI) => Promise<void>
  /** Dismiss the parked blocked action — deletes and archives nothing,
   *  clears the parked state and any inline error. */
  cancelBlockedAction: () => void
}

export function useSessionActions(): SessionActions {
  const addSession = useSessionStore((s) => s.addSession)
  const removeSession = useSessionStore((s) => s.removeSession)
  const updateSession = useSessionStore((s) => s.updateSession)
  const selectSession = useSessionStore((s) => s.selectSession)

  const [createError, setCreateError] = useState<string | null>(null)
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameValue, setRenameValue] = useState('')
  const [pendingAction, setPendingAction] = useState<PendingSessionAction | null>(null)
  const [blockedAction, setBlockedAction] = useState<BlockedSessionAction | null>(null)
  const [blockedActionError, setBlockedActionError] = useState<string | null>(null)
  const renameRef = useRef<HTMLInputElement>(null)

  const handleNewSession = useCallback(async () => {
    setCreateError(null)
    // The draft-free creation flow (ADR-091): EVERY "New Session" eagerly
    // creates the session row — a CODE session is born LOCAL (the project
    // checkout), exactly like a CHAT (No Project) session, and is fast
    // because nothing is provisioned. A worktree session is born at the
    // session's FIRST send: pick the branch in the chat toolbar's workspace
    // selector (or via the per-branch gesture below) and the choice rides
    // on the first message (SendMessage's workspace argument). There is no
    // draft state: the session always exists from the gesture onward.
    try {
      const session = await createSession()
      addSession(session)
      // A brand-new session is born with a CONFIRMED-EMPTY transcript: the
      // workspace selector's freshness contract needs the index to exist from
      // birth — an absent index reads as "history not loaded" and keeps the
      // picker locked behind the permanent pin until the history loader
      // settles. The ChatArea's unconditional empty merge covers this too;
      // seeding here closes that birth window (ADR-091).
      useChatStore.getState().ensureEmptyTranscript(session.id)
      // A newly created session becomes the visible active one — an explicit
      // activation, so persist it as the project's saved session right away
      // (otherwise an app restart would restore a different session).
      selectSession(session.id, session.project_id)
    } catch (error) {
      const message = error instanceof Error ? error.message : String(error)
      logger.error('Failed to create session:', error)
      setCreateError(message)
    }
  }, [addSession, selectSession])

  /**
   * "New session on branch X" (the session selector's grouped view offers
   * this per branch row). The same eager creation as {@link handleNewSession}
   * — the row is born immediately (local) — plus the fresh session's PENDING
   * workspace choice preset to the branch: the first send then provisions
   * the managed worktree (or ADOPTS the branch's existing managed tree,
   * ADR-082) and the session executes there. Outside a CODE project the
   * gesture has no meaning (no worktrees) and is a deliberate no-op.
   */
  const handleNewSessionOnBranch = useCallback(
    (branch: string) => {
      setCreateError(null)
      const projectState = useProjectStore.getState()
      const projectId = projectState.activeProjectId
      if (projectId === null || selectIsNoProject(projectState)) return
      void (async () => {
        try {
          const session = await createSession()
          addSession(session)
          // Seed the confirmed-empty index synchronously so the picker is
          // ARMED from birth: an absent index reads as "history not loaded",
          // which renders the permanent pin instead of the picker and hides
          // the preset choice below until the history loader settles
          // (ADR-091). The preset itself lives in sessionWorkspaceStore and
          // is only dropped on proof that the fresh window closed.
          useChatStore.getState().ensureEmptyTranscript(session.id)
          selectSession(session.id, session.project_id)
          // Preset the fresh window's pending choice: the FIRST send to this
          // session provisions (or adopts) the tree on `branch`.
          useSessionWorkspaceStore
            .getState()
            .setChoice(session.id, { kind: 'branch', branch, createBranch: false, startPoint: '' })
        } catch (error) {
          const message = error instanceof Error ? error.message : String(error)
          logger.error('Failed to create session on branch:', error)
          setCreateError(message)
        }
      })()
    },
    [addSession, selectSession],
  )

  /**
   * Shared post-delete cleanup — runs ONLY after the backend confirmed the
   * deletion. A blocked refusal must never reach this: it parks
   * {@link BlockedSessionAction} state instead, leaving the session fully
   * listed and retryable.
   */
  const finalizeDeletedSession = useCallback(
    (id: string) => {
      removeSession(id)
      // The backend stopped this session's terminal PTY in DeleteSession;
      // drop its (now-dead) instance from the app-lifetime registry.
      useTerminalRegistryStore.getState().removeInstances([id])
      // Drop the deleted session's chat-input slice (draft, optimize flag,
      // optimize error) so the per-session map stays bounded.
      useChatInputStore.getState().dropSessions([id])
      // Drop its pending-attachment slice + transient image-error banner
      // for the same reason (namesById stays — committed names remain
      // resolvable for tool cards).
      useAttachmentsStore.getState().dropSessions([id])
      // Drop the deleted session's bookmarks so the per-session map stays
      // bounded (the backend already cascade-deleted them from the DB).
      useBookmarkStore.getState().clearSession(id)
      // Drop its E2S execution-state snapshot (live-only stream — a deleted
      // session never re-emits e2s_state, so the entry would go stale).
      useE2SStore.getState().clearSession(id)
      // Drop its saved chat scroll position — the session is gone, and the
      // entry would otherwise keep the per-session map growing.
      useChatStore.getState().clearScrollPosition(id)
      // Drop the chatStore per-session slice wholesale (historyLoaded
      // marker, token totals, …): the common single delete previously
      // leaked the historyLoaded marker for the app lifetime, contradicting
      // the store's own dropSessions contract (CS #14).
      useChatStore.getState().dropSessions([id])
      // Drop its pending workspace choice (a fresh session deleted before
      // its first send) — the per-session map stays bounded.
      useSessionWorkspaceStore.getState().dropSessions([id])
      // Drop its step context fill + per-step token totals for the same
      // reason — one action clears both session-keyed maps (a deleted
      // session never re-emits context_fill, so the entries would go stale).
      useChatStore.getState().clearStepContextFill(id)
    },
    [removeSession],
  )

  /**
   * Delete ONE session and, on success, run the shared finalization.
   * A structured refusal (`session deletion blocked: <reason> (confirm via
   * <option>)`) is recognized and returned to the caller — nothing was
   * deleted, and the caller parks it as blocked-action state. Any other
   * failure surfaces the backend's message through the app-wide
   * runtime_error toast (a bare console log would leave the click feeling
   * dead — the session stays listed with no visible feedback), logs, and
   * reports 'failed'; the session stays listed.
   */
  const attemptDelete = useCallback(
    async (
      id: string,
    ): Promise<{ status: 'deleted' } | { status: 'blocked'; block: SessionDeleteBlock } | { status: 'failed' }> => {
      try {
        await deleteSession(id)
        finalizeDeletedSession(id)
        return { status: 'deleted' }
      } catch (error) {
        const block = parseSessionDeleteBlock(error)
        if (block !== null) return { status: 'blocked', block }
        const message = error instanceof Error ? error.message : String(error)
        const name = useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
        emit('runtime_error', { id: crypto.randomUUID(), message: `Failed to delete "${name}": ${message}` })
        logger.error('Failed to delete session:', error)
        return { status: 'failed' }
      }
    },
    [finalizeDeletedSession],
  )

  /** Delete one session, parking a blocked refusal as singleton state (the
   *  label is the session's own name). Used by the direct (non-group)
   *  gestures; group confirmations park via {@link confirmPendingAction},
   *  which needs the group's remaining ids in the parked state. */
  const performDelete = useCallback(
    async (id: string) => {
      const result = await attemptDelete(id)
      if (result.status !== 'blocked') return
      const name =
        useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
      setBlockedActionError(null)
      setBlockedAction({
        kind: 'delete',
        sessionIds: [id],
        sessionName: name,
        reason: result.block.reason,
        option: result.block.option,
      })
    },
    [attemptDelete],
  )

  /**
   * Archive/unarchive ONE session and, on success, flip the row's flag.
   * Archiving runs the managed-worktree release pre-flight (ADR-169 D2), so
   * a dirty or locked tree refuses with the SAME typed block as deletion —
   * recognized here and parked; the session, its tree and its branch stay
   * fully intact and retryable. Unarchiving is the flag flip and never
   * blocks (the parse simply cannot match its errors). Any other failure
   * surfaces through the runtime_error toast (the visible-failure pattern of
   * {@link attemptDelete}) instead of a silent console log — a dead click
   * with the session still listed is the worst outcome.
   */
  const attemptArchive = useCallback(
    async (
      id: string,
      isArchived: boolean,
    ): Promise<{ status: 'archived' } | { status: 'blocked'; block: SessionDeleteBlock } | { status: 'failed' }> => {
      try {
        await archiveSession(id)
        updateSession(id, { archived: !isArchived })
        return { status: 'archived' }
      } catch (error) {
        const block = parseSessionDeleteBlock(error)
        if (block !== null) return { status: 'blocked', block }
        const message = error instanceof Error ? error.message : String(error)
        const name = useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
        emit('runtime_error', { id: crypto.randomUUID(), message: `Failed to archive "${name}": ${message}` })
        logger.error('Failed to archive session:', error)
        return { status: 'failed' }
      }
    },
    [updateSession],
  )

  /** Archive/unarchive one session, parking a blocked refusal as singleton
   *  state (the label is the session's own name). Used by the direct
   *  (non-group) gestures; group confirmations park via
   *  {@link confirmPendingAction}. */
  const performArchive = useCallback(
    async (id: string, isArchived: boolean) => {
      const result = await attemptArchive(id, isArchived)
      if (result.status !== 'blocked') return
      const name =
        useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
      setBlockedActionError(null)
      setBlockedAction({
        kind: 'archive',
        sessionIds: [id],
        sessionName: name,
        reason: result.block.reason,
        option: result.block.option,
      })
    },
    [attemptArchive],
  )

  const handleDelete = useCallback(
    async (id: string) => {
      // Deleting a busy session cancels its task first (destructive to any
      // resumable state), so ask for confirmation before proceeding.
      if (isSessionBusy(id)) {
        const name = useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
        setPendingAction({ kind: 'delete', sessionId: id, sessionName: name, isArchived: false })
        return
      }
      await performDelete(id)
    },
    [performDelete],
  )

  const handleArchive = useCallback(
    async (id: string, isArchived: boolean) => {
      // Only archiving (not unarchiving) can cancel a running/unfinished task.
      if (!isArchived && isSessionBusy(id)) {
        const name = useSessionStore.getState().sessions?.find((s) => s.id === id)?.name ?? id
        setPendingAction({ kind: 'archive', sessionId: id, sessionName: name, isArchived })
        return
      }
      await performArchive(id, isArchived)
    },
    [performArchive],
  )

  const handlePin = useCallback(
    async (id: string, isPinned: boolean) => {
      try {
        await pinSession(id)
        updateSession(id, { pinned: !isPinned })
      } catch (error) {
        logger.error('Failed to pin session:', error)
      }
    },
    [updateSession],
  )

  const handleArchiveGroup = useCallback(
    async (branch: string, ids: string[]) => {
      // Branch groups only ever hold non-archived sessions (archived ones land
      // in the separate Archived bucket), so a group action always archives.
      // Archiving cancels any running/unfinished task per member — confirm
      // whenever the blast radius exceeds one session (a multi-member group
      // archives N sessions in one click, busy or not) and, for a lone
      // member, when it is busy (the same guard as the per-row action).
      if (ids.length > 1 || ids.some((id) => isSessionBusy(id))) {
        setPendingAction({ kind: 'archive', sessionId: ids[0] ?? '', sessionName: branch, isArchived: false, sessionIds: ids })
        return
      }
      for (const id of ids) await performArchive(id, false)
    },
    [performArchive],
  )

  const handleUnarchiveGroup = useCallback(
    async (_branch: string, ids: string[]) => {
      // Restoring is non-destructive (nothing is cancelled), so it never asks.
      // Each perform* catches its own error, so one failure never breaks the loop.
      for (const id of ids) await performArchive(id, true)
    },
    [performArchive],
  )

  const handleDeleteGroup = useCallback(
    async (branch: string, ids: string[]) => {
      // Deleting always cancels tasks and destroys sessions — always ask,
      // regardless of busy state; the pending action targets the whole group.
      setPendingAction({ kind: 'delete', sessionId: ids[0] ?? '', sessionName: branch, isArchived: false, sessionIds: ids })
    },
    [],
  )

  const handleFork = useCallback(
    async (id: string) => {
      try {
        const forked = await forkSession(id)
        addSession(forked)
        // Forking activates the fork — persist it as the saved session (same
        // reasoning as handleNewSession).
        selectSession(forked.id, forked.project_id)
      } catch (error) {
        logger.error('Failed to fork session:', error)
      }
    },
    [addSession, selectSession],
  )

  const confirmPendingAction = useCallback(async () => {
    if (!pendingAction) return
    const { kind, sessionId, sessionName, isArchived, sessionIds } = pendingAction
    setPendingAction(null)
    // Group actions (sessionIds set) apply the operation to EVERY member;
    // a per-member failure never breaks the loop. A BLOCKED action does:
    // the refusal names a decision about that member's managed worktree, so
    // the rest of the group is parked with it (the refused member first) —
    // nothing further is deleted or archived until the user decides.
    const ids = sessionIds ?? [sessionId]
    for (const [index, id] of ids.entries()) {
      if (kind === 'delete') {
        const result = await attemptDelete(id)
        if (result.status === 'blocked') {
          setBlockedActionError(null)
          setBlockedAction({
            kind: 'delete',
            sessionIds: ids.slice(index),
            sessionName,
            reason: result.block.reason,
            option: result.block.option,
          })
          return
        }
      } else {
        // Archiving runs the same release pre-flight as deletion
        // (ADR-169 D2): a dirty or locked tree refuses mid-group too.
        const result = await attemptArchive(id, isArchived)
        if (result.status === 'blocked') {
          setBlockedActionError(null)
          setBlockedAction({
            kind: 'archive',
            sessionIds: ids.slice(index),
            sessionName,
            reason: result.block.reason,
            option: result.block.option,
          })
          return
        }
      }
    }
  }, [pendingAction, attemptDelete, attemptArchive])

  const cancelPendingAction = useCallback(() => setPendingAction(null), [])

  /**
   * Re-issue every parked action carrying the user's explicit decisions
   * (the flag named by `blockedAction.option` set true) — deletion retries
   * through `deleteSessionWithOptions`, archiving through
   * `archiveSessionWithOptions` (ADR-169 D2). Success runs the shared
   * finalization per member (delete: the full teardown; archive: the
   * read-only flag flip); a RENEWED refusal means another decision is still
   * missing — the parked state is refreshed in place (remaining ids, new
   * reason/option) and nothing is cleared; any other failure parks an inline
   * error message while the parked state stays retryable — shrunk to the
   * failed member and the rest, exactly like the renewed-refusal branch.
   * Succeeded members MUST leave the park: `archiveSessionWithOptions` is a
   * toggle, so re-issuing it for an already-archived member would silently
   * un-archive it (and a re-issued delete would fail "session not found"
   * forever). Only when the whole parked set is gone is the state released.
   */
  const confirmBlockedAction = useCallback(
    async (options: SessionDeleteOptionsUI) => {
      if (!blockedAction) return
      const { kind, sessionIds, sessionName, reason, option } = blockedAction
      setBlockedActionError(null)
      for (const [index, id] of sessionIds.entries()) {
        try {
          if (kind === 'delete') {
            await deleteSessionWithOptions(id, options)
            finalizeDeletedSession(id)
          } else {
            // A blocked ARCHIVE is always the archiving direction (the
            // release gate refuses only it), so the retry flips archived on.
            await archiveSessionWithOptions(id, options)
            updateSession(id, { archived: true })
          }
        } catch (error) {
          const block = parseSessionDeleteBlock(error)
          if (block !== null) {
            setBlockedAction({
              kind,
              sessionIds: sessionIds.slice(index),
              sessionName,
              reason: block.reason,
              option: block.option,
            })
            return
          }
          const message = error instanceof Error ? error.message : String(error)
          logger.error(
            kind === 'delete' ? 'Failed to delete session:' : 'Failed to archive session:',
            error,
          )
          // Shrink the park to the failed member and everything after it,
          // mirroring the renewed-refusal branch: members before `index`
          // already succeeded, and the parked set must hold ONLY sessions
          // still to act on (the `sessionIds` contract). Leaving a succeeded
          // member parked would re-issue its RPC on the next confirm — and
          // archiveSessionWithOptions is a TOGGLE, so an already-archived
          // member would silently flip back to live (a re-issued delete
          // would fail "session not found" and re-park the same error
          // forever). The parked reason/option stay armed for the retry.
          setBlockedAction({
            kind,
            sessionIds: sessionIds.slice(index),
            sessionName,
            reason,
            option,
          })
          setBlockedActionError(message)
          return
        }
      }
      setBlockedAction(null)
    },
    [blockedAction, finalizeDeletedSession, updateSession],
  )

  const cancelBlockedAction = useCallback(() => {
    setBlockedAction(null)
    setBlockedActionError(null)
  }, [])

  const startRename = useCallback((id: string, currentName: string) => {
    setRenamingId(id)
    setRenameValue(currentName)
    setTimeout(() => renameRef.current?.focus(), 50)
  }, [])

  const commitRename = useCallback(async () => {
    if (!renamingId || !renameValue.trim()) {
      setRenamingId(null)
      return
    }
    try {
      await renameSession(renamingId, renameValue.trim())
      updateSession(renamingId, { name: renameValue.trim() })
    } catch (error) {
      logger.error('Failed to rename session:', error)
    }
    setRenamingId(null)
  }, [renamingId, renameValue, updateSession])

  const cancelRename = useCallback(() => setRenamingId(null), [])
  const clearCreateError = useCallback(() => setCreateError(null), [])

  return {
    createError,
    clearCreateError,
    renamingId,
    renameValue,
    setRenameValue,
    renameRef,
    startRename,
    commitRename,
    cancelRename,
    handleNewSession,
    handleNewSessionOnBranch,
    handleDelete,
    handleArchive,
    handlePin,
    handleFork,
    handleArchiveGroup,
    handleUnarchiveGroup,
    handleDeleteGroup,
    pendingAction,
    confirmPendingAction,
    cancelPendingAction,
    blockedAction,
    blockedActionError,
    confirmBlockedAction,
    cancelBlockedAction,
  }
}
