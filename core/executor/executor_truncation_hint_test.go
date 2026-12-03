package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// parseErrorResult builds the exact ToolResult the registry's
// tools.ParseInputError produces for unparseable call arguments — the
// documented `failed to parse input:` invalid_call shape the truncation
// hint keys on.
func parseErrorResult(t *testing.T) tools.ToolResult {
	t.Helper()
	res, err := tools.ParseInputError(errors.New("unexpected end of JSON input"))
	if err != nil {
		t.Fatalf("tools.ParseInputError returned an error: %v", err)
	}
	return res
}

// schemaRejectionResult builds an invalid_call result that is NOT a parse
// failure: the registry's schema-validation rejection shape
// (`input for "TOOL" is invalid...`). Same ErrorKind, different remedy.
func schemaRejectionResult() tools.ToolResult {
	return tools.ToolResult{
		Content:   `input for "writer" is invalid: missing required parameter "path"`,
		IsError:   true,
		ErrorKind: tools.ToolErrorInvalidCall,
	}
}

// TestTruncationParseHint_ParseErrorsHintOnce pins the core contract: a
// response truncated by the output-token limit whose dispatched calls fail
// as parse-error invalid_calls carries the bounded remedy on the FIRST
// failing call's observation only — one shot per response even with
// several failed calls — and the emitted ToolResult events stay clean
// (the hint is LLM-context only, appended after emission).
func TestTruncationParseHint_ParseErrorsHintOnce(t *testing.T) {
	mockTools := newMockToolExecutor()
	mockTools.results["writer"] = parseErrorResult(t)
	events := &pairedToolEvents{}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, events, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	resp := llmResponseWithMultipleToolCalls("building files", []llm.ToolCall{
		{ID: "call_a", Name: "writer", Input: json.RawMessage(`{"path":"a.txt"}`)},
		{ID: "call_b", Name: "writer", Input: json.RawMessage(`{"path":"b.txt"}`)},
	})
	resp.TruncatedByTokenLimit = true

	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	_, act, err := exec.processToolCalls(context.Background(), resp, "thinking", state, cw)
	if err != nil {
		t.Fatalf("processToolCalls: %v", err)
	}
	if act != actionNone {
		t.Fatalf("action = %v, want actionNone", act)
	}
	if len(state.allSteps) != 2 {
		t.Fatalf("steps = %d, want 2", len(state.allSteps))
	}

	if !strings.Contains(state.allSteps[0].Observation, truncationParseHint) {
		t.Errorf("first parse-error step must carry the truncation hint, got: %s", state.allSteps[0].Observation)
	}
	if strings.Contains(state.allSteps[1].Observation, truncationParseHint) {
		t.Errorf("second parse-error step must NOT repeat the hint (one-shot per response), got: %s", state.allSteps[1].Observation)
	}
	// The remedy names the actual fixes: a smaller payload or splitting the work.
	for _, frag := range []string{"smaller payload", "split the work", "Do NOT repeat the same arguments"} {
		if !strings.Contains(state.allSteps[0].Observation, frag) {
			t.Errorf("hint must mention %q, got: %s", frag, state.allSteps[0].Observation)
		}
	}

	// The emitted event stream is untouched: the hint rides only the
	// LLM-bound observation, appended after the ToolResult emission. (The
	// parse tracker's own below-threshold nudge legitimately rides
	// pre-emission; the exactness claim here is about the truncation hint.)
	if len(events.results) != 2 {
		t.Fatalf("emitted ToolResult events = %d, want 2", len(events.results))
	}
	for i, rec := range events.results {
		if strings.Contains(rec.preview, truncationParseHint) {
			t.Errorf("emitted ToolResult event %d carries the hint; it must stay LLM-context only: %s", i, rec.preview)
		}
		if !strings.HasPrefix(rec.preview, parseInputErrorPrefix) {
			t.Errorf("emitted preview %d = %q, want the parse-error prefix %q", i, rec.preview, parseInputErrorPrefix)
		}
	}
}

// TestTruncationParseHint_TruncatedValidCallNoHint pins the second leg of
// the condition: truncation alone (all calls valid) adds no hint.
func TestTruncationParseHint_TruncatedValidCallNoHint(t *testing.T) {
	mockTools := newMockToolExecutor()
	mockTools.results["search"] = tools.ToolResult{Content: "found it"}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, &NoopEvents{}, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	resp := llmResponseWithToolCall("searching", "search", json.RawMessage(`{"query":"x"}`))
	resp.TruncatedByTokenLimit = true

	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	if _, _, err := exec.processToolCalls(context.Background(), resp, "thinking", state, cw); err != nil {
		t.Fatalf("processToolCalls: %v", err)
	}
	if len(state.allSteps) != 1 {
		t.Fatalf("steps = %d, want 1", len(state.allSteps))
	}
	if strings.Contains(state.allSteps[0].Observation, truncationParseHint) {
		t.Errorf("a truncated response with a valid call must not carry the hint, got: %s", state.allSteps[0].Observation)
	}
}

// TestTruncationParseHint_NonTruncatedParseErrorNoHint pins the third leg:
// a parse-error invalid_call on a NON-truncated response adds no hint (the
// regular parse-error tracker already covers that case).
func TestTruncationParseHint_NonTruncatedParseErrorNoHint(t *testing.T) {
	mockTools := newMockToolExecutor()
	mockTools.results["writer"] = parseErrorResult(t)
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, &NoopEvents{}, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	// TruncatedByTokenLimit stays false (zero value).
	resp := llmResponseWithToolCall("writing", "writer", json.RawMessage(`{"path":"a.txt"}`))

	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	if _, _, err := exec.processToolCalls(context.Background(), resp, "thinking", state, cw); err != nil {
		t.Fatalf("processToolCalls: %v", err)
	}
	if len(state.allSteps) != 1 {
		t.Fatalf("steps = %d, want 1", len(state.allSteps))
	}
	if strings.Contains(state.allSteps[0].Observation, truncationParseHint) {
		t.Errorf("a non-truncated parse error must not carry the hint, got: %s", state.allSteps[0].Observation)
	}
}

// TestTruncationParseHint_SchemaRejectionNoHint pins the discrimination
// within invalid_call: a schema rejection (JSON parsed fine, input
// violates the tool's schema) is not a truncation casualty — the arguments
// were complete, so re-issuing smaller would not help. No hint even on a
// truncated response.
func TestTruncationParseHint_SchemaRejectionNoHint(t *testing.T) {
	mockTools := newMockToolExecutor()
	mockTools.results["writer"] = schemaRejectionResult()
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, &NoopEvents{}, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	resp := llmResponseWithToolCall("writing", "writer", json.RawMessage(`{"path":"a.txt"}`))
	resp.TruncatedByTokenLimit = true

	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	if _, _, err := exec.processToolCalls(context.Background(), resp, "thinking", state, cw); err != nil {
		t.Fatalf("processToolCalls: %v", err)
	}
	if len(state.allSteps) != 1 {
		t.Fatalf("steps = %d, want 1", len(state.allSteps))
	}
	if state.allSteps[0].ErrorKind != tools.ToolErrorInvalidCall {
		t.Fatalf("ErrorKind = %v, want invalid_call (the discrimination is within the same class)", state.allSteps[0].ErrorKind)
	}
	if strings.Contains(state.allSteps[0].Observation, truncationParseHint) {
		t.Errorf("a schema rejection must not carry the hint, got: %s", state.allSteps[0].Observation)
	}
}

// TestTruncationParseHint_ReArmsNextResponse pins the latch scope: the
// one-shot bound is PER RESPONSE — the next truncated response (a fresh
// provider turn) may carry the hint again even though the previous one
// already spent it. The second response varies the arguments so the
// identical-repeat breaker does not intercept the call before it reaches
// the tool-result pipeline.
func TestTruncationParseHint_ReArmsNextResponse(t *testing.T) {
	mockTools := newMockToolExecutor()
	mockTools.results["writer"] = parseErrorResult(t)
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, &NoopEvents{}, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	inputs := []json.RawMessage{
		json.RawMessage(`{"path":"a.txt"}`),
		json.RawMessage(`{"path":"sub/b.txt"}`),
	}
	for i := 0; i < 2; i++ {
		resp := llmResponseWithToolCall("writing", "writer", inputs[i])
		resp.TruncatedByTokenLimit = true
		if _, _, err := exec.processToolCalls(context.Background(), resp, "thinking", state, cw); err != nil {
			t.Fatalf("response %d: processToolCalls: %v", i, err)
		}
	}
	if len(state.allSteps) != 2 {
		t.Fatalf("steps = %d, want 2 (one per response)", len(state.allSteps))
	}
	for i, want := range []bool{true, true} {
		if got := strings.Contains(state.allSteps[i].Observation, truncationParseHint); got != want {
			t.Errorf("step %d carries hint = %v, want %v", i, got, want)
		}
	}
}
