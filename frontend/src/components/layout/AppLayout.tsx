import { useEffect, useRef } from 'react'
import { useUIStore, selectEffectiveTabsEnabled, SIDEBAR_MIN, SIDEBAR_MAX } from '@/stores/uiStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { useResize } from '@/hooks/useResize'
import { useTabController } from '@/hooks/useTabController'
import { useTabHotkeys } from '@/hooks/useTabHotkeys'
import { useSearchHotkey } from '@/hooks/useSearchHotkey'
import { useKeyboardHelpHotkey } from '@/hooks/useKeyboardHelpHotkey'
import { ResizeHandle } from '@/components/ResizeHandle'
import { Sidebar } from './Sidebar'
import { TabBar } from './TabBar'
import { ChatArea } from '@/components/chat/ChatArea'
import { BonsaiProfileBanner } from '@/components/chat/BonsaiProfileBanner'
import { StatusBar } from '@/components/layout/StatusBar'
import { FileViewerPanel } from '@/components/fileViewer/FileViewerPanel'
import { createFloatingViewerOutsideHandler } from './floatingViewerOutside'
import { getApp, hasWailsRuntime, isWailsReady, subscribe } from '@/api/runtime'
import { logger } from '@/lib/logger'

// --- Constants ---

const VIEWER_MIN = 250
const VIEWER_MAX = 900
const COLLAPSED_WIDTH = 40
// Debounce for window-resize → persist: avoids a disk write per resize frame;
// the final size is captured shortly after dragging stops.
const WINDOW_PERSIST_DEBOUNCE_MS = 400

/**
 * The outside-pointer/focus collapse rules for the floating viewer (including
 * the Radix portal heuristics and the focus-restore guard) live in
 * ./floatingViewerOutside.ts — extracted so they are unit-testable without
 * rendering the app shell.
 */
export function AppLayout() {
  const sidebarCollapsed = useUIStore((s) => s.sidebarCollapsed)
  const toggleSidebar = useUIStore((s) => s.toggleSidebarCollapsed)
  const sidebarWidth = useUIStore((s) => s.sidebarWidth)
  const setSidebarWidth = useUIStore((s) => s.setSidebarWidth)
  const tabsEnabled = useUIStore(selectEffectiveTabsEnabled)

  const viewerWidth = useFileViewerStore((s) => s.width)
  const viewerCollapsed = useFileViewerStore((s) => s.collapsed)
  const viewerPinned = useFileViewerStore((s) => s.pinned)
  const setViewerWidth = useFileViewerStore((s) => s.setWidth)
  const setViewerCollapsed = useFileViewerStore((s) => s.setCollapsed)

  // Ref to the floating (unpinned) viewer container so a global
  // pointer/focus listener can detect focus moving outside it and collapse it.
  const floatingViewerRef = useRef<HTMLDivElement>(null)

  // THE single tab-engine mount (activation path + write-back subscriptions).
  // It lives here — not inside TabBar — so exactly one engine exists per app:
  // the layer runs unconditionally (with the flag off the single tab is the
  // live workspace mirror; enabling the flag merely reveals the bar above it).
  const tabController = useTabController()

  // System-standard tab-cycling shortcuts (Cmd+Shift+]/[ on macOS,
  // Ctrl+Tab / Ctrl+PageDown-PgUp on Windows/Linux). Mounted unconditionally
  // next to the single controller mount — the hook reads the flag and the
  // tab layer at event time, so a disabled or single-tab layer leaves the
  // keypress untouched. Every activation rides the same engine chain.
  useTabHotkeys(tabController)

  // Ctrl/Cmd+F enters the chat-search mode (Escape leaves it — the
  // SearchPanel input handler's find-bar convention).
  useSearchHotkey()

  // F1 toggles the keyboard-shortcuts help modal (the status-bar keyboard
  // button opens it too — one keyboardHelpStore flag behind both).
  useKeyboardHelpHotkey()

  const sidebarResize = useResize({
    initialWidth: sidebarCollapsed ? COLLAPSED_WIDTH : sidebarWidth,
    min: SIDEBAR_MIN,
    max: SIDEBAR_MAX,
    onChange: setSidebarWidth,
  })

  const viewerResize = useResize({
    initialWidth: viewerWidth,
    min: VIEWER_MIN,
    max: VIEWER_MAX,
    direction: -1,
    onChange: setViewerWidth,
  })

  // Persist the OS window geometry (size + maximize) across restarts. The
  // resize listener is debounced so we don't hit disk on every drag frame; the
  // Go backend (PersistWindowBounds) reads the live window size from the Wails
  // runtime and writes window_state.json atomically. A final save also runs on
  // app shutdown from the Go side. If the Wails bridge isn't ready yet on
  // mount, we defer attaching until backend:ready fires rather than silently
  // dropping the listener.
  useEffect(() => {
    let timer: ReturnType<typeof setTimeout> | undefined
    let detachResize: (() => void) | undefined
    let unsubReady: (() => void) | undefined

    const persist = () => {
      if (timer) clearTimeout(timer)
      timer = setTimeout(() => {
        getApp()
          .PersistWindowBounds()
          .catch((err: unknown) => logger.warn('PersistWindowBounds RPC failed', err))
      }, WINDOW_PERSIST_DEBOUNCE_MS)
    }

    const attach = () => {
      // Capture the initial geometry once.
      persist()
      window.addEventListener('resize', persist)
      detachResize = () => window.removeEventListener('resize', persist)
    }

    if (isWailsReady()) {
      attach()
    } else if (hasWailsRuntime()) {
      // Wails bridge present but not fully ready — attach on backend:ready.
      unsubReady = subscribe('backend:ready', () => {
        unsubReady?.()
        attach()
      })
    }
    // else: pure browser dev session — no Wails bridge, nothing to persist.

    return () => {
      unsubReady?.()
      detachResize?.()
      if (timer) clearTimeout(timer)
    }
  }, [])

  // In unpinned (floating) mode, collapse the viewer when focus (pointer or
  // keyboard) lands anywhere outside it. Disabled while pinned or already
  // collapsed. This keeps the floating panel from permanently covering the
  // chat on narrow displays — it recedes as soon as the user works elsewhere.
  // The decision rules (Radix popper portal heuristics, the guard that only
  // an actual focus *exit* from the viewer collapses it — Radix menus restore
  // focus to their trigger a tick after an item's onSelect opened the viewer —
  // and the suspension while a modal Dialog layer is mounted) live in
  // ./floatingViewerOutside.ts. The handler is recreated on
  // every re-expansion, which resets its "viewer held focus" state.
  const floating = !viewerPinned && !viewerCollapsed
  useEffect(() => {
    if (!floating) return
    const handleOutside = createFloatingViewerOutsideHandler(
      () => floatingViewerRef.current,
      () => setViewerCollapsed(true),
    )
    document.addEventListener('pointerdown', handleOutside)
    document.addEventListener('focusin', handleOutside)
    return () => {
      document.removeEventListener('pointerdown', handleOutside)
      document.removeEventListener('focusin', handleOutside)
    }
  }, [floating, setViewerCollapsed])

  return (
    // The shell sizes itself with percentages, NOT viewport units
    // (`h-screen`/`w-screen` = 100vh/100vw). The app-wide UI scale is applied
    // as CSS `zoom` on <html>, and `zoom` multiplies <length> used values while
    // leaving auto/<percentage> values untouched — so a viewport-unit shell is
    // magnified past the window and forces horizontal + vertical scrollbars at
    // any scale ≠ 100%. The 100% chain lives on html/body/#root in index.css.
    //
    // Root is a COLUMN: the workspace tab bar (only when uiStore.tabsEnabled
    // is on) sits shrink-0 above the main row, which takes the rest via
    // flex-1 min-h-0. With the flag off the bar is absent from the DOM
    // entirely and the layout is byte-identical to the pre-tab shell.
    <div className="flex h-full w-full flex-col overflow-hidden bg-background text-foreground">
      {/* Workspace tab bar */}
      {tabsEnabled && <TabBar controller={tabController} />}

      {/* The main row — sidebar | chat | viewer — fills whatever the column
          leaves below the (optional) tab bar. min-h-0 lets the row shrink
          instead of overflowing when the bar is shown. */}
      <div className="flex min-h-0 flex-1">
        {/* Sidebar */}
        <Sidebar
          width={sidebarCollapsed ? COLLAPSED_WIDTH : sidebarWidth}
          collapsed={sidebarCollapsed}
          onToggleCollapse={toggleSidebar}
        />

        {/* Resize handle between sidebar and main */}
        {!sidebarCollapsed && (
          <ResizeHandle
            onMouseDown={sidebarResize.handleMouseDown}
            onKeyDown={sidebarResize.handleKeyDown}
          />
        )}

        {/* Main content area — relative so the floating viewer can overlay it */}
        <div className="relative flex min-w-0 flex-1 flex-col">
          <BonsaiProfileBanner />
          <ChatArea />
          <StatusBar />

          {/* Floating (unpinned, expanded) viewer: absolute overlay anchored to
              the right edge of the main column. Covers ~3/5 of the central chat
              area by default (the persisted, user-resizable width), stays
              resizable via its left-edge handle, and auto-collapses on outside
              focus. Note: a collapsed floating viewer does NOT render here — it
              is drawn by the docked block below as a slim in-flow bar (so it
              never overlaps the chat), and expanding from that bar returns here. */}
          {!viewerPinned && !viewerCollapsed && (
            <div
              ref={floatingViewerRef}
              className="absolute right-0 top-0 bottom-0 z-20 flex flex-col border-l border-border bg-background shadow-xl"
              style={{ width: viewerWidth }}
            >
              <ResizeHandle
                // Left-edge handle of a right-aligned panel: drag left grows it.
                onMouseDown={viewerResize.handleMouseDown}
                onKeyDown={viewerResize.handleKeyDown}
                className="absolute left-0 top-0 bottom-0 w-1 h-auto"
              />
              <FileViewerPanel />
            </div>
          )}
        </div>

        {/* Docked (in-flow) viewer: rendered whenever pinned OR collapsed.
            When a floating (unpinned) viewer collapses — whether via the tab-bar
            collapse button, the focus-outside auto-collapse, or the empty-tabs
            auto-collapse — it "artificially" docks so a slim 40px expand
            affordance stays visible (in-flow, so it never overlaps the chat)
            instead of vanishing entirely. Expanding restores the floating overlay
            because the user's `pinned` preference (false) is preserved: collapse
            only changes *rendering*, never intent. */}
        {(viewerPinned || viewerCollapsed) && (
          <>
            {/* Resize handle between main and file viewer */}
            {!viewerCollapsed && (
              <ResizeHandle
                onMouseDown={viewerResize.handleMouseDown}
                onKeyDown={viewerResize.handleKeyDown}
              />
            )}

            {/* File viewer */}
            <div
              className="flex shrink-0 flex-col border-l border-border bg-background"
              style={{ width: viewerCollapsed ? COLLAPSED_WIDTH : viewerWidth }}
            >
              <FileViewerPanel />
            </div>
          </>
        )}
      </div>
    </div>
  )
}
