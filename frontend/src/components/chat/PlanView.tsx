import { CheckCircle2, Circle, Loader2, XCircle, Clock, CirclePause, CircleSlash2 } from 'lucide-react'
import { cn } from '@/lib/utils'
import { formatDuration } from '@/lib/formatters'
import { useScrollContext } from './ScrollContext'
import { StepTooltip } from './StepTooltip'
import type { PlanItem } from '@/types/models'

function StatusIcon({ status }: { status: PlanItem['status'] }) {
  switch (status) {
    case 'completed':
      return <CheckCircle2 className="h-3.5 w-3.5 text-success shrink-0" />
    case 'running':
      return <Loader2 className="h-3.5 w-3.5 text-info animate-spin shrink-0" />
    case 'paused':
      return <CirclePause className="h-3.5 w-3.5 text-warning shrink-0" />
    case 'interrupted':
      // Abandoned in flight (a restart/crash settled the durable unit): a
      // stopped, hollow marker in the warning tone instead of the spinner this
      // panel would otherwise show forever.
      return <CircleSlash2 className="h-3.5 w-3.5 text-warning shrink-0" />
    case 'pending':
      return <Circle className="h-3.5 w-3.5 text-muted-foreground shrink-0" />
    case 'failed':
      return <XCircle className="h-3.5 w-3.5 text-destructive shrink-0" />
  }
}

interface PlanStepItemProps {
  item: PlanItem
  onClick?: () => void
}

interface PlanViewProps {
  /** The rows to render, in display order — the wave-ordered array
   *  `PlanDagGroup` derived via `orderPlanItems` and also handed to the DAG
   *  gutter, so the node circles stay row-aligned with these steps. */
  items: PlanItem[]
}

function PlanStepItem({ item, onClick }: PlanStepItemProps) {
  const hasDescription = !!item.description && item.description !== item.title

  // Non-clickable rows (no scroll target available) render as a plain div:
  // a <button> would pick up the global `button { cursor: pointer }` base
  // rule and promise interaction it cannot deliver.
  const Wrapper = onClick ? 'button' : 'div'

  return (
    <Wrapper
      className={cn(
        'block w-full text-left px-1 -mx-1 rounded transition-colors border-0 bg-transparent',
        onClick && 'hover:bg-muted/50 cursor-pointer',
      )}
      onClick={onClick}
      {...(onClick ? { type: 'button' as const } : {})}
    >
      <div className="flex items-center gap-1 h-[24px] w-full text-left">
        <span className="w-3.5 shrink-0" />
        <StatusIcon status={item.status} />
        <StepTooltip description={item.description || item.title} enabled={hasDescription}>
          <span className="text-xs text-muted-foreground truncate min-w-0">{item.title}</span>
        </StepTooltip>
        {item.duration !== undefined && (item.status === 'completed' || item.status === 'failed') && (
          <span className="flex items-center gap-0.5 text-xs text-muted-foreground/60 ml-auto shrink-0">
            <Clock className="h-2.5 w-2.5" />
            {formatDuration(item.duration)}
          </span>
        )}
      </div>
    </Wrapper>
  )
}

export function PlanView({ items }: PlanViewProps) {
  const scrollToStep = useScrollContext().scrollToStep

  if (items.length === 0) return null

  return (
    <div className="min-w-0">
      {items.map((item) => (
        <PlanStepItem
          key={item.id}
          item={item}
          onClick={scrollToStep ? () => scrollToStep(item.id) : undefined}
        />
      ))}
    </div>
  )
}
