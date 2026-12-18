import { memo } from 'react'
import { ShieldAlert, ShieldCheck, ShieldX } from 'lucide-react'
import type { DisplayItem } from '@/types/messages'
import { cn } from '@/lib/utils'
import { itemKeyOf } from '@/lib/chatSearch'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import { GoalVerdictView } from './GoalVerdictView'

type GoalVerdictItem = Extract<DisplayItem, { kind: 'goal_verdict' }>

interface GoalVerdictBlockProps {
  item: GoalVerdictItem
}

const toneClasses = {
  // A confirmed claim: the loop terminates as met — the card is the
  // confirmation's only reader-facing surface (the "Goal met" status notice
  // is gone, ADR-159 D5), so it carries the success tone.
  met: { card: 'border-success/30 bg-success/5', icon: 'text-success' },
  not_met: { card: 'border-destructive/30 bg-destructive/5', icon: 'text-destructive' },
  blocked: { card: 'border-warning/30 bg-warning/5', icon: 'text-warning' },
} as const

export const GoalVerdictBlock = memo(function GoalVerdictBlock({ item }: GoalVerdictBlockProps) {
  const { verdict, attempt, reason, evidence } = item
  const tone = toneClasses[verdict]
  const Icon = verdict === 'blocked' ? ShieldAlert : verdict === 'met' ? ShieldCheck : ShieldX
  // A legacy row without a structured reason falls back to the row content —
  // reconstructContent prefers the metadata `text` (the full verdict
  // message), so the card still shows the finding. The corpus mirrors this
  // exact fallback (extractFields counts reason-or-content, never both), so
  // the token field id follows whichever branch the body took.
  const bodyHighlight = useMarkdownSearchHighlight(itemKeyOf(item), reason ? 'reason' : 'content')

  return (
    <div className={cn('min-w-0 rounded-md border px-3 py-2', tone.card)}>
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <Icon className={cn('h-3.5 w-3.5 shrink-0', tone.icon)} aria-hidden="true" />
        <span>Verifier verdict</span>
      </div>
      <GoalVerdictView
        verdict={verdict}
        attempt={attempt}
        reason={reason || item.message.content}
        evidence={evidence}
        reasonHighlight={bodyHighlight}
      />
    </div>
  )
})
