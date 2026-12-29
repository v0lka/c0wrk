# Tool System

## Purpose

c0wrk provides tool infrastructure for the agent on top of fl1nt's `Tool`/`ToolRegistry` primitives: a policy-enforcing registry wrapper, built-in tool registration, the c0wrk-specific `ask_user` tool, and tool-manager wiring for external binaries. The `Tool` interface, `ToolPolicy`, `ToolResult`, `BaseTool`, `ToolJudger`, `ConfirmFunc`, and the basic `ToolRegistry` are **fl1nt** primitives — see [the fl1nt tool-system spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/README.md) and [the fl1nt tools contract](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/tools.md).

## Key Files

- `core/tools/registry.go` — core `ToolRegistry` (wraps the fl1nt registry; adds policy resolution, judge, hooks, symlink gate, disabled-tool enforcement, the canonical-reason backstop for blocklist/flowsh hard reasons — the patterns themselves are compiled and matched by the platform shell tool's judge — and the once-per-call flowsh shell analysis `AttachShellAnalysis`)
- `core/tools/registry_canonical_reasons_test.go` — drift guard for the ADR-026 cross-repo contract: drives the real fl1nt builtin judges so a dropped/reworded `JudgeReasonCode` fails CI instead of silently making a canonical hard reason clearable
- `core/tools/registry_shellanalysis_test.go` (+ `_unix`/`_windows` platform mirrors) — the flowsh digest contract (clean and escalated shell calls carry the digest to the strict-judge envelope; non-shell calls do not) and the behavioral backstop (the five canonical flowsh codes never pass a strict ALLOW on the interactive paths — the silent `judge` terminal is the one deliberate exception, ADR-053; ⊤ does) — see [ADR-052](../../decisions/052-flowsh-command-analysis.md)
- `core/tools/registry_symlink.go` — symlink detection/traversal integration calling fl1nt `DetectSymlinksInToolInput`
- `core/tools/registry_worktrees.go` — managed-worktree traversal gate (`worktreeTraversalHardReason`): a tool-call path argument resolving inside a `.worktrees` container reachable from the session roots is a hard reason carrying the canonical code `managed_worktree_traversal` ([ADR-080](../../decisions/080-session-worktrees.md))
- `core/tools/builtin_registration.go` — `RegisterBuiltinTools` function + `BuiltinToolsConfig`
- `core/tools/privacy_scope.go` — `glob`/`ripgrep` wrappers raising the soft `macos_privacy_scope` judge escalation for a walk crossing macOS privacy-protected folders, plus their darwin descriptions (see [builtins.md](builtins.md#macos-privacy-protected-folders-glob--ripgrep))
- `core/tools/registry_unattended.go` — `ExecuteUnattended(ctx, name, input)`: second execution entry point, used by verify-on-edit; enforces structural input validation (`sdktools.ValidateToolInput`), disabled tools, execute-group deny, and the **canonical** hard safety reasons (judge, symlink, managed-worktree traversal — each signal's canonicality checked independently), attaching the flowsh digest for shell tools first; never model-facing (see [../verify-on-edit.md](../verify-on-edit.md))
- `core/tools/askuser.go` / `core/tools/askuser_types.go` — c0wrk-specific `ask_user` tool + AskUser request/response types
- `core/toolnames.go` — tool name constants, `NoProjectDisabledTools`
- `core/toolmanager/` — manages external binary dependencies (`rg`, `uv`, `markitdown`), auto-downloaded on first run (see ADR-010)

Engine files (`github.com/v0lka/fl1nt/tools/tool.go`, `safety.go`, `registry.go`, `judge.go`, `github.com/v0lka/fl1nt/security/wrap.go`, `github.com/v0lka/fl1nt/tools/mcp/gateway.go`) are documented in [the fl1nt tool-system spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/README.md).

## Two-Layer Registry

```
┌─────────────────────────────────────────────────────┐
│  core/tools.ToolRegistry                            │
│  (policy enforcement, judge, hooks, filters)        │
│                                                     │
│  ┌─────────────────────────────────────────────┐   │
│  │  fl1nt tools.ToolRegistry (embedded)         │   │
│  │  (basic store: Register, Get, List, Execute) │   │
│  └─────────────────────────────────────────────┘   │
│                                                     │
│  + groupPolicy()         group policy resolution (security.groups)        │
│  + confirmAndExecute()    user confirmation flow      │
│  + SetJudge()             LLM safety evaluation        │
│  + SetPreExecuteHook()    pre-execution gate          │
│  + SetToolFilter()         registration filter         │
│  + SetGroupPolicies()     group → policy map (ADR-024)      │
│  + GroupPolicies()        read back group policies         │
│  + RegisterWithSource()   filtered registration       │
│  + SetDisabledTools()     block tools by name (e.g., No Project) │
│  + DisabledTools()        read disabled-tool set       │
│  + ExecuteUnattended()    unattended execution path (verify-on-edit); │
│                           never model-facing                          │
└─────────────────────────────────────────────────────┘
```

The embedded fl1nt `ToolRegistry` satisfies `github.com/v0lka/fl1nt/agent.ToolExecutor`. The fail-closed policy pipeline, `ConfirmFunc`, `ToolJudger`, and `ToolPolicy` semantics are engine behavior — see [the fl1nt tools contract](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/tools.md).

## Flow (c0wrk registry pipeline)

```
core ToolRegistry.Execute(ctx, name, input)
│
├─ 1. Lookup tool by name → not found? return error result (invalid_call)
├─ 2. Structural input validation (sdktools.ValidateToolInput against the tool's JSON schema — required keys, declared types, unknown keys, recursively into nested objects and array items; fail-open on unmodeled constructs) → invalid? return error result naming the offending path (e.g. tasks[2].id) — invalid_call
├─ 3. Disabled tool (No Project mode)? → return error result (applies to ALL tools including system-group) — invalid_call
├─ 3a. MCP source category + server source tag is gated by task context? → return error result naming the server (Gate 2b, including stale calls and MCP servers named `core`) — invalid_call
├─ 3b. A delegated-subagent catalog is carried by the context and does not allow this tool? → return error result naming the tool (Gate 2c; fail-closed — a carried-but-empty catalog blocks every tool, the system group included, so a hallucinated or smuggled call cannot ride the bypass below) — invalid_call
├─ 4. Tool's group == system? → execute immediately (bypass remaining policy/judge/hook checks)
├─ 5. PostExecuteHook deferred (runs on every later return path)
├─ 6. PreExecuteHook (blocking gate, e.g., index ready)
├─ 7. Group policy == deny? → return error result (hard block, names the group)
├─ 8. Gather safety signals once: for shell tools, attach the deterministic flowsh analysis first (AttachShellAnalysisForTool → sdktools.AnalyzeShellCommandForJudge / AnalyzeShellCommandForJudgeWithDialect → WithShellAnalysis; the SDK Judge reads the criteria C1–C10 from ctx, and the registered tool's DeclaredShellKind picks the dialect), then collect the tool Judge outcome (hard: blocklist / flowsh criteria / SSRF; soft: path containment, credential access) + symlink analysis (escape = hard; in-roots = not a concern; expansion suspicion removed — ADR-055) + managed-worktree traversal analysis (a path argument resolving inside another session's `.worktrees` container = hard, canonical; the session's own managed tree and out-of-root targets are exempt — ADR-080)
└─ 9. Branch on the tool's GROUP policy:
      ├─ allow → hard reason ⇒ smartApproveOrConfirm (Hard) — the unified funnel,
      │           gated by the autonomy mode (security.autonomy_mode):
      │           the strict judge is consulted (hard-bias) with the flowsh digest
      │           attached as evidence; a canonical reason (blocklist, a flowsh
      │           control — exfil flow / privesc / system write / destructive
      │           out-of-roots write / download cradle —, SSRF, symlink escape,
      │           managed-worktree traversal, unassessable input) is
      │           deterministically backstopped to confirm
      │           even on ALLOW on the interactive paths (silent judge mode is the
      │           one deliberate exception: its ALLOW executes, audited); the ⊤
      │           criterion (command_unbounded_analysis) and the exec-scope criterion (command_exec_outside_roots) are non-canonical and may
      │           be cleared by a strict ALLOW
      │           soft reason ⇒ smartApproveOrConfirm (Soft): assisted mode may allow, else confirm
      │           clean ⇒ execute
      ├─ deny → error result (step 7)
      └─ user_confirm → local_write + auto_approve_workspace_writes + Judge.Allow ⇒ execute
                         hard reason ⇒ smartApproveOrConfirm (Hard) — same funnel + canonical backstop
                         otherwise the autonomy gate (assisted: ALLOW ⇒ execute, DENY ⇒ terminate
                         with an audited denial, else confirm; standard ⇒ plain confirm;
                         silent ⇒ terminal execute-or-deny, no card)
```

The group policy resolution, auto-approval (session roots), and the symlink and managed-worktree gates are c0wrk's session-security layer — detailed in [../../architecture/security-model.md](../../architecture/security-model.md). The model, gate order, and migration are decided in [ADR-024](../../decisions/024-group-policies.md); the unified confirmation funnel (every escalation through one strict judge) and the canonical-reason deterministic backstop (interactive scope) in [ADR-026](../../decisions/026-smart-approve-unified-funnel.md); the autonomy-mode axis (`standard`/`assisted`/`silent`) and the silent terminals in [ADR-053](../../decisions/053-silent-mode.md).

**Result classes at the pipeline's exits (ADR-137).** Every `IsError` result the pipeline produces carries the typed `ToolResult.ErrorKind` class, and the class follows *who* failed, not *what the text says*: the pre-execution rejections — lookup (1), schema validation (2), the disabled-tool (3), MCP-gating (3a) and delegation-catalog (3b) gates, and a tool's own argument-contract refusal inside `Execute` (`sdktools.InvalidCallResult("validation error: …")`) — are **`invalid_call`** (`sdktools.InvalidCallResult`): the call was malformed or unusable and the fix is on the caller's side — the model must correct its arguments (a builtin's own contract check may follow a cheap look at the argument's referent, e.g. an `old_string` absent from the file; the class is decided by the remedy, not by whether a syscall ran). Everything past the bypass is an **execution-class** refusal that keeps `ErrorResult`'s unspecified zero kind (the host emitter renders it as `execution` on the wire): the pre-execute hook failure (6), a group policy deny (7), a judge block, a user denial, a silent/assisted automatic denial, a confirmation that was unavailable or timed out, and a tool that ran and failed. `batch`'s pre-flight aggregate and nested-batch guard (executor level) and the c0wrk tools' contract checks ([builtins.md](builtins.md), *Error classes*) are `invalid_call` too. The class is the single input to the host's sorting: the `tool_result` event's `error_kind`, `agent_metrics.invalid_tool_calls` and the execution window's counter (typed first — the string heuristic is only the fallback for an unclassified result), the tool card's error glyph, and `Step.ErrorKind` on the trajectory.

## Invariants

- Tool names are unique within the registry
- **Error class is typed, not parsed** (ADR-137): every `IsError` result the registry pipeline itself produces carries a `ToolResult.ErrorKind` — `invalid_call` for every pre-execution rejection (lookup, Gate 1 schema validation, Gates 2/2b/2c, a tool's own argument-contract check), the unspecified zero kind for every post-bypass refusal (hook failure, policy deny, judge block, user denial, confirmation unavailable/timeout, a tool that ran and failed). `invalid_call` is stamped only on a result the model fixes by correcting its arguments (never on an environmental failure past the argument contract), and every c0wrk `validation error:` contract refusal goes through `InvalidCallResult` rather than a plain `ErrorResult`/`ToolResult{IsError: true}` (a `go/parser` guard test in `core/tools` pins it). The class must survive every emitter wrapper: `core`'s `loggingEmitter` forwards `ToolResultWithKind`, otherwise the executor's outermost-emitter check would fall back to the class-less base call
- `system`-group tools bypass policy and judge checks — membership is declared on the tool itself (`ToolGroup: sdktools.GroupSystem` on `BaseTool`), not an out-of-band name set. Three dispatch gates apply before the bypass: the disabled-tool check (No Project mode), the task-context MCP server gate (Gate 2b — it applies to MCP tools declaring the system group too, and uses source category plus server tag, so a server named `core` is gated while genuine built-ins stay exempt), and the delegated-subagent catalog gate (Gate 2c, `DelegationCatalogFromContext`, which also covers system-group tools so a conductor-only primitive cannot be dispatched by bare name from inside a subagent). `batch` is intercepted at the executor level before reaching the registry's `Execute()` path
- The delegated-subagent catalog gate fails closed: a context that carries a catalog blocks every tool the catalog does not allow, and a carried-but-empty catalog allows nothing
- A tool with an undeclared group matches no allow-list (fail-closed for group filtering, subagent budgets, verifier sets)
- The symlink analysis runs during safety-signal gathering for every non-system tool call; only escapes out of the session roots are hard reasons — the gate is a pure literal-path extractor, so the former unresolvable/suspicious expansion escalation no longer exists (ADR-055)
- The managed-worktree traversal analysis runs alongside it for every non-system tool call and keys on path-shaped argument names (`path`, `file_path`, `source`, `destination`, `target`); a target resolving inside a `.worktrees` container reachable from the session roots is a canonical hard reason, and the session's own managed tree stays exempt. Its hard reason yields only to an already-canonical judge/symlink reason (ADR-080)
- MCP tools carry source category `mcp` (source tag = the MCP server's name); core built-in tools carry source category `core`
- Disabled tools are blocked at execution time; `SetDisabledTools`/`DisabledTools` deep-copy the map to prevent concurrent mutation
- The registry is thread-safe (sync.RWMutex)
- Untrusted tool output (`IsUntrusted() == true`) is wrapped in `&lt;untrusted-content>` tags before entering the LLM context (engine wrapping; see [../../architecture/security-model.md](../../architecture/security-model.md))

## Configuration

From `config.yaml`:

```yaml
security:
  autonomy_mode: standard  # autonomy posture: standard | assisted | silent (ADR-053; legacy security.smart_approve migrates to it)
  groups:               # per-capability-group policy (ADR-024); system is reserved
    local_read:  { policy: allow }
    remote_read: { policy: allow }
    execute:                   # bash_exec (Unix) / posh_exec (Windows); only group with a blocklist
      policy: user_confirm
      # blocklist: []          # user-authored extension, EMPTY BY DEFAULT — no patterns ship (ADR-052)
    local_write: { policy: user_confirm }
    local_mcp:   { policy: user_confirm }
    remote_mcp:  { policy: user_confirm }
    remote_write: { policy: user_confirm }

toolLimits:
  readDefaultLines: 2000
  webSearchMaxResults: 5
  globMaxEntries: 500000 # omit = 500000; 0 = no entry budget (glob runaway protection)
  globMaxResults: 10000 # omit = 10000; 0 = unlimited
  perToolTruncation:
    read_file: { maxLines: 2000 }
    read_attachment: { maxLines: 2000 }
    ripgrep: { maxLines: 2000 }
    glob: { maxLines: 2000 }
    list_directory: { maxLines: 2000 }
    web_fetch: { maxBytes: 2097152 }
    bash_exec: { maxLines: 5000 }  # same key as policy: bash_exec (Unix) / posh_exec (Windows)
    posh_exec: { maxLines: 5000 }

executor:
  tool_result_budget:
    cacheTTLSeconds: 300 # MCP tool result cache TTL (seconds)

timeouts:
  bashMaxTimeout: 120 # seconds
  bashWaitDelay: 5 # seconds
  ripgrepTimeout: 60 # seconds
  globTimeout: 30 # seconds; single glob walk wall-clock budget. omit = 30; 0 = no timeout
  toolCallTimeout: 300 # seconds; per-tool-call ceiling (main + subagent + E2S; MCP-sourced calls are exempt — the engine's own per-leg/elicitation/task budgets bound them). omit = 300; 0 = disabled
  webFetchTimeout: 30 # seconds
  webFetchProxyTimeout: 30 # seconds; per-attempt web fetch timeout when the proxy is enabled
  webFetchRetries: 2 # retry count (not seconds); each retry doubles the active web fetch timeout
  webSearchTimeout: 30 # seconds
  persistenceTimeout: 5 # seconds
```

Note: `security.*` keys use `snake_case`; `toolLimits.*` and `timeouts.*` keys use `camelCase`. Both conventions match the yaml struct tags in `backend/config/config.go`.

## Extension Points

- `PreExecuteHook` — block until preconditions met (e.g., vector index ready)
- `PostExecuteHook` — observe a non-system tool path after it completes (success or error alike), e.g. for file-change-driven index freshness
- `ToolFilter` — reject tools during registration (e.g., filter MCP tools by server)
- `ToolJudger` interface — per-tool safety evaluation (implement on tool struct)
- New built-in tools: implement the fl1nt `Tool` interface, set `Untrusted: true` on `BaseTool` if output comes from external sources, register in `RegisterBuiltinTools` (c0wrk-specific tools like `ask_user` go in `core/tools/`) — see [builtins.md](builtins.md)
- To disable tools at runtime (e.g., for No Project mode): call `SetDisabledTools(names)` on the core registry; all tools including internal ones are blocked at execution time

## Related Specs

- [fl1nt tool-system overview](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/README.md) — canonical `Tool`/`ToolRegistry`/`ToolPolicy`/`ToolJudger`/`ConfirmFunc`
- [fl1nt tools contract](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/tools.md) — interface definitions
- [builtins.md](builtins.md) — catalog of built-in tools and c0wrk registration
- [mcp-gateway.md](mcp-gateway.md) — dynamic MCP tool lifecycle
- [../../architecture/security-model.md](../../architecture/security-model.md) — c0wrk policy/auto-approval/symlink layer
