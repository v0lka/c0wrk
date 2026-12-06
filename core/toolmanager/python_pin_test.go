package toolmanager

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

// uvPythonNames spells, for every supported GOOS-GOARCH, both names the pinned
// CPython build carries: the python-build-standalone download key (the
// markitdown_python.json entry uv resolves) and the directory uv 0.13.13
// creates for it — Darwin is rendered "macos", the other platforms keep the
// triple. Every row is written out, including the rows where both names are
// equal, so fixtures model uv instead of deriving from the production pin.
// Re-check this table against the pinned uv source on every uv or Python bump
// (see pythonPin).
var uvPythonNames = map[string]struct{ key, install string }{
	"darwin-amd64":  {key: "cpython-3.12.16-darwin-x86_64-none", install: "cpython-3.12.16-macos-x86_64-none"},
	"darwin-arm64":  {key: "cpython-3.12.16-darwin-aarch64-none", install: "cpython-3.12.16-macos-aarch64-none"},
	"linux-amd64":   {key: "cpython-3.12.16-linux-x86_64-gnu", install: "cpython-3.12.16-linux-x86_64-gnu"},
	"linux-arm64":   {key: "cpython-3.12.16-linux-aarch64-gnu", install: "cpython-3.12.16-linux-aarch64-gnu"},
	"windows-amd64": {key: "cpython-3.12.16-windows-x86_64-none", install: "cpython-3.12.16-windows-x86_64-none"},
}

// hostUVPythonName returns the install directory name the real uv gives the
// pinned build on the host GOOS-GOARCH — the on-disk layout every fixture
// must model.
func hostUVPythonName(t *testing.T) string {
	t.Helper()
	names, ok := uvPythonNames[runtime.GOOS+"-"+runtime.GOARCH]
	if !ok {
		t.Fatalf("no uv install name for host %s-%s", runtime.GOOS, runtime.GOARCH)
	}
	return names.install
}

// hostPythonExe is the interpreter's path relative to uv's install directory
// on the host OS — the executable placement interpreter() also follows.
func hostPythonExe() []string {
	if runtime.GOOS == "windows" {
		return []string{"python.exe"}
	}
	return []string{"bin", "python3"}
}

// seedPinnedPythonEnv lays out a managed markitdown Python the way the real uv
// 0.13.13 does on the host: the base interpreter under the install root,
// inside the directory uv names by its install key, plus the venv recording it
// as home. The name comes from the per-platform table — never from
// interpreter() — so the fixture models uv rather than restating production;
// the closing check proves the fixture sits where production looks.
func seedPinnedPythonEnv(t *testing.T, pythonDir string) {
	t.Helper()
	tool := toolSpec(t, "markitdown")
	pin := tool.pythonPin
	venvDir := filepath.Join(pythonDir, "venv")
	base := filepath.Join(pin.installRoot(pythonDir), hostUVPythonName(t), filepath.Join(hostPythonExe()...))
	for _, interpreter := range []string{base, venvInterpreter(venvDir)} {
		if err := os.MkdirAll(filepath.Dir(interpreter), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(interpreter, []byte("python"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if got := pin.interpreter(pythonDir); got != base {
		t.Fatalf("interpreter() = %q, want uv's host layout %q", got, base)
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

// TestMarkitdownPythonInstallKey pins both names of every platform's build —
// the download key (the markitdown_python.json entry uv resolves) and the
// install key (the directory uv 0.13.13 creates for it; Darwin is rendered
// "macos") — and the interpreter path derived from them: it must end with
// uv's install name, because the download key names a directory uv never
// creates (the v0.19.0 "python binary not found" bug). Re-check the table
// against the pinned uv source on every uv or Python bump (see pythonPin).
func TestMarkitdownPythonInstallKey(t *testing.T) {
	if len(uvPythonNames) != len(pythonPlatforms) {
		t.Errorf("test table covers %d platforms, pythonPlatforms has %d", len(uvPythonNames), len(pythonPlatforms))
	}
	pythonDir := t.TempDir()
	exe := filepath.Join(hostPythonExe()...)
	for _, platform := range slices.Sorted(maps.Keys(uvPythonNames)) {
		names := uvPythonNames[platform]
		pin, err := markitdownPythonPin(platform)
		if err != nil {
			t.Errorf("markitdownPythonPin(%q): %v", platform, err)
			continue
		}
		if pin.key != names.key {
			t.Errorf("%s: key = %q, want %q", platform, pin.key, names.key)
		}
		if pin.installKey != names.install {
			t.Errorf("%s: installKey = %q, want %q", platform, pin.installKey, names.install)
		}
		// The manifest handed to uv is the single embedded entry under the
		// download key — the install key never reaches the manifest.
		var entries map[string]json.RawMessage
		if err := json.Unmarshal(pin.manifest, &entries); err != nil {
			t.Errorf("%s: decode pin manifest: %v", platform, err)
			continue
		}
		if _, ok := entries[names.key]; !ok || len(entries) != 1 {
			t.Errorf("%s: pin manifest keys = %v, want exactly %q", platform, slices.Sorted(maps.Keys(entries)), names.key)
		}
		want := filepath.Join(pythonDir, "install", pin.build+"-"+pin.sha256, names.install, exe)
		if got := pin.interpreter(pythonDir); got != want {
			t.Errorf("%s: interpreter() = %q, want %q", platform, got, want)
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
	// Same patch, but a legacy installation path — the v0.18.0 layout, where
	// uv's install name sat directly under install/ with no build-digest
	// root — cannot prove the build identity. The name is the real one uv
	// writes for the host (from the per-platform table), not the download key.
	legacyHome := filepath.Join(pythonDir, "install", hostUVPythonName(t))
	legacy := fmt.Appendf(nil, "home = %s\nversion_info = %s\ninclude-system-site-packages = false\n", legacyHome, tool.PythonVersion)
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

// TestPythonVenvMatches_SymlinkedHome covers the EvalSymlinks hardening: the
// recorded home is resolved before it is compared, so a home spelled through a
// symlink — uv's minor-version alias inside the install root, or a tools dir
// reached through a symlinked ~/.c0wrk — matches instead of reinstalling on
// every start, while a home under another directory still fails.
func TestPythonVenvMatches_SymlinkedHome(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink creation may require privileges on Windows")
	}
	tool := toolSpec(t, "markitdown")
	pin := tool.pythonPin
	realDir := filepath.Join(t.TempDir(), "python")
	seedPinnedPythonEnv(t, realDir)
	if !pythonVenvMatches(tool, realDir) {
		t.Fatal("plain unsymlinked layout must match")
	}
	writeHome := func(home string) {
		t.Helper()
		cfg := fmt.Appendf(nil, "home = %s\nversion_info = %s\ninclude-system-site-packages = false\n", home, tool.PythonVersion)
		if err := os.WriteFile(filepath.Join(realDir, "venv", "pyvenv.cfg"), cfg, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// uv records home through the minor-version alias it symlinks next to the
	// install key (cpython-3.12-<platform> -> cpython-3.12.16-<platform>).
	alias := filepath.Join(pin.installRoot(realDir), "cpython-3.12-alias")
	if err := os.Symlink(hostUVPythonName(t), alias); err != nil {
		t.Fatal(err)
	}
	writeHome(filepath.Join(alias, "bin"))
	if !pythonVenvMatches(tool, realDir) {
		t.Error("pythonVenvMatches with home through uv's alias symlink = false, want true")
	}
	// A tools dir reached through a symlinked ~/.c0wrk spells every path
	// through the link, home included.
	link := filepath.Join(t.TempDir(), "python-link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	writeHome(filepath.Dir(pin.interpreter(link)))
	if !pythonVenvMatches(tool, link) {
		t.Error("pythonVenvMatches through a symlinked pythonDir = false, want true")
	}
	// Resolving home must not loosen the comparison: another directory fails.
	other := filepath.Join(t.TempDir(), "bin")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	writeHome(other)
	if pythonVenvMatches(tool, realDir) {
		t.Error("pythonVenvMatches with a home under another directory = true, want false")
	}
}
