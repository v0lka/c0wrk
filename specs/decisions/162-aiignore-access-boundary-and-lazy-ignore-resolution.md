# ADR-162: `.aiignore` Access Boundary and Lazy Ignore Resolution

## Status

Accepted — supersedes in part [ADR-016](./016-aiignore.md): its walk-once eager resolver construction and its "`read_file` intentionally unrestricted" access rule. The ignore-files-as-source-of-truth decision stands.

## Context

[ADR-016](./016-aiignore.md) made `.gitignore` and `.aiignore` the single
ignore source of truth and recorded two properties of the engine behind
them: the resolver **walks each root once at construction**, collecting every
nested ignore file into root-anchored globs, and `read_file` is
**intentionally unrestricted** — "ignore filtering governs discovery, not
access".

The walk did not scale. A root with hundreds of thousands of entries — the
Go module cache registered as a project work directory, a monorepo vendor
tree — took minutes to build, and it was the dominant CPU cost reported on
the send path. c0wrk therefore grew an asynchronous build cache around it in
the session Manager: a background walk per root with a `LoadOrStore`
sentinel, a bounded join for the file tree, a prewarm on every watcher
re-scope, a `workspace:ignore_ready` event delivering late flags, eviction
on every ignore-file change and on every watcher re-scope. The machinery
existed only to make the walk survivable, and it had costs of its own:

- A message could run **without any ignore filtering** while its root's walk
  was in flight — the first message against a cold root, every time.
- Construction **failed on content it never needed**: one unreadable
  directory anywhere under the root failed the whole build.
- `!` lines were **inert** (a flat first-match list cannot express "the last
  match wins"), so negation silently did nothing.
- A nested `.aiignore` beneath a directory that `.gitignore` excluded was
  **pruned and never consulted** — an access exclusion silently did not
  apply.

Underneath the performance problem sat a modelling one. The two files serve
different roles. `.gitignore` is a **discovery filter**: it shapes listings,
globs, search and the index, and git itself is its authoritative interpreter
(global excludes, negation). `.aiignore` is an **access boundary**: whatever
it excludes must not be readable by the agent's read surfaces, regardless of
what any other rule says. One combined "ignored" verdict conflated a
preference with a deny — and let a `!` in `.gitignore` (or a pruning
decision made for discovery) undo an access exclusion.

fl1nt's `ignore` package was rewritten to the lazy, git-style model (fl1nt
`specs/decisions/022-lazy-ignore-resolution-and-aiignore-access-boundary.md`):
`NewResolver*` touches only the root, a query loads the ignore files of the
directories on the path's ancestor chain through a bounded per-directory
cache (stat-validated TTL, `Invalidate`/`InvalidateDir`), each origin is its
own layer with git's matching order, and every entry point fails closed.
c0wrk had to adopt that contract and retire the asynchronous machinery it
no longer needed.

## Decision

**1. Lazy resolution; c0wrk never walks a root to build an ignore resolver.**
The session Manager holds ONE `ignore.Resolver` per symlink-resolved root
(`Manager.IgnoreResolver`, `backend/session/manager_execution.go`), built on
first use and kept for the manager lifetime. The agent path
(`injectIgnoreChecker`) gathers the workspace's and the work directories'
resolvers into one `ignore.Multi` per task, skip-and-log per root; the file
tree's `ListDirectory` takes the workspace root's resolver for its
`.aiignore` flags. Both consume the same instance per physical root.
Nothing is built in the background: there is no in-flight entry, no join
budget, no prewarm, no ready event, no eviction and no rebuild. A
construction failure (an unresolvable root) is returned to its caller and
not cached; the next call retries.

**2. `.aiignore` is a hard access deny; `.gitignore` is discovery-only.**
The access verdict is `IgnoredByAIIgnore` — the `.aiignore` layer alone. A
`!` in `.gitignore` or in config patterns never re-includes an `.aiignore`
exclusion, and a nested `.aiignore` is consulted for the access verdict even
beneath a directory a discovery layer excludes. Discovery surfaces (file-tree
flags, `glob`, `ripgrep`, the vector index) keep taking the `.gitignore`
verdict from git and the resolver as before. This **reverses ADR-016's
"`read_file` intentionally unrestricted" clause**: ignore filtering no longer
governs discovery only — `.aiignore` governs read access. The consumer-side
wiring of that boundary (which read tools and which read-only shell operands
gate on `IgnoredByAIIgnore`) is owned by fl1nt's tool layer (fl1nt ADR-022,
decisions 3 and 4); this record adopts the boundary for every c0wrk surface
that resolves ignore rules and anchors that follow-on, which has since landed:
fl1nt's file judges and the shell's C11 criterion return a `Deny`, and c0wrk's
registry honours it as a policy-independent floor before any policy branch
(`specs/architecture/security-model.md`, *The `.aiignore` Access Boundary*;
`specs/domains/tool-system/builtins.md`, *Ignore Filtering and the `.aiignore`
Access Boundary*) — the one exemption is the operator-authored verify-on-edit
command. A `Deny` also outranks the user blocklist: the shell Judge consults
the analysis first, so a blocklisted command that also reads an excluded path
is refused rather than confirmed ([ADR-052](./052-flowsh-command-analysis.md),
status amendment). The c0wrk surfaces that resolve ignore rules are the file tree's
flags, the agent's discovery tools, and the vector
search's query-time gate (`core/vectorindex/aiignore.go`: an
`.aiignore`-only resolver consulted through `IgnoredByAIIgnore` before every
search and browse trim, independently of the indexing toggle
`respect_aiignore`, which governs the walk alone).

**3. Invalidation is forwarding, not eviction.** The workspace watcher's
callback (`backend/frontend_api_project.go`, both CODE and No Project)
routes every changed `.gitignore`/`.aiignore`/`.ignore` through
`Manager.InvalidateIgnoreDir`: each cached resolver whose root contains the
changed file's directory drops that directory's cached rule entry
(`Resolver.InvalidateDir`), so the next query reflects the edit immediately.
No resolver is ever dropped or rebuilt — a lazy resolver is never stale as a
whole, only its per-directory entries can be. The resolver's own
stat-validated TTL is the safety net for periods without a watcher (another
project active), which retires the former watcher-re-scope eviction: an
edit made while a tree was unwatched becomes visible on the first query
after the TTL even if nothing forwarded it.

**4. Construction fails closed, never on subtree content.** A root with an
unreadable or enormous subtree builds on the same call; queries under an
uninspectable directory are reported ignored on every entry point, while the
rest of the root keeps its rules. `SendMessage` therefore always attaches a
checker for every buildable root — the "one message without filtering"
window no longer exists.

## Consequences

**Positive:**

- Resolver construction is O(1) in tree size and cannot fail on subtree
  content; the reported CPU hotspot (the walk over a module cache) is gone,
  together with a goroutine class, a cache protocol and a frontend event.
- The first listing against any root carries its `.aiignore` flags; the
  agent path never runs a message unfiltered for lack of a resolver;
  `Shutdown` has no walk to abort, so a huge work directory cannot burn the
  stop timeout on quit.
- `!` rules now change verdicts (git-conformant, per origin), and the
  pruning false negative is gone: an `.aiignore` beneath a
  discovery-excluded directory applies to access queries.
- Memory is bounded by the resolver's LRU (directories and rules), not by
  the tree.

**Negative / trade-offs:**

- The first query under a directory costs a directory stat and the ignore
  files' reads; steady state inside the TTL does no I/O.
- An edit that preserves both size and mtime granularity is invisible until
  the TTL revalidates — which is exactly why the watcher forwards changes.
- `.ignore` is forwarded but not honoured by the resolver (ripgrep's own
  file); forwarding it costs one no-op `InvalidateDir`.
- `workspace:ignore_ready` is removed from the event contract
  (`specs/contracts/event-catalog.md`, `specs/domains/frontend/events.md`);
  the file tree was its only consumer and its trigger no longer exists.
- Any external consumer that relied on "a resolver is absent while a walk
  runs" sees a resolver on every call; the agent path's skip-and-log now
  covers only construction failures.

## Alternatives Considered

- **Encode the deny as a tool-judge reason.** Rejected: the judge sees the
  command text, not resolved paths — it cannot evaluate gitignore semantics
  (nested files, directory rules, negation) and would re-implement the
  resolver badly. The boundary belongs at path resolution, where the
  resolver already answers.
- **Keep the eager walk, make it incremental and persistent.** Rejected: a
  watcher cannot be the only invalidation source (edits while unwatched are
  precisely why the re-scope eviction existed), a persisted rule set needs a
  validity proof as complex as the lazy loader, and the walk itself remains
  the cold-start hotspot.
- **A recursive watcher over every directory.** Rejected: one inotify watch
  per directory exhausts the Linux limits on the trees that matter, it does
  nothing for construction cost, and it still cannot see edits made while
  the tree was unwatched.
- **Keep the asynchronous cache on top of the lazy resolver.** Rejected: a
  cache around an O(1) construction guards nothing — the sentinel entries,
  bounded join, prewarm, delivery and eviction protocol would be pure
  complexity with the same answers.

## Related

- [ADR-016](./016-aiignore.md) — the ignore-files-as-source-of-truth
  decision this record partially supersedes.
- [../domains/workspace.md](../domains/workspace.md) — lazy per-root ignore
  resolvers and the file tree's ignore flags.
- [../contracts/event-catalog.md](../contracts/event-catalog.md) — the
  retired `workspace:ignore_ready` event.
- [../architecture/security-model.md](../architecture/security-model.md) —
  the layered control model the `.aiignore` access boundary belongs to.
- fl1nt `specs/decisions/022-lazy-ignore-resolution-and-aiignore-access-boundary.md`
  — the resolver contract this adoption is built on.
