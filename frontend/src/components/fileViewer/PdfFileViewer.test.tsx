// @vitest-environment jsdom
// PdfFileViewer — renders a PDF data URL with page navigation, zoom and
// fit-to-width, behind the pdf.js worker gate.
//
// react-pdf is fully mocked (Document/Page as lightweight stand-ins that
// capture their props); the worker gate is a controllable promise. The
// component's own contract is what is pinned here: the data URL is decoded
// to bytes, the toolbar drives navigation/zoom/fit, a damaged PDF surfaces a
// readable notice instead of a crash, and a document swap resets the camera.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

// Captured props of the most recent <Document> / <Page> renders (the mocks
// store them here so tests can fire onLoadSuccess / onLoadError /
// onRenderError and inspect `file`).
const { reactPdfDocumentProps, reactPdfPageProps, ensurePdfWorkerMock, openExternalUrlMock } = vi.hoisted(() => ({
  reactPdfDocumentProps: {
    current: null as Record<string, unknown> | null,
  },
  reactPdfPageProps: {
    current: null as Record<string, unknown> | null,
  },
  ensurePdfWorkerMock: vi.fn(),
  openExternalUrlMock: vi.fn(),
}))

vi.mock('react-pdf', () => ({
  Document: (props: {
    children?: React.ReactNode
    inputRef?: React.Ref<HTMLDivElement | null>
  }) => {
    reactPdfDocumentProps.current = props as unknown as Record<string, unknown>
    return <div data-testid="pdf-document" ref={props.inputRef}>{props.children}</div>
  },
  Page: (props: { pageNumber: number; scale?: number }) => {
    reactPdfPageProps.current = props as unknown as Record<string, unknown>
    return <div data-testid="pdf-page" data-page={props.pageNumber} data-scale={props.scale} />
  },
}))
vi.mock('@/lib/pdfWorker', () => ({
  ensurePdfWorkerConfigured: ensurePdfWorkerMock,
}))
// The external-URL dispatch seam the annotation-link interception uses.
vi.mock('@/api/runtime', () => ({
  openExternalURL: openExternalUrlMock,
}))

import { PdfFileViewer } from './PdfFileViewer'

// A minimal (invalid, but byte-wise real) PDF payload: "%PDF".
const PDF_BYTES = [0x25, 0x50, 0x44, 0x46]
const PDF_DATA_URL = `data:application/pdf;base64,${btoa(String.fromCharCode(...PDF_BYTES))}`
const OTHER_BYTES = [0x01, 0x02, 0x03]
const OTHER_DATA_URL = `data:application/pdf;base64,${btoa(String.fromCharCode(...OTHER_BYTES))}`

/** Minimal stand-in for the PDFDocumentProxy the component consumes. */
function makePdf(numPages: number, page1Width = 612): object {
  return {
    numPages,
    getPage: vi.fn().mockResolvedValue({
      getViewport: vi.fn().mockReturnValue({ width: page1Width, height: 792 }),
    }),
  }
}

async function fireLoadSuccess(pdf: object): Promise<void> {
  await act(async () => {
    const cb = reactPdfDocumentProps.current?.onLoadSuccess as ((pdf: object) => void) | undefined
    cb?.(pdf)
  })
}

async function fireLoadError(error: Error): Promise<void> {
  await act(async () => {
    const cb = reactPdfDocumentProps.current?.onLoadError as ((error: Error) => void) | undefined
    cb?.(error)
  })
}

let root: Root | null = null
let container: HTMLDivElement | null = null

async function renderViewer(dataUrl = PDF_DATA_URL, path = '/ws/docs/report.pdf'): Promise<void> {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  await act(async () => {
    root!.render(<PdfFileViewer dataUrl={dataUrl} path={path} />)
  })
}

function text(): string {
  return container?.textContent ?? ''
}

function pageIndicator(): string {
  return container?.querySelector('[aria-live="polite"]')?.textContent?.trim() ?? ''
}

function zoomPercentage(): string {
  const spans = container?.querySelectorAll('[aria-live="polite"]')
  return spans && spans.length > 1 ? (spans[1]?.textContent?.trim() ?? '') : ''
}

function clickByLabel(label: string): void {
  const btn = container?.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)
  if (!btn) throw new Error(`button "${label}" not found`)
  act(() => {
    btn.click()
  })
}

function isDisabled(label: string): boolean {
  const btn = container?.querySelector<HTMLButtonElement>(`[aria-label="${label}"]`)
  if (!btn) throw new Error(`button "${label}" not found`)
  return btn.disabled
}

function documentEl(): HTMLDivElement | null {
  return container?.querySelector<HTMLDivElement>('[data-testid="pdf-document"]') ?? null
}

/** Override the scroll container's layout width (jsdom reports 0). */
function setScrollWidth(width: number): void {
  const el = documentEl()
  if (!el) throw new Error('pdf-document element not rendered')
  Object.defineProperty(el, 'clientWidth', { value: width, configurable: true })
}

beforeEach(() => {
  ensurePdfWorkerMock.mockReset()
  ensurePdfWorkerMock.mockResolvedValue('worker')
  openExternalUrlMock.mockReset()
  reactPdfDocumentProps.current = null
  reactPdfPageProps.current = null
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  root = null
  container = null
  reactPdfDocumentProps.current = null
  reactPdfPageProps.current = null
})

describe('PdfFileViewer — document wiring', () => {
  it('decodes the data URL into bytes for react-pdf and disables internal suspense', async () => {
    await renderViewer()
    const file = reactPdfDocumentProps.current?.file as { data: Uint8Array }
    expect(file).toBeDefined()
    expect(file.data).toBeInstanceOf(Uint8Array)
    expect(Array.from(file.data)).toEqual(PDF_BYTES)
    // Internal suspense would unmount the toolbar on every load — the
    // component manages loading itself.
    expect(reactPdfDocumentProps.current?.suspense).toBe(false)
  })

  it('opens annotation links in a new target (never navigates the app webview)', async () => {
    await renderViewer()
    expect(reactPdfDocumentProps.current?.externalLinkTarget).toBe('_blank')
  })

  it('routes annotation-layer external links through openExternalURL, leaving internal links alone', async () => {
    await renderViewer()
    const doc = documentEl()
    if (!doc) throw new Error('pdf-document element not rendered')
    // pdf.js' annotation layer would render these anchors; simulate them
    // inside the document subtree the component's capture handler guards.
    const internal = document.createElement('a')
    internal.setAttribute('href', '#page=3')
    doc.appendChild(internal)
    const external = document.createElement('a')
    external.setAttribute('href', 'https://example.com/paper')
    doc.appendChild(external)

    // Internal in-document navigation stays with pdf.js' own handlers.
    act(() => {
      internal.click()
    })
    expect(openExternalUrlMock).not.toHaveBeenCalled()
    // External-scheme links go to the system browser (the Wails webview
    // ignores target="_blank" or would open the page inside itself).
    act(() => {
      external.click()
    })
    expect(openExternalUrlMock).toHaveBeenCalledTimes(1)
    expect(openExternalUrlMock).toHaveBeenCalledWith('https://example.com/paper')
  })

  it('hardens the pdf.js engine options (SECURITY.md ASI04)', async () => {
    await renderViewer()
    // eval is never available to untrusted font/PostScript payloads; the
    // engine is pinned against fetching bytes or resources on its own; and
    // no external font URL (cMapUrl / standardFontDataUrl) may ever appear.
    const options = reactPdfDocumentProps.current?.options as Record<string, unknown> | undefined
    expect(options).toBeDefined()
    expect(options).toEqual({
      isEvalSupported: false,
      disableAutoFetch: true,
      disableStream: true,
    })
  })

  it('renders the toolbar: navigation, page indicator, zoom and fit', async () => {
    await renderViewer()
    expect(container?.querySelector('[aria-label="Previous page"]')).not.toBeNull()
    expect(container?.querySelector('[aria-label="Next page"]')).not.toBeNull()
    expect(container?.querySelector('[aria-label="Zoom out"]')).not.toBeNull()
    expect(container?.querySelector('[aria-label="Zoom in"]')).not.toBeNull()
    expect(container?.querySelector('[aria-label="Fit PDF to width"]')).not.toBeNull()
  })
})

describe('PdfFileViewer — worker gate', () => {
  it('shows a spinner until the worker configuration settles, then the viewer', async () => {
    let resolveWorker: (() => void) | null = null
    ensurePdfWorkerMock.mockImplementation(
      () => new Promise<void>((res) => { resolveWorker = res }),
    )
    container = document.createElement('div')
    document.body.appendChild(container)
    root = createRoot(container)
    await act(async () => {
      root!.render(<PdfFileViewer dataUrl={PDF_DATA_URL} path="/ws/docs/report.pdf" />)
    })
    expect(documentEl()).toBeNull()

    await act(async () => {
      resolveWorker?.()
    })
    expect(documentEl()).not.toBeNull()
  })

  it('shows a readable notice when worker configuration fails', async () => {
    ensurePdfWorkerMock.mockRejectedValue(new Error('boom'))
    await renderViewer()
    expect(text()).toContain('PDF support failed to initialize.')
    expect(documentEl()).toBeNull()
  })
})

describe('PdfFileViewer — page navigation', () => {
  it('reports the page count and navigates forward and backward with clamping', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(5))

    expect(pageIndicator()).toBe('1 / 5')
    expect(isDisabled('Previous page')).toBe(true)
    expect(isDisabled('Next page')).toBe(false)

    clickByLabel('Next page')
    clickByLabel('Next page')
    expect(pageIndicator()).toBe('3 / 5')
    expect(
      container?.querySelector('[data-testid="pdf-page"]')?.getAttribute('data-page'),
    ).toBe('3')

    clickByLabel('Previous page')
    expect(pageIndicator()).toBe('2 / 5')

    // Clamp at the last page and disable next there.
    clickByLabel('Next page')
    clickByLabel('Next page')
    clickByLabel('Next page')
    expect(pageIndicator()).toBe('5 / 5')
    expect(isDisabled('Next page')).toBe(true)
  })

  it('resets page and count when the data URL changes', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(5))
    clickByLabel('Next page')
    clickByLabel('Next page')
    expect(pageIndicator()).toBe('3 / 5')

    await act(async () => {
      root!.render(<PdfFileViewer dataUrl={OTHER_DATA_URL} path="/ws/docs/report.pdf" />)
    })
    // Fresh document: first page, no stale page count (indicator pending).
    expect(pageIndicator()).toBe('1 / …')
    expect(
      container?.querySelector('[data-testid="pdf-page"]')?.getAttribute('data-page'),
    ).toBe('1')
    // The new bytes are handed to react-pdf.
    const file = reactPdfDocumentProps.current?.file as { data: Uint8Array }
    expect(Array.from(file.data)).toEqual(OTHER_BYTES)
  })
})

describe('PdfFileViewer — zoom and fit', () => {
  it('zooms in and out from the toolbar, updating the live percentage', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(2))

    expect(zoomPercentage()).toBe('100%')
    clickByLabel('Zoom in')
    expect(zoomPercentage()).toBe('125%')
    clickByLabel('Zoom out')
    expect(zoomPercentage()).toBe('100%')
  })

  it('fit-to-width recomputes the scale from the scroll width', async () => {
    await renderViewer()
    // Page 1 is 612pt wide at scale 1; the scroll area offers 944 layout px
    // minus 32px margin → 912/612 ≈ 149%.
    await fireLoadSuccess(makePdf(2, 612))
    setScrollWidth(944)

    // Manual zoom first (leaves fit mode), then fit back to the width.
    clickByLabel('Zoom in')
    expect(zoomPercentage()).toBe('125%')
    clickByLabel('Fit PDF to width')
    await act(async () => {})
    expect(zoomPercentage()).toBe('149%')
    const renderedScale = Number(
      container?.querySelector('[data-testid="pdf-page"]')?.getAttribute('data-scale'),
    )
    expect(renderedScale).toBeCloseTo(912 / 612, 5)
  })
})

describe('PdfFileViewer — failure handling', () => {
  it('shows a readable notice when the PDF cannot be parsed, without crashing', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(2))
    expect(documentEl()).not.toBeNull()

    await fireLoadError(new Error('Invalid PDF structure'))
    expect(text()).toContain('Could not display report.pdf.')
    expect(text()).toContain('The file may be damaged or in an unsupported format.')
    expect(text()).toContain('Invalid PDF structure')
    // The viewer (and its toolbar) is replaced by the notice, not left broken.
    expect(documentEl()).toBeNull()
    expect(container?.querySelector('[aria-label="Next page"]')).toBeNull()
  })

  it('shows a notice when a page fails to render (e.g. a pdf.js internal limit)', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(2))

    const onRenderError = reactPdfPageProps.current?.onRenderError as
      | ((error: Error) => void)
      | undefined
    expect(typeof onRenderError).toBe('function')
    await act(async () => {
      onRenderError?.(new Error('Image exceeds the maximum supported size'))
    })

    expect(container?.querySelector('[data-testid="pdf-page"]')).toBeNull()
    expect(text()).toContain('Could not display page 1 of report.pdf.')
    expect(text()).toContain('Image exceeds the maximum supported size')

    // Navigating to another page clears the failed-page notice and retries.
    clickByLabel('Next page')
    expect(container?.querySelector('[data-testid="pdf-page"]')).not.toBeNull()
    expect(text()).not.toContain('Could not display page')
  })

  it('retries the same failed page from the error notice', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(2))

    const onRenderError = reactPdfPageProps.current?.onRenderError as
      | ((error: Error) => void)
      | undefined
    await act(async () => {
      onRenderError?.(new Error('Transient render failure'))
    })
    expect(container?.querySelector('[data-testid="pdf-page"]')).toBeNull()
    const retry = Array.from(container?.querySelectorAll<HTMLButtonElement>('button') ?? []).find(
      (b) => b.textContent?.trim() === 'Retry',
    )
    expect(retry).toBeDefined()

    act(() => {
      retry!.click()
    })
    expect(container?.querySelector('[data-testid="pdf-page"]')).not.toBeNull()
    expect(text()).not.toContain('Could not display page')
  })

  it('clears a scale-dependent page failure when the zoom changes', async () => {
    await renderViewer()
    await fireLoadSuccess(makePdf(2))

    const onRenderError = reactPdfPageProps.current?.onRenderError as
      | ((error: Error) => void)
      | undefined
    await act(async () => {
      onRenderError?.(new Error('Image exceeds the maximum supported size'))
    })
    expect(container?.querySelector('[data-testid="pdf-page"]')).toBeNull()

    clickByLabel('Zoom out')
    const page = container?.querySelector('[data-testid="pdf-page"]')
    expect(page).not.toBeNull()
    expect(text()).not.toContain('Could not display page')
    expect(Number(page?.getAttribute('data-scale'))).toBeCloseTo(0.8, 5)
  })
})
