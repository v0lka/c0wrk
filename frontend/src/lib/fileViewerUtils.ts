/**
 * Check if file content is binary by looking for null bytes in the first 8KB.
 */
export function isBinaryContent(content: string): boolean {
  const check = content.slice(0, 8192)
  for (let i = 0; i < check.length; i++) {
    if (check.charCodeAt(i) === 0) return true
  }
  return false
}

/**
 * Image file extensions the file viewer renders as pictures instead of text.
 * Covers every format the webview can paint in an <img>: the raster formats
 * (png, jpg/jpeg, gif, webp, bmp, ico, avif) plus the vector SVG. Kept in sync
 * with the backend's `imageMimeByExt` map (backend/frontend_api_workspace.go),
 * which guarantees an `image/*` MIME on the data URL the renderer receives.
 */
export const IMAGE_FILE_EXTENSIONS = new Set([
  'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'ico', 'svg', 'avif',
])

/**
 * Report whether a path points at a viewable image file, judged by its
 * extension alone (no I/O). The file viewer uses this to route the tab to the
 * image renderer instead of the code/markdown editor, and to decide whether to
 * fetch bytes as a data URL rather than read them as text.
 *
 * Synthetic pseudo-paths (e.g. `c0wrk:review`, `c0wrk:paper:<slug>`) carry no
 * extension and always return false.
 */
export function isImageFilePath(path: string): boolean {
  const dot = path.lastIndexOf('.')
  if (dot < 0) return false
  return IMAGE_FILE_EXTENSIONS.has(path.slice(dot + 1).toLowerCase())
}

/**
 * Document file extensions the file viewer routes to its document renderer
 * instead of the code/markdown editor: the Office Open XML trio
 * (docx/xlsx/pptx), the OpenDocument trio (odt/ods/odp), PDF, and the iWork
 * trio (pages/numbers/key). Kept in sync with the backend's
 * `documentMimeByExt` map (backend/frontend_api_workspace.go) — that map
 * doubles as `ReadDocumentAsDataURL`'s fail-closed extension gate, so an
 * extension admitted there but not here is never fetched, and one listed here
 * but not there fails at the RPC with the supported-set error (the same
 * sync contract `IMAGE_FILE_EXTENSIONS` keeps with `imageMimeByExt`).
 */
export const DOCUMENT_FILE_EXTENSIONS = new Set([
  'pdf', 'docx', 'xlsx', 'pptx', 'odt', 'ods', 'odp', 'pages', 'numbers', 'key',
])

/**
 * The document family a path belongs to, picking the renderer (and later the
 * per-kind fallback UI). The iWork trio collapses to one `'iwork'` kind: the
 * three apps carry different pinned MIMEs on the wire, but the viewer treats
 * the family alike. `'docx'`/`'xlsx'`/`'pptx'`/`'odt'`/`'ods'`/`'odp'` are
 * their extension verbatim; `'pdf'` likewise.
 */
export type DocumentKind = 'pdf' | 'docx' | 'xlsx' | 'pptx' | 'odt' | 'ods' | 'odp' | 'iwork'

/** The extensions that collapse into the shared 'iwork' kind (see DocumentKind). */
const IWORK_EXTENSIONS = new Set(['pages', 'numbers', 'key'])

/**
 * Report whether a path points at a document file, judged by its extension
 * alone (no I/O) — the routing predicate for the viewer's document branch,
 * which fetches bytes as a data URL via `readDocumentAsDataURL` instead of
 * reading them as text.
 *
 * Synthetic pseudo-paths (e.g. `c0wrk:review`, `c0wrk:paper:<slug>`) carry no
 * extension and always return false.
 */
export function isDocumentFilePath(path: string): boolean {
  const dot = path.lastIndexOf('.')
  if (dot < 0) return false
  return DOCUMENT_FILE_EXTENSIONS.has(path.slice(dot + 1).toLowerCase())
}

/**
 * The document kind for a supported path, or `null` when the path is not a
 * document (`null`, not a throw: the caller routes on `isDocumentFilePath`
 * first in the hot path, and this is the lookup for renderer selection).
 */
export function documentKind(path: string): DocumentKind | null {
  const dot = path.lastIndexOf('.')
  if (dot < 0) return null
  const ext = path.slice(dot + 1).toLowerCase()
  if (!DOCUMENT_FILE_EXTENSIONS.has(ext)) return null
  if (IWORK_EXTENSIONS.has(ext)) return 'iwork'
  return ext as DocumentKind
}

/**
 * Extract file name from a full path.
 * Handles synthetic pseudo-paths (e.g. 'c0wrk:review') by returning the
 * portion after the colon, title-cased.
 */
export function fileNameFromPath(path: string): string {
  // Commit review tab: "c0wrk:commit:<sha>" → "Commit <short-sha>"; the
  // graph page's per-file variant "c0wrk:commit:<sha>/<path>" appends the
  // file's basename — two file tabs of one commit stay distinguishable.
  if (path.startsWith('c0wrk:commit:')) {
    const rest = path.slice('c0wrk:commit:'.length)
    const slash = rest.indexOf('/')
    if (slash === -1) return `Commit ${rest.slice(0, 7)}`
    const file = rest.slice(slash + 1)
    return `Commit ${rest.slice(0, 7)} · ${(file.split('/').pop() ?? file) || file}`
  }
  // Paper workspace tab: "c0wrk:paper:<slug>" → the slug (the workspace header
  // carries the full title once the record resolves).
  if (path.startsWith('c0wrk:paper:')) {
    const slug = path.slice('c0wrk:paper:'.length)
    return slug || 'Paper'
  }
  // Answer presentation tab: "c0wrk:answer:<answer_id>" → "Answer" (the answer id
  // is a correlation key, not display text — ANSWER_TAB_PREFIX in
  // stores/answerPresentationsStore; the literal is inlined here so this lib
  // stays free of store imports, the c0wrk:graph precedent).
  if (path.startsWith('c0wrk:answer:')) {
    return 'Answer'
  }
  // History viewer tab: "c0wrk:graph" → "Git History" (GIT_GRAPH_TAB_PATH
  // in stores/gitPanelStore; the literal is inlined here so this lib stays
  // free of store imports).
  if (path === 'c0wrk:graph') {
    return 'Git History'
  }
  if (path.startsWith('c0wrk:') && !path.includes('/')) {
    const label = path.slice('c0wrk:'.length)
    return label.charAt(0).toUpperCase() + label.slice(1)
  }
  return path.split('/').pop() ?? path
}

/**
 * The scrollTop to restore for a saved reading position against the live
 * scroll geometry: the saved offset verbatim when the content height is
 * unchanged, proportionally scaled when the file changed between save and
 * restore (silent auto-refresh after `workspace:tree_changed`, an external
 * edit while the viewer was collapsed). Degenerate geometries — no live
 * content yet, or a save that recorded no height — restore to the top.
 */
export function restoreScrollTop(
  saved: { scrollTop: number; scrollHeight: number },
  scrollHeight: number,
): number {
  if (scrollHeight <= 0 || saved.scrollHeight <= 0) return 0
  if (saved.scrollHeight === scrollHeight) return saved.scrollTop
  return Math.round((saved.scrollTop * scrollHeight) / saved.scrollHeight)
}
