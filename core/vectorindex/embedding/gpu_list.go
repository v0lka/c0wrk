package embedding

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"runtime"
	"strconv"
	"strings"

	"github.com/v0lka/fl1nt/sysproc"
)

// GPUDevice describes one GPU reported by a driver stack, as offered to the
// vector-index device picker.
type GPUDevice struct {
	// Index is the driver-assigned ordinal of the device as used by
	// CUDA_VISIBLE_DEVICES and other ordinal-keyed tooling ("0" is the
	// primary GPU). The ordinal is only meaningful within its Provider:
	// the caller selects a (provider, index) pair, never a bare index —
	// vector_index.device_id is scoped to vector_index.execution_provider.
	Index int
	// Name is the product name as reported by the driver ("NVIDIA GeForce
	// RTX 4070", "Intel(R) Graphics (ARL)"). It is informational only.
	Name string
	// Provider names the execution provider this device belongs to:
	// ExecutionProviderCUDA for nvidia-smi-enumerated devices,
	// ExecutionProviderOpenVINO for Intel devices enumerated through
	// vulkaninfo, and ExecutionProviderDirectML for adapters enumerated
	// through the Windows Win32_VideoController probe. Selecting an Intel
	// device maps to device_id 0 — the
	// plugin-based OpenVINO surface currently exposes no per-device
	// selection (see appendOpenVINOProvider), so 0 is the only valid
	// OpenVINO device index and Intel entries always carry it.
	Provider string
}

// ListGPUDevices returns the GPUs visible on the machine across every
// enumeration source the embedding layer knows, each tagged with the
// execution provider it can be reached through:
//
//   - NVIDIA GPUs via `nvidia-smi --query-gpu=index,name --format=csv,noheader`
//     (Provider "cuda");
//   - Intel GPUs via `vulkaninfo --summary` (Provider "openvino"), filtered
//     to the Intel PCI vendor — the hardware the OpenVINO execution provider
//     runs on. The name travels verbatim from the Vulkan driver ("Intel(R)
//     Graphics (ARL)" on Mesa): vulkaninfo is an external probe under the
//     caller's control, unlike the EP metadata inside the ONNX Runtime
//     process, which registers state once per process and whose wrapper
//     surface exposes no device-name accessor;
//   - the macOS CoreML device (Provider "coreml") on darwin — derived from
//     the platform itself with no external probe: the EP ships inside the
//     stock ONNX Runtime build (the T0.1 verdict in specs/domains/updates.md),
//     CoreML exposes no device selection (ordinal 0, "CoreML decides"), and
//     the name is informational (the hw.model sysctl identifier, falling
//     back to "Apple Neural Engine");
//   - Windows display adapters via an external PowerShell probe of
//     Win32_VideoController (Provider "directml"), one entry per adapter
//     with a best-effort ordinal from the DeviceID ("VideoController<n>") —
//     the documented WMI caveat (the CIM ordinal is not guaranteed to equal
//     the DXGI adapter ordinal the DML device_id addresses) rides along; on
//     single-adapter machines the two coincide.
//
// A source runs only where its provider is selectable on the running OS — a
// member of providerLadder(runtime.GOOS): the nvidia-smi and vulkaninfo
// probes are skipped entirely on an OS whose ladder carries no CUDA/OpenVINO
// rung (darwin), so the merged device list
// can never offer a provider SupportedExecutionProviders does not and the
// two surfaces stay consistent by construction. In particular the windows
// ladder carries only DirectML: the nvidia-smi source is gated off there by
// construction, so a Windows machine's NVIDIA card is never mis-offered as
// a CUDA device.
//
// Every source runs under the same gpuProbeTimeout budget as GPUInUse, so a
// wedged driver can never stall the caller.
//
// Each source follows the GPUInUse result semantics independently:
//   - source tool not found in PATH → that source contributes no devices and
//     no error. Absence of a driver's userspace means "no GPUs from that
//     vendor", not a failure.
//   - source tool found but the invocation fails (driver down, non-zero
//     exit, timeout) → that source contributes an error and no devices.
//
// Merge semantics: devices from every source that answered are concatenated
// (NVIDIA first, then Intel, then the Windows DirectML probe, then CoreML on
// darwin). One broken driver stack
// must not hide the GPUs
// another driver still reports, so a partial answer wins: the merged list is
// returned with a nil error as long as at least one source answered. Only
// when no source produced a device AND at least one present source failed
// does the call fail, with the errors joined — the caller then sees
// "hardware present, probe failed" instead of a bare "no GPUs".
//
// Cancellation: the caller-supplied ctx governs cancellation. Every source
// derives its working context with context.WithTimeout(ctx,
// gpuProbeTimeout), so the effective deadline is min(caller deadline, 2s) —
// an earlier caller deadline always wins, while the internal cap remains the
// upper bound for callers without one. A cancelled or expired context
// surfaces as an error from the sources that were actually invoked: the
// absent-tool fast paths return their no-error empty result without
// consulting ctx.
func ListGPUDevices(ctx context.Context) ([]GPUDevice, error) {
	return listGPUDevicesForLadder(ctx, providerLadder(runtime.GOOS))
}

// listGPUDevicesForLadder is the ladder-parameterized core of ListGPUDevices:
// an enumeration source runs only when its provider is a member of ladder —
// the real per-OS auto ladder in production (providerLadder(runtime.GOOS)),
// a synthetic ladder in tests exercising the merge contract on hosts whose
// real ladder carries no probes (darwin). Gating keeps the merged device
// list and SupportedExecutionProviders consistent by construction: an
// nvidia-smi or vulkaninfo hit on an OS whose ladder carries no CUDA/OpenVINO
// rung (darwin) must not offer a device the
// provider selector cannot honor — the settings UI asserts
// devices ⊆ supported_providers and mutes its controls when no hardware
// provider is selectable. A gated-off source contributes no devices and no
// error — the absent-source semantics documented on ListGPUDevices.
func listGPUDevicesForLadder(ctx context.Context, ladder []string) ([]GPUDevice, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	selectable := make(map[string]bool, len(ladder))
	for _, p := range ladder {
		selectable[p] = true
	}

	var (
		merged   = make([]GPUDevice, 0, 4)
		failures []error
	)

	if selectable[ExecutionProviderCUDA] {
		nvidia, nvidiaErr := listNvidiaGPUDevices(ctx)
		merged = append(merged, nvidia...)
		if nvidiaErr != nil {
			failures = append(failures, nvidiaErr)
		}
	}

	if selectable[ExecutionProviderOpenVINO] {
		intel, intelErr := listIntelGPUDevices(ctx)
		merged = append(merged, intel...)
		if intelErr != nil {
			failures = append(failures, intelErr)
		}
	}

	// Windows DirectML source: the ladder gate is what keeps it off every
	// non-windows OS (their ladders carry no directml rung) and, on windows,
	// what keeps the nvidia-smi/vulkaninfo sources off (their providers are
	// not windows rungs — see the listGPUDevicesForLadder doc).
	if selectable[ExecutionProviderDirectML] {
		dml, dmlErr := listDirectMLGPUDevices(ctx)
		merged = append(merged, dml...)
		if dmlErr != nil {
			failures = append(failures, dmlErr)
		}
	}

	// macOS CoreML source: contributes the darwin-only entry, never an
	// error and never a block (no external probe behind it).
	merged = append(merged, listCoreMLGPUDevices()...)

	if len(merged) == 0 {
		// No source answered with a device: "no GPUs" stays the nil slice
		// (the documented absent-tools shape) when nothing failed, and the
		// joined "hardware present, probe failed" error otherwise.
		if len(failures) > 0 {
			return nil, errors.Join(failures...)
		}
		return nil, nil
	}
	return merged, nil
}

// listNvidiaGPUDevices enumerates the NVIDIA GPUs through nvidia-smi,
// following the result semantics documented on ListGPUDevices.
func listNvidiaGPUDevices(ctx context.Context) ([]GPUDevice, error) {
	bin, ok := nvidiaSmiPath()
	if !ok {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, gpuProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin,
		"--query-gpu=index,name", "--format=csv,noheader")
	// Suppress the console window a GUI-subsystem host would allocate for the
	// child probe process (CREATE_NO_WINDOW on Windows; no-op elsewhere).
	sysproc.HideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("querying nvidia-smi GPU list: %w", err)
	}

	return parseGPUDevices(string(out)), nil
}

// parseGPUDevices extracts (index, name) pairs from the stdout of
// `nvidia-smi --query-gpu=index,name --format=csv,noheader` — normally one
// device per line as "0, NVIDIA GeForce RTX 4070".
//
// The parser is deliberately forgiving, following parseComputeAppPIDs:
// nvidia-smi substitutes placeholder prose for values in several states
// ("No running processes found", "[N/A]", "[Not Supported]"), Windows
// drivers emit \r\n line endings, and blank lines appear around the output.
// Rules, in order: a line must contain the comma separator at all — a valid
// device line always carries both fields, so a bare number or prose without
// a comma is malformed and dropped; take everything up to the first comma as
// the index field and the remainder as the name (GPU product names may
// themselves contain commas), trim whitespace from both, keep the line only
// when the index parses as a non-negative decimal integer. Everything else
// — empty lines, prose, hex, negatives — is dropped, so garbage output
// degrades to "no GPUs" instead of an error. GPU index 0 is the primary
// device and is valid, unlike a PID of 0. Every parsed device is tagged
// with the CUDA provider.
func parseGPUDevices(out string) []GPUDevice {
	lines := strings.Split(out, "\n")
	devices := make([]GPUDevice, 0, len(lines))
	for _, line := range lines {
		indexField, nameField, found := strings.Cut(line, ",")
		if !found {
			continue
		}
		index, err := strconv.Atoi(strings.TrimSpace(indexField))
		if err != nil || index < 0 {
			continue
		}
		devices = append(devices, GPUDevice{
			Index:    index,
			Name:     strings.TrimSpace(nameField),
			Provider: ExecutionProviderCUDA,
		})
	}
	return devices
}

// SupportedExecutionProviders reports the execution providers selectable on
// the given OS, in display order: "auto", "cpu", then the hardware rungs the
// per-OS auto ladder carries (providerLadder). This is the wire form of the
// frontend's data-driven provider selector — the settings UI renders its
// options from this list instead of a host check (P4), so a host whose
// ladder carries no hardware rungs offers
// only auto/cpu and keeps the provider/device controls muted, while darwin,
// windows and linux advertise their hardware rungs from the same data.
func SupportedExecutionProviders(goos string) []string {
	ladder := providerLadder(goos)
	providers := make([]string, 0, 2+len(ladder))
	providers = append(providers, ExecutionProviderAuto, ExecutionProviderCPU)
	return append(providers, ladder...)
}
