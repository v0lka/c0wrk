package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// Pending-step substitution (ADR-160 §2, specs/decisions/
// 160-pause-resume-continuity-execution-tree.md). A cooperative pause that
// trips while a tool call is in flight checkpoints the call as a pending step
// (memory.Step.Pending — thought, reasoning and action preserved, no
// observation). On resume the system-driven wave settles the interrupted
// work BEFORE the model's first LLM call, and the pending step receives the
// REAL observation of that work — built by the same builders a live call
// uses — so the model's next prompt is the prompt it would have had if the
// call had returned. No text about the pause or the resume is written.
//
// The host (core/orchestrator_pending.go) owns the policy — which step is
// pending, which units feed it, what an impossible reconstruction means —
// and calls the seams below; this file owns only the per-tool rendering.

// SettledDelegation is one delegation the resume wave settled (a paused unit
// relaunched from its checkpoint) or replayed from the durable ledger (a
// unit that was already terminal before the pause), in the shape the
// substitution registry and the delegate result builder consume.
type SettledDelegation struct {
	ID      string
	Summary string
	// Mode is the unit's original mode ("blocking" | "async"); empty means
	// blocking, exactly like DelegationTask.Mode.
	Mode string
	// Status is the unit's status AFTER the wave: completed or failed for a
	// settled unit. A non-terminal status never reaches substitution (a unit
	// that paused again re-checkpoints the wave before any substitution).
	Status DelegationStatus
	Output string
	Error  error
	Steps  []agent.Step
}

// SettledByID is the resume wave's by-id view of every unit it settled or
// replayed — the lookup a pending delegate call resolves its task ids
// against, and the seed of the registry a pending wait call re-executes on.
type SettledByID map[string]SettledDelegation

// ErrPendingReconstruction reports that an interrupted call's real
// observation cannot be rebuilt from the settled outcomes — the call names
// an id that has no settled unit, its input is unparseable, or the plan arm
// produced nothing to report. The host surfaces it as an explicit resumable
// failure (ADR-160 §1: "reconstruction that is impossible is an explicit
// resumable error"), never as a silent fallback to a placeholder or a
// summary.
var ErrPendingReconstruction = errors.New("pending step reconstruction failed")

// IsSubstitutedCall reports whether a tool call's pending observation is the
// settled outcome of the work it launched — delegate (its delegations) and
// execute_plan (the plan arm's per-step results). Every other call is either
// re-executed (the registry waits) or resolved to the neutral interrupted
// result.
func IsSubstitutedCall(name string) bool {
	return name == "delegate" || name == "execute_plan"
}

// IsWaitCall reports whether a pending call is a pure wait over live
// registry state — `wait_for_one` / `wait_for_all`, re-executed on resume
// against a registry seeded with the settled delegations, never substituted
// (ADR-160 §2). The plain wall-clock `wait` is NOT a wait call: a timer is
// no function of registry state, and re-running it would re-pay its full
// duration (≤ 600 s) inside Resume, before the first LLM call and
// unobservable to the pause — it resolves to the neutral interrupted result
// like any other tool (ADR-160 §2 table, `wait` row).
func IsWaitCall(name string) bool {
	switch name {
	case "wait_for_one", "wait_for_all":
		return true
	}
	return false
}

// InterruptedCallObservation is the neutral observation for a pending call
// outside the orchestration/wait set: a fact about the TOOL (the call never
// returned; its side effects may have happened — the same assumption the
// executor makes when it abandons an interrupted call), not about the pause.
const InterruptedCallObservation = "Interrupted before completion: this call did not return a result. Its side effects may have occurred — verify the outcome before repeating the call."

// PendingDelegateTasks parses a pending delegate call's task list in call
// order. An unparseable input or an empty task list is a reconstruction
// failure (the call cannot be resolved to its units).
func PendingDelegateTasks(call llm.ToolCall) ([]DelegationTask, error) {
	var params delegateInput
	if err := json.Unmarshal(call.Input, &params); err != nil {
		return nil, fmt.Errorf("%w: delegate input is unparseable: %w", ErrPendingReconstruction, err)
	}
	if len(params.Tasks) == 0 {
		return nil, fmt.Errorf("%w: delegate input names no tasks", ErrPendingReconstruction)
	}
	return params.Tasks, nil
}

// SubstituteDelegateCall builds the pending delegate call's real result from
// the settled outcomes, by task id and in call order — the same
// buildDelegateToolResult a live call goes through, so the shape ("###
// <id>", "Status: completed|failed", output or error, the async-launch
// listing, the failure note) is identical. Every task id must have a settled
// unit; a missing or non-settled id is a reconstruction failure.
func SubstituteDelegateCall(call llm.ToolCall, settled SettledByID) (sdktools.ToolResult, error) {
	tasks, err := PendingDelegateTasks(call)
	if err != nil {
		return sdktools.ToolResult{}, err
	}
	results := make([]DelegationResult, 0, len(tasks))
	for _, t := range tasks {
		s, ok := settled[t.ID]
		if !ok {
			return sdktools.ToolResult{}, fmt.Errorf("%w: delegation %q has no settled outcome", ErrPendingReconstruction, t.ID)
		}
		// The wave settles every unit it relaunches (blocking-in-wave, so even
		// an originally async delegation has a terminal outcome here) and
		// replays the already-terminal ones; a running/pending/paused/cancelled
		// entry therefore means the unit was never settled by this wave.
		if s.Status != DelegationStatusCompleted && s.Status != DelegationStatusFailed {
			return sdktools.ToolResult{}, fmt.Errorf("%w: delegation %q is %q, not settled", ErrPendingReconstruction, t.ID, s.Status)
		}
		results = append(results, DelegationResult{ID: s.ID, Status: s.Status, Output: s.Output, Error: s.Error})
	}
	res, err := buildDelegateToolResult(results)
	if err != nil {
		// Unreachable by construction (paused statuses are rejected above);
		// kept as a typed failure so a future status can never leak the
		// control-flow sentinel into an observation.
		return sdktools.ToolResult{}, fmt.Errorf("%w: %w", ErrPendingReconstruction, err)
	}
	return res, nil
}

// SubstituteExecutePlanCall builds the pending execute_plan call's real
// per-step report from the plan arm's results — the same
// buildExecutePlanResult a completed live call goes through. Steps that were
// already successful before the pause are reported as completed by the plan
// arm without being re-run. An empty result set, or a result set that still
// carries a paused step, is a reconstruction failure.
func SubstituteExecutePlanCall(results []PlanStepResult) (sdktools.ToolResult, error) {
	if len(results) == 0 {
		return sdktools.ToolResult{}, fmt.Errorf("%w: the plan arm produced no step results", ErrPendingReconstruction)
	}
	res, err := buildExecutePlanResult(results)
	if err != nil {
		return sdktools.ToolResult{}, fmt.Errorf("%w: %w", ErrPendingReconstruction, err)
	}
	return res, nil
}

// SubstituteWaitCall re-executes a pending wait-family call against a fresh
// delegation registry seeded with every settled delegation, so the wait
// returns exactly what a live wait over that state returns: the "### <id>"
// Status/Output block of an already-settled delegation (the wave settles
// before the model's first call, so the wait never parks), or the live
// tool's own error for an id the registry does not know. The registry waits
// (wait_for_one / wait_for_all) are pure functions of registry state
// (ADR-136) — there is nothing to substitute, only to run again. The plain
// wall-clock `wait` is NOT a registry wait and never reaches this seam: the
// host resolves it to the neutral interrupted result like any other tool
// (re-running it would re-pay its wall-clock cost inside Resume, before the
// first LLM call and unobservable to the pause).
func SubstituteWaitCall(ctx context.Context, name string, input json.RawMessage, settled SettledByID) (sdktools.ToolResult, error) {
	registry := NewDelegationRegistry()
	SeedSettledDelegations(registry, settled)
	ctx = WithDelegationRegistry(ctx, registry)

	var waitTool interface {
		Execute(context.Context, json.RawMessage) (sdktools.ToolResult, error)
	}
	switch name {
	case "wait_for_one":
		waitTool = NewWaitForOneTool()
	case "wait_for_all":
		waitTool = NewWaitForAllTool()
	default:
		return sdktools.ToolResult{}, fmt.Errorf("%w: %q is not a registry wait tool", ErrPendingReconstruction, name)
	}
	return waitTool.Execute(ctx, input)
}

// SeedSettledDelegations registers every settled delegation in registry as
// an ALREADY-TERMINAL entry (completed / failed / cancelled / paused), in
// deterministic id order, so wait_for_one / wait_for_all resolve those ids
// and return the settled result inline exactly as a live wait would. Every
// host that seeds a registry from a resume wave's by-id view calls it (the
// pending wait call's re-execution, a resumed Conductor's own registry):
// a pre-pause async delegation the model later waits on is never an
// "unknown delegation id" (ADR-160 §2; delegation.md, "Waiting for async
// delegations"). Register, never RegisterTask: the spec sink must not fire —
// the durable ledger already holds these units. A failed unit without an
// error value keeps the status "failed" through errSettledWithoutError; a
// duplicate id keeps its first entry.
func SeedSettledDelegations(registry *DelegationRegistry, settled SettledByID) {
	if registry == nil {
		return
	}
	ids := make([]string, 0, len(settled))
	for id := range settled {
		ids = append(ids, id)
	}
	slices.Sort(ids) // deterministic registration order
	for _, id := range ids {
		s := settled[id]
		mode := s.Mode
		if mode == "" {
			mode = "blocking"
		}
		if err := registry.Register(id, s.Summary, nil, mode); err != nil {
			continue // a duplicate id cannot happen in the by-id view; never fatal here
		}
		switch s.Status {
		case DelegationStatusPaused:
			registry.CompletePaused(id, s.Output, s.Steps)
		case DelegationStatusCancelled:
			registry.Cancel(id)
		case DelegationStatusFailed:
			err := s.Error
			if err == nil {
				err = errSettledWithoutError
			}
			registry.Complete(id, s.Output, err, s.Steps)
		default:
			registry.Complete(id, s.Output, s.Error, s.Steps)
		}
	}
}

// errSettledWithoutError is the error value a FAILED settled unit carries
// into a seeded registry when its record holds no error — the wait tools
// render a failed delegation's error text, and the status must stay
// "failed" (the same "(no error recorded)" placeholder they print for a
// nil-error failed entry).
var errSettledWithoutError = errors.New("(no error recorded)")
