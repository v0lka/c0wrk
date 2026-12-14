import type { ReactNode } from 'react'
import { Eye, Loader2, RefreshCw, Sparkles } from 'lucide-react'
import { cn } from '@/lib/utils'
import {
  answerCategoryLabel,
  answerSecondaryLabels,
  useAnswerPresentationError,
  useAnswerPresentationGenerating,
  useAnswerPresentationRow,
  useAnswerPresentationsStore,
} from '@/stores/answerPresentationsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'

interface AnswerPresentationCardProps {
  /** The session the answer belongs to. */
  sessionId: string
  /** The final answer's durable id (the presentation key). */
  answerId: string
  /** The untouched original markdown — always the surface rendered in chat. */
  markdown: ReactNode
}

/**
 * The presentation controls of a FINAL assistant answer (specs/domains/
 * answer-presentation.md, ADR-154 amended by ADR-156).
 *
 * The chat NEVER renders the formatted HTML: the artifact lives in the File
 * Viewer's virtual tab (c0wrk:answer:<answer_id>). The card offers:
 *
 * - no prepared HTML yet (no row, or a declined pass) → ONE "Format" button;
 *   clicking it prepares the HTML, persists it, and opens it in the viewer;
 * - a prepared (generated) artifact → "Reformat" and "View" (icons: RefreshCw
 *   and Eye). Reformat regenerates and replaces the answer's own row; View
 *   opens the artifact tab;
 * - an in-flight pass → the cosmetic "Formatting answer…" indicator;
 * - a failure → the error text plus Retry.
 *
 * Every control is gated on the effective feature switch
 * (answer_presentation.enabled ∧ experimental.enabled): with the feature off
 * the answer renders as plain markdown (no indicator, error, or action).
 * A failed pass on a prepared artifact keeps the Reformat/View chrome with
 * the error and Retry rendered alongside it.
 */
export function AnswerPresentationCard({ sessionId, answerId, markdown }: AnswerPresentationCardProps) {
  const row = useAnswerPresentationRow(sessionId, answerId)
  const generating = useAnswerPresentationGenerating(sessionId, answerId)
  const error = useAnswerPresentationError(sessionId, answerId)
  const gateEnabled = useAnswerPresentationsStore((s) => s.gateEnabled)
  const experimentalEnabled = useExperimentalStore((s) => s.enabled)

  const effectiveGate = gateEnabled && experimentalEnabled
  const generated = row !== null && row.status === 'generated'

  const runPass = () => {
    void useAnswerPresentationsStore.getState().generate(answerId).then((applied) => {
      // A first pass that produced an artifact opens it straight away in the
      // viewer area (the Format action's contract); a decline keeps the
      // original markdown as the surface.
      if (applied !== null && applied.status === 'generated' && !generated) {
        useFileViewerStore.getState().openAnswer(answerId)
      }
    })
  }

  const openViewer = () => useFileViewerStore.getState().openAnswer(answerId)

  return (
    <>
      {markdown}
      {!effectiveGate ? null : generating ? (
        <div className="flex items-center gap-1.5 mt-1 text-xs text-muted-foreground" data-testid="answer-presentation-indicator">
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
          <span>Formatting answer…</span>
        </div>
      ) : generated && row !== null ? (
        <>
          <div className="flex flex-wrap items-center gap-2 mt-1" data-testid="answer-presentation-chrome">
            <ActionButton
              label="Reformat"
              icon={<RefreshCw className="h-3.5 w-3.5" />}
              testId="answer-reformat-button"
              title={`Reformat (${answerCategoryLabel(row.category)}${
                answerSecondaryLabels(row).length > 0 ? ` +${answerSecondaryLabels(row).join(', +')}` : ''
              })`}
              onClick={runPass}
            />
            <ActionButton
              label="View"
              icon={<Eye className="h-3.5 w-3.5" />}
              testId="answer-view-button"
              title="View formatted answer"
              onClick={openViewer}
            />
          </div>
          {error !== null && <PresentationError error={error} onRetry={runPass} />}
        </>
      ) : error !== null ? (
        <PresentationError error={error} onRetry={runPass} />
      ) : (
        <ActionButton
          label="Format"
          icon={<Sparkles className="h-3.5 w-3.5" />}
          testId="answer-present-button"
          title="Format answer"
          className="mt-1"
          onClick={runPass}
        />
      )}
    </>
  )
}

/** The failed manual pass: the error text plus the Retry action. */
function PresentationError({ error, onRetry }: { error: string; onRetry: () => void }) {
  return (
    <div className="flex items-center gap-2 mt-1 text-xs" data-testid="answer-presentation-error">
      <span className="text-destructive">{error}</span>
      <button
        type="button"
        className="text-success underline underline-offset-2"
        onClick={onRetry}
      >
        Retry
      </button>
    </div>
  )
}

/** One labeled action pill (success-tinted — the feature's control color). */
function ActionButton({
  label,
  icon,
  title,
  testId,
  className,
  onClick,
}: {
  label: string
  icon: ReactNode
  title: string
  testId: string
  className?: string
  onClick: () => void
}) {
  return (
    <button
      type="button"
      title={title}
      aria-label={label}
      data-testid={testId}
      className={cn(
        'inline-flex items-center gap-1.5 rounded-md border border-success/40 bg-success/10 px-2 py-0.5 text-xs font-medium text-success hover:bg-success/20',
        className,
      )}
      onClick={onClick}
    >
      {icon}
      <span>{label}</span>
    </button>
  )
}
