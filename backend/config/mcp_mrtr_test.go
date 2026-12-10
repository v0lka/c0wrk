package config

import (
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/mcpinput"
	"gopkg.in/yaml.v3"
)

// mrtrFixture builds a config carrying the given MRTR section (normalize and
// the save gate never look at the LLM section — the sibling mcp_timeout
// tests build plain &Config{} the same way).
func mrtrFixture(mrtr MRTRConfig) *Config {
	return &Config{MCP: MCPConfig{MRTR: mrtr}}
}

// TestNormalizeMRTR_FailSoft pins the load path: an invalid input_timeout or
// max_round_trips is warned and reset (the resolvers answer the defaults at
// consumption), never blocking startup — mirroring normalizeMCPTimeouts.
func TestNormalizeMRTR_FailSoft(t *testing.T) {
	enabled := true
	tests := []struct {
		name             string
		in               MRTRConfig
		wantWarnings     int
		wantTimeout      string
		wantRoundTrips   int
		wantWarnContains string
	}{
		{
			name:           "valid section is untouched",
			in:             MRTRConfig{Enabled: &enabled, InputTimeout: "20m", MaxRoundTrips: 5},
			wantTimeout:    "20m",
			wantRoundTrips: 5,
		},
		{
			name:             "unparseable input_timeout is reset",
			in:               MRTRConfig{Enabled: &enabled, InputTimeout: "15 minutes"},
			wantWarnings:     1,
			wantWarnContains: "mcp.mrtr.input_timeout ignored",
		},
		{
			name:             "below-floor input_timeout is reset",
			in:               MRTRConfig{Enabled: &enabled, InputTimeout: "10ms"},
			wantWarnings:     1,
			wantWarnContains: "mcp.mrtr.input_timeout ignored",
		},
		{
			name:             "above-ceiling input_timeout is reset",
			in:               MRTRConfig{Enabled: &enabled, InputTimeout: "48h"},
			wantWarnings:     1,
			wantWarnContains: "mcp.mrtr.input_timeout ignored",
		},
		{
			name:           "zero max_round_trips is reset (refused, not treated as default)",
			in:             MRTRConfig{Enabled: &enabled, MaxRoundTrips: 0},
			wantRoundTrips: 0, // unset stays unset — the resolver answers the default
		},
		{
			name:             "below-floor max_round_trips is reset with a warning",
			in:               MRTRConfig{Enabled: &enabled, MaxRoundTrips: -1},
			wantWarnings:     1,
			wantWarnContains: "mcp.mrtr.max_round_trips ignored",
		},
		{
			name:             "above-ceiling max_round_trips is reset with a warning",
			in:               MRTRConfig{Enabled: &enabled, MaxRoundTrips: 11},
			wantWarnings:     1,
			wantWarnContains: "mcp.mrtr.max_round_trips ignored",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mrtrFixture(tt.in)
			warnings := normalizeMRTR(cfg)
			if len(warnings) != tt.wantWarnings {
				t.Fatalf("warnings = %d (%v), want %d", len(warnings), warnings, tt.wantWarnings)
			}
			if tt.wantWarnings > 0 && !strings.Contains(warnings[0], tt.wantWarnContains) {
				t.Errorf("warning = %q, want it to contain %q", warnings[0], tt.wantWarnContains)
			}
			if got := cfg.MCP.MRTR.InputTimeout; got != tt.wantTimeout {
				t.Errorf("input_timeout after normalize = %q, want %q", got, tt.wantTimeout)
			}
			if got := cfg.MCP.MRTR.MaxRoundTrips; got != tt.wantRoundTrips {
				t.Errorf("max_round_trips after normalize = %d, want %d", got, tt.wantRoundTrips)
			}
		})
	}
}

// TestValidateMRTRForSave_FailClosed pins the save gate: an mcp.mrtr section
// the load path would have to heal is refused outright — reaching it means an
// in-memory mutation produced an unusable value.
func TestValidateMRTRForSave_FailClosed(t *testing.T) {
	enabled := true
	tests := []struct {
		name       string
		in         MRTRConfig
		wantErr    bool
		wantSubstr string
	}{
		{name: "empty section saves", in: MRTRConfig{}, wantErr: false},
		{name: "enabled saves", in: MRTRConfig{Enabled: &enabled}, wantErr: false},
		{name: "valid knobs save", in: MRTRConfig{Enabled: &enabled, InputTimeout: "30m", MaxRoundTrips: 4}, wantErr: false},
		{
			name:       "unparseable timeout is refused",
			in:         MRTRConfig{InputTimeout: "later"},
			wantErr:    true,
			wantSubstr: "mcp.mrtr.input_timeout",
		},
		{
			name:       "out-of-range timeout is refused",
			in:         MRTRConfig{InputTimeout: "1000h"},
			wantErr:    true,
			wantSubstr: "mcp.mrtr.input_timeout",
		},
		{
			name:       "out-of-range round trips is refused",
			in:         MRTRConfig{MaxRoundTrips: 42},
			wantErr:    true,
			wantSubstr: "mcp.mrtr.max_round_trips",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateMRTRForSave(mrtrFixture(tt.in))
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateMRTRForSave err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !strings.Contains(err.Error(), tt.wantSubstr) {
				t.Errorf("err = %q, want it to contain %q", err.Error(), tt.wantSubstr)
			}
		})
	}
}

// TestResolveMRTRHelpers pins the resolvers the desktop bridge and the
// builder conversion consume: empty/invalid answers the defaults; valid
// values pass through.
func TestResolveMRTRHelpers(t *testing.T) {
	if got := ResolveMRTRInputTimeout(MRTRConfig{}); got != mcpinput.DefaultInputTimeout {
		t.Errorf("ResolveMRTRInputTimeout(empty) = %v, want the %v default", got, mcpinput.DefaultInputTimeout)
	}
	if got := ResolveMRTRInputTimeout(MRTRConfig{InputTimeout: "bogus"}); got != mcpinput.DefaultInputTimeout {
		t.Errorf("ResolveMRTRInputTimeout(bogus) = %v, want the default", got)
	}
	if got := ResolveMRTRInputTimeout(MRTRConfig{InputTimeout: "90s"}); got != 90*time.Second {
		t.Errorf("ResolveMRTRInputTimeout(90s) = %v, want 90s", got)
	}
	if got := ResolveMRTRMaxRoundTrips(MRTRConfig{}); got != mcpinput.DefaultMaxRoundTrips {
		t.Errorf("ResolveMRTRMaxRoundTrips(empty) = %d, want %d", got, mcpinput.DefaultMaxRoundTrips)
	}
	if got := ResolveMRTRMaxRoundTrips(MRTRConfig{MaxRoundTrips: -2}); got != mcpinput.DefaultMaxRoundTrips {
		t.Errorf("ResolveMRTRMaxRoundTrips(-2) = %d, want the default", got)
	}
	if got := ResolveMRTRMaxRoundTrips(MRTRConfig{MaxRoundTrips: 6}); got != 6 {
		t.Errorf("ResolveMRTRMaxRoundTrips(6) = %d, want 6", got)
	}
}

// TestMRTREnabledDefault pins the master-switch vocabulary: absent (nil) is
// the TRUE default; an explicit false is honored. This is the polarity the
// ApplyDefaults seeding and the builder conversion both rely on.
func TestMRTREnabledDefault(t *testing.T) {
	var absent MRTRConfig
	if !absent.MRTREnabled() {
		t.Error("MRTREnabled(absent) = false, want true (the default posture is ON)")
	}
	var nilEnabled MRTRConfig
	if !nilEnabled.MRTREnabled() {
		t.Error("MRTREnabled(nil) = false, want true")
	}
	falseV := false
	falseCfg := MRTRConfig{Enabled: &falseV}
	if falseCfg.MRTREnabled() {
		t.Error("MRTREnabled(explicit false) = true, want false")
	}
	trueV := true
	trueCfg := MRTRConfig{Enabled: &trueV}
	if !trueCfg.MRTREnabled() {
		t.Error("MRTREnabled(explicit true) = false, want true")
	}
}

// TestMRTRYAMLVocabulary pins the persisted key names — the vocabulary the
// frontend settings surface and hand-edited config.yaml files share: the
// section is `mcp.mrtr` with `enabled`, `input_timeout`, `max_round_trips`.
// A renamed key would silently strand an operator's tuning, so the wire
// vocabulary is contract, pinned here.
func TestMRTRYAMLVocabulary(t *testing.T) {
	enabled := true
	out, err := yaml.Marshal(MCPConfig{MRTR: MRTRConfig{Enabled: &enabled, InputTimeout: "15m", MaxRoundTrips: 3}})
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	text := string(out)
	for _, want := range []string{"mrtr:", "enabled: true", "input_timeout: 15m", "max_round_trips: 3"} {
		if !strings.Contains(text, want) {
			t.Errorf("marshaled mcp section = %q, want it to contain %q", text, want)
		}
	}

	// And the reverse direction: the same keys round-trip back in.
	var parsed MCPConfig
	if err := yaml.Unmarshal([]byte("mrtr:\n  enabled: false\n  input_timeout: 20m\n  max_round_trips: 5\n"), &parsed); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if parsed.MRTR.MRTREnabled() {
		t.Error("parsed enabled = true, want false")
	}
	if parsed.MRTR.InputTimeout != "20m" || parsed.MRTR.MaxRoundTrips != 5 {
		t.Errorf("parsed knobs = %q/%d, want 20m/5", parsed.MRTR.InputTimeout, parsed.MRTR.MaxRoundTrips)
	}
}

// TestApplyDefaults_SeedsMRTRSwitch pins the defaults materialization: a
// pristine config gains the explicit enabled switch (a saved config carries
// the flip surface), while the timeout/budget knobs stay unset (the
// resolvers answer their defaults — the per-server MCP timeout contract).
func TestApplyDefaults_SeedsMRTRSwitch(t *testing.T) {
	cfg := mrtrFixture(MRTRConfig{})
	ApplyDefaults(cfg)
	if !cfg.MCP.MRTR.MRTREnabled() {
		t.Error("after ApplyDefaults, mrtr must be enabled (the default posture)")
	}
	if cfg.MCP.MRTR.InputTimeout != "" {
		t.Errorf("input_timeout seeded to %q, want unset (resolver default)", cfg.MCP.MRTR.InputTimeout)
	}
	if cfg.MCP.MRTR.MaxRoundTrips != 0 {
		t.Errorf("max_round_trips seeded to %d, want unset (resolver default)", cfg.MCP.MRTR.MaxRoundTrips)
	}

	// An explicit false survives ApplyDefaults.
	falseV := false
	cfg = mrtrFixture(MRTRConfig{Enabled: &falseV})
	ApplyDefaults(cfg)
	if cfg.MCP.MRTR.MRTREnabled() {
		t.Error("an explicit mrtr disabled flag must survive ApplyDefaults")
	}
}

// TestMRTRLimitsMirrorCore pins the cross-layer ceiling agreement the
// embeddedllm limits doctrine requires: backend/config validates against the
// SAME figures core/mcpinput exports (and the fl1nt engine enforces) — a
// bound at only one layer is one an operator can walk around by hand-editing
// config.yaml.
func TestMRTRLimitsMirrorCore(t *testing.T) {
	if mcpinput.MaxMaxRoundTrips != 10 {
		t.Errorf("mcpinput.MaxMaxRoundTrips = %d, want 10 (fl1nt clamps the same ceiling)", mcpinput.MaxMaxRoundTrips)
	}
	if mcpinput.DefaultMaxRoundTrips != 3 {
		t.Errorf("mcpinput.DefaultMaxRoundTrips = %d, want 3", mcpinput.DefaultMaxRoundTrips)
	}
	if mcpinput.DefaultInputTimeout != 15*time.Minute {
		t.Errorf("mcpinput.DefaultInputTimeout = %v, want 15m", mcpinput.DefaultInputTimeout)
	}
	if mcpinput.MaxInputTimeout <= mcpinput.MinInputTimeout {
		t.Errorf("max input timeout %v must exceed the min %v", mcpinput.MaxInputTimeout, mcpinput.MinInputTimeout)
	}
}
