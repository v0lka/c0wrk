import { useCallback, useState } from 'react'
import { FlaskConical } from 'lucide-react'
import { updateExperimentalFeatures } from '@/api/config'
import { useExperimentalFeatures } from '@/hooks/useExperimentalFeatures'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { logger } from '@/lib/logger'
import { Toggle } from './ModelProfilesControls'
import { HighlightedText } from './search/HighlightedText'
import { GENERAL_EXPERIMENTAL_UNIT } from './search/settingsSearchUnits'

/**
 * General-tab control for the experimental-features switch. The switch gates
 * the E2S explicit-state execution mode (while disabled the per-message E2S
 * control is hidden and disarmed), the browser web-access sidecar (a compound
 * gate: it mounts only while `web_access.enabled` is also on), the General
 * tab's Session Statistics, Web Access and Answer Presentation blocks, and
 * the session-archive export/import actions (the project selector's Import
 * entry, the session list and selector's Export/Import — ADR-143). The
 * backend enforces the same switch — E2S availability, the per-purpose
 * service-model pins and answer presentation all resolve behind it — so
 * this is not a frontend-only gate. Model Profiles is a first-class
 * settings tab and is not affected by this switch. RESEARCH mode is always
 * available and is unaffected by this toggle. See ADR-163 (the local-model
 * coupling left with that subsystem) and specs/domains/web-access.md.
 */
export function ExperimentalSettings() {
  const enabled = useExperimentalFeatures()
  const loaded = useExperimentalStore((s) => s.loaded)
  const [saving, setSaving] = useState(false)

  const handleChange = useCallback(async (next: boolean) => {
    setSaving(true)
    try {
      await updateExperimentalFeatures(next)
      useExperimentalStore.getState().setEnabled(next)
      // Disabling the master switch also disarms the persisted per-message E2S
      // toggle: while the gate is off the E2S control is hidden, leaving no way
      // to disarm it — so re-enabling must not silently re-arm E2S.
      if (!next) {
        useInputModeStore.getState().setE2sEnabled(false)
      }
    } catch (err) {
      logger.error('Failed to toggle experimental features:', err)
    } finally {
      setSaving(false)
    }
  }, [])

  return (
    <div className="flex flex-col gap-2">
      <div className="flex items-center gap-2">
        <FlaskConical className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={GENERAL_EXPERIMENTAL_UNIT.title} />
        </span>
      </div>
      <Toggle
        checked={enabled}
        onChange={handleChange}
        disabled={!loaded || saving}
        label={enabled ? 'Enabled' : 'Disabled'}
        description={GENERAL_EXPERIMENTAL_UNIT.description}
        hint="All-or-nothing gate for the features under active development: the E2S execution mode, the web-access sidecar (it mounts only while web_access.enabled is also on), session-archive import and export, and the Session Statistics, Web Access and Answer Presentation settings blocks. Disabling hides those surfaces, treats them as off, and makes the backend ignore the per-purpose service-model pins and skip answer presentation — and re-enabling does not re-arm E2S. Default off; RESEARCH and Model Profiles are unaffected."
      />
    </div>
  )
}
