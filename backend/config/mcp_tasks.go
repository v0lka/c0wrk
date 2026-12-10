package config

import (
	"fmt"
	"time"

	"github.com/v0lka/c0wrk/core/mcpinput"
)

// This file owns the mcp.tasks section's validation and resolution
// (specs/decisions/149-mcp-tasks.md). The numeric bounds come from
// core/mcpinput — the SAME figures the builder layer forwards to the fl1nt
// engine — so a bound at only one layer is not a bound an operator can walk
// around by hand-editing config.yaml (the embeddedllm limits doctrine, same
// as mcp.mrtr). Load fails soft (warn + reset to the default, never blocking
// startup); Save fails closed (an in-memory mutation tried to persist an
// unusable section).

// ResolveTaskTimeout resolves mcp.tasks.timeout into the overall task
// budget the gateway carries on every server entry: empty or invalid
// selects the default (30m). The load pipeline has already healed an
// invalid persisted value; this resolver is the safety net for hand-built
// and mid-flight configs.
func ResolveTaskTimeout(t TasksConfig) time.Duration {
	if t.Timeout == "" {
		return mcpinput.DefaultTaskTimeout
	}
	d, err := time.ParseDuration(t.Timeout)
	if err != nil || d < mcpinput.MinTaskTimeout || d > mcpinput.MaxTaskTimeout {
		return mcpinput.DefaultTaskTimeout
	}
	return d
}

// validateTasks checks one mcp.tasks section against the core/mcpinput
// limits; it reports the first violation.
func validateTasks(t TasksConfig) error {
	if t.Timeout != "" {
		d, err := time.ParseDuration(t.Timeout)
		if err != nil {
			return fmt.Errorf("mcp.tasks.timeout %q is not a Go duration such as \"30m\"", t.Timeout)
		}
		if d < mcpinput.MinTaskTimeout || d > mcpinput.MaxTaskTimeout {
			return fmt.Errorf("mcp.tasks.timeout must be within [%s, %s], got %s",
				mcpinput.MinTaskTimeout, mcpinput.MaxTaskTimeout, d)
		}
	}
	return nil
}

// normalizeTasks validates the mcp.tasks section in place — fail-soft: an
// invalid timeout is warned and reset to its default, so a hand-edited typo
// can never prevent startup (mirroring normalizeMRTR; the builder
// conversion resolves the reset value through the resolver above). Must run
// after ApplyDefaults (which seeds the enabled switch) and before validate.
func normalizeTasks(cfg *Config) []string {
	var warnings []string
	t := &cfg.MCP.Tasks
	if t.Timeout != "" {
		d, err := time.ParseDuration(t.Timeout)
		if err != nil || d < mcpinput.MinTaskTimeout || d > mcpinput.MaxTaskTimeout {
			reason := fmt.Sprintf("out of the [%s, %s] bounds", mcpinput.MinTaskTimeout, mcpinput.MaxTaskTimeout)
			if err != nil {
				reason = err.Error()
			}
			warnings = append(warnings, fmt.Sprintf(
				"mcp.tasks.timeout ignored (falling back to %s): %s (%q)",
				mcpinput.DefaultTaskTimeout, reason, t.Timeout))
			t.Timeout = ""
		}
	}
	return warnings
}

// validateTasksForSave is the fail-closed Save gate: refuse to persist an
// mcp.tasks section the load path would have to heal — reaching it means an
// in-memory mutation (settings UI or a programmatic edit) produced an
// unusable value, and persisting it would plant the warning in every future
// load. Same doctrine as validateMRTRForSave.
func validateTasksForSave(cfg *Config) error {
	return validateTasks(cfg.MCP.Tasks)
}
