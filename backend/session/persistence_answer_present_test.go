package session

import (
	"context"
	"database/sql"
	"encoding/json"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core"
)

// This file pins the persistence half of the answer-presentation trigger
// (ADR-154): the TEXT↔typed boundary of the answer_presentations table, the
// atomic replace per (session, task) (a re-finish replaces, never
// duplicates), the latest-row read the chat's presentation slot serves, the
// fork/delete cascades (the prompt_suggestions contract), and the additive
// migration over pre-existing databases.

// createAnswerSession saves a minimal session row the presentation FKs and
// the fork test can hang off.
func createAnswerSession(t *testing.T, store *SQLiteSessionStore, id string) {
	t.Helper()
	err := store.SaveSession(context.Background(), SessionInfo{
		ID:        id,
		ProjectID: testProjectID,
		Name:      "Answer " + id,
		CreatedAt: "2025-06-01T09:00:00Z",
	})
	if err != nil {
		t.Fatalf("failed to save session %q: %v", id, err)
	}
}

// saveAnswerPass persists one generation pass for (sessionID, taskID) and
// returns the row as persisted.
func saveAnswerPass(t *testing.T, store *SQLiteSessionStore, sessionID, taskID, category, status, html string) *AnswerPresentationRecord {
	t.Helper()
	saved, err := store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		TaskID:       taskID,
		Category:     core.AnswerCategory(category),
		Status:       status,
		HTML:         html,
		Language:     "ru",
		InputTokens:  111,
		OutputTokens: 222,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation(%s, %s): %v", sessionID, taskID, err)
	}
	return saved
}

// saveAnswerPassSecondaries persists one GENERATED pass carrying secondary
// category assignments — the extended-field shape of saveAnswerPass.
func saveAnswerPassSecondaries(t *testing.T, store *SQLiteSessionStore, sessionID, taskID, category, html string, secondary []core.AnswerCategoryAssignment) *AnswerPresentationRecord {
	t.Helper()
	saved, err := store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		TaskID:              taskID,
		Category:            core.AnswerCategory(category),
		Status:              core.AnswerStatusGenerated,
		HTML:                html,
		Language:            "ru",
		InputTokens:         111,
		OutputTokens:        222,
		SecondaryCategories: secondary,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation(%s, %s): %v", sessionID, taskID, err)
	}
	return saved
}

func countAnswerPresentations(t *testing.T, store *SQLiteSessionStore, where string, args ...any) int {
	t.Helper()
	var n int
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM answer_presentations WHERE `+where, args...).Scan(&n); err != nil {
		t.Fatalf("failed to count answer presentations (%s): %v", where, err)
	}
	return n
}

func latestAnswer(t *testing.T, store *SQLiteSessionStore, sessionID string) *AnswerPresentationRecord {
	t.Helper()
	rec, err := store.LoadLatestAnswerPresentation(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("LoadLatestAnswerPresentation(%q): %v", sessionID, err)
	}
	return rec
}

// answerSecondariesEqual compares two secondary-category sets for round-trip
// identity: same length, same order, same category tokens, same sections —
// including the nil-ness of the sections slice (JSON null round-trips as
// nil; slices.Equal alone would treat nil and empty as equal).
func answerSecondariesEqual(got, want []core.AnswerCategoryAssignment) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i].Category != want[i].Category {
			return false
		}
		if (got[i].Sections == nil) != (want[i].Sections == nil) {
			return false
		}
		if !slices.Equal(got[i].Sections, want[i].Sections) {
			return false
		}
	}
	return true
}

// assertAnswerSchema pins the table shape via pragma_table_info so a future
// accidental column drift fails loudly.
func assertAnswerSchema(t *testing.T, db *sql.DB) {
	t.Helper()
	rows, err := db.QueryContext(context.Background(),
		`SELECT name FROM pragma_table_info('answer_presentations') ORDER BY cid`)
	if err != nil {
		t.Fatalf("failed to query answer_presentations columns: %v", err)
	}
	defer func() { _ = rows.Close() }()
	var cols []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatalf("failed to scan column name: %v", err)
		}
		cols = append(cols, name)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("error iterating answer_presentations columns: %v", err)
	}
	// session_id, task_id come first: the composite PK columns. The
	// secondary_categories column sits last: the additive migration appends
	// there too, so fresh and migrated databases share one column order.
	want := []string{"session_id", "task_id", "category", "status", "html", "language", "input_tokens", "output_tokens", "created_at", "secondary_categories"}
	if !slices.Equal(cols, want) {
		t.Fatalf("answer_presentations columns = %v, want %v", cols, want)
	}
}

// TestAnswerPresentations_SaveAndLoadRoundTrip pins the TEXT↔typed boundary:
// the core row (category, status, html, language, token counts, task id)
// survives the store round-trip verbatim, the store stamps the session
// identity and a parseable created_at, a pass without secondaries reads
// back as none (nil — the canonical empty), and an unknown session reads
// as no presentation (nil, not an error).
func TestAnswerPresentations_SaveAndLoadRoundTrip(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-rt")

	if got := latestAnswer(t, store, "ans-rt"); got != nil {
		t.Fatalf("latest row before any save = %+v, want nil", got)
	}
	if got := latestAnswer(t, store, "ans-ghost"); got != nil {
		t.Fatalf("latest row for unknown session = %+v, want nil", got)
	}

	saved := saveAnswerPass(t, store, "ans-rt", "task-1", "comparison", core.AnswerStatusGenerated, "<p>cmp</p>")

	got := latestAnswer(t, store, "ans-rt")
	if got == nil {
		t.Fatal("latest row after save = nil, want the saved row")
	}
	switch {
	case got.SessionID != "ans-rt":
		t.Errorf("SessionID = %q, want %q", got.SessionID, "ans-rt")
	case got.TaskID != "task-1":
		t.Errorf("TaskID = %q, want %q", got.TaskID, "task-1")
	case got.Category != core.AnswerCategoryComparison:
		t.Errorf("Category = %q, want %q", got.Category, core.AnswerCategoryComparison)
	case got.Status != core.AnswerStatusGenerated:
		t.Errorf("Status = %q, want %q", got.Status, core.AnswerStatusGenerated)
	case got.HTML != "<p>cmp</p>":
		t.Errorf("HTML = %q, want the persisted fragment", got.HTML)
	case got.Language != "ru":
		t.Errorf("Language = %q, want %q", got.Language, "ru")
	case got.InputTokens != 111 || got.OutputTokens != 222:
		t.Errorf("tokens = %d/%d, want 111/222", got.InputTokens, got.OutputTokens)
	case got.CreatedAt.IsZero():
		t.Error("CreatedAt = zero, want the store-stamped timestamp")
	case !got.CreatedAt.Equal(saved.CreatedAt):
		t.Errorf("CreatedAt = %s, want the saved %s", got.CreatedAt.Format(time.RFC3339), saved.CreatedAt.Format(time.RFC3339))
	}
	if got.SecondaryCategories != nil {
		t.Errorf("SecondaryCategories = %+v, want nil (a pass without secondaries reads as none)", got.SecondaryCategories)
	}
}

// TestAnswerPresentations_SecondaryRoundTrip pins the SECONDARY half of the
// TEXT↔typed boundary: two assignments with their sections survive the
// store round-trip verbatim on BOTH read paths (same records, same order,
// same sections), the stored column carries the strict JSON array, a
// record with nil sections round-trips as nil (JSON null, never an empty
// slice), the canonical empty '[]' reads back as none, the wire record
// marshals the assignments flat (the embedded core struct), and an
// unparseable stored value fails the read outright — the created_at
// discipline, a half-decoded row is never served.
func TestAnswerPresentations_SecondaryRoundTrip(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-sec")

	want := []core.AnswerCategoryAssignment{
		{Category: core.AnswerCategoryDataTable, Sections: []string{"Files", "Coverage"}},
		{Category: core.AnswerCategoryExplainer, Sections: []string{"How it works"}},
	}
	saved, err := store.SaveAnswerPresentation(context.Background(), "ans-sec", core.AnswerPresentation{
		TaskID:              "task-sec",
		Category:            core.AnswerCategoryComparison,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>cmp</p>",
		Language:            "en",
		InputTokens:         111,
		OutputTokens:        222,
		SecondaryCategories: want,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation: %v", err)
	}
	if !answerSecondariesEqual(saved.SecondaryCategories, want) {
		t.Fatalf("saved record secondaries = %+v, want the pass's set verbatim", saved.SecondaryCategories)
	}

	// The column carries the strict JSON array of assignment records.
	var raw string
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT secondary_categories FROM answer_presentations WHERE session_id = ? AND task_id = ?`,
		"ans-sec", "task-sec").Scan(&raw); err != nil {
		t.Fatalf("failed to read the stored secondary_categories: %v", err)
	}
	const wantJSON = `[{"category":"data_table","sections":["Files","Coverage"]},{"category":"explainer","sections":["How it works"]}]`
	if raw != wantJSON {
		t.Errorf("stored secondary_categories = %s, want %s", raw, wantJSON)
	}

	got := latestAnswer(t, store, "ans-sec")
	if got == nil || got.TaskID != "task-sec" {
		t.Fatalf("latest row = %+v, want the saved task-sec row", got)
	}
	if !answerSecondariesEqual(got.SecondaryCategories, want) {
		t.Errorf("latest row secondaries = %+v, want the identical set %+v", got.SecondaryCategories, want)
	}
	byTask, err := store.LoadAnswerPresentationByTask(context.Background(), "task-sec")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask: %v", err)
	}
	if byTask == nil || !answerSecondariesEqual(byTask.SecondaryCategories, want) {
		t.Errorf("by-task row secondaries = %+v, want the identical set %+v", byTask.SecondaryCategories, want)
	}

	// The wire record marshals the assignments flat (the embedded core
	// struct): the JSON round-trip carries them through.
	wire, err := json.Marshal(byTask)
	if err != nil {
		t.Fatalf("failed to marshal the wire record: %v", err)
	}
	var wireRow core.AnswerPresentation
	if err := json.Unmarshal(wire, &wireRow); err != nil {
		t.Fatalf("failed to unmarshal the wire record: %v", err)
	}
	if !answerSecondariesEqual(wireRow.SecondaryCategories, want) {
		t.Errorf("wire secondary_categories = %+v, want the identical set %+v", wireRow.SecondaryCategories, want)
	}

	// A token without sections (nil Sections, the parser's shape for a bare
	// SECONDARY token) round-trips as nil — JSON null, never an empty slice.
	wantNil := []core.AnswerCategoryAssignment{{Category: core.AnswerCategoryDiagram}}
	if _, err := store.SaveAnswerPresentation(context.Background(), "ans-sec", core.AnswerPresentation{
		TaskID:              "task-nil-sec",
		Category:            core.AnswerCategoryDiagram,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>diagram</p>",
		SecondaryCategories: wantNil,
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation(nil sections): %v", err)
	}
	nilSec, err := store.LoadAnswerPresentationByTask(context.Background(), "task-nil-sec")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask(nil sections): %v", err)
	}
	if !answerSecondariesEqual(nilSec.SecondaryCategories, wantNil) || nilSec.SecondaryCategories[0].Sections != nil {
		t.Errorf("nil-sections round-trip = %+v, want one diagram assignment with nil sections", nilSec.SecondaryCategories)
	}

	// The canonical empty: a pass with no secondaries stores '[]' (never
	// null) and reads back as none.
	saveAnswerPass(t, store, "ans-sec", "task-empty", "plan", core.AnswerStatusGenerated, "<p>plain</p>")
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT secondary_categories FROM answer_presentations WHERE session_id = ? AND task_id = ?`,
		"ans-sec", "task-empty").Scan(&raw); err != nil {
		t.Fatalf("failed to read the empty pass's secondary_categories: %v", err)
	}
	if raw != "[]" {
		t.Errorf("stored secondary_categories of a secondaries-less pass = %q, want the canonical []", raw)
	}
	empty, err := store.LoadAnswerPresentationByTask(context.Background(), "task-empty")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask(empty): %v", err)
	}
	if empty.SecondaryCategories != nil {
		t.Errorf("empty pass secondaries = %+v, want nil (the canonical empty reads as none)", empty.SecondaryCategories)
	}

	// An unparseable stored value fails the read on both paths — the
	// created_at discipline (the RPC degrades to no presentation, the
	// artifact route to 404).
	if _, err := store.db.ExecContext(context.Background(),
		`UPDATE answer_presentations SET secondary_categories = ? WHERE session_id = ? AND task_id = ?`,
		`{"category":`, "ans-sec", "task-empty"); err != nil {
		t.Fatalf("failed to corrupt the stored secondary_categories: %v", err)
	}
	if _, err := store.LoadLatestAnswerPresentation(context.Background(), "ans-sec"); err == nil {
		t.Error("LoadLatestAnswerPresentation over corrupted secondaries = nil error, want a parse failure")
	}
	if _, err := store.LoadAnswerPresentationByTask(context.Background(), "task-empty"); err == nil {
		t.Error("LoadAnswerPresentationByTask over corrupted secondaries = nil error, want a parse failure")
	}
	// An uncorrupted row of the same session still reads (the failure is
	// per-row, not per-session).
	if clean, err := store.LoadAnswerPresentationByTask(context.Background(), "task-sec"); err != nil || clean == nil {
		t.Errorf("LoadAnswerPresentationByTask(uncorrupted task-sec) = (%+v, %v), want the row", clean, err)
	}
}

// TestAnswerPresentations_LoadByTask pins the artifact route's per-task read
// (the route carries no session identity): the row of a known task id round-
// trips with its session stamp, an unknown or empty task id reads as nil
// (never an error), and a pathological same-task row in two sessions
// resolves deterministically to the newest pass — the same recency
// discipline as the session-scoped latest read.
func TestAnswerPresentations_LoadByTask(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-by-task")
	createAnswerSession(t, store, "ans-by-task-2")

	if rec, err := store.LoadAnswerPresentationByTask(context.Background(), "task-none"); err != nil || rec != nil {
		t.Fatalf("LoadAnswerPresentationByTask(unknown) = (%+v, %v), want (nil, nil)", rec, err)
	}
	if rec, err := store.LoadAnswerPresentationByTask(context.Background(), "   "); err != nil || rec != nil {
		t.Fatalf("LoadAnswerPresentationByTask(blank) = (%+v, %v), want (nil, nil)", rec, err)
	}

	saved := saveAnswerPass(t, store, "ans-by-task", "task-42", "explainer", core.AnswerStatusGenerated, "<p>expl</p>")
	got, err := store.LoadAnswerPresentationByTask(context.Background(), "task-42")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask: %v", err)
	}
	if got == nil {
		t.Fatal("row for a known task = nil, want the saved row")
	}
	if got.SessionID != "ans-by-task" || got.TaskID != "task-42" || got.HTML != "<p>expl</p>" {
		t.Errorf("by-task row = {session %s task %s html %q}, want the saved row", got.SessionID, got.TaskID, got.HTML)
	}
	if !got.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("CreatedAt = %s, want the saved %s", got.CreatedAt.Format(time.RFC3339), saved.CreatedAt.Format(time.RFC3339))
	}

	// Same-second duplicate across sessions: the later save wins (the rowid
	// tie-break) — save order decides, no sleep needed.
	saveAnswerPass(t, store, "ans-by-task-2", "task-42", "plan", core.AnswerStatusGenerated, "<p>newest</p>")
	got, err = store.LoadAnswerPresentationByTask(context.Background(), "task-42")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask(duplicate): %v", err)
	}
	if got == nil || got.HTML != "<p>newest</p>" || got.SessionID != "ans-by-task-2" {
		t.Errorf("duplicate task row = {%+v}, want the newest pass", got)
	}
}

// TestAnswerPresentations_DeclinedRoundTrip pins the decline half of the
// row contract: a declined pass persists with category prose, an empty
// fragment, and its token cost — a first-class row, not a skipped save.
func TestAnswerPresentations_DeclinedRoundTrip(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-decl")
	saveAnswerPass(t, store, "ans-decl", "task-1", "prose", core.AnswerStatusDeclined, "")

	got := latestAnswer(t, store, "ans-decl")
	if got == nil {
		t.Fatal("latest row after a declined save = nil, want the declined row")
	}
	if got.Category != core.AnswerCategoryProse {
		t.Errorf("Category = %q, want prose (the decline category)", got.Category)
	}
	if got.Status != core.AnswerStatusDeclined {
		t.Errorf("Status = %q, want declined", got.Status)
	}
	if got.HTML != "" {
		t.Errorf("HTML = %q, want empty on decline", got.HTML)
	}
	if got.InputTokens != 111 || got.OutputTokens != 222 {
		t.Errorf("tokens = %d/%d, want the pass cost 111/222", got.InputTokens, got.OutputTokens)
	}
}

// TestAnswerPresentations_AtomicReplacePerSessionTask pins the D8-style
// idempotency: a second pass for the SAME (session, task) replaces the row
// (one row, the newest content — never a duplicate) — the secondary
// categories included: the replace covers the whole row, so the second
// pass's set replaces the first's and a decline clears them —, a pass for
// a DIFFERENT task adds its own row, and the latest-row read serves the
// newest pass even when two saves share a created_at second (the fresh
// rowid breaks the tie).
func TestAnswerPresentations_AtomicReplacePerSessionTask(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-repl")

	firstSecondaries := []core.AnswerCategoryAssignment{
		{Category: core.AnswerCategoryPlan, Sections: []string{"Steps"}},
	}
	secondSecondaries := []core.AnswerCategoryAssignment{
		{Category: core.AnswerCategoryDataTable, Sections: []string{"Files"}},
		{Category: core.AnswerCategoryExplainer, Sections: []string{"How it works"}},
	}
	saveAnswerPassSecondaries(t, store, "ans-repl", "task-1", "plan", "<p>first</p>", firstSecondaries)
	saveAnswerPassSecondaries(t, store, "ans-repl", "task-1", "explainer", "<p>second</p>", secondSecondaries)

	if n := countAnswerPresentations(t, store, `session_id = ? AND task_id = ?`, "ans-repl", "task-1"); n != 1 {
		t.Fatalf("rows for (ans-repl, task-1) after a re-finish = %d, want 1 (replace, not duplicate)", n)
	}
	got := latestAnswer(t, store, "ans-repl")
	if got.HTML != "<p>second</p>" || got.Category != core.AnswerCategoryExplainer {
		t.Errorf("row after replace = {%s %q}, want the second pass {explainer <p>second</p>}", got.Category, got.HTML)
	}
	if !answerSecondariesEqual(got.SecondaryCategories, secondSecondaries) {
		t.Errorf("row after replace secondaries = %+v, want the second pass's set (the replace covers the column, never merges)",
			got.SecondaryCategories)
	}

	// A different task adds its own row; the latest read follows the newest
	// pass. Same-second ties are broken by the fresh rowid, so save order
	// decides — no sleep needed.
	saveAnswerPassSecondaries(t, store, "ans-repl", "task-2", "data_table", "<table></table>", firstSecondaries)
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-repl"); n != 2 {
		t.Fatalf("total rows = %d, want 2 (one per task)", n)
	}
	got = latestAnswer(t, store, "ans-repl")
	if got.TaskID != "task-2" {
		t.Errorf("latest row task = %q, want task-2 (the newest pass)", got.TaskID)
	}

	// A DECLINED pass for task-2 replaces its generated row: the row always
	// reflects the latest pass, whatever it produced — a decline carries no
	// secondaries (category prose has no form to map), so the replace
	// clears the column back to the canonical empty.
	saveAnswerPass(t, store, "ans-repl", "task-2", "prose", core.AnswerStatusDeclined, "")
	got = latestAnswer(t, store, "ans-repl")
	if got.TaskID != "task-2" || got.Status != core.AnswerStatusDeclined || got.HTML != "" {
		t.Errorf("latest row after decline = {%s %s %q}, want task-2 declined with no fragment",
			got.TaskID, got.Status, got.HTML)
	}
	if got.SecondaryCategories != nil {
		t.Errorf("secondaries after the decline replace = %+v, want nil (a decline carries none)", got.SecondaryCategories)
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-repl"); n != 2 {
		t.Errorf("total rows after decline = %d, want 2 (replace stays one row per task)", n)
	}
}

// TestAnswerPresentations_DeleteSessionCascades pins the FK cascade: session
// deletion removes its presentation rows, and an insert for a nonexistent
// session is rejected (the FK floor is real).
func TestAnswerPresentations_DeleteSessionCascades(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-cascade")
	saveAnswerPass(t, store, "ans-cascade", "task-1", "plan", core.AnswerStatusGenerated, "<p>a</p>")
	saveAnswerPass(t, store, "ans-cascade", "task-2", "prose", core.AnswerStatusDeclined, "")
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-cascade"); n != 2 {
		t.Fatalf("rows before delete = %d, want 2", n)
	}

	if err := store.DeleteSession(context.Background(), "ans-cascade"); err != nil {
		t.Fatalf("DeleteSession: %v", err)
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-cascade"); n != 0 {
		t.Errorf("rows after DeleteSession = %d, want 0 (ON DELETE CASCADE)", n)
	}

	_, err := store.SaveAnswerPresentation(context.Background(), "ans-ghost-session", core.AnswerPresentation{
		TaskID:   "task-1",
		Category: core.AnswerCategoryProse,
		Status:   core.AnswerStatusDeclined,
	})
	if err == nil {
		t.Error("SaveAnswerPresentation for a nonexistent session = nil error, want an FK violation")
	}
}

// TestAnswerPresentations_ForkDoesNotCopy pins the fork half of the cascade
// contract: the fork never carries the source's presentation rows, and the
// source keeps its own.
func TestAnswerPresentations_ForkDoesNotCopy(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	src := "ans-fork-src"
	createAnswerSession(t, store, src)
	saveAnswerPass(t, store, src, "task-1", "plan", core.AnswerStatusGenerated, "<p>a</p>")

	forked, err := store.ForkSession(context.Background(), src, nil)
	if err != nil {
		t.Fatalf("ForkSession: %v", err)
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, forked.ID); n != 0 {
		t.Errorf("fork carries %d presentation rows, want 0 (forks never copy presentations)", n)
	}
	if got := latestAnswer(t, store, forked.ID); got != nil {
		t.Errorf("LoadLatestAnswerPresentation(fork) = %+v, want nil", got)
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, src); n != 1 {
		t.Errorf("source rows after fork = %d, want 1", n)
	}
}

// TestAnswerPresentations_MigrationIdempotent pins the additive migration:
// createTables re-runs over an existing database without touching the rows.
func TestAnswerPresentations_MigrationIdempotent(t *testing.T) {
	dbPath := filepath.Join(runtimeTempDir(t), "answer-migration.db")
	dsn := "file:" + dbPath + "?_pragma=busy_timeout(2000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)"

	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		_ = db.Close()
		t.Fatalf("failed to create store: %v", err)
	}
	createAnswerSession(t, store, "ans-mig")
	saveAnswerPass(t, store, "ans-mig", "task-1", "plan", core.AnswerStatusGenerated, "<p>a</p>")
	assertAnswerSchema(t, db)
	var indexes int
	if err := db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'idx_answer_presentations_session'`).Scan(&indexes); err != nil {
		t.Fatalf("failed to query index: %v", err)
	}
	if indexes != 1 {
		t.Fatalf("idx_answer_presentations_session missing")
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	db, err = sql.Open("sqlite", dsn)
	if err != nil {
		t.Fatalf("failed to reopen db: %v", err)
	}
	defer func() { _ = db.Close() }()
	reopened, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("reopening the store over an existing database failed: %v", err)
	}
	assertAnswerSchema(t, db)
	got := latestAnswer(t, reopened, "ans-mig")
	if got == nil || got.TaskID != "task-1" || got.HTML != "<p>a</p>" {
		t.Fatalf("row after reopen = %+v, want the original task-1 row", got)
	}
}

// TestAnswerPresentations_SecondaryCategoriesMigration pins the additive
// migration over a pre-change dev database (the feature is uncommitted, so
// a database from a prior session carries the old schema): the old
// CREATE TABLE verbatim — without secondary_categories — gains the column
// with the canonical '[]' default, its old rows (generated and declined
// alike) read back with no secondaries, the migrated schema matches the
// fresh one column-for-column, and a post-migration save writes through
// the new column.
func TestAnswerPresentations_SecondaryCategoriesMigration(t *testing.T) {
	dbPath := filepath.Join(runtimeTempDir(t), "answer-secondary-migration.db")

	// The old world: the pre-change table, seeded with rows that predate
	// the column. Foreign keys stay off for the raw seeding — the sessions
	// table does not exist yet (the store creates it on open), and the
	// migration itself never touches the stale reference.
	db, err := sql.Open("sqlite",
		"file:"+dbPath+"?_pragma=busy_timeout(2000)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("failed to open db: %v", err)
	}
	createProjectsTable(t, db)
	insertTestProject(t, db, testProjectID)
	if _, err := db.ExecContext(context.Background(), `
		CREATE TABLE answer_presentations (
			session_id    TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
			task_id       TEXT NOT NULL,
			category      TEXT NOT NULL,
			status        TEXT NOT NULL CHECK (status IN ('generated','declined')),
			html          TEXT NOT NULL DEFAULT '',
			language      TEXT NOT NULL DEFAULT '',
			input_tokens  INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			created_at    TIMESTAMP NOT NULL,
			PRIMARY KEY (session_id, task_id)
		)`); err != nil {
		t.Fatalf("failed to create the pre-change table: %v", err)
	}
	oldRows := []struct{ task, category, status, html, createdAt string }{
		{"task-old-1", "plan", "generated", "<p>old</p>", "2026-01-01T00:00:00Z"},
		{"task-old-2", "prose", "declined", "", "2026-01-02T00:00:00Z"},
	}
	for _, row := range oldRows {
		if _, err := db.ExecContext(context.Background(), `
			INSERT INTO answer_presentations (session_id, task_id, category, status, html, language, input_tokens, output_tokens, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			"ans-old", row.task, row.category, row.status, row.html, "ru", 111, 222, row.createdAt); err != nil {
			t.Fatalf("failed to seed the old row %q: %v", row.task, err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("failed to close db: %v", err)
	}

	// The new world: reopen with FKs on and let createTables migrate.
	db, err = sql.Open("sqlite",
		"file:"+dbPath+"?_pragma=busy_timeout(2000)&_pragma=foreign_keys(1)&_pragma=journal_mode(WAL)")
	if err != nil {
		t.Fatalf("failed to reopen db: %v", err)
	}
	defer func() { _ = db.Close() }()
	store, err := NewSQLiteSessionStore(db)
	if err != nil {
		t.Fatalf("opening the store over the pre-change database failed: %v", err)
	}

	// The column arrived at the CREATE TABLE position (the ALTER appends
	// last), so the migrated schema is column-for-column the fresh one.
	assertAnswerSchema(t, db)

	// The old rows read back with no secondaries — the default backfilled
	// '[]' decodes to the canonical none — on both read paths, whatever
	// their status.
	declined := latestAnswer(t, store, "ans-old")
	if declined == nil || declined.TaskID != "task-old-2" || declined.Status != core.AnswerStatusDeclined {
		t.Fatalf("latest old row = %+v, want the declined task-old-2", declined)
	}
	if declined.SecondaryCategories != nil {
		t.Errorf("old declined row secondaries = %+v, want nil (backfilled default reads as none)", declined.SecondaryCategories)
	}
	generated, err := store.LoadAnswerPresentationByTask(context.Background(), "task-old-1")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask(old row): %v", err)
	}
	if generated == nil || generated.HTML != "<p>old</p>" || generated.Status != core.AnswerStatusGenerated {
		t.Fatalf("old generated row = %+v, want the seeded task-old-1", generated)
	}
	if generated.SecondaryCategories != nil {
		t.Errorf("old generated row secondaries = %+v, want nil (backfilled default reads as none)", generated.SecondaryCategories)
	}
	var raw string
	if err := db.QueryRowContext(context.Background(),
		`SELECT secondary_categories FROM answer_presentations WHERE session_id = ? AND task_id = ?`,
		"ans-old", "task-old-1").Scan(&raw); err != nil {
		t.Fatalf("failed to read the migrated row's secondary_categories: %v", err)
	}
	if raw != "[]" {
		t.Errorf("migrated row secondary_categories = %q, want the canonical [] default", raw)
	}

	// A post-migration save writes through the new column and reads back.
	createAnswerSession(t, store, "ans-new")
	want := []core.AnswerCategoryAssignment{
		{Category: core.AnswerCategoryDataTable, Sections: []string{"Files"}},
		{Category: core.AnswerCategoryDiagram, Sections: []string{"Chart"}},
	}
	if _, err := store.SaveAnswerPresentation(context.Background(), "ans-new", core.AnswerPresentation{
		TaskID:              "task-new",
		Category:            core.AnswerCategoryComparison,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>new</p>",
		SecondaryCategories: want,
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation over the migrated database: %v", err)
	}
	fresh, err := store.LoadAnswerPresentationByTask(context.Background(), "task-new")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByTask(new row): %v", err)
	}
	if fresh == nil || !answerSecondariesEqual(fresh.SecondaryCategories, want) {
		t.Errorf("post-migration save secondaries = %+v, want the identical set %+v", fresh.SecondaryCategories, want)
	}
}

// TestAnswerPresentations_Validation pins the fail-closed content floor at
// the store boundary: an empty session or task id, an unknown status, a
// generated row without a fragment, and a declined row carrying one are all
// rejected before any write.
func TestAnswerPresentations_Validation(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-valid")
	base := core.AnswerPresentation{
		TaskID:   "task-1",
		Category: core.AnswerCategoryPlan,
		Status:   core.AnswerStatusGenerated,
		HTML:     "<p>a</p>",
	}

	cases := []struct {
		name    string
		session string
		row     core.AnswerPresentation
	}{
		{"empty session id", "", base},
		{"empty task id", "ans-valid", core.AnswerPresentation{TaskID: "  ", Category: core.AnswerCategoryPlan, Status: core.AnswerStatusDeclined}},
		{"unknown status", "ans-valid", core.AnswerPresentation{TaskID: "task-1", Category: core.AnswerCategoryPlan, Status: "pending", HTML: "<p>a</p>"}},
		{"generated without fragment", "ans-valid", core.AnswerPresentation{TaskID: "task-1", Category: core.AnswerCategoryPlan, Status: core.AnswerStatusGenerated, HTML: "   "}},
		{"declined with fragment", "ans-valid", core.AnswerPresentation{TaskID: "task-1", Category: core.AnswerCategoryProse, Status: core.AnswerStatusDeclined, HTML: "<p>a</p>"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := store.SaveAnswerPresentation(context.Background(), tc.session, tc.row); err == nil {
				t.Errorf("SaveAnswerPresentation(%s) = nil error, want a validation failure", tc.name)
			}
		})
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-valid"); n != 0 {
		t.Errorf("rows after rejected saves = %d, want 0", n)
	}
}
