import { useEffect, useMemo } from 'react'
import { Clock, Repeat, Pin, Loader2, ChevronRight } from 'lucide-react'
import { cn } from '@/lib/utils'
import { formatScheduledNextRun, formatScheduledRecurrence, formatScheduledRunTime } from '@/lib/formatters'
import { useSessionStatusIndicator, type SessionIndicatorStatus } from '@/hooks/useSessionStatusIndicator'
import { useSessionStore } from '@/stores/sessionStore'
import {
  useActiveScheduledTask,
  useScheduledTaskRuns,
  useScheduledTaskRunsLoading,
  useScheduledTaskRunsError,
  useScheduledStore,
  fetchScheduledTaskRuns,
} from '@/stores/scheduledStore'
import type { ScheduledRunInfo, SessionInfo } from '@/types/models'

/** The per-row status readout, derived from the run's terminal status plus
 *  (for dispatched runs) the linked session's display status. */
interface RunStatusDisplay {
  readonly label: string
  /** Tone classes for the status chip. */
  readonly className: string
  /** Hover explanation. */
  readonly title: string
}

const TONE_SUCCESS = 'border-success/40 text-success'
const TONE_DESTRUCTIVE = 'border-destructive/40 text-destructive'
const TONE_WARNING = 'border-warning/40 text-warning'
const TONE_MUTED = 'border-border text-muted-foreground'
const TONE_INFO = 'border-info/40 text-info'

function resolveRunDisplay(run: ScheduledRunInfo, status?: SessionIndicatorStatus): RunStatusDisplay {
  if (run.status === 'failed') {
    return {
      label: 'Failed',
      className: TONE_DESTRUCTIVE,
      title: run.error !== undefined && run.error !== '' ? run.error : 'The dispatch attempt failed',
    }
  }
  if (run.status === 'skipped') {
    return {
      label: 'Skipped',
      className: TONE_MUTED,
      title: 'Skipped by the engine — the previous occurrence was still occupied',
    }
  }
  if (status === undefined) {
    // Dispatched, but its session is not in the active project's list
    // (deleted, or created in another window) — the ledger's own claim is
    // all that can be shown.
    return { label: 'Sent', className: TONE_INFO, title: 'Dispatched to its session' }
  }
  switch (status) {
    case 'active':
      return { label: 'Running', className: TONE_SUCCESS, title: 'The instance session is running' }
    case 'pending':
      return {
        label: 'Awaiting response',
        className: TONE_WARNING,
        title: 'The instance session waits for your response',
      }
    case 'failed':
      return {
        label: 'Failed',
        className: TONE_DESTRUCTIVE,
        title: 'The instance session has a failed task — resume available',
      }
    case 'paused':
      return { label: 'Paused', className: TONE_WARNING, title: 'The instance session is paused' }
    default:
      return { label: 'Completed', className: TONE_MUTED, title: 'The instance session settled' }
  }
}

function StatCard({ label, value, tone }: { label: string; value: number | string; tone?: string }): React.JSX.Element {
  return (
    <div
      className={cn('flex flex-col gap-0.5 rounded-md border border-border bg-muted/30 px-3 py-1.5 min-w-[72px]', tone)}
      data-testid={`scheduled-stat-${label.toLowerCase().replace(/\s+/g, '-')}`}
    >
      <span className="text-lg leading-6 font-medium tabular-nums">{value}</span>
      <span className="text-xs text-muted-foreground">{label}</span>
    </div>
  )
}

function FieldRow({ label, value, title }: { label: string; value: string; title?: string }): React.JSX.Element {
  return (
    <div className="flex items-baseline gap-2 text-xs" data-testid={`scheduled-field-${label.toLowerCase().replace(/\s+/g, '-')}`}>
      <span className="w-24 shrink-0 text-muted-foreground">{label}</span>
      <span className="text-foreground truncate" title={title ?? value}>{value}</span>
    </div>
  )
}

function RunRow({ run, session, projectId }: { run: ScheduledRunInfo; session: SessionInfo | undefined; projectId: string }): React.JSX.Element {
  const status = useSessionStatusIndicator(session?.id ?? null, session?.unfinished_task_status, session?.archived)
  const display = resolveRunDisplay(run, session ? status : undefined)
  const clickable = session !== undefined && run.session_id !== ''
  const openSession = () => {
    useSessionStore.getState().selectSession(run.session_id, projectId)
  }
  const inner = (
    <>
      <span className="text-xs text-muted-foreground tabular-nums shrink-0" title={run.started_at}>
        {formatScheduledRunTime(run.started_at)}
      </span>
      <span className={cn('inline-flex items-center h-5 px-2 rounded-md border text-xs shrink-0', display.className)} title={display.title}>
        {display.label}
      </span>
      <span className="flex-1 min-w-0 truncate text-xs text-muted-foreground" title={session?.name ?? undefined}>
        {session?.name ?? ''}
      </span>
      {clickable && <ChevronRight className="size-3.5 shrink-0 text-muted-foreground" />}
    </>
  )
  if (!clickable) {
    return (
      <div
        className="flex items-center gap-3 px-3 py-1.5 rounded-md border border-transparent text-muted-foreground"
        data-testid="scheduled-run-row"
        data-run-status={run.status}
      >
        {inner}
      </div>
    )
  }
  return (
    <button
      type="button"
      onClick={openSession}
      className="flex items-center gap-3 w-full text-left px-3 py-1.5 rounded-md border border-transparent hover:bg-muted/50 hover:border-border transition-colors"
      title="Open this run's session"
      data-testid="scheduled-run-row"
      data-run-status={run.status}
      data-session-id={run.session_id}
    >
      {inner}
    </button>
  )
}

function RunHistory({ runs, loading, projectId }: { runs: ScheduledRunInfo[]; loading: boolean; projectId: string }): React.JSX.Element {
  const sessions = useSessionStore((s) => s.sessions)
  const byId = useMemo(() => new Map(sessions?.map((s) => [s.id, s])), [sessions])
  if (!loading && runs.length === 0) {
    return (
      <p className="px-3 py-2 text-xs text-muted-foreground/70" data-testid="scheduled-runs-empty">
        No runs yet — the first firing lands here.
      </p>
    )
  }
  return (
    <div className="flex flex-col gap-0.5">
      {loading && (
        <div role="status" className="flex items-center justify-center gap-2 py-4 text-muted-foreground" data-testid="scheduled-runs-loading">
          <Loader2 className="size-4 animate-spin" />
          <span className="text-xs">Loading runs…</span>
        </div>
      )}
      {runs.map((run) => (
        <RunRow
          key={run.id}
          run={run}
          session={byId.get(run.session_id)}
          projectId={projectId}
        />
      ))}
    </div>
  )
}

/** Section heading shared by the panel's blocks. */
function SectionTitle({ children }: { children: string }): React.JSX.Element {
  return <h3 className="text-xs font-semibold uppercase tracking-wide text-muted-foreground">{children}</h3>
}

export function ScheduledTaskPanel(): React.JSX.Element {
  const task = useActiveScheduledTask()
  const taskId = task?.id ?? ''
  const runs = useScheduledTaskRuns(taskId)
  const runsLoading = useScheduledTaskRunsLoading(taskId)
  const runsError = useScheduledTaskRunsError(taskId)
  const hasLedger = useScheduledStore((s) => s.runsByTaskId[taskId] !== undefined)

  // Reload only when the selected task's ledger advances, not on unrelated saves.
  useEffect(() => {
    if (taskId !== '') void fetchScheduledTaskRuns(taskId)
  }, [taskId, task?.runs.last?.id, task?.runs.total])

  if (task === null) {
    return (
      <div className="flex-1 flex items-center justify-center p-8 text-xs text-muted-foreground" data-testid="scheduled-task-missing">
        Scheduled task not loaded — reopen it from the Scheduled list.
      </div>
    )
  }

  const summary = task.runs
  const recurring = task.recurrence !== undefined
  const last = summary.last
  const params = task.params
  const mentionCount =
    params.active_skills.length + params.active_agents.length + params.active_mcp_servers.length

  return (
    <div className="p-4 space-y-4 max-w-3xl w-full mx-auto min-w-0" data-testid="scheduled-task-panel">
      <header className="flex items-center gap-2">
        {recurring ? (
          <span className="shrink-0" title="Recurring scheduled task">
            <Repeat className="size-4 text-muted-foreground" aria-label="Recurring scheduled task" />
          </span>
        ) : (
          <span className="shrink-0" title="One-shot scheduled task">
            <Clock className="size-4 text-muted-foreground" aria-label="One-shot scheduled task" />
          </span>
        )}
        <h2 className="text-sm font-medium truncate" title={task.name} data-testid="scheduled-task-name">
          {task.name}
        </h2>
        {task.pinned && (
          <span className="inline-flex items-center gap-1 px-1.5 h-5 rounded-md border border-warning/40 text-warning text-xs shrink-0" title="Pinned task">
            <Pin className="size-3" />
          </span>
        )}
        {recurring && task.single_session && (
          <span
            className="inline-flex items-center h-5 px-2 rounded-md border border-info/40 text-info text-xs shrink-0"
            title="Every firing continues the same session instead of creating a new one"
          >
            Single session
          </span>
        )}
      </header>

      <section className="flex flex-col gap-1 rounded-md border border-border bg-card p-3">
        <SectionTitle>Schedule</SectionTitle>
        <FieldRow label="Repeat" value={formatScheduledRecurrence(task.recurrence)} />
        <FieldRow
          label="Next run"
          value={formatScheduledNextRun(task.next_run_at)}
          title={task.next_run_at === undefined ? 'Not currently scheduled' : task.next_run_at}
        />
        {recurring && !task.single_session && <FieldRow label="Sessions" value="New session per run" />}
        <FieldRow label="Created" value={formatScheduledRunTime(task.created_at)} title={task.created_at} />
      </section>

      <section className="flex flex-col gap-1 rounded-md border border-border bg-card p-3">
        <SectionTitle>Parameters</SectionTitle>
        <FieldRow label="Model" value={params.model_override !== '' ? params.model_override : 'Default'} />
        <FieldRow label="Reasoning" value={params.reasoning_effort !== '' ? params.reasoning_effort : 'Default'} />
        <FieldRow
          label="Mentions"
          value={
            mentionCount === 0
              ? 'None'
              : `${mentionCount} (${[...params.active_skills, ...params.active_agents, ...params.active_mcp_servers].join(', ')})`
          }
          title={mentionCount === 0 ? undefined : [
            params.active_skills.length > 0 ? `Skills: ${params.active_skills.join(', ')}` : '',
            params.active_agents.length > 0 ? `Agents: ${params.active_agents.join(', ')}` : '',
            params.active_mcp_servers.length > 0 ? `MCP servers: ${params.active_mcp_servers.join(', ')}` : '',
          ].filter(Boolean).join('\n')}
        />
        <FieldRow
          label="Workspace"
          value={params.workspace !== undefined ? `branch ${params.workspace.branch}` : 'local'}
          title={params.workspace !== undefined ? `Managed worktree on ${params.workspace.branch}` : 'Project working tree'}
        />
        <FieldRow
          label="Workdirs"
          value={params.workdirs.length === 0 ? 'None' : `${params.workdirs.length}`}
          title={params.workdirs.length === 0 ? undefined : params.workdirs.map((w) => w.path).join('\n')}
        />
        <FieldRow
          label="Attachments"
          value={params.attachments.length === 0 ? 'None' : `${params.attachments.length}`}
          title={params.attachments.length === 0 ? undefined : params.attachments.map((a) => a.original_name).join('\n')}
        />
      </section>

      <section className="flex flex-col gap-2 rounded-md border border-border bg-card p-3">
        <SectionTitle>Statistics</SectionTitle>
        <div className="flex flex-wrap gap-2">
          <StatCard label="Runs" value={summary.total} />
          <StatCard label="Successful dispatches" value={summary.dispatched} tone={TONE_INFO} />
          <StatCard label="Failed" value={summary.failed} tone={summary.failed > 0 ? TONE_DESTRUCTIVE : undefined} />
          <StatCard label="Skipped" value={summary.skipped} />
        </div>
        <FieldRow
          label="Last run"
          value={last === undefined ? 'Never' : formatScheduledRunTime(last.started_at)}
          title={last === undefined ? 'The task has not fired yet' : last.started_at}
        />
      </section>

      <section className="flex flex-col gap-1 rounded-md border border-border bg-card p-3">
        <SectionTitle>Run history</SectionTitle>
        {runsError !== null && !runsLoading && (
          <div className="flex items-center gap-2 text-xs" data-testid="scheduled-runs-error">
            <span role="alert" className="min-w-0 break-words text-destructive">Failed to load runs: {runsError}</span>
            <button type="button" className="shrink-0 underline" onClick={() => void fetchScheduledTaskRuns(taskId)}>
              Retry
            </button>
          </div>
        )}
        {(runs.length > 0 || runsLoading || runsError === null) && (
          <RunHistory runs={runs} loading={runsLoading || !hasLedger} projectId={task.project_id} />
        )}
      </section>
    </div>
  )
}
