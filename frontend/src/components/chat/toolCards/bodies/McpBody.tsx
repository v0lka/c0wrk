import React from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { TruncatedContent } from '../shared/TruncatedContent'
import { prettyJsonOrRaw } from '@/lib/toolCardExtractors'

export const McpBody = React.memo(function McpBody({ result, status, resultHighlight, searchActive, searchNavStamp }: ToolBodyProps) {
  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Calling...</span>
      </div>
    )
  }

  if (!result) return null

  // Pretty-print JSON results for display through the SHARED formatter the
  // chat-search corpus counts with (lib/toolCardExtractors.prettyJsonOrRaw) —
  // a counted match must always exist in the rendered text across
  // pretty-format boundaries.
  const display = prettyJsonOrRaw(result)

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
      <TruncatedContent content={display} maxLines={20} highlight={resultHighlight ?? null} forceExpand={searchActive} navStamp={searchNavStamp} />
    </div>
  )
})
