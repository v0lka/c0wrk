// @vitest-environment jsdom
// OfficeFileViewer — the silurus canvas office-document renderer.
//
// The Rust/WASM engine itself never runs under jsdom; these tests pin the
// component's contract against a fully mocked @silurus/ooxml API: per-format
// lazy imports (and the OpenDocument reader passed as a source option),
// data-URL → ArrayBuffer decoding, the load/destroy lifecycle (destroy on
// unmount, on data-URL change, and exactly once when a load is still in
// flight; nothing constructed for a run cancelled mid-import, and a remount
// after a cancelled run constructing the viewer again), navigation/zoom
// wiring, and the inline failure notices for typed and untyped load errors.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

type MockFn = ReturnType<typeof vi.fn>

/** The mock viewer shape the per-family classes below expose. */
interface MockViewer {
  load: MockFn
  destroy: MockFn
  nextPage: MockFn
  prevPage: MockFn
  nextSlide: MockFn
  prevSlide: MockFn
  zoomIn: MockFn
  zoomOut: MockFn
  fitWidth: MockFn
  currentPage: number
  pageCount: number
  slideIndex: number
  slideCount: number
}

interface CreatedViewer {
  family: 'docx' | 'pptx' | 'xlsx'
  viewer: MockViewer
  target: unknown
  options: Record<string, unknown>
}

const silurus = vi.hoisted(() => {
  const created: CreatedViewer[] = []
  const autoResizeCalls: Array<{ render: unknown; element: unknown; stop: MockFn }> = []
  const state: { failWith: unknown; holdLoad: boolean; factoryRuns: number } = {
    failWith: null,
    holdLoad: false,
    factoryRuns: 0,
  }
  // Deferred for a held load() — lets a test unmount while the viewer is
  // still parsing and then settle the promise afterwards.
  let releaseLoad: ((error?: unknown) => void) | null = null

  const autoResize = vi.fn(
    (render: (w: number, h: number) => void, element: Element): (() => void) => {
      const stop = vi.fn(() => undefined)
      autoResizeCalls.push({ render, element, stop })
      return stop
    },
  )

  const makeViewerClass = (family: 'docx' | 'pptx' | 'xlsx') =>
    class implements MockViewer {
      load = vi.fn((): Promise<void> =>
        new Promise<void>((resolve, reject) => {
          if (state.failWith) {
            reject(state.failWith)
          } else if (state.holdLoad) {
            releaseLoad = (error?: unknown) => {
              if (error) reject(error)
              else resolve()
            }
          } else {
            resolve()
          }
        }),
      )
      destroy = vi.fn()
      nextPage = vi.fn(async (): Promise<void> => undefined)
      prevPage = vi.fn(async (): Promise<void> => undefined)
      nextSlide = vi.fn(async (): Promise<void> => undefined)
      prevSlide = vi.fn(async (): Promise<void> => undefined)
      zoomIn = vi.fn(async (): Promise<void> => undefined)
      zoomOut = vi.fn(async (): Promise<void> => undefined)
      fitWidth = vi.fn(async (): Promise<void> => undefined)
      currentPage = 0
      pageCount = 3
      slideIndex = 0
      slideCount = 5
      constructor(target: unknown, options: unknown) {
        created.push({
          family,
          viewer: this as unknown as MockViewer,
          target,
          options: (options ?? {}) as Record<string, unknown>,
        })
      }
    }

  const countFactory = (): void => {
    state.factoryRuns += 1
  }

  return {
    created,
    autoResizeCalls,
    autoResize,
    makeViewerClass,
    countFactory,
    state,
    settleLoad: (error?: unknown): void => {
      releaseLoad?.(error)
      releaseLoad = null
    },
  }
})

const READERS = vi.hoisted(() => ({
  odt: { marker: 'mock-odt-reader' },
  odp: { marker: 'mock-odp-reader' },
  ods: { marker: 'mock-ods-reader' },
}))

vi.mock('@silurus/ooxml/docx', () => {
  silurus.countFactory()
  return { DocxViewer: silurus.makeViewerClass('docx'), autoResize: silurus.autoResize }
})
vi.mock('@silurus/ooxml/pptx', () => {
  silurus.countFactory()
  return { PptxViewer: silurus.makeViewerClass('pptx'), autoResize: silurus.autoResize }
})
vi.mock('@silurus/ooxml/xlsx', () => {
  silurus.countFactory()
  return { XlsxViewer: silurus.makeViewerClass('xlsx') }
})
vi.mock('@silurus/ooxml-opendocument/odt', () => ({ odt: READERS.odt }))
vi.mock('@silurus/ooxml-opendocument/odp', () => ({ odp: READERS.odp }))
vi.mock('@silurus/ooxml-opendocument/ods', () => ({ ods: READERS.ods }))

import {
  OfficeFileViewer,
  officePreviewErrorMessage,
  type OfficeDocumentKind,
} from './OfficeFileViewer'

const PAYLOAD = 'PK\x03\x04 mock office bytes'
const DOCX_DATA_URL = `data:application/vnd.openxmlformats-officedocument.wordprocessingml.document;base64,${btoa(PAYLOAD)}`
const SECOND_DATA_URL = `data:application/zip;base64,${btoa('second document')}`

let root: Root | null = null
let container: HTMLDivElement | null = null

interface ViewerProps {
  kind?: OfficeDocumentKind
  dataUrl?: string
  path?: string
}

async function renderViewer(props: ViewerProps = {}): Promise<void> {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  await act(async () => {
    root!.render(
      <OfficeFileViewer
        kind={props.kind ?? 'docx'}
        dataUrl={props.dataUrl ?? DOCX_DATA_URL}
        path={props.path ?? '/ws/report.docx'}
      />,
    )
  })
  // One extra flush so the effect's async run (import → construct → load →
  // state updates) settles inside the act scope.
  await act(async () => {})
}

function clickByLabel(label: string): void {
  const btn = container!.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)
  if (!btn) throw new Error(`button "${label}" not found`)
  act(() => {
    btn.click()
  })
}


/**
 * The constructed viewer record at `index` — a guard rather than a cast so a
 * missing construction fails with a readable message instead of undefined
 * property access (noUncheckedIndexedAccess is on).
 */
function viewerAt(index: number): CreatedViewer {
  const record = silurus.created[index]
  if (record === undefined) {
    throw new Error(`viewer #${index} was not constructed`)
  }
  return record
}

/** The recorded autoResize wiring at `index` (see viewerAt). */
function resizeAt(index: number): { render: unknown; element: unknown; stop: MockFn } {
  const call = silurus.autoResizeCalls[index]
  if (call === undefined) {
    throw new Error(`autoResize call #${index} was not made`)
  }
  return call
}

beforeEach(() => {
  vi.clearAllMocks()
  silurus.created.length = 0
  silurus.autoResizeCalls.length = 0
  silurus.state.failWith = null
  silurus.state.holdLoad = false
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  root = null
  container = null
})

describe('OfficeFileViewer — docx family', () => {
  it('constructs DocxViewer on the canvas, loads the decoded bytes and fits the page', async () => {
    await renderViewer()
    expect(silurus.created).toHaveLength(1)
    const record = viewerAt(0)
    expect(record.family).toBe('docx')
    const canvas = container!.querySelector('canvas')
    expect(canvas).not.toBeNull()
    expect(record.target).toBe(canvas)
    // No ODF reader for a plain docx.
    expect(record.options.odt).toBeUndefined()
    // Option wiring: the callbacks this component consumes.
    expect(typeof record.options.onPageChange).toBe('function')
    expect(typeof record.options.onScaleChange).toBe('function')
    expect(typeof record.options.onError).toBe('function')
    // load() receives the bytes the data URL decodes to.
    expect(record.viewer.load).toHaveBeenCalledTimes(1)
    const source = record.viewer.load.mock.calls[0]?.[0]
    expect(source).toBeInstanceOf(ArrayBuffer)
    expect(new TextDecoder().decode(source as ArrayBuffer)).toBe(PAYLOAD)
    // Ready state: pager seeded from the viewer's own getters.
    expect(container!.textContent).toContain('Page 1 of 3')
    // Initial fit + the resize observer anchored on the host element.
    expect(record.viewer.fitWidth).toHaveBeenCalled()
    expect(silurus.autoResize).toHaveBeenCalledTimes(1)
    expect(resizeAt(0).element).toBe(canvas!.parentElement)
    // The anchor must span the pane (w-full): the silurus viewers measure
    // fitWidth/fitPage from the wrapper's parentElement, so a shrink-to-fit
    // host would fit to its own canvas width (a no-op) and open tiny.
    const anchor = resizeAt(0).element as HTMLElement
    expect(anchor.classList.contains('w-full')).toBe(true)
    // Vertical centering rides on auto cross-axis margins in the pane's flex
    // row: a fitted slide shorter than the pane is centered instead of
    // pinned to the top, and the auto margins collapse to 0 once the content
    // overflows, so a tall page still scrolls from its start.
    expect(anchor.classList.contains('my-auto')).toBe(true)
    // Horizontal centering rides auto margins on the host's direct child,
    // NOT `items-center` on the host: an overflowing (zoomed) canvas must
    // start at the pane's left edge so the scroll container can reach its
    // left part; `items-center` would center it with a negative start
    // offset and clip everything left of the pane.
    expect(anchor.classList.contains('items-center')).toBe(false)
    expect(anchor.classList.contains('[&>*]:mx-auto')).toBe(true)
  })

  it('odt routes through the OpenDocument add-on reader as a source option', async () => {
    await renderViewer({ kind: 'odt', path: '/ws/letter.odt' })
    expect(silurus.created).toHaveLength(1)
    expect(viewerAt(0).family).toBe('docx')
    expect(viewerAt(0).options.odt).toBe(READERS.odt)
  })

  it('navigation and zoom buttons drive the viewer; the pager tracks the scale', async () => {
    await renderViewer()
    const viewer = viewerAt(0).viewer
    // Page 1 of 3: next enabled, prev disabled at the first page.
    const prev = container!.querySelector<HTMLButtonElement>('[aria-label="Previous page"]')
    expect(prev?.disabled).toBe(true)
    clickByLabel('Next page')
    expect(viewer.nextPage).toHaveBeenCalledTimes(1)
    // The pager follows the position the viewer reports; page 2 enables prev.
    await act(async () => {
      ;(viewerAt(0).options.onPageChange as (i: number, t: number) => void)(1, 3)
    })
    expect(container!.textContent).toContain('Page 2 of 3')
    expect(prev?.disabled).toBe(false)
    clickByLabel('Previous page')
    expect(viewer.prevPage).toHaveBeenCalledTimes(1)
    clickByLabel('Zoom in')
    expect(viewer.zoomIn).toHaveBeenCalledTimes(1)
    clickByLabel('Zoom out')
    expect(viewer.zoomOut).toHaveBeenCalledTimes(1)
    clickByLabel('Fit document to view width')
    expect(viewer.fitWidth).toHaveBeenCalledTimes(2)
    // Live scale display through the onScaleChange option.
    await act(async () => {
      ;(viewerAt(0).options.onScaleChange as (s: number) => void)(0.75)
    })
    expect(container!.textContent).toContain('75%')
  })

  it('destroy() runs exactly once on unmount and stops the resize observer', async () => {
    await renderViewer()
    const viewer = viewerAt(0).viewer
    const stop = resizeAt(0).stop
    act(() => {
      root!.unmount()
    })
    expect(viewer.destroy).toHaveBeenCalledTimes(1)
    expect(stop).toHaveBeenCalledTimes(1)
  })

  it('a data-URL change destroys the old viewer and loads the new bytes', async () => {
    await renderViewer()
    await act(async () => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={SECOND_DATA_URL} path="/ws/report.docx" />,
      )
    })
    await act(async () => {})
    expect(silurus.created).toHaveLength(2)
    expect(viewerAt(0).viewer.destroy).toHaveBeenCalledTimes(1)
    const source = viewerAt(1).viewer.load.mock.calls[0]?.[0]
    expect(new TextDecoder().decode(source as ArrayBuffer)).toBe('second document')
  })

  it('closing the tab while load is still in flight destroys the viewer exactly once', async () => {
    silurus.state.holdLoad = true
    await act(async () => {
      container = document.createElement('div')
      document.body.appendChild(container)
      root = createRoot(container)
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={DOCX_DATA_URL} path="/ws/report.docx" />,
      )
    })
    const viewer = viewerAt(0).viewer
    expect(viewer.load).toHaveBeenCalledTimes(1)
    act(() => {
      root!.unmount()
    })
    // The cleanup destroyed (and thereby aborted) the in-flight load.
    expect(viewer.destroy).toHaveBeenCalledTimes(1)
    // Settling the load afterwards must neither re-destroy nor error.
    silurus.settleLoad()
    await act(async () => {})
    expect(viewer.destroy).toHaveBeenCalledTimes(1)
    expect(silurus.created).toHaveLength(1)
  })

  it('a load rejecting after unmount is swallowed — no double destroy, no late error state', async () => {
    silurus.state.holdLoad = true
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    await act(async () => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={DOCX_DATA_URL} path="/ws/report.docx" />,
      )
    })
    const viewer = viewerAt(0).viewer
    act(() => {
      root!.unmount()
    })
    expect(viewer.destroy).toHaveBeenCalledTimes(1)
    silurus.settleLoad(new Error('aborted load'))
    await act(async () => {})
    expect(viewer.destroy).toHaveBeenCalledTimes(1)
    expect(silurus.created).toHaveLength(1)
  })
})

describe('OfficeFileViewer — pptx family', () => {
  it('constructs PptxViewer on the canvas with slide navigation', async () => {
    await renderViewer({ kind: 'pptx', path: '/ws/deck.pptx' })
    expect(silurus.created).toHaveLength(1)
    expect(viewerAt(0).family).toBe('pptx')
    expect(viewerAt(0).target).toBe(container!.querySelector('canvas'))
    expect(viewerAt(0).options.odp).toBeUndefined()
    expect(container!.textContent).toContain('Slide 1 of 5')
    clickByLabel('Next slide')
    expect(viewerAt(0).viewer.nextSlide).toHaveBeenCalledTimes(1)
    // The pager follows the reported slide; slide 2 enables prev.
    await act(async () => {
      ;(viewerAt(0).options.onSlideChange as (i: number, t: number) => void)(1, 5)
    })
    const prev = container!.querySelector<HTMLButtonElement>('[aria-label="Previous slide"]')
    expect(prev?.disabled).toBe(false)
    clickByLabel('Previous slide')
    expect(viewerAt(0).viewer.prevSlide).toHaveBeenCalledTimes(1)
  })

  it('odp passes the ODP reader as a source option', async () => {
    await renderViewer({ kind: 'odp', path: '/ws/deck.odp' })
    expect(viewerAt(0).family).toBe('pptx')
    expect(viewerAt(0).options.odp).toBe(READERS.odp)
  })
})

describe('OfficeFileViewer — xlsx family', () => {
  it('constructs XlsxViewer on a container element, not a canvas, with no external toolbar', async () => {
    await renderViewer({ kind: 'xlsx', path: '/ws/book.xlsx' })
    expect(silurus.created).toHaveLength(1)
    const record = viewerAt(0)
    expect(record.family).toBe('xlsx')
    // The viewer owns its canvas/sheet-bar/zoom-slider inside the container:
    // the host is the root div's only child (the sheet family has no toolbar).
    const host = container!.firstElementChild?.firstElementChild
    expect(record.target).toBe(host)
    expect(record.target).not.toBe(container!.querySelector('canvas'))
    expect(container!.querySelector('canvas')).toBeNull()
    expect(record.options.showZoomSlider).toBe(true)
    expect(container!.querySelector('[aria-label="Zoom in"]')).toBeNull()
    // No resize observer for the sheet family (no external toolbar to keep
    // fitted — the viewer manages its own canvas).
    expect(silurus.autoResize).not.toHaveBeenCalled()
    expect(record.viewer.load).toHaveBeenCalledTimes(1)
  })

  it('ods passes the ODS reader as a source option', async () => {
    await renderViewer({ kind: 'ods', path: '/ws/book.ods' })
    expect(viewerAt(0).family).toBe('xlsx')
    expect(viewerAt(0).options.ods).toBe(READERS.ods)
  })
})

describe('OfficeFileViewer — failures', () => {
  it('a typed unsupported-content rejection shows the conversion notice over an always-mounted canvas', async () => {
    silurus.state.failWith = Object.assign(
      new Error('m:oMath outside the reader subset'),
      { code: 'unsupported-content' },
    )
    await renderViewer()
    const alert = container!.querySelector('[role="alert"]')
    expect(alert?.textContent).toContain('outside the supported subset')
    // The notice is an overlay: the canvas/host tree STAYS mounted (so the
    // load effect's captured refs stay live for a data-URL change), while
    // the failed viewer itself is destroyed.
    expect(container!.querySelector('canvas')).not.toBeNull()
    expect(viewerAt(0).viewer.destroy).toHaveBeenCalledTimes(1)
  })

  it('recovers when the data URL changes after a failed load — no stuck loading', async () => {
    // The bug this pins: an error branch that REPLACED the tree left the
    // re-run effect's captured refs null (the render after the data-URL
    // change still showed the error branch), so the reload silently
    // early-returned and the pane was stuck on the loading overlay forever.
    // Reachable in production: a document tab whose load failed, then the
    // file is rewritten on disk → the silent tree-change refresh fetches a
    // new data URL for the same mounted viewer.
    silurus.state.failWith = Object.assign(new Error('first load failed'), { code: 'not-ooxml' })
    await renderViewer()
    expect(container!.querySelector('[role="alert"]')).not.toBeNull()

    // The file is rewritten on disk → the loader hands the same mounted
    // viewer a new data URL and the load now succeeds.
    silurus.state.failWith = null
    await act(async () => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={SECOND_DATA_URL} path="/ws/report.docx" />,
      )
    })
    await act(async () => {})
    // The failed viewer was destroyed and a fresh one loaded the new bytes.
    expect(silurus.created).toHaveLength(2)
    expect(viewerAt(0).viewer.destroy).toHaveBeenCalledTimes(1)
    const source = viewerAt(1).viewer.load.mock.calls[0]?.[0]
    expect(new TextDecoder().decode(source as ArrayBuffer)).toBe('second document')
    // Ready again — the notice is gone and the pager shows the new document.
    expect(container!.querySelector('[role="alert"]')).toBeNull()
    expect(container!.textContent).toContain('Page 1 of 3')
  })

  it('an untyped load rejection shows the generic notice', async () => {
    silurus.state.failWith = new Error('some opaque worker failure')
    await renderViewer()
    const alert = container!.querySelector('[role="alert"]')
    expect(alert?.textContent).toBe('This document could not be previewed.')
  })

  it('the onError option surfaces background failures as the same notice', async () => {
    await renderViewer()
    await act(async () => {
      ;(viewerAt(0).options.onError as (e: Error) => void)(
        Object.assign(new Error('late page render'), { code: 'parser-crashed' }),
      )
    })
    const alert = container!.querySelector('[role="alert"]')
    expect(alert?.textContent).toContain('could not be processed')
  })
})

describe('OfficeFileViewer — cancelled runs', () => {
  it('constructs nothing when unmounted while the lazy import is still resolving', async () => {
    // Sync acts: the effect starts the run (suspended on the lazy import),
    // the unmount's cleanup cancels it, and only then do the microtasks
    // settle — the run must bail before constructing anything.
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={DOCX_DATA_URL} path="/ws/a.docx" />,
      )
    })
    act(() => {
      root!.unmount()
    })
    await act(async () => {})
    // The import DID resolve (factory ran) — the guard, not a stuck import,
    // is what kept the viewer from being constructed.
    expect(silurus.state.factoryRuns).toBeGreaterThan(0)
    expect(silurus.created).toHaveLength(0)
  })

  it('a remount after a cancelled run constructs the viewer again', async () => {
    // The StrictMode remount shape — the first run cancelled while its
    // import was in flight, then a fresh mount — without an actual
    // <StrictMode> wrapper: two concurrent dynamic imports of the same
    // mocked entry race Vitest's mock registry (one import falls through to
    // the real WASM package), so the double mount is simulated as
    // mount → unmount → mount over one module cache.
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    act(() => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={DOCX_DATA_URL} path="/ws/a.docx" />,
      )
    })
    // Unmount before the in-flight import resolves: run 1 is cancelled and
    // constructs nothing.
    act(() => {
      root!.unmount()
    })
    await act(async () => {})
    expect(silurus.created).toHaveLength(0)
    // Remount after the import resolved: a fresh run constructs again (a
    // new root — an unmounted root cannot be re-rendered).
    act(() => {
      container!.remove()
    })
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    await act(async () => {
      root!.render(
        <OfficeFileViewer kind="docx" dataUrl={DOCX_DATA_URL} path="/ws/a.docx" />,
      )
    })
    await act(async () => {})
    expect(silurus.created).toHaveLength(1)
    expect(viewerAt(0).viewer.load).toHaveBeenCalledTimes(1)
    act(() => {
      root!.unmount()
    })
    expect(viewerAt(0).viewer.destroy).toHaveBeenCalledTimes(1)
  })
})

describe('officePreviewErrorMessage', () => {
  it('maps the typed codes to product-level messages', () => {
    const message = (code: string): string =>
      officePreviewErrorMessage(Object.assign(new Error('diag'), { code }))
    expect(message('unsupported-content')).toContain('outside the supported subset')
    expect(message('not-ooxml')).toContain('not a readable Office or OpenDocument package')
    expect(message('encrypted')).toContain('password-protected')
    expect(message('ooxml-resource-limit')).toContain('too large or complex')
    expect(message('font-source-limit')).toContain('font resource')
    expect(message('ooxml-decoded-image-limit')).toContain('image that cannot be previewed')
    expect(message('ooxml-tiff-decode')).toContain('image that cannot be previewed')
    expect(message('parser-crashed')).toContain('could not be processed')
    expect(message('some-future-code')).toBe('This document could not be previewed.')
  })

  it('falls back to the generic sentence for untyped errors', () => {
    expect(officePreviewErrorMessage(new Error('opaque'))).toBe(
      'This document could not be previewed.',
    )
    expect(officePreviewErrorMessage(null)).toBe('This document could not be previewed.')
  })
})
