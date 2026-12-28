package embedding

import (
	"math"
	"os"
	"runtime"
	"strings"
	"testing"

	ort "github.com/yalue/onnxruntime_go"
)

// coremlProbeSkipReason reports why the CoreML probe cannot run on the given
// host, or "" when it can. Split out so the darwin/env gates and their skip
// reasons are unit-testable on any host.
func coremlProbeSkipReason(goos, libraryPath string) string {
	if goos != "darwin" {
		return "CoreML execution provider probe requires darwin (CoreML is Apple-only); GOOS=" + goos
	}
	if libraryPath == "" {
		return "EMBEDDING_TEST_LIBRARY_PATH not set; skipping CoreML execution provider probe (point it at the darwin libonnxruntime.dylib)"
	}
	return ""
}

func TestCoreMLProbe_SkipReason(t *testing.T) {
	tests := []struct {
		name        string
		goos        string
		libraryPath string
		wantEmpty   bool
		wantContain string
	}{
		{name: "non-darwin skips with platform reason", goos: "linux", wantContain: "requires darwin"},
		{name: "windows skips with platform reason", goos: "windows", libraryPath: "/lib.dll", wantContain: "requires darwin"},
		{name: "darwin without library skips with env reason", goos: "darwin", wantContain: "EMBEDDING_TEST_LIBRARY_PATH not set"},
		{name: "darwin with library runs", goos: "darwin", libraryPath: "/tmp/libonnxruntime.dylib", wantEmpty: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := coremlProbeSkipReason(tt.goos, tt.libraryPath)
			if tt.wantEmpty {
				if got != "" {
					t.Errorf("coremlProbeSkipReason(%q, %q) = %q, want empty (probe should run)", tt.goos, tt.libraryPath, got)
				}
				return
			}
			if got == "" {
				t.Fatalf("coremlProbeSkipReason(%q, %q) = empty, want a skip reason containing %q", tt.goos, tt.libraryPath, tt.wantContain)
			}
			if !strings.Contains(got, tt.wantContain) {
				t.Errorf("coremlProbeSkipReason(%q, %q) = %q, want it to contain %q", tt.goos, tt.libraryPath, got, tt.wantContain)
			}
		})
	}
}

// TestCoreMLProbe_StockDarwinLibraryHasCoreML proves the pinned macOS ONNX
// Runtime archive (onnxruntime-osx-arm64-1.28.1, fetched by `make fetch-onnx`)
// carries the CoreML execution provider: AppendExecutionProviderCoreMLV2
// succeeds, a session on a mini Identity model is created and runs. This is the
// evidence for the "no coreml flavor" decision recorded in
// core/updater/flavor.go and specs/domains/updates.md.
//
// Env-gated integration test with no build tag: on every host that is not
// macOS, or without EMBEDDING_TEST_LIBRARY_PATH, it skips loudly with the
// reason. On a dev Mac run (relative asset paths resolve against the module
// root, so this works from any directory):
//
//	EMBEDDING_TEST_LIBRARY_PATH=.cache/libonnxruntime.dylib \
//	  go test ./core/vectorindex/embedding -run TestCoreMLProbe -v
func TestCoreMLProbe_StockDarwinLibraryHasCoreML(t *testing.T) {
	libPath := os.Getenv("EMBEDDING_TEST_LIBRARY_PATH")
	if reason := coremlProbeSkipReason(runtime.GOOS, libPath); reason != "" {
		t.Skip(reason)
	}
	// TestMain initializes the shared ONNX Runtime environment when the path is
	// set; a live env is a precondition for the rest of the probe.
	if !ort.IsInitialized() {
		t.Fatalf("ONNX Runtime environment is not initialized even though EMBEDDING_TEST_LIBRARY_PATH=%q is set; the shared library failed to load", libPath)
	}

	opts, err := ort.NewSessionOptions()
	if err != nil {
		t.Fatalf("NewSessionOptions: %v", err)
	}
	defer func() {
		if err := opts.Destroy(); err != nil {
			t.Errorf("destroying session options: %v", err)
		}
	}()

	if err := opts.AppendExecutionProviderCoreMLV2(map[string]string{}); err != nil {
		t.Fatalf("AppendExecutionProviderCoreMLV2 failed for %q: the library does not carry the CoreML execution provider: %v", libPath, err)
	}

	const dim = 2
	inputData := []float32{1.5, -2.25}

	inputTensor, err := ort.NewTensor(ort.NewShape(dim), inputData)
	if err != nil {
		t.Fatalf("creating input tensor: %v", err)
	}
	defer func() {
		if err := inputTensor.Destroy(); err != nil {
			t.Errorf("destroying input tensor: %v", err)
		}
	}()

	outputTensor, err := ort.NewEmptyTensor[float32](ort.NewShape(dim))
	if err != nil {
		t.Fatalf("creating output tensor: %v", err)
	}
	defer func() {
		if err := outputTensor.Destroy(); err != nil {
			t.Errorf("destroying output tensor: %v", err)
		}
	}()

	session, err := ort.NewAdvancedSessionWithONNXData(
		miniIdentityModel(),
		[]string{"x"},
		[]string{"y"},
		[]ort.Value{inputTensor},
		[]ort.Value{outputTensor},
		opts,
	)
	if err != nil {
		t.Fatalf("creating session with the CoreML execution provider on the mini Identity model: %v", err)
	}
	defer func() {
		if err := session.Destroy(); err != nil {
			t.Errorf("destroying session: %v", err)
		}
	}()

	if err := session.Run(); err != nil {
		t.Fatalf("running session with the CoreML execution provider: %v", err)
	}

	got := outputTensor.GetData()
	if len(got) != dim {
		t.Fatalf("output length = %d, want %d", len(got), dim)
	}
	for i, want := range inputData {
		if math.Abs(float64(got[i]-want)) > 1e-6 {
			t.Errorf("output[%d] = %v, want %v (Identity must echo the input)", i, got[i], want)
		}
	}
}

// miniIdentityModel returns a minimal ONNX ModelProto in protobuf wire format:
// one Identity node (y = x) over a float32 tensor of shape [2], opset 13,
// ir_version 7. Hand-encoded because the module carries no generated ONNX
// protobuf types and a tiny graph is all the probe needs.
func miniIdentityModel() []byte {
	const (
		floatElemType = 1 // ONNX TensorProto.DataType FLOAT
		dimValue      = 2
		opsetVersion  = 13
		irVersion     = 7
	)

	// TypeProto { tensor_type { elem_type: FLOAT, shape { dim { dim_value: 2 } } } }
	tensorType := pbConcat(
		pbVarintField(1, floatElemType),                              // TypeProto.Tensor.elem_type
		pbBytesField(2, pbBytesField(1, pbVarintField(1, dimValue))), // TypeProto.Tensor.shape -> TensorShapeProto.dim -> Dimension.dim_value
	)
	typeProto := pbBytesField(1, tensorType) // TypeProto.tensor_type
	valueInfo := func(name string) []byte {
		return pbConcat(
			pbStringField(1, name),     // ValueInfoProto.name
			pbBytesField(2, typeProto), // ValueInfoProto.type
		)
	}

	// GraphProto { node { input: "x", output: "y", name: "identity", op_type: "Identity" }, ... }
	node := pbConcat(
		pbStringField(1, "x"),        // NodeProto.input
		pbStringField(2, "y"),        // NodeProto.output
		pbStringField(3, "identity"), // NodeProto.name
		pbStringField(4, "Identity"), // NodeProto.op_type
	)
	graph := pbConcat(
		pbBytesField(1, node),             // GraphProto.node
		pbStringField(2, "mini_identity"), // GraphProto.name
		pbBytesField(11, valueInfo("x")),  // GraphProto.input
		pbBytesField(12, valueInfo("y")),  // GraphProto.output
	)

	// OperatorSetIdProto { version: 13 } — empty domain is the default opset.
	opsetImport := pbVarintField(2, opsetVersion)

	return pbConcat(
		pbVarintField(1, irVersion),  // ModelProto.ir_version
		pbBytesField(7, graph),       // ModelProto.graph
		pbBytesField(8, opsetImport), // ModelProto.opset_import
	)
}

// Minimal protobuf wire-format encoders for the ONNX fields the mini model sets:
// varint (wire type 0) and length-delimited (wire type 2) only.

func pbVarintField(field int, value uint64) []byte {
	return append(pbKey(field, 0), pbVarint(value)...)
}

func pbStringField(field int, value string) []byte {
	return pbBytesField(field, []byte(value))
}

func pbBytesField(field int, value []byte) []byte {
	out := pbKey(field, 2)
	out = append(out, pbVarint(uint64(len(value)))...)
	return append(out, value...)
}

func pbKey(field, wireType int) []byte {
	return pbVarint(uint64(field)<<3 | uint64(wireType))
}

func pbVarint(value uint64) []byte {
	var out []byte
	for value >= 0x80 {
		out = append(out, byte(value&0x7f)|0x80)
		value >>= 7
	}
	return append(out, byte(value))
}

func pbConcat(parts ...[]byte) []byte {
	total := 0
	for _, part := range parts {
		total += len(part)
	}
	out := make([]byte, 0, total)
	for _, part := range parts {
		out = append(out, part...)
	}
	return out
}
