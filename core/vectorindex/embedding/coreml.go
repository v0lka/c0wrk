package embedding

import (
	"fmt"
	"runtime"

	ort "github.com/yalue/onnxruntime_go"
)

// appendCoreMLProvider configures and appends the CoreML execution provider
// to opts, mirroring appendCUDAProvider's role for the compiled-in darwin
// provider (the OpenVINO counterpart, appendOpenVINOProvider, additionally
// registers a plugin library — CoreML needs none: the EP is compiled into
// the stock macOS ONNX Runtime build, evidence probe
// TestCoreMLProbe_StockDarwinLibraryHasCoreML).
//
// Platform rule: CoreML is Apple-only, so an explicit request on any other
// GOOS is a hard error naming the constraint — the same loud-failure
// invariant as an explicit cuda/openvino request on hardware that cannot
// honor it (ADR-045). The check runs before any ORT call so the error is
// deterministic and does not depend on what the local library happens to
// carry. A portable configuration is therefore loadable everywhere and
// enforced at embedder-creation time, never at config validation.
//
// Device rule: CoreML exposes no device selection through the onnxruntime_go
// surface — the EP dispatches the graph across the ANE, GPU and CPU compute
// units per its own policy — so a non-zero deviceID is a hard error, not a
// silently ignored knob (the same rule as OpenVINO's device_id=0-only
// surface). 0 means "CoreML decides".
//
// Options: the empty map keeps the runtime's defaults — in particular
// MLComputeUnits=ALL, which lets CoreML place work on the ANE where
// available. A concrete compute-unit pin is added only when a measured need
// appears.
//
// On failure opts is left untouched for the caller to destroy.
func appendCoreMLProvider(opts *ort.SessionOptions, deviceID int) error {
	if runtime.GOOS != "darwin" {
		return fmt.Errorf("CoreML execution provider is only available on darwin (Apple Silicon), not %s", runtime.GOOS)
	}
	if deviceID != 0 {
		return fmt.Errorf("CoreML execution provider does not support device_id=%d: the onnxruntime_go wrapper exposes no device selection for CoreML; omit device_id (0 lets CoreML pick its compute unit itself)", deviceID)
	}
	if err := opts.AppendExecutionProviderCoreMLV2(map[string]string{}); err != nil {
		return fmt.Errorf("appending CoreML execution provider: %w", err)
	}
	return nil
}
