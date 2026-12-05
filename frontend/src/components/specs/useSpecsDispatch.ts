import { useCallback } from 'react'
import { useMessageSender } from '@/hooks/useMessageSender'
import { useSpecsStore } from '@/stores/specsStore'
import type { SpecsDispatch } from './specsActions'

/**
 * Dispatch one ready-to-send gesture: send its prompt with the skill in
 * sendMessage's activeSkills slot. Shift-modified gestures go to a fresh
 * session (the research panel's Shift-click contract).
 *
 * send() renders sendMessage failures in-chat itself but RETHROWS when the
 * auto-created session fails (the splash race); the rejection lands on the
 * specs panel's own error banner (specsStore.setError — the research [22]a
 * contract), deliberately NOT a global toast, which could fire while the user
 * is typing into the chat input.
 */
export function useSpecsDispatch() {
  const { send } = useMessageSender()
  return useCallback(
    (dispatch: SpecsDispatch, newSession: boolean) => {
      // Promise.resolve: tolerate a sender that returns void (defensive — the
      // real send is async, but mocks/type skew must not crash a click).
      void Promise.resolve(
        send(
          dispatch.prompt,
          [dispatch.skill],
          undefined,
          undefined,
          undefined,
          { newSession },
        ),
      ).catch((err) => {
        useSpecsStore.getState().setError(
          `Failed to dispatch ${dispatch.skill}: ${
            err instanceof Error ? err.message : 'unknown error'
          }`,
        )
      })
    },
    [send],
  )
}
