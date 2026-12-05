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
	"strings"

	"github.com/v0lka/fl1nt/safeio"
)

const markitdownPythonVersion = "3.12.16"
const markitdownPythonBuild = "20261201"

//go:embed markitdown_python.json
var markitdownPythonManifest []byte

type pythonPin struct {
	key      string
	build    string
	sha256   string
	manifest []byte
}

func markitdownPythonPin(platform string) (*pythonPin, error) {
	suffix := map[string]string{
		"darwin-amd64":  "darwin-x86_64-none",
		"darwin-arm64":  "darwin-aarch64-none",
		"linux-amd64":   "linux-x86_64-gnu",
		"linux-arm64":   "linux-aarch64-gnu",
		"windows-amd64": "windows-x86_64-none",
	}[platform]
	key := "cpython-" + markitdownPythonVersion + "-" + suffix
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
	return &pythonPin{key: key, build: meta.Build, sha256: meta.SHA256, manifest: manifest}, nil
}

// installRoot separates builds even when their uv installation keys are equal.
func (p *pythonPin) installRoot(pythonDir string) string {
	return filepath.Join(pythonDir, "install", p.build+"-"+p.sha256)
}

func (p *pythonPin) interpreter(pythonDir string) string {
	base := filepath.Join(p.installRoot(pythonDir), p.key)
	if runtime.GOOS == "windows" {
		return filepath.Join(base, "python.exe")
	}
	return filepath.Join(base, "bin", "python3")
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
	got := filepath.Clean(fields["home"])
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
