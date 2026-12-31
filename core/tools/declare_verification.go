package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/core/goal"
	sdktools "github.com/v0lka/fl1nt/tools"
)

const toolDeclareVerificationDescription = `Purpose: record the verifier's verdict on the goal condition — the pass's structured outcome and its last substantive call.
Use when: executing the verification pass; declare exactly ONCE after the checks — the pass cannot finish without a verdict, and the verdict ENDS the pass: call finish right after it returns. A reject is a complete verdict, never a prompt to try again; disagreement between runs is itself a reject.
Inputs: confirmed (true: the condition holds; false: REJECTED); blocked (true ONLY when the goal is unachievable as formulated; exclusive with confirmed); reason (REQUIRED for every verdict: what was verified, why it failed, or what makes it unachievable); evidence ({type, ref, summary}[] — REQUIRED when confirmed); findings ({id, ref, summary, expected?}[] — the reject's unmet expectations).
Outputs: stored for the goal loop; the echo asks for finish.
Example: confirmed false, findings F1 "search 500s on empty query".
Anti-example: not for mid-task checks; never confirm without evidence; never declare blocked for running out of time — that is confirmed=false; never declare twice or work past a verdict — the pass guard refuses all but finish.`

// VerificationOutcome mirrors goal.Verdict in shape but is a distinct type:
// the verifier's external verdict must never be confused with the agent's
// self-evaluation. Exactly one of Confirmed/Blocked is set on a recorded
// verdict (a plain reject carries both false) and Reason is non-empty for
// EVERY kind — the tool enforces both before an outcome ever reaches the
// sink. An outcome is therefore always an explained judgment: a pass that
// produced none is a typed error (ADR-161), never a verdict.
type VerificationOutcome struct {
	Confirmed  bool                `json:"confirmed"`
	Blocked    bool                `json:"blocked"`
	Reason     string              `json:"reason"`
	Evidence   []goal.GoalEvidence `json:"evidence"`
	Findings   []goal.GoalFinding  `json:"findings"` // the rejection's structured findings (optional; complete entries only — the tool validates)
	DeclaredAt time.Time           `json:"declared_at"`
}

// VerificationSink is the context-injected destination for verifier verdicts,
// read back as typed objects — ToolResult.Content is a plain string and
// PostExecuteHook skips internal tools (specs/domains/goal-mode.md). The
// implementation lives in a higher layer.
type VerificationSink interface {
	// Declare records an outcome as the most recent one. Implementations must
	// be safe for the single-threaded per-turn tool call that invokes this.
	Declare(v VerificationOutcome)

	// Last returns the most recently declared outcome, or nil if none has
	// been declared since the sink was created/injected.
	Last() *VerificationOutcome
}

// DeclareVerificationTool captures the verifier's verdict via the
// context-injected sink; a no-op outside a verification run
// (specs/domains/goal-mode.md).
type DeclareVerificationTool struct {
	*sdktools.BaseTool
}

// NewDeclareVerificationTool creates the declare_verification tool.
func NewDeclareVerificationTool() *DeclareVerificationTool {
	return &DeclareVerificationTool{
		BaseTool: &sdktools.BaseTool{
			ToolGroup:       sdktools.GroupSystem,
			ToolName:        "declare_verification",
			ToolDescription: toolDeclareVerificationDescription,
			Schema: json.RawMessage(`{
	"type": "object",
	"properties": {
		"confirmed": {
			"type": "boolean",
			"description": "Your verification verdict. true means the success condition holds (REQUIRES concrete evidence); false means REJECTED — the condition could not be verified. Either value is a complete verdict that ends the pass: call finish right after declaring."
		},
		"blocked": {
			"type": "boolean",
			"description": "true ONLY when the goal is UNACHIEVABLE AS FORMULATED: mutually contradictory success criteria, a hard external dependency outside the workspace's control, or a required action only the user can take. NEVER true because the executor ran out of time, steps, or evidence — that is confirmed=false. Mutually exclusive with confirmed=true; requires a non-empty reason."
		},
		"evidence": {
			"type": "array",
			"description": "Concrete artifacts backing the verdict. REQUIRED when confirmed is true. Each entry is {type, ref, summary}: type is test_output|file|command|qualitative; ref is the artifact reference (path, command, id, or note); summary explains what the artifact shows.",
			"items": {
				"type": "object",
				"properties": {
					"type": {"type": "string", "description": "test_output | file | command | qualitative"},
					"ref": {"type": "string", "description": "Artifact reference: a file path, a command string, a test id, or a free-text note for qualitative evidence."},
					"summary": {"type": "string", "description": "Human-readable description of what this evidence shows."}
				},
				"required": ["type", "ref", "summary"]
			}
		},
		"findings": {
			"type": "array",
			"description": "The specific unmet expectations, one entry per finding, when the condition could not be verified. Each entry is {id, ref, summary, expected?}: id is a short stable identifier (e.g. F1) the verdict checklist renders and references; ref is what was checked (file path, command, test id); summary is what is wrong; expected is what the claim asserted should hold there (optional). Incomplete entries (empty id, ref, or summary) are rejected. Optional — a verdict may be prose-only.",
			"items": {
				"type": "object",
				"properties": {
					"id": {"type": "string", "description": "Short stable identifier for the finding (e.g. F1) — rendered into the verdict checklist and referenceable by it."},
					"ref": {"type": "string", "description": "What was checked: a file path, a command string, a test id, or another concrete reference."},
					"summary": {"type": "string", "description": "What is wrong — the unmet or incorrect outcome at this reference."},
					"expected": {"type": "string", "description": "What the claim asserted should hold at this reference (optional — not every finding has a checkable expectation)."}
				},
				"required": ["id", "ref", "summary"]
			}
		},
		"reason": {
			"type": "string",
			"description": "REQUIRED for every verdict kind — the verdict's only account. confirmed=true: what was verified and why the condition holds. confirmed=false: what failed or remains unconfirmed. blocked=true: what makes the goal unachievable and what would unblock it. An empty or whitespace reason is rejected."
		}
	},
	"required": ["confirmed", "reason"]
}`),
			Policy: sdktools.PolicyAlwaysAllow,
		},
	}
}

type declareVerificationInput struct {
	Confirmed bool                `json:"confirmed"`
	Blocked   bool                `json:"blocked"`
	Evidence  []goal.GoalEvidence `json:"evidence"`
	Findings  []goal.GoalFinding  `json:"findings"`
	Reason    string              `json:"reason"`
}

func (t *DeclareVerificationTool) Execute(ctx context.Context, input json.RawMessage) (sdktools.ToolResult, error) {
	var params declareVerificationInput
	if err := json.Unmarshal(input, &params); err != nil {
		return sdktools.ParseInputError(err)
	}

	// Mutual exclusion (fail-closed): confirmed and blocked are opposite
	// verdicts about the same claim — the goal loop must never have to pick
	// between them. An input carrying both is rejected before any state
	// changes. Unknown values for either field already fail closed one step
	// earlier: the unmarshal above rejects anything that is not a JSON
	// boolean (an unparseable input is a parse error, never a defaulted one).
	if params.Confirmed && params.Blocked {
		return sdktools.InvalidCallResult("validation error: confirmed and blocked are mutually exclusive — confirmed=true asserts the condition holds, blocked=true asserts the goal is unachievable as formulated. Pick exactly one verdict and call declare_verification again."), nil
	}

	// Reason mandate (specs/domains/goal-mode.md, ADR-161): EVERY verdict kind
	// requires a non-empty reason — a confirmed verdict names what was verified
	// and why it holds, a plain rejection what failed or remains unconfirmed, a
	// blocked verdict what makes the goal unachievable (and what would unblock
	// it). The reason is the user's and a resumed run's only account of the
	// verdict (goal_status.verification_reason, the verdict card, the verdict
	// message); a verdict without one is an unexplained judgment, so it is
	// rejected before any state changes. The blocked-specific message stays in
	// front (it names the unachievability the blocked verdict must assert).
	if params.Blocked && strings.TrimSpace(params.Reason) == "" {
		return sdktools.InvalidCallResult("validation error: declaring blocked=true requires a non-empty reason naming what makes the goal unachievable as formulated (contradictory criteria, an external dependency, or a required user action) and what user action would unblock it. Call declare_verification again with a reason, or use confirmed=false if the condition was merely not verified."), nil
	}
	if strings.TrimSpace(params.Reason) == "" {
		return sdktools.InvalidCallResult("validation error: declare_verification requires a non-empty reason for every verdict kind — confirmed: what was verified and why the condition holds; rejected (confirmed=false): what failed or remains unconfirmed; blocked: what makes the goal unachievable. The reason is the only account of the verdict the user and a resumed run see. Call declare_verification again with a reason."), nil
	}

	// Evidence mandate (specs/domains/goal-mode.md): a confirmed verdict needs
	// concrete artifacts, and since the executor does not schema-validate
	// inputs, both absent evidence and present-but-empty entries (e.g
	// [{}]) are rejected here. A blocked verdict's evidence is optional (the
	// reason carries the finding), but any entries it does cite must be
	// complete and inspectable — they ride the verdict message.
	if params.Confirmed || params.Blocked {
		if params.Confirmed && len(params.Evidence) == 0 {
			return sdktools.InvalidCallResult("validation error: declaring confirmed=true requires concrete evidence. Cite at least one artifact — a changed file path, test output, or command result — as evidence. A bare \"done\" without evidence fails verification. Call declare_verification again with evidence, or use confirmed=false if the condition could not be verified."), nil
		}
		for i, ev := range params.Evidence {
			if strings.TrimSpace(ev.Type) == "" || strings.TrimSpace(ev.Ref) == "" || strings.TrimSpace(ev.Summary) == "" {
				return sdktools.InvalidCallResult(
					"validation error: evidence[%d] is incomplete — each evidence entry needs non-empty type, ref, and summary. A verdict must cite a concrete, inspectable artifact (e.g. {\"type\":\"file\",\"ref\":\"path/to/file\",\"summary\":\"...\"}).",
					i,
				), nil
			}
		}
	}

	// Findings completeness (fail-closed): findings are the rejection's
	// actionable payload — they ride the journal, the verdict message's
	// numbered checklist and the goal_verdict payload — so an entry missing
	// its id, ref, or summary would render a dead reference and an
	// unaddressable checklist item. Expected is deliberately optional (a
	// missing artifact has no checkable expectation). Validation runs for
	// EVERY verdict a finding rides — an incomplete entry is rejected before
	// any state changes, exactly like incomplete evidence above; it adds no
	// new mandates and weakens none of the ones above.
	for i, f := range params.Findings {
		if strings.TrimSpace(f.ID) == "" || strings.TrimSpace(f.Ref) == "" || strings.TrimSpace(f.Summary) == "" {
			return sdktools.InvalidCallResult(
				"validation error: findings[%d] is incomplete — each finding needs non-empty id, ref, and summary (expected is optional). A finding names what to fix: {\"id\":\"F1\",\"ref\":\"path/to/file\",\"summary\":\"what is wrong\",\"expected\":\"what should hold\"}.",
				i,
			), nil
		}
	}

	sink := VerificationSinkFrom(ctx)
	if sink == nil {
		return sdktools.ErrorResult("declare_verification: no verification sink in context (not running inside a verification pass)"), nil
	}

	outcome := VerificationOutcome{
		Confirmed:  params.Confirmed,
		Blocked:    params.Blocked,
		Evidence:   params.Evidence,
		Findings:   params.Findings,
		Reason:     params.Reason,
		DeclaredAt: time.Now(),
	}
	sink.Declare(outcome)

	// Transcript echo only — the structured outcome travels via the sink.
	// Every verdict kind ENDS the pass, and the echo says so, naming the one
	// call left (finish). A reject is worded as the complete verdict it is —
	// REJECTED — never as an unresolved state: "could not be verified" on its
	// own reads as "not yet — try again", which is exactly the continuation
	// the pass guard (verifierPassGuardToolExec) exists to stop. The verdict
	// text is separated by a newline so a reason that ends in its own
	// punctuation never doubles it.
	const passOver = "The pass is complete — call `finish` now; do not launch another run, re-declare, or gather more evidence."
	var summary string
	switch {
	case params.Confirmed:
		summary = fmt.Sprintf("Verification recorded: CONFIRMED with %d evidence item(s). %s\n%s", len(params.Evidence), strings.TrimSpace(params.Reason), passOver)
	case params.Blocked:
		summary = "Verification recorded: BLOCKED — the goal is unachievable as formulated. " + strings.TrimSpace(params.Reason) + "\n" + passOver
	default:
		summary = "Verification recorded: REJECTED (confirmed=false). The condition could not be verified — a complete verdict, not a request to try again.\n" + passOver
		if len(params.Findings) > 0 {
			summary = fmt.Sprintf("Verification recorded: REJECTED (confirmed=false) — %d finding(s). The condition could not be verified — a complete verdict, not a request to try again.\n%s", len(params.Findings), passOver)
		}
	}
	return sdktools.ToolResult{Content: summary}, nil
}

// --- Context plumbing ---

type verificationSinkKey struct{}

// WithVerificationSink injects the verification sink into the context.
func WithVerificationSink(ctx context.Context, sink VerificationSink) context.Context {
	return context.WithValue(ctx, verificationSinkKey{}, sink)
}

// VerificationSinkFrom extracts the verification sink from the context, or returns nil.
func VerificationSinkFrom(ctx context.Context) VerificationSink {
	if v, ok := ctx.Value(verificationSinkKey{}).(VerificationSink); ok {
		return v
	}
	return nil
}
