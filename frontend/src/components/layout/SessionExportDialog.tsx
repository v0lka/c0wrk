import { useEffect, useState } from 'react'
import { Loader2 } from 'lucide-react'
import {
  Dialog, DialogContent, DialogHeader, DialogTitle, DialogDescription, DialogFooter,
} from '@/components/ui/dialog'
import { Button } from '@/components/ui/button'
import { exportSession, defaultExportOptions, type SessionExportOptions } from '@/api/sessionTransfer'

interface ExportFieldSpec {
  key: keyof SessionExportOptions
  label: string
  hint: string
}

// The optional snapshot parts (ADR-140 Decision 1 + the v1.1 subtree
// mirrors). The fork-parity core (messages, tasks + children, work dirs,
// review) always exports and is not a checkbox.
const EXPORT_FIELDS: ExportFieldSpec[] = [
  { key: 'include_images', label: 'Images', hint: 'Attachment, agent-read and step images stored with the session' },
  { key: 'include_terminal', label: 'Terminal history', hint: 'Saved terminal commands' },
  { key: 'include_bookmarks', label: 'Bookmarks', hint: 'Pinned chat events' },
  { key: 'include_suggestions', label: 'Prompt suggestions', hint: 'Generated follow-up prompts' },
  { key: 'include_dumps', label: 'LLM dumps', hint: 'DEBUG-mode request/response dumps — large, for debugging' },
  { key: 'include_temp', label: 'Temp files', hint: 'Session temp files — scratch state from tool runs' },
  { key: 'include_plans', label: 'Orchestrator plans', hint: 'Plan dumps written by the orchestrator' },
  { key: 'include_logs', label: 'Session log', hint: 'Session log — machine-local' },
]

// The workspace mirror is CHAT-only: only a No Project session has an
// isolated workspace, so the checkbox renders on the CHAT surface only
// (SessionList passes chatSurface; SessionSelector does not).
const WORKSPACE_FIELD: ExportFieldSpec = {
  key: 'include_workspace',
  label: 'Workspace files',
  hint: 'CHAT only — files the agent created in its isolated workspace',
}

interface SessionExportDialogProps {
  /** Exported session id; null closes/keeps the dialog closed. */
  sessionId: string | null
  sessionName: string
  onOpenChange: (open: boolean) => void
  /** True on the CHAT (No Project) surface: shows the workspace-files
   *  checkbox. CODE sessions have no isolated workspace to mirror. */
  chatSurface?: boolean
}

/**
 * Options dialog for "Export session": the fork-parity core always travels,
 * the optional parts are checkboxes (images, orchestrator plans and — on the
 * CHAT surface — the isolated workspace on by default). Confirm runs the
 * native save dialog + archive write; cancel of the native dialog closes
 * quietly, a backend failure keeps the dialog open with the error.
 */
export function SessionExportDialog({ sessionId, sessionName, onOpenChange, chatSurface = false }: SessionExportDialogProps) {
  const [options, setOptions] = useState<SessionExportOptions>(defaultExportOptions)
  const [submitting, setSubmitting] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const [exportedTo, setExportedTo] = useState<string | null>(null)

  const fields = chatSurface ? [...EXPORT_FIELDS, WORKSPACE_FIELD] : EXPORT_FIELDS

  const open = sessionId !== null

  useEffect(() => {
    if (open) {
      // The workspace option only exists on the CHAT surface; off the CHAT
      // surface the (hidden) flag stays false so the archive never requests
      // a workspace mirror.
      setOptions(chatSurface ? defaultExportOptions : { ...defaultExportOptions, include_workspace: false })
      setError(null)
      setExportedTo(null)
    }
  }, [open, sessionId, chatSurface])

  const handleClose = (o: boolean) => {
    if (submitting) return
    onOpenChange(o)
  }

  const handleExport = async () => {
    if (!sessionId || submitting) return
    setSubmitting(true)
    setError(null)
    try {
      const path = await exportSession(sessionId, options)
      if (path === null) {
        // Native save dialog cancelled — nothing happened, close quietly.
        onOpenChange(false)
        return
      }
      setExportedTo(path)
    } catch (err) {
      setError(err instanceof Error ? err.message : String(err))
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <Dialog open={open} onOpenChange={handleClose}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>Export session</DialogTitle>
          <DialogDescription>
            {exportedTo
              ? `Archive written. Messages, tasks and review always travel; the selected optional parts were included for “${sessionName}”.`
              : `Snapshot of “${sessionName}” as a .zip archive: messages, tasks, blackboard state and review always travel.`}
          </DialogDescription>
        </DialogHeader>

        {exportedTo ? (
          <p className="break-all rounded-md bg-muted/50 p-2 font-mono text-xs text-foreground">{exportedTo}</p>
        ) : (
          <div className="space-y-2 rounded-md border border-border p-3">
            {fields.map(({ key, label, hint }) => (
              <label key={key} className="flex cursor-pointer items-center gap-2.5 select-none">
                <input
                  type="checkbox"
                  checked={options[key]}
                  disabled={submitting}
                  onChange={() => setOptions((prev) => ({ ...prev, [key]: !prev[key] }))}
                  className="size-4 rounded border-border accent-primary"
                />
                <div className="flex flex-col">
                  <span className="text-sm text-foreground">{label}</span>
                  <span className="text-xs text-muted-foreground">{hint}</span>
                </div>
              </label>
            ))}
          </div>
        )}

        {error && (
          <p role="alert" className="text-xs text-destructive">
            {error}
          </p>
        )}

        <DialogFooter>
          {exportedTo ? (
            <Button onClick={() => onOpenChange(false)}>Close</Button>
          ) : (
            <>
              <Button variant="ghost" onClick={() => onOpenChange(false)} disabled={submitting}>
                Cancel
              </Button>
              <Button onClick={handleExport} disabled={submitting}>
                {submitting && <Loader2 className="mr-1 size-3 animate-spin" aria-hidden="true" />}
                Export…
              </Button>
            </>
          )}
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
