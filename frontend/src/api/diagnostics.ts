// App-level diagnostics API wrappers

import { getApp } from './runtime'
import { logger } from '@/lib/logger'
import { isDiagnosticsDump } from '@/types/guards'
import type { DiagnosticsDump } from '@/types/models'

/**
 * Collect one on-demand app-level diagnostics bundle: the backend writes the
 * all-goroutine stack dump plus a JSON snapshot of the running app (process
 * and build facts, sessions with their live-work flags, projects, MCP
 * servers, the skill/agent catalog, the per-root vector registry) under
 * ~/.c0wrk/diagnostics/ as a 0600 file and returns where it landed. Works in
 * No Project too. Nothing is collected automatically — this RPC and the
 * SIGUSR1 handler are the only writers (specs/domains/diagnostics.md).
 */
export async function dumpDiagnostics(): Promise<DiagnosticsDump> {
  try {
    const app = getApp()
    const result = await app.DumpDiagnostics()
    if (!isDiagnosticsDump(result)) {
      logger.error('dumpDiagnostics: unexpected response shape', result)
      throw new Error('unexpected diagnostics response shape')
    }
    return result
  } catch (err) {
    logger.error('Failed to dump diagnostics:', err)
    throw err
  }
}
