// answerArtifactMessages — the receiver-side security boundary of the
// answer-artifact postMessage protocol. Everything below arrives from
// INSIDE the sandboxed frame: untrusted data. The tests pin the two legs
// the spec names: the SENDER check (a message from any window other than
// the expected iframe content window is dropped before its data is even
// inspected) and the closed, versioned, per-type-capped message set — plus
// the byte (not code-unit) accounting the caps depend on.

import { describe, expect, it } from 'vitest'
import {
  ARTIFACT_ERROR_MAX_BYTES,
  ARTIFACT_EXPORT_MAX_BYTES,
  ARTIFACT_HEIGHT_MAX_PX,
  ARTIFACT_HEIGHT_MIN_PX,
  artifactByteLength,
  clampArtifactHeight,
  parseArtifactMessage,
} from './answerArtifactMessages'

// Two distinct window stand-ins: the expected iframe content window and a
// foreign one. The comparison is identity, so any two distinct objects do.
const contentWindow = { tag: 'frame' }
const foreignWindow = { tag: 'other' }

const msg = (data: unknown) => parseArtifactMessage(contentWindow, contentWindow, data)

// --- accepted messages (one per protocol type) -------------------------------

describe('parseArtifactMessage: the closed set, accepted', () => {
  it('accepts a well-formed height message', () => {
    expect(msg({ v: 1, type: 'height', px: 480 })).toEqual({
      v: 1,
      type: 'height',
      px: 480,
    })
  })

  it('accepts a well-formed text export message', () => {
    expect(msg({ v: 1, type: 'export', format: 'text', payload: 'summary' })).toEqual({
      v: 1,
      type: 'export',
      format: 'text',
      payload: 'summary',
    })
  })

  it('accepts a well-formed json export message at the exact byte cap', () => {
    // A payload of exactly 64 KiB UTF-8 bytes is the largest legal export.
    const payload = 'a'.repeat(ARTIFACT_EXPORT_MAX_BYTES)
    expect(artifactByteLength(payload)).toBe(ARTIFACT_EXPORT_MAX_BYTES)
    expect(msg({ v: 1, type: 'export', format: 'json', payload })).toEqual({
      v: 1,
      type: 'export',
      format: 'json',
      payload,
    })
  })

  it('accepts a well-formed error message at the exact byte cap', () => {
    const message = 'e'.repeat(ARTIFACT_ERROR_MAX_BYTES)
    expect(artifactByteLength(message)).toBe(ARTIFACT_ERROR_MAX_BYTES)
    expect(msg({ v: 1, type: 'error', message })).toEqual({
      v: 1,
      type: 'error',
      message,
    })
  })

  it('accepts http and https link messages and keeps the url verbatim', () => {
    expect(msg({ v: 1, type: 'link', url: 'https://example.com/paper' })).toEqual({
      v: 1,
      type: 'link',
      url: 'https://example.com/paper',
    })
    expect(msg({ v: 1, type: 'link', url: 'http://example.com/x?y=1#z' })).toEqual({
      v: 1,
      type: 'link',
      url: 'http://example.com/x?y=1#z',
    })
  })

  it('tolerates unknown extra fields (the set is closed on type, not on keys)', () => {
    expect(msg({ v: 1, type: 'height', px: 100, extra: 'ignored' })).toEqual({
      v: 1,
      type: 'height',
      px: 100,
    })
  })
})

// --- the sender check ----------------------------------------------------------

describe('parseArtifactMessage: sender validation', () => {
  it('rejects a message whose source is a foreign window', () => {
    expect(parseArtifactMessage(foreignWindow, contentWindow, { v: 1, type: 'height', px: 480 })).toBeNull()
  })

  it('rejects a null/absent source (window.postMessage from a detached context)', () => {
    expect(parseArtifactMessage(null, contentWindow, { v: 1, type: 'height', px: 480 })).toBeNull()
    expect(parseArtifactMessage(undefined, contentWindow, { v: 1, type: 'height', px: 480 })).toBeNull()
  })

  it('rejects everything while the expected frame is not mounted (null contentWindow)', () => {
    expect(parseArtifactMessage(contentWindow, null, { v: 1, type: 'height', px: 480 })).toBeNull()
    expect(parseArtifactMessage(contentWindow, undefined, { v: 1, type: 'link', url: 'https://ok.example' })).toBeNull()
  })
})

// --- the closed, versioned type set ---------------------------------------------

describe('parseArtifactMessage: closed set and version', () => {
  it('rejects an unknown type', () => {
    expect(msg({ v: 1, type: 'navigate', to: 'https://evil.example' })).toBeNull()
    expect(msg({ v: 1, type: 'storage', key: 'x' })).toBeNull()
    // The type set is closed AND every variant's payload is required —
    // type: 'height' without px is just as invalid as an unknown type.
    expect(msg({ v: 1, type: 'height' })).toBeNull()
  })

  it('rejects a wrong or missing version', () => {
    expect(msg({ v: 2, type: 'height', px: 480 })).toBeNull()
    expect(msg({ v: 0, type: 'height', px: 480 })).toBeNull()
    expect(msg({ type: 'height', px: 480 })).toBeNull()
    expect(msg({ v: '1', type: 'height', px: 480 })).toBeNull() // string '1' is not 1
  })

  it('rejects non-object payloads', () => {
    expect(msg('height')).toBeNull()
    expect(msg(1)).toBeNull()
    expect(msg(null)).toBeNull()
    expect(msg([1, 'height', 480])).toBeNull()
  })
})

// --- per-type field validation ----------------------------------------------------

describe('parseArtifactMessage: height field', () => {
  it('rejects a non-numeric height', () => {
    expect(msg({ v: 1, type: 'height', px: '480' })).toBeNull()
    expect(msg({ v: 1, type: 'height', px: null })).toBeNull()
    expect(msg({ v: 1, type: 'height' })).toBeNull()
  })

  it('rejects NaN and Infinity (non-finite numbers are not heights)', () => {
    expect(msg({ v: 1, type: 'height', px: Number.NaN })).toBeNull()
    expect(msg({ v: 1, type: 'height', px: Number.POSITIVE_INFINITY })).toBeNull()
    expect(msg({ v: 1, type: 'height', px: Number.NEGATIVE_INFINITY })).toBeNull()
  })

  it('accepts out-of-window values (the clamp is the parent\'s application policy)', () => {
    // A well-formed huge height is a valid message; clampArtifactHeight
    // bounds it at apply time.
    expect(msg({ v: 1, type: 'height', px: 1e9 })).toEqual({ v: 1, type: 'height', px: 1e9 })
    expect(msg({ v: 1, type: 'height', px: -5 })).toEqual({ v: 1, type: 'height', px: -5 })
  })
})

describe('parseArtifactMessage: export fields', () => {
  it('rejects an unknown format token', () => {
    expect(msg({ v: 1, type: 'export', format: 'html', payload: '<b>x</b>' })).toBeNull()
    expect(msg({ v: 1, type: 'export', format: 'yaml', payload: 'a: 1' })).toBeNull()
  })

  it('rejects a non-string payload', () => {
    expect(msg({ v: 1, type: 'export', format: 'json', payload: { a: 1 } })).toBeNull()
    expect(msg({ v: 1, type: 'export', format: 'json', payload: 42 })).toBeNull()
  })

  it('rejects an oversize payload (one byte over the 64 KiB cap)', () => {
    const payload = 'a'.repeat(ARTIFACT_EXPORT_MAX_BYTES + 1)
    expect(msg({ v: 1, type: 'export', format: 'text', payload })).toBeNull()
  })

  it('counts UTF-8 bytes, not UTF-16 code units, for the payload cap', () => {
    // 21846 four-byte astral chars = 87384 UTF-8 bytes (> 64 KiB) but only
    // 21846 code units (< 64 KiB) — a code-unit cap would let it through.
    const payload = '𝕏'.repeat(21_846)
    expect(artifactByteLength(payload)).toBe(21_846 * 4)
    expect(artifactByteLength(payload)).toBeGreaterThan(ARTIFACT_EXPORT_MAX_BYTES)
    expect(msg({ v: 1, type: 'export', format: 'text', payload })).toBeNull()
  })
})

describe('parseArtifactMessage: link field', () => {
  it('rejects non-http(s) URL schemes', () => {
    expect(msg({ v: 1, type: 'link', url: 'javascript:alert(1)' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: 'data:text/html,<b>booby</b>' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: 'file:///etc/passwd' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: 'ftp://example.com/f' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: 'wails://wails.localhost/x' })).toBeNull()
  })

  it('rejects protocol-relative and scheme-less URLs', () => {
    expect(msg({ v: 1, type: 'link', url: '//evil.example/x' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: '/local/path' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: 'example.com' })).toBeNull()
    expect(msg({ v: 1, type: 'link', url: '' })).toBeNull()
  })

  it('rejects a non-string url', () => {
    expect(msg({ v: 1, type: 'link', url: { toString: () => 'https://x' } })).toBeNull()
  })
})

describe('parseArtifactMessage: error field', () => {
  it('rejects a non-string message', () => {
    expect(msg({ v: 1, type: 'error', message: 500 })).toBeNull()
  })

  it('rejects an oversize message (one byte over the 512 B cap)', () => {
    const message = 'x'.repeat(ARTIFACT_ERROR_MAX_BYTES + 1)
    expect(msg({ v: 1, type: 'error', message })).toBeNull()
  })

  it('counts UTF-8 bytes for the error cap (multibyte text cannot sneak through)', () => {
    // 300 'é' chars are 600 UTF-8 bytes over a 512-byte cap while the
    // UTF-16 `.length` reads only 300 — a code-unit cap would accept it.
    const message = 'é'.repeat(300)
    expect(artifactByteLength(message)).toBe(600)
    expect(msg({ v: 1, type: 'error', message })).toBeNull()
  })
})

// --- helpers --------------------------------------------------------------------

describe('artifactByteLength', () => {
  it('counts UTF-8 bytes, not UTF-16 code units', () => {
    expect(artifactByteLength('')).toBe(0)
    expect(artifactByteLength('abc')).toBe(3)
    expect(artifactByteLength('ü')).toBe(2)
    expect(artifactByteLength('𝕏')).toBe(4)
  })
})

describe('clampArtifactHeight', () => {
  it('clamps into the 64..2000 window', () => {
    expect(clampArtifactHeight(10)).toBe(ARTIFACT_HEIGHT_MIN_PX)
    expect(clampArtifactHeight(-100)).toBe(ARTIFACT_HEIGHT_MIN_PX)
    expect(clampArtifactHeight(99_999)).toBe(ARTIFACT_HEIGHT_MAX_PX)
    // NaN/Infinity collapse to the floor, never a NaNpx style value.
    expect(clampArtifactHeight(Number.NaN)).toBe(ARTIFACT_HEIGHT_MIN_PX)
    expect(clampArtifactHeight(Number.POSITIVE_INFINITY)).toBe(ARTIFACT_HEIGHT_MAX_PX)
  })

  it('rounds to whole pixels and keeps exact boundary values', () => {
    expect(clampArtifactHeight(64)).toBe(64)
    expect(clampArtifactHeight(2000)).toBe(2000)
    expect(clampArtifactHeight(320.6)).toBe(321)
    expect(clampArtifactHeight(320.4)).toBe(320)
  })
})
