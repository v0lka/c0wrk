import React, { useEffect, useState } from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { SearchMarkText } from '@/components/chat/SearchMarkText'
import { formatGenericArgs } from '@/lib/toolCardExtractors'

export const GenericBody = React.memo(function GenericBody({ args, parsedArgs, result, resultLen, resultHighlight, argsHighlight, searchActive, searchNavStamp }: ToolBodyProps) {
  const [showFull, setShowFull] = useState(false)
  // Search-reveal latch: when this card owns the active match, the fold opens
  // and stays open (the highlighted text must be on screen; snapping shut on
  // the next step would fight the user). The latch defers to an EXPLICIT user
  // collapse — the "Show less" click clears it together with showFull, so the
  // button keeps working after a search navigation landed here. The navStamp
  // dep re-arms it after that collapse: the next landing WITHIN this card
  // (searchActive itself stays true across next/prev here) must reveal again
  // (the useSearchReveal landing contract).
  const [revealed, setRevealed] = useState(false)
  useEffect(() => {
    if (searchActive) setRevealed(true)
  }, [searchActive, searchNavStamp])
  const expanded = showFull || revealed
  const MAX_PREVIEW = 200

  // The rendered args text — the shared `- key: value` projection
  // (lib/toolCardExtractors), which the chat-search corpus counts as this
  // card's 'args' field: one formatter on both sides, so a counted match
  // always exists in the displayed text.
  const formattedArgs = formatGenericArgs(args, parsedArgs)

  const isArgsLong = formattedArgs.length > MAX_PREVIEW || formattedArgs.includes('\n')
  const displayArgs = !expanded && isArgsLong ? formattedArgs.slice(0, MAX_PREVIEW) + '...' : formattedArgs
  const isResultLong = !!result && (result.length > MAX_PREVIEW || result.includes('\n'))
  const displayResult = result && !expanded && isResultLong ? result.slice(0, MAX_PREVIEW) + '...' : result

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 space-y-3 min-w-0">
      {formattedArgs && (
        <div>
          <span className="text-xs text-muted-foreground font-medium">Arguments</span>
          <pre className="mt-1 font-mono text-xs text-muted-foreground whitespace-pre-wrap break-all">
            <SearchMarkText text={displayArgs} token={argsHighlight ?? null} />
          </pre>
        </div>
      )}
      {result !== undefined && (
        <div>
          <div className="flex items-center gap-2">
            <span className="text-xs text-muted-foreground font-medium">Result</span>
            {resultLen !== undefined && resultLen > 500 && (
              <span className="text-xs text-muted-foreground/50 bg-muted/50 px-1.5 py-0.5 rounded">
                {resultLen >= 1000 ? (resultLen / 1000).toFixed(1).replace(/\.0$/, '') + 'K chars' : resultLen + ' chars'}
              </span>
            )}
          </div>
          <pre className="mt-1 font-mono text-xs text-muted-foreground whitespace-pre-wrap break-all">
            <SearchMarkText text={displayResult ?? ''} token={resultHighlight ?? null} />
          </pre>
        </div>
      )}
      {(isArgsLong || isResultLong) && (
        <button
          onClick={(e) => { e.stopPropagation(); setRevealed(false); setShowFull(!expanded) }}
          className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
          title={expanded ? 'Collapse the tool call details' : 'Expand the full tool call and result'}
        >
          {expanded ? 'Show less' : 'Show more'}
        </button>
      )}
    </div>
  )
})
