import type { VectorIndexStatus } from '@/types/models'

/**
 * Whether the vector-search path may fire: the query/pattern inputs, the
 * Search button, the Enter shortcut, the auto-search effect, and the result
 * count caption are all gated by this one predicate, so the widget-level
 * gate and the execution-level gates can never drift apart.
 *
 * The index must be ready — searches would otherwise wait on a readiness
 * that never returns. Two deliberate exceptions:
 *
 * - The ADR-124 suspension: the circuit breaker stops the UPDATE pipeline
 *   only, readiness is never dropped, and a live collection keeps serving
 *   queries (ADR-124 rejects failing the search path on suspend), so the
 *   search path stays open while the suspension reason renders inline as
 *   the honest explanation.
 * - The backend's on-demand `idle` (ADR-164 follow-up): a focused, routable
 *   root whose manager has not been built YET. A search is one of the
 *   routed requests that BUILD it — `SearchVectorStore` resolves the focus
 *   manager through the registry, which creates and initializes it under
 *   the process corpus-build slot, then waits (bounded) for readiness — so
 *   gating the widgets here would remove the very action that produces the
 *   index. The wire shape tells this idle apart from the store's pre-RPC
 *   default: only the backend's snapshot carries the focus generation.
 */
export function vectorSearchUsable(
  status: Pick<VectorIndexStatus, 'state' | 'error_kind' | 'focus_generation'>,
): boolean {
  if (status.state === 'ready') return true
  if (status.state === 'unavailable') return status.error_kind === 'suspended'
  return status.state === 'idle' && status.focus_generation !== undefined
}
