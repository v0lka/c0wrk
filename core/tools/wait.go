package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	sdktools "github.com/v0lka/sp4rk/tools"
)

const toolWaitDescription = `Purpose: pause the agent loop for a fixed number of seconds — a wall-clock wait that costs no shell call.
Use when: something you started outside the tool loop (a dev server, a watcher, a long build) needs time to reach a ready state and there is no useful work meanwhile. To wait for async delegations use wait_for_one / wait_for_all instead.
Inputs: seconds (positive number of seconds to block; values above 600 are clamped to 600 and reported in the result).
Outputs: a one-line confirmation ("Waited Ns."), plus the clamp note when the request was clamped.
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

	timer := time.NewTimer(time.Duration(waitFor * float64(time.Second)))
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-ctx.Done():
		// A cancelled run must not report a completed wait — surface the
		// context error so the executor records an interrupted call.
		return sdktools.ToolResult{}, ctx.Err()
	}
	return sdktools.ToolResult{Content: fmt.Sprintf("Waited %ss.%s", formatWaitSeconds(waitFor), note)}, nil
}

// formatWaitSeconds renders a duration in seconds without a trailing
// ".0" for whole values (5, not 5.0) while keeping fractions (2.5).
func formatWaitSeconds(seconds float64) string {
	return strconv.FormatFloat(seconds, 'f', -1, 64)
}
