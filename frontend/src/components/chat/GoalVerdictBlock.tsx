import { memo } from 'react'
import { ShieldAlert, ShieldX } from 'lucide-react'
import type { DisplayItem } from '@/types/messages'
import { cn } from '@/lib/utils'
import { GoalEvidenceItem } from './GoalProposalPanel'

type GoalVerdictItem = Extract<DisplayItem, { kind: 'goal_verdict' }>

interface GoalVerdictBlockProps {
  item: GoalVerdictItem
}

/**
 * Card chrome per verdict tone. Complete literal class strings — never
 * assembled by interpolation — so Tailwind's scanner emits them. Mirrors the
 * resolved branches of AutonomyDecisionBlock / GoalProposalPanel, which reuse
 * the same `rounded-md border …/30 bg-…/5 px-3 py-2` shell.
 */
const toneClasses = {
  not_met: { card: 'border-destructive/30 bg-destructive/5', icon: 'text-destructive' },
  blocked: { card: 'border-warning/30 bg-warning/5', icon: 'text-warning' },
} as const

/** The verdict badge classes — same mapping GoalProposalPanel's
 *  verdictBadgeClass uses for its settled-goal card, so the chat card and the
 *  settled card paint a verdict identically. */
const badgeClasses: Record<'not_met' | 'blocked', string> = {
  not_met: 'text-destructive border-destructive/40 bg-destructive/10',
  blocked: 'text-warning border-warning/40 bg-warning/10',
}

/**
 * The independent verifier's verdict on a "met" claim, rendered as its own
 * card in the chat stream: the verdict badge, the ADJUDICATED ATTEMPT number,
 * the verifier's reason, and the backing evidence (file-typed entries render
 * as clickable links). A rejection (`not_met`, destructive tone) means the
 * loop retries the goal; a `blocked` verdict (warning tone) means the
 * verifier judged the goal unachievable as formulated and the loop halted
 * resumable-blocked.
 *
 * Non-blocking — it reports an adjudication, not a request. Both the live
 * event (handleGoalVerdictEvent) and the reloaded persisted row (role
 * `goal_verdict`) feed the same DisplayItem, so a restart renders the
 * identical card.
 */
export const GoalVerdictBlock = memo(function GoalVerdictBlock({ item }: GoalVerdictBlockProps) {
  const { verdict, attempt, reason, evidence } = item
  const tone = toneClasses[verdict]
  const Icon = verdict === 'blocked' ? ShieldAlert : ShieldX
  // A legacy row without a structured reason falls back to the row content —
  // reconstructContent prefers the metadata `text` (the full verdict
  // message), so the card still shows the finding.
  const body = reason || item.message.content

  return (
    <div className={cn('rounded-md border px-3 py-2', tone.card)}>
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <Icon className={cn('h-3.5 w-3.5 shrink-0', tone.icon)} />
        <span>Verifier verdict</span>
        <span
          className={`inline-flex items-center rounded border px-1.5 py-0.5 text-xs font-medium uppercase tracking-wide ${badgeClasses[verdict]}`}
        >
          {verdict}
        </span>
        <span className="text-muted-foreground/70">attempt {attempt}</span>
      </div>
      <div className="mt-1.5 space-y-1.5">
        {body ? <p className="text-xs text-foreground/80 whitespace-pre-wrap">{body}</p> : null}
        {evidence && evidence.length > 0 ? (
          <ul className="space-y-0.5">
            {evidence.map((ev, i) => (
              <li key={`${ev.type}-${ev.ref}-${i}`} className="text-xs">
                <GoalEvidenceItem evidence={ev} />
              </li>
            ))}
          </ul>
        ) : null}
      </div>
    </div>
  )
})
