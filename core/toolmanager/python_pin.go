package toolmanager

import (
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/v0lka/fl1nt/safeio"
)

const markitdownPythonVersion = "3.12.16"
const markitdownPythonBuild = "20261201"

//go:embed markitdown_python.json
var markitdownPythonManifest []byte

// pythonPin is one pinned CPython build for the managed markitdown venv. The
// same build carries two distinct names:
//
//   - key is the python-build-standalone DOWNLOAD key: the entry name in
//     markitdown_python.json and the name uv resolves through
//     `--python-downloads-json-url`, e.g. cpython-3.12.16-darwin-aarch64-none.
//   - installKey is the directory uv 0.13.13 creates for that download under
//     the install root: `installation_dir.join(key)` in
//     crates/uv-python-managed/src/downloads.rs (fetch_from_url), where the
//     key's Display (uv-python-types PythonInstallationKey) ends in the
//     Platform `{os}-{arch}-{libc}` and Os renders Darwin as "macos"
//     (crates/uv-platform/src/os.rs) — so the build above lands in
//     cpython-3.12.16-macos-aarch64-none on disk. interpreter() must use this
//     name: the download key names a directory uv never creates.
//
// Both names are explicit columns of pythonPlatforms, never derived from each
// other by string replacement. Bumping the uv pin or a Python pin requires
// re-checking the install naming against the pinned uv source and the
// per-platform table in python_pin_test.go.
type pythonPin struct {
	key        string
	installKey string
	build      string
	sha256     string
	manifest   []byte
}

// pythonPlatformSuffixes spells one platform's pinned build both ways it is
// named: as the python-build-standalone download key and as uv's installed
// directory. See pythonPin.
type pythonPlatformSuffixes struct {
	downloadSuffix string
	installSuffix  string
}

// pythonPlatforms maps every supported platform to the two spellings of its
// pinned CPython build (see pythonPin). uv 0.13.13 renders the OS segment of
// the installed directory as "macos" for Darwin; Linux and Windows keep their
// triple spelling. Every entry is spelled out, including the rows where both
// columns are equal.
var pythonPlatforms = map[string]pythonPlatformSuffixes{
	"darwin-amd64":  {downloadSuffix: "darwin-x86_64-none", installSuffix: "macos-x86_64-none"},
	"darwin-arm64":  {downloadSuffix: "darwin-aarch64-none", installSuffix: "macos-aarch64-none"},
	"linux-amd64":   {downloadSuffix: "linux-x86_64-gnu", installSuffix: "linux-x86_64-gnu"},
	"linux-arm64":   {downloadSuffix: "linux-aarch64-gnu", installSuffix: "linux-aarch64-gnu"},
	"windows-amd64": {downloadSuffix: "windows-x86_64-none", installSuffix: "windows-x86_64-none"},
}

func markitdownPythonPin(platform string) (*pythonPin, error) {
	suffixes, ok := pythonPlatforms[platform]
	if !ok {
		return nil, fmt.Errorf("missing managed Python pin for %s", platform)
	}
	key := "cpython-" + markitdownPythonVersion + "-" + suffixes.downloadSuffix
	installKey := "cpython-" + markitdownPythonVersion + "-" + suffixes.installSuffix
	var entries map[string]json.RawMessage
	if err := json.Unmarshal(markitdownPythonManifest, &entries); err != nil {
		return nil, fmt.Errorf("decode managed Python manifest: %w", err)
	}
	entry := entries[key]
	if len(entry) == 0 {
		return nil, fmt.Errorf("missing managed Python pin for %s", platform)
	}
	var meta struct {
		URL    string `json:"url"`
		SHA256 string `json:"sha256"`
		Build  string `json:"build"`
	}
	if err := json.Unmarshal(entry, &meta); err != nil {
		return nil, fmt.Errorf("decode managed Python pin: %w", err)
	}
	prefix := "https://github.com/astral-sh/python-build-standalone/releases/download/" + markitdownPythonBuild + "/cpython-" + markitdownPythonVersion + "%2B" + markitdownPythonBuild + "-"
	if _, err := hex.DecodeString(meta.SHA256); err != nil || len(meta.SHA256) != 64 ||
		meta.Build != markitdownPythonBuild || !strings.HasPrefix(meta.URL, prefix) || !strings.HasSuffix(meta.URL, "-install_only_stripped.tar.gz") {
		return nil, fmt.Errorf("invalid managed Python pin for %s", platform)
	}
	manifest, err := json.Marshal(map[string]json.RawMessage{key: entry})
	if err != nil {
		return nil, fmt.Errorf("encode managed Python pin: %w", err)
	}
	return &pythonPin{key: key, installKey: installKey, build: meta.Build, sha256: meta.SHA256, manifest: manifest}, nil
}

// installRoot separates builds even when their uv installation keys are equal.
func (p *pythonPin) installRoot(pythonDir string) string {
	return filepath.Join(pythonDir, "install", p.build+"-"+p.sha256)
}

// interpreter returns the base interpreter inside uv's installation directory,
// which uv names by installKey — never by the download key.
func (p *pythonPin) interpreter(pythonDir string) string {
	base := filepath.Join(p.installRoot(pythonDir), p.installKey)
	if runtime.GOOS == "windows" {
		return filepath.Join(base, "python.exe")
	}
	return filepath.Join(base, "bin", "python3")
}

// pythonBuildMarkerMaxBytes caps the BUILD marker read; uv writes the pinned
// build id (an 8-digit date) into it, so anything longer is not a marker.
const pythonBuildMarkerMaxBytes = 64

// verifyInstalled fails closed unless the build uv just placed under
// installRoot is the pinned one: the interpreter must sit exactly where uv's
// install naming puts it, and the BUILD marker uv writes after unpacking
// (from the download's build metadata, on every platform) must equal p.build.
// A uv that names or ships the build differently is reported, never trusted.
func (p *pythonPin) verifyInstalled(pythonDir string) error {
	root := p.installRoot(pythonDir)
	interpreter := p.interpreter(pythonDir)
	if !regularFile(interpreter) {
		entries, _ := os.ReadDir(root)
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() {
				names = append(names, entry.Name())
			}
		}
		slices.Sort(names)
		found := "no directories"
		if len(names) > 0 {
			found = strings.Join(names, ", ")
		}
		return fmt.Errorf("managed Python %s not found at %s; found %s under %s", p.installKey, interpreter, found, root)
	}
	markerPath := filepath.Join(root, p.installKey, "BUILD")
	marker, err := safeio.ReadFileLimited(markerPath, pythonBuildMarkerMaxBytes)
	if err != nil {
		return fmt.Errorf("reading managed Python build marker %s: %w", markerPath, err)
	}
	if got := strings.TrimSpace(string(marker)); got != p.build {
		return fmt.Errorf("managed Python build mismatch: want %s, got %s", p.build, got)
	}
	return nil
}

func venvInterpreter(venvDir string) string {
	if runtime.GOOS == "windows" {
		return filepath.Join(venvDir, "Scripts", "python.exe")
	}
	return filepath.Join(venvDir, "bin", "python3")
}

func regularFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular()
}

func pythonVenvMatches(tool ToolSpec, pythonDir string) bool {
	pin := tool.pythonPin
	if pin == nil {
		return true
	}
	venvDir := filepath.Join(pythonDir, "venv")
	basePython := pin.interpreter(pythonDir)
	if !regularFile(basePython) || !regularFile(venvInterpreter(venvDir)) {
		return false
	}
	cfg, err := safeio.ReadFileLimited(filepath.Join(venvDir, "pyvenv.cfg"), 16<<10)
	if err != nil {
		return false
	}
	fields := map[string]string{}
	for line := range strings.SplitSeq(string(cfg), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if ok {
			key = strings.TrimSpace(key)
			if _, exists := fields[key]; exists {
				return false
			}
			fields[key] = strings.TrimSpace(value)
		}
	}
	if fields["version_info"] != tool.PythonVersion || fields["include-system-site-packages"] != "false" || !filepath.IsAbs(fields["home"]) {
		return false
	}
	want, err := filepath.EvalSymlinks(filepath.Dir(basePython))
	if err != nil {
		return false
	}
	// Resolve home too: comparing a home spelled through a symlinked tools
	// dir against the resolved base would fail forever and reinstall on every
	// start.
	got, err := filepath.EvalSymlinks(fields["home"])
	if err != nil {
		return false
	}
	if runtime.GOOS == "windows" {
		return strings.EqualFold(got, want)
	}
	return got == want
}

func pythonManifestURL(path string) (string, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return "", err
	}
	path = filepath.ToSlash(path)
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}
	return (&url.URL{Scheme: "file", Path: path}).String(), nil
}

// pinnedUVEnv excludes configuration that can override pins or seed a venv.
func pinnedUVEnv(env []string) []string {
	out := make([]string, 0, len(env))
	for _, entry := range env {
		key, _, _ := strings.Cut(entry, "=")
		key = strings.ToUpper(key)
		if strings.HasPrefix(key, "UV_") || strings.HasPrefix(key, "PIP_") || strings.HasPrefix(key, "PYTHON") || key == "VIRTUAL_ENV" || key == "CONDA_PREFIX" {
			continue
		}
		out = append(out, entry)
	}
	return out
}
