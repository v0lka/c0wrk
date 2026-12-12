/**
 * Base64 `data:` URL codecs shared by the file-viewer document viewers
 * (PDF via react-pdf, the Office/OpenDocument canvas families, the iWork
 * preview-extraction chain). One implementation instead of per-component
 * copies: a fix here (chunking, validation) reaches every viewer at once.
 *
 * The decode direction is the inverse of the backend's
 * `ReadDocumentAsDataURL` encoding (RFC 2397 `data:<mime>;base64,<payload>`);
 * splitting on the FIRST comma keeps any MIME prefix out of the base64
 * alphabet, and `atob` rejects malformed input itself — the callers' error
 * paths then report it.
 */

/**
 * Decode the base64 payload of a `data:` URL into the raw bytes pdf.js
 * (`file.data`) and `extractPreviewPdf` accept. pdf.js also accepts data-URL
 * strings, but decodes them with `fetch`, which custom-scheme webviews may
 * not support — decoding here keeps the pipeline free of any network
 * machinery.
 */
export function dataUrlToBytes(dataUrl: string): Uint8Array<ArrayBuffer> {
  const comma = dataUrl.indexOf(',')
  const base64 = comma === -1 ? dataUrl : dataUrl.slice(comma + 1)
  const binary = atob(base64)
  const bytes = new Uint8Array(binary.length)
  for (let i = 0; i < binary.length; i++) {
    bytes[i] = binary.charCodeAt(i)
  }
  return bytes
}

/**
 * The same decode as `dataUrlToBytes`, in the `ArrayBuffer` form every
 * silurus viewer's `load()` accepts. `dataUrlToBytes` allocates its own
 * exactly-sized backing buffer, so the view's buffer IS the decoded payload
 * — no copy.
 */
export function dataUrlToArrayBuffer(dataUrl: string): ArrayBuffer {
  return dataUrlToBytes(dataUrl).buffer
}

/**
 * Characters per `String.fromCharCode` spread. The variadic call has an
 * engine-bounded argument limit (~65k on older Safari, higher elsewhere);
 * 32 KiB is the widely used safe chunk that keeps multi-megabyte previews
 * encodable in one pass.
 */
const BASE64_CHUNK = 0x8000

/**
 * Re-encode raw PDF bytes as the base64 `data:` URL `PdfFileViewer` consumes
 * (its input contract — reusing the viewer as-is rather than teaching it a
 * second input shape). Chunked per `BASE64_CHUNK` so a multi-megabyte
 * preview never hits the call-argument limit.
 */
export function bytesToPdfDataUrl(bytes: Uint8Array): string {
  let binary = ''
  for (let i = 0; i < bytes.length; i += BASE64_CHUNK) {
    binary += String.fromCharCode(...bytes.subarray(i, i + BASE64_CHUNK))
  }
  return `data:application/pdf;base64,${btoa(binary)}`
}
