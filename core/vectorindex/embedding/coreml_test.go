package embedding

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	ort "github.com/yalue/onnxruntime_go"
)

// librarySupportsCoreML reports whether the ONNX Runtime library this test
// run initialized carries the CoreML execution provider.
// AppendExecutionProviderCoreMLV2 fails on builds without it — a cheap,
// non-mutating probe (the T0.1 evidence probe TestCoreMLProbe_StockDarwinLibraryHasCoreML
// uses the same call). Requires the ONNX env to be live; when TestMain did
// not initialize it the answer is conservatively "no CoreML".
func librarySupportsCoreML(t *testing.T) bool {
	t.Helper()
	if !onnxEnvManagedForTests || !ort.IsInitialized() {
		return false
	}
	opts, err := ort.NewSessionOptions()
	if err != nil {
		return false
	}
	defer func() { _ = opts.Destroy() }()
	return opts.AppendExecutionProviderCoreMLV2(map[string]string{}) == nil
}

// TestAppendCoreMLProvider_Guards pins the pre-ORT guards of the CoreML
// append: the provider is a hard error on every non-darwin host (naming both
// the constraint and the host), and a non-zero device id is a hard error on
// darwin — CoreML exposes no device selection through the wrapper surface,
// the same loud-configuration rule as OpenVINO. Both guards run before any
// ORT call, so the assertions hold with or without a live ONNX Runtime
// environment; without one the nil options handle proves the guards never
// dereference it before deciding.
func TestAppendCoreMLProvider_Guards(t *testing.T) {
	t.Parallel()

	var opts *ort.SessionOptions
	if onnxEnvManagedForTests {
		var err error
		opts, err = ort.NewSessionOptions()
		if err != nil {
			t.Fatalf("NewSessionOptions: %v", err)
		}
		t.Cleanup(func() { _ = opts.Destroy() })
	}

	err := appendCoreMLProvider(opts, 5)
	if err == nil {
		t.Fatal("appendCoreMLProvider(opts, 5) error = nil, want a hard error")
	}
	if runtime.GOOS != "darwin" {
		if !strings.Contains(err.Error(), "darwin") || !strings.Contains(err.Error(), runtime.GOOS) {
			t.Errorf("appendCoreMLProvider error = %v, want the platform constraint naming darwin and %s", err, runtime.GOOS)
		}
		return
	}
	if !strings.Contains(err.Error(), "device_id") {
		t.Errorf("appendCoreMLProvider error = %v, want the device_id rule (CoreML exposes no device selection)", err)
	}
}

// TestCoreMLProvider_ExplicitRoundTrip is the CoreML counterpart of the CUDA
// GPU tests: on a darwin host whose ONNX Runtime build carries the CoreML EP
// (the stock macOS archive — the T0.1 probe
// TestCoreMLProbe_StockDarwinLibraryHasCoreML proves the pinned one does), an
// explicit "coreml" request must produce a working embedder whose
// ExecutionProvider() reports "coreml", and a real embedding round-trip must
// succeed with telemetry recording the inference stage — the latency
// measurement the phase-5 acceptance criterion reads (CoreML dispatches the
// graph across ANE/GPU/CPU per its own policy, so the absolute numbers are
// machine-specific and only reported, never asserted).
//
// Env-gated (loud skip elsewhere), mirroring TestGPUInUse_AfterRealCUDAInference:
//
//	EMBEDDING_TEST_MODEL_PATH=/path/jina-v2-small.onnx \
//	EMBEDDING_TEST_TOKENIZER_PATH=/path/tokenizer.json \
//	EMBEDDING_TEST_LIBRARY_PATH=/path/libonnxruntime.dylib \
//	EMBEDDING_TEST_PROVIDER=coreml \
//	go test -run TestCoreMLProvider -v ./core/vectorindex/embedding
//
// Known expected diagnostic, emitted by Apple's CoreML framework inside the
// native library (not through any logging channel this package owns):
// "Context leak detected, CoreAnalytics returned false" — framework-level
// chatter around the ANE context lifecycle that appears only in these
// env-gated local runs; it is third-party native output, not a suite
// diagnostic, and CI never sees it (the gate skips there).
func TestCoreMLProvider_ExplicitRoundTrip(t *testing.T) {
	if os.Getenv("EMBEDDING_TEST_PROVIDER") != ExecutionProviderCoreML {
		t.Skip("EMBEDDING_TEST_PROVIDER != coreml; skipping the CoreML integration test")
	}
	if runtime.GOOS != "darwin" {
		t.Skip("CoreML execution provider requires darwin; GOOS=" + runtime.GOOS)
	}

	libPath := testLibraryPath(t)
	tokPath := testTokenizerPath(t)
	modelPath := testModelPath(t)

	t.Setenv("HOME", t.TempDir())
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(cache, coreMLCacheName)
	telemetry := &Telemetry{}
	emb, err := NewEmbedder(EmbedderConfig{
		ModelPath:         modelPath,
		TokenizerPath:     tokPath,
		LibraryPath:       libPath,
		ExecutionProvider: ExecutionProviderCoreML,
		Telemetry:         telemetry,
	})
	if err != nil {
		t.Fatalf("NewEmbedder(explicit coreml) error = %v", err)
	}
	t.Cleanup(func() { closeSessionOnly(emb) })

	if got := emb.ExecutionProvider(); got != ExecutionProviderCoreML {
		t.Fatalf("ExecutionProvider() = %q, want %q", got, ExecutionProviderCoreML)
	}

	vec, err := emb.EmbedQuery(context.Background(), "coreml integration round trip")
	if err != nil {
		t.Fatalf("EmbedQuery() under CoreML failed: %v", err)
	}
	if len(vec) != DefaultHiddenDim {
		t.Fatalf("embedding dim = %d, want %d", len(vec), DefaultHiddenDim)
	}
	var norm float64
	for _, v := range vec {
		norm += float64(v) * float64(v)
	}
	norm = math.Sqrt(norm)
	if diff := math.Abs(norm - 1.0); diff > 1e-5 {
		t.Errorf("embedding norm = %f, want 1.0 (diff=%e)", norm, diff)
	}

	// A short request must not pay the CoreML compilation cost.
	vecs, err := emb.EmbedDocuments(context.Background(), []string{"first document", "second document"})
	if err != nil {
		t.Fatalf("EmbedDocuments() under CoreML failed: %v", err)
	}
	if len(vecs) != 2 {
		t.Fatalf("EmbedDocuments() count = %d, want 2", len(vecs))
	}

	if emb.batchSess != nil {
		t.Fatal("EmbedDocuments(2) created a CoreML batch session, want CPU tail only")
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("Stat(CoreML cache after tail) error = %v, want not found", err)
	}
	cpu, err := NewEmbedder(EmbedderConfig{
		ModelPath: modelPath, TokenizerPath: tokPath, LibraryPath: libPath, ExecutionProvider: ExecutionProviderCPU,
	})
	if err != nil {
		t.Fatalf("NewEmbedder(cpu) error = %v", err)
	}
	t.Cleanup(func() { closeSessionOnly(cpu) })
	texts := batchTestTexts(19)
	ref, err := cpu.EmbedDocuments(t.Context(), texts)
	if err != nil {
		t.Fatalf("CPU EmbedDocuments(19) error = %v", err)
	}
	var batch *onnxSession
	for _, n := range []int{8, 19, 9, 8} {
		before := telemetry.Snapshot()
		got, err := emb.EmbedDocuments(t.Context(), texts[:n])
		if err != nil || len(got) != n {
			t.Fatalf("EmbedDocuments(%d) returned %d vectors, %v; want %d, nil", n, len(got), err, n)
		}
		after := telemetry.Snapshot()
		if calls := after.Stages[StageONNXInference].Calls - before.Stages[StageONNXInference].Calls; int(calls) != (n+7)/8 || int(after.BatchRows-before.BatchRows) != n {
			t.Errorf("EmbedDocuments(%d) calls/rows = %d/%d, want %d/%d", n, calls, after.BatchRows-before.BatchRows, (n+7)/8, n)
		}
		if emb.batchSess == nil || emb.batchSess.batchSize != 8 || (batch != nil && emb.batchSess != batch) {
			t.Fatalf("EmbedDocuments(%d): expected one persistent 8-row session", n)
		}
		batch = emb.batchSess
		for i, v := range got {
			if len(v) != DefaultHiddenDim || !(cosineSimilarity(v, ref[i]) >= 0.99999) {
				t.Errorf("EmbedDocuments(%d)[%d]: want %d components and cosine >= 0.99999 vs CPU, got dim %d", n, i, DefaultHiddenDim, len(v))
			}
		}
	}

	entries, err := os.ReadDir(root)
	if err != nil || len(entries) != 1 || strings.HasPrefix(entries[0].Name(), ".") {
		t.Fatalf("ReadDir(CoreML cache) = %v, %v; want one published model directory", entries, err)
	}
	entry := filepath.Join(root, entries[0].Name())
	if err := privateCoreMLDir(filepath.Join(entry, ".ready")); err != nil {
		t.Errorf("CoreML readiness marker error = %v, want nil", err)
	}
	if files, err := os.ReadDir(entry); err != nil || len(files) < 2 {
		t.Errorf("ReadDir(CoreML entry) = %v, %v; want cached model artifacts", files, err)
	}
	snap := telemetry.Snapshot()
	inference := snap.Stages[StageONNXInference]
	if inference.Calls == 0 {
		t.Fatal("telemetry recorded no ONNX inference calls; the round trip did not run through the session")
	}
	avg := float64(inference.Duration) / float64(time.Millisecond) / float64(inference.Calls)
	t.Logf("CoreML inference telemetry: %d calls, %.1f ms/call", inference.Calls, avg)
}

// TestCoreMLProvider_AutoLadderResolvesCoreML pins the darwin auto ladder end
// to end: "auto" on darwin attempts the CoreML rung first — the only rung the
// platform carries — and on a library that carries the EP it must win, with
// no CPU fallback and no degraded WARN. Env-gated like the explicit test.
func TestCoreMLProvider_AutoLadderResolvesCoreML(t *testing.T) {
	if runtime.GOOS != "darwin" {
		t.Skip("the darwin auto ladder carries CoreML only; skipping on " + runtime.GOOS)
	}
	libPath := testLibraryPath(t)
	tokPath := testTokenizerPath(t)
	modelPath := testModelPath(t)

	t.Setenv("HOME", t.TempDir())
	logs := newProviderLogs()
	emb, err := NewEmbedder(EmbedderConfig{
		ModelPath:         modelPath,
		TokenizerPath:     tokPath,
		LibraryPath:       libPath,
		ExecutionProvider: ExecutionProviderAuto,
		Logger:            logs.logger(),
	})
	if err != nil {
		t.Fatalf("auto on darwin: NewEmbedder() error = %v", err)
	}
	t.Cleanup(func() { closeSessionOnly(emb) })

	if got := emb.ExecutionProvider(); got != ExecutionProviderCoreML {
		t.Fatalf("ExecutionProvider() = %q, want %q (the darwin ladder's CoreML rung must win)", got, ExecutionProviderCoreML)
	}
	if got := emb.PreferredBatchMultiple(); got != 8 {
		t.Fatalf("PreferredBatchMultiple(auto) = %d, want 8 before first batch", got)
	}
	emb.inferenceErrStreak = 1
	if _, err := emb.EmbedQuery(t.Context(), "auto resolves to coreml"); err != nil {
		t.Fatalf("EmbedQuery() error = %v", err)
	}
	texts := batchTestTexts(8)
	if _, err := emb.EmbedDocuments(t.Context(), texts[:2]); err != nil {
		t.Fatalf("EmbedDocuments(2) error = %v", err)
	}
	if emb.inferenceErrStreak != 1 || emb.batchSess != nil {
		t.Fatalf("CPU query and tail: streak=%d batch created=%t, want 1, false", emb.inferenceErrStreak, emb.batchSess != nil)
	}
	vecs, err := emb.EmbedDocuments(t.Context(), texts)
	if err != nil || len(vecs) != 8 {
		t.Fatalf("EmbedDocuments(8) returned %d vectors, %v; want 8, nil", len(vecs), err)
	}
	if emb.ExecutionProvider() != ExecutionProviderCoreML || emb.batchSess == nil || emb.batchSess.batchSize != 8 || emb.inferenceErrStreak != 0 {
		t.Errorf("first full batch: provider=%s streak=%d; want static 8-row CoreML session and zero streak", emb.ExecutionProvider(), emb.inferenceErrStreak)
	}
	if logs.contains("falling back to CPU") {
		t.Errorf("unexpected CPU-fallback WARN in logs:\n%s", logs.buf.String())
	}
}
