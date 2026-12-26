package conductor

import (
	"context"
	"errors"
	"strings"
	"testing"

	agent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/fl1nt/llm"
)

// pendingRegistry is a minimal PendingDelegations with a fixed pending list.
type pendingRegistry struct{ ids []string }

func (p pendingRegistry) ListPending() []string { return p.ids }

// TestPendingDelegationsGuardError_NamesWaitTools pins the finish-join
// guard's recovery recipe: the wait tools are the primary join path, ahead of
// read_step_output, with cancel_delegation as the explicit opt-out.
func TestPendingDelegationsGuardError_NamesWaitTools(t *testing.T) {
	err := pendingDelegationsGuardError([]string{"sub-1", "sub-2"})
	if err == nil {
		t.Fatal("expected a non-nil guard error")
	}
	msg := err.Error()
	for _, want := range []string{
		"2 pending async delegation(s)",
		"sub-1, sub-2",
		"wait_for_all(delegates=[...])",
		"wait_for_one(delegate_id)",
		"read_step_output",
		"cancel_delegation",
	} {
		if !strings.Contains(msg, want) {
			t.Errorf("guard error missing %q:\n%s", want, msg)
		}
	}
	// The wait tools come BEFORE read_step_output in the recipe.
	if strings.Index(msg, "wait_for_all(delegates=[...])") > strings.Index(msg, "read_step_output") {
		t.Errorf("wait_for_all must be named before read_step_output:\n%s", msg)
	}
}

// TestConductor_Run_FinishGuardNudgeNamesWaitTools drives the real wiring: a
// finish issued while an async delegation is pending is rejected by the
// conductor's finish-join guard, the run continues, and the injected nudge
// the model sees names the wait tools.
func TestConductor_Run_FinishGuardNudgeNamesWaitTools(t *testing.T) {
	fakeCM := newCondFakeCM()
	cfg := ConductorConfig{
		LLM: &condMockLLM{responses: []*llm.ChatResponse{
			condFinishResponse("all done", "the answer"),
		}},
		Tools: condMockTools{},
		ContextFactory: func(_ string, _ llm.ModelMetadata, _ string, _ ...PruningOverride) agent.ContextManager {
			return fakeCM
		},
		SystemPrompt: func(_ context.Context, _ string, _ llm.ModelMetadata) string { return "system prompt" },
		MaxSteps:     10,
	}
	cond := NewConductor(cfg)

	ctx := WithDelegationRegistry(context.Background(), pendingRegistry{ids: []string{"sub-1"}})
	result, err := cond.Run(ctx, "do something", NewMapBlackboard(), nil, &agent.NoopEvents{}, "sliding_window")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil {
		t.Fatal("expected a non-nil result")
	}
	var nudge string
	for _, s := range result.Steps {
		if strings.Contains(s.UserNudge, "pending async delegation") {
			nudge = s.UserNudge
			break
		}
	}
	if nudge == "" {
		t.Fatalf("expected the finish guard's rejection as a nudge step, steps=%+v", result.Steps)
	}
	for _, want := range []string{"If your toolset includes them", "wait_for_all(delegates=[...])", "wait_for_one(delegate_id)", "Otherwise use read_step_output", "sub-1"} {
		if !strings.Contains(nudge, want) {
			t.Errorf("finish-guard nudge missing %q:\n%s", want, nudge)
		}
	}
}

// TestComposeFinishGuard pins the composition contract (ConductorConfig.
// FinishGuard): the pending-async join check runs FIRST and its recipe wins
// while delegations are in flight (the host predicate is not even consulted);
// once nothing is pending the host's predicate decides; a nil host leaves the
// guard exactly the pre-composition join check.
func TestComposeFinishGuard(t *testing.T) {
	hostErr := errors.New("declare a verdict through declare_verification before finishing")
	pending := WithDelegationRegistry(context.Background(), pendingRegistry{ids: []string{"sub-1"}})
	none := WithDelegationRegistry(context.Background(), pendingRegistry{})

	t.Run("nil host, nothing pending → accepted", func(t *testing.T) {
		if err := composeFinishGuard(nil)(none); err != nil {
			t.Fatalf("guard = %v, want nil", err)
		}
	})
	t.Run("nil host, pending → the join recipe", func(t *testing.T) {
		err := composeFinishGuard(nil)(pending)
		if err == nil || !strings.Contains(err.Error(), "1 pending async delegation(s)") {
			t.Fatalf("guard = %v, want the pending-delegations recipe", err)
		}
	})
	t.Run("host rejects, nothing pending → the host's error is the nudge", func(t *testing.T) {
		err := composeFinishGuard(func(context.Context) error { return hostErr })(none)
		if !errors.Is(err, hostErr) {
			t.Fatalf("guard = %v, want the host predicate's error", err)
		}
	})
	t.Run("host passes, nothing pending → accepted", func(t *testing.T) {
		err := composeFinishGuard(func(context.Context) error { return nil })(none)
		if err != nil {
			t.Fatalf("guard = %v, want nil", err)
		}
	})
	t.Run("pending → the join recipe wins and the host predicate is not consulted", func(t *testing.T) {
		consulted := false
		host := func(context.Context) error { consulted = true; return hostErr }
		err := composeFinishGuard(host)(pending)
		if err == nil || !strings.Contains(err.Error(), "pending async delegation") {
			t.Fatalf("guard = %v, want the pending-delegations recipe ahead of the host predicate", err)
		}
		if consulted {
			t.Fatal("the host predicate ran while delegations were pending — the join recipe must be the nudge then")
		}
	})
}

// TestConductor_Run_HostFinishGuardNudgeReachesTheModel drives the real
// wiring end to end: a host predicate configured through
// ConductorConfig.FinishGuard rejects the first finish, the executor injects
// the host's message as a nudge step, and the run accepts the second finish
// once the predicate passes — the host gate is a nudge-and-retry exactly like
// the join guard it is composed with.
func TestConductor_Run_HostFinishGuardNudgeReachesTheModel(t *testing.T) {
	fakeCM := newCondFakeCM()
	cfg := ConductorConfig{
		LLM: &condMockLLM{responses: []*llm.ChatResponse{
			condFinishResponse("all done", "the answer"),
			condFinishResponse("all done", "the answer"),
		}},
		Tools: condMockTools{},
		ContextFactory: func(_ string, _ llm.ModelMetadata, _ string, _ ...PruningOverride) agent.ContextManager {
			return fakeCM
		},
		SystemPrompt: func(_ context.Context, _ string, _ llm.ModelMetadata) string { return "system prompt" },
		MaxSteps:     10,
	}
	var finishes int
	cfg.FinishGuard = func(context.Context) error {
		finishes++
		if finishes == 1 {
			return errors.New("declare a verdict through declare_verification — confirmed, rejected, or blocked — before finishing")
		}
		return nil
	}
	cond := NewConductor(cfg)

	result, err := cond.Run(context.Background(), "do something", NewMapBlackboard(), nil, &agent.NoopEvents{}, "sliding_window")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if result == nil || result.Status != ExecutionStatusSuccess {
		t.Fatalf("result = %+v, want a successful finish once the host predicate passed", result)
	}
	if finishes != 2 {
		t.Fatalf("finish guard consulted %d times, want 2 (rejected, then accepted)", finishes)
	}
	var nudges int
	for _, s := range result.Steps {
		if strings.Contains(s.UserNudge, "declare a verdict through declare_verification") {
			nudges++
		}
	}
	if nudges != 1 {
		t.Fatalf("expected exactly one host-guard nudge step, got %d (steps=%+v)", nudges, result.Steps)
	}
}
