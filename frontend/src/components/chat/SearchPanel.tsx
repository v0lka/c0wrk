import { useEffect, useMemo, useRef } from 'react'
import { ChevronDown, ChevronUp, Search } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { useSessionMessages, useSessionWorkUnits } from '@/stores/chatStore'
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
} from '@/stores/searchStore'
import { groupMessages } from '@/lib/chatUtils'
import { SEARCH_CATEGORIES, type SearchCategory } from '@/lib/chatSearch'
import type { DisplayItem } from '@/types/messages'

/** Stable empty corpus for the integrated path (the hook owns the items). */
const EMPTY_ITEMS: DisplayItem[] = []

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
 * State lives entirely in the transient searchStore (`useSearchStore`); this
 * component is only the controls + result readout. `set` patches the search
 * parameters without searching. The EXCEPTION is the block-type checkboxes:
 * they are filters, so toggling one patches the inclusion set AND re-runs
 * immediately (see `toggleType`). WHEN the other scans run is the
 * transcript-side coordination layer's job (hooks/useSessionSearch.ts,
 * mounted by ChatArea): this panel delegates to its api — `runNow` on the
 * Search button / Enter, `step` (+ a `scrollToMatch` reveal of the newly
 * active row) on prev/next — through SessionSearchContext. Outside the
 * transcript's provider tree (the placeholder branches: empty or sessionless
 * transcript) the context is null and the panel falls back to its own one-shot
 * derivation + store actions; searching an empty transcript there is a
 * zero-result no-op either way.
 *
 * Session switches are handled by the coordination layer (results drop,
 * query + flags survive); this panel no longer resets anything itself.
 */
export function SearchPanel({ sessionId, visible }: SearchPanelProps) {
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

  // Fallback corpus derivation — used ONLY outside the SessionSearchContext
  // (see the component docstring). Inside the transcript the coordination
  // hook owns the items; deriving them here too would duplicate the
  // grouping work on every store change.
  const api = useSessionSearchApi()
  const messages = useSessionMessages(sessionId)
  const workUnits = useSessionWorkUnits(sessionId)

  const run = useSearchStore((s) => s.run)

  const items = useMemo<DisplayItem[]>(
    () => (api ? EMPTY_ITEMS : groupMessages(messages, workUnits).items),
    [api, messages, workUnits],
  )

  const scrollToMatch = useChatScrollToMatch()

  const handleSearch = () => {
    if (api) {
      api.runNow()
      return
    }
    run(items)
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
    if (e.key === 'Enter') {
      e.preventDefault()
      handleSearch()
    }
  }

  /** Toggle one block-type category and RE-RUN immediately: a checkbox is a
   *  filter, not a search parameter — the result set is stale the moment the
   *  inclusion set changes (the active match may have been filtered out;
   *  `run` resets the active index to the first remaining match). Outside
   *  the transcript's provider tree the standalone fallback runs directly. */
  const toggleType = (category: SearchCategory, on: boolean) => {
    const store = useSearchStore.getState()
    const next = new Set(store.categories)
    if (on) next.add(category)
    else next.delete(category)
    store.set({ categories: next })
    if (api) api.runNow()
    else store.run(items)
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

      <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
        <label className="flex cursor-pointer items-center gap-1.5 select-none text-xs text-muted-foreground">
          <input
            type="checkbox"
            checked={caseSensitive}
            onChange={(e) => useSearchStore.getState().set({ caseSensitive: e.target.checked })}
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
            onChange={(e) => useSearchStore.getState().set({ regex: e.target.checked })}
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
