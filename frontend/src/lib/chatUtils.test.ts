import { describe, it, expect, vi } from 'vitest'
import { roleToType, chatMessageToUI, rebuildPlanFromHistory, rebuildGoalFromHistory, groupMessages, isPersistableHistoryMessage, isLegacyReviewPromptRow, lastAgentMetricsFromHistory, isAgentMetricsRow, isRoutingRequestRow } from './chatUtils'
import type { ChatMessage } from '@/types/models'
import type { ChatMessageUI, DisplayItem } from '@/types/messages'

/**
 * Helper to create ChatMessage-like objects.
 * The real ChatMessage from Wails has a constructor + createFrom,
 * but chatMessageToUI only reads plain properties, so a POJO suffices.
 */
function makeMsg(overrides: Partial<{
  id: number
  session_id: string
  role: string
  content: string
  metadata: string
  created_at: string
}>): ChatMessage {
  return {
    id: 1,
    session_id: 'sess-1',
    role: 'user',
    content: '',
    metadata: '',
    created_at: '2025-01-01T00:00:00Z',
    ...overrides,
  } as unknown as ChatMessage
}

// ---------------------------------------------------------------------------
// 1. roleToType mapping
// ---------------------------------------------------------------------------
describe('roleToType', () => {
  it('maps user → user', () => {
    expect(roleToType['user']).toBe('user')
  })

  it('maps assistant → assistant', () => {
    expect(roleToType['assistant']).toBe('assistant')
  })

  it('maps tool_call → tool_call', () => {
    expect(roleToType['tool_call']).toBe('tool_call')
  })

  it('maps task_cancelled → error (remapped)', () => {
    expect(roleToType['task_cancelled']).toBe('error')
  })

  it('unknown role falls back to assistant via chatMessageToUI', () => {
    const result = chatMessageToUI(makeMsg({ role: 'unknown_role_xyz' }))
    expect(result.type).toBe('assistant')
  })
})

describe('isPersistableHistoryMessage', () => {
  it('keeps normal conversational roles', () => {
    expect(isPersistableHistoryMessage(makeMsg({ role: 'user', content: 'hi' }))).toBe(true)
    expect(isPersistableHistoryMessage(makeMsg({ role: 'assistant', content: 'hello' }))).toBe(true)
    expect(isPersistableHistoryMessage(makeMsg({ role: 'tool_call' }))).toBe(true)
  })

  it('drops "event_unknown" rows (leaked transient UI events)', () => {
    // Mirrors a persisted attachments:changed / session_pinned row: role
    // "event_unknown", content = raw JSON metadata payload.
    const leaked = makeMsg({
      role: 'event_unknown',
      content: '{"attachments":[{"id":"x","original_name":"a.pdf","format":"pdf","size_bytes":1,"is_image":false}]}',
      metadata: JSON.stringify({ attachments: [{ id: 'x' }] }),
    })
    expect(isPersistableHistoryMessage(leaked)).toBe(false)
  })
})

describe('isLegacyReviewPromptRow', () => {
  it('matches the removed post-task review-prompt rows', () => {
    // Legacy databases still carry one row per completed task with the
    // backend-owned body "Uncommitted changes detected in this repository.".
    // History-load drops them so they never render as a stale status line.
    expect(isLegacyReviewPromptRow(makeMsg({
      role: 'review_prompt',
      content: 'Uncommitted changes detected in this repository.',
      metadata: JSON.stringify({ prompt_id: 'p-abc', decision: 'decline', resolved: true }),
    }))).toBe(true)
  })

  it('does not match any other role', () => {
    expect(isLegacyReviewPromptRow(makeMsg({ role: 'status' }))).toBe(false)
    expect(isLegacyReviewPromptRow(makeMsg({ role: 'user', content: 'hi' }))).toBe(false)
    expect(isLegacyReviewPromptRow(makeMsg({ role: 'assistant' }))).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// 2. reconstructContent (tested through chatMessageToUI .content)
// ---------------------------------------------------------------------------
describe('reconstructContent (via chatMessageToUI)', () => {
  it('routing with domain and complexity', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'routing',
      metadata: JSON.stringify({ domain: 'coding', complexity: 'high' }),
    }))
    expect(result.content).toContain('Domain: coding')
    expect(result.content).toContain('Complexity: high')
  })

  it('tool_call with tool and args', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_call',
      metadata: JSON.stringify({ tool: 'read_file', args: '/path' }),
    }))
    expect(result.content).toBe('read_file(/path)')
  })

  it('thought passes rawContent through', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'thought',
      content: 'my thought content',
      metadata: JSON.stringify({ step_num: 1 }),
    }))
    expect(result.content).toBe('my thought content')
  })

  it('thinking with step_num', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'thinking',
      metadata: JSON.stringify({ step_num: 3 }),
    }))
    expect(result.content).toBe('Step 3...')
  })

  it('error with error string in metadata', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'error',
      metadata: JSON.stringify({ error: 'something broke' }),
    }))
    expect(result.content).toBe('something broke')
  })

  it('plan_step_start with description', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'plan_step_start',
      metadata: JSON.stringify({ description: 'Init setup' }),
    }))
    expect(result.content).toBe('Init setup')
  })

  it('plan_step_complete returns empty string', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'plan_step_complete',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('')
  })

  it('plan returns empty string', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'plan',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('')
  })

  it('plan_review reconstructs plan_content Markdown from metadata', () => {
    const payload = JSON.stringify({
      request_id: 'req-1',
      plan_path: '/ws/.agents/plans/plan.md',
      plan_content: '# Plan\n\n## step_1 Init\n\n- do a thing',
    })
    const result = chatMessageToUI(makeMsg({ role: 'plan_review', content: payload, metadata: payload }))
    expect(result.content).toBe('# Plan\n\n## step_1 Init\n\n- do a thing')
    expect(result.id).toBe('plan-review-req-1')
  })

  it('plan_review falls back to parsing legacy JSON content when metadata lacks plan_content', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'plan_review',
      content: JSON.stringify({ request_id: 'req-2', plan_content: '# Legacy Plan' }),
      metadata: JSON.stringify({ request_id: 'req-2' }),
    }))
    expect(result.content).toBe('# Legacy Plan')
  })

  it('retry with attempt and max_attempts', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'retry',
      metadata: JSON.stringify({ attempt: 2, max_attempts: 3 }),
    }))
    expect(result.content).toBe('Retry attempt 2/3')
  })

  it('step_retry with attempt and max_attempts', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'step_retry',
      metadata: JSON.stringify({ attempt: 1, max_attempts: 5 }),
    }))
    expect(result.content).toBe('Retrying step 1/5...')
  })

  it('subagent_launch with description', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'subagent_launch',
      metadata: JSON.stringify({ description: 'Research code' }),
    }))
    expect(result.content).toBe('SubAgent: Research code')
  })

  it('tool_confirm with tool name', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_confirm',
      metadata: JSON.stringify({ tool: 'bash' }),
    }))
    expect(result.content).toBe('Confirm: bash')
  })

  it('ask_user with question', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'ask_user',
      metadata: JSON.stringify({ question: 'Choose option' }),
    }))
    expect(result.content).toBe('Choose option')
  })

  it('task_cancelled returns fixed string', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'task_cancelled',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('Task was cancelled')
  })

  it('status with content in metadata', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      metadata: JSON.stringify({ content: 'Processing...' }),
    }))
    expect(result.content).toBe('Processing...')
  })

  it('status skills_activated reconstructs human-readable text from raw JSON content', () => {
    // Mirrors what backend/session/event_persister.go persists for a
    // "skills_activated" event: role "status", content left empty so the
    // persister writes the raw JSON payload ({"skills":[...]}) as content.
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"skills":["go-control-flow"]}',
      metadata: JSON.stringify({ skills: ['go-control-flow'] }),
    }))
    // Must match the live useLifecycleEvents handler output exactly.
    expect(result.content).toBe('Skills activated: go-control-flow')
  })

  it('status skills_activated joins multiple skills with commas', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"skills":["go-control-flow","commit"]}',
      metadata: JSON.stringify({ skills: ['go-control-flow', 'commit'] }),
    }))
    expect(result.content).toBe('Skills activated: go-control-flow, commit')
  })

  it('status skills_activated with empty skills list', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"skills":[]}',
      metadata: JSON.stringify({ skills: [] }),
    }))
    expect(result.content).toBe('Skills activated: ')
  })

  it('status mcp_servers_activated reconstructs human-readable text from raw JSON content', () => {
    // Mirrors what backend/session/event_persister.go persists for an
    // "mcp_servers_activated" event: role "status", raw JSON payload
    // ({"servers":[...]}) as content.
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"servers":["github"]}',
      metadata: JSON.stringify({ servers: ['github'] }),
    }))
    // Must match the live useLifecycleEvents handler output exactly.
    expect(result.content).toBe('Explicit used MCP: github')
  })

  it('status mcp_servers_activated joins multiple servers with commas', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"servers":["filesystem","github"]}',
      metadata: JSON.stringify({ servers: ['filesystem', 'github'] }),
    }))
    expect(result.content).toBe('Explicit used MCP: filesystem, github')
  })

  it('status tools_assigned reconstructs human-readable text from raw JSON content', () => {
    // Mirrors what backend/session/event_persister.go persists for a
    // "tools_assigned" event: role "status", raw JSON payload as content.
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"tools":["read_file"]}',
      metadata: JSON.stringify({ tools: ['read_file'] }),
    }))
    // Must match the live useLifecycleEvents handler output exactly.
    expect(result.content).toBe('Tools assigned: read_file')
  })

  it('status tools_assigned joins multiple tools with commas', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"tools":["read_file","write_file","bash_exec"]}',
      metadata: JSON.stringify({ tools: ['read_file', 'write_file', 'bash_exec'] }),
    }))
    expect(result.content).toBe('Tools assigned: read_file, write_file, bash_exec')
  })

  it('status tools_assigned with empty tools list', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: '{"tools":[]}',
      metadata: JSON.stringify({ tools: [] }),
    }))
    expect(result.content).toBe('Tools assigned: ')
  })

  it('status agent_metrics never renders raw JSON as content', () => {
    // Mirrors what backend/session/event_persister.go persists for an
    // "agent_metrics" event: role "status", raw JSON payload as content.
    // The live handler writes the payload to planStore only — never to the
    // chat — so reconstruction must not expose the JSON either (history-load
    // filters these rows; this guards any non-filtering conversion path).
    const payload = {
      finish: 'full', parse_errors: 1, steps: 3, output_tokens: 42, invalid_tool_calls: 1,
      nudges: { repeat: 0, same_tool: 0, fruitless: 0, parse: 1, truncation: 0 },
      aborts: { repeat: 0, same_tool: 0, fruitless: 0, parse: 0, truncation: 0 },
      model_profiles: { enabled: false, variants: [] },
    }
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: JSON.stringify(payload),
      metadata: JSON.stringify(payload),
    }))
    expect(result.content).toBe('')
  })

  it('status agent_metrics legacy rows (no new counters) never render raw JSON', () => {
    const legacyPayload = {
      finish: 'full', parse_errors: 1, steps: 3, output_tokens: 42,
      nudges: { repeat: 0, same_tool: 0, fruitless: 0, parse: 1 },
      aborts: { repeat: 0, same_tool: 0, fruitless: 0, parse: 0 },
      model_profiles: { enabled: false, variants: [] },
    }
    const result = chatMessageToUI(makeMsg({
      role: 'status',
      content: JSON.stringify(legacyPayload),
      metadata: JSON.stringify(legacyPayload),
    }))
    expect(result.content).toBe('')
  })

  it('task_resumed passes rawContent through', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'task_resumed',
      content: 'Resumed',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('Resumed')
  })

  it('default (user) passes rawContent through', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'user',
      content: 'Hello world',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('Hello world')
  })

  it('default (assistant) passes rawContent through', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'assistant',
      content: 'Some reply',
      metadata: JSON.stringify({}),
    }))
    expect(result.content).toBe('Some reply')
  })
})

// ---------------------------------------------------------------------------
// 3a. agent_metrics history helpers
// ---------------------------------------------------------------------------

describe('lastAgentMetricsFromHistory / isAgentMetricsRow', () => {
  const metricsPayload = {
    finish: 'partial', parse_errors: 2, steps: 7, output_tokens: 512, invalid_tool_calls: 0,
    nudges: { repeat: 1, same_tool: 0, fruitless: 1, parse: 2, truncation: 1 },
    aborts: { repeat: 0, same_tool: 0, fruitless: 0, parse: 0, truncation: 0 },
    model_profiles: { enabled: true, variants: ['lite'] },
  }
  const metricsMsg = chatMessageToUI(makeMsg({
    id: 9,
    role: 'status',
    content: JSON.stringify(metricsPayload),
    metadata: JSON.stringify(metricsPayload),
  }))

  it('returns the newest metrics payload from history', () => {
    const older = { ...metricsPayload, steps: 1, finish: 'full' }
    const messages = [
      chatMessageToUI(makeMsg({ id: 8, role: 'status', content: JSON.stringify(older), metadata: JSON.stringify(older) })),
      metricsMsg,
    ]
    const got = lastAgentMetricsFromHistory(messages)
    expect(got?.steps).toBe(7)
    expect(got?.finish).toBe('partial')
  })

  it('returns undefined when no row carries metrics', () => {
    const messages = [chatMessageToUI(makeMsg({ role: 'status', metadata: JSON.stringify({ skills: ['x'] }) }))]
    expect(lastAgentMetricsFromHistory(messages)).toBeUndefined()
  })

  it('isAgentMetricsRow matches status rows with metrics metadata only', () => {
    expect(isAgentMetricsRow(metricsMsg)).toBe(true)
    expect(isAgentMetricsRow(chatMessageToUI(makeMsg({ role: 'status', metadata: JSON.stringify({ skills: ['x'] }) })))).toBe(false)
    expect(isAgentMetricsRow(chatMessageToUI(makeMsg({ role: 'user', content: 'hi' })))).toBe(false)
  })

  it('normalizes legacy rows missing invalid_tool_calls / truncation', () => {
    const legacy = {
      finish: 'full', parse_errors: 1, steps: 4, output_tokens: 100,
      nudges: { repeat: 0, same_tool: 0, fruitless: 0, parse: 1 },
      aborts: { repeat: 0, same_tool: 0, fruitless: 0, parse: 0 },
      model_profiles: { enabled: false, variants: [] },
    }
    const legacyMsg = chatMessageToUI(makeMsg({
      id: 10,
      role: 'status',
      content: JSON.stringify(legacy),
      metadata: JSON.stringify(legacy),
    }))
    expect(isAgentMetricsRow(legacyMsg)).toBe(true)
    const got = lastAgentMetricsFromHistory([legacyMsg])
    expect(got?.invalid_tool_calls).toBe(0)
    expect(got?.nudges.truncation).toBe(0)
    expect(got?.aborts.truncation).toBe(0)
    expect(got?.nudges.validation).toBe(0)
  })
})

// ---------------------------------------------------------------------------
// 3b. routing-request activity boilerplate rows
// ---------------------------------------------------------------------------

describe('isRoutingRequestRow', () => {
  it('matches a legacy persisted "Routing request..." status row', () => {
    // The Go persister writes the raw JSON payload as the row content and the
    // same payload as metadata (role "status"); chatMessageToUI reconstructs
    // the human-readable text from metadata.content.
    const meta = JSON.stringify({ content: 'Routing request...', phase: 'orchestration' })
    const row = chatMessageToUI(makeMsg({ id: 11, role: 'status', content: meta, metadata: meta }))
    expect(row.content).toBe('Routing request...')
    expect(isRoutingRequestRow(row)).toBe(true)
  })

  it('does not match the routing decision row (the results must stay)', () => {
    const row = chatMessageToUI(makeMsg({
      id: 12,
      role: 'routing',
      content: '',
      metadata: JSON.stringify({ domain: 'code', complexity: '3' }),
    }))
    expect(row.content).toContain('Domain: code')
    expect(isRoutingRequestRow(row)).toBe(false)
  })

  it('does not match other status rows (e.g. skills_activated)', () => {
    const row = chatMessageToUI(makeMsg({ role: 'status', metadata: JSON.stringify({ skills: ['x'] }) }))
    expect(isRoutingRequestRow(row)).toBe(false)
  })

  it('does not match a same-text status row without the orchestration phase', () => {
    // The matcher requires the persisted phase, so a service row that merely
    // happens to carry the text (e.g. the new "routing" phase notice, which is
    // never persisted but may exist in odd payloads) is not dropped.
    const meta = JSON.stringify({ content: 'Routing request...', phase: 'routing' })
    const row = chatMessageToUI(makeMsg({ id: 13, role: 'status', content: meta, metadata: meta }))
    expect(row.content).toBe('Routing request...')
    expect(isRoutingRequestRow(row)).toBe(false)
  })
})

// ---------------------------------------------------------------------------
// 3. buildHistoryId (tested through chatMessageToUI .id)
// ---------------------------------------------------------------------------

describe('buildHistoryId (via chatMessageToUI)', () => {
  it('routing → id starts with "routing-"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'routing',
      metadata: JSON.stringify({ domain: 'coding' }),
    }))
    expect(result.id).toMatch(/^routing-/)
  })

  it('thinking with step_num → "step-{n}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'thinking',
      metadata: JSON.stringify({ step_num: 2 }),
    }))
    expect(result.id).toBe('step-2')
  })

  it('tool_call with step → id starts with "tool-"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_call',
      metadata: JSON.stringify({ step: 1 }),
    }))
    expect(result.id).toMatch(/^tool-/)
  })

  it('tool_call with tool_call_id → "tool-{tool_call_id}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_call',
      metadata: JSON.stringify({ tool_call_id: 'tc_999_5', step: 1, tool: 'bash' }),
    }))
    expect(result.id).toBe('tool-tc_999_5')
  })

  it('tool_call with plan_step_id, step, call_idx → "tool-ps1-1-0" (no tool_call_id)', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_call',
      metadata: JSON.stringify({ plan_step_id: 'ps1', step: 1, call_idx: 0 }),
    }))
    expect(result.id).toBe('tool-ps1-1-0')
  })

  it('plan → id starts with "plan-"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'plan',
      metadata: JSON.stringify({}),
    }))
    expect(result.id).toMatch(/^plan-/)
  })

  it('subagent_launch with step_id → "subagent-{id}-launch"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'subagent_launch',
      metadata: JSON.stringify({ step_id: 'sa1' }),
    }))
    expect(result.id).toBe('subagent-sa1-launch')
  })

  it('subagent_complete with step_id → "subagent-{id}-complete"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'subagent_complete',
      metadata: JSON.stringify({ step_id: 'sa1' }),
    }))
    expect(result.id).toBe('subagent-sa1-complete')
  })

  it('tool_confirm with confirm_id → "tool-confirm-{id}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_confirm',
      metadata: JSON.stringify({ confirm_id: 'c1' }),
    }))
    expect(result.id).toBe('tool-confirm-c1')
  })

  it('ask_user with request_id → "ask-user-{id}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'ask_user',
      metadata: JSON.stringify({ request_id: 'r1' }),
    }))
    expect(result.id).toBe('ask-user-r1')
  })

  it('legacy review_prompt with prompt_id keeps a stable id (defensive fallback)', () => {
    // Legacy rows are normally DROPPED before conversion
    // (isLegacyReviewPromptRow → history-load filter in ChatArea). This pins
    // the fallback conversion so a row that ever bypasses the filter still
    // converts to a stable, non-duplicating id.
    const result = chatMessageToUI(makeMsg({
      role: 'review_prompt',
      metadata: JSON.stringify({ prompt_id: 'p-abc' }),
    }))
    expect(result.id).toBe('review-prompt-p-abc')
  })

  it('legacy review_prompt maps to a status line (defensive fallback)', () => {
    // The filter hides these rows; if one is ever converted the legacy role
    // map leaves it a muted status line (autonomy_decision pattern) rather
    // than raw content, with no decision buttons.
    const result = chatMessageToUI(makeMsg({
      role: 'review_prompt',
      content: 'Review the changes?',
      metadata: JSON.stringify({ prompt_id: 'p-abc' }),
    }))
    expect(result.type).toBe('status')
    expect(result.content).toBe('Review the changes?')
  })

  it('legacy review_prompt without prompt_id → "history-{dbId}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'review_prompt',
      metadata: JSON.stringify({}),
    }))
    expect(result.id).toMatch(/^history-/)
  })

  it('goal_proposal with request_id → "goal-proposal-{id}" (stable across reload)', () => {
    // The live handler (handleGoalProposalEvent) adds a card with id
    // `goal-proposal-${request_id}`. The reloaded history record must produce
    // the SAME id or mergeHistoryMessages cannot dedupe → duplicate cards.
    const result = chatMessageToUI(makeMsg({
      role: 'goal_proposal',
      metadata: JSON.stringify({ request_id: 'gp_42', condition: 'c', verify: 'v' }),
    }))
    expect(result.id).toBe('goal-proposal-gp_42')
  })

  it('goal_proposal without request_id → "history-{dbId}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'goal_proposal',
      metadata: JSON.stringify({ condition: 'c', verify: 'v' }),
    }))
    expect(result.id).toMatch(/^history-/)
  })

  it('goal_verdict with attempt → "goal-verdict-{attempt}" (stable across reload)', () => {
    // The live handler (handleGoalVerdictEvent) adds the card with id
    // `goal-verdict-${attempt}` when the payload predates the goal-run
    // stamp. The reloaded history row must produce the SAME id, and the
    // content must be the verdict message text (the persister stores the
    // payload's `text` as the row content; the metadata copy is preferred
    // defensively).
    const text = 'The independent verifier rejected attempt 2: the build is red.'
    const result = chatMessageToUI(makeMsg({
      role: 'goal_verdict',
      content: text,
      metadata: JSON.stringify({ kind: 'goal_verdict', attempt: 2, turn: 2, text }),
    }))
    expect(result.id).toBe('goal-verdict-2')
    expect(result.type).toBe('goal_verdict')
    expect(result.content).toBe(text)
  })

  it('goal_verdict with the goal-run stamp → "goal-verdict-{created_at}-{attempt}"', () => {
    // Attempt numbers reset per goal run, so the deterministic id keys on the
    // goal run's created_at stamp TOO: two goal runs' same-attempt verdict
    // rows in one session must produce two distinct ids (never overwrite
    // each other on a reload's id-indexed merge).
    const text = 'The independent verifier rejected attempt 1: the build is red.'
    const result = chatMessageToUI(makeMsg({
      role: 'goal_verdict',
      content: text,
      metadata: JSON.stringify({ kind: 'goal_verdict', attempt: 1, turn: 1, created_at: 1724073600000, text }),
    }))
    expect(result.id).toBe('goal-verdict-1724073600000-1')
    const otherRun = chatMessageToUI(makeMsg({
      role: 'goal_verdict',
      content: text,
      metadata: JSON.stringify({ kind: 'goal_verdict', attempt: 1, turn: 1, created_at: 1724073700000, text }),
    }))
    expect(otherRun.id).toBe('goal-verdict-1724073700000-1')
    expect(otherRun.id).not.toBe(result.id)
  })

  it('goal_verdict with raw-JSON legacy content reconstructs the text from metadata', () => {
    // Older rows whose content fell back to the raw metadata JSON must still
    // render the message, not the serialized payload.
    const text = 'The independent verifier rejected attempt 1: nope.'
    const raw = JSON.stringify({ kind: 'goal_verdict', attempt: 1, reason: 'nope', text })
    const result = chatMessageToUI(makeMsg({
      role: 'goal_verdict',
      content: raw,
      metadata: raw,
    }))
    expect(result.content).toBe(text)
    expect(result.id).toBe('goal-verdict-1')
  })

  it('goal_verdict without attempt → "history-{dbId}"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'goal_verdict',
      content: 'x',
      metadata: JSON.stringify({ kind: 'goal_verdict' }),
    }))
    expect(result.id).toMatch(/^history-/)
  })

  it('no metadata → id starts with "history-"', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'tool_call',
      metadata: '',
    }))
    expect(result.id).toMatch(/^history-/)
  })
})

// ---------------------------------------------------------------------------
// 4. chatMessageToUI end-to-end
// ---------------------------------------------------------------------------
describe('chatMessageToUI end-to-end', () => {
  it('parses metadata from JSON string', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'error',
      metadata: JSON.stringify({ error: 'oops' }),
    }))
    expect(result.metadata).toEqual({ error: 'oops' })
  })

  it('uses metadata object directly if not a string', () => {
    // In practice metadata is a string, but the code handles objects too
    const result = chatMessageToUI(makeMsg({
      role: 'error',
      metadata: { error: 'oops' } as unknown as string,
    }))
    expect(result.metadata).toEqual({ error: 'oops' })
  })

  it('metadata null → metadata field is undefined', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'user',
      content: 'hi',
      metadata: null as unknown as string,
    }))
    expect(result.metadata).toBeUndefined()
  })

  it('metadata undefined → metadata field is undefined', () => {
    const msg = makeMsg({ role: 'user', content: 'hi' })
      ; (msg as unknown as Record<string, unknown>).metadata = undefined
    const result = chatMessageToUI(msg)
    expect(result.metadata).toBeUndefined()
  })

  it('invalid JSON in metadata → metadata is undefined, no error', () => {
    const result = chatMessageToUI(makeMsg({
      role: 'user',
      content: 'hi',
      metadata: '{bad json',
    }))
    expect(result.metadata).toBeUndefined()
  })

  it('timestamp conversion from created_at', () => {
    const result = chatMessageToUI(makeMsg({
      created_at: '2025-06-15T10:30:00Z',
    }))
    expect(result.timestamp).toBe(new Date('2025-06-15T10:30:00Z').getTime())
  })

  it('missing created_at → timestamp is 0', () => {
    const msg = makeMsg({ created_at: '' })
    const result = chatMessageToUI(msg)
    expect(result.timestamp).toBe(0)
  })

  it('unknown role → type defaults to assistant', () => {
    const result = chatMessageToUI(makeMsg({ role: 'nonexistent' }))
    expect(result.type).toBe('assistant')
  })

  it('merges the persisted answer_id into metadata, keeping existing fields', () => {
    const msg = { ...makeMsg({ role: 'assistant', metadata: JSON.stringify({ other: 'kept' }) }), answer_id: 'ans-1' }
    const result = chatMessageToUI(msg as unknown as Parameters<typeof chatMessageToUI>[0])
    expect(result.metadata).toEqual({ other: 'kept', answer_id: 'ans-1' })
  })

  it('leaves metadata untouched when the row carries no answer_id', () => {
    const result = chatMessageToUI(makeMsg({ role: 'assistant', metadata: JSON.stringify({ other: 'kept' }) }))
    expect(result.metadata).toEqual({ other: 'kept' })
  })

  it('sessionId is mapped from session_id', () => {
    const result = chatMessageToUI(makeMsg({ session_id: 'abc-123' }))
    expect(result.sessionId).toBe('abc-123')
  })
})

// ---------------------------------------------------------------------------
// 5. rebuildPlanFromHistory
// ---------------------------------------------------------------------------
describe('rebuildPlanFromHistory', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'user',
      content: '',
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('calls clearPlan and setPlan with reconstructed plan group', () => {
    const clearPlan = vi.fn()
    const setPlan = vi.fn()

    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'Build something' }),
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: {
          steps: [
            { id: 'step-0', description: 'Setup project', summary: 'Setup', status: 'pending' },
            { id: 'step-1', description: 'Implement feature', summary: 'Implement', status: 'pending' },
          ],
        },
      }),
      makeUI({
        type: 'plan_step_start',
        metadata: { step_id: 'step-0' },
      }),
      makeUI({
        type: 'plan_step_complete',
        metadata: { step_id: 'step-0', success: true, duration: 1200 },
      }),
    ]

    rebuildPlanFromHistory(messages, { clearPlan, setPlan })

    expect(clearPlan).toHaveBeenCalledOnce()
    expect(setPlan).toHaveBeenCalledOnce()

    const group = setPlan.mock.calls[0]![0]
    expect(group.items).toHaveLength(2)
    expect(group.items[0].id).toBe('step-0')
    expect(group.items[0].status).toBe('completed')
    expect(group.items[0].duration).toBe(1200)
    expect(group.items[1].id).toBe('step-1')
    expect(group.items[1].status).toBe('pending')
    expect(group.completedCount).toBe(1)
    expect(group.totalCount).toBe(2)
  })

  it('calls clearPlan but not setPlan when no plan message exists', () => {
    const clearPlan = vi.fn()
    const setPlan = vi.fn()

    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'Hello' }),
      makeUI({ type: 'assistant', content: 'Hi there' }),
    ]

    rebuildPlanFromHistory(messages, { clearPlan, setPlan })

    expect(clearPlan).toHaveBeenCalledOnce()
    expect(setPlan).not.toHaveBeenCalled()
  })

  it('ignores step_todo_update messages (checklists are handled by groupMessages, not planStore)', () => {
    const clearPlan = vi.fn()
    const setPlan = vi.fn()

    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: {
          steps: [{ id: 'step-0', description: 'Do work', summary: 'Work', status: 'pending' }],
        },
      }),
      makeUI({
        type: 'step_todo_update',
        metadata: {
          step_id: 'step-0',
          items: [
            { text: 'Task A', checked: true },
            { text: 'Task B', checked: false },
          ],
        },
      }),
    ]

    rebuildPlanFromHistory(messages, { clearPlan, setPlan })

    const group = setPlan.mock.calls[0]![0]
    // PlanItem no longer has todoItems — checklists are DisplayItem.kind='checklist'
    expect(group.items[0].todoItems).toBeUndefined()
  })

  it('replays plan_step_paused as a paused item; untouched steps stay pending', () => {
    const clearPlan = vi.fn()
    const setPlan = vi.fn()

    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'Build something' }),
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: {
          steps: [
            { id: 'step-0', description: 'Setup project', summary: 'Setup', status: 'pending' },
            { id: 'step-1', description: 'Implement feature', summary: 'Implement', status: 'pending' },
            { id: 'step-2', description: 'Ship it', summary: 'Ship', status: 'pending' },
          ],
        },
      }),
      makeUI({ type: 'plan_step_start', metadata: { step_id: 'step-0' } }),
      makeUI({ type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 800 } }),
      makeUI({ type: 'plan_step_start', metadata: { step_id: 'step-1' } }),
      makeUI({ type: 'plan_step_paused', metadata: { step_id: 'step-1', duration: 4200 } }),
    ]

    rebuildPlanFromHistory(messages, { clearPlan, setPlan })

    const group = setPlan.mock.calls[0]![0]
    expect(group.items[0]!.status).toBe('completed')
    // The paused checkpoint survives the restart — started but unfinished.
    expect(group.items[1]!.status).toBe('paused')
    expect(group.items[1]!.duration).toBe(4200)
    // A pause is not a completion: untouched steps keep 'pending' and the
    // completion counters are unchanged.
    expect(group.items[2]!.status).toBe('pending')
    expect(group.completedCount).toBe(1)
    expect(group.failedCount).toBe(0)
  })
})

describe('groupMessages — pause checkpoints', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'user',
      content: '',
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('renders a persisted goal_verdict row as a dedicated verdict card (badge, attempt, reason, evidence)', () => {
    // After a restart the verdict renders from the persisted row (the same
    // path the live card takes): a dedicated goal_verdict DisplayItem —
    // NOT a generic service card — carrying the verdict outcome, the
    // adjudicated attempt number, the reason and the evidence links.
    const result = groupMessages([
      makeUI({
        id: 'goal-verdict-2',
        type: 'goal_verdict',
        content: 'The independent verifier rejected attempt 2: the build is red.',
        metadata: {
          kind: 'goal_verdict',
          verdict: 'not_met',
          attempt: 2,
          turn: 2,
          reason: 'the build is red',
          evidence: [{ type: 'file', ref: 'core/x.go', summary: 'changed' }],
        },
      }),
    ])
    const verdict = result.items.find((it) => it.kind === 'goal_verdict')
    expect(verdict).toBeDefined()
    expect((verdict as { verdict: string }).verdict).toBe('not_met')
    expect((verdict as { attempt: number }).attempt).toBe(2)
    expect((verdict as { reason: string }).reason).toBe('the build is red')
    expect((verdict as { evidence?: Array<{ ref: string }> }).evidence?.[0]?.ref).toBe('core/x.go')
    // The generic service card is gone — the verdict is its own card kind.
    expect(result.items.some((it) => it.kind === 'service')).toBe(false)
  })

  it('renders a persisted goal_verdict row with blocked verdict and malformed-evidence narrowing', () => {
    // A blocked verdict (unachievable as formulated) keeps its outcome; a
    // malformed evidence entry drops out of the parsed list instead of
    // reaching the card.
    const result = groupMessages([
      makeUI({
        id: 'goal-verdict-3',
        type: 'goal_verdict',
        content: 'BLOCKED — the goal is unachievable as formulated.',
        metadata: {
          kind: 'goal_verdict',
          verdict: 'blocked',
          attempt: 3,
          reason: 'contradictory criteria',
          evidence: [{ type: 'file', ref: 'core/x.go' }, 'garbage'],
        },
      }),
    ])
    const verdict = result.items.find((it) => it.kind === 'goal_verdict') as
      | { verdict: string; attempt: number; evidence?: unknown[] }
      | undefined
    expect(verdict).toBeDefined()
    expect(verdict?.verdict).toBe('blocked')
    expect(verdict?.attempt).toBe(3)
    expect(verdict?.evidence).toBeUndefined()
  })

  it('falls a goal_verdict row without metadata back to the not_met defaults', () => {
    // A legacy row with no metadata at all still renders the card: verdict
    // defaults to not_met, attempt to 0, reason empty (the body falls back
    // to the row content).
    const result = groupMessages([
      makeUI({
        id: 'goal-verdict-legacy',
        type: 'goal_verdict',
        content: 'The independent verifier rejected the claim.',
      }),
    ])
    const verdict = result.items.find((it) => it.kind === 'goal_verdict') as
      | { verdict: string; attempt: number; reason: string }
      | undefined
    expect(verdict).toBeDefined()
    expect(verdict?.verdict).toBe('not_met')
    expect(verdict?.attempt).toBe(0)
    expect(verdict?.reason).toBe('')
  })

  it('flips an open plan_step block to paused on plan_step_paused', () => {
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      makeUI({ type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'write_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      makeUI({ id: 'pause-1', type: 'plan_step_paused', metadata: { step_id: 'step-0', duration: 1500 } }),
    ])

    const step = result.items.find((it) => it.kind === 'plan_step')
    expect(step).toBeDefined()
    expect((step as { status: string }).status).toBe('paused')
    expect((step as { duration?: number }).duration).toBe(1500)
  })

  it('keeps the paused block open so post-resume children still nest under it', () => {
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      makeUI({ type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ id: 'pause-1', type: 'plan_step_paused', metadata: { step_id: 'step-0', duration: 1500 } }),
      // After a Resume the run re-enters the step (re-emitting plan_step_start,
      // which the reuse branch folds into this block) — children keep nesting
      // under the same block.
      makeUI({ type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      makeUI({ type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 5000 } }),
    ])

    const step = result.items.find((it) => it.kind === 'plan_step')
    expect(step).toBeDefined()
    expect((step as { status: string }).status).toBe('completed')
    const children = (step as { children: Array<{ kind: string }> }).children
    expect(children).toHaveLength(1)
    expect(children[0]!.kind).toBe('tool')
  })

  it('reuses the paused plan_step block on the re-emitted resume plan_step_start (no isRetry duplicate)', () => {
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      makeUI({ type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'write_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      makeUI({ id: 'pause-1', type: 'plan_step_paused', metadata: { step_id: 'step-0', duration: 1500 } }),
      // The emitter clears its dedup on pause, so the resumed run re-emits
      // plan_step_start for the same step_id. It must continue the paused
      // block — a pause is a checkpoint, not a retry.
      makeUI({ id: 'start-2', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      makeUI({ type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 5000 } }),
    ])

    const steps = result.items.filter((it) => it.kind === 'plan_step')
    expect(steps).toHaveLength(1)
    const step = steps[0] as { status: string; isRetry?: boolean; children: Array<{ kind: string }> }
    expect(step.isRetry).toBeUndefined()
    expect(step.status).toBe('completed')
    // Children from both the pre-pause and post-resume attempts nest together.
    expect(step.children).toHaveLength(2)
  })

  it('reuses an interrupted (still-running) plan_step block on the re-emitted resume plan_step_start (no isRetry duplicate)', () => {
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      // The step started, then the process died / crashed before any terminal
      // event (plan_step_complete / plan_step_paused) was persisted — so the
      // block survives the restart still open and 'running'.
      makeUI({ id: 'start-1', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'write_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      // The restarted run re-emits plan_step_start for the same step_id (the
      // emitter's dedupe is per-process and was lost). It must continue the
      // SAME open block — an interruption is a checkpoint, not a retry.
      makeUI({ id: 'start-2', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'step-0', args: '{}', completed: true } }),
      makeUI({ type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 5000 } }),
    ])

    const steps = result.items.filter((it) => it.kind === 'plan_step')
    expect(steps).toHaveLength(1)
    const step = steps[0] as { status: string; isRetry?: boolean; children: Array<{ kind: string }> }
    expect(step.isRetry).toBeUndefined()
    expect(step.status).toBe('completed')
    // Children from both the pre-crash and post-restart attempts nest together.
    expect(step.children).toHaveLength(2)
  })

  it('still opens a fresh isRetry block when a FAILED step is re-run on resume', () => {
    // Contrast with the interruption case above: a cooperative failure is
    // terminal (plan_step_complete removed the block from openSteps), so a
    // resumed re-run legitimately opens a separate retry block.
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      makeUI({ id: 'start-1', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ id: 'done-1', type: 'plan_step_complete', metadata: { step_id: 'step-0', success: false, duration: 1000, error: 'boom' } }),
      makeUI({ id: 'start-2', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ id: 'done-2', type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 2000 } }),
    ])

    const steps = result.items.filter((it) => it.kind === 'plan_step')
    expect(steps).toHaveLength(2)
    expect((steps[0] as { status: string }).status).toBe('failed')
    const retry = steps[1] as { status: string; isRetry?: boolean }
    expect(retry.isRetry).toBe(true)
    expect(retry.status).toBe('completed')
  })

  it('groups a restart+resume history with one block per step and no isRetry (post-fix resume emits only the pending step)', () => {
    // Regression (issue AC#1): A and B completed, C still pending, then the
    // app restarts. After the restart the full persisted history is
    // regrouped from scratch (groupMessages over every row), and the resumed
    // run appends its events. Post-fix the resume re-emits plan_step_start
    // ONLY for the unfinished step — so the regrouped tree must show exactly
    // one block per step, no isRetry duplicates for the completed steps, and
    // the fresh start for the pending step must not be miscounted as a retry
    // (it is that step's first start in this grouping pass).
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: {
          steps: [
            { id: 'step-0', description: 'Setup project', summary: 'Setup', status: 'pending' },
            { id: 'step-1', description: 'Implement feature', summary: 'Implement', status: 'pending' },
            { id: 'step-2', description: 'Ship it', summary: 'Ship', status: 'pending' },
          ],
        },
      }),
      // Pre-restart run: A and B completed, C never started.
      makeUI({ id: 'start-a', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup project', summary: 'Setup' } }),
      makeUI({ id: 'done-a', type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 1000 } }),
      makeUI({ id: 'start-b', type: 'plan_step_start', metadata: { step_id: 'step-1', description: 'Implement feature', summary: 'Implement' } }),
      makeUI({ id: 'done-b', type: 'plan_step_complete', metadata: { step_id: 'step-1', success: true, duration: 2000 } }),
      // --- restart: the history regrouping above is the restart boundary;
      // the resumed run appends events for the pending step only.
      makeUI({ id: 'start-c-resume', type: 'plan_step_start', metadata: { step_id: 'step-2', description: 'Ship it', summary: 'Ship' } }),
      makeUI({ id: 'done-c-resume', type: 'plan_step_complete', metadata: { step_id: 'step-2', success: true, duration: 3000 } }),
    ])

    const steps = result.items.filter((it) => it.kind === 'plan_step')
    // Exactly one block per plan step — no duplicate isRetry blocks.
    expect(steps).toHaveLength(3)
    expect(steps.map((s) => (s as { stepId: string }).stepId)).toEqual(['step-0', 'step-1', 'step-2'])
    for (const s of steps) {
      expect((s as { isRetry?: boolean }).isRetry).toBeUndefined()
      // A/B keep their completed status through the regroup; C completes too.
      expect((s as { status: string }).status).toBe('completed')
    }
  })

  it('opens a fresh isRetry block when a COMPLETED step is forcibly re-run (execute_plan)', () => {
    // Pin (issue AC#3), contrast with the resume-reuse cases above: a
    // deliberate re-run of an already COMPLETED step is a genuine retry. The
    // terminal plan_step_complete removed the block from openSteps, so the
    // forced re-run opens a SEPARATE isRetry block and the original
    // completed block keeps its own status.
    const result = groupMessages([
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step-0', description: 'Setup', summary: 'Setup', status: 'pending' }] },
      }),
      makeUI({ id: 'start-1', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ id: 'done-1', type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 1000 } }),
      // Forced re-run of the completed step via execute_plan: a new block.
      makeUI({ id: 'start-2', type: 'plan_step_start', metadata: { step_id: 'step-0', description: 'Setup', summary: 'Setup' } }),
      makeUI({ id: 'done-2', type: 'plan_step_complete', metadata: { step_id: 'step-0', success: true, duration: 2000 } }),
    ])

    const steps = result.items.filter((it) => it.kind === 'plan_step')
    expect(steps).toHaveLength(2)
    const first = steps[0] as { id: string; status: string; isRetry?: boolean }
    expect(first.id).toBe('start-1')
    expect(first.status).toBe('completed')
    expect(first.isRetry).toBeUndefined()
    const rerun = steps[1] as { id: string; status: string; isRetry?: boolean }
    expect(rerun.id).toBe('start-2')
    expect(rerun.isRetry).toBe(true)
    expect(rerun.status).toBe('completed')
  })

  it('flips a subagent block to paused on subagent_paused (pure delegate run)', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
    ])

    const sub = result.items.find((it) => it.kind === 'subagent')
    expect(sub).toBeDefined()
    expect((sub as { status: string }).status).toBe('paused')
    expect((sub as { duration?: number }).duration).toBe(700)
  })

  it('subagent_paused followed by subagent_complete settles the block', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      makeUI({ type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 3000 } }),
    ])

    const sub = result.items.find((it) => it.kind === 'subagent')
    expect(sub).toBeDefined()
    expect((sub as { status: string }).status).toBe('completed')
    expect((sub as { duration?: number }).duration).toBe(3000)
  })

  it('a resumed re-emitted subagent_launch continues the paused block instead of opening a duplicate', () => {
    // Pause → resume with a history reload in between: the backend persists a
    // SECOND subagent_launch row for the same delegation id (SaveMessage is
    // append-always), so the replayed history carries the launch twice. The
    // replay must continue the SAME (old) block — flip it back to running —
    // and never strand the original block paused forever beside a duplicate.
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'child-1', type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      // Resume wave: re-emitted launch for the SAME step id (a fresh row,
      // distinct message id — the reload case; the live case upserts one row).
      makeUI({ id: 'relaunch-2', type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'child-2', type: 'tool_call', metadata: { tool: 'grep', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ id: 'done-2', type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 3000 } }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    expect(subs).toHaveLength(1)
    const sub = subs[0] as { status: string; duration?: number; children: Array<{ kind: string }> }
    expect(sub.status).toBe('completed')
    expect(sub.duration).toBe(3000)
    // Both pre-pause and post-resume children nest under the ONE block.
    expect(sub.children.filter((c) => c.kind === 'tool')).toHaveLength(2)
  })

  it('a resumed re-launch of a crash-interrupted (still running) block continues it too', () => {
    // Abrupt interruption: the block was left RUNNING by the replay (launch
    // persisted, no terminal event) and the relaunched unit re-emits the
    // launch — a recoverable checkpoint, not a retry: same block, no duplicate.
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'relaunch-2', type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'child-2', type: 'tool_call', metadata: { tool: 'grep', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ id: 'done-2', type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 3000 } }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    expect(subs).toHaveLength(1)
    expect((subs[0] as { status: string }).status).toBe('completed')
  })

  it('attaches the failure reason to a failed subagent_complete block', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: false, duration: 3000, error: 'max steps exceeded' } }),
    ])

    const sub = result.items.find((it) => it.kind === 'subagent') as { status: string; error?: string }
    expect(sub).toBeDefined()
    expect(sub.status).toBe('failed')
    expect(sub.error).toBe('max steps exceeded')
  })

  it('nests a delegated subagent\u2019s OWN plan steps under the subagent block (plan_step_id = delegation id)', () => {
    // The delegate's emitter is a WithPlanStepID copy scoped to the
    // delegation step id, so its own plan_step_start events carry
    // plan_step_id = 'delegate-1' — they must nest under the subagent block,
    // not spread at root level.
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'exec-1', type: 'tool_call', content: '', metadata: { tool: 'execute_plan', plan_step_id: 'delegate-1', args: '{}' } }),
      makeUI({ id: 'start-1', type: 'plan_step_start', metadata: { step_id: 'step-1', description: 'Read', summary: 'Read', plan_step_id: 'delegate-1' } }),
      makeUI({ id: 'done-1', type: 'plan_step_complete', metadata: { step_id: 'step-1', success: true, duration: 1000, plan_step_id: 'delegate-1' } }),
      makeUI({ id: 'start-2', type: 'plan_step_start', metadata: { step_id: 'step-2', description: 'Write', summary: 'Write', plan_step_id: 'delegate-1' } }),
      makeUI({ id: 'done-2', type: 'plan_step_complete', metadata: { step_id: 'step-2', success: true, duration: 2000, plan_step_id: 'delegate-1' } }),
      makeUI({ id: 'fin-1', type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 9000 } }),
    ])

    const rootSteps = result.items.filter((it) => it.kind === 'plan_step')
    expect(rootSteps).toHaveLength(0) // both steps nest inside the block
    const sub = result.items.find((it) => it.kind === 'subagent') as { children: DisplayItem[]; status: string }
    expect(sub).toBeDefined()
    expect(sub.status).toBe('completed')
    const nested = sub.children.filter((it) => it.kind === 'plan_step') as Array<{ stepId: string; status: string }>
    expect(nested.map((s) => s.stepId)).toEqual(['step-1', 'step-2'])
    expect(nested.every((s) => s.status === 'completed')).toBe(true)
  })

  it('does NOT nest a root-plan step whose parent block already settled (no live openSteps entry)', () => {
    // The parent delegation completed and left openSteps; a late
    // plan_step_start carrying its id must not resurrect the block as a
    // nesting target — the root placement keeps the step visible.
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 1000 } }),
      makeUI({ id: 'late-start', type: 'plan_step_start', metadata: { step_id: 'step-9', description: 'Late', summary: 'Late', plan_step_id: 'delegate-1' } }),
    ])

    const rootSteps = result.items.filter((it) => it.kind === 'plan_step')
    expect(rootSteps).toHaveLength(1)
    expect((rootSteps[0] as { stepId: string }).stepId).toBe('step-9')
  })

  it('does not nest a block under ITSELF when a resume re-launch carries its own id (guard parent !== item)', () => {
    // A resume re-emits subagent_launch for a still-open delegation; the
    // event's plan_step_id IS the delegation's own step id. Nesting the fresh
    // block under itself would drop it from the tree entirely — and the
    // re-entry branch continues the SAME paused block instead of opening a
    // duplicate, so there is exactly one block, back to running.
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      // Resume: backend re-emits the launch with the SAME task id — and the
      // scoped emitter's plan_step_id is that same id.
      makeUI({ id: 'relaunch', type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic', plan_step_id: 'delegate-1' } }),
      makeUI({ id: 'th-1', type: 'thought', content: 'working', metadata: { reasoning: '', plan_step_id: 'delegate-1' } }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    // Re-entry: the re-emitted launch continues the paused block — one block,
    // flipped back to running, never a duplicate root block.
    expect(subs).toHaveLength(1)
    const sub = subs[0] as { status: string; children: DisplayItem[] }
    expect(sub.status).toBe('running')
    expect(sub.children.some((it) => it.kind === 'subagent')).toBe(false)
    // The thought nests under the (single) resumed block.
    expect(sub.children.some((it) => it.kind === 'thought')).toBe(true)
  })

  it('resumes a paused subagent in the SAME block on the first post-pause child', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      // On resume the Conductor re-invokes delegate with the same task id, so
      // the re-emitted subagent_launch collapses into the existing launch row
      // (deterministic id, live upsert) — no second launch message reaches the
      // replay. The first post-pause child is the resume proof: same block,
      // badge back to 'running', children keep nesting under it.
      makeUI({ type: 'tool_call', metadata: { tool: 'grep', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ type: 'assistant', content: 'Continuing the research...', metadata: { plan_step_id: 'delegate-1' } }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    expect(subs).toHaveLength(1)
    const sub = subs[0] as { status: string; children: Array<{ kind: string }> }
    expect(sub.status).toBe('running')
    expect(sub.children).toHaveLength(3)
  })

  it('resumed subagent block settles via subagent_complete after the post-pause activity', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      makeUI({ type: 'tool_call', metadata: { tool: 'grep', plan_step_id: 'delegate-1', args: '{}', completed: true } }),
      makeUI({ type: 'subagent_complete', metadata: { step_id: 'delegate-1', success: true, duration: 3000 } }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    expect(subs).toHaveLength(1)
    const sub = subs[0] as { status: string; duration?: number }
    expect(sub.status).toBe('completed')
    expect(sub.duration).toBe(3000)
  })

  it('a post-pause checklist also flips the paused subagent block back to running', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      makeUI({
        type: 'step_todo_update',
        metadata: { step_id: 'delegate-1', items: [{ text: 'Re-scan sources', checked: false }] },
      }),
    ])

    const subs = result.items.filter((it) => it.kind === 'subagent')
    expect(subs).toHaveLength(1)
    expect((subs[0] as { status: string }).status).toBe('running')
    const children = (subs[0] as { children: Array<{ kind: string }> }).children
    expect(children).toHaveLength(1)
    expect(children[0]!.kind).toBe('checklist')
  })

  it('keeps the paused badge when no activity follows the pause (still paused)', () => {
    const result = groupMessages([
      makeUI({ type: 'subagent_launch', metadata: { step_id: 'delegate-1', description: 'Research topic' } }),
      makeUI({ id: 'pause-1', type: 'subagent_paused', metadata: { step_id: 'delegate-1', duration: 700 } }),
      // A child keyed to a DIFFERENT step must not flip this block.
      makeUI({ type: 'tool_call', metadata: { tool: 'read_file', plan_step_id: 'delegate-2', args: '{}', completed: true } }),
    ])

    const sub = result.items.find((it) => it.kind === 'subagent')
    expect(sub).toBeDefined()
    expect((sub as { status: string }).status).toBe('paused')
  })

  it('maps the persisted pause roles through roleToType for history reload', () => {
    expect(roleToType.plan_step_paused).toBe('plan_step_paused')
    expect(roleToType.subagent_paused).toBe('subagent_paused')
  })
})

describe('groupMessages — checklist', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'step_todo_update',
      content: '',
      metadata: {},
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('creates a checklist DisplayItem from step_todo_update', () => {
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-1',
        type: 'step_todo_update',
        metadata: {
          step_id: 'step_1',
          items: [
            { text: 'Task A', checked: false },
            { text: 'Task B', checked: false },
          ],
        },
      }),
    ]

    const result = groupMessages(messages)
    const checklist = result.items.find(i => i.kind === 'checklist')
    expect(checklist).toBeDefined()
    expect(checklist!.kind).toBe('checklist')
    if (checklist!.kind === 'checklist') {
      expect(checklist!.stepId).toBe('step_1')
      expect(checklist!.items).toHaveLength(2)
      expect(checklist!.active).toBe(true)
    }
  })

  it('marks checklist as settled (active=false) when all items are checked', () => {
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-1',
        type: 'step_todo_update',
        metadata: {
          step_id: 'step_1',
          items: [
            { text: 'Task A', checked: true },
            { text: 'Task B', checked: true },
          ],
        },
      }),
    ]

    const result = groupMessages(messages)
    const checklist = result.items.find(i => i.kind === 'checklist')
    if (checklist?.kind === 'checklist') {
      expect(checklist.active).toBe(false)
    }
  })

  it('creates a standalone checklist when step_id is empty', () => {
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-1',
        type: 'step_todo_update',
        metadata: {
          step_id: '',
          items: [{ text: 'Standalone task', checked: false }],
        },
      }),
    ]

    const result = groupMessages(messages)
    const checklist = result.items.find(i => i.kind === 'checklist')
    if (checklist?.kind === 'checklist') {
      expect(checklist.stepId).toBeNull()
      expect(checklist.active).toBe(true)
    }
  })

  it('supersedes previous checklist for the same step', () => {
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-1',
        type: 'step_todo_update',
        metadata: {
          step_id: 'step_1',
          items: [{ text: 'Task A', checked: false }],
        },
      }),
      makeUI({
        id: 'cl-2',
        type: 'step_todo_update',
        metadata: {
          step_id: 'step_1',
          items: [{ text: 'Task A', checked: true }],
        },
      }),
    ]

    const result = groupMessages(messages)
    const checklists = result.items.filter(i => i.kind === 'checklist')
    expect(checklists).toHaveLength(1)
    if (checklists[0]!.kind === 'checklist') {
      expect(checklists[0]!.id).toBe('cl-2')
      expect(checklists[0]!.items[0]!.checked).toBe(true)
    }
  })

  it('collapses multiple root-level checklists (different step_ids) into one', () => {
    // A standalone checklist (step_id "") and an ad-hoc step_id whose
    // plan_step block is suppressed both render at the ROOT level. They must
    // share one key so they supersede each other instead of stacking.
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-main',
        type: 'step_todo_update',
        metadata: {
          step_id: 'main',
          items: [{ text: 'Ad-hoc task', checked: false }],
        },
      }),
      makeUI({
        id: 'cl-standalone',
        type: 'step_todo_update',
        metadata: {
          step_id: '',
          items: [{ text: 'Standalone task', checked: false }],
        },
      }),
    ]

    const result = groupMessages(messages)
    const checklists = result.items.filter(i => i.kind === 'checklist')
    expect(checklists).toHaveLength(1)
    if (checklists[0]!.kind === 'checklist') {
      expect(checklists[0]!.id).toBe('cl-standalone')
    }
  })

  it('keeps one root checklist alongside one nested step checklist', () => {
    // A plan_step block for step_1 stays open; its checklist nests inside it.
    // A concurrent standalone checklist belongs to the root level and must NOT
    // clobber the step checklist (different levels, different keys).
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'plan-1',
        type: 'plan',
        content: '',
        metadata: { steps: [{ id: 'step_1', description: 'First', summary: 'First' }] },
      }),
      makeUI({
        id: 'step-start',
        type: 'plan_step_start',
        metadata: { step_id: 'step_1', description: 'First', summary: 'First' },
      }),
      makeUI({
        id: 'cl-step',
        type: 'step_todo_update',
        metadata: { step_id: 'step_1', items: [{ text: 'Step task', checked: false }] },
      }),
      makeUI({
        id: 'cl-root',
        type: 'step_todo_update',
        metadata: { step_id: '', items: [{ text: 'Root task', checked: false }] },
      }),
    ]

    const result = groupMessages(messages)
    const step = result.items.find(i => i.kind === 'plan_step')
    expect(step?.kind).toBe('plan_step')
    if (step?.kind === 'plan_step') {
      const stepChecklists = step.children.filter(i => i.kind === 'checklist')
      expect(stepChecklists).toHaveLength(1)
    }
    const rootChecklists = result.items.filter(i => i.kind === 'checklist')
    expect(rootChecklists).toHaveLength(1)
  })

  it('sinks active checklist to the end of the root container', () => {
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'cl-1',
        type: 'step_todo_update',
        metadata: {
          step_id: '',
          items: [{ text: 'Active task', checked: false }],
        },
      }),
      makeUI({
        id: 'msg-after',
        type: 'assistant',
        content: 'Working on it...',
        metadata: {},
      }),
    ]

    const result = groupMessages(messages)
    // Active checklist should be last (sunk below the assistant message)
    const lastItem = result.items[result.items.length - 1]
    expect(lastItem?.kind).toBe('checklist')
  })
})

describe('groupMessages — plan_review sinking', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'plan_review',
      content: '',
      metadata: {},
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('renders unresolved plan_review in items (sinks to end)', () => {
    const result = groupMessages([makeUI({ metadata: { resolved: false } })])
    const planReviews = result.items.filter(i => i.kind === 'plan_review')
    expect(planReviews).toHaveLength(1)
  })

  it('keeps resolved plan_review in items at stream position', () => {
    const result = groupMessages([makeUI({ metadata: { resolved: true, decision: 'approve' } })])
    const planReviews = result.items.filter(i => i.kind === 'plan_review')
    expect(planReviews).toHaveLength(1)
  })

  it('keeps only the last unresolved plan_review (replan cycle)', () => {
    const result = groupMessages([
      makeUI({ id: 'pr-1', metadata: { resolved: false } }),
      makeUI({ id: 'pr-2', metadata: { resolved: false } }),
    ])
    const planReviews = result.items.filter(i => i.kind === 'plan_review')
    expect(planReviews).toHaveLength(1)
    expect((planReviews[0]! as { message: ChatMessageUI }).message.id).toBe('pr-2')
  })

  it('keeps resolved plan_reviews at stream position alongside the last unresolved one', () => {
    const result = groupMessages([
      makeUI({ id: 'pr-1', metadata: { resolved: true, decision: 'approve' } }),
      makeUI({ id: 'pr-2', metadata: { resolved: false } }),
    ])
    const planReviews = result.items.filter(i => i.kind === 'plan_review')
    expect(planReviews).toHaveLength(2)
    expect((planReviews[planReviews.length - 1]! as { message: ChatMessageUI }).message.id).toBe('pr-2')
  })
})

describe('groupMessages — mcp_input grouping', () => {
  // The metadata shape handleMCPInputEvent writes (the mcp_input event's
  // payload mirrored verbatim, ADR-151).
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'mi-1',
      sessionId: 'sess-1',
      type: 'mcp_input',
      content: 'Which city?',
      metadata: {
        request_id: 'req-1',
        server: 'server-x',
        message: 'Which city?',
        schema: '{"type":"string","enum":["Copenhagen","Berlin"]}',
      },
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('renders the mcp_input prompt as exactly one mcp_input item', () => {
    const result = groupMessages([makeUI({})])
    const prompts = result.items.filter(i => i.kind === 'mcp_input')
    expect(prompts).toHaveLength(1)
    expect((prompts[0]! as { message: ChatMessageUI }).message.metadata?.request_id).toBe('req-1')
  })

  it('sinks an unresolved mcp_input card below later stream content', () => {
    const result = groupMessages([
      makeUI({}),
      makeUI({ id: 'msg-after', type: 'assistant', content: 'Working on it...', metadata: {} }),
    ])
    const prompts = result.items.filter(i => i.kind === 'mcp_input')
    expect(prompts).toHaveLength(1)
    // The pending action stays visible at the very bottom while content
    // streams in above it (the shared activeActions sinking discipline).
    expect(result.items[result.items.length - 1]?.kind).toBe('mcp_input')
  })

  it('keeps a settled mcp_input card at its stream position', () => {
    const result = groupMessages([
      makeUI({ metadata: { resolved: true, decision: 'accept', answer: '"Copenhagen"' } }),
      makeUI({ id: 'msg-after', type: 'assistant', content: 'Working on it...', metadata: {} }),
    ])
    const prompts = result.items.filter(i => i.kind === 'mcp_input')
    expect(prompts).toHaveLength(1)
    // A settled card is NOT sunk: it keeps its stream position and the later
    // assistant message renders after it.
    expect(result.items[result.items.length - 1]?.kind).toBe('assistant')
  })
})

describe('rebuildGoalFromHistory', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return {
      id: 'msg-1',
      sessionId: 'sess-1',
      type: 'user',
      content: '',
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('rebuilds the goal store from the latest persisted goal_status snapshot', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'build it' }),
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'active', turn: 1, condition: 'ship it', max_turns: 5 },
      }),
      makeUI({
        id: 'gs-2',
        type: 'goal_status',
        content: '',
        metadata: {
          status: 'met',
          turn: 2,
          condition: 'ship it',
          max_turns: 5,
          verdict: 'met',
          reason: 'tests green',
        },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, undefined)

    expect(setActiveGoal).toHaveBeenCalledOnce()
    const [sessionId, goal] = setActiveGoal.mock.calls[0]!
    expect(sessionId).toBe('sess-1')
    expect(goal.status).toBe('met')
    expect(goal.turn).toBe(2)
    expect(goal.condition).toBe('ship it')
    expect(goal.maxTurns).toBe(5)
    expect(goal.verdict).toBe('met')
    expect(goal.reason).toBe('tests green')
  })

  it('seeds the mid-loop goalProgress entry from the same latest snapshot', () => {
    // goal_progress events stay transient; their telemetry reaches durable
    // storage through the paired goal_status snapshot emitted in the same
    // beat (orchestrator_goal.go emits both at the loop tail). The rebuild
    // must fill the progress entry from that snapshot so it survives reload.
    const setActiveGoal = vi.fn()
    const setGoalProgress = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'active', turn: 3, condition: 'ship it', max_turns: 10 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress }, undefined)

    expect(setGoalProgress).toHaveBeenCalledOnce()
    expect(setGoalProgress).toHaveBeenCalledWith('sess-1', {
      turn: 3,
      maxTurns: 10,
      condition: 'ship it',
    })
  })

  it('does not seed goalProgress when no valid snapshot exists', () => {
    const setActiveGoal = vi.fn()
    const setGoalProgress = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'hello' }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress }, undefined)

    expect(setGoalProgress).not.toHaveBeenCalled()
  })

  it('preserves the proposal verify clause and verification mode on rebuild', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gp-1',
        type: 'goal_proposal',
        content: 'ship it',
        metadata: {
          request_id: 'gp_1',
          condition: 'ship it',
          verify: 'go test ./...',
          verification_mode: 're_derivation',
        },
      }),
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        // The snapshot neither echoes verify nor (on older backends) mode.
        metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, undefined)

    expect(setActiveGoal).toHaveBeenCalledOnce()
    const [, goal] = setActiveGoal.mock.calls[0]!
    expect(goal.verify).toBe('go test ./...')
    expect(goal.verificationMode).toBe('re_derivation')
  })

  it('prefers a snapshot verification mode over the proposal mode on rebuild', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gp-1',
        type: 'goal_proposal',
        content: 'ship it',
        metadata: { request_id: 'gp_1', condition: 'ship it', verify: 'v', verification_mode: 're_derivation' },
      }),
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5, verification_mode: 'executable' },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, undefined)

    expect(setActiveGoal).toHaveBeenCalledOnce()
    const [, goal] = setActiveGoal.mock.calls[0]!
    expect(goal.verify).toBe('v')
    expect(goal.verificationMode).toBe('executable')
  })

  it('does not call setActiveGoal when there is no goal_status snapshot', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({ type: 'user', content: 'hello' }),
      makeUI({ type: 'assistant', content: 'hi' }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, undefined)

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('ignores malformed goal_status rows', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'active' }, // missing turn/condition/max_turns
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, undefined)

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('does not clobber a newer in-memory goal snapshot', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'active', turn: 4, condition: 'ship it', max_turns: 5 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'met',
      turn: 5,
      maxTurns: 5,
    })

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('keeps a freshly-approved turn-0 seed over a stale prior-run snapshot', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'met', turn: 3, condition: 'ship it', max_turns: 5, created_at: 2000 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'active',
      turn: 0,
      verify: 'go test ./...',
    })

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('does not clobber a live snapshot from a newer run even when its turn is lower', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'met', turn: 3, condition: 'ship it', max_turns: 5, created_at: 1000 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'active',
      turn: 1,
      maxTurns: 5,
      createdAt: 2000,
    })

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('rebuilds over a stale in-memory snapshot from an older run even when its turn is higher', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'met', turn: 1, condition: 'ship it', max_turns: 5, created_at: 2000 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'met',
      turn: 5,
      maxTurns: 5,
      createdAt: 1000,
    })

    expect(setActiveGoal).toHaveBeenCalledOnce()
    const [sessionId, goal] = setActiveGoal.mock.calls[0]!
    expect(sessionId).toBe('sess-1')
    expect(goal.turn).toBe(1)
    expect(goal.createdAt).toBe(2000)
  })

  it('same run: does not clobber a newer in-memory turn', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'active', turn: 2, condition: 'ship it', max_turns: 5, created_at: 1000 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'active',
      turn: 3,
      maxTurns: 5,
      createdAt: 1000,
    })

    expect(setActiveGoal).not.toHaveBeenCalled()
  })

  it('same run: rebuilds over an equal or older in-memory turn', () => {
    const setActiveGoal = vi.fn()
    const messages: ChatMessageUI[] = [
      makeUI({
        id: 'gs-1',
        type: 'goal_status',
        content: '',
        metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5, created_at: 1000 },
      }),
    ]

    rebuildGoalFromHistory(messages, { setActiveGoal, setGoalProgress: vi.fn() }, {
      condition: 'ship it',
      status: 'active',
      turn: 2,
      maxTurns: 5,
      createdAt: 1000,
    })

    expect(setActiveGoal).toHaveBeenCalledOnce()
  })
})

describe('groupMessages — goal_status', () => {
  function makeUI(overrides: Partial<ChatMessageUI> = {}): ChatMessageUI {
    return {
      id: 'gs-1',
      sessionId: 'sess-1',
      type: 'goal_status',
      content: '',
      metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5 },
      timestamp: Date.now(),
      ...overrides,
    }
  }

  it('renders NO service notice for a CONFIRMED met snapshot — the pinned verdict card is the surface', () => {
    // ADR-161 D5: the former "Goal met (turn N/M)" status notice is gone; the
    // confirmation is the `goal_verdict` (met) card beside this snapshot.
    const result = groupMessages([makeUI({ metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5, verification: 'confirmed' } })])
    expect(result.items.filter(i => i.kind === 'service')).toHaveLength(0)
  })

  it('renders the "Goal met" notice for a verifier-less met snapshot — no verdict card exists for it', () => {
    // `goal_loop.verification: off` / the no-verifier seam emit no
    // goal_verdict card, so the status notice is the completion's only line.
    for (const verification of ['off', 'no_verifier']) {
      const result = groupMessages([makeUI({ metadata: { status: 'met', turn: 2, condition: 'ship it', max_turns: 5, verification } })])
      const notices = result.items.filter(i => i.kind === 'service')
      expect(notices).toHaveLength(1)
      expect(notices[0]!.content).toContain('Goal met (turn 2/5)')
    }
  })

  it('renders a terminal exhausted snapshot as a service transition notice', () => {
    const result = groupMessages([
      makeUI({
        id: 'gs-exhausted',
        metadata: { status: 'exhausted', turn: 5, condition: 'ship it', max_turns: 5 },
      }),
    ])
    const services = result.items.filter(i => i.kind === 'service')
    expect(services).toHaveLength(1)
    if (services[0]!.kind === 'service') {
      expect(services[0]!.content).toBe('Goal not reached — turn budget exhausted (turn 5/5)')
    }
  })

  it('skips a bare active snapshot (no transition notice)', () => {
    const result = groupMessages([
      makeUI({
        id: 'gs-active',
        metadata: { status: 'active', turn: 1, condition: 'ship it', max_turns: 5 },
      }),
    ])
    expect(result.items.filter(i => i.kind === 'service')).toHaveLength(0)
  })
})

// ---------------------------------------------------------------------------
// groupMessages — goal_phase markers + the met verdict (ADR-161 D5/D6)
// ---------------------------------------------------------------------------

describe('groupMessages — goal_phase / goal_verdict (met)', () => {
  function makeUI(overrides: Partial<ChatMessageUI> = {}): ChatMessageUI {
    return {
      id: 'gp-1',
      sessionId: 'sess-1',
      type: 'goal_phase',
      content: '',
      metadata: {},
      timestamp: Date.now(),
      ...overrides,
    }
  }

  /** A persisted goal_phase row exactly as the persister writes it: role
   *  goal_phase, content = the payload JSON, metadata = the same payload. */
  function persistedPhase(payload: Record<string, unknown>, dbId = 1): ChatMessageUI {
    const raw = JSON.stringify(payload)
    return chatMessageToUI(makeMsg({ id: dbId, role: 'goal_phase', content: raw, metadata: raw }))
  }

  it('a persisted marker row gets the live handler\u2019s deterministic id and an empty content', () => {
    // goal-phase-{created_at}-{phase}-{turn}[-{attempt}] on BOTH paths, so a
    // marker landing during the history RPC dedupes against its reloaded twin
    // and the timeline keeps its ids across rebuilds.
    const row = persistedPhase({
      kind: 'goal_phase', phase: 'verification_started', turn: 1, created_at: 1724073600000,
      condition: 'ship it', attempt: 2, mode: 'executable', pass_mode: 're_derivation', resumed: true,
    })
    expect(row.id).toBe('goal-phase-1724073600000-verification_started-1-2')
    expect(row.type).toBe('goal_phase')
    // Raw payload JSON must never surface as content.
    expect(row.content).toBe('')
  })

  it('a marker without the stamp falls back to the legacy run segment (still matching the live id)', () => {
    const row = persistedPhase({ kind: 'goal_phase', phase: 'derivation_started', turn: 0 })
    expect(row.id).toBe('goal-phase-legacy-derivation_started-0')
  })

  it('builds a goal_phase DisplayItem carrying the phase fields the label derives from', () => {
    const row = persistedPhase({
      kind: 'goal_phase', phase: 'turn_started', turn: 3, created_at: 1724073600000, remediation: true,
    })
    const items = groupMessages([row]).items
    expect(items).toHaveLength(1)
    const it = items[0]!
    expect(it.kind).toBe('goal_phase')
    if (it.kind !== 'goal_phase') return
    expect(it.phase).toBe('turn_started')
    expect(it.turn).toBe(3)
    expect(it.remediation).toBe(true)
    expect(it.attempt).toBeUndefined()
    expect(it.message.id).toBe('goal-phase-1724073600000-turn_started-3')
  })

  it('narrowing: only true booleans / strings / numbers reach the item; a row without phase/turn is skipped', () => {
    const malformed = persistedPhase({ kind: 'goal_phase', turn: 1 })
    expect(groupMessages([malformed]).items).toHaveLength(0)

    const loose = persistedPhase({ kind: 'goal_phase', phase: 'verification_started', turn: '1', created_at: 1, attempt: 1 })
    expect(groupMessages([loose]).items).toHaveLength(0)

    const typed = persistedPhase({ kind: 'goal_phase', phase: 'verification_started', turn: 1, attempt: 1, remediation: 'yes', resumed: true })
    const item = groupMessages([typed]).items[0]!
    expect(item.kind).toBe('goal_phase')
    if (item.kind !== 'goal_phase') return
    expect(item.remediation).toBeUndefined()
    expect(item.resumed).toBe(true)
  })

  it('a met verdict row narrows to verdict "met" (legacy rows without it stay not_met)', () => {
    const met = chatMessageToUI(makeMsg({
      id: 7, role: 'goal_verdict', content: 'confirmed',
      metadata: JSON.stringify({ kind: 'goal_verdict', verdict: 'met', attempt: 1, turn: 2, created_at: 1724073600000, reason: 'green', text: 'confirmed' }),
    }))
    const metItem = groupMessages([met]).items[0]!
    expect(metItem.kind).toBe('goal_verdict')
    if (metItem.kind !== 'goal_verdict') return
    expect(metItem.verdict).toBe('met')
    expect(metItem.attempt).toBe(1)
    expect(metItem.reason).toBe('green')

    const legacy = chatMessageToUI(makeMsg({
      id: 8, role: 'goal_verdict', content: 'rejected',
      metadata: JSON.stringify({ kind: 'goal_verdict', attempt: 1, turn: 1, reason: 'red', text: 'rejected' }),
    }))
    const legacyItem = groupMessages([legacy]).items[0]!
    if (legacyItem.kind !== 'goal_verdict') throw new Error('expected a verdict item')
    expect(legacyItem.verdict).toBe('not_met')
  })

  it('the verifier block: scoped steps nest under the goal_verification block, the met verdict stays at root', () => {
    // The verification pass is framed by a synthetic subagent_launch /
    // subagent_complete pair for the unit `goal_verification`; its conductor
    // events carry plan_step_id = goal_verification, so they nest INSIDE the
    // block. The verdict is emitted after the block closes on the root
    // emitter — it must land at root level (where splitTurnWork pins it),
    // never inside the verifier's children.
    const launch = makeUI({
      id: 'subagent-goal_verification-launch', type: 'subagent_launch',
      content: 'Goal verification — independent verifier',
      metadata: { step_id: 'goal_verification', description: 'Goal verification — independent verifier' },
    })
    const scopedThought = makeUI({
      id: 'th-1', type: 'thought', content: 'checking the build',
      metadata: { step_num: 1, plan_step_id: 'goal_verification' },
    })
    const scopedTool = makeUI({
      id: 'tool-1', type: 'tool_call', content: 'go test ./...',
      metadata: { tool: 'bash_exec', args: 'go test ./...', plan_step_id: 'goal_verification' },
    })
    const complete = makeUI({
      id: 'subagent-goal_verification-complete', type: 'subagent_complete',
      metadata: { step_id: 'goal_verification', success: true, duration: 1200 },
    })
    const verdict = chatMessageToUI(makeMsg({
      id: 9, role: 'goal_verdict', content: 'confirmed',
      metadata: JSON.stringify({ kind: 'goal_verdict', verdict: 'met', attempt: 1, turn: 1, created_at: 1724073600000, reason: 'green', text: 'confirmed' }),
    }))
    const items = groupMessages([launch, scopedThought, scopedTool, complete, verdict]).items

    expect(items.map(i => i.kind)).toEqual(['subagent', 'goal_verdict'])
    const block = items[0]!
    if (block.kind !== 'subagent') throw new Error('expected the verifier block')
    expect(block.stepId).toBe('goal_verification')
    expect(block.title).toBe('Goal verification — independent verifier')
    expect(block.status).toBe('completed')
    expect(block.duration).toBe(1200)
    // The pass's steps render inside the block.
    expect(block.children.map(c => c.kind)).toEqual(['thought', 'tool'])
    // The verdict is a sibling at root, not a child of the block.
    expect(block.children.some(c => c.kind === 'goal_verdict')).toBe(false)
    expect(items[1]!.kind).toBe('goal_verdict')
  })
})


// ---------------------------------------------------------------------------
// groupMessages — tool_result error_kind (ADR-137)
// ---------------------------------------------------------------------------

describe('groupMessages — tool_result error_kind (ADR-137)', () => {
  function makeUI(overrides: Partial<ChatMessageUI>): ChatMessageUI {
    return { id: 'msg-1', sessionId: 'sess-1', type: 'user', content: '', timestamp: Date.now(), ...overrides }
  }
  const toolCall = (meta: Record<string, unknown> = {}) =>
    makeUI({ id: 'tool-1', type: 'tool_call', content: '', metadata: { step: 1, tool: 'read_file', args: '{"path":"x"}', ...meta } })
  const toolResult = (meta: Record<string, unknown> = {}) =>
    makeUI({ id: 'tool-result-tool-1', type: 'tool_result', content: '', metadata: { step: 1, completed: true, result: 'input for "read_file" is invalid: missing path', ...meta } })
  const toolItems = (msgs: ChatMessageUI[]) => groupMessages(msgs).items.filter((it) => it.kind === 'tool') as Array<Extract<DisplayItem, { kind: 'tool' }>>

  it('stamps errorKind=invalid_call on the paired card from a live tool_result event', () => {
    const [item] = toolItems([
      toolCall(),
      toolResult({ error: true, error_kind: 'invalid_call' }),
    ])
    expect(item!.status).toBe('error')
    expect(item!.errorKind).toBe('invalid_call')
  })

  it('leaves errorKind undefined for an execution-class failure (the red X)', () => {
    const [item] = toolItems([
      toolCall(),
      toolResult({ error: true, error_kind: 'execution', result: 'open /missing: no such file or directory' }),
    ])
    expect(item!.status).toBe('error')
    expect(item!.errorKind).toBeUndefined()
  })

  it('leaves errorKind undefined for a legacy error result without the field', () => {
    const [item] = toolItems([
      toolCall(),
      toolResult({ error: true }),
    ])
    expect(item!.status).toBe('error')
    expect(item!.errorKind).toBeUndefined()
  })

  it('carries errorKind through the pending path when the result precedes its call', () => {
    const [item] = toolItems([
      toolResult({ error: true, error_kind: 'invalid_call' }),
      toolCall(),
    ])
    expect(item!.status).toBe('error')
    expect(item!.errorKind).toBe('invalid_call')
  })

  it('reads errorKind from a persisted history row (tool_call row carrying the merged result metadata)', () => {
    // The live handler merges the result metadata into the tool_call message;
    // a reload groups that single row, so it must render the same glyph.
    const [item] = toolItems([
      toolCall({ completed: true, error: true, error_kind: 'invalid_call', result: 'input for "read_file" is invalid: missing path' }),
    ])
    expect(item!.status).toBe('error')
    expect(item!.errorKind).toBe('invalid_call')
  })

  it('never stamps errorKind on a success even if a stale error_kind is present', () => {
    const [item] = toolItems([
      toolCall({ completed: true, error_kind: 'invalid_call', result: 'file content' }),
    ])
    expect(item!.status).toBe('success')
    expect(item!.errorKind).toBeUndefined()
  })
})
