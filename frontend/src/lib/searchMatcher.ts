// The chat-search query matcher — ONE re2js (RE2) engine behind every
// matching surface: the corpus scan (`runSearch` in lib/chatSearch.ts), the
// markdown mark plugin (lib/rehypeSearchMark.ts) and the plain-text/HTML
// mark surfaces that share its splitter. One engine means the "counter ↔
// marks" parity is structural: all consumers compile through this module and
// iterate identical match sequences.
//
// Why RE2: the native RegExp engine BACKTRACKS, and a user-authored pattern
// like `(a+)+$` over a long tool result freezes the main thread inside a
// single `exec` call — no between-iteration budget can interrupt it. RE2
// simulates an automaton instead, so matching is linear in the subject
// length BY CONSTRUCTION; the same pattern compiles and completes instantly.
// The cost is a syntax subset: lookahead/lookbehind and backreferences do
// not exist in RE2, and a pattern using them fails COMPILATION with a typed
// `invalid_regex` error (surfaced by the panel) instead of hanging the app —
// fail loudly, never slowly. Case-insensitive matching uses Unicode simple
// folding (exotic full-mapping folds like `İ` → `i̇` do not match `i`).
//
// Pure lib module: no React, no stores. The error types live here (the
// matcher is their producer); chatSearch re-exports them as its public API.

// NOTE: re2js is intentionally NOT statically imported — see "Engine" below
// (it loads as a lazy chunk through preloadSearchEngine).

// --- Public types ---

export type SearchErrorCode = 'invalid_regex' | 'query_too_long' | 'engine_loading'

export interface SearchError {
  code: SearchErrorCode
  message: string
}

/** Hard cap on the query length — bounds regex compilation and scan work. */
export const MAX_QUERY_LENGTH = 200

/** One match: half-open [start, end) range into the scanned text
 *  (UTF-16 code-unit offsets — the same index space as native RegExp). */
export interface QueryMatch {
  start: number
  end: number
}

/** A per-text match iterator over one compiled query. `next()` yields the
 *  matches in order and never returns a zero-length match (see the scanner
 *  factory below). */
export interface QueryScanner {
  next(): QueryMatch | null
}

/** One compiled query, ready to scan any number of texts (one scanner per
 *  text; the compiled pattern itself is reused across them). */
export interface CompiledQuery {
  scanner(text: string): QueryScanner
}

export type CompileQueryOutcome =
  | { ok: true; compiled: CompiledQuery }
  | { ok: false; error: SearchError }

export interface QueryOptions {
  caseSensitive?: boolean
  /** Treat `query` as a regular expression (default false — the query is
   *  matched literally, through the same engine over an escaped source). */
  regex?: boolean
}

// --- Compilation ---

// --- Engine (lazy chunk) ---
//
// re2js is a large pure-JS automaton library only the chat-search surfaces
// ever execute; a static import would pin those bytes into the eager main
// bundle (this module is reachable from ChatArea through the search hook
// chain). The engine loads through `preloadSearchEngine()` — one shared
// dynamic import — kicked at module evaluation so the chunk is already in
// flight long before a user can compile a query.
//
// compileQuery keeps its SYNCHRONOUS signature: the markdown mark plugin
// compiles inside react-markdown's synchronous parse pipeline and cannot
// await. Until the chunk lands it reports the typed `engine_loading`
// outcome. Production compile paths are all preceded by an awaited preload
// (useSessionSearch runs the corpus scan only after preloadSearchEngine()
// resolves; the mark surfaces compile only for highlight tokens derived
// from such a run's results), so the branch is defensive, not load-bearing.
// Vitest setup awaits the preload globally, keeping synchronous tests
// deterministic; resetSearchEngineForTests() restores the not-loaded state
// where a test needs the defensive outcome.

/** Constructor type of the lazily imported engine (type-only: erases from
 *  the runtime graph, keeps re2js out of the eager bundle). */
type SearchEngine = typeof import('re2js').RE2JS
/** One compiled RE2 pattern (the opaque compile output). */
type CompiledPattern = ReturnType<SearchEngine['compile']>

let engine: SearchEngine | null = null
let enginePromise: Promise<SearchEngine> | null = null

/** Load the RE2 engine (idempotent). Resolves once `compileQuery` can
 *  compile; rejects only if the engine chunk fails to fetch. A failed fetch
 *  resets the memo, so the NEXT call retries the import — the rejection is
 *  still delivered to every waiter of the failed attempt, but the search is
 *  not disabled for the rest of the session (a transient network failure
 *  recovers on the user's next Enter). */
export function preloadSearchEngine(): Promise<SearchEngine> {
  if (engine !== null) return Promise.resolve(engine)
  enginePromise ??= import('re2js').then(
    (m) => {
      engine = m.RE2JS
      return m.RE2JS
    },
    (e) => {
      enginePromise = null
      throw e
    },
  )
  return enginePromise
}

/** True once the engine chunk has loaded — compileQuery can run synchronously. */
export function searchEngineReady(): boolean {
  return engine !== null
}

/** Test-only reset back to the not-loaded state: compileQuery reports its
 *  defensive `engine_loading` outcome until the next preload resolves.
 *  `enginePromise` resets too — a memoized promise would resolve WITHOUT
 *  re-running the assignment that sets `engine`. The compile memo resets as
 *  well: its entries were produced under the loaded engine, and a cached
 *  entry must not mask the loading state the seam restores.
 *  @internal vitest seam — never call from production code. */
export function resetSearchEngineForTests(): void {
  engine = null
  enginePromise = null
  compileCache.clear()
}

/** The typed error for a FAILED engine-chunk load (a rejected preload — a
 *  network/stale-deploy failure), as opposed to compileQuery's defensive
 *  `engine_loading` outcome for the not-yet-loaded state. Callers that
 *  awaited `preloadSearchEngine()` and caught its rejection surface this
 *  through the search store, so the panel's `role="alert"` row explains the
 *  dead counter instead of the failure staying silent. */
export function engineLoadError(): SearchError {
  return {
    code: 'engine_loading',
    message: 'The search engine failed to load — check your connection and run the search again.',
  }
}

// Start the fetch as soon as this module evaluates — the first user query
// is always seconds away. The .catch only silences THIS floating promise
// (a failed preload must not surface as an unhandled rejection on every app
// boot — the classic stale-deploy chunk-404); the memoized enginePromise
// itself stays untouched, so the next compileQuery/preload call retries the
// import and surfaces its error through the typed engine_loading outcome.
void preloadSearchEngine().catch(() => {})

/** Escapes regex metacharacters so literal mode reuses the same engine
 *  (identical match sequences and index semantics in both modes). */
function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

// --- Compiled-query memo ---
//
// The same query + flags compile over and over in production: every marked
// render re-derives its matcher (SearchMarkText compiles per render; the
// rehype plugin and the plain-text HTML marker compile per document) and the
// corpus scan recompiles on every run. RE2 compilation is not free, so a
// small bounded LRU memoizes the compiled outcome, keyed by ALL inputs
// `compileQuery` reads — the query text and both flags. QueryOptions has no
// other fields, and extra properties callers may carry on the options object
// (the mark surfaces' `activeOccurrence`) do not affect the compiled result.
// Repeated identical inputs return the SAME outcome object; eviction is only
// ever a fallback to recompiling, which is deterministic in the key — a miss
// degrades to the uncached behavior, never a wrong result.
//
// Only ok outcomes are memoized: `engine_loading` depends on engine state
// (caching it would pin a transient "still loading" past the load), and
// `invalid_regex` is a rare user-facing diagnostic whose re-derivation is
// cheap.

const COMPILE_CACHE_SIZE = 48
const compileCache = new Map<string, CompileQueryOutcome>()

function compileCacheKey(query: string, caseSensitive: boolean, regex: boolean): string {
  // The flag suffix is fixed-width, so the key stays unambiguous even for a
  // query that itself contains the separator.
  return `${query}\u0000${caseSensitive ? '1' : '0'}${regex ? '1' : '0'}`
}

/** Compiled-query memo size (test observability). */
export function compiledQueryCacheSize(): number {
  return compileCache.size
}

/**
 * Compiles `query` for the shared matcher. Never throws:
 *
 *  - Overlong query → typed `query_too_long`.
 *  - Regex mode with an invalid or RE2-unsupported pattern → typed
 *    `invalid_regex` (the engine message, plus an explicit RE2-subset note
 *    when the native engine would have accepted the pattern — the "why did
 *    my valid-JS regex fail" case).
 *  - Engine chunk not loaded yet → typed `engine_loading` (defensive —
 *    production callers await preloadSearchEngine() first; see "Engine").
 *
 * An EMPTY query compiles fine; callers gate empties themselves (the scan
 * has a zero-match ok path, the mark surfaces degrade to a no-op).
 */
export function compileQuery(query: string, options: QueryOptions = {}): CompileQueryOutcome {
  if (query.length > MAX_QUERY_LENGTH) {
    return {
      ok: false,
      error: {
        code: 'query_too_long',
        message: `Query is ${query.length} characters; the limit is ${MAX_QUERY_LENGTH}.`,
      },
    }
  }
  const regexMode = options.regex === true
  const caseSensitive = options.caseSensitive === true
  const cacheKey = compileCacheKey(query, caseSensitive, regexMode)
  const cached = compileCache.get(cacheKey)
  if (cached !== undefined) {
    // Map preserves insertion order: a delete+set refresh makes this key the
    // most-recently-used, and the SAME outcome object comes back.
    compileCache.delete(cacheKey)
    compileCache.set(cacheKey, cached)
    return cached
  }
  const source = regexMode ? query : escapeRegExp(query)
  // Local alias: module-level `let` does not keep the null narrowing across
  // closure boundaries — the const does.
  const re2 = engine
  if (re2 === null) {
    void preloadSearchEngine()
    return {
      ok: false,
      error: {
        code: 'engine_loading',
        message: 'The search engine is still loading; run the search again.',
      },
    }
  }
  let pattern: CompiledPattern
  try {
    pattern = re2.compile(source, caseSensitive ? 0 : re2.CASE_INSENSITIVE)
  } catch (e) {
    return { ok: false, error: { code: 'invalid_regex', message: invalidRegexMessage(e, source, regexMode) } }
  }
  const outcome: CompileQueryOutcome = { ok: true, compiled: { scanner: (text: string) => createScanner(pattern, text) } }
  compileCache.set(cacheKey, outcome)
  if (compileCache.size > COMPILE_CACHE_SIZE) {
    const oldest = compileCache.keys().next().value
    if (oldest !== undefined) compileCache.delete(oldest)
  }
  return outcome
}

/** The RE2-syntax note only fires when the pattern is a JS-valid regex the
 *  native engine accepts — otherwise the engine message alone is already the
 *  precise diagnosis (typo, unbalanced group, …). The native compile is a
 *  error-path-only probe: no matching ever runs on it. */
function invalidRegexMessage(error: unknown, source: string, regexMode: boolean): string {
  const detail = error instanceof Error ? error.message : String(error)
  if (!regexMode) return detail
  try {
    new RegExp(source) // compile-only probe for the hint — no matching runs
    return `${detail} (the search engine is RE2: lookahead/lookbehind and backreferences are not supported)`
  } catch {
    return detail
  }
}

/**
 * The scanner per (compiled pattern, text). Matches come back in order,
 * half-open [start, end), resuming after each hit — the native `g`-flag
 * sequence. Zero-length matches are SKIPPED with a one-character advance
 * (centralized here so the corpus scan and every mark surface share the
 * guard): a pattern like `x*` can neither loop forever nor match between
 * every character.
 */
function createScanner(pattern: CompiledPattern, text: string): QueryScanner {
  const matcher = pattern.matcher(text)
  let from = 0
  return {
    next(): QueryMatch | null {
      // re2js Matcher.find(start) THROWS on start > length — the zero-length
      // advance past the final position must stop here instead.
      while (from <= text.length) {
        if (!matcher.find(from)) return null
        const start = matcher.start()
        const end = matcher.end()
        if (end === start) {
          from = start + 1
          continue
        }
        from = end
        return { start, end }
      }
      return null
    },
  }
}
