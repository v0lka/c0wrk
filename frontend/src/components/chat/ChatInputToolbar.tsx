import { ScheduledWorkspaceSelector } from './ScheduledWorkspaceSelector'
import { useCallback, useEffect, useMemo } from 'react'
import { Button } from '@/components/ui/button'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { Play, Pause, Square, MessageSquare, Terminal, Search, Sparkles, Loader2, FolderPlus, Paperclip, CalendarClock, Clock } from 'lucide-react'
import { cn } from '@/lib/utils'
import { GOAL_BLOCKED_BY_MODEL_PROFILES_REASON } from '@/lib/goalGate'
import { scheduleSummaryLabel } from '@/lib/scheduleDraft'
import type { ChatInputController } from '@/hooks/useChatInputController'
import { useModelProfilesGate } from '@/hooks/useModelProfilesGate'
import { ModelCombobox } from './ModelCombobox'
import { ReasoningCombobox } from './ReasoningCombobox'
import { SessionWorkspaceSelector } from './SessionWorkspaceSelector'
import { GoalToggle } from './GoalToggle'
import { E2SToggle } from './E2SToggle'
import { BudgetCombobox } from './BudgetCombobox'
import { ScheduleTaskDialog } from './ScheduleTaskDialog'
import { useWorkDirsStore } from '@/stores/workDirsStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useChatStore } from '@/stores/chatStore'
import { useScheduleDraftStore } from '@/stores/scheduleDraftStore'
import { computeModeTogglesLocked, modeToggleLockReason } from '@/lib/chatInputLock'
import { useAttachmentsInput } from '@/hooks/useAttachmentsInput'
import { useServiceCallTitle } from '@/hooks/useServiceCallTitle'

interface ChatInputToolbarProps {
  controller: ChatInputController
}

/**
 * ChatInputToolbar renders the bottom toolbar of the chat input: chat/terminal/
 * search mode toggles, blocking message, optimize-prompt error display, and the
 * optimize/send/cancel buttons. The send/optimize cluster renders only in chat
 * mode — search is a read-only transcript overlay and never sends.
 *
 * All state lives in `controller` (see useChatInputController). This component
 * is purely presentational so it stays small and easy to test in isolation.
 */
export function ChatInputToolbar({ controller }: ChatInputToolbarProps) {
  const {
    mode,
    setMode,
    isInputDisabled,
    isNoProject,
    showCancel,
    taskActive,
    paused,
    pausing,
    compacting,
    hasContent,
    isOptimizing,
    optimizeError,
    sendError,
    activeSessionId,
    attachmentsUploading,
    scheduleSaving,
    handleSend,
    handleOptimize,
    handleScheduleSave,
    handlePause,
    handleResume,
    cancel,
  } = controller

  const { taskEdit } = controller
  const editing = taskEdit !== undefined
  const { handleAttach } = useAttachmentsInput(activeSessionId)

  // Budget selector is only meaningful when goal mode is enabled.
  const goalEnabled = useInputModeStore((s) => s.goalEnabled)
  // The optimize call has no client-side timeout; the pending tooltip says so.
  // The title rule itself is shared with the commit-message button
  // (see useServiceCallTitle).
  const serviceCallTitle = useServiceCallTitle()

  // Goal mode is unavailable while the Model Profiles profile's essential-tools
  // variant is active: the narrowing is applied only to the non-goal Conductor
  // path and the E2S branch (both run after goal mode's early return), so it
  // never narrows a goal run; if it were applied to a goal run it would hide
  // the goal-loop tooling (propose_goal, declare_verification)
  // and make the loop unrunnable.
  // `useModelProfilesGate` is the reactive form of lib/goalGate's authoritative rule;
  // while it reports blocked we lock the goal toggle and explain why, and we
  // disarm any stale goal arming (the same "gate closed → clear the toggle"
  // discipline as the E2S disarm in useExperimentalFeatures).
  const goalBlocked = useModelProfilesGate()
  const disarmGoal = useInputModeStore((s) => s.disarmGoal)
  useEffect(() => {
    if (goalBlocked) disarmGoal()
  }, [goalBlocked, disarmGoal])

  // Per-message selectors (model / reasoning / goal / budget) lock while the
  // session is mid-task: running (taskActive), waiting for the cooperative
  // pause to land (pausing), or compacting (the compaction flow owns the
  // session: pause-wait → history swap → auto-resume, and a
  // model/reasoning/goal change mid-flow would race it). They unlock when the
  // task finished, failed, or is cooperatively paused — a paused resume
  // honors a freshly picked model/reasoning override. This is the frontend
  // half of the session-pinning invariant: everything inside a running
  // session — judge evaluations included — stays on the provider/model the
  // session runs on; model picks elsewhere must not move it mid-task.
  const selectorsLocked = taskActive || pausing || compacting

  // Goal/E2S (plus the goal budget selector) lock on a SUPERSET of the
  // selector lock above: they additionally stay locked while the task is
  // cooperatively paused and while a failed/unfinished task lingers (the live
  // unfinished-task overlay is non-empty). The asymmetry is deliberate —
  // model/reasoning are resume-time overrides (a paused resume honors a
  // freshly picked model/reasoning), while goal and E2S can only arm a NEW
  // task: a goal- or E2S-armed send that lands on an unfinished task makes the
  // backend ABANDON it (abandonUnfinishedTaskForGoal / abandonUnfinishedTaskForE2S),
  // so the modes must not be flippable until the session is clean — the task
  // settled successfully (a follow-up send continues on the inherited
  // blackboard), or the failed task was cancelled (the next send starts
  // fresh). See lib/chatInputLock for the authoritative matrix.
  const unfinishedTaskStatus = useChatStore((s) => (activeSessionId ? s.unfinishedTaskStatus[activeSessionId] ?? '' : ''))
  const modeToggleLockInput = { taskActive, pausing, compacting, paused, unfinishedTaskStatus }
  const modeTogglesLocked = editing || computeModeTogglesLocked(modeToggleLockInput)
  const modeToggleLockTitle = editing ? 'Unavailable for scheduled tasks' : modeToggleLockReason(modeToggleLockInput)

  // --- Scheduled-task arming (the Outlook-style two-step) ---
  // `armed` is the confirmed schedule (null = normal Send). Direct store
  // reference — replaced only when the arm actually changes.
  const scheduleArmed = useScheduleDraftStore((s) => s.armed)
  const armedSummary = useMemo(
    () => (scheduleArmed === null ? '' : scheduleSummaryLabel(scheduleArmed.schedule)),
    [scheduleArmed],
  )
  // Opening the calendar: a fresh arm captures the CURRENT session as the
  // origin; an already-armed schedule re-opens its own context for editing.
  const handleScheduleClick = useCallback(() => {
    const st = useScheduleDraftStore.getState()
    if (taskEdit) return st.openForEdit(taskEdit.id)
    if (st.armed?.kind === 'edit' && st.armed.taskId !== null) {
      st.openForEdit(st.armed.taskId)
      return
    }
    st.openForNew(activeSessionId)
  }, [activeSessionId, taskEdit])

  const blockingMessage = isNoProject ? 'Select or create a project' : null

  return (
    <div className="flex items-center px-3 py-1.5 min-h-[36px] shrink-0 gap-1">
      <Button
        variant="ghost"
        size="icon-xs"
        onClick={taskEdit?.pickFiles ?? handleAttach}
        disabled={compacting || scheduleSaving}
        title="Attach files"
        aria-label="Attach files"
        className="text-muted-foreground hover:text-foreground"
      >
        <Paperclip className="size-3.5" />
      </Button>
      <Button
        variant="ghost"
        size="icon-xs"
        onClick={() => useWorkDirsStore.getState().setOpen(true)}
        disabled={compacting || scheduleSaving}
        title="Add working directory"
        aria-label="Add working directory"
        className="text-muted-foreground hover:text-foreground"
      >
        <FolderPlus className="size-3.5" />
      </Button>
      <div className="w-px h-4 bg-border mx-1" />
      <SegmentedControl
        items={[
          {
            value: 'chat',
            icon: <MessageSquare className="size-3.5" />,
            title: 'Chat mode',
            testId: 'input-mode-chat',
          },
          {
            value: 'terminal',
            icon: <Terminal className="size-3.5" />,
            title: 'Terminal mode',
            testId: 'input-mode-terminal',
          },
          {
            value: 'search',
            icon: <Search className="size-3.5" />,
            title: 'Search mode',
            testId: 'input-mode-search',
          },
        ]}
        value={mode}
        onValueChange={setMode}
        disabled={compacting || editing}
        ariaLabel="Input mode"
      />
      {blockingMessage && mode === 'chat' && (
        <span className="text-xs italic text-muted-foreground">{blockingMessage}</span>
      )}
      {!editing && goalBlocked && mode === 'chat' && (
        // Inline reason for the disabled goal toggle (mirrors blockingMessage):
        // names both WHY goal mode is locked and HOW to re-enable it. Truncated
        // with the full text in the title so a long explanation cannot stretch
        // the toolbar.
        <span
          className="text-xs italic text-warning truncate max-w-[320px]"
          title={GOAL_BLOCKED_BY_MODEL_PROFILES_REASON}
          role="status"
          data-testid="goal-blocked-hint"
        >
          {GOAL_BLOCKED_BY_MODEL_PROFILES_REASON}
        </span>
      )}
      {mode === 'chat' && (
        <>
          <div className="w-px h-4 bg-border mx-1" />
          {/* The selector cluster locks with the session (see
              selectorsLocked): mid-task the run — judge calls included — must
              stay on the provider/model the session runs on. The wrapper dims
              the separators too; the controls' native disabled state carries
              the a11y/keyboard semantics. */}
          <div className={cn('flex items-center gap-1', selectorsLocked && 'pointer-events-none opacity-60')}>
            {/* Workspace selector: interactive while the active session is
                FRESH (confirmed-empty transcript, no task — ADR-091); the
                pin branch takes over once the fresh window closes. Sessions
                are created eagerly, so "no session yet" never happens.
                Renders nothing in CHAT mode. */}
            {editing ? <ScheduledWorkspaceSelector /> : <SessionWorkspaceSelector disabled={selectorsLocked} />}
            <ModelCombobox editing={editing} disabled={selectorsLocked || scheduleSaving} />
            <ReasoningCombobox editing={editing} disabled={selectorsLocked || scheduleSaving} />
            <div className="w-px h-4 bg-border mx-1" />
            {/* Goal/E2S/budget use the WIDER mode-toggle lock (see the
                computation above): unlike model/reasoning they do not unlock
                on a cooperative pause or a lingering failed task, because a
                mode-armed send would abandon the unfinished task. */}
            {/* E2S renders itself only while the experimental gate is on
                (see E2SToggle) — no extra gating here. */}
            <E2SToggle disabled={modeTogglesLocked} lockReason={modeToggleLockTitle} />
            <GoalToggle disabled={modeTogglesLocked} lockReason={modeToggleLockTitle} blocked={goalBlocked} />
            {!editing && goalEnabled && <BudgetCombobox disabled={modeTogglesLocked} />}
          </div>
        </>
      )}
      <div className="flex-1" />
      {showCancel ? (
        <>
          {/* Pause (running) / Resume (paused) flank the Stop button. A
              cooperative pause unlocks the input for a nudge-resume; Resume
              with a typed message sends it as the nudge (the send flow
              resumes the paused task with the text — see handleResume),
              without one it re-enters the task plainly. While a pause is in flight
              (between the Pause click and the session_paused event) the
              action button is a NON-CLICKABLE spinner: the ReAct loop is
              still stopping, so neither Pause nor Resume is meaningful and
              the input stays locked (no premature nudge-resume).
              Suppressed entirely while compacting: the compaction flow owns
              the pause signal, and a stale taskActive (session_paused is
              suppressed while compacting) must not render a Pause button —
              only Stop remains. */}
          {compacting ? null : paused ? (
            <Button
              variant="outline"
              size="icon"
              onClick={handleResume}
              // Mirror the Send button's in-flight-uploads lock: Resume with
              // a draft routes through the send flow, whose guard would
              // otherwise consume the click with only a transient hint —
              // disabling the button states the lock up front.
              disabled={attachmentsUploading}
              className="shrink-0 h-8 w-8 rounded-md border-success text-success hover:bg-success/10 active:bg-success/20"
              title={attachmentsUploading ? 'Processing attachments — resume unlocks when they finish' : 'Resume task'}
              aria-label="Resume task"
            >
              <Play className="h-3.5 w-3.5 fill-current" />
            </Button>
          ) : pausing ? (
            <Button
              variant="ghost"
              size="icon"
              disabled
              className="shrink-0 h-8 w-8 rounded-md text-warning"
              title="Pausing — waiting for the current step to finish"
              aria-label="Pausing task"
            >
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
            </Button>
          ) : taskActive ? (
            <Button
              variant="ghost"
              size="icon"
              onClick={handlePause}
              className="shrink-0 h-8 w-8 rounded-md text-warning hover:bg-warning/10 active:bg-warning/20"
              title="Pause task"
              aria-label="Pause task"
            >
              <Pause className="h-3.5 w-3.5" />
            </Button>
          ) : null}
          <Button
            variant="outline"
            size="icon"
            onClick={cancel}
            className="shrink-0 h-8 w-8 rounded-md border-destructive text-destructive hover:bg-destructive/10 active:bg-destructive/20"
            title="Cancel"
            aria-label="Cancel task"
          >
            <Square className="h-3.5 w-3.5 fill-current" />
          </Button>
        </>
      ) : mode === 'chat' ? (
        <>
          {optimizeError && (
            <span
              className="text-xs text-destructive italic mr-1 truncate max-w-[200px]"
              title={optimizeError}
              role="alert"
            >
              {optimizeError}
            </span>
          )}
          {sendError && (
            <span
              className="text-xs text-destructive italic mr-1 truncate max-w-[200px]"
              title={sendError}
              role="alert"
            >
              {sendError}
            </span>
          )}
          {/* The armed schedule replaces the send affordance: a compact
              summary of what the save-Clock will freeze (the full schedule
              is one calendar-click away in the dialog). */}
          {scheduleArmed !== null && (
            <span
              className="text-xs italic text-info mr-1 truncate max-w-[240px]"
              title={armedSummary}
              data-testid="schedule-armed-hint"
            >
              {armedSummary}
            </span>
          )}
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={handleOptimize}
            disabled={editing || !hasContent || isOptimizing || isInputDisabled}
            title={serviceCallTitle(isOptimizing, 'Optimizing…', 'Optimize prompt')}
            aria-label="Optimize prompt"
            className="text-muted-foreground hover:text-foreground"
          >
            {isOptimizing
              ? <Loader2 className="size-3.5 animate-spin" />
              : <Sparkles className="size-3.5" />}
          </Button>
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={handleScheduleClick}
            // A fresh arm needs a draft to schedule; an armed schedule
            // (either kind) re-opens its dialog for adjusting regardless of
            // the current draft.
            disabled={scheduleSaving || (!editing && scheduleArmed === null && (!hasContent || isInputDisabled))}
            title={!editing && scheduleArmed === null ? 'Schedule task' : 'Edit schedule'}
            aria-label="Schedule task"
            data-testid="schedule-task-button"
            className={cn(
              scheduleArmed === null
                ? 'text-muted-foreground hover:text-foreground'
                : 'text-info hover:text-info hover:bg-info/10 active:bg-info/20',
            )}
          >
            <CalendarClock className="size-3.5" />
          </Button>
          {!editing && scheduleArmed === null ? (
            <Button
              onClick={handleSend}
              disabled={!hasContent || isInputDisabled || isOptimizing || attachmentsUploading}
              className="shrink-0 h-8 w-8 rounded-md text-input bg-success hover:bg-success/90 active:bg-success/75 transition-colors"
              title={attachmentsUploading ? 'Processing attachments — send unlocks when they finish' : 'Send message'}
              aria-label="Send message"
            >
              <Play className="h-3.5 w-3.5 fill-current" />
            </Button>
          ) : (
            <Button
              onClick={handleScheduleSave}
              disabled={
                scheduleSaving ||
                isOptimizing ||
                isInputDisabled ||
                (editing && !hasContent) ||
                (scheduleArmed?.kind === 'new' && (!hasContent || attachmentsUploading))
              }
              className="shrink-0 h-8 w-8 rounded-md text-input bg-info hover:bg-info/90 active:bg-info/75 transition-colors"
              title={
                scheduleArmed?.kind === 'new' && attachmentsUploading
                  ? 'Processing attachments — save unlocks when they finish'
                  : 'Save scheduled task'
              }
              aria-label="Save scheduled task"
              data-testid="schedule-save-button"
            >
              {scheduleSaving
                ? <Loader2 className="h-3.5 w-3.5 animate-spin" />
                : <Clock className="h-3.5 w-3.5" />}
            </Button>
          )}
        </>
      ) : null}
      {/* The schedule dialog (modal, portal-escaped). The store drives its
          visibility: the calendar button above, the Scheduled list's edit
          action, or any armForEdit caller can open it. */}
      <ScheduleTaskDialog taskEdit={taskEdit} />
    </div>
  )
}
