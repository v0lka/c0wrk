import { create } from 'zustand'
import type { PendingWorkspace } from './sessionWorkspaceStore'
import type { ScheduledRunInfo, ScheduledTaskInfo, ScheduledTaskWorkDir } from '@/types/models'

// One transient buffer shared with the branch picker and workdirs modal.
// Never writes the session's workspace, model preferences or staged files.
interface TaskEdits {
  taskId: string | null
  model: string | null
  reasoning: string | null
  workdirs: readonly ScheduledTaskWorkDir[]
  workspace: PendingWorkspace
  removedAttachmentIds: string[]
  newAttachmentPaths: string[]
}

interface EditActions {
  beginEdit: (task: ScheduledTaskInfo) => void
  endEdit: () => void
  setModel: (model: string | null) => void
  setReasoning: (reasoning: string | null) => void
  setAttachmentRemoved: (id: string, removed: boolean) => void
  addAttachmentPaths: (paths: string[]) => void
  removeAttachmentPath: (path: string) => void
  setWorkdirs: (workdirs: readonly ScheduledTaskWorkDir[]) => void
  setWorkspace: (workspace: PendingWorkspace) => void
}

const empty: TaskEdits = {
  taskId: null, model: null, reasoning: null, workdirs: [], workspace: { kind: 'local' },
  removedAttachmentIds: [], newAttachmentPaths: [],
}

export const useScheduledTaskEditStore = create<TaskEdits & EditActions>((set) => ({
  ...empty,
  beginEdit: ({ id, params }) => {
    const w = params.workspace
    set({
      ...empty,
      taskId: id,
      model: params.model_override || null,
      reasoning: params.reasoning_effort || null,
      workdirs: params.workdirs,
      workspace: w ? { kind: 'branch', branch: w.branch, createBranch: w.create_branch, startPoint: w.start_point } : empty.workspace,
    })
  },
  endEdit: () => set(empty),
  setModel: (model) => set({ model }),
  setReasoning: (reasoning) => set({ reasoning }),
  setAttachmentRemoved: (id, removed) => set(({ removedAttachmentIds: ids }) => ({
    removedAttachmentIds: removed ? [...ids, id] : ids.filter((x) => x !== id),
  })),
  addAttachmentPaths: (paths) => set((s) => ({ newAttachmentPaths: [...new Set([...s.newAttachmentPaths, ...paths])] })),
  removeAttachmentPath: (path) => set((s) => ({ newAttachmentPaths: s.newAttachmentPaths.filter((p) => p !== path) })),
  setWorkdirs: (workdirs) => set({ workdirs }),
  setWorkspace: (workspace) => set({ workspace }),
}))

export function useScheduledTaskEditTaskId() {
  return useScheduledTaskEditStore((s) => s.taskId)
}

export function useScheduledTaskEditWorkspace() {
  return useScheduledTaskEditStore((s) => s.workspace)
}

/** Do not mistake a failed attempt without a session for an instance.
 *  Until the full ledger arrives, keep an uncertain binding read-only. */
export function isTaskWorkspaceLocked(task: ScheduledTaskInfo, runs: readonly ScheduledRunInfo[] = []): boolean {
  const { dispatched, total, last } = task.runs
  if (dispatched > 0 || last?.session_id) return true
  if (total === 1 && last !== undefined) return false
  return runs.length < total || runs.some((run) => Boolean(run.session_id))
}
