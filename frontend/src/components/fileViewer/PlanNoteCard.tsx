import { useEffect, useState } from 'react'
import { Button } from '@/components/ui/button'
import { usePlanNotes, usePlanNotesStore, type PlanNote } from '@/stores/planNotesStore'

export function PlanNoteCard({ note, path, showStep }: {
  note: PlanNote
  path: string
  showStep?: boolean
}) {
  const [text, setText] = useState(note.text)
  const [owner] = useState(() => Symbol())
  const { editor } = usePlanNotes(path)
  const editing = editor === owner
  const store = usePlanNotesStore.getState
  const endEdit = () => store().endEdit(path, owner)

  useEffect(() => () => store().endEdit(path, owner), [path, owner, store])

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
            endEdit()
          }}
          onKeyDown={(event) => {
            if (event.key === 'Escape') {
              event.stopPropagation()
              endEdit()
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
            <Button type="button" size="sm" variant="ghost" title="Discard comment edits" onClick={endEdit}>Cancel</Button>
            <Button type="submit" size="sm" title="Save comment edits" disabled={!text.trim()}>Save changes</Button>
          </div>
        </form>
      ) : (
        <>
          <p className="whitespace-pre-wrap wrap-anywhere">{note.text}</p>
          <div className="flex justify-end gap-1">
            <Button type="button" size="sm" variant="ghost" title="Edit comment" disabled={editor !== undefined} onClick={() => {
              setText(note.text)
              store().beginEdit(path, owner)
            }}>Edit</Button>
            <Button type="button" size="sm" variant="ghost" title="Delete comment" aria-label="Delete comment" disabled={editor !== undefined} onClick={() => store().removeNote(path, note.id)}>Delete</Button>
          </div>
        </>
      )}
    </div>
  )
}
