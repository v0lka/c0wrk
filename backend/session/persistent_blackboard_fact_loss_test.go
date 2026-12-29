package session

import (
	"testing"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// Reproduction of the reported bug: an agent's store_fact call succeeds ("Fact
// stored with keywords: ...") yet the fact never shows up in the blackboard UI.
//
// The UI refreshes from SQLite on the blackboard_updated event, which
// PersistentBlackboard emits only when the write actually landed. This test
// pins the lifecycle contract: writes that arrive AFTER a terminal finalizer
// (CompleteTask/FailTask/CancelTask shut the persistence worker down) must
// still persist AND still notify — or the tool's success message is a lie.

// recordingFactStore is a TaskPersistence double that durably records facts
// per task (a map keyed by taskID), mimicking SQLite SaveFacts/LoadFacts.
type recordingFactStore struct {
	mockTaskPersistence
	facts map[string][]conductor.Fact
}

func (s *recordingFactStore) PersistFacts(taskID string, facts []conductor.Fact) error {
	if s.facts == nil {
		s.facts = make(map[string][]conductor.Fact)
	}
	s.facts[taskID] = append([]conductor.Fact(nil), facts...)
	return nil
}

func (s *recordingFactStore) LoadFactsForTask(taskID string) []conductor.Fact {
	return s.facts[taskID]
}

func (s *recordingFactStore) LoadTaskState(taskID string) (*core.TaskState, error) {
	return &core.TaskState{TaskID: taskID}, nil
}

func TestPersistentBlackboard_StoreFact_AfterTerminalFinalizer(t *testing.T) {
	store := &recordingFactStore{}
	pb := NewPersistentBlackboard("task-post-finalizer", "session-1", store, testLogger(nil))

	notified := 0
	pb.SetOnChanged(func(changeType string) {
		if changeType == "fact" {
			notified++
		}
	})

	pb.SetOriginalRequest("do work")

	// Fact 1: stored while the run is live — lands and notifies.
	pb.StoreFact(conductor.Fact{Keywords: []string{"a", "b", "c"}, Content: "fact one", Author: "main"})
	if got := len(store.LoadFactsForTask("task-post-finalizer")); got != 1 {
		t.Fatalf("fact one: persisted facts = %d, want 1", got)
	}
	if notified != 1 {
		t.Fatalf("fact one: notifications = %d, want 1", notified)
	}

	// The task settles (async work may still be in flight — e.g. a background
	// delegation storing its findings after the mainline finished).
	pb.CompleteTask(1)

	// Fact 2: stored AFTER the terminal finalizer. The store_fact tool reports
	// success unconditionally, so this fact MUST land in the store and MUST
	// notify, or the UI shows a fact the agent believes it saved — and the
	// fact is lost entirely on the next restore.
	pb.StoreFact(conductor.Fact{Keywords: []string{"d", "e", "f"}, Content: "fact two", Author: "async"})

	if got := len(store.LoadFactsForTask("task-post-finalizer")); got != 2 {
		t.Errorf("fact two: persisted facts = %d, want 2 — the post-finalizer write was silently dropped", got)
	}
	if notified != 2 {
		t.Errorf("fact two: notifications = %d, want 2 — the UI never learns about the post-finalizer fact", notified)
	}

	// And the in-memory view must agree with the store (what the next
	// continuation restore would re-hydrate).
	if got := len(pb.GetFacts()); got != 2 {
		t.Errorf("in-memory facts = %d, want 2", got)
	}
}
