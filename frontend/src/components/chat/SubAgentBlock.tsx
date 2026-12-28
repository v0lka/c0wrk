import { memo, useContext, useEffect, useMemo, useState } from 'react'
import { Bot, Loader2, CheckCircle2, XCircle, CirclePause, CircleSlash } from 'lucide-react'
import { cn } from '@/lib/utils'
import { areDisplayItemsEqual } from '@/lib/displayItemStability'
import { formatDuration } from '@/lib/formatters'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { MarkdownViewer } from '@/components/MarkdownViewer'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { ContextFillStatus } from '@/components/layout/ContextFillStatus'
import { DelegateModelBadge } from './DelegateModelBadge'
import { EllipsisHint } from './toolCards/shared/EllipsisHint'
import { SearchMarkText } from './SearchMarkText'
import { useCardSearchReveal } from './useCardSearchReveal'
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

  // --- Chat search wiring (shared hook with PlanStepBlock) ----------------
  // Inline-renderable corpus fields (failed error suffix, expanded-body
  // description + full error) carry the highlight tokens; the navigation
  // latch (inside the hook) expands the body when the active match lives
  // here, so a counted match can always mount its mark. The body-only copies
  // render ONLY while a search is active — without one they are duplicated
  // chrome (the description stays hover-tooltip-only, the truncated header
  // suffix stays the one error surface).
  const { itemKey, descriptionHighlight, errorHighlight, searchVisible } = useCardSearchReveal(item)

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
      {/* The suffix is the error's only surface while no search runs; while
          one does, the body carries the marked full copy — the suffix's own
          token mutes, so one counted match cannot light TWO active marks
          (the poll lands on the body copy, the intended surface). */}
      {status === 'failed' && error && (
        <span className="text-xs text-destructive truncate min-w-0" title={error}>
          — <SearchMarkText text={error} token={searchVisible ? null : errorHighlight} />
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
  ), [status, error, errorHighlight, searchVisible, model, stepContextFill, stepContextTokens, checklistTotal, checklistDone, accent, duration])

  return (
    <CollapsibleBlock
      icon={icon}
      label={label}
      open={isOpen}
      onOpenChange={(open) => setUserOverride(open)}
      statusIcon={statusIcon}
      revealId={itemKey}
      headerExtra={headerExtra}
    >
      <div className="mt-2 border-l-2 border-border rounded pl-3 py-2 space-y-3 min-w-0">
        {/* The delegate's description — hover-tooltip content when collapsed;
         * inline here ONLY while a search is active (the body mounted by the
         * user or by the search navigation latch). Without a search the copy
         * stays out — the tooltip remains the one description surface. */}
        {searchVisible && description && (
          <div className="text-sm text-muted-foreground min-w-0">
            <MarkdownViewer content={description} searchHighlight={descriptionHighlight} />
          </div>
        )}
        {/* The failed delegate's FULL error — rendered ONLY while a search is
         * active, so a search match counted in the clipped header suffix
         * always has a visible, marked copy once the body mounts (the header
         * suffix keeps its truncated one-line row in every mode). Plain text
         * through SearchMarkText — the 'error' corpus field is the raw
         * string (no markdown projection), so no markdown pipeline here. */}
        {searchVisible && status === 'failed' && error && (
          <div className="text-sm text-destructive min-w-0">
            <SearchMarkText text={error} token={errorHighlight} />
          </div>
        )}
        <ChatMessageRenderer items={children} bookmarkable={bookmarkable} mainFlow={false} />
      </div>
    </CollapsibleBlock>
  )
}, (prev, next) => prev.item === next.item || areDisplayItemsEqual(prev.item, next.item))
