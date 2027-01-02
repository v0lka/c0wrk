package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/goal"
	sdktools "github.com/v0lka/fl1nt/tools"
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
	// Schema must require confirmed + reason and describe the evidence and
	// findings arrays.
	s := string(tool.InputSchema())
	for _, want := range []string{`"confirmed"`, `"blocked"`, `"reason"`, `"evidence"`, `"findings"`, `"required"`} {
		if !strings.Contains(s, want) {
			t.Errorf("schema missing %q", want)
		}
	}
	// The reason mandate is stated for EVERY verdict kind (ADR-161), both in
	// the schema and in the tool description the verifier reads.
	if !strings.Contains(s, "REQUIRED for every verdict kind") {
		t.Errorf("schema must state the every-kind reason mandate, got %s", s)
	}
	if !strings.Contains(tool.Description(), "REQUIRED for every verdict") || !strings.Contains(tool.Description(), "the pass cannot finish without a verdict") {
		t.Errorf("description must state the every-kind reason mandate and the no-verdict finish guard, got %s", tool.Description())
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
	if !strings.Contains(res.Content, "REJECTED (confirmed=false)") {
		t.Errorf("expected REJECTED (confirmed=false) confirmation, got %q", res.Content)
	}
	if strings.Contains(res.Content, "NOT CONFIRMED") {
		t.Errorf("a reject must be worded as the complete verdict it is, never as the unresolved-sounding NOT CONFIRMED: %q", res.Content)
	}
}

// TestDeclareVerification_EchoEndsThePass pins the echo's terminal wording for
// every verdict kind: the verdict is recorded AND the echo says the pass is
// over and names finish as the one call left — a reject is never phrased as an
// unresolved state the model might read as "try again" (the continuation the
// pass guard exists to stop).
func TestDeclareVerification_EchoEndsThePass(t *testing.T) {
	cases := []struct {
		name  string
		input declareVerificationInput
		want  []string
	}{
		{
			name:  "confirmed",
			input: declareVerificationInput{Confirmed: true, Reason: "all tests pass.", Evidence: []goal.GoalEvidence{{Type: goal.EvidenceTypeTestOutput, Ref: "go test ./...", Summary: "PASS"}}},
			want:  []string{"CONFIRMED", "all tests pass.", "The pass is complete", "call `finish`"},
		},
		{
			name:  "rejected with findings",
			input: declareVerificationInput{Confirmed: false, Reason: "F1 open", Findings: []goal.GoalFinding{{ID: "F1", Ref: "x.go", Summary: "open"}}},
			want:  []string{"REJECTED (confirmed=false)", "1 finding(s)", "complete verdict, not a request to try again", "The pass is complete", "call `finish`"},
		},
		{
			name:  "rejected prose-only",
			input: declareVerificationInput{Confirmed: false, Reason: "could not establish the condition"},
			want:  []string{"REJECTED (confirmed=false)", "complete verdict, not a request to try again", "The pass is complete", "call `finish`"},
		},
		{
			name:  "blocked",
			input: declareVerificationInput{Blocked: true, Reason: "contradictory criteria"},
			want:  []string{"BLOCKED", "contradictory criteria", "The pass is complete", "call `finish`"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewDeclareVerificationTool()
			ctx := WithVerificationSink(context.Background(), &verifSink{})
			input, err := json.Marshal(tc.input)
			if err != nil {
				t.Fatalf("marshal input: %v", err)
			}
			res, err := tool.Execute(ctx, input)
			if err != nil || res.IsError {
				t.Fatalf("Execute() = %+v, %v; want an accepted verdict", res, err)
			}
			for _, want := range tc.want {
				if !strings.Contains(res.Content, want) {
					t.Errorf("echo %q must contain %q", res.Content, want)
				}
			}
			if strings.Contains(res.Content, "NOT CONFIRMED") {
				t.Errorf("echo %q must not use the unresolved-sounding NOT CONFIRMED", res.Content)
			}
		})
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

// TestDeclareVerification_ReasonRequiredForEveryVerdictKind pins ADR-161's
// reason mandate for the two kinds that could previously go unexplained — a
// confirmed verdict and a plain rejection: an empty or whitespace reason is an
// invalid_call for both (findings or evidence beside it change nothing), the
// sink is never reached, and the pass may declare again — a complete verdict
// afterwards is recorded. (Blocked keeps its own, more specific message,
// pinned above.)
func TestDeclareVerification_ReasonRequiredForEveryVerdictKind(t *testing.T) {
	evidence := []goal.GoalEvidence{{Type: goal.EvidenceTypeTestOutput, Ref: "go test ./...", Summary: "ok"}}
	findings := []goal.GoalFinding{{ID: "F1", Ref: "a.go", Summary: "wrong"}}
	cases := []struct {
		name  string
		input declareVerificationInput
	}{
		{"confirmed with evidence but no reason", declareVerificationInput{Confirmed: true, Evidence: evidence}},
		{"confirmed with evidence but a whitespace reason", declareVerificationInput{Confirmed: true, Evidence: evidence, Reason: " \n\t"}},
		{"plain reject without a reason", declareVerificationInput{}},
		{"plain reject with findings but no reason", declareVerificationInput{Findings: findings}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tool := NewDeclareVerificationTool()
			sink := &verifSink{}
			ctx := WithVerificationSink(context.Background(), sink)
			input, _ := json.Marshal(tc.input)

			res, err := tool.Execute(ctx, input)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall || !strings.Contains(res.Content, "requires a non-empty reason for every verdict kind") {
				t.Errorf("expected the every-kind reason rejection, got %q (IsError=%v, ErrorKind=%s)", res.Content, res.IsError, res.ErrorKind)
			}
			if sink.Last() != nil {
				t.Errorf("rejected verdict must not be recorded in the sink, got %+v", sink.Last())
			}

			// The rejection is not the pass's end: a complete verdict is recorded.
			complete, _ := json.Marshal(declareVerificationInput{Reason: "the test fails", Findings: findings})
			res, err = tool.Execute(ctx, complete)
			if err != nil {
				t.Fatalf("unexpected error on the complete verdict: %v", err)
			}
			if res.IsError || sink.Last() == nil || sink.Last().Confirmed || sink.Last().Reason != "the test fails" {
				t.Errorf("a complete verdict after the rejection must be recorded, got res=%+v sink=%+v", res, sink.Last())
			}
		})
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

// --- findings (structured rejection checklist) ---

// TestDeclareVerification_RejectWithFindings pins the happy path: a reject may
// carry structured findings; each complete entry rides the outcome verbatim
// (id/ref/summary/expected) and the transcript echo counts them.
func TestDeclareVerification_RejectWithFindings(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Confirmed: false,
		Reason:    "the empty-query path fails",
		Findings: []goal.GoalFinding{
			{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
			{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
		},
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.IsError {
		t.Fatalf("reject with complete findings must be accepted, got %q", res.Content)
	}
	out := sink.Last()
	if out == nil || out.Confirmed || out.Blocked {
		t.Fatalf("sink outcome = %+v, want a plain reject", out)
	}
	if len(out.Findings) != 2 {
		t.Fatalf("len(outcome.Findings) = %d, want 2", len(out.Findings))
	}
	if out.Findings[0] != (goal.GoalFinding{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"}) {
		t.Errorf("Findings[0] = %+v, want the verbatim entry", out.Findings[0])
	}
	if out.Findings[1] != (goal.GoalFinding{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"}) {
		t.Errorf("Findings[1] = %+v, want the verbatim entry (empty expected preserved)", out.Findings[1])
	}
	if !strings.Contains(res.Content, "2 finding(s)") {
		t.Errorf("expected the echo to count the findings, got %q", res.Content)
	}
}

// TestDeclareVerification_IncompleteFindingsRejected pins the fail-closed
// findings validation on the verdict the findings are FOR (a plain reject):
// an entry missing its id, ref, or summary is rejected before any state
// change — a dead reference or an unaddressable checklist item must never
// reach the journal or the verdict message.
func TestDeclareVerification_IncompleteFindingsRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)

	cases := []struct {
		name string
		f    goal.GoalFinding
	}{
		{"empty id", goal.GoalFinding{ID: "  ", Ref: "api/search.go", Summary: "500 on empty query"}},
		{"empty ref", goal.GoalFinding{ID: "F1", Ref: "  ", Summary: "500 on empty query"}},
		{"empty summary", goal.GoalFinding{ID: "F1", Ref: "api/search.go", Summary: "  "}},
		{"all blank object", goal.GoalFinding{ID: " ", Ref: " ", Summary: " "}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			input, _ := json.Marshal(declareVerificationInput{
				Confirmed: false,
				Reason:    "not verified",
				Findings:  []goal.GoalFinding{c.f},
			})
			res, _ := tool.Execute(ctx, input)
			if !res.IsError || !strings.Contains(res.Content, "incomplete") {
				t.Errorf("expected incomplete-findings rejection, got %q (IsError=%v)", res.Content, res.IsError)
			}
		})
	}
	if sink.Last() != nil {
		t.Errorf("no verdict should have been recorded in the sink, got %+v", sink.Last())
	}
}

// TestDeclareVerification_ConfirmedWithIncompleteFindingsRejected pins that
// the findings completeness check runs for EVERY verdict a finding rides —
// confirmed included: incomplete findings on a confirmed verdict are rejected
// just like incomplete evidence.
func TestDeclareVerification_ConfirmedWithIncompleteFindingsRejected(t *testing.T) {
	tool := NewDeclareVerificationTool()
	sink := &verifSink{}
	ctx := WithVerificationSink(context.Background(), sink)
	input, _ := json.Marshal(declareVerificationInput{
		Confirmed: true,
		Reason:    "done",
		Evidence:  []goal.GoalEvidence{{Type: "file", Ref: "x", Summary: "y"}},
		Findings:  []goal.GoalFinding{{ID: "F1", Ref: " ", Summary: "stale"}},
	})

	res, err := tool.Execute(ctx, input)
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "incomplete") {
		t.Errorf("expected incomplete-findings rejection, got %q (IsError=%v)", res.Content, res.IsError)
	}
	if sink.Last() != nil {
		t.Errorf("no verdict should have been recorded in the sink, got %+v", sink.Last())
	}
}

// TestDeclareVerification_FindingsDoNotWeakenMandates pins that adding
// findings[] never relaxes the pre-existing fail-closed gates: the
// confirmed/blocked mutual exclusion, the blocked reason mandate, and the
// confirmed evidence mandate all still reject — findings presence must not
// become a side door around them.
func TestDeclareVerification_FindingsDoNotWeakenMandates(t *testing.T) {
	tool := NewDeclareVerificationTool()
	findings := []goal.GoalFinding{{ID: "F1", Ref: "api/search.go", Summary: "500 on empty query"}}

	cases := []struct {
		name   string
		input  declareVerificationInput
		wantIn string
	}{
		{
			name: "confirmed and blocked remain mutually exclusive",
			input: declareVerificationInput{
				Confirmed: true, Blocked: true, Reason: "both", Findings: findings,
				Evidence: []goal.GoalEvidence{{Type: "file", Ref: "x", Summary: "y"}},
			},
			wantIn: "mutually exclusive",
		},
		{
			name:   "blocked still requires a reason",
			input:  declareVerificationInput{Blocked: true, Reason: " ", Findings: findings},
			wantIn: "blocked=true requires a non-empty reason",
		},
		{
			name:   "confirmed still requires evidence",
			input:  declareVerificationInput{Confirmed: true, Reason: "done", Findings: findings},
			wantIn: "requires concrete evidence",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			sink := &verifSink{}
			ctx := WithVerificationSink(context.Background(), sink)
			input, _ := json.Marshal(c.input)
			res, err := tool.Execute(ctx, input)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !res.IsError || !strings.Contains(res.Content, c.wantIn) {
				t.Errorf("expected %q rejection, got %q (IsError=%v)", c.wantIn, res.Content, res.IsError)
			}
			if sink.Last() != nil {
				t.Errorf("rejected verdict must not be recorded in the sink, got %+v", sink.Last())
			}
		})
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
