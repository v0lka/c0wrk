import type { ReactNode } from 'react'
import { CopyButton } from '@/components/chat/CopyButton'
import { cn } from '@/lib/utils'

interface MessageFooterProps {
  /** Text copied to the clipboard on click. Omit / blank to hide the control. */
  copyText?: string
  /** Pre-formatted timestamp string shown on the right. */
  time?: string
  /**
   * Extra message actions rendered inline to the RIGHT of the copy control,
   * separated from it by a vertical divider (the answer-presentation
   * Format / Reformat + View controls use this slot).
   */
  actions?: ReactNode
  className?: string
}

/**
 * MessageFooter — reserved-height row anchored to the bottom of a message.
 *
 * Left slot: copy-to-clipboard control, followed by the caller's `actions`
 * when present. The copy control, the vertical divider and the actions share
 * ONE hover-reveal wrapper (opacity only), so they appear and disappear
 * together. Right slot: message timestamp.
 *
 * The row always occupies its fixed height, so the controls' hover appearance
 * never animates the layout (no chat "jump"). The hover reveal relies on the
 * nearest ancestor carrying the Tailwind `group` class.
 */
export function MessageFooter({ copyText, time, actions, className }: MessageFooterProps) {
  const hasCopy = !!copyText && copyText.trim().length > 0
  const hasActions = actions !== undefined && actions !== null && actions !== false
  const hasLeftSlot = hasCopy || hasActions
  return (
    <div className={cn('flex h-6 w-full items-center', className)}>
      {hasLeftSlot && (
        <div
          className="flex min-w-0 items-center opacity-0 transition-opacity duration-150 group-hover:opacity-100"
          // The footer controls are self-contained actions: stop their
          // click/keydown from bubbling into ancestor handlers (e.g. the
          // pinned message's expand/collapse toggle) so acting never
          // collapses the message.
          onClick={(e) => e.stopPropagation()}
          onKeyDown={(e) => e.stopPropagation()}
        >
          {hasCopy && <CopyButton text={copyText} />}
          {hasActions && (
            <div className="flex min-w-0 items-center gap-1" data-testid="message-footer-actions">
              {actions}
            </div>
          )}
        </div>
      )}
      {time && <span className="ml-auto text-xs text-muted-foreground">{time}</span>}
    </div>
  )
}
