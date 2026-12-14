package session

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
)

// This file pins the backend half of the answer presentation (ADR-154,
// amended by ADR-156): the MANUAL pass is the only trigger (no task
// completion ever generates), it reads the addressed final answer's
// persisted text, keys the row by the answer id (each continuation's final
// answer owns its own artifact), persists and announces the row, and
// surfaces errors to the caller.

// answerTestStore is a captureStore with the presentation-path methods
// wired: per-(session, answer) rows with SAVE-REPLACE semantics, an answer
// text map (the manual pass's input), a save-error injection seam and a
// save recorder.
type answerTestStore struct {
	*captureStore
	mu        sync.Mutex
	rows      map[string]*AnswerPresentationRecord // sessionID+"\x00"+answerID → row
	order     []*AnswerPresentationRecord          // every save, in order
	answers   map[string]string                    // sessionID+"\x00"+answerID → text
	saveErr   error
	answerErr error
}

func newAnswerTestStore() *answerTestStore {
	return &answerTestStore{
		captureStore: &captureStore{},
		rows:         make(map[string]*AnswerPresentationRecord),
		answers:      make(map[string]string),
	}
}

func (s *answerTestStore) setAnswer(sessionID, answerID, text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answers[sessionID+"\x00"+answerID] = text
}

func (s *answerTestStore) SaveAnswerPresentation(_ context.Context, sessionID string, p core.AnswerPresentation) (*AnswerPresentationRecord, error) {
	s.mu.Lock()
	if s.saveErr != nil {
		err := s.saveErr
		s.mu.Unlock()
		return nil, err
	}
	rec := newAnswerPresentationRecord(sessionID, p, time.Now().UTC())
	s.rows[sessionID+"\x00"+p.AnswerID] = rec
	s.order = append(s.order, rec)
	s.mu.Unlock()
	return rec, nil
}

func (s *answerTestStore) LoadAnswerPresentations(_ context.Context, sessionID string) ([]*AnswerPresentationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []*AnswerPresentationRecord
	for i := len(s.order) - 1; i >= 0; i-- {
		if s.order[i].SessionID == sessionID {
			out = append(out, s.order[i])
		}
	}
	return out, nil
}

func (s *answerTestStore) LoadAnswerPresentationByAnswerID(_ context.Context, answerID string) (*AnswerPresentationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *AnswerPresentationRecord
	for _, rec := range s.order {
		if rec.AnswerID == answerID {
			latest = rec
		}
	}
	return latest, nil
}

func (s *answerTestStore) LoadAnswerTextByAnswerID(_ context.Context, sessionID, answerID string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.answerErr != nil {
		return "", s.answerErr
	}
	return s.answers[sessionID+"\x00"+answerID], nil
}

func (s *answerTestStore) AnnotateLatestAssistantAnswerID(_ context.Context, _, _ string) error {
	return nil
}

func (s *answerTestStore) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

func (s *answerTestStore) rowCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func (s *answerTestStore) row(sessionID, answerID string) *AnswerPresentationRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[sessionID+"\x00"+answerID]
}

// recordingAnswerCaller is an LLMAnswerPresentCaller double.
type recordingAnswerCaller struct {
	mu     sync.Mutex
	calls  int
	inputs []core.AnswerPresentInput
	err    error
	result core.AnswerPresentation
}

var answerCallerSecondaries = []core.AnswerCategoryAssignment{
	{Category: core.AnswerCategoryDiagram, Sections: []string{"Flow diagram"}},
	{Category: core.AnswerCategoryExplainer, Sections: nil},
}

func newRecordingAnswerCaller() *recordingAnswerCaller {
	return &recordingAnswerCaller{
		result: core.AnswerPresentation{
			Category:            core.AnswerCategoryPlan,
			Status:              core.AnswerStatusGenerated,
			HTML:                "<p>rich</p>",
			Language:            "ru",
			InputTokens:         111,
			OutputTokens:        222,
			SecondaryCategories: answerCallerSecondaries,
		},
	}
}

func (c *recordingAnswerCaller) GenerateAnswerPresentation(_ context.Context, in core.AnswerPresentInput) (core.AnswerPresentation, error) {
	c.mu.Lock()
	c.calls++
	c.inputs = append(c.inputs, in)
	err, result := c.err, c.result
	c.mu.Unlock()
	if err != nil {
		return core.AnswerPresentation{}, err
	}
	// The real builder stamps the answer id host-side; mirror that.
	result.AnswerID = in.AnswerID
	return result, nil
}

func (c *recordingAnswerCaller) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *recordingAnswerCaller) input(i int) core.AnswerPresentInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inputs[i]
}

// newAnswerPresentManager wires a manager with the presentation generator
// (feature gate ON) and the test store.
func newAnswerPresentManager(t *testing.T, store *answerTestStore, caller *recordingAnswerCaller) (*Manager, *eventRecorder) {
	t.Helper()
	rec := &eventRecorder{}
	mgr := NewManager(nil, rec.record, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetAnswerPresentGenerator(NewAnswerPresentGenerator(caller))
	mgr.SetAnswerPresentationEnabled(true)
	return mgr, rec
}

// wirePresentationObj marshals a wire envelope (the answer_presentation
// event data nests the row under "presentation") and returns the row's
// deserialized wire form.
func wirePresentationObj(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal the wire payload: %v", err)
	}
	var env struct {
		Presentation map[string]any `json:"presentation"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal the wire payload %s: %v", raw, err)
	}
	if env.Presentation == nil {
		t.Fatalf("the wire payload %s carries no presentation object", raw)
	}
	return env.Presentation
}

func assertWireSecondaryCategories(t *testing.T, obj map[string]any, want []core.AnswerCategoryAssignment) {
	t.Helper()
	sec, ok := obj["secondary_categories"].([]any)
	if !ok {
		t.Fatalf("wire secondary_categories = %#v, want an array", obj["secondary_categories"])
	}
	if len(sec) != len(want) {
		t.Fatalf("wire secondary_categories = %v, want %d entries", sec, len(want))
	}
	for i, w := range want {
		entry, ok := sec[i].(map[string]any)
		if !ok {
			t.Fatalf("wire secondary_categories[%d] = %#v, want an object", i, sec[i])
		}
		if entry["category"] != string(w.Category) {
			t.Errorf("wire secondary_categories[%d].category = %v, want %q", i, entry["category"], w.Category)
		}
		sections, present := entry["sections"]
		if !present {
			t.Errorf("wire secondary_categories[%d] carries no sections key", i)
			continue
		}
		if w.Sections == nil {
			if sections != nil {
				t.Errorf("wire secondary_categories[%d].sections = %v, want JSON null", i, sections)
			}
			continue
		}
		got, ok := sections.([]any)
		if !ok || len(got) != len(w.Sections) {
			t.Fatalf("wire secondary_categories[%d].sections = %#v, want %v", i, sections, w.Sections)
		}
		for j, s := range w.Sections {
			if got[j] != s {
				t.Errorf("wire secondary_categories[%d].sections[%d] = %v, want %q", i, j, got[j], s)
			}
		}
	}
}

func assertWireSecondaryCategoriesNull(t *testing.T, obj map[string]any) {
	t.Helper()
	val, present := obj["secondary_categories"]
	if !present || val != nil {
		t.Fatalf("wire secondary_categories = %v (present=%v), want JSON null", val, present)
	}
}

func TestAnswerPresentation_ManualTriggerGeneratesFromPersistedAnswer(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-manual-session", "answer-1", "short answer")
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)

	row, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-manual-session", "answer-1")
	if err != nil {
		t.Fatalf("GenerateAnswerPresentationForAnswer: %v", err)
	}
	if got := caller.callCount(); got != 1 {
		t.Fatalf("calls = %d, want 1", got)
	}
	if in := caller.input(0); in.AnswerID != "answer-1" || in.AnswerText != "short answer" {
		t.Errorf("input = {%q %q}, want the persisted answer text", in.AnswerID, in.AnswerText)
	}
	if row == nil || row.HTML != "<p>rich</p>" || row.AnswerID != "answer-1" || row.SessionID != "ans-manual-session" {
		t.Errorf("returned row = %+v, want the generated row", row)
	}
	if row != nil && !answerSecondariesEqual(row.SecondaryCategories, answerCallerSecondaries) {
		t.Errorf("returned row secondaries = %+v, want the generated set", row.SecondaryCategories)
	}
	if got := store.row("ans-manual-session", "answer-1"); got == nil || got.HTML != "<p>rich</p>" {
		t.Errorf("store row = %+v, want the generated row", got)
	}
	if events := rec.ofType("answer_presentation"); len(events) != 1 {
		t.Errorf("answer_presentation events = %d, want 1", len(events))
	}
}

func TestAnswerPresentation_EventCarriesFullRowPayload(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-event-session", "answer-9", "the answer")
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-event-session", "answer-9"); err != nil {
		t.Fatalf("GenerateAnswerPresentationForAnswer: %v", err)
	}
	events := rec.ofType("answer_presentation")
	if len(events) != 1 {
		t.Fatalf("answer_presentation events = %d, want 1", len(events))
	}
	data, ok := events[0].Data.(AnswerPresentationData)
	if !ok {
		t.Fatalf("event Data = %T, want AnswerPresentationData", events[0].Data)
	}
	p := data.Presentation
	if p == nil {
		t.Fatal("data Presentation = nil")
	}
	switch {
	case p.SessionID != "ans-event-session":
		t.Errorf("row SessionID = %q", p.SessionID)
	case p.AnswerID != "answer-9":
		t.Errorf("row AnswerID = %q, want answer-9", p.AnswerID)
	case p.Category != core.AnswerCategoryPlan || p.Status != core.AnswerStatusGenerated:
		t.Errorf("row = {%s %s}, want plan/generated", p.Category, p.Status)
	case p.HTML != "<p>rich</p>" || p.Language != "ru":
		t.Errorf("row html/lang = %q/%q", p.HTML, p.Language)
	case p.InputTokens != 111 || p.OutputTokens != 222:
		t.Errorf("row tokens = %d/%d", p.InputTokens, p.OutputTokens)
	case p.CreatedAt.IsZero():
		t.Error("row CreatedAt = zero")
	case !answerSecondariesEqual(p.SecondaryCategories, answerCallerSecondaries):
		t.Errorf("row SecondaryCategories = %+v, want the caller's set verbatim %+v", p.SecondaryCategories, answerCallerSecondaries)
	}
	assertWireSecondaryCategories(t, wirePresentationObj(t, data), answerCallerSecondaries)
}

func TestAnswerPresentation_DeclinedPassPersistsRow(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-decline-session", "answer-1", "prose only")
	caller := newRecordingAnswerCaller()
	caller.mu.Lock()
	caller.result = core.AnswerPresentation{Category: core.AnswerCategoryProse, Status: core.AnswerStatusDeclined, Language: "ru", InputTokens: 50, OutputTokens: 3}
	caller.mu.Unlock()
	mgr, rec := newAnswerPresentManager(t, store, caller)

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-decline-session", "answer-1"); err != nil {
		t.Fatalf("GenerateAnswerPresentationForAnswer: %v", err)
	}
	row := store.row("ans-decline-session", "answer-1")
	if row == nil {
		t.Fatal("no declined row persisted")
	}
	if row.Status != core.AnswerStatusDeclined || row.HTML != "" || row.Category != core.AnswerCategoryProse {
		t.Errorf("declined row = {%s %s %q}", row.Category, row.Status, row.HTML)
	}
	events := rec.ofType("answer_presentation")
	if len(events) != 1 {
		t.Fatalf("answer_presentation events = %d, want 1", len(events))
	}
	assertWireSecondaryCategoriesNull(t, wirePresentationObj(t, events[0].Data))
}

// TestAnswerPresentation_EachAnswerOwnRow pins the multi-continuation
// contract: two final answers of ONE session get two independent rows, and
// reformatting one replaces only its own row.
func TestAnswerPresentation_EachAnswerOwnRow(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-multi", "answer-a", "first final answer")
	store.setAnswer("ans-multi", "answer-b", "second final answer")
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-multi", "answer-a"); err != nil {
		t.Fatalf("answer-a pass: %v", err)
	}
	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-multi", "answer-b"); err != nil {
		t.Fatalf("answer-b pass: %v", err)
	}
	if got := store.rowCount(); got != 2 {
		t.Fatalf("rows = %d, want 2 (one per final answer)", got)
	}
	if got := caller.input(0).AnswerText; got != "first final answer" {
		t.Errorf("answer-a input = %q", got)
	}
	if got := caller.input(1).AnswerText; got != "second final answer" {
		t.Errorf("answer-b input = %q", got)
	}
	// Reformat answer-a only: its row is replaced, answer-b stays.
	caller.mu.Lock()
	caller.result.HTML = "<p>reformatted</p>"
	caller.mu.Unlock()
	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-multi", "answer-a"); err != nil {
		t.Fatalf("answer-a reformat: %v", err)
	}
	if got := store.rowCount(); got != 2 {
		t.Fatalf("rows after reformat = %d, want 2", got)
	}
	if got := store.row("ans-multi", "answer-a"); got == nil || got.HTML != "<p>reformatted</p>" {
		t.Errorf("answer-a row = %+v, want the reformatted fragment", got)
	}
	if got := store.row("ans-multi", "answer-b"); got == nil || got.HTML != "<p>rich</p>" {
		t.Errorf("answer-b row = %+v, want it untouched", got)
	}
}

// TestAnswerPresentation_NoAutoGenerationOnFinish pins the manual-only
// trigger: a task completion never generates a presentation.
func TestAnswerPresentation_NoAutoGenerationOnFinish(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)

	mgr.emitTaskComplete("ans-auto-session", &core.HandleResult{Output: "a long structured answer"}, nil)
	if got := caller.callCount(); got != 0 {
		t.Fatalf("calls after task completion = %d, want 0 (manual-only)", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Fatalf("saves after task completion = %d, want 0", got)
	}
	if events := rec.ofType("answer_presentation"); len(events) != 0 {
		t.Fatalf("answer_presentation events = %d, want 0", len(events))
	}
}

func TestAnswerPresentation_ManualTriggerRejectsBadRequests(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-manualbad-session", "answer-3", "   ")
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)

	cases := []struct {
		name      string
		sessionID string
		answerID  string
	}{
		{"empty session id", "", "answer-1"},
		{"empty answer id", "ans-manualbad-session", " "},
		{"unknown answer", "ans-manualbad-session", "answer-404"},
		{"blank answer text", "ans-manualbad-session", "answer-3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), tc.sessionID, tc.answerID); err == nil {
				t.Errorf("manual trigger (%s) = nil error, want a rejection", tc.name)
			}
		})
	}

	mgr.SetAnswerPresentationEnabled(false)
	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-manualbad-session", "answer-404"); err == nil {
		t.Error("manual trigger while disabled = nil error, want the disabled error")
	}
	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 across all rejections", got)
	}
}

func TestAnswerPresentation_ManualTriggerSurfacesErrors(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-err", "answer-1", "the answer")
	caller := newRecordingAnswerCaller()
	caller.mu.Lock()
	caller.err = errors.New("provider unreachable")
	caller.mu.Unlock()
	mgr, rec := newAnswerPresentManager(t, store, caller)

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-err", "answer-1"); err == nil {
		t.Fatal("failing caller = nil error, want the surfaced failure")
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("saves = %d, want 0", got)
	}
	if events := rec.ofType("answer_presentation"); len(events) != 0 {
		t.Errorf("events = %d, want 0", len(events))
	}

	// A store save failure surfaces too.
	caller.mu.Lock()
	caller.err = nil
	caller.mu.Unlock()
	store.saveErr = errors.New("disk full")
	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-err", "answer-1"); err == nil {
		t.Fatal("save failure = nil error, want the surfaced failure")
	}
}

func TestAnswerPresentation_NoGeneratorIsInert(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-inert", "answer-1", "the answer")
	mgr := NewManager(nil, func(Event) {}, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetAnswerPresentationEnabled(true)

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-inert", "answer-1"); err == nil {
		t.Fatal("nil generator = nil error, want an inert refusal")
	}
}

func TestAnswerPresentation_GateFailureRefuses(t *testing.T) {
	store := newAnswerTestStore()
	store.setAnswer("ans-gate", "answer-1", "the answer")
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)
	mgr.serviceLLMGate = func(context.Context, string) error { return errors.New("model not ready") }

	if _, err := mgr.GenerateAnswerPresentationForAnswer(context.Background(), "ans-gate", "answer-1"); err == nil {
		t.Fatal("gate failure = nil error, want an actionable refusal")
	}
	if got := caller.callCount(); got != 0 {
		t.Errorf("calls = %d, want 0", got)
	}
}
