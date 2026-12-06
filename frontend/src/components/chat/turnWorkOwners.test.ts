// @vitest-environment jsdom
// turnWorkOwners — the collapse-owner registry the scroll manager's reveal
// loop consults. Beyond the plain map semantics this pins the RESTORE chain:
// a nested block (a mounting plan/subagent card) overwrites the outer block's
// mapping, and its guarded unregister must bring the OUTER mapping back —
// the fold is typically still mounted and remains the only live owner once
// the card's Radix content unmounts again (search-nav regression: audit-row
// children of plan-step cards were unreachable — first-5-matches bug).
import { describe, it, expect } from 'vitest'
import { turnWorkOwners } from './turnWorkOwners'

describe('turnWorkOwners', () => {
  it('registers, resolves and unregisters a plain owner', () => {
    turnWorkOwners.register('k1', 'owner-a')
    expect(turnWorkOwners.get('k1')).toBe('owner-a')
    turnWorkOwners.unregister('k1', 'owner-a')
    expect(turnWorkOwners.get('k1')).toBeUndefined()
  })

  it('a guarded unregister cannot evict a newer owner', () => {
    turnWorkOwners.register('k2', 'owner-a')
    turnWorkOwners.register('k2', 'owner-b')
    // stale cleanup from owner-a's effect ordering — no-op, owner-b survives
    turnWorkOwners.unregister('k2', 'owner-a')
    expect(turnWorkOwners.get('k2')).toBe('owner-b')
    // owner-b's paired unregister RESTORES owner-a (still a live owner whose
    // own registration was overwritten, never successfully removed)
    turnWorkOwners.unregister('k2', 'owner-b')
    expect(turnWorkOwners.get('k2')).toBe('owner-a')
    turnWorkOwners.unregister('k2', 'owner-a')
    expect(turnWorkOwners.get('k2')).toBeUndefined()
  })

  it('an overwrite is RESTORED when the inner owner unregisters (fold → card chain)', () => {
    // The fold registers the child key; a mounting card overwrites it; the
    // card unmounting (its collapsible closed again) must restore the fold.
    turnWorkOwners.register('audit-1', 'turn-work:fold')
    turnWorkOwners.register('audit-1', 'plan-step:card')
    expect(turnWorkOwners.get('audit-1')).toBe('plan-step:card')
    turnWorkOwners.unregister('audit-1', 'plan-step:card')
    expect(turnWorkOwners.get('audit-1')).toBe('turn-work:fold')
    turnWorkOwners.unregister('audit-1', 'turn-work:fold')
    expect(turnWorkOwners.get('audit-1')).toBeUndefined()
  })

  it('restores through a two-deep overwrite chain (fold → card → nested card)', () => {
    turnWorkOwners.register('deep-1', 'fold')
    turnWorkOwners.register('deep-1', 'card-a')
    turnWorkOwners.register('deep-1', 'card-b')
    turnWorkOwners.unregister('deep-1', 'card-b')
    expect(turnWorkOwners.get('deep-1')).toBe('card-a')
    turnWorkOwners.unregister('deep-1', 'card-a')
    expect(turnWorkOwners.get('deep-1')).toBe('fold')
    turnWorkOwners.unregister('deep-1', 'fold')
    expect(turnWorkOwners.get('deep-1')).toBeUndefined()
  })

  it('re-registering the same id is idempotent and does not grow the chain', () => {
    turnWorkOwners.register('idem', 'fold')
    turnWorkOwners.register('idem', 'fold')
    turnWorkOwners.register('idem', 'fold')
    turnWorkOwners.unregister('idem', 'fold')
    expect(turnWorkOwners.get('idem')).toBeUndefined()
  })

  it('a stale unregister after a chain does not resurrect a deleted mapping', () => {
    turnWorkOwners.register('gone', 'fold')
    turnWorkOwners.register('gone', 'card')
    turnWorkOwners.unregister('gone', 'card') // restores fold
    turnWorkOwners.unregister('gone', 'fold') // deletes
    turnWorkOwners.unregister('gone', 'card') // stale — current is undefined
    expect(turnWorkOwners.get('gone')).toBeUndefined()
  })
})
