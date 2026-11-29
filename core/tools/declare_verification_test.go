package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/goal"
	sdktools "github.com/v0lka/sp4rk/tools"
)

// verifSink is a minimal VerificationSink for testing declare_verification.
// (A separate type from goal_tools_test.go's memSink to keep the two sinks
// independent in the same package.)
type verifSink struct{ outcome *VerificationOutcome }

func (s *verifSink) Declare(v VerificationOutcome) { s.outcome = &v }
func (s *verifSink) Last() *VerificationOutcome    { return s.outcome }

// --- registration / policy ---

func TestDeclareVerification_DefaultPolicy(t *testing.T) {
	if got := NewDeclareVerificationTool().DefaultPolicy(); got != sdktools.PolicyAlwaysAllow {
		t.Errorf("DefaultPolicy = %v, want PolicyAlwaysAllow", got)
	}
}

func TestDeclareVerification_NameAndSchema(t *testing.T) {
	tool := NewDeclareVerificationTool()
	if tool.Name() != "declare_verification" {
		t.Errorf("Name = %q, want declare_verification", tool.Name())
	}
	// Schema must require confirmed + reason and describe an evidence array.
	s := string(tool.InputSchema())
	for _, want := range []string{`"confirmed"`, `"blocked"`, `"reason"`, `"evidence"`, `"required"`} {
		if !strings.Contains(s, want) {
			t.Errorf("schema missing %q", want)
		}
	}
}

// --- happy path ---

func TestDeclareVerification_ConfirmedWithEvidence(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Confirmed: true,
		Reason:    "all tests pass",
		Evidence:  []goal.GoalEvidence{{Type: goal.EvidenceTypeTestOutput, Ref: "go test ./...", Summary: "PASS"}},
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sink.Last() == nil || !sink.Last().Confirmed {
		t.Errorf("sink outcome = %+v, want confirmed", sink.Last())
	}
	if !strings.Contains(res.Content, "CONFIRMED") {
		t.Errorf("expected CONFIRMED confirmation, got %q", res.Content)
	}
}

func TestDeclareVerification_NotConfirmed(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{Confirmed: false, Reason: "tests fail"})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if sink.Last() == nil || sink.Last().Confirmed {
		t.Errorf("sink outcome = %+v, want not confirmed", sink.Last())
	}
	if sink.Last().Blocked {
		t.Errorf("sink outcome = %+v, a plain reject must not carry blocked", sink.Last())
	}
	if !strings.Contains(res.Content, "NOT CONFIRMED") {
		t.Errorf("expected NOT CONFIRMED confirmation, got %q", res.Content)
	}
}

// --- blocked verdict (unachievable as formulated) ---

// TestDeclareVerification_BlockedWithReason pins the blocked happy path: the
// verdict is recorded with Blocked=true (and Confirmed=false), the transcript
// echo names it, and optional evidence rides the outcome.
func TestDeclareVerification_BlockedWithReason(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Blocked: true,
		Reason:  "the condition requires the 'production' and 'no-changes' states simultaneously — contradictory criteria",
		Evidence: []goal.GoalEvidence{
			{Type: goal.EvidenceTypeQualitative, Ref: "goal condition", Summary: "criteria 1 and 2 are mutually exclusive"},
		},
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	out := sink.Last()
	if out == nil || !out.Blocked || out.Confirmed {
		t.Errorf("sink outcome = %+v, want blocked (and not confirmed)", out)
	}
	if !strings.Contains(res.Content, "BLOCKED") {
		t.Errorf("expected BLOCKED confirmation, got %q", res.Content)
	}
	if !strings.Contains(res.Content, "contradictory criteria") {
		t.Errorf("expected the reason to ride the echo, got %q", res.Content)
	}
}

// TestDeclareVerification_BlockedWithoutEvidenceAllowed pins that a blocked
// verdict does NOT carry the confirmed-verdict evidence mandate: the
// unachievability finding lives in the reason; evidence is optional.
func TestDeclareVerification_BlockedWithoutEvidenceAllowed(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Blocked: true,
		Reason:  "meeting the condition requires deploying to an external cluster the workspace cannot reach",
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Errorf("blocked without evidence must be accepted (the reason carries the finding), got %q", res.Content)
	}
	if sink.Last() == nil || !sink.Last().Blocked {
		t.Errorf("sink outcome = %+v, want blocked", sink.Last())
	}
}

// TestDeclareVerification_BlockedWithoutReasonRejected pins the reason
// mandate: a blocked verdict without a reason is INVALID — the reason is what
// the verdict message (chat row, trajectory, user) is built from, and "the
// goal is blocked" with no unachievability named is not actionable.
func TestDeclareVerification_BlockedWithoutReasonRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	for _, reason := range []string{"", "   "} {
		input, _ := json.Marshal(declareVerificationInput{Blocked: true, Reason: reason})

		res, err := tool.Execute(ctx, input)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !res.IsError || !strings.Contains(res.Content, "blocked=true requires a non-empty reason") {
			t.Errorf("expected blocked-without-reason rejection, got %q (IsError=%v)", res.Content, res.IsError)
		}
	}
	if sink.Last() != nil {
		t.Errorf("rejected verdict must not be recorded in the sink, got %+v", sink.Last())
	}
}

// TestDeclareVerification_BlockedWithIncompleteEvidenceRejected pins that any
// evidence a blocked verdict DOES cite must be complete — the entries ride the
// verdict message, so an empty ref/summary would render a dead reference.
func TestDeclareVerification_BlockedWithIncompleteEvidenceRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)

	input, _ := json.Marshal(declareVerificationInput{
		Blocked:  true,
		Reason:   "contradictory criteria",
		Evidence: []goal.GoalEvidence{{Type: "file", Ref: " ", Summary: "criteria"}},
	})
	res, _ := tool.Execute(ctx, input)
	if !res.IsError || !strings.Contains(res.Content, "incomplete") {
		t.Errorf("expected incomplete-evidence rejection, got %q (IsError=%v)", res.Content, res.IsError)
	}
	if sink.Last() != nil {
		t.Errorf("no verdict should have been recorded in the sink, got %+v", sink.Last())
	}
}

// TestDeclareVerification_ConfirmedAndBlockedMutuallyExclusive pins the
// fail-closed mutual exclusion: the two fields assert opposite verdicts about
// the same claim, and an input carrying both is rejected before any state
// changes.
func TestDeclareVerification_ConfirmedAndBlockedMutuallyExclusive(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Confirmed: true,
		Blocked:   true,
		Reason:    "both at once",
		Evidence:  []goal.GoalEvidence{{Type: goal.EvidenceTypeFile, Ref: "x", Summary: "y"}},
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "mutually exclusive") {
		t.Errorf("expected mutual-exclusion rejection, got %q (IsError=%v)", res.Content, res.IsError)
	}
	if sink.Last() != nil {
		t.Errorf("rejected verdict must not be recorded in the sink, got %+v", sink.Last())
	}
}

// TestDeclareVerification_BlockedUnknownValueFailsClosed pins the fail-closed
// input parse: a non-boolean value for blocked (or confirmed) is a parse
// error, never a silently-defaulted one — an unrecognized verdict value can
// never reach the sink.
func TestDeclareVerification_BlockedUnknownValueFailsClosed(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)

	for _, raw := range []string{
		`{"blocked": "yes", "reason": "x"}`,
		`{"blocked": "maybe", "reason": "x"}`,
		`{"blocked": 1, "reason": "x"}`,
		`{"confirmed": "true", "blocked": "false", "reason": "x"}`,
	} {
		res, err := tool.Execute(ctx, json.RawMessage(raw))
		if err != nil {
			t.Fatalf("raw %s: unexpected Go error: %v", raw, err)
		}
		if !res.IsError || !strings.Contains(res.Content, "parse") {
			t.Errorf("raw %s: expected parse-error ToolResult (fail-closed), got %q (IsError=%v)", raw, res.Content, res.IsError)
		}
	}
	if sink.Last() != nil {
		t.Errorf("no verdict should have been recorded in the sink, got %+v", sink.Last())
	}
}

// --- evidence mandate (confirmed requires concrete evidence) ---

func TestDeclareVerification_ConfirmedWithoutEvidenceRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{Confirmed: true, Reason: "done"})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError {
		t.Errorf("confirmed=true without evidence should be rejected (IsError=true), got %q", res.Content)
	}
	if sink.Last() != nil {
		t.Errorf("rejected verdict must not be recorded in the sink, got %+v", sink.Last())
	}
}

func TestDeclareVerification_ConfirmedWithIncompleteEvidenceRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)

	cases := []struct {
		name string
		ev   goal.GoalEvidence
	}{
		{"empty type", goal.GoalEvidence{Type: "  ", Ref: "main.go", Summary: "impl"}},
		{"empty ref", goal.GoalEvidence{Type: "file", Ref: "  ", Summary: "impl"}},
		{"empty summary", goal.GoalEvidence{Type: "file", Ref: "main.go", Summary: "  "}},
		{"all blank object", goal.GoalEvidence{Type: " ", Ref: " ", Summary: " "}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			input, _ := json.Marshal(declareVerificationInput{
				Confirmed: true,
				Reason:    "done",
				Evidence:  []goal.GoalEvidence{c.ev},
			})
			res, _ := tool.Execute(ctx, input)
			if !res.IsError || !strings.Contains(res.Content, "incomplete") {
				t.Errorf("expected incomplete-evidence rejection, got %q (IsError=%v)", res.Content, res.IsError)
			}
		})
	}
	if sink.Last() != nil {
		t.Errorf("no verdict should have been recorded in the sink, got %+v", sink.Last())
	}
}

// --- no sink in context (no-op outside a verification pass) ---

func TestDeclareVerification_NoSinkInContext(t *testing.T) {
	tool := NewDeclareVerificationTool()
	input, _ := json.Marshal(declareVerificationInput{Confirmed: false, Reason: "n/a"})
	res, err := tool.Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "no verification sink") {
		t.Errorf("expected no-sink error, got %q (IsError=%v)", res.Content, res.IsError)
	}
}

// --- malformed input ---

func TestDeclareVerification_MalformedInput(t *testing.T) {
	tool := NewDeclareVerificationTool()
	ctx := WithVerificationSink(context.Background(), &verifSink{})
	res, err := tool.Execute(ctx, json.RawMessage(`{not json`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	// ParseInputError returns a ToolResult with IsError=true, not a Go error.
	if !res.IsError || !strings.Contains(res.Content, "parse") {
		t.Errorf("expected parse-error ToolResult, got %q (IsError=%v)", res.Content, res.IsError)
	}
}

// --- context plumbing round-trip ---

func TestVerificationSinkContextPlumbing(t *testing.T) {
	bg := context.Background()
	if got := VerificationSinkFrom(bg); got != nil {
		t.Errorf("VerificationSinkFrom(empty ctx) = %v, want nil", got)
	}
	s := &verifSink{}
	ctx := WithVerificationSink(bg, s)
	if got := VerificationSinkFrom(ctx); got != s {
		t.Errorf("VerificationSinkFrom did not round-trip the same sink")
	}
}

// --- sink contract: Last returns nil until a declaration ---

func TestVerificationSink_LastIsNilBeforeDeclare(t *testing.T) {
	s := &verifSink{}
	if s.Last() != nil {
		t.Fatal("expected nil before any declaration")
	}
	s.Declare(VerificationOutcome{Confirmed: true, Reason: "ok"})
	if s.Last() == nil || !s.Last().Confirmed {
		t.Errorf("Last = %+v after Declare, want a confirmed outcome", s.Last())
	}
}
