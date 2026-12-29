package session

import (
	"context"
	"reflect"
	"testing"
	"time"
)

// TestAgentMentions_SQLiteReplaceAndCascade: the set is replaced per request,
// cascades with its task, and is deliberately NOT copied by a fork (nor by an
// export, which mirrors the fork's table set).
func TestAgentMentions_SQLiteReplaceAndCascade(t *testing.T) {
	store, sessionID, cleanup := setupTestStoreWithSession(t)
	t.Cleanup(cleanup)
	store.db.SetMaxOpenConns(1)
	ctx := context.Background()
	if err := store.SaveTask(ctx, TaskRecord{ID: "task", SessionID: sessionID, OriginalRequest: "work", Status: "paused", CreatedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	adapter := NewTaskStoreAdapter(store)
	assertNames := func(taskID string, want []string) {
		t.Helper()
		got, err := adapter.LoadAgentMentions(ctx, taskID)
		if err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("LoadAgentMentions(%q) = (%v,%v), want %v,nil", taskID, got, err, want)
		}
	}
	assertNames("task", nil)
	if err := adapter.PersistAgentMentions(ctx, "task", []string{"reviewer", "acp-worker", "reviewer"}); err != nil {
		t.Fatal(err)
	}
	assertNames("task", []string{"acp-worker", "reviewer"})
	// Replace, not union: the set belongs to the latest request.
	if err := adapter.PersistAgentMentions(ctx, "task", []string{"other"}); err != nil {
		t.Fatal(err)
	}
	assertNames("task", []string{"other"})
	if err := adapter.PersistAgentMentions(ctx, "task", nil); err != nil {
		t.Fatal(err)
	}
	assertNames("task", nil)
	if err := adapter.PersistAgentMentions(ctx, "missing", []string{"a"}); err == nil {
		t.Error("PersistAgentMentions(missing parent) = nil, want FK error")
	}

	if err := adapter.PersistAgentMentions(ctx, "task", []string{"acp-worker"}); err != nil {
		t.Fatal(err)
	}
	fork, err := store.ForkSession(ctx, sessionID, nil)
	if err != nil {
		t.Fatalf("ForkSession(%q) = %v, want nil", sessionID, err)
	}
	forkTask, err := store.GetLatestTaskID(ctx, fork.ID)
	if err != nil || forkTask == "" || forkTask == "task" {
		t.Fatalf("GetLatestTaskID(fork) = (%q,%v), want remapped task", forkTask, err)
	}
	assertNames(forkTask, nil)
	assertNames("task", []string{"acp-worker"})
	if _, err := store.db.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sessionID); err != nil {
		t.Fatal(err)
	}
	assertNames("task", nil)
}
