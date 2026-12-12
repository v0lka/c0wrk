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
//  - `run(items, opts?)` executes the search over the current DisplayItem
//    tree and replaces results/counts/error. The active match resets to the
//    first (browser-find semantics) unless `opts.preserveActive` is set —
//    content-driven sync runs pass it, keeping the user's position clamped
//    to the new result count instead of yanking it back to #1.
//  - `step(delta)` moves the active match (browser-find semantics: wraps
//    around; no-op on zero matches).
//  - `clear()` resets EVERYTHING, query included — the full-reset helper for
//    tests and callers that genuinely want a blank slate. It is NOT the
//    session-switch path: useSessionSearch drops results/counts/error/
//    activeIndex with a targeted setState (keeping the query and the flags,
//    so re-entering search shows the last query), and closing the search
//    panel deliberately retains the query too.
//
// Selectors return a PRIMITIVE or a DIRECT store reference (results array,
// counts Map, error object, the active match element) — never a freshly
// allocated array/object, per the React 19 useSyncExternalStore stability
// contract (a new object per selector call = infinite re-render loop #185).

import { create } from 'zustand'
import type { DisplayItem } from '@/types/messages'
import { buildSearchCorpus, runSearch, SEARCH_CATEGORIES, type SearchCategory, type SearchCorpusEntry, type SearchError, type SearchMatch } from '@/lib/chatSearch'

/** The search parameters the UI can patch through `set`. */
export interface SearchParamsPatch {
  query?: string
  caseSensitive?: boolean
  regex?: boolean
  /** New inclusion set (an immutable replacement, never merged — build it
   *  from the current one before patching). */
  categories?: ReadonlySet<SearchCategory>
}

interface RunOptions {
  /** Preserve the user's navigation position instead of resetting it to the
   *  first match: the next activeIndex is the current one clamped to the new
   *  result count. Content-driven sync runs pass this — a transcript
   *  settling mid-browse must not yank "12 of 40" back to match 1; explicit
   *  runs (Search button / Enter / a checkbox re-run) omit it and reset,
   *  browser-find semantics. */
  preserveActive?: boolean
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
  run: (items: readonly DisplayItem[], opts?: RunOptions) => void
  /** Full reset (query included) — the test/standalone reset helper. See the
   *  module contract above for why session switch is NOT this action. */
  clear: () => void
  step: (delta: number) => void
}

/** Every category included — the shared default/reset set (never mutated). */
const ALL_CATEGORIES: ReadonlySet<SearchCategory> = new Set(SEARCH_CATEGORIES)

/** Shared empty references so cleared/failed/zero-match runs keep one stable
 *  identity (the highlight memo and matchless consumers compare them).
 *  Exported as the single source EVERY results/counts drop path must reuse —
 *  the session-change reset in useSessionSearch included: a locally allocated
 *  `[]` / `new Map()` there would break reference stability across session
 *  switches and churn the highlight memos. */
export const EMPTY_COUNTS: ReadonlyMap<string, number> = new Map()
export const EMPTY_RESULTS: SearchMatch[] = []

// --- Corpus memo ---
// buildSearchCorpus is a full O(items) projection (its markdown fields run
// the remark parse, bounded by the LRU in lib/markdownPlainText); runSearch's
// scan is linear in the text either way. Every caller passes the SAME
// stabilized DisplayItem array identity across runs whenever the transcript
// is unchanged (ChatArea's displayItems memo / the standalone runner's
// grouped memo), so an identity-keyed WeakMap turns a repeated run over an
// unchanged transcript (Search re-press, a checkbox/flag re-run) into
// O(scan) — no corpus rebuild. The identity changes with every transcript
// mutation (streaming included), so each entry dies with its tree — nothing
// to evict by hand. The corpus is read-only once built (runSearch never
// mutates it).
const corpusCache = new WeakMap<readonly DisplayItem[], SearchCorpusEntry[]>()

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

  run: (items, opts) => {
    const { query, caseSensitive, regex, categories, activeIndex } = get()
    // Identity-keyed corpus memo (see corpusCache above): rebuild only when
    // the transcript tree identity actually changed.
    let corpus = corpusCache.get(items)
    if (corpus === undefined) {
      corpus = buildSearchCorpus(items)
      corpusCache.set(items, corpus)
    }
    const outcome = runSearch(corpus, query, { caseSensitive, regex, categories })
    // Navigation position: explicit runs reset to the first match (browser-
    // find semantics — the user asked for a fresh search); a content-driven
    // sync run preserves the position clamped to the new result count, so a
    // streaming settle or a background re-scan does not yank the navigated
    // match back to #1 (an out-of-range index collapses to the last match;
    // a zero-match or failed run collapses to 0).
    const nextActive =
      opts?.preserveActive === true
        ? Math.min(activeIndex, Math.max(outcome.ok ? outcome.matches.length - 1 : 0, 0))
        : 0
    if (outcome.ok) {
      set({
        results: outcome.matches.length > 0 ? outcome.matches : EMPTY_RESULTS,
        countsByItem: outcome.countsByItem.size > 0 ? outcome.countsByItem : EMPTY_COUNTS,
        error: null,
        activeIndex: nextActive,
      })
    } else {
      set({ results: EMPTY_RESULTS, countsByItem: EMPTY_COUNTS, error: outcome.error, activeIndex: nextActive })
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
