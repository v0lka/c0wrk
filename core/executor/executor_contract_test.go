package executor

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// ============================================================================
// Builtin-level contract-rejection tracker
//
// ErrorKind=invalid_call results that are neither parse errors nor
// schema-validation rejections — a builtin's own argument contract rejecting
// the input — previously produced no escalating remedy: the model saw the
// same rejection text repeatedly with no escalation and no quote of what
// actually arrived. These tests pin the tracker: escalating nudge quoting
// the rejection and the raw arguments, class ownership (parse/validation/
// legacy do not count), per-tool streak keying, and the abort ladder.
// ============================================================================

// contractRejectAction is the tool call shape used across the tracker tests.
func contractRejectAction() llm.ToolCall {
	return llm.ToolCall{
		ID:    "call_1",
		Name:  "update_checklist",
		Input: json.RawMessage(`{"todo_list":"not a checklist"}`),
	}
}

func contractRejection() tools.ToolResult {
	return tools.InvalidCallResult("Invalid checklist format. line 1: each non-empty line must be a checkbox item starting with '- [ ] ' or '- [x] '.")
}

func TestContractRejectionNudge_EscalatesAndQuotes(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{})
	action := contractRejectAction()
	rejection := contractRejection()
	for i := 1; i <= 3; i++ {
		got, limit := exec.trackContractRejection(action, rejection.Content, rejection, i)
		if limit || !strings.Contains(got, fmt.Sprintf("rejected your call arguments %d times (invalid_call", i)) {
			t.Fatalf("rejection %d: observation=%q limit=%v", i, got, limit)
		}
		for _, want := range []string{rejection.Content, `"todo_list"`, "(truncated to ~300 chars)"} {
			if !strings.Contains(got, want) {
				t.Errorf("observation %q must include %q", got, want)
			}
		}
		if i == 1 {
			execErr := tools.ToolResult{Content: "boom", IsError: true, ErrorKind: tools.ToolErrorExecution}
			obs, limit := exec.trackContractRejection(action, execErr.Content, execErr, i)
			if limit || obs != execErr.Content || exec.contractRejectCount != 1 || exec.contractRejectTool != action.Name {
				t.Fatalf("execution error must leave the active count unchanged: observation=%q limit=%v tool=%q count=%d", obs, limit, exec.contractRejectTool, exec.contractRejectCount)
			}
		}
	}
	exec.trackContractRejection(action, "ok", tools.ToolResult{Content: "ok"}, 4)
	if exec.contractRejectCount != 0 || exec.contractRejectTool != "" {
		t.Errorf("success must reset the tracker, got tool=%q count=%d", exec.contractRejectTool, exec.contractRejectCount)
	}
}

// TestContractRejectionOwnership pins the class decomposition: parse-error
// and schema-validation observations belong to their own trackers and must
// NOT count toward the contract tracker; a legacy ErrorResult (ErrorKind "")
// is unclassified and must not count either. Owned observations pass through
// unmodified — no nudge, no counting.
func TestContractRejectionOwnership(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})
	action := contractRejectAction()

	tests := []struct {
		name   string
		result tools.ToolResult
	}{
		{"parse error", tools.InvalidCallResult("failed to parse input: unexpected end of JSON input")},
		{"schema validation", tools.InvalidCallResult(`input for "update_checklist" is invalid: missing required parameter "todo_list"; Required parameters: todo_list (string). Minimal example: {"todo_list":"<string>"}`)},
		{"tool not found", tools.InvalidCallResult("tool not found: functions.echo")},
		{"legacy error", tools.ErrorResult("boom")},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, limit := exec.trackContractRejection(action, tt.result.Content, tt.result, 1)
			if limit {
				t.Fatal("unexpected contract limit")
			}
			if got != tt.result.Content {
				t.Errorf("observation must pass through unmodified, got %q", got)
			}
			if exec.contractRejectCount != 0 {
				t.Errorf("%s must not count toward the contract streak, got %d", tt.name, exec.contractRejectCount)
			}
		})
	}
}

func TestContractRejectionPerToolCounts(t *testing.T) {
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, newMockToolExecutor(), &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, CircuitBreakerConfig{})
	rejection := contractRejection()
	for i, tool := range []string{"tool_a", "tool_a", "tool_b", "tool_a"} {
		want := []int{1, 2, 1, 1}[i]
		obs, limit := exec.trackContractRejection(llm.ToolCall{Name: tool}, rejection.Content, rejection, i+1)
		if limit || exec.contractRejectTool != tool || exec.contractRejectCount != want ||
			!strings.Contains(obs, fmt.Sprintf("Tool '%s' has rejected your call arguments %d times", tool, want)) {
			t.Fatalf("call %d: observation=%q limit=%v tool=%q count=%d", i+1, obs, limit, exec.contractRejectTool, exec.contractRejectCount)
		}
	}
}

// TestContractRejectionPipeline pins the full single-call wiring: a mock tool
// returning a builtin-level invalid_call rejection twice produces the
// escalating nudge on the step observation (with the rejection text and the
// raw arguments quoted) and the contract_reject_nudge diagnostic, while the
// tool itself still executes on every call.
func TestContractRejectionPipeline(t *testing.T) {
	diags := newDiagCapture()
	mockTools := newMockToolExecutor()
	mockTools.results["update_checklist"] = contractRejection()
	cfg := CircuitBreakerConfig{
		// Repeat detection disabled to isolate the contract tracker.
		RepeatNudgeThreshold: 0,
		RepeatAbortThreshold: 0,
	}
	exec := newExecutorDefaultHITL(&mockLLMCaller{}, mockTools, &mockTokenCounter{}, 10, diags, false, ToolResultBudget{}, cfg)

	input := json.RawMessage(`{"todo_list":"not a checklist"}`)
	resp := llmResponseWithToolCall("Updating the checklist", "update_checklist", input)
	action := resp.Message.ToolCalls[0]
	state := &runState{effectiveMaxSteps: 10}
	cw := newMockContextManager()

	for i := 1; i <= 2; i++ {
		if execResult, act, err := exec.processSingleToolCall(context.Background(), action, 0, resp.Message.ToolCalls, resp, "thinking", state, cw); err != nil || act != actionNone || execResult != nil {
			t.Fatalf("call %d must pass through: act=%v execResult=%v err=%v", i, act, execResult, err)
		}
		step := state.allSteps[len(state.allSteps)-1]
		if !step.IsError {
			t.Fatalf("call %d step must be an error step", i)
		}
		if !strings.Contains(step.Observation, fmt.Sprintf("rejected your call arguments %d times (invalid_call", i)) {
			t.Errorf("call %d observation must carry the escalating nudge, got %q", i, step.Observation)
		}
		if !strings.Contains(step.Observation, `"todo_list"`) {
			t.Errorf("call %d observation must quote the raw arguments, got %q", i, step.Observation)
		}
	}
	if !diags.found["contract_reject_nudge"] {
		t.Errorf("contract_reject_nudge diagnostic must be emitted, got %v", diags.found)
	}
	if len(mockTools.calls) != 2 {
		t.Errorf("the tool must still execute on every call, got %d executions", len(mockTools.calls))
	}
}

type contractRunEvents struct {
	recordingEvents
	kinds []tools.ToolErrorKind
}

func (e *contractRunEvents) ToolResultWithKind(stepNum, callIdx, resultLen int, preview string, isError bool, kind tools.ToolErrorKind) {
	e.kinds = append(e.kinds, kind)
	e.ToolResult(stepNum, callIdx, resultLen, preview, isError)
}

func TestExecutor_Run_ContractRejectionLimit(t *testing.T) {
	for _, tc := range []struct {
		name           string
		decision       StepLimitResponse
		wantNudge      string
		wantRejections int
	}{
		{"deny", StepLimitDeny, "", 3},
		{"allow_once", StepLimitAllowOnce, "ONE more chance", 4},
		{"allow_more", StepLimitAllowMore, "let you continue", 4},
		{"allow_always", StepLimitAllowAlways, "overridden the contract-rejection circuit breaker", 6},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var responses []*llm.ChatResponse
			for i := 1; i <= max(4, tc.wantRejections); i++ {
				resp := llmResponseWithToolCall("attempt", "update_checklist", checklistInput(fmt.Sprintf("bad item %d", i)))
				resp.Message.ToolCalls[0].ID = fmt.Sprintf("attempt-%d", i)
				responses = append(responses, resp)
			}
			responses = append(responses, llmResponseFinish("done", "completed"))
			registry := tools.NewToolRegistry()
			registry.Register(builtins.NewUpdateChecklistTool())
			cm := newMockContextManager()
			events := &contractRunEvents{}
			caller := &mockLLMCaller{responses: responses}
			exec := newExecutorDefaultHITL(caller, registry, &mockTokenCounter{}, 10, events, false, ToolResultBudget{}, CircuitBreakerConfig{ContractRejectAbortThreshold: 3})

			decisions := 0
			exec.SetHITLHandler(&testStepLimitAdapter{fn: func(_ context.Context, _, _ int, reason string) (StepLimitResponse, error) {
				decisions++
				if reason != "Tool 'update_checklist' failed its input contract 3 times" {
					t.Errorf("unexpected breaker reason: %q", reason)
				}
				if len(cm.steps) == 0 || !strings.Contains(cm.steps[len(cm.steps)-1].Observation, `"bad item 3"`) {
					t.Error("threshold rejection must already be in context before asking the user")
				}
				return tc.decision, nil
			}})

			result, err := exec.Run(t.Context(), []tools.ToolDescriptor{checklistToolDescriptor()}, cm)
			if err != nil {
				t.Fatal(err)
			}
			if decisions != 1 || result.Finished != (tc.wantNudge != "") {
				t.Fatalf("decisions=%d finished=%v output=%q", decisions, result.Finished, result.Output)
			}
			wantOutput := "completed"
			if tc.wantNudge == "" {
				wantOutput = "Aborted: tool 'update_checklist' failed its input contract 3 times"
			}
			if result.Output != wantOutput {
				t.Errorf("output=%q, want %q", result.Output, wantOutput)
			}
			for i, steps := range [][]Step{cm.steps, result.Steps} {
				calls := 0
				for j, step := range steps {
					if step.Action.Name != "update_checklist" {
						continue
					}
					calls++
					if !step.IsError || step.ErrorKind != tools.ToolErrorInvalidCall || step.Action.ID != fmt.Sprintf("attempt-%d", calls) ||
						!strings.Contains(step.Observation, fmt.Sprintf(`"bad item %d"`, calls)) {
						t.Errorf("steps[%d][%d]: incorrect typed rejection: %+v", i, j, step)
					}
					if calls == 3 && tc.wantNudge != "" && (j+1 == len(steps) || !strings.Contains(steps[j+1].UserNudge, tc.wantNudge)) {
						t.Errorf("steps[%d]: threshold rejection must precede the override nudge", i)
					}
				}
				if calls != tc.wantRejections {
					t.Errorf("steps[%d]: got %d checklist calls, want %d", i, calls, tc.wantRejections)
				}
			}
			invalidResults := 0
			for _, kind := range events.kinds {
				if kind == tools.ToolErrorInvalidCall {
					invalidResults++
				}
			}
			if invalidResults != tc.wantRejections {
				t.Errorf("got %d invalid_call events, want %d", invalidResults, tc.wantRejections)
			}
			var thresholdEvents []string
			for _, event := range events.events {
				if event == "ToolResult:3" || event == "StepComplete:3" {
					thresholdEvents = append(thresholdEvents, event)
				}
			}
			if !slices.Equal(thresholdEvents, []string{"ToolResult:3", "StepComplete:3"}) {
				t.Errorf("threshold step events: %v", thresholdEvents)
			}
		})
	}
}

func TestExecutor_RegisteredChecklistAcceptsJSONArray(t *testing.T) {
	registry := tools.NewToolRegistry()
	registry.Register(builtins.NewUpdateChecklistTool())
	caller := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("initialize", "update_checklist", json.RawMessage(`{"step_id":"explicit","todo_list":"[\"- [ ] A\",\"- [ ] B\"]"}`)),
		llmResponseWithToolCall("progress", "update_checklist", json.RawMessage(`{"step_id":"explicit","todo_list":"[\"- [x] A\",\"- [ ] B\"]"}`)),
		llmResponseFinish("done", "completed"),
	}}
	capture := newChecklistCloseCapture()
	ctx := WithStepTodoUpdateFunc(WithStepID(t.Context(), "fallback"), capture.update)
	exec := newExecutorDefaultHITL(caller, registry, &mockTokenCounter{}, 3, nil, false, ToolResultBudget{}, CircuitBreakerConfig{})
	result, err := exec.Run(ctx, []tools.ToolDescriptor{checklistToolDescriptor()}, newMockContextManager())
	if err != nil {
		t.Fatal(err)
	}
	if !result.Finished || len(result.Steps) < 2 {
		t.Fatalf("expected completed run with checklist steps: %+v", result)
	}
	first, second := result.Steps[0], result.Steps[1]
	if first.IsError || !strings.Contains(first.Observation, "0/2 done") ||
		second.IsError || !strings.Contains(second.Observation, "1/2 done") ||
		!strings.Contains(second.Observation, checklistBatchPositiveSuffix) {
		t.Fatalf("expected successful initialization and incremental feedback, got %q and %q", first.Observation, second.Observation)
	}
	if capture.calls != 3 || capture.stepID != "explicit" || !slices.Equal(capture.items, []TodoItem{{Text: "A", Checked: true}, {Text: "B", Checked: true}}) {
		t.Errorf("expected two builtin updates and one auto-close on explicit step, got %+v", capture)
	}
}
