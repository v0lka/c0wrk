// Pure search matcher over the grouped chat transcript (DisplayItem tree).
//
// The chat search UI (find-in-conversation) needs two primitives:
//
//  1. A CORPUS — every searchable text of every DisplayItem, flattened into
//     ordered entries with a stable itemKey, the DisplayItem kind, an AREA
//     classification ('main' = always visible in the transcript;
//     'collapsed' = hidden inside a collapsible block) and a block-type
//     CATEGORY ('messages' | 'reasoning' | 'tools' | 'plans' | 'system')
//     the SearchPanel's checkboxes toggle in and out. The classification
//     mirrors the real rendering contract: turn-work items, thought blocks,
//     tool cards and step/subagent CHILDREN render inside collapsible
//     containers, while the pinned step/subagent headers, the final answer
//     (tail), user messages and pending-action panels stay visible.
//     The segmentation reuses `splitTurnWork` (lib/turnWork.ts) — the same
//     pure transform the transcript renders with — so a category filter here
//     can never drift from what the UI actually collapses.
//
//  2. `runSearch` — an ordered match scan over a corpus with literal and
//     regex modes, case sensitivity, a category inclusion filter, a
//     query-length limit and a match cap. It NEVER throws: every failure
//     (overlong query, invalid regex) comes back as a typed `SearchError`
//     so the store can surface it without try/catch plumbing.
//
// Pure data transform: no React, no stores, no mutation of the input.

import type { DisplayItem } from '@/types/messages'
import { getAskUserResolution, getMCPInputResolution, isResolved, parseAskUserQuestions } from '@/types/messages'
import { isAutonomyDecisionData, isInvalidCallError } from '@/types/events'
import { autonomyDecisionVerdictLine } from '@/lib/autonomyDecision'
import { goalPhaseLabel } from '@/lib/goalTransition'
import { capUntrustedText } from '@/lib/mcpInputSchema'
import { COMPACT_NO_BODY_TOOLS } from '@/lib/compactToolCards'
import { NO_ARGS_TEXT_TOOLS } from '@/lib/noArgsTextTools'
import { LINE_RESULT_TOOLS, lineResultDisplayLines } from '@/lib/lineResultTools'
import { DIFF_PREVIEW_TOOLS, diffPreviewLines, hasDiffMarkers } from '@/lib/diffPreview'
import { toolHeaderTitle, baseToolName } from '@/lib/toolCardTitles'
import { parseSegments, segmentMarkableText } from '@/lib/userMessageSegments'
import { formatToolConfirmArgs } from '@/lib/toolConfirmText'
import { prettyJsonOrRaw, formatGenericArgs } from '@/lib/toolCardExtractors'
import { splitTurnWork } from '@/lib/turnWork'
import { compileQuery, type SearchError } from './searchMatcher'
import { projectMarkdownText } from './markdownPlainText'
import { stripAnsiText } from './ansiText'

// The shared matcher engine (lib/searchMatcher.ts) is this module's public
// error/limit surface — re-exported so consumers keep importing them from
// here (the search API lives in chatSearch; the engine is an implementation
// detail).
export { MAX_QUERY_LENGTH } from './searchMatcher'
export type { SearchErrorCode, SearchError } from './searchMatcher'

// --- Public types ---

/** User-facing block-type groups a search can include. Every corpus entry
 *  belongs to exactly one category (derived from its DisplayItem kind, see
 *  `categoryOf`); the SearchPanel's checkboxes toggle whole categories in
 *  and out — wherever the blocks of that type live (main thread or inside
 *  collapsed work). */
export type SearchCategory = 'messages' | 'reasoning' | 'tools' | 'plans' | 'system'

/** All categories in checkbox-row order — also the default inclusion set
 *  (everything is searchable until the user unchecks a type). */
export const SEARCH_CATEGORIES: readonly SearchCategory[] = [
  'messages',
  'reasoning',
  'tools',
  'plans',
  'system',
]

/** The block-type group of a DisplayItem kind — EXHAUSTIVE over the union
 *  (a new kind fails the `never` check at the bottom at compile time).
 *
 *  - messages: user prompts + final assistant answers (the main thread).
 *  - reasoning: thought blocks and grouped thinking.
 *  - tools: tool cards (args + results).
 *  - plans: plan steps and subagent cards (their CHILDREN keep their own
 *    kind's category — a tool inside a subagent is still 'tools').
 *  - system: everything else — errors, service rows, autonomy decisions,
 *    reflections, memory reads, checklists, goal cards, plan reviews, the
 *    pending-action panels, and the field-free pings (classification must
 *    stay total even where the corpus has no text). */
export function categoryOf(kind: DisplayItem['kind']): SearchCategory {
  switch (kind) {
    case 'user':
    case 'assistant':
      return 'messages'
    case 'thought':
    case 'thought_group':
      return 'reasoning'
    case 'tool':
      return 'tools'
    case 'plan_step':
    case 'subagent':
      return 'plans'
    case 'tool_confirm':
    case 'ask_user':
    case 'mcp_input':
    case 'step_limit':
    case 'autonomy_decision':
    case 'resume_action':
    case 'error':
    case 'service':
    case 'reflection':
    case 'step_finish':
    case 'context_compaction':
    case 'memory_read':
    case 'checklist':
    case 'plan_review':
    case 'goal_proposal':
    case 'goal_verdict':
    case 'goal_phase':
    case 'goal_suggestion':
      return 'system'
  }
  // Compile-time exhaustiveness: after the total switch `kind` is `never`.
  const exhaustive: never = kind
  return exhaustive
}

/** Visibility class of a corpus entry (see module docstring). */
export type SearchArea = 'main' | 'collapsed'

/** One searchable text of a DisplayItem. `id` is a stable dotted path that
 *  mirrors the DisplayItem shape ('content', 'reasoning', 'title',
 *  'result', 'items.0', 'thoughts.2.reasoning', …) so the UI can locate the
 *  text node a match belongs to. */
export interface SearchField {
  id: string
  text: string
}

/** One flattened, searchable item of the transcript. Emitted for EVERY
 *  DisplayItem (even text-free kinds like step_finish) so corpus order is
 *  exactly the flattened tree order. */
export interface SearchCorpusEntry {
  /** Stable item identity: the DisplayItem's `id`, or its `message.id` for
   *  message-backed kinds. Duplicates (should not occur — ids derive from
   *  unique message ids) get a `#2`-style suffix. */
  itemKey: string
  kind: DisplayItem['kind']
  area: SearchArea
  /** Block-type group (see `categoryOf`) the SearchPanel checkboxes filter on. */
  category: SearchCategory
  fields: SearchField[]
}

/** A single match: half-open [start, end) range into the field's text. */
export interface SearchMatch {
  itemKey: string
  fieldId: string
  start: number
  end: number
}

export interface SearchOptions {
  caseSensitive?: boolean
  regex?: boolean
  /** Categories to include; omitted/undefined = every category. Entries of
   *  an excluded category are skipped before their text is scanned. */
  categories?: ReadonlySet<SearchCategory>
}

export type SearchOutcome =
  | {
      ok: true
      /** Matches in corpus (tree) order; within an item, field order, then
       *  by start offset. Capped at `MAX_MATCHES`. */
      matches: SearchMatch[]
      /** Match count per itemKey (over the returned matches only). */
      countsByItem: ReadonlyMap<string, number>
    }
  | { ok: false; error: SearchError }

/** Hard cap on returned matches — bounds the (linear-time) scan's output. */
export const MAX_MATCHES = 5000

// --- Item identity ---

/** Base itemKey of a DisplayItem: its own `id`, or the backing message's id
 *  for message-backed kinds (every kind of the union has one of the two). */
export function itemKeyOf(item: DisplayItem): string {
  return 'message' in item ? item.message.id : item.id
}

// --- Text extraction (exhaustive over DisplayItemKind) ---

function field(id: string, text: string): SearchField | null {
  return text.length > 0 ? { id, text } : null
}

/** Corpus text of a field the transcript renders through the Markdown
 *  component (user/assistant content, thought blocks, plan bodies,
 *  plan/subagent descriptions): the DOM-visible plain-text projection
 *  (lib/markdownPlainText.ts), not the raw source. Counting raw markdown
 *  would promise matches on SYNTAX — link URLs, image alt/src, emoji
 *  shortcodes, fence info strings — that no mark surface can ever
 *  highlight. */
function mdText(raw: string): string {
  return projectMarkdownText(raw)
}

/** Tools whose finished body renders the stdout through the ANSI converter
 *  (BashBody — the one corpus surface that arrives as markup): the DISPLAYED
 *  text of BOTH branches (the ≤20-line ANSI-converted HTML and the
 *  >20-line TruncatedContent plain text) is the ANSI-stripped projection
 *  (lib/ansiText.ts — the shared stripper), so their `result` corpus field
 *  counts the stripped text too — a match counted on raw escape bytes (an
 *  `\x1b[…m` sequence) could never light a mark. */
const ANSI_RESULT_TOOLS = new Set(['bash_exec', 'posh_exec'])


/** MemoBody / MemoryBody write-cards (update_checklist, declare_step_complete,
 *  store_fact): the finished body renders `result || <args payload>` — the
 *  payload EXTRACTED from the args JSON (MemoBody: `content`, then
 *  `todo_list`; MemoryBody: `content`) — so exactly one of the two texts can
 *  ever be on screen, and the raw args JSON never renders anywhere. Mirror
 *  the DIFF_PREVIEW_TOOLS status-aware pattern: when a result exists (the
 *  normal case — "Fact stored with keywords…", "Checklist updated: N/M
 *  done.") ONLY the result is corpus; the args-derived slice counts solely
 *  while the result is empty/absent (the same truthiness the bodies apply,
 *  `display = result || payload`), and never the raw JSON. */
const ARGS_PAYLOAD_TOOLS: ReadonlySet<string> = new Set([
  'store_fact', // MemoryBody (write op)
  'update_checklist', // MemoBody
  'declare_step_complete', // MemoBody
])

/** The args-derived payload slice MemoBody/MemoryBody display for a
 *  ARGS_PAYLOAD_TOOLS call — the same extraction the bodies apply
 *  (`parsedArgs ?? tryParse(args)`, then the first truthy string field),
 *  so the corpus text is byte-identical to the rendered fallback. Empty
 *  when the args carry no usable payload (the field is dropped then). */
function argsPayloadSlice(baseName: string, item: Extract<DisplayItem, { kind: 'tool' }>): string {
  let parsed = item.parsedArgs
  if (!parsed) {
    try {
      const value: unknown = JSON.parse(item.args)
      if (value && typeof value === 'object' && !Array.isArray(value)) parsed = value as Record<string, unknown>
    } catch { /* the bodies' tryParse yields undefined too */ }
  }
  if (!parsed) return ''
  const content = typeof parsed.content === 'string' ? parsed.content : ''
  // MemoryBody (store_fact): `result || parsed.content` — content only.
  if (baseName === 'store_fact') return content
  // MemoBody (update_checklist / declare_step_complete):
  // `result || parsed.content || parsed.todo_list`.
  const todoList = typeof parsed.todo_list === 'string' ? parsed.todo_list : ''
  return content || todoList
}

/** Joins the markable texts of a partitioned field's segments (the mixed
 *  /-ref user message renders ONE 'content' document as several
 *  SearchMarkText nodes, each matched against its own segment). The JOIN is
 *  not the straddle guard — a regex `.` (or a literal `\u0000` escape) CAN
 *  bridge the seam on the joined string — so `runSearch` scans each segment
 *  independently (`scanSegments` below) and rebases offsets into the joined
 *  field's coordinate space: no match can ever straddle a segment boundary
 *  in ANY mode, offsets line up with the per-node occurrence numbering
 *  (countMatches over the same segments), and every counted match lights up
 *  in exactly one node. A plain `\n` would NOT do as the separator — text
 *  segments carry newlines, so splitting on it could not recover the
 *  segments. (A query pasted with a verbatim NUL only ever matches nothing
 *  — segment-local scans never see the separator byte.) */
const SEARCH_FIELD_SEPARATOR = '\u0000'

/** Collects the non-empty text fields of one DisplayItem. Text-free kinds
 *  (step_finish, context_compaction) return []. Fields mirror what the
 *  renderer actually SHOWS inline (or reveals through its own collapsible) —
 *  a match must always be able to light up a mark where it was counted, so
 *  text that only ever reaches a hover tooltip (plan/subagent descriptions
 *  render in the expanded body instead) or chrome-replaced content
 *  (routing service rows) is not part of the corpus. */
export function extractFields(item: DisplayItem): SearchField[] {
  switch (item.kind) {
    case 'user': {
      // User content has TWO render paths (UserMessageContent): plain
      // markdown when the text parses without /-refs or @file refs, and a
      // MIXED path (verbatim text segments + ref/file chip labels in a
      // whitespace-pre-wrap span) when it does. The corpus counts what the
      // RENDERED path shows: the markdown projection for the plain path,
      // the segment-markable join (lib/userMessageSegments — the same
      // payloads the mixed path marks, chip labels normalized, '@' chrome
      // excluded) for the mixed path. Counting the projection for a mixed
      // message would promise matches on markdown syntax, emoji shortcodes
      // or `@path#L…` spellings that no mark surface of the mixed path can
      // ever light up.
      const segments = parseSegments(item.message.content)
      if (segments.some((s) => s.type !== 'text')) {
        return collect([['content', segments.map(segmentMarkableText).join(SEARCH_FIELD_SEPARATOR)]])
      }
      return collect([['content', mdText(item.message.content)]])
    }
    case 'assistant':
      // Message content renders through the Markdown component — scan the
      // DOM-visible projection (see mdText).
      return collect([['content', mdText(item.message.content)]])
    case 'error':
      // Error rows render the message as plain text (no markdown pipeline).
      return collect([['content', item.message.content]])
    case 'plan_review': {
      // The approval panel renders the plan body (message.content, markdown
      // with marks) ONLY while the review is pending with a request id.
      // Every resolved state (decision chips / Dismissed) collapses to a
      // one-line chip — and older resolved plan reviews may not render a
      // transcript row at all — so counting the plan text for those states
      // would promise matches nothing can ever light up.
      const md = item.message.metadata
      if (isResolved(md) || typeof md?.request_id !== 'string' || md.request_id.length === 0) return []
      // The pending panel also renders the runtime error line (a plain
      // markable <p>, same as goal_proposal) when the RPC failed.
      return collect([
        ['content', mdText(item.message.content)],
        ['error', typeof md?.error === 'string' ? md.error : ''],
      ])
    }
    // Pending-action panels: each kind carries renderer-parity fields — a
    // counted match must always land on a mark the panel can show (see each
    // case below). The panels are ACTION_KINDS in lib/turnWork: splitTurnWork
    // lifts them OUT of the work collapsible into the always-mounted tail, so
    // a match in them never needs a latch to become visible.
    case 'tool_confirm': {
      // ToolConfirmation parity: a settled card (decided chip OR the stale
      // dismissed chip) renders ONLY the tool name; the pending card adds the
      // security-gate reason and the pretty-printed args JSON. Args enter the
      // corpus ONE FIELD PER RENDERED LINE (ArgLine renders one SearchMarkText
      // per line; 1 field ↔ 1 markable node keeps active ranks aligned), via
      // the same formatter the card renders through (lib/toolConfirmText).
      const md = item.message.metadata
      const tool = typeof md?.tool === 'string' ? md.tool : ''
      if (isResolved(md)) return collect([['tool', tool]])
      return collect([
        ['tool', tool],
        ['reason', typeof md?.reasoning === 'string' ? md.reasoning.trim() : ''],
        ...formatToolConfirmArgs(typeof md?.args === 'string' ? md.args : undefined)
          .split('\n')
          .map((line, i) => [`args.${i}`, line] as const),
      ])
    }
    case 'ask_user': {
      // AskUserPanel parity: the pending panel renders each question, option
      // label and option description (one SearchMarkText each); the resolved
      // chip renders the persisted answer string — the questions vanish at
      // that point, so counting them for a resolved card would promise dead
      // matches.
      const md = item.message.metadata
      const answer = getAskUserResolution(md)
      if (answer !== null) return collect([['answer', answer]])
      return collect(
        parseAskUserQuestions(md).flatMap((q, qi) => [
          [`questions.${qi}.question`, q.question] as const,
          ...q.options.flatMap((o, oi) => [
            [`questions.${qi}.options.${oi}.label`, o.label] as const,
            [`questions.${qi}.options.${oi}.description`, o.description ?? ''] as const,
          ]),
        ]),
      )
    }
    case 'mcp_input': {
      // MCPInputPanel parity (ADR-151, the ask_user discipline): the pending
      // card renders the server's question as capped plain text through
      // FieldMarkedText → `message` counts exactly the SAME capUntrustedText
      // slice the node displays (the " (truncated)" suffix stays chrome).
      // The settled ACCEPT card renders the persisted answer capped at 400
      // chars the same way → `answer`; decline/cancel/neutral (a stale card
      // reconciled without a decision) collapse to static chips → no fields.
      // The server name renders on every card but stays chrome (short
      // backend metadata, never a mark target in the other HITL panels);
      // the typed form's labels/descriptions and the raw-JSON textarea are
      // INPUTS (no mark pipeline can light up inside a controlled input);
      // the requested-schema <pre> renders only behind a collapsed <details>
      // the navigation never opens (no marks inside → never a landing
      // target), so all three stay out — counting them would promise marks
      // nothing can light.
      const md = item.message.metadata
      const decision = getMCPInputResolution(md)
      if (decision === 'accept') {
        const answer = typeof md?.answer === 'string' ? md.answer : ''
        return collect([['answer', capUntrustedText(answer, 400)]])
      }
      if (decision !== null || md?.resolved === true) return []
      const message = typeof md?.message === 'string' ? md.message : ''
      return collect([['message', capUntrustedText(message)]])
    }
    case 'step_limit': {
      // StepLimitPrompt parity: settled cards are static decision chips; the
      // pending prompt shows the circuit-breaker reason text (its no-reason
      // fallback is a static numeric template — chrome, not corpus).
      const md = item.message.metadata
      if (isResolved(md)) return []
      return collect([['reason', typeof md?.reason === 'string' ? md.reason : '']])
    }
    case 'resume_action': {
      // ResumeActionPanel parity: settled chips are static and the stale
      // dismissed state renders NOTHING; only the pending failure banner
      // shows the message content.
      if (isResolved(item.message.metadata)) return []
      return collect([['content', item.message.content]])
    }
    case 'goal_proposal': {
      // GoalProposalPanel parity: the condition/verify drafts live in TEXTAREA
      // values — controlled inputs have no DOM text nodes, so no mark pipeline
      // can light up inside them (same class as the chat input) and they stay
      // out of the corpus. The pending panel's runtime error line is a plain
      // markable <p>; settled cards are static chips or the live goal-store
      // verdict (not message-derived — outside the corpus's reach).
      const md = item.message.metadata
      if (isResolved(md) || typeof md?.request_id !== 'string' || md.request_id.length === 0) return []
      return collect([['error', typeof md?.error === 'string' ? md.error : '']])
    }
    case 'autonomy_decision': {
      // A well-formed payload renders METADATA fields (verdict line + audit
      // rows); message.content is shown only on the malformed fallback —
      // counting it for a well-formed card would promise a mark the renderer
      // can never show.
      if (!isAutonomyDecisionData(item.message.metadata)) {
        return collect([['content', item.message.content]])
      }
      return collect([
        ['verdictLine', autonomyDecisionVerdictLine(item.message.metadata)],
        ['mode', item.message.metadata.mode ?? ''],
        ['policy', item.message.metadata.policy ?? ''],
        ['reason', item.message.metadata.reason ?? ''],
        ['justification', item.message.metadata.justification ?? ''],
      ])
    }
    case 'service':
      // Fully-populated routing rows render their metadata chrome (the
      // domain/complexity labels), not content — exactly the renderer's
      // isRouting predicate (ServiceMessage: variant 'routing' AND a truthy
      // metadata.domain AND a truthy metadata.complexity). A DEGRADED
      // routing line (either field missing) falls back to the plain content
      // text through SearchMarkText — its content is corpus like any other
      // variant's.
      if (item.variant === 'routing' && item.metadata?.domain && item.metadata?.complexity) return []
      return collect([['content', item.content]])
    case 'goal_suggestion': {
      // GoalSuggestionPanel parity: the reason line renders only on the PENDING
      // card — every resolved state (accepted/declined/dismissed) collapses to
      // a static chip, and a pending item without a request id renders nothing
      // at all. Counting the reason there would promise a mark the card can
      // never show (same gate as goal_proposal above).
      const md = item.message.metadata
      if (isResolved(md) || typeof md?.request_id !== 'string' || md.request_id.length === 0) return []
      // The pending panel also renders the runtime error line (a plain
      // markable <p>, same shape as goal_proposal's slice) when the accept /
      // decline RPC failed.
      return collect([
        ['reason', item.reason],
        ['error', typeof md?.error === 'string' ? md.error : ''],
      ])
    }
    case 'goal_verdict':
      // The card shows `reason || content` (the same fallback the renderer
      // applies) — never both, so a counted field is always the shown field.
      if (item.reason.length > 0) return collect([['reason', item.reason]])
      return collect([['content', item.message.content]])
    case 'goal_phase':
      // The marker renders exactly goalPhaseLabel's output through
      // SearchMarkText (field id 'label') — the message content is the
      // persister's payload JSON on the reload path and never renders.
      return collect([['label', goalPhaseLabel(item)]])
    case 'thought':
      // Field order = render order (ThoughtBlock): the Reasoning collapsible
      // renders ABOVE the content markdown, so in-row next/prev navigation
      // visits matches top-down — reasoning first, content second.
      return collect([
        ['reasoning', mdText(item.reasoning ?? '')],
        ['content', mdText(item.content)],
      ])
    case 'thought_group':
      return item.thoughts.flatMap((t, i) =>
        collect([
          [`thoughts.${i}.reasoning`, mdText(t.reasoning ?? '')],
          [`thoughts.${i}`, mdText(t.content)],
        ]),
      )
    case 'tool': {
      // The header renders `verb: title` — the title is the arg-extracted
      // value (or a read_attachment's persisted name) and REAL rendered text,
      // marked in place through SearchMarkText in ToolCard's titleNode, so it
      // is corpus ('headerTitle', resolved by lib/toolCardTitles — the same
      // map the card renders through). The verb, the icons and the MCP badge
      // stay chrome. The raw toolName never renders in the header, so it is
      // not a corpus field.
      // The set gates key the SUFFIX-STRIPPED base name (lib/toolCardTitles
      // baseToolName — the SAME function ToolCard keys): ` (cached)`/
      // ` (batched)` are emission variants of the same call rendered through
      // the ORIGINAL tool's config, so a raw-name gate test would let
      // `write_file (cached)` bypass the diff gate and count its
      // never-rendered args/result. toolHeaderTitle keeps the raw name —
      // its resolver strips the same suffixes through the same function.
      const baseName = baseToolName(item.toolName)
      // Invalid-call request spoiler: an invalid_call card renders the
      // model's own arguments (the shared formatGenericArgs projection) in
      // the collapsed-by-default Request block (ADR-137 — search navigation
      // latches it open, so a counted match always mounts). The corpus
      // counts that text here on EXACTLY the same condition the card keys,
      // overriding every per-body args gate below: bash/file/search/listing/
      // fetch bodies, MCP cards and the compact no-body cards all display
      // the projection on an invalid_call, so their args are no longer
      // never-rendered. The gate is the shared isInvalidCallError predicate
      // (types/events) — the same single-sourced condition behind the card's
      // exclamation glyph and its Request spoiler, so the three consumers
      // cannot drift.
      const showRequestArgs = isInvalidCallError(item.status, item.errorKind)
      // COMPACT no-body cards (delegate, declare_plan, …) render ONLY that
      // header title — headerTitle still enters the corpus for them, while
      // their never-rendered args/result stay out entirely (counting those
      // would promise a mark the card can never show).
      if (COMPACT_NO_BODY_TOOLS.has(baseName)) {
        const fields: Array<readonly [id: string, text: string]> = [
          ['headerTitle', toolHeaderTitle(item)],
        ]
        if (showRequestArgs) fields.push(['args', formatGenericArgs(item.args, item.parsedArgs)])
        return collect(fields)
      }
      // Write/edit cards render a FILTERED diff preview of the result —
      // +/-/@@ lines only, capped (lib/diffPreview.ts, the same slice the
      // card draws) — and never the args JSON (only the title-path link).
      // The corpus counts exactly the displayed slice, per status: the error
      // card prints the FULL result through SearchMarkText; success /
      // awaiting-confirmation cards print the preview when hunk headers are
      // present and collapse to static "File updated" chrome otherwise;
      // running renders no text at all. The preview rows render ONE mark
      // node per line (useLineMarkOffsets), so the slice enters the corpus
      // SEGMENT-PARTITIONED (join on SEARCH_FIELD_SEPARATOR — see
      // LINE_RESULT_TOOLS below): runSearch scans segment-locally, so a
      // regex cannot count a cross-row match no single row could highlight.
      if (DIFF_PREVIEW_TOOLS.has(baseName)) {
        const fields: Array<readonly [id: string, text: string]> = [
          ['headerTitle', toolHeaderTitle(item)],
        ]
        const result = item.result ?? ''
        if (item.status === 'error') {
          if (result.length > 0) fields.push(['result', result])
        } else if (item.status !== 'running' && hasDiffMarkers(result)) {
          fields.push(['result', diffPreviewLines(result).join(SEARCH_FIELD_SEPARATOR)])
        }
        if (showRequestArgs) fields.push(['args', formatGenericArgs(item.args, item.parsedArgs)])
        return collect(fields)
      }
      // MemoBody / MemoryBody write-cards (see ARGS_PAYLOAD_TOOLS): the body
      // shows `result || <args payload>` — count exactly the shown text under
      // the SAME field id the body's highlight token carries ('result' with a
      // result on screen, 'args' for the payload fallback), and never the
      // raw args JSON.
      if (ARGS_PAYLOAD_TOOLS.has(baseName)) {
        const fields: Array<readonly [id: string, text: string]> = [
          ['headerTitle', toolHeaderTitle(item)],
        ]
        const result = item.result ?? ''
        if (item.status === 'running') {
          // The body renders only its "Processing…"/"Accessing memory…"
          // chrome while running — no payload, no result.
        } else if (result.length > 0) {
          fields.push(['result', result])
        } else {
          fields.push(['args', argsPayloadSlice(baseName, item)])
        }
        // An invalid_call rejection always carries a non-empty result (the
        // rendered rejection text), so the payload fallback above and this
        // projection push never fire together — the 'args' field id stays
        // single per card (1 field ↔ 1 markable node).
        if (showRequestArgs) fields.push(['args', formatGenericArgs(item.args, item.parsedArgs)])
        return collect(fields)
      }
      // Entry-listing bodies (lib/lineResultTools.ts — the shared splitter):
      // SearchBody (glob / ripgrep / semantic_search / web_search) and
      // ListDirBody (list_directory) render the result ONE LINE PER NODE and
      // DROP blank lines from the display, so the corpus counts exactly the
      // display lines (lineResultDisplayLines — the SAME function both
      // bodies' entries memos run), SEGMENT-PARTITIONED: runSearch's
      // scanSegments keeps every match inside one line, so a regex (`\n`,
      // `[\s\S]`) cannot count a cross-row match that no per-line
      // SearchMarkText node could ever highlight. Their args JSON never
      // renders (the header hint is chrome), so args stay out entirely.
      if (LINE_RESULT_TOOLS.has(baseName)) {
        const fields: Array<readonly [id: string, text: string]> = [
          ['headerTitle', toolHeaderTitle(item)],
        ]
        if (item.status !== 'running') {
          const displayLines = lineResultDisplayLines(item.result ?? '')
          if (displayLines.length > 0) fields.push(['result', displayLines.join(SEARCH_FIELD_SEPARATOR)])
        }
        if (showRequestArgs) fields.push(['args', formatGenericArgs(item.args, item.parsedArgs)])
        return collect(fields)
      }
      // Body cards whose body never renders the args JSON (ANSI/file/search/
      // listing/fetch bodies show only the result; see lib/noArgsTextTools)
      // and MCP-backed cards (arbitrary tool names, McpBody shows only the
      // result) keep their args out of the corpus — the raw JSON never
      // reaches the DOM, so counting it would promise an unmarkable match.
      const isMcp = typeof item.source === 'string' && item.source.length > 0 && item.source !== 'core'
      const fields: Array<readonly [id: string, text: string]> = [
        ['headerTitle', toolHeaderTitle(item)],
      ]
      // Everything else renders through GenericBody, whose args display is
      // the shared `- key: value` projection (formatGenericArgs —
      // lib/toolCardExtractors, the prettyJsonOrRaw pattern): the corpus
      // counts exactly that projection, never the raw JSON (a match on JSON
      // syntax does not exist in the projected display, and vice versa).
      // An invalid_call card shows the SAME projection in its Request block
      // regardless of the body config (and McpBody's result-only rendering),
      // so the projection condition merges with the per-body gate — one
      // 'args' field either way.
      if (showRequestArgs || (!NO_ARGS_TEXT_TOOLS.has(baseName) && !isMcp)) fields.push(['args', formatGenericArgs(item.args, item.parsedArgs)])
      // Status-symmetric with the branches above: a running card renders
      // chrome only ("Processing…", "Writing…"), so it holds NO result
      // field — the result arrives with the tool_result event, never while
      // status is running. Today's events never carry one mid-flight (and
      // field() drops the empty string anyway); the guard keeps the corpus
      // honest if result streaming ever lands.
      if (item.status !== 'running') {
        const result = item.result ?? ''
        // The counted result text must be the DISPLAYED text: an MCP card
        // renders the pretty-printed JSON (the shared prettyJsonOrRaw —
        // lib/toolCardExtractors), so the corpus counts exactly that
        // projection, never the raw compact string (a match on one side of a
        // pretty-format boundary does not exist on the other).
        let resultText = result
        if (isMcp) {
          resultText = prettyJsonOrRaw(result)
        } else if (ANSI_RESULT_TOOLS.has(baseName)) {
          resultText = stripAnsiText(result)
        }
        fields.push(['result', resultText])
      }
      return collect(fields)
    }
    case 'plan_step':
      return collect([
        ['title', item.title],
        // The description renders in the expanded body through the Markdown
        // component (the collapsed state keeps it hover-tooltip-only, but
        // the navigation latch expands the body before looking for the
        // mark — a counted match can mount).
        ['description', mdText(item.description ?? '')],
        ['error', item.status === 'failed' ? (item.error ?? '') : ''],
      ])
    case 'subagent':
      // No 'title' field: the delegate header renders `Delegated: <stepId>`,
      // never the title — counting it would promise an unmarkable match.
      // The description renders through the Markdown component (see mdText).
      return collect([
        ['description', mdText(item.description ?? '')],
        ['error', item.status === 'failed' ? (item.error ?? '') : ''],
      ])
    case 'reflection':
      // Field order = render order (ReflectionBlock): hypotheses render
      // between actionPlan and reasoning, so next/prev walks the card
      // top-to-bottom.
      return collect([
        ['summary', item.summary],
        ['suggestedAction', item.suggestedAction],
        ['rootCause', item.rootCause],
        ['failureAnalysis', item.failureAnalysis],
        ['actionPlan', item.actionPlan],
        ...item.hypotheses.map((h, i) => [`hypotheses.${i}`, h] as const),
        ['reasoning', item.reasoning],
      ])
    case 'memory_read':
      return collect([['content', item.content]])
    case 'checklist':
      return item.items.flatMap((ci, i) => collect([[`items.${i}`, ci.text]]))
    case 'step_finish':
    case 'context_compaction':
      return []
  }
  // Compile-time exhaustiveness: after the total switch `item` is `never`
  // (noImplicitReturns already rejects a missing case; this names it).
  const exhaustive: never = item
  return exhaustive
}

function collect(specs: ReadonlyArray<readonly [id: string, text: string]>): SearchField[] {
  const out: SearchField[] = []
  for (const [id, text] of specs) {
    const f = field(id, text)
    if (f) out.push(f)
  }
  return out
}

// --- Corpus construction ---

/** Splits the transcript into turns: each turn STARTS at a 'user' item; the
 *  items before the first user message form their own (preamble) turn. */
function splitIntoTurns(items: readonly DisplayItem[]): DisplayItem[][] {
  const turns: DisplayItem[][] = []
  let start = 0
  for (let i = 1; i < items.length; i++) {
    if (items[i]!.kind === 'user') {
      turns.push(items.slice(start, i))
      start = i
    }
  }
  turns.push(items.slice(start))
  return turns
}

/** Flattens the DisplayItem tree into ordered corpus entries.
 *
 *  Order = rendered stream order: per turn, the leading user message(s),
 *  then splitTurnWork's segments (work block first, pinned steps after —
 *  the same order the transcript renders them in), then the tail. Children
 *  of plan_step / subagent blocks follow their parent and are always
 *  'collapsed' (they render inside the parent's collapsible container). */
export function buildSearchCorpus(items: readonly DisplayItem[]): SearchCorpusEntry[] {
  const entries: SearchCorpusEntry[] = []
  const seen = new Set<string>()
  for (const turn of splitIntoTurns(items)) {
    // Leading 'user' items are turn anchors — splitTurnWork classifies only
    // what comes AFTER them (region/tail), so emit them here as main-area
    // entries (user messages are always visible).
    let head = 0
    while (head < turn.length && turn[head]!.kind === 'user') {
      emit(turn[head]!, 'main', entries, seen)
      head++
    }
    const { segments, tail } = splitTurnWork(turn.slice(head))
    for (const seg of segments) {
      for (const work of seg.work) emit(work, 'collapsed', entries, seen)
      for (const pinned of seg.pinned) emit(pinned, 'main', entries, seen)
    }
    for (const t of tail) emit(t, 'main', entries, seen)
  }
  return entries
}

function emit(item: DisplayItem, area: SearchArea, entries: SearchCorpusEntry[], seen: Set<string>): void {
  // The `seen` set is DEFENSIVE: itemKeyOf is the bookmarkKey space (the
  // unique message.id / item.id), so DisplayItem keys cannot collide by
  // construction and the `#N` dedupe suffix never fires today. It is
  // deliberately NOT mirrored card-side (ToolCard compares the exact
  // bookmarkKey for isSearchActive/latch), so a hypothetical duplicate key
  // would simply never match a highlighted render — acceptable precisely
  // because duplicates cannot occur; if a second key source ever appears,
  // mirror the suffix strip card-side too.
  const base = itemKeyOf(item)
  let key = base
  let n = 2
  while (seen.has(key)) {
    key = `${base}#${n}`
    n++
  }
  seen.add(key)
  entries.push({ itemKey: key, kind: item.kind, area, category: categoryOf(item.kind), fields: extractFields(item) })
  if (item.kind === 'plan_step' || item.kind === 'subagent') {
    for (const child of item.children) emit(child, 'collapsed', entries, seen)
  }
}

// --- Search ---

/** Splits a field's text into its SEPARATOR-delimited segments for scanning,
 *  rebasing each segment's offset into the joined field's coordinate space.
 *  Unpartitioned fields (no separator — the overwhelming majority) yield a
 *  single segment unchanged. Empty segments (a leading/trailing separator —
 *  e.g. an '@file'-only mixed message) yield nothing: no text, no match. */
function* scanSegments(text: string): Generator<{ text: string; offset: number }> {
  if (!text.includes(SEARCH_FIELD_SEPARATOR)) {
    yield { text, offset: 0 }
    return
  }
  let offset = 0
  for (const segment of text.split(SEARCH_FIELD_SEPARATOR)) {
    if (segment.length > 0) yield { text: segment, offset }
    offset += segment.length + 1
  }
}

/**
 * Scans a corpus for `query`. Never throws — every failure is a typed
 * `SearchError` in the `{ ok: false }` outcome.
 *
 * Matching runs on the SHARED re2js engine (lib/searchMatcher.ts) in BOTH
 * modes — literal mode compiles the escaped query through the same engine —
 * so matching is linear in the scanned text BY CONSTRUCTION (a catastrophic
 * user pattern like `(a+)+$` cannot freeze the scan the way the native
 * backtracking engine would).
 *
 *  - Empty query → ok with zero matches (nothing to find, not an error).
 *  - Overlong query → `query_too_long`.
 *  - Regex mode with an invalid or RE2-unsupported pattern (lookahead/
 *    lookbehind, backreferences) → `invalid_regex`.
 *  - Zero-length regex matches are skipped (and the scan advances) so a
 *    pattern like `x*` cannot match between every character or loop.
 *  - A partitioned field (segments joined with SEARCH_FIELD_SEPARATOR — a
 *    mixed /-ref user message) is scanned SEGMENT BY SEGMENT with rebased
 *    offsets (see `scanSegments`), so a regex (`.` / `\u0000`) cannot count
 *    a seam-straddling match that no SearchMarkText node could highlight.
 */
export function runSearch(
  corpus: readonly SearchCorpusEntry[],
  query: string,
  options: SearchOptions = {},
): SearchOutcome {
  const caseSensitive = options.caseSensitive ?? false
  const regexMode = options.regex ?? false
  const categories = options.categories

  if (query.length === 0) return { ok: true, matches: [], countsByItem: new Map() }

  const outcome = compileQuery(query, { caseSensitive, regex: regexMode })
  if (!outcome.ok) return outcome
  const { compiled } = outcome

  const matches: SearchMatch[] = []
  const countsByItem = new Map<string, number>()
  corpusLoop: for (const entry of corpus) {
    if (categories !== undefined && !categories.has(entry.category)) continue
    for (const f of entry.fields) {
      // Segment-local scans: a partitioned field's match must never cross a
      // segment seam (SEARCH_FIELD_SEPARATOR / scanSegments above) — a regex
      // `.` bridging the seam would count a mark-less match and shift every
      // later activeOccurrence rank.
      for (const { text, offset } of scanSegments(f.text)) {
        const scan = compiled.scanner(text)
        for (let m = scan.next(); m !== null; m = scan.next()) {
          matches.push({ itemKey: entry.itemKey, fieldId: f.id, start: m.start + offset, end: m.end + offset })
          countsByItem.set(entry.itemKey, (countsByItem.get(entry.itemKey) ?? 0) + 1)
          if (matches.length >= MAX_MATCHES) break corpusLoop
        }
      }
    }
  }
  return { ok: true, matches, countsByItem }
}
