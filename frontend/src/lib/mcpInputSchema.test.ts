// Unit tests for the pure mcp_input schema-subset parser (ADR-148).
import { describe, it, expect } from 'vitest'
import {
  parseMCPFormFields,
  capUntrustedText,
  mcpAnswerContentOverCap,
  MAX_FORM_FIELDS,
  MAX_MESSAGE_DISPLAY_CHARS,
  MAX_ANSWER_CONTENT_BYTES,
} from './mcpInputSchema'

describe('parseMCPFormFields', () => {
  it('parses a plain object schema of string/number/boolean/enum properties', () => {
    const fields = parseMCPFormFields(JSON.stringify({
      type: 'object',
      properties: {
        city: { type: 'string', title: 'City', description: 'Which city?' },
        days: { type: 'integer' },
        strict: { type: 'boolean' },
        unit: { type: 'string', enum: ['celsius', 'fahrenheit'] },
      },
      required: ['city', 'days'],
    }))
    expect(fields).not.toBeNull()
    expect(fields!.map(f => f.name)).toEqual(['city', 'days', 'strict', 'unit'])
    expect(fields![0]).toMatchObject({ name: 'city', title: 'City', type: 'string', required: true, description: 'Which city?' })
    expect(fields![1]).toMatchObject({ name: 'days', type: 'number', required: true })
    expect(fields![2]).toMatchObject({ name: 'strict', type: 'boolean', required: false })
    expect(fields![3]).toMatchObject({ name: 'unit', type: 'string', required: false, enumValues: ['celsius', 'fahrenheit'] })
  })

  it('falls back to null when the schema text is not valid JSON', () => {
    expect(parseMCPFormFields('not json {')).toBeNull()
  })

  it('falls back when the schema is not a type:"object" object', () => {
    expect(parseMCPFormFields('{"type":"string"}')).toBeNull()
    expect(parseMCPFormFields('[1,2]')).toBeNull()
    expect(parseMCPFormFields('{}')).toBeNull()
  })

  it('falls back when properties is missing, empty, or not an object', () => {
    expect(parseMCPFormFields('{"type":"object"}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":[]}')).toBeNull()
  })

  it('falls back on unsupported property shapes (array, nested object, union, missing type)', () => {
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":"object","properties":{}}}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":["string","null"]}}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"title":"no type"}}}')).toBeNull()
  })

  it('falls back when an enum is malformed or non-string', () => {
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":"string","enum":[]}}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":"string","enum":"yes"}}}')).toBeNull()
    expect(parseMCPFormFields('{"type":"object","properties":{"a":{"type":"string","enum":["ok",7]}}}')).toBeNull()
  })

  it('ignores a malformed required list instead of guessing requiredness', () => {
    const fields = parseMCPFormFields('{"type":"object","properties":{"a":{"type":"string"}},"required":"a"}')
    expect(fields).not.toBeNull()
    expect(fields![0]!.required).toBe(false)
  })

  it('falls back when the property count exceeds the form budget', () => {
    const properties: Record<string, { type: string }> = {}
    for (let i = 0; i < MAX_FORM_FIELDS + 1; i++) properties[`f${i}`] = { type: 'string' }
    expect(parseMCPFormFields(JSON.stringify({ type: 'object', properties }))).toBeNull()
    // Exactly at the budget is fine.
    delete properties[`f${MAX_FORM_FIELDS}`]
    expect(parseMCPFormFields(JSON.stringify({ type: 'object', properties }))).not.toBeNull()
  })

  it('uses the property key as the label when no title is present', () => {
    const fields = parseMCPFormFields('{"type":"object","properties":{"query":{"type":"string"}}}')
    expect(fields![0]!.title).toBe('query')
  })

  it('treats number and integer as the number form type', () => {
    const fields = parseMCPFormFields('{"type":"object","properties":{"a":{"type":"number"},"b":{"type":"integer"}}}')
    expect(fields!.map(f => f.type)).toEqual(['number', 'number'])
  })
})

describe('capUntrustedText', () => {
  it('returns short text unchanged', () => {
    expect(capUntrustedText('hello')).toBe('hello')
  })

  it('clips at the cap with an ellipsis marker and never renders the tail', () => {
    const long = 'x'.repeat(MAX_MESSAGE_DISPLAY_CHARS + 500)
    const capped = capUntrustedText(long)
    expect(capped.length).toBe(MAX_MESSAGE_DISPLAY_CHARS + 1)
    expect(capped.endsWith('…')).toBe(true)
    expect(capped).not.toContain('x'.repeat(MAX_MESSAGE_DISPLAY_CHARS + 2))
  })

  it('honors a custom cap', () => {
    expect(capUntrustedText('abcdef', 3)).toBe('abc…')
  })
})

describe('mcpAnswerContentOverCap', () => {
  it('passes content under the wire cap', () => {
    expect(mcpAnswerContentOverCap('{"city":"Berlin"}')).toBe(false)
    expect(mcpAnswerContentOverCap(`{"pad":"${'x'.repeat(MAX_ANSWER_CONTENT_BYTES - 12)}"}`)).toBe(false)
  })

  it('rejects ASCII content past the cap', () => {
    expect(mcpAnswerContentOverCap(`{"pad":"${'x'.repeat(MAX_ANSWER_CONTENT_BYTES)}"}`)).toBe(true)
  })

  it('counts BYTES, not UTF-16 code units, matching the backend check', () => {
    // 40 000 two-byte characters: 40 000 UTF-16 units but 80 000 wire bytes.
    expect('é'.repeat(40_000).length).toBe(40_000)
    expect(mcpAnswerContentOverCap('é'.repeat(40_000))).toBe(true)
  })
})
