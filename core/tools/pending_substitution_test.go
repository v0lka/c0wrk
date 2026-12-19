package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

// This file pins the substitution seams (ADR-158 §2): the per-tool rendering
// of a pending call's observation from the resume wave's settled outcomes —
// the live builders' shape, the explicit reconstruction failure, the
// re-executed wait over a seeded registry and the neutral interrupted result.

func TestPendingSeams_Classification(t *testing.T) {
	for _, name := range []string{"delegate", "execute_plan"} {
		if !IsSubstitutedCall(name) || IsWaitCall(name) {
			t.Errorf("%s: substituted=%v wait=%v, want true/false", name, IsSubstitutedCall(name), IsWaitCall(name))
		}
	}
	for _, name := range []string{"wait_for_one", "wait_for_all"} {
		if IsSubstitutedCall(name) || !IsWaitCall(name) {
			t.Errorf("%s: substituted=%v wait=%v, want false/true", name, IsSubstitutedCall(name), IsWaitCall(name))
		}
	}
	// The plain wall-clock wait is NOT a registry wait: its timer must never
	// be re-run inside Resume, so it resolves to the neutral result like any
	// other tool (ADR-158 §2).
	for _, name := range []string{"wait", "bash_exec"} {
		if IsSubstitutedCall(name) || IsWaitCall(name) {
			t.Errorf("%s: substituted=%v wait=%v, want false/false (it gets the neutral result)", name, IsSubstitutedCall(name), IsWaitCall(name))
		}
	}
	if InterruptedCallObservation == "" || strings.Contains(InterruptedCallObservation, "paus") {
		t.Errorf("InterruptedCallObservation must be a non-empty fact about the tool, never about the pause: %q", InterruptedCallObservation)
	}
}

func TestSubstituteDelegateCall_LiveShapeInCallOrder(t *testing.T) {
	call := llm.ToolCall{ID: "c1", Name: "delegate", Input: json.RawMessage(
		`{"tasks":[{"id":"del_b","summary":"b","task":"do b"},{"id":"del_a","summary":"a","task":"do a"}]}`)}
	settled := SettledByID{
		"del_a": {ID: "del_a", Summary: "a", Status: DelegationStatusCompleted, Output: "a out"},
		"del_b": {ID: "del_b", Summary: "b", Status: DelegationStatusFailed, Error: errors.New("boom")},
	}
	res, err := SubstituteDelegateCall(call, settled)
	if err != nil {
		t.Fatalf("SubstituteDelegateCall: %v", err)
	}
	if res.IsError {
		t.Errorf("a settled call is not an error result: %+v", res)
	}
	for _, want := range []string{"## Delegation results", "### del_b", "Status: failed", "Error: boom", "### del_a", "Status: completed", "a out"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, res.Content)
		}
	}
	if strings.Index(res.Content, "### del_b") > strings.Index(res.Content, "### del_a") {
		t.Errorf("results are not in call order:\n%s", res.Content)
	}
	if strings.Contains(res.Content, "Delegations paused") || strings.Contains(res.Content, "paused by the user") {
		t.Errorf("substituted result carries pause prose:\n%s", res.Content)
	}
}

func TestSubstituteDelegateCall_ReconstructionFailures(t *testing.T) {
	settled := SettledByID{
		"del_a":   {ID: "del_a", Status: DelegationStatusCompleted, Output: "a"},
		"del_run": {ID: "del_run", Status: DelegationStatusRunning},
		"del_pa":  {ID: "del_pa", Status: DelegationStatusPaused},
	}
	cases := map[string]llm.ToolCall{
		"unknown id":    {ID: "c", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_x","summary":"s","task":"t"}]}`)},
		"still running": {ID: "c", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_run","summary":"s","task":"t"}]}`)},
		"paused again":  {ID: "c", Name: "delegate", Input: json.RawMessage(`{"tasks":[{"id":"del_pa","summary":"s","task":"t"}]}`)},
		"unparseable":   {ID: "c", Name: "delegate", Input: json.RawMessage(`{not json`)},
		"no tasks":      {ID: "c", Name: "delegate", Input: json.RawMessage(`{"tasks":[]}`)},
	}
	for name, call := range cases {
		res, err := SubstituteDelegateCall(call, settled)
		if !errors.Is(err, ErrPendingReconstruction) {
			t.Errorf("%s: err = %v, want ErrPendingReconstruction", name, err)
		}
		if res.Content != "" {
			t.Errorf("%s: a failed reconstruction must produce no placeholder content, got %q", name, res.Content)
		}
	}
}

func TestSubstituteExecutePlanCall(t *testing.T) {
	if _, err := SubstituteExecutePlanCall(nil); !errors.Is(err, ErrPendingReconstruction) {
		t.Errorf("empty plan-arm results: err = %v, want ErrPendingReconstruction", err)
	}
	if _, err := SubstituteExecutePlanCall([]PlanStepResult{{StepID: "s1", Status: "paused"}}); !errors.Is(err, ErrPendingReconstruction) {
		t.Errorf("a still-paused step: err = %v, want ErrPendingReconstruction (the sentinel never becomes an observation)", err)
	}
	res, err := SubstituteExecutePlanCall([]PlanStepResult{
		{StepID: "s1", Summary: "do a", Status: "completed", Output: "a"},
		{StepID: "s2", Summary: "do b", Status: "failed", Error: errors.New("boom")},
	})
	if err != nil {
		t.Fatalf("SubstituteExecutePlanCall: %v", err)
	}
	for _, want := range []string{"Plan execution completed with 1 succeeded, 1 failed.", "[s1] do a — completed", "a", "[s2] do b — failed: boom"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, "Plan execution paused") {
		t.Errorf("substituted report carries pause prose:\n%s", res.Content)
	}
}

func TestSubstituteWaitCall_SeededRegistry(t *testing.T) {
	settled := SettledByID{
		"del_a": {ID: "del_a", Summary: "a", Mode: "async", Status: DelegationStatusCompleted, Output: "a out"},
		"del_b": {ID: "del_b", Summary: "b", Status: DelegationStatusFailed, Error: errors.New("boom")},
	}
	res, err := SubstituteWaitCall(context.Background(), "wait_for_one", json.RawMessage(`{"delegate_id":"del_a"}`), settled)
	if err != nil {
		t.Fatalf("wait_for_one: %v", err)
	}
	if !strings.Contains(res.Content, "### del_a\nStatus: completed\nOutput:\na out") {
		t.Errorf("wait_for_one over a settled unit must return the live settled block, got:\n%s", res.Content)
	}
	res, err = SubstituteWaitCall(context.Background(), "wait_for_all", json.RawMessage(`{"delegates":["del_a","del_b"]}`), settled)
	if err != nil {
		t.Fatalf("wait_for_all: %v", err)
	}
	for _, want := range []string{"### del_a", "Status: completed", "### del_b", "Status: failed", "Error: boom"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("wait_for_all content lacks %q:\n%s", want, res.Content)
		}
	}
	// An id the wave never settled is the live tool's own error — never a wait.
	res, err = SubstituteWaitCall(context.Background(), "wait_for_one", json.RawMessage(`{"delegate_id":"del_x"}`), settled)
	if err != nil {
		t.Fatalf("unknown id: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "unknown delegation id(s): del_x") {
		t.Errorf("unknown id must surface the live error, got %+v", res)
	}
	// The plain wall-clock wait is not a registry wait: the seam refuses it
	// (the host routes it to the neutral interrupted result — re-running the
	// timer would re-pay its duration inside Resume). The refusal is the
	// deterministic pin: the seam returns before any timer exists, so no
	// elapsed-time assertion is needed (and none would be robust under -race).
	res, err = SubstituteWaitCall(context.Background(), "wait", json.RawMessage(`{"seconds":0.05}`), settled)
	if !errors.Is(err, ErrPendingReconstruction) {
		t.Errorf("plain wait through the registry-wait seam: err = %v, want ErrPendingReconstruction", err)
	}
	if res.Content != "" {
		t.Errorf("plain wait through the registry-wait seam produced content %q, want none (no placeholder)", res.Content)
	}
	// Not a wait tool: an explicit reconstruction failure, no silent default.
	if _, err := SubstituteWaitCall(context.Background(), "bash_exec", nil, settled); !errors.Is(err, ErrPendingReconstruction) {
		t.Errorf("non-wait tool: err = %v, want ErrPendingReconstruction", err)
	}
}

func TestSeedSettledDelegations_StatusesAndDuplicates(t *testing.T) {
	settled := SettledByID{
		"del_ok":   {ID: "del_ok", Summary: "ok", Mode: "async", Status: DelegationStatusCompleted, Output: "ok out"},
		"del_err":  {ID: "del_err", Summary: "err", Status: DelegationStatusFailed, Error: errors.New("boom")},
		"del_fail": {ID: "del_fail", Summary: "fail", Status: DelegationStatusFailed},
		"del_cxl":  {ID: "del_cxl", Summary: "cxl", Status: DelegationStatusCancelled},
	}
	registry := NewDelegationRegistry()
	SeedSettledDelegations(registry, settled)
	// Re-seeding the same view (or seeding a registry that already holds an
	// id) keeps the first entry — never a second registration.
	SeedSettledDelegations(registry, SettledByID{"del_ok": {ID: "del_ok", Status: DelegationStatusCompleted, Output: "late"}})

	cases := map[string]DelegationStatus{
		"del_ok":   DelegationStatusCompleted,
		"del_err":  DelegationStatusFailed,
		"del_fail": DelegationStatusFailed,
		"del_cxl":  DelegationStatusCancelled,
	}
	for id, want := range cases {
		d := registry.Get(id)
		if d == nil || d.Status != want {
			t.Errorf("%s after seeding = %+v, want status %q", id, d, want)
		}
	}
	if d := registry.Get("del_ok"); d.Output != "ok out" {
		t.Errorf("a re-seed replaced the first entry's output: %+v", d)
	}
	if d := registry.Get("del_fail"); d.Error == nil || d.Error.Error() != "(no error recorded)" {
		t.Errorf("a failed unit without an error value must still render failed: %+v", d)
	}
	// A seeded entry is terminal: the finish join check never sees it as
	// pending async work.
	if pending := registry.ListPending(); len(pending) != 0 {
		t.Errorf("seeded entries reported pending: %v", pending)
	}
	// The registry the wait tools read renders the seeded units exactly like
	// a live wait over settled delegations.
	ctx := WithDelegationRegistry(context.Background(), registry)
	res, err := NewWaitForAllTool().Execute(ctx, json.RawMessage(`{"delegates":["del_ok","del_err","del_fail","del_cxl"]}`))
	if err != nil {
		t.Fatalf("wait_for_all over the seeded registry: %v", err)
	}
	for _, want := range []string{"### del_ok\nStatus: completed\nOutput:\nok out", "### del_err\nStatus: failed\nError: boom", "### del_fail\nStatus: failed\nError: (no error recorded)", "### del_cxl\nStatus: cancelled"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("seeded wait_for_all content lacks %q:\n%s", want, res.Content)
		}
	}
}

func TestSubstituteWaitCall_PausedUnitRendersAsPausedBlock(t *testing.T) {
	// A paused entry can only exist when the wave re-paused (handled before
	// substitution by the host); the seam still renders it the way the live
	// wait does — Status: paused — never as a completion.
	settled := SettledByID{"del_p": {ID: "del_p", Status: DelegationStatusPaused, Output: "partial"}}
	res, err := SubstituteWaitCall(context.Background(), "wait_for_one", json.RawMessage(`{"delegate_id":"del_p"}`), settled)
	if err != nil {
		t.Fatalf("wait_for_one: %v", err)
	}
	if !strings.Contains(res.Content, "Status: paused") || strings.Contains(res.Content, "Status: completed") {
		t.Errorf("paused unit rendered wrong:\n%s", res.Content)
	}
}
