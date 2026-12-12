import { useEffect, useLayoutEffect, useRef, useCallback } from 'react'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import { useProjectStore } from '@/stores/projectStore'
import { searchVectorStore } from '@/api/vector'
import { parsePlusTokens } from '@/lib/plusTokens'
import { vectorSearchUsable } from '@/lib/vectorStatusGate'
import type { SearchMode } from '@/types/models'

export interface UseVectorSearchResult {
  isSearchMode: boolean
  statusMetaText: string | null
  handleSearch: () => void
  handleClear: () => void
  handleKeyDown: (e: React.KeyboardEvent) => void
}

/**
 * useVectorSearch wires VectorStorePanel's data flow: project-change reset,
 * accepted status updates, and the search/clear/keypress handlers.
 * The component reads input/result state directly from useVectorIndexStore
 * and forwards them to the filter/results child components. (W-30 split)
 */
export function useVectorSearch(): UseVectorSearchResult {
  const status = useVectorIndexStore((s) => s.status)
  const entries = useVectorIndexStore((s) => s.entries)
  const query = useVectorIndexStore((s) => s.query)
  const topK = useVectorIndexStore((s) => s.topK)
  const filePattern = useVectorIndexStore((s) => s.filePattern)
  const mustMatch = useVectorIndexStore((s) => s.mustMatch)
  const mode = useVectorIndexStore((s) => s.mode)
  const setEntries = useVectorIndexStore((s) => s.setEntries)
  const setLoading = useVectorIndexStore((s) => s.setLoading)
  const setQuery = useVectorIndexStore((s) => s.setQuery)
  const setMustMatch = useVectorIndexStore((s) => s.setMustMatch)
  const clearFilter = useVectorIndexStore((s) => s.clearFilter)

  const activeProjectId = useProjectStore((s) => s.activeProjectId)
  const prevProjectRef = useRef(activeProjectId)

  const searchRevision = useRef(0)
  const invalidateSearch = useCallback(() => {
    searchRevision.current++
    if (useVectorIndexStore.getState().isLoading) setLoading(false)
  }, [setLoading])

  useLayoutEffect(() => {
    const unsubscribe = useVectorIndexStore.subscribe((s, previous) => {
      if (s.query === '' && previous.query !== '') {
        invalidateSearch()
        setEntries([])
      }
    })
    return () => {
      unsubscribe()
      invalidateSearch()
    }
  }, [invalidateSearch, setEntries])

  // Fetch entries for an active search. Empty query is intentionally not
  // fetched — the panel shows an empty-state placeholder when the user has
  // not entered a search (see VectorSearchResults). Stable reference because
  // all setters come from Zustand and are stable.
  const fetchEntries = useCallback(async (
    q: string,
    k: number,
    pattern: string,
    tokens: string[],
    m: SearchMode,
  ) => {
    const revision = ++searchRevision.current
    if (q === '') {
      setEntries([])
      setLoading(false)
      return
    }
    setLoading(true)
    const commit = (results: typeof entries) => {
      if (revision !== searchRevision.current) return
      useVectorIndexStore.setState({ entries: results, isLoading: false })
    }
    try {
      commit(await searchVectorStore({
        query: q,
        top_k: k,
        file_pattern: pattern,
        must_match: tokens,
        mode: m,
      }))
    } catch {
      commit([])
    }
  }, [setEntries, setLoading])

  // Auto-search on mount and when inputs change — but only with an active
  // query. Empty query leaves the panel in the placeholder state. The gate
  // is the shared vectorSearchUsable predicate, mirroring the widget level:
  // the ADR-122 suspension keeps the search path open (a live collection
  // keeps serving queries), so a suspended index still auto-searches. The
  // derived boolean (not the whole `status` object) is the effect's
  // dependency: the store replaces `status` wholesale on every progress
  // event, so an object dep would re-run the effect — and re-fire the
  // search RPC — on every indexing tick; the boolean re-fires only when
  // search readiness actually flips.
  const searchUsable = vectorSearchUsable(status)
  useEffect(() => {
    if (searchUsable && activeProjectId && query !== '') {
      fetchEntries(query, topK, filePattern, mustMatch, mode)
    }
  }, [searchUsable, activeProjectId, fetchEntries, query, topK, filePattern, mustMatch, mode])

  // Clear entries whenever query becomes empty so stale results do not
  // persist after the user deletes their search text or calls handleClear.
  useEffect(() => {
    if (query === '') {
      setEntries([])
    }
  }, [query, setEntries])

  // Reset entries when project changes
  useEffect(() => {
    if (prevProjectRef.current !== activeProjectId) {
      prevProjectRef.current = activeProjectId
      setEntries([])
      clearFilter()
    }
  }, [activeProjectId, setEntries, clearFilter])

  // Refresh the active search when the index reports it is ready (e.g. after
  // initial indexing or an incremental reindex). Without an active query this
  // is a no-op — we never auto-browse, so the empty-query placeholder stays.
  useEffect(() => {
    return useVectorIndexStore.subscribe((s, previous) => {
      // A closed-to-open gate is already handled by the auto-search effect.
      if (!vectorSearchUsable(s.status) || !vectorSearchUsable(previous.status) ||
          !useProjectStore.getState().activeProjectId || s.query === '') return
      const becameReady = s.status.state === 'ready' && previous.status.state !== 'ready'
      const focusChanged = (s.status.focus_generation ?? 0) !== (previous.status.focus_generation ?? 0)
      if (!becameReady && !focusChanged && s.searchRefreshVersion === previous.searchRefreshVersion) return
      fetchEntries(s.query, s.topK, s.filePattern, s.mustMatch, s.mode)
    })
  }, [fetchEntries])

  const handleSearch = useCallback(() => {
    // Strip +tokens from query and merge into mustMatch before search
    const parsed = parsePlusTokens(query)
    let finalTokens = mustMatch
    if (parsed.tokens.length > 0) {
      const merged = [...mustMatch]
      for (const tok of parsed.tokens) {
        if (!merged.includes(tok)) merged.push(tok)
      }
      finalTokens = merged
      setQuery(parsed.query)
      setMustMatch(merged)
    }
    fetchEntries(parsed.query, topK, filePattern, finalTokens, mode)
  }, [fetchEntries, query, topK, filePattern, mustMatch, mode, setQuery, setMustMatch])

  const handleClear = useCallback(() => {
    invalidateSearch()
    clearFilter()
    setEntries([])
  }, [clearFilter, invalidateSearch, setEntries])

  const handleKeyDown = useCallback((e: React.KeyboardEvent) => {
    // Readiness gate: the search button is disabled while the index is not
    // usable, but keydown handlers on the inputs would bypass that — Enter
    // must be a no-op too so no search blocks on index readiness. The gate
    // is the shared vectorSearchUsable predicate (the ADR-122 suspension
    // keeps the search path open), mirroring the button's disabled state —
    // an enabled input whose Enter did nothing would be a silent dead end.
    // The dep is the derived boolean, not `status`: a per-progress-tick
    // object identity would needlessly recreate this callback on every
    // indexing event.
    if (e.key === 'Enter' && searchUsable) {
      handleSearch()
    }
  }, [handleSearch, searchUsable])

  const isSearchMode = query !== ''

  const statusMetaText =
    !vectorSearchUsable(status) || !isSearchMode
      ? null
      : `${entries.length} entries · Search (${mode})`

  return { isSearchMode, statusMetaText, handleSearch, handleClear, handleKeyDown }
}
