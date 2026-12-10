// Pure JSON-Schema-subset parser for MCP elicitation (MRTR) forms.
//
// An mcp_input card (ADR-148) carries the server's JSON Schema of the
// expected answer as RAW JSON TEXT (engine-capped at 64KiB). The frontend
// renders a typed form from the subset it understands — an object whose
// properties are string/number/boolean, optionally with a closed enum — and
// falls back to a raw JSON textarea for everything else. This module is the
// pure decision between those two shapes: no React, no store, no transport,
// so it is unit-testable in isolation.
//
// UNTRUSTED INPUT: the schema is server-authored. Every read is defensive
// and any surprise (unparseable JSON, a non-object schema, an unsupported
// property shape, an oversized field count) degrades to the fallback rather
// than throwing — the fallback still lets the user answer (the SERVER
// validates authoritatively on the wire; the frontend parse is UX, never
// authority).

/** The property types the typed form can render. */
export type MCPFormFieldType = 'string' | 'number' | 'boolean'

/** One typed-form field derived from a schema property. */
export interface MCPFormField {
  /** The property key — also the key the answer object carries. */
  readonly name: string
  /** Human label: the property's `title` when present, else the key. */
  readonly title: string
  readonly type: MCPFormFieldType
  /** Closed value list (a string property with `enum`) — rendered as a select. */
  readonly enumValues?: readonly string[]
  /** True when the top-level `required` array names this property. */
  readonly required: boolean
  /** The property's `description`, when present. */
  readonly description?: string
}

/**
 * Upper bound on typed-form fields. A schema past this falls back to the raw
 * JSON textarea: a 64KiB schema could otherwise declare a form the card
 * could never render usefully (hundreds of inputs), and the fallback is the
 * honest degradation — the server validates the answer either way.
 */
export const MAX_FORM_FIELDS = 32

/** True when the raw schema text parses to a form the typed fields can cover. */
function isPlainObject(v: unknown): v is Record<string, unknown> {
  return typeof v === 'object' && v !== null && !Array.isArray(v)
}

/**
 * Parse the schema text into typed form fields; null = render the JSON
 * fallback instead. Supported subset (JSON Schema core):
 *   - top level: `{ type: "object", properties: { ... }, required?: [...] }`
 *   - each property: `{ type: "string" | "integer" | "number" | "boolean" }`,
 *     `enum?: string[]` on strings, optional `title` / `description`.
 * Anything else (arrays, nested objects, unions, missing types, malformed
 * `required`) is not guessed at — the whole schema falls back.
 */
export function parseMCPFormFields(schemaText: string): MCPFormField[] | null {
  let parsed: unknown
  try {
    parsed = JSON.parse(schemaText)
  } catch {
    return null
  }
  if (!isPlainObject(parsed)) return null
  if (parsed.type !== 'object') return null
  const properties = parsed.properties
  if (!isPlainObject(properties)) return null
  const entries = Object.entries(properties)
  if (entries.length === 0 || entries.length > MAX_FORM_FIELDS) return null

  // `required` is honored only as a well-formed string array; a malformed
  // value is ignored (an extra required marker degrades to optional, never
  // to a blocked answer).
  const requiredList = Array.isArray(parsed.required)
    ? parsed.required.filter((r): r is string => typeof r === 'string')
    : []
  const requiredSet = new Set(requiredList)

  const fields: MCPFormField[] = []
  for (const [name, rawProp] of entries) {
    if (!isPlainObject(rawProp)) return null
    const title = typeof rawProp.title === 'string' && rawProp.title.trim() !== ''
      ? rawProp.title
      : name
    const description = typeof rawProp.description === 'string' ? rawProp.description : undefined
    const required = requiredSet.has(name)

    // A closed enum narrows a string property to a select. Only a non-empty
    // array of strings counts; anything else falls the whole schema back
    // (never a half-rendered select with untrustworthy options).
    let enumValues: readonly string[] | undefined
    if (rawProp.enum !== undefined) {
      if (!Array.isArray(rawProp.enum) || rawProp.enum.length === 0
        || !rawProp.enum.every((v): v is string => typeof v === 'string')) return null
      enumValues = rawProp.enum
    }

    switch (rawProp.type) {
      case 'string':
        fields.push({ name, title, type: 'string', enumValues, required, description })
        break
      case 'number':
      case 'integer':
        if (enumValues !== undefined) return null
        fields.push({ name, title, type: 'number', required, description })
        break
      case 'boolean':
        if (enumValues !== undefined) return null
        fields.push({ name, title, type: 'boolean', required, description })
        break
      default:
        // Arrays, nested objects, unions, missing type — outside the subset.
        return null
    }
  }
  return fields
}

/** Display cap for the server's message text (the engine caps the wire at
 *  8KiB; the card additionally clips what it renders so one question cannot
 *  fill the whole pending bar — defense in depth on an untrusted payload). */
export const MAX_MESSAGE_DISPLAY_CHARS = 4000

/** Clip untrusted plain text for display, marking the cut with an ellipsis. */
export function capUntrustedText(text: string, max: number = MAX_MESSAGE_DISPLAY_CHARS): string {
  if (text.length <= max) return text
  return `${text.slice(0, max)}…`
}

/** Byte cap on the accept content the card may emit. Mirrors the backend
 *  wire cap (core/hitlwire MaxAnswerContentBytes, 64 KiB — itself the
 *  engine's elicitation-schema cap): the backend answer path rejects
 *  over-cap accepts so the pending card stays alive, and sendResponse
 *  optimistically resolves the card after emitting — refusing client-side
 *  keeps the click from being consumed by a response the wire would drop. */
export const MAX_ANSWER_CONTENT_BYTES = 64 * 1024

/** True when an accept content string exceeds the wire cap. Counts BYTES
 *  (TextEncoder), not UTF-16 code units, matching the backend check. */
export function mcpAnswerContentOverCap(content: string): boolean {
  return new TextEncoder().encode(content).length > MAX_ANSWER_CONTENT_BYTES
}
