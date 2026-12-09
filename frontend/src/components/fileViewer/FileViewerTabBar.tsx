import { useCallback, useEffect, useLayoutEffect, useRef, useState } from "react";
import { X, ChevronDown, PanelRightClose, PanelRightOpen, Pin, PinOff, FlaskConical, History } from "lucide-react";
import { useFileViewerStore } from "@/stores/fileViewerStore";
import { RESEARCH_TAB_PATH } from "@/stores/researchStore";
import { GIT_GRAPH_TAB_PATH } from "@/stores/gitPanelStore";
import { FileIcon } from "@/components/layout/FileIcon";
import { useFileIcon } from "@/hooks/useFileIcon";
import { Button } from "@/components/ui/button";
import {
  DropdownMenu,
  DropdownMenuTrigger,
  DropdownMenuContent,
  DropdownMenuItem,
} from "@/components/ui/dropdown-menu";
import { cn } from "@/lib/utils";
import { fileNameFromPath } from "@/lib/fileViewerUtils";
import { revealSpanLeft } from "@/lib/tabStripScroll";
import { getUiZoomFactor } from "@/stores/uiScaleStore";
import { FileViewerTabContextMenu } from "./FileViewerTabContextMenu";

interface FileViewerTabBarProps {
  onToggleCollapse: () => void;
  collapsed?: boolean;
}

function TabFileIcon({ path }: { path: string }) {
  const iconData = useFileIcon(path);
  return <FileIcon isDir={false} icon={iconData?.icon} iconColor={iconData?.icon_color} />;
}

export function FileViewerTabBar({ onToggleCollapse, collapsed }: FileViewerTabBarProps) {
  const openTabs = useFileViewerStore((s) => s.openTabs);
  const activeFile = useFileViewerStore((s) => s.activeFile);
  const setActiveFile = useFileViewerStore((s) => s.setActiveFile);
  const closeFile = useFileViewerStore((s) => s.closeFile);
  const pinned = useFileViewerStore((s) => s.pinned);
  const setPinned = useFileViewerStore((s) => s.setPinned);

  const tabsRef = useRef<HTMLDivElement>(null);

  const [contextMenu, setContextMenu] = useState<{ path: string; x: number; y: number } | null>(null);

  const handleTabContextMenu = useCallback((e: React.MouseEvent, path: string) => {
    e.preventDefault();
    e.stopPropagation();
    setContextMenu({ path, x: e.clientX, y: e.clientY });
  }, []);

  const handleCloseContextMenu = useCallback(() => setContextMenu(null), []);

  const handleClose = useCallback(
    (e: React.MouseEvent, path: string) => {
      e.stopPropagation();
      closeFile(path);
    },
    [closeFile],
  );

  // React 19 registers its delegated `wheel` listener as passive, so an
  // `onWheel` prop can never preventDefault() — the browser ignores the call,
  // logs "Unable to preventDefault inside passive event listener invocation."
  // on every event, and vertically scrolls the page anyway. Bind an explicit
  // NON-passive native listener instead: it remaps the vertical wheel delta
  // onto the horizontal tab strip and actually suppresses the default
  // vertical scroll (same pattern as usePanZoom's canvas wheel listener).
  const hasTabs = openTabs.length > 0;
  useEffect(() => {
    const el = tabsRef.current;
    if (!el) return;
    const onWheel = (e: WheelEvent) => {
      // Only intercept vertical scroll — let native horizontal scroll pass through
      if (e.deltaY === 0) return;
      e.preventDefault();
      el.scrollBy({ left: e.deltaY, behavior: "instant" });
    };
    el.addEventListener("wheel", onWheel, { passive: false });
    return () => el.removeEventListener("wheel", onWheel);
  }, [hasTabs]);

  // Reveal one tab inside the horizontally scrolled strip, with the minimal
  // scroll delta that unclips it. The maths is done against the scroller
  // itself rather than `scrollIntoView`: the viewer sits inside the app shell,
  // so an into-view call can also drag ancestor scroll containers (the chat
  // area) around. A tab that is already fully visible is left alone — the
  // strip never re-centres or jumps. Compared by raw `data-file-path` (no
  // `CSS.escape` round-trip) since the value is an arbitrary filesystem path.
  const revealTab = useCallback((path: string) => {
    const scroller = tabsRef.current;
    if (!scroller) return;
    const el = Array.from(scroller.querySelectorAll<HTMLElement>("[data-file-path]")).find(
      (tab) => tab.dataset.filePath === path,
    );
    if (!el) return;
    const scrollerRect = scroller.getBoundingClientRect();
    const tabRect = el.getBoundingClientRect();
    // Layout-less environments (jsdom) report zero rects — writing scrollLeft
    // from them would only produce noise.
    if (tabRect.width === 0) return;
    // getBoundingClientRect() reports VISUAL px (layout × zoom — the UI Scale
    // applies CSS `zoom` on <html>) while scrollLeft/clientWidth are LAYOUT px,
    // so every measured rect is divided by the factor before it is combined
    // with the scroller's own scroll offset; identity at 100 %. See
    // specs/domains/frontend/ui-scale.md — the coordinate model.
    const zoom = getUiZoomFactor();
    const tabLeft = (tabRect.left - scrollerRect.left) / zoom + scroller.scrollLeft;
    scroller.scrollLeft = revealSpanLeft(
      {
        scrollLeft: scroller.scrollLeft,
        clientWidth: scroller.clientWidth,
        scrollWidth: scroller.scrollWidth,
      },
      { start: tabLeft, end: tabLeft + tabRect.width / zoom },
    );
  }, []);

  const handleTabClick = useCallback(
    (path: string) => {
      setActiveFile(path);
      // Re-clicking the tab that is ALREADY active changes no store value, so
      // the activation effect below would not fire — reveal explicitly.
      revealTab(path);
    },
    [setActiveFile, revealTab],
  );

  // Activation frequently moves the pointer with no pointer interaction on
  // the strip at all: a chat link, the file tree, the all-files dropdown, a
  // restored project's tabs. A freshly opened tab is also APPENDED past the
  // right edge. Either way the strip has to follow the active tab itself, so
  // the reveal is keyed on `activeFile`, not on a click. Layout timing, not a
  // post-paint `useEffect`, so a just-opened tab is never painted off-screen
  // for a frame. It also runs on mount, which is what re-reveals the active
  // tab after a collapsed-then-expanded viewer remounts this bar.
  useLayoutEffect(() => {
    if (activeFile === null) return;
    revealTab(activeFile);
  }, [activeFile, revealTab]);

  // Middle-click closes the tab — browser-native semantics, so the user
  // doesn't have to aim at the 12px close X. `onAuxClick` fires for non-
  // primary buttons only (left click keeps its `onClick` activation path),
  // and preventDefault() suppresses the UA's default middle-click behaviour
  // (autoscroll / text selection) without affecting anything else.
  const handleTabAuxClick = useCallback(
    (e: React.MouseEvent<HTMLButtonElement>, path: string) => {
      if (e.button !== 1) return;
      e.preventDefault();
      closeFile(path);
    },
    [closeFile],
  );

  if (openTabs.length === 0) return null;

  return (
    <div className="flex flex-col shrink-0 border-b border-border bg-secondary/50 h-10">
      {/* Tab strip + controls */}
      <div className="flex items-end flex-1 min-h-0">
        {/* Scrollable tab strip */}
        <div ref={tabsRef} className="flex-1 flex overflow-x-auto no-scrollbar min-w-0">
          {openTabs.map((path) => {
            const name = fileNameFromPath(path);
            const isActive = path === activeFile;
            return (
              <button
                key={path}
                data-file-path={path}
                title={name}
                className={cn(
                  "group flex items-center gap-1 px-2 py-1 h-full text-xs whitespace-nowrap select-none",
                  "border-r border-border transition-colors shrink-0",
                  isActive
                    ? "bg-background text-foreground"
                    : "text-muted-foreground hover:bg-muted/30 hover:text-foreground",
                )}
                onClick={() => handleTabClick(path)}
                onAuxClick={(e) => handleTabAuxClick(e, path)}
                onContextMenu={(e) => handleTabContextMenu(e, path)}
              >
                <span className="shrink-0">
                  {/* Synthetic pseudo-paths: render the icon directly.
                      TabFileIcon must not run for them — useFileIcon would
                      fire a getFileIcon RPC for a non-file path and persist
                      a junk fileIcons entry (the hook's c0wrk:-prefix guard
                      also bails, this call-site rule keeps the tinted
                      glyphs). */}
                  {path === RESEARCH_TAB_PATH ? (
                    <FlaskConical className="size-3.5 text-success" />
                  ) : path === GIT_GRAPH_TAB_PATH ? (
                    /* The same History glyph the Git panel's "Open history
                       viewer" button uses (GitPanel/index.tsx). */
                    <History className="size-3.5 text-info" />
                  ) : (
                    <TabFileIcon path={path} />
                  )}
                </span>
                <span className="truncate max-w-30">{name}</span>
                <span
                  role="button"
                  tabIndex={-1}
                  aria-label={`Close ${name}`}
                  className={cn(
                    "ml-0.5 p-0.5 rounded hover:bg-accent/20 transition-colors",
                    isActive ? "opacity-60 hover:opacity-100" : "opacity-0 group-hover:opacity-60",
                  )}
                  onClick={(e) => handleClose(e, path)}
                >
                  <X className="h-3 w-3" />
                </span>
              </button>
            );
          })}
        </div>

        {/* Right-side controls */}
        <div className="flex items-center self-center shrink-0 pr-2">
          {openTabs.length > 1 && (
            <DropdownMenu>
              <DropdownMenuTrigger asChild>
                <button
                  className="flex items-center justify-center w-6 h-full text-muted-foreground hover:text-foreground hover:bg-muted/30 transition-colors shrink-0"
                  aria-label="View all open files"
                  title="View all open files"
                >
                  <ChevronDown className="h-3.5 w-3.5" />
                </button>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className="w-64">
                {openTabs.map((path) => {
                  const name = fileNameFromPath(path);
                  return (
                    <DropdownMenuItem
                      key={path}
                      className="flex items-center gap-2 cursor-pointer"
                      onSelect={() => handleTabClick(path)}
                    >
                      <TabFileIcon path={path} />
                      <span className="truncate text-xs">{name}</span>
                      {path === activeFile && <span className="ml-auto text-xs text-muted-foreground">active</span>}
                    </DropdownMenuItem>
                  );
                })}
              </DropdownMenuContent>
            </DropdownMenu>
          )}

          <Button
            variant="ghost"
            size="icon-xs"
            className="shrink-0"
            onClick={() => setPinned(!pinned)}
            title={pinned ? "Unpin viewer (float over chat)" : "Pin viewer (dock in place)"}
          >
            {pinned ? <Pin className="size-4" /> : <PinOff className="size-4 text-primary" />}
          </Button>

          <Button
            variant="ghost"
            size="icon-xs"
            className="shrink-0"
            onClick={onToggleCollapse}
            title={collapsed ? "Expand file viewer" : "Collapse viewer"}
          >
            {collapsed ? <PanelRightOpen className="size-4" /> : <PanelRightClose className="size-4" />}
          </Button>
        </div>
      </div>
      <FileViewerTabContextMenu
        path={contextMenu?.path ?? ""}
        position={contextMenu ? { x: contextMenu.x, y: contextMenu.y } : null}
        onClose={handleCloseContextMenu}
      />
    </div>
  );
}
