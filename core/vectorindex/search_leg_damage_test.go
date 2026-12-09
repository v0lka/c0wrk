package vectorindex

// Search-leg damage self-healing (specs/domains/workspace.md, shared
// corpus): a hybrid/lexical search whose lexical leg returns
// lexical.ErrSegmentDamaged must degrade honestly — fail the search with a
// sentinel-carrying verdict, quarantine the ONE store the damaged leg
// belongs to (corpus leg → the shared snapshot store, overlay leg → this
// root's private overlay) so the next pass rebuilds it, and never
// quarantine a transient fault. The DEGRADE fuse closes and excludes the
// leg after legFuseLimit CONSECUTIVE damages of the same store, so a defect
// every rebuild reproduces cannot livelock the search into
// quarantine→rebuild→quarantine forever: subsequent requests serve the
// vector legs, the process stays alive, and SearchLegHealth names the
// cause. These tests pin the acceptance criteria of that contract.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/vectorindex/lexical"
)

// damagedLexFake is a lexical.Index fake standing in for a leg whose store
// proved damaged: Query (and optionally Count) returns the
// lexical.ErrSegmentDamaged verdict a real bleve engine produces on a torn
// segment — the exact shape the search-leg classification must quarantine.
// plainErr exercises the transient branch (a store-unrelated fault that
// must never quarantine), and a damage fake bound to a fused-off leg acts
// as a tripwire: if the exclusion ever leaks, the leg damages again and the
// search fails.
type damagedLexFake struct {
	mu          sync.Mutex
	queryCalls  int
	closeCalls  int
	damage      bool // Query returns the ErrSegmentDamaged verdict
	countDamage bool // Count returns the ErrSegmentDamaged verdict
	countErr    error
	plainErr    error // when set (and !damage), Query returns this instead
}

func (f *damagedLexFake) Query(_ context.Context, _ string, _ int) ([]lexical.Hit, error) {
	f.mu.Lock()
	f.queryCalls++
	f.mu.Unlock()
	switch {
	case f.damage:
		return nil, fmt.Errorf("lexical query at /fake/lexical: %w: zap segment exploded", lexical.ErrSegmentDamaged)
	case f.plainErr != nil:
		return nil, f.plainErr
	}
	return nil, nil
}

func (f *damagedLexFake) Count() (uint64, error) {
	if f.countDamage {
		return 0, fmt.Errorf("lexical count at /fake/lexical: %w: boom", lexical.ErrSegmentDamaged)
	}
	if f.countErr != nil {
		return 0, f.countErr
	}
	return 5, nil // non-zero: the mode resolution must keep the leg alive
}

func (f *damagedLexFake) Upsert(context.Context, []lexical.Doc) error { return nil }
func (f *damagedLexFake) Delete(context.Context, []string) error      { return nil }
func (f *damagedLexFake) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closeCalls++
	return nil
}

func (f *damagedLexFake) queries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.queryCalls
}

func (f *damagedLexFake) closes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.closeCalls
}

// attachDamageFixture attaches one repair-fixture service to its built
// corpus and overlay, returning the fixture, the service, the snapshot key
// and the overlay root key — the view the damage tests act on.
func attachDamageFixture(t *testing.T) (f *repairFixture, svc *Service, snapKey, rootKey string) {
	t.Helper()
	f = newRepairFixture(t)
	svc = f.newService(nil, nil)
	if err := f.attachView(svc, f.newIndexer(svc, nil, nil)); err != nil {
		t.Fatalf("attach: %v", err)
	}
	snapKey = f.attachedKey(svc)
	rootKey = overlayRootKey(f.root)
	return f, svc, snapKey, rootKey
}

func reattachDamageFixture(t *testing.T, f *repairFixture, svc *Service) {
	t.Helper()
	if err := f.newIndexer(svc, nil, nil).AttachSnapshot(context.Background(), f.root, ""); err != nil {
		t.Fatalf("reattach: %v", err)
	}
	svc.SetReady(true)
}

// closeReplacedLeg releases the lexical index a bind helper swapped out.
// A real bleve index dropped without Close keeps its .lockgate/.zap handles
// open until process exit: on Windows that fails the t.TempDir RemoveAll
// cleanup AND blocks the quarantine deletions these tests assert, so the
// replaced leg must be closed at swap time. The fake fakes' Close is
// idempotent bookkeeping, and no concurrent search runs in these tests, so
// closing after the swap is safe.
func closeReplacedLeg(t *testing.T, leg lexical.Index) {
	t.Helper()
	if leg == nil {
		return
	}
	if err := leg.Close(); err != nil {
		t.Logf("closing the replaced lexical leg: %v", err)
	}
}

// bindCorpusLexical swaps the attached corpus handle's lexical leg (under
// the write lock — the search paths read it under the read hold), closing
// the leg it replaces (see closeReplacedLeg).
func bindCorpusLexical(t *testing.T, svc *Service, key string, leg lexical.Index) {
	t.Helper()
	svc.mu.Lock()
	if svc.current.corpus == nil || svc.current.corpus.key != key {
		svc.mu.Unlock()
		t.Fatal("fixture sanity: the expected corpus is not attached")
	}
	replaced := svc.current.corpus.lexical
	svc.current.corpus.lexical = leg
	svc.mu.Unlock()
	closeReplacedLeg(t, replaced)
}

// bindOverlayLexical swaps the working store's overlay lexical leg, closing
// the leg it replaces (see closeReplacedLeg).
func bindOverlayLexical(t *testing.T, svc *Service, leg lexical.Index) {
	t.Helper()
	svc.mu.Lock()
	replaced := svc.current.lexical
	svc.current.lexical = leg
	svc.mu.Unlock()
	closeReplacedLeg(t, replaced)
}

// TestHybridSearch_DamagedCorpusLexicalLegQuarantinesCorpus pins criterion 1
// (corpus scope): a corpus lexical leg whose Query returns the
// ErrSegmentDamaged verdict fails the search with the sentinel, quarantines
// the SHARED snapshot store (artifacts removed, binding released — the next
// attach rebuilds), leaves the overlay untouched, and does NOT trip the
// fuse on the first damage.
func TestHybridSearch_DamagedCorpusLexicalLegQuarantinesCorpus(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	genDir, snapLex, _ := assertNativeCorpusShape(t, f, key)

	if !pathExists(branchRootPath(f.storage, rootKey)) {
		t.Fatal("fixture did not create the overlay branch directory")
	}

	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})

	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("the search must fail with the damage sentinel, got %v", err)
	}
	if res != nil {
		t.Errorf("a damaged-leg search must not return partial results, got %d", len(res))
	}

	// The corpus store was quarantined: its §3 artifacts are gone and the
	// binding is released.
	if pathExists(snapLex) {
		t.Errorf("the snapshot lexical leg must be quarantined (removed) at %s", snapLex)
	}
	svc.mu.RLock()
	detached := svc.current.corpus == nil
	streak := svc.current.corpusLexDamageStreak.Load()
	svc.mu.RUnlock()
	if !detached {
		t.Error("the quarantined corpus must be released from the view")
	}
	if streak != 1 {
		t.Errorf("corpus damage streak = %d, want 1 (one quarantine, fuse intact)", streak)
	}

	// The overlay store is untouched by the corpus scope.
	if !pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("the overlay store directory must survive the corpus quarantine")
	}
	if !pathExists(rootStateDir(genDir, rootKey)) {
		t.Error("the overlay §3 state must survive the corpus quarantine")
	}

	// First damage: the fuse must NOT have tripped, and the status is clean.
	if h := svc.SearchLegHealth(); h.CorpusDisabled || h.CorpusReason != "" {
		t.Errorf("the first damage must not disable the corpus leg, got %+v", h)
	}
}

// TestHybridSearch_DamagedOverlayLexicalLegQuarantinesOverlay pins criterion
// 1 (overlay scope): an overlay lexical leg damaged mid-search quarantines
// THIS root's private overlay store and leaves the shared corpus alone.
func TestHybridSearch_DamagedOverlayLexicalLegQuarantinesOverlay(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	genDir, snapLex, _ := assertNativeCorpusShape(t, f, key)

	bindOverlayLexical(t, svc, &damagedLexFake{damage: true})

	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("the search must fail with the damage sentinel, got %v", err)
	}
	if res != nil {
		t.Errorf("a damaged-leg search must not return partial results, got %d", len(res))
	}

	// The overlay store was quarantined: its v1 root and §3 state are gone
	// and the working store was closed with them.
	if pathExists(branchRootPath(f.storage, rootKey)) {
		t.Errorf("the overlay store root must be quarantined (removed) at %s", branchRootPath(f.storage, rootKey))
	}
	if pathExists(rootStateDir(genDir, rootKey)) {
		t.Error("the overlay §3 state must be quarantined (removed)")
	}
	svc.mu.RLock()
	streak := svc.current.overlayLexDamageStreak.Load()
	svc.mu.RUnlock()
	if streak != 1 {
		t.Errorf("overlay damage streak = %d, want 1", streak)
	}

	// The shared corpus is untouched by the overlay scope.
	if !pathExists(snapLex) {
		t.Errorf("the corpus snapshot lexical leg must survive the overlay quarantine at %s", snapLex)
	}
	svc.mu.RLock()
	attached := svc.current.corpus != nil && svc.current.corpus.key == key
	svc.mu.RUnlock()
	if !attached {
		t.Error("the corpus binding must survive the overlay quarantine")
	}

	if h := svc.SearchLegHealth(); h.OverlayDisabled || h.OverlayReason != "" {
		t.Errorf("the first damage must not disable the overlay leg, got %+v", h)
	}
}

// TestHybridSearch_TransientLegErrorQuarantinesNothing pins the transient
// branch: a store-unrelated fault proves nothing about the store, so no
// artifact is destroyed, no binding is released, and the fuse streak stays
// at zero.
func TestHybridSearch_TransientLegErrorQuarantinesNothing(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	_, snapLex, _ := assertNativeCorpusShape(t, f, key)

	bindCorpusLexical(t, svc, key, &damagedLexFake{plainErr: errors.New("simulated transient fault: no space left on device")})

	_, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if err == nil {
		t.Fatal("the transient fault must still fail the search honestly")
	}
	if errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("a transient fault must not carry the damage sentinel, got %v", err)
	}

	if !pathExists(snapLex) {
		t.Error("a transient fault must not quarantine the corpus artifacts")
	}
	svc.mu.RLock()
	attached := svc.current.corpus != nil && svc.current.corpus.key == key
	streak := svc.current.corpusLexDamageStreak.Load()
	svc.mu.RUnlock()
	if !attached {
		t.Error("a transient fault must not release the corpus binding")
	}
	if streak != 0 {
		t.Errorf("a transient fault must not count toward the fuse, streak = %d", streak)
	}
	if h := svc.SearchLegHealth(); h.CorpusDisabled || h.OverlayDisabled {
		t.Errorf("a transient fault must not touch the fuse state, got %+v", h)
	}
}

// TestHybridSearch_CountDamageQuarantinesTheStore pins the count-time
// classification: a Count that proves segment damage is the leg's verdict
// too — it quarantines the same store a Query-time damage would, for both
// scopes.
func TestHybridSearch_CountDamageQuarantinesTheStore(t *testing.T) {
	t.Run("corpus", func(t *testing.T) {
		f, svc, key, _ := attachDamageFixture(t)
		_, snapLex, _ := assertNativeCorpusShape(t, f, key)

		bindCorpusLexical(t, svc, key, &damagedLexFake{countDamage: true})

		_, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
		if !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("count-time damage must fail with the sentinel, got %v", err)
		}
		if pathExists(snapLex) {
			t.Error("count-time damage must quarantine the corpus artifacts")
		}
	})

	t.Run("overlay", func(t *testing.T) {
		f, svc, _, rootKey := attachDamageFixture(t)

		bindOverlayLexical(t, svc, &damagedLexFake{countDamage: true})

		_, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
		if !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("count-time damage must fail with the sentinel, got %v", err)
		}
		if pathExists(branchRootPath(f.storage, rootKey)) {
			t.Error("count-time damage must quarantine the overlay store")
		}
	})
}

// TestLexicalOnlySearch_DamagedLegsQuarantineTheirStores pins criterion 1
// for ModeLexical: both legs' damage verdicts route through the same
// classification on the lexical-only path.
func TestLexicalOnlySearch_DamagedLegsQuarantineTheirStores(t *testing.T) {
	t.Run("corpus", func(t *testing.T) {
		f, svc, key, _ := attachDamageFixture(t)
		_, snapLex, _ := assertNativeCorpusShape(t, f, key)

		bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})

		_, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeLexical})
		if !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("lexical-only must fail with the damage sentinel, got %v", err)
		}
		if pathExists(snapLex) {
			t.Error("lexical-only corpus damage must quarantine the corpus artifacts")
		}
	})

	t.Run("overlay", func(t *testing.T) {
		f, svc, _, rootKey := attachDamageFixture(t)

		bindOverlayLexical(t, svc, &damagedLexFake{damage: true})

		_, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeLexical})
		if !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("lexical-only must fail with the damage sentinel, got %v", err)
		}
		if pathExists(branchRootPath(f.storage, rootKey)) {
			t.Error("lexical-only overlay damage must quarantine the overlay store")
		}
	})
}

// TestHybridSearch_SecondCorpusDamageTripsFuse pins criterion 2 for the
// corpus leg: the first damage quarantines (streak 1); a rebuilt corpus of
// the SAME snapshot that damages again exhausts the store's healing budget
// — the fuse trips, the status names the cause — and a subsequently
// re-attached healthy corpus is NEVER consulted: the searches serve the
// vector legs (the tripwire damages only if the exclusion leaks), and the
// process stays alive throughout.
func TestHybridSearch_SecondCorpusDamageTripsFuse(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	ctx := context.Background()

	// Damage #1: quarantine #1, streak 1, fuse intact.
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
	if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("damage #1 must fail with the sentinel, got %v", err)
	}
	svc.mu.RLock()
	streak := svc.current.corpusLexDamageStreak.Load()
	svc.mu.RUnlock()
	if streak != 1 {
		t.Fatalf("corpus streak after the first damage = %d, want 1", streak)
	}

	// The rebuild: a fresh handle of the same snapshot whose lexical leg
	// damages AGAIN — the deterministic-defect shape the fuse exists to
	// stop (without the fuse this would quarantine and rebuild forever).
	reattachDamageFixture(t, f, svc)
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})

	if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("damage #2 must fail with the sentinel, got %v", err)
	}
	h := svc.SearchLegHealth()
	if !h.CorpusDisabled {
		t.Fatal("the second consecutive damage must trip the corpus fuse")
	}
	if !strings.Contains(h.CorpusReason, lexical.ErrSegmentDamaged.Error()) {
		t.Errorf("the status reason must name the damage cause, got %q", h.CorpusReason)
	}

	// The leg is excluded: a rebuilt, HEALTHY-looking corpus re-attaches,
	// and its lexical leg is never queried again (vector-only serving).
	tripwire := &damagedLexFake{damage: true}
	reattachDamageFixture(t, f, svc)
	bindCorpusLexical(t, svc, key, tripwire)

	res, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if err != nil {
		t.Fatalf("a fused-off corpus leg must not fail the search (vector-only serving), got %v", err)
	}
	if tripwire.queries() != 0 {
		t.Errorf("the fused-off corpus leg was queried %d times; it must stay excluded", tripwire.queries())
	}
	if res == nil {
		t.Error("a successful vector-only search must return a (possibly empty) result slice")
	}
	// The trip froze the fuse: no further quarantine of any store ran for
	// the excluded leg, and the corpus binding stays bound.
	svc.mu.RLock()
	attached := svc.current.corpus != nil && svc.current.corpus.key == key
	streak = svc.current.corpusLexDamageStreak.Load()
	svc.mu.RUnlock()
	if !attached {
		t.Error("the re-attached rebuilt corpus must stay bound (no further quarantines)")
	}
	if streak != legFuseLimit {
		t.Errorf("corpus streak = %d, want %d (frozen at the trip)", streak, legFuseLimit)
	}
	if h := svc.SearchLegHealth(); !h.CorpusDisabled {
		t.Error("the fuse must stay tripped for the state's lifetime")
	}
}

// TestHybridSearch_SecondOverlayDamageTripsFuse pins criterion 2 for the
// overlay leg: the second consecutive damage closes the leg (Close on the
// index), drops the lexical availability flag, trips the fuse with a named
// cause, and every later search serves vector-only — the re-opened store's
// fresh lexical leg is never queried (tripwire), the corpus leg keeps
// serving, and the process survives.
func TestHybridSearch_SecondOverlayDamageTripsFuse(t *testing.T) {
	f, svc, _, rootKey := attachDamageFixture(t)
	ctx := context.Background()

	// Damage #1: the overlay store is quarantined and the working store
	// closed with it.
	bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
	if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("damage #1 must fail with the sentinel, got %v", err)
	}

	// The attach retry's re-open: SwitchBranch rebuilds a fresh overlay
	// store (the quarantine removed the old one).
	if err := svc.SwitchBranch(ctx, rootKey); err != nil {
		t.Fatalf("re-opening the overlay after quarantine #1: %v", err)
	}
	svc.SetReady(true)

	// Damage #2: the rebuilt store damages again — the fuse trips.
	d2 := &damagedLexFake{damage: true}
	bindOverlayLexical(t, svc, d2)
	if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("damage #2 must fail with the sentinel, got %v", err)
	}

	h := svc.SearchLegHealth()
	if !h.OverlayDisabled {
		t.Fatal("the second consecutive damage must trip the overlay fuse")
	}
	if !strings.Contains(h.OverlayReason, lexical.ErrSegmentDamaged.Error()) ||
		!strings.Contains(h.OverlayReason, "overlay") {
		t.Errorf("the status reason must name the scope and the cause, got %q", h.OverlayReason)
	}
	if d2.closes() == 0 {
		t.Error("the tripped overlay leg must be closed")
	}
	// Availability in the quarantined window: the working store is closed
	// with the overlay quarantine, so the lexical flag honestly drops; the
	// fuse state above stays the authoritative cause carrier.
	if _, hasLex := svc.IndexAvailability(); hasLex {
		t.Error("the lexical availability flag must drop with the closed overlay leg")
	}

	// The exclusion survives the store's re-open: a fresh lexical leg bound
	// into the re-opened overlay is never queried (the tripwire damages if
	// it leaks), while the corpus legs keep the search alive.
	if err := svc.SwitchBranch(ctx, rootKey); err != nil {
		t.Fatalf("re-opening the overlay after the trip: %v", err)
	}
	svc.SetReady(true)
	tripwire := &damagedLexFake{damage: true}
	bindOverlayLexical(t, svc, tripwire)

	res, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if err != nil {
		t.Fatalf("a fused-off overlay leg must not fail the search (vector-only serving), got %v", err)
	}
	if tripwire.queries() != 0 {
		t.Errorf("the fused-off overlay leg was queried %d times; it must stay excluded", tripwire.queries())
	}
	if res == nil {
		t.Error("a successful search must return a (possibly empty) result slice")
	}
	if h := svc.SearchLegHealth(); !h.OverlayDisabled {
		t.Error("the overlay fuse must stay tripped across the store's re-open")
	}
	// Reaching this point proves the two consecutive damages left the
	// process alive.
	if _, err := os.Stat(f.root); err != nil {
		t.Fatalf("the workspace must be untouched by the leg healing: %v", err)
	}
}

// TestHybridSearch_DualLegDamageHealsBothStoresInOneVerdict pins the
// aggregation rule: a hybrid search that damages BOTH lexical legs returns
// ONE verdict naming both stores, and the single healing pass quarantines
// EACH — the corpus verdict is no longer dropped with the overlay return,
// which used to leave the corpus store unquarantined until a later search
// damaged it again. First damages: the fuse stays intact on both scopes.
func TestHybridSearch_DualLegDamageHealsBothStoresInOneVerdict(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	genDir, snapLex, _ := assertNativeCorpusShape(t, f, key)

	bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})

	res, err := svc.HybridSearch(context.Background(), SearchOptions{Query: "corpus", Mode: ModeHybrid})
	if !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("the search must fail with the damage sentinel, got %v", err)
	}
	if res != nil {
		t.Errorf("a damaged-leg search must not return partial results, got %d", len(res))
	}
	// ONE verdict, BOTH stores named: the healing (and the log) can act on
	// each without a further failing search.
	if !strings.Contains(err.Error(), "overlay-lexical") || !strings.Contains(err.Error(), "corpus-lexical") {
		t.Errorf("the verdict must name both damaged legs, got %q", err.Error())
	}

	// Both stores were quarantined by the single pass.
	if pathExists(snapLex) {
		t.Error("the corpus store must be quarantined in the same pass")
	}
	if pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("the overlay store must be quarantined in the same pass")
	}
	if pathExists(rootStateDir(genDir, rootKey)) {
		t.Error("the overlay §3 state must be quarantined in the same pass")
	}
	svc.mu.RLock()
	cStreak := svc.current.corpusLexDamageStreak.Load()
	oStreak := svc.current.overlayLexDamageStreak.Load()
	corpusDetached := svc.current.corpus == nil
	svc.mu.RUnlock()
	if cStreak != 1 || oStreak != 1 {
		t.Errorf("streaks after the dual verdict: corpus=%d overlay=%d, want 1/1", cStreak, oStreak)
	}
	if !corpusDetached {
		t.Error("the quarantined corpus must be released from the view")
	}
	if h := svc.SearchLegHealth(); h.CorpusDisabled || h.OverlayDisabled {
		t.Errorf("first damages on both scopes must not trip either fuse, got %+v", h)
	}
}

// TestHybridSearch_HealthyLegQueryResetsDamageStreak pins the "CONSECUTIVE"
// in the fuse contract: one healthy query SERVED by a leg resets that leg's
// damage streak — the store's rebuild landed, so two damages with healthy
// service between them are two independent incidents, each starting with a
// fresh healing budget (streak 1, one more quarantine, no trip) instead of
// exhausting the fuse. The reset is scoped to the leg that was actually
// queried and served: the OTHER leg's streak stays untouched throughout the
// story, and the store's re-open alone (an attach, not a query) heals
// nothing.
func TestHybridSearch_HealthyLegQueryResetsDamageStreak(t *testing.T) {
	t.Run("corpus", func(t *testing.T) {
		f, svc, key, _ := attachDamageFixture(t)
		ctx := context.Background()

		// Damage #1: quarantine #1, streak 1, fuse intact.
		bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
		if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("damage #1 must fail with the sentinel, got %v", err)
		}
		svc.mu.RLock()
		streak := svc.current.corpusLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 1 {
			t.Fatalf("corpus streak after damage #1 = %d, want 1", streak)
		}

		// The rebuild lands: a HEALTHY corpus leg serves a query — the
		// streak must reset to zero.
		healthy := &damagedLexFake{}
		reattachDamageFixture(t, f, svc)
		bindCorpusLexical(t, svc, key, healthy)

		res, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid})
		if err != nil {
			t.Fatalf("the healthy rebuilt corpus leg must serve the search, got %v", err)
		}
		if res == nil {
			t.Error("a successful search must return a (possibly empty) result slice")
		}
		if healthy.queries() == 0 {
			t.Error("fixture sanity: the healthy corpus leg must have been queried")
		}
		svc.mu.RLock()
		streak = svc.current.corpusLexDamageStreak.Load()
		oStreak := svc.current.overlayLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 0 {
			t.Errorf("the healthy corpus query must reset the damage streak, got %d", streak)
		}
		if oStreak != 0 {
			t.Errorf("the overlay streak must stay at zero through the corpus story, got %d", oStreak)
		}

		// Damage #2: a FRESH incident with a fresh budget — streak 1, one
		// more quarantine, and NEITHER fuse trips.
		bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
		if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("damage #2 must fail with the sentinel, got %v", err)
		}
		svc.mu.RLock()
		streak = svc.current.corpusLexDamageStreak.Load()
		oStreak = svc.current.overlayLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 1 {
			t.Errorf("corpus streak after damage #2 = %d, want 1 (the healthy service between the damages made them independent incidents)", streak)
		}
		if oStreak != 0 {
			t.Errorf("overlay streak = %d, want 0 (never damaged, never reset)", oStreak)
		}
		if h := svc.SearchLegHealth(); h.CorpusDisabled || h.OverlayDisabled {
			t.Errorf("independent incidents must not trip either fuse, got %+v", h)
		}
	})

	t.Run("overlay", func(t *testing.T) {
		f, svc, _, rootKey := attachDamageFixture(t)
		ctx := context.Background()

		// Damage #1: quarantine #1 removes the overlay store; streak 1.
		bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
		if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("damage #1 must fail with the sentinel, got %v", err)
		}
		if pathExists(branchRootPath(f.storage, rootKey)) {
			t.Error("damage #1 must quarantine (remove) the overlay store")
		}
		svc.mu.RLock()
		streak := svc.current.overlayLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 1 {
			t.Fatalf("overlay streak after damage #1 = %d, want 1", streak)
		}

		// The store's re-open alone must NOT heal anything: only a healthy
		// QUERY resets the streak, never the attach path.
		if err := svc.SwitchBranch(ctx, rootKey); err != nil {
			t.Fatalf("re-opening the overlay store: %v", err)
		}
		svc.SetReady(true)
		svc.mu.RLock()
		streak = svc.current.overlayLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 1 {
			t.Fatalf("re-opening the store must not reset the streak, got %d", streak)
		}

		// The rebuilt overlay serves a healthy query: streak resets to 0.
		healthy := &damagedLexFake{}
		bindOverlayLexical(t, svc, healthy)

		res, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid})
		if err != nil {
			t.Fatalf("the healthy rebuilt overlay leg must serve the search, got %v", err)
		}
		if res == nil {
			t.Error("a successful search must return a (possibly empty) result slice")
		}
		if healthy.queries() == 0 {
			t.Error("fixture sanity: the healthy overlay leg must have been queried")
		}
		svc.mu.RLock()
		streak = svc.current.overlayLexDamageStreak.Load()
		cStreak := svc.current.corpusLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 0 {
			t.Errorf("the healthy overlay query must reset the damage streak, got %d", streak)
		}
		if cStreak != 0 {
			t.Errorf("the corpus streak must stay at zero through the overlay story, got %d", cStreak)
		}

		// Damage #2: a FRESH incident — streak 1, quarantine #2, no trip.
		bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
		if _, err := svc.HybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}); !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("damage #2 must fail with the sentinel, got %v", err)
		}
		if pathExists(branchRootPath(f.storage, rootKey)) {
			t.Error("damage #2 must quarantine (remove) the rebuilt overlay store again")
		}
		svc.mu.RLock()
		streak = svc.current.overlayLexDamageStreak.Load()
		cStreak = svc.current.corpusLexDamageStreak.Load()
		svc.mu.RUnlock()
		if streak != 1 {
			t.Errorf("overlay streak after damage #2 = %d, want 1 (the healthy service between the damages made them independent incidents)", streak)
		}
		if cStreak != 0 {
			t.Errorf("corpus streak = %d, want 0 (never damaged, never reset)", cStreak)
		}
		if h := svc.SearchLegHealth(); h.CorpusDisabled || h.OverlayDisabled {
			t.Errorf("independent incidents must not trip either fuse, got %+v", h)
		}
	})
}

// TestHybridSearch_ConcurrentOverlayObserversBurnOneStrike pins the
// incident dedup: two searches in flight on one project can both walk the
// same damaged postings and return two verdicts naming one store. The
// heals serialize on legFuseMu; the first quarantines the store (closing
// the overlay leg), and the second — a verdict classified before the
// quarantine landed, against the same doomed handle captured under its own
// read hold — must NOT count a strike: both strikes of the fuse belong to
// ONE incident, and burning them here would permanently disable a leg a
// single quarantine + rebuild would have healed. A genuinely rebuilt store
// that damages again still trips the fuse.
func TestHybridSearch_ConcurrentOverlayObserversBurnOneStrike(t *testing.T) {
	f, svc, key, rootKey := attachDamageFixture(t)
	genDir, _, _ := assertNativeCorpusShape(t, f, key)
	ctx := context.Background()

	// Two concurrent observers: both verdicts classify while the damaged
	// store is still the leg's bound handle (the searches run before any
	// heal — the race's interleaving, made deterministic).
	bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
	_, err1 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err1, lexical.ErrSegmentDamaged) {
		t.Fatalf("observer #1 must fail with the damage sentinel, got %v", err1)
	}
	_, err2 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err2, lexical.ErrSegmentDamaged) {
		t.Fatalf("observer #2 must fail with the damage sentinel, got %v", err2)
	}

	// The heals run serialized, as legFuseMu orders them at runtime.
	svc.healDamagedLeg(ctx, err1)
	svc.mu.RLock()
	streak := svc.current.overlayLexDamageStreak.Load()
	svc.mu.RUnlock()
	if streak != 1 {
		t.Fatalf("overlay streak after the first heal = %d, want 1", streak)
	}
	if pathExists(branchRootPath(f.storage, rootKey)) {
		t.Error("the first heal must quarantine (remove) the overlay store")
	}
	if pathExists(rootStateDir(genDir, rootKey)) {
		t.Error("the first heal must quarantine (remove) the overlay §3 state")
	}

	// The second observer's verdict names the handle the first heal already
	// closed: the strike is not counted, the fuse stays intact.
	svc.healDamagedLeg(ctx, err2)
	svc.mu.RLock()
	streak = svc.current.overlayLexDamageStreak.Load()
	disabled := svc.current.overlayLexDisabled.Load()
	svc.mu.RUnlock()
	if streak != 1 {
		t.Errorf("the duplicate verdict must not count a strike, streak = %d, want 1", streak)
	}
	if disabled {
		t.Fatal("one incident must not trip the fuse — quarantine #1 must have scheduled a rebuild")
	}
	if h := svc.SearchLegHealth(); h.OverlayDisabled || h.OverlayReason != "" {
		t.Errorf("the fuse must stay clean after the dedup, got %+v", h)
	}

	// The contract survives: a REBUILT store (a fresh handle the state
	// binds) that damages again is a second, independent incident — the
	// fuse trips on it. The re-open mirrors the attach retry: the first
	// heal closed the working store with the quarantine.
	if err := svc.SwitchBranch(ctx, rootKey); err != nil {
		t.Fatalf("re-opening the overlay after quarantine #1: %v", err)
	}
	svc.SetReady(true)
	bindOverlayLexical(t, svc, &damagedLexFake{damage: true})
	_, err3 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err3, lexical.ErrSegmentDamaged) {
		t.Fatalf("the rebuilt store's damage must fail with the sentinel, got %v", err3)
	}
	svc.healDamagedLeg(ctx, err3)

	if h := svc.SearchLegHealth(); !h.OverlayDisabled {
		t.Fatal("a rebuilt store damaging again must trip the fuse")
	}
	if !strings.Contains(svc.SearchLegHealth().OverlayReason, lexical.ErrSegmentDamaged.Error()) {
		t.Errorf("the trip reason must name the damage cause, got %q", svc.SearchLegHealth().OverlayReason)
	}
}

// TestHybridSearch_ConcurrentCorpusObserversBurnOneStrike is the shared-
// corpus twin: two roots' searches (or a tool call racing the auto-RAG
// hint) observe one corpus incident; the heal that runs second names a
// corpus handle the state no longer binds (the first heal's quarantine
// released it) and must not burn the second strike.
func TestHybridSearch_ConcurrentCorpusObserversBurnOneStrike(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	ctx := context.Background()

	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
	_, err1 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err1, lexical.ErrSegmentDamaged) {
		t.Fatalf("observer #1 must fail with the damage sentinel, got %v", err1)
	}
	_, err2 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err2, lexical.ErrSegmentDamaged) {
		t.Fatalf("observer #2 must fail with the damage sentinel, got %v", err2)
	}

	svc.healDamagedLeg(ctx, err1)
	svc.mu.RLock()
	streak := svc.current.corpusLexDamageStreak.Load()
	detached := svc.current.corpus == nil
	svc.mu.RUnlock()
	if streak != 1 {
		t.Fatalf("corpus streak after the first heal = %d, want 1", streak)
	}
	if !detached {
		t.Error("the first heal must release the corpus binding")
	}

	// The duplicate verdict names the released handle: strike skipped.
	svc.healDamagedLeg(ctx, err2)
	svc.mu.RLock()
	streak = svc.current.corpusLexDamageStreak.Load()
	disabled := svc.current.corpusLexDisabled.Load()
	svc.mu.RUnlock()
	if streak != 1 {
		t.Errorf("the duplicate verdict must not count a strike, streak = %d, want 1", streak)
	}
	if disabled {
		t.Fatal("one incident must not trip the fuse")
	}
	if h := svc.SearchLegHealth(); h.CorpusDisabled || h.CorpusReason != "" {
		t.Errorf("the fuse must stay clean after the dedup, got %+v", h)
	}

	// The rebuilt corpus (a fresh handle) that damages again trips the fuse.
	reattachDamageFixture(t, f, svc)
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
	_, err3 := svc.hybridSearch(ctx, SearchOptions{Query: "corpus", Mode: ModeHybrid}, true)
	if !errors.Is(err3, lexical.ErrSegmentDamaged) {
		t.Fatalf("the rebuilt corpus's damage must fail with the sentinel, got %v", err3)
	}
	svc.healDamagedLeg(ctx, err3)

	if h := svc.SearchLegHealth(); !h.CorpusDisabled {
		t.Fatal("a rebuilt corpus damaging again must trip the fuse")
	}
	if !strings.Contains(svc.SearchLegHealth().CorpusReason, lexical.ErrSegmentDamaged.Error()) {
		t.Errorf("the trip reason must name the damage cause, got %q", svc.SearchLegHealth().CorpusReason)
	}
}

func TestSearchRepair_StaleVerdictCannotRemoveRebuiltStores(t *testing.T) {
	for _, scope := range []QuarantineScope{QuarantineCorpusStore, QuarantineOverlayStore} {
		t.Run(scope.String(), func(t *testing.T) {
			f, svc, key, rootKey := attachDamageFixture(t)
			ctx := t.Context()
			var lex lexical.Index
			if scope == QuarantineOverlayStore {
				lex = svc.GetLexical()
			}
			svc.mu.RLock()
			verdict := svc.damagedLegErr(scope, scope.String(), lexical.ErrSegmentDamaged, lex)
			svc.mu.RUnlock()
			svc.healDamagedLeg(ctx, verdict)
			reattachDamageFixture(t, f, svc)
			_, corpusPath, _ := assertNativeCorpusShape(t, f, key)
			svc.healDamagedLeg(ctx, verdict)
			if !svc.IsReady() || !svc.CorpusAttached() || !pathExists(corpusPath) || !pathExists(branchRootPath(f.storage, rootKey)) {
				t.Fatal("late verdict removed or detached a healthy replacement")
			}
		})
	}
}

func TestSearchRepair_NoWaitReturnsBeforeLeaseAndSurvivesCancellation(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	_, snapLex, _ := assertNativeCorpusShape(t, f, key)
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
	svc.mu.RLock()
	cs := svc.current.corpus.store
	svc.mu.RUnlock()
	if started, _ := cs.beginBuild(key); !started {
		t.Fatal("fixture did not acquire the lease")
	}
	var once sync.Once
	release := func() { once.Do(func() { cs.endBuild(key, nil) }) }
	t.Cleanup(release)
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	done := make(chan error, 1)
	go func() {
		_, err := svc.HybridSearchNoWait(ctx, SearchOptions{Query: "corpus", Mode: ModeLexical})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, lexical.ErrSegmentDamaged) {
			t.Fatalf("search error: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("fail-fast search waited for the build lease")
	}
	cancel()
	// Remove only the completion marker, simulating a lease that settled
	// without publishing a replacement.
	svc.mu.RLock()
	gen := svc.current.corpus.generation
	svc.mu.RUnlock()
	unpublishSnapshotTable(gen, key)
	release()
	svc.repairWG.Wait()
	if pathExists(snapLex) || svc.CorpusAttached() {
		t.Fatal("request cancellation prevented repair of the observed generation")
	}
}

func TestSearchRepair_RetiredCorpusIsNotReissued(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	fp, dims := svc.EmbeddingEra()
	cs := svc.current.corpus.store
	bindCorpusLexical(t, svc, key, &damagedLexFake{damage: true})
	second, err := cs.open(t.Context(), key, fakeEmbeddingFunc(), fp, dims)
	if err != nil {
		t.Fatal(err)
	}
	var release sync.Once
	t.Cleanup(func() { release.Do(second.Release) })
	if _, err := svc.HybridSearch(t.Context(), SearchOptions{Query: "corpus", Mode: ModeLexical}); !errors.Is(err, lexical.ErrSegmentDamaged) {
		t.Fatalf("search error: %v", err)
	}
	if third, err := cs.open(t.Context(), key, fakeEmbeddingFunc(), fp, dims); err == nil {
		third.Release()
		t.Fatal("registry reissued a quarantined corpus while a reader still held it")
	}
	release.Do(second.Release)
	reattachDamageFixture(t, f, svc)
	if svc.current.corpus == second {
		t.Fatal("registry reused the retired generation after reattach")
	}
}

func TestSearchRepair_PreflightSkipsFailedCorpusCount(t *testing.T) {
	_, svc, key, _ := attachDamageFixture(t)
	cause := errors.New("test corpus count failure")
	corpus := &damagedLexFake{countErr: cause, plainErr: errors.New("ineligible corpus queried")}
	bindCorpusLexical(t, svc, key, corpus)
	svc.mu.Lock()
	svc.current.overlayLexDisabled.Store(true)
	svc.mu.Unlock()
	if _, err := svc.HybridSearch(t.Context(), SearchOptions{Query: "corpus", Mode: ModeLexical}); !errors.Is(err, cause) {
		t.Fatalf("lexical-only lost Count cause: %v", err)
	}
	bindOverlayLexical(t, svc, &damagedLexFake{})
	svc.mu.Lock()
	svc.current.overlayLexDisabled.Store(false)
	svc.current.overlayLexDamageStreak.Store(1)
	svc.mu.Unlock()
	for _, mode := range []SearchMode{ModeLexical, ModeHybrid} {
		if _, err := svc.HybridSearch(t.Context(), SearchOptions{Query: "corpus", Mode: mode}); err != nil {
			t.Fatalf("%s: %v", mode, err)
		}
		if corpus.queries() != 0 {
			t.Fatalf("%s queried an ineligible corpus leg", mode)
		}
		if svc.current.overlayLexDamageStreak.Load() != 0 {
			t.Fatalf("%s did not reset the healthy overlay's streak", mode)
		}
	}
}

func TestSearchRepair_BothLegsClassifiedInEachLexicalMode(t *testing.T) {
	for _, countDamage := range []bool{false, true} {
		for _, mode := range []SearchMode{ModeLexical, ModeHybrid} {
			t.Run(fmt.Sprintf("%s/count=%t", mode, countDamage), func(t *testing.T) {
				f, svc, key, rootKey := attachDamageFixture(t)
				_, snapLex, _ := assertNativeCorpusShape(t, f, key)
				bindCorpusLexical(t, svc, key, &damagedLexFake{damage: !countDamage, countDamage: countDamage})
				bindOverlayLexical(t, svc, &damagedLexFake{damage: !countDamage, countDamage: countDamage})
				res, err := svc.HybridSearch(t.Context(), SearchOptions{Query: "corpus", Mode: mode})
				var verdict *damagedLegError
				if !errors.As(err, &verdict) || len(verdict.legs) != 2 || res != nil {
					t.Fatalf("wanted two damage causes and no results, got %v / %v", err, res)
				}
				if pathExists(snapLex) || pathExists(branchRootPath(f.storage, rootKey)) {
					t.Fatal("one of the two damaged stores survived quarantine")
				}
			})
		}
	}
}

func TestSearchRepair_SameKeyRepublishedCorpusSurvives(t *testing.T) {
	f, svc, key, _ := attachDamageFixture(t)
	gen, snapLex, _ := assertNativeCorpusShape(t, f, key)
	svc.mu.RLock()
	verdict := svc.damagedLegErr(QuarantineCorpusStore, "corpus-lexical", lexical.ErrSegmentDamaged, nil)
	svc.mu.RUnlock()
	_, marker := snapshotTablePaths(snapshotDir(gen, key))
	contents, err := os.ReadFile(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(marker+".replacement", contents, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(marker+".replacement", marker); err != nil {
		t.Fatal(err)
	}
	svc.healDamagedLeg(t.Context(), verdict)
	if !pathExists(marker) || !pathExists(snapLex) || !svc.CorpusAttached() {
		t.Fatal("late verdict removed a new publication of the same snapshot")
	}
}

func TestSearchStatus_FuseFollowsLogicalSnapshot(t *testing.T) {
	_, svc, key, rootKey := attachDamageFixture(t)
	svc.mu.Lock()
	ps := svc.current
	ps.corpusLexDamageStreak.Store(legFuseLimit)
	ps.corpusLexFuseReason = "test fuse reason"
	ps.corpusLexDisabled.Store(true)
	svc.publishIndexAvailabilityLocked()
	ps.selectLexicalFuses(rootKey, "other-snapshot")
	svc.publishIndexAvailabilityLocked()
	other := svc.SearchStatus()
	ps.selectLexicalFuses(rootKey, key)
	svc.publishIndexAvailabilityLocked()
	svc.mu.Unlock()
	if other.Legs.CorpusDisabled || other.Legs.CorpusReason != "" {
		t.Fatalf("new snapshot inherited prior fuse: %+v", other.Legs)
	}
	got := make(chan SearchStatusSnapshot, 1)
	svc.mu.Lock()
	go func() { got <- svc.SearchStatus() }()
	select {
	case st := <-got:
		svc.mu.Unlock()
		if !st.Legs.CorpusDisabled || st.Legs.CorpusReason != "test fuse reason" {
			t.Fatalf("returning to the same snapshot lost its fuse: %+v", st.Legs)
		}
	case <-time.After(5 * time.Second):
		svc.mu.Unlock()
		<-got
		t.Fatal("status blocked on the service write lock")
	}
}
