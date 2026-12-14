package backend

import (
	"errors"
	"fmt"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/session"
)

// RPC surface of the answer-presentation bridge (ADR-154): the restore read
// path, the manual regeneration trigger, and the config gate toggle. The
// finish hook, persistence, and the session-scoped "answer_presentation"
// event live in backend/session (answer_present.go); this layer only routes
// and reads, fail-open like the whole subsystem.
// See specs/domains/answer-presentation.md.

// AnswerPresentationResponse is the GetAnswerPresentations and
// GenerateAnswerPresentation payload: the addressed session plus its
// presentation rows (one per final answer). The list is empty when the
// session has none — a valid state, never an error (the read path is
// fail-open: a store read failure degrades to the same shape with a Debug
// log).
type AnswerPresentationResponse struct {
	SessionID string `json:"session_id"` // addressed session, verbatim
	// Presentations are the session's persisted rows, newest first, keyed to
	// their final answers by answer_id.
	Presentations []*session.AnswerPresentationRecord `json:"presentations"`
	// Presentation is the single row a Generate request produced (nil on a
	// list read — the list carries Presentations instead).
	Presentation *session.AnswerPresentationRecord `json:"presentation"`
}

// GetAnswerPresentations returns every answer-presentation row of the
// session (ADR-154, keyed by ADR-156): each row carries the answer_id the
// frontend correlates with its final assistant message, so a session with
// several continuations sees each answer's own artifact. An empty or
// unknown session id yields an empty list; a store read failure degrades
// the same way (fail-open, D9 — never an error).
func (f *FrontendAPI) GetAnswerPresentations(sessionID string) AnswerPresentationResponse {
	f.seedAcquire()
	resp := AnswerPresentationResponse{SessionID: sessionID, Presentations: []*session.AnswerPresentationRecord{}}
	if sessionID == "" || f.store == nil {
		return resp
	}
	ctx, cancel := f.storeOpCtx()
	defer cancel()
	recs, err := f.store.LoadAnswerPresentations(ctx, sessionID)
	if err != nil {
		f.log().Debug("answer presentation: rows unavailable",
			"session", sessionID, "error", err)
		return resp
	}
	if recs != nil {
		resp.Presentations = recs
	}
	return resp
}

// GetAnswerPresentation is kept as a thin compatibility read: the session's
// rows list. (External callers use GetAnswerPresentations.)
func (f *FrontendAPI) GetAnswerPresentation(sessionID string) AnswerPresentationResponse {
	return f.GetAnswerPresentations(sessionID)
}

// GenerateAnswerPresentation is the MANUAL trigger (the "Format" action):
// one synchronous generation pass for the addressed final answer (its
// persisted answer row), atomically replacing the answer's row and emitting
// the session-scoped "answer_presentation" event. It obeys the effective
// feature gate and the embedded-model readiness discipline (the gate runs
// BEFORE the request budget, ADR-066 D13 — a cold load is never charged to
// the call).
func (f *FrontendAPI) GenerateAnswerPresentation(sessionID, answerID string) (*AnswerPresentationResponse, error) {
	// Fail fast on the disabled feature BEFORE the embedded warm-up: the
	// interactive gate may spend minutes on a cold load, and a disabled
	// refusal after that wait is the worst possible ordering.
	f.configMu.RLock()
	gate := AnswerPresentationEnabled(f.config)
	f.configMu.RUnlock()
	if !gate {
		return nil, errors.New("answer presentation is disabled")
	}

	if f.app == nil || f.app.Manager() == nil {
		return nil, errors.New("session manager not initialized")
	}

	// The embedded model must be resident BEFORE this request's budget
	// starts (the OptimizePrompt discipline); no-op for other providers.
	if err := f.serviceEmbeddedGateInteractive(f.ctx(), config.ServiceModelAnswerPresent); err != nil {
		return nil, err
	}

	rec, err := f.app.Manager().GenerateAnswerPresentationForAnswer(f.ctx(), sessionID, answerID)
	if err != nil {
		return nil, err
	}
	return &AnswerPresentationResponse{SessionID: sessionID, Presentation: rec}, nil
}

// SetAnswerPresentationEnabled toggles the answer_presentation.enabled gate
// (ADR-154 D6) and persists it. A request matching the stored value is a
// no-op; a failed disk write rolls the in-memory value back. On success the
// manager's EFFECTIVE gate (experimental.enabled ∧ answer_presentation.
// enabled) flips in the same beat (no restart) and config:updated is
// announced. The persisted key is the own flag alone — the experimental
// master switch stays a separate toggle, re-resolving the conjunction
// through its own path.
func (f *FrontendAPI) SetAnswerPresentationEnabled(enabled bool) error {
	f.configMu.Lock()
	defer f.configMu.Unlock()

	if f.config == nil {
		return errors.New("config not initialized")
	}
	if f.configPath == "" {
		return errors.New("config path not set")
	}
	if f.config.AnswerPresentation.Enabled == enabled {
		return nil // already in the requested state — no state change
	}

	prev := f.config.AnswerPresentation.Enabled
	f.config.AnswerPresentation.Enabled = enabled
	if err := config.Save(f.config, f.configPath); err != nil {
		f.config.AnswerPresentation.Enabled = prev
		return fmt.Errorf("failed to persist answer-presentation config: %w", err)
	}
	f.applyAnswerPresentationChange()
	f.emitConfigUpdated()
	return nil
}

// applyAnswerPresentationChange pushes the freshly persisted EFFECTIVE gate
// (the AnswerPresentationEnabled conjunction) onto the session manager so
// the outcome gate flips without a restart. Best-effort by contract: an
// absent app or manager (early startup, tests) skips the push — the
// persisted config remains the source of truth and is re-applied at the
// next launch (the manager is seeded from config at construction). Callers
// must hold configMu and call it only after a successful write.
func (f *FrontendAPI) applyAnswerPresentationChange() {
	if f.app == nil {
		return
	}
	if mgr := f.app.Manager(); mgr != nil {
		mgr.SetAnswerPresentationEnabled(AnswerPresentationEnabled(f.config))
	}
}
