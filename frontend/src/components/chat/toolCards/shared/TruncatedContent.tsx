import { useEffect, useState } from 'react'
import { SearchMarkText } from '@/components/chat/SearchMarkText'

interface TruncatedContentProps {
  content: string
  maxLines?: number
  className?: string
  /**
   * Chat-search mark token for this content (see SearchMarkText) — null
   * renders plain text exactly as before.
   */
  highlight?: string | null
  /**
   * True while the owning card is the active search match's owner: the fold
   * is latched OPEN so the highlighted text is actually on screen. Latched
   * (not force-bound) — the body stays expanded after the navigation moves
   * on, like a user-expanded fold — until the user explicitly collapses it:
   * the "Show less" click clears the latch together with `expanded`, so the
   * button keeps working after a search navigation landed here.
   */
  forceExpand?: boolean
  /**
   * Navigation stamp (ToolBodyProps.searchNavStamp): re-arms the latch after
   * an explicit collapse when the next match lands in the SAME content —
   * `forceExpand` alone stays true across that within-card navigation and
   * cannot see it.
   */
  navStamp?: number
}

export function TruncatedContent({ content, maxLines = 20, className, highlight, forceExpand, navStamp }: TruncatedContentProps) {
  const [expanded, setExpanded] = useState(false)
  const [revealed, setRevealed] = useState(false)

  // Latch the fold open when search navigation lands on this card — the
  // active match must be visible, and Radix-adjacent truncation would hide it.
  // The navStamp dep re-arms the latch after an explicit "Show less": the
  // next landing in the same card (a navStamp step; forceExpand never
  // flipped) must reveal again.
  useEffect(() => {
    if (forceExpand) setRevealed(true)
  }, [forceExpand, navStamp])

  const isExpanded = expanded || revealed

  const lines = content.split('\n')
  const isLong = lines.length > maxLines
  const display = !isExpanded && isLong ? lines.slice(0, maxLines).join('\n') : content

  return (
    <div className={className}>
      <pre className="font-mono text-xs text-muted-foreground whitespace-pre-wrap break-all">
        <SearchMarkText text={display} token={highlight ?? null} />
        {!isExpanded && isLong && <span className="text-muted-foreground/50">...</span>}
      </pre>
      {isLong && (
        <button
          onClick={(e) => { e.stopPropagation(); setRevealed(false); setExpanded(!isExpanded) }}
          className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
          title={isExpanded ? 'Collapse the content' : `Show all ${lines.length} lines`}
        >
          {isExpanded ? 'Show less' : `Show all (${lines.length} lines)`}
        </button>
      )}
    </div>
  )
}
