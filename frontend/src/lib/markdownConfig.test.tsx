// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Avoid persisted localStorage stores during Markdown rendering.
vi.mock('@/stores/themeStore', () => ({
  useThemeStore: (selector: (s: { themeId: string; customThemes: { id: string; name: string; type: string }[] }) => unknown) =>
    selector({ themeId: 'default-dark', customThemes: [] }),
  selectActiveThemeType: (s: { themeId: string; customThemes: { id: string; name: string; type: string }[] }) =>
    s.themeId === 'default-light' ? 'light' : 'dark',
}))

// Mermaid is code-split in MermaidBlock — mock it so the wiring test stays
// focused on block routing, not diagram rendering.
vi.mock('mermaid', () => ({
  default: {
    initialize: vi.fn(),
    render: vi.fn().mockResolvedValue({ svg: '<svg id="d" width="10" height="10"/>' }),
  },
}))

// The viewer store is mocked so local-file link clicks assert exactly which
// path reaches the viewer; the workspace-root resolver is mocked to control
// the No-Project (null root) vs rooted scenarios.
const fileViewerMock = vi.hoisted(() => ({
  openFile: vi.fn(),
  openFileAtLine: vi.fn(),
}))
const chatRootMock = vi.hoisted(() => ({
  resolveChatWorkspaceRoot: vi.fn(),
}))
// The local-file link click path probes candidate paths for existence
// (document dir first, workspace root fallback) through the tri-state
// probePathStat; the image path resolves local srcs to data URLs. Both go
// through the workspace API — mocked so tests control each candidate's
// verdict without a Wails runtime. The image mock rejects like the real
// no-bindings environment so local-image tests keep their fall-through
// behavior.
const workspaceApiMock = vi.hoisted(() => ({
  probePathStat: vi.fn(),
  readFileAsDataURL: vi.fn().mockRejectedValue(new Error('no bindings')),
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: { getState: () => fileViewerMock },
}))
vi.mock('@/lib/chatWorkspaceRoot', () => ({
  resolveChatWorkspaceRoot: chatRootMock.resolveChatWorkspaceRoot,
}))
vi.mock('@/api/workspace', () => ({
  probePathStat: workspaceApiMock.probePathStat,
  readFileAsDataURL: workspaceApiMock.readFileAsDataURL,
}))

import { Markdown } from './markdownConfig'
import { markdownCacheKey, markdownCacheStats, resetMarkdownCache } from './markdownCache'
import { buildRehypePlugins } from './markdownPlugins'
import { buildSearchHighlightToken, rehypeSearchMark } from './rehypeSearchMark'
import rehypeSanitize from 'rehype-sanitize'
import type { PluggableList } from 'unified'

describe('Markdown mermaid block wiring', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    Object.defineProperty(container, 'clientWidth', { configurable: true, value: 500 })
  })

  function render(content: string) {
    return act(async () => {
      root.render(<Markdown content={content} />)
      // flush the async mermaid render promise
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  it('renders a fenced ```mermaid block as an interactive MermaidBlock', async () => {
    await render('```mermaid\ngraph TD\nA-->B\n```')
    const canvas = container.querySelector('.mermaid-canvas')
    expect(canvas).toBeTruthy()
    expect(canvas?.querySelector('svg')).toBeTruthy()
  })

  it('leaves normal fenced code blocks as plain <pre><code>', async () => {
    await render('```go\nfmt.Println("hi")\n```')
    const pre = container.querySelector('pre')
    expect(pre).toBeTruthy()
    // No mermaid canvas should be rendered for non-mermaid blocks.
    expect(container.querySelector('.mermaid-canvas')).toBeNull()
    expect(pre?.querySelector('code')?.className).toContain('language-go')
  })
})

describe('Markdown heading anchors', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  function render(content: string) {
    return act(async () => {
      root.render(<Markdown content={content} />)
    })
  }

  it('does not wrap headings in anchor links (dead self-referencing affordance)', async () => {
    await render('# Title\n\n## Sub Section\n')
    const h1 = container.querySelector('h1')
    const h2 = container.querySelector('h2')
    expect(h1?.textContent).toBe('Title')
    expect(h2?.textContent).toBe('Sub Section')
    // No autolink wrapper: a heading anchor points at the heading itself,
    // so the pointer cursor / underline promised a click that did nothing.
    expect(h1?.querySelector('a')).toBeNull()
    expect(h2?.querySelector('a')).toBeNull()
  })

  it('keeps rehype-slug ids so explicit #anchor links have targets', async () => {
    await render('## Sub Section\n')
    // Ids stay raw (NOT clobber-prefixed): the explicit `[jump](#sub-section)`
    // anchor asserted below resolves against exactly this value.
    expect(container.querySelector('h2')?.id).toBe('sub-section')
  })

  it('still renders explicit [#anchor](#…) links as real anchors', async () => {
    await render('[jump](#sub-section)')
    const a = container.querySelector('a')
    expect(a?.getAttribute('href')).toBe('#sub-section')
    expect(a?.textContent).toBe('jump')
  })
})

describe('Markdown local-file links', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    fileViewerMock.openFile.mockClear()
    fileViewerMock.openFileAtLine.mockClear()
    chatRootMock.resolveChatWorkspaceRoot.mockReset()
    workspaceApiMock.probePathStat.mockReset()
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    container.remove()
    document.body.replaceChildren()
  })

  function render(content: string, workspaceRoot: string | null = null, baseFilePath?: string) {
    return act(async () => {
      root.render(
        <Markdown content={content} workspaceRoot={workspaceRoot} baseFilePath={baseFilePath} />,
      )
      // Flush the async root resolution + click handler chain.
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  const link = () => container.querySelector('span[role="link"]') as HTMLElement | null

  const click = () =>
    act(async () => {
      link()!.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
      await Promise.resolve()
    })

  it('renders a drive-prefix markdown href as an inert anchor (stripped upstream)', async () => {
    await render('[doc](C:\\Doc\\f.md)')
    // react-markdown's default urlTransform clears hrefs whose scheme is not
    // in its safe list (`c` is not) — the href never reaches MarkdownLink's
    // local-file classification at all. Pre-existing sanitize boundary: the
    // link stays an inert <a>, never a viewer open and never an external
    // dispatch.
    const a = container.querySelector('p a')
    expect(a).toBeTruthy()
    expect(a!.getAttribute('href')).toBeNull()
    expect(link()).toBeNull()
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
  })

  it('opens a root-less POSIX absolute link unchanged', async () => {
    await render('[x](/abs/dir/a.ts)')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/abs/dir/a.ts')
  })

  it('keeps a root-less relative link inert (nothing to join)', async () => {
    await render('[x](rel/dir/a.ts)')
    await click()
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
  })

  it('joins a relative link with the workspace root when one exists', async () => {
    await render('[x](src/a.ts)', '/repo')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/src/a.ts')
  })

  it('never joins an absolute link onto the workspace root', async () => {
    await render('[x](/abs/dir/a.ts)', '/repo')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/abs/dir/a.ts')
  })

  it('opens a single-candidate link without an existence probe', async () => {
    // Chat links (no document base) have exactly one candidate — opening it
    // directly is the historical behavior and spends no speculative probe.
    await render('[x](src/a.ts)', '/repo')
    await click()
    expect(workspaceApiMock.probePathStat).not.toHaveBeenCalled()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/src/a.ts')
  })

  it('resolves a relative link against the containing document first', async () => {
    // Markdown's own semantics: a link inside /repo/docs/a.md resolves
    // against /repo/docs. The doc candidate exists — the probe confirms it
    // and the root fallback is never opened.
    workspaceApiMock.probePathStat.mockImplementation(async (p: string) =>
      p === '/repo/docs/b.md' ? 'exists' : 'missing')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(workspaceApiMock.probePathStat).toHaveBeenCalledWith('/repo/docs/b.md')
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/docs/b.md')
  })

  it('falls back to the workspace root when the document candidate is missing', async () => {
    // Model-authored documents sometimes use repo-root-relative hrefs; the
    // doc-relative probe misses and the workspace-root candidate wins.
    workspaceApiMock.probePathStat.mockImplementation(async (p: string) =>
      p === '/repo/b.md' ? 'exists' : 'missing')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(workspaceApiMock.probePathStat).toHaveBeenCalledWith('/repo/docs/b.md')
    expect(workspaceApiMock.probePathStat).toHaveBeenCalledWith('/repo/b.md')
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/b.md')
  })

  it('keeps the document candidate when the probe cannot tell (unknown)', async () => {
    // An "unknown" outcome (RPC failure) is NOT evidence of absence: the
    // doc-relative candidate must keep the target — never a silent fall
    // through to the workspace-root file with the same name.
    workspaceApiMock.probePathStat.mockImplementation(async (p: string) =>
      p === '/repo/docs/b.md' ? 'unknown' : 'exists')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(workspaceApiMock.probePathStat).toHaveBeenCalledWith('/repo/docs/b.md')
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/docs/b.md')
  })

  it('opens the document candidate when it exists but is unreadable', async () => {
    // The stat-based probe reports existence even for a file the viewer's
    // ReadFile refuses (too large, permission): "exists" on the doc
    // candidate beats the fallback — the click then surfaces the backend's
    // actionable error instead of silently opening another same-named file.
    workspaceApiMock.probePathStat.mockResolvedValue('exists')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/docs/b.md')
  })

  it('keeps the document candidate when only the fallback probe is unknown', async () => {
    workspaceApiMock.probePathStat.mockImplementation(async (p: string) =>
      p === '/repo/docs/b.md' ? 'missing' : 'unknown')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/docs/b.md')
  })

  it('opens the document candidate when NO candidate exists', async () => {
    // A missing link must still open something — the doc-relative candidate
    // (markdown's own semantics) whose miss surfaces in the viewer, and the
    // probe must stay silent (a failed probe is control flow, not an error).
    workspaceApiMock.probePathStat.mockResolvedValue('missing')
    await render('[guide](b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/repo/docs/b.md')
  })

  it('probes candidates in document-first order without distortion of absolutes', async () => {
    // An absolute href has a single candidate even with both bases — no
    // probe, no joining.
    await render('[x](/abs/b.md)', '/repo', '/repo/docs/a.md')
    await click()
    expect(workspaceApiMock.probePathStat).not.toHaveBeenCalled()
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/abs/b.md')
  })

  it('keeps the line anchor when resolving through the fallback', async () => {
    workspaceApiMock.probePathStat.mockImplementation(async (p: string) =>
      p === '/repo/b.md' ? 'exists' : 'missing')
    await render('[guide](b.md#L7)', '/repo', '/repo/docs/a.md')
    await click()
    expect(fileViewerMock.openFileAtLine).toHaveBeenCalledWith('/repo/b.md', 7)
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
  })
})

describe('Markdown parse cache', () => {
  beforeEach(() => {
    document.body.replaceChildren()
    resetMarkdownCache()
  })

  // Mount a fresh Markdown (a fresh mount cannot be short-circuited by memo, so
  // it exercises the cache path exactly as a re-render of an existing message
  // would).
  function renderOnce(content: string): { container: HTMLElement; unmount: () => void } {
    const div = document.createElement('div')
    document.body.appendChild(div)
    const root = createRoot(div)
    act(() => {
      root.render(<Markdown content={content} />)
    })
    return { container: div, unmount: () => act(() => root.unmount()) }
  }

  it('parses each distinct content once and serves repeats from the cache', () => {
    const first = renderOnce('# Cache me')
    // The cached node still resolves to correct DOM.
    expect(first.container.querySelector('h1')?.textContent).toBe('Cache me')
    first.unmount()
    expect(markdownCacheStats()).toMatchObject({ misses: 1, hits: 0 })

    const second = renderOnce('# Cache me')
    expect(second.container.querySelector('h1')?.textContent).toBe('Cache me')
    second.unmount()
    // The repeat re-used the parsed node — no second parse.
    expect(markdownCacheStats()).toMatchObject({ misses: 1, hits: 1 })

    const third = renderOnce('# Different')
    third.unmount()
    expect(markdownCacheStats().misses).toBe(2)
  })

  it('bounds the cache with LRU eviction', () => {
    for (let i = 0; i < 205; i++) {
      renderOnce(`# doc ${i}`).unmount()
    }
    const stats = markdownCacheStats()
    expect(stats.misses).toBe(205)
    expect(stats.size).toBeLessThanOrEqual(200)
  })
})

describe('Markdown remote image gating', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    document.body.replaceChildren()
  })

  function render(content: string) {
    return act(async () => {
      root.render(<Markdown content={content} />)
      await Promise.resolve()
      await Promise.resolve()
    })
  }

  it('renders a remote http(s) image as a blocked placeholder, never an auto-fetched <img>', async () => {
    await render('![tracking](https://evil.example/pixel.png?t=1)')
    // The webview must not issue a GET for the model-authored URL: no <img>
    // exists until the user explicitly loads it.
    expect(container.querySelector('img')).toBeNull()
    const gate = container.querySelector('[data-testid="markdown-image-blocked"]')
    expect(gate).toBeTruthy()
    expect(gate!.textContent).toContain('https://evil.example/pixel.png?t=1')
    expect(gate!.querySelector('[data-testid="markdown-image-load"]')).toBeTruthy()
  })

  it('loads the remote image only after the explicit user click', async () => {
    await render('![photo](https://images.example/photo.png)')
    const load = container.querySelector('[data-testid="markdown-image-load"]') as HTMLElement
    await act(async () => {
      load.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      await Promise.resolve()
    })
    const img = container.querySelector('img')
    expect(img).toBeTruthy()
    expect(img!.getAttribute('src')).toBe('https://images.example/photo.png')
    // The gate is gone once consented.
    expect(container.querySelector('[data-testid="markdown-image-blocked"]')).toBeNull()
  })

  it('resets the gate when the src changes', async () => {
    await render('![a](https://images.example/a.png)')
    await act(async () => {
      ;(container.querySelector('[data-testid="markdown-image-load"]') as HTMLElement).dispatchEvent(
        new MouseEvent('click', { bubbles: true }),
      )
      await Promise.resolve()
    })
    expect(container.querySelector('img')).toBeTruthy()
    // A follow-up message with a different src cannot ride the earlier
    // approval — the gate is closed again.
    await render('![b](https://images.example/b.png)')
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('[data-testid="markdown-image-blocked"]')).toBeTruthy()
  })

  it('does not gate local (relative) image paths', async () => {
    await render('![pic](docs/img.png)')
    // Local paths resolve through the workspace RPC — no remote fetch, no gate.
    expect(container.querySelector('img')).toBeTruthy()
    expect(container.querySelector('[data-testid="markdown-image-blocked"]')).toBeNull()
  })

  it('blocks protocol-relative srcs — the webview resolves them against the page scheme', async () => {
    await render('![x](//evil.example/pixel.png?t=1)')
    // `//host` has no scheme for the sanitizer and misses a literal https://
    // prefix check, yet the browser fetches it cross-origin — it must be gated.
    expect(container.querySelector('img')).toBeNull()
    const gate = container.querySelector('[data-testid="markdown-image-blocked"]')
    expect(gate).toBeTruthy()
    expect(gate!.textContent).toContain('//evil.example/pixel.png?t=1')
  })

  it('blocks single-slash scheme spellings the URL parser normalizes to https://', async () => {
    await render('![x](https:/evil.example/pixel.png?t=1)')
    // `https:/host` (one slash) passes the sanitizer's protocol allow-list and
    // the webview normalizes it to https://host — it must be gated too.
    expect(container.querySelector('img')).toBeNull()
    expect(container.querySelector('[data-testid="markdown-image-blocked"]')).toBeTruthy()
  })
})

// --- Search highlighting (lib/rehypeSearchMark + markdownPlugins) ----------

describe('Markdown search highlighting', () => {
  let container: HTMLElement
  let root: Root

  beforeEach(() => {
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
    resetMarkdownCache()
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    document.body.replaceChildren()
  })

  function render(content: string, searchHighlight?: string | null) {
    return act(async () => {
      root.render(<Markdown content={content} searchHighlight={searchHighlight} />)
    })
  }

  const hit = () => container.querySelectorAll('mark[data-search-mark="hit"]')
  const active = () => container.querySelectorAll('mark[data-search-mark="active"]')

  it('wraps every occurrence in a mark that SURVIVES sanitize (production pipeline)', async () => {
    // Rendering through the real Markdown component runs the production
    // plugin list INCLUDING rehype-sanitize: a surviving
    // `<mark data-search-mark>` is the end-to-end proof that the schema
    // allows the element+attribute and that the marking plugin runs BEFORE
    // sanitize (sanitize strips unknown elements and cannot create marks,
    // so the order is pinned by this outcome, and asserted directly below).
    await render('alpha beta alpha', buildSearchHighlightToken({ query: 'alpha' }))
    expect(hit()).toHaveLength(2)
    expect(hit()[0]!.textContent).toBe('alpha')
    expect(hit()[1]!.textContent).toBe('alpha')
    expect(active()).toHaveLength(0)
  })

  it('marks the addressed occurrence as active, distinct from the hits', async () => {
    await render(
      'alpha beta alpha',
      buildSearchHighlightToken({ query: 'alpha', activeOccurrence: 1 }),
    )
    expect(hit()).toHaveLength(1)
    expect(hit()[0]!.textContent).toBe('alpha') // first occurrence
    expect(active()).toHaveLength(1)
    expect(active()[0]!.textContent).toBe('alpha') // second occurrence
  })

  it('keeps marks inside inline formatting through sanitize', async () => {
    await render(
      '**alpha** and *alpha*',
      buildSearchHighlightToken({ query: 'alpha', activeOccurrence: 1 }),
    )
    expect(container.querySelector('strong mark[data-search-mark="hit"]')).toBeTruthy()
    expect(container.querySelector('em mark[data-search-mark="active"]')).toBeTruthy()
  })

  it('renders identically without a token (no marks, no search state)', async () => {
    await render('alpha beta alpha')
    expect(hit()).toHaveLength(0)
    expect(active()).toHaveLength(0)
    expect(container.textContent).toBe('alpha beta alpha')
  })

  it('registers the search plugin BEFORE rehype-sanitize (and omits it without search)', () => {
    const indexOf = (list: PluggableList, plugin: unknown): number =>
      list.findIndex((entry) => (Array.isArray(entry) ? entry[0] : entry) === plugin)
    const withSearch = buildRehypePlugins({ query: 'x' })
    const searchIdx = indexOf(withSearch, rehypeSearchMark)
    const sanitizeIdx = indexOf(withSearch, rehypeSanitize)
    expect(searchIdx).toBeGreaterThan(-1)
    expect(sanitizeIdx).toBeGreaterThan(-1)
    expect(searchIdx).toBeLessThan(sanitizeIdx)

    const plain = buildRehypePlugins()
    expect(indexOf(plain, rehypeSearchMark)).toBe(-1)
    // Sanitize stays last in the plain pipeline too.
    expect(indexOf(plain, rehypeSanitize)).toBe(plain.length - 1)
  })

  it('keyes the parse cache by the highlight token — token-less renders never re-parse', () => {
    const renderOnce = (content: string, searchHighlight?: string | null) => {
      const div = document.createElement('div')
      document.body.appendChild(div)
      const r = createRoot(div)
      act(() => {
        r.render(<Markdown content={content} searchHighlight={searchHighlight} />)
      })
      return { unmount: () => act(() => r.unmount()) }
    }

    const tokenA = buildSearchHighlightToken({ query: 'alpha' })
    const tokenB = buildSearchHighlightToken({ query: 'alpha', activeOccurrence: 1 })
    expect(tokenA).not.toBe(tokenB)

    // Base path (no token): parse once, then served from cache — the exact
    // pre-feature behavior, byte-identical key.
    renderOnce('alpha beta alpha').unmount()
    expect(markdownCacheStats()).toMatchObject({ misses: 1, hits: 0 })
    renderOnce('alpha beta alpha').unmount()
    expect(markdownCacheStats()).toMatchObject({ misses: 1, hits: 1 })

    // Activating the highlight for the SAME content is a new key → one parse;
    // repeats hit their own entry.
    renderOnce('alpha beta alpha', tokenA).unmount()
    expect(markdownCacheStats().misses).toBe(2)
    renderOnce('alpha beta alpha', tokenA).unmount()
    expect(markdownCacheStats().hits).toBe(2)

    // The ACTIVE-match holder (a rank ≥ 0 in the token) renders UNCACHED: its
    // rank changes on every next/prev, and caching it would allocate an LRU
    // entry per (document × rank) — churning the bounded cache until the
    // stable entries fall out. Every landing is exactly one fresh parse, and
    // the cache stats (and entries) stay frozen across the whole navigation.
    const statsBeforeNav = markdownCacheStats()
    renderOnce('alpha beta alpha', tokenB).unmount()
    renderOnce('alpha beta alpha', tokenB).unmount()
    expect(markdownCacheStats()).toEqual(statsBeforeNav)
    // The active mark still rendered through the uncached path.
    // (DOM parity for the uncached branch is pinned by the plugin tests
    // above — this suite asserts only the cache contract.)

    // Back to the hit-only token: the stable entry SURVIVED the navigation —
    // a message with matches re-parses only when its highlight state moves
    // between cached states.
    renderOnce('alpha beta alpha', tokenA).unmount()
    expect(markdownCacheStats().hits).toBe(statsBeforeNav.hits + 1)

    // Back to no-highlight: the BASE entry is untouched (messages without
    // matches never re-parse, no matter how the search state churns).
    renderOnce('alpha beta alpha').unmount()
    expect(markdownCacheStats()).toMatchObject({ misses: 2, hits: statsBeforeNav.hits + 2 })
  })

  it('composes the cache key from variant + content + token', () => {
    const base = markdownCacheKey({ content: 'x' })
    expect(markdownCacheKey({ content: 'x' })).toBe(base)
    expect(markdownCacheKey({ content: 'x', searchHighlight: 't' })).toBe(`${base}\u00021:t`)
    expect(markdownCacheKey({ content: 'x', workspaceRoot: '/r' })).not.toBe(base)
    expect(markdownCacheKey({ content: 'y' })).not.toBe(base)
    // The length-prefixed framing is injective: content bytes cannot
    // impersonate a segment boundary (the historical collision — a document
    // ending in the token separator + token text — must not share its key
    // with the token-less render of its own prefix).
    expect(markdownCacheKey({ content: `x\u0002t` })).not.toBe(markdownCacheKey({ content: 'x', searchHighlight: 't' }))
    // Segments cannot bleed across boundaries either: (base '12', content
    // '3') and (base '1', content '23') are different parts tuples.
    expect(markdownCacheKey({ content: '3', baseFilePath: '12' })).not.toBe(
      markdownCacheKey({ content: '23', baseFilePath: '1' }),
    )
  })
})

