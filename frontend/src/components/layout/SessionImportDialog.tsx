import { useCallback, useEffect, useMemo, useRef, useState } from 'react'
import { Loader2 } from 'lucide-react'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { NO_PROJECT_ID } from '@/types/models'
import { useProjectStore } from '@/stores/projectStore'
import { createProject } from '@/api/projects'
import {
  inspectSessionArchive, importSessionArchive, pickSessionArchive,
  defaultExportOptions, type SessionArchiveInspect, type SessionExportOptions,
  type SessionRenamedFile,
} from '@/api/sessionTransfer'

interface ImportFieldSpec {
  key: keyof SessionExportOptions
  label: string
  /** Whether the archive actually carries this part (manifest-only signals:
   *  the inspect RPC stays manifest-only). Absent parts render no checkbox —
   *  there is nothing to select. */
  present: (inspect: SessionArchiveInspect) => boolean
  /** Row/file counter rendered from the manifest counts; undefined for parts
   *  whose archives carry no count (images/dumps predate the counters). */
  counter?: (inspect: SessionArchiveInspect) => string
}

// The optional parts offered as checkboxes in the review phase (ADR-143).
// Presence comes from the manifest alone: table rows from their counts,
// mirrored subtrees from their *_files counts, images/dumps from the export
// flags (older v1.0 manifests carry no per-subtree counts for them). The
// fork-parity core (messages, tasks + children, work dirs, review) is
// deliberately absent — it always imports and is not selectable.
const IMPORT_FIELDS: ImportFieldSpec[] = [
  { key: 'include_images', label: 'Images', present: (i) => i.options.include_images },
  { key: 'include_terminal', label: 'Terminal history', present: (i) => (i.counts['terminal'] ?? 0) > 0, counter: (i) => `${i.counts['terminal'] ?? 0} commands` },
  { key: 'include_bookmarks', label: 'Bookmarks', present: (i) => (i.counts['bookmarks'] ?? 0) > 0, counter: (i) => `${i.counts['bookmarks'] ?? 0}` },
  { key: 'include_suggestions', label: 'Prompt suggestions', present: (i) => (i.counts['suggestions'] ?? 0) > 0, counter: (i) => `${i.counts['suggestions'] ?? 0}` },
  { key: 'include_dumps', label: 'LLM dumps', present: (i) => i.options.include_dumps },
  { key: 'include_temp', label: 'Temp files', present: (i) => (i.counts['temp_files'] ?? 0) > 0, counter: (i) => `${i.counts['temp_files'] ?? 0} files` },
  { key: 'include_plans', label: 'Orchestrator plans', present: (i) => (i.counts['plans_files'] ?? 0) > 0, counter: (i) => `${i.counts['plans_files'] ?? 0} files` },
  { key: 'include_logs', label: 'Session log', present: (i) => (i.counts['logs_files'] ?? 0) > 0, counter: (i) => `${i.counts['logs_files'] ?? 0} files` },
]

// The workspace subtree is CHAT-only: it restores only into a No Project
// target, so the checkbox renders only when the effective import target is
// No Project AND the archive actually carries workspace files.
const WORKSPACE_FIELD: ImportFieldSpec = {
  key: 'include_workspace',
  label: 'Workspace files',
  present: (i) => (i.counts['workspace_files'] ?? 0) > 0,
  counter: (i) => `${i.counts['workspace_files'] ?? 0} files`,
}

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
  // The restore-side rename report (Windows-hostile archive names): held
  // beside the warnings so the done phase can render the summary and the
  // original → restored pairs — the renamed files are data the imported
  // session now references under names the archive does not carry.
  const [renamedFiles, setRenamedFiles] = useState<SessionRenamedFile[]>([])
  // Which optional parts the import carries. Initialized from the archive's
  // own pre-check state (the export-time selection) the moment it is
  // inspected; the user then unchecks what to skip. Re-initialized on every
  // newly picked archive.
  const [selection, setSelection] = useState<SessionExportOptions>(defaultExportOptions)

  // Normalized fixed target — an empty string counts as "no fixed target".
  const fixedTarget = fixedProjectId || null

  // Effective target of the pending import: the caller-fixed project or the
  // picker choice. The picker only lists real (CODE) projects, so No
  // Project is reachable exactly through a fixed CHAT target.
  const effectiveTarget = fixedTarget ?? targetId
  const workspaceApplicable = effectiveTarget === NO_PROJECT_ID

  // The checkbox block: the archive's optional parts ∩ the parts it actually
  // carries (∩ the target can accept). The workspace row appears only for a
  // No Project target.
  const selectionFields = useMemo(() => {
    if (!inspect) return []
    const fields = IMPORT_FIELDS.filter((f) => f.present(inspect))
    if (workspaceApplicable && WORKSPACE_FIELD.present(inspect)) {
      fields.push(WORKSPACE_FIELD)
    }
    return fields
  }, [inspect, workspaceApplicable])

  // Preselect the project whose NAME matches the archive's source project;
  // no match → the new-project choice with the source name prefilled. A
  // caller prefill applies only when there is no name match. Runs exactly
  // once per picked archive — a projects-list refresh while the dialog is
  // open must not override a target the user already changed. Skipped once
  // a retry owns an already-created target project.
  const prefilledForRef = useRef<SessionArchiveInspect | null>(null)
  useEffect(() => {
    if (!open || !inspect || createdProjectId || fixedTarget != null) return
    if (prefilledForRef.current === inspect) return
    prefilledForRef.current = inspect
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
    setRenamedFiles([])
    setSelection(defaultExportOptions)
    prefilledForRef.current = null
  }, [])

  // The native archive pick is genuinely in flight: no error yet. While it
  // lasts the dialog cannot close (see handleClose) and Cancel is disabled,
  // so the blocked state is visible instead of a dead button.
  const pickInFlight = phase === 'picking' && !error

  const handleClose = (o: boolean) => {
    // Closing while the native picker or the import is still in flight would
    // strand the awaited result: the late resolution would flip a closed
    // dialog into review, and the next open would skip the pick entirely
    // (the open effect only fires in a clean picking phase) — the same
    // contract the export dialog applies to its whole submit. The only exit
    // from an in-flight pick is cancelling it inside the native dialog; an
    // errored pick releases the dialog again.
    if (phase === 'importing' || pickInFlight) return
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
      // The archive's own pre-check state seeds the selection — the user
      // unchecks from there (reset on re-picking another archive).
      setSelection(summary.options)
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
      // The workspace checkbox renders only for a No Project target, but
      // the flag itself rides the payload verbatim on every target: a
      // workspace-carrying archive (a CHAT session's mirror) imported into
      // a real project restores nothing — there is no destination — but the
      // backend's "workspace entries skipped" warning fires and surfaces in
      // the done phase (ADR-143 §5), instead of the files vanishing
      // silently.
      const result = await importSessionArchive(archivePath, projectId, selection)
      // Switch to the imported session first (the caller's callback), then
      // either close quietly or hold the dialog open in the done phase so
      // the backend's aggregated warnings and the restore-side rename
      // report stay visible — setWarnings/setRenamedFiles alone are dead
      // state once the dialog unmounts.
      onImported(result.session_id, projectId)
      const importWarnings = result.warnings ?? []
      const importRenames = result.renamed_files ?? []
      if (importWarnings.length > 0 || importRenames.length > 0) {
        setWarnings(importWarnings)
        setRenamedFiles(importRenames)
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

        {error && (
          <p role="alert" className="text-xs text-destructive">
            {error}
          </p>
        )}

        {phase === 'done' ? (
          <div className="space-y-3">
            <p className="text-sm text-foreground">Imported successfully.</p>
            {renamedFiles.length > 0 && (
              <div className="space-y-1 rounded-md border border-warning/40 bg-warning/10 p-2" data-testid="import-renames">
                <p className="text-xs font-medium text-warning">
                  {renamedFiles.length === 1
                    ? '1 entry restored with renaming:'
                    : `${renamedFiles.length} entries restored with renaming:`}
                </p>
                {renamedFiles.map((r, i) => (
                  <p key={i} className="text-xs text-warning">
                    {r.original} → {r.restored} ({r.reason})
                  </p>
                ))}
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

            {inspect.warnings && inspect.warnings.length > 0 && (
              <div className="space-y-1 rounded-md border border-warning/40 bg-warning/10 p-2">
                {inspect.warnings.map((w, i) => (
                  <p key={i} className="text-xs text-warning">{w}</p>
                ))}
              </div>
            )}
            {(inspect.counts['work_dirs'] ?? 0) > 0 && (
              <p className="text-xs text-warning" data-testid="import-work-dirs-note">
                The archive carries {inspect.counts['work_dirs']} work{' '}
                {inspect.counts['work_dirs'] === 1 ? 'directory' : 'directories'} — they are
                not imported (the paths are machine-local and feed tool containment here);
                re-add the ones you need via Additional Work Directories.
              </p>
            )}

            {fixedTarget == null && (
              <div className="space-y-1">
                <label htmlFor="session-import-target" className="text-sm font-medium text-foreground">
                  Target project
                </label>
                <select
                  id="session-import-target"
                  value={targetId}
                  onChange={(e) => {
                    setTargetId(e.target.value)
                    // Switching back to "Create new project…" after a failed
                    // attempt abandons the created project's id (ADR-143 §6):
                    // the retry must honor the field's current name instead
                    // of silently reusing the stale project.
                    if (e.target.value === NEW_PROJECT_CHOICE) setCreatedProjectId(null)
                  }}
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

            {selectionFields.length > 0 && (
              <div className="space-y-2 rounded-md border border-border p-3" data-testid="import-selection">
                {selectionFields.map(({ key, label, counter }) => (
                  <label key={key} className="flex cursor-pointer items-center gap-2.5 select-none">
                    <input
                      type="checkbox"
                      checked={selection[key]}
                      disabled={phase === 'importing'}
                      onChange={() => setSelection((prev) => ({ ...prev, [key]: !prev[key] }))}
                      className="size-4 rounded border-border accent-primary"
                    />
                    <span className="text-sm text-foreground">{label}</span>
                    {counter && <span className="ml-auto text-xs text-muted-foreground">{counter(inspect)}</span>}
                  </label>
                ))}
                <p className="text-xs text-muted-foreground">
                  Uncheck parts to skip them — messages, tasks and review always import.
                </p>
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
              <Button variant="ghost" onClick={() => handleClose(false)} disabled={phase === 'importing' || pickInFlight}>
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
