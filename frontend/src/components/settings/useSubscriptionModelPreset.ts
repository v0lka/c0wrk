import { useCallback, useEffect, useRef, useState } from 'react'
import { subscriptionAuthEventTargets } from '@/types/events'
import type { SubscriptionAuthEventData } from '@/types/events'
import type {
  SubscriptionAuthStatusResponse,
  SubscriptionModelPresetEntry,
  SubscriptionModelPresetResponse,
} from '@/types/models'
import { logger } from '@/lib/logger'

/** Where a subscription model checklist's current list came from. */
export type SubscriptionModelListSource =
  | 'preset' // Network-free provider fallback.
  | 'subscription' // Live catalog returned for the signed-in account.

export interface SubscriptionModelListState {
  models: SubscriptionModelPresetEntry[]
  source: SubscriptionModelListSource
  loading: boolean
  error: string | null
  refresh: () => void
}

export interface SubscriptionModelPresetApi {
  displayName: string
  /** The typed instance (config llm.chatgpt / llm.kimi map key) this list
   *  serves: preset/fetch/status RPCs address it and auth-state events of
   *  other instances are ignored. */
  instance: string
  getPreset: () => Promise<SubscriptionModelPresetResponse>
  fetchModels: () => Promise<SubscriptionModelPresetResponse>
  getStatus: () => Promise<SubscriptionAuthStatusResponse>
  onState: (callback: (data: SubscriptionAuthEventData) => void) => () => void
}

/** Live subscription catalog with the offline fallback required by
 * specs/domains/llm-providers.md. `beforeLiveFetch` (when given) is awaited
 * before the scope-triggered and manual live fetches — e.g. flushPendingSave,
 * so a region change reaches the backend before its catalog is fetched; a
 * rejected callback skips the fetch and keeps the current list. */
export function useSubscriptionModelPreset(
  enabled: boolean,
  api: SubscriptionModelPresetApi,
  scope = '',
  beforeLiveFetch?: () => Promise<void>,
): SubscriptionModelListState {
  const [preset, setPreset] = useState<SubscriptionModelPresetEntry[]>([])
  const [live, setLive] = useState<SubscriptionModelPresetEntry[] | null>(null)
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)
  const fetchSeq = useRef(0)
  // Read through a ref (synced by an effect declared before the list effect)
  // so a changing callback identity never re-runs the list effect.
  const beforeLiveFetchRef = useRef(beforeLiveFetch)
  useEffect(() => {
    beforeLiveFetchRef.current = beforeLiveFetch
  }, [beforeLiveFetch])

  const runLiveFetch = useCallback(async () => {
    const seq = ++fetchSeq.current
    setLoading(true)
    setError(null)
    try {
      const resp = await api.fetchModels()
      if (seq !== fetchSeq.current) return
      const models = resp.models ?? []
      if (models.length === 0) {
        setLive(null)
        setError('Your subscription returned no visible models — try signing in again or updating the app.')
        return
      }
      setLive(models)
    } catch (err) {
      if (seq !== fetchSeq.current) return
      setLive(null)
      setError(err instanceof Error ? err.message : String(err))
      logger.warn(`${api.displayName} subscription model list fetch failed:`, err)
    } finally {
      if (seq === fetchSeq.current) setLoading(false)
    }
  }, [api])

  // A scope change (Kimi region flip) must not fetch against the previously
  // persisted region: the full-form save carrying the new region is debounced,
  // so complete it first. A failed flush keeps the pending save retryable and
  // skips the fetch — the current list still matches what the backend has
  // accepted, and the save failure surfaces through the config save path.
  // A flush the default-validity gate cancelled resolves 'held': the fetch
  // skips the same way (the draft's region is not persistable until a valid
  // default exists), leaving the stale list instead of fetching against it.
  const flushThenFetch = useCallback(
    (prepare: () => Promise<void>, gate?: () => boolean) => {
      void prepare()
        .then(() => {
          if (gate && !gate()) return
          void runLiveFetch()
        })
        .catch((err) => {
          if (gate && !gate()) return
          // The skip must be VISIBLE: the panel keeps showing the previous
          // list under the "Live from your …" caption, so a silent skip
          // would present a stale catalog as current. The save failure
          // itself surfaces through the config save path's banner; this
          // error names the skipped refresh.
          setError(`The pending config save did not complete — the ${api.displayName} model list was not refreshed`)
          logger.warn(`${api.displayName} live model list skipped: the pending config save did not complete:`, err)
        })
    },
    [api.displayName, runLiveFetch],
  )

  useEffect(() => {
    const effectSeq = ++fetchSeq.current
    if (!enabled) {
      setPreset((prev) => (prev.length === 0 ? prev : []))
      setLive(null)
      setLoading(false)
      setError(null)
      return
    }
    let cancelled = false
    setLive(null)
    setLoading(false)
    setError(null)

    api.getPreset()
      .then((resp) => {
        if (!cancelled) setPreset(resp.models ?? [])
      })
      .catch((err) => {
        logger.error(`Failed to load the ${api.displayName} model preset:`, err)
      })

    api.getStatus()
      .then((status) => {
        if (cancelled || effectSeq !== fetchSeq.current) return
        if (!status.signed_in) {
          setLive(null)
          return
        }
        const prepare = beforeLiveFetchRef.current
        if (prepare) {
          flushThenFetch(prepare, () => !cancelled && effectSeq === fetchSeq.current)
          return
        }
        void runLiveFetch()
      })
      .catch((err) => {
        logger.warn(`${api.displayName} auth status read failed before the model fetch:`, err)
      })

    return () => {
      cancelled = true
    }
  }, [enabled, api, scope, runLiveFetch, flushThenFetch])

  useEffect(() => {
    if (!enabled) return
    return api.onState((data) => {
      // Another instance's sign-in success must not re-fetch THIS list.
      if (!subscriptionAuthEventTargets(data, api.instance)) return
      if (data.state === 'success') {
        // No flush here: the sign-in flow completed the pending save before
        // the browser opened, so the backend already carries the draft.
        void runLiveFetch()
        return
      }
      if (data.state === 'cancelled') {
        fetchSeq.current++
        setLive(null)
        setLoading(false)
        setError(null)
      }
    })
  }, [enabled, api, runLiveFetch])

  const refresh = useCallback(() => {
    const prepare = beforeLiveFetchRef.current
    if (prepare) {
      flushThenFetch(prepare)
      return
    }
    void runLiveFetch()
  }, [runLiveFetch, flushThenFetch])

  const models = live ?? preset
  return { models, source: live ? 'subscription' : 'preset', loading, error, refresh }
}
