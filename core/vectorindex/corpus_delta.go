package vectorindex

// Delta corpus assembly (ADR-166, amends ADR-104 §4): a NEW commit's corpus
// is built from the NEAREST published corpus instead of from scratch. Under
// ADR-104 a snapshot corpus is immutable and every snapshot is a whole
// chromem collection, so each new commit paid a full pass — walk, chunk,
// embed (cache-spared), commit, lexical build — over a tree that usually
// differs from the previous commit by a handful of files. The §3 chunk-record
// store already makes the expensive part shareable: chunk records are
// content-addressed per generation, so an unchanged file's chunks exist on
// disk and its occurrence row is a pure function of its bytes. This file is
// the registry/service half of the delta:
//
//   - NearestPublishedCorpus finds the base (the newest §3-published corpus
//     of the current generation, a refs/-referenced one winning a tie) and
//     hands it out UNDER ITS BUILD LEASE, which is what protects the base
//     from the reachability GC and from a concurrent writer for the delta's
//     duration (ProtectedKeys counts every live lease);
//   - the indexer half (indexer_delta.go) walks the tree, carries the rows
//     of every file whose blob hash still matches, clones the base's lexical
//     leg, prunes the lexical entries of changed/removed files, runs the
//     ordinary pipeline over the changed files only, and publishes with
//     `delta_from` naming the base in BOTH publication records (table.json
//     and corpus.json);
//   - any doubtful step — no base, a chunker-fingerprint mismatch, a failed
//     clone, a declined diff — falls back to the ordinary full build, so the
//     delta is a pure optimization: a corpus is published by exactly the same
//     gate (chunks-before-tables, the count rule, the lexical-leg contract)
//     whichever path produced it.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/v0lka/fl1nt/safeio"
)

// PublishedCorpus is the read-only description of one published snapshot
// corpus a delta build may carry from (ADR-166): its occurrence rows and the
// fingerprints they were derived under, the on-disk lexical leg a delta
// clones, and the per-key build lease that protects all of it for as long
// as the delta runs. Release settles the lease; a corpus is handed out at
// most once per lookup and must be released exactly once.
type PublishedCorpus struct {
	// Key is the snapshot's store key (snap_<oid16>) — the value a delta
	// records as delta_from.
	Key string
	// CreatedAt is the base's publication time (table.json created_at) —
	// the ordering key of "nearest".
	CreatedAt time.Time
	// ChunkerFP / IgnoreFP are the fingerprints the rows were derived under.
	// A chunker mismatch is a doubtful step: the rows' chunk boundaries
	// belong to another chunker, so the caller builds fully. The ignore
	// fingerprint is informational — membership is re-decided by the delta's
	// own walk, and files the new policy excludes surface as removed rows.
	ChunkerFP string
	IgnoreFP  string
	// Files maps occurrence path → blob hash (the rows' hash column).
	Files map[string]string
	// Rows are the §3 occurrence rows, sorted by path (the table's encode
	// order). Owned by this value — never aliased to a live handle.
	Rows []occurrenceRow
	// byPath indexes Rows by occurrence path.
	byPath map[string]occurrenceRow
	// LexicalDir is the base's on-disk bleve directory (the §3 snapshot
	// directory's leg, or the legacy per-key path a migrated snapshot keeps).
	LexicalDir string
	// Referenced reports whether some refs/ record (a branch tip or a live
	// root's view) names the snapshot — the tie-breaker of "nearest".
	Referenced bool

	cs       *corpusStore
	genDir   string
	released bool
}

// row returns the base row of one occurrence path.
func (p *PublishedCorpus) row(path string) (occurrenceRow, bool) {
	if p == nil {
		return occurrenceRow{}, false
	}
	row, ok := p.byPath[path]
	return row, ok
}

// Release settles the base's build lease. Idempotent; a nil corpus and an
// already-released one are no-ops. A waiter that queued on the lease (a
// quarantine repair of the base) re-checks the publication and proceeds.
func (p *PublishedCorpus) Release() {
	if p == nil || p.cs == nil || p.released {
		return
	}
	p.released = true
	p.cs.endBuild(p.Key, nil)
}

// NearestPublishedCorpus finds the published snapshot corpus nearest to a
// new commit's build and hands it out under its build lease (see
// PublishedCorpus). Candidates are the current generation's §3-published
// corpora — table.json present AND a live lexical leg, the same servable
// shape publishedCompatible demands; a v1-only publication carries no
// occurrence rows to carry and is never a base — excluding excludeKey. The
// nearest is the one with the newest created_at (the tree state the store
// most recently completed), a refs/-referenced corpus winning a tie. Only
// the nearest candidate is tried: a base whose lease is taken, whose table
// does not load, or whose generation is not the caller's era is a doubtful
// step, and the caller builds fully (nil). Callers MUST Release.
func (r *CorpusRegistry) NearestPublishedCorpus(storageRoot, excludeKey, embeddingFP string, dims int) *PublishedCorpus {
	if r == nil {
		return nil
	}
	cs := r.storeFor(storageRoot)
	if cs == nil {
		return nil
	}
	return cs.nearestPublishedCorpus(excludeKey, embeddingFP, dims)
}

// nearestPublishedCorpus is NearestPublishedCorpus on one store.
func (cs *corpusStore) nearestPublishedCorpus(excludeKey, embeddingFP string, dims int) *PublishedCorpus {
	if cs == nil {
		return nil
	}
	genDir, gen, ok := readCurrentGeneration(cs.root)
	if !ok || !gen.compatible(embeddingFP, dims) {
		return nil // no §3 tree, or a foreign-era one: nothing to carry
	}
	refs, refsOK := readRootRefs(cs.root)
	referenced := func(key string) bool {
		if !refsOK {
			return false
		}
		for _, ref := range refs {
			if ref.Snapshot == key {
				return true
			}
		}
		return false
	}
	type candidate struct {
		key        string
		created    time.Time
		referenced bool
	}
	var candidates []candidate
	for _, key := range storeSnapshotKeys(genDir) {
		if key == excludeKey {
			continue
		}
		cs.mu.Lock()
		_, blocked := cs.damaged[key]
		cs.mu.Unlock()
		if blocked || !snapshotTablePublished(genDir, key) {
			continue
		}
		if _, ok := corpusLexicalDirOnDisk(genDir, cs.root, key); !ok {
			continue // a table whose lexical leg vanished is not servable
		}
		header := readSnapshotHeader(genDir, key)
		if header == nil {
			continue
		}
		candidates = append(candidates, candidate{
			key:        key,
			created:    parseRFC3339(header.CreatedAt),
			referenced: referenced(key),
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].created.Equal(candidates[j].created) {
			return candidates[i].created.After(candidates[j].created)
		}
		if candidates[i].referenced != candidates[j].referenced {
			return candidates[i].referenced
		}
		return candidates[i].key < candidates[j].key
	})
	if len(candidates) == 0 {
		return nil
	}
	nearest := candidates[0]
	started, _ := cs.beginBuild(nearest.key)
	if !started {
		// Another writer owns the base (a quarantine repair, a concurrent
		// delta). Doubtful — the caller builds fully rather than wait.
		return nil
	}
	rows, header, err := loadSnapshotTable(genDir, nearest.key)
	if err != nil {
		cs.endBuild(nearest.key, nil)
		return nil
	}
	lexicalDir, _ := corpusLexicalDirOnDisk(genDir, cs.root, nearest.key)
	p := &PublishedCorpus{
		Key:        nearest.key,
		CreatedAt:  parseRFC3339(header.CreatedAt),
		ChunkerFP:  header.ChunkerFP,
		IgnoreFP:   header.IgnoreFP,
		Files:      make(map[string]string, len(rows)),
		Rows:       rows,
		byPath:     make(map[string]occurrenceRow, len(rows)),
		LexicalDir: lexicalDir,
		Referenced: nearest.referenced,
		cs:         cs,
		genDir:     genDir,
	}
	for _, row := range rows {
		p.Files[row.Path] = row.BlobHash
		p.byPath[row.Path] = row
	}
	return p
}

// readSnapshotHeader loads only the snapshot's table.json (the completion
// marker and its counts/fingerprints) — the cheap ranking read that must
// never touch the occurrence table; nil when absent or unparsable.
func readSnapshotHeader(genDir, snapKey string) *snapshotTable {
	data, err := safeio.ReadFile(filepath.Join(snapshotDir(genDir, snapKey), snapshotTableName))
	if err != nil {
		return nil
	}
	var h snapshotTable
	if json.Unmarshal(data, &h) != nil || h.Format != storeFormatV2Generation {
		return nil
	}
	return &h
}

// parseRFC3339 parses a publication record's created_at; the zero time when
// absent or malformed (an undated publication ranks oldest, never fails the
// lookup).
func parseRFC3339(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}
	}
	return t
}

// corpusLexicalDirOnDisk resolves a snapshot's on-disk lexical directory
// across its two legs, in the priority openCorpusLexicalReadOnly applies
// (the §3 snapshot directory first, the legacy per-key path second). ok is
// false when neither exists — a delta has nothing to clone.
func corpusLexicalDirOnDisk(genDir, storageRoot, snapKey string) (string, bool) {
	if dir := filepath.Join(snapshotDir(genDir, snapKey), "lexical"); pathExists(dir) {
		return dir, true
	}
	if dir := lexicalIndexPath(storageRoot, snapKey); pathExists(dir) {
		return dir, true
	}
	return "", false
}

// cloneLexicalDir copies one lexical index directory tree — the index meta,
// the store/*.zap segments and the gate file — into dst, replacing whatever
// an interrupted earlier attempt left there. The source is a PUBLISHED
// corpus's immutable leg: only ever opened read-only (no writer, no
// persister), so a plain file copy is a consistent snapshot of it, and the
// copy's gate file is a fresh inode whose flock nobody holds. Symlinks and
// special files are skipped: a lexical index holds regular files only, and
// a planted link must not redirect the copy. A package-level var so a test
// can steer the clone error path (the fallback-to-full acceptance case).
var cloneLexicalDir = func(src, dst string) error {
	if err := os.RemoveAll(dst); err != nil {
		return err
	}
	return filepath.WalkDir(src, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		switch {
		case d.IsDir():
			return ensureRealDir(target, 0o750)
		case d.Type().IsRegular():
			return copyRegularFile(path, target, 0o600)
		default:
			return nil
		}
	})
}

// copyRegularFile streams one regular file into dst with safeio's
// regular-file guards on both ends (a FIFO or device at either path is
// refused, never opened) — never ReadFile, whose document cap a large zap
// segment exceeds.
func copyRegularFile(src, dst string, perm fs.FileMode) error {
	in, err := safeio.Open(src)
	if err != nil {
		return err
	}
	defer in.Close() //nolint:errcheck // read-only source close
	out, err := safeio.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// DiscardUnpublishedCorpus resets EVERY artifact a corpus build for key may
// have left behind, for a build that restarts from scratch (the full-build
// fallback of a declined or failed delta, ADR-166): the v1 store legs
// (resetUnpublishedCorpusStore) and the §3 snapshot directory itself — the
// torn tables or half-cloned lexical leg of an interrupted attempt. Nothing
// published is ever touched: the caller holds key's build lease, which
// EnsureCorpus takes only for an UNPUBLISHED key; the content-addressed
// chunk records stay (shared across snapshots). The caller must have closed
// the working store first — an open lexical reader keeps its files alive on
// Windows, and a removal that fails is reported so the caller fails closed
// instead of building over a stale clone.
func (r *CorpusRegistry) DiscardUnpublishedCorpus(storageRoot, key string) error {
	if r == nil {
		return errors.New("corpus registry not wired")
	}
	cs := r.storeFor(storageRoot)
	if cs == nil {
		return errors.New("corpus registry is closed")
	}
	cs.resetUnpublishedCorpusStore(storageRoot, key)
	if genDir, _, ok := readCurrentGeneration(storageRoot); ok {
		if err := os.RemoveAll(snapshotDir(genDir, key)); err != nil {
			return err
		}
	}
	return nil
}

// StripPartialV1CollectionLeg removes every chromem collection directory
// under key's v1 branch root and keeps corpus.json/manifest.json. A delta
// build's working collection holds ONLY the changed files' documents — a v1
// leg the fallback open would otherwise serve as if complete (the handle
// cache re-serves a v1 handle without re-checking publication) — so the leg
// is removed the moment the §3 table is the publication: the same
// corpus.json-without-a-collection shape a migrated snapshot reaches when
// the hygiene sweep reaps its v1 store. Must run after the working store
// closed (the collection's gob files are the DB's open handles).
//
// A chromem collection directory is NOT named after the collection: the DB
// root already carries collectionName(key) and chromem stores each
// collection under hash2hex(name) — the 8-hex shape isLegacyCollectionDirName
// recognises (chromem-go db.go/persistence.go). The strip therefore sweeps
// the DB root for that shape (plus any stray *.gob at the root) instead of
// computing one hash, and fails closed when a collection directory survives.
func (r *CorpusRegistry) StripPartialV1CollectionLeg(storageRoot, key string) error {
	if r == nil {
		return errors.New("corpus registry not wired")
	}
	root := branchRootPath(storageRoot, key)
	entries, err := os.ReadDir(root)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if !isLegacyCollectionDirName(name) && filepath.Ext(name) != ".gob" {
			continue
		}
		if err := os.RemoveAll(filepath.Join(root, name)); err != nil {
			return err
		}
	}
	remaining, err := os.ReadDir(root)
	if err != nil {
		return err
	}
	for _, e := range remaining {
		if isLegacyCollectionDirName(e.Name()) {
			return fmt.Errorf("partial v1 collection leg of %s survived the strip: %s", key, e.Name())
		}
	}
	return nil
}

// NearestPublishedCorpus resolves the delta base for snapKey's build through
// the wired registry, gated on this service's own era identity. A service
// without a project or a registry finds nothing (the caller builds fully).
func (s *Service) NearestPublishedCorpus(snapKey string) *PublishedCorpus {
	if s.corpusRegistry == nil {
		return nil
	}
	s.mu.RLock()
	storage := s.current.projectPath
	s.mu.RUnlock()
	if storage == "" {
		return nil
	}
	return s.corpusRegistry.NearestPublishedCorpus(storage, snapKey, s.embeddingCacheFingerprint, s.embeddingDimension)
}

// SeedDeltaCorpus binds a delta build's working store to its base: the
// carried files' occurrence rows become the pending §3 rows (each marked
// carried — its documents live in the BASE's chunk records, never in this
// build's working collection, which is what the count rule must account
// for), their sidecar entries are seeded so PublishCorpus's manifest covers
// every file, and delta_from records the base for both publication records.
// The working store must already be snapKey's under an adopted §3 generation
// — a delta without the §3 form has nothing to carry. Caller must not hold
// s.mu; the seed runs under one write window.
func (s *Service) SeedDeltaCorpus(snapKey, baseKey string, rows []occurrenceRow, sidecar map[string]string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	ps := s.current
	if ps == nil || ps.currentBranch != snapKey {
		return fmt.Errorf("seeding the delta corpus for %s: the working store is not the corpus build store", snapKey)
	}
	if ps.storeGen == "" {
		return fmt.Errorf("seeding the delta corpus for %s: the store adopted no §3 generation", snapKey)
	}
	ps.chunkRows = make(map[string]occurrenceRow, len(rows))
	ps.carriedRows = make(map[string]struct{}, len(rows))
	for _, row := range rows {
		row.Chunks = append([]chunkOccurrence(nil), row.Chunks...)
		ps.chunkRows[row.Path] = row
		ps.carriedRows[row.Path] = struct{}{}
	}
	if ps.fileHashes == nil {
		ps.fileHashes = make(map[string]string, len(sidecar))
	}
	for rel, entry := range sidecar {
		ps.fileHashes[rel] = entry
	}
	ps.deltaFrom = baseKey
	return nil
}

// deleteLexicalEntriesLocked removes ids from the working store's lexical
// index — the delta's prune of superseded entries (a changed file's previous
// chunk indices, a removed file's occurrences) before the pipeline upserts
// the new ones into the cloned leg. The caller must hold s.mu (write) and
// have validated the working-store identity (the pass window).
func (s *Service) deleteLexicalEntriesLocked(ctx context.Context, ids []string) error {
	if len(ids) == 0 || s.current.lexical == nil {
		return nil
	}
	if err := s.current.lexical.Delete(ctx, ids); err != nil {
		return fmt.Errorf("pruning %d superseded lexical entries: %w", len(ids), err)
	}
	return nil
}

// DiscardUnpublishedCorpus resets every artifact of snapKey's unpublished
// build for a from-scratch restart (see CorpusRegistry.DiscardUnpublishedCorpus).
func (s *Service) DiscardUnpublishedCorpus(snapKey string) error {
	if s.corpusRegistry == nil {
		return errors.New("vector corpus registry not wired")
	}
	s.mu.RLock()
	storage := s.current.projectPath
	s.mu.RUnlock()
	if storage == "" {
		return errors.New("no project initialized; call SetProject first")
	}
	return s.corpusRegistry.DiscardUnpublishedCorpus(storage, snapKey)
}

// StripPartialV1CollectionLeg removes the delta build's partial chromem leg
// (see CorpusRegistry.StripPartialV1CollectionLeg).
func (s *Service) StripPartialV1CollectionLeg(snapKey string) error {
	if s.corpusRegistry == nil {
		return errors.New("vector corpus registry not wired")
	}
	s.mu.RLock()
	storage := s.current.projectPath
	s.mu.RUnlock()
	if storage == "" {
		return errors.New("no project initialized; call SetProject first")
	}
	return s.corpusRegistry.StripPartialV1CollectionLeg(storage, snapKey)
}
