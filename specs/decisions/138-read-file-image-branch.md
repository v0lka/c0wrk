# ADR-138: `read_file` image branch — vision-gated reads into the session images store

## Status

Accepted

> **Historical scope (2026-12-06):** The original reader, tool-result channel and image helper attributions in Context, Decision, Consequences and Alternatives are non-normative locations. The reusable reader, results and normalization primitives are in fl1nt; c0wrk still owns the vision gate and session attachment staging.

## Context

c0wrk's `read_file` is the `ReadFileDocTool` wrapper (ADR-010's markitdown conversion path). Documents convert to markdown; plain text streams through the inner sp4rk reader; everything else — images included — fell through to the inner reader, which returns file bytes as text. For an image that is useless output: the model cannot see the picture, and a base64-or-binary dump pollutes the context. At the same time the pieces for doing this properly all exist:

- sp4rk's `ToolResult` carries an `Images` channel (`llm.ContentBlock` image blocks) that rides `agent.Step.Images` into the LLM context without touching the textual result cache (step of the multimodal-blocks work), and web_fetch already returns normalized image blocks through sp4rk's shared `imageutil` normalizer (sniff → bounded decode → white composite → 1568px downscale → RGB JPEG q90) — but the normalizer was package-private to `tools/builtins`.
- The session already owns an images directory (`config.SessionImagesDir`, `<session-dir>/images`) written by user-attachment processing.
- The active model's vision capability is already resolved per call by the markitdown vision resolver the Orchestrator attaches to the task context (`markitdown.VisionResolverFrom`) — the same resolver that gates vision-assisted document conversion. A mid-task model switch therefore already applies to the next read.

Reading an image with a non-vision model must fail loudly and cheaply: the model cannot use the block, and some providers reject image content outright — better an actionable error than a poisoned request.

## Decision

**`read_file` intercepts image extensions and returns one normalized vision block, stored in the session images store; vision capability is gated per call through the existing task-context resolver.**

1. **Branch placement** (`core/tools/read_file_image.go`): png, jpg, jpeg, gif, webp (case-insensitive) are intercepted inside `ReadFileDocTool.Execute` before the document/plain-text branches — they never reach markitdown. The wrapper keeps name, schema, group (`local_read` — inherited from the embedded inner tool) and judge policy untouched; the description now documents the image behavior.
2. **Gate ordering is load-bearing.** Path resolution runs first through the SDK resolver (`builtins.ResolvePath`) exactly like the document branch: an escaped workspace or unresolvable root delegates to the inner tool and reproduces the inner tool's exact error, so symlink/containment gate behavior is byte-identical to a plain read — on vision and non-vision models alike. Only after resolution does the vision gate fire (resolver absent, or resolver returns nil → execution-class refusal with an actionable "switch to a vision-capable model" message, no image blocks, no provider call, no disk I/O).
3. **Normalization** uses the exported sp4rk imageutil API (`SniffImageFormat`/`NormalizeImage`/`DefaultImageLimits` — exported from the package-private helpers so host wrappers share one implementation with web_fetch): magic-byte sniff (image extension with non-image payload → refusal), 10 MiB payload cap, 8000px header-dimension decode ceiling, white compositing, 1568px long-side downscale, RGB JPEG q90. Exactly one `llm.ContentBlock{Type: "image", MediaType: "image/jpeg"}` per read.
4. **Session images store via tool context.** The backend injects `core/tools.WithImagesDir(taskCtx, m.agentDir, config.SessionImagesDir(m.agentDir, session.ProjectID, id))` on every task context — both the fresh-send and resume injection sites in `backend/session/manager_execution.go`, mirroring `sdktools.WithTempDir` (the first argument is the containment root the store's creation must stay within). Core never imports backend/config (the same pattern as the research root and the session temp dir), and the carrier flows through subagent delegations with the rest of the task context. The tool writes the normalized bytes under a deterministic name (`read_<sha256(path+mtime+size)[:16]>.jpg`) — re-reading an unchanged file rewrites the same entry instead of accumulating duplicates — creating the directory on demand with `safeio.MkdirAllRealWithin(root, dir)` (the attachment path's link-refusing contract: a planted link resolving outside the agent dir fails the read execution-class, it can never divert the persisted image out of the operator tree) and writing atomically (temp file + rename). A missing store path or root in the context is an explicit execution-class failure, never a silent skip.
5. **Result shape and caching.** `ToolResult{Content: caption (source name, dimensions, normalized media type, stored path), Images: [block]}`. `IsContentBacked` returns true for image extensions: the caption caches in memory like converted markdown, and the image bytes ride the `Images` channel only — the textual `ToolResultCache` never stores them, so a cache replay reproduces the caption (including the still-valid store path) without the block.
6. **Line-range contract.** Valid `start_line`/`end_line` are ignored for images (the image is returned whole) with an explicit note in the caption; malformed ranges (negative, inverted) keep the inner tool's `invalid_call` class per ADR-137. Every failure past path resolution — missing file, oversize payload, undecodable or mismatched payload, store failures — is execution-class (zero `ErrorKind`): the call was well-formed, the environment refused it.

## Consequences

- A vision-capable session turns any workspace image into an actually visible input; a non-vision session gets a cheap, honest, actionable refusal instead of a binary dump or a provider rejection.
- One normalizer serves web_fetch and read_file; byte caps, decode ceilings and the q90/1568px shape cannot drift between them.
- The session images store now has two producers (user attachments and agent reads) with different lifecycle shapes — attachments stage pending→committed, agent reads write directly — sharing one directory and the same per-session cleanup.
- The vision gate reuses the document-conversion resolver unchanged, so the documented data-egress note (image bytes sent to the active provider's endpoint, no separate toggle) now covers agent-read images too.
- The sp4rk `imageutil` identifiers became exported API — a small surface increase on the SDK, consumed through the sanctioned mid-cycle go.work build until the next sp4rk release point.
- Image reads are content-backed like document reads: replayed (short-circuit) results reproduce the caption text only, which is the established textual-cache contract for blocks.

## Alternatives Considered

- **Put the branch into sp4rk's `ReadFileTool`.** Rejected: vision gating and the session store are host concerns (the resolver and the store path live in c0wrk's task context; the SDK has no session-images concept), and the wrapper pattern for extension-intercepted reads already exists (document conversion).
- **Gate vision through a new capability-resolver seam.** Rejected: the markitdown resolver already answers exactly this question per call — active model, capability registry, provider surface, credentials — and a second resolver would drift from the document-conversion gate.
- **Return the image block without persisting bytes.** Rejected: the store path in the caption is what makes the read reproducible (re-reads, cache replays, and later tool calls can reference the normalized file); without it the block exists only in the immediate step.
- **Reuse the original file as the cache backing store (file-backed).** Rejected: the file on disk is the source image, not the caption text — file-backed replay would stream the wrong bytes; the caption must cache content-backed like converted markdown.
- **Name store entries by source basename.** Rejected: basenames collide across directories and rename on user edits; the deterministic content-keyed name keeps the store append-free per file version without ambiguity.
- **Skip the coherence read-record for image reads.** Rejected: recording the read keeps cross-session write-conflict detection consistent no matter how the file was read; the conflict warning renders in the same format as the inner reader's.

## Related

- [Built-in tools](../domains/tool-system/builtins.md#image-read-read_file-wrapper) — the Image Read section (gate ordering, normalization, store contract).
- [Session lifecycle](../domains/session-lifecycle.md#agent-read-images) — the images store's two producers and the backend wiring contract.
- [ADR-010](010-tool-manager.md) — the markitdown conversion path the branch intercepts around.
- [ADR-137](137-tool-error-classes.md) — the `invalid_call` vs execution classification the branch follows.
