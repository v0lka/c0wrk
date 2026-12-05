package toolmanager

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func seedPinnedPythonEnv(t *testing.T, pythonDir string) {
	t.Helper()
	tool := toolSpec(t, "markitdown")
	venvDir := filepath.Join(pythonDir, "venv")
	base := tool.pythonPin.interpreter(pythonDir)
	for _, interpreter := range []string{base, venvInterpreter(venvDir)} {
		if err := os.MkdirAll(filepath.Dir(interpreter), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(interpreter, []byte("python"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	home, err := filepath.EvalSymlinks(filepath.Dir(base))
	if err != nil {
		t.Fatal(err)
	}
	cfg := fmt.Appendf(nil, "home = %s\nversion_info = %s\ninclude-system-site-packages = false\n", home, tool.PythonVersion)
	if err := os.WriteFile(filepath.Join(venvDir, "pyvenv.cfg"), cfg, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestMarkitdownPythonPins(t *testing.T) {
	for _, platform := range []string{"darwin-amd64", "darwin-arm64", "linux-amd64", "linux-arm64", "windows-amd64"} {
		if _, err := markitdownPythonPin(platform); err != nil {
			t.Errorf("markitdownPythonPin(%q): %v", platform, err)
		}
	}
	if _, err := markitdownPythonPin("unsupported"); err == nil {
		t.Error("markitdownPythonPin accepted unsupported platform")
	}
}

func TestPinnedUVEnv(t *testing.T) {
	filtered := pinnedUVEnv([]string{"Path=/bin", "https_proxy=example", "SSL_CERT_FILE=test", "uv_python_downloads_json_url=other", "UV_NO_VERIFY_HASHES=1", "PIP_INDEX_URL=other", "PYTHONPATH=test", "VIRTUAL_ENV=other", "CONDA_PREFIX=other"})
	want := []string{"Path=/bin", "https_proxy=example", "SSL_CERT_FILE=test"}
	if !slices.Equal(filtered, want) {
		t.Errorf("pinnedUVEnv = %q, want %q", filtered, want)
	}
}

func TestPythonIdentityMismatchDefersOffline(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	mgr := &Manager{ToolsDir: toolsDir, BinDir: binDir, PythonDir: pythonDir, Logger: slog.New(slog.DiscardHandler)}
	tool := toolSpec(t, "markitdown")
	seedPinnedPythonEnv(t, pythonDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	wrapper := mgr.binaryPath(tool.Name, tool.Type)
	if err := os.WriteFile(wrapper, []byte("old wrapper"), 0o755); err != nil {
		t.Fatal(err)
	}
	versions := ToolVersions{tool.Name: tool.Version, lockVersionsKey(tool.Name): lockHashFor(tool)}
	if err := WriteVersions(toolsDir, versions); err != nil {
		t.Fatal(err)
	}
	cfg := filepath.Join(pythonDir, "venv", "pyvenv.cfg")
	// Same patch, but a legacy installation path cannot prove the build identity.
	legacy := fmt.Appendf(nil, "home = %s\nversion_info = %s\ninclude-system-site-packages = false\n", filepath.Join(pythonDir, "install", tool.pythonPin.key), tool.PythonVersion)
	if err := os.WriteFile(cfg, legacy, 0o644); err != nil {
		t.Fatal(err)
	}
	needed, err := mgr.NeedsInstall()
	if err != nil || !slices.ContainsFunc(needed, func(spec ToolSpec) bool { return spec.Name == tool.Name }) {
		t.Fatalf("NeedsInstall with stale Python = %v, %v; want markitdown", needed, err)
	}
	status := mgr.reconcileTool(t.Context(), tool, tool.Version, lockHashFor(tool), "", EnsureOptions{})
	if status.Ready || !errors.Is(status.Err, errNeedsNetwork) {
		t.Errorf("offline reconcile with stale Python = %+v, want deferral", status)
	}
	for path, want := range map[string]string{wrapper: "old wrapper", cfg: string(legacy)} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("offline reconcile changed %s: got %q, %v; want %q", path, got, err, want)
		}
	}
}
