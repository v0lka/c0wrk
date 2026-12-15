import { useCallback, useEffect, useMemo, useRef, useState, type MouseEvent } from 'react'
import { ChevronLeft, ChevronRight, FileWarning, Loader2, Maximize, ZoomIn, ZoomOut } from 'lucide-react'
import type { PDFDocumentProxy } from 'pdfjs-dist'
import { Document, Page } from 'react-pdf'
import { Button } from '@/components/ui/button'
import { openExternalURL } from '@/api/runtime'
import { dataUrlToBytes } from '@/lib/dataUrl'
import { fileNameFromPath } from '@/lib/fileViewerUtils'
import { isExternalUrl } from '@/lib/localFileLink'
import { ensurePdfWorkerConfigured } from '@/lib/pdfWorker'
import 'react-pdf/dist/Page/AnnotationLayer.css'
import 'react-pdf/dist/Page/TextLayer.css'

interface PdfFileViewerProps {
  /** Base64 `data:` URL of the PDF bytes (from ReadDocumentAsDataURL). */
  dataUrl: string
  /** Full file path — used in the failure notice. */
  path: string
}

/** Zoom multiplier per zoom-in / zoom-out click (image-viewer parity). */
const ZOOM_STEP = 1.25
const MIN_SCALE = 0.1
const MAX_SCALE = 5
/** Horizontal padding around the page inside the scroll area (p-4). */
const PAGE_MARGIN = 16

/**
 * pdf.js engine hardening (SECURITY.md, ASI04 — untrusted document bytes).
 *
 * - `isEvalSupported: false` — the pinned pdfjs-dist (6.5.438, via
 *   react-pdf 11) removed the eval path upstream: the PostScript-calculator
 *   `eval` optimization no longer exists in the shipped `pdf.mjs` /
 *   `pdf.worker.mjs`, and the option is absent from its types. Keeping the
 *   flag pinned here is deliberate belt-and-suspenders: it is inert on this
 *   exact pin, but a dependency bump that reintroduces the option (or an
 *   engine swap) inherits the hardened value instead of the default.
 * - `disableAutoFetch`/`disableStream` — the only byte source the viewer
 *   ever hands pdf.js is the decoded `Uint8Array` (no URL, no range
 *   transport), so the engine structurally cannot fetch; the flags pin that
 *   posture for any future loading change.
 * - `cMapUrl` and `standardFontDataUrl` are deliberately NEVER set: without
 *   them pdf.js falls back to system fonts instead of fetching CJK
 *   c-maps / standard-14 fonts over the network, so no document can make
 *   the webview issue a request.
 *
 * Module-level (identity-stable) on purpose: react-pdf keys its document
 * cache on the `options` object identity and warns on value-equal-but-not-
 * referentially-equal options.
 */
const PDF_HARDENING_OPTIONS = {
  isEvalSupported: false,
  disableAutoFetch: true,
  disableStream: true,
} as const

function clampScale(scale: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, scale))
}

/** Centered spinner reused for the worker gate and the document parse phase. */
function Spinner() {
  return (
    <div className="flex items-center justify-center p-8">
      <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
    </div>
  )
}

/**
 * PdfFileViewer renders a PDF file in the file-viewer pane.
 *
 * Bytes arrive as a base64 data URL (the loader's `documentDataUrl`) and are
 * decoded to a `Uint8Array` for react-pdf's `<Document>`. The toolbar offers
 * page navigation ("N / M"), zoom out / live percentage / zoom in, and
 * fit-to-width — the initial view, re-applied on resize while active and
 * restored by the fit button; any manual zoom leaves fit mode.
 *
 * The pdf.js worker is configured (worker, or main-thread fallback for
 * webviews that refuse custom-scheme workers) before the first render — see
 * `lib/pdfWorker`. A damaged or unparseable PDF surfaces as a readable
 * notice through `onLoadError` instead of crashing the pane.
 */
export function PdfFileViewer({ dataUrl, path }: PdfFileViewerProps) {
  const scrollRef = useRef<HTMLDivElement>(null)

  // `pending` until the pdf.js worker setup resolves; `failed` renders a
  // notice instead of the viewer.
  const [workerState, setWorkerState] = useState<'pending' | 'ready' | 'failed'>('pending')
  const [numPages, setNumPages] = useState<number | null>(null)
  const [pageNumber, setPageNumber] = useState(1)
  /** Page-1 viewport width at scale 1 — the denominator of fit-to-width. */
  const [baseWidth, setBaseWidth] = useState<number | null>(null)
  const [scale, setScale] = useState(1)
  const [fitWidth, setFitWidth] = useState(true)
  /** Parse-failure reason from `onLoadError`, rendered in the failure notice. */
  const [loadReason, setLoadReason] = useState<string | null>(null)
  /** Page-level failure reason (e.g. a pdf.js internal render limit). */
  const [pageError, setPageError] = useState<string | null>(null)
  /** Remount nonce for the page retry action (a fresh `<Page>` attempt). */
  const [pageAttempt, setPageAttempt] = useState(0)

  useEffect(() => {
    let cancelled = false
    setWorkerState('pending')
    ensurePdfWorkerConfigured().then(
      () => {
        if (!cancelled) setWorkerState('ready')
      },
      () => {
        if (!cancelled) setWorkerState('failed')
      },
    )
    return () => {
      cancelled = true
    }
  }, [])

  // A new document resets the camera: first page, no stale page count or
  // parse error, and back to the fit-to-width default.
  useEffect(() => {
    setPageNumber(1)
    setNumPages(null)
    setBaseWidth(null)
    setLoadReason(null)
    setFitWidth(true)
    setScale(1)
  }, [dataUrl])

  // A failed page clears on navigation, a new document, or a zoom/fit change
  // — so a page that tripped a scale-dependent pdf.js internal limit (e.g. an
  // image-size cap at a large zoom) retries automatically when the user zooms
  // out, and navigation never keeps a stale failure.
  useEffect(() => {
    setPageError(null)
  }, [pageNumber, dataUrl, scale, fitWidth])

  // Explicit retry from the page-error notice: clears the failure and bumps
  // the mount nonce so the same page is attempted again at the same camera.
  const retryPage = useCallback(() => {
    setPageError(null)
    setPageAttempt((n) => n + 1)
  }, [])

  // Memoized: with `suspense={false}` react-pdf reloads the document whenever
  // the `file` object identity changes.
  const file = useMemo(() => ({ data: dataUrlToBytes(dataUrl) }), [dataUrl])

  const handleLoadSuccess = useCallback((pdf: PDFDocumentProxy) => {
    setNumPages(pdf.numPages)
    setLoadReason(null)
    // Fit-to-width needs the unzoomed page width; a failure here is non-fatal
    // (manual zoom keeps working, fit simply never engages).
    pdf
      .getPage(1)
      .then((page) => {
        setBaseWidth(page.getViewport({ scale: 1 }).width)
      })
      .catch(() => undefined)
  }, [])

  const handleLoadError = useCallback((error: Error) => {
    setLoadReason(error.message || 'Unknown error')
  }, [])

  const handlePageError = useCallback((error: Error) => {
    setPageError(error.message || 'Unknown error')
  }, [])

  // Dispatch pdf.js annotation-layer links (react-pdf's generated anchors)
  // through the app's external-URL channel. A plain `<a target="_blank">` is
  // dead in the Wails webview — silently ignored or opened inside the
  // webview, which cannot render arbitrary web pages — so external-scheme
  // anchor clicks are captured here and routed through `openExternalURL`
  // (`runtime.BrowserOpenURL` → the system browser), the same rule the
  // markdown link component applies. Internal in-document links (`#page=…`,
  // no scheme) are left to pdf.js' own handlers.
  const handleAnnotationLinkClick = useCallback((event: MouseEvent<HTMLDivElement>) => {
    const anchor = (event.target as HTMLElement | null)?.closest('a[href]')
    if (!anchor) return
    // getAttribute keeps the RAW href: the document's literal spelling.
    const href = anchor.getAttribute('href')
    if (href === null || !isExternalUrl(href)) return
    event.preventDefault()
    openExternalURL(href)
  }, [])

  const fitToWidth = useCallback(() => {
    const container = scrollRef.current
    if (!container || baseWidth === null) return
    const available = container.clientWidth - PAGE_MARGIN * 2
    if (available <= 0 || baseWidth <= 0) return
    setScale(clampScale(available / baseWidth))
  }, [baseWidth])

  // (Re)fit whenever fit mode is (re)activated or the page geometry arrives.
  useEffect(() => {
    if (fitWidth) fitToWidth()
  }, [fitWidth, baseWidth, fitToWidth])

  // Keep fitting while the pane is resized (guarded: jsdom ships no
  // ResizeObserver; fit then simply recomputes on input changes).
  useEffect(() => {
    if (!fitWidth || baseWidth === null) return undefined
    const container = scrollRef.current
    if (!container || typeof ResizeObserver === 'undefined') return undefined
    const observer = new ResizeObserver(() => fitToWidth())
    observer.observe(container)
    return () => observer.disconnect()
  }, [fitWidth, baseWidth, fitToWidth])

  const goPrev = useCallback(() => {
    setPageNumber((p) => Math.max(1, p - 1))
  }, [])

  const goNext = useCallback(() => {
    setPageNumber((p) => (numPages === null ? p : Math.min(numPages, p + 1)))
  }, [numPages])

  const zoomBy = useCallback((factor: number) => {
    setFitWidth(false)
    setScale((s) => clampScale(s * factor))
  }, [])

  if (workerState === 'failed') {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-4 text-muted-foreground">
        <FileWarning className="size-8" />
        <p className="text-center text-sm">PDF support failed to initialize.</p>
        <p className="text-center text-xs">Try reopening the file or restarting the app.</p>
      </div>
    )
  }

  if (workerState === 'pending') {
    return (
      <div className="flex-1 flex items-center justify-center">
        <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
      </div>
    )
  }

  if (loadReason !== null) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-4 text-muted-foreground">
        <FileWarning className="size-8" />
        <p className="text-center text-sm">Could not display {fileNameFromPath(path)}.</p>
        <p className="text-center text-xs">The file may be damaged or in an unsupported format.</p>
        {loadReason && <p className="max-w-md text-center text-xs text-muted-foreground/70">{loadReason}</p>}
      </div>
    )
  }

  return (
    <div
      className="flex flex-1 flex-col min-h-0 overflow-hidden"
      onClickCapture={handleAnnotationLinkClick}
    >
      <div className="flex select-none items-center gap-0.5 border-b border-border bg-background px-2 py-1">
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={goPrev}
          disabled={pageNumber <= 1}
          title="Previous page"
          aria-label="Previous page"
        >
          <ChevronLeft className="size-4" />
        </Button>
        <span
          className="min-w-[7ch] text-center text-xs tabular-nums text-muted-foreground"
          aria-live="polite"
        >
          {numPages === null ? `${pageNumber} / …` : `${pageNumber} / ${numPages}`}
        </span>
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={goNext}
          disabled={numPages === null || pageNumber >= numPages}
          title="Next page"
          aria-label="Next page"
        >
          <ChevronRight className="size-4" />
        </Button>
        <div className="mx-1 h-4 w-px bg-border" />
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={() => zoomBy(1 / ZOOM_STEP)}
          title="Zoom out"
          aria-label="Zoom out"
        >
          <ZoomOut className="size-4" />
        </Button>
        <span
          className="min-w-[4ch] select-none text-center text-xs tabular-nums text-muted-foreground"
          aria-live="polite"
        >
          {`${Math.round(scale * 100)}%`}
        </span>
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={() => zoomBy(ZOOM_STEP)}
          title="Zoom in"
          aria-label="Zoom in"
        >
          <ZoomIn className="size-4" />
        </Button>
        <Button
          variant="ghost"
          size="icon-xs"
          onClick={() => setFitWidth(true)}
          title="Fit to width"
          aria-label="Fit PDF to width"
        >
          <Maximize className="size-4" />
        </Button>
      </div>
      <Document
        file={file}
        inputRef={scrollRef}
        className="flex-1 min-h-0 overflow-auto custom-scrollbar bg-muted/20"
        externalLinkTarget="_blank"
        options={PDF_HARDENING_OPTIONS}
        suspense={false}
        loading={<Spinner />}
        error={null}
        onLoadSuccess={handleLoadSuccess}
        onLoadError={handleLoadError}
      >
        {pageError !== null ? (
          <div className="flex flex-1 flex-col items-center justify-center gap-2 p-8 text-muted-foreground">
            <FileWarning className="size-8" />
            <p className="text-center text-sm">
              Could not display page {pageNumber} of {fileNameFromPath(path)}.
            </p>
            <p className="max-w-md text-center text-xs text-muted-foreground/70">{pageError}</p>
            <Button variant="outline" size="sm" onClick={retryPage}>
              Retry
            </Button>
          </div>
        ) : (
          <div className="flex justify-center p-4">
            <div className="shadow-md">
              <Page
                key={`${pageNumber}:${pageAttempt}`}
                pageNumber={pageNumber}
                scale={scale}
                onLoadError={handlePageError}
                onRenderError={handlePageError}
              />
            </div>
          </div>
        )}
      </Document>
    </div>
  )
}
