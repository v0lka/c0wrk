import { bookmarkKey } from '@/lib/bookmarks'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'
import { BookmarkStar } from './BookmarkStar'
import type { DisplayItem } from '@/types/messages'

/**
 * BookmarkableRow — a chat item's left gutter + content.
 *
 * The unbookmarked star's visibility is driven by the ChatHoverRegion
 * controller (single active bookmark across the whole chat). This row carries
 * `data-bookmark-id={bookmarkKey(item)}`, which the region resolves via
 * `closest('[data-bookmark-id]')` to reveal exactly the row under the pointer
 * and hide every other star. The `group` class is retained for other hover
 * revealers (e.g. the Copy/Save actions in MessageFooter), not for the star.
 *
 * Chat-search annotations (DELIBERATELY UNPAINTED — no CSS keys off these
 * attributes; the inline mark[data-search-mark] highlights are the only
 * visual cue, and they exist for the tests and the CDP verify rig):
 *  - `data-search-hit` — the item's key has ≥1 match in the last run
 *    (`countsByItem`; a match's itemKey IS the bookmarkKey — the same
 *    itemKeyOf formula, see lib/chatSearch.ts);
 *  - `data-search-active` — the currently navigated match (searchStore's
 *    `results[activeIndex]`, moved by the wrap-around `step`) belongs to
 *    this item; the scroll side reveals its block via scrollToMatch.
 *
 * Both read through per-row BOOLEAN selectors — a primitive snapshot keeps
 * each row out of React's re-render path unless its own hit/active state
 * flips (the React 19 useSyncExternalStore reference-stability contract).
 */
export function BookmarkableRow({ item, content }: { item: DisplayItem; content: React.ReactNode }) {
  const key = bookmarkKey(item)
  // Annotations only render while the input area is in search mode — leaving
  // the mode clears the marks AND the row attributes (the same visibility
  // gate the transcript's SearchHighlightContext provider applies in ChatArea).
  const searchVisible = useInputModeStore((s) => s.mode === 'search')
  const hasHit = useSearchStore((s) => s.countsByItem.has(key))
  const isActiveMatch = useSearchStore((s) => s.results[s.activeIndex]?.itemKey === key)
  const isSearchHit = searchVisible && hasHit
  const isSearchActive = searchVisible && isActiveMatch
  return (
    <div
      data-bookmark-id={key}
      data-search-hit={isSearchHit ? '' : undefined}
      data-search-active={isSearchActive ? '' : undefined}
      className="group relative flex items-start gap-2"
    >
      <div className="w-5 shrink-0 flex items-start">
        <BookmarkStar item={item} />
      </div>
      <div className="min-w-0 flex-1">{content}</div>
    </div>
  )
}
