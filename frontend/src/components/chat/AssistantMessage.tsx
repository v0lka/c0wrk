import React, { useContext } from 'react'
import type { DisplayItem } from '@/types/messages'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { itemKeyOf } from '@/lib/chatSearch'
import { MarkdownViewer } from '@/components/MarkdownViewer'
import { useMarkdownSearchHighlight } from '@/components/chat/SearchHighlightContext'
import { MessageFooter } from '@/components/chat/MessageFooter'
import { AnswerPresentationCard } from '@/components/chat/AnswerPresentationCard'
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

  // The presentation controls (ADR-154, amended by ADR-156) render on
  // EVERY final assistant answer: the durable answer id (stamped on the
  // persisted final assistant row and delivered on task_complete for the
  // live one) is the key — a session's continuations each own one. Gated on
  // the finished message, the bookmarkable scope (tooltip previews never
  // mount the controls) and the desktop transport (the browser sidecar has
  // no artifact route). Store subscriptions live INSIDE the card, so
  // non-answer messages never re-render when the presentation state changes.
  const bookmarkable = useContext(BookmarkableContext)
  const answerId =
    item?.message.metadata && typeof item.message.metadata.answer_id === 'string'
      ? item.message.metadata.answer_id
      : ''
  const isPresentationTarget =
    !isStreaming &&
    item != null &&
    answerId !== '' &&
    bookmarkable &&
    !isWebTransport()

  const markdown = <MarkdownViewer content={text} searchHighlight={searchHighlight} />

  // The answer-presentation controls live in the message footer row, at the
  // same level as the copy control (to its right, after a vertical divider).
  const presentationControls =
    isPresentationTarget && item ? (
      <AnswerPresentationCard sessionId={item.message.sessionId} answerId={answerId} />
    ) : undefined

  return (
    <div className="group flex-1 min-w-0 overflow-hidden">
      {markdown}
      {isStreaming && (
        <span className="inline-block w-2 h-4 bg-primary ml-1 animate-pulse" />
      )}
      {!isStreaming && (
        <MessageFooter
          copyText={canCopy ? text : undefined}
          time={formattedTime}
          actions={presentationControls}
          className="mt-1"
        />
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
