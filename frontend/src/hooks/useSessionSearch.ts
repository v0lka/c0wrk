// useSessionSearch — the coordination layer between the transient search
// store (stores/searchStore.ts) and the ACTIVE session's transcript.
//
// The store stays a dumb state holder (`set` patches parameters, `run` scans,
// `step` moves the active match); every "when to search" decision lives here:
//
//  - The DisplayItem corpus comes from the SAME stabilized tree the
//    transcript renders (ChatArea's `displayItems`) — a search result can
//    never drift from what is on screen.
//  - The Search button / Enter runs the scan IMMEDIATELY (browser-find
//    semantics: the user asked for it, they get it now).
//  - New transcript content while a query is active re-runs the scan with a
//    ~300ms TRAILING debounce: streaming chunks arrive per-token and a run
//    per chunk would thrash the store and constantly reset the active match.
//  - A session switch drops the previous conversation's matches at once
//    (their itemKeys may even collide with the new session's) while keeping
//    query + flags, then the debounce recomputes over the new corpus.
//
// A run-signature (items identity + the parameters at run time) is recorded
// by every executed run; the debounced run skips itself when an explicit run
// over the exact same input already happened inside the debounce window, so
// navigating to match 3 right after clicking Search is not yanked back to
// match 1 by a redundant re-scan.
//
// The hook hands out two things:
//  - `api` — { runNow, step } published through SessionSearchContext; the
//    SearchPanel (mounted inside the transcript's ScrollProvider, in the
//    input shell) consumes it and additionally pairs `step` with
//    scrollToMatch (it is the component inside the provider tree, so the
//    scroll side of the navigation lives there — see ScrollContext).
//  - `highlight` — the SearchHighlightContext value (query/flags + ordered
//    results + active index as direct store references) the markdown
//    renderers derive their highlight tokens from. A value-stable memo: it
//    changes only when the search state itself changes, so matchless
//    documents keep bailing out of their memoized markdown subtrees.
//
// Mounting: ChatArea calls the hook ONCE (before its early returns — hooks
// are unconditional) and mounts both providers around the transcript. In the
// placeholder branches (empty/sessionless transcript) no provider mounts and
// the SearchPanel falls back to its standalone behavior — searching an empty
// transcript there is a zero-result no-op either way.

import { createContext, useCallback, useContext, useEffect, useMemo, useRef } from 'react'
import { useSearchStore } from '@/stores/searchStore'
import { preloadSearchEngine, searchEngineReady } from '@/lib/searchMatcher'
import {
  useSearchActiveIndex,
  useSearchCaseSensitive,
  useSearchQuery,
  useSearchRegex,
  useSearchResults,
} from '@/stores/searchStore'
import type { SearchCategory } from '@/lib/chatSearch'
import { buildSearchHighlightIndex, type SearchRenderState } from '@/components/chat/SearchHighlightContext'
import type { DisplayItem } from '@/types/messages'

/** Trailing debounce for content-driven re-runs (ms). */
const CONTENT_DEBOUNCE_MS = 300

/** What the SearchPanel needs from the coordination layer. */
export interface SessionSearchApi {
  /** Run the scan over the current corpus right now (Search button / Enter). */
  runNow: () => void
  /** Move the active match (browser-find wraparound; no-op on zero matches). */
  step: (delta: number) => void
}

export const SessionSearchContext = createContext<SessionSearchApi | null>(null)

/** The coordination api, or null outside the transcript's provider tree
 *  (standalone panel over an empty/sessionless transcript). */
export function useSessionSearchApi(): SessionSearchApi | null {
  return useContext(SessionSearchContext)
}

/** Signature of the last executed run, for the debounce-window skip. */
interface RunSignature {
  items: readonly DisplayItem[]
  query: string
  caseSensitive: boolean
  regex: boolean
  categories: ReadonlySet<SearchCategory>
}

function currentSignature(items: readonly DisplayItem[]): RunSignature {
  const { query, caseSensitive, regex, categories } = useSearchStore.getState()
  return { items, query, caseSensitive, regex, categories }
}

/** Set equality BY VALUE (same size, same members): toggling a checkbox
 *  replaces the set, but re-including the same categories must still count
 *  as "already run" for the debounce-window skip. */
function sameCategories(a: ReadonlySet<SearchCategory>, b: ReadonlySet<SearchCategory>): boolean {
  if (a === b) return true
  if (a.size !== b.size) return false
  for (const c of a) {
    if (!b.has(c)) return false
  }
  return true
}

function sameSignature(a: RunSignature, b: RunSignature): boolean {
  return (
    a.items === b.items &&
    a.query === b.query &&
    a.caseSensitive === b.caseSensitive &&
    a.regex === b.regex &&
    sameCategories(a.categories, b.categories)
  )
}

export interface SessionSearchBinding {
  api: SessionSearchApi
  highlight: SearchRenderState
}

/**
 * Coordinates the chat search for one session's transcript. See the module
 * docstring for the contract; ChatArea is the only production call site.
 */
export function useSessionSearch(sessionId: string | null, items: readonly DisplayItem[]): SessionSearchBinding {
  // --- Store reads (primitives / direct references — stable selectors) ---
  const query = useSearchQuery()
  const caseSensitive = useSearchCaseSensitive()
  const regex = useSearchRegex()
  const results = useSearchResults()
  const activeIndex = useSearchActiveIndex()

  // --- Highlight provider value ---
  // Rebuilt only when the search state itself changes; consumers whose
  // documents match nothing derive the same token from the old and the new
  // value and keep their memoized markdown subtrees (see
  // SearchHighlightContext.ts for the memoization contract).
  const highlight = useMemo<SearchRenderState>(
    () => ({
      query,
      caseSensitive,
      regex,
      results,
      activeIndex,
      // The per-document lookup serves every consumer's token derivation as
      // an O(1) map hit: one build per search-state change replaces an
      // O(results) scan per queried (itemKey, fieldId) of every block, per
      // navigation step (see SearchHighlightContext.ts).
      index: results.length > 0 ? buildSearchHighlightIndex(results, activeIndex) : undefined,
    }),
    [query, caseSensitive, regex, results, activeIndex],
  )

  // --- Run bookkeeping ---
  // A ref (not state): mutating it must not re-render; it only gates the
  // debounced callback.
  const lastRunRef = useRef<RunSignature | null>(null)

  // The sessionId every deferred run was scheduled for. The session-switch
  // effect refreshes the ref, so a chunk-load continuation landing after a
  // switch compares against the CURRENT session and drops itself — otherwise
  // it would write the PREVIOUS session's results (a stale "N results"
  // counter and prev/next navigation over matches that exist on no rendered
  // block; the inline marks stay dark because the itemKeys do not match).
  const sessionIdRef = useRef(sessionId)

  // --- Immediate run: Search button / Enter ---
  // The RE2 engine loads as a lazy chunk (lib/searchMatcher). The loaded
  // engine keeps the run SYNCHRONOUS (store update lands in this tick); a
  // still-loading chunk defers the run behind the awaited preload so
  // compileQuery never reports its defensive `engine_loading` outcome. A
  // chunk-fetch failure clears the run signature so the debounced recompute
  // cannot be skipped by a run that never happened.
  const runNow = useCallback(() => {
    lastRunRef.current = currentSignature(items)
    if (searchEngineReady()) {
      useSearchStore.getState().run(items)
      return
    }
    const scheduledFor = sessionId
    void preloadSearchEngine().then(
      () => {
        // The chunk load outlived this session: the switch effect has already
        // wiped the store — do not resurrect the old corpus's matches.
        if (sessionIdRef.current !== scheduledFor) return
        useSearchStore.getState().run(items)
      },
      () => { lastRunRef.current = null },
    )
  }, [items, sessionId])

  // --- Active-match navigation (the scroll pairing lives in SearchPanel) ---
  const step = useCallback((delta: number) => {
    useSearchStore.getState().step(delta)
  }, [])

  // --- Session switch: drop the previous conversation's matches NOW ---
  // Query + flags survive (the panel keeps the user's scratch input); the
  // debounce below recomputes over the new session's corpus. Runs on mount
  // too: any results already in the store belong to a previous ChatArea
  // lifetime or session, never to the session this mount is about to show.
  useEffect(() => {
    sessionIdRef.current = sessionId
    const s = useSearchStore.getState()
    if (s.results.length > 0 || s.error !== null) {
      useSearchStore.setState({ results: [], countsByItem: new Map(), error: null, activeIndex: 0 })
    }
    // Invalidate the signature so the debounced recompute below cannot be
    // skipped by a run recorded against the previous session's corpus.
    lastRunRef.current = null
  }, [sessionId])

  // --- Content-driven recompute, trailing-debounced ---
  // Re-arms on every corpus change (new/merged/streamed content); the timer
  // callback reads the CURRENT parameters from the store, so a query typed
  // mid-window is scanned with its latest value. An empty query has nothing
  // to find — skip without touching the store.
  useEffect(() => {
    const timer = setTimeout(() => {
      const s = useSearchStore.getState()
      if (s.query.length === 0) return
      const last = lastRunRef.current
      if (last && sameSignature(last, currentSignature(items))) return
      lastRunRef.current = currentSignature(items)
      if (searchEngineReady()) {
        s.run(items)
        return
      }
      // Engine chunk still loading: defer behind the awaited preload (see
      // runNow) — the callback is async either way, inside the debounce timer.
      // The same session guard as runNow: the continuation may land after a
      // session switch that could not clear this timer (it had already fired).
      const scheduledFor = sessionId
      void preloadSearchEngine().then(
        () => {
          if (sessionIdRef.current !== scheduledFor) return
          s.run(items)
        },
        () => { lastRunRef.current = null },
      )
    }, CONTENT_DEBOUNCE_MS)
    return () => clearTimeout(timer)
  }, [items, sessionId])

  const api = useMemo<SessionSearchApi>(() => ({ runNow, step }), [runNow, step])

  return { api, highlight }
}
