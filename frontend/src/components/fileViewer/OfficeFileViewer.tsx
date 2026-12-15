import { useEffect, useRef, useState } from 'react'
import {
  ChevronLeft,
  ChevronRight,
  FileWarning,
  Loader2,
  Maximize,
  ZoomIn,
  ZoomOut,
} from 'lucide-react'
import { Button } from '@/components/ui/button'
import { dataUrlToArrayBuffer } from '@/lib/dataUrl'
import { fileNameFromPath, type DocumentKind } from '@/lib/fileViewerUtils'

/**
 * The document kinds this viewer renders: the Office Open XML trio plus the
 * OpenDocument trio. PDF and iWork are documents too (`DocumentKind`), but
 * they take other renderers/fallbacks — `isOfficeDocumentKind` is the router
 * predicate that separates the silurus-rendered kinds from those.
 */
export type OfficeDocumentKind = Extract<
  DocumentKind,
  'docx' | 'xlsx' | 'pptx' | 'odt' | 'ods' | 'odp'
>

const OFFICE_KINDS: ReadonlySet<DocumentKind> = new Set([
  'docx', 'xlsx', 'pptx', 'odt', 'ods', 'odp',
])

/**
 * Report whether a document kind is rendered by OfficeFileViewer. A type
 * predicate: the router narrows the kind to `OfficeDocumentKind` after it.
 */
// eslint-disable-next-line react-refresh/only-export-components -- routing predicate used by FileViewerContent
export function isOfficeDocumentKind(kind: DocumentKind): kind is OfficeDocumentKind {
  return OFFICE_KINDS.has(kind)
}

/** Kinds whose viewer mounts into a plain container element (workbook family). */
function isSheetFamily(kind: OfficeDocumentKind): boolean {
  return kind === 'xlsx' || kind === 'ods'
}

/**
 * Product-level message for a failed office-document preview, following the
 * library's error contract: branch on the typed `code` field (never the
 * message text, which is diagnostic and may change), keep parser internals
 * out of the UI, and end in one generic sentence for untyped failures.
 */
// eslint-disable-next-line react-refresh/only-export-components -- pure helper unit-tested in this file's tests
export function officePreviewErrorMessage(error: unknown): string {
  const code = (error as { code?: unknown } | null | undefined)?.code
  if (typeof code !== 'string') return 'This document could not be previewed.'
  switch (code) {
    case 'unsupported-content':
      return 'This document uses content outside the supported subset of its format. Convert it to DOCX, XLSX or PPTX to preview it.'
    case 'not-ooxml':
      return 'This file is not a readable Office or OpenDocument package, so it cannot be previewed.'
    case 'encrypted':
    case 'invalid-password':
    case 'unsupported-encryption':
      return 'This document is password-protected and cannot be previewed.'
    case 'ooxml-resource-limit':
      return 'This document is too large or complex to preview.'
    case 'font-source-limit':
      return 'This document references a font resource that exceeds the previewer limit.'
    case 'ooxml-decoded-image-limit':
    case 'ooxml-tiff-decode':
      return 'This document contains an image that cannot be previewed.'
    case 'parser-crashed':
      return 'This document could not be processed.'
    case 'companion-runtime-mismatch':
      return 'The document viewer components are out of sync. Restart the app to fix it.'
    default:
      return 'This document could not be previewed.'
  }
}

/**
 * Structural subset of the silurus viewer API this component drives. The
 * concrete classes differ per family — pages (docx), slides (pptx), sheets
 * (xlsx) — so the per-family members are optional; `load()` and `destroy()`
 * are the contract every viewer implements.
 */
interface ViewerLike {
  load(source: string | ArrayBuffer): Promise<void>
  destroy(): void
  /** DOCX family: current page index (0-based) and final page count. */
  readonly currentPage?: number
  readonly pageCount?: number
  nextPage?(): Promise<void>
  prevPage?(): Promise<void>
  /** PPTX family: current slide index (0-based) and slide count. */
  readonly slideIndex?: number
  readonly slideCount?: number
  nextSlide?(): Promise<void>
  prevSlide?(): Promise<void>
  /** Canvas families implement ZoomableViewer. */
  zoomIn?(): void | Promise<void>
  zoomOut?(): void | Promise<void>
  fitWidth?(): void | Promise<void>
}

/** Callbacks threaded into the per-format viewer options. */
interface ViewerCallbacks {
  /** Page/slide changed (0-based index, total count). */
  onPosition(index: number, total: number): void
  /** Display scale changed (1 = 100%). */
  onScale(scale: number): void
  /** Background failure (viewer-managed work with no Promise to await). */
  onError(error: Error): void
}

/** The `autoResize` helper the canvas-family entries export. */
type AutoResize = (
  render: (width: number, height: number) => void,
  element: Element,
  opts?: { pauseWhenHidden?: boolean },
) => () => void

/**
 * A lazily imported viewer: the format module (and, for the OpenDocument
 * kinds, the add-on reader) is fetched FIRST; the constructor closure is
 * returned so the caller can bail between import and construction — under
 * StrictMode the first mount's effect is cancelled while the import is in
 * flight, and constructing a viewer on the shared canvas would leave two
 * viewers fighting over its DOM.
 */
interface CanvasViewerBundle {
  construct(canvas: HTMLCanvasElement, callbacks: ViewerCallbacks): ViewerLike
  autoResize: AutoResize
}

interface SheetViewerBundle {
  construct(container: HTMLElement, callbacks: ViewerCallbacks): ViewerLike
}

async function importDocxViewer(
  kind: 'docx' | 'odt',
): Promise<CanvasViewerBundle> {
  // The ODF reader is imported only for ODT files, so the add-on (and its
  // WASM) stays out of every plain OOXML document's chunk graph.
  const [docxModule, readerModule] = await Promise.all([
    import('@silurus/ooxml/docx'),
    kind === 'odt' ? import('@silurus/ooxml-opendocument/odt') : null,
  ])
  const base = (cb: ViewerCallbacks) => ({
    onPageChange: (index: number, total: number) => cb.onPosition(index, total),
    onScaleChange: (scale: number) => cb.onScale(scale),
    onError: (error: Error) => cb.onError(error),
  })
  return {
    construct: (canvas, cb) =>
      new docxModule.DocxViewer(
        canvas,
        readerModule ? { ...base(cb), odt: readerModule.odt } : base(cb),
      ),
    autoResize: docxModule.autoResize,
  }
}

async function importPptxViewer(
  kind: 'pptx' | 'odp',
): Promise<CanvasViewerBundle> {
  const [pptxModule, readerModule] = await Promise.all([
    import('@silurus/ooxml/pptx'),
    kind === 'odp' ? import('@silurus/ooxml-opendocument/odp') : null,
  ])
  const base = (cb: ViewerCallbacks) => ({
    onSlideChange: (index: number, total: number) => cb.onPosition(index, total),
    onScaleChange: (scale: number) => cb.onScale(scale),
    onError: (error: Error) => cb.onError(error),
  })
  return {
    construct: (canvas, cb) =>
      new pptxModule.PptxViewer(
        canvas,
        readerModule ? { ...base(cb), odp: readerModule.odp } : base(cb),
      ),
    autoResize: pptxModule.autoResize,
  }
}

async function importXlsxViewer(
  kind: 'xlsx' | 'ods',
): Promise<SheetViewerBundle> {
  const [xlsxModule, readerModule] = await Promise.all([
    import('@silurus/ooxml/xlsx'),
    kind === 'ods' ? import('@silurus/ooxml-opendocument/ods') : null,
  ])
  // XlsxViewer owns its canvas, sheet-tab bar and zoom slider inside the
  // container, so this family gets no external toolbar of its own.
  const base = (cb: ViewerCallbacks) => ({
    showZoomSlider: true,
    onError: (error: Error) => cb.onError(error),
  })
  return {
    construct: (container, cb) =>
      new xlsxModule.XlsxViewer(
        container,
        readerModule ? { ...base(cb), ods: readerModule.ods } : base(cb),
      ),
  }
}

/**
 * Fire-and-forget a viewer promise without leaving an unhandled rejection:
 * navigation/zoom/fit rejections (a page that failed to render, a fit on a
 * transiently-measured pane) must not surface as console noise — the viewer
 * keeps showing the last successfully rendered page.
 */
function fire(operation: void | Promise<unknown> | undefined): void {
  if (operation instanceof Promise) {
    const swallow = (): void => undefined
    operation.catch(swallow)
  }
}

interface OfficeFileViewerProps {
  /** Which office family to render (drives the per-format dynamic import). */
  kind: OfficeDocumentKind
  /** Base64 `data:` URL of the document bytes (from ReadDocumentAsDataURL). */
  dataUrl: string
  /** Full file path — used for accessible labels. */
  path: string
}

type LoadStatus = 'loading' | 'ready' | 'error'

/**
 * OfficeFileViewer renders .docx/.xlsx/.pptx (and .odt/.ods/.odp through the
 * OpenDocument add-on) in the file-viewer pane on a Canvas driven by the
 * @silurus/ooxml Rust/WASM engine.
 *
 * Each format's module is a dynamic import, so the engine (and its WASM)
 * lands in separate lazy chunks that load only when a document of that
 * family is actually opened. The lifecycle follows the library's contract:
 * `load()` on mount and data-URL change, `destroy()` on unmount (closing the
 * tab or switching documents) — the cleanup also aborts an in-flight load,
 * and a run cancelled mid-import constructs nothing at all. Failures —
 * including the typed `unsupported-content` rejection — surface as an inline
 * notice with a product-level message, never raw diagnostics.
 *
 * The DOCX/PPTX families paint onto this component's own `<canvas>` and get
 * a floating toolbar (page/slide navigation + zoom); the XLSX family hands a
 * container element to XlsxViewer, which builds its own canvas, sheet-tab
 * bar and zoom slider inside it.
 *
 * The MathJax equation engine is deliberately NOT wired in: it is ~4 MB and
 * opt-in, so equations are skipped rather than rendered (follow-up work).
 */
export function OfficeFileViewer({ kind, dataUrl, path }: OfficeFileViewerProps) {
  // DOCX/PPTX families: the canvas the viewer paints onto.
  const canvasRef = useRef<HTMLCanvasElement>(null)
  // XLSX family: the element XlsxViewer mounts its UI into; for the canvas
  // families the same ref names the fit/resize anchor around the canvas.
  const hostRef = useRef<HTMLDivElement>(null)
  const viewerRef = useRef<ViewerLike | null>(null)
  const stopResizeRef = useRef<(() => void) | null>(null)

  const [status, setStatus] = useState<LoadStatus>('loading')
  const [notice, setNotice] = useState<string | null>(null)
  const [position, setPosition] = useState<{ index: number; total: number } | null>(null)
  const [scale, setScale] = useState<number | null>(null)

  const sheet = isSheetFamily(kind)
  const isSlide = kind === 'pptx' || kind === 'odp'
  const itemNoun = isSlide ? 'Slide' : 'Page'

  useEffect(() => {
    const canvas = canvasRef.current
    const host = hostRef.current

    let cancelled = false
    setStatus('loading')
    setNotice(null)
    setPosition(null)
    setScale(null)

    // Exactly-once destroy: a load rejected mid-cleanup can reach the catch
    // path after the cleanup already destroyed the viewer, and the library
    // gives no idempotency guarantee for a second destroy().
    let destroyed = false
    const destroyViewer = (viewer: ViewerLike): void => {
      if (destroyed) return
      destroyed = true
      try {
        viewer.destroy()
      } catch {
        // destroy() is terminal cleanup; a throw here must not break the
        // unmount that is already in progress.
      }
    }

    const callbacks: ViewerCallbacks = {
      onPosition: (index, total) => {
        if (!cancelled) setPosition({ index, total })
      },
      onScale: (value) => {
        if (!cancelled) setScale(value)
      },
      onError: (error) => {
        // Background failures (later virtualized page rendering and other
        // viewer-managed work with no awaited Promise) — the same inline
        // notice as a failed load.
        if (!cancelled) {
          setStatus('error')
          setNotice(officePreviewErrorMessage(error))
        }
      },
    }

    const run = async (): Promise<void> => {
      try {
        const bytes = dataUrlToArrayBuffer(dataUrl)
        let viewer: ViewerLike
        let autoResize: AutoResize | undefined
        // Phase 1 — fetch the lazy format module (+ ODF reader). A run
        // cancelled here (StrictMode remount, tab switch, data-URL change)
        // constructs nothing. Each branch re-checks the DOM target it needs:
        // kind and the rendered tree are correlated, but the type system
        // cannot see that.
        if (kind === 'xlsx' || kind === 'ods') {
          if (!host) return
          const bundle = await importXlsxViewer(kind)
          if (cancelled) return
          viewer = bundle.construct(host, callbacks)
        } else if (kind === 'pptx' || kind === 'odp') {
          if (!canvas || !host) return
          const bundle = await importPptxViewer(kind)
          if (cancelled) return
          viewer = bundle.construct(canvas, callbacks)
          autoResize = bundle.autoResize
        } else {
          if (!canvas || !host) return
          const bundle = await importDocxViewer(kind)
          if (cancelled) return
          viewer = bundle.construct(canvas, callbacks)
          autoResize = bundle.autoResize
        }
        // Phase 2 — construct done; publish immediately (not after load):
        // the cleanup must be able to destroy — and thereby abort — an
        // in-flight load.
        viewerRef.current = viewer
        await viewer.load(bytes)
        if (cancelled) return
        setStatus('ready')
        if (autoResize) {
          const v = viewer
          // Seed the pager from the viewer's own state: the change callbacks
          // cover navigation, but they need not fire for the initial page.
          const index = isSlide ? v.slideIndex : v.currentPage
          const total = isSlide ? v.slideCount : v.pageCount
          if (typeof index === 'number' && typeof total === 'number') {
            setPosition({ index, total })
          }
          // Fit the first page/slide to the pane width and keep it fitted
          // across pane resizes (autoResize observes the host element).
          if (v.fitWidth) {
            const anchor = hostRef.current ?? canvas
            const fit = (): void => fire(v.fitWidth?.())
            fit()
            if (!cancelled && anchor) {
              stopResizeRef.current = autoResize(fit, anchor)
            }
          }
        }
      } catch (error) {
        if (viewerRef.current) {
          destroyViewer(viewerRef.current)
          viewerRef.current = null
        }
        if (cancelled) return
        setStatus('error')
        setNotice(officePreviewErrorMessage(error))
      }
    }

    void run()

    return () => {
      cancelled = true
      stopResizeRef.current?.()
      stopResizeRef.current = null
      if (viewerRef.current) {
        destroyViewer(viewerRef.current)
        viewerRef.current = null
      }
    }
    // The load lifecycle re-runs for a new document (dataUrl) or a new
    // format family (kind); sheet/isSlide are constants of kind. Everything
    // else reaching the effect is refs and stable setters.
  }, [dataUrl, kind, sheet, isSlide])

  const canNavigate = sheet ? false : status === 'ready' && viewerRef.current != null
  const positionTotal = position?.total ?? 0
  const canGoNext = canNavigate && positionTotal > 1
  const goNext = (): void => {
    const v = viewerRef.current
    if (!v) return
    fire(isSlide ? v.nextSlide?.() : v.nextPage?.())
  }
  const goPrev = (): void => {
    const v = viewerRef.current
    if (!v) return
    fire(isSlide ? v.prevSlide?.() : v.prevPage?.())
  }
  const zoom = (direction: 1 | -1): void => {
    const v = viewerRef.current
    if (!v) return
    fire(direction === 1 ? v.zoomIn?.() : v.zoomOut?.())
  }
  const fitWidth = (): void => {
    const v = viewerRef.current
    if (!v) return
    fire(v.fitWidth?.())
  }

  return (
    <div className="relative flex flex-1 flex-col min-h-0 overflow-hidden">
      {!sheet && status !== 'error' && (
        <div className="absolute right-2 top-2 z-10 flex items-center gap-0.5 rounded-md border border-border bg-background/85 p-0.5 shadow-sm backdrop-blur">
          <Button
            variant="ghost"
            size="icon-xs"
            disabled={!canGoNext || (position?.index ?? 0) <= 0}
            onClick={goPrev}
            title={`Previous ${itemNoun.toLowerCase()}`}
            aria-label={`Previous ${itemNoun.toLowerCase()}`}
          >
            <ChevronLeft className="size-4" />
          </Button>
          <span
            className="min-w-[4ch] select-none text-center text-xs tabular-nums text-muted-foreground"
            aria-live="polite"
          >
            {position ? `${itemNoun} ${position.index + 1} of ${position.total}` : `${itemNoun} —`}
          </span>
          <Button
            variant="ghost"
            size="icon-xs"
            disabled={!canGoNext || (position?.index ?? 0) >= positionTotal - 1}
            onClick={goNext}
            title={`Next ${itemNoun.toLowerCase()}`}
            aria-label={`Next ${itemNoun.toLowerCase()}`}
          >
            <ChevronRight className="size-4" />
          </Button>
          <div className="mx-0.5 h-4 w-px bg-border" />
          <Button
            variant="ghost"
            size="icon-xs"
            disabled={!canNavigate}
            onClick={() => zoom(-1)}
            title="Zoom out"
            aria-label="Zoom out"
          >
            <ZoomOut className="size-4" />
          </Button>
          <span
            className="min-w-[4ch] select-none text-center text-xs tabular-nums text-muted-foreground"
            aria-live="polite"
          >
            {scale !== null ? `${Math.round(scale * 100)}%` : '—'}
          </span>
          <Button
            variant="ghost"
            size="icon-xs"
            disabled={!canNavigate}
            onClick={() => zoom(1)}
            title="Zoom in"
            aria-label="Zoom in"
          >
            <ZoomIn className="size-4" />
          </Button>
          <Button
            variant="ghost"
            size="icon-xs"
            disabled={!canNavigate}
            onClick={fitWidth}
            title="Fit to width"
            aria-label="Fit document to view width"
          >
            <Maximize className="size-4" />
          </Button>
        </div>
      )}

      {status === 'loading' && (
        <div className="absolute inset-0 z-10 flex items-center justify-center bg-background/60">
          <Loader2
            className="size-6 animate-spin text-muted-foreground"
            aria-label={`Loading ${fileNameFromPath(path)}`}
          />
        </div>
      )}

      {/* The failure notice is an overlay, never a replacing branch: the
          canvas/host tree stays mounted in every state so the load effect —
          which reads the refs at its start — can re-run on a data-URL change
          (a silent tree-change refresh after the file was rewritten). An
          error branch that unmounted the tree left null refs and the next
          load permanently stuck on the loading overlay. */}
      {status === 'error' && (
        <div className="absolute inset-0 z-10 flex flex-col items-center justify-center gap-2 bg-background p-4 text-muted-foreground">
          <FileWarning className="size-8" />
          <p className="max-w-md text-center text-sm" role="alert">
            {notice}
          </p>
        </div>
      )}

      {sheet ? (
        <div ref={hostRef} className="flex flex-1 min-h-0 flex-col" />
      ) : (
        <div className="flex flex-1 min-h-0 overflow-auto custom-scrollbar bg-muted/20">
          {/* The host MUST span the full scroll pane: the silurus viewers
              compute fitWidth/fitPage from this element (`wrapper.parentElement`
              for pptx, `container` fallback for docx). A shrink-to-fit host
              (the old `m-auto` wrapper) reported the canvas's CURRENT width
              as the pane width — the initial canvas is the 300px browser
              default, so documents opened tiny and fitWidth computed the
              same scale → a no-op button. w-full keeps the pane width;
              horizontal centering rides auto margins on the direct child
              (`[&>*]:mx-auto`), never `items-center` on the host: a flex
              item with auto cross-axis margins centers when it fits and
              collapses to a 0 start offset when it overflows, so a wide
              zoomed canvas starts at the pane's left edge and scrolls right
              instead of being clipped off the left. Vertically, `my-auto`
              centers the canvas in the pane when it is shorter (a fitted
              slide) and collapses to 0 when the content overflows (a tall
              page), so a tall page still scrolls from its top with no
              clipped overflow. */}
          <div
            ref={hostRef}
            className="my-auto flex w-full flex-col py-4 [&>*]:mx-auto"
          >
            <canvas ref={canvasRef} className="block" />
          </div>
        </div>
      )}
    </div>
  )
}
