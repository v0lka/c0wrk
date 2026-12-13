import React, { useContext } from 'react'
import type { DisplayItem } from '@/types/messages'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { itemKeyOf } from '@/lib/chatSearch'
import { MarkdownViewer } from '@/components/MarkdownViewer'
import { useMarkdownSearchHighlight } from '@/components/chat/SearchHighlightContext'
import { MessageFooter } from '@/components/chat/MessageFooter'
import { AnswerPresentationCard } from '@/components/chat/AnswerPresentationCard'
import { useAnswerPresentationTarget } from '@/components/chat/AnswerPresentationTargetContext'
import { BookmarkableContext } from '@/components/chat/BookmarkableContext'
import { isWebTransport } from '@/api/runtime'

interface AssistantMessageProps {
  item?: Extract<DisplayItem, { kind: 'assistant' }>
  content?: string
  isStreaming?: boolean
}

/**
 * Memoized so a message that did not change is not re-rendered (and its
 * Markdown not re-parsed) when a sibling message is appended or updated. The
 * comparator compares the item's stable payload (`item.message` identity) and
 * the plain `content`/`isStreaming` props instead of the item object identity,
 * which `groupMessages` rebuilds on every store change.
 *
 * Chat search: the highlight token is derived from the search context
 * (NOT a prop), so a search-state change re-renders only the consumers;
 * a message without matches in its content derives the same null token and
 * its memoized Markdown subtree bails out (identical element).
 */
export const AssistantMessage = React.memo(function AssistantMessage({
  item,
  content: rawContent,
  isStreaming,
}: AssistantMessageProps) {
  const text = rawContent ?? item?.message.content ?? ''
  const timestamp = item?.message.timestamp
  const formattedTime = timestamp
    ? new Date(timestamp).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })
    : undefined
  // The copy affordance is only relevant for finished messages that actually
  // carry answer text — not the in-progress streaming bubble.
  const canCopy = !isStreaming && text.trim().length > 0
  // Highlight the message content document ('content' corpus field of this
  // item). A streaming bubble has no corpus identity yet — never highlighted.
  const searchHighlight = useMarkdownSearchHighlight(item ? itemKeyOf(item) : null, 'content')

  // The presentation surface (ADR-154) renders ONLY on the FINAL assistant
  // message — the AnswerPresentationTargetContext match (provided by ChatArea
  // from the top-level item tree). Double-gated: the bookmarkable scope
  // excludes tooltip previews (they render the same items with
  // bookmarkable=false — a preview must never mount the artifact chrome), and
  // the web-transport check degrades the browser transport to the original
  // markdown (the sidecar serves static dist only — no artifact route in v1).
  // Store subscriptions live INSIDE AnswerPresentationCard, so non-final
  // assistant messages never re-render when the presentation state changes.
  const target = useAnswerPresentationTarget()
  const bookmarkable = useContext(BookmarkableContext)
  const isPresentationTarget =
    !isStreaming &&
    item != null &&
    target != null &&
    target.sessionId === item.message.sessionId &&
    target.finalAssistantId === item.message.id &&
    bookmarkable &&
    !isWebTransport()

  const markdown = <MarkdownViewer content={text} searchHighlight={searchHighlight} />

  return (
    <div className="group flex-1 min-w-0 overflow-hidden">
      {isPresentationTarget && item ? (
        <AnswerPresentationCard sessionId={item.message.sessionId} markdown={markdown} />
      ) : (
        markdown
      )}
      {isStreaming && (
        <span className="inline-block w-2 h-4 bg-primary ml-1 animate-pulse" />
      )}
      {!isStreaming && (
        <MessageFooter copyText={canCopy ? text : undefined} time={formattedTime} className="mt-1" />
      )}
    </div>
  )
}, assistantMessagePropsEqual)

function assistantMessagePropsEqual(
  prev: AssistantMessageProps,
  next: AssistantMessageProps,
): boolean {
  if (prev.isStreaming !== next.isStreaming) return false
  // Streaming bubbles carry `content` (not `item`); the finished bubble carries
  // `item`. Both are compared by value / stable message identity.
  if (prev.content !== next.content) return false
  if (prev.item === next.item) return true
  if (!prev.item || !next.item) return false
  return areDisplayItemsEqual(prev.item, next.item)
}
