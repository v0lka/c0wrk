import { useCallback, useEffect, useRef, useState } from 'react'
import { AlertCircle, Bot, RefreshCw, Sparkles } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { listAgents, refreshAgents } from '@/api/agents'
import { listSkills, refreshSkills } from '@/api/skills'
import { getCapabilityModes, updateCapabilityModes } from '@/api/capabilities'
import { logger } from '@/lib/logger'
import { CapabilityCard } from './CapabilityCard'
import { MCPSettings } from './MCPSettings'
import { HighlightedText } from './search/HighlightedText'
import { CAPABILITIES_MCP_PATH_UNIT } from './search/settingsSearchUnits'
import { useSettingsSearch } from './search/SettingsSearchContext'
import type { AgentDescriptor, CapabilitiesInfo, CapabilityModes, CapabilitySection, MCPServerMode, SkillDescriptor } from '@/types/models'

// The MCP Servers section is one surface carrying two corpus units: the
// server management block and the Executable PATH block rendered under its
// heading. Either match keeps the section mounted — a query that reaches
// only the PATH unit ("executable", "npx") must not hide the very block it
// found; inside the section, MCPSettings gates the PATH block on its own unit.
const MCP_SECTION_UNIT_IDS = ['capabilities:mcp-servers', CAPABILITIES_MCP_PATH_UNIT.id] as const

/**
 * Settings → Capabilities: the per-context activation modes of everything
 * the agent can reach, in three subsections — Subagents, MCP Servers,
 * Skills. MCP Servers keeps its full management surface (add/edit/delete +
 * live status); profiles and skills are view-only catalogs whose mode
 * selectors persist through the capabilities RPC. Each catalog section
 * carries an MCP-style reload button whose RPC forces the backend to
 * re-discover the directories. Hidden agent profiles never appear here
 * because ListAgents already excludes them.
 */
export function CapabilitiesSettings() {
  const [agents, setAgents] = useState<AgentDescriptor[]>([])
  // Settings search: each catalog section gates on its corpus unit; the
  // section header survives together with its matched entries. Outside the
  // modal's search provider the predicate is a constant true, so a bare
  // render keeps all three sections.
  const { matchesUnit } = useSettingsSearch()
  const [skills, setSkills] = useState<SkillDescriptor[]>([])
  // Null until the first load resolves: selectors stay disabled without it,
  // because updateCapabilityModes REPLACES a whole section — writing from a
  // half-known map would silently reset every other entry's modes.
  const [caps, setCaps] = useState<CapabilitiesInfo | null>(null)
  const [isLoading, setIsLoading] = useState(true)
  const [isSaving, setIsSaving] = useState(false)
  // Per-section manual re-discovery state: each refresh button only blocks
  // its own section's button.
  const [isRefreshing, setIsRefreshing] = useState({ agents: false, skills: false })
  const savingRef = useRef(false)
  const [error, setError] = useState<string | null>(null)

  const loadData = useCallback(async () => {
    setIsLoading(true)
    setError(null)
    // The catalogs and the capabilities section load independently: a
    // capabilities failure must NOT blank the lists — it only leaves the
    // mode selectors disabled (caps stays null), because writing modes from
    // a half-known map would reset every other entry's modes.
    let loadError: string | null = null
    try {
      const [ag, sk] = await Promise.all([listAgents(), listSkills()])
      setAgents(ag)
      setSkills(sk)
    } catch (err) {
      logger.error('Failed to load capability catalogs:', err)
      loadError = err instanceof Error ? err.message : String(err)
    }
    try {
      setCaps(await getCapabilityModes())
    } catch (err) {
      logger.error('Failed to load capability modes:', err)
      // Drop any previously loaded map: a failed load must never leave a
      // stale section behind for the selectors to write back.
      setCaps(null)
      loadError = loadError ?? (err instanceof Error ? err.message : String(err))
    }
    if (loadError) setError(loadError)
    setIsLoading(false)
  }, [])

  useEffect(() => { loadData() }, [loadData])

  // Persist one context's mode for one catalog entry. The payload must carry
  // the FULL section (the backend replaces it wholesale): the loaded modes
  // map is written back entry-for-entry with only this one change —
  // including names that are no longer in the catalog. Server-side
  // unknown-name cleanup is MCP-only (names outside mcp.servers are
  // trimmed); a stale skills/agents entry is kept as-is — inert (it matches
  // nothing) until the name returns and the stored preference revives.
  const handleModeChange = async (section: Exclude<CapabilitySection, 'mcp'>, name: string, context: 'chat' | 'code', mode: MCPServerMode) => {
    if (!caps || savingRef.current) return
    const sectionCaps = caps[section]
    const current = sectionCaps[name] ?? { chat_mode: 'auto', code_mode: 'auto' }
    const field: keyof CapabilityModes = context === 'chat' ? 'chat_mode' : 'code_mode'
    if (current[field] === mode) return
    const next: Record<string, CapabilityModes> = {
      ...sectionCaps,
      [name]: { ...current, [field]: mode },
    }
    savingRef.current = true
    setIsSaving(true)
    setError(null)
    try {
      await updateCapabilityModes(section, next)
      setCaps({ ...caps, [section]: next })
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      savingRef.current = false
      setIsSaving(false)
    }
  }

  // Manual re-discovery for one catalog: the refresh RPC invalidates the
  // backend's catalog cache and re-scans the skill/agent directories (the
  // watchers keep the lists fresh otherwise, but directories created after
  // startup are never watched). Only the rendered list is swapped — the
  // capabilities modes map is untouched, so a stale entry for a name the
  // re-discovery dropped survives the next mode write: server-side
  // unknown-name trimming is MCP-only, and a stale skills/agents entry is
  // inert (it matches nothing; the stored preference revives if the name
  // returns).
  const handleRefresh = async (section: 'agents' | 'skills') => {
    if (isRefreshing[section]) return
    setIsRefreshing((prev) => ({ ...prev, [section]: true }))
    setError(null)
    try {
      const fresh = section === 'agents' ? await refreshAgents() : await refreshSkills()
      if (section === 'agents') setAgents(fresh)
      else setSkills(fresh)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setIsRefreshing((prev) => ({ ...prev, [section]: false }))
    }
  }

  if (isLoading) return <div className="flex items-center justify-center py-8"><span className="text-sm text-muted-foreground">Loading capabilities...</span></div>

  const sectionDisabled = isSaving || !caps

  return (
    <div className="flex flex-col gap-6">
      {error && <div className="flex items-start gap-2 p-3 rounded-md bg-destructive/10 border border-destructive/20 text-sm"><AlertCircle className="h-4 w-4 text-destructive flex-shrink-0 mt-0.5" /><p>{error}</p></div>}

      {matchesUnit('capabilities:subagents') && (
        <CapabilitySection
          icon={<Bot className="h-4 w-4 text-muted-foreground" />}
          title="Subagents"
          refreshTitle="Reload subagents"
          emptyText="No subagent profiles found."
          entries={agents.map((a) => ({ name: a.name, description: a.description }))}
          section="agents"
          modes={caps?.agents ?? {}}
          disabled={sectionDisabled}
          isRefreshing={isRefreshing.agents}
          onRefresh={() => { void handleRefresh('agents') }}
          onModeChange={(name, context, mode) => { void handleModeChange('agents', name, context, mode) }}
        />
      )}

      {MCP_SECTION_UNIT_IDS.some(matchesUnit) && <MCPSettings />}

      {matchesUnit('capabilities:skills') && (
        <CapabilitySection
          icon={<Sparkles className="h-4 w-4 text-muted-foreground" />}
          title="Skills"
          refreshTitle="Reload skills"
          emptyText="No skills found."
          entries={skills.map((s) => ({ name: s.name, description: s.description }))}
          section="skills"
          modes={caps?.skills ?? {}}
          disabled={sectionDisabled}
          isRefreshing={isRefreshing.skills}
          onRefresh={() => { void handleRefresh('skills') }}
          onModeChange={(name, context, mode) => { void handleModeChange('skills', name, context, mode) }}
        />
      )}
    </div>
  )
}

function CapabilitySection({ icon, title, refreshTitle, emptyText, entries, section, modes, disabled, isRefreshing, onRefresh, onModeChange }: {
  icon: React.ReactNode
  title: string
  refreshTitle: string
  emptyText: string
  entries: Array<{ name: string; description: string }>
  section: Exclude<CapabilitySection, 'mcp'>
  modes: Record<string, CapabilityModes>
  disabled: boolean
  isRefreshing: boolean
  onRefresh: () => void
  onModeChange: (name: string, context: 'chat' | 'code', mode: MCPServerMode) => void
}) {
  return (
    <div className="flex flex-col gap-2">
      {/* Section header mirrors the MCP section's: title left, the reload
          button right — the manual re-discovery trigger for this catalog. */}
      <div className="flex items-center justify-between">
        <div className="flex items-center gap-2">{icon}<span className="text-sm font-medium"><HighlightedText text={title} /></span></div>
        <Button variant="outline" size="sm" title={refreshTitle} onClick={onRefresh} disabled={isRefreshing}><RefreshCw className="h-3 w-3" /></Button>
      </div>
      {entries.length === 0
        ? <div className="text-sm text-muted-foreground py-4 text-center">{emptyText}</div>
        : <div className="space-y-2">{entries.map((e) => (
            <CapabilityCard
              key={`${section}:${e.name}`}
              name={e.name}
              description={e.description}
              modes={modes[e.name] ?? { chat_mode: 'auto', code_mode: 'auto' }}
              disabled={disabled}
              onChange={(context, mode) => onModeChange(e.name, context, mode)}
            />
          ))}</div>}
    </div>
  )
}
