// Package modelProfiles implements tool-set selection for a small/mid-size
// conductor LLM: a static, guaranteed union of the user's pins, the
// protected ReAct-mandatory tools, every MCP tool, and turn-scoped extra
// guarantees — pure, deterministic, once per task.
// See specs/domains/model-profiles.md (Essential Tools).
package modelprofiles

import (
	"sort"

	sdktools "github.com/v0lka/sp4rk/tools"
)

// finishToolName is the completion channel — without it the loop cannot
// terminate, so it is always preserved.
const finishToolName = "finish"

// protectedToolNames are retained in every session regardless of the
// profile's pins — the ReAct loop's own minimum plus the read/recovery
// tools; MCP tools are likewise always kept (specs/domains/model-profiles.md).
var protectedToolNames = map[string]struct{}{
	finishToolName:        {},
	"store_fact":          {},
	"search_facts":        {},
	"ask_user":            {},
	"update_checklist":    {},
	"read_attachment":     {},
	"read_skill_resource": {},
	"tool_result_read":    {},
}

// ProtectedToolNames returns the sorted, freshly allocated names of the
// always-kept tools, for UI layers that render them as permanently present
// ("locked") chips.
func ProtectedToolNames() []string {
	out := make([]string, 0, len(protectedToolNames))
	for n := range protectedToolNames {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// waitToolNames are the three waiting tools the Model Profiles
// `essential_tools.wait_tools` knob removes from the advertised set — the
// single source of the names (core.ToolWait* mirror them; a guard test in
// core pins the two lists together). The strip is master-gated and runs
// AFTER the narrowing, so it overrides an always_present pin
// (specs/domains/model-profiles.md, ADR-136).
var waitToolNames = map[string]struct{}{
	"wait":         {},
	"wait_for_one": {},
	"wait_for_all": {},
}

// WaitToolNames returns the sorted, freshly allocated wait-tool names.
func WaitToolNames() []string {
	out := make([]string, 0, len(waitToolNames))
	for n := range waitToolNames {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// IsWaitTool reports whether name is one of the wait tools.
func IsWaitTool(name string) bool {
	_, ok := waitToolNames[name]
	return ok
}

// StripWaitTools returns a freshly allocated copy of in without the wait
// tools, preserving order. MCP-sourced descriptors are never stripped: a
// server's tools are always kept whole, even one that happens to be named
// `wait`. The input is left untouched (the registry's own list may be
// shared). See specs/domains/model-profiles.md.
func StripWaitTools(in []sdktools.ToolDescriptor) []sdktools.ToolDescriptor {
	out := make([]sdktools.ToolDescriptor, 0, len(in))
	for _, d := range in {
		if d.SourceCategory != sdktools.SourceCategoryMCP {
			if _, strip := waitToolNames[d.Name]; strip {
				continue
			}
		}
		out = append(out, d)
	}
	return out
}

// SelectTools assembles the tool set as a static union of the user's
// always-present pins, the protected tools, every MCP-sourced tool, and the
// caller's turn-scoped extraGuaranteed names — emitted in registry order,
// deduplicated by name (first wins); unknown guaranteed names are silently
// ignored, and there is no slot budget. See the Essential Tools section of
// specs/domains/model-profiles.md.
func SelectTools(all []sdktools.ToolDescriptor, alwaysPresent []string, extraGuaranteed ...string) []sdktools.ToolDescriptor {
	guaranteedNames := make(map[string]struct{}, len(alwaysPresent)+len(protectedToolNames)+len(extraGuaranteed))
	for _, n := range alwaysPresent {
		guaranteedNames[n] = struct{}{}
	}
	for n := range protectedToolNames {
		guaranteedNames[n] = struct{}{}
	}
	for _, n := range extraGuaranteed {
		guaranteedNames[n] = struct{}{}
	}

	out := make([]sdktools.ToolDescriptor, 0, len(all))
	seen := make(map[string]struct{}, len(all))
	for _, d := range all {
		if _, dup := seen[d.Name]; dup {
			continue
		}
		if d.SourceCategory != sdktools.SourceCategoryMCP {
			if _, ok := guaranteedNames[d.Name]; !ok {
				continue
			}
		}
		seen[d.Name] = struct{}{}
		out = append(out, d)
	}
	return out
}
