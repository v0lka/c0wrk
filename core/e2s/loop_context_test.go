package e2s

// The E2S loop's dispatch context must carry the session ignore checker: the
// loop dispatches every action through the real ToolRegistry with a child of
// its Run context, so the registry's .aiignore gate (ADR-162) can only hold if
// the checker survives that derivation.

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// contextRideChecker is an identity-only checker: it carries no rules, so the
// test asserts the INSTANCE survived the dispatch derivation.
type contextRideChecker struct{}

func (contextRideChecker) Ignored(string, bool) bool           { return false }
func (contextRideChecker) IgnoredByAIIgnore(string, bool) bool { return false }

// checkerCapturingRegistry records the ignore checker present on each
// dispatch context, then delegates to the canned mock registry.
type checkerCapturingRegistry struct {
	mockRegistry
	checker sdktools.IgnoreChecker
}

func (r *checkerCapturingRegistry) Execute(ctx context.Context, name string, input json.RawMessage) (sdktools.ToolResult, error) {
	r.checker = sdktools.IgnoreCheckerFrom(ctx)
	return r.mockRegistry.Execute(ctx, name, input)
}

// TestRun_DispatchContextKeepsIgnoreChecker pins the E2S boundary: the action
// dispatch context still carries the checker the task context carried.
func TestRun_DispatchContextKeepsIgnoreChecker(t *testing.T) {
	checker := contextRideChecker{}
	parent := sdktools.WithIgnoreChecker(context.Background(), checker)

	caller := &scriptedCaller{responses: []*llm.ChatResponse{
		stepResponse(`{}`, "read_file", `{"path":"secrets/token"}`),
		stepResponse(`{}`, "finish", `{"answer":"done"}`),
	}}
	reg := &checkerCapturingRegistry{}
	loop := New(caller, reg, nil, testConfig())

	if _, err := loop.Run(parent); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if reg.checker == nil {
		t.Fatal("the E2S dispatch context dropped the ignore checker — an E2S action would read .aiignore-excluded paths")
	}
	if reg.checker != checker {
		t.Errorf("dispatch checker = %T, want the parent's %T", reg.checker, checker)
	}
}
