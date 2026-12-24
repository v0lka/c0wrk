import { useCallback, useEffect, useRef, useState } from 'react'
import { logger } from '@/lib/logger'
import { subscriptionAuthEventTargets } from '@/types/events'
import type { SubscriptionAuthEventData } from '@/types/events'
import type { SubscriptionAuthStatusResponse } from '@/types/models'

export interface ProviderAuthFlowApi {
  displayName: string
  /** The typed instance (config llm.chatgpt / llm.kimi map key) this flow
   *  is bound to: every status/sign-in RPC addresses it, and auth-state
   *  events of OTHER instances are ignored. */
  instance: string
  getStatus: () => Promise<SubscriptionAuthStatusResponse>
  startSignIn: () => Promise<unknown>
  beforeSignIn?: () => Promise<void>
  cancelSignIn: () => Promise<void>
  signOut: () => Promise<void>
  onState: (callback: (data: SubscriptionAuthEventData) => void) => () => void
}

/** Shared subscription sign-in state. Status reads are epoch-guarded so a
 * slow earlier snapshot cannot overwrite a newer flow transition.
 *
 * Per-instance contract: the flow state (status / signInBusy / authError)
 * belongs to `api.instance` and is NOT reset when the instance prop changes —
 * every consumer must key its per-instance component by instance name (the
 * accordions do), so an instance switch remounts the hook and resets the
 * state. A consumer that re-renders with a different instance without
 * remounting would render the previous instance's posture on the new one. */
export function useProviderAuthFlow(api: ProviderAuthFlowApi) {
  const [status, setStatus] = useState<SubscriptionAuthStatusResponse | null>(null)
  const [signInBusy, setSignInBusy] = useState(false)
  const signInInitiatedLocally = useRef(false)
  const [signOutBusy, setSignOutBusy] = useState(false)
  const [authError, setAuthError] = useState<string | null>(null)
  const statusEpoch = useRef(0)

  const refreshStatus = useCallback(async () => {
    const epoch = ++statusEpoch.current
    try {
      const snapshot = await api.getStatus()
      if (epoch !== statusEpoch.current) return
      setStatus(snapshot)
    } catch (err) {
      logger.warn(`${api.displayName} auth status refresh failed:`, err)
    }
  }, [api])

  useEffect(() => {
    void refreshStatus()
  }, [refreshStatus])

  useEffect(() => {
    return api.onState((data) => {
      // Another instance's transition must not flip THIS panel's UI: two
      // ChatGPT (or Kimi) subscriptions can sign in and out independently.
      if (!subscriptionAuthEventTargets(data, api.instance)) return
      switch (data.state) {
        case 'pending':
          setSignInBusy(true)
          break
        case 'success':
          signInInitiatedLocally.current = false
          setSignInBusy(false)
          setAuthError(null)
          void refreshStatus()
          break
        case 'error':
          signInInitiatedLocally.current = false
          setSignInBusy(false)
          setAuthError(data.error || 'Sign-in failed')
          void refreshStatus()
          break
        case 'cancelled':
          signInInitiatedLocally.current = false
          setSignInBusy(false)
          void refreshStatus()
          break
      }
    })
  }, [api, refreshStatus])

  useEffect(() => {
    if (status === null || signInInitiatedLocally.current) return
    setSignInBusy(status.in_flight)
  }, [status])

  const handleSignIn = useCallback(async () => {
    setAuthError(null)
    signInInitiatedLocally.current = true
    setSignInBusy(true)
    try {
      if (api.beforeSignIn) await api.beforeSignIn()
      await api.startSignIn()
    } catch (err) {
      signInInitiatedLocally.current = false
      setSignInBusy(false)
      setAuthError(err instanceof Error ? err.message : String(err))
    }
  }, [api])

  const handleCancel = useCallback(async () => {
    try {
      await api.cancelSignIn()
    } catch (err) {
      signInInitiatedLocally.current = false
      setSignInBusy(false)
      setAuthError(err instanceof Error ? err.message : String(err))
      void refreshStatus()
    }
  }, [api, refreshStatus])

  const handleSignOut = useCallback(async () => {
    setAuthError(null)
    setSignOutBusy(true)
    try {
      await api.signOut()
    } catch (err) {
      setAuthError(err instanceof Error ? err.message : String(err))
    } finally {
      setSignOutBusy(false)
      void refreshStatus()
    }
  }, [api, refreshStatus])

  return { status, signInBusy, signOutBusy, authError, handleSignIn, handleCancel, handleSignOut }
}

export type ProviderAuthFlowState = ReturnType<typeof useProviderAuthFlow>
