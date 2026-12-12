// Unit tests for the shared entry-listing display-line splitter
// (lib/lineResultTools.ts) — the single source BOTH the SearchBody/ListDirBody
// bodies and the chat-search corpus run, so a counted match is always a
// rendered line and the two sides cannot drift.
import { describe, expect, it } from 'vitest'
import { LINE_RESULT_TOOLS, lineResultDisplayLines } from './lineResultTools'
import { TOOL_CONFIGS } from '@/components/chat/toolCards/toolCardRegistry'

describe('lineResultDisplayLines', () => {
  it('keeps non-blank lines in order and drops blank/whitespace-only lines', () => {
    expect(lineResultDisplayLines('one\n\ntwo\nthree')).toEqual(['one', 'two', 'three'])
    expect(lineResultDisplayLines('one\n\n  \ntwo\n')).toEqual(['one', 'two'])
    expect(lineResultDisplayLines('')).toEqual([])
    expect(lineResultDisplayLines('\n\n')).toEqual([])
    // Interior text of a line is untouched (tabs/columns stay part of the
    // display text ListDirBody renders).
    expect(lineResultDisplayLines('main.go\tfile\t1200')).toEqual(['main.go\tfile\t1200'])
  })
})

describe('LINE_RESULT_TOOLS', () => {
  it('covers exactly the registry entries rendered by SearchBody/ListDirBody', () => {
    // SearchBody cards: glob/ripgrep/semantic_search/web_search share
    // SEARCH_CONFIG; ListDirBody: list_directory (LIST_DIR_CONFIG). The
    // registry test pins the corpus↔registry sync for the other per-tool
    // sets (compact/diff/args); this pins the line-result set the same way.
    for (const toolName of ['glob', 'ripgrep', 'semantic_search', 'web_search', 'list_directory']) {
      expect(TOOL_CONFIGS[toolName]?.Body, `${toolName} renders a listing body`).toBeDefined()
      expect(LINE_RESULT_TOOLS.has(toolName), `${toolName} is corpus-partitioned`).toBe(true)
    }
    expect([...LINE_RESULT_TOOLS].sort()).toEqual(['glob', 'list_directory', 'ripgrep', 'semantic_search', 'web_search'])
  })
})
