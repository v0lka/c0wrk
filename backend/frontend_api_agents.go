package backend

// ListAgents returns lightweight descriptors for all available Subagent
// Profiles (AGENT.md), including project-local agents; hidden agents are
// excluded from the public roster. Served by the capability catalog like
// ListSkills. See specs/domains/capabilities.md.
func (f *FrontendAPI) ListAgents() []AgentDescriptorDTO {
	b := f.builder()
	if b == nil {
		return []AgentDescriptorDTO{}
	}

	descriptors := b.GetAgentDescriptors(f.agentDiscoveryDirs(b))
	result := make([]AgentDescriptorDTO, 0, len(descriptors))
	for _, d := range descriptors {
		if d.Hidden {
			continue
		}
		result = append(result, AgentDescriptorDTO{Name: d.Name, Description: d.Description, Model: d.Model})
	}
	return result
}

// RefreshAgents forces a re-discovery of every Subagent Profile directory
// and returns the fresh (hidden-excluded) descriptors — the manual path
// behind the Capabilities tab's refresh button; mirrors RefreshSkills.
// See specs/domains/capabilities.md.
func (f *FrontendAPI) RefreshAgents() []AgentDescriptorDTO {
	b := f.builder()
	if b == nil {
		return []AgentDescriptorDTO{}
	}
	if cat := b.CapabilityCatalog(); cat != nil {
		cat.InvalidateAgentDirs(f.agentDiscoveryDirs(b))
	}
	return f.ListAgents()
}

// emitAgentsChanged emits the global agents:changed event (no payload —
// consumers re-read via the agents RPCs) after a watched Subagent Profile
// directory changes. Nil-guarded like every other emitter: the catalog
// callback that emits it can fire in tests or early startup before the Wails
// event wiring lands.
func (f *FrontendAPI) emitAgentsChanged() {
	f.seedAcquire()
	if f.emitEvent != nil {
		f.emitEvent(EventAgentsChanged, nil)
	}
}
