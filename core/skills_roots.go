package core

import (
	"context"
	"path/filepath"

	sdktools "github.com/v0lka/fl1nt/tools"
)

// skillResourceRootsKeyType is the context key for the
// skills.allow_resource_roots gate — whether the directories of the skills
// activated on the current request may join the session's allowed
// containment roots (the sdktools.WithAllowedRoots channel,
// specs/architecture/security-model.md).
type skillResourceRootsKeyType struct{}

var skillResourceRootsKey = skillResourceRootsKeyType{}

// WithSkillResourceRoots records the skills.allow_resource_roots decision in
// the context. Absence means enabled (the documented default): the gate is
// written only to opt out, so every context derived from the task context —
// subagent tasks, E2S runs, the verifier — inherits the decision without
// per-site plumbing.
func WithSkillResourceRoots(ctx context.Context, allowed bool) context.Context {
	return context.WithValue(ctx, skillResourceRootsKey, allowed)
}

// skillResourceRootsAllowed reports whether the directories of active skills
// may join the session's allowed containment roots. Absence = enabled.
func skillResourceRootsAllowed(ctx context.Context) bool {
	if v, ok := ctx.Value(skillResourceRootsKey).(bool); ok {
		return v
	}
	return true
}

// SkillResourceRootsAllowed is skillResourceRootsAllowed's exported twin for
// the layer that writes the gate: backend/session threads the
// skills.allow_resource_roots decision into the task context and reads it
// back under test. Absence = enabled.
func SkillResourceRootsAllowed(ctx context.Context) bool {
	return skillResourceRootsAllowed(ctx)
}

// attachActiveSkills is the single host-side skill-activation carrier: it
// attaches the active skills to the context (WithActiveSkills — the prompt
// builders and read_skill_resource resolve them from ctx) and, gated by
// skills.allow_resource_roots, extends the session's allowed containment
// roots with each skill's directory so reading skill resources through
// read_file/glob/list_directory passes without confirmation, exactly like a
// file inside a work directory.
//
// Only host sites call it — routeAndActivateSkills and reactivateSkills
// (orchestrator_handle.go), buildSubAgentTask and its activeSkillsToolExec
// decorator (conductor.go, specs/domains/orchestration/delegation.md — the
// decorator re-applies the launch-decided skill set on every tool call),
// and the E2S attach (orchestrator_e2s.go). No model-facing path reaches
// this helper, so a tool call can never widen the containment roots.
//
// Root extension is additive and idempotent: existing roots (auxiliary work
// directories, implicit temp roots) are preserved, only absolute skill
// directories are appended, exact duplicates (against the existing roots
// and within the skill set) are dropped, and a call that would add nothing
// leaves the roots untouched. A nil ActiveSkills is a no-op. Skill
// directories are full session roots, not read-only ones: writes into them
// stay governed by the local_write policy (security.groups) exactly like
// writes into any other root — carded under the standard posture, silently
// executed under auto_approve_workspace_writes (see
// specs/architecture/security-model.md, Active-Skill Directories).
func attachActiveSkills(ctx context.Context, as *ActiveSkills) context.Context {
	if as == nil {
		return ctx
	}
	ctx = WithActiveSkills(ctx, as)
	if !skillResourceRootsAllowed(ctx) || len(as.Skills) == 0 {
		return ctx
	}
	existing := sdktools.AllowedRootsFrom(ctx)
	seen := make(map[string]struct{}, len(existing)+len(as.Skills))
	for _, root := range existing {
		seen[root] = struct{}{}
	}
	roots := make([]string, len(existing), len(existing)+len(as.Skills))
	copy(roots, existing)
	for _, s := range as.Skills {
		if s == nil || !filepath.IsAbs(s.DirPath) {
			continue
		}
		if _, dup := seen[s.DirPath]; dup {
			continue
		}
		seen[s.DirPath] = struct{}{}
		roots = append(roots, s.DirPath)
	}
	if len(roots) == len(existing) {
		return ctx
	}
	return sdktools.WithAllowedRoots(ctx, roots)
}
