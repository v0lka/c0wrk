package session

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/v0lka/c0wrk/core"
)

// Backend half of the answer-presentation feature (ADR-154, amended by
// ADR-156): a MANUAL pass that reformats one final answer into a
// self-contained HTML artifact on the user's explicit "Format" action. The
// pass is synchronous for the caller (the visible, user-initiated action
// deserves a visible failure), persisted as one row per ANSWER (not per
// task — a session's continuations each produce their own final answer and
// therefore their own artifact), and announced through the
// "answer_presentation" event (the frontend refetches — it never applies the
// payload). See specs/domains/answer-presentation.md.
//
// The finish hook's automatic pass was removed with ADR-156: nothing
// generates on task completion, so a presentation never competes with the
// task lifecycle and never costs tokens the user did not ask for.

// AnswerPresentationRecord is the persisted presentation row: the wire row
// and the answer_presentation event share. It carries core.AnswerPresentation's
// fields FLAT plus the row's storage identity (the session it belongs to)
// and its creation timestamp; the JSON shape is the documented wire row
// (session_id, answer_id, category, status, html, language, input_tokens,
// output_tokens, created_at, secondary_categories).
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
	AnswerID     string              `json:"answer_id"`     // the final answer this presentation reformats (its durable identity)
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
		AnswerID:            p.AnswerID,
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

// A nil caller makes the generator inert (Generate errors; the caller
// surfaces that as a failed Format action).
func NewAnswerPresentGenerator(caller LLMAnswerPresentCaller) *AnswerPresentGenerator {
	return &AnswerPresentGenerator{caller: caller}
}

// Generate runs one pass. Errors are the caller's to surface.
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
// disables the feature — every Format action fails with a clear error.
func (m *Manager) SetAnswerPresentGenerator(gen *AnswerPresentGenerator) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.answerPresentGen = gen
}

// Applies the EFFECTIVE answer_presentation gate (the conjunction
// experimental.enabled ∧ answer_presentation.enabled, resolved by the
// caller): a disabled feature refuses every generation request. See
// specs/domains/answer-presentation.md.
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

// answerTextLoader is the optional store capability the manual pass needs:
// the addressed final answer's text by its durable answer id. Implemented
// by *SQLiteSessionStore; a store without it cannot generate.
type answerTextLoader interface {
	LoadAnswerTextByAnswerID(ctx context.Context, sessionID, answerID string) (string, error)
}

// GenerateAnswerPresentationForAnswer is the MANUAL trigger (the "Format"
// action): one synchronous pass for the addressed final answer. The answer
// text is read from the session's own persisted answer row (the message
// carrying this answer id) — the finish text stays authoritative and the
// renderer can never inject substituted content. Errors surface to the
// caller (a user-initiated action deserves a visible failure); nothing is
// persisted or announced unless the full pass succeeds.
func (m *Manager) GenerateAnswerPresentationForAnswer(ctx context.Context, sessionID, answerID string) (*AnswerPresentationRecord, error) {
	if strings.TrimSpace(sessionID) == "" {
		return nil, errors.New("answer presentation: session id is required")
	}
	if strings.TrimSpace(answerID) == "" {
		return nil, errors.New("answer presentation: answer id is required")
	}

	m.mu.RLock()
	gen := m.answerPresentGen
	enabled := m.answerPresentEnabled
	store := m.sessionStore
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
	loader, ok := store.(answerTextLoader)
	if !ok {
		return nil, errors.New("answer presentation: the session store cannot load answers")
	}

	answerText, err := loader.LoadAnswerTextByAnswerID(ctx, sessionID, answerID)
	if err != nil {
		return nil, fmt.Errorf("answer presentation: loading the answer: %w", err)
	}
	if strings.TrimSpace(answerText) == "" {
		return nil, errors.New("answer presentation: the answer was not found")
	}

	// Readiness gate before the budget (ADR-066 D13): the embedded model's
	// cold load exceeds the service timeout, so arming it first would spend
	// the budget on the load. A gate failure is a visible, actionable error
	// here.
	if serviceLLMGate != nil {
		if err := serviceLLMGate(ctx, string(core.ServiceKindAnswerPresent)); err != nil {
			return nil, fmt.Errorf("answer presentation: the model is not ready: %w", err)
		}
	}
	callCtx, cancel := context.WithTimeout(ctx, serviceLLMTimeout)
	defer cancel()

	presentation, err := gen.Generate(ContextWithSessionID(callCtx, sessionID), core.AnswerPresentInput{
		AnswerID:   answerID,
		AnswerText: answerText,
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
// notification, the list read path is the source of truth). The pass itself
// is the last writer, so no re-read is needed (contrast the multi-kind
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
