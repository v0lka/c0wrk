package updater

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

// writeMarkerLib creates a flavor marker library file with the given name in
// dir, simulating the footprint the flavor's Makefile fetch target leaves in
// an install tree (fetch-onnx-gpu, fetch-onnx-openvino, the DirectML build).
func writeMarkerLib(t *testing.T, dir, name string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("placeholder"), 0o644); err != nil {
		t.Fatalf("writing %s: %v", name, err)
	}
}

// TestFlavorFor covers the full detection matrix in one table: the per-
// platform gates and marker-library probes of flavorFor. Each supported
// platform probes only its own markers — linux/amd64 the CUDA provider and
// OpenVINO plugin libraries (CUDA wins when both sit beside the binary, a
// state the Makefile's mutual exclusion makes unreachable), windows/amd64
// DirectML.dll — while every other platform resolves to FlavorCPU even with
// stray markers present. Fail-closed semantics are pinned for the degenerate
// inputs: an empty executable path and an unstatable install directory both
// degrade to the safe default instead of panicking or guessing.
func TestFlavorFor(t *testing.T) {
	cases := []struct {
		name   string
		goos   string
		goarch string
		setup  func(t *testing.T) string // returns the exePath to probe
		want   Flavor
	}{
		{
			name: "linux/amd64 without markers → cpu",
			goos: "linux", goarch: "amd64",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "c0wrk-desktop")
			},
			want: FlavorCPU,
		},
		{
			name: "linux/amd64 with the CUDA provider library → cuda13",
			goos: "linux", goarch: "amd64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, cudaProviderLibrary)
				return filepath.Join(dir, "c0wrk-desktop")
			},
			want: FlavorCUDA13,
		},
		{
			name: "linux/amd64 with the OpenVINO plugin library → openvino",
			goos: "linux", goarch: "amd64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, openvinoPluginLibrary)
				return filepath.Join(dir, "c0wrk-desktop")
			},
			want: FlavorOpenVINO,
		},
		{
			name: "linux/amd64 with both markers → cuda13 (CUDA precedence)",
			goos: "linux", goarch: "amd64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, cudaProviderLibrary)
				writeMarkerLib(t, dir, openvinoPluginLibrary)
				return filepath.Join(dir, "c0wrk-desktop")
			},
			want: FlavorCUDA13,
		},
		{
			name: "linux/amd64 empty exePath → cpu (fail-closed)",
			goos: "linux", goarch: "amd64",
			setup: func(t *testing.T) string { return "" },
			want:  FlavorCPU,
		},
		{
			name: "linux/amd64 unstatable install dir → cpu (fail-closed)",
			goos: "linux", goarch: "amd64",
			setup: unstatableExePath,
			want:  FlavorCPU,
		},
		{
			name: "windows/amd64 without markers → cpu",
			goos: "windows", goarch: "amd64",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "c0wrk-desktop.exe")
			},
			want: FlavorCPU,
		},
		{
			name: "windows/amd64 with DirectML.dll → directml",
			goos: "windows", goarch: "amd64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, directmlMarkerLibrary)
				return filepath.Join(dir, "c0wrk-desktop.exe")
			},
			want: FlavorDirectML,
		},
		{
			name: "windows/amd64 with stray linux markers only → cpu",
			goos: "windows", goarch: "amd64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, cudaProviderLibrary)
				writeMarkerLib(t, dir, openvinoPluginLibrary)
				return filepath.Join(dir, "c0wrk-desktop.exe")
			},
			want: FlavorCPU,
		},
		{
			name: "windows/amd64 empty exePath → cpu (fail-closed)",
			goos: "windows", goarch: "amd64",
			setup: func(t *testing.T) string { return "" },
			want:  FlavorCPU,
		},
		{
			name: "windows/amd64 unstatable install dir → cpu (fail-closed)",
			goos: "windows", goarch: "amd64",
			setup: unstatableExePath,
			want:  FlavorCPU,
		},
		{
			name: "windows/arm64 with DirectML.dll → cpu (platform gate)",
			goos: "windows", goarch: "arm64",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				writeMarkerLib(t, dir, directmlMarkerLibrary)
				return filepath.Join(dir, "c0wrk-desktop.exe")
			},
			want: FlavorCPU,
		},
		{
			name: "darwin/arm64 with all markers → cpu",
			goos: "darwin", goarch: "arm64",
			setup: exePathWithAllMarkers,
			want:  FlavorCPU,
		},
		{
			name: "darwin/amd64 with all markers → cpu",
			goos: "darwin", goarch: "amd64",
			setup: exePathWithAllMarkers,
			want:  FlavorCPU,
		},
		{
			name: "linux/arm64 with all markers → cpu",
			goos: "linux", goarch: "arm64",
			setup: exePathWithAllMarkers,
			want:  FlavorCPU,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			exePath := tc.setup(t)
			if got := flavorFor(tc.goos, tc.goarch, exePath); got != tc.want {
				t.Fatalf("flavorFor(%s/%s, %q) = %q, want %q", tc.goos, tc.goarch, exePath, got, tc.want)
			}
		})
	}
}

// unstatableExePath returns an executable path under a regular file, so the
// parent "directory" cannot exist and stat-ing any marker library beneath it
// fails with ENOTDIR — exercising the error branch of the probe.
func unstatableExePath(t *testing.T) string {
	t.Helper()
	regular := filepath.Join(t.TempDir(), "not-a-dir")
	if err := os.WriteFile(regular, []byte("file"), 0o644); err != nil {
		t.Fatalf("creating regular file: %v", err)
	}
	return filepath.Join(regular, "c0wrk-desktop")
}

// exePathWithAllMarkers creates a temp install tree carrying every marker
// library, for the platforms whose gate excludes all GPU flavors regardless
// of what sits beside the binary.
func exePathWithAllMarkers(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	writeMarkerLib(t, dir, cudaProviderLibrary)
	writeMarkerLib(t, dir, openvinoPluginLibrary)
	writeMarkerLib(t, dir, directmlMarkerLibrary)
	return filepath.Join(dir, "c0wrk-desktop")
}

// TestCurrentFlavor_Smoke exercises the production entry point on the host
// platform. On linux/amd64 the answer must track the install tree state of
// the running test binary (which never ships the provider library); on any
// other platform the answer is unconditionally FlavorCPU.
func TestCurrentFlavor_Smoke(t *testing.T) {
	got := CurrentFlavor()
	switch {
	case runtime.GOOS != "linux" || runtime.GOARCH != "amd64":
		if got != FlavorCPU {
			t.Fatalf("CurrentFlavor() on %s/%s = %q, want %q", runtime.GOOS, runtime.GOARCH, got, FlavorCPU)
		}
	default:
		// linux/amd64 host: the test binary's directory holds no CUDA
		// provider library, so the flavor must be CPU.
		if got != FlavorCPU {
			t.Fatalf("CurrentFlavor() on linux/amd64 (no lib next to test binary) = %q, want %q", got, FlavorCPU)
		}
	}
}
