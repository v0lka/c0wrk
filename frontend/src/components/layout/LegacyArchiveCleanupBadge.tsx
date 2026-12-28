// The status-bar badge of the legacy archive cleanup (ADR-170): a
// persistent warning button raised by a run that ended with `failed > 0`
// (`legacyArchiveCleanupStore.attention`). From then on the startup pull
// never re-opens the consent modal on its own — the same report on every
// launch is noise — and this badge is the re-entry instead: a click opens
// the dialog in its result view (`openResult`), where the failure list, the
// retry and the "Don't show again" checkbox live. The flag is persisted, so
// the badge survives a restart; a clean run or a dismissal lowers it and
// the badge leaves with it.
//
// It lives in the STATUS BAR, not the sidebar header: the header row has no
// room for a fourth icon button at the default sidebar width (20% of the
// screen — 288px at 1440px), and a hidden attention cue is no cue at all.
// The status bar is width-independent and always visible, so the badge is
// never guarded away. It owns its leading separator: while no attention
// stands the whole block — separator included — renders nothing, so a
// hidden badge never leaves a stray separator (the ProcessMemoryStatus
// convention).
//
// An icon button with a native `title` tooltip — the status bar's
// indicator pattern, no Radix tooltip layer. The icon carries the warning
// color: the badge is an attention cue, not a tool.

import { ArchiveX } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Separator } from '@/components/ui/separator'
import { useLegacyArchiveCleanupStore } from '@/stores/legacyArchiveCleanupStore'

/** Persistent attention badge: opens the last failed run's report. Renders
 *  nothing while no attention stands. */
export function LegacyArchiveCleanupBadge() {
  const attention = useLegacyArchiveCleanupStore((s) => s.attention)
  const openResult = useLegacyArchiveCleanupStore((s) => s.openResult)

  if (!attention) return null

  return (
    <>
      <Separator orientation="vertical" className="mx-1 h-4" />
      <Button
        variant="ghost"
        size="icon-sm"
        onClick={openResult}
        aria-label="Legacy archive cleanup needs attention"
        title="Legacy archive cleanup: some sessions could not be cleaned — open the report"
        data-testid="legacy-archive-cleanup-badge"
      >
        <ArchiveX className="size-4 text-warning" />
      </Button>
    </>
  )
}
