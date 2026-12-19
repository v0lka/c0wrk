package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// This file pins the delegate duplicate guard on a RESUMED Conductor run:
// the run's registry is seeded with the resume wave's settled units
// (SeedSettledDelegations, ADR-158 §2), so a re-delegation of a wave-settled
// id meets TWO guards. The blackboard-aware duplicate guard must win — the
// id is refused with the "already completed earlier in this task … its
// output is on the blackboard (read_step_output)" message and replayed for
// dependents — never the generic "already exists in this Conductor run"
// validation refusal, which would pre-empt it and drop the read_step_output
// hint. An id that is merely registered (live work of this run) and has no
// blackboard settlement is still a validation collision.

// settledReplayLauncher replays del_x from the blackboard and must never
// launch anything.
type settledReplayLauncher struct {
	launched int
}

func (l *settledReplayLauncher) Launch(_ context.Context, _ []DelegationTask, _ *DelegationRegistry) []DelegationResult {
	l.launched++
	return nil
}

func (l *settledReplayLauncher) CompletedStep(id string) (DelegationCompletedStep, bool) {
	if id == "del_x" {
		return DelegationCompletedStep{Output: "x done"}, true
	}
	return DelegationCompletedStep{}, false
}

func delegateCall(t *testing.T, ids ...string) json.RawMessage {
	t.Helper()
	tasks := make([]DelegationTask, 0, len(ids))
	for _, id := range ids {
		tasks = append(tasks, DelegationTask{ID: id, Summary: "s " + id, Task: "do " + id})
	}
	raw, err := json.Marshal(delegateInput{Tasks: tasks})
	if err != nil {
		t.Fatalf("marshal delegate input: %v", err)
	}
	return raw
}

func TestDelegateExecute_SeededSettledIdReachesBlackboardDuplicateGuard(t *testing.T) {
	registry := NewDelegationRegistry()
	SeedSettledDelegations(registry, SettledByID{
		"del_x": {ID: "del_x", Summary: "s del_x", Status: DelegationStatusCompleted, Output: "x done"},
	})
	launcher := &settledReplayLauncher{}
	ctx := WithDelegationRegistry(context.Background(), registry)
	ctx = WithDelegationLauncher(ctx, launcher)

	res, err := NewDelegateTool().Execute(ctx, delegateCall(t, "del_x", "del_fresh"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if res.IsError {
		// The guard's refusal is per-task (a failed DelegationResult in the
		// call's result listing), never a call-level error: the fresh sibling
		// still launches.
		t.Fatalf("a call mixing a replayed id with fresh work must not fail as a whole: %+v", res)
	}
	if strings.Contains(res.Content, "already exists in this Conductor run") {
		t.Errorf("the seeded settled id was refused by the generic validation collision instead of the duplicate guard:\n%s", res.Content)
	}
	for _, want := range []string{"### del_x", "already completed earlier in this task", "read_step_output"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("duplicate-guard refusal lacks %q:\n%s", want, res.Content)
		}
	}
	// The seeded entry is what dependents resolve — never re-run.
	if d := registry.Get("del_x"); d == nil || d.Status != DelegationStatusCompleted || d.Output != "x done" {
		t.Errorf("the seeded entry must survive the refusal, got %+v", d)
	}
}

func TestDelegateExecute_SeededIdWithoutBlackboardSettlementIsStillACollision(t *testing.T) {
	registry := NewDelegationRegistry()
	// A live entry of THIS run (registered, never settled) — not replayable
	// from the blackboard, so the collision rejection stands.
	if err := registry.RegisterTask(DelegationTask{ID: "del_live", Summary: "s", Task: "do"}); err != nil {
		t.Fatalf("RegisterTask: %v", err)
	}
	launcher := &settledReplayLauncher{}
	ctx := WithDelegationRegistry(context.Background(), registry)
	ctx = WithDelegationLauncher(ctx, launcher)

	res, err := NewDelegateTool().Execute(ctx, delegateCall(t, "del_live"))
	if err != nil {
		t.Fatalf("Execute: %v", err)
	}
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall || !strings.Contains(res.Content, "already exists in this Conductor run") {
		t.Errorf("a live registered id must be refused as a validation collision, got %+v", res)
	}
	if launcher.launched != 0 {
		t.Errorf("a refused call launched %d time(s)", launcher.launched)
	}
	// The exemption never widens into accepting a duplicate WITHIN the call.
	if err := validateDelegationTasks([]DelegationTask{
		{ID: "del_x", Summary: "s", Task: "do"}, {ID: "del_x", Summary: "s", Task: "do"},
	}, NewDelegationRegistry(), nil, nil, withSettledOnBlackboard(func(string) bool { return true })); err == nil || !strings.Contains(err.Error(), "duplicate task id") {
		t.Errorf("an in-call duplicate must still be rejected even for a settled id, got %v", err)
	}
}
