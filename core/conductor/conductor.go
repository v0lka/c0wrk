package conductor

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	agent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/tools"
)

// ConductorConfig holds the dependencies for a Conductor: a single ReAct loop
// that owns a task end-to-end. This is the engine-level primitive; the host
// application's core layer wraps it with Conductor-specific tools (delegate,
// declare_plan, reflect, cancel_delegation) via context injection before
// calling Run.
type ConductorConfig struct {
	LLM               agent.LLMCaller
	Tools             agent.ToolExecutor
	ToolRegistry      *tools.ToolRegistry
	TokenCounter      llm.TokenCounter
	Model             string
	ModelRegistry     *llm.ModelRegistry
	ContextFactory    ContextManagerFactory
	SystemPrompt      SystemPromptFactory
	MaxSteps          int
	ToolResultBudget  agent.ToolResultBudget
	CircuitBreaker    agent.CircuitBreakerConfig
	HITLHandler       agent.HITLHandler
	ToolCache         *agent.ToolResultCache
	PerToolTruncation map[string]agent.ToolTruncationConfig
	ReasoningEffort   string
	PreWarningPercent int

	// Streaming enables live LLM text streaming on the main-loop Executor:
	// text deltas are forwarded as agent.Events.AssistantChunk as they arrive.
	// Opt-in; the default (false) preserves the non-streaming behavior.
	Streaming bool

	// VerifyOnEdit installs a mechanical verification hook (tests/linter
	// command) on the main-loop Executor: after any response group with a
	// successful write_file/edit_file, the command runs once and its
	// (truncated) output is appended to the observation as a
	// [verify_on_edit] system note. The command must come from user
	// configuration, never from the model. nil disables the hook (default).
	VerifyOnEdit agent.EditVerifyRunner
	// VerifyOnEditMaxOutputChars caps the injected verification output.
	// <= 0 selects agent.DefaultVerifyOnEditCap.
	VerifyOnEditMaxOutputChars int

	// NonCacheableTools lists additional tool names whose results should not be
	// cached. These are consumer-specific meta-tools (e.g. delegate, declare_plan)
	// that extend the executor's built-in defaults. Empty = those defaults only.
	NonCacheableTools []string

	// StopTools lists ordinary tool names that TERMINATE the ReAct loop when
	// they execute successfully (see agent.Executor.SetStopTools). A host can
	// use it to enforce a turn boundary at the executor level: the run ends
	// the moment the listed tool executes successfully, without depending on
	// the model to stop calling tools. A failed call to a stop tool never
	// terminates the run. Empty (default) preserves the previous behavior.
	StopTools []string

	// ConversationHistory holds prior user/assistant exchanges from the
	// session. When non-empty, the Conductor injects it into the
	// ContextManager so the LLM sees the dialogue context leading up to the
	// current message. Without this, a follow-up like "implement variant a"
	// has no referent — the Conductor only sees the current message.
	ConversationHistory []llm.Message

	// ResumeSteps holds pre-existing ReAct steps used to resume an execution
	// from a checkpoint instead of starting fresh. When non-empty, the
	// Conductor seeds the ContextManager (via its StepSeedable capability)
	// and the Executor (via WithResumeSteps) with these steps so the step
	// counter continues from len(steps)+1 and the full trajectory is synced
	// to the TrajectoryStore. Zero-value (nil/empty) is the default
	// fresh-start behavior and is fully backward-compatible.
	//
	// Budget: the resumed steps are counted against the shared MaxSteps
	// budget, not in addition to it. The executor's loop runs until
	// stepNum <= MaxSteps+1, so a meaningful resume needs MaxSteps
	// meaningfully larger than len(ResumeSteps); when len(ResumeSteps) >=
	// MaxSteps the resumed loop has little or no room for new steps (and may
	// immediately hit the step-limit boundary).
	//
	// The ContextManager produced by ContextFactory MUST implement
	// StepSeedable when ResumeSteps is non-empty, otherwise Run fails fast
	// with an error (the steps could not be seeded into the prompt).
	ResumeSteps []agent.Step

	// ContentBlocks carries structured content blocks (text + images) for the
	// task user message. When non-empty, the Conductor calls SetTaskWithBlocks
	// (via the BlockTaskAware capability) instead of SetTask, so the
	// ContextManager emits a Message carrying ContentBlocks — providers give
	// the blocks precedence over the plain Content string. nil or an empty
	// slice preserves the legacy text-only SetTask path (backward compatible).
	ContentBlocks []llm.ContentBlock

	// PendingUserInterjection is a one-shot user message attached to a resume
	// (resume-with-nudge). When non-empty, the Conductor calls
	// SetPendingUserInterjection (via the InterjectionAware capability) so the
	// ContextManager appends it as the FINAL user message after the seeded
	// step history — landing next to the pending tool result in the very next
	// LLM call. BuildPrompt appends it on every call until the executor retires
	// it via ConsumePendingUserInterjection after a successful LLM response, so
	// it survives a reactive-compaction retry without duplicating. Empty is the
	// default no-nudge behavior (backward compatible).
	PendingUserInterjection string

	// PauseChecker, when non-nil, is installed on the Executor via
	// SetPauseChecker. It is invoked at every step boundary (immediately after
	// the context-cancellation check) — and, since the tool-call watchdog, also
	// polled on the toolWatchdogInterval ticker while a tool call is in flight,
	// so a long tool reaches its pause checkpoint without waiting for the next
	// boundary; a true return causes Run to stop cooperatively, returning the
	// trajectory so far together with ErrPaused (which the Conductor maps to
	// ExecutionStatusPaused). The checker must therefore be cheap and
	// idempotent. A nil checker means the loop never pauses on its own (the
	// default, backward-compatible behavior). The host application threads a
	// universal pause signal here so ANY conductor run — normal or specialized —
	// can be paused at a step boundary.
	PauseChecker func(context.Context) bool

	// ToolCallTimeout, when positive, is installed on the Executor via
	// SetToolCallTimeout. It bounds a SINGLE tool call: a tool that does not
	// return within the duration has its wait abandoned and the run returns an
	// error wrapping agent.ErrToolTimeout (naming the tool), so a stuck tool
	// cannot block the ReAct loop indefinitely while pause/cancel stay
	// observable. Zero (the default) disables the bound and is fully
	// backward-compatible. Install agent.DefaultToolCallTimeout (or a smaller
	// value) for the class-wide guarantee.
	ToolCallTimeout time.Duration

	// ToolCallTimeoutExemptTools replaces the executor's set of tool names
	// exempt from the ToolCallTimeout ceiling (installed via
	// agent.Executor.SetToolCallTimeoutExempt). A nil slice keeps the
	// executor's built-in default (see agent.DefaultToolCallTimeoutExemptTools);
	// a non-nil slice — possibly empty — replaces it wholesale, so a host can
	// extend the exemption to its own long-running tools (e.g. MCP-backed
	// tools with no internal timeout that legitimately wait on a slow server).
	// The wait tools are exempt unconditionally and are NOT governed by this
	// slice (agent's alwaysExemptWaitTools): no replacement — not even an
	// empty one — can hand them to the ceiling. It is consumed wherever the
	// ceiling itself applies (the main executor here); a host launcher that
	// builds subagent executors mirrors it via the same setter.
	ToolCallTimeoutExemptTools []string

	// UserMessageSource, when non-nil, is installed on the Executor via
	// SetUserMessageSource. It is invoked at every step boundary (immediately
	// after the pause check and before the LLM call); a non-empty return lands
	// as a {role:user} message in the very next LLM request. The host
	// application threads its live user-message queue here so a message the
	// user sends while a run is already executing is delivered at the next
	// step boundary — without pausing or restarting the run. A nil source
	// disables live injection (the default, backward-compatible behavior).
	UserMessageSource func(context.Context) string

	// CompactOnStart forces one compaction pass immediately after the
	// resume/nudge seeding — before the first LLM call — regardless of the
	// context fill thresholds that normally gate reactive compaction. It
	// exists for manual compaction of a paused task: the host application
	// re-launches the Conductor with ResumeSteps + CompactOnStart so the
	// seeded trajectory is compressed up front. The count applies to the
	// start-of-run pass only: the Executor's threshold-driven reactive
	// compaction may still fire later in the run as usual. Compact is a safe
	// no-op (returns nil) when there is nothing to compact — empty steps or
	// a nil strategy — so no ContextCompaction event fires in that case.
	// false (default) preserves the previous behavior: compaction remains
	// purely threshold-driven inside the Executor loop.
	CompactOnStart bool

	// FinishGuard, when non-nil, is a HOST finish predicate COMPOSED with the
	// Conductor's own pending-async-delegations guard into the ONE guard the
	// Executor sees (SetFinishGuard): the pending-delegations check runs first
	// (its rejection — the pending ids and the join recipe — is unchanged),
	// then this predicate, and the first non-nil error becomes the nudge step
	// the Executor injects before retrying. The composition point exists so a
	// host can add a run-specific finish precondition (the goal verifier's
	// no-verdict gate, ADR-159) without replacing the join guard or racing a
	// second SetFinishGuard call — the Executor holds exactly one guard. nil
	// (default) leaves the guard exactly as before: the join check alone.
	FinishGuard func(ctx context.Context) error
}

// Conductor runs a single Executor.Run that owns a task end-to-end.
// This is the engine-level primitive; the host application adds
// Conductor-specific tools (delegate, declare_plan, reflect,
// cancel_delegation) through context injection before calling Run.
//
// Conductor is safe for concurrent use: SetReasoningEffort may be called from
// one goroutine while Run executes on another. The reasoning-effort field is
// guarded by mu; all other fields are set only at construction time and read
// during a single Run, so they require no additional synchronization.
type Conductor struct {
	cfg ConductorConfig
	mu  sync.RWMutex
}

// NewConductor creates a Conductor from the given config.
func NewConductor(cfg ConductorConfig) *Conductor {
	if cfg.MaxSteps == 0 {
		cfg.MaxSteps = 80
	}
	return &Conductor{cfg: cfg}
}

// SetReasoningEffort updates the reasoning effort for subsequent runs.
// Safe to call concurrently with Run.
func (c *Conductor) SetReasoningEffort(effort string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.ReasoningEffort = effort
}

// SetModel overrides the model whose metadata the Conductor resolves for the
// system prompt and the context window (ConductorConfig.Model). Use it when
// the model serving the calls is chosen (or switched) after construction —
// e.g. a TaskBuilder that switches the router to a dedicated execution model
// before running plan steps: the per-step context budget (window, output
// reserve, tokenizer) must be sized against that execution model, not the
// framework's construction-time default. Safe to call concurrently with Run;
// Run snapshots the value under the same lock.
func (c *Conductor) SetModel(model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cfg.Model = model
}

// Run launches the Conductor: a single Executor.Run that owns the task.
// The caller is responsible for injecting Conductor-specific context values
// (DelegationRegistry, DelegationLauncher, PlanPublisher, ReflectionRunner,
// TrajectoryStore) into ctx before calling Run if those tools are desired.
// The method injects StepOutputStore and FactStore from the blackboard.
//
// compactionStrategy selects the context compaction strategy: "sliding_window",
// "summarization", or "hierarchical". The caller derives this from the
// routing domain and complexity.
//
// events may be nil; a NoopEvents instance is used in that case.
func (c *Conductor) Run(
	ctx context.Context,
	message string,
	bb Blackboard,
	availableTools []tools.ToolDescriptor,
	events agent.Events,
	compactionStrategy string,
) (*ExecutionResult, error) {
	if c.cfg.ContextFactory == nil {
		return nil, errors.New("conductor: context factory not configured")
	}
	if c.cfg.SystemPrompt == nil {
		return nil, errors.New("conductor: system prompt factory not configured")
	}
	if compactionStrategy == "" {
		compactionStrategy = "sliding_window"
	}

	if events == nil {
		events = &agent.NoopEvents{}
	}

	// Resolve model metadata for the system prompt and context window.
	// Resolve always returns usable metadata — the ok flag indicates whether
	// the model was found in a known source, but the fallback (ContextWindow=128000,
	// OutputLimit=4096) is always usable. Using the fallback when ok=false is
	// critical: a zero ContextWindow disables compaction entirely, causing the
	// conversation to grow unbounded until the API rejects it.
	//
	// cfg.Model is snapshotted under the lock because SetModel may update it
	// concurrently with Run.
	c.mu.RLock()
	model := c.cfg.Model
	c.mu.RUnlock()
	var modelMeta llm.ModelMetadata
	if c.cfg.ModelRegistry != nil {
		modelMeta, _ = c.cfg.ModelRegistry.Resolve(ctx, model)
	}
	if modelMeta.ContextWindow == 0 {
		modelMeta.ContextWindow = 128000
		modelMeta.OutputLimit = 4096
		modelMeta.TokenizerType = "approximate"
	}

	systemPrompt := c.cfg.SystemPrompt(ctx, message, modelMeta)

	cm := c.cfg.ContextFactory(systemPrompt, modelMeta, compactionStrategy)
	setTaskOnContextManager(cm, message, c.cfg.ContentBlocks)

	// Inject prior conversation (previous exchanges) so the LLM sees the
	// dialogue context leading up to the current message. The ContextManager
	// must implement ConversationAware — fl1nt's memory.ContextWindow does.
	if len(c.cfg.ConversationHistory) > 0 {
		if pcm, ok := cm.(ConversationAware); ok {
			pcm.SetPriorConversation(c.cfg.ConversationHistory)
		}
	}

	// Resume from a checkpoint: seed both the ContextManager (so the seeded
	// steps appear in BuildPrompt as assistant+tool messages) and the
	// Executor (so the step counter continues from len(steps)+1 and the full
	// trajectory syncs) with a single defensive copy of the resume steps.
	//
	// The copy is made once here rather than at each consumer boundary: it
	// decouples the caller's slice and, because it has cap == len, the first
	// append in either consumer reallocates into a private backing array, so
	// the ContextManager's steps and the Executor's allSteps never alias each
	// other (or the caller) even though they start from the same copy.
	var resume []agent.Step
	if len(c.cfg.ResumeSteps) > 0 {
		sscm, ok := cm.(StepSeedable)
		if !ok {
			// Fail fast: without StepSeedable the seeded steps would not
			// reach BuildPrompt, yet the executor would still continue the
			// step counter from len(steps)+1 — an incoherent resume that is
			// silent and hard to debug. Require the capability explicitly.
			return nil, fmt.Errorf(
				"conductor: ResumeSteps configured (%d steps) but ContextManager %T does not implement StepSeedable; "+
					"the resumed steps could not be seeded into the prompt",
				len(c.cfg.ResumeSteps), cm,
			)
		}
		resume = append([]agent.Step(nil), c.cfg.ResumeSteps...)
		sscm.SeedSteps(resume)
	}

	// Resume-with-nudge: when a pending user interjection is configured, inject
	// it into the ContextManager so BuildPrompt appends it as the final user
	// message after the seeded step history — landing next to the pending tool
	// result in the very next LLM call. The ContextManager consumes it on the
	// first BuildPrompt, so it never duplicates. The InterjectionAware
	// capability is optional; a ContextManager that does not implement it
	// simply ignores the nudge (no fail-fast — unlike ResumeSteps, a dropped
	// nudge degrades gracefully rather than producing an incoherent resume).
	if c.cfg.PendingUserInterjection != "" {
		if icm, ok := cm.(InterjectionAware); ok {
			icm.SetPendingUserInterjection(c.cfg.PendingUserInterjection)
		}
	}

	// Compact-on-start: force one compaction pass right after the
	// resume/nudge seeding and before the first LLM call, regardless of fill
	// thresholds (manual compaction of a paused task resumed via
	// ResumeSteps). Compact is a safe no-op returning nil when there is
	// nothing to compact — empty steps or a nil strategy — so the event only
	// fires when compaction actually occurred.
	if c.cfg.CompactOnStart {
		if result := cm.Compact(ctx); result != nil {
			events.ContextCompaction(result.BeforePercent, result.AfterPercent, "")
		}
	}

	// Build the executor caller: wire context tracker correction if the
	// context manager exposes one (TrackerProvider) and the caller supports
	// tracker injection (llm.TrackerInjector — e.g. *llm.TrackingCaller).
	caller := c.cfg.LLM
	if ctm, ok := cm.(TrackerProvider); ok {
		if ti, ok2 := caller.(llm.TrackerInjector); ok2 {
			caller = ti.WithContextTracker(ctm.ContextTracker())
		}
	}

	// The finish-join guard is implemented via a FinishGuard callback on the
	// Executor (see SetFinishGuard below) rather than wrapping the tool
	// executor, because finish is handled inline by the executor and never
	// reaches tools.Execute(). The callback checks for pending async
	// delegations and rejects finish with a nudge when any are still running.
	execOpts := []agent.Option{
		agent.WithTokenCounter(c.cfg.TokenCounter),
		agent.WithEvents(events),
		agent.WithToolResultBudget(c.cfg.ToolResultBudget),
		agent.WithCircuitBreaker(c.cfg.CircuitBreaker),
		agent.WithHITL(c.cfg.HITLHandler),
	}
	// Seed the executor's run state with the resumed steps so the step
	// counter continues from len(steps)+1 and the full trajectory syncs to
	// the TrajectoryStore. Pairs with the ContextManager seeding above; both
	// consume the same defensive copy held in `resume`.
	if len(c.cfg.ResumeSteps) > 0 {
		execOpts = append(execOpts, agent.WithResumeSteps(resume))
	}
	executor := agent.NewExecutor(
		caller,
		c.cfg.Tools,
		c.cfg.MaxSteps,
		execOpts...,
	)
	// Read reasoning effort under the read lock so a concurrent
	// SetReasoningEffort call cannot race with this snapshot.
	c.mu.RLock()
	effort := c.cfg.ReasoningEffort
	c.mu.RUnlock()
	if effort != "" {
		executor.SetReasoningEffort(effort)
	}
	if c.cfg.ToolCache != nil {
		executor.SetToolCache(c.cfg.ToolCache)
	}
	if c.cfg.PerToolTruncation != nil {
		executor.SetPerToolTruncation(c.cfg.PerToolTruncation)
	}
	if c.cfg.PreWarningPercent > 0 {
		executor.SetPreWarningPercent(c.cfg.PreWarningPercent)
	}
	if c.cfg.Streaming {
		executor.SetStreaming(true)
	}
	if c.cfg.VerifyOnEdit != nil {
		executor.SetVerifyOnEdit(c.cfg.VerifyOnEdit, c.cfg.VerifyOnEditMaxOutputChars)
	}
	if len(c.cfg.NonCacheableTools) > 0 {
		executor.AddNonCacheableTools(c.cfg.NonCacheableTools...)
	}
	// Stop-tool terminator: a successful call to any listed tool ends the run
	// (see ConductorConfig.StopTools). Installed when StopTools is non-empty so
	// a host can model a turn boundary at the executor level.
	if len(c.cfg.StopTools) > 0 {
		executor.SetStopTools(c.cfg.StopTools...)
	}

	// Cooperative pause signal: install the checker on the executor so Run
	// polls it at every step boundary. A true return stops the loop with
	// ErrPaused (mapped to ExecutionStatusPaused below). Nil (default) leaves
	// the loop non-pausing and is fully backward-compatible.
	if c.cfg.PauseChecker != nil {
		executor.SetPauseChecker(c.cfg.PauseChecker)
	}

	// Per-tool-call watchdog ceiling: bound a single tool call so a stuck tool
	// cannot block the loop indefinitely. Installed unconditionally (a zero
	// value clears/disables it), mirroring how a nil PauseChecker leaves the
	// loop non-pausing. See ConductorConfig.ToolCallTimeout.
	executor.SetToolCallTimeout(c.cfg.ToolCallTimeout)

	// Exemption set for the ceiling above. A nil slice keeps the executor's
	// built-in default exempt set; a non-nil slice replaces it wholesale (see
	// ConductorConfig.ToolCallTimeoutExemptTools).
	if c.cfg.ToolCallTimeoutExemptTools != nil {
		executor.SetToolCallTimeoutExempt(c.cfg.ToolCallTimeoutExemptTools...)
	}

	// Live user message source: install it on the executor so Run polls it at
	// every step boundary (right after the pause check). A non-empty return
	// is appended to the trajectory and the ContextManager as a nudge-only
	// step, landing as a {role:user} message in the very next LLM request.
	// Nil (default) disables live injection and is fully backward-compatible.
	if c.cfg.UserMessageSource != nil {
		executor.SetUserMessageSource(c.cfg.UserMessageSource)
	}

	// Finish-join guard: reject finish when pending async delegations exist,
	// preventing the Conductor from abandoning background work silently. The
	// host's FinishGuard predicate (ConductorConfig.FinishGuard) is composed
	// into the same guard — see composeFinishGuard.
	executor.SetFinishGuard(composeFinishGuard(c.cfg.FinishGuard))

	// Inject step output store + fact store + attachment store + final result
	// store so tools (read_step_output, read_final_result, store_fact,
	// search_facts, read_attachment) can access the blackboard. The final
	// result store exposes the prior task's outcome to a continuation agent
	// when the conversation history alone is insufficient (e.g. after a
	// restart, or when the result was too large to inject verbatim).
	ctx = agent.WithStepOutputStore(ctx, NewStepOutputStore(bb))
	ctx = agent.WithFactStore(ctx, NewFactStore(bb))
	ctx = agent.WithAttachmentStore(ctx, NewAttachmentStore(bb))
	ctx = agent.WithFinalResultStore(ctx, NewFinalResultStore(bb))

	// Attach the task description so context-aware tools — most importantly the
	// tool judge, which reads it via tools.TaskContextFrom — can see the actual
	// task rather than an empty string. RunSubAgent sets this for subagents;
	// the main Conductor path must do the same or the strict judge emits
	// "no stated task context" verdicts even when a task is present.
	ctx = tools.WithTaskContext(ctx, message)

	result, err := executor.Run(ctx, availableTools, cm)
	status := ExecutionStatusSuccess
	switch {
	case err != nil && errors.Is(err, agent.ErrPaused):
		status = ExecutionStatusPaused
	case err != nil && (errors.Is(err, context.Canceled) || ctx.Err() != nil):
		status = ExecutionStatusCancelled
	case err != nil:
		status = ExecutionStatusFailed
	case result == nil || !result.Finished:
		status = ExecutionStatusPartial
	}

	output := ""
	var steps []agent.Step
	summary := ""
	if result != nil {
		output = result.Output
		steps = result.Steps
		// Preserve the model's own final text when the run ended on a
		// host-designated stop tool; Output alone is then only the tool's short
		// confirmation (see agent.ExecutorResult.Summary).
		summary = result.Summary
	}
	// A paused run is a recoverable checkpoint, not a failure: leave Output
	// empty rather than surfacing the raw ErrPaused sentinel string
	// ("executor paused at step boundary"), which reads as an error. The
	// resumable trajectory is returned in ExecutionResult.Steps so a single-shot
	// caller (Conductor.Run / Framework.Execute) can resume via ResumeSteps;
	// hosts that inject a TrajectoryStore additionally keep it on the
	// blackboard. Callers detect pause via Status == ExecutionStatusPaused /
	// errors.Is(err, agent.ErrPaused).
	if err != nil && output == "" && status != ExecutionStatusPaused {
		output = err.Error()
	}

	// If a DelegationRegistry is in context, note any pending async
	// delegations that were not cancelled or completed.
	if reg := delegationRegistryFromContext(ctx); reg != nil {
		if pending := reg.ListPending(); len(pending) > 0 && err == nil {
			output += fmt.Sprintf("\n\n[Note: %d async delegation(s) still pending: %s]", len(pending), strings.Join(pending, ", "))
		}
	}

	return &ExecutionResult{
		Output:      output,
		Summary:     summary,
		Steps:       steps,
		Blackboard:  bb,
		Status:      status,
		Reflections: bb.GetReflections(),
	}, err
}

// Cleanup releases resources held by the conductor. Currently a no-op;
// per-step dump cleanup is owned by the session layer.
func (c *Conductor) Cleanup() {}

// --- Minimal DelegationRegistry interface for finish-join ---
//
// The Conductor needs to check for pending async delegations to implement
// the finish-join guard. Rather than importing a full DelegationRegistry
// (which would create a circular dependency), the conductor package declares
// a minimal interface that the host application's registry satisfies
// structurally.

// PendingDelegations is implemented by the host application's delegation
// registry. The Conductor uses it to check for pending async delegations.
// Implementations MUST be safe for concurrent use: the finish guard and the
// post-run note call ListPending while background delegates may be mutating
// the registry.
type PendingDelegations interface {
	ListPending() []string
}

type delegationRegistryContextKey struct{}

// WithDelegationRegistry injects a PendingDelegations into the context.
// The host application calls this before Conductor.Run.
func WithDelegationRegistry(ctx context.Context, reg PendingDelegations) context.Context {
	return context.WithValue(ctx, delegationRegistryContextKey{}, reg)
}

func delegationRegistryFromContext(ctx context.Context) PendingDelegations {
	if v, ok := ctx.Value(delegationRegistryContextKey{}).(PendingDelegations); ok {
		return v
	}
	return nil
}

// pendingDelegationsGuardError renders the finish-join guard's rejection for
// the pending async delegation ids. It is the model-facing recovery recipe:
// the wait tools, when exposed, are the primary join path; otherwise use
// read_step_output to check for completion. cancel_delegation is the explicit
// opt-out. Kept as a function so the recipe is unit-testable without running
// a conductor.
func pendingDelegationsGuardError(pending []string) error {
	return fmt.Errorf("you have %d pending async delegation(s): %s. If your toolset includes them, use wait_for_all(delegates=[...]) or wait_for_one(delegate_id) to wait for completion (they return the results inline). Otherwise use read_step_output to check for and collect completed results before calling finish. Call cancel_delegation for each if you no longer need them", len(pending), strings.Join(pending, ", "))
}

// composeFinishGuard builds the ONE finish guard the Executor sees: the
// Conductor's pending-async-delegations predicate first, then the host's
// predicate (ConductorConfig.FinishGuard, possibly nil). The order is
// deliberate — while delegations are in flight the join recipe is the
// actionable nudge; the host's precondition is consulted only once nothing
// is pending, so a host predicate never has to know about the registry. The
// first non-nil error is the nudge. Kept as a function so the composition is
// unit-testable without running a conductor.
func composeFinishGuard(host func(ctx context.Context) error) func(ctx context.Context) error {
	return func(ctx context.Context) error {
		if reg := delegationRegistryFromContext(ctx); reg != nil {
			if pending := reg.ListPending(); len(pending) > 0 {
				return pendingDelegationsGuardError(pending)
			}
		}
		if host != nil {
			return host(ctx)
		}
		return nil
	}
}

// setTaskOnContextManager sets the task on a ContextManager, preferring the
// BlockTaskAware capability (structured content blocks) when blocks are
// configured, and falling back to the TaskAware capability (plain text)
// otherwise. Both capabilities are optional; a ContextManager implementing
// neither is silently skipped (the task is then carried only via the system
// prompt).
func setTaskOnContextManager(cm agent.ContextManager, message string, blocks []llm.ContentBlock) {
	if len(blocks) > 0 {
		if bcm, ok := cm.(BlockTaskAware); ok {
			bcm.SetTaskWithBlocks(message, blocks)
			return
		}
	}
	if ccm, ok := cm.(TaskAware); ok {
		ccm.SetTask(message)
	}
}
