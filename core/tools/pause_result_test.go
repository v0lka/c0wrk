package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/v0lka/fl1nt/agent"
)

// This file pins the orchestration-tool side of ADR-158 §2
// (specs/decisions/158-pause-resume-continuity-execution-tree.md): while a
// delegate or execute_plan call has paused sub-results, the tool returns
// agent.ErrPaused as a Go error instead of a result whose content describes
// the pause. The sentinel is control flow for the executor's pause path and
// the resume wave — it never becomes an observation — so no text about the
// pause may reach the model's context.

// pauseProse lists every model-facing pause formulation this contract
// removed; none of them may come back through a paused result.
var pauseProse = []string{
	"Delegations paused",
	"paused by the user",
	"resumes it automatically",
	"Plan execution paused",
	"continues the plan automatically",
	"Re-invoke",
}

func assertNoPauseProse(t *testing.T, content string) {
	t.Helper()
	for _, forbidden := range pauseProse {
		if strings.Contains(content, forbidden) {
			t.Fatalf("paused results must not carry model-facing pause text %q, got:\n%s", forbidden, content)
		}
	}
}

// TestBuildDelegateToolResult_Paused: a delegate call with a paused
// sub-result returns agent.ErrPaused and no result content — even when a
// sibling completed, because the completed sibling is reported in the
// substituted result on resume, built from the settled outcomes.
func TestBuildDelegateToolResult_Paused(t *testing.T) {
	res, err := buildDelegateToolResult([]DelegationResult{
		{ID: "del_1", Status: DelegationStatusPaused, Error: errors.New("paused")},
		{ID: "del_2", Status: DelegationStatusCompleted, Output: "ok"},
	})
	if !errors.Is(err, agent.ErrPaused) {
		t.Fatalf("a paused sub-result must return agent.ErrPaused, got %v", err)
	}
	if res.Content != "" || res.IsError {
		t.Fatalf("a paused call must carry no result (the sentinel is control flow, never an observation), got %+v", res)
	}
	assertNoPauseProse(t, res.Content)
}

// TestBuildDelegateToolResult_LonePaused pins the sentinel for a call whose
// only sub-result paused.
func TestBuildDelegateToolResult_LonePaused(t *testing.T) {
	res, err := buildDelegateToolResult([]DelegationResult{
		{ID: "del_1", Status: DelegationStatusPaused},
	})
	if !errors.Is(err, agent.ErrPaused) {
		t.Fatalf("a lone paused sub-result must return agent.ErrPaused, got %v", err)
	}
	if res.Content != "" {
		t.Fatalf("a paused call must carry no result content, got %q", res.Content)
	}
}

// TestBuildDelegateToolResult_NoPaused: without a paused sub-result the
// builder returns a nil error and the ordinary report (completed and failed
// blocking delegations, async launches, the failure note).
func TestBuildDelegateToolResult_NoPaused(t *testing.T) {
	res, err := buildDelegateToolResult([]DelegationResult{
		{ID: "del_1", Status: DelegationStatusCompleted, Output: "ok"},
		{ID: "del_2", Status: DelegationStatusFailed, Error: errors.New("boom")},
		{ID: "del_3", Status: DelegationStatusRunning},
	})
	if err != nil {
		t.Fatalf("a call without paused sub-results must return a nil error, got %v", err)
	}
	for _, want := range []string{"## Delegation results", "### del_1", "Status: completed", "### del_2", "Status: failed", "## Async delegations launched", "del_3", "1 delegation(s) failed: del_2"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, res.Content)
		}
	}
	assertNoPauseProse(t, res.Content)
}

// pausingLauncher is a DelegationLauncher whose Launch reports every task
// as paused — the shape a cooperative pause inside a subagent produces.
type pausingLauncher struct{}

func (l *pausingLauncher) Launch(_ context.Context, tasks []DelegationTask, _ *DelegationRegistry) []DelegationResult {
	out := make([]DelegationResult, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, DelegationResult{ID: t.ID, Status: DelegationStatusPaused, Error: agent.ErrPaused})
	}
	return out
}

func (l *pausingLauncher) CompletedStep(_ string) (DelegationCompletedStep, bool) {
	return DelegationCompletedStep{}, false
}

// TestDelegateExecute_PausedSubResultReturnsSentinel pins the tool's Execute
// contract: the pause reaches the executor as agent.ErrPaused (which its
// pause arm checkpoints with a pending step), never as a result.
func TestDelegateExecute_PausedSubResultReturnsSentinel(t *testing.T) {
	ctx := WithDelegationRegistry(context.Background(), NewDelegationRegistry())
	ctx = WithDelegationLauncher(ctx, &pausingLauncher{})

	input, err := json.Marshal(delegateInput{Tasks: []DelegationTask{
		{ID: "del_1", Summary: "s", Task: "do work"},
	}})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	res, err := NewDelegateTool().Execute(ctx, input)
	if !errors.Is(err, agent.ErrPaused) {
		t.Fatalf("delegate Execute with a paused sub-result must return agent.ErrPaused, got %v (result %+v)", err, res)
	}
	if res.Content != "" {
		t.Fatalf("a paused delegate call must return no result content, got %q", res.Content)
	}
}

// TestBuildExecutePlanResult_Paused: a run with a paused step returns
// agent.ErrPaused and no report — the per-step status is produced only when
// the call completes; on resume the pending step's observation is
// substituted with the plan arm's real result.
func TestBuildExecutePlanResult_Paused(t *testing.T) {
	res, err := buildExecutePlanResult([]PlanStepResult{
		{StepID: "step_1", Summary: "do a", Status: "completed", Output: "a"},
		{StepID: "step_2", Summary: "do b", Status: "paused", Error: errors.New("paused")},
	})
	if !errors.Is(err, agent.ErrPaused) {
		t.Fatalf("a paused plan step must return agent.ErrPaused, got %v", err)
	}
	if res.Content != "" || res.IsError {
		t.Fatalf("a paused execute_plan call must carry no result (the sentinel is control flow, never an observation), got %+v", res)
	}
	assertNoPauseProse(t, res.Content)
}

// TestBuildExecutePlanResult_NoPaused: without a paused step the builder
// returns a nil error and the per-step report, with a failed step rendered
// as failed (error text included) — the pre-existing shape.
func TestBuildExecutePlanResult_NoPaused(t *testing.T) {
	res, err := buildExecutePlanResult([]PlanStepResult{
		{StepID: "step_1", Summary: "do a", Status: "completed", Output: "a"},
		{StepID: "step_2", Summary: "do b", Status: "failed", Error: errors.New("boom")},
		{StepID: "step_3", Summary: "do c"},
	})
	if err != nil {
		t.Fatalf("a run without paused steps must return a nil error, got %v", err)
	}
	for _, want := range []string{
		"Plan execution completed with 2 succeeded, 1 failed.",
		"[step_1] do a — completed",
		"[step_2] do b — failed: boom",
		"[step_3] do c — completed",
	} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("content lacks %q:\n%s", want, res.Content)
		}
	}
	assertNoPauseProse(t, res.Content)
}

// cannedPlanStepExecutor returns a fixed result set from the Conductor's
// plan executor.
type cannedPlanStepExecutor struct {
	results []PlanStepResult
}

func (c *cannedPlanStepExecutor) Execute(context.Context, []string) ([]PlanStepResult, error) {
	return c.results, nil
}

// TestExecutePlanExecute_PausedStepReturnsSentinel pins the tool's Execute
// contract: a paused step reaches the executor as agent.ErrPaused (which its
// pause arm checkpoints with a pending step), never as a result.
func TestExecutePlanExecute_PausedStepReturnsSentinel(t *testing.T) {
	exec := &cannedPlanStepExecutor{results: []PlanStepResult{
		{StepID: "step_1", Summary: "do a", Status: "completed", Output: "a"},
		{StepID: "step_2", Summary: "do b", Status: "paused", Error: agent.ErrPaused},
	}}
	res, err := NewExecutePlanTool().Execute(WithPlanStepExecutor(context.Background(), exec), nil)
	if !errors.Is(err, agent.ErrPaused) {
		t.Fatalf("execute_plan Execute with a paused step must return agent.ErrPaused, got %v (result %+v)", err, res)
	}
	if res.Content != "" {
		t.Fatalf("a paused execute_plan call must return no result content, got %q", res.Content)
	}
}

// TestExecutePlanExecute_NoPaused pins the ordinary path after the contract
// change: a completed run still returns its report with a nil error.
func TestExecutePlanExecute_NoPaused(t *testing.T) {
	exec := &cannedPlanStepExecutor{results: []PlanStepResult{
		{StepID: "step_1", Summary: "do a", Status: "completed", Output: "a"},
	}}
	res, err := NewExecutePlanTool().Execute(WithPlanStepExecutor(context.Background(), exec), nil)
	if err != nil {
		t.Fatalf("a completed execute_plan run must return a nil error, got %v", err)
	}
	if !strings.Contains(res.Content, "Plan execution completed — 1 step(s) succeeded.") {
		t.Fatalf("expected the completion report, got %q", res.Content)
	}
}
