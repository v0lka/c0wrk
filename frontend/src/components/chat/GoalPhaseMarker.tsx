// One goal-loop phase-entry marker (ADR-159 D6): a compact one-line timeline
// row pinned OUTSIDE the collapsible turn-work blocks (splitTurnWork treats
// goal_phase / goal_verdict like step blocks), so the goal's timeline —
// derivation → turn → claim → verification → verdict, plus the pause/resume
// entries — reads the same collapsed or expanded, live or reloaded. The
// rendered text is goalPhaseLabel's output and nothing else: the same
// function feeds the chat-search corpus (extractFields) and the bookmark
// title, so a counted match always has a mark surface here.
import { Target, Play, RotateCw, Flag, ShieldCheck, CirclePause } from 'lucide-react'
import { memo } from 'react'
import type { DisplayItem } from '@/types/messages'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { itemKeyOf } from '@/lib/chatSearch'
import { goalPhaseLabel } from '@/lib/goalTransition'
import { SearchMarkText } from './SearchMarkText'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'

type GoalPhaseItem = Extract<DisplayItem, { kind: 'goal_phase' }>

interface GoalPhaseMarkerProps {
  item: GoalPhaseItem
}

interface PhaseVisual {
  Icon: typeof Target
  iconClass: string
}

/** Icon + tone per phase. Keyed by the phase STRING (not the union) so a
 *  phase this build predates still renders through the fallback instead of
 *  throwing — the guard accepts unknown phase names on purpose. */
function visualFor(phase: string): PhaseVisual {
  switch (phase) {
    case 'derivation_started':
      return { Icon: Target, iconClass: 'text-info' }
    case 'turn_started':
      return { Icon: Play, iconClass: 'text-muted-foreground' }
    case 'turn_continued':
      return { Icon: RotateCw, iconClass: 'text-info' }
    case 'claim_submitted':
      return { Icon: Flag, iconClass: 'text-info' }
    case 'verification_started':
      return { Icon: ShieldCheck, iconClass: 'text-warning' }
    case 'goal_paused':
      return { Icon: CirclePause, iconClass: 'text-warning' }
    case 'goal_resumed':
      return { Icon: Play, iconClass: 'text-success' }
    default:
      return { Icon: Target, iconClass: 'text-muted-foreground' }
  }
}

export const GoalPhaseMarker = memo(function GoalPhaseMarker({ item }: GoalPhaseMarkerProps) {
  const { Icon, iconClass } = visualFor(item.phase)
  const label = goalPhaseLabel(item)
  const labelHighlight = useMarkdownSearchHighlight(itemKeyOf(item), 'label')

  return (
    <div className="flex items-center gap-1.5 text-muted-foreground" data-goal-phase={item.phase}>
      <Icon className={`h-3.5 w-3.5 shrink-0 ${iconClass}`} aria-hidden="true" />
      <span className="text-xs min-w-0">
        <SearchMarkText text={label} token={labelHighlight} />
      </span>
    </div>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))
