// @vitest-environment jsdom
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'
import { ScheduledTaskPanel } from './ScheduledTaskPanel'
import { ChatInputToolbar } from './ChatInputToolbar'
import { ScheduledTaskAttachmentChips } from './ScheduledTaskAttachmentChips'
import { WorkDirsModal } from './WorkDirsModal'
import { useScheduledTaskController } from '@/hooks/useScheduledTaskController'
import { useScheduledStore, useActiveScheduledTask, fetchScheduledTasks } from '@/stores/scheduledStore'
import { useScheduledTaskEditStore } from '@/stores/scheduledTaskEditStore'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useProjectStore } from '@/stores/projectStore'
import { defaultScheduleDraft } from '@/lib/scheduleDraft'
import { saveProjectActiveSession } from '@/api/projects'
import { deleteScheduledTask, getScheduledTasks, listScheduledTaskRuns, prepareScheduledTaskDraft, updateScheduledTask } from '@/api/scheduled'
import { getAttachments } from '@/api/attachments'
import { deleteSession } from '@/api/sessions'
import { sendMessage } from '@/api/chat'
import { useAttachmentsStore } from '@/stores/attachmentsStore'
import { useChatInputStore } from '@/stores/chatInputStore'
import { useSessionWorkspaceStore } from '@/stores/sessionWorkspaceStore'
import type { ScheduledTaskInfo, SessionInfo } from '@/types/models'

vi.mock('@/api/scheduled', () => ({
  getScheduledTasks: vi.fn(), listScheduledTaskRuns: vi.fn(), updateScheduledTask: vi.fn(),
  prepareScheduledTaskDraft: vi.fn(), deleteScheduledTask: vi.fn(),
}))
vi.mock('@/api/sessions', () => ({ deleteSession: vi.fn() }))
vi.mock('@/api/chat', () => ({ sendMessage: vi.fn() }))
vi.mock('@/api/projects', () => ({ saveProjectActiveSession: vi.fn().mockResolvedValue(undefined), pickDirectory: vi.fn() }))
vi.mock('@/api/attachments', () => ({ getAttachments: vi.fn(), pickAttachmentFiles: vi.fn().mockResolvedValue(['/docs/new.pdf']) }))
vi.mock('@/hooks/useExperimentalFeatures', () => ({ useExperimentalFeatures: () => true }))
vi.mock('@/hooks/useModelProfilesGate', () => ({ useModelProfilesGate: () => false }))
vi.mock('@/hooks/useAttachmentsInput', () => ({ useAttachmentsInput: () => ({ handleAttach: vi.fn() }) }))
vi.mock('@/hooks/useConfigData', () => ({
  useConfigData: () => ({ loaded: true, allModels: [], defaultModel: 'base' }),
}))

const original: ScheduledTaskInfo = {
  id: 't', project_id: 'p', name: 'Report', message_text: 'Original', created_at: '2026-01-03T08:30:00Z',
  next_run_at: '2099-01-04T08:30:00Z', pinned: false, single_session: true,
  recurrence: { kind: 'daily', time: '11:30' }, runs: { total: 0, dispatched: 0, failed: 0, skipped: 0 },
  params: {
    model_override: 'first', reasoning_effort: 'high', active_agents: [], active_skills: [], active_mcp_servers: [],
    workdirs: [{ path: '/docs', description: 'Reports' }],
    attachments: [{ id: 'a', original_name: 'old.pdf', format: 'pdf', is_image: false, size_bytes: 10 }],
  },
}
let controller: ReturnType<typeof useScheduledTaskController>
function Editor({ task }: { task: ScheduledTaskInfo }) {
  controller = useScheduledTaskController(task)
  return <>
    <div ref={controller.editor.containerRef} />
    <ScheduledTaskAttachmentChips />
    <ChatInputToolbar controller={controller} />
    <WorkDirsModal />
  </>
}
function Surface() {
  const task = useActiveScheduledTask()
  return task ? <><ScheduledTaskPanel /><Editor key={task.id} task={task} /></> : null
}
let root: Root
let host: HTMLDivElement
const button = (selector: string) => host.querySelector<HTMLButtonElement>(selector)!
const save = () => act(async () => { button('[data-testid="schedule-save-button"]').click() })
const store = useScheduledStore.getState()
beforeEach(() => {
  vi.clearAllMocks()
  useProjectStore.setState({ activeProjectId: 'p' })
  useSessionStore.setState({ activeSessionId: null, sessions: [] })
  store.reset()
  store.applyTasks('p', [original])
  store.selectScheduledTask('t')
  vi.mocked(listScheduledTaskRuns).mockResolvedValue([])
  host = document.createElement('div')
  document.body.appendChild(host)
  root = createRoot(host)
})
afterEach(() => {
  act(() => root.unmount())
  host.remove()
  store.reset()
})

async function removeSchedule() {
  await act(async () => button('[data-testid="schedule-task-button"]').click())
  await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="schedule-remove"]')!.click())
}

it('removes a saved schedule into a fresh unsent draft with the current edits', async () => {
  useChatInputStore.getState().setDraft('', 'Other draft')
  vi.mocked(prepareScheduledTaskDraft).mockResolvedValueOnce({ id: 'fresh', project_id: 'p' } as SessionInfo)
  const file = { id: 'a', format: 'pdf', originalName: 'old.pdf', sizeBytes: 10 }
  vi.mocked(getAttachments).mockResolvedValueOnce([file])
  vi.mocked(deleteScheduledTask).mockImplementationOnce(async () => {
    expect(useChatInputStore.getState().inputs.fresh?.draft).toBe('Edited /skill:example')
    expect(useAttachmentsStore.getState().attachmentsBySession.fresh).toEqual([file])
  })
  await act(async () => root.render(<Surface />))
  const branch = { kind: 'branch' as const, branch: 'review', createBranch: false, startPoint: '' }
  act(() => {
    controller.editor.setText('Edited /skill:example')
    const edit = useScheduledTaskEditStore.getState()
    edit.setModel('second')
    edit.setWorkspace(branch)
  })
  await removeSchedule()
  expect(prepareScheduledTaskDraft).toHaveBeenCalledWith('t', 'p', ['a'], [], original.params.workdirs)
  expect(deleteScheduledTask).toHaveBeenCalledWith('t')
  expect(deleteSession).not.toHaveBeenCalled()
  expect(sendMessage).not.toHaveBeenCalled()
  expect(updateScheduledTask).not.toHaveBeenCalled()
  expect(useScheduledStore.getState().activeScheduledTaskId).toBeNull()
  expect(useScheduleDraftStore.getState().armed).toBeNull()
  expect(useSessionStore.getState().activeSessionId).toBe('fresh')
  expect(useChatInputStore.getState().inputs['']?.draft).toBe('Other draft')
  expect(useInputModeStore.getState()).toMatchObject({ mode: 'chat', selectedModel: 'second', selectedReasoning: 'high' })
  expect(useSessionWorkspaceStore.getState().choices.fresh).toEqual(branch)
})

it('keeps unsaved edits and never deletes the task when preparation fails', async () => {
  vi.mocked(prepareScheduledTaskDraft).mockRejectedValueOnce(new Error('Cannot restore workdir'))
  await act(async () => root.render(<Surface />))
  act(() => controller.editor.setText('Keep these edits'))
  await removeSchedule()
  expect(deleteScheduledTask).not.toHaveBeenCalled()
  expect(sendMessage).not.toHaveBeenCalled()
  expect(controller.editor.getText()).toBe('Keep these edits')
  expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t')
  expect(host.textContent).toContain('Cannot restore workdir')
})

it('keeps the staged draft and the editor on a failed delete response', async () => {
  vi.mocked(prepareScheduledTaskDraft).mockResolvedValueOnce({ id: 'staged', project_id: 'p' } as SessionInfo)
  vi.mocked(getAttachments).mockResolvedValueOnce([{ id: 'a', format: 'pdf', originalName: 'old.pdf', sizeBytes: 10 }])
  vi.mocked(deleteScheduledTask).mockRejectedValueOnce(new Error('Delete failed'))
  await act(async () => root.render(<Surface />))
  act(() => controller.editor.setText('Keep both copies'))
  await removeSchedule()
  expect(deleteScheduledTask).toHaveBeenCalledTimes(1)
  expect(deleteSession).not.toHaveBeenCalled()
  expect(sendMessage).not.toHaveBeenCalled()
  expect(useChatInputStore.getState().inputs.staged?.draft).toBe('Keep both copies')
  expect(controller.editor.getText()).toBe('Keep both copies')
  expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t')
  expect(host.textContent).toContain('Delete failed')
})

it('leaves the schedule and editor intact if staging is incomplete', async () => {
  vi.mocked(prepareScheduledTaskDraft).mockResolvedValueOnce({ id: 'temp', project_id: 'p' } as SessionInfo)
  vi.mocked(getAttachments).mockResolvedValueOnce([])
  await act(async () => root.render(<Surface />))
  act(() => controller.editor.setText('Retry'))
  await removeSchedule()
  expect(deleteSession).toHaveBeenCalledWith('temp')
  expect(deleteScheduledTask).not.toHaveBeenCalled()
  expect(sendMessage).not.toHaveBeenCalled()
  expect(controller.editor.getText()).toBe('Retry')
  expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t')
  expect(host.textContent).toContain('Could not restore all attachments')
})

it('never overwrites or discards a draft populated during staging', async () => {
  vi.mocked(prepareScheduledTaskDraft).mockResolvedValueOnce({ id: 'occupied', project_id: 'p' } as SessionInfo)
  vi.mocked(getAttachments).mockImplementationOnce(async () => {
    useChatInputStore.getState().setDraft('occupied', 'Other draft')
    return [{ id: 'a', format: 'pdf', originalName: 'old.pdf', sizeBytes: 10 }]
  })
  await act(async () => root.render(<Surface />))
  await removeSchedule()
  expect(deleteSession).not.toHaveBeenCalled()
  expect(deleteScheduledTask).not.toHaveBeenCalled()
  expect(sendMessage).not.toHaveBeenCalled()
  expect(useChatInputStore.getState().inputs.occupied?.draft).toBe('Other draft')
  expect(useScheduledStore.getState().activeScheduledTaskId).toBe('t')
})

it('round trips the edited send and recurrence through Update and a fresh list read', async () => {
  const chat = useInputModeStore.getState()
  await act(async () => root.render(<Surface />))
  expect(controller.editor.getText()).toBe('Original')
  expect(useScheduledTaskEditStore.getState()).toMatchObject({ model: 'first', reasoning: 'high' })
  expect(host.textContent).toContain('No runs yet')
  expect(host.textContent).toContain('Single session')
  const next = { ...original, message_text: 'Edited', recurrence: { kind: 'weekly' as const, weekdays: [2], time: '12:00' },
    params: { ...original.params, model_override: 'second', reasoning_effort: 'low', attachments: [] } }
  vi.mocked(updateScheduledTask).mockResolvedValue({ task: next })
  await act(async () => {
    controller.editor.setText('Edited')
    const edit = useScheduledTaskEditStore.getState()
    edit.setModel('second')
    edit.setReasoning('low')
    edit.setWorkspace({ kind: 'branch', branch: 'review', createBranch: false, startPoint: '' })
    const draft = useScheduleDraftStore.getState()
    draft.openForEdit('t')
    draft.confirm({ ...defaultScheduleDraft(), name: 'Report', recurrenceKind: 'weekly', weekdays: [2], timeHM: '12:00' })
    button('[data-testid="scheduled-edit-frozen-chip"] button').click()
    button('[aria-label="Attach files"]').click()
  })
  expect(host.querySelector('[data-testid="scheduled-edit-frozen-chip"]')).toBeNull()
  expect(host.textContent).toContain('new.pdf')
  expect(updateScheduledTask).not.toHaveBeenCalled()
  await save()
  expect(updateScheduledTask).toHaveBeenCalledWith('t', expect.objectContaining({
    message_text: 'Edited', model_override: 'second', reasoning_effort: 'low', recurrence: next.recurrence,
    workspace: { branch: 'review', create_branch: false, start_point: '' }, workdirs: original.params.workdirs,
    keep_attachment_ids: [], new_attachment_paths: ['/docs/new.pdf'],
  }))
  vi.mocked(getScheduledTasks).mockResolvedValue([next])
  await act(async () => { await fetchScheduledTasks('p') })
  expect(host.textContent).toContain('Weekly Tue 12:00')
  expect(host.textContent).toContain('second')
  act(() => store.selectScheduledTask(null))
  await act(async () => store.selectScheduledTask('t'))
  expect(controller.editor.getText()).toBe('Edited')
  expect(useScheduledTaskEditStore.getState().model).toBe('second')
  expect(useInputModeStore.getState().selectedModel).toBe(chat.selectedModel)
  expect(useScheduleDraftStore.getState().armed).toBeNull()
})

it('locks execution and non-chat modes and edits only the task workdirs', async () => {
  await act(async () => root.render(<Surface />))
  for (const selector of ['[aria-label="Toggle goal mode"]', '[aria-label="Toggle E2S mode"]', '[data-testid="input-mode-terminal"]', '[data-testid="input-mode-search"]']) {
    expect(button(selector).disabled).toBe(true)
  }
  expect(button('[data-testid="scheduled-workspace-selector"]')).toBeTruthy()
  await act(async () => button('[aria-label="Add working directory"]').click())
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('/docs')
  await act(async () => document.querySelector<HTMLButtonElement>('[title="Remove directory"]')!.click())
  expect(useScheduledTaskEditStore.getState().workdirs).toEqual([])
  expect(original.params.workdirs).toHaveLength(1)
})

it('keeps unsaved edits after failure and honors a first run arriving during editing', async () => {
  await act(async () => root.render(<Surface />))
  act(() => {
    controller.editor.setText('Retry')
    useScheduledTaskEditStore.getState().setWorkspace({ kind: 'branch', branch: 'other', createBranch: false, startPoint: '' })
  })
  const fired = { ...original, runs: { ...original.runs, total: 1, dispatched: 1 } }
  await act(async () => store.applyTasks('p', [fired]))
  expect(button('[data-testid="scheduled-workspace-readonly"]')).toBeTruthy()
  vi.mocked(updateScheduledTask).mockRejectedValueOnce(new Error('Update failed'))
  await save()
  expect(host.textContent).toContain('Update failed')
  expect(controller.editor.getText()).toBe('Retry')
  expect(updateScheduledTask).toHaveBeenCalledWith('t', expect.objectContaining({
    workspace: undefined, keep_attachment_ids: ['a'], next_run_at: original.next_run_at,
  }))
})

it('replaces the empty history with a retryable error and shows loading during retry', async () => {
  vi.mocked(listScheduledTaskRuns).mockRejectedValueOnce(new Error('ledger offline'))
  await act(async () => root.render(<ScheduledTaskPanel />))
  expect(host.textContent).toContain('ledger offline')
  expect(host.textContent).not.toContain('No runs yet')
  let resolve!: () => void
  vi.mocked(listScheduledTaskRuns).mockImplementationOnce(() => new Promise((done) => { resolve = () => done([]) }))
  act(() => button('[data-testid="scheduled-runs-error"] button').click())
  const pending = host.textContent
  await act(async () => resolve())
  expect(listScheduledTaskRuns).toHaveBeenCalledTimes(2)
  expect(listScheduledTaskRuns).toHaveBeenLastCalledWith('t')
  expect(pending).toContain('Loading runs')
  expect(pending).not.toContain('No runs yet')
  expect(host.textContent).toContain('No runs yet')
  expect(host.textContent).not.toContain('ledger offline')
})

it('keeps cached runs visible on failure and clears only the ledger error on identical retry', async () => {
  const run = { id: 'run', task_id: 't', session_id: 's', started_at: original.created_at, status: 'dispatched' as const }
  store.applyRuns('t', [run])
  store.setError('list offline')
  vi.mocked(listScheduledTaskRuns).mockRejectedValueOnce(new Error('refresh failed')).mockResolvedValueOnce([{ ...run }])
  await act(async () => root.render(<ScheduledTaskPanel />))
  expect(host.textContent).toContain('refresh failed')
  expect(host.textContent).not.toContain('list offline')
  expect(host.querySelector('[data-testid="scheduled-run-row"]')).not.toBeNull()
  await act(async () => button('[data-testid="scheduled-runs-error"] button').click())
  expect(host.textContent).not.toContain('refresh failed')
  expect(host.textContent).not.toContain('Loading runs')
  expect(host.querySelector('[data-testid="scheduled-run-row"]')).not.toBeNull()
  expect(useScheduledStore.getState().error).toBe('list offline')
})

it('renders dispatch statistics, resolves session status and navigates to the instance', async () => {
  const last = { id: 'run', task_id: 't', session_id: 's', started_at: original.created_at, status: 'dispatched' as const }
  store.applyTasks('p', [{ ...original, runs: { total: 2, dispatched: 1, failed: 1, skipped: 0, last } }])
  useSessionStore.setState({ sessions: [{ id: 's', name: 'Instance', unfinished_task_status: 'paused' } as SessionInfo] })
  vi.mocked(listScheduledTaskRuns).mockResolvedValue([last, { ...last, id: 'old', session_id: '', status: 'failed' }])
  await act(async () => root.render(<ScheduledTaskPanel />))
  expect(host.textContent).toContain('2Runs')
  expect(host.textContent).toContain('1Successful dispatches')
  expect(host.textContent).toContain('1Failed')
  expect(host.querySelectorAll('button[data-testid="scheduled-run-row"]')).toHaveLength(1)
  const row = button('[data-session-id="s"]')
  expect(row.textContent).toContain('Paused')
  await act(async () => row.click())
  expect(useSessionStore.getState().activeSessionId).toBe('s')
  expect(useScheduledStore.getState().activeScheduledTaskId).toBeNull()
  expect(saveProjectActiveSession).toHaveBeenCalledWith('p', 's')
})

it('does not pin workspace on a failed attempt without an instance', async () => {
  const last = { id: 'failed', task_id: 't', session_id: '', started_at: original.created_at, status: 'failed' as const }
  store.applyTasks('p', [{ ...original, runs: { ...original.runs, total: 1, failed: 1, last } }])
  vi.mocked(listScheduledTaskRuns).mockResolvedValue([last])
  await act(async () => root.render(<Surface />))
  expect(button('[data-testid="scheduled-workspace-selector"]')).toBeTruthy()
  expect(button('button[data-testid="scheduled-run-row"]')).toBeNull()
})
