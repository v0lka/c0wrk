package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// ErrGoalBlockedByModelProfiles is returned when a goal request — fresh
// (HandleMessage) or resumed (resumeGoalLoop) — is attempted while the Model
// Profiles essential-tools narrowing is active: goal mode is refused rather
// than run narrowed. The session API rejects the same requests earlier; see
// specs/domains/goal-mode.md.
var ErrGoalBlockedByModelProfiles = errors.New("goal mode is unavailable while the Model Profiles essential-tools profile is active")

// goalDerivationPromptFactory builds the derivation conductor's specialized
// prompt factory, substituting the accepted-suggestion verification-mode bias
// into BOTH derivation directives (verbose and Lite) at their
// {verification_mode_bias} marker — goal_suggest's accepted path threads the
// predicted mode through withGoalDerivationModeBias, and deriveGoal resolves
// it here. A directive without the marker substitutes to itself, so the two
// variants can never drift. bias = "" (no suggestion accepted — the explicit
// /goal entry) strips the marker and keeps the published directive.
func goalDerivationPromptFactory(bias string) conductor.SystemPromptFactory {
	verbose := prompts.GoalDerivationSubstituteBias(prompts.GoalDerivation, bias)
	lite := prompts.GoalDerivationSubstituteBias(prompts.GoalDerivationLite, bias)
	return func(ctx context.Context, msg string, modelMeta llm.ModelMetadata) string {
		return buildSpecializedSystemPromptWithLite(ctx, msg, modelMeta, verbose, lite)
	}
}

// deriveGoal runs a full-context Conductor pass that derives a crisp
// {condition, verify} goal from the user's message and submits it for user
// sign-off via propose_goal — a Conductor run with a different instruction
// set, not a separate engine. Returns the approved (possibly user-edited)
// GoalState, or an error if the agent never proposed, the user cancelled, or
// the run failed before a proposal. See specs/domains/goal-mode.md.
func (o *Orchestrator) deriveGoal(
	ctx context.Context,
	message string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	deps conductorDeps,
) (*goal.GoalState, error) {
	// The goal run's identity stamp is minted HERE, before the derivation
	// conductor runs, so the derivation_started phase marker (ADR-161 D6)
	// carries the same `created_at` the approved goal state will — the
	// frontend's deterministic marker id keys on that stamp, and a second
	// goal run in the same session must not collide with the first run's
	// marker. The derivation phase begins with this call; the marker is
	// emitted before the proposer guard so the transcript shows the phase
	// was entered even when it fails fast.
	startedAt := time.Now()
	o.emitGoalPhase(&goal.GoalState{CreatedAt: startedAt}, 0, goalPhaseDerivationStarted, nil)

	if deps.goalProposer == nil {
		return nil, errors.New("deriveGoal: no goal proposer configured (deps.goalProposer is nil)")
	}

	capturer := &capturingProposer{delegate: deps.goalProposer}
	ctx = tools.WithGoalProposer(ctx, capturer)

	availableTools = ensureProposeGoalTool(availableTools, deps.toolRegistry)

	// The accepted suggestion's predicted verification mode (threaded by the
	// goal-suggestion gate's accepted path, withGoalDerivationModeBias) lands
	// in BOTH derivation directives as the ADVISORY mode-bias note at their
	// {verification_mode_bias} substitution point: prefer the predicted mode
	// unless the code investigation proves a runnable predicate. No accepted
	// suggestion (the explicit /goal entry, or a bias the note renderer does
	// not recognize) strips the marker, keeping the published directive.
	deps.systemPromptOverride = goalDerivationPromptFactory(goalDerivationModeBiasFromContext(ctx))
	deps.resumeSteps = nil // derivation never resumes from a checkpoint

	result, err := RunConductor(ctx, message, bb, availableTools, deps, "")
	if o.logger != nil {
		switch {
		case err != nil:
			o.logger.Debug("goal derivation conductor run returned error", "error", err)
		case result != nil:
			o.logger.Debug("goal derivation conductor run completed", "status", result.Status)
		}
	}

	// What matters is whether the agent called propose_goal and the user
	// approved — read the captured outcome regardless of the conductor result.
	proposal, response, proposed := capturer.outcome()
	if !proposed {
		if err != nil {
			return nil, fmt.Errorf("deriveGoal: agent did not propose a goal and the conductor run failed: %w", err)
		}
		return nil, errors.New("deriveGoal: agent completed without calling propose_goal")
	}

	gs, gerr := buildGoalState(proposal, response, startedAt)
	if gerr != nil {
		// Surface the conductor error too when both failed, so the caller sees
		// why the run ended as well as why the goal was rejected.
		if err != nil {
			return nil, fmt.Errorf("%w (conductor run also errored: %w)", gerr, err)
		}
		return nil, gerr
	}
	return gs, nil
}

// errGoalDerivationCancelled is returned by buildGoalState when the user
// cancels the propose_goal card. It is a CONTROLLED outcome, not a derivation
// failure: match it with errors.Is and end the task cleanly — never fall back
// to executing the task by other means. See specs/domains/goal-mode.md.
var errGoalDerivationCancelled = errors.New("goal derivation cancelled by user")

// derivationFailureOutcome classifies how the goal loop must treat a
// derivation error — the fork the suggested-entry path introduced, kept out
// of runGoalLoopRouted so both entry modes stay honest about one behavior: a
// USER CANCEL is always a clean exit, in BOTH entry modes. See
// specs/domains/goal-mode.md (suggested activation).
type derivationFailureOutcome int

const (
	// derivationBubble — the wait itself was interrupted (context cancelled
	// or deadline exceeded); the error bubbles to the caller.
	derivationBubble derivationFailureOutcome = iota
	// derivationCleanExit — end the task with the request acknowledged as the
	// output (user cancel, or a genuine failure on the explicit entry, whose
	// historical behavior this preserves).
	derivationCleanExit
	// derivationFallbackPlain — suggested entry + a genuine derivation
	// failure: leave the result unbuilt so HandleMessage can fall back to the
	// plain Conductor path (the accepted task must still get done).
	derivationFallbackPlain
)

// classifyDerivationFailure maps a derivation error onto the outcome. The
// user-cancel sentinel is checked BEFORE the suggested-entry fallback so a
// cancel can never ride the fallback into a plain execution.
func classifyDerivationFailure(derr error, fallbackOnDeriveFailure bool) derivationFailureOutcome {
	switch {
	case errors.Is(derr, context.Canceled) || errors.Is(derr, context.DeadlineExceeded):
		return derivationBubble
	case errors.Is(derr, errGoalDerivationCancelled):
		return derivationCleanExit
	case fallbackOnDeriveFailure:
		return derivationFallbackPlain
	default:
		return derivationCleanExit
	}
}

// capturingProposer wraps a GoalProposer and records the agent's proposal and
// the user's response so deriveGoal can rebuild the approved goal after the
// run; see specs/domains/goal-mode.md. propose_goal is called at most once per
// derivation; the mutex is re-entrancy insurance.
type capturingProposer struct {
	delegate tools.GoalProposer

	mu       sync.Mutex
	proposal tools.GoalProposal
	response tools.GoalProposalResponse
	captured bool
}

// Propose records the agent's proposal, delegates to the real proposer (which
// blocks for the desktop approval flow), then records the response.
func (c *capturingProposer) Propose(ctx context.Context, p tools.GoalProposal) (tools.GoalProposalResponse, error) {
	c.mu.Lock()
	c.proposal = p
	c.mu.Unlock()

	resp, err := c.delegate.Propose(ctx, p)

	c.mu.Lock()
	c.response = resp
	c.captured = true
	c.mu.Unlock()
	return resp, err
}

// outcome returns the captured proposal and response, plus whether propose_goal
// was ever called.
func (c *capturingProposer) outcome() (tools.GoalProposal, tools.GoalProposalResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.proposal, c.response, c.captured
}

// buildGoalState maps an approved goal proposal + the user's response into a
// GoalState: "approve" prefers the user's edits over the agent's wording,
// "cancel" returns errGoalDerivationCancelled (a controlled outcome — see its
// doc), anything else is an untyped error. The budget stays unlimited — the
// turn cap is applied at activation, not derivation. See specs/domains/goal-mode.md.
func buildGoalState(proposal tools.GoalProposal, resp tools.GoalProposalResponse, now time.Time) (*goal.GoalState, error) {
	switch resp.Decision {
	case "approve":
		condition := resp.Condition
		if condition == "" {
			condition = proposal.Condition
		}
		verify := resp.Verify
		if verify == "" {
			verify = proposal.Verify
		}
		// Fall back to the agent-proposed mode, then normalize so the stored
		// value is always canonical even when both are empty.
		verificationMode := resp.VerificationMode
		if verificationMode == "" {
			verificationMode = proposal.VerificationMode
		}
		verificationMode, err := goal.NormalizeVerificationMode(verificationMode)
		if err != nil {
			// Unknown mode — default gracefully instead of erroring: propose_goal
			// validates at proposal time, so only future values land here.
			verificationMode = goal.VerificationModeExecutable
		}
		return &goal.GoalState{
			Condition:        condition,
			VerifyClause:     verify,
			VerificationMode: verificationMode,
			Budget:           goal.GoalBudget{}, // unlimited; caps applied at activation
			Status:           goal.StatusActive,
			CreatedAt:        now,
		}, nil
	case "cancel":
		return nil, errGoalDerivationCancelled
	default:
		return nil, fmt.Errorf("goal derivation: unknown proposer decision %q", resp.Decision)
	}
}

// ensureProposeGoalTool guarantees the propose_goal descriptor is present in
// availableTools, rebuilding it from the registry when the caller's list omits
// it. If the tool is not registered at all the list is returned unchanged and
// a stray invocation fails with the "no goal proposer in context" error.
func ensureProposeGoalTool(list []sdktools.ToolDescriptor, registry *sdktools.ToolRegistry) []sdktools.ToolDescriptor {
	for _, t := range list {
		if t.Name == "propose_goal" {
			return list
		}
	}
	if registry != nil {
		if t, ok := registry.Get("propose_goal"); ok {
			return append(list, sdktools.ToolDescriptor{
				Name:        t.Name(),
				Description: t.Description(),
				InputSchema: t.InputSchema(),
				Source:      "core",
				// Group is load-bearing (ADR-024): an undeclared-group
				// descriptor matches no allow-list. propose_goal is an
				// orchestration tool, i.e. GroupSystem.
				Group: sdktools.GroupSystem,
			})
		}
	}
	return list
}

// ----------------------------------------------------------------------------
// Multi-turn goal loop (runGoalLoop)
// ----------------------------------------------------------------------------

// runGoalLoop is the multi-turn goal-mode driver, entered from HandleMessage
// whenever opts.Goal is set — fresh task or continuation alike (the
// single-flight guard is already held). It routes once, derives the goal, then
// iterates turns (runGoalTurns) until the goal reaches an outcome. See
// specs/domains/goal-mode.md for the full loop contract.
func (o *Orchestrator) runGoalLoop(
	ctx context.Context,
	message, sessionID string,
	opts HandleOptions,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
) (*HandleResult, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	// Route once (routing invariant): continuation fast-path or full router.
	// The RAW `message` goes to the router — it augments skill context itself,
	// and the attachment-augmented form would double-prefix the skill reference.
	// sessionID feeds only the verdict cache bookkeeping: the heuristic
	// continuation fast-path is gated off for goal mode (opts.Goal), so the
	// loop still routes exactly once on every entry.
	ctx, routing, _, _, err := o.routeOrContinue(ctx, message, sessionID, opts, bb, availableTools)
	if err != nil {
		return nil, err
	}

	result, _, err := o.runGoalLoopRouted(ctx, message, opts, bb, availableTools, plansDir, routing, false)
	return result, err
}

// runGoalLoopRouted is runGoalLoop's post-routing body, split out so the
// goal-mode SUGGESTION entry can reuse the routing decision the normal path
// already established (one routing decision per goal task, no second router
// call). fallbackOnDeriveFailure changes ONLY the genuine-failure branch (a
// user cancel is classified before it and stays a clean exit in both entry
// modes): when true, a failed derivation returns deriveFailed=true with a nil
// result and no side effects beyond routing persistence, so HandleMessage can
// fall back to the plain Conductor run. See specs/domains/goal-mode.md.
func (o *Orchestrator) runGoalLoopRouted(
	ctx context.Context,
	message string,
	opts HandleOptions,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	routing *router.RoutingDecision,
	fallbackOnDeriveFailure bool,
) (result *HandleResult, deriveFailed bool, err error) {
	// The enriched ctx flows into deriveGoal AND every goal turn.
	ctx = WithDomain(ctx, routing.Domain)
	ctx = WithComplexity(ctx, routing.Complexity)
	if len(opts.UserSkills) > 0 {
		ctx = WithUserSkills(ctx, opts.UserSkills)
	}

	// `message` feeds routing; the attachment-augmented form feeds deriveGoal,
	// runGoalTurns, and the derivation-failure fallback.
	conductorMessage := o.augmentWithAttachments(message, bb)

	// Images travel as ContentBlocks through deriveGoal and every goal turn,
	// never as blackboard text.
	contentBlocks := buildContentBlocks(conductorMessage, opts.PendingImages)

	// Persist the real routing decision so finalizeResult and resume see it.
	if pbb, ok := bb.(PersistableBlackboard); ok {
		pbb.SetRouting(routing)
	}

	// The model-profile essential-tools NARROWING is not applied in goal mode —
	// narrowing a goal run would drop the goal-loop tooling (see
	// specs/domains/goal-mode.md). The wait-tools strip IS applied (it is gated by
	// the master toggle alone, independent of the narrowing): an operator who
	// disabled `essential_tools.wait_tools` must not see a goal turn advertise
	// `wait`/`wait_for_*` — the verifier toolsets derive from this same list.
	// The Lite prompt profile is honored too: ctx carries it into the derivation
	// and verification passes, fresh or resumed.
	availableTools = o.applyModelProfilesWaitStrip(availableTools)

	deriveDeps := o.buildConductorDeps(nil, nil)
	deriveDeps.contentBlocks = contentBlocks
	gs, derr := o.deriveGoal(ctx, conductorMessage, bb, availableTools, deriveDeps)
	if derr != nil {
		o.logInfo("goal_loop: derivation failed, exiting", "error", derr)
		switch classifyDerivationFailure(derr, fallbackOnDeriveFailure) {
		case derivationBubble:
			return nil, false, derr
		case derivationFallbackPlain:
			// GENUINE failure on the suggested entry: leave the result unbuilt
			// (no task-outcome persist) so HandleMessage can fall back to the
			// plain path — the accepted task must still get done. A user cancel
			// never reaches this branch (classified to a clean exit first).
			return nil, true, nil
		default:
			// User cancel = clean exit in BOTH entry modes. Pass the computed
			// routing so finalizeResult does not clobber the decision
			// persisted above (the other call sites pass the real value too).
			return o.goalLoopResult(conductorMessage, bb, routing, goal.StatusActive, "", false, nil), false, nil
		}
	}

	// Turn-only budget, no config defaults: MaxTurns from the per-message
	// override, else unlimited (the user governs it via pause/stop; the only
	// non-numeric guard is the anti-spin halt).
	gs.Budget = resolveGoalBudget(opts.GoalBudgetOverride)
	if gs.CreatedAt.IsZero() {
		gs.CreatedAt = time.Now()
	}
	gs.Status = goal.StatusActive
	o.logInfo("goal_loop: goal activated", "condition", gs.Condition, "verify", gs.VerifyClause, "budget", gs.Budget)

	conversationHistory := truncateHistory(o.historySnapshot(), o.config.ConductorHistoryWindow)

	turnRunner := o.goalTurnRunner
	if turnRunner == nil {
		turnRunner = o.defaultGoalTurnRunner
	}

	// Each turn is a fresh RunConductor call, so the image blocks must be
	// re-injected into the deps every turn.
	if len(contentBlocks) > 0 {
		inner := turnRunner
		turnRunner = func(ctx context.Context, turn int, msg string, b conductor.Blackboard, tl []sdktools.ToolDescriptor, pd string, hist []llm.Message, deps conductorDeps) (int, *conductor.ExecutionResult, error) {
			deps.contentBlocks = contentBlocks
			return inner(ctx, turn, msg, b, tl, pd, hist, deps)
		}
	}

	gs, paused := o.runGoalTurns(ctx, conductorMessage, bb, availableTools, plansDir, conversationHistory, gs, turnRunner)

	o.persistGoalStateBestEffort(bb, gs)
	out := message
	if gs.LastVerdict != nil && gs.LastVerdict.Reason != "" {
		out = gs.LastVerdict.Reason
	}
	return o.goalLoopResult(out, bb, routing, gs.Status, gs.Condition, paused, gs.LastErrorTyped), false, nil
}

// resumeGoalLoop re-enters the goal loop from a persisted, non-terminal
// GoalState, mirroring runGoalLoop's post-derivation body but skipping
// deriveGoal (condition and verify clause are known) and seeding the prior
// trajectory on the first resumed turn so the interrupted turn is CONTINUED,
// not restarted. nudge lands as that turn's final user message
// (PendingUserInterjection); forceCompactionStrategy force-compacts the merged
// trajectory on the same turn only. See specs/domains/goal-mode.md (persistence
// & resume), specs/domains/session-lifecycle.md (nudge),
// specs/domains/memory/compaction.md (resume compaction).
func (o *Orchestrator) resumeGoalLoop(
	ctx context.Context,
	message string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	routing *router.RoutingDecision,
	gs *goal.GoalState,
	resumeSteps []agent.Step,
	nudge string,
	forceCompactionStrategy string,
	opts ...goalResumeOption,
) (*HandleResult, error) {
	var rcfg goalResumeConfig
	for _, opt := range opts {
		opt(&rcfg)
	}
	// Defense-in-depth (see ErrGoalBlockedByModelProfiles): direct callers hit
	// the same wall the session API and Orchestrator.Resume already enforce —
	// before any side effect.
	if o.modelProfilesEssentialToolsEnabled() {
		return nil, ErrGoalBlockedByModelProfiles
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	// Same wait-tools strip as the fresh entry (runGoalLoopRouted): the knob is
	// narrowing-independent and must bind a resumed goal run exactly like the
	// first one.
	availableTools = o.applyModelProfilesWaitStrip(availableTools)

	// A paused goal was left active; re-activation also covers the blocked_idle
	// path so the turn loop's `for gs.Status == active` guard enters. Terminal
	// goals never reach here (Resume guards on IsTerminal).
	gs.Status = goal.StatusActive
	if gs.CreatedAt.IsZero() {
		gs.CreatedAt = time.Now()
	}
	o.logInfo("goal_loop: resuming", "condition", gs.Condition, "verify", gs.VerifyClause, "turn", gs.TurnCount, "budget", gs.Budget, "nudge", nudge != "")
	// Phase marker (ADR-161 D6): the loop resumed — emitted once at the
	// re-activation, before the phase split decides between the verifier
	// continuation and the generator (the turn counter is the interrupted
	// iteration's, so the marker sits at the pause's position in the run).
	o.emitGoalResumed(gs, gs.TurnCount)

	conversationHistory := truncateHistory(o.historySnapshot(), o.config.ConductorHistoryWindow)

	if routing == nil {
		routing = &router.RoutingDecision{Domain: "general", Complexity: defaultResumeComplexity}
	}
	if pbb, ok := bb.(PersistableBlackboard); ok {
		pbb.SetRouting(routing)
	}

	turnRunner := o.goalTurnRunner
	if turnRunner == nil {
		turnRunner = o.defaultGoalTurnRunner
	}

	// Wrap the turn runner so the FIRST resumed turn seeds the prior trajectory
	// and carries the one-shot nudge; the counter continues from gs.TurnCount,
	// so the once-flags fire exactly once.
	//
	// Image blocks are re-derived from the ORIGINAL request every turn — the
	// stored history's user message carries it (the wave summary / fallback note
	// never enter stored history), mirroring the plain-Conductor resume path.
	// See specs/domains/session-lifecycle.md (§ Resume-side image-block
	// re-injection).
	// The attachment augmentation is UNCONDITIONAL: the "## Attached files"
	// section is the only place the model learns an attachment_id, so a resumed
	// goal must carry it exactly like a fresh send.
	goalMessage := o.augmentWithAttachments(message, bb)
	resumeContentBlocks := buildContentBlocks(
		goalMessage,
		imageBlocksForRequest(o.historySnapshot(), bb.GetOriginalRequest()),
	)
	seed := resumeSteps
	// continuesTurn: the first generator iteration CONTINUES the interrupted
	// turn (no re-charge, idle-tolerant). A verifier-phase resume that hands
	// over after a rejection clears it — the adjudicated turn is complete and
	// the remediation iteration is a NEW charged turn.
	continuesTurn := true
	seeded := false
	nudged := false
	forceCompacted := false
	wrapped := func(ctx context.Context, turn int, msg string, b conductor.Blackboard, tl []sdktools.ToolDescriptor, pd string, hist []llm.Message, deps conductorDeps) (int, *conductor.ExecutionResult, error) {
		// Seed every resumed turn's fresh registry with the wave's settled
		// units (conductorDeps.resumeSettled, ADR-160 §2).
		deps.resumeSettled = rcfg.resumeSettled
		if !seeded && len(seed) > 0 {
			deps.resumeSteps = seed
			seeded = true
		}
		// One-shot nudge: each turn is a fresh conductor run, so it must be
		// re-set per-turn — the once-flag keeps it to the first turn only.
		if !nudged && nudge != "" {
			deps.nudge = nudge
			nudged = true
		}
		// One-shot resume compaction (see specs/domains/memory/compaction.md),
		// scoped to the first resumed turn: that is the only turn seeding the
		// prior trajectory; later turns start fresh context managers.
		if !forceCompacted && forceCompactionStrategy != "" {
			deps.forceCompactionStrategy = forceCompactionStrategy
			forceCompacted = true
		}
		if len(resumeContentBlocks) > 0 {
			deps.contentBlocks = resumeContentBlocks
		}
		return turnRunner(ctx, turn, msg, b, tl, pd, hist, deps)
	}

	// Phase split (ADR-160 §3): a pause INSIDE the verification pass left the
	// generator turn finished and its claim adjudication pending — the resume
	// CONTINUES the verifier pass from its checkpoint (resumeGoalVerification),
	// never the generator. A legacy state without the phase marker, or one
	// whose claim is gone, keeps the pre-ADR path: the generator re-enters.
	if phase := gs.PendingVerification; phase != nil {
		if gs.LastVerdict == nil || gs.LastVerdict.Status != "met" {
			o.logWarn("goal_loop: pending verification phase without a met claim — continuing the generator instead", "turn", phase.Turn, "attempt", phase.Attempt)
			gs.PendingVerification = nil
		} else {
			result, handover := o.resumeGoalVerification(ctx, goalMessage, bb, availableTools, routing, gs, conversationHistory)
			if !handover {
				return result, nil
			}
			// The resumed pass REJECTED the claim: the remediation directive is
			// installed and the loop continues with a NEW charged iteration
			// (turn+1) — the adjudicated turn is complete, so its trajectory is
			// not re-seeded (its answer and the verdict message already ride
			// the accumulated trajectory) and the first iteration is not a
			// continuation; the one-shot nudge and compaction still land on
			// that first generator turn.
			seed = nil
			continuesTurn = false
		}
	}

	var turnOpts []goalTurnOption
	if continuesTurn {
		turnOpts = append(turnOpts, withResumeContinuation())
	}
	gs, paused := o.runGoalTurns(ctx, goalMessage, bb, availableTools, plansDir, conversationHistory, gs, wrapped, turnOpts...)

	o.persistGoalStateBestEffort(bb, gs)
	return o.goalLoopResult(goalTaskOutput(bb, gs), bb, routing, gs.Status, gs.Condition, paused, gs.LastErrorTyped), nil
}

// persistGoalStateBestEffort persists the goal state so a paused/active goal
// survives app restart. Best-effort by contract: absent store/task ID is a
// no-op, and a persistence failure is logged, never propagated — losing the
// checkpoint degrades only resumability. See specs/domains/goal-mode.md.
func (o *Orchestrator) persistGoalStateBestEffort(bb conductor.Blackboard, gs *goal.GoalState) {
	if o.taskStore == nil || gs == nil {
		return
	}
	pbb, ok := bb.(PersistableBlackboard)
	if !ok {
		return
	}
	taskID := pbb.TaskID()
	if taskID == "" {
		return
	}
	if err := o.taskStore.PersistGoalState(taskID, gs); err != nil {
		o.logDebug("goal_loop: failed to persist goal state (best-effort)", "taskID", taskID, "error", err)
	}
}

// goalVerifierDefaultRejectReason is the synthesized reason for a rejected met
// verdict whose verifier supplied no concrete reason. See specs/domains/goal-mode.md.
const goalVerifierDefaultRejectReason = "the independent verifier could not confirm the goal's success condition is met"

// goalVerifierDefaultBlockedReason is the synthesized reason for a blocked
// verdict whose verifier supplied no concrete reason (the tool rejects a
// reasonless blocked declaration, but an injected verifier bypasses the tool —
// the loop still needs a non-empty reason to render the verdict message).
const goalVerifierDefaultBlockedReason = "the independent verifier judged the goal unachievable as formulated"

// goalTurnMaxErrorRetries bounds the CONSECUTIVE errored turns before the loop
// halts as a resumable failure (specs/domains/goal-mode.md, anti-spin error
// branch). Per-incident: a clean turn resets the counter.
const goalTurnMaxErrorRetries = 2

// goalVerificationMaxErrorRetries bounds the retries of ONE adjudication's
// verification pass after it errors (an LLM/transport/budget failure, or a
// pass that ended without a verdict) before the loop halts as a resumable
// failure — the verifier-side mirror of goalTurnMaxErrorRetries (ADR-161 §1).
// Each retry resumes the SAME pass from its checkpoint (ADR-160 §3): never a
// new generator turn, never a budget re-charge. A pass error is never a
// verdict, so the retries never journal a rejection.
const goalVerificationMaxErrorRetries = 2

// verifierDelegateCapPerPass bounds how many `delegate` launches ONE
// verification pass may make (specs/domains/goal-mode.md, verifier pass
// guard). The re_derivation method is a single fresh run whose outcome is the
// evidence; a repeat of the same process adds no proof, and the observed
// failure shape was a verifier that kept launching "one more independent
// run" after an already-recorded reject — sixteen delegations of the same
// tree in one pass, none of them changing the verdict. The cap counts
// LAUNCHES, not attempts: a call the delegate tool refuses as invalid_call
// (empty tasks, a task/agent/model validation failure, the write-grant
// refusal) launched nothing and is refunded, so the budget stays available
// for the corrected call. It leaves room for a run that failed to execute
// (errored, paused, returned nothing) to be relaunched, and refuses the rest
// with a declare-now nudge: the verdict stays the verifier's own words
// (never synthesized from a delegate's), so the cap is a gate on launching,
// not on judging. Per pass, in memory: a resumed pass starts with a fresh
// cap (its relaunched delegations bypass the tool executor and never count).
const verifierDelegateCapPerPass = 3

// verifierPostVerdictNudge is the pass guard's refusal of any tool call other
// than finish (and the read_step_output poll) once the pass holds a recorded
// verdict: the verdict ends the pass, and the executor's finish path accepts
// the finish the nudge asks for (a pending async delegation still bounces it
// with the join recipe — the poll exception exists for exactly that case).
const verifierPostVerdictNudge = "a verdict is already recorded in this pass, so the pass is over: call `finish` now. Do not launch another run, re-declare, or gather more evidence — a reject is a complete verdict, and disagreement between fresh runs is itself a reject."

// verifierDelegateCapNudge is the pass guard's refusal of a `delegate` call
// past the per-pass cap: the pass declares from the evidence it already has.
// Number-free in the directives, numbered here so the model sees the budget.
const verifierDelegateCapNudge = "verification pass guard: delegate refused — this verification pass has already launched its %d allowed fresh run(s). Declare the verdict from the evidence already gathered via `declare_verification` (confirmed=false when the condition is not established), then call `finish` — never launch another run to resolve a disagreement between runs: the disagreement is itself a reject."

// ErrVerificationNoVerdict is the typed failure of a verification pass that
// ended WITHOUT a recorded verdict — the step budget ran out, the model
// stopped, or every finish was bounced by the no-verdict guard (ADR-161 §1).
// The condition was neither confirmed nor refuted, so the gate retries the
// pass from its checkpoint and, once the retries are exhausted, halts as a
// resumable failure — never a synthesized rejection. Reported wrapped, with
// the pass's detail, so errors.Is reaches it.
var ErrVerificationNoVerdict = errors.New("verification pass ended without a verdict")

// errVerificationFinishWithoutVerdict is the verifier pass's no-verdict finish
// guard (ConductorConfig.FinishGuard, ADR-161 §1): a finish attempted before
// the pass recorded a verdict is bounced with this nudge, so the model cannot
// end a verification silently — it declares, or the pass ends in the typed
// no-verdict failure instead of a verdict nobody issued.
var errVerificationFinishWithoutVerdict = errors.New("no verdict has been declared in this verification pass: call declare_verification — confirmed (with evidence), rejected (confirmed=false, with a reason and findings), or blocked — before calling finish; finish does not record a verdict")

// verificationPassError wraps the verification pass's OWN error (the
// verifier's LLM call failed, the transport broke, a budget expired) so the
// gate, the task output and the manager's auto-retry classifier can tell a
// verification failure from a generator-turn failure while errors.Is/As still
// reach the cause through Unwrap (ADR-161 §1). A pass that errors judged
// nothing: the error is never converted into a rejection.
type verificationPassError struct {
	cause error
}

func (e *verificationPassError) Error() string {
	return "verification pass failed: " + e.cause.Error()
}

func (e *verificationPassError) Unwrap() error { return e.cause }

// isVerificationFailure reports whether err is a verifier-pass failure of the
// typed ADR-161 §1 family — the no-verdict sentinel or a wrapped pass error —
// as opposed to a generator-turn error. Nil is not a failure.
func isVerificationFailure(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, ErrVerificationNoVerdict) {
		return true
	}
	var passErr *verificationPassError
	return errors.As(err, &passErr)
}

// goalTurnBudgetSpent is the single budget predicate, consulted by the loop's
// tail check and the turn-error retry guard (a retry spends a real turn and
// must not push past MaxTurns). MaxTurns == 0 is never spent.
func goalTurnBudgetSpent(gs *goal.GoalState) bool {
	return gs.Budget.MaxTurns > 0 && gs.TurnCount >= gs.Budget.MaxTurns
}

// goalResumeOption configures a resumeGoalLoop invocation (variadic so the
// existing callers and tests need no change).
type goalResumeOption func(*goalResumeConfig)

// goalResumeConfig is the resolved resumeGoalLoop option set.
type goalResumeConfig struct {
	// resumeSettled is the resume wave's by-id view of the units it settled
	// or replayed (ADR-160 §2), seeded into every resumed turn's delegation
	// registry (see conductorDeps.resumeSettled). nil = nothing to seed.
	resumeSettled tools.SettledByID
}

// withResumeSettled threads the resume wave's settled view into the resumed
// goal loop's turns (see goalResumeConfig.resumeSettled).
func withResumeSettled(settled tools.SettledByID) goalResumeOption {
	return func(c *goalResumeConfig) { c.resumeSettled = settled }
}

// goalTurnOption configures a runGoalTurns invocation (variadic so existing
// fresh-run callers and tests need no change). See specs/domains/goal-mode.md.
type goalTurnOption func(*goalTurnConfig)

// goalTurnConfig is the resolved runGoalTurns option set.
type goalTurnConfig struct {
	// resumeContinuesTurn marks a RESUME re-entry: the first iteration
	// CONTINUES the interrupted turn (no budget re-charge), tolerates an idle
	// first turn, and exempts its zero-tally finish from the spin rule — all
	// resume artifacts (the interrupted turn's pre-pause work is invisible to
	// the fresh per-invocation tally), not a stuck agent. See
	// specs/domains/goal-mode.md (resume continuity).
	resumeContinuesTurn bool
}

// withResumeContinuation marks a runGoalTurns call as a resume re-entry (see
// goalTurnConfig.resumeContinuesTurn).
func withResumeContinuation() goalTurnOption {
	return func(c *goalTurnConfig) { c.resumeContinuesTurn = true }
}

// runGoalTurns is the turn-iteration core of the goal loop, extracted so it
// can be unit-tested with a mock turn runner and a pre-built GoalState. It
// mutates and returns gs, returning paused=true when a turn's conductor run
// came back ExecutionStatusPaused (universal pause signal — pausing is
// session-level) so the goal stays ACTIVE for resume. Per-turn ordering — turn
// run under counting proxies, then error retry, finish/verification outcome,
// anti-spin, budget, goal_progress/goal_status emission — follows
// specs/domains/goal-mode.md (per-turn invariant, anti-spin, resume
// continuity). With withResumeContinuation the first iteration continues the
// interrupted turn.
//
// The iteration's task message is the ORIGINAL request, except the iteration
// immediately following a journaled rejection, which threads the remediation
// directive (gs.Remediation — installed by the reject branch, consumed by
// the iteration it directs, restored from persistence by a resumed loop).
func (o *Orchestrator) runGoalTurns(
	ctx context.Context,
	message string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	conversationHistory []llm.Message,
	gs *goal.GoalState,
	turnRunner func(ctx context.Context, turn int, message string, bb conductor.Blackboard, availableTools []sdktools.ToolDescriptor, plansDir string, conversationHistory []llm.Message, deps conductorDeps) (toolCallCount int, result *conductor.ExecutionResult, err error),
	opts ...goalTurnOption,
) (*goal.GoalState, bool) {
	var cfg goalTurnConfig
	for _, opt := range opts {
		opt(&cfg)
	}
	resumeContinuation := cfg.resumeContinuesTurn
	// Flips after the first iteration so only it re-uses the interrupted turn's number.
	consumedResumeTurn := false
	var paused bool
	// Consecutive errored turns, for the bounded retry below; a clean turn resets it.
	consecutiveErrors := 0
	// A resumed goal loads gs.LastError from persistence; clear it so it
	// reflects only THIS invocation's turns.
	gs.LastError = ""
	gs.LastErrorTyped = nil

	for gs.Status == goal.StatusActive {
		if ctx.Err() != nil {
			// Cancelled (user CancelTask or app shutdown): break WITHOUT
			// terminalizing — the goal stays active and the manager layer
			// decides (user cancel abandons it, shutdown leaves it resumable).
			// The orchestrator cannot tell the two apart.
			break
		}

		// Resume contract: the first iteration CONTINUES the interrupted turn
		// (already charged before the pause) — no re-charge per pause/resume cycle.
		firstResumedTurn := resumeContinuation && !consumedResumeTurn
		consumedResumeTurn = true
		turn := gs.TurnCount + 1
		if firstResumedTurn && gs.TurnCount > 0 {
			turn = gs.TurnCount
		}
		// Charge up front so the per-turn budget line renders the CURRENT turn
		// (an after-run increment rendered "turn 0" for every turn). A retried
		// errored turn charges again: the increment is at the top of the loop.
		gs.TurnCount = turn
		o.logInfo("goal_loop: starting turn", "turn", turn, "remediation", gs.Remediation != nil)
		// Phase marker (ADR-161 D6): a resumed loop's FIRST iteration
		// CONTINUES the interrupted turn (turn_continued, ADR-160); every
		// other iteration is a turn entry — fresh, after a rejection (the
		// remediation flag says whether this iteration threads the fix
		// directive), or a retried errored turn re-entering the loop top.
		// Exactly one marker per entry, at the loop's own transition point.
		if firstResumedTurn {
			o.emitGoalPhase(gs, turn, goalPhaseTurnContinued, nil)
		} else {
			o.emitGoalPhase(gs, turn, goalPhaseTurnStarted, map[string]any{"remediation": gs.Remediation != nil})
		}

		// A resumed loop's FIRST iteration CONTINUES the interrupted one, so
		// it inherits that iteration's partial change scope: the carry
		// persisted at the interruption (goal.GoalTurnScopeCarry — see the
		// pause branches below) merges into this iteration's verification
		// gate, because the fresh baseline and counter below observe only
		// POST-resume work and the interrupted segment's mutations would
		// otherwise vanish from the adjudicated scope (a delta pass weighs a
		// wrongly empty scope as a reject signal). Consumed here, not
		// persisted further: a deeper iteration is a NEW turn with its own
		// scope; a pause of THIS iteration re-carries the merged partial.
		var carriedScope *goalTurnScope
		if firstResumedTurn && gs.TurnScopeCarry != nil {
			carriedScope = carryToScope(gs.TurnScopeCarry)
			gs.TurnScopeCarry = nil
			o.logDebug("goal_loop: resuming with a carried turn scope",
				"turn", turn, "carried_paths", len(carriedScope.Paths), "carried_incomplete", carriedScope.Incomplete)
		}

		// The iteration's task message: the ORIGINAL request by default; the
		// remediation directive for the iteration immediately following a
		// journaled rejection (installed by the reject branch below, restored
		// from persistence on a mid-iteration pause). The stored directive is
		// clean — the attachment augmentation is (re-)applied here per
		// iteration, because the "## Attached files" section is the only place
		// the model learns an attachment_id and every iteration, remediation
		// or not, must carry it.
		taskMessage := message
		if gs.Remediation != nil {
			taskMessage = o.augmentWithAttachments(gs.Remediation.Message, bb)
		}

		// Build per-turn deps with the counting wrapper (the anti-spin tally).
		// The history each iteration sees is CUMULATIVE: the entry snapshot
		// plus the goal run's accumulated trajectory (gs.Conversation — every
		// finished iteration's final answer and every verifier verdict
		// message). Iterations share one growing context window instead of
		// re-seeing the bare entry snapshot (goal-mode.md, accumulated
		// trajectory). The original request itself is threaded per iteration
		// as the task message (the `taskMessage` argument below), except the
		// remediation iteration, which threads the fix directive.
		turnHistory := appendGoalConversation(conversationHistory, gs.Conversation)
		deps := o.buildConductorDeps(turnHistory, nil)
		counter := &turnUsageCounter{}
		deps.toolExec = &countingToolExec{inner: deps.toolExec, counter: counter}
		// Change-scope baseline: the git observation the post-turn comparison
		// diffs against, taken before the turn runs because the pre-turn
		// content hashes of already-dirty files are unrecoverable afterwards.
		// Skipped when verification is off — the verification gate is the
		// scope's only consumer.
		baseline := goalGitBaseline{}
		if o.config.GoalLoop.Verification != "off" {
			baseline = o.takeGoalGitBaseline(ctx)
		}
		// verify-on-edit runs on goal-loop turns like on any CODE-task
		// Conductor run. The suppression this line used to carry predates
		// the finish-terminal verdict protocol: its rationale (commit
		// cc94a40b) was that mechanical verification "would duplicate what
		// the executor of the underlying task already reports" — the
		// self-declared verdict channel that reasoning depended on no longer
		// exists, and specs/domains/verify-on-edit.md names no reason for the
		// goal-loop suppression independent of that verdict protocol (its
		// suppression-point listing carries no rationale at all). A goal
		// turn's edits are ordinary CODE-task edits; the mode gate
		// (verifyOnEditForMode) still suppresses CHAT runs.

		toolCalls, execResult, terr := turnRunner(
			WithGoalState(ctx, gs),
			turn, taskMessage, bb, availableTools, plansDir, turnHistory, deps,
		)

		// Mid-turn pause (universal signal): break, goal stays ACTIVE — the
		// conductor already flushed the partial trajectory, so Resume seeds
		// the checkpoint and continues the interrupted turn. Detected before
		// the finish/anti-spin logic so a paused idle turn is never
		// misclassified as blocked_idle.
		if execResult != nil && execResult.Status == conductor.ExecutionStatusPaused {
			o.logInfo("goal_loop: paused by signal mid-turn (goal stays active)", "turn", gs.TurnCount)
			o.carryInterruptedGoalTurnScope(ctx, gs, baseline, counter, carriedScope)
			o.emitGoalPaused(gs, turn)
			paused = true
			break
		}
		// Cancelled mid-turn: same contract as the top-of-loop break (goal
		// stays active, manager decides). Checked before the outcome logic so
		// a cancel takes precedence. A cancel is not a turn failure — clear
		// any retry's error marker, or goalLoopResult would report it as
		// "stopped after a turn error".
		if ctx.Err() != nil {
			gs.LastError = ""
			gs.LastErrorTyped = nil
			// A shutdown-cancelled task stays resumable and its resume
			// continues THIS interrupted iteration — carry the partial scope
			// exactly like the pause above.
			o.carryInterruptedGoalTurnScope(ctx, gs, baseline, counter, carriedScope)
			break
		}
		// Turn error: branched BEFORE the outcome logic — an errored turn is
		// never blocked_idle or a bare "partial". Retried a bounded number of
		// times (never past the budget: a retry spends a real turn), then the
		// loop halts leaving the goal ACTIVE with the cause recorded — a
		// resumable failure a later Resume retries. See specs/domains/goal-mode.md.
		if terr != nil {
			gs.LastError = terr.Error()
			// The error VALUE rides along for goalLoopResult → HandleResult.Err
			// (the manager's auto-retry classifier, ADR-065); only the final,
			// halt-deciding error matters — a cleaned retry resets both below.
			gs.LastErrorTyped = terr
			consecutiveErrors++
			budgetSpent := goalTurnBudgetSpent(gs)
			if consecutiveErrors <= goalTurnMaxErrorRetries && !budgetSpent {
				o.logInfo("goal_loop: turn errored, retrying", "turn", turn, "attempt", consecutiveErrors, "max_retries", goalTurnMaxErrorRetries, "error", terr)
				// A retried turn reports progress like any other; `continue`
				// skips only the tail budget check (already honoured above).
				o.emitGoalProgress(ctx, gs)
				o.emitGoalStatus(ctx, gs, nil)
				continue
			}
			o.logInfo("goal_loop: turn errored, halting as a resumable failure", "turn", turn, "attempts", consecutiveErrors, "budget_spent", budgetSpent, "error", terr)
			// The halted turn's resume retries THIS iteration from its
			// checkpoint ("resume to retry from the checkpoint"), so the
			// errored iteration's partial scope carries like a pause's.
			o.carryInterruptedGoalTurnScope(ctx, gs, baseline, counter, carriedScope)
			o.emitGoalStatus(ctx, gs, nil)
			break
		}
		consecutiveErrors = 0
		gs.LastError = ""
		gs.LastErrorTyped = nil

		// The remediation directive has been CONSUMED by this iteration: the
		// next iteration threads the ORIGINAL request again (the verdict
		// message — with its findings — stays in the accumulated trajectory,
		// and a new rejection below installs a fresh directive). Cleared only
		// here, never at the iteration's start: a mid-iteration pause or an
		// errored retry skips this point, so the resumed or retried iteration
		// re-renders the directive.
		gs.Remediation = nil

		// A turn that ended via `finish` (ExecutionStatusSuccess) is the
		// turn's terminal and a met CLAIM: the finish answer is the final
		// report, re-checked by the independent verifier. Any other
		// non-errored outcome (a step-limit iteration, Status partial)
		// simply hands control to the next iteration — the loop, not the
		// agent, owns the turn boundary.
		finished := execResult != nil && execResult.Status == conductor.ExecutionStatusSuccess

		// The anti-spin rule below needs to know whether the PRIOR
		// iteration's claim was rejected; the rejection journal (persistent,
		// cumulative) answers that — the most recent entry rejected the
		// immediately-preceding iteration's claim.
		rejectedLastTurn := gs.RejectedInPriorIteration(turn)

		// adjudication carries THIS iteration's verification outcome into the
		// bottom-of-loop goal_status emission (nil = no adjudication this
		// iteration; the terminal branches emit directly with theirs).
		var adjudication *goalVerification

		if finished {
			// Anti-spin v2: a finish with ZERO working tool calls immediately
			// after a rejected claim is a spin loop (finish → reject →
			// finish with no work between) — halt as blocked_idle instead of
			// burning the remaining turns re-claiming the same no-work report.
			// The FIRST turn of a resumed loop is exempt (goal-mode.md, the
			// anti-spin resume exception): the tally counts only post-resume
			// calls, so the interrupted turn's pre-pause work is invisible
			// here — the claim goes to the verifier, and its rejection both
			// journals the attempt and re-arms this rule for the next turn of
			// the same invocation.
			if toolCalls == 0 && rejectedLastTurn && !firstResumedTurn {
				gs.Status = goal.StatusBlockedIdle
				o.logInfo("goal_loop: blocked_idle (finish with zero tool calls right after a rejected claim)", "turn", turn)
				o.emitGoalStatus(ctx, gs, nil)
				break
			}

			// The claimed verdict is synthesized from the finish report: the
			// executor self-declares nothing — the report is an UNVERIFIED
			// met claim the verification gate adjudicates.
			v := &goal.Verdict{
				Status:     "met",
				Reason:     execResultOutput(execResult),
				DeclaredAt: time.Now(),
			}
			gs.LastVerdict = v
			// Phase marker (ADR-161 D6): the finish report became the claim —
			// emitted once per adjudication, before the gate resolves the
			// verifier. `attempt` is the claim's 1-based ordinal in the chain
			// (1 = the first claim of the run, +1 per journaled rejection).
			o.emitGoalPhase(gs, turn, goalPhaseClaimSubmitted, map[string]any{
				"attempt": len(gs.Rejections) + 1,
			})
			// The iteration's final answer enters the accumulated trajectory
			// BEFORE the verdict message: the next iteration (and a resumed
			// run) sees [prior iterations' answers, verdict messages…] in
			// order. A rejected claim keeps the answer for context — the
			// verdict message that follows it names what was wrong.
			if answer := execResultOutput(execResult); answer != "" {
				gs.Conversation = append(gs.Conversation, llm.Message{Role: "assistant", Content: answer})
			}
			// Independent verification gate (specs/domains/goal-mode.md):
			// "off" or a nil verifier terminates as met on the agent's
			// word; otherwise the isolated verifier pass adjudicates —
			// confirmed → met; rejected → a synthesized not_met verdict
			// replaces the claim and the loop CONTINUES without re-charging
			// the turn; blocked → the goal is unachievable as formulated and
			// the loop HALTS as resumable-blocked (the ONLY path to a blocked
			// completion). A rejected claim never terminates the goal as met.
			verificationMode := o.config.GoalLoop.Verification
			if verificationMode == "off" {
				gs.Status = goal.StatusMet
				o.logInfo("goal_loop: goal met (verification off)", "turn", turn)
				o.emitGoalStatus(ctx, gs, &goalVerification{marker: "off"})
				break
			}
			verifier := o.resolveGoalVerifier()
			if verifier == nil {
				// Defensive: a nil seam with verification enabled terminates
				// as met on the report's word (same as "off") — but marked
				// "no_verifier", never "confirmed": no verifier ran, so no
				// verdict card exists, and the frontend keeps the "Goal met"
				// status notice for this path exactly as for "off" (ADR-161
				// D5: the card replaces the notice only where a card is).
				gs.Status = goal.StatusMet
				o.logInfo("goal_loop: goal met (no verifier configured)", "turn", turn)
				o.emitGoalStatus(ctx, gs, &goalVerification{marker: "no_verifier"})
				break
			}
			// The turn's change scope — git diff ∪ mutation trace — computed
			// here (the verification gate is its only consumer) and threaded
			// to the verifier via the context; an incomplete scope forces the
			// escalated verification mode (goalVerificationModeForTurn). A
			// resumed continuation of an interrupted iteration MERGES the
			// carried pre-pause segment (see the carry consumption at the top
			// of the loop) — its mutations are invisible to this invocation's
			// fresh baseline/counter, and the adjudicated scope must cover the
			// WHOLE iteration, not only its post-resume half.
			turnScope := o.computeGoalTurnScope(ctx, baseline, counter)
			if carriedScope != nil {
				turnScope = mergeGoalTurnScopes(carriedScope, turnScope)
			}
			o.logDebug("goal_loop: turn change scope",
				"turn", turn, "touched", len(turnScope.Paths),
				"git_usable", turnScope.GitUsable, "bash_used", turnScope.BashUsed,
				"incomplete", turnScope.Incomplete,
				"carried", carriedScope != nil)
			// The adjudication's verification pass, under its bounded error
			// retry (ADR-161 §1). A phase from an earlier adjudication cannot
			// exist here (a resumed pass clears it before handing over, a
			// pause keeps the loop suspended), but the fresh adjudication is
			// explicit about it: the FIRST attempt is a fresh pass.
			gs.PendingVerification = nil
			scopedCtx := withGoalTurnScope(ctx, turnScope)
			report := execResultOutput(execResult)
			passStartedAt := time.Now()
			attempt := 0
			outcome, verr := o.verifyWithRetry(ctx, func() (*tools.VerificationOutcome, error) {
				attempt++
				// The pass's shape: the per-turn verification mode (after the
				// incomplete-scope escalation) and the pass mode, resolved
				// exactly as the pass resolves them — a fresh attempt from the
				// gate's context (the resolvers are pure), a retry from the
				// phase marker. A retry RESUMES the errored attempt: the phase
				// marker carries the pass shape (the production seam reads it
				// and seeds the Conductor from the checkpoint the errored pass
				// wrote — ADR-160 §3) so the retry is the SAME pass continued,
				// never a fresh re-derivation, a new generator turn or a budget
				// re-charge.
				phase := pendingVerificationFor(scopedCtx, gs, turn, passStartedAt)
				if attempt > 1 {
					phase.Resumes = attempt - 1
					gs.PendingVerification = phase
				}
				// Phase marker (ADR-161 D6): one per pass entry — the fresh
				// pass (attempt 1) and each bounded retry (resumed=true, the
				// same pass continued from its checkpoint). `attempt` is the
				// pass's 1-based attempt ordinal, the id's discriminator.
				o.emitGoalPhase(gs, turn, goalPhaseVerificationStarted, map[string]any{
					"attempt":   attempt,
					"mode":      phase.VerificationMode,
					"pass_mode": phase.PassMode,
					"resumed":   attempt > 1,
				})
				return verifier(scopedCtx, gs, v, message, report, bb, availableTools, deps)
			})
			// A pause inside the verification pass INTERRUPTED it — the
			// condition was neither confirmed nor refuted. Suspend the
			// request (goal stays ACTIVE; Resume CONTINUES the verifier pass
			// from its checkpoint — resumeGoalVerification, ADR-160 §3);
			// never synthesize not_met from an interrupted pass. Checked
			// before the verdict/error branches for exactly that reason.
			// The gate's ALREADY-COMPUTED scope carries (the resumed pass's
			// context no longer holds the finished turn's scope) and the
			// phase marker records WHICH pass was interrupted and how it was
			// shaped, so the resumed pass re-renders the same directive.
			if isPaused(verr) {
				o.logInfo("goal_loop: verifier paused by signal (goal stays active)", "turn", turn)
				gs.TurnScopeCarry = scopeToCarry(turnScope)
				// The phase marker names WHICH pass was interrupted and how it
				// was shaped; a retried pass keeps the resume count its retry
				// installed (the closure's phase), so the resumed pass's
				// attempt ordinal (Resumes+1) stays distinct from the retries'.
				phase := pendingVerificationFor(scopedCtx, gs, turn, passStartedAt)
				if prior := gs.PendingVerification; prior != nil {
					phase.Resumes = prior.Resumes
				}
				gs.PendingVerification = phase
				o.emitGoalPaused(gs, turn)
				paused = true
				break
			}
			// Verifier error (ADR-161 §1): the pass errored (LLM/transport/
			// budget) or ended without a verdict, and the bounded retry above
			// is exhausted (or cancelled) — the verifier JUDGED NOTHING, so
			// this is never a verdict: no goal_verdict, no not_met, no journal
			// entry, no verdict message, no remediation directive.
			if verr != nil && outcome == nil {
				// The pass checkpointed its own trajectory; the phase marker
				// keeps the adjudication pending so a later Resume re-enters
				// THIS pass (ADR-160 §3), not the finished generator turn, and
				// the gate's already-computed scope carries to it.
				gs.TurnScopeCarry = scopeToCarry(turnScope)
				if gs.PendingVerification == nil {
					gs.PendingVerification = pendingVerificationFor(scopedCtx, gs, turn, passStartedAt)
				}
				if ctx.Err() != nil {
					// Cancel/shutdown during the pass: no retry, no failure
					// row, no verdict — break like the mid-turn cancel above
					// (the manager decides abandon vs resumable).
					gs.LastError = ""
					gs.LastErrorTyped = nil
					o.logInfo("goal_loop: verification pass cancelled (goal stays active)", "turn", turn, "error", verr)
					break
				}
				// Retries exhausted: a RESUMABLE FAILURE — the typed cause on
				// gs.LastError (→ HandleResult.Err for the manager's
				// auto-retry classifier), the goal left ACTIVE so a later
				// Resume retries the pass from its checkpoint.
				gs.LastError = verr.Error()
				gs.LastErrorTyped = verr
				o.logWarn("goal_loop: verification pass errored past its bounded retry, halting as a resumable failure",
					"turn", turn, "attempts", attempt, "max_retries", goalVerificationMaxErrorRetries, "error", verr)
				o.emitGoalStatus(ctx, gs, nil)
				break
			}
			// A verdict (declared, or the "off"/nil-seam confirmation): the
			// adjudication is over, so no pass phase outlives it.
			gs.PendingVerification = nil
			// Confirmed → met, blocked → the resumable halt, anything else →
			// the journaled rejection with the remediation directive: the ONE
			// adjudication body, shared with the resumed verifier pass so a
			// verdict settles identically whichever path produced it.
			var done bool
			adjudication, done = o.settleGoalVerification(ctx, gs, turn, outcome, verr)
			if done {
				break
			}
			// Fall through WITHOUT re-incrementing the turn counter (this
			// turn already counted) so a rejected claim is retried next
			// turn; goal_status is emitted by the bottom-of-loop pair —
			// emitting here would double-emit (there is no break).
		} else {
			// Anti-spin: zero working tool calls WITHOUT a finish is an idle
			// turn — halt as blocked_idle rather than spin. Exception (resume
			// continuity): the first turn of a RESUMED loop tolerates idleness
			// (the interrupted turn's work lives in the seeded checkpoint),
			// bounded to that one turn; without budget headroom it still
			// terminates as exhausted.
			if toolCalls == 0 {
				if firstResumedTurn {
					if goalTurnBudgetSpent(gs) {
						gs.Status = goal.StatusExhausted
						o.logInfo("goal_loop: idle resumed turn with no budget headroom (exhausted)", "turn", turn)
						o.emitGoalStatus(ctx, gs, nil)
						break
					}
					o.logInfo("goal_loop: idle first resumed turn tolerated (goal stays active)", "turn", turn)
					o.emitGoalProgress(ctx, gs)
					o.emitGoalStatus(ctx, gs, nil)
					continue
				}
				gs.Status = goal.StatusBlockedIdle
				o.logInfo("goal_loop: blocked_idle (zero tool calls, no finish)", "turn", turn)
				o.emitGoalStatus(ctx, gs, nil)
				break
			}
			// A step-limit iteration (or any other unfinished outcome) with
			// real work done: keep iterating — the next turn continues with
			// the accumulated context. The iteration's partial output (the
			// model's latest progress text) enters the accumulated trajectory
			// so consecutive unfinished iterations are not amnesiac about
			// each other; an empty partial contributes nothing.
			if partial := execResultOutput(execResult); partial != "" {
				gs.Conversation = append(gs.Conversation, llm.Message{
					Role: "assistant",
					Content: fmt.Sprintf(
						"[Goal iteration %d reached its step limit — partial progress, not a final answer]:\n%s",
						turn, partial),
				})
			}
		}

		if goalTurnBudgetSpent(gs) {
			gs.Status = goal.StatusExhausted
			o.logInfo("goal_loop: turn budget exhausted", "turn", gs.TurnCount, "max", gs.Budget.MaxTurns)
			o.emitGoalStatus(ctx, gs, adjudication)
			break
		}

		o.emitGoalProgress(ctx, gs)
		o.emitGoalStatus(ctx, gs, adjudication)
	}
	return gs, paused
}

// pendingVerificationFor builds the phase marker a verifier pause installs on
// the goal state (ADR-160 §3): WHICH pass was interrupted (the charged turn
// and the adjudication counter) and how it was shaped — the per-turn
// verification mode (after the incomplete-scope escalation) and the pass
// mode, resolved exactly as the pass resolved them, over the gate's
// already-computed scope (scopedCtx carries it). The resumed pass re-renders
// its directive from this record instead of re-deriving the shape from a
// context that no longer holds the finished turn's scope.
func pendingVerificationFor(scopedCtx context.Context, gs *goal.GoalState, turn int, startedAt time.Time) *goal.GoalPendingVerification {
	mode, escalated := goalVerificationModeForTurn(scopedCtx, gs)
	return &goal.GoalPendingVerification{
		Turn:             turn,
		Attempt:          len(gs.Rejections),
		VerificationMode: mode,
		PassMode:         goalVerificationPassModeForTurn(scopedCtx, gs),
		Escalated:        escalated,
		StartedAt:        startedAt,
	}
}

// verifyWithRetry runs ONE adjudication's verification pass under the bounded
// error retry of ADR-161 §1. A pass that reports an error — a wrapped
// verificationPassError, ErrVerificationNoVerdict, or a seam that returns
// neither an outcome nor an error (no verdict by construction) — is retried
// at most goalVerificationMaxErrorRetries times through pass(), which owns
// what a retry IS: the gate resumes the errored attempt from its checkpoint
// through the PendingVerification phase, the resumed-pass path re-runs its own
// resumed pass. Never retried: the pause sentinel (the loop suspends instead),
// a declared outcome (a recorded verdict stands, whatever came after it), and
// a cancelled context (no retry, no failure row — the caller's cancel
// branch). The last error is returned as-is for the caller's failure branch,
// so the halt carries the typed cause.
func (o *Orchestrator) verifyWithRetry(ctx context.Context, pass func() (*tools.VerificationOutcome, error)) (*tools.VerificationOutcome, error) {
	for attempts := 1; ; attempts++ {
		outcome, verr := pass()
		if outcome == nil && verr == nil {
			// A verifier seam that returned nothing judged nothing: the
			// no-verdict failure, so the loop can never settle a verdict-less
			// adjudication as a rejection.
			verr = fmt.Errorf("%w: the verifier returned neither an outcome nor an error", ErrVerificationNoVerdict)
		}
		if verr == nil || outcome != nil || isPaused(verr) || ctx.Err() != nil {
			return outcome, verr
		}
		if attempts > goalVerificationMaxErrorRetries {
			o.logWarn("goal_loop: verification pass errored past its bounded retry",
				"attempts", attempts, "max_retries", goalVerificationMaxErrorRetries, "error", verr)
			return outcome, verr
		}
		o.logInfo("goal_loop: verification pass errored, retrying the pass from its checkpoint",
			"attempt", attempts, "max_retries", goalVerificationMaxErrorRetries, "error", verr)
	}
}

// settleGoalVerification applies ONE adjudication's outcome to the goal — the
// verdict body shared by the verification gate in runGoalTurns and the
// resumed verifier pass (resumeGoalVerification), so a verdict settles
// identically whichever path produced it:
//
//   - confirmed → StatusMet (terminal), the verifier's reason + evidence
//     riding the goal_status snapshot;
//   - blocked → StatusBlockedIdle, the resumable halt: the user-addressed
//     verdict message enters the accumulated trajectory and a goal_verdict is
//     persisted (deliberately NOT journaled — the journal counts rejected
//     "met" claims, and unachievability is a different finding);
//   - a DECLARED non-confirmed verdict (an explicit reject) → a REJECTION:
//     journaled (gs.Rejections, the verdict's structured findings riding the
//     entry), the verdict message appended to the trajectory, goal_verdict
//     emitted, and the remediation directive installed for the NEXT iteration.
//
// A pause never reaches this body (the caller suspends first), and neither
// does a verifier error: a pass that errored or ended without a verdict is
// retried and then halts as a resumable failure (ADR-161 §1), so a rejection
// settled here always carries the verifier's own words — never a verdict
// nobody issued. (A nil outcome is still settled as a rejection with the
// default reason: a defensive shape for an injected seam, unreachable from
// the production gate.) Returns the
// adjudication marker for the goal_status emission at this beat and whether
// the loop HALTS on the verdict (confirmed/blocked); a rejection returns
// false so the loop continues without re-charging the turn. The claim (the
// finish report) is gs.LastVerdict on entry — its evidence is the default
// the verifier's structured outcome overrides. See specs/domains/goal-mode.md.
func (o *Orchestrator) settleGoalVerification(ctx context.Context, gs *goal.GoalState, turn int, outcome *tools.VerificationOutcome, verr error) (*goalVerification, bool) {
	v := gs.LastVerdict
	if outcome != nil && outcome.Confirmed {
		gs.Status = goal.StatusMet
		o.logInfo("goal_loop: goal met (verification confirmed)", "turn", turn)
		// goal_verdict is emitted for `met` too (ADR-161 D5): the same
		// dedicated event, payload shape and deterministic card id as a
		// rejection — the pinned "met" card replaces the former "Goal met"
		// status notice, so the single most important line of a goal session
		// survives collapsed work blocks and reloads. The verifier's own
		// reason is the card's text. NOT journaled (the journal counts
		// rejected claims) and NOT appended to the trajectory (the loop
		// terminates on met — there is no next iteration to read it).
		o.emitGoalVerdict(gs, goal.GoalRejection{
			Attempt:  turn,
			Reason:   outcome.Reason,
			Evidence: outcome.Evidence,
			Findings: outcome.Findings,
			At:       time.Now(),
		}, "met")
		// The verifier's structured outcome (reason + evidence)
		// rides the goal_status snapshot so the UI shows WHY the
		// goal was confirmed, next to the claimed report
		// (gs.LastVerdict.Reason).
		o.emitGoalStatus(ctx, gs, &goalVerification{marker: "confirmed", reason: outcome.Reason, evidence: outcome.Evidence})
		return nil, true
	}
	// BLOCKED: the verifier judged the goal UNACHIEVABLE AS
	// FORMULATED — the only route to a blocked completion. A
	// resumable halt (blocked_idle: the user must reformulate the
	// goal or remove the external blocker; Resume re-enters the
	// loop), with the verdict message appended to the accumulated
	// trajectory (a resumed run sees WHY the goal was judged
	// unachievable) and persisted as a goal_verdict chat message.
	// Deliberately NOT journaled into gs.Rejections: the journal
	// counts rejected "met" claims (anti-spin + the progress line's
	// rejected-K count), and unachievability is a different finding.
	if outcome != nil && outcome.Blocked {
		blockReason := goalVerifierDefaultBlockedReason
		blockEvidence := evidenceOf(v)
		if strings.TrimSpace(outcome.Reason) != "" {
			blockReason = outcome.Reason
		}
		if len(outcome.Evidence) > 0 {
			blockEvidence = outcome.Evidence
		}
		gs.LastVerdict = &goal.Verdict{
			Status:     "blocked",
			Reason:     blockReason,
			Evidence:   blockEvidence,
			DeclaredAt: time.Now(),
		}
		blocked := goal.GoalRejection{
			Attempt:  turn,
			Reason:   blockReason,
			Evidence: blockEvidence,
			At:       time.Now(),
		}
		gs.Conversation = append(gs.Conversation, llm.Message{
			Role:    "user",
			Content: goalBlockedVerdictMessageText(blocked),
		})
		gs.Status = goal.StatusBlockedIdle
		o.emitGoalVerdict(gs, blocked, "blocked")
		o.emitGoalStatus(ctx, gs, &goalVerification{marker: "blocked"})
		if verr != nil {
			o.logInfo("goal_loop: goal blocked by verifier (verifier error)", "turn", turn, "error", verr, "reason", blockReason)
		} else {
			o.logInfo("goal_loop: goal blocked by verifier (unachievable as formulated)", "turn", turn, "reason", blockReason)
		}
		return nil, true
	}
	// Rejected: journal the rejection, append the verdict message to
	// the accumulated trajectory (the persistent feedback the next
	// iteration and every later iteration see — the review-loop
	// pattern: feedback as a user message), and persist a chat
	// message (goal_verdict) so the verdict is visible in the chat
	// stream after a restart. The claimed report is kept for context.
	// The verifier's structured findings (declare_verification's
	// findings[]) ride the journal entry and the verdict message's
	// checklist — the next iteration gets an addressable list of
	// unmet expectations, not only prose.
	rejectReason := goalVerifierDefaultRejectReason
	rejectEvidence := evidenceOf(v)
	var rejectFindings []goal.GoalFinding
	if outcome != nil {
		if strings.TrimSpace(outcome.Reason) != "" {
			rejectReason = outcome.Reason
		}
		if len(outcome.Evidence) > 0 {
			rejectEvidence = outcome.Evidence
		}
		if len(outcome.Findings) > 0 {
			rejectFindings = outcome.Findings
		}
	}
	gs.LastVerdict = &goal.Verdict{
		Status:     "not_met",
		Reason:     rejectReason,
		Evidence:   rejectEvidence,
		DeclaredAt: time.Now(),
	}
	rejection := goal.GoalRejection{
		Attempt:  turn,
		Reason:   rejectReason,
		Evidence: rejectEvidence,
		Findings: rejectFindings,
		At:       time.Now(),
	}
	gs.Rejections = append(gs.Rejections, rejection)
	gs.Conversation = append(gs.Conversation, llm.Message{
		Role:    "user",
		Content: goalVerdictMessageText(rejection),
	})
	o.emitGoalVerdict(gs, rejection, "not_met")
	// Install the remediation directive for the NEXT iteration: its
	// task message becomes the fix directive built from THIS
	// rejection (reason + findings) — the original request stays in
	// the entry snapshot, on the blackboard (task output, finalize
	// and the verifier's seeded context read it there) and in the
	// verifier call above. Persisted with the goal state, so a pause
	// before or during the remediation iteration restores the
	// directive on resume; a new rejection replaces it.
	gs.Remediation = &goal.GoalRemediation{
		Attempt: turn,
		Message: goalRemediationDirective(rejection),
	}
	if verr != nil {
		o.logInfo("goal_loop: met claim rejected by verifier (verifier error)", "turn", turn, "error", verr, "reason", rejectReason)
	} else {
		o.logInfo("goal_loop: met claim rejected by verifier", "turn", turn, "reason", rejectReason)
	}
	return &goalVerification{marker: "rejected"}, false
}

// evidenceOf returns a verdict's evidence, nil-safe (the claim is nil on an
// injected verifier that never saw one).
func evidenceOf(v *goal.Verdict) []goal.GoalEvidence {
	if v == nil {
		return nil
	}
	return v.Evidence
}

// appendGoalConversation composes the history one goal iteration sees: the
// entry snapshot (the session's prior dialogue) followed by the goal run's
// accumulated trajectory. The result is a fresh slice — neither input is
// mutated (buildConductorDeps stores the slice, so aliasing the entry
// snapshot would let a later append corrupt it).
func appendGoalConversation(entry, conversation []llm.Message) []llm.Message {
	if len(conversation) == 0 {
		return entry
	}
	combined := make([]llm.Message, 0, len(entry)+len(conversation))
	combined = append(combined, entry...)
	combined = append(combined, conversation...)
	return combined
}

// goalVerification is one adjudication outcome of a "met" claim, threaded
// from the verification gate into the goal_status emission at exactly the
// beat where the adjudication happened. The marker is "confirmed" |
// "rejected" | "blocked" | "off"; reason and evidence carry the verifier's
// structured outcome on confirmation (the blocked verdict's reason rides the
// verdict payload — gs.LastVerdict — instead).
type goalVerification struct {
	marker   string
	reason   string
	evidence []goal.GoalEvidence
}

// goalVerdictMessageText renders the rejection's verdict message — the
// persistent feedback the verifier's rejection hands to the NEXT iteration
// (appended to the accumulated trajectory as a user message, mirroring the
// review-loop feedback pattern) and persisted as a goal_verdict chat message.
// The rejection's structured findings render as a NUMBERED CHECKLIST keyed by
// each finding's id (the addressable "fix F1, F2, …" list the next iteration
// works through); evidence references point at the concrete artifacts the
// verifier inspected. A findings-less (prose-only) rejection keeps the legacy
// shape — reason + evidence references, no checklist.
func goalVerdictMessageText(r goal.GoalRejection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The independent verifier rejected attempt %d: %s. Address these findings before your next `finish` — re-submitting the same report without new work will be rejected again.", r.Attempt, r.Reason)
	appendGoalFindingChecklist(&b, r.Findings)
	appendGoalEvidenceRefs(&b, r.Evidence)
	return b.String()
}

// appendGoalFindingChecklist renders a rejection's structured findings as a
// numbered checklist — one entry per finding, keyed by the finding's id so
// the message (and the user reading it) can reference "F1"/"F2" unambiguously.
// Ref names what was checked; expected states what the claim asserted should
// hold there. A nil/empty findings slice renders nothing (legacy rejections
// keep their prose-only shape).
func appendGoalFindingChecklist(b *strings.Builder, findings []goal.GoalFinding) {
	for i, f := range findings {
		fmt.Fprintf(b, "\n%d. [%s] %s", i+1, f.ID, f.Summary)
		if f.Ref != "" {
			fmt.Fprintf(b, " (%s)", f.Ref)
		}
		if f.Expected != "" {
			fmt.Fprintf(b, " — expected: %s", f.Expected)
		}
	}
}

// goalRemediationDirective renders the remediation task message the loop
// threads as the NEXT iteration's task message after a journaled rejection:
// a fix directive built from the rejection's reason and findings — NOT the
// original request (which stays in the entry snapshot, on the blackboard and
// in the verifier's context; only the remediation iteration's task message
// is swapped). The directive scopes the iteration to fixing the named
// findings (surgical changes, not a re-implementation), forbids
// self-verification (the independent verifier re-adjudicates the next finish
// report — the executor's job is the fix, not the verdict) and encourages an
// EARLY finish once the findings are addressed. A findings-less (prose-only)
// rejection directs the iteration at its reason.
func goalRemediationDirective(r goal.GoalRejection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "REMEDIATION iteration for this goal: the independent verifier rejected your last finish report (attempt %d).", r.Attempt)
	if strings.TrimSpace(r.Reason) != "" {
		fmt.Fprintf(&b, " Rejection reason: %s.", r.Reason)
	}
	b.WriteString("\n\nThis iteration's task is to FIX the verifier's findings — not to redo the whole task from scratch, and not to re-verify the goal: an independent verifier re-checks your next finish report, so your job is the fix, not the verdict.")
	if len(r.Findings) > 0 {
		b.WriteString("\n\nFindings to fix:")
		appendGoalFindingChecklist(&b, r.Findings)
	} else {
		b.WriteString("\n\nThe rejection carried no structured findings — address the rejection reason above.")
	}
	b.WriteString("\n\nAs soon as the findings are addressed, call `finish` EARLY with what you changed and what you actually observed (real file paths, command output, test results). Re-submitting the same report without new work will be rejected again.")
	return b.String()
}

// goalBlockedVerdictMessageText renders the blocked verdict's message: the
// loop HALTS as resumable-blocked on it, so the message addresses the USER
// (what makes the goal unachievable, what would unblock it) while still
// entering the accumulated trajectory — a RESUMED run sees the assessment
// and knows the judgment it must answer with new information, not a
// re-submission of the same claim.
func goalBlockedVerdictMessageText(r goal.GoalRejection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The independent verifier assessed the goal as BLOCKED: %s. The goal cannot be met as formulated — user action is required to reformulate the goal or remove the blocker. Resume the goal only after the blocker is addressed.", r.Reason)
	appendGoalEvidenceRefs(&b, r.Evidence)
	return b.String()
}

// goalMetVerdictMessageText renders the CONFIRMED verdict's message — the
// text of the pinned "met" verdict card (ADR-161 D5): the verifier's own
// reason for confirming the claim, with the artifacts it inspected. Unlike
// a rejection or a blocked verdict it is NOT injected into the accumulated
// trajectory — the loop terminates on met, so there is no next iteration to
// read it; the chat row is its only reader-facing surface. A reason-less
// confirmation (an injected seam — declare_verification requires a reason)
// keeps the bare confirmation sentence.
func goalMetVerdictMessageText(r goal.GoalRejection) string {
	var b strings.Builder
	fmt.Fprintf(&b, "The independent verifier confirmed attempt %d: the goal's success condition is met.", r.Attempt)
	if strings.TrimSpace(r.Reason) != "" {
		fmt.Fprintf(&b, " %s", r.Reason)
	}
	appendGoalEvidenceRefs(&b, r.Evidence)
	return b.String()
}

// appendGoalEvidenceRefs renders a verdict message's evidence references —
// the concrete artifacts the verifier inspected, one bullet per entry.
func appendGoalEvidenceRefs(b *strings.Builder, evidence []goal.GoalEvidence) {
	for _, ev := range evidence {
		if ev.Summary != "" {
			fmt.Fprintf(b, "\n- %s %s — %s", ev.Type, ev.Ref, ev.Summary)
		} else {
			fmt.Fprintf(b, "\n- %s %s", ev.Type, ev.Ref)
		}
	}
}

// execResultOutput extracts the turn's work product: the FULL finish answer
// (Output — the finish tool's answer argument, the executor's final report)
// preferred; Summary (the model's final assistant text on a host stop-tool
// run) only when Output is empty; nil → "". The work product is what the
// claimed verdict's reason renders into the directive, what the accumulated
// trajectory keeps per finished iteration, and what the verifier seeds onto
// its fresh blackboard via SetFinalResult so its read_final_result returns
// the real work — the finish answer itself, never the Summary preamble that
// precedes a stop-tool call. See specs/domains/goal-mode.md (independent
// verification).
func execResultOutput(r *conductor.ExecutionResult) string {
	if r == nil {
		return ""
	}
	if r.Output != "" {
		return r.Output
	}
	return r.Summary
}

// defaultGoalTurnRunner runs ONE goal-loop turn via the real Conductor over
// the already-enriched ctx (routing was established once upstream; no turn
// re-routes). It reports the turn's tool-call count by reading the counting
// wrapper AFTER the run — countingToolExec increments it only as the
// Conductor executes tools, so an earlier read would always be zero.
func (o *Orchestrator) defaultGoalTurnRunner(
	ctx context.Context,
	turn int,
	message string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	plansDir string,
	conversationHistory []llm.Message,
	deps conductorDeps,
) (int, *conductor.ExecutionResult, error) {
	result, err := RunConductor(ctx, message, bb, availableTools, deps, plansDir)
	if result == nil {
		result = &conductor.ExecutionResult{}
	}

	// The wrapper is always present in the goal loop; the guard covers
	// standalone calls.
	toolCalls := 0
	if ce, ok := deps.toolExec.(*countingToolExec); ok {
		toolCalls = int(ce.counter.toolCalls.Load())
	}
	return toolCalls, result, err
}

// resolveGoalBudget applies the optional per-message override: MaxTurns when
// set, otherwise unlimited — the budget is turn-only, with no config-level
// defaults. See specs/domains/goal-mode.md (configuration).
func resolveGoalBudget(override *goal.GoalBudget) goal.GoalBudget {
	if override == nil {
		return goal.GoalBudget{}
	}
	if override.MaxTurns > 0 {
		return goal.GoalBudget{MaxTurns: override.MaxTurns}
	}
	return goal.GoalBudget{}
}

// goalLoopResult builds the HandleResult for the loop's outcome. met/cancelled/
// exhausted map onto execution statuses; blocked_idle and a cooperative pause
// map to ExecutionStatusPaused (a resumable SUSPENSION, never a failed
// session); a halted turn error maps to a resumable ExecutionStatusFailed with
// the reason as the output and the error VALUE preserved on HandleResult.Err
// for the manager's auto-retry classifier (ADR-065 — see
// specs/decisions/065-auto-resend-retryable-errors.md, specs/domains/goal-mode.md).
func (o *Orchestrator) goalLoopResult(output string, bb conductor.Blackboard, routing *router.RoutingDecision, status goal.GoalStatus, condition string, paused bool, turnErr error) *HandleResult {
	execResult := &conductor.ExecutionResult{Output: output}
	var cause error
	switch status {
	case goal.StatusMet:
		execResult.Status = conductor.ExecutionStatusSuccess
	case goal.StatusExhausted:
		execResult.Status = conductor.ExecutionStatusFailed
	case goal.StatusCancelled:
		execResult.Status = conductor.ExecutionStatusCancelled
	case goal.StatusBlockedIdle:
		// NOT a failure: the goal stays non-terminal and resumable. Surfaces
		// as a session suspension ("Goal blocked" badge), not the misleading
		// task_failed_resumable banner (Issue #94 AC3).
		execResult.Status = conductor.ExecutionStatusPaused
	default: // active (pause / derivation / turn-error path)
		switch {
		case paused:
			execResult.Status = conductor.ExecutionStatusPaused
		case turnErr != nil:
			// Halted on a turn error — or on a verification-pass error past
			// its bounded retry (ADR-161 §1, isVerificationFailure): resumable
			// failure with the concrete cause as the output (mirroring E2S's
			// explicit-output convention); the goal stays active for Resume to
			// retry (the turn from its checkpoint, the pass from its own).
			execResult.Status = conductor.ExecutionStatusFailed
			what := "turn error"
			if isVerificationFailure(turnErr) {
				what = "verification error"
			}
			execResult.Output = fmt.Sprintf("Goal run stopped after a %s: %s\n\nThe goal is still active — resume to retry from the checkpoint.", what, turnErr)
			cause = turnErr
		default:
			execResult.Status = conductor.ExecutionStatusPartial
		}
	}
	result := o.finalizeResult(bb, routing, execResult)
	result.Err = cause
	return result
}

// emitGoalStatus emits the dedicated goal_status session event — its own type
// (not the phase-discriminated `service` channel) so the frontend's live
// subscription reliably reaches the goal store. The verification outcome
// (marker + the verifier's reason/evidence on confirmation) is threaded in
// ONLY at the beat where a "met" claim was adjudicated — a nil verification
// means this snapshot carries no fresh adjudication. The payload also carries
// the rejection journal (`rejections`, the cumulative per-attempt findings of
// the verifier's rejections) and the adjudication counter (`attempt`, the
// number of rejected "met" claims so far — the "rejected K" progress count).
// Payload contract (verdict, verification marker/evidence, created_at
// identity, rejections/attempt):
// specs/domains/goal-mode.md (events) and specs/contracts/event-catalog.md.
func (o *Orchestrator) emitGoalStatus(_ context.Context, gs *goal.GoalState, verification *goalVerification) {
	data := map[string]any{
		"status":            string(gs.Status),
		"turn":              gs.TurnCount,
		"condition":         gs.Condition,
		"max_turns":         gs.Budget.MaxTurns,
		"verification_mode": gs.VerificationMode,
	}
	// Zero CreatedAt (state predating the field) is omitted so the frontend
	// falls back to its turn-only heuristic.
	if !gs.CreatedAt.IsZero() {
		data["created_at"] = gs.CreatedAt.UnixMilli()
	}
	if gs.LastVerdict != nil {
		data["verdict"] = gs.LastVerdict.Status
		data["reason"] = gs.LastVerdict.Reason
		data["evidence"] = gs.LastVerdict.Evidence
	}
	// Rejection journal + adjudication counter: the iteration counter over
	// adjudicated "met" claims (rejected attempts) and the per-attempt
	// findings. The journal rides EVERY snapshot (not just the adjudication
	// beat) so the goal store rebuilds the verifier's history on a reload;
	// blocked verdicts are deliberately absent (the journal counts rejected
	// claims only — unachievability is a different finding).
	data["attempt"] = len(gs.Rejections)
	if len(gs.Rejections) > 0 {
		journal := make([]map[string]any, 0, len(gs.Rejections))
		for _, r := range gs.Rejections {
			entry := map[string]any{
				"attempt": r.Attempt,
				"reason":  r.Reason,
				"at":      r.At.UnixMilli(),
			}
			if len(r.Evidence) > 0 {
				entry["evidence"] = r.Evidence
			}
			// Structured findings (additive): present only when the
			// rejection carries them, omitted otherwise — a legacy/prose
			// rejection keeps its exact pre-findings wire shape.
			if len(r.Findings) > 0 {
				entry["findings"] = r.Findings
			}
			journal = append(journal, entry)
		}
		data["rejections"] = journal
	}
	if verification != nil {
		switch verification.marker {
		case "confirmed", "rejected", "off", "blocked", "no_verifier":
			data["verification"] = verification.marker
		}
		if verification.marker == "confirmed" {
			data["verification_reason"] = verification.reason
			data["verification_evidence"] = verification.evidence
		}
	}
	o.emitter.GoalStatus(data)
}

// emitGoalVerdict persists the verifier's verdict as a dedicated goal_verdict
// session event: the payload carries the full verdict message text (mirroring
// what the accumulated trajectory injects into the next iteration's context)
// plus the structured verdict entry. The verdict argument is the payload's
// outcome value — "met" for a confirmed claim (ADR-161 D5), "not_met" for a
// rejection, "blocked" for an unachievability verdict (the loop halts
// resumable-blocked on it); the text follows the kind — the confirmation
// message (`goalMetVerdictMessageText`), the rejection's verdict message, or
// the user-addressed blocked message. `created_at` is the goal run's identity
// stamp (GoalState.CreatedAt, the same stamp goal_status carries): attempt
// numbers reset per goal run, so the frontend's deterministic verdict-card id
// (`goal-verdict-{created_at}-{attempt}`) keys on BOTH — without the stamp a
// second goal run in the same session would overwrite the first run's
// same-attempt verdict card. The session event persister stores it as a chat
// message row (role goal_verdict, metadata kind goal_verdict) so the verdict
// survives a restart and renders in the chat stream — a persistent message,
// not a one-shot prompt line. See specs/domains/goal-mode.md.
func (o *Orchestrator) emitGoalVerdict(gs *goal.GoalState, r goal.GoalRejection, verdict string) {
	text := goalVerdictMessageText(r)
	switch verdict {
	case "blocked":
		text = goalBlockedVerdictMessageText(r)
	case "met":
		text = goalMetVerdictMessageText(r)
	}
	data := map[string]any{
		"kind":       "goal_verdict",
		"verdict":    verdict,
		"attempt":    r.Attempt,
		"turn":       gs.TurnCount,
		"created_at": gs.CreatedAt.UnixMilli(),
		"condition":  gs.Condition,
		"reason":     r.Reason,
		"evidence":   r.Evidence,
		"text":       text,
	}
	// Structured findings (additive): present only when the verdict carries
	// them — the frontend renders the checklist from `text` and can key
	// per-finding UI off this array; a findings-less verdict keeps its exact
	// pre-findings wire shape.
	if len(r.Findings) > 0 {
		data["findings"] = r.Findings
	}
	o.emitter.GoalVerdict(data)
}

// emitGoalProgress emits the dedicated goal_progress event (mid-loop
// turn/budget telemetry; transient — the paired goal_status is persisted).
func (o *Orchestrator) emitGoalProgress(_ context.Context, gs *goal.GoalState) {
	o.emitter.GoalProgress(map[string]any{
		"turn":      gs.TurnCount,
		"max_turns": gs.Budget.MaxTurns,
		"condition": gs.Condition,
	})
}

// ----------------------------------------------------------------------------
// Goal-loop phase markers (ADR-161 D6)
// ----------------------------------------------------------------------------

// The `phase` values of the dedicated goal_phase event — one marker per phase
// ENTRY of the goal loop, emitted at the loop's own transition points and
// never synthesized by the frontend. See specs/domains/goal-mode.md (Events)
// and specs/contracts/event-catalog.md ("goal_phase").
const (
	// goalPhaseDerivationStarted — deriveGoal begins. No goal state exists
	// yet: turn 0, and the run's identity stamp is minted with the marker so
	// the approved state carries the same one.
	goalPhaseDerivationStarted = "derivation_started"
	// goalPhaseTurnStarted — a generator turn begins: fresh, after a
	// rejection (remediation=true — the iteration threads the fix
	// directive), or a retried errored turn re-entering the loop top.
	goalPhaseTurnStarted = "turn_started"
	// goalPhaseTurnContinued — a resumed generator turn CONTINUES the
	// interrupted one (ADR-160): the loop's first resumed iteration.
	goalPhaseTurnContinued = "turn_continued"
	// goalPhaseClaimSubmitted — a finished iteration's finish report became
	// the claim the verification gate is about to adjudicate.
	goalPhaseClaimSubmitted = "claim_submitted"
	// goalPhaseVerificationStarted — a verification pass begins: fresh,
	// retried from its checkpoint (ADR-161 §1) or resumed (ADR-160 §3).
	goalPhaseVerificationStarted = "verification_started"
	// goalPhasePaused — the loop pauses on a cooperative pause signal (any
	// phase: mid-turn or inside the verification pass). A cancel/shutdown is
	// not a pause — the session-level events cover it.
	goalPhasePaused = "goal_paused"
	// goalPhaseResumed — the loop resumes (the re-activation, before the
	// verifier-continuation / generator phase split).
	goalPhaseResumed = "goal_resumed"
)

// emitGoalPhase emits the dedicated goal_phase event for ONE phase entry of
// the goal loop (ADR-161 D6). `kind`/`phase` name the marker; `turn` is the
// loop's turn counter at the entry (0 for derivation, before any turn); and
// `created_at` is the goal run's identity stamp (GoalState.CreatedAt — the
// derivation marker mints it, so every marker of the run shares it). With
// `phase` and the optional phase-specific `attempt` (a 1-based ordinal of
// the entry within its kind: the claim's number, the pass's attempt, or —
// for `goal_paused`/`goal_resumed` — the pause / resume cycle ordinal, so
// repeated cycles at the same turn stay distinct entries) these are the
// frontend's deterministic marker-id inputs
// (`goal-phase-{created_at}-{phase}-{turn}[-{attempt}]`), so a live marker
// merges with its persisted twin on reload instead of duplicating.
// `condition` ties the marker to its run. fields carries the phase-specific
// payload (remediation / attempt / mode / pass_mode / resumed); the identity
// keys are written last and cannot be overridden. Emitted exactly once per
// phase entry — never alongside goal_status, which is the state snapshot,
// not the transition log.
func (o *Orchestrator) emitGoalPhase(gs *goal.GoalState, turn int, phase string, fields map[string]any) {
	if o.emitter == nil {
		return
	}
	data := make(map[string]any, len(fields)+5)
	for k, v := range fields {
		data[k] = v
	}
	data["kind"] = "goal_phase"
	data["phase"] = phase
	data["turn"] = turn
	data["created_at"] = gs.CreatedAt.UnixMilli()
	data["condition"] = gs.Condition
	o.emitter.GoalPhase(data)
}

// emitGoalPaused marks ONE cooperative pause of the goal loop (ADR-161 D6)
// — the single emission site every pause branch shares (the mid-turn break,
// the gate's pass and the resumed pass), so they cannot drift apart. The
// pause cycle ordinal rides as `attempt`: a second pause at the SAME turn
// (pause → resume → pause) is a distinct phase entry, and without the
// ordinal the marker id (`goal-phase-{created_at}-goal_paused-{turn}`) would
// collide with the first pause's and the upsert would collapse the two rows.
// The frontend renders no attempt text for this phase.
func (o *Orchestrator) emitGoalPaused(gs *goal.GoalState, turn int) {
	gs.PauseCount++
	o.emitGoalPhase(gs, turn, goalPhasePaused, map[string]any{"attempt": gs.PauseCount})
}

// emitGoalResumed marks the loop's re-activation (ADR-161 D6), the single
// emission site for the phase; the resume ordinal rides as `attempt` for the
// same reason as emitGoalPaused — every re-activation is a distinct entry,
// whether or not a cooperative pause (a cancel/shutdown emits no
// goal_paused) preceded it.
func (o *Orchestrator) emitGoalResumed(gs *goal.GoalState, turn int) {
	gs.ResumeCount++
	o.emitGoalPhase(gs, turn, goalPhaseResumed, map[string]any{"attempt": gs.ResumeCount})
}

// ----------------------------------------------------------------------------
// Per-turn counting wrappers (anti-spin tool-call tally)
// ----------------------------------------------------------------------------

// turnUsageCounter tallies one goal-loop turn's tool calls for the anti-spin
// (idle-turn) check; installed fresh per turn, read after the turn completes.
// It also carries the turn's change-scope trace: the mutation-tool calls
// ({tool, path}, call order — the scope's fallback half) and the shell-used
// flag (the incompleteness signal). See orchestrator_goal_scope.go.
type turnUsageCounter struct {
	toolCalls atomic.Int64

	mu        sync.Mutex
	mutations []tracedMutation
	shellUsed atomic.Bool
}

// countingToolExec wraps an agent.ToolExecutor, counting Execute calls so the
// loop can detect an idle (zero-tool-call) turn, and recording the turn's
// mutation trace and shell use for the change scope (the counter's trace
// methods; the anti-spin count itself is unchanged — every Execute call
// counts, traced or not). See specs/domains/goal-mode.md.
type countingToolExec struct {
	inner   agent.ToolExecutor
	counter *turnUsageCounter
}

func (c *countingToolExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	c.counter.toolCalls.Add(1)
	c.counter.traceCall(ctx, name, input)
	return c.inner.Execute(ctx, name, input)
}
func (c *countingToolExec) GetToolSource(name string) string { return c.inner.GetToolSource(name) }
func (c *countingToolExec) IsToolUntrusted(name string) bool { return c.inner.IsToolUntrusted(name) }
func (c *countingToolExec) CacheStrategy(ctx context.Context, name string, input json.RawMessage) sdktools.CacheMode {
	return c.inner.CacheStrategy(ctx, name, input)
}

// ----------------------------------------------------------------------------
// Verification sink (in-memory implementation)
// ----------------------------------------------------------------------------

// memVerificationSink holds the most recent declare_verification outcome;
// Last returns nil until one is declared.
type memVerificationSink struct {
	mu      sync.Mutex
	outcome *tools.VerificationOutcome
}

func (s *memVerificationSink) Declare(v tools.VerificationOutcome) {
	s.mu.Lock()
	s.outcome = &v
	s.mu.Unlock()
}

func (s *memVerificationSink) Last() *tools.VerificationOutcome {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.outcome
}

// verifierIncludeGroups is the verification pass's include set: system + reads
// + execute (re-run the verify clause) + MCP (user-installed checkers). The
// mutating groups are absent, hard-excluded via verifierExcludedGroups, and
// backstopped by name via verifierMutatingToolNames. See specs/domains/goal-mode.md
// (read-only mandate).
var verifierIncludeGroups = map[sdktools.ToolGroup]struct{}{
	sdktools.GroupSystem:     {},
	sdktools.GroupLocalRead:  {},
	sdktools.GroupRemoteRead: {},
	sdktools.GroupExecute:    {},
	sdktools.GroupLocalMCP:   {},
	sdktools.GroupRemoteMCP:  {},
}

// verifierExcludedGroups is the mutating set the verification pass must never
// see. Disjoint from the include set (behaviorally redundant) — it states the
// read-only invariant at the exclusion site.
var verifierExcludedGroups = map[sdktools.ToolGroup]struct{}{
	sdktools.GroupLocalWrite:  {},
	sdktools.GroupRemoteWrite: {},
}

// verifierMutatingToolNames are the classic filesystem-mutating builtins,
// hard-excluded BY NAME: if one were ever mis-tagged into an included group it
// would pass both group checks — the name exclusion still strips it.
var verifierMutatingToolNames = map[string]struct{}{
	// Mutating file tools.
	ToolWriteFile: {}, ToolEditFile: {},
	"delete_file": {}, "delete_directory": {}, "create_directory": {},
}

// verifierExcludedToolNames are the goal-control / coordination tools stripped
// even though their group (system) is included — the verifier's ONLY output
// channel is declare_verification, and execute_plan would let it mutate state
// by proxy (plan-step subagents carry full toolsets). The delegation-settle
// waits go with delegate: a verifier never launches async work, so a wait on
// the registry would either error or park on nothing. See specs/domains/goal-mode.md
// (read-only mandate) and ADR-136.
var verifierExcludedToolNames = map[string]struct{}{
	// Goal-control / coordination tools.
	ToolDeclareStepComplete: {},
	"declare_plan":          {}, "execute_plan": {}, "delegate": {}, ToolSubAgent: {},
	"propose_goal": {}, "reflect": {}, "cancel_delegation": {},
	ToolWaitForOne: {}, ToolWaitForAll: {},
}

// verifierReDerivationExcludedToolNames is verifierExcludedToolNames MINUS
// "delegate" — the one coordination tool re_derivation grants, so the
// verifier can delegate a fresh read-only run of the goal's process.
var verifierReDerivationExcludedToolNames = map[string]struct{}{
	// Goal-control / coordination tools — MINUS delegate.
	ToolDeclareStepComplete: {},
	"declare_plan":          {}, "execute_plan": {}, ToolSubAgent: {},
	"propose_goal": {}, "reflect": {}, "cancel_delegation": {},
	ToolWaitForOne: {}, ToolWaitForAll: {},
}

// buildVerifierToolset is the shared core of the two verification-mode tool
// filters: include by group (verifierIncludeGroups), plus declare_verification
// by name (kept name-based so the verdict channel survives any future group
// re-tagging), plus delegate only when allowDelegate. The excluded set, the
// mutating groups, the name backstop, and mode-disabled tools are then
// hard-excluded; undeclared (zero) groups match no include criterion.
func buildVerifierToolset(all []sdktools.ToolDescriptor, disabled map[string]bool, excluded map[string]struct{}, allowDelegate bool) []sdktools.ToolDescriptor {
	out := make([]sdktools.ToolDescriptor, 0, len(all))
	seen := make(map[string]struct{}, len(all))
	for _, d := range all {
		if _, ok := seen[d.Name]; ok {
			continue
		}
		if disabled[d.Name] {
			continue
		}
		if _, isExcluded := excluded[d.Name]; isExcluded {
			continue
		}
		if _, isExcludedGroup := verifierExcludedGroups[d.Group]; isExcludedGroup {
			continue
		}
		if _, isMutating := verifierMutatingToolNames[d.Name]; isMutating {
			continue
		}
		_, groupIncluded := verifierIncludeGroups[d.Group]
		isVerdict := d.Name == "declare_verification" // the verifier's verdict channel
		isDelegate := allowDelegate && d.Name == "delegate"
		if !groupIncluded && !isVerdict && !isDelegate {
			continue
		}
		seen[d.Name] = struct{}{}
		out = append(out, d)
	}
	return out
}

// clampVerifierGrant forcibly narrows a delegated subagent's RESOLVED
// toolset to the verification set (the silent half of the goal-mode
// read-only mandate, applied by resolveTaskTools in a verification context):
// a descriptor survives only when its group is in verifierIncludeGroups
// (system + reads + execute + MCP) and its name is not one of the classic
// mutating builtins (verifierMutatingToolNames). The goal-loop actor tools
// and coordination names are already gone at this point — the input has been
// through stripSubagentTools — so the group ceiling and the name backstop
// carry the whole write exclusion; a profile preference overriding the task
// field cannot resurface a write capability. Belt and braces with
// validateVerificationGrant (delegate.go), which refuses an EXPLICIT write
// request before any launch; this clamp catches everything that was never
// explicitly requested (an omitted tools field, the "all" default, profile
// defaults) and everything that arrives through a path that skipped the
// delegate tool's validation.
func clampVerifierGrant(descs []sdktools.ToolDescriptor) []sdktools.ToolDescriptor {
	out := make([]sdktools.ToolDescriptor, 0, len(descs))
	for _, d := range descs {
		if _, included := verifierIncludeGroups[d.Group]; !included {
			continue
		}
		if _, mutating := verifierMutatingToolNames[d.Name]; mutating {
			continue
		}
		out = append(out, d)
	}
	return out
}

// verifierToolFilter builds the executable mode's read-only/test toolset (the
// default); declare_verification is guaranteed present.
func verifierToolFilter(all []sdktools.ToolDescriptor, disabled map[string]bool) []sdktools.ToolDescriptor {
	return buildVerifierToolset(all, disabled, verifierExcludedToolNames, false)
}

// verifierReDerivationToolFilter builds the re_derivation toolset: the
// executable set PLUS delegate (the delegated run's result is read via
// read_step_output, already present via the system group). Only delegate is
// added to the coordination set.
func verifierReDerivationToolFilter(all []sdktools.ToolDescriptor, disabled map[string]bool) []sdktools.ToolDescriptor {
	return buildVerifierToolset(all, disabled, verifierReDerivationExcludedToolNames, true)
}

// renderPriorRejections formats the goal's rejection journal for the
// {prior_rejections} placeholder: every verifier rejection of a prior "met"
// claim (attempt, reason, evidence refs), most recent last. An empty journal
// renders an explicit no-prior-rejections note so the directive never carries
// the raw marker and the section reads truthfully on a first verification.
func renderPriorRejections(rejections []goal.GoalRejection) string {
	if len(rejections) == 0 {
		return "(No prior rejections — this is the first adjudication of a \"met\" claim for this goal.)"
	}
	var b strings.Builder
	for _, r := range rejections {
		fmt.Fprintf(&b, "- Attempt %d rejected: %s\n", r.Attempt, strings.TrimSpace(r.Reason))
		for _, ev := range r.Evidence {
			if ev.Summary != "" {
				fmt.Fprintf(&b, "  - %s %s — %s\n", ev.Type, ev.Ref, ev.Summary)
			} else {
				fmt.Fprintf(&b, "  - %s %s\n", ev.Type, ev.Ref)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderReportedEvidence formats the agent's self-reported verdict for the
// {reported_evidence} placeholder: UNVERIFIED claims the verifier must
// re-check — presented, never vouched for. A nil verdict yields a placeholder
// note so the directive still renders cleanly.
func renderReportedEvidence(verdict *goal.Verdict) string {
	if verdict == nil {
		return "(The agent reported no self-evaluation verdict. Verify the condition by inspection and cite concrete evidence.)"
	}
	var b strings.Builder
	if reason := strings.TrimSpace(verdict.Reason); reason != "" {
		fmt.Fprintf(&b, "Agent's reported reason: %s\n", reason)
	}
	if len(verdict.Evidence) == 0 {
		b.WriteString("The agent reported NO concrete evidence for its verdict.\n")
	} else {
		b.WriteString("The agent's reported evidence (treat as UNVERIFIED claims — re-check each one):\n")
		for i, ev := range verdict.Evidence {
			fmt.Fprintf(&b, "  %d. [%s] %s — %s\n", i+1, ev.Type, ev.Ref, ev.Summary)
		}
	}
	return b.String()
}

// renderUnresolvedFindings formats the rejection journal's structured
// findings for the {unresolved_findings} placeholder: the CONSERVATIVE
// unresolved set — every finding id any rejection ever reported, with the
// most recent description for re-reported ids (the reject directive keeps
// prior ids for still-open findings, so a re-reported id is refreshed in
// place; an id that vanished from a later rejection is NOT trusted as closed
// — only the verifier's own current-pass check closes a finding). First-seen
// id order. An empty set renders an explicit note so the section never reads
// as an omission.
func renderUnresolvedFindings(rejections []goal.GoalRejection) string {
	order := make([]string, 0, len(rejections))
	latest := make(map[string]goal.GoalFinding)
	for _, r := range rejections {
		for _, f := range r.Findings {
			if _, seen := latest[f.ID]; !seen {
				order = append(order, f.ID)
			}
			latest[f.ID] = f
		}
	}
	if len(order) == 0 {
		return "(No structured findings — either this is the first adjudication of a \"met\" claim, or every prior rejection was prose-only. There is no findings checklist: verify the full claim.)"
	}
	var b strings.Builder
	for _, id := range order {
		f := latest[id]
		fmt.Fprintf(&b, "- %s — %s: %s", f.ID, f.Ref, strings.TrimSpace(f.Summary))
		if e := strings.TrimSpace(f.Expected); e != "" {
			fmt.Fprintf(&b, " (expected: %s)", e)
		}
		b.WriteString("\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

// renderGoalTurnScope formats the finished turn's change scope for the
// {change_scope} placeholder: the deduplicated touched paths (git-observed
// changes ∪ traced mutation calls). The surrounding template frames the
// section's role per pass mode; this renderer carries the DATA plus the two
// data-conditioned notes: an incomplete scope (the turn used the shell in a
// workspace git could not observe — never anchor a verdict on it) and an
// absent scope (a verification pass entered outside the goal loop's gate). An
// empty path list renders an explicit note, not silence.
func renderGoalTurnScope(scope *goalTurnScope) string {
	if scope == nil {
		return "(No change scope is available for this pass — it did not enter through the goal loop's verification gate.)"
	}
	var b strings.Builder
	if scope.Incomplete {
		b.WriteString("The turn used the shell in a workspace git could not observe, so shell-driven mutations are UNTRACEABLE — this scope is INCOMPLETE and must not anchor the verdict.\n")
	}
	if len(scope.Paths) == 0 {
		if b.Len() > 0 {
			b.WriteString("Known-touched paths: none (no git-observed changes, no traced mutation calls).")
			return b.String()
		}
		return "(The turn touched no files — no git-observed changes, no traced mutation calls.)"
	}
	b.WriteString("Touched paths (git-observed changes ∪ traced mutation calls):")
	for _, p := range scope.Paths {
		fmt.Fprintf(&b, "\n- %s", p)
	}
	return b.String()
}

// defaultGoalVerifier is the production independent verifier — the pass the
// verification gate launches. Its FIRST attempt of an adjudication is a fresh
// pass (no resumed shape, no checkpoint); while the gate retries an errored
// attempt (ADR-161 §1) it keeps a PendingVerification phase on the goal
// state, and this seam reads it so each retry is the SAME pass continued from
// its checkpoint (ADR-160 §3) — never a fresh re-derivation. See
// runGoalVerifierPass for the pass contract.
func (o *Orchestrator) defaultGoalVerifier(
	ctx context.Context,
	gs *goal.GoalState,
	verdict *goal.Verdict,
	message string,
	lastTurnOutput string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	deps conductorDeps,
) (*tools.VerificationOutcome, error) {
	return o.runGoalVerifierPass(ctx, gs, verdict, message, lastTurnOutput, bb, availableTools, deps, gs.PendingVerification)
}

// verifierPassShape is how ONE verification pass was shaped — the per-turn
// verification mode (after the incomplete-scope escalation) and the pass
// mode. A fresh pass derives it from the gate's context and the goal state;
// a RESUMED pass takes it from the goal state's phase marker
// (goal.GoalPendingVerification), because the resumed context no longer
// carries the finished turn's change scope to re-derive it from.
type verifierPassShape struct {
	mode      string
	passMode  string
	escalated bool
}

// runGoalVerifierPass is the production independent verifier: an ISOLATED
// Conductor pass on the same complexity-derived step budget as a working turn,
// reporting through declare_verification into a fresh memVerificationSink. It
// runs on a FRESH blackboard seeded with the met turn's work product — the
// FULL finish answer (execResultOutput → SetFinalResult, so read_final_result
// returns the executor's final report itself); its directive is seeded with
// the claimed verdict's reported evidence (the full report rides the claim's
// Reason), the goal's rejection journal ({prior_rejections}), the journal's
// structured findings ({unresolved_findings}), and the finished turn's change
// scope ({change_scope}); directive + toolset follow the pass's verification
// mode, and the directive's PASS follows the adjudication's position in the
// chain — full on the first adjudication or an incomplete-scope escalation,
// delta on a repeat adjudication (the unresolved-findings + change-scope +
// cheap runnable clause re-check). The pass returns an outcome ONLY when the
// verifier DECLARED one: a cooperative pause inside the pass returns the
// agent.ErrPaused sentinel (nil outcome) so an interrupted verification is
// never misread as a verdict — a CONFIRMED verdict still wins over a trailing
// pause; a pass that errors returns its error wrapped in verificationPassError
// (nil outcome); a pass that ends without a declaration returns
// ErrVerificationNoVerdict (nil outcome) — never a synthesized rejection
// (ADR-161 §1). A no-verdict finish is bounced by the pass's finish guard
// (errVerificationFinishWithoutVerdict) before it can end the pass silently.
// See specs/domains/goal-mode.md.
//
// A RESUMED pass (ADR-160 §3 — resumed != nil) is the same pass continued,
// not a new one: before its Conductor runs, the paused pass's delegations are
// relaunched in the isolated scope from their checkpoints (relaunchVerifierPass
// — the read-only grant clamp and the shell guard stay armed), the pending
// `delegate` step is substituted with their real results, and the Conductor is
// seeded with the goal_verification container's checkpointed trajectory. Its
// shape comes from the phase marker, and the pass never re-runs the generator
// turn that produced the claim. On a pause — and equally on an errored or
// no-verdict exit — the pass writes its OWN partial trajectory as the
// container's checkpoint and settles the container `paused` (unit_sink.go) so
// the gate's bounded retry and a later resume continue from there; a pass that
// DECLARED a verdict settles the container `completed`.
// Without a durable ledger (no task id) there is no container to write and
// no checkpoint to seed — the pass then runs fresh, still inside the
// verifier phase.
func (o *Orchestrator) runGoalVerifierPass(
	ctx context.Context,
	gs *goal.GoalState,
	verdict *goal.Verdict,
	message string,
	lastTurnOutput string,
	bb conductor.Blackboard,
	availableTools []sdktools.ToolDescriptor,
	deps conductorDeps,
	resumed *goal.GoalPendingVerification,
) (outcome *tools.VerificationOutcome, err error) {
	// Fresh deps isolate the verifier from the loop's per-turn wiring; the
	// prior conversation history is preserved so it sees the agent's dialogue
	// context. A fresh pass never resumes from a checkpoint; a resumed one is
	// seeded below with the container's checkpoint, substituted.
	deps = o.buildConductorDeps(deps.conversationHistory, nil)
	// Subagents never receive live messages, and the verifier is a subagent
	// conduit (its re-derivation children run through subagentCtx): its pass
	// must not carry the request's wait interrupter — its own waits stay
	// non-interruptible like any subagent's (ADR-136).
	deps.waitInterrupter = nil

	// Ledger-bound unit sink: the pass and its delegations persist as durable
	// records under the judged goal task (ADR-048) even though the run itself
	// stays on the fresh blackboard below. Nil without a task id — RunConductor
	// then falls back to its blackboard-derived wiring.
	deps.unitSink = o.verifierUnitSink(bb, gs, deps)

	// The verifier's voice is a scoped block, not an assistant answer
	// (ADR-161 D6): the pass's conductor events are emitted under
	// plan_step_id = goal_verification (the unit id — the same id a resumed
	// pass continues, ADR-160), opened and closed by a SYNTHETIC
	// subagent_launch/subagent_complete pair for the unit so the frontend
	// renders the pass as one pinned block — its steps inside, its final text
	// as the block's body. The pair is emitted on the ROOT emitter like a real
	// launch (the pass's own events nest under it by id); a cooperative pause
	// closes the block with subagent_paused (resumable, the same semantics a
	// paused delegation has), a declared verdict with a successful completion,
	// an errored / no-verdict exit with a failed one. Every exit of this
	// function — including the resumed pass's relaunch failures below — passes
	// through the deferred close, so the block never stays open.
	rootEmitter := deps.emitter
	deps.emitter = scopeVerifierEvents(deps.emitter)
	passStartedAt := time.Now()
	emitVerifierBlockLaunch(rootEmitter)
	defer func() { emitVerifierBlockClose(rootEmitter, time.Since(passStartedAt), outcome, err) }()

	verifierBB := conductor.NewMapBlackboard()
	verifierBB.SetOriginalRequest(message)
	if lastTurnOutput != "" {
		verifierBB.SetFinalResult(lastTurnOutput)
	}

	// The verification mode: the goal's stored mode, escalated to
	// re_derivation when the finished turn's change scope is incomplete
	// (shell used while git could not observe the workspace) — a scope the
	// verifier knows is partial must not anchor a plain verify-clause
	// re-run, so the fresh read-only re-derivation runs instead. A resumed
	// pass keeps the shape its interrupted pass resolved (the phase marker):
	// the resumed context no longer carries the finished turn's scope.
	var shape verifierPassShape
	if resumed != nil {
		shape = verifierPassShape{mode: resumed.VerificationMode, passMode: resumed.PassMode, escalated: resumed.Escalated}
	} else {
		mode, escalated := goalVerificationModeForTurn(ctx, gs)
		shape = verifierPassShape{mode: mode, passMode: goalVerificationPassModeForTurn(ctx, gs), escalated: escalated}
	}
	if shape.escalated {
		o.logInfo("goal verification: change scope incomplete (shell used, git unavailable) — escalating to re_derivation", "turn", gs.TurnCount)
	}
	// The pass mode: a REPEAT adjudication over a complete scope runs the
	// delta directive (the unresolved findings + the change scope + the
	// cheap runnable clause — the loop's repeated-adjudication economy); the
	// first adjudication of the chain and an escalated pass keep the full
	// directive. The pass shapes only the DIRECTIVE — the verdict semantics
	// (confirmed → met, rejected → the loop continues, blocked → halt,
	// paused → suspend) are pass-independent.
	if shape.passMode == goal.VerificationPassDelta {
		o.logInfo("goal verification: delta pass (repeat adjudication — unresolved findings + change scope)", "turn", gs.TurnCount, "prior_rejections", len(gs.Rejections))
	}
	verificationMode := shape.mode
	passMode := shape.passMode
	verifierTools := verifierToolFilter(availableTools, deps.disabledTools)
	if verificationMode == goal.VerificationModeReDerivation {
		verifierTools = verifierReDerivationToolFilter(availableTools, deps.disabledTools)
	}
	o.armVerifierToolExec(&deps, verifierTools)

	// A resumed pass first restores its interrupted tree (ADR-160 §3): the
	// paused delegations relaunch in the isolated scope from their
	// checkpoints, the pending delegate step takes their real results, and the
	// Conductor is seeded with the container's checkpoint. A pause re-tripped
	// inside the relaunch wave ends the resume before any LLM call — the
	// container keeps its checkpoint and the phase stays on the goal state. A
	// reconstruction failure is returned as the explicit resumable error it
	// is (never a verdict: the caller surfaces it and leaves the checkpoint
	// untouched).
	if resumed != nil {
		checkpoint, settled, pausedAgain, rerr := o.relaunchVerifierPass(ctx, verifierBB, gs, deps.unitSink, verifierTools)
		if rerr != nil {
			return nil, rerr
		}
		if pausedAgain {
			deps.unitSink.settlePass(units.UnitStatusPaused)
			return nil, agent.ErrPaused
		}
		deps.resumeSteps = checkpoint
		// The isolated wave's settled units seed this pass's registry too (the
		// same resume guarantee as the mainline, ADR-160 §2): a wait on a
		// pre-pause verifier delegation id resolves to its settled result.
		deps.resumeSettled = settled
	}
	// Single (mode × pass)→directive mapping in the prompts layer — the
	// verbose and Lite branches cannot drift apart. The directive carries
	// the claimed verdict's rendered evidence (the full finish report rides
	// the claimed verdict's Reason), the goal's rejection journal, the
	// journal's structured findings as the unresolved-findings checklist, and
	// the finished turn's change scope: the verifier judges the current
	// claim knowing every prior rejection's findings and where this turn's
	// work actually landed.
	directiveInput := prompts.GoalVerificationInputs{
		Condition:          gs.Condition,
		VerifyClause:       gs.VerifyClause,
		ReportedEvidence:   renderReportedEvidence(verdict),
		PriorRejections:    renderPriorRejections(gs.Rejections),
		UnresolvedFindings: renderUnresolvedFindings(gs.Rejections),
		ChangeScope:        renderGoalTurnScope(goalTurnScopeFrom(ctx)),
	}
	directive := prompts.GoalVerificationDirectiveByMode(verificationMode, passMode, directiveInput)
	// Lite counterpart: swapped in only when the model-profile Lite profile is
	// active; otherwise the verbose directive above is used verbatim.
	liteDirective := prompts.GoalVerificationLiteDirectiveByMode(verificationMode, passMode, directiveInput)
	// The verifier is a JUDGE, not a working agent: its system prompt is the
	// specialized composition minus the family overlay's worker execution
	// directives (buildVerifierSystemPrompt — "never end your turn without
	// concrete progress", "exhaustive research before modification" are the
	// executor's contract, and in a pass whose only exit is declare → finish
	// they read as an instruction never to finish). See
	// specs/domains/goal-mode.md (Independent Verification).
	deps.systemPromptOverride = func(ctx context.Context, msg string, modelMeta llm.ModelMetadata) string {
		return buildVerifierSystemPrompt(ctx, msg, modelMeta, directive, liteDirective)
	}

	// Inject a fresh sink so this pass's outcome is captured in isolation, and
	// arm the pass's NO-VERDICT finish guard over it (ADR-161 §1): composed
	// with the Conductor's pending-async join guard through
	// ConductorConfig.FinishGuard (the join check runs first — while
	// delegations are in flight its recipe is the actionable nudge), the guard
	// refuses a finish attempted before the pass holds a recorded verdict and
	// the Executor injects the refusal as a nudge, so a verifier cannot end
	// its pass silently — it declares, or the pass ends in the typed
	// no-verdict failure instead of a verdict nobody issued. The guard is a
	// gate, not a join and not a verdict: it never waits for a delegation on
	// the model's behalf (ADR-136) and never declares anything itself.
	//
	// The other direction — a verdict recorded but the run continuing — is
	// the pass guard's (verifierPassGuardToolExec, armed with the tool exec
	// above): once this sink holds a verdict every call but finish and the
	// read_step_output poll is refused with the call-finish nudge, and the
	// pass's own delegations are capped per pass. The finish guard closes the
	// pass against ending without a judgment; the pass guard closes it against
	// continuing after one.
	sink := &memVerificationSink{}
	deps.finishGuard = func(context.Context) error {
		if sink.Last() == nil {
			return errVerificationFinishWithoutVerdict
		}
		return nil
	}
	verifierCtx := tools.WithVerificationSink(ctx, sink)

	runResult, runErr := RunConductor(verifierCtx, message, verifierBB, verifierTools, deps, "")

	// A CONFIRMED verdict wins outright — a trailing pause cannot undo it.
	if outcome := sink.Last(); outcome != nil && outcome.Confirmed {
		deps.unitSink.settlePass(units.UnitStatusCompleted)
		return outcome, nil
	}

	// No CONFIRMED verdict + cooperative pause (in this pass or a spawned
	// delegate): interrupted, not refuted — report the pause sentinel so
	// runGoalTurns suspends instead of synthesizing a rejection. Checked
	// BEFORE the declared-verdict check so a paused pass can never surface as
	// a verdict.
	// ADR-160 §3: the pass's OWN partial trajectory becomes the
	// goal_verification container's checkpoint and the container settles
	// `paused` — the next resume continues THIS pass from here (the paused
	// delegations underneath it were checkpointed by the launcher already).
	if pausedRun(runErr, runResult) {
		if o.logger != nil {
			o.logger.Info("goal verification conductor run paused (goal stays active)", "error", runErr)
		}
		if runResult != nil {
			deps.unitSink.checkpointPass(runResult.Steps)
		}
		deps.unitSink.settlePass(units.UnitStatusPaused)
		return nil, agent.ErrPaused
	}

	// A declared (non-confirmed) verdict stands — an explicit reject is a
	// genuine verdict, not a pause artifact, and a trailing pass error cannot
	// undo a declaration already recorded.
	if outcome := sink.Last(); outcome != nil {
		deps.unitSink.settlePass(units.UnitStatusCompleted)
		return outcome, nil
	}

	// No verdict was recorded — the pass JUDGED NOTHING, so nothing below is a
	// verdict (ADR-161 §1): never a synthesized rejection. Both exit shapes
	// checkpoint the pass's own partial trajectory and settle the container
	// `paused`, exactly like the pause above, so the gate's bounded retry and
	// a later Resume continue THIS pass from its checkpoint (ADR-160 §3)
	// rather than re-deriving it.
	if runResult != nil {
		deps.unitSink.checkpointPass(runResult.Steps)
	}
	deps.unitSink.settlePass(units.UnitStatusPaused)

	// The pass ERRORED (its LLM call failed, the transport broke, a budget
	// expired, the context was cancelled): the typed wrapped pass error, so
	// the gate retries it and the manager's auto-retry classifier sees the
	// provider/transport chain exactly as for a generator-turn error.
	if runErr != nil {
		if o.logger != nil {
			o.logger.Debug("goal verification conductor run returned error", "error", runErr)
		}
		return nil, &verificationPassError{cause: runErr}
	}

	// The pass ENDED without a verdict — the step budget ran out, or the model
	// stopped after the guard bounced its finish: the typed no-verdict error.
	steps := 0
	if runResult != nil {
		steps = len(runResult.Steps)
	}
	return nil, fmt.Errorf("%w: the pass ended after %d step(s) without declare_verification — the condition was neither confirmed nor refuted", ErrVerificationNoVerdict, steps)
}

// goalVerifierBlockDescription is the synthetic launch's description for the
// goal_verification block (ADR-161 D6) — a fixed backend-authored label, not
// model prose: the block names what ran, the way a delegated subagent's block
// carries the task description.
const goalVerifierBlockDescription = "Goal verification — independent verifier"

// scopeVerifierEvents returns the emitter scoped to the goal_verification
// unit (plan_step_id = verifierUnitID) when it supports plan-step scoping
// (PlanStepScopable — the session emitter and its logging wrapper), and the
// emitter unchanged otherwise (the core test mocks, a noop emitter): the
// verifier pass's conductor events then nest under the unit's pinned block in
// the frontend instead of rendering as top-level work of the generator's
// turn (ADR-161 D6). Scoped copies are shallow — token, activity and metrics
// state stay shared with the root, and the copy is not the session root, so
// the verifier's context fill never clobbers the status bar's.
func scopeVerifierEvents(emitter Emitter) Emitter {
	if sc, ok := emitter.(PlanStepScopable); ok {
		return sc.WithPlanStepID(verifierUnitID)
	}
	return emitter
}

// emitVerifierBlockLaunch opens the goal_verification block: the synthetic
// subagent_launch for the unit, on the ROOT emitter like a real delegation's
// launch (its payload is the launch shape — step_id + description — with no
// model pin: the verifier runs on the session's active model, no badge). The
// block's id is the unit id, so a resumed pass (ADR-160) continues the same
// block. Nil-safe: a run without an emitter (tests) opens nothing.
func emitVerifierBlockLaunch(emitter Emitter) {
	if emitter == nil {
		return
	}
	emitter.SubAgentLaunch(verifierUnitID, goalVerifierBlockDescription, "")
}

// emitVerifierBlockClose closes the goal_verification block the launch above
// opened, mapping the pass's exit onto the subagent lifecycle the frontend
// already renders: a cooperative pause → subagent_paused (resumable, the
// checkpoint semantics a paused delegation has — a later resume relaunches
// the same block), a DECLARED verdict (confirmed or not — the verifier did
// its job) → a successful subagent_complete, and an errored or no-verdict
// exit → a failed subagent_complete carrying the typed cause as its error
// (the block shows why the pass ended without a verdict). Nil-safe.
func emitVerifierBlockClose(emitter Emitter, elapsed time.Duration, outcome *tools.VerificationOutcome, err error) {
	if emitter == nil {
		return
	}
	switch {
	case isPaused(err):
		emitter.SubAgentPaused(verifierUnitID, elapsed)
	case outcome != nil:
		emitter.SubAgentComplete(verifierUnitID, true, elapsed, "")
	default:
		emitter.SubAgentComplete(verifierUnitID, false, elapsed, verifierBlockErrorText(err))
	}
}

// verifierBlockErrorText renders the block's failure reason: the typed pass
// error's message, or a neutral no-verdict line when the pass returned
// neither a verdict nor an error (an injected seam — the gate turns that
// into ErrVerificationNoVerdict itself).
func verifierBlockErrorText(err error) string {
	if err != nil {
		return err.Error()
	}
	return "the verification pass ended without a verdict"
}

// armVerifierToolExec installs the verifier pass's two structural read-only
// decorators on a deps set's tool executor — the SAME arming for the pass
// itself (runGoalVerifierPass) and for the launcher that relaunches a paused
// pass's delegations on resume (resumeGoalVerification), so a resumed verifier
// is exactly as read-only as a fresh one (ADR-160 §3):
//
//   - the catalog decorator pins dispatch to the advertised verifier toolset:
//     verifierTools is a filtered subset of the session registry, and
//     deps.toolExec is the shared unrestricted executor — a hallucinated or
//     smuggled call (a hidden write_file, or delegate in the executable mode)
//     would otherwise dispatch through the session gates with no knowledge of
//     the verifier's grant. The registry's Gate 2c refuses names outside the
//     catalog — the same mechanism that binds delegated subagents to their
//     grant (delegation_catalog.go). The verifier's delegations re-wrap per
//     child in buildSubAgentTask: the launcher's context builders strip the
//     label this decorator wrote onto the delegate call (it must never inherit
//     downward), and the decorator is first-writer-wins, so each child's own
//     catalog stays authoritative on its call contexts, never this one.
//   - the read-only shell guard, the execute-group backstop of the read-only
//     mandate: execute is granted precisely so the verifier can re-run the
//     verify clause's checks (go test, npm test, tsc…), but a shell can
//     express every mutation the tool-level narrowing refuses. The guard is
//     an ADDITIONAL executor decorator: it runs the same deterministic flowsh
//     analysis the registry attaches for every bash_exec/posh_exec call and
//     refuses commands with filesystem write intent — recognized test/build
//     runners pass (the analysis's own driver recognition) — with an
//     actionable read-only error. It is ADDITIVE to the registry's gates: a
//     command the guard passes still flows through every group policy, judge
//     and confirmation below; it never weakens a security gate, only tightens
//     the verifier's dispatch surface.
//   - the pass guard, the OUTERMOST decorator (first to see each call): once
//     the pass holds a recorded verdict it refuses every call but finish (and
//     the read_step_output poll) with the call-finish nudge, and it caps the
//     pass's own `delegate` launches at verifierDelegateCapPerPass with a
//     declare-now nudge — the two structural halves of "the verdict ends the
//     pass" (see verifierPassGuardToolExec). It keys on the VerificationSink
//     in the CALL context, so a call without one (a delegated child's, the
//     resume wave's) passes through untouched.
func (o *Orchestrator) armVerifierToolExec(deps *conductorDeps, verifierTools []sdktools.ToolDescriptor) {
	deps.toolExec = &delegationCatalogToolExec{
		inner:   deps.toolExec,
		catalog: tools.CatalogFromDescriptors(verifierTools),
	}
	deps.toolExec = &verificationReadonlyToolExec{inner: deps.toolExec}
	deps.toolExec = &verifierPassGuardToolExec{inner: deps.toolExec, delegateCap: verifierDelegateCapPerPass, logger: o.logger}
}

// verifierPassGuardToolExec is the goal verifier's pass guard — the outermost
// decorator on the verifier pass's tool executor, it enforces the two
// structural halves of "the verdict ends the pass" (specs/domains/goal-mode.md,
// verifier pass guard):
//
//   - **Post-verdict guard.** Once the pass's VerificationSink holds a
//     recorded verdict, every tool call other than `read_step_output` is
//     refused with the call-finish nudge (verifierPostVerdictNudge). `finish`
//     itself never reaches a tool executor — the Executor handles it inline
//     and consults the finish guard — so the one call the nudge asks for is
//     exactly the one the guard cannot refuse. The read_step_output exception
//     is the pending-async join guard's own sanctioned poll (conductor.md):
//     a verdict declared over an in-flight async delegation must still be
//     able to let it settle so finish can be accepted, instead of being
//     stuck between a join-refused finish and a guard-refused poll. A reject
//     is a complete verdict: the guard stops the observed failure shape — a
//     verifier that records a reject and then launches "one more independent
//     run" to overturn it — at the first continued call, before any delegate
//     is launched or evidence re-gathered. The model keeps its chance to end
//     the pass consciously (it is nudged to finish, not terminated), and the
//     pass's existing exits bound a model that ignores the nudge: the verdict
//     already recorded stands (a confirmed verdict wins outright, a declared
//     non-confirmed verdict stands) when the step budget ends the run.
//   - **Delegate cap.** The pass's own `delegate` launches are counted per
//     pass (never reset by interleaved calls — the executor's same-tool
//     detector requires CONSECUTIVE same-tool calls, so a read_step_output or
//     update_checklist between delegates hid the loop from it) and refused
//     past delegateCap with the declare-now nudge (verifierDelegateCapNudge).
//     The cap counts launches, not attempts: a call the delegate tool itself
//     refuses as invalid_call (empty tasks, a task/agent/model validation
//     failure, the verifier write-grant refusal — all reported BEFORE any
//     launch) launched nothing and is refunded, so a malformed call leaves
//     the budget for the corrected relaunch. The verdict is never
//     synthesized from a delegate's output: the cap gates launching, the
//     verifier still judges.
//
// Both rules key on the VerificationSink in the CALL context: a call whose
// context carries none — a delegated child's (the launcher clears the sink so
// a child can never issue a verdict), the resume wave's relaunches — passes
// through untouched, so the decorator can never narrow a child's toolset or
// count a child's re-delegation against the pass. An ADDITIONAL restriction
// on the verifier's dispatch surface (like the shell guard below it), never a
// bypass or weakening of the security gates. Mirrors the other decorators'
// passthrough shape (GetToolSource/IsToolUntrusted/CacheStrategy forward to
// the inner executor).
type verifierPassGuardToolExec struct {
	inner       agent.ToolExecutor
	delegateCap int
	logger      *slog.Logger

	mu        sync.Mutex
	delegates int // delegate launches this pass has let through
}

func (g *verifierPassGuardToolExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	// The pass's own calls carry its sink; a child's or the resume wave's do not.
	sink := tools.VerificationSinkFrom(ctx)
	if sink == nil {
		return g.inner.Execute(ctx, name, input)
	}
	if sink.Last() != nil && name != ToolReadStepOutput {
		if g.logger != nil {
			g.logger.Info("goal verification: call refused after the recorded verdict", "tool", name)
		}
		return sdktools.ErrorResult("verification pass guard: %s refused — %s", name, verifierPostVerdictNudge), nil
	}
	isDelegate := name == ToolDelegate
	if isDelegate {
		g.mu.Lock()
		g.delegates++
		n := g.delegates
		g.mu.Unlock()
		if n > g.delegateCap {
			if g.logger != nil {
				g.logger.Info("goal verification: delegate refused — per-pass cap reached", "cap", g.delegateCap, "attempt", n)
			}
			return sdktools.ErrorResult(verifierDelegateCapNudge, g.delegateCap), nil
		}
	}
	res, err := g.inner.Execute(ctx, name, input)
	// Refund a delegate the tool refused as invalid_call: the delegate tool's
	// argument-contract refusals (empty tasks, a task/agent/model validation
	// failure, the write-grant refusal) all fire BEFORE any launch, so the
	// attempt consumed nothing — the cap counts launches, and the budget must
	// stay whole for the corrected call. A launch that then fails in its
	// payload still counts (a run was consumed), and only delegates are
	// refunded: every other name never incremented the counter.
	if isDelegate && res.ErrorKind == sdktools.ToolErrorInvalidCall {
		g.mu.Lock()
		g.delegates--
		g.mu.Unlock()
	}
	return res, err
}

func (g *verifierPassGuardToolExec) GetToolSource(name string) string {
	return g.inner.GetToolSource(name)
}

func (g *verifierPassGuardToolExec) IsToolUntrusted(name string) bool {
	return g.inner.IsToolUntrusted(name)
}

func (g *verifierPassGuardToolExec) CacheStrategy(ctx context.Context, name string, input json.RawMessage) sdktools.CacheMode {
	return g.inner.CacheStrategy(ctx, name, input)
}

// verificationReadonlyToolExec is the goal verifier's shell write guard: the
// decorator just inside the pass guard on the verifier pass's tool executor,
// it intercepts bash_exec/posh_exec calls and refuses commands whose
// deterministic shell analysis shows filesystem write intent (see
// verifierShellWriteIntent) with an actionable read-only error. Every other
// tool name — and every command without write intent — passes through
// untouched, still subject to every registry gate below (group policies,
// judges, confirmations): the guard is
// an ADDITIONAL restriction on the verifier's dispatch surface, never a
// bypass or weakening of the security gates. Mirrors the delegationCatalog
// decorator's passthrough shape (GetToolSource/IsToolUntrusted/CacheStrategy
// forward to the inner executor).
type verificationReadonlyToolExec struct {
	inner agent.ToolExecutor
}

func (g *verificationReadonlyToolExec) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	if name == sdktools.ToolBashExec || name == sdktools.ToolPoshExec {
		if detail, refuse := verifierShellWriteIntent(ctx, name, input); refuse {
			return sdktools.ErrorResult(
				"read-only verification guard: %s refused — the command reports filesystem write intent (%s), and the independent verifier observes the work product, it never mutates it. Re-run the check read-only (reads, searches, git status/diff/log) or as a recognized test/build runner (go test, go build, npm test, vitest, tsc, …); writes belong to the executor, not the verifier.",
				name, detail), nil
		}
	}
	return g.inner.Execute(ctx, name, input)
}

func (g *verificationReadonlyToolExec) GetToolSource(name string) string {
	return g.inner.GetToolSource(name)
}

func (g *verificationReadonlyToolExec) IsToolUntrusted(name string) bool {
	return g.inner.IsToolUntrusted(name)
}

func (g *verificationReadonlyToolExec) CacheStrategy(ctx context.Context, name string, input json.RawMessage) sdktools.CacheMode {
	return g.inner.CacheStrategy(ctx, name, input)
}

// verifierShellWriteIntent runs the deterministic shell analysis — the same
// flowsh pipeline the registry attaches to every bash_exec/posh_exec call
// (sdktools.AnalyzeShellCommandForJudge) — and decides whether a shell
// command the verifier wants to dispatch carries filesystem write intent:
//
//   - any FSWrite effect (a file write, however spelled — a redirection,
//     tee, cp's destination, sed -i, rm, an unresolvable ⊤ write), or
//   - an FSMeta effect beyond the universal "." working-directory probe:
//     mkdir/touch/chmod and mv's source side are metadata mutations, while
//     read-only metadata queries (stat, ls, wc) surface as FSRead, not
//     FSMeta — so an FSMeta target other than the cwd (or an unresolvable
//     target) is intent;
//
// UNLESS the analysis recognizes the whole run as a catalogued verification
// driver over the session roots (Digest.WorkspaceScopedVerification: go
// test/build/vet, gofmt, golangci-lint, tsc, vitest, jest, npm test/run, …) —
// the everyday test/build runners the verifier exists to re-run. The marker
// encodes the same operator-trust premise ("the session roots are trusted")
// the registry's judges already weigh, so the guard reuses the analysis's
// own recognition instead of inventing a second runner catalog; a command
// the marker clears still faces every registry gate below. The effect kind
// strings are the frozen flowsh effect-IR contract values (SchemaVersion
// "effect-ir/v2"). An analysis error fails CLOSED — the same convention the
// registry applies to the shell judge — the command is refused.
//
// The guard deliberately does NOT treat ProcSpawn/CodeExec as write intent:
// those are the spawn/exec dimension, owned by the registry's criteria
// (C5/C6) and the judge, and the guard only tightens the write dimension.
func verifierShellWriteIntent(ctx context.Context, name string, input json.RawMessage) (detail string, refuse bool) {
	analysis, err := sdktools.AnalyzeShellCommandForJudge(ctx, name, input)
	if err != nil {
		return fmt.Sprintf("the deterministic shell analysis failed: %v — failing closed", err), true
	}
	if analysis.Digest.WorkspaceScopedVerification {
		return "", false
	}
	var evidence []string
	for _, e := range analysis.Digest.Effects {
		switch e.Kind {
		case "FSWrite":
			evidence = append(evidence, shellEffectIntentEvidence("file write", e))
		case "FSMeta":
			// The "." target rides on every command (the working-directory
			// probe); anything beyond it — or an unresolvable target — is a
			// metadata mutation.
			if e.Arbitrary || shellEffectHasBeyondCwdTarget(e) {
				evidence = append(evidence, shellEffectIntentEvidence("filesystem metadata change", e))
			}
		}
	}
	if len(evidence) == 0 {
		return "", false
	}
	return strings.Join(evidence, "; "), true
}

// shellEffectIntentEvidence renders one write-intent effect for the refusal
// message: the intent label plus the effect's targets (or the unresolvable
// marker).
func shellEffectIntentEvidence(label string, e sdktools.ShellEffectDigest) string {
	if e.Arbitrary {
		return label + " with an unresolvable target"
	}
	if len(e.Targets) == 0 {
		return label
	}
	return label + " → " + strings.Join(e.Targets, ", ")
}

// shellEffectHasBeyondCwdTarget reports whether an FSMeta effect's targets
// include anything other than the universal "." working-directory probe.
func shellEffectHasBeyondCwdTarget(e sdktools.ShellEffectDigest) bool {
	for _, t := range e.Targets {
		if t != "." {
			return true
		}
	}
	return false
}

// verifierUnitSink builds the ledger-bound unit sink for one verification
// pass, scoped to the judged goal task. Nil without a task id (an in-memory
// run has nothing to persist under); units.StoreFrom degrades a store without
// unit persistence to a best-effort in-memory ledger.
func (o *Orchestrator) verifierUnitSink(bb conductor.Blackboard, gs *goal.GoalState, deps conductorDeps) *unitSink {
	pbb, ok := bb.(PersistableBlackboard)
	if !ok {
		return nil
	}
	return newVerifierUnitSink(pbb.TaskID(), units.StoreFrom(deps.taskStore), gs, deps.logger)
}

// resolveGoalVerifier resolves the verifier nil→default (the goal loop's
// injection seam, mirroring goalTurnRunner): an injected verifier is honored
// verbatim, a nil field yields defaultGoalVerifier.
func (o *Orchestrator) resolveGoalVerifier() func(ctx context.Context, gs *goal.GoalState, verdict *goal.Verdict, message string, lastTurnOutput string, bb conductor.Blackboard, availableTools []sdktools.ToolDescriptor, deps conductorDeps) (*tools.VerificationOutcome, error) {
	if o.goalVerifier != nil {
		return o.goalVerifier
	}
	return o.defaultGoalVerifier
}

// compile-time assertions that the wrappers satisfy their interfaces.
var (
	_ agent.ToolExecutor     = (*countingToolExec)(nil)
	_ agent.ToolExecutor     = (*verificationReadonlyToolExec)(nil)
	_ agent.ToolExecutor     = (*verifierPassGuardToolExec)(nil)
	_ tools.VerificationSink = (*memVerificationSink)(nil)
)
