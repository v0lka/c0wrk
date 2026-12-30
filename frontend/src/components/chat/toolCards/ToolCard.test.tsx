// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ToolCard } from './ToolCard'
import type { DisplayItem } from '@/types/messages'
import { TooltipProvider, TOOLTIP_DELAY_MS } from '@/components/ui/tooltip'
import { SearchHighlightContext } from '@/components/chat/SearchHighlightContext'
import type { SearchRenderState } from '@/components/chat/SearchHighlightContext'
import type { SearchMatch } from '@/lib/chatSearch'
import { bookmarkKey } from '@/lib/bookmarks'
import { useSearchStore } from '@/stores/searchStore'
import { useInputModeStore } from '@/stores/inputModeStore'

// The two resolvers ToolCard wires into FileLink, plus the viewer store, are
// mocked so click tests assert which path reaches the viewer without a Wails
// runtime: read_skill_resource goes through the backend RPC wrapper, the
// workspace file tools through the chat workspace root + normalizePath.
const skillsApiMock = vi.hoisted(() => ({
  resolveSkillResourcePath: vi.fn(),
}))
vi.mock('@/api/skills', () => ({
  resolveSkillResourcePath: skillsApiMock.resolveSkillResourcePath,
}))

const chatRootMock = vi.hoisted(() => ({
  resolveChatWorkspaceRoot: vi.fn(),
}))
vi.mock('@/lib/chatWorkspaceRoot', () => ({
  resolveChatWorkspaceRoot: chatRootMock.resolveChatWorkspaceRoot,
}))

const fileViewerMock = vi.hoisted(() => ({
  openFile: vi.fn(),
  openFileAtLine: vi.fn(),
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: { getState: () => fileViewerMock },
}))

type ToolItem = Extract<DisplayItem, { kind: 'tool' }>

function makeItem(overrides: Partial<ToolItem> & Pick<ToolItem, 'toolName' | 'args'>): ToolItem {
  return {
    kind: 'tool',
    id: 'tool-1',
    status: 'success',
    ...overrides,
  }
}

describe('ToolCard', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    // The Radix tooltip opens on its real delayDuration timer — drive it with
    // vitest virtual time: a real promise-delay wait is forbidden timing debt
    // (internal/testtiming TestNoNewTimingDebt).
    vi.useFakeTimers()
    // Radix tooltip positioning uses ResizeObserver, which jsdom lacks.
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    // Radix schedules post-open updates via rAF; run them synchronously.
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      cb(0)
      return 0
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    skillsApiMock.resolveSkillResourcePath.mockReset()
    chatRootMock.resolveChatWorkspaceRoot.mockReset()
    fileViewerMock.openFile.mockClear()
    fileViewerMock.openFileAtLine.mockClear()
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    // Restore real timers only after unmount: the unmount cleanup cleared any
    // pending Radix timer, so nothing fires into a dead tree.
    vi.useRealTimers()
    // The body-latch test seeds the search store + input mode; a failure
    // before its in-body reset would leak them into every later test (every
    // card here shares makeItem's id, so a leaked result would match them
    // all). The failure-safe cleanup lives HERE, not only on the success
    // path.
    useSearchStore.getState().clear()
    useInputModeStore.setState({ mode: 'chat' })
    frameQueue = []
    vi.unstubAllGlobals()
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: ToolItem) =>
    act(() => {
      root.render(<TooltipProvider><ToolCard item={item} /></TooltipProvider>)
    })

  // Chat-search header marks: the corpus 'headerTitle' field is the exact
  // text the card header renders, so with a highlight context carrying
  // matches for (bookmarkKey(item), 'headerTitle') the title lights up in
  // place. The token builder needs only the per-field match COUNT and the
  // active rank — offsets are recomputed on the displayed text.
  const searchState = (item: ToolItem, query: string, activeIndex: number, resultCount: number): SearchRenderState => ({
    query,
    caseSensitive: false,
    regex: false,
    results: Array.from({ length: resultCount }, (): SearchMatch => ({ itemKey: bookmarkKey(item), fieldId: 'headerTitle', start: 0, end: 3 })),
    activeIndex,
  })

  const renderWithSearch = (item: ToolItem, state: SearchRenderState) =>
    act(() => {
      root.render(
        <SearchHighlightContext.Provider value={state}>
          <TooltipProvider><ToolCard item={item} /></TooltipProvider>
        </SearchHighlightContext.Provider>,
      )
    })

  const badges = () => Array.from(container.querySelectorAll('span'))
    .filter(el => {
      const t = el.textContent ?? ''
      return t === 'cached' || t === 'batched' || t === 'MCP' || t.startsWith('MCP: ')
    })

  const mcpBadge = () => badges().find(el => (el.textContent ?? '').startsWith('MCP'))

  it('shows the real file name (not the tool name) for batched sub-calls', () => {
    render(makeItem({
      toolName: 'read_file (batched)',
      args: '{"path":"/repo/frontend/src/components/chat/toolCards/ToolCard.tsx"}',
      parsedArgs: { path: '/repo/frontend/src/components/chat/toolCards/ToolCard.tsx' },
      result: 'file content',
    }))
    expect(container.textContent).toContain('Read: ')
    expect(container.textContent).toContain('ToolCard.tsx')
    // The bare tool name must no longer stand in for the file name.
    expect(container.textContent).not.toContain('Read: read_file')
    // The batched banner is rendered and non-shrinkable so it stays visible
    // next to a truncated title.
    const badge = badges().find(el => el.textContent === 'batched')
    expect(badge).toBeDefined()
    expect(badge!.className).toContain('shrink-0')
    expect(badge!.className).toContain('whitespace-nowrap')
  })

  it('shows the real file name and fragment window for cached reads with merged args', () => {
    render(makeItem({
      toolName: 'read_file (cached)',
      args: '{"path":"/repo/core/orchestrator.go","hash":"ab12","start_line":501,"num_lines":100}',
      parsedArgs: { path: '/repo/core/orchestrator.go', hash: 'ab12', start_line: 501, num_lines: 100 },
      result: '[Lines 501-600 of 2000 from cached read_file result | hash: ab12]\npackage main',
    }))
    // Title carries the file name + the fragment's start line, not the tool name.
    expect(container.textContent).toContain('orchestrator.go L501')
    expect(container.textContent).not.toContain('Read: read_file')
    // Cached banner + fragment range note, both non-shrinkable.
    const badge = badges().find(el => el.textContent === 'cached')
    expect(badge).toBeDefined()
    expect(badge!.className).toContain('shrink-0')
    const range = Array.from(container.querySelectorAll('span'))
      .find(el => (el.textContent ?? '').startsWith('fragment: lines'))
    expect(range).toBeDefined()
    expect(range!.className).toContain('shrink-0')
    expect(range!.className).toContain('whitespace-nowrap')
    expect(range!.textContent).toContain('lines 501–600 of 2000')
  })

  it('shows the URL for a cached web_fetch', () => {
    render(makeItem({
      toolName: 'web_fetch (cached)',
      args: '{"url":"https://example.com/docs/api"}',
      parsedArgs: { url: 'https://example.com/docs/api' },
      result: '<html>docs</html>',
    }))
    expect(container.textContent).toContain('Fetched: ')
    expect(container.textContent).toContain('https://example.com/docs/api')
    expect(container.textContent).not.toContain('Fetched: web_fetch')
    expect(badges().find(el => el.textContent === 'cached')).toBeDefined()
  })

  it('renders a file link for cached file tools when the merged args carry a path', () => {
    render(makeItem({
      toolName: 'read_file (cached)',
      args: '{"path":"/repo/main.go","hash":"cd34","start_line":10,"num_lines":5}',
      parsedArgs: { path: '/repo/main.go', hash: 'cd34', start_line: 10, num_lines: 5 },
      result: '[Lines 10-14 of 40 from cached read_file result | hash: cd34]\nfunc main() {}',
    }))
    const link = container.querySelector('span[role="button"]')
    expect(link).not.toBeNull()
    expect(link!.textContent).toContain('main.go L10')
  })

  it('degrades to the generic placeholder for pre-rewrite cached calls (hash-only args)', () => {
    render(makeItem({
      toolName: 'read_file (cached)',
      args: '{"hash":"ab12"}',
      parsedArgs: { hash: 'ab12' },
      result: '[Lines 1-5 of 10 from cached read_file result | hash: ab12]\ncontent',
    }))
    // Old sessions recorded before the backend rewrite keep hash-only args;
    // the card falls back to the extractor placeholder, still with its badge.
    expect(container.textContent).toContain('Read: file')
    expect(badges().find(el => el.textContent === 'cached')).toBeDefined()
    // No file link is possible without a path.
    expect(container.querySelector('span[role="button"]')).toBeNull()
  })

  it('keeps plain (unsuffixed) cards unchanged', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"/repo/plain.ts"}',
      parsedArgs: { path: '/repo/plain.ts' },
      result: 'content',
    }))
    expect(container.textContent).toContain('plain.ts')
    expect(badges()).toHaveLength(0)
  })

  it('names the MCP server on the badge for a bare server source', () => {
    render(makeItem({
      toolName: 'search_issues',
      args: '{"query":"badge"}',
      parsedArgs: { query: 'badge' },
      result: '{"ok":true}',
      source: 'github',
    }))
    const badge = mcpBadge()
    expect(badge).toBeDefined()
    expect(badge!.textContent).toBe('MCP: github')
  })

  it('normalizes the mcp: source prefix to the bare server name', () => {
    render(makeItem({
      toolName: 'search_issues',
      args: '{"query":"badge"}',
      parsedArgs: { query: 'badge' },
      result: '{"ok":true}',
      source: 'mcp:github',
    }))
    const badge = mcpBadge()
    expect(badge).toBeDefined()
    expect(badge!.textContent).toBe('MCP: github')
  })

  it('renders no MCP badge for core and undefined sources', () => {
    render(makeItem({
      toolName: 'search_issues',
      args: '{"query":"badge"}',
      parsedArgs: { query: 'badge' },
      result: '{"ok":true}',
      source: 'core',
    }))
    expect(mcpBadge()).toBeUndefined()

    render(makeItem({
      toolName: 'search_issues',
      args: '{"query":"badge"}',
      parsedArgs: { query: 'badge' },
      result: '{"ok":true}',
    }))
    expect(mcpBadge()).toBeUndefined()
  })

  it('renders an error card collapsed by default (no auto-open on remount)', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"/repo/error.ts"}',
      parsedArgs: { path: '/repo/error.ts' },
      result: 'ERROR_BODY_MARKER',
      status: 'error',
    }))
    // A failed card must not force its body open — on session switch / reload
    // the card remounts and defaultOpen would otherwise expand every error.
    // Radix keeps the content mounted and toggles data-state, so assert on it.
    const state = () =>
      container.querySelector('[data-slot="collapsible-content"]')?.getAttribute('data-state')
    expect(state()).toBe('closed')
    const trigger = container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement
    act(() => {
      trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(state()).toBe('open')
  })

  // --- Tool-call link resolution: every path opens against its true base ---

  const clickLink = async (el: HTMLElement) => {
    await act(async () => {
      el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      // Flush the resolver's promise chain before leaving act().
      await Promise.resolve()
    })
  }

  it('opens a read_skill_resource path from the skill catalog via the backend RPC', async () => {
    skillsApiMock.resolveSkillResourcePath.mockResolvedValue(
      '/home/u/.c0wrk/.agents/skills/vibespec-explore/references/roadmap-format.md',
    )
    render(makeItem({
      toolName: 'read_skill_resource',
      args: '{"skill":"vibespec-explore","path":"references/roadmap-format.md"}',
      parsedArgs: { skill: 'vibespec-explore', path: 'references/roadmap-format.md' },
      result: 'roadmap template body',
    }))
    expect(container.textContent).toContain('Read: roadmap-format.md')
    const link = container.querySelector('span[role="button"]') as HTMLElement
    await clickLink(link)
    // The RPC wrapper was called with the skill name and the raw relative
    // path; the RESOLVED absolute path is what opens in the viewer.
    expect(skillsApiMock.resolveSkillResourcePath).toHaveBeenCalledWith(
      'vibespec-explore', 'references/roadmap-format.md',
    )
    expect(fileViewerMock.openFile).toHaveBeenCalledTimes(1)
    expect(fileViewerMock.openFile).toHaveBeenCalledWith(
      '/home/u/.c0wrk/.agents/skills/vibespec-explore/references/roadmap-format.md',
    )
    // The skill catalog — not the workspace — is the base for this tool: the
    // workspace resolver must stay untouched.
    expect(chatRootMock.resolveChatWorkspaceRoot).not.toHaveBeenCalled()
  })

  it('renders a read_skill_resource path as plain text when the RPC fails', async () => {
    skillsApiMock.resolveSkillResourcePath.mockResolvedValue(null)
    render(makeItem({
      toolName: 'read_skill_resource',
      args: '{"skill":"gone-skill","path":"references/api.md"}',
      parsedArgs: { skill: 'gone-skill', path: 'references/api.md' },
      result: 'skill "gone-skill" not found',
    }))
    const link = container.querySelector('span[role="button"]') as HTMLElement
    await clickLink(link)
    // Failed resolution: no navigation, the link degrades to plain text.
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
    expect(container.querySelector('span[role="button"]')).toBeNull()
    expect(container.textContent).toContain('Read: api.md')
  })

  it('resolves a relative read_file arg against the workspace root', async () => {
    chatRootMock.resolveChatWorkspaceRoot.mockResolvedValue('/home/u/proj')
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"src/main.ts"}',
      parsedArgs: { path: 'src/main.ts' },
      result: 'export {}',
    }))
    const link = container.querySelector('span[role="button"]') as HTMLElement
    await clickLink(link)
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/home/u/proj/src/main.ts')
    expect(skillsApiMock.resolveSkillResourcePath).not.toHaveBeenCalled()
  })

  it('passes absolute and drive paths through without distortion', async () => {
    chatRootMock.resolveChatWorkspaceRoot.mockResolvedValue('/home/u/proj')
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"/repo/abs.ts"}',
      parsedArgs: { path: '/repo/abs.ts' },
      result: 'content',
    }))
    await clickLink(container.querySelector('span[role="button"]') as HTMLElement)
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/abs.ts')

    fileViewerMock.openFile.mockClear()
    render(makeItem({
      toolName: 'edit_file',
      args: '{"path":"C:\\\\ws\\\\doc.md"}',
      parsedArgs: { path: 'C:\\ws\\doc.md' },
      result: 'ok',
    }))
    await clickLink(container.querySelector('span[role="button"]') as HTMLElement)
    // Drive-absolute form is preserved (canonical forward-slash form), never
    // joined with the POSIX workspace root.
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('C:/ws/doc.md')
  })

  it('opens the raw path unchanged when no workspace root is available', async () => {
    chatRootMock.resolveChatWorkspaceRoot.mockResolvedValue(null)
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"src/main.ts"}',
      parsedArgs: { path: 'src/main.ts' },
      result: 'content',
    }))
    const link = container.querySelector('span[role="button"]') as HTMLElement
    await clickLink(link)
    // Transient no-root state (No Project): the historical behavior — the raw
    // arg opens as-is rather than the link degrading to text.
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('src/main.ts')
    expect(container.querySelector('span[role="button"]')).not.toBeNull()
  })

  // ADR-137: the error glyph distinguishes an invalid call (rejected before
  // the tool ran — fix the arguments) from an execution failure (the red X).
  const statusGlyph = () => container.querySelector('.lucide-circle-alert, .lucide-x')

  it('renders the AlertCircle glyph for an invalid_call error', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"x"}',
      parsedArgs: { path: 'x' },
      result: 'input for "read_file" is invalid: missing path',
      status: 'error',
      errorKind: 'invalid_call',
    }))
    const glyph = statusGlyph()
    expect(glyph).not.toBeNull()
    expect(glyph!.classList.contains('lucide-circle-alert')).toBe(true)
    expect(glyph!.getAttribute('aria-label')).toBe('Invalid tool call — fix the arguments')
    expect(glyph!.getAttribute('class')).toContain('text-destructive')
    expect(glyph!.classList.contains('lucide-x')).toBe(false)
  })

  it('keeps the red X for an execution-class error (no errorKind)', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"/repo/missing.ts"}',
      parsedArgs: { path: '/repo/missing.ts' },
      result: 'open /repo/missing.ts: no such file or directory',
      status: 'error',
    }))
    const glyph = statusGlyph()
    expect(glyph).not.toBeNull()
    expect(glyph!.classList.contains('lucide-x')).toBe(true)
    expect(glyph!.getAttribute('class')).toContain('text-destructive')
    expect(container.querySelector('.lucide-circle-alert')).toBeNull()
  })

  it('ignores errorKind on a non-error status (the success check wins)', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"x"}',
      parsedArgs: { path: 'x' },
      result: 'file content',
      status: 'success',
      errorKind: 'invalid_call',
    }))
    expect(container.querySelector('.lucide-check')).not.toBeNull()
    expect(container.querySelector('.lucide-circle-alert')).toBeNull()
    expect(container.querySelector('.lucide-x')).toBeNull()
  })

  // --- Invalid-call request spoiler (ADR-137): the card shows the model's
  // --- own arguments next to the rejection text, on every tool kind.

  const requestBlock = () => container.querySelector('[data-testid="tool-request-block"]')
  const requestButton = () => container.querySelector<HTMLButtonElement>('[data-testid="tool-request-block"] > button')

  const openCardBody = () => {
    const trigger = container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement
    act(() => {
      trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
  }

  it('renders the Request spoiler above the body for an invalid_call card', () => {
    render(makeItem({
      toolName: 'bash_exec',
      args: '{"command":"npm run build"}',
      parsedArgs: { command: 'npm run build' },
      result: 'input for "bash_exec" is invalid: missing command',
      status: 'error',
      errorKind: 'invalid_call',
    }))
    // The closed CARD unmounts its whole body area (collapsible-content is
    // empty until the trigger opens it — Radix renders no children while
    // closed), so the spoiler's own collapsed-default assert comes AFTER
    // opening the card.
    openCardBody()
    expect(requestBlock()).not.toBeNull()
    // Collapsed by default — like the card body, no auto-expansion on mount.
    expect(requestButton()!.getAttribute('aria-expanded')).toBe('false')
    // The spoiler sits ABOVE the body block (chronological: request → result).
    const bodyBlock = container.querySelector('.border-l-2')
    expect(bodyBlock).not.toBeNull()
    expect(requestBlock()!.compareDocumentPosition(bodyBlock!) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    // Expanding the spoiler shows the shared - key: value projection.
    act(() => {
      requestButton()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(requestButton()!.getAttribute('aria-expanded')).toBe('true')
    expect(container.textContent).toContain('- command: npm run build')
  })

  it('keeps no Request spoiler for an execution-class error (no errorKind)', () => {
    render(makeItem({
      toolName: 'bash_exec',
      args: '{"command":"npm run build"}',
      parsedArgs: { command: 'npm run build' },
      result: 'npm ERR! build failed',
      status: 'error',
    }))
    expect(requestBlock()).toBeNull()
  })

  it('ignores a stray errorKind on a success card (the success check wins)', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"x"}',
      parsedArgs: { path: 'x' },
      result: 'file content',
      status: 'success',
      errorKind: 'invalid_call',
    }))
    expect(requestBlock()).toBeNull()
  })

  it('renders the Request spoiler under a body-less compact card', () => {
    render(makeItem({
      toolName: 'delete_file',
      // A wrong-TYPE path: non-empty args project to real lines, so the
      // spoiler has something to show ({} would project to nothing and
      // render no block at all — the empty-projection rule).
      args: '{"path":123}',
      parsedArgs: { path: 123 },
      result: 'input for "delete_file" is invalid: path must be a string',
      status: 'error',
      errorKind: 'invalid_call',
    }))
    // The flat row and the spoiler coexist: the single-line card otherwise
    // carries no trace of the model's request — the block is what makes the
    // call shape inspectable. No card collapsible here: the block renders
    // immediately.
    expect(container.querySelector('.flex.items-center.gap-1\\.5')).not.toBeNull()
    expect(requestBlock()).not.toBeNull()
    expect(requestButton()!.getAttribute('aria-expanded')).toBe('false')
    act(() => {
      requestButton()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(container.textContent).toContain('- path: 123')
  })

  it('renders the Request spoiler on an MCP-backed invalid_call card', () => {
    render(makeItem({
      toolName: 'create_issue',
      args: '{"title":42}',
      parsedArgs: { title: 42 },
      source: 'mcp:github',
      result: 'input for "create_issue" is invalid: title must be a string',
      status: 'error',
      errorKind: 'invalid_call',
    }))
    openCardBody()
    expect(requestBlock()).not.toBeNull()
    act(() => {
      requestButton()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(container.textContent).toContain('- title: 42')
  })

  // ADR-136: the wait tools carry a collapsible result body. The still-running
  // listing a timed-out wait_for_all returns is a NON-error, so without the
  // body it would render exactly like a wait where every delegation settled.
  it('gives wait_for_all a collapsed result body that expands to the still-running listing', () => {
    const stillRunning = 'Still running after 120s: del_2 (running). Call wait_for_all again to keep waiting, or cancel_delegation to stop a delegation that is no longer wanted.'
    render(makeItem({
      toolName: 'wait_for_all',
      args: '{"delegates":["del_1","del_2"]}',
      parsedArgs: { delegates: ['del_1', 'del_2'] },
      result: stillRunning,
      status: 'success',
    }))
    expect(container.textContent).toContain('Waiting for: del_1, del_2')
    const state = () =>
      container.querySelector('[data-slot="collapsible-content"]')?.getAttribute('data-state')
    expect(state()).toBe('closed')
    const trigger = container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement
    act(() => {
      trigger.dispatchEvent(new MouseEvent('click', { bubbles: true }))
    })
    expect(state()).toBe('open')
    expect(container.textContent).toContain('Still running after 120s: del_2 (running)')
  })

  // --- shell cards (bash_exec / posh_exec): overflow-gated command tooltip ---

  // Floating-ui's updatePositionStrategy="always" (the card tooltip) drives a
  // requestAnimationFrame LOOP while a tooltip is open; the file-wide
  // synchronous rAF stub above would recurse into it forever. The tooltip
  // tests swap in a bounded frame queue and flush a few rounds per hover.
  let frameQueue: Array<FrameRequestCallback> = []
  const queueFramesStub = (cb: FrameRequestCallback): number => {
    frameQueue.push(cb)
    return frameQueue.length
  }
  const flushFrames = (rounds: number): void => {
    for (let i = 0; i < rounds; i++) {
      const pending = frameQueue
      frameQueue = []
      for (const cb of pending) cb(0)
      if (frameQueue.length === 0) break
    }
  }

  /** jsdom has no layout — force every element to report horizontal overflow
   * so the mount measurement arms the title's tooltip gate. */
  const forceOverflow = (): (() => void) => {
    const scrollDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'scrollWidth')!
    const clientDesc = Object.getOwnPropertyDescriptor(Element.prototype, 'clientWidth')!
    Object.defineProperty(Element.prototype, 'scrollWidth', { configurable: true, get: () => 400 })
    Object.defineProperty(Element.prototype, 'clientWidth', { configurable: true, get: () => 100 })
    return () => {
      Object.defineProperty(Element.prototype, 'scrollWidth', scrollDesc)
      Object.defineProperty(Element.prototype, 'clientWidth', clientDesc)
    }
  }

  /** Hover the card's title span long enough for its Radix tooltip to open
   * (real delay), then flush a bounded number of floating-ui frames. The
   * overflow gate is measured on mount, so the card is freshly mounted (the
   * fullText-keyed effect would not re-arm on a same-text re-render); the
   * unmount/re-mount runs OUTSIDE any async act — nesting them defers the
   * commit and leaves the container empty. */
  const hoverTitle = async (item: ToolItem) => {
    vi.stubGlobal('requestAnimationFrame', queueFramesStub)
    act(() => { root.unmount() })
    container.replaceChildren()
    root = createRoot(container)
    render(item)
    const title = container.querySelector('span[data-slot="tooltip-trigger"]') as HTMLElement
    if (!title) throw new Error('title span is not a tooltip trigger')
    await act(async () => {
      title.dispatchEvent(new PointerEvent('pointerenter', { bubbles: true, pointerType: 'mouse' }))
      title.dispatchEvent(new PointerEvent('pointermove', { bubbles: true, pointerType: 'mouse' }))
      // Virtual time: fire the Radix open timer without a real wait.
      await vi.advanceTimersByTimeAsync(TOOLTIP_DELAY_MS + 50)
      flushFrames(4)
    })
  }

  it('bash_exec: reveals the command via the custom ToolTip (highlighted bash) only on overflow', async () => {
    // Gate off (jsdom reports no overflow): plain span — no title, no trigger,
    // hovering opens nothing.
    const cmd = 'cd /tmp && ls | grep foo'
    render(makeItem({ toolName: 'bash_exec', args: JSON.stringify({ command: cmd }), parsedArgs: { command: cmd } }))
    const span = container.querySelector('span[data-slot="tooltip-trigger"]')
    expect(span).toBeNull()
    expect(container.querySelector('span[title]')).toBeNull()

    const restore = forceOverflow()
    try {
      await hoverTitle(makeItem({ toolName: 'bash_exec', args: JSON.stringify({ command: cmd }), parsedArgs: { command: cmd } }))
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      // The command renders as a markdown fenced code block, highlighted in
      // the tool's dialect (the shared Markdown pipeline's lowlight register
      // — `common` + `powershell`, see markdownConfig).
      const code = tip!.querySelector('code.language-bash')
      expect(code).not.toBeNull()
      expect(code!.textContent).toContain('cd /tmp &&')
      expect(code!.textContent).toContain('ls |')
      expect(code!.textContent).toContain('grep foo')
      // Formatted: one top-level command per line (&& split).
      expect(code!.textContent).toContain('\n')
      // Syntax-highlighted by hljs (token spans carry hljs-* classes).
      expect(tip!.querySelector('.hljs-keyword, .hljs-string, .hljs-built_in')).not.toBeNull()
    } finally {
      restore()
    }
  })

  it('posh_exec renders as a shell card and highlights the command as powershell', async () => {
    const restore = forceOverflow()
    try {
      // The command deliberately carries tokenizable PowerShell grammar
      // (keyword / built-in cmdlet / string literal) so the assertion proves
      // real highlighting, not just an unhighlighted code block.
      const cmd = "if ($x -gt 1) { Write-Host 'hello' }"
      render(makeItem({ toolName: 'posh_exec', args: JSON.stringify({ command: cmd }), parsedArgs: { command: cmd } }))
      // The registry entry gives posh_exec the shell card shape ("Executed: …")
      // instead of the generic fallback ("Used: posh_exec").
      expect(container.textContent).toContain(`Executed: ${cmd}`)
      await hoverTitle(makeItem({ toolName: 'posh_exec', args: JSON.stringify({ command: cmd }), parsedArgs: { command: cmd } }))
      const tip = document.body.querySelector('[data-slot="tooltip-content"]')
      expect(tip).not.toBeNull()
      expect(tip!.querySelector('code.language-powershell')).not.toBeNull()
      expect(tip!.querySelector('.hljs-keyword, .hljs-built_in, .hljs-string')).not.toBeNull()
    } finally {
      restore()
    }
  })

  // --- chat-search header marks ('headerTitle' corpus field) -------------------
  // A header match (`Read: SearchPanel.tsx`-style) must light up the TITLE
  // text exactly where the corpus counted it; the verb prefix, icons and
  // badges stay chrome.

  it('marks the header title in the plain (non-file) branch', () => {
    const item = makeItem({ toolName: 'bash_exec', args: '{"command":"grep -rn npm package.json"}' })
    // The ACTIVE match lives elsewhere (activeIndex -1 of 1 result): the
    // header hit renders as a plain hit.
    renderWithSearch(item, searchState(item, 'npm', -1, 1))
    const marks = container.querySelectorAll('mark[data-search-mark]')
    expect(marks).toHaveLength(1)
    expect(marks[0]!.textContent).toBe('npm')
    expect(marks[0]!.getAttribute('data-search-mark')).toBe('hit')
  })

  it('marks the ACTIVE occurrence in the header', () => {
    const item = makeItem({ toolName: 'bash_exec', args: '{"command":"grep -rn npm package.json"}' })
    renderWithSearch(item, searchState(item, 'npm', 0, 1))
    const active = container.querySelector('mark[data-search-mark="active"]')
    expect(active).not.toBeNull()
    expect(active!.textContent).toBe('npm')
  })

  it('marks the file-branch title inside the FileLink', () => {
    const item = makeItem({
      toolName: 'read_file',
      args: '{"path":"/repo/frontend/src/components/chat/SearchPanel.tsx"}',
      parsedArgs: { path: '/repo/frontend/src/components/chat/SearchPanel.tsx' },
    })
    renderWithSearch(item, searchState(item, 'tsx', 0, 1))
    const active = container.querySelector('span[role="button"] mark[data-search-mark="active"]')
    expect(active).not.toBeNull()
    expect(active!.textContent).toBe('tsx')
  })

  it('marks a compact no-body card\'s header title', () => {
    const item = makeItem({ toolName: 'declare_plan', args: '{"mode":"present","tasks":[{"id":"a"},{"id":"b"}]}' })
    renderWithSearch(item, searchState(item, 'present', -1, 1))
    const marks = container.querySelectorAll('mark[data-search-mark]')
    expect(marks).toHaveLength(1)
    expect(marks[0]!.textContent).toBe('present')
    expect(marks[0]!.getAttribute('data-search-mark')).toBe('hit')
  })

  it('renders no header marks without the highlight context (out-of-search rendering)', () => {
    render(makeItem({ toolName: 'bash_exec', args: '{"command":"grep -rn npm package.json"}' }))
    expect(container.querySelector('mark[data-search-mark]')).toBeNull()
  })

  it('the body-facing searchActive is mode-gated: a stale active match cannot latch the fold', () => {
    // The store retention-keeps the last run's results after search mode is
    // left, so this card owns the RAW active match while the panel is closed
    // (mode 'chat'). The navigation latch is GATED like every reveal latch:
    // the stale match can neither open the collapsible (the fold's content —
    // and its `pre` — stays unmounted) nor arm the body's reveal latch.
    const long = 'x'.repeat(260)
    const item = makeItem({ toolName: 'wait', args: `{"note":"${long}"}`, result: 'ok' })
    act(() => {
      useSearchStore.setState({
        results: [{ itemKey: bookmarkKey(item), fieldId: 'args', start: 0, end: 3 }],
        activeIndex: 0,
      })
      useInputModeStore.setState({ mode: 'chat' })
    })
    render(item)
    const bodyText = () => container.querySelector('pre')?.textContent ?? ''
    expect(bodyText()).toBe('')

    // Entering search mode (the panel re-runs and re-marks on entry) latches
    // the fold open and arms the body.
    act(() => {
      useInputModeStore.setState({ mode: 'search' })
    })
    expect(bodyText().endsWith('...')).toBe(false)
    expect(bodyText().length).toBeGreaterThan(220)

    // Leave the stores clean for the rest of the file (every card here
    // shares makeItem's id, so a leaked result would match them all).
    act(() => {
      useSearchStore.getState().clear()
      useInputModeStore.setState({ mode: 'chat' })
    })
  })
})
