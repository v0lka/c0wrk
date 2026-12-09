package vectorindex

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
)

func TestSearchRepair_StaleVerdictAcrossServices(t *testing.T) {
	f, late, snapKey, rootKey := attachDamageFixture(t)
	// Keep the late service's verdict valid against its own binding while
	// releasing the real Bleve gate so the other service can open the index.
	oldLeg := &damagedLexFake{damage: true}
	bindOverlayLexical(t, late, oldLeg)
	late.mu.RLock()
	verdict := late.damagedLegErr(QuarantineOverlayStore, "overlay-lexical", lexical.ErrSegmentDamaged, oldLeg)
	oldGen := late.current.storeGen
	late.mu.RUnlock()

	rebuilder := f.newService(nil, nil)
	if err := f.attachView(rebuilder, f.newIndexer(rebuilder, nil, nil)); err != nil {
		t.Fatalf("attach second service: %v", err)
	}
	rebuilder.mu.RLock()
	first := rebuilder.damagedLegErr(QuarantineOverlayStore, "overlay-lexical", lexical.ErrSegmentDamaged, rebuilder.current.lexical)
	lexDir := rebuilder.workingLexicalDirLocked(rootKey)
	rebuilder.mu.RUnlock()
	ctx := t.Context()
	rebuilder.healDamagedLeg(ctx, first)
	if pathExists(lexDir) || rebuilder.GetLexical() != nil {
		t.Fatal("current verdict did not remove the damaged overlay")
	}
	reattachDamageFixture(t, f, rebuilder)
	replacement := rebuilder.GetLexical()
	if replacement == nil || rebuilder.current.storeGen != oldGen {
		t.Fatal("fixture did not open a same-era replacement")
	}

	late.healDamagedLeg(ctx, verdict)
	if late.GetLexical() != oldLeg || late.current.overlayLexDamageStreak.Load() != 0 {
		t.Error("stale verdict detached the old binding or counted a strike")
	}
	if rebuilder.GetLexical() != replacement || !pathExists(lexDir) || !pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("stale verdict removed artifacts of the other service's replacement")
	}
	if _, err := replacement.Count(); err != nil {
		t.Errorf("the replacement lexical index is not usable: %v", err)
	}

	oldPublication := late.current.overlayPublication
	if err := rebuilder.Close(); err != nil {
		t.Fatal(err)
	}
	if err := late.AttachView(ctx, snapKey, rootKey); err != nil {
		t.Fatal(err)
	}
	if late.GetLexical() == nil || late.GetLexical() == oldLeg || late.current.overlayPublication == oldPublication {
		t.Fatal("same-view reattach reused the retired overlay")
	}
}

func TestOverlayPendingRemovalRetriesThroughStorageAlias(t *testing.T) {
	storage := t.TempDir()
	alias := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(storage, alias); err != nil {
		t.Skipf("symlink unavailable: %v", err)
	}
	if _, err := ensureStoreGeneration(storage, "fp", 8); err != nil {
		t.Fatal(err)
	}
	gen, _, ok := readCurrentGeneration(alias)
	if !ok {
		t.Fatal("could not read CURRENT through alias")
	}
	key := overlayRootKey(t.TempDir())
	legacy := branchRootPath(storage, key)
	native := rootStateDir(gen, key)
	for _, victim := range []string{legacy, native} {
		if err := os.MkdirAll(victim, 0o750); err != nil {
			t.Fatal(err)
		}
	}

	// Seed the retry state left by a failed removal through the alias.
	p := lockOverlayPublications(alias)
	p.pending[key] = gen
	p.unlockAndUnpin()
	retry := lockOverlayPublications(storage)
	defer retry.unlockAndUnpin()
	if retry != p {
		t.Fatal("the idle set lost its pending removal")
	}
	if err := p.finishRemoval(storage, key); err != nil {
		t.Fatal(err)
	}
	if _, pending := p.pending[key]; pending || pathExists(legacy) || pathExists(native) {
		t.Fatal("alias retry did not finish removing both overlay layouts")
	}
}

func TestOverlayLifecycleSkipsStaleHashes(t *testing.T) {
	for _, action := range []string{"park", "evict", "close"} {
		t.Run(action, func(t *testing.T) {
			f, late, snapKey, rootKey := attachDamageFixture(t)
			bindOverlayLexical(t, late, &damagedLexFake{})
			late.current.fileHashes["stale.go"] = "late hash"
			path := late.current.fileHashesPath()
			if action == "evict" {
				late.mu.Lock()
				late.parkCapacity = 1
				late.parkCurrentLocked()
				late.mu.Unlock()
			}
			if err := f.registry.QuarantineStoreView(t.Context(), f.storage, snapKey, rootKey, QuarantineOverlayStore, "fp-repair", 8); err != nil {
				t.Fatal(err)
			}
			replacement := f.newService(nil, nil)
			if err := f.attachView(replacement, f.newIndexer(replacement, nil, nil)); err != nil {
				t.Fatal(err)
			}
			if err := replacement.Close(); err != nil {
				t.Fatal(err)
			}
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			switch action {
			case "park":
				late.mu.Lock()
				late.parkCurrentLocked()
				late.mu.Unlock()
			case "evict":
				late.mu.Lock()
				late.evictLocked(late.parked[0])
				late.parked = nil
				late.mu.Unlock()
			case "close":
				if err := late.Close(); err != nil {
					t.Fatal(err)
				}
			}
			after, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(before, after) {
				t.Fatalf("%s changed the replacement sidecar: %v", action, err)
			}
		})
	}
}

func TestOverlayPublicationSetRetiresAfterBindingsAndWaiters(t *testing.T) {
	storage := t.TempDir()
	p := lockOverlayPublications(storage)
	ps := &projectState{overlayPublication: p.bind("root", "")}
	p.unlockAndUnpin()

	holder := lockOverlayPublications(storage)
	// pin precedes Lock in the production acquire path. Reserve the waiter
	// explicitly so this ordering test needs no scheduler or timing guess.
	waiter := pinOverlayPublications(storage)
	if holder != p || waiter != p {
		t.Error("an active binding did not retain the same set")
	}
	ps.releaseOverlayPublication()
	holder.unlockAndUnpin()
	probe := lockOverlayPublications(storage)
	if probe != waiter {
		t.Error("retired the set before its waiter could acquire the lock")
	}
	probe.unlockAndUnpin()
	waiter.Lock()
	waiter.unlockAndUnpin()

	next := lockOverlayPublications(storage)
	defer next.unlockAndUnpin()
	if next == p {
		t.Error("idle set was not retired")
	}
}
