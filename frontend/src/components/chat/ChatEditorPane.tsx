import { useRef } from 'react'
import { Button } from '@/components/ui/button'
import { Maximize2, Minimize2 } from 'lucide-react'
import { TerminalPanel } from '@/components/terminal/TerminalPanel'
import { ErrorBoundary } from '@/components/ErrorBoundary'
import { SearchPanel } from './SearchPanel'
import { cn } from '@/lib/utils'
import type { ChatInputController } from '@/hooks/useChatInputController'

interface ChatEditorPaneProps {
  controller: ChatInputController
}

/**
 * ChatEditorPane renders the chat-vs-terminal-vs-search pane swap. The chat
 * editor (CodeMirror container), the terminal panel and the search panel are
 * stacked absolutely so mode switching does not unmount the underlying
 * editor — a sibling pane only becomes visible when its mode is active. A
 * PARKED (inactive) pane is also `inert` (React 19 boolean attribute): its
 * focusable controls stay mounted but leave the tab order and the a11y tree,
 * so a hidden plate can never capture focus or keystrokes — the visibility
 * classes alone (opacity/pointer-events) leave every focusable node in the
 * tab order under an aria-hidden subtree, which assistive tech reads as a
 * violation.
 *
 * The terminal pane is wrapped in its OWN error boundary: it wraps a
 * third-party xterm.js instance and is the most likely input subcomponent to
 * throw, and a failure there must not take down the input shell — the toolbar
 * above stays interactive, so the user can switch modes and recover. The
 * boundary resets when the session or mode changes, so a transient failure
 * does not stick for the app lifetime (React error boundaries never retry on
 * their own). The chat editor is deliberately NOT wrapped: unmounting the
 * CodeMirror container would detach the EditorView's host node and leave the
 * editor blank after a reset. The search panel gets the same boundary
 * treatment (a read-only overlay that must never take the input shell down).
 */
export function ChatEditorPane({ controller }: ChatEditorPaneProps) {
  const inputAreaRef = useRef<HTMLDivElement>(null)
  const { editor, mode, isExpanded, toggleExpanded, isInputDisabled, activeSessionId, setMode } = controller

  return (
    <div className="flex-1 min-h-0 px-3 py-1 relative">
      <Button
        variant="ghost"
        size="icon-xs"
        className="absolute top-0 right-3 z-20 text-muted-foreground hover:text-foreground"
        onClick={toggleExpanded}
        title={isExpanded ? 'Collapse' : 'Expand'}
        data-testid="input-expand-toggle"
      >
        {isExpanded ? <Minimize2 className="size-3.5" /> : <Maximize2 className="size-3.5" />}
      </Button>
      <div
        ref={inputAreaRef}
        inert={mode !== 'chat'}
        data-testid="chat-pane"
        className={cn(
          'absolute inset-0 flex flex-col px-3 py-1',
          mode !== 'chat' && 'opacity-0 pointer-events-none -z-10',
        )}
      >
        <div
          ref={editor.containerRef}
          className={cn(
            'cm-chat-container w-full h-full custom-scrollbar pr-8',
            isInputDisabled && 'cm-chat-disabled',
          )}
        />
      </div>
      <div
        inert={mode !== 'terminal'}
        data-testid="terminal-pane"
        className={cn(
          'absolute inset-0 px-3 pb-1',
          mode !== 'terminal' && 'opacity-0 pointer-events-none -z-10',
        )}
      >
        <ErrorBoundary
          resetKeys={[activeSessionId, mode]}
          fallback={(
            <div className="flex h-full flex-col items-center justify-center gap-2 px-3 text-center text-xs text-destructive">
              <span>The terminal failed to start. Your chat input is unaffected.</span>
              <Button variant="outline" size="sm" onClick={() => setMode('chat')} title="Return from the terminal to the chat input">
                Back to chat
              </Button>
            </div>
          )}
        >
          <TerminalPanel sessionId={activeSessionId} visible={mode === 'terminal'} />
        </ErrorBoundary>
      </div>
      <div
        inert={mode !== 'search'}
        data-testid="search-pane"
        className={cn(
          'absolute inset-0 px-3 pb-1 overflow-y-auto custom-scrollbar',
          mode !== 'search' && 'opacity-0 pointer-events-none -z-10',
        )}
      >
        <ErrorBoundary
          resetKeys={[activeSessionId, mode]}
          fallback={(
            <div className="flex h-full flex-col items-center justify-center gap-2 px-3 text-center text-xs text-destructive">
              <span>Search failed. Your chat input is unaffected.</span>
              <Button variant="outline" size="sm" onClick={() => setMode('chat')} title="Return from the search to the chat input">
                Back to chat
              </Button>
            </div>
          )}
        >
          <SearchPanel sessionId={activeSessionId} visible={mode === 'search'} />
        </ErrorBoundary>
      </div>
    </div>
  )
}
