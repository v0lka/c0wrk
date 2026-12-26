import { describe, it, expect } from 'vitest'
import { splitTurnWork, type TurnWorkSplit } from '@/lib/turnWork'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

let seq = 0
function mkMsg(type: ChatMessageUI['type'], content: string): ChatMessageUI {
  seq++
  return { id: `msg-${seq}`, sessionId: 's1', type, content, timestamp: seq }
}

// Every DisplayItem variant carries either `id` or `message.id`.
function idsOf(items: DisplayItem[]): string[] {
  return items.map(it => ('message' in it ? it.message.id : it.id))
}

// The segments of a split as flat [work…, pinned…] rows per segment, for
// compact assertions over the multi-segment shapes.
function segRows(split: TurnWorkSplit): Array<{ work: string[]; pinned: string[] }> {
  return split.segments.map(seg => ({ work: idsOf(seg.work), pinned: idsOf(seg.pinned) }))
}

const user = (content = 'question') => ({ kind: 'user', message: mkMsg('user', content) }) as DisplayItem
const assistant = (content = 'answer') => ({ kind: 'assistant', message: mkMsg('assistant', content) }) as DisplayItem
const thought = () => ({ kind: 'thought', id: `th-${++seq}`, stepNum: 1, content: 'thinking' }) as DisplayItem
const tool = () => ({ kind: 'tool', id: `tool-${++seq}`, toolName: 'bash', args: 'ls', status: 'success' }) as DisplayItem
const service = () => ({ kind: 'service', id: `svc-${++seq}`, variant: 'status', content: 'Working…' }) as DisplayItem
const errorItem = () => ({ kind: 'error', message: mkMsg('error', 'boom') }) as DisplayItem
const toolConfirm = () => ({ kind: 'tool_confirm', message: mkMsg('tool_confirm', 'Allow bash?') }) as DisplayItem
const askUser = () => ({ kind: 'ask_user', message: mkMsg('ask_user', 'Which one?') }) as DisplayItem
const mcpInput = () => ({ kind: 'mcp_input', message: mkMsg('mcp_input', 'MCP server input') }) as DisplayItem
const goalSuggestion = (resolved = false) => ({
  kind: 'goal_suggestion',
  message: { ...mkMsg('goal_suggestion', 'goal-shaped'), metadata: resolved ? { resolved: true, decision: 'decline' } : { resolved: false } },
  reason: 'multi-step build with a verifiable done criterion',
}) as DisplayItem
const goalPhase = (phase: string, turn: number, attempt?: number) => ({
  kind: 'goal_phase',
  message: { ...mkMsg('goal_phase', ''), metadata: { kind: 'goal_phase', phase, turn, attempt } },
  phase, turn, attempt,
}) as DisplayItem
const goalVerdict = (verdict: 'met' | 'not_met' | 'blocked', attempt: number) => ({
  kind: 'goal_verdict',
  message: { ...mkMsg('goal_verdict', `verdict ${verdict}`), metadata: { kind: 'goal_verdict', verdict, attempt } },
  verdict, attempt, reason: `${verdict} reason`,
}) as DisplayItem
const planStep = () => ({ kind: 'plan_step', id: `ps-${++seq}`, stepId: `step_${seq}`, stepNum: 1, title: 'Step', status: 'completed', children: [] }) as Extract<DisplayItem, { kind: 'plan_step' }>
const activeChecklist = () => ({ kind: 'checklist', id: `cl-${++seq}`, stepId: null, items: [{ text: 'todo', checked: false }], active: true }) as DisplayItem
const launcher = (id: string, name: 'execute_plan' | 'delegate' = 'execute_plan') =>
  ({ kind: 'tool', id, toolName: name, args: '', status: 'success' }) as DisplayItem

describe('splitTurnWork', () => {
  it('plain chat (user → answer): no segments, tail holds only the answer', () => {
    const u = user()
    const a = assistant()
    const { segments, tail } = splitTurnWork([u, a])

    expect(segments).toEqual([])
    expect(idsOf(tail)).toEqual(idsOf([a]))
    expect(tail[0]).toBe(a)
  })

  it('a step closes the segment whose work produced it and starts a new one', () => {
    const u = user('refactor the parser')
    const th = thought()
    const tl = tool()
    const ps = planStep()
    const mid = assistant('Progress: half done.')
    const tl2 = tool()
    const fin = assistant('All done.')
    const { segments, tail } = splitTurnWork([u, th, tl, ps, mid, tl2, fin])

    // The step attaches to the segment it CLOSED (its producing work); the
    // work after it opens the next, live segment. Render: [block₁] → [ps] →
    // [block₂] — exact stream order.
    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th, tl]), pinned: [ps.id] },
      { work: idsOf([mid, tl2]), pinned: [] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('consecutive steps close their preceding work; no empty segments', () => {
    const u = user('run the plan')
    const ps1 = planStep()
    const tl = tool()
    const ps2 = planStep()
    const fin = assistant('done')
    const { segments, tail } = splitTurnWork([u, ps1, tl, ps2, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: [], pinned: [ps1.id] },
      { work: idsOf([tl]), pinned: [ps2.id] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('a step while the turn is still running (no answer yet) still segments', () => {
    const u = user('run the plan')
    const th = thought()
    const ps = planStep()
    const { segments, tail } = splitTurnWork([u, th, ps])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: [ps.id] },
    ])
    expect(tail).toEqual([])
  })

  it('errors mid-turn go to work; errors after the final answer stay in the tail', () => {
    const u = user()
    const th = thought()
    const midErr = errorItem()
    const fin = assistant()
    const endErr = errorItem()
    const { segments, tail } = splitTurnWork([u, th, midErr, fin, endErr])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([th, midErr]))
    expect(idsOf(tail)).toEqual(idsOf([fin, endErr]))
  })

  it('unresolved HITL panels and the active checklist land in the tail below the answer', () => {
    const u = user()
    const tl = tool()
    const fin = assistant('Need your input.')
    const tc = toolConfirm()
    const au = askUser()
    const mcpi = mcpInput()
    const cl = activeChecklist()
    const { segments, tail } = splitTurnWork([u, tl, fin, tc, au, mcpi, cl])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([tl]))
    expect(idsOf(tail)).toEqual(idsOf([fin, tc, au, mcpi, cl]))
  })

  it('lifts an unresolved panel out of the work region while the turn is still running (no answer yet)', () => {
    // The confirmation wait IS this shape: the run pauses mid-work with no
    // final assistant item, so the anchor-only split would bury the panel
    // inside the collapsible work container (its collapsed content is
    // unmounted — unreachable exactly when the user must act on it).
    const u = user()
    const tl = tool()
    const tc = toolConfirm()
    const { segments, tail } = splitTurnWork([u, tl, tc])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([tl]))
    expect(idsOf(tail)).toEqual(idsOf([tc]))
    expect(tail[0]).toBe(tc)
  })

  it('lifts an unresolved mcp_input panel out of the work region (no answer yet — the elicitation wait shape)', () => {
    // The MRTR elicitation wait is this same shape: the agent's MCP leg
    // asks for input mid-work with no assistant item yet, so the
    // anchor-only split would bury the card inside the collapsible work
    // container (its collapsed content is unmounted — unreachable exactly
    // when the user must act on it).
    const u = user()
    const tl = tool()
    const mcpi = mcpInput()
    const { segments, tail } = splitTurnWork([u, tl, mcpi])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([tl]))
    expect(idsOf(tail)).toEqual(idsOf([mcpi]))
    expect(tail[0]).toBe(mcpi)
  })

  it('lifts an unresolved goal_suggestion out of the work region (the gate blocks before any answer)', () => {
    // The post-routing goal-suggestion gate blocks the task BEFORE any
    // execution starts: the turn is [user, routing notice, suggestion] with
    // no assistant item, and the offer card is a blocking HITL affordance
    // like every other panel — it must not stay inside the collapsible.
    const u = user('build the feature end to end')
    const svc = service()
    const gs = goalSuggestion()
    const { segments, tail } = splitTurnWork([u, svc, gs])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([svc]))
    expect(idsOf(tail)).toEqual(idsOf([gs]))
    expect(tail[0]).toBe(gs)
  })

  it('lifts an unresolved goal_suggestion below a committed answer too (both split shapes)', () => {
    // The answered shape: the offer card sits BEFORE the answer in the
    // stream (inside the work region the anchor-only split would file it
    // under) — the lift must move it below the committed answer, not just
    // leave it there when it already trails the answer.
    const u = user()
    const gs = goalSuggestion()
    const fin = assistant('Here is the plan.')
    const { segments, tail } = splitTurnWork([u, gs, fin])

    expect(segments).toEqual([])
    expect(idsOf(tail)).toEqual(idsOf([fin, gs]))
  })

  it('keeps a RESOLVED goal_suggestion at its stream position inside the work (settled history)', () => {
    const u = user()
    const svc = service()
    const resolved = goalSuggestion(true)
    const { segments, tail } = splitTurnWork([u, svc, resolved])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([svc, resolved]))
    expect(tail).toEqual([])
  })

  it('a resolved panel keeps its stream position inside the work (settled decision history)', () => {
    const u = user()
    const tl = tool()
    const resolvedMsg = { ...mkMsg('tool_confirm', 'Allow bash?'), metadata: { resolved: true, decision: 'confirmed' } }
    const resolved = { kind: 'tool_confirm', message: resolvedMsg } as DisplayItem
    const { segments, tail } = splitTurnWork([u, tl, resolved])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([tl, resolved]))
    expect(tail).toEqual([])
  })

  it('an answered turn whose only content is lifted panels: no segments, tail flat', () => {
    // The model answered immediately; the panels after it are lifted. No work
    // region → no segments — the tail renders flat (renderer contract).
    const u = user()
    const fin = assistant('Working, need input.')
    const tc = toolConfirm()
    const au = askUser()
    const { segments, tail } = splitTurnWork([u, fin, tc, au])

    expect(segments).toEqual([])
    expect(idsOf(tail)).toEqual(idsOf([fin, tc, au]))
  })

  it('multiple answers: intermediate ones go to work, only the last heads the tail', () => {
    const u = user()
    const a1 = assistant('First part.')
    const th = thought()
    const a2 = assistant('Second part.')
    const fin = assistant('Final.')
    const { segments, tail } = splitTurnWork([u, a1, th, a2, fin])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([a1, th, a2]))
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('turn without an assistant item: everything after the user message is the work region, tail is empty', () => {
    const u = user()
    const th = thought()
    const tl = tool()
    const { segments, tail } = splitTurnWork([u, th, tl])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([th, tl]))
    expect(tail).toEqual([])
  })

  it('a turn consisting of a single service marker (no user, no assistant)', () => {
    const svc = service()
    const { segments, tail } = splitTurnWork([svc])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([svc]))
    expect(tail).toEqual([])
  })

  it('empty input splits into empty segments and tail', () => {
    const { segments, tail } = splitTurnWork([])
    expect(segments).toEqual([])
    expect(tail).toEqual([])
  })

  it('only the last user message anchors the turn: earlier turns belong to neither half', () => {
    const u1 = user('first task')
    const a1 = assistant('first answer')
    const u2 = user('second task')
    const th = thought()
    const fin = assistant('second answer')
    const { segments, tail } = splitTurnWork([u1, a1, u2, th, fin])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([th]))
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('an assistant answer OLDER than the last user message does not start a tail (turn still running)', () => {
    // Live-stream shape: the user re-sent / a new turn began while the previous
    // answer is still in the transcript above it. The old answer must not be
    // treated as the current turn's final one.
    const u1 = user()
    const a1 = assistant('stale answer')
    const u2 = user('follow-up')
    const th = thought()
    const { segments, tail } = splitTurnWork([u1, a1, u2, th])

    expect(segments).toHaveLength(1)
    expect(idsOf(segments[0]!.work)).toEqual(idsOf([th]))
    expect(tail).toEqual([])
  })

  it('a turn consisting of a single pinned step (no user, no assistant)', () => {
    const ps = planStep()
    const { segments, tail } = splitTurnWork([ps])

    expect(segRows({ segments, tail })).toEqual([
      { work: [], pinned: [ps.id] },
    ])
    expect(tail).toEqual([])
  })

  it('does not mutate the input and keeps item references', () => {
    const u = user()
    const th = thought()
    const fin = assistant()
    const cl = activeChecklist()
    const input = [u, th, fin, cl]
    const snapshot = [...input]
    const { segments, tail } = splitTurnWork(input)

    expect(input).toEqual(snapshot)
    expect(input).toHaveLength(4)
    expect(tail[0]).toBe(fin)
    expect(segments[0]!.work[0]).toBe(th)
    expect(tail[1]).toBe(cl)
  })

  it('a step cut segment keeps lifting unresolved panels into the tail (both segment shapes)', () => {
    // The step appeared mid-run; after it the model asked a question (panel,
    // still unresolved) and more work landed. The panel must surface in the
    // tail, not inside the collapsed post-step block.
    const u = user()
    const th = thought()
    const ps = planStep()
    const tl = tool()
    const tc = toolConfirm()
    const { segments, tail } = splitTurnWork([u, th, ps, tl, tc])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: [ps.id] },
      { work: idsOf([tl]), pinned: [] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([tc]))
  })

  it('a launcher card (execute_plan) rides WITH its step blocks, outside the work blocks', () => {
    // "Executing: plan" STARTS the plan hierarchy: it must not stay buried
    // inside the work container whose cut it caused — it belongs to the same
    // outside-the-collapsible region as the steps it opened, ahead of them.
    const u = user('run the plan')
    const th = thought()
    const lp = launcher('launcher-1')
    const ps1 = planStep()
    const tl = tool()
    const ps2 = planStep()
    const fin = assistant('done')
    const { segments, tail } = splitTurnWork([u, th, lp, ps1, tl, ps2, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: idsOf([lp, ps1]) },
      { work: idsOf([tl]), pinned: [ps2.id] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('a delegate card rides with its subagent blocks (same launcher rule)', () => {
    const u = user('review it')
    const dl = launcher('launcher-1', 'delegate')
    const sub = { kind: 'subagent', id: 'sub-1', stepId: 'step-1', title: 'Reviewer', status: 'completed', children: [] } as DisplayItem
    const fin = assistant('done')
    const { segments, tail } = splitTurnWork([u, dl, sub, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: [], pinned: idsOf([dl, sub]) },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('a denied launcher still renders in the pinned slot (launch markers live outside work)', () => {
    // The user denied the plan: no step blocks ever followed the launcher
    // card. The card (and a retried attempt) is STILL a launch marker — it
    // renders in the pinned slot (a bare tool row among the step rows), and
    // the work before it settles as "before the launch attempt". An empty
    // work region renders no block (the renderer's mounting guard).
    const u = user('run the plan')
    const th = thought()
    const lp = launcher('launcher-1')
    const denied = { kind: 'tool', id: 'launcher-2', toolName: 'execute_plan', args: '', status: 'error' } as DisplayItem
    const fin = assistant('Plan was rejected.')
    const { segments, tail } = splitTurnWork([u, th, lp, denied, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: idsOf([lp, denied]) },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('an execute_plan name is matched exactly: lookalike tools stay in the work', () => {
    const u = user()
    const impostor = { kind: 'tool', id: 'tool-x', toolName: 'execute_plan_v2', args: '', status: 'success' } as DisplayItem
    const fin = assistant('done')
    const { segments, tail } = splitTurnWork([u, impostor, fin])

    // Not a launcher: no cut, no pinned — the impostor is ordinary work.
    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([impostor]), pinned: [] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })
})

describe('splitTurnWork — goal-mode timeline rows are pinned (ADR-161 D5/D6)', () => {
  it('phase markers and the met verdict card render outside the work blocks, in stream order', () => {
    // A complete met run: derivation → generator turn → claim → verification
    // (the verifier's own pinned block) → the met verdict card → the answer.
    // Every timeline row lands in a pinned slot beside the step blocks, so the
    // goal's story reads identically whether the work blocks are collapsed.
    const u = user('ship it')
    const derivation = goalPhase('derivation_started', 0)
    const th1 = thought()
    const turnStarted = goalPhase('turn_started', 1)
    const tl1 = tool()
    const claim = goalPhase('claim_submitted', 1, 1)
    const verification = goalPhase('verification_started', 1, 1)
    const verifier = { kind: 'subagent', id: 'sub-1', stepId: 'goal_verification', title: 'Goal verification — independent verifier', status: 'completed', children: [] } as DisplayItem
    const verdict = goalVerdict('met', 1)
    const fin = assistant('Done — the goal is met.')
    const { segments, tail } = splitTurnWork([u, derivation, th1, turnStarted, tl1, claim, verification, verifier, verdict, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: [], pinned: idsOf([derivation]) },
      { work: idsOf([th1]), pinned: idsOf([turnStarted]) },
      // Consecutive pinned rows share one segment; the verdict card sits
      // after the verifier block it adjudicated, never inside the work.
      { work: idsOf([tl1]), pinned: idsOf([claim, verification, verifier, verdict]) },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))
  })

  it('a not_met / blocked verdict cuts the work like a step: the remediation work opens a new block', () => {
    const u = user('ship it')
    const th = thought()
    const rejected = goalVerdict('not_met', 1)
    const th2 = thought()
    const fin = assistant('retrying')
    const { segments, tail } = splitTurnWork([u, th, rejected, th2, fin])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: idsOf([rejected]) },
      { work: idsOf([th2]), pinned: [] },
    ])
    expect(idsOf(tail)).toEqual(idsOf([fin]))

    const blocked = goalVerdict('blocked', 2)
    const blockedSplit = splitTurnWork([u, th, blocked, th2])
    expect(segRows(blockedSplit)).toEqual([
      { work: idsOf([th]), pinned: idsOf([blocked]) },
      { work: idsOf([th2]), pinned: [] },
    ])
  })

  it('a met verdict with no work after it stays pinned (the card survives the settled block)', () => {
    // The turn settled right on the verdict: no answer, no later work. The
    // card is the segment's pinned row, not a work item that the collapsed
    // block would unmount.
    const u = user('ship it')
    const th = thought()
    const verdict = goalVerdict('met', 2)
    const { segments, tail } = splitTurnWork([u, th, verdict])

    expect(segRows({ segments, tail })).toEqual([
      { work: idsOf([th]), pinned: idsOf([verdict]) },
    ])
    expect(tail).toEqual([])
  })

  it('pause / resume markers pin too, and consecutive markers share one pinned group', () => {
    const u = user('ship it')
    const paused = goalPhase('goal_paused', 2)
    const resumed = goalPhase('goal_resumed', 2)
    const continued = goalPhase('turn_continued', 2)
    const tl = tool()
    const { segments } = splitTurnWork([u, paused, resumed, continued, tl])

    expect(segRows({ segments, tail: [] })).toEqual([
      { work: [], pinned: idsOf([paused, resumed, continued]) },
      { work: idsOf([tl]), pinned: [] },
    ])
  })
})
