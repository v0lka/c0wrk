# Model Profiles

> Historical names: "Small-LLM profile" (ADR-022, ADR-035 prose) and "SLM profile" (ADR-041 nomenclature), both superseded by the Model Profiles rename ([ADR-043](../decisions/043-model-profiles-rename.md)). Historical ADRs keep their original names and prose — they are records, not living docs. Code, config keys, RPCs, and files use the `model_profiles` / `ModelProfiles` nomenclature.

## Purpose

Model Profiles are the tuning mechanism for running the Conductor against a local or mid-size (roughly 10–35B-parameter) LLM. A **profile** is a named set of 26 variant knobs across five sections — tool-set narrowing (`essential_tools`), system-prompt Lite swap (`system_prompt`), sampling override (`sampling`), loop hardening (`loop_hardening`), and context-management overrides (`context`). Exactly two durable choices live in `config.yaml`: the MANUAL-ONLY master toggle (`model_profiles.enabled`, no auto-detection — normally flipped from the settings UI via `SetModelProfilesEnabled`, which persists it here) and the active profile id (`model_profiles.active_profile`). The knob values themselves come from a **catalog** — six read-only **predefined** profiles compiled into the app plus operator-authored **custom** profiles persisted to `~/.c0wrk/model-profiles.yaml` — resolved at load into the effective runtime configuration. See [ADR-041](../decisions/041-slm-profiles.md).

## Key Files

- `backend/config/model_profiles.go` — `ModelProfile` (`{id, name, kind, config}`), `ModelProfileKind` (`predefined` | `custom`), `ModelProfileConfig` (the 26 knobs, no master toggle), the constructor-validator `NewModelProfile`, pure value validation `ValidateModelProfileConfig`, `ValidateModelProfilesUnique`, `PredefinedModelProfiles` / `FindPredefinedModelProfile`, `ModelProfilesGenericProfileID = "generic"`
- `backend/config/model_profiles_store.go` — the custom-profile store over `~/.c0wrk/model-profiles.yaml` (format version 1): `LoadCustomModelProfiles` (fail-soft), `SaveCustomModelProfiles` (fail-closed, atomic rewrite), `CreateCustomModelProfile` (slug-id generation with dedup), `DeleteCustomModelProfile`
- `backend/config/paths.go` — `ModelProfilesPath(agentDir)` → `<agentDir>/model-profiles.yaml` (the only path constructor for the store)
- `backend/config/config.go` — `ModelProfilesPersistConfig` (the two persisted `model_profiles:` fields), the profile-shaped `EssentialToolsConfig` (its `wait_tools` is a `*bool` whose nil means true — the YAML zero-value trap: a plain bool would strip the wait tools from every profile that never spelled the key), runtime `ModelProfilesConfig` + sub-configs (`ModelProfilesEssentialToolsConfig` — the resolved shape `EssentialToolsConfig.Runtime()` projects onto, with `WaitTools bool` — `SystemPromptConfig`, `ModelProfilesSamplingConfig`, `LoopHardeningConfig`, `ModelProfilesContextConfig`), the resolver `ResolveModelProfilesConfig`, `LoadModelProfilesCatalog` (predefined ∪ custom), `FindModelProfile`
- `backend/config/defaults.go` — `defaultModelProfilesAlwaysPresent` (the 17-tool default pin list shared by every predefined profile); `ApplyDefaults` seeds `model_profiles.active_profile = "generic"` (the 26 knobs are no longer seeded here — their defaults live in the predefined catalog)
- `backend/configadapter.go` — `ToBuilderConfig(cfg, modelProfilesCatalog)` (core never imports `backend/config`), `effectiveModelProfilesConfig` (resolves the persisted `model_profiles:` section against the catalog — no experimental gate), `activeModelProfile` (identity for metrics, generic fallback)
- `core/builderconfig.go` — `BuilderModelProfilesConfig` + sub-structs (the core-layer mirror)
- `core/builder.go` — `applyModelProfilesPresets` (seeds the builder-level reasoning-effort default from the profile's explicit value), `applyLoopHardening` (overrides circuit-breaker thresholds), `applyContextManagement` (overrides compaction/pruning/reserve on the executor config), `resolveSamplingFunc` (overrides router sampling)
- `core/modelprofiles/tools_filter.go` — pure, deterministic `SelectTools` (with turn-scoped `extraGuaranteed` names) + `ProtectedToolNames` (static tool-set assembly) + `WaitToolNames` / `IsWaitTool` / `StripWaitTools` (the single source of the three wait-tool names and the master-gated strip; `core.ToolWait*` mirror them under a guard test)
- `core/modelprofiles/tool_groups.go` — `ToolGroupCatalog`: the static workflow clusters (plan / subagents) the always-present picker offers atomically
- `core/orchestrator.go` — `ModelProfiles ModelProfilesSettings` mirror on `OrchestratorConfig`; `applyModelProfilesToolFilter` (the Conductor call sites in `HandleMessage` and `Resume`, plus the E2S branch: master off → the input slice itself; master on → narrowing when the variant is on — carrying the three wait tools as guaranteed names while `essential_tools.wait_tools` is on, because the knob alone governs them — THEN the wait-tools strip when `essential_tools.wait_tools` is false — last, so it overrides an always_present pin) + `applyModelProfilesWaitStrip` (the narrowing-independent strip alone, applied at both goal-loop entries) + `WithAdvertisedTools` / `waitToolsAdvertised` (`context_wrapper.go`; the advertised tool names the system prompt's Waiting guidance renders from) + `modelProfilesAgentGuaranteedTools` (turn-scoped delegation-lifecycle guarantee: `delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, `read_step_output`) + `modelProfilesEssentialToolsEnabled` (the goal-block predicate: master toggle AND essential-tools variant)
- `core/orchestrator_handle.go` — `prepareRequestContext` carries the SystemPrompt sub-toggle flags into context (`withModelProfilesPromptProfile`)
- `core/systemprompt.go` — `buildSystemPromptWith` swaps the core directive for its Lite counterpart and appends the scaffold / few-shot blocks under the context flags (`modelProfilesPromptProfileFromCtx`); `systemPromptSpec.allowLiteVariants` / `liteCoreDirective` + `buildSpecializedSystemPromptWithLite` extend the same swap to the goal derivation and verification agents (subagent-profile specialized runs never opt in)
- `core/prompts/orchestrator_lite.md` — compact core directive (the Lite swap)
- `core/prompts/orchestrator_lite_scaffold.md` — three-step reasoning scaffold
- `core/prompts/orchestrator_lite_fewshot.md` — curated worked-example ReAct cycles
- `core/prompts/goal_derivation_lite.md` — compact Lite counterpart of the goal derivation directive (no placeholders; selected in `deriveGoal` via `buildSpecializedSystemPromptWithLite(..., prompts.GoalDerivation, prompts.GoalDerivationLite)`)
- `core/prompts/goal_verification_lite.md` / `goal_rederivation_lite.md` — compact Lite counterparts of the verification / re-derivation directives (the same `GoalVerificationSubstitute` placeholder set, selected by `GoalVerificationLiteDirectiveByMode`)
- `core/orchestrator_goal.go` — `ErrGoalBlockedByModelProfiles`, the sentinel returned for a fresh goal (via `HandleMessage`'s goal branch, in `core/orchestrator.go`) or a resumed goal (at `resumeGoalLoop` entry) while the Model Profiles essential-tools narrowing is active (defense-in-depth behind the frontend rejection); `deriveGoal` / `defaultGoalVerifier` render the Lite goal directives via `buildSpecializedSystemPromptWithLite`
- `backend/frontend_api_config.go` — the Model Profiles RPC surface (`GetModelProfiles` / `CreateModelProfile` / `UpdateModelProfile` / `DeleteModelProfile` / `SelectModelProfile` plus the master-toggle `SetModelProfilesEnabled`) + the suggestion matcher (`normalizeModelProfilesModelToken` / `suggestModelProfileID` plus the `modelProfilesSuggestAliasIDs` identity table — the embedded `Bonsai 2 27B` → `bonsai.2-27b` alias) + `modelProfilesGoalBlocked()` (the effective `Enabled && EssentialTools.Enabled` gate) + the picker rule: `GetModelProfiles.builtin_tools` — and the clusters restricted to it — never include the three wait tools (`builtinToolInfos` excludes them like the MCP and goal-mode-only tools; the `wait_tools` knob alone governs them, so a pin would be an inert control in every state, pinned end to end through the `modelProfilesPickerDescriptors` test seam) + the `ConfigResponse.model_profiles` block (`ModelProfilesSettingsResponse`: the cached effective toggles plus the non-consuming identity half — the fresh verbatim `active_profile` / `suggested_profile_id` reads, and `resolved_profile_id`, the catalog-resolved active id, served from the same cache as the toggles)
- `backend/frontend_api_session.go` — `SendMessage` / `ResumeTask` / `ResumeSession` refuse a goal (explicit flag OR a `/goal`/`/goal:N` prefix) and a paused-goal resume while `modelProfilesGoalBlocked()`; `goalResumeBlockedByModelProfiles` reads the session's unfinished task + goal state to decide
- `backend/session/agent_metrics.go`, `backend/session/manager.go`, `backend/session/emitter.go` — `SetModelProfile` threads the active profile's identity into every session's `agent_metrics` payload
- `frontend/src/components/settings/ModelProfilesSettings.tsx` / `ModelProfileSelector.tsx` / `ModelProfileDialog.tsx` / `ModelProfilesControls.tsx` (the `Toggle` and `TagList` leaves) / `ModelProfilesSections.tsx` / `ModelProfilesContextSection.tsx` / `NumberField.tsx` (the shared numeric primitive, also used by the embedded model's tuning counts; it commits on blur OR Enter, only after an edit, and treats an emptied draft as "no value" rather than `0`, so a blurred-through or cleared field never persists a threshold nobody typed. The two gestures differ in exactly one respect: the Enter path KEEPS the focus flag set, because `type="number"` outside a `<form>` gives Enter no default action, so the DOM node never blurs and a cleared flag would disagree with it. Both consume the dirty flag and re-seed the draft from the commit's own outcome, which is what makes one gesture persist once and a following bare `focusout` a no-op. Its `integer` prop is set at all ten of this editor's whole-number fields — the five context-management counts and the five loop-hardening thresholds — so a typed decimal reverts locally instead of round-tripping to a raw Go `json: cannot unmarshal …` error in the surface's error line) — settings UI (the `model_profiles.enabled` master toggle + profile block + values editor; `ModelProfilesSections.tsx`'s Essential Tools section renders the **Wait tools** `Toggle` OUTSIDE the narrowing `enabled` conditional — the knob is master-gated, so it is editable with narrowing off too — disabled for predefined profiles like every other value control)
- `frontend/src/lib/modelProfilesTools.ts` — `essentialToolPickerOptions` (always-present picker universe: clusters + ungrouped tools) plus the display-only markdown formatters `toolDescriptionMarkdown` / `toolGroupTooltipMarkdown`
- `frontend/src/api/config.ts` — typed wrappers for the six Model Profiles RPCs (five profile-scoped + the master toggle)
- `frontend/src/stores/modelProfilesGateStore.ts` + `frontend/src/lib/goalGate.ts` + `frontend/src/hooks/useModelProfilesGate.ts` — shared resolved goal gate plus nullable profile identity (the verbatim `activeProfileId`, its backend-resolved counterpart `resolvedProfileId`, and `suggestedProfileId`), all from `GetConfig` (the `model_profiles` block's identity half; `GetModelProfiles` is deliberately not consulted — it is a consuming read whose one-shot notices belong to Settings); mount fetch and serialized refresh on `backend:ready` / `config:updated`, fail-safe while unloaded
- `frontend/src/components/chat/BonsaiProfileBanner.tsx` — advisory profile mismatch banner above `ChatArea` in `AppLayout`, using the effective model's catalog provider identity and opening Settings → Model Profiles

## Core Types

```go
// What config.yaml persists — exactly two fields (backend/config/config.go).
type ModelProfilesPersistConfig struct {
    Enabled       bool   `yaml:"enabled"`        // manual-only master toggle
    ActiveProfile string `yaml:"active_profile"` // catalog id; ApplyDefaults seeds "generic"
}

// One catalog entry. Kind is predefined (compiled in, read-only) or custom
// (stored in ~/.c0wrk/model-profiles.yaml).
type ModelProfile struct {
    ID     string          `yaml:"id"`     // slug: ^[a-z0-9]+([.-][a-z0-9]+)*$
    Name   string          `yaml:"name"`   // unique display name (≤64 chars for custom)
    Kind   ModelProfileKind  `yaml:"kind"`   // "predefined" | "custom"
    Config ModelProfileConfig `yaml:"config"` // the 26 knobs, NO master toggle
}

// Effective runtime configuration — the resolver's output. The master
// Enabled gates every variant; when false, no variant activates regardless
// of its sub-toggle.
type ModelProfilesConfig struct {
    Enabled        bool
    EssentialTools ModelProfilesEssentialToolsConfig // resolved shape: WaitTools bool (nil → true at resolve)
    SystemPrompt   SystemPromptConfig
    Sampling       ModelProfilesSamplingConfig
    LoopHardening  LoopHardeningConfig
    Context        ModelProfilesContextConfig
}

// Runtime mirror carried to the orchestrator via OrchestratorConfig.
type ModelProfilesSettings struct {
    Enabled        bool
    EssentialTools ModelProfilesEssentialSettings // Enabled, AlwaysPresent, CompactDescriptions, WaitTools
    SystemPrompt   ModelProfilesSystemPromptSettings
    LoopHardening  ModelProfilesLoopHardeningSettings // E2S anti-spin projection
}
```

`ModelProfileConfig` exposes exactly **26 leaf knobs** (essential_tools 4 + system_prompt 3 + sampling 7 + loop_hardening 6 + context 6), guarded by a reflection test; the master `model_profiles.enabled` is deliberately outside the profile so selecting a profile never flips the master toggle.

## Profiles

### Value sources: the catalog

The effective 26 knobs come from the **active profile** in the catalog — never from `config.yaml`:

- **Predefined profiles** (6, compiled into the binary via `PredefinedModelProfiles()`, values from [docs/development/model-profiles-defaults-research.md](../../docs/development/model-profiles-defaults-research.md) incl. the generic addendum, plus the embedded profile's [prefill diagnosis](../../docs/development/embedded-llm-perf-diagnosis.md)). They are **read-only**: `UpdateModelProfile`/`DeleteModelProfile` reject them ("duplicate it to edit"); the UI renders their values disabled and offers **Duplicate**.

  | Slug | Tuning intent |
  | ---- | ------------- |
  | `qwen3.8-27b` | minimal — essential_tools/context variants off (context values still seeded), sampling inherits vendor presets, `reasoning_effort: medium` |
  | `qwen3.6-35b-a3b` | medium — lite+compact on, `presence_penalty: 1.5`, `reasoning_effort: medium` |
  | `gemma-4-26b-a4b-it` | maximal — lite+compact on, explicit `top_p: 0.95` / `top_k: 64`, `reasoning_effort` empty (no-op) |
  | `gemma-4-31b-it` | moderate — compact/lite off, explicit `top_p: 0.95` / `top_k: 64` |
  | `bonsai.2-27b` | embedded prefill/token-cost support — essential-tools narrowing+compact on, Lite prompt on, sampling on with vendor numeric values inherited and `reasoning_effort: medium`, tight context 6/5/80/2/16384 |
  | `generic` (`ModelProfilesGenericProfileID`) | model-agnostic maximum support — sampling inherits, `reasoning_effort: medium`, lite+compact on |

  All six share `always_present` = `defaultModelProfilesAlwaysPresent` (17 tools) and loop-hardening 2/3/3/5/4. The embedded slug's `.` is structural: custom ids are slugs of `[a-z0-9]` joined by `-` alone (`generateCustomModelProfileID` collapses every non-alphanumeric run to a dash), so a predefined id containing a dot can never be claimed by a custom profile — the same property the dotted `qwen3.8-27b` / `qwen3.6-35b-a3b` slugs carry. A pre-bonsai custom "Bonsai 2 27B" profile (id `bonsai-2-27b`) therefore keeps loading and stays the resolved active profile after the catalog gains the embedded preset (`TestPredefinedBonsaiIDCannotCollideWithLegacyCustom`). A stored `model_profiles.active_profile: bonsai-2-27b` that no custom profile owns (it was selected against the dashed spelling the intermediate development builds briefly compiled in) resolves through `legacyPredefinedModelProfileAliases` to `bonsai.2-27b` with one remap warning instead of dangling — the alias is consulted only after a direct catalog lookup fails, so it can never hijack a custom id (`FindModelProfileResolvingLegacy`, `TestResolveModelProfilesConfig_RetiredPredefinedID`; the metrics-identity path `activeModelProfile` applies the same aliasing).

- **Custom profiles** — operator-authored via the Settings UI, persisted to `~/.c0wrk/model-profiles.yaml` (`ModelProfilesPath`), format `{version: 1, profiles: [{id, name, kind, config}]}`. The file is created lazily on first write; `SaveCustomModelProfiles` validates the whole set (uniqueness vs predefined ∪ custom, value ranges via `NewModelProfile`) and rewrites atomically (tmp + rename). Loading is **fail-soft**: a missing file is pristine `(nil, nil)`; an unreadable/corrupt/foreign-version file yields an empty list + warning; individual invalid entries (out-of-range values, name collisions, non-custom kind) are dropped, each with its own warning. All warnings ride the `configLoadErrors` channel into the UI. The profile **id is a deterministic slug of the name** (lowercase, non-alphanumerics → `-`, `-2`/`-3`… dedup against every existing id), written once and stable across saves — renaming a profile changes only its display name. A custom profile is created only as a **duplicate of a catalog profile** (`CreateModelProfile(baseID, name)`, empty base = `generic`), so every custom profile starts from researched values.

### Resolution and fallback

`LoadModelProfilesCatalog(agentDir)` merges the predefined catalog with the custom store; `ResolveModelProfilesConfig(persist, catalog)` then produces the effective `ModelProfilesConfig`:

- a known id (predefined ∪ custom) → that profile's values (cloned — the catalog is never mutated), with `Enabled` passed through from `model_profiles.enabled`;
- an empty or dangling `model_profiles.active_profile` (e.g. a custom profile deleted by hand) → **soft fallback to `generic`** plus exactly one warning — the run never breaks. The settings UI mirrors the same semantics: a dangling active id renders the effective `generic` values read-only behind an "active profile not found" banner.

Model Profiles graduated out of the experimental gate ([ADR-044](../decisions/044-model-profiles-out-of-experimental.md)): the master `model_profiles.enabled` toggle is the ONLY switch, and it is carried through the `ToBuilderConfig` boundary verbatim, so the effective profile is exactly what the operator persisted. The feature is not touched by `experimental.enabled` (which now gates the E2S execution mode, the embedded local model's frontend surfaces, and the Settings → General Session Statistics block), and the Model Profiles settings tab is always visible. The master toggle is managed from the Model Profiles settings UI via the `SetModelProfilesEnabled` RPC (persisted to `config.yaml`, applied through `applyModelProfilesChange`).

### Active-profile lifecycle

- `SelectModelProfile(id)` — makes a catalog profile active; persisted to `model_profiles.active_profile` (in-memory rollback on a failed write); no-op when already active.
- `UpdateModelProfile(id, {name?, config?})` — custom only; partial update (nil fields keep stored values); validated before any write, so an invalid payload produces no partial store write.
- `DeleteModelProfile(id)` — custom only; deleting the **active** profile first persists `model_profiles.active_profile = "generic"` and reports the switch as a one-shot notice on the next `GetModelProfiles`.
- `SetModelProfilesEnabled(enabled)` — flips the master `model_profiles.enabled` toggle, persisted to `config.yaml` (in-memory rollback on a failed write). Both enabling and disabling are always allowed (the toggle is the feature's only switch — Model Profiles is not gated by `experimental.enabled`); a set matching the stored value is a no-op.
- Every mutation (profile CRUD and `SetModelProfilesEnabled`) funnels through `applyModelProfilesChange()`: `config:updated` emit + router rebuild + `SetModelProfile`, so a change takes effect for new sessions without an app restart.

### Suggested profile

`GetModelProfiles` returns `suggested_profile_id` (`*string`, null when nothing matches): the **default model's** id is normalized (lowercase → last `/`-segment → strip `:`-decorations like `:free` → strip `-instruct`/`-it`/`-latest`/`-free` suffixes → drop non-alphanumerics) and matched by containment against each predefined slug (the slug is a SUBSTRING OF the normalized id, so a decorated id like `qwen3.8-27b-instruct-2507` still matches `qwen3.8-27b`); the longest matching slug wins; `generic` is never suggested. The suggestion is a **hint only** — the UI shows an Apply/Hide banner when the suggestion differs from the active profile, and nothing is ever auto-applied.

**Explicit aliases.** `modelProfilesSuggestAliasIDs` maps normalized shipping names to predefined slugs by **identity** before containment. Its backend-owned embedded entry maps `Bonsai 2 27B` (including `embedded/Bonsai 2 27B`) → `bonsai.2-27b`. The shipping name and dedicated slug both normalize to `bonsai227b`, so containment also matches today; the identity table remains the rename-safe derivation keyed by `normalizeModelProfilesModelToken(config.EmbeddedLLMModelName)`. An exact alias outranks containment and is validated against the predefined catalog on every call: a missing or `generic` target yields no suggestion. Aliases remain advisory and leave persisted choices untouched. [ADR-066](../decisions/066-embedded-llm-runtime.md) D8 records the original Qwen-profile target; the dedicated Bonsai profile retains its hint-only invariant.

### Embedded profile advisory banner

`BonsaiProfileBanner` renders a single truncated warning-token line directly above `ChatArea` when the master toggle is enabled, the gate store's `resolvedProfileId` (the backend-resolved active id, NOT the verbatim stored one — a legacy dashed id that already resolves to the preset must not re-trigger the advisory) is known and differs from `bonsai.2-27b`, and the effective model (`selectedModel ?? defaultModel`, resolved through the model catalog) is provider `embedded` / name `Bonsai 2 27B`. A same-named model from another provider does not qualify, and a per-message model override takes precedence over the default-model suggestion. Clicking opens Settings → Model Profiles; it leaves both the selected profile and the master toggle unchanged. The line names the dedicated preset's **existence** rather than claiming the model "works best" with it — the Bonsai preset currently shares every value with `generic`, so a superiority claim would recommend a no-op switch, and the existence wording stays truthful if the two catalogs ever diverge. The banner reads the shared gate store's profile identity, not settings-local state or `suggestedProfileId`.

### Metrics

Every session's `agent_metrics` payload carries the `model_profiles` block with the master toggle, the active variant list, and — new — the active profile's identity: `profile` (the **id slug**, the same key `model_profiles.active_profile` / `active_id` use, not the display name, so renaming never fragments metric series) and `profile_kind` (`predefined` | `custom`). Both are annotated **even when the master toggle is off** (the active profile is a fact independent of variant activation) and are `omitempty` on the wire, so payloads from sessions without a profile stay byte-for-byte legacy-compatible. See [../contracts/event-catalog.md](../contracts/event-catalog.md) (`agent_metrics`).

## Variants

The master `model_profiles.enabled` toggle gates all profile behavior: when it is off, behavior is identical to the un-profiled baseline. With the master on, each variant uses its own sub-toggle in the active profile. The system-prompt variant has no separate `Enabled` field and uses `lite` (with `few_shot`/`reasoning_scaffold` gated by Lite). The `essential_tools.wait_tools` switch applies independently of `essential_tools.enabled`, which gates only tool-set narrowing.

### Essential Tools (narrowing)

Narrows the Conductor's advertised tool set once per task (before the ReAct loop, in `HandleMessage` and on the `Resume` path — a resumed run sees the same narrowed, wait-stripped surface its first run saw; the turn-scoped `/agent` guarantee is not re-applied on resume, mentions are per message — so a paused task that had launched async delegations under `/agent` resumes without the lifecycle tools; the pending-step substitution is the compensation — the relaunched delegations' results arrive as the substituted tool result of the checkpoint's pending step, never as a system note ([ADR-158](../decisions/158-pause-resume-continuity-execution-tree.md) §1) — and a fresh `/agent` mention re-guarantees them) to reduce per-prompt JSON-schema/token overhead. Selection is purely static — there is no router matching, no quantitative budget, and no domain-specific allow-list; the profile's selection IS the narrowing. `modelprofiles.SelectTools` unions four sources:

1. **always-present tools** — the profile's pinned list (`essential_tools.always_present`).
2. **protected ReAct-mandatory tools** — the loop's own minimum, never dropped in any session regardless of the profile's pins: `finish` (completion channel), `store_fact` / `search_facts` (fact memory), `ask_user` (human-interaction channel), `update_checklist` (step checklist), and the read/recovery tools — `read_attachment` (read a user-attached file), `read_skill_resource` (read an activated skill's resource), and `tool_result_read` (page through a truncated tool result).
3. **every MCP-sourced tool** — user-installed, always included whole (a server's tools are never partially dropped).
4. **guaranteed names** — the turn-scoped extras (e.g. `delegate` when the task's directives require it, see below) plus, while `essential_tools.wait_tools` is on, the three wait tools: the knob alone governs them (see **Wait tools**), so the narrowing carries them like a pin rather than dropping them — the small-model profiles the narrowing targets are exactly the ones that would otherwise fall back to shell sleeps, which is the behaviour [ADR-136](../decisions/136-wait-tools.md) exists to replace. Name matching is registry-order, first-wins: an MCP descriptor that shadows a guaranteed builtin name satisfies the guarantee in its place — the same MCP precedence `SelectTools` has always had.

The assigned set is exactly this union — nothing more, nothing less — emitted in registry order. Every tool in it is guaranteed and never trimmed: the pins are explicit choices, MCP tools are user-installed integrations, and the protected set carries the completion channel and the read/recovery tools the loop needs; dropping any of it would silently break a pinned workflow, a user-installed MCP server, or the conductor loop's ability to terminate — or leave a narrowed session unable to read an attachment it accepted, open a skill it activated, or page back a result the transport truncated. The protected set is guaranteed in every session because the ReAct loop cannot function normally without it, so an active profile must never remove it. There is no slot budget and no over-budget concept (the 10–20-tool selection-accuracy safe zone from `docs/development/model-profiles-defaults-research.md` remains operator-side guidance, not an enforced guard).

**Turn-scoped delegate guarantee.** When the task context carries requested subagents — an explicit `/agent` mention, surfaced to the model as the `## Requested Subagents` directive that mandates delegation via `delegate(agent: ...)` — the orchestrator passes the whole delegation lifecycle into `modelprofiles.SelectTools` as the turn-scoped `extraGuaranteed` set (`modelProfilesAgentGuaranteedTools` in `core/orchestrator.go`): `delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all` and `read_step_output` — the launch tool plus every tool its own result and the c0wrk Conductor finish guard name, so the `## Requested Subagents` directive and the `delegate` result never reference a tool the narrowed model cannot call (the `read_step_output` fallback is what the guard names when the waits are stripped). The names join the set for that task alone, and unknown names are silently ignored. This closes the cross-feature gap where an active `/agent` mention could meet a narrowed tool set that lacks the `delegate` tool the directive requires.

**Compact descriptions.** With `compact_descriptions` on, every known builtin's full rubric description (purpose/when-to-use/inputs/outputs/example/anti-example, 480-1100 chars) is replaced by a one-line compact variant; unknown tools (e.g. MCP) keep their original descriptions.

**Wait tools.** `essential_tools.wait_tools` (default **true**) decides whether the three waiting tools — `wait` (fixed pause), `wait_for_one` and `wait_for_all` (delegation-settle waits, [ADR-136](../decisions/136-wait-tools.md)) — stay in the advertised tool set. On the profile the knob is a `*bool` because of the YAML zero-value trap: an absent key must read as true, so every pre-existing custom store keeps the tools, and only an explicit `wait_tools: false` disables them (the RPC update path is different: its DTO field is a plain bool, so an absent JSON key decodes as `false` — the write path REQUIRES the key, which the shipped frontend types and guards always send; `NewModelProfile` normalizes a nil from an older store to an explicit pointer, so a duplicate never round-trips as `wait_tools: null`) (`ResolveModelProfilesConfig` collapses nil → true into the runtime `WaitTools bool`). Unlike the narrowing it is gated by the **master toggle alone**, and it alone decides the tools' presence: with `model_profiles.enabled` on, `wait_tools: false` removes the three tools whether the tool-subset narrowing is on or off — a model that never waits on async work saves three schemas while the rest of the registry stays untouched — and `wait_tools: true` keeps them through the narrowing **whether or not they are pinned**: the filter hands the three names to `SelectTools` as guaranteed names alongside the pins, so the narrowed set always carries `wait`, `wait_for_one` and `wait_for_all` (five of the six predefined profiles narrow the tool set; dropping `wait` there is exactly the shell-sleep fallback the tools exist to replace). The strip runs in `applyModelProfilesToolFilter` AFTER `SelectTools`, so it **overrides an `always_present` pin** and the turn-scoped guarantees alike — an explicit disable is never resurrected by a stale pin — and both directions apply on the E2S branch too (the same filter). Goal mode is never narrowed (goal-loop tooling must stay intact), but the strip is narrowing-independent by design and applies at both goal-loop entries (`runGoalLoopRouted` and `resumeGoalLoop`, via `applyModelProfilesWaitStrip`) — so a goal turn, and the verifier toolsets derived from its list, honour the knob exactly like the Conductor. With the master toggle off the knob is inert (the filter returns the input slice untouched). `modelprofiles.WaitToolNames()` is the single source of the three names (`core.ToolWait*` mirror it under a guard test); MCP-sourced tools are never stripped, even one named `wait`. **Picker rule:** the RPC always serializes the resolved `wait_tools`, and the picker NEVER offers the three tools — `GetModelProfiles.builtin_tools` omits them and the Subagents cluster loses `wait_for_one`/`wait_for_all` in every master/knob/narrowing state, because a pin would be an inert control in every state: kept regardless when the knob is on, stripped regardless when it is off (`builtinToolInfos`, pinned end to end through the `modelProfilesPickerDescriptors` test seam; a legacy profile that still pins one keeps loading — the duplicate decides nothing). The Settings **Wait tools** toggle therefore sits outside the narrowing conditional (editable with narrowing off, disabled for predefined profiles) and is the ONLY control over the three tools.

**Prompt rule.** The Conductor and E2S system prompts render their Waiting guidance from the ADVERTISED set, never statically: each embedded prompt carries one placeholder line (`{waiting_section}` in `OrchestratorSystem`, `{waiting_directive}` in `OrchestratorSystemLite`, `{waiting_bullet}` in both E2S prompts) that `prompts.SubstituteWaitingDirective` resolves to the sentence naming exactly the wait tools the run can call — `wait(seconds)`, the two settle waits, or both — and removes (with its line) when it can call none. The advertised set is threaded from the executor's exact tool list (`WithAdvertisedTools`, set in `RunConductor` and in `buildSubAgentTask` from the child's own toolset — unioned with the re-added delegation lifecycle on the redelegating path; cleared in `subagentCtx` only as defense-in-depth and immediately re-set by `buildSubAgentTask`); the E2S builder reads its filtered catalog. A prompt line telling the model to call a tool the narrowing or the knob removed is an unknown-tool invalid call (and a shell-sleep fallback) waiting to happen.

**Always-present picker (settings UI).** The operator edits `always_present` through a chip list whose add control is a **combobox**, not a free-text field. The combobox offers two kinds of entry, each with a **markdown** hover tooltip: a **workflow cluster** (see below), which pins all of its still-selectable members at once so a workflow is never added only in part, and whose tooltip carries the cluster description plus a bulleted list of its full member set; and an **individual built-in tool**, whose tooltip is that tool's registry description. The plain rubric text is reformatted for display into heading-free, bold-labelled paragraphs (`toolDescriptionMarkdown`), and a cluster tooltip is its description paragraph plus a bold `**Tools:**` bullet list (`toolGroupTooltipMarkdown`) — both in `frontend/src/lib/modelProfilesTools.ts` and rendered through the shared `Markdown` component with the compact `.prose-tooltip` spacing. This conversion is **display-only**: the underlying tool descriptions the model sees are untouched. Both classes exclude what is already allowed explicitly (`always_present`) or implicitly (the protected set, plus every MCP tool, every goal-mode-only tool and the three knob-governed wait tools). The universe arrives read-only in the RPC payload: `GetModelProfiles` returns top-level `builtin_tools` (every registered built-in that is neither MCP-sourced, goal-mode-only nor one of the three wait tools — see **Wait tools** above; with its description, sorted; it still carries the always-protected tools, which the picker subtracts as already-allowed) and `tool_groups` (the workflow clusters, each with title, description and member list, restricted to that universe — so the Subagents cluster never carries `wait_for_one`/`wait_for_all`); the frontend derives the entries itself (`essentialToolPickerOptions` in `frontend/src/lib/modelProfilesTools.ts`) so a pick re-filters without a refetch. The reserved system/orchestration group is included — its tools are narrowable, so pinning e.g. `delegate` is meaningful — while MCP tools never appear (the selection always keeps them whole). Protected tools render as locked chips and are never offered; when no entry remains the picker shows an "already included" note.

**Workflow clusters.** `core/modelprofiles` `ToolGroupCatalog` (`tool_groups.go`) defines the ordered clusters whose tools are useless in isolation: **Planning & steps** (`declare_plan`, `execute_plan`, `declare_step_complete`, `update_checklist`) and **Subagents & reflection** (`delegate`, `cancel_delegation`, `wait_for_one`, `wait_for_all`, `read_step_output`, `list_step_outputs`, `read_final_result`, `reflect` — the two delegation-settle waits sit right after `cancel_delegation` so a pinned cluster can both launch and await async work, ADR-136). The catalog is static data; the RPC restricts each cluster to the picker universe and drops a cluster with no surviving member, so the picker never advertises a tool the registry lacks. Goal-mode tools (`propose_goal`, `declare_verification`) deliberately have no cluster and are excluded from the universe altogether: they are stripped from every non-goal run before the selection runs and the selection is not applied in goal mode, so their availability never depends on the profile's selection and offering them would be an inert control. Capability areas whose tools stand alone (files, search, web, memory, shell) stay ungrouped and are offered individually — narrowing a read-only agent to file reads without file writes stays expressible. The plain `wait` tool has no cluster either (it needs no neighbor), but unlike the rest it is knob-governed and therefore never enters the picker universe at all (see **Wait tools**). In the picker each cluster renders as one entry whose markdown tooltip pairs the cluster description with a bulleted list of every member (already-pinned ones included), so the workflow is documented as a whole.

**No chat surfaced events.** The narrowing is a silent, deterministic background step: it emits no `tools_assigned` card and no budget diagnostics into the chat (the former `tools_assigned` event and `small_llm_tool_budget_overflow` diagnostic were removed alongside the `max_tools` budget — see [../decisions/035-remove-small-llm-tool-budget.md](../decisions/035-remove-small-llm-tool-budget.md)).

**Goal mode is refused, not narrowed, while the narrowing is active.** The filter itself runs only on `HandleMessage`'s Conductor path and inside the E2S branch (`runE2SWithState`) — both AFTER the goal-mode early return — so goal mode would otherwise keep the full tool set (the goal-loop tools, including the verifier-required `declare_verification`, would be dropped by `SelectTools`). Rather than let that silent divergence stand, goal mode is **unavailable** whenever the effective profile narrows the tool set — see [Goal-mode gate (`goalBlocked`)](#goal-mode-gate-goalblocked).

### Goal-mode gate (`goalBlocked`)

Goal mode and the essential-tools narrowing are mutually exclusive:

```
goalBlocked = ModelProfiles.Enabled && EssentialTools.Enabled
            (the resolved form of `model_profiles.enabled && essential_tools.enabled`)
```

`ModelProfiles.Enabled` is the **resolved** master toggle (carried through verbatim from `model_profiles.enabled` by `effectiveModelProfilesConfig`; Model Profiles is not gated by the experimental switch) and `EssentialTools.Enabled` is the active profile's essential-tools variant sub-toggle. The two operands are DISTINCT and both must hold: master-on with the variant off leaves the tool set untouched, so goal mode stays available. `goalBlocked` is therefore a property of the RESOLVED configuration (not the raw persisted `model_profiles:` section) and tracks a runtime profile switch — the catalog is re-read, so a `SelectModelProfile` / `SetModelProfilesEnabled` takes effect without a restart.

The narrowing applies only to the non-goal Conductor path and the E2S branch (both run after goal mode's early return), so it never narrows a goal run; if it were applied to a goal run it would hide the goal-loop tooling (`propose_goal`, `declare_verification`) and make the loop unrunnable — which is why goal mode is refused while the narrowing is active. Refusing the request is honest where entering an unrunnable loop is not. Enforcement is defense-in-depth:

- **Frontend (UX, fail-safe).** `modelProfilesGateStore` latches `{enabled, essentialToolsEnabled, loaded}` from `GetConfig` (the `ConfigResponse.model_profiles` block — see [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md)); the goal toggle is disabled with an explanatory reason (`isGoalBlockedByModelProfiles()` in `lib/goalGate.ts`), and any stale `goalEnabled` arming is cleared (`inputModeStore.disarmGoal`). An unloaded ("unknown") gate does NOT block — the backend remains authoritative.
- **Backend session API (authoritative).** `FrontendAPI.SendMessage` refuses a goal request — the explicit flag OR a `/goal`/`/goal:N` prefix on the POST-preprocess text — with a descriptive error BEFORE any side effect (no activity timestamp, no persisted message, no task), and `ResumeTask` / `ResumeSession` refuse resuming a session whose unfinished task carries a non-terminal goal state (`goalResumeBlockedByModelProfiles`).
- **Orchestrator (invariant).** `HandleMessage`'s goal branch and `resumeGoalLoop` entry return `ErrGoalBlockedByModelProfiles` when `modelProfilesEssentialToolsEnabled()`, so a direct caller bypassing the API hits the same wall.

Fail-open by design: a not-yet-loaded config never blocks (the invariant is enforced downstream regardless), and a task-store read failure is treated as "not blocked" (fail-open): the resume is independently re-checked by the session manager (`Manager.ResumeTask`, before any task activation) and `resumeGoalLoop` is the ultimate authority, so a transient read error must not strand a legitimate resume.

### System Prompt Simplification

Shrinks the system prompt injected for a small model. Applied in `buildSystemPromptWith` (gated on the context-carried profile flags from `prepareRequestContext`):

- **Lite** — swaps the verbose `OrchestratorSystem` core directive for the compact `OrchestratorSystemLite` directive. The lite directive drops verbose operational docs (checklist/table mechanics, progress-tracking internals) that a smaller model cannot hold, but keeps compact versions of the behavioral guards that must never be lost: a short **Git Policy** (no state-modifying git commands unless explicitly requested — the behavioral layer above the `execute` group's `user_confirm` policy) and the **Efficiency Hints** micro-hints (truncated-output mechanics via `tool_result_read`, fact-memory discipline — `store_fact` early/often, `search_facts` before a new sub-step — and `[MCP]`-tool priority, plus files-are-deliverables and minimal shell output). The `Edit → Verify Cycle` section appears exactly once in the lite directive and exactly once in the full directive. It carries NO injection-defense content — that section is injected separately and unchanged (strict constraint).
- **ReasoningScaffold** — appends a three-step thought template (goal → tool choice + rationale → exact args). Only honored when Lite is on.
- **FewShot** — appends curated worked-example ReAct cycles (correct tool-call format, tool choice, error recovery, finish). Only honored when Lite is on.

**Prompt-variant parity for goal agents.** A specialized run carries its own core directive instead of `OrchestratorSystem`, so it was previously never swapped at all — which meant the goal derivation and verification passes (the very passes that run *under* an active profile) ignored the profile's `system_prompt` variant entirely. They now opt into the same swap through `buildSpecializedSystemPromptWithLite` (`systemPromptSpec.allowLiteVariants` + `liteCoreDirective`): `deriveGoal` swaps `prompts.GoalDerivation` for `prompts.GoalDerivationLite`, and `defaultGoalVerifier` swaps the mode's verbose directive for its Lite counterpart (`GoalVerificationLite` / `GoalReDerivationLite`, resolved through the SAME `GoalVerificationSubstitute` placeholder set by `GoalVerificationLiteDirectiveByMode`); the `ReasoningScaffold` / `FewShot` blocks are appended per their sub-toggles exactly as on the orchestrator path. Subagent-profile specialized runs (`core/conductor.go`) deliberately do NOT opt in — their `allowLiteVariants` stays false — so a profile's body remains authoritative even under Lite. When Model Profiles is off or `lite` is off, every specialized directive is emitted byte-identically to the un-swapped baseline (the Lite directives are ignored). The shared sections (family overlay, verification mandate, injection defense, workspace, env, AGENTS.md, skills) are appended UNCHANGED in both modes.

### Sampling Overrides

Overrides LLM sampling parameters for more deterministic, lower-effort generation. Applied in `resolveSamplingFunc` at router construction.

**Inherit-by-default semantics:** the per-family vendor preset (`prompt.DefaultSampling`) is always the base for the numeric parameters. Only parameters the profile sets explicitly (non-zero) override the preset; every unset parameter inherits the vendor value — zero means "inherit the vendor preset" end-to-end (profile → resolver → adapter → builder → router).

- **Temperature** — when set (must be > 0), overrides the per-family default. Unset (0) inherits.
- **TopP** — when set (must be in (0, 1]), overrides the per-family default; plumbed to all providers via the router's `SamplingFunc` (fl1nt `llm.ChatRequest.TopP`). Unset (0) inherits.
- **TopK** — when set (must be >= 1), overrides the per-family default; sent only to providers that support it (Anthropic, Google, LM Studio/vLLM-style OpenAI-compatible endpoints). Unset (0) inherits.
- **RepetitionPenalty** — when set (must be in [1, 2]), overrides the per-family default; sent only to OpenAI-compatible endpoints with a custom base URL (LM Studio/vLLM; strict api.openai.com rejects unknown fields). Unset (0) inherits. The Qwen card keeps this at the vendor 1.0 and prescribes `presence_penalty` as the sanctioned anti-repetition lever instead.
- **PresencePenalty** — when set (must be in [0, 2]), overrides the per-family default. Part of the official OpenAI Chat Completions schema (unlike `repetition_penalty`/`top_k`), so it is sent to every endpoint served over that wire when set, including strict api.openai.com. The OpenAI Responses wire (`gpt-5`/`gpt-6`/Codex models and any `protocol: responses` override) serializes temperature and top_p only, and the Anthropic and Google providers do not serialize it. Qwen card: 0–2, instruct-mode default 1.5; higher values increase language mixing. Unset (0) inherits — no family preset sets it, so the field is simply not sent.
- **ReasoningEffort** — profile-set only: `applyModelProfilesPresets` seeds the builder-level default when the variant is on and the value is non-empty; an empty value inherits the model default (there is no global seeding — the predefined profiles that want `medium` carry it explicitly, per `docs/development/model-profiles-defaults-research.md` R3: the qwen vendor default `xhigh` measured 22,276 reasoning tokens / 21 min on a trivial SVG vs 3,715 tokens / 137 s with thinking off, while `medium` is the model's native pre-training regime and cuts thinking-token spend 60–90%). Per-request overrides (`HandleOptions.ReasoningEffort`) still take precedence; the vendor default remains reachable by leaving the value empty or disabling the variant.

Range validation lives in `config.ValidateModelProfileConfig` (mirrored by the constructor `NewModelProfile`) and runs at every write boundary — custom-store load, `CreateModelProfile`/`UpdateModelProfile`, and catalog construction — regardless of the toggles, so an out-of-range value cannot go live the moment a variant is switched on. Allowed efforts: `off` | `low` | `medium` (empty inherits the model default).

### Loop Hardening

Tightens the executor's circuit-breaker `CircuitBreakerConfig` (applied in `applyLoopHardening` at builder construction; inert when the master or variant toggle is off):

- `repeat_nudge_threshold`
- `parse_error_abort_threshold`
- `fruitless_nudge_threshold`
- `fruitless_abort_threshold`
- `same_tool_repeat_nudge_threshold`

These are tighter than, or equal to, the baseline `executor.circuitBreaker` values. Four are strictly tighter; `parse_error_abort_threshold` matches the baseline (`3`), since small models do not parse-fail more often than the baseline abort point intends.

### Context Management

Aggressive context management for small context windows. Applied in `applyContextManagement` — a pure helper invoked at every place an executor config is materialized (`Build`, `buildRouter`, `buildContextFactory`), so the overrides hold for the orchestrator executor, the router fallback executor, and the subagent context factory alike. When the master or variant toggle is off it returns the executor config byte-for-byte unchanged; when on, each knob is overridden independently (a zero value keeps the baseline for that knob):

- `compaction.keep_last` → `ExecutorConfig.Compaction.SlidingWindow.KeepLast` — messages kept verbatim at the conversation tail (generic default 6 vs the general 10).
- `compaction.block_size` → `Compaction.Summarization.BlockSize` — batch size for pruning per compaction round (generic default 5 vs the general 7).
- `compaction.trigger_percent` → `Compaction.Thresholds.PredictivePercent` — percentage of the context window at which compaction triggers (generic default 80 vs the general 85).
- `tool_output_keep_last_n` → `ToolOutputPruning.KeepLastN` — only the N most recent tool outputs are kept verbatim (generic default 2 vs the general 3); stricter than the conversation-wide compaction.
- `output_token_reserve` → `OutputTokenReserve` — overrides the global `executor.output_token_reserve` while the variant is on. The value reaches the router as `llm.RouterConfig.OutputTokenReserve`, where it is consulted only as the output reserve in pre-submission context-window validation (`validateContextWindow`) for models whose resolved metadata carries no `OutputLimit`; the registry resolves every model to a non-zero `OutputLimit` (built-in catalog, probe cache, or the 32768 static fallback), so the fallback tier is effectively unreachable. The knob does not change the per-request MaxTokens generation ceiling: that ceiling is the model's resolved `ModelMetadata.OutputLimit` — per-model `llm.models.<model>.output_limit` > per-provider `llm.<provider>.output_token_reserve` > catalog/probe tiers (see [llm-providers.md](llm-providers.md)). For a thinking-capable small model whose catalog output limit truncates reasoning + answer (thinking tokens are spent first, measured ~3.7K–22.3K per turn), raise `llm.models.<model>.output_limit` or the per-provider reserve. The generic default (16384, vs the general executor 8192) keeps the fallback tier thinking-aware; the knob exists to override the reserve per-profile without touching the global executor setting.

When the context variant is enabled, `ValidateModelProfileConfig` range-checks the values: `keep_last ≥ 2`, `block_size ≥ 2`, `1 ≤ trigger_percent < 100`, `tool_output_keep_last_n ≥ 1`, `output_token_reserve ≥ 1`.

## Flow

```
config.yaml `model_profiles:` (enabled, active_profile)   ~/.c0wrk/model-profiles.yaml (custom)
        │                                              │
        └───────────────┬──────────────────────────────┘
                        ▼
  config.LoadModelProfilesCatalog(agentDir) = predefined ∪ custom
                        ▼
  config.ResolveModelProfilesConfig(persist, catalog)
    known id → profile values | empty/dangling → generic + 1 warning
                        ▼
backend/configadapter.go: ToBuilderConfig(cfg, catalog)
  (master toggle carried through verbatim; no experimental gate)
  → core.BuilderModelProfilesConfig
                        ▼
core/builder.go: NewOrchestratorBuilder
  ├─ applyModelProfilesPresets       → builder reasoning-effort default
  ├─ buildRouter           → resolveSamplingFunc (sampling override)
  │                        + applyContextManagement (router fallback executor)
  ├─ buildContextFactory   → applyContextManagement (subagent context factory)
  └─ Build                 → applyLoopHardening (circuit-breaker thresholds)
                           + applyContextManagement (orchestrator executor)
                           + OrchestratorConfig.Model Profiles (ModelProfilesSettings)
                        ▼
per-session Orchestrator.HandleMessage (Conductor path; the E2S branch applies the same filter;
Orchestrator.Resume applies it too, before runConductor, so a resumed run sees the same surface):
  ├─ opts.Goal && modelProfilesEssentialToolsEnabled() → ErrGoalBlockedByModelProfiles
  │     (goal refused: goalBlocked = ModelProfiles.Enabled && EssentialTools.Enabled;
  │      FrontendAPI.SendMessage already refused it before any side effect)
  ├─ opts.Goal (allowed) → runGoalLoopRouted / resumeGoalLoop apply applyModelProfilesWaitStrip
  │     (the wait-tools strip ALONE — goal-loop tooling is never narrowed; the verifier
  │      toolsets derive from this same list)
  ├─ applyModelProfilesToolFilter (ONCE) → master off: input untouched; master on:
  │     SelectTools (static union) when narrowing is on, THEN StripWaitTools when
  │     essential_tools.wait_tools is off (overrides pins; silent — no events emitted)
  └─ prepareRequestContext → withModelProfilesPromptProfile (ctx flags)
       → buildSystemPromptWith → Lite swap (goal derivation/verification
         swap too, via buildSpecializedSystemPromptWithLite) + scaffold + few-shot
         + Waiting guidance rendered from the advertised set (WithAdvertisedTools)

backend/session: Manager.SetModelProfile(effective cfg, active profile)
  → every session's agent_metrics payload carries model_profiles.{enabled,
    profile, profile_kind, variants[]}
```

## Invariants

- The master `model_profiles.enabled` toggle (managed from the Model Profiles settings UI via `SetModelProfilesEnabled`, persisted to `config.yaml`) gates every variant; when it is off, behavior is identical to the un-profiled baseline (zero behavior change at every variant's call site).
- Model Profiles is NOT gated by the experimental-features switch (`experimental.enabled`, which gates the E2S execution mode, the embedded local model's frontend surfaces, and the Settings → General Session Statistics block): the master `model_profiles.enabled` toggle is the sole switch, carried through the `ToBuilderConfig` boundary verbatim, and the Model Profiles settings tab is always visible. The two switches are independent in both directions — neither the experimental toggle nor any Model Profiles control alters the other's persisted value.
- Each variant is independently gated by BOTH the master toggle and its own sub-toggle **in the active profile's values** (defense-in-depth) — except `system_prompt`, whose sole profile-side gate is `lite` (it carries no separate `Enabled` field).
- `config.yaml` persists exactly two Model Profiles fields — `model_profiles.enabled` and `model_profiles.active_profile`; the 26 knob values always come from a catalog profile. A legacy inline `small_llm:` section is ignored at load and dropped by the next save (sanctioned reset migration — knob values do not carry over).
- Predefined profiles are read-only everywhere (catalog construction, store save, RPC mutations); a custom profile is always born as a duplicate of a catalog profile.
- An empty or dangling `model_profiles.active_profile` resolves to `generic` with exactly one warning — never an error; the effective run is unaffected.
- Custom-store loading never fails the app: broken entries are dropped with warnings that reach the UI; saving is fail-closed (an invalid set is rejected whole, atomically, without touching the file).
- Profile ids are stable slugs; renaming changes only the display name. The metrics `profile` field carries the id slug, so renames never fragment metric series.
- The essential-tools filter runs exactly once per task on the Conductor path (before the ReAct loop) and once in the E2S branch; goal mode is never narrowed, but it is **REFUSED** while the narrowing is active (`goalBlocked = ModelProfiles.Enabled && EssentialTools.Enabled`), enforced by the session API before any side effect and by `ErrGoalBlockedByModelProfiles` in the orchestrator.
- **The assigned set is exactly always-present ∪ protected ∪ MCP ∪ turn-scoped guarantees, in registry order.** There is no slot budget and no router matching: nothing in the assigned set is ever trimmed, and the filter emits no events.
- **The wait-tools strip is master-gated and pin-overriding.** With the master toggle off, `essential_tools.wait_tools` is inert (the filter returns its input slice untouched); with the master on and the knob off, `wait` / `wait_for_one` / `wait_for_all` are absent from the advertised set — with or without narrowing, regardless of any `always_present` pin or turn-scoped guarantee, on the Conductor (fresh and resumed), goal-loop (both entries) and E2S paths alike — and the prompts' Waiting guidance names only the wait tools the run advertises — while an absent key (`nil`) resolves to true (and is normalized to an explicit pointer by `NewModelProfile`), every predefined profile carries an explicit `true`, and every MCP-sourced tool stays in the set.
- A task whose context carries requested subagents (an explicit `/agent` mention) always has `delegate` in its curated tool set, even though it is neither pinned nor MCP-sourced.
- The lite directive retains the compact Git Policy and the Efficiency Hints micro-hints (truncated-output mechanics, fact-memory discipline, MCP priority); the `Edit → Verify Cycle` section appears exactly once in each of the lite and full directives.
- `finish`, the fact-memory / human-interaction tools, the step checklist (`update_checklist`), and the ReAct read/recovery tools (`read_attachment`, `read_skill_resource`, `tool_result_read`) are always preserved regardless of the always-present list, so a narrowed session is never left unable to complete its loop; every MCP-sourced tool is always kept whole.
- The injection-defense section is never removed or altered by the Lite swap (strict constraint); the lite directive carries no injection-defense content because it is injected separately and unchanged.
- FewShot and ReasoningScaffold are only honored when Lite is active (both are tailored to the lite directive's style).
- Goal derivation and verification specialized runs DO honor the `system_prompt` variant through their own Lite directives (`buildSpecializedSystemPromptWithLite`); subagent-profile specialized runs are never swapped. With Model Profiles off or `lite` off, every specialized directive is byte-identical to the un-swapped baseline.
- Sampling overrides are inherit-by-default: only explicitly set (non-zero) parameters override the vendor preset; unset parameters inherit it. All set parameters (temperature, top_p, top_k, repetition_penalty, presence_penalty) reach the providers that support them through the fl1nt LLM router (per-parameter provider notes above). `reasoning_effort` is profile-set only — empty inherits the model default.
- **Oneshot service calls sit above the profile seed.** The auxiliary one-shot LLM calls — session title, commit message, the prompt optimizer's extract and rewrite steps, the goal-suitability classifier, the follow-up prompt suggestions, and both compaction summarization sites (executor `buildContextFactory` and manual compaction) — do NOT consume the profile `reasoning_effort` seed: their reasoning tier is fixed by the oneshot service policy (`core/oneshot_service.go`; off for title/commit, minimal for the optimizer, goal suggestion, prompt suggestion and compaction) and resolved per call from the router's ACTIVE model through the fl1nt model catalog (`serviceReasoningEffort` → `llm.ReasoningForCall`, catalog-first family detection with a `DetectFamily` fallback, fail-closed to "no field" for unknown models). Precedence for these calls: **oneshot policy > profile `reasoning_effort` seed > family default**. Their temperatures are policy-pinned (0.3 for title/commit/extract, 0.5 for rewrite, 0.2 for goal suggestion, 0.7 for prompt suggestion; compaction stays on the router's deterministic `CallPurposeCompaction` profile), overriding any profile sampling for those calls — the Router strips the field for models that authoritatively cannot take it. The profile seed itself keeps governing the main execution loop (executor, reflector, router). All these calls ride the `fl1nt/oneshot` client's two-nudge retry loop; c0wrk keeps no manual retry loops of its own.
- Context-management overrides are applied identically at every executor-config materialization site (`Build`, `buildRouter`, `buildContextFactory`), so the orchestrator executor, the router fallback, and the subagent context factory never disagree when the variant is on.
- When the master toggle or the `context` variant toggle is off, the executor config is returned byte-for-byte unchanged; every override knob is independent (`> 0` per-field gate), and general compaction/pruning defaults are never modified.
- Every mutating profile RPC validates through `config.NewModelProfile`/`ValidateModelProfileConfig` BEFORE any write, so an invalid payload produces no partial write to the store or config.yaml; `applyModelProfilesChange` rebuilds the LLM router and re-snapshots the session metrics on success, so changes take effect for new sessions without an app restart.
- The suggestion hint never auto-applies: switching profiles is always an explicit user action. This holds for the embedded local model as well — installing it or selecting it as the default model changes NEITHER `model_profiles.enabled` NOR `model_profiles.active_profile`; its `bonsai.2-27b` alias only feeds `suggested_profile_id` ([ADR-066](../decisions/066-embedded-llm-runtime.md) D8).

## Configuration

Only two keys are persisted in `config.yaml` (the authoritative reference is `config.example.yaml`):

| Parameter | Default | Description |
| --------- | ------- | ----------- |
| `model_profiles.enabled` | false | Master toggle. Manual only — no auto-detection; the feature's only switch (Model Profiles is not gated by `experimental.enabled`). Normally flipped from the Settings → Model Profiles master switch via `SetModelProfilesEnabled` (persisted here). |
| `model_profiles.active_profile` | `generic` | Id of the profile whose 26 knob values form the effective runtime configuration. Empty/dangling → soft fallback to `generic` + load warning. |

The 26 knob values live in profile entries (`essential_tools.*`, `system_prompt.*`, `sampling.*`, `loop_hardening.*`, `context.*` inside each profile's `config`) — predefined ones in the compiled catalog, custom ones in `~/.c0wrk/model-profiles.yaml`. Their semantics, ranges, and per-profile defaults are documented in the Variants section above and in [docs/development/model-profiles-defaults-research.md](../../docs/development/model-profiles-defaults-research.md); range validation runs at every write boundary regardless of toggles.

## RPC Surface

The catalog and the master toggle are managed at runtime via the settings UI: `GetModelProfiles` / `CreateModelProfile` / `UpdateModelProfile` / `DeleteModelProfile` / `SelectModelProfile` plus `SetModelProfilesEnabled` (the `model_profiles.enabled` master toggle) — full semantics in [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md).

## Extension Points

- **New variant knob** — add the field to the relevant sub-config of `ModelProfileConfig` (`backend/config/model_profiles.go`) and its mirrors (`ModelProfilesConfig` in `backend/config/config.go`, `BuilderModelProfilesConfig` in `core/builderconfig.go`), copy it in `configadapter.ToBuilderConfig`, apply it in a dedicated `apply*` helper in `core/builder.go` gated on BOTH the master toggle and its variant's sub-toggle, range-check it in `ValidateModelProfileConfig` (this also guards the 26-knob reflection test), and document it in `config.example.yaml`'s model_profiles section comment and the Variants section above. A knob whose default is NOT the Go zero value is a pointer on the profile (nil = default — the `wait_tools` rule) and collapses to a plain bool on the resolved runtime shape (`EssentialToolsConfig.Runtime()`); the RPC DTO (`backend/api_types.go`, always serialized), the frontend types (`frontend/src/types/models.ts`, both value types), the strict guard (`guards.ts` + `guards.test.ts`), the predefined golden values and the Settings section gain the field in the same change.
- **New predefined profile** — add an entry built through `NewModelProfile` in `PredefinedModelProfiles()` (invalid entries panic at catalog construction — the golden test fixes all values), update the suggestion universe if it should be suggestible, and document it in the catalog table above.
- **Suggestion alias for a rebranded model** — an identity alias can map a shipping name to a dedicated profile even when containment already matches (the embedded `Bonsai 2 27B` → `bonsai.2-27b`), or bridge a name with no matching catalog token: add an entry to `modelProfilesSuggestAliasIDs` in `backend/frontend_api_config.go`, keyed by `normalizeModelProfilesModelToken(<model name>)` (so a rename moves the key) and pointing at an existing predefined slug. The alias stays hint-only — no install or model-selection path may flip `model_profiles.enabled` or write `active_profile` because of it.
- **New sampling knob** — extend `ModelProfilesSamplingConfig` and the builder mirror with inherit-by-default semantics (zero = vendor preset), wire it through `resolveSamplingFunc` into the corresponding `fl1nt/llm.ChatRequest` field, and range-check it in `ValidateModelProfileConfig`.
- **New protected tool** — add it to `ProtectedToolNames` in `core/modelprofiles/tools_filter.go`. The protected core grows with it; the locked chips in the settings UI follow automatically (the UI renders `protected_tools` from the RPC payload).

## Related Specs

- [orchestration/README.md](orchestration/README.md) — HandleMessage flow where the essential-tools filter applies
- [orchestration/conductor.md](orchestration/conductor.md) — Conductor system prompt (the Lite swap target)
- [orchestration/router.md](orchestration/router.md) — routing (domain/complexity/skills); router tool matching is NOT used by the narrowing
- [orchestration/executor.md](orchestration/executor.md) — circuit breakers (the loop-hardening target)
- [memory/compaction.md](memory/compaction.md) — compaction semantics (the context-management override target)
- [llm-providers.md](llm-providers.md) — LLM router / sampling (the sampling override target)
- [embedded-llm.md](embedded-llm.md) — the backend-owned local model and its dedicated `bonsai.2-27b` suggestion profile
- [../contracts/desktop-frontend.md](../contracts/desktop-frontend.md) — the model profile RPCs and the `SetModelProfilesEnabled` master toggle
- [../contracts/event-catalog.md](../contracts/event-catalog.md) — `agent_metrics` (`model_profiles.profile` / `model_profiles.profile_kind`)
- [../decisions/022-small-llm-profile.md](../decisions/022-small-llm-profile.md) — the original variant-and-master-toggle design (inline-knob storage; superseded by ADR-041's catalog model)
- [../decisions/035-remove-small-llm-tool-budget.md](../decisions/035-remove-small-llm-tool-budget.md) — removal of the `max_tools` budget, router tool matching, and the tool chat cards
- [../decisions/041-slm-profiles.md](../decisions/041-slm-profiles.md) — the profile-catalog model: predefined/custom profiles, `model-profiles.yaml`, reset migration, Model Profiles nomenclature
- [../decisions/044-model-profiles-out-of-experimental.md](../decisions/044-model-profiles-out-of-experimental.md) — graduation out of the experimental gate: the master `model_profiles.enabled` toggle is the feature's only switch
- [../decisions/066-embedded-llm-runtime.md](../decisions/066-embedded-llm-runtime.md) — D8: the original Qwen-targeted suggestion alias and the continuing "hint, never auto-applied" invariant
- [../../docs/development/model-profiles-defaults-research.md](../../docs/development/model-profiles-defaults-research.md) — external-evidence review behind every profile default; the evidence base for the `medium` reasoning-effort default, the 16384 output-token reserve, `presence_penalty`, and the 10–20-tool selection-accuracy guidance
