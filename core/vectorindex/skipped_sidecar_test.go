package vectorindex

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// TestFileHashEntrySkipped pins the SKIPPED marker grammar (see
// skipMarkerPrefix): a 5th field of "S:<kind>=<detail>" parses as the file's
// skip verdict, keeps the entry a current-format record (hash/size/mtime and
// fingerprint readable — the stat fast path depends on it), is NOT a chunk
// set, and never serves a corpus occurrence.
func TestFileHashEntrySkipped(t *testing.T) {
	cases := []struct {
		field string
		want  sidecarSkip
	}{
		{"S:cap=4000", sidecarSkip{kind: skipKindChunkCap, detail: "4000"}},
		{"S:policy=generated_marker", sidecarSkip{kind: skipKindContentPolicy, detail: "generated_marker"}},
	}
	for _, tc := range cases {
		entry := "abc123|42|1700000000000000000|d42c1bb0ded8|" + tc.field
		skip, ok := fileHashEntrySkipped(entry)
		if !ok || skip != tc.want {
			t.Errorf("fileHashEntrySkipped(%q) = %+v (ok=%v), want %+v", entry, skip, ok, tc.want)
		}
		if !entrySkipped(entry) {
			t.Errorf("entrySkipped(%q) = false, want true", entry)
		}
		if hash, size, mtime, ok := parseFileHashEntry(entry); !ok || hash != "abc123" || size != 42 || mtime != 1700000000000000000 {
			t.Errorf("parseFileHashEntry(skipped %q) = %q %d %d (ok=%v), want the current-format facts", entry, hash, size, mtime, ok)
		}
		if got := fileHashEntryChunkerFP(entry); got != "d42c1bb0ded8" {
			t.Errorf("fileHashEntryChunkerFP(skipped) = %q, want d42c1bb0ded8", got)
		}
		if got := fileHashEntryHash(entry); got != "abc123" {
			t.Errorf("fileHashEntryHash(skipped) = %q, want abc123", got)
		}
		if set, ok := fileHashEntryChunkSet(entry); ok {
			t.Errorf("fileHashEntryChunkSet(skipped) = %v, want unknown: the marker is not a chunk set", set)
		}
		if _, ok := parseChunkIndices(tc.field); ok {
			t.Errorf("parseChunkIndices(%q) parsed a skip marker as a chunk set", tc.field)
		}
		if entryServesHash(entry, "abc123") {
			t.Errorf("entryServesHash(skipped) = true, want false: a skipped record never serves")
		}
	}

	// Indexed entries and every older format are not skipped.
	for _, entry := range []string{
		"abc123|42|1700000000000000000|d42c1bb0ded8|0",
		"abc123|42|1700000000000000000|d42c1bb0ded8|L:0,2",
		"abc123|42|1700000000000000000|d42c1bb0ded8",
		"abc123|42|1700000000000000000",
		"abc123",
	} {
		if entrySkipped(entry) {
			t.Errorf("entrySkipped(%q) = true, want false", entry)
		}
		if !entryServesHash(entry, "abc123") {
			t.Errorf("entryServesHash(%q, abc123) = false, want true", entry)
		}
	}

	// Malformed markers are not skipped records: the entry parser downgrades
	// them to legacy exactly like any unusable 5th field.
	for _, field := range []string{"S:", "S:cap", "S:=4", "S:cap=", "S", "s:cap=4", "cap=4"} {
		if validSkipField(field) {
			t.Errorf("validSkipField(%q) = true, want false", field)
		}
		if _, _, _, ok := parseFileHashEntry("abc123|42|1700000000000000000|d42c1bb0ded8|" + field); ok {
			t.Errorf("parseFileHashEntry with malformed marker %q = ok, want legacy downgrade", field)
		}
	}

	// Older-binary back-compat: the pre-marker chunk-set validity check
	// rejects the marker, so an older build downgrades the entry to legacy
	// (re-reads the file each pass) instead of misreading it — the same
	// contract 5-field entries already give a 3-or-4-field parser.
	if validChunkIndicesField("S:cap=4000") {
		t.Error("validChunkIndicesField(skip marker) = true, want false")
	}
}

// TestSkippedEntry_Rendering covers the entry composer and the stat-derived
// fact sheet the skip paths use.
func TestSkippedEntry_Rendering(t *testing.T) {
	info := fileHashInfo{filePath: "pkg/a.go", hash: "h", size: "10", mtime: "20"}
	got := info.skippedEntry("cfgAAAAAAAAAAAA", sidecarSkip{kind: skipKindChunkCap, detail: "4000"})
	if want := "h|10|20|cfgAAAAAAAAAAAA|S:cap=4000"; got != want {
		t.Errorf("skippedEntry = %q, want %q", got, want)
	}
	// The fingerprint is what re-opens the verdict; without it no record.
	if got := info.skippedEntry("", sidecarSkip{kind: skipKindChunkCap, detail: "4000"}); got != "" {
		t.Errorf("skippedEntry without fingerprint = %q, want \"\"", got)
	}

	tmp := t.TempDir()
	path := filepath.Join(tmp, "a.go")
	if err := os.WriteFile(path, []byte("package a\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	facts := fileHashInfoFromStat("a.go", fi, "hash1")
	if facts.filePath != "a.go" || facts.hash != "hash1" ||
		facts.size != strconv.FormatInt(fi.Size(), 10) ||
		facts.mtime != strconv.FormatInt(fi.ModTime().UnixNano(), 10) {
		t.Errorf("fileHashInfoFromStat = %+v, want key a.go hash hash1 size %d mtime %d", facts, fi.Size(), fi.ModTime().UnixNano())
	}
}

// TestSkippedEntry_SidecarWithOldFormatsDecodesUnchanged is the old-format
// compatibility criterion: one v6 envelope carrying every older per-entry
// grammar next to a skipped record decodes with each entry byte-identical and
// classified exactly as before the marker existed.
func TestSkippedEntry_SidecarWithOldFormatsDecodesUnchanged(t *testing.T) {
	root := "/ws/project"
	entries := map[string]string{
		"legacy.go":  "abc123", // pre-v3 bare hash
		"v3.go":      "h3|30|300",
		"v4.go":      "h4|40|400|d42c1bb0ded8",
		"v5.go":      "h5|50|500|d42c1bb0ded8|3",
		"skipped.go": "h6|60|600|d42c1bb0ded8|S:cap=4000",
	}
	data, err := json.Marshal(sidecarFileV6{Version: sidecarVersionV6, Root: rootFingerprint(root), Entries: entries})
	if err != nil {
		t.Fatal(err)
	}
	got, ok := decodeSidecarEntries(data, rootFingerprint(root))
	if !ok || len(got) != len(entries) {
		t.Fatalf("decodeSidecarEntries = %v (ok=%v), want all %d entries", got, ok, len(entries))
	}
	for k, want := range entries {
		if got[k] != want {
			t.Errorf("entry %q decoded as %q, want %q", k, got[k], want)
		}
	}
	if _, _, _, ok := parseFileHashEntry(got["legacy.go"]); ok {
		t.Error("legacy bare hash must still parse as legacy")
	}
	if _, _, _, ok := parseFileHashEntry(got["v3.go"]); !ok {
		t.Error("3-field entry must still parse")
	}
	if fp := fileHashEntryChunkerFP(got["v4.go"]); fp != "d42c1bb0ded8" {
		t.Errorf("4-field fingerprint = %q, want d42c1bb0ded8", fp)
	}
	if set, ok := fileHashEntryChunkSet(got["v5.go"]); !ok || len(set) != 3 {
		t.Errorf("5-field chunk set = %v (ok=%v), want 3 indices", set, ok)
	}
	if skip, ok := fileHashEntrySkipped(got["skipped.go"]); !ok || skip.kind != skipKindChunkCap {
		t.Errorf("skipped entry decoded as %+v (ok=%v), want a cap verdict", skip, ok)
	}

	// A bare (pre-v6) map with old formats is untouched by the marker.
	bare, _ := json.Marshal(map[string]string{"a.go": "h|1|1|fp|3", "b.go": "h|1|1|fp|S:policy=generated_marker"})
	got, ok = decodeSidecarEntries(bare, rootFingerprint(root))
	if !ok || got["a.go"] != "h|1|1|fp|3" || got["b.go"] != "h|1|1|fp|S:policy=generated_marker" {
		t.Errorf("bare map decode = %v (ok=%v), want entries unchanged", got, ok)
	}
}

// capSkippedFixture builds a two-file workspace — one legitimate file and one
// pathological file whose chunker bursts past the per-file cap — plus an
// indexer whose chunker selects the burst by content shape, so a later
// rewrite can move the file back under the cap.
func capSkippedFixture(t *testing.T) (svc *Service, indexer *Indexer, legit, pathological string, logs *bytes.Buffer) {
	t.Helper()
	svc = setupTestService(t)
	root := t.TempDir()
	legit = filepath.Join(root, "main.go")
	pathological = filepath.Join(root, "tokenizer.json")
	if err := os.WriteFile(legit, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pathological, []byte(`{"model":{"vocab":[]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	chunker := func(fp string, content []byte, _, _ int) ([]ChunkResult, error) {
		if filepath.Base(fp) == "tokenizer.json" && len(content) > 8 {
			return pathologicalChunkFunc(DefaultMaxChunksPerFile+5000)(fp, content, 0, 0)
		}
		return fakeChunkFunc(fp, content, 0, 0)
	}
	indexer = NewIndexer(IndexerConfig{Service: svc, ChunkFn: chunker, HashFn: fakeHashFunc})
	logs = &bytes.Buffer{}
	indexer.logger = slog.New(slog.NewTextHandler(logs, nil))
	return svc, indexer, legit, pathological, logs
}

// sidecarEntryFor reads one file's sidecar entry under the lock.
func sidecarEntryFor(svc *Service, path string) string {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.current.fileHashes[svc.fileHashKeyLocked(path)]
}

// indexedFileCount reads the indexed-file count under the lock.
func indexedFileCount(svc *Service) int {
	svc.mu.RLock()
	defer svc.mu.RUnlock()
	return svc.collectionUniqueFileCount()
}

// TestIndexIncremental_ChunkCapSkippedFileDetectedOnce is the acceptance
// criterion: a file skipped by the chunk-count cap is recorded in the sidecar
// as a skipped entry on the pass that examines it, and every later pass
// leaves it alone — no content read, never "new files detected", never
// counted as an indexed file.
func TestIndexIncremental_ChunkCapSkippedFileDetectedOnce(t *testing.T) {
	svc, indexer, legit, pathological, logs := capSkippedFixture(t)
	root := filepath.Dir(legit)
	pathoContent, err := os.ReadFile(pathological)
	if err != nil {
		t.Fatal(err)
	}
	if err := indexer.IndexFull(context.Background(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}

	entry := sidecarEntryFor(svc, pathological)
	skip, ok := fileHashEntrySkipped(entry)
	if !ok || skip.kind != skipKindChunkCap || skip.detail != strconv.Itoa(DefaultMaxChunksPerFile) {
		t.Fatalf("pathological file's sidecar entry = %q (skip=%+v ok=%v), want a cap verdict under %d", entry, skip, ok, DefaultMaxChunksPerFile)
	}
	hash, size, mtime, ok := parseFileHashEntry(entry)
	fi, statErr := os.Stat(pathological)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if !ok || hash != fakeHashFunc(pathoContent) || size != fi.Size() || mtime != fi.ModTime().UnixNano() {
		t.Errorf("skipped entry facts = hash %q size %d mtime %d (ok=%v), want the examined bytes' hash %q, size %d, mtime %d",
			hash, size, mtime, ok, fakeHashFunc(pathoContent), fi.Size(), fi.ModTime().UnixNano())
	}
	if legitEntry := sidecarEntryFor(svc, legit); entrySkipped(legitEntry) {
		t.Errorf("legitimate file's entry %q must be an indexed record", legitEntry)
	}
	if got := indexedFileCount(svc); got != 1 {
		t.Errorf("indexed file count = %d, want 1 (skipped files are not indexed files)", got)
	}
	if got := svc.GetCollection().Count(); got != 1 {
		t.Errorf("collection count = %d, want 1 (only the legitimate file's chunk)", got)
	}

	// The next validation must not re-detect it: the recorded verdict rides
	// the stat fast path with ZERO content reads (the pre-fix behaviour read
	// it, passed every guard and reported it new), and nothing is stale/new/deleted.
	reads := swapReadFileFn(t)
	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection: %v", valErr)
	}
	if got := reads.Load(); got != 0 {
		t.Errorf("validation took %d content reads, want 0 (skipped file rides the stat fast path)", got)
	}
	if len(stale) != 0 || len(newFiles) != 0 || len(deleted) != 0 {
		t.Fatalf("skipped file must not be re-detected: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}

	// The incremental pass agrees — no "new files detected" for it — and the
	// record survives untouched for the pass after that.
	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental: %v", err)
	}
	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("second IndexIncremental: %v", err)
	}
	if out := logs.String(); strings.Contains(out, "new files detected") {
		t.Errorf("a recorded skip must never surface as new files detected; logs:\n%s", out)
	} else if !strings.Contains(out, "no changes detected") {
		t.Errorf("expected the no-op incremental passes to log no changes; logs:\n%s", out)
	}
	if sidecarEntryFor(svc, pathological) != entry {
		t.Errorf("skipped entry changed across no-op passes: %q → %q", entry, sidecarEntryFor(svc, pathological))
	}
	stale, newFiles, deleted, valErr = svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("follow-up ValidateCollection: %v", valErr)
	}
	if len(stale) != 0 || len(newFiles) != 0 || len(deleted) != 0 {
		t.Errorf("follow-up pass must be stable: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}
}

// TestIndexIncremental_SkippedFileBelowCapIsIndexed is the second acceptance
// criterion: a file that shrinks under the cap is re-examined (reported
// stale on its changed bytes) and indexed normally — the skipped record is
// replaced by a chunk-set entry and the file counts as indexed.
func TestIndexIncremental_SkippedFileBelowCapIsIndexed(t *testing.T) {
	svc, indexer, _, pathological, _ := capSkippedFixture(t)
	root := filepath.Dir(pathological)
	if err := indexer.IndexFull(context.Background(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}
	if !entrySkipped(sidecarEntryFor(svc, pathological)) {
		t.Fatalf("precondition: pathological file must be recorded as skipped, got %q", sidecarEntryFor(svc, pathological))
	}

	// Shrink the file (different bytes AND size) so the chunker no longer bursts.
	shrunk := []byte(`{"v":1}`)
	if err := os.WriteFile(pathological, shrunk, 0o644); err != nil {
		t.Fatal(err)
	}
	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection: %v", valErr)
	}
	if !containsPath(stale, pathological) || len(newFiles) != 0 || len(deleted) != 0 {
		t.Fatalf("shrunk file must be reported stale: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}

	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental: %v", err)
	}
	entry := sidecarEntryFor(svc, pathological)
	if entrySkipped(entry) {
		t.Fatalf("shrunk file still carries a skipped record: %q", entry)
	}
	if hash := fileHashEntryHash(entry); hash != fakeHashFunc(shrunk) {
		t.Errorf("indexed entry hash = %q, want %q", hash, fakeHashFunc(shrunk))
	}
	if set, ok := fileHashEntryChunkSet(entry); !ok || len(set) != 1 {
		t.Errorf("indexed entry chunk set = %v (ok=%v), want one committed chunk", set, ok)
	}
	if got := indexedFileCount(svc); got != 2 {
		t.Errorf("indexed file count = %d, want 2", got)
	}
	if got := svc.GetCollection().Count(); got != 2 {
		t.Errorf("collection count = %d, want 2", got)
	}
	// Stable afterwards.
	stale, newFiles, deleted, valErr = svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("follow-up ValidateCollection: %v", valErr)
	}
	if len(stale) != 0 || len(newFiles) != 0 || len(deleted) != 0 {
		t.Errorf("follow-up pass must be stable: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}
}

// TestValidateCollection_SkippedCapEntryReexaminedWhenCapRaised closes the
// one verdict the fingerprint cannot cover: the cap itself. The chunk cap is
// not part of the chunker fingerprint, so the marker records the cap it was
// judged under, and a pass under a different cap must not shortcut the file
// on the stat fast path — it is reported stale so processFile re-examines it.
func TestValidateCollection_SkippedCapEntryReexaminedWhenCapRaised(t *testing.T) {
	svc, indexer, legit, pathological, _ := capSkippedFixture(t)
	root := filepath.Dir(legit)
	if err := indexer.IndexFull(context.Background(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}

	svc.mu.Lock()
	svc.maxChunksPerFile = DefaultMaxChunksPerFile * 2
	svc.mu.Unlock()

	reads := swapReadFileFn(t)
	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection: %v", valErr)
	}
	if got := reads.Load(); got != 1 {
		t.Errorf("validation took %d content reads, want exactly 1 (the cap-skipped file; the legitimate one rides the fast path)", got)
	}
	if !containsPath(stale, pathological) || containsPath(stale, legit) || len(newFiles) != 0 || len(deleted) != 0 {
		t.Errorf("raised cap must re-examine only the cap-skipped file: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}
}

// TestIndexIncremental_ContentPolicySkippedFileRecorded covers the content
// policy half: an excluded file examined by a full pass is recorded as a
// skipped entry (policy kind, the ContentSkipReason as detail), rides the
// stat fast path afterwards, and is indexed once a policy change admits it.
func TestIndexIncremental_ContentPolicySkippedFileRecorded(t *testing.T) {
	svc := setupTestService(t)
	root := t.TempDir()
	legit := filepath.Join(root, "main.go")
	gen := filepath.Join(root, "mocks_gen.go")
	if err := os.WriteFile(legit, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gen, generatedGoSource(8), 0o644); err != nil {
		t.Fatal(err)
	}
	indexer := NewIndexer(IndexerConfig{Service: svc, ChunkFn: fakeChunkFunc, HashFn: fakeHashFunc})
	if err := indexer.IndexFull(context.Background(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}

	entry := sidecarEntryFor(svc, gen)
	skip, ok := fileHashEntrySkipped(entry)
	if !ok || skip.kind != skipKindContentPolicy || skip.detail != string(ContentSkipGenerated) {
		t.Fatalf("generated file's sidecar entry = %q (skip=%+v ok=%v), want a policy verdict", entry, skip, ok)
	}
	if got := indexedFileCount(svc); got != 1 {
		t.Errorf("indexed file count = %d, want 1", got)
	}
	reads := swapReadFileFn(t)
	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection: %v", valErr)
	}
	if got := reads.Load(); got != 0 {
		t.Errorf("validation took %d content reads, want 0", got)
	}
	if len(stale) != 0 || len(newFiles) != 0 || len(deleted) != 0 {
		t.Fatalf("recorded policy skip must stay seen: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}

	// A policy that now admits the file changes the fingerprint, so the
	// verdict is re-examined: reported stale, then indexed by a pass whose
	// indexer runs the admitting policy.
	svc.mu.Lock()
	svc.contentFilter = disabledFilter()
	svc.chunkerFingerprint = ChunkerFingerprint(DefaultMaxChunkSize, DefaultChunkOverlap, svc.contentFilter.Fingerprint())
	svc.mu.Unlock()
	indexerOptOut := NewIndexer(IndexerConfig{
		Service:       svc,
		ChunkFn:       fakeChunkFunc,
		HashFn:        fakeHashFunc,
		ContentFilter: disabledFilterPtr(),
	})
	stale, newFiles, deleted, valErr = svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection after policy change: %v", valErr)
	}
	if !containsPath(stale, gen) || len(newFiles) != 0 || len(deleted) != 0 {
		t.Fatalf("admitted file must be re-examined: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}
	if err := indexerOptOut.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental: %v", err)
	}
	if entry := sidecarEntryFor(svc, gen); entrySkipped(entry) {
		t.Fatalf("admitted file still carries a skipped record: %q", entry)
	}
	if got := indexedFileCount(svc); got != 2 {
		t.Errorf("indexed file count = %d, want 2", got)
	}
}

// TestSkippedEntry_NeverServedOrEnumerated pins the consumers that must look
// through a skipped record: the corpus hash column (publication), document-ID
// enumeration (a skipped file's empty set is KNOWN, so it never forces the
// materializing fallback), and the lexical rebuild's sidecar walk.
func TestSkippedEntry_NeverServedOrEnumerated(t *testing.T) {
	skipped := "h6|60|600|d42c1bb0ded8|S:cap=4000"
	col, ok := hashColumn(map[string]string{"a.go": "h5|50|500|d42c1bb0ded8|3", "skipped.go": skipped})
	if !ok || len(col) != 1 || col["a.go"] != "h5" {
		t.Errorf("hashColumn = %v (ok=%v), want only the indexed file", col, ok)
	}
	if all, ok := hashColumn(map[string]string{"skipped.go": skipped}); ok || len(all) != 0 {
		t.Errorf("hashColumn(all skipped) = %v (ok=%v), want an empty unpublished column", all, ok)
	}

	svc := setupTestService(t)
	file := filepath.Join(t.TempDir(), "a.go")
	skippedFile := filepath.Join(t.TempDir(), "skipped.go")
	svc.mu.RLock()
	keyFile := svc.fileHashKeyLocked(file)
	keySkipped := svc.fileHashKeyLocked(skippedFile)
	svc.mu.RUnlock()
	svc.AcquireWriteLock()
	svc.current.fileHashes = map[string]string{
		keyFile:    "h5|50|500|d42c1bb0ded8|2",
		keySkipped: skipped,
	}
	svc.ReleaseWriteLock()
	svc.mu.RLock()
	ids, known := svc.sidecarDocumentIDs([]string{file, skippedFile})
	svc.mu.RUnlock()
	want := []string{DocumentID(keyFile, 0), DocumentID(keyFile, 1)}
	if !known || len(ids) != 2 || ids[0] != want[0] || ids[1] != want[1] {
		t.Errorf("sidecarDocumentIDs = %v (known=%v), want exactly the indexed file's IDs %v", ids, known, want)
	}

	idx := NewIndexer(IndexerConfig{Service: svc, ChunkFn: fakeChunkFunc, HashFn: fakeHashFunc})
	if docs, reason := idx.lexicalDocsForSidecarFile("skipped.go", skipped, ""); docs != nil || !strings.HasPrefix(reason, "skipped at index time") {
		t.Errorf("lexicalDocsForSidecarFile(skipped) = %v (%q), want no documents and a skip reason", docs, reason)
	}
	if lexicalSkipUnrepairable("skipped at index time (cap)") {
		t.Error("a recorded skip must not count as an unrepairable lexical skip (nothing to repair)")
	}
}

// TestIndexIncremental_ContentPolicySkippedFileRecordedIncrementally pins the
// INCREMENTAL-ONLY shape (no IndexFull first): a generated file that appears
// between two incremental passes must get its SKIPPED record on the pass that
// first sees it — ValidateCollection reports it new so processFile records
// the verdict — and the next validation takes zero content reads. Without
// that, every 1s-debounced pass re-reads and re-detects the file, breaking
// the "examined once" contract the marker exists for.
func TestIndexIncremental_ContentPolicySkippedFileRecordedIncrementally(t *testing.T) {
	svc := setupTestService(t)
	root := t.TempDir()
	legit := filepath.Join(root, "main.go")
	if err := os.WriteFile(legit, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	indexer := NewIndexer(IndexerConfig{Service: svc, ChunkFn: fakeChunkFunc, HashFn: fakeHashFunc})
	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental (initial): %v", err)
	}

	gen := filepath.Join(root, "mocks_gen.go")
	if err := os.WriteFile(gen, generatedGoSource(8), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental (generated file appears): %v", err)
	}

	entry := sidecarEntryFor(svc, gen)
	skip, ok := fileHashEntrySkipped(entry)
	if !ok || skip.kind != skipKindContentPolicy || skip.detail != string(ContentSkipGenerated) {
		t.Fatalf("generated file's sidecar entry = %q (skip=%+v ok=%v), want a policy verdict recorded on the first incremental pass", entry, skip, ok)
	}
	if got := indexedFileCount(svc); got != 1 {
		t.Errorf("indexed file count = %d, want 1 (skipped files are not indexed files)", got)
	}

	reads := swapReadFileFn(t)
	stale, newFiles, deleted, valErr := svc.ValidateCollection(context.Background(), root, testIgnoreChecker(t, root), false, nil)
	if valErr != nil {
		t.Fatalf("ValidateCollection: %v", valErr)
	}
	if got := reads.Load(); got != 0 {
		t.Errorf("validation took %d content reads, want 0 (the recorded verdict rides the stat fast path)", got)
	}
	if len(stale) != 0 || len(newFiles) != 0 || len(deleted) != 0 {
		t.Fatalf("recorded policy skip must stay seen: stale=%v new=%v deleted=%v", stale, newFiles, deleted)
	}
}

// TestIndexIncremental_ChunkCapSkipDropsOccurrenceRow pins the §3 side of the
// skip verdict (ADR-104 §3 L2): an overlay file that WAS indexed holds an
// N-chunk occurrence row; when a later edit makes the pass skip it, the
// documents go (DeleteDocumentsByIDs drops no rows by design) and the verdict
// must drop the row too — exactly as removeFileHashes does for a deleted
// file. A surviving row out-counts the collection, so chunkRowsComplete() is
// false and the completeness-gated overlay-table flush is deferred for the
// rest of the attach.
func TestIndexIncremental_ChunkCapSkipDropsOccurrenceRow(t *testing.T) {
	svc, indexer, legit, pathological, _ := capSkippedFixture(t)
	h := newChunkStoreHarness(t)
	svc.mu.Lock()
	svc.current.projectPath = h.storage
	svc.current.storeGen = h.gen
	svc.mu.Unlock()

	root := filepath.Dir(legit)
	// First pass: the file is small, so it indexes normally and gets a row.
	if err := os.WriteFile(pathological, []byte(`{"a":1}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := indexer.IndexFull(context.Background(), root); err != nil {
		t.Fatalf("IndexFull: %v", err)
	}
	svc.mu.RLock()
	rowsBefore, completeBefore := len(svc.current.chunkRows), svc.current.chunkRowsComplete()
	svc.mu.RUnlock()
	if rowsBefore != 2 || !completeBefore {
		t.Fatalf("after the first pass: rows=%d complete=%v, want both files' rows and a complete set", rowsBefore, completeBefore)
	}

	// The edit bursts past the cap: the pass deletes the file's documents and
	// records the skip verdict.
	if err := os.WriteFile(pathological, []byte(`{"model":{"vocab":["a","b","c"]}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := indexer.IndexIncremental(context.Background(), root); err != nil {
		t.Fatalf("IndexIncremental: %v", err)
	}
	if skip, ok := fileHashEntrySkipped(sidecarEntryFor(svc, pathological)); !ok || skip.kind != skipKindChunkCap {
		t.Fatalf("post-edit entry = %q, want a cap verdict", sidecarEntryFor(svc, pathological))
	}

	svc.mu.RLock()
	defer svc.mu.RUnlock()
	if _, stale := svc.current.chunkRows[svc.fileHashKeyLocked(pathological)]; stale {
		t.Error("the cap-skipped file's §3 occurrence row survived the skip verdict")
	}
	if !svc.current.chunkRowsComplete() {
		t.Error("chunkRowsComplete = false: the surviving row out-counts the collection and defers the overlay-table flush")
	}
}
