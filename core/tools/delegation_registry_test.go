package tools

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/agents"
)

func TestDelegationRegistry_RegisterAndStart(t *testing.T) {
	r := NewDelegationRegistry()
	if err := r.Register("del_1", "test", nil, "blocking"); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	if err := r.Register("del_1", "test", nil, "blocking"); err == nil {
		t.Error("expected error for duplicate ID")
	}

	r.Start("del_1", nil)
	d := r.Get("del_1")
	if d == nil {
		t.Fatal("expected delegation to exist")
	}
	if d.Status != DelegationStatusRunning {
		t.Errorf("expected running, got %s", d.Status)
	}
}

func TestDelegationRegistry_Complete(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Start("del_1", nil)
	r.Complete("del_1", "output", nil, nil)

	d := r.Get("del_1")
	if d.Status != DelegationStatusCompleted {
		t.Errorf("expected completed, got %s", d.Status)
	}
	if d.Output != "output" {
		t.Errorf("expected output 'output', got %q", d.Output)
	}
}

func TestDelegationRegistry_CompleteWithError(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Start("del_1", nil)
	r.Complete("del_1", "", errors.New("boom"), nil)

	d := r.Get("del_1")
	if d.Status != DelegationStatusFailed {
		t.Errorf("expected failed, got %s", d.Status)
	}
}

func TestDelegationRegistry_Cancel(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "async")
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start("del_1", cancel)

	r.Cancel("del_1")
	d := r.Get("del_1")
	if d.Status != DelegationStatusCancelled {
		t.Errorf("expected cancelled, got %s", d.Status)
	}
}

func TestDelegationRegistry_CancelDoesNotOverwriteComplete(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Start("del_1", nil)
	r.Complete("del_1", "done", nil, nil)

	r.Cancel("del_1")
	d := r.Get("del_1")
	if d.Status != DelegationStatusCompleted {
		t.Errorf("expected completed (cancel after complete is no-op), got %s", d.Status)
	}
}

func TestDelegationRegistry_CompleteDoesNotOverwriteCancelled(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "async")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start("del_1", cancel)

	r.Cancel("del_1")
	r.Complete("del_1", "", ctx.Err(), nil)

	d := r.Get("del_1")
	if d.Status != DelegationStatusCancelled {
		t.Errorf("expected cancelled (complete after cancel preserves cancelled), got %s", d.Status)
	}
}

func TestDelegationRegistry_ListPending(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	_ = r.Register("del_2", "test", nil, "blocking")
	r.Start("del_1", nil)
	r.Complete("del_1", "done", nil, nil)

	pending := r.ListPending()
	if len(pending) != 1 {
		t.Fatalf("expected 1 pending, got %d", len(pending))
	}
	if pending[0] != "del_2" {
		t.Errorf("expected del_2, got %s", pending[0])
	}
}

func TestDelegationRegistry_IsCompleted(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	if r.IsCompleted("del_1") {
		t.Error("expected not completed before Complete")
	}
	r.Complete("del_1", "", nil, nil)
	if !r.IsCompleted("del_1") {
		t.Error("expected completed after Complete")
	}
	if r.IsCompleted("nonexistent") {
		t.Error("expected false for nonexistent")
	}
}

func TestDelegationRegistry_GetReturnsCopy(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Complete("del_1", "original", nil, []agent.Step{{Thought: "step1"}})

	d1 := r.Get("del_1")
	d1.Output = "mutated"

	d2 := r.Get("del_1")
	if d2.Output != "original" {
		t.Errorf("Get returned a pointer to internal state — mutation leaked: got %q, want %q", d2.Output, "original")
	}
}

func TestDelegationRegistry_Depth(t *testing.T) {
	r := NewDelegationRegistry()
	if r.Depth() != 0 {
		t.Errorf("expected depth 0, got %d", r.Depth())
	}
	child := NewDelegationRegistryWithDepth(1)
	if child.Depth() != 1 {
		t.Errorf("expected depth 1, got %d", child.Depth())
	}
}

func TestValidateDelegationTasks_AsyncDep(t *testing.T) {
	r := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "A", Summary: "async task", Task: "do stuff", Mode: "async"},
		{ID: "B", Summary: "blocking dep", Task: "do more", Mode: "blocking", DependsOn: []string{"A"}},
	}
	err := validateDelegationTasks(tasks, r, nil, nil)
	if err == nil {
		t.Fatal("expected error for depending on async task")
	}
}

func TestValidateDelegationTasks_Cycle(t *testing.T) {
	r := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "A", Summary: "task A", Task: "do stuff", DependsOn: []string{"B"}},
		{ID: "B", Summary: "task B", Task: "do stuff", DependsOn: []string{"A"}},
	}
	err := validateDelegationTasks(tasks, r, nil, nil)
	if err == nil {
		t.Fatal("expected cycle error")
	}
}

func TestDetectDelegationCycle_NoFalsePositive(t *testing.T) {
	r := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "A", Summary: "root", Task: "do stuff"},
		{ID: "B", Summary: "child", Task: "do stuff", DependsOn: []string{"A"}},
		{ID: "C", Summary: "child2", Task: "do stuff", DependsOn: []string{"A"}},
	}
	if cycle := detectDelegationCycle(tasks, r); cycle != "" {
		t.Errorf("expected no cycle, got %s", cycle)
	}
}

func TestDelegationRegistry_All(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "task 1", nil, "blocking")
	_ = r.Register("del_2", "task 2", nil, "async")
	_ = r.Register("del_3", "task 3", nil, "blocking")
	// A rejected duplicate registration must not corrupt the order tracking.
	if err := r.Register("del_1", "dup", nil, "blocking"); err == nil {
		t.Fatal("expected error for duplicate ID")
	}
	r.Complete("del_2", "done", nil, nil)

	all := r.All()
	if len(all) != 3 {
		t.Fatalf("expected 3, got %d", len(all))
	}
	want := []string{"del_1", "del_2", "del_3"}
	for i, id := range want {
		if all[i].ID != id {
			t.Errorf("All must preserve insertion order: got all[%d].ID=%q, want %q", i, all[i].ID, id)
		}
	}
}

func TestDelegationRegistry_ContextInjection(t *testing.T) {
	r := NewDelegationRegistry()
	ctx := WithDelegationRegistry(context.Background(), r)
	if DelegationRegistryFrom(ctx) != r {
		t.Error("registry not found in context")
	}
	if DelegationRegistryFrom(context.Background()) != nil {
		t.Error("expected nil for context without registry")
	}
}

func TestDelegationRegistry_CancelNilCancelFunc(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Start("del_1", nil)
	r.Cancel("del_1")
	d := r.Get("del_1")
	if d.Status != DelegationStatusCancelled {
		t.Errorf("expected cancelled, got %s", d.Status)
	}
}

func TestDelegationRegistry_StartedAt(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "test", nil, "blocking")
	r.Start("del_1", nil)
	d := r.Get("del_1")
	if d.StartedAt.IsZero() {
		t.Error("expected non-zero StartedAt")
	}
	r.Complete("del_1", "", nil, nil)
	d = r.Get("del_1")
	if d.CompletedAt.IsZero() {
		t.Error("expected non-zero CompletedAt")
	}
	_ = time.Now // keep import
}

// --- validateDelegationTasks agent-profile checks ---

// testAgentProfileForTools builds an *agents.Agent for validation tests.
func testAgentProfileForTools(name string) *agents.Agent {
	return &agents.Agent{Metadata: agents.AgentMetadata{Name: name}, Body: "b"}
}

func TestValidateDelegationTasks_UnknownAgentRejected(t *testing.T) {
	r := NewDelegationRegistry()
	resolver := AgentResolver(func(name string) (*agents.Agent, bool) {
		if name == "real" {
			return testAgentProfileForTools("real"), true
		}
		return nil, false
	})
	tasks := []DelegationTask{
		{ID: "A", Summary: "s", Task: "do work", Agent: "ghost"},
	}
	err := validateDelegationTasks(tasks, r, resolver, nil)
	if err == nil {
		t.Fatal("expected error for unknown agent")
	}
	if !strings.Contains(err.Error(), "unknown agent") {
		t.Errorf("error should mention unknown agent, got: %v", err)
	}
}

func TestValidateDelegationTasks_KnownAgentAccepted(t *testing.T) {
	r := NewDelegationRegistry()
	resolver := AgentResolver(func(name string) (*agents.Agent, bool) {
		return testAgentProfileForTools("real"), true
	})
	tasks := []DelegationTask{
		{ID: "A", Summary: "s", Task: "do work", Agent: "real"},
	}
	if err := validateDelegationTasks(tasks, r, resolver, nil); err != nil {
		t.Fatalf("known agent must be accepted, got: %v", err)
	}
}

func TestValidateDelegationTasks_AgentWithoutResolverRejected(t *testing.T) {
	r := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "A", Summary: "s", Task: "do work", Agent: "x"},
	}
	err := validateDelegationTasks(tasks, r, nil, nil)
	if err == nil {
		t.Fatal("expected error when agent requested with no resolver")
	}
	if !strings.Contains(err.Error(), "no agent resolver") {
		t.Errorf("error should mention missing resolver, got: %v", err)
	}
}

func TestValidateDelegationTasks_NoAgentUnchangedWithoutResolver(t *testing.T) {
	r := NewDelegationRegistry()
	tasks := []DelegationTask{
		{ID: "A", Summary: "s", Task: "do work"},
	}
	// No agent field → resolver never consulted, accepted without one.
	if err := validateDelegationTasks(tasks, r, nil, nil); err != nil {
		t.Fatalf("no-agent task must pass without resolver, got: %v", err)
	}
}

// --- Registry wake-up signal (StateChanged) ---

// assertOpen fails when the channel has already closed.
func assertOpen(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
		t.Fatalf("%s: channel already closed", what)
	default:
	}
}

// assertClosed fails when the channel is still open (non-blocking probe —
// the signal is a channel close, so a closed channel reads immediately).
func assertClosed(t *testing.T, ch <-chan struct{}, what string) {
	t.Helper()
	select {
	case <-ch:
	default:
		t.Fatalf("%s: channel still open — the transition did not signal", what)
	}
}

// TestDelegationRegistry_StateChangedNotFiredByRegisterOrStart pins the
// negative half: neither registration nor the running flip settles anything
// a waiter is waiting on, so the channel taken before them stays open.
func TestDelegationRegistry_StateChangedNotFiredByRegisterOrStart(t *testing.T) {
	r := NewDelegationRegistry()
	before := r.StateChanged()
	if err := r.Register("del_1", "s", nil, "async"); err != nil {
		t.Fatalf("Register: %v", err)
	}
	assertOpen(t, before, "after Register")
	_, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start("del_1", cancel)
	assertOpen(t, before, "after Start")
}

// TestDelegationRegistry_StateChangedFiresOnComplete: Complete closes the
// channel every waiter holds and installs a fresh open one — so a waiter
// wakes once, and the next transition has a channel to close.
func TestDelegationRegistry_StateChangedFiresOnComplete(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "s", nil, "async")
	r.Start("del_1", nil)
	before := r.StateChanged()
	r.Complete("del_1", "out", nil, nil)
	assertClosed(t, before, "after Complete")
	after := r.StateChanged()
	assertOpen(t, after, "fresh channel after Complete")
	// The next transition closes the fresh one too (exactly once per call).
	r.Complete("del_1", "out again", nil, nil)
	assertClosed(t, after, "after the second Complete")
}

// TestDelegationRegistry_StateChangedFiresOnCompletePaused: a cooperative
// pause is a terminal transition for a waiter and must wake it.
func TestDelegationRegistry_StateChangedFiresOnCompletePaused(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "s", nil, "async")
	r.Start("del_1", nil)
	before := r.StateChanged()
	r.CompletePaused("del_1", "partial", nil)
	assertClosed(t, before, "after CompletePaused")
	assertOpen(t, r.StateChanged(), "fresh channel after CompletePaused")
}

// TestDelegationRegistry_StateChangedFiresOnCancel: Cancel is one of the
// three settling transitions — the broadcast must cover it, including the
// path that actually invokes the stored CancelFunc.
func TestDelegationRegistry_StateChangedFiresOnCancel(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "s", nil, "async")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r.Start("del_1", cancel)
	before := r.StateChanged()
	r.Cancel("del_1")
	assertClosed(t, before, "after Cancel")
	if ctx.Err() == nil {
		t.Error("Cancel must still invoke the stored CancelFunc")
	}
	assertOpen(t, r.StateChanged(), "fresh channel after Cancel")
}

// TestDelegationRegistry_StateChangedCompleteEarlyReturnsStillNotify: the
// no-op exits (unknown id, already-terminal precedence) are exit paths too —
// a waiter parked there must not be left behind on a transition that
// touched its id's record out from under it.
func TestDelegationRegistry_StateChangedCompleteEarlyReturnsStillNotify(t *testing.T) {
	r := NewDelegationRegistry()
	unknown := r.StateChanged()
	r.Complete("missing", "x", nil, nil)
	assertClosed(t, unknown, "Complete on an unknown id")

	_ = r.Register("del_1", "s", nil, "async")
	r.Start("del_1", nil)
	r.Cancel("del_1")
	settled := r.StateChanged()
	r.Complete("del_1", "late", nil, nil) // cancelled takes precedence
	assertClosed(t, settled, "Complete on an already-terminal delegation")
	if d := r.Get("del_1"); d.Status != DelegationStatusCancelled {
		t.Errorf("precedence broken: status = %s, want cancelled", d.Status)
	}
}

// TestDelegationRegistry_StateChangedBroadcastFansOut: several waiters
// holding the same channel all wake on one transition (a close, not a send).
func TestDelegationRegistry_StateChangedBroadcastFansOut(t *testing.T) {
	r := NewDelegationRegistry()
	_ = r.Register("del_1", "s", nil, "async")
	r.Start("del_1", nil)
	ch := r.StateChanged()
	const waiters = 3
	woke := make(chan struct{}, waiters)
	for i := 0; i < waiters; i++ {
		go func() {
			<-ch
			woke <- struct{}{}
		}()
	}
	r.Cancel("del_1")
	for i := 0; i < waiters; i++ {
		select {
		case <-woke:
		case <-time.After(5 * time.Second):
			t.Fatalf("waiter %d did not wake on the broadcast", i)
		}
	}
}
