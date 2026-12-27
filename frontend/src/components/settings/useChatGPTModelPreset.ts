import { useMemo } from 'react'
import { fetchChatGPTModels, getChatGPTAuthStatus, getChatGPTModelPreset, onChatGPTAuthState } from '@/api/auth'
import {
  useSubscriptionModelPreset,
  type SubscriptionModelListSource,
  type SubscriptionModelListState,
  type SubscriptionModelPresetApi,
} from './useSubscriptionModelPreset'

export type { SubscriptionModelListSource, SubscriptionModelListState }
export type ChatGPTModelListSource = SubscriptionModelListSource
export type ChatGPTModelListState = SubscriptionModelListState

/** Curated/live model list for ONE ChatGPT instance (the config llm.chatgpt
 *  map key): the RPCs address that instance and auth-state events of other
 *  instances are ignored. */
export function useChatGPTModelPreset(enabled: boolean, instance: string): ChatGPTModelListState {
  const api = useMemo<SubscriptionModelPresetApi>(() => ({
    displayName: 'ChatGPT',
    instance,
    getPreset: () => getChatGPTModelPreset(instance),
    fetchModels: () => fetchChatGPTModels(instance),
    getStatus: () => getChatGPTAuthStatus(instance),
    onState: onChatGPTAuthState,
  }), [instance])
  return useSubscriptionModelPreset(enabled, api)
}
