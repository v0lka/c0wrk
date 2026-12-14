package prompts

import (
	"strings"

	"github.com/v0lka/c0wrk/core/goal"
)

// ReportedEvidencePlaceholder is the stable marker in goal_verification.md and
// the re-derivation directive where the agent's self-reported evidence for a
// "met" verdict is injected. Both verification directives treat that evidence
// as unverified claims the verifier MUST re-check independently before
// confirming (the shared {goal_condition}/{goal_verify_clause} markers live in
// goal_mode_substitute.go).
const ReportedEvidencePlaceholder = "{reported_evidence}"

// PriorRejectionsPlaceholder is the stable marker where the goal's rejection
// journal is injected into a verification directive: every prior verifier
// rejection of a "met" claim (attempt, reason, evidence), so the verifier
// judges the current claim with full knowledge of what earlier attempts got
// wrong. Resolved to an explicit "no prior rejections" note when the journal
// is empty — a directive never carries the raw marker.
const PriorRejectionsPlaceholder = "{prior_rejections}"

// UnresolvedFindingsPlaceholder is the stable marker where the rejection
// journal's STRUCTURED findings are injected as the delta checklist: one entry
// per finding (id, ref, summary, expected). The delta directives make this
// checklist the contract of the pass — confirm only when every entry is
// closed; a reject carries the updated findings (still-open + new). Resolved
// to an explicit note when the journal carries no findings.
const UnresolvedFindingsPlaceholder = "{unresolved_findings}"

// ChangeScopePlaceholder is the stable marker where the finished turn's
// change scope (git-observed changes ∪ traced mutation calls) is injected: the
// delta directives use it as the regression checklist; the full directives
// carry it as informational context. An incomplete scope renders an explicit
// incompleteness warning — never a silent partial list.
const ChangeScopePlaceholder = "{change_scope}"

// GoalVerificationInputs carries the substitution inputs shared by every
// verification directive (verbose and Lite, full and delta): the goal's
// condition and verify clause, the claimed verdict's reported evidence, the
// rejection journal, the journal's structured findings rendered as the
// unresolved-findings checklist, and the finished turn's change scope. The
// orchestrator renders each field; the prompts layer only substitutes them.
type GoalVerificationInputs struct {
	Condition        string
	VerifyClause     string
	ReportedEvidence string
	PriorRejections  string
	// UnresolvedFindings resolves {unresolved_findings} (renderUnresolvedFindings).
	UnresolvedFindings string
	// ChangeScope resolves {change_scope} (renderGoalTurnScope).
	ChangeScope string
}

// GoalVerificationSubstitute resolves the goal-verification directives' shared
// placeholder set — condition, verify clause, reported evidence, the prior
// rejections journal, the unresolved-findings checklist, the turn's change
// scope, and the platform shell tool (via SubstituteShellTool) — for ALL
// verification directives, which stay raw templates with recoverable
// placeholders. A directive without one of the markers substitutes to itself,
// so each directive opts in to each section individually.
// See specs/domains/goal-mode.md (independent verification).
func GoalVerificationSubstitute(text string, in GoalVerificationInputs) string {
	text = strings.ReplaceAll(text, GoalConditionPlaceholder, in.Condition)
	text = strings.ReplaceAll(text, GoalVerifyClausePlaceholder, in.VerifyClause)
	text = strings.ReplaceAll(text, ReportedEvidencePlaceholder, in.ReportedEvidence)
	text = strings.ReplaceAll(text, PriorRejectionsPlaceholder, in.PriorRejections)
	text = strings.ReplaceAll(text, UnresolvedFindingsPlaceholder, in.UnresolvedFindings)
	text = strings.ReplaceAll(text, ChangeScopePlaceholder, in.ChangeScope)
	return SubstituteShellTool(text)
}

// GoalVerificationDirectiveByMode selects the verification directive for the
// goal's VerificationMode AND the adjudication's pass mode (goal.
// VerificationPassFull / VerificationPassDelta) — executable/empty × full
// selects GoalVerification (re-run the verify clause over the whole claim),
// executable × delta selects GoalVerificationDelta (check the unresolved
// findings + the change scope + the cheap runnable clause), re_derivation ×
// full selects GoalReDerivation (delegate a fresh, read-only execution),
// re_derivation × delta selects GoalReDerivationDelta (delegate a SCOPED
// re-check) — and returns it with all placeholders resolved. Toolset
// selection by mode stays with the orchestrator.
// See specs/domains/goal-mode.md (mode-driven verification).
func GoalVerificationDirectiveByMode(mode, passMode string, in GoalVerificationInputs) string {
	directive := goalVerificationDirectiveForMode(mode, passMode,
		GoalVerification, GoalVerificationDelta,
		GoalReDerivation, GoalReDerivationDelta)
	return GoalVerificationSubstitute(directive, in)
}

// GoalVerificationLiteDirectiveByMode is the Lite counterpart of
// GoalVerificationDirectiveByMode: it selects the compact Lite variant for the
// given mode × pass mode and resolves the same placeholder set via
// GoalVerificationSubstitute. It shares goalVerificationDirectiveForMode with
// the verbose wrapper, so the two variants can never drift.
// See specs/domains/model-profiles.md (goal-agent Lite parity).
func GoalVerificationLiteDirectiveByMode(mode, passMode string, in GoalVerificationInputs) string {
	directive := goalVerificationDirectiveForMode(mode, passMode,
		GoalVerificationLite, GoalVerificationDeltaLite,
		GoalReDerivationLite, GoalReDerivationDeltaLite)
	return GoalVerificationSubstitute(directive, in)
}

// goalVerificationDirectiveForMode is the single source of truth for the
// (mode × pass) → directive mapping shared by the verbose and Lite wrappers.
func goalVerificationDirectiveForMode(mode, passMode, executable, executableDelta, reDerivation, reDerivationDelta string) string {
	if mode == goal.VerificationModeReDerivation {
		if passMode == goal.VerificationPassDelta {
			return reDerivationDelta
		}
		return reDerivation
	}
	if passMode == goal.VerificationPassDelta {
		return executableDelta
	}
	return executable
}
