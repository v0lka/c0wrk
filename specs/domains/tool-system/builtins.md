# Built-in Tools

## Role

c0wrk registers fl1nt's built-in tools plus the c0wrk-specific `ask_user` tool at startup via `RegisterBuiltinTools`. This spec documents c0wrk's tool catalog, registration order, and configuration. The tool implementations (filesystem, search, web, agent-infrastructure), file-safety judging, and file-coherence checking are **fl1nt** behavior — see [the fl1nt builtins spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/builtins.md).

## Key Files

- `core/tools/builtin_registration.go` — `RegisterBuiltinTools(registry, cfg)` + `BuiltinToolsConfig`; passes the config `ShellBlocklist` to the platform-specific `newShellExecTool`
- `core/tools/shelltool_unix.go` / `core/tools/shelltool_windows.go` — build-tag split for the shell-exec tool constructor (`builtins.NewBashExecToolWithInvocation` on Unix, `builtins.NewPoshExecToolWithInvocation` on Windows); fl1nt's `bash.go`/`posh.go` are mutually exclusive per OS
- `core/tools/read_file_doc.go` — c0wrk `ReadFileDocTool` wrapper over fl1nt `ReadFileTool` that converts document formats (pdf, docx, pptx, xlsx, odt, html, htm) to markdown via `core/markitdown`; implements fl1nt's `ContentBackedReader` so converted results are content-backed cached
- `core/tools/read_file_image.go` — the image branch of the same wrapper (png, jpg, jpeg, gif, webp): normalization via fl1nt's shared imageutil, the session images store (`WithImagesDir`/`ImagesDirFrom` context carrier), and the per-call vision gate over the markitdown vision resolver (ADR-138)
- `core/tools/askuser.go` / `core/tools/askuser_types.go` — c0wrk-specific `ask_user` tool + AskUser request/response types
- `core/toolmanager/` — manages external binaries (`rg`, `uv`, `markitdown`), auto-downloaded on first run to `~/.c0wrk/tools/bin/`, PATH-prepended at startup (ADR-010)

Engine files (`github.com/v0lka/fl1nt/tools/builtins/*.go`, including `file_reader.go`, `ripgrep.go`, `tool_result_read.go`, `websearch/`, `batch.go`, `checklist.go`, `coherence_format.go`) are documented in [the fl1nt builtins spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/builtins.md).

## Behavior

### Tool Catalog

c0wrk's registered tools, their capability group (ADR-024 — drives policy and tool budgets; default policies: read-only groups `allow`, mutating groups `user_confirm`, `system` unconfigurable), and trust classification. The catalog is what `RegisterBuiltinTools` puts on the shared registry plus two registrations outside it: `read_skill_resource`, registered by `NewOrchestratorBuilder` immediately after the built-in set (it resolves over the skills activated on the current request — see Registration Order below), and the E2S loop's own `e2s_step` meta-tool (`core/e2s.StepToolName`, `core/e2s/steptool.go`, `system` group), registered by that loop and documented in [../e2s.md](../e2s.md):

| Tool                  | Category  | Group          | Untrusted | Description                                        |
| --------------------- | --------- | -------------- | --------- | -------------------------------------------------- |
| `bash_exec` / `posh_exec` | Execution | `execute` | yes | Shell command execution with timeout, the user blocklist (empty by default), and the deterministic flowsh criteria C1–C11 (C11 refuses a concrete read of an `.aiignore`-excluded target, and any write to an `.aiignore` file). `bash_exec` (bash) on Unix, `posh_exec` (PowerShell) on Windows — exactly one registers, selected by build tag (see [Shell-Execution Tool](#shell-execution-tool-bash_exec--posh_exec)) |
| `read_file`           | File      | `local_read` | yes       | Read file contents (streaming, O(1) memory, default 2000-line window); document formats (pdf, docx, pptx, xlsx, odt, html, htm) auto-converted to markdown via markitdown; image files (png, jpg, jpeg, gif, webp) return a normalized vision image block stored in the session image store, gated on the active model's vision capability (see [Image Read](#image-read-read_file-wrapper)); an `.aiignore`-excluded path is refused outright — the model asks the user rather than retrying |
| `write_file`          | File      | `local_write` | no        | Create/overwrite file; an `.aiignore`-excluded target or `.aiignore` itself is refused outright |
| `edit_file`           | File      | `local_write` | no        | Apply targeted edits to existing file; an `.aiignore`-excluded target or `.aiignore` itself is refused outright |
| `list_directory`      | File      | `local_read` | yes       | List directory contents; entries excluded by `.aiignore` carry a trailing `[ai-ignored]` marker (the agent's file tools cannot open them — ask the user), and an `.aiignore`-excluded directory is refused outright |
| `create_directory`    | File      | `local_write` | no        | Create directory (recursive); an `.aiignore`-excluded target or `.aiignore` itself is refused outright |
| `delete_directory`    | File      | `local_write` | no        | Remove directory recursively; an `.aiignore`-excluded target or `.aiignore` itself is refused outright |
| `delete_file`         | File      | `local_write` | no        | Remove single file; an `.aiignore`-excluded target or `.aiignore` itself is refused outright |
| `glob`                | Search    | `local_read` | yes       | Glob pattern file matching (`.gitignore` + nested `.aiignore` honoured; a search rooted at an `.aiignore`-excluded path is refused; a walk crossing macOS privacy-protected folders escalates) |
| `ripgrep`             | Search    | `local_read` | yes       | Fast regex content search (shells out to `rg`; `.gitignore` + nested `.aiignore` post-filtered; a search rooted at an `.aiignore`-excluded path is refused; a walk crossing macOS privacy-protected folders escalates) |
| `semantic_search`     | Search    | `system` | yes       | Vector similarity search (optional; `.aiignore`-excluded paths are never served, independently of `respect_aiignore`) |
| `web_fetch`           | Web       | `remote_read` | yes       | Fetch URL content                                  |
| `web_search`          | Web       | `remote_read` | yes       | Search the web (optional; provider: `brave`/`tavily`/`exa` API key, self-hosted `searxng` base_url, or best-effort `duckduckgo` — see [docs/search-providers.md](../../../docs/search-providers.md)) |
| `finish`              | Agent     | `system` | no        | Signal task/step completion                        |
| `ask_user`            | Agent     | `system` | no        | Prompt user for information (c0wrk-specific, `core/tools/askuser.go`) |
| `propose_goal`        | Agent     | `system` | no        | Goal-mode derivation: submit a {condition, verify} goal proposal for user sign-off. Blocks until the user approves (optionally with edits) or cancels. A no-op outside a derivation Conductor run (no `GoalProposer` in context). See [../goal-mode.md](../goal-mode.md). |
| `declare_verification` | Agent   | `system` | no        | Goal-mode verification: write the independent verifier's structured {confirmed, blocked, reason, evidence, findings?} verdict into the context-injected `VerificationSink`. `confirmed: true` **requires non-empty evidence**; `blocked: true` (mutually exclusive with `confirmed`) **requires a non-empty reason**; `findings` (optional, any verdict kind) is the rejection's structured checklist — every entry complete (`{id, ref, summary, expected?}` with non-empty `id`/`ref`/`summary`, fail-closed). A no-op outside a verification pass (no sink in context). See [../goal-mode.md](../goal-mode.md). |
| `list_step_outputs`   | Agent     | `system` | no        | List completed step results                        |
| `read_step_output`    | Agent     | `system` | no        | Read specific step output                          |
| `read_final_result`   | Agent     | `system` | no        | Read the prior task's final result from the blackboard |
| `update_checklist`    | Agent     | `system` | no        | Update checklist for current step or standalone. A context `ChecklistGuardFunc` rejects **starting** a standalone (empty step_id) checklist once a plan is active in the run, but keeps accepting one already begun earlier in the run. |
| `declare_step_complete` | Agent   | `system` | no        | Signal inline plan step completion (emits `plan_step_complete`) |
| `store_fact`          | Agent     | `system` | no        | Store fact to blackboard                           |
| `search_facts`        | Agent     | `system` | no        | Search blackboard facts                            |
| `read_attachment`     | Agent     | `system` | yes       | Read the markdown content of a user-attached file by ID (from the context-injected `AttachmentStore`) |
| `batch`               | Agent     | `system` | no        | Execute multiple tool calls sequentially in one turn (intercepted at executor level) |
| `read_skill_resource` | Agent     | `system` | no        | Read skill resource files                          |
| `tool_result_read`    | Agent     | `system` | yes       | Read cached tool result fragments by hash          |
| `delegate`            | Agent     | `system` | yes       | Launch a subagent for a delegated task (`core/tools/delegate.go`) |
| `cancel_delegation`   | Agent     | `system` | no        | Cancel a running delegation (`core/tools/cancel_delegation.go`) |
| `wait`                | Agent     | `system` | no        | Pause the loop for a fixed number of seconds (≤600) — the sanctioned wall-clock wait instead of shell `sleep` (`core/tools/wait.go`, [Waiting Tools](#waiting-tools-wait-wait_for_one-wait_for_all)) |
| `wait_for_one`        | Agent     | `system` | yes       | Block until one async delegation settles and return its `Status:`/`Output:` block (`core/tools/wait_delegation.go`) |
| `wait_for_all`        | Agent     | `system` | yes       | Block until every listed async delegation settles; one block per id (`core/tools/wait_delegation.go`) |
| `reflect`             | Agent     | `system` | no        | Trigger a reflection pass over the task (`core/tools/reflect.go`) |
| `declare_plan`        | Agent     | `system` | no        | Publish a plan for user sign-off (`core/tools/declare_plan.go`) |
| `execute_plan`        | Agent     | `system` | no        | Execute a declared plan inline (`core/tools/execute_plan.go`) |

These agent-infrastructure tools are tagged `ToolGroup: sdktools.GroupSystem` on their constructors — the **reserved `system` group** bypasses policy/judge checks during execution (membership is declared on the tool, not an out-of-band name set; the group cannot appear in `security.groups`). `batch` is additionally intercepted at the executor level before reaching the registry; the executor pre-flights every sub-call input against the target tool's schema and rejects the whole batch with ONE aggregated error — nothing executes — when any sub-call input is invalid (whole-batch repeat and validation circuit breakers watch the rejection pattern; see the fl1nt `specs/domains/tool-system/builtins.md` and `specs/domains/orchestration/executor.md`).

Two system-group tools are **goal-mode-only** (`goalModeTools`, gated by `IsGoalModeTool`/`StripGoalModeTools`): `propose_goal` and `declare_verification`. They are offered to the agent **only** when the session is running a goal loop — a non-goal Conductor run strips them from the available-tool list so the agent never sees goal-specific tools when goal mode is off. The goal loop and the independent verifier receive the unstripped list. The agent-side self-evaluation channel (`declare_goal_status`) was removed by [ADR-139](../../decisions/139-goal-generator-verifier-cycle.md) — the working agent ends an iteration with the ordinary `finish` tool. See [../goal-mode.md](../goal-mode.md).

### Shell-Execution Tool (`bash_exec` / `posh_exec`)

The shell-execution tool is platform-specific: fl1nt's `bash.go` is `//go:build !windows` and `posh.go` is `//go:build windows`, and they are mutually exclusive per OS. A single unconditional constructor call would fail to compile on the other OS, so the registration path is split behind build tags:

- `core/tools/shelltool_unix.go` → `builtins.NewBashExecToolWithInvocation` → registers `bash_exec`
- `core/tools/shelltool_windows.go` → `builtins.NewPoshExecToolWithInvocation` → registers `posh_exec`

Both expose the same constructor signature `newShellExecTool(blocklist, timeouts, bashInvocation, poshInvocation)`; the caller (`RegisterBuiltinTools`) passes the config `ShellBlocklist` plus the optional `shell_exec` launch-shape override (see [Shell Invocation Override](#shell-invocation-override-shell_exec)) to the platform-specific constructor — the Unix file consumes the bash entry, the Windows file the posh entry, a nil pointer keeps the built-in default. The registered name differs per platform, so all name-keyed configuration and policy lookups resolve through `core/tools.ShellExecToolName()` (`bash_exec` on Unix, `posh_exec` on Windows) — see [Blocklist / Policy Key](#blocklist--policy-key) below and [../../architecture/security-model.md](../../architecture/security-model.md).

Prompt data references the shell tool through the `{shell_tool}` placeholder rather than a hardcoded name, so tool-priority guidance always points at the tool actually registered on the current platform. The placeholder is resolved by `prompts.SubstituteShellTool` at each prompt-assembly call site (`core/systemprompt.go`); the embedded prompt vars are kept as raw templates (placeholder recoverable).

#### Blocklist / Policy Key

The shell blocklist and policy are read from the **`execute` group** (`security.groups.execute`) — a single platform-agnostic entry covering both `bash_exec` and `posh_exec`. In `core/builder.go` → `configToBuiltinToolsConfig`, the blocklist is sourced from `cfg.Security.Groups["execute"].Blocklist`; in `applySecurityPolicies` the group policies are applied to the shared registry (`ApplySecurityState`) and to every live per-session clone (`ApplyGroupPolicies` for group policies + auto-approval, plus the tightening-only posture exception `ApplyAutonomyPostureIfTightening` — a revoked unattended posture stops auto-approving immediately; the full posture is re-synced at task launch via `RefreshAutonomyPosture`, ADR-053). The blocklist is **empty by default — c0wrk ships no predefined patterns** (ADR-052): it is the user's personal extension on top of the deterministic flowsh criteria (e.g. a `sudo` or `shutdown` pattern for shapes the criteria deliberately leave to judgment). A load-time migration moves a legacy custom `blacklist:` list into `blocklist:`; lists equal to the old shipped default are dropped (effective empty). The former Windows-only `Remove-Item`-alias platform supplement is deleted — its engine-floor rationale (cross-dialect safety of a *shipped default*) died with the shipped defaults, and the flowsh criteria are dialect-aware by construction (bash and PowerShell grammars each get their own analyzer dialect).

#### Shell Invocation Override (`shell_exec`)

The `shell_exec` config section lets the operator override HOW the platform shell tool launches the agent's command and declare WHICH shell the command text is written in ([ADR-058](../../decisions/058-shell-execution-override.md)). Per tool (`shell_exec.bash_exec` — live on Unix, `shell_exec.posh_exec` — live on Windows):

- `command` is an argv template (first element = binary, exactly one element = the `{command}` placeholder, replaced by the agent's command as a single argv element); empty = built-in `bash -c` / `powershell.exe -NoProfile -NonInteractive -Command` shape.
- `shell` is a closed enum — `bash|sh|zsh|ksh|dash` (bash family) and `powershell|pwsh` (PowerShell family) — seeded with the tool's native kind when omitted; an omitted kind is silent, an invalid entry is fail-soft (load warning in `config.normalizeShellExec` + section reset to the default shape).

The declared kind reaches the engine as `sdktools.ShellInvocation` (`backend/configadapter.go` → `BuilderConfig.ShellExec` → `BuiltinToolsConfig` → `newShellExecTool`) and drives three things: the composed tool description (an override rewrites only the "Purpose:" header with the real launch command + declared shell — the description is the prompt channel that reaches every agent able to call the tool; the default invocation keeps the legacy description byte-for-byte), the flowsh analysis dialect (the registry's `AttachShellAnalysisForTool` resolves it via `sdktools.ShellAnalysisLangForTool` from the tool's `DeclaredShellKind()`), and the PowerShell-only UTF-8 bootstrap. Runtime edits (Settings → Security → Shell execution card, `GetShellExecSettings`/`UpdateShellExecSettings`) re-register the tool through the same atomic `UpdateShellBlocklist` path as blocklist edits, with rollback on failure. Security gates are unaffected: policy, blocklist, flowsh criteria, confirmations, and verify-on-edit's unattended canonical gate all behave identically — the override changes how a command is launched, never what is checked.

## Registration Order

```go
RegisterBuiltinTools(registry, cfg):
  1. shell-exec tool — `bash_exec` on Unix, `posh_exec` on Windows (with the user blocklist + timeouts; constructor call split by build tag in `core/tools/shelltool_{unix,windows}.go`)
  2. File tools (read, write, edit, list, mkdir, rmdir, rm)
     — read_file is registered as `NewReadFileDocTool`, a wrapper over fl1nt `ReadFileTool` that transparently converts document formats to markdown and returns image formats as vision blocks (plain-text files delegate to the inner tool unchanged)
  3. finish
  4. web_fetch
  5. web_search (optional: needs search provider config — API key, SearXNG base_url, or duckduckgo; recommended: the API-backed providers, see docs/search-providers.md)
  6. glob, ripgrep
  7. tool_result_read
  8. batch
  9. read_step_output, list_step_outputs, read_final_result
  10. update_checklist, declare_step_complete
  11. store_fact, search_facts
  12. read_attachment (reads user-attached files via the context-injected `AttachmentStore`; attachment IDs are surfaced by `Orchestrator.augmentWithAttachments`)
  13. semantic_search (optional: needs vector search func)
  14. ask_user (optional: needs ask_user func)
  15. delegate, cancel_delegation, wait, wait_for_one, wait_for_all, reflect — delegation/reflection coordination primitives and the waiting tools (always registered; delegation waits return an execution-class error without a `DelegationRegistry`; `wait` needs no collaborator)
  16. declare_plan — plan declaration coordination primitive (always registered; `declare_plan`'s `await_approval` mode needs a `PlanApprovalFunc`)
  17. propose_goal — goal-mode derivation coordination primitive (always registered; a no-op outside a derivation Conductor run)
  18. declare_verification — goal-mode independent-verifier verdict writer (always registered; a no-op outside a verification pass; `confirmed` requires non-empty evidence, `blocked` a non-empty reason, `findings` — when carried — complete entries)
  19. execute_plan — plan execution coordination primitive (always registered; reads the declared plan from the blackboard via a context-injected `PlanStepExecutor`; no-op outside a Conductor run)
```

Note: `read_skill_resource` is registered separately in `NewOrchestratorBuilder` (not in `RegisterBuiltinTools`).

## `ask_user` (c0wrk-specific)

The `ask_user` tool and its UI types (`AskUserFunc`, `AskUserRequest`, `AskUserResponse`, `AskUserQuestion`, `AskUserAnswer`, `AskUserOption`) live in `core/tools/` — c0wrk owns these host-application UI concerns. The tool is registered only when an `ask_user` func is provided.

Each option has a `label`, a `value`, and an optional display-only `description`. The question-level `recommended` array contains the values of recommended options. The closed option schema rejects misplaced `recommended` keys during pre-dispatch validation. See [ADR-133](../../decisions/133-ask-user-option-descriptions.md) and [ADR-135](../../decisions/135-ask-user-responses-schema.md).

## Error Handling

### Error Classes (c0wrk tools, ADR-137)

The c0wrk-specific tools follow the fl1nt [tools contract](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/tools.md) for the typed `ToolResult.ErrorKind` — the class says *which stage* failed so the executor's emitters, `Step.ErrorKind`, the `tool_result` event, the quality metrics and the tool card can tell a fix-your-arguments failure from an execution failure without parsing the prose:

- **`invalid_call` — `sdktools.InvalidCallResult("…")`, the argument contract.** Every check a tool runs on its OWN input before doing any work: `ask_user` (empty `questions`, empty/duplicate question id, empty text, no options, option-level `recommended`, empty/duplicate option value/label), `declare_plan` (`validatePlanTasks` — missing id/summary/description/`depends_on`, unknown or empty dependency, duplicate id, cycle; empty `tasks`; unknown `mode`), `delegate` (empty `tasks`; every `validateDelegationTasks` failure — missing fields, duplicate/existing id, unknown agent, bad model override, unknown tool group, self/unknown/async `depends_on`, cycle — the plan-declared refusal, and the verification-context write-grant refusal (`validateVerificationGrant`, [ADR-155](../../decisions/155-differential-generator-verifier-cycle.md): an explicit `local-write`/`remote-write`/`all` grant from the verifier or any launch in its delegation subtree), all BEFORE any launch), `cancel_delegation` (empty `id`), `declare_step_complete` (empty `step_id`), `reflect` (unknown `scope`, missing `delegation_id` for `scope=delegation`), `propose_goal` (empty `condition`/`verify`, unknown verification mode), `declare_verification` (`confirmed` without complete evidence, `confirmed` and `blocked` together, `blocked` without a non-empty `reason`, incomplete findings entries — empty/whitespace `id`/`ref`/`summary` on a verdict that carries `findings`), `execute_plan` (a malformed envelope; an unknown `step` id — the Conductor wraps `tools.ErrUnknownPlanStep` and the tool classifies it with `errors.Is`), the `read_file` document wrapper's inverted/invalid line ranges, and the waiting tools' malformed input (above). A JSON decode failure is `sdktools.ParseInputError` — the same class.
- **Zero kind — `sdktools.ErrorResult`, the execution class.** Everything where the request was well-formed and the environment could not serve it or the work failed: a missing registry/launcher/publisher/sink/proposer/executor in context ("not running inside a Conductor"), a publish/approval/proposer/reflect failure, `delegate` registration failure, `cancel_delegation`/`wait_for_*` on an unknown id, a `read_file` whose path does not exist. A **user** decision (`declare_plan` abandoned, `propose_goal` cancelled) is also the zero kind — it is not the model's call that was wrong.
- **Registry-level classes** (not the tools' own): the registry's schema validation, disabled-tool, MCP-gating and delegation-catalog gates are `invalid_call`; its policy deny, judge block, user/silent/assisted denial, confirmation unavailable/timeout and pre-execute-hook failure keep the zero kind — see [README.md](README.md) (*Result classes at the pipeline's exits*).
- **Guard:** a `go/parser` test in `core/tools` (`TestNoValidationErrorOnPlainErrorResult`) fails the build if any tool in the package reports a `validation error:` text through a plain `ErrorResult` or a bare `ToolResult{IsError: true}`.

## Waiting Tools (`wait`, `wait_for_one`, `wait_for_all`)

Three `system`-group tools give an agent a sanctioned way to pause or await a delegation. The table describes their baseline availability; the run's catalog and [Model Profiles](../model-profiles.md) determine which tools are advertised. An advertised wait bypasses group policy as a system tool. All three are registered in `RegisterBuiltinTools` right after `delegate`/`cancel_delegation` (item 15 above). See [ADR-136](../../decisions/136-wait-tools.md).

| Tool | Input | Availability | Behaviour |
| ---- | ----- | ------------ | --------- |
| `wait` | `{seconds: number}` (required) | Every agent — Conductor, every subagent (plain and redelegating), plan-step executors and E2S | Blocks for `seconds` on a `time.Timer`, racing `ctx.Done()`. `seconds <= 0` (or missing) → `invalid_call` ("wait: seconds must be a positive number"). `seconds > 600` → clamped to **600** and the result names the clamp. Success → `Waited Ns.` (`Waited 2.5s.` for fractions) plus the clamp note ` (clamped from 1000s to the 600s maximum)`. A user interrupt ends the wait early with a NON-error `Waited {elapsed}s of {requested}s. Interrupted by the user. Not an error — proceed.` result (**User interrupts** below). A cancelled context returns `ctx.Err()` from `Execute` — never a "Waited" result. |
| `wait_for_one` | `{delegate_id: string}` (required), `{timeout: number}` (seconds, optional) | Conductor and redelegating subagents (conductor-only set — see [conductor-tools.md](../../contracts/conductor-tools.md)) | Resolves the registry from context (nil → `ErrorResult` "wait_for_one: no delegation registry in context"). Unknown id → `ErrorResult` naming it (execution class). Then parks on the registry's `StateChanged()` broadcast until the delegation is terminal, the timeout expires, a user interrupt ends the wait early (**User interrupts** below), or the context is cancelled. |
| `wait_for_all` | `{delegates: string[]}` (required, `minItems: 1`), `{timeout: number}` (optional) | same as `wait_for_one` | Same loop over every id: duplicates collapse, **every** unknown id is named in one `ErrorResult` before any waiting, and the call returns only when ALL ids are terminal. Timeout expiry and a user interrupt return the same NON-error still-running listing; nothing is cancelled (**User interrupts** below). |

**Timeout semantics (`wait_for_*`).** Default **120 s**; `timeout <= 0` → `invalid_call`; `timeout > 600` → clamped to **600** (mirrors `wait`'s cap so no waiting tool can park a run longer). Expiry is **not an error**: the result is `Still running after Ns: id (status), …` plus the hint to call the tool again or `cancel_delegation` — the delegations keep running and a second call picks them up where the first left off.

**Terminal states.** A wait treats `completed`, `failed`, `cancelled` and `paused` as settled (`paused` is a recoverable checkpoint the Conductor must see, not something to wait through). The settled result carries one `### <id>` block per delegation with `Status:` and either `Output:` (completed / paused) or `Error:` (failed); `cancelled` renders `Status: cancelled` only. `IsError` is **false** for every settled outcome — a failed delegation is an observation about the subagent, not a failure of the wait.

**User interrupts (main-flow waits only).** A user action can end an in-flight wait early. The run's executor owns one `tools.WaitInterrupter` per request — installed at request entry next to the pause signal and cleared on exit (`Orchestrator.installWaitInterrupter`), so an interrupt can never fire into a finished request and `InterruptParkedWait` is a no-op when nothing is parked — and each wait tool registers itself with it while parked (`WaitInterrupterFrom(ctx)`; a nil interrupter keeps the legacy never-firing behavior). An interrupt is a **USER ACTION, not an error**: every interrupted result is a non-error observation stating exactly the two facts the tool knows — the wait was ended by a user action, and that is not an error — without asserting anything about why the user acted or whether the awaited event happened. `wait` → `Waited {elapsed}s of {requested}s. Interrupted by the user. Not an error — proceed.` (the clamp note rides along when the request was clamped); the live-send path passes the dedicated nudge reason (`WaitInterruptNudgeReason`, `"the user sent a message"`) and gets the one shape allowed to claim a follow-up: `Interrupted: the user sent a message. Not an error — the message follows as the next user message.` `wait_for_one`/`wait_for_all` → `Interrupted by the user after {elapsed}s. Not an error — the delegations keep running.` followed by the same still-running listing the timeout produces — nothing was cancelled, and an interrupt landing on a list that settled in the render window degrades to the plain settled listing (that path never renders the cause). Stop keeps priority: a run cancelled in the same instant surfaces `ctx.Err()` from `Execute`, never an interrupted result. **Subagent waits stay non-interruptible** — `subagentCtx` and `redelegTaskCtx` strip the interrupter from the child context (`tools.WithWaitInterrupter(ctx, nil)`; the goal verifier strips it too), so a subagent's or redelegating child's waits keep the legacy behavior while the goal-loop turns and E2S parks carry the request's interrupter. The two user entries are the stop-wait button (`FrontendAPI.InterruptWait` → `Manager.InterruptWait` → `Orchestrator.InterruptParkedWait("")` — the empty reason renders the generic shape; `(false, nil)` when nothing is parked) and a live send (the sendMessage live branch queues the message FIRST and interrupts with the nudge reason SECOND — see [session-lifecycle.md](../session-lifecycle.md) § Live-send).

**Error classes** (the typed `ToolResult.ErrorKind`, [fl1nt `specs/contracts/tools.md`](https://github.com/v0lka/fl1nt/blob/main/specs/contracts/tools.md)): malformed input, non-positive `seconds`/`timeout` and an empty `delegates` array are `invalid_call` (the model's own request is unusable); a missing registry and unknown ids are plain `ErrorResult` with the **zero** kind (execution class — the request was well-formed, the environment could not serve it). A cancelled context is a Go error from `Execute`, not a tool result. A user interrupt is neither: every interrupted result is `IsError: false` — a user action, not a failure (**User interrupts** above).

**Wake-up signal.** `DelegationRegistry.StateChanged()` returns a broadcast channel that the registry closes on every `Complete`, `CompletePaused` and `Cancel` exit path (and on no other transition — `Register`/`Start` never signal). The wait loop takes the channel **before** reading state, so a transition can never land between the state read and the channel grab ([delegation.md](../orchestration/delegation.md) § Registry wake-up signal).

**Breaker and timeout exemptions.** Blocking is the tools' job, so all three names are exempt by name from the executor's circuit breaker and repeat-identical-call breaker (`circuitBreakerExemptTools` / `repeatExemptTools`) and — unconditionally — from the per-call tool timeout in fl1nt (`alwaysExemptWaitTools`: no replaced or cleared exemption set can ever hand them to the ceiling; they also sit in the default `defaultToolCallTimeoutExemptTools` the config knob replaces), and from the E2S tool-call ceiling (`core/e2s/tool_watchdog.go` — `wait` only, the other two never reach E2S), and all three are in `coreNonCacheableToolNames` (the eager tool-result cache behind `tool_result_read`) so a later read can never hand back a stale "Waited 5s." or a `wait_for_*` listing describing a registry state that has moved on; the fl1nt short-circuit replay is a whitelist the waits are not on, so a replay can never skip the wait itself. The `batch` pre-flight treats them like any other tool.

**Prompt guidance.** `orchestrator_system.md` / `orchestrator_lite.md` and `e2s.md` / `e2s-lite.md` carry placeholders rendered by `prompts.SubstituteWaitingDirective` from the advertised tool set. The guidance names only the available waiting tools and is omitted when none are available (see [Model Profiles](../model-profiles.md)). The `delegate` tool's async result names `wait_for_one(delegate_id=…)` / `wait_for_all` ahead of `read_step_output`, and the fl1nt finish guard's pending-delegations nudge names them ahead of `read_step_output` too.

## Goal-Mode Tools (`propose_goal`, `declare_verification`)

Goal mode adds two system-group coordination tools (`ToolGroup: sdktools.GroupSystem` — they bypass policy and the tool judge because they are coordination primitives, not user-facing capabilities). They are safe to register unconditionally and are no-ops outside a goal-mode run (the context value they read is nil). The agent-side self-evaluation channel (`declare_goal_status` and its `GoalStatusSink`) was removed by [ADR-139](../../decisions/139-goal-generator-verifier-cycle.md) — the working agent ends a goal iteration with the ordinary `finish` tool, and its report is the met claim the independent verifier adjudicates.

- **`propose_goal`** (`core/tools/propose_goal.go`) — used by the derivation agent to submit a {condition, verify, verification_mode} goal for user sign-off. It reads a `GoalProposer` from the context (`GoalProposerFrom`), which the orchestrator injects during `deriveGoal` (desktop supplies the implementation that emits a `goal_proposal` event and blocks for the user response). The approved (possibly user-edited) values are echoed back so the agent commits to the user's wording. A no-op (clear error) when no proposer is in context.
- **`declare_verification`** (`core/tools/declare_verification.go`) — the single channel through which the independent verifier reports its structured outcome — the goal loop's only verdict channel. It writes a `VerificationOutcome` (`Confirmed`, `Blocked`, `Reason`, `Evidence`, `Findings`) into the per-pass `VerificationSink`, which the verification pass injects. **Exactly one of `Confirmed`/`Blocked` is set on a recorded verdict** (a plain reject carries both false; the tool enforces the mutual exclusion before an outcome reaches the sink). **Declaring `confirmed: true` requires non-empty, complete evidence**; **declaring `blocked: true` requires a non-empty reason** (blocked is legitimate only for unachievability as formulated — "the executor ran out of time" is a reject); incomplete evidence entries are rejected for both verdict kinds. **`Findings` is the rejection's structured checklist** (`findings[]` of `{id, ref, summary, expected?}`, one entry per unmet expectation, [ADR-155](../../decisions/155-differential-generator-verifier-cycle.md)): optional — a prose-only reject is valid — but any verdict that carries findings must carry them complete (an entry with an empty or whitespace `id`/`ref`/`summary` is an `invalid_call` before any state change, for every verdict kind); on a delta pass a reject carries the updated findings (still-open findings keep their prior ids, new findings get fresh ids). A no-op (clear error) when no sink is in context. Offered only to the independent verifier, not the main agent (`verifierToolFilter`/`verifierReDerivationToolFilter` build the verifier's group-based toolset — see [../goal-mode.md](../goal-mode.md)).

Both follow the same context-injection pattern as `declare_plan`/`ask_user`: the orchestrator injects the dependency via a context value before the relevant Conductor run; the tool reads it back at execution time. See [../goal-mode.md](../goal-mode.md) for the full goal-mode lifecycle.

## Tool-Manager Wiring (`rg`)

`ripgrep` invokes the `rg` binary via `exec.CommandContext` and parses the `rg --json` event stream (exit code 1 = "no matches", not an error; ≥ 2 = `IsError`). The `rg` binary is a managed runtime dependency provided by `core/toolmanager/` — downloaded on first run to `~/.c0wrk/tools/bin/` and PATH-prepended at startup (ADR-010).

## Ignore Filtering and the `.aiignore` Access Boundary (`glob` / `ripgrep` / the file tools)

The project's ignore files play two different roles, and every tool surface honours both ([ADR-162](../../decisions/162-aiignore-access-boundary-and-lazy-ignore-resolution.md)):

- **`.gitignore` is a discovery filter.** It shapes listings, globs, search and the vector index, and git remains its authoritative interpreter (global excludes, negation). A `.gitignore`d path is never an access concern: every tool reads, writes and edits it like any other path, and `.gitignore` itself is freely editable.
- **`.aiignore` is a hard access deny.** Whatever it excludes must not be readable by the agent's read surfaces, regardless of what any other rule says. The access verdict is `IgnoredByAIIgnore` — the `.aiignore` layer alone — so a `!` in `.gitignore` (or in config patterns) never re-includes an `.aiignore` exclusion, and a nested `.aiignore` is consulted even beneath a directory a discovery layer excludes.

The session manager attaches one **multi-root resolver** over the symlink-resolved, deduplicated workspace path **plus** the session's auxiliary work directories (`backend/session/manager_execution.go` → `injectIgnoreChecker` → `tools.WithIgnoreChecker`) once per task; every consumer below reads it back through `tools.IgnoreCheckerFrom`:

- **The structured file tools** (`read_file`, `list_directory`, `glob`, `ripgrep`, `write_file`, `edit_file`, `delete_file`, `create_directory`, `delete_directory`) carry a tool-local judge (fl1nt `tools/builtins/file_judge.go`) that returns a **Deny** outcome when the target is `.aiignore`-excluded (`ai_ignored_path`) or when the target IS an `.aiignore` file (`ai_ignore_mutation` — the boundary's own rules are not model-mutable). The c0wrk registry turns a Deny into a flat, **policy-independent refusal before any policy branch**: under `allow`, under `user_confirm` and under every silent sub-policy alike — no confirmation request, no advisory or strict judge, and a zero `ErrorKind` (the call was well-formed; ADR-137). `list_directory` additionally marks entries excluded by `.aiignore` with a trailing `[ai-ignored]` marker: the entry exists but the agent's file tools cannot open it, so the model asks the user instead of retrying.
- **The `read_file` wrapper's document and image branches** (`core/tools/read_file_doc.go`, `core/tools/read_file_image.go`) are gated by the same verdict: the wrapper embeds fl1nt's `ReadFileTool`, so it inherits the inner tool's `Judge` — the registry refuses an `.aiignore`d `.pdf`/`.png` before any conversion, vision gate or file read runs (`core/tools/read_file_doc_aiignore_test.go`).
- **`glob` and `ripgrep`** take the *discovery* verdict (`checker.Ignored`): `glob` honours `.gitignore` **and** nested `.aiignore` files fully (resolver-based); `ripgrep` honours `.gitignore` natively and post-filters every emitted match and context path through the same checker `glob` uses, so root **and** nested `.aiignore` files are honoured uniformly by both tools (no `--ignore-file` flag is passed; `rg` still searches the `.aiignore`-matched files and the tool discards their entries). A search *rooted* at an `.aiignore`-excluded path is refused outright by the same judge.
- **`semantic_search`** enforces the boundary at query time independently of the indexing toggle `respect_aiignore`: the vector index drops every candidate whose hydrated source path is `.aiignore`-excluded under the requesting root (`core/vectorindex/aiignore.go`), so an `.aiignore`d chunk is never served even if it was indexed before the rule existed.
- **The shell tools** refuse a concrete read of an `.aiignore`-excluded target through the flowsh C11 criterion (`ai_ignored_path`) and any write to an `.aiignore` file (`ai_ignore_mutation`) — the same Deny the registry honours, under the C11 limits the flowsh analysis documents (an unresolvable target cannot be classified; see [security-model.md](../../architecture/security-model.md)).
- **When no checker is plumbed through the context** (e.g., No Project with no workspace and no work directories), there are no `.aiignore` rules at all: nothing is denied and the tools keep their pre-boundary behaviour byte for byte.
- **The operator-authored `verify_on_edit` command** is the one path the boundary does not gate: it is user configuration, never model output, and the runner replaces the task's checker with a no-op (`core/verify_on_edit.go`). The unattended dispatch path itself honours a judge Deny like every other path (see [security-model.md](../../architecture/security-model.md)).

Every nested execution surface inherits the checker through its context — delegated subagents (`subagentCtx`), the goal verifier (its own context derivation and tool-exec chain) and the E2S loop (its dispatch context) — pinned by `core/aiignore_context_test.go` and `core/e2s/loop_context_test.go`; `core/aiignore_boundary_e2e_test.go` drives every listed refusal and allowance through one session registry with `allow` on every group and asserts no content from the excluded tree appears anywhere in the trajectory.

See [ADR-162](../../decisions/162-aiignore-access-boundary-and-lazy-ignore-resolution.md) for the boundary and the lazy resolver, [ADR-016](../../decisions/016-aiignore.md) for the ignore-files-as-source-of-truth decision, and [security-model.md](../../architecture/security-model.md) for the deny floor and the new reason codes.

## macOS Privacy-Protected Folders (`glob` / `ripgrep`)

`glob` and `ripgrep` are registered as thin c0wrk wrappers (`core/tools/privacy_scope.go`) that embed the fl1nt tools and override only `Judge` and `Description`; `Execute` is the inner tool's. On macOS every child process of the app inherits its TCC identity, so a recursive walk from the home directory makes macOS prompt the user once per protected folder (Desktop, Documents, Downloads, Photos, app data under `~/Library`, cloud storage, removable volumes) — and, because a local build is re-signed on every rebuild, the prompts return after each build. Design record: [ADR-176](../../decisions/176-macos-privacy-scope-escalation.md).

- **Protected list (darwin only; empty elsewhere).** Consent folders: `~/Desktop`, `~/Documents`, `~/Downloads`, `~/Pictures`, `~/Movies`, `~/Music`. Trees: `~/Library` (cloud storage mounts under `~/Library/CloudStorage/`), `/Volumes`.
- **Signal, not refusal.** A search whose walk root contains a protected entry gets a **soft, non-canonical** judge escalation with the host-local code `macos_privacy_scope` ([security model](../../architecture/security-model.md#macos-privacy-scope-host-local-soft-code)). The reason names the contained entries and advises narrowing `path` to the specific folder or file when the task needs files there. The registry routes it like any soft reason — a card in `standard` mode, the strict judge in `assisted`, the `silent_mode` sub-policies unattended — and an approved call runs unchanged. A root inside a consent folder (the folder itself included) raises nothing: it names that folder, and the system prompt is the expected consent step. A tree's own root escalates, while a root strictly below it (e.g. `~/Library/Logs`, `~/Library/CloudStorage/Dropbox`) raises nothing.
- **Judge merge.** The wrapper calls the inner judge first: a `Deny` (the `.aiignore` boundary) and a hard escalation keep their verdict and code (the privacy reason joins a hard reason's text); otherwise the outcome becomes the `macos_privacy_scope` soft escalation, carrying an inner soft reason (`outside_session_roots`) in its text.
- **Walk root.** Resolved exactly as the inner tool resolves it: empty `path` is the workspace, anything else goes through `builtins.ResolvePath`, with no lexical clean (a `symlink/..` spelling resolves the way the walk does). `ripgrep`: that root when it is a directory; a single file never escalates. `glob`: the root raw-joined with the pattern's literal prefix (`doublestar.SplitPattern`), checked only when the remaining pattern descends (contains `/` or `**`) — a single-segment pattern lists one directory and reads no protected contents.
- **Description.** On darwin both tools carry a c0wrk description with a `macOS:` line naming the rule, so the model narrows `path` before spending the call; it restates fl1nt's text within the 1200-byte description guard. Elsewhere the description is fl1nt's, byte for byte.
- **Out of scope.** The shell tools (`find ~`, `rg … ~` through `bash_exec`), MCP search tools and external-runtime subagents (Claude Code, ACP) walk the filesystem outside this signal; the model-profile compact descriptions (`core/modelprofiles`) do not carry the `macOS:` line.

## Document Conversion (`read_file` wrapper)

`read_file` is registered as `NewReadFileDocTool` (`core/tools/read_file_doc.go`), a wrapper that embeds fl1nt's `ReadFileTool`. Plain-text files delegate to the inner streaming reader unchanged. Document formats — pdf, docx, pptx, xlsx, odt, html, htm — are converted to markdown via `core/markitdown` (the managed markitdown CLI, ADR-010; the same converter used by the attachment flow in [../session-lifecycle.md](../session-lifecycle.md)). The `.aiignore` access boundary is enforced before this branch: the wrapper inherits the inner `ReadFileTool`'s `Judge`, so the registry refuses an `.aiignore`-excluded document outright — no conversion runs, no bytes are read (see [Ignore Filtering and the `.aiignore` Access Boundary](#ignore-filtering-and-the-aiignore-access-boundary-glob--ripgrep--the-file-tools)).

**Vision assistance** — when the managed venv is installed and the model active at the moment of the read is vision-capable, the conversion runs through the markitdown Python API (embedded driver) instead of the CLI, so images embedded in the document are captioned by that model. The vision parameters are resolved PER DOCUMENT from a resolver the Orchestrator attaches to the task context — a mid-task model switch applies to the next read. Any failure degrades to the plain CLI path. **Note the egress implication**: embedded document images are sent to the active LLM provider's endpoint (see [Vision-assisted Document Conversion — Data Egress](../session-lifecycle.md#vision-assisted-document-conversion--data-egress)); there is no separate config toggle.

**Caching** — the wrapper implements fl1nt's optional `ContentBackedReader` interface (`IsContentBacked` returns true only for document extensions). The executor therefore stores converted results in memory (content-backed, paginatable via `tool_result_read`) instead of treating the file on disk as the backing store. Converted markdown is additionally persisted under `<session-temp>/conversions/<sha256(path+mtime+size+vision-identity)>.md`, so paginated reads and re-reads don't re-run the subprocess; the key changes when the source file is modified **or when the vision configuration differs** (a document converted without captions is never served from cache after switching to a vision-capable model, and vice versa). Writes are atomic (temp file + rename) so concurrent readers never observe a half-written entry.

**Fallback** — on conversion failure, or when markitdown is unavailable, the wrapper falls back to the inner streaming reader with a warning prepended (`[Warning: document conversion failed …; showing raw file content.]`).

**Limits** — the same `DefaultFileLimits()` caps (`MaxLineBytes`, `MaxWindowLines`) apply to converted output, and the requested line range is validated up front to prevent inverted-range panics. The converter is lazily initialized on first document read (2-minute per-file timeout; a vision-assisted attempt shares one elevated ≥5-minute budget with its plain fallback).

**Conversion output cap** — `markitdown.MaxConversionOutputBytes` (32 MiB, `core/markitdown/converter.go`) is a two-sided contract: `core/markitdown` FAILS (never silently truncates) a conversion whose output exceeds the cap, and the `read_file` document-conversion cache sizes its disk reads with `safeio.ReadFileLimited(…, MaxConversionOutputBytes)` — the safeio default cap sitting between the two limits would silently disable the cache for the largest legal results. Raise both sides together.

## Image Read (`read_file` wrapper)

Image files — png, jpg, jpeg, gif, webp (case-insensitive extension match) — are intercepted by the same `ReadFileDocTool` wrapper **before** the document/plain-text branches (ADR-138). They never reach markitdown; the branch lives in `core/tools/read_file_image.go`:

- **Path gates first, identical to the inner read_file.** Resolution goes through the SDK resolver (`builtins.ResolvePath`, the same symlink handling and workspace containment); a relative spelling that POSIX-resolves outside the workspace, an escaping relative symlink, or an unresolvable workspace root delegates to the inner tool and surfaces the inner tool's exact error. The `.aiignore` access boundary is enforced before this branch — the wrapper's inherited `Judge` refuses an `.aiignore`-excluded image at the registry, so no vision gate, store write or byte read runs. The judge policy is untouched — the wrapper inherits `local_read` (reads outside the session roots keep the registry's confirmation flow).
- **Vision gate after resolution.** The ACTIVE model's vision capability resolves PER CALL through the same `markitdown.VisionResolverFrom(ctx)` resolver the Orchestrator attaches to the task context (a mid-task model switch applies to the next read). A missing resolver or nil options — not vision-capable, no usable provider surface, or no credentials — refuses with an execution-class error naming the remedy ("switch to a vision-capable model") **before any bytes are read or any provider is called**; the refusal carries no image blocks.
- **Normalization** rides fl1nt's shared imageutil (`tools/builtins/imageutil.go`, exported for host wrappers alongside web_fetch's image mode): magic-byte sniff (an image extension whose payload sniffs as non-image is refused), bounded decode (payload cap 10 MiB, header-dimension decode ceiling 8000px), white compositing, downscale to a 1568px long side, re-encode to RGB JPEG q90. The result is exactly one `llm.ContentBlock{Type: "image", MediaType: "image/jpeg"}`.
- **Session images store.** The normalized bytes are written into the per-session images directory (`config.SessionImagesDir` → `<session-dir>/images`, the same store user-attached images use). The path is delivered through the tool context — the backend injects `core/tools.WithImagesDir` on every task context (fresh send and resume alike, mirroring `sdktools.WithTempDir`); core never imports backend/config. The store file name is deterministic (`read_<sha256(path+mtime+size)[:16]>.jpg`), so re-reading an unchanged file rewrites the same entry instead of accumulating duplicates; the directory is created on demand with `safeio.MkdirAllRealWithin` — `WithImagesDir` carries the agent-dir containment root alongside the store path (both injected by the backend), mirroring the attachment path: only real directories are created and a pre-existing link resolving outside the root is refused, so a planted link can never divert the persisted images out of the operator tree — and writes are atomic (temp file + rename). A missing store path or root in the context is an explicit execution-class failure, never a silent skip.
- **Result shape.** `ToolResult{Content, Images}` — the caption names the source file, source dimensions, normalized media type and the stored path; the image block rides the `Images` channel (it is NOT written to the executor's textual `ToolResultCache` — replay of the content-backed entry reproduces the caption text only). `IsContentBacked` returns true for image extensions: the caption caches in memory like converted markdown.
- **Line-range parameters** are ignored for images (the image is returned whole) with an explicit note in the caption; malformed ranges (negative, inverted) keep the inner tool's `invalid_call` class (ADR-137). Every failure past path resolution is execution-class (zero `ErrorKind`): missing file, oversize payload, undecodable/mismatched payload, store failures.

## Web Fetch Proxy and SSRF (`web_fetch`)

`web_fetch` allows a loopback TCP connection only when the enabled `proxy` configuration selects that exact endpoint for the request. A direct route (including `proxy.bypass_list`) retains the private/reserved IP dial-time block. Environment proxy settings do not grant the exception.

Before forwarding any request to a proxy, `web_fetch` checks that the destination IP or every address returned by local DNS is outside private/reserved ranges. Unverifiable destinations are refused. Redirect targets remain subject to the redirect guard and, if forwarded, the same proxy destination check. The trusted proxy must also block private/reserved destinations at its own egress: the client cannot validate the IP the proxy actually dials.

## Web Search Base-URL Validation (`web_search`)

`search.base_url` is validated in two gates against two forms of the value:

- **Config gate (raw value)** — `backend/config.ValidateSearchBaseURL` checks the RAW stored string at config load and at Settings save (`UpdateSearchSettings`). Searxng-only; empty fails, because `ApplyDefaults` seeds `websearch.DefaultSearxngBaseURL`; a `${ENV_VAR}` placeholder passes unresolved; otherwise the value must be an absolute http(s) URL with a host.
- **Consumption gate (expanded value)** — the `core/tools` search-provider constructor (`CreateSearchProviderWithClient`) re-checks the EXPANDED value fail-closed, so a placeholder can never smuggle an unresolvable or non-http(s) base_url past runtime.

## Limits Configuration

Per-tool output truncation is centralized in the executor's two-stage pipeline (see [../orchestration/executor.md](../orchestration/executor.md)). No individual tool performs per-tool output truncation; all truncation happens in Stage 1 → Stage 2 after the full result is cached.

**`read_file` is special**: for plain-text files it uses a streaming line-range reader (fl1nt `ReadFileRange`) that reads only the requested window from disk — O(1) memory. The file on disk serves as the cache backing store (file-backed cache entry), so `ToolResultCache` stores zero bytes of content for plain-text `read_file` results. Document formats and image files are the exceptions — converted markdown and the image caption are content-backed cached (see [Document Conversion](#document-conversion-read_file-wrapper) and [Image Read](#image-read-read_file-wrapper)).

| Config                              | Affects                    | Default            |
| ----------------------------------- | -------------------------- | ------------------ |
| `toolLimits.readDefaultLines`       | `read_file` window size    | 2000               |
| `toolLimits.perToolTruncation`      | All cacheable tools (map)  | per-tool           |
| `executor.tool_result_budget.cacheTTLSeconds` | ToolResultCache eviction   | 300                |

Default per-tool Stage 1 truncation: `read_file` 2000 lines, `read_attachment` 2000 lines, `ripgrep` 2000, `glob` 2000, `list_directory` 2000, the shell-exec tool (`bash_exec`/`posh_exec`) 5000, `web_fetch` 2097152 bytes (2 MiB).

`read_file` internal safety caps (hardcoded in `DefaultFileLimits()`, not configurable): `MaxLineBytes` 1 MiB (per-line), `MaxWindowLines` 50000 (hard cap per call).

Non-truncation tool limits:

| Config                       | Affects                   | Default             |
| ---------------------------- | ------------------------- | ------------------- |
| `BashTimeouts.MaxTimeout`    | shell-exec (`bash_exec`/`posh_exec`) | 120s                |
| `BashTimeouts.WaitDelay`     | shell-exec (`bash_exec`/`posh_exec`) | 5s                  |
| `ShellBlocklist`             | shell-exec (`bash_exec`/`posh_exec`) | [] (user-authored regex patterns, empty by default — ADR-052) |
| `WebSearchLimits.MaxResults` | web_search                | 5                   |
| `GlobLimits` (`toolLimits.globMaxEntries` / `globMaxResults`, `timeouts.globTimeout`) | `glob` walk bounds (entries / results / wall-clock) | 500000 / 10000 / 30s (each `0` = disabled) |
| `ToolCallTimeout` (`timeouts.toolCallTimeout`) | per-tool-call ceiling, applied to the main, every subagent, and the E2S executor (MCP-sourced calls are exempt by tool source — the MCP engine's own per-leg/elicitation/task budgets bound them; see [mcp-gateway.md](mcp-gateway.md)) | 300s (`0` = disabled) |

The per-tool-call ceiling bounds a single tool call's **execution**. A
user-confirmation wait (the `user_confirm` group policy gate, which blocks
*inside* the tool call) is bounded separately by the registry, just under the
ceiling: a confirmation the user does not answer within the budget yields a
clean denial (the tool is reported as not executed and the loop continues)
rather than letting the executor's watchdog fire its own `ErrToolTimeout` and
abort the whole run. A run cancellation still propagates, and a fast
confirmation leaves the rest of the budget to the tool.

The glob walk is bounded by `GlobLimits` (runaway protection): a single walk is
capped on filesystem entries visited, matching paths collected, and wall-clock
time, and symlinked directories are not traversed. A bound that fires returns the
matches already collected with a warning suffix (a non-error result) rather than
discarding them. An explicit `0` on any field disables that bound; a completely
zero `GlobLimits` (e.g. a zero-value `BuiltinToolsConfig`) falls back to
`DefaultGlobLimits()` so an unpopulated struct cannot register an unbounded walk.
See the fl1nt builtins spec for the engine-level detail.

`GlobLimitsExplicit` (`core/builderconfig.go`, mirrored into
`core/tools.BuiltinToolsConfig`) is the cross-layer contract between the
backend config resolution and the `core/tools` glob constructor: it selects
the no-fallback glob constructor when the operator explicitly customized any
glob knob post-`ApplyDefaults`. An explicit all-zero config (`0 disables` on
entries/results/timeout) must be honored verbatim, not silently replaced by
fl1nt's zero-struct→defaults fallback; `false` keeps that fallback.

## Engine Behavior (canonical in fl1nt)

The following are fl1nt engine primitives, documented in [the fl1nt builtins spec](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/builtins.md) — do not duplicate here:

- Tool implementations (file_reader streaming, ripgrep `--json` parsing, web_search provider abstraction, batch interception, checklist validation)
- File-safety judging (`judgeReadInSessionRoots` / `judgeWriteInSessionRoots`, the 11 `ToolJudger` implementations) — c0wrk's session-root/auto-approval layer on top is in [../../architecture/security-model.md](../../architecture/security-model.md)
- File-coherence checking (`FileCoherenceChecker`, cross-session conflict detection) — wired into context by the c0wrk session manager
- `tool_result_read` fragment reading (file-backed + content-backed entries, coherence validation)

## Adding a New Built-in Tool — Checklist

1. Create the tool file: fl1nt builtins go in `github.com/v0lka/fl1nt/tools/builtins/<name>.go`; c0wrk-specific tools (like `ask_user`) go in `core/tools/`
2. Implement the fl1nt `Tool` interface; add constructor `NewXxxTool(...)` with relevant limits/config
3. Register in `core/tools/builtin_registration.go` → `RegisterBuiltinTools()`
4. If the tool needs config, add a field to `BuiltinToolsConfig`
5. If config comes from `config.yaml`, update `core/builder.go` → `configToBuiltinToolsConfig()`
6. If the tool reads data from external sources (filesystem, web, subprocess), set `Untrusted: true` on `BaseTool` so output is wrapped before entering the LLM context
7. Declare the tool's **capability group** — set `ToolGroup` on `BaseTool` (fl1nt builtins: pick from `tools/group.go`; c0wrk orchestration/infra tools: `sdktools.GroupSystem`, which requires security review). The group drives the tool's policy (`security.groups`), subagent budgets, and verifier sets; an undeclared group fails closed everywhere (ADR-024)
8. If the tool is mutating (writes files, runs commands), it belongs to a mutating group (`local_write`, `execute`, `local_mcp`, `remote_mcp`, `remote_write`) whose default policy is `user_confirm`
9. **Classify every error result** (ADR-137, see *Error Classes* above): an argument-contract check the tool runs on its own input returns `sdktools.InvalidCallResult("validation error: …")` (`invalid_call`); a decode failure returns `sdktools.ParseInputError(err)`; only a tool that ran and failed — or an environment that could not serve a well-formed request — uses `sdktools.ErrorResult` (zero kind). Never report a malformed call through a plain `ErrorResult` (the package's `go/parser` guard test rejects it)

## Invariants

- Registration places `wait`, `wait_for_one`, and `wait_for_all` immediately after `cancel_delegation`; the advertised set is selected separately by the run's catalog and [Model Profiles](../model-profiles.md).
- Delegation waits mark subagent output untrusted, and missing registries and unknown IDs return execution-class errors.
- Waiting guidance names only tools advertised for the run. Wait timeouts report the remaining work as a successful observation. A user interrupt is one too: the interrupted result states the user action and the not-an-error marker without claiming the awaited event happened, and only main-flow waits are interruptible (subagent contexts strip the interrupter).
- An `.aiignore`-excluded path is refused by every structured file tool, by `glob`/`ripgrep` as a search root, by `semantic_search` at query time and by the shell tools — the refusal is a flat zero-kind error (`ai_ignored_path`) under every group policy and every autonomy posture, and no confirmation lifts it
- `.gitignore` is discovery-only: a `.gitignore`d path is read, written and edited like any other path, and `.gitignore` itself is model-editable
- An `.aiignore` file is never model-mutable (`ai_ignore_mutation`) — no write, edit, create or delete targets it, whatever the path spelling resolves to
- The `read_file` wrapper's document and image branches inherit the inner tool's `.aiignore` judge — no branch bypasses the boundary, and the refusal precedes any conversion, vision gate or file read
- The session ignore checker survives every nested execution context — delegated subagents, the goal verifier and the E2S loop dispatch under the same boundary as the Conductor
- The operator-authored `verify_on_edit` command runs ungated by `.aiignore`: it is user configuration, never model output, and the runner replaces the task's checker with a no-op

## Related Specs

- [fl1nt builtins](https://github.com/v0lka/fl1nt/blob/main/specs/domains/tool-system/builtins.md) — canonical tool implementations, file-safety judging, coherence checking
- [README.md](README.md) — tool system overview
- [../../architecture/security-model.md](../../architecture/security-model.md) — policy enforcement and session-root auto-approval
- [../../contracts/core-fl1nt.md](../../contracts/core-fl1nt.md) — tool interface boundary
