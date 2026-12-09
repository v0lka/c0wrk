// @vitest-environment jsdom
// FileViewerTabBar — the research pseudo-path tab icon, middle-click close,
// the vertical-wheel remap, and the active tab's reveal inside the strip.
//
// The c0wrk:research tab renders its FlaskConical icon DIRECTLY at the call
// site: TabFileIcon (which runs useFileIcon) must never execute for the
// pseudo-path — it would fire a getFileIcon RPC for a non-file path and
// persist a junk fileIcons entry keyed by it.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { getFileIconMock } = vi.hoisted(() => ({
  getFileIconMock: vi.fn<(path: string) => Promise<{ icon: string; icon_color: string }>>(),
}))
vi.mock('@/api/workspace', () => ({ getFileIcon: getFileIconMock }))

import { FileViewerTabBar } from './FileViewerTabBar'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { useUiScaleStore } from '@/stores/uiScaleStore'
import { RESEARCH_TAB_PATH } from '@/stores/researchStore'
import { GIT_GRAPH_TAB_PATH } from '@/stores/gitPanelStore'

let root: Root | null = null
let container: HTMLDivElement | null = null

function renderBar(): Promise<void> {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  return act(async () => {
    root!.render(<FileViewerTabBar onToggleCollapse={() => {}} />)
    // Flush the getFileIcon promise for real-file tabs: its .then updates
    // the store + local state, and those updates must land inside act(...)
    // or React logs "not wrapped in act(...)" warnings to stderr.
    await Promise.resolve()
  })
}

/** Dispatch a MouseEvent on `el` inside act(...) — jsdom's dispatchEvent is
 *  synchronous, but React state updates it triggers must still be flushed. */
function fireMouse(el: Element, type: 'click' | 'auxclick', button: number): void {
  act(() => {
    el.dispatchEvent(
      new MouseEvent(type, { bubbles: true, cancelable: true, button, composed: true }),
    )
  })
}

function tabButton(path: string): HTMLButtonElement {
  // Attribute-iteration instead of CSS.escape: jsdom in this setup exposes
  // no global `CSS`, so escaping the path for a querySelector is not
  // possible. Comparing the raw attribute value is exact and escape-free.
  const el = Array.from(document.querySelectorAll<HTMLButtonElement>('[data-file-path]')).find(
    (b) => b.dataset.filePath === path,
  )
  if (!el) throw new Error(`tab not found: ${path}`)
  return el
}

describe('FileViewerTabBar — research pseudo-path icon', () => {
  beforeEach(() => {
    getFileIconMock.mockReset().mockResolvedValue({ icon: 'go', icon_color: '#00ADD8' })
    useFileViewerStore.setState({
      openTabs: [RESEARCH_TAB_PATH, '/ws/main.go'],
      activeFile: RESEARCH_TAB_PATH,
      files: {},
      fileIcons: {},
    })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  it('renders the flask icon for the research tab without any getFileIcon RPC for it', async () => {
    await renderBar()

    // The research tab shows the flask (success-tinted svg)…
    expect(document.querySelector('.text-success')).not.toBeNull()
    // …the icon RPC fires only for the real file tab — never for the
    // pseudo-path…
    expect(getFileIconMock).not.toHaveBeenCalledWith(RESEARCH_TAB_PATH)
    expect(getFileIconMock).toHaveBeenCalledWith('/ws/main.go')
    // …and nothing is persisted under the pseudo-path key.
    expect(useFileViewerStore.getState().fileIcons[RESEARCH_TAB_PATH]).toBeUndefined()
  })

  it('skips the icon RPC for any c0wrk:-prefixed pseudo-path (hook-level prefix guard)', async () => {
    // A hypothetical future pseudo-tab: the tab bar special-cases only
    // RESEARCH_TAB_PATH at the call site, so this tab DOES run TabFileIcon
    // → useFileIcon. The hook's prefix-level guard must still prevent both
    // the getFileIcon RPC and the junk fileIcons cache entry.
    const futureTab = 'c0wrk:some-future-tab'
    useFileViewerStore.setState({
      openTabs: [futureTab, '/ws/main.go'],
      activeFile: futureTab,
    })
    await renderBar()

    expect(getFileIconMock).toHaveBeenCalledTimes(1)
    expect(getFileIconMock).toHaveBeenCalledWith('/ws/main.go')
    expect(getFileIconMock).not.toHaveBeenCalledWith(futureTab)
    expect(useFileViewerStore.getState().fileIcons[futureTab]).toBeUndefined()
  })

  it('renders the graph icon for the c0wrk:graph tab without any getFileIcon RPC for it', async () => {
    // The commit-graph viewer tab (GIT_GRAPH_TAB_PATH) is special-cased at
    // the call site like the research tab: its tinted History glyph — the
    // same one the Git panel's open-history button uses — renders directly
    // and TabFileIcon never runs for it.
    useFileViewerStore.setState({
      openTabs: [GIT_GRAPH_TAB_PATH, '/ws/main.go'],
      activeFile: GIT_GRAPH_TAB_PATH,
    })
    await renderBar()

    expect(document.querySelector('svg.lucide-history')).not.toBeNull()
    expect(document.querySelector('svg.lucide-waypoints')).toBeNull()
    expect(getFileIconMock).not.toHaveBeenCalledWith(GIT_GRAPH_TAB_PATH)
    expect(getFileIconMock).toHaveBeenCalledWith('/ws/main.go')
    expect(useFileViewerStore.getState().fileIcons[GIT_GRAPH_TAB_PATH]).toBeUndefined()
  })
})

describe('FileViewerTabBar — middle-click closes the tab', () => {
  beforeEach(() => {
    getFileIconMock.mockReset().mockResolvedValue({ icon: 'go', icon_color: '#00ADD8' })
    useFileViewerStore.setState({
      openTabs: ['/ws/active.go', '/ws/inactive.go', '/ws/other.go'],
      activeFile: '/ws/active.go',
      files: {},
      fileIcons: {},
    })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  it('middle-click on an inactive tab closes it without changing the active tab', async () => {
    await renderBar()

    const tab = tabButton('/ws/inactive.go')
    fireMouse(tab, 'auxclick', 1)

    const s = useFileViewerStore.getState()
    expect(s.openTabs).toEqual(['/ws/active.go', '/ws/other.go'])
    // The active tab is untouched — middle-click must not activate the tab.
    expect(s.activeFile).toBe('/ws/active.go')
  })

  it('middle-click on the active tab closes it and activates the neighbour', async () => {
    await renderBar()

    const tab = tabButton('/ws/active.go')
    fireMouse(tab, 'auxclick', 1)

    const s = useFileViewerStore.getState()
    expect(s.openTabs).toEqual(['/ws/inactive.go', '/ws/other.go'])
    // closeFile's neighbour semantics: closing the active tab activates
    // the tab that took its index.
    expect(s.activeFile).toBe('/ws/inactive.go')
  })

  it('middle-click suppresses the default middle-button behaviour (preventDefault)', async () => {
    await renderBar()

    const tab = tabButton('/ws/inactive.go')
    const ev = new MouseEvent('auxclick', { bubbles: true, cancelable: true, button: 1, composed: true })
    act(() => {
      const notDefaultPrevented = tab.dispatchEvent(ev)
      // cancelable + preventDefault in the handler → dispatchEvent reports
      // that the default was prevented.
      expect(notDefaultPrevented).toBe(false)
    })

    expect(useFileViewerStore.getState().openTabs).toEqual(['/ws/active.go', '/ws/other.go'])
  })

  it('left click still activates the tab (no regression in the click path)', async () => {
    await renderBar()

    const tab = tabButton('/ws/other.go')
    fireMouse(tab, 'click', 0)

    expect(useFileViewerStore.getState().activeFile).toBe('/ws/other.go')
  })

  it('auxclick with a non-middle button does not close the tab', async () => {
    await renderBar()

    const tab = tabButton('/ws/inactive.go')
    // button 2 = right button; auxclick fires, but the handler must ignore it
    // (right-click keeps its dedicated context-menu path).
    fireMouse(tab, 'auxclick', 2)

    expect(useFileViewerStore.getState().openTabs).toHaveLength(3)
  })
})

describe('FileViewerTabBar — vertical wheel remaps onto the horizontal strip', () => {
  beforeEach(() => {
    getFileIconMock.mockReset().mockResolvedValue({ icon: 'go', icon_color: '#00ADD8' })
    useFileViewerStore.setState({
      openTabs: ['/ws/active.go', '/ws/inactive.go', '/ws/other.go'],
      activeFile: '/ws/active.go',
      files: {},
      fileIcons: {},
    })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
  })

  /** A wheel Event with explicit deltas (jsdom has no WheelEvent layout). */
  function wheelEvent(deltaX: number, deltaY: number): Event {
    const ev = new Event('wheel', { bubbles: true, cancelable: true })
    Object.defineProperty(ev, 'deltaX', { value: deltaX })
    Object.defineProperty(ev, 'deltaY', { value: deltaY })
    return ev
  }

  it('intercepts the vertical wheel: prevents the default scroll and remaps it to horizontal scrolling', async () => {
    await renderBar()

    const strip = tabButton('/ws/active.go').parentElement as HTMLElement
    // jsdom implements no scrolling — swap in a spy for the remap assertion.
    const scrollBy = vi.fn()
    ;(strip as unknown as { scrollBy: unknown }).scrollBy = scrollBy

    // The listener must be registered NON-passively (a native listener, not
    // React 19's passive delegated onWheel): a cancelable event is actually
    // preventDefault-ed. Under a passive listener dispatchEvent would return
    // true and the console would log "Unable to preventDefault inside
    // passive event listener invocation." on every gesture.
    const vertical = wheelEvent(0, 120)
    act(() => {
      expect(strip.dispatchEvent(vertical)).toBe(false)
    })
    expect(scrollBy).toHaveBeenCalledTimes(1)
    expect(scrollBy).toHaveBeenCalledWith({ left: 120, behavior: 'instant' })

    // Horizontal wheel input passes through untouched (no remap, no prevent).
    const horizontal = wheelEvent(100, 0)
    act(() => {
      expect(strip.dispatchEvent(horizontal)).toBe(true)
    })
    expect(scrollBy).toHaveBeenCalledTimes(1)
  })

  it('re-binds the native listener when the tab strip mounts after being empty', async () => {
    useFileViewerStore.setState({ openTabs: [], activeFile: null })
    await renderBar()
    // No tabs → the component renders nothing.
    expect(document.querySelector('[data-file-path]')).toBeNull()

    // Opening the first tab mounts the strip; the wheel guard must come up
    // with it (the bind effect re-runs when the strip appears). The icon RPC
    // the mount fires must settle inside act(...) — an unwrapped store update
    // from its .then logs "not wrapped in act(...)" to stderr.
    await act(async () => {
      useFileViewerStore.setState({
        openTabs: ['/ws/active.go'],
        activeFile: '/ws/active.go',
      })
      await Promise.resolve()
      await Promise.resolve()
    })

    const strip = tabButton('/ws/active.go').parentElement as HTMLElement
    const scrollBy = vi.fn()
    ;(strip as unknown as { scrollBy: unknown }).scrollBy = scrollBy
    const vertical = wheelEvent(0, 120)
    act(() => {
      expect(strip.dispatchEvent(vertical)).toBe(false)
    })
    expect(scrollBy).toHaveBeenCalledWith({ left: 120, behavior: 'instant' })
  })
})

describe('FileViewerTabBar — the strip follows the active tab', () => {
  const STRIP_WIDTH = 300
  const TAB_WIDTH = 100
  const naturalGetBoundingClientRect = Element.prototype.getBoundingClientRect
  const naturalClientWidth = Object.getOwnPropertyDescriptor(Element.prototype, 'clientWidth')!
  /** UI zoom factor the geometry stubs report as VISUAL px (rect = layout × zoom). */
  let zoom = 1

  /** The horizontally scrolled strip (the tabs' parent). */
  function stripEl(): HTMLElement {
    const first = document.querySelector<HTMLElement>('[data-file-path]')
    const strip = first?.parentElement
    if (strip === null || strip === undefined) throw new Error('tab strip not mounted')
    return strip
  }

  function isStrip(el: Element): boolean {
    const first = el.firstElementChild
    return first !== null && first.hasAttribute('data-file-path')
  }

  beforeEach(() => {
    getFileIconMock.mockReset().mockResolvedValue({ icon: 'go', icon_color: '#00ADD8' })
    zoom = 1
    useUiScaleStore.setState({ scale: 100 })
    useFileViewerStore.setState({
      openTabs: ['/ws/a.go', '/ws/b.go', '/ws/c.go'],
      activeFile: '/ws/a.go',
      files: {},
      fileIcons: {},
    })

    // jsdom lays out nothing, so paint the strip by hand: every tab is
    // TAB_WIDTH wide in DOM order, the strip is a STRIP_WIDTH viewport. The
    // stubs sit on the prototype (not per element) because a tab OPENED during
    // the test is measured by the effect that runs in the same commit that
    // created it — before any per-element stub could be installed. Real
    // `scrollLeft` storage is used (jsdom implements it), so the assertions
    // read what the component actually scrolled to.
    //
    // Rects are VISUAL px — layout × `zoom`, exactly what a browser under the
    // UI Scale reports — while `clientWidth` and `scrollLeft` stay LAYOUT px,
    // the split the component has to convert across.
    Object.defineProperty(Element.prototype, 'clientWidth', {
      configurable: true,
      get(this: Element) {
        return isStrip(this) ? STRIP_WIDTH : 0
      },
    })
    Object.defineProperty(Element.prototype, 'getBoundingClientRect', {
      configurable: true,
      value(this: Element): DOMRect {
        const rect = (left: number, width: number) => ({ left, width }) as DOMRect
        if (isStrip(this)) return rect(0, STRIP_WIDTH * zoom)
        const path = (this as HTMLElement).dataset?.filePath
        const strip = this.parentElement
        if (path === undefined || strip === null) return rect(0, 0)
        const tabs = Array.from(strip.querySelectorAll<HTMLElement>('[data-file-path]'))
        const index = tabs.indexOf(this as HTMLElement)
        if (index < 0) return rect(0, 0)
        // Visual (viewport) coords: the tab's scroll-space start shifted by the
        // strip's current scroll, then magnified by the zoom — the component's
        // rect→scroll conversion must cancel both back out.
        return rect((index * TAB_WIDTH - strip.scrollLeft) * zoom, TAB_WIDTH * zoom)
      },
    })
  })

  afterEach(() => {
    act(() => {
      root?.unmount()
    })
    container?.remove()
    root = null
    container = null
    useUiScaleStore.setState({ scale: 100 })
    Element.prototype.getBoundingClientRect = naturalGetBoundingClientRect
    Object.defineProperty(Element.prototype, 'clientWidth', naturalClientWidth)
  })

  it('reveals the active tab on mount (the collapsed viewer re-expanded)', async () => {
    // Five 100px tabs, the LAST one active: 500px of content in a 300px
    // viewport. The fresh strip starts at scrollLeft 0, so the mount reveal
    // has to bring the active tab into view.
    useFileViewerStore.setState({
      openTabs: ['/ws/a.go', '/ws/b.go', '/ws/c.go', '/ws/d.go', '/ws/e.go'],
      activeFile: '/ws/e.go',
    })

    await renderBar()

    expect(stripEl().scrollLeft).toBe(200)
  })

  it('reveals a tab activated from outside the strip (a chat link, no strip click)', async () => {
    await renderBar()
    const strip = stripEl()
    // Parked at the far right; /ws/b.go (100..200 in scroll space) is hidden
    // behind the left edge.
    strip.scrollLeft = 200

    act(() => {
      // openFile on an already-open tab re-activates it — the chat-link path.
      useFileViewerStore.getState().openFile('/ws/b.go')
    })

    expect(strip.scrollLeft).toBe(100)
  })

  it('reveals a newly opened tab that is appended past the right edge', async () => {
    await renderBar()
    const strip = stripEl()

    // The icon RPC the mount fires must settle inside act(...) — an unwrapped
    // store update from its .then logs "not wrapped in act(...)" to stderr.
    await act(async () => {
      useFileViewerStore.getState().openFile('/ws/d.go')
      await Promise.resolve()
      await Promise.resolve()
    })

    // Four 100px tabs in a 300px viewport: the new last tab starts at 300, so
    // the strip scrolls by exactly one viewport width.
    expect(strip.scrollLeft).toBe(100)
    expect(useFileViewerStore.getState().openTabs).toEqual([
      '/ws/a.go',
      '/ws/b.go',
      '/ws/c.go',
      '/ws/d.go',
    ])
  })

  it('leaves the strip untouched when the active tab is already fully visible', async () => {
    await renderBar()
    const strip = stripEl()

    act(() => {
      useFileViewerStore.getState().openFile('/ws/c.go')
    })

    // 200..300 inside a 0..300 viewport: nothing is clipped, no jump.
    expect(strip.scrollLeft).toBe(0)
  })

  it('still reveals on a click that re-activates the already active (clipped) tab', async () => {
    await renderBar()
    const strip = stripEl()
    strip.scrollLeft = 200

    // The store value does not change, so the activation effect cannot fire —
    // the click path has to reveal explicitly.
    fireMouse(tabButton('/ws/a.go'), 'click', 0)

    expect(strip.scrollLeft).toBe(0)
  })

  it('converts VISUAL-px rects to LAYOUT px before scrolling (UI scale 150 %)', async () => {
    // getBoundingClientRect() reports layout × zoom while scrollLeft and
    // clientWidth are layout px (specs/domains/frontend/ui-scale.md). Ten
    // 100px tabs in a 300px viewport with the sixth active: the delta is
    // 600 − 300 = 300 layout px, so an unconverted 900 − 300 = 600 would land
    // in range and scroll the active tab straight off the left edge.
    useUiScaleStore.setState({ scale: 150 })
    zoom = 1.5
    useFileViewerStore.setState({
      openTabs: Array.from({ length: 10 }, (_, i) => `/ws/${i}.go`),
      activeFile: '/ws/5.go',
    })

    await renderBar()

    expect(stripEl().scrollLeft).toBe(300)
  })

  it('converts it on a left-edge reveal too (the parked strip, 150 %)', async () => {
    useUiScaleStore.setState({ scale: 150 })
    zoom = 1.5
    useFileViewerStore.setState({
      openTabs: Array.from({ length: 10 }, (_, i) => `/ws/${i}.go`),
      activeFile: '/ws/0.go',
    })

    await renderBar()
    const strip = stripEl()
    // Parked at 500; /ws/1.go (100..200 in scroll space) sits behind the left
    // edge. Unconverted, 1.5 × (100 − 500) + 500 = -100 would clamp at 0 —
    // 100px short of the tab.
    strip.scrollLeft = 500

    act(() => {
      useFileViewerStore.getState().openFile('/ws/1.go')
    })

    expect(strip.scrollLeft).toBe(100)
  })
})
