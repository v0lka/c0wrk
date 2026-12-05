// The SPECS panel: a view over specsStore.
//
// Nothing here knows a specification layout. The panel renders the ACTIVE
// framework's declared model: its view SECTIONS (each `tree` section as a
// nested node tree, each `findings`/`checks` section as the findings list), its
// declared ACTIONS (the quick-actions row, the per-node gestures, the findings
// gesture), and its own labels. Detection decides whether the surface exists at
// all; the framework selector decides which tree is parsed.
//
// Reads open in the file viewer; every mutating gesture dispatches a DECLARED
// skill. The panel never writes to the tree itself.

import { useCallback, useEffect, useMemo } from 'react'
import { AlertCircle, Info } from 'lucide-react'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { isSpecsContextCurrent, useSpecsStore, useSpecsWorkspaceKey } from '@/stores/specsStore'
import { useSddStore } from '@/stores/sddStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { SpecsHeader } from './SpecsHeader'
import { SpecsQuickActions } from './SpecsQuickActions'
import { SpecsEmptyState } from './SpecsEmptyState'
import { SpecsSectionTree } from './SpecsSectionTree'
import { SpecsFindings } from './SpecsFindings'
import { joinWorkspacePath } from './specsPaths'
import {
  dispatchableAction,
  findingsFixAction,
  findingsFixDispatch,
  type SpecsDispatch,
} from './specsActions'
import { useSpecsDispatch } from './useSpecsDispatch'
import type { SDDFinding, SDDView, SpecsStatus } from '@/types/models'

/** One implicit tree section for a framework that declares NO views: the
 *  forest's root nodes, in model order. Module-level so the prop stays
 *  referentially stable across renders. */
const IMPLICIT_TREE_SECTION: SDDView = {
  id: 'all',
  label: 'Specification tree',
  kind: 'tree',
  nodes: [],
}

/** Fetches on tab activation and manual refresh; WorkspacePanel owns event
 *  invalidation (specs/domains/specs.md). */
export function SpecsPanel() {
  const projectId = useProjectStore((s) => s.activeProjectId)
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const workspaceKey = useSpecsWorkspaceKey(projectId)
  const status = useSpecsStore((s) =>
    projectId !== null && s.projectId === projectId && s.sessionId === sessionId && s.workspaceKey === workspaceKey
      ? s.status
      : null,
  )
  const selectableFrameworks = useMemo(() => {
    if (status === null) return []
    const ids = new Set(status.selectable_ids)
    return status.detected.filter((fw) => ids.has(fw.id))
  }, [status])
  const isLoading = useSpecsStore((s) => s.isLoading)
  const error = useSpecsStore((s) => s.error)
  const fetchStatus = useSpecsStore((s) => s.fetchStatus)
  const selectFramework = useSpecsStore((s) => s.selectFramework)
  // This project's persisted tree expansion plus the store toggle: the tree
  // call sites get BOTH (the sidebar panel's contract — expansion survives
  // tab switches through the persisted slice).
  const treeExpanded = useSpecsStore((s) =>
    projectId !== null ? s.treeExpandedNodes[projectId] : undefined,
  )
  const toggleTreeNode = useSpecsStore((s) => s.toggleTreeNode)
  // Framework context (sddStore): the OPTIMISTIC selection the selector shows
  // while a switch re-parses, and whether that switch is still in flight. Only
  // primitives are selected, so the selectors stay referentially stable.
  const sddProjectId = useSddStore((s) => s.projectId)
  const sddActiveId = useSddStore((s) => s.activeId)
  const switching = useSddStore((s) => s.switching)
  const dispatch = useSpecsDispatch()
  const isCurrent = useCallback(
    () => isSpecsContextCurrent(projectId, sessionId, workspaceKey),
    [projectId, sessionId, workspaceKey],
  )
  // Old handlers can still run before React commits the new context.
  const hasCurrentStatus = useCallback(
    () => status !== null && isCurrent() && useSpecsStore.getState().status === status,
    [isCurrent, status],
  )
  const onDispatch = useCallback((action: SpecsDispatch, newSession: boolean) => {
    if (hasCurrentStatus()) dispatch(action, newSession)
  }, [dispatch, hasCurrentStatus])

  const onRefresh = useCallback(() => {
    if (projectId !== null && isCurrent()) void fetchStatus(projectId)
  }, [projectId, fetchStatus, isCurrent])
  useEffect(onRefresh, [onRefresh])

  const openModelPath = useCallback((modelPath: string) => {
    if (!status || !hasCurrentStatus()) return
    const viewer = useFileViewerStore.getState()
    viewer.setCollapsed(false)
    viewer.openFile(joinWorkspacePath(status.workspace, modelPath))
  }, [hasCurrentStatus, status])

  const onFixFindings = useCallback((newSession: boolean) => {
    if (!status || !hasCurrentStatus()) return
    const action = findingsFixDispatch(findingsFixAction(status.actions), status.findings)
    if (action !== null) onDispatch(action, newSession)
  }, [hasCurrentStatus, onDispatch, status])

  const onSelectFramework = useCallback((id: string) => {
    if (hasCurrentStatus()) void selectFramework(id)
  }, [hasCurrentStatus, selectFramework])

  // Defensive No-Project neutral render (the tab never mounts there).
  if (projectId === null) return null

  // The declared findings-fix gesture (or null): the ONE declaration the
  // badge, the per-finding chips and the click gate below all read, so no
  // surface can look live while the dispatch refuses it.
  const fixAction = status !== null ? findingsFixAction(status.actions) : null

  return (
    <div className="flex h-full min-h-0 flex-col" data-testid="specs-panel">
      {error !== null && (
        <div className="flex items-center gap-1.5 border-b border-destructive/20 bg-destructive/10 px-3 py-1.5 text-xs text-destructive">
          <AlertCircle className="size-3.5 shrink-0" />
          <span className="truncate" data-testid="specs-error">
            {error}
          </span>
          {status === null && (
            <button type="button" className="ml-auto shrink-0 underline" onClick={onRefresh} disabled={isLoading}>
              Retry
            </button>
          )}
        </div>
      )}

      {status === null ? (
        <div className="p-3 text-xs text-muted-foreground">
          {isLoading ? 'Loading specs…' : 'No specs data.'}
        </div>
      ) : (
        <>
          {/* The header renders in BOTH branches: the badge stays visible
              (inert without a declared findings-fix action) even when the body
              swaps, so the affordance never teleports in and out. */}
          <SpecsHeader
            status={status}
            frameworks={selectableFrameworks}
            activeId={sddProjectId === projectId ? sddActiveId : (status.active_id ?? '')}
            onSelectFramework={onSelectFramework}
            switching={switching}
            fixAction={fixAction}
            onFixFindings={dispatchableAction(fixAction) ? onFixFindings : undefined}
            onRefresh={onRefresh}
            isLoading={isLoading}
          />
          {status.present ? (
            <>
              <SpecsQuickActions actions={status.actions} onDispatch={onDispatch} />
              {status.warnings.length > 0 && (
                <div
                  data-testid="specs-warnings"
                  title={status.warnings.join('\n')}
                  className="flex items-center gap-1.5 border-b border-border bg-secondary/30 px-2 py-1 text-xs text-muted-foreground"
                >
                  <Info className="size-3 shrink-0" />
                  <span className="min-w-0 truncate">{status.warnings[0]}</span>
                  {status.warnings.length > 1 && (
                    <span className="shrink-0">+{status.warnings.length - 1}</span>
                  )}
                </div>
              )}
              <div className="custom-scrollbar flex min-h-0 flex-1 flex-col gap-2 overflow-auto px-1.5 py-1.5">
                {selectableFrameworks.length === 0 ? (
                  <div className="p-3 text-xs text-muted-foreground">
                    No installed specification framework matches this workspace.
                  </div>
                ) : status.tree_present && status.documents.length > 0 ? (
                  <PanelSections
                    status={status}
                    onOpen={openModelPath}
                    onDispatch={onDispatch}
                    expandedNodes={treeExpanded}
                    onToggleNode={toggleTreeNode}
                  />
                ) : (
                  // Two different empty states share one surface: the tree is
                  // ABSENT (no declared root on disk) or it is PRESENT but
                  // holds no documents yet. Both name the root and offer the
                  // bootstrap gesture; the sections would render nothing at
                  // all in the second case, leaving a healthy-looking panel
                  // with an empty body.
                  <SpecsEmptyState
                    status={status}
                    onDispatch={onDispatch}
                    reason={status.tree_present ? 'empty-tree' : 'absent'}
                  />
                )}
              </div>
            </>
          ) : (
            // Defensive: the tab strip hides the surface without a detected
            // framework, so this branch only renders for a stale payload.
            <div className="p-3 text-xs text-muted-foreground">
              No specification framework detected in this workspace.
            </div>
          )}
        </>
      )}
    </div>
  )
}

/** The declared view sections, in declaration order: `tree` sections render
 *  the node forest, `findings`/`checks` sections the failed checks. A framework
 *  that declares NO views falls back to one implicit tree over the forest's
 *  roots plus a findings section — the model is always renderable, and a
 *  framework document that forgot its views still shows its tree.
 *
 *  The parse model does not carry a finding→section membership (a finding
 *  names a file, not the declared section that failed), so every non-tree
 *  section would render the SAME full list — a framework declaring both
 *  `findings` and `checks` showed one card twice under two headings. The
 *  list renders ONCE, under the FIRST declared non-tree section; any further
 *  non-tree section renders nothing (it has no list of its own to show, and
 *  an empty section renders no header at all). */
function PanelSections({
  status,
  onOpen,
  onDispatch,
  expandedNodes,
  onToggleNode,
}: {
  status: SpecsStatus
  onOpen: (modelPath: string) => void
  onDispatch: (pending: SpecsDispatch, newSession: boolean) => void
  expandedNodes?: Record<string, boolean>
  onToggleNode?: (id: string) => void
}) {
  const fixAction = findingsFixAction(status.actions)
  const firstFindingsView = status.views.findIndex((view) => view.kind !== 'tree')
  const sectionFindings = (view: SDDView): SDDFinding[] =>
    status.views.indexOf(view) === firstFindingsView ? status.findings : []
  if (status.views.length === 0) {
    const implicit: SDDView = {
      ...IMPLICIT_TREE_SECTION,
      nodes: status.nodes.filter((node) => (node.parent ?? '') === '').map((node) => node.id),
    }
    return (
      <>
        <SpecsSectionTree
          section={implicit}
          nodes={status.nodes}
          documents={status.documents}
          actions={status.actions}
          expandedNodes={expandedNodes}
          onToggleNode={onToggleNode}
          onOpenDocument={onOpen}
          onDispatch={onDispatch}
        />
        {status.findings.length > 0 && (
          <SpecsFindings
            section={{ ...implicit, id: 'findings', label: 'Findings', kind: 'findings' }}
            findings={status.findings}
            fixAction={fixAction}
            onOpen={onOpen}
            onDispatch={onDispatch}
          />
        )}
      </>
    )
  }
  return (
    <>
      {status.views.map((view) =>
        view.kind === 'tree' ? (
          <SpecsSectionTree
            key={view.id}
            section={view}
            nodes={status.nodes}
            documents={status.documents}
            actions={status.actions}
            expandedNodes={expandedNodes}
            onToggleNode={onToggleNode}
            memberPaths={view.paths !== undefined ? new Set(view.paths) : undefined}
            onOpenDocument={onOpen}
            onDispatch={onDispatch}
          />
        ) : (
          <SpecsFindings
            key={view.id}
            section={view}
            findings={sectionFindings(view)}
            fixAction={fixAction}
            onOpen={onOpen}
            onDispatch={onDispatch}
          />
        ),
      )}
    </>
  )
}
