import { describe, it, expect } from 'vitest'
import { resolveCardConfig, TOOL_CONFIGS } from './toolCardRegistry'
import { COMPACT_NO_BODY_TOOLS } from '@/lib/compactToolCards'
import { DIFF_PREVIEW_TOOLS } from '@/lib/diffPreview'
import { resolveTitleExtractor, TOOL_TITLE_EXTRACTORS, type TitleExtractor } from '@/lib/toolCardTitles'
import { NO_ARGS_TEXT_TOOLS } from '@/lib/noArgsTextTools'
import { GenericBody } from './bodies/GenericBody'
import { FileChangeBody } from './bodies/FileChangeBody'
import { BashBody } from './bodies/BashBody'
import { FileReadBody } from './bodies/FileReadBody'
import { SearchBody } from './bodies/SearchBody'
import { ListDirBody } from './bodies/ListDirBody'
import { WebFetchBody } from './bodies/WebFetchBody'
import { MemoryBody } from './bodies/MemoryBody'
import { Terminal, FilePen, Search, Puzzle, Wrench, Globe, Layers, History, ListTree, Brain, StickyNote, BookOpen, Ban, Users, RotateCcw, ClipboardList, PlayCircle, Target, Clock, Hourglass } from 'lucide-react'

describe('resolveCardConfig', () => {
  it('returns exec config for bash_exec', () => {
    const config = resolveCardConfig('bash_exec')
    expect(config.icon).toBe(Terminal)
    expect(config.verb).toBe('Executed')
    expect(config.Body).not.toBeNull()
  })

  it('returns file change config for write_file and edit_file', () => {
    const w = resolveCardConfig('write_file')
    const e = resolveCardConfig('edit_file')
    expect(w.icon).toBe(FilePen)
    expect(e.icon).toBe(FilePen)
    expect(w.verb).toBe('Changed')
  })

  it('returns search config for glob, ripgrep, web_search', () => {
    expect(resolveCardConfig('glob').icon).toBe(Search)
    expect(resolveCardConfig('ripgrep').icon).toBe(Search)
    expect(resolveCardConfig('web_search').icon).toBe(Search)
    expect(resolveCardConfig('semantic_search').verb).toBe('Searched')
  })

  it('returns web fetch config', () => {
    const config = resolveCardConfig('web_fetch')
    expect(config.icon).toBe(Globe)
    expect(config.verb).toBe('Fetched')
  })

  it('returns MCP config for non-core source', () => {
    const config = resolveCardConfig('my_custom_tool', 'my-mcp-server')
    expect(config.icon).toBe(Puzzle)
    expect(config.verb).toBe('Called')
    expect(config.extractTitle(undefined, '')).toBe('my_custom_tool')
  })

  it('ignores source=core and looks up by name', () => {
    const config = resolveCardConfig('bash_exec', 'core')
    expect(config.icon).toBe(Terminal)
  })

  it('returns fallback for unknown tools', () => {
    const config = resolveCardConfig('unknown_tool_xyz')
    expect(config.icon).toBe(Wrench)
    expect(config.verb).toBe('Used')
    expect(config.extractTitle(undefined, '')).toBe('unknown_tool_xyz')
  })

  describe('blackboard / memory operations', () => {
    it('renders read_step_output as a recovered step (not Read: file)', () => {
      const config = resolveCardConfig('read_step_output')
      expect(config.icon).toBe(Layers)
      expect(config.verb).toBe('Recovered')
      expect(config.extractTitle({ step_id: 'step_1' }, '')).toBe('step_1')
      expect(config.extractTitle(undefined, '{}')).toBe('step output')
      expect(config.Body).not.toBeNull()
    })

    it('renders read_final_result as a recovered previous result', () => {
      const config = resolveCardConfig('read_final_result')
      expect(config.icon).toBe(History)
      expect(config.verb).toBe('Recovered')
      expect(config.extractTitle(undefined, '')).toBe('previous result')
      expect(config.Body).not.toBeNull()
    })

    it('maps stale read_evidence to the same result config', () => {
      expect(resolveCardConfig('read_evidence').icon).toBe(History)
    })

    it('renders list_step_outputs as listed available steps (not a directory)', () => {
      const config = resolveCardConfig('list_step_outputs')
      expect(config.icon).toBe(ListTree)
      expect(config.verb).toBe('Listed')
      expect(config.extractTitle(undefined, '')).toBe('available steps')
    })

    it('renders search_facts as recalled memory (not a generic search)', () => {
      const config = resolveCardConfig('search_facts')
      expect(config.icon).toBe(Brain)
      expect(config.verb).toBe('Recalled')
      expect(config.extractTitle({ keywords: ['auth', 'jwt'] }, '')).toBe('auth, jwt')
    })

    it('keeps store_fact on its own stored-fact config', () => {
      const config = resolveCardConfig('store_fact')
      expect(config.icon).toBe(StickyNote)
      expect(config.verb).toBe('Stored')
      expect(config.extractTitle({ keywords: ['api'] }, '')).toBe('fact: api')
    })

    it('renders read_attachment as a compact BookOpen card with no body', () => {
      const config = resolveCardConfig('read_attachment')
      expect(config.icon).toBe(BookOpen)
      expect(config.verb).toBe('Read')
      expect(config.extractTitle({ attachment_id: 'att-42' }, '')).toBe('att-42')
      expect(config.extractTitle(undefined, '{}')).toBe('attachment')
      expect(config.Body).toBeNull()
    })
  })

  describe('delegation operations', () => {
    it('renders cancel_delegation as a minimal Cancelled marker with no body', () => {
      const config = resolveCardConfig('cancel_delegation')
      expect(config.icon).toBe(Ban)
      expect(config.verb).toBe('Cancelled')
      expect(config.extractTitle({ id: 'del_1' }, '')).toBe('del_1')
      expect(config.extractTitle(undefined, '{}')).toBe('delegation')
      expect(config.Body).toBeNull()
    })
  })

  describe('waiting tools', () => {
    // The body is the generic collapsible result block for all three: the
    // outcome the model acted on (a still-running listing after a timeout is
    // a NON-error; `wait`'s clamp note) lives only in the result text, so a
    // body-less card would render a timed-out wait exactly like a settled one.
    it('renders wait as a Waiting marker titled by the requested seconds, with the result body', () => {
      const config = resolveCardConfig('wait')
      expect(config.icon).toBe(Clock)
      expect(config.verb).toBe('Waiting')
      expect(config.extractTitle({ seconds: 5 }, '')).toBe('5s')
      expect(config.extractTitle({ seconds: 2.5 }, '')).toBe('2.5s')
      expect(config.extractTitle(undefined, '{"seconds":3}')).toBe('3s')
      expect(config.extractTitle(undefined, '{}')).toBe('a moment')
      expect(config.Body).toBe(GenericBody)
    })

    it('renders wait_for_one as a Waiting-for marker titled by delegate_id, with the result body', () => {
      const config = resolveCardConfig('wait_for_one')
      expect(config.icon).toBe(Hourglass)
      expect(config.verb).toBe('Waiting for')
      expect(config.extractTitle({ delegate_id: 'del_1' }, '')).toBe('del_1')
      expect(config.extractTitle(undefined, '{"delegate_id":"del_2"}')).toBe('del_2')
      expect(config.extractTitle(undefined, '{}')).toBe('delegation')
      expect(config.Body).toBe(GenericBody)
    })

    it('renders wait_for_all as a Waiting-for marker titled by the comma-joined ids, with the result body', () => {
      const config = resolveCardConfig('wait_for_all')
      expect(config.icon).toBe(Hourglass)
      expect(config.verb).toBe('Waiting for')
      expect(config.extractTitle({ delegates: ['del_1', 'del_2'] }, '')).toBe('del_1, del_2')
      expect(config.extractTitle(undefined, '{"delegates":["a","b","c"]}')).toBe('a, b, c')
      expect(config.extractTitle({ delegates: [] }, '')).toBe('delegations')
      expect(config.extractTitle(undefined, '{}')).toBe('delegations')
      expect(config.Body).toBe(GenericBody)
    })

    it('keeps the waiting tools out of the cached/batched suffix fallbacks', () => {
      expect(resolveCardConfig('wait (cached)').verb).toBe('Waiting')
      expect(resolveCardConfig('wait_for_one (batched)').verb).toBe('Waiting for')
    })

    // ToolCard's "Interrupt wait" header action is gated on
    // config.interruptible — fail-closed, so the flag must be declared
    // (undefined, not merely falsy) on EXACTLY the wait family: a card whose
    // config never opted in can never offer the user's interrupt.
    it('declares interruptible on exactly the wait family and nothing else', () => {
      const interruptible = Object.entries(TOOL_CONFIGS)
        .filter(([, config]) => config.interruptible !== undefined)
        .map(([name]) => name)
      expect(interruptible.sort()).toEqual(['wait', 'wait_for_all', 'wait_for_one'])
      for (const [name, config] of Object.entries(TOOL_CONFIGS)) {
        if (name !== 'wait' && name !== 'wait_for_one' && name !== 'wait_for_all') {
          expect(config.interruptible, `tool "${name}" must not declare interruptible`).toBeUndefined()
        }
      }
      expect(resolveCardConfig('wait').interruptible).toBe(true)
    })
  })

  describe('orchestration primitives', () => {
    it('renders delegate as a compact Delegated task-count marker with no body', () => {
      const config = resolveCardConfig('delegate')
      expect(config.icon).toBe(Users)
      expect(config.verb).toBe('Delegated')
      expect(config.extractTitle({ tasks: [{ id: 'del_1' }, { id: 'del_2' }] }, '')).toBe('2 tasks')
      expect(config.extractTitle({ tasks: [{ id: 'del_1' }] }, '')).toBe('1 task')
      expect(config.extractTitle(undefined, '{}')).toBe('tasks')
      expect(config.Body).toBeNull()
    })

    it('renders reflect as a compact Reflected scope marker with no body', () => {
      const config = resolveCardConfig('reflect')
      expect(config.icon).toBe(RotateCcw)
      expect(config.verb).toBe('Reflected')
      expect(config.extractTitle({ scope: 'delegation' }, '')).toBe('delegation')
      expect(config.extractTitle(undefined, '')).toBe('trajectory')
      expect(config.Body).toBeNull()
    })

    it('renders declare_plan as a compact Planned mode·count marker with no body', () => {
      const config = resolveCardConfig('declare_plan')
      expect(config.icon).toBe(ClipboardList)
      expect(config.verb).toBe('Planned')
      expect(config.extractTitle({ mode: 'await_approval', tasks: [{ id: 's1' }, { id: 's2' }] }, '')).toBe('await_approval · 2 tasks')
      expect(config.extractTitle({ tasks: [{ id: 's1' }] }, '')).toBe('present · 1 task')
      expect(config.Body).toBeNull()
    })

    it('renders execute_plan as a compact Executing marker with no body', () => {
      const config = resolveCardConfig('execute_plan')
      expect(config.icon).toBe(PlayCircle)
      expect(config.verb).toBe('Executing')
      expect(config.extractTitle(undefined, '')).toBe('plan')
      expect(config.Body).toBeNull()
    })

    it('renders propose_goal as a compact Proposed condition marker with no body', () => {
      const config = resolveCardConfig('propose_goal')
      expect(config.icon).toBe(Target)
      expect(config.verb).toBe('Proposed')
      expect(config.extractTitle({ condition: 'all tests pass' }, '')).toBe('all tests pass')
      expect(config.extractTitle(undefined, '{}')).toBe('goal')
      expect(config.Body).toBeNull()
    })
  })

  // The chat-search corpus drops the args/result fields for every compact
  // no-body tool (lib/compactToolCards.ts) — a match must light up where it
  // was counted, and these cards never render their payload. This test pins
  // the two lists together: adding a Body:null card without extending the
  // corpus set (or vice versa) fails here.
  describe('no-body set sync with the chat-search corpus', () => {
    it('every Body:null config is in COMPACT_NO_BODY_TOOLS', () => {
      const noBody = new Set(
        Object.entries(TOOL_CONFIGS)
          .filter(([, config]) => config.Body === null)
          .map(([name]) => name),
      )
      for (const name of noBody) {
        expect(COMPACT_NO_BODY_TOOLS.has(name), `Body:null tool "${name}" missing from COMPACT_NO_BODY_TOOLS`).toBe(true)
      }
    })

    it('every COMPACT_NO_BODY_TOOLS entry renders a Body:null card', () => {
      for (const name of COMPACT_NO_BODY_TOOLS) {
        expect(TOOL_CONFIGS[name], `COMPACT_NO_BODY_TOOLS entry "${name}" has no card config`).toBeDefined()
        expect(TOOL_CONFIGS[name]!.Body, `tool "${name}" must stay Body:null`).toBeNull()
      }
    })
  })

  // Same contract for the write/edit diff-preview cards (lib/diffPreview.ts):
  // the corpus counts ONLY the filtered preview slice of these cards'
  // results (context lines and the uncapped tail never render), so a tool
  // whose Body is FileChangeBody must be in DIFF_PREVIEW_TOOLS — and every
  // set entry must actually render that body.
  describe('diff-preview set sync with the chat-search corpus', () => {
    it('every FileChangeBody config is in DIFF_PREVIEW_TOOLS', () => {
      const diffBody = new Set(
        Object.entries(TOOL_CONFIGS)
          .filter(([, config]) => config.Body === FileChangeBody)
          .map(([name]) => name),
      )
      expect(diffBody.size).toBeGreaterThan(0)
      for (const name of diffBody) {
        expect(DIFF_PREVIEW_TOOLS.has(name), `FileChangeBody tool "${name}" missing from DIFF_PREVIEW_TOOLS`).toBe(true)
      }
    })

    it('every DIFF_PREVIEW_TOOLS entry renders the FileChangeBody card', () => {
      for (const name of DIFF_PREVIEW_TOOLS) {
        expect(TOOL_CONFIGS[name], `DIFF_PREVIEW_TOOLS entry "${name}" has no card config`).toBeDefined()
        expect(TOOL_CONFIGS[name]!.Body, `tool "${name}" must render FileChangeBody`).toBe(FileChangeBody)
      }
    })
  })

  // Same contract for the args-less body cards (lib/noArgsTextTools.ts):
  // these bodies render ONLY the result (the args reach the DOM exclusively
  // through the arg-extracted header title), so the chat-search corpus drops
  // the 'args' field for exactly these tools. MemoryBody is mixed — the READ
  // operations render only the result, but store_fact renders its
  // args.content payload — so its membership is per-name. The expected set
  // is derived from the CONFIGURED bodies and compared to the shared set, so
  // neither side can drift (re-point a config's Body, or add a body that
  // hides args, and this pins the corpus set to follow).
  describe('no-args-text set sync with the chat-search corpus', () => {
    const ARGSLESS_BODIES: ReadonlySet<unknown> = new Set([
      BashBody, FileReadBody, SearchBody, ListDirBody, WebFetchBody,
    ])
    const expectedNoArgsTools = new Set<string>(
      Object.entries(TOOL_CONFIGS)
        .filter(([name, config]) =>
          ARGSLESS_BODIES.has(config.Body) ||
          (config.Body === MemoryBody && name !== 'store_fact'))
        .map(([name]) => name),
    )

    it('covers exactly the tools whose configured bodies render no args text', () => {
      expect([...expectedNoArgsTools].sort()).toEqual([...NO_ARGS_TEXT_TOOLS].sort())
    })

    it('every NO_ARGS_TEXT_TOOLS entry has a body card (never a Body:null compact card)', () => {
      for (const name of NO_ARGS_TEXT_TOOLS) {
        const config = TOOL_CONFIGS[name]
        expect(config, `NO_ARGS_TEXT_TOOLS entry "${name}" has no card config`).toBeDefined()
        expect(config!.Body, `NO_ARGS_TEXT_TOOLS entry "${name}" must not be Body:null (COMPACT_NO_BODY_TOOLS owns those)`).not.toBeNull()
      }
    })
  })

  // The chat-search corpus counts the header title text ('headerTitle',
  // resolved through lib/toolCardTitles) and the card renders marks through
  // the SAME config — so every config must REUSE its shared map member (same
  // function reference: drift is impossible at the definition site), the
  // title map must have no orphans, and the branch resolution (MCP source /
  // cached / batched / unknown) must resolve titles identically on both
  // sides.
  describe('header-title sync with lib/toolCardTitles', () => {
    it('every config reuses its shared TOOL_TITLE_EXTRACTORS member', () => {
      // Dynamic lookup by runtime name — the map is literally keyed, so the
      // Record view (T | undefined) is the honest access form here; the
      // typeof check turns a missing member into a named failure.
      const indexed = TOOL_TITLE_EXTRACTORS as Record<string, TitleExtractor | undefined>
      for (const [name, config] of Object.entries(TOOL_CONFIGS)) {
        const shared = indexed[name]
        expect(shared, `tool "${name}" missing from TOOL_TITLE_EXTRACTORS`).toBeTypeOf('function')
        expect(shared, `tool "${name}" must reference the shared title map`).toBe(config.extractTitle)
      }
    })

    it('every TOOL_TITLE_EXTRACTORS entry belongs to a known card config', () => {
      for (const name of Object.keys(TOOL_TITLE_EXTRACTORS)) {
        expect(TOOL_CONFIGS[name], `orphan TOOL_TITLE_EXTRACTORS entry "${name}"`).toBeDefined()
      }
    })

    it('resolveTitleExtractor mirrors resolveCardConfig branch resolution', () => {
      const cases: Array<[string, string | undefined]> = [
        ['mcp_probe', 'mcp:context7'],
        ['mcp_probe', 'core'],
        ['read_file (cached)', undefined],
        ['list_directory (batched)', undefined],
        ['mystery_tool (cached)', undefined],
        ['mystery_tool (batched)', undefined],
        ['brand_new_tool', undefined],
      ]
      const argsList: Array<[Record<string, unknown> | undefined, string]> = [
        [{ path: 'a/b/needle.tsx' }, '{"path":"a/b/needle.tsx"}'],
        [undefined, '{}'],
      ]
      for (const [name, source] of cases) {
        for (const [parsed, raw] of argsList) {
          expect(
            resolveTitleExtractor(name, source)(parsed, raw),
            `branch parity for ${name} (source=${source ?? 'none'})`,
          ).toBe(resolveCardConfig(name, source).extractTitle(parsed, raw))
        }
      }
    })
  })
})
