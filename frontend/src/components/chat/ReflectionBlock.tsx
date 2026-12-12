import { memo } from 'react'
import { AlertTriangle } from 'lucide-react'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { bookmarkKey } from '@/lib/bookmarks'
import { itemKeyOf } from '@/lib/chatSearch'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { useSearchRevealLatch } from '@/hooks/useSearchReveal'
import { SearchMarkText } from './SearchMarkText'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import type { DisplayItem } from '@/types/messages'

type ReflectionItem = Extract<DisplayItem, { kind: 'reflection' }>

const actionBadgeColors: Record<string, string> = {
  retry: 'bg-info/15 text-info border-info/30',
  replan: 'bg-warning/15 text-warning border-warning/30',
  abort: 'bg-destructive/15 text-destructive border-destructive/30',
}

/** Whether a corpus field renders inside the Details collapsible. Enumerated
 *  by EXCLUSION: `summary` and `suggestedAction` are the always-visible
 *  header fields, every other reflection field is a Details field — rootCause
 *  / failureAnalysis / actionPlan / reasoning plus the index-shaped
 *  hypotheses.N. The reveal latch is scoped through this predicate: a match
 *  in an always-visible field has nothing to open, so it must not pop the
 *  Details collapsible open. Module-constant — the latch's store selector
 *  captures it by identity (an inline closure would re-subscribe per render). */
const isDetailsField = (fieldId: string): boolean =>
  fieldId !== 'summary' && fieldId !== 'suggestedAction'

export const ReflectionBlock = memo(function ReflectionBlock({ item }: { item: ReflectionItem }) {
  const { summary, suggestedAction, rootCause, failureAnalysis, actionPlan, reasoning, hypotheses, attempt, maxAttempts } = item
  const badgeColor = actionBadgeColors[suggestedAction] ?? 'bg-muted text-muted-foreground border-border'
  // Boolean-coerced: it feeds the reveal latch's typed `enabled` option as
  // well as the JSX gate below.
  const hasDetails = !!(rootCause || actionPlan || failureAnalysis || reasoning || hypotheses.length > 0)

  // Chat search wiring: every corpus field of the reflection carries its
  // highlight token; the Details collapsible (where the detail fields render)
  // latches open while the active match lives in one of THOSE fields (the
  // matchesField scope — a summary/suggestedAction match is visible already
  // and must not open the fold). The latch (shared hook) is hasDetails-aware
  // — a summary-only reflection has no Details section to open.
  const key = itemKeyOf(item)
  const summaryHighlight = useMarkdownSearchHighlight(key, 'summary')
  const actionHighlight = useMarkdownSearchHighlight(key, 'suggestedAction')
  const rootCauseHighlight = useMarkdownSearchHighlight(key, 'rootCause')
  const failureHighlight = useMarkdownSearchHighlight(key, 'failureAnalysis')
  const planHighlight = useMarkdownSearchHighlight(key, 'actionPlan')
  const reasoningHighlight = useMarkdownSearchHighlight(key, 'reasoning')
  // `key` IS bookmarkKey(item) (the same id formula), so the reveal resolves
  // the Details collapsible's own registration. Gated on search mode like
  // every reveal latch — the retained last run must not self-open the
  // Details on a remount.
  useSearchRevealLatch(key, () => {
    collapsibleRegistry.get(key)?.(true)
  }, { gated: true, enabled: hasDetails, matchesField: isDetailsField })

  return (
    <div className="border-l-2 border-warning/60 rounded pl-3 py-2">
      <div className="flex items-center gap-1.5 text-sm">
        <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-warning" />
        <span className="text-muted-foreground">
          <SearchMarkText text={summary} token={summaryHighlight} />
        </span>
        {suggestedAction && (
          <span className={`text-xs px-1.5 py-0.5 rounded border ${badgeColor}`}>
            <SearchMarkText text={suggestedAction} token={actionHighlight} />
          </span>
        )}
        {maxAttempts > 0 && (
          <span className="text-xs text-muted-foreground/50 ml-auto shrink-0">
            Attempt {attempt}/{maxAttempts}
          </span>
        )}
      </div>
      {hasDetails && (
        <div className="mt-1.5">
          <CollapsibleBlock label="Details" revealId={bookmarkKey(item)}>
            <div className="mt-2 space-y-2 text-xs text-muted-foreground">
              {rootCause && (
                <div>
                  <span className="text-muted-foreground/60">Root cause:</span>{' '}
                  <SearchMarkText text={rootCause} token={rootCauseHighlight} />
                </div>
              )}
              {failureAnalysis && (
                <div>
                  <span className="text-muted-foreground/60">Failure analysis:</span>{' '}
                  <SearchMarkText text={failureAnalysis} token={failureHighlight} />
                </div>
              )}
              {actionPlan && (
                <div>
                  <span className="text-muted-foreground/60">Action plan:</span>{' '}
                  <SearchMarkText text={actionPlan} token={planHighlight} />
                </div>
              )}
              {hypotheses.length > 0 && (
                <div>
                  <span className="text-muted-foreground/60">Hypotheses:</span>
                  <ul className="list-disc list-inside mt-0.5 space-y-0.5">
                    {hypotheses.map((h, i) => (
                      <li key={`${i}-${h}`}>
                        <HypothesisText itemKey={key} index={i} text={h} />
                      </li>
                    ))}
                  </ul>
                </div>
              )}
              {reasoning && (
                <div>
                  <span className="text-muted-foreground/60">Reasoning:</span>{' '}
                  <SearchMarkText text={reasoning} token={reasoningHighlight} />
                </div>
              )}
            </div>
          </CollapsibleBlock>
        </div>
      )}
    </div>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))

/** One hypothesis line — the corpus field id is index-shaped
 *  (`hypotheses.${i}`), so the token derivation lives in a tiny child. */
function HypothesisText({ itemKey, index, text }: { itemKey: string; index: number; text: string }) {
  const highlight = useMarkdownSearchHighlight(itemKey, `hypotheses.${index}`)
  return <SearchMarkText text={text} token={highlight} />
}
