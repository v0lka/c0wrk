/**
 * Import the pdf.js worker module on the main thread — the "fake worker"
 * fallback for webviews that refuse custom-scheme dedicated workers (the
 * desktop shell serves the bundle from `wails://…`, not `http(s)://`).
 *
 * The import is performed purely for its side effect: evaluating
 * `pdf.worker.min.mjs` registers `globalThis.pdfjsWorker`, which pdf.js
 * consults *before* attempting its own worker spawn — every document then
 * renders through the main-thread engine, with no worker and no runtime URL
 * import involved.
 *
 * Isolated in its own module so the import statement is a single seam the
 * worker-configuration tests can mock (a chunk-load failure is the one
 * failure mode of this path worth pinning).
 */
export async function loadPdfWorkerModule(): Promise<void> {
  await import('pdfjs-dist/build/pdf.worker.min.mjs')
}
