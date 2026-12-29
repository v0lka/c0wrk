package embedding

import (
	"bytes"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"testing"
)

// goroutineID returns the calling goroutine's id, parsed from its stack
// header. The runner's goroutine calls runtime.LockOSThread and never
// unlocks, so "same goroutine" and "same OS thread" are equivalent for it —
// which is the property these tests actually care about and cannot observe
// directly in portable Go.
//
// This helper is invoked from inside r.do/onORTThread job closures, which
// run on the runner's dedicated goroutine — NOT the test goroutine. The
// testing package forbids FailNow (i.e. t.Fatalf) outside the goroutine
// running the test: it must call runtime.Goexit on the right goroutine to
// fail the test, and calling it elsewhere is undefined behavior (it can
// mark the wrong test failed, or leave the test hanging). t.Errorf only
// flags a failure and returns, so it is safe from any goroutine. On a
// parse failure we therefore report via t.Errorf and return 0; the
// callers' existing "id == 0" checks on the test goroutine then propagate
// the failure to the test proper.
func goroutineID(t *testing.T) uint64 {
	t.Helper()
	var buf [64]byte
	n := runtime.Stack(buf[:], false)
	line := buf[:n]
	const prefix = "goroutine "
	if !bytes.HasPrefix(line, []byte(prefix)) {
		t.Errorf("unexpected stack header %q", line)
		return 0
	}
	rest := line[len(prefix):]
	sp := bytes.IndexByte(rest, ' ')
	if sp < 0 {
		t.Errorf("unexpected stack header %q", line)
		return 0
	}
	id, err := strconv.ParseUint(string(rest[:sp]), 10, 64)
	if err != nil {
		t.Errorf("parsing goroutine id from %q: %v", line, err)
		return 0
	}
	return id
}

func TestProviderUsesDedicatedThread(t *testing.T) {
	// The runner policy in table form: the CPU provider (and its ""
	// synonym) stays inline (the byte-for-byte-unchanged legacy path),
	// every hardware provider — and "auto", whose ladder begins on a
	// hardware provider — is pinned to the single locked ONNX thread, and
	// any unrecognized value pins too (fail closed, so a future hardware
	// provider cannot silently skip the locked thread).
	cases := []struct {
		provider string
		want     bool
	}{
		{ExecutionProviderCPU, false},
		{"", false},
		{ExecutionProviderCUDA, true},
		{ExecutionProviderOpenVINO, true},
		{ExecutionProviderCoreML, true},
		{ExecutionProviderDirectML, true},
		{ExecutionProviderAuto, true},
		{"tpu", true},
	}
	for _, tc := range cases {
		if got := providerUsesDedicatedThread(tc.provider); got != tc.want {
			t.Errorf("providerUsesDedicatedThread(%q) = %v, want %v", tc.provider, got, tc.want)
		}
	}
}

func TestORTRunner_SingleThreadAcrossCallers(t *testing.T) {
	// The whole point of the runner: no matter how many different goroutines
	// (and therefore OS threads) call in, ONNX work lands on exactly one.
	r := newORTRunner(nil)
	defer r.stop()

	const callers = 20
	ids := make([]uint64, callers)
	var wg sync.WaitGroup
	for i := range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			runtime.LockOSThread() // caller sits on its own OS thread
			defer runtime.UnlockOSThread()
			r.do(func() { ids[i] = goroutineID(t) })
		}()
	}
	wg.Wait()

	for i, id := range ids {
		if id == 0 {
			t.Fatalf("job %d did not run", i)
		}
		if id != ids[0] {
			t.Errorf("job %d ran on goroutine %d, want %d (all jobs must share one thread)", i, id, ids[0])
		}
	}
	if ids[0] == goroutineID(t) {
		t.Error("jobs ran on the calling goroutine, want the runner's dedicated one")
	}
}

func TestORTRunner_Serializes(t *testing.T) {
	// Jobs must never overlap: the ONNX sessions they drive are not
	// concurrency-safe. The job queue is unbuffered, so a job that parks holds
	// the runner: the event trail pins the strict serialization order without
	// a scheduler yield, and the fan-out re-checks the concurrency counter
	// under contention.
	r := newORTRunner(nil)
	defer r.stop()

	var (
		mu     sync.Mutex
		events []string
	)
	record := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}

	entered := make(chan struct{})
	hold := make(chan struct{})
	attempted := make(chan struct{})
	var wg sync.WaitGroup

	wg.Add(1)
	go func() {
		defer wg.Done()
		r.do(func() {
			record("a-in")
			close(entered)
			<-hold
			record("a-out")
		})
	}()
	<-entered

	// The second job is submitted while the first is parked on the runner; it
	// cannot enter until the parked job returns.
	wg.Add(1)
	go func() {
		defer wg.Done()
		close(attempted)
		r.do(func() { record("b-in") })
	}()
	<-attempted

	close(hold)
	wg.Wait()

	mu.Lock()
	got := append([]string(nil), events...)
	mu.Unlock()
	if want := []string{"a-in", "a-out", "b-in"}; !slices.Equal(got, want) {
		t.Errorf("job event order = %v, want %v (a parked job must hold the runner)", got, want)
	}

	var (
		cntMu   sync.Mutex
		active  int
		maxSeen int
	)
	var fan sync.WaitGroup
	for range 50 {
		fan.Add(1)
		go func() {
			defer fan.Done()
			r.do(func() {
				cntMu.Lock()
				active++
				if active > maxSeen {
					maxSeen = active
				}
				active--
				cntMu.Unlock()
			})
		}()
	}
	fan.Wait()
	if maxSeen != 1 {
		t.Errorf("max concurrent jobs = %d, want 1", maxSeen)
	}
}

func TestORTRunner_PanicReachesCallerAndRunnerSurvives(t *testing.T) {
	// A panic inside a job must not kill the runner goroutine: that would
	// leave every later do() blocked forever on a channel nobody reads. The
	// re-raised value must also be the ORIGINAL panic value with its type
	// intact, so a caller matching on the value (rather than just checking
	// non-nil) sees exactly what the job panicked with.
	r := newORTRunner(nil)
	defer r.stop()

	func() {
		defer func() {
			p := recover()
			if p == nil {
				t.Error("do() did not propagate the job's panic to the caller")
				return
			}
			if p != any("boom") {
				t.Errorf("recovered panic = %#v (%T), want the original value %q (string)", p, p, "boom")
			}
		}()
		r.do(func() { panic("boom") })
	}()

	// The runner must still serve work — and from the same thread as before.
	done := make(chan uint64, 1)
	r.do(func() { done <- goroutineID(t) })
	if id := <-done; id == 0 {
		t.Error("runner stopped serving jobs after a panic")
	}
}

func TestRunOnORTThread_NilRunsInline(t *testing.T) {
	// The CPU provider passes a nil runner and must keep calling ONNX
	// directly, with no channel hop and no extra thread.
	want := goroutineID(t)
	var got uint64
	runOnORTThread(nil, func() { got = goroutineID(t) })
	if got != want {
		t.Errorf("fn ran on goroutine %d, want the caller's %d", got, want)
	}
}

func TestEmbedderOnORTThread_ParallelCallsShareOneThread(t *testing.T) {
	// The production invariant behind the CUDA fix: Embedder funnels every
	// ONNX touch through onORTThread, so no matter how many goroutines call
	// EmbedQuery/EmbedDocuments concurrently (the indexer does), the ONNX
	// work lands on exactly one OS thread for the embedder's whole lifetime.
	// Unlike TestORTRunner_SingleThreadAcrossCallers this exercises the
	// Embedder path rather than the bare runner, and unlike it this also
	// pins the thread across two sequential waves of parallel callers — the
	// footprint must stay flat over the embedder's lifetime, not just within
	// one burst. No ONNX assets are needed: the calls stop at the runner and
	// never reach the runtime.
	e := &Embedder{}
	e.runner.Store(newORTRunner(nil))
	defer e.runner.Load().stop()

	const callers = 32
	ids := make([]uint64, callers)
	runWave := func() {
		var wg sync.WaitGroup
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				runtime.LockOSThread() // each caller sits on its own OS thread
				defer runtime.UnlockOSThread()
				e.onORTThread(func() { ids[i] = goroutineID(t) })
			}()
		}
		wg.Wait()
	}

	runWave()
	first := ids[0]
	if first == 0 {
		t.Fatal("no job ran in the first wave")
	}
	for i, id := range ids {
		if id == 0 {
			t.Fatalf("job %d did not run", i)
		}
		if id != first {
			t.Errorf("job %d ran on goroutine %d, want %d (all calls must share one thread)", i, id, first)
		}
	}

	// Second wave, later in the embedder's lifetime: still the same thread.
	runWave()
	for i, id := range ids {
		if id != first {
			t.Errorf("second wave job %d ran on goroutine %d, want %d (thread must not change over the lifetime)", i, id, first)
		}
	}

	if first == goroutineID(t) {
		t.Error("jobs ran on the calling goroutine, want the runner's dedicated one")
	}
}
