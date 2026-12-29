package session

import (
	"context"
	"database/sql"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/v0lka/c0wrk/backend/sessionexport"
)

// warnCaptureHandler records every Warn+ record a logger emits — the
// "no unknown-role warnings" half of the goal_phase contract: a role the
// persister does not map falls through to the generic event_unknown branch
// and logs exactly such a warning.
type warnCaptureHandler struct {
	mu    sync.Mutex
	warns []string
}

func (h *warnCaptureHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *warnCaptureHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Level >= slog.LevelWarn {
		h.mu.Lock()
		h.warns = append(h.warns, r.Message)
		h.mu.Unlock()
	}
	return nil
}

func (h *warnCaptureHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *warnCaptureHandler) WithGroup(string) slog.Handler      { return h }

func (h *warnCaptureHandler) warned() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]string(nil), h.warns...)
}

// TestEventEmitter_GoalPhase verifies the dedicated goal_phase event: its own
// type (never the service channel), the payload passed through verbatim, and
// — on a plan-step-scoped copy — the scope injected into the payload like
// every other map-shaped event, so a marker emitted from a scoped context
// still nests correctly.
func TestEventEmitter_GoalPhase(t *testing.T) {
	var events []Event
	var mu sync.Mutex
	emitter := NewEventEmitter("s-phase", func(e Event) {
		mu.Lock()
		defer mu.Unlock()
		events = append(events, e)
	})

	payload := map[string]any{
		"kind":       "goal_phase",
		"phase":      "verification_started",
		"turn":       2,
		"attempt":    1,
		"created_at": int64(1700000000000),
		"condition":  "ship it",
		"resumed":    false,
	}
	emitter.GoalPhase(payload)
	scoped, ok := emitter.WithPlanStepID("goal_verification").(*EventEmitter)
	if !ok {
		t.Fatalf("WithPlanStepID returned %T, want *EventEmitter", emitter.WithPlanStepID("goal_verification"))
	}
	scoped.GoalPhase(map[string]any{"kind": "goal_phase", "phase": "turn_started", "turn": 1})

	mu.Lock()
	defer mu.Unlock()
	if len(events) != 2 {
		t.Fatalf("events = %d, want 2", len(events))
	}
	if events[0].Type != "goal_phase" || events[0].SessionID != "s-phase" {
		t.Errorf("root event = %s/%s, want goal_phase/s-phase", events[0].Type, events[0].SessionID)
	}
	rootData, ok := events[0].Data.(map[string]any)
	if !ok {
		t.Fatalf("root payload type = %T, want map[string]any", events[0].Data)
	}
	if got := rootData["phase"]; got != "verification_started" {
		t.Errorf("root payload phase = %v, want verification_started", got)
	}
	if _, injected := rootData["plan_step_id"]; injected {
		t.Error("the root emitter must not carry a plan_step_id")
	}
	scopedData, ok := events[1].Data.(map[string]any)
	if !ok {
		t.Fatalf("scoped payload type = %T, want map[string]any", events[1].Data)
	}
	if got := scopedData["plan_step_id"]; got != "goal_verification" {
		t.Errorf("scoped copy plan_step_id = %v, want goal_verification", got)
	}
	if got := scopedData["phase"]; got != "turn_started" {
		t.Errorf("scoped payload phase = %v, want turn_started", got)
	}
}

// TestEventPersister_GoalPhasePersisted_SurvivesReload_NoUnknownRoleWarning
// pins the persistence half of the goal_phase contract (ADR-161 D6): the
// marker lands as a content row with role goal_phase and its structured
// payload in the metadata, the `met` goal_verdict lands with the confirmation
// text as its content, both come back from the store after a "reload" (a
// fresh persister over the same store reading LoadSessionHistory), and the
// persister logs NO unknown-role warning for either — they are mapped roles,
// not generic event_unknown fallthroughs.
func TestEventPersister_GoalPhasePersisted_SurvivesReload_NoUnknownRoleWarning(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	const sid = "goal-phase-persist"
	seedPagedSession(t, store, sid)

	handler := &warnCaptureHandler{}
	p := NewEventPersister(store)
	p.SetLogger(slog.New(handler))

	p.Persist(Event{
		SessionID: sid,
		Type:      "goal_phase",
		Data: map[string]any{
			"kind":       "goal_phase",
			"phase":      "verification_started",
			"turn":       2,
			"attempt":    1,
			"created_at": int64(1700000000000),
			"condition":  "ship it",
			"mode":       "executable",
			"pass_mode":  "full",
			"resumed":    false,
		},
	})
	p.Persist(Event{
		SessionID: sid,
		Type:      "goal_verdict",
		Data: map[string]any{
			"kind":       "goal_verdict",
			"verdict":    "met",
			"attempt":    2,
			"turn":       2,
			"created_at": int64(1700000000000),
			"condition":  "ship it",
			"reason":     "the suite is green",
			"evidence":   []any{},
			"text":       "The independent verifier confirmed attempt 2: the goal's success condition is met. the suite is green",
		},
	})
	p.Flush()

	// Reload: a fresh persister (the long-lived singleton's state is gone)
	// and the history read the frontend performs on session load.
	_ = NewEventPersister(store)
	rows, err := store.LoadSessionHistory(context.Background(), sid)
	if err != nil {
		t.Fatalf("LoadSessionHistory: %v", err)
	}
	var phase, verdict *ChatMessage
	for i := range rows {
		switch rows[i].Role {
		case "goal_phase":
			phase = &rows[i]
		case "goal_verdict":
			verdict = &rows[i]
		}
	}
	if phase == nil {
		t.Fatalf("no goal_phase row survived the reload; roles: %v", roleList(rows))
	}
	if !strings.Contains(string(phase.Metadata), `"kind":"goal_phase"`) ||
		!strings.Contains(string(phase.Metadata), `"phase":"verification_started"`) ||
		!strings.Contains(string(phase.Metadata), `"created_at":1700000000000`) {
		t.Errorf("goal_phase metadata = %s, want the structured marker payload (kind/phase/created_at)", phase.Metadata)
	}
	if phase.Content == "" {
		t.Error("goal_phase content is empty — the row must carry the metadata JSON like goal_status")
	}
	if verdict == nil {
		t.Fatalf("no goal_verdict row survived the reload; roles: %v", roleList(rows))
	}
	if !strings.Contains(verdict.Content, "confirmed attempt 2") {
		t.Errorf("met goal_verdict content = %q, want the confirmation message text", verdict.Content)
	}

	for _, w := range handler.warned() {
		if strings.Contains(w, "unknown event type") {
			t.Errorf("persister logged an unknown-role warning for a mapped goal role: %q", w)
		}
	}
}

// TestImport_GoalPhaseAndMetVerdictRolesAreKnown pins the import whitelist:
// an archive carrying goal_phase and goal_verdict rows imports them verbatim
// WITHOUT an "unknown message role" warning — the vocabulary in
// import_dest.go names every role this build's writers persist.
func TestImport_GoalPhaseAndMetVerdictRolesAreKnown(t *testing.T) {
	store, reviewStore, _, cleanup := setupTransferStore(t)
	defer cleanup()
	ctx := context.Background()

	snap := &sessionexport.Snapshot{
		Session: sessionexport.SessionRow{Name: "Goal phases", CreatedAt: ts20260102, LastActiveAt: ts20260102},
		Messages: []sessionexport.MessageRow{
			{Role: "goal_phase", Content: `{"kind":"goal_phase","phase":"turn_started","turn":1}`, Metadata: []byte(`{"kind":"goal_phase","phase":"turn_started","turn":1}`), CreatedAt: ts20260102},
			{Role: "goal_verdict", Content: "The independent verifier confirmed attempt 1: the goal's success condition is met.", Metadata: []byte(`{"kind":"goal_verdict","verdict":"met","attempt":1}`), CreatedAt: ts20260102},
			{Role: "zzz_unknown", Content: "m", CreatedAt: ts20260102},
		},
	}
	result, err := store.ImportSnapshot(ctx, snap, testProjectID, ws2(t, store), func(ctx context.Context, tx *sql.Tx, dst string) error {
		return reviewStore.ImportReviewTx(ctx, tx, dst, nil)
	})
	if err != nil {
		t.Fatalf("ImportSnapshot: %v", err)
	}
	var roleWarnings []string
	for _, w := range result.Warnings {
		if strings.Contains(w, "is not one of the roles this build persists") {
			roleWarnings = append(roleWarnings, w)
		}
	}
	// Exactly the deliberately unknown control role warns — neither goal
	// role does.
	if len(roleWarnings) != 1 || !strings.Contains(roleWarnings[0], "zzz_unknown") {
		t.Errorf("unknown-role warnings = %v, want exactly one, naming the control role zzz_unknown", roleWarnings)
	}
	for _, w := range roleWarnings {
		if strings.Contains(w, "goal_phase") || strings.Contains(w, "goal_verdict") {
			t.Errorf("a goal role tripped the unknown-role warning: %q", w)
		}
	}

	rows, err := store.LoadSessionHistory(ctx, result.SessionID)
	if err != nil {
		t.Fatalf("LoadSessionHistory: %v", err)
	}
	got := make(map[string]int)
	for _, m := range rows {
		got[m.Role]++
	}
	for _, role := range []string{"goal_phase", "goal_verdict"} {
		if got[role] != 1 {
			t.Errorf("imported %s rows = %d, want 1 (verbatim); roles: %v", role, got[role], got)
		}
	}
}

// roleList renders the roles of a history slice for a failure message.
func roleList(rows []ChatMessage) []string {
	out := make([]string, 0, len(rows))
	for _, m := range rows {
		out = append(out, m.Role)
	}
	return out
}
