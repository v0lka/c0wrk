package embedding

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
	"strings"

	"github.com/v0lka/fl1nt/sysproc"
)

// directMLProbeCommand is the PowerShell statement the Windows DirectML
// enumeration source runs: one line per display adapter, DeviceID and the
// informational name joined by a literal tab ([char]9 — emitted this way so
// the statement itself stays free of quoting-sensitive characters: no
// embedded double quotes for the Windows argv layer, no backtick escapes,
// and a tab is a separator WMI device names never carry). The leading
// OutputEncoding assignment makes redirected stdout UTF-8 — PowerShell 5.1
// otherwise writes its default ANSI codepage, mangling non-ASCII adapter
// names. The name prefers
// the CIM Name property and falls back to Caption when Name is empty — both
// describe the same adapter, and a blank name helps nobody.
const directMLProbeCommand = `[Console]::OutputEncoding = [System.Text.Encoding]::UTF8; ` +
	`Get-CimInstance Win32_VideoController | ` +
	`ForEach-Object { $n = $_.Name; if (-not $n) { $n = $_.Caption }; ` +
	`'{0}{1}{2}' -f $_.DeviceID, [char]9, $n }`

// listDirectMLGPUDevices enumerates the display adapters DirectML can drive
// through an external PowerShell probe of Win32_VideoController, following
// the result semantics documented on ListGPUDevices:
//   - powershell not found in PATH → (nil, nil). Absence of the tooling
//     means "no adapters to offer", not a failure.
//   - powershell found but the invocation fails (broken WMI service,
//     non-zero exit, timeout) → (nil, err). The tool exists yet could not
//     answer.
//   - Otherwise one entry per reported adapter, each carrying a best-effort
//     ordinal and an informational name.
//
// PowerShell is the enumeration vehicle because the in-process alternative
// — asking the running DirectML EP which adapters exist — has no accessor on
// the onnxruntime_go surface, and IDXGIFactory enumeration would drag a COM
// dependency into the embedding package; a settings picker must stay a
// side-effect-free external probe. The trade-off is the documented WMI
// caveat: the Win32_VideoController ordinal (DeviceID "VideoController<n>")
// is not guaranteed to equal the DXGI adapter ordinal the DML device_id
// addresses (the order IDXGIFactory::EnumAdapters walks the adapters in). On
// single-adapter machines — the overwhelming majority — the two coincide;
// the multi-adapter discrepancy is a deferred manual-validation entry of the
// feats-paritization roadmap, not a silent correctness claim.
func listDirectMLGPUDevices(ctx context.Context) ([]GPUDevice, error) {
	bin, ok := powershellPath()
	if !ok {
		return nil, nil
	}

	ctx, cancel := context.WithTimeout(ctx, gpuProbeTimeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, "-NoProfile", "-NonInteractive", "-Command", directMLProbeCommand)
	// Suppress the console window a GUI-subsystem host would allocate for the
	// child probe process (CREATE_NO_WINDOW on Windows; no-op elsewhere).
	sysproc.HideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("querying Win32_VideoController GPU list: %w", err)
	}

	return parseDirectMLGPUDevices(string(out)), nil
}

// powershellPath resolves the Windows PowerShell executable in PATH,
// mirroring nvidiaSmiPath and vulkanInfoPath: the boolean is false whenever
// the binary is unavailable for any reason, which callers translate into
// "no DirectML GPUs" rather than an error. Windows PowerShell
// (powershell.exe, 5.1) ships with every supported Windows install, so the
// absent-tool path is the exception, not the rule.
func powershellPath() (string, bool) {
	bin, err := exec.LookPath("powershell")
	if err != nil {
		return "", false
	}
	return bin, true
}

// parseDirectMLGPUDevices extracts the adapters from the tab-separated
// "DeviceID<tab>Name" lines the DirectML probe emits — normally one line per
// adapter as "VideoController0<tab>NVIDIA GeForce RTX 4070".
//
// The parser is deliberately forgiving, following parseGPUDevices and
// parseIntelVulkanDevices: PowerShell may trail a warning banner before the
// rows, Windows emits \r\n line endings, and blank lines appear around the
// output. Rules, in order: a line must contain the tab separator at all — a
// valid row always carries both fields, so prose without a tab is dropped;
// take everything before the tab as the DeviceID field and the remainder as
// the name (trimmed; a name may itself contain commas and spaces, which stay
// verbatim); a row with an empty DeviceID AND an empty
// name is dropped, anything else is kept in order.
//
// The ordinal is best-effort: a DeviceID of the documented
// "VideoController<n>" shape contributes n, and a row whose DeviceID does
// not carry the ordinal falls back to its encounter position (0-based),
// keeping the entry present for the picker instead of dropping hardware the
// probe did see. Every parsed device is tagged with the DirectML provider.
func parseDirectMLGPUDevices(out string) []GPUDevice {
	lines := strings.Split(out, "\n")
	devices := make([]GPUDevice, 0, len(lines))
	for _, line := range lines {
		line = strings.TrimRight(line, "\r")
		id, name, found := strings.Cut(line, "\t")
		if !found {
			continue
		}
		name = strings.TrimSpace(name)
		if id == "" && name == "" {
			continue
		}
		ordinal, ok := parseVideoControllerOrdinal(id)
		if !ok {
			ordinal = len(devices)
		}
		devices = append(devices, GPUDevice{
			Index:    ordinal,
			Name:     name,
			Provider: ExecutionProviderDirectML,
		})
	}
	return devices
}

// parseVideoControllerOrdinal extracts the adapter ordinal from the
// Win32_VideoController DeviceID: exactly "VideoController" followed by one
// or more decimal digits, nothing else. The boolean is false for every other
// shape (the PCI-shaped PNP id, prose, an empty field), which callers
// translate into their documented best-effort fallback.
func parseVideoControllerOrdinal(deviceID string) (int, bool) {
	digits, ok := strings.CutPrefix(deviceID, "VideoController")
	if !ok || digits == "" {
		return 0, false
	}
	ordinal, err := strconv.Atoi(digits)
	if err != nil || ordinal < 0 {
		return 0, false
	}
	return ordinal, true
}
