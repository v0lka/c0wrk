# ADR-157: Viewer size limits are owned by the rendering engines

## Status

Accepted

## Context

The File Viewer delegates rendering to third-party engines: `@silurus/ooxml` (Office/OpenDocument), `iwork-preview` (Pages/Numbers/Keynote), `pdf.js` via react-pdf (PDF), and `mermaid` (fenced diagrams in markdown). Each engine carries its own size and resource policy and its own error reporting — silurus: 128 MiB archive entry, 256 MiB distinct inflated bytes, 4 096 entries, decoded-image budgets, XLSX worksheet budgets; iwork-preview: an 80 MiB preview-entry filter; pdf.js: internal guards and no whole-file limit; mermaid: a 50 000-character `maxTextSize`.

On top of those, c0wrk imposed transport-side byte caps: `ReadFile` 8 MiB, data-URL 8 MiB, document 64 MiB, plus `PAPER_HTML_MAX_BYTES` (8 MiB) on rendered paper HTML and `answerFragmentMaxBytes` (256 KiB) on generated answer fragments. The document cap was strictly lower than the engines it fronted (silurus's 128/256 MiB, iwork-preview's 80 MiB) and added a limit where pdf.js has none; the text cap refused markdown files a mermaid/react-markdown renderer could handle. c0wrk silently shrank the capability of the engines it chose, and its own "file too large" error preempted the engine's typed error.

## Decision

1. **c0wrk imposes no viewer-side byte cap.** `ReadFile`, `ReadFileAsDataURL`, `ReadImageAsDataURL` and `ReadDocumentAsDataURL` read the full file through `safeio.ReadFileLimited(path, math.MaxInt64)` — the explicit no-cap form that keeps safeio's non-regular-file refusal and bypasses its 10 MiB `DefaultMaxFileSize`. The `maxViewerFileSize` / `maxDataURLSize` / `maxDocumentDataURLSize` constants are removed.
2. **Frontend viewer caps are removed.** `PAPER_HTML_MAX_BYTES` (and `paperHtmlByteLength`) no longer refuses oversized paper HTML; `answerFragmentMaxBytes` no longer rejects an answer fragment on size, and the generation retry hint no longer cites a byte cap. `PAPER_HTML_TREE_CACHE_MAX` (an LRU cache bound) and the answer postMessage payload/error caps (message-channel protocol bounds) remain — they are not payload-size limits.
3. **Each engine's own limit and error is authoritative.**
   - `@silurus/ooxml` — typed limit codes map to product notices: `ooxml-resource-limit` (package + XLSX worksheet budgets), `font-source-limit`, `ooxml-decoded-image-limit`, `ooxml-tiff-decode`.
   - `iwork-preview` — its 80 MiB preview filter returns null; the no-preview notice states that an embedded preview over the extractor's size limit is skipped (the library exposes no distinct error for the skip).
   - `pdf.js` — document load errors keep the existing notice; a page-level load/render failure (e.g. an internal image/size limit) renders a per-page notice that clears on navigation.
   - `mermaid` — its 50 000-character `maxTextSize` handling is left in place (c0wrk does not override it); markdown files are no longer capped at 8 MiB before rendering.
4. **Caps that are not viewer payload caps stay**: the fail-closed extension gates (`documentMimeByExt`, `imageMimeByExt`), the binary probe's 8 KiB sample, vector-index/spec/sdd/paper-parser caps, attachment upload caps, and the paper-original fetch byte caps.

## Consequences

- Files the engines can render are no longer refused by c0wrk; the engines' own limits and error messages govern the ceiling.
- Very large files now reach the Go reader allocation and the IPC JSON string without a transport bound, so an enormous file can exhaust memory in the backend or webview. This is accepted as the price of not shrinking engine capability; the engines' own guards still bound what they parse and render.
- The `ReadFile`/data-URL RPCs no longer return "file too large"; the extension-gate error remains.
- Specs updated: `specs/domains/frontend/file-viewer.md`, `specs/contracts/desktop-frontend.md`, `specs/domains/workspace.md`, `specs/domains/answer-presentation.md`, `SECURITY.md`.

## Alternatives Considered

- **Keep a c0wrk ceiling at or above the engines' limits** (e.g. 256 MiB documents, 80 MiB iWork): rejected — any single ceiling still misstates per-engine policy (pdf.js has none) and re-couples c0wrk to tool versions.
- **Raise each cap to match the corresponding engine** (128/256 MiB documents, 80 MiB iWork): rejected — still shrinks pdf.js, which has no whole-file limit, and duplicates engine constants that drift on every upgrade.
- **Make the cap a config knob**: rejected — puts the operator between c0wrk and the engines' own limits and adds a tuning surface for a transport concern.
- **Keep the answer-fragment byte cap only**: rejected — inconsistent with the no-viewer-cap rule.

## Related

- [154-answer-presentation.md](154-answer-presentation.md) — superseded in part (the answer-fragment byte cap)
- [file-viewer.md](../domains/frontend/file-viewer.md)
- [answer-presentation.md](../domains/answer-presentation.md)
