// Pure matching core for the settings search. The unit index, the query, and
// the runtime gating flags are plain data here — no React or store imports —
// so the matching semantics stay testable and consumable from any layer.

/** Runtime gating facts a unit's `gates` requirements are checked against. */
export interface SettingsSearchFlags {
  /** Config `experimental.enabled`: experimental-only settings surfaces render only while it is on. */
  experimentalEnabled: boolean
  /** True while running in the browser web transport, where desktop-window-only controls are unreachable. */
  webTransport: boolean
  /** Config `security.autonomy_mode === "silent"`: the Silent-mode policies card renders only in silent mode. */
  autonomyModeSilent: boolean
  /** Config `vector_index.enabled` (resolved default on): the indexing-policy rows and the Vector Index block render only while indexing is on. */
  indexingEnabled: boolean
  /** Effective webview GPU settings availability (the backend RPC's `available`: a Linux or Windows host carries the regulator, macOS none) — the Webview GPU acceleration block renders only while it holds. */
  webviewGpuAvailable: boolean
  /** Config `model_profiles.enabled` (resolved default off): the Active profile picker renders only while the Model Profiles master switch is on. */
  modelProfilesEnabled: boolean
}

/** One searchable settings surface: a titled block on one settings tab. */
export interface SettingsSearchUnit {
  /** Stable identifier; `searchUnits` results carry these. */
  id: string
  /** Tab id (not label) the block lives on. */
  tab: string
  /** Human-readable block heading — a match field. */
  title: string
  /** Human-readable summary of what the block configures — a match field. */
  description: string
  /** Required flag values: the unit is searchable only while every given
   *  flag equals its required value. Absent keys impose no requirement. */
  gates?: Partial<SettingsSearchFlags>
}

/** A unit is available when every gate requirement equals the flag's value. */
function gatesPass(
  gates: Partial<SettingsSearchFlags> | undefined,
  flags: SettingsSearchFlags,
): boolean {
  if (!gates) return true
  for (const key of Object.keys(gates) as (keyof SettingsSearchFlags)[]) {
    if (flags[key] !== gates[key]) return false
  }
  return true
}

/**
 * Ids of the units the query reaches. Case-insensitive substring match over
 * title and description; the query is trimmed, and a query that is empty
 * after trimming reaches every available unit. A unit whose `gates` disagree
 * with the flags is unavailable and can never match, whatever the query.
 */
export function searchUnits(
  query: string,
  units: readonly SettingsSearchUnit[],
  flags: SettingsSearchFlags,
): Set<string> {
  const matched = new Set<string>()
  const needle = query.trim().toLowerCase()
  for (const unit of units) {
    if (!gatesPass(unit.gates, flags)) continue
    if (
      needle === '' ||
      unit.title.toLowerCase().includes(needle) ||
      unit.description.toLowerCase().includes(needle)
    ) {
      matched.add(unit.id)
    }
  }
  return matched
}

/**
 * Tabs holding at least one matched unit, deduplicated in the units'
 * declaration order — the index arranges units tab-by-tab, so first
 * appearance is the tab order. `matchedIds` is the set returned by
 * `searchUnits`, where gate filtering already happened.
 */
export function matchedTabs(
  units: readonly SettingsSearchUnit[],
  matchedIds: ReadonlySet<string>,
): string[] {
  const tabs = new Set<string>()
  for (const unit of units) {
    if (matchedIds.has(unit.id)) tabs.add(unit.tab)
  }
  return [...tabs]
}
