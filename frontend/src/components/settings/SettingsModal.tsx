import {
  Dialog,
  DialogContent,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { useSettingsStore } from '@/stores/settingsStore'
import { useExperimentalStore } from '@/stores/experimentalStore'
import { useAutonomyStore } from '@/stores/autonomyStore'
import { useIndexingSettingsStore } from '@/stores/indexingSettingsStore'
import { useModelProfilesGateStore } from '@/stores/modelProfilesGateStore'
import { useWebviewGpuStore } from '@/stores/webviewGpuStore'
import { ConfigWarningBanner } from './ConfigWarningBanner'
import { LogLevelSelector } from './LogLevelSelector'
import { ThemeSelector } from './ThemeSelector'
import { TabsSettings } from './TabsSettings'
import { isWebTransport } from '@/api/runtime'
import { UIScaleSelector } from './UIScaleSelector'
import { FontSettings } from './FontSettings'
import { ProxySettings } from './ProxySettings'
import { SoundSettings } from './SoundSettings'
import { SystemNotificationSettings } from './SystemNotificationSettings'
import { TraySettings } from './TraySettings'
import { PromptSuggestionsSettings } from './PromptSuggestionsSettings'
import { ResearchSpecsSettings } from './ResearchSpecsSettings'
import { SessionStatsSettings } from './SessionStatsSettings'
import { AnswerPresentationSettings } from './AnswerPresentationSettings'
import { WebAccessSettings } from './WebAccessSettings'
import { DiagnosticsSettings } from './DiagnosticsSettings'
import { WebviewGpuPolicySettings } from './WebviewGpuPolicySettings'
import { LLMSettings } from './LLMSettings'
import { ModelProfilesSettings } from './ModelProfilesSettings'
import { SearchSettings } from './SearchSettings'
import { CapabilitiesSettings } from './CapabilitiesSettings'
import { SecuritySettings } from './SecuritySettings'
import { UpdateSettings } from './UpdateSettings'
import { ExperimentalSettings } from './ExperimentalSettings'
import { Settings, Palette, Brain, Search, Shield, Info, Component, AlertTriangle, X, Gauge, Globe } from 'lucide-react'
import { useState, useEffect, useRef, useCallback, useMemo } from 'react'
import { hasDefaultModel } from '@/api/config'
import { matchedTabs, searchUnits, type SettingsSearchFlags } from '@/lib/settingsSearch'
import { SettingsSearchProvider } from './search/SettingsSearchContext'
import { SettingsSearchInput } from './search/SettingsSearchInput'
import { SettingsSearchEmptyState } from './search/SettingsSearchEmptyState'
import { HighlightedText } from './search/HighlightedText'
import { SETTINGS_SEARCH_UNITS, type SettingsSearchTabId } from './search/settingsSearchUnits'
// The canonical app mark — the very same SVG Wails derives the bundled
// appicon.png from, imported by URL so the About artwork can never drift
// from the real icon. Served by the dev server via server.fs.allow in
// vite.config.ts; hashed into dist/assets by production builds.
import appIconUrl from '../../../../build/appicon.svg'

/**
 * Shared classes for every tab's scroll container. `pr-2` keeps a small
 * horizontal gutter between the scrolling content and the app-wide
 * `.custom-scrollbar` scrollbar, which otherwise sits flush against the
 * text and visually merges with it. `min-w-0` lets the column shrink inside
 * the horizontal flex row (nav + content) instead of overflowing it.
 */
const TAB_CONTENT_CLASS = 'overflow-y-auto min-h-0 min-w-0 custom-scrollbar pr-2'

/**
 * Left section nav (the vertical `TabsList`). The shared `TabsList` /
 * `TabsTrigger` chrome is a filled, rounded track with a raised active pill —
 * not what a quiet sidebar index wants. So the list drops the track entirely
 * (`bg-transparent p-0`) and opens up the vertical rhythm (`gap-3`), while the
 * per-trigger `TAB_TRIGGER_CLASS` below strips the state-dependent
 * background/shadow chrome and the 1px frame so the entries sit directly on
 * the dialog surface.
 */
const TAB_LIST_CLASS =
  'h-fit w-44 shrink-0 flex-col items-stretch justify-start gap-3 bg-transparent p-0'

/**
 * One entry in the left section nav. Beyond dropping the pill chrome, the
 * active/inactive text colors are swapped: inactive entries keep the
 * full-contrast foreground (the former active color) and the active entry
 * recedes to a muted tone (the former inactive color), distinguished by its
 * bold weight (`data-[state=active]:font-bold`) rather than by color. Labels
 * are uppercased at the trigger level so the `text-xs` span inherits it.
 *
 * `border-0` removes the shared trigger's 1px frame. The base trigger already
 * requests `border-transparent`, but that color utility cannot win here:
 * index.css ships an UNLAYERED `* { border-color: var(--color-border) }` rule,
 * and in CSS cascade layers an unlayered declaration outranks a layered one
 * regardless of specificity — so Tailwind's layered `border-transparent` is
 * overridden and the frame paints in the theme border color. Zeroing the
 * border WIDTH is what actually removes it (no unlayered rule touches
 * border-width). The hover background highlight (`hover:bg-muted/50`,
 * inherited from the shared trigger) is intentionally left intact.
 */
const TAB_TRIGGER_CLASS = [
  'flex-initial h-auto min-w-0 gap-2 uppercase border-0',
  'text-foreground dark:text-foreground',
  'data-[state=active]:bg-transparent data-[state=active]:text-foreground/60',
  'dark:data-[state=active]:bg-transparent dark:data-[state=active]:text-muted-foreground',
  'data-[state=active]:font-bold',
  'group-data-[variant=default]/tabs-list:data-[state=active]:shadow-none',
].join(' ')

/**
 * Corpus unit ids behind blocks that render more than one searchable
 * surface: such a block shows while ANY of its ids matched, so a query
 * hitting an inner row ("bypass" → proxy-bypass-list) still reveals the
 * whole block it configures. Single-unit blocks gate on their id directly.
 */
const HTTP_PROXY_UNIT_IDS = [
  'general:http-proxy',
  'general:use-proxy',
  'general:proxy-url',
  'general:proxy-bypass-list',
  'general:proxy-tls-cert-dir',
] as const
const SCALE_AND_FONTS_UNIT_IDS = ['appearance:ui-scale', 'appearance:fonts'] as const
const ABOUT_UPDATES_UNIT_IDS = ['about:updates', 'about:check-automatically'] as const

export function SettingsModal() {
  const open = useSettingsStore((s) => s.open)
  const activeTab = useSettingsStore((s) => s.activeTab)
  const closeSettings = useSettingsStore((s) => s.closeSettings)
  const setActiveTab = useSettingsStore((s) => s.setActiveTab)
  // The master experimental switch — the Session Statistics and Web Access
  // blocks on the General tab are part of its gate scope (read reactively, so
  // flipping the switch in ExperimentalSettings hides/reveals the blocks
  // without a reload).
  const experimentalEnabled = useExperimentalStore((s) => s.enabled)
  // The four store-backed render-guard facts behind the corpus gates: the
  // Silent-mode policies card (Security), the indexing rows (Search), the
  // Active profile picker (Model Profiles) and the Webview GPU acceleration
  // block (General). All four stores are startup-hydrated; their Settings
  // tabs re-sync them through authoritative reads (autonomy, webview GPU)
  // and confirmed saves (all four), so the search re-gates live when a
  // posture flips, an indexing switch toggles or a webview GPU choice
  // lands; the render guards stay beside their matchesUnit calls for the
  // transient in-flight window (an optimistic toggle, or a config still
  // loading).
  const autonomyModeSilent = useAutonomyStore((s) => s.autonomy_mode === 'silent')
  const indexingEnabled = useIndexingSettingsStore((s) => s.enabled)
  const modelProfilesEnabled = useModelProfilesGateStore((s) => s.enabled)
  // The webview GPU availability rides the same store the section reads —
  // a single authoritative answer (the backend RPC's linux||windows union)
  // behind both the search corpus gate and the render gate.
  const webviewGpuAvailable = useWebviewGpuStore((s) => s.info?.available ?? false)
  const [bannerRefreshKey, setBannerRefreshKey] = useState(0)
  // One banner refresher shared by every writer that can move the
  // config-load-warning channel: the LLM saves (handleSettingsSaved) and the
  // Web Access control RPCs (ADR-102 — the banner follows the live section).
  const refreshBanner = useCallback(() => setBannerRefreshKey((k) => k + 1), [])
  const [closeBlocked, setCloseBlocked] = useState(false)
  const [checkingClose, setCheckingClose] = useState(false)
  const [currentDefaultModel, setCurrentDefaultModel] = useState('')
  const checkingRef = useRef(false)
  const prevOpenRef = useRef(open)

  // Settings search state. The modal sits above its own provider, so it
  // derives the matched ids and tabs locally for the nav triggers and the
  // tab auto-switch; the provider below re-derives the same set for the
  // content blocks' per-unit gates and the label highlighting.
  const [query, setQuery] = useState('')
  const searchFlags = useMemo<SettingsSearchFlags>(
    () => ({
      experimentalEnabled,
      webTransport: isWebTransport(),
      webviewGpuAvailable,
      autonomyModeSilent,
      indexingEnabled,
      modelProfilesEnabled,
    }),
    [experimentalEnabled, webviewGpuAvailable, autonomyModeSilent, indexingEnabled, modelProfilesEnabled],
  )
  const matchedIds = useMemo(
    () => searchUnits(query, SETTINGS_SEARCH_UNITS, searchFlags),
    [query, searchFlags],
  )
  const matchedTabList = useMemo(
    () => matchedTabs(SETTINGS_SEARCH_UNITS, matchedIds) as SettingsSearchTabId[],
    [matchedIds],
  )
  const matchesUnit = useCallback((id: string) => matchedIds.has(id), [matchedIds])
  const matchesAny = useCallback((ids: readonly string[]) => ids.some(matchesUnit), [matchesUnit])
  const noSettingsMatch = query.trim() !== '' && matchedTabList.length === 0

  // The LLM tab's last save rejection (surfaced by LLMSettings): the draft
  // diverges from the persisted config while it is set. Declared before the
  // open-transition effect below, which arms the warn gate from it.
  const [llmSaveError, setLlmSaveError] = useState<string | null>(null)

  useEffect(() => {
    if (open && !prevOpenRef.current) {
      refreshBanner()
      setCloseBlocked(false)
      // Pessimistically reset the cached default so the close fast-path can't
      // fire on a stale value left over from a previous open. LLMSettings
      // remounts on open and its loadConfig reports the effective default via
      // onDefaultModelChange, repopulating this before the user can act.
      setCurrentDefaultModel('')
      setCloseBlockCause('no-default')
      // The seen/consumed counters reset with the session, EXCEPT when a
      // save failure carried over from the previous session (reported after
      // close by the unmount flush and kept for visibility): it must WARN
      // on the fresh session's first close instead of falling through the
      // stale-error arm straight into the discard branch — a silent discard
      // there would cancel a legitimate pending edit of THIS session.
      saveFailConsumedRef.current = 0
      saveFailSeenRef.current = llmSaveError ? 1 : 0
      // The gate arms' discard flag re-arms with the session too: a fresh
      // open always warns on its first blocked close.
      gateDiscardArmedRef.current = false
      // The LLM tab's load state resets with it: a fresh open re-derives it
      // from the remounted LLMSettings' load.
      setLlmLoadState('pending')
    } else if (!open && prevOpenRef.current) {
      // A fresh open must start from an empty search box, so the query dies
      // with the dialog rather than surviving into the next open.
      setQuery('')
    }
    prevOpenRef.current = open
  }, [open, refreshBanner, llmSaveError])

  // While a query narrows the nav, a filtered-out active tab moves to the
  // first tab the query still reaches; a query reaching nothing leaves the
  // tab alone (the empty state replaces the content column instead).
  useEffect(() => {
    if (matchedTabList.length === 0 || matchedTabList.includes(activeTab)) return
    const firstMatched = matchedTabList[0]
    if (firstMatched !== undefined) setActiveTab(firstMatched)
  }, [matchedTabList, activeTab, setActiveTab])

  const [llmLoadState, setLlmLoadState] = useState<'pending' | 'loaded' | 'failed'>('pending')
  // Which blocking arm tripped the close guard — the banner must not claim
  // "not configured" when a default exists and the change is merely held.
  const [closeBlockCause, setCloseBlockCause] = useState<'no-default' | 'held-change' | 'save-failed'>('no-default')

  const handleDefaultModelChange = useCallback((model: string) => {
    setCurrentDefaultModel(model)
    if (model && closeBlockCause !== 'save-failed') {
      setCloseBlocked(false)
      // The remedy (a valid default) unlocked the close: disarm the gate
      // arms' discard flag too — a stale armed flag would let the FIRST
      // close of a LATER held-change episode silently discard instead of
      // warning first.
      gateDiscardArmedRef.current = false
    }
  }, [closeBlockCause])

  const handleSettingsSaved = useCallback(() => {
    refreshBanner()
    // A save can REMOVE the default (provider/model deletion), so we cannot
    // blindly clear closeBlocked. But a save that PRESERVES a valid default
    // should not leave a stale "default not configured" banner on screen: if
    // local UI state already has a model, clear the block defensively. The
    // valid-default case is also reported through handleDefaultModelChange
    // (fired with a non-empty model), and close-block correctness is
    // ultimately driven by the authoritative hasDefaultModel re-check in
    // handleOpenChange.
    if (currentDefaultModel) {
      setCloseBlocked(false)
    }
  }, [currentDefaultModel, refreshBanner])

  // How many save rejections the host has seen vs how many the warn-once
  // gate has consumed: a new rejection (seen > consumed) re-arms the warning
  // even without an intervening successful save, and identical-text
  // rejections still get their own cycle (keyed on count, not message).
  // llmSaveError persists across dialog sessions (cleared only by a
  // successful save or an explicit discard) so a failure reported after
  // close is visible on the next open.
  const saveFailSeenRef = useRef(0)
  const saveFailConsumedRef = useRef(0)
  // The held-change/no-default arms mirror the save-failed arm's warn-once
  // contract: the first close explains and blocks, the second is the
  // explicit discard. Without it, an arm whose remedy is unsatisfiable (no
  // enabled model left to pick) would trap the app behind a modal veto.
  const gateDiscardArmedRef = useRef(false)
  const saveControlsRef = useRef<{ beginDiscard: () => void } | null>(null)
  const handleSaveControls = useCallback((controls: { beginDiscard: () => void } | null) => {
    saveControlsRef.current = controls
  }, [])
  const handleSaveErrorReport = useCallback((message: string | null) => {
    setLlmSaveError(message)
    if (message !== null) saveFailSeenRef.current += 1
  }, [])

  const handleOpenChange = useCallback(async (isOpen: boolean) => {
    if (!isOpen) {
      // The LLM tab failed to load its config: the draft default is UNKNOWN,
      // not empty — the held-change block below cannot distinguish them, so
      // fail open (mirroring the probe-error fail-open below) and keep the
      // failure state's "reopen the settings dialog to retry" instruction
      // followable.
      if (llmLoadState === 'failed') {
        setCloseBlocked(false)
        closeSettings()
        return
      }
      // A surfaced save rejection means the draft diverges from the
      // persisted config: warn once per distinct rejection (the host's
      // save-failed banner above shows the standing error), then let the
      // next close act as the explicit discard (which arms the sync
      // discard handle).
      if (llmSaveError) {
        if (saveFailConsumedRef.current < saveFailSeenRef.current) {
          saveFailConsumedRef.current = saveFailSeenRef.current
          setCloseBlockCause('save-failed')
          setCloseBlocked(true)
          setActiveTab('llm')
          setQuery('')
          return
        }
        setCloseBlockCause('save-failed')
        // The explicit discard arms the sync discard handle in the same
        // commit (cancels the retained retry snapshot AND disables all
        // later queue/flush attempts, so the dialog's exit-animation window
        // cannot re-persist the discarded change) and clears the persistent
        // error banner.
        saveControlsRef.current?.beginDiscard()
        setLlmSaveError(null)
        setCloseBlocked(false)
        closeSettings()
        return
      }
      // Fast path: the draft default is non-empty — allow close immediately.
      // An empty draft default takes the guarded path below.
      if (currentDefaultModel) {
        setCloseBlocked(false)
        closeSettings()
        return
      }
      // Guard against concurrent close checks.
      if (checkingRef.current) return
      checkingRef.current = true
      setCheckingClose(true)
      try {
        const hasDefault = await hasDefaultModel()
        // Block when no persisted default exists, or when the LLM tab HAS
        // loaded and its draft reports no default — the latter means the
        // dialog holds an unpersisted deletion/toggle that closing would
        // silently discard. A pending load (the LLM tab never visited) keeps
        // the pre-existing probe verdict: the draft is unknown, not held.
        if (!hasDefault || (llmLoadState === 'loaded' && !currentDefaultModel)) {
          // An honest banner per arm: nothing configured anywhere vs a held
          // unsaved change the close would discard. The second close is the
          // explicit discard — both arms are safe to discard (a held change
          // can never persist without a valid default: the backend rejects
          // it; the no-default arm means nothing is configured anywhere) —
          // otherwise an unsatisfiable remedy would trap the app behind the
          // modal veto.
          const cause = hasDefault && llmLoadState === 'loaded' && !currentDefaultModel ? 'held-change' : 'no-default'
          if (gateDiscardArmedRef.current) {
            gateDiscardArmedRef.current = false
            setCloseBlockCause(cause)
            setCloseBlocked(false)
            closeSettings()
            return
          }
          gateDiscardArmedRef.current = true
          setCloseBlockCause(cause)
          setCloseBlocked(true)
          setActiveTab('llm')
          // The forced tab must land on a visible nav entry: a live query
          // could have moved the selection onto a filtered tab, so it is
          // cleared together with the switch.
          setQuery('')
          return
        }
        gateDiscardArmedRef.current = false
      } catch {
        // If config is unavailable, allow close.
      } finally {
        checkingRef.current = false
        setCheckingClose(false)
      }
      setCloseBlocked(false)
      closeSettings()
    }
  }, [closeSettings, currentDefaultModel, llmLoadState, llmSaveError, setActiveTab])

  return (
    <Dialog open={open} onOpenChange={handleOpenChange}>
      <DialogContent
        className="sm:max-w-[800px] h-[calc(var(--ui-vh)*0.8)] flex flex-col overflow-hidden"
        showCloseButton={false}
        // No DialogDescription in this panel; opt out explicitly so Radix
        // does not warn about the missing description (and does not point
        // aria-describedby at a non-existent node).
        aria-describedby={undefined}
      >
        <DialogHeader className="flex flex-row items-center justify-between">
          <DialogTitle>Settings</DialogTitle>
          <button
            title="Close"
            onClick={() => handleOpenChange(false)}
            disabled={checkingClose}
            className="rounded-xs opacity-70 transition-opacity hover:opacity-100 focus:outline-none disabled:opacity-50"
            aria-label="Close"
          >
            {checkingClose ? (
              <div className="size-4 animate-spin rounded-full border-2 border-primary border-t-transparent" />
            ) : (
              <X className="size-4" />
            )}
          </button>
        </DialogHeader>

        {closeBlocked && (
          <div className="flex items-start gap-2 rounded-md bg-destructive/10 border border-destructive/20 p-3 text-sm">
            <AlertTriangle className="h-4 w-4 text-destructive flex-shrink-0 mt-0.5" />
            <span className="text-destructive font-medium">
              {closeBlockCause === 'held-change'
                ? 'The default model is unset or no longer valid — pick an enabled model, or click Close again to discard unsaved changes.'
                : closeBlockCause === 'save-failed'
                  ? 'The LLM configuration could not be saved — review the error above, or click Close again to discard unsaved changes.'
                  : 'Default model is not configured. Configure a provider and pick a model, or click Close again to skip onboarding.'}
            </span>
          </div>
        )}

        {/* A save rejection's standing surface: reported while the dialog is
            closed (unmount flush) it persists here across sessions, and it
            stays visible during a save-failed close block — the warn banner
            says "review the error above", so the message must be on screen
            in the blocked state too. Cleared only by a successful save or
            the explicit discard. */}
        {llmSaveError && (
          <div className="flex items-start gap-2 rounded-md bg-destructive/10 border border-destructive/20 p-3 text-sm">
            <AlertTriangle className="h-4 w-4 text-destructive flex-shrink-0 mt-0.5" />
            <span className="text-destructive">Saving the LLM configuration failed: {llmSaveError}</span>
          </div>
        )}

        {/* The dialog's own `gap-4` spaces the children, so the banner needs
            no extra margins; it spans the full width above the nav + content
            row. */}
        <ConfigWarningBanner refreshKey={bannerRefreshKey} />

        {/* The provider carries the live query into every settings block
            the Tabs area renders (label highlighting, per-unit content
            gates); DialogHeader and the banners above stay outside it. */}
        <SettingsSearchProvider
          query={query}
          units={SETTINGS_SEARCH_UNITS}
          flags={searchFlags}
        >
          <Tabs
            value={activeTab}
            onValueChange={(v) => setActiveTab(v as typeof activeTab)}
            orientation="vertical"
            className="mt-4 flex-1 flex-row gap-4 overflow-hidden min-h-0"
          >
            {/* The left column stacks the search box over the nav list; a
                tab trigger renders only while the query reaches at least
                one of its units (an empty query reaches all eight). */}
            <div className="flex shrink-0 flex-col gap-2">
              <SettingsSearchInput query={query} onChange={setQuery} />
              <TabsList className={TAB_LIST_CLASS}>
                {matchedTabList.includes('general') && (
                  <TabsTrigger value="general" className={TAB_TRIGGER_CLASS}>
                    <Settings className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="General" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('appearance') && (
                  <TabsTrigger value="appearance" className={TAB_TRIGGER_CLASS}>
                    <Palette className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="Appearance" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('llm') && (
                  <TabsTrigger value="llm" className={TAB_TRIGGER_CLASS}>
                    <Brain className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="LLM" />
                    </span>
                  </TabsTrigger>
                )}
                {/* Model Profiles is a first-class settings tab, independent of the
                    experimental-features switch (that gate covers E2S and the
                    Session Statistics block — not Model Profiles). */}
                {matchedTabList.includes('model-profiles') && (
                  <TabsTrigger value="model-profiles" className={TAB_TRIGGER_CLASS}>
                    <Gauge className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="Model Profiles" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('search') && (
                  <TabsTrigger value="search" className={TAB_TRIGGER_CLASS}>
                    <Search className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="Search" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('capabilities') && (
                  <TabsTrigger value="capabilities" className={TAB_TRIGGER_CLASS}>
                    <Component className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="Capabilities" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('security') && (
                  <TabsTrigger value="security" className={TAB_TRIGGER_CLASS}>
                    <Shield className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="Security" />
                    </span>
                  </TabsTrigger>
                )}
                {matchedTabList.includes('about') && (
                  <TabsTrigger value="about" className={TAB_TRIGGER_CLASS}>
                    <Info className="h-4 w-4" />
                    <span className="text-xs">
                      <HighlightedText text="About" />
                    </span>
                  </TabsTrigger>
                )}
              </TabsList>
            </div>

            {noSettingsMatch ? (
              <SettingsSearchEmptyState />
            ) : (
              <>
                <TabsContent value="general" className={TAB_CONTENT_CLASS}>
                  <div className="space-y-6">
                    {/* Experimental Features leads the tab: the master switch that
                        gates later blocks (Session Statistics, Web Access) reads
                        best before the settings it controls. */}
                    {matchesUnit('general:experimental-features') && <ExperimentalSettings />}
                    {matchesUnit('general:log-level') && <LogLevelSelector />}
                    {/* Diagnostics groups with Log Level — the two observability
                        controls. A support action that renders on every host and
                        transport: the RPC writes a bundle in No Project too, so
                        it needs no gate but its corpus unit. */}
                    {matchesUnit('general:diagnostics') && <DiagnosticsSettings />}
                    {matchesUnit('general:sound-notifications') && <SoundSettings />}
                    {matchesUnit('general:system-notifications') && <SystemNotificationSettings />}
                    {matchesUnit('general:tray') && <TraySettings />}
                    {matchesUnit('general:prompt-suggestions') && <PromptSuggestionsSettings />}
                    {matchesUnit('general:sidebar-research-specs') && <ResearchSpecsSettings />}
                    {/* Session Statistics is an experimental surface: rendered only
                        while the master experimental switch is on. The toggle itself
                        stays off by default and gates DISPLAY only — the counters
                        are always collected. Gated here (not inside the component)
                        so the whole block disappears with the switch. The search
                        gate intersects it: the block also needs its corpus unit. */}
                    {experimentalEnabled && matchesUnit('general:session-statistics') && (
                      <SessionStatsSettings />
                    )}
                    {/* Answer Presentation is an experimental surface, gated on
                        the master switch like Session Statistics above (the
                        Service-models-block visibility pattern): the own gate
                        defaults off, and the EFFECTIVE gate is the conjunction
                        with this switch. Gated here (not inside the component)
                        so the whole block disappears with the switch. */}
                    {experimentalEnabled && matchesUnit('general:answer-presentation') && (
                      <AnswerPresentationSettings />
                    )}
                    {matchesUnit('general:webview-gpu-acceleration') && <WebviewGpuPolicySettings />}
                    {matchesAny(HTTP_PROXY_UNIT_IDS) && (
                      <div>
                        <h3 className="flex items-center gap-2 text-sm font-medium mb-3">
                          <Globe className="h-4 w-4 text-muted-foreground" />
                          <HighlightedText text="HTTP Proxy" />
                        </h3>
                        <ProxySettings />
                      </div>
                    )}
                    {/* Web Access is an experimental surface, gated on the master
                        switch like Session Statistics — and a DESKTOP-window control:
                        in the web transport the control RPCs are unreachable from a
                        tab (ADR-101 isolation), so the section would only ever
                        render its "Status unavailable" state. Gated here (not inside
                        the component) so the whole block disappears with the
                        switch, and intersected with the search unit like the rest. */}
                    {/* ADR-102: every successful transport-affecting Web Access
                        write recomputes the section's config-load warnings, so
                        the banner above must re-read them. */}
                    {experimentalEnabled && !isWebTransport() && matchesUnit('general:web-access') && (
                      <WebAccessSettings onConfigChanged={refreshBanner} />
                    )}
                  </div>
                </TabsContent>

                <TabsContent value="appearance" className={TAB_CONTENT_CLASS}>
                  <div className="space-y-6">
                    {matchesUnit('appearance:theme') && <ThemeSelector />}
                    {matchesAny(SCALE_AND_FONTS_UNIT_IDS) && (
                      <div className="flex flex-col gap-6">
                        {/* FontSettings always renders: its comboboxes are free-text
                            fields, so they work on every OS — where the backend
                            reports no system font the dropdown simply offers Default
                            and the typed input carries the rest. */}
                        {matchesUnit('appearance:ui-scale') && <UIScaleSelector />}
                        {matchesUnit('appearance:fonts') && <FontSettings />}
                      </div>
                    )}
                    {/* Tabs sits last on the tab: a master switch that reshapes the
                        whole workspace reads best after the pure appearance knobs
                        (theme / scale / fonts) above it. Hidden in the web
                        transport: the browser owns the tabs there, and the gate
                        forces tabsEnabled off — a switch the user could only fight
                        has no place in the settings. */}
                    {!isWebTransport() && matchesUnit('appearance:tabs') && <TabsSettings />}
                  </div>
                </TabsContent>

                <TabsContent value="llm" className={TAB_CONTENT_CLASS}>
                  <LLMSettings onSettingsSaved={handleSettingsSaved} onDefaultModelChange={handleDefaultModelChange} onLLMLoadStateChange={setLlmLoadState} onSaveErrorChange={handleSaveErrorReport} onSaveControls={handleSaveControls} />
                </TabsContent>

                <TabsContent value="model-profiles" className={TAB_CONTENT_CLASS}>
                  <ModelProfilesSettings />
                </TabsContent>

                <TabsContent value="search" className={TAB_CONTENT_CLASS}>
                  <SearchSettings />
                </TabsContent>

                <TabsContent value="capabilities" className={TAB_CONTENT_CLASS}>
                  <CapabilitiesSettings />
                </TabsContent>

                <TabsContent value="security" className={TAB_CONTENT_CLASS}>
                  <SecuritySettings />
                </TabsContent>

                <TabsContent value="about" className={TAB_CONTENT_CLASS}>
                  <div className="space-y-4">
                    <div className="flex items-center gap-3">
                      {/* The brand artwork itself, mirroring the real app icon, so
                          it deliberately bypasses theme tokens. */}
                      <img
                        src={appIconUrl}
                        alt=""
                        aria-hidden="true"
                        className="size-12 shrink-0"
                      />
                      <div>
                        <h3 className="font-semibold">c0wrk</h3>
                        <p className="text-sm text-muted-foreground">Desktop AI assistant</p>
                      </div>
                    </div>
                    <div className="text-sm text-muted-foreground space-y-2">
                      <p>An AI-powered desktop assistant for research and development.</p>
                      <p>Built with warmth, love, and c0wrk ❤️</p>
                    </div>
                    {matchesAny(ABOUT_UPDATES_UNIT_IDS) && <UpdateSettings />}
                  </div>
                </TabsContent>
              </>
            )}
          </Tabs>
        </SettingsSearchProvider>
      </DialogContent>
    </Dialog>
  )
}
