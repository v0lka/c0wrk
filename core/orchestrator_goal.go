package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

	gs, gerr := buildGoalState(proposal, response, time.Now())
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
) (*HandleResult, error) {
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
	seeded := false
	nudged := false
	forceCompacted := false
	wrapped := func(ctx context.Context, turn int, msg string, b conductor.Blackboard, tl []sdktools.ToolDescriptor, pd string, hist []llm.Message, deps conductorDeps) (int, *conductor.ExecutionResult, error) {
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

	gs, paused := o.runGoalTurns(ctx, goalMessage, bb, availableTools, plansDir, conversationHistory, gs, wrapped, withResumeContinuation())

	o.persistGoalStateBestEffort(bb, gs)
	// Fallback is the clean original request, not the augmented `message`: the
	// wave summary / fallback note are per-run conductor context, not
	// user-visible task output.
	out := bb.GetOriginalRequest()
	if gs.LastVerdict != nil && gs.LastVerdict.Reason != "" {
		out = gs.LastVerdict.Reason
	}
	return o.goalLoopResult(out, bb, routing, gs.Status, gs.Condition, paused, gs.LastErrorTyped), nil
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

// goalTurnBudgetSpent is the single budget predicate, consulted by the loop's
// tail check and the turn-error retry guard (a retry spends a real turn and
// must not push past MaxTurns). MaxTurns == 0 is never spent.
func goalTurnBudgetSpent(gs *goal.GoalState) bool {
	return gs.Budget.MaxTurns > 0 && gs.TurnCount >= gs.Budget.MaxTurns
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
				// Defensive: a nil seam with verification enabled counts
				// as confirmed (same as "off").
				gs.Status = goal.StatusMet
				o.logInfo("goal_loop: goal met (no verifier configured)", "turn", turn)
				o.emitGoalStatus(ctx, gs, &goalVerification{marker: "confirmed"})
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
			outcome, verr := verifier(withGoalTurnScope(ctx, turnScope), gs, v, message, execResultOutput(execResult), bb, availableTools, deps)
			// A pause inside the verification pass INTERRUPTED it — the
			// condition was neither confirmed nor refuted. Suspend the
			// request (goal stays ACTIVE, Resume re-runs verification);
			// never synthesize not_met from an interrupted pass. Checked
			// before the confirm/reject branches for exactly that reason.
			// The gate's ALREADY-COMPUTED scope carries: the re-run
			// adjudication's fresh baseline postdates the adjudicated turn's
			// work, so without the carry the re-run would weigh a wrongly
			// empty scope.
			if isPaused(verr) {
				o.logInfo("goal_loop: verifier paused by signal (goal stays active)", "turn", turn)
				gs.TurnScopeCarry = scopeToCarry(turnScope)
				paused = true
				break
			}
			if outcome != nil && outcome.Confirmed {
				gs.Status = goal.StatusMet
				o.logInfo("goal_loop: goal met (verification confirmed)", "turn", turn)
				// The verifier's structured outcome (reason + evidence)
				// rides the goal_status snapshot so the UI shows WHY the
				// goal was confirmed, next to the claimed report
				// (gs.LastVerdict.Reason).
				o.emitGoalStatus(ctx, gs, &goalVerification{marker: "confirmed", reason: outcome.Reason, evidence: outcome.Evidence})
				break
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
				blockEvidence := v.Evidence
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
				break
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
			rejectEvidence := v.Evidence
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
			adjudication = &goalVerification{marker: "rejected"}
			if verr != nil {
				o.logInfo("goal_loop: met claim rejected by verifier (verifier error)", "turn", turn, "error", verr, "reason", rejectReason)
			} else {
				o.logInfo("goal_loop: met claim rejected by verifier", "turn", turn, "reason", rejectReason)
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
			// Halted on a turn error: resumable failure with the concrete
			// cause as the output (mirroring E2S's explicit-output
			// convention); the goal stays active for Resume to retry.
			execResult.Status = conductor.ExecutionStatusFailed
			execResult.Output = fmt.Sprintf("Goal run stopped after a turn error: %s\n\nThe goal is still active — resume to retry from the checkpoint.", turnErr)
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
		case "confirmed", "rejected", "off", "blocked":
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
// outcome value — "not_met" for a rejection, "blocked" for an unachievability
// verdict (the loop halts resumable-blocked on it). `created_at` is the goal
// run's identity stamp (GoalState.CreatedAt, the same stamp goal_status
// carries): attempt numbers reset per goal run, so the frontend's
// deterministic verdict-card id (`goal-verdict-{created_at}-{attempt}`)
// keys on BOTH — without the stamp a second goal run in the same session
// would overwrite the first run's same-attempt verdict card. The session
// event persister stores it as a chat message row (role goal_verdict,
// metadata kind goal_verdict) so the verdict survives a restart and renders
// in the chat stream — a persistent message, not a one-shot prompt line. See
// specs/domains/goal-mode.md.
func (o *Orchestrator) emitGoalVerdict(gs *goal.GoalState, r goal.GoalRejection, verdict string) {
	text := goalVerdictMessageText(r)
	if verdict == "blocked" {
		text = goalBlockedVerdictMessageText(r)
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

// defaultGoalVerifier is the production independent verifier: an ISOLATED
// Conductor pass on the same complexity-derived step budget as a working turn,
// reporting through declare_verification into a fresh memVerificationSink. It
// runs on a FRESH blackboard seeded with the met turn's work product — the
// FULL finish answer (execResultOutput → SetFinalResult, so read_final_result
// returns the executor's final report itself); its directive is seeded with
// the claimed verdict's reported evidence (the full report rides the claim's
// Reason), the goal's rejection journal ({prior_rejections}), the journal's
// structured findings ({unresolved_findings}), and the finished turn's change
// scope ({change_scope}); directive + toolset follow gs.VerificationMode, and
// the directive's PASS follows the adjudication's position in the chain —
// full on the first adjudication or an incomplete-scope escalation, delta on
// a repeat adjudication (the unresolved-findings + change-scope + cheap
// runnable clause re-check); a pass ending without a verdict is a
// REJECT; a cooperative pause inside the pass returns the agent.ErrPaused
// sentinel (nil outcome) so an interrupted verification is never misread as a
// rejection — a CONFIRMED verdict still wins. See specs/domains/goal-mode.md.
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
	// Fresh deps isolate the verifier from the loop's per-turn wiring; the
	// prior conversation history is preserved so it sees the agent's dialogue
	// context. Verification never resumes from a checkpoint.
	deps = o.buildConductorDeps(deps.conversationHistory, nil)
	deps.resumeSteps = nil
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

	verifierBB := conductor.NewMapBlackboard()
	verifierBB.SetOriginalRequest(message)
	if lastTurnOutput != "" {
		verifierBB.SetFinalResult(lastTurnOutput)
	}

	// The verification mode: the goal's stored mode, escalated to
	// re_derivation when the finished turn's change scope is incomplete
	// (shell used while git could not observe the workspace) — a scope the
	// verifier knows is partial must not anchor a plain verify-clause
	// re-run, so the fresh read-only re-derivation runs instead.
	verificationMode, escalated := goalVerificationModeForTurn(ctx, gs)
	if escalated {
		o.logInfo("goal verification: change scope incomplete (shell used, git unavailable) — escalating to re_derivation", "turn", gs.TurnCount)
	}
	// The pass mode: a REPEAT adjudication over a complete scope runs the
	// delta directive (the unresolved findings + the change scope + the
	// cheap runnable clause — the loop's repeated-adjudication economy); the
	// first adjudication of the chain and an escalated pass keep the full
	// directive. The pass shapes only the DIRECTIVE — the verdict semantics
	// (confirmed → met, rejected → the loop continues, blocked → halt,
	// paused → suspend) are pass-independent.
	passMode := goalVerificationPassModeForTurn(ctx, gs)
	if passMode == goal.VerificationPassDelta {
		o.logInfo("goal verification: delta pass (repeat adjudication — unresolved findings + change scope)", "turn", gs.TurnCount, "prior_rejections", len(gs.Rejections))
	}
	verifierTools := verifierToolFilter(availableTools, deps.disabledTools)
	if verificationMode == goal.VerificationModeReDerivation {
		verifierTools = verifierReDerivationToolFilter(availableTools, deps.disabledTools)
	}
	// The verifier's dispatch surface must match its advertised descriptor
	// set: verifierTools is a filtered subset of the session registry, and
	// deps.toolExec is the shared unrestricted executor — a hallucinated or
	// smuggled call (a hidden write_file, or delegate in the executable
	// mode) would otherwise dispatch through the session gates with no
	// knowledge of the verifier's grant. The catalog decorator labels every
	// call context with the advertised set; the registry's Gate 2c refuses
	// names outside it — the same mechanism that binds delegated subagents
	// to their grant (delegation_catalog.go). The verifier's delegations
	// re-wrap per child in buildSubAgentTask: the launcher's context builders
	// strip the label this decorator wrote onto the delegate call (it must
	// never inherit downward), and the decorator is first-writer-wins, so
	// each child's own catalog stays authoritative on its call contexts,
	// never this one.
	deps.toolExec = &delegationCatalogToolExec{
		inner:   deps.toolExec,
		catalog: tools.CatalogFromDescriptors(verifierTools),
	}
	// Read-only shell guard — the execute-group backstop of the read-only
	// mandate: execute is granted precisely so the verifier can re-run the
	// verify clause's checks (go test, npm test, tsc…), but a shell can
	// express every mutation the tool-level narrowing refuses. The guard is
	// the OUTERMOST executor decorator (first to see each call): it runs the
	// same deterministic flowsh analysis the registry attaches for every
	// bash_exec/posh_exec call and refuses commands with filesystem write
	// intent — recognized test/build runners pass (the analysis's own
	// driver recognition) — with an actionable read-only error. It is
	// ADDITIVE to the registry's gates: a command the guard passes still
	// flows through every group policy, judge and confirmation below; it
	// never weakens a security gate, only tightens the verifier's dispatch
	// surface.
	deps.toolExec = &verificationReadonlyToolExec{inner: deps.toolExec}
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
	deps.systemPromptOverride = func(ctx context.Context, msg string, modelMeta llm.ModelMetadata) string {
		return buildSpecializedSystemPromptWithLite(ctx, msg, modelMeta, directive, liteDirective)
	}

	// Inject a fresh sink so this pass's outcome is captured in isolation.
	sink := &memVerificationSink{}
	verifierCtx := tools.WithVerificationSink(ctx, sink)

	runResult, runErr := RunConductor(verifierCtx, message, verifierBB, verifierTools, deps, "")

	// A CONFIRMED verdict wins outright — a trailing pause cannot undo it.
	if outcome := sink.Last(); outcome != nil && outcome.Confirmed {
		return outcome, nil
	}

	// No CONFIRMED verdict + cooperative pause (in this pass or a spawned
	// delegate): interrupted, not refuted — report the pause sentinel so
	// runGoalTurns suspends instead of synthesizing a rejection. Checked
	// BEFORE the reject so a paused pass can never surface as rejected.
	if pausedRun(runErr, runResult) {
		if o.logger != nil {
			o.logger.Info("goal verification conductor run paused (goal stays active)", "error", runErr)
		}
		return nil, agent.ErrPaused
	}

	// A declared (non-confirmed) verdict stands — an explicit reject is a
	// genuine verdict, not a pause artifact.
	if outcome := sink.Last(); outcome != nil {
		return outcome, nil
	}

	if runErr != nil {
		if o.logger != nil {
			o.logger.Debug("goal verification conductor run returned error", "error", runErr)
		}
	}

	// No verdict declared: REJECT — the condition could not be independently
	// confirmed (step budget exhausted, or an error before declaring).
	reason := "verification pass ended without a verdict: the condition could not be independently confirmed"
	if err := ctx.Err(); err != nil {
		reason = fmt.Sprintf("verification pass ended without a verdict (context error: %s)", err)
	}
	return &tools.VerificationOutcome{
		Confirmed:  false,
		Reason:     reason,
		DeclaredAt: time.Now(),
	}, nil
}

// verificationReadonlyToolExec is the goal verifier's shell write guard: the
// outermost decorator on the verifier pass's tool executor, it intercepts
// bash_exec/posh_exec calls and refuses commands whose deterministic shell
// analysis shows filesystem write intent (see verifierShellWriteIntent) with
// an actionable read-only error. Every other tool name — and every command
// without write intent — passes through untouched, still subject to every
// registry gate below (group policies, judges, confirmations): the guard is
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
	_ tools.VerificationSink = (*memVerificationSink)(nil)
)
