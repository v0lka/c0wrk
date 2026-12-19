package executor

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// This file pins the executor side of ADR-160 §2
// (specs/decisions/160-pause-resume-continuity-execution-tree.md): when the
// cooperative pause trips while a tool call is in flight — observed by the
// watchdog tick, or reported by the tool itself as agent.ErrPaused — the
// checkpoint's last step is the interrupted call itself, marked Pending, so
// the model's decision (thought, reasoning, action) survives the pause and the
// resume wave can substitute the real observation.

// tripOnceStarted arms the pause checker to trip only after the blocking tool
// has actually started, so the step-boundary check (which runs BEFORE
// dispatch) cannot fire first — the pause is observed mid-call, with the
// model response in hand.
func tripOnceStarted(started <-chan struct{}) func(context.Context) bool {
	return func(context.Context) bool {
		select {
		case <-started:
			return true
		default:
			return false
		}
	}
}

// assertPendingStep checks that step is the checkpoint record of the
// interrupted call: the action is preserved verbatim, no observation, the
// marker set, and the wire form carries "pending":true (what the blackboard
// and the unit ledger persist).
func assertPendingStep(t *testing.T, step Step, wantTool, wantInput string) {
	t.Helper()
	if !step.Pending {
		t.Fatalf("the interrupted call's step must be marked Pending, got %+v", step)
	}
	if step.Action.Name != wantTool {
		t.Fatalf("pending step Action.Name = %q, want %q", step.Action.Name, wantTool)
	}
	if got := string(step.Action.Input); got != wantInput {
		t.Fatalf("pending step Action.Input = %s, want %s", got, wantInput)
	}
	if step.Observation != "" {
		t.Fatalf("a pending step carries no observation until the resume path substitutes one, got %q", step.Observation)
	}
	if step.IsError {
		t.Fatal("a pending step is not an error — the call was interrupted, not failed")
	}
	raw, err := json.Marshal(step)
	if err != nil {
		t.Fatalf("marshal pending step: %v", err)
	}
	if !strings.Contains(string(raw), `"pending":true`) {
		t.Fatalf("the pending marker must serialize on the wire, got %s", raw)
	}
}

// TestExecutor_Run_PauseMidToolCall_RecordsPendingStep: the pause observed by
// the watchdog while a tool is blocked records the interrupted call — thought
// and action — as the checkpoint's single, pending step.
func TestExecutor_Run_PauseMidToolCall_RecordsPendingStep(t *testing.T) {
	blocking := newBlockingToolExecutor()
	t.Cleanup(func() { close(blocking.release) })

	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("call the blocking tool", "block_tool", json.RawMessage(`{"k":"v"}`)),
	}}
	exec := newExecutorDefaultHITL(mockLLM, blocking, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))
	exec.SetPauseChecker(tripOnceStarted(blocking.started))

	result, err := runExecutorBounded(context.Background(), t, exec, blockToolDescriptors())
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if result == nil || result.Finished {
		t.Fatalf("expected an unfinished paused checkpoint, got %+v", result)
	}
	if len(result.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1 (the interrupted call as the pending tail)", len(result.Steps))
	}
	assertPendingStep(t, result.Steps[0], "block_tool", `{"k":"v"}`)
	if result.Steps[0].Thought != "call the blocking tool" {
		t.Fatalf("the response's thought must ride the pending step, got %q", result.Steps[0].Thought)
	}
	if result.Steps[0].TokensUsed != 150 {
		t.Fatalf("pending step TokensUsed = %d, want the response's 150 (100 in + 50 out)", result.Steps[0].TokensUsed)
	}
}

// TestExecutor_Run_ToolReportedPause_RecordsPendingStep: a tool that itself
// returns agent.ErrPaused (an orchestration tool whose sub-results paused —
// delegate/execute_plan, ADR-160 §2) takes the same pause path with no pause
// checker installed: the call is checkpointed as a pending step and the run
// ends with ErrPaused, never with the sentinel rendered as a result.
func TestExecutor_Run_ToolReportedPause_RecordsPendingStep(t *testing.T) {
	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("delegate the refactor", "delegate", json.RawMessage(`{"tasks":[{"id":"d1","summary":"s","task":"do work"}]}`)),
	}}
	mockTools := newMockToolExecutor()
	mockTools.errors["delegate"] = agent.ErrPaused
	cm := newMockContextManager()
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig)

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{
		{Name: "delegate", Description: "launch subagents", Source: "core"},
	}, cm)
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused from a tool-reported pause, got %v", err)
	}
	if result == nil || result.Finished {
		t.Fatalf("expected an unfinished paused checkpoint, got %+v", result)
	}
	if len(result.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1 (the interrupted delegate call)", len(result.Steps))
	}
	want := `{"tasks":[{"id":"d1","summary":"s","task":"do work"}]}`
	assertPendingStep(t, result.Steps[0], "delegate", want)
	if result.Steps[0].Thought != "delegate the refactor" {
		t.Fatalf("the response's thought must ride the pending step, got %q", result.Steps[0].Thought)
	}
	// The ContextWindow mirror carries the same pending step — the executor
	// result and the window stay in lockstep like every other step.
	if len(cm.steps) != 1 || !cm.steps[0].Pending {
		t.Fatalf("the ContextWindow must hold the pending step too, got %+v", cm.steps)
	}
}

// routingBlockingToolExecutor returns a canned result for every tool except
// blockTool, which blocks until release regardless of context — the stand-in
// for a batch sub-call still in flight when the pause trips.
type routingBlockingToolExecutor struct {
	started chan struct{}
	release chan struct{}
	once    sync.Once
}

func newRoutingBlockingToolExecutor() *routingBlockingToolExecutor {
	return &routingBlockingToolExecutor{
		started: make(chan struct{}),
		release: make(chan struct{}),
	}
}

func (r *routingBlockingToolExecutor) Execute(_ context.Context, name string, _ json.RawMessage) (tools.ToolResult, error) {
	if name == "block_tool" {
		r.once.Do(func() { close(r.started) })
		<-r.release
		return tools.ToolResult{Content: "released"}, nil
	}
	return tools.ToolResult{Content: name + " ok"}, nil
}

func (r *routingBlockingToolExecutor) GetToolSource(string) string { return "core" }

func (r *routingBlockingToolExecutor) IsToolUntrusted(string) bool { return false }

func (r *routingBlockingToolExecutor) CacheStrategy(context.Context, string, json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// TestExecutor_Run_PauseMidBatch_RecordsCompletedSiblingsAndPending: in a
// grouped (batch) call the siblings that completed before the pause are
// recorded as ordinary steps and the interrupted sub-call is the pending
// tail; the response's thought rides the first materialized step only.
func TestExecutor_Run_PauseMidBatch_RecordsCompletedSiblingsAndPending(t *testing.T) {
	routing := newRoutingBlockingToolExecutor()
	t.Cleanup(func() { close(routing.release) })

	batchInput, err := json.Marshal(map[string]any{
		"calls": []map[string]any{
			{"tool": "fast_tool", "input": json.RawMessage(`{"n":1}`)},
			{"tool": "block_tool", "input": json.RawMessage(`{"n":2}`)},
		},
	})
	if err != nil {
		t.Fatalf("marshal batch input: %v", err)
	}

	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("batch the reads", tools.ToolBatch, batchInput),
	}}
	exec := newExecutorDefaultHITL(mockLLM, routing, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))
	exec.SetPauseChecker(tripOnceStarted(routing.started))

	result, err := runExecutorBounded(context.Background(), t, exec, []tools.ToolDescriptor{
		{Name: "fast_tool", Description: "fast", Source: "core"},
		{Name: "block_tool", Description: "blocks", Source: "core"},
	})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if result == nil || result.Finished {
		t.Fatalf("expected an unfinished paused checkpoint, got %+v", result)
	}
	if len(result.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2 (completed sibling + pending tail)", len(result.Steps))
	}

	done, pending := result.Steps[0], result.Steps[1]
	if done.Pending {
		t.Fatalf("the completed sibling must be an ordinary step, got Pending=true: %+v", done)
	}
	if !strings.HasSuffix(done.Action.ID, "_sub_0") || done.Action.Name != "fast_tool" {
		t.Fatalf("first step must be the first sub-call, got id %q name %q", done.Action.ID, done.Action.Name)
	}
	if done.Observation != "fast_tool ok" {
		t.Fatalf("completed sibling Observation = %q, want %q", done.Observation, "fast_tool ok")
	}
	if done.Thought != "batch the reads" {
		t.Fatalf("the response's thought must ride the group's first materialized step, got %q", done.Thought)
	}
	if !strings.HasSuffix(pending.Action.ID, "_sub_1") || pending.Action.Name != "block_tool" {
		t.Fatalf("the pending tail must be the interrupted sub-call, got id %q name %q", pending.Action.ID, pending.Action.Name)
	}
	assertPendingStep(t, pending, "block_tool", `{"n":2}`)
	if pending.Thought != "" {
		t.Fatalf("a later sibling's pending step must not duplicate the thought, got %q", pending.Thought)
	}
	if pending.ResponseGroup != done.ResponseGroup {
		t.Fatalf("the pending tail must keep the group id: pending %d, sibling %d", pending.ResponseGroup, done.ResponseGroup)
	}
}

// TestExecutor_Run_PauseMidBatch_FirstSubCallPendingCarriesThought: when the
// interrupted sub-call IS the group's first materialized step, nothing else
// carries the response's thought — so the pending step must.
func TestExecutor_Run_PauseMidBatch_FirstSubCallPendingCarriesThought(t *testing.T) {
	routing := newRoutingBlockingToolExecutor()
	t.Cleanup(func() { close(routing.release) })

	batchInput, err := json.Marshal(map[string]any{
		"calls": []map[string]any{
			{"tool": "block_tool", "input": json.RawMessage(`{"n":1}`)},
			{"tool": "fast_tool", "input": json.RawMessage(`{"n":2}`)},
		},
	})
	if err != nil {
		t.Fatalf("marshal batch input: %v", err)
	}

	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("batch the reads", tools.ToolBatch, batchInput),
	}}
	exec := newExecutorDefaultHITL(mockLLM, routing, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig, withToolWatchdogInterval(5*time.Millisecond))
	exec.SetPauseChecker(tripOnceStarted(routing.started))

	result, err := runExecutorBounded(context.Background(), t, exec, []tools.ToolDescriptor{
		{Name: "fast_tool", Description: "fast", Source: "core"},
		{Name: "block_tool", Description: "blocks", Source: "core"},
	})
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if len(result.Steps) != 1 {
		t.Fatalf("len(Steps) = %d, want 1 (the interrupted first sub-call)", len(result.Steps))
	}
	pending := result.Steps[0]
	if !strings.HasSuffix(pending.Action.ID, "_sub_0") || pending.Action.Name != "block_tool" {
		t.Fatalf("the pending tail must be the first sub-call, got id %q name %q", pending.Action.ID, pending.Action.Name)
	}
	assertPendingStep(t, pending, "block_tool", `{"n":1}`)
	if pending.Thought != "batch the reads" {
		t.Fatalf("the response's thought must ride the group's first materialized step — the pending one here — got %q", pending.Thought)
	}
}

// TestExecutor_Run_StepBoundaryPause_RecordsNoPendingStep: the boundary pause
// (checked before the next LLM call, with no response in flight) keeps its
// shape — the checkpoint holds the completed steps only, none marked Pending.
func TestExecutor_Run_StepBoundaryPause_RecordsNoPendingStep(t *testing.T) {
	toolInput := json.RawMessage(`{"path": "/tmp/test"}`)
	mockLLM := &mockLLMCaller{responses: []*llm.ChatResponse{
		llmResponseWithToolCall("step 1", "read_file", toolInput),
		llmResponseWithToolCall("step 2", "read_file", toolInput),
	}}
	mockTools := newMockToolExecutor()
	mockTools.results["read_file"] = tools.ToolResult{Content: "hello world"}
	exec := newExecutorDefaultHITL(mockLLM, mockTools, &mockTokenCounter{}, 10, nil, false, ToolResultBudget{}, defaultCircuitBreakerConfig)
	checks := 0
	exec.SetPauseChecker(func(context.Context) bool {
		checks++
		return checks > 2
	})

	result, err := exec.Run(context.Background(), []tools.ToolDescriptor{
		{Name: "read_file", Description: "read a file", Source: "core"},
	}, newMockContextManager())
	if !errors.Is(err, ErrPaused) {
		t.Fatalf("expected ErrPaused, got %v", err)
	}
	if len(result.Steps) != 2 {
		t.Fatalf("len(Steps) = %d, want 2 (two completed calls, no pending tail)", len(result.Steps))
	}
	for i, s := range result.Steps {
		if s.Pending {
			t.Fatalf("step %d must not be pending — no response was in flight at a boundary pause: %+v", i, s)
		}
	}
}
