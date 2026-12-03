import { useCallback, useEffect, useMemo, useState } from 'react'
import { Loader2 } from 'lucide-react'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { useProjectStore } from '@/stores/projectStore'
import { createProject } from '@/api/projects'
import {
  inspectSessionArchive, importSessionArchive, pickSessionArchive,
  type SessionArchiveInspect,
} from '@/api/sessionTransfer'

interface SessionImportDialogProps {
  open: boolean
  /** Project preselected from the caller's surface (e.g. the project row the
   *  import was invoked on); the archive's source-name match still wins when
   *  it matches an existing project. */
  prefillProjectId?: string | null
  /** Which create-project choice the prefill implies; false keeps the picker
   *  on "match by name" even with a prefill. */
  prefillAsNew?: boolean
  /** Fixed import target owned by the caller (CHAT passes the No Project
   *  id): the project-selection step — picker and inline-create —
   *  disappears and the import lands in this project directly. Omit on CODE
   *  surfaces to keep the choose-or-create flow. */
  fixedProjectId?: string | null
  onOpenChange: (open: boolean) => void
  /** Called after a successful import so the surface can switch to the
   *  imported session. Fires before the dialog closes — with warnings the
   *  dialog stays open (done phase) until the user dismisses it, so the
   *  backend's aggregated warnings stay visible. */
  onImported: (sessionId: string, projectId: string) => void
}

/** The dialog phase right after the archive was picked. */
const NEW_PROJECT_CHOICE = '__new_project__'

/**
 * Import flow: pick a .zip archive (native dialog) → inspect summary →
 * choose the target project (the project whose NAME matches the archive's
 * source project is preselected; a new project can be created inline with
 * the name prefilled from the archive) → import. Fresh session/task ids are
 * minted by the backend; on success the caller switches to the new session.
 */
export function SessionImportDialog({ open, prefillProjectId, prefillAsNew = false, fixedProjectId, onOpenChange, onImported }: SessionImportDialogProps) {
  const projects = useProjectStore((s) => s.projects)
  const addProject = useProjectStore((s) => s.addProject)
  const realProjects = useMemo(() => projects?.filter((p) => !p.is_no_project) ?? [], [projects])

  const [phase, setPhase] = useState<'picking' | 'review' | 'importing' | 'done'>('picking')
  const [archivePath, setArchivePath] = useState<string | null>(null)
  const [inspect, setInspect] = useState<SessionArchiveInspect | null>(null)
  const [targetId, setTargetId] = useState<string>(NEW_PROJECT_CHOICE)
  const [newProjectName, setNewProjectName] = useState('')
  // Project created by a previous import attempt — reused on retry so a
  // failed import cannot stack up empty same-named projects.
  const [createdProjectId, setCreatedProjectId] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [warnings, setWarnings] = useState<string[]>([])

  // Normalized fixed target — an empty string counts as "no fixed target".
  const fixedTarget = fixedProjectId || null

  // Preselect the project whose NAME matches the archive's source project;
  // no match → the new-project choice with the source name prefilled. A
  // caller prefill applies only when there is no name match. Skipped once a
  // retry owns an already-created target project.
  useEffect(() => {
    if (!open || !inspect || createdProjectId || fixedTarget != null) return
    const matched = realProjects.find((p) => p.name === inspect.source_project_name)
    if (matched) {
      setTargetId(matched.id)
      setNewProjectName(inspect.source_project_name)
    } else if (prefillAsNew && prefillProjectId) {
      setTargetId(prefillProjectId)
      setNewProjectName(inspect.source_project_name)
    } else {
      setTargetId(NEW_PROJECT_CHOICE)
      setNewProjectName(inspect.source_project_name)
    }
  }, [open, inspect, realProjects, prefillProjectId, prefillAsNew, createdProjectId, fixedTarget])

  const reset = useCallback(() => {
    setPhase('picking')
    setArchivePath(null)
    setInspect(null)
    setTargetId(NEW_PROJECT_CHOICE)
    setNewProjectName('')
    setCreatedProjectId(null)
    setError(null)
    setWarnings([])
  }, [])

  const handleClose = (o: boolean) => {
    if (phase === 'importing') return
    onOpenChange(o)
    if (!o) reset()
  }

  const pickArchive = useCallback(async () => {
    setError(null)
    setPhase('picking')
    try {
      const path = await pickSessionArchive()
      if (path === null) {
        onOpenChange(false)
        return
      }
      const summary = await inspectSessionArchive(path)
      setArchivePath(path)
      setInspect(summary)
      setPhase('review')
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    }
  }, [onOpenChange])

  // The open transition triggers the native pick immediately.
  useEffect(() => {
    if (open && phase === 'picking' && !archivePath && !inspect && !error) {
      void pickArchive()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open])

  const handleImport = async () => {
    if (!archivePath || !inspect || phase !== 'review') return
    if (fixedTarget == null && targetId === NEW_PROJECT_CHOICE && !newProjectName.trim()) return
    setPhase('importing')
    setError(null)
    try {
      // A caller-fixed target (e.g. CHAT's No Project) bypasses the
      // choose-or-create step entirely.
      let projectId = fixedTarget ?? targetId
      if (projectId === NEW_PROJECT_CHOICE) {
        if (createdProjectId) {
          projectId = createdProjectId
        } else {
          const created = await createProject(newProjectName.trim(), '')
          addProject(created)
          setCreatedProjectId(created.id)
          setTargetId(created.id)
          projectId = created.id
        }
      }
      const result = await importSessionArchive(archivePath, projectId)
      // Switch to the imported session first (the caller's callback), then
      // either close quietly or hold the dialog open in the done phase so
      // the backend's aggregated warnings stay visible — setWarnings alone
      // is dead state once the dialog unmounts.
      onImported(result.session_id, projectId)
      const importWarnings = result.warnings ?? []
      if (importWarnings.length > 0) {
        setWarnings(importWarnings)
        setPhase('done')
      } else {
        onOpenChange(false)
        reset()
      }
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
      setPhase('review')
    }
  }

  const targetIsNew = targetId === NEW_PROJECT_CHOICE

  return (
    <Dialog open={open} onOpenChange={handleClose}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Import session</DialogTitle>
          <DialogDescription>
            {phase === 'done'
              ? 'The session was imported as a new copy.'
              : inspect
                ? fixedTarget != null
                  ? 'The session is imported as a new copy — the original stays in the archive.'
                  : 'Choose the project the imported session lands in. The session is imported as a new copy — the original stays in the archive.'
                : 'Pick a c0wrk session archive (.zip).'}
          </DialogDescription>
        </DialogHeader>

        {error && <p className="text-xs text-destructive">{error}</p>}

        {phase === 'done' ? (
          <div className="space-y-3">
            <p className="text-sm text-foreground">Imported successfully.</p>
            {warnings.length > 0 && (
              <div className="space-y-1 rounded-md border border-warning/40 bg-warning/10 p-2">
                {warnings.map((w, i) => (
                  <p key={i} className="text-xs text-warning">{w}</p>
                ))}
              </div>
            )}
          </div>
        ) : inspect ? (
          <div className="space-y-3">
            <div className="rounded-md border border-border p-2 text-sm">
              <div className="flex justify-between gap-2">
                <span className="truncate font-medium text-foreground">{inspect.session_name}</span>
                <span className="shrink-0 text-xs text-muted-foreground">{inspect.source_project_name || 'No project'}</span>
              </div>
              <div className="mt-1 flex flex-wrap gap-x-3 gap-y-0.5 text-xs text-muted-foreground">
                <span>{inspect.counts['messages'] ?? 0} messages</span>
                <span>{inspect.counts['tasks'] ?? 0} tasks</span>
                {inspect.model && <span>{inspect.model}</span>}
              </div>
            </div>

            {fixedTarget == null && (
              <div className="space-y-1">
                <label htmlFor="session-import-target" className="text-sm font-medium text-foreground">
                  Target project
                </label>
                <select
                  id="session-import-target"
                  value={targetId}
                  onChange={(e) => setTargetId(e.target.value)}
                  disabled={phase === 'importing'}
                  className="h-8 w-full rounded-md border border-border bg-transparent px-2 text-sm"
                >
                  {realProjects.map((p) => (
                    <option key={p.id} value={p.id}>
                      {p.name}
                      {p.name === inspect.source_project_name ? ' (matches archive)' : ''}
                    </option>
                  ))}
                  <option value={NEW_PROJECT_CHOICE}>Create new project…</option>
                </select>
              </div>
            )}

            {fixedTarget == null && targetIsNew && (
              <div className="space-y-1">
                <label htmlFor="session-import-new-name" className="text-sm font-medium text-foreground">
                  New project name
                </label>
                <Input
                  id="session-import-new-name"
                  value={newProjectName}
                  onChange={(e) => setNewProjectName(e.target.value)}
                  disabled={phase === 'importing'}
                  placeholder={inspect.source_project_name || 'Project name'}
                />
              </div>
            )}

            {warnings.length > 0 && (
              <div className="space-y-1 rounded-md border border-warning/40 bg-warning/10 p-2">
                {warnings.map((w, i) => (
                  <p key={i} className="text-xs text-warning">{w}</p>
                ))}
              </div>
            )}
          </div>
        ) : error ? (
          <div className="px-2 py-4">
            <Button variant="outline" onClick={() => void pickArchive()}>
              Choose another file…
            </Button>
          </div>
        ) : (
          <div className="flex items-center gap-2 px-2 py-4 text-sm text-muted-foreground">
            <Loader2 className="size-3 animate-spin" aria-hidden="true" />
            Waiting for the archive picker…
          </div>
        )}

        <DialogFooter>
          {phase === 'done' ? (
            <Button onClick={() => handleClose(false)}>Close</Button>
          ) : (
            <>
              <Button variant="ghost" onClick={() => handleClose(false)} disabled={phase === 'importing'}>
                Cancel
              </Button>
              <Button onClick={handleImport} disabled={!inspect || phase !== 'review' || (fixedTarget == null && targetIsNew && !newProjectName.trim())}>
                {phase === 'importing' && <Loader2 className="mr-1 size-3 animate-spin" aria-hidden="true" />}
                Import
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
