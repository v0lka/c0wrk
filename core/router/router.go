// Package router classifies user requests by domain and complexity to drive
// execution strategy selection (direct execution vs. plan-and-execute).
package router

import (
	"context"
	"errors"
	"fmt"
	"strings"

	agent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/oneshot"
	"github.com/v0lka/fl1nt/prompt"
	"github.com/v0lka/fl1nt/tools"
)

// ErrRoutingParse is returned when the routing decision JSON could not be
// parsed even after the built-in two-nudge repair policy (three attempts
// total). Callers can detect it with errors.Is to degrade gracefully (e.g.
// fall back to a default routing decision) instead of failing the whole task.
// It is attached to every unparseable-response parse error, so it surfaces in
// the final refusal error but never on transport failures.
var ErrRoutingParse = errors.New("routing decision parse failed")

// toolMatchingInstruction is the prompt section injected via the TOOL-MATCHING
// placeholder when semantic tool selection is enabled (Router.toolMatching). It
// directs the router LLM to pick the relevant tools from the available set and
// return them in the matched_tools field of its JSON response.
const toolMatchingInstruction = `## Tool Selection

From the available tools listed above, select the ones most relevant to this request and return their exact names in the "matched_tools" array. Only include tools that are clearly needed; omit speculative or unrelated tools. Return an empty array when no tools apply.`

// routingJSONSchemaDefault is the JSON output-format directive injected via the
// JSON-OUTPUT-SCHEMA placeholder when tool matching is disabled. It mirrors the
// RoutingDecision struct minus matched_tools.
const routingJSONSchemaDefault = `Respond with ONLY a JSON object in this exact format:
{"domain":"code","complexity":3,"needs_clarification":false,"matched_skills":[]}`

// routingJSONSchemaWithTools is the JSON output-format directive injected via the
// JSON-OUTPUT-SCHEMA placeholder when tool matching is enabled. It extends the
// default schema with the matched_tools field.
const routingJSONSchemaWithTools = `Respond with ONLY a JSON object in this exact format:
{"domain":"code","complexity":3,"needs_clarification":false,"matched_skills":[],"matched_tools":[]}`

// projectContextMarker is a stable, unique marker injected right after the
// JSON-OUTPUT-SCHEMA replacement in the assembled system prompt. It serves as
// the insertion point for project context (AGENTS.md) so the code does not
// depend on the exact text of routingJSONSchemaDefault / routingJSONSchemaWithTools.
const projectContextMarker = "\x00PROJECTCTXINS\x00"

// Config holds the configuration for a Router.
type Config struct {
	// SystemPrompt is the routing system prompt template.
	// It must contain AVAILABLE-TOOLS and AVAILABLE-SKILLS placeholders.
	SystemPrompt string
	// HistoryWindow is the number of recent messages to include. Default: 10.
	HistoryWindow int
	// AppendContextSections, when non-nil, is called with the request context
	// to produce additional prompt sections inserted via the PROJECT-CONTEXT
	// placeholder in the system prompt template. This is the hook for injecting
	// AGENTS.md content so the router can consider project conventions when
	// matching skills.
	AppendContextSections func(ctx context.Context) string
	// ToolMatching enables semantic tool selection: the router is instructed to
	// pick relevant tools and return them in RoutingDecision.MatchedTools.
	// Equivalent to calling Router.SetToolMatching(true). Defaults to false.
	ToolMatching bool
	// Family and Model identify the model that will serve the routing call,
	// for reasoning-tier resolution (see reasoningEffortForCall). Both are
	// optional: when empty, the tier-Off policy resolves to "" and no
	// reasoning field is sent.
	Family string
	Model  string
}

// Router classifies user requests by domain and complexity.
type Router struct {
	llm                   agent.LLMCaller
	systemPrompt          string
	historyWindow         int
	reasoningEffort       string
	family                string
	model                 string
	toolMatching          bool
	appendContextSections func(ctx context.Context) string
}

// New creates a new Router with the given caller and config.
func New(caller agent.LLMCaller, cfg Config) *Router {
	hw := cfg.HistoryWindow
	if hw <= 0 {
		hw = 10
	}
	return &Router{
		llm:                   caller,
		systemPrompt:          cfg.SystemPrompt,
		historyWindow:         hw,
		family:                cfg.Family,
		model:                 cfg.Model,
		toolMatching:          cfg.ToolMatching,
		appendContextSections: cfg.AppendContextSections,
	}
}

// SetReasoningEffort sets the reasoning effort for the router, overriding the
// tier-Off default resolution for subsequent Route calls.
func (r *Router) SetReasoningEffort(effort string) {
	r.reasoningEffort = effort
}

// reasoningEffortForCall resolves the reasoning effort for one routing call.
// An explicit SetReasoningEffort override wins; otherwise the one-shot
// routing policy applies: reasoning tier OFF, resolved to the serving model's
// native disable spelling via llm.ReasoningForCall ("" — no field sent — when
// the family/model are unknown, preserving the pre-tier wire behavior).
func (r *Router) reasoningEffortForCall() string {
	if r.reasoningEffort != "" {
		return r.reasoningEffort
	}
	return llm.ReasoningForCall(r.family, r.model, llm.ReasoningTierOff)
}

// SetToolMatching enables or disables semantic tool selection. When enabled,
// the Route prompt includes a tool-selection instruction and the matched_tools
// field in the JSON output schema; the router populates
// RoutingDecision.MatchedTools. Defaults to false (disabled).
func (r *Router) SetToolMatching(enabled bool) {
	r.toolMatching = enabled
}

// Route analyzes the user's request and determines the best execution strategy.
func (r *Router) Route(ctx context.Context, userMessage string, availableTools []tools.ToolDescriptor, history []llm.Message, availableSkills []SkillDescriptor) (decision *RoutingDecision, err error) {
	// Build tool list for the prompt (grouped by priority tier)
	toolListStr := agent.BuildGroupedToolList(availableTools)

	// Build skill list for the prompt
	skillListStr := formatSkillList(availableSkills)

	// Build context sections from the request (AGENTS.md, etc.).
	var projectContext string
	if r.appendContextSections != nil {
		projectContext = r.appendContextSections(ctx)
	}

	// Build system prompt.
	// If the template uses PROJECT-CONTEXT, insert the context there
	// (before the JSON-output directive to avoid recency bias).
	// Otherwise insert it at the projectContextMarker right after the
	// JSON-output directive, falling back to prepending for templates
	// lacking both.
	// Tool/skill lists and project context (AGENTS.md etc.) are dynamic,
	// externally-influenced values — substituted via ReplaceData so
	// placeholder names inside them are never expanded.
	//
	// TOOL-MATCHING and JSON-OUTPUT-SCHEMA are trusted template constants
	// (defined in-package), so they use Replace (iterative substitution).
	// When tool matching is off, TOOL-MATCHING resolves to empty and
	// JSON-OUTPUT-SCHEMA resolves to the default schema, leaving behavior
	// identical to before this feature existed.
	toolMatchingSection := ""
	jsonSchema := routingJSONSchemaDefault
	if r.toolMatching {
		toolMatchingSection = toolMatchingInstruction
		jsonSchema = routingJSONSchemaWithTools
	}
	// The context is inserted exactly once: via the PROJECT-CONTEXT
	// placeholder when the template declares it, otherwise at the
	// projectContextMarker (right after JSON-OUTPUT-SCHEMA), falling back to
	// prepending when the template has neither. The marker is appended to the
	// JSON-OUTPUT-SCHEMA replacement only in the marker path — with the
	// placeholder present, the same context must not be inserted a second
	// time at the marker (that would duplicate a potentially multi-KB
	// AGENTS.md on every routing call).
	templateHasProjectCtx := strings.Contains(r.systemPrompt, "PROJECT-CONTEXT")
	schemaReplacement := jsonSchema
	if !templateHasProjectCtx {
		schemaReplacement += projectContextMarker
	}
	builder := prompt.NewBuilder().
		Core(r.systemPrompt).
		Replace("TOOL-MATCHING", toolMatchingSection).
		Replace("JSON-OUTPUT-SCHEMA", schemaReplacement).
		ReplaceData("AVAILABLE-TOOLS", toolListStr).
		ReplaceData("AVAILABLE-SKILLS", skillListStr)
	if templateHasProjectCtx {
		builder = builder.ReplaceData("PROJECT-CONTEXT", projectContext)
	}
	systemPrompt := builder.Build()
	switch {
	case templateHasProjectCtx:
		// Context was already substituted into the PROJECT-CONTEXT
		// placeholder above; the marker was never injected, so nothing
		// else to do.
	case projectContext != "":
		// The template lacks PROJECT-CONTEXT: insert the context at the
		// projectContextMarker (right after JSON-OUTPUT-SCHEMA) rather
		// than appending at the very end. This avoids recency bias where
		// the project's conventions are the last thing the LLM sees
		// before producing its routing decision.
		if idx := strings.Index(systemPrompt, projectContextMarker); idx >= 0 {
			systemPrompt = systemPrompt[:idx] + projectContext + "\n\n" + systemPrompt[idx+len(projectContextMarker):]
		} else {
			// Template lacks both PROJECT-CONTEXT placeholder and the marker;
			// fall back to prepending.
			systemPrompt = projectContext + "\n\n" + systemPrompt
		}
	default:
		// Remove the marker when there's no project context.
		systemPrompt = strings.ReplaceAll(systemPrompt, projectContextMarker, "")
	}

	// Build messages for the request
	messages := make([]llm.Message, 0, len(history)+2)
	messages = append(messages, llm.Message{Role: "system", Content: systemPrompt})

	// Add recent history messages (up to historyWindow)
	historyStart := 0
	if len(history) > r.historyWindow {
		historyStart = len(history) - r.historyWindow
	}
	messages = append(messages, history[historyStart:]...)

	// Add user message with the request to classify
	messages = append(messages, llm.Message{
		Role:    "user",
		Content: "Classify this request: " + userMessage,
	})

	// Create chat request
	req := llm.ChatRequest{
		Messages:        messages,
		ReasoningEffort: r.reasoningEffortForCall(),
		// The routing decision is parsed as JSON — request the deterministic
		// sampling profile instead of the vendor preset.
		CallPurpose: llm.CallPurposeRouting,
	}

	// Call the LLM through the one-shot client: on an unparseable response it
	// re-asks with a corrective nudge (assistant echo of the failed output +
	// a "[System]" user message restating the JSON schema) — exactly two
	// nudges, three attempts total — before the final refusal. The parse
	// error carries ErrRoutingParse so the final refusal stays detectable
	// with errors.Is while transport failures do not match it.
	parse := func(resp *llm.ChatResponse) (RoutingDecision, error) {
		decision, err := oneshot.ParseJSON[RoutingDecision](resp)
		if err != nil {
			return RoutingDecision{}, fmt.Errorf("%w: %w", ErrRoutingParse, err)
		}
		return decision, nil
	}

	parsed, doErr := oneshot.Do(ctx, r.llm, req, parse, oneshot.Options[RoutingDecision]{
		Kind: "routing_decision",
		// The repair feedback restates the schema the router was asked to
		// produce, including matched_tools when tool matching is enabled —
		// the same jsonSchema injected into the system prompt.
		RetryHint: jsonSchema,
	})
	if doErr != nil {
		if errors.Is(doErr, ErrRoutingParse) {
			return nil, fmt.Errorf("router: routing decision unparseable after repair attempts: %w", doErr)
		}
		return nil, fmt.Errorf("router LLM call failed: %w", doErr)
	}

	validateRoutingDecision(&parsed)

	return &parsed, nil
}

// validateRoutingDecision sanitizes and corrects a routing decision from LLM output.
func validateRoutingDecision(d *RoutingDecision) {
	// Validate domain
	switch d.Domain {
	case DomainCode, DomainResearch, DomainGeneral, DomainMixed:
		// valid
	default:
		d.Domain = DomainGeneral
	}

	// Clamp complexity to [1, 5]
	if d.Complexity < 1 {
		d.Complexity = 1
	}
	if d.Complexity > 5 {
		d.Complexity = 5
	}

	// Deduplicate, trim, and order-preserve matched skills/tools.
	d.MatchedSkills = dedupeAndTrimStrings(d.MatchedSkills)
	d.MatchedTools = dedupeAndTrimStrings(d.MatchedTools)
}

// dedupeAndTrimStrings removes empty strings and collapses duplicates from
// values, preserving first-occurrence order. It trims whitespace from each
// value before deduplication. It reuses the input's backing array in place.
// A nil or empty input is returned unchanged so callers can distinguish "not
// set" from an explicitly empty set.
func dedupeAndTrimStrings(values []string) []string {
	if len(values) == 0 {
		return values
	}
	seen := make(map[string]bool, len(values))
	clean := values[:0]
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v != "" && !seen[v] {
			seen[v] = true
			clean = append(clean, v)
		}
	}
	return clean
}

// formatSkillList formats available skill descriptors for the router prompt.
// Returns "None" if no skills are available.
func formatSkillList(availableSkills []SkillDescriptor) string {
	if len(availableSkills) == 0 {
		return "None"
	}
	var sb strings.Builder
	for i, s := range availableSkills {
		if i > 0 {
			sb.WriteString("\n")
		}
		sb.WriteString("- " + s.Name + ": " + s.Description)
	}
	return sb.String()
}
