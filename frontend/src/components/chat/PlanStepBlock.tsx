import { memo, useContext, useEffect, useMemo, useState } from 'react'
import { Loader2, CheckCircle2, XCircle, RefreshCw, Circle, CirclePause, CircleSlash } from 'lucide-react'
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

type PlanStepItem = Extract<DisplayItem, { kind: 'plan_step' }>
type ChecklistChild = Extract<DisplayItem, { kind: 'checklist' }>

interface PlanStepBlockProps {
  item: PlanStepItem
}

export const PlanStepBlock = memo(function PlanStepBlock({ item }: PlanStepBlockProps) {
  const { stepId, stepNum, title, description, status, duration, error, isRetry, model, children } = item
  // Plan groups are rebuilt per session switch, so the displayed steps always
  // belong to the active session. The nested lookup returns a primitive
  // (stable selector — no allocation).
  const activeSessionId = useSessionStore(s => s.activeSessionId)
  const bookmarkable = useContext(BookmarkableContext)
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

  // Collapsed by default; the user can expand it. Reset the override whenever
  // the status changes so a settled/failed step re-collapses to the default
  // closed state instead of staying open.
  const [userOverride, setUserOverride] = useState<boolean | null>(null)
  const isOpen = userOverride ?? false

  // Reset user override when status changes
  useEffect(() => { setUserOverride(null) }, [status])

  // --- Chat search wiring -------------------------------------------------
  // The step's inline-renderable corpus fields (title header line, failed
  // error suffix, expanded-body description) carry the highlight tokens; the
  // navigation latch expands the body when the active match lives here, so a
  // counted match can always mount its mark (the collapsed state renders no
  // body at all — Radix unmounts the content).
  const itemKey = bookmarkKey(item)
  const titleHighlight = useMarkdownSearchHighlight(itemKey, 'title')
  const descriptionHighlight = useMarkdownSearchHighlight(itemKey, 'description')
  const errorHighlight = useMarkdownSearchHighlight(itemKey, 'error')
  const isSearchActive = useSearchStore((s) => s.results[s.activeIndex]?.itemKey === itemKey)
  useEffect(() => {
    if (isSearchActive) collapsibleRegistry.get(itemKey)?.(true)
  }, [isSearchActive, itemKey])

  // Publish this card as the collapse-owner of its CHILDREN's anchor keys:
  // the corpus indexes nested rows (silent-mode autonomy audit rows, delegated
  // tools), and while the card body is collapsed Radix unmounts them — their
  // anchors are absent from the DOM and the scroll manager resolves them
  // through turnWorkOwners, opening this card via the registry under our own
  // revealId (== our bookmark key). The guarded unregister restores whatever
  // outer mapping (the folding TurnWorkBlock) the registration overwrote.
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

  const statusConfig = {
    running:   { border: 'border-info',         Icon: Loader2,      iconClass: 'text-info animate-spin', accent: 'info' },
    completed: { border: 'border-success',      Icon: CheckCircle2, iconClass: 'text-success', accent: 'success' },
    failed:    { border: 'border-destructive',  Icon: XCircle,      iconClass: 'text-destructive', accent: 'destructive' },
    paused:    { border: 'border-warning',      Icon: CirclePause,  iconClass: 'text-warning', accent: 'warning' },
    // Abandoned before it settled (crash/app exit) — applied by the session-load
    // work-unit reconciliation, never by a live event.
    interrupted: { border: 'border-border',     Icon: CircleSlash,  iconClass: 'text-muted-foreground', accent: 'muted' },
    pending:   { border: 'border-border',       Icon: Circle,       iconClass: 'text-muted-foreground', accent: 'muted' },
  } as const

  const cfg = statusConfig[status] ?? statusConfig.pending
  const borderColor = cfg.border
  const StatusIcon = cfg.Icon
  const iconClass = cfg.iconClass
  const accent = cfg.accent

  const fullDesc = description || title

  // The step's checklist progress, derived from its own children — a checklist
  // nested in a plan_step carries this step's stepId, and handleStepTodoUpdate
  // keeps exactly ONE per level (each update supersedes the previous one), so
  // the first (and only) checklist child is authoritative. useMemo keeps the
  // counts stable across renders whose item object is fresh but equal.
  const checklist = useMemo(
    () => children.find((c): c is ChecklistChild => c.kind === 'checklist'),
    [children],
  )
  const checklistDone = checklist ? checklist.items.filter(i => i.checked).length : 0
  const checklistTotal = checklist?.items.length ?? 0

  const headerExtra = useMemo(() => (
    <>
      {isRetry && <RefreshCw className="h-3 w-3 text-warning" />}
      {status === 'failed' && error && (
        <span className="text-xs text-destructive truncate min-w-0" title={error}>
          — <SearchMarkText text={error} token={errorHighlight} />
        </span>
      )}
      {status === 'interrupted' && (
        <span className="text-xs text-muted-foreground truncate min-w-0">— interrupted</span>
      )}
      {/* The delegated step's forced `model:` pin — rendered only when it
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
  ), [isRetry, status, error, errorHighlight, model, stepContextFill, stepContextTokens, checklistTotal, checklistDone, accent, duration])

  const icon = useMemo(() => (
    <StatusIcon className={cn('h-3.5 w-3.5 shrink-0', iconClass)} />
  ), [StatusIcon, iconClass])

  // Hint contract (the TurnWorkBlock header hints): the summary hint arms
  // ONLY when the visible "Step N: title" line actually overflows its
  // truncated span horizontally (EllipsisHint's scrollWidth gate +
  // ResizeObserver/hover re-measure) — a fitting title carries no hint at
  // all. The reveal is the step's full description markdown-rendered through
  // the project's custom ToolTip (StepTooltip → TooltipMarkdown) — portaled
  // to document.body, collision-aware, height-capped: nothing it reveals is
  // clipped by the chat column. No description → no hint at all (the bare
  // truncating span, unchanged from the always-gated-off StepTooltip).
  const label = useMemo(() => {
    const text = `Step ${stepNum}: ${title}`
    const titleNode = <SearchMarkText text={title} token={titleHighlight} />
    if (!description) {
      return (
        <span className="text-sm min-w-0 truncate">
          Step {stepNum}: {titleNode}
        </span>
      )
    }
    return (
      <EllipsisHint fullText={text} tooltip={fullDesc} className="text-sm truncate">
        Step {stepNum}: {titleNode}
      </EllipsisHint>
    )
  }, [fullDesc, description, stepNum, title, titleHighlight])

  return (
    <div data-step-id={stepId}>
      <CollapsibleBlock
        icon={icon}
        label={label}
        open={isOpen}
        onOpenChange={(open) => setUserOverride(open)}
        revealId={bookmarkKey(item)}
        headerExtra={headerExtra}
      >
        <div className={cn('mt-2 border-l-2 rounded pl-3 py-2 space-y-3 min-w-0', borderColor)}>
          {/* The step's description — hover-tooltip content when collapsed,
           * inline here when the body is mounted (expanded by the user or by
           * the search navigation latch). Markdown-rendered with the search
           * highlight token, so a description match always has a mark to
           * mount once the body exists. */}
          {description && (
            <div className="text-sm text-muted-foreground min-w-0">
              <MarkdownViewer content={description} searchHighlight={descriptionHighlight} />
            </div>
          )}
          <ChatMessageRenderer items={children} bookmarkable={bookmarkable} />
        </div>
      </CollapsibleBlock>
    </div>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))
