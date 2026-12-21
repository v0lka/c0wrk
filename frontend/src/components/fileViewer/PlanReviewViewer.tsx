import { useEffect, useMemo, useRef, useState } from 'react'
import { MessageSquare } from 'lucide-react'
import { Button } from '@/components/ui/button'
import { Markdown } from '@/lib/markdownConfig'
import { planMarkdownSections } from '@/lib/planParser'
import { useNotesForPlanCard, usePlanNotesStore } from '@/stores/planNotesStore'
import { getUiZoomFactor } from '@/stores/uiScaleStore'
import { PlanNoteCard } from './PlanNoteCard'

interface SelectionAnchor {
  stepId: string
  quote: string
  left: number
  top: number
  above: boolean
}

export function PlanReviewViewer({ content, path }: { content: string; path: string }) {
  const paneRef = useRef<HTMLDivElement>(null)
  const documentRef = useRef<HTMLDivElement>(null)
  const [selection, setSelection] = useState<SelectionAnchor | null>(null)
  const [draft, setDraft] = useState<SelectionAnchor | null>(null)
  const [text, setText] = useState('')
  const [editingNote, setEditingNote] = useState<string | null>(null)
  const sections = useMemo(() => planMarkdownSections(content), [content])
  const notes = useNotesForPlanCard(path)

  useEffect(() => {
    if (draft) return

    const updateSelection = () => {
      const native = window.getSelection()
      const pane = paneRef.current
      const markdown = documentRef.current
      if (!pane || !markdown || !native?.rangeCount || native.isCollapsed) {
        setSelection(null)
        return
      }

      const range = native.getRangeAt(0)
      const sectionOf = (node: Node) =>
        (node instanceof Element ? node : node.parentElement)?.closest<HTMLElement>('[data-plan-step]')
      const start = sectionOf(range.startContainer)
      const end = sectionOf(range.endContainer)
      if (!start || !end || !markdown.contains(start) || !markdown.contains(end)) {
        setSelection(null)
        return
      }

      const bounds = pane.getBoundingClientRect()
      const scrollBounds = markdown.getBoundingClientRect()
      const lines = range.getClientRects()
      const zoom = getUiZoomFactor()
      const line = Array.from(lines).reverse().find((rect) =>
        rect.bottom > scrollBounds.top && rect.top < scrollBounds.bottom,
      )
      if (!line) {
        setSelection(null)
        return
      }

      const above = line.bottom + 44 * zoom > bounds.bottom
      const left = Math.min(
        Math.max(8, (line.left - bounds.left) / zoom),
        Math.max(8, bounds.width / zoom - 112),
      )
      const top = ((above ? line.top : line.bottom) - bounds.top) / zoom + (above ? -6 : 6)
      const quote = (start === end ? native.toString() :
        Array.from(markdown.querySelectorAll<HTMLElement>('[data-plan-step]'))
          .filter((section) => range.intersectsNode(section))
          .map((section) => {
            const fragment = document.createRange()
            fragment.selectNodeContents(section)
            if (section === start) fragment.setStart(range.startContainer, range.startOffset)
            if (section === end) fragment.setEnd(range.endContainer, range.endOffset)
            return fragment.toString().trim()
          })
          .filter(Boolean).join('\n')).trim()
      setSelection(quote ? { stepId: start.dataset.planStep ?? '', quote, left, top, above } : null)
    }

    document.addEventListener('selectionchange', updateSelection)
    window.addEventListener('resize', updateSelection)
    return () => {
      document.removeEventListener('selectionchange', updateSelection)
      window.removeEventListener('resize', updateSelection)
    }
  }, [draft])

  const closeDraft = () => {
    setDraft(null)
    setText('')
    setSelection(null)
  }

  const save = () => {
    if (!draft || !text.trim()) return
    const store = usePlanNotesStore.getState()
    store.setPlanPath(path)
    store.addNote({ stepId: draft.stepId, field: 'whole_step', quote: draft.quote, text: text.trim() })
    closeDraft()
  }

  const renderNote = (note: (typeof notes)[number]) => (
    <div key={note.id} className="mt-3">
      <PlanNoteCard
        note={note}
        path={path}
        showStep={!sections.some((section) => section.stepId === note.stepId)}
        editing={note.id === editingNote}
        editLocked={notes.some((candidate) => candidate.id === editingNote)}
        onEdit={(editing) => setEditingNote(editing ? note.id : null)}
      />
    </div>
  )

  return (
    <div ref={paneRef} className="relative flex min-h-0 min-w-0 flex-1 flex-col">
      <div
        ref={documentRef}
        className="min-h-0 flex-1 overflow-auto custom-scrollbar"
        onScroll={() => setSelection(null)}
      >
        <div className="mx-auto max-w-3xl px-5 py-6 sm:px-8">
          {sections.map(({ stepId, markdown }, index) => (
            <section key={index} className="mb-8 last:mb-0">
              <div data-plan-step={stepId}>
                <Markdown content={markdown} baseFilePath={path} className="prose-base select-text wrap-anywhere" />
              </div>
              {notes.filter((note) => note.stepId === stepId).map(renderNote)}
            </section>
          ))}
          {notes.filter((note) => !sections.some((section) => section.stepId === note.stepId)).map(renderNote)}
        </div>
      </div>
      {selection && !draft && (
        <Button
          size="sm"
          variant="outline"
          title="Comment on the selected text"
          className="absolute z-10 shadow-md"
          style={{
            left: selection.left,
            top: selection.top,
            transform: selection.above ? 'translateY(-100%)' : undefined,
          }}
          onMouseDown={(event) => event.preventDefault()}
          onClick={() => {
            setDraft(selection)
            window.getSelection()?.removeAllRanges()
          }}
        >
          <MessageSquare aria-hidden="true" />
          Comment
        </Button>
      )}
      {draft && (
        <form
          aria-label="New comment"
          className="absolute inset-x-3 bottom-3 z-10 mx-auto max-w-lg space-y-2 rounded-lg border border-border bg-popover p-3 text-popover-foreground shadow-lg"
          onSubmit={(event) => { event.preventDefault(); save() }}
          onKeyDown={(event) => {
            if (event.key === 'Escape') {
              event.stopPropagation()
              closeDraft()
            }
          }}
        >
          <blockquote className="line-clamp-2 border-l-2 border-primary/50 pl-2 text-sm text-muted-foreground wrap-anywhere" title={draft.quote}>
            {draft.quote}
          </blockquote>
          <textarea
            aria-label="Comment text"
            placeholder="Write a comment…"
            autoFocus
            rows={3}
            value={text}
            onChange={(event) => setText(event.target.value)}
            className="w-full resize-y rounded-md border border-border bg-background p-2 text-sm"
          />
          <div className="flex justify-end gap-2">
            <Button type="button" size="sm" variant="ghost" title="Discard this comment" onClick={closeDraft}>Cancel</Button>
            <Button type="submit" size="sm" title="Save this comment" disabled={!text.trim()}>Save comment</Button>
          </div>
        </form>
      )}
    </div>
  )
}
