package embedding

import (
	"context"
	"runtime"
	"testing"
)

// withDarwinCoreML extends an expected device list with the CoreML entry the
// real macOS source contributes to every ListGPUDevices merge on darwin. The
// expected name resolves through the same seam the production path reads
// (coremlDeviceName), so the comparison stays deterministic across machines.
func withDarwinCoreML(devices []GPUDevice) []GPUDevice {
	if runtime.GOOS != "darwin" {
		return devices
	}
	return append(devices, *coremlGPUDevice("darwin", coremlDeviceName()))
}

// TestCoreMLGPUDevice pins the pure decision core of the macOS enumeration
// source: darwin contributes exactly one entry (ordinal 0 — CoreML exposes no
// device selection — provider "coreml", a non-empty informational name);
// every other GOOS contributes nothing and no error, the absent-source
// semantics of ListGPUDevices.
func TestCoreMLGPUDevice(t *testing.T) {
	t.Parallel()

	device := coremlGPUDevice("darwin", "Mac16,7")
	if device == nil {
		t.Fatal("coremlGPUDevice(darwin, \"Mac16,7\") = nil, want the macOS entry")
	}
	if device.Index != 0 {
		t.Errorf("Index = %d, want 0 (CoreML has no device selection)", device.Index)
	}
	if device.Provider != ExecutionProviderCoreML {
		t.Errorf("Provider = %q, want %q", device.Provider, ExecutionProviderCoreML)
	}
	if device.Name != "Mac16,7" {
		t.Errorf("Name = %q, want the informational name passed in", device.Name)
	}

	fallback := coremlGPUDevice("darwin", "")
	if fallback == nil {
		t.Fatal("coremlGPUDevice(darwin, \"\") = nil, want the macOS entry with the fallback name")
	}
	if fallback.Name != coremlFallbackDeviceName {
		t.Errorf("Name = %q, want the %q fallback", fallback.Name, coremlFallbackDeviceName)
	}

	for _, goos := range []string{"linux", "windows", "js"} {
		if got := coremlGPUDevice(goos, "ignored"); got != nil {
			t.Errorf("coremlGPUDevice(%q) = %+v, want nil (CoreML is darwin-only)", goos, got)
		}
	}
}

// TestListCoreMLGPUDevices pins the real source over the runtime GOOS: the
// result mirrors coremlGPUDevice for the host's own platform, never errors
// and never blocks (no external probe behind the source).
func TestListCoreMLGPUDevices(t *testing.T) {
	t.Parallel()

	devices := listCoreMLGPUDevices()
	if runtime.GOOS != "darwin" {
		if len(devices) != 0 {
			t.Errorf("listCoreMLGPUDevices() on %s = %v, want empty", runtime.GOOS, devices)
		}
		return
	}
	if len(devices) != 1 {
		t.Fatalf("listCoreMLGPUDevices() on darwin = %v, want exactly one entry", devices)
	}
	if devices[0].Provider != ExecutionProviderCoreML || devices[0].Index != 0 || devices[0].Name == "" {
		t.Errorf("listCoreMLGPUDevices() entry = %+v, want provider %q, index 0 and a non-empty name", devices[0], ExecutionProviderCoreML)
	}
}

// TestListGPUDevices_CoreMLSource rides the real merge on the host platform:
// the darwin merge carries the CoreML entry beside the (tool-absent) external
// sources, and no other OS grows one.
func TestListGPUDevices_CoreMLSource(t *testing.T) {
	t.Parallel()

	devices, err := ListGPUDevices(context.Background())
	if err != nil {
		// A present-but-failing external source with no healthy one is a
		// pre-existing merge behavior unrelated to the CoreML source; the
		// platform assertion below cannot run through it. Skip loudly.
		t.Skip("ListGPUDevices() failed on an external source; skipping the merge assertion:", err)
	}

	sawCoreML := false
	for _, d := range devices {
		if d.Provider == ExecutionProviderCoreML {
			sawCoreML = true
			if d.Index != 0 || d.Name == "" {
				t.Errorf("merged CoreML entry = %+v, want index 0 and a non-empty name", d)
			}
		}
	}
	if runtime.GOOS == "darwin" && !sawCoreML {
		t.Errorf("ListGPUDevices() on darwin = %v, want the CoreML entry merged in", devices)
	}
	if runtime.GOOS != "darwin" && sawCoreML {
		t.Errorf("ListGPUDevices() on %s grew a CoreML entry, want darwin only", runtime.GOOS)
	}
}

// TestSupportedExecutionProviders pins the wire form of the frontend's
// data-driven provider selector: auto and cpu are selectable everywhere,
// followed by the hardware rungs of the per-OS ladder — darwin advertises
// CoreML, windows DirectML, linux CUDA then OpenVINO. The windows rung is
// what keeps the settings controls enabled there; a host without a usable
// DML library still offers the rung (the config is portable) and the
// embedder creation degrades it loudly.
func TestSupportedExecutionProviders(t *testing.T) {
	t.Parallel()

	tests := []struct {
		goos string
		want []string
	}{
		{"darwin", []string{ExecutionProviderAuto, ExecutionProviderCPU, ExecutionProviderCoreML}},
		{"linux", []string{ExecutionProviderAuto, ExecutionProviderCPU, ExecutionProviderCUDA, ExecutionProviderOpenVINO}},
		{"windows", []string{ExecutionProviderAuto, ExecutionProviderCPU, ExecutionProviderDirectML}},
		{"js", []string{ExecutionProviderAuto, ExecutionProviderCPU}},
	}
	for _, tc := range tests {
		got := SupportedExecutionProviders(tc.goos)
		if !equalStrings(got, tc.want) {
			t.Errorf("SupportedExecutionProviders(%q) = %v, want %v", tc.goos, got, tc.want)
		}
	}
}
