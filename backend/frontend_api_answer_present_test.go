package backend

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/backend/session"
	"github.com/v0lka/c0wrk/core"
)

// This file pins the RPC surface of the answer-presentation bridge
// (ADR-154, amended by ADR-156): the fail-open restore read
// (GetAnswerPresentations), the manual trigger routed through the session
// manager (GenerateAnswerPresentation),
// and the persist+apply toggle (SetAnswerPresentationEnabled) with its
// no-op-on-unchanged, rollback-on-failure, and compound-experimental-gate
// contracts.

// apiAnswerCaller is a session.LLMAnswerPresentCaller double for the RPC
// harness: it records inputs, can fail, and stamps the input's answer id
// host-side like the real builder.
type apiAnswerCaller struct {
	mu     sync.Mutex
	calls  int
	inputs []core.AnswerPresentInput
	err    error
}

// apiAnswerSecondaries is the RPC harness caller's secondary set: one
// assignment with its section heading, one without — the full wire shape
// (nil sections marshal as the JSON null).
var apiAnswerSecondaries = []core.AnswerCategoryAssignment{
	{Category: core.AnswerCategoryDiagram, Sections: []string{"Flow diagram"}},
	{Category: core.AnswerCategoryExplainer, Sections: nil},
}

func (c *apiAnswerCaller) GenerateAnswerPresentation(_ context.Context, in core.AnswerPresentInput) (core.AnswerPresentation, error) {
	c.mu.Lock()
	c.calls++
	c.inputs = append(c.inputs, in)
	err := c.err
	c.mu.Unlock()
	if err != nil {
		return core.AnswerPresentation{}, err
	}
	return core.AnswerPresentation{
		AnswerID:            in.AnswerID,
		Category:            core.AnswerCategoryStatusReport,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>report</p>",
		Language:            "ru",
		InputTokens:         71,
		OutputTokens:        19,
		SecondaryCategories: apiAnswerSecondaries,
	}, nil
}

func (c *apiAnswerCaller) callCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func (c *apiAnswerCaller) input(i int) core.AnswerPresentInput {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.inputs[i]
}

// answerPresentAPIHarness wires a FrontendAPI (config part from newTestAPI)
// to a real SQLite project/session store pair plus a session manager with
// the presentation generator installed (feature gate ON) and an event
// recorder.
type answerPresentAPIHarness struct {
	f     *FrontendAPI
	store *session.SQLiteSessionStore
	mgr   *session.Manager
	calls *apiAnswerCaller

	eventsMu sync.Mutex
	events   []session.Event
}

// answerEvents returns the captured answer_presentation events.
func (h *answerPresentAPIHarness) answerEvents() []session.Event {
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	var out []session.Event
	for _, e := range h.events {
		if e.Type == "answer_presentation" {
			out = append(out, e)
		}
	}
	return out
}

func newAnswerPresentAPIHarness(t *testing.T) *answerPresentAPIHarness {
	t.Helper()
	f, _, _ := newTestAPI(t)
	db := openProjectSwitchTestDB(t)
	t.Cleanup(func() { _ = db.Close() })
	projStore, err := project.NewSQLiteProjectStore(db)
	if err != nil {
		t.Fatalf("project store: %v", err)
	}
	store, err := session.NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("session store: %v", err)
	}
	f.store = store

	pm := project.NewManager(projStore, t.TempDir(), nil)
	proj, err := pm.CreateProject("Answer API", "")
	if err != nil {
		t.Fatalf("CreateProject: %v", err)
	}
	if err := store.SaveSession(context.Background(), session.SessionInfo{
		ID:        "ans-api-session",
		ProjectID: proj.ID,
		Name:      "Answer API session",
		CreatedAt: "2025-06-01T09:00:00Z",
	}); err != nil {
		t.Fatalf("SaveSession: %v", err)
	}

	h := &answerPresentAPIHarness{f: f, store: store, calls: &apiAnswerCaller{}}
	mgr := session.NewManager(nil, h.recordEvent, t.TempDir())
	t.Cleanup(mgr.Shutdown)
	mgr.SetSessionStore(store)
	mgr.SetTaskStore(store)
	mgr.SetAnswerPresentGenerator(session.NewAnswerPresentGenerator(h.calls))
	mgr.SetAnswerPresentationEnabled(true)
	// The RPC's fail-fast gate reads the config-side conjunction; keep it
	// consistent with the manager's gate (the production wiring does the
	// same from one config read).
	f.configMu.Lock()
	f.config.Experimental.Enabled = true
	f.config.AnswerPresentation.Enabled = true
	f.configMu.Unlock()

	app := &Application{}
	app.manager = mgr
	f.app = app
	h.mgr = mgr
	return h
}

// recordEvent captures the manager's session events for assertions.
func (h *answerPresentAPIHarness) recordEvent(e session.Event) {
	h.eventsMu.Lock()
	defer h.eventsMu.Unlock()
	h.events = append(h.events, e)
}

// mustAnswer persists one final assistant answer carrying answerID.
func (h *answerPresentAPIHarness) mustAnswer(t *testing.T, answerID, output string) {
	t.Helper()
	if err := h.store.SaveMessage(context.Background(), session.ChatMessage{
		SessionID: "ans-api-session",
		Role:      "assistant",
		Content:   output,
		AnswerID:  answerID,
		CreatedAt: time.Now().UTC().Format(time.RFC3339),
	}); err != nil {
		t.Fatalf("SaveMessage(%q): %v", answerID, err)
	}
}

// wirePresentationObj marshals a wire envelope (the AnswerPresentationResponse
// RPC payload and the answer_presentation event data both nest the row under
// "presentation") and returns the row's deserialized wire form — the
// JSON-level pin that the embedded core fields marshal FLAT at the row's top
// level, so secondary_categories rides both surfaces without any DTO-side
// re-declaration.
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

// wireFirstPresentation extracts the first row of a list response's wire
// payload (GetAnswerPresentations carries rows in `presentations`).
func wireFirstPresentation(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal the wire payload: %v", err)
	}
	var env struct {
		Presentations []map[string]any `json:"presentations"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		t.Fatalf("unmarshal the wire payload %s: %v", raw, err)
	}
	if len(env.Presentations) == 0 {
		t.Fatalf("the wire payload %s carries no presentation object", raw)
	}
	return env.Presentations[0]
}

// assertWireSecondaryCategories pins the flat wire key: present as an array
// carrying the assignment set verbatim — category tokens and sections,
// sections null when the assignment names none (nil and empty are distinct
// on the wire).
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

// assertWireSecondaryCategoriesNull pins the canonical none on the wire: the
// flat secondary_categories key is present with the JSON null — never an
// empty array, never dropped.
func assertWireSecondaryCategoriesNull(t *testing.T, obj map[string]any) {
	t.Helper()
	val, present := obj["secondary_categories"]
	if !present || val != nil {
		t.Fatalf("wire secondary_categories = %v (present=%v), want the JSON null (the canonical none)", val, present)
	}
}

// assertAPIRowSecondaries pins the typed half of the harness caller's
// secondary set: two assignments — diagram with its section heading,
// explainer with none (nil sections, distinct from empty).
func assertAPIRowSecondaries(t *testing.T, got []core.AnswerCategoryAssignment) {
	t.Helper()
	if len(got) != 2 ||
		got[0].Category != core.AnswerCategoryDiagram || len(got[0].Sections) != 1 || got[0].Sections[0] != "Flow diagram" ||
		got[1].Category != core.AnswerCategoryExplainer || got[1].Sections != nil {
		t.Errorf("row SecondaryCategories = %+v, want {diagram [Flow diagram]} + {explainer nil}", got)
	}
}

// TestGetAnswerPresentations_ReturnsAllRows pins the restore read: the
// session's rows come back newest-first, one per final answer, and the
// row's secondary category set rides the RPC response — nil (the canonical
// JSON null) for a pass without the SECONDARY marker, the full set verbatim
// (typed and on the flat wire) for one with it.
func TestGetAnswerPresentations_ReturnsAllRows(t *testing.T) {
	h := newAnswerPresentAPIHarness(t)

	if got := h.f.GetAnswerPresentations("ans-api-session"); len(got.Presentations) != 0 {
		t.Fatalf("Presentations before any save = %+v, want empty", got.Presentations)
	}

	older, err := h.store.SaveAnswerPresentation(context.Background(), "ans-api-session", core.AnswerPresentation{
		AnswerID: "answer-older", Category: core.AnswerCategoryPlan, Status: core.AnswerStatusGenerated, HTML: "<p>old</p>", Language: "ru",
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation: %v", err)
	}

	firstRead := h.f.GetAnswerPresentations("ans-api-session")
	if len(firstRead.Presentations) != 1 || firstRead.Presentations[0].AnswerID != "answer-older" {
		t.Fatalf("first read = %+v, want the older row", firstRead.Presentations)
	}
	if firstRead.Presentations[0].SecondaryCategories != nil {
		t.Errorf("older row SecondaryCategories = %+v, want nil", firstRead.Presentations[0].SecondaryCategories)
	}
	assertWireSecondaryCategoriesNull(t, wireFirstPresentation(t, firstRead))

	_, err = h.store.SaveAnswerPresentation(context.Background(), "ans-api-session", core.AnswerPresentation{
		AnswerID: "answer-newer", Category: core.AnswerCategoryComparison, Status: core.AnswerStatusGenerated, HTML: "<p>new</p>", Language: "en", InputTokens: 5, OutputTokens: 7,
		SecondaryCategories: apiAnswerSecondaries,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation: %v", err)
	}

	resp := h.f.GetAnswerPresentations("ans-api-session")
	if resp.SessionID != "ans-api-session" {
		t.Errorf("SessionID = %q, want ans-api-session", resp.SessionID)
	}
	if len(resp.Presentations) != 2 {
		t.Fatalf("Presentations = %d, want 2 (one per final answer)", len(resp.Presentations))
	}
	p := resp.Presentations[0]
	if p.AnswerID != "answer-newer" {
		t.Errorf("first row AnswerID = %q, want answer-newer (newest first)", p.AnswerID)
	}
	if p.Category != core.AnswerCategoryComparison || p.HTML != "<p>new</p>" || p.Language != "en" {
		t.Errorf("row = {%s %q %s}", p.Category, p.HTML, p.Language)
	}
	if p.InputTokens != 5 || p.OutputTokens != 7 {
		t.Errorf("tokens = %d/%d, want 5/7", p.InputTokens, p.OutputTokens)
	}
	assertAPIRowSecondaries(t, p.SecondaryCategories)
	assertWireSecondaryCategories(t, wireFirstPresentation(t, resp), apiAnswerSecondaries)
	if p.CreatedAt.Before(older.CreatedAt) {
		t.Errorf("CreatedAt = %s, want >= the older row's %s", p.CreatedAt, older.CreatedAt)
	}
}

// TestGetAnswerPresentations_FailOpenShape pins the read path's fail-open
// contract: an empty session id, an unknown session, and no store at all
// all yield an empty list — never an error.
func TestGetAnswerPresentations_FailOpenShape(t *testing.T) {
	f, _, _ := newTestAPI(t)

	for _, sessionID := range []string{"", "never-seen"} {
		resp := f.GetAnswerPresentations(sessionID)
		if len(resp.Presentations) != 0 {
			t.Errorf("GetAnswerPresentations(%q).Presentations = %+v, want empty", sessionID, resp.Presentations)
		}
		if resp.SessionID != sessionID {
			t.Errorf("SessionID = %q, want %q", resp.SessionID, sessionID)
		}
	}

	h := newAnswerPresentAPIHarness(t)
	if got := h.f.GetAnswerPresentations("ans-api-unknown"); len(got.Presentations) != 0 {
		t.Errorf("Presentations for an unknown session = %+v, want empty", got.Presentations)
	}
}

// TestGenerateAnswerPresentation_ManualTrigger pins the manual RPC end to
// end: the addressed answer's persisted text rides the input, the generated
// row is returned AND persisted (the restore read serves it), and the
// session-scoped event announces the pass.
func TestGenerateAnswerPresentation_ManualTrigger(t *testing.T) {
	h := newAnswerPresentAPIHarness(t)
	h.mustAnswer(t, "answer-manual", "# Findings\n- one\n- two\n"+string(bytes.Repeat([]byte("x"), 500)))

	resp, err := h.f.GenerateAnswerPresentation("ans-api-session", "answer-manual")
	if err != nil {
		t.Fatalf("GenerateAnswerPresentation: %v", err)
	}
	if got := h.calls.callCount(); got != 1 {
		t.Fatalf("generation calls = %d, want 1", got)
	}
	if in := h.calls.input(0); in.AnswerID != "answer-manual" {
		t.Errorf("input AnswerID = %q, want answer-manual", in.AnswerID)
	}
	if resp.Presentation == nil || resp.Presentation.AnswerID != "answer-manual" || resp.Presentation.HTML != "<p>report</p>" {
		t.Fatalf("response Presentation = %+v, want the generated answer-manual row", resp.Presentation)
	}
	if resp.Presentation != nil {
		assertAPIRowSecondaries(t, resp.Presentation.SecondaryCategories)
	}
	assertWireSecondaryCategories(t, wirePresentationObj(t, resp), apiAnswerSecondaries)

	got := h.f.GetAnswerPresentations("ans-api-session")
	if got.Presentations[0] == nil || got.Presentations[0].AnswerID != "answer-manual" {
		t.Fatalf("restore read = %+v, want the persisted answer-manual row", got.Presentations)
	}
	assertAPIRowSecondaries(t, got.Presentations[0].SecondaryCategories)

	events := h.answerEvents()
	if len(events) != 1 {
		t.Fatalf("answer_presentation events = %d, want 1", len(events))
	}
	e := events[0]
	if e.SessionID != "ans-api-session" {
		t.Errorf("event SessionID = %q, want ans-api-session", e.SessionID)
	}
	data, ok := e.Data.(session.AnswerPresentationData)
	if !ok {
		t.Fatalf("event Data = %T, want session.AnswerPresentationData", e.Data)
	}
	if data.Presentation == nil || data.Presentation.AnswerID != "answer-manual" ||
		data.Presentation.HTML != "<p>report</p>" || data.Presentation.SessionID != "ans-api-session" {
		t.Errorf("event row = %+v, want the full answer-manual row", data.Presentation)
	}
	if data.Presentation != nil {
		assertAPIRowSecondaries(t, data.Presentation.SecondaryCategories)
	}
	assertWireSecondaryCategories(t, wirePresentationObj(t, data), apiAnswerSecondaries)
}

// TestGenerateAnswerPresentation_DisabledRefuses pins the fail-fast gate:
// with the effective gate off (either switch), the RPC refuses BEFORE any
// embedded warm-up or answer lookup; with no manager wired the RPC reports
// the missing wiring.
func TestGenerateAnswerPresentation_DisabledRefuses(t *testing.T) {
	h := newAnswerPresentAPIHarness(t)
	h.mgr.SetAnswerPresentationEnabled(false)
	h.mustAnswer(t, "answer-off", "output")

	if _, err := h.f.GenerateAnswerPresentation("ans-api-session", "answer-off"); err == nil {
		t.Error("disabled GenerateAnswerPresentation = nil error, want a refusal")
	}
	if got := h.calls.callCount(); got != 0 {
		t.Errorf("generation calls = %d, want 0 while disabled", got)
	}

	f, _, _ := newTestAPI(t)
	f.configMu.Lock()
	f.config.Experimental.Enabled = true
	f.config.AnswerPresentation.Enabled = true
	f.configMu.Unlock()
	f.app = nil
	if _, err := f.GenerateAnswerPresentation("s", "a"); err == nil {
		t.Error("GenerateAnswerPresentation without a manager = nil error, want an initialization error")
	}
}

// TestSetAnswerPresentationEnabled_PersistsAndApplies verifies the toggle
// round-trip with the experimental master gate ON: the flip reaches
// config.yaml as an explicit value AND the manager's effective gate in the
// same call, in both directions.
func TestSetAnswerPresentationEnabled_PersistsAndApplies(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)
	f.configMu.Lock()
	f.config.Experimental.Enabled = true
	f.configMu.Unlock()
	app := &Application{}
	mgr := session.NewManager(nil, nil, t.TempDir())
	t.Cleanup(mgr.Shutdown)
	app.manager = mgr
	f.app = app

	if mgr.AnswerPresentationEnabled() {
		t.Fatal("manager must start with the feature off (the gate defaults off)")
	}

	if err := f.SetAnswerPresentationEnabled(true); err != nil {
		t.Fatalf("SetAnswerPresentationEnabled(true): %v", err)
	}
	if !f.config.AnswerPresentation.Enabled {
		t.Errorf("in-memory config still reports disabled after enabling")
	}
	if !mgr.AnswerPresentationEnabled() {
		t.Errorf("manager gate must flip without a restart")
	}
	loaded, err := config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if !loaded.AnswerPresentation.Enabled {
		t.Errorf("persisted answer_presentation.enabled = off, want explicit on")
	}
	if !loaded.Experimental.Enabled {
		t.Errorf("persisted experimental.enabled = off, want on (the toggle must not touch the master switch)")
	}

	if err := f.SetAnswerPresentationEnabled(false); err != nil {
		t.Fatalf("SetAnswerPresentationEnabled(false): %v", err)
	}
	if mgr.AnswerPresentationEnabled() {
		t.Errorf("manager gate must flip back off")
	}
	loaded, err = config.Load(cfgPath)
	if err != nil {
		t.Fatalf("reload persisted config: %v", err)
	}
	if loaded.AnswerPresentation.Enabled {
		t.Errorf("persisted answer_presentation.enabled = on after disabling, want off")
	}
}

// TestSetAnswerPresentationEnabled_NoopWhenUnchanged verifies the
// idempotency: a request matching the stored value writes nothing — enabling
// an already-on config and disabling an already-off one both leave the file
// untouched.
func TestSetAnswerPresentationEnabled_NoopWhenUnchanged(t *testing.T) {
	f, _, cfgPath := newTestAPI(t)

	// The plain-bool default is off: disabling must not create the file.
	if err := f.SetAnswerPresentationEnabled(false); err != nil {
		t.Fatalf("SetAnswerPresentationEnabled(false) on the off default: %v", err)
	}
	if _, err := os.Stat(cfgPath); !os.IsNotExist(err) {
		t.Errorf("no-op disable must not write the config file (stat err = %v)", err)
	}

	if err := f.SetAnswerPresentationEnabled(true); err != nil {
		t.Fatalf("SetAnswerPresentationEnabled(true): %v", err)
	}
	before, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config after enable: %v", err)
	}
	if err := f.SetAnswerPresentationEnabled(true); err != nil {
		t.Fatalf("second SetAnswerPresentationEnabled(true): %v", err)
	}
	after, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("read config after no-op: %v", err)
	}
	if !bytes.Equal(before, after) {
		t.Errorf("no-op enable rewrote the config file")
	}
}

// TestSetAnswerPresentationEnabled_PersistFailureRollsBack verifies a failed
// config.yaml write rolls the in-memory value back and never reaches the
// manager, so the rejected toggle is indistinguishable from a rejected
// request.
func TestSetAnswerPresentationEnabled_PersistFailureRollsBack(t *testing.T) {
	f, _, _ := newTestAPI(t)
	app := &Application{}
	mgr := session.NewManager(nil, nil, t.TempDir())
	t.Cleanup(mgr.Shutdown)
	app.manager = mgr
	f.app = app
	f.configPath = filepath.Join(t.TempDir(), "missing", "config.yaml")

	if err := f.SetAnswerPresentationEnabled(true); err == nil {
		t.Fatal("SetAnswerPresentationEnabled with an unwritable path = nil error, want a persist failure")
	}
	if f.config.AnswerPresentation.Enabled {
		t.Errorf("in-memory value not rolled back after a failed persist")
	}
	if mgr.AnswerPresentationEnabled() {
		t.Errorf("manager gate flipped despite the failed persist")
	}
}

// TestSetAnswerPresentationEnabled_CompoundGateWithExperimental pins the
// compound semantics: while experimental.enabled is OFF, flipping the own
// flag persists it but the manager's EFFECTIVE gate stays off; turning the
// master switch on re-resolves the conjunction onto the manager live (no
// restart) — and turning it off again does the same in reverse.
func TestSetAnswerPresentationEnabled_CompoundGateWithExperimental(t *testing.T) {
	f, _, _ := newTestAPI(t)
	app := &Application{}
	mgr := session.NewManager(nil, nil, t.TempDir())
	t.Cleanup(mgr.Shutdown)
	app.manager = mgr
	f.app = app

	if err := f.SetAnswerPresentationEnabled(true); err != nil {
		t.Fatalf("SetAnswerPresentationEnabled(true): %v", err)
	}
	if !f.config.AnswerPresentation.Enabled {
		t.Fatal("the own flag must persist as on")
	}
	if mgr.AnswerPresentationEnabled() {
		t.Fatal("the manager gate must stay OFF while the experimental master gate is off (the conjunction)")
	}

	// The master switch flip re-resolves the effective gate live.
	if err := f.UpdateExperimentalFeatures(true); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(true): %v", err)
	}
	if !mgr.AnswerPresentationEnabled() {
		t.Fatal("the manager gate must flip ON with the master switch (both switches on)")
	}
	if err := f.UpdateExperimentalFeatures(false); err != nil {
		t.Fatalf("UpdateExperimentalFeatures(false): %v", err)
	}
	if mgr.AnswerPresentationEnabled() {
		t.Fatal("the manager gate must flip OFF again with the master switch")
	}
	// The own flag survived the master flips untouched.
	if !f.config.AnswerPresentation.Enabled {
		t.Fatal("the own flag must survive master-switch flips")
	}
}
