package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// --- validateVerificationGrant (the fail-closed half) ---

// verificationGrantCase is one (tools value, want error?) row shared by the
// sink- and mark-shaped contexts.
type verificationGrantCase struct {
	name    string
	tools   any
	wantErr []string // substrings the error must name; empty = must pass
}

// verificationGrantCases pins the guard's contract: an EXPLICIT request for
// more than the verification set fails closed with an actionable message,
// while write-free requests (and an omitted tools field) pass — their launch
// narrows the resolved grant anyway (resolveTaskTools' clamp).
var verificationGrantCases = []verificationGrantCase{
	{
		name:    "array with local-write",
		tools:   []any{"local-read", "local-write"},
		wantErr: []string{`task "d1"`, "local-write", "read-only", "verification pass"},
	},
	{
		name:    "array with remote-write underscore spelling",
		tools:   []any{"remote_read", "remote_write"},
		wantErr: []string{`task "d1"`, "remote-write", "read-only", "verification pass"},
	},
	{
		name:    "all preset",
		tools:   "all",
		wantErr: []string{`task "d1"`, `"all"`, "read-only", "verification pass"},
	},
	{
		name:    "empty string alias of all",
		tools:   "",
		wantErr: []string{`task "d1"`, "read-only"},
	},
	{
		name:    "read-only preset passes",
		tools:   "read-only",
		wantErr: nil,
	},
	{
		name:    "write-free array passes",
		tools:   []any{"local-read", "execute"},
		wantErr: nil,
	},
	{
		name:    "omitted tools passes (launch clamps)",
		tools:   nil,
		wantErr: nil,
	},
	{
		name:    "unknown tokens pass here (general validation owns them)",
		tools:   []any{"local-read", "not-a-group"},
		wantErr: nil,
	},
}

func TestValidateVerificationGrant_SinkContext(t *testing.T) {
	for _, tc := range verificationGrantCases {
		t.Run(tc.name, func(t *testing.T) {
			tasks := []DelegationTask{{ID: "d1", Summary: "s", Task: "do work", Tools: tc.tools}}
			err := validateVerificationGrant(tasks)
			checkVerificationGrantResult(t, err, tc)
		})
	}
}

// checkVerificationGrantResult asserts one row's outcome.
func checkVerificationGrantResult(t *testing.T, err error, tc verificationGrantCase) {
	t.Helper()
	if tc.wantErr == nil {
		if err != nil {
			t.Fatalf("write-free request must pass, got error: %v", err)
		}
		return
	}
	if err == nil {
		t.Fatalf("explicit write request must fail closed, got nil")
	}
	for _, want := range tc.wantErr {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q must name %q", err.Error(), want)
		}
	}
}

// --- delegate Execute: the guard fires only under sink/mark, before launch ---

// recordingLauncher is a DelegationLauncher stub that records every Launch
// call — the guard must refuse a write-grant request BEFORE any launch.
type recordingLauncher struct {
	launches [][]DelegationTask
}

func (l *recordingLauncher) Launch(ctx context.Context, tasks []DelegationTask, registry *DelegationRegistry) []DelegationResult {
	l.launches = append(l.launches, tasks)
	out := make([]DelegationResult, 0, len(tasks))
	for _, t := range tasks {
		out = append(out, DelegationResult{ID: t.ID, Status: DelegationStatusCompleted, Output: "ok"})
	}
	return out
}

func (l *recordingLauncher) CompletedStep(id string) (DelegationCompletedStep, bool) {
	return DelegationCompletedStep{}, false
}

// delegateExecuteForGrant runs one delegate call with the given context and
// tools value, returning the tool result and whether the launcher ran.
func delegateExecuteForGrant(ctx context.Context, t *testing.T, toolsVal any) (sdktools.ToolResult, bool) {
	t.Helper()
	reg := NewDelegationRegistry()
	launcher := &recordingLauncher{}
	ctx = WithDelegationLauncher(WithDelegationRegistry(ctx, reg), launcher)
	input, err := json.Marshal(map[string]any{
		"tasks": []map[string]any{{
			"id":      "d1",
			"summary": "s",
			"task":    "do work",
			"tools":   toolsVal,
		}},
	})
	if err != nil {
		t.Fatalf("marshal input: %v", err)
	}
	res, err := NewDelegateTool().Execute(ctx, input)
	if err != nil {
		t.Fatalf("delegate Execute: %v", err)
	}
	return res, len(launcher.launches) > 0
}

// TestDelegateExecute_VerificationSinkRefusesWriteGrant pins the fail-closed
// behavior end-to-end at the tool surface: a delegate call whose context
// carries the verifier's VerificationSink (the verifier's own delegate call,
// re_derivation mode) and an explicit write-group request is refused with an
// invalid_call result BEFORE any subagent launches.
func TestDelegateExecute_VerificationSinkRefusesWriteGrant(t *testing.T) {
	ctx := WithVerificationSink(context.Background(), &verifSink{})
	res, launched := delegateExecuteForGrant(ctx, t, []any{"local-read", "local-write"})
	if launched {
		t.Fatal("a refused write-grant delegation must never reach the launcher")
	}
	if !res.IsError {
		t.Fatalf("result must be an error result, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("ErrorKind = %v, want ToolErrorInvalidCall (argument-contract violation, ADR-137)", res.ErrorKind)
	}
	for _, want := range []string{"delegate validation failed", "local-write", "read-only"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("refusal %q must name %q", res.Content, want)
		}
	}
}

// TestDelegateExecute_VerificationMarkRefusesWriteGrant pins the transitive
// mandate: a delegate call carrying the verification-delegation MARK (a child
// deeper in the verifier's delegation tree re-delegating) is refused the same
// way — the sink is already stripped from the child's context, the mark is
// what carries the read-only mandate downward.
func TestDelegateExecute_VerificationMarkRefusesWriteGrant(t *testing.T) {
	ctx := WithVerificationDelegation(context.Background())
	res, launched := delegateExecuteForGrant(ctx, t, []any{"remote-write"})
	if launched {
		t.Fatal("a refused write-grant delegation must never reach the launcher")
	}
	if !res.IsError || !strings.Contains(res.Content, "remote-write") {
		t.Fatalf("result = %+v, want an invalid_call error naming remote-write", res)
	}
}

// TestDelegateExecute_VerificationContextAllowsReadonlyGrant pins the
// positive path: under the verifier's sink a read-only grant validates and
// reaches the launcher — the guard refuses write capability, not delegation.
func TestDelegateExecute_VerificationContextAllowsReadonlyGrant(t *testing.T) {
	ctx := WithVerificationSink(context.Background(), &verifSink{})
	res, launched := delegateExecuteForGrant(ctx, t, "read-only")
	if !launched {
		t.Fatalf("a read-only grant must reach the launcher, got result %+v", res)
	}
	if res.IsError {
		t.Errorf("read-only delegation result must not be an error, got %+v", res)
	}
}

// TestDelegateExecute_OrdinaryContextUnaffected is the regression acceptance
// criterion: WITHOUT a verification context (no sink, no mark — the plain
// Conductor's delegate call) the same explicit write-group request launches
// as it always did.
func TestDelegateExecute_OrdinaryContextUnaffected(t *testing.T) {
	res, launched := delegateExecuteForGrant(context.Background(), t, []any{"local-read", "local-write"})
	if !launched {
		t.Fatalf("ordinary Conductor delegation with write groups must launch, got result %+v", res)
	}
	if res.IsError {
		t.Errorf("ordinary delegation result must not be an error, got %+v", res)
	}
}

// --- verification-delegation mark plumbing ---

// TestVerificationDelegationContext pins the mark's round-trip.
func TestVerificationDelegationContext(t *testing.T) {
	if VerificationDelegationFrom(context.Background()) {
		t.Error("empty context must not carry the verification-delegation mark")
	}
	ctx := WithVerificationDelegation(context.Background())
	if !VerificationDelegationFrom(ctx) {
		t.Error("WithVerificationDelegation did not round-trip the mark")
	}
}
