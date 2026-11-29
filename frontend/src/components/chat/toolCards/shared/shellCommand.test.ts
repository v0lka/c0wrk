import { describe, it, expect } from 'vitest'

import { formatShellCommand, shellCommandMarkdown } from './shellCommand'

describe('formatShellCommand', () => {
  it('keeps a single command verbatim', () => {
    expect(formatShellCommand('ls -la /tmp')).toBe('ls -la /tmp')
  })

  it('trims outer whitespace of a single command', () => {
    expect(formatShellCommand('  go build ./...  ')).toBe('go build ./...')
  })

  it('splits at top-level &&, ||, | and ; keeping the operator at end of line', () => {
    expect(formatShellCommand('cd /tmp && ls | grep foo; echo done')).toBe(
      'cd /tmp &&\nls |\ngrep foo;\necho done',
    )
    expect(formatShellCommand('a || b')).toBe('a ||\nb')
  })

  it('splits at operators without surrounding spaces', () => {
    expect(formatShellCommand('foo&&bar|baz')).toBe('foo&&\nbar|\nbaz')
  })

  it('never splits inside double or single quotes', () => {
    expect(formatShellCommand('echo "a | b && c" && ls')).toBe('echo "a | b && c" &&\nls')
    expect(formatShellCommand("echo 'x | y' | wc -l")).toBe("echo 'x | y' |\nwc -l")
  })

  it('never splits inside $(…) command substitutions, at any nesting depth', () => {
    expect(formatShellCommand('echo $(sort | uniq -c) && ls')).toBe('echo $(sort | uniq -c) &&\nls')
    expect(formatShellCommand('x=$(outer $(inner | deep) end) | cat')).toBe(
      'x=$(outer $(inner | deep) end) |\ncat',
    )
  })

  it('never splits inside legacy backtick substitutions', () => {
    expect(formatShellCommand('echo `ls | wc -l` && true')).toBe('echo `ls | wc -l` &&\ntrue')
  })

  it('treats escaped characters as inert (no separator match)', () => {
    expect(formatShellCommand('echo a\\|b && ls')).toBe('echo a\\|b &&\nls')
  })

  it('splits on literal newlines already present in the command', () => {
    expect(formatShellCommand('go vet ./...\n go test ./...')).toBe('go vet ./...\ngo test ./...')
  })

  it('does NOT split on a single & (PowerShell call operator)', () => {
    expect(formatShellCommand("& 'C:\\Program Files\\App.exe' --flag")).toBe(
      "& 'C:\\Program Files\\App.exe' --flag",
    )
  })

  it('drops empty segments left by doubled separators', () => {
    expect(formatShellCommand('a && && b')).toBe('a &&\n&&\nb')
  })

  it('returns an empty string for a whitespace-only command', () => {
    expect(formatShellCommand('   ')).toBe('')
  })
})

describe('shellCommandMarkdown', () => {
  it('renders a bash fenced code block with the formatted command', () => {
    expect(shellCommandMarkdown('cd /tmp && ls | head', 'bash')).toBe(
      '```bash\ncd /tmp &&\nls |\nhead\n```',
    )
  })

  it('renders a powershell fenced code block for the posh dialect', () => {
    expect(shellCommandMarkdown('Get-Process | Sort-Object CPU', 'powershell')).toBe(
      '```powershell\nGet-Process |\nSort-Object CPU\n```',
    )
  })

  it('grows the fence past embedded backtick runs (CommonMark fence rule)', () => {
    // A ``` run inside the command would terminate a 3-backtick fence early;
    // the fence must outgrow the longest run.
    const cmd = 'echo ```nested``` && ls'
    const md = shellCommandMarkdown(cmd, 'bash')
    expect(md.startsWith('````bash\n')).toBe(true)
    expect(md.endsWith('\n````')).toBe(true)
    expect(md).toContain('echo ```nested``` &&\nls')
  })

  it('grows the fence past a single embedded backtick', () => {
    const md = shellCommandMarkdown('echo `pwd`', 'bash')
    // One inner backtick → the minimal 3-backtick fence still outgrows it.
    expect(md.startsWith('```bash\n')).toBe(true)
    expect(md).toContain('echo `pwd`')
  })

  it('returns an empty string for an empty command so the caller skips the tooltip', () => {
    expect(shellCommandMarkdown('', 'bash')).toBe('')
    expect(shellCommandMarkdown('  ', 'bash')).toBe('')
  })
})
