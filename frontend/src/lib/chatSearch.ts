// Pure search matcher over the grouped chat transcript (DisplayItem tree).
//
// The chat search UI (find-in-conversation) needs two primitives:
//
//  1. A CORPUS — every searchable text of every DisplayItem, flattened into
//     ordered entries with a stable itemKey, the DisplayItem kind, and an
//     AREA classification ('main' = always visible in the transcript;
//     'collapsed' = hidden inside a collapsible block). The classification
//     mirrors the real rendering contract: turn-work items, thought blocks,
//     tool cards and step/subagent CHILDREN render inside collapsible
//     containers, while the pinned step/subagent headers, the final answer
//     (tail), user messages and pending-action panels stay visible.
//     The segmentation reuses `splitTurnWork` (lib/turnWork.ts) — the same
//     pure transform the transcript renders with — so a scope filter here
//     can never drift from what the UI actually collapses.
//
//  2. `runSearch` — an ordered match scan over a corpus with literal and
//     regex modes, case sensitivity, an area scope filter, a query-length
//     limit and a match cap. It NEVER throws: every failure (overlong
//     query, invalid regex) comes back as a typed `SearchError` so the
//     store can surface it without try/catch plumbing.
//
// Pure data transform: no React, no stores, no mutation of the input.

import type { DisplayItem } from '@/types/messages'
import { splitTurnWork } from '@/lib/turnWork'

// --- Public types ---

/** Which transcript areas a search covers. */
export type SearchScope = 'all' | 'main' | 'collapsed'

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
  fields: SearchField[]
}

/** A single match: half-open [start, end) range into the field's text. */
export interface SearchMatch {
  itemKey: string
  fieldId: string
  start: number
  end: number
}

export type SearchErrorCode = 'invalid_regex' | 'query_too_long'

export interface SearchError {
  code: SearchErrorCode
  message: string
}

export interface SearchOptions {
  caseSensitive?: boolean
  regex?: boolean
  scope?: SearchScope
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

/** Hard cap on the query length — bounds regex compilation and scan work. */
export const MAX_QUERY_LENGTH = 200

/** Hard cap on returned matches — bounds pathological scans (e.g.
 *  `(\w+)+$`-shaped regexes over very long tool results). */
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

/** Collects the non-empty text fields of one DisplayItem. Text-free kinds
 *  (step_finish, context_compaction) return [] — they carry numbers only. */
export function extractFields(item: DisplayItem): SearchField[] {
  switch (item.kind) {
    case 'user':
    case 'assistant':
    case 'tool_confirm':
    case 'ask_user':
    case 'step_limit':
    case 'resume_action':
    case 'error':
    case 'plan_review':
    case 'autonomy_decision':
      return collect([['content', item.message.content]])
    case 'goal_proposal':
      return collect([
        ['content', item.message.content],
        ['condition', item.condition],
        ['verify', item.verify],
      ])
    case 'goal_suggestion':
      return collect([
        ['content', item.message.content],
        ['reason', item.reason],
      ])
    case 'goal_verdict':
      return collect([
        ['content', item.message.content],
        ['reason', item.reason],
      ])
    case 'thought':
      return collect([
        ['content', item.content],
        ['reasoning', item.reasoning ?? ''],
      ])
    case 'thought_group':
      return item.thoughts.flatMap((t, i) =>
        collect([
          [`thoughts.${i}`, t.content],
          [`thoughts.${i}.reasoning`, t.reasoning ?? ''],
        ]),
      )
    case 'tool':
      return collect([
        ['toolName', item.toolName],
        ['args', item.args],
        ['result', item.result ?? ''],
        ['attachmentName', item.attachmentName ?? ''],
      ])
    case 'service':
      return collect([['content', item.content]])
    case 'plan_step':
      return collect([
        ['title', item.title],
        ['description', item.description ?? ''],
        ['error', item.error ?? ''],
      ])
    case 'subagent':
      return collect([
        ['title', item.title],
        ['description', item.description ?? ''],
        ['error', item.error ?? ''],
      ])
    case 'reflection':
      return collect([
        ['summary', item.summary],
        ['suggestedAction', item.suggestedAction],
        ['rootCause', item.rootCause],
        ['failureAnalysis', item.failureAnalysis],
        ['actionPlan', item.actionPlan],
        ['reasoning', item.reasoning],
        ...item.hypotheses.map((h, i) => [`hypotheses.${i}`, h] as const),
      ])
    case 'memory_read':
      return collect([['content', item.content]])
    case 'checklist':
      return item.items.flatMap((ci, i) => collect([[`items.${i}`, ci.text]]))
    case 'step_finish':
    case 'context_compaction':
      return []
  }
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
  const base = itemKeyOf(item)
  let key = base
  let n = 2
  while (seen.has(key)) {
    key = `${base}#${n}`
    n++
  }
  seen.add(key)
  entries.push({ itemKey: key, kind: item.kind, area, fields: extractFields(item) })
  if (item.kind === 'plan_step' || item.kind === 'subagent') {
    for (const child of item.children) emit(child, 'collapsed', entries, seen)
  }
}

// --- Search ---

/** Escapes regex metacharacters so literal mode reuses the regex engine
 *  (correct case-insensitive index mapping, including multi-unit lowers). */
function escapeRegExp(s: string): string {
  return s.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')
}

/**
 * Scans a corpus for `query`. Never throws — every failure is a typed
 * `SearchError` in the `{ ok: false }` outcome.
 *
 *  - Empty query → ok with zero matches (nothing to find, not an error).
 *  - Overlong query → `query_too_long`.
 *  - Regex mode with an invalid pattern → `invalid_regex`.
 *  - Zero-length regex matches are skipped (and the scan advances) so a
 *    pattern like `x*` cannot match between every character or hang.
 */
export function runSearch(
  corpus: readonly SearchCorpusEntry[],
  query: string,
  options: SearchOptions = {},
): SearchOutcome {
  const caseSensitive = options.caseSensitive ?? false
  const regexMode = options.regex ?? false
  const scope = options.scope ?? 'all'

  if (query.length === 0) return { ok: true, matches: [], countsByItem: new Map() }
  if (query.length > MAX_QUERY_LENGTH) {
    return {
      ok: false,
      error: {
        code: 'query_too_long',
        message: `Query is ${query.length} characters; the limit is ${MAX_QUERY_LENGTH}.`,
      },
    }
  }

  let re: RegExp
  try {
    re = new RegExp(regexMode ? query : escapeRegExp(query), caseSensitive ? 'g' : 'gi')
  } catch (e) {
    return {
      ok: false,
      error: {
        code: 'invalid_regex',
        message: e instanceof Error ? e.message : String(e),
      },
    }
  }

  const matches: SearchMatch[] = []
  const countsByItem = new Map<string, number>()
  corpusLoop: for (const entry of corpus) {
    if (scope !== 'all' && entry.area !== scope) continue
    for (const f of entry.fields) {
      re.lastIndex = 0
      let m: RegExpExecArray | null
      while ((m = re.exec(f.text)) !== null) {
        const hit = m[0]
        if (hit === undefined || hit.length === 0) {
          // Zero-length match: skip it, advance past one character to keep
          // the scan moving (regex mode only — literal hits are never empty).
          re.lastIndex++
          continue
        }
        matches.push({ itemKey: entry.itemKey, fieldId: f.id, start: m.index, end: m.index + hit.length })
        countsByItem.set(entry.itemKey, (countsByItem.get(entry.itemKey) ?? 0) + 1)
        if (matches.length >= MAX_MATCHES) break corpusLoop
      }
    }
  }
  return { ok: true, matches, countsByItem }
}
