import { useSessionStore } from '@/stores/sessionStore'
import {
  answerCategoryLabel,
  answerSecondaryLabels,
  useAnswerPresentationRow,
} from '@/stores/answerPresentationsStore'
import { AnswerArtifactFrame } from '@/components/chat/AnswerArtifactFrame'

interface AnswerArtifactTabProps {
  /** The presentation row's task id — the correlation key the virtual tab
   *  path carries (c0wrk:answer:<task_id>). */
  taskId: string
}

/**
 * The File Viewer's answer-presentation tab (the «Развернуть во вьюере» card
 * action): the sandboxed artifact frame at full viewer width, so the chat
 * and the artifact are visible side by side
 * (specs/domains/answer-presentation.md, the c0wrk:graph virtual-tab
 * pattern — no getFileIcon RPC, the tab name pinned by fileNameFromPath).
 *
 * The frame's content is self-sufficient: its src addresses the task id
 * directly (the route reads the row by task, recency-ordered — the frame
 * never depends on this component's store reads). The store's row is used
 * only for the chrome (the category chip's label) and rendered ONLY when it
 * is the ACTIVE session's row for THIS task — after a session switch the
 * slot belongs to another session, and a stale tab degrades to the notice
 * instead of showing another session's chip over this task's artifact.
 */
export function AnswerArtifactTab({ taskId }: AnswerArtifactTabProps) {
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const row = useAnswerPresentationRow(sessionId)

  // The row matches this tab only when it is the active session's latest row
  // AND its task is the tab's task. Anything else (a session switch, a newer
  // task's row) degrades the chrome — the frame still serves the task's own
  // artifact through its URL.
  const rowMatches = row !== null && row.task_id === taskId
  const generated = rowMatches && row !== null && row.status === 'generated'

  if (!generated || row === null) {
    return (
      <div className="flex-1 flex items-center justify-center p-4">
        <p className="text-sm text-muted-foreground text-center">
          {rowMatches
            ? 'Эта задача не имеет оформленного ответа.'
            : 'Оформление ответа недоступно — переключитесь на его сессию или откройте его из карточки ответа.'}
        </p>
      </div>
    )
  }

  return (
    <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar p-3">
      {/* key on the row's version: a regenerate landing remounts the frame so
          the fresh artifact is fetched (the route serves no-store, but an
          unchanged src would keep the stale document). */}
      <AnswerArtifactFrame
        key={row.created_at}
        taskId={taskId}
        categories={[answerCategoryLabel(row.category, row.language), ...answerSecondaryLabels(row)]}
      />
    </div>
  )
}
