import { useMemo } from 'react'
import { fetchKimiModels, getKimiAuthStatus, getKimiModelPreset, onKimiAuthState } from '@/api/auth'
import type { KimiAuthRegion } from '@/types/models'
import type { SubscriptionModelListState } from './useSubscriptionModelPreset'
import { useSubscriptionModelPreset, type SubscriptionModelPresetApi } from './useSubscriptionModelPreset'

/** Curated/live model list for ONE Kimi instance (the config llm.kimi map
 *  key). The offline preset getter is account-independent (GetKimiModelPreset
 *  carries no instance); fetch/status RPCs and auth-state events address — or
 *  filter by — the instance. A region change re-loads the list through the
 *  `region` scope, and `beforeLiveFetch` (flushPendingSave) is awaited first
 *  so the backend manager carries the drafted region before the fetch. */
export function useKimiModelPreset(
  enabled: boolean,
  region: KimiAuthRegion,
  instance: string,
  beforeLiveFetch?: () => Promise<void>,
): SubscriptionModelListState {
  const api = useMemo<SubscriptionModelPresetApi>(() => ({
    displayName: 'Kimi',
    instance,
    getPreset: () => getKimiModelPreset(),
    fetchModels: () => fetchKimiModels(instance),
    getStatus: () => getKimiAuthStatus(instance),
    onState: onKimiAuthState,
  }), [instance])
  return useSubscriptionModelPreset(enabled, api, region, beforeLiveFetch)
}
