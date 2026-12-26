package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	sdktools "github.com/v0lka/fl1nt/tools"
)

const (
	// defaultDelegationWaitSeconds is the wait_for_* timeout when the caller
	// gives none — long enough for a typical subagent leg, short enough that a
	// forgotten delegation returns control (with a still-running listing)
	// instead of parking the Conductor for the whole cap.
	defaultDelegationWaitSeconds = 120
	// maxDelegationWaitSeconds caps the wait_for_* timeout, mirroring the
	// wait tool's maxWaitSeconds so no waiting tool can block a run longer.
	maxDelegationWaitSeconds = maxWaitSeconds
)

const toolWaitForOneDescription = `Purpose: block until one async delegation (launched with delegate mode=async) settles, then return its status and output inline.
Use when: delegate returned "Async delegations launched" and the next step needs that result — the call parks on the registry's wake-up signal instead of polling read_step_output or running sleep in the shell.
Inputs: delegate_id (the delegation id returned by delegate), timeout (optional seconds to wait; default 120, above 600 clamped to 600).
Outputs: a "### id" block with Status: and Output: (or Error:); on expiry a non-error "Still running after Ns" line — call again or cancel_delegation. The user can also end the wait early: the result is the same still-running listing behind a non-error "Interrupted by the user" line — nothing was cancelled.
Example: wait_for_one(delegate_id="del_1") right after the delegate call that launched del_1.
Anti-example: not for blocking delegations (they return inline); never use wait(seconds) or shell sleep to wait for a delegation; an unknown id is an error, not a wait.`

const toolWaitForAllDescription = `Purpose: block until every listed async delegation has settled, then return each one's status and output in a single result.
Use when: several delegate mode=async tasks are running and the next step needs all of them — one call replaces N wait_for_one calls and returns as soon as the last one settles.
Inputs: delegates (non-empty array of delegation ids returned by delegate; duplicates collapse), timeout (optional seconds; default 120, above 600 clamped to 600).
Outputs: one "### id" block per delegation with Status: and Output: (or Error:); on expiry a non-error "Still running after Ns: id (status), ..." line — call again or cancel_delegation. The user can also end the wait early: the result is the same still-running listing behind a non-error "Interrupted by the user" line — nothing was cancelled.
Example: wait_for_all(delegates=["del_1","del_2"]) after launching two async delegations.
Anti-example: not for blocking delegations (they return inline); never poll with shell sleep; one unknown id fails the whole call before any waiting.`

// WaitForOneTool blocks until a single delegation reaches a terminal state.
type WaitForOneTool struct {
	*sdktools.BaseTool
}

// NewWaitForOneTool creates the wait_for_one tool. Untrusted (ASI07): the
// settled result embeds a subagent's output verbatim, exactly like the
// blocking delegate result, so it gets the same indirect-injection marking.
func NewWaitForOneTool() *WaitForOneTool {
	return &WaitForOneTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupSystem,
			ToolName:        "wait_for_one",
			ToolDescription: toolWaitForOneDescription,
			Schema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"delegate_id": {"type": "string", "description": "The delegation id to wait for, as returned by delegate"},
		"timeout": {"type": "number", "description": "Seconds to wait before returning a still-running listing (default 120; above 600 clamped to 600)"}
	},
	"required": ["delegate_id"]
}`),
			Policy:    sdktools.PolicyAlwaysAllow,
			Untrusted: true,
		},
	}
}

// WaitForAllTool blocks until every listed delegation reaches a terminal
// state.
type WaitForAllTool struct {
	*sdktools.BaseTool
}

// NewWaitForAllTool creates the wait_for_all tool. Untrusted (ASI07): the
// settled result embeds subagent output verbatim, exactly like the blocking
// delegate result, so it gets the same indirect-injection marking.
func NewWaitForAllTool() *WaitForAllTool {
	return &WaitForAllTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupSystem,
			ToolName:        "wait_for_all",
			ToolDescription: toolWaitForAllDescription,
			Schema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"delegates": {
			"type": "array",
			"minItems": 1,
			"items": {"type": "string"},
			"description": "Delegation ids to wait for, as returned by delegate (duplicates collapse)"
		},
		"timeout": {"type": "number", "description": "Seconds to wait before returning a still-running listing (default 120; above 600 clamped to 600)"}
	},
	"required": ["delegates"]
}`),
			Policy:    sdktools.PolicyAlwaysAllow,
			Untrusted: true,
		},
	}
}

type waitForOneInput struct {
	DelegateID string   `json:"delegate_id"`
	Timeout    *float64 `json:"timeout"`
}

type waitForAllInput struct {
	Delegates []string `json:"delegates"`
	Timeout   *float64 `json:"timeout"`
}

func (t *WaitForOneTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params waitForOneInput
	if err := json.Unmarshal(input, &params); err != nil {
		return sdktools.ParseInputError(err)
	}
	params.DelegateID = strings.TrimSpace(params.DelegateID)
	if params.DelegateID == "" {
		return sdktools.InvalidCallResult("wait_for_one: delegate_id is required"), nil
	}
	timeout, err := resolveDelegationWaitTimeout("wait_for_one", params.Timeout)
	if err != nil {
		return sdktools.InvalidCallResult("%v", err), nil
	}
	registry := DelegationRegistryFrom(ctx)
	if registry == nil {
		return sdktools.ErrorResult("wait_for_one: no delegation registry in context"), nil
	}
	return waitDelegations(ctx, registry, "wait_for_one", []string{params.DelegateID}, timeout)
}

func (t *WaitForAllTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params waitForAllInput
	if err := json.Unmarshal(input, &params); err != nil {
		return sdktools.ParseInputError(err)
	}
	if len(params.Delegates) == 0 {
		return sdktools.InvalidCallResult("wait_for_all: delegates must list at least one delegation id"), nil
	}
	timeout, err := resolveDelegationWaitTimeout("wait_for_all", params.Timeout)
	if err != nil {
		return sdktools.InvalidCallResult("%v", err), nil
	}
	registry := DelegationRegistryFrom(ctx)
	if registry == nil {
		return sdktools.ErrorResult("wait_for_all: no delegation registry in context"), nil
	}
	return waitDelegations(ctx, registry, "wait_for_all", params.Delegates, timeout)
}

// resolveDelegationWaitTimeout turns the optional timeout argument into a
// duration: absent = the default, non-positive = an invalid call, above the
// cap = clamped to the cap.
func resolveDelegationWaitTimeout(toolName string, timeout *float64) (time.Duration, error) {
	seconds := float64(defaultDelegationWaitSeconds)
	if timeout != nil {
		if *timeout <= 0 {
			return 0, fmt.Errorf("%s: timeout must be a positive number of seconds", toolName)
		}
		seconds = *timeout
	}
	if seconds > maxDelegationWaitSeconds {
		seconds = maxDelegationWaitSeconds
	}
	return time.Duration(seconds * float64(time.Second)), nil
}

// waitDelegations is the shared wait loop behind wait_for_one/wait_for_all.
// Every id is validated up front (an unknown id names itself in ONE error
// that lists them all, so the model fixes the whole list in one retry);
// duplicates collapse. The loop then parks until every delegation is
// terminal (completed/failed/cancelled/paused), the timeout expires (a
// non-error still-running listing — the delegations keep running), a user
// interrupt ends the wait early (the same listing behind a non-error
// "Interrupted by the user" line), or the context is cancelled (the error
// is surfaced, never a "waited" result).
func waitDelegations(ctx context.Context, registry *DelegationRegistry, toolName string, ids []string, timeout time.Duration) (sdktools.ToolResult, error) {
	seen := make(map[string]struct{}, len(ids))
	unique := make([]string, 0, len(ids))
	var unknown []string
	for _, id := range ids {
		id = strings.TrimSpace(id)
		if _, dup := seen[id]; dup {
			continue
		}
		seen[id] = struct{}{}
		unique = append(unique, id)
		if !registry.Has(id) {
			unknown = append(unknown, id)
		}
	}
	if len(unknown) > 0 {
		return sdktools.ErrorResult("%s: unknown delegation id(s): %s", toolName, strings.Join(unknown, ", ")), nil
	}
	if len(unique) == 0 {
		return sdktools.ErrorResult("%s: no delegation ids to wait for", toolName), nil
	}

	// A run wired with a WaitInterrupter can end this wait early from a user
	// action; without one the signal channel is nil and its select case can
	// never fire (legacy behavior). Registered before the loop starts, so an
	// interrupt landing in the gap is already pending as a closed channel.
	// The listing shape below does not render the cause, so only the signal
	// channel is kept.
	var signal <-chan struct{}
	if interrupter := WaitInterrupterFrom(ctx); interrupter != nil {
		registered, release := interrupter.RegisterWait()
		defer release()
		signal = registered.Signal()
	}

	start := time.Now()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		// Take the wake-up channel BEFORE reading state. The reverse order
		// loses wake-ups: a transition landing between the state read (not
		// terminal yet) and the channel grab closes the PREVIOUS channel and
		// installs a fresh open one, which we then take and park on — missing
		// the transition until the next one or the timeout. With this order
		// the transition either closes the channel we already hold (we wake)
		// or happened before we took it (the state read sees it).
		changed := registry.StateChanged()
		if allDelegationsTerminal(registry, unique) {
			break
		}
		// Stop priority: a context already cancelled wins even when an
		// interrupt signal is pending too — select would otherwise choose
		// between the two ready cases at random.
		if err := ctx.Err(); err != nil {
			return sdktools.ToolResult{}, err
		}
		interrupted := false
		select {
		case <-changed:
		case <-timer.C:
			// A settle transition can land in the same window the timer fires
			// (select picks randomly among ready cases): re-check, so a list
			// that just settled reports its results instead of an empty
			// "Still running after Ns: ." listing.
			if allDelegationsTerminal(registry, unique) {
				return settledDelegationsResult(registry, unique), nil
			}
			return stillRunningResult(toolName, registry, unique, timeout), nil
		case <-ctx.Done():
			return sdktools.ToolResult{}, ctx.Err()
		case <-signal:
			interrupted = true
		}
		if interrupted {
			// Stop keeps priority over the interrupt: re-check after the
			// interrupt branch, because select picked it among ready cases
			// and the run may have been cancelled in the same instant.
			if err := ctx.Err(); err != nil {
				return sdktools.ToolResult{}, err
			}
			if allDelegationsTerminal(registry, unique) {
				return settledDelegationsResult(registry, unique), nil
			}
			return interruptedDelegationsResult(toolName, registry, unique, time.Since(start)), nil
		}
	}
	return settledDelegationsResult(registry, unique), nil
}

// allDelegationsTerminal reports whether every id is in a terminal state.
// An id that vanished from the registry (never happens — entries are never
// removed) counts as terminal so the loop cannot spin on it.
func allDelegationsTerminal(registry *DelegationRegistry, ids []string) bool {
	for _, id := range ids {
		d := registry.Get(id)
		if d == nil {
			continue
		}
		if !isTerminalDelegationStatus(d.Status) {
			return false
		}
	}
	return true
}

// isTerminalDelegationStatus lists the states a waiter treats as settled:
// the three IsCompleted states plus paused — a cooperative pause is a
// recoverable checkpoint the Conductor must see, not something to keep
// waiting through.
func isTerminalDelegationStatus(status DelegationStatus) bool {
	switch status {
	case DelegationStatusCompleted, DelegationStatusFailed, DelegationStatusCancelled, DelegationStatusPaused:
		return true
	}
	return false
}

// settledDelegationsResult renders one "### id" block per delegation with
// its Status and Output (or Error), mirroring the delegate tool's blocking
// result shape so the model reads both the same way.
func settledDelegationsResult(registry *DelegationRegistry, ids []string) sdktools.ToolResult {
	var sb strings.Builder
	for _, id := range ids {
		d := registry.Get(id)
		if d == nil {
			continue
		}
		fmt.Fprintf(&sb, "### %s\n", id)
		switch d.Status {
		case DelegationStatusFailed:
			if d.Error != nil {
				fmt.Fprintf(&sb, "Status: failed\nError: %s\n\n", d.Error.Error())
			} else {
				sb.WriteString("Status: failed\nError: (no error recorded)\n\n")
			}
		case DelegationStatusCancelled:
			sb.WriteString("Status: cancelled\n\n")
		case DelegationStatusPaused:
			fmt.Fprintf(&sb, "Status: paused\nOutput:\n%s\n\n", d.Output)
		case DelegationStatusCompleted:
			fmt.Fprintf(&sb, "Status: completed\nOutput:\n%s\n\n", d.Output)
		default:
			// Unreachable from the wait loop (callers render only after
			// allDelegationsTerminal); a future non-terminal status must
			// fail loud here instead of being reported as a completion.
			fmt.Fprintf(&sb, "Status: %s\nOutput:\n%s\n\n", d.Status, d.Output)
		}
	}
	if sb.Len() == 0 {
		return sdktools.ErrorResult("wait_for_*: no delegation results to report")
	}
	return sdktools.ToolResult{Content: sb.String()}
}

// stillRunningResult is the non-error timeout outcome, and the shared
// listing builder behind the user-interrupt outcome too
// (interruptedDelegationsResult renders it behind its prefix): it names
// every not-yet-terminal delegation with its live status and tells the
// model how to continue (wait again) or stop (cancel) — never an IsError,
// because nothing failed: the delegations are simply still running. When
// nothing is left to name (every id turned terminal between the caller's
// check and this render), it degrades to the settled listing rather than
// printing an empty "Still running after Ns: ." line.
func stillRunningResult(toolName string, registry *DelegationRegistry, ids []string, timeout time.Duration) sdktools.ToolResult {
	parts := nonTerminalDelegationParts(registry, ids)
	if len(parts) == 0 {
		return settledDelegationsResult(registry, ids)
	}
	return sdktools.ToolResult{Content: fmt.Sprintf(
		"Still running after %ss: %s. Call %s again to keep waiting, or cancel_delegation to stop a delegation that is no longer wanted.",
		formatWaitSeconds(timeout.Seconds()), strings.Join(parts, ", "), toolName,
	)}
}

// interruptedDelegationsResult is the non-error user-interrupt outcome: the
// same still-running listing the timeout produces (the delegations were not
// touched — they keep running), prefixed by the user-interrupt sentence that
// states the two facts the tool knows — the wait was ended by a user action,
// and that is not an error — without claiming whether the awaited event
// happened. When every delegation settled in the render window the prefix is
// dropped: an "Interrupted ... the delegations keep running" line on top of a
// completed listing would contradict it, and the settled results already
// answer the call.
func interruptedDelegationsResult(toolName string, registry *DelegationRegistry, ids []string, elapsed time.Duration) sdktools.ToolResult {
	listing := stillRunningResult(toolName, registry, ids, elapsed)
	if allDelegationsTerminal(registry, ids) {
		// The listing degraded to the settled fallback (all ids terminal
		// in the render window) — return it untouched: the prefix would
		// contradict completed results.
		return listing
	}
	return sdktools.ToolResult{Content: fmt.Sprintf(
		"Interrupted by the user after %ss. Not an error — the delegations keep running. %s",
		formatWaitSeconds(elapsed.Seconds()), listing.Content,
	)}
}

// nonTerminalDelegationParts names every not-yet-terminal id with its live
// status, in request order — the body both listings share.
func nonTerminalDelegationParts(registry *DelegationRegistry, ids []string) []string {
	parts := make([]string, 0, len(ids))
	for _, id := range ids {
		d := registry.Get(id)
		if d == nil || isTerminalDelegationStatus(d.Status) {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s (%s)", id, d.Status))
	}
	return parts
}
