package embedding

import (
	"context"
	"runtime"
	"strings"
	"testing"
	"time"
)

// =============================================================================
// parseDirectMLGPUDevices — fixture tests (pure function, any host)
// =============================================================================

// directMLFixture is the shape the probe emits on a two-adapter Windows
// machine: one "DeviceID<tab>Name" row per display adapter.
const directMLFixture = "VideoController0\tNVIDIA GeForce RTX 4070\n" +
	"VideoController1\tAMD Radeon RX 7900 XT\n"

func TestParseDirectMLGPUDevices_TwoAdapters(t *testing.T) {
	got := parseDirectMLGPUDevices(directMLFixture)
	want := []GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 1, Name: "AMD Radeon RX 7900 XT", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(two) = %v, want %v", got, want)
	}
}

func TestParseDirectMLGPUDevices_CRLFLineEndings(t *testing.T) {
	// PowerShell redirected stdout emits \r\n on Windows; the trailing \r
	// must not end up in the name.
	out := "VideoController0\tNVIDIA GeForce RTX 4070\r\nVideoController3\tIntel(R) Arc(TM) B580\r\n"
	got := parseDirectMLGPUDevices(out)
	want := []GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 3, Name: "Intel(R) Arc(TM) B580", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(CRLF) = %v, want %v", got, want)
	}
}

func TestParseDirectMLGPUDevices_OrdinalFromDeviceID(t *testing.T) {
	// The ordinal travels from the DeviceID, not the encounter order — a
	// sparse WMI numbering (phantom adapters skipped by the WMI service) must
	// surface verbatim.
	out := "VideoController0\tIntel(R) Graphics\nVideoController3\tNVIDIA GeForce RTX 4070\n"
	got := parseDirectMLGPUDevices(out)
	want := []GPUDevice{
		{Index: 0, Name: "Intel(R) Graphics", Provider: ExecutionProviderDirectML},
		{Index: 3, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(sparse ordinals) = %v, want %v", got, want)
	}
}

func TestParseDirectMLGPUDevices_OrdinalFallbackToEncounterPosition(t *testing.T) {
	// A DeviceID outside the documented VideoController<n> shape contributes
	// no ordinal; the entry stays, indexed by its encounter position
	// (best-effort — the row is still hardware the probe saw).
	out := "PCI\\VEN_10DE&DEV_2684\tNVIDIA GeForce RTX 4070\nVideoController1\tAMD Radeon\n"
	got := parseDirectMLGPUDevices(out)
	want := []GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 1, Name: "AMD Radeon", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(fallback) = %v, want %v", got, want)
	}
}

func TestParseDirectMLGPUDevices_ProseAndGarbageDropped(t *testing.T) {
	// PowerShell warning banners, blank lines and tab-free prose carry no
	// device: everything without a tab separator is dropped.
	for _, out := range []string{
		"",
		"\n",
		"WARNING: message\n",
		"Get-CimInstance : Access denied\n",
		"\t\n", // a row with both fields empty
	} {
		if got := parseDirectMLGPUDevices(out); len(got) != 0 {
			t.Errorf("parseDirectMLGPUDevices(%q) = %v, want empty", out, got)
		}
	}
}

func TestParseDirectMLGPUDevices_GarbageMixedWithValid(t *testing.T) {
	out := "WARNING: updated module\n" +
		"VideoController0\tNVIDIA GeForce RTX 4070\n" +
		"\n" +
		"VideoController2\tNVIDIA GeForce, rev a1\n" +
		"no-separator prose\n" +
		"\t\n"
	got := parseDirectMLGPUDevices(out)
	want := []GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 2, Name: "NVIDIA GeForce, rev a1", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(garbage) = %v, want %v", got, want)
	}
}

func TestParseDirectMLGPUDevices_EmptyNameKept(t *testing.T) {
	// PowerShell substitutes the Caption when Name is empty, so a blank name
	// only arrives when both are blank on the CIM object; the entry still
	// identifies hardware (ordinal + provider), so it is kept.
	got := parseDirectMLGPUDevices("VideoController0\t\n")
	want := []GPUDevice{{Index: 0, Name: "", Provider: ExecutionProviderDirectML}}
	if !devicesEqual(got, want) {
		t.Errorf("parseDirectMLGPUDevices(blank name) = %v, want %v", got, want)
	}
}

func TestParseVideoControllerOrdinal(t *testing.T) {
	yes := map[string]int{
		"VideoController0":  0,
		"VideoController1":  1,
		"VideoController12": 12,
		"VideoController10": 10,
	}
	for id, want := range yes {
		got, ok := parseVideoControllerOrdinal(id)
		if !ok || got != want {
			t.Errorf("parseVideoControllerOrdinal(%q) = (%d, %v), want (%d, true)", id, got, ok, want)
		}
	}
	no := []string{
		"",
		"VideoController",
		"VideoControllerX",
		"VideoController1a",
		"PCI\\VEN_10DE&DEV_2684",
		"videocontroller0", // the documented CIM shape is case-sensitive
		"VideoController-1",
	}
	for _, id := range no {
		if got, ok := parseVideoControllerOrdinal(id); ok {
			t.Errorf("parseVideoControllerOrdinal(%q) = (%d, true), want false", id, got)
		}
	}
}

// =============================================================================
// listDirectMLGPUDevices — probe behavior through PATH shims
// =============================================================================

func TestListDirectMLGPUDevices_ShimmedPowerShell(t *testing.T) {
	installFakeTool(t, "powershell", "cat <<'EOF'\n"+directMLFixture+"EOF\n")
	got, err := listDirectMLGPUDevices(context.Background())
	if err != nil {
		t.Fatalf("listDirectMLGPUDevices() error = %v", err)
	}
	want := []GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 1, Name: "AMD Radeon RX 7900 XT", Provider: ExecutionProviderDirectML},
	}
	if !devicesEqual(got, want) {
		t.Errorf("listDirectMLGPUDevices() = %v, want %v", got, want)
	}
}

func TestListDirectMLGPUDevices_AbsentTool(t *testing.T) {
	t.Setenv("PATH", "")
	devices, err := listDirectMLGPUDevices(context.Background())
	if devices != nil {
		t.Errorf("listDirectMLGPUDevices() = %v without powershell, want nil", devices)
	}
	if err != nil {
		t.Errorf("listDirectMLGPUDevices() error = %v without powershell, want nil (absent tool means no GPUs, not a failure)", err)
	}
}

func TestListDirectMLGPUDevices_FailingTool(t *testing.T) {
	installFakeTool(t, "powershell", "echo 'Get-CimInstance : The WMI service is unavailable' >&2\nexit 1\n")
	devices, err := listDirectMLGPUDevices(context.Background())
	if devices != nil {
		t.Errorf("listDirectMLGPUDevices() = %v on probe failure, want nil", devices)
	}
	if err == nil {
		t.Fatal("listDirectMLGPUDevices() error = nil on probe failure, want the wrapped error")
	}
	if !strings.Contains(err.Error(), "Win32_VideoController") {
		t.Errorf("error %q does not name the failing probe", err.Error())
	}
}

// =============================================================================
// listGPUDevicesForLadder — the windows ladder shape
// =============================================================================

// windowsShapedLadder is the synthetic single-rung ladder the merge tests
// run under, mirroring providerLadder("windows").
func windowsShapedLadder() []string {
	return []string{ExecutionProviderDirectML}
}

func TestListGPUDevices_DirectMLSourceWindowsLadder(t *testing.T) {
	// A windows machine with two DX12 adapters: the PowerShell probe answers,
	// and both adapters arrive tagged directml. The probe ladder is synthetic
	// (see windowsShapedLadder) so the merge runs on every OS.
	installFakeTool(t, "powershell", "cat <<'EOF'\n"+directMLFixture+"EOF\n")
	got, err := listGPUDevicesForLadder(context.Background(), windowsShapedLadder())
	if err != nil {
		t.Fatalf("ListGPUDevices() error = %v", err)
	}
	want := withDarwinCoreML([]GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
		{Index: 1, Name: "AMD Radeon RX 7900 XT", Provider: ExecutionProviderDirectML},
	})
	if !devicesEqual(got, want) {
		t.Errorf("ListGPUDevices(windows ladder) = %v, want %v", got, want)
	}
}

func TestListGPUDevices_WindowsLadderExcludesNvidiaSource(t *testing.T) {
	// The invariant the windows shape exists for: an NVIDIA card on a
	// windows ladder is offered as directml, never as cuda — the nvidia-smi
	// source is gated off by construction (the ladder carries no cuda rung),
	// even when the tool itself answers.
	installFakeTool(t, "nvidia-smi", "echo '0, NVIDIA GeForce RTX 4070'\n")
	installFakeTool(t, "powershell", "cat <<'EOF'\nVideoController0\tNVIDIA GeForce RTX 4070\nEOF\n")
	got, err := listGPUDevicesForLadder(context.Background(), windowsShapedLadder())
	if err != nil {
		t.Fatalf("ListGPUDevices() error = %v", err)
	}
	for _, d := range got {
		if d.Provider == ExecutionProviderCUDA {
			t.Errorf("the windows ladder leaked a cuda-tagged device %+v; nvidia-smi must stay gated off", d)
		}
	}
	want := withDarwinCoreML([]GPUDevice{
		{Index: 0, Name: "NVIDIA GeForce RTX 4070", Provider: ExecutionProviderDirectML},
	})
	if !devicesEqual(got, want) {
		t.Errorf("ListGPUDevices(windows ladder) = %v, want only the directml entry", got)
	}
}

func TestListGPUDevices_DirectMLSourceGatedOffWithoutRung(t *testing.T) {
	// The DirectML source runs only where the ladder carries the directml
	// rung: under the linux-shaped ladder the (shimmed, answering) tool must
	// contribute nothing — the absent-source semantics.
	installFakeTool(t, "powershell", "cat <<'EOF'\n"+directMLFixture+"EOF\n")
	got, err := listGPUDevicesForLadder(context.Background(), linuxShapedLadder())
	if err != nil {
		t.Fatalf("ListGPUDevices() error = %v", err)
	}
	for _, d := range got {
		if d.Provider == ExecutionProviderDirectML {
			t.Errorf("the linux-shaped ladder leaked a directml-tagged device %+v; the source must stay gated off", d)
		}
	}
}

// TestListDirectMLGPUDevices_RealProbeBudget is the runnable-on-any-host
// smoke test for the real probe: on darwin/linux powershell is normally
// absent (absent-tool fast path, immediate (nil, nil)), on windows it
// answers through the real WMI service. Either way the call completes
// inside the probe budget — mirroring
// TestListGPUDevices_LocalCallRunsUnblocked.
func TestListDirectMLGPUDevices_RealProbeBudget(t *testing.T) {
	if _, ok := powershellPath(); !ok {
		devices, err := listDirectMLGPUDevices(context.Background())
		if devices != nil || err != nil {
			t.Errorf("listDirectMLGPUDevices() = (%v, %v) on a host without powershell, want (nil, nil)", devices, err)
		}
		return
	}
	if runtime.GOOS != "windows" {
		t.Skip("powershell found on a non-windows host; the shimmed tests cover the exec path")
	}

	start := time.Now()
	devices, err := listDirectMLGPUDevices(context.Background())
	elapsed := time.Since(start)

	if elapsed > gpuProbeTimeout+5*time.Second {
		t.Errorf("the DirectML probe took %v, exceeding probe timeout %v + slack", elapsed, gpuProbeTimeout)
	}
	if err != nil {
		if devices != nil {
			t.Errorf("listDirectMLGPUDevices() = (%v, %v): an error must never travel with devices", devices, err)
		}
		t.Logf("the DirectML probe failed on this machine (legitimate): %v", err)
	}
	for _, d := range devices {
		if d.Index < 0 {
			t.Errorf("parsed negative GPU index %d from real probe output", d.Index)
		}
		if d.Provider != ExecutionProviderDirectML {
			t.Errorf("device %q carries provider %q, want %q", d.Name, d.Provider, ExecutionProviderDirectML)
		}
	}
	t.Logf("listDirectMLGPUDevices() = (%d devices, %v) in %v", len(devices), err, elapsed)
}
