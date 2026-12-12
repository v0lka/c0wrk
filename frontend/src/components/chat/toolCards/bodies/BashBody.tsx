import React, { useMemo } from 'react'
import { AnsiUp } from 'ansi_up'
import type { ToolBodyProps } from '../toolCardRegistry'
import { TruncatedContent } from '../shared/TruncatedContent'
import { applySearchMarksToHtml } from '@/lib/htmlSearchMark'
import { stripAnsiText } from '@/lib/ansiText'

const ansiConverter = new AnsiUp()
ansiConverter.use_classes = false

export const BashBody = React.memo(function BashBody({ result, status, resultHighlight, searchActive, searchNavStamp }: ToolBodyProps) {
  // The ANSI conversion + mark round-trip are consumed ONLY by the
  // short-finished branch (≤20 lines, dangerouslySetInnerHTML). The running
  // branch renders a static label and the >20-line branch renders the
  // ANSI-STRIPPED text through TruncatedContent (its own plain-text
  // marking), so the split and the DOM parse are gated to the branch that
  // renders them: every other render — including each search-navigation
  // step — skips the round-trip. Both finished branches display the SAME
  // stripped projection (the converter consumes the escape bytes; the long
  // branch strips them with the shared lib/ansiText.ts stripper), which is
  // also exactly what the corpus counts — every counted match exists on
  // screen.
  const lines = useMemo(() => {
    if (!result || status === 'running') return null
    const split = result.split('\n')
    return split.length <= 20 ? split : null
  }, [result, status])

  // Chat-search inline marks: the ANSI conversion owns the markup, so the
  // marks ride a DOM round-trip over the ansi_up output instead of a parse
  // pipeline (lib/htmlSearchMark.ts — same splitter/attributes as the markdown
  // and plain-text surfaces). Token null/malformed or zero occurrences on the
  // ANSI-stripped text returns the html unchanged — so with no active
  // highlight token at all the round-trip is a guaranteed identity and is
  // skipped entirely (the converter output is served directly).
  const markedHtml = useMemo(() => {
    if (!lines || !result) return ''
    const html = ansiConverter.ansi_to_html(result)
    if (resultHighlight == null) return html
    return applySearchMarksToHtml(html, resultHighlight)
  }, [lines, result, resultHighlight])

  // Stripped only for the >20-line branch that renders it (lines === null with
  // a finished result); short/running results never read it.
  const stripped = useMemo(
    () => (result && status !== 'running' && lines === null ? stripAnsiText(result) : ''),
    [result, status, lines],
  )

  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Running...</span>
      </div>
    )
  }

  if (!result) return null

  if (!lines) {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        {/* Stripped (not raw): the ≤20-line branch's DOM text is the
            ANSI-stripped projection too (the converter consumes the escape
            bytes), and the corpus counts the stripped text — rendering the
            raw bytes here would both show escape garbage and promise dead
            matches across escape boundaries. */}
        <TruncatedContent content={stripped} maxLines={20} highlight={resultHighlight ?? null} forceExpand={searchActive} navStamp={searchNavStamp} />
      </div>
    )
  }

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
})
