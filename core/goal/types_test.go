package goal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestGoalStatus_IsTerminal(t *testing.T) {
	cases := []struct {
		status GoalStatus
		want   bool
	}{
		{StatusActive, false},
		{StatusBlockedIdle, false},
		{StatusMet, true},
		{StatusExhausted, true},
		{StatusCancelled, true},
	}
	for _, tc := range cases {
		if got := tc.status.IsTerminal(); got != tc.want {
			t.Errorf("%q.IsTerminal() = %v, want %v", tc.status, got, tc.want)
		}
	}
}

func TestGoalBudget_IsUnlimited(t *testing.T) {
	cases := []struct {
		name string
		b    GoalBudget
		want bool
	}{
		{"all zero", GoalBudget{}, true},
		{"only turns set", GoalBudget{MaxTurns: 5}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.b.IsUnlimited(); got != tc.want {
				t.Errorf("IsUnlimited() = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestNormalizeVerificationMode_DefaultsEmptyToExecutable(t *testing.T) {
	got, err := NormalizeVerificationMode("")
	if err != nil {
		t.Fatalf("empty mode returned error: %v", err)
	}
	if got != VerificationModeExecutable {
		t.Errorf("empty mode = %q, want %q", got, VerificationModeExecutable)
	}
}

func TestNormalizeVerificationMode_PassThroughKnownValues(t *testing.T) {
	cases := []struct {
		name string
		mode string
	}{
		{"executable", VerificationModeExecutable},
		{"re_derivation", VerificationModeReDerivation},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := NormalizeVerificationMode(tc.mode)
			if err != nil {
				t.Fatalf("%q returned error: %v", tc.mode, err)
			}
			if got != tc.mode {
				t.Errorf("NormalizeVerificationMode(%q) = %q, want %q", tc.mode, got, tc.mode)
			}
		})
	}
}

func TestNormalizeVerificationMode_RejectsUnknownValue(t *testing.T) {
	got, err := NormalizeVerificationMode("bogus")
	if err == nil {
		t.Fatalf("expected error for unknown mode, got %q", got)
	}
	if got != "" {
		t.Errorf("unknown mode should return empty string, got %q", got)
	}
}

func TestGoalState_VerificationModeRoundTripsJSON(t *testing.T) {
	original := GoalState{
		Condition:        "done",
		VerifyClause:     "tests pass",
		VerificationMode: VerificationModeReDerivation,
		Status:           StatusActive,
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var restored GoalState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.VerificationMode != VerificationModeReDerivation {
		t.Errorf("VerificationMode did not round-trip: got %q, want %q",
			restored.VerificationMode, VerificationModeReDerivation)
	}
}

// TestGoalRejection_FindingsRoundTripsJSON pins the persistence contract for
// structured findings: GoalState persists as one JSON document (the session
// store marshals it verbatim into task_goal_state and unmarshals it on
// resume), so a journal entry carrying findings must survive the round-trip
// field-for-field — the resumed loop's verdict message renders the same
// checklist the pre-pause run produced.
func TestGoalRejection_FindingsRoundTripsJSON(t *testing.T) {
	at := time.Unix(1724073600, 0)
	original := GoalState{
		Condition:        "search works",
		VerifyClause:     "go test ./...",
		VerificationMode: VerificationModeExecutable,
		Status:           StatusActive,
		Rejections: []GoalRejection{{
			Attempt: 2,
			Reason:  "the empty-query path fails",
			Evidence: []GoalEvidence{
				{Type: EvidenceTypeCommand, Ref: "go test ./...", Summary: "1 test failed"},
			},
			Findings: []GoalFinding{
				{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
				{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior", Expected: ""},
			},
			At: at,
		}},
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var restored GoalState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(restored.Rejections) != 1 {
		t.Fatalf("len(Rejections) = %d, want 1", len(restored.Rejections))
	}
	r := restored.Rejections[0]
	if r.Attempt != 2 || r.Reason != "the empty-query path fails" {
		t.Errorf("journal entry header did not round-trip: attempt=%d reason=%q", r.Attempt, r.Reason)
	}
	want := []GoalFinding{
		{ID: "F1", Ref: "api/search.go", Summary: "returns 500 on an empty query", Expected: "200 with an empty result set"},
		{ID: "F2", Ref: "api/search_test.go", Summary: "no test pins the empty-query behavior"},
	}
	if len(r.Findings) != len(want) {
		t.Fatalf("len(Findings) = %d, want %d", len(r.Findings), len(want))
	}
	for i, f := range r.Findings {
		if f != want[i] {
			t.Errorf("Findings[%d] = %+v, want %+v (F2's empty Expected must round-trip as empty, not lost)", i, f, want[i])
		}
	}
}

// TestGoalRejection_FindingsOmittedWhenEmpty pins the additive wire shape: a
// findings-less journal entry marshals WITHOUT a findings key — persisted
// states from before the field existed (and prose-only rejections after it)
// keep their exact bytes, and older readers never see a null placeholder.
func TestGoalRejection_FindingsOmittedWhenEmpty(t *testing.T) {
	data, err := json.Marshal(GoalRejection{Attempt: 1, Reason: "prose only", At: time.Unix(1724073600, 0)})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "findings") {
		t.Errorf("findings-less rejection marshaled with a findings key: %s", data)
	}

	// Decoding a pre-findings JSON document leaves the field nil (absent is
	// "no findings", never an error).
	var restored GoalRejection
	if err := json.Unmarshal([]byte(`{"attempt":1,"reason":"old shape","at":"2026-08-19T12:00:00Z"}`), &restored); err != nil {
		t.Fatalf("unmarshal legacy shape: %v", err)
	}
	if restored.Findings != nil {
		t.Errorf("legacy rejection decoded with findings = %+v, want nil", restored.Findings)
	}
}

// TestGoalState_RemediationRoundTripsJSON pins the persistence contract for
// the remediation state: GoalState persists as one JSON document (the session
// store marshals it verbatim into task_goal_state and unmarshals it on
// resume), so the directive installed by a pre-pause rejection must survive
// the round-trip field-for-field — the resumed loop's first iteration threads
// exactly the directive the pre-pause run built.
func TestGoalState_RemediationRoundTripsJSON(t *testing.T) {
	original := GoalState{
		Condition:        "search works",
		VerifyClause:     "go test ./...",
		VerificationMode: VerificationModeExecutable,
		Status:           StatusActive,
		TurnCount:        2,
		Rejections:       []GoalRejection{{Attempt: 2, Reason: "the empty-query path fails"}},
		Remediation: &GoalRemediation{
			Attempt: 2,
			Message: "REMEDIATION iteration for this goal: the independent verifier rejected your last finish report (attempt 2).",
		},
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var restored GoalState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.Remediation == nil {
		t.Fatal("Remediation did not survive the round-trip (nil)")
	}
	if restored.Remediation.Attempt != 2 {
		t.Errorf("Remediation.Attempt = %d, want 2", restored.Remediation.Attempt)
	}
	if restored.Remediation.Message != original.Remediation.Message {
		t.Errorf("Remediation.Message did not round-trip verbatim:\n got %q\nwant %q",
			restored.Remediation.Message, original.Remediation.Message)
	}
}

// TestGoalState_RemediationOmittedWhenNil pins the additive wire shape: a
// remediation-less goal state marshals WITHOUT a remediation key — persisted
// states from before the field existed keep their exact bytes, and older
// readers never see a null placeholder. Decoding a pre-remediation JSON
// document leaves the field nil (absent is "no directive", never an error).
func TestGoalState_RemediationOmittedWhenNil(t *testing.T) {
	data, err := json.Marshal(GoalState{Condition: "done", VerifyClause: "tests pass", Status: StatusActive})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "remediation") {
		t.Errorf("remediation-less state marshaled with a remediation key: %s", data)
	}

	// Decoding a pre-remediation JSON document leaves the field nil.
	var restored GoalState
	if err := json.Unmarshal([]byte(`{"condition":"old shape","verify_clause":"tests pass","status":"active"}`), &restored); err != nil {
		t.Fatalf("unmarshal legacy shape: %v", err)
	}
	if restored.Remediation != nil {
		t.Errorf("legacy state decoded with Remediation = %+v, want nil", restored.Remediation)
	}
}

func TestGoalState_TurnScopeCarryRoundTripsJSON(t *testing.T) {
	original := GoalState{
		Condition:        "search works",
		VerifyClause:     "go test ./...",
		VerificationMode: VerificationModeExecutable,
		Status:           StatusActive,
		TurnCount:        2,
		TurnScopeCarry: &GoalTurnScopeCarry{
			Paths:      []string{"/ws/core/a.go", "/ws/core/b.go"},
			Incomplete: true,
			BashUsed:   true,
			GitUsable:  false,
		},
	}

	data, err := json.Marshal(original)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}

	var restored GoalState
	if err := json.Unmarshal(data, &restored); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if restored.TurnScopeCarry == nil {
		t.Fatal("TurnScopeCarry did not survive the round-trip (nil)")
	}
	got := restored.TurnScopeCarry
	if len(got.Paths) != 2 || got.Paths[0] != "/ws/core/a.go" || got.Paths[1] != "/ws/core/b.go" {
		t.Errorf("TurnScopeCarry.Paths = %v, want the two carried paths", got.Paths)
	}
	if !got.Incomplete || !got.BashUsed || got.GitUsable {
		t.Errorf("TurnScopeCarry flags = (incomplete=%v, bash=%v, git=%v), want (true, true, false)",
			got.Incomplete, got.BashUsed, got.GitUsable)
	}
}

// TestGoalState_TurnScopeCarryOmittedWhenNil pins the additive wire shape: a
// carry-less goal state marshals WITHOUT a turn_scope_carry key — persisted
// states from before the field existed keep their exact bytes, and older
// readers never see a null placeholder. Decoding a pre-carry JSON document
// leaves the field nil (absent is "no carry", never an error).
func TestGoalState_TurnScopeCarryOmittedWhenNil(t *testing.T) {
	data, err := json.Marshal(GoalState{Condition: "done", VerifyClause: "tests pass", Status: StatusActive})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(data), "turn_scope_carry") {
		t.Errorf("carry-less state marshaled with a turn_scope_carry key: %s", data)
	}

	// Decoding a pre-carry JSON document leaves the field nil.
	var restored GoalState
	if err := json.Unmarshal([]byte(`{"condition":"old shape","verify_clause":"tests pass","status":"active"}`), &restored); err != nil {
		t.Fatalf("unmarshal legacy shape: %v", err)
	}
	if restored.TurnScopeCarry != nil {
		t.Errorf("legacy state decoded with TurnScopeCarry = %+v, want nil", restored.TurnScopeCarry)
	}
}

func ExampleGoalBudget_IsUnlimited() {
	fmt.Println(GoalBudget{}.IsUnlimited())
	fmt.Println(GoalBudget{MaxTurns: 5}.IsUnlimited())
	// Output:
	// true
	// false
}

func ExampleNormalizeVerificationMode() {
	for _, mode := range []string{"", "executable", "re_derivation", "bogus"} {
		got, err := NormalizeVerificationMode(mode)
		fmt.Printf("%q -> %q, err=%v\n", mode, got, err != nil)
	}
	// Output:
	// "" -> "executable", err=false
	// "executable" -> "executable", err=false
	// "re_derivation" -> "re_derivation", err=false
	// "bogus" -> "", err=true
}
