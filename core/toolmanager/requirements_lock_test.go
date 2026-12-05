package toolmanager

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// stepRecorder returns an InstallPythonPackage step callback appending each
// reported sub-step to dst, so tests can assert the bootstrap sequence.
func stepRecorder(dst *[]string) func(detail string) {
	return func(detail string) {
		*dst = append(*dst, detail)
	}
}

var (
	pinLineRe  = regexp.MustCompile(`^([A-Za-z0-9_.-]+)==([A-Za-z0-9.+!_-]+)(?:\s*;[^\\]+)?\s*\\$`)
	hashLineRe = regexp.MustCompile(`^--hash=sha256:[0-9a-f]{64}(?: \\)?$`)
)

func TestMarkitdownLock_FullyPinned(t *testing.T) {
	tool := toolSpec(t, "markitdown")
	pinned, markitdown := 0, false
	pendingHashes := false
	for line := range strings.SplitSeq(markitdownLock, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if pendingHashes {
			if !hashLineRe.MatchString(line) {
				t.Fatalf("expected a SHA256 hash, got %q", line)
			}
			pendingHashes = strings.HasSuffix(line, `\`)
			continue
		}
		m := pinLineRe.FindStringSubmatch(line)
		if m == nil {
			t.Fatalf("expected an exact pin with a hash continuation, got %q", line)
		}
		pendingHashes = true
		pinned++
		if m[1] == tool.Name {
			markitdown = true
			if m[2] != tool.Version {
				t.Errorf("lock pins %s==%s, want %s", m[1], m[2], tool.Version)
			}
		}
	}
	if pendingHashes || !markitdown || pinned < 46 {
		t.Errorf("incomplete lock: pins=%d, markitdown=%t, unfinished hash continuation=%t", pinned, markitdown, pendingHashes)
	}
}

// TestWriteRequirementsLock covers lock materialization: the embedded lock is
// written byte-exact to <toolsDir>/<name>-lock.txt, and a tool without a lock
// returns "" (PipSpec fallback) without touching the filesystem.
func TestWriteRequirementsLock(t *testing.T) {
	t.Run("writes lock content", func(t *testing.T) {
		toolsDir := t.TempDir()
		tool := ToolSpec{Name: "fake", RequirementsLock: "a==1.0.0\nb==2.0.0\n"}

		got, err := writeRequirementsLock(tool, toolsDir)
		if err != nil {
			t.Fatal(err)
		}
		want := filepath.Join(toolsDir, "fake-lock.txt")
		if got != want {
			t.Fatalf("writeRequirementsLock = %q, want %q", got, want)
		}
		content, err := os.ReadFile(got)
		if err != nil {
			t.Fatal(err)
		}
		if string(content) != tool.RequirementsLock {
			t.Errorf("lock file content = %q, want %q", content, tool.RequirementsLock)
		}
	})

	t.Run("empty lock means fallback", func(t *testing.T) {
		toolsDir := t.TempDir()
		tool := ToolSpec{Name: "nolock", PipSpec: "nolock==1.0"}

		got, err := writeRequirementsLock(tool, toolsDir)
		if err != nil {
			t.Fatal(err)
		}
		if got != "" {
			t.Errorf("writeRequirementsLock = %q, want empty for a lock-less tool", got)
		}
		entries, err := os.ReadDir(toolsDir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 0 {
			t.Errorf("toolsDir not empty after fallback: %d entries", len(entries))
		}
	})
}

// TestPipInstallArgs verifies the argument construction: a materialized lock
// installs via `-r <lock>` (exact audited pins); its absence falls back to the
// floating PipSpec.
func TestPipInstallArgs(t *testing.T) {
	t.Run("lock takes precedence", func(t *testing.T) {
		got := pipInstallArgs("/venv/bin/python3", "/tools/fake-lock.txt", "fake[all]==1.0")
		want := []string{"pip", "install", "--python", "/venv/bin/python3", "--require-hashes", "--only-binary", ":all:", "--no-python-downloads", "--default-index", "https://pypi.org/simple", "-r", "/tools/fake-lock.txt"}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("pipInstallArgs = %v, want %v", got, want)
		}
	})

	t.Run("falls back to PipSpec", func(t *testing.T) {
		got := pipInstallArgs("/venv/bin/python3", "", "fake[all]==1.0")
		want := []string{"pip", "install", "--python", "/venv/bin/python3", "fake[all]==1.0"}
		if strings.Join(got, "\x00") != strings.Join(want, "\x00") {
			t.Errorf("pipInstallArgs = %v, want %v", got, want)
		}
		for _, a := range got {
			if a == "-r" {
				t.Error("fallback args must not contain -r")
			}
		}
	})
}

// fakeUVScript emits a POSIX sh script that mimics the three uv invocations
// InstallPythonPackage performs: `uv python install`, `uv venv`, and
// `uv pip install`. Every invocation is appended (args, one line each) to the
// file named by $C0WRK_UV_CALL_LOG; the python/venv variants create the on-disk
// layout findPythonInDir expects for a managed install and a venv.
const fakeUVScript = `#!/bin/sh
printf '%s\n' "$*" >> "$C0WRK_UV_CALL_LOG"
if [ "$1" = "python" ]; then
  dir=""
  prev=""
  for a in "$@"; do
    if [ "$prev" = "--install-dir" ]; then dir="$a"; fi
    prev="$a"
  done
  key="${C0WRK_UV_PYTHON_KEY:-cpython-3.12.1-test}"
  mkdir -p "$dir/$key/bin"
  printf '#!/bin/sh\nexit 0\n' > "$dir/$key/bin/python3"
  chmod +x "$dir/$key/bin/python3"
elif [ "$1" = "venv" ]; then
  venv="$2"
  mkdir -p "$venv/bin"
  printf '#!/bin/sh\nexit 0\n' > "$venv/bin/python3"
  chmod +x "$venv/bin/python3"
  prev=""
  for a in "$@"; do
    if [ "$prev" = "--python" ]; then base="$a"; fi
    prev="$a"
  done
  printf 'home = %s\nversion_info = 3.12.16\ninclude-system-site-packages = false\n' "$(cd "$(dirname "$base")" && pwd -P)" > "$venv/pyvenv.cfg"
fi
exit 0
`

// setupFakeUV creates toolsDir/bin/uv as the fake script and returns the path
// of the call log it will append to.
func setupFakeUV(t *testing.T, toolsDir string) string {
	t.Helper()
	binDir := filepath.Join(toolsDir, "bin")
	if err := os.MkdirAll(binDir, 0o755); err != nil {
		t.Fatal(err)
	}
	uvBin := filepath.Join(binDir, "uv")
	if err := os.WriteFile(uvBin, []byte(fakeUVScript), 0o755); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(t.TempDir(), "uv-calls.log")
	t.Setenv("C0WRK_UV_CALL_LOG", logPath)
	return logPath
}

// TestInstallPythonPackage_UsesRequirementsLock exercises the real
// FSInstaller.InstallPythonPackage against a fake uv binary and asserts the
// lock install path end-to-end: the embedded lock is materialized at
// <toolsDir>/markitdown-lock.txt and the `uv pip install` invocation consumes
// it via `-r` instead of the floating PipSpec.
//
// The fake uv is a POSIX sh script, so this test is skipped on Windows (the
// production .cmd shim differs; CI exercises Linux/macOS only).
func TestInstallPythonPackage_UsesRequirementsLock(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake uv is a POSIX sh script; Windows would need a .cmd shim")
	}

	toolsDir := t.TempDir()
	logPath := setupFakeUV(t, toolsDir)
	binDir := filepath.Join(toolsDir, "bin")

	tools, err := ManagedTools(nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool ToolSpec
	for _, ts := range tools {
		if ts.Name == "markitdown" {
			tool = ts
			break
		}
	}
	if tool.Name == "" {
		t.Fatal("markitdown not found in ManagedTools(nil)")
	}

	t.Setenv("C0WRK_UV_PYTHON_KEY", tool.pythonPin.key)

	var steps []string
	res, err := NewFSInstaller().InstallPythonPackage(context.Background(), tool, toolsDir, binDir, stepRecorder(&steps))
	if err != nil {
		t.Fatalf("InstallPythonPackage: %v", err)
	}
	if !res.Installed {
		t.Fatal("expected Installed=true for a fresh install")
	}
	if _, err := os.Stat(res.BinPath); err != nil {
		t.Errorf("wrapper not created at %s: %v", res.BinPath, err)
	}
	// The three bootstrap sub-steps are announced in execution order — the
	// splash renders them as live sub-stage labels.
	wantSteps := []string{DetailInterpreter, DetailVenv, DetailPackages}
	if !slices.Equal(steps, wantSteps) {
		t.Errorf("bootstrap sub-steps = %q, want %q", steps, wantSteps)
	}

	// The lock must be materialized in toolsDir with byte-exact content.
	lockPath := filepath.Join(toolsDir, "markitdown-lock.txt")
	content, err := os.ReadFile(lockPath)
	if err != nil {
		t.Fatalf("requirements lock not materialized: %v", err)
	}
	if string(content) != markitdownLock {
		t.Error("materialized lock content differs from the embedded lock")
	}

	// The `uv pip install` invocation (last logged call) must use -r <lock>.
	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(calls) != 3 {
		t.Fatalf("expected 3 uv calls (python install, venv, pip install), got %d: %q", len(calls), calls)
	}
	for _, flag := range []string{"--no-config", "--no-cache", "--python-downloads-json-url file:", "--no-registry", "--no-bin"} {
		if !strings.Contains(calls[0], flag) {
			t.Errorf("Python install call %q lacks %s", calls[0], flag)
		}
	}
	if !strings.Contains(calls[1], "--offline --no-python-downloads --python "+tool.pythonPin.interpreter(filepath.Join(toolsDir, "python"))) {
		t.Errorf("venv call %q did not use pinned interpreter offline", calls[1])
	}
	pipCall := calls[2]
	if !strings.HasPrefix(pipCall, "pip install") {
		t.Fatalf("last call is not a pip install: %q", pipCall)
	}
	if !strings.Contains(pipCall, "-r "+lockPath) {
		t.Errorf("pip call does not install from the lock via -r: %q", pipCall)
	}
	if strings.Contains(pipCall, tool.PipSpec) {
		t.Errorf("pip call must not use the floating PipSpec when a lock exists: %q", pipCall)
	}
}

// TestInstallPythonPackage_FallsBackToPipSpec verifies the documented
// fallback: a PythonPackage tool with an empty RequirementsLock installs from
// its floating PipSpec (no -r, no lock file written).
func TestInstallPythonPackage_FallsBackToPipSpec(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fake uv is a POSIX sh script; Windows would need a .cmd shim")
	}

	toolsDir := t.TempDir()
	logPath := setupFakeUV(t, toolsDir)
	binDir := filepath.Join(toolsDir, "bin")

	tool := ToolSpec{
		Name:          "lockless",
		BinName:       "lockless",
		PipSpec:       "lockless==1.0",
		PythonVersion: "3.12",
	}

	res, err := NewFSInstaller().InstallPythonPackage(context.Background(), tool, toolsDir, binDir, nil)
	if err != nil {
		t.Fatalf("InstallPythonPackage: %v", err)
	}
	if !res.Installed {
		t.Fatal("expected Installed=true for a fresh install")
	}
	if _, err := os.Stat(filepath.Join(toolsDir, "lockless-lock.txt")); err == nil {
		t.Error("no lock file should be written for a lock-less tool")
	}

	log, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	calls := strings.Split(strings.TrimSpace(string(log)), "\n")
	if len(calls) != 3 {
		t.Fatalf("expected 3 uv calls, got %d: %q", len(calls), calls)
	}
	pipCall := calls[2]
	if !strings.Contains(pipCall, "lockless==1.0") {
		t.Errorf("pip call must fall back to the floating PipSpec: %q", pipCall)
	}
	if strings.Contains(pipCall, "-r") {
		t.Errorf("pip call must not use -r without a lock: %q", pipCall)
	}
}
