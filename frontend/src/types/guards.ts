// Runtime type guards for RPC response validation.
// These validate that data received from the Go backend matches expected shapes.

import type {
    SessionInfo,
    ProjectInfo,
    ProjectSwitchState,
    ChatMessage,
    SessionBookmark,
    TokenInfo,
    FileEntry,
    ConfigResponse,
    MCPServerStatus,
    MCPMentionableServer,
    MCPServerMode,
    CapabilityModes,
    CapabilitiesInfo,
    AutonomyMode,
    SecuritySettingsResponse,
    ShellExecSettingsResponse,
    ShellExecToolSettings,
    BlackboardState,
    ModelProfile,
    ModelProfileKind,
    ModelProfileValues,
    ModelProfilesResponse,
    ModelProfilesBuiltinTool,
    ModelProfilesToolGroup,
    AgentDescriptor,
    SkillDescriptor,
    CommandDescriptor,
    ToolInfo,
    GPUDeviceResponse,
    VectorGPUListResponse,
    ExecutionProvider,
    VectorIndexDiagnosticsDump,
    DiagnosticsDump,
    VectorStoreEntry,
} from './models'

export function isObj(v: unknown): v is Record<string, unknown> {
    return typeof v === 'object' && v !== null
}

export function has(v: Record<string, unknown>, ...keys: string[]): boolean {
    return keys.every(k => k in v)
}

/**
 * Validates that value is an array and every element passes the guard.
 *
 * DESIGN NOTE: Previously validated only the first element (O(1)), now validates
 * every element (O(n)). This is a deliberate correctness improvement: a single
 * malformed element from a Wails serialization edge case would previously pass
 * validation and cause runtime errors during iteration. All upstream callers
 * in api/ catch validation failures and return [] (empty array), so a rejected
 * array is handled gracefully. For very large arrays (session history, directory
 * listings), the O(n) cost is acceptable given typical sizes.
 */
export function isArrayOf<T>(v: unknown, guard: (item: unknown) => item is T): v is T[] {
    if (!Array.isArray(v)) return false
    return v.every(item => guard(item))
}

export function isSessionInfo(v: unknown): v is SessionInfo {
    // The declared-string identity fields are type-checked, not just
    // key-presence-checked: consumers call string methods on them
    // (sessionStore.trim(), SessionSelector.toLowerCase()) and render them as
    // React children, so a present non-string must fail the guard instead of
    // throwing during the sidebar render.
    // unfinished_task_status is optional for backward compatibility: payloads
    // from older backends (and non-list readers) omit it entirely; when
    // present it must be a string status ("failed"|"in_progress"|"paused"|"").
    // workspace_binding follows the same pattern (CHAT sessions and older
    // backends omit it); when present it must carry a typed kind string.
    return isObj(v)
        && has(v, 'id', 'project_id', 'name')
        && typeof v.id === 'string'
        && typeof v.project_id === 'string'
        && typeof v.name === 'string'
        && (!('unfinished_task_status' in v) || typeof v.unfinished_task_status === 'string')
        && (!('workspace_binding' in v)
            || v.workspace_binding === null
            || (isObj(v.workspace_binding)
                && (v.workspace_binding as { kind?: unknown }).kind === 'local'
                || (v.workspace_binding as { kind?: unknown }).kind === 'managed_worktree'))
}

export function isProjectInfo(v: unknown): v is ProjectInfo {
    // `name` is rendered as a React child (ProjectSelector) and trimmed by the
    // app-root selectTitleScope selector; `id` drives the active-project
    // lookup — a present non-string must fail here, not in the shell render.
    // `archived` is a REQUIRED boolean (ADR-169 D1): every consumer of the
    // flag decides read-only-ness from it (the ARCHIVED section, the
    // read-only banner, switch-target resolution), so a payload missing it
    // must fail the guard instead of silently rendering an archived project
    // as live — the guard fails closed, matching the declared required field
    // (the Go struct always marshals the bool).
    return isObj(v)
        && has(v, 'id', 'name', 'workspace_path', 'archived')
        && typeof v.id === 'string'
        && typeof v.name === 'string'
        && typeof v.workspace_path === 'string'
        && typeof v.archived === 'boolean'
}

export function isProjectSwitchState(v: unknown): v is ProjectSwitchState {
    return isObj(v) && has(v, 'project_id', 'open_tabs')
}

export function isChatMessage(v: unknown): v is ChatMessage {
    // `content` is a declared string that the history reconstruction calls
    // .startsWith/.replace on and renders as a React child — key presence
    // alone lets a present non-string reach those call sites.
    return isObj(v)
        && has(v, 'session_id', 'role', 'content')
        && typeof v.session_id === 'string'
        && typeof v.role === 'string'
        && typeof v.content === 'string'
}

export function isSessionBookmark(v: unknown): v is SessionBookmark {
    // `title` is rendered as a React child (BookmarksPanel); the rest are
    // identity/timestamp strings.
    return isObj(v)
        && has(v, 'id', 'session_id', 'event_key', 'title', 'created_at')
        && typeof v.id === 'string'
        && typeof v.session_id === 'string'
        && typeof v.event_key === 'string'
        && typeof v.title === 'string'
        && typeof v.created_at === 'string'
}

export function isTokenInfo(v: unknown): v is TokenInfo {
    // `model`/`family` are declared strings the status bar renders as React
    // children; the counts are read as numbers.
    return isObj(v)
        && has(v, 'total_input_tokens', 'total_output_tokens', 'model', 'family')
        && typeof v.total_input_tokens === 'number'
        && typeof v.total_output_tokens === 'number'
        && typeof v.model === 'string'
        && typeof v.family === 'string'
}

export function isFileEntry(v: unknown): v is FileEntry {
    // `name`/`path` are declared strings the file tree lower-cases,
    // locale-compares and renders as React children; `is_dir` selects the
    // icon and expansion behavior.
    return isObj(v)
        && has(v, 'name', 'path', 'is_dir')
        && typeof v.name === 'string'
        && typeof v.path === 'string'
        && typeof v.is_dir === 'boolean'
}

/** Element guard for ListAgents (`/`-mention agent catalog). Both fields are
 *  rendered/collected by lib/refCatalogs (`new Set(agents.map(a => a.name))`).
 *  The optional `model` override (AgentDescriptor.model) is additive — only
 *  its presence when a non-empty string is sent matters, so a descriptor
 *  without it (and any payload lacking it) validates unchanged. The backend
 *  serializes it `omitempty`, so absent (undefined) or a string pass; any
 *  other type is boundary drift and rejects (the field feeds the roster
 *  detail/mention markdown and the subagent badge title). */
export function isAgentDescriptor(v: unknown): v is AgentDescriptor {
    return isObj(v)
        && typeof v.name === 'string'
        && typeof v.description === 'string'
        && (v.model === undefined || typeof v.model === 'string')
}

/** Element guard for ListSkills (`/`-mention skill catalog). Same consumer
 *  shape as isAgentDescriptor. */
export function isSkillDescriptor(v: unknown): v is SkillDescriptor {
    return isObj(v) && typeof v.name === 'string' && typeof v.description === 'string'
}

/** Element guard for ListCommands (ADR-096): every field is consumed by the
 *  completion list or the send-path expansion, so all five must be strings. */
export function isCommandDescriptor(v: unknown): v is CommandDescriptor {
    return isObj(v)
        && typeof v.name === 'string'
        && typeof v.description === 'string'
        && typeof v.agent === 'string'
        && typeof v.model === 'string'
        && typeof v.template === 'string'
}

/** Element guard for GetToolList (Settings → Tools). Every field is rendered
 *  directly (name as key + child, group/policy as badges). */
export function isToolInfo(v: unknown): v is ToolInfo {
    return isObj(v)
        && typeof v.name === 'string'
        && typeof v.description === 'string'
        && typeof v.source === 'string'
        && typeof v.group === 'string'
        && typeof v.policy === 'string'
}

/** Element guard for ListVectorIndexGPUs (Settings device picker): rendered
 *  as `#{index} — {name}`. */
export function isGPUDevice(v: unknown): v is GPUDeviceResponse {
    return isObj(v) && typeof v.index === 'number' && typeof v.name === 'string'
        && (v.provider === undefined || typeof v.provider === 'string')
}

/** Shape guard for the ListVectorIndexGPUs payload: the devices array plus
 *  the per-OS selectable-provider list the settings UI renders its provider
 *  options from. An unexpected shape degrades to an empty payload — the UI
 *  then keeps the controls muted rather than guessing. */
export function isVectorGPUListResponse(v: unknown): v is VectorGPUListResponse {
    return isObj(v) && isArrayOf(v.devices, isGPUDevice)
        && isArrayOf(v.supported_providers, (p): p is ExecutionProvider =>
            typeof p === 'string' && ['auto', 'cpu', 'cuda', 'openvino', 'coreml', 'directml'].includes(p))
}

/** Shape guard for the DumpVectorIndexDiagnostics result: the UI surfaces the
 *  path (string methods) and must not treat a malformed response as one. */
export function isVectorIndexDiagnosticsDump(v: unknown): v is VectorIndexDiagnosticsDump {
    return isObj(v) && typeof v.path === 'string' && typeof v.bytes === 'number'
        && typeof v.truncated === 'boolean'
}

/** Shape guard for the DumpDiagnostics result: the Settings block renders the
 *  path (string methods) and must not treat a malformed response as a bundle.
 *  The trigger is checked as a plain string — the backend may add writers. */
export function isDiagnosticsDump(v: unknown): v is DiagnosticsDump {
    return isObj(v) && typeof v.path === 'string' && typeof v.bytes === 'number'
        && typeof v.truncated === 'boolean' && typeof v.trigger === 'string'
}

/** Element guard for SearchVectorStore results: the results list calls string
 *  methods on `content`/`file_path` and renders every required field. */
export function isVectorStoreEntry(v: unknown): v is VectorStoreEntry {
    return isObj(v)
        && typeof v.file_path === 'string'
        && typeof v.file_name === 'string'
        && typeof v.content === 'string'
        && typeof v.language === 'string'
        && typeof v.score === 'number'
        && typeof v.start_line === 'number'
        && typeof v.end_line === 'number'
        && (v.vector_score === undefined || typeof v.vector_score === 'number')
        && (v.lexical_score === undefined || typeof v.lexical_score === 'number')
        && (v.vector_rank === undefined || typeof v.vector_rank === 'number')
        && (v.lexical_rank === undefined || typeof v.lexical_rank === 'number')
}

export function isConfigResponse(v: unknown): v is ConfigResponse {
    return isObj(v) && has(v, 'loaded', 'llm')
}

export function isMCPServerStatus(v: unknown): v is MCPServerStatus {
    // `name` is rendered as a React child (MCPServerCard) and `connected`
    // drives the status indicator — type-check both instead of trusting key
    // presence. The per-context modes key the card's neutral "disabled"
    // rendering, so both must be present enum members (the backend always
    // sets them; rejecting here would drop the entry rather than render a
    // wrong mode). (`tools` stays presence-only: it is a Go slice the
    // backend legitimately marshals as null when empty. `protocol_version`
    // is optional with omitempty on the backend — older payloads omit it,
    // newer ones carry a string — so it validates as string-when-present.)
    return isObj(v) && has(v, 'name', 'connected', 'chat_mode', 'code_mode')
        && typeof v.name === 'string'
        && typeof v.connected === 'boolean'
        && isMCPServerMode(v.chat_mode)
        && isMCPServerMode(v.code_mode)
        && (v.protocol_version === undefined || typeof v.protocol_version === 'string')
}

/** Whether v is one of the three per-context capability mode values
 *  (config.ValidMCPServerMode — the same enum skills/agents/mcp share). */
export function isMCPServerMode(v: unknown): v is MCPServerMode {
    return v === 'auto' || v === 'manual' || v === 'disabled'
}

/** Validates one GetMCPMentionableServers entry: a name plus the normalized
 *  per-context modes. An unrecognized mode string (older/hand-edited backend
 *  payload) rejects the entry so the caller degrades to "no mentionable
 *  servers" instead of threading an unknown mode into completion filtering. */
export function isMCPMentionableServer(v: unknown): v is MCPMentionableServer {
    return isObj(v)
        && typeof v.name === 'string'
        && isMCPServerMode(v.chat_mode)
        && isMCPServerMode(v.code_mode)
}

/** Validates one CapabilitiesInfo entry — both per-context modes are always
 *  populated canonical enum values on the wire. */
export function isCapabilityModes(v: unknown): v is CapabilityModes {
    return isObj(v) && isMCPServerMode(v.chat_mode) && isMCPServerMode(v.code_mode)
}

/** Validates the GetCapabilityModes payload: all three sections present,
 *  each a map of name → per-context modes (an empty section is a plain
 *  empty object, never null). A missing section rejects the whole payload —
 *  the caller falls back to empty maps rather than half a catalog. */
export function isCapabilitiesInfo(v: unknown): v is CapabilitiesInfo {
    if (!isObj(v) || !has(v, 'skills', 'agents', 'mcp')) return false
    return (['skills', 'agents', 'mcp'] as const).every((section) => {
        const map = v[section]
        if (!isObj(map)) return false
        return Object.values(map).every(isCapabilityModes)
    })
}

/** Whether v is one of the three autonomy-mode enum values (config.AutonomyMode*). */
export function isAutonomyMode(v: unknown): v is AutonomyMode {
    return v === 'standard' || v === 'assisted' || v === 'silent'
}

export function isSecuritySettingsResponse(v: unknown): v is SecuritySettingsResponse {
    return isObj(v) && has(v, 'groups', 'auto_approve_workspace_writes', 'autonomy_mode')
}

function isShellExecToolSettings(v: unknown): v is ShellExecToolSettings {
    return (
        isObj(v) &&
        has(v, 'command', 'shell') &&
        Array.isArray(v.command) &&
        v.command.every((c) => typeof c === 'string') &&
        typeof v.shell === 'string'
    )
}

export function isShellExecSettingsResponse(v: unknown): v is ShellExecSettingsResponse {
    return (
        isObj(v) &&
        has(v, 'bash_exec', 'posh_exec') &&
        isShellExecToolSettings(v.bash_exec) &&
        isShellExecToolSettings(v.posh_exec)
    )
}

export function isBlackboardState(v: unknown): v is BlackboardState {
    // All four collections are REQUIRED on the type and the panel dereferences
    // them unguarded (Object.keys(state.step_results), .length on each array),
    // so the guard must assert their kind — the backend builder always emits
    // non-nil collections (make([]T, 0, …) / make(map…)), so requiring them
    // cannot reject a conforming payload.
    return isObj(v)
        && has(v, 'task_id', 'session_id', 'status', 'step_results', 'facts', 'reflections', 'attachments')
        && typeof v.task_id === 'string'
        && typeof v.session_id === 'string'
        && typeof v.status === 'string'
        && isObj(v.step_results)
        && Array.isArray(v.facts)
        && Array.isArray(v.reflections)
        && Array.isArray(v.attachments)
}

export function isProjectRenamed(v: unknown): v is { id: string; name: string } {
    return isObj(v) && typeof v.id === 'string' && typeof v.name === 'string'
}

/** Guard for the `project:archived` payload (ADR-169 D1): the project id and
 *  the flag's new value. The flag feeds the project store's archived badge
 *  and the ARCHIVED section membership, so a malformed value must be dropped
 *  at ingestion instead of corrupting the list. */
export function isProjectArchived(v: unknown): v is { id: string; archived: boolean } {
    return isObj(v) && typeof v.id === 'string' && typeof v.archived === 'boolean'
}

export function isSessionRenamed(v: unknown): v is { id: string; name: string } {
    return isObj(v) && typeof v.id === 'string' && typeof v.name === 'string'
}

function isString(v: unknown): v is string {
    return typeof v === 'string'
}

function isModelProfilesBuiltinTool(v: unknown): v is ModelProfilesBuiltinTool {
    return isObj(v) && typeof v.name === 'string' && typeof v.description === 'string'
}

function isModelProfilesToolGroup(v: unknown): v is ModelProfilesToolGroup {
    return isObj(v)
        && typeof v.id === 'string'
        && typeof v.title === 'string'
        && typeof v.description === 'string'
        && isArrayOf(v.tools, isString)
}

export function isModelProfileKind(v: unknown): v is ModelProfileKind {
    return v === 'predefined' || v === 'custom'
}

/**
 * Validates the 26 knob values of one profile. The backend always serializes
 * every field (zero values included), so a missing key is schema drift and
 * must be rejected — the settings form writes whole sections back and would
 * otherwise corrupt the profile with undefined fields.
 */
export function isModelProfileValues(v: unknown): v is ModelProfileValues {
    if (!isObj(v)) return false
    const et = v.essential_tools
    const sp = v.system_prompt
    const sampling = v.sampling
    const lh = v.loop_hardening
    const ctx = v.context
    if (!isObj(et) || !isObj(sp) || !isObj(sampling) || !isObj(lh) || !isObj(ctx)) return false
    if (!isObj(ctx.compaction)) return false
    return typeof et.enabled === 'boolean'
        && isArrayOf(et.always_present, isString)
        && typeof et.compact_descriptions === 'boolean'
        && typeof et.wait_tools === 'boolean'
        && typeof sp.lite === 'boolean'
        && typeof sp.few_shot === 'boolean'
        && typeof sp.reasoning_scaffold === 'boolean'
        && typeof sampling.enabled === 'boolean'
        && typeof sampling.temperature === 'number'
        && typeof sampling.top_p === 'number'
        && typeof sampling.top_k === 'number'
        && typeof sampling.repetition_penalty === 'number'
        && typeof sampling.presence_penalty === 'number'
        && typeof sampling.reasoning_effort === 'string'
        && typeof lh.enabled === 'boolean'
        && typeof lh.repeat_nudge_threshold === 'number'
        && typeof lh.parse_error_abort_threshold === 'number'
        && typeof lh.fruitless_nudge_threshold === 'number'
        && typeof lh.fruitless_abort_threshold === 'number'
        && typeof lh.same_tool_repeat_nudge_threshold === 'number'
        && typeof ctx.enabled === 'boolean'
        && typeof ctx.compaction.keep_last === 'number'
        && typeof ctx.compaction.block_size === 'number'
        && typeof ctx.compaction.trigger_percent === 'number'
        && typeof ctx.tool_output_keep_last_n === 'number'
        && typeof ctx.output_token_reserve === 'number'
}

export function isModelProfile(v: unknown): v is ModelProfile {
    return isObj(v)
        && typeof v.id === 'string'
        && typeof v.name === 'string'
        && isModelProfileKind(v.kind)
        && isModelProfileValues(v.values)
}

/**
 * Validates the GetModelProfiles response. The backend guarantees non-nil
 * slices (JSON [], never null) for every list field and always emits
 * suggested_profile_id (string or JSON null), so strict checks are safe.
 */
export function isModelProfilesResponse(v: unknown): v is ModelProfilesResponse {
    if (!isObj(v)) return false
    return isArrayOf(v.profiles, isModelProfile)
        && typeof v.enabled === 'boolean'
        && typeof v.active_id === 'string'
        && (v.suggested_profile_id === null || typeof v.suggested_profile_id === 'string')
        && isArrayOf(v.builtin_tools, isModelProfilesBuiltinTool)
        && isArrayOf(v.tool_groups, isModelProfilesToolGroup)
        && isArrayOf(v.protected_tools, isString)
        && isArrayOf(v.warnings, isString)
}
