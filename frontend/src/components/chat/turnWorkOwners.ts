/**
 * Mapping from an anchor key (a bookmark's `event_key`, a plan-step id, or a
 * nested child's key) to the `revealId` of the collapsible block that
 * currently owns the DOM anchor for it.
 *
 * Why this exists: the sticky-turn renderer (ChatMessageRenderer) nests a
 * turn's work items INSIDE the turn's TurnWorkBlock, and plan/subagent cards
 * nest their own children (silent-mode autonomy audit rows, delegated tool
 * cards) INSIDE the card body — Radix unmounts ALL collapsed CollapsibleContent.
 * A bookmark/search anchor on any of those items has NO DOM anchor while its
 * enclosing block (or chain of blocks) is collapsed, and ChatScrollManager's
 * `querySelectorAll('[data-bookmark-id]')` scan misses it. The scan falls back
 * to this registry: it looks the key up here, expands the owning block via
 * {@link collapsibleRegistry}, and retries the scan once the expansion has
 * mounted the content (the reveal LOOP re-reads the registry each hop, so a
 * fold → card → child chain peels one layer per hop — each mounting card
 * overwrites the mapping with its own revealId).
 *
 * Registrants:
 * - TurnWorkBlock: its TOP-LEVEL work items AND all descendant keys of
 *   plan/subagent cards inside the fold (mapped to the fold's revealId).
 * - PlanStepBlock / SubAgentBlock: their DIRECT children (mapped to the
 *   card's own revealId — the id its CollapsibleBlock registers under, and
 *   the same key the search latch opens).
 *
 * Semantics mirror {@link collapsibleRegistry} with one addition — a RESTORE
 * chain on overwrite: when an inner block mounts it overwrites the outer
 * block's mapping, and on its guarded unregister the OUTER mapping comes back
 * (the outer fold is typically still mounted and is the only live owner once
 * the card's Radix content unmounts again). `get` returning `undefined` means
 * no live block owns the key and no reveal can help.
 */

const owners = new Map<string, string>()
const overwritten = new Map<string, string[]>()

export const turnWorkOwners = {
  /**
   * Register (or overwrite) the owning block's revealId for `anchorKey`.
   * Overwriting an existing live mapping pushes it onto a restore chain;
   * the matching unregister brings it back.
   */
  register(anchorKey: string, revealId: string): void {
    const current = owners.get(anchorKey)
    if (current === revealId) return
    if (current !== undefined) {
      const chain = overwritten.get(anchorKey)
      if (chain) chain.push(current)
      else overwritten.set(anchorKey, [current])
    }
    owners.set(anchorKey, revealId)
  },

  /**
   * Remove the registration for `anchorKey`, but only if `revealId` is still
   * the registered owner — makes register/unregister symmetric under key
   * re-use. A mapping this call overwrote earlier is restored instead of
   * deleted, so the outer block keeps owning the key after the inner card
   * unmounts.
   *
   * A GUARDED call (caller is not the live owner) additionally purges the
   * caller's id from the restore chain: a block that was overwritten at
   * registration time (a live turn's card mounts expanded BEFORE the
   * enclosing fold's effect runs — child effects fire first) parks its id in
   * the chain, and its unmount is the only moment that id can be recognized
   * as dead. Without the purge, the fold's own later unregister would
   * RESTORE the dead id into `owners` — a slow leak the reveal loop would
   * happily "open".
   */
  unregister(anchorKey: string, revealId: string): void {
    if (owners.get(anchorKey) !== revealId) {
      // Guarded no-op for `owners`, but still scrub the caller from the
      // restore chain (see docstring): drop every occurrence, delete the
      // chain when it runs empty.
      const chain = overwritten.get(anchorKey)
      if (chain !== undefined) {
        const next = chain.filter((id) => id !== revealId)
        if (next.length !== chain.length) {
          if (next.length === 0) overwritten.delete(anchorKey)
          else overwritten.set(anchorKey, next)
        }
      }
      return
    }
    const chain = overwritten.get(anchorKey)
    if (chain !== undefined && chain.length > 0) {
      const previous = chain.pop()!
      if (chain.length === 0) overwritten.delete(anchorKey)
      owners.set(anchorKey, previous)
      return
    }
    owners.delete(anchorKey)
  },

  /** The revealId of the block owning `anchorKey`, or `undefined`. */
  get(anchorKey: string): string | undefined {
    return owners.get(anchorKey)
  },
}
