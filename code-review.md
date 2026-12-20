# Code review — uncommitted changes in c0wrk and fl1nt

Scope: `git diff HEAD` plus untracked files in both repositories.

- **c0wrk** (`/Users/vkochetkov/Repositories/c0wrk`): 270 files — the ADR-163 embedded-LLM removal (129 deleted, 141 modified) plus 3 untracked files (`backend/config/embedded_llm_migration.go`, `backend/config/embedded_llm_migration_test.go`, `specs/decisions/163-embedded-llm-removed.md`).
- **fl1nt** (`/Users/vkochetkov/Repositories/fl1nt`): 12 files — the `llmbudget.ClassEmbedded` removal and the `Classify(providerName, baseURL, timeoutClass)` → `Classify(baseURL, timeoutClass)` signature change.
- Cross-repo consistency between the two (go.work workspace build and c0wrk's standalone `GOWORK=off` build against the published pin).

Only MUST FIX and SHOULD FIX findings are recorded; CONSIDER-level items are omitted by request. No source file was modified — this document is the only file written.

## Probes run (actual results)

| Probe | Result |
| --- | --- |
| c0wrk `go build ./...` (go.work with local fl1nt) | exit 0 |
| c0wrk `GOWORK=off go build ./...` (published pin `v0.4.8-0.20261219173627-09ebf545d110`) | **FAIL** — `core/builder.go:2316:39: not enough arguments in call to llmbudget.Classify` / `have (string, string)` / `want (string, string, string)` (finding 2) |
| c0wrk `go vet ./...`, `gofmt -l` on every changed Go file, `golangci-lint run ./backend/config/... ./core/` | exit 0 / no files / 0 issues |
| c0wrk `go test -count=1 -skip '^TestStress' ./backend/... ./core/... ./desktop/... ./internal/... .` | exit 0 |
| c0wrk frontend `tsc -b`, `eslint .`, `vitest run` | exit 0 / exit 0 / 545 files, 8588 tests passed, no warnings in the output |
| fl1nt `go vet`, `go test ./llmbudget/... ./llm/...`, `go build ./...` | exit 0 / ok / exit 0 |
| Leftover identifiers `ClassEmbedded`, `EmbeddedProviderName`, `FloorEmbedded`, `CeilingEmbedded`, `Embedded*` paths, `ServiceModelPin`, `serviceLLMGate`, `bonsai` across fl1nt, flowsh and c0wrk (Go, non-ADR) | none outside the migration file's `legacy*` constants |
| `frontend/wailsjs/go/desktop/App.d.ts` methods vs Go definitions; `embedded`/`bonsai` in `frontend/wailsjs` | every bound method has a Go definition; no leftovers |
| Removed Go test functions | 26 removed, all embedded-specific; non-embedded coverage re-pinned by `TestProviderTimeoutClass_ClosedEnum`, `TestPredefinedDottedIDCannotCollideWithCustom`, `TestResolveModelProfilesConfig_UnownedIDSoftFallback`, `TestActiveModelProfile_UnownedStoredIDSoftFallback`, `TestGetModelProfiles_SuggestionIsHintOnly`, `TestGetConfigModelProfilesResolvedIDUnownedStoredIDResolvesGeneric`, `TestDefaultHardDeadline_PinsCumulativeCeilingAndFloor` |
| `internal/testtiming/timing-debt.json` | only entries of deleted test files removed (no new debt hidden); `category_test.go` gains a reverse guard (every name the stress runner requires must exist in the catalog) |

---

## Findings

Severity summary: **1 × MUST FIX** (finding 2), **2 × SHOULD FIX** (findings 1 and 3). Numbering follows review order (migration → standalone build → stale prose), not severity.

### 1. [SHOULD FIX] — The legacy-embedded migration deletes an operator's own `embedded`-named provider on every launch (and drops a hand-written Bonsai override with no evidence)

**Where:** `backend/config/embedded_llm_migration.go:63-64` (`operatorOwned`), `:69-73` (record delete), `:76-80` (override delete), `:120-122` (`looksLikeLegacyEmbeddedProvider`); enabled by `frontend/src/components/settings/LLMSettings.tsx:28` (`embedded` is no longer a reserved name) and `frontend/src/components/settings/useLLMConfigSave.ts:81-83` (every `openai_compatible` entry is now sent back and persisted).

**Root cause:** the migration infers "this record was written by the removed generator" from the record's *shape* — a single model named `Bonsai 2 27B` — and runs that inference on **every** `LoadWithResult` (there is no persisted marker; `config.go:2140`). The generator, however, could never produce a record without the `embedded_llm:` section: the pre-removal `SyncEmbeddedProvider` (HEAD `backend/config/config.go:1353-1395`) *deleted* the `embedded` record whenever `Installed` was false, and `Installed` lived only in that section. So the section's presence is already sufficient evidence; the shape heuristic guards a state the app never wrote and instead misfires on a live, user-authored one.

Two symptoms:

- (a) **Persistent destructive loop.** An operator who follows ADR-163's own local path — a self-hosted Bonsai 2 27B on LM Studio/Ollama — and names the compatible provider `embedded` (now allowed by the UI) with the single model `Bonsai 2 27B` gets that record deleted and `default_model: embedded/Bonsai 2 27B` re-pointed (and `service_models` pins to it dropped) on the next launch, with a warning claiming the record was "backend-owned". Re-creating it through Settings persists it, and the next launch deletes it again. `TestMigrateLegacyEmbeddedLLM_OperatorOwnedEmbeddedProviderUntouched` does not catch this because its fixture uses a different model name.
- (b) **Comment/code mismatch on the override.** The function comment (`:41-47`) says the record *and its override* are residues "only when the removed feature produced them", but `:76-80` deletes `llm.models."Bonsai 2 27B"` unconditionally whenever the early return at `:64` does not fire — i.e. also when neither the section nor any `embedded` record exists. A hand-written `context_window`/`output_limit` override for a self-hosted Bonsai served under any other provider name is lost at the first load and gone from disk at the next save.

**Why it is a problem:** the ADR-163 D4 keeps the Bonsai catalog entries precisely so an operator-run server "sizes and gates an operator's `llm.openai_compatible` provider … exactly as they sized the embedded provider"; the migration as written removes the two things such an operator is most likely to write for it, and `LLMSettings.tsx:23-27` explicitly promises that "a provider of the operator's own under that key is an ordinary compatible provider". Trigger for (a): provider key exactly `embedded`, `models: ["Bonsai 2 27B"]`, no `embedded_llm:` section — a narrow but entirely plausible post-upgrade configuration, and the effect is loss of a persisted provider record on every start.

**Suggested fix:**
a) Make the section the sole provenance signal: drop the record, the `Bonsai 2 27B` override and re-point the pins only when `cfg.LegacyEmbeddedLLM != nil` (or when a record was actually dropped); delete `looksLikeLegacyEmbeddedProvider`. Because the first save omits the section (`LegacyEmbeddedLLM` is nil + `omitempty`), the migration becomes naturally one-shot and an `embedded`-named provider survives whatever its model list.
b) Keep the heuristic but make the migration one-shot with a persisted marker (the ADR-041 reset-migration precedent — e.g. a `migrated.embedded_llm: true` key or a config version), so a re-created provider is never re-evaluated, and tie the bare override drop to "section present or record dropped".
c) Minimum: narrow `:76-80` to fire only when the section was present or the record was dropped, and add the two regression tests — an operator `embedded` provider with `models: ["Bonsai 2 27B"]` (no section) survives with its pins; a hand-written `Bonsai 2 27B` override with no section and no record survives.

### 2. [MUST FIX] — c0wrk does not build standalone against its `go.mod` pin; ADR-163 D4 misstates the landing order

**Where:** `core/builder.go:2316` (`llmbudget.Classify(baseURL, timeoutClass)`), `core/builder_budget_test.go:359`; `go.mod:23` pins `github.com/v0lka/fl1nt v0.4.8-0.20261219173627-09ebf545d110` (= fl1nt commit `09ebf54`, whose `llmbudget/classify.go:74` is still `Classify(providerName, baseURL, timeoutClass string)`); the signature change lives only in fl1nt's uncommitted `llmbudget/classify.go:60`.

**Root cause:** the c0wrk call sites were migrated to the new 2-argument `Classify` in the same working tree, but the pin cannot be bumped until fl1nt is published (ADR-144, decision 2). Until then the standalone build — the gate ADR-144 and CONTRIBUTING require before merge — fails to compile. `specs/decisions/163-embedded-llm-removed.md:29` ("Either landing order is safe for c0wrk") and `:50` ("The landing order is inert for c0wrk - its gate already rejects `timeout_class: embedded`") are true for the *class-parsing* half but not for the *signature* half: the c0wrk tree as it stands has exactly one viable landing order (fl1nt first), and its standalone build is red.

**Why it is a problem:** merging c0wrk without the publish → `make bump` → `GOWORK=off` verification sequence leaves the module unbuildable for anyone not using the gitignored `go.work`, and CI is exactly such a consumer: `.github/workflows/ci.yml` runs `go test -count=1 -v -skip '^TestStress' ./...` (`:96`, `:274`, `:397`) and `make build` (`:112`, `:290`) on the root module alone — the workflow contains no `GOWORK` handling and no fl1nt checkout — so this tree fails every CI leg at compile time before a single test runs (the mid-cycle state ADR-025 `:15` names: "CI — which checks out c0wrk alone — cannot build a mid-cycle push"). `go.mod`/`go.sum` carry no bump (`git diff HEAD --stat -- go.mod go.sum` is empty), and ADR-144 D2 (`:16`) / CONTRIBUTING (`:329`) make the standalone build a release gate, not a tidy-up. That compile break is the MUST FIX half; the ADR-163 D4 text correction bundled into this finding would be SHOULD FIX on its own and drops back to that level once the publish → bump → `GOWORK=off` verification lands in this change.

**Suggested fix:**
a) Land in the ADR-144 order and carry the bump in this c0wrk change: publish fl1nt (commit `09ebf54` + the `ClassEmbedded` removal), run `make bump`, re-run `GOWORK=off go build ./...` and `go test ./core/ -run Budget`, and include the resulting `go.mod`/`go.sum` diff here.
b) If the c0wrk change must be reviewed/merged first, split it: keep `Classify(name, baseURL, timeoutClass)` in c0wrk until the bump lands (the local fl1nt still accepts the old arity only if you keep a temporary 3-arg shim — not recommended; prefer (a)).
c) Amend ADR-163 D4 and the Consequences bullet (`:50`) to state that the standalone build requires the pin bump first and that the "inert landing order" claim covers only `timeout_class: embedded`.

### 3. [SHOULD FIX] — Living spec, UI copy, code comments and contributor docs still describe the removed subsystem

**Where (all verified present in the working tree):**

| Location | What is stale |
| --- | --- |
| `specs/domains/llm-providers.md:15` | "`Class`/`Classify` (the three timeout classes …)" — there are two after the fl1nt change |
| `specs/domains/llm-providers.md:299-303` | Layering diagram `ensure-loaded → budget → pin → dial` and "beneath the ensure-loaded gate — … (ADR-067 D13)", "symmetric with `EnsureLoadedTransport`" — the gate is gone; `core/builder.go` `attachBudgetClient` and `core/builder_budget_test.go:22-25` now say "on TOP of the TLS pin". The spec contradicts the code it specifies. |
| `frontend/src/components/settings/ExperimentalSettings.tsx:59` | **User-visible hint string**: "… the embedded local model's Settings block and model-picker entries … a frontend-only gate, the backend keeps serving the embedded model's RPCs …" — the block, the picker entries and the RPCs no longer exist |
| `frontend/src/components/settings/ExperimentalSettings.tsx:13-21` | Doc comment: the switch gates "the embedded local model's frontend surfaces" (ADR-068, void) |
| `frontend/src/components/settings/ModelProfilesSettings.tsx:50`, `:185`, `:271` | Three comments repeat the same retired gate scope |
| `frontend/src/hooks/useModelProfilesGate.ts:13` | Same retired gate scope |
| `frontend/src/api/answerPresent.ts:10`, `:183` | Failure causes still list "the embedded warm-up" / "an embedded-model warm-up failure" |
| `frontend/src/components/settings/useLLMConfig.ts:62-66` | "Backend-owned generated records (`embedded`) are absent … render no accordion" — they now render an accordion like any compatible provider (`useLLMConfig.ts:272-275`) |
| `frontend/src/components/ToolInstallSplash.tsx:119` | References the deleted `EmbeddedProgressRow` |
| `backend/frontend_api_answer_present.go:67-73`, `:74-76` | Doc comment and inline comment describe the removed readiness gate / "embedded warm-up" (ADR-066 D13) |
| `backend/api_types.go:58-61` | `ExperimentalSettingsResponse` cites ADR-068 (void) for the switch |
| `backend/config/config.go:109` | "See ADR-068" on the modified `Experimental` comment |
| `CONTRIBUTING.md:281` | "master switch for three things: … the embedded local model's FRONTEND surfaces (… ADR-068)" — unmodified file |
| `specs/domains/research.md:188` | Same retired gate scope — unmodified file |

**Root cause:** the removal was driven by identifier grep; prose that names the feature without its identifiers survived in files the change did not touch (CONTRIBUTING.md, research.md, ExperimentalSettings.tsx, ModelProfilesSettings.tsx, useModelProfilesGate.ts, answerPresent.ts, api_types.go) and even in files it did touch (llm-providers.md, frontend_api_answer_present.go, config.go, useLLMConfig.ts).

**Why it is a problem:** the project treats `specs/` as the contract ("specs are law") and `llm-providers.md` now prescribes a transport layering the builder no longer installs; the Settings hint is shown to users and advertises surfaces that cannot appear; the contributor guide documents a gate that no longer exists. Together these defeat the "removed in full" intent of ADR-163 D1 and will mislead the next maintainer reviewing the budget wiring or the experimental gate.

**Suggested fix:**
a) Update each row above to the post-removal truth: two classes; `budget → pin → dial`; the experimental switch gates E2S + web-access sidecar (+ the Session Statistics block, which the comments already name); `GenerateAnswerPresentation` fails only on the config gate or the generation pass; `openai_compatible` records are all editable; cite ADR-163 (or ADR-044) instead of ADR-068 at `api_types.go:60` and `config.go:109`.
b) Add a repository guard so the next removal cannot leave prose behind: a test (the `prompts_test.go` / `zoomViewportInvariant.test.ts` pattern) that fails on `embedded_llm`, `EmbeddedLLM`, `ensure-loaded`, `ADR-066|067|068|073|092|107|111|112` outside `specs/decisions/`, `CHANGELOG.md`, `SECURITY.md`'s revision table and the migration file.
c) At minimum fix the three user/maintainer-facing items first — `llm-providers.md:299-303`, `ExperimentalSettings.tsx:59`, `CONTRIBUTING.md:281` — and batch the comment-only rows into the same commit.

---

## Verified clean (no finding)

- fl1nt change: `Classify`/`ParseClass`/`Floor()`/`Ceiling()` lose the `embedded` branch cleanly; `limits.go` drops the two bounds; `router.go`/`modelregistry.go` change comments only; the example, tests, `docs/llmbudget.md`, `specs/domains/llmbudget.md` and the ADR-004 Historical Note are consistent; no `embedded` class reference remains in any `.go` or `.md` file of fl1nt; flowsh does not consume `llmbudget`.
- c0wrk config migration otherwise: runs after `ApplyDefaults`, before `validate` (`config.go:2128-2140`); `LegacyEmbeddedLLM` is `json:"-"` + `omitempty`, so it never reaches the frontend or the saved file; `LoadWithResult` is the only `yaml.Unmarshal` into `Config`; fallback `firstEnabledCompositeModel` only picks providers with an explicitly configured model list; `timeout_class: embedded` was never persistable (old `ValidTimeoutClass` already rejected it), so no hard-failure regression from the SDK's `ParseClass` change.
- Shutdown ceiling recomputation (`core/shutdown/shutdown.go`): `cumulativeTeardownCeiling = 20 s`, floor 60 s → unchanged effective default; pinned by test.
- `internal/teststress` and `internal/testtiming`: runner package list, `required` names, catalog and docs agree (one `TestStress*` test remains in `./core`).
- Frontend: `tsc`, `eslint`, full `vitest` suite green with no warnings; `ModelCombobox`/`ModelPickerMenu`/`LLMSettings` drops of the embedded exclusion are coherent; wailsjs bindings match the Go surface (pure deletions).
