// dataUrl — the shared base64 `data:` URL codecs the file-viewer document
// viewers consume (moved here from the per-component copies so the codec is
// pinned once for every viewer).

import { describe, it, expect } from 'vitest'
import { dataUrlToBytes, dataUrlToArrayBuffer, bytesToPdfDataUrl } from './dataUrl'

const PAYLOAD = 'PK\x03\x04'

function bytesToDataUrl(mime: string, bytes: number[]): string {
  return `data:${mime};base64,${btoa(String.fromCharCode(...bytes))}`
}

describe('dataUrlToBytes', () => {
  it('decodes the base64 payload of a data URL into bytes', () => {
    const url = bytesToDataUrl('application/zip', [0x50, 0x4b, 0x03, 0x04])
    expect(dataUrlToBytes(url)).toEqual(new Uint8Array([0x50, 0x4b, 0x03, 0x04]))
  })

  it('treats a prefix-less string as bare base64', () => {
    expect(dataUrlToBytes(btoa('PK\x03\x04'))).toEqual(new Uint8Array([0x50, 0x4b, 0x03, 0x04]))
  })

  it('rejects malformed base64 (surfaced by the callers\' error paths)', () => {
    expect(() => dataUrlToBytes('data:application/zip;base64,%%%')).toThrow()
  })
})

describe('dataUrlToArrayBuffer', () => {
  it('decodes the base64 payload of a data URL into bytes', () => {
    const url = `data:application/zip;base64,${btoa('PK\x01\x02')}`
    const bytes = dataUrlToArrayBuffer(url)
    expect(bytes).toBeInstanceOf(ArrayBuffer)
    expect(new TextDecoder().decode(bytes)).toBe('PK\x01\x02')
  })

  it('treats a prefix-less string as bare base64', () => {
    expect(new TextDecoder().decode(dataUrlToArrayBuffer(btoa('raw')))).toBe('raw')
  })

  it('rejects malformed base64 (surfaced by the load error path)', () => {
    expect(() => dataUrlToArrayBuffer('data:application/zip;base64,!!!')).toThrow()
  })
})

describe('bytesToPdfDataUrl', () => {
  it('encodes bytes as the PDF data URL PdfFileViewer consumes', () => {
    expect(bytesToPdfDataUrl(new Uint8Array([0x25, 0x50, 0x44, 0x46]))).toBe(
      `data:application/pdf;base64,${btoa('%PDF')}`,
    )
  })

  it('round-trips with dataUrlToBytes', () => {
    const bytes = new Uint8Array(70_000).map((_, i) => i % 251)
    const back = dataUrlToBytes(bytesToPdfDataUrl(bytes))
    expect(back).toEqual(bytes)
  })
})

describe('dataUrlToArrayBuffer / dataUrlToBytes agreement', () => {
  it('decode the same payload', () => {
    const url = `data:application/pdf;base64,${btoa(PAYLOAD)}`
    expect(new TextDecoder().decode(dataUrlToArrayBuffer(url))).toBe(PAYLOAD)
    expect(new TextDecoder().decode(dataUrlToBytes(url))).toBe(PAYLOAD)
  })
})
