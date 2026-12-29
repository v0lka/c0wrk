// The mention-catalog fetch shared by the send path and the scheduled-task
// save: resolves the three /-mention catalogs (Subagent Profiles, Agent
// Skills, MCP servers) with the session-kind-aware capability-mode filter.
// Extracted from useChatInputController's send flow so the schedule save
// partitions refs through the SAME fail-open rules (a failed catalog fetch
// never blocks a send/save; a disabled capability never threads a plain
// /name it could not enable).

import { sessionKindForSession } from '@/lib/sessionKind'
import { mentionableNamesInContext } from '@/lib/capabilityModes'
import { listAgents } from '@/api/agents'
import { listSkills } from '@/api/skills'
import { getMCPMentionableServers, mentionableMCPNames } from '@/api/mcp'
import { getCapabilityModes } from '@/api/capabilities'
import { logger } from '@/lib/logger'

export interface MentionCatalog {
  /** Mentionable Subagent Profile names in the origin session's context. */
  agentNames: string[]
  /** Mentionable Agent Skill names in the origin session's context. */
  skillNames: string[]
  /** Mentionable MCP server names in the origin session's context. */
  mcpNames: string[]
}

/**
 * Fetch the mention catalogs for the context of one session. Every fetch is
 * fail-open: a failed RPC logs a warning and contributes an empty catalog
 * (or, for the capability modes, null = "filter nothing"), so a transient
 * RPC error must never block partitioning — the backend drops mentions of
 * capabilities that are not actually enabled.
 */
export async function fetchMentionCatalog(originSessionId: string | null): Promise<MentionCatalog> {
  const kind = sessionKindForSession(originSessionId)
  const [agentCatalog, skillCatalog, mcpCatalog, caps] = await Promise.all([
    listAgents()
      .then((l) => l.map((a) => a.name))
      .catch((err) => {
        logger.warn('Could not load agent catalog for ref partitioning; treating plain refs as skills:', err)
        return []
      }),
    listSkills()
      .then((l) => l.map((s) => s.name))
      .catch((err) => {
        logger.warn('Could not load skill catalog for ref partitioning; treating plain refs as skills:', err)
        return []
      }),
    getMCPMentionableServers()
      .then((servers) => mentionableMCPNames(servers, kind))
      .catch((err) => {
        logger.warn('Could not load MCP servers for ref partitioning; treating plain refs as skills:', err)
        return []
      }),
    // A failed capabilities fetch must not hide anything (a mention of a
    // disabled capability is dropped server-side; failing OPEN here keeps
    // a transient RPC error from silently rerouting the user's refs).
    getCapabilityModes().catch((err) => {
      logger.warn('Could not load capability modes for ref partitioning; offering all catalogs:', err)
      return null
    }),
  ])
  return {
    agentNames: mentionableNamesInContext(agentCatalog, caps?.agents, kind),
    skillNames: mentionableNamesInContext(skillCatalog, caps?.skills, kind),
    mcpNames: mcpCatalog,
  }
}
