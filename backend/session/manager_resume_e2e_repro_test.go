package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/llm"

	_ "modernc.org/sqlite"
)

// reproScriptEntry is one scripted LLM outcome: either a response or an error.
type reproScriptEntry struct {
	resp *llm.ChatResponse
	err  error
}

// reproScriptLLM replays a fixed script of outcomes in order, then repeats the
// last response forever. Every request is recorded so tests can assert on what
// the model actually saw.
type reproScriptLLM struct {
	mu       sync.Mutex
	script   []reproScriptEntry
	requests []llm.ChatRequest
	idx      int
}

func (s *reproScriptLLM) Call(_ context.Context, req llm.ChatRequest) (*llm.ChatResponse, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests = append(s.requests, req)
	if s.idx < len(s.script) {
		e := s.script[s.idx]
		s.idx++
		if e.err != nil {
			return nil, e.err
		}
		return e.resp, nil
	}
	last := s.script[len(s.script)-1]
	return last.resp, nil
}

func (s *reproScriptLLM) snapshot() []llm.ChatRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]llm.ChatRequest, len(s.requests))
	copy(out, s.requests)
	return out
}

// requestText flattens a request's messages into one string for contains-style
// assertions.
func requestText(req llm.ChatRequest) string {
	var b strings.Builder
	for _, m := range req.Messages {
		b.WriteString(m.Role)
		b.WriteString(":")
		b.WriteString(m.Content)
		b.WriteString("\n")
	}
	return b.String()
}

// TestRepro_E2E_FailThenResume_ContextPreserved runs two tasks end-to-end:
// task 1 completes (seeding the cross-task conversation history), task 2
// records one step and then fails with an unrecoverable LLM error, and the
// user continues with a message. The resumed run's first LLM request must
// still carry BOTH the prior conversation (task 1's exchange) AND task 2's
// trajectory (thought, tool call, observation) — the same context window, not
// a fresh start.
func TestRepro_E2E_FailThenResume_ContextPreserved(t *testing.T) {
	script := &reproScriptLLM{script: []reproScriptEntry{
		// Task 1: router + finish.
		{resp: routingJSONResponse("general", 1)},
		{resp: finishResponse("task-one-done")},
		// Task 2: router, one tool-call step, then the unrecoverable failure.
		{resp: routingJSONResponse("general", 1)},
		{resp: &llm.ChatResponse{
			Message: llm.Message{
				Role:    "assistant",
				Content: "I will inspect the file",
				ToolCalls: []llm.ToolCall{{
					ID: "run2-call1", Name: "read_file",
					Input: json.RawMessage(`{"path":"/nonexistent/repro.txt"}`),
				}},
			},
			StopReason: "tool_use",
		}},
		{err: errors.New("llm: unrecoverable provider failure (500)")},
		// The continued run finishes.
		{resp: finishResponse("resumed-done")},
	}}

	eventChan := make(chan Event, 200)
	factory := routingFunctionalFactory(script)

	// File-backed SQLite: the manager's task goroutines query the store
	// concurrently with the test goroutine, and a pooled second :memory:
	// connection would see an empty database. The DSN carries the SAME
	// per-connection PRAGMAs production's OpenDatabase applies
	// (backend/database.go): without busy_timeout a concurrent writer gets an
	// immediate SQLITE_BUSY, which silently drops the best-effort trajectory
	// write — the failed run then leaves no resumed checkpoint and the
	// continued task restarts without its prior trajectory.
	dbPath := filepath.Join(runtimeTempDir(t), "repro.db")
	db, err := sql.Open("sqlite", "file:"+dbPath+"?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("failed to create test store: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })

	mgr := NewManager(factory, func(e Event) { eventChan <- e }, runtimeTempDir(t))
	ws := runtimeTempDir(t)
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetTaskStore(store)

	info, err := mgr.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}
	// The frontend API layer persists the session row; mirror it so the tasks
	// FK (session_id REFERENCES sessions(id)) is satisfied.
	sessInfo := SessionInfo{
		ID:        info.ID,
		ProjectID: testProjectID,
		Name:      info.Name,
		CreatedAt: info.CreatedAt,
	}
	if err := store.SaveSession(context.Background(), sessInfo); err != nil {
		t.Fatalf("SaveSession failed: %v", err)
	}

	send := func(text string) {
		t.Helper()
		if err := mgr.SendMessage(context.Background(), info.ID, text, nil, nil, nil, "", "", false, "", false, false); err != nil {
			t.Fatalf("SendMessage(%q) failed: %v", text, err)
		}
	}
	waitSettled := func(wantError bool) {
		t.Helper()
		deadline := time.After(15 * time.Second)
		sawError, sawComplete := false, false
		for {
			select {
			case e := <-eventChan:
				if e.Type == "error" {
					sawError = true
				}
				if e.Type == "task_complete" {
					sawComplete = true
				}
				if e.Type == "agent_metrics" {
					// agent_metrics is the settle signal ONLY if the session is
					// already free: deactivateSessionTask must precede every
					// terminal event (specs/domains/session-lifecycle.md).
					// Otherwise the next send lands as a live interjection of
					// the run that just ended — and on the failure path is
					// stranded with no follow-up — which is the flake this
					// test used to surface on loaded runners.
					if sess, ok := mgr.sessionByID(info.ID); ok {
						sess.mu.Lock()
						active := sess.active
						sess.mu.Unlock()
						if active {
							t.Fatalf("agent_metrics (finish=%v) observed while the session is still active: the settle signal is not trustworthy", e.Data)
						}
					}
					if wantError != sawError {
						t.Fatalf("settled with sawError=%v, want %v", sawError, wantError)
					}
					if !wantError && !sawComplete {
						t.Fatal("settled without task_complete")
					}
					return
				}
			case <-deadline:
				t.Fatal("timeout waiting for the run to settle")
			}
		}
	}

	// Task 1 completes.
	send("первая задача")
	waitSettled(false)

	// Task 2 runs one step, then fails unrecoverably.
	send("вторая задача")
	waitSettled(true)

	var taskID string
	var failed int
	if err := db.QueryRowContext(t.Context(), `SELECT count(*), coalesce(min(id), '') FROM tasks
		WHERE session_id = ? AND status = 'failed'`, info.ID).Scan(&failed, &taskID); err != nil {
		t.Fatalf("query failed task: %v", err)
	}
	if failed != 1 {
		t.Fatalf("failed tasks = %d, want 1 before resume", failed)
	}
	if traj, err := store.LoadTrajectory(t.Context(), taskID); err != nil || len(traj) == 0 {
		t.Fatalf("LoadTrajectory(%s): got %d bytes, err=%v, want saved trajectory", taskID, len(traj), err)
	}

	// Continue with a user message.
	send("продолжай")
	waitSettled(false)

	reqs := script.snapshot()
	if len(reqs) < 6 {
		t.Fatalf("expected at least 6 LLM requests, got %d", len(reqs))
	}
	resumed := reqs[len(reqs)-1]
	var failures, observations int
	for _, m := range resumed.Messages {
		if m.Role == "assistant" && strings.Contains(m.Content, "Task failed before completion: llm: unrecoverable provider failure (500)") {
			failures++
		}
		// The fixture's empty registry produces this tool observation.
		if m.Role == "tool" && strings.Contains(m.Content, "tool not found: read_file") {
			observations++
		}
	}
	if failures != 1 || observations != 1 {
		t.Errorf("resumed request: provider failures=%d, tool observations=%d, want one of each", failures, observations)
	}
	text := requestText(resumed)

	for _, want := range []string{
		"вторая задача",           // the task message
		"read_file",               // prior trajectory tool call
		"I will inspect the file", // prior trajectory thought
		"продолжай",               // the user's continuation message
	} {
		if !strings.Contains(text, want) {
			t.Errorf("resumed request missing prior-context fragment %q", want)
		}
	}
	if !strings.Contains(text, "первая задача") || !strings.Contains(text, "task-one-done") {
		t.Errorf("resumed request missing the cross-task conversation history (task 1's exchange)")
	}
}
