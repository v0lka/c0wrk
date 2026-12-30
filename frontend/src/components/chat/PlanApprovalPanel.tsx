import React from 'react'
import { Button } from '@/components/ui/button'
import { Check, X, MessageSquare, ExternalLink, AlertTriangle, FileText } from 'lucide-react'
import { emitChecked } from '@/api/runtime'
import { PlanNoteCard } from '@/components/fileViewer/PlanNoteCard'
import { assemblePlanFeedback, stepOrderOf } from '@/lib/planFeedback'
import { notesOrdered, planNotesForPath, usePlanNotes, usePlanNotesStore } from '@/stores/planNotesStore'
import { usePlanFeedbackDraftStore } from '@/stores/planFeedbackDraftStore'
import type { DisplayItem } from '@/types/messages'
import { getPlanReviewResolution } from '@/types/messages'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useFileViewerStore } from '@/stores/fileViewerStore'
import { Markdown } from '@/lib/markdownConfig'
import { itemKeyOf } from '@/lib/chatSearch'
import { useMarkdownSearchHighlight } from './SearchHighlightContext'
import { FieldMarkedText } from './SearchMarkText'

interface PlanApprovalPanelProps {
  item: Extract<DisplayItem, { kind: 'plan_review' }>
}

// Memoized like its sibling blocks exposed to the assistant-chunk render
// cadence (ThoughtBlock / ToolCard): ChatArea re-renders on every streaming
// chunk, and the plan markdown below is expensive to re-parse (remark +
// rehype-sanitize + ReactMarkdown on a multi-KB plan). `item` identity is
// stable (displayItems are memoized on messages), so React.memo fully
// suppresses those re-renders.
export const PlanApprovalPanel = React.memo(function PlanApprovalPanel({ item }: PlanApprovalPanelProps) {
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const requestId = item.message.metadata?.request_id as string | undefined
  const planPath = item.message.metadata?.plan_path as string | undefined
  const error = item.message.metadata?.error as string | undefined
  // Undefined while the Request Changes form is closed.
  const draft = usePlanFeedbackDraftStore((s) => (requestId ? s.drafts.get(requestId) : undefined))
  const feedback = draft ?? ''
  const { notes, editor } = usePlanNotes(planPath)
  // Chat search: the plan body is the 'content' corpus field of this item.
  const contentHighlight = useMarkdownSearchHighlight(itemKeyOf(item), 'content')

  const decision = getPlanReviewResolution(item.message.metadata)

  if (decision === 'approve') {
    return (
      <div className="rounded-md border border-success/30 bg-success/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Check className="h-3.5 w-3.5 shrink-0 text-success" />
          <span>Plan Review</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Plan approved</p>
      </div>
    )
  }
  if (decision === 'request_changes') {
    return (
      <div className="rounded-md border border-info/30 bg-info/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <MessageSquare className="h-3.5 w-3.5 shrink-0 text-info" />
          <span>Plan Review</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Changes requested</p>
      </div>
    )
  }
  if (decision === 'abandon') {
    return (
      <div className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <X className="h-3.5 w-3.5 shrink-0 text-destructive" />
          <span>Plan Review</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Plan abandoned</p>
      </div>
    )
  }
  // Resolved without a recorded decision — stale prompt reconciled on reload.
  if (item.message.metadata?.resolved === true) {
    return (
      <div className="rounded-md border border-border bg-background/50 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <FileText className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span>Plan Review</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Dismissed</p>
      </div>
    )
  }

  if (!requestId || !sessionId) return null

  const resolve = (d: 'approve' | 'request_changes' | 'abandon', fb = '') => {
    const sent = emitChecked('plan_approval_response', {
      request_id: requestId,
      decision: d,
      feedback: fb,
    })
    if (sent) {
      useChatStore.getState().updateMessage(sessionId, item.message.id, {
        metadata: { ...item.message.metadata, error: undefined, resolved: true, decision: d },
      })
      usePlanNotesStore.getState().clearForPlan(planPath)
      usePlanFeedbackDraftStore.getState().clearDraft(requestId)
    } else {
      useChatStore.getState().updateMessage(sessionId, item.message.id, {
        metadata: { ...item.message.metadata, error: 'Failed to send approval response' },
      })
    }
  }

  const { setDraft, clearDraft } = usePlanFeedbackDraftStore.getState()

  const canSend = !editor && (feedback.trim().length > 0 || notes.length > 0)

  const sendFeedback = (): void => {
    const current = planNotesForPath(usePlanNotesStore.getState(), planPath)
    if (current.editor || (!feedback.trim() && !current.notes.length)) return
    resolve('request_changes', assemblePlanFeedback(item.message.content, current.notes, feedback))
  }

  const openInViewer = () => {
    if (!planPath) return
    useFileViewerStore.getState().openFile(planPath)
    useFileViewerStore.getState().setFileContent(planPath, item.message.content, 'markdown')
  }

  const errorNotice = error && (
    <div role="alert" className="rounded-md border border-destructive/30 bg-destructive/10 p-2">
      <p className="text-xs text-destructive"><FieldMarkedText itemKey={itemKeyOf(item)} fieldId="error" text={error} /></p>
    </div>
  )

  if (draft !== undefined) {
    return (
      <div className="rounded-md border border-info/30 bg-info/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <MessageSquare className="h-3.5 w-3.5 shrink-0 text-info" />
          <span>Plan Review</span>
        </div>
        <div className="mt-1.5 space-y-1.5">
          {errorNotice}
          <p className="text-xs text-muted-foreground/60">Describe what needs to change:</p>
          <textarea
            className="w-full rounded-md border border-border bg-background p-2 text-xs resize-none custom-scrollbar"
            rows={3}
            value={feedback}
            onChange={(e) => setDraft(requestId, e.target.value)}
            onKeyDown={(e) => {
              // Match the chat input: Enter sends, Shift+Enter inserts a newline.
              if (e.key === 'Enter' && !e.shiftKey) {
                e.preventDefault()
                sendFeedback()
              }
            }}
            placeholder="Your feedback for the plan..."
          />
          {planPath && notes.length > 0 && (
            <section aria-label="Comments to send" className="space-y-2">
              <p className="text-xs font-medium">Comments to send ({notes.length})</p>
              {notesOrdered(notes, stepOrderOf(item.message.content)).map((note) => (
                <PlanNoteCard
                  key={note.id}
                  path={planPath}
                  note={note}
                  showStep
                />
              ))}
            </section>
          )}
          <div className="flex gap-2 justify-end">
            <Button variant="ghost" size="sm" onClick={() => clearDraft(requestId)} title="Discard feedback and return to the plan">Cancel</Button>
            <Button size="sm" onClick={sendFeedback} disabled={!canSend} title="Send the feedback to the Conductor">Send Feedback</Button>
          </div>
        </div>
      </div>
    )
  }

  return (
    <div className="rounded-md border border-info/30 bg-info/5 px-3 py-2">
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <FileText className="h-3.5 w-3.5 shrink-0 text-info" />
        <span>Plan Review</span>
      </div>
      <div className="mt-1.5 space-y-1.5">
        {errorNotice}
        {item.message.content && (
          <div className="max-h-48 overflow-y-auto custom-scrollbar rounded-md border border-border bg-background p-2">
            <Markdown content={item.message.content} compact searchHighlight={contentHighlight} />
          </div>
        )}
        <div className="flex items-center gap-1.5 text-xs text-muted-foreground">
          <AlertTriangle className="h-3 w-3 shrink-0 text-info" />
          <span>The Conductor has published a plan for your approval.</span>
          {planPath && (
            <Button variant="ghost" size="sm" onClick={openInViewer} className="text-xs h-6 px-1.5" title="Open the plan file in the file viewer">
              <ExternalLink className="size-3 mr-1" /> Open in viewer
            </Button>
          )}
        </div>
        <div className="flex gap-2 pt-0.5">
          <Button variant="default" size="sm" onClick={() => resolve('approve')} title="Approve the plan and let execution start">
            <Check className="size-3.5 mr-1" /> Approve
          </Button>
          <Button variant="outline" size="sm" onClick={() => setDraft(requestId, '')} title="Send changes back to the Conductor">
            <MessageSquare className="size-3.5 mr-1" /> Request Changes
          </Button>
          <Button variant="ghost" size="sm" onClick={() => resolve('abandon')} title="Abandon the plan without executing it">
            <X className="size-3.5 mr-1" /> Abandon
          </Button>
        </div>
      </div>
    </div>
  )
})
