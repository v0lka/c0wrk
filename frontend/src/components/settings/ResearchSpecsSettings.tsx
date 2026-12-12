import { useCallback, useEffect, useState } from 'react'
import { PanelsTopLeft } from 'lucide-react'
import { getConfig } from '@/api/config'
import { setResearchEnabled, setSpecsEnabled } from '@/api/sidebarPacks'
import { useSidebarPacksStore } from '@/stores/sidebarPacksStore'
import { logger } from '@/lib/logger'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_SIDEBAR_RESEARCH_SPECS_UNIT } from './search/settingsSearchUnits'

/**
 * General-tab control for the sidebar surface gates (config
 * `research.enabled` / `specs.enabled`), mirroring PromptSuggestionsSettings
 * above it. Each gate decides whether its sidebar tab (Research / Specs in
 * the workspace panel) renders at all. The Research gate ALSO owns its
 * globally-seeded skill/agent pack: disabling hides the tab and unseeds the
 * pack copies, enabling reseeds them. The Specs gate is pure VISIBILITY —
 * c0wrk ships no spec pack (ADR-126), so it never touches disk. Both RPCs
 * apply in the same call — no restart.
 *
 * The values live in backend config (nil default = on), so the section reads
 * the effective gates through GetConfig on mount and writes through
 * SetResearchEnabled / SetSpecsEnabled — which persist AND apply in the same
 * call. Writes are optimistic with a rollback: a rejected write leaves the
 * previous value authoritative everywhere, so the control snaps back to it.
 * A successful save also updates the sidebarPacksStore directly so the
 * workspace tabs flip in the same beat as the persisted config.
 */

type GateKey = 'research' | 'specs'

export function ResearchSpecsSettings() {
  // null until the config answers — the toggles stay disabled rather than
  // showing a guessed state.
  const [gates, setGates] = useState<Record<GateKey, boolean | null>>({
    research: null,
    specs: null,
  })
  const [saving, setSaving] = useState<GateKey | null>(null)

  useEffect(() => {
    let cancelled = false
    void getConfig()
      .then((cfg) => {
        if (!cancelled) {
          setGates({
            research: cfg.research?.enabled ?? true,
            specs: cfg.specs?.enabled ?? true,
          })
        }
      })
      .catch((err) => logger.warn('[sidebar-packs] gate read failed', err))
    return () => {
      cancelled = true
    }
  }, [])

  const handleChange = useCallback(async (key: GateKey, next: boolean) => {
    const current = gates[key]
    if (current === null) return
    const previous = current
    setGates((g) => ({ ...g, [key]: next })) // optimistic: must feel immediate
    setSaving(key)
    try {
      if (key === 'research') {
        await setResearchEnabled(next)
      } else {
        await setSpecsEnabled(next)
      }
      // The workspace tabs follow the store directly — the persisted config
      // is already the authority the store hydrates from, so this stays in
      // sync with (and ahead of) the config:updated re-hydration.
      if (key === 'research') {
        useSidebarPacksStore.getState().setResearch(next)
      } else {
        useSidebarPacksStore.getState().setSpecs(next)
      }
    } catch (err) {
      logger.error(`Failed to toggle ${key}:`, err)
      setGates((g) => ({ ...g, [key]: previous })) // the backend holds the previous value
    } finally {
      setSaving(null)
    }
  }, [gates])

  return (
    <div className="flex flex-col gap-2" data-testid="research-specs-settings">
      <div className="flex items-center gap-2">
        <PanelsTopLeft className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_SIDEBAR_RESEARCH_SPECS_UNIT.title} />
        </span>
      </div>
      {/* The two Toggle descriptions stay split literals — the corpus unit's
          description is their documented join, so passing it here would
          double-render the prose; the Toggle highlights each half by itself. */}
      <Toggle
        checked={gates.research ?? false}
        onChange={(next) => void handleChange('research', next)}
        disabled={gates.research === null || saving !== null}
        label="Research"
        description="Show the Research sidebar tab and keep its seeded skills and agents"
        hint="Controls the Research tab and its globally seeded pack (the research-* methodology skills, study-paper, the research agent) in ~/.c0wrk/.agents. Disabling hides the tab and removes the seeded copies — locally edited or user-authored copies are always preserved — and re-enabling reseeds the pack. The change applies immediately, without a restart."
      />
      <Toggle
        checked={gates.specs ?? false}
        onChange={(next) => void handleChange('specs', next)}
        disabled={gates.specs === null || saving !== null}
        label="Specs"
        description="Show the Specs sidebar tab"
        hint="Pure visibility: c0wrk ships no Specs skill pack, so this toggle only shows or hides the tab — nothing is written to or removed from disk; the SDD framework installed in the workspace decides what the surface contains. Copies a previous version seeded (the spec-* skills, the specs agent) stay where they are and can be deleted by hand; they no longer count as framework recognition, which needs the framework's own skills (vibespec-* for VibeSpec). The change applies immediately."
      />
    </div>
  )
}
