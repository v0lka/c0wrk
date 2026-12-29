# File Viewer

## Role

The viewer pane's content surface: routing the active tab to the right renderer — synthetic pseudo-path pages, images, the document engines (PDF, Office Open XML, OpenDocument, iWork), plan files, and the CodeMirror text/diff view — and the per-kind data pipeline that feeds each of them.

## Key Files

- `frontend/src/components/fileViewer/FileViewerContent.tsx` — the dispatcher: the pseudo-path branches, the loading/error gates, the image and document branches ahead of the binary branch, plan files, the CodeMirror fallthrough
- `frontend/src/hooks/useFileViewerData.ts` — the per-kind loader (image/document data URLs vs text + hunks/diff), per-path in-flight dedup, the coalesced `workspace:tree_changed`/`git:status_changed` silent-refresh cycle
- `frontend/src/lib/fileViewerUtils.ts` — `IMAGE_FILE_EXTENSIONS`/`DOCUMENT_FILE_EXTENSIONS`, the routing predicates `isImageFilePath`/`isDocumentFilePath`, `documentKind`, null-byte binary detection, pseudo-path tab titles
- `frontend/src/lib/dataUrl.ts` — the shared base64 `data:` URL codecs every document viewer consumes (`dataUrlToBytes` for pdf.js/iwork-preview, `dataUrlToArrayBuffer` for the silurus `load()` calls, `bytesToPdfDataUrl` for the re-encoded iWork preview)
- `frontend/src/stores/fileViewerStore.ts` — the per-path `files` entries (`content`/`imageDataUrl`/`documentDataUrl`/`isBinary`/`error`/`virtual`), `setFileImage`/`setFileDocument`, the persist `partialize`
- `frontend/src/api/workspace.ts` — the `readImageAsDataURL`/`readDocumentAsDataURL` RPC wrappers (string-validated at the boundary)
- `frontend/src/components/fileViewer/ImageFileViewer.tsx` + `frontend/src/lib/usePanZoom.ts` — the image renderer over the shared pan/zoom engine
- `frontend/src/components/fileViewer/PdfFileViewer.tsx` — the react-pdf host: camera state, toolbar, `PDF_HARDENING_OPTIONS`
- `frontend/src/lib/pdfWorker.ts` + `frontend/src/lib/loadPdfWorkerModule.ts` — the pdf.js worker probe and the main-thread fallback for custom-scheme webviews
- `frontend/src/components/fileViewer/OfficeFileViewer.tsx` — the @silurus/ooxml renderers for docx/xlsx/pptx (and odt/ods/odp via the add-on): lazy per-family imports, the load/destroy lifecycle, the typed error contract
- `frontend/src/components/fileViewer/IWorkFileViewer.tsx` — the iWork embedded-preview extraction and its three terminal states
- `frontend/src/components/fileViewer/CodeMirrorFileViewer.tsx` — the text/diff fallthrough renderer
- `frontend/src/components/fileViewer/PlanReviewViewer.tsx` — Markdown plan reader with a contextual **Comment** action and editable comment cards.
- `backend/frontend_api_workspace.go` — `ReadImageAsDataURL`/`ReadDocumentAsDataURL`, the `imageMimeByExt`/`documentMimeByExt` maps, the shared `readRegularFile`/`readFileAsDataURL` helpers (no byte cap — the rendering engines own their limits)

## Behavior

### Dispatch (FileViewerContent)

The active tab routes through a fixed first-match order. Routing is extension-keyed and I/O-free: the predicates read the path alone, bytes are fetched only after a renderer is chosen.

| Order | Active file matches | Renderer | Store field consumed |
| ----- | ------------------ | -------- | -------------------- |
| 1 | `c0wrk:review`, `c0wrk:commit:<sha>[/<file>]`, `c0wrk:graph`, `c0wrk:research`, `c0wrk:paper:<slug>` | the matching pseudo-path page (ReviewPage, GitGraphPage, ResearchWorkspace, PaperWorkspace) | none — virtual tab, no disk load |
| 2 | `files[path].loading` | centered spinner | — |
| 3 | `files[path].error` | centered destructive message | — |
| 4 | non-virtual `isImageFilePath(path)` | `ImageFileViewer` | `imageDataUrl` |
| 5 | non-virtual `isDocumentFilePath(path)`, kind `pdf` | `PdfFileViewer` (React.lazy chunk) | `documentDataUrl` |
| 6 | kind `iwork` | `IWorkFileViewer` (React.lazy chunk) | `documentDataUrl` |
| 7 | office kind (`docx`/`xlsx`/`pptx`/`odt`/`ods`/`odp`) | `OfficeFileViewer` (`key={activeFile}`) | `documentDataUrl` |
| 8 | `isDocumentFilePath` but kind `null` | "No preview available for this document format yet." | — |
| 9 | `isBinary` | "Unsupported file format" | — |
| 10 | path under a `.c0wrk` path SEGMENT with one of two known middles — the session-scoped plans dir (`~/.c0wrk/projects/<pid>/<sid>/plans/`) or the legacy root-level `.c0wrk/plans/`; a segment boundary before `.c0wrk` and the fixed middles keep workspace `.c0wrk/<x>/plans/` metadata dirs (and `*.c0wrk`-suffixed components) OUT | `PlanReviewViewer` (`key={activeFile}`) | `content` |
| 11 | otherwise | `DiffHunkNavBar` (when hunks exist) + `CodeMirrorFileViewer` | `content`/`diff`/`hunks`/`language` |

**CSP permissions for the office engine**: the production CSP (`core/csp`) must keep two narrow document-viewer permissions — `script-src 'wasm-unsafe-eval'` (the `@silurus/ooxml` Rust/WASM parser compiles its module) and `worker-src 'self' blob:` (the library parses in a self-contained module Web Worker spawned from a Blob URL even in its default main mode). Without them `viewer.load()` rejects with an untyped `CompileError`/`Worker error` and the generic "This document could not be previewed." notice renders for every Office document; verified against WKWebView with the real policy header.

The image (4) and document (5–8) branches sit **before** the binary branch (9) deliberately: image and document bytes contain null bytes and would otherwise be misrouted as "binary", and a successful `setFileImage`/`setFileDocument` clears any stale `isBinary`/`error` verdict for the path (a content-type change at the same path re-routes on the next open). A `null` kind with bytes present (order 8) is the extension plug-in point for a future document family — an honest notice, never an empty editor.

**Virtual tabs bypass extension routing**: orders 4–8 are gated on `!fileData.virtual`. A virtual tab (`openVirtualFile` — e.g. a blackboard attachment at `c0wrk:attachment/<id>/<original_name>`, whose last segment keeps the attachment's original name) is not a disk file: its content is text supplied directly via `setFileContent`, and no data-URL read ever runs for it. Without the gate, an attachment whose name ends in `.pdf`/`.docx`/`.png`/… would enter the extension-keyed branch with no `documentDataUrl`/`imageDataUrl` and dead-end in the "Unsupported file format" notice instead of rendering its supplied markdown.

The pseudo-path branch (1) is what keeps the data layers away from synthetic tabs: the loader never issues a read RPC for them (`files[path].virtual`), the tree-change refresh skips them, and the persisted snapshot excludes them (see Persistence discipline below).

### Per-kind data pipeline (useFileViewerData)

`loadFile(path, silent)` branches on the same extension predicates:

- **Image** — `readImageAsDataURL` → `setFileImage`. Fetched *before* any `readFile`, so image bytes never round-trip as a (lossy) string; the diff/hunk pipeline is skipped entirely.
- **Document** — `readDocumentAsDataURL` → `setFileDocument`. The image-branch shape: bytes as a base64 data URL before any text read, no diff/hunk pipeline.
- **Text** — `readFile` → null-byte binary verdict (`isBinaryContent`, first 8 KiB) → `setFileContent` + language detection, then the hunk/diff pair for the overlay (one RPC; byte-identical re-reads short-circuit on the viewer-diff epoch, so a staged change — hunks move, bytes do not — still refetches).

Around the branches:

- **In-flight dedup**: one load chain per path. An explicit (re)open joins the running chain; a silent refresh queued mid-chain waits for it to settle and then runs exactly one fresh follow-up read — a refresh never joins a chain that predates the change that scheduled it.
- **Silent refresh cycle**: `workspace:tree_changed` bursts coalesce into one trailing-debounce cycle (400 ms window, 2 000 ms max-wait since the first pending change), scoped to the payload's changed paths when it carries them (directory-covered, separator-normalized), fail-open to every tab otherwise; `git:status_changed` bumps the viewer-diff epoch and schedules a pathless reload. A matched tab re-reads through its branch — including re-fetching image/document data URLs.
- **Virtual tabs** (`openVirtualFile`, every `c0wrk:` page) are skipped by both the loader and the refresh.
- The active-file effect fetches only when the entry is absent or unresolved (content, a data URL, a binary verdict, or an error all count as resolved).

### Backend byte delivery (the document contract)

`ReadDocumentAsDataURL` (Go) is the document tab's byte-delivery counterpart to `ReadImageAsDataURL`, and the deliberate opposite of the markdown auto-render path:

| RPC | Resolution | Trigger | Gate | Size cap |
| --- | ---------- | ------- | ---- | -------- |
| `ReadFileAsDataURL` | `resolveWorkspacePath` — **workspace-contained** | markdown auto-render (no user action) | any file, `mimeByExtension` (image map → stdlib → octet-stream) | none |
| `ReadImageAsDataURL` | `resolveReadablePath` — uncontained | explicit image-tab open | any file, `mimeByExtension` | none |
| `ReadDocumentAsDataURL` | `resolveReadablePath` — uncontained | explicit document-tab open | **fail-closed `documentMimeByExt`** — only the ten document extensions | none |

The uncontained resolution is the explicit-user-open rationale: the viewer must render a document the agent surfaced anywhere on disk, and the RPC never fires during automatic rendering, so it does not widen the auto-render surface. The document path adds what the image path deliberately lacks:

- **Fail-closed extension gate** — the MIME is always the pinned `documentMimeByExt` value (no stdlib registry lookup, no `application/octet-stream` fallback: a sparse host `mime.types` must not make the viewer refuse to render). A non-document extension is an actionable error naming the supported set, never a generic binary path. The gate runs after resolution, so an anchored spelling (`report.pdf#L3`) classifies by its real extension.
- **No byte cap** — the backend imposes no size limit on `ReadFile` or any data-URL path (`ReadFileAsDataURL`, `ReadImageAsDataURL`, `ReadDocumentAsDataURL`). The rendering engines own their own size limits and error handling (pdf.js internal guards; iwork-preview's 80 MiB preview filter; `@silurus/ooxml`'s 128 MiB entry / 256 MiB inflated / 4 096 entries and decoded-image and XLSX worksheet budgets; mermaid's 50 000-character per-diagram `maxTextSize`), and c0wrk must not shrink them. Every read still goes through `safeio` (non-regular refusal) via `safeio.ReadFileLimited(path, math.MaxInt64)`, the explicit no-cap form that bypasses safeio's own 10 MiB `DefaultMaxFileSize`.
- **Intentional unbounded transport** — the no-cap rule is deliberate (ADR-157) and carries an accepted consequence: the full payload is allocated in Go, base64-encoded, sent as one JSON string over the Wails IPC, and decoded in the webview before any engine limit applies. An enormous file can therefore exhaust backend/webview memory or freeze the pane before an engine rejects it. The automatic markdown/paper image path (`ReadFileAsDataURL`) is the sharpest case: workspace containment bounds it to the active workspace, but an untrusted markdown document or `paper.html` can reference any huge workspace file as an image `src`, driving that pipeline on view alone. Recorded as a known trade-off in `SECURITY.md` (Known Risks & Accepted Trade-offs).

**Extension sync contract**: `DOCUMENT_FILE_EXTENSIONS` (frontend) and `documentMimeByExt` (backend) are the same ten extensions — pdf, docx, xlsx, pptx, odt, ods, odp, pages, numbers, key — and `IMAGE_FILE_EXTENSIONS`/`imageMimeByExt` keep the identical contract for the nine image extensions. Drift fails visibly at one of the two ends, never silently: an extension the backend admits but the frontend does not list is never fetched, and one the frontend lists but the backend does not admit fails at the RPC with the supported-set error.

The ten document MIMEs are pinned per extension (Office Open XML and OpenDocument vendor MIMEs, the three `application/x-iwork-*` MIMEs for pages/numbers/key), and `documentKind` collapses the iWork trio into one `'iwork'` kind — the three apps carry different pinned MIMEs on the wire but the viewer treats the family alike.

### Image kind

`ImageFileViewer` paints the data URL inside the shared `usePanZoom` engine: drag-to-pan, wheel-zoom toward the cursor (UI-scale compensated), fit-on-load (never upscales), 1:1 actual size, and a floating toolbar (zoom out / live percentage / zoom in / 1:1 / fit). A new `dataUrl` resets the camera to the initial view and re-fits once the bytes decode (`img.complete` covers the browser-cached case where `load` fires before React attaches the handler). The `alt` text is the file name; a decode failure swaps the picture for an inline "Could not display this image." notice.

### PDF kind (react-pdf over pdf.js)

- **Bytes** — the data URL is decoded to a `Uint8Array` (`dataUrlToBytes`) and handed to react-pdf as `file.data`. pdf.js accepts data-URL strings too, but then decodes them with `fetch`, which custom-scheme webviews may not support — decoding here keeps the pipeline free of any network machinery.
- **Worker** — `ensurePdfWorkerConfigured` runs once before the first `<Document>` mounts: a probe spawns a module worker from the `?url`-imported `pdf.worker.min.mjs` asset (a throwing constructor or a load `error` within the 150 ms grace = refusal) and hands the URL to `GlobalWorkerOptions.workerSrc`; on refusal the worker *module* is imported instead — its `globalThis.pdfjsWorker` registration routes every document through pdf.js' main-thread "fake worker" (slower, functional everywhere). The promise is single-flight, and a failure clears the slot so the next PDF open retries.
- **Engine hardening** (`PDF_HARDENING_OPTIONS`, module-level and identity-stable — react-pdf keys its document cache on the `options` object identity and warns on value-equal-but-not-referentially-equal options): `isEvalSupported: false` (inert on the pinned pdfjs-dist — the eval path was removed upstream — but belt-and-suspenders for any bump that reintroduces it), `disableAutoFetch`/`disableStream: true` (the only byte source is the decoded `Uint8Array` — no URL, no range transport). `cMapUrl`/`standardFontDataUrl` are deliberately never set: pdf.js falls back to system fonts instead of fetching CJK c-maps / standard-14 fonts over the network, so no document can make the webview issue a request.
- **Toolbar** — page navigation ("N / M", aria-live), zoom out / live percentage / zoom in (step 1.25, clamped 0.1–5), fit-to-width (the initial view, re-applied on resize via ResizeObserver; any manual zoom leaves fit mode). A new document resets the camera: first page, no stale page count, back to fit.
- **Links** — `externalLinkTarget="_blank"`; react-pdf's annotation anchors carry `rel="noopener noreferrer nofollow"`, and the pdf.js worker scheme-gates URL annotations through its `createValidAbsoluteUrl` (http/https/ftp/mailto/tel; the raw URL survives only as an unused `unsafeUrl`). The rendered anchors are still plain `<a target="_blank">`, which the Wails webview ignores or opens inside itself — so a capture-phase delegated click handler on the viewer root intercepts every external-scheme anchor (`isExternalUrl`) and routes it through `openExternalURL` (`runtime.BrowserOpenURL` → the system browser), the same rule the markdown link component applies; internal in-document links (`#page=…`, no scheme) stay with pdf.js' own handlers.

### Office/OpenDocument kinds (@silurus/ooxml)

Six kinds render through the silurus Rust/WASM engine: the docx/xlsx/pptx families from `@silurus/ooxml`, and odt/ods/odp through the same viewers with the ODF reader from `@silurus/ooxml-opendocument` — the add-on module (and its WASM) is imported only for an ODF kind, so it stays out of every plain-OOXML document's chunk graph.

- **Families** — docx/pptx paint the component's own `<canvas>` inside a scroll container and get a floating toolbar (page/slide navigation, zoom, fit-to-width, kept fitted via the library's `autoResize`). The canvas/host wrapper MUST span the scroll pane's full width (`w-full`): the silurus viewers compute `fitWidth`/`fitPage` from the wrapper's `parentElement` (`clientWidth`/`clientHeight`), so a shrink-to-fit host reports the canvas's own current width as the pane width — the initial canvas defaults to 300px, documents open tiny, and the fit button computes the same scale (a no-op). Horizontal centering rides auto margins on the host's direct child (`[&>*]:mx-auto`), never `items-center` on the host: a flex item with auto cross-axis margins centers when it fits and collapses to a 0 start offset when it overflows, so a wide zoomed canvas starts at the pane's left edge and scrolls right instead of being clipped off the left. Vertical centering uses `my-auto` on that host (a flex item in the pane's flex row): a fitted slide or page shorter than the pane centers vertically, while the auto margins collapse to 0 on overflow so a tall page scrolls from its top without clipped overflow. The xlsx family hands a container element to `XlsxViewer`, which builds its own canvas, sheet-tab bar and zoom slider inside it (no external toolbar).
- **Lifecycle** — one effect keyed `[dataUrl, kind]`: decode bytes → dynamic-import the family module (+ ODF reader) → construct → publish to the ref → `load(bytes)` → ready. The viewer is published *before* `load` resolves so the cleanup can `destroy()` — and thereby abort — an in-flight load; every phase re-checks a `cancelled` flag, so a StrictMode remount, tab switch, or data-URL change constructs nothing after cancellation. Cleanup stops `autoResize` and destroys exactly once (`destroy()` is terminal; a throw inside it must not break the unmount in progress). `FileViewerContent` mounts `OfficeFileViewer` with `key={activeFile}`: a document→document tab switch REMOUNTS the viewer — the old viewer's `destroy()` runs before the new one claims the canvas/container. The canvas/host tree itself is mounted in EVERY state (error and loading render as overlays, never replacing branches): the effect captures the refs at its start, so a replacing error branch would leave the next data-URL change — a silent tree-change refresh after the file was rewritten on disk — holding null refs and stuck on the loading overlay forever.
- **Error contract** — failures branch on the library's typed `code` field (`unsupported-content`, `not-ooxml`, the encrypted trio, resource/image limits, `parser-crashed`, `companion-runtime-mismatch`), never on message text, and map to product-level sentences via `officePreviewErrorMessage` (untyped failures get one generic sentence). Background failures (viewer-managed work with no awaited Promise — e.g. later virtualized page rendering) surface through the same inline notice. Navigation/zoom/fit rejections are fire-and-forget (`fire()` swallows them): the viewer keeps showing the last successfully rendered page, and no unhandled rejection reaches the console.
- **MathJax** is deliberately not wired in (~4 MB, opt-in): equations are skipped rather than rendered.

### iWork kind (iwork-preview)

iWork packages are proprietary IWA protobuf zips, but files saved with the default "Include Preview in Document" option carry an embedded QuickLook PDF of the exact layout. `IWorkFileViewer` extracts that PDF on the main thread (`extractPreviewPdf`) and hands it to `PdfFileViewer` — a two-library chain instead of any iWork-native renderer.

The extraction has three terminal outcomes, each with its own surface: extracted bytes are re-encoded as a PDF data URL (chunked `String.fromCharCode`/`btoa` at 32 KiB per chunk — the variadic call has an engine-bounded argument limit) and rendered as a PDF; `null` renders the no-preview notice explaining how to get a preview into the file (re-save with the option on; documents from iWork '09 or earlier never contained one); a thrown error renders the error notice with the reason. A `cancelled` flag drops a stale result when the tab switches mid-extraction. A degenerate (e.g. empty) extracted payload is still handed to `PdfFileViewer` — its own parse-error notice owns PDF validity; each layer reports only its own failure.

### Persistence discipline

Document and image bytes are in-memory only. The store's `partialize` persists exactly: `openTabs` (virtual tabs filtered out), `activeFile` (nulled when virtual), `width`, `collapsed`, `pinned`, `fileIcons`. `content`, `imageDataUrl`, `documentDataUrl`, hunks/diffs and reading positions are deliberately absent — a restart rehydrates the tab set and re-fetches on activation (`restoreProjectFiles` reopens tabs with loading placeholders). `closeFile` destructures the `files[path]` entry out of the map — the bytes die with the tab; `closeAllFiles` clears `files` outright.

### Component policy (ready-made renderers, canvas-only)

Untrusted documents render through ready-made, maintained, permissively-licensed third-party components that paint engine canvases; the app never hand-rolls format parsers or renderers, and never adopts a renderer that injects document-derived HTML into the DOM. The chosen set, every version pinned exactly:

- **react-pdf 11** (MIT) over **pdfjs-dist** (Apache-2.0) — the PDF engine (canvas + its own text/annotation layers).
- **@silurus/ooxml** + **@silurus/ooxml-opendocument** (MIT) — the Office/OpenDocument renderers: a Rust/WASM engine painting canvases, with the ODF readers as an optional add-on.
- **iwork-preview** (MIT; fflate MIT) — local extraction of the embedded QuickLook preview PDF, feeding the PDF engine.

All engines run locally in the webview — bytes never leave the app, no cloud conversion service is involved. Rejected alternatives, and the posture each fails:

- **WebODF, docx-preview, PPTXjs** — HTML/DOM renderers: they build the document view as markup injected into the webview DOM, re-opening exactly the untrusted-content channel (raw HTML derived from document bytes landing in the DOM) that the canvas-only invariant closes.
- **SheetJS** — a spreadsheet *data* parser, not a layout renderer: adopting it would mean implementing spreadsheet pagination/layout/rendering in-app — the maintenance burden the ready-component policy exists to avoid.
- **Commercial document SDKs** (Nutrient/PSPDFKit, Apryse, Aspose, GroupDocs and the like) — closed-source, paid licensing: incompatible with the pinned, audited, permissively-licensed supply chain, and unauditable blobs would sit between untrusted bytes and the screen.

## Error Handling

- **Loader level** — any read RPC failure lands in `files[path].error` and renders as a centered destructive message; the API wrappers validate the string result at the boundary and log through the frontend logger. The backend's extension-gate errors are actionable by construction (they name the supported extension set). Size limits belong to the rendering engines, and their failures surface through each engine's own error path below.
- **Unresolved data** — an image/document branch whose data URL is absent renders "Unsupported file format"; a document with bytes but no renderer family (kind `null`) renders "No preview available for this document format yet." — the per-kind plug-in point.
- **PDF** — worker-init failure renders "PDF support failed to initialize" (reopening the file or restarting retries: the single-flight slot is cleared on failure); a damaged/unparseable PDF renders a notice naming the file with the parse reason; a page that fails to load or render (a pdf.js internal limit, e.g. an over-large image) renders a page-level notice naming the page and reason with an explicit Retry action, and clears on navigation, a zoom/fit change, or a new document — so a scale-dependent failure recovers in place by zooming out (a fresh `<Page>` attempt via the retry nonce/key).
- **Office** — the typed-code product messages above, including the library's limit codes (`ooxml-resource-limit`, `font-source-limit`, `ooxml-decoded-image-limit`, `ooxml-tiff-decode`); the loading overlay covers the import+load phase, and a failure (load rejection or a background failure through `onError`) renders the same notice as an opaque overlay over the still-mounted canvas tree — the next data-URL change (the silent tree-change refresh) re-runs the load and recovers the pane.
- **iWork** — the no-preview guidance (which also notes that an embedded preview over the extractor's size limit is skipped) and the extraction-error notice above.
- **Image** — a decode failure renders the "Could not display this image." notice.
- **Text** — the binary verdict renders "Unsupported file format"; the hunk/diff RPC failing is non-fatal (the panel simply does not render, and the next refresh retries).

## Invariants

- The plan viewer renders the published Markdown, including its `Depends on:` lines. Adding review notes leaves the plan file untouched.
- The dispatch order is fixed: pseudo-path → loading → error → image → document → binary → plan → text, with image and document judged before the binary verdict.
- Untrusted document bytes render only through third-party engine renderers — the pdf.js canvas/text/annotation layers and the silurus canvases; the app never builds DOM/HTML from document bytes (no `dangerouslySetInnerHTML`, `innerHTML`, `insertAdjacentHTML`, or `eval` on the document path).
- Image and document bytes are fetched only on an explicit user open of that tab; neither `ReadImageAsDataURL` nor `ReadDocumentAsDataURL` ever fires during markdown auto-render — that path stays on the workspace-contained `ReadFileAsDataURL`.
- No c0wrk byte cap applies to viewer payloads (text, image or document): the rendering engines own their size limits and errors, and the backend never shrinks them. This is an intentional trade-off (ADR-157): the full payload reaches the Go allocation, IPC JSON and webview — including the auto-render `ReadFileAsDataURL` image path — so a huge workspace file or a large explicit-open document can exhaust memory before an engine limit applies (`SECURITY.md`, Known Risks & Accepted Trade-offs). Non-regular files are still refused by `safeio`.
- `documentDataUrl`, `imageDataUrl`, `content`, hunks/diffs, and reading positions live in memory only; the persisted store carries tabs, geometry and icons, and `closeFile` drops the file's entry — bytes die with the tab.
- The frontend extension sets and the backend MIME maps stay in lockstep (`DOCUMENT_FILE_EXTENSIONS` ↔ `documentMimeByExt`, `IMAGE_FILE_EXTENSIONS` ↔ `imageMimeByExt`); drift fails visibly at one of the two ends, never silently.
- pdf.js always receives bytes as a decoded `Uint8Array` — never a URL — and `cMapUrl`/`standardFontDataUrl` are never set, so no document can make the webview issue a network request.
- A page-level pdf.js failure recovers in place: the error notice carries Retry (clears the error + bumps the `<Page>` mount key), and a navigation, zoom/fit change, or new document clears the error — a single-page PDF at a scale-dependent limit is never stranded on the notice.
- A document→document tab switch remounts the Office viewer (`key={activeFile}`) so the old viewer's `destroy()` runs before the new one claims the canvas; the office lifecycle destroys exactly once and constructs nothing after cancellation.
- The office canvas/host tree stays mounted in every state — failures render as overlays, never as replacing branches — so a data-URL change after a failed load re-runs the load instead of hanging on the loading overlay with dead refs.
- The docx/pptx host element spans the scroll pane's full width so the library's `fitWidth`/`fitPage` measure the pane (the wrapper's `parentElement`), not the canvas's own current size — a shrink-to-fit host makes the initial fit and the fit button no-ops. It also carries `my-auto` so short content (a fitted slide) centers vertically in the pane and overflowing content still scrolls from its top; horizontal centering rides auto margins on the direct child (never `items-center` on the host, which gives an overflowing canvas a negative start offset and clips its left part).
- Every annotation-layer link with an external scheme is dispatched through `openExternalURL` (system browser); no document link ever navigates the app webview.
- The base64 data-URL codecs live in one shared module (`lib/dataUrl.ts`) — never per-component copies — so a codec fix reaches every document viewer.
- iWork extraction hands degenerate PDF bytes to `PdfFileViewer` — each layer reports only its own failure.
- The engines ride lazy boundaries: PDF and iWork are `React.lazy` chunks, the silurus families (and their WASM) are per-family dynamic imports — no engine code lands in the renderer entry bundle.
- Every document surface sizes in percentages and device-pixel-ratio-aware canvases with no raw viewport units and no raw pointer coordinates (the [ui-scale](ui-scale.md) coordinate model) — the viewer renders identically at any UI scale.

## Related Specs

- [desktop-frontend.md](../../contracts/desktop-frontend.md) — the `ReadFileAsDataURL`/`ReadImageAsDataURL`/`ReadDocumentAsDataURL` RPC rows and the path-containment boundary rationalization (auto-render containment vs explicit-open readability)
- [stores.md](stores.md) — `fileViewerStore`: the tab set, per-path entries, persistence partialize
- [README.md](README.md) — the domain overview: the viewer panel layout (pinned column / floating overlay) and the Stack entry for the document engines
- [rendering.md](rendering.md) — the markdown image auto-render (the contained `ReadFileAsDataURL` twin this viewer's byte paths are contrasted against) and the image-branch behavior note in its Error Handling section
- [git-history.md](git-history.md) — the `c0wrk:graph` pseudo-path page this dispatcher renders
- [../review.md](../review.md) — the `c0wrk:review` / `c0wrk:commit:<sha>` pseudo-path pages
- [ui-scale.md](ui-scale.md) — the zoom-safety coordinate model the pan/zoom engine and the engine canvases obey
- [SECURITY.md](../../../SECURITY.md) — the ASI04 untrusted-content posture the canvas-only and bytes-on-explicit-open invariants implement
