import React, { useEffect, useMemo, useState } from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { FileLink } from '../shared/FileLink'
import { SearchMarkText } from '@/components/chat/SearchMarkText'
import { useLineMarkOffsets } from '@/components/chat/useLineMarkOffsets'
import { extractToolPathArg, makeWorkspacePathResolver } from '../shared/workspacePathResolver'
import { lineResultDisplayLines } from '@/lib/lineResultTools'
import { parseListEntry } from '../shared/listDirEntry'

const MAX_ENTRIES = 20

export const ListDirBody = React.memo(function ListDirBody({ parsedArgs, args, result, status, resultHighlight, searchActive, searchNavStamp }: ToolBodyProps) {
  const [showAll, setShowAll] = useState(false)
  // Search-reveal latch (see SearchBody): entries beyond the fold open when
  // this card owns the active match. The latch defers to an EXPLICIT user
  // collapse — the "Show less" click clears it together with showAll — so
  // the button keeps working after a search navigation landed here.
  // Each entry line renders its inline marks through SearchMarkText with the
  // cumulative pre-line offset (useLineMarkOffsets).
  const [revealed, setRevealed] = useState(false)
  // The navStamp dep (the store's activeIndex) re-arms the latch after an
  // explicit "Show less": the next landing WITHIN this card — next/prev,
  // where searchActive itself stays true — must reveal again (the
  // useSearchReveal landing contract).
  useEffect(() => {
    if (searchActive) setRevealed(true)
  }, [searchActive, searchNavStamp])

  // Entry names are relative to the LISTED directory, so clicks resolve each
  // name against the call's own `path` argument (falling back to the chat
  // workspace root) before the viewer opens. Computed unconditionally — hooks
  // must not sit behind the early returns below.
  const listedDir = extractToolPathArg(parsedArgs, args)
  const resolveEntry = useMemo(
    () => makeWorkspacePathResolver(listedDir),
    [listedDir],
  )

  // Entry display lines, computed unconditionally (hooks above the early
  // returns) — the SAME shared splitter the corpus counts
  // (lib/lineResultTools): blank lines drop from the display exactly as
  // before, and a counted match is always a rendered line.
  const entries = useMemo(() => lineResultDisplayLines(result ?? ''), [result])
  const offsets = useLineMarkOffsets(resultHighlight ?? null, entries)

  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Listing...</span>
      </div>
    )
  }

  if (!result) return null

  const entriesExpanded = showAll || revealed
  const visible = entriesExpanded ? entries : entries.slice(0, MAX_ENTRIES)
  const hasMore = entries.length > MAX_ENTRIES

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0 space-y-0.5">
      {visible.map((entry, i) => {
        const parsed = parseListEntry(entry)
        if (!parsed || parsed.kind === 'dir') {
          // Directories and unparsed lines (truncation markers) carry no
          // link — the full raw line stays the display text.
          return (
            <div key={entry} className="text-xs truncate text-muted-foreground font-mono">
              <SearchMarkText text={entry} token={resultHighlight ?? null} activeOccurrenceOffset={offsets[i] ?? 0} />
            </div>
          )
        }
        // The kind/size columns stay part of the DISPLAY (the raw line) but
        // never leak into the link: the click opens exactly the entry name.
        return (
          <div key={entry} className="text-xs truncate">
            <FileLink
              path={parsed.name}
              label={<SearchMarkText text={entry} token={resultHighlight ?? null} activeOccurrenceOffset={offsets[i] ?? 0} />}
              resolve={resolveEntry}
            />
          </div>
        )
      })}
      {hasMore && (
        <button
          onClick={(e) => { e.stopPropagation(); setRevealed(false); setShowAll(!entriesExpanded) }}
          className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
          title={entriesExpanded ? 'Collapse the entry list' : `Show all ${entries.length} entries`}
        >
          {entriesExpanded ? 'Show less' : `Show all (${entries.length} entries)`}
        </button>
      )}
    </div>
  )
})
