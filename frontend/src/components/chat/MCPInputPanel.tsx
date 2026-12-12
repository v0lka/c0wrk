import { useCallback, useMemo, useState } from 'react'
import { Check, X, ShieldAlert, Server, Ban } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { emit } from '@/api/runtime'
import { useChatStore, selectSessionMessages } from '@/stores/chatStore'
import type { DisplayItem } from '@/types/messages'
import { getMCPInputResolution, mcpInputResolved, type MCPInputDecision } from '@/types/messages'
import { capUntrustedText, MAX_ANSWER_CONTENT_BYTES, mcpAnswerContentOverCap, parseMCPFormFields, type MCPFormField } from '@/lib/mcpInputSchema'
import { FieldMarkedText } from './SearchMarkText'

type MCPInputItem = Extract<DisplayItem, { kind: 'mcp_input' }>

/** Live value of one typed-form field (strings for text/number/enum, boolean
 *  for checkboxes; numbers are parsed at submit time). */
type FieldValue = string | boolean

/**
 * The mcp_input Pending Actions Bar card (ADR-151): an MCP server's form-mode
 * elicitation question, rendered from the event's / sweep's payload. One card
 * per request — a server asking several questions in one round-trip emits one
 * event per question (the fl1nt seam calls the host once per elicitation
 * request), so a multi-question round-trip naturally stacks several cards.
 *
 * UNTRUSTED CHANNEL: `message` and `schema` are server-authored. They render
 * as INERT PLAIN TEXT (never markdown — the sanitization pipeline owns what
 * renders), the schema only feeds the local form, and the card's chrome is
 * deliberately distinct from ask_user's info styling (destructive accent +
 * UNTRUSTED badge) so an operator can tell an external server's question from
 * the agent's own at a glance. The frontend's parse is UX only — the SERVER
 * validates the answer authoritatively, so a parse failure here is a hint,
 * never a gate.
 */
export function MCPInputPanel({ item }: { item: MCPInputItem }) {
  const { sessionId, metadata } = item.message
  const decision = getMCPInputResolution(metadata)
  const [fieldValues, setFieldValues] = useState<Record<string, FieldValue>>({})
  const [jsonText, setJsonText] = useState('')
  // Accept-path error (an unparseable JSON body, or an answer over the wire
  // cap) — rendered under whichever input shape is active.
  const [answerError, setAnswerError] = useState<string | null>(null)

  const updateMessage = useChatStore(s => s.updateMessage)
  const setActivityStatus = useChatStore(s => s.setActivityStatus)

  const requestId = typeof metadata?.request_id === 'string' ? metadata.request_id : undefined
  const server = typeof metadata?.server === 'string' ? metadata.server : ''
  const message = typeof metadata?.message === 'string' ? metadata.message : ''
  const schemaText = typeof metadata?.schema === 'string' ? metadata.schema : ''

  // The schema-subset decision is pure: typed fields when the schema is a
  // plain object of string/number/boolean/enum properties, else the raw JSON
  // textarea. Memoized on the schema text so typing an answer never re-parses.
  const formFields = useMemo<MCPFormField[] | null>(
    () => parseMCPFormFields(schemaText),
    [schemaText],
  )

  /** The typed form's accept-ready verdict: every required field filled and
   *  every number field either empty-optional or a finite number. */
  const formValid = useMemo(() => {
    if (!formFields) return false
    return formFields.every((field) => {
      const value = fieldValues[field.name]
      if (field.type === 'boolean') return true
      const text = typeof value === 'string' ? value : ''
      if (field.type === 'number') {
        if (text === '') return !field.required
        return Number.isFinite(Number(text))
      }
      return !field.required || text !== ''
    })
  }, [formFields, fieldValues])

  const jsonValid = jsonText.trim() !== ''

  /** Build the accept content for the typed form. Empty optional fields are
   *  omitted (the server's `required` list, not our guess, defines the shape);
   *  booleans always carry their checkbox state (a required boolean key is
   *  present either way). */
  const buildFormContent = useCallback((): string => {
    const answer: Record<string, unknown> = {}
    for (const field of formFields ?? []) {
      const value = fieldValues[field.name]
      if (field.type === 'boolean') {
        answer[field.name] = value === true
        continue
      }
      const text = typeof value === 'string' ? value : ''
      if (text === '') continue
      answer[field.name] = field.type === 'number' ? Number(text) : text
    }
    return JSON.stringify(answer)
  }, [formFields, fieldValues])

  /** Stale-click guard (the tool_confirm discipline): the card may have been
   *  settled milliseconds ago by a hitl_resolved broadcast while this render
   *  still carried active buttons. Re-read the CURRENT metadata — the prop
   *  closure can be stale — and let the effective decision stand. */
  const isSettled = useCallback((): boolean => {
    const current = selectSessionMessages(useChatStore.getState(), sessionId)
      .find(m => m.id === item.message.id)
    return !current || current.metadata?.resolved === true
  }, [sessionId, item.message.id])

  const sendResponse = useCallback((action: MCPInputDecision, content?: string) => {
    if (requestId === undefined || isSettled()) return
    // content rides only on accept (the wire validator rejects an accept
    // without content, non-JSON or over-cap content, and ignores it on the
    // other actions).
    emit('mcp_input_response', content !== undefined
      ? { request_id: requestId, action, content }
      : { request_id: requestId, action })
    updateMessage(sessionId, item.message.id, { metadata: mcpInputResolved(action, content) })
    setActivityStatus(sessionId, null)
  }, [requestId, isSettled, updateMessage, setActivityStatus, sessionId, item.message.id])

  const handleAccept = useCallback(() => {
    if (!formValid && !jsonValid) return
    // The wire cap (core/hitlwire MaxAnswerContentBytes, mirrored here) is
    // checked BEFORE emitting: the backend rejects an over-cap accept while
    // sendResponse optimistically resolves this card, so an unchecked emit
    // would paint "Answered" over a still-live prompt.
    const emitAccept = (content: string) => {
      if (mcpAnswerContentOverCap(content)) {
        setAnswerError(`The answer exceeds the ${MAX_ANSWER_CONTENT_BYTES / 1024} KiB limit.`)
        return
      }
      sendResponse('accept', content)
      setAnswerError(null)
    }
    if (formFields) {
      emitAccept(buildFormContent())
      return
    }
    // JSON fallback: parse BEFORE emitting — an unparseable body must not
    // consume the click (the card stays live for a fixed retry). The parse
    // is a UX hint only; the server validates the content authoritatively.
    const text = jsonText.trim()
    try {
      const parsed: unknown = JSON.parse(text)
      emitAccept(JSON.stringify(parsed))
    } catch {
      setAnswerError('The answer must be valid JSON.')
    }
  }, [formValid, jsonValid, formFields, jsonText, sendResponse, buildFormContent])

  const handleDecline = useCallback(() => sendResponse('decline'), [sendResponse])
  const handleCancel = useCallback(() => sendResponse('cancel'), [sendResponse])

  // --- Settled cards -------------------------------------------------------

  if (decision === 'accept') {
    const answer = typeof metadata?.answer === 'string' ? metadata.answer : ''
    return (
      <div className="rounded-md border border-success/30 bg-success/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Check className="h-3.5 w-3.5 shrink-0 text-success" />
          <span>MCP Server Input</span>
          {server && <span className="text-muted-foreground/60">· {server}</span>}
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground break-all">
          {answer
            ? (
                // The capped answer is a corpus field ('answer' — lib/chatSearch
                // counts the SAME capUntrustedText slice), so it renders through
                // FieldMarkedText; the "Answered:" prefix stays chrome.
                <>Answered: <FieldMarkedText itemKey={item.message.id} fieldId="answer" text={capUntrustedText(answer, 400)} /></>
              )
            : 'Answered'}
        </p>
      </div>
    )
  }
  if (decision === 'decline') {
    return (
      <div className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <X className="h-3.5 w-3.5 shrink-0 text-destructive" />
          <span>MCP Server Input</span>
          {server && <span className="text-muted-foreground/60">· {server}</span>}
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Declined{server ? `: ${server}` : ''}</p>
      </div>
    )
  }
  if (decision === 'cancel' || metadata?.resolved === true) {
    // cancel, or a neutral settlement (a stale card reconciled after a
    // reload / timeout drain — no recorded user action).
    return (
      <div className="rounded-md border border-border bg-background/50 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Ban className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span>MCP Server Input</span>
          {server && <span className="text-muted-foreground/60">· {server}</span>}
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">
          {decision === 'cancel' ? 'Cancelled' : 'Dismissed'}{server ? `: ${server}` : ''}
        </p>
      </div>
    )
  }

  // --- Active card ---------------------------------------------------------

  const cappedMessage = capUntrustedText(message)

  const setFieldValue = (field: MCPFormField, value: FieldValue) => {
    setFieldValues(prev => ({ ...prev, [field.name]: value }))
    setAnswerError(null)
  }

  return (
    <div className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2" data-testid="mcp-input-card">
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <ShieldAlert className="h-3.5 w-3.5 shrink-0 text-destructive" />
        <span>MCP Server Input</span>
        <span
          title="This prompt comes from an external MCP server, not from your agent. Its text is shown as-is and is not trusted."
          className="ml-auto shrink-0 rounded border border-destructive/40 bg-destructive/10 px-1 py-px text-xs font-semibold uppercase tracking-wide text-destructive"
        >
          Untrusted
        </span>
      </div>
      <p className="mt-1.5 text-xs text-foreground">
        <Server className="mr-1 inline h-3.5 w-3.5 text-muted-foreground/70 align-[-2px]" />
        MCP server <span className="font-medium">{server || 'unknown'}</span> requests input
      </p>
      {message && (
        <p className="mt-1.5 whitespace-pre-wrap break-words text-xs text-foreground/90" data-testid="mcp-input-message">
          {/* The capped question is a corpus field ('message' — lib/chatSearch
              counts the SAME capUntrustedText slice), rendered through
              FieldMarkedText; the truncation note stays chrome. */}
          <FieldMarkedText itemKey={item.message.id} fieldId="message" text={cappedMessage} />
          {cappedMessage !== message && <span className="text-muted-foreground/60"> (truncated)</span>}
        </p>
      )}

      {formFields ? (
        <div className="mt-2 space-y-2" data-testid="mcp-input-form">
          {formFields.map((field) => {
            const value = fieldValues[field.name]
            return (
              <div key={field.name} className="min-w-0">
                <label className="mb-1 block text-xs font-medium text-foreground" htmlFor={`mcp-input-${item.message.id}-${field.name}`}>
                  {field.title}
                  {field.required && <span className="ml-0.5 text-destructive" title="Required by the server's schema">*</span>}
                </label>
                {field.description && (
                  <p className="mb-1 text-xs text-muted-foreground/80 break-words">{field.description}</p>
                )}
                {field.type === 'boolean' ? (
                  <label className="flex cursor-pointer items-center gap-2 text-xs text-foreground">
                    <input
                      id={`mcp-input-${item.message.id}-${field.name}`}
                      type="checkbox"
                      checked={value === true}
                      onChange={e => setFieldValue(field, e.target.checked)}
                      className="h-4 w-4 shrink-0 accent-[--color-info]"
                    />
                    <span className="text-muted-foreground">{value === true ? 'Yes' : 'No'}</span>
                  </label>
                ) : field.enumValues ? (
                  <select
                    id={`mcp-input-${item.message.id}-${field.name}`}
                    value={typeof value === 'string' ? value : ''}
                    onChange={e => setFieldValue(field, e.target.value)}
                    className="c0-input h-9 w-full min-w-0 rounded-md border border-input bg-transparent px-3 py-1 text-sm shadow-xs outline-none"
                    title={field.title}
                  >
                    <option value="">{field.required ? '— select —' : '— optional —'}</option>
                    {field.enumValues.map((option) => (
                      <option key={option} value={option}>{option}</option>
                    ))}
                  </select>
                ) : (
                  <Input
                    id={`mcp-input-${item.message.id}-${field.name}`}
                    type={field.type === 'number' ? 'number' : 'text'}
                    value={typeof value === 'string' ? value : ''}
                    onChange={e => setFieldValue(field, e.target.value)}
                    placeholder={field.required ? `${field.title}...` : `${field.title} (optional)...`}
                    title={field.title}
                  />
                )}
              </div>
            )
          })}
          {answerError && <p className="mt-1 text-xs text-destructive" role="alert">{answerError}</p>}
        </div>
      ) : (
        <div className="mt-2 min-w-0" data-testid="mcp-input-json">
          <label className="mb-1 block text-xs text-muted-foreground/80" htmlFor={`mcp-input-${item.message.id}-json`}>
            Answer as JSON (the server validates the content):
          </label>
          <textarea
            id={`mcp-input-${item.message.id}-json`}
            value={jsonText}
            onChange={e => { setJsonText(e.target.value); setAnswerError(null) }}
            rows={4}
            spellCheck={false}
            placeholder='{"answer": "..."}'
            className="c0-input w-full min-w-0 rounded-md border border-input bg-transparent p-2 font-mono text-xs shadow-xs outline-none"
            title="JSON answer"
          />
          {answerError && <p className="mt-1 text-xs text-destructive" role="alert">{answerError}</p>}
          {schemaText && (
            <details className="mt-1.5">
              <summary className="cursor-pointer select-none text-xs text-muted-foreground">Requested schema</summary>
              <pre className="custom-scrollbar mt-1 max-h-40 w-full min-w-0 overflow-auto rounded border border-border bg-background/50 p-2 font-mono text-xs whitespace-pre-wrap break-all">{schemaText}</pre>
            </details>
          )}
        </div>
      )}

      <div className="pt-3 flex flex-wrap gap-2">
        <Button size="sm" onClick={handleAccept} disabled={requestId === undefined || (formFields ? !formValid : !jsonValid)} className="text-xs" title="Send your answer to the MCP server">Submit</Button>
        <Button size="sm" variant="outline" onClick={handleDecline} disabled={requestId === undefined} className="text-xs" title="Refuse to answer — the server may re-ask or give up">Decline</Button>
        <Button size="sm" variant="ghost" onClick={handleCancel} disabled={requestId === undefined} className="text-xs" title="Dismiss the question — the round-trip ends without an answer">Cancel</Button>
      </div>
    </div>
  )
}
