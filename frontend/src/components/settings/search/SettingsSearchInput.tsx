import { Search, X } from 'lucide-react'

import { Input } from '@/components/ui/input'

interface SettingsSearchInputProps {
  /** Live search-box text; the input is fully controlled by the modal. */
  query: string
  /** Fires on every keystroke with the raw input value (and on clear). */
  onChange: (query: string) => void
}

/**
 * The settings-nav search box: a compact input with a leading Search glyph
 * and a trailing clear button that only exists while the query is
 * non-empty. Width is pinned to the nav column's `w-44` so the box lines
 * up with the tab triggers below it instead of dictating the column width
 * (an auto-width input would size to its placeholder and stretch or pinch
 * the column).
 */
export function SettingsSearchInput({ query, onChange }: SettingsSearchInputProps) {
  return (
    <div className="relative w-44">
      <Search
        aria-hidden="true"
        className="pointer-events-none absolute top-1/2 left-2.5 size-3.5 -translate-y-1/2 text-muted-foreground"
      />
      <Input
        type="text"
        value={query}
        onChange={(event) => onChange(event.target.value)}
        placeholder="Search settings"
        aria-label="Search settings"
        className="h-8 pr-7 pl-8 text-xs"
      />
      {query !== '' && (
        <button
          type="button"
          title="Clear search"
          aria-label="Clear search"
          onClick={() => onChange('')}
          className="absolute top-1/2 right-2 -translate-y-1/2 rounded-xs text-muted-foreground transition-colors hover:text-foreground focus:outline-none"
        >
          <X className="size-3.5" />
        </button>
      )}
    </div>
  )
}
