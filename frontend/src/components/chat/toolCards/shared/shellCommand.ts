/**
 * Shell-command formatting for the bash_exec / posh_exec card tooltips.
 *
 * Pure string transforms — no React, no DOM — so the tooltip payload is
 * unit-testable in isolation. The Markdown the card tooltip renders is a
 * fenced code block in the tool's own dialect (`bash` / `powershell`); the
 * app-wide Markdown pipeline (rehype-highlight) provides the syntax
 * highlighting, and the command itself is FORMATTED here: split into one
 * top-level command per line at the chain/pipeline separators (`&&`, `||`,
 * `|`, `;`), with the operator kept at the end of its line so the tooltip
 * reads as a list of commands and the text stays copy-pasteable (bash and
 * PowerShell both accept a newline directly after those operators).
 */

export type ShellDialect = 'bash' | 'powershell'

/** Top-level separators the formatter splits on. Deliberately excludes a
 * single `&`: in PowerShell it is the CALL operator (`& 'C:\Program Files
 * \App.exe'`), never a job separator, so splitting on it would corrupt a
 * legitimate invocation. */
const SEPARATORS = ['&&', '||', '|', ';'] as const

/**
 * Split a command into one segment per top-level command, one per line.
 *
 * "Top level" means outside single/double quotes, outside `$( … )` command
 * substitutions (tracked to any nesting depth, including inside double
 * quotes, where bash still substitutes), and outside legacy backtick
 * substitutions. A literal newline in the input is already a command
 * boundary and splits too. The text is otherwise verbatim — no
 * re-quoting, no whitespace normalization inside a segment.
 */
export function formatShellCommand(command: string): string {
  const segments: string[] = []
  let segment = ''

  const flush = (): void => {
    const trimmed = segment.trim()
    if (trimmed !== '') segments.push(trimmed)
    segment = ''
  }

  let quote: "'" | '"' | null = null
  let subDepth = 0
  let inBacktick = false
  let escaped = false

  for (let i = 0; i < command.length; i++) {
    const ch = command[i]!

    // A backslash escapes the next character verbatim (bash outside single
    // quotes; PowerShell inside double quotes). The escaped char never opens
    // a quote or matches a separator.
    if (escaped) {
      segment += ch
      escaped = false
      continue
    }

    if (quote !== "'") {
      if (ch === '\\') {
        segment += ch
        escaped = true
        continue
      }
      if (inBacktick) {
        if (ch === '`') inBacktick = false
        segment += ch
        continue
      }
      if (ch === '`') {
        inBacktick = true
        segment += ch
        continue
      }
      if (ch === '$' && command[i + 1] === '(') {
        subDepth++
        segment += '$('
        i++
        continue
      }
      if (ch === ')' && subDepth > 0) {
        subDepth--
        segment += ch
        continue
      }
    }

    if (quote !== null) {
      if (ch === quote) quote = null
      segment += ch
      continue
    }

    if (ch === "'" || ch === '"') {
      quote = ch
      segment += ch
      continue
    }

    // A literal newline is a command boundary of its own.
    if (ch === '\n') {
      flush()
      continue
    }

    // Top-level separator — only when NOT inside a command substitution
    // (quote/backtick states are already consumed above). The operator is
    // kept at the END of the current line.
    const sep = subDepth === 0 ? SEPARATORS.find((s) => command.startsWith(s, i)) : undefined
    if (sep !== undefined) {
      segment += sep
      flush()
      i += sep.length - 1
      continue
    }

    segment += ch
  }
  flush()

  return segments.join('\n')
}

/** Length of the longest run of backticks in `text` (0 when none). */
function longestBacktickRun(text: string): number {
  let longest = 0
  let run = 0
  for (let i = 0; i < text.length; i++) {
    if (text[i] === '`') {
      run++
      if (run > longest) longest = run
    } else {
      run = 0
    }
  }
  return longest
}

/**
 * Build the Markdown the shell card tooltip renders: the formatted command
 * as ONE fenced code block in the tool's dialect, highlighted by the shared
 * Markdown pipeline (rehype-highlight). Empty command → empty string, so the
 * caller can skip the tooltip entirely.
 *
 * The fence is grown past any backtick run inside the command (CommonMark
 * fence rule) so a command containing backticks — including literal ```
 * runs — cannot terminate its own code block early.
 */
export function shellCommandMarkdown(command: string, dialect: ShellDialect): string {
  const formatted = formatShellCommand(command)
  if (formatted === '') return ''
  const fence = '`'.repeat(Math.max(3, longestBacktickRun(formatted) + 1))
  return `${fence}${dialect}\n${formatted}\n${fence}`
}
