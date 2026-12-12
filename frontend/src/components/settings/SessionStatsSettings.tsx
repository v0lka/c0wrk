import { BarChart3, FlaskConical } from 'lucide-react'
import { useUIStore } from '@/stores/uiStore'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_SESSION_STATS_UNIT } from './search/settingsSearchUnits'

/**
 * General-tab control for the per-run session statistics row under the chat
 * (finish state, steps, output tokens, loop-detector counters). Display-only:
 * the counters are always collected and persisted; the toggle only shows or
 * hides the summary row. Off by default.
 */
export function SessionStatsSettings() {
  const enabled = useUIStore((s) => s.showSessionStats)
  const setEnabled = useUIStore((s) => s.setShowSessionStats)

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2">
        <BarChart3 className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_SESSION_STATS_UNIT.title} />
        </span>
        {/* Experimental-surface marker: the block is gated on the General
            tab's master experimental switch. Superscript-styled — small,
            raised, theme green — so it reads as an annotation on the title,
            not a block icon; the master switch's own flask in
            ExperimentalSettings keeps the leading-icon slot. */}
        <FlaskConical className="h-3 w-3 -ml-1.5 self-start text-success" />
      </div>
      <Toggle
        checked={enabled}
        onChange={setEnabled}
        label={enabled ? 'Visible' : 'Hidden'}
        description={GENERAL_SESSION_STATS_UNIT.description}
        hint="Controls the per-run summary row under the chat: finish state, steps, output tokens, and loop-detector counters. Display-only — the counters are always collected and persisted; the toggle just shows or hides the row. Off by default."
      />
    </div>
  )
}
