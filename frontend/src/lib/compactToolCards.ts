// Compact (no-body) tool cards — the single source of truth shared by the
// tool-card registry and the chat-search corpus.
//
// These coordination/fs tools render as COMPACT SINGLE-LINE markers: the card
// shows verb + a short extracted title and carries NO body (see
// components/chat/toolCards/toolCardRegistry.ts, `Body: null` configs —
// delegate, reflect, declare_plan, execute_plan, propose_goal,
// cancel_delegation, read_attachment, create_directory, delete_file,
// delete_directory). Their args/result JSON never reaches the DOM, so the
// chat-search corpus must not count them: a match must always be able to
// light up a mark where it was counted (see specs/domains/frontend/chat-search.md).
//
// Kept as a pure lib module (no component imports) so both the corpus
// (lib/chatSearch.ts) and the registry's tests can consume it without a
// layering violation; the registry test asserts the two stay in sync.

/** Tool names whose cards render with Body: null (no args/result dump). */
export const COMPACT_NO_BODY_TOOLS: ReadonlySet<string> = new Set([
  'delegate',
  'reflect',
  'declare_plan',
  'execute_plan',
  'propose_goal',
  'cancel_delegation',
  'read_attachment',
  'create_directory',
  'delete_file',
  'delete_directory',
])
