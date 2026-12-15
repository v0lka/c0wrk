import { useEffect, useState } from 'react'
import { FileQuestion, FileWarning, Loader2 } from 'lucide-react'
import { PdfFileViewer } from '@/components/fileViewer/PdfFileViewer'
import { bytesToPdfDataUrl, dataUrlToBytes } from '@/lib/dataUrl'
import { fileNameFromPath } from '@/lib/fileViewerUtils'
import { extractPreviewPdf } from 'iwork-preview'

interface IWorkFileViewerProps {
  /** Base64 `data:` URL of the iWork file bytes (from ReadDocumentAsDataURL). */
  dataUrl: string
  /** Full file path — used in the failure notices. */
  path: string
}

/**
 * The extraction lifecycle of one iWork document. `extracting` is the
 * pre-effect transient (a spinner while a large archive is unzipped on the
 * main thread); the other three are terminal for a given `dataUrl`.
 */
type PreviewState =
  | { status: 'extracting' }
  | { status: 'ready'; pdfDataUrl: string }
  | { status: 'no-preview' }
  | { status: 'error'; reason: string }

/**
 * IWorkFileViewer renders a Pages, Numbers, or Keynote document in the
 * file-viewer pane.
 *
 * iWork packages are proprietary IWA protobuf zips, but files saved with the
 * default "Include Preview in Document" option carry an embedded QuickLook
 * PDF of the exact layout. This viewer extracts that PDF (via `iwork-preview`)
 * and hands it to PdfFileViewer — the two-library chain the product chose
 * over any iWork-native renderer.
 *
 * The three outcomes each get their own surface: extracted bytes render as a
 * PDF; `null` (no embedded preview, or a pre-2013 bundle that isn't a zip)
 * renders a friendly notice explaining how to get a preview into the file;
 * a thrown error renders the error notice with the reason. Extraction runs
 * in an effect guarded by a `cancelled` flag, so a tab switch mid-extraction
 * drops the stale result instead of leaking it into the new document.
 */
export function IWorkFileViewer({ dataUrl, path }: IWorkFileViewerProps) {
  const [state, setState] = useState<PreviewState>({ status: 'extracting' })

  useEffect(() => {
    let cancelled = false
    setState({ status: 'extracting' })
    try {
      const fileBytes = dataUrlToBytes(dataUrl)
      const pdfBytes = extractPreviewPdf(fileBytes)
      if (cancelled) return
      // `null` alone means "no preview to show": a degenerate (e.g. empty)
      // byte payload is still handed to PdfFileViewer, whose own parse-error
      // notice owns PDF validity — each layer reports only its own failure.
      if (pdfBytes === null) {
        setState({ status: 'no-preview' })
      } else {
        setState({ status: 'ready', pdfDataUrl: bytesToPdfDataUrl(pdfBytes) })
      }
    } catch (error) {
      if (cancelled) return
      setState({
        status: 'error',
        reason: error instanceof Error ? error.message || 'Unknown error' : String(error),
      })
    }
    return () => {
      cancelled = true
    }
  }, [dataUrl])

  if (state.status === 'extracting') {
    return (
      <div className="flex-1 flex items-center justify-center">
        <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
      </div>
    )
  }

  if (state.status === 'no-preview') {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-4 text-muted-foreground">
        <FileQuestion className="size-8" />
        <p className="text-center text-sm">
          {fileNameFromPath(path)} contains no embedded preview.
        </p>
        <p className="max-w-md text-center text-xs text-muted-foreground/70">
          Pages, Numbers, and Keynote save a preview PDF inside the document only
          when “Include Preview in Document” is enabled — re-save the file with
          that option on (File → Advanced in the iWork app) to preview it here.
          Documents from iWork ’09 or earlier never contained a preview. A
          preview PDF that exceeds the extractor's size limit is also skipped.
        </p>
      </div>
    )
  }

  if (state.status === 'error') {
    return (
      <div className="flex flex-1 flex-col items-center justify-center gap-2 p-4 text-muted-foreground">
        <FileWarning className="size-8" />
        <p className="text-center text-sm">
          Could not extract the preview from {fileNameFromPath(path)}.
        </p>
        <p className="text-center text-xs">The file may be damaged or in an unsupported format.</p>
        {state.reason && (
          <p className="max-w-md text-center text-xs text-muted-foreground/70">{state.reason}</p>
        )}
      </div>
    )
  }

  return <PdfFileViewer dataUrl={state.pdfDataUrl} path={path} />
}
