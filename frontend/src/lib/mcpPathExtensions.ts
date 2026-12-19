// Client-side pre-flight for mcp.path_extensions entries — a UX mirror of
// the backend's save gate (backend/config/mcp_path.go
// ValidateMCPPathExtensions). The backend stays the authoritative gate: the
// same rejection comes back from the RPC if this mirror ever drifts, so the
// only thing this module buys is that a typo surfaces at the input instead
// of after the save round trip.

/**
 * The platform PATH-list separator for a given user-agent string: `;` on
 * Windows, `:` elsewhere (os.PathListSeparator's rule). Split out so both
 * branches are unit-testable regardless of the host the suite runs on.
 */
export function pathListSeparatorForUserAgent(userAgent: string): string {
  return /Windows/i.test(userAgent) ? ';' : ':'
}

/**
 * The PATH-list separator of the host this UI runs on. The desktop backend
 * runs on the same machine, so the client can apply the same rule the
 * backend's gate applies. Falls back to the POSIX separator outside a
 * browser context (SSR, tests without a navigator).
 */
export function pathListSeparator(): string {
  if (typeof navigator === 'undefined') return ':'
  return pathListSeparatorForUserAgent(navigator.userAgent)
}

/**
 * Validates one candidate entry against the current list. Returns the
 * rejection reason, or null when the entry is acceptable to add. Mirrors the
 * backend rule: one directory per entry — non-empty, no surrounding
 * whitespace, no path-list separator (it would silently split the entry once
 * joined onto PATH), no control characters, no duplicate. `~` and `${VAR}`
 * are accepted as-is: the backend resolves them at launch, from the app's
 * environment (on macOS, login-shell files only — the editor hints at this
 * when an entry starts with `${`).
 */
export function validateMCPPathExtension(raw: string, existing: readonly string[]): string | null {
  const entry = raw.trim()
  if (entry === '') return 'Enter a directory.'
  if (entry !== raw) return 'Surrounding whitespace is not allowed.'
  const sep = pathListSeparator()
  if (entry.includes(sep)) {
    return `One directory per entry — the PATH separator “${sep}” cannot appear in it.`
  }
  // eslint-disable-next-line no-control-regex -- a literal NUL is exactly what is being rejected
  if (/[\x00\n\r]/.test(entry)) return 'Control characters are not allowed.'
  if (existing.includes(entry)) return 'This directory is already in the list.'
  return null
}

/** Element-wise list equality (order-sensitive). */
export function sameStringList(a: readonly string[], b: readonly string[]): boolean {
  if (a.length !== b.length) return false
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false
  }
  return true
}
