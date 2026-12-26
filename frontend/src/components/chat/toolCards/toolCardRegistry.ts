import type { ComponentType } from 'react'
import type { LucideIcon } from 'lucide-react'
import {
  Terminal, FilePen, FileText, FolderPlus, Trash2,
  Search, FolderOpen, ClipboardCheck, StickyNote,
  Globe, Puzzle, Wrench,
  Brain, Layers, History, ListTree,
  BookOpen, Ban, Clock, Hourglass,
  Users, RotateCcw, ClipboardList, PlayCircle, Target,
} from 'lucide-react'
import { extractFileHint, extractBashHint, extractSearchHint, extractMcpHint } from '@/lib/toolCardExtractors'
// Header titles come from the SHARED map (lib/toolCardTitles.ts): the corpus
// counts exactly this text as a tool card's 'headerTitle' field, so the
// config must reference the same extractor the corpus resolves — an identity
// test in toolCardRegistry.test.ts pins every config to its map member.
import { TOOL_TITLE_EXTRACTORS, baseToolName } from '@/lib/toolCardTitles'
import { BashBody } from './bodies/BashBody'
import type { ShellDialect } from './shared/shellCommand'
import { FileChangeBody } from './bodies/FileChangeBody'
import { FileReadBody } from './bodies/FileReadBody'
import { SearchBody } from './bodies/SearchBody'
import { ListDirBody } from './bodies/ListDirBody'
import { WebFetchBody } from './bodies/WebFetchBody'
import { McpBody } from './bodies/McpBody'
import { MemoBody } from './bodies/MemoBody'
import { MemoryBody } from './bodies/MemoryBody'
import { GenericBody } from './bodies/GenericBody'

type Args = Record<string, unknown> | undefined

export interface ToolBodyProps {
  parsedArgs?: Record<string, unknown>
  args: string
  result?: string
  resultLen?: number
  status: 'running' | 'success' | 'error' | 'awaiting_confirmation'
  /**
   * The call's base tool name with any cached/batched suffix already
   * stripped (ToolCard's baseToolName). Bodies use it to pick a result
   * parser (e.g. SearchBody's per-tool entry shapes) — parsedArgs carry the
   * args, but never the tool identity.
   */
  toolName?: string
  /**
   * Chat-search mark token for this card's 'result' corpus field — null when
   * the field holds no matches (or no search is active). Plain-text bodies
   * forward it to SearchMarkText (see components/chat/SearchMarkText.tsx).
   */
  resultHighlight?: string | null
  /** Same contract as `resultHighlight`, for the 'args' corpus field. */
  argsHighlight?: string | null
  /**
   * True while the currently navigated match belongs to this card. Bodies
   * latch their truncation expanded when it flips (the active match must be
   * on screen, not hidden behind a "Show more"/"Show all" fold).
   */
  searchActive?: boolean
  /**
   * Navigation stamp for the reveal latch (the search store's activeIndex):
   * it changes on every next/prev step, INCLUDING steps within this card,
   * where `searchActive` itself stays true. Bodies include it in the latch
   * effect's deps so an explicit "Show less" still re-opens on the NEXT
   * landing in the same card — the useSearchReveal contract (an explicit
   * landing re-arms the latch: the highlighted text must be on screen).
   */
  searchNavStamp?: number
}

export interface CardConfig {
  icon: LucideIcon
  verb: string
  extractTitle: (parsedArgs: Args, rawArgs: string) => string
  extractHint?: (parsedArgs: Args, rawArgs: string) => string | undefined
  Body: ComponentType<ToolBodyProps> | null
  /**
   * Shell dialect of the tool's `command` arg — set ONLY on shell-exec cards
   * (bash_exec / posh_exec). ToolCard uses it to build the card's overflow
   * tooltip: the full command rendered as a syntax-highlighted, formatted
   * code block in the tool's own dialect (see shared/shellCommand.ts).
   */
  shellDialect?: ShellDialect
  /**
   * True when the tool parks in a long wait the user can cut short from the
   * card header while it runs — ToolCard renders the "Interrupt wait" action
   * (main-flow cards only, never cached/batched emission variants). Set ONLY
   * on the wait-family configs (wait / wait_for_one / wait_for_all); every
   * other card stays non-interruptible because ToolCard gates the button on
   * this flag (fail-closed: an undeclared config can never show it).
   */
  interruptible?: boolean
}

const EXEC_CONFIG: CardConfig = {
  icon: Terminal, verb: 'Executed',
  extractTitle: TOOL_TITLE_EXTRACTORS.bash_exec, extractHint: extractBashHint,
  Body: BashBody,
  shellDialect: 'bash',
}

// posh_exec — the Windows twin of bash_exec: the same `command` arg shape
// (fl1nt tools/shell_invocation.go), so the same title/hint extractors and
// the same result body apply; only the tooltip's highlight dialect differs.
const POSH_EXEC_CONFIG: CardConfig = {
  icon: Terminal, verb: 'Executed',
  extractTitle: TOOL_TITLE_EXTRACTORS.posh_exec, extractHint: extractBashHint,
  Body: BashBody,
  shellDialect: 'powershell',
}

const FILE_CHANGE_CONFIG: CardConfig = {
  icon: FilePen, verb: 'Changed',
  extractTitle: TOOL_TITLE_EXTRACTORS.write_file, extractHint: extractFileHint,
  Body: FileChangeBody,
}

const FILE_READ_CONFIG: CardConfig = {
  icon: FileText, verb: 'Read',
  extractTitle: TOOL_TITLE_EXTRACTORS.read_file, extractHint: extractFileHint,
  Body: FileReadBody,
}

const DIR_CREATE_CONFIG: CardConfig = {
  icon: FolderPlus, verb: 'Created',
  extractTitle: TOOL_TITLE_EXTRACTORS.create_directory, extractHint: extractFileHint,
  Body: null,
}

const DELETE_CONFIG: CardConfig = {
  icon: Trash2, verb: 'Deleted',
  extractTitle: TOOL_TITLE_EXTRACTORS.delete_file, extractHint: extractFileHint,
  Body: null,
}

const SEARCH_CONFIG: CardConfig = {
  icon: Search, verb: 'Searched',
  extractTitle: TOOL_TITLE_EXTRACTORS.glob, extractHint: extractSearchHint,
  Body: SearchBody,
}

const LIST_DIR_CONFIG: CardConfig = {
  icon: FolderOpen, verb: 'Listed',
  extractTitle: TOOL_TITLE_EXTRACTORS.list_directory, extractHint: extractFileHint,
  Body: ListDirBody,
}

const CHECKLIST_CONFIG: CardConfig = {
  icon: ClipboardCheck, verb: 'Updated',
  extractTitle: TOOL_TITLE_EXTRACTORS.update_checklist,
  Body: MemoBody,
}

const DECLARE_STEP_COMPLETE_CONFIG: CardConfig = {
  icon: ClipboardCheck, verb: 'Marked',
  extractTitle: TOOL_TITLE_EXTRACTORS.declare_step_complete,
  Body: MemoBody,
}

const STORE_FACT_CONFIG: CardConfig = {
  icon: StickyNote, verb: 'Stored',
  extractTitle: TOOL_TITLE_EXTRACTORS.store_fact,
  Body: MemoryBody,
}

// --- Blackboard / memory operation configs ---
// These read from or query the session blackboard. They get dedicated icons
// and verbs so they never render as misleading "Read: file" file-event cards.

const MEMORY_STEP_CONFIG: CardConfig = {
  icon: Layers, verb: 'Recovered',
  extractTitle: TOOL_TITLE_EXTRACTORS.read_step_output,
  Body: MemoryBody,
}

const MEMORY_FINAL_CONFIG: CardConfig = {
  icon: History, verb: 'Recovered',
  extractTitle: TOOL_TITLE_EXTRACTORS.read_final_result,
  Body: MemoryBody,
}

const MEMORY_LIST_CONFIG: CardConfig = {
  icon: ListTree, verb: 'Listed',
  extractTitle: TOOL_TITLE_EXTRACTORS.list_step_outputs,
  Body: MemoryBody,
}

const MEMORY_SEARCH_CONFIG: CardConfig = {
  icon: Brain, verb: 'Recalled',
  extractTitle: TOOL_TITLE_EXTRACTORS.search_facts,
  Body: MemoryBody,
}

// read_attachment: compact single-line card (like memory operations).
const READ_ATTACHMENT_CONFIG: CardConfig = {
  icon: BookOpen, verb: 'Read',
  extractTitle: TOOL_TITLE_EXTRACTORS.read_attachment,
  Body: null,
}

// cancel_delegation: minimal cancellation marker. No body — just the verb
// "Cancelled" + the delegation id (e.g. "Cancelled: del_1").
const CANCEL_DELEGATION_CONFIG: CardConfig = {
  icon: Ban, verb: 'Cancelled',
  extractTitle: TOOL_TITLE_EXTRACTORS.cancel_delegation,
  Body: null,
}

// --- Waiting tools (ADR-136) ---
// wait / wait_for_one / wait_for_all: the header carries the verb plus the
// waited-for target (a duration, or the delegation ids), and the body is the
// generic collapsible result block — collapsed by default like every other
// body card, so the chat stays compact while the outcome the model acted on
// stays one click away. The result text is load-bearing: a still-running
// listing after a timeout ("Still running after 120s: del_2 (running)") is a
// NON-error that would otherwise render indistinguishable from a wait where
// everything settled, and `wait`'s clamp note ("clamped to 600s") lives only
// in the result.

const WAIT_CONFIG: CardConfig = {
  icon: Clock, verb: 'Waiting',
  extractTitle: TOOL_TITLE_EXTRACTORS.wait,
  Body: GenericBody,
  // The user can cut the wait short from the header while it runs
  // (ToolCard's "Interrupt wait" action → interruptWait RPC).
  interruptible: true,
}

const WAIT_FOR_ONE_CONFIG: CardConfig = {
  icon: Hourglass, verb: 'Waiting for',
  extractTitle: TOOL_TITLE_EXTRACTORS.wait_for_one,
  Body: GenericBody,
  interruptible: true,
}

const WAIT_FOR_ALL_CONFIG: CardConfig = {
  icon: Hourglass, verb: 'Waiting for',
  extractTitle: TOOL_TITLE_EXTRACTORS.wait_for_all,
  Body: GenericBody,
  interruptible: true,
}

// --- Orchestration primitives ---
// These coordination tools (delegate, reflect, declare_plan, execute_plan,
// propose_goal) carry large JSON arg blobs whose dump adds noise. They render
// as compact single-line "Verb: title" markers (Body=null) — the verb + a
// short extracted title is enough context, and the marker precedes the
// richer lifecycle blocks (subagent events, plan panel, goal proposal) that
// follow these calls.

const DELEGATE_CONFIG: CardConfig = {
  icon: Users, verb: 'Delegated',
  extractTitle: TOOL_TITLE_EXTRACTORS.delegate,
  Body: null,
}

const REFLECT_CONFIG: CardConfig = {
  icon: RotateCcw, verb: 'Reflected',
  extractTitle: TOOL_TITLE_EXTRACTORS.reflect,
  Body: null,
}

const DECLARE_PLAN_CONFIG: CardConfig = {
  icon: ClipboardList, verb: 'Planned',
  extractTitle: TOOL_TITLE_EXTRACTORS.declare_plan,
  Body: null,
}

const EXECUTE_PLAN_CONFIG: CardConfig = {
  icon: PlayCircle, verb: 'Executing',
  extractTitle: TOOL_TITLE_EXTRACTORS.execute_plan,
  Body: null,
}

const PROPOSE_GOAL_CONFIG: CardConfig = {
  icon: Target, verb: 'Proposed',
  extractTitle: TOOL_TITLE_EXTRACTORS.propose_goal,
  Body: null,
}

const WEB_FETCH_CONFIG: CardConfig = {
  icon: Globe, verb: 'Fetched',
  extractTitle: TOOL_TITLE_EXTRACTORS.web_fetch,
  Body: WebFetchBody,
}

const MCP_CONFIG: CardConfig = {
  icon: Puzzle, verb: 'Called',
  extractTitle: () => '',
  extractHint: extractMcpHint,
  Body: McpBody,
}

const FALLBACK_CONFIG: CardConfig = {
  icon: Wrench, verb: 'Used',
  extractTitle: () => '',
  Body: GenericBody,
}

// Exported for the registry/corpus sync test only (see
// lib/compactToolCards.ts — the corpus drops args/result for exactly these
// tools because their cards render no body).
export const TOOL_CONFIGS: Record<string, CardConfig> = {
  bash_exec: EXEC_CONFIG,
  posh_exec: POSH_EXEC_CONFIG,
  write_file: FILE_CHANGE_CONFIG,
  edit_file: FILE_CHANGE_CONFIG,
  read_file: FILE_READ_CONFIG,
  read_skill_resource: FILE_READ_CONFIG,
  create_directory: DIR_CREATE_CONFIG,
  delete_file: DELETE_CONFIG,
  delete_directory: DELETE_CONFIG,
  glob: SEARCH_CONFIG,
  ripgrep: SEARCH_CONFIG,
  semantic_search: SEARCH_CONFIG,
  web_search: SEARCH_CONFIG,
  list_directory: LIST_DIR_CONFIG,
  update_checklist: CHECKLIST_CONFIG,
  declare_step_complete: DECLARE_STEP_COMPLETE_CONFIG,
  store_fact: STORE_FACT_CONFIG,
  web_fetch: WEB_FETCH_CONFIG,
  // Blackboard / memory operations
  read_step_output: MEMORY_STEP_CONFIG,
  read_final_result: MEMORY_FINAL_CONFIG,
  read_evidence: MEMORY_FINAL_CONFIG,
  list_step_outputs: MEMORY_LIST_CONFIG,
  search_facts: MEMORY_SEARCH_CONFIG,
  read_attachment: READ_ATTACHMENT_CONFIG,
  cancel_delegation: CANCEL_DELEGATION_CONFIG,
  // Waiting tools
  wait: WAIT_CONFIG,
  wait_for_one: WAIT_FOR_ONE_CONFIG,
  wait_for_all: WAIT_FOR_ALL_CONFIG,
  // Orchestration primitives
  delegate: DELEGATE_CONFIG,
  reflect: REFLECT_CONFIG,
  declare_plan: DECLARE_PLAN_CONFIG,
  execute_plan: EXECUTE_PLAN_CONFIG,
  propose_goal: PROPOSE_GOAL_CONFIG,
}

export function resolveCardConfig(toolName: string, source?: string): CardConfig {
  if (source && source !== '' && source !== 'core') {
    return { ...MCP_CONFIG, extractTitle: () => toolName }
  }
  // Cached/batched variants resolve through their original tool — the strip
  // is the SHARED lib/toolCardTitles baseToolName (ONE suffix order for every
  // keyed lookup: card config, ToolCard's body parser, the title extractor
  // and the corpus's per-tool gates), falling back to the original name for
  // unknown tools.
  const originalName = baseToolName(toolName)
  if (originalName !== toolName) {
    return TOOL_CONFIGS[originalName] ?? { ...FALLBACK_CONFIG, extractTitle: () => originalName }
  }
  return TOOL_CONFIGS[toolName] ?? { ...FALLBACK_CONFIG, extractTitle: () => toolName }
}
