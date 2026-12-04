// Unit tests for the pure chat-search matcher (lib/chatSearch.ts): text
// extraction over every DisplayItem kind, main/collapsed area
// classification via the real turn segmentation, corpus ordering, and the
// typed-outcome runSearch (case sensitivity, regex, scope, caps).
import { describe, it, expect } from 'vitest'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'
import {
  buildSearchCorpus,
  extractFields,
  itemKeyOf,
  runSearch,
  MAX_MATCHES,
  MAX_QUERY_LENGTH,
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
    { kind: 'goal_suggestion', message: msg('goal_suggestion', 'try goal mode'), reason: 'fits goal mode' },
    { kind: 'goal_verdict', message: msg('goal_verdict', 'verdict'), verdict: 'not_met', attempt: 1, reason: 'claim rejected' },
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
      ['thought_group', ['thoughts.0', 'thoughts.1', 'thoughts.1.reasoning']],
      ['tool', ['toolName', 'args', 'result']],
      ['tool_confirm', ['content']],
      ['ask_user', ['content']],
      ['step_limit', ['content']],
      ['resume_action', ['content']],
      ['error', ['content']],
      ['service', ['content']],
      ['plan_step', ['title', 'description']],
      ['subagent', ['title']],
      ['reflection', ['summary', 'suggestedAction', 'rootCause', 'failureAnalysis', 'actionPlan', 'reasoning', 'hypotheses.0', 'hypotheses.1']],
      ['step_finish', []],
      ['context_compaction', []],
      ['memory_read', ['content']],
      ['checklist', ['items.0', 'items.1']],
      ['plan_review', ['content']],
      ['autonomy_decision', ['content']],
      ['goal_proposal', ['content', 'condition', 'verify']],
      ['goal_suggestion', ['content', 'reason']],
      ['goal_verdict', ['content', 'reason']],
    ]
    const items = itemOfEveryKind()
    for (const [kind, fieldIds] of expected) {
      const item = items.find((it) => it.kind === kind)
      expect(item, `missing builder for kind ${kind}`).toBeDefined()
      expect(extractFields(item!).map((f) => f.id), `field ids for ${kind}`).toEqual(fieldIds)
    }
    expect(expected).toHaveLength(23)
  })

  it('includes optional fields only when present (thought.reasoning, tool.result, plan_step.error)', () => {
    expect(extractFields(thought('only content')).map((f) => f.id)).toEqual(['content'])
    expect(extractFields(toolCard(undefined)).map((f) => f.id)).toEqual(['toolName', 'args'])
    const step: DisplayItem = { ...planStep([]), error: 'step blew up' }
    expect(extractFields(step).map((f) => f.id)).toEqual(['title', 'description', 'error'])
  })
})

// --- buildSearchCorpus: coverage, classification, ordering ---

describe('buildSearchCorpus', () => {
  it('emits one entry per DisplayItem (including text-free kinds)', () => {
    const items = itemOfEveryKind()
    const corpus = buildSearchCorpus(items)
    expect(corpus).toHaveLength(items.length)
    expect(new Set(corpus.map((e) => e.kind))).toEqual(new Set(items.map((it) => it.kind)))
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

  it('filters by scope (main / collapsed / all)', () => {
    const all = runSearch(corpus, 'bug')
    const main = runSearch(corpus, 'bug', { scope: 'main' })
    const collapsed = runSearch(corpus, 'bug', { scope: 'collapsed' })
    expect(all.ok && main.ok && collapsed.ok).toBe(true)
    if (!all.ok || !main.ok || !collapsed.ok) return
    expect(main.matches.map((m) => m.itemKey)).toEqual([corpus[0]!.itemKey, corpus[3]!.itemKey, corpus[3]!.itemKey])
    expect(collapsed.matches.map((m) => m.itemKey)).toEqual([corpus[1]!.itemKey])
    expect(all.matches.length).toBe(main.matches.length + collapsed.matches.length)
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
