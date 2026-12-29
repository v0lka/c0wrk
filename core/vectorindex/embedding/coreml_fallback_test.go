package embedding

import (
	"errors"
	"testing"
	"time"
)

func TestStaticCoreMLFailureStreak(t *testing.T) {
	coreErr := errors.New("CoreML inference failed")
	cpuErr := errors.New("CPU tail failed")
	for _, mode := range []string{ExecutionProviderAuto, ExecutionProviderCoreML} {
		t.Run(mode, func(t *testing.T) {
			var slides, retries int
			e, _ := newDegradeTestEmbedder(func(from, to, cause string) {
				slides++
				if from != ExecutionProviderCoreML || to != ExecutionProviderCPU || cause != coreErr.Error() {
					t.Errorf("unexpected degradation: %s -> %s: %s", from, to, cause)
				}
			})
			e.executionProvider, e.batchSize = ExecutionProviderCoreML, 32
			e.fallbackPending = mode == ExecutionProviderAuto
			e.sess, e.batchSess = &onnxSession{}, &onnxSession{}
			e.mu.Lock()
			defer e.mu.Unlock()
			attempt := func(rows int, failure, wantErr error, wantStreak int) {
				t.Helper()
				err := e.embedFixedInference(rows, func() error {
					if e.executionProvider == ExecutionProviderCPU {
						retries++
						return nil
					}
					return failure
				}, func() error { return nil })
				if !errors.Is(err, wantErr) || e.inferenceErrStreak != wantStreak {
					t.Fatalf("embedFixedInference(%d, %v) = %v, streak %d; want %v, streak %d", rows, failure, err, e.inferenceErrStreak, wantErr, wantStreak)
				}
			}
			attempt(8, coreErr, coreErr, 1)
			attempt(8, nil, nil, 0)
			attempt(8, coreErr, coreErr, 1)
			for _, rows := range []int{1, 2, 7} {
				attempt(rows, cpuErr, cpuErr, 1)
				attempt(rows, nil, nil, 1)
			}
			if mode == ExecutionProviderAuto {
				attempt(8, coreErr, nil, 0)
				if slides != 1 || retries != 1 || e.executionProvider != ExecutionProviderCPU {
					t.Errorf("auto: slides=%d retries=%d provider=%s; want 1, 1, cpu", slides, retries, e.executionProvider)
				}
			} else {
				attempt(8, coreErr, coreErr, 2)
				if slides != 0 || retries != 0 || e.executionProvider != ExecutionProviderCoreML {
					t.Errorf("explicit: slides=%d retries=%d provider=%s; want 0, 0, coreml", slides, retries, e.executionProvider)
				}
			}
		})
	}
}

func TestStaticCoreMLLazyCreationFailure(t *testing.T) {
	failure := errors.New("CoreML compilation failed")
	for _, mode := range []string{ExecutionProviderAuto, ExecutionProviderCoreML} {
		t.Run(mode, func(t *testing.T) {
			var slides, creations int
			e, _ := newDegradeTestEmbedder(func(_, _, _ string) { slides++ })
			e.executionProvider, e.batchSize = ExecutionProviderCoreML, 32
			e.fallbackPending = mode == ExecutionProviderAuto
			tail := &onnxSession{}
			e.sess = tail
			cpu := &onnxSession{}
			e.newSessionFn = func(rows, _ int) (*onnxSession, error) {
				creations++
				if e.executionProvider == ExecutionProviderCoreML && rows == 8 {
					return nil, failure
				}
				if e.executionProvider != ExecutionProviderCPU || rows != e.batchSize {
					t.Fatalf("newSession(%d) on %s, want 32 on CPU", rows, e.executionProvider)
				}
				return cpu, nil
			}
			e.mu.Lock()
			err := e.ensureBatchSession()
			e.mu.Unlock()
			if mode == ExecutionProviderAuto {
				if err != nil || creations != 2 || slides != 1 || e.batchSess != cpu || e.sess != nil || e.PreferredBatchMultiple() != 0 {
					t.Errorf("ensureBatchSession(auto) = %v, creations=%d slides=%d; want one CPU retry replacing the tail and clearing the hint", err, creations, slides)
				}
			} else if !errors.Is(err, failure) || creations != 1 || slides != 0 || e.batchSess != nil || e.sess != tail || e.PreferredBatchMultiple() != 8 {
				t.Errorf("ensureBatchSession(explicit) = %v, creations=%d slides=%d; want compilation error and unchanged CoreML state", err, creations, slides)
			}
		})
	}
}

func TestPreferredBatchMultiple(t *testing.T) {
	for _, tc := range []struct {
		provider                  string
		capacity                  int
		buckets, pipeline, closed bool
		want                      int
	}{
		{ExecutionProviderCoreML, 8, false, false, false, 8},
		{ExecutionProviderCoreML, 32, false, false, false, 8},
		{ExecutionProviderCoreML, 7, false, false, false, 0},
		{ExecutionProviderCoreML, 32, true, false, false, 0},
		{ExecutionProviderCoreML, 32, false, true, false, 0},
		{ExecutionProviderCoreML, 32, false, false, true, 0},
		{ExecutionProviderCPU, 32, false, false, false, 0},
		{ExecutionProviderCUDA, 32, false, false, false, 0},
	} {
		e := &Embedder{executionProvider: tc.provider, batchSize: tc.capacity, lengthBuckets: tc.buckets, batchPipeline: tc.pipeline, closed: tc.closed}
		if got := e.PreferredBatchMultiple(); got != tc.want {
			t.Errorf("PreferredBatchMultiple(%+v) = %d, want %d", tc, got, tc.want)
		}
	}
}

func TestPreferredBatchMultipleBusy(t *testing.T) {
	e := &Embedder{executionProvider: ExecutionProviderCoreML, batchSize: 8}
	e.mu.Lock()
	result := make(chan int, 1)
	go func() { result <- e.PreferredBatchMultiple() }()
	select {
	case got := <-result:
		e.mu.Unlock()
		if got != 0 {
			t.Errorf("PreferredBatchMultiple(busy) = %d, want 0", got)
		}
	case <-time.After(time.Second):
		e.mu.Unlock()
		<-result
		t.Fatal("PreferredBatchMultiple blocked behind inference")
	}
}
