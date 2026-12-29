package lexical

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"sync"

	"github.com/blevesearch/bleve/v2"
	"github.com/blevesearch/bleve/v2/analysis/analyzer/custom"
	"github.com/blevesearch/bleve/v2/analysis/lang/en"
	"github.com/blevesearch/bleve/v2/analysis/token/lowercase"
	"github.com/blevesearch/bleve/v2/analysis/tokenizer/unicode"
	"github.com/blevesearch/bleve/v2/index/scorch"
	"github.com/blevesearch/bleve/v2/index/upsidedown/store/boltdb"
	"github.com/blevesearch/bleve/v2/mapping"
)

// Field names used for the document mapping. Exported so callers can build
// queries against them if needed.
const (
	FieldContent  = "content"
	FieldFilePath = "file_path"
	FieldLanguage = "language"

	docType = "doc"
)

// Doc is an input document for the lexical index: Content is analyzed with the
// c0wrk_code analyzer; FilePath and Language are keyword fields for exact-match
// post-filtering. See specs/domains/workspace.md (Vector Index).
type Doc struct {
	ID       string
	FilePath string
	Language string
	Content  string
}

// Hit is a single query result from the lexical index.
type Hit struct {
	ID    string
	Score float32
	Rank  int
}

// Index is the minimal surface of a BM25-based lexical index.
type Index interface {
	Upsert(ctx context.Context, docs []Doc) error
	Delete(ctx context.Context, ids []string) error
	Query(ctx context.Context, q string, topK int) ([]Hit, error)
	Count() (uint64, error)
	Close() error
}

// ErrSegmentDamaged reports a malformed segment footer or a recovered Bleve
// panic. The index may be recovered by rebuilding it from scratch.
var ErrSegmentDamaged = errors.New("lexical index segment damaged")

// ErrIndexTerminated reports an operation on a handle the scorch error-storm
// terminal state closed (ADR-167) — or on one its owner already closed. It
// wraps ErrSegmentDamaged: a store its own background loops abandoned is
// damage the ADR-140 heal ladder may quarantine and rebuild, never a
// transient fault to retry.
var ErrIndexTerminated = fmt.Errorf("%w: index closed after a scorch background error storm", ErrSegmentDamaged)

// Open returns an Index backed by bleve at the given directory. The directory
// is created (with the index) if it does not already exist. The open runs
// under the directory's lock gate (exclusive): a busy gate — another live
// opener on this index, in this or another process — refuses with
// ErrLockBusy within gateWait instead of hanging on bbolt's unbounded file
// lock. The gate stays held until Close.
//
// A directory the error-storm terminal state marked (ADR-167) is QUARANTINED
// under that gate — its store removed, the gate sentinel kept — and rebuilt
// from scratch in place: the lexical index is a derived cache, so the
// rebuild is a fresh index the next indexing pass repopulates, never a
// reopen of the store its own background loops abandoned. Read-only opens
// are exempt: scorch starts no background loops there, so no storm can mark
// a directory on their account.
func Open(dir string) (Index, error) {
	if dir == "" {
		return nil, errors.New("lexical index dir must not be empty")
	}
	key := filepath.Clean(dir)
	_, statErr := os.Stat(dir)
	exists := statErr == nil
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return nil, fmt.Errorf("stat lexical index dir %s: %w", dir, statErr)
	}
	if !exists {
		// The gate sentinel lives inside the directory, so the directory must
		// exist before the gate is taken (bleve.New would create it later).
		// A mark without a directory is stale — some other repair (the
		// ADR-140 heal) already removed the store — and dies here.
		if err := os.MkdirAll(dir, 0o750); err != nil {
			return nil, fmt.Errorf("creating lexical index dir %s: %w", dir, err)
		}
		storms.clear(key)
	}
	gate, gateErr := acquireGate(dir, true)
	if gateErr != nil {
		return nil, fmt.Errorf("%s lexical index at %s: %w", openVerb(exists), dir, gateErr)
	}
	b := &bleveIndex{dir: dir, gate: gate, log: slog.Default()}
	if exists && storms.marked(key) {
		// Under the exclusive gate no other opener holds this directory.
		if qErr := quarantineStormDamaged(dir); qErr != nil {
			_ = gate.release()
			return nil, fmt.Errorf("quarantining the storm-damaged lexical index at %s: %w", dir, qErr)
		}
		storms.clear(key)
		asyncErrLogger().Warn("quarantined a storm-damaged lexical index; rebuilding it from scratch", "path", dir)
		exists = false // the store is gone: what remains of the open is a create
	}
	idx, err := b.openOrCreate(exists)
	if err != nil {
		_ = gate.release()
		return nil, fmt.Errorf("%s lexical index at %s: %w", openVerb(exists), dir, err)
	}
	b.idxMu.Lock()
	b.idx = idx
	b.idxMu.Unlock()
	if storms.attach(key, b) {
		// A storm tripped while this open was still constructing the index
		// (scorch starts its loops inside the constructor, before the handle
		// could be attached for the sink to close). The Error line is spent
		// and the mark stands: finish the terminal action here, on the
		// opener's goroutine, and refuse the handle. The close releases the
		// gate and keeps the mark for the next open's rebuild.
		_ = b.closeTerminated()
		return nil, fmt.Errorf("%s lexical index at %s: %w", openVerb(exists), dir, ErrIndexTerminated)
	}
	return b, nil
}

// openVerb names the open in its error: "opening" an existing store,
// "creating" a fresh one.
func openVerb(exists bool) string {
	if exists {
		return "opening"
	}
	return "creating"
}

// OpenReadOnly returns an Index over an EXISTING directory opened
// bleve-read-only (scorch config read_only: no persister, no merger, no
// writes). This is the shared-corpus reader mode (ADR-104): N attached
// workspace roots of one published snapshot corpus read the same on-disk
// lexical index concurrently while exactly zero of them may write it. The
// open runs under the directory's lock gate (SHARED — readers coexist with
// readers, as the concurrent-corpus-readers contract requires): a gate held
// exclusively by a writer — or stuck — refuses with ErrLockBusy within
// gateWait instead of hanging on bbolt. A missing directory is an error —
// published corpora always carry one.
func OpenReadOnly(dir string) (Index, error) {
	if dir == "" {
		return nil, errors.New("lexical index dir must not be empty")
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("opening read-only lexical index at %s: %w", dir, err)
	}
	gate, gateErr := acquireGate(dir, false)
	if gateErr != nil {
		return nil, fmt.Errorf("opening read-only lexical index at %s: %w", dir, gateErr)
	}
	b := &bleveIndex{dir: dir, gate: gate, log: slog.Default()}
	idx, err := b.openExisting(map[string]interface{}{"read_only": true})
	if err != nil {
		_ = gate.release()
		return nil, fmt.Errorf("opening read-only lexical index at %s: %w", dir, err)
	}
	b.idx = idx
	return b, nil
}

// openBleveGuarded runs one bleve constructor call under the recover
// pattern every Index operation carries: a panic out of the engine is
// converted to the typed segmentPanicError (op "open") instead of escaping
// the call. The caller releases the lock gate on the returned error
// exactly as it does for a plain open failure — the handle is dead either
// way, the same rule Close's guard applies on its panic path.
func openBleveGuarded(b *bleveIndex, open func() (bleve.Index, error)) (idx bleve.Index, err error) {
	defer func() {
		if r := recover(); r != nil {
			idx, err = nil, b.segmentPanicError("open", r)
		}
	}()
	return open()
}

// buildMapping constructs the c0wrk_code analyzer mapping: content analyzed,
// file_path and language keyword fields.
func buildMapping() (mapping.IndexMapping, error) {
	im := bleve.NewIndexMapping()

	err := im.AddCustomAnalyzer(AnalyzerName, map[string]interface{}{
		"type":      custom.Name,
		"tokenizer": unicode.Name,
		"token_filters": []string{
			CamelCaseFilterName,
			lowercase.Name,
			en.StopName,
		},
	})
	if err != nil {
		return nil, err
	}

	contentField := bleve.NewTextFieldMapping()
	contentField.Analyzer = AnalyzerName
	contentField.Store = false
	contentField.IncludeInAll = false
	contentField.IncludeTermVectors = false

	pathField := bleve.NewKeywordFieldMapping()
	pathField.Store = true
	pathField.IncludeInAll = false

	langField := bleve.NewKeywordFieldMapping()
	langField.Store = true
	langField.IncludeInAll = false

	docMapping := bleve.NewDocumentMapping()
	docMapping.AddFieldMappingsAt(FieldContent, contentField)
	docMapping.AddFieldMappingsAt(FieldFilePath, pathField)
	docMapping.AddFieldMappingsAt(FieldLanguage, langField)

	im.AddDocumentMapping(docType, docMapping)
	im.DefaultMapping = docMapping
	im.DefaultType = docType
	im.DefaultAnalyzer = AnalyzerName

	return im, nil
}

// bleveIndex is a thin wrapper around bleve.Index implementing Index. The
// gate stays held from the successful open until Close — the gate is the
// bounded replica of bbolt's own lock, so its lifetime must match the
// index's.
type bleveIndex struct {
	// idxMu guards idx and gate: the storm terminal state closes the handle
	// from its own goroutine (ADR-167), concurrently with the owner's Close
	// and with in-flight operations, so every read and the close's swap go
	// through it. No engine call is made under the lock.
	idxMu sync.RWMutex
	idx   bleve.Index
	gate  *lockGate
	dir   string
	// log reports recovered engine panics (segmentPanicError); nil falls
	// back to slog.Default(), mirroring the async-error default above.
	log *slog.Logger
}

// engine returns the live bleve handle, or nil once the index is closed —
// by its owner or by the storm terminal state. The nil check is what turns
// an operation racing that close into a typed error instead of a
// nil-pointer panic.
func (b *bleveIndex) engine() bleve.Index {
	b.idxMu.RLock()
	defer b.idxMu.RUnlock()
	return b.idx
}

// logger returns the index's logger, defaulting to slog.Default().
func (b *bleveIndex) logger() *slog.Logger {
	if b.log == nil {
		return slog.Default()
	}
	return b.log
}

// terminatedError is the typed verdict of an operation on a closed handle.
// It wraps ErrSegmentDamaged so the ADR-140 heal ladder treats a
// storm-terminated leg as proven store damage (quarantine + rebuild), and
// it logs nothing — the terminal state already produced its one Error line.
func (b *bleveIndex) terminatedError(op string) error {
	return fmt.Errorf("lexical %s at %s: %w", op, b.dir, ErrIndexTerminated)
}

func (b *bleveIndex) openExisting(options map[string]interface{}) (bleve.Index, error) {
	if err := checkZapFooters(b.dir); err != nil {
		return nil, err
	}
	return openBleveGuarded(b, func() (bleve.Index, error) {
		return bleve.OpenUsing(b.dir, options)
	})
}

// openOrCreate opens the existing store or creates a fresh index in the
// (empty) directory — the create the storm quarantine rebuilds into.
func (b *bleveIndex) openOrCreate(exists bool) (bleve.Index, error) {
	if exists {
		return b.openExisting(scorchOptions())
	}
	idxMapping, err := buildMapping()
	if err != nil {
		return nil, fmt.Errorf("building bleve mapping: %w", err)
	}
	// kvstore is scorch-ignored bookkeeping, but it lands in the persisted
	// index meta — keep boltdb.Name so the meta keeps the storage name
	// bleve.New wrote for every pre-existing index. The meta carries NO
	// persister options: every open re-reads them through a float64
	// round-trip that cannot carry math.MaxInt, so scorchOptions() is
	// applied per writer open instead (the runtime merge always wins).
	// The async-error callback name DOES ride the create config
	// (createScorchOptions): a plain string, so it round-trips the meta
	// losslessly, and without it a freshly created — or storm-rebuilt
	// (ADR-167) — index would run with no background-error sink at all.
	// The constructor runs under the same recover pattern the opens carry.
	return openBleveGuarded(b, func() (bleve.Index, error) {
		return bleve.NewUsing(b.dir, idxMapping, scorch.Name, boltdb.Name, createScorchOptions())
	})
}

// segmentPanicError converts a recovered panic value into the typed
// ErrSegmentDamaged error and reports the event (dir, op, panic value) at
// Error level. A panic out of bleve means the engine hit state it cannot
// interpret — a damaged or truncated segment being the usual cause — and
// any of Query/Upsert/Delete/Count/Close may raise it. Recovering here is
// what keeps the guarantee "the app keeps running when the index crashes":
// the caller gets an error instead of a dead process, and can recover by
// deleting the index directory and re-indexing.
func (b *bleveIndex) segmentPanicError(op string, r any) error {
	b.logger().Error("lexical index panic recovered", "dir", b.dir, "op", op, "panic", r)
	return fmt.Errorf("lexical %s at %s: %w: %v", op, b.dir, ErrSegmentDamaged, r)
}

func (b *bleveIndex) Upsert(ctx context.Context, docs []Doc) (err error) {
	// A panic raised below (a damaged segment inside the engine) must not
	// kill the process — convert it to ErrSegmentDamaged, see
	// segmentPanicError.
	defer func() {
		if r := recover(); r != nil {
			err = b.segmentPanicError("upsert", r)
		}
	}()
	if len(docs) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("lexical upsert cancelled: %w", err)
	}
	idx := b.engine()
	if idx == nil {
		return b.terminatedError("upsert")
	}
	batch := idx.NewBatch()
	for _, d := range docs {
		if d.ID == "" {
			continue
		}
		payload := map[string]interface{}{
			FieldContent:  d.Content,
			FieldFilePath: d.FilePath,
			FieldLanguage: d.Language,
		}
		if err := batch.Index(d.ID, payload); err != nil {
			return fmt.Errorf("batching lexical doc %s: %w", d.ID, err)
		}
	}
	if err := idx.Batch(batch); err != nil {
		return fmt.Errorf("committing lexical batch (%d docs): %w", len(docs), err)
	}
	return nil
}

func (b *bleveIndex) Delete(ctx context.Context, ids []string) (err error) {
	// Panic guard — see Upsert.
	defer func() {
		if r := recover(); r != nil {
			err = b.segmentPanicError("delete", r)
		}
	}()
	if len(ids) == 0 {
		return nil
	}
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("lexical delete cancelled: %w", err)
	}
	idx := b.engine()
	if idx == nil {
		return b.terminatedError("delete")
	}
	batch := idx.NewBatch()
	for _, id := range ids {
		if id == "" {
			continue
		}
		batch.Delete(id)
	}
	if err := idx.Batch(batch); err != nil {
		return fmt.Errorf("committing lexical delete batch (%d ids): %w", len(ids), err)
	}
	return nil
}

func (b *bleveIndex) Query(ctx context.Context, q string, topK int) (hits []Hit, err error) {
	// Panic guard — see Upsert. Query is the operation most likely to trip
	// over a damaged segment (postings are parsed from the loaded snapshot
	// only when a query walks them).
	defer func() {
		if r := recover(); r != nil {
			hits, err = nil, b.segmentPanicError("query", r)
		}
	}()
	if topK <= 0 {
		return nil, nil
	}
	if q == "" {
		return nil, nil
	}
	idx := b.engine()
	if idx == nil {
		return nil, b.terminatedError("query")
	}
	mq := bleve.NewMatchQuery(q)
	mq.SetField(FieldContent)
	mq.Analyzer = AnalyzerName

	req := bleve.NewSearchRequest(mq)
	req.Size = topK
	req.From = 0
	req.IncludeLocations = false
	req.Fields = nil

	res, err := idx.SearchInContext(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("lexical search: %w", err)
	}

	hits = make([]Hit, 0, len(res.Hits))
	for i, h := range res.Hits {
		hits = append(hits, Hit{
			ID:    h.ID,
			Score: float32(h.Score),
			Rank:  i + 1,
		})
	}
	return hits, nil
}

func (b *bleveIndex) Count() (n uint64, err error) {
	// Panic guard — see Upsert.
	defer func() {
		if r := recover(); r != nil {
			n, err = 0, b.segmentPanicError("count", r)
		}
	}()
	idx := b.engine()
	if idx == nil {
		return 0, b.terminatedError("count")
	}
	n, err = idx.DocCount()
	if err != nil {
		return 0, fmt.Errorf("lexical doc count: %w", err)
	}
	return n, nil
}

// Close releases the underlying bleve index and the lock gate. Idempotent
// and safe to race with the storm terminal state's own close (ADR-167): the
// handle swap under idxMu decides the one caller that closes the engine,
// every other caller finds nil and returns. Operations racing the close get
// ErrIndexTerminated instead of a nil-pointer panic. After it returns,
// further operations must not be called.
func (b *bleveIndex) Close() error {
	return b.close(false)
}

// closeTerminated is Close for a writer the storm terminal state ended: the
// same teardown, but a panic out of the engine is reported at Warn — the
// storm already produced its one Error line and marked the dir for the
// rebuild, so a teardown panic here adds evidence, not a second incident.
func (b *bleveIndex) closeTerminated() error {
	return b.close(true)
}

func (b *bleveIndex) close(terminated bool) (err error) {
	// Panic guard — see Upsert. Close walks the same on-disk segments the
	// queries do (scorch unpublishes, refcounts and unlocks them), so a
	// segment damaged enough to panic a query can panic the teardown too —
	// typically on the DEGRADE-fuse path, where a provably damaged index is
	// closed mid-incident (healDamagedLeg). The handle is dead either way:
	// the recover nils it and releases the gate under the same rule the
	// plain-error path below applies, so a half-closed index cannot keep
	// the directory locked forever.
	var gate *lockGate
	defer func() {
		if r := recover(); r != nil {
			if gate != nil {
				_ = gate.release()
				gate = nil
			}
			if terminated {
				b.logger().Warn("lexical index panic recovered while closing a storm-terminated index",
					"dir", b.dir, "op", "close", "panic", r)
				err = fmt.Errorf("lexical close at %s: %w: %v", b.dir, ErrSegmentDamaged, r)
				return
			}
			err = b.segmentPanicError("close", r)
		}
	}()
	// The swap is the idempotency point: whichever caller takes the handle
	// closes it; the others find nil and return.
	b.idxMu.Lock()
	idx := b.idx
	gate = b.gate
	b.idx, b.gate = nil, nil
	b.idxMu.Unlock()
	if idx == nil {
		gate = nil
		return nil
	}
	storms.detach(filepath.Clean(b.dir), b)
	err = idx.Close()
	gateErr := gate.release()
	gate = nil
	if err != nil {
		return fmt.Errorf("closing lexical index: %w", err)
	}
	return gateErr
}
