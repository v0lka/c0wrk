import type { ModelProfilesContext } from '@/types/models'
import { Toggle } from './ModelProfilesControls'
import { NumberField } from './NumberField'
import { VariantSection } from './ModelProfilesSections'
import { SettingHint } from './SettingHint'

/**
 * Context-management variant: aggressive compaction, tool-output pruning and
 * output reserve tuning for small context windows. Validation (backend):
 * keep_last >= 2, block_size >= 2, 1 <= trigger_percent < 100,
 * tool_output_keep_last_n >= 1, output_token_reserve >= 1 when enabled.
 */
export function ContextSection({ slice, patch, open, onOpenChange, disabled }: {
  slice: ModelProfilesContext
  patch: (p: Partial<ModelProfilesContext>) => void
  open: boolean
  onOpenChange: (open: boolean) => void
  /** Read-only render (predefined profile view): controls are disabled. */
  disabled?: boolean
}) {
  const compaction = slice.compaction
  return (
    <VariantSection title="Context Management" open={open} onOpenChange={onOpenChange}>
      <Toggle
        checked={slice.enabled}
        onChange={(enabled) => patch({ enabled })}
        disabled={disabled}
        label="Aggressive context management"
        description="Tighten compaction, prune tool outputs and reserve headroom for the final answer"
      />
      {slice.enabled && (
        <>
          <p className="text-xs text-muted-foreground">Compaction</p>
          <div className="grid grid-cols-2 gap-3">
            <NumberField
              label="Keep last"
              value={compaction.keep_last}
              onChange={(keep_last) => patch({ compaction: { ...compaction, keep_last } })}
              min={2}
              integer
              disabled={disabled}
            />
            <NumberField
              label="Block size"
              value={compaction.block_size}
              onChange={(block_size) => patch({ compaction: { ...compaction, block_size } })}
              min={2}
              integer
              disabled={disabled}
            />
            <NumberField
              label="Trigger percent"
              value={compaction.trigger_percent}
              onChange={(trigger_percent) => patch({ compaction: { ...compaction, trigger_percent } })}
              min={1}
              max={99}
              integer
              disabled={disabled}
            />
            <NumberField
              label="Tool output keep N"
              value={slice.tool_output_keep_last_n}
              onChange={(tool_output_keep_last_n) => patch({ tool_output_keep_last_n })}
              min={1}
              integer
              disabled={disabled}
            />
            <NumberField
              label="Output token reserve"
              value={slice.output_token_reserve}
              onChange={(output_token_reserve) => patch({ output_token_reserve })}
              min={1}
              integer
              disabled={disabled}
            />
          </div>
          <p className="text-xs text-muted-foreground">
            Smaller keep/block values and a lower trigger percent compact sooner
            <SettingHint
              text={
                'Each knob overrides the executor default independently, and only while the Model ' +
                'Profiles master switch and this variant\u2019s toggle are both on (otherwise the ' +
                'executor defaults apply unchanged). Backend validation when enabled: keep_last ≥ 2, ' +
                'block_size ≥ 2, 1 ≤ trigger_percent < 100, tool_output_keep_last_n ≥ 1, ' +
                'output_token_reserve ≥ 1.'
              }
            />
          </p>
        </>
      )}
    </VariantSection>
  )
}
