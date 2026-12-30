// Package config provides configuration loading and validation for the agent.
package config

import (
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/vectorindex"
	"github.com/v0lka/c0wrk/core/workspace"
	"github.com/v0lka/fl1nt/llm"
	"github.com/v0lka/fl1nt/llmbudget"

	"github.com/bmatcuk/doublestar/v4"
	"gopkg.in/yaml.v3"

	"github.com/v0lka/fl1nt/safeio"
)

// DefaultAgentDir is the default directory for agent files (data, tools, config).
const DefaultAgentDir = ".c0wrk"

// Config is the top-level configuration structure.
type Config struct {
	LogLevel string    `yaml:"log_level"`
	LLM      LLMConfig `yaml:"llm"`

	// LegacyEmbeddedLLM is the load-time mirror of the retired `embedded_llm:`
	// section (the embedded local model left the app): yaml-decode only,
	// dropped with a warning by migrateLegacyEmbeddedLLM — never persisted.
	LegacyEmbeddedLLM *LegacyEmbeddedLLMConfig `yaml:"embedded_llm,omitempty" json:"-"`

	MCP MCPConfig `yaml:"mcp"`

	// Capabilities carries per-name, per-context (chat vs code) activation
	// modes; additive — an omitted name/section is "auto" in both contexts.
	// Shared enum and legacy migration live in mcp_mode.go; see
	// specs/domains/capabilities.md.
	Capabilities CapabilitiesConfig `yaml:"capabilities,omitempty"`

	Router     RouterConfig     `yaml:"router"`
	Executor   ExecutorConfig   `yaml:"executor"`
	Security   SecurityConfig   `yaml:"security"`
	Skills     SkillsConfig     `yaml:"skills"`
	Agents     AgentsConfig     `yaml:"agents"`
	Commands   CommandsConfig   `yaml:"commands"`
	Search     SearchConfig     `yaml:"search"`
	ToolLimits ToolLimitsConfig `yaml:"toolLimits"`
	Timeouts   TimeoutsConfig   `yaml:"timeouts"`
	// Shutdown bounds the application teardown so that a stuck goroutine can
	// never leave the process alive on quit. See ShutdownConfig.
	Shutdown ShutdownConfig `yaml:"shutdown"`
	// ShellExec overrides the shell-execution tool's launch shape and declares
	// the shell the command text is written in; zero value = built-in shape,
	// load problems fail soft. See shell_exec.go, ADR-058.
	ShellExec     ShellExecConfig     `yaml:"shell_exec"`
	Orchestration OrchestrationConfig `yaml:"orchestration"`
	GoalLoop      GoalLoopConfig      `yaml:"goal_loop"`
	// PromptSuggestions gates the follow-up prompts the chat input offers
	// after a task finishes. See specs/domains/prompt-suggestions.md.
	PromptSuggestions PromptSuggestionsConfig `yaml:"prompt_suggestions"`
	// AnswerPresentation gates the manual answer presenter (ADR-154, amended
	// by ADR-156): one fail-open service call, triggered only by the card's
	// Format/Reformat action, reformats the addressed final answer into a
	// sandboxed HTML artifact in the File Viewer beside the untouched
	// original. Default off, resolved behind experimental.enabled. See
	// specs/domains/answer-presentation.md.
	AnswerPresentation AnswerPresentationConfig `yaml:"answer_presentation"`
	VectorIndex        VectorIndexConfig        `yaml:"vector_index"`
	Proxy              ProxyConfig              `yaml:"proxy"`
	Terminal           TerminalConfig           `yaml:"terminal"`
	Git                GitConfig                `yaml:"git"`
	Runtime            RuntimeConfig            `yaml:"runtime"`
	Notifications      NotificationsConfig      `yaml:"notifications"`

	// Research gates the sidebar's Research surface together with its
	// globally-seeded skill/agent pack: a disabled gate hides the sidebar
	// button and unseeds the pack copies; enabling it reseeds them.
	// Specs (ADR-126) is a VISIBILITY GATE ONLY: c0wrk ships no spec
	// skillset, seeds nothing for it, and flipping the gate never touches
	// the disk — it shows or hides the surface whose content is whatever
	// specification framework the workspace itself has installed.
	// Pointer-bools: unset = enabled. See the sidebar-packs ADR,
	// ADR-126 and specs/domains/{research,specs}.md.
	Research SidebarPackConfig `yaml:"research"`
	Specs    SidebarPackConfig `yaml:"specs"`

	// ModelProfiles persists only the two durable operator choices — the
	// manual-only master toggle and the active profile id; the 26 variant
	// knobs resolve at runtime from the profile catalog. A legacy inline
	// small_llm: section is ignored and dropped at the next save. See
	// specs/domains/model-profiles.md.
	ModelProfiles ModelProfilesPersistConfig `yaml:"model_profiles"`

	// E2S configures the E2S (explicit-state Σ) execution mode, gated by
	// experimental.enabled. See specs/domains/e2s.md.
	E2S E2SConfig `yaml:"e2s"`

	// Experimental is the all-or-nothing gate for E2S and the web-access
	// sidecar (a compound gate with web_access.enabled); Model Profiles is
	// NOT gated (ADR-044). See ADR-163, specs/domains/web-access.md.
	Experimental ExperimentalConfig `yaml:"experimental"`

	// Updates configures the background update checks; their state persists
	// to update_state.json, not here. See ADR-023.
	Updates UpdatesConfig `yaml:"updates"`

	// Desktop carries the native-window affordances resolved before
	// wails.Run and owned by config.yaml (no live Settings surface): the
	// Linux/Windows application-menu gate. See specs/domains/appmenu.md.
	Desktop DesktopConfig `yaml:"desktop,omitempty"`

	// WebAccess configures the browser web-access sidecar (ADR-101), default
	// off; load problems fail soft (web_access.go) and Save refuses to
	// persist an invalid enabled state. See specs/domains/web-access.md.
	WebAccess WebAccessConfig `yaml:"web_access"`

	// SessionArtifacts configures compression of the append-only session
	// artifacts (step dumps, logs/session_<sessionID>.log; ADR-121), default
	// zstd/25; load problems fail soft (session_artifacts.go) and Save
	// refuses to persist an invalid section. See SessionArtifactsConfig.
	SessionArtifacts SessionArtifactsConfig `yaml:"session_artifacts"`
}

// UpdatesConfig controls the self-update subsystem; both toggles are
// operator-level settings in config.yaml.
type UpdatesConfig struct {
	// Enabled is the update subsystem master switch (pointer-bool: unset =
	// true); false disables every update affordance.
	Enabled *bool `yaml:"enabled"`

	// AutoCheck controls the automatic startup/background check; false
	// suppresses only the automatic check — manual checks still work.
	AutoCheck *bool `yaml:"auto_check"`

	// CheckInterval is the minimum time between automatic checks (duration
	// string, default "6h"; unparseable → default).
	CheckInterval string `yaml:"check_interval"`
}

// ProxyConfig holds HTTP/HTTPS proxy settings for all outbound connections.
type ProxyConfig struct {
	Enabled    bool     `yaml:"enabled"`
	URL        string   `yaml:"url"`          // scheme://user:password@host:port
	BypassList []string `yaml:"bypass_list"`  // hostnames/IPs to skip proxy
	TLSCertDir string   `yaml:"tls_cert_dir"` // directory with .pem/.crt CA certs

	// SetGlobalEnv exports HTTP_PROXY/HTTPS_PROXY/NO_PROXY/SSL_CERT_DIR into
	// the subprocess environment (bash_exec children, MCP stdio servers);
	// default true when the proxy is enabled. Explicit false keeps proxy state
	// out of third-party libraries that read env at init time — hence pointer.
	SetGlobalEnv *bool `yaml:"set_global_env"`
}

// TerminalConfig configures the embedded PTY terminal (xterm.js panel).
type TerminalConfig struct {
	// Env holds extra environment variables set on every terminal shell
	// process, on top of the built-in defaults (TERM, COLORTERM,
	// TERM_PROGRAM=c0wrk); values win and ${VAR} expands at startup —
	// typically rc-file markers (ADR-029).
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
}

// NotificationsConfig configures the OS-level notification banners of the
// desktop system-notification channel.
type NotificationsConfig struct {
	// BannerTimeoutSeconds is the delivered banner's lifetime: -1 daemon
	// default, 0 never expire, >0 explicit seconds (Linux only — the
	// freedesktop expire_timeout). Pointer: an explicit 0 is distinct from
	// unset. See specs/domains/frontend/system-notifications.md.
	BannerTimeoutSeconds *int `yaml:"banner_timeout_seconds"`
}

type GitConfig struct {
	// WorktreesRoot is a config-only base directory for NEW managed trees;
	// empty selects <agentDir>/projects (each project: <base>/<id>/worktrees).
	WorktreesRoot string `yaml:"worktrees_root,omitempty"`
	// AutoFetch gates ALL automatic fetch triggers; manual UI fetches are
	// never gated. See specs/domains/git-auto-fetch.md.
	AutoFetch *bool `yaml:"auto_fetch"`

	// AutoFetchInterval is the ticker period (duration string, default "2m");
	// "0" disables ONLY the ticker; parsed by the consumer — unparseable →
	// default. See specs/domains/git-auto-fetch.md.
	AutoFetchInterval string `yaml:"auto_fetch_interval"`
}

// maxMemoryLimitMiB bounds the MiB-valued memory knobs
// (runtime.memory_soft_limit_mb, vector_index.park_budget_mb): past it the
// MiB→bytes `<< 20` overflows negative — silently dropping the limit /
// disabling the budget; only a bytes-as-MiB unit mix-up lands there.
const maxMemoryLimitMiB = 1 << 31

// RuntimeConfig holds process-level tunables for the Go runtime itself
// (consumed by desktop/startup.go right after config load, before background
// indexing starts).
type RuntimeConfig struct {
	// MemorySoftLimitMB is the Go soft memory limit (debug.SetMemoryLimit —
	// a GC target, not a hard cap): 0/unset = auto (desktop/memlimit.go),
	// >0 = explicit MiB, -1 = off. Precedence: explicit config > GOMEMLIMIT
	// env > auto (an operator-level env setting is never silently overridden).
	MemorySoftLimitMB int `yaml:"memory_soft_limit_mb"`
}

// VectorIndexConfig holds vector / hybrid search runtime settings.
//
// Hybrid is a pointer-bool (unset = true); false consults only the chromem
// index (bleve opened, not queried). HybridRRFK / HybridFanout* tune RRF
// (zero = built-in defaults); the Hybrid*Score* pointer fields suppress
// noise-tail hits before fusion (unset = built-in defaults, explicit 0 =
// gate disabled). See specs/decisions/013-rrf-pre-fusion-score-thresholds.md.
type VectorIndexConfig struct {
	Hybrid *bool `yaml:"hybrid"`

	HybridRRFK              int      `yaml:"hybrid_rrf_k"`
	HybridFanoutMultiplier  int      `yaml:"hybrid_fanout_multiplier"`
	HybridFanoutMin         int      `yaml:"hybrid_fanout_min"`
	HybridVectorScoreFloor  *float64 `yaml:"hybrid_vector_score_floor"`
	HybridVectorScoreRatio  *float64 `yaml:"hybrid_vector_score_ratio"`
	HybridLexicalScoreRatio *float64 `yaml:"hybrid_lexical_score_ratio"`

	// EmbeddingThreads caps the ONNX intra-op thread pool during indexing
	// (0/unset = all cores, the legacy default); bounds the CPU spike at the
	// cost of throughput.
	EmbeddingThreads int `yaml:"embedding_threads"`

	// MaxFileSize is the byte upper bound for a file to be read fully for
	// chunking/embedding; larger files are skipped. 0/unset defaults to 4 MiB.
	MaxFileSize int64 `yaml:"max_file_size"`

	// MaxChunkSize caps the chunk size in characters handed to the chunker
	// (0/unset → 1500); larger risks chunks the model cannot embed in one pass.
	MaxChunkSize int `yaml:"max_chunk_size"`

	// MaxChunksPerFile caps one file's chunks per index pass; an exceeding
	// file is skipped wholesale (WARN) — a backstop against pathological
	// inputs the splitter fragments into huge chunk counts. 0/unset → 4000.
	MaxChunksPerFile int `yaml:"max_chunks_per_file"`

	// EmbeddingBatchSize is the fixed row capacity of the embedder's batch
	// ONNX session: larger amortizes inference but grows the output tensor
	// and single-call latency. 0/unset defaults to 32 (the measured knee).
	EmbeddingBatchSize int `yaml:"embedding_batch_size"`

	// EmbeddingCacheMaxBytes caps the per-project content-addressed embedding
	// cache; 0/unset → 512 MiB, negative disables it.
	EmbeddingCacheMaxBytes int64 `yaml:"embedding_cache_max_bytes"`

	// PrepWorkers is the parallel file-prep worker count (read/hash/chunk)
	// overlapping single-threaded ONNX inference; 0/unset defaults to 2,
	// 1 = historical serial behaviour.
	PrepWorkers int `yaml:"prep_workers"`

	// DebounceMs coalesces file-change notification bursts into one
	// incremental index pass. 0/unset defaults to 1000.
	DebounceMs int `yaml:"debounce_ms"`

	// ChunkOverlap is the character overlap between adjacent chunks
	// (0/unset → 200). Config changes re-chunk automatically: the file-hash
	// sidecar records the chunker config, so the next validation pass
	// re-chunks affected files — no manual Reindex.
	ChunkOverlap int `yaml:"chunk_overlap"`

	// ContentFilter configures deterministic early rejection of generated,
	// minified and pathological files before chunking; the resolved policy
	// joins the chunker fingerprint, so policy changes re-validate.
	ContentFilter VectorIndexContentFilterConfig `yaml:"content_filter"`

	// SearchWaitTimeoutMs bounds how long a consumer may WAIT for index
	// readiness — each consumer waits exactly once, in its dedicated wait
	// step. Pointer-int: unset → 3000; explicit 0 = fail fast, never wait.
	SearchWaitTimeoutMs *int `yaml:"search_wait_timeout_ms"`

	// ParkCapacity is how many recently-closed projects keep their vector
	// index state resident in RAM; pointer-int: unset → 3, 0 disables parking.
	ParkCapacity *int `yaml:"park_capacity"`

	// ParkBudgetMb is the cumulative MiB budget for parked states — the
	// oldest are evicted past it; the effective bound is
	// min(park_capacity, park_budget_mb). Pointer-int64: unset → 1024, -1
	// disables the budget; 0 and below -1 are rejected by validate().
	// See specs/decisions/049-vector-index-memory-reduction.md.
	ParkBudgetMb *int64 `yaml:"park_budget_mb"`

	// CorpusResidencyCapacity is how many zero-reference shared corpus
	// handles the process-level corpus owner retains in its LRU
	// (ADR-104 §5) — A→B→A re-attaches without a re-decode. Pointer-int:
	// unset → 0. 0 is NOT a sentinel here: together with a 0 budget it is
	// the documented default "retention off"; a positive budget with
	// capacity 0 retains by bytes alone. Negative values are rejected by
	// validate() — the old park knobs' zero/negative sentinel semantics
	// are deliberately not carried over.
	CorpusResidencyCapacity *int `yaml:"corpus_residency_capacity"`

	// CorpusResidencyBudgetMb is the cumulative MiB budget for the RETAINED
	// corpus handles (their estimated resident bytes; shared corpora are
	// counted once). Pointer-int64: unset → 0 ("no byte bound"); negative
	// values and values above the MiB ceiling are rejected by validate().
	// Both knobs at 0 (the default) disable retention entirely.
	CorpusResidencyBudgetMb *int64 `yaml:"corpus_residency_budget_mb"`

	// StoreDiskBudgetMb is the MiB budget for the §3 content-addressed
	// store TREE on disk (ADR-104 §5 disk ledger: unique chunk bytes
	// counted once, per-snapshot tables and lexical state, per-root
	// overlays, whole superseded generations). 0 (the default) disables
	// eviction; under pressure the switch-riding hygiene pass evicts
	// LRU snapshot directories no owner pins (re-derived by the next
	// attach's corpus pass). Pointer-int64: unset → 0; negatives and
	// values above the MiB ceiling are rejected by validate().
	StoreDiskBudgetMb *int64 `yaml:"store_disk_budget_mb"`

	// ExecutionProvider selects the ONNX Runtime execution provider for the
	// embedding model — see the VectorIndexProvider* constants; the empty
	// string normalizes to "auto", invalid values are rejected by validate().
	ExecutionProvider string `yaml:"execution_provider"`

	// DeviceID is the GPU device index for the CUDA provider (default 0;
	// CPU ignores it; OpenVINO and CoreML accept only 0 — the plugin picks
	// the Intel device, CoreML picks its compute unit; DirectML treats it
	// as the DXGI adapter ordinal).
	// Negative values are rejected by validate().
	DeviceID int `yaml:"device_id"`

	// Enabled is the master switch for the whole vector-index subsystem.
	// When it resolves to false, no index pass runs (initial, incremental
	// or manual reindex), the workspace watcher does not feed the indexer,
	// and search reports an absent index rather than stale results. It is
	// a pointer-bool so an unset key (a config written before the knob
	// existed, or no vector_index block at all) resolves to true — the
	// historical always-on behaviour — while an explicit false turns the
	// subsystem off. See IndexingEnabled.
	Enabled *bool `yaml:"enabled"`

	// ExcludePatterns is an ordered list of additional gitignore-style
	// glob patterns (doublestar syntax: `*`, `**`, `?`, `[...]`, `{a,b}`)
	// matched against workspace-RELATIVE slash-separated paths. Patterns
	// layer ON TOP of .gitignore/.aiignore (when those are respected) and
	// are subtractive only — they exclude more, never un-ignore a file the
	// ignore files skip. Use them for workspace-level excludes that do not
	// belong in the project's committed ignore files. Every pattern's
	// syntax is validated at load time by validate() (see
	// VectorIndexMaxExcludePatterns / VectorIndexMaxExcludePatternLength);
	// an empty entry or a `!`-prefixed entry is rejected — negation is a
	// gitignore concept this exclude-only list deliberately does not
	// support.
	ExcludePatterns []string `yaml:"exclude_patterns"`

	// IndexSubmodules controls whether git submodules under the workspace
	// root are walked and indexed. It is a pointer-bool whose nil (unset)
	// resolves to FALSE: submodules are separate repositories with their
	// own ignore files, their own remotes and often their own scale, so by
	// default they stay out of the index and an explicit opt-in is required
	// to include them. See ShouldIndexSubmodules.
	IndexSubmodules *bool `yaml:"index_submodules"`

	// RespectGitIgnore / RespectAIIgnore toggle the two ignore-file
	// channels of the index walk. Both are pointer-bools whose nil (unset)
	// resolves to true — the historical behaviour excludes files matched
	// by .gitignore and/or .aiignore rules (root and nested). Turning one
	// off makes the walker visit files that channel skips (subject to the
	// other channel, ExcludePatterns, and the hard size/chunk limits, which
	// always apply). See ShouldRespectGitIgnore / ShouldRespectAIIgnore.
	RespectGitIgnore *bool `yaml:"respect_gitignore"`
	RespectAIIgnore  *bool `yaml:"respect_aiignore"`
}

// Indexing-policy limits enforced by validate() on
// VectorIndexConfig.ExcludePatterns. They bound accidental blowups (a
// pasted-in file of thousands of patterns, a glob with an embedded
// minified blob), not legitimate use: a curated exclude list is a handful
// of entries.
const (
	// VectorIndexMaxExcludePatterns is the maximum number of
	// vector_index.exclude_patterns entries.
	VectorIndexMaxExcludePatterns = 256
	// VectorIndexMaxExcludePatternLength is the maximum length in bytes of
	// a single vector_index.exclude_patterns entry.
	VectorIndexMaxExcludePatternLength = 512
)

// IndexingEnabled reports whether the vector-index subsystem is on. A nil
// Enabled (unset key, or a config written before the knob existed) resolves
// to true — the historical always-on behaviour.
func (c VectorIndexConfig) IndexingEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// ShouldIndexSubmodules reports whether git submodules under the workspace
// root are walked and indexed. A nil IndexSubmodules (unset key) resolves to
// false — submodules are NOT indexed by default and require an explicit
// opt-in.
func (c VectorIndexConfig) ShouldIndexSubmodules() bool {
	return c.IndexSubmodules != nil && *c.IndexSubmodules
}

// ShouldRespectGitIgnore reports whether .gitignore rules exclude files from
// the index walk. A nil RespectGitIgnore (unset key) resolves to true — the
// historical behaviour.
func (c VectorIndexConfig) ShouldRespectGitIgnore() bool {
	return c.RespectGitIgnore == nil || *c.RespectGitIgnore
}

// ShouldRespectAIIgnore reports whether .aiignore rules exclude files from
// the index walk. A nil RespectAIIgnore (unset key) resolves to true — the
// historical behaviour.
func (c VectorIndexConfig) ShouldRespectAIIgnore() bool {
	return c.RespectAIIgnore == nil || *c.RespectAIIgnore
}

// ValidateVectorIndexExcludePatterns applies the load-time rules for
// vector_index.exclude_patterns to an arbitrary candidate list: the
// count/length caps, non-empty entries, no `!`-negation (the list is
// exclude-only), and valid doublestar glob syntax. It is the single source
// of those rules — validate() runs it on every config load and the
// settings-save RPC runs it on the incoming list BEFORE any mutation, so a
// rejected request and a rejected config file report identical errors.
func ValidateVectorIndexExcludePatterns(patterns []string) error {
	if len(patterns) > VectorIndexMaxExcludePatterns {
		return fmt.Errorf(
			"vector_index.exclude_patterns has %d entries; the maximum is %d",
			len(patterns), VectorIndexMaxExcludePatterns,
		)
	}
	for i, pattern := range patterns {
		if strings.TrimSpace(pattern) == "" {
			return fmt.Errorf(
				"vector_index.exclude_patterns[%d] must be a non-empty glob pattern",
				i,
			)
		}
		if strings.HasPrefix(pattern, "!") {
			return fmt.Errorf(
				"vector_index.exclude_patterns[%d] %q starts with '!': negation is not supported — the list is exclude-only and can never un-ignore a file",
				i, pattern,
			)
		}
		if len(pattern) > VectorIndexMaxExcludePatternLength {
			return fmt.Errorf(
				"vector_index.exclude_patterns[%d] is %d bytes long; the maximum is %d",
				i, len(pattern), VectorIndexMaxExcludePatternLength,
			)
		}
		if !doublestar.ValidatePattern(pattern) {
			return fmt.Errorf(
				"vector_index.exclude_patterns[%d] %q is not a valid glob pattern (doublestar syntax: *, **, ?, [...], {a,b})",
				i, pattern,
			)
		}
	}
	return nil
}

// VectorIndexContentFilterConfig is the YAML surface of the pre-chunk content
// policy: pointer bools distinguish "unset" (package default) from explicit
// false; zero numeric thresholds fall back to the package defaults.
type VectorIndexContentFilterConfig struct {
	// Enabled gates the whole policy. Nil (unset) resolves to true.
	Enabled *bool `yaml:"enabled"`
	// DetectGenerated / DetectMinified / DetectPathological toggle the
	// individual heuristics. Nil (unset) resolves to true.
	DetectGenerated    *bool `yaml:"detect_generated"`
	DetectMinified     *bool `yaml:"detect_minified"`
	DetectPathological *bool `yaml:"detect_pathological"`

	// Numeric thresholds; 0 (or unset) keeps the package default.
	GeneratedHeaderBytes       int     `yaml:"generated_header_bytes"`
	MinifiedMinBytes           int     `yaml:"minified_min_bytes"`
	MinifiedMaxLineBytes       int     `yaml:"minified_max_line_bytes"`
	MinifiedMaxWhitespaceRatio float64 `yaml:"minified_max_whitespace_ratio"`
	PathologicalMinBytes       int     `yaml:"pathological_min_bytes"`
	PathologicalMaxTokenBytes  int     `yaml:"pathological_max_token_bytes"`
}

// ResolveContentFilter converts the YAML layer struct into the resolved
// vectorindex policy. Absent fields inherit DefaultContentFilterConfig, so a
// missing content_filter block behaves exactly like the package default.
func (c VectorIndexContentFilterConfig) ResolveContentFilter() vectorindex.ContentFilterConfig {
	resolved := vectorindex.DefaultContentFilterConfig()
	if c.Enabled != nil {
		resolved.Enabled = *c.Enabled
	}
	if c.DetectGenerated != nil {
		resolved.DetectGenerated = *c.DetectGenerated
	}
	if c.DetectMinified != nil {
		resolved.DetectMinified = *c.DetectMinified
	}
	if c.DetectPathological != nil {
		resolved.DetectPathological = *c.DetectPathological
	}
	if c.GeneratedHeaderBytes > 0 {
		resolved.GeneratedHeaderBytes = c.GeneratedHeaderBytes
	}
	if c.MinifiedMinBytes > 0 {
		resolved.MinifiedMinBytes = c.MinifiedMinBytes
	}
	if c.MinifiedMaxLineBytes > 0 {
		resolved.MinifiedMaxLineBytes = c.MinifiedMaxLineBytes
	}
	if c.MinifiedMaxWhitespaceRatio > 0 {
		resolved.MinifiedMaxWhitespaceRatio = c.MinifiedMaxWhitespaceRatio
	}
	if c.PathologicalMinBytes > 0 {
		resolved.PathologicalMinBytes = c.PathologicalMinBytes
	}
	if c.PathologicalMaxTokenBytes > 0 {
		resolved.PathologicalMaxTokenBytes = c.PathologicalMaxTokenBytes
	}
	return resolved
}

// Vector index embedding execution provider values
// (VectorIndexConfig.ExecutionProvider); "auto"/"cuda" require a GPU ONNX
// Runtime build next to the executable, "openvino" the provider plugin,
// "coreml" the darwin ONNX Runtime build (the EP ships inside the stock
// macOS library), "directml" the DML-capable windows/amd64 build
// (DirectML.dll beside onnxruntime.dll). OS admissibility is checked at
// embedder-creation time, not
// here: the config is portable between machines and a value the host cannot
// honor fails loudly at runtime.
const (
	VectorIndexProviderAuto     = "auto"     // per-OS hardware ladder → CPU fallback; the default
	VectorIndexProviderCPU      = "cpu"      // always CPU inference
	VectorIndexProviderCUDA     = "cuda"     // NVIDIA GPU via the CUDA execution provider
	VectorIndexProviderOpenVINO = "openvino" // Intel hardware; only device_id 0 (the plugin picks the device)
	VectorIndexProviderCoreML   = "coreml"   // Apple Silicon via the CoreML execution provider (darwin only; only device_id 0)
	VectorIndexProviderDirectML = "directml" // any DirectX 12 GPU via the DirectML execution provider (windows only; DXGI adapter ordinal)
)

// LLMConfig holds LLM provider configuration with fixed provider schema.
// The anthropic / chatgpt / kimi sections are multi-instance: each maps a
// provider instance name (^[a-zA-Z][a-zA-Z0-9_-]*$, unique across all five
// provider sections) to a typed config, so several accounts of one protocol
// coexist as distinct providers in composite ids ("kimi/moonshot",
// "kimi/coding"). Configs written by older builds carry the sections as a
// single flat record — migrateLegacyProviders rewrites each to the
// same-named instance at load (providers_migration.go).
type LLMConfig struct {
	DefaultModel        string                               `yaml:"default_model"` // cross-provider default model — full "provider/model" id, must be enabled in the named provider's Models list
	Anthropic           map[string]AnthropicConfig           `yaml:"anthropic"`
	OpenAICompatible    map[string]OpenAICompatibleConfig    `yaml:"openai_compatible"`
	AnthropicCompatible map[string]AnthropicCompatibleConfig `yaml:"anthropic_compatible"`
	ChatGPT             map[string]ChatGPTConfig             `yaml:"chatgpt"`
	Kimi                map[string]KimiConfig                `yaml:"kimi"`
	Models              map[string]ModelOverride             `yaml:"models"`
	Retry               LLMRetryConfig                       `yaml:"retry"`
	// NetworkAutoRetrySeconds arms the network-class auto-resend (ADR-134,
	// amending ADR-128): any positive value enables the code-owned growing
	// schedule (15 s → 30 s → 60 s, capped at 90 s) between task-level
	// re-sends of connection-level provider failures (StatusCode 0 carrying
	// one of the dns/connect/reset/timeout classes) — every provider, the
	// fixed ones included; the value itself no longer sets the wait. *int
	// keeps the ADR's two semantics apart: nil (absent key) materializes
	// the default via ApplyDefaults (omission ≠ off), while an explicit 0
	// stays the kill-switch ("never auto-resend on network errors") and is
	// persisted verbatim. Like the per-provider knob this is not mapped
	// into ToBuilderConfig — the timer lives in the c0wrk session layer.
	// See specs/decisions/134-network-retry-schedule.md and
	// specs/decisions/128-auto-resend-network-errors.md.
	NetworkAutoRetrySeconds *int `yaml:"network_auto_retry_seconds,omitempty"`
	// ServiceModels re-routes the one-shot service LLM calls onto dedicated
	// models, keyed by the fixed service key (judge, router, reflector,
	// title, commit_message, optimize_extract, optimize_rewrite,
	// compaction_summarize, goal_suggest, prompt_suggest) with full
	// composite "provider/model" values (split on the FIRST "/" only). A
	// missing/empty section means "no override" — every service call uses
	// the session's default model as before. Load-time validation is
	// format-only and fail-soft: an unknown key or a non-composite value is
	// warned about and DROPPED in place (the next save rewrites the section
	// without it). The provider/model pair itself is NOT checked here —
	// that is the session-build runtime resolution, which fails soft to the
	// session default when the provider or model is not configured.
	ServiceModels map[string]string `yaml:"service_models,omitempty"`

	// legacyProviderSections records which of the anthropic / chatgpt / kimi
	// sections were decoded from the legacy singleton shape (set only by
	// UnmarshalYAML during load, consumed by migrateLegacyProviders for its
	// warnings; unexported, so never persisted). Empty for map-form sections.
	legacyProviderSections []string
}

// AnthropicConfig holds Anthropic provider configuration.
type AnthropicConfig struct {
	APIKey string   `yaml:"api_key"`
	Models []string `yaml:"models"` // enabled models for this provider
	// OutputTokenReserve overrides the per-provider output-token budget; 0
	// inherits executor.output_token_reserve.
	OutputTokenReserve int `yaml:"output_token_reserve"`
	// AutoRetrySeconds is the session-layer resend interval (seconds; 0 =
	// disabled); not mapped into ToBuilderConfig — the backend only
	// classifies the failure and stamps the advisory deadline, the UI owns
	// the countdown. See ADR-127.
	AutoRetrySeconds int `yaml:"auto_retry_seconds,omitempty"`
	// ProxyURL routes this provider's traffic through an explicit proxy
	// (ADR-179): empty = the global proxy posture applies, set = this
	// http/https/socks5 URL is the dial path — the URL is the only switch.
	// See specs/decisions/179-per-provider-proxy.md.
	ProxyURL string `yaml:"proxy_url,omitempty"`
}

// OpenAICompatibleConfig holds OpenAI-compatible provider configuration.
type OpenAICompatibleConfig struct {
	BaseURL string   `yaml:"base_url"`
	APIKey  string   `yaml:"api_key"`
	Models  []string `yaml:"models"` // enabled models for this provider
	// TLSFingerprint pins the endpoint SPKI (base64(SHA-256(SPKI DER))):
	// set = pin-only (self-signed/internal PKI), empty = system CAs — no
	// accept-any state. Enforced on the effective dial path (ADR-179): on a
	// direct dial it matches the endpoint, through a proxy it matches the
	// SPKI that hop presents — for an inspecting MITM, its own. See
	// ADR-054, ADR-179.
	TLSFingerprint string `yaml:"tls_fingerprint,omitempty"`
	// OutputTokenReserve overrides the per-provider output-token budget; 0
	// inherits executor.output_token_reserve.
	OutputTokenReserve int `yaml:"output_token_reserve"`
	// AutoRetrySeconds is the session-layer resend interval (seconds; 0 =
	// disabled); not mapped into ToBuilderConfig — the backend only
	// classifies the failure and stamps the advisory deadline, the UI owns
	// the countdown. See ADR-127.
	AutoRetrySeconds int `yaml:"auto_retry_seconds,omitempty"`
	// TimeoutClass is the adaptive request budget's class override
	// (ADR-071 D3): "local" or "remote"; empty = infer (loopback base_url is
	// local). validate() rejects anything but the enum.
	TimeoutClass string `yaml:"timeout_class,omitempty"`
	// ProxyURL routes this provider's traffic through an explicit proxy
	// (ADR-179): empty = the global proxy posture applies, set = this
	// http/https/socks5 URL is the dial path — the URL is the only switch.
	// See specs/decisions/179-per-provider-proxy.md.
	ProxyURL string `yaml:"proxy_url,omitempty"`
}

// maxAutoRetrySeconds is the inclusive upper bound for per-provider
// auto_retry_seconds (ADR-065); 0 disables the timer. The Settings UI clamps
// to the same range; validate() enforces it for edits that bypass the UI.
const maxAutoRetrySeconds = 3600

// defaultNetworkAutoRetrySeconds materializes for an absent
// llm.network_auto_retry_seconds (ADR-134): the knob is a switch, so this
// value only materializes the enabled posture — the actual waits come from
// the code-owned growing schedule, whose cap is this same figure. Unlike the
// per-provider knob (omitted = disabled), omission here equals this default —
// only an explicit 0 is the kill-switch.
const defaultNetworkAutoRetrySeconds = 90

// DefaultNetworkAutoRetrySeconds exposes defaultNetworkAutoRetrySeconds so
// snapshot builders share the one default instead of restating it.
func DefaultNetworkAutoRetrySeconds() int {
	return defaultNetworkAutoRetrySeconds
}

// MaxAutoRetrySeconds exposes maxAutoRetrySeconds so the Settings RPC
// validates against the same bound Load enforces.
func MaxAutoRetrySeconds() int {
	return maxAutoRetrySeconds
}

// ValidTimeoutClass reports whether s is a legal per-provider timeout_class
// override (ADR-071 D3): unset (""), "local", or "remote".
func ValidTimeoutClass(s string) bool {
	switch s {
	case "", string(llmbudget.ClassLocal), string(llmbudget.ClassRemote):
		return true
	default:
		return false
	}
}

// ValidateProviderTimeoutClass is the single timeout_class gate (ADR-071 D3)
// shared by validate() and the UpdateLLMConfig trust boundary — Save persists
// without validate, so both frontiers must pass through here. See
// specs/domains/llm-providers.md.
func ValidateProviderTimeoutClass(name, class string) error {
	if !ValidTimeoutClass(class) {
		return fmt.Errorf(
			"llm provider %q timeout_class %q is not valid; must be %q, %q, or unset",
			name, class, llmbudget.ClassLocal, llmbudget.ClassRemote,
		)
	}
	return nil
}

// ValidateProviderProxyURL is the single proxy_url gate (ADR-179) shared by
// validate() and the UpdateLLMConfig trust boundary — Save persists without
// validate, so both frontiers must pass through here. Empty is valid (no
// per-provider override); a literal value must parse as an absolute URL with
// an http, https or socks5 scheme and a host. A value carrying a ${VAR}
// reference skips the shape check: the URL's final shape is a consumption
// concern — the builder expands proxy values when it builds the provider's
// client, exactly like the global proxy.url, which carries no shape gate at
// all — and a reference the environment resolves into an unbuildable URL
// fails closed on the dial path (the refuse client, ADR-179 decision 6),
// not at load. See specs/decisions/179-per-provider-proxy.md.
func ValidateProviderProxyURL(name, raw string) error {
	if raw == "" {
		return nil
	}
	if strings.Contains(raw, "${") {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("llm provider %q proxy_url %q does not parse: %w", name, raw, err)
	}
	switch u.Scheme {
	case "http", "https", "socks5":
	default:
		return fmt.Errorf("llm provider %q proxy_url %q must use the http, https or socks5 scheme", name, raw)
	}
	if u.Host == "" {
		return fmt.Errorf("llm provider %q proxy_url %q must include a host", name, raw)
	}
	return nil
}

// AnthropicCompatibleConfig holds Anthropic-compatible provider configuration
// (custom endpoints speaking Anthropic's Messages API, e.g. a proxy or gateway).
type AnthropicCompatibleConfig struct {
	BaseURL string   `yaml:"base_url"`
	APIKey  string   `yaml:"api_key"`
	Models  []string `yaml:"models"` // enabled models for this provider
	// TLSFingerprint pins the endpoint SPKI (base64(SHA-256(SPKI DER))):
	// set = pin-only, empty = system CAs — no accept-any state. Enforced on
	// the effective dial path (ADR-179): on a direct dial it matches the
	// endpoint, through a proxy it matches the SPKI that hop presents —
	// for an inspecting MITM, its own. See ADR-054, ADR-179.
	TLSFingerprint string `yaml:"tls_fingerprint,omitempty"`
	// OutputTokenReserve overrides the per-provider output-token budget; 0
	// inherits executor.output_token_reserve.
	OutputTokenReserve int `yaml:"output_token_reserve"`
	// AutoRetrySeconds is the session-layer resend interval (seconds; 0 =
	// disabled); not mapped into ToBuilderConfig — the backend only
	// classifies the failure and stamps the advisory deadline, the UI owns
	// the countdown. See ADR-127.
	AutoRetrySeconds int `yaml:"auto_retry_seconds,omitempty"`
	// TimeoutClass is the adaptive request budget's class override
	// (ADR-071 D3): "local" or "remote"; empty = infer (loopback base_url is
	// local). validate() rejects anything but the enum.
	TimeoutClass string `yaml:"timeout_class,omitempty"`
	// ProxyURL routes this provider's traffic through an explicit proxy
	// (ADR-179): empty = the global proxy posture applies, set = this
	// http/https/socks5 URL is the dial path — the URL is the only switch.
	// See specs/decisions/179-per-provider-proxy.md.
	ProxyURL string `yaml:"proxy_url,omitempty"`
}

// ChatGPT auth-mode values (llm.chatgpt.auth.mode).
const (
	ChatGPTAuthModeAPIKey = "api_key" // default: the static llm.chatgpt.api_key
	ChatGPTAuthModeOAuth  = "oauth"   // subscription auth: browser sign-in, pinned Codex endpoint (ADR-074)
)

// ChatGPTAuthConfig selects how the chatgpt provider authenticates.
type ChatGPTAuthConfig struct {
	// Mode is "api_key" (default; empty reads as api_key even when
	// ApplyDefaults was bypassed) or "oauth"; validate() rejects other
	// values. See ADR-074.
	Mode string `yaml:"mode,omitempty"`
}

// ChatGPTConfig holds ChatGPT (OpenAI) provider configuration.
type ChatGPTConfig struct {
	APIKey string   `yaml:"api_key"`
	Models []string `yaml:"models"` // enabled models for this provider
	// Auth selects the authentication mode; api_key is never a silent
	// fallback — signed-out requests fail with an actionable sign-in
	// error (ADR-074).
	Auth ChatGPTAuthConfig `yaml:"auth,omitempty"`
	// OutputTokenReserve overrides the per-provider output-token budget; 0
	// inherits executor.output_token_reserve.
	OutputTokenReserve int `yaml:"output_token_reserve"`
	// AutoRetrySeconds is the session-layer resend interval (seconds; 0 =
	// disabled); not mapped into ToBuilderConfig — the backend only
	// classifies the failure and stamps the advisory deadline, the UI owns
	// the countdown. See ADR-127.
	AutoRetrySeconds int `yaml:"auto_retry_seconds,omitempty"`
	// ProxyURL routes this provider's traffic through an explicit proxy
	// (ADR-179): empty = the global proxy posture applies, set = this
	// http/https/socks5 URL is the dial path — the URL is the only switch.
	// See specs/decisions/179-per-provider-proxy.md.
	ProxyURL string `yaml:"proxy_url,omitempty"`
}

const (
	// Kimi auth modes select the credential used by the fixed Kimi provider.
	KimiAuthModeAPIKey = "api_key" // Static Moonshot platform API key.
	KimiAuthModeOAuth  = "oauth"   // Kimi for Coding subscription credential.
	// Kimi regions select the subscription issuer and coding API region.
	KimiRegionGlobal     = "global"      // Global kimi.ai endpoints.
	KimiRegionMainlandCN = "mainland_cn" // Mainland China kimi.com endpoints.
	// KimiAPIKeyBaseURL is the public Moonshot AI OpenAI-compatible endpoint.
	KimiAPIKeyBaseURL = "https://api.moonshot.ai/v1"
)

// KimiAuthConfig selects how and where the kimi provider authenticates.
type KimiAuthConfig struct {
	Mode   string `yaml:"mode,omitempty"`
	Region string `yaml:"region,omitempty"`
}

// KimiConfig holds the first-class Kimi provider configuration. API-key mode
// uses the Moonshot platform; oauth mode pins the Kimi for Coding endpoint in
// the builder adapter and ignores APIKey on the wire.
type KimiConfig struct {
	APIKey string         `yaml:"api_key"`
	Models []string       `yaml:"models"`
	Auth   KimiAuthConfig `yaml:"auth,omitempty"`
	// AutoRetrySeconds is the session-layer resend interval (seconds; 0 =
	// disabled); not mapped into ToBuilderConfig — the backend only
	// classifies the failure and stamps the advisory deadline, the UI owns
	// the countdown. See ADR-127.
	AutoRetrySeconds   int `yaml:"auto_retry_seconds,omitempty"`
	OutputTokenReserve int `yaml:"output_token_reserve"`
	// ProxyURL routes this provider's traffic through an explicit proxy
	// (ADR-179): empty = the global proxy posture applies, set = this
	// http/https/socks5 URL is the dial path — the URL is the only switch.
	// See specs/decisions/179-per-provider-proxy.md.
	ProxyURL string `yaml:"proxy_url,omitempty"`
}

// MaxModelContextWindow is the sanity ceiling for a llm.models.<name>
// .context_window override — a TIER-1 value that shadows the lazy probe and
// silently disables compaction when absurd; hand-edited YAML is bounded
// here. See specs/domains/llm-providers.md.
const MaxModelContextWindow = 1 << 24

// ModelOverride allows overriding built-in model metadata; omitempty keeps
// "inherit" values out of config.yaml ("" / nil sentinels), so a deliberate
// default-valued override stays distinguishable from "no override".
type ModelOverride struct {
	ContextWindow int                    `yaml:"context_window,omitempty"`
	OutputLimit   int                    `yaml:"output_limit,omitempty"`
	TokenizerType string                 `yaml:"tokenizer_type,omitempty"`
	Family        string                 `yaml:"family,omitempty"`
	Protocol      string                 `yaml:"protocol,omitempty"`
	Capabilities  *llm.ModelCapabilities `yaml:"capabilities,omitempty"`
	// RequestTimeout is the per-model FIXED deadline in seconds (ADR-071 D5):
	// positive = armed exactly, never escalated; 0 (unset) = "no opinion":
	// the adaptive budget governs (or, with the adaptive_budget kill-switch
	// off, the global timeouts.llmRequestTimeout); validate() bounds it to
	// [0, 3600].
	RequestTimeout int `yaml:"request_timeout,omitempty"`
}

// LLMRetryConfig configures retry behavior for LLM API calls.
type LLMRetryConfig struct {
	MaxRetries     int    `yaml:"max_retries"`     // max retry attempts (0 = no retries)
	InitialBackoff string `yaml:"initial_backoff"` // initial backoff duration (e.g. "1s")
	MaxBackoff     string `yaml:"max_backoff"`     // maximum backoff duration (e.g. "30s")
}

// MCPConfig holds MCP server configurations.
type MCPConfig struct {
	Servers map[string]MCPServerConfig `yaml:"servers"`

	// MRTR configures the multi round-trip elicitation channel (SEP-2322):
	// a modern-era MCP server may answer tools/call with input_required and
	// a form-mode question the user must answer before the call retries.
	// The section's master switch installs the elicitation seam on the
	// gateway (nil = Layer-1 behavior; see ADR-150/148). Validated against
	// the core/mcpinput limits: load fails soft (warn + reset), save fails
	// closed. See specs/decisions/151-mrtr-elicitation-hitl.md.
	MRTR MRTRConfig `yaml:"mrtr,omitempty" json:"mrtr,omitempty"`

	// Tasks configures the asynchronous task channel (SEP-2663): a
	// modern-era MCP server may answer tools/call with a task handle
	// instead of a final result. The section's master switch declares the
	// tasks extension to servers (the single handshake point); disabled
	// keeps the extension undeclared and a task-shaped result fails with
	// the clean capability-contract error (see ADR-150/149). Validated
	// against the core/mcpinput limits: load fails soft (warn + reset),
	// save fails closed. See specs/decisions/152-mcp-tasks.md.
	Tasks TasksConfig `yaml:"tasks,omitempty" json:"tasks,omitempty"`

	// PathExtensions lists extra directories joined onto the PATH of every
	// launched MCP server. One directory per list item: an entry carrying
	// the OS path-list separator is rejected rather than silently splitting
	// the list. `~` and `${VAR}` are accepted as-is and resolved at launch.
	// Load fails soft (normalizeMCPPathExtensions: warn + drop the entry,
	// trim, dedupe); save fails closed (ValidateMCPPathExtensions).
	PathExtensions []string `yaml:"path_extensions,omitempty" json:"path_extensions,omitempty"`
}

// TasksConfig is the mcp.tasks section.
type TasksConfig struct {
	// Enabled gates the tasks extension declaration: true (the default)
	// declares "io.modelcontextprotocol/tasks" on every modern-era
	// tools/call and drives task results to their terminal state (polling,
	// elicitation re-use, cooperative cancellation); false keeps the
	// extension undeclared — a task-serving server then answers its own
	// error (e.g. -32021) or a task-shaped result fails with the clean
	// capability-contract error. Pointer so an absent section resolves to
	// the TRUE default, not the bool zero value.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`

	// Timeout bounds the OVERALL lifetime of one task (a Go duration
	// string, e.g. "30m") — the polling loop and every task leg together;
	// the human elicitation wait between them is mcp.mrtr.input_timeout's
	// own budget. Default 30m; bounded to [1m, 24h] by core/mcpinput (load
	// fails soft, save fails closed).
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

// TasksEnabled reports the resolved master switch: nil (absent) is the TRUE
// default; an explicit false is honored.
func (t TasksConfig) TasksEnabled() bool {
	return t.Enabled == nil || *t.Enabled
}

// MRTRConfig is the mcp.mrtr section.
type MRTRConfig struct {
	// Enabled gates the elicitation seam: true (the default) installs the
	// desktop mcp_input bridge on the MCP gateway; false keeps Layer-1
	// behavior — no elicitation capability is declared to servers and an
	// input_required result fails with the clean "no elicitation handler
	// configured" error (ADR-150 decision 2). Pointer so an absent section
	// resolves to the TRUE default, not the bool zero value.
	Enabled *bool `yaml:"enabled,omitempty" json:"enabled,omitempty"`

	// InputTimeout bounds the human wait for ONE elicitation answer (a
	// Go duration string, e.g. "15m"). Default 15m; bounded to
	// [1s, 24h] by core/mcpinput (load fails soft, save fails closed).
	InputTimeout string `yaml:"input_timeout,omitempty" json:"input_timeout,omitempty"`

	// MaxRoundTrips bounds the elicitation round-trips one tools/call may
	// take. Default 3; bounded to [1, 10] (the fl1nt engine clamps to the
	// same 10 ceiling).
	MaxRoundTrips int `yaml:"max_round_trips,omitempty" json:"max_round_trips,omitempty"`
}

// MRTREnabled reports the resolved master switch: nil (absent) is the TRUE
// default; an explicit false is honored.
func (m MRTRConfig) MRTREnabled() bool {
	return m.Enabled == nil || *m.Enabled
}

// MCPServerConfig defines how to launch an MCP server.
type MCPServerConfig struct {
	Transport string `yaml:"transport,omitempty" json:"transport,omitempty"` // "stdio" | "http"; default "stdio"

	// stdio fields (existing)
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// http fields (new)
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`

	// Timeout bounds the initialization handshake (initialize + tools/list);
	// empty = the mcp package default. Invalid values are rejected on the UI
	// save path and fail soft on the load path.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`

	// CallTimeout bounds a single tools/call invocation; empty inherits
	// Timeout. Same save-rejects / load-fails-soft handling.
	CallTimeout string `yaml:"call_timeout,omitempty" json:"call_timeout,omitempty"`

	// Mode is the LEGACY per-server activation key: the load pipeline folds
	// it into capabilities.mcp.<name> (both contexts) and always erases it —
	// the key disappears at the next save. Unrecognized values fail soft to
	// "auto"; json:"-" (the wire stopped carrying it), the YAML tag kept so
	// legacy configs load and migrate. See specs/domains/capabilities.md.
	Mode string `yaml:"mode,omitempty" json:"-"`
}

// CapabilityModes is one capability entry's activation modes, one per
// execution context (chat / code tasks); empty IS "auto". See
// specs/domains/capabilities.md.
type CapabilityModes struct {
	ChatMode string `yaml:"chat_mode,omitempty" json:"chat_mode,omitempty"`
	CodeMode string `yaml:"code_mode,omitempty" json:"code_mode,omitempty"`
}

// CapabilitiesConfig is the top-level capabilities: section, each map keyed
// by capability name; a missing name is "auto" in both contexts. Normalized
// at load (both-empty entries and stale mcp names dropped). See
// specs/domains/capabilities.md.
type CapabilitiesConfig struct {
	Skills map[string]CapabilityModes `yaml:"skills,omitempty" json:"skills,omitempty"`
	Agents map[string]CapabilityModes `yaml:"agents,omitempty" json:"agents,omitempty"`
	MCP    map[string]CapabilityModes `yaml:"mcp,omitempty" json:"mcp,omitempty"`
}

// RouterConfig holds router settings.
type RouterConfig struct {
	HistoryWindow int `yaml:"history_window"`
}

// ToolResultBudgetConfig configures tool result size limits to prevent single tool outputs
// from consuming too much of the context window.
type ToolResultBudgetConfig struct {
	HardCapTokens   int     `yaml:"hard_cap_tokens"`   // absolute max tokens per tool result (default: 4096)
	MaxFillFraction float64 `yaml:"max_fill_fraction"` // max fraction of available context space (default: 0.3)
	CacheTTLSeconds int     `yaml:"cacheTTLSeconds"`   // TTL in seconds for MCP tool cache entries (default: 300)
}

// ToolOutputPruningConfig configures selective pruning of old tool outputs to save context.
type ToolOutputPruningConfig struct {
	KeepLastN        int      `yaml:"keepLastN"`
	ProtectedTools   []string `yaml:"protectedTools"`
	ThresholdPercent float64  `yaml:"thresholdPercent"` // Context fill % below which pruning is skipped (default: 50)
}

// HistoryMutationConfig configures regular (non-emergency) history mutation,
// reducing O(n²) replay cost: unlike emergency compaction it runs on every
// BuildPrompt call, replacing old tool results with cache references.
type HistoryMutationConfig struct {
	ToolResultEvictionStep int  `yaml:"toolResultEvictionStep"` // evict tool results to cache refs after N steps (default: 10)
	CohortSize             int  `yaml:"cohortSize"`             // advance eviction/pruning boundaries in K-step cohorts (default: 5; 1 = legacy per-step advance)
	EvictStepStatus        bool `yaml:"evictStepStatus"`        // evict update_checklist results immediately
	DedupRepeatedReads     bool `yaml:"dedupRepeatedReads"`     // replace duplicate file reads with reference
}

// CircuitBreakerConfig holds circuit breaker thresholds for executor protection.
type CircuitBreakerConfig struct {
	RepeatNudgeThreshold         int `yaml:"repeatNudgeThreshold"`         // consecutive identical tool calls before nudge
	RepeatAbortThreshold         int `yaml:"repeatAbortThreshold"`         // consecutive identical tool calls before abort
	TruncationAbortThreshold     int `yaml:"truncationAbortThreshold"`     // consecutive truncated responses before abort
	ParseErrorAbortThreshold     int `yaml:"parseErrorAbortThreshold"`     // consecutive parse errors before abort
	FruitlessNudgeThreshold      int `yaml:"fruitlessNudgeThreshold"`      // consecutive minimal-result calls before nudge (default: 4)
	FruitlessAbortThreshold      int `yaml:"fruitlessAbortThreshold"`      // consecutive minimal-result calls before abort (default: 6)
	FruitlessMaxResultLen        int `yaml:"fruitlessMaxResultLen"`        // result length at or below which a call is "fruitless" (default: 32)
	SameToolRepeatNudgeThreshold int `yaml:"sameToolRepeatNudgeThreshold"` // same tool with varied args, similar results (default: 6)
	SameToolRepeatAbortThreshold int `yaml:"sameToolRepeatAbortThreshold"` // abort threshold (default: 10)
	SameToolResultSizeDelta      int `yaml:"sameToolResultSizeDelta"`      // max result length difference to consider "similar" (default: 64)
}

// ExecutorConfig holds executor settings.
type ExecutorConfig struct {
	MaxRetries         int                     `yaml:"max_retries"`
	OutputTokenReserve int                     `yaml:"output_token_reserve"`
	Compaction         CompactionConfig        `yaml:"compaction"`
	ToolResultBudget   ToolResultBudgetConfig  `yaml:"tool_result_budget"`
	ToolOutputPruning  ToolOutputPruningConfig `yaml:"toolOutputPruning"`
	HistoryMutation    HistoryMutationConfig   `yaml:"historyMutation"`
	CircuitBreaker     CircuitBreakerConfig    `yaml:"circuitBreaker"`
	// VerifyOnEdit runs a config-authored verification command after every
	// successful file edit in CODE tasks and injects bounded output as a
	// system observation; default off, never model-authored. See
	// specs/domains/verify-on-edit.md.
	VerifyOnEdit VerifyOnEditConfig `yaml:"verify_on_edit"`
}

// VerifyOnEditConfig holds the verify-on-edit settings. The zero value is a
// fully disabled no-op.
type VerifyOnEditConfig struct {
	Enabled bool `yaml:"enabled"`
	// Command is the shell command run after a successful write_file/
	// edit_file call: the execute-group deny policy and blocklist still
	// apply, but being user-configured it skips interactive confirmation.
	Command string `yaml:"command"`
	// Timeout is a Go duration; empty/invalid → 2m, clamped (with a warning)
	// by timeouts.bashMaxTimeout. See specs/domains/verify-on-edit.md.
	Timeout string `yaml:"timeout"`
	// MaxOutputChars caps the verification output injected into the model
	// context (truncated with a marker); 0 = the SDK default.
	MaxOutputChars int `yaml:"max_output_chars"`
}

// CompactionConfig holds context compaction settings.
type CompactionConfig struct {
	SlidingWindow       SlidingWindowConfig      `yaml:"sliding_window"`
	Summarization       SummarizationConfig      `yaml:"summarization"`
	Hierarchical        HierarchicalConfig       `yaml:"hierarchical"`
	Thresholds          CompactionThresholds     `yaml:"thresholds"`
	MaxSummarizeTokens  int                      `yaml:"maxSummarizeTokens"`  // max tokens for summarization LLM calls (default: 16000)
	ObservationTruncate int                      `yaml:"observationTruncate"` // chars to truncate observations in summaries (default: 500)
	SafetyMarginPercent int                      `yaml:"safetyMarginPercent"` // % of context window reserved as safety margin (default: 5)
	Forecast            CompactionForecastConfig `yaml:"forecast"`            // compression-ratio forecast seeds for manual-compaction prediction
}

// CompactionForecastConfig holds the compression-ratio forecast seeds for the
// LLM-backed manual-compaction strategies (EWMA-calibrated in the
// orchestrator): affects only the predicted reclaim, never strategy
// availability. See specs/domains/memory/compaction.md.
type CompactionForecastConfig struct {
	SummarizationRatio       float64 `yaml:"summarization_ratio"`        // summarization + hierarchical middle (default: 0.3)
	HierarchicalDistantRatio float64 `yaml:"hierarchical_distant_ratio"` // hierarchical distant zone (default: 0.15)
	HierarchicalMiddleRatio  float64 `yaml:"hierarchical_middle_ratio"`  // hierarchical middle zone (default: 0.3)
}

// CompactionThresholds defines context window usage thresholds for compaction triggers.
type CompactionThresholds struct {
	PredictivePercent int `yaml:"predictive_percent"`
	WarningPercent    int `yaml:"warning_percent"`
	EmergencyPercent  int `yaml:"emergency_percent"`
	PreWarningPercent int `yaml:"pre_warning_percent"`
}

// SlidingWindowConfig configures sliding window compaction.
type SlidingWindowConfig struct {
	KeepFirst int `yaml:"keep_first"`
	KeepLast  int `yaml:"keep_last"`
}

// SummarizationConfig configures summarization compaction.
type SummarizationConfig struct {
	BlockSize int `yaml:"block_size"`
	KeepLast  int `yaml:"keepLast"` // number of recent steps to preserve verbatim (default: 5)
}

// HierarchicalConfig configures hierarchical compaction.
type HierarchicalConfig struct {
	EnabledAboveSteps int     `yaml:"enabled_above_steps"`
	DistantRatio      float64 `yaml:"distantRatio"` // ratio for distant zone (default: 0.4)
	MiddleRatio       float64 `yaml:"middleRatio"`  // ratio for middle zone (default: 0.3)
	RecentRatio       float64 `yaml:"recentRatio"`  // ratio for recent zone (default: 0.3)
}

// InjectionDefenseConfig holds prompt injection defense settings.
type InjectionDefenseConfig struct {
	Enabled *bool `yaml:"enabled"` // pointer to distinguish "not set" from "false"; nil defaults to true
}

// Tool group names for the security.groups schema: a fixed set; every
// non-internal tool maps into exactly one group via its ToolGroup (ADR-024).
const (
	ToolGroupLocalRead   = "local_read"   // read-only access to local workspace files
	ToolGroupRemoteRead  = "remote_read"  // read-only access to remote resources (web_fetch, web_search)
	ToolGroupExecute     = "execute"      // shell execution (bash_exec, posh_exec)
	ToolGroupLocalWrite  = "local_write"  // writes to local workspace files
	ToolGroupLocalMCP    = "local_mcp"    // MCP servers launched locally (stdio)
	ToolGroupRemoteMCP   = "remote_mcp"   // MCP servers reached over the network (http)
	ToolGroupRemoteWrite = "remote_write" // writes to remote resources (e.g. remote MCP mutations)

	// ToolGroupSystem is the reserved internal-tools group: policy fixed
	// (always allowed, never confirmed); MUST NOT appear in config.yaml —
	// validation rejects it so the bypass cannot be widened from config.
	ToolGroupSystem = "system"
)

// Policy values accepted by security.groups.<group>.policy.
const (
	GroupPolicyAllow       = "allow"        // execute without confirmation
	GroupPolicyUserConfirm = "user_confirm" // ask the user before each call
	GroupPolicyDeny        = "deny"         // refuse to execute
)

// Mode values accepted by security.autonomy_mode — the unified autonomy
// posture replacing the former autonomy booleans. The core mirror
// (core.AutonomyMode*) is pinned to this dictionary by configadapter_test.
const (
	// AutonomyModeStandard is the default posture: every interactive prompt
	// (tool confirmations, step-limit cards, ask_user, review prompt)
	// reaches a human.
	AutonomyModeStandard = "standard"
	// AutonomyModeAssisted lets the strict OWASP ASI judge resolve escalated
	// calls (the former Smart Approve toggle): only a strict ALLOW skips the
	// UI; every other outcome still asks the user.
	AutonomyModeAssisted = "assisted"
	// AutonomyModeSilent is the unattended posture (the former
	// security.silent_mode.enabled=true): the four silent-mode sub-policies
	// resolve the interactive prompts without a human.
	AutonomyModeSilent = "silent"
)

// Mode values accepted by security.silent_mode.tool_confirm.mode: how a
// silent-mode tool call that would normally open a confirmation card
// resolves without a human.
const (
	// SilentToolConfirmJudge routes through the strict judge; a strict ALLOW
	// executes — the silent terminal deliberately drops the interactive
	// canonical backstop (audited). A fail-closed CONFIRM follows
	// security.silent_mode.user_confirm. Default.
	SilentToolConfirmJudge = "judge"
	// SilentToolConfirmAllow executes calls with no hard safety reason; a
	// HARD reason escalates to the strict judge.
	SilentToolConfirmAllow = "allow"
	SilentToolConfirmDeny  = "deny" // blocks every confirmation-gated call
)

// Mode values accepted by security.silent_mode.user_confirm.mode: refines the
// tool_confirm terminal for a fail-closed CONFIRM outcome; never governs a
// deliberate judge DENY or ALLOW. See specs/architecture/security-model.md.
const (
	SilentUserConfirmConfirm  = "confirm"  // executes unattended, audited as an allow — most permissive
	SilentUserConfirmDeny     = "deny"     // fail-closed default: auto-denies with the reasoning
	SilentUserConfirmEscalate = "escalate" // falls back to the blocking card — least permissive
)

// Mode values accepted by security.silent_mode.step_limit.mode: what the
// execution loops do at a step-limit boundary. "auto" lets the strict loop
// judge decide; the rest pin one response without consulting the judge.
const (
	SilentStepLimitAuto        = "auto"         // judge decides from the trajectory; fail-closed to deny. Default.
	SilentStepLimitAllowOnce   = "allow_once"   // exactly one more step
	SilentStepLimitAllowMore   = "allow_more"   // a fresh batch of steps
	SilentStepLimitAllowAlways = "allow_always" // suspends the step budget entirely
	SilentStepLimitDeny        = "deny"         // halts at the boundary and reports it, with NO card
	SilentStepLimitStop        = "stop"         // keeps the blocking card — opts this gate out of silent mode
)

// Mode values accepted by security.silent_mode.ask_user.mode (ask_user
// availability under silent mode).
const (
	SilentAskUserDisable = "disable" // registered with a nil callback — calls resolve "not available". Default.
	SilentAskUserEnable  = "enable"  // keeps the ask_user tool registered
)

// TrustedGitRepo is one security.trusted_git_repos entry: a repository whose
// untrusted-git-config intake warning the user explicitly dismissed. Path is
// the absolute, Clean-ed work-tree root; Fingerprint identifies the captured
// git-config snapshot (a later scan diffs against it and reinstates the
// warning on change) and SemanticFingerprint its dangerous semantic content —
// the trust lifecycle is bound to the semantic identity, so benign
// branch/alias churn no longer evicts trust while any semantic change still
// does. Empty fingerprints mark pre-fingerprinting records the backend
// migrates on next open (fail-closed eviction when the semantic identity
// cannot be recovered).
type TrustedGitRepo struct {
	Path                string `yaml:"path"`
	Fingerprint         string `yaml:"fingerprint,omitempty"`
	SemanticFingerprint string `yaml:"semantic_fingerprint,omitempty"`
}

// UnmarshalYAML accepts both the current mapping form
// ({path, fingerprint, semantic_fingerprint}) and the legacy bare-path string
// form; a legacy string migrates to a Path with empty fingerprints, preserving
// warning suppression without inventing a snapshot that was never captured.
func (r *TrustedGitRepo) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		r.Path = value.Value
		r.Fingerprint = ""
		r.SemanticFingerprint = ""
		return nil
	}
	type plain TrustedGitRepo
	var p plain
	if err := value.Decode(&p); err != nil {
		return err
	}
	*r = TrustedGitRepo(p)
	return nil
}

// validateGitSemanticFingerprint checks a trusted_git_repos entry's
// semantic_fingerprint: empty (not yet migrated) or the 64-character hex
// SHA-256 the scanner writes — anything else can never match a computed
// value and would silently turn every later open into a trust eviction.
func validateGitSemanticFingerprint(v string) error {
	if v == "" {
		return nil
	}
	if len(v) != 64 {
		return errors.New("semantic_fingerprint must be a 64-character hex SHA-256 or empty")
	}
	if _, err := hex.DecodeString(v); err != nil {
		return fmt.Errorf("semantic_fingerprint must be hex: %w", err)
	}
	return nil
}

// SecurityConfig holds security settings.
type SecurityConfig struct {
	InjectionDefense InjectionDefenseConfig `yaml:"injection_defense"`

	// Groups is the tool-security schema: a fixed set of tool groups, each
	// with its own policy (plus an execute-only command blocklist). See the
	// ToolGroup* constants and defaults.go for names and default policies.
	Groups map[string]GroupPolicyConfig `yaml:"groups"`

	// AutoApproveWorkspaceWrites auto-executes the local-write tools when all
	// paths stay within the session workspace (symlink traversals still
	// confirm). See specs/architecture/security-model.md.
	AutoApproveWorkspaceWrites bool `yaml:"auto_approve_workspace_writes"`

	// AutonomyMode is the unified autonomy posture; pre-enum configs carry
	// the two legacy keys, migrated by migrateLegacyAutonomyMode (silent
	// wins); an unknown value fails safe to standard with a warning.
	AutonomyMode string `yaml:"autonomy_mode"`

	// LegacySmartApprove is the load-time mirror of the pre-enum
	// smart_approve key: yaml-decode only, migrated (or dropped) by
	// migrateLegacyAutonomyMode — the blacklist_migration.go pattern; never
	// persisted.
	LegacySmartApprove *bool `yaml:"smart_approve,omitempty" json:"-"`

	// SilentMode is the silent-mode sub-policy container; live only while
	// AutonomyMode is "silent". See SilentModeConfig.
	SilentMode SilentModeConfig `yaml:"silent_mode"`

	// AgentsMDMaxBytes caps the AGENTS.md content injected into prompts —
	// workspace-controlled untrusted input. 0 = default (65536), -1 = no cap
	// (use with caution).
	AgentsMDMaxBytes int `yaml:"agents_md_max_bytes"`

	// TrustedGitRepos lists roots whose untrusted-git-config warning was
	// dismissed via "Trust this repo"; mirrored into the core/gittrust
	// registry the spawn layer consults. Exact path matching; default empty.
	TrustedGitRepos []TrustedGitRepo `yaml:"trusted_git_repos,omitempty"`

	// HardenGitRepos lists roots always treated as hardened: the warning is
	// never suppressed and the root is excluded from the trust list (mutual
	// exclusion enforced by validation). Default: empty.
	HardenGitRepos []string `yaml:"harden_git_repos,omitempty"`
}

// GroupPolicyConfig holds per-group security policy configuration
// (security.groups.<group>).
type GroupPolicyConfig struct {
	Policy string `yaml:"policy"` // "allow"|"user_confirm"|"deny"
	// Blocklist holds regex patterns applied to shell commands (execute group
	// only — validation rejects it elsewhere): a match forces confirmation
	// regardless of Policy. Empty by default (ADR-052); purely user-authored.
	Blocklist []string `yaml:"blocklist,omitempty" json:"blocklist,omitempty"`

	// LegacyBlacklist is the load-time mirror of the pre-rename blacklist
	// key: yaml-decode only, migrated into Blocklist (or dropped) by
	// migrateLegacyGroupBlacklists; never persisted.
	LegacyBlacklist []string `yaml:"blacklist,omitempty" json:"-"`
}

// SilentModeConfig is security.silent_mode: the four unattended-operation
// sub-policies over the interactive decisions the execution loops would
// otherwise punt to a human (tool confirmation refined by user_confirm).
// Live only while autonomy mode is "silent"; accepted Mode values live on
// the Silent* enums and specs/architecture/security-model.md — silent mode
// replaces only the human ANSWER, never the gate.
type SilentModeConfig struct {
	// LegacyEnabled is the load-time mirror of the pre-enum
	// `silent_mode.enabled` key: yaml-decode only, migrated into
	// AutonomyMode (or dropped) by migrateLegacyAutonomyMode; never
	// persisted.
	LegacyEnabled *bool `yaml:"enabled,omitempty" json:"-"`

	// ToolConfirm resolves a tool call that would open a confirmation card.
	// Default mode: "judge".
	ToolConfirm SilentSubPolicyConfig `yaml:"tool_confirm"`
	// UserConfirm refines the ToolConfirm terminal for a fail-closed CONFIRM
	// outcome ("confirm" executes unattended, "escalate" opens the card,
	// "deny" auto-denies); default "deny".
	UserConfirm SilentSubPolicyConfig `yaml:"user_confirm"`
	StepLimit   SilentSubPolicyConfig `yaml:"step_limit"` // resolves the step-budget-exhaustion card; default "auto"
	AskUser     SilentSubPolicyConfig `yaml:"ask_user"`   // ask_user tool availability; default "disable"
}

// SilentSubPolicyConfig is one silent-mode sub-policy: a single Mode drawn
// from that sub-policy's enum.
type SilentSubPolicyConfig struct {
	Mode string `yaml:"mode"`
}

// ValidateSilentMode checks every sub-policy Mode against its enum; shared
// by config validation and the runtime security-settings update, so the UI
// can never store what the loader would reject. Empty passes (defaults
// already seeded).
func ValidateSilentMode(sm SilentModeConfig) error {
	checks := []struct {
		name    string
		mode    string
		allowed []string
	}{
		{"tool_confirm", sm.ToolConfirm.Mode, []string{SilentToolConfirmJudge, SilentToolConfirmAllow, SilentToolConfirmDeny}},
		{"user_confirm", sm.UserConfirm.Mode, []string{SilentUserConfirmConfirm, SilentUserConfirmDeny, SilentUserConfirmEscalate}},
		{"step_limit", sm.StepLimit.Mode, []string{SilentStepLimitAuto, SilentStepLimitAllowOnce, SilentStepLimitAllowMore, SilentStepLimitAllowAlways, SilentStepLimitDeny, SilentStepLimitStop}},
		{"ask_user", sm.AskUser.Mode, []string{SilentAskUserDisable, SilentAskUserEnable}},
	}
	for _, c := range checks {
		if c.mode == "" {
			continue // unset → default seeded by ApplyDefaults
		}
		valid := false
		for _, a := range c.allowed {
			if c.mode == a {
				valid = true
				break
			}
		}
		if !valid {
			return fmt.Errorf(
				"security.silent_mode.%s.mode has invalid value %q; must be one of: %s",
				c.name, c.mode, strings.Join(c.allowed, ", "),
			)
		}
	}
	return nil
}

// SilentModeDefaults returns the canonical default configuration — the
// single source of truth for ApplyDefaults and the runtime update.
func SilentModeDefaults() SilentModeConfig {
	return SilentModeConfig{
		ToolConfirm: SilentSubPolicyConfig{Mode: SilentToolConfirmJudge},
		UserConfirm: SilentSubPolicyConfig{Mode: SilentUserConfirmDeny},
		StepLimit:   SilentSubPolicyConfig{Mode: SilentStepLimitAuto},
		AskUser:     SilentSubPolicyConfig{Mode: SilentAskUserDisable},
	}
}

// ApplySilentModeDefaults fills each unset (empty) sub-policy mode with its
// default. An explicit mode is preserved.
func ApplySilentModeDefaults(sm *SilentModeConfig) {
	d := SilentModeDefaults()
	if sm.ToolConfirm.Mode == "" {
		sm.ToolConfirm.Mode = d.ToolConfirm.Mode
	}
	if sm.UserConfirm.Mode == "" {
		sm.UserConfirm.Mode = d.UserConfirm.Mode
	}
	if sm.StepLimit.Mode == "" {
		sm.StepLimit.Mode = d.StepLimit.Mode
	}
	if sm.AskUser.Mode == "" {
		sm.AskUser.Mode = d.AskUser.Mode
	}
}

// AskUserDisabled reports whether autonomy mode is "silent" AND ask_user is
// disabled — the predicate suppressing ask_user registration; the core
// mirror is pinned to it by configadapter_test.
func (s SecurityConfig) AskUserDisabled() bool {
	return s.AutonomyMode == AutonomyModeSilent && s.SilentMode.AskUser.Mode == SilentAskUserDisable
}

// migrateLegacyAutonomyMode migrates the pre-enum autonomy booleans onto the
// unified SecurityConfig.AutonomyMode enum — the blacklist_migration.go
// load-time pattern. An explicit security.autonomy_mode decides (unknown
// fails SAFE to standard — a newer app's value must not brick startup);
// otherwise the legacy keys are honored, silent_mode winning. Mirrors are
// cleared unconditionally (stale keys vanish at the next Save); every case
// is reported as a load warning.
func migrateLegacyAutonomyMode(sec *SecurityConfig) []string {
	legacySmart := sec.LegacySmartApprove
	legacySilent := sec.SilentMode.LegacyEnabled
	sec.LegacySmartApprove = nil
	sec.SilentMode.LegacyEnabled = nil

	if sec.AutonomyMode != "" {
		switch sec.AutonomyMode {
		case AutonomyModeStandard, AutonomyModeAssisted, AutonomyModeSilent:
		default:
			warning := fmt.Sprintf(
				"security.autonomy_mode has unknown value %q; falling back to %q (must be one of: %s, %s, %s)",
				sec.AutonomyMode, AutonomyModeStandard, AutonomyModeStandard, AutonomyModeAssisted, AutonomyModeSilent,
			)
			sec.AutonomyMode = AutonomyModeStandard
			if legacySmart != nil || legacySilent != nil {
				warning += "; legacy security.smart_approve / security.silent_mode.enabled keys were ignored and are dropped at the next save"
			}
			return []string{warning}
		}
		if legacySmart != nil || legacySilent != nil {
			return []string{
				"security.autonomy_mode is set: legacy security.smart_approve / security.silent_mode.enabled keys were ignored and are dropped at the next save",
			}
		}
		return nil
	}

	mode := AutonomyModeStandard
	switch {
	case legacySilent != nil && *legacySilent:
		mode = AutonomyModeSilent // explicit unattended posture wins
	case legacySmart != nil && *legacySmart:
		mode = AutonomyModeAssisted
	}
	sec.AutonomyMode = mode
	if legacySmart != nil || legacySilent != nil {
		return []string{
			fmt.Sprintf(
				"legacy security.smart_approve / security.silent_mode.enabled keys are deprecated and were migrated to security.autonomy_mode: %s; they are dropped at the next save",
				mode,
			),
		}
	}
	return nil
}

// SearchConfig holds web search configuration.
type SearchConfig struct {
	Provider string `yaml:"provider"`
	APIKey   string `yaml:"api_key"`
	// BaseURL is the self-hosted SearXNG instance URL; only used when
	// Provider is "searxng" (validated by ValidateSearchBaseURL, seeded to
	// websearch.DefaultSearxngBaseURL by ApplyDefaults).
	BaseURL string `yaml:"base_url"`
}

// ToolLimitsConfig holds configurable limits for builtin tools.
// These limits prevent tool outputs from consuming excessive context.
type ToolLimitsConfig struct {
	// File read limits
	ReadDefaultLines int `yaml:"readDefaultLines"` // max lines per read call (default: 2000)

	// Search limits
	WebSearchMaxResults int `yaml:"webSearchMaxResults"` // max web search results (default: 5)

	// Glob limits (runaway-walk protection). Together they make a single glob
	// walk bounded so a symlink loop or an enormous directory tree can neither
	// hang the tool nor exhaust memory. *int: an absent key (nil) takes the
	// default; an explicit 0 disables the respective budget.
	GlobMaxEntries *int `yaml:"globMaxEntries"` // max filesystem entries visited per glob walk before abort (nil = default 500000; 0 = no entry budget)
	GlobMaxResults *int `yaml:"globMaxResults"` // max matching paths collected per glob walk before abort (nil = default 10000; 0 = unlimited)

	// Per-tool Stage 1 truncation defaults (line/byte-based, applied before token budget).
	// If omitted for a tool, no Stage 1 truncation is applied.
	PerToolTruncation map[string]ToolTruncationConfig `yaml:"perToolTruncation"`
}

// ToolTruncationConfig — per-tool truncation settings for the universal caching layer.
type ToolTruncationConfig struct {
	MaxLines int `yaml:"maxLines"` // 0 = no line-based truncation
	MaxBytes int `yaml:"maxBytes"` // 0 = no byte-based truncation
}

// TimeoutsConfig holds configurable timeout values for various operations.
// YAMLNilAwareList is a []string whose nil state survives Save→Load: yaml.v3
// marshals a plain nil slice as `[]`, which would reload as an explicit empty
// list — MarshalYAML renders nil as YAML null, passing non-nil slices
// (explicit empty included) through verbatim.
type YAMLNilAwareList []string

func (l YAMLNilAwareList) MarshalYAML() (interface{}, error) {
	if l == nil {
		return nil, nil
	}
	return []string(l), nil
}

type TimeoutsConfig struct {
	BashMaxTimeout  int  `yaml:"bashMaxTimeout"`  // seconds, default: 120
	BashWaitDelay   int  `yaml:"bashWaitDelay"`   // seconds, default: 5
	RipgrepTimeout  int  `yaml:"ripgrepTimeout"`  // seconds, default: 60
	GlobTimeout     *int `yaml:"globTimeout"`     // seconds; wall-clock budget for a single glob walk (nil = default 30; 0 = no timeout)
	ToolCallTimeout *int `yaml:"toolCallTimeout"` // seconds; ceiling for a SINGLE tool call in the ReAct loop, applied to the main and every subagent executor (nil = default 300 (5 min); 0 = disabled); MCP-sourced calls are exempt — the engine's own per-leg/elicitation/task budgets bound them
	// ToolCallTimeoutExemptTools replaces the ceiling's exempt tool-NAME set
	// (Conductor/executor loops only — not a capability group; the E2S
	// watchdog keeps its own set). Absent (nil) follows fl1nt/agent's built-in
	// default, resolved at runtime and never persisted; an explicit list
	// replaces it wholesale ("no exemptions" = explicit empty). The three
	// wait tools are exempt unconditionally regardless of this knob (fl1nt/agent's
	// alwaysExemptWaitTools): no list, not even an empty one, can ever hand
	// them to the ceiling. A stored list equal to the built-in default may be
	// an older build's leftover — deleting the key re-follows the built-in
	// set. YAMLNilAwareList preserves absent-vs-empty through Save.
	ToolCallTimeoutExemptTools YAMLNilAwareList `yaml:"toolCallTimeoutExemptTools"`
	WebFetchTimeout            int              `yaml:"webFetchTimeout"`          // seconds, default: 30
	WebFetchProxyTimeout       int              `yaml:"webFetchProxyTimeout"`     // seconds, default: 30 — per-attempt web fetch timeout used when the proxy is enabled
	WebFetchRetries            int              `yaml:"webFetchRetries"`          // retry count (not seconds) for failed web fetches; each retry doubles the active timeout (webFetchTimeout, or webFetchProxyTimeout when the proxy is on), default: 2
	WebSearchTimeout           int              `yaml:"webSearchTimeout"`         // seconds, default: 30
	PersistenceTimeout         int              `yaml:"persistenceTimeout"`       // seconds, default: 5
	LLMRequestTimeout          int              `yaml:"llmRequestTimeout"`        // seconds; the main chat loop. Under the adaptive budget (ADR-071): >0 is a FIXED, never-escalated override, 0 (the default) means "no opinion" and the trained per-model budgets govern; with the adaptive budget disabled it keeps the legacy fixed semantics (0 behaves as 600).
	ServiceLLMRequestTimeout   int              `yaml:"serviceLLMRequestTimeout"` // seconds, default: 600 (10 min) — one-shot service LLM requests (session title, commit message, prompt optimization); one budget for the whole client exchange incl. auto-retry re-sends
	GitCommitTimeout           int              `yaml:"gitCommitTimeout"`         // seconds, default: 300 (5 min) — git commit spawn (rev-parse and other quick git probes keep the fast 30s timeout)
	// AdaptiveBudget configures the adaptive per-model LLM request budget
	// (ADR-071). See AdaptiveBudgetConfig.
	AdaptiveBudget AdaptiveBudgetConfig `yaml:"adaptive_budget"`
}

// ShutdownConfig bounds the application teardown; the desktop layer arms one
// hard watchdog over the whole teardown (Error log + forced exit), so a
// silent hang on quit is impossible.
type ShutdownConfig struct {
	// HardDeadline is the total seconds budget for the whole teardown; on
	// expiry the desktop logs at Error and exits. 0/omitted = 60 — roomy
	// enough that a bounded child-process stop never truncates under it; a
	// shorter deadline can cut a stop short and the detached child may
	// outlive the process.
	HardDeadline int `yaml:"hardDeadline"`
}

// AdaptiveBudgetConfig holds the adaptive per-model LLM request budget
// kill-switch (ADR-071 D11): enabled (the default) arms every main-agent
// request with a per-model deadline learned from live traffic; disabled
// restores the fixed regime. See specs/domains/llm-providers.md.
type AdaptiveBudgetConfig struct {
	// Enabled is the kill-switch (*bool so an explicit false survives
	// defaults; nil = unset → true).
	Enabled *bool `yaml:"enabled"`
}

// OrchestrationConfig holds orchestration-specific limits and settings.
type OrchestrationConfig struct {
	MaxDependencyContextChars int `yaml:"maxDependencyContextChars"` // default: 8000
	MaxSummaryLength          int `yaml:"maxSummaryLength"`          // default: 500
	MaxJudgeCacheSize         int `yaml:"maxJudgeCacheSize"`         // default: 1000
	// MaxRedelegationDepth caps recursive delegation when allow_redelegate is
	// true (ASI07-R6). 0 means "use the orchestrator default" (currently 2).
	MaxRedelegationDepth int `yaml:"maxRedelegationDepth"` // default: 2
}

// GoalLoopConfig holds goal-mode settings: Verification selects the verifier
// ("independent" default | "off" — met on the finish report's word); Suggest gates
// the post-routing goal-mode suggestion. See specs/domains/goal-mode.md, ADR-086.
type GoalLoopConfig struct {
	Verification string            `yaml:"verification"` // "independent" | "off"; default "independent"
	Suggest      GoalSuggestConfig `yaml:"suggest"`
}

// GoalSuggestConfig holds the goal-mode suggestion gate settings.
type GoalSuggestConfig struct {
	Enabled *bool `yaml:"enabled"` // nil defaults to true; explicit false opts out entirely
	// MinComplexity is the routing-complexity floor below which the
	// suitability classifier is never consulted (default 3).
	MinComplexity int `yaml:"min_complexity"`
}

// SuggestEnabled resolves the effective feature gate: unset (nil) means on.
func (c GoalSuggestConfig) SuggestEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// PromptSuggestionsConfig gates the follow-up prompts (ADR-088): a fail-open
// one-shot service call suggests next prompts after a task outcome.
type PromptSuggestionsConfig struct {
	// Enabled gates the whole feature; nil defaults to true — explicit false
	// means zero LLM calls, zero store writes, zero events.
	Enabled *bool `yaml:"enabled"`
}

// SuggestionsEnabled resolves the effective gate: unset means on (ADR-088
// D9 — the section is the documented opt-out extension point).
func (c PromptSuggestionsConfig) SuggestionsEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// AnswerPresentationConfig gates the answer presenter (ADR-154, amended by
// ADR-156): a MANUAL one-shot service call that classifies a final answer
// and, unless the category is prose (the decline), emits a lint-verified
// self-contained HTML body fragment rendered in a sandboxed iframe. Nothing
// generates automatically.
type AnswerPresentationConfig struct {
	// Enabled is the subsystem's own gate; DEFAULT FALSE — unlike the cheap
	// prompt suggestions, every generation is a real token cost and a new
	// executable-content surface. The effective gate is the conjunction with
	// experimental.enabled (resolved at the adapter, the service_models
	// pattern), so both switches must be on for any generation to run.
	Enabled bool `yaml:"enabled"`
}

// SidebarPackConfig gates one sidebar feature surface. For Research the gate
// also owns the surface's globally-seeded skill/agent pack: a disabled gate
// hides the sidebar button and unseeds the pack copies; enabling it reseeds
// them (seedGlobalPacks). For Specs the gate is visibility-only (ADR-126 —
// no shipped skillset, no seed, no unseed). See the sidebar-packs ADR,
// ADR-126 and specs/domains/{research,specs}.md.
type SidebarPackConfig struct {
	// Enabled is the surface's master gate; nil defaults to true — explicit
	// false is the only way the Research pack goes unseeded (Specs never
	// seeds anything).
	Enabled *bool `yaml:"enabled"`
}

// PackEnabled resolves the effective surface gate: unset means on (the
// seeded-pack default predates the gate).
func (c SidebarPackConfig) PackEnabled() bool {
	return c.Enabled == nil || *c.Enabled
}

// SkillsConfig holds Agent Skills discovery configuration.
type SkillsConfig struct {
	// Dirs lists skill discovery directories in priority order (highest
	// first); absolute or relative to the agent directory (~/.c0wrk).
	Dirs []string `yaml:"dirs"`

	// AllowResourceRoots gates whether the directories of the skills
	// activated on a request join the session's allowed containment roots,
	// letting read_file/glob/list_directory read skill resources without a
	// confirmation card. nil (absent) is the TRUE default — the seeded
	// posture; an explicit false restores confirmation-gated reads.
	AllowResourceRoots *bool `yaml:"allow_resource_roots"`
}

// ResourceRootsAllowed reports the resolved skills.allow_resource_roots
// gate: nil (absent) is the TRUE default; an explicit false is honored.
func (c SkillsConfig) ResourceRootsAllowed() bool {
	return c.AllowResourceRoots == nil || *c.AllowResourceRoots
}

// AgentsConfig holds Subagent Profile (AGENT.md) discovery configuration.
// Mirrors SkillsConfig; the project-local .agents/agents directory is always
// scanned automatically (core/builder.go) and needs no entry here.
type AgentsConfig struct {
	// Dirs lists profile discovery directories in priority order (highest
	// first); absolute or relative to the agent dir.
	Dirs []string `yaml:"dirs"`

	// MaxParallelSubagents caps concurrent subagent execution through the
	// launcher's shared limiter (delegate tool, async and plan waves);
	// <= 0 → the default (4). Bounding concurrency bounds the event burst
	// without changing results or their order.
	MaxParallelSubagents int `yaml:"max_parallel_subagents"`
}

// CommandsConfig holds custom command discovery configuration (ADR-096):
// markdown prompt templates invoked with a leading /name token.
type CommandsConfig struct {
	// Dirs lists command discovery directories in priority order (highest
	// first); absolute or relative to ~/.c0wrk. Mirrors SkillsConfig: the
	// project-local .agents/commands directory is always scanned
	// (backend/frontend_api_commands.go) and needs no entry here.
	Dirs []string `yaml:"dirs"`
}

// envVarPattern matches ${ENV_VAR} patterns for substitution.
var envVarPattern = regexp.MustCompile(`\$\{([^}]+)\}`)

// ExperimentalConfig gates features under active development behind one
// all-or-nothing master switch: the E2S mode and the web-access sidecar
// (compound with web_access.enabled, flip followed live). Model Profiles is
// NOT gated — it has its own master toggle.
type ExperimentalConfig struct {
	// Enabled is the master switch; false treats every gated feature as off
	// regardless of its own toggles. Default: false.
	Enabled bool `yaml:"enabled"`
}

// ModelProfilesPersistConfig is the persisted `model_profiles:` section: the
// two durable operator choices — the 26 variant knobs live in the profile
// catalog. Legacy inline small_llm.* keys are ignored and disappear at the
// next save. See specs/domains/model-profiles.md.
type ModelProfilesPersistConfig struct {
	// Enabled is the master toggle (no auto-detection); false ignores every
	// variant sub-toggle. Default: false.
	Enabled bool `yaml:"enabled"`

	// ActiveProfile is the id whose knob values form the effective runtime
	// configuration; ApplyDefaults seeds "generic", a retired predefined id
	// resolves to its replacement, an unknown id falls back to "generic"
	// with a warning — the run never fails.
	ActiveProfile string `yaml:"active_profile"`
}

// FindModelProfile returns the profile with the given id from the catalog, by
// value (the catalog slice is never exposed for mutation).
func FindModelProfile(profiles []ModelProfile, id string) (ModelProfile, bool) {
	for _, p := range profiles {
		if p.ID == id {
			return p, true
		}
	}
	return ModelProfile{}, false
}

// ResolveModelProfilesConfig builds the effective runtime ModelProfilesConfig
// from the persisted section against the catalog (predefined ∪ custom):
// known id → that profile; retired predefined id → its replacement + warning;
// empty/unknown → soft "generic" fallback + warning. Enabled carries over
// verbatim; the result owns its slices (the catalog is never exposed). The
// pointer-valued essential_tools.wait_tools knob collapses to a plain bool
// with nil → true (EssentialToolsConfig.Runtime).
func ResolveModelProfilesConfig(persist ModelProfilesPersistConfig, catalog []ModelProfile) (resolved ModelProfilesConfig, warnings []string) {
	var profile ModelProfile
	if id := persist.ActiveProfile; id != "" {
		if found, resolvedID, ok := FindModelProfileResolvingLegacy(catalog, id); ok {
			if resolvedID != id {
				warnings = append(warnings, fmt.Sprintf(
					"model_profiles.active_profile %q is a retired predefined id; resolving to the %q profile",
					id, resolvedID))
			}
			profile = found
		} else {
			warnings = append(warnings, fmt.Sprintf(
				"model_profiles.active_profile %q not found in the profile catalog; falling back to the %q profile",
				id, ModelProfilesGenericProfileID))
			profile, _ = FindPredefinedModelProfile(ModelProfilesGenericProfileID)
		}
	} else {
		warnings = append(warnings, "model_profiles.active_profile is empty; falling back to the \""+ModelProfilesGenericProfileID+"\" profile")
		profile, _ = FindPredefinedModelProfile(ModelProfilesGenericProfileID)
	}
	values := cloneModelProfileConfig(profile.Config)
	resolved = ModelProfilesConfig{
		Enabled:        persist.Enabled,
		EssentialTools: values.EssentialTools.Runtime(),
		SystemPrompt:   values.SystemPrompt,
		Sampling:       values.Sampling,
		LoopHardening:  values.LoopHardening,
		Context:        values.Context,
	}
	return resolved, warnings
}

// LoadModelProfilesCatalog assembles the full catalog: predefined entries
// plus custom profiles from <agentDir>/model-profiles.yaml; store problems
// come back as warnings — a damaged store never takes the catalog down.
func LoadModelProfilesCatalog(agentDir string) (catalog []ModelProfile, warnings []string) {
	custom, storeWarnings := LoadCustomModelProfiles(ModelProfilesPath(agentDir))
	catalog = PredefinedModelProfiles()
	return append(catalog, custom...), storeWarnings
}

// ModelProfilesConfig is the RESOLVED runtime view: the master toggle plus
// the active profile's 26 variant knobs. Not persisted (only
// enabled/active_profile are); each variant carries its own sub-toggle. See
// specs/domains/model-profiles.md.
type ModelProfilesConfig struct {
	// Enabled is the master toggle (no auto-detection); false ignores every
	// variant sub-toggle. Default: false.
	Enabled bool `yaml:"enabled"`

	// EssentialTools narrows the visible tool set to a curated subset to
	// reduce the schema/token overhead injected into every prompt, and
	// carries the master-gated wait-tools strip (independent of narrowing).
	EssentialTools ModelProfilesEssentialToolsConfig `yaml:"essential_tools"`

	// SystemPrompt applies prompt-simplification variants (lite, few-shot,
	// reasoning scaffold) to shrink the system prompt size.
	SystemPrompt SystemPromptConfig `yaml:"system_prompt"`

	// Sampling overrides LLM sampling parameters for more deterministic,
	// lower-effort generation suitable for smaller models.
	Sampling ModelProfilesSamplingConfig `yaml:"sampling"`

	// LoopHardening tightens the executor circuit-breaker thresholds so a
	// small model that repeats itself or fails to make progress is
	// nudged/aborted sooner, conserving the token budget.
	LoopHardening LoopHardeningConfig `yaml:"loop_hardening"`

	// Context applies aggressive context management: tighter compaction and
	// pruning, plus a larger output reserve.
	Context ModelProfilesContextConfig `yaml:"context"`
}

// EssentialToolsConfig narrows the tool set visible to a smaller model,
// reducing per-prompt schema overhead. It is the PROFILE (catalog/YAML) shape;
// the resolved runtime view is ModelProfilesEssentialToolsConfig.
type EssentialToolsConfig struct {
	Enabled bool `yaml:"enabled"` // gates the narrowing variant; false exposes the full tool set
	// AlwaysPresent is the allow-list always exposed when the variant is
	// active; protected orchestration tools and all MCP tools are preserved
	// regardless, and the selection is never trimmed.
	AlwaysPresent []string `yaml:"always_present"`
	// CompactDescriptions swaps every known builtin's full rubric description
	// for a one-line compact variant; off by default (byte-identical
	// descriptions when off).
	CompactDescriptions bool `yaml:"compact_descriptions"`
	// WaitTools keeps the three waiting tools (`wait`, `wait_for_one`,
	// `wait_for_all`) in the advertised tool set while the Model Profiles
	// master toggle is on — with or without narrowing. nil means TRUE.
	//
	// It is a POINTER on purpose (the YAML zero-value trap): a plain bool
	// would decode as false for every profile that does not spell the key
	// out — the whole predefined catalog shape, every pre-existing custom
	// store and every older UI payload — silently stripping the wait tools
	// from profiles that never expressed an opinion. Only an explicit
	// `wait_tools: false` disables them; the resolver collapses nil → true
	// (Runtime), and the RPC write path always stores an explicit value.
	WaitTools *bool `yaml:"wait_tools"`
}

// WaitToolsEnabled reports the effective wait-tools knob: an absent (nil)
// value means true, so a profile that never spelled the key out keeps the
// tools. See EssentialToolsConfig.WaitTools.
func (c EssentialToolsConfig) WaitToolsEnabled() bool {
	return c.WaitTools == nil || *c.WaitTools
}

// Runtime projects the profile values onto the resolved runtime view: the
// pointer-valued wait-tools knob collapses to a plain bool with nil → true,
// so downstream consumers never re-implement the absence rule. The slice is
// shared, not cloned (ResolveModelProfilesConfig clones the whole profile
// config before projecting).
func (c EssentialToolsConfig) Runtime() ModelProfilesEssentialToolsConfig {
	return ModelProfilesEssentialToolsConfig{
		Enabled:             c.Enabled,
		AlwaysPresent:       c.AlwaysPresent,
		CompactDescriptions: c.CompactDescriptions,
		WaitTools:           c.WaitToolsEnabled(),
	}
}

// ModelProfilesEssentialToolsConfig is the RESOLVED runtime shape of the
// essential-tools variant: every knob is a concrete value (no absence
// sentinel). WaitTools is true unless the active profile explicitly disabled
// the wait tools; the strip is gated by the master toggle alone, not by the
// narrowing sub-toggle (specs/domains/model-profiles.md).
type ModelProfilesEssentialToolsConfig struct {
	Enabled             bool     `yaml:"enabled"`
	AlwaysPresent       []string `yaml:"always_present"`
	CompactDescriptions bool     `yaml:"compact_descriptions"`
	WaitTools           bool     `yaml:"wait_tools"`
}

// SystemPromptConfig applies prompt-simplification variants to shrink the
// system prompt. Each flag is independent; FewShot and ReasoningScaffold are
// honored only under Lite (both tailored to the compact lite directive).
type SystemPromptConfig struct {
	Lite bool `yaml:"lite"` // swaps OrchestratorSystem for the compact OrchestratorSystemLite
	// FewShot appends curated worked-example ReAct cycles (format, tool
	// choice, error recovery, finish); only under Lite.
	FewShot bool `yaml:"few_shot"`
	// ReasoningScaffold appends a three-step scaffold (goal → tool+why →
	// args); only under Lite.
	ReasoningScaffold bool `yaml:"reasoning_scaffold"`
}

// ModelProfilesSamplingConfig overrides LLM sampling for a small model.
// Zero is "not set": unset parameters inherit the per-family vendor preset
// (prompt.DefaultSampling), so enabling with no explicit values is a no-op;
// out-of-range values are rejected by ValidateModelProfileConfig. See
// specs/domains/model-profiles.md.
type ModelProfilesSamplingConfig struct {
	Enabled bool `yaml:"enabled"` // gates this variant

	Temperature float64 `yaml:"temperature"` // lower = more deterministic; set ⇒ > 0
	TopP        float64 `yaml:"top_p"`       // nucleus mass; set ⇒ (0, 1]
	TopK        int     `yaml:"top_k"`       // set ⇒ >= 1
	// RepetitionPenalty penalizes repeated tokens; set ⇒ [1, 2].
	RepetitionPenalty float64 `yaml:"repetition_penalty"`
	// PresencePenalty is the OpenAI-schema anti-repetition lever: the Qwen
	// card sanctions 0–2 (instruct default 1.5), above 2 increases language
	// mixing and is rejected; set ⇒ [0, 2] (0/unset = not sent).
	PresencePenalty float64 `yaml:"presence_penalty"`
	// ReasoningEffort: "" (inherit; the shipped "generic" profile pins
	// "medium") | "off" | "low" | "medium"; an explicit value is never
	// overwritten.
	ReasoningEffort string `yaml:"reasoning_effort"`
}

// LoopHardeningConfig tightens executor circuit-breaker thresholds for a
// small LLM so loops are caught earlier, conserving the token budget.
type LoopHardeningConfig struct {
	Enabled bool `yaml:"enabled"` // gates this variant

	RepeatNudgeThreshold     int `yaml:"repeat_nudge_threshold"`      // identical tool calls before a corrective nudge
	ParseErrorAbortThreshold int `yaml:"parse_error_abort_threshold"` // parse errors before abort
	FruitlessNudgeThreshold  int `yaml:"fruitless_nudge_threshold"`   // minimal-result calls before a nudge
	FruitlessAbortThreshold  int `yaml:"fruitless_abort_threshold"`   // minimal-result calls before abort
	// SameToolRepeatNudgeThreshold: same-tool (varied args, similar results)
	// calls before a corrective nudge.
	SameToolRepeatNudgeThreshold int `yaml:"same_tool_repeat_nudge_threshold"`
}

// ModelProfilesContextConfig is the fifth variant: aggressive context
// management — tighter compaction, stricter tool-output pruning, a larger
// output reserve. The general executor defaults are NOT changed; overrides
// apply only while both the master toggle and this variant's toggle are on.
type ModelProfilesContextConfig struct {
	Enabled bool `yaml:"enabled"` // gates this variant (besides the master toggle)

	// Compaction overrides the executor compaction knobs.
	Compaction ModelProfilesCompactionConfig `yaml:"compaction"`
	// ToolOutputKeepLastN overrides the tool-output pruning depth.
	ToolOutputKeepLastN int `yaml:"tool_output_keep_last_n"`
	// OutputTokenReserve overrides the reserved output budget (e.g. 8192).
	OutputTokenReserve int `yaml:"output_token_reserve"`
}

// ModelProfilesCompactionConfig holds the compaction-tightening overrides;
// zero values keep the corresponding executor baseline.
type ModelProfilesCompactionConfig struct {
	KeepLast       int `yaml:"keep_last"`       // sliding-window keep-last (variant 6 vs general 10)
	BlockSize      int `yaml:"block_size"`      // summarization block (variant 5 vs general 7)
	TriggerPercent int `yaml:"trigger_percent"` // predictive trigger (variant 80 vs general 85)
}

// E2SConfig configures the E2S (explicit-state) execution mode, fail-closed
// gated by experimental.enabled alone; every knob is seeded (defaults in
// defaults.go). See specs/domains/e2s.md, ADR-040 (§6 anti-spin).
type E2SConfig struct {
	// MaxSteps caps the turns per run; exhaustion is a resumable step-limit
	// checkpoint (Σ preserved, fresh budget on Resume), not a failure.
	MaxSteps int `yaml:"max_steps"`

	// StateByteLimit caps the JSON-encoded Σ size; an over-limit patch is a
	// validation error (bounded retry, then the error becomes the next
	// observation — the run continues, Σ unchanged). Checked up front so an
	// oversized objective fails fast.
	StateByteLimit int `yaml:"state_byte_limit"`

	// PatchRetries is how often a rejected patch may be re-requested before
	// it becomes an error observation.
	PatchRetries int `yaml:"patch_retries"`

	// ObservationTruncate caps the per-turn observation in characters — the
	// FALLBACK when no model context window is resolved (below takes over).
	ObservationTruncate int `yaml:"observation_truncate"`

	// ObservationBudgetTokens is the per-turn observation budget in tokens;
	// with a resolved window the effective cap is
	// min(budget, fill_fraction × window) × 4 chars.
	ObservationBudgetTokens int `yaml:"observation_budget_tokens"`

	// ObservationFillFraction caps the budget as a window fraction so a
	// small-window model gets proportionally smaller observations.
	ObservationFillFraction float64 `yaml:"observation_fill_fraction"`

	// RepeatNudgeThreshold: consecutive identical step actions (the ADR-040
	// §6 semantic fingerprint — tool + target anchor + payloads, line ranges
	// ignored) before a corrective nudge replaces the redundant dispatch.
	RepeatNudgeThreshold int `yaml:"repeat_nudge_threshold"`

	// RepeatAbortThreshold: consecutive identical actions before the run is
	// aborted as a spin; must be >= the nudge threshold.
	RepeatAbortThreshold int `yaml:"repeat_abort_threshold"`

	// Tools narrows the E2S tool catalog — the "Available Tools" prompt
	// section AND the dispatch surface (the catalog IS the dispatch
	// contract; filtered names are rejected fail-closed). Runs before the
	// plan/delegation/goal stripping. See core/orchestrator_e2s.go.
	Tools E2SToolsConfig `yaml:"tools"`
}

// E2S tool-catalog preset values (must match core.E2SToolsPresetCore /
// core.E2SToolsPresetAll — backend/config does not import the core package).
const (
	E2SToolsPresetCore = "core" // default: local_read/local_write/execute/remote_read groups + E2S system plumbing
	E2SToolsPresetAll  = "all"  // the full former surface (goal/plan/delegation stripping always applies)
)

// E2SToolsConfig configures the E2S tool-catalog narrowing (e2s.tools).
type E2SToolsConfig struct {
	// Preset selects the base catalog: "core" (default) or "all"; anything
	// else is rejected at config load.
	Preset string `yaml:"preset"`
	// Allow re-includes preset-excluded tools; ignored under preset=all.
	Allow []string `yaml:"allow"`
	// Deny removes tools regardless of preset/allow — absent from the
	// catalog AND rejected fail-closed at dispatch. Deny wins over allow.
	Deny []string `yaml:"deny"`
}

// ExpandEnvVars expands ${ENV_VAR} patterns at runtime (for values that
// bypass config file loading).
func ExpandEnvVars(s string) string {
	return envVarPattern.ReplaceAllStringFunc(s, func(match string) string {
		// Extract the variable name from ${VAR_NAME}
		varName := match[2 : len(match)-1]
		return os.Getenv(varName)
	})
}

// LoadResult contains the result of loading a configuration file.
type LoadResult struct {
	Config     *Config
	LoadErrors []string // non-fatal errors/warnings encountered during load
}

// ProviderWithModels pairs a provider config key with its enabled models.
type ProviderWithModels struct {
	Name         string // config key: "anthropic", "chatgpt", or a named openai_compatible provider
	ProviderType string // Go type constant
	APIKey       string
	BaseURL      string
	Models       []string // enabled models for this one provider
	// TLSFingerprint carries the per-provider SPKI pin (compatible providers
	// only — the only ones with a BaseURL). See ADR-054.
	TLSFingerprint string
	// OutputTokenReserve is the per-provider output-token budget override
	// (0 = inherit the global executor.output_token_reserve).
	OutputTokenReserve int
	// AutoRetrySeconds is the session-layer resend interval (0 = disabled).
	// See specs/domains/llm-providers.md.
	AutoRetrySeconds int
	// TimeoutClass is the adaptive budget's class override (ADR-071 D3;
	// empty = infer; fixed providers always report "").
	TimeoutClass string
	// ProxyURL is the per-provider proxy override (ADR-179): empty = the
	// global proxy posture applies.
	ProxyURL string
}

// providerEntry is the canonical, single-source-of-truth provider list.
type providerEntry struct {
	name               string
	apiKey             string
	baseURL            string
	models             []string
	tlsFingerprint     string
	proxyURL           string
	outputTokenReserve int
	autoRetrySeconds   int
	timeoutClass       string
}

// allProviderEntries returns the flat list of all known providers, in the
// deterministic enumeration order: the typed families first (anthropic,
// chatgpt, kimi — instances sorted by name within each), then
// openai_compatible and anthropic_compatible sorted by name. A compatible
// entry whose name is taken by a typed instance (any of the three typed
// sections) is shadowed — hidden from the enumeration entirely; the typed
// instance owns the name (see migrateLegacyProviders for the load warning).
func (c *LLMConfig) allProviderEntries() []providerEntry {
	// Sort instance names per section for deterministic order
	openaiKeys := sortedMapKeys(c.OpenAICompatible)
	anthropicKeys := sortedMapKeys(c.AnthropicCompatible)
	shadowed := c.shadowedCompatibleNames()
	entries := make([]providerEntry, 0, len(c.Anthropic)+len(c.ChatGPT)+len(c.Kimi)+len(openaiKeys)+len(anthropicKeys))
	for _, name := range sortedMapKeys(c.Anthropic) {
		cfg := c.Anthropic[name]
		entries = append(entries, providerEntry{name: name, apiKey: cfg.APIKey, models: cfg.Models, proxyURL: cfg.ProxyURL, outputTokenReserve: cfg.OutputTokenReserve, autoRetrySeconds: cfg.AutoRetrySeconds})
	}
	for _, name := range sortedMapKeys(c.ChatGPT) {
		cfg := c.ChatGPT[name]
		entries = append(entries, providerEntry{name: name, apiKey: cfg.APIKey, models: cfg.Models, proxyURL: cfg.ProxyURL, outputTokenReserve: cfg.OutputTokenReserve, autoRetrySeconds: cfg.AutoRetrySeconds})
	}
	for _, name := range sortedMapKeys(c.Kimi) {
		cfg := c.Kimi[name]
		entries = append(entries, providerEntry{name: name, apiKey: cfg.APIKey, baseURL: KimiAPIKeyBaseURL, models: cfg.Models, proxyURL: cfg.ProxyURL, outputTokenReserve: cfg.OutputTokenReserve, autoRetrySeconds: cfg.AutoRetrySeconds})
	}
	for _, name := range openaiKeys {
		if shadowed[name] {
			continue
		}
		cfg := c.OpenAICompatible[name]
		entries = append(entries, providerEntry{name: name, apiKey: cfg.APIKey, baseURL: cfg.BaseURL, models: cfg.Models, tlsFingerprint: cfg.TLSFingerprint, proxyURL: cfg.ProxyURL, outputTokenReserve: cfg.OutputTokenReserve, autoRetrySeconds: cfg.AutoRetrySeconds, timeoutClass: cfg.TimeoutClass})
	}
	for _, name := range anthropicKeys {
		if shadowed[name] {
			continue
		}
		cfg := c.AnthropicCompatible[name]
		entries = append(entries, providerEntry{name: name, apiKey: cfg.APIKey, baseURL: cfg.BaseURL, models: cfg.Models, tlsFingerprint: cfg.TLSFingerprint, proxyURL: cfg.ProxyURL, outputTokenReserve: cfg.OutputTokenReserve, autoRetrySeconds: cfg.AutoRetrySeconds, timeoutClass: cfg.TimeoutClass})
	}
	return entries
}

// sortedMapKeys lists a map's keys in sorted order, so enumeration and
// validation stay deterministic regardless of Go's randomized map iteration.
func sortedMapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// shadowedCompatibleNames returns the compatible-provider names (across
// openai_compatible and anthropic_compatible) that a typed instance — an
// entry of the anthropic / chatgpt / kimi maps — takes precedence over.
// Shadowed entries stay in the YAML but are hidden from every provider
// enumeration; migrateLegacyProviders reports them with a load warning.
func (c *LLMConfig) shadowedCompatibleNames() map[string]bool {
	var shadowed map[string]bool
	mark := func(name string) {
		if shadowed == nil {
			shadowed = make(map[string]bool)
		}
		shadowed[name] = true
	}
	for name := range c.Anthropic {
		if _, ok := c.OpenAICompatible[name]; ok {
			mark(name)
		}
		if _, ok := c.AnthropicCompatible[name]; ok {
			mark(name)
		}
	}
	for name := range c.ChatGPT {
		if _, ok := c.OpenAICompatible[name]; ok {
			mark(name)
		}
		if _, ok := c.AnthropicCompatible[name]; ok {
			mark(name)
		}
	}
	for name := range c.Kimi {
		if _, ok := c.OpenAICompatible[name]; ok {
			mark(name)
		}
		if _, ok := c.AnthropicCompatible[name]; ok {
			mark(name)
		}
	}
	return shadowed
}

// providerType maps a config-level provider name to the Go provider type.
// A typed instance always wins over a compatible entry of the same name.
func (c *LLMConfig) providerType(name string) string {
	if _, ok := c.Anthropic[name]; ok {
		return "anthropic"
	}
	if _, ok := c.ChatGPT[name]; ok {
		return "openai"
	}
	if _, ok := c.Kimi[name]; ok {
		return "openai"
	}
	if _, ok := c.OpenAICompatible[name]; ok {
		return "openai"
	}
	if _, ok := c.AnthropicCompatible[name]; ok {
		return "anthropic"
	}
	return ""
}

// ValidateProviderInstanceNames enforces the typed-instance name contract:
// every anthropic / chatgpt / kimi instance name matches
// ^[a-zA-Z][a-zA-Z0-9_-]*$ and the effective provider names — typed
// instances plus non-shadowed compatible entries — are unique across all
// five provider sections. The single gate shared by load's validate() and
// the UpdateLLMConfig trust boundary (Save persists without validate, so
// both frontiers must pass through here). Deterministic: sections in fixed
// order, names sorted within each.
func ValidateProviderInstanceNames(c *LLMConfig) error {
	sections := []struct {
		yamlKey string
		names   []string
	}{
		{"anthropic", sortedMapKeys(c.Anthropic)},
		{"chatgpt", sortedMapKeys(c.ChatGPT)},
		{"kimi", sortedMapKeys(c.Kimi)},
	}
	shadowed := c.shadowedCompatibleNames()
	for _, section := range sections {
		for _, name := range section.names {
			if !validProviderInstanceName(name) {
				return fmt.Errorf(
					"llm.%s.%q is not a valid provider instance name; must match ^[a-zA-Z][a-zA-Z0-9_-]*$",
					section.yamlKey, name,
				)
			}
		}
	}
	// Uniqueness across all five sections among effective names; the first
	// section to claim a name wins the error report, sections in fixed order.
	seen := make(map[string]string, len(c.Anthropic)+len(c.ChatGPT)+len(c.Kimi)+len(c.OpenAICompatible)+len(c.AnthropicCompatible))
	claim := func(yamlKey string, names []string, skipShadowed bool) error {
		for _, name := range names {
			if skipShadowed && shadowed[name] {
				continue
			}
			if first, dup := seen[name]; dup {
				return fmt.Errorf(
					"provider name %q is defined more than once (llm.%s.%s and llm.%s.%s); provider names must be unique across anthropic, chatgpt, kimi, openai_compatible and anthropic_compatible",
					name, first, name, yamlKey, name,
				)
			}
			seen[name] = yamlKey
		}
		return nil
	}
	// Case-folded uniqueness among the typed instances: exact-match
	// distinct names like "Work" and "work" are legal per the pattern, but
	// the per-instance artifacts derived from the name — the keychain
	// secret-key suffix and the kimi region-rejection marker file — collide
	// on case-insensitive filesystems (macOS APFS, Windows NTFS), and a
	// region rejection on one instance would then delete the sibling's
	// keychain credential at its next restore. A case-variant pair is
	// rejected as the user mistake it almost certainly is.
	caseSeen := make(map[string]struct{ section, name string }, len(c.Anthropic)+len(c.ChatGPT)+len(c.Kimi))
	for _, section := range sections {
		for _, name := range section.names {
			lower := strings.ToLower(name)
			if first, dup := caseSeen[lower]; dup && first.name != name {
				// An exact duplicate falls through to the claim pass below,
				// which reports it with its own message.
				return fmt.Errorf(
					"provider instance names %q and %q differ only in case (llm.%s.%s and llm.%s.%s); instance names must be unique ignoring case — the keychain records and region-rejection markers derived from a name collide on case-insensitive filesystems",
					first.name, name, first.section, first.name, section.yamlKey, name,
				)
			}
			caseSeen[lower] = struct{ section, name string }{section.yamlKey, name}
		}
	}
	for _, section := range sections {
		if err := claim(section.yamlKey, section.names, false); err != nil {
			return err
		}
	}
	if err := claim("openai_compatible", sortedMapKeys(c.OpenAICompatible), true); err != nil {
		return err
	}
	return claim("anthropic_compatible", sortedMapKeys(c.AnthropicCompatible), true)
}

// validProviderInstanceName reports whether s is a legal typed-instance
// name: an ASCII letter followed by letters, digits, underscores or
// hyphens. Compatible-section names predate the contract and stay as-is.
func validProviderInstanceName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		ch := s[i]
		switch {
		case ch >= 'a' && ch <= 'z', ch >= 'A' && ch <= 'Z':
		case i > 0 && (ch >= '0' && ch <= '9' || ch == '_' || ch == '-'):
		default:
			return false
		}
	}
	return true
}

// GetAllProviderConfigs returns all known providers, including those with no
// models enabled yet; callers needing enabled models filter by
// len(Models) > 0 at the usage site (e.g. the LLM router).
func (c *LLMConfig) GetAllProviderConfigs() []ProviderWithModels {
	result := make([]ProviderWithModels, 0, len(c.allProviderEntries()))
	for _, p := range c.allProviderEntries() {
		result = append(result, ProviderWithModels{
			Name:               p.name,
			ProviderType:       c.providerType(p.name),
			APIKey:             p.apiKey,
			BaseURL:            p.baseURL,
			Models:             p.models,
			TLSFingerprint:     p.tlsFingerprint,
			ProxyURL:           p.proxyURL,
			OutputTokenReserve: p.outputTokenReserve,
			AutoRetrySeconds:   p.autoRetrySeconds,
			TimeoutClass:       p.timeoutClass,
		})
	}
	return result
}

// ValidateOpenCodeGoModelIDs checks the configured model IDs before saving or loading LLM settings.
func (c *LLMConfig) ValidateOpenCodeGoModelIDs() error {
	providers := c.GetAllProviderConfigs()
	entries := make([]llm.ProviderEntry, 0, len(providers))
	for _, p := range providers {
		entries = append(entries, llm.ProviderEntry{
			Name: p.Name, ProviderType: p.ProviderType, BaseURL: ExpandEnvVars(p.BaseURL), Models: p.Models,
		})
	}
	return core.ValidateOpenCodeGoModelIDs(entries, slices.Sorted(maps.Keys(c.Models)))
}

// ResolveDefaultModelProvider looks up the provider owning DefaultModel — a
// full composite "provider/model" identifier (bare names are rejected,
// ADR-122) — returning the provider config and bare model name, or an error.
func (c *LLMConfig) ResolveDefaultModelProvider() (ProviderWithModels, string, error) {
	if c.DefaultModel == "" {
		return ProviderWithModels{}, "", errors.New("default_model is not set")
	}

	provider, model, ok := llm.ParseCompositeModelID(c.DefaultModel)
	if !ok {
		return ProviderWithModels{}, "", fmt.Errorf(
			"default_model %q must be a full \"provider/model\" identifier — bare model names are not accepted (the model name itself may contain \"/\": the id splits on the first \"/\" only)",
			c.DefaultModel)
	}
	for _, p := range c.allProviderEntries() {
		if p.name != provider {
			continue
		}
		for _, m := range p.models {
			if m == model {
				return ProviderWithModels{
					Name:           p.name,
					ProviderType:   c.providerType(p.name),
					APIKey:         p.apiKey,
					BaseURL:        p.baseURL,
					Models:         p.models,
					TLSFingerprint: p.tlsFingerprint,
					ProxyURL:       p.proxyURL,
				}, m, nil
			}
		}
	}
	return ProviderWithModels{}, "", fmt.Errorf("default_model %q not found in provider %q enabled models", model, provider)
}

// Load reads, defaults, validates and returns the configuration; ${VAR}
// references are preserved as-is (resolve at runtime via ExpandEnvVars). For
// full error reporting and migration support use LoadWithResult.
func Load(path string) (*Config, error) {
	result, err := LoadWithResult(path)
	if err != nil {
		return nil, err
	}
	return result.Config, nil
}

// LoadWithResult reads a configuration file with full error reporting;
// ${VAR} references are preserved as-is and resolved at runtime via
// ExpandEnvVars() when actually needed.
func LoadWithResult(path string) (*LoadResult, error) {
	data, err := safeio.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var cfg Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("failed to parse config YAML: %w", err)
	}

	// One-time migration from the pre-rename `blacklist` key to `blocklist`
	// (blacklist_migration.go): a customized legacy list is carried over, a
	// default-equal or absent one dropped. Before ApplyDefaults and validate.
	migrateLegacyGroupBlacklists(cfg.Security.Groups)

	// One-time migration of the pre-enum autonomy booleans; before
	// ApplyDefaults (only an empty AutonomyMode means "pre-enum config").
	// Unknown enum values fail safe to standard; all surfaced as warnings.
	autonomyWarnings := migrateLegacyAutonomyMode(&cfg.Security)

	// Apply defaults for zero-value fields
	ApplyDefaults(&cfg)

	// Multi-instance provider migration (providers_migration.go): the
	// legacy singleton anthropic / chatgpt / kimi records are rewritten to
	// same-named typed instances at decode (reported here), a compatible
	// entry shadowed by a typed instance of the same name is warned about
	// and a default_model it leaves dangling is re-pointed fail-soft. After
	// ApplyDefaults and before validate, so a dangling pin cannot fail the
	// load.
	providerMigrationWarnings := migrateLegacyProviders(&cfg)

	// One-time migration off the retired embedded local model: behind the
	// legacy `embedded_llm:` section — the sole proof the generator ran — the
	// backend-generated `embedded` provider record and its `Bonsai 2 27B`
	// model override are dropped; a default_model / service-model pin is
	// re-pointed only when no `embedded` record remains — each with a load
	// warning (embedded_llm_migration.go). A provider named `embedded` that
	// the section does not vouch for is the operator's own and is untouched.
	// Pure in-memory; after ApplyDefaults and before validate, so a dangling
	// pin cannot fail the load.
	legacyLLMMigrationWarnings := migrateLegacyEmbeddedLLM(&cfg)

	// Validate the shell_exec override in place (fail-soft: warn + reset to
	// the built-in launch shape). After ApplyDefaults (seeds the platform
	// shell kind), before validate — the persisted shape is always valid.
	shellExecWarnings := normalizeShellExec(&cfg)

	// Validate the web_access section in place (fail-soft: invalid enabled
	// state warned + reset to the safe default; a valid non-loopback bind
	// stays enabled with an exposure warning). See web_access.go / ADR-101.
	webAccessWarnings := normalizeWebAccess(&cfg)

	// Validate the MCP per-server timeout durations (fail-soft: warned and
	// left untouched — the config→builder adapter resolves them at build
	// time). Surfacing here is what makes the ADR-063 "logged warning" reach
	// the user via the UI's configLoadErrors channel.
	mcpWarnings := normalizeMCPTimeouts(&cfg)

	// Validate the mcp.mrtr elicitation knobs (fail-soft: warned and reset
	// to their defaults — the resolvers answer for the reset values at
	// consumption). Same pipeline position/surfacing as
	// normalizeMCPTimeouts; see mcp_mrtr.go / ADR-151.
	mrtrWarnings := normalizeMRTR(&cfg)

	// Validate the mcp.tasks task-budget knob (fail-soft: warned and reset
	// to the default — the resolver answers for the reset value at
	// consumption). Same pipeline position/surfacing as normalizeMRTR; see
	// mcp_tasks.go / ADR-152.
	tasksWarnings := normalizeTasks(&cfg)

	// Normalize the mcp.path_extensions list (fail-soft: empty entries
	// dropped, separator/NUL/newline-bearing entries warned + dropped,
	// trimmed and deduped). Same pipeline position/surfacing as
	// normalizeTasks; see mcp_path.go.
	pathExtWarnings := normalizeMCPPathExtensions(&cfg)

	// Fold the legacy per-server MCP activation key into capabilities.mcp and
	// erase it (dead state after load; the next save drops the key). Fail-soft
	// to "auto"; same pipeline position/surfacing as normalizeMCPTimeouts.
	mcpModeWarnings := migrateLegacyMCPServerModes(&cfg)

	// Canonicalize the capabilities sections (fail-soft: unrecognized
	// chat_mode/code_mode warned + reset to "auto"), dropping stale
	// capabilities.mcp names and both-empty entries. After the legacy
	// migration, whose folded values are already canonical.
	capWarnings := normalizeCapabilities(&cfg)

	// Validate the session artifact compression knobs in place (fail-soft:
	// an unrecognized algorithm / out-of-range zstd window warned + reset
	// to the default). After ApplyDefaults (which materializes the unset
	// algorithm/window as zstd/25), before validate. See
	// session_artifacts.go / ADR-121.
	artifactWarnings := normalizeSessionArtifacts(&cfg)

	// Validate the service-model overrides (fail-soft: an unknown service
	// key or a non-composite value warned + DROPPED in place — the next
	// save rewrites the section without it). Format-only: the provider/model
	// pair resolves at session build with its own fail-soft fallback. See
	// service_models.go.
	serviceModelWarnings := normalizeServiceModels(&cfg)

	// Warnings collected before validation, in a deterministic order.
	warnings := autonomyWarnings
	warnings = append(warnings, providerMigrationWarnings...)
	warnings = append(warnings, legacyLLMMigrationWarnings...)
	warnings = append(warnings, shellExecWarnings...)
	warnings = append(warnings, webAccessWarnings...)
	warnings = append(warnings, mcpWarnings...)
	warnings = append(warnings, mrtrWarnings...)
	warnings = append(warnings, tasksWarnings...)
	warnings = append(warnings, pathExtWarnings...)
	warnings = append(warnings, mcpModeWarnings...)
	warnings = append(warnings, capWarnings...)
	warnings = append(warnings, artifactWarnings...)
	warnings = append(warnings, serviceModelWarnings...)

	// Validate configuration
	if err := validate(&cfg); err != nil {
		return &LoadResult{
			Config:     &cfg,
			LoadErrors: append(warnings, "Config validation failed: "+err.Error()),
		}, fmt.Errorf("config validation failed: %w", err)
	}

	return &LoadResult{Config: &cfg, LoadErrors: warnings}, nil
}

// Save writes the configuration to a YAML file atomically.
func Save(cfg *Config, path string) error {
	// Fail-closed web_access gate: refuse to persist an enabled section with
	// an invalid bind or out-of-range port — the load path heals, so hitting
	// this means an in-memory mutation tried to persist an unusable section.
	// See web_access.go / ADR-101.
	if err := validateWebAccessForSave(cfg); err != nil {
		return fmt.Errorf("refusing to save config: %w", err)
	}
	// Fail-closed session_artifacts gate: refuse to persist an invalid
	// algorithm or an out-of-range zstd window — same doctrine. See
	// session_artifacts.go / ADR-121.
	if err := validateSessionArtifactsForSave(cfg); err != nil {
		return fmt.Errorf("refusing to save config: %w", err)
	}
	// Fail-closed mcp.mrtr gate: refuse to persist an elicitation knob the
	// load path would have to heal — same doctrine. See mcp_mrtr.go / ADR-151.
	if err := validateMRTRForSave(cfg); err != nil {
		return fmt.Errorf("refusing to save config: %w", err)
	}
	// Fail-closed mcp.tasks gate: refuse to persist a task-budget knob the
	// load path would have to heal — same doctrine. See mcp_tasks.go / ADR-152.
	if err := validateTasksForSave(cfg); err != nil {
		return fmt.Errorf("refusing to save config: %w", err)
	}
	// Fail-closed mcp.path_extensions gate: refuse to persist a list the
	// load path would have to heal — same doctrine. See mcp_path.go.
	if err := ValidateMCPPathExtensions(cfg.MCP.PathExtensions); err != nil {
		return fmt.Errorf("refusing to save config: %w", err)
	}
	data, err := yaml.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal config: %w", err)
	}

	// Write atomically via safeio: a randomized staging name (no plantable
	// fixed "<path>.tmp" — a planted FIFO blocked write-open forever, a
	// planted symlink was followed), and the final rename replaces a planted
	// symlink at path instead of writing through it. The mode is an
	// unconditional 0o600, deliberately NOT the historical 0o644:
	// WriteFileAtomic fchmods the staging file exactly (no umask filtering),
	// so a literal 0o644 would silently publish the API-key-bearing file
	// world-readable regardless of the ambient umask.
	if err := safeio.WriteFileAtomic(path, data, 0o600); err != nil {
		return fmt.Errorf("failed to write config file: %w", err)
	}
	return nil
}

// validate checks that the configuration is valid.
func validate(cfg *Config) error {
	if cfg.Git.WorktreesRoot != "" && (!filepath.IsAbs(cfg.Git.WorktreesRoot) || filepath.Clean(cfg.Git.WorktreesRoot) != cfg.Git.WorktreesRoot) {
		return errors.New("git.worktrees_root must be an absolute clean path")
	}
	// search.base_url for the searxng provider (raw value — ${ENV_VAR}
	// placeholders pass and resolve at runtime; the expanded value is
	// re-checked fail-closed at consumption, so garbage still errors).
	if err := ValidateSearchBaseURL(cfg.Search.Provider, cfg.Search.BaseURL); err != nil {
		return err
	}
	if cfg.LLM.DefaultModel == "" {
		return errors.New("llm.default_model is not set")
	}

	// Validate at least one provider has models
	hasModels := false
	for _, p := range cfg.LLM.allProviderEntries() {
		if len(p.models) > 0 {
			hasModels = true
			break
		}
	}
	if !hasModels {
		return errors.New("at least one provider must have enabled models")
	}

	// Validate default_model exists in some provider's models list
	_, _, err := cfg.LLM.ResolveDefaultModelProvider()
	if err != nil {
		return err
	}

	if err := cfg.LLM.ValidateOpenCodeGoModelIDs(); err != nil {
		return err
	}

	// Typed instance names: pattern and cross-section uniqueness (fail
	// closed — a name collision among effective providers is ambiguous in
	// composite ids). A compatible entry shadowed by a typed instance is the
	// load-time shadowing warning, not an error: it is excluded here the
	// same way it is excluded from the enumeration. Sorted per section so
	// several bad names report deterministically.
	if err := ValidateProviderInstanceNames(&cfg.LLM); err != nil {
		return err
	}

	// Per-instance auth enums: unknown values must fail the load (see
	// ChatGPTAuthConfig.Mode and KimiAuthConfig). Sorted instance names so
	// several bad values report the same one every run.
	for _, name := range sortedMapKeys(cfg.LLM.ChatGPT) {
		mode := cfg.LLM.ChatGPT[name].Auth.Mode
		switch mode {
		case "", ChatGPTAuthModeAPIKey, ChatGPTAuthModeOAuth:
		default:
			return fmt.Errorf(
				"llm.chatgpt.%s.auth.mode %q is not valid; must be one of: %s, %s",
				name, mode, ChatGPTAuthModeAPIKey, ChatGPTAuthModeOAuth,
			)
		}
	}
	for _, name := range sortedMapKeys(cfg.LLM.Kimi) {
		inst := cfg.LLM.Kimi[name]
		switch inst.Auth.Mode {
		case "", KimiAuthModeAPIKey, KimiAuthModeOAuth:
		default:
			return fmt.Errorf(
				"llm.kimi.%s.auth.mode %q is not valid; must be one of: %s, %s",
				name, inst.Auth.Mode, KimiAuthModeAPIKey, KimiAuthModeOAuth,
			)
		}
		switch inst.Auth.Region {
		case "", KimiRegionGlobal, KimiRegionMainlandCN:
		default:
			return fmt.Errorf(
				"llm.kimi.%s.auth.region %q is not valid; must be one of: %s, %s",
				name, inst.Auth.Region, KimiRegionGlobal, KimiRegionMainlandCN,
			)
		}
	}
	// The UI clamps input; hand-edited YAML must pass the same bound.
	for _, p := range cfg.LLM.allProviderEntries() {
		if p.autoRetrySeconds < 0 || p.autoRetrySeconds > maxAutoRetrySeconds {
			return fmt.Errorf(
				"llm provider %q auto_retry_seconds must be within [0, %d], got %d",
				p.name, maxAutoRetrySeconds, p.autoRetrySeconds,
			)
		}
		// Full timeout_class rules (ADR-071 D3) — the shared single gate.
		if err := ValidateProviderTimeoutClass(p.name, p.timeoutClass); err != nil {
			return err
		}
		// Per-provider proxy_url shape (ADR-179) — the shared single gate.
		if err := ValidateProviderProxyURL(p.name, p.proxyURL); err != nil {
			return err
		}
	}

	// Validate the global network-class switch value (ADR-134, amending
	// ADR-128): the same inclusive [0, 3600] window as the per-provider
	// knob, shared for the same reason — the switch value is bound-checked
	// even though the waits it arms come from the code-owned schedule.
	// validate() runs after ApplyDefaults, so a nil pointer here means a
	// hand-built config bypassed defaults — treat absent as the documented
	// default rather than skipping the bound.
	networkInterval := defaultNetworkAutoRetrySeconds
	if cfg.LLM.NetworkAutoRetrySeconds != nil {
		networkInterval = *cfg.LLM.NetworkAutoRetrySeconds
	}
	if networkInterval < 0 || networkInterval > maxAutoRetrySeconds {
		return fmt.Errorf(
			"llm.network_auto_retry_seconds must be within [0, %d], got %d",
			maxAutoRetrySeconds, networkInterval,
		)
	}

	// Range-check the llm.models context_window overrides: 0 = inherit,
	// else 1..MaxModelContextWindow (see it). Sorted keys so several bad
	// overrides report the same one every run.
	modelNames := make([]string, 0, len(cfg.LLM.Models))
	for name := range cfg.LLM.Models {
		modelNames = append(modelNames, name)
	}
	sort.Strings(modelNames)
	for _, name := range modelNames {
		window := cfg.LLM.Models[name].ContextWindow
		if window == 0 {
			continue
		}
		if window < 0 || window > MaxModelContextWindow {
			return fmt.Errorf(
				"llm.models.%q.context_window %d is not valid; must be within 1-%d tokens, or 0/unset to inherit the built-in metadata",
				name, window, MaxModelContextWindow,
			)
		}
	}

	// Per-model request_timeout (ADR-071 D5): [0, 3600] seconds; 0 = "no
	// opinion", positive armed EXACTLY (never escalated). Separate loop: a
	// model without a window override still gets its deadline validated.
	for _, name := range modelNames {
		timeout := cfg.LLM.Models[name].RequestTimeout
		if timeout < 0 || timeout > maxAutoRetrySeconds {
			return fmt.Errorf(
				"llm.models.%q.request_timeout %d is not valid; must be within [0, %d] seconds, or 0/unset for the adaptive budget",
				name, timeout, maxAutoRetrySeconds,
			)
		}
	}

	// Validate the security.groups schema: only the fixed configurable groups,
	// never the reserved "system" group, group-enum policies only, and the
	// blocklist is an execute-only feature.
	for name, group := range cfg.Security.Groups {
		if name == ToolGroupSystem {
			return fmt.Errorf(
				"security group %q is reserved for system tools and cannot be configured",
				ToolGroupSystem,
			)
		}
		if !IsConfigurableToolGroup(name) {
			return fmt.Errorf(
				"unknown security group %q; must be one of: %s",
				name, strings.Join(sortedToolGroupNames, ", "),
			)
		}
		switch group.Policy {
		case GroupPolicyAllow, GroupPolicyUserConfirm, GroupPolicyDeny:
			// valid
		default:
			return fmt.Errorf(
				"security group %q has invalid policy %q; must be one of: %s, %s, %s",
				name, group.Policy, GroupPolicyAllow, GroupPolicyUserConfirm, GroupPolicyDeny,
			)
		}
		if name != ToolGroupExecute && len(group.Blocklist) > 0 {
			return fmt.Errorf(
				"security group %q does not support a blocklist; only %q does",
				name, ToolGroupExecute,
			)
		}
		for _, pattern := range group.Blocklist {
			if _, err := regexp.Compile(pattern); err != nil {
				return fmt.Errorf(
					"security group %q blocklist pattern %q does not compile: %w",
					name, pattern, err,
				)
			}
		}
	}

	// Validate security.silent_mode sub-policy enums: unset is valid here
	// (ApplyDefaults seeded the defaults); explicit values must come from
	// the sub-policy's enum.
	if err := ValidateSilentMode(cfg.Security.SilentMode); err != nil {
		return err
	}

	// Validate vector_index.content_filter thresholds: non-negative values,
	// whitespace ratio within [0, 1] — a mis-typed threshold would silently
	// disable a detector heuristic, so it fails fast at load.
	cf := cfg.VectorIndex.ContentFilter
	for name, v := range map[string]int{
		"generated_header_bytes":       cf.GeneratedHeaderBytes,
		"minified_min_bytes":           cf.MinifiedMinBytes,
		"minified_max_line_bytes":      cf.MinifiedMaxLineBytes,
		"pathological_min_bytes":       cf.PathologicalMinBytes,
		"pathological_max_token_bytes": cf.PathologicalMaxTokenBytes,
	} {
		if v < 0 {
			return fmt.Errorf("vector_index.content_filter.%s must be >= 0, got %d", name, v)
		}
	}
	if cf.MinifiedMaxWhitespaceRatio < 0 || cf.MinifiedMaxWhitespaceRatio > 1 {
		return fmt.Errorf("vector_index.content_filter.minified_max_whitespace_ratio must be within [0, 1], got %v",
			cf.MinifiedMaxWhitespaceRatio)
	}

	// Validate and normalize security.trusted_git_repos / harden_git_repos:
	// both hold absolute, Clean-ed roots (a relative entry could never match
	// and is rejected instead of staying dead config); duplicates rejected;
	// the two lists are mutually exclusive across the SAME trust-key forms
	// the runtime matcher probes (workspace.TrustProbePaths — best effort
	// where paths do not resolve), so a repo trusted under one key form and
	// hardened under another is rejected exactly like the literal collision.
	seenTrusted := make(map[string]struct{}, len(cfg.Security.TrustedGitRepos))
	trustedForms := make(map[string]struct{}, 2*len(cfg.Security.TrustedGitRepos))
	cleanTrusted := make([]TrustedGitRepo, 0, len(cfg.Security.TrustedGitRepos))
	for _, repo := range cfg.Security.TrustedGitRepos {
		if repo.Path == "" {
			return errors.New("security.trusted_git_repos must not contain empty paths")
		}
		cleaned := filepath.Clean(repo.Path)
		if !filepath.IsAbs(cleaned) {
			return fmt.Errorf(
				"security.trusted_git_repos entry %q must be an absolute path",
				repo.Path,
			)
		}
		if err := validateGitSemanticFingerprint(repo.SemanticFingerprint); err != nil {
			return fmt.Errorf("security.trusted_git_repos entry %q: %w", cleaned, err)
		}
		if _, dup := seenTrusted[cleaned]; dup {
			return fmt.Errorf("security.trusted_git_repos contains duplicate path %q", cleaned)
		}
		seenTrusted[cleaned] = struct{}{}
		for _, form := range workspace.TrustProbePaths(cleaned) {
			trustedForms[form] = struct{}{}
		}
		cleanTrusted = append(cleanTrusted, TrustedGitRepo{Path: cleaned, Fingerprint: repo.Fingerprint, SemanticFingerprint: repo.SemanticFingerprint})
	}
	cfg.Security.TrustedGitRepos = cleanTrusted

	seenHarden := make(map[string]struct{}, len(cfg.Security.HardenGitRepos))
	cleanHarden := make([]string, 0, len(cfg.Security.HardenGitRepos))
	for _, repo := range cfg.Security.HardenGitRepos {
		if repo == "" {
			return errors.New("security.harden_git_repos must not contain empty paths")
		}
		cleaned := filepath.Clean(repo)
		if !filepath.IsAbs(cleaned) {
			return fmt.Errorf(
				"security.harden_git_repos entry %q must be an absolute path",
				repo,
			)
		}
		if _, dup := seenHarden[cleaned]; dup {
			return fmt.Errorf("security.harden_git_repos contains duplicate path %q", cleaned)
		}
		for _, form := range workspace.TrustProbePaths(cleaned) {
			if _, conflict := trustedForms[form]; conflict {
				return fmt.Errorf("repository %q cannot be both trusted and hardened", cleaned)
			}
		}
		seenHarden[cleaned] = struct{}{}
		cleanHarden = append(cleanHarden, cleaned)
	}
	cfg.Security.HardenGitRepos = cleanHarden

	// Validate goal_loop.verification enum.
	switch cfg.GoalLoop.Verification {
	case "independent", "off":
		// valid
	default:
		return fmt.Errorf(
			"goal_loop.verification %q is not valid; must be one of: independent, off",
			cfg.GoalLoop.Verification,
		)
	}

	// Validate goal_loop.suggest bounds: the consult floor is a complexity
	// band value ([1,5]); negative/absurd values are config mistakes.
	if cfg.GoalLoop.Suggest.MinComplexity < 0 || cfg.GoalLoop.Suggest.MinComplexity > 5 {
		return fmt.Errorf(
			"goal_loop.suggest.min_complexity %d is not valid; must be within [0, 5] (0 = use the default)",
			cfg.GoalLoop.Suggest.MinComplexity,
		)
	}

	// E2S numerics must be non-negative (only hand-written YAML goes below
	// the seeds), and the anti-spin thresholds keep their ordering — a nudge
	// always precedes the abort.
	for name, v := range map[string]int{
		"max_steps":                 cfg.E2S.MaxSteps,
		"state_byte_limit":          cfg.E2S.StateByteLimit,
		"patch_retries":             cfg.E2S.PatchRetries,
		"observation_truncate":      cfg.E2S.ObservationTruncate,
		"observation_budget_tokens": cfg.E2S.ObservationBudgetTokens,
		"repeat_nudge_threshold":    cfg.E2S.RepeatNudgeThreshold,
		"repeat_abort_threshold":    cfg.E2S.RepeatAbortThreshold,
	} {
		if v < 0 {
			return fmt.Errorf("e2s.%s must be >= 0, got %d", name, v)
		}
	}
	if cfg.E2S.ObservationFillFraction < 0 {
		return fmt.Errorf("e2s.observation_fill_fraction must be >= 0, got %v", cfg.E2S.ObservationFillFraction)
	}
	if cfg.E2S.RepeatNudgeThreshold > cfg.E2S.RepeatAbortThreshold {
		return fmt.Errorf(
			"e2s.repeat_nudge_threshold (%d) must be <= e2s.repeat_abort_threshold (%d) so a nudge always precedes the abort",
			cfg.E2S.RepeatNudgeThreshold, cfg.E2S.RepeatAbortThreshold,
		)
	}
	// E2S tool-catalog narrowing: an unknown preset is a typo, not a sentinel
	// — rejected at load (the core filter fails closed to "core", so a
	// silent fallback would hide the mistake); allow/deny name tools.
	switch cfg.E2S.Tools.Preset {
	case E2SToolsPresetCore, E2SToolsPresetAll:
		// valid
	default:
		return fmt.Errorf(
			"e2s.tools.preset %q is not valid; must be one of: %s, %s",
			cfg.E2S.Tools.Preset, E2SToolsPresetCore, E2SToolsPresetAll,
		)
	}
	for _, name := range cfg.E2S.Tools.Allow {
		if strings.TrimSpace(name) == "" {
			return errors.New("e2s.tools.allow entries must be non-empty tool names")
		}
	}
	for _, name := range cfg.E2S.Tools.Deny {
		if strings.TrimSpace(name) == "" {
			return errors.New("e2s.tools.deny entries must be non-empty tool names")
		}
	}

	// Validate vector_index.execution_provider enum: ApplyDefaults has
	// already normalized empty to "auto", so anything else is user-authored.
	// OS admissibility is deliberately not checked here — the config is
	// portable between machines, and a value the host cannot honor fails
	// loudly at embedder-creation time (the loud CPU fallback arm in the
	// vector launcher).
	switch cfg.VectorIndex.ExecutionProvider {
	case VectorIndexProviderAuto, VectorIndexProviderCPU, VectorIndexProviderCUDA, VectorIndexProviderOpenVINO, VectorIndexProviderCoreML, VectorIndexProviderDirectML:
		// valid
	default:
		return fmt.Errorf(
			"vector_index.execution_provider %q is not valid; must be one of: %s, %s, %s, %s, %s, %s",
			cfg.VectorIndex.ExecutionProvider,
			VectorIndexProviderAuto, VectorIndexProviderCPU, VectorIndexProviderCUDA, VectorIndexProviderOpenVINO, VectorIndexProviderCoreML, VectorIndexProviderDirectML,
		)
	}

	// Validate vector_index.device_id. 0 (the first GPU) is the default;
	// negative indexes have no meaning.
	if cfg.VectorIndex.DeviceID < 0 {
		return fmt.Errorf(
			"vector_index.device_id %d is not valid; must be >= 0",
			cfg.VectorIndex.DeviceID,
		)
	}

	// vector_index.park_budget_mb: unset already resolved to the default, so
	// an explicit 0 is hand-authored and ambiguous (it would evict every
	// parked state the moment it parks) and is rejected; only -1 is a legal
	// negative. See specs/decisions/049-vector-index-memory-reduction.md.
	if budget := cfg.VectorIndex.ParkBudgetMb; budget != nil {
		switch {
		case *budget == 0:
			return errors.New(
				"vector_index.park_budget_mb must be > 0, or -1 to disable the byte budget; 0 is ambiguous",
			)
		case *budget < -1:
			return fmt.Errorf(
				"vector_index.park_budget_mb must be -1 (disabled) or a positive MiB value, got %d",
				*budget,
			)
		case *budget > maxMemoryLimitMiB:
			return fmt.Errorf(
				"vector_index.park_budget_mb %d exceeds the maximum of %d MiB (2 PiB); the MiB→bytes shift would overflow",
				*budget, maxMemoryLimitMiB,
			)
		}
	}

	// vector_index.corpus_residency_capacity: 0 is a DOCUMENTED value (the
	// default "retention off" / "no count bound" when a byte budget is
	// set), so unlike park_capacity there is no disable sentinel — anything
	// negative is a typo and fails load. See ADR-104 §5 (residency).
	if capacity := cfg.VectorIndex.CorpusResidencyCapacity; capacity != nil && *capacity < 0 {
		return fmt.Errorf(
			"vector_index.corpus_residency_capacity %d is not valid; must be >= 0 (0 disables retention together with a 0 budget)",
			*capacity,
		)
	}

	// vector_index.corpus_residency_budget_mb: same clean semantics — 0 is
	// the documented "no byte bound" (not an ambiguous disable), negatives
	// are typos, and the ceiling guards the consumer's MiB→bytes shift.
	if budget := cfg.VectorIndex.CorpusResidencyBudgetMb; budget != nil {
		if *budget < 0 {
			return fmt.Errorf(
				"vector_index.corpus_residency_budget_mb %d is not valid; must be >= 0 (0 means no byte bound)",
				*budget,
			)
		}
		if *budget > maxMemoryLimitMiB {
			return fmt.Errorf(
				"vector_index.corpus_residency_budget_mb %d exceeds the maximum of %d MiB (2 PiB); the MiB→bytes shift would overflow",
				*budget, maxMemoryLimitMiB,
			)
		}
	}

	// vector_index.store_disk_budget_mb: the §5 disk ledger's byte cap —
	// same clean semantics as the residency budget (0 = the documented
	// "no cap", negatives are typos, the ceiling guards the shift).
	if budget := cfg.VectorIndex.StoreDiskBudgetMb; budget != nil {
		if *budget < 0 {
			return fmt.Errorf(
				"vector_index.store_disk_budget_mb %d is not valid; must be >= 0 (0 means no disk cap)",
				*budget,
			)
		}
		if *budget > maxMemoryLimitMiB {
			return fmt.Errorf(
				"vector_index.store_disk_budget_mb %d exceeds the maximum of %d MiB (2 PiB); the MiB→bytes shift would overflow",
				*budget, maxMemoryLimitMiB,
			)
		}
	}

	// Validate vector_index.exclude_patterns: every entry must be a valid
	// doublestar glob (gitignore-style syntax minus negation), non-empty,
	// and within the count/length limits. A malformed pattern would
	// otherwise fail silently at match time — every walk skips the rule —
	// so it fails fast at load instead (and at the settings-save RPC, via
	// the same ValidateVectorIndexExcludePatterns helper).
	if err := ValidateVectorIndexExcludePatterns(cfg.VectorIndex.ExcludePatterns); err != nil {
		return err
	}

	// runtime.memory_soft_limit_mb: tri-state (see RuntimeConfig); only -1 is
	// a legal negative — anything below is a typo. The ceiling guards the
	// consumer's MiB→bytes shift: past it the shift overflows negative and
	// SetMemoryLimit ignores it, silently dropping the limit.
	if cfg.Runtime.MemorySoftLimitMB < -1 {
		return fmt.Errorf(
			"runtime.memory_soft_limit_mb must be -1 (off), 0/unset (auto), or a positive MiB value, got %d",
			cfg.Runtime.MemorySoftLimitMB,
		)
	}
	if cfg.Runtime.MemorySoftLimitMB > maxMemoryLimitMiB {
		return fmt.Errorf(
			"runtime.memory_soft_limit_mb %d exceeds the maximum of %d MiB (2 PiB); the MiB→bytes shift would overflow",
			cfg.Runtime.MemorySoftLimitMB, maxMemoryLimitMiB,
		)
	}

	return nil
}

// Notification banner-timeout sentinels, shared by the config layer, the
// FrontendAPI validation and the desktop transport so the three never drift.
const (
	// NotificationBannerTimeoutDaemonDefault leaves the lifetime to the
	// notification daemon (freedesktop expire_timeout = -1).
	NotificationBannerTimeoutDaemonDefault = -1

	// NotificationBannerTimeoutNever keeps the banner on screen until the
	// user clicks or dismisses it (freedesktop expire_timeout = 0).
	NotificationBannerTimeoutNever = 0

	// NotificationBannerTimeoutMaxSeconds caps an explicit lifetime at one
	// day — past that, "never expire" is the honest choice.
	NotificationBannerTimeoutMaxSeconds = 86400
)
