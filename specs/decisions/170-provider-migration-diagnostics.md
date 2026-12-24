# ADR-170: Provider migration diagnostics — alias read-through, merge keys, non-mapping auth

## Status

Accepted

Amends [ADR-169](./169-typed-named-provider-instances.md) — extends, does not reverse: the typed-instance maps, typed-priority shadowing and the singleton migration contract stand unchanged.

## Context

The post-ADR-169 review of the migration classifier found three shapes its diagnostics handle worse than the decision-3 contract promises ("an error naming the section, the offending key and the map-form remedy"):

1. **Aliases inside the auth record.** Decision 3 says the shape checks read through a YAML alias, but only the section-level check did: an auth VALUE alias (`mode: *m` anchored to a scalar) failed the inner scalar check (the raw node is an `AliasNode`), so a configured singleton carrying one silently degraded into a map-form decode — an empty garbage instance literally named `auth` materialized and the real record vanished from every enumeration without a warning.
2. **Merge keys.** `llm.anthropic: {<<: *creds, output_token_reserve: 100}` — yaml.v3 does not resolve merge keys into the provider sections' map decode: the merged keys would surface as instances literally named `<<` and fail validation on the instance-name pattern. The classifier already load-stopped such a section (through the generic unknown-key path or the name-pattern refusal), but the message never said why `<<` is unsupported or what replaces it.
3. **A non-mapping auth value.** `auth: oauth` (scalar) or `auth: [oauth]` (sequence) under a section: a chatgpt/kimi section failed the load through the generic `cannot unmarshal !!str into config.ChatGPTAuthConfig` decode error, naming neither the section nor the key; an anthropic section — whose singleton record has no auth field at all — silently LOST the key while still materializing its migrated instance.

## Decision

1. **Every auth shape check reads through aliases.** The auth-record scalar check unwraps alias nodes (`mode: *m` anchored to a scalar is the singleton shape; anchored to a mapping, a map-form record), closing the silent-absorption gap. This is the code coming into alignment with decision 3's already-documented alias contract, not a new rule.
2. **Merge keys get a dedicated load-stopping diagnosis.** Any top-level `<<` in a provider section fails the load naming the section, the merge key and the inline remedy (`llm.anthropic carries a YAML merge key (<<); merge keys are not supported in the provider sections — inline the anchored record under llm.anthropic.<name>`). No merge shape is exempt: yaml.v3 resolves none of them into the sections' map decode.
3. **A non-mapping auth value gets a dedicated load-stopping diagnosis, per family.** A scalar or sequence under a section's top-level `auth` key fails the load naming the section path and the family's singleton auth fields; for chatgpt/kimi the remedy names `mode` (plus `region` on kimi), for anthropic it says the record has no auth field. The anthropic variant is the one NEW pre-existing shape that migrates from silent tolerance into a load-stopping error: before this ADR the key was dropped and the instance still materialized.
4. **The unknown-auth-keys error is per family.** The `llm.<section>.auth carries unknown keys …` message names the fields the section's own record supports — `mode` for chatgpt, `mode` plus `region` for kimi — instead of the union, and for anthropic states that the singleton record has no auth field at all (subscription auth exists only for chatgpt and kimi). The classification key set stays the union: a chatgpt singleton carrying `region` under `auth` is still tolerated as before (the decode drops it, as it did pre-ADR-169).

## Consequences

Positive:

- Every malformed singleton shape a migrating config can carry now fails — or warns — with an error naming the section, the offending key and the family-accurate remedy; none silently degrades into a garbage instance or a dropped key.
- The singleton auth alias path re-joins the documented alias contract: an anchored singleton rewrites and decodes exactly like its inline twin.

Negative:

- An anthropic config carrying `auth:` directly under the section (scalar or sequence) that pre-upgrade loaded — silently discarding the key — now fails the load and must be hand-fixed (delete the auth key, or convert the provider to instance records); the error names the remedy.
- [ADR-169](./169-typed-named-provider-instances.md)'s negative-consequences claim that the both-compatible-sections duplicate "is the only pre-existing shape that migrates into a load-stopping error" gains a second member (decision 3's anthropic variant). That ADR is accepted and stays unedited; this section is the correction of record.
