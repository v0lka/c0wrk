// @vitest-environment jsdom
import { describe, it, expect } from 'vitest'
import { vectorSearchUsable } from './vectorStatusGate'
import type { VectorIndexStatus } from '@/types/models'

const status = (
  state: VectorIndexStatus['state'],
  errorKind?: VectorIndexStatus['error_kind'],
  focusGeneration?: number,
): VectorIndexStatus => ({
  state,
  error_kind: errorKind,
  focus_generation: focusGeneration,
  progress: 0,
  files_indexed: 0,
  total_files: 0,
})

describe('vectorSearchUsable', () => {
  it('is true for ready, for the unavailable+suspended pair, and for the generation-carrying idle', () => {
    expect(vectorSearchUsable(status('ready'))).toBe(true)
    expect(vectorSearchUsable(status('unavailable', 'suspended'))).toBe(true)
    // The third usable case — the backend's on-demand `idle` with a focus
    // generation — has its own test below; the loops here keep the
    // generation-less (pre-RPC default) statuses that stay gated.

    // Every non-ready state without the suspension stays gated — including
    // the store's pre-RPC `idle` default (no focus generation: nothing is
    // focused yet, there is no root a search could build).
    for (const state of ['idle', 'loading', 'indexing', 'reindexing', 'unavailable', 'disabled'] as const) {
      expect(vectorSearchUsable(status(state)), state).toBe(false)
    }

    // An unavailable whose kind is anything but suspended stays gated —
    // including an absent kind.
    for (const kind of [
      undefined,
      'repairable',
      'transient',
      'fatal',
      'unknown',
      'no_target',
      'shutting_down',
      'loading',
      'restarting',
    ] as const) {
      expect(vectorSearchUsable(status('unavailable', kind)), kind ?? 'missing kind').toBe(false)
    }

    // The suspended kind in a non-unavailable state is not the breaker
    // verdict (defensive: the pair is what the backend emits).
    expect(vectorSearchUsable(status('ready', 'suspended'))).toBe(true)
    expect(vectorSearchUsable(status('idle', 'suspended'))).toBe(false)
  })

  it('opens the search path for the backend on-demand idle (ADR-164 follow-up)', () => {
    // A focused, routable root that is not built yet: the search IS the
    // routed request that builds it, so the widgets must stay open. The
    // generation (any positive value) is the backend snapshot's marker.
    expect(vectorSearchUsable(status('idle', undefined, 1))).toBe(true)
    expect(vectorSearchUsable(status('idle', undefined, 7))).toBe(true)
    // The generation never opens a state that is otherwise gated.
    expect(vectorSearchUsable(status('loading', undefined, 7))).toBe(false)
    expect(vectorSearchUsable(status('disabled', undefined, 7))).toBe(false)
    expect(vectorSearchUsable(status('unavailable', 'fatal', 7))).toBe(false)
  })
})
