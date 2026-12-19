package vectorindex

import (
	"bytes"
	"context"
	"errors"
	"log"
	"log/slog"
	"strings"
	"sync"
	"testing"

	chromem "github.com/philippgille/chromem-go"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
	"github.com/v0lka/c0wrk/internal/teststack"
)

// errBoomLeg is the panic value the fakes below raise — a stand-in for the
// panics chromem/faiss or an engine below a leg can produce mid-search.
var errBoomLeg = errors.New("boom: engine index corrupt mid-search")

// legRecord is one captured log record with its structured attributes.
type legRecord struct {
	level slog.Level
	msg   string
	attrs map[string]string
}

// legRecHandler is a test slog.Handler capturing whole records — the leg
// guard reports leg/panic as structured attributes, and the deliberately
// triggered diagnostics are asserted at their source instead of leaking
// into the test output.
type legRecHandler struct {
	mu      sync.Mutex
	records []legRecord
}

func (h *legRecHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *legRecHandler) Handle(_ context.Context, r slog.Record) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	cr := legRecord{level: r.Level, msg: r.Message, attrs: make(map[string]string)}
	r.Attrs(func(a slog.Attr) bool {
		cr.attrs[a.Key] = a.Value.String()
		return true
	})
	h.records = append(h.records, cr)
	return nil
}

func (h *legRecHandler) WithAttrs([]slog.Attr) slog.Handler { return h }

func (h *legRecHandler) WithGroup(string) slog.Handler { return h }

func (h *legRecHandler) snapshot() []legRecord {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]legRecord, len(h.records))
	copy(out, h.records)
	return out
}

// TestGuardLeg_PanicBecomesLegError pins the guard contract: a panic inside
// a leg body degrades into a plain error naming the leg and carrying the
// panic value, reported once at Error level — and the caller survives.
func TestGuardLeg_PanicBecomesLegError(t *testing.T) {
	rec := &legRecHandler{}
	s := &Service{logger: slog.New(rec)}

	err := s.guardLeg("vector", func() error { panic(errBoomLeg) })

	if err == nil {
		t.Fatal("expected an error, got nil")
	}
	if !strings.Contains(err.Error(), "vector") {
		t.Fatalf("error must name the leg, got %q", err.Error())
	}
	if !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("error must carry the panic value, got %q", err.Error())
	}
	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("expected exactly 1 log record, got %d: %+v", len(records), records)
	}
	r := records[0]
	if r.level != slog.LevelError {
		t.Fatalf("log level = %v, want Error", r.level)
	}
	if r.msg != "panic recovered in hybrid search leg" {
		t.Fatalf("log message = %q", r.msg)
	}
	if r.attrs["leg"] != "vector" || r.attrs["panic"] != errBoomLeg.Error() {
		t.Fatalf("log attrs = %+v", r.attrs)
	}
}

// TestGuardLeg_PassthroughError pins the non-panic path: a leg error the
// engine returned normally passes through untouched and logs nothing.
func TestGuardLeg_PassthroughError(t *testing.T) {
	rec := &legRecHandler{}
	s := &Service{logger: slog.New(rec)}
	sentinel := errors.New("query failed normally")

	err := s.guardLeg("lexical", func() error { return sentinel })

	if !errors.Is(err, sentinel) {
		t.Fatalf("errors.Is(err, sentinel) = false, err = %v", err)
	}
	if records := rec.snapshot(); len(records) != 0 {
		t.Fatalf("no log expected on the passthrough path, got %+v", records)
	}
}

// TestGuardLeg_PanicInLegGoroutineDoesNotKillProcess mirrors the exact
// goroutine shape hybridSearchRRF uses for its legs: the recover must work
// in the panicking goroutine, so the WaitGroup still releases and the
// calling test survives.
func TestGuardLeg_PanicInLegGoroutineDoesNotKillProcess(t *testing.T) {
	rec := &legRecHandler{}
	s := &Service{logger: slog.New(rec)}

	var (
		wg  sync.WaitGroup
		err error
	)
	wg.Add(1)
	go func() {
		defer wg.Done()
		err = s.guardLeg("corpus-vector", func() error { panic(errBoomLeg) })
	}()
	wg.Wait()

	if err == nil || !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("leg goroutine must degrade the panic into an error, got %v", err)
	}
	if records := rec.snapshot(); len(records) != 1 {
		t.Fatalf("expected exactly 1 log record from the goroutine's recover, got %d", len(records))
	}
	// Reaching this line proves the panic did not kill the process.
}

// TestGuardLeg_NilLoggerStillRecovers covers the fallback: a Service whose
// logger was never set (tests constructing the struct directly) must still
// recover and return the typed leg error. slog.Default() writes through the
// log package, so the report is captured the same way the damaged-segment
// test captures bleve's std-log notices.
func TestGuardLeg_NilLoggerStillRecovers(t *testing.T) {
	s := &Service{} // logger nil

	prev := log.Writer()
	var captured bytes.Buffer
	log.SetOutput(&captured)
	t.Cleanup(func() { log.SetOutput(prev) })

	err := s.guardLeg("lexical", func() error { panic(errBoomLeg) })

	if err == nil || !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("expected the typed leg error, got %v", err)
	}
	out := captured.String()
	if !strings.Contains(out, "panic recovered in hybrid search leg") ||
		!strings.Contains(out, "lexical") ||
		!strings.Contains(out, errBoomLeg.Error()) {
		t.Fatalf("default-logger report incomplete, got %q", out)
	}
}

// panickingLexical is a lexical.Index fake whose Query panics, standing in
// for a bleve engine blow-up inside the lexical leg. Embedding is safe here:
// lexical.Index declares no method named "Index". Count returns a non-zero
// count so the hybrid mode resolution keeps the lexical leg alive.
type panickingLexical struct {
	lexical.Index
}

func (panickingLexical) Count() (uint64, error) { return 3, nil }

func (panickingLexical) Query(context.Context, string, int) ([]lexical.Hit, error) {
	panic(errBoomLeg)
}

// Close must not hit the embedded (nil) interface: the repair fixture's
// cleanup closes the working store, which closes ps.lexical.
func (panickingLexical) Close() error { return nil }

// TestHybridSearchRRF_PanickingLexicalLegDegradesToError drives the real
// hybridSearchRRF: an empty in-memory chromem collection (vector leg
// skipped) and a lexical leg whose engine panics must yield a leg ERROR,
// not a crashed process.
func TestHybridSearchRRF_PanickingLexicalLegDegradesToError(t *testing.T) {
	rec := &legRecHandler{}
	s := &Service{
		logger:       slog.New(rec),
		hybridConfig: ResolveHybridConfig(HybridConfig{}),
		maxFileSize:  1 << 20,
		maxChunkSize: 4096,
	}
	col, err := chromem.NewDB().CreateCollection("hybrid-panic-test", nil,
		func(context.Context, string) ([]float32, error) { return []float32{0.1, 0.2}, nil })
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	s.current = &projectState{
		collection:    col,
		lexical:       panickingLexical{},
		workspaceRoot: t.TempDir(),
	}

	hits, err := s.hybridSearchRRF(
		context.Background(), col, s.current.lexical, false, "needle", 5, "", nil,
		newContentResolver(s.maxFileSize, s.maxChunkSize), nil,
	)

	if err == nil {
		t.Fatalf("expected an error from the panicking lexical leg, got hits=%d", len(hits))
	}
	if !strings.Contains(err.Error(), "lexical") || !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("error must name the lexical leg and carry the panic value, got %q", err.Error())
	}
	if hits != nil {
		t.Fatalf("hits must be nil on a leg error, got %d", len(hits))
	}
	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("expected exactly 1 guard log record, got %d: %+v", len(records), records)
	}
	if records[0].attrs["leg"] != "lexical" {
		t.Fatalf("guard log leg = %q, want lexical", records[0].attrs["leg"])
	}
	// Reaching this line proves the panicking leg did not kill the process.
}

// TestLexicalOnlySearch_PanickingOverlayLegDegradesToError drives the
// lexical-only path's leg guard (the mode-independent coverage): an overlay
// lexical leg whose engine PANICS must degrade into that leg's error
// through the public search — not kill the process. A panic is not a store
// verdict: nothing is quarantined, the fuse streaks stay at zero.
func TestLexicalOnlySearch_PanickingOverlayLegDegradesToError(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	_, snapLex, _ := assertNativeCorpusShape(t, f, key)

	bindOverlayLexical(t, svc, panickingLexical{})

	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeLexical})
	if err == nil {
		t.Fatalf("expected an error from the panicking overlay lexical leg, got hits=%d", len(res))
	}
	if !strings.Contains(err.Error(), "lexical") || !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("error must name the lexical leg and carry the panic value, got %q", err.Error())
	}
	if errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatal("a leg panic is not a store verdict — it must not carry the damage sentinel")
	}

	// A panic proves nothing about either store: no quarantine ran, both
	// stores survive intact.
	if !pathExists(snapLex) {
		t.Error("a leg panic must not quarantine the corpus artifacts")
	}
	if !pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("a leg panic must not quarantine the overlay store")
	}
	svc.mu.RLock()
	cStreak := svc.current.corpusLexDamageStreak.Load()
	oStreak := svc.current.overlayLexDamageStreak.Load()
	attached := svc.current.corpus != nil && svc.current.corpus.key == key
	svc.mu.RUnlock()
	if cStreak != 0 || oStreak != 0 {
		t.Errorf("a leg panic must not count toward the fuse (corpus=%d overlay=%d)", cStreak, oStreak)
	}
	if !attached {
		t.Error("a leg panic must not release the corpus binding")
	}
	// Reaching this line proves the panicking leg did not kill the process.
}

// TestLexicalOnlySearch_PanickingCorpusLegDegradesToError is the corpus
// twin: the corpus lexical candidates (the bleve query AND the chromem
// enrichment inside them) run under the leg guard on the lexical-only
// path, so a panic degrades into the corpus leg's error — with the same
// "a panic is not a verdict" no-quarantine rule.
func TestLexicalOnlySearch_PanickingCorpusLegDegradesToError(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	_, snapLex, _ := assertNativeCorpusShape(t, f, key)

	bindCorpusLexical(t, svc, key, panickingLexical{})

	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeLexical})
	if err == nil {
		t.Fatalf("expected an error from the panicking corpus lexical leg, got hits=%d", len(res))
	}
	if !strings.Contains(err.Error(), "corpus-lexical") || !strings.Contains(err.Error(), errBoomLeg.Error()) {
		t.Fatalf("error must name the corpus-lexical leg and carry the panic value, got %q", err.Error())
	}
	if errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatal("a leg panic is not a store verdict — it must not carry the damage sentinel")
	}
	if !pathExists(snapLex) || !pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("a leg panic must not quarantine either store")
	}
	// Reaching this line proves the panicking leg did not kill the process.
}

// aggPanicFixture builds a hand-bound service over an in-memory chromem
// collection holding ONE content-less document: the vector legs return a
// hit whose Content is empty, so the search's post-fusion hydration calls
// into the content resolver — the seam the aggregate-phase panic tests
// below blow up.
func aggPanicFixture(t *testing.T) (*Service, *chromem.Collection, *legRecHandler) {
	t.Helper()
	rec := &legRecHandler{}
	s := &Service{
		logger:       slog.New(rec),
		hybridConfig: ResolveHybridConfig(HybridConfig{}),
		maxFileSize:  1 << 20,
		maxChunkSize: 4096,
	}
	col, err := chromem.NewDB().CreateCollection("aggregate-panic-test", nil,
		func(context.Context, string) ([]float32, error) { return []float32{0.1, 0.2}, nil })
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	if err := col.AddDocument(context.Background(), chromem.Document{
		ID:        "d:0",
		Metadata:  map[string]string{"file_path": "/p/d.go", "language": "go"},
		Embedding: []float32{0.1, 0.2}, // content-less commit: the empty Content drives the hydration path
		Content:   "",
	}); err != nil {
		t.Fatalf("AddDocument: %v", err)
	}
	s.current = &projectState{collection: col, workspaceRoot: t.TempDir()}
	return s, col, rec
}

// assertAggregateLegDegrade pins the shared assertions of the aggregate
// guard tests: the panic surfaces as a leg error naming the aggregate leg
// and carrying the panic value, reported once at Error level — and the
// process survived. A nil *contentResolver is the deterministic blow-up:
// the hydration of a content-less hit derefs the receiver (fileLines takes
// the resolver's mutex) — the same "engine below the enrichment panicked"
// class the leg guards exist for.
func assertAggregateLegDegrade(t *testing.T, err error, rec *legRecHandler) {
	t.Helper()
	if err == nil {
		t.Fatal("expected an error from the panicking aggregate phase, got nil")
	}
	if !strings.Contains(err.Error(), "aggregate") || !strings.Contains(err.Error(), "nil pointer dereference") {
		t.Fatalf("error must name the aggregate leg and carry the panic value, got %q", err.Error())
	}
	if errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatal("an aggregate-phase panic is not a store verdict — it must not carry the damage sentinel")
	}
	records := rec.snapshot()
	if len(records) != 1 {
		t.Fatalf("expected exactly 1 guard log record, got %d: %+v", len(records), records)
	}
	if records[0].level != slog.LevelError {
		t.Fatalf("guard log level = %v, want Error", records[0].level)
	}
	if records[0].attrs["leg"] != "aggregate" {
		t.Fatalf("guard log leg = %q, want aggregate", records[0].attrs["leg"])
	}
	// Reaching this line proves the panicking phase did not kill the process.
}

// TestHybridSearchRRF_PanickingAggregateTailDegradesToError pins the RRF
// path's post-fusion containment: the aggregation + hydration that follow
// the leg goroutines run under the aggregate guard too, so a panic in the
// enrichment/hydration phase (the same chromem + content-resolver engines
// the leg closures guard) degrades into a leg error instead of unwinding
// the process. Without it, the containment perimeter for the identical
// work differed by search mode.
func TestHybridSearchRRF_PanickingAggregateTailDegradesToError(t *testing.T) {
	// The nil-resolver hydration below is a real hardware fault: recovering
	// one on Windows runs the OS exception dispatch below SP, so pre-grow
	// the stack first (golang/go#81238; specs/domains/testing.md).
	teststack.GrowForRecoveredFault()
	s, col, rec := aggPanicFixture(t)

	hits, err := s.hybridSearchRRF(
		context.Background(), col, nil, false, "needle", 5, "", nil,
		nil, // (*contentResolver)(nil): the hydration deref panics mid-tail
		nil,
	)

	assertAggregateLegDegrade(t, err, rec)
	if hits != nil {
		t.Fatalf("hits must be nil on an aggregate-phase error, got %d", len(hits))
	}
}

// TestVectorOnlySearch_PanickingHydrationTailDegradesToError pins the
// vector-only path's tail: the per-hit filter and the post-trim hydration
// run under the same aggregate guard, so the mode's containment matches
// the RRF path's.
func TestVectorOnlySearch_PanickingHydrationTailDegradesToError(t *testing.T) {
	// Real hardware fault below (nil resolver): pre-grow the stack so the
	// Windows exception dispatch of its recovery stays in-bounds
	// (golang/go#81238; specs/domains/testing.md).
	teststack.GrowForRecoveredFault()
	s, col, rec := aggPanicFixture(t)

	hits, err := s.vectorOnlySearch(
		context.Background(), col, "needle", 5, "", nil,
		nil, // (*contentResolver)(nil): the hydration deref panics mid-tail
		nil,
	)

	assertAggregateLegDegrade(t, err, rec)
	if hits != nil {
		t.Fatalf("hits must be nil on an aggregate-phase error, got %d", len(hits))
	}
}
