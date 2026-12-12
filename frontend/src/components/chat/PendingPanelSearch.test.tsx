// @vitest-environment jsdom
// Renderer-side search tests for the pending-action panels: every corpus
// field lib/chatSearch emits for these kinds must light up a mark in the
// panel that renders it (one field ↔ one FieldMarkedText node), and settled
// states must render plain (their corpus is chrome-only or name-only).
import { act, type ReactNode } from 'react'
import { createRoot, type Root } from 'react-dom/client'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'
import type { DisplayItem } from '@/types/messages'
import { ToolConfirmation } from './ToolConfirmation'
import { AskUserPanel } from './AskUserPanel'
import { StepLimitPrompt } from './StepLimitPrompt'
import { ResumeActionPanel } from './ResumeActionPanel'
import { GoalProposalPanel } from './GoalProposalPanel'
import { PlanApprovalPanel } from './PlanApprovalPanel'
import { GoalSuggestionPanel } from './GoalSuggestionPanel'
import { MCPInputPanel } from './MCPInputPanel'
import { SearchHighlightContext, type SearchRenderState } from './SearchHighlightContext'
import { useSessionStore } from '@/stores/sessionStore'
import { extractFields, itemKeyOf } from '@/lib/chatSearch'
import { capUntrustedText } from '@/lib/mcpInputSchema'
import { formatToolConfirmArgs } from '@/lib/toolConfirmText'

/** resume_action's message type is `task_failed_resumable`; the rest match 1:1. */
const PANEL_MSG_TYPES = {
  tool_confirm: 'tool_confirm',
  ask_user: 'ask_user',
  mcp_input: 'mcp_input',
  step_limit: 'step_limit',
  resume_action: 'task_failed_resumable',
  goal_proposal: 'goal_proposal',
} as const
type PanelKind = keyof typeof PANEL_MSG_TYPES

let seq = 0
function panelItem(kind: PanelKind, content: string, metadata?: Record<string, unknown>): DisplayItem {
  return { kind, message: { id: `pm-${++seq}`, sessionId: 's1', type: PANEL_MSG_TYPES[kind], content, timestamp: seq, metadata } } as DisplayItem
}

/** Render state whose ONLY match lives on (itemKey, fieldId) → that field's
 *  marks render (the first/only occurrence as the active one), every other
 *  field of the same item stays plain. */
const stateFor = (itemKey: string, fieldId: string, query: string): SearchRenderState => ({
  query,
  caseSensitive: false,
  regex: false,
  results: [{ itemKey, fieldId, start: 0, end: query.length }],
  activeIndex: 0,
})

const NO_MATCH: SearchRenderState = {
  query: 'zzz-not-present',
  caseSensitive: false,
  regex: false,
  results: [],
  activeIndex: 0,
}

let root: Root | null = null

function render(node: ReactNode, state: SearchRenderState): HTMLElement {
  const container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root!.render(
      <SearchHighlightContext.Provider value={state}>{node}</SearchHighlightContext.Provider>,
    )
  })
  return container
}

const activeMarks = (c: HTMLElement) => c.querySelectorAll('mark[data-search-mark="active"]')
const anyMarks = (c: HTMLElement) => c.querySelectorAll('mark[data-search-mark]')

describe('pending-action panels render a mark for every counted field', () => {
  beforeEach(() => {
    document.body.replaceChildren()
    useSessionStore.setState({ activeSessionId: 's1' })
  })

  afterEach(() => {
    act(() => root?.unmount())
    root = null
    document.body.replaceChildren()
  })

  it('ToolConfirmation pending: the npm args line carries the active mark; other lines stay plain', () => {
    const args = JSON.stringify({ command: 'npm test', cwd: '/repo' })
    const item = panelItem('tool_confirm', 'allow?', { tool: 'bash_exec', reasoning: 'mutating', args, confirm_id: 'c1' })
    const lines = formatToolConfirmArgs(args).split('\n')
    const hitLine = lines.findIndex((l) => l.includes('npm'))
    expect(hitLine).toBeGreaterThanOrEqual(0)
    const key = itemKeyOf(item)
    const c = render(<ToolConfirmation item={item as Extract<DisplayItem, { kind: 'tool_confirm' }>} />, stateFor(key, `args.${hitLine}`, 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toContain('npm')
    // Every rendered line equals its corpus field text (shared formatter).
    const renderedLines = Array.from(c.querySelectorAll('pre code > span')).map((s) => s.textContent ?? '')
    expect(renderedLines).toEqual(lines)
    // Corpus and renderer agree on the per-line field ids.
    const corpusArgFields = extractFields(item).filter((f) => f.id.startsWith('args.'))
    expect(corpusArgFields.map((f) => f.text)).toEqual(lines)
  })

  it('ToolConfirmation resolved chip: the tool name marks on the tool field', () => {
    const item = panelItem('tool_confirm', 'allow?', { tool: 'bash_exec', resolved: true, decision: 'confirmed' })
    const c = render(<ToolConfirmation item={item as Extract<DisplayItem, { kind: 'tool_confirm' }>} />, stateFor(itemKeyOf(item), 'tool', 'bash_exec'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('bash_exec')
  })

  it('ToolConfirmation with a non-target search renders plain', () => {
    const item = panelItem('tool_confirm', 'allow?', { tool: 'bash_exec', args: '{"command":"npm test"}', confirm_id: 'c1' })
    const c = render(<ToolConfirmation item={item as Extract<DisplayItem, { kind: 'tool_confirm' }>} />, NO_MATCH)
    expect(anyMarks(c)).toHaveLength(0)
  })

  it('AskUserPanel pending: the question marks; option labels stay plain unless targeted', () => {
    const item = panelItem('ask_user', 'pick one', {
      request_id: 'r1',
      questions: [{ id: 'q1', question: 'Which framework for npm scripts?', options: [{ label: 'Vite', value: 'vite' }] }],
    })
    const c = render(<AskUserPanel item={item as Extract<DisplayItem, { kind: 'ask_user' }>} />, stateFor(itemKeyOf(item), 'questions.0.question', 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('npm')
    expect(c.textContent).toContain('Vite')
  })

  it('AskUserPanel resolved chip: the persisted answer marks on the answer field', () => {
    const item = panelItem('ask_user', 'pick one', { resolved: true, answer: 'Vite because npm workspaces' })
    const c = render(<AskUserPanel item={item as Extract<DisplayItem, { kind: 'ask_user' }>} />, stateFor(itemKeyOf(item), 'answer', 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('npm')
  })

  it('StepLimitPrompt pending: the circuit-breaker reason marks', () => {
    const item = panelItem('step_limit', 'limit', { request_id: 'r1', reason: 'npm suite flakiness detected', current_step: 3, max_steps: 20 })
    const c = render(<StepLimitPrompt item={item as Extract<DisplayItem, { kind: 'step_limit' }>} />, stateFor(itemKeyOf(item), 'reason', 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('npm')
  })

  it('ResumeActionPanel pending banner: the failure content marks', () => {
    const item = panelItem('resume_action', 'backend crashed during npm install')
    const c = render(<ResumeActionPanel item={item as Extract<DisplayItem, { kind: 'resume_action' }>} />, stateFor(itemKeyOf(item), 'content', 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('npm')
  })

  it('GoalProposalPanel pending: the runtime error line marks (textarea drafts are not corpus)', () => {
    const item = {
      kind: 'goal_proposal',
      message: { id: `pm-${++seq}`, sessionId: 's1', type: 'goal_proposal', content: 'goal', timestamp: seq, metadata: { request_id: 'r1', error: 'Failed to approve goal' } },
      condition: 'tests pass',
      verify: 'npm test',
      verification_mode: 'executable',
    } as Extract<DisplayItem, { kind: 'goal_proposal' }>
    const c = render(<GoalProposalPanel item={item} />, stateFor(itemKeyOf(item), 'error', 'approve'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('approve')
    // The textarea value renders the draft WITHOUT marks — controlled inputs
    // have no DOM text node for the mark pipeline.
    const textarea = c.querySelector('textarea')
    expect(textarea?.value).toBe('tests pass')
    expect(textarea?.querySelectorAll('mark')).toHaveLength(0)
  })

  it('PlanApprovalPanel pending: the runtime error line marks (the counted field is markable)', () => {
    const item = {
      kind: 'plan_review',
      message: { id: `pm-${++seq}`, sessionId: 's1', type: 'plan_review', content: '# Plan for npm workspaces', timestamp: seq, metadata: { request_id: 'r1', error: 'Failed to send approval response' } },
    } as Extract<DisplayItem, { kind: 'plan_review' }>
    const c = render(<PlanApprovalPanel item={item} />, stateFor(itemKeyOf(item), 'error', 'approval'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('approval')
  })

  it('PlanApprovalPanel pending: the plan body marks under its content field', () => {
    const item = {
      kind: 'plan_review',
      message: { id: `pm-${++seq}`, sessionId: 's1', type: 'plan_review', content: '# Plan for npm workspaces', timestamp: seq, metadata: { request_id: 'r1', error: 'Failed to send approval response' } },
    } as Extract<DisplayItem, { kind: 'plan_review' }>
    const c = render(<PlanApprovalPanel item={item} />, stateFor(itemKeyOf(item), 'content', 'workspaces'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('workspaces')
    // The non-targeted error line stays plain.
    expect(c.textContent).toContain('Failed to send approval response')
    expect(c.querySelectorAll('mark[data-search-mark]')).toHaveLength(1)
  })

  it('GoalSuggestionPanel pending: the runtime error line marks (same shape as goal_proposal)', () => {
    const item = {
      kind: 'goal_suggestion',
      message: { id: `pm-${++seq}`, sessionId: 's1', type: 'goal_suggestion', content: 'suggest', timestamp: seq, metadata: { request_id: 'r1', error: 'Failed to enable goal mode' } },
      reason: 'tests keep failing on npm ci',
    } as unknown as Extract<DisplayItem, { kind: 'goal_suggestion' }>
    const key = itemKeyOf(item)
    // The error field is markable…
    const c = render(<GoalSuggestionPanel item={item} />, stateFor(key, 'error', 'enable'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('enable')
    // …and the non-targeted reason line stays plain (one mark total).
    expect(c.textContent).toContain('tests keep failing on npm ci')
    expect(c.querySelectorAll('mark[data-search-mark]')).toHaveLength(1)
  })

  it('MCPInputPanel pending: the capped server question marks on the message field', () => {
    const item = panelItem('mcp_input', 'question', { request_id: 'r1', server: 'acme', message: 'Provide the npm deploy token' })
    const c = render(<MCPInputPanel item={item as Extract<DisplayItem, { kind: 'mcp_input' }>} />, stateFor(itemKeyOf(item), 'message', 'token'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('token')
  })

  it('MCPInputPanel pending: the message corpus field is the capped slice the node displays', () => {
    const long = 'deployment token '.repeat(500)
    const item = panelItem('mcp_input', 'question', { request_id: 'r1', server: 'acme', message: long })
    expect(extractFields(item).find((f) => f.id === 'message')!.text).toBe(capUntrustedText(long))
  })

  it('MCPInputPanel settled accept: the capped answer marks on the answer field', () => {
    const item = panelItem('mcp_input', 'question', { resolved: true, decision: 'accept', answer: '{"token":"npm-value"}' })
    const c = render(<MCPInputPanel item={item as Extract<DisplayItem, { kind: 'mcp_input' }>} />, stateFor(itemKeyOf(item), 'answer', 'npm'))
    expect(activeMarks(c)).toHaveLength(1)
    expect(activeMarks(c)[0]!.textContent).toBe('npm')
  })

  it('MCPInputPanel settled decline: static chips render plain (no corpus fields)', () => {
    const decline = panelItem('mcp_input', 'question', { resolved: true, decision: 'decline', server: 'acme' })
    expect(extractFields(decline)).toEqual([])
    const c = render(<MCPInputPanel item={decline as Extract<DisplayItem, { kind: 'mcp_input' }>} />, NO_MATCH)
    expect(anyMarks(c)).toHaveLength(0)
  })
})
