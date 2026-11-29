package prompts

import (
	"strings"

	"github.com/v0lka/c0wrk/core/goal"
)

// GoalDerivationBiasPlaceholder is the stable marker in goal_derivation.md
// (and its Lite variant) where the accepted goal suggestion's predicted
// verification mode lands as an ADVISORY note. The marker sits right after the
// verification-mode choice step: a biased derivation is nudged toward the
// predicted mode, never away from it, and the note never overrides the
// derivation agent's own investigation or the user's propose_goal sign-off
// edit. specs/domains/goal-mode.md (suggested activation).
const GoalDerivationBiasPlaceholder = "{verification_mode_bias}"

// goalDerivationReDerivationBiasNote is the advisory note rendered at the bias
// placeholder when the accepted suggestion predicted re_derivation — the only
// shape the goal-suggestion gate offers, hence the only note that exists.
const goalDerivationReDerivationBiasNote = "**Advisory — verification-mode prior from the accepted suggestion.** " +
	"The request that started this run was classified as goal-suited with a `re_derivation`-shaped finish line, and the user accepted that framing. " +
	"Prefer `re_derivation` for the verification_mode UNLESS your code investigation proves a runnable predicate — a test, command, or build whose exit code settles the condition in one shot. " +
	"This is a prior drawn from the request's wording, not a verdict: the user can still edit the mode at the propose_goal sign-off."

// GoalDerivationModeBiasNote renders the advisory note for the biased
// verification mode. Only re_derivation renders a note (it is the only shape
// the goal-suggestion gate accepts, and the bias exists to pull the derivation
// TOWARD re_derivation, never away from it); executable, empty, and unknown
// modes render "" — the directive keeps its published shape.
func GoalDerivationModeBiasNote(mode string) string {
	if mode != goal.VerificationModeReDerivation {
		return ""
	}
	return goalDerivationReDerivationBiasNote
}

// GoalDerivationSubstituteBias resolves the {verification_mode_bias} marker in
// a goal-derivation directive: a recognized bias renders its advisory note at
// the marker, every other value (including the empty no-bias case) strips the
// marker. A text without the marker passes through unchanged, so directives
// that predate the marker substitute cleanly.
// See specs/domains/goal-mode.md (suggested activation — derivation bias).
func GoalDerivationSubstituteBias(text, bias string) string {
	note := GoalDerivationModeBiasNote(bias)
	if note == "" {
		return strings.ReplaceAll(text, GoalDerivationBiasPlaceholder, "")
	}
	return strings.ReplaceAll(text, GoalDerivationBiasPlaceholder, note)
}
