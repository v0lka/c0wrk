package embedding

import "runtime"

// coremlFallbackDeviceName is the informational device name used when the
// platform cannot report a model identifier. CoreML dispatches the graph
// across the ANE/GPU/CPU compute units per its own policy, and the wrapper
// surface exposes no device metadata, so the name is informative only — the
// picker entry stays present and correct (provider "coreml", ordinal 0)
// either way.
const coremlFallbackDeviceName = "Apple Neural Engine"

// coremlDeviceName resolves the informational name of the macOS CoreML
// device. The default implementation reports nothing (the caller falls back
// to coremlFallbackDeviceName); the darwin build overrides it
// (gpu_list_coreml_darwin.go) with the sysctl "hw.model" model identifier.
// It is a package-var seam (the P3 pattern of desktop/diagnostics_signal.go):
// the var itself is referenced from untagged code on every OS, so the
// windows/linux lint legs see it live, while the override — and the
// x/sys/unix dependency it compiles in — exists only on darwin.
var coremlDeviceName = func() string { return "" }

// coremlGPUDevice is the pure decision core of the macOS enumeration source:
// on darwin CoreML is reachable on every Apple Silicon machine (the EP ships
// inside the stock ONNX Runtime build — the T0.1 spike verdict recorded in
// specs/domains/updates.md), so the source contributes exactly one entry and
// there is nothing to probe. CoreML exposes no device selection, so the
// ordinal is 0 ("CoreML decides"); the name is informational only. Any other
// GOOS contributes no devices and no error — the absent-source semantics of
// ListGPUDevices ("no GPUs from that vendor", not a failure).
func coremlGPUDevice(goos, name string) *GPUDevice {
	if goos != "darwin" {
		return nil
	}
	display := name
	if display == "" {
		display = coremlFallbackDeviceName
	}
	return &GPUDevice{
		Index:    0,
		Name:     display,
		Provider: ExecutionProviderCoreML,
	}
}

// listCoreMLGPUDevices enumerates the macOS CoreML device, following the
// result semantics documented on ListGPUDevices: the source never fails and
// never blocks — there is no external probe behind it, the entry is derived
// from the platform itself.
func listCoreMLGPUDevices() []GPUDevice {
	device := coremlGPUDevice(runtime.GOOS, coremlDeviceName())
	if device == nil {
		return nil
	}
	return []GPUDevice{*device}
}
