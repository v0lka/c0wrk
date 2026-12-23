package vectorindex

// The indexer half of delta corpus assembly (ADR-166): the EnsureCorpus build
// callback decides between a delta from the nearest published corpus and the
// ordinary full pass. A delta is committed to only when the base qualifies
// (same chunker fingerprint, at least one unchanged file to carry); from
// there it runs as a build like any other — the working store is bound to
// the snapshot key, the ordinary pipeline indexes the changed files, and
// PublishCorpus drives the same publication gate — with three additions:
//
//   - the base's lexical leg is CLONED into the snapshot's lexical directory
//     before the store opens it (bleve rebuilds nothing for unchanged files);
//   - the carried files' occurrence rows are seeded as pending §3 rows and
//     the superseded lexical entries of changed/removed files are pruned
//     before the pipeline upserts the new ones into the clone;
//   - the partial chromem leg is stripped after publication: it holds only
//     the changed files' documents, and the §3 table is the publication.
//
// Any doubtful step — a declined diff, a failed clone, a pipeline or publish
// error — returns to the caller, which discards whatever the attempt left
// and runs the full pass from an empty store. A delta therefore never
// changes WHAT is published, only how much work producing it takes.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// buildSnapshotCorpus is the EnsureCorpus build callback (the ADR-104 §4
// lease and the ADR-164 slot are held by the caller): a delta from the
// nearest published corpus when one qualifies, otherwise the ordinary full
// pass. Every release below is ownership-gated exactly like the full pass's
// (CloseWorkingStoreIfCurrent — see attachSnapshotPass's callback comment).
func (idx *Indexer) buildSnapshotCorpus(ctx context.Context, workspacePath, key string) error {
	base := idx.service.NearestPublishedCorpus(key)
	if base == nil {
		// No qualifying base means a FULL build — but key's snapshot
		// directory may still hold a PREVIOUS process's delta debris: the
		// lexical leg cloned from a base before the process died between the
		// clone and publication. That clone is the base commit's leg (a
		// superset with entries for files this commit deleted or edited,
		// none of which a corpus build removes), so the full pass must start
		// from an empty snapshot directory exactly like the declined-delta
		// fallback below.
		if err := idx.resetCorpusBuildStore(key); err != nil {
			return err
		}
		return idx.buildCorpusFull(ctx, workspacePath, key)
	}
	baseKey := base.Key
	done, dErr := idx.indexDelta(ctx, workspacePath, key, base)
	base.Release()
	switch {
	case dErr != nil:
		idx.logger.Warn("vector corpus: delta build failed; falling back to a full build",
			"snapshot", key, "base", baseKey, "error", dErr)
	case done:
		return nil
	default:
		idx.logger.Info("vector corpus: delta build declined; running a full build",
			"snapshot", key, "base", baseKey)
	}
	// The attempt may have bound the working store to key and cloned a
	// lexical leg into the snapshot directory, so both must go before the
	// full pass.
	if err := idx.resetCorpusBuildStore(key); err != nil {
		return err
	}
	return idx.buildCorpusFull(ctx, workspacePath, key)
}

// resetCorpusBuildStore clears whatever a previous attempt left bound to key
// before a full pass. A store still bound to key would make BuildCorpusStore
// a no-op and IndexFull would commit over the partial state, and a surviving
// clone would hand the fresh lexical open stale entries no later pass
// deletes. The discard is reported, never assumed — building over a clone the
// OS refused to remove (Windows handle ordering) is exactly the partial corpus
// the fallback exists to avoid.
func (idx *Indexer) resetCorpusBuildStore(key string) error {
	idx.service.CloseWorkingStoreIfCurrent(key)
	if err := idx.service.DiscardUnpublishedCorpus(key); err != nil {
		return fmt.Errorf("resetting the corpus build store of %s: %w", key, err)
	}
	return nil
}

// buildCorpusFull is the ordinary full corpus build: bind the working store
// to the snapshot key, run the full pass through the ordinary pipeline,
// publish, and only then release the corpus's read-write residents.
func (idx *Indexer) buildCorpusFull(ctx context.Context, workspacePath, key string) error {
	if err := idx.service.BuildCorpusStore(ctx, key); err != nil {
		return err
	}
	if err := idx.IndexFull(ctx, workspacePath); err != nil {
		idx.service.CloseWorkingStoreIfCurrent(key)
		return err
	}
	if err := idx.service.PublishCorpus(ctx, key); err != nil {
		idx.service.CloseWorkingStoreIfCurrent(key)
		return err
	}
	idx.service.CloseWorkingStoreIfCurrent(key)
	return nil
}

// deltaCarried is one unchanged file's contribution to a delta: its base
// row, copied verbatim (its chunk records are the base's — content-
// addressed and shared across snapshots of the generation), and the stat
// facts its seeded sidecar entry carries.
type deltaCarried struct {
	row   occurrenceRow
	size  int64
	mtime int64
}

// deltaDiff is the content diff between the walked tree and the base corpus:
// files whose blob hash still matches are carried, everything else the walk
// reached is indexed through the ordinary pipeline, and the base rows behind
// changed or vanished paths are the superseded lexical entries to prune.
type deltaDiff struct {
	carried []deltaCarried
	// changed lists ABSOLUTE paths to index (new files, edited files, and
	// files the diff could not read — the pipeline's own read guards decide
	// their fate, so a transient read error costs a re-index, never a wrong
	// row).
	changed []string
	// stale holds the base rows of CHANGED paths: their previous chunk
	// indices must leave the cloned lexical leg before the pipeline upserts
	// the new version (a shorter new version would otherwise keep the old
	// version's tail indices alive).
	stale []occurrenceRow
	// removed holds the base rows whose path left the walk — deleted, or
	// excluded by the current ignore policy (the walk re-decides membership,
	// so an ignore-fingerprint change needs no gate of its own).
	removed []occurrenceRow
}

// indexDelta assembles key's corpus from base. done reports that the corpus
// was PUBLISHED by the delta; (false, nil) is a decline (nothing was
// changed, the caller builds fully); an error is a failed attempt after
// which the caller discards the debris and builds fully.
func (idx *Indexer) indexDelta(ctx context.Context, workspacePath, key string, base *PublishedCorpus) (done bool, err error) {
	// The rows' chunk boundaries belong to the chunker that produced them:
	// a base chunked under another fingerprint has nothing to carry.
	if base.ChunkerFP != idx.service.chunkerFingerprint {
		idx.logger.Info("vector corpus: delta declined — the base was chunked under another fingerprint",
			"snapshot", key, "base", base.Key,
			"base_chunker_fp", base.ChunkerFP, "chunker_fp", idx.service.chunkerFingerprint)
		return false, nil
	}
	idx.service.SetWorkspaceRoot(workspacePath)

	// The diff walks and hashes every file before any state changes: a
	// decline below leaves the store exactly as the caller found it.
	wd := idx.startPassWatchdog()
	defer wd.stop()
	wd.watchContext(ctx)
	wd.heartbeat(StageWalkValidation, "")
	walkStarted := time.Now()
	walk, err := walkProjectFilesDetailed(workspacePath, idx.resolverFor(workspacePath), idx.maxFileSize, idx.includeSubmodules, newWalkHeartbeater(wd, StageWalkValidation).entry)
	idx.telemetry.observe(StageWalkValidation, len(walk.Files), time.Since(walkStarted))
	if err != nil {
		return false, fmt.Errorf("walking project files: %w", err)
	}
	if len(walk.Gaps) > 0 {
		idx.logger.Warn("workspace walk skipped unreadable entries; indexing the reachable files",
			"skipped", len(walk.Gaps), "path", walk.Gaps[0].Path, "error", walk.Gaps[0].Err)
	}
	wd.heartbeat(StageReadHashChunk, "")
	diffStarted := time.Now()
	// The hash stage reads every walked file. It spends from the SAME
	// per-pass read-timeout skip budget as the pipeline: each timed-out read
	// strands one goroutine (a kernel-blocked read cannot be cancelled), so
	// the stage must not run unbounded reads while holding the process-wide
	// ADR-164 build slot and the base's lease. A spent budget aborts the
	// diff; the caller falls back to the full build, whose pipeline is
	// budgeted too.
	diff, diffErr := idx.deltaDiff(workspacePath, base, walk.Files,
		newWalkHeartbeater(wd, StageReadHashChunk).entry, newReadSkipBudget(fileReadTimeoutSkipBudget))
	idx.telemetry.observe(StageReadHashChunk, len(walk.Files), time.Since(diffStarted))
	if diffErr != nil {
		return false, fmt.Errorf("hashing walked files for the delta: %w", diffErr)
	}
	if len(diff.carried) == 0 {
		idx.logger.Info("vector corpus: delta declined — the base shares no unchanged file with the tree",
			"snapshot", key, "base", base.Key, "files", len(walk.Files))
		return false, nil
	}

	// Committed to the delta: the same readiness cycle and terminal
	// progress contract as IndexFull (a pass entered not-ready keeps the
	// historical MarkNotReady→RestoreReady cycle; a failure emits the
	// terminal "ready"/"unavailable" event instead of leaving stale
	// progress behind).
	if !idx.service.IsReady() || !idx.service.queryableCollection() {
		readyGen := idx.service.MarkNotReady()
		defer idx.service.RestoreReady(readyGen)
	}
	defer func() {
		if err != nil {
			if !idx.service.HasCollection() {
				idx.onProgress(PhaseBoth, IndexStateUnavailable, 0, 0, "")
				return
			}
			idx.onProgress(PhaseBoth, IndexStateReady, 0, 0, "")
		}
	}()
	idx.onProgress(PhaseBoth, IndexStateIndexing, 0, len(diff.changed), "")

	// Clone the base's lexical leg into the snapshot's directory BEFORE the
	// store opens it: corpus builds always target snapshots/<oid>/lexical
	// (workingLexicalDirLocked), so the open finds a populated index. The
	// clone replaces the directory wholesale — an unpublished snapshot's
	// directory holds at most the debris of an interrupted attempt.
	target := snapshotDir(base.genDir, key)
	if err := cloneLexicalDir(base.LexicalDir, filepath.Join(target, "lexical")); err != nil {
		return false, fmt.Errorf("cloning the lexical leg of %s into %s: %w", base.Key, key, err)
	}
	if err := idx.service.BuildCorpusStore(ctx, key); err != nil {
		return false, err
	}
	// The corpus gate reads the walk's gaps off the store they belong to,
	// so the report lands only once the working store IS the corpus.
	idx.service.noteWalkGaps(key, walk.Gaps)
	rows := make([]occurrenceRow, 0, len(diff.carried))
	sidecar := make(map[string]string, len(diff.carried))
	for _, c := range diff.carried {
		rows = append(rows, c.row)
		sidecar[c.row.Path] = corpusAdoptionEntry(c.row.BlobHash, c.size, c.mtime, idx.service.chunkerFingerprint)
	}
	if err := idx.service.SeedDeltaCorpus(key, base.Key, rows, sidecar); err != nil {
		return false, err
	}

	wd.suspend()
	pass := idx.beginIndexPass()
	wd.resume()
	defer pass.release()
	pass.wd = wd

	// Prune the superseded lexical entries of changed and removed files
	// from the clone BEFORE indexing: the pipeline upserts the new version
	// of a changed path over indices it shares with the old one, and only
	// this prune removes the old version's surplus. The working chromem
	// collection is fresh — nothing to delete there.
	ids := make([]string, 0, 64)
	for _, group := range [][]occurrenceRow{diff.stale, diff.removed} {
		for _, row := range group {
			for _, occ := range row.Chunks {
				ids = append(ids, DocumentID(row.Path, occ.Index))
			}
		}
	}
	if len(ids) > 0 {
		pass.wd.heartbeat(StageBleveUpsert, "")
		if err := pass.window("pruning superseded lexical entries", func() error {
			return idx.service.deleteLexicalEntriesLocked(ctx, ids)
		}); err != nil {
			return false, err
		}
	}
	if _, perr := idx.indexPrepared(ctx, diff.changed, indexPipelineOpts{
		state:         IndexStateIndexing,
		total:         len(diff.changed),
		countSkipped:  true,
		cancelMsg:     "delta corpus build cancelled",
		skipLogLabel:  "skipping file during delta corpus build",
		batchLogLabel: " (delta)",
		root:          workspacePath,
	}, pass); perr != nil {
		return false, perr
	}
	if err := idx.service.PublishCorpus(ctx, key); err != nil {
		return false, err
	}
	idx.onProgress(PhaseBoth, IndexStateReady, len(diff.changed), len(diff.changed), "")
	pruned := 0
	for _, row := range diff.stale {
		pruned += len(row.Chunks)
	}
	for _, row := range diff.removed {
		pruned += len(row.Chunks)
	}
	idx.logger.Info("delta corpus build complete",
		"snapshot", key, "base", base.Key, "referenced", base.Referenced,
		"carried_files", len(diff.carried), "indexed_files", len(diff.changed),
		"removed_files", len(diff.removed), "pruned_lexical_entries", pruned)

	idx.service.CloseWorkingStoreIfCurrent(key)
	if err := idx.service.StripPartialV1CollectionLeg(key); err != nil {
		idx.logger.Warn("vector corpus: could not strip the delta's partial v1 collection leg; the hygiene sweep reaps it",
			"snapshot", key, "error", err)
	}
	return true, nil
}

// deltaFileFacts are the facts the diff needs from one walked file: its raw
// blob hash (the same hash processFile records — RAW bytes, before any
// sanitization) and the stat facts the seeded sidecar entry carries.
type deltaFileFacts struct {
	hash  string
	size  int64
	mtime int64
}

// hashFileForDelta reads and hashes one walked file under the per-file read
// watchdog. ok is false for a file that cannot be stat'ed as regular or read
// within the deadline — the caller indexes it through the pipeline, whose own
// guards (binary header, read-timeout skip budget) decide. A timed-out read
// spends one allowance of the pass's read-timeout skip budget (the same
// budget the pipeline draws on), and a spent budget returns
// ErrReadSkipBudgetExhausted so the diff aborts instead of stranding one
// reader goroutine per walked file.
func (idx *Indexer) hashFileForDelta(abs string, budget *readSkipBudget) (deltaFileFacts, bool, error) {
	info, err := os.Stat(abs)
	if err != nil || !info.Mode().IsRegular() {
		return deltaFileFacts{}, false, nil //nolint:nilerr // unstatable or non-regular: the pipeline decides
	}
	if budget != nil && budget.exhausted() {
		return deltaFileFacts{}, false, fmt.Errorf("reading file %s: %w: skipping before the read", abs, ErrReadSkipBudgetExhausted)
	}
	readFileFn := idx.readFileFn
	content, timedOut, err := boundedRead(fileReadWatchdogTimeout, func() ([]byte, error) {
		return readFileFn(abs)
	})
	if timedOut {
		if skipErr := readTimeoutSkipError(abs, budget); errors.Is(skipErr, ErrReadSkipBudgetExhausted) {
			return deltaFileFacts{}, false, skipErr
		}
		return deltaFileFacts{}, false, nil //nolint:nilerr // tolerated read timeout: the pipeline decides
	}
	if err != nil {
		// An unreadable file is not a diff error: it lands in `changed` and
		// the pipeline's own read guards decide its fate.
		return deltaFileFacts{}, false, nil //nolint:nilerr // unreadable: indexed by the pipeline
	}
	return deltaFileFacts{hash: idx.hashFn(content), size: info.Size(), mtime: info.ModTime().UnixNano()}, true, nil
}

// deltaDiff classifies every walked file against the base corpus by blob
// hash and derives the superseded rows. heartbeat receives each file's path
// (the per-file liveness feed of a potentially long hashing stage). budget is
// the pass's read-timeout skip budget: a spent budget returns an error and
// aborts the diff.
func (idx *Indexer) deltaDiff(workspacePath string, base *PublishedCorpus, files []string, heartbeat func(string), budget *readSkipBudget) (deltaDiff, error) {
	var d deltaDiff
	seen := make(map[string]struct{}, len(files))
	changed := make(map[string]struct{})
	for _, abs := range files {
		if heartbeat != nil {
			heartbeat(abs)
		}
		rel := relPathFromAbs(workspacePath, abs)
		if rel == "" {
			rel = filepath.ToSlash(abs)
		}
		seen[rel] = struct{}{}
		facts, ok, hashErr := idx.hashFileForDelta(abs, budget)
		if hashErr != nil {
			return deltaDiff{}, hashErr
		}
		if row, inBase := base.row(rel); ok && inBase && row.BlobHash == facts.hash {
			d.carried = append(d.carried, deltaCarried{row: row, size: facts.size, mtime: facts.mtime})
			continue
		}
		changed[rel] = struct{}{}
		d.changed = append(d.changed, abs)
	}
	for _, row := range base.Rows {
		if _, present := seen[row.Path]; !present {
			d.removed = append(d.removed, row)
			continue
		}
		if _, edited := changed[row.Path]; edited {
			d.stale = append(d.stale, row)
		}
	}
	return d, nil
}
