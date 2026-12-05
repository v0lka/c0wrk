package vectorindex

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"
)

const searchRepairTimeout = 30 * time.Second

type lexicalFuseKey struct {
	scope QuarantineScope
	key   string
}

type lexicalFuseRecord struct {
	streak int32
	reason string
}

// selectLexicalFuses requires the Service write lock.
func (ps *projectState) selectLexicalFuses(rootKey, snapKey string) {
	if ps.fuseHistory == nil {
		ps.fuseHistory = make(map[lexicalFuseKey]lexicalFuseRecord)
	}
	if ps.overlayFuseKey != rootKey {
		ps.fuseHistory[lexicalFuseKey{QuarantineOverlayStore, ps.overlayFuseKey}] = lexicalFuseRecord{ps.overlayLexDamageStreak.Load(), ps.overlayLexFuseReason}
		r := ps.fuseHistory[lexicalFuseKey{QuarantineOverlayStore, rootKey}]
		ps.overlayFuseKey = rootKey
		ps.overlayLexDamageStreak.Store(r.streak)
		ps.overlayLexDisabled.Store(r.reason != "")
		ps.overlayLexFuseReason = r.reason
	}
	if ps.corpusFuseKey != snapKey {
		ps.fuseHistory[lexicalFuseKey{QuarantineCorpusStore, ps.corpusFuseKey}] = lexicalFuseRecord{ps.corpusLexDamageStreak.Load(), ps.corpusLexFuseReason}
		r := ps.fuseHistory[lexicalFuseKey{QuarantineCorpusStore, snapKey}]
		ps.corpusFuseKey = snapKey
		ps.corpusLexDamageStreak.Store(r.streak)
		ps.corpusLexDisabled.Store(r.reason != "")
		ps.corpusLexFuseReason = r.reason
	}
}

func (s *Service) enqueueSearchRepair(err error) {
	var d *damagedLegError
	if !errors.As(err, &d) || s.corpusRegistry == nil {
		return
	}
	s.repairMu.Lock()
	defer s.repairMu.Unlock()
	if s.closed.Load() {
		return
	}
	var fresh []damagedLeg
	for _, leg := range d.legs {
		duplicate := func(job *damagedLegError) bool {
			if job == nil || job.ps != d.ps {
				return false
			}
			for _, old := range job.legs {
				if old.scope == leg.scope && old.corpusHandle == leg.corpusHandle && old.overlayLexical == leg.overlayLexical {
					return true
				}
			}
			return false
		}
		if duplicate(s.repairActive) {
			continue
		}
		seen := false
		for _, job := range s.repairJobs {
			if duplicate(job) {
				seen = true
				break
			}
		}
		if !seen {
			fresh = append(fresh, leg)
		}
	}
	if len(fresh) == 0 {
		return
	}
	s.repairJobs = append(s.repairJobs, &damagedLegError{ps: d.ps, storage: d.storage, legs: fresh})
	if s.repairCancel == nil {
		ctx, cancel := context.WithCancel(context.Background())
		s.repairCancel = cancel
		s.repairWG.Add(1)
		go s.runSearchRepairs(ctx)
	}
}

func (s *Service) runSearchRepairs(ctx context.Context) {
	defer s.repairWG.Done()
	for {
		s.repairMu.Lock()
		if len(s.repairJobs) == 0 || ctx.Err() != nil {
			s.repairCancel()
			s.repairCancel = nil
			s.repairJobs = nil
			s.repairActive = nil
			s.repairMu.Unlock()
			return
		}
		d := s.repairJobs[0]
		s.repairJobs[0] = nil
		s.repairJobs = s.repairJobs[1:]
		s.repairActive = d
		s.repairMu.Unlock()
		s.healDamagedLeg(ctx, d)
	}
}

func (s *Service) stopSearchRepairs() {
	s.repairMu.Lock()
	if s.repairCancel != nil {
		s.repairCancel()
	}
	s.repairMu.Unlock()
	s.repairWG.Wait()
}

func (s *Service) healDamagedLeg(parent context.Context, err error) {
	var d *damagedLegError
	if !errors.As(err, &d) {
		return
	}
	if s.corpusRegistry == nil {
		s.logger.Warn("vector search: store repair is unavailable in standalone mode", "error", err)
		return
	}
	ctx, cancel := context.WithTimeout(parent, searchRepairTimeout)
	defer cancel()
	changed, reattach := false, false
	for _, leg := range d.legs {
		matched, qErr := s.quarantineSearchLeg(ctx, d, leg)
		changed = changed || matched
		reattach = reattach || (matched && qErr == nil)
		if qErr != nil {
			s.logger.Warn("vector search: the damaged store could not be quarantined", "scope", leg.scope.String(), "error", qErr)
		}
	}
	if changed && s.onSearchRepair != nil {
		s.mu.RLock()
		current := s.current == d.ps && !s.closed.Load()
		workspace := d.ps.workspaceRoot
		s.mu.RUnlock()
		if current {
			s.onSearchRepair(d.storage, workspace, reattach)
		}
	}
}

func (s *Service) quarantineSearchLeg(ctx context.Context, d *damagedLegError, leg damagedLeg) (bool, error) {
	if h := leg.corpusHandle; h != nil {
		cs := h.store
		if cs == nil {
			return false, errors.New("damaged corpus has no store owner")
		}
		for {
			started, wait := cs.beginBuild(leg.snapKey)
			if started {
				break
			}
			select {
			case <-wait:
			case <-ctx.Done():
				return false, ctx.Err()
			}
		}
		defer cs.endBuild(leg.snapKey, nil)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	ps := s.current
	if ctx.Err() != nil || s.closed.Load() || ps == nil || ps != d.ps || ps.projectPath != d.storage {
		return false, ctx.Err()
	}
	if leg.scope == QuarantineCorpusStore {
		h := leg.corpusHandle
		if h == nil || ps.corpus != h || ps.corpusLexDisabled.Load() {
			return false, nil
		}
		gen, _, _ := readCurrentGeneration(d.storage)
		if h.generation != gen || !h.store.blockDamagedOpen(h.key, h) {
			return false, nil
		}
		s.releaseCorpusLocked(ps)
		if n := ps.corpusLexDamageStreak.Add(1); n >= legFuseLimit {
			ps.corpusLexFuseReason = fmt.Sprintf("corpus lexical leg disabled after %d consecutive segment damages: %v", n, leg.cause)
			ps.corpusLexDisabled.Store(true)
		}
		s.publishIndexAvailabilityLocked()
		return true, h.store.finishDamagedRemoval(h.key)
	}
	if leg.scope != QuarantineOverlayStore || ps.currentBranch != leg.rootKey ||
		leg.overlayLexical == nil || ps.lexical != leg.overlayLexical || ps.overlayLexDisabled.Load() {
		return false, nil
	}
	publications := lockOverlayPublications(d.storage)
	defer publications.unlockAndUnpin()
	gen, _, _ := readCurrentGeneration(d.storage)
	observed := leg.overlayPublication
	if ctx.Err() != nil || observed == nil || ps.overlayPublication != observed ||
		publications.live[leg.rootKey] != observed || !sameStoreGeneration(observed.generation, gen) {
		return false, ctx.Err()
	}
	if n := ps.overlayLexDamageStreak.Add(1); n >= legFuseLimit {
		ps.overlayLexFuseReason = fmt.Sprintf("overlay lexical leg disabled after %d consecutive segment damages: %v", n, leg.cause)
		ps.overlayLexDisabled.Store(true)
	}
	s.closeWorkingStoreLocked()
	return true, publications.quarantine(d.storage, leg.rootKey, gen)
}

// blockDamagedOpen retires the cache entry before any publication is removed.
// A non-nil expected handle makes retirement conditional on the observed open.
func (cs *corpusStore) blockDamagedOpen(key string, expected *CorpusHandle) bool {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	h := cs.handles[key]
	if expected != nil && h != expected {
		return false
	}
	gen, _, _ := readCurrentGeneration(cs.root)
	if expected != nil {
		if expected.generation != gen {
			return false
		}
		// Another reader may still hold this retired handle. Let that view
		// detach too, without scheduling removal of a new publication.
		if h.retired {
			return true
		}
		// Quarantine removes both layouts, even if the handle opened only one.
		if publicationReplaced(expected.nativePublication, corpusPublicationInfo(cs.root, gen, key, true)) ||
			publicationReplaced(expected.legacyPublication, corpusPublicationInfo(cs.root, gen, key, false)) {
			return false
		}
	}
	if cs.damaged == nil {
		cs.damaged = make(map[string]string)
	}
	cs.damaged[key] = gen
	if h != nil {
		h.retired = true
		if cs.refs[key] == 0 {
			delete(cs.handles, key)
			cs.detachLRULocked(key)
			cs.closeHandleLocked(h)
		}
	}
	return true
}

func observeCorpusPublication(storage, generation, key string, native bool) os.FileInfo {
	info := corpusPublicationInfo(storage, generation, key, native)
	// Windows can defer resolving os.Stat's file ID until SameFile. Resolve
	// it now so a later comparison cannot identify the replacement as the original.
	if info != nil && os.SameFile(info, info) {
		return info
	}
	return nil
}

func publicationReplaced(observed, current os.FileInfo) bool {
	return current != nil && (observed == nil || !os.SameFile(observed, current))
}

// finishDamagedRemoval requires the build lease for key.
func (cs *corpusStore) finishDamagedRemoval(key string) error {
	cs.mu.Lock()
	defer cs.mu.Unlock()
	gen, pending := cs.damaged[key]
	if !pending {
		return nil
	}
	if err := removeObservedStore(cs.root, key, gen, QuarantineCorpusStore); err != nil {
		return err
	}
	delete(cs.damaged, key)
	return nil
}

func removeObservedStore(storage, key, generation string, scope QuarantineScope) error {
	current, _, _ := readCurrentGeneration(storage)
	if !sameStoreGeneration(current, generation) {
		// CURRENT advanced; the legacy per-key paths may now belong to it.
		return nil
	}
	if scope == QuarantineCorpusStore && generation != "" {
		unpublishSnapshotTable(generation, key)
	}
	for _, path := range quarantineVictimsInGeneration(storage, key, generation, scope) {
		if err := os.RemoveAll(path); err != nil {
			return fmt.Errorf("removing damaged %s store %s: %w", scope, key, err)
		}
	}
	return nil
}
