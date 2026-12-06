import React, { useMemo } from 'react'
import { AnsiUp } from 'ansi_up'
import type { ToolBodyProps } from '../toolCardRegistry'
import { TruncatedContent } from '../shared/TruncatedContent'
import { applySearchMarksToHtml } from '@/lib/htmlSearchMark'

const ansiConverter = new AnsiUp()
ansiConverter.use_classes = false

export const BashBody = React.memo(function BashBody({ result, status, resultHighlight, searchActive }: ToolBodyProps) {
  const html = useMemo(() => {
    if (!result) return ''
    return ansiConverter.ansi_to_html(result)
  }, [result])

  // Chat-search inline marks: the ANSI conversion owns the markup, so the
  // marks ride a DOM round-trip over the ansi_up output instead of a parse
  // pipeline (lib/htmlSearchMark.ts — same splitter/attributes as the markdown
  // and plain-text surfaces). Token null/malformed or zero occurrences on the
  // ANSI-stripped text returns the html unchanged.
  const markedHtml = useMemo(
    () => applySearchMarksToHtml(html, resultHighlight ?? null),
    [html, resultHighlight],
  )

  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Running...</span>
      </div>
    )
  }

  if (!result) return null

  const lines = result.split('\n')
  if (lines.length <= 20) {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        {/*
         * Safety contract for dangerouslySetInnerHTML:
         * 1. `result` originates from backend terminal stdout/stderr (not user HTML input)
         * 2. `ansi_up` is an allowlist-based converter that only produces <span style="...">
         *    elements — no arbitrary HTML tags, attributes, or scripts can appear in output
         * 3. No XSS injection vector exists because the transformation is ANSI→CSS-span only
         * 4. Chat-search marks (markedHtml) add ONLY self-generated
         *    <mark data-search-mark> wrappers via the detached-document
         *    round-trip in lib/htmlSearchMark.ts — no foreign content is
         *    introduced, and unmatched inputs return the ansi_up html as-is.
         */}
        <pre
          className="font-mono text-xs text-muted-foreground whitespace-pre-wrap break-all"
          dangerouslySetInnerHTML={{ __html: markedHtml }} // eslint-disable-line react/no-danger -- ansi_up allowlist output (ANSI to CSS span only) + self-generated search marks
        />
      </div>
    )
  }

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
      <TruncatedContent content={result} maxLines={20} highlight={resultHighlight ?? null} forceExpand={searchActive} />
    </div>
  )
})
