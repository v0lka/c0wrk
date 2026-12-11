import { useEffect, useLayoutEffect, useRef, useState, useCallback } from 'react'
import { useScrollContext } from './ScrollContext'
import { scrollBlockStartIntoView, scrollMarkCenterIntoView } from '@/lib/chatScroll'
import { cssEscape } from '@/lib/cssEscape'
import { useChatStore } from '@/stores/chatStore'
import type { ChatMessageUI } from '@/types/messages'
import { ChatNewActivityBanner } from './ChatNewActivityBanner'
import { ChatBlockOverflowToolbar } from './ChatBlockOverflowToolbar'
import { NAVIGATION_SUPPRESS_MS, useOversizedBlockNav } from './useOversizedBlockNav'
import { collapsibleRegistry } from './collapsibleRegistry'
import { turnWorkOwners } from './turnWorkOwners'
import { useInputModeStore } from '@/stores/inputModeStore'
import { useSearchStore } from '@/stores/searchStore'
import { SEARCH_MARK_ACTIVE } from '@/lib/rehypeSearchMark'

interface ChatScrollManagerProps {
  /** Session whose transcript this viewport shows. The component remounts per
   *  session (key={activeSessionId} in ChatArea), so the scroll position is
   *  saved under this id on unmount and restored on the next initial mount.
   *  Null disables both (no session context). */
  sessionId: string | null
  messages: ChatMessageUI[]
  streamingText: string | undefined
  scrollRef: React.RefObject<HTMLDivElement | null>
  children: React.ReactNode
}

// After an explicit bookmark/step navigation, stick-to-bottom auto-scroll is
// suppressed for the shared NAVIGATION_SUPPRESS_MS window (imported from
// useOversizedBlockNav — the same constant also freezes that hook's nav
// anchor, so the coupled windows cannot drift apart). During the smooth
// scroll's first frames the recorded scroll state still says "at bottom" (the
// passive scroll handler only updates it as frames land), so an
// assistant_chunk arriving mid-navigation would otherwise yank the viewport
// straight back to the bottom and abort the navigation (finding [27]).

// Distance (px) from the content bottom within which the viewport counts as
// "at the bottom" — the single threshold behind stick-to-bottom engagement,
// the new-activity pill and the restored-position re-check.
const AT_BOTTOM_THRESHOLD_PX = 50

// DOM selector of the currently navigated hit's inline mark — built from the
// marking pipeline's own constant (lib/rehypeSearchMark) so the poll and the
// renderer cannot drift apart.
const ACTIVE_MARK_SELECTOR = `mark[data-search-mark="${SEARCH_MARK_ACTIVE}"]`

// DOM scan for a `[data-bookmark-id]` anchor by exact key. Bookmark keys and
// chat-search match itemKeys can contain arbitrary characters (message ids,
// plan step ids), so the match goes through getAttribute rather than a CSS
// attribute selector (which would need escaping and could break on unusual
// ids). Shared by the bookmark and search-match navigation contracts — a
// match's itemKey lives in the same key space as the bookmarkKey the rows
// render (lib/bookmarks.ts ↔ lib/chatSearch.ts itemKeyOf).
function findBookmarkAnchor(viewport: HTMLElement, key: string): Element | null {
  for (const el of Array.from(viewport.querySelectorAll('[data-bookmark-id]'))) {
    if (el.getAttribute('data-bookmark-id') === key) return el
  }
  return null
}

export function ChatScrollManager({
  sessionId,
  messages,
  streamingText,
  scrollRef,
  children,
}: ChatScrollManagerProps) {
  const { setScrollToStep, setScrollToBookmark, setScrollToMatch, setScrollViewport, setIsAtBottom } = useScrollContext()
  const isAtBottomRef = useRef(true)
  const viewportRef = useRef<HTMLElement | null>(null)
  // The component remounts per session (key={activeSessionId} in ChatArea), so a
  // freshly-reset flag marks the first layout effect of each session switch.
  const isInitialMountRef = useRef(true)
  const prevScrollState = useRef({ scrollTop: 0, scrollHeight: 0, clientHeight: 0 })
  // Message count + tail id from the previous run. A count increase with an
  // unchanged tail id means an OLDER page was prepended above the viewport
  // (chunked history loading) rather than new activity appearing at the bottom.
  // That must not raise the "New activity" pill or yank the scroll position.
  const prevCountRef = useRef(0)
  const prevLastIdRef = useRef('')
  // Streaming text from the previous run. Together with the count/tail-id
  // pair above it identifies a CONTENT-IDENTICAL re-merge: a fresh array of
  // the same messages with unchanged streaming (e.g. the newest-page history
  // RPC re-merging after a session switch restored a mid-scroll position).
  // Nothing new appeared in that case, so the "New activity" pill must not
  // be raised — only a genuinely changed tail (or new streaming output)
  // counts as activity.
  const prevStreamingTextRef = useRef<string | undefined>(undefined)
  // Timestamp until which bookmark/step navigation suppresses auto-scroll.
  const suppressAutoScrollUntilRef = useRef(0)
  // scrollTop of the most recent programmatic at-bottom write (post-clamp —
  // the value the browser will report in the scroll event the write queues).
  // Scroll events are delivered asynchronously at the browser's rendering
  // steps, by which time the content may have grown FURTHER (async
  // markdown/highlight layout, an image decoding). An event whose position
  // still equals our own write is
  // not the user scrolling away — recomputing "at bottom" against the grown
  // content there would poison isAtBottomRef/prevScrollState (the write
  // targeted the bottom of the content AS IT WAS) and permanently disable
  // stick-to-bottom until the user manually re-scrolls to the bottom.
  // handleScroll keeps the writer's intent for such events instead. Armed by
  // every at-bottom-intent write; cleared when an event diverges from it.
  const lastWriteTopRef = useRef<number | null>(null)
  // Monotonic generation of the chat-search match navigation. Every
  // scrollToMatch call increments it; the mark-wait poll it starts captures
  // its own generation and abandons silently once the counter has moved on —
  // an expired poll must not yank the viewport to its (now outdated) anchor
  // after a newer navigation landed.
  const navGenerationRef = useRef(0)
  const [hasNewActivity, setHasNewActivity] = useState(false)
  // One-shot recheck at the END of a navigation-suppression window. A user
  // who scrolled to the bottom DURING the window and stopped there produces
  // no further scroll events, so the passive handler (which recomputes
  // isAtBottomRef only on scroll) never re-engages stick-to-bottom: stream
  // growth would float above a silently disengaged bottom until the user
  // scrolled again. Every navigation that opens the window arms this timer;
  // at expiry it takes ONE live reading — at-bottom re-engages the flag
  // (and dismisses the activity pill), any other position keeps whatever
  // the handler last recorded.
  const suppressExpiryTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null)
  const armSuppressExpiry = useCallback(() => {
    // Every navigation source funnels through here (navigateTo,
    // navigateToMark, and the oversized-block hook's navigations via
    // onSuppressExtend — its ref writes bypass navigateTo/navigateToMark),
    // so this is also the supersede point for any in-flight mark-wait poll
    // (issue #5): a bookmark/step/block navigation landing while a poll
    // waits must kill it — the poll's eventual mark would otherwise yank
    // the viewport away from the newer navigation's target. (scrollToMatch
    // itself bumps at entry, BEFORE its poll exists; and no poll's own
    // landing is aborted by the bump here — every poll-exit path returns
    // immediately after its navigateTo/navigateToMark call.)
    navGenerationRef.current++
    if (suppressExpiryTimerRef.current !== null) clearTimeout(suppressExpiryTimerRef.current)
    suppressExpiryTimerRef.current = setTimeout(() => {
      suppressExpiryTimerRef.current = null
      const vp = viewportRef.current
      if (!vp) return
      if (vp.scrollTop + vp.clientHeight >= vp.scrollHeight - AT_BOTTOM_THRESHOLD_PX) {
        isAtBottomRef.current = true
        setHasNewActivity(false)
      }
    }, NAVIGATION_SUPPRESS_MS)
  }, [])
  // The manager remounts per session — never leave the recheck timer behind.
  useEffect(() => () => {
    if (suppressExpiryTimerRef.current !== null) clearTimeout(suppressExpiryTimerRef.current)
  }, [])
  // Oversized-block navigation (first/prev/collapse/next/last) for the
  // transcript's expandable blocks. The hook composes with this manager: it
  // scrolls via the sticky-bar-aware scrollBlockStartIntoView and reports its
  // navigations through OUR isAtBottomRef/suppressAutoScrollUntilRef, exactly
  // like the step/bookmark navigation above, so a navigation leaves the
  // bottom and holds off stick-to-bottom while the smooth scroll settles.
  // onSuppressExtend pairs the expiry recheck with THIS hook's navigations
  // (it writes the suppression ref directly, bypassing navigateTo/navigateToMark).
  const blockNav = useOversizedBlockNav(viewportRef, {
    isAtBottomRef,
    suppressAutoScrollUntilRef,
    onSuppressExtend: armSuppressExpiry,
  })

  const scrollToBottom = useCallback(() => {
    // A go-to-bottom intent supersedes any in-flight mark-wait poll exactly
    // like every other navigation source (navigateTo/navigateToMark bump via
    // armSuppressExpiry): without the bump, a poll waiting for a late mark
    // (SEARCH_MARK_WAIT_MS) would land AFTER this write, yank the viewport
    // off the bottom the user just asked for, and re-disengage
    // stick-to-bottom mid-stream via navigateToMark's flag writes.
    armSuppressExpiry()
    const viewport = viewportRef.current
    if (!viewport) return
    viewport.scrollTop = viewport.scrollHeight
    lastWriteTopRef.current = viewport.scrollTop
    isAtBottomRef.current = true
    // Refresh the incremental-growth baseline too: the passive scroll
    // handler's own-write branch deliberately returns early WITHOUT updating
    // prevScrollState, so a stale pre-pin baseline here would make the next
    // message re-raise the "New activity" pill (and skip the stick-to-bottom
    // write) even though the viewport is pinned at the bottom.
    prevScrollState.current = {
      scrollTop: viewport.scrollTop,
      scrollHeight: viewport.scrollHeight,
      clientHeight: viewport.clientHeight,
    }
    setHasNewActivity(false)
  }, [armSuppressExpiry])

  // Cache viewport element. Runs as a layout effect (and is declared before the
  // auto-scroll effect) so viewportRef is populated on the very first commit of
  // a session switch, letting the auto-scroll effect act immediately.
  useLayoutEffect(() => {
    if (!scrollRef.current) return
    const vp = scrollRef.current
    viewportRef.current = vp
    prevScrollState.current = {
      scrollTop: vp.scrollTop,
      scrollHeight: vp.scrollHeight,
      clientHeight: vp.clientHeight,
    }
  }, [scrollRef])

  // Publish the viewport resolver to the ScrollContext: CollapsibleBlock's
  // collapse-reposition effect resolves the scroll container through it — and
  // the live at-bottom state beside it, the second input of that effect's
  // reposition gate. The component remounts per session (key= in ChatArea), so
  // the cleanup always unregisters — a stale resolver can never outlive its
  // manager. The getter indirection (not the element / boolean itself) keeps a
  // session switch from handing out the detached node and has consumers read
  // the CURRENT bottom state at their transition moment, not a stale
  // render-time snapshot.
  useEffect(() => {
    setScrollViewport(() => viewportRef.current)
    setIsAtBottom(() => isAtBottomRef.current)
    return () => {
      setScrollViewport(null)
      setIsAtBottom(null)
    }
  }, [setScrollViewport, setIsAtBottom])

  // Track scroll position for "new activity" pill dismissal
  useEffect(() => {
    const viewport = viewportRef.current
    if (!viewport) return

    const handleScroll = () => {
      // Own-write filtering: an event whose position equals our last
      // programmatic at-bottom write is the delivery of THAT write (possibly
      // after further content growth), not the user scrolling away. Keep the
      // writer's intent — do not recompute the at-bottom baseline against
      // content that grew past the write's target, and do not clobber the
      // effect's post-run baseline either. Any diverging position (a real user
      // scroll, a smooth navigation frame, the history-prepend re-anchor)
      // invalidates the marker and resumes normal tracking.
      const ownWrite = lastWriteTopRef.current !== null && viewport.scrollTop === lastWriteTopRef.current
      if (!ownWrite) lastWriteTopRef.current = null
      if (ownWrite) {
        if (isAtBottomRef.current) setHasNewActivity(false)
        return
      }
      const atBottom = viewport.scrollTop + viewport.clientHeight >= viewport.scrollHeight - AT_BOTTOM_THRESHOLD_PX
      // An explicit navigation's smooth scroll spends its first frames within
      // AT_BOTTOM_THRESHOLD_PX of the pre-navigation bottom; engaging
      // stick-to-bottom from those frames would let the content-height
      // observer (below) pin the viewport straight back to the bottom and
      // cancel the animation mid-flight — the search/bookmark target then
      // stays thousands of pixels above a bottom-glued viewport. While the
      // navigation-suppression window is open, the handler never re-engages
      // at-bottom; the window closes with the settled navigation and normal
      // engagement resumes (a user scroll to the bottom, or post-window
      // growth, recomputes as usual).
      isAtBottomRef.current = Date.now() < suppressAutoScrollUntilRef.current ? false : atBottom
      // A user who reaches the bottom and stops INSIDE the window is picked
      // up not here (no further scroll events fire) but by the expiry
      // recheck timer armed alongside the window.
      prevScrollState.current = {
        scrollTop: viewport.scrollTop,
        scrollHeight: viewport.scrollHeight,
        clientHeight: viewport.clientHeight,
      }
      if (atBottom) setHasNewActivity(false)
    }

    viewport.addEventListener('scroll', handleScroll, { passive: true })
    return () => viewport.removeEventListener('scroll', handleScroll)
  }, [])

  // Save the reading position when this session's viewport goes away. ChatArea
  // remounts the manager per session (key={activeSessionId}), so this cleanup
  // fires exactly on a session switch (and on app teardown); prevScrollState is
  // the freshest snapshot — the passive scroll handler above updates it on
  // every user scroll, so it holds where reading actually stopped. sessionId
  // never changes within one mount, making this an unmount-only save.
  useEffect(() => {
    if (!sessionId) return
    return () => {
      const { scrollTop, scrollHeight } = prevScrollState.current
      useChatStore.getState().saveScrollPosition(sessionId, { scrollTop, scrollHeight })
    }
  }, [sessionId])

  // Auto-scroll: on a session switch (component remount) restore the saved
  // reading position, or jump to the latest content when none was saved —
  // except for a session whose task is STILL RUNNING: it keeps producing
  // output at the bottom, so switching to it always reveals the live tail,
  // saved position notwithstanding; on incremental content growth, stick to
  // the bottom only if the user was already there. Both behaviors are
  // suppressed for a short window after an explicit bookmark/step navigation
  // (see NAVIGATION_SUPPRESS_MS).
  useLayoutEffect(() => {
    const viewport = viewportRef.current
    if (!viewport) return

    const lastId = messages.length > 0 ? messages[messages.length - 1]!.id : ''
    const prependedOlder =
      !isInitialMountRef.current &&
      messages.length > prevCountRef.current &&
      lastId === prevLastIdRef.current
    // True when the recognized tail did not change at all: same tail id, same
    // count, same streaming text. The messages array may still be brand new
    // (mergeHistoryMessages always writes a fresh index/order), so identity
    // cannot be used — only the recognized content can.
    const tailUnchanged =
      !isInitialMountRef.current &&
      messages.length === prevCountRef.current &&
      lastId === prevLastIdRef.current &&
      streamingText === prevStreamingTextRef.current
    prevCountRef.current = messages.length
    prevLastIdRef.current = lastId
    prevStreamingTextRef.current = streamingText

    if (isInitialMountRef.current) {
      // Session selected. A previously saved reading position (captured when
      // this session's viewport last unmounted) is restored as-is — the
      // browser clamps the offset against the freshly mounted (still
      // estimated, possibly shorter) content, and the ResizeObserver below
      // keeps a restored-at-bottom viewport glued to the bottom as real
      // measurements replace the estimates. A RUNNING session is the
      // exception: its live output grows the tail, so the switch must open at
      // the bottom regardless of where reading stopped (taskActive survives
      // session switches — nothing blindly resets it, the background watcher
      // clears it on terminal events, and the switch-time status RPC
      // restores it). When the flag is still stale-false at mount — the
      // switch-time correctors are asynchronous — the saved position is
      // restored for now and the taskActive edge effect below re-pins to the
      // live tail the moment the flag lands. Without a saved position (first
      // visit) the latest content is revealed so stick-to-bottom engages
      // without the user having to scroll down first.
      const store = useChatStore.getState()
      const saved = sessionId ? store.scrollPositions[sessionId] : undefined
      const taskRunning = sessionId ? store.taskActive[sessionId] === true : false
      if (saved && !taskRunning) {
        viewport.scrollTop = saved.scrollTop
        isAtBottomRef.current =
          viewport.scrollTop + viewport.clientHeight >= viewport.scrollHeight - AT_BOTTOM_THRESHOLD_PX
      } else {
        viewport.scrollTop = viewport.scrollHeight
        lastWriteTopRef.current = viewport.scrollTop
        isAtBottomRef.current = true
      }
      isInitialMountRef.current = false
      setHasNewActivity(false)
    } else {
      const prev = prevScrollState.current
      const wasAtBottom = prev.scrollTop + prev.clientHeight >= prev.scrollHeight - AT_BOTTOM_THRESHOLD_PX
      // An explicit bookmark/step navigation just moved the viewport: hold off
      // on any auto-scroll until its smooth animation settles, otherwise the
      // stale "was at bottom" baseline would snap
      // the chat back to the bottom mid-navigation.
      const navigationSuppressed = Date.now() < suppressAutoScrollUntilRef.current

      if (prependedOlder) {
        // Older page(s) prepended above the viewport: leave the viewport where
        // it is (useOlderHistoryLoader re-anchors it) and do not raise the
        // new-activity pill — nothing new appeared at the bottom.
      } else if (wasAtBottom && !navigationSuppressed) {
        viewport.scrollTop = viewport.scrollHeight
        lastWriteTopRef.current = viewport.scrollTop
        isAtBottomRef.current = true
      } else if (tailUnchanged) {
        // Content-identical re-merge in a fresh array: nothing new appeared
        // at the tail, so the pill must not be raised — the user simply is
        // not at the bottom (e.g. a session switch restored a saved
        // mid-transcript position and the newest-page history RPC just
        // re-merged the same rows). Consistent with the mount branch, which
        // deliberately opens pill-free, and with the ResizeObserver path,
        // which guards against the same false positive.
      } else {
        setHasNewActivity(true)
      }
    }

    // Always record the post-scroll state so the next incremental run has an
    // accurate baseline (matters after the initial force-scroll too).
    prevScrollState.current = {
      scrollTop: viewport.scrollTop,
      scrollHeight: viewport.scrollHeight,
      clientHeight: viewport.clientHeight,
    }
    // sessionId never changes within one mount (ChatArea remounts the manager
    // per session via key=), so listing it only satisfies the deps lint — it
    // cannot re-fire this effect on its own.
  }, [messages, streamingText, sessionId])

  // Live-tail re-pin on a late task-flag correction. The mount-time decision
  // above reads the in-memory taskActive flag SYNCHRONOUSLY, but the flag's
  // authoritative switch-time correctors resolve asynchronously — the fast
  // status RPC in useTaskFlagRestore, and reconcileRuntimeStatus after the
  // history merge. A session that IS running can therefore still read
  // taskActive=false at mount (a stale-false in-memory flag), take the
  // saved-position restore branch, and then never re-pin once the RPC lands —
  // leaving a running session's live tail hidden behind a stale reading
  // position and a "New activity" pill. Watch the flag: when it flips to true
  // AFTER the initial mount, mirror the mount-time running-session behavior
  // and pin to the live tail. The reverse edge (true→false — a completion /
  // pause observed while mounted) intentionally does nothing: content-growth
  // logic owns subsequent movement. Suppressed inside the bookmark/step
  // navigation window so a correction landing mid-navigation cannot abort the
  // user's explicit scroll target.
  const taskActive = useChatStore(s => (sessionId ? s.taskActive[sessionId] === true : false))
  const prevTaskActiveRef = useRef<boolean | null>(null)
  useLayoutEffect(() => {
    const prev = prevTaskActiveRef.current
    prevTaskActiveRef.current = taskActive
    // First run after mount: the layout effect above already made the
    // mount-time decision with this very flag value — nothing to correct.
    if (prev === null || prev || !taskActive) return
    if (Date.now() < suppressAutoScrollUntilRef.current) return
    scrollToBottom()
  }, [taskActive, sessionId, scrollToBottom])

  // Content-height stickiness. The auto-scroll effect above only re-runs when
  // messages/streamingText change, but the content height can keep changing
  // AFTER that commit: images decoding, async markdown/highlight layout, and —
  // the largest single jump — the auto-settle COLLAPSE of the live turn's
  // work block (Radix unmounts the collapsed CollapsibleContent). Observing
  // the transcript content wrapper (the viewport's first element child —
  // ChatHoverRegion, whose height tracks the content) catches those:
  //
  //  - GROWTH while the user was following the tail (isAtBottomRef): re-pin to
  //    the bottom; when they had scrolled up, do nothing (no jerk). This is
  //    also what keeps a restored/pinned initial position glued to the TRUE
  //    bottom as late async layout settles.
  //  - SHRINK while the user was following the tail: re-pin to the (new)
  //    bottom explicitly instead of trusting the browser's scrollTop clamp.
  //    CollapsibleBlock's collapse-reposition gate deliberately skips its
  //    header anchor for an at-bottom viewport and leaves the landing to this
  //    writer; a clamp that fails to hold (or a clamp that fired before
  //    another same-frame height change) parks the viewport past the
  //    shortened content end — an empty chat area the user must scroll out of
  //    by hand. The write is a no-op whenever the clamp already did the job
  //    (the position it targets IS the bottom); the shrink-while-scrolled-up
  //    case does nothing, mirroring the growth branch.
  useEffect(() => {
    const viewport = viewportRef.current
    const content = viewport?.firstElementChild
    if (!viewport || !content || typeof ResizeObserver === 'undefined') return
    let lastHeight = viewport.scrollHeight
    const observer = new ResizeObserver(() => {
      const height = viewport.scrollHeight
      // The suppression window (a settling navigation — see the scroll
      // handler above) also mutes this writer: a growth event landing inside
      // the window while the pre-navigation "at bottom" flag is still armed
      // (the smooth scroll has not carried the viewport away yet) would pin
      // the viewport to the bottom instantly and cancel the navigation's
      // own smooth animation — every search/bookmark step would end glued
      // to the transcript's bottom with the target row left above.
      if (
        isAtBottomRef.current &&
        Date.now() >= suppressAutoScrollUntilRef.current &&
        height !== lastHeight
      ) {
        viewport.scrollTop = viewport.scrollHeight
        lastWriteTopRef.current = viewport.scrollTop
      }
      lastHeight = height
    })
    observer.observe(content)
    return () => observer.disconnect()
  }, [])

  // Shared navigation write: scroll the block's start into view (below the
  // floating sticky user-message bar) and report the navigation to the
  // stick-to-bottom machinery exactly like every other nav source.
  const navigateTo = useCallback((target: Element) => {
    const viewport = viewportRef.current
    if (!viewport) return
    scrollBlockStartIntoView(viewport, target)
    isAtBottomRef.current = false
    suppressAutoScrollUntilRef.current = Date.now() + NAVIGATION_SUPPRESS_MS
    armSuppressExpiry()
  }, [armSuppressExpiry])

  // Search-mark landing: center the ACTIVE inline mark (browser-find
  // semantics) and report the navigation like every other nav source. The
  // row-start landing (navigateTo) stays the fallback for surfaces that carry
  // no rendered mark (see the scrollToMatch registration below).
  const navigateToMark = useCallback((mark: Element) => {
    const viewport = viewportRef.current
    if (!viewport) return
    scrollMarkCenterIntoView(viewport, mark)
    isAtBottomRef.current = false
    suppressAutoScrollUntilRef.current = Date.now() + NAVIGATION_SUPPRESS_MS
    armSuppressExpiry()
  }, [armSuppressExpiry])

  // Collapsed-reveal loop: Radix unmounts collapsed CollapsibleContent, so an
  // anchor inside ANY collapsed block — a TurnWorkBlock fold, a plan/subagent
  // card body, or a chain of both — has no DOM node yet. The turnWorkOwners
  // registry maps the key to the revealId of the block that will mount it;
  // each hop opens that block and re-scans. A mounting card OVERWRITES the
  // mapping with its own revealId (the turnWorkOwners restore chain), so a
  // fold → card → child chain peels one layer per hop. Bounded: a few hops,
  // a silent stop when no live block owns the key, the session-switch
  // detach check (a stale loop abandons instead of scrolling a detached
  // node), and the navigation-supersede check (a newer navigation kills the
  // loop mid-chain).
  const MAX_REVEAL_HOPS = 5
  const revealThenFind = useCallback((key: string, find: (viewport: HTMLElement) => Element | null, land: (anchor: Element) => void, modeGate: (() => boolean) | null = null) => {
    const viewport = viewportRef.current
    if (!viewport) return
    // Supersede guard for the hop loop itself: the generation captured here
    // covers the whole chain of rAF-deferred steps, so a newer navigation
    // (another search match, a bookmark/step landing, an oversized-block nav
    // — every source bumps navGenerationRef via its entry bump or
    // armSuppressExpiry) silently kills this loop. Without the check the
    // stale loop would keep peeling the OLD key's collapsible chain after
    // the user's latest navigation moved elsewhere (the landing's own
    // generation guard below comes too late to stop the intermediate opens).
    const generation = navGenerationRef.current
    const target = find(viewport)
    if (target) {
      land(target)
      return
    }
    let hops = 0
    const step = (): void => {
      if (navGenerationRef.current !== generation) return
      // Optional per-hop activity gate: the search path passes one keyed on
      // the input mode — a reveal chain must not keep unfolding collapsibles
      // after the user left search mode (Escape / segment switch), when no
      // navigation is left to serve. Bookmark/step navigation passes no
      // gate: it legitimately runs in chat mode.
      if (modeGate && !modeGate()) return
      const vp = viewportRef.current
      if (!vp || vp !== viewport) return
      const a = find(vp)
      if (a) {
        land(a)
        return
      }
      if (hops >= MAX_REVEAL_HOPS) return
      const revealId = turnWorkOwners.get(key)
      if (!revealId) return
      hops++
      collapsibleRegistry.get(revealId)?.(true)
      requestAnimationFrame(() => {
        requestAnimationFrame(step)
      })
    }
    step()
  }, [])

  // Expand-then-retry fallback for anchors that the DOM scan misses; see
  // {@link revealThenFind} for the collapse-chain mechanics.
  const navigateWithCollapsedReveal = useCallback((key: string, find: (viewport: HTMLElement) => Element | null) => {
    // Entry bump (mirrors scrollToMatchFn): THIS navigation supersedes any
    // in-flight navigation wait of the other paths. A mark-wait poll started
    // by an older scrollToMatch captured the pre-bump generation — without
    // this increment it survives until a LANDING bump, and when its awaited
    // mark mounts first it lands instead, its own navigateToMark bump killing
    // this reveal loop mid-chain (the bookmark/step click strands between
    // collapsibles). The reveal loop below captures the already-bumped value.
    ++navGenerationRef.current
    revealThenFind(key, find, navigateTo)
  }, [revealThenFind, navigateTo])

  // Register scroll-to-step callback
  useEffect(() => {
    const scrollToStepFn = (stepId: string) => {
      navigateWithCollapsedReveal(stepId, (viewport) => {
        // Step ids originate from LLM-authored declare_plan payloads and can
        // contain selector metacharacters (quotes, backslashes) — escape the
        // id before interpolating it into the attribute selector, or the
        // querySelectorAll call throws a SyntaxError DOMException and the
        // navigation silently dies inside the click handler.
        const elements = viewport.querySelectorAll(`[data-step-id="${cssEscape(stepId)}"]`)
        return elements[elements.length - 1] ?? null
      })
    }
    setScrollToStep(scrollToStepFn)
    return () => setScrollToStep(null)
  }, [setScrollToStep, navigateWithCollapsedReveal])

  // Register scroll-to-bookmark callback. A bookmark key can contain
  // arbitrary characters (plan step ids, tool ids), so the match goes through
  // the getAttribute scan in findBookmarkAnchor (see there). The block-start
  // scroll accounts for the floating sticky user-message bar covering the
  // scrollport top.
  useEffect(() => {
    const scrollToBookmarkFn = (key: string) => {
      navigateWithCollapsedReveal(key, (viewport) => findBookmarkAnchor(viewport, key))
    }
    setScrollToBookmark(scrollToBookmarkFn)
    return () => setScrollToBookmark(null)
  }, [setScrollToBookmark, navigateWithCollapsedReveal])

  // Register scroll-to-search-match callback. The chat search navigates by
  // itemKey — the same key space as the bookmark ids the rows render — but
  // unlike the bookmark navigation it lands on the ACTIVE INLINE MARK inside
  // the row (browser-find semantics): a tall tool/plan row scrolled to its
  // start leaves the highlighted token below the fold, and "1 of N" without
  // a visible hit is exactly the failure mode this fixes. The mark appears
  // only after React mounts the highlighted render — a markdown re-parse
  // (streaming re-run lag), a collapsible body mount (the item's card is
  // collapsed by default; ToolCard latches it open via collapsibleRegistry
  // under the same key), or a truncation fold. So after the anchor is on
  // screen the wait is a bounded rAF poll (SEARCH_MARK_WAIT_MS) that falls
  // back to the row-start scroll — the pre-mark behavior — when the mark
  // never shows up (a match on a surface without inline marks, or a
  // horizontally clipped container the CSS cannot light up). Collapsed
  // TurnWorkBlock owners reveal exactly like the bookmark path first.
  const SEARCH_MARK_WAIT_MS = 2000
  useEffect(() => {
    const scrollToMatchFn = (key: string) => {
      // Supersedes any in-flight navigation of this path: the mark-wait poll
      // started below captures this generation and abandons silently once
      // the counter has moved on.
      const generation = ++navGenerationRef.current
      const viewport = viewportRef.current
      if (!viewport) return

      const landOnAnchor = (anchor: Element): void => {
        // A newer scrollToMatch superseded this navigation: exit silently —
        // no landing on the outdated anchor. The early-out below (and the
        // registry nudge) run BEFORE the poll, whose own generation guard
        // comes too late for them.
        if (navGenerationRef.current !== generation) return
        // Corpus early-out: the poll below exists to wait out an async
        // HIGHLIGHTED render (markdown re-parse, fold expansion) of a
        // document the search corpus says HOLDS matches for this item. When
        // the last run recorded no matches for the key (an empty store, a
        // mark-less-surface match racing a re-run), no mark can ever mount
        // here — fall back to the row start immediately instead of burning
        // the poll budget.
        if ((useSearchStore.getState().countsByItem.get(key) ?? 0) === 0) {
          navigateTo(anchor)
          return
        }
        // No synchronous mark landing either: handleNavigate mutates the
        // search store and calls this callback BEFORE React commits the
        // re-render, so the DOM still holds the PREVIOUS occurrence's active
        // mark — landing on it centers the old hit whenever prev/next stays
        // inside one long row. The poll below runs after that commit and
        // finds the NEW mark. The registry nudge opens an item-hosted
        // collapsible (tool card body) the awaited mark may sit behind.
        collapsibleRegistry.get(key)?.(true)
        const deadline = Date.now() + SEARCH_MARK_WAIT_MS
        // Located row anchor, cached across frames: while it stays connected
        // the getAttribute scan (findBookmarkAnchor) is skipped; only a
        // mid-poll unmount of the row (the transcript re-rendering around
        // the awaited highlighted render) triggers a rescan.
        let rowAnchor: Element | null = null
        const poll = (): void => {
          // A newer scrollToMatch superseded this poll: exit silently — no
          // landing on the outdated anchor, no deadline fallback either.
          if (navGenerationRef.current !== generation) return
          // Search mode left (Escape / segment switch): the marks are gone,
          // so no active mark can ever mount — waiting out the poll would
          // burn its whole budget and then fire the deadline fallback,
          // scrolling to a match the user already walked away from.
          if (useInputModeStore.getState().mode !== 'search') return
          const vp = viewportRef.current
          // Session switch remounts the manager and swaps viewportRef — a
          // stale poll abandons instead of scrolling a detached node.
          if (!vp || vp !== viewport) return
          if (!rowAnchor || !rowAnchor.isConnected) rowAnchor = findBookmarkAnchor(vp, key)
          const a = rowAnchor ?? anchor
          // Prefer the LAST active mark in the row: surfaces that render one
          // corpus field twice (a failed step's error — truncated header
          // suffix + full body copy) mount two active marks, and the body
          // copy is the intended landing (the header suffix clips under its
          // truncate). Single-mark rows are unaffected.
          const activeMarks = a.querySelectorAll(ACTIVE_MARK_SELECTOR)
          const m = activeMarks.length > 0 ? activeMarks[activeMarks.length - 1] : null
          // The `?? anchor` fallback above can hand back the CAPTURED anchor
          // after its row unmounted mid-poll (the transcript re-rendered
          // around the awaited highlighted render) — navigating a detached
          // node (its zeroed rects, or the orphaned subtree's stale mark)
          // scrolls against nothing and can jump the viewport to the top.
          // Both nodes must be LIVE for a mark landing (issue #6); a detached
          // pair falls through to the deadline, whose own isConnected guard
          // abandons the landing.
          if (m && m.isConnected && a.isConnected) {
            navigateToMark(m)
            return
          }
          if (Date.now() >= deadline) {
            // The `?? anchor` fallback above can hand back the CAPTURED
            // anchor after its row unmounted mid-poll (the transcript re-
            // rendered around the awaited highlighted render) — navigateTo
            // on a detached node scrolls against zeroed rects. A connected
            // anchor (fresh or still mounted) lands as before; a detached
            // one abandons: there is nothing on screen to scroll to, and a
            // re-run re-navigates on its own.
            if (!a.isConnected) return
            navigateTo(a)
            return
          }
          requestAnimationFrame(poll)
        }
        requestAnimationFrame(poll)
      }

      const anchor = findBookmarkAnchor(viewport, key)
      if (anchor) {
        landOnAnchor(anchor)
        return
      }
      // Collapsed owner chain (fold → card → child): peel one collapsible
      // layer per hop, then land (see {@link revealThenFind}). The mode gate
      // stops the chain the moment search mode is left — the latches it
      // opens are search-scoped.
      revealThenFind(key, (vp) => findBookmarkAnchor(vp, key), landOnAnchor, () => useInputModeStore.getState().mode === 'search')
    }
    setScrollToMatch(scrollToMatchFn)
    return () => setScrollToMatch(null)
  }, [setScrollToMatch, navigateTo, navigateToMark, revealThenFind])

  return (
    <div className="flex-1 min-w-0 overflow-auto custom-scrollbar" ref={scrollRef}>
      {children}
      {/* Single sticky bottom stack for the transcript's floating controls.
       * The wrapper is the only sticky element (bottom-2), centered via
       * flexbox — no per-child sticky positioning, so the banner and the
       * block-overflow toolbar can never overlap each other. Children stack
       * vertically (flex-col, gap in the token scale) above the bottom edge.
       * `pointer-events-none` keeps the invisible wrapper's full row from
       * blocking transcript interactions; each interactive child re-enables
       * pointer events on itself. The sticky bottom overlay is NOT a
       * [data-sticky-user-message] bar, so scrollBlockStartIntoView's
       * top-overlay compensation is unaffected. */}
      <div className="sticky bottom-2 left-1/2 z-10 -translate-x-1/2 pointer-events-none flex w-fit flex-col items-center gap-1">
        <ChatNewActivityBanner
          hasNewActivity={hasNewActivity && !isAtBottomRef.current}
          scrollToBottom={scrollToBottom}
        />
        {/* AC #4 (issue #55): the toolbar is chrome FOR oversized expanded
         * blocks — it disappears entirely when no expanded block overflows
         * the viewport (empty session, all collapsed, or every open block
         * fits one screen). `hasOversizedBlock` covers existence anywhere in
         * the transcript, so navigation to an off-screen oversized block
         * remains available while any exists. */}
        {blockNav.hasOversizedBlock && <ChatBlockOverflowToolbar nav={blockNav} />}
      </div>
    </div>
  )
}
