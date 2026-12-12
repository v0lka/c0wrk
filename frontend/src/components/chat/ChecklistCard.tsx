import { memo, useState } from 'react'
import { CheckSquare, Square, ListChecks, ChevronDown, ChevronRight } from 'lucide-react'
import { cn } from '@/lib/utils'
import { itemKeyOf } from '@/lib/chatSearch'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { useSearchRevealLatch } from '@/hooks/useSearchReveal'
import { SearchMarkText } from './SearchMarkText'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import type { DisplayItem } from '@/types/messages'

type ChecklistItem = Extract<DisplayItem, { kind: 'checklist' }>

export const ChecklistCard = memo(function ChecklistCard({ item }: { item: ChecklistItem }) {
  const completed = item.items.filter(i => i.checked).length
  const allDone = completed === item.items.length
  const [open, setOpen] = useState(true)
  const key = itemKeyOf(item)
  // Chat-search navigation latch (shared hook): a match inside a COLLAPSED
  // checklist is still counted by the corpus, but its mark cannot mount — the
  // `<ul>` rows unmount when the card folds. When the active match targets
  // this checklist, latch it open (component-local, ReflectionBlock-style:
  // the card owns its open state and deliberately stays out of
  // collapsibleRegistry — a registry entry would pull checklists into the
  // collapse-all sweep, which must only fold CollapsibleBlock-owned cards).
  // The header toggle dismisses the latch on collapse — without it the
  // enabled flip would re-fire the effect and instantly re-open the card.
  // gated: true — the local open state is latch-owned (not
  // registry-revealed), so it must fire only in search mode: the store
  // retention-keeps the last run while out of the mode, and an ungated latch
  // would re-open the card on a stale active match flipping (UserMessage /
  // ThoughtBlock do the same).
  const { dismiss } = useSearchRevealLatch(key, () => { setOpen(true) }, { enabled: !open, gated: true })

  return (
    <div
      className={cn(
        'rounded-md border px-3 py-2 group',
        allDone ? 'border-success/30 bg-success/5' : 'border-info/30 bg-info/5',
      )}
      data-checklist-step={item.stepId ?? undefined}
    >
      <button
        onClick={() => { if (open) dismiss(); setOpen(!open) }}
        className="flex items-center gap-1.5 w-full text-left text-xs font-medium text-muted-foreground hover:text-foreground transition-colors"
        title={open ? 'Collapse the checklist' : 'Expand the checklist'}
      >
        <span className="opacity-0 group-hover:opacity-100 transition-opacity inline-flex shrink-0">
          {open
            ? <ChevronDown className="h-3.5 w-3.5 text-muted-foreground" />
            : <ChevronRight className="h-3.5 w-3.5 text-muted-foreground" />}
        </span>
        <ListChecks className="h-3.5 w-3.5 shrink-0" />
        <span>Checklist</span>
        <span className="ml-auto text-muted-foreground/60">{completed}/{item.items.length}</span>
      </button>
      {open && (
        <ul className="mt-1.5 space-y-1">
          {item.items.map((todo, i) => (
            <li key={`${todo.text}-${i}`} className="flex items-center gap-2 text-xs text-muted-foreground">
              {todo.checked ? (
                <CheckSquare className="h-3.5 w-3.5 text-success shrink-0" />
              ) : (
                <Square className="h-3.5 w-3.5 text-muted-foreground shrink-0" />
              )}
              <span className={cn(todo.checked && 'line-through opacity-60')}>
                <ChecklistEntryText itemKey={key} index={i} text={todo.text} />
              </span>
            </li>
          ))}
        </ul>
      )}
    </div>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))

/** One checklist entry — the corpus field id is index-shaped (`items.${i}`),
 *  so the token derivation lives in a tiny child (hook-per-index). */
function ChecklistEntryText({ itemKey, index, text }: { itemKey: string; index: number; text: string }) {
  const highlight = useMarkdownSearchHighlight(itemKey, `items.${index}`)
  return <SearchMarkText text={text} token={highlight} />
}
