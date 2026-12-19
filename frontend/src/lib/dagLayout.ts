/** Minimal input shape — only needs id and dependsOn */
export interface DAGItem {
  id: string
  dependsOn: string[]
}

export interface DAGNode {
  id: string
  lane: number
}

export interface DAGConnector {
  fromLane: number
  toLane: number
  fromRow: number
  toRow: number
  type: 'vertical' | 'fork' | 'merge'
  /** px offset lowering the fork's horizontal run at fromRow; +3 per earlier overlapping run in the same row, capped at FAN_DY_MAX_PX */
  exitDy?: number
  /** px offset lowering the merge's horizontal run at toRow; +3 per earlier overlapping run in the same row, capped at FAN_DY_MAX_PX */
  entryDy?: number
  /** Lane continuation whose endpoints have no dependency path between them
   *  (unreachable from the upper occupant over the drawn edges) — a false
   *  continuation, drawn broken */
  broken?: boolean
  /** Absolute px y of the visible gap center of a broken continuation: the midpoint of the largest
   *  stretch of the lane no other segment's ink covers, so a merge tail or fork drop spanning the
   *  segment midpoint cannot visually heal the false continuation. Absent ≡ segment midpoint (legacy). */
  gapPx?: number
}

export interface DAGLayout {
  nodes: DAGNode[]
  connectors: DAGConnector[]
  maxLane: number
}

const FAN_STEP_PX = 3
/** Single source of the row pitch — DAGGraph.tsx derives BASE_ROW_HEIGHT from this export. */
export const ROW_HEIGHT_PX = 24
/** Cap on stacked fork/merge dy: the largest FAN_STEP_PX multiple whose run (band middle + dy)
 *  stays inside its 24px row band with the 7px corner dip (CORNER_RADIUS in dagEdgePath.ts)
 *  clear of the next row's node circles; fans beyond the cap share the capped y. */
const FAN_DY_MAX_PX = 9
/** Visible gap between the two stubs of a broken (false) lane continuation. Owned here — not in
 *  dagEdgePath.ts — because pass 4 places the gap and must clear other ink by half this width. */
export const BROKEN_GAP_PX = 6

/**
 * Dependencies the layout actually draws, per item: deduplicated, restricted
 * to back-references. The declare_plan contract guarantees unique resolvable
 * acyclic depends_on ids, but steps may reference ids declared LATER (waves
 * keep declaration order verbatim) and an edge pointing upward renders as
 * nothing — so a forward or undeclared reference is dropped and duplicates
 * collapse to one edge. Every pass (children map, lane assignment,
 * connectors) reads the same normalized set.
 */
export function drawnDeps(items: DAGItem[]): string[][] {
  const rowOf = new Map<string, number>()
  for (let i = 0; i < items.length; i++) {
    rowOf.set(items[i]!.id, i)
  }
  return items.map((item, row) => {
    const seen = new Set<string>()
    const deps: string[] = []
    for (const dep of item.dependsOn) {
      if (seen.has(dep)) continue
      seen.add(dep)
      const depRow = rowOf.get(dep)
      if (depRow !== undefined && depRow < row) deps.push(dep)
    }
    return deps
  })
}

/**
 * Display order of plan items: the scheduler-agreeing topological order —
 * level-synchronized Kahn layering mirroring the backend's planExecutionWaves
 * (core/tools/declare_plan.go). Each wave scans the not-yet-placed items in
 * declaration order and admits those whose declared, resolvable dependencies
 * are all placed in earlier waves; the concatenated waves are the display
 * order (≡ the tool result's wave echo ≡ execution order), so every declared
 * edge points down and the layout can draw it. Entries naming an undeclared
 * id (or the item itself) are ignored — they cannot block placement — and a
 * dependency cycle, impossible under the declare_plan contract, falls back to
 * emitting the leftovers in declaration order rather than spinning: the sort
 * is total over any input and always terminates. Pure: the input is not
 * mutated, item references are preserved, and the same input always yields
 * the same order.
 */
export function orderPlanItems<T extends { id: string; dependsOn: readonly string[] }>(
  items: readonly T[],
): T[] {
  const index = new Map<string, number>()
  for (let i = 0; i < items.length; i++) index.set(items[i]!.id, i)
  const placed = new Array<boolean>(items.length).fill(false)
  const order: T[] = []
  for (let done = 0; done < items.length; ) {
    const wave: number[] = []
    for (let i = 0; i < items.length; i++) {
      if (placed[i]) continue
      let ready = true
      for (const dep of items[i]!.dependsOn) {
        const j = index.get(dep)
        if (j === undefined || j === i || placed[j]) continue
        ready = false
        break
      }
      if (ready) wave.push(i)
    }
    if (wave.length === 0) {
      // Unreachable for contract-valid input (acyclic, resolvable ids): emit
      // the leftovers in declaration order instead of looping forever.
      for (let i = 0; i < items.length; i++) {
        if (!placed[i]) wave.push(i)
      }
    }
    for (const i of wave) {
      placed[i] = true
      order.push(items[i]!)
      done++
    }
  }
  return order
}

/**
 * Whether `target` is reachable from `start` over the drawn edges — the
 * children adjacency (dependency → dependents) built from the normalized
 * edge set. A walk over a DAG; the visited set guards the traversal. A direct
 * edge is the one-hop case; the multi-hop case is the common shape of a
 * transitively reduced plan (ADR-159), where the shortcut edge is deliberately
 * absent while the path remains.
 */
function reachableOverDrawnEdges(childrenMap: Map<string, string[]>, start: string, target: string): boolean {
  const visited = new Set<string>([start])
  const stack = [start]
  while (stack.length > 0) {
    const current = stack.pop()!
    for (const child of childrenMap.get(current) ?? []) {
      if (child === target) return true
      if (visited.has(child)) continue
      visited.add(child)
      stack.push(child)
    }
  }
  return false
}

/**
 * Compute lane assignments and SVG connector segments from plan items.
 *
 * The declare_plan contract guarantees unique, resolvable, acyclic ids — but
 * NOT declaration order — so dependencies are normalized first (drawnDeps):
 * duplicate entries collapse, and references to later-declared or undeclared
 * ids are dropped (such an edge cannot render upward and does not draw).
 * The panel feeds this function rows already in the scheduler-agreeing display
 * order (orderPlanItems), so contract-valid input never contains a forward
 * reference; the normalization remains the defensive path for direct calls.
 *
 * Lanes are owner-checked: a child parks on a parent's lane only while that
 * parent still owns it, and a freed lane is handed out only when its last
 * occupant sits above every fork drop that would land on it, so no vertical
 * segment crosses a node. Fork/merge horizontal runs sharing a row stack
 * +3px (exitDy/entryDy) per earlier overlapping run, capped at FAN_DY_MAX_PX.
 */
export function computeDAGLayout(items: DAGItem[]): DAGLayout {
  if (items.length === 0) return { nodes: [], connectors: [], maxLane: -1 }

  const rowOf = new Map<string, number>()
  for (let i = 0; i < items.length; i++) {
    rowOf.set(items[i]!.id, i)
  }

  // Normalized dependencies: one entry per drawn edge (see drawnDeps).
  const depsOf = drawnDeps(items)

  // Build children map
  const childrenMap = new Map<string, string[]>()
  for (let i = 0; i < items.length; i++) {
    for (const dep of depsOf[i]!) {
      let children = childrenMap.get(dep)
      if (!children) { children = []; childrenMap.set(dep, children) }
      children.push(items[i]!.id)
    }
  }

  const remainingChildren = new Map<string, number>()
  const childCount = new Map<string, number>()
  for (const item of items) {
    const count = childrenMap.get(item.id)?.length ?? 0
    remainingChildren.set(item.id, count)
    childCount.set(item.id, count)
  }

  // Lane assignment state
  const laneOf = new Map<string, number>()
  const laneOwner = new Map<number, string>()
  // Lowest row already visually claimed on the lane: the deepest parked node,
  // extended by merge drops (which dangle below their parent lane down to the
  // child row). A lane may only be reused by drops starting at or below it.
  const laneLastRow = new Map<number, number>()
  const freeLanes: number[] = []
  let nextLane = 0

  function laneEligible(lane: number, minForkRow: number): boolean {
    return (laneLastRow.get(lane) ?? -Infinity) <= minForkRow
  }

  function removeFreeLane(lane: number): void {
    const idx = freeLanes.indexOf(lane)
    if (idx !== -1) freeLanes.splice(idx, 1)
  }

  /**
   * Nearest-eligible allocation around `anchor`: freed lanes are scanned by
   * ascending distance, right side first (anchor+1, anchor-1, anchor+2, ...),
   * then a fresh lane. The anchor lane itself is never taken: a freed lane
   * always carries parked nodes below its former owner, which a vertical
   * continuation would pierce.
   */
  function allocateLane(anchor: number, minForkRow: number): number {
    for (let d = 1; ; d++) {
      const right = anchor + d
      const left = anchor - d
      if (right >= nextLane && left < 0) break
      if (right < nextLane && freeLanes.includes(right) && laneEligible(right, minForkRow)) {
        removeFreeLane(right)
        return right
      }
      if (left >= 0 && freeLanes.includes(left) && laneEligible(left, minForkRow)) {
        removeFreeLane(left)
        return left
      }
    }
    return nextLane++
  }

  function freeLane(lane: number): void {
    let i = 0
    while (i < freeLanes.length && freeLanes[i]! < lane) i++
    freeLanes.splice(i, 0, lane)
  }

  function decrementAndMaybeFree(parentId: string, excludeLane?: number): void {
    const rem = remainingChildren.get(parentId)! - 1
    remainingChildren.set(parentId, rem)
    if (rem === 0) {
      const pLane = laneOf.get(parentId)!
      if (pLane !== excludeLane && laneOwner.get(pLane) === parentId) {
        freeLane(pLane)
        laneOwner.delete(pLane)
      }
    }
  }

  /** Lowest row among the parents whose edges fork-drop onto the child's lane. */
  function forkParentMinRow(parents: string[], excludeId?: string): number {
    let min = Infinity
    for (const p of parents) {
      if (p === excludeId) continue
      if ((childCount.get(p) ?? 0) > 1) min = Math.min(min, rowOf.get(p)!)
    }
    return min
  }

  // Pass 1: Assign lanes
  const nodes: DAGNode[] = []
  for (let row = 0; row < items.length; row++) {
    const item = items[row]!
    const parents = depsOf[row]!
    let assignedLane: number
    if (parents.length === 0) {
      // No incoming edge exists, so nothing can pierce this node — take a
      // freed anchor lane 0 directly (allocateLane itself never returns the
      // anchor; see specs/domains/frontend/plan-dag-graph.md).
      if (freeLanes.includes(0)) {
        removeFreeLane(0)
        assignedLane = 0
      } else {
        assignedLane = allocateLane(0, Infinity)
      }
    } else if (parents.length === 1) {
      const parentId = parents[0]!
      const parentLane = laneOf.get(parentId)!
      if (laneOwner.get(parentLane) === parentId) {
        assignedLane = parentLane
      } else {
        assignedLane = allocateLane(parentLane, forkParentMinRow(parents))
      }
      decrementAndMaybeFree(parentId, assignedLane)
    } else {
      const parentLanes = parents.map(d => ({ id: d, lane: laneOf.get(d)! }))
      parentLanes.sort((a, b) => a.lane - b.lane)
      assignedLane = -1
      for (const pl of parentLanes) {
        if (laneOwner.get(pl.lane) !== pl.id) continue
        // A vertical from a co-parent parked higher on the same lane would pierce the chain between them
        if (parents.some(o => o !== pl.id && laneOf.get(o) === pl.lane)) continue
        if (!laneEligible(pl.lane, forkParentMinRow(parents, pl.id))) continue
        assignedLane = pl.lane
        break
      }
      if (assignedLane === -1) {
        assignedLane = allocateLane(parentLanes[0]!.lane, forkParentMinRow(parents))
      }
      for (const p of parents) decrementAndMaybeFree(p, assignedLane)
    }
    laneOf.set(item.id, assignedLane)
    laneOwner.set(assignedLane, item.id)
    laneLastRow.set(assignedLane, row)
    // A merge-type parent edge dangles below its own lane down to this row —
    // claim that extent so the lane is not reused underneath the drop.
    for (const p of parents) {
      const pLane = laneOf.get(p)!
      if (pLane !== assignedLane && (childCount.get(p) ?? 0) <= 1) {
        laneLastRow.set(pLane, Math.max(laneLastRow.get(pLane) ?? -Infinity, row))
      }
    }
    nodes.push({ id: item.id, lane: assignedLane })
  }

  // Pass 2: Compute connectors
  const connectors: DAGConnector[] = []
  // Horizontal runs already placed (final y, x extent in lanes) — a new run
  // takes the lowest +3px step whose y is free over its overlapping peers,
  // capped at FAN_DY_MAX_PX (beyond the cap runs share the capped y).
  const hPlaced: { yPx: number; lo: number; hi: number }[] = []

  for (let row = 0; row < items.length; row++) {
    const item = items[row]!
    const childLane = laneOf.get(item.id)!
    for (const parentId of depsOf[row]!) {
      const parentRow = rowOf.get(parentId)!
      const parentLane = laneOf.get(parentId)!
      let type: DAGConnector['type']
      if (parentLane === childLane) type = 'vertical'
      else if ((childCount.get(parentId) || 0) > 1) type = 'fork'
      else type = 'merge'
      if (type === 'vertical') {
        connectors.push({ fromLane: parentLane, toLane: childLane, fromRow: parentRow, toRow: row, type })
        continue
      }
      const lo = Math.min(parentLane, childLane)
      const hi = Math.max(parentLane, childLane)
      const hRow = type === 'fork' ? parentRow : row
      let dy = 0
      for (;; dy += FAN_STEP_PX) {
        const yPx = hRow * ROW_HEIGHT_PX + dy
        const free = !hPlaced.some(r => r.yPx === yPx && Math.min(r.hi, hi) > Math.max(r.lo, lo))
        if (free || dy >= FAN_DY_MAX_PX) break
      }
      // The loop exits on a free step or the cap itself; the clamp keeps runs
      // inside the row band even if FAN_STEP_PX stops dividing FAN_DY_MAX_PX.
      dy = Math.min(dy, FAN_DY_MAX_PX)
      hPlaced.push({ yPx: hRow * ROW_HEIGHT_PX + dy, lo, hi })
      const connector: DAGConnector = { fromLane: parentLane, toLane: childLane, fromRow: parentRow, toRow: row, type }
      if (type === 'fork') connector.exitDy = dy
      else connector.entryDy = dy
      connectors.push(connector)
    }
  }

  // Pass 3: Vertical continuation segments
  const laneEvents = new Map<number, number[]>()
  function addLaneEvent(lane: number, row: number): void {
    let rows = laneEvents.get(lane)
    if (!rows) { rows = []; laneEvents.set(lane, rows) }
    rows.push(row)
  }

  for (let row = 0; row < nodes.length; row++) {
    addLaneEvent(nodes[row]!.lane, row)
  }

  const existingVerticals = new Set<string>()
  for (const c of connectors) {
    if (c.type === 'vertical' && c.fromLane === c.toLane) {
      existingVerticals.add(`${c.fromLane}:${c.fromRow}:${c.toRow}`)
    }
  }

  for (const [lane, rows] of laneEvents) {
    const unique = [...new Set(rows)].sort((a, b) => a - b)
    for (let i = 0; i < unique.length - 1; i++) {
      const from = unique[i]!
      const to = unique[i + 1]!
      const key = `${lane}:${from}:${to}`
      if (!existingVerticals.has(key)) {
        // False continuation guard (BUG4, amended by issue #338): consecutive
        // occupants of a lane with no dependency PATH between them must not
        // render as an unbroken chain. Edge-backed means the lower occupant is
        // reachable from the upper one over the drawn edges — a direct edge or
        // a path through intermediate nodes sitting on other lanes (common in
        // transitively reduced plans, where the shortcut edge is absent).
        // Normalized edges always point down (depRow < row), so only downward
        // reachability from the upper occupant can connect the pair.
        const fromId = items[from]!.id
        const toId = items[to]!.id
        const edgeBacked = reachableOverDrawnEdges(childrenMap, fromId, toId)
        const connector: DAGConnector = { fromLane: lane, toLane: lane, fromRow: from, toRow: to, type: 'vertical' }
        if (!edgeBacked) connector.broken = true
        connectors.push(connector)
        existingVerticals.add(key)
      }
    }
  }

  // Pass 4: Break-gap placement. The segment midpoint of a broken continuation
  // can sit under another segment's ink on the same lane — a merge tail
  // dangling past it to a lower row, or a fork drop onto the lower occupant —
  // visually healing the false continuation into one solid line. Place the gap
  // at the midpoint of the largest stretch of the lane no other segment's ink
  // covers (all segments are final by now); a fully covered lane — unreachable
  // under the invariants above — falls back to the legacy midpoint.
  const rowY = (row: number): number => row * ROW_HEIGHT_PX + ROW_HEIGHT_PX / 2
  const halfGap = BROKEN_GAP_PX / 2
  // Corner radius: mirrors CORNER_RADIUS in dagEdgePath.ts (LANE_WIDTH / 2 = 7)
  // — a rounded corner leaves the lane line, so the vertical ink on the lane
  // itself stops one radius short of the horizontal run.
  const cornerRadiusPx = 7
  /** Ink intervals ON the lane line (buildEdgePath shapes, in px): a corner's
   *  arc departs from the lane, so only its endpoints touch it; a horizontal
   *  run crosses strictly intermediate lanes at its final y and would bridge
   *  a gap within half a gap width of that y. */
  const inkOnLane = (c: DAGConnector, lane: number): [number, number][] => {
    const spans: [number, number][] = []
    const lo = Math.min(c.fromLane, c.toLane)
    const hi = Math.max(c.fromLane, c.toLane)
    if (c.type === 'vertical') {
      if (c.fromLane !== lane) return spans
      spans.push([rowY(Math.min(c.fromRow, c.toRow)), rowY(Math.max(c.fromRow, c.toRow))])
    } else if (c.type === 'fork') {
      const hy = rowY(c.fromRow) + (c.exitDy ?? 0)
      if (c.toLane === lane) spans.push([hy + cornerRadiusPx, rowY(c.toRow)])
      if (c.fromLane === lane && (c.exitDy ?? 0) > 0) spans.push([rowY(c.fromRow), hy])
      if (lane > lo && lane < hi) spans.push([hy - halfGap, hy + halfGap])
    } else {
      const hy = rowY(c.toRow) + (c.entryDy ?? 0)
      if (c.fromLane === lane) spans.push([rowY(c.fromRow), hy - cornerRadiusPx])
      if (c.toLane === lane && (c.entryDy ?? 0) > 0) spans.push([rowY(c.toRow), hy])
      if (lane > lo && lane < hi) spans.push([hy - halfGap, hy + halfGap])
    }
    return spans
  }
  for (const c of connectors) {
    if (!c.broken) continue
    const y1 = rowY(Math.min(c.fromRow, c.toRow))
    const y2 = rowY(Math.max(c.fromRow, c.toRow))
    const covered = connectors
      .filter(o => o !== c)
      .flatMap(o => inkOnLane(o, c.fromLane))
      .sort((a, b) => a[0] - b[0])
    // Largest uncovered stretch of [y1, y2]; the fallback seed is the segment
    // midpoint, kept unless a strictly wider bare stretch exists. Coverage
    // from segments beyond the segment's rows (a run crossing the lane below
    // the lower occupant) must not inflate a candidate past y2 — clamp.
    let bestLo = (y1 + y2) / 2
    let bestHi = bestLo
    let bestWidth = 0
    let cursor = y1
    for (const [lo, hi] of covered) {
      if (hi <= cursor) continue
      const gapHi = Math.min(lo, y2)
      if (gapHi > cursor && gapHi - cursor > bestWidth) {
        bestWidth = gapHi - cursor
        bestLo = cursor
        bestHi = gapHi
      }
      if (lo > y2) break
      cursor = Math.max(cursor, hi)
    }
    if (y2 - cursor > bestWidth) {
      bestLo = cursor
      bestHi = y2
    }
    c.gapPx = (bestLo + bestHi) / 2
  }

  const maxLane = nodes.reduce((max, n) => Math.max(max, n.lane), 0)
  return { nodes, connectors, maxLane }
}
