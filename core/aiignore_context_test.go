package core

// The .aiignore access boundary is enforced at the registry from the SESSION
// ignore checker attached to the task context (ADR-162). The boundary holds
// on every nested execution surface only if that checker survives each
// context derivation: subagentCtx (delegates and the verifier's delegations),
// the goal verifier's own context composition, and — pinned in core/e2s — the
// E2S loop's dispatch context. These tests pin the inheritance; dropping the
// checker at any boundary would silently re-open the excluded paths there.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/v0lka/c0wrk/core/tools"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// fakeIgnoreChecker is a context-ride-along checker: it carries no rules and
// answers false to both queries, so a test can assert the checker INSTANCE
// survived a derivation (identity, not behaviour).
type fakeIgnoreChecker struct{}

func (fakeIgnoreChecker) Ignored(string, bool) bool           { return false }
func (fakeIgnoreChecker) IgnoredByAIIgnore(string, bool) bool { return false }

// TestSubagentCtxKeepsIgnoreChecker pins the delegate boundary: subagentCtx
// strips the Conductor-only values but must keep the session ignore checker,
// so a delegated subagent's file tools refuse .aiignore-excluded paths exactly
// like the Conductor's.
func TestSubagentCtxKeepsIgnoreChecker(t *testing.T) {
	checker := fakeIgnoreChecker{}
	parent := sdktools.WithIgnoreChecker(context.Background(), checker)

	sub := subagentCtx(parent)

	got := sdktools.IgnoreCheckerFrom(sub)
	if got == nil {
		t.Fatal("subagentCtx dropped the ignore checker — a delegated subagent would read .aiignore-excluded paths")
	}
	if got != checker {
		t.Errorf("subagentCtx replaced the ignore checker: got %T, want the parent's %T", got, checker)
	}

	// The redelegating boundary keeps it too (a redelegating child's own
	// delegate calls must stay behind the same boundary).
	re := (&conductorLauncher{}).redelegTaskCtx(parent, tools.NewDelegationRegistry())
	if got := sdktools.IgnoreCheckerFrom(re); got != checker {
		t.Errorf("redelegTaskCtx replaced the ignore checker: got %T, want the parent's %T", got, checker)
	}
}

// TestVerifierToolExecChainKeepsIgnoreChecker pins the goal-verifier boundary.
// runGoalVerifierPass composes its own context ON TOP of the task context
// (WithVerificationSink) and arms its tool executor through armVerifierToolExec
// — the pass guard (verifierPassGuardToolExec) outside the shell guard
// (verificationReadonlyToolExec) outside the catalog decorator
// (delegationCatalogToolExec); the checker must survive the whole chain, so
// the independent verifier cannot read an .aiignore-excluded path either.
func TestVerifierToolExecChainKeepsIgnoreChecker(t *testing.T) {
	checker := fakeIgnoreChecker{}
	inner := &stubCatalogToolExec{}

	// Armed through the production arming point, so the chain under test is
	// exactly what armVerifierToolExec installs — a hand-built fixture would
	// silently drift (keep passing against a chain that no longer exists)
	// the next time a decorator is added to the arming.
	var o Orchestrator
	deps := conductorDeps{toolExec: inner}
	o.armVerifierToolExec(&deps, []sdktools.ToolDescriptor{
		{Name: "read_file", Group: sdktools.GroupLocalRead},
	})

	// The verifier's own context derivation: the fresh sink is layered on the
	// task context, never replacing it.
	verifierCtx := sdktools.WithIgnoreChecker(context.Background(), checker)
	verifierCtx = tools.WithVerificationSink(verifierCtx, &memVerificationSink{})

	if _, err := deps.toolExec.Execute(verifierCtx, "read_file", json.RawMessage(`{"path":"x"}`)); err != nil {
		t.Fatalf("verifier chain Execute: %v", err)
	}
	if inner.lastCtx == nil {
		t.Fatal("the chain must reach the inner executor")
	}
	got := sdktools.IgnoreCheckerFrom(inner.lastCtx)
	if got == nil {
		t.Fatal("the verifier tool-exec chain dropped the ignore checker — the verifier would read .aiignore-excluded paths")
	}
	if got != checker {
		t.Errorf("the verifier tool-exec chain replaced the ignore checker: got %T, want %T", got, checker)
	}
}
