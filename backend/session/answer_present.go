package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

// Backend half of the answer-presentation trigger (ADR-154): after a
// full/partial finish, one fail-open pass that reformats the final answer
// into a self-contained HTML artifact, persisted as the session's single
// atomically replaced row per task and announced through the
// "answer_presentation" event (the frontend refetches — it never applies
// the payload). See specs/domains/answer-presentation.md.

// AnswerPresentationRecord is the persisted presentation row: the wire row
// GetAnswerPresentation and the answer_presentation event share. It carries
// core.AnswerPresentation's fields FLAT plus the row's storage identity (the
// session it belongs to) and its creation timestamp; the JSON shape is the
// documented wire row (session_id, task_id, category, status, html, language,
// input_tokens, output_tokens, created_at, secondary_categories).
//
// The fields are declared flat and NOT embedded deliberately: the wails
// v2.16.0 bindings generator (internal/binding AddStructToGenerateTS) skips
// anonymous/embedded struct fields when discovering the nested types it must
// emit, so an embedded core.AnswerPresentation hides
// core.AnswerCategoryAssignment from the generated models.ts — the field
// reference is emitted but the class never is, leaving a dangling type in
// the committed bindings (observed on the answer-presentation PR's CI run).
// New fields on core.AnswerPresentation must be mirrored here by hand (the
// wire row is the contract; the record constructor below is the single
// place that copies them).
type AnswerPresentationRecord struct {
	TaskID       string              `json:"task_id"`       // the finished task the presentation reformats
	Category     core.AnswerCategory `json:"category"`      // ALWAYS set — a decline is the category "prose"
	Status       string              `json:"status"`        // AnswerStatusGenerated | AnswerStatusDeclined
	HTML         string              `json:"html"`          // the lint-verified body fragment; empty on decline
	Language     string              `json:"language"`      // the answer's language (the generation language)
	InputTokens  int                 `json:"input_tokens"`  // per-row token cost, from the parsed response
	OutputTokens int                 `json:"output_tokens"` // per-row token cost, from the parsed response
	// SecondaryCategories carries the SECONDARY marker's category→sections
	// assignments, as persisted (nil = none — see core.AnswerPresentation).
	SecondaryCategories []core.AnswerCategoryAssignment `json:"secondary_categories"`
	SessionID           string                          `json:"session_id"` // the row's owning session
	CreatedAt           time.Time                       `json:"created_at"` // stamped by the store on every save
}

// newAnswerPresentationRecord stamps one presentation pass with its storage
// identity. The single copy point of core.AnswerPresentation's fields into
// the wire record (the flatten-mirror contract above).
func newAnswerPresentationRecord(sessionID string, p core.AnswerPresentation, createdAt time.Time) *AnswerPresentationRecord {
	return &AnswerPresentationRecord{
		TaskID:              p.TaskID,
		Category:            p.Category,
		Status:              p.Status,
		HTML:                p.HTML,
		Language:            p.Language,
		InputTokens:         p.InputTokens,
		OutputTokens:        p.OutputTokens,
		SecondaryCategories: p.SecondaryCategories,
		SessionID:           sessionID,
		CreatedAt:           createdAt,
	}
}

// One-shot presentation generation; *core.OrchestratorBuilder implements
// it. The caller interface keeps the trigger path testable without a
// builder, mirroring LLMPromptSuggestCaller.
type LLMAnswerPresentCaller interface {
	GenerateAnswerPresentation(ctx context.Context, in core.AnswerPresentInput) (core.AnswerPresentation, error)
}

// Manager-facing shell around the presentation caller, mirroring
// PromptSuggestGenerator. The caller is fixed at construction; logging
// belongs to the manager.
type AnswerPresentGenerator struct {
	caller LLMAnswerPresentCaller
}

// A nil caller makes the generator inert (Generate errors; the automatic
// pass treats that as "no presentation").
func NewAnswerPresentGenerator(caller LLMAnswerPresentCaller) *AnswerPresentGenerator {
	return &AnswerPresentGenerator{caller: caller}
}

// Errors are the caller's to fail open on.
func (g *AnswerPresentGenerator) Generate(ctx context.Context, in core.AnswerPresentInput) (core.AnswerPresentation, error) {
	if g.caller == nil {
		return core.AnswerPresentation{}, errAnswerPresentNoCaller
	}
	return g.caller.GenerateAnswerPresentation(ctx, in)
}

// errAnswerPresentNoCaller reports an inert generator (nil caller).
var errAnswerPresentNoCaller = errAnswerPresentInert{}

type errAnswerPresentInert struct{}

func (errAnswerPresentInert) Error() string { return "answer present: no caller installed" }

// Installs the presentation generator (ADR-154); nil (the default)
// disables the feature — the outcome gate never fires a pass.
func (m *Manager) SetAnswerPresentGenerator(gen *AnswerPresentGenerator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answerPresentGen = gen
}

// Applies the EFFECTIVE answer_presentation gate (the conjunction
// experimental.enabled ∧ answer_presentation.enabled, resolved by the
// caller): a disabled feature costs zero LLM calls, writes, and events.
// See specs/domains/answer-presentation.md.
func (m *Manager) SetAnswerPresentationEnabled(enabled bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answerPresentEnabled = enabled
}

// Diagnostic mirror of the gate; hot paths read their own snapshot under
// the manager lock.
func (m *Manager) AnswerPresentationEnabled() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.answerPresentEnabled
}

// SetAnswerPresentationMinChars sets the deterministic pre-gate's length
// floor (answer_presentation.min_chars; the config loader already resolved
// 0/absent to the default). Zero means "any non-empty answer passes the
// length leg" — the marker leg still applies.
func (m *Manager) SetAnswerPresentationMinChars(minChars int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answerPresentMinChars = minChars
}

// Outcome gate (ADR-154, the ADR-088 D2 discipline): full/partial finishes
// only, from the TYPED status — Cancelled/Paused read as "partial" yet must
// never trigger (pause/resume continues the same task). A nil result is a
// full success. See specs/domains/answer-presentation.md (§ Flow).
func answerPresentOutcomeTriggers(result *core.HandleResult) bool {
	if result == nil {
		return true
	}
	switch result.Status {
	case conductor.ExecutionStatusSuccess, conductor.ExecutionStatusPartial:
		return true
	default:
		return false
	}
}

// Extracts the final answer and the triggering task id (rides the persistent
// blackboard) from a completed task's result — the same facts the
// prompt-suggestion hook reads.
func answerPresentResultFacts(result *core.HandleResult) (output, taskID string) {
	if result == nil {
		return "", ""
	}
	if pbb, ok := result.Blackboard.(core.PersistableBlackboard); ok {
		taskID = pbb.TaskID()
	}
	return result.Output, taskID
}

// answerPresentAutoWorthy is the deterministic pre-gate heuristic (ADR-154):
// a pure, free, model-free test deciding whether the AUTOMATIC pass is
// worth one service call. An answer is auto-worthy only when it clears BOTH
// legs: the length floor (answer_presentation.min_chars, counted in
// characters) and at least one structural marker (a markdown heading, list
// item, table row, or fenced code block) — a long unstructured answer would
// decline as prose anyway and a short structured one is not worth a call.
// The manual "Оформить" action is NOT gated by this heuristic.
func answerPresentAutoWorthy(answerText string, minChars int) bool {
	trimmed := strings.TrimSpace(answerText)
	if trimmed == "" {
		return false
	}
	if utf8.RuneCountInString(trimmed) < minChars {
		return false
	}
	return answerHasStructuralMarker(trimmed)
}

// answerHasStructuralMarker reports whether the text carries at least one
// structural marker the presentation could build a rich form from: a
// markdown heading, a list bullet, an ordered list item, a table row, or a
// fenced code block. Pure string classification — no config, no state.
func answerHasStructuralMarker(text string) bool {
	for line := range strings.Lines(text) {
		if answerLineIsStructural(line) {
			return true
		}
	}
	return false
}

// answerLineIsStructural classifies one (untrimmed) line.
func answerLineIsStructural(line string) bool {
	t := strings.TrimSpace(line)
	switch {
	case strings.HasPrefix(t, "#"): // ATX heading
		return true
	case strings.HasPrefix(t, "```"), strings.HasPrefix(t, "~~~"): // fenced code block
		return true
	case strings.HasPrefix(t, "- "), strings.HasPrefix(t, "* "), strings.HasPrefix(t, "+ "):
		return true // unordered list item
	}
	if isOrderedListItem(t) {
		return true
	}
	// A table row carries at least two pipe characters (| a | b |).
	if strings.Count(t, "|") >= 2 {
		return true
	}
	return false
}

// isOrderedListItem matches "1. ", "42) " — digits then a dot or closing
// paren then a space.
func isOrderedListItem(t string) bool {
	i := 0
	for i < len(t) && t[i] >= '0' && t[i] <= '9' {
		i++
	}
	if i == 0 || i >= len(t) {
		return false
	}
	if t[i] != '.' && t[i] != ')' {
		return false
	}
	return strings.HasPrefix(t[i+1:], " ")
}

// Spawns the tracked background pass after a successful emitTaskComplete.
// The guards (gate, generator, store, pre-gate) run synchronously so a
// skip costs nothing; readiness, the LLM call, the persistence, and the
// event run on the goroutine. See specs/domains/answer-presentation.md.
func (m *Manager) maybeSpawnAnswerPresentation(sessionID string, result *core.HandleResult) {
	m.mu.RLock()
	gen := m.answerPresentGen
	enabled := m.answerPresentEnabled
	minChars := m.answerPresentMinChars
	store := m.sessionStore
	serviceLLMTimeout := m.serviceLLMTimeout
	serviceLLMGate := m.serviceLLMGate
	m.mu.RUnlock()
	if !enabled || gen == nil || store == nil {
		return
	}

	output, taskID := answerPresentResultFacts(result)
	// The pre-gate (free, deterministic): a short or structure-free answer
	// auto-skips — zero LLM calls. The manual action is not gated by it.
	if taskID == "" || !answerPresentAutoWorthy(output, minChars) {
		return
	}
	m.spawnBackgroundNamed("answer-presentation session="+sessionID, func() {
		m.runAnswerPresentationPass(m.shutdownCtx, sessionID, taskID, output, gen, store, serviceLLMGate, serviceLLMTimeout)
	})
}

// runAnswerPresentationPass drives the automatic pass end to end: readiness
// gate BEFORE the budget (ADR-066 D13), one service call, atomic
// persistence, event. Every failure is a Debug log and "no presentation"
// (the ADR-088 D9 fail-open discipline); a declined presentation is a
// SUCCESSFUL pass and persists its row.
func (m *Manager) runAnswerPresentationPass(
	ctx context.Context,
	sessionID, taskID, output string,
	gen *AnswerPresentGenerator,
	store SessionStore,
	serviceLLMGate func(ctx context.Context, kind string) error,
	serviceLLMTimeout time.Duration,
) {
	// The gate sits outside the serviceLLMTimeout envelope: the embedded
	// model's cold load exceeds the service timeout, so arming it first
	// would spend the budget on the load.
	if serviceLLMGate != nil {
		if err := serviceLLMGate(ctx, string(core.ServiceKindAnswerPresent)); err != nil {
			m.log().Debug("skipping answer presentation: the model is not ready",
				"session", sessionID, "error", err)
			return
		}
	}
	ctx, cancel := context.WithTimeout(ctx, serviceLLMTimeout)
	defer cancel()

	presentation, err := gen.Generate(ContextWithSessionID(ctx, sessionID), core.AnswerPresentInput{
		TaskID:     taskID,
		AnswerText: output,
	})
	if err != nil {
		m.log().Debug("answer presentation generation failed",
			"session", sessionID, "task", taskID, "error", err)
		return
	}
	saved, err := store.SaveAnswerPresentation(ctx, sessionID, presentation)
	if err != nil {
		m.log().Debug("failed to persist the answer presentation",
			"session", sessionID, "task", taskID, "error", err)
		return
	}
	m.emitAnswerPresentationEvent(ctx, sessionID, saved)
}

// GenerateAnswerPresentationForTask is the MANUAL trigger (the "Оформить"
// action): one synchronous pass for the addressed task's persisted final
// output. Unlike the automatic pass it is NOT gated by the pre-gate
// heuristic (a short answer the heuristic auto-skipped can still be
// presented by hand — the service call may still decline), but it obeys the
// same feature gate and readiness discipline. Errors surface to the caller
// (a user-initiated action deserves a visible failure); nothing is
// persisted or announced unless the full pass succeeds.
func (m *Manager) GenerateAnswerPresentationForTask(ctx context.Context, sessionID, taskID string) (*AnswerPresentationRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("answer presentation: session id is required")
	}
	if strings.TrimSpace(taskID) == "" {
		return nil, errors.New("answer presentation: task id is required")
	}

	m.mu.RLock()
	gen := m.answerPresentGen
	enabled := m.answerPresentEnabled
	store := m.sessionStore
	taskStore := m.taskStore
	serviceLLMTimeout := m.serviceLLMTimeout
	serviceLLMGate := m.serviceLLMGate
	m.mu.RUnlock()
	if !enabled {
		return nil, errors.New("answer presentation is disabled")
	}
	if gen == nil {
		return nil, errAnswerPresentNoCaller
	}
	if store == nil {
		return nil, errors.New("answer presentation: no session store installed")
	}
	if taskStore == nil {
		return nil, errors.New("answer presentation: no task store installed")
	}

	task, err := taskStore.LoadTask(ctx, taskID)
	if err != nil {
		return nil, fmt.Errorf("answer presentation: loading the task: %w", err)
	}
	if task == nil {
		return nil, errors.New("answer presentation: the task was not found")
	}
	if task.SessionID != sessionID {
		return nil, errors.New("answer presentation: the task belongs to a different session")
	}
	output := strings.TrimSpace(task.FinalOutput)
	if output == "" {
		return nil, errors.New("answer presentation: the task has no final output to present")
	}

	// Readiness gate before the budget (ADR-066 D13), the automatic pass's
	// discipline; a gate failure is a visible, actionable error here.
	if serviceLLMGate != nil {
		if err := serviceLLMGate(ctx, string(core.ServiceKindAnswerPresent)); err != nil {
			return nil, fmt.Errorf("answer presentation: the model is not ready: %w", err)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, serviceLLMTimeout)
	defer cancel()

	presentation, err := gen.Generate(ContextWithSessionID(callCtx, sessionID), core.AnswerPresentInput{
		TaskID:     taskID,
		AnswerText: output,
	})
	if err != nil {
		return nil, err
	}
	saved, err := store.SaveAnswerPresentation(callCtx, sessionID, presentation)
	if err != nil {
		return nil, err
	}
	m.emitAnswerPresentationEvent(callCtx, sessionID, saved)
	return saved, nil
}

// Session-scoped "answer_presentation" event: the FULL persisted row — the
// frontend refetches rather than applying the payload (the event is the
// notification, GetAnswerPresentation the read path). The pass itself is
// the last writer, so no re-read is needed (contrast the multi-kind
// prompt-suggestions announcement).
func (m *Manager) emitAnswerPresentationEvent(ctx context.Context, sessionID string, saved *AnswerPresentationRecord) {
	if saved == nil {
		return
	}
	m.emitFunc(Event{
		SessionID: sessionID,
		Type:      "answer_presentation",
		Data: AnswerPresentationData{
			SessionID:    sessionID,
			Presentation: saved,
		},
	})
}
