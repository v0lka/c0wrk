// Shared scheduled-task row actions for both session-list surfaces — the
// flat CHAT SessionList and the dropdown CODE SessionSelector: the inline
// rename editor state plus the Pin/Delete row gestures.
//
// Refresh contract (scheduledStore): NO mutation writes the store locally —
// every mutating RPC makes the backend emit `scheduled:changed`, and the
// App-root sync hook turns that event into a refetch of the active
// project's list. The handlers here only CALL the RPC and surface
// failures; the list updates through the store's single refresh path.
//
// Rename mirrors useSessionActions' session rename: the host swaps the
// renaming row for an editor (Enter/blur commit, Escape cancels); commit
// trims and an empty value cancels. Pin/Delete/Rename failures surface
// through the app-wide runtime_error toast (the same visible-failure
// contract useSessionActions holds for delete/archive — a dead click with
// the task still listed is the worst outcome) and log through the shared
// logger; the editor clears either way.

import { useState, useRef, useCallback } from 'react'
import type { RefObject } from 'react'
import { deleteScheduledTask, pinScheduledTask, renameScheduledTask } from '@/api/scheduled'
import { useScheduledStore } from '@/stores/scheduledStore'
import { emit } from '@/api/runtime'
import { logger } from '@/lib/logger'

export interface ScheduledTaskActions {
  /** Id of the task whose row is currently the rename editor, or null. */
  renamingTaskId: string | null
  renameValue: string
  setRenameValue: (value: string) => void
  /** Ref to attach to whichever rename input is currently mounted. */
  renameRef: RefObject<HTMLInputElement | null>
  startRename: (taskId: string, currentName: string) => void
  commitRename: () => Promise<void>
  cancelRename: () => void
  /** Flip the list-ordering flag — the RPC carries the TARGET state. */
  handlePin: (taskId: string, isPinned: boolean) => Promise<void>
  handleDelete: (taskId: string) => Promise<void>
}

/** The task's display name for an error message — the store's loaded
 *  record, falling back to the raw id (a task deleted elsewhere already). */
function taskNameOf(taskId: string): string {
  return useScheduledStore.getState().taskById[taskId]?.name ?? taskId
}

/** One failed gesture → the app-wide runtime_error toast + an error log. */
function reportFailure(what: string, taskId: string, error: unknown): void {
  const message = error instanceof Error ? error.message : String(error)
  emit('runtime_error', {
    id: crypto.randomUUID(),
    message: `Failed to ${what} "${taskNameOf(taskId)}": ${message}`,
  })
  logger.error(`Failed to ${what} scheduled task:`, error)
}

export function useScheduledTaskActions(): ScheduledTaskActions {
  const [renamingTaskId, setRenamingTaskId] = useState<string | null>(null)
  const [renameValue, setRenameValue] = useState('')
  const renameRef = useRef<HTMLInputElement>(null)

  const startRename = useCallback((taskId: string, currentName: string) => {
    setRenamingTaskId(taskId)
    setRenameValue(currentName)
    setTimeout(() => renameRef.current?.focus(), 50)
  }, [])

  const commitRename = useCallback(async () => {
    if (renamingTaskId === null) return
    const taskId = renamingTaskId
    const name = renameValue.trim()
    // An empty name cancels (the same rule as the session rename).
    if (name === '') {
      setRenamingTaskId(null)
      return
    }
    try {
      await renameScheduledTask(taskId, name)
      // No local echo: the backend's scheduled:changed drives the refetch.
    } catch (error) {
      reportFailure('rename', taskId, error)
    }
    setRenamingTaskId(null)
  }, [renamingTaskId, renameValue])

  const cancelRename = useCallback(() => setRenamingTaskId(null), [])

  const handlePin = useCallback(async (taskId: string, isPinned: boolean) => {
    try {
      await pinScheduledTask(taskId, !isPinned)
    } catch (error) {
      reportFailure(isPinned ? 'unpin' : 'pin', taskId, error)
    }
  }, [])

  const handleDelete = useCallback(async (taskId: string) => {
    try {
      await deleteScheduledTask(taskId)
    } catch (error) {
      reportFailure('delete', taskId, error)
    }
  }, [])

  return {
    renamingTaskId,
    renameValue,
    setRenameValue,
    renameRef,
    startRename,
    commitRename,
    cancelRename,
    handlePin,
    handleDelete,
  }
}
