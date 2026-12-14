// answerArtifactMessages — the postMessage protocol boundary of the
// answer-artifact iframe (specs/domains/answer-presentation.md, ADR-154).
// Everything that arrives from inside the sandboxed frame is UNTRUSTED
// DATA: the receiver validates the SENDER first (event.source === the
// expected iframe content window), then the closed versioned message set,
// the per-type caps, and the link scheme — and every field is rendered by
// the caller as plain text, never as HTML.
//
// Pure module on purpose (the paperHtmlSanitize discipline): no React, no
// DOM access, no stores — the component passes event.source, the iframe's
// contentWindow, and event.data as plain values, so the whole boundary is
// unit-testable without a webview, and the component file stays
// component-only (React Fast Refresh).

/** The only protocol version the receiver understands. */
export const ARTIFACT_MESSAGE_VERSION = 1

/** The protocol's height window (px) — the bridge clamps before sending,
 *  the parent clamps again (the parent trusts nothing the frame sends). */
export const ARTIFACT_HEIGHT_MIN_PX = 64
export const ARTIFACT_HEIGHT_MAX_PX = 2000

/** The export payload cap, in UTF-8 BYTES (not UTF-16 code units — the
 *  caps mirror the Go-side byte caps). */
export const ARTIFACT_EXPORT_MAX_BYTES = 64 * 1024

/** The error-message cap, in UTF-8 bytes. */
export const ARTIFACT_ERROR_MAX_BYTES = 512

/** The link scheme check: exactly ^https?:// — javascript:, data:, file:,
 *  ftp:, and protocol-relative URLs all fail closed. */
const ARTIFACT_LINK_RE = /^https?:\/\//

export type ArtifactExportFormat = 'text' | 'json'

/** The closed message set (frame → parent). Every field of every variant
 *  is untrusted data; the receiver inserts values as plain text only. */
export type ArtifactMessage =
  | { v: 1; type: 'height'; px: number }
  | { v: 1; type: 'export'; format: ArtifactExportFormat; payload: string }
  | { v: 1; type: 'link'; url: string }
  | { v: 1; type: 'error'; message: string }

const encoder = new TextEncoder()

/** UTF-8 byte length of a string (NOT `.length`, which counts UTF-16 code
 *  units — a 64 KiB cap must bound bytes, or multibyte payloads sail
 *  through). */
export function artifactByteLength(s: string): number {
  return encoder.encode(s).length
}

/** Clamps a height value into the protocol's 64..2000 px window, rounded
 *  to whole pixels. Non-finite inputs collapse to the semantically nearest
 *  bound (NaN — no information — to the floor): the validator rejects
 *  non-numeric heights before this runs, but the clamp is the parent's own
 *  defense-in-depth and must never produce `NaNpx`. */
export function clampArtifactHeight(px: number): number {
  if (Number.isNaN(px)) return ARTIFACT_HEIGHT_MIN_PX
  if (!Number.isFinite(px)) return px > 0 ? ARTIFACT_HEIGHT_MAX_PX : ARTIFACT_HEIGHT_MIN_PX
  const clamped = Math.min(ARTIFACT_HEIGHT_MAX_PX, Math.max(ARTIFACT_HEIGHT_MIN_PX, px))
  return Math.round(clamped)
}

function isFiniteNumber(v: unknown): v is number {
  return typeof v === 'number' && Number.isFinite(v)
}

/** Validates one incoming postMessage against the closed artifact
 *  protocol.
 *
 *  - `source` is the event's sender (event.source);
 *  - `contentWindow` is the iframe window the receiver expects — a message
 *    from ANY other window (including null and an unmounted frame) is
 *    rejected before its data is even inspected;
 *  - `data` is the raw event payload.
 *
 *  Returns the typed message, or null on any failure — an invalid message
 *  is dropped whole, never partially applied (one of the two deliberate
 *  fail-closed points in this fail-open subsystem).
 *
 *  Note: the height variant validates SHAPE ONLY (a finite number). The
 *  64..2000 clamp is the parent's APPLICATION policy (clampArtifactHeight)
 *  — a valid-but-huge px is a well-formed message the caller clamps, while
 *  a non-numeric px is not a message at all. */
export function parseArtifactMessage(
  source: unknown,
  contentWindow: unknown,
  data: unknown,
): ArtifactMessage | null {
  if (source === null || source === undefined) return null
  if (contentWindow === null || contentWindow === undefined) return null
  if (source !== contentWindow) return null
  if (typeof data !== 'object' || data === null) return null
  const d = data as Record<string, unknown>
  if (d.v !== ARTIFACT_MESSAGE_VERSION) return null
  switch (d.type) {
    case 'height': {
      if (!isFiniteNumber(d.px)) return null
      return { v: ARTIFACT_MESSAGE_VERSION, type: 'height', px: d.px }
    }
    case 'export': {
      if (d.format !== 'text' && d.format !== 'json') return null
      if (typeof d.payload !== 'string') return null
      if (artifactByteLength(d.payload) > ARTIFACT_EXPORT_MAX_BYTES) return null
      return {
        v: ARTIFACT_MESSAGE_VERSION,
        type: 'export',
        format: d.format,
        payload: d.payload,
      }
    }
    case 'link': {
      if (typeof d.url !== 'string') return null
      if (!ARTIFACT_LINK_RE.test(d.url)) return null
      return { v: ARTIFACT_MESSAGE_VERSION, type: 'link', url: d.url }
    }
    case 'error': {
      if (typeof d.message !== 'string') return null
      if (artifactByteLength(d.message) > ARTIFACT_ERROR_MAX_BYTES) return null
      return { v: ARTIFACT_MESSAGE_VERSION, type: 'error', message: d.message }
    }
    default:
      return null
  }
}
