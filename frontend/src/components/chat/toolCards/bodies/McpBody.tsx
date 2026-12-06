import React from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { TruncatedContent } from '../shared/TruncatedContent'

export const McpBody = React.memo(function McpBody({ result, status, resultHighlight, searchActive }: ToolBodyProps) {
  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Calling...</span>
      </div>
    )
  }

  if (!result) return null

  // Try to format as JSON
  let display = result
  try {
    const parsed = JSON.parse(result)
    display = JSON.stringify(parsed, null, 2)
  } catch { /* use raw */ }

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
      <TruncatedContent content={display} maxLines={20} highlight={resultHighlight ?? null} forceExpand={searchActive} />
    </div>
  )
})
