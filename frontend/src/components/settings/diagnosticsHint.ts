import { isWebTransport } from '@/api/runtime'
import { isLinuxHost, isMacHost } from '@/lib/platform'

/**
 * The Diagnostics hint text. The SIGUSR1 fallback sentence is named only on a
 * LOCAL macOS/Linux host: the signal handler is a property of the desktop host
 * process (desktop/diagnostics_signal_unix.go — build-tagged darwin||linux),
 * while `isMacHost`/`isLinuxHost` read the CLIENT's navigator strings. Over
 * the web-access sidecar the page can be a browser on another machine and OS
 * than the host, so the sentence is withheld there (the Collect button is the
 * writer the page can name for its host); on Windows — local or web — the RPC
 * is likewise the only bundle writer, so the hint never prescribes a command
 * that does not exist.
 */
export function diagnosticsHintText(): string {
  const base =
    "The bundle is the running app's state at the moment you click: every goroutine's stack (what the app was doing), the build and process facts, the sessions with their live-work flags, the projects, the MCP servers' connection state, the skill/agent catalog, and the vector-index registry. It is written only on request, to a file only your user can read, and nothing is sent anywhere — attach it to a bug report."
  if (!isWebTransport() && (isMacHost() || isLinuxHost())) {
    return (
      base +
      ' If the window itself hangs, send SIGUSR1 to the process from a terminal (kill -USR1 <pid>) to write the same bundle.'
    )
  }
  return base
}
