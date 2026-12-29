// Scheduled-tasks store — the single source of truth for the Scheduled panel.
//
// Owns the loaded task list (per project), the per-task run ledgers, and the
// active scheduled-task selection. Backend sync lives in the module-level
// fetchers at the bottom (fetchScheduledTasks / fetchScheduledTaskRuns) so
// the zustand reducer stays pure and trivially testable; the
// `scheduled:changed` event subscription lives in useScheduledTasksSync
// (mounted ONCE at the App root — panels stay pure views over this store).
//
// Mutations (create/update/delete/rename/pin) are NOT store actions: every
// mutating RPC makes the backend emit `scheduled:changed`, and this store's
// sync hook turns that event into a refetch — one refresh path, no local
// echo to keep in sync with the authority.
//
// Selection: activeScheduledTaskId is mutually exclusive with
// sessionStore.activeSessionId — selecting a session clears the task
// selection and vice versa (see selectScheduledTask and the module-level
// sessionStore subscription below).
//
// Selector stability (React #185): every selector returns a PRIMITIVE or a
// DIRECT store reference — never a freshly allocated array/object.

import { useCallback, useEffect, useRef } from 'react'
import { create } from 'zustand'
import { getScheduledTasks, listScheduledTaskRuns } from '@/api/scheduled'
import { onGlobalEvent } from '@/api/runtime'
import { useProjectStore } from './projectStore'
import { useSessionStore } from './sessionStore'
import type { ScheduledRunInfo, ScheduledTaskInfo } from '@/types/models'

export type { ScheduledRunInfo, ScheduledTaskInfo } from '@/types/models'

// --- State types ---

interface ScheduledState {
  /** The project the loaded tasks belong to (null = nothing loaded). */
  projectId: string | null
  /** The normalized task list, in backend order (pinned → soonest first
   *  firing). */
  tasks: ScheduledTaskInfo[]
  /** Per-task records indexed by task id (an O(1) lookup for the detail
   *  view). Entries are the SAME objects as in `tasks` — a refresh reuses
   *  the previous object whenever a task's content is unchanged, so
   *  memoized consumers stay referentially stable. */
  taskById: Record<string, ScheduledTaskInfo>
  /** Run ledgers keyed by task id, in backend order (newest first). Loaded
   *  on demand via fetchScheduledTaskRuns; a task without an entry has not
   *  had its runs fetched yet. */
  runsByTaskId: Record<string, ScheduledRunInfo[]>
  /** Task ids whose run-ledger fetch is in flight. */
  runsLoadingByTaskId: Record<string, boolean>
  /** Per-task run-ledger fetch errors (null-ish: absent = clean). A failed
   *  runs fetch keeps any previously loaded ledger and records its error
   *  here — the task detail view renders it above the run history instead
   *  of the lying "No runs yet" empty state. */
  runsErrorByTaskId: Record<string, string>
  /** The task whose detail view is open — mutually exclusive with
   *  sessionStore.activeSessionId. In-memory only (never persisted): either
   *  null or the id of a task present in `tasks`. */
  activeScheduledTaskId: string | null
  /** True while a task-list fetch is in flight (initial load + event
   *  refresh). */
  isLoading: boolean
  /** Last task-list RPC error; null when clean. */
  error: string | null
}

interface ScheduledActions {
  /** Replace the loaded task list, stamping the project it belongs to.
   *  Applies INCREMENTALLY: unchanged task records keep their previous
   *  object identity, and a genuinely unchanged list is a no-op. Also prunes
   *  state that no longer has an owner: run ledgers of tasks that vanished
   *  from the list, and a selection pointing at a deleted task. */
  applyTasks: (projectId: string, tasks: ScheduledTaskInfo[]) => void
  /** Replace one task's run ledger (skip a duplicate delivery of the same
   *  content so the stored array reference stays stable). */
  applyRuns: (taskId: string, runs: ScheduledRunInfo[]) => void
  /** Open (or close, with null) a task's detail view. Selecting a task
   *  deselects the active session — the two selection contexts are mutually
   *  exclusive. */
  selectScheduledTask: (id: string | null) => void
  /** Clear the task selection (the session→task half of the mutual
   *  exclusion, driven by the sessionStore subscription). */
  clearActiveScheduledTask: () => void
  setLoading: (loading: boolean) => void
  /** Record a task-list RPC failure (also settles the spinner). */
  setError: (error: string | null) => void
  setRunsLoading: (taskId: string, loading: boolean) => void
  /** Record one task's run-ledger fetch failure (null clears it). */
  setRunsError: (taskId: string, error: string | null) => void
  /** Clear everything (project switch, No Project) AND invalidate any
   *  in-flight fetches so they cannot repopulate the store they just
   *  cleared. */
  reset: () => void
}

export type ScheduledStore = ScheduledState & ScheduledActions

// --- Initial state (shared by `create` and `reset`) ---

/** Stable empty collections — the initial/reset references, so selectors
 *  that return them never allocate a fresh array/object per read. */
const EMPTY_TASKS: ScheduledTaskInfo[] = []
const EMPTY_TASK_BY_ID: Record<string, ScheduledTaskInfo> = {}
const EMPTY_RUNS: ScheduledRunInfo[] = []
const EMPTY_RUNS_BY_TASK_ID: Record<string, ScheduledRunInfo[]> = {}
const EMPTY_RUNS_LOADING: Record<string, boolean> = {}
const EMPTY_RUNS_ERROR: Record<string, string> = {}

const initialState: ScheduledState = {
  projectId: null,
  tasks: EMPTY_TASKS,
  taskById: EMPTY_TASK_BY_ID,
  runsByTaskId: EMPTY_RUNS_BY_TASK_ID,
  runsLoadingByTaskId: EMPTY_RUNS_LOADING,
  runsErrorByTaskId: EMPTY_RUNS_ERROR,
  activeScheduledTaskId: null,
  isLoading: false,
  error: null,
}

// --- Pure helpers ---

/** Deep content equality for two task records. Both sides come from the
 *  backend, whose JSON marshaling emits struct fields in a fixed
 *  declaration order, so a JSON comparison is a reliable deep equality (and
 *  the task list is small). */
function taskContentEqual(a: ScheduledTaskInfo, b: ScheduledTaskInfo): boolean {
  return a === b || JSON.stringify(a) === JSON.stringify(b)
}

/** Deep content equality for two run ledgers (same fixed-order marshaling,
 *  small lists). */
function runsContentEqual(a: ScheduledRunInfo[], b: ScheduledRunInfo[]): boolean {
  return a === b || (a.length === b.length && JSON.stringify(a) === JSON.stringify(b))
}

function omitKey(errors: Record<string, string>, id: string): Record<string, string> {
  if (errors[id] === undefined) return errors
  const next = { ...errors }
  delete next[id]
  return next
}

function loadError(err: unknown, fallback: string): string {
  const message = err instanceof Error ? err.message : err
  return typeof message === 'string' && message.trim() ? message : fallback
}

// --- Store ---

export const useScheduledStore = create<ScheduledStore>((set) => ({
  ...initialState,

  applyTasks: (projectId, tasks) =>
    set((state) => {
      // A different project's list must not inherit the previous project's
      // index, run ledgers or their fetch state (task ids collide across
      // projects).
      const crossProject = state.projectId !== null && state.projectId !== projectId
      const previousTasks = crossProject ? EMPTY_TASKS : state.tasks
      const previousById = crossProject ? EMPTY_TASK_BY_ID : state.taskById
      const previousRuns = crossProject ? EMPTY_RUNS_BY_TASK_ID : state.runsByTaskId
      const previousRunsState = crossProject
        ? { loading: EMPTY_RUNS_LOADING, errors: EMPTY_RUNS_ERROR }
        : { loading: state.runsLoadingByTaskId, errors: state.runsErrorByTaskId }

      // Incremental merge: reuse the previous task object when the content
      // is unchanged, so memoized consumers stay referentially stable across
      // a `scheduled:changed` refetch.
      const taskById: Record<string, ScheduledTaskInfo> = {}
      const merged = tasks.map((task) => {
        const existing = previousById[task.id]
        const next = existing !== undefined && taskContentEqual(existing, task) ? existing : task
        taskById[next.id] = next
        return next
      })

      // The selection must never point at a task the list no longer carries
      // (the backend deleted it — the refetch is the first the store hears
      // of it).
      const activeScheduledTaskId =
        crossProject || (state.activeScheduledTaskId !== null && taskById[state.activeScheduledTaskId] === undefined)
          ? null
          : state.activeScheduledTaskId

      // Run ledgers (and their per-task fetch state) of tasks that vanished
      // from the list are dropped with them; when the list is unchanged
      // nothing is dropped.
      const keptRuns: Record<string, ScheduledRunInfo[]> = {}
      const keptRunsLoading: Record<string, boolean> = {}
      const keptRunsErrors: Record<string, string> = {}
      for (const [taskId, runs] of Object.entries(previousRuns)) {
        if (taskById[taskId] !== undefined) keptRuns[taskId] = runs
      }
      for (const [taskId, loading] of Object.entries(previousRunsState.loading)) {
        if (taskById[taskId] !== undefined) keptRunsLoading[taskId] = loading
      }
      for (const [taskId, err] of Object.entries(previousRunsState.errors)) {
        if (taskById[taskId] !== undefined) keptRunsErrors[taskId] = err
      }

      // An identical response still settles a refresh without replacing the list.
      const unchanged =
        !crossProject &&
        state.projectId === projectId &&
        activeScheduledTaskId === state.activeScheduledTaskId &&
        previousTasks.length === merged.length &&
        merged.every((task, i) => task === previousTasks[i])
      if (unchanged) {
        return state.isLoading || state.error !== null ? { isLoading: false, error: null } : state
      }

      return {
        projectId,
        tasks: merged,
        taskById,
        runsByTaskId: keptRuns,
        runsLoadingByTaskId: keptRunsLoading,
        runsErrorByTaskId: keptRunsErrors,
        activeScheduledTaskId,
        isLoading: false,
        error: null,
      }
    }),

  applyRuns: (taskId, runs) =>
    set((state) => {
      // A ledger write for a task the loaded project does not own (a late
      // continuation after a delete, or a task that left the list) can
      // never land — the map would hold entries no current view reads.
      if (state.taskById[taskId] === undefined) return state
      const previous = state.runsByTaskId[taskId]
      // A duplicate delivery of the same ledger keeps the previous array
      // reference (stable selectors, no needless re-render).
      if (previous !== undefined && runsContentEqual(previous, runs)) {
        return state.runsLoadingByTaskId[taskId] === true || state.runsErrorByTaskId[taskId] !== undefined
          ? {
              runsLoadingByTaskId: { ...state.runsLoadingByTaskId, [taskId]: false },
              runsErrorByTaskId: omitKey(state.runsErrorByTaskId, taskId),
            }
          : state
      }
      return {
        runsByTaskId: { ...state.runsByTaskId, [taskId]: runs },
        runsLoadingByTaskId: { ...state.runsLoadingByTaskId, [taskId]: false },
        runsErrorByTaskId: omitKey(state.runsErrorByTaskId, taskId),
      }
    }),

  selectScheduledTask: (id) => {
    // Mutual exclusion, task → session direction: opening a task's detail
    // view deselects the active session IN MEMORY (the persisted
    // saved_session_id survives, so switching back is lossless). The
    // reverse direction lives in the module-level sessionStore subscription
    // below.
    if (id !== null) {
      const sessions = useSessionStore.getState()
      if (sessions.activeSessionId !== null) sessions.setActiveSessionId(null)
    }
    set((s) => (s.activeScheduledTaskId === id ? s : { activeScheduledTaskId: id }))
  },

  clearActiveScheduledTask: () =>
    set((s) => (s.activeScheduledTaskId === null ? s : { activeScheduledTaskId: null })),

  setLoading: (isLoading) => set((s) => (s.isLoading === isLoading ? s : { isLoading })),

  setError: (error) => set((s) => (s.error === error && !s.isLoading ? s : { error, isLoading: false })),

  setRunsLoading: (taskId, loading) =>
    set((s) => {
      if (s.taskById[taskId] === undefined || s.runsLoadingByTaskId[taskId] === loading) return s
      return { runsLoadingByTaskId: { ...s.runsLoadingByTaskId, [taskId]: loading } }
    }),

  setRunsError: (taskId, error) =>
    set((s) => {
      if (s.taskById[taskId] === undefined) return s
      return {
        runsLoadingByTaskId: { ...s.runsLoadingByTaskId, [taskId]: false },
        runsErrorByTaskId: error === null
          ? omitKey(s.runsErrorByTaskId, taskId)
          : { ...s.runsErrorByTaskId, [taskId]: error },
      }
    }),

  reset: () => {
    invalidatePendingFetches()
    set(initialState)
  },
}))

// --- Selectors (pure; stable references — never allocate in a selector) ---

/** The loaded task list, in order. A direct store reference. */
export function selectScheduledTasks(state: ScheduledStore): ScheduledTaskInfo[] {
  return state.tasks
}

/** The project the loaded tasks belong to (null when nothing is loaded). */
export function selectScheduledProjectId(state: ScheduledStore): string | null {
  return state.projectId
}

/** True while a task-list fetch is in flight (primitive). */
export function selectScheduledLoading(state: ScheduledStore): boolean {
  return state.isLoading
}

/** Last task-list RPC error (primitive / null). */
export function selectScheduledError(state: ScheduledStore): string | null {
  return state.error
}

/** The selected task id, or null (primitive). */
export function selectActiveScheduledTaskId(state: ScheduledStore): string | null {
  return state.activeScheduledTaskId
}

/** The selected task record, or null when nothing is selected or the id is
 *  not in the loaded list. Returns a DIRECT reference out of the index —
 *  no allocation in the selector. */
export function selectActiveScheduledTask(state: ScheduledStore): ScheduledTaskInfo | null {
  if (state.activeScheduledTaskId === null) return null
  return state.taskById[state.activeScheduledTaskId] ?? null
}

// --- Custom hooks (granular selectors) ---

/** The loaded task list. */
export function useScheduledTasks(): ScheduledTaskInfo[] {
  return useScheduledStore(selectScheduledTasks)
}

/** True while a task-list fetch is in flight. */
export function useScheduledLoading(): boolean {
  return useScheduledStore(selectScheduledLoading)
}

/** The last task-list RPC error (null when clean). */
export function useScheduledError(): string | null {
  return useScheduledStore(selectScheduledError)
}

/** The selected task id (null when nothing is selected). */
export function useActiveScheduledTaskId(): string | null {
  return useScheduledStore(selectActiveScheduledTaskId)
}

/** The selected task record, or null. A direct reference out of the index —
 *  stable for an unchanged selection. */
export function useActiveScheduledTask(): ScheduledTaskInfo | null {
  return useScheduledStore(selectActiveScheduledTask)
}

/** One task's run ledger (empty before the first fetch). The selector
 *  returns the stored array or the stable EMPTY_RUNS reference — never a
 *  fresh allocation. */
export function useScheduledTaskRuns(taskId: string): ScheduledRunInfo[] {
  return useScheduledStore((s) => s.runsByTaskId[taskId] ?? EMPTY_RUNS)
}

/** True while one task's run-ledger fetch is in flight (primitive). */
export function useScheduledTaskRunsLoading(taskId: string): boolean {
  return useScheduledStore((s) => s.runsLoadingByTaskId[taskId] === true)
}

export function useScheduledTaskRunsError(taskId: string): string | null {
  return useScheduledStore((s) => s.runsErrorByTaskId[taskId] ?? null)
}

// --- Backend sync (module-level; the store reducer stays pure) ---

/** Ticket of the last-STARTED task-list fetch. A fetch applies its payload
 *  only while it is still the newest one, so a slow fetch for a project the
 *  user has already switched away from — or one still in flight when the
 *  store was reset — can never clobber the newer state (last-write-wins by
 *  initiation order). */
let latestTasksFetch = 0

// Symbols cannot be reused when the same task id is fetched after a reset.
const runsFetchTickets = new Map<string, symbol>()

export function invalidatePendingFetches(): void {
  latestTasksFetch += 1
  runsFetchTickets.clear()
}

/**
 * Fetch and apply the task list for a project. Never throws. Returns `true`
 * when the fetched payload was actually APPLIED, `false` when it failed or
 * was superseded by a newer fetch / a `reset()` — so a caller can tell an
 * applied refresh from a dropped one. On failure the previous list is kept
 * and the session lists offer a retry.
 */
export async function fetchScheduledTasks(projectId: string): Promise<boolean> {
  const ticket = ++latestTasksFetch
  useScheduledStore.getState().setLoading(true)
  try {
    const tasks = await getScheduledTasks(projectId)
    // A superseded fetch (a newer load started, or the store was reset, while
    // this one was in flight) is dropped wholesale; it must neither apply
    // stale data nor clear the spinner the newest fetch still owns.
    if (ticket !== latestTasksFetch) return false
    useScheduledStore.getState().applyTasks(projectId, tasks)
    return true
  } catch (err) {
    if (ticket !== latestTasksFetch) return false
    useScheduledStore
      .getState()
      .setError(loadError(err, 'Failed to load scheduled tasks'))
    return false
  }
}

/** Returns false on failure or invalidation. The panel retains cached rows on failure. */
export async function fetchScheduledTaskRuns(taskId: string): Promise<boolean> {
  const store = useScheduledStore.getState()
  if (store.taskById[taskId] === undefined) return false
  const ticket = Symbol()
  runsFetchTickets.set(taskId, ticket)
  store.setRunsLoading(taskId, true)

  // Pruning a task removes its loading entry, even if its id later reappears.
  const current = () => runsFetchTickets.get(taskId) === ticket &&
    useScheduledStore.getState().runsLoadingByTaskId[taskId] === true
  try {
    const runs = await listScheduledTaskRuns(taskId)
    if (!current()) return false
    store.applyRuns(taskId, runs)
    return true
  } catch (err) {
    if (!current()) return false
    store.setRunsError(taskId, loadError(err, 'Failed to load scheduled task runs'))
    return false
  } finally {
    if (runsFetchTickets.get(taskId) === ticket) runsFetchTickets.delete(taskId)
  }
}

// --- Event sync (mounted ONCE at the App root) ---

/** Coalesce a burst of `scheduled:changed` events into one refetch. */
const DEBOUNCE_MS = 50

/**
 * Side-effect-only hook that keeps the task list in sync with the backend.
 *
 * Fetches the ACTIVE project's task list on mount / project switch — the
 * No Project pseudo-project INCLUDED (a CHAT task is authored and listed
 * like any other; the GetScheduledTasks RPC accepts the pseudo-project id)
 * — and refetches after every `scheduled:changed` event (every mutating
 * RPC and every engine-side firing emits it; 50ms debounce, mirroring
 * usePapersEvents). The event has no payload — the backend scopes nothing,
 * so the refresh always targets the ACTIVE project: an event for a project
 * the user just left must not trigger a fetch that supersedes the new
 * project's load.
 *
 * Run ledgers are NOT refetched here: they load on demand when a task's
 * detail view opens (fetchScheduledTaskRuns) — the summaries embedded in
 * the task list keep the cards fresh.
 */
export function useScheduledTasksSync(): void {
  const activeProjectId = useProjectStore((s) => s.activeProjectId)

  const debounceRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  // The debounced callback fires on a timer, so it must see the LATEST
  // project rather than the closure captured when the effect ran.
  const activeRef = useRef(activeProjectId)
  useEffect(() => {
    activeRef.current = activeProjectId
  })

  // Stable refresh: (re)load the task list for the ACTIVE project (null =
  // nothing active yet: the store stays cleared for the App's startup
  // window before the project restore lands).
  const refresh = useCallback(async () => {
    const projectId = activeRef.current
    if (projectId === null) {
      useScheduledStore.getState().reset()
      return
    }
    await fetchScheduledTasks(projectId)
  }, [])

  // --- Initial load + reload on project switch ---
  useEffect(() => {
    void refresh()
  }, [refresh, activeProjectId])

  // --- Subscribe to scheduled:changed (debounced) ---
  useEffect(() => {
    const debouncedRefresh = () => {
      if (debounceRef.current !== null) clearTimeout(debounceRef.current)
      debounceRef.current = setTimeout(() => {
        debounceRef.current = null
        void refresh()
      }, DEBOUNCE_MS)
    }

    const unsubscribe = onGlobalEvent('scheduled:changed', () => {
      debouncedRefresh()
    })

    return () => {
      unsubscribe()
      if (debounceRef.current !== null) {
        clearTimeout(debounceRef.current)
        debounceRef.current = null
      }
    }
  }, [refresh])
}

// --- Cross-store wiring (module-level, mirroring specsStore) ---

// A project switch clears the loaded tasks, run ledgers and the selection —
// scheduled-task data never crosses projects. (The sync hook's refresh
// handles loading the destination project's list; this subscription
// guarantees the clear even for switches the hook cannot observe.)
useProjectStore.subscribe((current, previous) => {
  if (current.activeProjectId !== previous.activeProjectId) {
    useScheduledStore.getState().reset()
  }
})

// Mutual exclusion, session → task direction: selecting a session clears
// the scheduled-task selection. Only a NON-NULL session id clears — a
// session deselecting (id → null, e.g. the active session's removal or a
// task-detail open calling setActiveSessionId(null)) leaves the task
// selection alone, or the two directions would fight each other.
useSessionStore.subscribe((current, previous) => {
  if (
    current.activeSessionId !== previous.activeSessionId &&
    current.activeSessionId !== null
  ) {
    useScheduledStore.getState().clearActiveScheduledTask()
  }
})
