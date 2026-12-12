// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import {
  isInsideViewer,
  isInsideDialogLayer,
  createFloatingViewerOutsideHandler,
} from './floatingViewerOutside'

// --- Fixtures -----------------------------------------------------------------

/** A floating-viewer-like container appended to <body>, with outside/inside nodes. */
function setupDOM() {
  document.body.innerHTML = ''
  const viewer = document.createElement('div')
  const inside = document.createElement('button')
  viewer.appendChild(inside)
  document.body.appendChild(viewer)

  // An element outside the viewer — e.g. the Research panel's
  // "View artifacts" DropdownMenuTrigger living in the workspace panel.
  const outsideTrigger = document.createElement('button')
  document.body.appendChild(outsideTrigger)

  return { viewer, inside, outsideTrigger }
}

/** Synthetic document-level event with a pinned target (not dispatched). */
function makeEvent(type: 'pointerdown' | 'focusin', target: Node, point?: { x: number; y: number }): Event {
  const event = new Event(type)
  Object.defineProperty(event, 'target', { value: target })
  if (point !== undefined) {
    Object.defineProperty(event, 'clientX', { value: point.x })
    Object.defineProperty(event, 'clientY', { value: point.y })
  }
  return event
}

/** Mount a fake popper portal (dropdown/select menu) whose trigger lives inside `anchor`. */
function mountAnchoredPopup(anchor: HTMLElement, contentId: string) {
  const trigger = document.createElement('button')
  trigger.setAttribute('aria-controls', contentId)
  anchor.appendChild(trigger)

  const wrapper = document.createElement('div')
  wrapper.setAttribute('data-radix-popper-content-wrapper', '')
  const content = document.createElement('div')
  content.id = contentId
  content.setAttribute('data-state', 'open')
  wrapper.appendChild(content)
  document.body.appendChild(wrapper)

  return { trigger, wrapper, content }
}

/** Mount a fake open Radix popper whose trigger lives inside the viewer. */
function mountViewerAnchoredPopup(viewer: HTMLElement) {
  return mountAnchoredPopup(viewer, 'radix-menu-1')
}

/**
 * Mount a fake Radix Dialog portal as `document.body` children, mirroring
 * the real DOM (the `asChild` portal renders overlay + content with no
 * wrapper div; all dialogs in the app go through `ui/dialog.tsx`, which is
 * what sets `data-slot="dialog-overlay"`). `open` controls `data-state`:
 * Radix keeps the nodes mounted with `data-state="closed"` during the exit
 * animation before unmounting them. The input stands in for the
 * auto-focused content Radix moves focus to on open.
 */
function mountDialogPortal(open = true) {
  const overlay = document.createElement('div')
  overlay.setAttribute('data-slot', 'dialog-overlay')
  overlay.setAttribute('data-state', open ? 'open' : 'closed')
  document.body.appendChild(overlay)

  const content = document.createElement('div')
  content.setAttribute('role', 'dialog')
  content.setAttribute('data-state', open ? 'open' : 'closed')
  const input = document.createElement('input')
  content.appendChild(input)
  document.body.appendChild(content)

  return { overlay, content, input }
}

// --- isInsideViewer (existing heuristics, unchanged behavior) -----------------

describe('isInsideViewer', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('treats nodes in the viewer subtree as inside', () => {
    const { viewer, inside } = setupDOM()
    expect(isInsideViewer(inside, viewer)).toBe(true)
  })

  it('treats outside nodes as outside', () => {
    const { viewer, outsideTrigger } = setupDOM()
    expect(isInsideViewer(outsideTrigger, viewer)).toBe(false)
  })

  it('treats a pointerdown whose point lands over the viewer rect as inside', () => {
    const { viewer, outsideTrigger } = setupDOM()
    vi.spyOn(viewer, 'getBoundingClientRect').mockReturnValue({
      left: 100, right: 300, top: 50, bottom: 400,
    } as DOMRect)

    const over = makeEvent('pointerdown', outsideTrigger, { x: 200, y: 100 })
    expect(isInsideViewer(outsideTrigger, viewer, over)).toBe(true)

    const notOver = makeEvent('pointerdown', outsideTrigger, { x: 50, y: 100 })
    expect(isInsideViewer(outsideTrigger, viewer, notOver)).toBe(false)
  })

  it('follows Radix portals back to a trigger inside the viewer', () => {
    const { viewer } = setupDOM()
    const { content } = mountViewerAnchoredPopup(viewer)
    const itemInsidePortal = document.createElement('div')
    content.appendChild(itemInsidePortal)

    expect(isInsideViewer(itemInsidePortal, viewer)).toBe(true)
  })

  it('treats root focusin as inside while a viewer-anchored popup is open', () => {
    const { viewer } = setupDOM()
    mountViewerAnchoredPopup(viewer)

    expect(isInsideViewer(document.body, viewer, makeEvent('focusin', document.body))).toBe(true)
  })
})

// --- isInsideDialogLayer -------------------------------------------------------

describe('isInsideDialogLayer', () => {
  afterEach(() => {
    document.body.innerHTML = ''
  })

  it('recognizes nodes inside an open dialog content', () => {
    mountDialogPortal(true)
    expect(isInsideDialogLayer(document.querySelector('[role="dialog"] input')!)).toBe(true)
  })

  it('recognizes the dialog overlay (backdrop dismissal clicks)', () => {
    const { overlay } = mountDialogPortal(true)
    expect(isInsideDialogLayer(overlay)).toBe(true)
  })

  it('recognizes the layer while it unmounts (data-state="closed" exit animation)', () => {
    const { overlay, input } = mountDialogPortal(false)
    expect(isInsideDialogLayer(input)).toBe(true)
    expect(isInsideDialogLayer(overlay)).toBe(true)
    // Once fully unmounted, the layer is gone.
    input.remove()
    expect(isInsideDialogLayer(input)).toBe(false)
  })

  it('recognizes Radix Popover content (role="dialog") as a layer', () => {
    // Radix Popover content carries role="dialog" too — deliberately
    // matched (see the doc note on isInsideDialogLayer): a viewer-anchored
    // popover suspends while open, and its close-time focus restore to the
    // viewer-side trigger re-arms the guard.
    const { viewer } = setupDOM()
    const { content } = mountViewerAnchoredPopup(viewer)
    content.setAttribute('role', 'dialog')

    expect(isInsideDialogLayer(content)).toBe(true)
  })

  it('resolves a popper portal spawned from inside the dialog back to the layer', () => {
    const { content } = mountDialogPortal(true)
    const { content: nested } = mountAnchoredPopup(content, 'radix-nested-1')

    expect(isInsideDialogLayer(nested)).toBe(true)
  })

  it('ignores menu popper content anchored in the viewer and plain outside nodes', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const { content } = mountViewerAnchoredPopup(viewer)
    const itemInsidePopover = document.createElement('div')
    content.appendChild(itemInsidePopover)

    expect(isInsideDialogLayer(itemInsidePopover)).toBe(false)
    expect(isInsideDialogLayer(outsideTrigger)).toBe(false)
  })
})

// --- createFloatingViewerOutsideHandler (collapse decision) --------------------

describe('createFloatingViewerOutsideHandler', () => {
  beforeEach(() => {
    document.body.innerHTML = ''
  })

  it('collapses on a pointerdown outside the viewer', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', outsideTrigger))

    expect(collapse).toHaveBeenCalledTimes(1)
  })

  it('does not collapse on a pointerdown inside the viewer', () => {
    const { viewer, inside } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside))

    expect(collapse).not.toHaveBeenCalled()
  })

  // Regression: picking an artifact in the Research panel's "View artifacts"
  // dropdown (or any Radix menu that opens a file) expands the floating viewer
  // from the item's onSelect, then the menu's FocusScope unmount hook — a
  // deferred setTimeout(0) — re-focuses the dropdown trigger OUTSIDE the
  // viewer. That focusin must not collapse the freshly opened viewer: focus
  // never left the outside world, so it is not an exit from the viewer.
  // Before the guard the viewer appeared and instantly vanished.
  it('does NOT collapse on outside focusin when the viewer never held focus (Radix focus-restore)', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('focusin', outsideTrigger))

    expect(collapse).not.toHaveBeenCalled()
  })

  it('keeps the viewer open across several outside focusins until it held focus', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('focusin', outsideTrigger))
    handler(makeEvent('focusin', document.body))

    expect(collapse).not.toHaveBeenCalled()
  })

  it('collapses on outside focusin only after the viewer held focus (real focus exit)', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    // Focus enters the viewer, then moves back out → collapse.
    handler(makeEvent('focusin', inside))
    handler(makeEvent('focusin', outsideTrigger))

    expect(collapse).toHaveBeenCalledTimes(1)
  })

  it('arms the viewer-held-focus state from a pointerdown inside the viewer', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside))
    handler(makeEvent('focusin', outsideTrigger))

    expect(collapse).toHaveBeenCalledTimes(1)
  })

  it('resets the held-focus state when recreated (viewer re-expanded)', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()

    // First session: user interacts with the viewer, then focus exits.
    const firstCollapse = vi.fn()
    const first = createFloatingViewerOutsideHandler(() => viewer, firstCollapse)
    first(makeEvent('pointerdown', inside))
    first(makeEvent('focusin', outsideTrigger))
    expect(firstCollapse).toHaveBeenCalledTimes(1)

    // Viewer re-expands (e.g. another artifact opened): a fresh handler must
    // again ignore the Radix focus-restore, not inherit the old state.
    const secondCollapse = vi.fn()
    const second = createFloatingViewerOutsideHandler(() => viewer, secondCollapse)
    second(makeEvent('focusin', outsideTrigger))
    expect(secondCollapse).not.toHaveBeenCalled()
  })

  it('ignores events when the viewer is not mounted (null)', () => {
    const outside = document.createElement('button')
    document.body.appendChild(outside)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => null, collapse)

    handler(makeEvent('pointerdown', outside))
    handler(makeEvent('focusin', outside))

    expect(collapse).not.toHaveBeenCalled()
  })

  // Regression (the Git History page in the floating viewer): a context-menu
  // item inside the viewer opens a modal dialog (create-tag, hard-reset
  // confirmation, the branch picker). Radix portals the dialog to
  // document.body and auto-focuses its content, so the dialog's opening
  // focusin targets a body-level node — "outside" by every containment
  // check. Before the dialog suspension the handler collapsed the floating
  // panel on that focusin, unmounting the viewer-hosted dialogs with it
  // (they either never painted or vanished with the panel).
  it('does NOT collapse when a menu-spawned modal dialog opens over the viewer', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const { input, content } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    // The user clicks the menu item (inside the viewer) → dialog opens and
    // auto-focuses its portaled content.
    handler(makeEvent('pointerdown', inside))
    handler(makeEvent('focusin', input))
    expect(collapse).not.toHaveBeenCalled()

    // The dialog closes: unmounting the focused content drops focus onto
    // the document root.
    content.remove()
    handler(makeEvent('focusin', document.body))
    expect(collapse).not.toHaveBeenCalled()

    // The suspension is not a permanent no-collapse: a real focus move to
    // another surface still recedes the viewer (it held focus via the menu).
    handler(makeEvent('focusin', outsideTrigger))
    expect(collapse).toHaveBeenCalledTimes(1)
  })

  it('does not collapse on a backdrop-dismissal pointerdown on the dialog overlay', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const { overlay } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    // Clicking the dialog's overlay dismisses it — the intent is "close the
    // dialog", not "go work in the chat".
    handler(makeEvent('pointerdown', overlay))
    handler(makeEvent('focusin', document.body)) // content unmount drops focus to root
    expect(collapse).not.toHaveBeenCalled()

    // A later real outside interaction still collapses.
    handler(makeEvent('pointerdown', outsideTrigger))
    expect(collapse).toHaveBeenCalledTimes(1)
  })

  it('does not arm the viewer-held-focus state from dialog events', () => {
    const { viewer, outsideTrigger } = setupDOM()
    const { input } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    // Interacting with a dialog is not interacting with the viewer: focus
    // moving from the dialog to the chat must not count as a viewer focus
    // exit when the viewer never held focus itself.
    handler(makeEvent('focusin', input))
    handler(makeEvent('focusin', outsideTrigger))

    expect(collapse).not.toHaveBeenCalled()
  })

  it('ends the dialog suspension once the viewer regains interaction', () => {
    const { viewer, inside } = setupDOM()
    const { input } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside)) // viewer held focus
    handler(makeEvent('focusin', input)) // dialog layer seen
    handler(makeEvent('focusin', inside)) // back in the viewer → suspension over
    // Root focus after the suspension ended is again a real focus exit.
    handler(makeEvent('focusin', document.body))

    expect(collapse).toHaveBeenCalledTimes(1)
  })

  // Regression: the dialog's full-screen overlay covers the floating
  // panel's own region, so a backdrop-dismissal click whose point lands
  // over the viewer rect must still be a dialog event. The pointerdown
  // coordinate heuristic in isInsideViewer would classify it as viewer
  // interaction (arming the focus guard AND clearing the suspension), so
  // the dialog's closing focus drop onto the document root would then
  // collapse the panel — dismissing the dialog over its region took the
  // viewer down, while the same click over the chat did not.
  it('treats a backdrop click over the viewer region as a dialog event, not viewer interaction', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const { overlay, content } = mountDialogPortal(true)
    vi.spyOn(viewer, 'getBoundingClientRect').mockReturnValue({
      left: 0, right: 800, top: 0, bottom: 600,
    } as DOMRect)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside)) // menu click → dialog opens
    // Dismiss the dialog by clicking its backdrop over the viewer region.
    handler(makeEvent('pointerdown', overlay, { x: 700, y: 300 }))
    expect(collapse).not.toHaveBeenCalled()

    // The dialog unmounts: the focused content drops focus to the root.
    content.remove()
    overlay.remove()
    handler(makeEvent('focusin', document.body))
    expect(collapse).not.toHaveBeenCalled()

    handler(makeEvent('focusin', outsideTrigger)) // a real exit still collapses
    expect(collapse).toHaveBeenCalledTimes(1)
  })

  // Regression: a habitual double-click on the backdrop — the second
  // pointerdown lands on the still-mounted overlay AFTER Radix flipped
  // data-state to "closed" for the exit animation (the nodes unmount only
  // when the animation completes). The layer is recognized while
  // unmounting, so the second click stays a dialog event; without that it
  // was an outside pointerdown collapsing the viewer mid-fade-out.
  it('keeps the suspension for events on the closing (unmounting) layer', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const { overlay, content, input } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside)) // menu click → dialog opens
    handler(makeEvent('focusin', input))
    // First backdrop click dismisses the dialog: state flips to closed,
    // the layer stays mounted through the exit animation.
    overlay.setAttribute('data-state', 'closed')
    content.setAttribute('data-state', 'closed')
    handler(makeEvent('pointerdown', overlay, { x: 50, y: 300 })) // over the chat
    expect(collapse).not.toHaveBeenCalled()

    content.remove()
    overlay.remove()
    handler(makeEvent('focusin', document.body))
    expect(collapse).not.toHaveBeenCalled()

    handler(makeEvent('focusin', outsideTrigger)) // a real exit still collapses
    expect(collapse).toHaveBeenCalledTimes(1)
  })

  // The root-focus artefact allowance is single-use: the FIRST root
  // focusin after the layer unmounts is consumed as the dialog's closing
  // artefact; a later root focusin is a genuine focus exit again. Pins
  // that the suspension cannot silently become a permanent no-collapse.
  it('consumes the root-focus artefact once', () => {
    const { viewer, inside } = setupDOM()
    const { input, content } = mountDialogPortal(true)
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside))
    handler(makeEvent('focusin', input))
    content.remove()
    handler(makeEvent('focusin', document.body)) // consumed as the artefact
    handler(makeEvent('focusin', document.body)) // genuine root focus → exit

    expect(collapse).toHaveBeenCalledTimes(1)
  })

  // A dropdown/select opened from a control INSIDE the dialog portals to
  // document.body, outside the dialog content subtree — its events must
  // keep the suspension (the dialog is still open behind it), not collapse
  // the viewer hosting the dialog.
  it('does not collapse for a popper portal spawned from inside the dialog', () => {
    const { viewer, inside, outsideTrigger } = setupDOM()
    const { content } = mountDialogPortal(true)
    const { content: nested } = mountAnchoredPopup(content, 'radix-nested-1')
    const collapse = vi.fn()
    const handler = createFloatingViewerOutsideHandler(() => viewer, collapse)

    handler(makeEvent('pointerdown', inside)) // menu click → dialog opens
    handler(makeEvent('focusin', content.querySelector('button')!))
    handler(makeEvent('focusin', nested)) // focus moves into the dialog's dropdown
    expect(collapse).not.toHaveBeenCalled()

    handler(makeEvent('focusin', outsideTrigger)) // a real exit still collapses
    expect(collapse).toHaveBeenCalledTimes(1)
  })
})
