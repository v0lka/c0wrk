import { memo, useContext, useEffect, useMemo, useState } from 'react'
import { Bot, Loader2, CheckCircle2, XCircle, CirclePause, CircleSlash } from 'lucide-react'
import { cn } from '@/lib/utils'
import { bookmarkKey } from '@/lib/bookmarks'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { formatDuration } from '@/lib/formatters'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useSearchStore } from '@/stores/searchStore'
import { MarkdownViewer } from '@/components/MarkdownViewer'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { ContextFillStatus } from '@/components/layout/ContextFillStatus'
import { DelegateModelBadge } from './DelegateModelBadge'
import { EllipsisHint } from './toolCards/shared/EllipsisHint'
import { SearchMarkText } from './SearchMarkText'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import { collapsibleRegistry } from './collapsibleRegistry'
import { turnWorkOwners } from './turnWorkOwners'
import { ChatMessageRenderer } from './ChatMessageRenderer'
import { BookmarkableContext } from './BookmarkableContext'
import { StepChecklistProgress } from './StepChecklistProgress'
import type { DisplayItem } from '@/types/messages'

type SubAgentItem = Extract<DisplayItem, { kind: 'subagent' }>
type ChecklistChild = Extract<DisplayItem, { kind: 'checklist' }>

const statusConfig = {
  running:   { Icon: Loader2,      iconClass: 'text-info animate-spin', accent: 'info' },
  completed: { Icon: CheckCircle2, iconClass: 'text-success', accent: 'success' },
  failed:    { Icon: XCircle,      iconClass: 'text-destructive', accent: 'destructive' },
  paused:    { Icon: CirclePause,  iconClass: 'text-warning', accent: 'warning' },
  // Abandoned before it settled (crash/app exit) — applied by the session-load
  // work-unit reconciliation, never by a live event.
  interrupted: { Icon: CircleSlash, iconClass: 'text-muted-foreground', accent: 'muted' },
} as const

export const SubAgentBlock = memo(function SubAgentBlock({ item }: { item: SubAgentItem }) {
  const { stepId, description, status, duration, error, model, children } = item
  const bookmarkable = useContext(BookmarkableContext)
  // Plan groups are rebuilt per session switch, so the displayed steps always
  // belong to the active session. The nested lookup returns a primitive
  // (stable selector — no allocation).
  const activeSessionId = useSessionStore(s => s.activeSessionId)
  const stepContextFill = useChatStore(s => {
    const fills = activeSessionId ? s.stepContextFill[activeSessionId] : undefined
    return fills ? fills[stepId] : undefined
  })
  // Per-step token totals from the same step-scoped context_fill events —
  // feeds the reusable ContextFillStatus indicator its "N of M" tooltip. The
  // nested lookup returns the stored totals object (stable reference across
  // unrelated writes — stable selector, no allocation).
  const stepContextTokens = useChatStore(s => {
    const tokens = activeSessionId ? s.stepContextTokens[activeSessionId] : undefined
    return tokens ? tokens[stepId] : undefined
  })

  // Collapsed by default; user can expand. Auto-collapses again on status change.
  const [userOverride, setUserOverride] = useState<boolean | null>(null)
  const isOpen = userOverride ?? false
  useEffect(() => { setUserOverride(null) }, [status])

  // --- Chat search wiring -------------------------------------------------
  // Inline-renderable corpus fields (failed error suffix, expanded-body
  // description) carry the highlight tokens; the navigation latch expands the
  // body when the active match lives here, so a counted match can always
  // mount its mark.
  const itemKey = bookmarkKey(item)
  const descriptionHighlight = useMarkdownSearchHighlight(itemKey, 'description')
  const errorHighlight = useMarkdownSearchHighlight(itemKey, 'error')
  const isSearchActive = useSearchStore((s) => s.results[s.activeIndex]?.itemKey === itemKey)
  useEffect(() => {
    if (isSearchActive) collapsibleRegistry.get(itemKey)?.(true)
  }, [isSearchActive, itemKey])

  // Publish this card as the collapse-owner of its CHILDREN's anchor keys:
  // the corpus indexes nested rows (silent-mode autonomy audit rows, tool
  // cards under the delegate), and while the card body is collapsed Radix
  // unmounts them — their anchors are absent from the DOM and the scroll
  // manager resolves them through turnWorkOwners, opening this card via the
  // registry under our own revealId (== our bookmark key). The guarded
  // unregister restores whatever outer mapping (the folding TurnWorkBlock)
  // the registration overwrote.
  useEffect(() => {
    const keys: string[] = []
    for (const c of children) {
      keys.push(bookmarkKey(c))
      if (c.kind === 'plan_step' || c.kind === 'subagent') keys.push(c.stepId)
    }
    if (keys.length === 0) return
    for (const k of keys) turnWorkOwners.register(k, itemKey)
    return () => {
      for (const k of keys) turnWorkOwners.unregister(k, itemKey)
    }
  }, [children, itemKey])

  const cfg = statusConfig[status] ?? statusConfig.running
  const StatusIcon = cfg.Icon
  const iconClass = cfg.iconClass
  const accent = cfg.accent

  const statusIcon = useMemo(() => (
    <StatusIcon className={cn('h-3.5 w-3.5 shrink-0', iconClass)} />
  ), [StatusIcon, iconClass])

  const icon = useMemo(() => (
    <Bot className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
  ), [])

  // Hint contract (the TurnWorkBlock header hints): the delegate's summary
  // hint arms ONLY when the visible "Delegated: <id>" line actually overflows
  // its truncated span horizontally (EllipsisHint's scrollWidth gate +
  // ResizeObserver/hover re-measure) — a fitting line carries no hint at all.
  // The reveal is the delegate's description markdown-rendered through the
  // project's custom ToolTip (StepTooltip → TooltipMarkdown) — portaled,
  // collision-aware, height-capped: never clipped by the chat column.
  // No description → no hint at all (the bare truncating span, unchanged).
  const label = useMemo(() => {
    const text = `Delegated: ${stepId}`
    if (!description) {
      return <span className="text-sm min-w-0 truncate">{text}</span>
    }
    return (
      <EllipsisHint fullText={text} tooltip={description} className="text-sm truncate">
        {text}
      </EllipsisHint>
    )
  }, [description, stepId])

  // The delegate's checklist progress, derived from its own children — a
  // checklist nested under a subagent block carries this delegate's stepId,
  // and handleStepTodoUpdate keeps exactly ONE per level (each update
  // supersedes the previous one), so the first (and only) checklist child is
  // authoritative. useMemo keeps the counts stable across renders whose item
  // object is fresh but equal.
  const checklist = useMemo(
    () => children.find((c): c is ChecklistChild => c.kind === 'checklist'),
    [children],
  )
  const checklistDone = checklist ? checklist.items.filter(i => i.checked).length : 0
  const checklistTotal = checklist?.items.length ?? 0

  const headerExtra = useMemo(() => (
    <>
      {status === 'failed' && error && (
        <span className="text-xs text-destructive truncate min-w-0" title={error}>
          — <SearchMarkText text={error} token={errorHighlight} />
        </span>
      )}
      {status === 'interrupted' && (
        <span className="text-xs text-muted-foreground truncate min-w-0">— interrupted</span>
      )}
      {/* The delegate's forced `model:` override — rendered only when it
          differs from the conductor's session model (the DelegateModelBadge rule);
          absent = unchanged render. */}
      {model && <DelegateModelBadge model={model} />}
      {checklistTotal > 0 && (
        <StepChecklistProgress total={checklistTotal} completed={checklistDone} accent={accent} />
      )}
      {typeof stepContextFill === 'number' && (
        <span className="ml-2 inline-flex shrink-0">
          <ContextFillStatus
            percent={stepContextFill}
            usedTokens={stepContextTokens?.used_tokens}
            maxTokens={stepContextTokens?.max_tokens}
          />
        </span>
      )}
      {duration !== undefined && (
        <span className="ml-auto text-xs text-muted-foreground/50 bg-muted/50 px-1.5 py-0.5 rounded shrink-0">
          {formatDuration(duration)}
        </span>
      )}
    </>
  ), [status, error, errorHighlight, model, stepContextFill, stepContextTokens, checklistTotal, checklistDone, accent, duration])

  return (
    <CollapsibleBlock
      icon={icon}
      label={label}
      open={isOpen}
      onOpenChange={(open) => setUserOverride(open)}
      statusIcon={statusIcon}
      revealId={bookmarkKey(item)}
      headerExtra={headerExtra}
    >
      <div className="mt-2 border-l-2 border-border rounded pl-3 py-2 space-y-3 min-w-0">
        {/* The delegate's description — hover-tooltip content when collapsed,
         * inline here once the body is mounted (expanded by the user or by
         * the search navigation latch). */}
        {description && (
          <div className="text-sm text-muted-foreground min-w-0">
            <MarkdownViewer content={description} searchHighlight={descriptionHighlight} />
          </div>
        )}
        <ChatMessageRenderer items={children} bookmarkable={bookmarkable} />
      </div>
    </CollapsibleBlock>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))
