import { createContext, useCallback, useContext, useMemo, type ReactNode } from 'react'

import {
  searchUnits,
  type SettingsSearchFlags,
  type SettingsSearchUnit,
} from '@/lib/settingsSearch'

/** Search state for settings components, read via `useSettingsSearch`. */
export interface SettingsSearchValue {
  /** Raw search-box text; every consumer treats it as trimmed. */
  query: string
  /** Ids the query reaches — the `searchUnits` output. Empty outside a
   *  provider; per-unit decisions go through `matchesUnit`. */
  matchedIds: ReadonlySet<string>
  /** Whether unit `id` is reachable by the query. Outside a provider it is
   *  always true: "no query" filters nothing out. */
  matchesUnit: (id: string) => boolean
  /** True only while the trimmed query is non-empty — search mode is on. */
  isSearching: boolean
}

// Hoisted no-query default: literals built per render would change identity
// and re-run consumer effects listing the hook's result in their deps, and
// this default is what components outside the provider (portal and preview
// hosts) resolve to.
const MATCHES_EVERY_UNIT = (): boolean => true
const NO_SEARCH: SettingsSearchValue = {
  query: '',
  matchedIds: new Set<string>(),
  matchesUnit: MATCHES_EVERY_UNIT,
  isSearching: false,
}

const SettingsSearchContext = createContext<SettingsSearchValue>(NO_SEARCH)

interface SettingsSearchProviderProps {
  /** Live search-box text. */
  query: string
  /** The settings unit index: search fields plus gate requirements. */
  units: readonly SettingsSearchUnit[]
  /** Runtime gating facts the units' `gates` are checked against. */
  flags: SettingsSearchFlags
  children: ReactNode
}

/**
 * React wiring over the pure matching core: computes the matched ids with
 * `searchUnits` once per (query, units, flags) change and exposes them, the
 * per-unit predicate, and the is-searching flag to everything the settings
 * modal renders below it.
 */
export function SettingsSearchProvider({
  query,
  units,
  flags,
  children,
}: SettingsSearchProviderProps) {
  const matchedIds = useMemo(
    () => searchUnits(query, units, flags),
    [query, units, flags],
  )
  const matchesUnit = useCallback((id: string) => matchedIds.has(id), [matchedIds])
  const value = useMemo<SettingsSearchValue>(
    () => ({ query, matchedIds, matchesUnit, isSearching: query.trim() !== '' }),
    [query, matchedIds, matchesUnit],
  )
  return <SettingsSearchContext value={value}>{children}</SettingsSearchContext>
}

// eslint-disable-next-line react-refresh/only-export-components
export function useSettingsSearch(): SettingsSearchValue {
  return useContext(SettingsSearchContext)
}
