package lexical

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blevesearch/bleve/v2/index/scorch"
)

// stormTerminalMsg is the terminal state's single Error line (ADR-167).
const stormTerminalMsg = "scorch background error storm: lexical index closed, it will be rebuilt on next open"

// stormReport fires one scorch background report for the index at dir
// through the registered callback — the exact entry scorch's background
// loops call, and with the path they pass: scorch's own path, which bleve
// sets to <dir>/store (indexStorePath).
func stormReport(t *testing.T, dir, component string, kind scorch.ScorchErrorType) {
	t.Helper()
	cb, ok := scorch.RegistryAsyncErrorCallbacks[scorchAsyncErrorCallbackName]
	if !ok || cb == nil {
		t.Fatalf("no async-error callback registered under %q", scorchAsyncErrorCallbackName)
	}
	cb(scorch.NewScorchError(component, "report", kind), filepath.Join(dir, scorchStoreDir))
}

// stormEntryOf returns dir's registry entry under the registry lock.
func stormEntryOf(t *testing.T, dir string) *stormEntry {
	t.Helper()
	storms.mu.Lock()
	defer storms.mu.Unlock()
	e := storms.dirs[filepath.Clean(dir)]
	if e == nil {
		t.Fatalf("no storm entry for %s", dir)
	}
	return e
}

// recordsAt filters the captured records by level.
func recordsAt(rec *panicRecHandler, level slog.Level) []capturedRecord {
	var out []capturedRecord
	for _, r := range rec.snapshot() {
		if r.level == level {
			out = append(out, r)
		}
	}
	return out
}

// asBleveIndex asserts the concrete handle type of an Open result.
func asBleveIndex(t *testing.T, idx Index) *bleveIndex {
	t.Helper()
	bi, ok := idx.(*bleveIndex)
	if !ok {
		t.Fatalf("Open returned %T, want *bleveIndex", idx)
	}
	return bi
}

// assertStormError checks the one Error line: message, dir, report count and
// panic flag. The last_error attr must be present but is not prose-asserted.
func assertStormError(t *testing.T, r capturedRecord, dir, reports, panicFlag string) {
	t.Helper()
	if r.msg != stormTerminalMsg {
		t.Fatalf("storm log message = %q, want %q", r.msg, stormTerminalMsg)
	}
	for key, want := range map[string]string{"path": dir, "reports": reports, "panic": panicFlag} {
		if r.attrs[key] != want {
			t.Fatalf("storm log attr %s = %q, want %q", key, r.attrs[key], want)
		}
	}
	if r.attrs["last_error"] == "" {
		t.Fatal("storm log must carry the last error")
	}
}

// waitStormClosed joins the terminal close goroutine with a bounded
// watchdog — it detects a hang, nothing else.
func waitStormClosed(t *testing.T, entry *stormEntry) {
	t.Helper()
	select {
	case <-entry.done:
	case <-time.After(10 * time.Second):
		t.Fatal("the storm close never finished")
	}
}

// assertGateFree proves the closed writer released the directory's lock
// gate: a fresh exclusive acquisition must succeed within gateWait.
func assertGateFree(t *testing.T, dir string) {
	t.Helper()
	gate, err := acquireGate(dir, true)
	if err != nil {
		t.Fatalf("the gate of %s must be free: %v", dir, err)
	}
	if err := gate.release(); err != nil {
		t.Fatalf("releasing the test gate: %v", err)
	}
}

// TestScorchErrorStorm_ClosesWriterAndRebuildsOnNextOpen is the acceptance
// test of the terminal state (ADR-167): a simulated storm —
// stormThreshold background reports within the window on one live writer —
// must close the index, log exactly ONE Error line, mark the directory, and
// the next open must quarantine the damaged store and rebuild in place.
// Sub-threshold reports keep the writer open and log Warn only, so a
// healthy index under ordinary background noise is unchanged.
func TestScorchErrorStorm_ClosesWriterAndRebuildsOnNextOpen(t *testing.T) {
	ctx := context.Background()
	dir := filepath.Join(t.TempDir(), "lex")
	idx, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })
	docs := []Doc{{ID: "a:0", FilePath: "/p/a.go", Language: "go", Content: "storm words here"}}
	if err := idx.Upsert(ctx, docs); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	bi := asBleveIndex(t, idx)
	key := filepath.Clean(dir)

	rec := &panicRecHandler{}
	installAsyncErrLog(t, slog.New(rec))

	// Below the threshold the writer stays open: every report is a Warn.
	for i := 1; i < stormThreshold; i++ {
		stormReport(t, dir, "persister", scorch.ErrPersist)
	}
	if storms.marked(key) {
		t.Fatal("sub-threshold reports must not mark the dir")
	}
	if err := idx.Upsert(ctx, docs); err != nil {
		t.Fatalf("a sub-threshold writer must still commit: %v", err)
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 0 {
		t.Fatalf("sub-threshold reports produced %d Error records, want 0", got)
	}
	if got := len(recordsAt(rec, slog.LevelWarn)); got != stormThreshold-1 {
		t.Fatalf("sub-threshold reports produced %d Warn records, want %d", got, stormThreshold-1)
	}

	// The threshold report is the terminal one.
	stormReport(t, dir, "persister", scorch.ErrPersist)
	entry := stormEntryOf(t, dir)
	waitStormClosed(t, entry)

	errorRecords := recordsAt(rec, slog.LevelError)
	if len(errorRecords) != 1 {
		t.Fatalf("the storm produced %d Error records, want exactly 1: %+v", len(errorRecords), errorRecords)
	}
	assertStormError(t, errorRecords[0], dir, "5", "false")

	// The writer is closed, its gate released, the dir marked.
	if bi.engine() != nil {
		t.Fatal("the storm must close the writer")
	}
	assertGateFree(t, dir)
	if !storms.marked(key) {
		t.Fatal("the storm must mark the dir for the rebuild-on-open")
	}

	// Operations on the terminated handle carry the typed verdict — which is
	// ErrSegmentDamaged to the ADR-140 heal ladder — and log nothing more.
	if err := idx.Upsert(ctx, docs); !errors.Is(err, ErrIndexTerminated) || !errors.Is(err, ErrSegmentDamaged) {
		t.Fatalf("Upsert after the storm = %v, want ErrIndexTerminated wrapping ErrSegmentDamaged", err)
	}
	if _, err := idx.Query(ctx, "storm", 5); !errors.Is(err, ErrIndexTerminated) {
		t.Fatalf("Query after the storm = %v, want ErrIndexTerminated", err)
	}
	if n, err := idx.Count(); !errors.Is(err, ErrIndexTerminated) || n != 0 {
		t.Fatalf("Count after the storm = %d, %v; want 0, ErrIndexTerminated", n, err)
	}
	if err := idx.Delete(ctx, []string{"a:0"}); !errors.Is(err, ErrIndexTerminated) {
		t.Fatalf("Delete after the storm = %v, want ErrIndexTerminated", err)
	}

	// Later reports of the same storm stay silent; the owner's Close is an
	// idempotent no-op.
	stormReport(t, dir, "persister", scorch.ErrPersist)
	if got := len(recordsAt(rec, slog.LevelError)); got != 1 {
		t.Fatalf("a post-terminal report produced a second Error line (%d)", got)
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("Close after the storm close must be a no-op: %v", err)
	}

	// The next open quarantines the damaged store and rebuilds in place.
	reopened, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after the storm: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if storms.marked(key) {
		t.Fatal("the rebuild must consume the terminal mark")
	}
	if n, err := reopened.Count(); err != nil || n != 0 {
		t.Fatalf("the rebuilt index counts %d docs (%v); want 0 — a fresh index", n, err)
	}
	fresh := []Doc{{ID: "b:0", FilePath: "/p/b.go", Language: "go", Content: "fresh words"}}
	if err := reopened.Upsert(ctx, fresh); err != nil {
		t.Fatalf("Upsert into the rebuilt index: %v", err)
	}
	hits, err := reopened.Query(ctx, "fresh", 5)
	if err != nil || len(hits) != 1 || hits[0].ID != "b:0" {
		t.Fatalf("the rebuilt index must serve fresh docs: hits=%+v err=%v", hits, err)
	}

	// Exactly one Warn names the quarantine; the gate sentinel survived it
	// (the open holds its flock); the storm's Error line is still the only one.
	var quarantined []capturedRecord
	for _, w := range recordsAt(rec, slog.LevelWarn) {
		if w.msg == "quarantined a storm-damaged lexical index; rebuilding it from scratch" {
			quarantined = append(quarantined, w)
		}
	}
	if len(quarantined) != 1 || quarantined[0].attrs["path"] != dir {
		t.Fatalf("quarantine Warn records = %+v, want exactly one naming %s", quarantined, dir)
	}
	if _, err := os.Stat(filepath.Join(dir, gateFileName)); err != nil {
		t.Fatalf("the gate sentinel must survive the quarantine: %v", err)
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 1 {
		t.Fatalf("the open after the storm produced extra Error lines (%d)", got)
	}
}

// TestScorchAsyncPanic_IsTerminalOnFirstReport pins the panic rule: a
// background-loop panic (scorch.ErrAsyncPanic) kills its goroutine for good,
// so the FIRST report is terminal — no rate to accumulate.
func TestScorchAsyncPanic_IsTerminalOnFirstReport(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lex")
	idx, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = idx.Close() })

	rec := &panicRecHandler{}
	installAsyncErrLog(t, slog.New(rec))

	stormReport(t, dir, "merger", scorch.ErrAsyncPanic)
	waitStormClosed(t, stormEntryOf(t, dir))

	errorRecords := recordsAt(rec, slog.LevelError)
	if len(errorRecords) != 1 {
		t.Fatalf("a background panic produced %d Error records, want exactly 1: %+v", len(errorRecords), errorRecords)
	}
	assertStormError(t, errorRecords[0], dir, "1", "true")
	if asBleveIndex(t, idx).engine() != nil {
		t.Fatal("a background panic must close the writer")
	}
	if !storms.marked(filepath.Clean(dir)) {
		t.Fatal("a background panic must mark the dir for the rebuild-on-open")
	}
	assertGateFree(t, dir)
}

// TestScorchErrorStorm_WindowExpires pins the rate rule with a fake clock:
// reports spaced beyond the window never accumulate into a storm (each one
// is an ordinary Warn), while the same count inside one window is terminal.
func TestScorchErrorStorm_WindowExpires(t *testing.T) {
	const dir = "/storm-window-test-index" // no writer: the close is a no-op
	prev := stormNow
	base := time.Unix(1_700_000_000, 0)
	stormNow = func() time.Time { return base }
	t.Cleanup(func() { stormNow = prev })
	t.Cleanup(func() { storms.clear(filepath.Clean(dir)) })

	rec := &panicRecHandler{}
	installAsyncErrLog(t, slog.New(rec))

	for i := 0; i < stormThreshold; i++ {
		base = base.Add(stormWindow + time.Second)
		stormReport(t, dir, "persister", scorch.ErrPersist)
	}
	if storms.marked(filepath.Clean(dir)) {
		t.Fatal("reports outside one window must not mark the dir")
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 0 {
		t.Fatalf("reports outside one window produced %d Error records, want 0", got)
	}
	if got := len(recordsAt(rec, slog.LevelWarn)); got != stormThreshold {
		t.Fatalf("reports outside one window produced %d Warn records, want %d", got, stormThreshold)
	}

	for i := 0; i < stormThreshold; i++ {
		stormReport(t, dir, "persister", scorch.ErrPersist)
	}
	if !storms.marked(filepath.Clean(dir)) {
		t.Fatal("stormThreshold reports inside one window must mark the dir")
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 1 {
		t.Fatalf("the storm produced %d Error records, want exactly 1", got)
	}
}

// TestScorchErrorStorm_IsPerDirectory pins the registry key: a storm on one
// index closes exactly that writer; another index in the same process keeps
// committing, is never marked, and its ordinary close/reopen is unchanged.
func TestScorchErrorStorm_IsPerDirectory(t *testing.T) {
	ctx := context.Background()
	stormyDir := filepath.Join(t.TempDir(), "stormy")
	stormy, err := Open(stormyDir)
	if err != nil {
		t.Fatalf("Open stormy: %v", err)
	}
	t.Cleanup(func() { _ = stormy.Close() })
	calmDir := filepath.Join(t.TempDir(), "calm")
	calm, err := Open(calmDir)
	if err != nil {
		t.Fatalf("Open calm: %v", err)
	}
	docs := []Doc{{ID: "c:0", FilePath: "/p/c.go", Language: "go", Content: "calm words"}}

	rec := &panicRecHandler{}
	installAsyncErrLog(t, slog.New(rec))

	for i := 0; i < stormThreshold; i++ {
		stormReport(t, stormyDir, "persister", scorch.ErrPersist)
	}
	waitStormClosed(t, stormEntryOf(t, stormyDir))

	if asBleveIndex(t, stormy).engine() != nil {
		t.Fatal("the storm must close the stormy writer")
	}
	if asBleveIndex(t, calm).engine() == nil {
		t.Fatal("a storm on one index must not close another")
	}
	if storms.marked(filepath.Clean(calmDir)) {
		t.Fatal("a storm on one index must not mark another")
	}
	if err := calm.Upsert(ctx, docs); err != nil {
		t.Fatalf("the calm index must keep committing: %v", err)
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 1 || recordsAt(rec, slog.LevelError)[0].attrs["path"] != stormyDir {
		t.Fatalf("the storm's Error line must name the stormy index only: %+v", recordsAt(rec, slog.LevelError))
	}

	// The calm index's lifecycle is unchanged: an ordinary close and reopen
	// serves the committed doc, with no quarantine and no extra lines.
	if err := calm.Close(); err != nil {
		t.Fatalf("Close calm: %v", err)
	}
	reopened, err := Open(calmDir)
	if err != nil {
		t.Fatalf("reopen calm: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	if n, err := reopened.Count(); err != nil || n != 1 {
		t.Fatalf("the calm index reopened with %d docs (%v); want 1 — untouched", n, err)
	}
	for _, w := range recordsAt(rec, slog.LevelWarn) {
		if strings.HasPrefix(w.msg, "quarantined") {
			t.Fatalf("the calm index must not be quarantined: %+v", w)
		}
	}
	if got := len(recordsAt(rec, slog.LevelError)); got != 1 {
		t.Fatalf("the calm reopen produced extra Error lines (%d)", got)
	}
}

// TestStormRegistry_AttachReportsTerminal pins the open-time edge: scorch
// starts its loops inside the constructor, so a storm can flip the entry
// while the open is still running and before it attaches its writer. The
// attach must report the terminal state, so Open closes the fresh handle
// and refuses it instead of handing out a writer on a marked directory.
func TestStormRegistry_AttachReportsTerminal(t *testing.T) {
	// The registry's key contract is filepath.Clean(dir) — the exact
	// spelling Open (index.go) and indexDirOf (the scorch callback)
	// derive. An uncleaned spelling is a DIFFERENT key on Windows, where
	// Clean turns the leading "/" into "\", so the test must pass the
	// cleaned form to attach/record — exactly as production does.
	dir := filepath.Clean("/storm-attach-test-index")
	t.Cleanup(func() { storms.clear(dir) })

	if terminal := storms.attach(dir, nil); terminal {
		t.Fatal("a fresh entry must not report terminal")
	}
	entry, terminal, first := storms.record(dir, scorch.ErrAsyncPanic)
	if !first || !terminal {
		t.Fatal("a panic report must flip the entry terminal")
	}
	if entry != stormEntryOf(t, dir) {
		t.Fatal("record must return the registry entry for dir")
	}
	if terminal := storms.attach(dir, nil); !terminal {
		t.Fatal("attaching onto a terminal entry must report it")
	}
}

// TestCheckZapFooters_ReferencedSegments pins the open-time reference check:
// every segment root.bolt's snapshots reference must exist. A missing one
// refuses both the writer and the reader open as store damage (the
// ADR-120/ADR-140 quarantine-and-rebuild class) with the gate released; an
// orphan segment no snapshot references is not damage and opens unchanged.
func TestCheckZapFooters_ReferencedSegments(t *testing.T) {
	pristineDir := filepath.Join(t.TempDir(), "pristine")
	buildSmallIndex(t, pristineDir)

	refs, err := referencedSegments(pristineDir)
	if err != nil {
		t.Fatalf("referencedSegments: %v", err)
	}
	if len(refs) == 0 {
		t.Fatal("a built index must reference at least one segment")
	}
	for _, ref := range refs {
		if filepath.Base(ref) != ref || filepath.Ext(ref) != ".zap" {
			t.Fatalf("referenced segment %q must be a .zap name relative to the store dir", ref)
		}
		if _, err := os.Stat(filepath.Join(pristineDir, scorchStoreDir, ref)); err != nil {
			t.Fatalf("referenced segment %s must exist: %v", ref, err)
		}
	}
	storePath := func(dir, ref string) string { return filepath.Join(dir, scorchStoreDir, ref) }

	// Control: a copy carrying an extra orphan segment opens unchanged
	// through both open modes.
	healthy := filepath.Join(t.TempDir(), "healthy")
	copyDir(t, pristineDir, healthy)
	segment, err := os.ReadFile(storePath(healthy, refs[0]))
	if err != nil {
		t.Fatalf("reading a segment: %v", err)
	}
	// The orphan carries a well-formed name (scorch parses the .zap stem as a
	// hex epoch — a malformed name is refused on its own, independently of
	// references) that no snapshot references.
	if err := os.WriteFile(storePath(healthy, "ffffffffffff.zap"), segment, 0o600); err != nil {
		t.Fatalf("planting an orphan segment: %v", err)
	}
	writer, err := Open(healthy)
	if err != nil {
		t.Fatalf("an index with an orphan segment must open: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	reader, err := OpenReadOnly(healthy)
	if err != nil {
		t.Fatalf("an index with an orphan segment must open read-only: %v", err)
	}
	if err := reader.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	opens := map[string]func(string) (Index, error){"writer": Open, "reader": OpenReadOnly}
	for name, open := range opens {
		t.Run(name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), "damaged")
			copyDir(t, pristineDir, dir)
			if err := os.Remove(storePath(dir, refs[0])); err != nil {
				t.Fatalf("removing a referenced segment: %v", err)
			}
			idx, err := open(dir)
			if idx != nil {
				_ = idx.Close()
				t.Fatal("an index with a missing referenced segment unexpectedly opened")
			}
			if !errors.Is(err, ErrSegmentDamaged) || !strings.Contains(err.Error(), "references missing segment") {
				t.Fatalf("a missing referenced segment must refuse the open as store damage, got %v", err)
			}
			assertGateFree(t, dir)
		})
	}
}
