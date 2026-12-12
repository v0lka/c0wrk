// Lifecycle events: routing, step_start, step_complete, retry, step_retry,
// service, finishing, session_renamed

import { useEffect } from 'react'
import { onSessionEvent, reportDroppedEvent } from '@/api/runtime'
import {
  isRoutingData, isStepData, isRetryData, isStepRetryData,
  isServiceData, isSkillsActivatedData, isMCPServersActivatedData,
  isAgentMetricsData,
} from '@/types/events'
import { useChatStore } from '@/stores/chatStore'
import { usePlanStore } from '@/stores/planStore'
import { generateMessageId } from '@/lib/ids'

export function useLifecycleEvents(sessionId: string | null): void {
  useEffect(() => {
    if (!sessionId) return

    const cleanups: Array<() => void> = []

    // --- routing ---
    cleanups.push(
      onSessionEvent(sessionId, 'routing', (data) => {
        if (!isRoutingData(data)) { reportDroppedEvent('routing', data); return }
        useChatStore.getState().setActivityStatus(sessionId, 'Analyzing request...')
        useChatStore.getState().addMessage(sessionId, {
          id: generateMessageId(),
          sessionId,
          type: 'routing',
          content: `Domain: ${data.domain} | Complexity: ${data.complexity}`,
          metadata: { domain: data.domain, complexity: data.complexity },
          timestamp: Date.now(),
        })
        usePlanStore.getState().setSessionStats(sessionId, {
          routingDomain: data.domain,
        })
      }),
    )

    // --- step_start ---
    // Step markers are pure activity signals: they only drive the live activity
    // label. They are deliberately NOT stored as chat messages — groupMessages
    // drops both `thinking` and `step_done` (no display item is produced) and
    // the backend no longer ships them in paged history. A row per step would
    // otherwise bloat the store and the grouping pass of a long run without
    // ever rendering.
    //
    // A step_start is also LIVE PROOF that the session's task is running, and
    // the invariant covers every real emitter: the main ReAct loop (sp4rk
    // agent/executor.go, one per executor step), the E2S loop (core/e2s/
    // loop.go, one per E2S turn), and the plan-scoped emitter copies carrying
    // plan-step/subagent work (WithPlanStepID) — each of them runs only while
    // the session's task is active, and after a terminal or pause transition
    // none of them is running to emit one. Re-assert the task-active flag when
    // it is not set — a runtime-status snapshot can revert an optimistic send
    // activation mid-run (the snapshot's read predates the backend's
    // activation, so its stale-snapshot guard passes it through), which
    // settles the live turn's work block to `interrupted` while the loop keeps
    // emitting events. The re-assertion stamps taskFlagsEventAt (via
    // setTaskActive), so a later snapshot can never fight it back, and a
    // truthful snapshot also reports active=true, making this a no-op for
    // every genuinely-running task. The write is one-directional (TRUE only):
    // pause/terminal events own the false direction, and even a hypothetical
    // out-of-contract step_start would at worst re-open the block until the
    // next true terminal event or status reconcile. Background sessions never
    // run this handler (the watcher subscribes only
    // terminal/pause/resume/HITL/goal events).
    cleanups.push(
      onSessionEvent(sessionId, 'step_start', (data) => {
        if (!isStepData(data)) { reportDroppedEvent('step_start', data); return }
        const store = useChatStore.getState()
        if (store.taskActive[sessionId] !== true) {
          store.setTaskActive(sessionId, true)
        }
        store.setActivityStatus(sessionId, 'Thinking...')
      }),
    )

    // --- step_complete ---
    // No store write (there is no `thinking` marker to settle, see above). The
    // listener is kept for payload validation / dropped-event telemetry.
    cleanups.push(
      onSessionEvent(sessionId, 'step_complete', (data) => {
        if (!isStepData(data)) reportDroppedEvent('step_complete', data)
      }),
    )

    // --- retry ---
    cleanups.push(
      onSessionEvent(sessionId, 'retry', (data) => {
        if (!isRetryData(data)) { reportDroppedEvent('retry', data); return }
        useChatStore.getState().setActivityStatus(sessionId, `Retrying (attempt ${data.attempt}/${data.max_attempts})...`)
        useChatStore.getState().addMessage(sessionId, {
          id: generateMessageId(),
          sessionId,
          type: 'routing',
          content: `Retry attempt ${data.attempt}/${data.max_attempts}`,
          metadata: { ...data },
          timestamp: Date.now(),
        })
        usePlanStore.getState().setSessionStats(sessionId, {
          attemptCount: data.attempt + 1,
          maxAttempts: data.max_attempts,
        })
      }),
    )

    // --- step_retry ---
    cleanups.push(
      onSessionEvent(sessionId, 'step_retry', (data) => {
        if (!isStepRetryData(data)) { reportDroppedEvent('step_retry', data); return }
        useChatStore.getState().setActivityStatus(sessionId, `Retrying step ${data.attempt}/${data.max_attempts}...`)
        useChatStore.getState().addMessage(sessionId, {
          id: generateMessageId(),
          sessionId,
          type: 'step_retry',
          content: `Retrying step ${data.attempt}/${data.max_attempts}...`,
          metadata: { step_id: data.step_id, attempt: data.attempt, max_attempts: data.max_attempts },
          timestamp: Date.now(),
        })
      }),
    )

    // --- service ---
    cleanups.push(
      onSessionEvent(sessionId, 'service', (data) => {
        if (!isServiceData(data)) { reportDroppedEvent('service', data); return }
        if (data.content) {
          useChatStore.getState().setActivityStatus(sessionId, data.content)
        }
        if (data.phase === 'orchestration' && data.content) {
          useChatStore.getState().addMessage(sessionId, {
            id: generateMessageId(),
            sessionId,
            type: 'status',
            content: data.content,
            timestamp: Date.now(),
          })
        }
      }),
    )

    // --- finishing ---
    cleanups.push(
      onSessionEvent(sessionId, 'finishing', () => {
        useChatStore.getState().setActivityStatus(sessionId, 'Finishing...')
      }),
    )

    // --- agent_metrics ---
    // Aggregated per-run agent quality report emitted on task finish/abort:
    // parse errors, loop-detector nudges/aborts by kind, steps, output tokens
    // and the active model profile. Stored alongside routing stats in
    // planStore.sessionStats and rendered in the ExecutionPanels stats row.
    cleanups.push(
      onSessionEvent(sessionId, 'agent_metrics', (data) => {
        if (!isAgentMetricsData(data)) { reportDroppedEvent('agent_metrics', data); return }
        usePlanStore.getState().setSessionStats(sessionId, {
          lastAgentMetrics: data,
        })
      }),
    )

    // --- session_renamed ---
    // Handled globally in useSessionLoader via the `session:renamed` event so
    // that non-active sessions' titles update in the sidebar too. The
    // session-scoped event has no listener for non-active sessions, so a
    // per-session handler here would miss background auto-titling.

    // --- skills_activated ---
    cleanups.push(
      onSessionEvent(sessionId, 'skills_activated', (data) => {
        if (!isSkillsActivatedData(data)) { reportDroppedEvent('skills_activated', data); return }
        const skillList = data.skills.join(', ')
        useChatStore.getState().addMessage(sessionId, {
          id: generateMessageId(),
          sessionId,
          type: 'status',
          content: `Skills activated: ${skillList}`,
          metadata: { skills: data.skills },
          timestamp: Date.now(),
        })
      }),
    )

    // --- mcp_servers_activated ---
    cleanups.push(
      onSessionEvent(sessionId, 'mcp_servers_activated', (data) => {
        if (!isMCPServersActivatedData(data)) { reportDroppedEvent('mcp_servers_activated', data); return }
        const serverList = data.servers.join(', ')
        useChatStore.getState().addMessage(sessionId, {
          id: generateMessageId(),
          sessionId,
          type: 'status',
          content: `Explicit used MCP: ${serverList}`,
          metadata: { servers: data.servers },
          timestamp: Date.now(),
        })
      }),
    )

    // --- tools_assigned (removed): Model Profiles tool narrowing is silent and
    // deterministic — no per-task tool cards are surfaced in the chat.

    return () => cleanups.forEach(fn => fn())
  }, [sessionId])
}
