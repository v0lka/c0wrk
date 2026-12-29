// Package goal defines the Goal domain: the user's declared success condition,
// the budget constraining the work spent reaching it, and the turn-by-turn
// runtime state machine. Zero-values are meaningful (MaxTurns == 0 is
// unlimited; a nil LastVerdict is "not verified yet"). See specs/domains/goal-mode.md.
package goal

import (
	"fmt"
	"time"

	"github.com/v0lka/fl1nt/llm"
)

// VerificationMode selects how the goal loop verifies the success condition;
// chosen at derivation time and stored on GoalState so every turn, the
// verifier and the user-facing status share one notion of "verified".
// NormalizeVerificationMode is the single source of truth for valid values.
const (
	VerificationModeExecutable = "executable" // default: run the verify clause; its pass/fail decides

	VerificationModeReDerivation = "re_derivation" // re-derive the goal from conversation state and compare
)

// Verification pass kinds — the per-adjudication SCOPE of one verification
// pass (specs/domains/goal-mode.md, delta verification). Unlike
// VerificationMode these are NOT persisted on GoalState: the pass kind is
// derived at adjudication time from the rejection journal (the chain
// position) and the finished turn's change scope. `full` — the first
// adjudication of the chain or an escalated pass (an incomplete change
// scope): the verifier re-checks the whole claim. `delta` — a repeat
// adjudication with a complete scope: the verifier checks the unresolved
// findings, the change scope, and the cheap runnable clause instead of
// repeating the full verification.
const (
	VerificationPassFull = "full" // re-check the entire claim (first adjudication / escalation)

	VerificationPassDelta = "delta" // repeat adjudication: unresolved findings + change scope + cheap clause
)

// GoalStatus is the goal's lifecycle state, a string enum that round-trips
// through JSON/YAML. Transitions are driven by the orchestrator/reflector,
// not enforced here (specs/domains/goal-mode.md).
type GoalStatus string

const (
	StatusActive      GoalStatus = "active"       // in force; a cooperative pause leaves it active
	StatusMet         GoalStatus = "met"          // condition satisfied (terminal success)
	StatusExhausted   GoalStatus = "exhausted"    // budget consumed unmet (terminal failure)
	StatusBlockedIdle GoalStatus = "blocked_idle" // idle, awaiting external input; resumable, not terminal
	StatusCancelled   GoalStatus = "cancelled"    // abandoned by the user (terminal)
)

// IsTerminal reports whether the status is a terminal (non-resumable) state.
func (s GoalStatus) IsTerminal() bool {
	switch s {
	case StatusMet, StatusExhausted, StatusCancelled:
		return true
	default:
		return false
	}
}

// GoalBudget caps the resources the agent may spend pursuing a goal: a
// turn-only cap where MaxTurns == 0 imposes no limit (specs/domains/goal-mode.md).
type GoalBudget struct {
	MaxTurns int `json:"max_turns"` // 0 = unlimited
}

// IsUnlimited reports whether the budget imposes no resource cap at all.
func (b GoalBudget) IsUnlimited() bool {
	return b.MaxTurns == 0
}

// GoalEvidence is a single piece of evidence backing a verdict — each entry
// points at something concrete the agent or user can inspect. The recognized
// Type categories ride the field comment below.
type GoalEvidence struct {
	Type    string `json:"type"`    // test_output | file | command | qualitative
	Ref     string `json:"ref"`     // artifact reference (path, command, id, or note)
	Summary string `json:"summary"` // human-readable description of what this shows
}

// Recognized GoalEvidence.Type values.
const (
	EvidenceTypeTestOutput  = "test_output"
	EvidenceTypeFile        = "file"
	EvidenceTypeCommand     = "command"
	EvidenceTypeQualitative = "qualitative"
)

// Verdict is the outcome of the most recent attempt to verify the goal.
// Status is free-form rather than a GoalStatus because verdicts may describe
// partial outcomes; the orchestrator maps them onto GoalStatus.
type Verdict struct {
	Status     string         `json:"status"`      // declared outcome (e.g. "met", "not_met", "partial")
	Evidence   []GoalEvidence `json:"evidence"`    // supporting artifacts
	Reason     string         `json:"reason"`      // narrative explanation of the verdict
	DeclaredAt time.Time      `json:"declared_at"` // when the verdict was recorded
}

// GoalFinding is one structured finding of a verifier rejection: the specific
// unmet, incorrect, or missing piece of the rejected "met" claim. Where Reason
// is prose and Evidence points at inspected artifacts, a finding names WHAT to
// fix — its Ref is what was checked, Summary what is wrong, Expected what the
// claim asserted should hold — so the verdict message, the rejection journal
// and the frontend can render an actionable checklist instead of a paragraph.
// Expected is optional: not every finding has a checkable expectation (a
// missing artifact has none). ID is the finding's short stable identifier —
// the checklist renders and references findings by it.
type GoalFinding struct {
	ID       string `json:"id"`                 // short stable identifier (checklist rendering and referencing)
	Ref      string `json:"ref"`                // what was checked: a path, command, test id, or other concrete reference
	Summary  string `json:"summary"`            // what is wrong — the unmet or incorrect outcome
	Expected string `json:"expected,omitempty"` // what the claim asserted should hold here (optional)
}

// GoalRemediation is the remediation directive the goal loop threads as the
// task message of the iteration immediately following a verifier rejection:
// the fix directive built from that rejection's reason and findings (see
// goalRemediationDirective), NOT the original request — the original request
// stays in the entry snapshot, on the blackboard (task output and the
// verifier's context read it there) and in the verifier call. The directive
// is installed by the loop's reject branch, consumed by the iteration it
// directs (cleared when that iteration completes; a mid-iteration pause or an
// errored retry leaves it set so a resume or retry re-renders it), and
// replaced by a fresh directive on every new rejection. Persisted with the
// goal state so a pause before or during the remediation iteration restores
// the directive on resume.
type GoalRemediation struct {
	// Attempt is the rejected iteration the directive remediates (the
	// journal entry's attempt).
	Attempt int `json:"attempt"`
	// Message is the rendered remediation directive — the task message of
	// the remediation iteration. Stored clean (no attachment augmentation):
	// the loop re-applies the augmentation per iteration.
	Message string `json:"message"`
}

// GoalTurnScopeCarry carries an interrupted iteration's partial change scope
// across a pause: the paths the iteration had touched so far plus the
// completeness flags, persisted with the goal state when the loop suspends
// mid-iteration (a mid-turn pause or cancel, a turn-error halt, or a paused
// verification pass) and consumed by the resumed loop's FIRST iteration —
// the one that CONTINUES the interrupted iteration — whose verification gate
// merges it with the freshly computed scope (union of paths, OR of the
// flags). Without the carry the resumed iteration's scope would cover only
// its post-resume work — the interrupted segment's mutations are invisible
// to a fresh baseline and trace — and a delta pass would weigh the wrongly
// empty scope as a reject signal. Additive and omitted-when-nil: persisted
// states from before the field existed decode unchanged.
type GoalTurnScopeCarry struct {
	// Paths the interrupted iteration had touched (the deduplicated
	// git ∪ mutation-trace union at carry time).
	Paths []string `json:"paths,omitempty"`
	// Incomplete: the carried segment's scope-incompleteness flag (shell use
	// in a git-unobservable workspace).
	Incomplete bool `json:"incomplete,omitempty"`
	// BashUsed / GitUsable carry the segment's shell and git flags so the
	// merged scope's log line and conservatively merged incompleteness stay
	// honest (an incomplete segment keeps the merged scope incomplete).
	BashUsed  bool `json:"bash_used,omitempty"`
	GitUsable bool `json:"git_usable,omitempty"`
}

// GoalPendingVerification is the phase marker for a goal loop that paused
// INSIDE a verification pass: the generator turn already finished, its claim
// already exists (GoalState.LastVerdict), and the independent verifier's
// isolated pass was interrupted before declaring a verdict. Persisted with
// the goal state, it routes a resumed loop into the VERIFIER continuation
// instead of the generator (ADR-160 §3): the pass is rebuilt in its isolated
// scope from the goal_verification container's checkpoint — no new generator
// turn, no budget re-charge. The verifier's own trajectory lives on that
// container unit (core/unit_sink.go), not here; this record names WHICH pass
// was interrupted and how it was shaped, so the resumed pass re-renders the
// same directive instead of re-deriving the shape from a context that no
// longer carries the finished turn's scope. A legacy state without the field
// keeps the pre-ADR path (the generator re-enters). Additive and
// omitted-when-nil: persisted states from before the field existed decode
// unchanged.
type GoalPendingVerification struct {
	// Turn is the charged iteration whose finish report is being adjudicated.
	Turn int `json:"turn"`
	// Attempt is the adjudication counter at the time of the pause — the
	// number of rejected met claims before this one (len(Rejections)).
	Attempt int `json:"attempt"`
	// VerificationMode is the interrupted pass's mode (VerificationModeExecutable
	// or VerificationModeReDerivation) AFTER the incomplete-scope escalation.
	VerificationMode string `json:"verification_mode"`
	// PassMode is the interrupted pass's pass kind (VerificationPassFull or
	// VerificationPassDelta).
	PassMode string `json:"pass_mode"`
	// Escalated reports whether the finished turn's incomplete change scope
	// forced the re_derivation escalation for this pass.
	Escalated bool `json:"escalated,omitempty"`
	// StartedAt is when the (first) pass began.
	StartedAt time.Time `json:"started_at"`
	// Resumes counts how many times this pass has been resumed from its
	// checkpoint — incremented on every resume entry, so a pause that trips
	// again inside the resumed pass persists the incremented count.
	Resumes int `json:"resumes,omitempty"`
}

// GoalRejection is one entry of the goal's rejection journal: the independent
// verifier's rejection of a "met" claim. The journal is cumulative (entries
// are appended, never removed), persisted with the goal state, and restored
// on resume — its length is the "rejected K" count rendered into the
// executor's goal progress line.
type GoalRejection struct {
	Attempt  int            `json:"attempt"`            // the iteration whose finish report was rejected
	Reason   string         `json:"reason"`             // the verifier's rejection reason
	Evidence []GoalEvidence `json:"evidence,omitempty"` // the verifier's supporting artifacts
	// Findings is the rejection's structured checklist — one entry per unmet
	// expectation (specs/domains/goal-mode.md). Optional and additive: a
	// findings-less (prose-only) rejection keeps its legacy shape everywhere —
	// the verdict message, the goal_status journal payload and persistence all
	// omit the key when empty.
	Findings []GoalFinding `json:"findings,omitempty"`
	At       time.Time     `json:"at"` // when the rejection was recorded
}

// GoalState is the full runtime state of a goal, mutated and persisted
// turn-by-turn (specs/domains/goal-mode.md).
type GoalState struct {
	Condition    string `json:"condition"`     // natural-language success condition
	VerifyClause string `json:"verify_clause"` // checkable predicate for the condition
	// VerificationMode selects how the condition is verified; empty means the
	// default. Normalize at every untrusted ingestion boundary.
	VerificationMode string     `json:"verification_mode"`
	Budget           GoalBudget `json:"budget"`       // resource caps (zero = unlimited)
	TurnCount        int        `json:"turn_count"`   // turns spent so far
	Status           GoalStatus `json:"status"`       // current lifecycle state
	LastVerdict      *Verdict   `json:"last_verdict"` // most recent self-evaluation verdict (nil = none yet)
	// LastError records why the most recent goal-loop turn failed, or "" after
	// a clean turn (cleared at the top of every turn) — it keeps a persistently-
	// errored turn a RESUMABLE halt instead of blocked_idle (goal-mode.md).
	LastError string `json:"last_error"`
	// LastErrorTyped is the error VALUE behind LastError: goalLoopResult
	// forwards it as HandleResult.Err so the session manager's auto-retry
	// classifier can errors.As the typed chain. Process-local — never
	// persisted, never read after a restore
	// (specs/decisions/065-auto-resend-retryable-errors.md).
	LastErrorTyped error `json:"-"`
	// Conversation is the goal run's accumulated trajectory: the final answer
	// of each finished iteration and every verifier verdict message, in order.
	// It grows monotonically across iterations, is persisted with the goal
	// state, and is restored on resume — composed AFTER the session's prior
	// dialogue (the entry snapshot) when each iteration's context is built, so
	// every iteration of the executor shares one growing context window instead
	// of re-seeing the bare entry snapshot. The original request itself is
	// threaded per iteration as the task message, not stored here — except the
	// iteration immediately after a rejection, which threads the remediation
	// directive (see Remediation) instead.
	Conversation []llm.Message `json:"conversation,omitempty"`
	// Rejections journals every verifier rejection of a "met" claim —
	// cumulative, persisted, restored on resume. len(Rejections) is the
	// "rejected K" count in the executor's goal progress line.
	Rejections []GoalRejection `json:"rejections,omitempty"`
	// Remediation, when non-nil, directs the NEXT iteration to remediate the
	// journaled rejection: that iteration's task message becomes the fix
	// directive instead of the original request (see GoalRemediation).
	// Nil = the next iteration threads the original request. Additive and
	// omitted-when-nil, so persisted states from before the field existed
	// decode unchanged.
	Remediation *GoalRemediation `json:"remediation,omitempty"`
	// TurnScopeCarry, when non-nil, carries the interrupted iteration's
	// partial change scope to the resumed loop's first iteration (see
	// GoalTurnScopeCarry); nil otherwise. Set on the pause/cancel/verifier-
	// pause exits, consumed by the resumed continuation, replaced by the next
	// interruption. Additive and omitted-when-nil, so persisted states from
	// before the field existed decode unchanged.
	TurnScopeCarry *GoalTurnScopeCarry `json:"turn_scope_carry,omitempty"`
	// PendingVerification, when non-nil, is the phase marker that the loop
	// paused INSIDE a verification pass (see GoalPendingVerification): the
	// resumed loop continues the VERIFIER pass from its checkpoint instead of
	// re-entering the generator (ADR-160 §3). Installed by the verifier-pause
	// exit, re-installed when the resumed pass pauses again, cleared when the
	// pass settles (confirmed / rejected / blocked). Additive and
	// omitted-when-nil, so persisted states from before the field existed
	// decode unchanged and keep the pre-ADR generator re-entry.
	PendingVerification *GoalPendingVerification `json:"pending_verification,omitempty"`
	// PauseCount counts the cooperative pauses of this goal run (every
	// `goal_paused` phase marker); ResumeCount counts its re-activations
	// (every `goal_resumed` marker). Both are the markers' `attempt`
	// discriminator (ADR-161 D6): the id family keys on the turn, and a
	// second pause/resume cycle at the SAME turn would otherwise collide with
	// the first and collapse into one row. Persisted so the ordinals keep
	// counting across an app restart; additive and omitted-when-zero, so
	// persisted states from before the fields existed decode unchanged.
	PauseCount  int       `json:"pause_count,omitempty"`
	ResumeCount int       `json:"resume_count,omitempty"`
	CreatedAt   time.Time `json:"created_at"` // when the goal was created
}

// RejectedInPriorIteration reports whether the most recent journal entry
// rejected the claim of the immediately-preceding iteration: the entry's
// attempt is the previous iteration's number (attempt == turn-1), or the
// same-numbered turn on a resume entry that continues the interrupted
// iteration without re-charging it (attempt == turn). An older rejection
// (work has happened since) does not count.
func (gs *GoalState) RejectedInPriorIteration(turn int) bool {
	if gs == nil || len(gs.Rejections) == 0 {
		return false
	}
	last := gs.Rejections[len(gs.Rejections)-1]
	return last.Attempt == turn-1 || last.Attempt == turn
}

// NormalizeVerificationMode maps a verification-mode string to its canonical
// form — the single source of truth for valid values: "" maps to the default
// (VerificationModeExecutable), the two valid modes pass through, anything
// else errors. Call at every boundary where a mode enters the goal domain.
func NormalizeVerificationMode(mode string) (string, error) {
	switch mode {
	case "":
		return VerificationModeExecutable, nil
	case VerificationModeExecutable, VerificationModeReDerivation:
		return mode, nil
	default:
		return "", fmt.Errorf("unknown verification mode %q (want %q or %q)",
			mode, VerificationModeExecutable, VerificationModeReDerivation)
	}
}
