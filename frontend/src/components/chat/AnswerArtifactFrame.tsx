import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { AlertTriangle, Check, FileCode2, Save } from 'lucide-react'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { cn } from '@/lib/utils'
import { openExternalURL } from '@/api/runtime'
import { saveAnswerArtifactExport, saveAnswerArtifactHTML } from '@/api/answerPresent'
import { selectActiveThemeId, useThemeStore } from '@/stores/themeStore'
import { logger } from '@/lib/logger'
import {
  ARTIFACT_HEIGHT_MIN_PX,
  clampArtifactHeight,
  parseArtifactMessage,
  type ArtifactExportFormat,
} from '@/lib/answerArtifactMessages'

/** Trailing debounce for height applications: the bridge re-reports on
 *  every DOM mutation and element resize (rAF-batched), and layout storms
 *  must not translate into per-frame parent re-renders. */
const HEIGHT_DEBOUNCE_MS = 100

interface AnswerArtifactFrameProps {
  /** The answer's durable id — the conservative slug the artifact route
   *  keys on (`/c0wrk-artifact/<answer_id>`). */
  answerId: string
  /** The category chip labels, always English (the caller passes the store's
   *  English chip labels; the artifact CONTENT stays in the answer's
   *  language): the primary category first, then the secondary labels.
   *  Rendered as plain text, compactly joined with the separator below. */
  categories: readonly string[]
  className?: string
}

/** The chrome chip's compact label separator (primary · secondaries). */
const CATEGORY_LABEL_SEPARATOR = ' · '

/** One accepted export message, held while its modal is open. */
interface ArtifactExportState {
  format: ArtifactExportFormat
  payload: string
}

/** The save button's inline feedback (the modal IS the surface — no
 *  runtime_error toast while the user is looking straight at it). */
type ArtifactSaveState =
  | { kind: 'saving' }
  | { kind: 'saved'; path: string }
  | { kind: 'error'; message: string }

/**
 * AnswerArtifactFrame — the sandboxed renderer of one answer-artifact
 * (specs/domains/answer-presentation.md, ADR-154): the frame, its chrome,
 * and the postMessage receiver.
 *
 * Containment contract (layer 1 of the four-layer model — engine-enforced,
 * holds even when every later layer fails):
 *
 * - `sandbox="allow-scripts"` and NEVER `allow-same-origin` (that
 *   combination removes the sandbox entirely). The frame gets an opaque
 *   origin: it cannot read the parent DOM, app storage, or cookies.
 * - `src` is a RELATIVE URL resolved against the app's own location (never
 *   a hardcoded scheme), so the route works under every platform's custom
 *   scheme and in the dev server proxy. The active theme id rides the query
 *   (`?theme=<id>`): the frame is origin-opaque and cannot read the parent
 *   DOM, so the served wrapper bakes the palette in. No zoom parameter —
 *   the app-level CSS zoom propagates into the iframe already.
 * - The frame is lazy-mounted (IntersectionObserver; mounts once, shortly
 *   before it scrolls into view) — a long chat does not pay for artifacts
 *   nobody looks at.
 * - Height is driven by the frame's own bridge messages, clamped
 *   64..2000 px and debounced. The bridge already clamps; the parent
 *   clamps again — everything the frame sends is untrusted data.
 * - Every incoming postMessage goes through the pure validator
 *   (`parseArtifactMessage`: sender identity, closed type set, caps,
 *   scheme). `link` dispatches through `openExternalURL`; `error` renders
 *   as a badge; `export` opens the modal below.
 *
 * The export modal shows the payload as PLAIN TEXT (selectable — the
 *   WKWebView workaround: clipboard writes need a parent user gesture, so
 *   copying is done by selecting the modal's text, never through the
 *   parent's `navigator.clipboard`) plus a save-to-file button that runs
 *   the native save dialog. The new artifact files use no raw-HTML
 *   injection sinks at all: React children escaping is the only rendering
 *   path for untrusted strings (pinned by a source-scan test).
 */
export function AnswerArtifactFrame({ answerId, categories, className }: AnswerArtifactFrameProps) {
  const themeId = useThemeStore(selectActiveThemeId)
  // The chrome chip's text: the labels joined compactly (the primary first,
  // the secondaries after — one chip, never a chip per label).
  const categoryText = categories.join(CATEGORY_LABEL_SEPARATOR)

  const frameRef = useRef<HTMLIFrameElement | null>(null)
  const hostRef = useRef<HTMLDivElement | null>(null)
  const heightTimerRef = useRef<number | null>(null)
  const pendingHeightRef = useRef<number | null>(null)

  const [visible, setVisible] = useState(false)
  const [heightPx, setHeightPx] = useState(ARTIFACT_HEIGHT_MIN_PX)
  const [exportState, setExportState] = useState<ArtifactExportState | null>(null)
  const [saveState, setSaveState] = useState<ArtifactSaveState | null>(null)
  const [htmlSaveState, setHtmlSaveState] = useState<ArtifactSaveState | null>(null)
  const [errorMsg, setErrorMsg] = useState<string | null>(null)

  // Relative on purpose: the browser resolves it against the document's
  // own location, so the URL carries whatever scheme/host the app itself
  // runs under (wails://, http://wails.localhost, the dev proxy) — never a
  // hardcoded one. encodeURIComponent is defense-in-depth: the route
  // already 404s any non-slug task id.
  const src = useMemo(
    () => `/c0wrk-artifact/${encodeURIComponent(answerId)}?theme=${encodeURIComponent(themeId)}`,
    [answerId, themeId],
  )

  // Lazy mount: observe the host (which always renders, giving the observer
  // a stable target) and mount the iframe once it is about to enter the
  // viewport — then keep it mounted (unmounting on scroll-out would reset
  // the height and reload the document). No IntersectionObserver (tests,
  // exotic engines) mounts immediately.
  useEffect(() => {
    const host = hostRef.current
    if (host === null) return
    if (typeof IntersectionObserver === 'undefined') {
      setVisible(true)
      return
    }
    const observer = new IntersectionObserver(
      (entries) => {
        if (entries.some((entry) => entry.isIntersecting)) {
          setVisible(true)
          observer.disconnect()
        }
      },
      { rootMargin: '200px' },
    )
    observer.observe(host)
    return () => observer.disconnect()
  }, [])

  const enqueueHeight = useCallback((px: number) => {
    pendingHeightRef.current = clampArtifactHeight(px)
    if (heightTimerRef.current !== null) return
    heightTimerRef.current = window.setTimeout(() => {
      heightTimerRef.current = null
      if (pendingHeightRef.current !== null) {
        setHeightPx(pendingHeightRef.current)
      }
    }, HEIGHT_DEBOUNCE_MS)
  }, [])

  const closeExport = useCallback(() => {
    setExportState(null)
    setSaveState(null)
  }, [])

  const handleSaveHTML = useCallback(async () => {
    setHtmlSaveState({ kind: 'saving' })
    try {
      const path = await saveAnswerArtifactHTML(answerId, themeId)
      setHtmlSaveState(path !== null ? { kind: 'saved', path } : null)
    } catch (err) {
      logger.error('Failed to save the artifact HTML:', err)
      setHtmlSaveState({ kind: 'error', message: 'Failed to save the file' })
    }
  }, [answerId, themeId])

  const handleSaveExport = useCallback(async () => {
    if (exportState === null) return
    setSaveState({ kind: 'saving' })
    try {
      const path = await saveAnswerArtifactExport(exportState.format, exportState.payload)
      setSaveState(path !== null ? { kind: 'saved', path } : null)
    } catch (err) {
      logger.error('Failed to save the artifact export:', err)
      setSaveState({ kind: 'error', message: 'Failed to save the file' })
    }
  }, [exportState])

  // The receiver: one window-level listener per frame. The source check
  // inside parseArtifactMessage (event.source === this frame's
  // contentWindow) isolates sibling frames — a message from any other
  // window is dropped before its data is inspected.
  useEffect(() => {
    const onMessage = (event: MessageEvent) => {
      const frame = frameRef.current
      const msg = parseArtifactMessage(event.source, frame !== null ? frame.contentWindow : null, event.data)
      if (msg === null) return
      switch (msg.type) {
        case 'height':
          enqueueHeight(msg.px)
          break
        case 'export':
          setExportState({ format: msg.format, payload: msg.payload })
          setSaveState(null)
          break
        case 'link':
          openExternalURL(msg.url)
          break
        case 'error':
          setErrorMsg(msg.message)
          break
      }
    }
    window.addEventListener('message', onMessage)
    return () => {
      window.removeEventListener('message', onMessage)
      if (heightTimerRef.current !== null) {
        window.clearTimeout(heightTimerRef.current)
        heightTimerRef.current = null
      }
    }
  }, [enqueueHeight])

  return (
    <div
      data-testid="artifact-frame"
      className={cn('my-2 overflow-hidden rounded-lg border', className)}
    >
      {/* Artifact chrome: the frame region is always visually marked as an
          artifact (the visual-spoofing mitigation — the drawn UI inside the
          frame is the frame's own, never the app's). */}
      <div className="flex flex-wrap items-center gap-2 border-b bg-muted/30 px-3 py-1.5 text-xs break-words text-muted-foreground">
        <span
          data-testid="artifact-category-chip"
          className="rounded bg-success/10 px-1.5 py-0.5 font-medium text-success"
        >
          {categoryText}
        </span>
        <span className="inline-flex items-center gap-1">
          <FileCode2 className="size-3.5" />
          <span>HTML artifact</span>
        </span>
        <button
          type="button"
          data-testid="artifact-save-html-button"
          title="Save HTML"
          aria-label="Save HTML"
          className="ml-auto inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-success hover:bg-success/10"
          onClick={() => { void handleSaveHTML() }}
          disabled={htmlSaveState !== null && htmlSaveState.kind === 'saving'}
        >
          {htmlSaveState !== null && htmlSaveState.kind === 'saved' ? (
            <Check className="size-3.5" />
          ) : (
            <Save className="size-3.5" />
          )}
          <span>Save HTML</span>
        </button>
        {htmlSaveState !== null && htmlSaveState.kind === 'error' && (
          <span data-testid="artifact-html-save-error" className="text-destructive">
            {htmlSaveState.message}
          </span>
        )}
        {errorMsg !== null && (
          <span
            data-testid="artifact-error-badge"
            className="inline-flex items-center gap-1 rounded bg-destructive/10 px-1.5 py-0.5 text-destructive"
            title="Artifact reported an error"
          >
            <AlertTriangle className="size-3.5 shrink-0" />
            <span className="min-w-0 break-words">{errorMsg}</span>
          </span>
        )}
      </div>
      <div ref={hostRef} className="w-full">
        {visible && (
          <iframe
            ref={frameRef}
            data-testid="artifact-iframe"
            src={src}
            // THE containment invariant: allow-scripts ONLY. Never
            // allow-same-origin — that combination with allow-scripts
            // removes the sandbox entirely (specs/domains/answer-presentation.md).
            sandbox="allow-scripts"
            title={`HTML artifact: ${categoryText}`}
            className="block w-full border-0 bg-transparent"
            style={{ height: `${heightPx}px` }}
          />
        )}
      </div>

      {exportState !== null && (
        <Dialog open onOpenChange={(open) => { if (!open) closeExport() }}>
          <DialogContent className="sm:max-w-2xl">
            <DialogHeader>
              <DialogTitle>Export artifact</DialogTitle>
              <DialogDescription>
                The artifact text for copying or saving. Select the text and copy it
                (⌘C / Ctrl+C), or save it to a file.
              </DialogDescription>
            </DialogHeader>
            {/* Plain text only: a React string child is escaped — the
                payload is untrusted data from inside the sandbox and must
                never reach an HTML sink. */}
            <pre
              data-testid="artifact-export-payload"
              className="custom-scrollbar max-h-96 overflow-auto break-words whitespace-pre-wrap rounded-md border bg-muted/40 p-3 font-mono text-xs select-text"
            >
              {exportState.payload}
            </pre>
            {saveState !== null && (
              <div data-testid="artifact-save-state" className="text-xs">
                {saveState.kind === 'saved' && (
                  <span className="break-all text-success">
                    Saved: {saveState.path}
                  </span>
                )}
                {saveState.kind === 'error' && (
                  <span className="text-destructive">{saveState.message}</span>
                )}
                {saveState.kind === 'saving' && (
                  <span className="text-muted-foreground">Saving…</span>
                )}
              </div>
            )}
            <DialogFooter>
              <Button variant="outline" onClick={closeExport}>
                Close
              </Button>
              <Button
                onClick={() => {
                  void handleSaveExport()
                }}
                disabled={saveState !== null && saveState.kind === 'saving'}
              >
                <Save className="size-4" />
                Save to file
              </Button>
            </DialogFooter>
          </DialogContent>
        </Dialog>
      )}
    </div>
  )
}
