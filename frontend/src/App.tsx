import { useEffect, useState, useCallback } from 'react'
import type { ReactNode } from 'react'
import { AppLayout } from '@/components/layout/AppLayout'
import { TooltipProvider } from '@/components/ui/tooltip'
import { subscribe } from '@/api/runtime'
import { useNativeDialogBusy } from '@/api/nativeDialog'
import { listProjects } from '@/api/projects'
import { getToolInstallStatus } from '@/api/toolmanager'
import { getTrayCrashGuardNotice } from '@/api/tray'
import { AlertCircle, X } from 'lucide-react'
import { SettingsModal } from '@/components/settings/SettingsModal'
import { KeyboardHelpModal } from '@/components/keyboardHelp/KeyboardHelpModal'
import { WorkDirsModal } from '@/components/chat/WorkDirsModal'
import { CreateProjectDialog } from '@/components/project/CreateProjectDialog'
import { ToolInstallSplash } from '@/components/ToolInstallSplash'
import { UpdateToast } from '@/components/UpdateToast'
import { GitConfigRiskToast } from '@/components/GitConfigRiskToast'
import { ExitConfirmDialog } from '@/components/ExitConfirmDialog'
import { LegacyArchiveCleanupDialog } from '@/components/layout/LegacyArchiveCleanupDialog'
import { ScaleHud } from '@/components/uiScale/ScaleHud'
import { useUpdateChecker } from '@/hooks/useUpdateChecker'
import { useExitGuard } from '@/hooks/useExitGuard'
import { useLegacyArchiveCleanup } from '@/hooks/useLegacyArchiveCleanup'
import { useOpenSettings } from '@/hooks/useOpenSettings'
import { useSystemFonts } from '@/hooks/useSystemFonts'
import { useGitFocusRefresh } from '@/hooks/useGitFocusRefresh'
import { useGitFocusSync } from '@/hooks/useGitFocusSync'
import { useVectorIndexStatus } from '@/hooks/useVectorIndexStatus'
import { useAutonomyLoader } from '@/hooks/useAutonomyLoader'
import { useWebviewGpuLoader } from '@/hooks/useWebviewGpuLoader'
import { useProjectLoader } from '@/hooks/useProjectLoader'
import { useSessionLoader } from '@/hooks/useSessionLoader'
import { useSessionEvents } from '@/hooks/useSessionEvents'
import { useBackgroundSessionWatcher } from '@/hooks/useBackgroundSessionWatcher'
import { useShallowResync } from '@/hooks/useShallowResync'
import { useWindowTitle } from '@/hooks/useWindowTitle'
import { useActiveSessionsRefresh } from '@/stores/activeSessionsStore'
import { useScheduledTasksSync } from '@/stores/scheduledStore'
import { initSoundUnlock } from '@/lib/sound'
import { initSystemNotifications } from '@/lib/systemNotifications'
import { useNotificationClicks } from '@/hooks/useNotificationClicks'
import { useSessionStore } from '@/stores/sessionStore'
import { useProjectStore } from '@/stores/projectStore'
import { useSettingsStore } from '@/stores/settingsStore'
import { useWorkDirsStore } from '@/stores/workDirsStore'
import { useThemeStore } from '@/stores/themeStore'
import { ResearchEventBridge } from '@/components/research/ResearchEventBridge'
import type { ToolManagerToolInfo, ToolManagerProgressData } from '@/types/events'
import { isStartupError, isRuntimeError, isToolManagerStartData, isToolManagerProgressData } from '@/types/events'
import type { StartupError, RuntimeError } from '@/types/events'

type AppPhase = 'splash' | 'waiting_ready' | 'main'

/**
 * Create Project dialog mounted at the App root (outside the Sidebar) so it
 * renders even when the sidebar is collapsed. The sidebar early-returns a
 * minimal collapsed view and does not mount SidebarHeader, so the dialog must
 * not live there — otherwise the CODE-first startup auto-open
 * (useProjectLoader) would set createDialogOpen=true with no dialog rendered,
 * leaving the user stuck. See code-review Issue #1.
 */
function CreateProjectDialogAlwaysMounted() {
  const createDialogOpen = useProjectStore((s) => s.createDialogOpen)
  const setCreateProjectDialogOpen = useProjectStore((s) => s.setCreateProjectDialogOpen)
  return <CreateProjectDialog open={createDialogOpen} onOpenChange={setCreateProjectDialogOpen} />
}

function App() {
  const [runtimeError, setRuntimeError] = useState<RuntimeError | null>(null)
  const [startupError, setStartupError] = useState<StartupError | null>(null)
  const [phase, setPhase] = useState<AppPhase>('splash')
  const [splashTools, setSplashTools] = useState<readonly ToolManagerToolInfo[] | null>(null)
  const [progressMap, setProgressMap] = useState<Map<string, ToolManagerProgressData>>(new Map())
  const [splashToolsTotal, setSplashToolsTotal] = useState(0)
  const activeSessionId = useSessionStore(s => s.activeSessionId)
  const activeProjectId = useProjectStore(s => s.activeProjectId)

  // Register the persistent gesture/visibility audio-unlock listeners AND
  // initialize the OS notification bridge ONCE at app start. Neither may live
  // in useSoundEvents: that hook only runs when a session is active, yet the
  // webview can leave the AudioContext suspended with no active session
  // (e.g. immediately after a reload) and the only way to wake it is a
  // gesture/visibility event; the notification bridge likewise must exist
  // before any banner-worthy event can arrive. initSoundUnlock is idempotent
  // (guarded internally) and initSystemNotifications is memoized, so a
  // StrictMode double-mount still installs exactly one set of listeners / runs
  // the init at most once. Both are best-effort and never throw: the web
  // init reads the permission through the module's throw-safe reader, so a
  // Firefox insecure-origin SecurityError cannot surface here as an
  // unhandled rejection.
  useEffect(() => {
    initSoundUnlock()
    void initSystemNotifications()
  }, [])

  // Notification-click navigation (project switch → session select, the
  // live-sessions radar's pattern), mounted once at the root so it survives
  // every app-phase transition. The Go notification callback has already
  // focused the window by the time the event arrives — this only navigates.
  useNotificationClicks()

  // Clear stale work-directory data on project/session switch so the modal
  // doesn't briefly show entries from a previous context before loadAll runs.
  useEffect(() => {
    useWorkDirsStore.getState().clear()
  }, [activeProjectId, activeSessionId])

  // Wire loaders — always run regardless of phase.
  useProjectLoader()
  useSessionLoader()
  // Seed/refresh the vector-index status (status bar pill + search panel) —
  // the push events alone leave it stale on startup (see the hook).
  useVectorIndexStatus()
  // Move the Git-panel FOCUS target automatically on every project/session
  // switch (the active session's execution workspace is the default target).
  // Mounted at the App root — NOT inside the Git panel — because the panel
  // exists only while the workspace's git tab is active, yet the follow must
  // also run when the user picks a branch in the chat area and starts a
  // session with any other tab open. Mounted exactly once so the effect never
  // races a second copy of itself; safe in every app phase (no active
  // project → the mirrored focus state is cleared, no RPC is issued; the
  // apply is serialized + supersede-guarded inside focusSessionWorkspace).
  useGitFocusSync()
  // Hydrate the app-wide autonomy posture (autonomyStore) so the
  // review-prompt gate is always current, whether or not Settings was opened.
  useAutonomyLoader()
  // Hydrate the webview GPU-policy state (webviewGpuStore) so the
  // settings-search availability flag and the Settings section share one
  // authoritative read, whether or not Settings was opened.
  useWebviewGpuLoader()
  useSessionEvents(activeSessionId)
  useBackgroundSessionWatcher()
  // Shallow resync after connectivity/signal gaps (WS re-connect, window
  // focus / tab visibility): re-reads the active session's history, the
  // active project's session list and the live-sessions snapshot + pending
  // sweep, so UI state catches up with the backend without the user
  // switching sessions back and forth. Mounted at the App root — the
  // triggers are app-global and must survive every phase/panel transition.
  useShallowResync()
  // Authoritative live-sessions snapshot loader. Mounted at the App root — NOT
  // in the sidebar header (ActiveSessionsIndicator) — because the header
  // unmounts when the sidebar is collapsed, which would freeze the snapshot
  // exactly when it is needed most: announcing completions of sessions the
  // current chatStore never followed (a webview reload empties the live maps)
  // or that live in a different project. `activeSessionsStore.sessions` stays
  // fresh app-wide; the indicator is now a pure consumer of that store.
  useActiveSessionsRefresh()
  // Scheduled-task list sync (initial load + project switch + the global
  // `scheduled:changed` refetch). Mounted at the App root — the Scheduled
  // panel (a pure view over scheduledStore) does not exist in every phase,
  // yet the list must be current whenever it mounts.
  useScheduledTasksSync()
  useUpdateChecker()
  // Native window title (c0wrk - Project: Session) — mounted at the root so
  // the title tracks the active context in every app phase.
  useWindowTitle()
  // Fetch-on-focus (git auto-fetch, window-focus trigger): the hook arms
  // its listener only after runtime readiness and defers every gate to the
  // backend (RequestGitRemoteRefresh / autoFetchOnce), so mounting it here
  // unconditionally is safe in every phase.
  useGitFocusRefresh()
  // Close-guard subscription — mounted once at the root so app-phase
  // transitions never create an event gap; ExitConfirmDialog (rendered in
  // every phase branch) is a pure view over the store this hook writes.
  useExitGuard()
  // Legacy archive cleanup status pull (ADR-170): the pure scan on mount +
  // backend:ready seeds the consent modal's store; the modal itself renders
  // in the main phase below. Mounted at the root for the same
  // phase-transition-survival reason as the close guard.
  useLegacyArchiveCleanup()
  // Native app menu "Settings…" — one root-level subscription like the
  // close guard: the Settings dialog is conditionally rendered per app
  // phase and must not own the event.
  useOpenSettings()
  // System font discovery (gsettings → fontStore.setDetectedFonts): feeds the
  // session's font candidates. Mounted unconditionally — it retries on
  // backend:ready, and detection never touches <html>; only the persisted
  // chosen families are ever applied.
  useSystemFonts()

  // ── Tool manager lifecycle ────────────────────────────────────────────

  // Listen for tool_manager:start → show splash with tool list.
  useEffect(() => {
    return subscribe('tool_manager:start', (data: unknown) => {
      if (!isToolManagerStartData(data)) return
      setSplashTools(data.tools)
      setPhase('splash')
    })
  }, [])

  // Listen for tool_manager:progress — subscribed at App level so it's
  // active before ToolInstallSplash mounts, preventing lost events.
  // Also auto-derives the tool list if tool_manager:start was lost for any
  // reason (e.g. window-visibility race with Wails event delivery).
  useEffect(() => {
    return subscribe('tool_manager:progress', (data: unknown) => {
      if (!isToolManagerProgressData(data)) return
      setProgressMap(prev => {
        const next = new Map(prev)
        next.set(data.tool, data)
        return next
      })
      // The backend stamps every event with the splash denominator, so the
      // authoritative total survives a lost tool_manager:start (Wails drops
      // events emitted before the webview subscribes).
      setSplashToolsTotal(prev => Math.max(prev, data.tools_total ?? 0))
      // If we got progress but tool_manager:start was lost, auto-populate
      // the tool list from the progress map so the splash renders.
      setSplashTools(prev => {
        // If we already have the proper list from tool_manager:start
        // (tools have real version strings), keep it.
        if (prev !== null && prev.length > 0 && prev[0]?.version !== '') return prev
        // Build incrementally from progress events; deduplicate by name.
        const existing = new Set((prev ?? []).map(t => t.name))
        if (existing.has(data.tool)) return (prev ?? []) as readonly ToolManagerToolInfo[]
        return [...(prev ?? []), { name: data.tool, version: '' }] as readonly ToolManagerToolInfo[]
      })
    })
  }, [])

  // Listen for tool_manager:done → transition to waiting_ready.
  // Guard against out-of-order events: if backend:ready already transitioned
  // to main, don't revert to waiting_ready.
  useEffect(() => {
    return subscribe('tool_manager:done', () => {
      setPhase(prev => prev === 'splash' ? 'waiting_ready' : prev)
    })
  }, [])

  // Listen for startup errors from the backend
  useEffect(() => {
    return subscribe('startup_error', (data: unknown) => {
      if (!isStartupError(data)) return
      // When LLM is not configured on first start, open the settings dialog on
      // the LLM tab instead of surfacing the top startup-error banner — the
      // dialog itself guides the user to fix the configuration.
      if (data.error_code === 'missing_default_model') {
        const settingsState = useSettingsStore.getState()
        if (!settingsState.open) {
          settingsState.openSettings('llm')
        }
        return
      }
      setStartupError(data)
    })
  }, [])

  // ── backend:ready — transition to main ────────────────────────────────

  useEffect(() => {
    return subscribe('backend:ready', () => {
      setPhase(prev => {
        // splash → main: no tools needed at all
        // waiting_ready → main: normal transition after tools done
        if (prev === 'splash' || prev === 'waiting_ready') return 'main'
        return prev
      })
    })
  }, [])

  // ── Safety net: recover a lost tool_manager:start from the RPC snapshot ─
  // Wails drops events emitted before the webview subscribes, so the startup
  // tool_manager:start can be lost and the splash would sit on the minimal
  // spinner until progress events rebuild the list. GetToolInstallStatus is
  // the transport-neutral snapshot written next to every start/done emission
  // (specs/contracts/desktop-frontend.md, "Tool Manager"): active=true
  // populates the full splash — pending list + tools_total — without waiting
  // for any event. A failed/inactive read is a no-op: the event handlers
  // above stay the other writers, and populating splashTools is exactly what
  // keeps the listProjects safety net below from bouncing an active install
  // to main (its splashTools !== null guard).
  useEffect(() => {
    let cancelled = false
    void getToolInstallStatus().then((status) => {
      if (cancelled || status === null || !status.active) return
      setSplashTools(status.pending)
      setSplashToolsTotal(prev => Math.max(prev, status.tools_total))
      setPhase('splash')
    })
    return () => { cancelled = true }
  }, [])

  // ── Safety net: try RPC on mount to detect already-ready backend ─────
  // If the backend completed startup before the frontend subscribed to
  // events, backend:ready would have been missed. An RPC that succeeds
  // proves the backend is wired; transition to main immediately.
  // Guarded: only acts when no tools are being installed (splashTools
  // is null), to avoid transitioning past the tool-install splash.
  useEffect(() => {
    let cancelled = false
    listProjects().then(() => {
      if (cancelled) return
      setSplashTools(prev => {
        // Only transition if we didn't receive tool_manager:start
        // (i.e. no tools are being installed).
        if (prev === null) {
          setPhase(p => (p === 'splash' || p === 'waiting_ready') ? 'main' : p)
        }
        return prev
      })
    }).catch(() => {
      // Backend not ready yet — the backend:ready event will handle it.
    })
    return () => { cancelled = true }
  }, [])

  // ── Theme catalog: load custom themes once the backend is reachable ──
  // Same startup pattern as the listProjects safety net above: try the RPC
  // on mount; if the backend is not ready yet the call fails and backend:ready
  // (subscribed above) re-triggers it when the backend comes up. The store
  // applies any custom theme from its persisted cache already (pre-paint in
  // main.tsx); this fetch only refreshes the descriptor catalog (and rolls
  // the active theme back to Default Dark if it disappeared on disk).
  useEffect(() => {
    const off = subscribe('backend:ready', () => {
      void useThemeStore.getState().loadThemes()
    })
    void useThemeStore.getState().loadThemes()
    return off
  }, [])

  // Listen for runtime errors from the backend (e.g. git missing for CODE mode,
  // or a project switch that could not acquire the backend switch lock)
  useEffect(() => {
    return subscribe('runtime_error', (data: unknown) => {
      if (!isRuntimeError(data)) return
      setRuntimeError(data)
    })
  }, [])

  // ── Tray crash-loop guard notice — pull, not only the event ────────────
  // The guard's runtime_error emit happens mid-Startup, where Wails drops
  // events emitted before the webview subscribes (the toolSplashTotal drop
  // class). The notice is therefore ALSO stored backend-side and pulled
  // here — on mount and on backend:ready, the update checker's raced-event
  // pattern (getLastUpdateCheck): a mount pull can land while Startup is
  // still running (the RPC waits for the backend seed), and backend:ready
  // — which Startup emits only after the guard has stored the notice — is
  // the guaranteed retry. The pull feeds the SAME single banner slot the
  // event does, so a delivered emit plus a pull renders one banner, never
  // two; a webview reload re-pulls, which is correct (the tray really is
  // off for that launch — the React state died with the reload, the
  // backend notice is authoritative).
  useEffect(() => {
    const pull = () => {
      getTrayCrashGuardNotice()
        .then((notice) => {
          if (notice) setRuntimeError(notice)
        })
        .catch(() => {
          // Backend not reachable yet — the backend:ready retry above
          // covers it (same contract as the listProjects safety net).
        })
    }
    const off = subscribe('backend:ready', pull)
    pull()
    return off
  }, [])

  const dismissRuntimeError = useCallback(() => {
    setRuntimeError(null)
  }, [])

  const dismissStartupError = useCallback(() => {
    setStartupError(null)
  }, [])

  // ── Render ─────────────────────────────────────────────────────────────

  // Per-phase content. ScaleHud is deliberately not part of any branch: it
  // is hosted once after this switch (the final return below), so a phase
  // transition keeps the same mount — a per-branch host would remount the
  // HUD on every transition, re-attaching its window listeners and dropping
  // a visible HUD mid-gesture.
  let phaseBody: ReactNode
  if (phase === 'splash' && splashTools !== null) {
    // Tool install in progress.
    phaseBody = (
      <>
        <ToolInstallSplash tools={splashTools} progressMap={progressMap} toolsTotal={splashToolsTotal} />
        {/* Mounted in every phase: a webview reload (wake recovery) can land
            back in splash while sessions keep running in the backend, and the
            close guard's confirmation modal must still be renderable then. */}
        <ExitConfirmDialog />
      </>
    )
  } else if (phase === 'splash') {
    // No tool_manager:start received yet — minimal spinner.
    phaseBody = (
      <>
        <div className="fixed inset-0 z-50 flex items-center justify-center bg-background">
          <div className="size-8 animate-spin rounded-full border-2 border-primary border-t-transparent" />
        </div>
        <ExitConfirmDialog />
      </>
    )
  } else if (phase === 'waiting_ready') {
    // Tools done, waiting for backend.
    phaseBody = (
      <>
        <div className="fixed inset-0 z-50 flex flex-col items-center justify-center gap-4 bg-background">
          <div className="size-8 animate-spin rounded-full border-2 border-primary border-t-transparent" />
          <p className="text-sm text-muted-foreground">Starting c0wrk…</p>
        </div>
        <ExitConfirmDialog />
      </>
    )
  } else {
    // Main — normal app rendering.
    phaseBody = (
      <TooltipProvider>
        <div className="fixed top-0 left-0 right-0 z-50 flex flex-col pointer-events-none">
          {startupError && (
            <div className="bg-destructive/95 text-destructive-foreground p-4 shadow-lg pointer-events-auto">
              <div className="max-w-4xl mx-auto flex items-start gap-3">
                <AlertCircle className="h-5 w-5 mt-0.5 flex-shrink-0" />
                <div className="flex-1">
                  <p className="font-semibold">Startup Error</p>
                  <p className="text-sm opacity-90">{startupError.message}</p>
                  <p className="text-xs opacity-75 mt-1 font-mono">{startupError.error}</p>
                </div>
                <button
                  title="Dismiss"
                  onClick={dismissStartupError}
                  className="p-1 hover:bg-destructive-foreground/10 active:bg-destructive-foreground/20 rounded transition-colors"
                  aria-label="Dismiss"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>
            </div>
          )}
          {runtimeError && (
            <div className="bg-destructive/90 text-destructive-foreground px-4 py-3 shadow-lg pointer-events-auto animate-in fade-in duration-300">
              <div className="max-w-4xl mx-auto flex items-center gap-3">
                <AlertCircle className="h-5 w-5 flex-shrink-0" />
                <p className="flex-1 text-sm font-medium">{runtimeError.message}</p>
                <button
                  title="Dismiss"
                  onClick={dismissRuntimeError}
                  className="p-1 hover:bg-destructive-foreground/10 active:bg-destructive-foreground/20 rounded transition-colors"
                  aria-label="Dismiss"
                >
                  <X className="h-4 w-4" />
                </button>
              </div>
            </div>
          )}
        </div>
        <AppLayout />
        <SettingsModal />
        <KeyboardHelpModal />
        <WorkDirsModal />
        <CreateProjectDialogAlwaysMounted />
        <NativeDialogNotice />
        <UpdateToast />
        <GitConfigRiskToast />
        {/* The opt-in legacy archive cleanup consent modal (ADR-170): the
            store is seeded by useLegacyArchiveCleanup (root mount above);
            rendered only in the main phase — nothing to consent to while
            the backend is still starting. */}
        <LegacyArchiveCleanupDialog />
        {/* Research store sync (status + incremental graph updates), mounted
            once here — so ResearchPanel and ResearchWorkspace stay pure views
            and never double-mount the watchdog/full-refresh paths. */}
        <ResearchEventBridge />
        <ExitConfirmDialog />
      </TooltipProvider>
    )
  }

  return (
    <>
      {phaseBody}
      {/* Hosted once, shared by every phase branch (see phaseBody above):
          one mount means phase transitions never re-attach the HUD's window
          listeners nor drop a visible HUD mid-gesture. */}
      <ScaleHud />
    </>
  )
}

function NativeDialogNotice() {
  const busy = useNativeDialogBusy()
  return (
    <div role="status" aria-live="polite">
      {busy && (
        <div className="pointer-events-none fixed top-4 left-1/2 z-[100] -translate-x-1/2 rounded-md border bg-popover px-4 py-2 text-sm text-popover-foreground shadow-md">
          Another file operation is in progress. Try again when it finishes.
        </div>
      )}
    </div>
  )
}

export default App
