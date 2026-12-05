# Third-party notices and provenance

These notices cover the sp4rk fork and the pinned fl1nt and Flowsh code distributed with c0wrk. The c0wrk license is in [LICENSE](LICENSE).

## sp4rk fork

- Source: [`v0lka/sp4rk` at `57868946ce863189e5293260c66ac2a35d303dd8`](https://github.com/v0lka/sp4rk/tree/57868946ce863189e5293260c66ac2a35d303dd8). This is the revision behind `v0.18.1-0.20261203100948-57868946ce86` in `go.mod` at the parent of the [c0wrk import commit `2bbbd3e3b8dc8d348d4d75aacb9a0a42d0c04112`](https://github.com/v0lka/c0wrk/commit/2bbbd3e3b8dc8d348d4d75aacb9a0a42d0c04112).
- Original notice and full license: [sp4rk-MIT.txt](LICENSES/sp4rk-MIT.txt), copied verbatim from that revision (`Copyright (c) 2026 sp4rk Team`).

| sp4rk source | c0wrk destination | Local adaptations at import |
| --- | --- | --- |
| `agent` executor | `core/executor` | Local package/import paths; kept the `fl1nt/agent` type bridge and exposed `Executor.Log` for subagents. |
| `agent/router`, `agent/reflector` | `core/router`, `core/reflector` | Merged former host adapters into `NewCore` constructors. |
| `agent/subagent.go` and tests | `core/subagent` | Split into its own package, using the executor logger seam and local test helpers. |
| `orchestration` | `core/conductor` | Rewired engine imports and host integration to the local packages. |
| `embedding` | `core/vectorindex/embedding` | Relocated into c0wrk and rewrote import paths. |

This records the import baseline and its local adaptations, not later changes made independently in c0wrk.

## fl1nt v0.1.0

- Source: [`v0lka/fl1nt` at `04e0b5d6b2a1b9e67afdd9a30ac791c45fcfa40b`](https://github.com/v0lka/fl1nt/tree/04e0b5d6b2a1b9e67afdd9a30ac791c45fcfa40b).
- Vladimir Kochetkov, the fl1nt author, confirmed MIT distribution terms for the material he owns in this exact version in response to the c0wrk release review and approved the text of the `LICENSE-v0.1.0` statement in the fl1nt checkout. The attribution and full MIT terms for this distribution are in [fl1nt-MIT.txt](LICENSES/fl1nt-MIT.txt).
- The historical tag and module ZIP have no module-wide license or notice file; some files carry `SPDX-License-Identifier: Apache-2.0`. The statement is separate from the historical tag and ZIP. It does not revoke existing grants, change third-party terms or file headers, or extend to other versions by inference.

## Flowsh v0.9.2

- Source: [`v0lka/flowsh` at `489b51a17bd21e2b0708498c4a671c54a0298325`](https://github.com/v0lka/flowsh/tree/489b51a17bd21e2b0708498c4a671c54a0298325), used for shell analysis via fl1nt.
- Original notice and full license: [flowsh-MIT.txt](LICENSES/flowsh-MIT.txt), copied verbatim from that revision (`Copyright (c) 2026 Vladimir Kochetkov`).
