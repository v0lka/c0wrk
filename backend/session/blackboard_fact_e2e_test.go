package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/router"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/builtins"
)

// E2E reproduction of the reported bug: the agent's store_fact tool call
// succeeds, but the fact never shows up in the blackboard UI (which reads
// GetBlackboardState, refreshed by the blackboard_updated event).
//
// The full production chain is exercised: Manager.SendMessage → real
// Orchestrator (mock LLM that routes, then calls the REAL builtins store_fact
// tool, then finishes) → session bbFactory's PersistentBlackboard → SQLite
// task store. The UI's two read points are probed:
//   - mid-run (exactly when blackboard_updated fires and the UI refetches),
//   - after task_complete.

// e2eProbeCaller scripts the LLM: router JSON → store_fact → finish. On the
// call AFTER store_fact executed it probes GetBlackboardState — the same read
// the UI performs when its blackboard_updated handler's debounce fires.
type e2eProbeCaller struct {
	manager  *Manager
	sid      string
	mu       sync.Mutex
	probe    *core.TaskState
	probeErr error
	calls    atomic.Int32
}

func (c *e2eProbeCaller) Call(ctx context.Context, _ llm.ChatRequest) (*llm.ChatResponse, error) {
	n := int(c.calls.Add(1))
	switch n {
	case 1: // router
		return &llm.ChatResponse{
			Message: llm.Message{
				Role:    "assistant",
				Content: `{"domain": "general", "complexity": 2, "compaction_strategy": "sliding_window", "suggested_tools": [], "needs_clarification": false}`,
			},
			StopReason: "end_turn",
		}, nil
	case 2: // executor turn 1: store_fact
		return &llm.ChatResponse{
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:    "sf-1",
					Name:  "store_fact",
					Input: json.RawMessage(`{"keywords":["alpha","beta","gamma"],"content":"The E2E fact body"}`),
				}},
			},
			StopReason: "tool_use",
		}, nil
	default:
		// Executor turn 2+: before finishing, probe the blackboard state the
		// way the UI does when blackboard_updated arrives (store_fact already
		// returned by the time the next LLM call happens).
		if c.probe == nil {
			st, err := c.manager.GetBlackboardState(c.sid)
			c.mu.Lock()
			if st != nil {
				c.probe = st.TaskState
			}
			c.probeErr = err
			c.mu.Unlock()
		}
		return &llm.ChatResponse{
			Message: llm.Message{
				Role: "assistant",
				ToolCalls: []llm.ToolCall{{
					ID:    "fin-1",
					Name:  "finish",
					Input: json.RawMessage(`{"answer":"done"}`),
				}},
			},
			StopReason: "tool_use",
		}, nil
	}
}

// e2eContextManager is a minimal ContextManager for the scripted run.
type e2eContextManager struct {
	systemPrompt string
	steps        []agent.Step
}

func (m *e2eContextManager) BuildPrompt() []llm.Message {
	msgs := []llm.Message{}
	if m.systemPrompt != "" {
		msgs = append(msgs, llm.Message{Role: "system", Content: m.systemPrompt})
	}
	return msgs
}

func (m *e2eContextManager) AddStep(step agent.Step) { m.steps = append(m.steps, step) }

func (m *e2eContextManager) Compact(_ context.Context) *agent.CompactionResult { return nil }

func (m *e2eContextManager) SetTask(_ string) {}

func (m *e2eContextManager) SetStrategy(_ agent.CompactionStrategy) {}

func (m *e2eContextManager) CheckFill() agent.FillCheck { return agent.FillCheck{} }

func (m *e2eContextManager) CorrectTokenCount(_ int) {}

func (m *e2eContextManager) FillPercent() float64 { return 0 }

func (m *e2eContextManager) AvailableTokens() int { return 100000 }

func (m *e2eContextManager) OutputLimit() int { return 4096 }

func (m *e2eContextManager) VulnerableOutputs() []agent.VulnerableOutput { return nil }

func TestE2E_StoreFact_VisibleInBlackboardState(t *testing.T) {
	// File-backed SQLite: the manager's task goroutines query the store
	// concurrently with the test goroutine, and a pooled second :memory:
	// connection would see an empty database.
	dbPath := filepath.Join(runtimeTempDir(t), "blackboard-fact.db")
	dsn := "file:" + dbPath + "?_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to open test db: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("NewSQLiteSessionStore: %v", err)
	}

	manager, events, _ := testManager(t)
	manager.SetSessionStore(store)
	manager.SetTaskStore(store)

	caller := &e2eProbeCaller{}
	manager.SetFactory(func(emitter core.Emitter, logger *slog.Logger, _ string, _ string, bbFactory core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		registry := sdktools.NewToolRegistry()
		registry.Register(builtins.NewStoreFactTool())
		registry.Register(agent.NewFinishTool())
		return core.NewOrchestrator(core.OrchestratorConfig{}, core.OrchestratorDeps{
			Router:       router.NewCore(caller, 5, func(context.Context) string { return "" }),
			LLM:          caller,
			ToolExec:     registry,
			ToolRegistry: registry,
			TokenCounter: llm.NewSimpleTokenCounter(),
			ContextFactory: func(_ string, _ llm.ModelMetadata, _ string, _ ...conductor.PruningOverride) core.ContextManager {
				return &e2eContextManager{systemPrompt: "test"}
			},
			ModelRegistry: llm.NewModelRegistry(map[string]llm.ModelMetadata{
				"test-model": {ContextWindow: 100000, OutputLimit: 4096},
			}),
			Emitter:   emitter,
			BBFactory: bbFactory,
		}), nil
	})

	info, err := manager.CreateSession(testProjectID, testWorkspacePath(t))
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}
	// Persist the session row the way the production CreateSession RPC does —
	// tasks.session_id is a foreign key into sessions(id).
	if err := store.SaveSession(context.Background(), SessionInfo{
		ID:        info.ID,
		ProjectID: testProjectID,
		Name:      info.Name,
		CreatedAt: time.Now().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}
	caller.manager = manager
	caller.sid = info.ID

	if err := manager.SendMessage(context.Background(), info.ID, "remember an important fact", nil, nil, nil, "", "", false, "", false, false); err != nil {
		t.Fatalf("SendMessage: %v", err)
	}

	// Wait for the task to settle (task_complete / error / resumable banner).
	deadline := time.After(30 * time.Second)
	var sawBlackboardUpdated, sawTaskComplete bool
	for !(sawTaskComplete) {
		select {
		case evt := <-events:
			switch evt.Type {
			case "blackboard_updated":
				sawBlackboardUpdated = true
			case "task_complete":
				sawTaskComplete = true
			case "error":
				t.Fatalf("run errored: %v", evt.Data)
			case "task_failed_resumable":
				t.Fatalf("run failed (resumable): %v", evt.Data)
			}
		case <-deadline:
			t.Fatal("timeout waiting for task_complete")
		}
	}

	if !sawBlackboardUpdated {
		t.Error("no blackboard_updated event was emitted — the UI would never refetch")
	}

	// Mid-run probe (captured by the scripted caller right after store_fact
	// returned — the same moment the UI's debounced refetch lands).
	caller.mu.Lock()
	probe, probeErr := caller.probe, caller.probeErr
	caller.mu.Unlock()
	if probeErr != nil {
		t.Errorf("mid-run GetBlackboardState: %v", probeErr)
	} else if !hasFactContent(probe, "The E2E fact body") {
		t.Errorf("mid-run blackboard state does not contain the stored fact (facts=%d): UI shows the fact as missing while the tool reported success", factCount(probe))
	}

	// Post-completion read (what the panel shows after the run ends).
	final, err := manager.GetBlackboardState(info.ID)
	if err != nil {
		t.Fatalf("post-run GetBlackboardState: %v", err)
	}
	if !hasFactContent(final.TaskState, "The E2E fact body") {
		t.Errorf("post-run blackboard state does not contain the stored fact (facts=%d)", factCount(final.TaskState))
	}
}

func hasFactContent(state *core.TaskState, content string) bool {
	if state == nil {
		return false
	}
	for _, f := range state.Facts {
		if strings.Contains(f.Content, content) {
			return true
		}
	}
	return false
}

func factCount(state *core.TaskState) int {
	if state == nil {
		return -1
	}
	return len(state.Facts)
}
