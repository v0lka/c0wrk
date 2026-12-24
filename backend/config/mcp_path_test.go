package config

import (
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// mcpPathFixture builds a config carrying the given path_extensions list
// (normalize and the save gate never look at the LLM section).
func mcpPathFixture(entries []string) *Config {
	return &Config{MCP: MCPConfig{PathExtensions: entries}}
}

// TestNormalizeMCPPathExtensions_FailSoft pins the load path: a bad entry is
// warned (naming its index and value) and dropped, never blocking startup;
// empty entries drop silently; survivors are trimmed and deduped in
// first-seen order; a list left empty becomes nil — mirroring normalizeTasks.
func TestNormalizeMCPPathExtensions_FailSoft(t *testing.T) {
	sep := string(os.PathListSeparator)
	tests := []struct {
		name          string
		in            []string
		want          []string
		wantWarnCount int
		wantWarnHas   []string // each must appear somewhere in the joined warnings
	}{
		{name: "nil list stays nil", in: nil, want: nil},
		{name: "empty list becomes nil", in: []string{}, want: nil},
		{
			name: "clean list is untouched with no warnings",
			in:   []string{"/opt/tools/bin", "~/.local/bin", "${HOME}/bin"},
			want: []string{"/opt/tools/bin", "~/.local/bin", "${HOME}/bin"},
		},
		{
			name: "padded entries are trimmed",
			in:   []string{"  /opt/bin  ", "\t/opt/two\n"},
			want: []string{"/opt/bin", "/opt/two"},
		},
		{
			name: "empty and whitespace-only entries are dropped silently",
			in:   []string{"", "   ", "/opt/bin", "\t"},
			want: []string{"/opt/bin"},
		},
		{
			name:          "separator-bearing entry is warned and dropped",
			in:            []string{"/opt/bin", "/a" + sep + "/b", "/opt/two"},
			want:          []string{"/opt/bin", "/opt/two"},
			wantWarnCount: 1,
			wantWarnHas:   []string{"mcp.path_extensions[1] ignored", "/a" + sep + "/b"},
		},
		{
			name:          "NUL-bearing entry is warned and dropped",
			in:            []string{"/opt\x00bin"},
			want:          nil,
			wantWarnCount: 1,
			wantWarnHas:   []string{"mcp.path_extensions[0] ignored", strconv.Quote("/opt\x00bin")},
		},
		{
			name:          "newline-bearing entry is warned and dropped",
			in:            []string{"/opt/bin\n/sub", "/opt/two"},
			want:          []string{"/opt/two"},
			wantWarnCount: 1,
			wantWarnHas:   []string{"mcp.path_extensions[0] ignored"},
		},
		{
			name: "duplicates are deduped preserving first-seen order",
			in:   []string{"/b", "/a", "/b", " /a ", "/c"},
			want: []string{"/b", "/a", "/c"},
		},
		{
			name:          "invalid-only list becomes nil with one warning per bad entry",
			in:            []string{"/x" + sep + "/y", "", "/z\x00"},
			want:          nil,
			wantWarnCount: 2,
			wantWarnHas:   []string{"mcp.path_extensions[0] ignored", "mcp.path_extensions[2] ignored"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mcpPathFixture(tt.in)
			warnings := normalizeMCPPathExtensions(cfg)
			if len(warnings) != tt.wantWarnCount {
				t.Fatalf("warnings = %d (%v), want %d", len(warnings), warnings, tt.wantWarnCount)
			}
			joined := strings.Join(warnings, "\n")
			for _, want := range tt.wantWarnHas {
				if !strings.Contains(joined, want) {
					t.Errorf("warnings %q must mention %q", joined, want)
				}
			}
			if got := cfg.MCP.PathExtensions; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("path_extensions after normalize = %#v, want %#v", got, tt.want)
			}
			if tt.want == nil && cfg.MCP.PathExtensions != nil {
				t.Errorf("path_extensions must be nil, not an empty slice, when nothing survives")
			}
		})
	}
}

// TestNormalizeMCPPathExtensions_LoadPipeline pins the surfacing: a
// hand-edited config.yaml with a bad entry surfaces the fail-soft warning
// through LoadErrors (the UI's configLoadErrors channel) while the healed
// list reaches the builder — same pipeline position as normalizeTasks.
func TestNormalizeMCPPathExtensions_LoadPipeline(t *testing.T) {
	sep := string(os.PathListSeparator)
	content := `
llm:
  default_model: anthropic/claude-3-haiku
  anthropic:
    anthropic:
      api_key: "test-key"
      models:
        - claude-3-haiku
mcp:
  path_extensions:
    - "  /opt/tools/bin  "
    - ""
    - "/a` + sep + `/b"
    - "/opt/tools/bin"
    - "~/.local/bin"
    - "${HOME}/bin"
`
	result, err := LoadWithResult(writeTestConfig(t, content))
	if err != nil {
		t.Fatalf("LoadWithResult() failed: %v", err)
	}
	var pathWarnings []string
	for _, w := range result.LoadErrors {
		if strings.Contains(w, "mcp.path_extensions") {
			pathWarnings = append(pathWarnings, w)
		}
	}
	if len(pathWarnings) != 1 {
		t.Fatalf("path_extensions warnings = %d (%v), want exactly 1", len(pathWarnings), pathWarnings)
	}
	for _, want := range []string{"mcp.path_extensions[2] ignored", "/a" + sep + "/b"} {
		if !strings.Contains(pathWarnings[0], want) {
			t.Errorf("warning %q must mention %q", pathWarnings[0], want)
		}
	}
	want := []string{"/opt/tools/bin", "~/.local/bin", "${HOME}/bin"}
	if got := result.Config.MCP.PathExtensions; !reflect.DeepEqual(got, want) {
		t.Errorf("loaded path_extensions = %#v, want %#v", got, want)
	}
}

// TestValidateMCPPathExtensions_FailClosed pins the save gate: a list the
// load path would have to heal is refused outright with an index-bearing
// message; a clean list passes untouched.
func TestValidateMCPPathExtensions_FailClosed(t *testing.T) {
	sep := string(os.PathListSeparator)
	tests := []struct {
		name       string
		in         []string
		wantErr    bool
		wantSubstr string
	}{
		{name: "nil list saves", in: nil},
		{name: "empty list saves", in: []string{}},
		{
			name: "clean list saves",
			in:   []string{"/opt/tools/bin", "~/.local/bin", "${HOME}/bin"},
		},
		{
			name:       "whitespace-only entry is refused",
			in:         []string{"   "},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[0] is empty",
		},
		{
			name:       "empty entry after a clean one names its own index",
			in:         []string{"/a", ""},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[1] is empty",
		},
		{
			name:       "separator-bearing entry is refused",
			in:         []string{"/a", "/b" + sep + "/c"},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[1]",
		},
		{
			name:       "NUL-bearing entry is refused",
			in:         []string{"/a\x00b"},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[0]",
		},
		{
			name:       "newline-bearing entry is refused",
			in:         []string{"/a\nb"},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[0]",
		},
		{
			name:       "padded entry is refused",
			in:         []string{"/a", " /b"},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[1] has surrounding whitespace",
		},
		{
			name:       "duplicate entry is refused naming both indices",
			in:         []string{"/a", "/b", "/a"},
			wantErr:    true,
			wantSubstr: "mcp.path_extensions[2] duplicates mcp.path_extensions[0]",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.in)
			err := ValidateMCPPathExtensions(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ValidateMCPPathExtensions err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				if !strings.Contains(err.Error(), tt.wantSubstr) {
					t.Errorf("err = %q, want it to contain %q", err.Error(), tt.wantSubstr)
				}
				if !strings.Contains(err.Error(), "mcp.path_extensions[") {
					t.Errorf("err = %q, want an index-bearing message", err.Error())
				}
			}
			// The gate is a pure check: it never rewrites its input.
			if !reflect.DeepEqual(tt.in, before) {
				t.Errorf("ValidateMCPPathExtensions mutated its input: %v -> %v", before, tt.in)
			}
		})
	}
}

// TestSave_RejectsMCPPathExtensionsTheLoadPathWouldHeal pins the Save
// wiring: the gate refuses before anything is written, and a clean list
// persists under the `path_extensions` key.
func TestSave_RejectsMCPPathExtensionsTheLoadPathWouldHeal(t *testing.T) {
	sep := string(os.PathListSeparator)
	path := filepath.Join(t.TempDir(), "config.yaml")

	bad := mcpPathFixture([]string{"/a" + sep + "/b"})
	err := Save(bad, path)
	if err == nil {
		t.Fatal("Save() with a separator-bearing entry must fail")
	}
	for _, want := range []string{"refusing to save config", "mcp.path_extensions[0]"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("Save() err = %q, want it to contain %q", err.Error(), want)
		}
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("a refused Save must write nothing; stat err = %v", statErr)
	}

	good := mcpPathFixture([]string{"/opt/tools/bin", "~/.local/bin"})
	if err := Save(good, path); err != nil {
		t.Fatalf("Save() with a clean list failed: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read saved config: %v", err)
	}
	var persisted struct {
		MCP MCPConfig `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(data, &persisted); err != nil {
		t.Fatalf("yaml.Unmarshal(saved config) failed: %v", err)
	}
	want := []string{"/opt/tools/bin", "~/.local/bin"}
	if !reflect.DeepEqual(persisted.MCP.PathExtensions, want) {
		t.Errorf("persisted path_extensions = %#v, want %#v", persisted.MCP.PathExtensions, want)
	}
}
