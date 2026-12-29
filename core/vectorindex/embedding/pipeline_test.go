package embedding

import (
	"context"
	"errors"
	"reflect"
	"sync"
	"testing"
)

func TestOneAheadPipeline_DepthAndOrder(t *testing.T) {
	// The producer announces each start on its own channel, so the depth-1
	// bound is observed through the producer's events instead of a timer.
	started := make(chan int, 8)
	pipeline := startOneAheadPipeline(context.Background(), 4, func(_ context.Context, i int) (int, error) {
		started <- i
		return i, nil
	})

	first := <-pipeline.items
	if first.value != 0 {
		t.Fatalf("first item = %d, want 0", first.value)
	}
	// One ahead: with item 0 taken, the producer has started item 1 and is
	// parked in the unbuffered handoff. Item 2 is unreachable until the
	// consumer takes item 1.
	for want := 0; want <= 1; want++ {
		if got := <-started; got != want {
			t.Fatalf("producer start event = %d, want %d", got, want)
		}
	}
	select {
	case i := <-started:
		t.Fatalf("producer started item %d while item 1 awaited its handoff, want the depth-1 bound", i)
	default:
	}

	got := []int{first.value}
	for item := range pipeline.items {
		got = append(got, item.value)
	}
	if err := pipeline.stop(); err != nil {
		t.Fatal(err)
	}
	if want := []int{0, 1, 2, 3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("pipeline order = %v, want %v", got, want)
	}
}

func TestOneAheadPipeline_ErrorCancelAndWaitPaths(t *testing.T) {
	t.Run("producer error is joined", func(t *testing.T) {
		wantErr := errors.New("tokenization failed")
		pipeline := startOneAheadPipeline(context.Background(), 3, func(_ context.Context, i int) (int, error) {
			if i == 1 {
				return 0, wantErr
			}
			return i, nil
		})
		if item := <-pipeline.items; item.value != 0 {
			t.Fatalf("first item = %d, want 0", item.value)
		}
		for range pipeline.items {
		}
		if err := pipeline.stop(); !errors.Is(err, wantErr) {
			t.Fatalf("stop error = %v, want %v", err, wantErr)
		}
		if err := pipeline.stop(); !errors.Is(err, wantErr) {
			t.Fatalf("second stop error = %v, want %v", err, wantErr)
		}
	})

	t.Run("consumer abort cancels blocked handoff and joins", func(t *testing.T) {
		pipeline := startOneAheadPipeline(context.Background(), 3, func(_ context.Context, i int) (int, error) {
			return i, nil
		})
		waitForPipelineProduction(t, pipeline)
		if err := pipeline.stop(); !errors.Is(err, context.Canceled) {
			t.Fatalf("stop error = %v, want context.Canceled", err)
		}
	})

	t.Run("cancel releases blocked handoff and joins", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		pipeline := startOneAheadPipeline(ctx, 3, func(_ context.Context, i int) (int, error) {
			return i, nil
		})
		waitForPipelineProduction(t, pipeline)
		cancel()
		if err := pipeline.stop(); !errors.Is(err, context.Canceled) {
			t.Fatalf("stop error = %v, want context.Canceled", err)
		}
	})
}

func TestTokenizer_ConcurrentEncodeRaceAndDeterminism(t *testing.T) {
	tok, err := NewTokenizer(testTokenizerPath(t))
	if err != nil {
		t.Fatal(err)
	}
	texts := []string{"hello world", "deterministic concurrent tokenizer", "Привет, мир", "invalid \xff input"}
	type encoded struct {
		ids, mask, types []int64
		lengths          []int
	}
	want := make([]encoded, len(texts))
	for i, text := range texts {
		ids, mask, types, lengths, encodeErr := tok.EncodeBatchWithLengths([]string{text}, 128)
		if encodeErr != nil {
			t.Fatal(encodeErr)
		}
		want[i] = encoded{ids: ids, mask: mask, types: types, lengths: lengths}
	}

	const workers = 8
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for worker := 0; worker < workers; worker++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for round := 0; round < 50; round++ {
				i := (worker + round) % len(texts)
				ids, mask, types, lengths, encodeErr := tok.EncodeBatchWithLengths([]string{texts[i]}, 128)
				if encodeErr != nil {
					errs <- encodeErr
					return
				}
				got := encoded{ids: ids, mask: mask, types: types, lengths: lengths}
				if !reflect.DeepEqual(got, want[i]) {
					errs <- errors.New("concurrent tokenizer output differs from serial baseline")
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Error(err)
	}
}

func TestEmbedder_BatchPipelineParityAndOrder(t *testing.T) {
	e, err := NewEmbedder(EmbedderConfig{
		ModelPath: testModelPath(t), TokenizerPath: testTokenizerPath(t), LibraryPath: testLibraryPath(t),
		BatchSize: 4,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer closeSessionOnly(e)

	texts := []string{
		"zero unique document", "one unique document", "two unique document", "three unique document",
		"four unique document", "five unique document", "six unique document", "seven unique document",
		"eight unique partial tail",
	}
	serial, err := e.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	e.batchPipeline = true
	pipelined, err := e.EmbedDocuments(context.Background(), texts)
	if err != nil {
		t.Fatal(err)
	}
	assertEmbeddingParity(t, pipelined, serial, 0)
}

func waitForPipelineProduction[T any](t *testing.T, pipeline *oneAheadPipeline[T]) {
	t.Helper()
	// Non-blocking check: the producer must still be parked in the handoff.
	// A timer would be an absence sample; the block below is the assertion.
	select {
	case err := <-pipeline.done:
		t.Fatalf("producer exited before cancellation while handoff was blocked (err=%v)", err)
	default:
	}
}
