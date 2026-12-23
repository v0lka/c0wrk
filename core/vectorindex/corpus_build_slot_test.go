package vectorindex

// The process-wide corpus-build slot (ADR-164): EnsureCorpus runs its build
// callback under one slot per process, so two roots (or two projects) that
// both need a cold corpus build of DIFFERENT snapshots — different keys,
// therefore different single-flight leases — never run their full passes
// concurrently; the second queues on the slot, ctx-bounded, and the slot is
// released on every exit of the callback (success, failure, cancellation).

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"testing"
	"time"
)

// corpusBuildSlotWaitMessage is the Debug line acquireBuildSlot emits on the
// contended path; a test logger handler turns it into the "this builder has
// reached the slot and is waiting" barrier.
const corpusBuildSlotWaitMessage = "vector corpus: waiting for the process corpus-build slot (another corpus build is in flight)"

// slotWaitLogger returns a Discard-level logger whose handler closes the
// returned channel the first time a record with the given message is
// logged. Every level is enabled: the barrier is a Debug line.
func slotWaitLogger(message string) (logger *slog.Logger, waiting <-chan struct{}) {
	ch := make(chan struct{})
	seen := &sync.Once{}
	h := &barrierHandler{message: message, ch: ch, seen: seen}
	return slog.New(h), ch
}

// barrierHandler is a minimal slog.Handler that signals one message once
// and drops everything else — no test output, no diagnostics.
type barrierHandler struct {
	message string
	ch      chan struct{}
	seen    *sync.Once
}

func (h *barrierHandler) Enabled(context.Context, slog.Level) bool { return true }

func (h *barrierHandler) Handle(_ context.Context, r slog.Record) error {
	if r.Message == h.message {
		h.seen.Do(func() { close(h.ch) })
	}
	return nil
}

func (h *barrierHandler) WithAttrs([]slog.Attr) slog.Handler { return h }
func (h *barrierHandler) WithGroup(string) slog.Handler      { return h }

// buildProbe is a fake builder that records concurrency at the build
// callback's entry/exit and blocks each build on its own release channel,
// so the test decides exactly when a build finishes.
type buildProbe struct {
	mu          sync.Mutex
	inFlight    int
	maxInFlight int
	order       []string

	entered chan string
}

func newBuildProbe() *buildProbe {
	return &buildProbe{entered: make(chan string, 8)}
}

// builder returns the EnsureCorpus build callback for key: it announces its
// entry, parks until release closes, then publishes the fixture corpus.
func (p *buildProbe) builder(storage, key, fp string, release <-chan struct{}) func() error {
	return func() error {
		p.mu.Lock()
		p.inFlight++
		if p.inFlight > p.maxInFlight {
			p.maxInFlight = p.inFlight
		}
		p.order = append(p.order, key)
		p.mu.Unlock()
		p.entered <- key
		<-release
		p.mu.Lock()
		p.inFlight--
		p.mu.Unlock()
		return publishFixtureCorpus(storage, key, fp)
	}
}

func (p *buildProbe) maxConcurrency() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxInFlight
}

func (p *buildProbe) buildOrder() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]string(nil), p.order...)
}

// liveLeases returns the store's in-flight build lease keys — the barrier
// proving an attacher has taken its lease and reached the build callback.
func liveLeases(t *testing.T, reg *CorpusRegistry, storage string) map[string]struct{} {
	t.Helper()
	return reg.storeFor(storage).liveBuildLeases()
}

// TestEnsureCorpus_OneBuildSlotPerProcess pins ADR-164's first criterion:
// two snapshots that both need a build are built strictly one after the
// other. Builder A parks inside its build holding the slot; builder B takes
// its own lease (different key) and must queue on the slot — never enter
// its build — until A settles; B then runs, and the fake builder's maximum
// observed concurrency is exactly 1.
func TestEnsureCorpus_OneBuildSlotPerProcess(t *testing.T) {
	logger, slotWaiting := slotWaitLogger(corpusBuildSlotWaitMessage)
	reg := NewCorpusRegistry(logger)
	t.Cleanup(reg.Close)
	storage := t.TempDir()
	const fp = "fp-slot"
	const keyA = "snap_aaaaaaaaaaaaaaaa"
	const keyB = "snap_bbbbbbbbbbbbbbbb"

	probe := newBuildProbe()
	releaseA, releaseB := make(chan struct{}), make(chan struct{})
	ctx := context.Background()
	errs := make(chan error, 2)

	// A becomes the builder of its own snapshot and parks inside the build.
	go func() {
		errs <- reg.EnsureCorpus(ctx, storage, keyA, "", fp, 8, probe.builder(storage, keyA, fp, releaseA), nil)
	}()
	select {
	case k := <-probe.entered:
		if k != keyA {
			t.Fatalf("the first build to run was %s; want %s", k, keyA)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the first build never entered")
	}

	// B is a different snapshot: its own lease, so the only thing standing
	// between B's callback and a concurrent build is the process slot.
	go func() {
		errs <- reg.EnsureCorpus(ctx, storage, keyB, "", fp, 8, probe.builder(storage, keyB, fp, releaseB), nil)
	}()
	select {
	case <-slotWaiting:
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the second build never queued on the process corpus-build slot (parallel builds are not serialized)")
	}
	// B is parked on the slot with its lease held: A is still the only
	// builder. A non-blocking check — with the slot this can never fire, so
	// the assertion is interleaving-independent.
	if _, ok := liveLeases(t, reg, storage)[keyB]; !ok {
		t.Fatal("the second builder does not hold its own snapshot's lease while queued on the slot")
	}
	select {
	case k := <-probe.entered:
		t.Fatalf("build %s entered while %s held the process corpus-build slot", k, keyA)
	default:
	}

	// A settles; only then may B enter its build.
	close(releaseA)
	select {
	case k := <-probe.entered:
		if k != keyB {
			t.Fatalf("after A settled the next build was %s; want %s", k, keyB)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the queued build never entered after the slot was released")
	}
	close(releaseB)
	for i := 0; i < 2; i++ {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("EnsureCorpus %d: %v", i, err)
			}
		case <-time.After(20 * time.Second):
			t.Fatal("watchdog: an EnsureCorpus call never settled")
		}
	}

	if got := probe.maxConcurrency(); got != 1 {
		t.Errorf("max concurrent corpus builds = %d; want 1 (one build slot per process)", got)
	}
	order := probe.buildOrder()
	if len(order) != 2 || order[0] != keyA || order[1] != keyB {
		t.Errorf("build order = %v; want [%s %s]", order, keyA, keyB)
	}
	cs := reg.storeFor(storage)
	for _, key := range []string{keyA, keyB} {
		if !cs.publishedCompatible(key, fp, 8) {
			t.Errorf("snapshot %s is not published after its build", key)
		}
	}
	if left := liveLeases(t, reg, storage); len(left) != 0 {
		t.Errorf("%d corpus build leases still held after both builds settled", len(left))
	}
}

// TestEnsureCorpus_BuildSlotReleasedWhenBuildFails pins the release half of
// the slot contract: a build that returns an error must leave the slot free,
// or every later corpus build in the process would queue behind a build
// that already settled.
func TestEnsureCorpus_BuildSlotReleasedWhenBuildFails(t *testing.T) {
	reg := NewCorpusRegistry(nil)
	t.Cleanup(reg.Close)
	storage := t.TempDir()
	const fp = "fp-slot-fail"
	const keyFail = "snap_cccccccccccccccc"
	const keyNext = "snap_dddddddddddddddd"
	ctx := context.Background()

	boom := errors.New("build fixture failure")
	err := reg.EnsureCorpus(ctx, storage, keyFail, "", fp, 8, func() error { return boom }, nil)
	if !errors.Is(err, boom) {
		t.Fatalf("a failing build returned %v; want the build error", err)
	}

	// The next build must run at once — a leaked slot would park it forever,
	// which the watchdog turns into a failure instead of a hang.
	done := make(chan error, 1)
	go func() {
		done <- reg.EnsureCorpus(ctx, storage, keyNext, "", fp, 8, func() error {
			return publishFixtureCorpus(storage, keyNext, fp)
		}, nil)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("EnsureCorpus after a failed build: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the build after a failed one never ran — the slot leaked")
	}
	if !reg.storeFor(storage).publishedCompatible(keyNext, fp, 8) {
		t.Error("the build after a failed one did not publish")
	}
}

// TestEnsureCorpus_SlotWaitIsCancelledByContext pins the ctx-bounded wait:
// an attacher queued on the slot leaves the queue when its context ends —
// the error is a transient cancellation (nothing proven about the store,
// nothing quarantined), its own lease is settled, nothing is published under
// its key, and the slot's holder plus the next attacher are unaffected.
func TestEnsureCorpus_SlotWaitIsCancelledByContext(t *testing.T) {
	logger, slotWaiting := slotWaitLogger(corpusBuildSlotWaitMessage)
	reg := NewCorpusRegistry(logger)
	t.Cleanup(reg.Close)
	storage := t.TempDir()
	const fp = "fp-slot-cancel"
	const keyA = "snap_eeeeeeeeeeeeeeee"
	const keyB = "snap_ffffffffffffffff"

	probe := newBuildProbe()
	releaseA := make(chan struct{})
	errs := make(chan error, 2)
	go func() {
		errs <- reg.EnsureCorpus(context.Background(), storage, keyA, "", fp, 8, probe.builder(storage, keyA, fp, releaseA), nil)
	}()
	select {
	case <-probe.entered:
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the slot holder never entered its build")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancelled := make(chan error, 1)
	go func() {
		cancelled <- reg.EnsureCorpus(ctx, storage, keyB, "", fp, 8, probe.builder(storage, keyB, fp, make(chan struct{})), nil)
	}()
	select {
	case <-slotWaiting:
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the cancelled attacher never queued on the slot")
	}
	cancel()
	select {
	case err := <-cancelled:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("a cancelled slot wait returned %v; want context.Canceled", err)
		}
		if !Transient(err) {
			t.Error("a cancelled slot wait is not transient — the repair ladder would read congestion as a verdict")
		}
		if scope := QuarantineScopeOf(err); scope != QuarantineNoStore {
			t.Errorf("a cancelled slot wait quarantines the %s store; want none", scope)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the cancelled attacher never left the slot queue")
	}
	if leases := liveLeases(t, reg, storage); len(leases) != 1 {
		t.Errorf("build leases after the cancelled wait = %v; want only the holder's %s", leases, keyA)
	}
	if reg.storeFor(storage).publishedCompatible(keyB, fp, 8) {
		t.Error("the cancelled attacher published a corpus it never built")
	}
	if got := probe.buildOrder(); len(got) != 1 || got[0] != keyA {
		t.Errorf("build order after the cancelled wait = %v; want [%s] (the cancelled attacher never built)", got, keyA)
	}

	// The holder settles normally and the cancelled key remains buildable.
	close(releaseA)
	select {
	case err := <-errs:
		if err != nil {
			t.Fatalf("the slot holder's EnsureCorpus: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the slot holder never settled")
	}
	done := make(chan error, 1)
	go func() {
		done <- reg.EnsureCorpus(context.Background(), storage, keyB, "", fp, 8, func() error {
			return publishFixtureCorpus(storage, keyB, fp)
		}, nil)
	}()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("EnsureCorpus of the cancelled key after the holder settled: %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("watchdog: the cancelled key never became buildable")
	}
	if got := probe.maxConcurrency(); got != 1 {
		t.Errorf("max concurrent corpus builds = %d; want 1", got)
	}
}
