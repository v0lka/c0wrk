package vectorindex

// ADR-166 acceptance tests (delta corpus assembly from the nearest
// published snapshot):
//
//  1. EQUIVALENCE — a delta-built corpus and a fully built one over the
//     same tree carry byte-identical occurrence rows, equal header counts,
//     and identical top-K results in every search mode; the delta's lexical
//     leg is pruned (removed/old markers leave the index) and its partial v1
//     leg is stripped;
//  2. WORK — a one-file commit's delta build embeds at most a quarter of the
//     chunks the full build over the same tree embeds (synthetic fixture, fake
//     embedder; the wall-clock share is logged, never asserted);
//  3. FALLBACK — no base, a chunker-fingerprint mismatch, a failed clone and
//     a diff with nothing to carry each produce a FULL build (delta_from
//     absent) whose corpus is complete;
//  4. NEAREST — the base is the newest publication by created_at, a
//     refs/-referenced one winning a tie, handed out under its build lease.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
	"github.com/v0lka/c0wrk/internal/gittest"
	"github.com/v0lka/fl1nt/safeio"
)

// deltaHarness is one shared-store fixture for the delta tests: a real git
// repository on main, a storage root, a corpus registry, and per-attach
// counting services. Several storages may view one repository (forkStorage)
// so the same commit can be built by different paths.
type deltaHarness struct {
	repo     *gittest.Repo
	root     string
	storage  string
	registry *CorpusRegistry
	t        *testing.T
}

// newDeltaHarness builds the fixture with files committed on main.
func newDeltaHarness(t *testing.T, files map[string]string) *deltaHarness {
	t.Helper()
	root := filepath.Join(t.TempDir(), "repo")
	repo := gittest.InitRepo(t, root, "fixture\n")
	for name, content := range files {
		repo.Write(t, name, content)
	}
	repo.Git(t, "add", ".")
	repo.Git(t, "commit", "-m", "fixture files")
	return newDeltaHarnessOver(t, repo, filepath.Join(t.TempDir(), "vector_index"))
}

// newDeltaHarnessOver binds a fresh storage root and registry to an
// existing repository.
func newDeltaHarnessOver(t *testing.T, repo *gittest.Repo, storage string) *deltaHarness {
	t.Helper()
	h := &deltaHarness{repo: repo, root: repo.Root, storage: storage, registry: NewCorpusRegistry(nil), t: t}
	t.Cleanup(func() { h.registry.Close() })
	return h
}

// forkStorage returns a second harness over the same repository with its own
// storage root — the "build the same commit another way" fixture.
func (h *deltaHarness) forkStorage() *deltaHarness {
	h.t.Helper()
	return newDeltaHarnessOver(h.t, h.repo, filepath.Join(h.t.TempDir(), "vector_index"))
}

// deltaFile renders one fixture file: a marker line plus numbered lines to
// `lines` total, WITHOUT a trailing newline (linesChunker splits on "\n", so
// a trailing one would add an empty final chunk whenever lines % 4 == 0).
// The numbered lines do not repeat the marker, so a marker query hits
// exactly the file's first chunk — non-tied lexical scores where the test
// compares result order.
func deltaFile(marker string, lines int) string {
	parts := make([]string, 0, lines)
	parts = append(parts, "package main", "", "// "+marker)
	for i := 4; i <= lines; i++ {
		parts = append(parts, fmt.Sprintf("line %02d", i))
	}
	return strings.Join(parts, "\n")
}

// newService builds a Service on the harness registry with a counting
// embedder; chunkerFP overrides the service's chunker fingerprint.
func (h *deltaHarness) newService(chunkerFP string, counter *embedCounter) *Service {
	h.t.Helper()
	ef := func(ctx context.Context, text string) ([]float32, error) {
		if counter != nil {
			counter.mu.Lock()
			counter.texts = append(counter.texts, text)
			counter.mu.Unlock()
		}
		return fakeEmbeddingFunc()(ctx, text)
	}
	cfg := ServiceConfig{
		EmbeddingFunc:             ef,
		EmbeddingCacheFingerprint: "fp-delta",
		Corpus:                    h.registry,
	}
	if chunkerFP != "" {
		cfg.ChunkerFingerprint = chunkerFP
	}
	svc, err := NewService(cfg)
	if err != nil {
		h.t.Fatalf("NewService: %v", err)
	}
	h.t.Cleanup(func() { _ = svc.Close() })
	return svc
}

// newIndexer builds an Indexer whose chunker yields several chunks per file
// (the production shape the occurrence rows and the count rule exercise).
func (h *deltaHarness) newIndexer(svc *Service) *Indexer {
	h.t.Helper()
	return NewIndexer(IndexerConfig{Service: svc, ChunkFn: linesChunker, HashFn: fakeHashFunc})
}

// attach drives the production attach of the harness root: project, root
// binding, snapshot attach (corpus ensure included) and the reconciliation
// pass.
func (h *deltaHarness) attach(svc *Service, idx *Indexer) error {
	if err := svc.SetProject("delta", h.storage); err != nil {
		return err
	}
	svc.SetWorkspaceRoot(h.root)
	if err := idx.AttachSnapshot(context.Background(), h.root, "main"); err != nil {
		return err
	}
	return idx.IndexIncremental(context.Background(), h.root)
}

// commit writes/removes files and commits them on main.
func (h *deltaHarness) commit(message string, writes map[string]string, removes []string) {
	h.t.Helper()
	for name, content := range writes {
		h.repo.Write(h.t, name, content)
	}
	for _, name := range removes {
		if err := os.Remove(filepath.Join(h.root, filepath.FromSlash(name))); err != nil {
			h.t.Fatalf("removing %s: %v", name, err)
		}
	}
	h.repo.Git(h.t, "add", "-A")
	h.repo.Git(h.t, "commit", "-m", message)
}

// headKey is the snapshot key of the repository's HEAD.
func (h *deltaHarness) headKey() string {
	h.t.Helper()
	oid, err := CurrentCommit(context.Background(), h.root)
	if err != nil || oid == "" {
		h.t.Fatalf("resolving HEAD: oid=%q err=%v", oid, err)
	}
	return snapshotKey(oid)
}

// genDir is the storage's current §3 generation directory.
func (h *deltaHarness) genDir() string {
	h.t.Helper()
	dir, _, ok := readCurrentGeneration(h.storage)
	if !ok {
		h.t.Fatal("fixture sanity: the storage adopted no §3 generation")
	}
	return dir
}

// table loads a snapshot's §3 publication (rows + header).
func (h *deltaHarness) table(key string) ([]occurrenceRow, *snapshotTable) {
	h.t.Helper()
	rows, header, err := loadSnapshotTable(h.genDir(), key)
	if err != nil {
		h.t.Fatalf("loading the §3 table of %s: %v", key, err)
	}
	return rows, header
}

// manifest loads a snapshot's v1 publication record.
func (h *deltaHarness) manifest(key string) *CorpusManifest {
	h.t.Helper()
	m := readCorpusManifest(branchRootPath(h.storage, key))
	if m == nil {
		h.t.Fatalf("corpus.json of %s is absent", key)
	}
	return m
}

// hits runs one search and returns its results in a tie-stable order — by
// score descending, then by occurrence — as (tuple, score) pairs. Equal
// scores (tied BM25 hits, identical vectors) have no inherent order: bleve
// iterates them in segment order, which depends on how the index was
// assembled (a clone plus new segments vs one build), so the comparison is
// over the tie-stable order, not the engine's.
func (h *deltaHarness) hits(svc *Service, query string, mode SearchMode) (tuples []string, scores []float32) {
	h.t.Helper()
	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: query, TopK: 10, Mode: mode})
	if err != nil {
		h.t.Fatalf("search %q (%v): %v", query, mode, err)
	}
	type hit struct {
		tuple string
		score float32
	}
	sorted := make([]hit, 0, len(res))
	for _, r := range res {
		sorted = append(sorted, hit{fmt.Sprintf("%s:%d-%d", relPathFromAbs(h.root, r.FilePath), r.StartLine, r.EndLine), r.Score})
	}
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].score != sorted[j].score {
			return sorted[i].score > sorted[j].score
		}
		return sorted[i].tuple < sorted[j].tuple
	})
	tuples = make([]string, 0, len(sorted))
	scores = make([]float32, 0, len(sorted))
	for _, s := range sorted {
		tuples = append(tuples, s.tuple)
		scores = append(scores, s.score)
	}
	return tuples, scores
}

// assertSameHits compares two tie-stable result lists. Results whose score
// is strictly above the list's minimum are TIE-FREE and must match exactly
// — same tuples, same order, equal scores. The trailing group sharing the
// minimum score is compared by size and score only: inside a tie the
// engine's order (and, under hybrid RRF, the exact rank-derived sum) is a
// property of how the index was assembled, not of the corpus — a clone plus
// new bleve segments iterates a tie group in another order than one build
// does, exactly as two full builds would.
func assertSameHits(t *testing.T, what string, tuplesA, tuplesB []string, scoresA, scoresB []float32) {
	t.Helper()
	if len(tuplesA) != len(tuplesB) {
		t.Errorf("%s: delta returned %d results %v, full %d %v", what, len(tuplesA), tuplesA, len(tuplesB), tuplesB)
		return
	}
	if len(tuplesA) == 0 {
		return
	}
	const tieTolerance float32 = 1e-3
	minA, minB := scoresA[len(scoresA)-1], scoresB[len(scoresB)-1]
	if d := minA - minB; d > tieTolerance || d < -tieTolerance {
		t.Errorf("%s: minimum score %g (delta) vs %g (full)", what, minA, minB)
		return
	}
	tieFree := func(scores []float32, floor float32) int {
		for i, s := range scores {
			if s-floor <= tieTolerance {
				return i
			}
		}
		return len(scores)
	}
	cutA, cutB := tieFree(scoresA, minA), tieFree(scoresB, minB)
	if cutA != cutB {
		t.Errorf("%s: %d tie-free results (delta) vs %d (full)", what, cutA, cutB)
		return
	}
	for i := 0; i < cutA; i++ {
		if tuplesA[i] != tuplesB[i] {
			t.Errorf("%s: tie-free result %d is %s (delta) vs %s (full)", what, i, tuplesA[i], tuplesB[i])
			continue
		}
		if d := scoresA[i] - scoresB[i]; d > 1e-5 || d < -1e-5 {
			t.Errorf("%s: result %d (%s) scores %g (delta) vs %g (full)", what, i, tuplesA[i], scoresA[i], scoresB[i])
		}
	}
}

// embedsPerChunk measures the embedder calls per chunk of a full build in
// THIS fixture: a service without a BatchEmbedder embeds every chunk twice
// (chromem's content-bearing commit plus the §3 shadow embed), the
// production batch path once — the delta test asserts the delta's share of
// whatever a full build costs, never a hard-coded factor.
func embedsPerChunk(t *testing.T, counter *embedCounter, chunks int) int {
	t.Helper()
	if chunks == 0 || counter.count()%chunks != 0 {
		t.Fatalf("fixture sanity: %d embedder calls over %d chunks is not a whole per-chunk factor", counter.count(), chunks)
	}
	return counter.count() / chunks
}

// rewriteTableCreatedAt rewrites a published header's created_at in place —
// the test's clock for the nearest-by-created_at ranking.
func (h *deltaHarness) rewriteTableCreatedAt(key, created string) {
	h.t.Helper()
	path := filepath.Join(snapshotDir(h.genDir(), key), snapshotTableName)
	data, err := safeio.ReadFile(path)
	if err != nil {
		h.t.Fatalf("reading %s: %v", path, err)
	}
	var header map[string]any
	if err := json.Unmarshal(data, &header); err != nil {
		h.t.Fatalf("decoding %s: %v", path, err)
	}
	header["created_at"] = created
	data, _ = json.MarshalIndent(header, "", "  ")
	if err := safeio.WriteFileAtomic(path, data, 0o644); err != nil {
		h.t.Fatalf("rewriting %s: %v", path, err)
	}
}

// chunksOf is the number of chunks linesChunker produces for a fixture file.
func chunksOf(content string) int {
	chunks, err := linesChunker("", []byte(content), 0, 0)
	if err != nil {
		panic(err)
	}
	return len(chunks)
}

// TestDeltaCorpus_EquivalentToFullBuild_RowsAndTopK pins criterion 1: a
// delta from the previous commit and a full build over the same new commit
// publish the same corpus — byte-identical occurrence rows, equal header
// counts, identical top-K in every mode — while the delta indexed only the
// changed files, pruned the superseded lexical entries, stamped delta_from
// in both records, and stripped its partial v1 leg.
func TestDeltaCorpus_EquivalentToFullBuild_RowsAndTopK(t *testing.T) {
	kept := deltaFile("keptmarker sharedmarker", 9)
	edited := deltaFile("oldedgemarker", 9)     // 3 chunks
	editedNew := deltaFile("newedgemarker", 13) // 4 chunks
	gone := deltaFile("zetaunique", 5)          // 2 chunks
	added := deltaFile("freshmarker", 7)        // 2 chunks
	// other.go's first chunk carries the shared marker too, in a longer
	// field: the two "sharedmarker" hits score differently under BM25, so
	// the lexical leg — and the hybrid fusion over it — has no tie whose
	// order could depend on how the index was assembled.
	hA := newDeltaHarness(t, map[string]string{
		"a/kept.go":   kept,
		"b/edit.go":   edited,
		"c/gone.go":   gone,
		"d/other.go":  "package main\n\n// othermarker sharedmarker plus extra tokens for a longer field\n" + strings.Join([]string{"line 04", "line 05", "line 06", "line 07", "line 08"}, "\n"),
		"e/nested.go": deltaFile("nestedmarker", 6),
	})

	// C1: the base corpus, built fully.
	svcA1 := hA.newService("", nil)
	if err := hA.attach(svcA1, hA.newIndexer(svcA1)); err != nil {
		t.Fatalf("attach at C1: %v", err)
	}
	key1 := hA.headKey()
	if _, header := hA.table(key1); header.DeltaFrom != "" {
		t.Fatalf("C1 was built by a delta from %q; a first corpus is a full build", header.DeltaFrom)
	}
	if m := hA.manifest(key1); m.DeltaFrom != "" {
		t.Fatalf("C1 corpus.json carries delta_from %q; want none", m.DeltaFrom)
	}

	// C2: one edit, one addition, one deletion.
	hA.commit("edit, add, delete", map[string]string{"b/edit.go": editedNew, "f/new.go": added}, []string{"c/gone.go"})
	key2 := hA.headKey()

	// The same commit, built the other way: a second storage with no base.
	// Its embedder is counted too — the per-chunk factor of a full build in
	// this fixture (see embedsPerChunk).
	hB := hA.forkStorage()
	counterFull := &embedCounter{}
	svcB := hB.newService("", counterFull)
	if err := hB.attach(svcB, hB.newIndexer(svcB)); err != nil {
		t.Fatalf("full attach at C2: %v", err)
	}

	// The delta: a fresh service over the first storage carries from C1.
	counter := &embedCounter{}
	svcA2 := hA.newService("", counter)
	if err := hA.attach(svcA2, hA.newIndexer(svcA2)); err != nil {
		t.Fatalf("delta attach at C2: %v", err)
	}
	rowsA, headerA := hA.table(key2)
	if headerA.DeltaFrom != key1 {
		t.Errorf("table.json delta_from = %q, want the base %q", headerA.DeltaFrom, key1)
	}
	if m := hA.manifest(key2); m.DeltaFrom != key1 {
		t.Errorf("corpus.json delta_from = %q, want the base %q", m.DeltaFrom, key1)
	}
	rowsB, headerB := hB.table(key2)
	if headerB.DeltaFrom != "" || hB.manifest(key2).DeltaFrom != "" {
		t.Errorf("the base-less storage built by a delta (%q / %q); want a full build", headerB.DeltaFrom, hB.manifest(key2).DeltaFrom)
	}

	// Only the changed files were embedded: the edited file's new version
	// and the added file — never the carried ones (by count AND by text).
	factor := embedsPerChunk(t, counterFull, headerB.Chunks)
	changedChunks := chunksOf(editedNew) + chunksOf(added)
	if n := counter.count(); n != factor*changedChunks {
		t.Errorf("delta build embedded %d texts; want %d (%d per chunk × the %d chunks of the changed files only)", n, factor*changedChunks, factor, changedChunks)
	}
	counter.mu.Lock()
	for _, text := range counter.texts {
		for _, carried := range []string{"keptmarker", "othermarker", "nestedmarker"} {
			if strings.Contains(text, carried) {
				t.Errorf("the delta embedded a carried file's chunk (%q): %q", carried, text)
			}
		}
	}
	counter.mu.Unlock()

	// Occurrence rows: byte-identical.
	if !bytes.Equal(encodeOccurrenceTab(rowsA), encodeOccurrenceTab(rowsB)) {
		t.Errorf("occurrence rows differ between the delta and the full build:\n delta:\n%s\n full:\n%s",
			encodeOccurrenceTab(rowsA), encodeOccurrenceTab(rowsB))
	}
	if headerA.Files != headerB.Files || headerA.Chunks != headerB.Chunks || headerA.UniqueChunks != headerB.UniqueChunks || headerA.ChunkBytes != headerB.ChunkBytes {
		t.Errorf("header counts differ: delta %+v vs full %+v", *headerA, *headerB)
	}
	if headerA.ChunkerFP != headerB.ChunkerFP || headerA.IgnoreFP != headerB.IgnoreFP {
		t.Errorf("header fingerprints differ: delta %q/%q vs full %q/%q", headerA.ChunkerFP, headerA.IgnoreFP, headerB.ChunkerFP, headerB.IgnoreFP)
	}
	if m := hA.manifest(key2); len(m.Files) != headerA.Files {
		t.Errorf("corpus.json lists %d files; table.json %d — the seeded sidecar must cover every file", len(m.Files), headerA.Files)
	}
	// The base stayed immutable.
	if _, header1 := hA.table(key1); header1.DeltaFrom != "" || header1.Files != 6 {
		t.Errorf("the base corpus changed under the delta: %+v", *header1)
	}
	// The partial v1 leg is gone; corpus.json (the provenance record) and
	// manifest.json stay. chromem names a collection directory hash2hex(name)
	// — the 8-hex shape isLegacyCollectionDirName recognises — so the probe
	// is the DB root's entry list, not a directory named after the collection
	// (which chromem never creates, making that probe vacuous).
	rootEntries, err := os.ReadDir(branchRootPath(hA.storage, key2))
	if err != nil {
		t.Fatalf("reading the delta's v1 branch root: %v", err)
	}
	seen := make(map[string]bool, len(rootEntries))
	for _, e := range rootEntries {
		seen[e.Name()] = true
		if isLegacyCollectionDirName(e.Name()) || filepath.Ext(e.Name()) == ".gob" {
			t.Errorf("the delta's partial chromem leg survived publication: %s", e.Name())
		}
	}
	for _, keep := range []string{corpusManifestName, storeGenerationManifestName} {
		if !seen[keep] {
			t.Errorf("the delta's v1 branch root lost %s; the strip must keep it", keep)
		}
	}

	// Top-K equivalence in every mode, plus the lexical prune: the removed
	// file's marker and the edited file's OLD marker are gone from the
	// delta's cloned leg exactly as they never existed in the full build.
	// The multi-hit queries are tie-free by construction (see the fixture);
	// "line" — a hit in every chunk — is compared in vector mode only, where
	// the cosines differ, because its lexical leg is one tie group.
	for _, mode := range []SearchMode{ModeHybrid, ModeVector, ModeLexical} {
		queries := []string{"keptmarker", "newedgemarker", "freshmarker", "sharedmarker", "oldedgemarker", "zetaunique"}
		if mode == ModeVector {
			queries = append(queries, "line")
		}
		for _, q := range queries {
			tuplesA, scoresA := hA.hits(svcA2, q, mode)
			tuplesB, scoresB := hB.hits(svcB, q, mode)
			assertSameHits(t, fmt.Sprintf("mode %v query %q", mode, q), tuplesA, tuplesB, scoresA, scoresB)
		}
	}
	if tuplesA, _ := hA.hits(svcA2, "sharedmarker", ModeLexical); len(tuplesA) != 2 {
		t.Errorf("sharedmarker lexical hits = %v; want the two carrying files", tuplesA)
	}
	if tuples, _ := hA.hits(svcA2, "zetaunique", ModeLexical); len(tuples) != 0 {
		t.Errorf("the removed file's lexical entries survived the delta prune: %v", tuples)
	}
	if tuples, _ := hA.hits(svcA2, "oldedgemarker", ModeLexical); len(tuples) != 0 {
		t.Errorf("the edited file's previous lexical entries survived the delta prune: %v", tuples)
	}
	if tuples, _ := hA.hits(svcA2, "newedgemarker", ModeLexical); len(tuples) == 0 {
		t.Errorf("the edited file's new lexical entries are missing from the delta")
	}
	if n := svcA2.CorpusFileCount(); n != headerA.Files {
		t.Errorf("the attached delta corpus exposes %d visible files; its table has %d", n, headerA.Files)
	}
}

// TestDeltaCorpus_OneFileCommit_AtMostQuarterOfFullEmbedWork pins criterion 2
// on a synthetic fixture: with one file changed between two commits, the
// delta's attach (build + view open + reconciliation) embeds at most a
// quarter of the chunks the full build's attach embeds over the same tree in
// a storage with no base. Both storages are warm (the base commit was built
// in each), so the comparison isolates the build path. The criterion is the
// deterministic embed-work count, not a wall-clock ratio — the elapsed times
// are measured and logged for information only.
func TestDeltaCorpus_OneFileCommit_AtMostQuarterOfFullEmbedWork(t *testing.T) {
	// 160 files of 7 chunks each: the full build's per-chunk work (chromem
	// commit, chunk-record write, lexical upsert) dominates its per-file
	// read+hash, which is all the delta pays for an unchanged file.
	const files = 160
	fixture := make(map[string]string, files)
	for i := 0; i < files; i++ {
		fixture[fmt.Sprintf("pkg/dir%02d/file%03d.go", i%8, i)] = deltaFile(fmt.Sprintf("marker%03d", i), 28)
	}
	hA := newDeltaHarness(t, fixture)
	svcBase := hA.newService("", nil)
	if err := hA.attach(svcBase, hA.newIndexer(svcBase)); err != nil {
		t.Fatalf("warm attach at C1 (delta storage): %v", err)
	}
	_ = svcBase.Close()
	hB := hA.forkStorage()
	svcBaseB := hB.newService("", nil)
	if err := hB.attach(svcBaseB, hB.newIndexer(svcBaseB)); err != nil {
		t.Fatalf("warm attach at C1 (full storage): %v", err)
	}
	_ = svcBaseB.Close()
	key1 := hA.headKey()

	// One file changes; the full-build storage loses its base so the same
	// commit is built from scratch there.
	hA.commit("one file", map[string]string{"pkg/dir00/file000.go": deltaFile("marker000 changed", 29)}, nil)
	key2 := hA.headKey()
	if err := os.RemoveAll(snapshotDir(hB.genDir(), key1)); err != nil {
		t.Fatalf("removing the base table: %v", err)
	}
	if err := os.RemoveAll(branchRootPath(hB.storage, key1)); err != nil {
		t.Fatalf("removing the base v1 store: %v", err)
	}

	// The embed counters are the deterministic work measure: the full build
	// embeds every chunk of the tree, the delta only the changed file's.
	counterDelta := &embedCounter{}
	svcDelta := hA.newService("", counterDelta)
	deltaStart := time.Now()
	if err := hA.attach(svcDelta, hA.newIndexer(svcDelta)); err != nil {
		t.Fatalf("delta attach at C2: %v", err)
	}
	deltaElapsed := time.Since(deltaStart)

	counterFull := &embedCounter{}
	svcFull := hB.newService("", counterFull)
	fullStart := time.Now()
	if err := hB.attach(svcFull, hB.newIndexer(svcFull)); err != nil {
		t.Fatalf("full attach at C2: %v", err)
	}
	fullElapsed := time.Since(fullStart)

	_, headerDelta := hA.table(key2)
	_, headerFull := hB.table(key2)
	if headerDelta.DeltaFrom != key1 {
		t.Fatalf("the delta storage built by a delta from %q; want %q (the measurement compared two full builds)", headerDelta.DeltaFrom, key1)
	}
	if headerFull.DeltaFrom != "" {
		t.Fatalf("the base-less storage built by a delta from %q; want a full build", headerFull.DeltaFrom)
	}
	if !bytes.Equal(encodeOccurrenceTab(mustRows(t, hA, key2)), encodeOccurrenceTab(mustRows(t, hB, key2))) {
		t.Fatal("the delta and the full build published different occurrence rows")
	}
	// Deterministic work criterion, never wall-clock: the delta's build work
	// is at most a quarter of the full build's chunk embeddings.
	deltaEmbeds, fullEmbeds := counterDelta.count(), counterFull.count()
	t.Logf("measured: one-file commit delta attach %s vs full attach %s (%.1f%%); embedded chunks delta=%d full=%d",
		deltaElapsed, fullElapsed, 100*float64(deltaElapsed)/float64(fullElapsed), deltaEmbeds, fullEmbeds)
	if deltaEmbeds == 0 || fullEmbeds == 0 {
		t.Fatalf("fixture sanity: embedder calls delta=%d full=%d; both must be positive", deltaEmbeds, fullEmbeds)
	}
	if limit := fullEmbeds / 4; deltaEmbeds > limit {
		t.Errorf("delta attach embedded %d chunk(s); want at most a quarter of the full build's %d", deltaEmbeds, limit)
	}
}

// mustRows is table's rows half.
func mustRows(t *testing.T, h *deltaHarness, key string) []occurrenceRow {
	t.Helper()
	rows, _ := h.table(key)
	return rows
}

// TestDeltaCorpus_FallsBackToFullBuild pins criterion 3: each doubtful step
// yields a FULL build — delta_from absent from both records — whose corpus
// is complete (the changed AND the unchanged files are searchable), and the
// injected clone failure was actually attempted before the fallback.
func TestDeltaCorpus_FallsBackToFullBuild(t *testing.T) {
	edited := deltaFile("oldedgemarker", 9)
	editedNew := deltaFile("newedgemarker", 13)
	base := map[string]string{
		"a/kept.go": deltaFile("keptmarker", 9),
		"b/edit.go": edited,
		"c/gone.go": deltaFile("zetaunique", 5),
	}
	cases := []struct {
		name           string
		baseChunkerFP  string
		buildChunkerFP string
		breakClone     bool
		rewriteAll     bool
	}{
		{name: "no published corpus"},
		{name: "chunker fingerprint mismatch", baseChunkerFP: "fp-chunker-base", buildChunkerFP: "fp-chunker-build"},
		{name: "clone error", breakClone: true},
		{name: "nothing to carry", rewriteAll: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newDeltaHarness(t, base)
			counterBase := &embedCounter{}
			svcBase := h.newService(tc.baseChunkerFP, counterBase)
			if err := h.attach(svcBase, h.newIndexer(svcBase)); err != nil {
				t.Fatalf("attach at C1: %v", err)
			}
			key1 := h.headKey()
			_, headerBase := h.table(key1)
			factor := embedsPerChunk(t, counterBase, headerBase.Chunks)

			// "no published corpus": the second commit is built in a
			// storage that never saw the first.
			target := h
			if tc.name == "no published corpus" {
				target = h.forkStorage()
			}
			var cloneCalls int
			if tc.breakClone {
				orig := cloneLexicalDir
				cloneLexicalDir = func(_, _ string) error {
					cloneCalls++
					return errors.New("injected clone failure")
				}
				t.Cleanup(func() { cloneLexicalDir = orig })
			}
			writes := map[string]string{"b/edit.go": editedNew, "f/new.go": deltaFile("freshmarker", 7)}
			removes := []string{"c/gone.go"}
			if tc.rewriteAll {
				// Every file of the base changes — including the fixture's
				// committed file.txt — so the diff carries nothing.
				writes = map[string]string{"file.txt": "rewritten fixture\n"}
				for name := range base {
					writes[name] = deltaFile("rewritten "+name, 11)
				}
				removes = nil
			}
			h.commit("change", writes, removes)
			key2 := h.headKey()

			// The full tree's chunk count: a full build (no embedding cache
			// in this fixture) embeds every one of them, `factor` calls per
			// chunk.
			tree := map[string]string{}
			for name, content := range base {
				tree[name] = content
			}
			for name, content := range writes {
				tree[name] = content
			}
			for _, name := range removes {
				delete(tree, name)
			}
			tree["file.txt"] = "fixture\n"
			if rewritten, ok := writes["file.txt"]; ok {
				tree["file.txt"] = rewritten
			}
			treeChunks := 0
			for _, content := range tree {
				treeChunks += chunksOf(content)
			}

			counter := &embedCounter{}
			svc := target.newService(tc.buildChunkerFP, counter)
			if err := target.attach(svc, target.newIndexer(svc)); err != nil {
				t.Fatalf("attach at C2: %v", err)
			}
			_, header := target.table(key2)
			if header.DeltaFrom != "" || target.manifest(key2).DeltaFrom != "" {
				t.Errorf("the build fell back to a delta (delta_from %q / %q); want a full build", header.DeltaFrom, target.manifest(key2).DeltaFrom)
			}
			if tc.breakClone && cloneCalls != 1 {
				t.Errorf("the clone seam was called %d times; want exactly one failed attempt before the fallback", cloneCalls)
			}
			if header.Chunks != treeChunks {
				t.Errorf("the fallback published %d chunks; the tree has %d", header.Chunks, treeChunks)
			}
			if n := counter.count(); n != factor*treeChunks {
				t.Errorf("the fallback embedded %d texts; want %d (%d per chunk × every chunk of the tree)", n, factor*treeChunks, factor)
			}
			if header.ChunkerFP != svc.chunkerFingerprint {
				t.Errorf("table.json chunker_fp %q; want the building service's %q", header.ChunkerFP, svc.chunkerFingerprint)
			}
			if header.Files == 0 || header.Chunks == 0 {
				t.Fatalf("the fallback published an empty table: %+v", *header)
			}
			// The fallback's corpus is complete: the new content and the
			// carried-over content (where the tree still has it) are served.
			if tuples, _ := target.hits(svc, "freshmarker", ModeHybrid); len(tuples) == 0 && !tc.rewriteAll {
				t.Errorf("the added file is missing from the fallback corpus")
			}
			if tc.rewriteAll {
				if tuples, _ := target.hits(svc, "rewritten a/kept.go", ModeHybrid); len(tuples) == 0 {
					t.Errorf("a rewritten file is missing from the fallback corpus")
				}
			} else if tuples, _ := target.hits(svc, "keptmarker", ModeHybrid); len(tuples) == 0 {
				t.Errorf("the unchanged file is missing from the fallback corpus")
			}
			if tuples, _ := target.hits(svc, "zetaunique", ModeLexical); len(tuples) != 0 {
				t.Errorf("the removed file survived the fallback build: %v", tuples)
			}
			// The base is untouched by the fallback (its files plus the
			// fixture's committed file.txt).
			if _, h1 := h.table(key1); h1.DeltaFrom != "" || h1.Files != len(base)+1 {
				t.Errorf("the base corpus changed under the fallback: %+v", *h1)
			}
		})
	}
}

// TestNearestPublishedCorpus_RankingAndLease pins the "nearest" rule and the
// lease the base is handed out under: the base is the newest publication by
// created_at; a refs/-referenced corpus wins a tie; the base is protected
// for the delta's duration and released after.
func TestNearestPublishedCorpus_RankingAndLease(t *testing.T) {
	h := newDeltaHarness(t, map[string]string{"a.go": deltaFile("alpha", 9), "b.go": deltaFile("beta", 9)})
	svc := h.newService("", nil)
	if err := h.attach(svc, h.newIndexer(svc)); err != nil {
		t.Fatalf("attach at C1: %v", err)
	}
	key1 := h.headKey()

	// C2 is built as a delta from C1.
	h.commit("c2", map[string]string{"c.go": deltaFile("gamma", 9)}, nil)
	svc2 := h.newService("", nil)
	if err := h.attach(svc2, h.newIndexer(svc2)); err != nil {
		t.Fatalf("attach at C2: %v", err)
	}
	key2 := h.headKey()
	if _, header := h.table(key2); header.DeltaFrom != key1 {
		t.Fatalf("C2 was built from %q; want %q", header.DeltaFrom, key1)
	}

	// Backdate C1: the next commit's nearest base is C2 by created_at.
	h.rewriteTableCreatedAt(key1, "2020-01-01T00:00:00Z")
	h.commit("c3", map[string]string{"d.go": deltaFile("delta", 9)}, nil)
	svc3 := h.newService("", nil)
	if err := h.attach(svc3, h.newIndexer(svc3)); err != nil {
		t.Fatalf("attach at C3: %v", err)
	}
	key3 := h.headKey()
	if _, header := h.table(key3); header.DeltaFrom != key2 {
		t.Errorf("C3 carried from %q; want the newest publication %q (C1 is backdated)", header.DeltaFrom, key2)
	}

	// A tie on created_at is broken by refs/: C1 referenced, C2 not (main's
	// ref is removed; C3's attach pinned it onto C3, which is excluded).
	h.rewriteTableCreatedAt(key1, "2021-01-01T00:00:00Z")
	h.rewriteTableCreatedAt(key2, "2021-01-01T00:00:00Z")
	if err := removeBranchRef(h.storage, "main"); err != nil {
		t.Fatalf("removing main's ref: %v", err)
	}
	if err := writeBranchRef(h.storage, "release", key1); err != nil {
		t.Fatalf("writing the release ref: %v", err)
	}
	exclude := key3
	_, dims := svc.EmbeddingEra()
	base := h.registry.NearestPublishedCorpus(h.storage, exclude, "fp-delta", dims)
	if base == nil {
		t.Fatal("no base found; want the referenced C1 corpus on the created_at tie")
	}
	if base.Key != key1 {
		t.Errorf("nearest base = %q; want the refs-referenced %q (tie on created_at with %q)", base.Key, key1, key2)
	}
	if !base.Referenced || base.CreatedAt.IsZero() || base.ChunkerFP != svc.chunkerFingerprint {
		t.Errorf("base description: referenced=%v created=%s chunker=%q", base.Referenced, base.CreatedAt, base.ChunkerFP)
	}
	if row, ok := base.row("a.go"); !ok || row.BlobHash == "" {
		t.Errorf("the base carries no row for a.go")
	}
	if !pathExists(base.LexicalDir) {
		t.Errorf("base lexical dir %q does not exist", base.LexicalDir)
	}
	if _, leased := h.registry.storeFor(h.storage).liveBuildLeases()[key1]; !leased {
		t.Errorf("the base's build lease is not held while the corpus is handed out")
	}
	if again := h.registry.NearestPublishedCorpus(h.storage, exclude, "fp-delta", dims); again != nil {
		t.Errorf("a second lookup found %q while the nearest base's lease is held; want nil (doubtful)", again.Key)
		again.Release()
	}
	base.Release()
	if _, leased := h.registry.storeFor(h.storage).liveBuildLeases()[key1]; leased {
		t.Errorf("the base's build lease is still held after Release")
	}
	// A foreign era finds nothing.
	if foreign := h.registry.NearestPublishedCorpus(h.storage, exclude, "fp-other", dims); foreign != nil {
		t.Errorf("a foreign-era lookup found %q; want nil", foreign.Key)
		foreign.Release()
	}
}

// TestStripPartialV1CollectionLeg_RemovesHashedCollectionDir pins the strip
// against chromem's REAL layout: the DB root is already
// branches/<collectionName(key)>, and chromem stores the collection in an
// 8-hex hash2hex(name) subdirectory, so a strip that removes
// <root>/<collectionName(key)> removes nothing (ADR-166 step 7). The strip
// must sweep the DB root, drop the collection directory (and any root-level
// *.gob), and keep the provenance records — and fail closed when a
// collection-shaped entry survives.
func TestStripPartialV1CollectionLeg_RemovesHashedCollectionDir(t *testing.T) {
	storage := t.TempDir()
	key := "branch_snap_0123456789abcdef"
	root := branchRootPath(storage, key)
	collectionDir := filepath.Join(root, "093d9392")
	if err := os.MkdirAll(collectionDir, 0o700); err != nil {
		t.Fatalf("creating the collection dir: %v", err)
	}
	for _, name := range []string{filepath.Join(collectionDir, "00000000.gob"), filepath.Join(root, "deadbeef.gob")} {
		if err := os.WriteFile(name, []byte("gob"), 0o600); err != nil {
			t.Fatalf("writing %s: %v", name, err)
		}
	}
	for _, keep := range []string{corpusManifestName, storeGenerationManifestName} {
		if err := os.WriteFile(filepath.Join(root, keep), []byte("{}"), 0o600); err != nil {
			t.Fatalf("writing %s: %v", keep, err)
		}
	}

	reg := NewCorpusRegistry(nil)
	if err := reg.StripPartialV1CollectionLeg(storage, key); err != nil {
		t.Fatalf("StripPartialV1CollectionLeg: %v", err)
	}

	entries, err := os.ReadDir(root)
	if err != nil {
		t.Fatalf("reading the branch root: %v", err)
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		seen[e.Name()] = true
		if isLegacyCollectionDirName(e.Name()) || filepath.Ext(e.Name()) == ".gob" {
			t.Errorf("the strip left %s behind", e.Name())
		}
	}
	for _, keep := range []string{corpusManifestName, storeGenerationManifestName} {
		if !seen[keep] {
			t.Errorf("the strip removed %s; the provenance records must stay", keep)
		}
	}
}

// TestDeltaCorpus_NoBaseDiscardsACrashedDeltasClone pins ADR-166 D4's
// UNCONDITIONAL discard: a delta that died in an earlier process leaves the
// base commit's lexical leg cloned into the snapshot directory (a superset
// carrying entries for files this commit deleted). The next attach that
// finds no qualifying base runs a full build — which must start from an
// EMPTY snapshot directory, or it publishes the clone's stale lexical rows
// as phantom hits no later pass removes.
func TestDeltaCorpus_NoBaseDiscardsACrashedDeltasClone(t *testing.T) {
	base := map[string]string{
		"a/kept.go": deltaFile("keptmarker", 9),
		"c/gone.go": deltaFile("zetaunique", 5),
	}
	h := newDeltaHarness(t, base)
	svcBase := h.newService("", nil)
	if err := h.attach(svcBase, h.newIndexer(svcBase)); err != nil {
		t.Fatalf("attach at C1: %v", err)
	}
	key1 := h.headKey()

	// C2 deletes c/gone.go.
	h.commit("c2", map[string]string{"f/new.go": deltaFile("freshmarker", 7)}, []string{"c/gone.go"})
	key2 := h.headKey()

	// Simulate a delta that crashed right after the clone: key2's snapshot
	// directory holds the C1 lexical leg.
	baseLex, ok := corpusLexicalDirOnDisk(h.genDir(), h.storage, key1)
	if !ok {
		t.Fatal("fixture sanity: the base has no lexical leg on disk")
	}
	debris := filepath.Join(snapshotDir(h.genDir(), key2), "lexical")
	if err := cloneLexicalDir(baseLex, debris); err != nil {
		t.Fatalf("seeding the crashed delta's clone: %v", err)
	}

	// Hold the base's lease so the attach finds NO qualifying base (a
	// contended base is a doubtful step) — the no-base branch of the build.
	_, dims := svcBase.EmbeddingEra()
	held := h.registry.NearestPublishedCorpus(h.storage, key2, "fp-delta", dims)
	if held == nil {
		t.Fatal("fixture sanity: the base was not handed out")
	}
	defer held.Release()

	svc2 := h.newService("", nil)
	if err := h.attach(svc2, h.newIndexer(svc2)); err != nil {
		t.Fatalf("attach at C2: %v", err)
	}
	if _, header := h.table(key2); header.DeltaFrom != "" {
		t.Errorf("the build was a delta from %q; want a full build (no base qualified)", header.DeltaFrom)
	}
	// The snapshot's lexical leg itself must carry no entry for the deleted
	// file: a search filter could hide the phantom rows (the published
	// occurrence table does not reference them), the index is the invariant.
	lex, err := lexical.OpenReadOnly(debris)
	if err != nil {
		t.Fatalf("opening the snapshot's lexical leg read-only: %v", err)
	}
	defer func() { _ = lex.Close() }()
	if hits, qErr := lex.Query(context.Background(), "zetaunique", 10); qErr != nil {
		t.Fatalf("querying the snapshot's lexical leg: %v", qErr)
	} else if len(hits) != 0 {
		t.Errorf("the crashed delta's clone left %d phantom lexical entries for the deleted file: %+v", len(hits), hits)
	}
	if hits, qErr := lex.Query(context.Background(), "keptmarker", 10); qErr != nil {
		t.Fatalf("querying the snapshot's lexical leg: %v", qErr)
	} else if len(hits) == 0 {
		t.Error("the kept file is missing from the fallback corpus's lexical leg")
	}
}
