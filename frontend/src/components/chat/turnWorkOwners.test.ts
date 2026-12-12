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

  it('a guarded unregister purges the stale caller; the paired re-register re-queues the fold', () => {
    // Live-turn mount order (children's passive effects fire first): the card
    // registers k→owner-a, the fold overwrites k→owner-b — owner-a parks in
    // the chain. A deps-change cleanup of the card fires its unregister while
    // owner-b owns the key; the purge scrubs owner-a from the chain (a dead
    // caller must never be restored later), and the PAIRED re-register of the
    // still-mounted card re-queues the fold. Every production unregister is
    // either paired (deps change → immediate re-register) or final (unmount),
    // so the purge never loses a live owner.
    turnWorkOwners.register('k2', 'owner-a')
    turnWorkOwners.register('k2', 'owner-b')
    expect(turnWorkOwners.get('k2')).toBe('owner-b')
    // owner-a's effect cleanup: guarded — and it scrubs owner-a from the chain
    turnWorkOwners.unregister('k2', 'owner-a')
    expect(turnWorkOwners.get('k2')).toBe('owner-b')
    // owner-a re-registers (paired with the cleanup) — the fold queues again
    turnWorkOwners.register('k2', 'owner-a')
    expect(turnWorkOwners.get('k2')).toBe('owner-a')
    // owner-a's unmount: restores the still-mounted fold
    turnWorkOwners.unregister('k2', 'owner-a')
    expect(turnWorkOwners.get('k2')).toBe('owner-b')
    turnWorkOwners.unregister('k2', 'owner-b')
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

  it('a guarded unregister purges the stale caller from the restore chain (no dead restore)', () => {
    // Real live-turn mount order: the card registers FIRST, then the
    // enclosing fold overwrites — the card's id lands in the chain, not in
    // `owners`. When the card unmounts, its guarded unregister must scrub
    // the chain; otherwise the fold's own later unregister would RESTORE the
    // dead card id into `owners` (a leak: nothing unregisters it after that).
    turnWorkOwners.register('lk', 'plan-step:card')
    turnWorkOwners.register('lk', 'turn-work:fold')
    expect(turnWorkOwners.get('lk')).toBe('turn-work:fold')
    turnWorkOwners.unregister('lk', 'plan-step:card') // guarded — fold owns it
    expect(turnWorkOwners.get('lk')).toBe('turn-work:fold')
    turnWorkOwners.unregister('lk', 'turn-work:fold')
    // The fold's cleanup deletes outright — the dead card id must NOT come back.
    expect(turnWorkOwners.get('lk')).toBeUndefined()
  })

  it('a guarded unregister leaves unrelated chain entries intact', () => {
    turnWorkOwners.register('mk', 'fold')
    turnWorkOwners.register('mk', 'card-a')
    turnWorkOwners.register('mk', 'card-b')
    // card-a unmounts late (guarded — card-b owns the key): card-a leaves the
    // chain, fold stays queued for card-b's own unregister.
    turnWorkOwners.unregister('mk', 'card-a')
    turnWorkOwners.unregister('mk', 'card-b')
    expect(turnWorkOwners.get('mk')).toBe('fold')
    turnWorkOwners.unregister('mk', 'fold')
    expect(turnWorkOwners.get('mk')).toBeUndefined()
  })
})
