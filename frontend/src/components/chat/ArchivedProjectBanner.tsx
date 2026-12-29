// ArchivedProjectBanner replaces the message input while the ACTIVE project
// is archived (the project-level sibling of ArchivedBanner).
//
// An archived project is read-only (ADR-169 D5): sends into any of its
// sessions refuse with the backend's typed error, so the input shell is
// hidden and this banner surfaces the state. The one-click restore runs the
// shared project-unarchive gesture (the backend ArchiveProject toggle): the
// flag flip, the store delta, and — because archiving the active project
// cleared the backend's active marker — the idempotent reconcile switch
// that re-establishes it plus the gesture's own guaranteed session-list
// re-read that repopulates the sidebar.
//
// Styled per the design system (warning color via Tailwind `text-warning`
// tokens), matching the session banner; the leading icon is the Archive box
// (the state), the button's is ArchiveRestore (the gesture).

import { useCallback, useState } from 'react'
import { Archive, ArchiveRestore, Loader2 } from 'lucide-react'
import { useProjectStore } from '@/stores/projectStore'
import { useProjectArchiveActions } from '@/hooks/useProjectArchiveActions'

export function ArchivedProjectBanner(): React.JSX.Element {
  // The banner renders only while the ACTIVE project is archived (ChatArea's
  // gate), so the name always resolves for a real project. A primitive
  // selector — no object allocation (zoom-safety and reference stability
  // rules both hold; strings compare by value).
  const projectName = useProjectStore(
    (s) => s.projects?.find((p) => p.id === s.activeProjectId)?.name ?? null,
  )
  const { unarchive } = useProjectArchiveActions()
  const [restoring, setRestoring] = useState(false)

  const handleUnarchive = useCallback(async () => {
    const id = useProjectStore.getState().activeProjectId
    if (!id || restoring) return
    setRestoring(true)
    try {
      // The gesture owns the failure surface (runtime_error toast) — a
      // failed restore keeps the banner up and stays retryable.
      await unarchive(id)
    } finally {
      setRestoring(false)
    }
  }, [unarchive, restoring])

  return (
    <div className="flex items-center gap-2 px-3 py-2 shrink-0 border-t border-x border-warning/30 bg-warning/5">
      <Archive className="size-4 shrink-0 text-warning" />
      <span className="text-xs text-warning flex-1 min-w-0">
        {projectName
          ? `Project "${projectName}" is archived — restore it to send messages.`
          : 'This project is archived — restore it to send messages.'}
      </span>
      <button
        type="button"
        onClick={handleUnarchive}
        disabled={restoring}
        className="inline-flex items-center gap-1 rounded-md px-2 py-1 text-xs font-medium text-warning border border-warning/40 hover:bg-warning/10 active:bg-warning/20 disabled:opacity-50 shrink-0"
        title="Restore this project from the archive"
      >
        {restoring ? (
          <Loader2 className="size-3 animate-spin" />
        ) : (
          <ArchiveRestore className="size-3" />
        )}
        Restore
      </button>
    </div>
  )
}
