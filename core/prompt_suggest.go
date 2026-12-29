package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"time"
	"unicode"

	sdkagent "github.com/v0lka/c0wrk/core/executor"
	"github.com/v0lka/c0wrk/core/prompts"
	"github.com/v0lka/fl1nt/agent"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/oneshot"
)

// Prompt-suggestion generation (ADR-088): after a full/partial task finish,
// a one-shot service call produces follow-up prompts from a recent-history
// window. Pipeline contract, windows, filters, and fail-open semantics:
// specs/domains/prompt-suggestions.md.

// SuggestionKind selects which suggestion family one generation pass
// produces (ADR-088 D1); the kinds share this pipeline and differ in the
// embedded prompt and session window.
type SuggestionKind string

const (
	// SuggestionKindNextTask offers follow-up prompts after a finished task —
	// "what should I ask next" — generated from the last project sessions.
	SuggestionKindNextTask SuggestionKind = "next_task"
	// SuggestionKindGoalAdvance offers prompts for advancing an active goal —
	// "how do I keep driving this goal" — generated from the recent history
	// bound to the same goal.
	SuggestionKindGoalAdvance SuggestionKind = "goal_advance"
)

// PromptSuggestion is one persisted follow-up prompt row (ADR-088 D7) — the
// canonical in-memory shape the pipeline and the wire share (rows hang off
// their session: ON DELETE CASCADE, forks don't copy). Lifecycle and wire
// contract: specs/domains/prompt-suggestions.md.
type PromptSuggestion struct {
	ID        string         `json:"id"`
	SessionID string         `json:"session_id"`
	TaskID    string         `json:"task_id"` // triggering task; "" for kind-less/session-level rows
	Kind      SuggestionKind `json:"kind"`    // SuggestionKindNextTask or SuggestionKindGoalAdvance
	Text      string         `json:"text"`
	Status    string         `json:"status"`     // "active" | "accepted" | "dismissed" | "stale"
	CreatedAt time.Time      `json:"created_at"` // zero until the store normalizes it per pass
}

// Compile-time generation limits. The only config surface is the
// `prompt_suggestions.enabled` master gate (ADR-088, amended): these are the
// windows (D3/D4), the per-pass cap (D7), and the transcript budget that
// keeps the generation input bounded.
const (
	// nextTaskWindowSessions is the next_task window: the last 10 sessions of
	// the project (D3).
	nextTaskWindowSessions = 10
	// maxSuggestionsPerPass caps one generation pass (D7).
	maxSuggestionsPerPass = 3
	// promptSuggestTranscriptBudget is the single whole-transcript budget
	// across the window, in bytes of rendered text. It is enforced at pair
	// granularity: a pair enters the transcript verbatim or is dropped
	// whole, so the number of included pairs varies — there is no
	// per-message cap and no per-session budget.
	promptSuggestTranscriptBudget = 12000
	// promptSuggestMaxTokens is the generation ceiling. Suggestions are short
	// lines; a generous ceiling only bounds a runaway answer.
	promptSuggestMaxTokens = 600
)

var (
	// errPromptSuggestEmptyWindow reports that the assembled generation
	// window contained no complete prompt→answer pair (D9: an empty window is
	// a Debug-logged no-suggestion outcome, never a failure of anything
	// else).
	errPromptSuggestEmptyWindow = errors.New("prompt suggest: empty generation window")
	// errPromptSuggestEmptyResponse marks a response with no parseable
	// suggestion line. It drives the oneshot nudge loop and, when every
	// attempt fails, the fail-safe fallback (no suggestions, nil error).
	errPromptSuggestEmptyResponse = errors.New("prompt suggest: no suggestion line in response")
)

// PromptSuggestMessage is one persisted-history message in a generation
// window. Role is "user" or "assistant" (other roles carry no
// prompt→answer signal and are ignored); IsNudge mirrors the persisted
// is_nudge metadata stamp (ADR-088 D5) and is meaningful for user messages
// only.
type PromptSuggestMessage struct {
	Role    string
	Content string
	IsNudge bool
}

// PromptSuggestSession is one session's transcript inside a generation
// window, in chronological order.
type PromptSuggestSession struct {
	ID       string
	Messages []PromptSuggestMessage
}

// PromptSuggestInput is the assembled generation input for one pass.
type PromptSuggestInput struct {
	// Sessions is the recency window in CHRONOLOGICAL order (the triggering
	// session last); the window cap is enforced here (D3/D4 — see
	// specs/domains/prompt-suggestions.md).
	Sessions []PromptSuggestSession
}

// promptSuggestPair is one "prompt → final answer" pair recovered from a
// session transcript: the user's request (an is_nudge-free user message) and
// the assistant's FINAL answer to it.
type promptSuggestPair struct {
	prompt string
	answer string
}

// promptSuggestPairs recovers prompt→final-answer pairs from a chronological
// transcript: nudges open/close no pair (assistant text keeps updating the
// open pair), each non-nudge user message closes the open pair and opens a
// new one, so the LAST assistant message before the next user message wins.
// Incomplete pairs are discarded; both sides are carried verbatim (trimmed of
// surrounding whitespace only) — the global transcript budget drops whole
// pairs, it never truncates a message.
func promptSuggestPairs(msgs []PromptSuggestMessage) []promptSuggestPair {
	var (
		pairs []promptSuggestPair
		open  *promptSuggestPair
	)
	closeOpen := func() {
		if open != nil && open.prompt != "" && open.answer != "" {
			pairs = append(pairs, *open)
		}
		open = nil
	}
	for _, m := range msgs {
		content := strings.TrimSpace(m.Content)
		switch m.Role {
		case "user":
			// Nudges describe no work — they neither open nor close a pair.
			if m.IsNudge || content == "" {
				continue
			}
			closeOpen()
			open = &promptSuggestPair{prompt: content}
		case "assistant":
			if open == nil || content == "" {
				continue
			}
			open.answer = content
		}
	}
	closeOpen()
	return pairs
}

// promptSuggestPairCost is a pair's transcript cost in bytes: both sides plus
// the rendered line prefixes and the line join. Session headers are not
// counted — they are assigned after the trim, when the final session count
// is known.
func promptSuggestPairCost(p promptSuggestPair) int {
	return len("User: ") + len(p.prompt) + len("\nAssistant: ") + len(p.answer) + len("\n\n")
}

// promptSuggestWindowPair is one recovered prompt→answer pair bound to its
// originating session's position in the window, so the flat chronological
// pair list can be regrouped into per-session blocks after the global trim.
type promptSuggestWindowPair struct {
	session int
	pair    promptSuggestPair
}

// promptSuggestWindowPairs flattens the window's sessions (chronological)
// into one chronological pair list; a session without a complete pair
// contributes nothing.
func promptSuggestWindowPairs(sessions []PromptSuggestSession) []promptSuggestWindowPair {
	var flat []promptSuggestWindowPair
	for i, s := range sessions {
		for _, p := range promptSuggestPairs(s.Messages) {
			flat = append(flat, promptSuggestWindowPair{session: i, pair: p})
		}
	}
	return flat
}

// promptSuggestTrimPairsLatestFirst enforces the single global transcript
// budget at pair granularity, latest priority: a pair is kept verbatim or
// dropped whole — message content is never truncated — an older pair is
// never resurrected past a newer non-fitting one, and the single most
// recent pair is always kept.
func promptSuggestTrimPairsLatestFirst(pairs []promptSuggestWindowPair, budget int) []promptSuggestWindowPair {
	if len(pairs) == 0 || budget <= 0 {
		return nil
	}
	used, keep := 0, 0
	for i := len(pairs) - 1; i >= 0; i-- {
		cost := promptSuggestPairCost(pairs[i].pair)
		if keep > 0 && used+cost > budget {
			break
		}
		used += cost
		keep++
	}
	return pairs[len(pairs)-keep:]
}

// promptSuggestWindow is the kind's session-window cap (D3/D4).
func promptSuggestWindow(kind SuggestionKind) int {
	if kind == SuggestionKindNextTask {
		return nextTaskWindowSessions
	}
	return 1
}

// promptSuggestSystemPrompt maps the kind onto its embedded prompt.
func promptSuggestSystemPrompt(kind SuggestionKind) (string, error) {
	switch kind {
	case SuggestionKindGoalAdvance:
		return prompts.PromptSuggestContinuation, nil
	case SuggestionKindNextTask:
		return prompts.PromptSuggestNewSession, nil
	default:
		return "", fmt.Errorf("prompt suggest: unknown kind %q", string(kind))
	}
}

// promptSuggestUserContent renders the user turn: window cap, is_nudge
// filter, and the single global transcript budget applied latest-first at
// pair granularity — a pair enters the transcript verbatim or is dropped
// whole; there is no per-message cap and no per-session budget. An error
// means the window yielded no complete pair (fail-open, D9).
func promptSuggestUserContent(kind SuggestionKind, in PromptSuggestInput) (string, error) {
	sessions := in.Sessions
	if window := promptSuggestWindow(kind); len(sessions) > window {
		sessions = sessions[len(sessions)-window:] // keep the most recent
	}
	pairs := promptSuggestTrimPairsLatestFirst(
		promptSuggestWindowPairs(sessions), promptSuggestTranscriptBudget)
	if len(pairs) == 0 {
		return "", errPromptSuggestEmptyWindow
	}
	// Regroup the surviving pairs into session blocks in window order: a
	// session whose pairs all fell to the budget renders no block, so the
	// header count follows the trim.
	total := 0
	for i, wp := range pairs {
		if i == 0 || wp.session != pairs[i-1].session {
			total++
		}
	}
	var (
		b       strings.Builder
		ordinal int
	)
	for i, wp := range pairs {
		if i == 0 || wp.session != pairs[i-1].session {
			ordinal++
			fmt.Fprintf(&b, "[Session %d of %d]\n", ordinal, total)
		}
		b.WriteString("User: ")
		b.WriteString(wp.pair.prompt)
		b.WriteString("\nAssistant: ")
		b.WriteString(wp.pair.answer)
		b.WriteString("\n\n")
	}
	b.WriteString("The last session listed is the most recent one — the session that just finished.")
	return b.String(), nil
}

// suggestionMarkerRe strips one leading list marker or ordinal. It tolerates
// leading indentation and requires whitespace after the marker, so a
// marker stripped bare by TrimSpace cannot survive as a suggestion.
var suggestionMarkerRe = regexp.MustCompile(`^[ \t]*(?:[-*+•·]|\d{1,3}[.)])[ \t]+`)

// parsePromptSuggestions recovers up to maxSuggestionsPerPass one-line
// suggestions, fail-safe by construction: fence/preamble stripping, per-line
// decoration stripping, and exact-duplicate dropping — or the parse error
// engages the client's nudge loop and then the fail-safe fallback.
func parsePromptSuggestions(resp *llm.ChatResponse) ([]string, error) {
	text := oneshot.Text(resp)
	if text == "" {
		return nil, errPromptSuggestEmptyResponse
	}
	out := make([]string, 0, maxSuggestionsPerPass)
	seen := make(map[string]struct{}, maxSuggestionsPerPass)
	for _, line := range strings.Split(text, "\n") {
		s := parseSuggestionLine(line)
		if s == "" {
			continue
		}
		if _, dup := seen[s]; dup {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
		if len(out) == maxSuggestionsPerPass {
			break
		}
	}
	if len(out) == 0 {
		return nil, errPromptSuggestEmptyResponse
	}
	return out, nil
}

// parseSuggestionLine normalizes one response line into a suggestion: marker,
// whitespace, one layer of quotes/emphasis stripped; the cleaned line is
// returned verbatim (no length cap — the prompt bounds the answer's shape).
// Decoration-only lines and colon-terminated header/preamble lines become "".
func parseSuggestionLine(line string) string {
	s := suggestionMarkerRe.ReplaceAllString(line, "")
	s = strings.TrimSpace(s)
	if s == "" || strings.HasSuffix(s, ":") {
		return ""
	}
	s = strings.TrimSpace(oneshot.Unquote(s))
	// A suggestion always names work: no letter or digit = leftover decoration.
	if !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsLetter(r) || unicode.IsDigit(r) }) {
		return ""
	}
	return s
}

// promptSuggestRetryHint restates the output contract inside the oneshot
// "[System]" nudge (the failed output rides the assistant echo message).
const promptSuggestRetryHint = "Reply with AT MOST 3 plain lines — one suggested prompt per line. " +
	"No numbering, no bullets, no quotes, no markdown, no prose, no empty lines."

// suggestPromptsWithCaller is the production generation pass: input assembly
// followed by one one-shot service call (ServiceKindPromptSuggest). Errors
// are returned to the caller, which fails open (D9 — the feature can never
// delay, block, or break a task finish). set carries the per-build
// llm.service_models resolution (nil = unconfigured — the builder router's
// active model; production invokes this on the app-level builder, so the
// fallback is the global default, not any session's model); the
// prompt_suggest pin is applied before the request is built, so the reasoning
// tier resolves from the pin.
func suggestPromptsWithCaller(
	ctx context.Context,
	caller oneshot.Caller,
	metrics *ServiceMetrics,
	model string,
	set *ServiceModelOverrides,
	logger *slog.Logger,
	kind SuggestionKind,
	in PromptSuggestInput,
) ([]string, error) {
	systemPrompt, err := promptSuggestSystemPrompt(kind)
	if err != nil {
		return nil, err
	}
	userContent, err := promptSuggestUserContent(kind, in)
	if err != nil {
		return nil, err
	}
	model, caller = applyServiceModelOverride(set, ServiceKindPromptSuggest, model, caller)
	req := llm.ChatRequest{
		Messages: []llm.Message{
			{Role: "system", Content: systemPrompt},
			{Role: "user", Content: userContent},
		},
		MaxTokens:       promptSuggestMaxTokens,
		Temperature:     &oneshotTempPromptSuggest, // oneshot service policy — explicit value wins over any profile
		ReasoningEffort: serviceReasoningEffort(model, oneshotTierPromptSuggest),
		// Auxiliary text composition call — summarization class.
		CallPurpose: llm.CallPurposeSummarization,
	}
	return serviceCall(ctx, metrics, logger, ServiceKindPromptSuggest, model, caller, req,
		parsePromptSuggestions, oneshot.Options[[]string]{
			OnFailure:     oneshot.OnFailureFallback,
			FallbackValue: nil,
			RetryHint:     promptSuggestRetryHint,
		})
}

// GeneratePromptSuggestions generates follow-up prompt suggestions (ADR-088)
// for one kind from the assembled input: up to maxSuggestionsPerPass cleaned
// one-line prompts in the history's dominant language (D6). Rides the cached
// LLM router under the oneshot service policy; the caller owns the deadline
// via ctx (the backend fires on timeouts.serviceLLMRequestTimeout) and treats
// every error as fail-open "no suggestions" (D9).
func (b *OrchestratorBuilder) GeneratePromptSuggestions(ctx context.Context, kind SuggestionKind, in PromptSuggestInput) ([]string, error) {
	if err := b.waitReady(ctx); err != nil {
		return nil, err
	}

	b.mu.RLock()
	llmRouter := b.llmRouter
	// The set-taking seam applies the prompt_suggest pin inside (resolution
	// precedes the request build, so the reasoning tier resolves from the pin).
	serviceModels := b.serviceModels
	b.mu.RUnlock()

	if llmRouter == nil {
		return nil, errors.New("llm router not available")
	}

	var caller oneshot.Caller = llmRouter
	if dw := agent.DumpWriterFromContext(ctx); dw != nil {
		caller = sdkagent.NewLoggingLLMCaller(caller, llmRouter.ActiveProviderName(), b.logger)
		caller = sdkagent.NewDumpCaller(caller, dw, b.logger)
	}
	return suggestPromptsWithCaller(ctx, caller, b.serviceMetrics, bareActiveModel(llmRouter), serviceModels, b.log(), kind, in)
}
