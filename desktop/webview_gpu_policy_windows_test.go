//go:build windows

package desktop

import (
	"log/slog"
	"testing"

	"github.com/v0lka/c0wrk/backend"
)

// TestWebviewGpuWindowsOptionsProductionEntry runs the production entry —
// runtime.GOOS is windows on this leg — through the real wails options: the
// binary collapse of the four-choice setting onto WebviewGpuIsDisabled
// (never → true; always/on-demand/auto → false). The Linux-only layers stay
// inert on Windows: no env override applies (DeriveWebviewGpuRun gates the
// env leg on linux) and no fresh-auto demotion fires (the DMABUF watchdog is
// Linux-only), so an unobserved fresh auto still resolves accelerated.
// The non-windows nil path stays covered by the untagged
// TestWebviewGpuWindowsOptionsNilOffWindows (the platform seam), which builds
// and runs on every platform.
func TestWebviewGpuWindowsOptionsProductionEntry(t *testing.T) {
	logger := slog.New(slog.DiscardHandler)

	// Fresh install: auto → on-demand → GPU compositing stays enabled, even
	// without a usable stderr capture (no demotion off Linux).
	t.Setenv(backend.WebviewGpuPolicyEnvVar, "")
	agentDir := t.TempDir()
	got := WebviewGpuWindowsOptions(agentDir, false, logger)
	if got == nil {
		t.Fatal("expected non-nil windows options on windows")
	}
	if got.WebviewGpuIsDisabled {
		t.Error("fresh install: WebviewGpuIsDisabled = true, want false (auto → accelerated)")
	}

	// The persisted setting drives the switch: never disables GPU
	// compositing — the operator lever for WebView2 GPU-rendering failures.
	writePolicy := func(t *testing.T, policy string) {
		t.Helper()
		if err := backend.SaveWebviewGpuState(agentDir, backend.WebviewGpuState{GPUPolicy: policy}); err != nil {
			t.Fatalf("save state: %v", err)
		}
	}
	writePolicy(t, backend.WebviewGpuPolicyNever)
	if got := WebviewGpuWindowsOptions(agentDir, true, logger); got == nil || !got.WebviewGpuIsDisabled {
		t.Fatalf("setting never: WebviewGpuIsDisabled = %v (options %+v), want true", got != nil && got.WebviewGpuIsDisabled, got)
	}
	for _, policy := range []string{backend.WebviewGpuPolicyAlways, backend.WebviewGpuPolicyOnDemand, backend.WebviewGpuPolicyAuto} {
		writePolicy(t, policy)
		if got := WebviewGpuWindowsOptions(agentDir, true, logger); got == nil || got.WebviewGpuIsDisabled {
			t.Fatalf("setting %s: WebviewGpuIsDisabled = %v (options %+v), want false", policy, got != nil && got.WebviewGpuIsDisabled, got)
		}
	}

	// The Linux-only env lever is inert on Windows: C0WRK_WEBVIEW_GPU_POLICY
	// set to never must not disable the GPU while the setting is auto.
	t.Setenv(backend.WebviewGpuPolicyEnvVar, backend.WebviewGpuPolicyNever)
	writePolicy(t, backend.WebviewGpuPolicyAuto)
	if got := WebviewGpuWindowsOptions(agentDir, true, logger); got == nil || got.WebviewGpuIsDisabled {
		t.Fatalf("env override on windows: WebviewGpuIsDisabled = %v (options %+v), want false (env is Linux-only)", got != nil && got.WebviewGpuIsDisabled, got)
	}
}
