import { create } from 'zustand'
import { persist } from 'zustand/middleware'
import { getSpecsStatus, setActiveSDD } from '@/api/specs'
import { createKeyedWriteQueue } from '@/lib/keyedWriteQueue'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useSddStore } from '@/stores/sddStore'
import type { SpecsStatus } from '@/types/models'

type ProjectSnapshot = ReturnType<typeof useProjectStore.getState>
type SessionSnapshot = ReturnType<typeof useSessionStore.getState>

function checkoutPath(project: ProjectSnapshot, projectId: string | null) {
  return project.projects?.find((p) => p.id === projectId)?.workspace_path ?? ''
}

// Frontend invalidation identity only; the RPC resolves the actual path (specs/domains/specs.md).
function workspaceKey(projectId: string | null, checkout: string, session: SessionSnapshot): string {
  const row = session.sessions?.find((s) => s.id === session.activeSessionId && s.project_id === projectId)
  const binding = row?.workspace_binding
  return binding?.kind === 'managed_worktree'
    ? JSON.stringify([checkout, binding.workspace_path || null, binding.workspace_path ? null : binding.worktree_name])
    : JSON.stringify([checkout])
}

export function useSpecsWorkspaceKey(projectId: string | null): string {
  const checkout = useProjectStore((s) => checkoutPath(s, projectId))
  return useSessionStore((s) => workspaceKey(projectId, checkout, s))
}

export function isSpecsContextCurrent(projectId: string | null, sessionId: string | null, key: string): boolean {
  const project = useProjectStore.getState()
  const session = useSessionStore.getState()
  return project.activeProjectId === projectId && session.activeSessionId === sessionId &&
    workspaceKey(projectId, checkoutPath(project, projectId), session) === key
}

// --- State types ---

interface SpecsState {
  /** Framework-aware SDD status of the active project: the detected
   *  frameworks, the active one, and its parsed tree, findings and declared
   *  actions. Null until loaded; `present=false` is a valid neutral state (no
   *  framework detected, or the sidebar gate is off), not an absence of
   *  data. */
  status: SpecsStatus | null
  /** True while a status fetch is in flight. */
  isLoading: boolean
  /** Last error from a status fetch or a framework switch; null when clean.
   *  The previous status (if any) stays rendered alongside an error banner. */
  error: string | null
  /** Context captured at fetch start (specs/domains/specs.md). */
  projectId: string | null
  sessionId: string | null
  workspaceKey: string | null
  /** Monotonic sequence stamped on every fetchStatus START. A response
   *  applies only while the store's counter still equals the ticket
   *  captured at its start — last-write-wins by initiation order, so an
   *  older fetch that resolves after a newer one never overwrites it (the
   *  researchStore graphSyncSeq contract). A framework switch rides this
   *  same ticket: its re-parse starts a newer flight, so a status fetched
   *  BEFORE the switch can never land after it. */
  fetchSeq: number
  /** The SIDEBAR tree's expanded nodes, keyed by projectId and then by the
   *  tree node id (the node's workspace-relative path) — true = expanded. An
   *  absent key is collapsed: the whole tree starts collapsed. Keyed per
   *  project because the parse (and the node ids) belong to one project's
   *  tree; a foreign project must never inherit another project's expansion.
   *  The whole map is the store's ONLY persisted slice (zustand persist): the
   *  panel unmounts on every tab switch, and localStorage is the only state
   *  that survives an app restart. */
  treeExpandedNodes: Record<string, Record<string, boolean>>
}

interface SpecsActions {
  /** Fetch and stamp a Specs parse; retain previous data only for a same-context
   *  refresh (specs/domains/specs.md). */
  fetchStatus: (projectId: string) => Promise<void>
  /** Switch the active SDD framework: persist the selection (SetActiveSDD,
   *  per project, survives restart) and re-parse through fetchStatus. The
   *  SELECTOR's optimistic state lives in sddStore (the chosen framework is
   *  shown at once) while the PREVIOUS tree stays rendered until the new
   *  parse lands — fetchStatus keeps a same-context status, and
   *  its LWW ticket drops any status that was already in flight. A failed
   *  persist reverts the optimistic selection and surfaces the message. */
  selectFramework: (id: string) => Promise<void>
  /** Set/clear the panel's error banner directly. The quick-actions
   *  dispatch path uses it to surface a failed skill send (the research
   *  store's setError contract — send() rethrows only when the auto-created
   *  session fails, the splash race). */
  setError: (error: string | null) => void
  /** Expand/collapse one SIDEBAR tree node for the ACTIVE project (keyed by
   *  node id). A no-op without an active project — there is nothing to key
   *  the expansion on. */
  toggleTreeNode: (nodeId: string) => void
  /** Clear everything (e.g. tests, or a future project-switch hook). The
   *  framework projection in sddStore is cleared with it: both describe the
   *  same parse. */
  reset: () => void
}

export type SpecsStore = SpecsState & SpecsActions

// --- Initial state (used by both create and reset) ---

const initialState: SpecsState = {
  status: null,
  isLoading: false,
  error: null,
  projectId: null,
  sessionId: null,
  workspaceKey: null,
  fetchSeq: 0,
  treeExpandedNodes: {},
}

// Serialize setters, not the follow-up parses (specs/domains/specs.md).
const frameworkWrites = createKeyedWriteQueue()

// --- Store ---
//
// The persist middleware carries exactly ONE slice — `treeExpandedNodes`
// (the sidebar tree's per-project expansion; the panel unmounts on every
// tab switch and localStorage is what survives a restart). Everything else
// (the parse and the fetch bookkeeping) is session state: a persisted
// parse would go stale.

export const useSpecsStore = create<SpecsStore>()(
  persist(
    (set, get) => ({
  ...initialState,

  fetchStatus: async (projectId) => {
    const session = useSessionStore.getState()
    const sessionId = session.activeSessionId
    const key = workspaceKey(projectId, checkoutPath(useProjectStore.getState(), projectId), session)
    const seq = get().fetchSeq + 1
    const isCurrent = () => get().fetchSeq === seq
    set((s) => ({
      fetchSeq: seq,
      isLoading: true,
      error: null,
      status: s.projectId === projectId && s.sessionId === sessionId && s.workspaceKey === key ? s.status : null,
      projectId,
      sessionId,
      workspaceKey: key,
    }))
    try {
      if (!isCurrent()) return
      const status = await getSpecsStatus(projectId, sessionId ?? '')
      if (!isCurrent()) return
      set({ status, projectId, sessionId, isLoading: false, error: null })
      // One RPC, two consumers: the framework context (tab-strip visibility,
      // the selector's confirmed selection) follows every successful parse.
      if (isCurrent()) useSddStore.getState().applyStatus(projectId, status)
    } catch (err) {
      if (!isCurrent()) return
      set({
        isLoading: false,
        error: err instanceof Error ? err.message : String(err),
      })
    }
  },

  selectFramework: async (id) => {
    const projectId = useProjectStore.getState().activeProjectId
    if (projectId === null) return
    const session = useSessionStore.getState()
    const sessionId = session.activeSessionId
    const key = workspaceKey(projectId, checkoutPath(useProjectStore.getState(), projectId), session)
    const seq = useSddStore.getState().beginSwitch(id)
    const isCurrent = () =>
      isSpecsContextCurrent(projectId, sessionId, key) && useSddStore.getState().switchSeq === seq

    try {
      const saved = await frameworkWrites.enqueue(projectId, async () => {
        if (!isCurrent()) return false
        await setActiveSDD(projectId, sessionId ?? '', id)
        return true
      })
      if (!saved) return
    } catch (err) {
      if (!isCurrent()) return
      const message = err instanceof Error ? err.message : String(err)
      useSddStore.getState().failSwitch(seq, message)
      if (isCurrent()) set({ error: message })
      return
    }
    // A successful save updates the project preference even after a session switch.
    if (useProjectStore.getState().activeProjectId !== projectId) return
    await get().fetchStatus(projectId)
    if (isCurrent()) useSddStore.getState().endSwitch(seq)
  },

  setError: (error) => set({ error }),

  toggleTreeNode: (nodeId) => {
    // Keyed on the ACTIVE project at toggle time — the expansion belongs to
    // the project whose tree is rendered, so a foreign project never picks
    // up another project's expanded set.
    const projectId = useProjectStore.getState().activeProjectId
    if (projectId === null) return
    set((s) => ({
      treeExpandedNodes: {
        ...s.treeExpandedNodes,
        [projectId]: {
          ...s.treeExpandedNodes[projectId],
          // Absent key = collapsed, so first toggle expands.
          [nodeId]: !(s.treeExpandedNodes[projectId]?.[nodeId] ?? false),
        },
      },
    }))
  },

  reset: () => {
    set((s) => ({ ...initialState, fetchSeq: s.fetchSeq + 1 }))
    useSddStore.getState().reset()
  },
    }),
    {
      name: 'c0wrk-specs-view',
      version: 1,
      // Bump version and implement migration when adding/removing/renaming
      // persisted fields.
      migrate: (persistedState, _version) => persistedState,
      partialize: (state) => ({ treeExpandedNodes: state.treeExpandedNodes }),
    },
  ),
)

// Invalidate outstanding requests before the new context fetches (including A → B → A).
function clearActiveContext() {
  useSddStore.getState().invalidateSwitch()
  useSpecsStore.setState((s) => ({
    ...initialState,
    treeExpandedNodes: s.treeExpandedNodes,
    fetchSeq: s.fetchSeq + 1,
  }))
}

useProjectStore.subscribe((current, previous) => {
  if (current.activeProjectId !== previous.activeProjectId ||
    checkoutPath(current, current.activeProjectId) !== checkoutPath(previous, previous.activeProjectId)) {
    clearActiveContext()
  }
})
useSessionStore.subscribe((current, previous) => {
  const project = useProjectStore.getState()
  const id = project.activeProjectId
  const checkout = checkoutPath(project, id)
  if (current.activeSessionId !== previous.activeSessionId ||
    workspaceKey(id, checkout, current) !== workspaceKey(id, checkout, previous)) {
    clearActiveContext()
  }
})
