# Flaky-test root-cause families and determinism ledger

Registry of every test that shares a root-cause family with the CI-confirmed
flaky tests, with the family it belongs to and its determinism status.

The families were derived from the CI failure logs of the last two weeks
(`gh run list --workflow=ci.yml` → failed runs re-run on the same SHA → the same
test failed and then passed with no code change).

**Source of truth for the residual backlog** is
`internal/testtiming/timing-debt.json` (the guard's exact expression/count
ratchet). The two inventory tables below are a direct dump of that file — every
key in the JSON appears in exactly one row, so the totals in this document are
the totals the guard enforces. Regenerate them after any removal:

```sh
python3 - <<'EOF'
import json, collections
d = json.load(open('internal/testtiming/timing-debt.json'))
m = collections.defaultdict(list)
for k, v in d.items():
    f, desc = k.split(' | ', 1)
    m[f].append((desc, v))
for f in sorted(m):
    print(f, sum(v for _, v in m[f]), m[f])
EOF
```

## Families

| Family | Root cause | Deterministic fix |
| --- | --- | --- |
| **F-COUNT** — exact-count assertion contradicted by a documented tolerance | A test asserted an exact count while the code documents a tolerance (e.g. an allowance-based budget), so the assertion only held when the tolerated case did not occur. | Join the producer before the assertion (the diagnostic surface must be complete at return) and assert the documented bound. |
| **F-SNAP** — async state-snapshot race | A status snapshot read concurrently with a background pass (`Indexing()` / per-root status). | Lifecycle barrier (`Manager.WaitIndexingIdle`) before the snapshot; the snapshot is then taken on a quiescent manager. |
| **F-SHUT** — post-Shutdown background-diagnostic race | A background diagnostic goroutine outlived the test's shutdown and emitted/wrote after the assertion, or the test asserted absence before the goroutine joined. | The diagnostic surface is drained/joined before the assertion; the lifecycle owns the join. |
| **F-WAIT** — wall-clock wait / bounded-retry loop | A `time.Now().Before(deadline)` + `time.Sleep` retry loop, a sleep used as synchronization, an empty `case <-time.After(...)` used as an absence sample, or a `runtime.Gosched()` busy-poll. | Channel/lifecycle barrier (`WaitIndexingIdle`, a broadcast channel, an observer hook, a clock seam, or the goroutine's join handle); the remaining deadline is a hang watchdog only. |
| **F-LOCK** — Windows sharing violation from in-process background work racing a fixture tree removal | The fixture deletes a workspace tree (a stand-in for an external deletion) while background work of the live manager still holds handles over it: the store-migration sweep's `git` spawns run with `cmd.Dir` INSIDE the tree (`workspace.GitCmdInRepo`), so on Windows the removal of the directory itself fails with "being used by another process" — invisible on POSIX, where unlinking open handles succeeds. The sweep was deliberately NOT counted by `Indexing()` (ADR-164 keeps the eviction signal pass-only), so the quiescence barrier `WaitIndexingIdle` returned while the sweep was still running. | The quiescence barrier covers every member of the manager's background work set: `WaitIndexingIdle` parks not only on the pass count but on the new `migrationInFlight` flag, cleared by `endMigrationSweep` — whichever member finishes last closes the broadcast channel (the mechanics are pinned under virtual time in `manager_idle_barrier_test.go`). `Indexing()`/eviction semantics are unchanged. |

## The CI-confirmed flaky tests

| Test | Package | CI evidence | Family | Status |
| --- | --- | --- | --- | --- |
| `TestReadWatchdogBudgetExhaustionRefusesPass` | `core/vectorindex` | run 52280916520 (a1 fail → a2 pass, SHA a178e8c6) | F-COUNT | Deterministic: `indexer.go` joins its prep workers on the fatal error path, so the read-watchdog warn surface is complete when the pass returns. |
| `TestVectorRootsDiagnostics` | `backend` | run 52244361941 (c45fee04), 51815801616 (6a7962fb) | F-SNAP | Deterministic: the test parks on `Manager.WaitIndexingIdle` before reading `Diagnostics()`. |
| `TestGCDeadWorktreeVectorIndexes_CollectsSharedStoreLayoutTree` | `backend` | run 52244361941 (a1 fail → a3 pass) | F-WAIT / production ordering | Deterministic: store hygiene no longer detaches a dead root's ownership marker (the dead-worktree GC's only name source); the test's retry loops were replaced by direct assertions. |
| `TestRepro_E2E_FailThenResume_ContextPreserved` | `backend/session` | runs 50290632760, 50074164012, 50124976328 → 50130195452 (SHA 2725da93) | F-WAIT | Deterministic: the test DB is opened with production's per-connection PRAGMAs (`busy_timeout`, WAL), removing the `SQLITE_BUSY` that dropped the trajectory write. |
| `TestSendMessage_GoalPrefixPersistsGoalMetadata` | `backend` | run 50290632760 (a1 fail → a2 pass) | F-SHUT | Deterministic: the post-Shutdown diagnostic race is fixed in the manager (`77a46a9d`); the test asserts on the joined stream. |
| `TestSendMessage_NudgeStampMatchesEchoClassification` | `backend` | run 49489276643 (d0cf7035, a1 fail → a2 pass) | F-SHUT | Deterministic: same fix (`77a46a9d`). |
| `TestCleanupReleasedTreeVectorData_ResurrectionGuard` | `backend` | run 52403849943, windows job 162098835967 (PR head `962699ea`: windows fail `unlinkat … being used by another process` at 0.81 s, linux amd64/arm64 + macos green on the same SHA) | F-LOCK | Deterministic: `WaitIndexingIdle` now also parks while the store-migration sweep runs (see F-LOCK above), so `waitAttached` returns only after the sweep's git spawns over the tree finished; the removal is single-shot with no retry. On main the same race existed but was absorbed by the fixture's 10 s Windows-only bounded retry — removing that retry surfaced the barrier gap instead of a flake. |

## Analogous tests of the same families made deterministic

| Test | Package | Family | Determinism mechanism |
| --- | --- | --- | --- |
| `TestManagerInitProject_CancelBetweenCheckAndPublishAborts` | `core/vectorindex` | F-WAIT | `Manager.initTestHook("pre-publish")` fires inside the check-to-publish gap; no branch-name poll, no 100 ms settle sleep. |
| `TestManagerInitProject_BranchDetectFailureDuringCancelIsIgnored` | `core/vectorindex` | F-WAIT | `initTestHook("pre-branch-detect")` parks the init goroutine; the cancel lands there and branch detection fails on the cancelled ctx. PATH shim + marker poll removed. |
| `TestEmbeddingCache_SeedAccountingAsyncSeedsEventually`, `TestServiceSetProject_SeedsCacheAccountingAsynchronously` | `core/vectorindex` | F-WAIT | Park on the cache's `seedDone` channel (closed by the seed walk) instead of polling `accountingSeeded` every 5 ms. |
| `TestManagerSwitchProject_RapidDoubleSwitchCancelsInFlight`, `TestShutdownReturnsWhenIndexingGoroutineIsStuck` | `core/vectorindex` | F-WAIT | Embedder signals `embedReached`; the settle step is `Manager.WaitIndexingIdle` — no 10 ms/25 ms polls. |
| `TestSendMessage_TaskStartedEmittedOncePerTask` | `backend/session` | F-WAIT | Joins the task goroutine's handle (`session.done`) after `task_complete`, then drains non-blockingly — the 200 ms quiet window is gone. |
| `TestCompactSessionContext_NoOpDefersCompactionToResume` (and the `resumeCompactionSpyEmitter` users) | `backend/session` | F-WAIT | `spy.awaitCompaction` parks on the emitter's broadcast channel; the `waitFor` poll helper was deleted. |
| `TestRunSessionCompaction_ShutdownGatesTailPhases` | `backend/session` | F-WAIT | Reads the already-buffered `compaction_finished` from the channel; the 50 ms re-spin timer is gone. |
| `TestTryContinueInterruptedTask_ReentersGoalLoop`, `TestSendMessage_GoalBudgetSources`, and the buffered-event waits | `backend/session` | F-WAIT | `waitForBufferedEvent` blocks on an `eventMutex` broadcast (every recorder append wakes the waiter); no 5 ms sleep poll. |
| `backend/vector_dead_worktrees_test.go` (`TestGCDeadWorktreeVectorIndexes_*`, `TestRunStartupDeadWorktreeGC_*`, `TestSweepDeadWorktreeVectorIndexes_SingleFlight`), `backend/vector_roots_gc_test.go` (`TestCleanupReleasedTreeVectorData_ResurrectionGuard`, `TestSharedStoreSweep_KeepsLiveRootsData`) | `backend` | F-WAIT / F-SNAP | Deterministic waits (`WaitReady` + `WaitIndexingIdle` + direct assertions); the `sweepUntilCollected` / `waitTreeGone` / `waitAttached` retry loops were removed. |
| `TestSendMessage_GhostGoalThreading`, `TestInterruptWaitRPC_BreaksParkedWait`, `TestInterruptWaitRPC_Guards` | `backend` | F-SHUT | Same post-Shutdown diagnostic join as the two CI-confirmed SendMessage tests. |
| `TestWalkHeartbeaterThrottlesBursts` | `core/vectorindex` | F-COUNT | Synchronous and deterministic: the heartbeat throttle is asserted against the documented "at most one per interval" bound. |
| `TestDeltaDiff_ReadSkipBudgetAbortsHashStage` | `core/vectorindex` | F-COUNT | Sequential; the skip budget is asserted against the documented allowance. |
| `authEventRecorder` waiters (every `backend/frontend_api_auth_test.go` sign-in test) | `backend` | F-WAIT | The recorder broadcasts on a channel closed by every emission; `waitForInstanceState` blocks on it with a hang watchdog instead of polling every 2 ms. |
| `emissionSignal` users: `TestWatchDirectory_NoProject_ReScopesAcrossSessions`, `TestUnwatchDirectory_CodeMode_IsNoOp`, `TestSwitchProjectSetupWatcher_TreeChangedPayloadCarriesPaths`, `TestSwitchProjectSetupWatcher_CodeSessionTreeEventsEmit`, `TestSwitchProjectSetupWatcher_WatchesHybridLibrary`, `TestPapersFileChanged_EmitsWithoutResearch`, `TestComparisonsFileChanged_EmitsWithoutResearch`, `TestResearchFileChanged_NestedSubdir`, `TestWatchDirectory_FollowsSessionResearchRoot`, `TestMigrateResearchRoots_RenamesLegacyRoot` | `backend` | F-WAIT | `emissionSignal` wakes every waiter on each emission (`Wait` blocks; the timer is a hang watchdog). The settle sleeps after the synchronous `WatchTree` were removed; the hybrid-library test awaits the new `Workspace.Watcher.SetWatchObserver` auto-add callback. |
| `TestSwitchProject_VectorFailureKeepsPreviousWatcher` | `backend` | F-WAIT | The 700 ms quiet window is replaced by a watch-scope assertion (`Watcher.Root()` still the previous workspace, watch registration is under-root only). |
| `TestInlineStepLifecycle_CompleteStep_StartedStepReportsNonZeroDuration`, `TestInlineStepLifecycle_CompleteAll_StartedStepReportsNonZeroDuration` | `core` | F-WAIT | `inlineStepLifecycle.now` is an injectable clock; the two tests pin a one-second duration exactly instead of sleeping 15 ms for a positive one. |
| `TestPreExecuteHook_BlocksUntilReleased` | `core/tools` | F-WAIT | The hook closes an `entered` channel before parking; the "still blocked" assertion is a non-blocking `done` check, not a 50 ms timeout sample. |
| `TestCheck_RespectsContextCancellation` | `core/updater` | F-WAIT | The handler holds the response until the client's request context ends; the test cancels after the handler is entered, not after a 50 ms sleep. |
| `TestDownload_ContextCancellation` | `core/updater` | F-WAIT | The handler streams one chunk, then parks on the request context; the test cancels when streaming is observed (no per-chunk sleep, no 50 ms timer). |
| `TestReadiness` (`WaitReady blocks then unblocks`) | `core/vectorindex` | F-WAIT | `readyCh` is closed by `SetReady(true)`, so a waiter reading it before or after the transition returns nil — the 50 ms "give goroutine time to start waiting" sleep is gone. |
| `TestManager_Write` | `core/terminal` | F-WAIT | Blocks on the PTY output channel until the echo arrives; the 5 s deadline + 100 ms `time.After` poll loop became a hang watchdog that fails the test (never an absence sample). |
| `TestWSCapRejectsBeyondMax` | `internal/webaccess` | F-WAIT | The server's `setWSReleased` seam fires when the capacity gate admits another upgrade; the `runtime.Gosched` busy-poll goroutine is gone. |
| `TestServer_TLSEndToEnd` (refused-handshake arms, `awaitSubstringRecord`) | `internal/webaccess` | F-WAIT | The capture handler closes a broadcast channel on every record; the record is awaited instead of busy-polled with `runtime.Gosched`. |
| `TestORTRunner_Serializes` | `core/vectorindex/embedding` | F-WAIT | A parked job holds the unbuffered queue; the event trail pins the serialization order and the fan-out counter runs without a scheduler yield. |
| `TestBenchmarkSessionPool_OwnershipDeterminismQueryPriority` | `core/vectorindex/embedding` | F-WAIT | Worker join is structural (`close()` waits the worker WaitGroup); the goroutine-count poll loop is gone. |
| `TestOneAheadPipeline_DepthAndOrder`, `waitForPipelineProduction` | `core/vectorindex/embedding` | F-WAIT | Producer start events come from the producer itself; the depth-1 bound is a non-blocking channel check, not a 10 ms absence sample. |
| `TestEmbedder_EmbedDocuments_CancelledAfterLock` | `core/vectorindex/embedding` | F-WAIT | The lock hand-off order does not need a settle sleep: the context is cancelled before the call. |
| `TestResetForNoProject_*` (6 tests) | `core/vectorindex` | F-WAIT | `Service` closes a broadcast channel when the No Project state lands; `awaitNoProjectLanding` parks on it. The open-window test stamps via `openStamped`. |
| `TestCompositeTrajectoryStore_*` (7 tests) | `core` | F-WAIT | `compositeTrajectoryStore.awaitWriteSettled` + the mock store's save broadcast replace `waitForTrajectoryCount` polling; the slow DB is a channel gate, not a sleep. |
| `waitForSpecCount` users, `TestResumeWave_AsyncDelegateSettlesInWave`, `TestResumeWave_AsyncDelegateResolvableByWaitAfterResume` | `core` | F-WAIT | `specRecordingStore` broadcasts on every persisted spec; the async checkpoint is awaited through `checkpointSignalBB.pausedCh`. |
| `eventRecorder.waitFor` users (`backend/frontend_api_config_test.go`) | `backend` | F-WAIT | The recorder broadcasts one wake-up per recorded event; the 2 ms poll loop is gone. |
| `waitForFile` (`TestRunPaperLiterature_DoesNotHoldRowMutexDuringRun`) | `backend` | F-WAIT | An `fsnotify` watch on the helper's directory delivers the marker's Create event (watcher registered before the existence check). |
| 33 frontend test files, 90 `new Promise((r) => setTimeout(r, N))` flushes (e.g. `PapersView.test.tsx` ×23, `ThemeSelector.test.tsx` ×10, `ModelProfilesSettings.profile.test.tsx` ×10) | `frontend` | F-WAIT | `withVirtualTimers(() => { … }, N)` wraps the action in a virtual-clock window (fake `setTimeout` installed BEFORE the step, timers advanced deterministically inside `act`); `VectorIndexSettings.test.tsx` runs the change and its 500 ms save debounce in one window (`SAVE_DEBOUNCE_MS`). |
| `TestBudgetIngestCallerFeedsTableWithAttemptDuration`, `TestBudgetIngestCallerSkipsFailureAndFallsBack` | `core` | F-WAIT | The provider attempt / router backoff run on a `synctest` bubble (virtual clock), and the fallback path reads the caller's injectable `now` seam (`budgetIngestCaller.now`, pinned to a stepping clock) — no mock sleeps for measurable time. |
| `TestServiceMetrics_PerKindCounters`, `TestManualCompaction_RecordsServiceMetrics` | `core` | F-WAIT | `ServiceMetrics` carries a `now` clock seam (`metrics.clock()`); a stepping clock yields a deterministic latency, so `mockLLMCaller.delay` and its `time.Sleep` are gone. |
| `TestRun_TrackingCallerFeedsTimedObserver` | `core/e2s` | F-WAIT | Runs in a `synctest` bubble; `scriptedCaller.beforeCall` sleeps INSIDE the bubble literal, so the measured duration is exactly 2 ms with no real latency. |
| `retryRemoveAll` users (`backend/session` teardown) | `backend/session` | F-WAIT | The teardown retry is a bounded ATTEMPT budget (no exponential `time.Sleep` backoff); the writers are the Manager's background goroutines, which Shutdown joins before the directory is removed. |
| `TestRequestGitRemoteRefresh_NonBlocking`, `TestSwitchProject_HookFiresOnRealSwitch` | `backend` | F-WAIT | The event recorders broadcast on every emission; `awaitCount` / `awaitPayloads` park on the emission with a hang watchdog instead of `pollUntil`'s 10 ms poll. |
| `TestVectorLauncher_GPUErrorChain_HonestStatusThroughDegradeAndBackoff` | `backend` | F-WAIT | The failing embedder broadcasts on every call (`awaitCalls`), and each leg first parks on `Manager.WaitIndexingIdle` so the counter baseline is sampled on a quiescent manager (the terminal-state wait is the same barrier). |
| `TestApplyFocus_*` deferred-focus tests | `backend` | F-WAIT | `VectorRoots.SetFocusBuildObserver` publishes every fire's decision (`""` = built and registered, else the decline reason), so the tests park on the decision instead of polling `LiveManager` or the Debug line; `pollUntil` is gone. |
| `TestStepLimitAdapter_FallsBackToPromptWhenNotHandled` | `desktop` | F-WAIT | `recordEventsSignal` closes a broadcast channel on every emission; the prompt is awaited instead of re-polled every 2 ms. |
| `TestHandleToolJudgeRequest_NoApplication` | `desktop` | F-WAIT | The emit closure signals a channel; the wait is a channel receive with a 2 s hang watchdog instead of a 5 ms poll loop. |

| `TestWatcher_Debounce`, `TestWatcher_WatchTree_AutoAddNewDir`, every `writeUntilFlush` user (`core/workspace/watcher_test.go`) | `core/workspace` | F-WAIT | `NewWatcherWithDebounce` pins the window the test reasons about (1 s makes a ten-write burst provably coalesce); `awaitFlush`/`awaitBatch` park on the onChange channel with a hang watchdog, so `writeUntilFlush` writes once instead of retrying on a deadline; the auto-add waits on `Watcher.SetWatchObserver` for the new directory. |
| `TestWatcher_SkipsPureChmodEvents`, `TestWatcher_ChmodWithWriteStillFires`, `TestWatcher_GitReadDoesNotTriggerOnChange` | `core/workspace` | F-WAIT | Negative assertions became batch-content assertions: the chmod storm / read-only git commands must contribute nothing to the batch a later real write flushes (`awaitFlush` returns every path delivered), so no quiet window (8 sleeps) remains. |
| `TestSwitchProjectSetupWatcher_TreeChangedPayloadCarriesPaths`, `writeUntilEmitted` | `backend` | F-WAIT | The emit callback publishes its payload BEFORE signalling (`emissionSignal.Add`), the test arms `target = Load()+1` before the write and parks on the signal; the deadline/sleep retry loop is gone. |
| `TestManagerForContext_RoutesSessionTreePerSession` (`awaitOverlays`) | `backend` | F-WAIT | The per-root overlay is awaited as an `fsnotify` Create event on the store's `branches/` directory (watch armed before the managers run); the 30 s deadline + 20 ms `<-time.After` poll is gone. |
| `TestUpdateLLMConfig_DeferredSavesSerializedInOrder`, `TestUpdateLLMConfig_RebuildNotRevertedByConcurrentConfigWriter`, `TestUpdateProxySettings_ConcurrentSavesSerialized` | `backend` | F-WAIT | `FrontendAPI.configEnterHook` fires synchronously at the top of the serialized save RPCs (before `saveMu`/`configMu`), so "the second save has not mutated yet / is still blocked" is asserted at a known point instead of after a 50–200 ms sample; the 100 ms `case <-time.After` arm is a non-blocking receive. |
| `TestSwitchProject_ConcurrentSwitchesSerialize` | `backend` | F-WAIT | `FrontendAPI.switchEnterHook` fires at the top of `SwitchProject` before the switch lock; the exclusion check is a handshake plus a non-blocking receive (the 150 ms `time.After` sample is gone). |
| `TestSwitchProject_HookFiresOnRealSwitch` | `backend` | F-WAIT | `FrontendAPI.autoFetchLaunchHook` fires synchronously at the funnel launch point, so "the already-active early return launched nothing" is observed exactly (the 300 ms quiet window is gone). |
| `TestManager_Shutdown_JoinsTrackedBackgroundGoroutines` | `backend/session` | F-WAIT | `Manager.backgroundJoinHook` fires in `stopBackground` just before the join, so "Shutdown has not returned while a tracked goroutine runs" is asserted at that point (the 200 ms `time.After` sample is gone). |
| `TestWaitMCPStartup` | `core` | F-WAIT | The whole test runs in a `synctest` bubble: the 20 ms context expiry and the 20 ms mid-wait close are virtual-clock ordering, not a real sleep racing the test. |
| `TestReconfigureMCP_ConcurrentStartsSerialized` | `core` | F-WAIT | The hanging MCP stub records the PEAK number of requests parked at once (`hangingMCPServer` returns `peak`); a serialized start path never exceeds 1 in flight, a parallel one always does. The 500 ms "give the second caller a chance" sleep is gone. |
| `TestIndexFull_CancelMidPassReturnsPromptly` | `core/vectorindex` | F-WAIT | The chunk function parks on a release channel and signals when it is entered, so the pass is provably in flight when the test cancels; `slowChunker` (a per-file `time.Sleep`) is deleted. |
| `TestIndexFull_PrepWorkersOverlap` | `core/vectorindex` | F-WAIT | The watchdog arm that guards the overlap barrier now REPORTS the hang (`t.Error` from the prep worker) instead of silently continuing — it is a hang detector, not an absence sample. |
| `TestExecutor_Run_ToolCallTimeoutDisabled_RunCompletes` (`delayedToolExecutor`) | `core/executor` | F-WAIT | The mock tool parks on a gate channel the test closes after the tool signals it is in flight; "slow" is an explicit release, not a `time.After` delay. |
| `TestEmitTaskComplete_*`, `TestEmitResumableIfUnfinished_*` (`collectEvents`) | `backend/session` | F-WAIT | `collectEvents` drains the buffered channel WITHOUT a timeout: the test emitter writes synchronously into the buffer, so "there is no next event" is a non-blocking receive, not a 200 ms absence sample. The two 100 ms `case <-time.After` absence samples became the same non-blocking check. |
| `TestPersistentBlackboard_NotifyChanged`, `TestPersistentBlackboard_StoreFact_PersistsAllUnderConcurrentBurst` | `backend/session` | F-WAIT | The notify wait is a channel receive per emitted change (10 s hang watchdog); the burst test parks the persistence worker on a block channel and releases it once the worker is provably inside its first write (the 20 ms `factDelay` and the 100 ms settle are gone). |
| `TestPlatformSignalRouting_*`, `TestPumpRoutesToItsOwnDispatch` (`awaitCondition`/`awaitQuiet`) | `desktop` (linux) | F-WAIT | The transport reports each routed signal (`testSignalHandled`) and each finished off-pump callback (`testDispatchDone`); `pumpGate.awaitHandled`/`awaitDispatched` park on channels — no 2 ms poll, no 100 ms grace window. |
| `TestX11ActivateOwnWindowLive` | `desktop` (linux) | F-WAIT | `xprop -spy` streams `_NET_CLIENT_LIST` / `_NET_ACTIVE_WINDOW` (`awaitRootProperty`) instead of the two deadline+`time.Sleep(100ms/50ms)` sampling loops. |

## Residual debt inventory (exact, from `timing-debt.json`)

The goal's determinism bar is that no test in these families synchronizes on a
wall clock. The exact residue is the table below — a direct dump of
`internal/testtiming/timing-debt.json`, whose keys the guard enforces exactly
(no additions, no count increases). Today the residue is **0 expressions / 0
occurrences / 0 files**: `timing-debt.json` is `{}` and both inventory tables
below are empty. The migration is complete for the detected family shapes — a
new `time.Sleep`, deadline loop, deadline check, retry tick, busy-poll, grace
wait or frontend delay promise is rejected by the guard outright.

The guard detects **seven** F-WAIT shapes, so "not in the tables" means "not
one of them":

| Guard kind | Shape |
| --- | --- |
| `sleep` | `time.Sleep(...)` outside a `synctest` bubble |
| `negative-timeout` | an empty `case <-time.After(...)` arm (an absence sample) |
| `deadline-loop` | a `for` whose condition reads the wall clock (`time.Now().Before(...)` / `.After(...)`) — visible even when its `time.After` arm has a body |
| `deadline-check` | a wall-clock deadline compared in the loop BODY (`if time.Now().After(deadline)`) — the retry shape `for { ... }` whose condition is not the deadline |
| `after-tick` | a standalone `<-time.After(d)` statement used as a retry tick (a `case <-time.After(d):` arm is a clamped wait and stays allowed) |
| `busy-poll` | `runtime.Gosched()` outside a `synctest` bubble — the scheduler yield that stood in for a barrier |
| `grace-wait` | a `case <-time.After(d):` arm whose body only exits the scope (`return`/`break`/`continue`/`goto`) — the code proceeds on the timeout with no failure report. A hang watchdog (the arm reports via `t.Fatal`/`t.Error`/`panic`) and a release arm (`close`/`Unlock`) stay allowed |

### Go — wall-clock wait (family F-WAIT): 0 expressions / 0 occurrences / 0 files

Empty. The last 6 expressions (8 occurrences) lived in the two `//go:build linux`
files — `desktop/notifications_linux_test.go` (4) and
`desktop/window_activation_linux_live_test.go` (4) — and were converted from
production seams instead of polled; their last inline timer expressions are now
the `watchdogAfter` clock seam (see the section below).

### Frontend — Promise-delay flush (family F-WAIT, TS flush): 0 expressions / 0 occurrences / 0 files

Empty. The 40 `promise-delay` expressions (90 occurrences across 33 files) were
converted to `withVirtualTimers(...)` (or to a `flush()` built on it), which
fakes `setTimeout`/`clearTimeout` before the step runs and advances them on the
virtual clock — see `frontend/src/test/virtualTime.ts`. A file whose save
debounce sat beyond the flush (`VectorIndexSettings.test.tsx`) runs the change
and the debounce inside ONE virtual-time window (`SAVE_DEBOUNCE_MS`).

## The last two Linux-only files

Both files are `//go:build linux` and the `desktop` package cgo-links ONNX
Runtime, so neither compiles nor runs on the macOS dev host (nor in the macOS CI
leg). They were converted through the seams of the code they exercise:

* **`desktop/notifications_linux_test.go`** — the transport carries two test-only
  hooks (`platformNotificationState.testSignalHandled` / `testDispatchDone`,
  nil in production): the pump reports every routed signal once the handlers ran
  (and any off-pump dispatch goroutine was started) and that goroutine reports
  once the App callback returned. `pumpGate` (`watchPump`, `awaitHandled`,
  `awaitDispatched`) parks on those channels, so "the signal was fully handled"
  and "no dispatch followed" are exact statements. The 2 ms poll
  (`awaitCondition`) and the 100 ms grace window (`awaitQuiet`) are gone.
* **`desktop/window_activation_linux_live_test.go`** — the opt-in live-X test
  streams the root-window property with `xprop -spy` (`awaitRootProperty`:
  `_NET_CLIENT_LIST` for the window manager's adoption of the scratch window,
  `_NET_ACTIVE_WINDOW` for the activation) instead of sampling `xprop`/`xdotool`
  on a timer.

The last 6 timer expressions in those two files (the 10 s / 5 s hang bounds of
the gate awaits, the teardown-during-dial waits and the live-activation waits)
are **clock seams**, not inline timers: `desktop/watchdog_linux_test.go` holds
`watchdogAfter func(time.Duration) (<-chan time.Time, func())` (default
`wallWatchdogAfter`, a real `time.NewTimer` stopped when the wait's own branch
wins) and `awaitWithin[T]`, the bounded receive every wait now uses. Because
the bound comes through the seam, a test substitutes a virtual timer — a
channel it controls — and the bound costs no wall-clock time:
`TestAwaitWithin_BoundFiresAsATestDecision` fires it as a test decision and pins
the stop call, so the `time.NewTimer` literal exists in exactly one place.

These files stay outside a `synctest` bubble by design: the notification
transport drives real `dbus` signal plumbing and the live test spawns
`python3`/`xprop`/`xdotool` subprocesses, and `specs/domains/testing.md` keeps
real processes and transports outside bubbles.

Linux arm64 verification (Docker `golang:1.27-bookworm`, `GOWORK=off`,
`-tags=webkit2_41`, `libgtk-3-dev`/`libwebkit2gtk-4.1-dev`/`libx11-dev`):
`go vet ./desktop` clean; the whole notification/live-activation selection
(`TestPlatformSend_*`, `TestPlatformSignalRouting_*`, `TestPlatformTeardown_*`,
`TestSendSystemNotification_*`, `TestCleanupNotifications_*`,
`TestPumpRoutesToItsOwnDispatch`, `TestCapabilityProbe*`,
`TestTeardownDuringDialDoesNotWedgeAndDoesNotPublish`,
`TestAwaitWithin_BoundFiresAsATestDecision`) passes, and
`-race -count=20 -shuffle=on` over that selection passes (2.9 s). The live
`TestX11ActivateOwnWindowLive` stays opt-in (`C0WRK_X11_ACTIVATE_LIVE=1`) and
compiles; it was not executed (no window manager in the container).

## How to keep this ledger honest

* `go test -count=1 -v ./internal/testtiming` must exit 0: it rejects a new
  `time.Sleep`, a new empty `case <-time.After(...)` arm, a `case <-time.After`
  arm whose body only exits the scope (`grace-wait`), a new wall-clock
  deadline loop (`for time.Now().Before(...)`), a deadline check in a loop body
  (`if time.Now().After(deadline)`), a standalone `<-time.After(d)` retry tick,
  a new `runtime.Gosched()` busy-poll, or an increased count — and it also fails when a resolved
  expression is still recorded in the baseline.
* When a test is converted off wall-clock synchronization, remove its expression
  from `timing-debt.json` in the same change (reviewed migration, never an
  automatic rewrite), and update the two inventory tables above from the JSON.
* A run that fails only under `-race -shuffle=on -count=N` belongs in this file
  with its family before it is fixed, so the family can be swept rather than
  the single test.
