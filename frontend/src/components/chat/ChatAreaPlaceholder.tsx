import { Loader2, MessageCircle } from 'lucide-react'
import { ErrorBoundary } from '@/components/ErrorBoundary'
import { ExecutionPanels } from './ExecutionPanels'
import { BlackboardPanel } from './BlackboardPanel'
import { ArchivedBanner } from './ArchivedBanner'
import { ArchivedProjectBanner } from './ArchivedProjectBanner'
import { ChatInput } from './ChatInput'
import type { InputMode } from '@/stores/inputModeStore'

// ChatArea's two placeholder branches (no active session, and an
// empty-but-loading session) share this shell: a centered icon, the side
// panels, and the input area. The spinner replaces the empty-session icon
// while the persisted-history load is in flight, so a cold start and a
// session switch A→B don't flash the "empty session" placeholder. The
// marker settles on BOTH resolve and reject (loader's finally), so a failed
// load stops the spin and the error card explains the empty chat; a resync
// re-run never reaches this branch while content is on screen. A session
// without content renders its panels and the (archive-aware) input shell;
// a sessionless area renders the input shell too — the archived-project
// gate applies there as well (ADR-169 D5: the project is read-only with or
// without a selected session), while the session-level archive banner
// needs a session to act on and never renders in that branch.
export function ChatAreaPlaceholder({ sessionId, historyInFlight, inputMode, isArchived, projectArchived }: {
  sessionId: string | null
  historyInFlight: boolean
  inputMode: InputMode
  isArchived: boolean
  /** The ACTIVE project is archived (ADR-169 D5) — every session of it is
   *  read-only, so the project banner replaces the input shell. */
  projectArchived: boolean
}) {
  const icon = historyInFlight
    ? <Loader2 className="size-8 animate-spin opacity-30" aria-label="Loading session history" />
    : <MessageCircle className="h-12 w-12 opacity-20" />

  // Read-only input shells: an archived project gates EVERY session (the
  // project banner takes priority — restoring the project is the actionable
  // gesture); an archived session gates itself. Hoisted into a single const
  // so the archived gates live in one place and BOTH branches render it —
  // the null-session branch's isArchived is always false (no session), so
  // only the project-level gate can apply there.
  const inputShell = projectArchived
    ? <ArchivedProjectBanner />
    : sessionId && isArchived
      ? <ArchivedBanner sessionId={sessionId} />
      : <ChatInput />

  if (!sessionId) {
    return (
      <div className="flex flex-1 flex-col">
        <div className="flex-1 flex items-center justify-center text-muted-foreground">
          <div className="flex flex-col items-center gap-3">
            {icon}
          </div>
        </div>
        {inputShell}
      </div>
    )
  }

  return (
    <div className="flex flex-1 flex-col">
      <div className="flex-1 flex items-center justify-center text-muted-foreground">
        <div className="flex flex-col items-center gap-3">
          {icon}
        </div>
      </div>
      <ErrorBoundary fallback={<div className="text-xs text-destructive p-2">Panel error</div>}>
        <ExecutionPanels />
        <BlackboardPanel />
      </ErrorBoundary>
      <ErrorBoundary
        resetKeys={[sessionId, inputMode, isArchived, projectArchived]}
        fallback={<div className="text-xs text-destructive p-2">Input error</div>}
      >
        {inputShell}
      </ErrorBoundary>
    </div>
  )
}
