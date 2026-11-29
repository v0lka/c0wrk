// @vitest-environment jsdom
// Tool-card image thumbnails: the header renders one chip per image payload
// on the paired tool_result (`images` — 64px JPEG data-URI thumbnails, never
// the full bytes), clickable into the file viewer over a file tool's path.
// Old payloads without the field render exactly as before.
//
// Console hygiene: the run must be clean — the spies below are record-only,
// so any React warning or stray console noise still PRINTS (visible output)
// and fails the test (specs/domains/testing.md).
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { ToolCard } from './ToolCard'
import type { DisplayItem } from '@/types/messages'
import { TooltipProvider } from '@/components/ui/tooltip'

const chatRootMock = vi.hoisted(() => ({
  resolveChatWorkspaceRoot: vi.fn(),
}))
vi.mock('@/lib/chatWorkspaceRoot', () => ({
  resolveChatWorkspaceRoot: chatRootMock.resolveChatWorkspaceRoot,
}))

const skillsApiMock = vi.hoisted(() => ({
  resolveSkillResourcePath: vi.fn(),
}))
vi.mock('@/api/skills', () => ({
  resolveSkillResourcePath: skillsApiMock.resolveSkillResourcePath,
}))

const fileViewerMock = vi.hoisted(() => ({
  openFile: vi.fn(),
  openFileAtLine: vi.fn(),
}))
vi.mock('@/stores/fileViewerStore', () => ({
  useFileViewerStore: { getState: () => fileViewerMock },
}))

const THUMB_A = 'data:image/jpeg;base64,AAEC'
const THUMB_B = 'data:image/jpeg;base64,BAED'

type ToolItem = Extract<DisplayItem, { kind: 'tool' }>

function makeItem(overrides: Partial<ToolItem> & Pick<ToolItem, 'toolName' | 'args'>): ToolItem {
  return {
    kind: 'tool',
    id: 'tool-1',
    status: 'success',
    ...overrides,
  }
}

describe('ToolCard image thumbnails', () => {
  let container: HTMLElement
  let root: Root
  let errorSpy: ReturnType<typeof vi.spyOn>
  let warnSpy: ReturnType<typeof vi.spyOn>

  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', class {
      observe() {}
      unobserve() {}
      disconnect() {}
    })
    vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback): number => {
      cb(0)
      return 0
    })
    vi.stubGlobal('cancelAnimationFrame', () => {})
    chatRootMock.resolveChatWorkspaceRoot.mockReset()
    skillsApiMock.resolveSkillResourcePath.mockReset()
    fileViewerMock.openFile.mockClear()
    fileViewerMock.openFileAtLine.mockClear()
    // Record-only: expected diagnostics have NONE here — anything the spies
    // catch is a regression, asserted in afterEach.
    errorSpy = vi.spyOn(console, 'error')
    warnSpy = vi.spyOn(console, 'warn')
    container = document.createElement('div')
    document.body.replaceChildren(container)
    root = createRoot(container)
  })

  afterEach(() => {
    act(() => {
      root.unmount()
    })
    expect(errorSpy).not.toHaveBeenCalled()
    expect(warnSpy).not.toHaveBeenCalled()
    errorSpy.mockRestore()
    warnSpy.mockRestore()
    vi.unstubAllGlobals()
    container.remove()
    document.body.replaceChildren()
  })

  const render = (item: ToolItem) =>
    act(() => {
      root.render(<TooltipProvider><ToolCard item={item} /></TooltipProvider>)
    })

  const thumbs = () => container.querySelector('[data-testid="tool-image-thumbnails"]')
  const thumbButtons = () => thumbs()?.querySelectorAll('span[role="button"]') ?? []
  const thumbImages = () => thumbs()?.querySelectorAll('img') ?? []

  const click = async (el: HTMLElement) => {
    await act(async () => {
      el.dispatchEvent(new MouseEvent('click', { bubbles: true }))
      // Flush the resolver's promise chain before leaving act().
      await Promise.resolve()
    })
  }

  it('renders one clickable chip per image entry and opens the workspace-resolved file in the viewer', async () => {
    chatRootMock.resolveChatWorkspaceRoot.mockResolvedValue('/home/u/proj')
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"shots/tea.png"}',
      parsedArgs: { path: 'shots/tea.png' },
      result: 'tea.png — image/png, 512×384 (shown to the model)',
      images: [
        { media_type: 'image/png', width: 512, height: 384, thumbnail: THUMB_A },
        { media_type: 'image/png', thumbnail: THUMB_B },
      ],
    }))
    expect(thumbs()).not.toBeNull()
    expect(thumbImages()).toHaveLength(2)
    expect(thumbImages()[0]!.getAttribute('src')).toBe(THUMB_A)
    expect(thumbImages()[1]!.getAttribute('src')).toBe(THUMB_B)
    expect(thumbButtons()).toHaveLength(2)
    // The chip must not toggle the card it sits in.
    const trigger = container.querySelector('[data-slot="collapsible-trigger"]') as HTMLElement
    await click(thumbButtons()[0] as HTMLElement)
    expect(fileViewerMock.openFile).toHaveBeenCalledTimes(1)
    expect(fileViewerMock.openFile).toHaveBeenCalledWith('/home/u/proj/shots/tea.png')
    expect(trigger.getAttribute('data-state')).toBe('closed')
  })

  it('renders old payloads without the images field exactly as before', () => {
    render(makeItem({
      toolName: 'read_file',
      args: '{"path":"main.go"}',
      parsedArgs: { path: 'main.go' },
      result: 'package main',
    }))
    expect(thumbs()).toBeNull()
    expect(container.querySelector('img')).toBeNull()
    // The title link (the pre-existing affordance) is untouched.
    expect(container.textContent).toContain('Read: ')
    expect(container.textContent).toContain('main.go')
  })

  it('renders a static (non-clickable) chip when the payload has no path to open', () => {
    // MCP image content: no file-tool path exists — the chip shows the
    // thumbnail but never pretends to be a button.
    render(makeItem({
      toolName: 'screenshot',
      args: '{"region":"full"}',
      parsedArgs: { region: 'full' },
      result: 'captured',
      images: [{ media_type: 'image/jpeg', width: 800, height: 600, thumbnail: THUMB_A }],
    }))
    expect(thumbImages()).toHaveLength(1)
    expect(thumbButtons()).toHaveLength(0)
    // The hint names what cannot be clicked to: dimensions + media type.
    expect(thumbs()!.querySelector('span[title]')!.getAttribute('title')).toBe('800×600 image/jpeg')
  })

  it('downgrades a failed resolution to a static chip that keeps rendering the thumbnail', async () => {
    // The skill-resource resolver is the one that reports null (RPC failure /
    // unknown skill); the workspace resolver degrades to the raw path instead.
    skillsApiMock.resolveSkillResourcePath.mockResolvedValue(null)
    render(makeItem({
      toolName: 'read_skill_resource',
      args: '{"skill":"gone-skill","path":"shot.png"}',
      parsedArgs: { skill: 'gone-skill', path: 'shot.png' },
      result: 'captured',
      images: [{ media_type: 'image/png', thumbnail: THUMB_A }],
    }))
    const chip = thumbButtons()[0] as HTMLElement
    await click(chip)
    // No navigation — but the visual stays (unlike FileLink's text downgrade):
    // the thumbnail IS the content, only the click affordance is lost.
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
    expect(thumbImages()).toHaveLength(1)
    expect(thumbButtons()).toHaveLength(0)
    // Sticky: a second click stays a no-op.
    await click(chip)
    expect(fileViewerMock.openFile).not.toHaveBeenCalled()
  })

  // Component-level defense in depth: the ingestion sanitizer
  // (normalizeToolResultImages) drops empty-thumbnail entries upstream, so the
  // real pipeline never delivers this shape — the muted placeholder guard
  // exists so a future ingestion point that leaks one cannot render a broken
  // <img>.
  it('renders a payload without a decodable thumbnail as a muted placeholder chip (no broken img)', () => {
    render(makeItem({
      toolName: 'mcp__shots',
      args: '{}',
      parsedArgs: {},
      result: 'captured',
      // Beyond the backend's pre-decode pixel bound: dimensions ride the
      // payload, the thumbnail degrades to empty.
      images: [{ media_type: 'image/png', width: 10000, height: 10000, thumbnail: '' }],
    }))
    expect(thumbs()).not.toBeNull()
    expect(thumbImages()).toHaveLength(0)
    expect(thumbButtons()).toHaveLength(0)
  })

  it('renders the chip on a body-less card too (read_attachment shape)', () => {
    render(makeItem({
      toolName: 'read_attachment',
      args: '{"attachment_id":"att-7"}',
      parsedArgs: { attachment_id: 'att-7' },
      result: 'attachment body',
      images: [{ media_type: 'image/png', thumbnail: THUMB_A }],
    }))
    expect(thumbImages()).toHaveLength(1)
    // No path on this tool: static chip in the flat header.
    expect(thumbButtons()).toHaveLength(0)
  })
})
