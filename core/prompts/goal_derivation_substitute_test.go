package prompts

import (
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/goal"
)

// TestGoalDerivationSubstituteBias covers the bias substitution contract for
// BOTH derivation directives: re_derivation renders the advisory note at the
// {verification_mode_bias} marker, every other bias (executable, empty,
// unknown) strips the marker, and no substitution ever leaves the raw marker
// behind. Both directives carry the marker so the verbose and Lite variants
// cannot drift.
func TestGoalDerivationSubstituteBias(t *testing.T) {
	note := GoalDerivationModeBiasNote(goal.VerificationModeReDerivation)
	if note == "" {
		t.Fatal("GoalDerivationModeBiasNote(re_derivation) = empty note, want the advisory text")
	}
	for _, directive := range []struct {
		name  string
		value string
	}{
		{"GoalDerivation", GoalDerivation},
		{"GoalDerivationLite", GoalDerivationLite},
	} {
		t.Run(directive.name, func(t *testing.T) {
			if !strings.Contains(directive.value, GoalDerivationBiasPlaceholder) {
				t.Fatalf("%s does not carry the %s substitution point", directive.name, GoalDerivationBiasPlaceholder)
			}
			biased := GoalDerivationSubstituteBias(directive.value, goal.VerificationModeReDerivation)
			if !strings.Contains(biased, note) {
				t.Error("re_derivation bias did not render the advisory note")
			}
			if strings.Contains(biased, GoalDerivationBiasPlaceholder) {
				t.Error("re_derivation bias left the raw marker behind")
			}
			for _, bias := range []string{"", goal.VerificationModeExecutable, "bogus"} {
				plain := GoalDerivationSubstituteBias(directive.value, bias)
				if strings.Contains(plain, note) {
					t.Errorf("bias %q rendered the advisory note", bias)
				}
				if strings.Contains(plain, GoalDerivationBiasPlaceholder) {
					t.Errorf("bias %q left the raw marker behind", bias)
				}
			}
		})
	}
}

// TestGoalDerivationSubstituteBias_PassesThroughMarkerlessText verifies the
// substitution is a pure marker fill — text without the marker is preserved
// verbatim, for both the fill and the strip (the goal_mode_substitute.go
// contract).
func TestGoalDerivationSubstituteBias_PassesThroughMarkerlessText(t *testing.T) {
	in := "no marker here"
	if got := GoalDerivationSubstituteBias(in, goal.VerificationModeReDerivation); got != in {
		t.Errorf("markerless text changed under the fill: %q", got)
	}
	if got := GoalDerivationSubstituteBias(in, ""); got != in {
		t.Errorf("markerless text changed under the strip: %q", got)
	}
}
