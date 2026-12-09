import { useEffect } from 'react'
import { subscribe } from '@/api/runtime'
import { getVectorIndexStatus } from '@/api/vector'
import { useProjectStore } from '@/stores/projectStore'
import { useSessionStore } from '@/stores/sessionStore'
import { useVectorIndexStore } from '@/stores/vectorIndexStore'
import { isVectorIndexPayload, isVectorStatusInvalidation } from '@/types/events'
import { logger } from '@/lib/logger'

const PUSH_REFRESH_DELAY_MS = 100
const ACTION_ACK_TIMEOUT_MS = 2_000

let requestRefresh: (() => Promise<void>) | undefined

export async function refreshVectorIndexStatusAfterAction(): Promise<void> {
  await requestRefresh?.()
}

/** Seeds and refreshes the status; see specs/domains/frontend/loading-states.md. */
export function useVectorIndexStatus(): void {
  useEffect(() => {
    let cancelled = false
    let revision = 0
    let focusGeneration = 0
    let reading = false
    let pendingGeneration: number | undefined
    let pendingReadyGeneration: number | undefined
    let pendingLifecycle = false
    let timer: ReturnType<typeof setTimeout> | undefined
    // A read already in flight cannot acknowledge a completed action.
    const actionWaiters = new Map<() => void, number>()

    const supersedeRead = () => {
      if (!reading) return
      revision++
      reading = false
    }

    const scheduleRefresh = () => {
      if (cancelled || reading || timer !== undefined) return
      if (!pendingLifecycle && pendingGeneration === undefined && actionWaiters.size === 0) return
      timer = setTimeout(() => {
        timer = undefined
        if (pendingLifecycle || pendingGeneration !== undefined || actionWaiters.size > 0) void refresh()
      }, PUSH_REFRESH_DELAY_MS)
    }

    const refresh = async (): Promise<void> => {
      clearTimeout(timer)
      timer = undefined
      const requestedRevision = ++revision
      const isCurrent = () => !cancelled && requestedRevision === revision
      reading = true
      const readyGeneration = pendingReadyGeneration
      pendingGeneration = undefined
      pendingReadyGeneration = undefined
      pendingLifecycle = false
      try {
        const status = await getVectorIndexStatus()
        if (!isCurrent() || !isVectorIndexPayload(status)) return
        const generation = status.focus_generation ?? 0
        if (generation < focusGeneration) return
        focusGeneration = generation
        if (pendingGeneration !== undefined && pendingGeneration < generation) {
          pendingGeneration = undefined
        }
        useVectorIndexStore.getState().setStatus(status, status.state === 'ready' && generation === readyGeneration)
      } catch (err) {
        if (isCurrent()) logger.debug('[vector] index status fetch failed:', err)
      } finally {
        if (isCurrent()) {
          for (const [settle, minimumRevision] of actionWaiters) {
            if (requestedRevision >= minimumRevision) settle()
          }
          reading = false
          scheduleRefresh()
        }
      }
    }

    requestRefresh = () => new Promise<void>((resolve) => {
      const settle = () => {
        clearTimeout(deadline)
        actionWaiters.delete(settle)
        resolve()
      }
      const deadline = setTimeout(() => {
        settle()
        if (actionWaiters.size === 0) supersedeRead()
        scheduleRefresh()
      }, ACTION_ACK_TIMEOUT_MS)
      actionWaiters.set(settle, revision + 1)
      scheduleRefresh()
    })

    const unsubscribeStatus = subscribe('vector_index:status', (data: unknown) => {
      if (cancelled || (!isVectorStatusInvalidation(data) && !isVectorIndexPayload(data))) return
      const generation = data.focus_generation
      if (generation !== undefined) {
        if (generation < focusGeneration) return
        if (generation > focusGeneration) supersedeRead()
        focusGeneration = generation
        pendingGeneration = generation
      } else {
        pendingLifecycle = true
      }
      if ('state' in data && data.state === 'ready') {
        pendingReadyGeneration = Math.max(pendingReadyGeneration ?? 0, generation ?? 0)
      }
      scheduleRefresh()
    })
    const unsubscribeReady = subscribe('backend:ready', () => { void refresh() })
    const unsubscribeProject = useProjectStore.subscribe((current, previous) => {
      if (current.activeProjectId !== previous.activeProjectId) void refresh()
    })
    const unsubscribeSession = useSessionStore.subscribe((current, previous) => {
      if (current.activeSessionId !== previous.activeSessionId) void refresh()
    })
    void refresh()

    return () => {
      cancelled = true
      requestRefresh = undefined
      for (const settle of actionWaiters.keys()) settle()
      clearTimeout(timer)
      unsubscribeSession()
      unsubscribeProject()
      unsubscribeReady()
      unsubscribeStatus()
    }
  }, [])
}
