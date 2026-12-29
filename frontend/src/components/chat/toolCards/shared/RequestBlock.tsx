import React, { useEffect, useState } from 'react'
import { ChevronRight } from 'lucide-react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { formatGenericArgs } from '@/lib/toolCardExtractors'
import { TruncatedContent } from './TruncatedContent'

interface RequestBlockProps {
  /** The call's raw args string (DisplayItem.args — the model's verbatim input). */
  args: string
  parsedArgs?: ToolBodyProps['parsedArgs']
  /** Chat-search mark token for the corpus 'args' field (null = plain text). */
  highlight?: string | null
  /** Card-scoped search latch (ToolCard's useSearchRevealLatch result). */
  searchActive?: boolean
  searchNavStamp?: number
}

/**
 * Character cap on the block's default display — the GenericBody
 * corpus-vs-display bound: the chat-search corpus counts the FULL projection
 * (chatSearch.ts pushes the same call's output for the 'args' field on
 * invalid_call cards), but the text mounted behind one spoiler click stays
 * bounded. The 20-line TruncatedContent fold only bites multi-key
 * projections; a single `- key: value` line can carry an entire
 * write_file/edit_file `content` or a raw-JSON batch payload, so the default
 * view slices to REQUEST_MAX_CHARS with an explicit truncation marker and
 * the full text mounts only through the deliberate reveal paths (the Show
 * all click, or a search landing latched open — the counted match may sit
 * beyond the cap and must never mount hidden).
 */
const REQUEST_MAX_CHARS = 4096

/**
 * The collapsed-by-default "Request" spoiler on an invalid_call tool card
 * (ADR-137 — the model must fix its arguments, so the card shows WHAT it
 * sent next to the error telling it WHY the call was rejected). Rendered by
 * ToolCard above the body for every tool kind, including the body-less
 * compact cards whose single line would otherwise carry no request at all.
 *
 * The displayed text is the shared `- key: value` projection
 * (lib/toolCardExtractors formatGenericArgs) — the SAME projection the
 * chat-search corpus counts for the card's 'args' field on exactly these
 * cards, so a counted match always exists in the mounted text; the raw
 * string is the fallback for args that do not parse (a malformed-JSON
 * rejection shows the model's bytes verbatim).
 */
export const RequestBlock = React.memo(function RequestBlock({ args, parsedArgs, highlight, searchActive, searchNavStamp }: RequestBlockProps) {
  const [open, setOpen] = useState(false)
  const [revealed, setRevealed] = useState(false)
  // The char-cap fold (GenericBody's showFull): the user's explicit reveal of
  // the full projection past REQUEST_MAX_CHARS.
  const [showFull, setShowFull] = useState(false)

  // Search-reveal latch (the GenericBody fold pattern): when the owning card
  // holds the active match the spoiler must open so the highlighted text is
  // on screen — the corpus counts this text on every invalid_call card,
  // collapsed or not. The navStamp dep re-arms the latch after an explicit
  // collapse (searchActive alone stays true across within-card navigation).
  // The SAME latch reveals the full projection past the char cap: the active
  // match may sit beyond the bounded default view, and a counted match must
  // never mount hidden.
  useEffect(() => {
    if (searchActive) setRevealed(true)
  }, [searchActive, searchNavStamp])

  const isOpen = open || revealed

  // The projection is the corpus's counted text (chatSearch.ts pushes the
  // same call's output for the 'args' field on invalid_call cards). No
  // displayable text — no spoiler (a call whose input carries nothing does
  // not get an empty disclosure).
  const formattedArgs = formatGenericArgs(args, parsedArgs)
  const isOverCharCap = formattedArgs.length > REQUEST_MAX_CHARS
  // The corpus-vs-display bound (GenericBody): the corpus counts the FULL
  // projection; the default view mounts a capped slice with an explicit
  // truncation marker, and the reveal paths (the Show all click below, or
  // the search latch above) mount the full text. Sticky after a landing —
  // like a user-expanded fold, until an explicit collapse clears it.
  const showFullText = isOpen && (showFull || revealed)
  const displayArgs = !showFullText && isOverCharCap
    ? formattedArgs.slice(0, REQUEST_MAX_CHARS) + '...'
    : formattedArgs
  if (!formattedArgs) return null

  return (
    <div className="mt-2 min-w-0" data-testid="tool-request-block">
      <button
        onClick={(e) => { e.stopPropagation(); setRevealed(false); setOpen(!isOpen); if (isOpen) setShowFull(false) }}
        aria-expanded={isOpen}
        className="flex items-center gap-1 text-xs text-muted-foreground hover:text-foreground transition-colors"
        title={isOpen ? 'Hide the model\u2019s tool call request' : 'Show the model\u2019s tool call request'}
      >
        <ChevronRight className={`h-3 w-3 shrink-0 transition-transform ${isOpen ? 'rotate-90' : ''}`} />
        <span>Request</span>
      </button>
      {isOpen && (
        <div className="mt-1 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
          {/* stopPropagation lives on the button only: the content region is
              not interactive and must not swallow the card's collapse clicks. */}
          <TruncatedContent
            content={displayArgs}
            maxLines={20}
            highlight={highlight ?? null}
            forceExpand={showFullText}
            navStamp={searchNavStamp}
          />
          {isOverCharCap && (
            <button
              onClick={(e) => { e.stopPropagation(); setRevealed(false); setShowFull(!showFullText) }}
              data-testid="tool-request-expand"
              className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
              title={showFullText ? 'Collapse back to the preview cap' : `Show the full request (${formattedArgs.length} chars)`}
            >
              {showFullText ? 'Show less' : 'Show all'}
            </button>
          )}
        </div>
      )}
    </div>
  )
})
