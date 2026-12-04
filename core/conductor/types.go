package conductor

import (
	"errors"
	"time"

	agent "github.com/v0lka/c0wrk/core/executor"
)

// ErrExecutionIncomplete indicates a plan execution ended before all steps
// completed (e.g. step limit reached, context cancelled). It accompanies a
// non-nil *ExecutionResult carrying best-effort output. Callers should
// errors.Is-check and use the returned result for partial output.
var ErrExecutionIncomplete = errors.New("plan execution incomplete")

// Plan is a DAG of execution steps.
type Plan struct {
	Steps              []PlanStep `json:"steps"`
	ExplorationContext string     `json:"exploration_context,omitempty"`
}

// PlanStep is a single step in the execution plan.
type PlanStep struct {
	ID             string   `json:"id"`
	Summary        string   `json:"summary"`
	Description    string   `json:"description"`
	DependsOn      []string `json:"depends_on"`
	Parallelizable bool     `json:"parallelizable"`
	EstimatedTools []string `json:"estimated_tools"`
	// Agent optionally names a Subagent Profile that should execute this step.
	// When non-empty, the step runs with that profile's system prompt, tools,
	// max-steps, and model instead of the generic orchestrator defaults. The
	// name is resolved by the execution layer (e.g. the Conductor's agent
	// resolver). It round-trips through JSON so a declared plan survives
	// blackboard persistence and task continuation.
	Agent string `json:"agent,omitempty"`
	// Profile holds optional step-level configuration.
	// During JSON deserialization this is map[string]any; consumers should
	// convert to a domain-specific profile (e.g. *planner.AgentProfile).
	Profile any `json:"profile,omitempty"`
}

// CompletedStep holds the result of an executed plan step.
type CompletedStep struct {
	StepID string       `json:"step_id"`
	Output string       `json:"output"`
	Error  error        `json:"-"`
	Steps  []agent.Step `json:"steps,omitempty"`
}

// StepResult holds both a summary and the full output of a completed step.
type StepResult struct {
	StepID     string
	Summary    string
	FullOutput string
	Error      error
	Steps      []agent.Step
}

// BlackboardEntry represents a search result from the blackboard.
type BlackboardEntry struct {
	Type    string // "step_result", "criterion", "reflection", etc.
	Key     string
	Summary string
}

// Reflection is the result of failure analysis.
type Reflection struct {
	Summary         string    `json:"summary"`
	Hypotheses      []string  `json:"hypotheses"`
	SuggestedAction string    `json:"suggested_action"` // "retry" | "replan" | "abort"
	Reasoning       string    `json:"reasoning"`
	FailureAnalysis string    `json:"failure_analysis"`
	RootCause       string    `json:"root_cause"`
	ActionPlan      string    `json:"action_plan"`
	Timestamp       time.Time `json:"timestamp"`
}

// ExecutionStatus classifies the terminal outcome of a plan execution.
// It is the typed success contract: callers must consult Status instead of
// parsing Output suffixes to distinguish full success from degraded outcomes.
type ExecutionStatus string

const (
	// ExecutionStatusSuccess — all plan steps completed without errors.
	ExecutionStatusSuccess ExecutionStatus = "success"
	// ExecutionStatusPartial — some steps were never attempted (execution
	// incomplete); accompanies ErrExecutionIncomplete.
	ExecutionStatusPartial ExecutionStatus = "partial"
	// ExecutionStatusFailed — all steps were attempted, some failed, and the
	// retry budget is exhausted.
	ExecutionStatusFailed ExecutionStatus = "failed"
	// ExecutionStatusAborted — the reflector recommended aborting after step failures.
	ExecutionStatusAborted ExecutionStatus = "aborted"
	// ExecutionStatusCancelled — the context was cancelled mid-execution.
	ExecutionStatusCancelled ExecutionStatus = "cancelled"
	// ExecutionStatusPaused — the executor stopped at a step boundary (or,
	// since the tool-call watchdog, while a tool call was in flight) because a
	// cooperative pause signal tripped (agent.ErrPaused). The trajectory so far
	// is preserved in the result's Steps; execution may be resumed. Distinct
	// from cancelled (user/interrupt) and partial (budget exhausted): a pause is
	// an explicit, recoverable checkpoint requested mid-run. A cancellation
	// observed while the signal is tripped surfaces as paused too — the pause
	// manifesting through an abandoned ancestor context (agent.ErrPaused via
	// pauseManifestedAsCancel); a deadline death stays cancelled.
	ExecutionStatusPaused ExecutionStatus = "paused"
)

// ExecutionResult is the output of Orchestrator.Execute.
type ExecutionResult struct {
	Output string `json:"output"`
	// Summary mirrors agent.ExecutorResult.Summary: the model's own final text
	// when the producing run ended on a host-designated stop tool rather than
	// the inline finish tool; empty otherwise. Lets a host recover the turn's
	// modeled output when Output holds only the stop tool's short confirmation
	// (the c0wrk goal loop seeds the independent verifier from it).
	Summary      string          `json:"summary,omitempty"`
	Steps        []agent.Step    `json:"-"`
	Plan         *Plan           `json:"plan,omitempty"`
	Blackboard   Blackboard      `json:"-"`
	AttemptCount int             `json:"attempt_count,omitempty"`
	Reflections  []Reflection    `json:"reflections,omitempty"`
	Status       ExecutionStatus `json:"status,omitempty"`
	FailedSteps  int             `json:"failed_steps,omitempty"` // steps that finished with an error in the final attempt
}

// PlanStepEvent represents a step in a plan for event emission.
type PlanStepEvent struct {
	ID          string   `json:"id"`
	Summary     string   `json:"summary"`
	Description string   `json:"description"`
	Status      string   `json:"status"`
	DependsOn   []string `json:"depends_on"`
}

// Fact represents a keyword-tagged piece of information for inter-step communication.
type Fact struct {
	Keywords []string `json:"keywords"` // 3-10 keywords for retrieval
	Content  string   `json:"content"`  // the fact text
	Author   string   `json:"author"`   // step ID that wrote it
}

// Attachment represents a user-attached file that has been converted to
// markdown and is available to agents as read-only context. The IDs are
// surfaced to the model in the user message attachment list; agents read the
// markdown content via the read_attachment tool.
type Attachment struct {
	ID              string    `json:"id"`
	OriginalName    string    `json:"original_name"`
	OriginalPath    string    `json:"original_path"`
	Format          string    `json:"format"` // normalized extension without dot, e.g. "pdf"
	SizeBytes       int64     `json:"size_bytes"`
	MarkdownContent string    `json:"markdown_content"`
	AttachedAt      time.Time `json:"attached_at"`
}
