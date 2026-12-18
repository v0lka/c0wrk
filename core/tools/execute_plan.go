package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	sdktools "github.com/v0lka/fl1nt/tools"

	"github.com/v0lka/fl1nt/agent"
)

const toolExecutePlanDescription = `Purpose: execute the approved roadmap — its tasks, in dependency order, with per-task verification.
Use when: the user has approved the plan. Call with no arguments for the first run; call again to RESUME after a failure — already-successful steps are skipped and failed/unstarted steps are re-run.
Inputs: optionally {"steps": ["step_2"]} to force re-running specific steps (plus any steps that depend on them). Omit for a full first run or a resume of all failed steps. The plan itself comes from declare_plan.
Outputs: the execution run — per-task progress events and a completion report (tasks done/failed, checks run).
Example: a plan where task 2 declares depends_on ["task_1"] and runs after it; to retry only task 2 after it failed, call execute_plan with {"steps": ["task_2"]}.
Anti-example: do not call to delegate a single task (delegate does that); not before the roadmap is approved; never implement unapproved additions.`

// PlanStepExecutor runs a declared plan's steps in DAG order with parallelism
// (conductorLauncher); non-empty stepIDs forces those steps and their
// dependents to re-run, empty resumes. See specs/contracts/conductor-tools.md.
type PlanStepExecutor interface {
	Execute(ctx context.Context, stepIDs []string) ([]PlanStepResult, error)
}

// ErrUnknownPlanStep reports an execute_plan step id that the declared plan
// does not contain. The Conductor's plan executor wraps it (errors.Is) and
// execute_plan classifies it as an invalid_call (ADR-137): the call named a
// step the model cannot have meant, so the fix is on the caller's side.
var ErrUnknownPlanStep = errors.New("unknown step")

// PlanStepResult is the outcome of a single plan-step execution.
type PlanStepResult struct {
	StepID  string
	Summary string
	Status  string // "completed" | "failed" | "paused"
	Output  string
	Error   error
}

// ExecutePlanTool executes the declared plan's steps via a PlanStepExecutor
// injected through context.
type ExecutePlanTool struct {
	*sdktools.BaseTool
}

// NewExecutePlanTool creates the execute_plan tool.
func NewExecutePlanTool() *ExecutePlanTool {
	return &ExecutePlanTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupSystem,
			ToolName:        "execute_plan",
			ToolDescription: toolExecutePlanDescription,
			Schema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"steps": {
			"type": "array",
			"items": {"type": "string"},
			"description": "Optional step IDs to force re-run (with their transitive dependents). Omit to run/resume all eligible steps."
		}
	},
	"additionalProperties": false
}`),
			Policy: sdktools.PolicyAlwaysAllow,
		},
	}
}

func (t *ExecutePlanTool) Execute(ctx context.Context, raw json.RawMessage) (sdktools.ToolResult, error) {
	executor := PlanStepExecutorFrom(ctx)
	if executor == nil {
		return sdktools.ErrorResult("execute_plan: no plan step executor in context (not running inside a Conductor)"), nil
	}

	var input executePlanInput
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &input); err != nil {
			return sdktools.InvalidCallResult("execute_plan: invalid input: %v", err), nil
		}
	}

	results, err := executor.Execute(ctx, input.Steps)
	res, pausedErr := buildExecutePlanResult(results)
	if pausedErr != nil {
		// A paused step anywhere in the run makes the call return the pause
		// sentinel before any other outcome is considered (ADR-158 §2): the
		// sentinel is control flow for the executor's pause path, never an
		// observation, so the paused run's per-step report is produced only
		// when the call completes.
		return res, pausedErr
	}
	if err != nil {
		// An unknown step id is a malformed call the model must correct;
		// every other executor error (a plan not declared in this run, a
		// malformed restored plan, a launch failure) is an execution error.
		if errors.Is(err, ErrUnknownPlanStep) {
			return sdktools.InvalidCallResult("execute_plan: %v", err), nil
		}
		return sdktools.ErrorResult("execute_plan: %v", err), nil
	}

	return res, nil
}

// executePlanInput is the optional input for the execute_plan tool. Steps, when
// non-empty, forces those steps (and their transitive dependents) to re-run.
type executePlanInput struct {
	Steps []string `json:"steps"`
}

// buildExecutePlanResult renders the per-step report of an execute_plan run.
// A run with any paused step returns agent.ErrPaused instead of a result
// (ADR-158 §2): the interrupted call is checkpointed as a pending step and
// its observation is substituted on resume with the plan arm's real result
// over the relaunched steps (steps completed before the pause are not re-run),
// so no text about the pause ever reaches the model. The per-step status is
// produced only when the call completes.
func buildExecutePlanResult(results []PlanStepResult) (sdktools.ToolResult, error) {
	var completed, failed []string
	summaries := make([]string, 0, len(results))
	for _, r := range results {
		status := r.Status
		if status == "" {
			if r.Error != nil {
				status = "failed"
			} else {
				status = "completed"
			}
		}
		switch status {
		case "completed":
			completed = append(completed, r.StepID)
		case "failed":
			failed = append(failed, r.StepID)
		case "paused":
			return sdktools.ToolResult{}, agent.ErrPaused
		}
		line := fmt.Sprintf("[%s] %s — %s", r.StepID, r.Summary, status)
		if r.Error != nil {
			line += fmt.Sprintf(": %v", r.Error)
		}
		if r.Output != "" {
			line += "\n" + r.Output
		}
		summaries = append(summaries, line)
	}

	var b string
	switch {
	case len(failed) > 0:
		b = fmt.Sprintf("Plan execution completed with %d succeeded, %d failed.\n\n%s",
			len(completed), len(failed), joinResults(summaries))
	default:
		b = fmt.Sprintf("Plan execution completed — %d step(s) succeeded.\n\n%s",
			len(completed), joinResults(summaries))
	}
	return sdktools.ToolResult{Content: b}, nil
}

func joinResults(lines []string) string {
	var b strings.Builder
	for _, l := range lines {
		b.WriteString("\n\n")
		b.WriteString(l)
	}
	return b.String()
}

// --- Context plumbing ---

type planStepExecutorKey struct{}

// WithPlanStepExecutor injects the executor into the context so the
// execute_plan tool can call it without importing core.
func WithPlanStepExecutor(ctx context.Context, executor PlanStepExecutor) context.Context {
	return context.WithValue(ctx, planStepExecutorKey{}, executor)
}

// PlanStepExecutorFrom extracts the executor from the context, or returns nil.
func PlanStepExecutorFrom(ctx context.Context) PlanStepExecutor {
	if v, ok := ctx.Value(planStepExecutorKey{}).(PlanStepExecutor); ok {
		return v
	}
	return nil
}
