package session

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
	"github.com/v0lka/c0wrk/core/router"
)

// This file pins the backend half of the answer-presentation trigger
// (ADR-154): the outcome gate on emitTaskComplete (full/partial fire,
// cancelled/paused/failed/aborted never do — the typed status, not the
// completion string), the deterministic pre-gate heuristic (pure, unit
// tested; the manual path is NOT gated by it), the fail-open discipline
// (an LLM error or a store failure is a Debug log and no presentation),
// the atomic replace on a repeated finish (one row per (session, task)),
// the full-row event payload, the zero-cost disabled posture, and the
// manual regeneration trigger.

// answerTestStore is a captureStore with the presentation-path methods
// wired: per-(session, task) rows with SAVE-REPLACE semantics (mirroring
// the SQLite contract), a save-error injection seam, a save recorder, and
// a per-save completion signal for sequencing passes deterministically.
type answerTestStore struct {
	*captureStore
	mu        sync.Mutex
	rows      map[string]*AnswerPresentationRecord // sessionID+"\x00"+taskID → row
	order     []*AnswerPresentationRecord          // every save, in order
	savesDone chan struct{}                        // one send per successful save
	saveErr   error
}

func newAnswerTestStore() *answerTestStore {
	return &answerTestStore{
		captureStore: &captureStore{},
		rows:         make(map[string]*AnswerPresentationRecord),
		savesDone:    make(chan struct{}, 32),
	}
}

func (s *answerTestStore) SaveAnswerPresentation(_ context.Context, sessionID string, p core.AnswerPresentation) (*AnswerPresentationRecord, error) {
	s.mu.Lock()
	if s.saveErr != nil {
		s.mu.Unlock()
		return nil, s.saveErr
	}
	rec := &AnswerPresentationRecord{AnswerPresentation: p, SessionID: sessionID, CreatedAt: time.Now().UTC()}
	s.rows[sessionID+"\x00"+p.TaskID] = rec
	s.order = append(s.order, rec)
	s.mu.Unlock()
	s.savesDone <- struct{}{}
	return rec, nil
}

func (s *answerTestStore) LoadLatestAnswerPresentation(_ context.Context, sessionID string) (*AnswerPresentationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *AnswerPresentationRecord
	for _, rec := range s.order {
		if rec.SessionID == sessionID {
			latest = rec
		}
	}
	return latest, nil
}

func (s *answerTestStore) LoadAnswerPresentationByTask(_ context.Context, taskID string) (*AnswerPresentationRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var latest *AnswerPresentationRecord
	for _, rec := range s.order {
		if rec.TaskID == taskID {
			latest = rec
		}
	}
	return latest, nil
}

func (s *answerTestStore) saveCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.order)
}

// rowCount is the number of DISTINCT (session, task) rows the store holds —
// the duplicate-free contract a repeated finish must keep at one.
func (s *answerTestStore) rowCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.rows)
}

func (s *answerTestStore) row(sessionID, taskID string) *AnswerPresentationRecord {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.rows[sessionID+"\x00"+taskID]
}

// recordingAnswerCaller is an LLMAnswerPresentCaller double: it reports when
// it ran, with which inputs, and can be armed with an error or a custom
// result.
type recordingAnswerCaller struct {
	mu     sync.Mutex
	calls  int
	inputs []core.AnswerPresentInput
	err    error
	result core.AnswerPresentation
}

// answerCallerSecondaries is the recording caller's default secondary set:
// one assignment with its section heading, one without — the full wire
// shape (nil sections marshal as the JSON null).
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
	// The real builder stamps the input's task id host-side; mirror that so
	// the row key flows through the pipeline exactly as in production.
	result.TaskID = in.TaskID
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

// answerTestBlackboard is a minimal PersistableBlackboard: only TaskID is
// observable; every persistence hook is a no-op.
type answerTestBlackboard struct {
	*conductor.MapBlackboard
	taskID string
}

var _ core.PersistableBlackboard = (*answerTestBlackboard)(nil)

func (b *answerTestBlackboard) SetEmitter(core.Emitter)            {}
func (b *answerTestBlackboard) SetRouting(*router.RoutingDecision) {}
func (b *answerTestBlackboard) Routing() *router.RoutingDecision   { return nil }
func (b *answerTestBlackboard) CompleteTask(int)                   {}
func (b *answerTestBlackboard) FailTask()                          {}
func (b *answerTestBlackboard) CancelTask()                        {}
func (b *answerTestBlackboard) PauseTask()                         {}
func (b *answerTestBlackboard) ReactivateTask()                    {}
func (b *answerTestBlackboard) TaskID() string                     { return b.taskID }

// newAnswerPresentManager wires a manager with the presentation generator
// (feature gate ON, default 400-char pre-gate floor) and the test store,
// returning the event recorder alongside.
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

// answerWorthyOutput is a pre-gate-worthy answer: >400 characters and headed.
func answerWorthyOutput() string {
	return strings.Repeat("word ", 100) + "\n# Findings\n- one\n- two\n"
}

// answerTestResult builds a HandleResult carrying the output and a
// blackboard with the task id (the row key the finish hook reads).
func answerTestResult(output, taskID string, status conductor.ExecutionStatus) *core.HandleResult {
	return &core.HandleResult{
		Output:     output,
		Status:     status,
		Blackboard: &answerTestBlackboard{MapBlackboard: conductor.NewMapBlackboard(), taskID: taskID},
	}
}

// wirePresentationObj marshals a wire envelope (the answer_presentation
// event data nests the row under "presentation") and returns the row's
// deserialized wire form — the JSON-level pin that the embedded core
// fields marshal FLAT at the row's top level, so secondary_categories
// rides the event payload without any event-side re-declaration.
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

// assertWireSecondaryCategories pins the flat wire key: present as an
// array carrying the assignment set verbatim — category tokens and
// sections, sections null when the assignment names none (nil and empty
// are distinct on the wire).
func assertWireSecondaryCategories(t *testing.T, obj map[string]any, want []core.AnswerCategoryAssignment) {
	t.Helper()
	sec, ok := obj["secondary_categories"].([]any)
	if !ok {
		t.Fatalf("wire secondary_categories = %#v, want an array (the flat row key is missing)", obj["secondary_categories"])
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
				t.Errorf("wire secondary_categories[%d].sections = %v, want the JSON null (the assignment names none)", i, sections)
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

// assertWireSecondaryCategoriesNull pins the canonical none on the wire:
// the flat secondary_categories key is present with the JSON null — never
// an empty array, never dropped.
func assertWireSecondaryCategoriesNull(t *testing.T, obj map[string]any) {
	t.Helper()
	val, present := obj["secondary_categories"]
	if !present || val != nil {
		t.Fatalf("wire secondary_categories = %v (present=%v), want the JSON null (the canonical none)", val, present)
	}
}

// TestAnswerPresentationOutcomeGate pins the ADR-088-style outcome gate: full
// and partial finishes each fire exactly one generation pass; cancelled,
// paused, failed, and aborted finishes never fire one — not even the
// readiness gate runs. Cancelled and Paused deliberately share the "partial"
// completion string with a degraded outcome, so the gate must read the typed
// status.
func TestAnswerPresentationOutcomeGate(t *testing.T) {
	tests := []struct {
		name       string
		status     conductor.ExecutionStatus
		completion string
		wantCalls  int
	}{
		{"full success triggers", conductor.ExecutionStatusSuccess, "full", 1},
		{"partial triggers", conductor.ExecutionStatusPartial, "partial", 1},
		{"cancelled never triggers", conductor.ExecutionStatusCancelled, "partial", 0},
		{"paused never triggers", conductor.ExecutionStatusPaused, "partial", 0},
		{"failed never triggers", conductor.ExecutionStatusFailed, "failed", 0},
		{"aborted never triggers", conductor.ExecutionStatusAborted, "aborted", 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			store := newAnswerTestStore()
			caller := newRecordingAnswerCaller()
			mgr, rec := newAnswerPresentManager(t, store, caller)
			const id = "ans-gate-session"
			suggestTestSession(mgr, id, "proj-1")
			mgr.SetServiceLLMGate(func(_ context.Context, kind string) error {
				if want := string(core.ServiceKindAnswerPresent); kind != want {
					t.Errorf("gate kind = %q, want %q", kind, want)
				}
				if tc.wantCalls == 0 {
					t.Error("the readiness gate ran for a non-triggering outcome")
				}
				return nil
			})
			if tc.completion != "full" {
				captureManagerDiagnostics(t, mgr, warningDiagnostic("degraded task completion without resumable safety net",
					map[string]string{"session": id, "completion": tc.completion}))
			}

			mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", tc.status), nil)
			mgr.Shutdown() // join the background pass before asserting

			if got := caller.callCount(); got != tc.wantCalls {
				t.Fatalf("generation calls = %d, want %d", got, tc.wantCalls)
			}
			if tc.wantCalls == 0 {
				if got := rec.ofType("answer_presentation"); len(got) != 0 {
					t.Errorf("answer_presentation events = %d, want 0", len(got))
				}
				if got := store.saveCount(); got != 0 {
					t.Errorf("store saves = %d, want 0", got)
				}
				return
			}
			// The triggering task's id and the finish output ride the input.
			in := caller.input(0)
			if in.TaskID != "task-1" {
				t.Errorf("input TaskID = %q, want task-1", in.TaskID)
			}
			if in.AnswerText != answerWorthyOutput() {
				t.Errorf("input AnswerText = %d chars, want the finish output verbatim", len(in.AnswerText))
			}
		})
	}
}

// TestAnswerPresentationNilResultIsAFullSuccess keeps the typed-status
// contract: a nil result classifies as a full success (the outcome gate
// passes, the finish stays clean). With no output text and no task id there
// is nothing to present, so the pre-gate skips — the pass is a silent skip,
// never an error or an LLM call.
func TestAnswerPresentationNilResultIsAFullSuccess(t *testing.T) {
	if !answerPresentOutcomeTriggers(nil) {
		t.Fatal("answerPresentOutcomeTriggers(nil) = false, want true (a nil result is a full success)")
	}
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-nil-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, nil, nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 (a nil result carries no answer text)", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0", len(got))
	}
}

// TestAnswerPresentAutoWorthy pins the pre-gate heuristic as a PURE
// function: the length floor counts CHARACTERS (not bytes — the answer's
// language does not move the floor), and the marker leg recognizes headings,
// bullets, ordered items, table rows, and fenced code blocks. Skip = either
// leg failing.
func TestAnswerPresentAutoWorthy(t *testing.T) {
	long := strings.Repeat("word ", 100) // 500 chars
	short := "short answer"
	markerText := func(marker string) string { return long + "\n" + marker + "\n" }
	// 400 Cyrillic runes = ~800 bytes: the floor counts runes.
	cyrillic := strings.Repeat("слово", 80) // 400 runes exactly

	tests := []struct {
		name     string
		text     string
		minChars int
		want     bool
	}{
		{"empty text never passes", "", 0, false},
		{"whitespace-only text never passes", "   \n\t ", 0, false},
		{"short text without markers skips", short, 400, false},
		{"short text with a heading still skips (length leg)", short + "\n# H\n", 400, false},
		{"long text without markers skips (marker leg)", long, 400, false},
		{"long text with a heading passes", markerText("# Findings"), 400, true},
		{"long text with a bullet passes", markerText("- item"), 400, true},
		{"long text with an asterisk bullet passes", markerText("* item"), 400, true},
		{"long text with a plus bullet passes", markerText("+ item"), 400, true},
		{"long text with an ordered item passes", markerText("1. step"), 400, true},
		{"long text with a paren ordered item passes", markerText("42) step"), 400, true},
		{"long text with a table row passes", markerText("| a | b |"), 400, true},
		{"long text with a fenced code block passes", markerText("```go"), 400, true},
		{"long text with a tilde fence passes", markerText("~~~"), 400, true},
		{"lone table pipe is not a marker", markerText("4 | 5"), 400, false},
		{"indented code alone is not a marker", "    " + long, 400, false},
		{"floor zero keeps the marker leg", markerText("# H"), 0, true},
		{"floor zero without markers still skips", long, 0, false},
		{"rune counting: exactly the floor passes with a marker", cyrillic + "\n# H\n", 400, true},
		{"rune counting: below the floor skips (bytes would pass)", strings.Repeat("слово", 79) + "\n# H\n", 400, false},
		{"trimmed length decides, not raw padding", "   \n" + long + "\n# H\n  ", 400, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := answerPresentAutoWorthy(tc.text, tc.minChars); got != tc.want {
				t.Errorf("answerPresentAutoWorthy(%d chars, floor %d) = %v, want %v",
					len(tc.text), tc.minChars, got, tc.want)
			}
		})
	}
}

// TestAnswerPresentation_PreGateSkipsShortAnswers pins the zero-cost
// contract: an answer below the floor or without structural markers never
// reaches the LLM. The MANUAL path is not gated by the heuristic — that half
// lives in TestAnswerPresentation_ManualTriggerNotPreGated.
func TestAnswerPresentation_PreGateSkipsShortAnswers(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-pregate-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult("short", "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.emitTaskComplete(id, answerTestResult(strings.Repeat("plain prose ", 60), "task-2", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 (pre-gate skips short and structure-free answers)", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0", len(got))
	}
}

// TestAnswerPresentation_NoTaskIDSkips pins the row-key guard: without a
// task id (no persistent blackboard on the result) there is no (session,
// task) to key the row on, so the pass never starts.
func TestAnswerPresentation_NoTaskIDSkips(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)
	const id = "ans-notask-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, &core.HandleResult{Output: answerWorthyOutput(), Status: conductor.ExecutionStatusSuccess}, nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 (no task id to key the row)", got)
	}
}

// TestAnswerPresentation_RepeatedFinishReplacesRow pins the idempotency
// contract: a re-finish of the same (session, task) generates again but the
// store ends with ONE row carrying the second pass — never a duplicate.
// The first pass's save completion sequences the two passes (the tracker
// cannot spawn again after a Shutdown, so both finish before one join).
func TestAnswerPresentation_RepeatedFinishReplacesRow(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)
	const id = "ans-repeat-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	<-store.savesDone // the first pass fully landed (read + save are past)
	first := store.row(id, "task-1")
	if first == nil {
		t.Fatal("no row after the first finish")
	}

	// A second pass produces DIFFERENT content: re-arm the caller (safe —
	// the first pass already consumed its snapshot).
	caller.mu.Lock()
	caller.result.HTML = "<p>second pass</p>"
	caller.mu.Unlock()
	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 2 {
		t.Fatalf("generation calls = %d, want 2 (each finish generates)", got)
	}
	if got := store.rowCount(); got != 1 {
		t.Fatalf("distinct rows = %d, want 1 (a repeated finish replaces, never duplicates)", got)
	}
	if got := store.saveCount(); got != 2 {
		t.Errorf("store saves = %d, want 2", got)
	}
	row := store.row(id, "task-1")
	if row.HTML != "<p>second pass</p>" {
		t.Errorf("row HTML = %q, want the second pass's fragment", row.HTML)
	}
	if row.CreatedAt.Before(first.CreatedAt) {
		t.Errorf("row CreatedAt = %s, want >= the first pass's %s", row.CreatedAt, first.CreatedAt)
	}
}

// TestAnswerPresentation_EventCarriesFullRowPayload pins the announcement:
// one session-scoped answer_presentation event per successful pass, whose
// payload carries the FULL persisted row (task id, category, status, html,
// language, token counts, secondary category set) — the notification, not
// the render source. The secondary set is pinned BOTH typed and at the
// wire level: the flat secondary_categories row key marshals inside the
// payload's presentation object.
func TestAnswerPresentation_EventCarriesFullRowPayload(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-event-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-9", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	events := rec.ofType("answer_presentation")
	if len(events) != 1 {
		t.Fatalf("answer_presentation events = %d, want 1", len(events))
	}
	e := events[0]
	if e.SessionID != id {
		t.Errorf("event SessionID = %q, want %q", e.SessionID, id)
	}
	data, ok := e.Data.(AnswerPresentationData)
	if !ok {
		t.Fatalf("event Data = %T, want AnswerPresentationData", e.Data)
	}
	if data.SessionID != id {
		t.Errorf("data SessionID = %q, want %q", data.SessionID, id)
	}
	p := data.Presentation
	if p == nil {
		t.Fatal("data Presentation = nil, want the full row")
	}
	switch {
	case p.SessionID != id:
		t.Errorf("row SessionID = %q, want %q", p.SessionID, id)
	case p.TaskID != "task-9":
		t.Errorf("row TaskID = %q, want task-9", p.TaskID)
	case p.Category != core.AnswerCategoryPlan:
		t.Errorf("row Category = %q, want plan", p.Category)
	case p.Status != core.AnswerStatusGenerated:
		t.Errorf("row Status = %q, want generated", p.Status)
	case p.HTML != "<p>rich</p>":
		t.Errorf("row HTML = %q, want the generated fragment", p.HTML)
	case p.Language != "ru":
		t.Errorf("row Language = %q, want ru", p.Language)
	case p.InputTokens != 111 || p.OutputTokens != 222:
		t.Errorf("row tokens = %d/%d, want 111/222", p.InputTokens, p.OutputTokens)
	case !answerSecondariesEqual(p.SecondaryCategories, answerCallerSecondaries):
		t.Errorf("row SecondaryCategories = %+v, want the caller's set verbatim %+v", p.SecondaryCategories, answerCallerSecondaries)
	case p.CreatedAt.IsZero():
		t.Error("row CreatedAt = zero, want the store-stamped timestamp")
	}

	// The wire pin: the serialized payload carries secondary_categories
	// flat at the row's top level — the set verbatim, sections null when
	// the assignment names none.
	assertWireSecondaryCategories(t, wirePresentationObj(t, data), answerCallerSecondaries)
}

// TestAnswerPresentation_DeclinedPassPersistsRow pins the decline semantics:
// a declined presentation is a SUCCESSFUL pass — its row (category prose,
// empty fragment, token cost) is persisted and announced like any other. A
// decline carries NO secondary categories (both the model's prose decline
// and the fail-safe fallback after nudge-loop exhaustion resolve to this
// shape: no form, no fragment sections to map) — nil typed, the canonical
// JSON null on the event wire.
func TestAnswerPresentation_DeclinedPassPersistsRow(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	caller.mu.Lock()
	caller.result = core.AnswerPresentation{Category: core.AnswerCategoryProse, Status: core.AnswerStatusDeclined, Language: "ru", InputTokens: 50, OutputTokens: 3}
	caller.mu.Unlock()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-decline-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 1 {
		t.Fatalf("generation calls = %d, want 1", got)
	}
	row := store.row(id, "task-1")
	if row == nil {
		t.Fatal("no row after a declined pass, want the declined row persisted")
	}
	if row.Status != core.AnswerStatusDeclined || row.HTML != "" || row.Category != core.AnswerCategoryProse {
		t.Errorf("declined row = {%s %s %q}, want {prose declined \"\"}", row.Category, row.Status, row.HTML)
	}
	if row.SecondaryCategories != nil {
		t.Errorf("declined row SecondaryCategories = %+v, want nil (a decline has no fragment sections to map)", row.SecondaryCategories)
	}
	events := rec.ofType("answer_presentation")
	if len(events) != 1 {
		t.Fatalf("answer_presentation events = %d, want 1 (a decline is still announced)", len(events))
	}
	// The wire carries the canonical none: the event payload's flat
	// secondary_categories key is the JSON null, never an empty array.
	assertWireSecondaryCategoriesNull(t, wirePresentationObj(t, events[0].Data))
}

// TestAnswerPresentation_LLMErrorIsFailOpen pins the fail-open half of the
// discipline: a generation error degrades to a Debug log and "no
// presentation" — no row, no event, no surfaced failure, and the LLM call
// itself still ran.
func TestAnswerPresentation_LLMErrorIsFailOpen(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	caller.mu.Lock()
	caller.err = errLLMAnswerTest
	caller.mu.Unlock()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-llmerr-session"
	suggestTestSession(mgr, id, "proj-1")
	logs := captureManagerLogs(t, mgr)

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 1 {
		t.Errorf("generation calls = %d, want 1 (the call itself ran)", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0 after a generation failure", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 after a generation failure", len(got))
	}
	if !logs.hasDebug("answer presentation generation failed") {
		t.Error(`no Debug record "answer presentation generation failed" after a generation failure`)
	}
	if !logs.hasAttr("session", id) {
		t.Error("the fail-open Debug record does not name the session")
	}
}

// errLLMAnswerTest is the injected transport failure.
var errLLMAnswerTest = &llmAnswerTestError{}

type llmAnswerTestError struct{}

func (*llmAnswerTestError) Error() string { return "answer present test: provider unreachable" }

// TestAnswerPresentation_StoreFailureStaysSilent pins the persistence
// failure half of the fail-open discipline: a store write error degrades to
// a Debug log and no event — never a panic or a surfaced failure.
func TestAnswerPresentation_StoreFailureStaysSilent(t *testing.T) {
	store := newAnswerTestStore()
	store.saveErr = errLLMAnswerTest
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-storeerr-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 1 {
		t.Errorf("generation calls = %d, want 1 (the LLM call itself still ran)", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 when the save fails", len(got))
	}
}

// TestAnswerPresentation_DisabledCostsNothing pins the gate: with the
// feature disabled a finish spends zero LLM calls, writes, and events — the
// guards run synchronously, not even the goroutine spawns.
func TestAnswerPresentation_DisabledCostsNothing(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	mgr.SetAnswerPresentationEnabled(false)
	const id = "ans-disabled-session"
	suggestTestSession(mgr, id, "proj-1")
	mgr.SetServiceLLMGate(func(context.Context, string) error {
		t.Error("the readiness gate ran while the feature is disabled")
		return nil
	})

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 while disabled", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0 while disabled", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 while disabled", len(got))
	}
}

// TestAnswerPresentation_GateFailureSkipsGeneration pins the readiness
// ordering: a failed embedded-model gate skips the whole pass before the
// request budget is armed.
func TestAnswerPresentation_GateFailureSkipsGeneration(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-gatefail-session"
	suggestTestSession(mgr, id, "proj-1")
	mgr.SetServiceLLMGate(func(context.Context, string) error { return errLLMAnswerTest })

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 after a failed gate", got)
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0 after a failed gate", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 after a failed gate", len(got))
	}
}

// TestAnswerPresentation_NoGeneratorIsInert pins the nil-generator posture:
// enabled but unwired (early startup) costs nothing.
func TestAnswerPresentation_NoGeneratorIsInert(t *testing.T) {
	store := newAnswerTestStore()
	rec := &eventRecorder{}
	mgr := NewManager(nil, rec.record, runtimeTempDir(t))
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetAnswerPresentationEnabled(true)
	const id = "ans-nogen-session"
	suggestTestSession(mgr, id, "proj-1")

	mgr.emitTaskComplete(id, answerTestResult(answerWorthyOutput(), "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0 without a generator", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 without a generator", len(got))
	}
	if _, err := mgr.GenerateAnswerPresentationForTask(context.Background(), id, "task-1"); err == nil {
		t.Error("manual trigger without a generator = nil error, want the inert-generator error")
	}
}

// TestAnswerPresentation_ManualTriggerNotPreGated pins the "Оформить"
// contract: the manual path regenerates for a SHORT answer the heuristic
// auto-skipped, reads the task's persisted final output, atomically replaces
// the row, announces the event, and returns the row to the caller.
func TestAnswerPresentation_ManualTriggerNotPreGated(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-manual-session"
	suggestTestSession(mgr, id, "proj-1")
	mgr.SetTaskStore(&mockTaskStoreForResumable{loadTaskResult: &TaskRecord{
		ID: "task-short", SessionID: id, FinalOutput: "short answer", Status: "completed",
	}})

	// The automatic pass skips this answer (below the floor).
	mgr.emitTaskComplete(id, answerTestResult("short answer", "task-short", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()
	if got := caller.callCount(); got != 0 {
		t.Fatalf("automatic calls = %d, want 0 (the pre-gate skips the short answer)", got)
	}

	// The manual trigger is NOT gated by the heuristic.
	rec2, err := mgr.GenerateAnswerPresentationForTask(context.Background(), id, "task-short")
	if err != nil {
		t.Fatalf("GenerateAnswerPresentationForTask: %v", err)
	}
	if got := caller.callCount(); got != 1 {
		t.Fatalf("manual calls = %d, want 1 (the button path is not pre-gated)", got)
	}
	if in := caller.input(0); in.TaskID != "task-short" || in.AnswerText != "short answer" {
		t.Errorf("manual input = {%q %q}, want the task's persisted final output", in.TaskID, in.AnswerText)
	}
	if rec2 == nil || rec2.HTML != "<p>rich</p>" || rec2.TaskID != "task-short" || rec2.SessionID != id {
		t.Errorf("returned row = %+v, want the freshly generated row for (ans-manual-session, task-short)", rec2)
	}
	if rec2 != nil && !answerSecondariesEqual(rec2.SecondaryCategories, answerCallerSecondaries) {
		t.Errorf("returned row SecondaryCategories = %+v, want the generated set verbatim", rec2.SecondaryCategories)
	}
	if row := store.row(id, "task-short"); row == nil || row.HTML != "<p>rich</p>" || !answerSecondariesEqual(row.SecondaryCategories, answerCallerSecondaries) {
		t.Errorf("store row after the manual pass = %+v, want the generated row with its secondary set", row)
	}
	if events := rec.ofType("answer_presentation"); len(events) != 1 {
		t.Errorf("answer_presentation events = %d, want 1 (the manual pass announces too)", len(events))
	}
}

// TestAnswerPresentation_ManualTriggerRejectsBadRequests pins the manual
// path's fail-closed argument checks: empty ids, a disabled feature, an
// unknown task, a task from a different session, and a task with no output
// are all errors before any LLM call.
func TestAnswerPresentation_ManualTriggerRejectsBadRequests(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)
	const id = "ans-manualbad-session"
	suggestTestSession(mgr, id, "proj-1")

	task := func(rec *TaskRecord) *mockTaskStoreForResumable {
		return &mockTaskStoreForResumable{loadTaskResult: rec}
	}

	cases := []struct {
		name      string
		store     *mockTaskStoreForResumable
		sessionID string
		taskID    string
	}{
		{"empty session id", task(&TaskRecord{ID: "task-1", SessionID: id, FinalOutput: answerWorthyOutput()}), "", "task-1"},
		{"empty task id", task(&TaskRecord{ID: "task-1", SessionID: id, FinalOutput: answerWorthyOutput()}), id, " "},
		{"unknown task", task(nil), id, "task-404"},
		{"task of a different session", task(&TaskRecord{ID: "task-2", SessionID: "sess-other", FinalOutput: answerWorthyOutput()}), id, "task-2"},
		{"task without final output", task(&TaskRecord{ID: "task-3", SessionID: id, FinalOutput: ""}), id, "task-3"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mgr.SetTaskStore(tc.store)
			if _, err := mgr.GenerateAnswerPresentationForTask(context.Background(), tc.sessionID, tc.taskID); err == nil {
				t.Errorf("manual trigger (%s) = nil error, want a rejection", tc.name)
			}
		})
	}

	// The disabled feature refuses before the task lookup.
	mgr.SetTaskStore(task(&TaskRecord{ID: "task-1", SessionID: id, FinalOutput: answerWorthyOutput()}))
	mgr.SetAnswerPresentationEnabled(false)
	if _, err := mgr.GenerateAnswerPresentationForTask(context.Background(), id, "task-1"); err == nil {
		t.Error("manual trigger while disabled = nil error, want the disabled error")
	}
	if got := caller.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 across all rejections", got)
	}
}

// TestAnswerPresentation_ManualTriggerFailOpenOnLLMError pins the manual
// path's error surface: a generation failure returns the error, persists
// nothing, and announces nothing.
func TestAnswerPresentation_ManualTriggerFailOpenOnLLMError(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	caller.mu.Lock()
	caller.err = errLLMAnswerTest
	caller.mu.Unlock()
	mgr, rec := newAnswerPresentManager(t, store, caller)
	const id = "ans-manualerr-session"
	suggestTestSession(mgr, id, "proj-1")
	mgr.SetTaskStore(&mockTaskStoreForResumable{loadTaskResult: &TaskRecord{
		ID: "task-1", SessionID: id, FinalOutput: answerWorthyOutput(), Status: "completed",
	}})

	if _, err := mgr.GenerateAnswerPresentationForTask(context.Background(), id, "task-1"); err == nil {
		t.Fatal("manual trigger with a failing caller = nil error, want the surfaced failure")
	}
	if got := store.saveCount(); got != 0 {
		t.Errorf("store saves = %d, want 0 after a failed manual pass", got)
	}
	if got := rec.ofType("answer_presentation"); len(got) != 0 {
		t.Errorf("answer_presentation events = %d, want 0 after a failed manual pass", len(got))
	}
}

// TestAnswerPresentation_MinCharsConfigured pins the floor's configurability:
// a lowered floor lets the same short answer through the automatic path.
func TestAnswerPresentation_MinCharsConfigured(t *testing.T) {
	store := newAnswerTestStore()
	caller := newRecordingAnswerCaller()
	mgr, _ := newAnswerPresentManager(t, store, caller)
	const id = "ans-minchars-session"
	suggestTestSession(mgr, id, "proj-1")
	mgr.SetAnswerPresentationMinChars(10)

	mgr.emitTaskComplete(id, answerTestResult("short answer\n- item", "task-1", conductor.ExecutionStatusSuccess), nil)
	mgr.Shutdown()

	if got := caller.callCount(); got != 1 {
		t.Errorf("generation calls = %d, want 1 with the lowered floor", got)
	}
}

// logCapture records every manager log record; warnings and errors still
// pass through to the fallback so unexpected diagnostics surface in the
// test output. The state lives behind a pointer so WithAttrs/WithGroup
// copies share it (the slog.Handler contract).
type logCapture struct {
	state    *logCaptureState
	fallback slog.Handler
}

type logCaptureState struct {
	mu      sync.Mutex
	records []slog.Record
	attrs   []map[string]string
}

func captureManagerLogs(t *testing.T, m *Manager) *logCapture {
	t.Helper()
	old := m.log()
	c := &logCapture{state: &logCaptureState{}, fallback: old.Handler()}
	m.SetLogger(slog.New(c))
	t.Cleanup(func() { m.SetLogger(old) })
	return c
}

func (c *logCapture) Handle(_ context.Context, r slog.Record) error {
	attrs := map[string]string{}
	r.Attrs(func(a slog.Attr) bool {
		attrs[a.Key] = a.Value.String()
		return true
	})
	c.state.mu.Lock()
	c.state.records = append(c.state.records, r)
	c.state.attrs = append(c.state.attrs, attrs)
	c.state.mu.Unlock()
	if r.Level >= slog.LevelWarn {
		// Warnings and errors keep flowing to the real handler so unexpected
		// diagnostics surface in the test output (the clean-output policy).
		return c.fallback.Handle(context.Background(), r)
	}
	return nil
}

func (c *logCapture) Enabled(_ context.Context, _ slog.Level) bool { return true }

func (c *logCapture) WithAttrs(attrs []slog.Attr) slog.Handler {
	cp := *c
	cp.fallback = c.fallback.WithAttrs(attrs)
	return &cp
}

func (c *logCapture) WithGroup(name string) slog.Handler {
	cp := *c
	cp.fallback = c.fallback.WithGroup(name)
	return &cp
}

// hasDebug reports whether a Debug record with the exact message was
// emitted.
func (c *logCapture) hasDebug(msg string) bool {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	for _, r := range c.state.records {
		if r.Level == slog.LevelDebug && r.Message == msg {
			return true
		}
	}
	return false
}

func (c *logCapture) hasAttr(key, value string) bool {
	c.state.mu.Lock()
	defer c.state.mu.Unlock()
	for _, attrs := range c.state.attrs {
		if attrs[key] == value {
			return true
		}
	}
	return false
}
