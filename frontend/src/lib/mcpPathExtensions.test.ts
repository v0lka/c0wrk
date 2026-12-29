import { describe, expect, it } from 'vitest'
import { pathListSeparatorForUserAgent, sameStringList, validateMCPPathExtension } from './mcpPathExtensions'

describe('pathListSeparatorForUserAgent', () => {
  it('maps a Windows user-agent to ";" and everything else to ":"', () => {
    expect(pathListSeparatorForUserAgent('Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36')).toBe(';')
    expect(pathListSeparatorForUserAgent('Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7)')).toBe(':')
    expect(pathListSeparatorForUserAgent('Mozilla/5.0 (X11; Linux x86_64)')).toBe(':')
  })
})

describe('sameStringList', () => {
  it('is order-sensitive element-wise equality', () => {
    expect(sameStringList([], [])).toBe(true)
    expect(sameStringList(['a', 'b'], ['a', 'b'])).toBe(true)
    expect(sameStringList(['a', 'b'], ['b', 'a'])).toBe(false)
    expect(sameStringList(['a'], ['a', 'b'])).toBe(false)
  })
})

describe('validateMCPPathExtension', () => {
  // The suite runs under jsdom's non-Windows user-agent, so the POSIX
  // separator (":") is the one an entry may not carry.
  it('accepts a plain, a tilde-prefixed and a ${VAR}-prefixed directory', () => {
    expect(validateMCPPathExtension('/opt/tools/bin', [])).toBeNull()
    expect(validateMCPPathExtension('~/.nvm/versions/node/v20/bin', [])).toBeNull()
    expect(validateMCPPathExtension('${NVM_DIR}/versions/node/v22/bin', [])).toBeNull()
  })

  it('rejects an empty entry', () => {
    expect(validateMCPPathExtension('', [])).toContain('Enter a directory')
    expect(validateMCPPathExtension('   ', [])).toContain('Enter a directory')
  })

  it('rejects an entry carrying the path-list separator', () => {
    expect(validateMCPPathExtension('/opt/bin:/usr/bin', [])).toContain('PATH separator')
  })

  it('rejects surrounding whitespace', () => {
    expect(validateMCPPathExtension(' /opt/bin ', [])).toContain('whitespace')
  })

  it('rejects control characters', () => {
    // Embedded, not trailing: a trailing newline is whitespace, which the
    // whitespace rule below catches first after trimming.
    expect(validateMCPPathExtension('/opt/bin\n/usr', [])).toContain('Control characters')
    expect(validateMCPPathExtension('/opt/\x00bin', [])).toContain('Control characters')
  })

  it('rejects a duplicate of an existing entry', () => {
    expect(validateMCPPathExtension('/opt/bin', ['/opt/bin'])).toContain('already in the list')
    expect(validateMCPPathExtension('/opt/other', ['/opt/bin'])).toBeNull()
  })
})
