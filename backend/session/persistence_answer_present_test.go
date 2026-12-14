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
// (ADR-154, amended by ADR-156): the TEXT↔typed boundary of the
// answer_presentations table, the atomic replace per (session, answer) (a
// Reformat replaces, never duplicates), the newest-first list read the chat
// serves, the fork/delete cascades (the prompt_suggestions contract), and the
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

// saveAnswerPass persists one generation pass for (sessionID, answerID) and
// returns the row as persisted.
func saveAnswerPass(t *testing.T, store *SQLiteSessionStore, sessionID, answerID, category, status, html string) *AnswerPresentationRecord {
	t.Helper()
	saved, err := store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		AnswerID:     answerID,
		Category:     core.AnswerCategory(category),
		Status:       status,
		HTML:         html,
		Language:     "ru",
		InputTokens:  111,
		OutputTokens: 222,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation(%s, %s): %v", sessionID, answerID, err)
	}
	return saved
}

// saveAnswerPassSecondaries persists one GENERATED pass carrying secondary
// category assignments — the extended-field shape of saveAnswerPass.
func saveAnswerPassSecondaries(t *testing.T, store *SQLiteSessionStore, sessionID, answerID, category, html string, secondary []core.AnswerCategoryAssignment) *AnswerPresentationRecord {
	t.Helper()
	saved, err := store.SaveAnswerPresentation(context.Background(), sessionID, core.AnswerPresentation{
		AnswerID:            answerID,
		Category:            core.AnswerCategory(category),
		Status:              core.AnswerStatusGenerated,
		HTML:                html,
		Language:            "ru",
		InputTokens:         111,
		OutputTokens:        222,
		SecondaryCategories: secondary,
	})
	if err != nil {
		t.Fatalf("SaveAnswerPresentation(%s, %s): %v", sessionID, answerID, err)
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

// latestAnswer returns the newest presentation row of the session (the list
// read is newest-first), or nil when none exists.
func latestAnswer(t *testing.T, store *SQLiteSessionStore, sessionID string) *AnswerPresentationRecord {
	t.Helper()
	recs, err := store.LoadAnswerPresentations(context.Background(), sessionID)
	if err != nil {
		t.Fatalf("LoadAnswerPresentations(%q): %v", sessionID, err)
	}
	if len(recs) == 0 {
		return nil
	}
	return recs[0]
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
	// session_id, answer_id come first: the composite PK columns. The
	// secondary_categories column sits last: the additive migration appends
	// there too, so fresh and migrated databases share one column order.
	want := []string{"session_id", "answer_id", "category", "status", "html", "language", "input_tokens", "output_tokens", "created_at", "secondary_categories"}
	if !slices.Equal(cols, want) {
		t.Fatalf("answer_presentations columns = %v, want %v", cols, want)
	}
}

// TestAnswerPresentations_SaveAndLoadRoundTrip pins the TEXT↔typed boundary:
// the core row (category, status, html, language, token counts, answer id)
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
	case got.AnswerID != "task-1":
		t.Errorf("AnswerID = %q, want %q", got.AnswerID, "task-1")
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
		AnswerID:            "task-sec",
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
		`SELECT secondary_categories FROM answer_presentations WHERE session_id = ? AND answer_id = ?`,
		"ans-sec", "task-sec").Scan(&raw); err != nil {
		t.Fatalf("failed to read the stored secondary_categories: %v", err)
	}
	const wantJSON = `[{"category":"data_table","sections":["Files","Coverage"]},{"category":"explainer","sections":["How it works"]}]`
	if raw != wantJSON {
		t.Errorf("stored secondary_categories = %s, want %s", raw, wantJSON)
	}

	got := latestAnswer(t, store, "ans-sec")
	if got == nil || got.AnswerID != "task-sec" {
		t.Fatalf("latest row = %+v, want the saved task-sec row", got)
	}
	if !answerSecondariesEqual(got.SecondaryCategories, want) {
		t.Errorf("latest row secondaries = %+v, want the identical set %+v", got.SecondaryCategories, want)
	}
	byTask, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-sec")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID: %v", err)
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
		AnswerID:            "task-nil-sec",
		Category:            core.AnswerCategoryDiagram,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>diagram</p>",
		SecondaryCategories: wantNil,
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation(nil sections): %v", err)
	}
	nilSec, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-nil-sec")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(nil sections): %v", err)
	}
	if !answerSecondariesEqual(nilSec.SecondaryCategories, wantNil) || nilSec.SecondaryCategories[0].Sections != nil {
		t.Errorf("nil-sections round-trip = %+v, want one diagram assignment with nil sections", nilSec.SecondaryCategories)
	}

	// The canonical empty: a pass with no secondaries stores '[]' (never
	// null) and reads back as none.
	saveAnswerPass(t, store, "ans-sec", "task-empty", "plan", core.AnswerStatusGenerated, "<p>plain</p>")
	if err := store.db.QueryRowContext(context.Background(),
		`SELECT secondary_categories FROM answer_presentations WHERE session_id = ? AND answer_id = ?`,
		"ans-sec", "task-empty").Scan(&raw); err != nil {
		t.Fatalf("failed to read the empty pass's secondary_categories: %v", err)
	}
	if raw != "[]" {
		t.Errorf("stored secondary_categories of a secondaries-less pass = %q, want the canonical []", raw)
	}
	empty, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-empty")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(empty): %v", err)
	}
	if empty.SecondaryCategories != nil {
		t.Errorf("empty pass secondaries = %+v, want nil (the canonical empty reads as none)", empty.SecondaryCategories)
	}

	// An unparseable stored value fails the read on both paths — the
	// created_at discipline (the RPC degrades to no presentation, the
	// artifact route to 404).
	if _, err := store.db.ExecContext(context.Background(),
		`UPDATE answer_presentations SET secondary_categories = ? WHERE session_id = ? AND answer_id = ?`,
		`{"category":`, "ans-sec", "task-empty"); err != nil {
		t.Fatalf("failed to corrupt the stored secondary_categories: %v", err)
	}
	if _, err := store.LoadAnswerPresentations(context.Background(), "ans-sec"); err == nil {
		t.Error("LoadAnswerPresentations over corrupted secondaries = nil error, want a parse failure")
	}
	if _, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-empty"); err == nil {
		t.Error("LoadAnswerPresentationByAnswerID over corrupted secondaries = nil error, want a parse failure")
	}
	// An uncorrupted row of the same session still reads (the failure is
	// per-row, not per-session).
	if clean, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-sec"); err != nil || clean == nil {
		t.Errorf("LoadAnswerPresentationByAnswerID(uncorrupted task-sec) = (%+v, %v), want the row", clean, err)
	}
}

// TestAnswerPresentations_LoadByAnswerID pins the artifact route's per-answer
// read (the route carries no session identity): the row of a known answer id
// round-trips with its session stamp, an unknown or empty answer id reads as
// nil (never an error), and a pathological same-answer row in two sessions
// resolves deterministically to the newest pass.
func TestAnswerPresentations_LoadByAnswerID(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-by-task")
	createAnswerSession(t, store, "ans-by-task-2")

	if rec, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-none"); err != nil || rec != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(unknown) = (%+v, %v), want (nil, nil)", rec, err)
	}
	if rec, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "   "); err != nil || rec != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(blank) = (%+v, %v), want (nil, nil)", rec, err)
	}

	saved := saveAnswerPass(t, store, "ans-by-task", "task-42", "explainer", core.AnswerStatusGenerated, "<p>expl</p>")
	got, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "task-42")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID: %v", err)
	}
	if got == nil {
		t.Fatal("row for a known task = nil, want the saved row")
	}
	if got.SessionID != "ans-by-task" || got.AnswerID != "task-42" || got.HTML != "<p>expl</p>" {
		t.Errorf("by-task row = {session %s task %s html %q}, want the saved row", got.SessionID, got.AnswerID, got.HTML)
	}
	if !got.CreatedAt.Equal(saved.CreatedAt) {
		t.Errorf("CreatedAt = %s, want the saved %s", got.CreatedAt.Format(time.RFC3339), saved.CreatedAt.Format(time.RFC3339))
	}

	// Same-second duplicate across sessions: the later save wins (the rowid
	// tie-break) — save order decides, no sleep needed.
	saveAnswerPass(t, store, "ans-by-task-2", "task-42", "plan", core.AnswerStatusGenerated, "<p>newest</p>")
	got, err = store.LoadAnswerPresentationByAnswerID(context.Background(), "task-42")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(duplicate): %v", err)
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

// TestAnswerPresentations_AtomicReplacePerSessionAnswer pins the D8-style
// idempotency: a second pass for the SAME (session, answer) replaces the row
// (one row, the newest content — never a duplicate) — the secondary
// categories included: the replace covers the whole row, so the second
// pass's set replaces the first's and a decline clears them —, a pass for
// a DIFFERENT answer adds its own row, and the list read serves rows
// newest-first even when two saves share a created_at second (the fresh
// rowid breaks the tie).
func TestAnswerPresentations_AtomicReplacePerSessionAnswer(t *testing.T) {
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

	if n := countAnswerPresentations(t, store, `session_id = ? AND answer_id = ?`, "ans-repl", "task-1"); n != 1 {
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

	// A different answer adds its own row; the list read follows the newest
	// pass. Same-second ties are broken by the fresh rowid, so save order
	// decides — no sleep needed.
	saveAnswerPassSecondaries(t, store, "ans-repl", "task-2", "data_table", "<table></table>", firstSecondaries)
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-repl"); n != 2 {
		t.Fatalf("total rows = %d, want 2 (one per answer)", n)
	}
	got = latestAnswer(t, store, "ans-repl")
	if got.AnswerID != "task-2" {
		t.Errorf("latest row answer = %q, want task-2 (the newest pass)", got.AnswerID)
	}

	// A DECLINED pass for task-2 replaces its generated row: the row always
	// reflects the latest pass, whatever it produced — a decline carries no
	// secondaries (category prose has no form to map), so the replace
	// clears the column back to the canonical empty.
	saveAnswerPass(t, store, "ans-repl", "task-2", "prose", core.AnswerStatusDeclined, "")
	got = latestAnswer(t, store, "ans-repl")
	if got.AnswerID != "task-2" || got.Status != core.AnswerStatusDeclined || got.HTML != "" {
		t.Errorf("latest row after decline = {%s %s %q}, want task-2 declined with no fragment",
			got.AnswerID, got.Status, got.HTML)
	}
	if got.SecondaryCategories != nil {
		t.Errorf("secondaries after the decline replace = %+v, want nil (a decline carries none)", got.SecondaryCategories)
	}
	if n := countAnswerPresentations(t, store, `session_id = ?`, "ans-repl"); n != 2 {
		t.Errorf("total rows after decline = %d, want 2 (replace stays one row per answer)", n)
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
		AnswerID: "task-1",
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
		t.Errorf("LoadAnswerPresentations(fork) = %+v, want nil", got)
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
	if got == nil || got.AnswerID != "task-1" || got.HTML != "<p>a</p>" {
		t.Fatalf("row after reopen = %+v, want the original task-1 row", got)
	}
}

// TestAnswerPresentations_PreKeyingMigration pins the rebuild migration over
// a pre-ADR-156 dev database: the old table keyed by (session, task) carries
// no answer_id column, so the store drops and recreates it under the
// answer-keyed schema (presentations are regenerable derivatives), and the
// fresh shape accepts new saves.
func TestAnswerPresentations_PreKeyingMigration(t *testing.T) {
	dbPath := filepath.Join(runtimeTempDir(t), "answer-prekey-migration.db")

	// The old world: the pre-ADR-156 table, keyed by (session, task).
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

	// The rebuilt schema matches the fresh one column-for-column.
	assertAnswerSchema(t, db)

	createAnswerSession(t, store, "ans-new")
	want := []core.AnswerCategoryAssignment{
		{Category: core.AnswerCategoryDataTable, Sections: []string{"Files"}},
		{Category: core.AnswerCategoryDiagram, Sections: []string{"Chart"}},
	}
	if _, err := store.SaveAnswerPresentation(context.Background(), "ans-new", core.AnswerPresentation{
		AnswerID:            "answer-new",
		Category:            core.AnswerCategoryComparison,
		Status:              core.AnswerStatusGenerated,
		HTML:                "<p>new</p>",
		SecondaryCategories: want,
	}); err != nil {
		t.Fatalf("SaveAnswerPresentation over the migrated database: %v", err)
	}
	fresh, err := store.LoadAnswerPresentationByAnswerID(context.Background(), "answer-new")
	if err != nil {
		t.Fatalf("LoadAnswerPresentationByAnswerID(new row): %v", err)
	}
	if fresh == nil || !answerSecondariesEqual(fresh.SecondaryCategories, want) {
		t.Errorf("post-migration save secondaries = %+v, want the identical set %+v", fresh.SecondaryCategories, want)
	}
}

// TestAnswerPresentations_Validation pins the fail-closed content floor at
// the store boundary: an empty session or answer id, an unknown status, a
// generated row without a fragment, and a declined row carrying one are all
// rejected before any write.
func TestAnswerPresentations_Validation(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()

	createAnswerSession(t, store, "ans-valid")
	base := core.AnswerPresentation{
		AnswerID: "task-1",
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
		{"empty answer id", "ans-valid", core.AnswerPresentation{AnswerID: "  ", Category: core.AnswerCategoryPlan, Status: core.AnswerStatusDeclined}},
		{"unknown status", "ans-valid", core.AnswerPresentation{AnswerID: "task-1", Category: core.AnswerCategoryPlan, Status: "pending", HTML: "<p>a</p>"}},
		{"generated without fragment", "ans-valid", core.AnswerPresentation{AnswerID: "task-1", Category: core.AnswerCategoryPlan, Status: core.AnswerStatusGenerated, HTML: "   "}},
		{"declined with fragment", "ans-valid", core.AnswerPresentation{AnswerID: "task-1", Category: core.AnswerCategoryProse, Status: core.AnswerStatusDeclined, HTML: "<p>a</p>"}},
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

// TestAnswerPresentations_AnswerTextLookupAndAnnotation pins the two
// answer-identity reads the manual pass and the live/reload correlation rely
// on: the answer text is looked up by answer id, and the event persister can
// stamp the id onto the streamed assistant row that was already written
// (the task_complete dedup path).
func TestAnswerPresentations_AnswerTextLookupAndAnnotation(t *testing.T) {
	store, cleanup := setupTestStore(t)
	defer cleanup()
	createAnswerSession(t, store, "ans-text")

	// The streamed final answer lands first without an answer id.
	if err := store.SaveMessage(context.Background(), ChatMessage{
		SessionID: "ans-text",
		Role:      "assistant",
		Content:   "the final answer",
		Metadata:  json.RawMessage(`{}`),
		CreatedAt: "2026-12-13T10:00:00Z",
	}); err != nil {
		t.Fatalf("SaveMessage: %v", err)
	}
	if got, err := store.LoadAnswerTextByAnswerID(context.Background(), "ans-text", "answer-1"); err != nil || got != "" {
		t.Fatalf("unannotated lookup = (%q, %v), want empty", got, err)
	}

	if err := store.AnnotateLatestAssistantAnswerID(context.Background(), "ans-text", "answer-1"); err != nil {
		t.Fatalf("AnnotateLatestAssistantAnswerID: %v", err)
	}
	if got, err := store.LoadAnswerTextByAnswerID(context.Background(), "ans-text", "answer-1"); err != nil || got != "the final answer" {
		t.Fatalf("annotated lookup = (%q, %v), want the answer text", got, err)
	}

	// A second answer saved with the id directly is looked up too, and the
	// two answers do not collide.
	if err := store.SaveMessage(context.Background(), ChatMessage{
		SessionID: "ans-text",
		Role:      "assistant",
		Content:   "the second answer",
		Metadata:  json.RawMessage(`{}`),
		AnswerID:  "answer-2",
		CreatedAt: "2026-12-13T10:01:00Z",
	}); err != nil {
		t.Fatalf("SaveMessage(second): %v", err)
	}
	if got, err := store.LoadAnswerTextByAnswerID(context.Background(), "ans-text", "answer-1"); err != nil || got != "the final answer" {
		t.Fatalf("answer-1 lookup after second = (%q, %v)", got, err)
	}
	if got, err := store.LoadAnswerTextByAnswerID(context.Background(), "ans-text", "answer-2"); err != nil || got != "the second answer" {
		t.Fatalf("answer-2 lookup = (%q, %v)", got, err)
	}
}
