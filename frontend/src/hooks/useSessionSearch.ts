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
//    The debounced run is a SYNC of the search view, not a user action, so
//    it fires only while the input is IN search mode (the store
//    deliberately retention-keeps the last query after the mode is left —
//    scanning in chat/terminal mode would spend a full scan on results
//    nobody sees, flip the registry latches and reset the
//    navigation without a user trigger), only for the ACTIVATED query (the
//    one an explicit run or the mode entry last scanned — a half-typed edit
//    has dropped the results and must not be scanned in the background),
//    and it PRESERVES the navigated position (clamped) instead of resetting
//    it to the first match. Entering search mode refreshes instead.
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
//    scroll side of the navigation lives there — see ScrollContext). The
//    value is IDENTITY-STABLE across streaming chunks: runNow reads the
//    corpus through a commit-synced ref (latest-closure), so the context —
//    and every consumer of it — re-renders only on a session switch, never
//    per chunk.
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

import { createContext, useCallback, useContext, useEffect, useLayoutEffect, useMemo, useRef } from 'react'
import { EMPTY_COUNTS, EMPTY_RESULTS, useSearchStore } from '@/stores/searchStore'
import { engineLoadError, preloadSearchEngine, searchEngineReady } from '@/lib/searchMatcher'
import { useInputModeStore } from '@/stores/inputModeStore'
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
  // The query of the last ACTIVATED run — an explicit run (Search button /
  // Enter / a checkbox re-run) or the mode-entry refresh of the retained
  // query. A content-driven re-run serves the query the user is actively
  // searching; a half-typed EDIT (every `set` drops the results, the counter
  // goes dark) has not been activated yet, so transcript changes must not
  // scan it in the background — the panel would promise results for a run
  // the user never asked for. null until the first activation; a session
  // switch keeps the query activated (the scratch input survives it), so a
  // switch inside search mode still recomputes over the new corpus.
  const submittedQueryRef = useRef<string | null>(null)

  // The sessionId every deferred run was scheduled for. The session-switch
  // effect refreshes the ref, so a chunk-load continuation landing after a
  // switch compares against the CURRENT session and drops itself — otherwise
  // it would write the PREVIOUS session's results (a stale "N results"
  // counter and prev/next navigation over matches that exist on no rendered
  // block; the inline marks stay dark because the itemKeys do not match).
  const sessionIdRef = useRef(sessionId)

  // --- One executed run ---
  // The RE2 engine loads as a lazy chunk (lib/searchMatcher). The loaded
  // engine keeps the run SYNCHRONOUS (store update lands in this tick); a
  // still-loading chunk defers the run behind the awaited preload so
  // compileQuery never reports its defensive `engine_loading` outcome. The
  // continuation scans only the query ACTIVATED at scheduling time: every
  // call site schedules exactly that (runNow and the mode-entry refresh set
  // submittedQueryRef to the store query first, the debounced recompute
  // gates on the same equality), so the store query snapshot below is the
  // activated query — an edit typed while the chunk loads drops the results
  // and must not be scanned by a run the user never asked for (the same gate
  // the debounced recompute enforces before scheduling; re-typing the
  // activated text re-matches the snapshot, and the debounce would scan it
  // too). The run signature is recorded here, at execution time — in the
  // sync branch and after the continuation's gates — so a dropped
  // continuation leaves none behind and the next mode entry / refresh
  // re-runs. A chunk-fetch failure clears the run signature (the debounced
  // recompute cannot be skipped by a run that never happened) AND surfaces
  // the typed engine error in the store — the panel's `role="alert"` row
  // explains the dead counter instead of the failure staying silent.
  // resetActive: an explicit run resets the navigation to the first match; a
  // content-driven sync run preserves it (clamped) — see searchStore's
  // RunOptions.
  const executeRun = useCallback((runItems: readonly DisplayItem[], scheduledFor: string | null, resetActive: boolean) => {
    const activatedQuery = useSearchStore.getState().query
    if (searchEngineReady()) {
      lastRunRef.current = currentSignature(runItems)
      useSearchStore.getState().run(runItems, resetActive ? undefined : { preserveActive: true })
      return
    }
    void preloadSearchEngine().then(
      () => {
        // The chunk load outlived this session: the switch effect has already
        // wiped the store — do not resurrect the old corpus's matches.
        if (sessionIdRef.current !== scheduledFor) return
        // The chunk load outlived the mode too: running outside search mode
        // would reset the navigation and flip the registry latches without a
        // user trigger (the same gate the debounced recompute enforces; the
        // refresh-on-enter subscription re-scans at the next mode entry).
        if (useInputModeStore.getState().mode !== 'search') return
        // The chunk load outlived the query too: the edit dropped the results
        // and deactivated the query, so running now would scan a query the
        // user never activated. The edited query is scanned once it is
        // activated again (Enter / Search / mode entry).
        if (useSearchStore.getState().query !== activatedQuery) return
        lastRunRef.current = currentSignature(runItems)
        useSearchStore.getState().run(runItems, resetActive ? undefined : { preserveActive: true })
      },
      () => {
        lastRunRef.current = null
        if (sessionIdRef.current === scheduledFor) {
          // The engine is dead for this run, so the stale results go with
          // it — an error row over live-looking results would promise
          // matches no navigation can reach. Same shared-identity drop as
          // the session switch below.
          useSearchStore.setState({ results: EMPTY_RESULTS, countsByItem: EMPTY_COUNTS, activeIndex: 0, error: engineLoadError() })
        }
      },
    )
  }, [])

  // --- Immediate run: Search button / Enter ---
  // Latest-closure corpus: `items` rides a ref (assigned on every commit in
  // the layout effect below), NOT a callback dependency — a streaming
  // transcript changes the array identity per chunk, and a per-chunk runNow
  // identity would churn the SessionSearchContext value (and with it
  // SearchPanelControls) all through every stream. A click always scans the
  // LATEST COMMITTED corpus (browser-find semantics: what is on screen
  // now); the debounced content sync below handles the rest. `sessionId`
  // stays a real dependency — a session switch legitimately re-creates the
  // callback (executeRun's scheduledFor session) and never churns per chunk.
  const itemsRef = useRef(items)
  useLayoutEffect(() => {
    itemsRef.current = items
  })
  const runNow = useCallback(() => {
    submittedQueryRef.current = useSearchStore.getState().query
    executeRun(itemsRef.current, sessionId, true)
  }, [sessionId, executeRun])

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
      // The drop reuses the store's SHARED empty identities (searchStore
      // exports them as the single source): allocating a fresh `[]` /
      // `new Map()` here would churn every highlight memo on each switch.
      // Query + flags are untouched — the scratch input survives.
      useSearchStore.setState({ results: EMPTY_RESULTS, countsByItem: EMPTY_COUNTS, error: null, activeIndex: 0 })
    }
    // Invalidate the signature so the debounced recompute below cannot be
    // skipped by a run recorded against the previous session's corpus.
    lastRunRef.current = null
  }, [sessionId])

  // --- Content-driven recompute, trailing-debounced ---
  // Re-arms on every corpus change (new/merged/streamed content); the timer
  // callback reads the CURRENT parameters from the store, so a query typed
  // mid-window is scanned with its latest value. Three gates before any
  // scan: the mode must be `search` (the sync serves the search view only —
  // see the module docstring), the query must be non-empty, and the query
  // must be the ACTIVATED one (submittedQueryRef). An empty query has
  // nothing to find — skip without touching the store.
  useEffect(() => {
    const timer = setTimeout(() => {
      if (useInputModeStore.getState().mode !== 'search') return
      const s = useSearchStore.getState()
      if (s.query.length === 0) return
      if (submittedQueryRef.current === null || s.query !== submittedQueryRef.current) return
      const last = lastRunRef.current
      if (last && sameSignature(last, currentSignature(items))) return
      executeRun(items, sessionId, false)
    }, CONTENT_DEBOUNCE_MS)
    return () => clearTimeout(timer)
  }, [items, sessionId, executeRun])

  // --- Entering search mode refreshes the retained query ---
  // Content that settled while out of the mode was gated off (the debounce
  // above), so re-entering the mode with the retained query must sync once —
  // otherwise the counter could sit on a stale run for as long as the
  // transcript stays unchanged. Entering the mode IS the activation of the
  // query the panel shows: the input displays exactly the text about to be
  // scanned, so a retained query (even one carried across a ChatArea
  // remount that reset the refs) re-arms here. The subscription is
  // ref-indirected (latest-closure pattern) so it never resubscribes per
  // corpus change.
  const refreshOnEnterRef = useRef<() => void>(() => {})
  // The latest-closure assignment rides the commit (useLayoutEffect), not
  // the render body: a render-phase ref write can be discarded by a
  // concurrent re-render and clobber the committed closure.
  useLayoutEffect(() => {
    refreshOnEnterRef.current = () => {
      const s = useSearchStore.getState()
      if (s.query.length === 0) return
      submittedQueryRef.current = s.query
      const last = lastRunRef.current
      if (last && sameSignature(last, currentSignature(items))) return
      executeRun(items, sessionId, false)
    }
  })
  useEffect(() => {
    return useInputModeStore.subscribe((state, prev) => {
      if (state.mode !== 'search' || prev.mode === 'search') return
      refreshOnEnterRef.current()
    })
  }, [])

  const api = useMemo<SessionSearchApi>(() => ({ runNow, step }), [runNow, step])

  return { api, highlight }
}
