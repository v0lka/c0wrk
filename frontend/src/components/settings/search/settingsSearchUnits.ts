// Static corpus of settings-search units: the single source of the title and
// description strings the settings search matches against. Every string is
// taken verbatim from the block it indexes — the modal's own headings, Toggle
// `description` lines, and visible row captions — so the search can never
// drift from what the Settings dialog actually renders. Units are declared
// tab-by-tab in the modal's render order: `matchedTabs` (see
// lib/settingsSearch.ts) derives tab order from first appearance, so this
// order must stay grouped by tab.
//
// The simple General/Appearance/About blocks import their unit (the named
// `*_UNIT` consts below) and render its `title` — and, for single-toggle
// blocks, the Toggle `description` — directly, so the visible text IS the
// corpus string and the two can never drift apart. Blocks whose prose the
// corpus joins into one description (Sidebar Research & Specs, Fonts) keep
// split literals for their inner rows; the corpus comment on the unit
// documents the join.

import type { SettingsSearchUnit } from '@/lib/settingsSearch'
import { SETTINGS_TABS } from '@/stores/settingsStore'

/** The settings modal's tab ids (`TabsTrigger` values), in nav order — an
 *  alias of the store's SETTINGS_TABS (the single runtime source of the tab
 *  set), kept under its corpus-local name for the search units. */
export const SETTINGS_SEARCH_TAB_IDS = SETTINGS_TABS

export type SettingsSearchTabId = (typeof SETTINGS_SEARCH_TAB_IDS)[number]

/** A corpus unit: the shared unit shape with the tab narrowed to a real tab id. */
type CorpusUnit = SettingsSearchUnit & { tab: SettingsSearchTabId }

/**
 * Units whose blocks render no explanatory prose of their own (a bare
 * heading, picker, or segmented control) carry an empty `description` by
 * design; every unit outside this list must carry non-empty prose. The
 * sanity test pins the list against the corpus in both directions.
 */
export const DESCRIPTION_LESS_UNIT_IDS: ReadonlySet<string> = new Set([
  'general:log-level',
  'general:webview-gpu-acceleration',
  'general:http-proxy',
  'general:use-proxy',
  'appearance:theme',
  'appearance:ui-scale',
  'llm:provider-anthropic',
  'llm:provider-chatgpt',
  'llm:provider-kimi',
  'llm:openai-compatible-providers',
  'llm:anthropic-compatible-providers',
  'search:vector-index',
  'capabilities:subagents',
  'capabilities:mcp-servers',
  'capabilities:skills',
  'about:updates',
  'about:check-automatically',
])

// — Named units the simple blocks render from —
//
// One const per block (or, for ProxySettings, per inner row) that imports it
// and renders its `title`/`description` as its own visible text; the array
// below references each const in its corpus position, so declaration order
// here is free and the tab grouping in the array stays authoritative.

// — General —
export const GENERAL_EXPERIMENTAL_UNIT: CorpusUnit = { id: 'general:experimental-features', tab: 'general', title: 'Experimental Features', description: 'Master switch for all features still under active development' }
export const GENERAL_LOG_LEVEL_UNIT: CorpusUnit = { id: 'general:log-level', tab: 'general', title: 'Log Level', description: '' }
export const GENERAL_SOUND_NOTIFICATIONS_UNIT: CorpusUnit = { id: 'general:sound-notifications', tab: 'general', title: 'Sound Notifications', description: 'Play a tone when a task finishes, needs your input, or fails' }
export const GENERAL_SYSTEM_NOTIFICATIONS_UNIT: CorpusUnit = { id: 'general:system-notifications', tab: 'general', title: 'System Notifications', description: 'Show a system notification when a task finishes, needs your input, or fails' }
export const GENERAL_TRAY_UNIT: CorpusUnit = { id: 'general:tray', tab: 'general', title: 'Minimize to Tray', description: 'Keep the app running in the system tray instead of exiting when the window closes' }
export const GENERAL_PROMPT_SUGGESTIONS_UNIT: CorpusUnit = { id: 'general:prompt-suggestions', tab: 'general', title: 'Prompt Suggestions', description: 'Suggest follow-up prompts in the chat input after a task finishes' }
export const GENERAL_SIDEBAR_RESEARCH_SPECS_UNIT: CorpusUnit = { id: 'general:sidebar-research-specs', tab: 'general', title: 'Sidebar Research & Specs', description: 'Show the Research sidebar tab and keep its seeded skills and agents. Show the Specs sidebar tab.' }
export const GENERAL_SESSION_STATS_UNIT: CorpusUnit = { id: 'general:session-statistics', tab: 'general', title: 'Session Statistics', description: 'Show the per-run summary row under the chat', gates: { experimentalEnabled: true } }
// Mirrors the modal's `{experimentalEnabled && <AnswerPresentationSettings />}` render guard —
// the same master switch as the Session Statistics block.
export const GENERAL_ANSWER_PRESENTATION_UNIT: CorpusUnit = { id: 'general:answer-presentation', tab: 'general', title: 'Answer Presentation', description: 'Format a finished answer into a sandboxed HTML artifact opened in the viewer', gates: { experimentalEnabled: true } }
// Mirrors WebviewGpuPolicySettings' availability render gate (`if
// (!info?.available) return null`, the backend RPC's linux||windows union):
// the block renders only where the platform carries the webview GPU
// regulator, so elsewhere no query may offer it (the modal would auto-switch
// to a General tab that stays empty).
export const GENERAL_WEBVIEW_GPU_UNIT: CorpusUnit = { id: 'general:webview-gpu-acceleration', tab: 'general', title: 'Webview GPU Acceleration', description: '', gates: { webviewGpuAvailable: true } }
export const GENERAL_USE_PROXY_UNIT: CorpusUnit = { id: 'general:use-proxy', tab: 'general', title: 'Use proxy', description: '' }
export const GENERAL_PROXY_URL_UNIT: CorpusUnit = { id: 'general:proxy-url', tab: 'general', title: 'Proxy URL', description: 'Format: scheme://[user:password@]host:port (http, https, or socks5)' }
export const GENERAL_PROXY_BYPASS_LIST_UNIT: CorpusUnit = { id: 'general:proxy-bypass-list', tab: 'general', title: 'Bypass List', description: 'Comma-separated hosts that bypass the proxy' }
export const GENERAL_PROXY_TLS_CERT_DIR_UNIT: CorpusUnit = { id: 'general:proxy-tls-cert-dir', tab: 'general', title: 'TLS Certificate Directory', description: 'Directory containing .pem/.crt files to trust (added to system CA pool).' }
export const GENERAL_WEB_ACCESS_UNIT: CorpusUnit = { id: 'general:web-access', tab: 'general', title: 'Web Access', description: "Serve this app's UI to a browser from a local sidecar", gates: { experimentalEnabled: true, webTransport: false } }
// The Diagnostics block sits right after Log Level: the two observability
// controls group together. A support action, ungated (the RPC writes on
// every host/transport, No Project included).
export const GENERAL_DIAGNOSTICS_UNIT: CorpusUnit = { id: 'general:diagnostics', tab: 'general', title: 'Diagnostics', description: 'Write a diagnostics bundle (goroutine stacks, sessions, MCP servers, vector roots) to ~/.c0wrk/diagnostics/ for a bug report; SIGUSR1 writes the same bundle on macOS/Linux' }

// — Appearance —
export const APPEARANCE_THEME_UNIT: CorpusUnit = { id: 'appearance:theme', tab: 'appearance', title: 'Theme', description: '' }
export const APPEARANCE_UI_SCALE_UNIT: CorpusUnit = { id: 'appearance:ui-scale', tab: 'appearance', title: 'UI Scale', description: '' }
export const APPEARANCE_FONTS_UNIT: CorpusUnit = { id: 'appearance:fonts', tab: 'appearance', title: 'Fonts', description: 'Interface font, Monospace font, Interface smoothing, Monospace smoothing' }
export const APPEARANCE_TABS_UNIT: CorpusUnit = { id: 'appearance:tabs', tab: 'appearance', title: 'Tabs', description: 'Show the workspace tab bar above the chat', gates: { webTransport: false } }

// — About —
export const ABOUT_UPDATES_UNIT: CorpusUnit = { id: 'about:updates', tab: 'about', title: 'Updates', description: '' }
export const ABOUT_CHECK_AUTOMATICALLY_UNIT: CorpusUnit = { id: 'about:check-automatically', tab: 'about', title: 'Check automatically', description: '' }

// — Capabilities —
// The Executable PATH block inside the MCP Servers section; it renders the
// MCPPathExtensionsEditor's own heading and one-line description verbatim.
export const CAPABILITIES_MCP_PATH_UNIT: CorpusUnit = { id: 'capabilities:mcp-path', tab: 'capabilities', title: 'Executable PATH', description: 'Directories prepended to the PATH of every stdio MCP server process' }

export const SETTINGS_SEARCH_UNITS: readonly CorpusUnit[] = [
  // — General —
  GENERAL_EXPERIMENTAL_UNIT,
  GENERAL_LOG_LEVEL_UNIT,
  // Sits right after Log Level in the modal — the two observability
  // controls group together (what the app logs, and how to capture its
  // state on demand).
  GENERAL_DIAGNOSTICS_UNIT,
  GENERAL_SOUND_NOTIFICATIONS_UNIT,
  GENERAL_SYSTEM_NOTIFICATIONS_UNIT,
  GENERAL_TRAY_UNIT,
  GENERAL_PROMPT_SUGGESTIONS_UNIT,
  // The block renders two toggles and no prose of its own; the description
  // joins their descriptions verbatim so both halves stay searchable.
  GENERAL_SIDEBAR_RESEARCH_SPECS_UNIT,
  // Mirrors the modal's `{experimentalEnabled && <SessionStatsSettings />}` render guard.
  GENERAL_SESSION_STATS_UNIT,
  // Mirrors the modal's `{experimentalEnabled && <AnswerPresentationSettings />}` render guard.
  GENERAL_ANSWER_PRESENTATION_UNIT,
  GENERAL_WEBVIEW_GPU_UNIT,
  { id: 'general:http-proxy', tab: 'general', title: 'HTTP Proxy', description: '' },
  // Inner rows of the ProxySettings block, below the HTTP Proxy heading.
  GENERAL_USE_PROXY_UNIT,
  GENERAL_PROXY_URL_UNIT,
  GENERAL_PROXY_BYPASS_LIST_UNIT,
  GENERAL_PROXY_TLS_CERT_DIR_UNIT,
  // Mirrors the modal's `{experimentalEnabled && !isWebTransport() && …}` render guard.
  GENERAL_WEB_ACCESS_UNIT,

  // — Appearance —
  APPEARANCE_THEME_UNIT,
  APPEARANCE_UI_SCALE_UNIT,
  // The block is a 2×2 grid of pickers with no prose of its own; the
  // description joins the four row labels verbatim.
  APPEARANCE_FONTS_UNIT,
  // Mirrors the modal's `{!isWebTransport() && <TabsSettings />}` render guard.
  APPEARANCE_TABS_UNIT,

  // — LLM —
  { id: 'llm:default-model', tab: 'llm', title: 'Default Model', description: 'Used for every request without a per-message model override' },
  // Mirrors LLMSettings' `{experimentalEnabled && <ServiceModelsSettings />}` render guard —
  // an experimental surface, not a general-availability one.
  { id: 'llm:service-models', tab: 'llm', title: 'Service models', description: 'Route individual one-shot service calls to a dedicated model', gates: { experimentalEnabled: true } },
  // The fixed-provider accordions and the two compatible-provider group
  // headings; each renders only its label, so all five are description-less.
  // Ungated by design: their blocks' record guards key on dialog-local
  // provider state (the compatible groups' empty-set render, the
  // legacy-Kimi filter, the defensive !config check) — the documented
  // exception class in specs/domains/frontend/settings-search.md, which
  // also names what each query lands on instead.
  { id: 'llm:provider-anthropic', tab: 'llm', title: 'Anthropic', description: '' },
  { id: 'llm:provider-chatgpt', tab: 'llm', title: 'ChatGPT', description: '' },
  { id: 'llm:provider-kimi', tab: 'llm', title: 'Kimi', description: '' },
  { id: 'llm:openai-compatible-providers', tab: 'llm', title: 'OpenAI-compatible providers', description: '' },
  { id: 'llm:anthropic-compatible-providers', tab: 'llm', title: 'Anthropic-compatible providers', description: '' },

  // — Model Profiles —
  // The master card's heading is its Toggle label (the only font-medium
  // text the card renders).
  { id: 'model-profiles:master-switch', tab: 'model-profiles', title: 'Enable the Model Profiles profile', description: "Master switch for the active profile's overrides" },
  // Mirrors ModelProfilesSettings' gate-off branch — while the master switch
  // is off (the default) only the master card and a short note render, so
  // the picker below is not searchable until the switch is on. The master
  // card itself renders in every master-switch branch (gate-off and gate-on
  // alike) and stays ungated; the section's loading and load-failed branches
  // render their message wholesale.
  { id: 'model-profiles:active-profile', tab: 'model-profiles', title: 'Active profile', description: 'Predefined profiles are read-only — duplicate this profile as a custom one to edit its values', gates: { modelProfilesEnabled: true } },

  // — Search —
  { id: 'search:indexing', tab: 'search', title: 'Indexing', description: 'Master switch for the workspace vector index' },
  // Mirrors IndexingSettings' `{policy.enabled && …}` render guard around the
  // rows below the master switch — the controls live under it, so they are
  // searchable only while indexing is on.
  { id: 'search:index-git-submodules', tab: 'search', title: 'Index Git submodules', description: 'Index files inside git submodules under the workspace root', gates: { indexingEnabled: true } },
  { id: 'search:respect-gitignore', tab: 'search', title: 'Respect .gitignore', description: 'Files matched by .gitignore rules stay out of the index walk', gates: { indexingEnabled: true } },
  { id: 'search:respect-aiignore', tab: 'search', title: 'Respect .aiignore', description: 'Files matched by .aiignore rules stay out of the index walk', gates: { indexingEnabled: true } },
  // The heading renders on every platform while indexing is on (the same
  // `policy.enabled` guard as the rows above); its inner provider/device
  // controls are data-driven sub-controls — they render only when the
  // GPU-list RPC reports a hardware provider and stay muted (together with
  // their search surface) on hosts whose ladder carries none — and have no
  // headings of their own (the block's searchable surface is this heading),
  // so they stay out of the corpus as separate units.
  { id: 'search:vector-index', tab: 'search', title: 'Vector Index', description: '', gates: { indexingEnabled: true } },
  // The description lists the provider picker's option labels verbatim, so
  // searching a provider name lands on this block.
  { id: 'search:web-search-provider', tab: 'search', title: 'Web Search Provider', description: 'Tavily, Brave Search, Exa AI, DuckDuckGo, SearXNG (self-hosted)' },
  { id: 'search:web-search-api-key', tab: 'search', title: 'API Key', description: 'Enter your API key for the search provider' },
  { id: 'search:web-search-instance-url', tab: 'search', title: 'Instance URL', description: 'URL of your self-hosted SearXNG instance' },

  // — Capabilities —
  // Each catalog section renders only its heading; the entries below it are
  // runtime data (installed agents/skills/servers), not corpus material.
  { id: 'capabilities:subagents', tab: 'capabilities', title: 'Subagents', description: '' },
  { id: 'capabilities:mcp-servers', tab: 'capabilities', title: 'MCP Servers', description: '' },
  // Rendered inside the MCP Servers section, directly under its heading —
  // so it follows that unit here to keep the declaration order aligned with
  // the render.
  CAPABILITIES_MCP_PATH_UNIT,
  { id: 'capabilities:skills', tab: 'capabilities', title: 'Skills', description: '' },

  // — Security —
  { id: 'security:trusted-repositories', tab: 'security', title: 'Trusted repositories', description: 'Repositories whose git-config warning you dismissed with “Trust this repo”' },
  { id: 'security:hardened-repositories', tab: 'security', title: 'Hardened repositories', description: 'Repositories you marked “Harden” on the git-config warning' },
  { id: 'security:auto-approve', tab: 'security', title: 'Auto-approve writes in workspace', description: 'File write tools skip confirmation inside the session roots' },
  // The card renders one mode digest at a time; the description joins all
  // three verbatim so every mode's wording is searchable.
  { id: 'security:autonomy-mode', tab: 'security', title: 'Autonomy mode', description: 'Every gated decision waits for you. The strict judge auto-resolves escalated tool confirmations. The agent runs unattended — no confirmation cards open.' },
  // Same join over the four sub-policy digests the card renders.
  // Mirrors SecuritySettings' `{settings.autonomy_mode === "silent" && …}`
  // render guard — the sub-policy card is live only in silent mode.
  { id: 'security:silent-mode-policies', tab: 'security', title: 'Silent-mode policies', description: 'How a tool-confirmation card resolves. How a fail-closed judge CONFIRM resolves. How step-limit exhaustion resolves. Whether the ask_user tool stays available.', gates: { autonomyModeSilent: true } },
  // The seven group cards, in GROUP_ORDER; titles and descriptions come
  // verbatim from GROUP_META (lib/securityGroups.ts).
  { id: 'security:local-read', tab: 'security', title: 'Local Read', description: 'Read-only access to local workspace files (read_file, glob, ripgrep, list_directory).' },
  { id: 'security:remote-read', tab: 'security', title: 'Remote Read', description: 'Read-only access to remote resources (web_search, web_fetch).' },
  { id: 'security:local-write', tab: 'security', title: 'Local Write', description: 'Creates, modifies, or deletes local workspace files.' },
  { id: 'security:execute', tab: 'security', title: 'Execute', description: 'Shell command execution (bash_exec / posh_exec).' },
  // The card sits directly under the Execute group it overrides, so it
  // follows it here to keep the declaration order aligned with the render.
  { id: 'security:shell-execution', tab: 'security', title: 'Shell execution', description: 'Override the shell tool’s launch shape and declared shell' },
  { id: 'security:local-mcp', tab: 'security', title: 'Local MCP', description: 'Tools provided by MCP servers launched locally (stdio transport).' },
  { id: 'security:remote-mcp', tab: 'security', title: 'Remote MCP', description: 'Tools provided by MCP servers reached over the network (http transport).' },
  { id: 'security:remote-write', tab: 'security', title: 'Remote Write', description: 'Writes to remote resources (e.g. mutating tools of remote MCP servers).' },

  // — About —
  ABOUT_UPDATES_UNIT,
  ABOUT_CHECK_AUTOMATICALLY_UNIT,
]
