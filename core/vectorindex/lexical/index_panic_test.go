package lexical

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	bleve "github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/mapping"
	index "github.com/blevesearch/bleve_index_api"
)

// errBoomSegment is the panic value the fake below raises — a stand-in for the
// slice-bounds / decode panics a damaged zap segment produces inside bleve.
var errBoomSegment = errors.New("boom: segment chunk corrupt")

// panickingIndex is a bleve.Index fake whose engine operations panic the way
// real bleve does over a damaged segment. The interface is implemented in
// full (embedding the bleve.Index interface cannot work here: the embedded
// field's name would collide with the interface's own Index method). Only
// the operations bleveIndex calls are meaningful: when newBatch is nil,
// NewBatch panics too — every guarded op then trips at its first engine
// touch; when newBatch is set (a real batch from a real index), Upsert and
// Delete reach the deeper, more realistic Batch commit before panicking.
// Everything else returns zero values — bleveIndex never calls it.
type panickingIndex struct {
	newBatch func() *bleve.Batch
	// closePanic makes Close panic too — the teardown walks the same
	// damaged segments a query does (the fuse closes a provably damaged
	// index mid-incident), so Close is guarded like the rest.
	closePanic bool
}

// Compile-time proof the fake is a bleve.Index.
var _ bleve.Index = panickingIndex{}

func (p panickingIndex) Index(string, interface{}) error { return nil }

func (p panickingIndex) Delete(string) error { return nil }

func (p panickingIndex) NewBatch() *bleve.Batch {
	if p.newBatch == nil {
		panic(errBoomSegment)
	}
	return p.newBatch()
}

func (panickingIndex) Batch(*bleve.Batch) error { panic(errBoomSegment) }

func (panickingIndex) Document(string) (index.Document, error) { return nil, nil }

func (panickingIndex) DocCount() (uint64, error) { panic(errBoomSegment) }

func (panickingIndex) Search(*bleve.SearchRequest) (*bleve.SearchResult, error) {
	return nil, nil
}

func (panickingIndex) SearchInContext(context.Context, *bleve.SearchRequest) (*bleve.SearchResult, error) {
	panic(errBoomSegment)
}

func (panickingIndex) Fields() ([]string, error) { return nil, nil }

func (panickingIndex) FieldDict(string) (index.FieldDict, error) { return nil, nil }

func (panickingIndex) FieldDictRange(string, []byte, []byte) (index.FieldDict, error) {
	return nil, nil
}

func (panickingIndex) FieldDictPrefix(string, []byte) (index.FieldDict, error) {
	return nil, nil
}

func (p panickingIndex) Close() error {
	if p.closePanic {
		panic(errBoomSegment)
	}
	return nil
}

func (panickingIndex) Mapping() mapping.IndexMapping { return nil }

func (panickingIndex) Stats() *bleve.IndexStat { return nil }

func (panickingIndex) StatsMap() map[string]interface{} { return nil }

func (panickingIndex) GetInternal([]byte) ([]byte, error) { return nil, nil }

func (panickingIndex) SetInternal(_, _ []byte) error { return nil }

func (panickingIndex) DeleteInternal([]byte) error { return nil }

func (panickingIndex) Name() string { return "panickingIndex" }

func (panickingIndex) SetName(string) {}

func (panickingIndex) Advanced() (index.Index, error) { return nil, nil }

// capturedRecord is one captured log record: severity, message and attrs, so
// deliberately triggered diagnostics are asserted at their source (severity,
// payload, call count) instead of leaking into the test output.
type capturedRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

// panicRecHandler is a test slog.Handler capturing whole records including
// attrs — segmentPanicError reports dir/op/panic as structured attributes.
type panicRecHandler struct {
	mu      sync.Mutex
	records []capturedRecord
}

func (h *panicRecHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *panicRecHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	cr := capturedRecord{level: r.Level, msg: r.Message, attrs: make(map[string]string)}
	r.Attrs(func(a slog.Attr) bool {
		cr.attrs[a.Key] = a.Value.String()
		return true
	})
	h.records = append(h.records, cr)
	return nil
}

func (h *panicRecHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *panicRecHandler) WithGroup(string) slog.Handler { return h }

// snapshot returns the captured records under the lock (the guard runs in
// the caller's goroutine here, but the shared-corpus reader path can log
// from any goroutine).
func (h *panicRecHandler) snapshot() []capturedRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]capturedRecord, len(h.records))
	copy(out, h.records)
	return out
}

// assertRecoveredPanic checks the shared contract of every guarded
// operation: the panic is converted to an ErrSegmentDamaged error carrying
// the op, the index dir and the panic value, and exactly one Error-level
// record reports the event. Reaching the assertions also proves the process
// survived the panic.
func assertRecoveredPanic(t *testing.T, b *bleveIndex, op string, err error, rec *panicRecHandler) {
	t.Helper()
	if err == nil {
		t.Fatalf("%s: expected an error, got nil", op)
	}
	if !errors.Is(err, ErrSegmentDamaged) {
		t.Fatalf("%s: errors.Is(err, ErrSegmentDamaged) = false, err = %v", op, err)
	}
	if !strings.Contains(err.Error(), op) {
		t.Fatalf("%s: error must name the operation, got %q", op, err.Error())
	}
	if !strings.Contains(err.Error(), b.dir) {
		t.Fatalf("%s: error must name the index dir, got %q", op, err.Error())
	}
	if !strings.Contains(err.Error(), errBoomSegment.Error()) {
		t.Fatalf("%s: error must carry the panic value, got %q", op, err.Error())
	}

	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("%s: expected exactly 1 log record, got %d: %+v", op, len(records), records)
	}
	r := records[0]
	if r.level != slog.LevelError {
		t.Fatalf("%s: log level = %v, want Error", op, r.level)
	}
	if r.msg != "lexical index panic recovered" {
		t.Fatalf("%s: log message = %q", op, r.msg)
	}
	for key, want := range map[string]string{"dir": b.dir, "op": op, "panic": errBoomSegment.Error()} {
		if r.attrs[key] != want {
			t.Fatalf("%s: log attr %s = %q, want %q", op, key, r.attrs[key], want)
		}
	}
}

// TestBleveIndex_PanicBecomesErrSegmentDamaged drives every guarded bleve
// operation with an engine fake that panics: each call must return a typed
// ErrSegmentDamaged error (wrapped with op, dir and panic value) instead of
// crashing the test process.
func TestBleveIndex_PanicBecomesErrSegmentDamaged(t *testing.T) {
	ctx := context.Background()

	invoke := map[string]func(b *bleveIndex) error{
		"query": func(b *bleveIndex) error {
			_, err := b.Query(ctx, "needle", 5)
			return err
		},
		"upsert": func(b *bleveIndex) error {
			return b.Upsert(ctx, []Doc{{ID: "d:0", FilePath: "/p/d.go", Language: "go", Content: "text"}})
		},
		"delete": func(b *bleveIndex) error {
			return b.Delete(ctx, []string{"d:0"})
		},
		"count": func(b *bleveIndex) error {
			_, err := b.Count()
			return err
		},
		"close": func(b *bleveIndex) error {
			return b.Close()
		},
	}

	for op, call := range invoke {
		t.Run(op, func(t *testing.T) {
			rec := &panicRecHandler{}
			var fake panickingIndex
			if op == "upsert" || op == "delete" {
				// Allocate real batches from a tiny real index so the panic
				// fires at the Batch COMMIT — the deeper, realistic site —
				// instead of at NewBatch allocation.
				src, err := Open(filepath.Join(t.TempDir(), "src"))
				if err != nil {
					t.Fatalf("Open source index for real batches: %v", err)
				}
				t.Cleanup(func() { _ = src.Close() })
				bi, ok := src.(*bleveIndex)
				if !ok {
					t.Fatalf("Open returned %T, want *bleveIndex", src)
				}
				realBatch := bi.idx.NewBatch()
				fake = panickingIndex{newBatch: func() *bleve.Batch { return realBatch }}
			}
			if op == "close" {
				fake = panickingIndex{closePanic: true}
			}
			b := &bleveIndex{
				idx: fake,
				dir: filepath.Join(t.TempDir(), "lex"),
				log: slog.New(rec),
			}
			assertRecoveredPanic(t, b, op, call(b), rec)
		})
	}
}

// TestIndex_DamagedSegmentQueryErrorsNotPanics reproduces the production
// failure class end-to-end on a small purpose-built index (not the 36MB
// production segment): a real bleve/scorch index is built, copies of its
// zap segment file are corrupted on disk, and each damaged copy is opened
// and queried. zap v16 serves queries from a live view of the file, so a
// query walking corrupted posting/dictionary bytes must surface an ERROR
// (our recover converting a panic into ErrSegmentDamaged, or a plain bleve
// error) — never a process crash.
//
// The zap body layout (stored, per-field postings, per-field dicts, fields
// index) is not addressed from outside the format — and it SHIFTS between
// runs with scorch's async merge state at close — so the test walks a fixed
// set of corruption windows and accepts the first that surfaces a query-time
// error. A window that lands in a dictionary FST yields a graceful "term not
// found", and one that lands where scorch's fail-soft loader drops the
// snapshot's internal mapping refuses the whole open (still an error, never
// a panic — but not the QUERY error this test requires) — both are
// inconclusive and the next window is tried. The candidate sequence is
// deterministic; only which window surfaces varies with the layout.
func TestIndex_DamagedSegmentQueryErrorsNotPanics(t *testing.T) {
	ctx := context.Background()
	pristineDir := filepath.Join(t.TempDir(), "pristine")

	idx, err := Open(pristineDir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	docs := []Doc{
		{ID: "a:0", FilePath: "/p/a.go", Language: "go", Content: "alphabravo parsing logic here"},
		{ID: "b:0", FilePath: "/p/b.go", Language: "go", Content: "charlie delta alphabravo suffix"},
		{ID: "c:0", FilePath: "/p/c.go", Language: "go", Content: "echo foxtrot unrelated words"},
	}
	if err := idx.Upsert(ctx, docs); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}

	segPath := largestZapSegment(t, pristineDir)
	pristine, err := os.ReadFile(segPath)
	if err != nil {
		t.Fatalf("reading segment: %v", err)
	}

	// queryAt opens the dir and queries the damaged copy. It reports whether
	// the open SUCCEEDED, the hit count and the error the query surfaced (a
	// recovered engine panic included); a refused open yields opened=false.
	// A clean query yields nil.
	//
	// bleve's internal degradation path (a corrupted docvalue section is
	// dropped by loadDvReaders with a std-log notice and the open proceeds)
	// has no logger seam, so the process-wide standard logger is redirected
	// around the call: expected fail-soft notices are asserted, anything
	// else fails the test instead of leaking into the output.
	queryAt := func(t *testing.T, dir string) (opened bool, hits int, qErr error) {
		t.Helper()
		prev := log.Writer()
		var captured bytes.Buffer
		log.SetOutput(&captured)
		t.Cleanup(func() { log.SetOutput(prev) })

		damaged, err := Open(dir)
		if err != nil {
			assertBleveFailSoftStdlog(t, &captured)
			t.Logf("window at %s: Open refused the damaged copy (an error, not a panic): %v", dir, err)
			return false, 0, nil
		}
		t.Cleanup(func() { _ = damaged.Close() })

		rec := &panicRecHandler{}
		di, ok := damaged.(*bleveIndex)
		if !ok {
			t.Fatalf("Open returned %T, want *bleveIndex", damaged)
		}
		di.log = slog.New(rec)
		returned, qErr := damaged.Query(ctx, "alphabravo", 5)

		assertBleveFailSoftStdlog(t, &captured)
		for _, r := range rec.snapshot() {
			if r.level != slog.LevelError {
				t.Errorf("guard log level = %v, want Error", r.level)
			}
			if r.attrs["op"] != "query" {
				t.Errorf("guard log op = %q, want query", r.attrs["op"])
			}
		}
		if qErr == nil {
			t.Logf("window at %s: query returned cleanly with %d hits (window missed the postings or the damage degraded to a graceful term miss)", dir, len(returned))
		}
		return true, len(returned), qErr
	}

	// Control: an intact copy of the pristine index must still serve hits —
	// otherwise the whole test measures nothing.
	controlDir := filepath.Join(t.TempDir(), "control")
	copyDir(t, pristineDir, controlDir)
	if err := rewriteSegment(controlDir, pristine); err != nil {
		t.Fatalf("restoring pristine segment: %v", err)
	}
	opened, hits, qErr := queryAt(t, controlDir)
	if !opened || qErr != nil || hits == 0 {
		t.Fatalf("control query on an INTACT index must succeed with hits, got opened=%v hits=%d err=%v", opened, hits, qErr)
	}

	surfaced := false
	for _, frac := range []float64{0.15, 0.2, 0.25, 0.3, 0.35, 0.4, 0.45, 0.5, 0.55, 0.6, 0.65, 0.7, 0.75} {
		candidateDir := filepath.Join(t.TempDir(), "damaged")
		copyDir(t, pristineDir, candidateDir)
		if err := corruptSegmentWindow(t, candidateDir, pristine, frac, 256); err != nil {
			t.Fatal(err)
		}
		opened, _, qErr := queryAt(t, candidateDir)
		if !opened {
			// scorch's fail-soft loader can refuse the whole open when the
			// window lands in the snapshot's internal mapping — an error
			// surfacing (never a panic), but not the QUERY error this test
			// requires, so the candidate is inconclusive.
			continue
		}
		if qErr != nil {
			t.Logf("corruption window at %.0f%% of the segment surfaced a %T error at QUERY time: %v", frac*100, qErr, qErr)
			if !errors.Is(qErr, ErrSegmentDamaged) {
				t.Logf("(a plain bleve error — equally acceptable: the contract under test is an error, not a panic)")
			}
			surfaced = true
			break
		}
	}
	if !surfaced {
		t.Fatalf("no corruption window surfaced a query-time error — bleve served every damaged copy cleanly; adjust the window set")
	}
}

// assertBleveFailSoftStdlog allows only bleve's known fail-soft degradation
// vocabulary (the loadDvReaders notices) in the captured standard-log
// output; any other line fails the test.
func assertBleveFailSoftStdlog(t *testing.T, captured *bytes.Buffer) {
	t.Helper()
	for _, line := range strings.Split(strings.TrimRight(captured.String(), "\n"), "\n") {
		if line == "" {
			continue
		}
		if !strings.Contains(line, "unable to load snapshot, failed to load segment") {
			t.Errorf("unexpected std-log line from bleve over the damaged index: %q", line)
		}
	}
}

// corruptSegmentWindow overwrites a 256-byte window of the zap segment in
// dir (positioned at frac of the file) with garbage, keeping the zap footer
// intact so the OPEN still parses the file.
func corruptSegmentWindow(t *testing.T, dir string, pristine []byte, frac float64, window int) error {
	t.Helper()
	data := make([]byte, len(pristine))
	copy(data, pristine)
	start := int(float64(len(data)) * frac)
	end := start + window
	if end > len(data)-64 { // keep the last 64 bytes: zap footer
		end = len(data) - 64
	}
	if end <= start {
		return fmt.Errorf("segment too small for a corruption window at %.2f: %d bytes", frac, len(data))
	}
	for i := start; i < end; i++ {
		data[i] = 0xA5
	}
	return rewriteSegment(dir, data)
}

// rewriteSegment replaces the bytes of dir's largest zap segment.
func rewriteSegment(dir string, data []byte) error {
	segPath := filepath.Join(dir, "store", filepath.Base(largestSegmentName(dir)))
	return os.WriteFile(segPath, data, 0o600)
}

// largestSegmentName returns the base name of the biggest .zap file listed
// in dir/store.
func largestSegmentName(dir string) string {
	matches, _ := filepath.Glob(filepath.Join(dir, "store", "*.zap"))
	best, bestSize := "", int64(-1)
	for _, m := range matches {
		if st, err := os.Stat(m); err == nil && st.Size() > bestSize {
			best, bestSize = filepath.Base(m), st.Size()
		}
	}
	return best
}

// copyDir deep-copies a small lexical index dir (index meta + store/*.zap +
// the lock-gate sidecar file, none larger than a few KB here).
func copyDir(t *testing.T, src, dst string) {
	t.Helper()
	if err := filepath.WalkDir(src, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o750)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(target, data, 0o600)
	}); err != nil {
		t.Fatalf("copying %s to %s: %v", src, dst, err)
	}
}

// largestZapSegment returns the biggest .zap file under dir/store — the
// segment carrying the corpus.
func largestZapSegment(t *testing.T, dir string) string {
	t.Helper()
	matches, err := filepath.Glob(filepath.Join(dir, "store", "*.zap"))
	if err != nil || len(matches) == 0 {
		t.Fatalf("no zap segments under %s: %v", dir, err)
	}
	best, bestSize := "", int64(-1)
	for _, m := range matches {
		st, err := os.Stat(m)
		if err != nil {
			t.Fatalf("stat %s: %v", m, err)
		}
		if st.Size() > bestSize {
			best, bestSize = m, st.Size()
		}
	}
	return best
}

// TestBleveIndex_ClosePanicReleasesTheGate pins the Close guard's teardown
// half: a panic inside the engine's close (scorch walks the same damaged
// segments a query does — the fuse closes a provably damaged index
// mid-incident) must still nil the handle and RELEASE the directory's lock
// gate, so a half-closed index cannot keep the directory locked forever —
// the same rule the plain-error path applies.
func TestBleveIndex_ClosePanicReleasesTheGate(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "lex")
	if err := os.MkdirAll(dir, 0o750); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	gate, err := acquireGate(dir, true)
	if err != nil {
		t.Fatalf("acquireGate: %v", err)
	}

	rec := &panicRecHandler{}
	b := &bleveIndex{
		idx:  panickingIndex{closePanic: true},
		dir:  dir,
		gate: gate,
		log:  slog.New(rec),
	}

	err = b.Close()

	assertRecoveredPanic(t, b, "close", err, rec)
	if b.idx != nil {
		t.Error("the handle must be nil after a recovered close panic")
	}
	if b.gate != nil {
		t.Error("the gate field must be nil after a recovered close panic")
	}
	// The gate is RELEASED: a fresh exclusive acquisition must succeed
	// within gateWait instead of finding the directory still locked.
	gate2, err := acquireGate(dir, true)
	if err != nil {
		t.Fatalf("the gate must be released after a recovered close panic: %v", err)
	}
	_ = gate2.release()
}

// corruptSectionsIndexOffset overwrites the zap footer's 8-byte
// sectionsIndexOffset with all-ones bytes — the footer corruption of the
// open-time repro this guard exists for. zapx v17.1.2 segment.go reads the
// field at [len-20:len-12] (after the graceful version/magic checks, so the
// open proceeds into the field-index parse) and loadFields slices the mmap
// at that offset with no bounds check: the all-ones offset makes the first
// slice a bounds panic — an OPEN-time panic, before any guarded Index
// operation exists to catch it.
func corruptSectionsIndexOffset(t *testing.T, dir string, pristine []byte) {
	t.Helper()
	data := make([]byte, len(pristine))
	copy(data, pristine)
	for i := len(data) - 20; i < len(data)-12; i++ {
		data[i] = 0xFF
	}
	if err := rewriteSegment(dir, data); err != nil {
		t.Fatal(err)
	}
}

// assertRecoveredOpenPanic checks the open guard's contract (the open-time
// twin of assertRecoveredPanic): the panic is converted to an
// ErrSegmentDamaged error naming the open operation and the index dir, and
// exactly one Error-level record reports the event. Reaching the assertions
// also proves the process survived the panic. The lock-gate release is
// asserted by the callers (the writer and reader opens hold different
// gate modes).
func assertRecoveredOpenPanic(t *testing.T, dir string, err error, rec *panicRecHandler) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error from the damaged-segment open, got nil — the panic did not fire; adjust the corruption")
	}
	if !errors.Is(err, ErrSegmentDamaged) {
		t.Fatalf("errors.Is(err, ErrSegmentDamaged) = false, err = %v", err)
	}
	if !strings.Contains(err.Error(), "open") {
		t.Fatalf("error must name the open operation, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), dir) {
		t.Fatalf("error must name the index dir, got %q", err.Error())
	}

	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("expected exactly 1 log record, got %d: %+v", len(records), records)
	}
	r := records[0]
	if r.level != slog.LevelError {
		t.Fatalf("log level = %v, want Error", r.level)
	}
	if r.msg != "lexical index panic recovered" {
		t.Fatalf("log message = %q", r.msg)
	}
	if r.attrs["op"] != "open" {
		t.Fatalf("log attr op = %q, want open", r.attrs["op"])
	}
	if r.attrs["dir"] != dir {
		t.Fatalf("log attr dir = %q, want %q", r.attrs["dir"], dir)
	}
	if r.attrs["panic"] == "" {
		t.Fatalf("log attr panic missing: %+v", r.attrs)
	}
}

// buildSmallIndex produces a real bleve/scorch index with a couple of
// documents, closes it, and returns its dir plus the bytes of its largest
// zap segment — the pristine copy the corruption helpers damage.
func buildSmallIndex(t *testing.T, dir string) []byte {
	t.Helper()
	ctx := context.Background()
	idx, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	docs := []Doc{
		{ID: "a:0", FilePath: "/p/a.go", Language: "go", Content: "alphabravo parsing logic here"},
		{ID: "b:0", FilePath: "/p/b.go", Language: "go", Content: "charlie delta alphabravo suffix"},
	}
	if err := idx.Upsert(ctx, docs); err != nil {
		t.Fatalf("Upsert: %v", err)
	}
	if err := idx.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	pristine, err := os.ReadFile(largestZapSegment(t, dir))
	if err != nil {
		t.Fatalf("reading segment: %v", err)
	}
	return pristine
}

// captureDefaultLogger swaps slog.Default() for a capturing handler (the
// open-time guard reports through slog.Default() during Open — there is no
// index handle to inject a test logger into yet) and restores it on cleanup.
func captureDefaultLogger(t *testing.T, rec *panicRecHandler) {
	t.Helper()
	prev := slog.Default()
	slog.SetDefault(slog.New(rec))
	t.Cleanup(func() { slog.SetDefault(prev) })
}

// damagedTempRoot creates the temp root the damaged copy lives in, managed
// manually instead of via t.TempDir(): a recovered open-time panic leaves the
// half-open bleve engine holding the zap segment's mmap — a handle nothing can
// reach (the panic unwound bleve before it returned one), which locks the file
// for the process lifetime on Windows, so t.TempDir()'s strict RemoveAll
// cleanup would fail the test on an unlink it cannot avoid. Unix unlinks open
// files, so the cleanup removes the tree there; the Windows leftover is a few
// KB in the runner's temp dir.
func damagedTempRoot(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("", "c0wrk-lexical-damaged-")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() {
		if err := os.RemoveAll(root); err != nil {
			t.Logf("damaged index root %s left behind: %v (the recovered open panic leaks the segment mmap; Windows cannot unlink an open file)", root, err)
		}
	})
	return root
}

// TestOpen_DamagedSegmentFooterPanicsIntoErrSegmentDamaged pins the open
// guard: a segment torn on its footer makes bleve.OpenUsing PANIC (the
// scorch open path parses the same on-disk segments the queries do — the
// zapx field-index read slices the mmap with footer-derived offsets and no
// bounds checks), and that panic must surface as the typed
// ErrSegmentDamaged error with the directory's lock gate released — never
// escape the call and kill the process. Callers treat open failures
// fail-soft (search degrades to the vector leg; the corpus attach falls
// back or fails closed), so the sentinel-carrying open error lands in
// existing machinery.
func TestOpen_DamagedSegmentFooterPanicsIntoErrSegmentDamaged(t *testing.T) {
	pristineDir := filepath.Join(t.TempDir(), "pristine")
	pristine := buildSmallIndex(t, pristineDir)

	damagedDir := filepath.Join(damagedTempRoot(t), "damaged")
	copyDir(t, pristineDir, damagedDir)
	corruptSectionsIndexOffset(t, damagedDir, pristine)

	rec := &panicRecHandler{}
	captureDefaultLogger(t, rec)

	_, err := Open(damagedDir)

	assertRecoveredOpenPanic(t, damagedDir, err, rec)

	// The lock gate was released on the panic path (the Close guard's rule):
	// a fresh exclusive acquisition must succeed instead of finding the
	// directory locked forever.
	gate2, err := acquireGate(damagedDir, true)
	if err != nil {
		t.Fatalf("the gate must be released after a recovered open panic: %v", err)
	}
	_ = gate2.release()
}

// TestOpenReadOnly_DamagedSegmentFooterPanicsIntoErrSegmentDamaged is the
// shared-corpus reader twin: OpenReadOnly parses the same segments on
// every root attach, and a footer-torn published corpus must fail the
// attach with the typed error — gate released, process alive.
func TestOpenReadOnly_DamagedSegmentFooterPanicsIntoErrSegmentDamaged(t *testing.T) {
	pristineDir := filepath.Join(t.TempDir(), "pristine")
	pristine := buildSmallIndex(t, pristineDir)

	damagedDir := filepath.Join(damagedTempRoot(t), "damaged")
	copyDir(t, pristineDir, damagedDir)
	corruptSectionsIndexOffset(t, damagedDir, pristine)

	rec := &panicRecHandler{}
	captureDefaultLogger(t, rec)

	_, err := OpenReadOnly(damagedDir)

	assertRecoveredOpenPanic(t, damagedDir, err, rec)

	// The SHARED gate was released: an exclusive acquisition must succeed
	// (a stuck reader gate would refuse it within gateWait).
	gate2, err := acquireGate(damagedDir, true)
	if err != nil {
		t.Fatalf("the gate must be released after a recovered read-only open panic: %v", err)
	}
	_ = gate2.release()
}
