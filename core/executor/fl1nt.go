package executor

import (
	"context"
	"encoding/json"
	"io"
	"time"

	"github.com/v0lka/fl1nt/agent"
)

// The type and interface half of this package moved to fl1nt/agent (wave
// skills/agents/agent): the step/result types, executor-facing interfaces
// (LLMCaller, ToolExecutor, ContextManager), the Events contract, HITL
// hooks, the workspace/fact/attachment context plumbing, tool-call
// bindings, the finish tool, the checklist parser, grouped tool-list
// formatting, defaults, the pause/timeout sentinels, and the tool-call
// watchdog's declarative exempt sets. The aliases and re-exports below
// preserve the historical agent.* spellings for the engine and hosts — in
// the sp4rk copy this was a temporary strangler bridge; in the c0wrk fork
// (ADR-141) it is the package's permanent fl1nt type layer: the engine
// code keeps consuming the fl1nt types through these spellings.

// --- types.go (Step model surface, executor-facing interfaces) ---

// Step — single iteration of the ReAct loop. Alias — the definition lives in
// fl1nt/agent (fl1nt/memory).
type Step = agent.Step

// ExecutorResult — result of Executor.Run. Alias — the definition lives in
// fl1nt/agent.
type ExecutorResult = agent.ExecutorResult

// SubAgentResult — result from a SubAgent. Alias — the definition lives in
// fl1nt/agent.
type SubAgentResult = agent.SubAgentResult

// FillCheck represents the result of a context window fill check. Alias —
// the definition lives in fl1nt/agent.
type FillCheck = agent.FillCheck

// ToolResultBudget — tool result truncation config. Alias — the definition
// lives in fl1nt/agent.
type ToolResultBudget = agent.ToolResultBudget

// ToolTruncationConfig — per-tool truncation defaults. Alias — the
// definition lives in fl1nt/agent.
type ToolTruncationConfig = agent.ToolTruncationConfig

// CircuitBreakerConfig — circuit breaker thresholds. Alias — the definition
// lives in fl1nt/agent.
type CircuitBreakerConfig = agent.CircuitBreakerConfig

// LLMCaller is the interface Executor needs from the LLM layer. Alias — the
// definition lives in fl1nt/agent.
type LLMCaller = agent.LLMCaller

// ToolExecutor is the interface Executor needs from the tools layer. Alias —
// the definition lives in fl1nt/agent.
type ToolExecutor = agent.ToolExecutor

// CompactionStrategy defines an algorithm for compressing step history.
// Alias — the definition lives in fl1nt/agent.
type CompactionStrategy = agent.CompactionStrategy

// CompactionResult holds before/after fill percentages from a compaction
// operation. Alias — the definition lives in fl1nt/agent.
type CompactionResult = agent.CompactionResult

// VulnerableOutput describes a tool output that will be pruned on the next
// pruning cycle. Alias — the definition lives in fl1nt/agent.
type VulnerableOutput = agent.VulnerableOutput

// ContextManager is the interface Executor needs for context window
// management. Alias — the definition lives in fl1nt/agent.
type ContextManager = agent.ContextManager

// InterjectionConsumer is an optional capability interface for
// ContextManager implementations. Alias — the definition lives in
// fl1nt/agent.
type InterjectionConsumer = agent.InterjectionConsumer

// ToolOverheadAware is an optional capability interface for ContextManager
// implementations. Alias — the definition lives in fl1nt/agent.
type ToolOverheadAware = agent.ToolOverheadAware

// ContextWindowSizeProvider is an optional capability interface exposing the
// model's advertised context-window size. Alias — the definition lives in
// fl1nt/agent.
type ContextWindowSizeProvider = agent.ContextWindowSizeProvider

// StepLimitResponse represents the user's decision when the agent's step
// limit is reached. Alias — the definition lives in fl1nt/agent.
type StepLimitResponse = agent.StepLimitResponse

const (
	// StepLimitAllowOnce grants exactly one additional iteration.
	StepLimitAllowOnce = agent.StepLimitAllowOnce
	// StepLimitAllowMore grants a full batch of additional iterations.
	StepLimitAllowMore = agent.StepLimitAllowMore
	// StepLimitAllowAlways removes the step limit for the remainder of this execution.
	StepLimitAllowAlways = agent.StepLimitAllowAlways
	// StepLimitDeny terminates execution.
	StepLimitDeny = agent.StepLimitDeny
)

// TrajectoryStore is a mutable holder for the executor's current trajectory.
// Alias — the definition lives in fl1nt/agent.
type TrajectoryStore = agent.TrajectoryStore

// WithTrajectoryStore and TrajectoryStoreFromContext moved to fl1nt/agent;
// these re-exports preserve the historical spellings.
var (
	WithTrajectoryStore        = agent.WithTrajectoryStore
	TrajectoryStoreFromContext = agent.TrajectoryStoreFromContext
)

// --- events.go (Events contract) ---

// Events defines universal agent lifecycle events. Alias — the definition
// lives in fl1nt/agent.
type Events = agent.Events

// ToolCallIDEvents optionally lets an emitter return the ID it assigned to a
// call event. Alias — the definition lives in fl1nt/agent.
type ToolCallIDEvents = agent.ToolCallIDEvents

// ToolResultKindEvents optionally lets an emitter receive the typed error
// class of a tool result. Alias — the definition lives in fl1nt/agent.
type ToolResultKindEvents = agent.ToolResultKindEvents

// ToolResultImagesEvents optionally lets an emitter receive the image
// content blocks of a tool result. Alias — the definition lives in
// fl1nt/agent.
type ToolResultImagesEvents = agent.ToolResultImagesEvents

// NoopEvents is a no-op implementation of Events. Alias — the definition
// lives in fl1nt/agent.
type NoopEvents = agent.NoopEvents

// --- hitl.go ---

// HITLHandler provides hooks for human-in-the-loop interaction. Alias — the
// definition lives in fl1nt/agent.
type HITLHandler = agent.HITLHandler

// HITLToolDecision represents the handler's decision about a tool call.
// Alias — the definition lives in fl1nt/agent.
type HITLToolDecision = agent.HITLToolDecision

// NoopHITLHandler is a default HITLHandler. Alias — the definition lives in
// fl1nt/agent.
type NoopHITLHandler = agent.NoopHITLHandler

// --- tool_cache.go (aliases through to fl1nt/memory) ---

// ToolResultCache caches raw tool outputs keyed by a git-style SHORT hash.
// Alias — the definition lives in fl1nt/agent (fl1nt/memory).
type ToolResultCache = agent.ToolResultCache

// ToolResultCacheEntry holds a cached tool output with metadata. Alias — the
// definition lives in fl1nt/agent (fl1nt/memory).
type ToolResultCacheEntry = agent.ToolResultCacheEntry

// ToolCacheMeta carries file/metadata extracted by the executor at cache
// time. Alias — the definition lives in fl1nt/agent (fl1nt/memory).
type ToolCacheMeta = agent.ToolCacheMeta

// NewToolResultCache, ComputeToolResultHash and ComputeFileBackedHash moved
// to fl1nt/agent (fl1nt/memory); these re-exports preserve the historical
// spellings.
var (
	NewToolResultCache    = agent.NewToolResultCache
	ComputeToolResultHash = agent.ComputeToolResultHash
	ComputeFileBackedHash = agent.ComputeFileBackedHash
)

// --- checklist.go ---

// ParseTodoLine and ParseTodoItems moved to fl1nt/agent; these re-exports
// preserve the historical spellings.
var (
	ParseTodoLine  = agent.ParseTodoLine
	ParseTodoItems = agent.ParseTodoItems
)

// --- workspace.go (context plumbing for step outputs, facts, attachments) ---

// StepOutputStore provides read access to completed step outputs. Alias —
// the definition lives in fl1nt/agent.
type StepOutputStore = agent.StepOutputStore

// StepOutputEntry describes a completed step's output for listing. Alias —
// the definition lives in fl1nt/agent.
type StepOutputEntry = agent.StepOutputEntry

// FactStore provides keyword-tagged fact storage. Alias — the definition
// lives in fl1nt/agent.
type FactStore = agent.FactStore

// FactEntry represents a stored fact returned by SearchFacts. Alias — the
// definition lives in fl1nt/agent.
type FactEntry = agent.FactEntry

// AttachmentStore provides read-only access to user-attached files. Alias —
// the definition lives in fl1nt/agent.
type AttachmentStore = agent.AttachmentStore

// AttachmentEntry represents a user-attached file. Alias — the definition
// lives in fl1nt/agent.
type AttachmentEntry = agent.AttachmentEntry

// FinalResultStore provides read access to the prior task's final result.
// Alias — the definition lives in fl1nt/agent.
type FinalResultStore = agent.FinalResultStore

// TodoItem represents a single checklist item. Alias — the definition lives
// in fl1nt/agent.
type TodoItem = agent.TodoItem

// StepTodoUpdateFunc is the callback signature for emitting to-do updates.
// Alias — the definition lives in fl1nt/agent.
type StepTodoUpdateFunc = agent.StepTodoUpdateFunc

// ChecklistGuardFunc validates an update_checklist call. Alias — the
// definition lives in fl1nt/agent.
type ChecklistGuardFunc = agent.ChecklistGuardFunc

// The context-injection helpers moved to fl1nt/agent; these re-exports
// preserve the historical spellings.
var (
	WithStepOutputStore           = agent.WithStepOutputStore
	StepOutputStoreFromContext    = agent.StepOutputStoreFromContext
	WithFactStore                 = agent.WithFactStore
	FactStoreFromContext          = agent.FactStoreFromContext
	WithAttachmentStore           = agent.WithAttachmentStore
	AttachmentStoreFromContext    = agent.AttachmentStoreFromContext
	WithFinalResultStore          = agent.WithFinalResultStore
	FinalResultStoreFromContext   = agent.FinalResultStoreFromContext
	WithToolResultCache           = agent.WithToolResultCache
	ToolResultCacheFromContext    = agent.ToolResultCacheFromContext
	WithPerToolTruncation         = agent.WithPerToolTruncation
	PerToolTruncationFromContext  = agent.PerToolTruncationFromContext
	WithStepTodoUpdateFunc        = agent.WithStepTodoUpdateFunc
	StepTodoUpdateFuncFromContext = agent.StepTodoUpdateFuncFromContext
	WithChecklistGuard            = agent.WithChecklistGuard
	ChecklistGuardFromContext     = agent.ChecklistGuardFromContext
)

// --- tool_call_context.go ---

// WithoutToolCallID, ToolCallIDFromContext and ClaimToolCallID moved to
// fl1nt/agent; these re-exports preserve the historical spellings.
var (
	WithoutToolCallID     = agent.WithoutToolCallID
	ToolCallIDFromContext = agent.ToolCallIDFromContext
	ClaimToolCallID       = agent.ClaimToolCallID
)

// withToolCallID is the executor-side injector for the SDK tool-call
// binding; it moved to fl1nt/agent as the exported WithToolCallID and is
// wrapped here so the executor's dispatch sites keep the historical
// unexported spelling.
func withToolCallID(ctx context.Context, id, tool string, input json.RawMessage) context.Context {
	return agent.WithToolCallID(ctx, id, tool, input)
}

// --- toolformat.go ---

// BuildGroupedToolList formats tool descriptors into a tiered,
// priority-labeled text block. Re-export from fl1nt/agent.
var BuildGroupedToolList = agent.BuildGroupedToolList

// --- finish.go ---

// FinishTool is a special tool that signals task completion. Alias — the
// definition lives in fl1nt/agent.
type FinishTool = agent.FinishTool

// NewFinishTool creates a new FinishTool. Re-export from fl1nt/agent.
var NewFinishTool = agent.NewFinishTool

// --- context.go ---

// WithStepID, StepIDFromContext, WithDumpWriter and DumpWriterFromContext
// moved to fl1nt/agent; these re-exports preserve the historical spellings.
var (
	WithStepID            = agent.WithStepID
	StepIDFromContext     = agent.StepIDFromContext
	WithDumpWriter        = agent.WithDumpWriter
	DumpWriterFromContext = agent.DumpWriterFromContext
)

// --- defaults.go ---

// DefaultCircuitBreakerConfig, DefaultToolResultBudget and
// DefaultToolTruncationConfig moved to fl1nt/agent; these re-exports
// preserve the historical spellings.
var (
	DefaultCircuitBreakerConfig = agent.DefaultCircuitBreakerConfig
	DefaultToolResultBudget     = agent.DefaultToolResultBudget
	DefaultToolTruncationConfig = agent.DefaultToolTruncationConfig
)

// --- sentinels (carved out of executor.go) ---

// ErrPaused is the cooperative-pause sentinel. Re-export from fl1nt/agent.
var ErrPaused = agent.ErrPaused

// ErrToolTimeout is the per-tool-call ceiling sentinel. Re-export from
// fl1nt/agent.
var ErrToolTimeout = agent.ErrToolTimeout

// DefaultToolCallTimeout is the recommended per-tool-call ceiling. Re-export
// from fl1nt/agent.
const DefaultToolCallTimeout = agent.DefaultToolCallTimeout

// --- tool_watchdog.go (declarative exempt sets) ---

// DefaultToolCallTimeoutExemptTools returns the built-in exempt set.
// Re-export from fl1nt/agent.
var DefaultToolCallTimeoutExemptTools = agent.DefaultToolCallTimeoutExemptTools

// defaultToolCallTimeoutExemptTools and alwaysExemptWaitTools moved to
// fl1nt/agent; these unexported copies keep the executor's direct map
// lookups unchanged.
var (
	defaultToolCallTimeoutExemptTools = agent.DefaultToolCallTimeoutExemptSet()
	alwaysExemptWaitTools             = agent.AlwaysExemptWaitToolsSet()
)

// --- local capability interface (was types.go's batchInputValidator) ---

// batchInputValidator is the optional ToolExecutor capability the batch
// meta-tool's pre-flight uses: validate a tool input against its declared
// schema without executing anything, mirroring exactly what the tool source's
// Execute will enforce per call. *tools.ToolRegistry implements it; sources
// without schema access (test fakes) simply omit the method and the batch
// pre-flight is skipped fail-open — per-call validation remains the only
// gate, exactly as before the pre-flight existed.
type batchInputValidator interface {
	ValidateInput(name string, input json.RawMessage) error
}

// Compile-time guards that the re-exported values keep their historical
// signatures.
var (
	_ func(context.Context, string, string, json.RawMessage) context.Context = withToolCallID
	_ func(context.Context, io.Writer) context.Context                       = WithDumpWriter
	_ time.Duration                                                          = DefaultToolCallTimeout
)
