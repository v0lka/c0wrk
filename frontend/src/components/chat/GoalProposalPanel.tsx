import { useState } from 'react'
import { Button } from '@/components/ui/button'
import { SegmentedControl } from '@/components/ui/segmented-control'
import { Check, X, Target, Terminal, RefreshCw } from 'lucide-react'
import { GoalVerdictView } from './GoalVerdictView'
import { goal } from '@/api'
import type { DisplayItem } from '@/types/messages'
import { isResolved } from '@/types/messages'
import { useChatStore } from '@/stores/chatStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useGoalStore, useActiveGoal } from '@/stores/goalStore'
import type { ActiveGoal } from '@/stores/goalStore'
import { logger } from '@/lib/logger'

// Stable message prefix of the backend's errNoPendingGoal sentinel
// (backend/frontend_api_goal.go): the goal RPC hit a request_id whose prompt
// is already dead (its abandonment was broadcast while the card sat
// unclicked) — settle the card stale instead of surfacing an error.
const ERR_NO_PENDING_GOAL = 'no pending goal'

interface GoalProposalPanelProps {
  item: Extract<DisplayItem, { kind: 'goal_proposal' }>
}

type Decision = 'approve' | 'cancel'

function GoalVerdictBody({ goal }: { goal: ActiveGoal }) {
  const verdict = goal.verdict
  if (!verdict) return null
  const verified = goal.verification === 'confirmed'
  // An empty verifier reason falls back, but an explicitly empty evidence list does not.
  const reason = verified ? (goal.verificationReason || goal.reason) : goal.reason
  const evidence = verified ? (goal.verificationEvidence ?? goal.evidence) : goal.evidence
  return <GoalVerdictView verdict={verdict} reason={reason} evidence={evidence} verified={verified} />
}

// --- Per-goal verification mode ---
//
// Mirrors core/goal VerificationMode constants. The derivation agent chooses a
// mode at propose_goal time and the user may override it at sign-off. The
// canonical values round-trip through the backend (GoalProposalPayload /
// ConfirmGoal) as plain strings.

/** Verify by executing the verify clause as a test/command (the default). */
const VERIFICATION_MODE_EXECUTABLE = 'executable'
/** Verify by re-deriving the goal from conversation state and comparing. */
const VERIFICATION_MODE_RE_DERIVATION = 're_derivation'
type VerificationMode = typeof VERIFICATION_MODE_EXECUTABLE | typeof VERIFICATION_MODE_RE_DERIVATION

/** Map a (possibly empty/absent) verification-mode string to a valid value,
 *  defaulting unknown/empty to 'executable' — matching goal.NormalizeVerificationMode
 *  so the panel never shows an invalid mode and never sends one. */
function normalizeVerificationMode(mode: string | undefined): VerificationMode {
  return mode === VERIFICATION_MODE_RE_DERIVATION
    ? VERIFICATION_MODE_RE_DERIVATION
    : VERIFICATION_MODE_EXECUTABLE
}

/**
 * Renders a pending goal proposal as an editable approval panel: two
 * pre-filled, EDITABLE textareas (the success condition + how it is verified)
 * plus Approve / Cancel. Approve sends the (possibly edited) values back via
 * goal.confirmGoal and optimistically marks the proposal resolved; Cancel calls
 * goal.cancelGoal and exits the goal loop.
 *
 * Mirrors PlanApprovalPanel's resolved-state rendering and optimistic-update
 * pattern so a confirmed/cancelled proposal collapses to a small settled card.
 */
export function GoalProposalPanel({ item }: GoalProposalPanelProps) {
  const sessionId = useSessionStore((s) => s.activeSessionId)
  const requestId = item.message.metadata?.request_id as string | undefined
  const decision = item.message.metadata?.decision as Decision | undefined
  const error = item.message.metadata?.error as string | undefined

  // The verify field is pre-filled with the proposed verify text (editable).
  const [condition, setCondition] = useState(item.condition)
  const [verify, setVerify] = useState(item.verify)
  // The verification mode is pre-filled from the derivation-chosen value and is
  // user-editable at sign-off (only the approve path sends it). Normalized so an
  // empty/unknown mode defaults to 'executable'.
  const [verificationMode, setVerificationMode] = useState<VerificationMode>(
    () => normalizeVerificationMode(item.verification_mode),
  )
  const [submitting, setSubmitting] = useState(false)

  // The committed goal snapshot — read so the approved (settled) card can
  // surface the verdict badge + reason + evidence as the goal progresses and
  // settles. `useActiveGoal` returns a direct store reference (stable across
  // renders unless the entry is replaced — AGENTS.md §2.7), so this does not
  // allocate inside the selector.
  const activeGoal = useActiveGoal(sessionId)

  // --- Resolved (settled) states ---

  if (decision === 'approve') {
    // When the goal has reached a verdict, surface the verdict badge + reason
    // + evidence (file evidence clickable); otherwise keep the plain
    // "Goal approved" placeholder.
    const hasVerdict = !!activeGoal?.verdict
    return (
      <div className="rounded-md border border-success/30 bg-success/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Check className="h-3.5 w-3.5 shrink-0 text-success" />
          <span>Goal</span>
        </div>
        {hasVerdict && activeGoal ? (
          <GoalVerdictBody goal={activeGoal} />
        ) : (
          <p className="mt-1.5 text-xs text-muted-foreground">Goal approved</p>
        )}
      </div>
    )
  }
  if (decision === 'cancel') {
    return (
      <div className="rounded-md border border-destructive/30 bg-destructive/5 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <X className="h-3.5 w-3.5 shrink-0 text-destructive" />
          <span>Goal</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Goal cancelled</p>
      </div>
    )
  }
  // Resolved without a recorded decision — stale prompt reconciled on reload.
  // NB: a legacy persisted proposal with decision='clarify' (needs_clarification
  // mode, removed) also lands here: it matches neither 'approve' nor 'cancel',
  // so the generic isResolved → 'Dismissed' branch renders it gracefully.
  if (isResolved(item.message.metadata)) {
    return (
      <div className="rounded-md border border-border bg-background/50 px-3 py-2">
        <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
          <Target className="h-3.5 w-3.5 shrink-0 text-muted-foreground" />
          <span>Goal</span>
        </div>
        <p className="mt-1.5 text-xs text-muted-foreground">Dismissed</p>
      </div>
    )
  }

  if (!requestId || !sessionId) return null

  const markResolved = (d: Decision, extra?: Record<string, unknown>) => {
    useChatStore.getState().updateMessage(sessionId, item.message.id, {
      metadata: { ...item.message.metadata, resolved: true, decision: d, ...(extra ?? {}) },
    })
    // Keep the goal store in sync so the active-goal panel doesn't keep a
    // stale pending proposal after the user has responded.
    useGoalStore.getState().clearPendingProposal(sessionId)
  }

  const onApprove = async (): Promise<void> => {
    setSubmitting(true)
    try {
      await goal.confirmGoal(sessionId, requestId, condition, verify, verificationMode)
      markResolved('approve', { condition, verify, verification_mode: verificationMode })
      // Seed the approved goal into the goal store so the user's (possibly
      // edited) condition/verify/mode are retained before the first goal_status
      // snapshot arrives. handleGoalStatusEvent preserves activeGoal.verify and
      // activeGoal.verificationMode across status snapshots (the status event
      // does not always echo them back), but that preservation only works if
      // they are seeded here.
      useGoalStore.getState().setActiveGoal(sessionId, {
        condition,
        verify: verify || undefined,
        status: 'active',
        turn: 0,
        verificationMode,
      })
    } catch (err) {
      // The proposal may already be dead — the task was stopped after the card
      // rendered (its abandonment broadcast was missed). A no-pending
      // rejection settles the card stale instead of surfacing an error for a
      // prompt nobody owns; anything else is a real failure.
      if (err instanceof Error && err.message.includes(ERR_NO_PENDING_GOAL)) {
        markResolved('cancel', { stale: true })
      } else {
        logger.error('Failed to confirm goal proposal:', err)
        useChatStore.getState().updateMessage(sessionId, item.message.id, {
          metadata: { ...item.message.metadata, error: 'Failed to approve goal' },
        })
      }
    } finally {
      setSubmitting(false)
    }
  }

  const onCancel = async (): Promise<void> => {
    setSubmitting(true)
    try {
      await goal.cancelGoal(sessionId, requestId)
      markResolved('cancel')
    } catch (err) {
      if (err instanceof Error && err.message.includes(ERR_NO_PENDING_GOAL)) {
        markResolved('cancel', { stale: true })
      } else {
        logger.error('Failed to cancel goal proposal:', err)
        useChatStore.getState().updateMessage(sessionId, item.message.id, {
          metadata: { ...item.message.metadata, error: 'Failed to cancel goal' },
        })
      }
    } finally {
      setSubmitting(false)
    }
  }

  return (
    <div className="rounded-md border border-info/30 bg-info/5 px-3 py-2">
      <div className="flex items-center gap-1.5 text-xs font-medium text-muted-foreground">
        <Target className="h-3.5 w-3.5 shrink-0 text-info" />
        <span>Proposed Goal</span>
      </div>

      <div className="mt-1.5 space-y-1.5">
        {error && (
          <div className="rounded-md border border-destructive/30 bg-destructive/10 p-2">
            <p className="text-xs text-destructive">{error}</p>
          </div>
        )}

        <label className="block text-xs text-muted-foreground/80" htmlFor={`goal-cond-${item.message.id}`}>
          Success condition
        </label>
        <textarea
          id={`goal-cond-${item.message.id}`}
          className="w-full rounded-md border border-border bg-background p-2 text-xs resize-none custom-scrollbar"
          rows={5}
          value={condition}
          onChange={(e) => setCondition(e.target.value)}
          placeholder="Describe what success looks like..."
        />

        <label className="block text-xs text-muted-foreground/80" htmlFor={`goal-verify-${item.message.id}`}>
          How is it verified?
        </label>
        <textarea
          id={`goal-verify-${item.message.id}`}
          className="w-full rounded-md border border-border bg-background p-2 text-xs resize-none custom-scrollbar"
          rows={3}
          value={verify}
          onChange={(e) => setVerify(e.target.value)}
          placeholder="How to verify the goal is met..."
        />

        {/* Verification mode: shows HOW the goal will be verified. Editable via a
            compact segmented toggle so the user can override the derivation-chosen
            mode at sign-off; the chosen value is sent through goal.confirmGoal. */}
        <span className="block text-xs text-muted-foreground/80">Verification mode</span>
        <SegmentedControl
          semantic="radio"
          fullWidth
          ariaLabel="Verification mode"
          items={[
            {
              value: VERIFICATION_MODE_EXECUTABLE,
              icon: <Terminal className="size-3 shrink-0" />,
              label: 'Executable check',
              title: 'Run the verify clause as a command/test (default)',
            },
            {
              value: VERIFICATION_MODE_RE_DERIVATION,
              icon: <RefreshCw className="size-3 shrink-0" />,
              label: 'Re-run verification',
              title: 'Re-derive the goal from conversation state and compare',
            },
          ]}
          value={verificationMode}
          onValueChange={setVerificationMode}
        />

        <div className="flex gap-2 pt-0.5">
          <Button variant="default" size="sm" onClick={onApprove} disabled={submitting || condition.trim() === ''} title="Accept the goal and start tracking it">
            <Check className="size-3.5 mr-1" /> Approve
          </Button>
          <Button variant="ghost" size="sm" onClick={onCancel} disabled={submitting} title="Reject the goal proposal">
            <X className="size-3.5 mr-1" /> Cancel
          </Button>
        </div>
      </div>
    </div>
  )
}
