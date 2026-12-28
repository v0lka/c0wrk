package session

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/goal"
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/c0wrk/core/router"
	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/memory"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// scriptedLLM returns scripted responses in order, then repeats the last one
// forever. Repeating handles multi-call scenarios (e.g. a checklist-gate nudge
// that re-invokes the executor) without exhausting the script. Every request is
// recorded so tests can assert on the messages that reached the LLM.
type scriptedLLM struct {
	mu       sync.Mutex
	scripted []*llm.ChatResponse
	calls    []llm.ChatRequest
	idx      int
}

func (s *scriptedLLM) Call(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, req)
	if len(s.scripted) == 0 {
		return nil, errors.New("scriptedLLM: no responses configured")
	}
	if s.idx < len(s.scripted) {
		resp := s.scripted[s.idx]
		s.idx++
		return resp, nil
	}
	// Repeat the last response forever.
	return s.scripted[len(s.scripted)-1], nil
}

func (s *scriptedLLM) Calls() []llm.ChatRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]llm.ChatRequest, len(s.calls))
	copy(out, s.calls)
	return out
}

// routingJSONResponse builds a router classification response.
func routingJSONResponse(domain string, complexity int) *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role:    "assistant",
			Content: `{"domain":"` + domain + `","complexity":` + strconv.Itoa(complexity) + `}`,
		},
		StopReason: "end_turn",
	}
}

// finishResponse builds an executor response that calls the finish tool with the
// given answer (the Conductor extracts answer as the task output).
func finishResponse(answer string) *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role:      "assistant",
			Content:   "Task completed",
			ToolCalls: []llm.ToolCall{{ID: "c1", Name: "finish", Input: json.RawMessage(`{"answer": "` + answer + `"}`)}},
		},
		StopReason: "tool_use",
	}
}

// capturingFunctionalFactory wraps functionalOrchestratorFactory and stores the
// created *core.Orchestrator in *out so a test can inspect its state (e.g.
// ConversationHistory) after execution.
func capturingFunctionalFactory(caller agent.LLMCaller, out **core.Orchestrator) OrchestratorFactory {
	inner := functionalOrchestratorFactory(caller)
	return func(emitter core.Emitter, logger *slog.Logger, workspacePath string, _ string, bbFactory core.BlackboardFactory, dumpWriter io.Writer, tracker *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		orch, err := inner(emitter, logger, workspacePath, "", bbFactory, dumpWriter, tracker)
		if err == nil && out != nil {
			*out = orch
		}
		return orch, err
	}
}

// routingFunctionalFactory builds a real orchestrator WITH a router (unlike
// functionalOrchestratorFactory), so the normal HandleMessage route → plan →
// execute path can run end-to-end in tests. The same caller backs the router
// and the executor.
func routingFunctionalFactory(caller agent.LLMCaller) OrchestratorFactory {
	return func(emitter core.Emitter, _ *slog.Logger, _ string, _ string, bbFactory core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		registry := sdktools.NewToolRegistry()
		cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) core.ContextManager {
			cw := memory.NewContextWindow(memory.ContextWindowConfig{
				SystemPrompt: systemPrompt,
				ModelMeta:    llm.ModelMetadata{ContextWindow: 128000, OutputLimit: 4096},
			})
			return core.NewCoreContextManager(cw)
		}
		rtr := router.New(caller, router.Config{
			SystemPrompt:  prompts.RouterSystem,
			HistoryWindow: 5,
		})
		return core.NewOrchestrator(core.OrchestratorConfig{}, core.OrchestratorDeps{
			LLM:            caller,
			Router:         rtr,
			BBFactory:      bbFactory,
			ToolExec:       registry,
			ToolRegistry:   registry,
			TokenCounter:   llm.NewSimpleTokenCounter(),
			ContextFactory: cf,
			Emitter:        emitter,
			CircuitBreaker: agent.CircuitBreakerConfig{RepeatNudgeThreshold: 3, RepeatAbortThreshold: 4},
		}), nil
	}
}

// lastMessage returns the last message in a request, or the zero value.
func lastMessage(msgs []llm.Message) llm.Message {
	if len(msgs) == 0 {
		return llm.Message{}
	}
	return msgs[len(msgs)-1]
}

// containsSubstr reports whether any message content contains substr.
func containsSubstr(msgs []llm.Message, substr string) bool {
	for _, m := range msgs {
		if strings.Contains(m.Content, substr) {
			return true
		}
	}
	return false
}

// TestSendMessage_UnfinishedTask_ContinuesCycle verifies that sending a message
// to a session with an UNFINISHED (interrupted) task continues the ReAct cycle:
// the prior trajectory is seeded into the LLM context and the new message is
// appended as a final user-nudge turn. No routing occurs and no new task is
// created (the task ID is preserved).
func TestSendMessage_UnfinishedTask_ContinuesCycle(t *testing.T) {
	const (
		nudge          = "now implement the second feature"
		finishAnswer   = "resumed-and-finished"
		unfinishedTask = "task-unfinished-1"
	)

	// Two prior ReAct steps persisted as the trajectory.
	trajSteps := []agent.Step{
		{Thought: "step one", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR-1"},
		{Thought: "step two", Action: llm.ToolCall{ID: "pc2", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR-2"},
	}
	trajJSON, _ := json.Marshal(trajSteps)

	store := &resumeTaskStore{
		task: &TaskRecord{
			ID: unfinishedTask, SessionID: "ignored", OriginalRequest: "long running task",
			Status: "in_progress",
		},
		trajectory: trajJSON,
	}

	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		finishResponse(finishAnswer),
	}}
	var orch *core.Orchestrator
	eventChan := make(chan Event, 100)
	mgr := NewManager(capturingFunctionalFactory(caller, &orch), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	// The user message must appear in the UI (message_received) regardless of path.
	if err := mgr.SendMessage(context.Background(), info.ID, nudge, nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	// message_received should fire so the UI shows the user message. This is
	// the INTERRUPTED-task continuation (task status in_progress, not paused):
	// it is classified SendFresh — the persisted row gets no is_nudge stamp
	// (mergeIsNudgeMetadata fires only on non-fresh classifications) and the
	// frontend's optimistic card is unmarked in this flow, so the event flag
	// must stay absent to agree with both.
	received := waitForReceived(t, eventChan)
	if received.IsNudge {
		t.Error("echo is_nudge = true, want absent: an interrupted-task continuation is classified SendFresh (only the paused-status resume takes the SendNudgeResume branch)")
	}

	complete, ok := waitForEvent(eventChan, "task_complete", 5*time.Second)
	if !ok {
		t.Fatal("timeout waiting for task_complete event")
	}
	data, ok := complete.Data.(TaskCompleteData)
	if !ok {
		t.Fatalf("expected TaskCompleteData, got %T", complete.Data)
	}
	if !data.Success {
		t.Errorf("expected successful completion, got completion=%q output=%q", data.Completion, data.Output)
	}
	if data.Output != finishAnswer {
		t.Errorf("expected output %q, got %q", finishAnswer, data.Output)
	}

	calls := caller.Calls()
	if len(calls) == 0 {
		t.Fatal("expected at least one LLM call")
	}

	// The FIRST LLM call is the resumed executor (no router is configured, and
	// Resume never routes). It must contain the seeded trajectory and end with
	// the user nudge.
	execMsgs := calls[0].Messages

	// Trajectory observations must be present (proves the resume path seeded it;
	// a fresh routed task would have none).
	if !containsSubstr(execMsgs, "PRIOR-1") || !containsSubstr(execMsgs, "PRIOR-2") {
		t.Errorf("expected seeded trajectory observations PRIOR-1/PRIOR-2 in executor context, messages=%v", execMsgs)
	}

	// No routing call should have occurred.
	for i, c := range calls {
		if containsSubstr(c.Messages, "Classify this request:") {
			t.Errorf("call %d is a routing call — resume path must NOT route", i)
		}
	}

	// The user nudge must appear as a user-turn AFTER the prior trajectory.
	last := lastMessage(execMsgs)
	if last.Role != "user" || last.Content != nudge {
		t.Errorf("expected last executor message to be the user nudge {user %q}, got {role=%s content=%q}", nudge, last.Role, last.Content)
	}
	// Locate the nudge and the last prior observation; nudge must come after.
	nudgeIdx := -1
	priorIdx := -1
	for i, m := range execMsgs {
		if m.Role == "tool" && strings.Contains(m.Content, "PRIOR-2") {
			priorIdx = i
		}
		if m.Role == "user" && m.Content == nudge {
			nudgeIdx = i
		}
	}
	if nudgeIdx < 0 {
		t.Fatalf("user nudge not found in executor context")
	}
	if priorIdx < 0 || nudgeIdx < priorIdx {
		t.Errorf("expected nudge (idx %d) AFTER prior trajectory observation PRIOR-2 (idx %d)", nudgeIdx, priorIdx)
	}

	// No new task: the task ID must be preserved (the same unfinished task).
	sess, _ := mgr.GetSession(info.ID)
	if sess == nil {
		t.Fatal("session not found after completion")
	}
	sess.mu.Lock()
	gotTaskID := sess.lastCompletedTaskID
	sess.mu.Unlock()
	if gotTaskID != unfinishedTask {
		t.Errorf("expected preserved task ID %q (no new task), got %q", unfinishedTask, gotTaskID)
	}

	// Conversation history must NOT be duplicated: the nudge is a continuation,
	// recorded only in the trajectory, not as a flat conversation-history user
	// turn (recordResumeOutcome appends the assistant side only).
	if orch != nil {
		for i, m := range orch.ConversationHistory() {
			if m.Role == "user" && m.Content == nudge {
				t.Errorf("conversation history must not contain the nudge as a user turn (found at idx %d) — resume records assistant-side only", i)
			}
		}
	}
}

// TestSendMessage_PausedTask_NudgeResumeEchoCarriesIsNudge drives the true
// paused-status nudge-resume branch (hasPausedUnfinishedTask → SendNudgeResume,
// distinct from the interrupted-task continuation above, which is SendFresh):
// the message_received echo must carry is_nudge so surfaces without an
// optimistic copy render the Nudge badge immediately — the same stamp the
// persisted row receives (mergeIsNudgeMetadata fires on every non-fresh
// classification).
func TestSendMessage_PausedTask_NudgeResumeEchoCarriesIsNudge(t *testing.T) {
	const (
		nudge  = "continue from the checkpoint"
		taskID = "task-paused-nudge-echo"
	)

	store := &resumeTaskStore{
		task: &TaskRecord{
			ID: taskID, SessionID: "ignored", OriginalRequest: "long running task",
			Status: "paused",
		},
		trajectory: func() json.RawMessage {
			trajSteps := []agent.Step{
				{Thought: "step one", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR-1"},
			}
			out, _ := json.Marshal(trajSteps)
			return out
		}(),
	}

	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		finishResponse("resumed-and-finished"),
	}}
	var orch *core.Orchestrator
	eventChan := make(chan Event, 100)
	mgr := NewManager(capturingFunctionalFactory(caller, &orch), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)

	info, err := mgr.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()
	mgr.SetTaskStore(store)

	classification, err := mgr.SendMessageClassified(context.Background(), info.ID, nudge, nil, nil, nil, "", "", false, "", false, false)
	if err != nil {
		t.Fatalf("SendMessageClassified failed: %v", err)
	}
	if classification != SendNudgeResume {
		t.Fatalf("classification = %v, want SendNudgeResume for a send into a paused task", classification)
	}

	received := waitForReceived(t, eventChan)
	if received.Text != nudge {
		t.Errorf("echo text = %q, want the nudge %q", received.Text, nudge)
	}
	if !received.IsNudge {
		t.Error("echo is_nudge absent, want true on a SendNudgeResume send (the event flag must agree with the persisted row's stamp)")
	}

	if _, ok := waitForEvent(eventChan, "task_complete", 5*time.Second); !ok {
		t.Fatal("timeout waiting for task_complete event")
	}
}

// TestSendMessage_IdleSession_StartsNewTaskWithRouting verifies that sending a
// message to a session with NO unfinished task runs the normal flow as before:
// routing happens and a new task is executed. This is the no-regression guard
// for the resume branch.
func TestSendMessage_IdleSession_StartsNewTaskWithRouting(t *testing.T) {
	const userMsg = "hello world"

	// Task store reports NO unfinished task → resume path is skipped.
	store := &resumeTaskStore{task: nil}

	// Scripted responses: router classification, then a finish.
	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		routingJSONResponse("general", 1),
		finishResponse("done-fresh"),
	}}
	eventChan := make(chan Event, 100)
	mgr := NewManager(routingFunctionalFactory(caller), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown) // stop the manager before its temp dirs are removed
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	if err := mgr.SendMessage(context.Background(), info.ID, userMsg, nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	if _, ok := waitForEvent(eventChan, "message_received", 2*time.Second); !ok {
		t.Fatal("timeout waiting for message_received event")
	}
	if _, ok := waitForEvent(eventChan, "task_complete", 5*time.Second); !ok {
		t.Fatal("timeout waiting for task_complete event")
	}

	calls := caller.Calls()
	if len(calls) < 2 {
		t.Fatalf("expected at least 2 LLM calls (router + executor) for a fresh routed task, got %d", len(calls))
	}
	// The first call must be the router — proving routing happened (criterion 3).
	if !containsSubstr(calls[0].Messages, "Classify this request: "+userMsg) {
		t.Errorf("expected first call to be the router classifying the message, got messages=%v", calls[0].Messages)
	}
}

// TestTryContinueInterruptedTask_NoTaskStore_ReturnsFalse verifies the resume
// branch is a no-op when no task store is configured (the common non-persistent
// case): it returns false so the normal HandleMessage flow runs unchanged.
func TestTryContinueInterruptedTask_NoTaskStore_ReturnsFalse(t *testing.T) {
	manager, _, _ := testManager(t)
	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sess, _ := manager.GetSession(info.ID)

	// No SetTaskStore → m.taskStore is nil.
	if manager.tryContinueInterruptedTask(context.Background(), info.ID, sess, "anything", "", "", nil) {
		t.Error("expected false when no task store is configured")
	}
}

// TestTryContinueInterruptedTask_NoUnfinishedTask_ReturnsFalse verifies the
// resume branch is skipped (and does NOT load the trajectory) when the store
// reports no unfinished task.
func TestTryContinueInterruptedTask_NoUnfinishedTask_ReturnsFalse(t *testing.T) {
	manager, _, _ := testManager(t)
	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sess, _ := manager.GetSession(info.ID)

	store := &resumeTaskStore{task: nil} // no unfinished task
	manager.SetTaskStore(store)

	if manager.tryContinueInterruptedTask(context.Background(), info.ID, sess, "anything", "", "", nil) {
		t.Error("expected false when there is no unfinished task")
	}
	store.mu.Lock()
	loads := store.loadTrajCalls
	store.mu.Unlock()
	if loads != 0 {
		t.Errorf("expected LoadTrajectory NOT to be called when there is no unfinished task, got %d calls", loads)
	}
}

// TestTryContinueInterruptedTask_NoRouter ensures the helper does not reference
// the orchestrator's router before confirming an unfinished task exists (the
// idle path must work even with a nil-router orchestrator from testManager).
// This is covered by NoUnfinishedTask_ReturnsFalse above; kept as an explicit
// guard that the early return happens before any orchestrator interaction.
func TestTryContinueInterruptedTask_SkipsOrchestratorWhenIdle(t *testing.T) {
	manager, _, _ := testManager(t)
	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	sess, _ := manager.GetSession(info.ID)
	// testManager builds a nil orchestrator; the helper must return false
	// without dereferencing it when there is no unfinished task.
	manager.SetTaskStore(&resumeTaskStore{task: nil})
	if manager.tryContinueInterruptedTask(context.Background(), info.ID, sess, "msg", "", "", nil) {
		t.Error("expected false (idle) and no orchestrator interaction")
	}
}

// recordingScriptedLLM wraps scriptedLLM and implements SetReasoningEffort so
// the resume path's ApplyRequestOverrides (which propagates reasoning effort
// to the LLM via a type assertion) can be observed end-to-end.
type recordingScriptedLLM struct {
	*scriptedLLM
	mu              sync.Mutex
	reasoningEffort string
}

func (r *recordingScriptedLLM) SetReasoningEffort(effort string) {
	r.mu.Lock()
	r.reasoningEffort = effort
	r.mu.Unlock()
}

func (r *recordingScriptedLLM) ReasoningEffort() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reasoningEffort
}

// attachmentsTrackingResumeStore wraps resumeTaskStore and records
// SaveAttachments calls so a test can assert pending attachments were flushed
// into the restored blackboard (AddAttachment persists the full list via the
// adapter → SaveAttachments).
type attachmentsTrackingResumeStore struct {
	*resumeTaskStore
	mu           sync.Mutex
	saveAttCalls int
	lastAttData  json.RawMessage
}

func (a *attachmentsTrackingResumeStore) SaveAttachments(_ context.Context, _ string, data json.RawMessage) error {
	a.mu.Lock()
	a.saveAttCalls++
	a.lastAttData = data
	a.mu.Unlock()
	return nil
}

// overrideFunctionalFactory builds a real *core.Orchestrator wired with a mock
// LLM, a real ContextWindow, and — critically — a ModelSwitcher (an *llm.Router)
// so the resume path's ApplyRequestOverrides can switch the active model
// end-to-end. The Orchestrator's Router field (the message classifier) is
// intentionally left nil: the resume path never routes, so the classifier is
// not needed (and a nil Router is safe because routeOrContinue/routeAndActivate
// Skills are never reached on this path).
func overrideFunctionalFactory(caller agent.LLMCaller, switcher *llm.Router) OrchestratorFactory {
	return func(emitter core.Emitter, _ *slog.Logger, _ string, _ string, _ core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		registry := sdktools.NewToolRegistry()
		cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) core.ContextManager {
			cw := memory.NewContextWindow(memory.ContextWindowConfig{
				SystemPrompt: systemPrompt,
				ModelMeta:    llm.ModelMetadata{ContextWindow: 128000, OutputLimit: 4096},
			})
			return core.NewCoreContextManager(cw)
		}
		return core.NewOrchestrator(core.OrchestratorConfig{Model: "resume-default"}, core.OrchestratorDeps{
			LLM:            caller,
			ModelSwitcher:  switcher,
			ToolExec:       registry,
			ToolRegistry:   registry,
			TokenCounter:   llm.NewSimpleTokenCounter(),
			ContextFactory: cf,
			Emitter:        emitter,
			CircuitBreaker: agent.CircuitBreakerConfig{RepeatNudgeThreshold: 3, RepeatAbortThreshold: 4},
		}), nil
	}
}

// TestSendMessage_ResumePath_AppliesOverridesAndFlushesAttachments verifies the
// session manager's tryContinueInterruptedTask resume path applies the
// per-request model + reasoning overrides and flushes pending attachments into
// the restored blackboard. Because this path bypasses HandleMessage (whose step
// 0 would otherwise apply the overrides and whose setupBlackboard would flush
// attachments), both must be wired explicitly in tryContinueInterruptedTask.
//
// Setup: an interrupted task with a persisted trajectory, a pending attachment
// staged on the session, and a SendMessage that BOTH continues the task AND
// requests a model + reasoning-effort override.
//
// Asserts:
//  1. Model override applied — the model switcher's ActiveModel() flips from
//     the default to the override.
//  2. Reasoning-effort override applied — the LLM's SetReasoningEffort was
//     called with the override value.
//  3. Pending attachments flushed into the restored blackboard — SaveAttachments
//     was called with the staged attachment's marker content.
//  4. Pending attachments cleared on the session — attachments_changed event
//     fired and session.pendingAttachments is empty after the send.
//
// On the OLD code (overrides/attachments applied only inside HandleMessage,
// which the resume path bypasses), assertions 1, 2, and 3 fail.
func TestSendMessage_ResumePath_AppliesOverridesAndFlushesAttachments(t *testing.T) {
	const (
		nudge          = "resume with the new settings"
		finishAnswer   = "resumed-with-overrides"
		unfinishedTask = "task-resume-overrides-1"
		attMarker      = "RESUME-ATTACHMENT-MARKER-5e8c"
		attName        = "resumed-spec.md"
		// ProviderEntry.Models lists BARE model names; ActiveModel() reports the
		// composite "provider/bare-model" ID, so override assertions compare
		// against the composite IDs derived below.
		bareDefault  = "resume-default"
		bareOverride = "resume-override"
		providerName = "test"
		reasoning    = "high"
	)

	// A single prior ReAct step persisted as the trajectory.
	trajSteps := []agent.Step{
		{Thought: "step one", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR-1"},
	}
	trajJSON, _ := json.Marshal(trajSteps)

	store := &attachmentsTrackingResumeStore{
		resumeTaskStore: &resumeTaskStore{
			task: &TaskRecord{
				ID: unfinishedTask, SessionID: "ignored", OriginalRequest: "long running task",
				Status: "in_progress",
			},
			trajectory: trajJSON,
		},
	}

	// Model switcher with two models so SetModel has a target.
	switcher, err := llm.NewRouter(context.Background(), llm.RouterConfig{
		Providers: []llm.ProviderEntry{
			{Name: providerName, ProviderType: "openai", BaseURL: "http://localhost:9999", Models: []string{bareDefault, bareOverride}},
		},
		MaxRetries:     1,
		InitialBackoff: 10 * time.Millisecond,
		MaxBackoff:     100 * time.Millisecond,
	}, nil)
	if err != nil {
		t.Fatalf("build llm router: %v", err)
	}
	// NewRouter selects the first provider's first model as the active model by
	// default, so ActiveModel() starts at CompositeModelID(provider, bareDefault).
	// SendMessage's resume path overrides it to bareOverride via SetModel.
	defaultModel := llm.CompositeModelID(providerName, bareDefault)
	overrideModel := llm.CompositeModelID(providerName, bareOverride)

	caller := &recordingScriptedLLM{scriptedLLM: &scriptedLLM{scripted: []*llm.ChatResponse{
		finishResponse(finishAnswer),
	}}}
	// A recorder goroutine buffers ALL events into a slice (sync.Mutex-guarded)
	// so assertions can scan the full sequence without being consumed by
	// waitForEvent (which drains events up to its target).
	var (
		allEventsMu eventMutex
		allEvents   []Event
	)
	eventChan := make(chan Event, 100)
	go func() {
		for e := range eventChan {
			allEventsMu.Lock()
			allEvents = append(allEvents, e)
			allEventsMu.Unlock()
		}
	}()
	mgr := NewManager(overrideFunctionalFactory(caller, switcher), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	// Stage a pending attachment directly on the session (mirrors what
	// AttachFiles leaves behind before the next SendMessage consumes it).
	attachment := conductor.Attachment{
		ID:              "att-resume-1",
		OriginalName:    attName,
		Format:          "md",
		MarkdownContent: "# Spec\n" + attMarker,
		AttachedAt:      time.Now(),
	}
	sess, _ := mgr.GetSession(info.ID)
	if sess == nil {
		t.Fatal("session not found after creation")
	}
	sess.mu.Lock()
	sess.pendingAttachments = append(sess.pendingAttachments, attachment)
	sess.mu.Unlock()

	// Sanity: the switcher starts on the default model.
	if got := switcher.ActiveModel(); got != defaultModel {
		t.Fatalf("precondition: ActiveModel = %q, want %q", got, defaultModel)
	}

	// Send a message that BOTH continues the interrupted task AND overrides the
	// model + reasoning effort.
	if err := mgr.SendMessage(context.Background(), info.ID, nudge, nil, nil, nil, overrideModel, reasoning, false, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	// Wait for the task_complete event to appear in the buffered sequence
	// (scans the recorder slice rather than draining the channel, so the
	// attachments_changed event emitted earlier in the send is preserved).
	if !waitForBufferedEvent(&allEventsMu, &allEvents, "message_received", 2*time.Second) {
		t.Fatal("timeout waiting for message_received event")
	}
	if !waitForBufferedEvent(&allEventsMu, &allEvents, "task_complete", 5*time.Second) {
		t.Fatal("timeout waiting for task_complete event")
	}

	t.Run("model override applied to the resumed orchestrator", func(t *testing.T) {
		if got := switcher.ActiveModel(); got != overrideModel {
			t.Errorf("ActiveModel after resume = %q, want %q (ApplyRequestOverrides must call SetModel on the resume path)", got, overrideModel)
		}
	})

	t.Run("reasoning-effort override applied to the resumed LLM", func(t *testing.T) {
		if got := caller.ReasoningEffort(); got != reasoning {
			t.Errorf("LLM reasoning effort after resume = %q, want %q (ApplyRequestOverrides must propagate reasoning effort on the resume path)", got, reasoning)
		}
	})

	t.Run("pending attachment flushed into the restored blackboard", func(t *testing.T) {
		store.mu.Lock()
		calls := store.saveAttCalls
		data := store.lastAttData
		store.mu.Unlock()
		if calls == 0 {
			t.Fatal("SaveAttachments was never called — the pending attachment was not flushed into the restored blackboard on the resume path")
		}
		if !strings.Contains(string(data), attMarker) {
			t.Errorf("flushed attachment data does not contain the marker %q; got %s", attMarker, string(data))
		}
	})

	t.Run("pending attachments cleared on the session (attachments_changed fired)", func(t *testing.T) {
		// Scan the buffered event sequence for the attachments_changed emission
		// (fired by the snapshot/clear step in SendMessage).
		var sawAttachmentsChanged bool
		allEventsMu.Lock()
		for _, e := range allEvents {
			if e.Type == "attachments:changed" {
				sawAttachmentsChanged = true
				break
			}
		}
		allEventsMu.Unlock()
		if !sawAttachmentsChanged {
			t.Error("expected an attachments_changed event — the snapshot/clear fires it when there were pending attachments")
		}
		sess2, _ := mgr.GetSession(info.ID)
		if sess2 == nil {
			t.Fatal("session not found after send")
		}
		sess2.mu.Lock()
		pending := sess2.pendingAttachments
		sess2.mu.Unlock()
		if len(pending) != 0 {
			t.Errorf("expected session.pendingAttachments cleared after the send, got %d", len(pending))
		}
	})

	t.Run("initial context_fill carries the overridden model", func(t *testing.T) {
		// The initial context_fill is emitted before the first LLM call reports
		// usage, so without ApplyRequestOverrides synchronizing the emitter's
		// cached model it would carry the previous task's (stale) model. After
		// the fix, the first context_fill must report the override model — the
		// composite the request named, since ApplyRequestOverrides feeds the
		// composite into the cached last-model (ADR-123 §7 badge comparison).
		var firstFill *ContextFillEventData
		allEventsMu.Lock()
		for i := range allEvents {
			if allEvents[i].Type == "context_fill" {
				if data, ok := allEvents[i].Data.(ContextFillEventData); ok {
					firstFill = &data
					break
				}
			}
		}
		allEventsMu.Unlock()
		if firstFill == nil {
			t.Fatal("expected at least one context_fill event in the buffered sequence")
		}
		if firstFill.Model != overrideModel {
			t.Errorf("initial context_fill Model = %q, want %q (ApplyRequestOverrides must sync the emitter's cached model before the first context_fill)", firstFill.Model, overrideModel)
		}
	})

	// NOTE: the recorder goroutine is intentionally left running (the channel is
	// buffered and the emitter may fire events during t.Cleanup's
	// mgr.Shutdown); closing it would risk a send-on-closed-channel panic.
}

// eventMutex is the mutex guarding a test's buffered event slice. Unlock
// broadcasts to every goroutine parked in waitForBufferedEvent, so a waiter
// wakes on the recorder's append instead of sleeping: the broadcast is the
// synchronization, and the deadline only fails a lost emission.
type eventMutex struct {
	mu      sync.Mutex // guards the event slice (the Lock/Unlock API)
	wmu     sync.Mutex // guards the waiter set
	waiters map[chan struct{}]struct{}
}

func (m *eventMutex) Lock() { m.mu.Lock() }

func (m *eventMutex) Unlock() {
	m.mu.Unlock()
	m.wmu.Lock()
	for ch := range m.waiters {
		close(ch)
		delete(m.waiters, ch)
	}
	m.wmu.Unlock()
}

// await registers a wake-up channel that the next Unlock closes.
func (m *eventMutex) await() <-chan struct{} {
	ch := make(chan struct{})
	m.wmu.Lock()
	if m.waiters == nil {
		m.waiters = make(map[chan struct{}]struct{})
	}
	m.waiters[ch] = struct{}{}
	m.wmu.Unlock()
	return ch
}

// waitForBufferedEvent blocks until an event of the given type appears in the
// mutex-guarded sclice, or the watchdog elapses. Unlike waitForEvent (which
// drains a channel), this preserves all events in the buffer for later
// scanning. Every recorder braces its append in mu.Lock()/mu.Unlock(), so each
// append broadcasts and wakes the waiter — there is no sleep poll.
func waitForBufferedEvent(mu *eventMutex, events *[]Event, eventType string, timeout time.Duration) bool {
	watchdog := time.After(timeout)
	for {
		// Register the wake-up BEFORE scanning: an append landing in this
		// window broadcasts and closes the channel about to be waited on, so
		// the wake-up can never be lost.
		wake := mu.await()
		mu.Lock()
		for _, e := range *events {
			if e.Type == eventType {
				mu.Unlock()
				return true
			}
		}
		mu.Unlock()
		select {
		case <-wake:
		case <-watchdog:
			return false
		}
	}
}

// cancelTrackingResumeStore wraps resumeTaskStore and records CancelTask +
// LoadTrajectory calls so a test can assert that a goal request abandoned the
// interrupted task (CancelTask invoked) WITHOUT taking the resume path
// (LoadTrajectory NOT invoked).
type cancelTrackingResumeStore struct {
	*resumeTaskStore
	mu              sync.Mutex
	cancelCalls     int
	cancelledTaskID string
	loadTrajCalls   int
}

func (c *cancelTrackingResumeStore) CancelTask(_ context.Context, taskID string) error {
	c.mu.Lock()
	c.cancelCalls++
	c.cancelledTaskID = taskID
	c.mu.Unlock()
	return nil
}

func (c *cancelTrackingResumeStore) LoadTrajectory(_ context.Context, _ string) (json.RawMessage, error) {
	c.mu.Lock()
	c.loadTrajCalls++
	c.mu.Unlock()
	return c.trajectory, nil
}

// autoApproveProposer is a GoalProposer that auto-approves every goal proposal
// so derivation completes without blocking on a real user-confirmation flow.
type autoApproveProposer struct{}

func (autoApproveProposer) Propose(_ context.Context, p coretools.GoalProposal) (coretools.GoalProposalResponse, error) {
	return coretools.GoalProposalResponse{
		Decision:  "approve",
		Condition: p.Condition,
		Verify:    p.Verify,
	}, nil
}

// proposeGoalResponse builds an LLM response that calls propose_goal with a
// minimal {condition, verify} pair (derivation turn 1).
func proposeGoalResponse(condition, verify string) *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{{
				ID:    "pg1",
				Name:  "propose_goal",
				Input: json.RawMessage(`{"condition":"` + condition + `","verify":"` + verify + `"}`),
			}},
		},
		StopReason: "tool_use",
	}
}

// TestSendMessage_GoalOnResume_AbandonsInterruptedTaskAndRunsGoal verifies that
// a goal request on a session with an UNFINISHED task does NOT take the resume
// path. Instead, the interrupted task is cancelled (abandonUnfinishedTaskForGoal)
// and the goal loop runs fresh. On the OLD code, goal was silently ignored on
// the resume path and the WIP was resumed as a normal task.
//
// Setup: an interrupted task (in_progress) + a SendMessage with goal=true.
// LLM: router classification → propose_goal → finish.
// Asserts:
//  1. CancelTask was called on the interrupted task (abandoned).
//  2. LoadTrajectory was NOT called (resume path skipped).
//  3. The goal loop ran — propose_goal was invoked (derivation ran).
//  4. A "service" event about the abandoned task was emitted.
func TestSendMessage_GoalOnResume_AbandonsInterruptedTaskAndRunsGoal(t *testing.T) {
	const (
		goalCondition     = "review all code"
		goalVerify        = "no issues found"
		finishAnswer      = "goal completed"
		interruptedTaskID = "task-interrupted-goal-1"
	)

	trajSteps := []agent.Step{
		{Thought: "prior step", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR"},
	}
	trajJSON, _ := json.Marshal(trajSteps)

	store := &cancelTrackingResumeStore{
		resumeTaskStore: &resumeTaskStore{
			task: &TaskRecord{
				ID: interruptedTaskID, SessionID: "ignored", OriginalRequest: "long running task",
				Status: "in_progress",
			},
			trajectory: trajJSON,
		},
	}

	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		routingJSONResponse("general", 1),              // call 1: router classification
		proposeGoalResponse(goalCondition, goalVerify), // call 2: derivation → propose_goal
		finishResponse(finishAnswer),                   // call 3+: goal turn → finish (declares met)
		finishResponse(finishAnswer),                   // extra safety: repeat
	}}

	var (
		allEventsMu eventMutex
		allEvents   []Event
	)
	eventChan := make(chan Event, 100)
	go func() {
		for e := range eventChan {
			allEventsMu.Lock()
			allEvents = append(allEvents, e)
			allEventsMu.Unlock()
		}
	}()

	mgr := NewManager(routingFunctionalFactory(caller), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	// Inject an auto-approving goal proposer (the session manager's factory does
	// not wire one; in production the Application layer does via SetGoalProposer).
	sess, _ := mgr.GetSession(info.ID)
	if sess == nil {
		t.Fatal("session not found after creation")
	}
	sess.orchestrator.SetGoalProposer(autoApproveProposer{})

	// Send a goal request that ALSO has an unfinished task to resume.
	if err := mgr.SendMessage(context.Background(), info.ID, goalCondition, nil, nil, nil, "", "", true, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	if !waitForBufferedEvent(&allEventsMu, &allEvents, "task_complete", 5*time.Second) {
		t.Fatal("timeout waiting for task_complete event")
	}

	t.Run("interrupted task was cancelled (abandoned for goal)", func(t *testing.T) {
		store.mu.Lock()
		cancels := store.cancelCalls
		cancelled := store.cancelledTaskID
		store.mu.Unlock()
		if cancels == 0 {
			t.Error("expected CancelTask to be called on the interrupted task (abandonUnfinishedTaskForGoal), got 0 calls")
		}
		if cancelled != interruptedTaskID {
			t.Errorf("cancelled task = %q, want %q", cancelled, interruptedTaskID)
		}
	})

	t.Run("resume path was skipped (LoadTrajectory not called)", func(t *testing.T) {
		store.mu.Lock()
		loads := store.loadTrajCalls
		store.mu.Unlock()
		if loads != 0 {
			t.Errorf("expected LoadTrajectory NOT called (goal supersedes resume), got %d calls", loads)
		}
	})

	t.Run("goal loop ran (propose_goal invoked)", func(t *testing.T) {
		// The goal loop's derivation calls propose_goal, which our auto-approving
		// proposer accepts. The router call (call 1) and propose_goal call (call 2)
		// both hit the LLM; if the goal loop did NOT run, only the router call
		// would fire (or none, if the resume path took over).
		calls := caller.Calls()
		if len(calls) < 2 {
			t.Errorf("expected at least 2 LLM calls (router + propose_goal), got %d — goal loop may not have run", len(calls))
		}
	})

	t.Run("service event about abandoned task was emitted", func(t *testing.T) {
		allEventsMu.Lock()
		defer allEventsMu.Unlock()
		for _, e := range allEvents {
			if e.Type != "service" {
				continue
			}
			if content, ok := e.Data.(map[string]any)["content"].(string); ok && strings.Contains(content, "abandoned") {
				return
			}
		}
		t.Error("expected a 'service' event mentioning the abandoned task, not found")
	})

	// NOTE: the recorder goroutine is intentionally left running (the channel is
	// buffered and the emitter may fire events during t.Cleanup's Shutdown).
}

// ----------------------------------------------------------------------------
// Paused-session goal gate: the nudge-resume router keys on the goal union
// ----------------------------------------------------------------------------

// TestSendMessage_GoalIntoPausedSession_AbandonsAndRunsFreshGoal pins the
// nudge-resume router's goal union (ADR-110 gate parity): a leading
// "/goal"/"/goal:N" prefix is a goal request exactly like the toggle flag,
// detected BEFORE the paused-task router, so it abandons the paused task and
// starts a fresh budgeted goal instead of nudge-resuming the old task with
// the command text as prose — the pause row of goal-mode.md's resume table.
func TestSendMessage_GoalIntoPausedSession_AbandonsAndRunsFreshGoal(t *testing.T) {
	const (
		goalCondition = "review all code"
		goalVerify    = "no issues found"
		pausedTaskID  = "task-paused-goal-fresh-1"
	)

	for name, send := range map[string]struct {
		text     string
		goalFlag bool
		wantMax  int
	}{
		"budgeted /goal:N prefix": {text: "/goal:5 " + goalCondition, goalFlag: false, wantMax: 5},
		"bare /goal prefix":       {text: "/goal " + goalCondition, goalFlag: false, wantMax: 0},
		"goal toggle flag":        {text: goalCondition, goalFlag: true, wantMax: 0},
	} {
		t.Run(name, func(t *testing.T) {
			trajJSON, _ := json.Marshal([]agent.Step{
				{Thought: "paused mid-step", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR"},
			})
			store := &cancelTrackingResumeStore{
				resumeTaskStore: &resumeTaskStore{
					task: &TaskRecord{
						ID: pausedTaskID, SessionID: "ignored", OriginalRequest: "long running task",
						Status: "paused",
					},
					trajectory: trajJSON,
				},
			}

			caller := &scriptedLLM{scripted: []*llm.ChatResponse{
				routingJSONResponse("general", 1),
				proposeGoalResponse(goalCondition, goalVerify),
				finishResponse("derivation complete"),
				finishResponse("goal work complete"),
				declareVerificationConfirmedResponse(),
			}}

			var (
				allEventsMu eventMutex
				allEvents   []Event
			)
			eventChan := make(chan Event, 100)
			go func() {
				for e := range eventChan {
					allEventsMu.Lock()
					allEvents = append(allEvents, e)
					allEventsMu.Unlock()
				}
			}()

			mgr := NewManager(goalBudgetTestFactory(caller), func(e Event) { eventChan <- e }, runtimeTempDir(t))
			t.Cleanup(mgr.Shutdown)
			mgr.SetTaskStore(store)

			info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
			if err != nil {
				t.Fatalf("CreateSession failed: %v", err)
			}
			store.mu.Lock()
			store.task.SessionID = info.ID
			store.mu.Unlock()

			sess, _ := mgr.GetSession(info.ID)
			if sess == nil {
				t.Fatal("session not found after creation")
			}
			sess.orchestrator.SetGoalProposer(autoApproveProposer{})

			classification, err := mgr.SendMessageClassified(context.Background(), info.ID, send.text, nil, nil, nil, "", "", send.goalFlag, "", false, false)
			if err != nil {
				t.Fatalf("SendMessageClassified failed: %v", err)
			}
			if classification != SendFresh {
				t.Fatalf("classification = %v, want SendFresh — a goal request supersedes the paused task, it never nudge-resumes it", classification)
			}

			if !waitForBufferedEvent(&allEventsMu, &allEvents, "task_complete", 5*time.Second) {
				t.Fatal("timeout waiting for task_complete event")
			}

			store.mu.Lock()
			cancels := store.cancelCalls
			cancelled := store.cancelledTaskID
			loads := store.loadTrajCalls
			store.mu.Unlock()
			if cancels == 0 || cancelled != pausedTaskID {
				t.Errorf("expected CancelTask on the paused task %q (abandonUnfinishedTaskForGoal), got %d calls for %q", pausedTaskID, cancels, cancelled)
			}
			if loads != 0 {
				t.Errorf("expected LoadTrajectory NOT called (no nudge-resume), got %d calls", loads)
			}

			// The goal loop ran with the resolved budget: the textual :N wins
			// for the budgeted send; bare prefix and flag resolve unlimited.
			allEventsMu.Lock()
			defer allEventsMu.Unlock()
			maxTurns := -1
			for _, e := range allEvents {
				if e.Type != "goal_status" {
					continue
				}
				data, ok := e.Data.(map[string]any)
				if !ok {
					t.Fatalf("goal_status payload shape: %T", e.Data)
				}
				mt, ok := data["max_turns"].(int)
				if !ok {
					t.Fatalf("goal_status max_turns shape: %T", data["max_turns"])
				}
				if maxTurns != -1 && maxTurns != mt {
					t.Fatalf("goal_status events disagree on max_turns: %d vs %d", maxTurns, mt)
				}
				maxTurns = mt
			}
			if maxTurns != send.wantMax {
				t.Errorf("max_turns = %d, want %d", maxTurns, send.wantMax)
			}
		})
	}
}

// ----------------------------------------------------------------------------
// Per-message goal budget sources: the textual "/goal:N" cap vs the toggle's
// goalBudget JSON (specs/domains/goal-mode.md — budget resolution)
// ----------------------------------------------------------------------------

// goalBudgetTestFactory is routingFunctionalFactory with the goal-loop tools
// registered: a scripted derivation must actually EXECUTE propose_goal (and a
// turn finish) — the empty default registry fails those calls
// and the loop exits before activation, emitting no goal_status at all.
func goalBudgetTestFactory(caller agent.LLMCaller) OrchestratorFactory {
	return func(emitter core.Emitter, _ *slog.Logger, _ string, _ string, bbFactory core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		registry := sdktools.NewToolRegistry()
		registry.Register(coretools.NewProposeGoalTool())
		registry.Register(coretools.NewDeclareVerificationTool())
		cf := func(systemPrompt string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) core.ContextManager {
			cw := memory.NewContextWindow(memory.ContextWindowConfig{
				SystemPrompt: systemPrompt,
				ModelMeta:    llm.ModelMetadata{ContextWindow: 128000, OutputLimit: 4096},
			})
			return core.NewCoreContextManager(cw)
		}
		rtr := router.New(caller, router.Config{
			SystemPrompt:  prompts.RouterSystem,
			HistoryWindow: 5,
		})
		return core.NewOrchestrator(core.OrchestratorConfig{}, core.OrchestratorDeps{
			LLM:            caller,
			Router:         rtr,
			BBFactory:      bbFactory,
			ToolExec:       registry,
			ToolRegistry:   registry,
			TokenCounter:   llm.NewSimpleTokenCounter(),
			ContextFactory: cf,
			Emitter:        emitter,
			CircuitBreaker: agent.CircuitBreakerConfig{RepeatNudgeThreshold: 3, RepeatAbortThreshold: 4},
		}), nil
	}
}

// declareVerificationConfirmedResponse builds the verifier pass's response
// confirming the "met" verdict.
func declareVerificationConfirmedResponse() *llm.ChatResponse {
	return &llm.ChatResponse{
		Message: llm.Message{
			Role: "assistant",
			ToolCalls: []llm.ToolCall{{
				ID:    "dv1",
				Name:  "declare_verification",
				Input: json.RawMessage(`{"confirmed":true,"reason":"re-checked","evidence":[{"type":"qualitative","ref":"probe","summary":"verified"}]}`),
			}},
		},
		StopReason: "tool_use",
	}
}

// goalStatusBudget runs one goal send through the full goal loop and returns
// the max_turns value its goal_status events carried (the resolved budget;
// every event must agree). Script: routing → propose_goal (derivation) →
// finish (derivation ends; the auto-approving proposer activates the goal) →
// finish (turn 1 claims met) → declare_verification confirmed.
func goalStatusBudget(t *testing.T, text, toggleBudget string, goalFlag bool) int {
	t.Helper()
	caller := &scriptedLLM{scripted: []*llm.ChatResponse{
		routingJSONResponse("general", 1),
		proposeGoalResponse("review all code", "no issues found"),
		finishResponse("derivation complete"),
		finishResponse("goal work complete"),
		declareVerificationConfirmedResponse(),
	}}

	var (
		allEventsMu eventMutex
		allEvents   []Event
	)
	eventChan := make(chan Event, 100)
	go func() {
		for e := range eventChan {
			allEventsMu.Lock()
			allEvents = append(allEvents, e)
			allEventsMu.Unlock()
		}
	}()

	mgr := NewManager(goalBudgetTestFactory(caller), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	sess, _ := mgr.GetSession(info.ID)
	if sess == nil {
		t.Fatal("session not found after creation")
	}
	sess.orchestrator.SetGoalProposer(autoApproveProposer{})

	if err := mgr.SendMessage(context.Background(), info.ID, text, nil, nil, nil, "", "", goalFlag, toggleBudget, false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	if !waitForBufferedEvent(&allEventsMu, &allEvents, "task_complete", 5*time.Second) {
		t.Fatal("timeout waiting for task_complete event")
	}

	allEventsMu.Lock()
	defer allEventsMu.Unlock()
	maxTurns := -1
	for _, e := range allEvents {
		if e.Type != "goal_status" {
			continue
		}
		data, ok := e.Data.(map[string]any)
		if !ok {
			t.Fatalf("goal_status payload shape: %T", e.Data)
		}
		mt, ok := data["max_turns"].(int)
		if !ok {
			t.Fatalf("goal_status max_turns shape: %T", data["max_turns"])
		}
		if maxTurns != -1 && maxTurns != mt {
			t.Fatalf("goal_status events disagree on max_turns: %d vs %d", maxTurns, mt)
		}
		maxTurns = mt
	}
	if maxTurns == -1 {
		types := make([]string, 0, len(allEvents))
		for _, e := range allEvents {
			types = append(types, e.Type)
		}
		t.Fatalf("no goal_status event emitted — the goal loop did not run; event types: %v", types)
	}
	return maxTurns
}

// TestSendMessage_GoalBudgetSources pins the budget-source merge on a live
// goal loop: a textual "/goal:N" prefix outranks the toggle's goalBudget
// JSON, a bare "/goal" keeps the toggle budget, and the flag-only send
// resolves from the toggle alone.
func TestSendMessage_GoalBudgetSources(t *testing.T) {
	t.Run("textual /goal:N outranks the toggle budget", func(t *testing.T) {
		if got := goalStatusBudget(t, "/goal:5 ship it", `{"max_turns":3}`, false); got != 5 {
			t.Errorf("max_turns = %d, want 5 (textual /goal:N wins)", got)
		}
	})
	t.Run("bare /goal keeps the toggle budget", func(t *testing.T) {
		if got := goalStatusBudget(t, "/goal ship it", `{"max_turns":3}`, false); got != 3 {
			t.Errorf("max_turns = %d, want 3 (toggle budget preserved)", got)
		}
	})
	t.Run("flag send resolves from the toggle", func(t *testing.T) {
		if got := goalStatusBudget(t, "ship it", `{"max_turns":3}`, true); got != 3 {
			t.Errorf("max_turns = %d, want 3 (toggle budget)", got)
		}
	})
	t.Run("no source stays unlimited", func(t *testing.T) {
		if got := goalStatusBudget(t, "/goal ship it", "", false); got != 0 {
			t.Errorf("max_turns = %d, want 0 (unlimited)", got)
		}
	})
}

// ----------------------------------------------------------------------------
// Issue #95 regression tests: the nudge-resume path preserves goal mode
// ----------------------------------------------------------------------------

// recordingEventSink wires a Manager emit func to a mutex-guarded event slice
// (mirroring the goal test's harness) so a test can scan ALL emitted events.
func recordingEventSink() (func(Event), *eventMutex, *[]Event) {
	var (
		mu     eventMutex
		events []Event
	)
	ch := make(chan Event, 200)
	go func() {
		for e := range ch {
			mu.Lock()
			events = append(events, e)
			mu.Unlock()
		}
	}()
	return func(e Event) { ch <- e }, &mu, &events
}

// TestTryContinueInterruptedTask_ReentersGoalLoop verifies Issue #95 AC2: a plain
// (non-goal) message that continues a non-terminal GOAL task must re-enter the
// goal loop instead of silently degrading to a plain Conductor run.
//
// A "failed" (non-paused) unfinished task is the entry that routes through
// tryContinueInterruptedTask — a "paused" task instead goes to ResumeTask. A goal
// that halted as a resumable turn-error failure lands in exactly this state. The
// tell is the goal loop's goal_status/goal_progress events, which a plain run
// never emits.
func TestTryContinueInterruptedTask_ReentersGoalLoop(t *testing.T) {
	gsJSON, err := json.Marshal(&goal.GoalState{
		Condition:    "finish the refactor",
		VerifyClause: "go test ./...",
		Status:       goal.StatusActive,
		CreatedAt:    time.Now(),
	})
	if err != nil {
		t.Fatalf("marshal goal state: %v", err)
	}
	trajSteps := []agent.Step{
		{Thought: "prior", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR"},
	}
	trajJSON, _ := json.Marshal(trajSteps)

	store := &resumeTaskStore{
		task:       &TaskRecord{ID: "task-goal-nudge", SessionID: "ignored", OriginalRequest: "goal task", Status: "failed"},
		trajectory: trajJSON,
		goalState:  gsJSON,
	}

	emit, mu, events := recordingEventSink()
	mgr := NewManager(functionalOrchestratorFactory(&finishLLM{answer: "done"}), emit, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	sess, ok := mgr.GetSession(info.ID)
	if !ok || sess == nil || sess.orchestrator == nil {
		t.Fatal("session/orchestrator not available after CreateSession")
	}

	if !mgr.tryContinueInterruptedTask(context.Background(), info.ID, sess, "keep going", "", "", nil) {
		t.Fatal("tryContinueInterruptedTask returned false; expected it to take the resume path")
	}

	if !waitForBufferedEvent(mu, events, "goal_status", 5*time.Second) {
		mu.Lock()
		defer mu.Unlock()
		types := make([]string, 0, len(*events))
		for _, e := range *events {
			types = append(types, e.Type)
		}
		t.Fatalf("no goal_status event — the nudge-resume ran as a PLAIN task (goal mode lost); events=%v", types)
	}
}

// TestTryContinueInterruptedTask_GoalBlockedByNarrowing verifies the nudge-resume
// path mirrors ResumeTask's Model Profiles gate: continuing a non-terminal GOAL
// under the essential-tools narrowing is refused with a visible error instead of
// silently degrading to a plain run.
func TestTryContinueInterruptedTask_GoalBlockedByNarrowing(t *testing.T) {
	gsJSON, err := json.Marshal(&goal.GoalState{Condition: "goal", Status: goal.StatusActive, CreatedAt: time.Now()})
	if err != nil {
		t.Fatalf("marshal goal state: %v", err)
	}
	trajSteps := []agent.Step{
		{Thought: "prior", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR"},
	}
	trajJSON, _ := json.Marshal(trajSteps)
	store := &resumeTaskStore{
		task:       &TaskRecord{ID: "task-goal-nudge-blocked", SessionID: "ignored", OriginalRequest: "goal task", Status: "failed"},
		trajectory: trajJSON,
		goalState:  gsJSON,
	}

	emit, mu, events := recordingEventSink()
	mgr := NewManager(functionalOrchestratorFactory(&finishLLM{answer: "should-not-run"}), emit, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	sess, ok := mgr.GetSession(info.ID)
	if !ok || sess == nil || sess.orchestrator == nil {
		t.Fatal("session/orchestrator not available after CreateSession")
	}
	sess.orchestrator.SetModelProfilesSettings(core.ModelProfilesSettings{
		Enabled:        true,
		EssentialTools: core.ModelProfilesEssentialSettings{Enabled: true},
	})

	if !mgr.tryContinueInterruptedTask(context.Background(), info.ID, sess, "msg", "", "", nil) {
		t.Fatal("expected the narrowing guard to handle the message (return true)")
	}
	if !waitForBufferedEvent(mu, events, "error", 2*time.Second) {
		t.Fatal("expected a visible error event for the goal resume blocked by the Model Profiles narrowing")
	}
	mu.Lock()
	defer mu.Unlock()
	found := false
	for _, e := range *events {
		if e.Type != "error" {
			continue
		}
		if d, ok := e.Data.(ErrorData); ok && strings.Contains(d.Error, "goal mode is unavailable") {
			found = true
		}
	}
	if !found {
		t.Error("error event did not carry the goal/narrowing sentinel message")
	}
}

// TestSendMessage_NudgeIntoPausedGoalReentersGoalLoop covers the paused-branch of
// the resume matrix (Issue #95 AC4): a plain message into a session whose PAUSED
// unfinished task is a GOAL goes through the nudge-resume router
// (SendMessage → ResumeSession → ResumeTask) and re-enters the goal loop.
func TestSendMessage_NudgeIntoPausedGoalReentersGoalLoop(t *testing.T) {
	gsJSON, err := json.Marshal(&goal.GoalState{
		Condition: "finish the refactor",
		Status:    goal.StatusActive,
		CreatedAt: time.Now(),
	})
	if err != nil {
		t.Fatalf("marshal goal state: %v", err)
	}
	trajSteps := []agent.Step{
		{Thought: "prior", Action: llm.ToolCall{ID: "pc1", Name: "read_file", Input: json.RawMessage(`{}`)}, Observation: "PRIOR"},
	}
	trajJSON, _ := json.Marshal(trajSteps)

	store := &resumeTaskStore{
		task:       &TaskRecord{ID: "task-goal-paused-nudge", SessionID: "ignored", OriginalRequest: "goal task", Status: "paused"},
		trajectory: trajJSON,
		goalState:  gsJSON,
	}
	emit, mu, events := recordingEventSink()
	mgr := NewManager(functionalOrchestratorFactory(&finishLLM{answer: "done"}), emit, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, runtimeTempDir(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	store.mu.Lock()
	store.task.SessionID = info.ID
	store.mu.Unlock()

	// A plain (non-goal) message into the paused session.
	if err := mgr.SendMessage(context.Background(), info.ID, "keep going", nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}

	if !waitForBufferedEvent(mu, events, "goal_status", 5*time.Second) {
		mu.Lock()
		defer mu.Unlock()
		types := make([]string, 0, len(*events))
		for _, e := range *events {
			types = append(types, e.Type)
		}
		t.Fatalf("no goal_status event — the paused-goal nudge did not re-enter the goal loop; events=%v", types)
	}
}

// resumeFailsAfterGateStore passes the send router's paused gate, then fails
// the resume's own store reads — simulating the task store going unreadable
// between the gate check and the resume, so SendMessageClassified returns
// SendNudgeResume WITH an error.
type resumeFailsAfterGateStore struct {
	mockTaskStoreForResumable
	taskID    string
	loadCalls int
}

func (s *resumeFailsAfterGateStore) GetUnfinishedTask(_ context.Context, _ string) (*TaskRecord, error) {
	return &TaskRecord{ID: s.taskID, OriginalRequest: "long running task", Status: "paused"}, nil
}

func (s *resumeFailsAfterGateStore) LoadTask(_ context.Context, _ string) (*TaskRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.loadCalls++
	if s.loadCalls == 1 {
		// The send router's paused check (adapter.LoadTaskState): reports the
		// paused task so the nudge-resume branch is taken.
		return &TaskRecord{ID: s.taskID, OriginalRequest: "long running task", Status: "paused"}, nil
	}
	// The resume's own blackboard restore: fails — the store went unreadable
	// after the gate passed.
	return nil, errors.New("task store unreadable")
}

// TestSendMessage_PausedTask_FailedResumeEmitsNoEcho (CS #66): the
// message_received echo drives cards on non-optimistic surfaces, and a failed
// resume makes the RPC caller skip SaveMessage — a pre-dispatch echo would
// strand a card no persisted row backs (it vanishes on reload). The echo must
// fire only AFTER the resume commits: a failed resume emits nothing.
func TestSendMessage_PausedTask_FailedResumeEmitsNoEcho(t *testing.T) {
	const nudge = "continue from the checkpoint"

	store := &resumeFailsAfterGateStore{taskID: "task-paused-echo-gate"}
	eventChan := make(chan Event, 100)
	mgr := NewManager(routingFunctionalFactory(&scriptedLLM{scripted: []*llm.ChatResponse{
		finishResponse("unused"),
	}}), func(e Event) { eventChan <- e }, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)

	info, err := mgr.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	mgr.SetTaskStore(store)

	classification, sendErr := mgr.SendMessageClassified(context.Background(), info.ID, nudge, nil, nil, nil, "", "", false, "", false, false)
	if classification != SendNudgeResume {
		t.Fatalf("classification = %v, want SendNudgeResume", classification)
	}
	if sendErr == nil {
		t.Fatal("expected the resume failure to surface to the caller")
	}

	// The echo is emitted synchronously inside sendMessage, so by the time
	// the error returns, a regression would already have landed in the
	// buffered channel: no message_received may be there (unrelated earlier
	// events — e.g. session_created — are fine).
	for {
		select {
		case evt := <-eventChan:
			if evt.Type == "message_received" {
				t.Fatal("a failed nudge-resume must not emit the message_received echo")
			}
			continue
		default:
			return
		}
	}
}
