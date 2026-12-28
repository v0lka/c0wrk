package prompts

import (
	"strings"
	"testing"
)

// TestSubstituteWaitingDirective_States pins every style × advertised-set
// combination: the guidance names exactly the wait tools the run advertises,
// and the placeholder line is removed (with its blank lines collapsed) when
// none is advertised.
func TestSubstituteWaitingDirective_States(t *testing.T) {
	cases := []struct {
		name              string
		text              string
		wait, delegations bool
		want              []string
		wantAbsent        []string
		wantExact         string
	}{
		{
			name: "section: both", text: "before\n\n{waiting_section}\n\nafter", wait: true, delegations: true,
			want:       []string{"## Waiting\n\nTo pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened."},
			wantAbsent: []string{"{waiting_section}"},
		},
		{
			name: "section: wait only", text: "before\n\n{waiting_section}\n\nafter", wait: true,
			wantExact: "before\n\n## Waiting\n\nTo pause use `wait(seconds)` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened.\n\nafter",
		},
		{
			name: "section: none removes the line and collapses blanks", text: "before\n\n{waiting_section}\n\nafter",
			wantExact: "before\n\nafter",
		},
		{
			// The collapse is LOCAL to the removal: an unrelated blank-line run
			// elsewhere in the prompt must survive untouched.
			name: "section: none leaves unrelated blank runs alone", text: "a\n\n\nb\n\n{waiting_section}\n\nafter",
			wantExact: "a\n\n\nb\n\nafter",
		},
		{
			name: "labeled bullet: both", text: "- keep\n{waiting_directive}\n- next", wait: true, delegations: true,
			wantExact: "- keep\n- **Waiting:** to pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened.\n- next",
		},
		{
			name: "labeled bullet: none", text: "- keep\n{waiting_directive}\n- next",
			wantExact: "- keep\n- next",
		},
		{
			name: "e2s bullet: both", text: "- keep\n{waiting_bullet}\n- next", wait: true, delegations: true,
			wantExact: "- keep\n- To pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened.\n- next",
		},
		{
			name: "e2s bullet: wait only", text: "- keep\n{waiting_bullet}\n- next", wait: true,
			wantExact: "- keep\n- To pause use `wait(seconds)` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened.\n- next",
		},
		{
			name: "e2s bullet: delegations only", text: "- keep\n{waiting_bullet}\n- next", delegations: true,
			wantExact: "- keep\n- To wait for async delegations use `wait_for_one` / `wait_for_all` — never run `sleep` through the shell tool. The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened.\n- next",
		},
		{
			name: "e2s bullet: none", text: "- keep\n{waiting_bullet}\n- next",
			wantExact: "- keep\n- next",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SubstituteWaitingDirective(tc.text, tc.wait, tc.delegations)
			if tc.wantExact != "" && got != tc.wantExact {
				t.Fatalf("SubstituteWaitingDirective = %q, want %q", got, tc.wantExact)
			}
			for _, want := range tc.want {
				if !strings.Contains(got, want) {
					t.Errorf("result %q lacks %q", got, want)
				}
			}
			for _, absent := range tc.wantAbsent {
				if strings.Contains(got, absent) {
					t.Errorf("result %q must not contain %q", got, absent)
				}
			}
		})
	}
}

// TestSubstituteWaitingDirective_NoPlaceholderPassThrough pins the specialized
// directives' path: text without a placeholder is returned unchanged.
func TestSubstituteWaitingDirective_NoPlaceholderPassThrough(t *testing.T) {
	text := "# Goal Verification Agent\n\nUse delegate."
	if got := SubstituteWaitingDirective(text, false, false); got != text {
		t.Fatalf("placeholder-free text changed: %q", got)
	}
	if HasWaitingPlaceholder(text) {
		t.Fatal("HasWaitingPlaceholder must be false for placeholder-free text")
	}
}

// TestEmbeddedPrompts_CarryWaitingPlaceholder pins the single-source rule: each
// of the four agent-facing prompts carries exactly one waiting placeholder of
// the layout it uses, and none of them hardcodes the prose any more — the
// sentence lives in waiting_directive.go so it can follow the advertised set.
func TestEmbeddedPrompts_CarryWaitingPlaceholder(t *testing.T) {
	cases := map[string]string{
		"OrchestratorSystem":     WaitingSectionPlaceholder,
		"OrchestratorSystemLite": WaitingLabeledBulletPlaceholder,
		"E2SSystem":              WaitingBulletPlaceholder,
		"E2SSystemLite":          WaitingBulletPlaceholder,
	}
	values := map[string]string{
		"OrchestratorSystem":     OrchestratorSystem,
		"OrchestratorSystemLite": OrchestratorSystemLite,
		"E2SSystem":              E2SSystem,
		"E2SSystemLite":          E2SSystemLite,
	}
	for name, want := range cases {
		value := values[name]
		total := 0
		for _, ph := range WaitingPlaceholderLines {
			total += strings.Count(value, ph)
		}
		if total != 1 || !strings.Contains(value, want) {
			t.Errorf("%s: want exactly one %q placeholder, got %d placeholder(s) total", name, want, total)
		}
		if strings.Contains(value, "wait(seconds)") {
			t.Errorf("%s hardcodes the waiting prose — it must render from the advertised set via the placeholder", name)
		}
	}
}

// TestWaitingDirective_NamesTheToolsItRenders pins the rendered guidance's
// key phrases (#19): every variant forbids the shell sleep, the wait variants
// name `wait(seconds)`, the delegation variants name both settle waits.
func TestWaitingDirective_NamesTheToolsItRenders(t *testing.T) {
	const never = "never run `sleep` through the shell tool"
	for _, style := range WaitingPlaceholderLines {
		both := SubstituteWaitingDirective(style, true, true)
		waitOnly := SubstituteWaitingDirective(style, true, false)
		delOnly := SubstituteWaitingDirective(style, false, true)
		for _, got := range []string{both, waitOnly, delOnly} {
			if !strings.Contains(got, never) {
				t.Errorf("%s: %q lacks the shell-sleep prohibition", style, got)
			}
		}
		for _, got := range []string{both, waitOnly} {
			if !strings.Contains(got, "`wait(seconds)`") {
				t.Errorf("%s: %q lacks wait(seconds)", style, got)
			}
		}
		for _, got := range []string{both, delOnly} {
			if !strings.Contains(got, "`wait_for_one` / `wait_for_all`") {
				t.Errorf("%s: %q lacks the settle waits", style, got)
			}
		}
		if strings.Contains(waitOnly, "wait_for_one") || strings.Contains(delOnly, "wait(seconds)") {
			t.Errorf("%s: a tool the run lacks must not be named (waitOnly=%q delOnly=%q)", style, waitOnly, delOnly)
		}
	}
}

// TestWaitingDirective_StatesTheUserInterrupt pins the prompt-side half of
// the WaitInterrupter contract: every advertised variant (each style × each
// non-empty set) states that the user can end a wait early and that the
// result marks it as not an error, so an "Interrupted by the user" result is
// never mistaken for a failure.
func TestWaitingDirective_StatesTheUserInterrupt(t *testing.T) {
	const want = "The user can end a wait early; the result then says so and marks it as not an error"
	for _, style := range WaitingPlaceholderLines {
		for _, tc := range []struct{ wait, delegations bool }{
			{true, true}, {true, false}, {false, true},
		} {
			got := SubstituteWaitingDirective(style, tc.wait, tc.delegations)
			if !strings.Contains(got, want) {
				t.Errorf("style %s advertised wait=%v delegations=%v: %q lacks the user-interrupt clause", style, tc.wait, tc.delegations, got)
			}
		}
	}
}

// TestGoalReDerivation_MandatesBlockingDelegation pins the verifier-side half
// of the async lifecycle: the re_derivation verifier holds `delegate` but,
// by spec, none of the settle waits — so its directive must require a
// BLOCKING delegation and say why, or an async run could never be awaited.
func TestGoalReDerivation_MandatesBlockingDelegation(t *testing.T) {
	for name, value := range map[string]string{"GoalReDerivation": GoalReDerivation, "GoalReDerivationLite": GoalReDerivationLite} {
		if !strings.Contains(value, "`mode: \"blocking\"`") || !strings.Contains(value, "wait_for_one") {
			t.Errorf("%s must mandate a blocking delegation and name the missing settle waits", name)
		}
	}
}
