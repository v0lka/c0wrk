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

// newWaitRegistry builds a registry with the given ids registered as async
// delegations and started with a cancel func (the real launcher's shape).
func newWaitRegistry(t *testing.T, ids ...string) *DelegationRegistry {
	t.Helper()
	r := NewDelegationRegistry()
	for _, id := range ids {
		if err := r.Register(id, "summary", nil, "async"); err != nil {
			t.Fatalf("Register(%q): %v", id, err)
		}
		_, cancel := context.WithCancel(context.Background())
		t.Cleanup(cancel)
		r.Start(id, cancel)
	}
	return r
}

func waitContext(r *DelegationRegistry) context.Context {
	return WithDelegationRegistry(context.Background(), r)
}

// TestWaitTools_RegistrationContract pins the registration contract all three
// wait tools share — the strip/allow wiring, the catalog gate's coverage of
// system tools and the verifier sets all key on it — and the ASI07 marking
// that differs: system group, always-allowed, the schema's one required
// property, and, for the two delegation waits only, Untrusted, because their
// settled result embeds a subagent's output verbatim exactly like the
// blocking delegate result (specs/domains/orchestration/delegation.md).
func TestWaitTools_RegistrationContract(t *testing.T) {
	type contractTool interface {
		sdktools.Tool
		Group() sdktools.ToolGroup
	}
	cases := []struct {
		name          string
		tool          contractTool
		wantName      string
		wantRequired  string
		wantUntrusted bool
	}{
		{"wait", NewWaitTool(), "wait", "seconds", false},
		{"wait_for_one", NewWaitForOneTool(), "wait_for_one", "delegate_id", true},
		{"wait_for_all", NewWaitForAllTool(), "wait_for_all", "delegates", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tool.Name() != tc.wantName {
				t.Errorf("name = %q, want %q", tc.tool.Name(), tc.wantName)
			}
			if tc.tool.Group() != sdktools.GroupSystem {
				t.Errorf("group = %q, want system", tc.tool.Group())
			}
			if tc.tool.DefaultPolicy() != sdktools.PolicyAlwaysAllow {
				t.Errorf("policy = %v, want always-allow", tc.tool.DefaultPolicy())
			}
			if tc.tool.IsUntrusted() != tc.wantUntrusted {
				t.Errorf("IsUntrusted = %v, want %v", tc.tool.IsUntrusted(), tc.wantUntrusted)
			}
			var schema struct {
				Required []string `json:"required"`
			}
			if err := json.Unmarshal(tc.tool.InputSchema(), &schema); err != nil {
				t.Fatalf("schema is not valid JSON: %v", err)
			}
			if len(schema.Required) != 1 || schema.Required[0] != tc.wantRequired {
				t.Errorf("schema required = %v, want [%s]", schema.Required, tc.wantRequired)
			}
		})
	}
}

// TestStillRunningResult_AllSettledDegradesToSettledListing pins the empty-
// listing guard: when every id turned terminal between the caller's check
// and the render, the result is the settled listing — never "Still running
// after Ns: ." naming nothing.
func TestStillRunningResult_AllSettledDegradesToSettledListing(t *testing.T) {
	r := newWaitRegistry(t, "del_1", "del_2")
	r.Complete("del_1", "first", nil, nil)
	r.Complete("del_2", "second", nil, nil)

	res := stillRunningResult("wait_for_all", r, []string{"del_1", "del_2"}, 120*time.Second)
	if res.IsError {
		t.Fatalf("a fully settled list must not be an error result, got %q", res.Content)
	}
	for _, want := range []string{"### del_1", "Status: completed", "first", "### del_2", "second"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content %q lacks %q", res.Content, want)
		}
	}
	if strings.Contains(res.Content, "Still running") {
		t.Errorf("content %q must not report still-running for a settled list", res.Content)
	}
}

// TestWaitForOne_SettleAtTimeoutNeverYieldsEmptyListing pins the timer/settle
// race: when the delegation completes in the same instant the timeout fires,
// select may pick the timer branch. Both outcomes are valid — the settled
// listing once the completion is observable, otherwise a still-running
// listing that NAMES the delegation — but never the empty "Still running
// after Ns: ." line the pre-fix code produced when the completion landed
// between the state read and the render.
func TestWaitForOne_SettleAtTimeoutNeverYieldsEmptyListing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		for range 20 {
			r := newWaitRegistry(t, "del_1")
			go func() {
				time.Sleep(2 * time.Second)
				r.Complete("del_1", "done work", nil, nil)
			}()
			res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"del_1","timeout":2}`))
			if err != nil {
				t.Fatalf("Execute returned err=%v", err)
			}
			if res.IsError {
				t.Fatalf("a settled or still-running delegation must not be an error result, got %q", res.Content)
			}
			settled := strings.Contains(res.Content, "Status: completed") && strings.Contains(res.Content, "done work")
			running := strings.Contains(res.Content, "del_1 (running)")
			if !settled && !running {
				t.Fatalf("settle-at-timeout must report the settled listing or a listing naming del_1, got %q", res.Content)
			}
			if strings.Contains(res.Content, ": .") {
				t.Fatalf("settle-at-timeout must never print an empty still-running listing, got %q", res.Content)
			}
		}
	})
}

func TestWaitForOne_UnknownIdIsExecutionError(t *testing.T) {
	r := newWaitRegistry(t, "del_1")
	res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"nope"}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v, want a tool result", err)
	}
	if !res.IsError {
		t.Fatalf("unknown id must be an error result, got %q", res.Content)
	}
	if res.ErrorKind != "" {
		t.Errorf("ErrorKind = %q, want the zero kind (execution class), not an invalid_call", res.ErrorKind)
	}
	if !strings.Contains(res.Content, "nope") {
		t.Errorf("content = %q, want it to name the unknown id", res.Content)
	}
}

func TestWaitForOne_NoRegistryInContext(t *testing.T) {
	res, err := NewWaitForOneTool().Execute(context.Background(), json.RawMessage(`{"delegate_id":"del_1"}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v, want a tool result", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "no delegation registry in context") {
		t.Errorf("content = %q, want the no-registry error", res.Content)
	}
}

func TestWaitForOne_InvalidCalls(t *testing.T) {
	r := newWaitRegistry(t, "del_1")
	cases := map[string]struct {
		input json.RawMessage
		want  string
	}{
		"empty id":     {json.RawMessage(`{"delegate_id":""}`), "delegate_id is required"},
		"zero timeout": {json.RawMessage(`{"delegate_id":"del_1","timeout":0}`), "timeout must be a positive number"},
		"neg timeout":  {json.RawMessage(`{"delegate_id":"del_1","timeout":-5}`), "timeout must be a positive number"},
		"string id":    {json.RawMessage(`{"delegate_id":5}`), ""},
		"missing id":   {json.RawMessage(`{}`), "delegate_id is required"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			res, err := NewWaitForOneTool().Execute(waitContext(r), tc.input)
			if err != nil {
				t.Fatalf("Execute returned err=%v, want a tool result", err)
			}
			if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
				t.Fatalf("IsError=%v ErrorKind=%q, want invalid_call (content %q)", res.IsError, res.ErrorKind, res.Content)
			}
			if tc.want != "" && !strings.Contains(res.Content, tc.want) {
				t.Errorf("content = %q, want it to contain %q", res.Content, tc.want)
			}
		})
	}
}

func TestWaitForAll_InvalidCalls(t *testing.T) {
	r := newWaitRegistry(t, "del_1")
	res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":[]}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v, want a tool result", err)
	}
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("empty delegates: IsError=%v ErrorKind=%q, want invalid_call", res.IsError, res.ErrorKind)
	}
	res, _ = NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_1"],"timeout":0}`))
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("zero timeout: IsError=%v ErrorKind=%q, want invalid_call", res.IsError, res.ErrorKind)
	}
}

// settledResult runs wait_for_one on a registry where settle(id) has already
// been applied, and returns the tool result.
func settledResult(t *testing.T, id string, settle func(r *DelegationRegistry)) string {
	t.Helper()
	r := newWaitRegistry(t, id)
	settle(r)
	res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"`+id+`"}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v", err)
	}
	if res.IsError {
		t.Fatalf("a settled delegation must not be an error result, got %q", res.Content)
	}
	return res.Content
}

func TestWaitForOne_CompletedInlinesStatusAndOutput(t *testing.T) {
	content := settledResult(t, "del_1", func(r *DelegationRegistry) {
		r.Complete("del_1", "the answer", nil, nil)
	})
	for _, want := range []string{"### del_1", "Status: completed", "Output:", "the answer"} {
		if !strings.Contains(content, want) {
			t.Errorf("content %q lacks %q", content, want)
		}
	}
	if strings.Contains(content, "Error:") {
		t.Errorf("a completed delegation must not carry an Error line: %q", content)
	}
}

func TestWaitForOne_FailedInlinesError(t *testing.T) {
	content := settledResult(t, "del_1", func(r *DelegationRegistry) {
		r.Complete("del_1", "", errors.New("boom"), nil)
	})
	for _, want := range []string{"### del_1", "Status: failed", "Error: boom"} {
		if !strings.Contains(content, want) {
			t.Errorf("content %q lacks %q", content, want)
		}
	}
}

// TestWaitForOne_CancelledViaRegistryCancel pins that the broadcast covers
// Cancel: the status is observed as cancelled (not hung, not failed).
func TestWaitForOne_CancelledViaRegistryCancel(t *testing.T) {
	content := settledResult(t, "del_1", func(r *DelegationRegistry) {
		r.Cancel("del_1")
	})
	if !strings.Contains(content, "Status: cancelled") {
		t.Errorf("content = %q, want Status: cancelled", content)
	}
}

func TestWaitForOne_Paused(t *testing.T) {
	content := settledResult(t, "del_1", func(r *DelegationRegistry) {
		r.CompletePaused("del_1", "partial trajectory", nil)
	})
	for _, want := range []string{"Status: paused", "Output:", "partial trajectory"} {
		if !strings.Contains(content, want) {
			t.Errorf("content %q lacks %q", content, want)
		}
	}
}

// TestWaitForOne_TimeoutListsStillRunning: expiry is NOT an error — the
// result names each id with its live status and points at the two ways out.
func TestWaitForOne_TimeoutListsStillRunning(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		start := time.Now()
		res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"del_1","timeout":3}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Errorf("returned after %v, want the 3s timeout", elapsed)
		}
		if res.IsError {
			t.Errorf("timeout must be a non-error result, got %q", res.Content)
		}
		for _, want := range []string{"Still running after 3s", "del_1 (running)", "wait_for_one", "cancel_delegation"} {
			if !strings.Contains(res.Content, want) {
				t.Errorf("content %q lacks %q", res.Content, want)
			}
		}
	})
}

// TestWaitForOne_WakesOnComplete: the call parks on StateChanged and returns
// as soon as the delegation settles — 2s into a 60s budget, not at the end.
func TestWaitForOne_WakesOnComplete(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		go func() {
			time.Sleep(2 * time.Second)
			r.Complete("del_1", "done work", nil, nil)
		}()
		start := time.Now()
		res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"del_1","timeout":60}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != 2*time.Second {
			t.Errorf("returned after %v, want 2s (the settle time)", elapsed)
		}
		if res.IsError || !strings.Contains(res.Content, "Status: completed") || !strings.Contains(res.Content, "done work") {
			t.Errorf("content = %q, want the completed block with the output", res.Content)
		}
	})
}

// TestWaitForOne_CancelledContextReturnsCtxErr: a run cancelled mid-wait
// surfaces ctx.Err() instead of a result.
func TestWaitForOne_CancelledContextReturnsCtxErr(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		ctx, cancel := context.WithCancel(waitContext(r))
		defer cancel()
		go func() {
			time.Sleep(time.Second)
			cancel()
		}()
		res, err := NewWaitForOneTool().Execute(ctx, json.RawMessage(`{"delegate_id":"del_1","timeout":60}`))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		if res.Content != "" {
			t.Errorf("a cancelled wait must return an empty result, got %q", res.Content)
		}
	})
}

// TestWaitForAll_WaitsForAllDedupesAndOrders: returns only after BOTH
// delegations are terminal (at the later settle time), collapses the
// duplicated id, and renders one block per delegation in request order.
func TestWaitForAll_WaitsForAllDedupesAndOrders(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_a", "del_b")
		go func() {
			time.Sleep(time.Second)
			r.Complete("del_a", "a output", nil, nil)
		}()
		go func() {
			time.Sleep(3 * time.Second)
			r.Complete("del_b", "b output", nil, nil)
		}()
		start := time.Now()
		res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_a","del_a","del_b"],"timeout":60}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != 3*time.Second {
			t.Errorf("returned after %v, want 3s (the LAST settle)", elapsed)
		}
		if res.IsError {
			t.Fatalf("content = %q, want a settled report", res.Content)
		}
		if strings.Count(res.Content, "### del_a") != 1 {
			t.Errorf("duplicate id must collapse to one block: %q", res.Content)
		}
		if strings.Count(res.Content, "### ") != 2 {
			t.Errorf("want exactly two blocks, got %q", res.Content)
		}
		if strings.Index(res.Content, "### del_a") > strings.Index(res.Content, "### del_b") {
			t.Errorf("blocks must keep request order: %q", res.Content)
		}
		for _, want := range []string{"a output", "b output", "Status: completed"} {
			if !strings.Contains(res.Content, want) {
				t.Errorf("content %q lacks %q", res.Content, want)
			}
		}
	})
}

// TestWaitForAll_MixedOutcomes: one failed and one cancelled delegation both
// report their own terminal status in the same result, no error flag.
func TestWaitForAll_MixedOutcomes(t *testing.T) {
	r := newWaitRegistry(t, "del_a", "del_b")
	r.Complete("del_a", "", errors.New("bad"), nil)
	r.Cancel("del_b")
	res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_a","del_b"]}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v", err)
	}
	if res.IsError {
		t.Fatalf("terminal outcomes are not an error: %q", res.Content)
	}
	for _, want := range []string{"Status: failed", "Error: bad", "Status: cancelled"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content %q lacks %q", res.Content, want)
		}
	}
}

// TestWaitForAll_UnknownIdsAllNamedInOneError: every unknown id appears in
// ONE error, so the model fixes the whole list in one retry.
func TestWaitForAll_UnknownIdsAllNamedInOneError(t *testing.T) {
	r := newWaitRegistry(t, "del_ok")
	res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_ok","nope1","nope2"]}`))
	if err != nil {
		t.Fatalf("Execute returned err=%v, want a tool result", err)
	}
	if !res.IsError || res.ErrorKind != "" {
		t.Fatalf("IsError=%v ErrorKind=%q, want an execution-class error", res.IsError, res.ErrorKind)
	}
	for _, want := range []string{"nope1", "nope2"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content %q must name unknown id %q", res.Content, want)
		}
	}
	if strings.Contains(res.Content, "del_ok") && !strings.Contains(res.Content, "unknown delegation id") {
		t.Errorf("content %q should be a single unknown-ids error", res.Content)
	}
}

// TestWaitForAll_TimeoutListsEveryPendingStatus: on expiry every
// not-yet-terminal id is listed with its live status; a settled one is not.
func TestWaitForAll_TimeoutListsEveryPendingStatus(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_a", "del_b", "del_c")
		_ = r.Register("del_d", "summary", nil, "async") // pending, never started
		r.Complete("del_c", "c done", nil, nil)
		res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_a","del_b","del_c","del_d"],"timeout":4}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if res.IsError {
			t.Errorf("timeout must be a non-error result, got %q", res.Content)
		}
		for _, want := range []string{"Still running after 4s", "del_a (running)", "del_b (running)", "del_d (pending)", "wait_for_all"} {
			if !strings.Contains(res.Content, want) {
				t.Errorf("content %q lacks %q", res.Content, want)
			}
		}
		if strings.Contains(res.Content, "del_c") {
			t.Errorf("a settled delegation must not be listed as still running: %q", res.Content)
		}
	})
}

// TestWaitForOne_DefaultTimeoutIs120s: with no timeout argument the call
// parks for the documented default before reporting still-running.
func TestWaitForOne_DefaultTimeoutIs120s(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		start := time.Now()
		res, err := NewWaitForOneTool().Execute(waitContext(r), json.RawMessage(`{"delegate_id":"del_1"}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != defaultDelegationWaitSeconds*time.Second {
			t.Errorf("returned after %v, want the %ds default", elapsed, defaultDelegationWaitSeconds)
		}
		if !strings.Contains(res.Content, "Still running after 120s") {
			t.Errorf("content = %q, want the default-timeout still-running line", res.Content)
		}
	})
}

// TestWaitForAll_TimeoutClampedToCap: an over-cap timeout waits exactly the
// cap, never longer.
func TestWaitForAll_TimeoutClampedToCap(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newWaitRegistry(t, "del_1")
		start := time.Now()
		res, err := NewWaitForAllTool().Execute(waitContext(r), json.RawMessage(`{"delegates":["del_1"],"timeout":5000}`))
		if err != nil {
			t.Fatalf("Execute returned err=%v", err)
		}
		if elapsed := time.Since(start); elapsed != maxDelegationWaitSeconds*time.Second {
			t.Errorf("returned after %v, want the %ds cap", elapsed, maxDelegationWaitSeconds)
		}
		if !strings.Contains(res.Content, "Still running after 600s") {
			t.Errorf("content = %q, want the capped still-running line", res.Content)
		}
	})
}
