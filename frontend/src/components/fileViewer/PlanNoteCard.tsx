import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { usePlanNotesStore, type PlanNote } from '@/stores/planNotesStore'

export function PlanNoteCard({ note, path, editing, editLocked, onEdit, showStep }: {
  note: PlanNote
  path: string
  editing: boolean
  editLocked: boolean
  onEdit: (editing: boolean) => void
  showStep?: boolean
}) {
  const [text, setText] = useState(note.text)
  const store = usePlanNotesStore.getState

  return (
    <div data-plan-note={note.id} className="rounded-md border border-border bg-muted/30 p-2.5 text-xs">
      {showStep && <p className="mb-1 font-medium wrap-anywhere">{note.stepId || 'Plan'}</p>}
      {note.quote && (
        <blockquote className="mb-2 whitespace-pre-wrap border-l-2 border-primary/50 pl-2 text-muted-foreground wrap-anywhere">
          {note.quote}
        </blockquote>
      )}
      {editing ? (
        <form
          onSubmit={(event) => {
            event.preventDefault()
            if (!text.trim()) return
            store().updateNote(path, note.id, text)
            onEdit(false)
          }}
          onKeyDown={(event) => {
            if (event.key === 'Escape') {
              event.stopPropagation()
              onEdit(false)
            }
          }}
        >
          <textarea
            aria-label="Edit comment text"
            autoFocus
            rows={3}
            value={text}
            onChange={(event) => setText(event.target.value)}
            className="mb-2 w-full resize-y rounded-md border border-border bg-background p-2"
          />
          <div className="flex justify-end gap-1">
            <Button type="button" size="sm" variant="ghost" title="Discard comment edits" onClick={() => onEdit(false)}>Cancel</Button>
            <Button type="submit" size="sm" title="Save comment edits" disabled={!text.trim()}>Save changes</Button>
          </div>
        </form>
      ) : (
        <>
          <p className="whitespace-pre-wrap wrap-anywhere">{note.text}</p>
          <div className="flex justify-end gap-1">
            <Button type="button" size="sm" variant="ghost" title="Edit comment" disabled={editLocked} onClick={() => {
              setText(note.text)
              onEdit(true)
            }}>Edit</Button>
            <Button type="button" size="sm" variant="ghost" title="Delete comment" aria-label="Delete comment" onClick={() => {
              if (store().planPath === path) store().removeNote(note.id)
            }}>Delete</Button>
          </div>
        </>
      )}
    </div>
  )
}
