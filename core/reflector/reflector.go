// Package reflector analyzes execution trajectories to produce structured
// self-correction insights (retry, replan, or abort recommendations).
package reflector

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/core/conductor"
	agent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/oneshot"
	"github.com/v0lka/fl1nt/prompt"
	"github.com/v0lka/fl1nt/security"
	"github.com/v0lka/fl1nt/tools"
)

// compile-time check: Reflector implements conductor.Reflector.
var _ conductor.Reflector = (*Reflector)(nil)

const defaultAnalyzeFooter = "Please analyze this execution and provide a structured reflection."

// reflectionRetryHint restates the reflection JSON contract inside the oneshot
// nudge, mirroring the fields of the reflection system prompt. The reflector
// previously had no retry at all, so this is the corrective feedback a
// model-facing retry now gets.
const reflectionRetryHint = "The reflection must be a single JSON object with the fields " +
	`"summary" (string), "root_cause" (string), "suggested_action" ("retry", "replan", or "abort"), ` +
	`and "action_plan" (string). Respond with only the JSON object — no prose before or after it, no markdown code fences.`

// errReflectionUnparseable marks reflection responses that failed JSON
// parsing, so Reflect can distinguish final parse refusals from transport
// failures without altering either error's message.
var errReflectionUnparseable = errors.New("reflector: reflection response unparseable")

// reflectionParseError wraps one reflection parse error. Its Error() text is
// exactly the underlying error's text (it surfaces in the final refusal),
// while errors.Is matches errReflectionUnparseable for caller-side
// classification.
type reflectionParseError struct{ err error }

func (e *reflectionParseError) Error() string { return e.err.Error() }
func (e *reflectionParseError) Unwrap() error { return e.err }
func (e *reflectionParseError) Is(target error) bool {
	return target == errReflectionUnparseable
}

// Config holds the configuration for a Reflector.
type Config struct {
	// SystemPrompt is the reflection system prompt.
	SystemPrompt string
	// AnalyzeFooter is appended to the user message. Defaults to a standard analysis request.
	AnalyzeFooter string
	// ReasoningEffort sets the initial LLM reasoning effort for reflection
	// calls. May be changed at runtime via SetReasoningEffort. When empty,
	// the one-shot tier-Off policy is resolved via llm.ReasoningForCall from
	// the optional Family/Model identity below.
	ReasoningEffort string
	// Family and Model identify the model that will serve the reflection
	// call, for reasoning-tier resolution (see reasoningEffortForCall). Both
	// are optional: when empty, the tier-Off policy resolves to "" and no
	// reasoning field is sent.
	Family string
	Model  string
}

// Reflector analyzes execution trajectory to produce structured self-correction insights.
type Reflector struct {
	llm             agent.LLMCaller
	systemPrompt    string
	analyzeFooter   string
	reasoningEffort string // read by Reflect; must not be set concurrently with Reflect
	family          string
	model           string
}

// New creates a new Reflector with the given caller and config.
func New(caller agent.LLMCaller, cfg Config) *Reflector {
	footer := cfg.AnalyzeFooter
	if footer == "" {
		footer = defaultAnalyzeFooter
	}
	return &Reflector{
		llm:             caller,
		systemPrompt:    cfg.SystemPrompt,
		analyzeFooter:   footer,
		reasoningEffort: cfg.ReasoningEffort,
		family:          cfg.Family,
		model:           cfg.Model,
	}
}

// SetReasoningEffort sets the reasoning effort for the reflector, overriding
// the tier-Off default resolution for subsequent Reflect calls.
// Must not be called concurrently with Reflect; callers using a shared
// Reflector across goroutines should serialize access (e.g. via a mutex
// or by sequencing all calls on the same goroutine).
func (r *Reflector) SetReasoningEffort(effort string) {
	r.reasoningEffort = effort
}

// reasoningEffortForCall resolves the reasoning effort for one reflection
// call. An explicit SetReasoningEffort override wins; otherwise the one-shot
// reflection policy applies: reasoning tier OFF, resolved to the serving
// model's native disable spelling via llm.ReasoningForCall ("" — no field
// sent — when the family/model are unknown, preserving the pre-tier wire
// behavior).
func (r *Reflector) reasoningEffortForCall() string {
	if r.reasoningEffort != "" {
		return r.reasoningEffort
	}
	return llm.ReasoningForCall(r.family, r.model, llm.ReasoningTierOff)
}

// Reflect analyzes execution trajectory to produce structured self-correction insights.
func (r *Reflector) Reflect(
	ctx context.Context,
	trajectory []agent.Step,
	plan *conductor.Plan,
	prevReflections []conductor.Reflection,
) (*conductor.Reflection, error) {
	systemPrompt := prompt.NewBuilder().
		Core(r.systemPrompt).
		Build()

	// Append compact environment context for reflection analysis.
	if envBlock := tools.FormatCompactEnvBlock(tools.EnvInfoFrom(ctx)); envBlock != "" {
		systemPrompt += "\n\n" + envBlock
	}

	userMessage := r.buildUserMessage(trajectory, plan, prevReflections)

	messages := []llm.Message{
		{Role: "system", Content: systemPrompt},
		{Role: "user", Content: userMessage},
	}

	req := llm.ChatRequest{
		Messages:        messages,
		ReasoningEffort: r.reasoningEffortForCall(),
		// The reflection is parsed as JSON — deterministic sampling, like routing.
		CallPurpose: llm.CallPurposeRouting,
	}

	// Call the LLM through the one-shot client: an unparseable response is
	// re-asked with a corrective nudge (assistant echo of the failed output +
	// a "[System]" user message restating the reflection JSON contract) —
	// exactly two nudges, three attempts total — where the reflector
	// previously gave up after the first attempt.
	parse := func(resp *llm.ChatResponse) (*conductor.Reflection, error) {
		reflection, err := r.parseReflectionResponse(resp.Message.Content)
		if err != nil {
			return nil, &reflectionParseError{err: err}
		}
		return reflection, nil
	}

	reflection, doErr := oneshot.Do(ctx, r.llm, req, parse, oneshot.Options[*conductor.Reflection]{
		Kind:      "reflection",
		RetryHint: reflectionRetryHint,
	})
	if doErr != nil {
		if errors.Is(doErr, errReflectionUnparseable) {
			return nil, fmt.Errorf("failed to parse reflection response: %w", doErr)
		}
		return nil, fmt.Errorf("reflector LLM call failed: %w", doErr)
	}

	reflection.Timestamp = time.Now()

	return reflection, nil
}

// buildUserMessage constructs the user message containing all context for reflection.
func (r *Reflector) buildUserMessage(
	trajectory []agent.Step,
	plan *conductor.Plan,
	prevReflections []conductor.Reflection,
) string {
	var sb strings.Builder

	sb.WriteString("## Execution Trajectory\n\n")
	if len(trajectory) == 0 {
		sb.WriteString("No steps executed.\n\n")
	} else {
		for i, step := range trajectory {
			fmt.Fprintf(&sb, "### Step %d\n", i+1)
			fmt.Fprintf(&sb, "**Thought:** %s\n", step.Thought)
			if step.Action.Name != "" {
				fmt.Fprintf(&sb, "**Action:** %s\n", step.Action.Name)
				if len(step.Action.Input) > 0 {
					fmt.Fprintf(&sb, "**Input:** %s\n", string(step.Action.Input))
				}
			}
			if step.Observation != "" {
				// Honor the untrusted-content boundary: observations from
				// untrusted sources (web, MCP, filesystem) must be wrapped
				// before they reach the reflection LLM, exactly as the
				// ContextWindow does for the agent loop. Omitting this would
				// let an attacker inject instructions into the reflection
				// prompt via a malicious tool observation.
				obs := step.Observation
				if step.IsUntrusted {
					obs = security.WrapUntrustedContent(obs, step.Action.Name, nil)
				}
				fmt.Fprintf(&sb, "**Observation:** %s\n", obs)
			}
			sb.WriteString("\n")
		}
	}

	if plan != nil && len(plan.Steps) > 0 {
		sb.WriteString("## Plan\n\n")
		for _, step := range conductor.ExpandStepDependencies(plan.Steps) {
			fmt.Fprintf(&sb, "- %s: %s\n", step.ID, step.Description)
			if len(step.DependsOn) > 0 {
				fmt.Fprintf(&sb, "  Depends on: %v\n", step.DependsOn)
			}
		}
		sb.WriteString("\n")
	}

	if len(prevReflections) > 0 {
		sb.WriteString("## Previous Reflections\n\n")
		sb.WriteString("(Learn from these to avoid repeating the same mistakes)\n\n")
		for i, ref := range prevReflections {
			fmt.Fprintf(&sb, "### Reflection %d\n", i+1)
			fmt.Fprintf(&sb, "- Summary: %s\n", ref.Summary)
			fmt.Fprintf(&sb, "- Root Cause: %s\n", ref.RootCause)
			fmt.Fprintf(&sb, "- Action Plan: %s\n", ref.ActionPlan)
			fmt.Fprintf(&sb, "- Suggested Action: %s\n", ref.SuggestedAction)
			sb.WriteString("\n")
		}
	}

	sb.WriteString(r.analyzeFooter)

	return sb.String()
}

// parseReflectionResponse extracts a Reflection from the LLM response content.
func (r *Reflector) parseReflectionResponse(content string) (*conductor.Reflection, error) {
	jsonStr := llm.ExtractJSON(content)

	var reflection conductor.Reflection
	if err := json.Unmarshal([]byte(jsonStr), &reflection); err != nil {
		return nil, fmt.Errorf("failed to unmarshal reflection JSON: %w", err)
	}

	switch reflection.SuggestedAction {
	case "retry", "replan", "abort":
		// Valid
	case "":
		reflection.SuggestedAction = "retry"
	default:
		reflection.SuggestedAction = "retry"
	}

	if reflection.Summary == "" {
		reflection.Summary = "Execution analysis unavailable"
	}

	return &reflection, nil
}
