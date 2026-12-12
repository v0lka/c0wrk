package session

import (
	"strings"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// invalidToolCallPrefixes classify a tool result as an "invalid tool call"
// (malformation or argument-validation rejection, never runtime/policy
// refusals): specs/contracts/event-catalog.md, agent_metrics.invalid_tool_calls.
// These cover tool parse/lookup/batch-shape rejections and the executor's
// batch pre-flight aggregate (`batch rejected: …`, emitted only for schema
// validation). The *tools.InputValidationError render (`input for "TOOL" is
// invalid…`) is matched separately by isInputValidationError below, which
// mirrors the c0wrk executor's own joint discriminator rule.
var invalidToolCallPrefixes = []string{
	"failed to parse input",
	"validation error:",
	"tool not found:",
	"batch parse error:",
	"batch: no calls provided",
	"error: batch cannot be nested",
	"batch rejected:",
}

// isInputValidationError mirrors the c0wrk executor's isValidationError discriminator rule
// (core/executor/executor.go): every *tools.InputValidationError renders as
// `input for "TOOL" is invalid…` in exactly two joint forms (`is invalid: `
// and `is invalid at `), and the batch pre-flight aggregate embeds the same
// renders — covered by `batch rejected:` above. The `input for "TOOL"`
// discriminator alone is NOT enough: any error result could start with it
// (e.g. a future user-rejection render such as
// `input for "x" was rejected by the user`), and free untrusted text carrying
// only the joint forms must not fabricate model-fault metrics either — so
// both sides of the rule are required.
func isInputValidationError(c string) bool {
	return strings.HasPrefix(c, `input for "`) &&
		(strings.Contains(c, " is invalid: ") || strings.Contains(c, " is invalid at "))
}

// isInvalidToolCall prefix-matches case- and whitespace-insensitively, so
// classification is stable across message-formatting variations.
func isInvalidToolCall(content string) bool {
	c := strings.ToLower(strings.TrimSpace(content))
	if isInputValidationError(c) {
		return true
	}
	for _, prefix := range invalidToolCallPrefixes {
		if strings.HasPrefix(c, prefix) {
			return true
		}
	}
	return false
}

// classifyInvalidToolCall decides whether a tool result counts as an
// "invalid tool call" for the quality metrics (agent_metrics.invalid_tool_calls
// and the execution window's counter). The engine's typed class wins when it
// stamped one (ADR-137): invalid_call counts and execution does not — the
// text is never consulted, so a typed execution failure whose prose happens
// to match the heuristic is NOT counted and a typed invalid_call whose prose
// does not match it IS counted. Only an unclassified (zero-kind) result —
// ErrorResult, a legacy emitter, a host that predates the kind seam — falls
// back to the string heuristic above.
func classifyInvalidToolCall(kind sdktools.ToolErrorKind, content string) bool {
	switch kind {
	case sdktools.ToolErrorInvalidCall:
		return true
	case sdktools.ToolErrorExecution:
		return false
	}
	return isInvalidToolCall(content)
}
