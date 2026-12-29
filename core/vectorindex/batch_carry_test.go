package vectorindex

import (
	"context"
	"errors"
	"math"
	"path/filepath"
	"slices"
	"testing"

	chromem "github.com/philippgille/chromem-go"
)

type carryBatchEmbedder struct{ *fakeBatchEmbedder }

func (carryBatchEmbedder) PreferredBatchMultiple() int { return 8 }

func newCarryAccumulator(t *testing.T, svc *Service) *documentAccumulator {
	t.Helper()
	pass := svc.beginPassLease()
	t.Cleanup(pass.release)
	return newDocumentAccumulator(svc, svc.telemetry, pass)
}

func addCarryFiles(t *testing.T, acc *documentAccumulator, docs []chromem.Document) {
	t.Helper()
	lex := lexicalBatchTestDocs(docs)
	for i := range docs {
		if err := acc.addFile(context.Background(), docs[i:i+1], lex[i:i+1]); err != nil {
			t.Fatalf("addFile(%s): %v", docs[i].ID, err)
		}
	}
}

func TestDocumentAccumulator_CarryPreferredMultiple(t *testing.T) {
	batch := carryBatchEmbedder{&fakeBatchEmbedder{}}
	svc := newBatchTestService(t, batch, 30, nil, nil)
	acc := newCarryAccumulator(t, svc)
	addCarryFiles(t, acc, batchTestDocs(120))
	if err := acc.finish(context.Background()); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if got, want := batch.recordedBatchSizes(), []int{24, 24, 24, 24, 24}; !slices.Equal(got, want) {
		t.Errorf("EmbedDocuments sizes for 120 inputs at capacity 30 = %v, want %v", got, want)
	}
}

func TestDocumentAccumulator_CarryUniqueMisses(t *testing.T) {
	ctx := context.Background()
	batch := carryBatchEmbedder{&fakeBatchEmbedder{l2Normalize: true}}
	base := normalizedFakeEmbeddingFunc()
	root := t.TempDir()
	svc, err := NewService(ServiceConfig{
		EmbeddingFunc:             base,
		BatchEmbedder:             batch,
		EmbeddingCacheFingerprint: "carry",
		EmbeddingDimension:        8,
		EmbeddingCacheMaxBytes:    1 << 20,
	})
	if err != nil {
		t.Fatalf("NewService: %v", err)
	}
	t.Cleanup(func() { _ = svc.Close() })
	if err := svc.SetProject("carry", root, filepath.Join(root, "cache")); err != nil {
		t.Fatalf("SetProject: %v", err)
	}
	if err := svc.SwitchBranch(ctx, "main"); err != nil {
		t.Fatalf("SwitchBranch: %v", err)
	}

	docs := batchTestDocs(40)
	docs[0].Content = "shared\r\nchunk"
	docs[1].Content = "cached"
	docs[2].Embedding = []float32{1, 0, 0, 0, 0, 0, 0, 0}
	docs[32].Content = "shared\nchunk"
	svc.AcquireWriteLock()
	_, failed, err := svc.resolveEmbeddingChunk(ctx, []string{"cached"})
	svc.ReleaseWriteLock()
	if err != nil || len(failed) != 0 {
		t.Fatalf("seeding cache: failed=%v err=%v", failed, err)
	}
	batch.resetCalls()

	// The duplicate straddles the old 32-document boundary, before miss 32.
	wantTexts := []string{"shared\nchunk"}
	for i := 3; i < len(docs); i++ {
		if i != 32 {
			wantTexts = append(wantTexts, docs[i].Content)
		}
	}
	acc := newCarryAccumulator(t, svc)
	addCarryFiles(t, acc, docs)
	if got := batch.recordedBatchSizes(); !slices.Equal(got, []int{32}) {
		t.Errorf("EmbedDocuments sizes before finish = %v, want [32]", got)
	}
	if err := acc.finish(ctx); err != nil {
		t.Fatalf("finish: %v", err)
	}
	if got := batch.recordedBatchSizes(); !slices.Equal(got, []int{32, 5}) {
		t.Errorf("EmbedDocuments sizes after finish = %v, want [32 5]", got)
	}
	if got := batch.recordedTexts(); !slices.Equal(got, wantTexts) {
		t.Errorf("EmbedDocuments texts = %q, want %q", got, wantTexts)
	}
	for _, doc := range docs {
		got, err := svc.current.collection.GetByID(ctx, doc.ID)
		if err != nil {
			t.Fatalf("GetByID(%s): %v", doc.ID, err)
		}
		want := doc.Embedding
		if len(want) == 0 {
			want, err = base(ctx, normalizeEmbeddingChunk(doc.Content))
			if err != nil {
				t.Fatalf("embedding reference for %s: %v", doc.ID, err)
			}
		}
		if !slices.EqualFunc(got.Embedding, want, func(a, b float32) bool { return math.Abs(float64(a-b)) < 1e-6 }) {
			t.Errorf("GetByID(%s).Embedding = %v, want %v", doc.ID, got.Embedding, want)
		}
	}
}

func TestDocumentAccumulator_CarryBoundedByInputCount(t *testing.T) {
	batch := carryBatchEmbedder{&fakeBatchEmbedder{}}
	svc := newBatchTestService(t, batch, 0, nil, nil)
	acc := newCarryAccumulator(t, svc)
	docs := batchTestDocs(200)
	for i := range docs[:199] {
		docs[i].Content = "repeated"
	}
	addCarryFiles(t, acc, docs[:199])
	if got := batch.recordedBatchSizes(); len(got) != 0 {
		t.Errorf("EmbedDocuments sizes after 199 duplicate inputs = %v, want no calls", got)
	}
	addCarryFiles(t, acc, docs[199:])
	if got := batch.recordedBatchSizes(); !slices.Equal(got, []int{2}) {
		t.Errorf("EmbedDocuments sizes at input 200 = %v, want [2] before finish", got)
	}
	if got := svc.current.collection.Count(); got != 200 {
		t.Errorf("collection Count at input 200 = %d, want 200 before finish", got)
	}
}

func TestDocumentAccumulator_CarryCancellation(t *testing.T) {
	batch := carryBatchEmbedder{&fakeBatchEmbedder{}}
	svc := newBatchTestService(t, batch, 0, nil, nil)
	acc := newCarryAccumulator(t, svc)
	docs := batchTestDocs(32)
	docs[31].Content = docs[0].Content
	addCarryFiles(t, acc, docs)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := acc.finish(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("finish(canceled) = %v, want context.Canceled", err)
	}
	if got := batch.recordedBatchSizes(); len(got) != 0 {
		t.Errorf("EmbedDocuments sizes for canceled 31-miss tail = %v, want no calls", got)
	}
	if got := svc.current.collection.Count(); got != 0 {
		t.Errorf("collection Count after canceled finish = %d, want 0", got)
	}
}
