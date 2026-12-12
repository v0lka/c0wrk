package vectorindex

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
)

func TestOverlayWriteWindowRejectsQuarantinedBinding(t *testing.T) {
	f, svc, snapKey, rootKey := attachDamageFixture(t)
	bindOverlayLexical(t, svc, &damagedLexFake{})
	pass := svc.beginPassLease()
	defer svc.passLease.Unlock()
	if err := f.registry.QuarantineStoreView(t.Context(), f.storage, snapKey, rootKey, QuarantineOverlayStore, "fp-repair", 8); err != nil {
		t.Fatal(err)
	}
	called := false
	err := pass.window("test write", func() error {
		called = true
		return nil
	})
	if called || !errors.Is(err, ErrWorkingStoreDisplaced) {
		t.Fatalf("retired write window called=%t, err=%v", called, err)
	}
}

func TestSearchRepair_AlternateCorpusPublicationSurvives(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	if svc.current.corpus.v2 == nil {
		t.Fatal("expected a native corpus handle")
	}
	legacyRoot := branchRootPath(f.storage, key)
	if err := os.MkdirAll(legacyRoot, 0o750); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(legacyRoot, corpusManifestName)
	if err := os.WriteFile(marker+".replacement", []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(marker+".replacement", marker); err != nil {
		t.Fatal(err)
	}
	svc.mu.RLock()
	verdict := svc.damagedLegErr(QuarantineCorpusStore, "corpus-lexical", lexical.ErrSegmentDamaged, nil)
	svc.mu.RUnlock()
	svc.healDamagedLeg(t.Context(), verdict)
	if !pathExists(marker) {
		t.Fatal("verdict from a native open removed a newer legacy publication marker")
	}
	if !svc.CorpusAttached() {
		t.Fatal("stale verdict detached the native corpus")
	}
}

func TestAttachView_DoesNotReuseRetiredCorpus(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	bindCorpusLexical(t, svc, key, &damagedLexFake{})
	h := svc.current.corpus
	if err := f.registry.QuarantineStoreView(t.Context(), f.storage, key, rootKey, QuarantineCorpusStore, "fp-repair", 8); err != nil {
		t.Fatal(err)
	}
	if err := svc.AttachView(t.Context(), key, rootKey); !errors.Is(err, ErrCorpusUnopenable) {
		t.Fatalf("AttachView with retired corpus = %v; wanted ErrCorpusUnopenable", err)
	}
	if svc.current.corpus == h {
		t.Fatal("view retained retired corpus after reattach")
	}
}
