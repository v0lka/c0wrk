package updater

import (
	"os"
	"path/filepath"
	"runtime"
)

// Flavor identifies which ONNX Runtime packaging an installation carries:
// CPU by default or an opt-in GPU flavor (CUDA 13, OpenVINO on linux/amd64;
// DirectML on windows/amd64). The flavor lives in the install tree's marker
// libraries, not the binary (byte-identical across flavors); the updater
// reads it to pick the same-flavor update payload. See
// specs/decisions/046-cuda-release-artifact.md and
// specs/decisions/089-openvino-embedding-flavor.md.
type Flavor string

const (
	// FlavorCPU is the default: ONNX Runtime CPU provider only, no GPU
	// libraries in the install tree.
	FlavorCPU Flavor = "cpu"

	// FlavorCUDA13 is the opt-in NVIDIA flavor (ADR-045/ADR-046): a CUDA-13
	// ONNX Runtime with the provider library beside the binary. One CUDA
	// major is pinned deliberately; a cuda12 flavor is explicitly unsupported.
	FlavorCUDA13 Flavor = "cuda13"

	// FlavorOpenVINO is the opt-in Intel flavor (ADR-089): the stock CPU
	// ONNX Runtime plus the additive OpenVINO provider plugin stack beside
	// the binary. The main library is not replaced, so the flavor coexists
	// with the CPU version stamps but stays mutually exclusive with CUDA
	// (the Makefile fetch targets refuse to mix them).
	FlavorOpenVINO Flavor = "openvino"

	// FlavorDirectML is the opt-in Windows flavor: an ONNX Runtime build
	// with the DirectML execution provider compiled into onnxruntime.dll
	// itself — there is no separate provider plugin library, so the main
	// library is replaced and Microsoft's DirectML.dll beside the binary is
	// the flavor's install-time marker.
	FlavorDirectML Flavor = "directml"
)

// cudaProviderLibrary marks a CUDA-flavored tree by its presence beside the
// executable (ONNX_GPU_CUDA_LIB in the Makefile's fetch-onnx-gpu target; the
// library ONNX Runtime dlopens for the CUDA execution provider).
const cudaProviderLibrary = "libonnxruntime_providers_cuda.so"

// openvinoPluginLibrary marks an OpenVINO-flavored tree by its presence
// beside the executable (ONNX_OV_PLUGIN_LIB in the Makefile's
// fetch-onnx-openvino target; registered at run time via
// RegisterExecutionProviderLibrary).
const openvinoPluginLibrary = "libonnxruntime_providers_openvino_plugin.so"

// directmlMarkerLibrary marks a DirectML-flavored Windows tree by its
// presence beside the executable. The DirectML build bakes its execution
// provider into onnxruntime.dll (no provider plugin to dlopen), so the
// shipped DirectML.dll is the only install-time signal of the flavor.
const directmlMarkerLibrary = "DirectML.dll"

// CurrentFlavor determines the running installation's flavor from the
// install tree beside the executable (ADR-046: the flavor is read at check
// time, never persisted). Flavors are per-platform: linux/amd64 probes the
// CUDA/OpenVINO marker libraries, windows/amd64 probes DirectML.dll. With
// both linux markers present (unreachable via the Makefile's mutual
// exclusion) CUDA wins deterministically. Everything else — other platforms,
// a CPU tree, any error resolving or stat-ing the executable path — is
// fail-closed FlavorCPU: a wrong guess must degrade to the safe default,
// never break the update flow.
//
// macOS has no separate flavor: the stock darwin/arm64 archive
// (onnxruntime-osx-arm64-1.28.1, FlavorCPU) already bundles the CoreML
// execution provider, so a single macOS archive serves the matrix. Evidence:
// core/vectorindex/embedding/coreml_probe_test.go; decision:
// specs/domains/updates.md.
func CurrentFlavor() Flavor {
	exePath, err := os.Executable()
	if err != nil {
		return FlavorCPU
	}
	return flavorFor(runtime.GOOS, runtime.GOARCH, exePath)
}

// flavorFor is the parameterized core of CurrentFlavor, taking an explicit
// goos/goarch pair and executable path so the platform gates and library
// probes are unit-testable on any host; the lookup rule mirrors
// CurrentFlavor. Each supported platform probes only its own marker
// libraries; an unsupported platform, an empty path or a failing probe
// degrades to FlavorCPU.
func flavorFor(goos, goarch, exePath string) Flavor {
	if exePath == "" {
		return FlavorCPU
	}
	dir := filepath.Dir(exePath)
	switch {
	case goos == "linux" && goarch == "amd64":
		if _, err := os.Stat(filepath.Join(dir, cudaProviderLibrary)); err == nil {
			return FlavorCUDA13
		}
		if _, err := os.Stat(filepath.Join(dir, openvinoPluginLibrary)); err == nil {
			return FlavorOpenVINO
		}
	case goos == "windows" && goarch == "amd64":
		if _, err := os.Stat(filepath.Join(dir, directmlMarkerLibrary)); err == nil {
			return FlavorDirectML
		}
	}
	return FlavorCPU
}
