import type { ReactNode } from 'react'
import { EyeOff, Loader2, Maximize2, RefreshCw, Sparkles } from 'lucide-react'
import { useAnswerPresentationsStore, useAnswerPresentationGenerating, useAnswerPresentationError, useAnswerPresentationHidden, useAnswerPresentationRow, useAnswerPresentationView, answerCategoryLabel, answerSecondaryLabels, type AnswerPresentationView } from '@/stores/answerPresentationsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { AnswerArtifactFrame } from '@/components/chat/AnswerArtifactFrame'

interface AnswerPresentationCardProps {
  /** The session the card's presentation belongs to. */
  sessionId: string
  /** The original markdown half, rendered as-is when the view is «Оригинал»
   *  (or no generated presentation exists). Passed as a ready element so the
   *  memoized MarkdownViewer bails on re-renders of THIS component — only the
   *  presentation state re-renders, the answer's markdown parse never reruns. */
  markdown: ReactNode
}

/**
 * The presentation surface of the FINAL assistant message card
 * (specs/domains/answer-presentation.md, ADR-154): the «Оригинал / Оформлено»
 * toggle, the category chip, the actions (regenerate / hide / expand to the
 * File Viewer's virtual tab), the cosmetic «Оформляю ответ…» indicator and
 * the manual «Оформить» action.
 *
 * Progressive rhythm: the answer stays the surface until a presentation
 * exists; the artifact never delays or replaces it (the view only flips on
 * the user's toggle, or after the manual action the user just clicked).
 *
 * The indicator is cosmetic ONLY — it never creates a pending action and
 * never reaches the live-sessions indicator: the task is already finished,
 * this is a post-finish presentation pass (the UX contract).
 *
 * Rendered by AssistantMessage for the final assistant message only (the
 * AnswerPresentationTargetContext match, gated on the bookmarkable scope so
 * preview renders never mount it). This is the ONLY component subscribing to
 * the presentation store on the chat path — non-final assistant messages
 * re-render never when the row lands.
 */
export function AnswerPresentationCard({ sessionId, markdown }: AnswerPresentationCardProps) {
  const row = useAnswerPresentationRow(sessionId)
  const view = useAnswerPresentationView(sessionId)
  const generating = useAnswerPresentationGenerating(sessionId)
  const error = useAnswerPresentationError(sessionId)
  const hidden = useAnswerPresentationHidden(sessionId)
  const gateEnabled = useAnswerPresentationsStore((s) => s.gateEnabled)
  const experimentalEnabled = useExperimentalStore((s) => s.enabled)

  // Hidden: the user dismissed THIS presentation — the original markdown is
  // the whole card until a new task's row resets the state.
  if (hidden) return <>{markdown}</>

  const store = useAnswerPresentationsStore.getState()
  const generated = row !== null && row.status === 'generated'
  // The secondary chip labels (the row's SECONDARY assignments, localized
  // in the answer's language) — computed per render in the render body, a
  // small bounded array (the wire caps it at four assignments).
  const secondaryLabels = row !== null ? answerSecondaryLabels(row) : []
  // The manual action's availability: no row yet (the pre-gate auto-skipped,
  // or the feature was off at finish time), the effective gate on, nothing
  // in flight, nothing failed. A DECLINED row hides it — the presenter
  // already judged the answer prose; the row's existence is the answer.
  const canPresent = row === null && !generating && error === null && gateEnabled && experimentalEnabled

  const content = generated && view === 'formatted' && row !== null ? (
    // key on the row's version: a regenerate landing remounts the frame so
    // the fresh artifact is fetched (the route serves no-store, but an
    // unchanged src would keep the stale document).
    <AnswerArtifactFrame
      key={row.created_at}
      taskId={row.task_id}
      categories={[answerCategoryLabel(row.category, row.language), ...secondaryLabels]}
    />
  ) : (
    markdown
  )

  return (
    <>
      {content}
      {/* The presentation chrome: BELOW the answer it presents, beside the
          copy/time footer's row of affordances. Never rendered while a
          presentation pass is in flight — the indicator replaces it (a
          second click must not stack passes). */}
      {generating ? (
        <div className="flex items-center gap-1.5 mt-1 text-xs text-muted-foreground" data-testid="answer-presentation-indicator">
          <Loader2 className="h-3.5 w-3.5 animate-spin" />
          <span>Оформляю ответ…</span>
        </div>
      ) : error !== null ? (
        <div className="flex items-center gap-2 mt-1 text-xs" data-testid="answer-presentation-error">
          <span className="text-destructive">{error}</span>
          <button
            type="button"
            className="text-muted-foreground hover:text-foreground underline underline-offset-2"
            onClick={() => void store.generate()}
          >
            Повторить
          </button>
        </div>
      ) : canPresent ? (
        <button
          type="button"
          title="Оформить"
          className="mt-1 inline-flex items-center gap-1.5 text-xs text-muted-foreground hover:text-foreground"
          data-testid="answer-present-button"
          onClick={() => void store.generate()}
        >
          <Sparkles className="h-3.5 w-3.5" />
          <span>Оформить</span>
        </button>
      ) : generated && row !== null ? (
        <div className="flex flex-wrap items-center gap-2 mt-1" data-testid="answer-presentation-chrome">
          <ViewToggle view={view} onChange={(next) => store.setView(next)} />
          <span
            className="text-xs px-1.5 py-0.5 rounded bg-muted text-muted-foreground"
            data-testid="answer-category-chip"
          >
            {answerCategoryLabel(row.category, row.language)}
          </span>
          {secondaryLabels.map((label, index) => (
            <span
              key={`${label}-${index}`}
              className="text-xs text-muted-foreground"
              data-testid="answer-secondary-category-chip"
            >
              +{label}
            </span>
          ))}
          <div className="flex items-center gap-1 ml-auto">
            <ChromeAction
              testId="answer-regenerate-action"
              title="Перегенерировать оформление"
              onClick={() => void store.generate()}
            >
              <RefreshCw className="h-3.5 w-3.5" />
            </ChromeAction>
            <ChromeAction
              testId="answer-hide-action"
              title="Скрыть оформление"
              onClick={() => store.hide()}
            >
              <EyeOff className="h-3.5 w-3.5" />
            </ChromeAction>
            <ChromeAction
              testId="answer-expand-action"
              title="Развернуть во вьюере"
              onClick={() => useFileViewerStore.getState().openAnswer(row.task_id)}
            >
              <Maximize2 className="h-3.5 w-3.5" />
            </ChromeAction>
          </div>
        </div>
      ) : null}
    </>
  )
}

/** The «Оригинал / Оформлено» segmented toggle. */
function ViewToggle({ view, onChange }: { view: AnswerPresentationView; onChange: (view: AnswerPresentationView) => void }) {
  return (
    <div
      className="inline-flex items-center rounded-md border border-border p-0.5"
      role="group"
      aria-label="Вид ответа"
      data-testid="answer-view-toggle"
    >
      <ToggleOption label="Оригинал" active={view === 'original'} onClick={() => onChange('original')} />
      <ToggleOption label="Оформлено" active={view === 'formatted'} onClick={() => onChange('formatted')} />
    </div>
  )
}

function ToggleOption({ label, active, onClick }: { label: string; active: boolean; onClick: () => void }) {
  return (
    <button
      type="button"
      title={label}
      aria-pressed={active}
      className={
        active
          ? 'px-2 py-0.5 text-xs rounded font-medium bg-muted text-foreground'
          : 'px-2 py-0.5 text-xs rounded text-muted-foreground hover:text-foreground'
      }
      onClick={onClick}
    >
      {label}
    </button>
  )
}

/** One icon-only chrome action (title = the accessible label). */
function ChromeAction({ title, onClick, testId, children }: { title: string; onClick: () => void; testId: string; children: ReactNode }) {
  return (
    <button
      type="button"
      title={title}
      aria-label={title}
      data-testid={testId}
      className="p-1 rounded text-muted-foreground hover:text-foreground hover:bg-muted/50"
      onClick={onClick}
    >
      {children}
    </button>
  )
}
