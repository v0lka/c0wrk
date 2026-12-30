// Boundary-hardening tests for the session-event guards in types/events.ts
// (mass-bugfix cluster C9): every declared-string/number field a consumer
// trims, splits, endsWith-es or renders as a React child must be type-checked
// by its guard; optional fields stay optional; Go nil-slice nulls stay valid
// where the producer legitimately emits them.

import { describe, expect, it } from 'vitest'
import {
  isAskUserData,
  isMCPInputData,
  isErrorData,
  isGoalStatusData,
  isGoalVerdictData,
  isGoalPhaseData,
  isInvalidCallError,
  isPlanData,
  isPlanStepStartData,
  isReflectionData,
  isRoutingData,
  isServiceData,
  isSessionTokensData,
  isStepTodoUpdateData,
  isSubAgentLaunchData,
  isThoughtData,
  isToolCallData,
  isToolJudgeResponseData,
  isToolResultData,
  isVectorIndexPayload,
  isWorkUnitSettledData,
  normalizeToolResultImages,
  toolResultErrorKind,
  toolResultImages,
  type ToolResultData,
} from './events'

describe('isToolCallData (#167 tool, #168 args, #180 source)', () => {
  const base = { step: 1, tool: 'read_file', args: '{"path":"a"}' }

  it('accepts a canonical payload (source absent)', () => {
    expect(isToolCallData(base)).toBe(true)
  })

  it('rejects a truthy non-string tool (ToolCard calls toolName.endsWith)', () => {
    expect(isToolCallData({ ...base, tool: 42 })).toBe(false)
    expect(isToolCallData({ ...base, tool: { name: 'x' } })).toBe(false)
  })

  it('rejects a truthy non-string args (GenericBody calls .includes/.slice)', () => {
    expect(isToolCallData({ ...base, args: { path: 'a' } })).toBe(false)
  })

  it('rejects a present non-string source (mcpBadge calls .startsWith/.slice)', () => {
    expect(isToolCallData({ ...base, source: ['mcp:x'] })).toBe(false)
  })

  it('rejects a non-number step and a malformed parsed_args', () => {
    expect(isToolCallData({ ...base, step: '1' })).toBe(false)
    expect(isToolCallData({ ...base, parsed_args: 'not-json' })).toBe(false)
    expect(isToolCallData({ ...base, parsed_args: null })).toBe(true)
  })
})

describe('isToolResultData (#126 result / result_preview)', () => {
  const base = { step: 1, result_len: 3, result: 'abc' }

  it('accepts a canonical payload and an absent result_preview', () => {
    expect(isToolResultData(base)).toBe(true)
  })

  it('rejects a present non-string result (bodies call .match/.split)', () => {
    expect(isToolResultData({ ...base, result: { body: 'x' } })).toBe(false)
    expect(isToolResultData({ ...base, result: 7 })).toBe(false)
  })

  it('rejects a present non-string result_preview', () => {
    expect(isToolResultData({ ...base, result_preview: [] })).toBe(false)
  })

  it('accepts a well-formed result_preview and error flag', () => {
    expect(isToolResultData({ ...base, result_preview: 'ab', error: true })).toBe(true)
  })

  // ADR-137: error_kind is a tolerated discriminant. The guard is a PURE
  // predicate — it accepts an unknown value (a stray class, a typo from an
  // older backend, a non-string must not discard an otherwise valid result)
  // and never mutates the payload; toolResultErrorKind is the one sanctioned
  // read and drops anything but the two documented values on an error result.
  it('accepts an absent error_kind', () => {
    expect(isToolResultData({ ...base, error: true })).toBe(true)
  })
  it('accepts error_kind invalid_call and execution', () => {
    expect(isToolResultData({ ...base, error: true, error_kind: 'invalid_call' })).toBe(true)
    expect(isToolResultData({ ...base, error: true, error_kind: 'execution' })).toBe(true)
  })
  it('tolerates an unknown error_kind value without throwing or mutating the payload', () => {
    for (const bad of ['bogus', 'INVALID_CALL', '', 42, null, { k: 'v' }, ['invalid_call']]) {
      const payload: Record<string, unknown> = { ...base, error: true, error_kind: bad }
      const snapshot = JSON.stringify(payload)
      expect(() => isToolResultData(payload)).not.toThrow()
      expect(isToolResultData(payload)).toBe(true)
      expect(JSON.stringify(payload)).toBe(snapshot)
    }
  })
  it('toolResultErrorKind returns only a documented value on an error result', () => {
    expect(toolResultErrorKind({ ...base, error: true, error_kind: 'invalid_call' })).toBe('invalid_call')
    expect(toolResultErrorKind({ ...base, error: true, error_kind: 'execution' })).toBe('execution')
    for (const bad of ['bogus', '', 42, null, undefined, { k: 'v' }]) {
      expect(toolResultErrorKind({ ...base, error: true, error_kind: bad } as unknown as ToolResultData)).toBeUndefined()
    }
    // The key rides only with `error: true` — a kind on a success is ignored.
    expect(toolResultErrorKind({ ...base, error: false, error_kind: 'invalid_call' })).toBeUndefined()
    expect(toolResultErrorKind({ ...base, error_kind: 'invalid_call' })).toBeUndefined()
  })
})

describe('isInvalidCallError (the shared ADR-137 gate)', () => {
  // One predicate behind the exclamation glyph, the Request spoiler and the
  // chat-search corpus's 'args' push (ToolCard + lib/chatSearch) — these
  // assertions pin the exact condition the three consumers must share.
  it('is true exactly for an error-status item carrying the invalid_call kind', () => {
    expect(isInvalidCallError('error', 'invalid_call')).toBe(true)
  })
  it('is false for the execution class, non-error statuses and a missing kind', () => {
    expect(isInvalidCallError('error', 'execution')).toBe(false)
    expect(isInvalidCallError('error', undefined)).toBe(false)
    expect(isInvalidCallError('success', 'invalid_call')).toBe(false)
    expect(isInvalidCallError('running', 'invalid_call')).toBe(false)
    expect(isInvalidCallError('awaiting_confirmation', 'invalid_call')).toBe(false)
  })
})

describe('toolResultImages / normalizeToolResultImages (per-image thumbnails)', () => {
  const base = { step: 1, result_len: 3, result: 'abc' }
  const thumb = 'data:image/jpeg;base64,AAEC'
  const good = { media_type: 'image/png', width: 128, height: 64, thumbnail: thumb }

  // Old sessions: the field simply does not exist — the sanitizer degrades to
  // undefined and nothing downstream changes.
  it('returns undefined for an absent / non-array images field', () => {
    expect(normalizeToolResultImages(undefined)).toBeUndefined()
    expect(normalizeToolResultImages(null)).toBeUndefined()
    expect(normalizeToolResultImages('x')).toBeUndefined()
    expect(normalizeToolResultImages({ media_type: 'image/png' })).toBeUndefined()
  })

  it('keeps well-formed entries with optional dimensions present or absent', () => {
    expect(normalizeToolResultImages([good])).toEqual([good])
    expect(normalizeToolResultImages([{ media_type: 'image/jpeg', thumbnail: thumb }]))
      .toEqual([{ media_type: 'image/jpeg', thumbnail: thumb }])
  })

  it('drops malformed entries and degrades an all-malformed array to undefined', () => {
    expect(normalizeToolResultImages([null, 42, 'x', { media_type: 'image/png' }, { thumbnail: thumb }, { media_type: 7, thumbnail: thumb }])).toBeUndefined()
    expect(normalizeToolResultImages([good, null, { media_type: 'image/png', thumbnail: '' }])).toEqual([good])
  })

  it('keeps only finite numeric dimensions (a non-number becomes absent, not garbage)', () => {
    expect(normalizeToolResultImages([{ media_type: 'image/png', width: '128', height: null, thumbnail: thumb }]))
      .toEqual([{ media_type: 'image/png', thumbnail: thumb }])
    expect(normalizeToolResultImages([{ media_type: 'image/png', width: Number.POSITIVE_INFINITY, thumbnail: thumb }]))
      .toEqual([{ media_type: 'image/png', thumbnail: thumb }])
  })

  it('returns undefined for an empty array (the wire omits the key, but tolerate [])', () => {
    expect(normalizeToolResultImages([])).toBeUndefined()
  })

  it('never mutates the input array', () => {
    const raw = [good, { media_type: 'image/png' }] as unknown as unknown[]
    const snapshot = JSON.stringify(raw)
    normalizeToolResultImages(raw)
    expect(JSON.stringify(raw)).toBe(snapshot)
  })

  it('toolResultImages reads the typed payload through the same sanitizer', () => {
    expect(toolResultImages({ ...base, images: [good] })).toEqual([good])
    expect(toolResultImages(base)).toBeUndefined()
    expect(toolResultImages({ ...base, images: 'bogus' } as unknown as ToolResultData)).toBeUndefined()
  })
})

describe('isThoughtData (#123 content, #183 reasoning)', () => {
  it('accepts a canonical payload', () => {
    expect(isThoughtData({ step_num: 1, content: 'thinking' })).toBe(true)
    expect(isThoughtData({ step_num: 1, content: 'c', reasoning: 'r' })).toBe(true)
  })

  it('rejects a present non-string content (normalizeThoughtContent calls .trim())', () => {
    expect(isThoughtData({ step_num: 1, content: null })).toBe(false)
    expect(isThoughtData({ step_num: 1, content: { body: 'x' } })).toBe(false)
  })

  it('rejects a present non-string reasoning (ThoughtBlock calls reasoning.trim())', () => {
    expect(isThoughtData({ step_num: 1, content: 'c', reasoning: 5 })).toBe(false)
  })

  it('rejects a non-number step_num', () => {
    expect(isThoughtData({ step_num: '1', content: 'c' })).toBe(false)
  })
})

describe('isAskUserData (#32 questions element validation)', () => {
  const question = {
    id: 'q1',
    question: 'Which approach?',
    options: [{ label: 'REST', value: 'rest' }],
  }

  it('accepts a canonical payload', () => {
    expect(isAskUserData({ request_id: 'r1', questions: [question] })).toBe(true)
  })

  it('rejects a null questions array (a Go nil slice is null, but ask_user always has >=1 question)', () => {
    expect(isAskUserData({ request_id: 'r1', questions: null })).toBe(false)
  })

  it('rejects a question with a non-array options field', () => {
    expect(isAskUserData({ request_id: 'r1', questions: [{ ...question, options: null }] })).toBe(false)
  })

  it('rejects a malformed option element (the form renders label/value as keys)', () => {
    expect(isAskUserData({ request_id: 'r1', questions: [{ ...question, options: [{ label: 'A' }] }] })).toBe(false)
    expect(isAskUserData({ request_id: 'r1', questions: [{ ...question, options: [null] }] })).toBe(false)
  })

  it('rejects a non-string request_id', () => {
    expect(isAskUserData({ request_id: 1, questions: [question] })).toBe(false)
  })
})

describe('isMCPInputData (mcp_input event guard)', () => {
  const payload = {
    request_id: 'mi-1',
    server: 'weather',
    message: 'Which city should the forecast cover?',
    schema: '{"type":"object","properties":{"city":{"type":"string"}}}',
  }

  it('accepts a canonical payload', () => {
    expect(isMCPInputData(payload)).toBe(true)
  })

  it('rejects a missing or non-string request_id', () => {
    expect(isMCPInputData({ ...payload, request_id: undefined })).toBe(false)
    expect(isMCPInputData({ ...payload, request_id: 7 })).toBe(false)
  })

  it('rejects a missing or non-string server (the header attributes the question)', () => {
    expect(isMCPInputData({ ...payload, server: undefined })).toBe(false)
    expect(isMCPInputData({ ...payload, server: null })).toBe(false)
  })

  it('rejects a non-string message or schema (both render as plain text)', () => {
    expect(isMCPInputData({ ...payload, message: 42 })).toBe(false)
    expect(isMCPInputData({ ...payload, schema: { type: 'object' } })).toBe(false)
  })

  it('rejects a non-object payload', () => {
    expect(isMCPInputData(null)).toBe(false)
    expect(isMCPInputData('mcp_input')).toBe(false)
  })
})

describe('isPlanData (#32 steps element validation)', () => {
  const step = { id: 'step_1', description: 'Do it', status: 'pending' }

  it('accepts a canonical payload and null/absent steps (Go nil slice)', () => {
    expect(isPlanData({ step_count: 1, steps: [step] })).toBe(true)
    expect(isPlanData({ step_count: 0, steps: null })).toBe(true)
    expect(isPlanData({ step_count: 0 })).toBe(true)
  })

  it('rejects a truthy non-array steps (the handler maps over it)', () => {
    expect(isPlanData({ step_count: 1, steps: {} })).toBe(false)
    expect(isPlanData({ step_count: 1, steps: 'x' })).toBe(false)
  })

  it('rejects a malformed step element and accepts a null depends_on', () => {
    expect(isPlanData({ step_count: 1, steps: [null] })).toBe(false)
    expect(isPlanData({ step_count: 1, steps: [{ description: 5, status: 'pending' }] })).toBe(false)
    expect(isPlanData({ step_count: 1, steps: [{ ...step, depends_on: null }] })).toBe(true)
    expect(isPlanData({ step_count: 1, steps: [{ ...step, depends_on: ['a', 2] }] })).toBe(false)
  })
})

describe('isPlanStepStartData (#127 description / summary)', () => {
  it('accepts a canonical payload with absent summary', () => {
    expect(isPlanStepStartData({ step_id: 's1', description: 'd' })).toBe(true)
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', summary: 's' })).toBe(true)
  })

  it('rejects a present non-string summary (handlePlanStepStart calls .trim())', () => {
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', summary: 5 })).toBe(false)
  })

  it('rejects a non-string description and step_id', () => {
    expect(isPlanStepStartData({ step_id: 's1', description: null })).toBe(false)
    expect(isPlanStepStartData({ step_id: 1, description: 'd' })).toBe(false)
  })

  it('accepts the optional model badge key (string, present or absent)', () => {
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', model: 'local-llm/qwen3:8b' })).toBe(true)
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', model: '' })).toBe(true)
    expect(isPlanStepStartData({ step_id: 's1', description: 'd' })).toBe(true)
  })

  it('rejects a present non-string model (badge render reads it as a string)', () => {
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', model: 42 })).toBe(false)
    expect(isPlanStepStartData({ step_id: 's1', description: 'd', model: null })).toBe(false)
  })
})

describe('isSubAgentLaunchData (#169 description, ADR-122 model badge)', () => {
  it('accepts a canonical payload', () => {
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'Run tests' })).toBe(true)
  })

  it('accepts the optional model badge key (string, present or absent)', () => {
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'd', model: 'local-llm/qwen3:8b' })).toBe(true)
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'd', model: '' })).toBe(true)
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'd' })).toBe(true)
  })

  it('rejects a present non-string model (badge render reads it as a string)', () => {
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'd', model: 42 })).toBe(false)
    expect(isSubAgentLaunchData({ step_id: 's1', description: 'd', model: null })).toBe(false)
  })

  it('rejects a truthy non-string description (rendered via TooltipMarkdown + its fallback)', () => {
    expect(isSubAgentLaunchData({ step_id: 's1', description: { text: 'x' } })).toBe(false)
    expect(isSubAgentLaunchData({ step_id: 's1' })).toBe(false)
  })
})

describe('isReflectionData (#122 insights, #184 rendered string fields)', () => {
  const base = { summary: 's', attempt: 1 }

  it('accepts a canonical payload with string insights', () => {
    expect(isReflectionData({ ...base, insights: ['a', 'b'] })).toBe(true)
  })

  it('accepts null/absent insights (Go nil slice → JSON null)', () => {
    expect(isReflectionData(base)).toBe(true)
    expect(isReflectionData({ ...base, insights: null })).toBe(true)
  })

  it('rejects a truthy non-array insights (ReflectionBlock calls hypotheses.map)', () => {
    expect(isReflectionData({ ...base, insights: 'abc' })).toBe(false)
    expect(isReflectionData({ ...base, insights: {} })).toBe(false)
    expect(isReflectionData({ ...base, insights: ['a', 2] })).toBe(false)
  })

  it('rejects a present non-string rendered field (React child slots)', () => {
    expect(isReflectionData({ ...base, suggested_action: { act: 1 } })).toBe(false)
    expect(isReflectionData({ ...base, root_cause: 3 })).toBe(false)
  })

  it('rejects a non-string summary / non-number attempt', () => {
    expect(isReflectionData({ summary: {}, attempt: 1 })).toBe(false)
    expect(isReflectionData({ summary: 's', attempt: '1' })).toBe(false)
  })
})

describe('isToolJudgeResponseData (#128 reasoning / error)', () => {
  it('accepts confirm_id only and optional strings', () => {
    expect(isToolJudgeResponseData({ confirm_id: 'c1' })).toBe(true)
    expect(isToolJudgeResponseData({ confirm_id: 'c1', reasoning: 'r', error: 'e' })).toBe(true)
  })

  it('rejects a truthy non-string reasoning / error (rendered as React children)', () => {
    expect(isToolJudgeResponseData({ confirm_id: 'c1', reasoning: { text: 'x' } })).toBe(false)
    expect(isToolJudgeResponseData({ confirm_id: 'c1', error: ['boom'] })).toBe(false)
  })

  it('rejects a non-string confirm_id', () => {
    expect(isToolJudgeResponseData({ confirm_id: 1 })).toBe(false)
  })
})

describe('isServiceData / isErrorData / isRoutingData (#141/#142/#143)', () => {
  it('isServiceData rejects a present non-string content (activity label + status row)', () => {
    expect(isServiceData({ content: 'ok' })).toBe(true)
    expect(isServiceData({ content: '' })).toBe(true)
    expect(isServiceData({ content: { text: 'x' } })).toBe(false)
    expect(isServiceData({ content: ['x'] })).toBe(false)
  })

  it('isErrorData rejects a present non-string error (rendered message content)', () => {
    expect(isErrorData({ error: 'boom', session_id: 's1' })).toBe(true)
    expect(isErrorData({ error: { message: 'boom' } })).toBe(false)
  })

  it('isErrorData rejects a present non-string session_id (wire contract: always set)', () => {
    expect(isErrorData({ error: 'boom', session_id: 42 })).toBe(false)
  })

  it('isRoutingData rejects a present non-string domain / complexity', () => {
    expect(isRoutingData({ domain: 'code', complexity: 'medium' })).toBe(true)
    expect(isRoutingData({ domain: { d: 1 }, complexity: 'medium' })).toBe(false)
    expect(isRoutingData({ domain: 'code', complexity: 3 })).toBe(false)
  })
})

describe('isSessionTokensData (#158 model / family)', () => {
  const base = { session_input_tokens: 1, session_output_tokens: 2, model: 'm', family: 'f' }

  it('accepts a canonical payload', () => {
    expect(isSessionTokensData(base)).toBe(true)
  })

  it('rejects a present non-string model / family (status bar React children)', () => {
    expect(isSessionTokensData({ ...base, model: 42 })).toBe(false)
    expect(isSessionTokensData({ ...base, family: null })).toBe(false)
  })
})

describe('isStepTodoUpdateData (#32 items element validation)', () => {
  it('accepts a canonical payload', () => {
    expect(isStepTodoUpdateData({ step_id: 's1', items: [{ text: 'a', checked: false }] })).toBe(true)
  })

  it('rejects a truthy non-array items', () => {
    expect(isStepTodoUpdateData({ step_id: 's1', items: 'abc' })).toBe(false)
    expect(isStepTodoUpdateData({ step_id: 's1', items: { length: 3 } })).toBe(false)
  })

  it('rejects a null / primitive item element', () => {
    expect(isStepTodoUpdateData({ step_id: 's1', items: [null] })).toBe(false)
    expect(isStepTodoUpdateData({ step_id: 's1', items: [{ text: 'a' }] })).toBe(false)
    expect(isStepTodoUpdateData({ step_id: 's1', items: [{ text: 1, checked: true }] })).toBe(false)
  })
})

describe('isGoalStatusData (#185 verdict / reason / evidence)', () => {
  const base = { status: 'active', turn: 1, condition: 'c', max_turns: 5 }

  it('accepts the required scalars alone and with well-formed optionals', () => {
    expect(isGoalStatusData(base)).toBe(true)
    expect(isGoalStatusData({
      ...base,
      verdict: 'not_met',
      reason: 'tests failed',
      verification: 'rejected',
      verification_reason: 'r',
      verification_mode: 'executable',
      evidence: [{ type: 'file', ref: 'a.go', summary: 's' }],
      verification_evidence: [{ type: 'command', ref: 'go test', summary: 's' }],
      created_at: 1234,
    })).toBe(true)
  })

  it('accepts the rejection journal and the adjudication counter', () => {
    expect(isGoalStatusData({
      ...base,
      attempt: 2,
      rejections: [
        { attempt: 1, reason: 'build red', at: 1724073600000, evidence: [{ type: 'file', ref: 'a.go', summary: 's' }] },
        { attempt: 2, reason: 'tests red', at: 1724073660000 },
      ],
    })).toBe(true)
  })

  it('accepts a null rejections array (Go nil slice) and a 0 attempt counter', () => {
    expect(isGoalStatusData({ ...base, rejections: null })).toBe(true)
    expect(isGoalStatusData({ ...base, attempt: 0 })).toBe(true)
  })

  it('rejects a present non-number attempt', () => {
    expect(isGoalStatusData({ ...base, attempt: 'two' })).toBe(false)
  })

  it('rejects a truthy non-array rejections journal and malformed entries', () => {
    expect(isGoalStatusData({ ...base, rejections: 'many' })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 1, reason: 'r' }] })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 'one', reason: 'r', at: 1 }] })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 1, reason: 2, at: 1 }] })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 1, reason: 'r', at: 'now' }] })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 1, reason: 'r', at: 1, evidence: 'x' }] })).toBe(false)
    expect(isGoalStatusData({ ...base, rejections: [{ attempt: 1, reason: 'r', at: 1, evidence: [null] }] })).toBe(false)
  })

  it('accepts null evidence arrays (Go nil slice)', () => {
    expect(isGoalStatusData({ ...base, evidence: null })).toBe(true)
  })

  it('rejects a present non-string reason / verdict (goalTransition trims reason)', () => {
    expect(isGoalStatusData({ ...base, reason: { text: 'x' } })).toBe(false)
    expect(isGoalStatusData({ ...base, verdict: 1 })).toBe(false)
  })

  it('rejects a truthy non-array evidence and a malformed evidence element', () => {
    expect(isGoalStatusData({ ...base, evidence: 'everything' })).toBe(false)
    expect(isGoalStatusData({ ...base, evidence: [{ type: 'file', ref: 'a' }] })).toBe(false)
    expect(isGoalStatusData({ ...base, evidence: [null] })).toBe(false)
  })
})

describe('isVectorIndexPayload (#159 provider_fallback_reason)', () => {
  const base = { state: 'idle', progress: 0, files_indexed: 0, total_files: 0 }

  it('accepts a canonical payload with and without the optional reason', () => {
    expect(isVectorIndexPayload(base)).toBe(true)
    expect(isVectorIndexPayload({ ...base, provider_fallback_reason: 'no onnx' })).toBe(true)
  })

  it('rejects a present non-string provider_fallback_reason (VectorIndexDiagnostics calls .trim())', () => {
    expect(isVectorIndexPayload({ ...base, provider_fallback_reason: { why: 'x' } })).toBe(false)
  })

  it('accepts the ADR-104 stage 2 states "preparing" and "migration-rebuild" (literals pinned to core/vectorindex/indexer.go IndexStatePreparing/IndexStateMigrating)', () => {
    // Dropping either from VALID_VECTOR_STATES would silently discard the
    // payload at every ingestion point and strand a stale pre-attach state;
    // the search auto-gate would never see the transition out of it.
    expect(isVectorIndexPayload({ ...base, state: 'preparing' })).toBe(true)
    expect(isVectorIndexPayload({ ...base, state: 'migration-rebuild' })).toBe(true)
  })
})

describe('isVectorIndexPayload (ov_device)', () => {
  const base = { state: 'idle', progress: 0, files_indexed: 0, total_files: 0 }

  it('accepts a payload with the optional verdict ("gpu"/"cpu") and without it', () => {
    expect(isVectorIndexPayload({ ...base, ov_device: 'gpu' })).toBe(true)
    expect(isVectorIndexPayload({ ...base, ov_device: 'cpu' })).toBe(true)
    expect(isVectorIndexPayload(base)).toBe(true)
  })

  it('rejects a present non-string ov_device (VectorIndexDiagnostics matches it against literals)', () => {
    expect(isVectorIndexPayload({ ...base, ov_device: 1 })).toBe(false)
    expect(isVectorIndexPayload({ ...base, ov_device: null })).toBe(false)
  })
})

describe('isVectorIndexPayload (last_error / error_kind)', () => {
  const base = { state: 'idle', progress: 0, files_indexed: 0, total_files: 0 }

  it('accepts a canonical payload with and without the cause pair', () => {
    expect(isVectorIndexPayload(base)).toBe(true)
    expect(isVectorIndexPayload({ ...base, state: 'unavailable' })).toBe(true)
    expect(
      isVectorIndexPayload({
        ...base,
        state: 'unavailable',
        last_error: 'corpus store is corrupt',
        error_kind: 'repairable',
      }),
    ).toBe(true)
  })

  it('rejects a present non-string last_error (the status pill calls .trim())', () => {
    expect(isVectorIndexPayload({ ...base, last_error: { why: 'x' } })).toBe(false)
    expect(isVectorIndexPayload({ ...base, last_error: null })).toBe(false)
    expect(isVectorIndexPayload({ ...base, last_error: 42 })).toBe(false)
  })

  it('rejects a present non-string error_kind (surfaces compare it against literals)', () => {
    expect(isVectorIndexPayload({ ...base, error_kind: ['fatal'] })).toBe(false)
    expect(isVectorIndexPayload({ ...base, error_kind: null })).toBe(false)
  })
})

describe('isVectorIndexPayload (stalled / stalled_stage / stalled_seconds)', () => {
  const base = { state: 'indexing', progress: 0.5, files_indexed: 3, total_files: 10 }

  it('accepts the stall-overlay trio and a payload without it', () => {
    expect(isVectorIndexPayload(base)).toBe(true)
    expect(
      isVectorIndexPayload({
        ...base,
        stalled: true,
        stalled_stage: 'embedding',
        stalled_seconds: 320,
      }),
    ).toBe(true)
  })

  it('rejects wrong-typed stall overlay fields (IndexingStatus renders the overlay off them)', () => {
    // `stalled` gates the StalledOverlay render — a truthy non-boolean must
    // not slip through and flip the pill into the overlay state.
    expect(isVectorIndexPayload({ ...base, stalled: 'yes' })).toBe(false)
    expect(isVectorIndexPayload({ ...base, stalled: 1 })).toBe(false)
    // `stalled_stage` reaches .trim() in the overlay's tooltip.
    expect(isVectorIndexPayload({ ...base, stalled_stage: 7 })).toBe(false)
    expect(isVectorIndexPayload({ ...base, stalled_stage: null })).toBe(false)
    // `stalled_seconds` feeds the silence-duration formatter.
    expect(isVectorIndexPayload({ ...base, stalled_seconds: '320' })).toBe(false)
    expect(isVectorIndexPayload({ ...base, stalled_seconds: null })).toBe(false)
  })
})

describe('isWorkUnitSettledData (CS #49 optional reason)', () => {
  const base = { step_id: 's1', status: 'interrupted' }

  it('accepts a canonical payload with and without the optional reason', () => {
    expect(isWorkUnitSettledData(base)).toBe(true)
    expect(isWorkUnitSettledData({ ...base, reason: 'workspace switch in progress' })).toBe(true)
  })

  it('rejects a present non-string reason', () => {
    expect(isWorkUnitSettledData({ ...base, reason: 42 })).toBe(false)
    expect(isWorkUnitSettledData({ ...base, reason: { why: 'x' } })).toBe(false)
  })

  it('still rejects missing/non-string required fields', () => {
    expect(isWorkUnitSettledData({ step_id: 's1' })).toBe(false)
    expect(isWorkUnitSettledData({ status: 'interrupted' })).toBe(false)
    expect(isWorkUnitSettledData({ step_id: 1, status: 'interrupted' })).toBe(false)
  })
})

describe('isGoalVerdictData (ADR-139 persistent verdict message)', () => {
  const base = {
    kind: 'goal_verdict',
    verdict: 'not_met',
    attempt: 2,
    turn: 2,
    condition: 'ship it',
    reason: 'the build is red',
    text: 'The independent verifier rejected attempt 2: the build is red.',
  }

  it('accepts a canonical payload, with and without the goal-run stamp', () => {
    expect(isGoalVerdictData(base)).toBe(true)
    expect(isGoalVerdictData({ ...base, created_at: 1724073600000 })).toBe(true)
  })

  it('accepts a null evidence array (Go nil slice) and a blocked verdict', () => {
    expect(isGoalVerdictData({ ...base, evidence: null })).toBe(true)
    expect(isGoalVerdictData({ ...base, verdict: 'blocked', evidence: [{ type: 'file', ref: 'a.go', summary: 's' }] })).toBe(true)
  })

  it('rejects a present non-number created_at stamp', () => {
    expect(isGoalVerdictData({ ...base, created_at: '1724073600000' })).toBe(false)
    expect(isGoalVerdictData({ ...base, created_at: true })).toBe(false)
  })

  it('still rejects missing/non-string required fields and malformed evidence', () => {
    expect(isGoalVerdictData({ ...base, text: 42 })).toBe(false)
    expect(isGoalVerdictData({ ...base, attempt: 'two' })).toBe(false)
    expect(isGoalVerdictData({ ...base, evidence: 'lots' })).toBe(false)
    expect(isGoalVerdictData({ ...base, evidence: [{ type: 'file', ref: 'a.go' }] })).toBe(false)
  })
})

describe('isGoalPhaseData (ADR-161 D6 goal-loop phase marker)', () => {
  const base = {
    kind: 'goal_phase',
    phase: 'verification_started',
    turn: 1,
    created_at: 1724073600000,
    condition: 'ship it',
    attempt: 1,
    mode: 'executable',
    pass_mode: 're_derivation',
    resumed: false,
  }

  it('accepts a canonical payload for every phase, with and without the phase-specific fields', () => {
    expect(isGoalPhaseData(base)).toBe(true)
    expect(isGoalPhaseData({ kind: 'goal_phase', phase: 'derivation_started', turn: 0, created_at: 1724073600000, condition: '' })).toBe(true)
    expect(isGoalPhaseData({ kind: 'goal_phase', phase: 'turn_started', turn: 2, remediation: true })).toBe(true)
    expect(isGoalPhaseData({ kind: 'goal_phase', phase: 'goal_paused', turn: 2 })).toBe(true)
    // kind is a backend-written identity key; absent is tolerated, a
    // different value is not.
    expect(isGoalPhaseData({ phase: 'goal_resumed', turn: 2 })).toBe(true)
    expect(isGoalPhaseData({ ...base, kind: 'service' })).toBe(false)
  })

  it('accepts an unknown phase name (forward compatibility — the marker renders a fallback label)', () => {
    expect(isGoalPhaseData({ ...base, phase: 'some_future_phase' })).toBe(true)
    expect(isGoalPhaseData({ ...base, phase: '' })).toBe(false)
    expect(isGoalPhaseData({ ...base, phase: 7 })).toBe(false)
  })

  it('rejects a missing/non-number turn and malformed optional fields', () => {
    expect(isGoalPhaseData({ kind: 'goal_phase', phase: 'goal_paused' })).toBe(false)
    expect(isGoalPhaseData({ ...base, turn: '1' })).toBe(false)
    expect(isGoalPhaseData({ ...base, created_at: '1724073600000' })).toBe(false)
    expect(isGoalPhaseData({ ...base, condition: 3 })).toBe(false)
    expect(isGoalPhaseData({ ...base, remediation: 'yes' })).toBe(false)
    expect(isGoalPhaseData({ ...base, attempt: 'one' })).toBe(false)
    expect(isGoalPhaseData({ ...base, mode: 1 })).toBe(false)
    expect(isGoalPhaseData({ ...base, pass_mode: null })).toBe(false)
    expect(isGoalPhaseData({ ...base, resumed: 'true' })).toBe(false)
    expect(isGoalPhaseData(null)).toBe(false)
    expect(isGoalPhaseData('goal_phase')).toBe(false)
  })
})
