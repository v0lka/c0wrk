package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"

	_ "modernc.org/sqlite"
)

// zeroProgressSteps builds n minimal steps as a resume seed.
func zeroProgressSteps(n int) []agent.Step {
	steps := make([]agent.Step, n)
	for i := range n {
		steps[i] = agent.Step{
			Action:      llm.ToolCall{ID: "zp-" + strconv.Itoa(i), Name: "read_file"},
			Observation: "obs " + strconv.Itoa(i),
		}
	}
	return steps
}

// zeroProgressWarnMessage is the diagnostic markZeroProgressResume logs when
// it rewrites a zero-progress resume (manager_execution.go); pinned here so a
// production wording change must update the expectation with it.
const zeroProgressWarnMessage = "resumed run executed no new steps — reporting honestly instead of an empty completion"

// TestMarkZeroProgressResume pins the honest-report guard: only a DEGRADED
// plain-task resume seeded with a checkpoint that executed zero new steps gets
// its Output rewritten to the truthful notice (which also suppresses the
// event persister's "[Task completed]" placeholder) and logs the honest-report
// WARN. Every other shape — a goal-loop resume, an unseeded run, real
// progress, a success — passes through untouched and logs nothing at Warn+,
// and a nil result is a safe no-op. Each case's diagnostics are intercepted
// at their source through the manager's logger seam and asserted per case.
func TestMarkZeroProgressResume(t *testing.T) {
	tests := []struct {
		name        string
		goalResumed bool
		resumeSteps []agent.Step
		result      *core.HandleResult
		wantOutput  string
		// wantWarn is the payload of the ONE Warn record the case must log;
		// nil means the case must log no Warn+ record at all.
		wantWarn map[string]string
	}{
		{
			name:        "goal-loop resume untouched (NewSteps unset there)",
			goalResumed: true,
			resumeSteps: zeroProgressSteps(2),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusPartial, Output: "original"},
			wantOutput:  "original",
		},
		{
			name:        "unseeded resume untouched",
			goalResumed: false,
			resumeSteps: nil,
			result:      &core.HandleResult{Status: conductor.ExecutionStatusPartial, Output: "original"},
			wantOutput:  "original",
		},
		{
			name:        "resume that made progress untouched",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(2),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusPartial, Output: "original", NewSteps: 3},
			wantOutput:  "original",
		},
		{
			name:        "successful resume untouched",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(2),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusSuccess, Output: "done"},
			wantOutput:  "done",
		},
		{
			name:        "nil result no-op",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(2),
			result:      nil,
			wantOutput:  "",
		},
		{
			name:        "zero-progress degraded resume rewritten honestly",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(4),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusPartial, Output: ""},
			wantOutput:  zeroProgressResumeNotice,
			wantWarn:    map[string]string{"session": "sess-1", "status": "partial", "seeded_steps": "4"},
		},
		{
			name:        "zero-progress failed resume rewritten honestly",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(1),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusFailed, Output: ""},
			wantOutput:  zeroProgressResumeNotice,
			wantWarn:    map[string]string{"session": "sess-1", "status": "failed", "seeded_steps": "1"},
		},
		{
			// The E2S resume path reports its applied patches as NewSteps
			// (orchestrator_e2s.go), but a zero-patch degraded E2S resume
			// still reaches this guard with NewSteps == 0 through the same
			// manager entry points — its notices are non-empty, so the
			// output scoping (rewrite only the EMPTY output) is the layer
			// that protects them.
			name:        "E2S step-limit notice untouched (zero-patch NewSteps)",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(3),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusPartial, Output: "E2S run stopped: the turn budget (30 steps) was exhausted before the task completed. The working state Σ was preserved — use Resume to continue with a fresh budget."},
			wantOutput:  "E2S run stopped: the turn budget (30 steps) was exhausted before the task completed. The working state Σ was preserved — use Resume to continue with a fresh budget.",
		},
		{
			// spin_stop is TERMINAL: overwriting its notice with "resume
			// again" advice would contradict a verdict that explicitly says
			// the task cannot be resumed.
			name:        "E2S spin-stop terminal notice untouched",
			goalResumed: false,
			resumeSteps: zeroProgressSteps(2),
			result:      &core.HandleResult{Status: conductor.ExecutionStatusFailed, Output: "E2S run aborted: the anti-spin limit was reached. This abort is terminal and cannot be resumed — restart the task with a different approach."},
			wantOutput:  "E2S run aborted: the anti-spin limit was reached. This abort is terminal and cannot be resumed — restart the task with a different approach.",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// A manager per case, so each case's diagnostics are asserted on
			// their own (wantWarn); the discard sink installed first receives
			// the routine sub-Warn teardown records.
			manager, _, _ := testManager(t)
			silenceManagerLogs(manager)
			if tt.wantWarn != nil {
				captureManagerDiagnostics(t, manager, warningDiagnostic(zeroProgressWarnMessage, tt.wantWarn))
			} else {
				captureManagerDiagnostics(t, manager)
			}

			manager.markZeroProgressResume("sess-1", tt.goalResumed, tt.resumeSteps, tt.result)
			if tt.result == nil {
				return
			}
			if tt.result.Output != tt.wantOutput {
				t.Errorf("markZeroProgressResume(goalResumed=%v, seedLen=%d, NewSteps=%d).Output = %q, want %q",
					tt.goalResumed, len(tt.resumeSteps), tt.result.NewSteps, tt.result.Output, tt.wantOutput)
			}
		})
	}
}

// thresholdCollector serializes the manager's event stream through a
// buffered channel: waitFor is the single consumer, appending every event
// it observes to the log. Channel synchronization replaces polling — no
// sleeps; a watchdog bounds each wait against a lost event. The buffer
// absorbs the bursts emitted between waits (the scenario's per-step events
// for ~40 steps), and the test always resumes consuming before the event
// it needs next is produced, so the emitter never blocks for long.
type thresholdCollector struct {
	mu     sync.Mutex
	events []Event
	ch     chan Event
}

func newThresholdCollector() *thresholdCollector {
	return &thresholdCollector{ch: make(chan Event, 64)}
}

func (c *thresholdCollector) emit(e Event) { c.ch <- e }

// waitFor consumes events one by one until one matches; every consumed
// event is appended to the log so the final assertions can scan the full
// stream. A watchdog (not a sleep, not an empty timeout arm) bounds the
// wait: it fires only when an expected event never arrives.
func (c *thresholdCollector) waitFor(t *testing.T, what string, match func(Event) bool) {
	t.Helper()
	for {
		select {
		case e := <-c.ch:
			c.mu.Lock()
			c.events = append(c.events, e)
			c.mu.Unlock()
			if match(e) {
				return
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("timed out waiting for %s", what)
		}
	}
}

// TestRepro_E2E_ThresholdTrajectoryAtBudget_ResumeButtonPreservesContext is
// the full production-scenario regression (the "Debug blackboard fact display
// bug" incident, 1-in-1): a task whose ITERATION count stays under the step
// budget (20 iterations ≤ 30) but whose trajectory ENTRIES exceed it (20 × 2
// tool calls = 40 > 30), then an unrecoverable LLM failure, then the user
// clicks Resume. The old budget arithmetic made that resume a structural
// no-op (startStep beyond the budget): zero LLM calls, "[Task completed]"
// persisted, and a final Flush that overwrote the 40-step checkpoint with an
// EMPTY trajectory — the second resume then started the task over from
// scratch. Now the resumed run must enter its loop with the full prior
// trajectory in the prompt and the checkpoint intact in the store.
func TestRepro_E2E_ThresholdTrajectoryAtBudget_ResumeButtonPreservesContext(t *testing.T) {
	const iterations = 20 // × 2 tool calls = 40 trajectory entries > 30 budget

	scriptEntries := make([]reproScriptEntry, 0, 1+iterations+2)
	scriptEntries = append(scriptEntries,
		// Routing: complexity 1 → maxSteps = 1 × stepsPerComplexity (30).
		reproScriptEntry{resp: routingJSONResponse("general", 1)},
	)
	for i := range iterations {
		a := json.RawMessage(`{"path":"/nonexistent/thr-` + strconv.Itoa(i) + `-a.txt"}`)
		b := json.RawMessage(`{"path":"/nonexistent/thr-` + strconv.Itoa(i) + `-b.txt"}`)
		scriptEntries = append(scriptEntries, reproScriptEntry{resp: &llm.ChatResponse{
			Message: llm.Message{
				Role:    "assistant",
				Content: "threshold iteration " + strconv.Itoa(i),
				ToolCalls: []llm.ToolCall{
					{ID: "thr-" + strconv.Itoa(i) + "-a", Name: "read_file", Input: a},
					{ID: "thr-" + strconv.Itoa(i) + "-b", Name: "read_file", Input: b},
				},
			},
			StopReason: "tool_use",
		}})
	}
	scriptEntries = append(scriptEntries,
		// The unrecoverable failure (the rate-limit class from the incident).
		reproScriptEntry{err: errors.New("llm: 429 rate limit exceeded")},
		// The resumed run finishes.
		reproScriptEntry{resp: finishResponse("resumed-threshold-done")},
	)
	script := &reproScriptLLM{script: scriptEntries}

	collector := newThresholdCollector()
	factory := routingFunctionalFactory(script)

	// File-backed SQLite (see the repro test's rationale: a pooled second
	// :memory: connection would see an empty database).
	dbPath := filepath.Join(runtimeTempDir(t), "threshold.db")
	db, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA foreign_keys=ON"); err != nil {
		_ = db.Close()
		t.Fatalf("failed to enable foreign keys: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	mgr := NewManager(factory, collector.emit, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	// Mirror the frontend API's session-row persist so the tasks FK holds.
	if err := store.SaveSession(context.Background(), SessionInfo{
		ID: info.ID, ProjectID: testProjectID, Name: info.Name, CreatedAt: info.CreatedAt,
	}); err != nil {
		t.Fatalf("SaveSession failed: %v", err)
	}

	ctx := context.Background()
	if err := mgr.SendMessage(ctx, info.ID, "пороговая задача", nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("SendMessage failed: %v", err)
	}
	collector.waitFor(t, "task_failed_resumable after the LLM failure", func(e Event) bool {
		return e.Type == "task_failed_resumable"
	})
	// The request count at the failure point — the resumed run must ADD at
	// least one LLM call beyond it (the old no-op resume made zero calls).
	requestsAfterFailure := len(script.snapshot())

	// Pre-resume invariant: the full 40-entry trajectory is persisted.
	adapter := NewTaskStoreAdapter(store)
	taskID, err := adapter.GetUnfinishedTaskID(info.ID)
	if err != nil || taskID == "" {
		t.Fatalf("GetUnfinishedTaskID = (%q, %v), want the failed task's id", taskID, err)
	}
	trajBefore, err := adapter.LoadTrajectory(taskID)
	if err != nil {
		t.Fatalf("LoadTrajectory before resume failed: %v", err)
	}
	if got, want := len(trajBefore), iterations*2; got < want {
		t.Fatalf("persisted trajectory before resume = %d steps, want >= %d (the checkpoint survived the failure)", got, want)
	}

	// The user clicks Resume.
	if err := mgr.ResumeTask(ctx, info.ID, "", "", ""); err != nil {
		t.Fatalf("ResumeTask failed: %v", err)
	}
	collector.waitFor(t, "task_complete after the resume", func(e Event) bool {
		return e.Type == "task_complete"
	})

	// The resumed run must have made an LLM call — and that request carries
	// the prior trajectory, not a fresh start.
	reqs := script.snapshot()
	if len(reqs) <= requestsAfterFailure {
		t.Fatalf("LLM requests after resume = %d, want > %d (the resumed run must call the LLM — the old no-op made zero calls)", len(reqs), requestsAfterFailure)
	}
	resumed := reqs[len(reqs)-1]
	text := requestText(resumed)
	for _, want := range []string{
		"пороговая задача",                                          // the task message
		"threshold iteration " + strconv.Itoa(iterations-1),         // the last prior trajectory thought
		"/nonexistent/thr-" + strconv.Itoa(iterations-1) + "-a.txt", // its tool call input
	} {
		if !strings.Contains(text, want) {
			t.Errorf("resumed request missing prior-context fragment %q", want)
		}
	}
	// The trajectory rendering alone must dominate the message count (the
	// amnesic resume's request had ~6 messages).
	if got := len(resumed.Messages); got <= iterations*2 {
		t.Errorf("resumed request message count = %d, want > %d (the seeded trajectory must be rendered)", got, iterations*2)
	}

	// The checkpoint never shrank: still every prior entry after the run.
	trajAfter, err := adapter.LoadTrajectory(taskID)
	if err != nil {
		t.Fatalf("LoadTrajectory after resume failed: %v", err)
	}
	if len(trajAfter) < len(trajBefore) {
		t.Errorf("persisted trajectory after resume = %d steps, want >= %d (never-shrink)", len(trajAfter), len(trajBefore))
	}

	// The completion is real work, not the zero-step "[Task completed]" lie:
	// the finish answer is the task_complete output.
	var sawComplete bool
	collector.mu.Lock()
	for _, e := range collector.events {
		if e.Type != "task_complete" {
			continue
		}
		sawComplete = true
		data, ok := e.Data.(TaskCompleteData)
		if !ok {
			t.Errorf("task_complete data = %T, want TaskCompleteData", e.Data)
			continue
		}
		if !data.Success {
			t.Errorf("task_complete success = false, want true (the resumed run finished its work)")
		}
		if data.Output != "resumed-threshold-done" {
			t.Errorf("task_complete output = %q, want %q (an executed finish, not an empty no-op)", data.Output, "resumed-threshold-done")
		}
	}
	collector.mu.Unlock()
	if !sawComplete {
		t.Fatal("no task_complete event collected")
	}
}
