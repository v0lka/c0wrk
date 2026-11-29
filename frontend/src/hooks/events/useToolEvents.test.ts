// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { act, createElement } from 'react'
import { createRoot, type Root } from 'react-dom/client'

import { useToolEvents } from '@/hooks/events/useToolEvents'
import { useChatStore } from '@/stores/chatStore'

// Capture the handlers the hook registers with onSessionEvent so tests can
// emit tool events without the Wails runtime (same harness as
// useChatEvents.test.ts).
const runtimeHandlers = vi.hoisted(() => new Map<string, Array<(data: unknown) => void>>())

vi.mock('@/api/runtime', () => ({
  onSessionEvent: (_sessionId: string, event: string, cb: (data: unknown) => void) => {
    const list = runtimeHandlers.get(event) ?? []
    list.push(cb)
    runtimeHandlers.set(event, list)
    return () => {
      runtimeHandlers.set(event, (runtimeHandlers.get(event) ?? []).filter(fn => fn !== cb))
    }
  },
  reportDroppedEvent: vi.fn(),
}))

// resolveConfirmForToolResult touches no RPC for a tool_call_id with no open
// card; nothing else in the tool_result path calls the runtime.

const SESSION = 'sess-tools'

function emit(event: string, data?: unknown): void {
  act(() => {
    for (const cb of runtimeHandlers.get(event) ?? []) cb(data)
  })
}

let container: HTMLDivElement
let root: Root

function Harness(): null {
  useToolEvents(SESSION)
  return null
}

beforeEach(() => {
  useChatStore.setState({ messages: { [SESSION]: {} } })
  runtimeHandlers.clear()
  container = document.createElement('div')
  document.body.appendChild(container)
  root = createRoot(container)
  act(() => {
    root.render(createElement(Harness))
  })
})

afterEach(() => {
  act(() => {
    root.unmount()
  })
  container.remove()
})

const storedMessage = (id: string) => useChatStore.getState().messages[SESSION]?.[id]

describe('useToolEvents — tool_result error_kind (ADR-137)', () => {
  it('persists error_kind into the merged tool_call metadata so a reload groups identically', () => {
    emit('tool_call', { tool_call_id: 'c1', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"x"}' })
    emit('tool_result', {
      tool_call_id: 'c1', step: 1, call_idx: 0, result_len: 3, result: 'input for "read_file" is invalid: missing path',
      error: true, error_kind: 'invalid_call',
    })

    const msg = storedMessage('tool-c1')
    expect(msg).toBeDefined()
    expect(msg!.metadata).toMatchObject({ error: true, error_kind: 'invalid_call', completed: true })
  })

  it('keeps an execution-class result distinguishable (error_kind execution, not invalid_call)', () => {
    emit('tool_call', { tool_call_id: 'c2', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"/missing"}' })
    emit('tool_result', {
      tool_call_id: 'c2', step: 1, call_idx: 0, result_len: 3, result: 'open /missing: no such file or directory',
      error: true, error_kind: 'execution',
    })

    expect(storedMessage('tool-c2')!.metadata).toMatchObject({ error: true, error_kind: 'execution' })
  })

  it('stores a result that arrived before its call as a standalone message carrying error_kind', () => {
    emit('tool_result', {
      tool_call_id: 'c3', step: 2, call_idx: 0, result_len: 3, result: 'tool "x" is not available in No Project mode',
      error: true, error_kind: 'invalid_call',
    })

    expect(storedMessage('tool-result-tool-c3')!.metadata).toMatchObject({ error: true, error_kind: 'invalid_call' })
  })

  it('omits error_kind on a success result', () => {
    emit('tool_call', { tool_call_id: 'c4', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"x"}' })
    emit('tool_result', { tool_call_id: 'c4', step: 1, call_idx: 0, result_len: 2, result: 'ok', error: false })

    const meta = storedMessage('tool-c4')!.metadata as Record<string, unknown>
    expect(meta.error).toBe(false)
    expect('error_kind' in meta).toBe(false)
  })

  // The hook is the single sanitization site (the guard is pure): an unknown
  // value never reaches the store, and the result itself is kept.
  it('drops an unknown error_kind value and keeps the error result', () => {
    emit('tool_call', { tool_call_id: 'c5', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"x"}' })
    emit('tool_result', {
      tool_call_id: 'c5', step: 1, call_idx: 0, result_len: 2, result: 'boom', error: true, error_kind: 'bogus',
    })

    const msg = storedMessage('tool-c5')
    expect(msg).toBeDefined()
    const meta = msg!.metadata as Record<string, unknown>
    expect(meta.error).toBe(true)
    expect(meta.result).toBe('boom')
    expect('error_kind' in meta).toBe(false)
  })

  it('ignores an error_kind riding on a non-error result (the wire contract says it never does)', () => {
    emit('tool_call', { tool_call_id: 'c6', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"x"}' })
    emit('tool_result', { tool_call_id: 'c6', step: 1, call_idx: 0, result_len: 2, result: 'ok', error: false, error_kind: 'invalid_call' })

    const meta = storedMessage('tool-c6')!.metadata as Record<string, unknown>
    expect(meta.error).toBe(false)
    expect('error_kind' in meta).toBe(false)
  })
})

describe('useToolEvents — tool_result images (thumbnails)', () => {
  const THUMB = 'data:image/jpeg;base64,AAEC'
  const images = [{ media_type: 'image/png', width: 64, height: 32, thumbnail: THUMB }]

  it('persists the sanitized images array into the merged tool_call metadata so a reload renders the chips', () => {
    emit('tool_call', { tool_call_id: 'i1', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"shot.png"}' })
    emit('tool_result', {
      tool_call_id: 'i1', step: 1, call_idx: 0, result_len: 7, result: 'caption',
      images,
    })

    expect(storedMessage('tool-i1')!.metadata).toMatchObject({
      completed: true, result: 'caption', images,
    })
  })

  it('omits images on a text-only result (old payloads keep their shape)', () => {
    emit('tool_call', { tool_call_id: 'i2', step: 1, call_idx: 0, tool: 'read_file', args: '{"path":"main.go"}' })
    emit('tool_result', { tool_call_id: 'i2', step: 1, call_idx: 0, result_len: 12, result: 'package main' })

    const meta = storedMessage('tool-i2')!.metadata as Record<string, unknown>
    expect('images' in meta).toBe(false)
  })

  it('drops a malformed images array and keeps the result (the single sanitization site)', () => {
    emit('tool_call', { tool_call_id: 'i3', step: 1, call_idx: 0, tool: 'screenshot', args: '{}' })
    emit('tool_result', {
      tool_call_id: 'i3', step: 1, call_idx: 0, result_len: 4, result: 'shot',
      images: [{ media_type: 'image/png' }, 'bogus', null] as unknown[],
    })

    const meta = storedMessage('tool-i3')!.metadata as Record<string, unknown>
    expect(meta.result).toBe('shot')
    expect('images' in meta).toBe(false)
  })
})
