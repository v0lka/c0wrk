package embedding

import (
	"fmt"
	"runtime"

	ort "github.com/yalue/onnxruntime_go"
)

// appendDirectMLProvider configures and appends the DirectML execution
// provider to opts, mirroring appendCoreMLProvider's role for the windows
// hardware rung (the CUDA/OpenVINO counterparts additionally pin per-vendor
// driver stacks or register a plugin library — DirectML needs none of that:
// it drives any DirectX 12 adapter, NVIDIA, AMD or Intel alike, through the
// D3D12 runtime that is part of the OS itself).
//
// Platform rule: DirectML is a Windows technology, so an explicit request on
// any other GOOS is a hard error naming the constraint — the same
// loud-failure invariant as an explicit cuda/openvino/coreml request on
// hardware that cannot honor it (ADR-045). The check runs before any ORT
// call so the error is deterministic and does not depend on what the local
// library happens to carry. A portable configuration is therefore loadable
// everywhere and enforced at embedder-creation time, never at config
// validation.
//
// Device rule: deviceID is the DXGI adapter ordinal — the order
// IDXGIFactory::EnumAdapters walks the adapters in, 0 being the primary
// display GPU. A negative value is a hard error (the ONNX Runtime DirectML
// documentation declares negative device ids invalid, not a silently
// tolerated knob); the out-of-range positives are left to the runtime, which
// fails the session creation loudly when the ordinal names no adapter —
// the same fail-at-session shape as an out-of-range CUDA device id.
//
// Memory-pattern rule: the DML EP does not support the runtime's memory
// pattern optimization — the ONNX Runtime DirectML documentation requires
// disabling memory patterns for sessions that use the provider. The append
// call turns them off itself (SetMemPattern(false), which the wrapper
// exports) so a plain directml request cannot produce options the DML EP
// rejects at session creation.
//
// Library rule: the wrapper resolves OrtGetExecutionProviderApi("DML")
// inside the append call, so a CPU-only ONNX Runtime library fails closed
// right there — the same loud-failure invariant as an explicit cuda request
// against a CPU-only build. The DML-capable windows/amd64 build ships
// DirectML.dll beside onnxruntime.dll.
//
// On failure opts is left untouched for the caller to destroy.
func appendDirectMLProvider(opts *ort.SessionOptions, deviceID int) error {
	if deviceID < 0 {
		return fmt.Errorf("DirectML execution provider does not support device_id=%d: the device id is a DXGI adapter ordinal and negative values are invalid per the ONNX Runtime DirectML documentation", deviceID)
	}
	if runtime.GOOS != "windows" {
		return fmt.Errorf("DirectML execution provider is only available on windows (DirectX 12 adapters), not %s", runtime.GOOS)
	}
	// The DML EP rejects the memory-pattern optimization at session creation;
	// disable it here, before the append, so the options this function hands
	// back are always DML-shape.
	if err := opts.SetMemPattern(false); err != nil {
		return fmt.Errorf("disabling memory patterns for the DirectML execution provider: %w", err)
	}
	if err := opts.AppendExecutionProviderDirectML(deviceID); err != nil {
		return fmt.Errorf("appending DirectML execution provider: %w", err)
	}
	return nil
}
