package conductor

import (
	"context"
	"time"

	agent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/skills"
	"github.com/v0lka/fl1nt/tools"
)

// Planner generates and regenerates DAG execution plans.
// Nothing in this repository implements it and nothing calls it: plan-step
// waves are scheduled by the host launcher (`conductorLauncher` in
// `core/conductor.go`), which selects ready steps itself. The interface is a
// declared contract with no implementation behind it.
type Planner interface {
	Plan(ctx context.Context, task string, availableTools []tools.ToolDescriptor, reflections []Reflection, availableSkills []skills.SkillDescriptor, singleStep bool, conversationHistory []llm.Message) (*Plan, error)
	Replan(ctx context.Context, originalPlan *Plan, completed []CompletedStep, failedStep CompletedStep, reflection *Reflection, sessionReflections []Reflection, availableSkills []skills.SkillDescriptor) (*Plan, error)
	PlanContinuation(ctx context.Context, originalRequest string, existingPlan *Plan, completedSteps []CompletedStep, newMessage string, availableTools []tools.ToolDescriptor, availableSkills []skills.SkillDescriptor, singleStep bool, conversationHistory []llm.Message, taskComplete bool) (*Plan, error)
}

// Reflector analyzes failures and produces corrective insights.
type Reflector interface {
	Reflect(ctx context.Context, trajectory []agent.Step, plan *Plan, prevReflections []Reflection) (*Reflection, error)
}

// Events provides hooks for observing orchestration lifecycle.
type Events interface {
	agent.Events
	OnPlanGenerated(stepCount int, steps []PlanStepEvent)
	OnStepStarted(stepID, description, summary string)
	OnStepCompleted(stepID string, success bool, duration time.Duration, errMsg string)
	OnReflected(reflection *Reflection, attempt, maxAttempts int)
	OnRetry(attempt, maxAttempts int)
	OnStepRetry(stepID string, attempt, maxAttempts int)
	OnService(content string)
	OnServiceMeta(content string, meta map[string]any)
	OnReplanFailed(err error)
	OnStepTodoUpdate(stepID string, items []agent.TodoItem)
}

// StepScopable is an optional interface that Events implementations
// can implement to support scoping events to a plan step.
type StepScopable interface {
	WithStepID(id string) Events
}

// RetryScopable is an optional interface that Events implementations
// can implement to tag events with a retry attempt number.
type RetryScopable interface {
	WithRetryAttempt(attempt int) Events
}

// TaskAware is an optional capability interface for ContextManager
// implementations that can receive the formatted task content (the user
// message). The Conductor type-asserts the ContextManager against this
// interface and calls SetTask when supported. fl1nt's memory.ContextWindow
// implements it.
type TaskAware interface {
	SetTask(task string)
}

// BlockTaskAware is an optional capability interface for ContextManager
// implementations that can receive structured content blocks (text + images)
// alongside the task text. The Conductor type-asserts the ContextManager
// against this interface and calls SetTaskWithBlocks when
// ConductorConfig.ContentBlocks is non-empty, giving the blocks precedence
// over the plain Content string. fl1nt's memory.ContextWindow implements it.
type BlockTaskAware interface {
	SetTaskWithBlocks(task string, blocks []llm.ContentBlock)
}

// ConversationAware is an optional capability interface for ContextManager
// implementations that can receive prior conversation messages (previous
// user/assistant exchanges) to render before the current task content. The
// Conductor type-asserts against this interface when ConversationHistory is
// configured. fl1nt's memory.ContextWindow implements it.
type ConversationAware interface {
	SetPriorConversation(msgs []llm.Message)
}

// TrackerProvider is an optional capability interface for ContextManager
// implementations that expose their token tracker. The Conductor uses it to
// wire API-reported token corrections from the LLM caller back into the
// context window's fill accounting. fl1nt's memory.ContextWindow implements
// it.
type TrackerProvider interface {
	ContextTracker() *llm.ContextTokenTracker
}

// StepSeedable is an optional capability interface for ContextManager
// implementations that can be seeded with pre-existing ReAct steps. The
// Conductor type-asserts the ContextManager against this interface and calls
// SeedSteps when ResumeSteps is configured, letting a resumed executor
// continue from where it left off instead of starting fresh. fl1nt's
// memory.ContextWindow implements it.
type StepSeedable interface {
	SeedSteps(steps []agent.Step)
}

// InterjectionAware is an optional capability interface for ContextManager
// implementations that accept a one-shot pending user message. The Conductor
// type-asserts the ContextManager against this interface and calls
// SetPendingUserInterjection when PendingUserInterjection is configured (the
// resume-with-nudge path), so the user's nudge lands as the final message
// after the seeded step history in the very next LLM call. fl1nt's
// memory.ContextWindow implements it.
type InterjectionAware interface {
	SetPendingUserInterjection(msg string)
}

// ContextManagerFactory creates a ContextManager for a new task step.
// pruningOverrides, when provided, override the global pruning configuration
// with step-specific KeepLastN and ProtectedTools values.
type ContextManagerFactory func(systemPrompt string, modelMeta llm.ModelMetadata, compactionStrategy string, pruningOverrides ...PruningOverride) agent.ContextManager

// PruningOverride carries per-step overrides for tool output pruning.
// Zero values mean "use global default".
type PruningOverride struct {
	KeepLastN      int      // 0 = use global default
	ProtectedTools []string // nil = use global default
}

// BlackboardFactory creates a Blackboard for a new task.
type BlackboardFactory func(taskID string) Blackboard

// SystemPromptFactory creates system prompts for step executors.
// ctx carries workspace path; stepDescription is the step's task; modelMeta provides model capabilities.
type SystemPromptFactory func(ctx context.Context, stepDescription string, modelMeta llm.ModelMetadata) string

// Blackboard provides structured access to shared task state.
// All methods are safe for concurrent use.
type Blackboard interface {
	GetOriginalRequest() string
	GetPlan() *Plan
	GetStepResult(stepID string) (StepResult, bool)
	GetStepSummary(stepID string) string
	GetAllStepResults() map[string]StepResult
	GetReflections() []Reflection
	GetFinalResult() string
	SetOriginalRequest(req string)
	SetPlan(plan *Plan)
	SetStepResult(stepID string, output string, err error, steps []agent.Step)
	AddReflection(r Reflection)
	SetFinalResult(result string)
	Search(query string) []BlackboardEntry

	// Fact memory for inter-step communication
	StoreFact(fact Fact)
	SearchFacts(keywords []string) []Fact
	GetFacts() []Fact

	// Attachment memory (user-attached files converted to markdown)
	AddAttachment(a Attachment)
	GetAttachments() []Attachment
	GetAttachment(id string) (Attachment, bool)
	RemoveAttachment(id string) bool
}
