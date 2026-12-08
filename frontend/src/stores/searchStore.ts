// Chat search state — TRANSIENT, never persisted (a search is per-session
// scratch state; a stale query surviving a restart has no value and no
// store key in localStorage).
//
// Contract with the UI (ChatSearchBar / message list):
//  - `set(patch)` updates the query/flags/category set ONLY — it does not
//    search. It ALSO drops the previous run's results/counts/error/activeIndex
//    (changed parameters make them stale by definition), so the counter and
//    the inline marks go dark together until the next run. The caller runs
//    the search explicitly (typically debounced) so typing does not scan the
//    whole transcript per keystroke.
//  - `run(items)` executes the search over the current DisplayItem tree and
//    replaces results/counts/error, resetting the active match to the first.
//  - `step(delta)` moves the active match (browser-find semantics: wraps
//    around; no-op on zero matches).
//  - `clear()` resets everything (session switch / close).
//
// Selectors return a PRIMITIVE or a DIRECT store reference (results array,
// counts Map, error object, the active match element) — never a freshly
// allocated array/object, per the React 19 useSyncExternalStore stability
// contract (a new object per selector call = infinite re-render loop #185).

import { create } from 'zustand'
import type { DisplayItem } from '@/types/messages'
import { buildSearchCorpus, runSearch, SEARCH_CATEGORIES, type SearchCategory, type SearchError, type SearchMatch } from '@/lib/chatSearch'

/** The search parameters the UI can patch through `set`. */
export interface SearchParamsPatch {
  query?: string
  caseSensitive?: boolean
  regex?: boolean
  /** New inclusion set (an immutable replacement, never merged — build it
   *  from the current one before patching). */
  categories?: ReadonlySet<SearchCategory>
}

interface SearchState {
  query: string
  caseSensitive: boolean
  regex: boolean
  /** Included block-type categories (see chatSearch's SearchCategory).
   *  Replaced immutably on every toggle so the reference tracks the value. */
  categories: ReadonlySet<SearchCategory>
  /** Ordered matches (tree order) from the last `run`. */
  results: SearchMatch[]
  /** Match count per itemKey from the last `run` (post-cap). */
  countsByItem: ReadonlyMap<string, number>
  /** Index into `results` of the currently navigated match. */
  activeIndex: number
  /** Typed failure of the last `run` (invalid regex / overlong query). */
  error: SearchError | null
}

interface SearchActions {
  set: (patch: SearchParamsPatch) => void
  run: (items: readonly DisplayItem[]) => void
  clear: () => void
  step: (delta: number) => void
}

/** Every category included — the shared default/reset set (never mutated). */
const ALL_CATEGORIES: ReadonlySet<SearchCategory> = new Set(SEARCH_CATEGORIES)

/** Shared empty references so cleared/failed/zero-match runs keep one stable
 *  identity (the highlight memo and matchless consumers compare them). */
const EMPTY_COUNTS: ReadonlyMap<string, number> = new Map()
const EMPTY_RESULTS: SearchMatch[] = []

const initialState: SearchState = {
  query: '',
  caseSensitive: false,
  regex: false,
  categories: ALL_CATEGORIES,
  results: EMPTY_RESULTS,
  countsByItem: EMPTY_COUNTS,
  activeIndex: 0,
  error: null,
}

export const useSearchStore = create<SearchState & SearchActions>((set, get) => ({
  ...initialState,

  set: (patch) =>
    // Parameters changed ⇒ the last run's output is STALE BY DEFINITION: drop
    // results/counts/error/activeIndex together with the patch, so the
    // counter, the prev/next ranks and every inline mark (the highlight token
    // derives from these same fields and goes dark at zero matches) tell one
    // consistent story until the next run — the Search button, or the
    // debounced content recompute whose run-signature no longer matches.
    set({ results: EMPTY_RESULTS, countsByItem: EMPTY_COUNTS, activeIndex: 0, error: null, ...patch }),

  run: (items) => {
    const { query, caseSensitive, regex, categories } = get()
    const outcome = runSearch(buildSearchCorpus(items), query, { caseSensitive, regex, categories })
    if (outcome.ok) {
      set({
        results: outcome.matches.length > 0 ? outcome.matches : EMPTY_RESULTS,
        countsByItem: outcome.countsByItem.size > 0 ? outcome.countsByItem : EMPTY_COUNTS,
        error: null,
        activeIndex: 0,
      })
    } else {
      set({ results: EMPTY_RESULTS, countsByItem: EMPTY_COUNTS, error: outcome.error, activeIndex: 0 })
    }
  },

  clear: () => set({ ...initialState }),

  step: (delta) => {
    const { results, activeIndex } = get()
    const n = results.length
    if (n === 0) return
    // Wrap-around navigation (browser-find semantics), delta-safe for |delta| > n.
    const next = (((activeIndex + delta) % n) + n) % n
    set({ activeIndex: next })
  },
}))

// --- Stable selectors ---
// Each returns a primitive or a direct store reference — see module docstring.

export function useSearchQuery(): string {
  return useSearchStore((s) => s.query)
}

export function useSearchCaseSensitive(): boolean {
  return useSearchStore((s) => s.caseSensitive)
}

export function useSearchRegex(): boolean {
  return useSearchStore((s) => s.regex)
}

export function useSearchCategories(): ReadonlySet<SearchCategory> {
  return useSearchStore((s) => s.categories)
}

export function useSearchResults(): SearchMatch[] {
  return useSearchStore((s) => s.results)
}

export function useSearchCounts(): ReadonlyMap<string, number> {
  return useSearchStore((s) => s.countsByItem)
}

export function useSearchActiveIndex(): number {
  return useSearchStore((s) => s.activeIndex)
}

export function useSearchError(): SearchError | null {
  return useSearchStore((s) => s.error)
}

/** The currently navigated match (null when nothing is active). Direct
 *  element reference — stable between runs. */
export function useSearchActiveMatch(): SearchMatch | null {
  return useSearchStore((s) => s.results[s.activeIndex] ?? null)
}

/** Total match count (primitive). */
export function useSearchMatchTotal(): number {
  return useSearchStore((s) => s.results.length)
}

/** Match count for one DisplayItem (primitive; 0 when absent). */
export function useSearchCountFor(itemKey: string): number {
  return useSearchStore((s) => s.countsByItem.get(itemKey) ?? 0)
}
