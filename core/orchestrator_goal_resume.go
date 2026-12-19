package core

// Verifier-pass resume continuity — the pause case of the goal loop's
// verification gate (ADR-158 §3,
// specs/decisions/158-pause-resume-continuity-execution-tree.md).
//
// A cooperative pause that trips inside the independent verifier's isolated
// pass leaves the generator turn FINISHED (its claim exists on the goal
// state) and the adjudication PENDING: the verifier's own trajectory is the
// goal_verification container's checkpoint and its in-flight delegations are
// checkpointed units in the verifier's isolated namespace (core/unit_sink.go).
// The goal state carries the phase marker (goal.GoalPendingVerification). On
// resume, resumeGoalLoop routes into THIS file instead of the generator:
//
//   ┌─ resumeGoalVerification ─────────────────────────────────────────────┐
//   │ phase.Resumes++; the adjudicated turn's scope carry is restored onto  │
//   │ the pass context (the directive's {change_scope} matches the pause)   │
//   │                                                                    │
//   │ runGoalVerifierPass(resumed)                                       │
//   │   ├─ relaunchVerifierPass: the isolated wave — every paused delegate  │
//   │   │  relaunches from its checkpoint under the SAME ledger, in its    │
//   │   │  own throwaway blackboard (never the live task's), with the      │
//   │   │  verifier's read-only arming and the verification-delegation     │
//   │   │  mark (grant clamp); the pending `delegate` step is substituted  │
//   │   │  with the relaunched results (the t3 seams)                      │
//   │   ├─ RunConductor seeded with the substituted container checkpoint   │
//   │   └─ verdict: confirmed / rejected / blocked / paused-again          │
//   │                                                                    │
//   │ settleGoalVerification (the gate's own adjudication body)            │
//   │   confirmed → met · blocked → the resumable halt · rejected → the    │
//   │   remediation iteration (a NEW charged generator turn)               │
//   └────────────────────────────────────────────────────────────────────┘
//
// No generator turn runs before the verdict and no budget is re-charged: the
// iteration was already charged and its claim already exists. The mainline
// resume funnel keeps skipping the verifier's namespace (the isolation
// guarantee — TestResumeFunnel_VerifierUnitNotRelaunchedByMainlineFunnel);
// only this file relaunches those units, and only into the verifier's own
// blackboard.

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// resumeGoalVerification continues an interrupted verification pass on resume
// (ADR-158 §3), under the same bounded error retry as the gate (ADR-159 §1):
// an attempt that errors — or ends without a verdict — is retried from the
// checkpoint it wrote, at most goalVerificationMaxErrorRetries times. It
// returns the settled HandleResult when the pass reached a verdict, paused
// again, was cancelled, or failed past its retries (a resumable failure
// carrying the typed cause: the goal stays active, the phase stays on the
// goal state and the checkpoint is left untouched, so the next Resume
// continues the pass); handover=true when the pass REJECTED the claim with
// budget headroom for the remediation turn and the loop must continue with
// it (the caller hands over to runGoalTurns); a rejection with the budget
// already spent settles here as exhausted (handover=false) — no remediation
// turn the budget never granted.
func (o *Orchestrator) resumeGoalVerification(
	ctx context.Context,
	goalMessage string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	routing *router.RoutingDecision,
	gs *goal.GoalState,
	conversationHistory []llm.Message,
) (result *HandleResult, handover bool) {
	phase := gs.PendingVerification
	phase.Resumes++
	o.logInfo("goal_loop: continuing the interrupted verification pass",
		"turn", phase.Turn, "attempt", phase.Attempt, "mode", phase.VerificationMode,
		"pass_mode", phase.PassMode, "escalated", phase.Escalated, "resumes", phase.Resumes)

	// The adjudicated turn's scope, carried on the goal state at the pause, is
	// restored onto the pass context so the re-rendered directive's
	// {change_scope} says what the interrupted pass's said (a nil carry — a
	// pass that entered without a scope — restores nothing).
	ctx = withGoalTurnScope(ctx, carryToScope(gs.TurnScopeCarry))

	// The verifier inherits the accumulated trajectory exactly as the gate's
	// pass did (entry snapshot + gs.Conversation) and is seeded from the SAME
	// inputs as the original — the full finish report (the claim's Reason)
	// and the journal — never from the task's live blackboard. Each retry is
	// the same RESUMED pass again: the errored attempt re-checkpointed its own
	// trajectory, so the next attempt continues from there.
	deps := o.buildConductorDeps(appendGoalConversation(conversationHistory, gs.Conversation), nil)
	attempt := 0
	outcome, verr := o.verifyWithRetry(ctx, func() (*tools.VerificationOutcome, error) {
		if attempt > 0 {
			phase.Resumes++
		}
		attempt++
		// Phase marker (ADR-159 D6): one per pass entry of the resumed
		// adjudication — the continued pass and each bounded retry of it,
		// resumed=true. The pass attempt ordinal is Resumes+1: the gate's
		// fresh pass and its retries already took 1..Resumes before the
		// interruption, so the id never collides with theirs.
		o.emitGoalPhase(gs, phase.Turn, goalPhaseVerificationStarted, map[string]any{
			"attempt":   phase.Resumes + 1,
			"mode":      phase.VerificationMode,
			"pass_mode": phase.PassMode,
			"resumed":   true,
		})
		return o.runGoalVerifierPass(ctx, gs, gs.LastVerdict, goalMessage, gs.LastVerdict.Reason, bb, availableTools, deps, phase)
	})
	if isPaused(verr) {
		// Paused again inside the resumed pass: a fresh container checkpoint
		// (written by the pass), the phase retained with the incremented
		// Resumes, no verdict, no generator turn — and the goal_paused phase
		// marker (ADR-159 D6: exactly one per phase entry; the resumed pass
		// emitted its verification_started marker, so this is the entry that
		// follows it), through the shared emission site like every other pause.
		o.logInfo("goal_loop: resumed verification pass paused again (goal stays active)", "turn", phase.Turn, "resumes", phase.Resumes)
		o.emitGoalPaused(gs, phase.Turn)
		o.persistGoalStateBestEffort(bb, gs)
		return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, true, nil), false
	}
	if verr != nil && outcome == nil {
		// The pass judged nothing: never a verdict. The phase stays and the
		// checkpoint the pass wrote is untouched, so a later Resume continues
		// THIS pass — the resumable shape of a verification failure.
		if ctx.Err() != nil {
			// Cancel/shutdown during the resumed pass: no retry, no failure
			// row, no verdict (the manager decides abandon vs resumable).
			o.logInfo("goal_loop: resumed verification pass cancelled (goal stays active)", "turn", phase.Turn, "error", verr)
			o.persistGoalStateBestEffort(bb, gs)
			return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, false, nil), false
		}
		// Retries exhausted (or an impossible reconstruction of the
		// interrupted tree, which the same bounded ladder surfaces): the
		// resumable failure — ExecutionStatusFailed carrying the typed cause
		// on gs.LastError / HandleResult.Err, the goal active (ADR-159 §1).
		gs.LastError = verr.Error()
		gs.LastErrorTyped = verr
		o.logWarn("goal_loop: resuming the verification pass failed past its bounded retry — leaving the goal resumable",
			"turn", phase.Turn, "attempts", attempt, "max_retries", goalVerificationMaxErrorRetries, "error", verr)
		o.persistGoalStateBestEffort(bb, gs)
		return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, false, verr), false
	}

	// The pass settled: the phase is over, and the adjudicated turn's scope
	// carry is consumed (restored onto the pass context above) so it never
	// leaks into a later generator turn's scope. A settled verdict also
	// retires any stale error marker from an earlier halted attempt.
	gs.PendingVerification = nil
	gs.TurnScopeCarry = nil
	gs.LastError = ""
	gs.LastErrorTyped = nil
	adjudication, done := o.settleGoalVerification(ctx, gs, phase.Turn, outcome, verr)
	o.persistGoalStateBestEffort(bb, gs)
	if done {
		return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, false, nil), false
	}
	// Rejected: the journal, the verdict message and the remediation directive
	// are installed by the shared body; the goal_status snapshot carries the
	// "rejected" adjudication marker at this beat, then the loop hands over to
	// the generator for the remediation iteration (a NEW charged turn).
	//
	// Budget guard first — the same rule the loop's tail check and the
	// turn-error retry honour ("a retry must not push past MaxTurns"): the
	// remediation iteration is a NEW charged turn, and when the adjudicated
	// turn already spent the budget there is no turn to run. The outcome is
	// the one an unpaused rejection produces at the bottom of the loop —
	// exhausted, no generator call — and the snapshot says so directly
	// (exhausted + the rejected marker) instead of a "retrying" line the
	// budget never granted.
	if goalTurnBudgetSpent(gs) {
		gs.Status = goal.StatusExhausted
		o.logInfo("goal_loop: resumed pass rejected the claim with the turn budget spent (exhausted, no remediation turn)",
			"turn", gs.TurnCount, "max", gs.Budget.MaxTurns)
		o.emitGoalStatus(ctx, gs, adjudication)
		o.persistGoalStateBestEffort(bb, gs)
		return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, false, nil), false
	}
	o.emitGoalStatus(ctx, gs, adjudication)
	return nil, true
}

// relaunchVerifierPass restores an interrupted verification pass's
// delegation tree in its ISOLATED scope and returns the trajectory its
// Conductor must be seeded with plus the isolated wave's by-id view of its
// settled units (seeded into that Conductor's registry, see
// conductorDeps.resumeSettled — a wait on a pre-pause verifier delegation id
// resolves the same way as on the mainline) (ADR-158 §3):
//
//   - the goal_verification container's checkpoint is the pass's own
//     trajectory (verifierPassCheckpoint);
//   - the paused pass's delegations — every relaunchable unit in the
//     verifier's namespace — settle through the SAME funnel the mainline uses
//     (resumeUnits: paused → seeded from the checkpoint, terminal → replayed,
//     the rest → fresh), but in the verifier's OWN throwaway blackboard and
//     ledger, with the verifier's read-only arming and the
//     verification-delegation mark so every relaunched grant is clamped;
//   - the checkpoint's pending `delegate` step takes the relaunched results as
//     its real observation (the t3 substitution seams) BEFORE the trajectory is
//     seeded, so the model, the stored history and every later reader see the
//     same substituted step.
//
// pausedAgain reports a pause re-tripped inside the wave: the in-flight units
// re-checkpointed through the launcher, nothing is substituted, no LLM call is
// made. A sink without a durable ledger (no task id) has nothing to restore —
// the pass runs fresh (nil checkpoint, no error). A reconstruction that is
// impossible is the explicit resumable error the substitution seams return.
func (o *Orchestrator) relaunchVerifierPass(
	ctx context.Context,
	verifierBB conductor.Blackboard,
	gs *goal.GoalState,
	sink *unitSink,
	verifierTools []sdktools.ToolDescriptor,
) (checkpoint []agent.Step, settled tools.SettledByID, pausedAgain bool, err error) {
	if sink == nil {
		return nil, nil, false, nil
	}
	// The container's checkpoint — the interrupted pass's own trajectory.
	checkpoint = verifierPassCheckpoint(sink.ledger)
	// The paused pass's delegations, enumerated in the isolated namespace.
	unitsToSettle, err := resumeUnitsInNamespace(sink.ledger, verifierBB, verifierUnitNamespace)
	if err != nil {
		return nil, nil, false, fmt.Errorf("resume: enumerate the verification pass's delegations: %w", err)
	}
	steps, pending, hasPending := o.preparePendingSteps(checkpoint, unitsToSettle, verifierBB)
	wave := resumeWaveOutcome{settled: settledReplay(unitsToSettle)}
	relaunchable := 0
	for _, u := range unitsToSettle {
		if u.relaunchable() {
			relaunchable++
		}
	}
	if !hasPending && relaunchable == 0 {
		return checkpoint, wave.settled, false, nil
	}
	o.logInfo("goal verification: resuming the interrupted pass's delegations",
		"turn", gs.TurnCount, "relaunchable_units", relaunchable, "pending_tool", pending.call.Name,
		"checkpoint_steps", len(checkpoint))

	// The isolated wave: its own launcher over the verifier's blackboard
	// (never the task's live one — the isolation guarantee), writing through
	// the SAME ledger as the pass so the relaunched units' checkpoints and
	// statuses land where the next resume reads them.
	deps := o.buildConductorDeps(nil, nil)
	o.armVerifierToolExec(&deps, verifierTools)
	launcher := &conductorLauncher{deps: deps, bb: verifierBB, ledger: sink.ledger}

	// Context parity with the live verifier pass and the mainline wave: the
	// verification-delegation mark makes resolveTaskTools clamp every
	// relaunched grant to the verification set (Launch would set it from a
	// VerificationSink; the mark is the same signal without a sink a child
	// could declare into), the resolvers a profile delegation needs, and the
	// BB-backed stores the fact tools read — scoped to the verifier's
	// blackboard, where the seeded final result lives.
	waveCtx := tools.WithVerificationDelegation(ctx)
	waveCtx = tools.WithAgentResolver(waveCtx, deps.agentResolver)
	waveCtx = tools.WithModelOverrideValidator(waveCtx, deps.validateModelOverride)
	waveCtx = agent.WithStepOutputStore(waveCtx, conductor.NewStepOutputStore(verifierBB))
	waveCtx = agent.WithFactStore(waveCtx, conductor.NewFactStore(verifierBB))
	waveCtx = agent.WithAttachmentStore(waveCtx, conductor.NewAttachmentStore(verifierBB))
	waveCtx = agent.WithFinalResultStore(waveCtx, conductor.NewFinalResultStore(verifierBB))

	relaunched, pausedAgain, err := o.resumeUnits(waveCtx, verifierBB, launcher, unitsToSettle, "")
	if err != nil {
		return nil, nil, false, err
	}
	maps.Copy(wave.settled, relaunched)
	if pausedAgain {
		return nil, nil, true, nil
	}
	if !hasPending {
		return checkpoint, wave.settled, false, nil
	}
	substituted, err := o.substitutePendingSteps(ctx, steps, wave)
	if err != nil {
		return nil, nil, false, err
	}
	return substituted, wave.settled, false, nil
}

// verifierPassCheckpoint reads the goal_verification container's checkpoint —
// the interrupted pass's own ReAct steps — from the ledger. Nil when the
// container carries no checkpoint (a pass interrupted before any step, or a
// ledger without durable storage) or when the stored steps do not decode.
func verifierPassCheckpoint(ledger units.Ledger) []agent.Step {
	if ledger == nil {
		return nil
	}
	recs, err := ledger.List()
	if err != nil {
		return nil
	}
	for _, rec := range recs {
		if rec.Namespace != verifierUnitNamespace || rec.ID != verifierUnitID {
			continue
		}
		if len(rec.Steps) == 0 {
			return nil
		}
		var steps []agent.Step
		if err := json.Unmarshal(rec.Steps, &steps); err != nil {
			return nil
		}
		return steps
	}
	return nil
}

// goalTaskOutput is the goal loop's task-output selection: the last verdict's
// reason (the finish report on a met claim, the verifier's reason on a
// rejection or blocked verdict) when one exists, else the clean original
// request (never the attachment-augmented message — that is conductor
// context, not user-visible output).
func goalTaskOutput(bb conductor.Blackboard, gs *goal.GoalState) string {
	if gs.LastVerdict != nil && gs.LastVerdict.Reason != "" {
		return gs.LastVerdict.Reason
	}
	return bb.GetOriginalRequest()
}
