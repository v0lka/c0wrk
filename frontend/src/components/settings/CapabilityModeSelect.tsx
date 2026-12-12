import { Combobox } from '@/components/ui/combobox'
import { CAPABILITY_MODE_OPTIONS, capabilityModeExplanation, type CapabilityContext } from '@/lib/capabilityModes'
import type { MCPServerMode } from '@/types/models'
import { SettingHint } from './SettingHint'

/**
 * The full per-mode explanation that trails the one-line mode help — the
 * "?" affordance under each explanation line. The visible line
 * (capabilityModeExplanation) is the digest; this text carries the complete
 * activation semantics verified against the `capabilities` section of
 * config.example.yaml: the default-posture reading of an omitted entry, the
 * mention grammar that releases a `manual` capability, and the both-slots
 * rule that makes a `disabled`-in-both MCP server never dialed.
 */
const CAPABILITY_MODE_HINTS: Record<CapabilityContext, Record<MCPServerMode, string>> = {
  chat: {
    auto: 'The capability keeps its built-in posture for chat sessions (no project): it loads or connects as usual and its tools are advertised to every agent and subagent with no mention needed. This is also the behavior of an omitted entry.',
    manual: 'Its tools stay hidden from chat sessions until you /-mention the capability in your message — plain /name, or the collision-qualified spelling (e.g. /mcp: name) when the same name exists in several catalogs. The mention enables it for the whole task; a mention never overrides the mode.',
    disabled: 'Its tools are never advertised in chat sessions and a mention there is discarded; the other context is unaffected. A capability disabled in both contexts is never activated at all — an MCP server in that state is not even dialed.',
  },
  code: {
    auto: 'The capability keeps its built-in posture for code sessions (a real project): it loads or connects as usual and its tools are advertised to every agent and subagent with no mention needed. This is also the behavior of an omitted entry.',
    manual: 'Its tools stay hidden from code sessions until you /-mention the capability in your message — plain /name, or the collision-qualified spelling (e.g. /mcp: name) when the same name exists in several catalogs. The mention enables it for the whole task; a mention never overrides the mode.',
    disabled: 'Its tools are never advertised in code sessions and a mention there is discarded; the other context is unaffected. A capability disabled in both contexts is never activated at all — an MCP server in that state is not even dialed.',
  },
}

/**
 * One capability context's activation selector: a labeled combobox. Shared by
 * the MCP server cards and the read-only Subagents/Skills cards — the only
 * visual difference is the accessible name, so every selector in the
 * Capabilities tab reads and behaves identically. The per-context explanation
 * lines (and their trailing "?" hints) render separately, under the card's
 * selector row, via CapabilityModeExplanations.
 */
export function CapabilityModeSelect({ name, context, mode, disabled, onChange }: {
  /** Capability name (server / profile / skill) — labeled into the aria name. */
  name: string
  context: CapabilityContext
  mode: MCPServerMode
  disabled: boolean
  onChange: (mode: MCPServerMode) => void
}) {
  const label = context === 'chat' ? 'Chat' : 'Code'
  return (
    <div className="flex items-center gap-2">
      {/* Uppercase rendering of the context label — uniform across every
          capability card in the tab (MCP servers included). */}
      <span className="text-xs text-muted-foreground w-10 text-right uppercase">{label}</span>
      <Combobox
        ariaLabel={`${name} ${context} mode`}
        value={mode}
        options={CAPABILITY_MODE_OPTIONS}
        disabled={disabled}
        onChange={(value) => onChange(value as MCPServerMode)}
        fitToOptions
        contentClassName="min-w-36"
        className="h-8 px-2 text-xs"
      />
    </div>
  )
}

/** The per-context explanation pair rendered under a card's selector row. */
export function CapabilityModeExplanations({ chatMode, codeMode }: {
  chatMode: MCPServerMode
  codeMode: MCPServerMode
}) {
  return (
    <div className="flex flex-col gap-1">
      <span className="text-xs text-muted-foreground">
        {capabilityModeExplanation('chat', chatMode)}
        <SettingHint text={CAPABILITY_MODE_HINTS.chat[chatMode]} />
      </span>
      <span className="text-xs text-muted-foreground">
        {capabilityModeExplanation('code', codeMode)}
        <SettingHint text={CAPABILITY_MODE_HINTS.code[codeMode]} />
      </span>
    </div>
  )
}
