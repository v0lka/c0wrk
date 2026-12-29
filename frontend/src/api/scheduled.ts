// Scheduled-task API wrappers — the CRUD the schedule dialog and the task
// list consume, plus the one-shot title suggestion. Responses are validated
// with the guards from @/types/guards: list reads degrade to [] on a
// malformed payload, single-item reads throw. Every mutating RPC makes the
// backend emit the global `scheduled:changed` event, which the scheduled
// store's sync hook turns into a refetch — so no wrapper needs its own
// refresh-on-success.

import { getApp } from './runtime'
import { logger } from '@/lib/logger'
import {
  isArrayOf,
  isSessionInfo,
  isScheduledRunInfo,
  isScheduledTaskInfo,
  isScheduledTaskSaveResult,
} from '@/types/guards'
import type {
  ScheduledRunInfo,
  ScheduledTaskInfo,
  ScheduledTaskInput,
  ScheduledTaskSaveResult,
  ScheduledTaskWorkDir,
  SessionInfo,
} from '@/types/models'

export async function getScheduledTasks(projectId: string): Promise<ScheduledTaskInfo[]> {
  try {
    const app = getApp()
    const result = await app.GetScheduledTasks(projectId)
    if (!isArrayOf(result, isScheduledTaskInfo)) {
      logger.error('getScheduledTasks: unexpected response shape, returning []', result)
      return []
    }
    return result
  } catch (err) {
    logger.error('Failed to list scheduled tasks:', err)
    throw err
  }
}

export async function createScheduledTask(input: ScheduledTaskInput): Promise<ScheduledTaskSaveResult> {
  try {
    const app = getApp()
    const result = await app.CreateScheduledTask(input)
    if (!isScheduledTaskSaveResult(result)) {
      throw new Error('createScheduledTask: backend returned invalid data')
    }
    return result
  } catch (err) {
    logger.error('Failed to create scheduled task:', err)
    throw err
  }
}

export async function updateScheduledTask(
  taskId: string,
  input: ScheduledTaskInput,
): Promise<ScheduledTaskSaveResult> {
  try {
    const app = getApp()
    const result = await app.UpdateScheduledTask(taskId, input)
    if (!isScheduledTaskSaveResult(result)) {
      throw new Error('updateScheduledTask: backend returned invalid data')
    }
    return result
  } catch (err) {
    logger.error('Failed to update scheduled task:', err)
    throw err
  }
}

export async function prepareScheduledTaskDraft(
  taskId: string, projectId: string, keepIds: string[], paths: string[], dirs: readonly ScheduledTaskWorkDir[],
): Promise<SessionInfo> {
  const result = await getApp().PrepareScheduledTaskDraft(taskId, projectId, keepIds, paths, dirs)
  if (!isSessionInfo(result) || !result.id || result.project_id !== projectId || result.scheduled_task_id) {
    throw new Error('prepareScheduledTaskDraft: invalid draft session')
  }
  return result
}

export async function deleteScheduledTask(taskId: string): Promise<void> {
  try {
    const app = getApp()
    await app.DeleteScheduledTask(taskId)
  } catch (err) {
    logger.error('Failed to delete scheduled task:', err)
    throw err
  }
}

export async function listScheduledTaskRuns(taskId: string): Promise<ScheduledRunInfo[]> {
  try {
    const app = getApp()
    const result = await app.ListScheduledTaskRuns(taskId)
    if (!isArrayOf(result, isScheduledRunInfo)) {
      logger.error('listScheduledTaskRuns: unexpected response shape, returning []', result)
      return []
    }
    return result
  } catch (err) {
    logger.error('Failed to list scheduled task runs:', err)
    throw err
  }
}

export async function renameScheduledTask(taskId: string, name: string): Promise<void> {
  try {
    const app = getApp()
    await app.RenameScheduledTask(taskId, name)
  } catch (err) {
    logger.error('Failed to rename scheduled task:', err)
    throw err
  }
}

export async function pinScheduledTask(taskId: string, pinned: boolean): Promise<void> {
  try {
    const app = getApp()
    await app.PinScheduledTask(taskId, pinned)
  } catch (err) {
    logger.error('Failed to pin scheduled task:', err)
    throw err
  }
}

export async function cancelScheduledTaskTitle(requestId: string): Promise<void> {
  await getApp().CancelScheduledTaskTitle(requestId)
}

/** An explicitly cancelled suggestion returns an empty string. */
export async function suggestScheduledTaskTitle(messageText: string, requestId: string): Promise<string> {
  try {
    const app = getApp()
    const result = await app.SuggestScheduledTaskTitle(messageText, requestId)
    if (typeof result !== 'string') {
      throw new Error('suggestScheduledTaskTitle: backend returned invalid data')
    }
    return result
  } catch (err) {
    logger.error('Failed to suggest scheduled task title:', err)
    throw err
  }
}
