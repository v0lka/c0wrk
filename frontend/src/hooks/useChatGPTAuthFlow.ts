import { useMemo } from 'react'
import {
  cancelChatGPTSignIn,
  getChatGPTAuthStatus,
  onChatGPTAuthState,
  signOutChatGPT,
  startChatGPTSignIn,
} from '@/api/auth'
import { useProviderAuthFlow, type ProviderAuthFlowApi } from './useProviderAuthFlow'

/** Subscription sign-in flow for ONE ChatGPT instance (the config
 *  llm.chatgpt map key). Status reads, sign-in/out RPCs and auth-state
 *  events are all addressed to — or filtered by — that instance, optionally
 *  flushing pending LLM draft saves before the browser flow starts (an
 *  unsaved instance is unknown to the backend's auth registries). */
export function useChatGPTAuthFlow(instance: string, beforeSignIn?: () => Promise<void>) {
  const api = useMemo<ProviderAuthFlowApi>(() => ({
    displayName: 'ChatGPT',
    instance,
    getStatus: () => getChatGPTAuthStatus(instance),
    startSignIn: () => startChatGPTSignIn(instance),
    cancelSignIn: () => cancelChatGPTSignIn(instance),
    signOut: () => signOutChatGPT(instance),
    onState: onChatGPTAuthState,
    beforeSignIn,
  }), [instance, beforeSignIn])
  return useProviderAuthFlow(api)
}
