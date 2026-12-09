package toolmanager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

// Fake-tool harness ─────────────────────────────────────────────────────────
//
// Post-install and fast-path version verification executes the installed
// binary, so tests need a real, portable executable that reports a canned
// version. The stand-in is the test binary itself (the stdlib helper-process
// pattern): copies of it placed at managed-tool paths re-enter TestMain in
// "fake tool" mode when TOOLMANAGER_TEST_FAKE_TOOL=1 is present in the
// environment (t.Setenv in the parent test is inherited by the child), print
// "<name> version <v>" — v sourced from TOOLMANAGER_TEST_VERSION_<NAME> — and
// exit 0. This works on every platform, including Windows where shell scripts
// are not executable.
const (
	fakeToolEnvGate          = "TOOLMANAGER_TEST_FAKE_TOOL"
	fakeToolVersionEnvPrefix = "TOOLMANAGER_TEST_VERSION_"
)

func TestMain(m *testing.M) {
	if os.Getenv(fakeToolEnvGate) == "1" {
		name := strings.TrimSuffix(filepath.Base(os.Args[0]), ".exe")
		fmt.Printf("%s version %s\n", strings.ToLower(name), os.Getenv(fakeToolEnvName(name)))
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// fakeToolEnvName maps a tool name to its canned-version environment variable
// (mirrors the derivation in TestMain).
func fakeToolEnvName(toolName string) string {
	return fakeToolVersionEnvPrefix + strings.ToUpper(strings.ReplaceAll(toolName, "-", "_"))
}

// setFakeToolVersion pins the version the fake-tool stand-in reports for
// toolName (see TestMain). It also arms the fake-tool gate so the child
// re-enters TestMain in fake mode — tests cannot forget it.
func setFakeToolVersion(t *testing.T, toolName, version string) {
	t.Helper()
	t.Setenv(fakeToolEnvGate, "1")
	t.Setenv(fakeToolEnvName(toolName), version)
}

// copySelfBinaryTo copies the running test binary to path. When executed with
// the fake-tool gate set it acts as a managed tool stand-in (see TestMain).
func copySelfBinaryTo(path string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return copyFile(exe, path, 0o755)
}

func copySelfBinary(t *testing.T, path string) {
	t.Helper()
	if err := copySelfBinaryTo(path); err != nil {
		t.Fatalf("copying test binary to %s: %v", path, err)
	}
}

// goBinaryPath locates the go toolchain binary — used as a stand-in "stale"
// binary whose --version output provably lacks any managed tool version
// (`go --version` exits 2 with a flag error). A byte-identical copy of a real
// executable keeps valid code signatures (darwin/arm64 enforces them), so the
// fixture works on every platform.
func goBinaryPath(t *testing.T) string {
	t.Helper()
	p, err := exec.LookPath("go")
	if err != nil {
		// Tests always run under the go toolchain, which puts the go binary
		// on PATH (setup-go in CI, shell env locally); skipping — rather
		// than failing — keeps the suite honest about fixture availability.
		t.Skipf("go binary not found on PATH; skipping stale-binary fixture test: %v", err)
	}
	return p
}

// toolSpec returns the registry spec for the named managed tool.
func toolSpec(t *testing.T, name string) ToolSpec {
	t.Helper()
	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatalf("ManagedTools: %v", err)
	}
	for _, tool := range tools {
		if tool.Name == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found in registry", name)
	return ToolSpec{}
}

func makeTestDirs(t *testing.T) (toolsDir, binDir, pythonDir string) {
	t.Helper()
	base := t.TempDir()
	toolsDir = filepath.Join(base, "tools")
	binDir = filepath.Join(toolsDir, "bin")
	pythonDir = filepath.Join(toolsDir, "python")
	return toolsDir, binDir, pythonDir
}

func TestManager_EnsureCriticalTools_AllUpToDate(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	seedPinnedPythonEnv(t, pythonDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// A failing downloader proves the fast path really skips: if any tool
	// were reinstalled, EnsureCriticalTools would surface a download error.
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(failingDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatal(err)
	}

	// Healthy install state: every static binary exists and reports its
	// pinned version (fake-tool stand-ins, see TestMain), and .versions
	// matches the registry. The startup version probe must accept this
	// state without any download or install.
	versions := ToolVersions{}
	for _, tool := range tools {
		versions[tool.Name] = tool.Version
		if lockHash := lockHashFor(tool); lockHash != "" {
			versions[lockVersionsKey(tool.Name)] = lockHash
		}
		if tool.Type == StaticBinary {
			copySelfBinary(t, mgr.binaryPath(tool.Name, tool.Type))
		} else {
			// PythonPackage tools only need their wrapper to exist for the
			// fast path to accept them (no probe outside the offline-relevant
			// static-binary check).
			if err := os.WriteFile(mgr.binaryPath(tool.Name, tool.Type), []byte("wrapper"), 0o755); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := WriteVersions(toolsDir, versions); err != nil {
		t.Fatal(err)
	}
	setFakeToolVersion(t, "uv", toolSpec(t, "uv").Version)
	setFakeToolVersion(t, "rg", toolSpec(t, "rg").Version)

	// The offline pass must fully accept an already-healthy install: no
	// network, no installs — just probes.
	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}
	for _, s := range statuses {
		if !s.Ready || s.Installed || s.Err != nil {
			t.Errorf("tool %q: got Ready=%v Installed=%v Err=%v, want Ready=true Installed=false Err=nil",
				s.Tool.Name, s.Ready, s.Installed, s.Err)
		}
	}
}

func TestManager_GetToolPath_NotInstalled(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	if p := mgr.GetToolPath("rg", StaticBinary); p != "" {
		t.Errorf("expected empty path for uninstalled tool, got %q", p)
	}
}

func TestManager_GetToolPath_Installed(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// GetToolPath appends ".exe" on Windows for StaticBinary tools (see
	// Manager.binaryPath), so the on-disk fixture must match the platform's
	// expected name.
	binPath := filepath.Join(binDir, "rg")
	if runtime.GOOS == "windows" {
		binPath += ".exe"
	}
	if err := os.WriteFile(binPath, []byte("fake"), 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	if p := mgr.GetToolPath("rg", StaticBinary); p != binPath {
		t.Errorf("GetToolPath = %q, want %q", p, binPath)
	}
}

func TestManager_PrependToPATH(t *testing.T) {
	_, binDir, _ := makeTestDirs(t)
	mgr := &Manager{BinDir: binDir}
	if got := mgr.PrependToPATH(); got != binDir {
		t.Errorf("PrependToPATH = %q, want %q", got, binDir)
	}
}

func TestNewManager_ProductionDefaults(t *testing.T) {
	mgr := NewManager("/tmp/tools", "/tmp/tools/bin", "/tmp/tools/python", nil, ManagerConfig{})
	if mgr.ToolsDir != "/tmp/tools" {
		t.Errorf("ToolsDir = %q, want /tmp/tools", mgr.ToolsDir)
	}
	if mgr.BinDir != "/tmp/tools/bin" {
		t.Errorf("BinDir = %q, want /tmp/tools/bin", mgr.BinDir)
	}
	if mgr.PythonDir != "/tmp/tools/python" {
		t.Errorf("PythonDir = %q, want /tmp/tools/python", mgr.PythonDir)
	}
	if mgr.Downloader == nil {
		t.Error("Downloader is nil")
	}
	if mgr.Installer == nil {
		t.Error("Installer is nil")
	}
	if mgr.Logger == nil {
		t.Error("Logger is nil")
	}
}

func TestManager_NeedsInstall_AllUpToDate(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	seedPinnedPythonEnv(t, pythonDir)
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	// Pre-populate .versions and create binaries so nothing is needed.
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	versions := ToolVersions{}
	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		versions[tool.Name] = tool.Version
		if lockHash := lockHashFor(tool); lockHash != "" {
			versions[lockVersionsKey(tool.Name)] = lockHash
		}
		// Create a fake binary at the path NeedsInstall checks (binaryPath).
		binPath := mgr.binaryPath(tool.Name, tool.Type)
		if err := os.WriteFile(binPath, []byte("fake"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteVersions(toolsDir, versions); err != nil {
		t.Fatal(err)
	}

	needed, err := mgr.NeedsInstall()
	if err != nil {
		t.Fatalf("NeedsInstall failed: %v", err)
	}
	if len(needed) != 0 {
		t.Errorf("expected 0 tools needed, got %d", len(needed))
	}
}

func TestManager_NeedsInstall_AllMissing(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatal(err)
	}

	needed, err := mgr.NeedsInstall()
	if err != nil {
		t.Fatalf("NeedsInstall failed: %v", err)
	}
	if len(needed) != len(tools) {
		t.Errorf("expected %d tools needed, got %d", len(tools), len(needed))
	}
}

func TestManager_NeedsInstall_VersionMismatch(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	if err := os.MkdirAll(toolsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	// Write a stale version for uv only.
	versions := ToolVersions{"uv": "0.0.0"}
	if err := WriteVersions(toolsDir, versions); err != nil {
		t.Fatal(err)
	}

	needed, err := mgr.NeedsInstall()
	if err != nil {
		t.Fatalf("NeedsInstall failed: %v", err)
	}
	// uv should be in needed (version mismatch), others too (no version entry).
	found := false
	for _, t := range needed {
		if t.Name == "uv" {
			found = true
			break
		}
	}
	if !found {
		t.Error("expected uv to be in needed list due to version mismatch")
	}
}

// TestManager_EnsureCriticalTools_PythonVersionBumpRebuildsEnv verifies that a
// pinned-version bump for a Python-package tool tears down the stale wrapper
// and virtual environment before reinstalling. Without this, the wrapper-
// existence short-circuit in InstallPythonPackage would skip the upgrade,
// leaving the old (potentially vulnerable) package in place while the
// .versions file already records the new version.
func TestManager_EnsureCriticalTools_PythonVersionBumpRebuildsEnv(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pythonDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	// Simulate a stale markitdown install from the previous version: a
	// wrapper script and a virtual environment that must be rebuilt.
	wrapperPath := mgr.binaryPath("markitdown", PythonPackage)
	if err := os.WriteFile(wrapperPath, []byte("stale wrapper"), 0o755); err != nil {
		t.Fatal(err)
	}
	venvDir := filepath.Join(pythonDir, "venv")
	marker := filepath.Join(venvDir, "marker")
	if err := os.MkdirAll(venvDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, []byte("old venv"), 0o644); err != nil {
		t.Fatal(err)
	}

	// Record a stale markitdown version. uv/rg have no entry and install via
	// stubs (the stubs write fake-tool stand-in binaries whose --version
	// output must satisfy the post-install verification, so their versions
	// are pinned via the environment — see TestMain).
	if err := WriteVersions(toolsDir, ToolVersions{"markitdown": "0.0.0"}); err != nil {
		t.Fatal(err)
	}
	setFakeToolVersion(t, "uv", toolSpec(t, "uv").Version)
	setFakeToolVersion(t, "rg", toolSpec(t, "rg").Version)

	if _, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true}); err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	// The stale wrapper must be gone so the reinstall is not short-circuited.
	if _, err := os.Stat(wrapperPath); err == nil {
		t.Error("stale markitdown wrapper still present after version bump; env was not rebuilt")
	}
	// The stale venv must be gone for a clean reinstall.
	if _, err := os.Stat(marker); err == nil {
		t.Error("stale venv marker still present after version bump; env was not rebuilt")
	}
}

// TestManager_EnsureCriticalTools_LockRefreshRebuildsEnv verifies the
// lock-only refresh path: .versions records the pinned markitdown version but
// not the requirements-lock hash the install was built from — the legacy
// layout every install predating lock-hash recording carries, and the shape
// of any install facing a regenerated lock. The fast path must refuse it and
// the bootstrap must tear the stale wrapper+venv down: the mechanism that
// delivers regenerated transitive pins (e.g. a CVE fix in a dependency) to
// already-installed machines without a markitdown version bump.
func TestManager_EnsureCriticalTools_LockRefreshRebuildsEnv(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(pythonDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	markitdown := toolSpec(t, "markitdown")

	// A healthy-looking install under the OLD lock: wrapper and venv exist,
	// .versions records the current pinned version but no lock hash.
	wrapperPath := mgr.binaryPath(markitdown.Name, PythonPackage)
	if err := os.WriteFile(wrapperPath, []byte("stale wrapper"), 0o755); err != nil {
		t.Fatal(err)
	}
	venvMarker := filepath.Join(pythonDir, "venv", "marker")
	if err := os.MkdirAll(filepath.Dir(venvMarker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(venvMarker, []byte("old venv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteVersions(toolsDir, ToolVersions{markitdown.Name: markitdown.Version}); err != nil {
		t.Fatal(err)
	}
	setFakeToolVersion(t, "uv", toolSpec(t, "uv").Version)
	setFakeToolVersion(t, "rg", toolSpec(t, "rg").Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}
	status := findStatus(t, statuses, markitdown.Name)
	if !status.Ready || !status.Installed {
		t.Fatalf("markitdown after lock refresh: Ready=%v Installed=%v Err=%v; want a completed rebuild",
			status.Ready, status.Installed, status.Err)
	}

	// The stale env must be gone so the rebuild is real, and the fresh
	// install must record the lock hash it was built from.
	if _, err := os.Stat(wrapperPath); err == nil {
		t.Error("stale markitdown wrapper still present after lock refresh; env was not rebuilt")
	}
	if _, err := os.Stat(venvMarker); err == nil {
		t.Error("stale venv marker still present after lock refresh; env was not rebuilt")
	}
	versions, err := ReadVersions(toolsDir)
	if err != nil {
		t.Fatal(err)
	}
	if got := versions[lockVersionsKey(markitdown.Name)]; got != lockHashFor(markitdown) {
		t.Errorf(".versions[%s] = %q, want the embedded-lock hash %q",
			lockVersionsKey(markitdown.Name), got, lockHashFor(markitdown))
	}
}

// TestManager_EnsureCriticalTools_MatchingLockSkipsRebuild verifies the
// complementary half: when .versions records both the pinned version and the
// current embedded-lock hash, the fast path must accept the install — the
// wrapper and venv survive untouched (installPython's teardown would
// otherwise strip a healthy environment on every startup). The failing
// downloader proves nothing was reinstalled anywhere in the pass.
func TestManager_EnsureCriticalTools_MatchingLockSkipsRebuild(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	seedPinnedPythonEnv(t, pythonDir)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(failingDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	markitdown := toolSpec(t, "markitdown")

	// Healthy env: wrapper + venv marker exist; .versions carries the pinned
	// version AND the hash of the embedded lock.
	wrapperPath := mgr.binaryPath(markitdown.Name, PythonPackage)
	if err := os.WriteFile(wrapperPath, []byte("wrapper"), 0o755); err != nil {
		t.Fatal(err)
	}
	venvMarker := filepath.Join(pythonDir, "venv", "marker")
	if err := os.MkdirAll(filepath.Dir(venvMarker), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(venvMarker, []byte("venv"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := WriteVersions(toolsDir, ToolVersions{
		markitdown.Name:                  markitdown.Version,
		lockVersionsKey(markitdown.Name): lockHashFor(markitdown),
	}); err != nil {
		t.Fatal(err)
	}

	// Static tools take the fast path through real stand-in probes.
	copySelfBinary(t, mgr.binaryPath("uv", StaticBinary))
	copySelfBinary(t, mgr.binaryPath("rg", StaticBinary))
	setFakeToolVersion(t, "uv", toolSpec(t, "uv").Version)
	setFakeToolVersion(t, "rg", toolSpec(t, "rg").Version)

	if _, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true}); err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	if _, err := os.Stat(wrapperPath); err != nil {
		t.Errorf("healthy markitdown wrapper was removed; fast path did not accept the matching lock: %v", err)
	}
	if _, err := os.Stat(venvMarker); err != nil {
		t.Errorf("healthy venv was removed; fast path did not accept the matching lock: %v", err)
	}
}

// TestManager_NeedsInstall_LockHashMismatch verifies NeedsInstall surfaces a
// requirements-lock refresh to the startup layer: a PythonPackage tool whose
// recorded version matches the pin is still reported needed when the recorded
// lock hash is absent (legacy install) or stale, and accepted only when it
// matches the embedded lock.
func TestManager_NeedsInstall_LockHashMismatch(t *testing.T) {
	markitdown := toolSpec(t, "markitdown")

	cases := []struct {
		name     string
		hashSpec *string // nil → no key recorded (legacy install layout)
	}{
		{name: "missing hash (legacy install)", hashSpec: nil},
		{name: "stale hash", hashSpec: ptrFor("deadbeef")},
		{name: "current hash", hashSpec: ptrFor(lockHashFor(markitdown))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			toolsDir, binDir, pythonDir := makeTestDirs(t)
			seedPinnedPythonEnv(t, pythonDir)
			mgr := &Manager{
				ToolsDir:   toolsDir,
				BinDir:     binDir,
				PythonDir:  pythonDir,
				Downloader: DownloadFunc(stubDownload),
				Installer:  &stubInstaller{},
				Logger:     slog.New(slog.DiscardHandler),
			}
			if err := os.MkdirAll(binDir, 0o755); err != nil {
				t.Fatal(err)
			}

			versions := ToolVersions{markitdown.Name: markitdown.Version}
			if tc.hashSpec != nil {
				versions[lockVersionsKey(markitdown.Name)] = *tc.hashSpec
			}
			if err := WriteVersions(toolsDir, versions); err != nil {
				t.Fatal(err)
			}
			// The wrapper must exist so the lock hash is the only
			// discriminating signal for markitdown's membership.
			if err := os.WriteFile(mgr.binaryPath(markitdown.Name, PythonPackage), []byte("wrapper"), 0o755); err != nil {
				t.Fatal(err)
			}

			needed, err := mgr.NeedsInstall()
			if err != nil {
				t.Fatalf("NeedsInstall failed: %v", err)
			}
			found := slices.ContainsFunc(needed, func(s ToolSpec) bool { return s.Name == markitdown.Name })
			wantNeeded := tc.hashSpec == nil || *tc.hashSpec != lockHashFor(markitdown)
			hash := "<none>"
			if tc.hashSpec != nil {
				hash = *tc.hashSpec
			}
			if found != wantNeeded {
				t.Errorf("markitdown in needed list = %v, want %v (hash %q)", found, wantNeeded, hash)
			}
		})
	}
}

// ptrFor is a small helper for the table in
// TestManager_NeedsInstall_LockHashMismatch.
func ptrFor(s string) *string { return &s }

// TestManager_EnsureCriticalTools_StaticVersionBumpReplacesBinary reproduces
// the incident: a .versions entry from an older release alongside a
// still-present old binary. EnsureCriticalTools must remove the stale binary
// before reinstalling — the installer short-circuits on an existing
// destination, so without removal the old binary survives the "upgrade" while
// .versions already records the new version. Against pre-fix code (no
// stale-binary removal) this test fails: the destination survives untouched
// and still reports the wrong version.
func TestManager_EnsureCriticalTools_StaticVersionBumpReplacesBinary(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &shortCircuitStaticInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	rg := toolSpec(t, "rg")
	uv := toolSpec(t, "uv")

	// The stale binary: a real executable whose --version output provably
	// lacks rg's pinned version (go --version exits with a flag error).
	rgPath := mgr.binaryPath(rg.Name, StaticBinary)
	if err := copyFile(goBinaryPath(t), rgPath, 0o755); err != nil {
		t.Fatal(err)
	}

	// .versions still records the previous release.
	if err := WriteVersions(toolsDir, ToolVersions{rg.Name: "14.1.0"}); err != nil {
		t.Fatal(err)
	}

	// Freshly installed binaries must report their pinned versions.
	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	if _, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true}); err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	// The binary at rg's path must no longer be the stale one: it must now
	// report the pinned version.
	out := runVersion(t, rgPath)
	if !strings.Contains(out, rg.Version) {
		t.Errorf("binary at %s still reports stale content (output %q); version bump did not replace it", rgPath, out)
	}
	if versions, readErr := ReadVersions(toolsDir); readErr != nil || versions[rg.Name] != rg.Version {
		t.Errorf(".versions rg = %q (read error: %v), want %q", versions[rg.Name], readErr, rg.Version)
	}
}

// TestManager_EnsureCriticalTools_FastPathStaleBinaryReinstalls verifies the
// fast-path half of the fix: when .versions claims the pinned version but the
// binary on disk reports something else, EnsureCriticalTools must warn and
// fall through to a reinstall instead of trusting the version file — a stale
// .versions entry must never mask an outdated binary.
func TestManager_EnsureCriticalTools_FastPathStaleBinaryReinstalls(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	installer := &shortCircuitStaticInstaller{}
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  installer,
		Logger:     slog.New(slog.DiscardHandler),
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")

	// Masked state: both static binaries exist but are stale (go toolchain
	// stand-ins whose --version output lacks any managed tool version),
	// while .versions already claims the pinned versions.
	for _, name := range []string{uv.Name, rg.Name} {
		if err := copyFile(goBinaryPath(t), mgr.binaryPath(name, StaticBinary), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	versions := ToolVersions{}
	for _, tool := range tools {
		versions[tool.Name] = tool.Version
	}
	if err := WriteVersions(toolsDir, versions); err != nil {
		t.Fatal(err)
	}

	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	if _, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true}); err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	if installer.installCalls != 2 {
		t.Errorf("expected 2 reinstalls for stale binaries, got %d (skips: %d)", installer.installCalls, installer.skipCalls)
	}
	if installer.skipCalls != 0 {
		t.Errorf("expected no destination-exists short-circuits (stale binaries must be removed first), got %d", installer.skipCalls)
	}
	// Both binaries must now report their pinned versions.
	for _, tc := range []struct {
		name string
		spec ToolSpec
	}{{uv.Name, uv}, {rg.Name, rg}} {
		binPath := mgr.binaryPath(tc.name, StaticBinary)
		out := runVersion(t, binPath)
		if !strings.Contains(out, tc.spec.Version) {
			t.Errorf("binary at %s reports %q after reinstall; want version %q", binPath, out, tc.spec.Version)
		}
	}
}

// TestManager_InstallOne_PostInstallVerification covers the fail-closed
// post-install check: when the freshly installed binary does not report the
// pinned version, the tool is reported not Ready, the broken binary is
// removed from disk, and the .versions file stays untouched for the failed
// tool so the next startup retries.
func TestManager_InstallOne_PostInstallVerification(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &shortCircuitStaticInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")

	// The installer writes fake-tool stand-ins; rg's stand-in reports a
	// WRONG version, uv's the pinned one.
	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, "0.0.9")

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true})
	if err != nil {
		t.Fatalf("EnsureCriticalTools returned structural error: %v", err)
	}

	var rgStatus *ToolStatus
	for i := range statuses {
		if statuses[i].Tool.Name == rg.Name {
			rgStatus = &statuses[i]
		}
	}
	if rgStatus == nil {
		t.Fatal("rg status missing from reconciliation results")
	}
	if rgStatus.Ready {
		t.Fatal("rg must not be Ready when the installed binary reports a wrong version")
	}
	if rgStatus.Err == nil || !strings.Contains(rgStatus.Err.Error(), rg.Version) {
		t.Errorf("status error should mention the expected version %q, got: %v", rg.Version, rgStatus.Err)
	}

	// The binary that failed verification must be removed from disk, not
	// left behind to masquerade as a working rg.
	rgPath := mgr.binaryPath(rg.Name, rg.Type)
	if _, statErr := os.Stat(rgPath); statErr == nil {
		t.Error("broken rg binary still on disk after failed post-install verification; it must be removed")
	}

	// Fail-closed: rg must NOT be recorded as installed...
	versions, readErr := ReadVersions(toolsDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got, ok := versions[rg.Name]; ok {
		t.Errorf("rg recorded as installed with version %q despite failed verification; .versions must stay untouched on failure", got)
	}
	// ...while uv, which verified successfully before rg failed, is recorded.
	if got := versions[uv.Name]; got != uv.Version {
		t.Errorf("uv should be recorded as installed, got %q", got)
	}
}

// offlineCacheMissDownload models the production HTTPDownloader behaviour in
// DownloadCacheOnly mode when nothing usable is cached: a fast, deterministic
// failure wrapping ErrCacheUnavailable, with no network I/O.
func offlineCacheMissDownload(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
	return nil, fmt.Errorf("tool %q: %w", tool.Name, ErrCacheUnavailable)
}

// cacheAwareDownload models the production HTTPDownloader cache contract: in
// CacheOnly mode a cached archive file satisfies the request; without one it
// fails exactly like the production downloader.
func cacheAwareDownload(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
	archivePath := filepath.Join(cacheDir, tool.ArchiveName)
	if _, err := os.Stat(archivePath); err != nil {
		return nil, fmt.Errorf("tool %q: %w", tool.Name, ErrCacheUnavailable)
	}
	return &DownloadResult{ToolName: tool.Name, ArchivePath: archivePath}, nil
}

// writeCachedArchives drops a (fake) cached archive for every static-binary
// spec so cache-aware stub downloads succeed offline.
func writeCachedArchives(t *testing.T, cacheDir string, specs ...ToolSpec) {
	t.Helper()
	if err := os.MkdirAll(cacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, spec := range specs {
		if spec.Type != StaticBinary {
			continue
		}
		path := filepath.Join(cacheDir, spec.ArchiveName)
		if err := os.WriteFile(path, []byte("cached archive"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// TestManager_EnsureCriticalTools_OfflineInstallsFromCache verifies the core
// offline guarantee: when the network is unavailable but a valid cached
// archive exists, a version bump still completes during the synchronous
// startup pass — stale binaries are replaced and .versions is updated with
// zero network access.
func TestManager_EnsureCriticalTools_OfflineInstallsFromCache(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(cacheAwareDownload),
		Installer:  &shortCircuitStaticInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")

	// Version bump in progress: stale binaries on disk, .versions records
	// the previous release, and a valid cached archive sits in the cache.
	for _, name := range []string{uv.Name, rg.Name} {
		if err := copyFile(goBinaryPath(t), mgr.binaryPath(name, StaticBinary), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteVersions(toolsDir, ToolVersions{uv.Name: "previous", rg.Name: "previous"}); err != nil {
		t.Fatal(err)
	}
	writeCachedArchives(t, filepath.Join(toolsDir, ".cache"), uv, rg)

	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	versions, readErr := ReadVersions(toolsDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	for _, spec := range []ToolSpec{uv, rg} {
		status := findStatus(t, statuses, spec.Name)
		if !status.Ready || !status.Installed {
			t.Errorf("%s: Ready=%v Installed=%v Err=%v; want a completed offline install from cache",
				spec.Name, status.Ready, status.Installed, status.Err)
		}
		out := runVersion(t, mgr.binaryPath(spec.Name, spec.Type))
		if !strings.Contains(out, spec.Version) {
			t.Errorf("%s reports %q after offline reinstall; want version %q", spec.Name, out, spec.Version)
		}
		if got := versions[spec.Name]; got != spec.Version {
			t.Errorf(".versions %s = %q, want %q", spec.Name, got, spec.Version)
		}
	}
}

// TestManager_EnsureCriticalTools_OfflineKeepsStaleBinaryWhenNoCache verifies
// the no-regression half of the offline contract: when the fast-path probe
// flags a stale binary but no cached archive exists, the failed reinstall
// must leave the existing binary on disk and .versions untouched — an
// offline failure must never leave the machine with less than it had.
func TestManager_EnsureCriticalTools_OfflineKeepsStaleBinaryWhenNoCache(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(offlineCacheMissDownload),
		Installer:  &shortCircuitStaticInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")

	// Masked stale state: binaries exist but report the wrong version while
	// .versions already claims the pinned versions.
	for _, spec := range []ToolSpec{uv, rg} {
		if err := copyFile(goBinaryPath(t), mgr.binaryPath(spec.Name, StaticBinary), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := WriteVersions(toolsDir, ToolVersions{uv.Name: uv.Version, rg.Name: rg.Version}); err != nil {
		t.Fatal(err)
	}

	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools returned structural error: %v", err)
	}

	for _, spec := range []ToolSpec{uv, rg} {
		status := findStatus(t, statuses, spec.Name)
		if status.Ready {
			t.Errorf("%s must not be Ready when the reinstall could not secure replacement bytes", spec.Name)
		}
		if status.Err == nil || !errors.Is(status.Err, ErrCacheUnavailable) {
			t.Errorf("%s status error = %v; want an error wrapping ErrCacheUnavailable", spec.Name, status.Err)
		}
		// The old binary must have survived the failed reinstall.
		if _, statErr := os.Stat(mgr.binaryPath(spec.Name, spec.Type)); statErr != nil {
			t.Errorf("%s binary was removed by a failed offline reinstall: %v", spec.Name, statErr)
		}
	}

	// .versions must be untouched — nothing was actually installed.
	versions, readErr := ReadVersions(toolsDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := versions[uv.Name]; got != uv.Version {
		t.Errorf(".versions uv = %q after failed offline pass, want unchanged %q", got, uv.Version)
	}
	if got := versions[rg.Name]; got != rg.Version {
		t.Errorf(".versions rg = %q after failed offline pass, want unchanged %q", got, rg.Version)
	}
}

// TestManager_EnsureCriticalTools_PerToolIsolation verifies that one tool's
// install failure never blocks the remaining tools: with uv's downloads
// failing and rg satisfiable from cache, the offline pass must still install
// rg and record it — a failing first tool in dependency order must not abort
// the reconciliation loop.
func TestManager_EnsureCriticalTools_PerToolIsolation(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)

	downloader := DownloadFunc(func(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
		if tool.Name == "uv" {
			return nil, errors.New("network unavailable")
		}
		return cacheAwareDownload(ctx, tool, cacheDir, mode, progress)
	})
	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: downloader,
		Installer:  &shortCircuitStaticInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")
	markitdown := toolSpec(t, "markitdown")

	writeCachedArchives(t, filepath.Join(toolsDir, ".cache"), rg)
	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools returned structural error: %v", err)
	}

	uvStatus := findStatus(t, statuses, uv.Name)
	if uvStatus.Ready || uvStatus.Err == nil {
		t.Errorf("uv: Ready=%v Err=%v; want failed status", uvStatus.Ready, uvStatus.Err)
	}
	rgStatus := findStatus(t, statuses, rg.Name)
	if !rgStatus.Ready || !rgStatus.Installed {
		t.Errorf("rg: Ready=%v Installed=%v Err=%v; want installed despite uv failing first",
			rgStatus.Ready, rgStatus.Installed, rgStatus.Err)
	}
	mdStatus := findStatus(t, statuses, markitdown.Name)
	if mdStatus.Ready || mdStatus.Err == nil || !errors.Is(mdStatus.Err, errNeedsNetwork) {
		t.Errorf("markitdown: Ready=%v Err=%v; want deferred status", mdStatus.Ready, mdStatus.Err)
	}

	versions, readErr := ReadVersions(toolsDir)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if got := versions[rg.Name]; got != rg.Version {
		t.Errorf(".versions rg = %q, want %q (installed tool must be recorded)", got, rg.Version)
	}
	for _, name := range []string{uv.Name, markitdown.Name} {
		if got, ok := versions[name]; ok {
			t.Errorf(".versions %s = %q; failed/deferred tools must not be recorded", name, got)
		}
	}
}

// TestManager_EnsureCriticalTools_OfflineDefersPython verifies that a
// Python-package tool that needs installation is deferred (not attempted,
// not destroyed) by the offline pass: the uv bootstrap requires the network,
// and a missing wrapper/venv must be left alone rather than half-rebuilt.
func TestManager_EnsureCriticalTools_OfflineDefersPython(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)

	mgr := &Manager{
		ToolsDir:   toolsDir,
		BinDir:     binDir,
		PythonDir:  pythonDir,
		Downloader: DownloadFunc(stubDownload),
		Installer:  &stubInstaller{},
		Logger:     slog.New(slog.DiscardHandler),
	}

	markitdown := toolSpec(t, "markitdown")
	// Fresh machine: no .versions at all — every tool needs installing.
	setFakeToolVersion(t, "uv", toolSpec(t, "uv").Version)
	setFakeToolVersion(t, "rg", toolSpec(t, "rg").Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools returned structural error: %v", err)
	}

	status := findStatus(t, statuses, markitdown.Name)
	if status.Ready {
		t.Fatal("markitdown must not be Ready in the offline pass")
	}
	if status.Err == nil || !errors.Is(status.Err, errNeedsNetwork) {
		t.Fatalf("markitdown status error = %v; want errNeedsNetwork", status.Err)
	}
	// The venv must not have been touched or created by the offline pass.
	if _, statErr := os.Stat(filepath.Join(pythonDir, "venv")); !os.IsNotExist(statErr) {
		t.Errorf("offline pass created or removed the venv: %v", statErr)
	}
}

// findStatus returns the reconciliation status for the named tool.
func findStatus(t *testing.T, statuses []ToolStatus, name string) ToolStatus {
	t.Helper()
	for _, s := range statuses {
		if s.Tool.Name == name {
			return s
		}
	}
	t.Fatalf("no reconciliation status for tool %q", name)
	return ToolStatus{}
}

// runVersion executes the binary at path with --version and returns its
// combined output. Deliberately independent of the manager's own probe helper
// so the regression tests exercise the observable on-disk result and compile
// against both pre-fix and post-fix code.
func runVersion(t *testing.T, path string) string {
	t.Helper()
	out, err := exec.CommandContext(context.Background(), path, "--version").CombinedOutput() //nolint:gosec // test fixture path
	if err != nil {
		t.Logf("runVersion(%s): %v (output: %s)", path, err, out)
	}
	return string(out)
}

// TestTruncForLog covers the log-echo truncation helper: short input passes
// through untouched, long input is cut at the cap plus the marker, and a cut
// landing mid-rune backs up to a UTF-8 boundary so logs stay valid UTF-8.
func TestTruncForLog(t *testing.T) {
	if got := truncForLog("ok"); got != "ok" {
		t.Errorf("truncForLog(%q) = %q, want unchanged", "ok", got)
	}

	longASCII := strings.Repeat("a", maxProbeLogBytes+10)
	got := truncForLog(longASCII)
	wantLen := maxProbeLogBytes + len("…(truncated)")
	if len(got) != wantLen || !strings.HasSuffix(got, "…(truncated)") {
		t.Errorf("truncForLog(long ASCII) = %d bytes, suffix %q; want %d bytes with %q suffix",
			len(got), got[len(got)-12:], wantLen, "…(truncated)")
	}

	// The cut lands in the middle of the 3-byte '★' rune; the result must
	// back up to the rune boundary instead of emitting invalid UTF-8.
	midRune := strings.Repeat("a", maxProbeLogBytes-1) + "★" + strings.Repeat("b", 10)
	if got := truncForLog(midRune); !utf8.ValidString(got) {
		t.Errorf("truncForLog(mid-rune cut) produced invalid UTF-8: %q", got)
	}
}

// ── Stubs for testing ──────────────────────────────────────────────────────

func stubDownload(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
	return &DownloadResult{ToolName: tool.Name, ArchivePath: "/fake/path", Downloaded: false}, nil
}

func failingDownload(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
	return nil, errors.New("network unavailable")
}

type stubInstaller struct{}

// InstallStaticBinary writes a real fake-tool stand-in binary (see TestMain)
// so post-install version verification can execute it; the version it reports
// comes from TOOLMANAGER_TEST_VERSION_<NAME>, pinned by the test.
func (s *stubInstaller) InstallStaticBinary(archivePath string, tool ToolSpec, binDir string) (*InstallResult, error) {
	dst := filepath.Join(binDir, tool.BinName)
	if runtime.GOOS == "windows" {
		dst += ".exe"
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return nil, err
	}
	if err := copySelfBinaryTo(dst); err != nil {
		return nil, err
	}
	return &InstallResult{ToolName: tool.Name, BinPath: dst, Installed: true}, nil
}

func (s *stubInstaller) InstallPythonPackage(ctx context.Context, tool ToolSpec, toolsDir, binDir string, step func(detail string)) (*InstallResult, error) { //nolint:gocritic // must match Installer interface
	return &InstallResult{ToolName: tool.Name, BinPath: filepath.Join(binDir, tool.BinName), Installed: true}, nil
}

// shortCircuitStaticInstaller models the production FSInstaller behaviour
// that caused the incident: it refuses to overwrite an existing destination
// binary (Installed=false, file untouched). When the destination is absent it
// installs a fake-tool stand-in binary. Counters let tests assert whether a
// reinstall really happened.
type shortCircuitStaticInstaller struct {
	installCalls int // InstallStaticBinary calls that wrote a binary
	skipCalls    int // InstallStaticBinary calls short-circuited by dst-exists
}

func (s *shortCircuitStaticInstaller) InstallStaticBinary(archivePath string, tool ToolSpec, binDir string) (*InstallResult, error) {
	dst := filepath.Join(binDir, tool.BinName)
	if runtime.GOOS == "windows" {
		dst += ".exe"
	}
	if _, err := os.Stat(dst); err == nil {
		s.skipCalls++
		return &InstallResult{ToolName: tool.Name, BinPath: dst, Installed: false}, nil
	}
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		return nil, err
	}
	if err := copySelfBinaryTo(dst); err != nil {
		return nil, err
	}
	s.installCalls++
	return &InstallResult{ToolName: tool.Name, BinPath: dst, Installed: true}, nil
}

func (s *shortCircuitStaticInstaller) InstallPythonPackage(ctx context.Context, tool ToolSpec, toolsDir, binDir string, step func(detail string)) (*InstallResult, error) { //nolint:gocritic // must match Installer interface
	return &InstallResult{ToolName: tool.Name, BinPath: filepath.Join(binDir, tool.BinName), Installed: true}, nil
}

// TestVenvPythonPath probes the exported venv-interpreter lookup against the
// managed layout this package owns: <toolsDir>/python/venv/{bin/python3 on
// Unix, Scripts/python.exe on Windows}. Missing venv must return "".
func TestVenvPythonPath(t *testing.T) {
	toolsDir, _, _ := makeTestDirs(t)

	// Missing venv → empty path.
	if got := VenvPythonPath(toolsDir); got != "" {
		t.Errorf("VenvPythonPath(missing venv) = %q, want \"\"", got)
	}

	// Platform-correct interpreter inside the venv.
	var rel string
	if runtime.GOOS == "windows" {
		rel = filepath.Join("python", "venv", "Scripts", "python.exe")
	} else {
		rel = filepath.Join("python", "venv", "bin", "python3")
	}
	interp := filepath.Join(toolsDir, rel)
	if err := os.MkdirAll(filepath.Dir(interp), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(interp, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := VenvPythonPath(toolsDir)
	if got == "" {
		t.Fatal("VenvPythonPath returned \"\" for an existing venv interpreter")
	}
	if filepath.Clean(got) != filepath.Clean(interp) {
		t.Errorf("VenvPythonPath = %q, want %q", got, interp)
	}
}

// ── Install progress protocol ──────────────────────────────────────────────

// progressRecorder collects ToolProgress reports in emission order.
type progressRecorder struct {
	events []ToolProgress
	// timeline interleaves progress markers ("tool stage") with fake-I/O
	// markers ("io <what> <tool>") in emission order, so tests can pin that
	// an attempt-start precedes the I/O it announces.
	timeline []string
}

func (r *progressRecorder) callback(p ToolProgress) {
	r.events = append(r.events, p)
	r.timeline = append(r.timeline, p.Tool+" "+p.Stage)
}

// mark records a fake-I/O boundary in the shared timeline.
func (r *progressRecorder) mark(label string) { r.timeline = append(r.timeline, label) }

// stages returns the stage sequence reported for one tool.
func (r *progressRecorder) stages(tool string) []string {
	var out []string
	for _, p := range r.events {
		if p.Tool == tool {
			out = append(out, p.Stage)
		}
	}
	return out
}

// last returns the final report for one tool.
func (r *progressRecorder) last(tool string) ToolProgress {
	var found ToolProgress
	for _, p := range r.events {
		if p.Tool == tool {
			found = p
		}
	}
	return found
}

// stepReportingInstaller models a Python bootstrap that announces its
// sub-steps like the production FSInstaller does; rec (optional) receives an
// io boundary marker when the bootstrap work begins.
type stepReportingInstaller struct {
	stubInstaller
	rec *progressRecorder
}

func (s *stepReportingInstaller) InstallPythonPackage(ctx context.Context, tool ToolSpec, toolsDir, binDir string, step func(detail string)) (*InstallResult, error) { //nolint:gocritic // must match Installer interface
	if s.rec != nil {
		s.rec.mark("io bootstrap " + tool.Name)
	}
	step(DetailInterpreter)
	step(DetailVenv)
	step(DetailPackages)
	return &InstallResult{ToolName: tool.Name, BinPath: filepath.Join(binDir, tool.BinName), Installed: true}, nil
}

// TestManager_InstallProgress_OfflineCacheInstall pins the progress protocol
// of a cached offline install: every static attempt opens with an
// indeterminate download 0/0 attempt-start BEFORE the cache probe I/O (a
// cache hit transfers no bytes), then extract → verify → done; a Python tool
// deferred to the network pass emits exactly its python_bootstrap attempt-start
// and NO terminal event — a deferral is not a failure and the network pass
// owns that tool's outcome, so the line stays indeterminate until then.
func TestManager_InstallProgress_OfflineCacheInstall(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := &progressRecorder{}
	mgr := &Manager{
		ToolsDir:  toolsDir,
		BinDir:    binDir,
		PythonDir: pythonDir,
		Downloader: DownloadFunc(func(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
			rec.mark("io cache-probe " + tool.Name)
			return cacheAwareDownload(ctx, tool, cacheDir, mode, progress)
		}),
		Installer:        &stubInstaller{},
		Logger:           slog.New(slog.DiscardHandler),
		ProgressCallback: rec.callback,
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")
	writeCachedArchives(t, filepath.Join(toolsDir, ".cache"), uv, rg)
	if err := WriteVersions(toolsDir, ToolVersions{uv.Name: "previous", rg.Name: "previous"}); err != nil {
		t.Fatal(err)
	}
	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}
	for _, spec := range []ToolSpec{uv, rg} {
		if status := findStatus(t, statuses, spec.Name); !status.Ready {
			t.Fatalf("%s: not Ready after offline cache install: %v", spec.Name, status.Err)
		}
		want := []string{StageDownload, StageExtract, StageVerify, StageDone}
		if got := rec.stages(spec.Name); !slices.Equal(got, want) {
			t.Errorf("%s progress stages = %q, want %q", spec.Name, got, want)
		}
		if p := rec.last(spec.Name); p.Stage != StageDone || p.Error != "" {
			t.Errorf("%s final report = %+v, want a clean done", spec.Name, p)
		}
		// The attempt-start precedes the cache probe: the line exists before
		// any I/O of the attempt.
		startAt := slices.Index(rec.timeline, spec.Name+" "+StageDownload)
		ioAt := slices.Index(rec.timeline, "io cache-probe "+spec.Name)
		if startAt < 0 || ioAt < 0 || startAt > ioAt {
			t.Errorf("%s attempt-start timeline index = %d, cache-probe I/O index = %d; want the attempt-start first",
				spec.Name, startAt, ioAt)
		}
	}

	// markitdown is deferred to the network pass: exactly one attempt-start,
	// no terminal verdict — the deferral silence is wire-wide except for the
	// attempt-start line the network pass will overwrite.
	got := rec.stages("markitdown")
	if !slices.Equal(got, []string{StagePythonBootstrap}) {
		t.Errorf("markitdown offline progress = %q, want exactly [%q] (attempt-start, no terminal event)", got, StagePythonBootstrap)
	}
	for _, p := range rec.events {
		if p.Tool != "markitdown" {
			continue
		}
		if p.BytesDone != 0 || p.BytesTotal != 0 || p.Detail != "" || p.Error != "" {
			t.Errorf("markitdown attempt-start = %+v, want a bare indeterminate 0/0 report", p)
		}
	}
}

// TestManager_InstallProgress_OfflineCacheMiss pins the first-run offline
// cache-miss protocol — the canonical splash scenario (fresh machine or a
// post-bump archive cleanup: NeedsInstall returns everything, nothing is
// cached). A static binary failing with ErrCacheUnavailable on the offline
// pass is a DEFERRAL to the network pass, not a failure: each deferred tool
// announces exactly one indeterminate attempt-start (download 0/0 for the
// static binaries, python_bootstrap for the Python tool) and NO terminal
// event (in particular no false failed verdict the splash would render) —
// the line stays indeterminate until the network pass owns it — while the
// statuses still report not-Ready with the ErrCacheUnavailable cause.
func TestManager_InstallProgress_OfflineCacheMiss(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := &progressRecorder{}
	mgr := &Manager{
		ToolsDir:         toolsDir,
		BinDir:           binDir,
		PythonDir:        pythonDir,
		Downloader:       DownloadFunc(offlineCacheMissDownload),
		Installer:        &stubInstaller{},
		Logger:           slog.New(slog.DiscardHandler),
		ProgressCallback: rec.callback,
	}

	// First run: nothing installed, nothing cached, network off.
	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: false})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	// Statuses carry the deferral cause — the suppression is wire-only.
	for _, name := range []string{"uv", "rg"} {
		status := findStatus(t, statuses, name)
		if status.Ready {
			t.Fatalf("%s: must not be Ready on an offline cache miss", name)
		}
		if status.Err == nil || !errors.Is(status.Err, ErrCacheUnavailable) {
			t.Errorf("%s status error = %v; want an error wrapping ErrCacheUnavailable", name, status.Err)
		}
		if status.Installed {
			t.Errorf("%s: must not be recorded as Installed on a cache miss", name)
		}
	}
	md := findStatus(t, statuses, "markitdown")
	if md.Ready || md.Err == nil || !errors.Is(md.Err, errNeedsNetwork) {
		t.Errorf("markitdown status = %+v; want not-Ready deferred with errNeedsNetwork", md)
	}

	// The offline pass announces every deferred tool with exactly one bare
	// attempt-start and nothing else: no terminal verdicts, no partial
	// stages — the network pass owns the terminal outcome.
	wantAttempt := map[string]string{
		"uv":         StageDownload,
		"rg":         StageDownload,
		"markitdown": StagePythonBootstrap,
	}
	if len(rec.events) != len(wantAttempt) {
		t.Errorf("offline cache-miss progress = %+v, want exactly one attempt-start per deferred tool (%d events)", rec.events, len(wantAttempt))
	}
	gotByTool := map[string][]ToolProgress{}
	for _, p := range rec.events {
		gotByTool[p.Tool] = append(gotByTool[p.Tool], p)
	}
	for name, stage := range wantAttempt {
		evs := gotByTool[name]
		if len(evs) != 1 || evs[0].Stage != stage {
			t.Errorf("%s offline events = %+v, want exactly one %q attempt-start", name, evs, stage)
			continue
		}
		if p := evs[0]; p.BytesDone != 0 || p.BytesTotal != 0 || p.Detail != "" || p.Error != "" {
			t.Errorf("%s attempt-start = %+v, want a bare indeterminate 0/0 report", name, p)
		}
	}
	for _, p := range rec.events {
		if p.Stage == StageDone || p.Stage == StageFailed || p.Stage == StageExtract || p.Stage == StageVerify {
			t.Errorf("deferred tool %s emitted terminal/partial stage %q on the offline pass", p.Tool, p.Stage)
		}
	}
}

// TestDeferredToNetworkPass pins the deferral predicate's truth table,
// especially the AllowNetwork guard on the ErrCacheUnavailable arm: only an
// offline pass (AllowNetwork=false) may treat a static-binary cache miss as a
// deferral — the deciding network pass has nothing later to defer to, so the
// same error there stays a failure. DownloadOnline never yields
// ErrCacheUnavailable today; the guard is belt-and-braces against future
// Downloader drift, and this table is what keeps it from being "simplified"
// away. errNeedsNetwork is a deferral regardless of the pass (the manager
// only produces it offline, but the predicate does not re-derive that).
func TestDeferredToNetworkPass(t *testing.T) {
	cacheMiss := fmt.Errorf("tool %q: %w", "uv", ErrCacheUnavailable)
	pyDefer := fmt.Errorf("tool %q: %w", "markitdown", errNeedsNetwork)
	tests := []struct {
		name       string
		installErr error
		allowNet   bool
		want       bool
	}{
		{"python deferral on the offline pass", pyDefer, false, true},
		{"python deferral regardless of the pass", pyDefer, true, true},
		{"static cache miss on the offline pass is a deferral", cacheMiss, false, true},
		{"static cache miss on the deciding network pass is a failure", cacheMiss, true, false},
		{"unrelated failure on the offline pass is a failure", errors.New("network unavailable"), false, false},
		{"unrelated failure on the network pass is a failure", errors.New("network unavailable"), true, false},
		{"nil error is not a deferral", nil, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := deferredToNetworkPass(tt.installErr, EnsureOptions{AllowNetwork: tt.allowNet}); got != tt.want {
				t.Errorf("deferredToNetworkPass(%v, AllowNetwork=%t) = %t, want %t", tt.installErr, tt.allowNet, got, tt.want)
			}
		})
	}
}

// TestManager_InstallProgress_NetworkPassCacheMissIsFailure pins the wire
// consequence of the AllowNetwork guard: on the deciding network pass a
// static binary failing with ErrCacheUnavailable is a FAILURE whose failed
// verdict reaches the splash — the offline cache-miss deferral semantics must
// not leak into the pass that owns the terminal outcome. offlineCacheMissDownload
// models the Downloader-drift scenario deterministically, with no network I/O.
func TestManager_InstallProgress_NetworkPassCacheMissIsFailure(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := &progressRecorder{}
	mgr := &Manager{
		ToolsDir:         toolsDir,
		BinDir:           binDir,
		PythonDir:        pythonDir,
		Downloader:       DownloadFunc(offlineCacheMissDownload),
		Installer:        &stubInstaller{},
		Logger:           slog.New(slog.DiscardHandler),
		ProgressCallback: rec.callback,
	}

	statuses, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true})
	if err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	for _, name := range []string{"uv", "rg"} {
		status := findStatus(t, statuses, name)
		if status.Ready {
			t.Fatalf("%s: must not be Ready after a failed network-pass install", name)
		}
		if status.Err == nil || !errors.Is(status.Err, ErrCacheUnavailable) {
			t.Errorf("%s status error = %v; want an error wrapping ErrCacheUnavailable", name, status.Err)
		}
		p := rec.last(name)
		if p.Stage != StageFailed {
			t.Errorf("%s final stage = %q, want %q (no deferral past the deciding pass)", name, p.Stage, StageFailed)
		}
		if !strings.Contains(p.Error, ErrCacheUnavailable.Error()) {
			t.Errorf("%s failed report carries error %q, want the ErrCacheUnavailable cause", name, p.Error)
		}
	}

	// The Python tool is owned by this same pass and still completes.
	if got := rec.stages("markitdown"); !slices.Equal(got, []string{StagePythonBootstrap, StageDone}) {
		t.Errorf("markitdown progress stages = %q, want [%q %q]", got, StagePythonBootstrap, StageDone)
	}
}

// TestManager_InstallProgress_NetworkPass pins the progress protocol of the
// blocking network pass: an indeterminate attempt-start opening every
// attempt before its I/O (download for static binaries, python_bootstrap for
// Python), byte-carrying transfer events, a failing install ending in failed
// with a truncated cause, and the Python bootstrap announcing its sub-steps
// before a terminal done.
func TestManager_InstallProgress_NetworkPass(t *testing.T) {
	toolsDir, binDir, pythonDir := makeTestDirs(t)
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}

	rec := &progressRecorder{}
	downloader := DownloadFunc(func(ctx context.Context, tool ToolSpec, cacheDir string, mode DownloadMode, progress func(int64, int64)) (*DownloadResult, error) {
		rec.mark("io download " + tool.Name)
		if tool.Name == "uv" {
			return nil, errors.New("network unavailable")
		}
		progress(50, 100) // a real transfer reports bytes before finishing
		return &DownloadResult{ToolName: tool.Name, ArchivePath: filepath.Join(cacheDir, tool.ArchiveName), Downloaded: true}, nil
	})
	mgr := &Manager{
		ToolsDir:         toolsDir,
		BinDir:           binDir,
		PythonDir:        pythonDir,
		Downloader:       downloader,
		Installer:        &stepReportingInstaller{stubInstaller: stubInstaller{}, rec: rec},
		Logger:           slog.New(slog.DiscardHandler),
		ProgressCallback: rec.callback,
	}

	uv := toolSpec(t, "uv")
	rg := toolSpec(t, "rg")
	setFakeToolVersion(t, uv.Name, uv.Version)
	setFakeToolVersion(t, rg.Name, rg.Version)

	if _, err := mgr.EnsureCriticalTools(context.Background(), EnsureOptions{AllowNetwork: true}); err != nil {
		t.Fatalf("EnsureCriticalTools failed: %v", err)
	}

	// rg: the indeterminate attempt-start download 0/0 opens the attempt
	// before any I/O, then byte-carrying transfer events, then the terminal
	// sequence.
	wantRG := []string{StageDownload, StageDownload, StageExtract, StageVerify, StageDone}
	if got := rec.stages(rg.Name); !slices.Equal(got, wantRG) {
		t.Errorf("rg progress stages = %q, want %q", got, wantRG)
	}
	var dlEvents []ToolProgress
	for _, p := range rec.events {
		if p.Tool == rg.Name && p.Stage == StageDownload {
			dlEvents = append(dlEvents, p)
		}
	}
	if len(dlEvents) != 2 {
		t.Fatalf("rg download reports = %d, want 2 (attempt-start + byte event)", len(dlEvents))
	}
	if first := dlEvents[0]; first.BytesDone != 0 || first.BytesTotal != 0 {
		t.Errorf("rg attempt-start = %d/%d, want a bare indeterminate 0/0", first.BytesDone, first.BytesTotal)
	}
	dl := dlEvents[1]
	if dl.BytesDone != 50 || dl.BytesTotal != 100 {
		t.Errorf("rg download report = %d/%d, want 50/100", dl.BytesDone, dl.BytesTotal)
	}
	// The attempt-start precedes the download I/O for every static tool.
	for _, name := range []string{uv.Name, rg.Name} {
		startAt := slices.Index(rec.timeline, name+" "+StageDownload)
		ioAt := slices.Index(rec.timeline, "io download "+name)
		if startAt < 0 || ioAt < 0 || startAt > ioAt {
			t.Errorf("%s attempt-start timeline index = %d, download I/O index = %d; want the attempt-start first",
				name, startAt, ioAt)
		}
	}

	// uv: the failed install ends in failed and carries the cause.
	p := rec.last(uv.Name)
	if p.Stage != StageFailed {
		t.Errorf("uv final stage = %q, want %q", p.Stage, StageFailed)
	}
	if !strings.Contains(p.Error, "network unavailable") {
		t.Errorf("uv failed report carries error %q, want the download cause", p.Error)
	}

	// markitdown: bootstrap sub-steps in order, then done.
	var gotDetail []string
	var stages []string
	for _, e := range rec.events {
		if e.Tool != "markitdown" {
			continue
		}
		stages = append(stages, e.Stage)
		if e.Detail != "" {
			gotDetail = append(gotDetail, e.Detail)
		}
	}
	wantStages := []string{StagePythonBootstrap, StagePythonBootstrap, StagePythonBootstrap, StagePythonBootstrap, StageDone}
	if !slices.Equal(stages, wantStages) {
		t.Errorf("markitdown progress stages = %q, want %q", stages, wantStages)
	}
	wantDetail := []string{DetailInterpreter, DetailVenv, DetailPackages}
	if !slices.Equal(gotDetail, wantDetail) {
		t.Errorf("markitdown bootstrap details = %q, want %q", gotDetail, wantDetail)
	}
	// The attempt-start python_bootstrap precedes the bootstrap I/O.
	startAt := slices.Index(rec.timeline, "markitdown "+StagePythonBootstrap)
	ioAt := slices.Index(rec.timeline, "io bootstrap markitdown")
	if startAt < 0 || ioAt < 0 || startAt > ioAt {
		t.Errorf("markitdown attempt-start timeline index = %d, bootstrap I/O index = %d; want the attempt-start first",
			startAt, ioAt)
	}
}
