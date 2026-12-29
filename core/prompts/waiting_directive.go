package prompts

import "strings"

// The waiting guidance names tools, so it must follow the tools the run
// actually advertises: a Model Profiles narrowing without a wait pin, or
// `essential_tools.wait_tools: false`, can leave a run without `wait` /
// `wait_for_one` / `wait_for_all`, and a prompt line that tells the model to
// call an unavailable tool invites an unknown-tool invalid_call and the
// shell `sleep` the same line forbids (ADR-136,
// specs/domains/model-profiles.md). Each embedded prompt therefore carries
// ONE of the placeholders below on a line of its own, and the assembler
// resolves it with SubstituteWaitingDirective from the advertised set.
const (
	// WaitingSectionPlaceholder expands to a "## Waiting" section (header +
	// paragraph) — the verbose Conductor system prompt.
	WaitingSectionPlaceholder = "{waiting_section}"
	// WaitingLabeledBulletPlaceholder expands to a "- **Waiting:** …" bullet —
	// the Lite Conductor system prompt.
	WaitingLabeledBulletPlaceholder = "{waiting_directive}"
	// WaitingBulletPlaceholder expands to a "- …" bullet — the E2S prompts.
	WaitingBulletPlaceholder = "{waiting_bullet}"
)

// WaitingPlaceholderLines are the three placeholder spellings an embedded
// prompt may carry; each must stand alone on its line.
var WaitingPlaceholderLines = []string{
	WaitingSectionPlaceholder,
	WaitingLabeledBulletPlaceholder,
	WaitingBulletPlaceholder,
}

// waitingSentence renders the guidance for the advertised subset. Empty when
// no wait tool is advertised — the placeholder line is then removed. The
// interrupt clause is tool-agnostic: every waiting tool can be ended early
// by a user action, the result says so, and it is explicitly not an error —
// the model must keep going instead of reading the interrupt as a failure or
// as evidence the awaited event happened.
func waitingSentence(wait, waitForDelegations bool) string {
	const (
		neverSleep = " — never run `sleep` through the shell tool."
		// userInterruptible pins the interrupt contract in the model-facing
		// prompt so an "Interrupted by the user" result is never mistaken for
		// a failure (mirrors the interrupted results the tools return).
		userInterruptible = " The user can end a wait early; the result then says so and marks it as not an error — continue normally, without inferring whether the awaited event happened."
	)
	switch {
	case wait && waitForDelegations:
		return "to pause use `wait(seconds)`; to wait for async delegations use `wait_for_one` / `wait_for_all`" + neverSleep + userInterruptible
	case wait:
		return "to pause use `wait(seconds)`" + neverSleep + userInterruptible
	case waitForDelegations:
		return "to wait for async delegations use `wait_for_one` / `wait_for_all`" + neverSleep + userInterruptible
	}
	return ""
}

// capitalize upper-cases the first rune of s (the sentence fragments above
// start lowercase so the labelled bullet can follow its "**Waiting:** "
// label; the section and the plain bullet start a sentence).
func capitalize(s string) string {
	if s == "" {
		return ""
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// SubstituteWaitingDirective resolves every waiting placeholder found in text
// for the advertised wait tools — wait = plain `wait` is advertised,
// waitForDelegations = `wait_for_one` / `wait_for_all` are advertised — and
// removes the placeholder line (collapsing the blank lines it leaves) when no
// wait tool is advertised. Text without a placeholder is returned unchanged,
// so specialized directives (goal derivation/verification, Subagent Profile
// bodies) are untouched.
func SubstituteWaitingDirective(text string, wait, waitForDelegations bool) string {
	sentence := waitingSentence(wait, waitForDelegations)
	for _, placeholder := range WaitingPlaceholderLines {
		if !strings.Contains(text, placeholder) {
			continue
		}
		var replacement string
		if sentence != "" {
			switch placeholder {
			case WaitingSectionPlaceholder:
				replacement = "## Waiting\n\n" + capitalize(sentence)
			case WaitingLabeledBulletPlaceholder:
				replacement = "- **Waiting:** " + sentence
			default:
				replacement = "- " + capitalize(sentence)
			}
		}
		text = replaceStandaloneLine(text, placeholder, replacement)
	}
	return text
}

// replaceStandaloneLine replaces the line that consists of exactly the
// placeholder (whitespace-trimmed) with replacement — or drops it when the
// replacement is empty, together with the ONE blank line that followed it
// when the line before the placeholder was blank too, so the surrounding
// sections keep their single blank-line spacing. The collapse is local to
// the removal: blank-line runs elsewhere in the text are untouched.
func replaceStandaloneLine(text, placeholder, replacement string) string {
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	justRemoved := false
	for _, line := range lines {
		if strings.TrimSpace(line) == placeholder {
			if replacement != "" {
				out = append(out, replacement)
			} else {
				justRemoved = true
			}
			continue
		}
		if justRemoved {
			justRemoved = false
			if strings.TrimSpace(line) == "" && len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
				continue
			}
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// HasWaitingPlaceholder reports whether text carries any waiting placeholder
// (the assembler's cheap guard before the full substitution).
func HasWaitingPlaceholder(text string) bool {
	for _, placeholder := range WaitingPlaceholderLines {
		if strings.Contains(text, placeholder) {
			return true
		}
	}
	return false
}
