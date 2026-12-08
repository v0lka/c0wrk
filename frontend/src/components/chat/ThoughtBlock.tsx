import React, { useState } from 'react'
import { BrainCircuit } from 'lucide-react'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { bookmarkKey } from '@/lib/bookmarks'
import { itemKeyOf } from '@/lib/chatSearch'
import { useSearchRevealLatch } from '@/hooks/useSearchReveal'
import { useMarkdownSearchHighlight } from '@/components/chat/SearchHighlightContext'
import { Markdown } from '@/lib/markdownConfig'
import type { DisplayItem } from '@/types/messages'

type ThoughtItem = Extract<DisplayItem, { kind: 'thought' }>

const MAX_CHARS = 500

export const ThoughtBlock = React.memo(function ThoughtBlock({ item }: { item: ThoughtItem }) {
  const [showFull, setShowFull] = useState(false)

  const hasReasoning = !!item.reasoning && item.reasoning.trim() !== ''
  const isLong = hasReasoning && item.reasoning!.length > MAX_CHARS
  const displayReasoning = hasReasoning
    ? (!showFull && isLong ? item.reasoning!.slice(0, MAX_CHARS) + '...' : item.reasoning!)
    : ''

  // Search highlight per corpus field of this thought. While the reasoning
  // preview is TRUNCATED the rendered text no longer matches the corpus text
  // the match offsets were computed on — highlight only the full display.
  const itemKey = itemKeyOf(item)
  const reasoningHighlight = useMarkdownSearchHighlight(itemKey, 'reasoning')
  const contentHighlight = useMarkdownSearchHighlight(itemKey, 'content')
  const shownReasoningHighlight = isLong && !showFull ? null : reasoningHighlight
  // Navigation latch for the truncation fold (shared hook): the active match
  // inside a LONG reasoning sits beyond the 500-char preview, so next/prev
  // expands the full text here (latched — it stays open like a user click)
  // before the scroll waits for the mark to mount. Field-scoped (the content
  // field is always visible — only a reasoning match needs the fold open),
  // search-mode-gated (the store retains the last run while out of search),
  // and enabled only while the fold is actually hiding content. The collapse
  // button dismisses the latch (the explicit-collapse contract): without it,
  // the enabled flip of the collapse would re-fire the effect and instantly
  // re-open, welding the button shut while navigation sits on this match.
  // Rings/marks gate on the shared search-mode visibility flag, like every
  // other row annotation.
  const { dismiss } = useSearchRevealLatch(itemKey, () => { setShowFull(true) }, {
    fieldId: 'reasoning',
    gated: true,
    enabled: isLong && !showFull,
  })

  return (
    <div>
      {hasReasoning && (
        <CollapsibleBlock
          icon={<BrainCircuit className="h-3.5 w-3.5" />}
          label="Reasoning"
          revealId={bookmarkKey(item)}
        >
          <div className="mt-2 pl-3 border-l-2 border-muted min-w-0">
            <Markdown content={displayReasoning} compact searchHighlight={shownReasoningHighlight} />
            {isLong && (
              <button
                onClick={(e) => { e.stopPropagation(); if (showFull) dismiss(); setShowFull(!showFull) }}
                className="text-xs text-muted-foreground hover:text-foreground hover:bg-accent/50 rounded px-1 py-0.5 mt-1 transition-colors"
                title={showFull ? 'Show less of the reasoning' : 'Show the full reasoning'}
              >
                {showFull ? 'Show less' : 'Show more'}
              </button>
            )}
          </div>
        </CollapsibleBlock>
      )}
      {item.content && item.content.trim() !== '' && (
        <div className={hasReasoning ? 'mt-3' : ''}>
          <Markdown content={item.content} compact searchHighlight={contentHighlight} />
        </div>
      )}
    </div>
  )
})
