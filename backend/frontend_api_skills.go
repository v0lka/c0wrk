package backend

import (
	"errors"
)

// ListSkills returns lightweight descriptors for all available skills,
// including the active project's .agents/skills entries and the skill
// directories the project's detected SDD framework declares (e.g.
// .claude/skills). Cache-served by the capability catalog: one scan per
// discovery set, rescanned only after a change in one of its directories.
// See specs/domains/capabilities.md.
func (f *FrontendAPI) ListSkills() []SkillDescriptorDTO {
	b := f.builder()
	if b == nil {
		return []SkillDescriptorDTO{}
	}

	descriptors := b.GetSkillDescriptors(f.skillDiscoveryDirs(b))
	result := make([]SkillDescriptorDTO, len(descriptors))
	for i, d := range descriptors {
		result[i] = SkillDescriptorDTO{Name: d.Name, Description: d.Description}
	}
	return result
}

// RefreshSkills forces re-discovery of every skill directory and returns the
// fresh descriptors — the Capabilities tab's manual reload. The catalog's
// watchers normally make this redundant; it stays the catch-up path for a
// directory change no watcher delivered.
// See specs/domains/capabilities.md.
func (f *FrontendAPI) RefreshSkills() []SkillDescriptorDTO {
	b := f.builder()
	if b == nil {
		return []SkillDescriptorDTO{}
	}
	if cat := b.CapabilityCatalog(); cat != nil {
		cat.InvalidateSkillDirs(f.skillDiscoveryDirs(b))
	}
	return f.ListSkills()
}

// ResolveSkillResourcePath resolves a read_skill_resource tool call's
// (skill, path) arguments to the absolute file the tool actually read, so a
// tool-call card can open the resource. The builder runs the same discovery
// set and SafeResolvePath traversal guard as the tool itself; refusals
// (no builder, unknown skill, traversal) degrade the card to plain text.
// See specs/decisions/095-chat-file-reference-path-semantics.md.
func (f *FrontendAPI) ResolveSkillResourcePath(skill, path string) (string, error) {
	b := f.builder()
	if b == nil {
		return "", errors.New("backend is not ready")
	}

	// Same workspace snapshot ListSkills uses: the RPC resolves over the
	// workspace's full ordered discovery set — .agents/skills, the detected
	// SDD framework's directories (.claude/skills included), then the shared
	// base dirs — so the card opens the copy the tool actually read.
	f.activeProjectMu.RLock()
	wsPath := f.activeProjectPath
	f.activeProjectMu.RUnlock()

	return b.ResolveSkillResourcePath(wsPath, skill, path)
}

// skillDiscoveryDirs snapshots the active workspace and returns its ordered
// skill discovery set. activeProjectPath is the project checkout
// (project.WorkspacePath), so it serves as both the discovery workspace and
// the checkout-local operator DSL root here.
func (f *FrontendAPI) skillDiscoveryDirs(b appBuilder) []string {
	f.activeProjectMu.RLock()
	wsPath := f.activeProjectPath
	f.activeProjectMu.RUnlock()
	return b.SkillDirsForWorkspace(wsPath, wsPath)
}

// agentDiscoveryDirs is skillDiscoveryDirs for Subagent Profiles.
func (f *FrontendAPI) agentDiscoveryDirs(b appBuilder) []string {
	f.activeProjectMu.RLock()
	wsPath := f.activeProjectPath
	f.activeProjectMu.RUnlock()
	return b.AgentDirsForWorkspace(wsPath)
}

// emitSkillsChanged emits the global skills:changed event (no payload —
// consumers re-read via the skills RPCs) after a watched skill directory
// changes. Nil-guarded like every other emitter: the catalog callback that
// emits it can fire in tests or early startup before the Wails event wiring
// lands.
func (f *FrontendAPI) emitSkillsChanged() {
	f.seedAcquire()
	if f.emitEvent != nil {
		f.emitEvent(EventSkillsChanged, nil)
	}
}

// The c0wrk-owned skill packs (research-* and study-paper) are seeded into the
// GLOBAL skills dir once per launch by seedGlobalPacks; the project-local
// .agents/skills dir stays user-owned.
// See specs/decisions/056-research-always-on-global-seeding.md.
