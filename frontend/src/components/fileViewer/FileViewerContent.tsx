import { lazy, Suspense } from 'react'
import { Loader2 } from 'lucide-react'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { useFileViewerData } from '@/hooks/useFileViewerData'
import { CodeMirrorFileViewer } from '@/components/fileViewer/CodeMirrorFileViewer'
import { DiffHunkNavBar } from '@/components/fileViewer/DiffHunkNavBar'
import { ImageFileViewer } from '@/components/fileViewer/ImageFileViewer'
import { OfficeFileViewer, isOfficeDocumentKind } from '@/components/fileViewer/OfficeFileViewer'
import { PlanEditor } from '@/components/fileViewer/PlanEditor'
import { ReviewPage } from '@/components/review/ReviewPage'
import { GitGraphPage } from '@/components/gitGraph/GitGraphPage'
import { GIT_GRAPH_TAB_PATH } from '@/stores/gitPanelStore'
import { ResearchWorkspace } from '@/components/research/ResearchWorkspace'
import { PaperWorkspace } from '@/components/papers/PaperWorkspace'
import { AnswerArtifactTab } from '@/components/fileViewer/AnswerArtifactTab'
import { ANSWER_TAB_PREFIX, answerIdFromPath } from '@/stores/answerPresentationsStore'
import { documentKind, isImageFilePath, isDocumentFilePath } from '@/lib/fileViewerUtils'
import { RESEARCH_TAB_PATH } from '@/stores/researchStore'
import { PAPER_TAB_PREFIX } from '@/stores/paperStore'
import { useSessionStore } from '@/stores/sessionStore'
import type { HunkDiffInfo } from '@/types/models'

/**
 * The PDF viewer — and with it the whole pdf.js/react-pdf stack — is split
 * into its own lazy chunk: it is only fetched when a PDF is actually opened,
 * keeping the renderer entry bundle free of the pdf machinery. The lazy
 * boundary also covers the main-thread worker fallback import.
 */
const PdfFileViewer = lazy(() =>
  import('@/components/fileViewer/PdfFileViewer').then((m) => ({ default: m.PdfFileViewer })),
)

/**
 * The iWork viewer (pages/numbers/key) rides its own lazy chunk as well: the
 * extraction itself (iwork-preview + fflate) is small, but the preview it
 * yields renders through PdfFileViewer, and that whole chain must stay out
 * of the renderer entry bundle.
 */
const IWorkFileViewer = lazy(() =>
  import('@/components/fileViewer/IWorkFileViewer').then((m) => ({ default: m.IWorkFileViewer })),
)

/** Suspense fallback shared by the lazy document viewers (PDF, iWork). */
const lazyViewerFallback = (
  <div className="flex-1 flex items-center justify-center">
    <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
  </div>
)

/** Stable empty array reused when hunks are absent to avoid per-render allocation. */
const EMPTY_HUNKS: HunkDiffInfo[] = []

/**
 * FileViewerContent is the data-loading shell for the file viewer. It chooses
 * between loading / error / binary / source views and delegates source
 * rendering to CodeMirrorFileViewer. (W-29 split)
 */
export function FileViewerContent() {
  const activeFile = useFileViewerStore((s) => s.activeFile)
  const files = useFileViewerStore((s) => s.files)
  const openTabs = useFileViewerStore((s) => s.openTabs)
  const highlightLine = useFileViewerStore((s) => s.highlightLine)
  const activeSessionId = useSessionStore((s) => s.activeSessionId)

  // Subscribes to the active file and workspace tree changes.
  useFileViewerData(activeFile, openTabs)

  if (!activeFile) return null

  // Review page: synthetic pseudo-path renders the review UI instead of a file
  if (activeFile === 'c0wrk:review') {
    if (!activeSessionId) return null
    return <ReviewPage sessionId={activeSessionId} />
  }

  // Commit review: read-only view of a commit's diff. The SHA is encoded in
  // the synthetic path after "c0wrk:commit:", an optional "/<path>" suffix
  // (the graph page's per-file "Open in Viewer" action) narrows the view to
  // that one file of the commit. No active session is required — the commit
  // diff is fetched directly from the repository.
  if (activeFile.startsWith('c0wrk:commit:')) {
    const rest = activeFile.slice('c0wrk:commit:'.length)
    const slash = rest.indexOf('/')
    const sha = slash === -1 ? rest : rest.slice(0, slash)
    const file = slash === -1 ? undefined : rest.slice(slash + 1)
    return <ReviewPage commitSha={sha} onlyFile={file} />
  }

  // Git graph: the synthetic pseudo-path renders the standalone commit-graph
  // page (lane gutter + expandable commit cards) instead of a file. No active
  // session is required — history comes straight from the active project's
  // repository.
  if (activeFile === GIT_GRAPH_TAB_PATH) {
    return <GitGraphPage />
  }

  // Research workspace: synthetic pseudo-path renders the hypothesis DAG with
  // an inline editable card instead of a raw file. Always available — RESEARCH
  // is not gated on the experimental-features switch (which gates the E2S
  // execution mode, the embedded model's frontend surfaces and the Session
  // Statistics block in Settings).
  if (activeFile === RESEARCH_TAB_PATH) {
    return <ResearchWorkspace />
  }

  // Paper workspace: the pseudo-path carries the paper slug after
  // "c0wrk:paper:" (see PAPER_TAB_PREFIX). Renders the paper's reading
  // workspace (identity card + critical-layer widgets + the note / appraisal /
  // source / … sections) instead of a code viewer. A missing slug is a no-op.
  if (activeFile.startsWith(PAPER_TAB_PREFIX)) {
    const slug = activeFile.slice(PAPER_TAB_PREFIX.length)
    if (!slug) return null
    return <PaperWorkspace slug={slug} />
  }

  // Answer presentation: the pseudo-path carries the answer id after
  // "c0wrk:answer:" (see ANSWER_TAB_PREFIX — the chat card's Format/View
  // action target). Renders the sandboxed artifact frame at full viewer
  // width instead of a code viewer. A missing answer id is a no-op.
  if (activeFile.startsWith(ANSWER_TAB_PREFIX)) {
    const answerId = answerIdFromPath(activeFile)
    if (!answerId) return null
    return <AnswerArtifactTab key={answerId} answerId={answerId} />
  }

  const fileData = files[activeFile]
  if (!fileData) return null

  if (fileData.loading) {
    return (
      <div className="flex-1 flex items-center justify-center">
        <Loader2 className="h-5 w-5 animate-spin text-muted-foreground" />
      </div>
    )
  }

  if (fileData.error) {
    return (
      <div className="flex-1 flex items-center justify-center p-4">
        <p className="text-sm text-destructive text-center">{fileData.error}</p>
      </div>
    )
  }

  // Image files render as a picture (with pan/zoom) rather than text. The
  // loader supplies `imageDataUrl`; checked BEFORE the binary branch because
  // image bytes also contain null bytes and would otherwise be reported as an
  // unsupported format. Virtual tabs (`fileData.virtual`) are excluded: their
  // path is a synthetic pseudo-path (e.g. a blackboard attachment
  // `c0wrk:attachment/<id>/photo.png`) whose content is text supplied directly
  // via `setFileContent`, never bytes fetched from disk — without the guard the
  // extension match would route it here with no `imageDataUrl` and dead-end in
  // the unsupported-format notice.
  if (!fileData.virtual && isImageFilePath(activeFile)) {
    if (!fileData.imageDataUrl) {
      return (
        <div className="flex-1 flex items-center justify-center">
          <p className="text-sm text-muted-foreground">Unsupported file format</p>
        </div>
      )
    }
    return <ImageFileViewer dataUrl={fileData.imageDataUrl} path={activeFile} />
  }

  // Document files (PDF, the iWork trio, and the Office/OpenDocument
  // families) render through the document stack rather than the code editor.
  // Also checked BEFORE the binary branch: document bytes contain null bytes,
  // and a successful `setFileDocument` read clears `isBinary` anyway —
  // without this branch a document would fall through to an empty CodeMirror
  // view. Like the image branch, a virtual tab is excluded: a synthetic path
  // is not a disk file and carries supplied text content, so an attachment
  // whose original name ends in .pdf/.docx/... must render its markdown, not
  // dead-end in the document branch with no `documentDataUrl`.
  if (!fileData.virtual && isDocumentFilePath(activeFile)) {
    const kind = documentKind(activeFile)
    if (!fileData.documentDataUrl) {
      return (
        <div className="flex-1 flex items-center justify-center">
          <p className="text-sm text-muted-foreground">Unsupported file format</p>
        </div>
      )
    }
    if (kind === 'pdf') {
      return (
        <Suspense fallback={lazyViewerFallback}>
          <PdfFileViewer dataUrl={fileData.documentDataUrl} path={activeFile} />
        </Suspense>
      )
    }
    // iWork documents (pages/numbers/key) extract their embedded QuickLook
    // preview PDF and render it through the PDF viewer — see IWorkFileViewer
    // for the no-preview and extraction-failure surfaces.
    if (kind === 'iwork') {
      return (
        <Suspense fallback={lazyViewerFallback}>
          <IWorkFileViewer dataUrl={fileData.documentDataUrl} path={activeFile} />
        </Suspense>
      )
    }
    // Office documents (the docx/xlsx/pptx trio plus the OpenDocument trio
    // via the experimental add-on) render through the silurus Canvas
    // viewer. key={activeFile}: a document→document tab switch must REMOUNT
    // the viewer, not reconcile it — the old viewer's destroy() must run
    // before the new one claims the canvas/container.
    if (kind !== null && isOfficeDocumentKind(kind)) {
      return (
        <OfficeFileViewer
          key={activeFile}
          kind={kind}
          dataUrl={fileData.documentDataUrl}
          path={activeFile}
        />
      )
    }
    // Bytes were fetched, but no renderer exists for this document family
    // yet — an honest notice instead of the binary dead-end or an empty
    // editor. The per-kind renderers plug into this same branch.
    return (
      <div className="flex-1 flex items-center justify-center">
        <p className="text-sm text-muted-foreground">
          No preview available for this document format yet.
        </p>
      </div>
    )
  }

  if (fileData.isBinary) {
    return (
      <div className="flex-1 flex items-center justify-center">
        <p className="text-sm text-muted-foreground">Unsupported file format</p>
      </div>
    )
  }

  // Plan files: render structured editor instead of plain markdown viewer
  const isPlanFile = activeFile.includes('.c0wrk/plans/')
  if (isPlanFile) {
    // key={activeFile}: a plan→plan tab switch must REMOUNT the editor, not
    // reconcile to the same instance — otherwise a pending 500 ms auto-save
    // timer armed for plan A fires after the switch with the freshly
    // re-targeted `path` prop and writes A's markdown over plan B (the
    // remount's unmount flush instead saves A's edit to A, and B opens
    // with a fresh baseline).
    return <PlanEditor key={activeFile} content={fileData.content} path={activeFile} />
  }

  const hunks = fileData.hunks ?? EMPTY_HUNKS

  return (
    <div className="flex flex-1 flex-col min-h-0">
      {hunks.length > 0 && (
        <DiffHunkNavBar key={activeFile} hunks={hunks} />
      )}
      <CodeMirrorFileViewer
        content={fileData.content}
        language={fileData.language ?? 'text/plain'}
        diff={fileData.diff}
        highlightLine={highlightLine}
      />
    </div>
  )
}
