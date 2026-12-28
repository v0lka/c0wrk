package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	sdktools "github.com/v0lka/fl1nt/tools"
)

const toolWaitDescription = `Purpose: pause the agent loop for a fixed number of seconds — a wall-clock wait that costs no shell call.
Use when: something you started outside the tool loop (a dev server, a watcher, a long build) needs time to reach a ready state and there is no useful work meanwhile. To wait for async delegations use wait_for_one / wait_for_all instead.
Inputs: seconds (positive number of seconds to block; values above 600 are clamped to 600 and reported in the result).
Outputs: a one-line confirmation ("Waited Ns."), plus the clamp note when the request was clamped. The user can end a wait early: the result then names the elapsed seconds, says the wait was interrupted by the user, and marks it as NOT an error — proceed normally; it is no evidence the awaited event happened.
Example: wait(seconds=3) after launching a dev server, then probe its port.
Anti-example: never run sleep through the shell tool; do not spin in a short wait-and-check loop — wait once for the expected duration, then check.`

// maxWaitSeconds caps one wait call so a mistyped duration cannot park the
// loop for an hour; the result names the clamp so the model knows it did not
// get what it asked for. Shared with wait_for_one/wait_for_all's timeout cap.
const maxWaitSeconds = 600

// WaitTool blocks the executor for a fixed wall-clock duration. It is the
// sanctioned way to wait: the alternative the model reaches for otherwise is
// `bash_exec("sleep N")`, which spends a shell call, shows up as a command
// in the UI, and runs under the shell policy/judge. The tool is in the
// system group (always present, no confirmation) and exempt from the
// executor's per-call timeout, the repeat/circuit breakers and the E2S
// watchdog by name — blocking IS its job.
// See specs/domains/tool-system/builtins.md (Waiting tools) and ADR-136.
type WaitTool struct {
	*sdktools.BaseTool
}

// NewWaitTool creates the wait tool.
func NewWaitTool() *WaitTool {
	return &WaitTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupSystem,
			ToolName:        "wait",
			ToolDescription: toolWaitDescription,
			Schema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"seconds": {"type": "number", "description": "Positive number of seconds to block; values above 600 are clamped to 600 and reported"}
	},
	"required": ["seconds"]
}`),
			Policy: sdktools.PolicyAlwaysAllow,
		},
	}
}

type waitInput struct {
	// Seconds is a pointer so a missing field is distinguishable from a
	// literal 0 — both are rejected the same way, but the pointer keeps the
	// zero-value from silently passing as a valid request.
	Seconds *float64 `json:"seconds"`
}

func (t *WaitTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params waitInput
	if err := json.Unmarshal(input, &params); err != nil {
		return sdktools.ParseInputError(err)
	}
	if params.Seconds == nil || *params.Seconds <= 0 {
		return sdktools.InvalidCallResult("wait: seconds must be a positive number"), nil
	}

	requested := *params.Seconds
	waitFor := requested
	var note string
	if waitFor > maxWaitSeconds {
		waitFor = maxWaitSeconds
		note = fmt.Sprintf(" (clamped from %ss to the %ds maximum)", formatWaitSeconds(requested), maxWaitSeconds)
	}

	start := time.Now()
	// A run wired with a WaitInterrupter can end this wait early from a user
	// action; without one the signal channel is nil and its select case can
	// never fire (legacy behavior). Registering BEFORE the timer starts is
	// what makes an interrupt that lands while Execute is between the
	// registration and the select still wake the wait: the channel is
	// closed, not sent, so the case is simply already ready.
	var reg *WaitRegistration
	var signal <-chan struct{}
	if interrupter := WaitInterrupterFrom(ctx); interrupter != nil {
		registered, release := interrupter.RegisterWait()
		defer release()
		reg, signal = registered, registered.Signal()
	}

	timer := time.NewTimer(time.Duration(waitFor * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		// A cancelled run must not report a completed wait — surface the
		// context error so the executor records an interrupted call.
		return sdktools.ToolResult{}, ctx.Err()
	case <-signal:
		// Stop keeps priority over the interrupt: select picks randomly
		// among ready cases, so a run torn down in the same instant the user
		// interrupted must still surface ctx.Err(), never a result.
		if err := ctx.Err(); err != nil {
			return sdktools.ToolResult{}, err
		}
		return interruptedWaitResult(waitFor, time.Since(start), reg.Reason(), note), nil
	}
	return sdktools.ToolResult{Content: fmt.Sprintf("Waited %ss.%s", formatWaitSeconds(waitFor), note)}, nil
}

// interruptedWaitResult is the wait tool's non-error early exit: it names
// how long the wait actually ran against the (post-clamp) duration it was
// waiting out, then states exactly the two facts it knows — the wait was
// ended by a user action, and that is not an error — without claiming
// anything about why the user acted or whether the awaited event happened.
// Only the message-nudge cause gets the shape that mentions the message,
// because that mechanism guarantees one follows; every other cause (the
// stop/interrupt button among them) renders the generic shape.
func interruptedWaitResult(requested float64, elapsed time.Duration, reason, clampNote string) sdktools.ToolResult {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Waited %ss of %ss. ", formatWaitSeconds(elapsed.Seconds()), formatWaitSeconds(requested))
	if reason == WaitInterruptNudgeReason {
		sb.WriteString("Interrupted: the user sent a message. Not an error — the message follows as the next user message.")
	} else {
		sb.WriteString("Interrupted by the user. Not an error — proceed.")
	}
	sb.WriteString(clampNote)
	return sdktools.ToolResult{Content: sb.String()}
}

// formatWaitSeconds renders a duration in seconds without a trailing
// ".0" for whole values (5, not 5.0) while keeping fractions (2.5).
func formatWaitSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', -1, 64)
}
