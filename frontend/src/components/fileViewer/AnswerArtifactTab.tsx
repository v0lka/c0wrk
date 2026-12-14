import { useSessionStore } from '@/stores/sessionStore'
import { answerCategoryLabel, answerSecondaryLabels, useAnswerPresentationRow } from '@/stores/answerPresentationsStore'
import { AnswerArtifactFrame } from '@/components/chat/AnswerArtifactFrame'

interface AnswerArtifactTabProps {
  /** The answer's durable id — the correlation key the virtual tab path
   *  carries (c0wrk:answer:<answer_id>). */
  answerId: string
}

/**
 * The File Viewer's answer-presentation tab — the ONLY surface that renders
 * the formatted HTML (ADR-156): the chat offers Format / Reformat + View, and
 * View opens this tab. The sandboxed frame fills the viewer width.
 *
 * The frame's content is self-sufficient: its src addresses the answer id
 * directly (the route reads the row by answer id). The store's row is used
 * only for the chrome (the category chip's label) and rendered ONLY when it
 * is the ACTIVE session's row for THIS answer — after a session switch the
 * store belongs to another session, and a stale tab degrades to the notice.
 */
export function AnswerArtifactTab({ answerId }: AnswerArtifactTabProps) {
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const row = useAnswerPresentationRow(sessionId, answerId)

  const generated = row !== null && row.status === 'generated'

  if (!generated || row === null) {
    return (
      <div className="flex-1 flex items-center justify-center p-4">
        <p className="text-sm text-muted-foreground text-center">
          {row !== null
            ? 'This answer has no formatted artifact.'
            : 'The answer presentation is unavailable — switch to its session or format the answer again.'}
        </p>
      </div>
    )
  }

  return (
    <div className="flex-1 min-h-0 overflow-y-auto custom-scrollbar p-3">
      {/* key on the row's version: a reformat landing remounts the frame so
          the fresh artifact is fetched (the route serves no-store, but an
          unchanged src would keep the stale document). */}
      <AnswerArtifactFrame
        key={row.created_at}
        answerId={answerId}
        categories={[answerCategoryLabel(row.category), ...answerSecondaryLabels(row)]}
      />
    </div>
  )
}
