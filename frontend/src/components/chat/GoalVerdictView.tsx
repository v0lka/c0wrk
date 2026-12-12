import { useId, useState } from 'react'
import { CheckCircle2, ChevronRight } from 'lucide-react'
import { FileLink } from './toolCards/shared/FileLink'
import { SearchMarkText } from './SearchMarkText'
import type { GoalEvidence } from '@/types/events'
import { cn } from '@/lib/utils'

interface GoalVerdictViewProps {
  verdict: string
  reason?: string
  /** Inline chat-search highlight token for the reason paragraph; null or
   *  omitted renders plain text (panel surfaces pass no token). */
  reasonHighlight?: string | null
  evidence?: readonly GoalEvidence[]
  attempt?: number
  verified?: boolean
}

function verdictStyle(verdict: string): { label: string; tone: string } {
  switch (verdict) {
    case 'met': return { label: 'Met', tone: 'text-success border-success/40 bg-success/10' }
    case 'not_met': return { label: 'Not met', tone: 'text-destructive border-destructive/40 bg-destructive/10' }
    case 'blocked': return { label: 'Blocked', tone: 'text-warning border-warning/40 bg-warning/10' }
    case 'partial': return { label: 'Partial', tone: 'text-warning border-warning/40 bg-warning/10' }
    default: {
      const label = verdict.replace(/_/g, ' ')
      return { label: label.charAt(0).toUpperCase() + label.slice(1), tone: 'text-muted-foreground border-border bg-background/50' }
    }
  }
}

export function GoalVerdictView({ verdict, reason, reasonHighlight, evidence, attempt, verified }: GoalVerdictViewProps) {
  const { label, tone } = verdictStyle(verdict)
  const [expanded, setExpanded] = useState(false)
  const evidenceId = useId()

  return (
    <div className="mt-1.5 min-w-0 max-w-[72ch] space-y-2">
      <div className="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span className={cn('inline-flex min-w-0 items-center gap-1 rounded border px-1.5 py-0.5 text-xs font-medium', tone)}>
          <span className="wrap-anywhere">{label}</span>
          {verified ? <CheckCircle2 className="size-3 shrink-0" role="img" aria-label="verified" /> : null}
        </span>
        {attempt !== undefined ? <span className="text-xs text-muted-foreground">attempt {attempt}</span> : null}
      </div>
      {reason ? (
        <p className="whitespace-pre-wrap wrap-anywhere text-sm leading-relaxed text-foreground">
          <SearchMarkText text={reason} token={reasonHighlight} />
        </p>
      ) : null}
      {evidence && evidence.length > 0 ? (
        <div>
          <button
            type="button"
            aria-expanded={expanded}
            aria-controls={evidenceId}
            onClick={() => setExpanded((open) => !open)}
            onKeyDown={(event) => {
              if (event.key !== 'Enter' && event.key !== ' ') return
              event.preventDefault()
              if (!event.repeat) event.currentTarget.click()
            }}
            className="inline-flex cursor-pointer items-center gap-1 rounded-sm text-xs font-medium text-muted-foreground hover:text-foreground focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-ring"
          >
            <ChevronRight className={cn('size-3 shrink-0', expanded && 'rotate-90')} aria-hidden="true" />
            Evidence ({evidence.length})
          </button>
          <ul id={evidenceId} hidden={!expanded} className="mt-2 space-y-2 border-l border-border pl-3">
            {evidence.map((ev, i) => (
              <li key={`${ev.type}-${ev.ref}-${i}`} className="space-y-0.5 text-xs leading-relaxed">
                {ev.summary ? <p className="whitespace-pre-wrap wrap-anywhere text-foreground">{ev.summary}</p> : null}
                {ev.type === 'file' ? (
                  <FileLink path={ev.ref} label={ev.ref} className="block whitespace-pre-wrap wrap-anywhere" />
                ) : (
                  <code className="block whitespace-pre-wrap wrap-anywhere font-mono text-info">{ev.ref}</code>
                )}
              </li>
            ))}
          </ul>
        </div>
      ) : null}
    </div>
  )
}
