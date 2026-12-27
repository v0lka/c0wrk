import { isWebTransport } from '@/api/runtime'
import { isLinuxHost, isMacHost, isWindowsHost } from '@/lib/platform'

/**
 * The Diagnostics hint text, one recipe per desktop host. The on-demand dump
 * channels are properties of the desktop HOST process
 * (desktop/diagnostics_signal_*.go), while `isMacHost`/`isLinuxHost`/
 * `isWindowsHost` read the CLIENT's navigator strings. Over the web-access
 * sidecar the page can be a browser on another machine and OS than the host,
 * so BOTH recipes are withheld there (the Collect button is the writer the
 * page can name for its host). Locally: macOS/Linux name the SIGUSR1 signal,
 * Windows names the `--dump-diagnostics` CLI flag that signals the live
 * instance through its named event.
 */
export function diagnosticsHintText(): string {
  const base =
    "The bundle is the running app's state at the moment you click: every goroutine's stack (what the app was doing), the build and process facts, the sessions with their live-work flags, the projects, the MCP servers' connection state, the skill/agent catalog, and the vector-index registry. It is written only on request, to a file only your user can read, and nothing is sent anywhere — attach it to a bug report."
  if (isWebTransport()) {
    return base
  }
  if (isWindowsHost()) {
    return (
      base +
      ' If the window itself hangs, run c0wrk-desktop --dump-diagnostics from a terminal to ask the running instance to write the same bundle.'
    )
  }
  if (isMacHost() || isLinuxHost()) {
    return (
      base +
      ' If the window itself hangs, send SIGUSR1 to the process from a terminal (kill -USR1 <pid>) to write the same bundle.'
    )
  }
  return base
}
