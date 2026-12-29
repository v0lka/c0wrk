# ADR-070: Git Config Trust Binds to a Semantic Fingerprint (Inert-Drift Tolerance, Filtered Diff, Fail-Closed Migration)

## Status

Accepted — amended on 2026-12-20 (path-free semantic identity: the Amendment
below). Amends [ADR-034](./034-git-trust-opt-out.md); the raw snapshot and
fingerprint remain the byte-level identity of a trust decision, while the
trust *lifecycle* rebinds to the semantic fingerprint defined here

> **Historical scope (2026-12-20):** Decision §1's definition of
> `SemanticFingerprint()` as "the SHA-256 hex digest of `SemanticSnapshot()`"
> is provenance: the fingerprint is now the digest of a PATH-FREE projection of
> the same content, and `SemanticSnapshot()` keeps its `===== kind (path) =====`
> headers for diff attribution only. §4's `SemanticFingerprintFromSnapshot`
> still reconstructs the path-bearing semantic snapshot, and now returns that
> path-free fingerprint beside it. The inert allowlist, the three-path recheck
> and the fail-closed migration posture are unchanged (the Amendment below).

## Context

ADR-034 bound a trust decision to the **raw byte snapshot** of every config
source the scanner read — the SHA-256 of the exact bytes the user reviewed —
and evicted the trust on any byte-level drift. That binding is airtight
against hostile drift, but it made the trust lifecycle brittle against
*legitimate* churn, and two real-world problems surfaced in daily use:

1. **Inert churn false-evicts the trust.** Ordinary git usage rewrites
   `.git/config` in ways that cannot change how c0wrk's git operations
   behave: every `git pull` / `git branch --set-upstream-to` refreshes the
   `[branch "<name>"] remote`/`merge` remote-tracking bookkeeping, and users
   edit `[alias]` freely. Both are harmless for c0wrk — it never invokes git
   through an alias name (its spawn layer always invokes git by subcommand
   with a fixed argv), and branch bookkeeping redirects nothing git reads.
   Under the raw binding, any such change evicted the trust, re-hardened the
   repository, and re-emitted `project:git_config_risk` with a diff of pure
   noise. That is approval fatigue ([ASI09]) by construction: a warning that
   fires on every routine `git pull` trains the user to dismiss warnings
   unread — including the one that eventually carries a real, dangerous
   delta.
2. **The drift diff does not separate signal from formatting.** The eviction
   diff diffed raw snapshots — git-normalized, reordered, whitespace-shifted
   — so when the trust *did* evict, the meaningful delta could drown in
   formatting churn, and the diff of an inert change looked exactly like the
   diff of a planted `core.fsmonitor`.

A related, quieter defect sat in ADR-034's migration posture: entries written
by pre-fingerprint builds were carried forward with an empty fingerprint and
"keep suppressing the warning unconditionally until re-trusted" — a fail-open
hole of exactly the kind the snapshot binding existed to close.

This decision rebinds the trust lifecycle to what the user actually reviewed —
the **meaning** of the configuration, not its bytes — while preserving the
fail-closed posture in an even stronger form.

[ASI09]: ../../SECURITY.md

## Decision

The trust decision stores and tracks **two identities** of the configuration:
the raw byte-level fingerprint (unchanged from ADR-034) and a new **semantic
fingerprint** — a stable identity for the *dangerous* content of the config.
The trust lifecycle (recheck, eviction, warning) keys on the semantic
identity; the raw identity rides along as the record of the bytes the user
reviewed.

### 1. Semantic snapshot and fingerprint — `core/workspace`

`GitConfigInfo` gains two primitives alongside `Snapshot`/`Fingerprint`:

- `SemanticSnapshot() []byte` — a canonical, diff-able serialization of the
  **DANGEROUS subset** of the scan, in the same `===== kind (path) =====`
  format as the raw snapshot. Config layers (kinds `config` and
  `config.worktree`) are re-rendered as one canonical single-line record per
  DANGEROUS record (`[section "sub"] key = value`, values escaped so a
  hostile value cannot span or forge lines; every scanned layer keeps its
  header, so diff attribution stays stable even for a layer that currently
  carries no dangerous records). The sources that are dangerous **as a
  whole** — the attribute-routing files (`.git/info/attributes`,
  `core.attributesFile`; no per-key neutralization exists) and the include
  targets (which the scanner deliberately does not key-scan, [ADR-033]) —
  are embedded verbatim.
- `SemanticFingerprint() string` — the SHA-256 hex digest of
  `SemanticSnapshot()`.

The inert/dangerous split is an **explicit, tiny, closed allowlist**:
`semanticInertSections` names exactly `branch` and `alias` (matched
case-insensitively; subsections ignored — `branch.<name>.*` is inert whatever
the branch is called). A record whose section is on the list is INERT and is
left out of the semantic identity; **every other record — every
command-bearing key, the structural `core.worktree`, include/includeif
directives, and any key c0wrk does not know about — classifies DANGEROUS,
fail-closed.** The allowlist must stay closed: it may only shrink to match a
verified inertness argument, never grow casually.

### 2. Trust stores both identities — `backend/config` + `backend/frontend_api_gitconfig_risk.go`

`TrustedGitRepo` gains a `semantic_fingerprint` field alongside the existing
`fingerprint`. Load-time validation (`validateGitSemanticFingerprint`)
requires it to be empty (a to-be-migrated record) or 64-character hex — a
malformed value could never match a computed fingerprint, so it is rejected
at load instead of silently evicting every open. `TrustGitRepo` computes both
fingerprints and writes **both** content-addressed snapshot files (raw +
semantic) under `~/.c0wrk/git-config-snapshots/`; either write failure
refuses the trust (fail-closed, as before).

### 3. Recheck keys on semantics — the three-path recheck

`recheckTrustedGitRepo` (invoked on every open of a trusted root) compares
the fresh scan against the stored identities:

- **Semantic match + raw match** → the configuration is byte-identical to
  what the user trusted → nothing is emitted; the repository stays
  raw-git-eligible.
- **Semantic match, raw differs** → the delta is confined to the inert
  allowlist **by construction** (anything else would have changed the
  semantic fingerprint): the churn cannot affect how c0wrk's git operations
  behave. The trust stands and the stored identity follows the bytes:
  `refreshTrustedGitRepoRawSnapshot` writes the new raw snapshot, updates
  the entry's raw fingerprint, persists the config, and logs at Debug. **No
  event is emitted** — the user trusted a meaning, and the meaning did not
  change. The semantic snapshot is rewritten too (content-addressed, so the
  write is a no-op unless a previous write was lost, in which case it heals
  the store). A concurrent eviction is detected and respected (the refresh
  is a no-op when the entry vanished).
- **Semantic differs, or the config can no longer be scanned** (fail-closed,
  as in ADR-034) → the trust is evicted (`RemoveTrustedGitRepo` + registry
  sync via `evictTrustedGitRepo`, returning the root to hardening) and
  `project:git_config_risk` fires with the drift reason and a diff of the
  **semantic** snapshots (`DiffGitConfigSnapshots` over the stored and
  current semantic snapshots) — inert churn cannot appear in the diff by
  construction, so the diff the user reviews contains only what changed in
  meaning. The drift findings render from the fresh scan (`(config
  unreadable)` when the scan failed, `(config changed)` when the fresh
  config is no longer dangerous — the drift itself is still material because
  the trust was bound to the old meaning — or the scan's dangerous-key
  findings otherwise).

### 4. Fail-closed v1→v2 migration

Records written before the semantic layer (a raw fingerprint but no semantic
fingerprint, or the legacy bare-path form with neither) are migrated on their
next recheck by `migrateTrustedGitRepoRecord`. The semantic fingerprint is
**recovered from the stored raw snapshot, not from the repository**:
`SemanticFingerprintFromSnapshot(raw)` reconstructs the semantic snapshot
from the stored bytes — a pure function of those bytes (config layers
re-parsed by the same `parseGitConfigData` and re-serialized as canonical
DANGEROUS record lines; attribute-routing and include sections passed
through verbatim — the exact split `SemanticSnapshot` applies at scan time,
byte-verified identical to the originating scan) — because the recovered
identity must describe the bytes the user actually trusted, not whatever the
repository holds today. The raw snapshot must still hash to its
content-addressed name (a corrupted store cannot vouch for itself). The
splitter fails closed: a non-empty snapshot must start with a well-formed
scanner-written header and carry only scanner-written kinds; garbage is an
error, never an identity.

- **Success:** the semantic fingerprint is persisted onto the entry
  (`configMu`-guarded, atomic persist) and the semantic snapshot is stored
  content-addressed; the record then behaves as a v2 record (inert drift
  refreshes silently, semantic drift evicts).
- **Failure** — a legacy bare-path record (no snapshot), a missing or
  corrupted snapshot, or content the splitter cannot interpret — **evicts
  the trust** and emits `project:git_config_risk` with the new
  `gitConfigTrustUnverifiableReason` and a `(trust unverifiable)` finding.
  This deliberately **replaces ADR-034 §6's unconditional legacy
  suppression**: a trust whose recorded evidence can no longer be
  interpreted is not carried forward on faith — it re-warns, and the user
  re-trusts against a fresh scan.

## Consequences

**Positive**

- Routine git usage no longer evicts trust: `git pull`, branch tracking
  updates, and alias edits keep a trusted repository trusted, so the drift
  warning regains its signal value — when it fires, something semantic
  changed.
- The eviction diff is a semantic diff by construction: the user reviews
  what changed in meaning, never formatting churn.
- The fail-open legacy-migration hole (unconditional suppression by
  pre-fingerprint records) is closed: unverifiable records evict and
  re-warn, strengthening the fail-closed posture ADR-034 established.
- Load-time validation of the semantic fingerprint converts a silently
  mismatching record (permanent, invisible eviction on every open) into a
  visible config error.
- The semantic snapshot doubles as a human-readable canonical view of the
  dangerous config content, which is exactly what a re-trust decision should
  be made against.

**Negative / accepted trade-offs**

- The silent refresh rebinds the stored raw snapshot without user
  involvement. Accepted: the delta is provably inert for c0wrk's behavior by
  construction of the allowlist, the refresh is Debug-logged, and the
  alternative — re-warning on every `git pull` — is the approval-fatigue
  failure this decision exists to remove.
- Two identities and two snapshot files per trust decision. Accepted: both
  are small, content-addressed, and shared across entries that fingerprint
  identically; the raw identity remains the auditable record of what the
  user saw.
- The migration re-derives the semantic identity from stored bytes through a
  re-parse; a hypothetical divergence between the scan-time and
  migration-time parsers would yield a fingerprint the next scan would not
  reproduce. Mitigated structurally: both paths share the same pure parser
  (`parseGitConfigData`) and serializer, and a byte-exact roundtrip test
  (`TestSemanticFingerprintFromSnapshotRoundTrip`) pins the equivalence
  across the full source mix; any parser change must keep the roundtrip
  green or deliberately migrate (the fail-closed eviction is the fallback).
- The inert allowlist is a trust assertion about whole sections: `alias.*`
  values are arbitrary shell strings. The inertness argument is specific to
  c0wrk — it invokes git by subcommand with a fixed argv and never expands
  user aliases — and the alias values remain visible in the raw snapshot the
  user reviewed. Any future c0wrk behavior that might expand an alias or
  consult branch bookkeeping invalidates the allowlist entry and requires
  revisiting this decision.

## Alternatives Considered

- **Keep the raw-only trust (status quo ante).** Rejected: every legitimate
  `git pull` re-warned, which trains dismissal (ASI09) and makes the drift
  warning indistinguishable from noise — the binding was airtight but
  unusable.
- **Keep the raw fingerprint as the trigger and filter inert sections out of
  the eviction diff only.** Rejected: the false eviction (and its re-hardening
  of the repository) still happens; a filtered diff is cosmetic relief on a
  still-broken lifecycle.
- **A broader inert allowlist (e.g. every non-command-bearing key).**
  Rejected: the allowlist's safety rests on being tiny and closed. Keys whose
  effect c0wrk has not analyzed (and unknown future keys) must classify
  dangerous; a broad allowlist re-opens the "unclassified drift silently
  re-trusted" failure ADR-034 rejected.
- **Re-affirm prompts for inert churn ("the config changed, keep trust?").**
  Rejected: a confirmation the correct answer to which is always "yes, it's
  just a pull" is the same approval fatigue in a different costume.
- **Migrate by re-scanning the repository instead of the stored snapshot.**
  Rejected: the recovered identity must describe the bytes the user trusted.
  The repository may have drifted since the trust decision; re-scanning would
  stamp the *current* config as the trusted meaning without the user having
  reviewed it. Deriving from the stored snapshot keeps the migration honest
  and makes store corruption fail closed.
- **Auto-re-trust on any drift (revisit ADR-034's rejection wholesale).**
  Rejected — and this decision does not do it. The ADR-034 rejection stands
  for every drift class the model cannot *prove* inert (unclassified drift —
  anything outside the closed allowlist, including all semantic drift); only
  the provably-inert class is refreshed, and only because its delta cannot
  affect c0wrk's git behavior by construction.

## Related

- [ADR-033](./033-git-subprocess-hardening.md) — the hardening layers the
  trust opts out of; the include-posture this decision's verbatim embedding
  of include targets inherits.
- [ADR-034](./034-git-trust-opt-out.md) — the trust opt-out this decision
  amends: the raw snapshot/fingerprint as the byte-level record of the trust
  decision, the recheck on every open, and the fail-closed eviction and
  trust-time refusal all remain; the lifecycle key (raw bytes → semantic
  fingerprint), the recheck's shape (two-path → three-path), and the
  migration posture (unconditional legacy suppression → fail-closed
  v1→v2 migration) change.
- [ADR-059](./059-commit-hooks-signing-gate.md) — the commit gate, unchanged;
  trusted repositories keep committing raw.
- [../architecture/security-model.md](../architecture/security-model.md) —
  Git Subprocess Hardening, layer 5 (User trust opt-out).
- [../domains/workspace.md](../domains/workspace.md) — Git Integration: the
  scanner primitives and the recheck wiring.
- [../contracts/event-catalog.md](../contracts/event-catalog.md) —
  `project:git_config_risk`: the `reason`/`diff` payload now carries the
  semantic diff, plus the `(trust unverifiable)` finding marker.
- [../../SECURITY.md](../../SECURITY.md) — threat model "App-Spawned
  Subprocess Hardening (Git)" and the accepted trade-offs table.
- `core/workspace/gitconfig.go` (`SemanticSnapshot`, `SemanticFingerprint`,
  `semanticInertSections`, `classifyGitConfigRecord`,
  `SemanticFingerprintFromSnapshot`),
  `backend/frontend_api_gitconfig_risk.go` (`recheckTrustedGitRepo`,
  `migrateTrustedGitRepoRecord`, `refreshTrustedGitRepoRawSnapshot`,
  `evictTrustedGitRepo`, `gitConfigTrustUnverifiableReason`),
  `backend/config/config.go` (`TrustedGitRepo.SemanticFingerprint`,
  `validateGitSemanticFingerprint`).

## Amendment (path-free semantic identity — 2026-12-20)

2026-12-20. §1 hashed `SemanticSnapshot()` as the identity, and that
snapshot carries every source's ABSOLUTE PATH in its `===== kind (path) =====`
header — so the identity the trust lifecycle keyed on was a function of WHERE
the scanned files lived, not only of what the configuration means. The path is
location, not meaning: the same DANGEROUS content under another spelling of
the same repository must be the same trust decision. The concrete defect sat
on case-insensitive filesystems (macOS APFS, Windows NTFS): a repository
trusted under the user's casing (`…/Repositories/Flawgate`) and reached in
git's on-disk casing (`…/flawgate` — the spelling `git worktree list`,
`rev-parse --show-toplevel` and a linked worktree's `.git` pointer report)
scanned to a semantic snapshot whose only difference was the header paths.
[ADR-158](./158-canonical-path-identity-on-disk-case.md) had made the trust
list and the registry key spelling-independent, so the entry was found — and
then evicted by its own recheck: the first raw-eligible spawn from the other
spelling ran hardened, and the recheck revoked the record with
`gitConfigDriftReason` ("its command-bearing git configuration changed since
you trusted it") for a configuration whose meaning had not changed at all.

From this date the semantic identity is a **path-free projection** of the same
content (`core/workspace/gitconfig.go`):

- `SemanticSnapshot()` is unchanged byte-for-byte — `===== kind (path) =====`
  headers, canonical DANGEROUS record lines, attribute-routing and include
  sources verbatim. It remains the diff-able, human-readable serialization:
  the drift diff attributes every change to the file it came from, and the
  path lives ONLY here.
- `semanticProjection()` renders exactly the same ordered source list —
  `semanticSources()`, the single traversal both serializations share, so the
  two can never diverge — with the absolute path dropped from every header:
  `===== kind =====`. No projection header parses as a snapshot header, so a
  projection can never be stored under, or mistaken for, a snapshot.
- `SemanticFingerprint()` is the SHA-256 of the projection: the identity is a
  function of the configuration's meaning alone.
  `TestSemanticFingerprintPathIndependence` pins the property directly — the
  same config under two different roots yields one fingerprint and one
  projection, a different raw fingerprint, and a semantic snapshot that still
  names each root.
- `SemanticFingerprintFromSnapshot()` renders both from ONE reconstructed
  source list (`semanticSourcesFromSnapshot`): the returned fingerprint is the
  path-free digest — the identity a live scan computes, so a recovered record
  matches a scan under any spelling exactly as a fresh trust would — and the
  returned bytes are the path-bearing `SemanticSnapshot` the drift diff reads.
  §4's v1→v2 migration is otherwise unchanged: the identity is still recovered
  from the STORED bytes, never by re-scanning the repository.

The boundary is deliberate: only the HEADER path — the location of the scanned
file — leaves the identity. A path that is itself configuration
(`core.hooksPath`, `include.path`, `core.attributesFile`, every structural
`core.worktree` key) is a DANGEROUS record line or a verbatim source and stays
in the identity, because changing it changes what the configuration means. The
raw `Snapshot`/`Fingerprint` — the byte archive of what the user reviewed —
keeps its path-bearing headers and therefore remains bound to the location it
was reviewed at; a spelling difference shows up on the raw axis only and takes
the existing inert-refresh path of §3 (the stored raw snapshot is rewritten, no
event), so the three-path recheck needed no new branch.

**Existing records.** A `semantic_fingerprint` written by the earlier scheme
cannot be reproduced by any live scan, so without a migration every such trust
would be evicted at the first raw-eligible spawn after the upgrade — a wave of
false revocations, each re-warning with an empty diff (the stored and the live
path-bearing semantic snapshots are identical, because the path never changed).
`migratePathBearingSemanticFingerprints`
(`backend/frontend_api_gitconfig_risk.go`) therefore rewrites them ONCE at
startup, in `Init` after `dedupeTrustedGitRepos` and BEFORE the first registry
mirror, under `configMu`: the stored semantic snapshot is read by its recorded
fingerprint, re-rendered through `SemanticFingerprintFromSnapshot`, and when
the path-free digest differs the snapshot is written under the new name and
the record updated. The honesty rule of §4 governs it — the identity derives
from the stored bytes the user reviewed, never from a fresh scan. A record is
carried over only when its stored bytes still hash to the recorded
fingerprint: the old scheme WAS that hash, so a mismatch means a corrupted or
foreign-format snapshot whose content must never be laundered into a new
identity. A missing, corrupted or uninterpretable snapshot is left untouched
for the existing fail-closed paths (§4's `(trust unverifiable)` eviction, or
the drift eviction) at the next open; an already path-free record hashes back
to its own fingerprint and is not rewritten; a v1 record (empty identity)
stays with `migrateTrustedGitRepoRecord`. The list is persisted once, only
when something moved, with one Info line (`migrated=N`).

One store nuance follows: the semantic snapshot file is now named by the
path-free digest while its bytes are the path-bearing snapshot, so its name is
no longer the hash of its content — nothing in the store verified that
equality (only the raw snapshot is hash-checked, against `fingerprint`), and
the equality survives as exactly the discriminator the startup migration uses
to recognise an old-scheme record. The trust decision itself never depended on
the file: the recheck compares the recorded fingerprint string against a live
scan, so a tampered or truncated snapshot file can distort a diff or force a
fail-closed eviction, never preserve a trust.

Pinned by `TestSemanticFingerprintPathIndependence`, the
`TestGitConfigTrustMigration_*` family (the rewrite, untouched intact records,
skipped unrecoverable snapshots, the `Init` ordering before the registry
mirror), and the spawn-level regression
`TestGitCmdInRepoTrustedUnderAnotherPathSpellingStaysRaw` with the case-aliased
backend test (`TestTrustGitRepo_CaseAliasedRootCoversWorktreeWithoutDuplicate`):
a trust recorded under one spelling stays raw under the other — raw argv, no
`GIT_EDITOR` pin, no eviction, no `project:git_config_risk` — across the
letter-case and symlink families.

Everything else in this record stands: the closed inert allowlist, the
three-path recheck with its silent inert refresh, the spawn-layer
re-verification, the `(trust unverifiable)` fail-closed posture, and every
alternative rejected above.
