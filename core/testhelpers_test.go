package core

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	tools "github.com/v0lka/fl1nt/tools"
)

// mockLLMCaller is a unified mock implementation of agent.LLMCaller for testing.
// It supports multiple configurations:
//   - responses slice: returns responses in order, cycling through callIdx
//   - callFn: custom function for more complex behavior (takes precedence if set)
//   - err: error to return from all calls (if set and callFn is nil)
type mockLLMCaller struct {
	mu sync.Mutex

	// responses to return in order (cycles through callIdx)
	responses []*llm.ChatResponse
	callIdx   int

	// recorded calls for assertions
	calls []llm.ChatRequest

	// optional custom call function (takes precedence over responses)
	callFn func(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error)

	// optional error to return
	err error

	// delay is optional wall-clock latency the Call occupies before answering.
	// A mock measured by the wall clock (serviceCall telemetry, the budget
	// fallback path) must spend measurable time: an instant reply rounds down
	// to 0 on Windows, whose monotonic clock ticks in system-timer steps
	// (~1ms under the runtime's timeBeginPeriod(1), up to 15.6ms when the
	// runtime relaxes it), so any "duration > 0" assertion reads a flat 0.
	// See TestBudgetIngestCallerSkipsFailureAndFallsBack for the precedent.
	delay time.Duration
}

func (m *mockLLMCaller) Call(ctx context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	// Record the call
	m.mu.Lock()
	m.calls = append(m.calls, req)
	delay := m.delay
	m.mu.Unlock()

	// Occupy measurable time before answering (see the delay field comment).
	// Slept outside the mutex so concurrent callers don't serialize on it.
	if delay > 0 {
		time.Sleep(delay)
	}

	// If callFn is set, use it
	if m.callFn != nil {
		return m.callFn(ctx, req)
	}

	// If error is set, return it
	if m.err != nil {
		return nil, m.err
	}

	// Return from responses slice
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.callIdx >= len(m.responses) {
		// Return empty response if we've exhausted responses
		return &llm.ChatResponse{
			Message:    llm.Message{Role: "assistant", Content: ""},
			StopReason: "end_turn",
		}, nil
	}
	resp := m.responses[m.callIdx]
	m.callIdx++
	return resp, nil
}

// lastCall returns the last recorded call request, or empty if none.
//
//nolint:unused // available for test assertions but not currently used
func (m *mockLLMCaller) lastCall() llm.ChatRequest {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.calls) == 0 {
		return llm.ChatRequest{}
	}
	return m.calls[len(m.calls)-1]
}

// mockToolExecutor is a unified mock implementation of agent.ToolExecutor for testing.
type mockToolExecutor struct {
	// results maps tool names to their results
	results map[string]tools.ToolResult

	// calls records all tool names that were called
	calls []string

	// inputs records all inputs that were passed
	inputs []json.RawMessage

	// optional custom execute function (takes precedence if set)
	executeFn func(ctx context.Context, name string, input json.RawMessage) (tools.ToolResult, error)
}

func (m *mockToolExecutor) Execute(ctx context.Context, name string, input json.RawMessage) (tools.ToolResult, error) {
	// Record the call
	m.calls = append(m.calls, name)
	m.inputs = append(m.inputs, input)

	// If executeFn is set, use it
	if m.executeFn != nil {
		return m.executeFn(ctx, name, input)
	}

	// Return from results map
	if result, ok := m.results[name]; ok {
		return result, nil
	}

	// Default response
	return tools.ToolResult{Content: "mock result for " + name}, nil
}

func (m *mockToolExecutor) GetToolSource(name string) string {
	if _, ok := m.results[name]; ok {
		return "mock"
	}
	return "core"
}

func (m *mockToolExecutor) IsToolUntrusted(name string) bool {
	return false
}

func (m *mockToolExecutor) CacheStrategy(_ context.Context, _ string, _ json.RawMessage) tools.CacheMode {
	return tools.CacheModeDefault
}

// mockContextManager is a mock implementation of ContextManager for testing.
type mockContextManager struct {
	// steps records all steps added
	steps []agent.Step

	// strategy set via SetStrategy
	strategy agent.CompactionStrategy

	// configuration flags
	needsCompaction bool
	compactCalled   bool

	// optional prompt content
	systemPrompt   string
	taskDefinition string

	// optional custom BuildPrompt function
	buildPromptFn func() []llm.Message

	// optional custom CheckFill function
	checkFillFn func() agent.FillCheck

	// priorConversation records the prior conversation injected via
	// SetPriorConversation (the core/conductor ConversationAware capability), so tests
	// can assert that the resumed Conductor received the session's dialogue.
	priorConversation []llm.Message
}

// SetPriorConversation implements the core/conductor ConversationAware capability so
// the mock records the prior conversation the Conductor injects (used by
// resume tests to verify the session dialogue survives a resume).
func (m *mockContextManager) SetPriorConversation(msgs []llm.Message) {
	m.priorConversation = append([]llm.Message(nil), msgs...)
}

func (m *mockContextManager) BuildPrompt() []llm.Message {
	if m.buildPromptFn != nil {
		return m.buildPromptFn()
	}

	messages := []llm.Message{}
	if m.systemPrompt != "" {
		messages = append(messages, llm.Message{Role: "system", Content: m.systemPrompt})
	}
	if m.taskDefinition != "" {
		messages = append(messages, llm.Message{Role: "user", Content: m.taskDefinition})
	}
	return messages
}

func (m *mockContextManager) AddStep(step agent.Step) {
	m.steps = append(m.steps, step)
}

func (m *mockContextManager) Compact(ctx context.Context) *agent.CompactionResult {
	m.compactCalled = true
	return nil
}

func (m *mockContextManager) SetTask(task string) {
	m.taskDefinition = task
}

func (m *mockContextManager) SetStrategy(s agent.CompactionStrategy) {
	m.strategy = s
}

func (m *mockContextManager) CheckFill() agent.FillCheck {
	if m.checkFillFn != nil {
		return m.checkFillFn()
	}
	if m.needsCompaction {
		return agent.FillCheck{Percent: 85, Status: "compact", Used: 85000, Max: 100000}
	}
	return agent.FillCheck{Percent: 0, Status: "ok", Used: 0, Max: 100000}
}

func (m *mockContextManager) CorrectTokenCount(apiInputTokens int) {}

func (m *mockContextManager) FillPercent() float64 { return 0 }

func (m *mockContextManager) AvailableTokens() int {
	return 100000 // large default so existing tests aren't affected
}

func (m *mockContextManager) OutputLimit() int {
	return 8192
}

func (m *mockContextManager) VulnerableOutputs() []agent.VulnerableOutput {
	return nil
}

// mockEmitter is a mock implementation of Emitter for testing.
// It tracks all calls for assertion purposes.
type mockEmitter struct {
	assistantChunks []string
	assistantDones  []struct {
		content                   string
		inputTokens, outputTokens int
	}
	planStepStarts    []struct{ stepID, description, summary, model string }
	planStepCompletes []struct {
		stepID   string
		success  bool
		duration time.Duration
		errMsg   string
	}
	planStepPaused []struct {
		stepID   string
		duration time.Duration
		errMsg   string
	}
	stepTodoUpdates []struct {
		stepID string
		items  []agent.TodoItem
	}
	setCurrentStepIDs []string         // records SetCurrentStepID calls for inline-scoping verification
	eventOrder        []string         // records event type names ("plan_step_start", "step_todo_update", ...) in call order
	goalPhases        []map[string]any // records every goal_phase emission (payload) in call order
}

func (m *mockEmitter) Routing(_, _, _ string)                           {}
func (m *mockEmitter) PlanGenerated(_ int, _ []conductor.PlanStepEvent) {}
func (m *mockEmitter) PlanStepStart(stepID, description, summary, model string) {
	m.eventOrder = append(m.eventOrder, "plan_step_start")
	m.planStepStarts = append(m.planStepStarts, struct{ stepID, description, summary, model string }{stepID, description, summary, model})
}
func (m *mockEmitter) PlanStepComplete(stepID string, success bool, duration time.Duration, errMsg string) {
	m.eventOrder = append(m.eventOrder, "plan_step_complete")
	m.planStepCompletes = append(m.planStepCompletes, struct {
		stepID   string
		success  bool
		duration time.Duration
		errMsg   string
	}{stepID, success, duration, errMsg})
}
func (m *mockEmitter) PlanStepPaused(stepID string, duration time.Duration, errMsg string) {
	m.eventOrder = append(m.eventOrder, "plan_step_paused")
	m.planStepPaused = append(m.planStepPaused, struct {
		stepID   string
		duration time.Duration
		errMsg   string
	}{stepID, duration, errMsg})
}
func (m *mockEmitter) StepStart(_ int)                                              {}
func (m *mockEmitter) Thought(_ int, _, _ string)                                   {}
func (m *mockEmitter) ToolCall(_, _ int, _, _, _ string)                            {}
func (m *mockEmitter) ToolResult(_, _, _ int, _ string, _ bool)                     {}
func (m *mockEmitter) StepComplete(_ int, _ time.Duration)                          {}
func (m *mockEmitter) SubAgentLaunch(_, _, _ string)                                {}
func (m *mockEmitter) SubAgentComplete(_ string, _ bool, _ time.Duration, _ string) {}

func (m *mockEmitter) SubAgentPaused(_ string, _ time.Duration)     {}
func (m *mockEmitter) Reflection(_ *conductor.Reflection, _, _ int) {}
func (m *mockEmitter) Retry(_, _ int)                               {}
func (m *mockEmitter) StepRetry(_ string, _, _ int)                 {}
func (m *mockEmitter) AssistantChunk(content string) {
	m.assistantChunks = append(m.assistantChunks, content)
}
func (m *mockEmitter) AssistantDone(content string, inputTokens, outputTokens int) {
	m.assistantDones = append(m.assistantDones, struct {
		content      string
		inputTokens  int
		outputTokens int
	}{content, inputTokens, outputTokens})
}
func (m *mockEmitter) ContextFill(_ float64, _, _ int, _, _ string) {}
func (m *mockEmitter) ContextCompaction(_, _ float64, _ string)     {}
func (m *mockEmitter) Service(_ string)                             {}
func (m *mockEmitter) ServiceWithMeta(_ string, _ map[string]any)   {}
func (m *mockEmitter) GoalStatus(_ map[string]any)                  {}
func (m *mockEmitter) GoalVerdict(_ map[string]any)                 {}
func (m *mockEmitter) GoalProgress(_ map[string]any)                {}
func (m *mockEmitter) GoalPhase(data map[string]any) {
	m.eventOrder = append(m.eventOrder, "goal_phase")
	m.goalPhases = append(m.goalPhases, data)
}
func (m *mockEmitter) E2SState(_ map[string]any) {}

func (m *mockEmitter) ReplanFailed(_ error)                                 {}
func (m *mockEmitter) SkillsActivated(_ []string)                           {}
func (m *mockEmitter) MCPServersActivated(_ []string)                       {}
func (m *mockEmitter) ExecutorDiagnostic(_ int, _ string, _ map[string]any) {}
func (m *mockEmitter) Finishing(_ int, _ string)                            {}
func (m *mockEmitter) StepTodoUpdate(stepID string, items []agent.TodoItem) {
	m.eventOrder = append(m.eventOrder, "step_todo_update")
	m.stepTodoUpdates = append(m.stepTodoUpdates, struct {
		stepID string
		items  []agent.TodoItem
	}{stepID, items})
}
func (m *mockEmitter) MemoryRead(_ int, _ string) {}

func (m *mockEmitter) SetCurrentStepID(id string) {
	m.eventOrder = append(m.eventOrder, "set_current_step_id")
	m.setCurrentStepIDs = append(m.setCurrentStepIDs, id)
}

// ---------------------------------------------------------------------------
// testPersistableBlackboard — a minimal PersistableBlackboard for core tests
// ---------------------------------------------------------------------------

// testPersistableBlackboard wraps a MapBlackboard and records persistence calls.
// Used by orchestrator tests that exercise continuation/restore flows.
type testPersistableBlackboard struct {
	*conductor.MapBlackboard
	taskID string
	store  TaskPersistence

	reactivated bool
	completed   bool
	failed      bool
	paused      bool
}

var _ PersistableBlackboard = (*testPersistableBlackboard)(nil)

func (t *testPersistableBlackboard) SetEmitter(_ Emitter) {}
func (t *testPersistableBlackboard) SetRouting(routing *router.RoutingDecision) {
	if t.store != nil {
		_ = t.store.PersistRouting(t.taskID, routing)
	}
}
func (t *testPersistableBlackboard) Routing() *router.RoutingDecision { return nil }
func (t *testPersistableBlackboard) CompleteTask(attemptCount int) {
	t.completed = true
	if t.store != nil {
		_ = t.store.PersistCompletion(t.taskID, t.GetFinalResult(), attemptCount)
	}
}
func (t *testPersistableBlackboard) FailTask() {
	t.failed = true
	if t.store != nil {
		_ = t.store.PersistFailure(t.taskID)
	}
}
func (t *testPersistableBlackboard) CancelTask() {
	t.failed = true
	if t.store != nil {
		_ = t.store.PersistCancellation(t.taskID)
	}
}
func (t *testPersistableBlackboard) PauseTask() {
	t.paused = true
	if t.store != nil {
		_ = t.store.PersistPause(t.taskID)
	}
}
func (t *testPersistableBlackboard) ReactivateTask() {
	t.reactivated = true
	if t.store != nil {
		_ = t.store.ReactivateTask(t.taskID)
	}
}
func (t *testPersistableBlackboard) TaskID() string { return t.taskID }

// testBlackboardRestoreFunc returns a BlackboardRestoreFunc that creates
// a testPersistableBlackboard from the mock store.
func testBlackboardRestoreFunc() BlackboardRestoreFunc {
	return func(taskID, sessionID string, store TaskPersistence, _ *slog.Logger, opts ...conductor.MapBlackboardOption) (PersistableBlackboard, error) {
		state, err := store.LoadTaskState(taskID)
		if err != nil {
			return nil, fmt.Errorf("failed to load task state: %w", err)
		}
		if state == nil {
			return nil, nil
		}

		mb := conductor.NewMapBlackboard(opts...)
		mb.SetOriginalRequest(state.OriginalRequest)
		if state.Plan != nil {
			mb.SetPlan(state.Plan)
		}
		for stepID, sr := range state.StepResults {
			mb.SetStepResultRaw(stepID, sr)
		}
		for _, r := range state.Reflections {
			mb.AddReflection(r)
		}
		if len(state.Facts) > 0 {
			mb.SetFacts(state.Facts)
		}
		if state.FinalOutput != "" {
			mb.SetFinalResult(state.FinalOutput)
		}

		return &testPersistableBlackboard{
			MapBlackboard: mb,
			taskID:        taskID,
			store:         store,
		}, nil
	}
}
