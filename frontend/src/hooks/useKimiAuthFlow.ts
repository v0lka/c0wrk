import { useMemo } from 'react'
import {
  cancelKimiSignIn,
  getKimiAuthStatus,
  onKimiAuthState,
  signOutKimi,
  startKimiSignIn,
} from '@/api/auth'
import { useProviderAuthFlow, type ProviderAuthFlowApi } from './useProviderAuthFlow'

/** Subscription sign-in flow for ONE Kimi instance (the config llm.kimi map
 *  key), optionally flushing pending LLM draft saves before the browser flow
 *  starts (a region change must reach the backend first). */
export function useKimiAuthFlow(instance: string, beforeSignIn?: () => Promise<void>) {
  const api = useMemo<ProviderAuthFlowApi>(() => ({
    displayName: 'Kimi',
    instance,
    getStatus: () => getKimiAuthStatus(instance),
    startSignIn: () => startKimiSignIn(instance),
    cancelSignIn: () => cancelKimiSignIn(instance),
    signOut: () => signOutKimi(instance),
    onState: onKimiAuthState,
    beforeSignIn,
  }), [instance, beforeSignIn])
  return useProviderAuthFlow(api)
}
