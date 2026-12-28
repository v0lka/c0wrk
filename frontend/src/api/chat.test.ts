// Unit tests for api/chat.ts — getPendingActions null-array normalization.
//
// Go's encoding/json marshals a nil slice to JSON `null` (not `[]`). The real
// backend (desktop/pending_actions.go GetPendingActions) used to return nil
// slices for any pending-action kind with no entries, producing e.g.
// {tool_confirms: null, ..., ask_user: [...]}. The frontend must treat those
// nulls as empty arrays — otherwise the shape guard rejects the whole response
// and HITL reconciliation on session switch is silently skipped, which is
// exactly how background-session prompt cards disappeared.

import { describe, it, expect, vi, beforeEach } from 'vitest'

const mockApp: Record<string, (...args: unknown[]) => Promise<unknown>> = {}

vi.mock('@/api/runtime', () => ({
  getApp: () => mockApp,
}))
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn() },
}))

import { logger } from '@/lib/logger'
import { getPendingActions, sendMessage, resumeTask, getSessionRuntimeStatus, interruptWait } from '@/api/chat'

describe('getPendingActions null-array normalization', () => {
  beforeEach(() => {
    delete mockApp.GetPendingActions
  })

  it('normalizes Go nil-slice nulls to empty arrays (the bug case)', async () => {
    // Mirrors the old backend output for a session with only an ask_user pending.
    mockApp.GetPendingActions = vi.fn(() => Promise.resolve({
      tool_confirms: null,
      step_limits: null,
      plan_approvals: null,
      ask_user: [{ request_id: 'r1', questions: [] }],
    }))

    const result = await getPendingActions('sess-1')

    expect(result).not.toBeNull()
    expect(result!.tool_confirms).toEqual([])
    expect(result!.step_limits).toEqual([])
    expect(result!.plan_approvals).toEqual([])
    expect(result!.ask_user).toHaveLength(1)
    expect(result!.ask_user[0]!.request_id).toBe('r1')
  })

  it('passes through well-formed arrays unchanged', async () => {
    mockApp.GetPendingActions = vi.fn(() => Promise.resolve({
      tool_confirms: [{ confirm_id: 'c1', tool: 'bash', args: '{}' }],
      step_limits: [],
      plan_approvals: [],
      ask_user: [],
    }))

    const result = await getPendingActions('sess-1')

    expect(result!.tool_confirms).toHaveLength(1)
    expect(result!.tool_confirms[0]!.confirm_id).toBe('c1')
    expect(result!.ask_user).toEqual([])
  })

  it('returns null for a genuinely malformed response', async () => {
    mockApp.GetPendingActions = vi.fn(() => Promise.resolve({ tool_confirms: 'not-an-array' }))

    const result = await getPendingActions('sess-1')

    expect(result).toBeNull()
  })
})

// sendMessage must forward activeSkills + activeAgents + activeMCPServers to
// the backend binding in the EXACT argument positions the Go SendMessage
// expects (arg index 3, 4 and 5). A positional drift here silently drops
// /-refs before they reach HandleOptions.
describe('sendMessage forwards skill and agent refs', () => {
  beforeEach(() => {
    delete mockApp.SendMessage
  })

  it('passes activeAgents through in position 4 (and activeSkills in position 3)', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'review this /agent: code-reviewer', ['explore'], ['code-reviewer'])

    expect(mockApp.SendMessage).toHaveBeenCalledTimes(1)
    const args = calls[0]!
    expect(args[0]).toBe('sess-1')
    expect(args[1]).toBe('review this /agent: code-reviewer')
    expect(args[2]).toEqual(['explore'])
    // activeAgents must land in position 4 — this is the /-mention wiring.
    expect(args[3]).toEqual(['code-reviewer'])
  })

  it('defaults activeAgents and activeSkills to empty arrays when omitted', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'plain message')

    const args = calls[0]!
    expect(args[2]).toEqual([])
    expect(args[3]).toEqual([])
  })
})

// activeMCPServers must land in position 5 — between activeAgents and
// modelOverride. A drift here silently threads server names as a model
// override (or drops the mentions entirely).
describe('sendMessage forwards MCP server mentions', () => {
  beforeEach(() => {
    delete mockApp.SendMessage
  })

  it('passes activeMCPServers through in position 5', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'use /context7 please', [], [], ['context7'])

    const args = calls[0]!
    expect(args[4]).toEqual(['context7'])
    // modelOverride stays in position 6 right after the mention lists.
    expect(args[5]).toBe('')
    expect(args).toHaveLength(13)
  })

  it('defaults activeMCPServers to an empty array when omitted', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'plain message')

    const args = calls[0]!
    expect(args[4]).toEqual([])
    expect(args).toHaveLength(13)
  })
})

// e2s must land in the EXACT Go-binding argument position (after goalBudget,
// before reviewMode): (id, text, skills, agents, mcpServers, modelOverride,
// reasoning, goal, goalBudget, e2s, reviewMode, clientSendId). A positional
// drift silently reroutes mode flags — e.g. a review submit's reviewMode=true
// would arm E2S instead.
describe('sendMessage forwards the e2s flag positionally', () => {
  beforeEach(() => {
    delete mockApp.SendMessage
  })

  it('passes e2s in position 9 and keeps reviewMode in position 10', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'run with state', [], [], [], '', '', false, '{"max_turns":5}', true, true)

    expect(mockApp.SendMessage).toHaveBeenCalledTimes(1)
    const args = calls[0]!
    expect(args[7]).toBe(false) // goal
    expect(args[8]).toBe('{"max_turns":5}') // goalBudget
    expect(args[9]).toBe(true) // e2s — the wiring under test
    expect(args[10]).toBe(true) // reviewMode
    expect(args[11]).toBe('') // clientSendId — the echo-dedup id
    expect(args[12]).toBeNull() // workspace — null on an ordinary send
    expect(args).toHaveLength(13)
  })

  it('defaults e2s to false (and reviewMode stays false) when omitted', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'plain message')

    const args = calls[0]!
    expect(args[9]).toBe(false)
    expect(args[10]).toBe(false)
    expect(args[11]).toBe('')
    expect(args[12]).toBeNull() // workspace defaults to null too
    expect(args).toHaveLength(13)
  })
})

// clientSendId must land in the EXACT Go-binding argument position 12 (after
// reviewMode): the message_received echo carries it back and the sending
// surface dedups the echo by this id. A drift here silently disables the
// id-based echo dedup — or shifts reviewMode/workspace.
describe('sendMessage forwards the client send id positionally', () => {
  beforeEach(() => {
    delete mockApp.SendMessage
  })

  it('passes clientSendId in position 12 (after reviewMode)', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'hello', [], [], [], '', '', false, '', false, false, 'opt-1')

    const args = calls[0]!
    expect(args[10]).toBe(false) // reviewMode stays put
    expect(args[11]).toBe('opt-1')
    expect(args[12]).toBeNull() // workspace still closes the list
    expect(args).toHaveLength(13)
  })

  it('defaults clientSendId to an empty string when omitted', async () => {
    const calls: unknown[][] = []
    mockApp.SendMessage = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await sendMessage('sess-1', 'plain message')

    const args = calls[0]!
    expect(args[11]).toBe('')
    expect(args[12]).toBeNull() // workspace defaults to null too
    expect(args).toHaveLength(13)
  })
})

describe('resumeTask forwards model/reasoning overrides', () => {
  beforeEach(() => {
    delete mockApp.ResumeTask
  })

  it('passes modelOverride and reasoningOverride to the binding', async () => {
    const calls: unknown[][] = []
    mockApp.ResumeTask = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await resumeTask('sess-1', 'provider/gpt-4o', 'high')

    expect(mockApp.ResumeTask).toHaveBeenCalledTimes(1)
    const args = calls[0]!
    expect(args[0]).toBe('sess-1')
    expect(args[1]).toBe('provider/gpt-4o')
    expect(args[2]).toBe('high')
  })

  it('defaults overrides to empty strings when omitted', async () => {
    const calls: unknown[][] = []
    mockApp.ResumeTask = vi.fn((...args: unknown[]) => {
      calls.push(args)
      return Promise.resolve()
    })

    await resumeTask('sess-1')

    const args = calls[0]!
    expect(args[1]).toBe('')
    expect(args[2]).toBe('')
  })
})

// GetSessionRuntimeStatus drives the session-load runtime reconcile: a shape
// rejection turns into "unknown" and skips the reconcile entirely. Go's
// encoding/json used to marshal the nil CompactionAvailability slice to JSON
// null, so a session without an in-memory orchestrator sent
// "compaction_availability":null and failed the whole poll — the exact
// nil-slice story as getPendingActions above. The backend now omits the field
// (omitempty), and the validator tolerates a legacy null in addition to
// absent/undefined/array.
describe('getSessionRuntimeStatus compaction_availability tolerance', () => {
  // Paused mirrors the Go struct's non-omitempty `paused` — always on the wire.
  const validBase = { active: false, has_unfinished_task: false, paused: false }

  beforeEach(() => {
    delete mockApp.GetSessionRuntimeStatus
    vi.mocked(logger.error).mockClear()
  })

  it('accepts compaction_availability: null (the legacy wire shape)', async () => {
    mockApp.GetSessionRuntimeStatus = vi.fn(() =>
      Promise.resolve({ ...validBase, compaction_availability: null }))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).not.toBeNull()
    expect(result!.compaction_availability).toBeNull()
    expect(logger.error).not.toHaveBeenCalled()
  })

  it('accepts an absent compaction_availability (the current wire shape)', async () => {
    mockApp.GetSessionRuntimeStatus = vi.fn(() => Promise.resolve({ ...validBase }))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).not.toBeNull()
    expect(result!.compaction_availability).toBeUndefined()
    expect(logger.error).not.toHaveBeenCalled()
  })

  it('accepts a well-formed compaction_availability array', async () => {
    mockApp.GetSessionRuntimeStatus = vi.fn(() =>
      Promise.resolve({
        ...validBase,
        compaction_availability: [
          { strategy: 'sliding_window', available: true, reclaim_tokens: 1200, exact: true },
          { strategy: 'llm_summary', available: false, reclaim_tokens: 0, exact: false },
        ],
      }))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).not.toBeNull()
    expect(result!.compaction_availability).toHaveLength(2)
    expect(result!.compaction_availability![0]!.strategy).toBe('sliding_window')
    expect(logger.error).not.toHaveBeenCalled()
  })

  it('rejects a broken compaction_availability element and reports the shape error', async () => {
    const payload = {
      ...validBase,
      // Missing available/reclaim_tokens/exact — isCompactionAvailability fails.
      compaction_availability: [{ strategy: 'sliding_window' }],
    }
    mockApp.GetSessionRuntimeStatus = vi.fn(() => Promise.resolve(payload))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).toBeNull()
    expect(logger.error).toHaveBeenCalledTimes(1)
    expect(logger.error).toHaveBeenCalledWith('getSessionRuntimeStatus: unexpected response shape', payload)
  })

  it('rejects a payload without the required paused flag (CS #51) and reports the shape error', async () => {
    const payload = { active: false, has_unfinished_task: false }
    mockApp.GetSessionRuntimeStatus = vi.fn(() => Promise.resolve(payload))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).toBeNull()
    expect(logger.error).toHaveBeenCalledTimes(1)
  })

  it('rejects a non-boolean paused flag (CS #51)', async () => {
    const payload = { ...validBase, paused: 'yes' }
    mockApp.GetSessionRuntimeStatus = vi.fn(() => Promise.resolve(payload))

    const result = await getSessionRuntimeStatus('sess-1')

    expect(result).toBeNull()
    expect(logger.error).toHaveBeenCalledTimes(1)
  })
})

// interruptWait — the transport behind the ToolCard "Interrupt wait" header
// action. The contract the button relies on: a truthful boolean (true = a
// parked wait was found and interrupted) and a NEVER-THROW degradation — the
// card treats false as a silent no-op and re-enables, so a transport failure
// must arrive as false, not as a rejection into the click handler.
describe('interruptWait', () => {
  beforeEach(() => {
    delete mockApp.InterruptWait
    vi.mocked(logger.error).mockClear()
  })

  it('resolves true when the backend interrupted a parked wait', async () => {
    mockApp.InterruptWait = vi.fn(() => Promise.resolve(true))

    await expect(interruptWait('sess-1')).resolves.toBe(true)
    expect(mockApp.InterruptWait).toHaveBeenCalledWith('sess-1')
  })

  it('resolves false when there was no parked wait (the silent no-op outcome)', async () => {
    mockApp.InterruptWait = vi.fn(() => Promise.resolve(false))

    await expect(interruptWait('sess-1')).resolves.toBe(false)
    expect(logger.error).not.toHaveBeenCalled()
  })

  it('coerces a non-boolean backend answer to false', async () => {
    mockApp.InterruptWait = vi.fn(() => Promise.resolve(null))

    await expect(interruptWait('sess-1')).resolves.toBe(false)
  })

  it('resolves false (never rejects) on a transport failure and logs the cause', async () => {
    mockApp.InterruptWait = vi.fn(() => Promise.reject(new Error('bridge down')))

    await expect(interruptWait('sess-1')).resolves.toBe(false)
    expect(logger.error).toHaveBeenCalledWith('Failed to interrupt wait:', expect.any(Error))
  })
})
