// Unit tests for the pure chat-search matcher (lib/chatSearch.ts): text
// extraction over every DisplayItem kind, main/collapsed area
// classification via the real turn segmentation, corpus ordering, and the
// typed-outcome runSearch (case sensitivity, regex, scope, caps).
import { describe, it, expect } from 'vitest'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import { formatToolConfirmArgs } from './toolConfirmText'
import { DIFF_PREVIEW_MAX_LINES } from './diffPreview'
import { lineResultDisplayLines } from './lineResultTools'
import { capUntrustedText } from '@/lib/mcpInputSchema'
import {
  buildSearchCorpus,
  categoryOf,
  extractFields,
  itemKeyOf,
  runSearch,
  SEARCH_CATEGORIES,
  MAX_MATCHES,
  MAX_QUERY_LENGTH,
  type SearchCategory,
  type SearchCorpusEntry,
} from './chatSearch'

// --- builders ---

let seq = 0
function msg(type: ChatMessageUI['type'], content: string, id?: string): ChatMessageUI {
  return { id: id ?? `m-${++seq}`, sessionId: 's1', type, content, timestamp: seq }
}

const user = (content: string): DisplayItem => ({ kind: 'user', message: msg('user', content) })
const assistant = (content: string): DisplayItem => ({ kind: 'assistant', message: msg('assistant', content) })
const thought = (content: string, id?: string): DisplayItem => ({ kind: 'thought', id: id ?? `t-${++seq}`, stepNum: 1, content })
const toolCard = (result?: string): DisplayItem => ({
  kind: 'tool', id: `tool-${++seq}`, toolName: 'read_file', args: '{"path":"main.go"}',
  result, status: result === undefined ? 'running' : 'success',
})
/** tool_confirm; resolved=true keeps it inside the work region, unresolved
 *  gets lifted into the tail by splitTurnWork. */
const confirm = (resolved: boolean): DisplayItem => ({
  kind: 'tool_confirm',
  message: resolved
    ? { ...msg('tool_confirm', 'allow write?'), metadata: { resolved: true, decision: 'confirmed' } }
    : msg('tool_confirm', 'allow write?'),
})
const planStep = (children: DisplayItem[]): Extract<DisplayItem, { kind: 'plan_step' }> => ({
  kind: 'plan_step', id: 'ps-1', stepId: 'step_1', stepNum: 1,
  title: 'Implement auth', description: 'add JWT', status: 'completed', children,
})
const subagent = (children: DisplayItem[]): Extract<DisplayItem, { kind: 'subagent' }> => ({
  kind: 'subagent', id: 'sub-1', stepId: 'del_1',
  title: 'Reviewer', status: 'completed', children,
})

/** One synthetic item of EVERY DisplayItemKind (the union is the source of
 *  truth; a new kind breaks this table at compile time). */
function itemOfEveryKind(): DisplayItem[] {
  return [
    user('hello there'),
    assistant('final answer'),
    thought('thinking out loud'),
    { kind: 'thought_group', id: 'tg-1', thoughts: [{ content: 'grouped one' }, { content: 'grouped two', reasoning: 'why' }] },
    toolCard('file contents'),
    confirm(true),
    { kind: 'ask_user', message: msg('ask_user', 'which option?') },
    { kind: 'mcp_input', message: msg('mcp_input', 'mcp asks?') },
    { kind: 'step_limit', message: msg('step_limit', 'step limit reached') },
    { kind: 'resume_action', message: msg('task_failed_resumable', 'resume?') },
    { kind: 'error', message: msg('error', 'boom failed') },
    { kind: 'service', id: 'svc-1', variant: 'routing', content: 'routing to planner' },
    planStep([]),
    subagent([]),
    {
      kind: 'reflection', id: 'ref-1', summary: 'retry loop', suggestedAction: 'backoff',
      rootCause: '429s', failureAnalysis: 'rate limited', actionPlan: 'wait 2s',
      reasoning: 'server said slow down', hypotheses: ['h1', 'h2'], attempt: 1, maxAttempts: 3,
    },
    { kind: 'step_finish', id: 'sf-1', stepNum: 1 },
    { kind: 'context_compaction', id: 'cc-1', beforePercent: 80, afterPercent: 40 },
    { kind: 'memory_read', id: 'mr-1', content: 'read memory notes' },
    { kind: 'checklist', id: 'cl-1', stepId: null, items: [{ text: 'todo one', checked: false }, { text: 'todo two', checked: true }], active: true },
    { kind: 'plan_review', message: msg('plan_review', 'review the plan') },
    { kind: 'autonomy_decision', message: msg('autonomy_decision', 'auto-confirmed') },
    { kind: 'goal_proposal', message: msg('goal_proposal', 'goal proposed'), condition: 'tests pass', verify: 'go test', verification_mode: 'executable' },
    { kind: 'goal_suggestion', message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: false, request_id: 'gs-1' } }, reason: 'fits goal mode' },
    { kind: 'goal_verdict', message: msg('goal_verdict', 'verdict'), verdict: 'not_met', attempt: 1, reason: 'claim rejected' },
    { kind: 'goal_phase', message: msg('goal_phase', '{"kind":"goal_phase"}'), phase: 'verification_started', turn: 2, attempt: 1, resumed: false },
  ]
}

function keys(corpus: SearchCorpusEntry[]): string[] {
  return corpus.map((e) => e.itemKey)
}

// --- extractFields: per-kind field ids ---

describe('extractFields', () => {
  it('extracts the expected field ids for every DisplayItemKind', () => {
    const expected: Array<[string, string[]]> = [
      ['user', ['content']],
      ['assistant', ['content']],
      ['thought', ['content']],
      // thought_group field order = render order: ThoughtBlock renders the
      // reasoning collapsible ABOVE the content, so reasoning ranks first
      // (thought 1 carries the fixture's only reasoning).
      ['thought_group', ['thoughts.0', 'thoughts.1.reasoning', 'thoughts.1']],
      // read_file fixture → FileReadBody renders only the result slice; the
      // args JSON never reaches the DOM (lib/noArgsTextTools).
      ['tool', ['headerTitle', 'result']],
      ['tool_confirm', []],
      ['ask_user', []],
      // mcp_input's fixture carries no metadata → a PENDING card whose
      // question lives in metadata.message (absent here) → no fields.
      ['mcp_input', []],
      ['step_limit', []],
      // resume_action's fixture carries no metadata → pending failure banner
      // → the banner shows the message content (renderer parity).
      ['resume_action', ['content']],
      ['error', ['content']],
      // routing fixture has NO metadata → a DEGRADED routing line — the
      // renderer falls back to the content text (SearchMarkText), so it is
      // corpus (see the service routing-line parity describe below).
      ['service', ['content']],
      ['plan_step', ['title', 'description']],
      ['subagent', []],
      ['reflection', ['summary', 'suggestedAction', 'rootCause', 'failureAnalysis', 'actionPlan', 'hypotheses.0', 'hypotheses.1', 'reasoning']],
      ['step_finish', []],
      ['context_compaction', []],
      ['memory_read', ['content']],
      ['checklist', ['items.0', 'items.1']],
      ['plan_review', []],
      ['autonomy_decision', ['content']],
      ['goal_proposal', []],
      ['goal_suggestion', ['reason']],
      ['goal_verdict', ['reason']],
      ['goal_phase', ['label']],
    ]
    const items = itemOfEveryKind()
    for (const [kind, fieldIds] of expected) {
      const item = items.find((it) => it.kind === kind)
      expect(item, `missing builder for kind ${kind}`).toBeDefined()
      expect(extractFields(item!).map((f) => f.id), `field ids for ${kind}`).toEqual(fieldIds)
    }
    expect(expected).toHaveLength(25)
  })

  it('goal_phase corpus text is exactly the rendered marker label (goalPhaseLabel)', () => {
    // The marker's one visible line is goalPhaseLabel's output; the corpus
    // must count that same string so a match can light its mark — never the
    // message content (the persister's payload JSON on the reload path).
    const marker: DisplayItem = {
      kind: 'goal_phase',
      message: msg('goal_phase', '{"kind":"goal_phase","phase":"verification_started"}'),
      phase: 'verification_started', turn: 3, attempt: 2, resumed: true, mode: 'executable', pass_mode: 're_derivation',
    }
    expect(extractFields(marker)).toEqual([{ id: 'label', text: 'Verification started — attempt 2 (resumed)' }])
    const derivation: DisplayItem = { kind: 'goal_phase', message: msg('goal_phase', ''), phase: 'derivation_started', turn: 0 }
    expect(extractFields(derivation)).toEqual([{ id: 'label', text: 'Deriving the goal' }])
  })

  // The approval panel renders the plan body only while the review is
  // pending with a request id — every resolved state collapses to a chip
  // (older resolved reviews may not render a row at all). Counting the plan
  // text there promised matches nothing could light up: navigation dead
  // steps ("the first N matches do not display"). See
  // specs/domains/frontend/chat-search.md — renderer-parity corpus rule.
  describe('plan_review renderer parity', () => {
    const review = (metadata?: Record<string, unknown>): DisplayItem => ({
      kind: 'plan_review',
      message: { ...msg('plan_review', '# Plan with a needle inside'), metadata },
    })
    const ids = (item: DisplayItem): string[] => extractFields(item).map((f) => f.id)

    it('counts the plan body only for a PENDING review with a request id', () => {
      expect(ids(review({ request_id: 'req-1' }))).toEqual(['content'])
    })

    it('drops the plan body for every resolved state (decision chip / Dismissed / stale history row)', () => {
      expect(ids(review({ request_id: 'req-1', resolved: true, decision: 'approve' }))).toEqual([])
      expect(ids(review({ request_id: 'req-1', resolved: true, decision: 'request_changes' }))).toEqual([])
      expect(ids(review({ request_id: 'req-1', resolved: true, decision: 'abandon' }))).toEqual([])
      // resolved with an unrecognized decision renders the "Dismissed" chip
      expect(ids(review({ request_id: 'req-1', resolved: true, decision: 'nonsense' }))).toEqual([])
      expect(ids(review({ request_id: 'req-1', resolved: true }))).toEqual([])
    })

    it('drops the plan body when the panel would render null (no usable request id)', () => {
      expect(ids(review(undefined))).toEqual([])
      expect(ids(review({}))).toEqual([])
      expect(ids(review({ request_id: 42 }))).toEqual([])
      expect(ids(review({ request_id: '' }))).toEqual([])
    })

    it('the pending panel also counts its runtime error line (metadata.error)', () => {
      // PlanApprovalPanel renders metadata.error as a plain markable <p> on
      // the pending card (same shape as goal_proposal's error slice).
      const withError = review({ request_id: 'req-1', error: 'Failed to send approval response' })
      const fields = extractFields(withError)
      expect(fields.map((f) => f.id)).toEqual(['content', 'error'])
      expect(fields.find((f) => f.id === 'error')!.text).toBe('Failed to send approval response')
      // Resolved states still render nothing at all, error or not.
      expect(ids(review({ request_id: 'req-1', resolved: true, decision: 'approve', error: 'x' }))).toEqual([])
    })
  })

  it('includes optional fields only when present (thought.reasoning, tool.result, plan_step.error)', () => {
    expect(extractFields(thought('only content')).map((f) => f.id)).toEqual(['content'])
    expect(extractFields(toolCard(undefined)).map((f) => f.id)).toEqual(['headerTitle'])
    // The error field is honest with the renderer: it shows only on a FAILED
    // step (the header error suffix), so other statuses hold no error field.
    const failed: DisplayItem = { ...planStep([]), status: 'failed', error: 'step blew up' }
    expect(extractFields(failed).map((f) => f.id)).toEqual(['title', 'description', 'error'])
  })

  it('thought fields follow the render order (reasoning block above the content)', () => {
    // ThoughtBlock renders the Reasoning collapsible ABOVE the content
    // markdown; corpus field order drives next/prev order, so a match in
    // each field must navigate top-down — reasoning first, content second
    // (thought_group numbers its per-thought pairs the same way).
    const withReasoning = { ...thought('body', 'th-r'), reasoning: 'why' }
    expect(extractFields(withReasoning).map((f) => f.id)).toEqual(['reasoning', 'content'])
    const grouped: DisplayItem = {
      kind: 'thought_group', id: 'tg-r',
      thoughts: [{ content: 'one', reasoning: 'why one' }],
    }
    expect(extractFields(grouped).map((f) => f.id)).toEqual(['thoughts.0.reasoning', 'thoughts.0'])
  })

  it('keeps the corpus honest with what the renderer can inline-mark', () => {
    // A FULLY-populated routing service row renders metadata chrome (the
    // domain/complexity labels), not content — no content field.
    const routing: DisplayItem = {
      kind: 'service', id: 'svc-r', variant: 'routing', content: 'routing to planner',
      metadata: { domain: 'chat', complexity: 2 },
    }
    expect(extractFields(routing)).toEqual([])
    // A DEGRADED routing line (missing complexity) falls back to the plain
    // content text through SearchMarkText — its content is corpus.
    const degraded: DisplayItem = { kind: 'service', id: 'svc-d', variant: 'routing', content: 'routing to planner' }
    expect(extractFields(degraded).map((f) => f.id)).toEqual(['content'])
    // A status service row shows its content.
    const status: DisplayItem = { kind: 'service', id: 'svc-s', variant: 'status', content: 'task paused' }
    expect(extractFields(status).map((f) => f.id)).toEqual(['content'])
    // The delegate header renders `Delegated: <stepId>` — the title is never
    // shown inline, so it holds no corpus field.
    const delegate: DisplayItem = { ...subagent([]), description: 'review the diff' }
    expect(extractFields(delegate).map((f) => f.id)).toEqual(['description'])
    // goal_verdict shows `reason || content` — exactly one field, the shown one.
    const noReason: DisplayItem = { ...itemOfEveryKind().find((it) => it.kind === 'goal_verdict')!, reason: '' }
    expect(extractFields(noReason).map((f) => f.id)).toEqual(['content'])
    // Compact no-body cards (delegate, declare_plan, …) never render their
    // args/result anywhere — their payload stays out of the corpus entirely,
    // so navigating can never land on a match with nowhere to highlight.
    // Their HEADER TITLE, though, is exactly what the compact marker renders
    // ("Planned: present · 1 task") — that stays searchable and markable.
    const compact: DisplayItem = {
      kind: 'tool', id: 'tool-c', toolName: 'declare_plan',
      args: '{"mode":"present","tasks":[{"id":"s1","summary":"add npm run docs"}]}', status: 'success',
    }
    expect(extractFields(compact)).toEqual([{ id: 'headerTitle', text: 'present · 1 task' }])
    const delegateCard: DisplayItem = {
      kind: 'tool', id: 'tool-d', toolName: 'delegate',
      args: '{"tasks":[{"id":"del_1","task":"grep npm usages"}]}', status: 'success',
    }
    expect(extractFields(delegateCard)).toEqual([{ id: 'headerTitle', text: '1 task' }])
    // A body card keeps its header title AND its payload — but read_file's
    // FileReadBody renders only the result slice, so the args JSON (which
    // never reaches the DOM) stays out of the corpus (lib/noArgsTextTools).
    expect(extractFields(toolCard('npm run lint output')).map((f) => f.id)).toEqual(['headerTitle', 'result'])
  })

  // ServiceMessage hides a routing row's content ONLY when the line is fully
  // populated (truthy metadata.domain AND metadata.complexity — its isRouting
  // predicate) and renders the chrome labels instead; a DEGRADED routing line
  // falls back to the content text through SearchMarkText. The corpus drops
  // exactly what the renderer hides and counts what it shows.
  describe('service routing-line parity (extractFields mirrors ServiceMessage)', () => {
    const routing = (metadata?: Record<string, unknown>): DisplayItem => ({
      kind: 'service', id: `svc-${++seq}`, variant: 'routing', content: 'route needle: planner', metadata,
    })

    it('a FULL routing line (domain + complexity) renders chrome only — no content field', () => {
      expect(extractFields(routing({ domain: 'chat', complexity: 2 }))).toEqual([])
      expect(extractFields(routing({ domain: 'code', complexity: '3' }))).toEqual([])
    })

    it('a DEGRADED routing line shows its content — the content counts', () => {
      expect(extractFields(routing({ domain: 'chat' })).map((f) => f.id)).toEqual(['content'])
      expect(extractFields(routing({ complexity: 2 })).map((f) => f.id)).toEqual(['content'])
      expect(extractFields(routing(undefined)).map((f) => f.id)).toEqual(['content'])
      // Empty-string metadata fields are falsy for the renderer too.
      expect(extractFields(routing({ domain: '', complexity: 0 })).map((f) => f.id)).toEqual(['content'])
      // And the degraded text is actually findable in the corpus.
      const corpus = buildSearchCorpus([user('anchor'), routing({ domain: 'chat' })])
      const r = runSearch(corpus, 'route needle')
      expect(r.ok && r.matches).toHaveLength(1)
      if (r.ok) expect(r.matches[0]!.fieldId).toBe('content')
    })
  })

  // Markdown-rendered fields (user/assistant/thought content, plan bodies,
  // plan/subagent descriptions) are scanned over the DOM-visible plain-text
  // projection (lib/markdownPlainText.ts): matches on markdown SYNTAX that
  // never becomes a DOM text node — link URLs, image alt/src, emoji
  // shortcodes, raw HTML blocks — must not exist, while the text the
  // renderer actually shows counts exactly once (the mark surfaces scan the
  // same text).
  describe('markdown projection parity', () => {
    it('does not count link URLs or image alt/src — only rendered text', () => {
      const item = user('see [the docs](https://example.com/x?q=1) and ![alt words](/img/alt-text.png)')
      const corpus = buildSearchCorpus([item])
      const url = runSearch(corpus, 'example.com')
      expect(url.ok && url.matches).toEqual([])
      const src = runSearch(corpus, 'alt-text.png')
      expect(src.ok && src.matches).toEqual([])
      const alt = runSearch(corpus, 'alt words')
      expect(alt.ok && alt.matches).toEqual([])
      const label = runSearch(corpus, 'the docs')
      expect(label.ok && label.matches).toHaveLength(1)
    })

    it('counts the emoji character the renderer shows, not the shortcode', () => {
      const item = user('ship it :tada: now')
      const corpus = buildSearchCorpus([item])
      const shortcode = runSearch(corpus, ':tada:')
      expect(shortcode.ok && shortcode.matches).toEqual([])
      const emoji = runSearch(corpus, '🎉')
      expect(emoji.ok && emoji.matches).toHaveLength(1)
    })

    it('does not count raw HTML blocks (react-markdown renders none)', () => {
      const item = user('before\n\n<div>\nhidden needle\n</div>\n\nafter')
      const corpus = buildSearchCorpus([item])
      const hidden = runSearch(corpus, 'hidden needle')
      expect(hidden.ok && hidden.matches).toEqual([])
      const shown = runSearch(corpus, 'after')
      expect(shown.ok && shown.matches).toHaveLength(1)
    })

    it('plain text projects to itself (multi-line stays matchable)', () => {
      const item = user('first line\nsecond line')
      const corpus = buildSearchCorpus([item])
      const r = runSearch(corpus, 'second line')
      expect(r.ok && r.matches).toHaveLength(1)
      if (r.ok) expect(r.matches[0]!.fieldId).toBe('content')
    })

    // A user message that parses with /-refs or @file refs renders through
    // the MIXED path (verbatim text segments + chip labels —
    // UserMessageContent), so its corpus field is the segment-markable join
    // (lib/userMessageSegments), NOT the markdown projection: counting the
    // projection would promise matches on markdown syntax / raw `@path`
    // spellings that no mark surface of the mixed path can light up.
    describe('mixed /-ref user messages count the segment projection', () => {
      it('counts the chip label (path#L), not the raw @ref spelling', () => {
        const item = user("look at @'my file.go'#L20 and tell me")
        const corpus = buildSearchCorpus([item])
        // The normalized label the chip renders is findable...
        const label = runSearch(corpus, 'my file.go#L20')
        expect(label.ok && label.matches).toHaveLength(1)
        // ...while the raw spelling (the '@' chrome, the quoting) is not —
        // the mixed path renders the quote/backslash-normalized label only.
        const rawSpelling = runSearch(corpus, "@'my file.go'#L20")
        expect(rawSpelling.ok && rawSpelling.matches).toEqual([])
        const atPrefixed = runSearch(corpus, '@my file.go')
        expect(atPrefixed.ok && atPrefixed.matches).toEqual([])
      })

      it('does not project the text segments through markdown', () => {
        // Mixed-path text segments render verbatim (no markdown pipeline),
        // so syntax and emoji shortcodes count exactly as displayed.
        const item = user('ship it :tada: with @x.go#L5 attached')
        expect(extractFields(item).map((f) => f.id)).toEqual(['content'])
        // The join inserts an unsplittable separator at every segment seam
        // (SEARCH_FIELD_SEPARATOR in lib/chatSearch.ts) — the render never
        // concatenates the segments, so the corpus must not either.
        expect(extractFields(item)[0]!.text).toBe('ship it :tada: with \u0000x.go#L5\u0000 attached')
        const corpus = buildSearchCorpus([item])
        const shortcode = runSearch(corpus, ':tada:')
        expect(shortcode.ok && shortcode.matches).toHaveLength(1)
      })

      it('cannot match across a segment boundary (the corpus join is unsplittable)', () => {
        // A query spanning the text→chip seam would be counted against a
        // plain concatenation, but the mixed path renders the segments as
        // SEPARATE SearchMarkText nodes — no node holds the straddling text,
        // so the match would light nothing (the counted ⊆ shown rule). The
        // separator makes the straddling query count zero while each side
        // still matches inside its own node.
        const item = user('ship it :tada: with @x.go#L5 attached')
        const corpus = buildSearchCorpus([item])
        const straddle = runSearch(corpus, 'with x.go')
        expect(straddle.ok && straddle.matches).toEqual([])
        const left = runSearch(corpus, 'with')
        expect(left.ok && left.matches).toHaveLength(1)
        const right = runSearch(corpus, 'x.go#L5')
        expect(right.ok && right.matches).toHaveLength(1)
      })

      it('cannot match across a segment boundary in regex mode either (segment-local scans)', () => {
        // The separator alone only guarded LITERAL queries (they cannot
        // contain the byte); in regex mode `.` and an explicit NUL escape
        // WOULD bridge the seam on the joined string and count a match no
        // SearchMarkText node holds (plus shift every later active rank).
        // runSearch scans each segment independently and rebases offsets, so
        // seam-straddling patterns count zero while each side still matches
        // inside its own node — at the offsets the JOINED field text puts
        // them.
        const item = user('ship it :tada: with @x.go#L5 attached')
        const corpus = buildSearchCorpus([item])
        const dotStraddle = runSearch(corpus, 'with.x', { regex: true })
        expect(dotStraddle.ok && dotStraddle.matches).toEqual([])
        const nulStraddle = runSearch(corpus, 'with\\x00x', { regex: true })
        expect(nulStraddle.ok && nulStraddle.matches).toEqual([])
        const left = runSearch(corpus, 'w.th', { regex: true })
        expect(left.ok && left.matches).toHaveLength(1)
        if (left.ok) {
          expect(left.matches[0]!.start).toBe(extractFields(item)[0]!.text.indexOf('with'))
          expect(left.matches[0]!.end).toBe(left.matches[0]!.start + 4)
        }
      })

      it('keeps verbatim newlines matchable (the mixed path renders pre-wrap text)', () => {
        const item = user('line one\nline two /agent: reviewer')
        const corpus = buildSearchCorpus([item])
        const bridge = runSearch(corpus, 'line one\nline two')
        expect(bridge.ok && bridge.matches).toHaveLength(1)
        // The ref chip label counts too.
        const chip = runSearch(corpus, '/agent: reviewer')
        expect(chip.ok && chip.matches).toHaveLength(1)
      })

      it('a message without refs still goes through the markdown projection', () => {
        const item = user('ship it :tada: now')
        const corpus = buildSearchCorpus([item])
        const shortcode = runSearch(corpus, ':tada:')
        expect(shortcode.ok && shortcode.matches).toEqual([])
        const emoji = runSearch(corpus, '🎉')
        expect(emoji.ok && emoji.matches).toHaveLength(1)
      })
    })

    it('cached/batched emission variants gate through the ORIGINAL tool', () => {
      // read_file (cached) → FileReadBody renders only the result fragment —
      // the (rewritten) args never reach the DOM, so no args field.
      const cachedRead: DisplayItem = {
        kind: 'tool', id: 'tool-x', toolName: 'read_file (cached)',
        args: '{"path":"main.go"}',
        result: '[Lines 1-5 of 9 from cached read_file result | hash: abc]\nfile body',
        status: 'success',
      }
      expect(extractFields(cachedRead).map((f) => f.id)).toEqual(['headerTitle', 'result'])
      // write_file (cached) → the DIFF gate must key the base name too, or
      // the cached re-emission would fall through to the raw default and
      // count its never-rendered args.
      const cachedWrite: DisplayItem = {
        kind: 'tool', id: 'tool-y', toolName: 'write_file (cached)',
        args: '{"path":"main.go"}', result: '@@ -1,2 +1,2 @@\n+added line', status: 'success',
      }
      const fields = extractFields(cachedWrite)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result'])
      // The preview rows enter SEGMENT-PARTITIONED (NUL join — one markable
      // node per rendered row, segment-local scans).
      expect(fields.find((f) => f.id === 'result')!.text).toBe('@@ -1,2 +1,2 @@\u0000+added line')
    })

    it('an MCP-sourced card keeps args out (McpBody renders only the result)', () => {
      const mcp: DisplayItem = {
        kind: 'tool', id: 'tool-m', toolName: 'resolve_library_id', source: 'mcp:context7',
        args: '{"libraryName":"react"}', result: '{"ids":["react"]}', status: 'success',
      }
      const fields = extractFields(mcp)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result'])
      expect(fields[0]!.text).toBe('resolve_library_id')
    })

    // Invalid-call request spoiler (ADR-137): the card renders the model's
    // own arguments in the collapsed Request block, so the per-body args
    // gates stop holding — the corpus counts the shared formatGenericArgs
    // projection on EXACTLY the card's condition (status=error + the class).
    it('an invalid_call card counts the Request block projection', () => {
      // bash_exec is a NO_ARGS_TEXT_TOOLS body (the command lives in the
      // header title) — the spoiler is what makes the args renderable text.
      const bash: DisplayItem = {
        kind: 'tool', id: 'tool-req', toolName: 'bash_exec',
        args: '{"command":"npm test"}',
        result: 'input for "bash_exec" is invalid: required parameters: command (string)',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(bash)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'args', 'result'])
      expect(fields.find((f) => f.id === 'args')!.text).toBe('- command: npm test')
    })

    it('a compact no-body card counts its args projection on invalid_call', () => {
      const compact: DisplayItem = {
        kind: 'tool', id: 'tool-req-c', toolName: 'delete_file',
        args: '{"path":123}',
        result: 'input for "delete_file" is invalid: path must be a string',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(compact)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'args'])
      expect(fields[1]!.text).toBe('- path: 123')
    })

    it('an MCP-backed invalid_call card counts its args projection too', () => {
      const mcp: DisplayItem = {
        kind: 'tool', id: 'tool-req-m', toolName: 'create_issue', source: 'mcp:github',
        args: '{"title":42}',
        result: 'input for "create_issue" is invalid: title must be a string',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(mcp)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'args', 'result'])
      expect(fields.find((f) => f.id === 'args')!.text).toBe('- title: 42')
    })

    it('a diff-gated write_file invalid_call counts the Request projection', () => {
      // DIFF_PREVIEW_TOOLS branch: on an error the card prints the FULL
      // result (no preview slice), and the Request projection overrides the
      // branch's never-rendered-args rule — exactly one 'args' field.
      const write: DisplayItem = {
        kind: 'tool', id: 'tool-req-d', toolName: 'write_file',
        args: '{"path":"main.go","content":"hello"}',
        result: 'input for "write_file" is invalid: path must be a string',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(write)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result', 'args'])
      expect(fields.find((f) => f.id === 'result')!.text).toBe('input for "write_file" is invalid: path must be a string')
      expect(fields.find((f) => f.id === 'args')!.text).toBe('- path: main.go\n- content: hello')
    })

    it('a line-result glob invalid_call counts the Request projection', () => {
      // LINE_RESULT_TOOLS branch: the result field stays SEGMENT-PARTITIONED
      // display lines (the blank row never renders), and the Request
      // projection adds the one 'args' field on the card's condition.
      const glob: DisplayItem = {
        kind: 'tool', id: 'tool-req-l', toolName: 'glob',
        args: '{"pattern":"*.ts"}',
        result: 'src/a.ts\n\nsrc/b.ts',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(glob)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result', 'args'])
      expect(fields.find((f) => f.id === 'result')!.text).toBe('src/a.ts\u0000src/b.ts')
      expect(fields.find((f) => f.id === 'args')!.text).toBe('- pattern: *.ts')
    })

    it('a store_fact invalid_call keeps ONE args field (payload fallback must not co-fire)', () => {
      // ARGS_PAYLOAD_TOOLS branch — the fragile invariant: the body shows
      // `result || payload`, and every backend emitter builds an invalid_call
      // result as non-empty rejection text, so the payload fallback above
      // stays silent and the ONLY 'args' field is the Request projection.
      // The exact ids array is the pin: a co-firing fallback would push a
      // SECOND 'args' entry and break 1 field ↔ 1 markable node.
      const fact: DisplayItem = {
        kind: 'tool', id: 'tool-req-p', toolName: 'store_fact',
        args: '{"content":"remember the cap","keywords":["cap"]}',
        result: 'input for "store_fact" is invalid: keywords must be 3-10 items',
        status: 'error', errorKind: 'invalid_call',
      }
      const fields = extractFields(fact)
      expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result', 'args'])
      // The args text is the PROJECTION, not the payload slice — the two
      // sources never merge into one field either.
      expect(fields.find((f) => f.id === 'args')!.text).toBe('- content: remember the cap\n- keywords: ["cap"]')
    })

    it('an execution-class error keeps args out (no Request block, gating unchanged)', () => {
      const bash: DisplayItem = {
        kind: 'tool', id: 'tool-exec', toolName: 'bash_exec',
        args: '{"command":"npm test"}',
        result: 'npm ERR! test failed',
        status: 'error',
      }
      expect(extractFields(bash).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    })

    it('a stray errorKind on a non-error status counts nothing extra (the status guard wins)', () => {
      const card: DisplayItem = {
        kind: 'tool', id: 'tool-req-s', toolName: 'read_file',
        args: '{"path":"main.go"}', result: 'file body',
        status: 'success', errorKind: 'invalid_call',
      }
      expect(extractFields(card).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    })

    it('an MCP card counts the PRETTY-PRINTED result McpBody renders (pretty-format parity)', () => {
      // McpBody pretty-prints a JSON result (shared prettyJsonOrRaw) before
      // rendering — counting the raw compact string would count matches that
      // do not exist in the displayed text, and miss the pretty-only ones.
      const raw = '{"alpha":1,"beta":"two words"}'
      const mcp: DisplayItem = {
        kind: 'tool', id: 'tool-m2', toolName: 'get_block', source: 'mcp:context7',
        args: '{}', result: raw, status: 'success',
      }
      const resultField = extractFields(mcp).find((f) => f.id === 'result')!
      expect(resultField.text).toBe(JSON.stringify(JSON.parse(raw), null, 2))
      const corpus = buildSearchCorpus([user('anchor'), mcp])
      // The space after the colon exists ONLY in the pretty projection — it
      // is displayed, so it counts.
      const prettyOnly = runSearch(corpus, 'alpha": 1')
      expect(prettyOnly.ok && prettyOnly.matches).toHaveLength(1)
      // The compact form exists only in the raw bytes the body never shows —
      // a dead match must not be counted.
      const compactOnly = runSearch(corpus, 'alpha":1')
      expect(compactOnly.ok && compactOnly.matches).toEqual([])
      // A non-JSON result renders (and counts) as the raw text.
      const plain: DisplayItem = { ...mcp, id: 'tool-m3', result: 'plain MCP failure: not json' }
      expect(extractFields(plain).find((f) => f.id === 'result')!.text).toBe('plain MCP failure: not json')
      // A core-sourced card keeps its raw result untouched (the gate keys on
      // source, and only MCP cards render through McpBody).
      const core: DisplayItem = { ...mcp, id: 'tool-m4', source: 'core' }
      expect(extractFields(core).find((f) => f.id === 'result')!.text).toBe(raw)
    })

    it('ANSI body tools (bash_exec/posh_exec) count the STRIPPED result the ≤20-line branch displays', () => {
      // BashBody's short branch renders ansi_up-converted stdout whose TEXT is
      // the escape-stripped projection (htmlSearchMark computes its ranks on
      // the stripped text too) — counting raw escape bytes would promise dead
      // matches on that surface.
      const ansi: DisplayItem = {
        kind: 'tool', id: 'tool-a', toolName: 'bash_exec',
        args: '{"command":"npm test"}',
        result: 'running\x1b[32m ok\x1b[0m\n\x1b[1;31m[31m trap\x1b[0m done',
        status: 'success',
      }
      const resultField = extractFields(ansi).find((f) => f.id === 'result')!
      expect(resultField.text).toBe('running ok\n[31m trap done')
      // '31m' occurs once on the STRIPPED text (the literal remnant) but
      // twice in the raw bytes (also inside \x1b[1;31m) — the corpus must
      // see the stripped count, never the raw one.
      const r = runSearch(buildSearchCorpus([ansi]), '31m')
      expect(r.ok && r.matches).toHaveLength(1)
      if (r.ok) expect(r.matches[0]!.fieldId).toBe('result')
      // Plain queries still count every displayed occurrence.
      const ok = runSearch(buildSearchCorpus([ansi]), 'ok')
      expect(ok.ok && ok.matches).toHaveLength(1)
      // posh_exec shares the ANSI body (same set gate).
      const posh: DisplayItem = {
        kind: 'tool', id: 'tool-p1', toolName: 'posh_exec',
        args: '{"command":"Get-ChildItem"}', result: '\x1b[36mdir\x1b[0m listing', status: 'success',
      }
      expect(extractFields(posh).find((f) => f.id === 'result')!.text).toBe('dir listing')
      // A non-ANSI body tool keeps counting its raw result untouched — the
      // set gate must not leak beyond the two converter bodies.
      const plain: DisplayItem = {
        kind: 'tool', id: 'tool-p2', toolName: 'brand_new_tool',
        args: '{}', result: '\x1b[32mlike a path\x1b[0m', status: 'success',
      }
      expect(extractFields(plain).find((f) => f.id === 'result')!.text).toBe('\x1b[32mlike a path\x1b[0m')
    })
  })

  // The tool card's header renders `verb: title` — the corpus 'headerTitle'
  // field must be EXACTLY that rendered string (lib/toolCardTitles resolves
  // through the same map the registry renders with; the registry identity
  // test pins card ↔ map). These tests pin the corpus side of that parity:
  // every branch of resolveCardConfig that decides what a header shows.
  describe('tool header-title renderer parity', () => {
    const header = (tool: Partial<Extract<DisplayItem, { kind: 'tool' }>> & { toolName: string; args: string }): string => {
      const fields = extractFields({
        kind: 'tool', id: 'tool-h', status: 'success', ...tool,
      } as DisplayItem)
      return fields.find((f) => f.id === 'headerTitle')?.text ?? ''
    }

    it('file tools title with the basename (+ line range) the header shows', () => {
      expect(header({ toolName: 'read_file', args: '{"path":"frontend/src/App.tsx"}' })).toBe('App.tsx')
      expect(header({ toolName: 'edit_file', parsedArgs: { path: 'a/b/c.go', start_line: 5, end_line: 9 }, args: '' })).toBe('c.go L5-9')
    })

    it('shell cards title with the full command', () => {
      expect(header({ toolName: 'bash_exec', args: '{"command":"grep -rn npm package.json"}' })).toBe('grep -rn npm package.json')
    })

    it('an MCP-sourced tool titles with its (full) tool name', () => {
      expect(header({ toolName: 'search', args: '{}', source: 'mcp:context7' })).toBe('search')
    })

    it('cached/batched variants title through their original tool', () => {
      expect(header({ toolName: 'read_file (cached)', args: '{"path":"docs/spec.md"}' })).toBe('spec.md')
      expect(header({ toolName: 'list_directory (batched)', args: '{"path":"src/lib"}' })).toBe('lib')
      // Unknown originals fall back to the original name itself.
      expect(header({ toolName: 'mystery (cached)', args: '{}' })).toBe('mystery')
    })

    it('an unknown tool titles with its own name', () => {
      expect(header({ toolName: 'brand_new_tool', args: '{}' })).toBe('brand_new_tool')
    })

    it('read_attachment counts ONLY the persisted attachment name (runtime-store bound)', () => {
      // The card prefers the persisted name — the corpus counts exactly it.
      expect(header({ toolName: 'read_attachment', args: '{"attachment_id":"att-7"}', attachmentName: 'report.pdf' })).toBe('report.pdf')
      // Without a persisted name the card may render the RUNTIME attachment
      // store's name (useAttachmentName) or the raw id — unknowable to the
      // pure corpus, so it counts NOTHING for this header (counted ⊆ shown).
      expect(header({ toolName: 'read_attachment', args: '{"attachment_id":"att-7"}' })).toBe('')
    })
  })
})

// --- buildSearchCorpus: coverage, classification, ordering ---

describe('write/edit diff-preview honesty (extractFields mirrors FileChangeBody)', () => {
  const diff = [
    '@@ -1,4 +1,5 @@',
    'context needle-context-invisible line',
    '+added needle-added-shown',
    '-removed needle-removed-shown',
    'more context that never renders',
  ].join('\n')

  const writeCard = (overrides: Partial<Extract<DisplayItem, { kind: 'tool' }>>): DisplayItem => ({
    kind: 'tool', id: `tool-w-${++seq}`, toolName: 'write_file',
    args: '{"path":"a.go","old_str":"args-needle-never-rendered"}',
    status: 'success', ...overrides,
  })

  it('success with hunk headers: only the preview rows are corpus (context lines and args never count)', () => {
    const item = writeCard({ result: diff })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result'])
    const result = fields.find((f) => f.id === 'result')!
    // The preview keeps the +/-/@ lines (added AND removed) and drops the
    // unprefixed context lines.
    expect(result.text).toContain('needle-added-shown')
    expect(result.text).toContain('needle-removed-shown')
    expect(result.text).not.toContain('needle-context-invisible')
    // A scan over the real corpus agrees: the never-displayed needles find
    // nothing, the displayed one counts exactly once (in the preview field).
    const corpus = buildSearchCorpus([user('anchor'), item])
    const invisible = runSearch(corpus, 'needle-context-invisible')
    expect(invisible.ok && invisible.matches).toEqual([])
    const invisibleArgs = runSearch(corpus, 'args-needle-never-rendered')
    expect(invisibleArgs.ok && invisibleArgs.matches).toEqual([])
    const visible = runSearch(corpus, 'needle-added-shown')
    const expectedStart = result.text.indexOf('needle-added-shown')
    expect(visible.ok && visible.matches.map((m) => [m.itemKey === itemKeyOf(item), m.fieldId, m.start, m.end]))
      .toEqual([[true, 'result', expectedStart, expectedStart + 'needle-added-shown'.length]])
  })

  it('success without hunk headers renders static "File updated" chrome — no result field', () => {
    const item = writeCard({ result: 'ok\nplain output needle' })
    expect(extractFields(item).map((f) => f.id)).toEqual(['headerTitle'])
    const corpus = buildSearchCorpus([user('anchor'), item])
    const r = runSearch(corpus, 'plain output needle')
    expect(r.ok && r.matches).toEqual([])
  })

  it('error prints the FULL result through SearchMarkText — the full result is corpus', () => {
    const item = writeCard({ result: 'failed: boom\nhidden-on-success needle', status: 'error' })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result'])
    expect(fields.find((f) => f.id === 'result')!.text).toBe('failed: boom\nhidden-on-success needle')
    const corpus = buildSearchCorpus([user('anchor'), item])
    const r = runSearch(corpus, 'hidden-on-success needle')
    expect(r.ok && r.matches).toHaveLength(1)
  })

  it('running renders "Writing..." chrome only; awaiting_confirmation renders (and counts) the preview', () => {
    expect(extractFields(writeCard({ status: 'running' })).map((f) => f.id)).toEqual(['headerTitle'])
    const pending = writeCard({ result: diff, status: 'awaiting_confirmation' })
    expect(extractFields(pending).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    expect(extractFields(pending).find((f) => f.id === 'result')!.text).not.toContain('needle-stays-invisible')
  })

  it('the preview cap bounds the counted rows: matches past the displayed cap do not exist', () => {
    const lines = Array.from({ length: 50 }, (_, i) => `+added needle-${i}`)
    const item = writeCard({ result: ['@@ -1,50 +1,50 @@', ...lines].join('\n') })
    const corpus = buildSearchCorpus([user('anchor'), item])
    // The @@ header eats one preview slot, so needle-0..needle-28 display
    // (and count); needle-29 and beyond are past the cap and invisible.
    const r = runSearch(corpus, 'needle-')
    expect(r.ok && r.matches).toHaveLength(DIFF_PREVIEW_MAX_LINES - 1)
    const lost = runSearch(corpus, 'needle-29')
    expect(lost.ok && lost.matches).toEqual([])
  })
})

// Entry-listing bodies (SearchBody: glob / ripgrep / semantic_search /
// web_search; ListDirBody: list_directory) render the result ONE LINE PER
// NODE and drop blank lines from the display. The corpus counts exactly
// those display lines, joined with the SEGMENT separator, so runSearch
// scans the field segment-locally: a regex cannot count a cross-line match
// no per-line SearchMarkText node could ever highlight (see
// lib/lineResultTools.ts — the SAME splitter both bodies render through).
describe('entry-listing result honesty (extractFields mirrors SearchBody/ListDirBody)', () => {
  const listingCard = (toolName: string, overrides: Partial<Extract<DisplayItem, { kind: 'tool' }>>): DisplayItem => ({
    kind: 'tool', id: `tool-lr-${++seq}`, toolName, args: '{"path":"src"}', status: 'success', ...overrides,
  })

  it('list_directory counts exactly the non-blank display lines, segment-partitioned', () => {
    const item = listingCard('list_directory', { result: 'main.go\tfile\t1200\n\nsubdir/\tdir\t-\n' })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'result'])
    // The blank line never renders, so it never counts: the field is the
    // display lines joined on the NUL segment separator (not '\n').
    expect(fields.find((f) => f.id === 'result')!.text).toBe('main.go\tfile\t1200\u0000subdir/\tdir\t-')
  })

  it('a regex cannot count a cross-line match (segment-local scans)', () => {
    const item = listingCard('glob', { result: 'alpha.go\n\nbeta.ts\nwarning: walk capped' })
    const corpus = buildSearchCorpus([user('anchor'), item])
    const across = runSearch(corpus, 'alpha\\.go[\\s\\S]beta', { regex: true })
    expect(across.ok && across.matches).toEqual([])
    // A within-line occurrence still counts, at its rebased joined offset.
    const within = runSearch(corpus, 'beta')
    const fieldText = extractFields(item).find((f) => f.id === 'result')!.text
    expect(within.ok && within.matches.map((m) => [m.fieldId, m.start]))
      .toEqual([['result', fieldText.indexOf('beta')]])
  })

  it('an error status still counts (SearchBody renders diagnostics through the same line path)', () => {
    const item = listingCard('ripgrep', { result: 'glob error: malformed pattern\nsecond line', status: 'error' })
    expect(extractFields(item).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    const corpus = buildSearchCorpus([user('anchor'), item])
    const r = runSearch(corpus, 'malformed')
    expect(r.ok && r.matches).toHaveLength(1)
  })

  it('running renders chrome only — no result field', () => {
    expect(extractFields(listingCard('web_search', { status: 'running', result: 'partial' })).map((f) => f.id))
      .toEqual(['headerTitle'])
  })

  it('display lines come from the SAME splitter the bodies render (lib/lineResultTools)', () => {
    const result = 'one\n\n  \ntwo\n'
    expect(lineResultDisplayLines(result)).toEqual(['one', 'two'])
    for (const toolName of ['glob', 'ripgrep', 'semantic_search', 'web_search', 'list_directory']) {
      const item = listingCard(toolName, { result })
      expect(extractFields(item).find((f) => f.id === 'result')!.text).toBe('one\u0000two')
    }
  })
})

// MCPInputPanel parity (ADR-151, the ask_user discipline): the pending card
// renders the capped server question through FieldMarkedText (`message`);
// the settled ACCEPT card renders the capped persisted answer (`answer`);
// decline / cancel / a neutral settlement collapse to static chips (no
// fields). The server name, the form labels and the collapsed schema stay
// chrome (see lib/chatSearch.ts 'mcp_input').
describe('mcp_input renderer parity (extractFields mirrors MCPInputPanel)', () => {
  const mcpItem = (metadata?: Record<string, unknown>): Extract<DisplayItem, { kind: 'mcp_input' }> => ({
    kind: 'mcp_input',
    message: { ...msg('mcp_input', 'question'), metadata },
  })

  it('pending card: the question counts exactly the capped slice FieldMarkedText displays', () => {
    const long = 'deployment token '.repeat(500) // past MAX_MESSAGE_DISPLAY_CHARS
    const item = mcpItem({ request_id: 'r1', server: 'acme', message: long })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['message'])
    expect(fields[0]!.text).toBe(capUntrustedText(long))
    // A real corpus scan finds a within-cap occurrence under 'message'.
    const corpus = buildSearchCorpus([user('anchor'), item])
    const r = runSearch(corpus, 'token')
    expect(r.ok && r.matches.every((m) => m.itemKey === itemKeyOf(item) && m.fieldId === 'message')).toBe(true)
    expect(r.ok && r.matches.length).toBeGreaterThan(0)
  })

  it('settled accept card: the persisted answer counts, capped at the card display cap', () => {
    const answer = JSON.stringify({ token: 'x'.repeat(1000) })
    const item = mcpItem({ resolved: true, decision: 'accept', answer })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['answer'])
    expect(fields[0]!.text).toBe(capUntrustedText(answer, 400))
  })

  it('accept without a recorded answer renders "Answered" chrome only', () => {
    expect(extractFields(mcpItem({ resolved: true, decision: 'accept' }))).toEqual([])
  })

  it('decline/cancel and a neutral settlement (stale card without a decision) render chips only', () => {
    expect(extractFields(mcpItem({ resolved: true, decision: 'decline', server: 'acme' }))).toEqual([])
    expect(extractFields(mcpItem({ resolved: true, decision: 'cancel' }))).toEqual([])
    expect(extractFields(mcpItem({ resolved: true, decision: 'bogus' }))).toEqual([])
  })

  it('the server name, the form schema and an absent message stay chrome (never corpus fields)', () => {
    const schema = JSON.stringify({ type: 'object', properties: { region: { type: 'string', title: 'Region' } } })
    expect(extractFields(mcpItem({ request_id: 'r1', server: 'acme', schema })).map((f) => f.id)).toEqual([])
    const item = mcpItem({ request_id: 'r1', server: 'acme', message: 'pick region', schema })
    expect(extractFields(item).map((f) => f.id)).toEqual(['message'])
    expect(extractFields(item)[0]!.text).toBe('pick region')
  })
})

// MemoBody (update_checklist / declare_step_complete) and MemoryBody's
// store_fact render `result || <payload extracted from args>` — exactly one
// of the two texts is ever on screen, and the raw args JSON never renders.
// The corpus counts the SAME status-aware slice: args-derived payload only
// while the result is empty/absent, result only when it exists (see
// ARGS_PAYLOAD_TOOLS in lib/chatSearch.ts).
describe('memo/memory write-cards (extractFields mirrors MemoBody/MemoryBody)', () => {
  const writeCard = (toolName: string, overrides: Partial<Extract<DisplayItem, { kind: 'tool' }>>): DisplayItem => ({
    kind: 'tool', id: `tool-mm-${++seq}`, toolName, args: '{}', status: 'success', ...overrides,
  })

  it('store_fact with a result: only the result counts — the args payload is dead text', () => {
    const item = writeCard('store_fact', {
      args: '{"content":"args-payload-needle","keywords":["alpha"]}',
      result: 'Fact stored with keywords: alpha',
    })
    expect(extractFields(item).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    const corpus = buildSearchCorpus([user('anchor'), item])
    const payload = runSearch(corpus, 'args-payload-needle')
    expect(payload.ok && payload.matches).toEqual([])
    const stored = runSearch(corpus, 'Fact stored')
    expect(stored.ok && stored.matches).toHaveLength(1)
  })

  it('store_fact with an empty result: the args.content payload counts (under the args field)', () => {
    const item = writeCard('store_fact', { args: '{"content":"memory notes needle"}', result: '' })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'args'])
    expect(fields.find((f) => f.id === 'args')!.text).toBe('memory notes needle')
    // MemoryBody reads content ONLY — a todo_list arg never renders there.
    const withTodo = writeCard('store_fact', { args: '{"content":"c needle","todo_list":"t needle"}', result: '' })
    expect(extractFields(withTodo).find((f) => f.id === 'args')!.text).toBe('c needle')
    // The payload text is findable in the real corpus, under 'args'.
    const corpus = buildSearchCorpus([user('anchor'), item])
    const r = runSearch(corpus, 'memory notes')
    expect(r.ok && r.matches.map((m) => [m.fieldId])).toEqual([['args']])
  })

  it('update_checklist: result present → result only; result absent → the MemoBody payload slice', () => {
    const done = writeCard('update_checklist', {
      args: '{"todo_list":"write tests\nrun tests"}',
      result: 'Checklist updated: 2/2 done.',
    })
    expect(extractFields(done).map((f) => f.id)).toEqual(['headerTitle', 'result'])
    const pending = writeCard('update_checklist', { args: '{"todo_list":"write tests\\nrun tests"}' })
    expect(extractFields(pending).map((f) => f.id)).toEqual(['headerTitle', 'args'])
    expect(extractFields(pending).find((f) => f.id === 'args')!.text).toBe('write tests\nrun tests')
  })

  it('MemoBody payload preference: content first, todo_list fallback (the body truthiness)', () => {
    const both = writeCard('declare_step_complete', { args: '{"content":"c needle","todo_list":"t needle"}' })
    expect(extractFields(both).find((f) => f.id === 'args')!.text).toBe('c needle')
    const todoOnly = writeCard('declare_step_complete', { args: '{"todo_list":"t needle"}' })
    expect(extractFields(todoOnly).find((f) => f.id === 'args')!.text).toBe('t needle')
    // Empty-string content falls through to todo_list, like the body's ||.
    const emptyContent = writeCard('declare_step_complete', { args: '{"content":"","todo_list":"t needle"}' })
    expect(extractFields(emptyContent).find((f) => f.id === 'args')!.text).toBe('t needle')
  })

  it('running renders chrome only; malformed args count nothing', () => {
    expect(extractFields(writeCard('store_fact', { status: 'running', args: '{"content":"x"}' })).map((f) => f.id))
      .toEqual(['headerTitle'])
    const malformed = writeCard('update_checklist', { args: 'not json at all' })
    expect(extractFields(malformed).map((f) => f.id)).toEqual(['headerTitle'])
    // A parsedArgs record (what ToolCard passes the body) wins over raw args,
    // exactly like the bodies' `parsedArgs ?? tryParse(args)`.
    const preParsed = writeCard('store_fact', {
      args: '{"content":"raw needle"}', parsedArgs: { content: 'parsed needle' },
    })
    expect(extractFields(preParsed).find((f) => f.id === 'args')!.text).toBe('parsed needle')
  })
})

// GenericBody tools render their args as the shared `- key: value`
// projection (formatGenericArgs, lib/toolCardExtractors — the
// prettyJsonOrRaw pattern). The corpus counts exactly that projection,
// never the raw JSON: counting the JSON promised matches on syntax
// (`"reason":`) the projected display never shows.
describe('generic-body args projection (extractFields mirrors GenericBody)', () => {
  const generic = (overrides: Partial<Extract<DisplayItem, { kind: 'tool' }>>): DisplayItem => ({
    kind: 'tool', id: `tool-g-${++seq}`, toolName: 'wait', args: '{"seconds":5}', status: 'success', ...overrides,
  })

  it('counts the `- key: value` projection, not the raw JSON', () => {
    const item = generic({ args: '{"seconds":5,"reason":"npm settle"}' })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['headerTitle', 'args'])
    expect(fields.find((f) => f.id === 'args')!.text).toBe('- seconds: 5\n- reason: npm settle')
    // JSON syntax never renders in the projection display — not corpus.
    const corpus = buildSearchCorpus([user('anchor'), item])
    const rawSyntax = runSearch(corpus, '"reason"')
    expect(rawSyntax.ok && rawSyntax.matches).toEqual([])
    const shown = runSearch(corpus, 'npm settle')
    expect(shown.ok && shown.matches.map((m) => [m.fieldId])).toEqual([['args']])
  })

  it('malformed / non-object args fall back to the raw string, like the body', () => {
    expect(extractFields(generic({ args: 'not json at all' })).find((f) => f.id === 'args')!.text).toBe('not json at all')
    expect(extractFields(generic({ args: '[1,2]' })).find((f) => f.id === 'args')!.text).toBe('[1,2]')
  })

  it('parsedArgs wins over raw args, exactly like the body (parsedArgs ?? parse)', () => {
    const pre = generic({ args: '{"seconds":1}', parsedArgs: { seconds: 9, note: 'parsed needle' } })
    expect(extractFields(pre).find((f) => f.id === 'args')!.text).toBe('- seconds: 9\n- note: parsed needle')
  })

  it('object values render compact JSON inside the line projection', () => {
    const nested = generic({ args: '{"opts":{"a":1}}' })
    expect(extractFields(nested).find((f) => f.id === 'args')!.text).toBe('- opts: {"a":1}')
  })
})

describe('buildSearchCorpus', () => {
  it('emits one entry per DisplayItem (including text-free kinds)', () => {
    const items = itemOfEveryKind()
    const corpus = buildSearchCorpus(items)
    expect(corpus).toHaveLength(items.length)
    expect(new Set(corpus.map((e) => e.kind))).toEqual(new Set(items.map((it) => it.kind)))
  })

  it('SEARCH_CATEGORIES lists every category once, in checkbox order', () => {
    expect(SEARCH_CATEGORIES).toEqual(['messages', 'reasoning', 'tools', 'plans', 'system'])
  })

  /** The kind→category truth: kept as a shared table so the partition test
   *  below can regroup it without duplicating 25 entries. */
  const KIND_CATEGORY_TABLE: ReadonlyArray<[string, SearchCategory]> = [
    ['user', 'messages'],
    ['assistant', 'messages'],
    ['thought', 'reasoning'],
    ['thought_group', 'reasoning'],
    ['tool', 'tools'],
    ['plan_step', 'plans'],
    ['subagent', 'plans'],
    ['tool_confirm', 'system'],
    ['ask_user', 'system'],
    ['mcp_input', 'system'],
    ['step_limit', 'system'],
    ['autonomy_decision', 'system'],
    ['resume_action', 'system'],
    ['error', 'system'],
    ['service', 'system'],
    ['reflection', 'system'],
    ['step_finish', 'system'],
    ['context_compaction', 'system'],
    ['memory_read', 'system'],
    ['checklist', 'system'],
    ['plan_review', 'system'],
    ['goal_proposal', 'system'],
    ['goal_verdict', 'system'],
    ['goal_phase', 'system'],
    ['goal_suggestion', 'system'],
  ]

  it('categoryOf maps every DisplayItemKind to its block-type category (exhaustive)', () => {
    const expected = KIND_CATEGORY_TABLE
    const items = itemOfEveryKind()
    for (const [kind, category] of expected) {
      const item = items.find((it) => it.kind === kind)
      expect(item, `missing builder for kind ${kind}`).toBeDefined()
      expect(categoryOf(item!.kind), `category for ${kind}`).toBe(category)
    }
    expect(expected).toHaveLength(25)
  })

  it('categories partition the kind table (every checkbox non-empty, no overlaps)', () => {
    const byCategory = new Map<SearchCategory, string[]>()
    for (const [kind, category] of KIND_CATEGORY_TABLE) {
      const kinds = byCategory.get(category)
      if (kinds) kinds.push(kind)
      else byCategory.set(category, [kind])
    }
    // Every checkbox renders for a category that holds at least one block
    // type — an empty category would be a toggle that can never change the
    // result set (and SEARCH_CATEGORIES must not name one).
    expect([...byCategory.keys()].sort()).toEqual([...SEARCH_CATEGORIES].sort())
    for (const category of SEARCH_CATEGORIES) {
      expect(byCategory.get(category)?.length ?? 0, `kinds for ${category}`).toBeGreaterThan(0)
    }
    // Separability: each kind belongs to exactly one category, and the
    // classification is total — no block type is left without a checkbox.
    const kinds = KIND_CATEGORY_TABLE.map(([k]) => k)
    expect(new Set(kinds).size, 'no kind in two categories').toBe(kinds.length)
    expect(kinds).toHaveLength(25)
  })

  it('corpus entries carry their block-type category', () => {
    const corpus = buildSearchCorpus([user('x'), thought('y')])
    expect(corpus.map((e) => e.category)).toEqual(['messages', 'reasoning'])
  })

  it('classifies turn work (thoughts, tools, intermediate assistant) collapsed; user + final answer main', () => {
    const th = thought('looking for the bug')
    const tc = toolCard('all clean here')
    const corpus = buildSearchCorpus([
      user('find the bug'),
      th,
      tc,
      assistant('the bug was in auth'),
    ])
    expect(corpus.map((e) => `${e.itemKey}:${e.area}`)).toEqual([
      // user message: turn anchor, always main
      expect.stringMatching(/^m-\d+:main/),
      `${itemKeyOf(th)}:collapsed`, // thought — collapsible thought block
      `${itemKeyOf(tc)}:collapsed`, // tool card
      expect.stringMatching(/^m-\d+:main/), // final answer — tail
    ])
  })

  it('keeps unresolved action panels in the tail (main) and resolved ones in work (collapsed)', () => {
    const corpus = buildSearchCorpus([
      user('go'),
      confirm(false), // unresolved → lifted to tail
      assistant('done'),
      // a second turn with a resolved panel
      user('more'),
      confirm(true), // resolved → stays in the work region
      assistant('ok'),
    ])
    const areas = corpus.map((e) => `${e.kind}:${e.area}`)
    // splitTurnWork appends lifted panels AFTER the tail answer.
    expect(areas).toEqual([
      'user:main', 'assistant:main', 'tool_confirm:main',
      'user:main', 'tool_confirm:collapsed', 'assistant:main',
    ])
  })

  it('puts pinned plan_step/subagent headers in main and their children in collapsed', () => {
    const childThought = thought('nested work')
    const childChecklist: DisplayItem = {
      kind: 'checklist', id: 'cl-step', stepId: 'step_1',
      items: [{ text: 'check the pin', checked: false }], active: true,
    }
    const corpus = buildSearchCorpus([
      user('run it'),
      planStep([childThought, childChecklist]),
      subagent([assistant('sub answer')]),
      assistant('done'),
    ])
    expect(corpus.map((e) => `${e.kind}:${e.area}`)).toEqual([
      'user:main',
      'plan_step:main', 'thought:collapsed', 'checklist:collapsed',
      'subagent:main', 'assistant:collapsed',
      'assistant:main',
    ])
  })

  it('preserves flattened tree order (corpus order = rendered stream order)', () => {
    const u1 = user('first question')
    const w = thought('work')
    const a1 = assistant('first answer')
    const u2 = user('second question')
    const a2 = assistant('second answer')
    const corpus = buildSearchCorpus([u1, w, planStep([]), a1, u2, subagent([]), a2])
    expect(keys(corpus)).toEqual([
      itemKeyOf(u1), itemKeyOf(w), 'ps-1', itemKeyOf(a1),
      itemKeyOf(u2), 'sub-1', itemKeyOf(a2),
    ])
  })

  it('suffixes duplicate itemKeys instead of colliding', () => {
    const a: DisplayItem = thought('one', 'dup')
    const b: DisplayItem = thought('two', 'dup')
    const corpus = buildSearchCorpus([a, b])
    expect(keys(corpus)).toEqual(['dup', 'dup#2'])
    expect(itemKeyOf(a)).toBe('dup')
  })
})

// --- runSearch ---

describe('runSearch', () => {
  const corpus = buildSearchCorpus([
    user('find the Bug'),
    thought('the Bug hides'),
    toolCard('all clean here'),
    assistant('Bug fixed, bug gone'),
  ])

  it('finds ordered matches across the corpus (tree order), several per item by start offset', () => {
    const r = runSearch(corpus, 'bug')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    // corpus order: user, thought, tool(none), assistant(2 matches by offset)
    expect(r.matches.map((m) => m.itemKey)).toEqual([
      corpus[0]!.itemKey, corpus[1]!.itemKey, corpus[3]!.itemKey, corpus[3]!.itemKey,
    ])
    const [firstInAssistant, secondInAssistant] = r.matches.slice(2)
    expect(firstInAssistant!.start).toBeLessThan(secondInAssistant!.start)
    expect(secondInAssistant!.end).toBeGreaterThan(secondInAssistant!.start)
  })

  it('returns counts per itemKey', () => {
    const r = runSearch(corpus, 'bug')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.countsByItem.get(corpus[3]!.itemKey)).toBe(2)
    expect(r.countsByItem.get(corpus[0]!.itemKey)).toBe(1)
    expect(r.countsByItem.get(corpus[2]!.itemKey)).toBeUndefined()
  })

  it('honors the caseSensitive flag', () => {
    const cs = runSearch(corpus, 'Bug', { caseSensitive: true })
    expect(cs.ok).toBe(true)
    if (!cs.ok) return
    // 'Bug' exact case: user('Bug'), thought('Bug'), assistant('Bug') — lowercase 'bug' skipped
    expect(cs.matches.map((m) => m.itemKey)).toEqual([corpus[0]!.itemKey, corpus[1]!.itemKey, corpus[3]!.itemKey])
    const ci = runSearch(corpus, 'BUG')
    expect(ci.ok).toBe(true)
    if (!ci.ok) return
    expect(ci.matches).toHaveLength(4) // case-insensitive default
  })

  it('treats the query literally by default (regex metacharacters inert)', () => {
    const c = buildSearchCorpus([user('a.b and axb')])
    const r = runSearch(c, 'a.b')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toHaveLength(1)
    expect(r.matches[0]!.start).toBe(0)
    expect(r.matches[0]!.end).toBe(3)
  })

  it('supports regex mode', () => {
    const c = buildSearchCorpus([user('foo123 bar456')])
    const r = runSearch(c, '[a-z]+\\d+', { regex: true })
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches.map((m) => [m.start, m.end])).toEqual([[0, 6], [7, 13]])
  })

  it('returns a typed error for an invalid regex (never throws)', () => {
    const r = runSearch(corpus, '([unclosed', { regex: true })
    expect(r.ok).toBe(false)
    if (r.ok) return
    expect(r.error.code).toBe('invalid_regex')
    expect(r.error.message.length).toBeGreaterThan(0)
  })

  it('reports a JS-valid but RE2-unsupported pattern as a typed error with the engine note', () => {
    // Lookahead does not exist in the RE2 engine (lib/searchMatcher.ts) — the
    // pattern must FAIL COMPILATION with a pointed message, never hang.
    const r = runSearch(corpus, 'Bug(?= fixed)', { regex: true })
    expect(r.ok).toBe(false)
    if (r.ok) return
    expect(r.error.code).toBe('invalid_regex')
    expect(r.error.message).toContain('RE2')
  })

  it('completes a classically catastrophic pattern in bounded time (linear engine)', () => {
    // `(a+)+$` over a long a-run freezes the native backtracking engine
    // inside a single exec call; the RE2 engine matches it linearly. This is
    // the canary against regressing to RegExp: a hang fails the test's
    // timeout, the wall-clock bound catches a merely-slow engine.
    const evil = buildSearchCorpus([assistant('a'.repeat(400))])
    const started = Date.now()
    const r = runSearch(evil, '(a+)+$', { regex: true })
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toEqual([
      { itemKey: r.matches[0]!.itemKey, fieldId: 'content', start: 0, end: 400 },
    ])
    expect(Date.now() - started).toBeLessThan(2000)
  })

  it('returns a typed error for an overlong query', () => {
    const r = runSearch(corpus, 'x'.repeat(MAX_QUERY_LENGTH + 1))
    expect(r.ok).toBe(false)
    if (r.ok) return
    expect(r.error.code).toBe('query_too_long')
  })

  it('accepts a query at exactly the length limit', () => {
    const r = runSearch(corpus, 'x'.repeat(MAX_QUERY_LENGTH))
    expect(r.ok).toBe(true)
  })

  it('returns zero matches (not an error) for an empty query', () => {
    const r = runSearch(corpus, '')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toEqual([])
    expect(r.countsByItem.size).toBe(0)
  })

  it('filters by block-type categories (omitted set = every category)', () => {
    const all = runSearch(corpus, 'bug')
    const messages = runSearch(corpus, 'bug', { categories: new Set<SearchCategory>(['messages']) })
    const reasoning = runSearch(corpus, 'bug', { categories: new Set<SearchCategory>(['reasoning']) })
    const tools = runSearch(corpus, 'bug', { categories: new Set<SearchCategory>(['tools']) })
    expect(all.ok && messages.ok && reasoning.ok && tools.ok).toBe(true)
    if (!all.ok || !messages.ok || !reasoning.ok || !tools.ok) return
    // messages: user + assistant (2 matches in the answer) — the thought drops out
    expect(messages.matches.map((m) => m.itemKey)).toEqual([corpus[0]!.itemKey, corpus[3]!.itemKey, corpus[3]!.itemKey])
    // reasoning: only the collapsed thought
    expect(reasoning.matches.map((m) => m.itemKey)).toEqual([corpus[1]!.itemKey])
    // tools: the tool card has no 'bug' anywhere
    expect(tools.matches).toHaveLength(0)
    expect(all.matches.length).toBe(messages.matches.length + reasoning.matches.length)
  })

  it('a plans filter covers plan/subagent entries; children keep their own category', () => {
    const child = thought('JWT token work')
    const c = buildSearchCorpus([user('start'), planStep([child])])
    const plans = runSearch(c, 'JWT', { categories: new Set<SearchCategory>(['plans']) })
    const reasoning = runSearch(c, 'JWT', { categories: new Set<SearchCategory>(['reasoning']) })
    expect(plans.ok && reasoning.ok).toBe(true)
    if (!plans.ok || !reasoning.ok) return
    // The plan entry itself: description 'add JWT' (title has no JWT).
    expect(plans.matches.map((m) => m.itemKey)).toEqual(['ps-1'])
    // The child thought inside the plan keeps its own kind's category.
    expect(reasoning.matches.map((m) => m.itemKey)).toEqual([itemKeyOf(child)])
  })

  it('skips zero-length regex matches without hanging', () => {
    const c = buildSearchCorpus([user('xx')])
    const r = runSearch(c, 'x*', { regex: true })
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toEqual([{ itemKey: c[0]!.itemKey, fieldId: 'content', start: 0, end: 2 }])
  })

  it('caps results at MAX_MATCHES while preserving order', () => {
    const c = buildSearchCorpus([user('ab'.repeat(6000))])
    const r = runSearch(c, 'ab')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toHaveLength(MAX_MATCHES)
    expect(r.matches[0]!.start).toBe(0)
    const last = r.matches[MAX_MATCHES - 1]!
    expect(last.end).toBe(last.start + 2)
    expect(r.countsByItem.get(c[0]!.itemKey)).toBe(MAX_MATCHES)
  })
})

describe('pending-action panel parity (extractFields mirrors what each panel renders)', () => {
  /** Message-backed panel item with metadata (the panel kinds are message-backed).
   *  resume_action's message type is `task_failed_resumable`, the rest match 1:1. */
  const PANEL_MSG_TYPES = {
    tool_confirm: 'tool_confirm',
    ask_user: 'ask_user',
    step_limit: 'step_limit',
    resume_action: 'task_failed_resumable',
    goal_proposal: 'goal_proposal',
  } as const
  type PanelKind = keyof typeof PANEL_MSG_TYPES
  const panelItem = (kind: PanelKind, content: string, metadata?: Record<string, unknown>): DisplayItem =>
    ({ kind, message: { ...msg(PANEL_MSG_TYPES[kind], content), metadata } }) as DisplayItem

  it('tool_confirm pending: tool + trimmed reason + args one field per formatted line', () => {
    const args = JSON.stringify({ command: 'npm test' })
    const item = panelItem('tool_confirm', 'allow?', { tool: 'bash_exec', reasoning: '  mutating command  ', args })
    const fields = extractFields(item)
    expect(fields.map((f) => f.id)).toEqual(['tool', 'reason', 'args.0', 'args.1', 'args.2'])
    const byId = new Map(fields.map((f) => [f.id, f.text]))
    expect(byId.get('tool')).toBe('bash_exec')
    expect(byId.get('reason')).toBe('mutating command')
    // Pretty-printed JSON, one corpus field per rendered ArgLine, via the
    // SAME formatter the card renders through (lib/toolConfirmText).
    const lines = formatToolConfirmArgs(args).split('\n')
    expect(byId.get('args.0')).toBe(lines[0])
    expect(byId.get('args.1')).toBe(lines[1])
    expect(byId.get('args.1')).toContain('npm test')
    expect(byId.get('args.2')).toBe(lines[2])
  })

  it('tool_confirm settled (decided or stale-dismissed): only the tool name the chip shows', () => {
    const base = { tool: 'bash_exec', reasoning: 'why', args: '{"command":"npm test"}' }
    const decided = panelItem('tool_confirm', 'allow?', { ...base, resolved: true, decision: 'confirmed' })
    const dismissed = panelItem('tool_confirm', 'allow?', { ...base, resolved: true })
    expect(extractFields(decided).map((f) => f.id)).toEqual(['tool'])
    expect(extractFields(dismissed).map((f) => f.id)).toEqual(['tool'])
    // The hidden args/reason text must not be findable — it renders nowhere.
    const r = runSearch(buildSearchCorpus([decided]), 'npm')
    expect(r.ok && r.matches.length === 0).toBe(true)
  })

  it('ask_user pending: question + option labels/descriptions; resolved: only the answer', () => {
    const md = {
      request_id: 'req-1',
      questions: [{
        id: 'q1',
        question: 'Which framework?',
        options: [{ label: 'Vite', value: 'vite', description: 'faster dev' }, { label: 'Webpack', value: 'wp' }],
      }],
    }
    const pending = panelItem('ask_user', 'pick one', md)
    expect(extractFields(pending).map((f) => f.id)).toEqual([
      'questions.0.question',
      'questions.0.options.0.label',
      'questions.0.options.0.description',
      'questions.0.options.1.label',
    ])
    const resolved = panelItem('ask_user', 'pick one', { ...md, resolved: true, answer: 'Vite; Custom: webpack' })
    const fields = extractFields(resolved)
    expect(fields.map((f) => f.id)).toEqual(['answer'])
    expect(fields[0]!.text).toBe('Vite; Custom: webpack')
  })

  it('step_limit: pending shows the reason; settled chips and the static fallback are chrome', () => {
    const pending = panelItem('step_limit', 'limit', { request_id: 'r', reason: 'circuit breaker: flaky tests' })
    expect(extractFields(pending).map((f) => [f.id, f.text])).toEqual([['reason', 'circuit breaker: flaky tests']])
    const noReason = panelItem('step_limit', 'limit', { request_id: 'r' })
    expect(extractFields(noReason)).toEqual([])
    const resolved = panelItem('step_limit', 'limit', { resolved: true, decision: 'allow_once', reason: 'circuit breaker' })
    expect(extractFields(resolved)).toEqual([])
  })

  it('resume_action: pending banner shows content; settled chips and stale-dismissed are empty', () => {
    const pending = panelItem('resume_action', 'backend crashed: panic in handler')
    expect(extractFields(pending).map((f) => f.id)).toEqual(['content'])
    const resumed = panelItem('resume_action', 'backend crashed', { resolved: true, decision: 'resumed' })
    const stale = panelItem('resume_action', 'backend crashed', { resolved: true })
    expect(extractFields(resumed)).toEqual([])
    expect(extractFields(stale)).toEqual([])
  })

  it('goal_proposal: textarea drafts stay unmarked corpus; only the pending error line is a field', () => {
    const pending = panelItem('goal_proposal', 'goal', {
      request_id: 'r', condition: 'tests pass with npm ci', verify: 'go test ./...', error: 'Failed to approve goal',
    })
    const fields = extractFields(pending)
    // condition/verify live in TEXTAREA values — no DOM text node can host a
    // mark, so counting them would promise unlightable matches.
    expect(fields.map((f) => f.id)).toEqual(['error'])
    expect(fields[0]!.text).toBe('Failed to approve goal')
    const noError = panelItem('goal_proposal', 'goal', { request_id: 'r', condition: 'c', verify: 'v' })
    expect(extractFields(noError)).toEqual([])
    const noRequest = panelItem('goal_proposal', 'goal', {})
    expect(extractFields(noRequest)).toEqual([])
    const resolved = panelItem('goal_proposal', 'goal', { request_id: 'r', resolved: true, decision: 'approve', error: 'x' })
    expect(extractFields(resolved)).toEqual([])
  })

  it('goal_suggestion: only the pending card (with a request id) exposes the reason line', () => {
    const pending: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: false, request_id: 'gs-1' } },
      reason: 'fits goal mode',
    }
    expect(extractFields(pending).map((f) => [f.id, f.text])).toEqual([['reason', 'fits goal mode']])
    // The pending panel also renders a runtime error line when the accept /
    // decline RPC failed (metadata.error — the same slice shape as
    // goal_proposal's).
    const withError: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: false, request_id: 'gs-1', error: 'Failed to enable goal mode' } },
      reason: 'fits goal mode',
    }
    expect(extractFields(withError).map((f) => [f.id, f.text])).toEqual([
      ['reason', 'fits goal mode'],
      ['error', 'Failed to enable goal mode'],
    ])
    // No request id → the panel renders nothing at all (renderer returns null).
    const noRequest: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: false } },
      reason: 'fits goal mode',
    }
    expect(extractFields(noRequest)).toEqual([])
    // Resolved states collapse to static chips — the reason never renders.
    const accepted: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: true, decision: 'accept' } },
      reason: 'fits goal mode',
    }
    expect(extractFields(accepted)).toEqual([])
    // ...and a resolved card stays field-free even with an error persisted.
    const acceptedWithError: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: true, decision: 'accept', error: 'Failed to enable goal mode' } },
      reason: 'fits goal mode',
    }
    expect(extractFields(acceptedWithError)).toEqual([])
    const dismissed: DisplayItem = {
      kind: 'goal_suggestion',
      message: { ...msg('goal_suggestion', 'try goal mode'), metadata: { resolved: true } },
      reason: 'fits goal mode',
    }
    expect(extractFields(dismissed)).toEqual([])
  })

  it('a pending tool_confirm is searchable corpus: npm lands in an args line (system category)', () => {
    const item = panelItem('tool_confirm', 'allow?', { tool: 'bash_exec', args: '{"command":"npm test"}' })
    const c = buildSearchCorpus([item])
    const r = runSearch(c, 'npm')
    expect(r.ok).toBe(true)
    if (!r.ok) return
    expect(r.matches).toHaveLength(1)
    expect(r.matches[0]!.fieldId.startsWith('args.')).toBe(true)
    expect(r.matches[0]!.itemKey).toBe(itemKeyOf(item))
  })
})
