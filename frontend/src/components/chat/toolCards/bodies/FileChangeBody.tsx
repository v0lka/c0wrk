import React, { useMemo } from 'react'
import type { ToolBodyProps } from '../toolCardRegistry'
import { FileLink } from '../shared/FileLink'
import { SearchMarkText } from '@/components/chat/SearchMarkText'
import { useLineMarkOffsets } from '@/components/chat/useLineMarkOffsets'
import { makeWorkspacePathResolver } from '../shared/workspacePathResolver'
import { DIFF_PREVIEW_MAX_LINES, diffPreviewLines, hasDiffMarkers } from '@/lib/diffPreview'

export const FileChangeBody = React.memo(function FileChangeBody({ result, status, parsedArgs, args, resultHighlight }: ToolBodyProps) {
  // The written file's path resolves like the card title's link: relative
  // args join the chat workspace root, absolute/drive/UNC paths pass through
  // normalized. Computed unconditionally — hooks stay above the early
  // returns.
  const resolvePath = useMemo(() => makeWorkspacePathResolver(), [])

  // The diff preview lines, computed unconditionally (hooks above the early
  // returns) — the same lib/diffPreview.ts slice the chat-search corpus
  // counts for a diff card, so a counted match is always displayed text.
  const diffLines = useMemo(() => diffPreviewLines(result ?? ''), [result])
  // Cumulative pre-line match counts translate the corpus field's global
  // active rank into each row's local one (see useLineMarkOffsets).
  const offsets = useLineMarkOffsets(resultHighlight ?? null, diffLines)

  if (status === 'running') {
    return (
      <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
        <span className="text-xs text-muted-foreground italic">Writing...</span>
      </div>
    )
  }

  if (status === 'error' && result) {
    return (
      <div className="mt-2 border-l-2 border-destructive/50 bg-muted/30 rounded p-3 min-w-0">
        <pre className="font-mono text-xs text-destructive whitespace-pre-wrap break-all">
          <SearchMarkText text={result} token={resultHighlight ?? null} />
        </pre>
      </div>
    )
  }

  // Check if result has diff markers
  const hasDiff = result && hasDiffMarkers(result)
  if (!hasDiff) {
    // No diff available — just show success
    const parsed = parsedArgs ?? tryParse(args)
    const path = (parsed?.path as string) || ''
    return (
      <div className="mt-2 border-l-2 border-success/30 bg-muted/30 rounded p-3 min-w-0 flex items-center gap-2">
        <span className="text-xs text-muted-foreground">File updated</span>
        {path && <FileLink path={path} className="text-xs" resolve={resolvePath} />}
      </div>
    )
  }

  // Render the diff preview: the EXACT lines lib/diffPreview.ts slices — the
  // same +/-/@@ subset the chat-search corpus counts, so a counted match is
  // always displayed text. Each row renders its own inline marks through
  // SearchMarkText with the cumulative pre-line offset, so the field's
  // global active rank lands on the right row. The "more lines" note counts
  // the RAW result lines past the preview cap.
  const rawLineCount = result!.split('\n').length

  return (
    <div className="mt-2 border-l-2 border-border bg-muted/30 rounded p-3 min-w-0">
      <pre className="font-mono text-xs whitespace-pre-wrap break-all">
        {diffLines.map((line, i) => {
          let cls = 'text-muted-foreground'
          if (line.startsWith('+') && !line.startsWith('+++')) cls = 'text-success'
          else if (line.startsWith('-') && !line.startsWith('---')) cls = 'text-destructive'
          else if (line.startsWith('@@')) cls = 'text-info'
          const key = `${line.slice(0, 60)}-${i}`
          return (
            <div key={key} className={cls}>
              <SearchMarkText text={line} token={resultHighlight ?? null} activeOccurrenceOffset={offsets[i] ?? 0} />
            </div>
          )
        })}
      </pre>
      {rawLineCount > DIFF_PREVIEW_MAX_LINES && (
        <span className="text-xs text-muted-foreground/50 mt-1 block">
          ...{rawLineCount - DIFF_PREVIEW_MAX_LINES} more lines
        </span>
      )}
    </div>
  )
})

function tryParse(s: string): Record<string, unknown> | undefined {
  try { return JSON.parse(s) } catch { return undefined }
}
