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
  // The pre-start window bookkeeping: signInFlowStarted flips only when
  // startSignIn has been handed to the backend; signInCancelRequested
  // records a cancel that landed before that point (inside the beforeSignIn
  // flush) for handleSignIn to honor between the flush and the start.
  const signInFlowStarted = useRef(false)
  const signInCancelRequested = useRef(false)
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
          signInFlowStarted.current = false
          setSignInBusy(false)
          setAuthError(null)
          void refreshStatus()
          break
        case 'error':
          signInInitiatedLocally.current = false
          signInFlowStarted.current = false
          setSignInBusy(false)
          setAuthError(data.error || 'Sign-in failed')
          void refreshStatus()
          break
        case 'cancelled':
          signInInitiatedLocally.current = false
          signInFlowStarted.current = false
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
    signInCancelRequested.current = false
    setSignInBusy(true)
    try {
      if (api.beforeSignIn) await api.beforeSignIn()
      // A cancel accepted during the beforeSignIn flush window must win:
      // no backend flow exists yet, so the cancellation is a local abort —
      // handleCancel recorded the intent instead of round-tripping a
      // cancelSignIn the backend would refuse.
      if (signInCancelRequested.current) {
        signInInitiatedLocally.current = false
        signInCancelRequested.current = false
        setSignInBusy(false)
        return
      }
      signInFlowStarted.current = true
      await api.startSignIn()
    } catch (err) {
      signInInitiatedLocally.current = false
      signInFlowStarted.current = false
      setSignInBusy(false)
      setAuthError(err instanceof Error ? err.message : String(err))
    }
  }, [api])

  const handleCancel = useCallback(async () => {
    if (!signInFlowStarted.current) {
      // The cancel landed in the pre-start window (the beforeSignIn flush
      // or between attempts): there is no backend flow to cancel and a
      // cancelSignIn round-trip would come back refused. Record the intent
      // for the in-flight handleSignIn to honor and KEEP the waiting
      // posture: releasing it here would let a second Sign In start while
      // the first attempt is still inside the flush — that second entry
      // resets the recorded intent, so the first attempt would resume and
      // open the very browser flow the user just cancelled. The suspended
      // handleSignIn releases the posture when it concludes the abort.
      signInCancelRequested.current = true
      void refreshStatus()
      return
    }
    try {
      await api.cancelSignIn()
    } catch (err) {
      signInInitiatedLocally.current = false
      signInFlowStarted.current = false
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
