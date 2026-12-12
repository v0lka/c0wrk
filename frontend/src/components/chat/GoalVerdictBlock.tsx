import { memo } from 'react'
import { ShieldAlert, ShieldX } from 'lucide-react'
import type { DisplayItem } from '@/types/messages'
import { cn } from '@/lib/utils'
import { GoalVerdictView } from './GoalVerdictView'

type GoalVerdictItem = Extract<DisplayItem, { kind: 'goal_verdict' }>

interface GoalVerdictBlockProps {
  item: GoalVerdictItem
}

const toneClasses = {
  not_met: { card: 'border-destructive/30 bg-destructive/5', icon: 'text-destructive' },
  blocked: { card: 'border-warning/30 bg-warning/5', icon: 'text-warning' },
} as const

export const GoalVerdictBlock = memo(function GoalVerdictBlock({ item }: GoalVerdictBlockProps) {
  const { verdict, attempt, reason, evidence } = item
  const tone = toneClasses[verdict]
  const Icon = verdict === 'blocked' ? ShieldAlert : ShieldX

  return (
    <div className={cn('min-w-0 rounded-md border px-3 py-2', tone.card)}>
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <Icon className={cn('h-3.5 w-3.5 shrink-0', tone.icon)} aria-hidden="true" />
        <span>Verifier verdict</span>
      </div>
      <GoalVerdictView verdict={verdict} attempt={attempt} reason={reason || item.message.content} evidence={evidence} />
    </div>
  )
})
