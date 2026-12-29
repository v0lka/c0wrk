package embedding

import (
	"context"
	"fmt"
	"math"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	ort "github.com/yalue/onnxruntime_go"
)

// TestAppendDirectMLProvider_Guards pins the pre-ORT guards of the DirectML
// append. Both guards run before any ORT call, so the assertions hold with
// or without a live ONNX Runtime environment; without one the nil options
// handle proves the guards never dereference it before deciding:
//
//   - a negative device id is a hard error on every host — the device id is
//     a DXGI adapter ordinal and the ONNX Runtime DirectML documentation
//     declares negative values invalid. The guard precedes the platform
//     check so the rule is testable on the non-windows CI legs;
//   - every non-windows host rejects the provider outright, naming both the
//     constraint and the running GOOS (the loud-failure invariant of
//     ADR-045: a portable config fails where it cannot be honored).
func TestAppendDirectMLProvider_Guards(t *testing.T) {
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

	err := appendDirectMLProvider(opts, -1)
	if err == nil {
		t.Fatal("appendDirectMLProvider(opts, -1) error = nil, want a hard error")
	}
	if !strings.Contains(err.Error(), "device_id") {
		t.Errorf("appendDirectMLProvider(-1) error = %v, want the negative-device rule", err)
	}

	if runtime.GOOS != "windows" {
		err := appendDirectMLProvider(opts, 0)
		if err == nil {
			t.Fatal("appendDirectMLProvider(opts, 0) error = nil off windows, want a hard error")
		}
		if !strings.Contains(err.Error(), "windows") || !strings.Contains(err.Error(), runtime.GOOS) {
			t.Errorf("appendDirectMLProvider error = %v, want the platform constraint naming windows and %s", err, runtime.GOOS)
		}
		return
	}

	// Windows leg: the valid request reaches ORT, whose outcome depends on
	// the library flavor — a DML-capable build appends the provider, a
	// CPU-only build fails closed through GetExecutionProviderApi("DML").
	// Probe the flavor with an independent options object and pin the
	// consistency: the append path and the raw probe must agree.
	if opts == nil {
		t.Skip("ONNX Runtime environment not initialized on this windows leg; the pre-ORT guards above are the testable surface")
	}
	probe, err := ort.NewSessionOptions()
	if err != nil {
		t.Fatalf("NewSessionOptions(probe): %v", err)
	}
	defer func() { _ = probe.Destroy() }()
	libHasDML := probe.AppendExecutionProviderDirectML(0) == nil

	err = appendDirectMLProvider(opts, 0)
	if libHasDML && err != nil {
		t.Errorf("appendDirectMLProvider(opts, 0) error = %v, want nil (the library carries the DML EP)", err)
	}
	if !libHasDML && err == nil {
		t.Error("appendDirectMLProvider(opts, 0) error = nil, want the fail-closed error (the library probe found no DML EP)")
	}
}

// TestAdvanceAutoLadderSession_WindowsRungDegradesToCPU pins the graceful
// "auto" contract on the windows ladder shape: with DirectML as the only
// rung (providerLadder("windows")) and a rung that fails at the options
// stage — the CPU-only ONNX Runtime library, the dominant windows
// installation — the session-stage walk must record the verbatim reason,
// warn, install nothing, and hand the terminal CPU fallback back to the
// caller. Synthetic rungs over fake callbacks, modeled on
// TestAdvanceAutoLadderSession (no ONNX Runtime involved).
func TestAdvanceAutoLadderSession_WindowsRungDegradesToCPU(t *testing.T) {
	t.Parallel()

	windowsLadder := providerLadder("windows")
	if len(windowsLadder) != 1 || windowsLadder[0] != ExecutionProviderDirectML {
		t.Fatalf("providerLadder(windows) = %v, want [%s]", windowsLadder, ExecutionProviderDirectML)
	}

	var didInstall, reasons []string
	buildOpts := func(rung string) (*ort.SessionOptions, error) {
		if rung == ExecutionProviderDirectML {
			return nil, fmt.Errorf("%s: appending DirectML execution provider: Your platform or onnxruntime library does not support DirectML", rung)
		}
		return &ort.SessionOptions{}, nil
	}
	install := func(rung string, _ *ort.SessionOptions) {
		didInstall = append(didInstall, rung)
	}
	createSess := func() (*onnxSession, error) {
		return &onnxSession{}, nil
	}
	var warnings int
	warn := func(msg, provider, cause string) {
		warnings++
		if msg != "hardware provider options failed, trying next rung" || provider != ExecutionProviderDirectML || !strings.Contains(cause, "does not support DirectML") {
			t.Errorf("unexpected fallback warning: %s (%s): %s", msg, provider, cause)
		}
	}

	sess, ok, _ := advanceAutoLadderSession(0, windowsLadder, buildOpts, install, createSess, warn, &reasons)
	if warnings != 1 {
		t.Errorf("got %d fallback warnings, want one", warnings)
	}
	if ok || sess != nil {
		t.Fatalf("advanceAutoLadderSession(windows ladder) = (%v, %v), want no session and ok=false", sess, ok)
	}
	if len(didInstall) != 0 {
		t.Errorf("installed rungs = %v, want none (options never built)", didInstall)
	}
	if len(reasons) != 1 {
		t.Fatalf("reasons = %v, want exactly the failed DirectML attempt recorded", reasons)
	}
	if !strings.Contains(reasons[0], ExecutionProviderDirectML) || !strings.Contains(reasons[0], "DirectML") {
		t.Errorf("reasons[0] = %q, want the verbatim DirectML failure reason", reasons[0])
	}
}

// TestDirectMLProvider_ExplicitRoundTrip is the DirectML counterpart of the
// CUDA/CoreML GPU tests: on a windows host whose ONNX Runtime build carries
// the DML EP (the windows/amd64 build with DirectML.dll beside
// onnxruntime.dll), an explicit "directml" request must produce a working
// embedder whose ExecutionProvider() reports "directml", and a real
// embedding round-trip must succeed with telemetry recording the inference
// stage. The latency measurement is machine-specific (per-adapter drivers
// differ) and only reported, never asserted.
//
// Env-gated (loud skip elsewhere), mirroring TestCoreMLProvider_ExplicitRoundTrip:
//
//	EMBEDDING_TEST_MODEL_PATH=/path/jina-v2-small.onnx \
//	EMBEDDING_TEST_TOKENIZER_PATH=/path/tokenizer.json \
//	EMBEDDING_TEST_LIBRARY_PATH=/path/onnxruntime.dll \
//	EMBEDDING_TEST_PROVIDER=directml \
//	go test -run TestDirectMLProvider -v ./core/vectorindex/embedding
//
// A real GPU session on Windows hardware is the deferred manual-validation
// entry of the feats-paritization roadmap (WARP is a CI attempt, recorded
// there, not a gate here).
func TestDirectMLProvider_ExplicitRoundTrip(t *testing.T) {
	if os.Getenv("EMBEDDING_TEST_PROVIDER") != ExecutionProviderDirectML {
		t.Skip("EMBEDDING_TEST_PROVIDER != directml; skipping the DirectML integration test")
	}
	if runtime.GOOS != "windows" {
		t.Skip("DirectML execution provider requires windows; GOOS=" + runtime.GOOS)
	}

	libPath := testLibraryPath(t)
	tokPath := testTokenizerPath(t)
	modelPath := testModelPath(t)

	telemetry := &Telemetry{}
	emb, err := NewEmbedder(EmbedderConfig{
		ModelPath:         modelPath,
		TokenizerPath:     tokPath,
		LibraryPath:       libPath,
		ExecutionProvider: ExecutionProviderDirectML,
		Telemetry:         telemetry,
	})
	if err != nil {
		t.Fatalf("NewEmbedder(explicit directml) error = %v", err)
	}
	t.Cleanup(func() { closeSessionOnly(emb) })

	if got := emb.ExecutionProvider(); got != ExecutionProviderDirectML {
		t.Fatalf("ExecutionProvider() = %q, want %q", got, ExecutionProviderDirectML)
	}

	vec, err := emb.EmbedQuery(context.Background(), "directml integration round trip")
	if err != nil {
		t.Fatalf("EmbedQuery() under DirectML failed: %v", err)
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

	// A multi-text call exercises the lazily created batch session under the
	// same provider: every session inherits the DirectML options (memory
	// patterns disabled, the DML EP appended).
	vecs, err := emb.EmbedDocuments(context.Background(), []string{"first document", "second document"})
	if err != nil {
		t.Fatalf("EmbedDocuments() under DirectML failed: %v", err)
	}
	if len(vecs) != 2 {
		t.Fatalf("EmbedDocuments() count = %d, want 2", len(vecs))
	}

	snap := telemetry.Snapshot()
	inference := snap.Stages[StageONNXInference]
	if inference.Calls == 0 {
		t.Fatal("telemetry recorded no ONNX inference calls; the round trip did not run through the session")
	}
	avg := float64(inference.Duration) / float64(time.Millisecond) / float64(inference.Calls)
	t.Logf("DirectML inference telemetry: %d calls, %.1f ms/call", inference.Calls, avg)
}

// TestDirectMLProvider_AutoLadderResolvesDirectML pins the windows auto
// ladder end to end: "auto" on windows attempts the DirectML rung first —
// the only rung the platform carries — and on a library that carries the
// DML EP it must win, with no CPU fallback and no degraded WARN. Env-gated
// like the explicit test.
func TestDirectMLProvider_AutoLadderResolvesDirectML(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("the windows auto ladder carries DirectML only; skipping on " + runtime.GOOS)
	}
	if os.Getenv("EMBEDDING_TEST_PROVIDER") != ExecutionProviderDirectML {
		t.Skip("EMBEDDING_TEST_PROVIDER != directml; skipping the DirectML integration test")
	}
	libPath := testLibraryPath(t)
	tokPath := testTokenizerPath(t)
	modelPath := testModelPath(t)

	logs := newProviderLogs()
	emb, err := NewEmbedder(EmbedderConfig{
		ModelPath:         modelPath,
		TokenizerPath:     tokPath,
		LibraryPath:       libPath,
		ExecutionProvider: ExecutionProviderAuto,
		Logger:            logs.logger(),
	})
	if err != nil {
		t.Fatalf("auto on windows: NewEmbedder() error = %v", err)
	}
	t.Cleanup(func() { closeSessionOnly(emb) })

	if got := emb.ExecutionProvider(); got != ExecutionProviderDirectML {
		t.Fatalf("ExecutionProvider() = %q, want %q (the windows ladder's DirectML rung must win)", got, ExecutionProviderDirectML)
	}
	if logs.contains("falling back to CPU") {
		t.Errorf("unexpected CPU-fallback WARN in logs:\n%s", logs.buf.String())
	}
	if _, err := emb.EmbedQuery(context.Background(), "auto resolves to directml"); err != nil {
		t.Fatalf("EmbedQuery() error = %v", err)
	}
}
