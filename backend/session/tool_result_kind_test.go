package session

import (
	"testing"

	sdktools "github.com/v0lka/sp4rk/tools"
)

// This file pins ADR-137's host half (specs/contracts/event-catalog.md,
// tool_result / agent_metrics.invalid_tool_calls): the tool_result event
// carries the engine's typed error class on every error result and never on
// success, and the quality counters classify typed-first.

func TestEventEmitterToolResultWithKind_WireShape(t *testing.T) {
	cases := []struct {
		name    string
		isError bool
		kind    sdktools.ToolErrorKind
		wantKey bool
		want    string
	}{
		{"typed invalid_call", true, sdktools.ToolErrorInvalidCall, true, "invalid_call"},
		{"typed execution", true, sdktools.ToolErrorExecution, true, "execution"},
		{"zero kind on an error defaults to execution", true, "", true, "execution"},
		{"success carries no class even when a kind is passed", false, sdktools.ToolErrorInvalidCall, false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var received Event
			emitter := NewEventEmitter("sess-kind", func(e Event) { received = e })
			emitter.ToolResultWithKind(1, 0, 10, "preview", tc.isError, tc.kind)

			if received.Type != "tool_result" {
				t.Fatalf("event type = %q, want tool_result", received.Type)
			}
			data, ok := received.Data.(map[string]any)
			if !ok {
				t.Fatalf("data type = %T, want map[string]any", received.Data)
			}
			got, present := data["error_kind"]
			if present != tc.wantKey {
				t.Fatalf("error_kind present = %v (value %v), want %v", present, got, tc.wantKey)
			}
			if tc.wantKey {
				if got != tc.want {
					t.Errorf("error_kind = %v, want %q", got, tc.want)
				}
			}
			if data["error"] != tc.isError {
				t.Errorf("error flag = %v, want %v", data["error"], tc.isError)
			}
		})
	}
}

// TestEventEmitterToolResult_BaseCallDefaultsToExecution pins the legacy
// entry point: a base ToolResult call on an error result still carries a
// class on the wire (execution — the unspecified class's rendering), so the
// frontend guard never sees an error result without one.
func TestEventEmitterToolResult_BaseCallDefaultsToExecution(t *testing.T) {
	var received Event
	emitter := NewEventEmitter("sess-base", func(e Event) { received = e })
	emitter.ToolResult(1, 0, 10, "boom", true)
	data, ok := received.Data.(map[string]any)
	if !ok {
		t.Fatalf("data type = %T, want map[string]any", received.Data)
	}
	if data["error_kind"] != "execution" {
		t.Errorf("base-call error_kind = %v, want execution", data["error_kind"])
	}

	emitter.ToolResult(1, 1, 10, "fine", false)
	data, ok = received.Data.(map[string]any)
	if !ok {
		t.Fatalf("data type = %T, want map[string]any", received.Data)
	}
	if _, present := data["error_kind"]; present {
		t.Errorf("success result must omit error_kind, got %v", data["error_kind"])
	}
}

// TestMetricsState_ObserveToolResult_TypedFirst pins the three acceptance
// scenarios of the typed-first classification: a typed invalid_call counts
// even when its text matches no heuristic, a typed execution does NOT count
// even when its text does, and an untyped result still falls back to the
// string heuristic.
func TestMetricsState_ObserveToolResult_TypedFirst(t *testing.T) {
	t.Run("typed invalid_call with non-heuristic text counts", func(t *testing.T) {
		emitter := NewEventEmitter("sess-a", func(Event) {})
		emitter.ToolResultWithKind(1, 0, 0, `tool "semantic_search" is not available in No Project mode`, true, sdktools.ToolErrorInvalidCall)
		if got := emitter.EmitAgentMetrics("full").InvalidToolCalls; got != 1 {
			t.Errorf("InvalidToolCalls = %d, want 1", got)
		}
	})
	t.Run("typed execution with heuristic text does not count", func(t *testing.T) {
		emitter := NewEventEmitter("sess-b", func(Event) {})
		emitter.ToolResultWithKind(1, 0, 0, "validation error: bad arg", true, sdktools.ToolErrorExecution)
		if got := emitter.EmitAgentMetrics("full").InvalidToolCalls; got != 0 {
			t.Errorf("InvalidToolCalls = %d, want 0", got)
		}
	})
	t.Run("untyped result falls back to the heuristic", func(t *testing.T) {
		emitter := NewEventEmitter("sess-c", func(Event) {})
		emitter.ToolResult(1, 0, 0, "validation error: bad arg", true)
		if got := emitter.EmitAgentMetrics("full").InvalidToolCalls; got != 1 {
			t.Errorf("InvalidToolCalls = %d, want 1", got)
		}
		emitter.ToolResult(1, 1, 0, "open /missing: no such file", true)
		if got := emitter.EmitAgentMetrics("full").InvalidToolCalls; got != 0 {
			t.Errorf("untyped non-heuristic error InvalidToolCalls = %d, want 0", got)
		}
	})
	t.Run("a typed invalid_call on a non-error result does not count", func(t *testing.T) {
		emitter := NewEventEmitter("sess-d", func(Event) {})
		emitter.ToolResultWithKind(1, 0, 0, "odd", false, sdktools.ToolErrorInvalidCall)
		if got := emitter.EmitAgentMetrics("full").InvalidToolCalls; got != 0 {
			t.Errorf("InvalidToolCalls = %d, want 0 (metrics only count error results)", got)
		}
	})
}

// TestExecutionWindow_RecordToolResult_TypedFirst mirrors the metrics
// contract on the execution window's counters.
func TestExecutionWindow_RecordToolResult_TypedFirst(t *testing.T) {
	emitter := NewEventEmitter("sess-w", func(Event) {})
	emitter.ToolResultWithKind(1, 0, 0, `tool "x" is not part of this delegated subagent's tool catalog`, true, sdktools.ToolErrorInvalidCall)
	emitter.ToolResultWithKind(1, 1, 0, "validation error: bad arg", true, sdktools.ToolErrorExecution)
	emitter.ToolResult(1, 2, 0, "failed to parse input: bad json", true)
	c := emitter.ExecutionWindowSnapshot().Counters
	if c.ToolErrors != 3 {
		t.Errorf("ToolErrors = %d, want 3", c.ToolErrors)
	}
	if c.InvalidToolCalls != 2 {
		t.Errorf("InvalidToolCalls = %d, want 2 (typed invalid_call + untyped heuristic; typed execution skipped)", c.InvalidToolCalls)
	}
}

func TestClassifyInvalidToolCall(t *testing.T) {
	cases := []struct {
		name    string
		kind    sdktools.ToolErrorKind
		content string
		want    bool
	}{
		{"invalid_call beats non-matching text", sdktools.ToolErrorInvalidCall, "open /missing: no such file", true},
		{"execution beats matching text", sdktools.ToolErrorExecution, "validation error: bad arg", false},
		{"zero kind falls back to the heuristic (match)", "", "validation error: bad arg", true},
		{"zero kind falls back to the heuristic (miss)", "", "open /missing: no such file", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyInvalidToolCall(tc.kind, tc.content); got != tc.want {
				t.Errorf("classifyInvalidToolCall(%q, %q) = %v, want %v", tc.kind, tc.content, got, tc.want)
			}
		})
	}
}
