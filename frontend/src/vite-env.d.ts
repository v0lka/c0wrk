/// <reference types="vite/client" />

declare const __APP_VERSION__: string

/**
 * The pdf.js worker module (imported by lib/pdfWorker.ts as the main-thread
 * fallback when the webview refuses custom-scheme dedicated workers). It has
 * no bundled TypeScript declarations; only its side effect — registering
 * `globalThis.pdfjsWorker` — is used, so the export is typed minimally.
 */
declare module 'pdfjs-dist/build/pdf.worker.min.mjs' {
  export const WorkerMessageHandler: unknown
}

/**
 * iwork-preview — extracts the embedded QuickLook preview PDF from iWork
 * files (.pages/.numbers/.key). The package ships no TypeScript
 * declarations; the single export this app consumes is typed here. The
 * function is synchronous (unzipSync under the hood) and returns `null`
 * when the archive has no preview entry (saved without "Include Preview in
 * Document") or is not a zip at all (pre-2013 iWork bundles).
 */
declare module 'iwork-preview' {
  export function extractPreviewPdf(fileBuf: Uint8Array): Uint8Array | null
}
