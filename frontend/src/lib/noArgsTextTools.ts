// Tools whose card bodies never render their `args` JSON as text — the
// single source of truth shared by the chat-search corpus and the tool-card
// registry's sync test.
//
// These bodies show only the RESULT (or nothing): the args reach the DOM
// exclusively through the arg-extracted header title ('headerTitle', the
// same map the card renders through) or a hover tooltip (not corpus —
// tooltip-only text, same rule as plan/subagent descriptions). Counting the
// raw args JSON for them promises matches the card can never highlight —
// e.g. every unified-diff context line of a `write_file (cached)` result is
// inside the counted-but-invisible args of the original read — so the
// corpus drops the 'args' field for exactly these tools (see
// lib/chatSearch.ts, `extractFields`).
//
// NOT here (their bodies DO render args-derived text, so their args field
// stays):
//   - GenericBody (wait / wait_for_one / wait_for_all / unknown tools):
//     renders an "Arguments" block through SearchMarkText,
//   - MemoBody (update_checklist / declare_step_complete) and MemoryBody's
//     store_fact: render the payload extracted from args,
//   - McpBody tools (any non-core `source`): the corpus gates those by
//     source, not by name — MCP tool names are arbitrary (see
//     extractFields).
//
// Kept as a pure lib module (no component imports) so the corpus consumes
// it without a layering violation; the registry test asserts the set stays
// in sync with the bodies actually configured (toolCardRegistry.test.ts).

/** Tool names whose bodies render NO args text anywhere. */
export const NO_ARGS_TEXT_TOOLS: ReadonlySet<string> = new Set([
  // BashBody: the ANSI result only — the command lives in the header title
  // and the hover tooltip.
  'bash_exec',
  'posh_exec',
  // FileReadBody: the result slice — the path is the header title/link.
  'read_file',
  'read_skill_resource',
  // SearchBody / ListDirBody: result entry rows — pattern/path are header
  // title text.
  'glob',
  'ripgrep',
  'semantic_search',
  'web_search',
  'list_directory',
  // WebFetchBody: the fetched page only — the URL is the header title.
  'web_fetch',
  // MemoryBody for the READ operations: renders only the result (their args
  // carry no content payload). store_fact is the deliberate exception —
  // MemoryBody shows its args.content there, so its args field stays.
  'read_step_output',
  'read_final_result',
  'read_evidence',
  'list_step_outputs',
  'search_facts',
])
