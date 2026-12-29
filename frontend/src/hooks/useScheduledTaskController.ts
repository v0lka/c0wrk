import { useLayoutEffect, useRef, useState } from 'react'
import { getAttachments, pickAttachmentFiles } from '@/api/attachments'
import { deleteScheduledTask, prepareScheduledTaskDraft, updateScheduledTask } from '@/api/scheduled'
import { deleteSession } from '@/api/sessions'
import { useAttachmentsStore } from '@/stores/attachmentsStore'
import { useChatInputStore } from '@/stores/chatInputStore'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useSessionWorkspaceStore } from '@/stores/sessionWorkspaceStore'
import { isWebTransport } from '@/api/runtime'
import { useChatEditor } from './useChatEditor'
import { partitionScheduleMentions, type ChatInputController } from './useChatInputController'
import { buildRecurrence, computeNextRunAt } from '@/lib/scheduleDraft'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { isTaskWorkspaceLocked, useScheduledTaskEditStore } from '@/stores/scheduledTaskEditStore'
import { useScheduledStore } from '@/stores/scheduledStore'
import { useWorkDirsStore } from '@/stores/workDirsStore'
import type { ScheduledTaskInfo } from '@/types/models'

const noop = () => {}

/** Mounted by task id instead of the session controller: no session draft,
 *  message sender, suggestion handler or implicit session creation. */
export function useScheduledTaskController(task: ScheduledTaskInfo): ChatInputController {
  const [initial] = useState(task)
  const [hasContent, setHasContent] = useState(Boolean(initial.message_text.trim()))
  const [error, setError] = useState<string | null>(null)
  const [saving, setSaving] = useState(false)
  const busy = useRef(false)
  const mounted = useRef(false)
  const editor = useChatEditor({
    initialText: initial.message_text,
    placeholder: 'Scheduled task message',
    disabled: saving,
    onContentChange: (text) => setHasContent(Boolean(text.trim())),
    onSend: noop,
    onPaste: async () => setError('Use Attach files to add files to this task.'),
  })

  useLayoutEffect(() => {
    mounted.current = true
    useScheduledTaskEditStore.getState().beginEdit(initial)
    useScheduleDraftStore.getState().removeScheduling()
    return () => {
      mounted.current = false
      useScheduledTaskEditStore.getState().endEdit()
      useScheduleDraftStore.getState().removeScheduling()
      useWorkDirsStore.getState().setOpen(false)
    }
  }, [initial])

  async function pickFiles() {
    if (busy.current) return
    if (isWebTransport()) {
      setError('Use the desktop app to add local files to this task.')
      return
    }
    try {
      const paths = await pickAttachmentFiles()
      if (mounted.current && !busy.current && paths?.length) useScheduledTaskEditStore.getState().addAttachmentPaths(paths)
    } catch (e) {
      setError(String(e))
    }
  }

  async function removeSchedule() {
    const edit = useScheduledTaskEditStore.getState()
    const message = editor.getText()
    if (!mounted.current || busy.current || edit.taskId !== task.id) return
    useScheduleDraftStore.getState().cancelDialog()
    if (!message.trim()) {
      setError('Enter a message before removing the schedule.')
      return
    }
    busy.current = true
    setSaving(true)
    setError(null)
    try {
      const keep = task.params.attachments.map((a) => a.id).filter((id) => !edit.removedAttachmentIds.includes(id))
      const session = await prepareScheduledTaskDraft(task.id, task.project_id, keep, edit.newAttachmentPaths, edit.workdirs)
      const id = session.id
      const inputs = useChatInputStore.getState()
      const occupied = () => useChatInputStore.getState().inputs[id] || useSessionStore.getState().activeSessionId === id
      try {
        const files = await getAttachments(id)
        if (occupied()) throw new Error('Draft session is already in use.')
        if (files.length !== keep.length + edit.newAttachmentPaths.length || keep.some((key) => !files.some((a) => a.id === key))) {
          throw new Error('Could not restore all attachments.')
        }
        const scheduled = useScheduledStore.getState()
        if (!mounted.current || scheduled.activeScheduledTaskId !== task.id || useProjectStore.getState().activeProjectId !== task.project_id ||
            useScheduledTaskEditStore.getState() !== edit || editor.getText() !== message) {
          throw new Error('Task changed while preparing the draft.')
        }
        inputs.setDraft(id, message)
        useAttachmentsStore.getState().setAttachments(id, files)
        useSessionWorkspaceStore.getState().setChoice(id, edit.workspace)
        await deleteScheduledTask(task.id)
      } catch (e) {
        // A transport failure may occur after the backend commits deletion.
        // Never roll back a populated draft (or a session adopted elsewhere).
        if (!occupied()) {
          await deleteSession(id)
          useAttachmentsStore.getState().dropSessions([id])
        }
        throw e
      }
      const sessions = useSessionStore.getState()
      if (useProjectStore.getState().activeProjectId !== task.project_id) return
      if (!sessions.sessions?.some((s) => s.id === id)) sessions.addSession(session)
      const selected = useScheduledStore.getState().activeScheduledTaskId
      if (sessions.activeSessionId || (selected && selected !== task.id)) return
      useScheduleDraftStore.getState().removeScheduling()
      useInputModeStore.setState({
        mode: 'chat', selectedModel: edit.model, selectedReasoning: edit.reasoning,
        goalEnabled: false, goalBudget: '', e2sEnabled: false,
      })
      sessions.selectSession(id, task.project_id)
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      busy.current = false
      setSaving(false)
    }
  }

  async function save() {
    const edit = useScheduledTaskEditStore.getState()
    const message = editor.getText()
    if (!mounted.current || busy.current || edit.taskId !== task.id || !message.trim()) return
    const drafts = useScheduleDraftStore.getState()
    const schedule = drafts.armed?.taskId === task.id ? drafts.armed.schedule : null
    const next = schedule ? computeNextRunAt(schedule) : task.next_run_at
    if (!next) {
      drafts.openForEdit(task.id)
      return
    }
    busy.current = true
    setSaving(true)
    setError(null)
    try {
      const refs = message === task.message_text ? null : await partitionScheduleMentions(message, null)
      if (refs?.ambiguous.length) {
        setError(`Ambiguous mention: ${refs.ambiguous.join(', ')}`)
        return
      }
      if (!mounted.current) return
      const { taskById, runsByTaskId } = useScheduledStore.getState()
      const current = taskById[task.id]
      if (!current) return
      if (!schedule && !current.next_run_at) {
        drafts.openForEdit(task.id)
        return
      }
      const params = current.params
      const workspace = edit.workspace
      const result = await updateScheduledTask(task.id, {
        project_id: task.project_id,
        name: schedule ? schedule.name.trim() : current.name,
        message_text: message,
        next_run_at: schedule ? next : current.next_run_at ?? next,
        recurrence: schedule ? buildRecurrence(schedule) : current.recurrence,
        single_session: schedule ? schedule.singleSession : current.single_session,
        active_skills: refs?.skills ?? [...params.active_skills],
        active_agents: refs?.agents ?? [...params.active_agents],
        active_mcp_servers: refs?.mcpServers ?? [...params.active_mcp_servers],
        model_override: edit.model ?? '',
        reasoning_effort: edit.reasoning ?? '',
        workspace: isTaskWorkspaceLocked(current, runsByTaskId[current.id]) ? params.workspace : workspace.kind === 'local' ? undefined : {
          branch: workspace.branch, create_branch: workspace.createBranch, start_point: workspace.startPoint,
        },
        workdirs: [...edit.workdirs],
        keep_attachment_ids: params.attachments.map((a) => a.id).filter((id) => !edit.removedAttachmentIds.includes(id)),
        new_attachment_paths: edit.newAttachmentPaths,
      })
      if (!mounted.current) return
      edit.beginEdit(result.task)
      if (editor.getText() !== result.task.message_text) editor.setText(result.task.message_text)
      if (useScheduleDraftStore.getState().armed === drafts.armed) drafts.disarm()
      if (result.failed_attachments?.length) {
        setError(`Attachment freeze failed: ${result.failed_attachments.map((f) => `${f.path} (${f.error})`).join('; ')}`)
      }
    } catch (e) {
      setError(e instanceof Error ? e.message : String(e))
    } finally {
      busy.current = false
      setSaving(false)
    }
  }

  return {
    taskEdit: { id: task.id, pickFiles, removeSchedule }, editor, hasContent, sendError: error,
    scheduleSaving: saving, isInputDisabled: saving, mode: 'chat', setMode: noop,
    handleScheduleSave: save, handleSend: async () => {}, handleOptimize: async () => {},
    height: useInputModeStore((s) => s.height), setHeight: useInputModeStore((s) => s.setHeight),
    isExpanded: useInputModeStore((s) => s.isExpanded), toggleExpanded: useInputModeStore((s) => s.toggleExpanded),
    activeSessionId: null, isNoProject: false, taskActive: false, paused: false, pausing: false,
    compacting: false, attachmentsUploading: false, isOptimizing: false, optimizeError: null,
    showCancel: false, handlePause: noop, handleResume: noop, cancel: noop,
  }
}
