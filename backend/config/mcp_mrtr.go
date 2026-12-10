package config

import (
	"fmt"
	"time"

	"github.com/v0lka/c0wrk/core/mcpinput"
)

// This file owns the mcp.mrtr section's validation and resolution
// (specs/decisions/151-mrtr-elicitation-hitl.md). The numeric bounds come
// from core/mcpinput — the SAME figures the builder layer and the fl1nt
// engine enforce — so a bound at only one layer is not a bound an operator
// can walk around by hand-editing config.yaml (the embeddedllm limits
// doctrine). Load fails soft (warn + reset to the default, never blocking
// startup); Save fails closed (an in-memory mutation tried to persist an
// unusable section).

// ResolveMRTRInputTimeout resolves mcp.mrtr.input_timeout into the bound the
// desktop mcp_input bridge arms around the human wait: empty or invalid
// selects the default (15m). The load pipeline has already healed an invalid
// persisted value; this resolver is the safety net for hand-built and
// mid-flight configs.
func ResolveMRTRInputTimeout(m MRTRConfig) time.Duration {
	if m.InputTimeout == "" {
		return mcpinput.DefaultInputTimeout
	}
	d, err := time.ParseDuration(m.InputTimeout)
	if err != nil || d < mcpinput.MinInputTimeout || d > mcpinput.MaxInputTimeout {
		return mcpinput.DefaultInputTimeout
	}
	return d
}

// ResolveMRTRMaxRoundTrips resolves mcp.mrtr.max_round_trips into the retry
// budget the gateway carries: unset (zero or negative) selects the default 3;
// an above-ceiling value is rejected at the gates, and the fl1nt engine
// clamps the same 10 ceiling besides (defense in depth — the value that
// reaches the engine is already in range).
func ResolveMRTRMaxRoundTrips(m MRTRConfig) int {
	if m.MaxRoundTrips <= 0 {
		return mcpinput.DefaultMaxRoundTrips
	}
	return m.MaxRoundTrips
}

// validateMRTR checks one mcp.mrtr section against the core/mcpinput limits;
// it reports the first violation (input_timeout, then max_round_trips).
func validateMRTR(m MRTRConfig) error {
	if m.InputTimeout != "" {
		d, err := time.ParseDuration(m.InputTimeout)
		if err != nil {
			return fmt.Errorf("mcp.mrtr.input_timeout %q is not a Go duration such as \"15m\"", m.InputTimeout)
		}
		if d < mcpinput.MinInputTimeout || d > mcpinput.MaxInputTimeout {
			return fmt.Errorf("mcp.mrtr.input_timeout must be within [%s, %s], got %s",
				mcpinput.MinInputTimeout, mcpinput.MaxInputTimeout, d)
		}
	}
	if m.MaxRoundTrips != 0 {
		if m.MaxRoundTrips < mcpinput.MinMaxRoundTrips || m.MaxRoundTrips > mcpinput.MaxMaxRoundTrips {
			return fmt.Errorf("mcp.mrtr.max_round_trips must be within [%d, %d], got %d",
				mcpinput.MinMaxRoundTrips, mcpinput.MaxMaxRoundTrips, m.MaxRoundTrips)
		}
	}
	return nil
}

// normalizeMRTR validates the mcp.mrtr section in place — fail-soft: an
// invalid input_timeout or max_round_trips is warned and reset to its
// default, so a hand-edited typo can never prevent startup (mirroring
// normalizeMCPTimeouts; the desktop bridge resolves the reset value through
// the resolvers above). Must run after ApplyDefaults (which seeds the enabled
// switch) and before validate.
func normalizeMRTR(cfg *Config) []string {
	var warnings []string
	m := &cfg.MCP.MRTR
	if m.InputTimeout != "" {
		d, err := time.ParseDuration(m.InputTimeout)
		if err != nil || d < mcpinput.MinInputTimeout || d > mcpinput.MaxInputTimeout {
			reason := fmt.Sprintf("out of the [%s, %s] bounds", mcpinput.MinInputTimeout, mcpinput.MaxInputTimeout)
			if err != nil {
				reason = err.Error()
			}
			warnings = append(warnings, fmt.Sprintf(
				"mcp.mrtr.input_timeout ignored (falling back to %s): %s (%q)",
				mcpinput.DefaultInputTimeout, reason, m.InputTimeout))
			m.InputTimeout = ""
		}
	}
	if m.MaxRoundTrips != 0 && (m.MaxRoundTrips < mcpinput.MinMaxRoundTrips || m.MaxRoundTrips > mcpinput.MaxMaxRoundTrips) {
		warnings = append(warnings, fmt.Sprintf(
			"mcp.mrtr.max_round_trips ignored (falling back to %d): must be within [%d, %d], got %d",
			mcpinput.DefaultMaxRoundTrips, mcpinput.MinMaxRoundTrips, mcpinput.MaxMaxRoundTrips, m.MaxRoundTrips))
		m.MaxRoundTrips = 0
	}
	return warnings
}

// validateMRTRForSave is the fail-closed Save gate: refuse to persist an
// mcp.mrtr section the load path would have to heal — reaching it means an
// in-memory mutation (settings UI or a programmatic edit) produced an
// unusable value, and persisting it would plant the warning in every future
// load. Same doctrine as validateWebAccessForSave / validateSessionArtifactsForSave.
func validateMRTRForSave(cfg *Config) error {
	return validateMRTR(cfg.MCP.MRTR)
}
