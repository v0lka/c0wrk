// @vitest-environment jsdom
// IWorkFileViewer — extracts the embedded QuickLook preview PDF from an
// iWork file (pages/numbers/key) and renders it through PdfFileViewer.
//
// iwork-preview is fully mocked at the module boundary — null / bytes /
// throw is the library's whole contract surface — and PdfFileViewer is a
// stand-in capturing the re-encoded data URL. What is pinned here is this
// component's own contract: the data URL is decoded to bytes before
// extraction, a null result renders the friendly no-preview notice (never
// the generic "Unsupported file format"), a thrown error renders the error
// notice with its reason, and the extracted bytes are re-encoded into the
// PDF data URL the reused viewer consumes.

import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act } from 'react'
import { createRoot, type Root } from 'react-dom/client'

const { extractPreviewPdfMock } = vi.hoisted(() => ({
  extractPreviewPdfMock: vi.fn(),
}))

vi.mock('iwork-preview', () => ({
  extractPreviewPdf: extractPreviewPdfMock,
}))
// The reused PDF viewer is intercepted the same way — its own test file
// covers the react-pdf lifecycle; here it is the sink for extracted bytes.
vi.mock('@/components/fileViewer/PdfFileViewer', () => ({
  PdfFileViewer: ({ dataUrl, path }: { dataUrl: string; path: string }) => (
    <div data-testid="pdf-viewer" data-src={dataUrl} data-path={path} />
  ),
}))

import { IWorkFileViewer } from './IWorkFileViewer'

/** Base64 data URL for a byte payload (self-consistent: no hand-decoding). */
function bytesToDataUrl(mime: string, bytes: number[]): string {
  return `data:${mime};base64,${btoa(String.fromCharCode(...bytes))}`
}

// A real iWork package opens with the zip local-file-header magic
// ("PK\x03\x04"); its embedded preview opens with the PDF magic ("%PDF").
const PAGES_PATH = '/ws/docs/scan.pages'
const IWORK_BYTES = [0x50, 0x4b, 0x03, 0x04]
const IWORK_DATA_URL = bytesToDataUrl('application/x-iwork-pages-sffpages', IWORK_BYTES)
const OTHER_BYTES = [0x50, 0x4b, 0x03, 0x04, 0x08]
const OTHER_DATA_URL = bytesToDataUrl('application/x-iwork-numbers-sffnumbers', OTHER_BYTES)
const PDF_BYTES = new Uint8Array([0x25, 0x50, 0x44, 0x46])
const PDF_DATA_URL = bytesToDataUrl('application/pdf', [0x25, 0x50, 0x44, 0x46])
const INVALID_BASE64_URL = 'data:application/x-iwork-pages-sffpages;base64,%%%'

let root: Root | null = null
let container: HTMLDivElement | null = null

async function renderViewer(
  dataUrl: string = IWORK_DATA_URL,
  path: string = PAGES_PATH,
): Promise<void> {
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  await act(async () => {
    root!.render(<IWorkFileViewer dataUrl={dataUrl} path={path} />)
  })
}

function text(): string {
  return container?.textContent ?? ''
}

function pdfViewer(): Element | null {
  return container?.querySelector('[data-testid="pdf-viewer"]') ?? null
}

beforeEach(() => {
  extractPreviewPdfMock.mockReset()
  // Default: no embedded preview (the null branch of the library contract).
  extractPreviewPdfMock.mockReturnValue(null)
})

afterEach(() => {
  act(() => {
    root?.unmount()
  })
  container?.remove()
  root = null
  container = null
})

describe('IWorkFileViewer — extracted preview renders as a PDF', () => {
  it('decodes the data URL to bytes before calling extractPreviewPdf', async () => {
    extractPreviewPdfMock.mockReturnValue(PDF_BYTES)
    await renderViewer()
    expect(extractPreviewPdfMock).toHaveBeenCalledTimes(1)
    expect(extractPreviewPdfMock).toHaveBeenCalledWith(new Uint8Array(IWORK_BYTES))
  })

  it('renders the extracted preview through PdfFileViewer with re-encoded bytes', async () => {
    extractPreviewPdfMock.mockReturnValue(PDF_BYTES)
    await renderViewer(IWORK_DATA_URL, PAGES_PATH)
    const el = pdfViewer()
    expect(el).not.toBeNull()
    expect(el?.getAttribute('data-src')).toBe(PDF_DATA_URL)
    expect(el?.getAttribute('data-path')).toBe(PAGES_PATH)
  })

  it('re-extracts when the dataUrl prop swaps documents', async () => {
    extractPreviewPdfMock.mockReturnValue(PDF_BYTES)
    await renderViewer(IWORK_DATA_URL, PAGES_PATH)
    expect(pdfViewer()).not.toBeNull()

    extractPreviewPdfMock.mockReturnValue(null)
    await act(async () => {
      root!.render(<IWorkFileViewer dataUrl={OTHER_DATA_URL} path="/ws/docs/budget.numbers" />)
    })
    expect(extractPreviewPdfMock).toHaveBeenCalledTimes(2)
    expect(extractPreviewPdfMock).toHaveBeenLastCalledWith(new Uint8Array(OTHER_BYTES))
    expect(pdfViewer()).toBeNull()
    expect(text()).toContain('budget.numbers contains no embedded preview')
  })
})

describe('IWorkFileViewer — no embedded preview', () => {
  it('renders a friendly notice explaining why there is no preview', async () => {
    extractPreviewPdfMock.mockReturnValue(null)
    await renderViewer()
    expect(pdfViewer()).toBeNull()
    expect(text()).toContain('scan.pages contains no embedded preview')
    expect(text()).toContain('Include Preview in Document')
    expect(text()).toContain('iWork ’09 or earlier never contained a preview')
    // The library's size guard drops an oversized preview and reports null —
    // the notice must not claim the file simply has no preview.
    expect(text()).toContain("exceeds the extractor's size limit")
  })

  it('never falls back to the generic unsupported-format notice', async () => {
    extractPreviewPdfMock.mockReturnValue(null)
    await renderViewer()
    expect(text()).not.toContain('Unsupported file format')
  })
})

describe('IWorkFileViewer — extraction failures', () => {
  it('renders the error notice with the reason when extraction throws', async () => {
    extractPreviewPdfMock.mockImplementation(() => {
      throw new Error('unzip failed')
    })
    await renderViewer()
    expect(pdfViewer()).toBeNull()
    expect(text()).toContain('Could not extract the preview from scan.pages')
    expect(text()).toContain('The file may be damaged or in an unsupported format')
    expect(text()).toContain('unzip failed')
  })

  it('stringifies a non-Error thrown value as the reason', async () => {
    extractPreviewPdfMock.mockImplementation(() => {
      throw 'weird failure'
    })
    await renderViewer()
    expect(pdfViewer()).toBeNull()
    expect(text()).toContain('weird failure')
  })

  it('routes a malformed data URL to the error notice without calling the extractor', async () => {
    // atob rejects the invalid base64 payload during decode, before any
    // zip machinery runs — the error branch owns this failure too.
    await renderViewer(INVALID_BASE64_URL, PAGES_PATH)
    expect(pdfViewer()).toBeNull()
    expect(text()).toContain('Could not extract the preview from scan.pages')
    expect(extractPreviewPdfMock).not.toHaveBeenCalled()
  })
})
