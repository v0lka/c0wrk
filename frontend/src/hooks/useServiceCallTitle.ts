// The tooltip builder for the one-shot service-call buttons (Optimize prompt,
// Generate commit message). Extracted so BOTH surfaces share one copy of the
// in-flight wording rule.

import { useCallback } from 'react'

/** Build the `title` of a service-call button from its in-flight flag: the
 *  pending label while the call runs, the idle title otherwise. The returned
 *  callback is stable across renders. */
export function useServiceCallTitle(): (pending: boolean, pendingLabel: string, idleTitle: string) => string {
  return useCallback(
    (pending: boolean, pendingLabel: string, idleTitle: string) => (pending ? pendingLabel : idleTitle),
    [],
  )
}
