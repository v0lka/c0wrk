package core

// Pending-step substitution on resume — the restoration half of ADR-160
// (specs/decisions/160-pause-resume-continuity-execution-tree.md, §1–§2).
//
// A cooperative pause that trips while a tool call is in flight checkpoints
// the call as a PENDING step: the model's thought, reasoning and action are
// preserved, the observation is empty (memory.Step.Pending). Before the
// resumed run's first LLM call the system-driven wave (resumePausedWork)
// settles the work the call launched — paused delegates from their
// checkpoints, the plan through the DAG engine — and returns the outcomes
// BY ID. This file gives the pending step its real observation from those
// outcomes, built by the same builders a live call uses, BEFORE the
// trajectory is seeded into the ContextManager/Executor and before it is
// persisted: the model, the stored history and every later reader see the
// same substituted step, and no text about the pause or the resume exists
// anywhere in the model's context.
//
//   pending call     observation on resume
//   ──────────────   ─────────────────────
//   delegate         buildDelegateToolResult over the settled delegations (call order)
//   execute_plan     buildExecutePlanResult over the plan arm's per-step results
//   wait_for_one/all re-executed against a registry seeded with the settled delegations
//   anything else    the neutral "interrupted, side effects possible" fact about the tool
//                    (the plain wall-clock `wait` included — its timer is never re-run)
//
// A checkpoint written before the pending marker existed (legacy) carries no
// pending step; the interrupted orchestration call is recovered from the
// ledger specs instead — converted in place when the retired pause prose is
// on a completed step, synthesized from the unit specs otherwise — so a
// pre-ADR paused task resumes with the same continuity. A reconstruction
// that is impossible (an id with no settled unit, an unparseable call) is an
// EXPLICIT resumable error, never a silent placeholder.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// pendingCall is the interrupted tool call a paused checkpoint carries: the
// action plus its position in the trajectory. One checkpoint carries at most
// one (the executor's pause arm appends a single pending tail), but the
// substitution below resolves every pending step it finds defensively.
type pendingCall struct {
	call  llm.ToolCall
	index int
	// synthesized marks a step this resume created from the ledger specs (a
	// legacy checkpoint without a pending step) rather than one the pause arm
	// recorded — logged for the operator, never surfaced to the model.
	synthesized bool
}

// legacyPauseProse names the retired pause formulations a pre-ADR-160
// checkpoint wrote into a completed delegate/execute_plan step's
// observation (ADR-160 §1, context point 2). A completed orchestration step
// carrying one of them is the legacy form of a pending step: the call was
// recorded, its observation described the mechanism instead of the result.
var legacyPauseProse = []string{
	"## Delegations paused",                 // delegate: the paused-unit section header
	"paused by the user at a step boundary", // delegate: the per-unit pause sentence
	"Plan execution paused by the user",     // execute_plan: the paused-run report header
}

// preparePendingSteps resolves the checkpoint's interrupted call without
// touching the model-visible text yet: a typed pending step is taken as-is;
// a legacy completed orchestration step carrying the retired pause prose is
// converted in place (pending, no observation); a checkpoint with neither is
// rebuilt from the ledger specs when the task holds relaunchable delegate
// units or a paused plan step. The returned slice is a fresh copy whenever a
// step was modified or inserted (the caller's slice is never aliased into a
// mutation); ok reports whether a pending call exists at all.
func (o *Orchestrator) preparePendingSteps(resumeSteps []agent.Step, unitsToSettle []resumeUnit, bb conductor.Blackboard) ([]agent.Step, pendingCall, bool) {
	steps := resumeSteps

	// 1. The typed marker (ADR-160 §2): the pause arm's pending tail.
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Pending {
			return steps, pendingCall{call: steps[i].Action, index: i}, true
		}
	}

	// 2. Legacy: a completed delegate/execute_plan step whose observation is
	// the retired pause prose. The model's thought and the action are already
	// on the step — only the observation described the mechanism, so clear it
	// and let the wave's outcome fill it.
	for i := len(steps) - 1; i >= 0; i-- {
		s := steps[i]
		if !tools.IsSubstitutedCall(s.Action.Name) || !containsAny(s.Observation, legacyPauseProse) {
			continue
		}
		steps = slices.Clone(steps)
		steps[i].Pending = true
		steps[i].Observation = ""
		steps[i].IsError = false
		steps[i].ErrorKind = ""
		steps[i].Images = nil
		steps[i].CacheHash = "" // referenced the retired observation, not the substituted one
		o.logInfo("resume_task: legacy checkpoint — converting the recorded pause step into a pending step",
			"tool", s.Action.Name, "index", i)
		return steps, pendingCall{call: s.Action, index: i}, true
	}

	// 3. Legacy without any recorded orchestration step: synthesize the
	// interrupted call from the ledger specs — the delegate tasks are
	// rebuildable from the unit Spec (ADR-160 §1), and a paused plan-step
	// unit means an execute_plan call was in flight.
	if tasks := synthesizedDelegateTasks(unitsToSettle); len(tasks) > 0 {
		raw, err := json.Marshal(struct {
			Tasks []tools.DelegationTask `json:"tasks"`
		}{Tasks: tasks})
		if err != nil {
			o.logWarn("resume_task: legacy checkpoint — delegate spec synthesis failed", "error", err)
			return steps, pendingCall{}, false
		}
		call := llm.ToolCall{ID: synthesizedPendingCallID(ToolDelegate), Name: ToolDelegate, Input: raw}
		steps, idx := insertAfterLastAction(steps, agent.Step{Action: call, Pending: true})
		o.logInfo("resume_task: legacy checkpoint — synthesized the pending delegate step from the ledger specs",
			"tasks", len(tasks), "index", idx)
		return steps, pendingCall{call: call, index: idx, synthesized: true}, true
	}
	if pausedPlanStepInLedger(bb) {
		call := llm.ToolCall{ID: synthesizedPendingCallID(ToolExecutePlan), Name: ToolExecutePlan, Input: json.RawMessage(`{}`)}
		steps, idx := insertAfterLastAction(steps, agent.Step{Action: call, Pending: true})
		o.logInfo("resume_task: legacy checkpoint — synthesized the pending execute_plan step from the paused plan-step unit", "index", idx)
		return steps, pendingCall{call: call, index: idx, synthesized: true}, true
	}

	return steps, pendingCall{}, false
}

// substitutePendingSteps gives every pending step in the trajectory its real
// observation from the wave's outcomes (ADR-160 §2) and clears the marker.
// An impossible reconstruction returns an error wrapping
// tools.ErrPendingReconstruction; the caller surfaces it as an explicit
// resumable failure and leaves the persisted checkpoint untouched.
func (o *Orchestrator) substitutePendingSteps(ctx context.Context, steps []agent.Step, wave resumeWaveOutcome) ([]agent.Step, error) {
	out := steps
	cloned := false
	for i := range steps {
		if !steps[i].Pending {
			continue
		}
		if !cloned {
			out = slices.Clone(steps) // copy once, lazily — the caller's slice is never mutated
			cloned = true
		}
		res, err := o.pendingObservation(ctx, out[i].Action, wave)
		if err != nil {
			return nil, fmt.Errorf("resume: pending %s call: %w", out[i].Action.Name, err)
		}
		applySubstitutedObservation(&out[i], res, o.toolIsUntrusted(out[i].Action.Name))
		o.logInfo("resume_task: pending step substituted",
			"tool", out[i].Action.Name, "index", i, "is_error", res.IsError)
	}
	return out, nil
}

// pendingObservation renders one pending call's observation per tool
// (ADR-160 §2 table): delegate and execute_plan from the wave's settled
// outcomes, the registry waits re-executed against the seeded registry, every
// other call — the plain wall-clock `wait` included — resolved to the neutral
// interrupted fact (its timer is not re-run inside Resume).
func (o *Orchestrator) pendingObservation(ctx context.Context, call llm.ToolCall, wave resumeWaveOutcome) (sdktools.ToolResult, error) {
	switch name := call.Name; {
	case name == ToolDelegate:
		return tools.SubstituteDelegateCall(call, wave.settled)
	case name == ToolExecutePlan:
		return tools.SubstituteExecutePlanCall(wave.planSteps)
	case tools.IsWaitCall(name):
		return tools.SubstituteWaitCall(ctx, name, call.Input, wave.settled)
	default:
		return sdktools.ToolResult{Content: tools.InterruptedCallObservation}, nil
	}
}

// applySubstitutedObservation writes a live-call-shaped result onto the step
// exactly as the executor's completed path records one (observation, error
// flag and class, the untrusted stamp the tool's descriptor carries), and
// retires the pending marker.
func applySubstitutedObservation(step *agent.Step, res sdktools.ToolResult, untrusted bool) {
	observation := res.Content
	if observation == "" {
		observation = "(no output)" // the executor's non-empty rule for tool messages
	}
	step.Pending = false
	step.Observation = observation
	step.IsError = res.IsError
	step.ErrorKind = res.ErrorKind
	step.IsUntrusted = untrusted
	step.Images = nil
}

// substituteCheckpointPending gives a RELAUNCHED SUBAGENT's own pending step
// its real observation: a re-delegating parent's checkpoint ends with its
// interrupted delegate/wait call (the executor's pause arm records pending
// steps in every trajectory), and the children the wave settled before this
// launch — published under the parent's id through the context — are that
// call's outcome. Without the substitution the relaunched parent would read
// an empty observation and re-decide the delegation it already made.
// Steps without a pending marker are returned unchanged (no allocation).
func substituteCheckpointPending(ctx context.Context, parentID string, steps []agent.Step, isUntrusted func(string) bool) ([]agent.Step, error) {
	hasPending := false
	for i := range steps {
		if steps[i].Pending {
			hasPending = true
			break
		}
	}
	if !hasPending {
		return steps, nil
	}
	children := waveChildrenFrom(ctx)[parentID]
	out := slices.Clone(steps)
	for i := range out {
		if !out[i].Pending {
			continue
		}
		call := out[i].Action
		var res sdktools.ToolResult
		var err error
		switch name := call.Name; {
		case name == ToolDelegate:
			res, err = tools.SubstituteDelegateCall(call, children)
		case tools.IsWaitCall(name):
			res, err = tools.SubstituteWaitCall(ctx, name, call.Input, children)
		case name == ToolExecutePlan:
			err = fmt.Errorf("%w: execute_plan is Conductor-only and cannot be pending inside a subagent checkpoint", tools.ErrPendingReconstruction)
		default:
			res = sdktools.ToolResult{Content: tools.InterruptedCallObservation}
		}
		if err != nil {
			return nil, fmt.Errorf("delegation %q: pending %s call: %w", parentID, call.Name, err)
		}
		untrusted := false
		if isUntrusted != nil {
			untrusted = isUntrusted(call.Name)
		}
		applySubstitutedObservation(&out[i], res, untrusted)
	}
	return out, nil
}

// waveChildrenKey scopes the per-parent settled outcomes a resume wave
// publishes for the relaunches it performs (substituteCheckpointPending).
type waveChildrenKey struct{}

// withWaveChildren publishes the by-parent view of the settled units on the
// wave's launch context.
func withWaveChildren(ctx context.Context, children map[string]tools.SettledByID) context.Context {
	return context.WithValue(ctx, waveChildrenKey{}, children)
}

// waveChildrenFrom reads the published by-parent settled outcomes (nil when
// the context carries none — the ordinary conductor path).
func waveChildrenFrom(ctx context.Context) map[string]tools.SettledByID {
	children, _ := ctx.Value(waveChildrenKey{}).(map[string]tools.SettledByID)
	return children
}

// childrenByParent groups the settled units under their delegating unit's id
// — the lookup a relaunched parent's pending delegate call resolves its task
// ids against. Only units with a parent are grouped; the map is rebuilt per
// wave group so a parent launched later sees its children's final outcomes.
func childrenByParent(unitsToSettle []resumeUnit, settled tools.SettledByID) map[string]tools.SettledByID {
	var out map[string]tools.SettledByID
	for _, u := range unitsToSettle {
		if u.parentID == "" {
			continue
		}
		s, ok := settled[u.id]
		if !ok {
			continue
		}
		if out == nil {
			out = make(map[string]tools.SettledByID)
		}
		children, ok := out[u.parentID]
		if !ok {
			children = make(tools.SettledByID)
			out[u.parentID] = children
		}
		children[u.id] = s
	}
	return out
}

// synthesizedDelegateTasks rebuilds a legacy checkpoint's interrupted
// delegate call from the ledger specs: every relaunchable TOP-LEVEL unit
// (parentID ""), in ledger order, with its full registered task — the
// delegate/execute_plan arguments are rebuildable from the unit Spec
// (ADR-160 §1). Children are not listed: a sub-delegation belongs to its
// parent's own call, not to the conductor's.
func synthesizedDelegateTasks(unitsToSettle []resumeUnit) []tools.DelegationTask {
	var tasks []tools.DelegationTask
	for _, u := range unitsToSettle {
		if u.terminal() || u.parentID != "" || u.task.ID == "" {
			continue
		}
		tasks = append(tasks, u.task)
	}
	return tasks
}

// pausedPlanStepInLedger reports whether the task's durable ledger holds a
// plan-step unit in the paused state — the legacy evidence that an
// execute_plan call was in flight when the pause tripped (plan steps are not
// relaunchable units of the mainline funnel; the plan arm owns them).
func pausedPlanStepInLedger(bb conductor.Blackboard) bool {
	ledger := resumeLedgerFromBlackboard(bb)
	if ledger == nil {
		return false
	}
	recs, err := ledger.List()
	if err != nil {
		return false
	}
	for _, rec := range recs {
		if rec.Kind == units.UnitKindPlanStep && rec.Status == units.UnitStatusPaused {
			return true
		}
	}
	return false
}

// insertAfterLastAction inserts step after the trajectory's last step that
// carries a tool action — before the trailing nudge-only {role:user} steps
// the session manager appends after the checkpoint — and returns the new
// slice with the inserted step's index. A trajectory with no action step
// gets the step appended.
func insertAfterLastAction(steps []agent.Step, step agent.Step) (out []agent.Step, index int) {
	idx := len(steps)
	for i := len(steps) - 1; i >= 0; i-- {
		if steps[i].Action.Name != "" {
			idx = i + 1
			break
		}
	}
	out = make([]agent.Step, 0, len(steps)+1)
	out = append(out, steps[:idx]...)
	out = append(out, step)
	out = append(out, steps[idx:]...)
	return out, idx
}

// synthesizedPendingCallID is the tool-call id a synthesized pending step
// carries: every step with an action must have one (the ContextWindow renders
// the assistant+tool pair by it), and a deterministic id keeps two resumes of
// the same checkpoint byte-identical.
func synthesizedPendingCallID(toolName string) string {
	return "resume_pending_" + toolName
}

// settledReplay lifts the terminal units of the enumeration into the wave's
// by-id view — a unit that completed (or failed) BEFORE the pause is already
// settled; the wave replays it for dependency resolution and the pending
// call's result reports it, never re-runs it.
func settledReplay(unitsToSettle []resumeUnit) tools.SettledByID {
	out := make(tools.SettledByID)
	for _, u := range unitsToSettle {
		if !u.terminal() {
			continue
		}
		out[u.id] = settledFromUnit(u)
	}
	return out
}

// settledFromUnit renders a resume unit as a settled delegation in the status
// the delegate/wait builders render (completed/failed).
func settledFromUnit(u resumeUnit) tools.SettledDelegation {
	status := tools.DelegationStatusCompleted
	if u.status == units.UnitStatusFailed || u.execErr != nil {
		status = tools.DelegationStatusFailed
	}
	return tools.SettledDelegation{
		ID:      u.id,
		Summary: u.task.Summary,
		Mode:    u.task.Mode,
		Status:  status,
		Output:  u.output,
		Error:   u.execErr,
		Steps:   u.steps,
	}
}

// settledFromResults renders the launcher's results (the wave's relaunches)
// into the by-id view, keyed by delegation id.
func settledFromResults(results []tools.DelegationResult, unitsToSettle []resumeUnit) tools.SettledByID {
	modeAndSummary := make(map[string]resumeUnit, len(unitsToSettle))
	for _, u := range unitsToSettle {
		modeAndSummary[u.id] = u
	}
	out := make(tools.SettledByID, len(results))
	for _, r := range results {
		s := tools.SettledDelegation{ID: r.ID, Status: r.Status, Output: r.Output, Error: r.Error}
		if u, ok := modeAndSummary[r.ID]; ok {
			s.Summary, s.Mode = u.task.Summary, u.task.Mode
		}
		out[r.ID] = s
	}
	return out
}

// containsAny reports whether s contains any of the markers.
func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

// toolIsUntrusted reports whether the tool's output is untrusted external
// content (ASI07) — the stamp the executor's completed path puts on a step
// from the tool descriptor, mirrored onto a substituted observation so a
// subagent's output never enters the context without its fence.
func (o *Orchestrator) toolIsUntrusted(name string) bool {
	return o.toolRegistry != nil && o.toolRegistry.IsToolUntrusted(name)
}
