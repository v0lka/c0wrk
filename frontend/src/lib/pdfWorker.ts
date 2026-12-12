import { pdfjs } from 'react-pdf'
import { loadPdfWorkerModule } from './loadPdfWorkerModule'
import pdfWorkerUrl from 'pdfjs-dist/build/pdf.worker.min.mjs?url'

/**
 * How long the viability probe waits for an asynchronous worker load failure
 * before deciding that workers are fine in this webview. A failed script
 * fetch reports itself through the Worker's `error` event — a local,
 * same-scheme asset does so within a few task ticks; the window only exists
 * to separate "slow cold load" from "webview refuses workers", and a worker
 * that fails after the window is still caught by pdf.js' own error-event
 * fallback.
 */
const WORKER_PROBE_GRACE_MS = 150

/** Where the pdf.js engine ends up running after configuration. */
export type PdfWorkerMode = 'worker' | 'main-thread'

let configurePromise: Promise<PdfWorkerMode> | null = null

/**
 * Configure the pdf.js worker exactly once, before the first `<Document>`
 * mounts (the lazy PDF viewer awaits this — see PdfFileViewer).
 *
 * Primary path: the `?url`-imported worker asset URL is handed to pdf.js via
 * `GlobalWorkerOptions.workerSrc`, and pdf.js spawns and manages its own
 * dedicated module worker (including its internal error-event fallback).
 *
 * Fallback path: webviews can refuse dedicated workers served from the app's
 * custom scheme (the desktop shell serves the bundle from `wails://…`, not
 * from `http(s)://`). The probe below detects that refusal — a throwing
 * `Worker` constructor or a load `error` event — and pre-imports the worker
 * *module* instead. Importing `pdf.worker.min.mjs` registers
 * `globalThis.pdfjsWorker` as a side effect (the module itself does this on
 * evaluation), and pdf.js consults that registration *before* attempting its
 * own spawn, routing every document through its "fake worker": the engine
 * runs on the main thread, with no worker and no runtime URL import. Slower
 * (rendering competes with the UI thread) but functional everywhere.
 *
 * The promise is single-flight; a failure clears the slot so the next PDF
 * open retries instead of caching the rejection.
 */
export function ensurePdfWorkerConfigured(): Promise<PdfWorkerMode> {
  if (!configurePromise) {
    configurePromise = configure().catch((err: unknown) => {
      configurePromise = null
      throw err
    })
  }
  return configurePromise
}

async function configure(): Promise<PdfWorkerMode> {
  if (await probeWorker(pdfWorkerUrl)) {
    pdfjs.GlobalWorkerOptions.workerSrc = pdfWorkerUrl
    return 'worker'
  }
  // Webview refused the worker: run the engine on the main thread (the
  // import's globalThis.pdfjsWorker registration is what actually switches
  // pdf.js over — see loadPdfWorkerModule).
  await loadPdfWorkerModule()
  // Still set workerSrc: the fake-worker path never reads it, but the
  // invariant "configured ⇒ workerSrc set" keeps diagnostics sane.
  pdfjs.GlobalWorkerOptions.workerSrc = pdfWorkerUrl
  return 'main-thread'
}

/**
 * Probe whether this environment can spawn a module worker from the app's
 * own asset URL. The probe worker is terminated immediately either way —
 * pdf.js spawns (and supervises) its own worker afterwards, whose
 * `workerSrc` is only set when the probe succeeded.
 */
function probeWorker(url: string): Promise<boolean> {
  return new Promise((resolve) => {
    let worker: Worker
    try {
      worker = new Worker(url, { type: 'module' })
    } catch {
      // Synchronous refusal (e.g. a SecurityError on custom schemes).
      resolve(false)
      return
    }
    let settled = false
    const finish = (ok: boolean): void => {
      if (settled) return
      settled = true
      worker.terminate()
      resolve(ok)
    }
    worker.addEventListener('error', () => finish(false), { once: true })
    setTimeout(() => finish(true), WORKER_PROBE_GRACE_MS)
  })
}
