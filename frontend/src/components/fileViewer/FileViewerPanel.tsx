import { Folder, PanelRightClose, PanelRightOpen, Pin, PinOff } from 'lucide-react'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { answerIdFromPath } from '@/stores/answerPresentationsStore'
import { Button } from '@/components/ui/button'
import { FileViewerTabBar } from './FileViewerTabBar'
import { FileViewerContent } from './FileViewerContent'

export function FileViewerPanel() {
  const openTabs = useFileViewerStore((s) => s.openTabs)
  const collapsed = useFileViewerStore((s) => s.collapsed)
  const setCollapsed = useFileViewerStore((s) => s.setCollapsed)
  const pinned = useFileViewerStore((s) => s.pinned)
  const setPinned = useFileViewerStore((s) => s.setPinned)

  const activeFile = useFileViewerStore((s) => s.activeFile)
  const activeAnswerId = activeFile ? answerIdFromPath(activeFile) : ''

  // No open tabs: top bar with collapse button (same position as tab bar) + placeholder
  if (!collapsed && openTabs.length === 0) {
    return (
      <div className="flex flex-col h-full">
        {/* Top bar matching tab bar height — collapse button in the same pixel position as when tabs are open */}
        <div className="flex items-center justify-end gap-0.5 border-b border-border bg-secondary/50 flex-shrink-0 h-10 pr-2">
          <Button
            variant="ghost"
            size="icon-xs"
            className="flex-shrink-0"
            onClick={() => setPinned(!pinned)}
            title={pinned ? "Unpin viewer (float over chat)" : "Pin viewer (dock in place)"}
          >
            {pinned ? <Pin className="size-4" /> : <PinOff className="size-4 text-primary" />}
          </Button>
          <Button
            variant="ghost"
            size="icon-xs"
            className="flex-shrink-0"
            onClick={() => setCollapsed(true)}
            title="Collapse viewer"
          >
            <PanelRightClose className="size-4" />
          </Button>
        </div>
        {/* Placeholder body */}
        <div className="flex items-center justify-center flex-1 w-full">
          <Folder className="size-12 text-muted-foreground/30" />
        </div>
      </div>
    )
  }

  return (
    <>
      {collapsed && (
        <div className="flex h-full flex-col items-end justify-center pr-2">
          <Button
            variant="ghost"
            size="icon-xs"
            onClick={() => setCollapsed(false)}
            title="Expand file viewer"
          >
            <PanelRightOpen className="size-4" />
          </Button>
        </div>
      )}
      {(!collapsed || (activeAnswerId && openTabs.length > 0)) && (
        <div
          className={collapsed ? 'hidden' : 'flex h-full min-w-0 flex-col overflow-hidden border-l border-border bg-background'}
          data-file-viewer-root={collapsed ? undefined : ''}
        >
          {!collapsed && <FileViewerTabBar onToggleCollapse={() => setCollapsed(true)} collapsed={false} />}
          <FileViewerContent />
        </div>
      )}
    </>
  )
}
