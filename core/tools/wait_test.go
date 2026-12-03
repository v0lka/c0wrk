package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// waitJSON builds the wait tool's input from a raw seconds literal so the
// tests exercise exactly what the model sends (ints, fractions, strings).
func waitJSON(t *testing.T, seconds string) json.RawMessage {
	t.Helper()
	return json.RawMessage(`{"seconds":` + seconds + `}`)
}

func executeWait(ctx context.Context, t *testing.T, input json.RawMessage) (sdktools.ToolResult, error) {
	t.Helper()
	return NewWaitTool().Execute(ctx, input)
}

// TestWait_NonPositiveSecondsAreInvalidCall: zero, negative and missing
// seconds are rejected before any blocking, classified invalid_call so the
// executor's breakers treat it as the model's own malformed request.
func TestWait_NonPositiveSecondsAreInvalidCall(t *testing.T) {
	for name, input := range map[string]json.RawMessage{
		"zero":     waitJSON(t, "0"),
		"negative": waitJSON(t, "-3"),
		"missing":  json.RawMessage(`{}`),
	} {
		t.Run(name, func(t *testing.T) {
			res, err := executeWait(context.Background(), t, input)
			if err != nil {
				t.Fatalf("Execute returned err=%v, want a tool result", err)
			}
			if !res.IsError {
				t.Fatalf("non-positive seconds must be an error result, got %q", res.Content)
			}
			if res.ErrorKind != sdktools.ToolErrorInvalidCall {
				t.Errorf("ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
			}
			if !strings.Contains(res.Content, "seconds must be a positive number") {
				t.Errorf("content = %q, want the positive-number message", res.Content)
			}
		})
	}
}

// TestWait_MalformedInputIsInvalidCall: a non-numeric seconds value fails
// input parsing and is classified invalid_call.
func TestWait_MalformedInputIsInvalidCall(t *testing.T) {
	res, err := executeWait(context.Background(), t, json.RawMessage(`{"seconds":"five"}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v, want a tool result", err)
	}
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("malformed input: IsError=%v ErrorKind=%q, want invalid_call", res.IsError, res.ErrorKind)
	}
}

// TestWait_BlocksForRequestedDuration pins the core contract under a virtual
// clock: wait(5) returns no earlier than 5s with "Waited 5s." — and the fake
// clock proves the blocking happened without a real 5s cost.
func TestWait_BlocksForRequestedDuration(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		res, err := executeWait(t.Context(), t, waitJSON(t, "5"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed < 5*time.Second {
			t.Errorf("wait(5) returned after %v, want no earlier than 5s", elapsed)
		}
		if res.IsError {
			t.Fatalf("wait(5) must succeed, got error %q", res.Content)
		}
		if res.Content != "Waited 5s." {
			t.Errorf("content = %q, want %q", res.Content, "Waited 5s.")
		}
	})
}

// TestWait_FractionalSeconds: a fractional request waits the fraction and
// reports it without noise ("2.5", not "2.50").
func TestWait_FractionalSeconds(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		res, err := executeWait(t.Context(), t, waitJSON(t, "2.5"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != 2500*time.Millisecond {
			t.Errorf("wait(2.5) returned after %v, want 2.5s", elapsed)
		}
		if res.Content != "Waited 2.5s." {
			t.Errorf("content = %q, want %q", res.Content, "Waited 2.5s.")
		}
	})
}

// TestWait_ClampsAboveCap: an over-cap request blocks exactly the cap and
// the result names both the requested and the applied duration, so the model
// knows it did not get the full wait.
func TestWait_ClampsAboveCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		res, err := executeWait(t.Context(), t, waitJSON(t, "1000"))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != time.Duration(maxWaitSeconds)*time.Second {
			t.Errorf("wait(1000) returned after %v, want the %ds cap", elapsed, maxWaitSeconds)
		}
		want := "Waited 600s. (clamped from 1000s to the 600s maximum)"
		if res.Content != want {
			t.Errorf("content = %q, want %q", res.Content, want)
		}
		if res.IsError {
			t.Error("a clamped wait is a successful wait, not an error")
		}
	})
}

// TestWait_CancelledContextReturnsCtxErr: cancelling the run's context
// interrupts the timer wait and surfaces ctx.Err() — never a "Waited" result
// that would claim the full duration elapsed.
func TestWait_CancelledContextReturnsCtxErr(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			// Virtual timer: the cancellation lands 2s into a 5s wait.
			time.Sleep(2 * time.Second)
			cancel()
		}()
		start := time.Now()
		res, err := executeWait(ctx, t, waitJSON(t, "5"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Content != "" || res.IsError {
			t.Errorf("a cancelled wait must return an empty result, got %+v", res)
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("cancelled wait returned after %v, want 2s (the cancellation point)", elapsed)
		}
	})
}

// TestWait_DeclaresSystemGroupAndAlwaysAllow pins the registration contract
// the strip/allow wiring relies on: system group, always-allowed, and the
// schema's required seconds property.
func TestWait_DeclaresSystemGroupAndAlwaysAllow(t *testing.T) {
	tool := NewWaitTool()
	if tool.Group() != sdktools.GroupSystem {
		t.Errorf("group = %q, want system", tool.Group())
	}
	if tool.DefaultPolicy() != sdktools.PolicyAlwaysAllow {
		t.Errorf("policy = %v, want always-allow", tool.DefaultPolicy())
	}
	if tool.Name() != "wait" {
		t.Errorf("name = %q, want wait", tool.Name())
	}
	var schema struct {
		Required []string `json:"required"`
	}
	if err := json.Unmarshal(tool.InputSchema(), &schema); err != nil {
		t.Fatalf("schema is not valid JSON: %v", err)
	}
	if len(schema.Required) != 1 || schema.Required[0] != "seconds" {
		t.Errorf("schema required = %v, want [seconds]", schema.Required)
	}
}
