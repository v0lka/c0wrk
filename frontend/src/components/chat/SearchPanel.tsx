import { createContext, useContext, useEffect, useMemo, useRef } from 'react'
import type { ReactNode } from 'react'
import { ChevronDown, ChevronUp, Search } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useSessionMessages, useSessionWorkUnits } from '@/stores/chatStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useChatScrollToMatch } from './ScrollContext'
import { useSessionSearchApi } from '@/hooks/useSessionSearch'
import {
  useSearchStore,
  useSearchActiveIndex,
  useSearchCaseSensitive,
  useSearchCategories,
  useSearchError,
  useSearchQuery,
  useSearchRegex,
  useSearchResults,
  type SearchParamsPatch,
} from '@/stores/searchStore'
import { groupMessages } from '@/lib/chatUtils'
import { SEARCH_CATEGORIES, type SearchCategory } from '@/lib/chatSearch'
import type { DisplayItem } from '@/types/messages'

/** User-facing block-group labels, keyed by the FULL SearchCategory union —
 *  adding a category without a label fails to compile, so the checkbox row
 *  can never silently drift from the searchable-category set. Labels are
 *  user-facing block groups, not DisplayItem kinds (a subagent's inner tools
 *  stay 'Tools'). */
const CATEGORY_LABELS: Record<SearchCategory, string> = {
  messages: 'Messages',
  reasoning: 'Reasoning',
  tools: 'Tools',
  plans: 'Plans & subagents',
  system: 'System',
}

/** The block-type checkboxes: one per category, in SEARCH_CATEGORIES' row
 *  order (that constant is also the default inclusion set). */
const TYPE_CHECKBOXES: ReadonlyArray<{ category: SearchCategory; label: string }> =
  SEARCH_CATEGORIES.map((category) => ({ category, label: CATEGORY_LABELS[category] }))

interface SearchPanelProps {
  /** The active session's id; null when no session exists (search over nothing). */
  sessionId: string | null
  /** Whether the search mode is the input panel's active mode. When it flips
   *  on, the query input takes focus (mirroring the terminal's own
   *  become-visible focus handoff). */
  visible: boolean
}

/**
 * SearchPanel — the input panel's search mode plate: find-in-conversation
 * over the ACTIVE session's transcript.
 *
 * The file splits in two: the PUBLIC component decides WHICH corpus provider
 * serves the scans, `SearchPanelControls` renders the controls + readout.
 * Inside the transcript's provider tree the coordination hook owns the items
 * (ChatArea → useSessionSearch) and the controls delegate to its api —
 * `runNow` on the Search button / Enter, `step` (+ a `scrollToMatch` reveal
 * of the newly active row) on prev/next. Outside it (the placeholder
 * branches: empty or sessionless transcript) the coordination api is null
 * and the controls are wrapped in {@link StandaloneSearchRunner}, whose
 * fallback derives the corpus from the transcript stores and runs the store
 * actions directly — searching an empty transcript there is a zero-result
 * no-op either way. The split keeps the INTEGRATED panel from subscribing to
 * the transcript stores at all: subscribing messages/workUnits in the
 * controls re-rendered (and re-derived the grouping for) the whole panel on
 * every streaming chunk, only to discard the values while an api exists.
 *
 * State lives entirely in the transient searchStore (`useSearchStore`); this
 * component is only the controls + result readout. `set` patches the search
 * parameters without searching. The EXCEPTION is every checkbox row (Match
 * case, Regular expression and the block-type filters): they reshape the
 * CURRENT result set, so toggling one patches its parameter AND re-runs
 * immediately (see `setAndRerun`) — `set`'s contract drop would otherwise
 * leave the counter at "0 results" for matches still on screen until the
 * next Search press. WHEN the other scans run is the transcript-side
 * coordination layer's job (hooks/useSessionSearch.ts, mounted by ChatArea).
 *
 * Session switches are handled by the coordination layer (results drop,
 * query + flags survive); this panel no longer resets anything itself.
 */
export function SearchPanel({ sessionId, visible }: SearchPanelProps) {
  const api = useSessionSearchApi()
  const controls = <SearchPanelControls visible={visible} />
  if (api !== null) return controls
  return <StandaloneSearchRunner sessionId={sessionId}>{controls}</StandaloneSearchRunner>
}

// --- Standalone fallback (outside the transcript's provider tree) ----------

/** The fallback corpus the standalone controls run their one-shot scans
 *  against — derived by {@link StandaloneSearchRunner} on every transcript
 *  change (a standalone mount sits on a placeholder branch, so the churn is
 *  bounded by that branch's static content). */
interface StandaloneSearch {
  items: readonly DisplayItem[]
}

const StandaloneSearchContext = createContext<StandaloneSearch | null>(null)

/**
 * Owns the transcript-store subscription + the groupMessages derivation the
 * fallback runs need, and publishes the corpus to the controls through
 * context. Mounted ONLY when the coordination api is absent (see
 * SearchPanel) — inside the transcript no provider mounts and the context
 * stays at its null default, subscribing to nothing.
 */
function StandaloneSearchRunner({ sessionId, children }: { sessionId: string | null; children: ReactNode }) {
  const messages = useSessionMessages(sessionId)
  const workUnits = useSessionWorkUnits(sessionId)
  const items = useMemo<DisplayItem[]>(() => groupMessages(messages, workUnits).items, [messages, workUnits])
  const value = useMemo<StandaloneSearch>(() => ({ items }), [items])
  return <StandaloneSearchContext.Provider value={value}>{children}</StandaloneSearchContext.Provider>
}

/** The controls + result readout (see SearchPanel for the split). */
function SearchPanelControls({ visible }: { visible: boolean }) {
  const query = useSearchQuery()
  const caseSensitive = useSearchCaseSensitive()
  const regex = useSearchRegex()
  const categories = useSearchCategories()
  const results = useSearchResults()
  const activeIndex = useSearchActiveIndex()
  const error = useSearchError()

  const inputRef = useRef<HTMLInputElement>(null)

  // Becoming visible hands focus to the query input so typing starts
  // immediately; leaving keeps whatever focus the user moved to.
  useEffect(() => {
    if (visible) inputRef.current?.focus()
  }, [visible])

  const api = useSessionSearchApi()
  // The fallback corpus — present only on a standalone mount (SearchPanel
  // wraps the controls in the runner exactly when the api is null).
  const standalone = useContext(StandaloneSearchContext)

  const run = useSearchStore((s) => s.run)

  const scrollToMatch = useChatScrollToMatch()

  const handleSearch = () => {
    if (api) {
      api.runNow()
      return
    }
    // Standalone mount: scan the runner's derived corpus directly.
    if (standalone) run(standalone.items)
  }

  /** Move the active match (browser-find wraparound) and reveal the row the
   *  newly active match belongs to. The scroll side is a no-op outside the
   *  transcript's ScrollProvider (nothing is on screen to reveal). */
  const handleNavigate = (delta: number) => {
    if (api) api.step(delta)
    else useSearchStore.getState().step(delta)
    const s = useSearchStore.getState()
    const key = s.results[s.activeIndex]?.itemKey
    if (key !== undefined) scrollToMatch?.(key)
  }

  const handleKeyDown = (e: React.KeyboardEvent<HTMLInputElement>) => {
    // An active IME composition (CJK input, dead keys): the keydown that
    // CONFIRMS the composition candidate also reports key === 'Enter' —
    // running the search on it would search mid-composition text and swallow
    // the confirmation (matches the chat-path convention in
    // FileTreeInlineInput / useChatEditor).
    if (e.nativeEvent.isComposing) return
    if (e.key === 'Enter') {
      e.preventDefault()
      // Browser-find convention: plain Enter (re)runs the search, Shift+Enter
      // walks BACKWARDS through the matches (the prev button's behavior —
      // handleNavigate pairs the step with the row's mark reveal).
      if (e.shiftKey) handleNavigate(-1)
      else handleSearch()
    } else if (e.key === 'Escape') {
      // Find-bar convention: Escape leaves search mode. The query survives
      // (the store's retention contract keeps the scratch input), so
      // re-entering the mode restores it.
      useInputModeStore.getState().setMode('chat')
    }
  }

  /** Patch search parameters and RE-RUN immediately. A checkbox parameter is
   *  a filter over the current result set, not a deferred one: `set` drops
   *  the previous run's output by contract (stale the moment any parameter
   *  changes), so the counter would sit at "0 results" for matches still on
   *  screen until the next Search press. This covers the flag checkboxes
   *  (Match case / Regular expression, via their onChange handlers) and the
   *  block-type filters (toggleType). Outside the transcript's provider tree
   *  the standalone fallback runs directly. */
  const setAndRerun = (patch: SearchParamsPatch): void => {
    const store = useSearchStore.getState()
    store.set(patch)
    if (api) api.runNow()
    else if (standalone) store.run(standalone.items)
  }

  /** Toggle one block-type category: the result set is stale the moment the
   *  inclusion set changes (the active match may have been filtered out;
   *  `run` resets the active index to the first remaining match). */
  const toggleType = (category: SearchCategory, on: boolean) => {
    const next = new Set(useSearchStore.getState().categories)
    if (on) next.add(category)
    else next.delete(category)
    setAndRerun({ categories: next })
  }

  const total = results.length
  const hasMatches = total > 0

  return (
    <div
      className="flex h-full flex-col gap-2 pr-8"
      data-testid="search-panel"
      aria-hidden={!visible}
    >
      {/* pr-8 reserves the right gutter for ChatEditorPane's absolutely
       *  positioned expand/collapse button (top-0 right-3 z-20 overlays this
       *  pane): the counter and the prev/next cluster sit at the first row's
       *  right end — exactly where the button renders — and must stay
       *  clickable. The chat editor reserves the same gutter (`pr-8` on its
       *  CodeMirror container). */}
      <div className="flex items-center gap-2 pt-1">
        <Search className="size-3.5 shrink-0 text-muted-foreground" aria-hidden />
        <input
          ref={inputRef}
          type="text"
          value={query}
          onChange={(e) => useSearchStore.getState().set({ query: e.target.value })}
          onKeyDown={handleKeyDown}
          placeholder="Search in conversation"
          aria-label="Search query"
          data-testid="search-input"
          className="h-7 min-w-0 flex-1 rounded-md border border-border bg-transparent px-2 text-sm placeholder:text-muted-foreground focus:outline-none focus:ring-1 focus:ring-ring"
        />
        <Button
          variant="outline"
          size="sm"
          onClick={handleSearch}
          className="shrink-0"
          data-testid="search-run"
        >
          Search
        </Button>
        <span className="shrink-0 text-xs text-muted-foreground tabular-nums" data-testid="search-results-count" role="status">
          {hasMatches ? `${activeIndex + 1} of ${total}` : `${total} results`}
        </span>
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={() => handleNavigate(-1)}
          disabled={!hasMatches}
          title="Previous match"
          aria-label="Previous match"
          data-testid="search-prev"
          className="text-muted-foreground hover:text-foreground"
        >
          <ChevronUp className="size-3.5" />
        </Button>
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={() => handleNavigate(1)}
          disabled={!hasMatches}
          title="Next match"
          aria-label="Next match"
          data-testid="search-next"
          className="text-muted-foreground hover:text-foreground"
        >
          <ChevronDown className="size-3.5" />
        </Button>
      </div>

      {error !== null && (
        <p className="text-xs text-destructive" role="alert" data-testid="search-error">
          {error.message}
        </p>
      )}

      {/* Match case / Regular expression — filters over the current result
       *  set like the block-type row below: toggling either re-runs the
       *  search immediately (see setAndRerun) instead of leaving the counter
       *  dark until the next Search press. */}
      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <label className="flex cursor-pointer items-center gap-1.5 select-none text-xs text-muted-foreground">
          <input
            type="checkbox"
            checked={caseSensitive}
            onChange={(e) => setAndRerun({ caseSensitive: e.target.checked })}
            className="h-3.5 w-3.5"
            aria-label="Match case"
            data-testid="search-match-case"
          />
          <span>Match case</span>
        </label>
        <label className="flex cursor-pointer items-center gap-1.5 select-none text-xs text-muted-foreground">
          <input
            type="checkbox"
            checked={regex}
            onChange={(e) => setAndRerun({ regex: e.target.checked })}
            className="h-3.5 w-3.5"
            aria-label="Regular expression"
            data-testid="search-regex"
          />
          <span>Regular expression</span>
        </label>
      </div>

      {/* Block-type filters — checking a category searches every block of
       *  that type, wherever it renders (main thread or inside collapsed
       *  work). Toggling re-runs immediately (see toggleType). */}
      <div
        className="flex flex-wrap items-center gap-x-4 gap-y-1"
        role="group"
        aria-label="Block types to search"
        data-testid="search-types"
      >
        <span className="select-none text-xs text-muted-foreground/70">Find in:</span>
        {TYPE_CHECKBOXES.map(({ category, label }) => (
          <label
            key={category}
            className="flex cursor-pointer items-center gap-1.5 select-none text-xs text-muted-foreground"
          >
            <input
              type="checkbox"
              checked={categories.has(category)}
              onChange={(e) => toggleType(category, e.target.checked)}
              className="h-3.5 w-3.5"
              aria-label={label}
              data-testid={`search-type-${category}`}
            />
            <span>{label}</span>
          </label>
        ))}
      </div>
    </div>
  )
}
