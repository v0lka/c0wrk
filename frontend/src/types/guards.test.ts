import { describe, expect, it } from 'vitest'
import {
  isModelProfile,
  isModelProfileKind,
  isModelProfilesResponse,
  isScheduledRunInfo,
  isScheduledTaskInfo,
  isScheduledTaskSaveResult,
} from './guards'
import type { ModelProfilesResponse, ScheduledRunInfo, ScheduledTaskInfo } from './models'

// Canonical GetModelProfiles wire payload (mirrors backend/api_types.go):
// every field the backend serializes is present, lists are [] (never null),
// suggested_profile_id is null when no predefined profile matches.
const baseResponse: ModelProfilesResponse = {
  enabled: false,
  profiles: [
    {
      id: 'generic',
      name: 'Generic',
      kind: 'predefined',
      values: {
        essential_tools: {
          enabled: false,
          always_present: ['read_file'],
          compact_descriptions: false,
          wait_tools: true,
        },
        system_prompt: { lite: false, few_shot: false, reasoning_scaffold: false },
        sampling: {
          enabled: false,
          temperature: 0,
          top_p: 0,
          top_k: 0,
          repetition_penalty: 0,
          presence_penalty: 0,
          reasoning_effort: '',
        },
        loop_hardening: {
          enabled: false,
          repeat_nudge_threshold: 0,
          parse_error_abort_threshold: 0,
          fruitless_nudge_threshold: 0,
          fruitless_abort_threshold: 0,
          same_tool_repeat_nudge_threshold: 0,
        },
        context: {
          enabled: false,
          compaction: { keep_last: 0, block_size: 0, trigger_percent: 0 },
          tool_output_keep_last_n: 0,
          output_token_reserve: 0,
        },
      },
    },
    {
      id: 'my-profile',
      name: 'My profile',
      kind: 'custom',
      values: {
        essential_tools: {
          enabled: true,
          always_present: ['read_file', 'write_file'],
          compact_descriptions: true,
          wait_tools: false,
        },
        system_prompt: { lite: true, few_shot: false, reasoning_scaffold: true },
        sampling: {
          enabled: true,
          temperature: 0.6,
          top_p: 0.9,
          top_k: 20,
          repetition_penalty: 1.1,
          presence_penalty: 0,
          reasoning_effort: 'low',
        },
        loop_hardening: {
          enabled: true,
          repeat_nudge_threshold: 2,
          parse_error_abort_threshold: 3,
          fruitless_nudge_threshold: 2,
          fruitless_abort_threshold: 4,
          same_tool_repeat_nudge_threshold: 2,
        },
        context: {
          enabled: true,
          compaction: { keep_last: 4, block_size: 8, trigger_percent: 70 },
          tool_output_keep_last_n: 2,
          output_token_reserve: 2048,
        },
      },
    },
  ],
  active_id: 'my-profile',
  suggested_profile_id: null,
  builtin_tools: [
    { name: 'read_file', description: 'Read a file' },
    { name: 'write_file', description: 'Write a file' },
  ],
  tool_groups: [
    {
      id: 'plan',
      title: 'Planning',
      description: 'Plan + step lifecycle tools',
      tools: ['declare_plan', 'declare_step_complete'],
    },
  ],
  protected_tools: ['delegate'],
  warnings: ['stored active profile not found; using generic'],
}

/**
 * Fixture element access with a runtime guarantee
 * (noUncheckedIndexedAccess-friendly). Throws on a broken fixture instead of
 * silently mutating the wrong thing.
 */
function at<T>(arr: readonly T[], i: number): T {
  const v = arr[i]
  if (v === undefined) throw new Error(`fixture element ${i} missing`)
  return v
}

function mutated(fn: (r: ModelProfilesResponse) => void): unknown {
  const clone = structuredClone(baseResponse)
  fn(clone)
  return clone
}

describe('isModelProfilesResponse', () => {
  it('accepts a canonical payload', () => {
    expect(isModelProfilesResponse(mutated(() => {}))).toBe(true)
  })

  it('accepts a string suggested_profile_id', () => {
    const payload = mutated((r) => {
      r.suggested_profile_id = 'qwen3'
    })
    expect(isModelProfilesResponse(payload)).toBe(true)
  })

  it('accepts an empty catalog with empty picker universe', () => {
    const payload = mutated((r) => {
      r.profiles = []
      r.active_id = 'generic'
      r.builtin_tools = []
      r.tool_groups = []
      r.protected_tools = []
      r.warnings = []
    })
    expect(isModelProfilesResponse(payload)).toBe(true)
  })

  it('rejects non-object payloads', () => {
    for (const bad of [null, undefined, 42, 'profiles', true, [], [baseResponse]]) {
      expect(isModelProfilesResponse(bad)).toBe(false)
    }
  })

  const malformed: Array<[label: string, mutate: (r: ModelProfilesResponse) => void]> = [
    ['missing profiles key', (r) => delete (r as { profiles?: unknown }).profiles],
    ['profiles not an array', (r) => ((r as { profiles?: unknown }).profiles = {})],
    [
      'profile missing id',
      (r) => delete (at(r.profiles, 0) as { id?: string }).id,
    ],
    ['profile id not a string', (r) => ((at(r.profiles, 0) as { id?: unknown }).id = 7)],
    ['profile name not a string', (r) => ((at(r.profiles, 0) as { name?: unknown }).name = null)],
    ['profile unknown kind', (r) => (at(r.profiles, 0).kind = 'system' as 'custom')],
    [
      'profile missing values',
      (r) => delete (at(r.profiles, 0) as { values?: unknown }).values,
    ],
    [
      'values missing sampling section',
      (r) => delete (at(r.profiles, 0).values as { sampling?: unknown }).sampling,
    ],
    [
      'sampling temperature not a number',
      (r) => ((at(r.profiles, 0).values.sampling as { temperature?: unknown }).temperature = '0.5'),
    ],
    [
      'sampling missing top_k',
      (r) => delete (at(r.profiles, 0).values.sampling as { top_k?: unknown }).top_k,
    ],
    [
      'sampling reasoning_effort not a string',
      (r) => ((at(r.profiles, 0).values.sampling as { reasoning_effort?: unknown }).reasoning_effort = 3),
    ],
    [
      'always_present element not a string',
      (r) => {
        const list = at(r.profiles, 0).values.essential_tools.always_present as unknown[]
        list[0] = 42
      },
    ],
    [
      'essential_tools missing compact_descriptions',
      (r) =>
        delete (at(r.profiles, 0).values.essential_tools as { compact_descriptions?: unknown })
          .compact_descriptions,
    ],
    [
      'essential_tools missing wait_tools',
      (r) => delete (at(r.profiles, 0).values.essential_tools as { wait_tools?: unknown }).wait_tools,
    ],
    [
      'essential_tools wait_tools not a boolean',
      (r) => ((at(r.profiles, 0).values.essential_tools as { wait_tools?: unknown }).wait_tools = 'yes'),
    ],
    [
      'system_prompt missing reasoning_scaffold',
      (r) =>
        delete (at(r.profiles, 0).values.system_prompt as { reasoning_scaffold?: unknown })
          .reasoning_scaffold,
    ],
    [
      'loop_hardening missing fruitless_abort_threshold',
      (r) =>
        delete (at(r.profiles, 0).values.loop_hardening as { fruitless_abort_threshold?: unknown })
          .fruitless_abort_threshold,
    ],
    [
      'context missing compaction',
      (r) => delete (at(r.profiles, 0).values.context as { compaction?: unknown }).compaction,
    ],
    [
      'compaction missing trigger_percent',
      (r) =>
        delete (at(r.profiles, 0).values.context.compaction as { trigger_percent?: unknown })
          .trigger_percent,
    ],
    [
      'context output_token_reserve not a number',
      (r) =>
        ((at(r.profiles, 0).values.context as { output_token_reserve?: unknown })
          .output_token_reserve = '2048'),
    ],
    ['missing enabled key', (r) => delete (r as { enabled?: unknown }).enabled],
    ['enabled not a boolean', (r) => ((r as { enabled?: unknown }).enabled = 'true')],
    ['missing active_id key', (r) => delete (r as { active_id?: unknown }).active_id],
    ['active_id not a string', (r) => ((r as { active_id?: unknown }).active_id = 1)],
    [
      'missing suggested_profile_id key',
      (r) => delete (r as { suggested_profile_id?: unknown }).suggested_profile_id,
    ],
    [
      'suggested_profile_id neither string nor null',
      (r) => ((r as { suggested_profile_id?: unknown }).suggested_profile_id = 4),
    ],
    [
      'builtin_tools element missing description',
      (r) => delete (at(r.builtin_tools, 0) as { description?: string }).description,
    ],
    [
      'builtin_tools element name not a string',
      (r) => ((at(r.builtin_tools, 0) as { name?: unknown }).name = 9),
    ],
    [
      'tool_groups element missing title',
      (r) => delete (at(r.tool_groups, 0) as { title?: string }).title,
    ],
    [
      'tool_groups element tools not an array',
      (r) => ((at(r.tool_groups, 0) as { tools?: unknown }).tools = 'plan'),
    ],
    [
      'tool_groups element tools contains a non-string',
      (r) => ((at(r.tool_groups, 0) as { tools?: unknown[] }).tools = ['declare_plan', 5]),
    ],
    [
      'protected_tools not an array',
      (r) => ((r as { protected_tools?: unknown }).protected_tools = 'delegate'),
    ],
    [
      'protected_tools element not a string',
      (r) => ((r as { protected_tools?: unknown[] }).protected_tools = ['delegate', null]),
    ],
    ['warnings not an array', (r) => ((r as { warnings?: unknown }).warnings = { length: 0 })],
    [
      'warnings element not a string',
      (r) => ((r as { warnings?: unknown[] }).warnings = ['ok', 42]),
    ],
  ]

  for (const [label, mutate] of malformed) {
    it(`rejects ${label}`, () => {
      expect(isModelProfilesResponse(mutated(mutate))).toBe(false)
    })
  }
})

describe('isModelProfile', () => {
  it('accepts a well-formed profile', () => {
    expect(isModelProfile(structuredClone(at(baseResponse.profiles, 1)))).toBe(true)
  })

  it('rejects a profile whose second element is malformed', () => {
    // Guards must validate EVERY element, not just the first one.
    const payload = mutated((r) => {
      ((at(r.profiles, 1).values.sampling as { temperature?: unknown }).temperature = undefined)
    })
    const resp = payload as ModelProfilesResponse
    expect(isModelProfile(at(resp.profiles, 0))).toBe(true)
    expect(isModelProfile(at(resp.profiles, 1))).toBe(false)
  })
})

describe('isModelProfileKind', () => {
  it('accepts both kinds and rejects others', () => {
    expect(isModelProfileKind('predefined')).toBe(true)
    expect(isModelProfileKind('custom')).toBe(true)
    for (const bad of ['system', '', 'PREDEFINED', undefined, null, 1]) {
      expect(isModelProfileKind(bad)).toBe(false)
    }
  })
})

// --- Scheduled tasks ---
//
// Canonical GetScheduledTasks wire payload (mirrors backend
// frontend_api_scheduled.go): every non-omitempty field present, lists are
// [] (never null — scheduledTaskParamsDTO builds each with make), the
// omitempty optionals (next_run_at/recurrence/last_run_at/last/error)
// present with valid values.

const baseTask: ScheduledTaskInfo = {
  id: 'task-1',
  project_id: 'p1',
  name: 'Nightly review',
  message_text: 'Review the diff and summarize',
  next_run_at: '2027-01-01T09:00:00Z',
  recurrence: { kind: 'weekly', time: '09:00', weekdays: [1, 3, 5] },
  single_session: true,
  pinned: false,
  created_at: '2026-12-01T00:00:00Z',
  last_run_at: '2026-12-27T09:00:00Z',
  runs: {
    total: 2,
    dispatched: 1,
    failed: 1,
    skipped: 0,
    last: {
      id: 'run-2',
      task_id: 'task-1',
      session_id: 'sess-2',
      started_at: '2026-12-27T09:00:00Z',
      status: 'failed',
      error: 'dispatch send: session manager not initialized',
    },
  },
  params: {
    active_skills: ['study-paper'],
    active_agents: [],
    active_mcp_servers: [],
    model_override: '',
    reasoning_effort: '',
    workspace: { branch: 'reviews', create_branch: true, start_point: 'main' },
    workdirs: [{ path: '/tmp/aux', description: 'auxiliary checkout' }],
    attachments: [
      {
        id: 'att-1',
        original_name: 'notes.md',
        format: 'md',
        is_image: false,
        size_bytes: 128,
      },
    ],
  },
}

const baseRun: ScheduledRunInfo = {
  id: 'run-1',
  task_id: 'task-1',
  session_id: 'sess-1',
  started_at: '2026-12-26T09:00:00Z',
  status: 'dispatched',
}

function mutatedTask(fn: (t: ScheduledTaskInfo) => void): unknown {
  const clone = structuredClone(baseTask)
  fn(clone)
  return clone
}

describe('isScheduledTaskInfo', () => {
  it('checks integer recurrence intervals when supplied', () => {
    const accepts = (interval: unknown) => isScheduledTaskInfo({
      ...baseTask, recurrence: { kind: 'daily', time: '09:00', interval },
    })
    for (const n of [undefined, 1, 365]) expect(accepts(n)).toBe(true)
    for (const n of [null, '2', 0, -1, 366, 1.5, Number.NaN]) expect(accepts(n)).toBe(false)
  })

  it('accepts a canonical payload', () => {
    expect(isScheduledTaskInfo(baseTask)).toBe(true)
  })

  it('accepts a one-shot (no recurrence) and a parked task (no next_run_at)', () => {
    expect(isScheduledTaskInfo(mutatedTask((t) => delete (t as { recurrence?: unknown }).recurrence))).toBe(true)
    expect(isScheduledTaskInfo(mutatedTask((t) => delete (t as { next_run_at?: unknown }).next_run_at))).toBe(true)
    expect(isScheduledTaskInfo(mutatedTask((t) => delete (t as { last_run_at?: unknown }).last_run_at))).toBe(true)
    expect(
      isScheduledTaskInfo(mutatedTask((t) => delete (t.runs as { last?: unknown }).last)),
    ).toBe(true)
    expect(
      isScheduledTaskInfo(mutatedTask((t) => delete (t.params as { workspace?: unknown }).workspace)),
    ).toBe(true)
  })

  it('rejects non-object payloads', () => {
    for (const bad of [null, undefined, 42, 'task', true, [], [baseTask]]) {
      expect(isScheduledTaskInfo(bad)).toBe(false)
    }
  })

  const malformed: Array<[label: string, mutate: (t: ScheduledTaskInfo) => void]> = [
    ['id not a string', (t) => ((t as { id?: unknown }).id = 7)],
    ['missing project_id', (t) => delete (t as { project_id?: unknown }).project_id],
    ['name not a string (rendered as a React child)', (t) => ((t as { name?: unknown }).name = null)],
    ['message_text not a string', (t) => ((t as { message_text?: unknown }).message_text = 42)],
    ['next_run_at present but not a string', (t) => ((t as { next_run_at?: unknown }).next_run_at = 0)],
    ['last_run_at present but not a string', (t) => ((t as { last_run_at?: unknown }).last_run_at = [])],
    ['single_session not a boolean', (t) => ((t as { single_session?: unknown }).single_session = 'yes')],
    ['pinned not a boolean', (t) => ((t as { pinned?: unknown }).pinned = 1)],
    ['created_at not a string', (t) => ((t as { created_at?: unknown }).created_at = {})],
    ['missing runs object', (t) => delete (t as { runs?: unknown }).runs],
    ['runs not an object', (t) => ((t as { runs?: unknown }).runs = [])],
    ['runs total not a number', (t) => ((t.runs as { total?: unknown }).total = '2')],
    ['runs failed not a number', (t) => ((t.runs as { failed?: unknown }).failed = null)],
    ['runs last not a run row', (t) => ((t.runs as { last?: unknown }).last = { id: 'x' })],
    ['runs.last status unknown', (t) => ((t.runs.last as { status?: unknown }).status = 'queued')],
    ['recurrence kind unknown', (t) => ((t.recurrence as { kind?: unknown }).kind = 'hourly')],
    ['recurrence missing kind', (t) => delete (t.recurrence as { kind?: unknown }).kind],
    ['recurrence time not a string', (t) => ((t.recurrence as { time?: unknown }).time = 930)],
    [
      'recurrence weekdays not an array',
      (t) => ((t.recurrence as { weekdays?: unknown }).weekdays = '1,3,5'),
    ],
    [
      'recurrence weekdays element not a number',
      (t) => ((t.recurrence as { weekdays?: unknown[] }).weekdays = [1, '3', 5]),
    ],
    [
      'recurrence day_of_month not a number',
      (t) => ((t.recurrence as { day_of_month?: unknown }).day_of_month = '15'),
    ],
    ['missing params object', (t) => delete (t as { params?: unknown }).params],
    ['params active_skills not an array', (t) => ((t.params as { active_skills?: unknown }).active_skills = 'study-paper')],
    [
      'params active_agents element not a string',
      (t) => ((t.params as unknown as { active_agents?: unknown[] }).active_agents = ['code-reviewer', 5]),
    ],
    ['params model_override not a string', (t) => ((t.params as { model_override?: unknown }).model_override = false)],
    [
      'params workdirs element missing path',
      (t) => delete (t.params.workdirs[0] as { path?: unknown }).path,
    ],
    [
      'params workdirs element description not a string',
      (t) => ((t.params.workdirs[0] as { description?: unknown }).description = 7),
    ],
    [
      'params workspace branch not a string',
      (t) => ((t.params.workspace as { branch?: unknown }).branch = 12),
    ],
    [
      'params workspace create_branch not a boolean',
      (t) => ((t.params.workspace as { create_branch?: unknown }).create_branch = 'true'),
    ],
    [
      'params attachments element not an object shape',
      (t) => ((t.params as unknown as { attachments?: unknown[] }).attachments = ['att-1']),
    ],
    [
      'params attachments element size_bytes not a number',
      (t) => ((t.params.attachments[0] as { size_bytes?: unknown }).size_bytes = '128'),
    ],
    [
      'params attachments element is_image not a boolean',
      (t) => ((t.params.attachments[0] as { is_image?: unknown }).is_image = 1),
    ],
    [
      'params attachments element thumbnail not a string',
      (t) => ((t.params.attachments[0] as { thumbnail?: unknown }).thumbnail = 42),
    ],
  ]

  for (const [label, mutate] of malformed) {
    it(`rejects ${label}`, () => {
      expect(isScheduledTaskInfo(mutatedTask(mutate))).toBe(false)
    })
  }
})

describe('isScheduledRunInfo', () => {
  it('accepts all three terminal statuses', () => {
    for (const status of ['dispatched', 'failed', 'skipped'] as const) {
      expect(isScheduledRunInfo({ ...baseRun, status })).toBe(true)
    }
  })

  it('accepts an absent error (omitempty)', () => {
    expect(isScheduledRunInfo(baseRun)).toBe(true)
    expect(isScheduledRunInfo({ ...baseRun, error: 'boom' })).toBe(true)
  })

  it('rejects non-object payloads', () => {
    for (const bad of [null, undefined, 42, 'run', true, []]) {
      expect(isScheduledRunInfo(bad)).toBe(false)
    }
  })

  it('rejects an unknown status (the badge the run list renders)', () => {
    expect(isScheduledRunInfo({ ...baseRun, status: 'queued' })).toBe(false)
    expect(isScheduledRunInfo({ ...baseRun, status: '' })).toBe(false)
  })

  it('rejects a non-string identity/timestamp and a non-string error', () => {
    expect(isScheduledRunInfo({ ...baseRun, session_id: 7 })).toBe(false)
    expect(isScheduledRunInfo({ ...baseRun, started_at: null })).toBe(false)
    expect(isScheduledRunInfo({ ...baseRun, error: 42 })).toBe(false)
    expect(isScheduledRunInfo({ ...baseRun, task_id: undefined })).toBe(false)
  })
})

describe('isScheduledTaskSaveResult', () => {
  it('accepts a result without freeze failures (omitempty)', () => {
    expect(isScheduledTaskSaveResult({ task: baseTask })).toBe(true)
  })

  it('accepts a result with freeze failures', () => {
    expect(
      isScheduledTaskSaveResult({
        task: baseTask,
        failed_attachments: [{ path: '/tmp/scan.pdf', error: 'markitdown failed' }],
      }),
    ).toBe(true)
  })

  it('rejects a malformed task, a missing task, and malformed failures', () => {
    expect(isScheduledTaskSaveResult({ task: { id: 'x' } })).toBe(false)
    expect(isScheduledTaskSaveResult({})).toBe(false)
    expect(isScheduledTaskSaveResult({ task: baseTask, failed_attachments: [{ path: '/a' }] })).toBe(false)
    expect(
      isScheduledTaskSaveResult({
        task: baseTask,
        failed_attachments: [{ path: '/a', error: 'x' }, { path: 3, error: 'y' }],
      }),
    ).toBe(false)
  })
})
