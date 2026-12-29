// The schedule dialog — the Outlook-style task scheduling modal opened from
// the chat toolbar's calendar button (or armed for edit by the Scheduled
// list). Owns NO saving: the dialog collects and CONFIRMS the schedule into
// scheduleDraftStore (the arm); the toolbar's morphed Send→Clock button
// performs the Create/UpdateScheduledTask save (see useChatInputController).
//
// The dialog's form state is LOCAL and initialized per open (Radix unmounts
// closed dialog content, so every open is a fresh mount): from the armed
// schedule when re-editing, from the task record when armed for edit, else
// from the defaults. Confirm validates against the save contract and arms;
// cancel leaves any existing arm untouched; "Remove schedule" disarms.
//
// The name field's 1-shot suggestion: on open (new kind, empty name) it
// fetches SuggestScheduledTaskTitle ONCE over the draft text and fills the
// field when it arrives — unless the user typed first (discard-on-arrival).
// An empty name is valid: the backend derives one from the message.

import { useEffect, useRef, useState } from 'react'
import { FileText, Image as ImageIcon, Loader2, Trash2 } from 'lucide-react'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { useScheduledStore } from '@/stores/scheduledStore'
import { useChatInputStore, getInputState } from '@/stores/chatInputStore'
import { useAttachmentsStore } from '@/stores/attachmentsStore'
import { cancelScheduledTaskTitle, suggestScheduledTaskTitle } from '@/api/scheduled'
import { generateUUID } from '@/lib/ids'
import {
  defaultScheduleDraft,
  scheduleDraftFromTask,
  validateScheduleDraft,
  type ScheduleDraft,
} from '@/lib/scheduleDraft'
import { formatBytes } from '@/lib/formatters'
import type { ScheduledTaskInfo } from '@/types/models'
import { ScheduleDatePicker } from './ScheduleDatePicker'
import { ScheduleTimePicker } from './ScheduleTimePicker'
import { ScheduleRecurrenceControls } from './ScheduleRecurrenceControls'

/** One read-only attachment chip — the fixed set the save freezes (the
 *  origin session's pending attachments for a new task, the task's frozen
 *  chips for an edit; neither is removable in this dialog). */
function FixedAttachmentChip({ name, format, isImage, sizeBytes }: {
  name: string
  format: string
  isImage: boolean
  sizeBytes: number
}): React.JSX.Element {
  return (
    <span
      className="inline-flex items-center gap-1 max-w-[220px] h-6 px-2 rounded-md border border-border bg-muted/40 text-xs text-foreground"
      title={name}
      data-testid="schedule-attachment-chip"
    >
      {isImage
        ? <ImageIcon className="size-3 shrink-0 text-muted-foreground" />
        : <FileText className="size-3 shrink-0 text-muted-foreground" />}
      <span className="truncate">{name}</span>
      <span className="text-muted-foreground shrink-0">({format})</span>
      <span className="text-muted-foreground shrink-0">{formatBytes(sizeBytes)}</span>
    </span>
  )
}

interface FixedChip {
  id: string
  name: string
  format: string
  isImage: boolean
  sizeBytes: number
}

interface OpenSnapshot {
  kind: 'new' | 'edit'
  base: ScheduleDraft
  /** Message preview (the origin session's draft for new, the task's frozen
   *  message for edit) — a mount-time snapshot, informational only. */
  messagePreview: string
  fixedChips: FixedChip[]
}

/** The dialog renders whenever the store's dialogOpen is set; the inner
 *  form lives inside DialogContent so it remounts on every open. */
export function ScheduleTaskDialog({ taskEdit }: ScheduleDialogProps) {
  const dialogOpen = useScheduleDraftStore((s) => s.dialogOpen)
  return (
    <Dialog
      open={dialogOpen}
      onOpenChange={(open) => {
        if (!open) useScheduleDraftStore.getState().cancelDialog()
      }}
    >
      <DialogContent className="sm:max-w-md" data-testid="schedule-dialog">
        <ScheduleTaskForm taskEdit={taskEdit} />
      </DialogContent>
    </Dialog>
  )
}

interface ScheduleDialogProps {
  taskEdit?: { id: string; removeSchedule: () => Promise<void> }
}

function ScheduleTaskForm({ taskEdit }: ScheduleDialogProps) {
  const pending = useScheduleDraftStore((s) => s.pending)
  const armed = useScheduleDraftStore((s) => s.armed)
  const removeSchedule = pending?.kind === 'edit' && pending.taskId === taskEdit?.id
    ? taskEdit?.removeSchedule
    : pending?.kind === 'new' && armed?.kind === 'new'
      ? useScheduleDraftStore.getState().removeScheduling
      : undefined

  // Mount-time snapshot of the open context (the dialog is modal, so the
  // world cannot change under it): the initial draft, the message preview
  // and the fixed attachment chips. Computed once — every later read is a
  // stable local value, never a live store getState during render.
  const [snapshot] = useState<OpenSnapshot>(() => {
    const st = useScheduleDraftStore.getState()
    const open = st.pending
    const kind: 'new' | 'edit' = open?.kind ?? 'new'
    const task: ScheduledTaskInfo | null =
      kind === 'edit' ? useScheduledStore.getState().taskById[open?.taskId ?? ''] ?? null : null
    const base: ScheduleDraft =
      st.armed !== null && open !== null && st.armed.kind === open.kind
        ? st.armed.schedule
        : kind === 'edit' && task !== null
          ? scheduleDraftFromTask(task.name, task.next_run_at, task.recurrence, task.single_session)
          : defaultScheduleDraft()
    const messagePreview =
      kind === 'edit' && task !== null
        ? task.message_text
        : getInputState(useChatInputStore.getState().inputs, open?.originSessionId ?? null).draft.trim()
    const fixedChips: FixedChip[] =
      kind === 'edit' && task !== null
        ? task.params.attachments.map((a) => ({
          id: a.id,
          name: a.original_name,
          format: a.format,
          isImage: a.is_image,
          sizeBytes: a.size_bytes,
        }))
        : (open?.originSessionId ?? null) !== null
          ? (useAttachmentsStore.getState().attachmentsBySession[open?.originSessionId ?? ''] ?? []).map((a) => ({
            id: a.id,
            name: a.originalName,
            format: a.format,
            isImage: a.isImage === true,
            sizeBytes: a.sizeBytes,
          }))
          : []
    return { kind, base, messagePreview, fixedChips }
  })

  const [name, setName] = useState(snapshot.base.name)
  const [dateISO, setDateISO] = useState(snapshot.base.dateISO)
  const [timeHM, setTimeHM] = useState(snapshot.base.timeHM)
  const [recurrenceKind, setRecurrenceKind] = useState(snapshot.base.recurrenceKind)
  const [interval, setIntervalValue] = useState(String(snapshot.base.interval))
  const [weekdays, setWeekdays] = useState<number[]>(snapshot.base.weekdays)
  const [dayOfMonthStr, setDayOfMonthStr] = useState(String(snapshot.base.dayOfMonth))
  const [singleSession, setSingleSession] = useState(snapshot.base.singleSession)
  const [nameSuggesting, setNameSuggesting] = useState(false)
  const userEditedNameRef = useRef(false)

  // A reply can beat cancellation on the wire. Keep the local edit guard too.
  const cancelSuggestionRef = useRef<(() => void) | null>(null)
  const suggestText = snapshot.kind === 'new' && snapshot.base.name === '' ? snapshot.messagePreview : ''
  useEffect(() => {
    if (!suggestText || userEditedNameRef.current) return
    const requestId = generateUUID()
    let cancelled = false
    cancelSuggestionRef.current = () => {
      cancelSuggestionRef.current = null
      void cancelScheduledTaskTitle(requestId).catch(() => {})
    }
    setNameSuggesting(true)
    suggestScheduledTaskTitle(suggestText, requestId)
      .then((title) => {
        if (cancelled || userEditedNameRef.current) return
        setName(title)
      })
      .catch(() => {
        // Silent: an empty name is valid (derived from the message).
      })
      .finally(() => {
        if (cancelled) return
        cancelSuggestionRef.current = null
        setNameSuggesting(false)
      })
    return () => {
      cancelled = true
      cancelSuggestionRef.current?.()
    }
  }, [suggestText])

  const draft: ScheduleDraft = {
    name,
    dateISO,
    timeHM,
    recurrenceKind,
    interval: recurrenceKind === 'none' ? 1 : Number(interval),
    original: snapshot.base.original,
    weekdays,
    dayOfMonth: Number.parseInt(dayOfMonthStr, 10),
    singleSession,
  }
  const validationError = validateScheduleDraft(draft)

  const isEdit = snapshot.kind === 'edit'

  return (
    <>
      <DialogHeader>
        <DialogTitle>{isEdit ? 'Edit schedule' : 'Schedule task'}</DialogTitle>
        <DialogDescription>
          {isEdit
            ? 'Only the schedule changes — the task keeps its message and attachments.'
            : 'The draft message is frozen and sent at the scheduled time; the input clears after saving.'}
        </DialogDescription>
      </DialogHeader>
      <div className="flex flex-col gap-3">
        <label className="flex flex-col gap-1">
          <span className="text-xs text-muted-foreground">Name</span>
          <div className="relative">
            <Input
              value={name}
              onChange={(e) => {
                userEditedNameRef.current = true
                cancelSuggestionRef.current?.()
                setNameSuggesting(false)
                setName(e.target.value)
              }}
              placeholder={nameSuggesting ? 'Suggesting a name…' : 'Task name (derived from the message when empty)'}
              className="h-8 pr-7"
              aria-label="Scheduled task name"
              data-testid="schedule-name-input"
            />
            {nameSuggesting && (
              <Loader2 className="absolute right-2 top-1/2 size-3.5 -translate-y-1/2 animate-spin text-muted-foreground" aria-label="Suggesting name" />
            )}
          </div>
        </label>
        <div className="flex items-end gap-2">
          <label className="flex flex-col gap-1">
            <span className="text-xs text-muted-foreground">Date</span>
            <ScheduleDatePicker value={dateISO} onChange={setDateISO} />
          </label>
          <label className="flex flex-col gap-1">
            <span className="text-xs text-muted-foreground">Time</span>
            <ScheduleTimePicker value={timeHM} onChange={setTimeHM} />
          </label>
        </div>
        <div className="flex flex-col gap-2">
          <span className="text-xs text-muted-foreground">Repeat</span>
          <ScheduleRecurrenceControls
            recurrenceKind={recurrenceKind}
            onRecurrenceKindChange={setRecurrenceKind}
            interval={interval}
            onIntervalChange={setIntervalValue}
            weekdays={weekdays}
            onWeekdaysChange={setWeekdays}
            dayOfMonth={dayOfMonthStr}
            onDayOfMonthChange={setDayOfMonthStr}
            singleSession={singleSession}
            onSingleSessionChange={setSingleSession}
          />
        </div>
        {snapshot.messagePreview !== '' && (
          <div className="flex flex-col gap-1">
            <span className="text-xs text-muted-foreground">Message</span>
            <div
              className="max-h-16 overflow-y-auto custom-scrollbar rounded-md border border-border bg-muted/30 p-2 text-xs text-muted-foreground whitespace-pre-wrap"
              data-testid="schedule-message-preview"
            >
              {snapshot.messagePreview}
            </div>
          </div>
        )}
        {snapshot.fixedChips.length > 0 && (
          <div className="flex flex-col gap-1">
            <span className="text-xs text-muted-foreground" title="The save freezes these attachments with the task">
              Attachments (frozen with the task)
            </span>
            <div className="flex flex-wrap gap-1.5">
              {snapshot.fixedChips.map((chip) => (
                <FixedAttachmentChip
                  key={chip.id}
                  name={chip.name}
                  format={chip.format}
                  isImage={chip.isImage}
                  sizeBytes={chip.sizeBytes}
                />
              ))}
            </div>
          </div>
        )}
        {validationError !== null && (
          <span className="text-xs text-destructive" role="alert" data-testid="schedule-validation-error">
            {validationError}
          </span>
        )}
      </div>
      <DialogFooter className="sm:justify-between">
        {removeSchedule ? (
          <Button
            variant="ghost"
            onClick={() => void removeSchedule()}
            className="text-destructive hover:bg-destructive/10 hover:text-destructive active:bg-destructive/20"
            title="Remove the scheduling — the Send button returns"
            data-testid="schedule-remove"
          >
            <Trash2 className="size-3.5" />
            Remove schedule
          </Button>
        ) : (
          <span />
        )}
        <div className="flex gap-2">
          <Button
            variant="outline"
            onClick={() => useScheduleDraftStore.getState().cancelDialog()}
            data-testid="schedule-cancel"
          >
            Cancel
          </Button>
          <Button
            onClick={() => {
              if (validationError !== null) return
              useScheduleDraftStore.getState().confirm(draft)
            }}
            disabled={validationError !== null}
            data-testid="schedule-confirm"
          >
            Schedule
          </Button>
        </div>
      </DialogFooter>
    </>
  )
}
