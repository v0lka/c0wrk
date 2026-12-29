import { ResizeHandle } from '@/components/ResizeHandle'
import { useResize } from '@/hooks/useResize'
import { useUIStore } from '@/stores/uiStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { useActiveScheduledTask } from '@/stores/scheduledStore'
import { useScheduledTaskController } from '@/hooks/useScheduledTaskController'
import type { ScheduledTaskInfo } from '@/types/models'
import { ScheduledTaskAttachmentChips } from './ScheduledTaskAttachmentChips'
import { useChatInputController, type ChatInputController } from '@/hooks/useChatInputController'
import { useFileDrop } from '@/hooks/useFileDrop'
import { ChatInputToolbar } from '@/components/chat/ChatInputToolbar'
import { ChatEditorPane } from '@/components/chat/ChatEditorPane'
import { AttachmentChips } from '@/components/chat/AttachmentChips'
import { ImageErrorBanner } from '@/components/chat/ImageErrorBanner'
import { PromptOptimizeErrorBanner } from '@/components/chat/PromptOptimizeErrorBanner'
import { DropzoneOverlay } from '@/components/chat/DropzoneOverlay'
import { cn } from '@/lib/utils'

/**
 * ChatInput is the bottom-of-screen input shell composed of:
 * - A drag-resizable header (ResizeHandle)
 * - The chat/terminal pane swap (ChatEditorPane)
 * - The bottom toolbar with mode toggles + send/optimize/cancel (ChatInputToolbar)
 *
 * State and handlers live in useChatInputController so this component stays
 * presentational. (W-28 split)
 */
export function ChatInput() {
  const task = useActiveScheduledTask()
  return task ? <TaskInput key={task.id} task={task} /> : <SessionInput />
}

function SessionInput() {
  const controller = useChatInputController()
  const { dragActive } = useFileDrop(controller.activeSessionId)
  return <InputShell controller={controller} dragActive={dragActive} />
}

function TaskInput({ task }: { task: ScheduledTaskInfo }) {
  const controller = useScheduledTaskController(task)
  return <InputShell controller={controller} dragActive={false} />
}

function InputShell({ controller, dragActive }: { controller: ChatInputController; dragActive: boolean }) {
  const sidebarCollapsed = useUIStore((s) => s.sidebarCollapsed)
  const viewerCollapsed = useFileViewerStore((s) => s.collapsed)
  const { height, setHeight } = controller

  // Zoom-aware drag/keyboard resize (shared hook): pointer deltas arrive in
  // visual px under the UI-scale zoom and are converted to layout px before
  // being applied to the panel's layout-px height.
  const resize = useResize({
    initialWidth: height,
    min: 140,
    max: 800,
    // Bottom panel: dragging the top handle up grows the height (the divider
    // follows the pointer).
    direction: -1,
    axis: 'y',
    onChange: setHeight,
  })

  return (
    <>
      <DropzoneOverlay active={dragActive} />
      <div
        className={cn(
          'flex flex-col flex-shrink-0 border-t border-x border-border bg-card overflow-hidden',
          sidebarCollapsed && 'ml-1',
          viewerCollapsed && 'mr-1',
        )}
        style={{ height }}
      >
        <ResizeHandle
          orientation="horizontal"
          onMouseDown={resize.handleMouseDown}
          onKeyDown={resize.handleKeyDown}
        />
        {controller.taskEdit ? (
          <div inert={controller.scheduleSaving} className="max-h-20 overflow-y-auto custom-scrollbar shrink-0">
            <ScheduledTaskAttachmentChips />
          </div>
        ) : (
          <>
            <AttachmentChips />
            <ImageErrorBanner />
            <PromptOptimizeErrorBanner />
          </>
        )}
        <ChatEditorPane controller={controller} />
        <ChatInputToolbar controller={controller} />
      </div>
    </>
  )
}
