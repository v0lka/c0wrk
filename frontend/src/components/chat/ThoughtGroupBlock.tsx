import { memo } from 'react'
import { BrainCircuit } from 'lucide-react'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { bookmarkKey } from '@/lib/bookmarks'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { itemKeyOf } from '@/lib/chatSearch'
import { useMarkdownSearchHighlight } from '@/components/chat/SearchHighlightContext'
import { Markdown } from '@/lib/markdownConfig'
import type { DisplayItem } from '@/types/messages'

type ThoughtGroupItem = Extract<DisplayItem, { kind: 'thought_group' }>

interface ThoughtGroupBlockProps {
  item: ThoughtGroupItem
}

interface ThoughtGroupEntryProps {
  /** Corpus itemKey of the owning thought_group (field ids hang off it). */
  itemKey: string
  content: string
  reasoning?: string
  /** Index of the thought inside the group — mirrors the corpus field ids
   *  (`thoughts.<i>` / `thoughts.<i>.reasoning`, lib/chatSearch.ts). */
  index: number
}

/** One thought of a group. A component of its own so the per-document search
 *  highlight hooks are called unconditionally (rules of hooks) while the
 *  parent maps over the group's thoughts. */
const ThoughtGroupEntry = memo(function ThoughtGroupEntry({
  itemKey,
  content,
  reasoning,
  index,
}: ThoughtGroupEntryProps) {
  const reasoningHighlight = useMarkdownSearchHighlight(itemKey, `thoughts.${index}.reasoning`)
  const contentHighlight = useMarkdownSearchHighlight(itemKey, `thoughts.${index}`)
  const hasReasoning = !!reasoning && reasoning.trim() !== ''
  return (
    <>
      {hasReasoning && (
        <Markdown content={reasoning!} compact searchHighlight={reasoningHighlight} />
      )}
      {content && content.trim() !== '' && (
        <div className={hasReasoning ? 'mt-1.5' : ''}>
          <Markdown content={content} compact searchHighlight={contentHighlight} />
        </div>
      )}
    </>
  )
})

export const ThoughtGroupBlock = memo(function ThoughtGroupBlock({ item }: ThoughtGroupBlockProps) {
  const itemKey = itemKeyOf(item)
  return (
    <CollapsibleBlock
      icon={<BrainCircuit className="h-3.5 w-3.5" />}
      label={`Reasoning (${item.thoughts.length})`}
      revealId={bookmarkKey(item)}
    >
      <div className="mt-2 pl-3 border-l-2 border-muted space-y-2 min-w-0">
        {item.thoughts.map((t, idx) => (
          <div
            key={t.reasoning || t.content ? `thought-${t.reasoning?.slice(0, 16) ?? t.content?.slice(0, 16)}-${idx}` : `thought-${idx}`}
          >
            <ThoughtGroupEntry itemKey={itemKey} content={t.content} reasoning={t.reasoning} index={idx} />
          </div>
        ))}
      </div>
    </CollapsibleBlock>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))
