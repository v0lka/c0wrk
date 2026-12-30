// @vitest-environment jsdom
import { readFileSync } from 'node:fs'
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { EditorView, runScopeHandlers } from '@codemirror/view'
import { EditorState } from '@codemirror/state'
import { startCompletion, currentCompletions, completionStatus } from '@codemirror/autocomplete'
import type { FileEntry } from '@/types/models'
import { NO_PROJECT_ID } from '@/types/models'
import { useFileTreeStore } from '@/stores/fileTreeStore'

const { listDirectoryMock, getSessionWorkspaceMock, getMCPMentionableServersMock, getCapabilityModesMock, listCommandsMock } =
  vi.hoisted(() => ({
    listDirectoryMock: vi.fn(),
    getSessionWorkspaceMock: vi.fn(),
    getMCPMentionableServersMock: vi.fn(),
    // Empty sections = every catalog entry reads as auto = nothing filtered.
    // clearAllMocks keeps this implementation; tests override per fixture.
    getCapabilityModesMock: vi.fn().mockResolvedValue({ skills: {}, agents: {}, mcp: {} }),
    listCommandsMock: vi.fn().mockResolvedValue([]),
  }))

vi.mock('@/api/workspace', () => ({
  listDirectory: (...args: unknown[]) => listDirectoryMock(...args),
  getSessionWorkspace: (...args: unknown[]) => getSessionWorkspaceMock(...args),
}))
vi.mock('@/api/skills', () => ({
  listSkills: vi.fn().mockResolvedValue([]),
}))
vi.mock('@/api/agents', () => ({
  listAgents: vi.fn().mockResolvedValue([]),
}))
vi.mock('@/api/commands', () => ({
  listCommands: (...args: unknown[]) => listCommandsMock(...args),
}))
vi.mock('@/api/mcp', () => ({
  getMCPMentionableServers: (...args: unknown[]) => getMCPMentionableServersMock(...args),
}))
vi.mock('@/api/capabilities', () => ({
  getCapabilityModes: (...args: unknown[]) => getCapabilityModesMock(...args),
}))
vi.mock('@/api/runtime', () => ({
  subscribe: vi.fn(() => () => {}),
}))
// The failure-throttling tests below deliberately reject listDirectory;
// without the mock, logger.error writes the expected failure to the real
// console and pollutes the test output.
vi.mock('@/lib/logger', () => ({
  logger: { error: vi.fn(), warn: vi.fn(), info: vi.fn(), debug: vi.fn() },
}))
// The mention markdown pane is exercised end-to-end in cmMentionTooltip.test.ts;
// these suites stub the extension out so popup assertions see only
// CodeMirror's own chrome (and no out-of-act React mounts).
vi.mock('./cmMentionTooltip', () => ({
  mentionTooltip: () => [],
}))

import { createChatAutocomplete } from './cmChatAutocomplete'
import type { MentionCompletion } from './cmMentionTooltip'
import { logger } from '@/lib/logger'
import { listSkills } from '@/api/skills'
import { listAgents } from '@/api/agents'
import { createChatExtensions } from './cmChatExtensions'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import type { MutableRefObject } from 'react'
import { Compartment } from '@codemirror/state'
import { acceptCompletion } from '@codemirror/autocomplete'

const ENTRIES: FileEntry[] = [
  { name: 'alpha.txt', path: '/ws/alpha.txt', is_dir: false },
  { name: 'beta', path: '/ws/beta', is_dir: true },
]

// Bounded virtual scheduler drain for a positive completion condition. No real
// timeout is used as absence evidence; negative checks follow source completion.
async function until(cond: () => boolean, what: string, timeoutMs = 4000): Promise<void> {
  for (let elapsed = 0; elapsed <= timeoutMs; elapsed += 20) {
    if (cond()) return
    await vi.advanceTimersByTimeAsync(20)
  }
  throw new Error(`timeout waiting for: ${what}`)
}

beforeEach(() => {
  vi.useFakeTimers()
  vi.setSystemTime(new Date('2026-01-01T00:00:00Z'))
})
afterEach(() => {
  vi.restoreAllMocks()
  vi.useRealTimers()
})

async function settledCompletion(view: EditorView): Promise<void> {
  await until(() => completionStatus(view.state) !== 'pending', 'completion source to settle')
}

function makeView(): { view: EditorView; host: HTMLElement } {
  const host = document.createElement('div')
  document.body.appendChild(host)
  const view = new EditorView({
    state: EditorState.create({ doc: '', extensions: [createChatAutocomplete()] }),
    parent: host,
  })
  return { view, host }
}

function typeAndComplete(view: EditorView, text: string): void {
  view.dispatch(view.state.replaceSelection(text))
  startCompletion(view)
  expect(completionStatus(view.state)).toBe('pending')
}

const views: { view: EditorView; host: HTMLElement }[] = []

describe('cmChatAutocomplete @-file source', () => {
  afterEach(() => {
    for (const { view, host } of views) {
      view.destroy()
      host.remove()
    }
    views.length = 0
    vi.clearAllMocks()
    useFileTreeStore.setState({ rootPath: '' })
    useSessionStore.setState({ sessions: null, activeSessionId: null })
    useProjectStore.setState({ projects: null, activeProjectId: null })
  })

  it('recovers after a transient empty listing instead of caching it until restart', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    // Phase 1 — the workspace directory does not exist yet (No Project
    // sessions materialize it lazily). The API layer degrades the invalid
    // payload to [] without throwing. No completions may appear — and,
    // crucially, that [] must NOT be cached as a successful load.
    listDirectoryMock.mockResolvedValueOnce([])
    typeAndComplete(view, '@')
    await until(() => listDirectoryMock.mock.calls.length >= 1, 'first listDirectory call')
    expect(listDirectoryMock).toHaveBeenCalledWith('/ws', true)
    // Let the async source settle, then confirm no options were produced.
    await settledCompletion(view)
    expect(currentCompletions(view.state)).toEqual([])

    // Phase 2 — the directory now exists. Typing more must trigger a
    // refetch and produce @-completions WITHOUT an app restart. With the
    // old always-cache-empty behavior this never recovered.
    listDirectoryMock.mockResolvedValueOnce(ENTRIES)
    typeAndComplete(view, 'a')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'alpha.txt'),
      '@-completions after the workspace materialized',
    )

    // Phase 3 — a non-empty listing IS cached: further triggers must not
    // refetch.
    typeAndComplete(view, 'l')
    await settledCompletion(view)
    expect(listDirectoryMock).toHaveBeenCalledTimes(2)
    expect(currentCompletions(view.state).some((c) => c.label === 'alpha.txt')).toBe(true)
  })

  it('resolves the completion root from the backend session workspace when stores disagree', async () => {
    // Frontend/backend desync after rapid switches: the file-tree root still
    // points at the previous project's workspace while the backend has moved
    // on. The completion must fetch the backend-authoritative root — a root
    // taken from the file tree alone fails containment on every call and
    // @-hints stay empty until an app restart.
    useFileTreeStore.setState({ rootPath: '/stale-project-ws' })
    useSessionStore.setState({ sessions: [], activeSessionId: 's1' })
    getSessionWorkspaceMock.mockResolvedValue('/current-project-ws')
    listDirectoryMock.mockResolvedValue([
      { name: 'gamma.ts', path: '/current-project-ws/gamma.ts', is_dir: false },
    ])

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'gamma.ts'),
      '@-completions from the backend-authoritative root',
    )
    expect(listDirectoryMock).toHaveBeenCalledWith('/current-project-ws', true)
    expect(listDirectoryMock).not.toHaveBeenCalledWith('/stale-project-ws', true)
  })

  it('resolves the completion root once per session, re-resolving only after a switch', async () => {
    // Every keystroke of an @-query re-runs the completion source; root
    // resolution must be memoized per active session instead of issuing one
    // GetSessionWorkspace RPC per trigger — and must re-resolve when the
    // active session changes.
    useSessionStore.setState({ sessions: [], activeSessionId: 's1' })
    getSessionWorkspaceMock.mockResolvedValue('/ws-one')
    listDirectoryMock.mockResolvedValue([
      { name: 'one.txt', path: '/ws-one/one.txt', is_dir: false },
    ])

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'one.txt'),
      'completions from the s1 root',
    )
    expect(getSessionWorkspaceMock).toHaveBeenCalledTimes(1)

    // Further triggers within the same session hit the memo — no extra RPC.
    typeAndComplete(view, 'n')
    await settledCompletion(view)
    expect(getSessionWorkspaceMock).toHaveBeenCalledTimes(1)
    expect(currentCompletions(view.state).some((c) => c.label === 'one.txt')).toBe(true)

    // A session switch drops the memo: the next trigger re-resolves against
    // the new session's workspace.
    useSessionStore.setState({ sessions: [], activeSessionId: 's2' })
    getSessionWorkspaceMock.mockResolvedValue('/ws-two')
    listDirectoryMock.mockResolvedValue([
      { name: 'two.txt', path: '/ws-two/two.txt', is_dir: false },
    ])
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: '@' } })
    startCompletion(view)
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'two.txt'),
      'completions from the re-resolved s2 root',
    )
    expect(getSessionWorkspaceMock).toHaveBeenCalledTimes(2)
  })

  it('refetches when the active project changes even if the tree root is unchanged', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    useProjectStore.setState({ projects: [], activeProjectId: 'proj-a' })
    listDirectoryMock.mockResolvedValue(ENTRIES)

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@')
    await until(() => currentCompletions(view.state).length > 0, 'initial completions')
    const callsAfterFirst = listDirectoryMock.mock.calls.length

    // A project switch invalidates the completion cache even when the file
    // tree has not caught up yet (e.g. FileTreePanel unmounted — collapsed
    // sidebar or a non-explorer workspace tab).
    useProjectStore.setState({ projects: [], activeProjectId: 'proj-b' })
    typeAndComplete(view, 'l')
    await until(
      () => listDirectoryMock.mock.calls.length > callsAfterFirst,
      'refetch after project switch',
    )
  })

  it('throttles refetching while the listing keeps failing, then retries after the cooldown', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    let clock = Date.now()
    vi.spyOn(Date, 'now').mockImplementation(() => clock)
    const failure = new Error('path outside project workspace')
    listDirectoryMock.mockRejectedValue(failure)

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@')
    await until(() => listDirectoryMock.mock.calls.length >= 1, 'first failing fetch')
    await settledCompletion(view)

    // Failures repeat per keystroke while broken — the cooldown bounds the
    // retry storm without giving up self-healing.
    typeAndComplete(view, 'a')
    await settledCompletion(view)
    expect(listDirectoryMock.mock.calls.length).toBe(1)

    clock += 999
    typeAndComplete(view, 'l')
    await settledCompletion(view)
    expect(listDirectoryMock).toHaveBeenCalledTimes(1)
    clock += 1

    expect(logger.error).toHaveBeenCalledExactlyOnceWith('completion: ListDirectory failed for root /ws', failure)
    expect(logger.warn).not.toHaveBeenCalled()

    // After the cooldown the next trigger retries and recovers.
    listDirectoryMock.mockResolvedValue(ENTRIES)
    // Now exactly at the cooldown boundary; scheduler advancement does not move it.
    typeAndComplete(view, 'a')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'alpha.txt'),
      'completions recover after the cooldown expires',
    )
  }, 8000)
  it('completes inside an open @\'…\' ref and applies the quoted form', async () => {
    // Typing @'my fil — spaces inside the quotes are part of the query, so
    // the completion must survive them, and the applied text must produce a
    // closed quoted ref (@'my file.txt' ) with the typed opening quote
    // swallowed by the replacement range.
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue([
      { name: 'my file.txt', path: '/ws/my file.txt', is_dir: false },
    ])

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, "@'my fil")
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'my file.txt'),
      'completions for a quoted query containing spaces',
    )
    // acceptCompletion is suppressed within the config's interactionDelay
    // (75ms default) of the tooltip opening — let that window elapse.
    await vi.advanceTimersByTimeAsync(100)

    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe("@'my file.txt' ")
  })

  it('applies the quoted form for a spacey path from an unquoted query', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue([
      { name: 'my file.txt', path: '/ws/my file.txt', is_dir: false },
    ])

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@my')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'my file.txt'),
      'completions for an unquoted query',
    )
    await vi.advanceTimersByTimeAsync(100)

    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe("@'my file.txt' ")
  })

  it('keeps the quote open when completing a directory inside an open @\'…\' ref', async () => {
    // Regression: a directory chosen inside an open @'…' ref must continue the
    // ref (@'beta/) instead of closing it (@'beta'/), which the trigger scan
    // would read as a closed ref and silently stop all further completions.
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue(ENTRIES)

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, "@'be")
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'beta'),
      'directory completion inside a quoted ref',
    )
    await vi.advanceTimersByTimeAsync(100)

    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe("@'beta/")
  })

  it('completes nested paths, and the contents of a directory after it is accepted', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue([
      { name: 'src', path: '/ws/src', is_dir: true },
      { name: 'lib', path: '/ws/src/lib', is_dir: true },
      { name: 'util.ts', path: '/ws/src/lib/util.ts', is_dir: false },
      { name: 'util.ts', path: '/ws/other/util.ts', is_dir: false },
    ])
    const labels = (view: EditorView) => currentCompletions(view.state).map((c) => c.label)

    const typed = makeView()
    views.push(typed)
    typeAndComplete(typed.view, '@src/lib/ut')
    await settledCompletion(typed.view)
    expect(labels(typed.view)).toEqual(['src/lib/util.ts'])

    const accepted = makeView()
    views.push(accepted)
    typeAndComplete(accepted.view, '@src')
    await until(() => labels(accepted.view).includes('src'), 'the directory itself')
    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(accepted.view)
    expect(accepted.view.state.doc.toString()).toBe('@src/')
    startCompletion(accepted.view)
    await settledCompletion(accepted.view)
    expect(labels(accepted.view)).toEqual(['src/lib', 'src/lib/util.ts'])
  })

  it.each(['Tab', 'ArrowRight'])('%s accepts the selected completion, and is left alone without a popup', async (key) => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue(ENTRIES)
    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture
    const press = () => runScopeHandlers(view, new KeyboardEvent('keydown', { key }), 'editor')

    expect(press()).toBe(false)

    typeAndComplete(view, '@al')
    await until(() => currentCompletions(view.state).length > 0, 'the popup')
    await vi.advanceTimersByTimeAsync(100)
    expect(press()).toBe(true)
    expect(view.state.doc.toString()).toBe('@alpha.txt ')
  })

  it('still matches a query without a slash against the file name only', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue([
      { name: 'util.ts', path: '/ws/src/util.ts', is_dir: false },
      { name: 'src.md', path: '/ws/src.md', is_dir: false },
    ])
    const fixture = makeView()
    views.push(fixture)

    typeAndComplete(fixture.view, '@src')
    await settledCompletion(fixture.view)
    expect(currentCompletions(fixture.view.state).map((c) => c.label)).toEqual(['src.md'])
  })

  it('offers no completions after a quoted ref is closed', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue(ENTRIES)

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, "@'alpha.txt'")
    await settledCompletion(view)
    expect(currentCompletions(view.state)).toEqual([])
  })

  it('offers no completions for prose trailing an unquoted ref', async () => {
    // The trigger scan must not treat words after a completed @ref (separated
    // by spaces) as a continuation of its query.
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue(ENTRIES)

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, 'see @x.go and more')
    await settledCompletion(view)
    expect(currentCompletions(view.state)).toEqual([])
  })

  it('keeps the quote open for a space-named directory from an unquoted query, so further completions still resolve', async () => {
    // A directory whose NAME contains a space, completed from an UNQUOTED
    // query. The applied text must keep the quote OPEN (@'beta dir/): the
    // CLOSED form (@'beta dir'/) makes the trigger scan treat the second quote
    // as a closed ref (token.indexOf("'", 1) !== -1) and silently kills every
    // further completion inside the ref.
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue([
      { name: 'beta dir', path: '/ws/beta dir', is_dir: true },
    ])

    const fixture = makeView()
    views.push(fixture)
    const { view } = fixture

    typeAndComplete(view, '@beta')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'beta dir'),
      'completion for a space-named directory from an unquoted query',
    )
    await vi.advanceTimersByTimeAsync(100)

    acceptCompletion(view)
    // Quote still OPEN — the ref can continue into the child path.
    expect(view.state.doc.toString()).toBe("@'beta dir/")

    // A subsequent completion inside the open ref must still be served. The
    // listing cache is invalidated (project switch) so a served trigger
    // re-fetches; a CLOSED ref would make the trigger scan return null BEFORE
    // getFiles, so listDirectory would never be called again.
    const callsBefore = listDirectoryMock.mock.calls.length
    useProjectStore.setState({ projects: [], activeProjectId: 'proj-after-dir' })
    view.dispatch(view.state.replaceSelection('c'))
    startCompletion(view)
    await until(
      () => listDirectoryMock.mock.calls.length > callsBefore,
      'the open-ref trigger is still served after the directory completion',
    )
    expect(view.state.doc.toString()).toBe("@'beta dir/c")
  })
})

describe('chat editor tooltip placement', () => {
  // The completion tooltip must render in a body-level container. When it
  // lives inside the editor, the ChatInput shell's `overflow-hidden` clips
  // it: on WebKit (WKWebView on macOS) CodeMirror falls back from
  // viewport-fixed to editor-absolute tooltip positioning after the first
  // re-measure, and an editor-inside absolute tooltip is cut off at the
  // input area boundaries — hiding most of the / @ # hint list.
  const views2: { view: EditorView; host: HTMLElement }[] = []

  afterEach(() => {
    for (const { view, host } of views2) {
      view.destroy()
      host.remove()
    }
    views2.length = 0
    vi.clearAllMocks()
    useFileTreeStore.setState({ rootPath: '' })
  })

  it('renders completion hints in a body-level container so the input shell cannot clip them', async () => {
    useFileTreeStore.setState({ rootPath: '/ws' })
    listDirectoryMock.mockResolvedValue(ENTRIES)

    const host = document.createElement('div')
    host.className = 'cm-chat-container'
    document.body.appendChild(host)
    const onSendRef: MutableRefObject<(() => void) | null> = { current: null }
    const view = new EditorView({
      state: EditorState.create({
        doc: '',
        extensions: createChatExtensions(onSendRef, new Compartment()),
      }),
      parent: host,
    })
    views2.push({ view, host })

    typeAndComplete(view, '@')
    await until(
      () => currentCompletions(view.state).length > 0,
      '@-completions to open the tooltip',
    )

    const tooltip = document.body.querySelector('.cm-tooltip-autocomplete')
    expect(tooltip).not.toBeNull()
    // The tooltip must live OUTSIDE the editor wrapper — anything inside it
    // is subject to the input shell's overflow clipping.
    expect(host.contains(tooltip as Node)).toBe(false)
    // And it must sit in CodeMirror's own container directly under <body>.
    expect(tooltip?.parentElement?.parentElement).toBe(document.body)
  })
})

// ─────────────────────────────────────────────────────────────────────────────
// Unified /-source (issue #110): one slash trigger, labelled sections
// (Subagents, MCP Servers, Skills), collision-qualified insertions, and `#`
// removed as a trigger everywhere. MCP servers come from the secret-free
// GetMCPMentionableServers listing; only auto/manual servers are offered.
// ─────────────────────────────────────────────────────────────────────────────
describe('cmChatAutocomplete unified /-source', () => {
  const slashViews: { view: EditorView; host: HTMLElement }[] = []

  afterEach(() => {
    for (const { view, host } of slashViews) {
      view.destroy()
      host.remove()
    }
    slashViews.length = 0
    vi.clearAllMocks()
    // Store transitions fire the completion caches' invalidation
    // subscriptions; combined with the per-test project-id change below,
    // every test refetches its own catalog fixtures.
    useFileTreeStore.setState({ rootPath: '' })
    useSessionStore.setState({ sessions: null, activeSessionId: null })
    useProjectStore.setState({ projects: null, activeProjectId: null })
  })

  function newSlashView(): EditorView {
    const { view, host } = makeView()
    slashViews.push({ view, host })
    return view
  }

  /**
   * Activate a session of a given kind — the kind source is
   * SessionInfo.project_id (NO_PROJECT_ID → chat, a real id → code).
   */
  function activateSession(id: string, projectId: string): void {
    useSessionStore.setState({
      sessions: [
        {
          id,
          project_id: projectId,
          name: 'S',
          created_at: '2026-01-01T00:00:00Z',
          last_active_at: '2026-01-01T00:00:00Z',
          archived: false,
          pinned: false,
          active: false,
          total_input_tokens: 0,
          total_output_tokens: 0,
          model: 'test-model',
          family: 'test',
          has_unfinished_task: false,
        },
      ],
      activeSessionId: id,
    })
  }

  it('opens one combined list: Commands, Subagents, MCP Servers, Skills; plain insert without collision', async () => {
    // A distinct project id per test guarantees a store transition → cache
    // invalidation → fresh catalog fetch (the previous afterEach reset it to
    // null).
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-sections' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'commit', description: 'Commit helper' }])
    getMCPMentionableServersMock.mockResolvedValue([{ name: 'context7', chat_mode: 'auto', code_mode: 'auto' }])
    listCommandsMock.mockResolvedValue([])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'code-reviewer'),
      'all sections to appear',
    )

    const completions = currentCompletions(view.state)
    const agent = completions.find((c) => c.label === 'code-reviewer')!
    const mcp = completions.find((c) => c.label === 'context7')!
    const skill = completions.find((c) => c.label === 'commit')!
    // The built-in /goal command keeps the Commands section present (rank 0);
    // the mention sections keep their static ranks below it.
    const goal = completions.find((c) => c.label === 'goal')!
    expect(goal.type).toBe('command')
    expect(goal.section).toEqual({ name: 'Commands', rank: 0 })
    expect(goal.detail).toContain('/goal:N')
    expect(agent.section).toEqual({ name: 'Subagents', rank: 1 })
    expect(agent.type).toBe('agent')
    // MCP Servers sits BETWEEN Subagents and Skills.
    expect(mcp.section).toEqual({ name: 'MCP Servers', rank: 2 })
    expect(mcp.type).toBe('mcp')
    expect(skill.section).toEqual({ name: 'Skills', rank: 3 })
    expect(skill.type).toBe('skill')
    // Commands lead, then Subagents, MCP servers, skills.
    expect(completions.indexOf(goal)).toBeLessThan(completions.indexOf(agent))
    expect(completions.indexOf(agent)).toBeLessThan(completions.indexOf(mcp))
    expect(completions.indexOf(mcp)).toBeLessThan(completions.indexOf(skill))

    // Headers are real, non-selectable section elements; spacing stays in CSS.
    await until(() => document.querySelectorAll('completion-section').length === 4, 'section headers to render')
    const headers = Array.from(document.querySelectorAll<HTMLElement>('completion-section'))
    expect(headers.map((el) => el.textContent)).toEqual(['Commands', 'Subagents', 'MCP Servers', 'Skills'])
    const css = readFileSync('src/index.css', 'utf8')
    const spacingRule = css.match(/\.cm-tooltip-autocomplete completion-section:not\(:first-child\)\s*\{[^}]+\}/)?.[0]
    expect(spacingRule).toBeDefined()
    const style = document.createElement('style')
    style.textContent = spacingRule!
    document.head.appendChild(style)
    try {
      expect(getComputedStyle(headers[0]!).marginTop).not.toBe('0.5rem')
      expect(getComputedStyle(headers[1]!).marginTop).toBe('0.5rem')
      expect(getComputedStyle(headers[2]!).marginTop).toBe('0.5rem')
      expect(getComputedStyle(headers[3]!).marginTop).toBe('0.5rem')
    } finally {
      style.remove()
    }

    // The first (selected) completion is the built-in command: picking it
    // inserts the plain spelling after the typed '/'.
    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe('/goal ')
  })

  it('surfaces a subagent forced model in the row detail and hover markdown; absent = bare description', async () => {
    // AgentDescriptor.model rides both surfaces of the Subagents section —
    // the row suffix and the hover pane's markdown — and a profile without
    // the override renders exactly as before the field existed.
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-agent-model' })
    vi.mocked(listAgents).mockResolvedValue([
      { name: 'pinned', description: 'Pinned reviews', model: 'qwen3.8-27b' },
      { name: 'plain', description: 'Plain reviews' },
      { name: 'bare', description: '', model: 'qwen3.8-27b' },
    ])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([])
    listCommandsMock.mockResolvedValue([])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'pinned'),
      'agent completions to appear',
    )
    const completions = currentCompletions(view.state)
    const pinned = completions.find((c) => c.label === 'pinned') as MentionCompletion
    expect(pinned.detail).toBe('Pinned reviews — forced model: qwen3.8-27b')
    expect(pinned.mentionMarkdown).toBe('Pinned reviews — forced model: qwen3.8-27b')
    const plain = completions.find((c) => c.label === 'plain') as MentionCompletion
    expect(plain.detail).toBe('Plain reviews')
    expect(plain.mentionMarkdown).toBe('Plain reviews')
    // An empty description degrades to the bare model label (no leading " — ").
    const bare = completions.find((c) => c.label === 'bare') as MentionCompletion
    expect(bare.detail).toBe('forced model: qwen3.8-27b')
    expect(bare.mentionMarkdown).toBe('forced model: qwen3.8-27b')
  })

  it('hides the built-in goal command when a catalog entry named goal shadows the plain spelling', async () => {
    // User-command shadowing: a custom `goal` command owns the plain
    // spelling, so the built-in disappears and only the (collision-free)
    // command is offered (ADR-076/ADR-096).
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-goal-shadow-cmd' })
    vi.mocked(listAgents).mockResolvedValue([])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([])
    listCommandsMock.mockResolvedValue([
      { name: 'goal', description: 'Custom goal command', agent: '', model: '', template: 'T' },
    ])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'goal'),
      'shadowing command to appear',
    )

    const labels = currentCompletions(view.state).map((c) => c.label)
    expect(labels).toContain('goal')
    // The surviving entry is the user command, not the built-in: one entry
    // only, and its detail is the command's own description.
    expect(currentCompletions(view.state).find((c) => c.label === 'goal')!.detail).toBe('Custom goal command')

    // Agent shadowing: a project switch invalidates the caches, and an agent
    // named "goal" likewise owns the plain spelling — the built-in is gone
    // and the surviving plain 'goal' entry is the AGENT mention.
    useProjectStore.setState({
      projects: [],
      activeProjectId: 'slash-goal-shadow-agent',
    })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'goal', description: 'Goal agent' }])
    listCommandsMock.mockResolvedValue([])

    const view2 = newSlashView()
    typeAndComplete(view2, '/')
    await until(
      () => currentCompletions(view2.state).some((c) => c.label === 'goal' && c.type === 'agent'),
      'goal agent to appear',
    )
    expect(currentCompletions(view2.state).some((c) => c.label === 'goal' && c.type === 'command')).toBe(false)

    // Skill shadowing: a skill named "goal" owns the plain spelling too —
    // the built-in is hidden and the surviving plain 'goal' entry is the
    // SKILL mention.
    useProjectStore.setState({
      projects: [],
      activeProjectId: 'slash-goal-shadow-skill',
    })
    vi.mocked(listAgents).mockResolvedValue([])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'goal', description: 'Goal skill' }])

    const view3 = newSlashView()
    typeAndComplete(view3, '/')
    await until(
      () => currentCompletions(view3.state).some((c) => c.label === 'goal' && c.type === 'skill'),
      'goal skill to appear',
    )
    expect(currentCompletions(view3.state).some((c) => c.label === 'goal' && c.type === 'command')).toBe(false)

    // MCP-server shadowing: a mentionable server named "goal" (auto in the
    // active session's kind) is the last visible catalog kind — the built-in
    // is hidden and the surviving plain 'goal' entry is the MCP mention.
    useProjectStore.setState({
      projects: [],
      activeProjectId: 'slash-goal-shadow-mcp',
    })
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([{ name: 'goal', chat_mode: 'auto', code_mode: 'auto' }])

    const view4 = newSlashView()
    typeAndComplete(view4, '/')
    await until(
      () => currentCompletions(view4.state).some((c) => c.label === 'goal' && c.type === 'mcp'),
      'goal MCP server to appear',
    )
    expect(currentCompletions(view4.state).some((c) => c.label === 'goal' && c.type === 'command')).toBe(false)
  })

  it('offers the Commands section first (rank 0) and qualifies a colliding name', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-commands' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([])
    listCommandsMock.mockResolvedValue([
      { name: 'deploy', description: 'Deploy the service', agent: '', model: '', template: 'T' },
      // Collides with the code-reviewer agent: the qualified spelling is the
      // only unambiguous insert.
      { name: 'code-reviewer', description: 'Review command', agent: '', model: '', template: 'T' },
    ])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'deploy'),
      'commands to appear',
    )

    const completions = currentCompletions(view.state)
    const plain = completions.find((c) => c.label === 'deploy')!
    const colliding = completions.find((c) => c.label === '/command: code-reviewer')!
    const agent = completions.find((c) => c.label === '/agent: code-reviewer')!
    expect(plain.section).toEqual({ name: 'Commands', rank: 0 })
    expect(plain.type).toBe('command')
    expect(plain.detail).toBe('Deploy the service')
    // The colliding command is offered ONLY in its qualified spelling, and
    // the colliding agent is qualified against the command catalog too.
    expect(colliding.type).toBe('command')
    expect(colliding.section).toEqual({ name: 'Commands', rank: 0 })
    expect(agent.section).toEqual({ name: 'Subagents', rank: 1 })

    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe('/deploy ')
    // Restore the shared mock: clearAllMocks keeps implementations, so a
    // leaking non-empty command catalog would hijack the neighboring
    // fixtures (the per-fixture-override convention).
    listCommandsMock.mockResolvedValue([])
  })

  it('renders command rows with the command-item class, never the file fallback', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-command-item' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([])
    listCommandsMock.mockResolvedValue([
      { name: 'deploy', description: 'Deploy the service', agent: '', model: '', template: 'T' },
    ])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'deploy'),
      'commands to appear',
    )
    // optionClass lands on the rendered tooltip li.
    await until(() => document.querySelector('li.command-item') !== null, 'command row to render')

    const commandRow = document.querySelector('li.command-item')!
    expect(commandRow.textContent).toContain('deploy')
    // The mention sibling keeps its own class — file-item stays file-only.
    expect(document.querySelector('li.agent-item')).not.toBeNull()
    expect(commandRow.className).not.toContain('file-item')

    // index.css pins the label tint for the new kind (token-based, sibling style).
    const css = readFileSync('src/index.css', 'utf8')
    const rule = css.match(/\.cm-tooltip-autocomplete li\.command-item \.cm-completionLabel\s*\{[^}]+\}/)?.[0]
    expect(rule).toBeDefined()
    expect(rule).toContain('var(--color-warning)')

    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe('/deploy ')
    // Per-fixture-override convention (see the sibling test above).
    listCommandsMock.mockResolvedValue([])
  })

  it('offers auto+manual servers and hides disabled ones for the ACTIVE session kind (chat)', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-mcp-modes-chat' })
    activateSession('sess-chat', NO_PROJECT_ID)
    vi.mocked(listAgents).mockResolvedValue([])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([
      { name: 'auto-srv', chat_mode: 'auto', code_mode: 'auto' },
      { name: 'manual-srv', chat_mode: 'manual', code_mode: 'auto' },
      { name: 'chat-off-srv', chat_mode: 'disabled', code_mode: 'auto' },
      { name: 'off-srv', chat_mode: 'disabled', code_mode: 'disabled' },
    ])

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'manual-srv'),
      'mentionable MCP servers to appear',
    )

    const labels = currentCompletions(view.state).map((c) => c.label)
    // auto and manual are both offered…
    expect(labels).toContain('auto-srv')
    expect(labels).toContain('manual-srv')
    // …disabled-for-CHAT is hidden even though code keeps it…
    expect(labels).not.toContain('chat-off-srv')
    // …and the inert both-disabled combination never is.
    expect(labels).not.toContain('off-srv')

    // The mention-to-enable hint keys on the ACTIVE context's column.
    const manual = currentCompletions(view.state).find((c) => c.label === 'manual-srv')!
    expect(manual.detail).toContain('mention')
    const auto = currentCompletions(view.state).find((c) => c.label === 'auto-srv')!
    expect(auto.detail).not.toContain('mention')
  })

  it('flips the offered MCP set when the active session switches kind (chat ↔ code)', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-mcp-modes-code' })
    activateSession('sess-code', 'proj-1')
    vi.mocked(listAgents).mockResolvedValue([])
    vi.mocked(listSkills).mockResolvedValue([])
    getMCPMentionableServersMock.mockResolvedValue([
      { name: 'manual-srv', chat_mode: 'manual', code_mode: 'auto' },
      { name: 'chat-only', chat_mode: 'auto', code_mode: 'disabled' },
    ])

    const view = newSlashView()

    // CODE session: the code column decides — chat-only is disabled there.
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'manual-srv'),
      'code-kind completions to appear',
    )
    expect(currentCompletions(view.state).map((c) => c.label)).not.toContain('chat-only')
    // manual-in-chat reads as auto here — no mention hint.
    expect(currentCompletions(view.state).find((c) => c.label === 'manual-srv')!.detail).not.toContain('mention')

    // Switching to a CHAT session flips the filter on the next trigger.
    activateSession('sess-chat', NO_PROJECT_ID)
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: '/' } })
    startCompletion(view)
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'chat-only'),
      'chat-kind completions after the session switch',
    )
    const labels = currentCompletions(view.state).map((c) => c.label)
    expect(labels).toContain('chat-only')
    expect(labels).toContain('manual-srv')
    // And the manual hint follows the now-active chat column.
    expect(currentCompletions(view.state).find((c) => c.label === 'manual-srv')!.detail).toContain('mention')
  })

  it('hides skills and subagents disabled for the active session kind (capabilities section)', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-skill-modes' })
    activateSession('sess-chat', NO_PROJECT_ID)
    vi.mocked(listAgents).mockResolvedValue([
      { name: 'chat-agent', description: 'Chat agent' },
      { name: 'code-agent', description: 'Code agent' },
      { name: 'manual-agent', description: 'Manual agent' },
    ])
    vi.mocked(listSkills).mockResolvedValue([
      { name: 'commit', description: 'Commit helper' },
      { name: 'review-pr', description: 'Reviews a PR' },
    ])
    getCapabilityModesMock.mockResolvedValue({
      skills: {
        commit: { chat_mode: 'auto', code_mode: 'auto' },
        'review-pr': { chat_mode: 'disabled', code_mode: 'auto' },
      },
      agents: {
        'chat-agent': { chat_mode: 'manual', code_mode: 'auto' },
        'code-agent': { chat_mode: 'disabled', code_mode: 'auto' },
        // manual stays mentionable — the mention flow is how it activates.
        'manual-agent': { chat_mode: 'manual', code_mode: 'auto' },
      },
      mcp: {},
    })

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'chat-agent'),
      'kind-visible agents to appear',
    )

    const labels = currentCompletions(view.state).map((c) => c.label)
    // Chat session: chat-auto + chat-manual visible, chat-disabled hidden…
    expect(labels).toEqual(expect.arrayContaining(['commit', 'chat-agent', 'manual-agent']))
    expect(labels).not.toContain('review-pr')
    expect(labels).not.toContain('code-agent')
  })

  it('keeps everything offered when the capabilities fetch fails (fail open, logged once)', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-caps-fail' })
    activateSession('sess-code', 'proj-1')
    vi.mocked(listAgents).mockResolvedValue([{ name: 'reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'commit', description: 'Commit helper' }])
    getCapabilityModesMock.mockRejectedValue(new Error('caps rpc down'))
    vi.mocked(logger.warn).mockClear()

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'reviewer'),
      'unfiltered catalogs after a capabilities failure',
    )

    // A failed capabilities RPC degrades to NO filtering — a transient error
    // must never silently hide whole catalogs.
    const labels = currentCompletions(view.state).map((c) => c.label)
    expect(labels).toContain('reviewer')
    expect(labels).toContain('commit')
    // The expected diagnostic is intercepted at its source with an assertion.
    expect(logger.warn).toHaveBeenCalledExactlyOnceWith(
      'completion: GetCapabilityModes failed; offering all skills/agents',
      expect.any(Error),
    )
    expect(logger.error).not.toHaveBeenCalled()
  })

  it('does not serve the stale capabilities cache after a failed refetch and retries the next trigger', async () => {
    // Phase 1 — a successful fetch populates the cache: 'reviewer' is
    // disabled for chat and must be hidden.
    useProjectStore.setState({ projects: [], activeProjectId: 'caps-stale-a' })
    activateSession('sess-chat', NO_PROJECT_ID)
    vi.mocked(listAgents).mockResolvedValue([{ name: 'reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'commit', description: 'Commit helper' }])
    getMCPMentionableServersMock.mockResolvedValue([])
    getCapabilityModesMock.mockResolvedValue({
      skills: {},
      agents: { reviewer: { chat_mode: 'disabled', code_mode: 'auto' } },
      mcp: {},
    })

    const view = newSlashView()
    typeAndComplete(view, '/')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === 'commit'),
      'first successful fetch to populate the cache',
    )
    expect(currentCompletions(view.state).map((c) => c.label)).not.toContain('reviewer')

    // Phase 2 — a context transition invalidates the cache and the refetch
    // FAILS. Serving the stale cache would keep 'reviewer' hidden in the NEW
    // context; the failure must degrade to null — everything offered.
    useProjectStore.setState({ projects: [], activeProjectId: 'caps-stale-b' })
    getCapabilityModesMock.mockRejectedValue(new Error('caps rpc down'))
    vi.mocked(logger.warn).mockClear()
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: '/' } })
    startCompletion(view)
    await until(() => getCapabilityModesMock.mock.calls.length >= 2, 'failed refetch to happen')
    await settledCompletion(view)
    const failLabels = currentCompletions(view.state).map((c) => c.label)
    expect(failLabels).toContain('reviewer')
    expect(failLabels).toContain('commit')
    expect(logger.warn).toHaveBeenCalledExactlyOnceWith(
      'completion: GetCapabilityModes failed; offering all skills/agents',
      expect.any(Error),
    )

    // Phase 3 — capsLoaded stayed false, so the next trigger RETRIES the
    // fetch instead of replaying the failure or a stale snapshot; the fresh
    // modes are applied (a different name is now hidden).
    getCapabilityModesMock.mockResolvedValue({
      skills: { commit: { chat_mode: 'disabled', code_mode: 'auto' } },
      agents: {},
      mcp: {},
    })
    view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: '/' } })
    startCompletion(view)
    await until(() => getCapabilityModesMock.mock.calls.length >= 3, 'retry after the failed refetch')
    await settledCompletion(view)
    expect(getCapabilityModesMock).toHaveBeenCalledTimes(3)
    const retryLabels = currentCompletions(view.state).map((c) => c.label)
    expect(retryLabels).toContain('reviewer')
    expect(retryLabels).not.toContain('commit')
  })

  it('offers the /mcp: qualified spelling for a name colliding with a skill and inserts it', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-mcp-collision' })
    vi.mocked(listAgents).mockResolvedValue([])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'context7', description: 'Context7 skill' }])
    getMCPMentionableServersMock.mockResolvedValue([{ name: 'context7', chat_mode: 'auto', code_mode: 'auto' }])

    const view = newSlashView()
    typeAndComplete(view, '/con')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === '/mcp: context7'),
      'qualified MCP collision option',
    )
    const completions = currentCompletions(view.state)
    expect(completions.some((c) => c.label === '/skill: context7')).toBe(true)
    // Under a collision the plain spelling is never offered.
    expect(completions.some((c) => c.label === 'context7')).toBe(false)

    // The MCP option precedes the skill option in the combined list (MCP
    // Servers section sits between Subagents and Skills), so accepting the
    // selected (first) entry inserts the MCP-qualified spaced form.
    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe('/mcp: context7 ')
  })

  it('offers both qualified spellings for a colliding agent/skill name and inserts the qualified form', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-collision' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'review', description: 'Agent review' }])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'review', description: 'Skill review' }])
    getMCPMentionableServersMock.mockResolvedValue([])

    const view = newSlashView()
    typeAndComplete(view, '/rev')
    await until(
      () => currentCompletions(view.state).some((c) => c.label === '/agent: review'),
      'qualified collision options',
    )
    const completions = currentCompletions(view.state)
    expect(completions.some((c) => c.label === '/skill: review')).toBe(true)
    // Under a collision the plain spelling is never offered.
    expect(completions.some((c) => c.label === 'review')).toBe(false)

    // Accepting the (first) agent entry inserts the qualified spaced form.
    await vi.advanceTimersByTimeAsync(100)
    acceptCompletion(view)
    expect(view.state.doc.toString()).toBe('/agent: review ')
  })

  it('never triggers any completion for # — the removed trigger', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-hash-inert' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([{ name: 'commit', description: 'Commit helper' }])
    getMCPMentionableServersMock.mockResolvedValue([{ name: 'context7', chat_mode: 'auto', code_mode: 'auto' }])

    const view = newSlashView()
    typeAndComplete(view, '#co')
    await settledCompletion(view)
    expect(currentCompletions(view.state)).toEqual([])
    // `#` must not even reach the catalog fetches.
    expect(vi.mocked(listAgents)).not.toHaveBeenCalled()
    expect(vi.mocked(listSkills)).not.toHaveBeenCalled()
    expect(getMCPMentionableServersMock).not.toHaveBeenCalled()
  })

  it('filters all three catalogs by the query in one list', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'slash-filter' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    vi.mocked(listSkills).mockResolvedValue([
      { name: 'commit', description: 'Commit helper' },
      { name: 'review-pr', description: 'Reviews a PR' },
    ])
    getMCPMentionableServersMock.mockResolvedValue([
      { name: 'review-mcp', chat_mode: 'manual', code_mode: 'auto' },
      { name: 'zeta-mcp', chat_mode: 'auto', code_mode: 'auto' },
    ])

    const view = newSlashView()
    typeAndComplete(view, '/rev')
    await until(
      () => currentCompletions(view.state).length > 0,
      'query-filtered completions',
    )
    const labels = currentCompletions(view.state).map((c) => c.label)
    // Matches from ALL three sections appear together (agent + mcp + skill)…
    expect(labels).toContain('code-reviewer')
    expect(labels).toContain('review-mcp')
    expect(labels).toContain('review-pr')
    // …and non-matching entries are filtered out.
    expect(labels).not.toContain('commit')
    expect(labels).not.toContain('zeta-mcp')
  })
})

// ─────────────────────────────────────────────────────────────────────────────
// Popup chrome. Both the /-mention and @-file lists render through the single
// `.cm-tooltip-autocomplete` tooltip. Its CONTESTED surface (container skin,
// list font/size/max-height, row colors, hover, matched-text and detail) lives
// in cmChatTheme.ts: @codemirror/autocomplete's baseTheme beats any global
// index.css rule there (see the theme comment and test/cmTooltipCascade.test.ts).
// index.css keeps only the uncontested accents — the markdown-pane host, the
// custom scrollbar look, and the item labels.
// ─────────────────────────────────────────────────────────────────────────────
describe('cmChatAutocomplete popup chrome', () => {
  const chromeViews: { view: EditorView; host: HTMLElement }[] = []

  afterEach(() => {
    for (const { view, host } of chromeViews) {
      view.destroy()
      host.remove()
    }
    chromeViews.length = 0
    vi.clearAllMocks()
    // Store transitions fire the completion caches' invalidation
    // subscriptions, so per-test project ids (set below) keep every test on
    // fresh catalog fixtures.
    useFileTreeStore.setState({ rootPath: '' })
    useProjectStore.setState({ projects: null, activeProjectId: null })
    useSessionStore.setState({ sessions: null, activeSessionId: null })
  })

  function readIndexCss(): string {
    return readFileSync('src/index.css', 'utf8')
  }

  /** The theme text — the home of the contested tooltip surface rules. */
  function readTheme(): string {
    return readFileSync('src/lib/cmChatTheme.ts', 'utf8')
  }

  it('renders completion descriptions upright — the theme entry out-ranks the base theme italic', async () => {
    useProjectStore.setState({ projects: [], activeProjectId: 'chrome-upright-detail' })
    vi.mocked(listAgents).mockResolvedValue([{ name: 'code-reviewer', description: 'Reviews code' }])
    getMCPMentionableServersMock.mockResolvedValue([])

    const { view, host } = makeView()
    chromeViews.push({ view, host })
    typeAndComplete(view, '/')
    await until(
      () => document.querySelectorAll('.cm-completionDetail').length > 0,
      'rendered detail descriptions',
    )

    // The upright rule lives in the theme, where it ties @codemirror's base
    // theme — whose `.cm-completionDetail { font-style: italic }` is the italic
    // source — and wins on mount order. A bare index.css class selector cannot
    // out-rank that (class,class) selector.
    expect(readTheme()).toMatch(/\.cm-completionDetail':\s*\{[^}]*fontStyle:\s*'normal'/)
  })

  it('carries the shared dropdown elevation (shadow-md) in the theme and the custom scrollbar in index.css', () => {
    // shadow-md — the same elevation DropdownMenuContent and the toolbar
    // combobox portals use. The popover skin is contested → cmChatTheme.ts.
    expect(readTheme()).toMatch(
      /boxShadow:\s*'0 4px 6px -1px rgb\(0 0 0 \/ 0\.1\), 0 2px 4px -2px rgb\(0 0 0 \/ 0\.1\)'/,
    )

    // The scrollable list mirrors .custom-scrollbar (the same pattern as the
    // .cm-viewer-container / .cm-chat-container scroller precedent blocks).
    // The tooltip is CM-rendered, so the class itself cannot be applied here —
    // the webkit pseudo rules are uncontested and stay global.
    const css = readIndexCss()
    expect(css.match(/\.cm-tooltip-autocomplete ul::-webkit-scrollbar\s*\{[^}]*width:\s*8px/)).toBeTruthy()
    expect(
      css.match(
        /\.cm-tooltip-autocomplete ul::-webkit-scrollbar-thumb\s*\{[^}]*color-mix\(in srgb, var\(--color-border\) 50%, transparent\)/,
      ),
    ).toBeTruthy()
  })

  it('tints pointer-hovered rows like DropdownMenuItem while the selected row stays stronger', () => {
    // Row colors are contested → the theme. The hover tint excludes the
    // keyboard-selected row so the selection stays visually stronger.
    expect(readTheme()).toMatch(
      /\.cm-tooltip\.cm-tooltip-autocomplete > ul > li:not\(\[aria-selected\]\):hover':\s*\{\s*backgroundColor:\s*'color-mix\(in srgb, var\(--color-muted\) 50%, transparent\)'/,
    )
  })

  it('paints the truncation ellipsis in the description tint, not full-strength', () => {
    // The CM base theme paints a row's text-overflow ellipsis in the li's own
    // color, so the li carries the same 30% popover-foreground description tint
    // the text renders with — for all three description-carrying kinds. The
    // rule lives in the theme (row colors are contested).
    const theme = readTheme()
    expect(theme).toMatch(
      /'\.cm-tooltip\.cm-tooltip-autocomplete > ul > li\.agent-item':\s*\{\s*color:\s*'color-mix\(in srgb, var\(--color-popover-foreground\) 30%, transparent\)'/,
    )
    expect(theme).toMatch(
      /'\.cm-tooltip\.cm-tooltip-autocomplete > ul > li\.skill-item':\s*\{\s*color:\s*'color-mix\(in srgb, var\(--color-popover-foreground\) 30%, transparent\)'/,
    )
    expect(theme).toMatch(
      /'\.cm-tooltip\.cm-tooltip-autocomplete > ul > li\.mcp-item':\s*\{\s*color:\s*'color-mix\(in srgb, var\(--color-popover-foreground\) 30%, transparent\)'/,
    )

    // The detail now inherits the li tint, so the per-detail opacity rules
    // must be gone — opacity would stack 30% on top of the 30% color.
    expect(readIndexCss().match(/li\.(?:agent|skill|mcp)-item \.cm-completionDetail\s*\{[^}]*opacity/)).toBeNull()

    // Labels re-pin full strength in their KIND's color so only the ellipsis
    // (and detail) dim.
    const css = readIndexCss()
    const skillLabel = css.match(/\.cm-tooltip-autocomplete li\.skill-item \.cm-completionLabel\s*\{[^}]+\}/)?.[0]
    expect(skillLabel).toContain('color: var(--color-success)')
    const agentLabel = css.match(/\.cm-tooltip-autocomplete li\.agent-item \.cm-completionLabel\s*\{[^}]+\}/)?.[0]
    expect(agentLabel).toContain('color: var(--color-highlight)')
    const mcpLabel = css.match(/\.cm-tooltip-autocomplete li\.mcp-item \.cm-completionLabel\s*\{[^}]+\}/)?.[0]
    expect(mcpLabel).toContain('color: var(--color-info)')
  })

  it('renders bold-caps section headers on a muted band, and upright item labels', () => {
    // The section-header chrome is contested with the CM base theme (which
    // paints the header as a dim `list-item` with a silver bottom rule), so it
    // lives in the theme like the rest of the popover skin.
    const header = readTheme().match(
      /'\.cm-tooltip\.cm-tooltip-autocomplete > ul > completion-section':\s*\{[^}]+\}/,
    )?.[0]
    expect(header).toBeDefined()
    expect(header).toContain("fontWeight: '600'")
    expect(header).toContain("textTransform: 'uppercase'")
    expect(header).toContain("backgroundColor: 'color-mix(in srgb, var(--color-muted) 30%, transparent)'")
    expect(header).toContain("borderBottom: 'none'")
    expect(header).toContain("opacity: '1'")

    // The item labels are NOT bold — the header alone carries the weight.
    const css = readIndexCss()
    for (const kind of ['skill', 'agent', 'mcp']) {
      const label = css.match(
        new RegExp(`\\.cm-tooltip-autocomplete li\\.${kind}-item \\.cm-completionLabel\\s*\\{[^}]+\\}`),
      )?.[0]
      expect(label).toBeDefined()
      expect(label).not.toContain('font-weight')
    }
  })

  it('opens twice as tall — both lists share the doubled max-height in the theme', () => {
    expect(readTheme()).toMatch(/maxHeight:\s*'480px'/)
  })

  it('hosts the mention markdown pane above the CM tooltip layer', () => {
    const host = readIndexCss().match(/\.cm-mention-tooltip-host\s*\{[^}]+\}/)?.[0]
    expect(host).toBeDefined()
    // The CM tooltip base theme carries z-index 500; the pane must stack on
    // top, stay fixed (body-level), and never intercept pointer events.
    expect(host).toContain('position: fixed')
    expect(host).toContain('z-index: 550')
    expect(host).toContain('pointer-events: none')
  })
})
