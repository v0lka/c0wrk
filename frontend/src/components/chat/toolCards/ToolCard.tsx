import React, { useCallback, useContext, useMemo, useState } from 'react'
import { Check, X, Loader2, AlertTriangle, AlertCircle, CircleStop } from 'lucide-react'
import { CollapsibleBlock } from '@/components/chat/CollapsibleBlock'
import { MainFlowContext } from '@/components/chat/MainFlowContext'
import { bookmarkKey } from '@/lib/bookmarks'
import { useSearchRevealLatch } from '@/hooks/useSearchReveal'
import { useSearchStore } from '@/stores/searchStore'
import { useMarkdownSearchHighlight } from '@/components/chat/SearchHighlightContext'
import { collapsibleRegistry } from '@/components/chat/collapsibleRegistry'
import type { DisplayItem } from '@/types/messages'
import { useAttachmentName } from '@/stores/attachmentsStore'
import { useSessionStore } from '@/stores/sessionStore'
import { interruptWait } from '@/api/chat'
import { Button } from '@/components/ui/button'
import { resolveSkillResourcePath } from '@/api/skills'
import { isInvalidCallError } from '@/types/events'
import { resolveCardConfig } from './toolCardRegistry'
import { baseToolName } from '@/lib/toolCardTitles'
import { shellCommandMarkdown } from './shared/shellCommand'
import { extractAttachmentId, extractFileLine, extractSkillName } from '@/lib/toolCardExtractors'
import { FileLink } from './shared/FileLink'
import { ImageThumbnail } from './shared/ImageThumbnail'
import { SearchMarkText } from '@/components/chat/SearchMarkText'
import { makeWorkspacePathResolver } from './shared/workspacePathResolver'
import { EllipsisHint } from './shared/EllipsisHint'
import { RequestBlock } from './shared/RequestBlock'

type ToolItem = Extract<DisplayItem, { kind: 'tool' }>

function StatusIcon({ status, errorKind }: { status: ToolItem['status']; errorKind?: ToolItem['errorKind'] }) {
  // `shrink-0` is required: inside a width-capped flex header the SVG is a flex
  // item, and for SVGs `min-width: auto` resolves to 0 (SVG has overflow:hidden),
  // so without `flex-shrink:0` the status glyph shrinks toward 0 the more the
  // title overflows — verified in headless Chromium (14px -> 7.77px without it).
  if (status === 'success') return <Check className="h-3.5 w-3.5 shrink-0 text-success" />
  // Error glyph distinction (ADR-137): a call rejected BEFORE the tool ran
  // (`error_kind: invalid_call` — schema/argument contract, gated tool) is a
  // fix-the-arguments problem, so it renders an exclamation circle instead of
  // the red X that means "the tool ran and failed". Same destructive tint,
  // same header, same body — only the glyph and its label differ. The gate is
  // the shared isInvalidCallError predicate (types/events) — the same
  // condition ToolCard's Request spoiler and the chat-search corpus key on.
  if (isInvalidCallError(status, errorKind)) {
    return <AlertCircle className="h-3.5 w-3.5 shrink-0 text-destructive" role="img" aria-label="Invalid tool call — fix the arguments" />
  }
  if (status === 'error') return <X className="h-3.5 w-3.5 shrink-0 text-destructive" role="img" aria-label="Tool call failed" />
  if (status === 'awaiting_confirmation') return <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-warning" />
  return <Loader2 className="h-3.5 w-3.5 shrink-0 text-muted-foreground animate-spin" />
}

/** Parse cached result header: "[Lines X-Y of Z from cached TOOL result | hash: H]" */
function parseCacheRange(result?: string): { start: number; end: number; total: number } | null {
  if (!result) return null
  const m = result.match(/^\[Lines (\d+)-(\d+) of (\d+) from cached/)
  if (!m) return null
  return { start: +m[1]!, end: +m[2]!, total: +m[3]! }
}

export const ToolCard = React.memo(function ToolCard({ item }: { item: ToolItem }) {
  const config = resolveCardConfig(item.toolName, item.source)

  // Interrupt-wait session scope: the card renders inside the ACTIVE
  // session's transcript (one ChatArea mount), so the store's active session
  // id IS this card's session. Primitive selector — no allocation, and a
  // null id (transient state) just keeps the button hidden.
  const activeSessionId = useSessionStore((s) => s.activeSessionId)
  // Optimistic disable flag: true from the click until the RPC answers
  // false (re-enable — see handleInterrupt) or the tool_result event flips
  // the card's status and unmounts the button with it.
  const [interrupting, setInterrupting] = useState(false)

  // Chat-search wiring. The card's body renders the 'args'/'result' corpus
  // fields as plain text, so the tokens flow down as props (SearchMarkText
  // marks the displayed text). The body is COLLAPSED by default — the match
  // the navigation points at is invisible until it mounts — so when this card
  // becomes the active match's owner, its collapsible is latched open through
  // the same registry the search navigation uses for turn-block reveals.
  // Latched (not force-bound): the card STAYS open after next/prev moves on,
  // like a user-expanded card, instead of snapping shut on every step.
  const itemKey = bookmarkKey(item)
  const resultHighlight = useMarkdownSearchHighlight(itemKey, 'result')
  const argsHighlight = useMarkdownSearchHighlight(itemKey, 'args')
  // The header title is a corpus field too ('headerTitle' — resolved by
  // lib/toolCardTitles, the same map that produces the `title` below), so a
  // match on e.g. `Read: SearchPanel.tsx` highlights the exact title text —
  // the verb prefix and badges stay chrome. The header is ALWAYS rendered
  // (body collapsed or not), so a header match needs no latch to mount.
  const titleHighlight = useMarkdownSearchHighlight(itemKey, 'headerTitle')
  // Navigation latch (the shared useSearchRevealLatch, gated like every
  // reveal latch): the store retention-keeps the last run after search mode
  // is left, so an ungated registry-open would self-expand a freshly
  // remounted card without any navigation. The gated `active` doubles as the
  // BODY-facing `searchActive` — the same visibility gate the bodies' local
  // reveal latches key on.
  const { active: searchActive } = useSearchRevealLatch(itemKey, () => {
    collapsibleRegistry.get(itemKey)?.(true)
  }, { gated: true })
  // Navigation stamp the body latches re-arm on: the store's activeIndex
  // changes on every next/prev step — including steps WITHIN this card,
  // where `searchActive` alone stays true and cannot see the navigation
  // (see ToolBodyProps.searchNavStamp).
  const searchNavStamp = useSearchStore((s) => s.activeIndex)


  // Detect cached tool (tool_result_read emitted as "original_tool (cached)")
  const isCached = item.toolName.endsWith(' (cached)')
  // Detect batched tool (batch sub-call emitted as "original_tool (batched)")
  const isBatched = item.toolName.endsWith(' (batched)')
  const cacheRange = useMemo(() => parseCacheRange(item.result), [item.result])

  // --- "Interrupt wait" header action ---
  // The wait-family cards (config.interruptible) park mid-task; while one
  // runs, the user can cut it short. The button is fail-closed on EVERY
  // gate: the config must declare the tool interruptible, the card must be
  // MAIN-FLOW (mainFlow comes from the renderer scope context —
  // MainFlowContext, provided by ChatMessageRenderer; false inside
  // subagent/plan_step blocks, whose waits belong to their own lifecycle,
  // not a user-ownable pause), the emission must not be a cached replay (a
  // `(cached)` card replays a settled call — it never runs; waits are
  // non-cacheable, so no cached wait card can occur — pure defense), the
  // status must still be 'running' and the session must be resolvable.
  // Batched cards are NOT excluded: the executor emits a batch sub-call's
  // tool_call event before dispatch and runs it on the request context
  // (executor_run.go, execCtx := ctx), which carries the same
  // WaitInterrupter as a plain call — a running batched wait parks live,
  // and the request-scoped interruptWait RPC (keyed on the session, not
  // the tool-call id) reaches it the same way. Any gate failed → no
  // button at all.
  const mainFlow = useContext(MainFlowContext)
  const canInterrupt = config.interruptible === true
    && mainFlow
    && !isCached
    && item.status === 'running'
    && activeSessionId !== null
  const handleInterrupt = useCallback(() => {
    if (activeSessionId === null || interrupting) return
    // Optimistic disable first — a second click must not stack a second RPC
    // while the first is in flight. A TRUE result keeps the button parked on
    // "Interrupting…": the tool_result event flips the card's status and the
    // button disappears with the card's flip. FALSE (nothing parked — the
    // wait settled first, or the session is no longer running) is a silent
    // no-op: re-enable, never surface an error; the card is exactly where it
    // was. The wrapper resolves false on transport failures too, so a broken
    // RPC degrades to the same quiet re-enable.
    setInterrupting(true)
    void interruptWait(activeSessionId).then((interrupted) => {
      if (!interrupted) setInterrupting(false)
    })
  }, [activeSessionId, interrupting])
  const interruptNode = canInterrupt ? (
    <Button
      type="button"
      variant="ghost"
      size="xs"
      className="h-5 gap-1 px-1.5 text-xs"
      disabled={interrupting}
      onClick={handleInterrupt}
      title="Interrupt the wait and let the agent continue now"
      aria-label="Interrupt wait"
      data-testid="interrupt-wait"
    >
      <CircleStop className="size-3" />
      {interrupting ? 'Interrupting…' : 'Interrupt wait'}
    </Button>
  ) : null

  // read_attachment: resolve the opaque attachment id to the original file
  // name so the card shows "Read: report.pdf" instead of "Read: att-42".
  // Cached/batched variants never apply (read_attachment is non-cacheable).
  // Prefer the persisted name (authoritative — baked into tool-call metadata
  // by the backend, so it survives restart); fall back to the in-memory cache
  // (useAttachmentName) for live calls whose event predates the backend
  // resolver. Falls back to the id (config.extractTitle) when neither resolves.
  const isReadAttachment = !isCached && !isBatched && item.toolName === 'read_attachment'
  const storeName = useAttachmentName(
    isReadAttachment ? extractAttachmentId(item.parsedArgs, item.args) : undefined,
  )
  const attachmentName = isReadAttachment ? (item.attachmentName ?? storeName) : undefined

  // Titles are extracted from the call's own args in EVERY variant: plain and
  // batched calls carry their args (a batch sub-call emits the sub-call's own
  // input), and cached calls (tool_result_read) carry the ORIGINAL tool's args
  // with the fragment window overlaid — the executor rewrites the emitted
  // event's name and args when the hash resolves. Sessions recorded before that
  // rewrite keep hash-only args; their cards fall back to the extractors'
  // generic placeholders ('file', 'URL', …), never to a bare tool name.
  const title = attachmentName ?? config.extractTitle(item.parsedArgs, item.args)
  const hint = config.extractHint?.(item.parsedArgs, item.args)
  const Icon = config.icon
  const Body = config.Body

  // Badges and the fragment-range note are shrink-0 + whitespace-nowrap: the
  // title span (EllipsisHint) carries min-w-0, so when the header row runs out
  // of room the TITLE is what truncates — the cached/batched banners stay
  // fully visible with no horizontal scrolling.
  // MCP badge names the server the tool came from: the MCP gateway registers
  // tools with the bare server name as their source, while the E2S loop emits
  // the `mcp:<server>` tag — normalize the prefix so the badge always reads
  // `MCP: <server>` (a source that normalizes away entirely keeps the bare
  // `MCP` badge).
  const mcpBadge = useMemo(() => {
    if (!item.source || item.source === 'core') return null
    const server = item.source.startsWith('mcp:') ? item.source.slice('mcp:'.length) : item.source
    return (
      <span className="text-xs font-medium bg-muted-foreground/15 text-foreground px-1.5 py-0.5 rounded shrink-0 whitespace-nowrap">
        {server ? `MCP: ${server}` : 'MCP'}
      </span>
    )
  }, [item.source])

  // Cached badge
  const cachedBadge = useMemo(() =>
    isCached
      ? <span className="text-xs font-medium bg-info/15 text-info px-1.5 py-0.5 rounded shrink-0 whitespace-nowrap">cached</span>
      : null
  , [isCached])

  // Batched badge
  const batchedBadge = useMemo(() =>
    isBatched
      ? <span className="text-xs font-medium bg-info/15 text-info px-1.5 py-0.5 rounded shrink-0 whitespace-nowrap">batched</span>
      : null
  , [isBatched])

  // File links need a path in the args: plain and batched calls carry their
  // own args, and cached calls carry the original tool's merged args. Older
  // persisted cached calls (hash-only args) resolve no path and render without
  // a link.
  // The emission-suffix strip is the shared lib/toolCardTitles baseToolName —
  // the same function the corpus's set gates key (lib/chatSearch), so the
  // card's body parser and the corpus can never disagree on the base tool.
  const baseTool = baseToolName(item.toolName)
  const isFileTool = ['write_file', 'edit_file', 'read_file', 'read_skill_resource',
    'create_directory', 'delete_file', 'delete_directory', 'list_directory'].includes(baseTool)
  const filePath = hint && isFileTool ? hint : undefined
  const fileLine = useMemo(
    () => (filePath ? extractFileLine(item.parsedArgs, item.args) : undefined),
    [filePath, item.parsedArgs, item.args],
  )

  // Every path is resolved against its TRUE base at click time before the
  // viewer opens (FileLink falls back to plain text when a resolver returns
  // null):
  //   - read_skill_resource: the skill's catalog directory, resolved by the
  //     backend through the SAME catalog scan + traversal guard the tool used
  //     (ResolveSkillResourcePath RPC). A missing skill name or a failed
  //     resolution renders the path as plain text.
  //   - workspace file tools: the chat workspace root — a relative arg joins
  //     the root, an absolute/drive/UNC path passes through normalized.
  //     Without a root (transient state) the raw path opens unchanged,
  //     matching the historical behavior. Bodies share the same resolver
  //     (makeWorkspacePathResolver) so result-entry links behave identically.
  const skillName = useMemo(
    () => (baseTool === 'read_skill_resource' ? extractSkillName(item.parsedArgs, item.args) : undefined),
    [baseTool, item.parsedArgs, item.args],
  )
  const linkResolve = useMemo(() => {
    if (!isFileTool) return undefined
    if (baseTool === 'read_skill_resource') {
      return (p: string) => (skillName ? resolveSkillResourcePath(skillName, p) : Promise.resolve(null))
    }
    return makeWorkspacePathResolver()
  }, [isFileTool, baseTool, skillName])

  // fullText mirrors the visible title so the tooltip reveals exactly what the
  // header shows (verb + value) rather than a bare hint. This matters when
  // extractHint omits the value (e.g. bash commands ≤60 chars where the
  // command IS the title): without this, fullText would fall back to a bare
  // hint that is undefined, and the tooltip would never appear.
  const fullText = filePath
    ? `${config.verb}: ${filePath}`
    : hint
      ? `${config.verb}: ${hint}`
      : title
        ? `${config.verb}: ${title}`
        : config.verb
  // Shell cards (bash_exec / posh_exec, incl. their cached/batched variants —
  // config resolution strips the suffixes) reveal the FULL command through the
  // project's custom ToolTip instead of a native title: a syntax-highlighted
  // code block in the tool's dialect, one top-level command per line (&&, ||,
  // |, ; split — see shared/shellCommand.ts). EllipsisHint arms it only when
  // the visible title actually overflows the header, and the portaled,
  // collision-aware, height-capped tooltip never truncates what it reveals.
  // `[&_pre]` classes: a long unbroken token (a hashed flag, a base64 blob)
  // must wrap instead of clipping at the tooltip's max width.
  const shellTooltip = useMemo(
    () => (config.shellDialect && title
      ? shellCommandMarkdown(title, config.shellDialect)
      : undefined),
    [config.shellDialect, title],
  )
  const titleNode = useMemo(() => (
    <EllipsisHint
      fullText={fullText}
      alwaysShow={Boolean(filePath)}
      tooltip={shellTooltip}
      tooltipClassName="[&_pre]:whitespace-pre-wrap [&_pre]:break-words"
      className="text-sm truncate"
    >
      {filePath ? (
        <>
          <span className="text-muted-foreground">{config.verb}: </span>
          <FileLink path={filePath} line={fileLine} label={<SearchMarkText text={title} token={titleHighlight} />} className="text-sm" nativeTitle={false} resolve={linkResolve} />
        </>
      ) : title ? (
        <>
          <span className="text-muted-foreground">{config.verb}: </span>
          <SearchMarkText text={title} token={titleHighlight} />
        </>
      ) : (
        <span className="text-muted-foreground">{config.verb}</span>
      )}
    </EllipsisHint>
  ), [config.verb, filePath, fileLine, title, titleHighlight, fullText, linkResolve, shellTooltip])

  const cacheRangeNode = useMemo(() => cacheRange ? (
    <span className="text-xs text-hljs-comment shrink-0 whitespace-nowrap">
      fragment: lines {cacheRange.start}–{cacheRange.end} of {cacheRange.total}
    </span>
  ) : null
  , [cacheRange])

  // Image thumbnails: when the paired tool_result carried per-image payloads
  // (an image read_file on a vision-capable model, an MCP image content), the
  // header renders one small chip per image from the backend-extracted 64px
  // data-URI thumbnail — never the full bytes. Over a file tool's path the
  // chip is clickable and opens the file in the viewer through the SAME
  // resolution contract as the title link (linkResolve); without a path
  // (MCP content, hash-only legacy cached args) it renders static. Old
  // payloads without the field — every session recorded before thumbnails
  // existed — leave this null and render exactly as before.
  const thumbNode = useMemo(() => {
    const images = item.images
    if (!images || images.length === 0) return null
    return (
      <span className="flex items-center gap-1 shrink-0" data-testid="tool-image-thumbnails">
        {images.map((img, i) => (
          <ImageThumbnail
            key={i}
            image={img}
            path={filePath}
            resolve={filePath ? linkResolve : undefined}
          />
        ))}
      </span>
    )
  }, [item.images, filePath, linkResolve])

  // Invalid-call request spoiler (ADR-137): an invalid_call result tells the
  // model its ARGUMENTS were wrong, so the card also shows WHAT it sent — a
  // collapsed-by-default RequestBlock above the body. The status guard is
  // the same precedence the error glyph pins (the success check wins): the
  // grouping only stamps `errorKind` on settled error rows, so the second
  // clause is the load-bearing one — judge denials, user denials and
  // execution failures keep the zero kind and render without the block.
  // Every tool kind gets the block uniformly — the body-less compact cards'
  // single-line rendering otherwise carries no trace of the request at all.
  const showRequest = isInvalidCallError(item.status, item.errorKind)

  // Body-less cards: single-line flat display (plus the request spoiler on
  // an invalid_call — the row alone would not carry it).
  if (!Body) {
    return (
      <>
        <div className="flex items-center gap-1.5 text-muted-foreground min-w-0">
          <StatusIcon status={item.status} errorKind={item.errorKind} />
          <Icon className={`h-3.5 w-3.5 shrink-0 ${item.status === 'error' ? 'text-destructive' : ''}`} />
          {titleNode}
          {cachedBadge}
          {batchedBadge}
          {mcpBadge}
          {cacheRangeNode}
          {thumbNode}
          {interruptNode}
        </div>
        {showRequest && (
          <RequestBlock
            args={item.args}
            parsedArgs={item.parsedArgs}
            highlight={argsHighlight}
            searchActive={searchActive}
            searchNavStamp={searchNavStamp}
          />
        )}
      </>
    )
  }

  // Cards with body: collapsible
  return (
    <CollapsibleBlock
      icon={<Icon className={`h-3.5 w-3.5 shrink-0 ${item.status === 'error' ? 'text-destructive' : ''}`} />}
      label={titleNode}
      statusIcon={<StatusIcon status={item.status} errorKind={item.errorKind} />}
      badge={<>{cachedBadge}{batchedBadge}{mcpBadge}</>}
      headerExtra={<>{cacheRangeNode}{thumbNode}</>}
      headerAction={interruptNode ?? undefined}
      revealId={itemKey}
    >
      {showRequest && (
        <RequestBlock
          args={item.args}
          parsedArgs={item.parsedArgs}
          highlight={argsHighlight}
          searchActive={searchActive}
          searchNavStamp={searchNavStamp}
        />
      )}
      <Body
        parsedArgs={item.parsedArgs}
        args={item.args}
        result={item.result}
        resultLen={item.resultLen}
        status={item.status}
        toolName={baseTool}
        resultHighlight={resultHighlight}
        argsHighlight={argsHighlight}
        searchActive={searchActive}
        searchNavStamp={searchNavStamp}
      />
    </CollapsibleBlock>
  )
})
