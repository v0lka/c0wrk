import React, { useEffect, useMemo, useState } from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { FileLink } from '../shared/FileLink'
import { SearchMarkText } from '@/components/chat/SearchMarkText'
import { useLineMarkOffsets } from '@/components/chat/useLineMarkOffsets'
import { extractToolPathArg, makeWorkspacePathResolver } from '../shared/workspacePathResolver'
import { lineResultDisplayLines } from '@/lib/lineResultTools'

const MAX_ENTRIES = 15

export const SearchBody = React.memo(function SearchBody({ toolName, parsedArgs, args, result, status, resultHighlight, searchActive, searchNavStamp }: ToolBodyProps) {
  const [showAll, setShowAll] = useState(false)
  // Search-reveal latch: entries beyond the MAX_ENTRIES fold are invisible —
  // when this card owns the active match the fold opens and stays open. The
  // latch defers to an EXPLICIT user collapse — the "Show less" click clears
  // it together with showAll (same contract as TruncatedContent/GenericBody),
  // so the button keeps working after a search navigation landed here.
  // Each entry line renders its inline marks through SearchMarkText with the
  // cumulative pre-line offset (useLineMarkOffsets); the painted row accent
  // (index.css [data-search-hit]/[data-search-active]) stays the row-level
  // cue on top of the token-level marks.
  const [revealed, setRevealed] = useState(false)
  // The navStamp dep (the store's activeIndex) re-arms the latch after an
  // explicit "Show less": the next landing WITHIN this card — next/prev,
  // where searchActive itself stays true — must reveal again (the
  // useSearchReveal landing contract).
  useEffect(() => {
    if (searchActive) setRevealed(true)
  }, [searchActive, searchNavStamp])

  // glob entries are relative to the SEARCH ROOT (the call's own `path`
  // argument); ripgrep emits absolute paths. The resolver joins the search
  // root for the relative shapes and normalizes absolutes in place.
  const searchDir = extractToolPathArg(parsedArgs, args)
  const resolvePath = useMemo(
    () => makeWorkspacePathResolver(searchDir),
    [searchDir],
  )

  // Entry display lines, computed unconditionally (hooks above the early
  // returns) — the SAME shared splitter the corpus counts
  // (lib/lineResultTools): non-blank lines, in order. parseEntries decorates
  // those lines with link paths; the display text stays the raw line.
  const displayLines = useMemo(() => lineResultDisplayLines(result ?? ''), [result])
  const entries = useMemo(() => (
    status === 'error'
      ? displayLines.map((line): Entry => ({ display: line }))
      : parseEntries(displayLines, toolName ?? '')
  ), [displayLines, status, toolName])
  // Stable array identity: useLineMarkOffsets memoizes per token+lines, so an
  // inline .map() here would re-scan every entry line on each render.
  const offsets = useLineMarkOffsets(resultHighlight ?? null, displayLines)

  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Searching...</span>
      </div>
    )
  }

  if (!result) return null

  const visible = (showAll || revealed) ? entries : entries.slice(0, MAX_ENTRIES)
  const hasMore = entries.length > MAX_ENTRIES
  const entriesExpanded = showAll || revealed

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0 space-y-0.5">
      {visible.map((entry, i) => (
        <div key={entry.display} className="text-xs truncate">
          {entry.path ? (
            <FileLink
              path={entry.path}
              line={entry.line}
              label={<SearchMarkText text={entry.display} token={resultHighlight ?? null} activeOccurrenceOffset={offsets[i] ?? 0} />}
              resolve={resolvePath}
            />
          ) : (
            <span className="text-muted-foreground font-mono">
              <SearchMarkText text={entry.display} token={resultHighlight ?? null} activeOccurrenceOffset={offsets[i] ?? 0} />
            </span>
          )}
        </div>
      ))}
      {hasMore && (
        <button
          onClick={(e) => { e.stopPropagation(); setRevealed(false); setShowAll(!entriesExpanded) }}
          className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
          title={entriesExpanded ? 'Collapse the result list' : `Show all ${entries.length} results`}
        >
          {entriesExpanded ? 'Show less' : `Show all (${entries.length} results)`}
        </button>
      )}
    </div>
  )
})

interface Entry { path?: string; line?: number; display: string }

function parseEntries(lines: readonly string[], toolName: string): Entry[] {
  // ripgrep format: path:line:content or path-line-content (context lines).
  // The tool resolves its search root to an absolute path before invoking
  // rg, so the paths arrive absolute; anything that does not match the
  // shape (the trailing "Found N matches…" summary, notice lines) renders
  // as plain text.
  if (toolName === 'ripgrep') {
    return lines.map(line => {
      const match = line.match(/^(.+?):(\d+)[:-](.*)$/)
      if (match) return { path: match[1]!, line: parseInt(match[2]!, 10), display: line }
      return { display: line }
    })
  }
  // glob format: one path per line, relative to the search root. A bounded
  // walk appends "warning: …" lines after a blank separator — never linked.
  // A trailing "/" marks a directory entry (the tool's marker for
  // type: dirs|all — the viewer reads files only), and the fixed
  // zero-match summary is not a path: both render plain.
  if (toolName === 'glob') {
    return lines.map(line => {
      if (line.startsWith('warning:') || line.endsWith('/') || line === 'no matching files found') {
        return { display: line }
      }
      return { path: line, display: line }
    })
  }
  // Unknown producers: keep the legacy heuristic — an absolute-looking line
  // is a bare path; anything else renders as plain text.
  return lines.map(line =>
    line.startsWith('/') || line.startsWith('./')
      ? { path: line.replace(/\/$/, ''), display: line }
      : { display: line },
  )
}
