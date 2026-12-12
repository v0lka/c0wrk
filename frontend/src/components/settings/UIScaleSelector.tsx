import { useCallback } from 'react'
import { ZoomIn } from 'lucide-react'
import { EditableCombobox } from '@/components/ui/EditableCombobox'
import { useUiScaleStore, UI_SCALE_MIN, UI_SCALE_MAX } from '@/stores/uiScaleStore'
import { HighlightedText } from './search/HighlightedText'
import { APPEARANCE_UI_SCALE_UNIT } from './search/settingsSearchUnits'

/** Preset scale choices offered in the dropdown, in percent. */
const UI_SCALE_PRESETS = [70, 80, 90, 100, 110, 125, 150, 175, 200] as const

/**
 * Appearance-tab "UI Scale" block: label + EditableCombobox over the persisted
 * uiScaleStore. Presets cover the common zoom steps; manual input is clamped
 * to [UI_SCALE_MIN, UI_SCALE_MAX] by the combobox and normalized again by the
 * store. onChange maps straight to setScale, which applies the CSS zoom to
 * <html> immediately — there is no apply/save step.
 */
export function UIScaleSelector() {
  const scale = useUiScaleStore((s) => s.scale)
  const setScale = useUiScaleStore((s) => s.setScale)

  const handleScaleChange = useCallback(
    (next: number) => {
      setScale(next)
    },
    [setScale],
  )

  return (
    <div className="flex flex-col gap-3">
      <div className="flex items-center gap-2">
        <ZoomIn className="h-4 w-4 text-muted-foreground" />
        <span className="text-sm font-medium">
          <HighlightedText text={APPEARANCE_UI_SCALE_UNIT.title} />
        </span>
      </div>
      {/*
        The field wrapper carries no sizing of its own, so the block stacks
        naturally (label row, then field) and grows only as tall as its
        content — no extra slack is created between the label and the field.
      */}
      <div>
        <EditableCombobox
          value={scale}
          presets={UI_SCALE_PRESETS}
          min={UI_SCALE_MIN}
          max={UI_SCALE_MAX}
          unit="%"
          onChange={handleScaleChange}
          ariaLabel="UI scale"
        />
      </div>
    </div>
  )
}
