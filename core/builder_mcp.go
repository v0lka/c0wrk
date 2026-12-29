package core

import (
	"context"
	"errors"
	"maps"
	"os"
	"runtime"
	"strings"
	"time"

	"github.com/v0lka/fl1nt/tools/mcp"
)

// ReconfigureMCP reconfigures the MCP gateway with the given config, starting
// one if none exists (lifecycle: specs/domains/tool-system/mcp-gateway.md).
// It waits on mcpDone — NOT initDone — so a Reconfigure during the first
// seconds of startup cannot observe b.gateway == nil and race runMCPInit with
// a duplicate gateway.
//
// b.mu is held only around the snapshot and publication, never the network
// work: an unreachable endpoint can hold a dial for minutes, and b.mu sits on
// the GetConfig path, so convoying config readers behind it would freeze the
// settings dialog. Consistency is unaffected — the gateway serializes
// Reconfigures on its own mutex and reconfigureMu serializes this method.
func (b *OrchestratorBuilder) ReconfigureMCP(ctx context.Context, cfg *BuilderConfig) error {
	// Accepted policy is authoritative even when readiness or network reconciliation fails.
	b.mu.Lock()
	b.mcpModes = mcpServerModesFromConfig(cfg)
	stopping := b.mcpStopping
	b.mu.Unlock()
	if stopping {
		// StopGateway already gave up on this builder; rebuilding would race
		// the shutdown that declined to wait for the previous build.
		return errors.New("mcp reconfigure rejected: builder is shutting down")
	}
	if err := b.waitMCPReady(ctx); err != nil {
		return err
	}

	mcpCfg := configToGatewayConfig(cfg)

	// Serializes this call end to end: two callers that both find no gateway
	// would each dial one and orphan the loser. Taken BEFORE b.mu, never after.
	b.reconfigureMu.Lock()
	defer b.reconfigureMu.Unlock()

	// Snapshot the proxy client (also closes the race against RebuildProxy's
	// write) and the gateway pointer, then RELEASE the lock before network
	// work. The mcpStopping re-check is load-bearing: StopGateway may have
	// flipped it while this call was parked in waitMCPReady, and acting on —
	// or replacing — the gateway then would resurrect servers nothing stops.
	b.mu.RLock()
	mcpCfg.HTTPClient = b.proxyClient
	// Builder-owned elicitation seam, gated by the MRTR enabled flag riding
	// the reconfigured cfg — the same snapshot rule runMCPInit applies, so
	// the initial gateway and every reconfigure agree on the seam; fl1nt's
	// configChanged treats the resulting nil⇄non-nil flip as
	// reconnect-worthy (applyElicitationSeam).
	b.applyElicitationSeam(&mcpCfg, cfg)
	gw := b.gateway
	stopping = b.mcpStopping
	b.mu.RUnlock()
	if stopping {
		return errors.New("mcp reconfigure rejected: builder is shutting down")
	}

	if gw != nil {
		return gw.Reconfigure(ctx, mcpCfg, b.registry.ToolRegistry, cfg.ExpandEnvVars)
	}

	// No gateway: startup failed earlier (waitMCPReady rules out the startup
	// window). Dial outside b.mu, publish under it (runMCPInit's pattern).
	newGW, err := mcp.StartGateway(ctx, mcpCfg, b.registry.ToolRegistry, cfg.ExpandEnvVars, b.logger)
	if err != nil {
		return err
	}

	// Publish through the guarded helper: a shutdown that began while dialing
	// stops the fresh gateway instead of leaking it, and a meanwhile-recorded
	// work dir is applied.
	if !b.publishMCPGateway(newGW, nil) {
		return errors.New("mcp reconfigure rejected: builder is shutting down")
	}
	return nil
}

// currentMCPServerModes returns an independent current policy snapshot.
func (b *OrchestratorBuilder) currentMCPServerModes() map[string]CapabilityModes {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return maps.Clone(b.mcpModes)
}

// mcpStopStartupGrace bounds StopGateway's wait for an in-flight MCP startup;
// past it the startup goroutine keeps ownership of the not-yet-published
// gateway and stops it off the shutdown path. Protocol:
// specs/domains/tool-system/mcp-gateway.md.
const mcpStopStartupGrace = time.Second

// StopGateway stops the MCP gateway (app shutdown). It first marks the builder
// as shutting down under b.mu (no gateway can be published or reconfigured
// afterwards), aborts the in-flight startup so the join stays short, then
// joins within mcpStopStartupGrace. Protocol and the wedged-startup fallback:
// specs/domains/tool-system/mcp-gateway.md.
func (b *OrchestratorBuilder) StopGateway() error {
	b.mu.Lock()
	b.mcpStopping = true
	initCancel := b.mcpInitCancel
	b.mu.Unlock()

	// Abort the in-flight startup so the join below stays short.
	if initCancel != nil {
		initCancel()
	}

	waitCtx, cancel := context.WithTimeout(context.Background(), mcpStopStartupGrace)
	defer cancel()
	waitErr := b.waitMCPReady(waitCtx)

	b.mu.Lock()
	gw := b.gateway
	b.mu.Unlock()

	if waitErr != nil && gw == nil {
		// Startup still in flight past the grace: it owns stopping the
		// not-yet-published gateway; nothing is published here to stop.
		b.log().Info("MCP gateway startup still in flight during shutdown; startup goroutine owns stopping the not-yet-published gateway")
		return nil
	}
	if gw == nil {
		return nil
	}
	return gw.Stop()
}

// SetMCPWorkDir updates the default working directory for MCP stdio server
// processes: recorded in b.mcpWorkDir (applied by runMCPInit when the gateway
// is not yet assigned) and applied immediately otherwise. It deliberately does
// NOT wait on mcpDone — the apply is a pure field write, and waiting would
// queue this cheap call behind multi-second server discovery. Both writers
// take b.mu, so the last writer wins for the recorded field and the live
// gateway alike; gw.SetDefaultWorkDir takes the gateway's own mutex, so there
// is no nested-lock risk.
func (b *OrchestratorBuilder) SetMCPWorkDir(path string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mcpWorkDir = path
	if b.gateway != nil {
		b.gateway.SetDefaultWorkDir(path)
	}
}

// mcpModeDisabled mirrors config.MCPServerModeDisabled; core never imports
// backend/config, so the value is duplicated. The gating-relevant siblings
// live in orchestrator_mcp.go next to their consumer.
const mcpModeDisabled = "disabled"

// mcpTransportStdio mirrors fl1nt's stdio transport name; the empty transport
// resolves to it at dial time.
const mcpTransportStdio = "stdio"

// isStdioTransport reports whether the entry spawns a local process —
// transport "stdio", or the empty default. An HTTP entry has no process
// environment and is never given a PATH.
func isStdioTransport(transport string) bool {
	return transport == "" || transport == mcpTransportStdio
}

// composeStdioPATH prepends extensions to base with the platform PATH
// separator. No extensions yields "" (the caller then leaves Env untouched);
// an empty base never leaves a trailing separator, which POSIX reads as the
// current directory.
func composeStdioPATH(extensions []string, base string) string {
	if len(extensions) == 0 {
		return ""
	}
	joined := strings.Join(extensions, string(os.PathListSeparator))
	if base == "" {
		return joined
	}
	return joined + string(os.PathListSeparator) + base
}

// stdioPATHKey returns the key of env's PATH variable — the exact "PATH"
// spelling everywhere, plus case-variant matches on Windows, which matches
// environment names case-insensitively (`Path` is the process-typical
// spelling there; on Unix a `Path` variable is NOT the PATH and must never
// be picked up as one). With several spellings present on Windows the
// returned one is unspecified. ok=false means no PATH variable is set in
// env.
func stdioPATHKey(env map[string]string, goos string) (key string, ok bool) {
	if goos != "windows" {
		_, ok := env["PATH"]
		return "PATH", ok
	}
	for k := range env {
		if strings.EqualFold(k, "PATH") {
			return k, true
		}
	}
	return "PATH", false
}

// setStdioPATH writes value as env's PATH variable under key. On Windows —
// which matches environment names case-insensitively — every other
// case-variant spelling of key is dropped first: leaving two (`PATH` and the
// process-typical `Path`) would let exec's case-insensitive environment
// dedup, which keeps the last occurrence, resolve the child's PATH by Go's
// random map iteration order. When env carried several spellings to begin
// with, which one becomes the survivor is unspecified — exactly one does.
func setStdioPATH(env map[string]string, goos, key, value string) {
	if goos == "windows" {
		for k := range env {
			if k != key && strings.EqualFold(k, key) {
				delete(env, k)
			}
		}
	}
	env[key] = value
}

// mcpServerModesFromConfig projects per-server MCP capability modes into the
// runtime map; both-empty entries are omitted (absent = auto). Dial rule and
// canonical values: specs/domains/capabilities.md.
func mcpServerModesFromConfig(cfg *BuilderConfig) map[string]CapabilityModes {
	if len(cfg.MCP.Servers) == 0 {
		return nil
	}
	modes := make(map[string]CapabilityModes, len(cfg.MCP.Servers))
	for name, srv := range cfg.MCP.Servers {
		if srv.ChatMode == "" && srv.CodeMode == "" {
			continue // both auto — absent entry
		}
		modes[name] = CapabilityModes{ChatMode: srv.ChatMode, CodeMode: srv.CodeMode}
	}
	if len(modes) == 0 {
		return nil
	}
	return modes
}

// applyElicitationSeam attaches the builder-owned elicitation seam to one
// gateway config, gated by the MRTR enabled flag: the func is nil (Layer-1
// behavior — an input_required result fails with "no elicitation handler
// configured") unless mcp.mrtr.enabled armed it AND a host callback was
// injected at construction. Callers hold b.mu (RLock suffices — the field is
// write-once at construction). The round-trip budget is carried by
// configToGatewayConfig (pure data). See
// specs/decisions/151-mrtr-elicitation-hitl.md.
func (b *OrchestratorBuilder) applyElicitationSeam(mcpCfg *mcp.GatewayConfig, cfg *BuilderConfig) {
	if !cfg.MCP.MRTR.Enabled {
		mcpCfg.ElicitationFunc = nil
		return
	}
	mcpCfg.ElicitationFunc = b.elicitationFunc
}

// configToGatewayConfig converts BuilderConfig to MCP GatewayConfig.
func configToGatewayConfig(cfg *BuilderConfig) mcp.GatewayConfig {
	entries := make(map[string]mcp.ServerEntry, len(cfg.MCP.Servers))
	for name, srv := range cfg.MCP.Servers {
		// A both-disabled server is omitted from the gateway config entirely —
		// never spawned, never connected (specs/domains/capabilities.md, dial
		// rule); a single-context-disabled server stays dialed for the other
		// context and is gated per task there.
		if srv.ChatMode == mcpModeDisabled && srv.CodeMode == mcpModeDisabled {
			continue
		}
		env := srv.Env
		if len(cfg.MCP.PathExtensions) > 0 && isStdioTransport(srv.Transport) {
			// Clone so the operator's Env map is never mutated. A per-server
			// PATH is the base exactly as the operator set it — even an
			// explicitly empty one, which confines the server to the
			// extensions alone; only an absent key inherits the process PATH.
			env = maps.Clone(srv.Env)
			if env == nil {
				env = make(map[string]string, 1)
			}
			goos := runtime.GOOS
			pathKey, hasBase := stdioPATHKey(srv.Env, goos)
			var base string
			if hasBase {
				base = srv.Env[pathKey]
			} else {
				// os.Getenv matches variable names case-insensitively on
				// Windows, so this finds the process `Path` there too.
				base = os.Getenv("PATH")
				pathKey = "PATH" // canonical spelling for a fresh key
			}
			setStdioPATH(env, goos, pathKey, composeStdioPATH(cfg.MCP.PathExtensions, base))
			// The command is forwarded verbatim: fl1nt's stdio factory
			// resolves a bare command name against the child's own PATH at
			// dial time (tools/mcp/stdio_path.go in fl1nt) — the parent's
			// exec.LookPath never sees the composed PATH, and dial-time
			// resolution also re-runs on every (re)connect, so it tracks
			// environment changes a config-time rewrite would have frozen.
		}
		entries[name] = mcp.ServerEntry{
			Transport:   srv.Transport,
			Command:     srv.Command,
			Args:        srv.Args,
			Env:         env,
			URL:         srv.URL,
			Headers:     srv.Headers,
			WorkDir:     srv.WorkDir,
			Timeout:     srv.Timeout,
			CallTimeout: srv.CallTimeout,
			// The task channel (mcp.tasks, SEP-2663) is a global knob
			// projected onto every entry: the extension declaration and the
			// overall task budget are per-server in fl1nt, but c0wrk exposes
			// no per-server task override — one master switch, one budget
			// (fl1nt's configChanged diffs both, so an effective flip is
			// reconnect-worthy). See specs/decisions/152-mcp-tasks.md.
			TasksEnabled: cfg.MCP.Tasks.Enabled,
			TaskTimeout:  cfg.MCP.Tasks.Timeout,
		}
	}
	return mcp.GatewayConfig{
		Servers:        entries,
		DefaultWorkDir: cfg.MCP.DefaultWorkDir,
		// The round-trip budget rides the data conversion (fl1nt resolves
		// unset/negative to 3 and clamps above 10 — the same figures
		// core/mcpinput pins). The ElicitationFunc itself is builder-owned
		// (a function cannot travel through this data-only conversion) and
		// is attached by the callers' seam snapshot.
		ElicitationMaxRoundTrips: cfg.MCP.MRTR.MaxRoundTrips,
	}
}
