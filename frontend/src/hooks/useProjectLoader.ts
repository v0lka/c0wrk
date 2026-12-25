// Project loader — handles initial project loading and project lifecycle events.

import { useEffect, useRef } from 'react'
import { subscribe } from '@/api/runtime'
import { getLastActiveProjectID, listProjects } from '@/api/projects'
import { useProjectSwitchState } from '@/hooks/useProjectSwitchState'
import { useProjectStore } from '@/stores/projectStore'
import { useGitPanelStore } from '@/stores/gitPanelStore'
import { useUIStore } from '@/stores/uiStore'
import { isProjectInfo, isProjectRenamed, isProjectArchived } from '@/types/guards'
import type { ProjectInfo } from '@/types/models'
import { drop as dropProjectSnapshot } from '@/lib/projectSnapshotCache'

/**
 * Pick the most recently active REAL (non-No-Project) project by activity
 * timestamp. Archived projects are never candidates (ADR-169 D5): this picker
 * feeds the CODE-first startup default, and landing there would mean a
 * switch the backend refuses (read-only) — the startup ends on the empty
 * state instead of auto-selecting a usable project. Returns null when no
 * live real project exists.
 */
export function pickMostRecentRealProject(projects: ProjectInfo[]): ProjectInfo | null {
  const real = projects.filter((p) => !p.is_no_project && !p.archived)
  if (real.length === 0) return null
  return [...real].sort((a, b) => {
    const at = Date.parse(a.last_active_at || a.created_at) || 0
    const bt = Date.parse(b.last_active_at || b.created_at) || 0
    return bt - at
  })[0]!
}

/**
 * Pick the project to restore on startup from the persisted last-active id.
 * The match may be ANY project in the list — including the No Project
 * pseudo-project (CHAT mode) — because the backend persists the id of
 * whatever was active at exit. Archived projects are skipped (the backend's
 * GetLastActiveProjectID already returns "" for them; the filter here is the
 * defense-in-depth backstop for a stale list). Returns null when the id is
 * empty or the project no longer exists (deleted while the app was closed);
 * the caller then falls back to the CODE-first default.
 */
export function pickStartupRestoreTarget(
  projects: ProjectInfo[],
  lastActiveId: string,
): ProjectInfo | null {
  if (!lastActiveId) return null
  return projects.find((p) => p.id === lastActiveId && !p.archived) ?? null
}

export function useProjectLoader(): void {
  const switchProjectWithState = useProjectSwitchState()
  // Prevent concurrent loadAndActivate calls (immediate mount + backend:ready race).
  const loadingRef = useRef(false)
  // Queue a retry when a backend:ready event arrives while a load is in-flight.
  const needsRetryRef = useRef(false)

  useEffect(() => {
    let cancelled = false
    const cleanups: Array<() => void> = []
    const store = () => useProjectStore.getState()

    /** Fetch projects and auto-select the first one if none is active. */
    async function loadAndActivate(): Promise<void> {
      if (loadingRef.current) {
        needsRetryRef.current = true
        return
      }
      loadingRef.current = true
      needsRetryRef.current = false
      try {
        const projects = await listProjects()
        if (cancelled) return
        store().setProjects(projects)
        if (!store().activeProjectId && projects.length > 0) {
          // Startup restore: reopen exactly the project/mode that was active
          // at exit — including No Project (CHAT), whose id the backend
          // persists like any other. A missing/deleted id or a failed RPC
          // falls back to the CODE-first default; the restore is best-effort
          // and must never block startup.
          let lastActiveId = ''
          try {
            lastActiveId = await getLastActiveProjectID()
          } catch {
            /* silent fallback to the CODE-first default below */
          }
          if (cancelled) return
          // The user may have switched projects manually while the RPC was
          // in flight; never override an explicit choice with the restore.
          if (store().activeProjectId) return
          const target =
            pickStartupRestoreTarget(projects, lastActiveId) ??
            // CODE-first startup default: prefer the most recently active
            // REAL project. No Project (CHAT) is entered on startup only via
            // the persisted restore above — never by this fallback.
            pickMostRecentRealProject(projects)
          if (target) {
            await switchProjectWithState(target.id).catch(() => { })
          } else {
            // No real project exists yet: open the Create Project dialog to
            // onboard the user into CODE mode. The chat input stays disabled
            // ("Select or create a project to start") until a project is
            // created; clicking the CODE toggle also reopens this dialog.
            store().setCreateProjectDialogOpen(true)
          }
        }
      } catch {
        /* will retry on next backend:ready */
      } finally {
        loadingRef.current = false
        if (needsRetryRef.current) {
          needsRetryRef.current = false
          loadAndActivate()
        }
      }
    }

    // Subscribe to backend:ready (authoritative signal — backend is initialized).
    // Also handles re-emission after LLM config is saved.
    cleanups.push(subscribe('backend:ready', () => { loadAndActivate() }))

    // Project lifecycle events
    cleanups.push(
      subscribe('project:created', (data: unknown) => {
        if (cancelled) return
        if (!isProjectInfo(data)) return
        store().addProject(data)
      }),
    )

    cleanups.push(
      subscribe('project:deleted', (data: unknown) => {
        if (cancelled) return
        if (typeof data !== 'string') return
        store().removeProject(data)
        // Drop the deleted project's transient commit-box state, persisted tab
        // selections (git-panel active tab + workspace panel tab), and in-memory
        // UI snapshot, so nothing for a project that no longer exists can be
        // rehydrated and the per-project maps stay bounded (mirrors
        // ProjectSelector's delete path).
        useGitPanelStore.getState().dropProjectCommitState(data)
        useGitPanelStore.getState().dropProjectOperation(data)
        useGitPanelStore.getState().dropProjectTabs(data)
        useUIStore.getState().dropProjectTabs(data)
        dropProjectSnapshot(data)
      }),
    )

    cleanups.push(
      subscribe('project:renamed', (data: unknown) => {
        if (cancelled) return
        if (!isProjectRenamed(data)) return
        store().updateProject(data.id, { name: data.name })
      }),
    )

    // Project archive/unarchive (ADR-169 D1): apply the event's delta
    // directly to the store — the archived badge, the ARCHIVED section
    // membership and the read-only banner all read the flag. The gesture's
    // own RPC path applies the same update optimistically; this handler
    // converges any drift and covers backend-side flips. The paired
    // `sessions:changed` emission owns the session-list refresh.
    cleanups.push(
      subscribe('project:archived', (data: unknown) => {
        if (cancelled) return
        if (!isProjectArchived(data)) return
        store().updateProject(data.id, { archived: data.archived })
      }),
    )

    cleanups.push(
      subscribe('project:switched', (data: unknown) => {
        if (cancelled) return
        if (!isProjectInfo(data)) return
        store().setActiveProjectId(data.id)
      }),
    )

    // Attempt initial load immediately (backend may already be ready)
    loadAndActivate()

    return () => {
      cancelled = true
      cleanups.forEach(fn => fn())
    }
  }, [switchProjectWithState])
}
