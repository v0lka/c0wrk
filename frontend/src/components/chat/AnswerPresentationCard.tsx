import type { ReactNode } from 'react'
import { CircleAlert, LoaderCircle, RefreshCcw, Repeat2, ScanEye, WandSparkles } from 'lucide-react'
import { cn } from '@/lib/utils'
import {
  MESSAGE_FOOTER_CONTROL_CLASS,
  MESSAGE_FOOTER_ICON_CLASS,
  MESSAGE_FOOTER_STATUS_CLASS,
} from '@/components/chat/messageControlStyles'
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
}

/**
 * The presentation controls of a FINAL assistant answer (specs/domains/
 * answer-presentation.md, ADR-154 amended by ADR-156), rendered inside the
 * message footer row (MessageFooter's `actions` slot) to the right of the
 * copy control, after the footer's vertical separator.
 *
 * The chat NEVER renders the formatted HTML: the artifact lives in the File
 * Viewer's virtual tab (c0wrk:answer:<answer_id>). The controls offer:
 *
 * - no prepared HTML yet (no row, or a declined pass) → ONE "Format" button
 *   (WandSparkles); clicking it prepares the HTML, persists it, and opens it
 *   in the viewer;
 * - a prepared (generated) artifact → "Reformat" (RefreshCcw) and "View"
 *   (ScanEye). Reformat regenerates and replaces the answer's own row; View
 *   opens the artifact tab;
 * - an in-flight pass → the cosmetic "Formatting answer…" indicator
 *   (LoaderCircle);
 * - a failure → the error text (CircleAlert) plus Retry (Repeat2).
 *
 * Every control uses the Copy control's exact styling and shares its hover
 * reveal, because MessageFooter renders the copy control, the vertical
 * separator and these controls inside one reveal wrapper. With the effective
 * feature switch off (answer_presentation.enabled ∧ experimental.enabled)
 * the footer renders no presentation controls (no indicator, error, or
 * action). A failed pass on a prepared artifact keeps the Reformat/View
 * chrome with the error and Retry rendered alongside it.
 */
export function AnswerPresentationCard({ sessionId, answerId }: AnswerPresentationCardProps) {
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

  if (!effectiveGate) return null

  return (
    <>
      {/* Vertical separator between the message's copy control and its
          presentation controls — rendered inside MessageFooter's shared
          hover-reveal wrapper, so it appears and disappears with Copy. */}
      <span
        className="mx-1 h-4 w-px shrink-0 bg-border"
        aria-hidden="true"
        data-testid="message-footer-divider"
      />
      {generating ? (
        <div
          className={cn(MESSAGE_FOOTER_STATUS_CLASS, 'whitespace-nowrap')}
          data-testid="answer-presentation-indicator"
        >
          <LoaderCircle className={cn(MESSAGE_FOOTER_ICON_CLASS, 'animate-spin')} />
          <span>Formatting answer…</span>
        </div>
      ) : generated && row !== null ? (
        <>
          <div
            className="flex shrink-0 items-center gap-1 whitespace-nowrap"
            data-testid="answer-presentation-chrome"
          >
            <ActionButton
              label="Reformat"
              icon={<RefreshCcw className={MESSAGE_FOOTER_ICON_CLASS} />}
              testId="answer-reformat-button"
              title={`Reformat (${answerCategoryLabel(row.category)}${
                answerSecondaryLabels(row).length > 0 ? ` +${answerSecondaryLabels(row).join(', +')}` : ''
              })`}
              onClick={runPass}
            />
            <ActionButton
              label="View"
              icon={<ScanEye className={MESSAGE_FOOTER_ICON_CLASS} />}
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
          icon={<WandSparkles className={MESSAGE_FOOTER_ICON_CLASS} />}
          testId="answer-present-button"
          title="Format answer"
          onClick={runPass}
        />
      )}
    </>
  )
}

/** The failed manual pass: the error text plus the Retry action. */
function PresentationError({ error, onRetry }: { error: string; onRetry: () => void }) {
  return (
    <div
      className="flex min-w-0 items-center gap-1 text-xs"
      data-testid="answer-presentation-error"
    >
      <div className={cn(MESSAGE_FOOTER_STATUS_CLASS, 'min-w-0 text-destructive')}>
        <CircleAlert className={cn(MESSAGE_FOOTER_ICON_CLASS, 'shrink-0')} />
        <span className="truncate" title={error}>
          {error}
        </span>
      </div>
      <ActionButton
        label="Retry"
        icon={<Repeat2 className={MESSAGE_FOOTER_ICON_CLASS} />}
        testId="answer-retry-button"
        title="Retry formatting"
        className="shrink-0 whitespace-nowrap"
        onClick={onRetry}
      />
    </div>
  )
}

/** One labeled action button, styled exactly like the message Copy control. */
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
      className={cn(MESSAGE_FOOTER_CONTROL_CLASS, className)}
      onClick={onClick}
    >
      {icon}
      <span>{label}</span>
    </button>
  )
}
