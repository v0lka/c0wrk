// Pure tool-card HEADER-TITLE resolution — the single source shared by the
// card renderer (components/chat/toolCards/toolCardRegistry.ts) and the
// chat-search corpus (lib/chatSearch.ts).
//
// A tool card's header renders `verb: title`, where the title is the
// arg-extracted value (ToolCard.tsx computes
// `attachmentName ?? config.extractTitle(parsedArgs, rawArgs)`). That string
// is REAL rendered text, so the corpus counts it as the tool item's
// 'headerTitle' field and the card marks it in place (SearchMarkText inside
// titleNode) — a header match always lights up where it was counted. The
// verb, the status/tool icons and the MCP badge stay chrome: never corpus.
//
// Parity contract (pinned by toolCardRegistry.test.ts): every TOOL_CONFIGS
// entry's extractTitle IS its TOOL_TITLE_EXTRACTORS member (same function
// reference — the card cannot drift from the corpus at the definition site),
// and resolveTitleExtractor mirrors resolveCardConfig's branch resolution
// (MCP source, cached/batched suffixes, unknown-tool fallback).
//
// Kept as a pure lib module (see lib/compactToolCards.ts for the same
// pattern) so the corpus never imports from the component layer.

import {
  extractBashTitle, extractDirTitle, extractDelegationId,
  extractDelegateIdTitle, extractDelegateListTitle, extractAttachmentTitle,
  extractDeclarePlanTitle, extractDelegateTitle, extractExecutePlanTitle,
  extractFileTitle, extractFactsTitle, extractMemoTitle,
  extractProposeGoalTitle, extractReflectTitle,
  extractSearchTitle, extractStepOutputTitle, extractUrlTitle,
  extractWaitTitle,
} from './toolCardExtractors'

type Args = Record<string, unknown> | undefined

/** (parsedArgs, rawArgs) → the header title text the card renders. */
export type TitleExtractor = (parsedArgs: Args, rawArgs: string) => string

const CACHED_SUFFIX = ' (cached)'
const BATCHED_SUFFIX = ' (batched)'

/** The call's base tool name with a cached/batched emission suffix stripped —
 *  the single shared strip for every keyed lookup (` (cached)` re-emissions
 *  from tool_result_read / ` (batched)` batch sub-calls are emission variants
 *  of the SAME call and render through the ORIGINAL tool). Card config
 *  resolution (resolveCardConfig), body result parsing (ToolCard's toolName
 *  prop) and the corpus's per-tool set gates (lib/chatSearch) all key this
 *  base name; the header title keeps resolving the RAW name
 *  (resolveTitleExtractor strips the same suffixes through this function). */
export function baseToolName(toolName: string): string {
  if (toolName.endsWith(CACHED_SUFFIX)) return toolName.slice(0, -CACHED_SUFFIX.length)
  if (toolName.endsWith(BATCHED_SUFFIX)) return toolName.slice(0, -BATCHED_SUFFIX.length)
  return toolName
}

// One shared closure for the two keys that render the same static title —
// the identity test pins read_evidence and read_final_result to the SAME
// function object (MEMORY_FINAL_CONFIG backs both card configs).
const previousResultTitle: TitleExtractor = () => 'previous result'

/** Per-tool title extractors. Every TOOL_CONFIGS entry reuses its map member
 *  (identity-pinned by the registry test), so the card header and the corpus
 *  field can never disagree on what a header shows. Literally keyed (via
 *  `satisfies`, not `Record`) so a registry config referencing a mistyped
 *  member fails at compile time; dynamic lookups go through
 *  `TOOL_TITLE_EXTRACTORS_INDEXED` below. */
const TOOL_TITLE_EXTRACTORS = {
  bash_exec: extractBashTitle,
  posh_exec: extractBashTitle,
  write_file: extractFileTitle,
  edit_file: extractFileTitle,
  read_file: extractFileTitle,
  read_skill_resource: extractFileTitle,
  create_directory: extractDirTitle,
  delete_file: extractDirTitle,
  delete_directory: extractDirTitle,
  glob: extractSearchTitle,
  ripgrep: extractSearchTitle,
  semantic_search: extractSearchTitle,
  web_search: extractSearchTitle,
  list_directory: extractDirTitle,
  update_checklist: () => 'checklist',
  declare_step_complete: () => 'step complete',
  store_fact: (args, raw) => extractMemoTitle('store_fact', args, raw),
  web_fetch: extractUrlTitle,
  // Blackboard / memory operations
  read_step_output: extractStepOutputTitle,
  read_final_result: previousResultTitle,
  read_evidence: previousResultTitle,
  list_step_outputs: () => 'available steps',
  search_facts: extractFactsTitle,
  read_attachment: extractAttachmentTitle,
  cancel_delegation: extractDelegationId,
  // Waiting tools
  wait: extractWaitTitle,
  wait_for_one: extractDelegateIdTitle,
  wait_for_all: extractDelegateListTitle,
  // Orchestration primitives
  delegate: extractDelegateTitle,
  reflect: extractReflectTitle,
  declare_plan: extractDeclarePlanTitle,
  execute_plan: extractExecutePlanTitle,
  propose_goal: extractProposeGoalTitle,
} satisfies Record<string, TitleExtractor>

export { TOOL_TITLE_EXTRACTORS }

/** `Record`-typed view of the same object for DYNAMIC (runtime-name) lookups
 *  under `noUncheckedIndexedAccess` — presence is the lookup's answer, not a
 *  type assumption. */
const TOOL_TITLE_EXTRACTORS_INDEXED: Record<string, TitleExtractor | undefined> = TOOL_TITLE_EXTRACTORS

/** Resolves the title extractor exactly the way resolveCardConfig resolves
 *  the card config: an MCP-sourced tool titles with its full tool name,
 *  cached/batched variants resolve through their original tool (falling back
 *  to the original name itself for unknown tools), and an unknown tool falls
 *  back to its own name. */
export function resolveTitleExtractor(toolName: string, source?: string): TitleExtractor {
  if (source && source !== '' && source !== 'core') return () => toolName
  // Cached/batched variants resolve through their original tool (baseToolName
  // strips the emission suffix), falling back to the original name itself for
  // unknown tools.
  const originalName = baseToolName(toolName)
  if (originalName !== toolName) {
    return TOOL_TITLE_EXTRACTORS_INDEXED[originalName] ?? (() => originalName)
  }
  return TOOL_TITLE_EXTRACTORS_INDEXED[toolName] ?? (() => toolName)
}

export interface ToolHeaderTitleInput {
  toolName: string
  source?: string
  parsedArgs?: Record<string, unknown>
  args: string
  attachmentName?: string
}

/** The exact header title text a tool card renders (ToolCard's `title`).
 *
 *  read_attachment parity bound: the card prefers the persisted attachment
 *  name (baked into tool-call metadata), then a RUNTIME attachment-store
 *  lookup (`useAttachmentName`) the pure corpus cannot see, then the raw id.
 *  The corpus counts ONLY the persisted name — when the card falls back
 *  below it (live calls whose event predates the backend resolver), the
 *  corpus counts nothing for this card's header. Counted ⊆ shown, never the
 *  reverse: a counted header match can always light up where it was counted. */
export function toolHeaderTitle(item: ToolHeaderTitleInput): string {
  const isCached = item.toolName.endsWith(CACHED_SUFFIX)
  const isBatched = item.toolName.endsWith(BATCHED_SUFFIX)
  const isReadAttachment = !isCached && !isBatched && item.toolName === 'read_attachment'
  if (isReadAttachment) return item.attachmentName ?? ''
  return resolveTitleExtractor(item.toolName, item.source)(item.parsedArgs, item.args)
}
