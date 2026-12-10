package config

import (
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/mcpinput"
	"gopkg.in/yaml.v3"
)

// tasksFixture builds a config carrying the given tasks section (normalize
// and the save gate never look at the LLM section — mirroring mrtrFixture).
func tasksFixture(tasks TasksConfig) *Config {
	return &Config{MCP: MCPConfig{Tasks: tasks}}
}

// TestNormalizeTasks_FailSoft pins the load path: an invalid timeout is
// warned and reset (the resolver answers the default at consumption), never
// blocking startup — mirroring normalizeMRTR.
func TestNormalizeTasks_FailSoft(t *testing.T) {
	enabled := true
	tests := []struct {
		name             string
		in               TasksConfig
		wantWarnings     int
		wantTimeout      string
		wantWarnContains string
	}{
		{
			name:        "valid section is untouched",
			in:          TasksConfig{Enabled: &enabled, Timeout: "2h"},
			wantTimeout: "2h",
		},
		{
			name:             "unparseable timeout is reset",
			in:               TasksConfig{Enabled: &enabled, Timeout: "30 minutes"},
			wantWarnings:     1,
			wantWarnContains: "mcp.tasks.timeout ignored",
		},
		{
			name:             "below-floor timeout is reset",
			in:               TasksConfig{Enabled: &enabled, Timeout: "30s"},
			wantWarnings:     1,
			wantWarnContains: "mcp.tasks.timeout ignored",
		},
		{
			name:             "above-ceiling timeout is reset",
			in:               TasksConfig{Enabled: &enabled, Timeout: "48h"},
			wantWarnings:     1,
			wantWarnContains: "mcp.tasks.timeout ignored",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := tasksFixture(tt.in)
			warnings := normalizeTasks(cfg)
			if len(warnings) != tt.wantWarnings {
				t.Fatalf("warnings = %d (%v), want %d", len(warnings), warnings, tt.wantWarnings)
			}
			if tt.wantWarnings > 0 && !strings.Contains(warnings[0], tt.wantWarnContains) {
				t.Errorf("warning = %q, want it to contain %q", warnings[0], tt.wantWarnContains)
			}
			if got := cfg.MCP.Tasks.Timeout; got != tt.wantTimeout {
				t.Errorf("timeout after normalize = %q, want %q", got, tt.wantTimeout)
			}
		})
	}
}

// TestValidateTasksForSave_FailClosed pins the save gate: an mcp.tasks
// section the load path would have to heal is refused outright — reaching
// it means an in-memory mutation produced an unusable value.
func TestValidateTasksForSave_FailClosed(t *testing.T) {
	enabled := true
	tests := []struct {
		name       string
		in         TasksConfig
		wantErr    bool
		wantSubstr string
	}{
		{name: "empty section saves", in: TasksConfig{}, wantErr: false},
		{name: "enabled saves", in: TasksConfig{Enabled: &enabled}, wantErr: false},
		{name: "valid timeout saves", in: TasksConfig{Enabled: &enabled, Timeout: "2h"}, wantErr: false},
		{
			name:       "unparseable timeout is refused",
			in:         TasksConfig{Timeout: "later"},
			wantErr:    true,
			wantSubstr: "mcp.tasks.timeout",
		},
		{
			name:       "below-floor timeout is refused",
			in:         TasksConfig{Timeout: "500ms"},
			wantErr:    true,
			wantSubstr: "mcp.tasks.timeout",
		},
		{
			name:       "above-ceiling timeout is refused",
			in:         TasksConfig{Timeout: "1000h"},
			wantErr:    true,
			wantSubstr: "mcp.tasks.timeout",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateTasksForSave(tasksFixture(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateTasksForSave err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), tt.wantSubstr) {
				t.Errorf("err = %q, want it to contain %q", err.Error(), tt.wantSubstr)
			}
		})
	}
}

// TestResolveTaskTimeout pins the resolver the builder conversion consumes:
// empty/invalid answers the default; valid values pass through.
func TestResolveTaskTimeout(t *testing.T) {
	if got := ResolveTaskTimeout(TasksConfig{}); got != mcpinput.DefaultTaskTimeout {
		t.Errorf("ResolveTaskTimeout(empty) = %v, want the %v default", got, mcpinput.DefaultTaskTimeout)
	}
	if got := ResolveTaskTimeout(TasksConfig{Timeout: "bogus"}); got != mcpinput.DefaultTaskTimeout {
		t.Errorf("ResolveTaskTimeout(bogus) = %v, want the default", got)
	}
	if got := ResolveTaskTimeout(TasksConfig{Timeout: "500ms"}); got != mcpinput.DefaultTaskTimeout {
		t.Errorf("ResolveTaskTimeout(below floor) = %v, want the default", got)
	}
	if got := ResolveTaskTimeout(TasksConfig{Timeout: "1000h"}); got != mcpinput.DefaultTaskTimeout {
		t.Errorf("ResolveTaskTimeout(above ceiling) = %v, want the default", got)
	}
	if got := ResolveTaskTimeout(TasksConfig{Timeout: "90m"}); got != 90*time.Minute {
		t.Errorf("ResolveTaskTimeout(90m) = %v, want 90m", got)
	}
}

// TestTasksEnabledDefault pins the master-switch vocabulary: absent (nil) is
// the TRUE default; an explicit false is honored. This is the polarity the
// ApplyDefaults seeding and the builder conversion both rely on.
func TestTasksEnabledDefault(t *testing.T) {
	var absent TasksConfig
	if !absent.TasksEnabled() {
		t.Error("TasksEnabled(absent) = false, want true (the default posture is ON)")
	}
	var nilEnabled TasksConfig
	if !nilEnabled.TasksEnabled() {
		t.Error("TasksEnabled(nil) = false, want true")
	}
	falseV := false
	falseCfg := TasksConfig{Enabled: &falseV}
	if falseCfg.TasksEnabled() {
		t.Error("TasksEnabled(explicit false) = true, want false")
	}
	trueV := true
	trueCfg := TasksConfig{Enabled: &trueV}
	if !trueCfg.TasksEnabled() {
		t.Error("TasksEnabled(explicit true) = false, want true")
	}
}

// TestTasksYAMLVocabulary pins the persisted key names — the vocabulary the
// frontend settings surface and hand-edited config.yaml files share: the
// section is `mcp.tasks` with `enabled`, `timeout`. A renamed key would
// silently strand an operator's tuning, so the wire vocabulary is contract,
// pinned here.
func TestTasksYAMLVocabulary(t *testing.T) {
	enabled := true
	out, err := yaml.Marshal(MCPConfig{Tasks: TasksConfig{Enabled: &enabled, Timeout: "30m"}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(out)
	for _, want := range []string{"tasks:", "enabled: true", "timeout: 30m"} {
		if !strings.Contains(text, want) {
			t.Errorf("marshaled mcp section = %q, want it to contain %q", text, want)
		}
	}

	// And the reverse direction: the same keys round-trip back in.
	var parsed MCPConfig
	if err := yaml.Unmarshal([]byte("tasks:\n  enabled: false\n  timeout: 2h\n"), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.Tasks.TasksEnabled() {
		t.Error("parsed enabled = true, want false")
	}
	if parsed.Tasks.Timeout != "2h" {
		t.Errorf("parsed timeout = %q, want 2h", parsed.Tasks.Timeout)
	}
}

// TestApplyDefaults_SeedsTasksSwitch pins the defaults materialization: a
// pristine config gains the explicit enabled switch (a saved config carries
// the flip surface), while the timeout knob stays unset (the resolver
// answers the default — the mcp.mrtr contract).
func TestApplyDefaults_SeedsTasksSwitch(t *testing.T) {
	cfg := tasksFixture(TasksConfig{})
	ApplyDefaults(cfg)
	if !cfg.MCP.Tasks.TasksEnabled() {
		t.Error("after ApplyDefaults, tasks must be enabled (the default posture)")
	}
	if cfg.MCP.Tasks.Timeout != "" {
		t.Errorf("timeout seeded to %q, want unset (resolver default)", cfg.MCP.Tasks.Timeout)
	}

	// An explicit false survives ApplyDefaults.
	falseV := false
	cfg = tasksFixture(TasksConfig{Enabled: &falseV})
	ApplyDefaults(cfg)
	if cfg.MCP.Tasks.TasksEnabled() {
		t.Error("an explicit tasks disabled flag must survive ApplyDefaults")
	}
}

// TestTasksLimitsMirrorCore pins the cross-layer ceiling agreement the
// embeddedllm limits doctrine requires: backend/config validates against the
// SAME figures core/mcpinput exports — a bound at only one layer is one an
// operator can walk around by hand-editing config.yaml.
func TestTasksLimitsMirrorCore(t *testing.T) {
	if mcpinput.DefaultTaskTimeout != 30*time.Minute {
		t.Errorf("mcpinput.DefaultTaskTimeout = %v, want 30m", mcpinput.DefaultTaskTimeout)
	}
	if mcpinput.MinTaskTimeout != time.Minute {
		t.Errorf("mcpinput.MinTaskTimeout = %v, want 1m", mcpinput.MinTaskTimeout)
	}
	if mcpinput.MaxTaskTimeout != 24*time.Hour {
		t.Errorf("mcpinput.MaxTaskTimeout = %v, want 24h", mcpinput.MaxTaskTimeout)
	}
	if mcpinput.MaxTaskTimeout <= mcpinput.MinTaskTimeout {
		t.Errorf("max task timeout %v must exceed the min %v", mcpinput.MaxTaskTimeout, mcpinput.MinTaskTimeout)
	}
}
