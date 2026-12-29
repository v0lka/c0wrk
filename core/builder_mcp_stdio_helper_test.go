package core

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// This file proves the mcp.path_extensions engine-boundary chain end to end
// through a real gateway start: configToGatewayConfig composes the child PATH
// (a ${VAR} entry left verbatim for fl1nt), StartGateway's server
// configuration expands the value, and fl1nt's stdio factory resolves the
// bare command against that PATH and spawns it. The projection tests in
// builder_mcp_test.go pin the composition; fl1nt's stdio_path_test.go pins
// the resolution mechanics — neither side alone covers the link, which is
// why this test exists (PR #344 review). Spec:
// specs/domains/capabilities.md (PATH extensions).
//
// Rather than shipping a helper binary, the test binary re-executes itself:
// when coreStdioHelperEnvVar is set, TestMain runs the scripted stdio MCP
// server below instead of the tests — the same pattern fl1nt's
// tools/mcp/server_test.go uses, no extra build step, works on every
// platform the package is tested on.

// coreStdioHelperEnvVar selects the scripted stdio MCP server behavior when
// the test binary is re-executed as a helper subprocess.
const coreStdioHelperEnvVar = "C0WRK_CORE_MCP_STDIO_HELPER_TEST"

// coreStdioHelperWedge answers initialize and tools/list so a connection and
// discovery complete; every unknown method is answered with a MethodNotFound
// error like any well-behaved JSON-RPC server (silence on the server/discover
// probe would stall the client's handshake for its whole probe bound).
const coreStdioHelperWedge = "wedge"

// coreStdioHelperPathFile names the file the helper writes its own PATH to at
// startup, so the test can assert what the spawned child actually saw.
const coreStdioHelperPathFile = "C0WRK_CORE_MCP_STDIO_HELPER_PATHFILE"

// TestMain lets the same test binary act as a scripted stdio MCP server when
// it is re-executed with coreStdioHelperEnvVar set.
func TestMain(m *testing.M) {
	if mode := os.Getenv(coreStdioHelperEnvVar); mode != "" {
		runCoreStdioHelper(mode)
		return
	}
	os.Exit(m.Run())
}

// runCoreStdioHelper implements the scripted stdio MCP server: newline
// -delimited JSON-RPC on stdin/stdout. It returns on stdin EOF — what
// Server.Close triggers by closing the child's stdin — so teardown never
// hangs.
func runCoreStdioHelper(mode string) {
	if mode != coreStdioHelperWedge {
		return
	}
	// The dump runs before any handshake traffic, so by the time the client
	// reports a connection the file already holds the child's real PATH.
	if pathFile := os.Getenv(coreStdioHelperPathFile); pathFile != "" {
		_ = os.WriteFile(pathFile, []byte(os.Getenv("PATH")), 0o600)
	}
	dec := json.NewDecoder(os.Stdin)
	enc := json.NewEncoder(os.Stdout)
	for {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params json.RawMessage `json:"params"`
		}
		if err := dec.Decode(&req); err != nil {
			return // stdin EOF or broken pipe: the client is gone
		}
		if len(req.ID) == 0 {
			continue // notification (e.g. notifications/initialized)
		}
		switch req.Method {
		case "initialize":
			// Echo the requested protocolVersion back: the client accepts
			// its own version by construction, whatever mcp-go revision the
			// pinned fl1nt speaks.
			var params struct {
				ProtocolVersion string `json:"protocolVersion"`
			}
			_ = json.Unmarshal(req.Params, &params)
			writeCoreHelperResult(enc, req.ID, map[string]any{
				"protocolVersion": params.ProtocolVersion,
				"capabilities":    map[string]any{},
				"serverInfo": map[string]any{
					"name":    "c0wrk-core-stdio-helper",
					"version": "1.0.0",
				},
			})
		case "tools/list":
			writeCoreHelperResult(enc, req.ID, map[string]any{
				"tools": []any{map[string]any{
					"name":        "probe_tool",
					"description": "served by the c0wrk core stdio test helper",
				}},
			})
		case "subscriptions/listen":
			writeCoreHelperResult(enc, req.ID, map[string]any{})
		default:
			// A well-behaved JSON-RPC server answers an unknown method with
			// MethodNotFound: mcp-go's Initialize probes "server/discover"
			// (the 2026-07-28 era) before falling back to the initialize
			// handshake, and silence would stall the connection for the
			// client's whole 5s discover-probe bound.
			writeCoreHelperError(enc, req.ID, -32601, "method not found")
		}
	}
}

func writeCoreHelperResult(enc *json.Encoder, id json.RawMessage, result any) {
	_ = enc.Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"result":  result,
	})
}

func writeCoreHelperError(enc *json.Encoder, id json.RawMessage, code int, message string) {
	_ = enc.Encode(map[string]any{
		"jsonrpc": "2.0",
		"id":      id,
		"error": map[string]any{
			"code":    code,
			"message": message,
		},
	})
}

// TestStartGateway_PathExtensionEnvVarResolvesBareCommand proves the full
// ${VAR} → PATH-composition → dial-time resolution chain through
// mcp.StartGateway: the bare command's executable exists ONLY under a
// path_extensions entry carrying ${VAR} — neither the test process's PATH
// nor any parent lookup can find it — so a connected server proves the
// child-PATH resolution ran, and the PATH the spawned child saw proves the
// entry was expanded before the walk consumed it. The expansion func is
// passed to StartGateway exactly as the builder passes cfg.ExpandEnvVars.
func TestStartGateway_PathExtensionEnvVarResolvesBareCommand(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("resolve test binary path: %v", err)
	}
	root := t.TempDir()
	extDir := filepath.Join(root, "wext")
	if err := os.MkdirAll(extDir, 0o755); err != nil {
		t.Fatalf("create extension dir: %v", err)
	}
	// The configured command stays extension-less exactly like a real
	// "npx"; the executable copy carries the Windows extension so the
	// PATHEXT candidates find it.
	command := "c0wrk-mcp-probe"
	fileName := command
	if runtime.GOOS == "windows" {
		fileName += ".exe"
	}
	data, err := os.ReadFile(exe)
	if err != nil {
		t.Fatalf("read test binary: %v", err)
	}
	if err := os.WriteFile(filepath.Join(extDir, fileName), data, 0o755); err != nil {
		t.Fatalf("copy test binary into the extension dir: %v", err)
	}

	marker := filepath.Join(root, "child-path")
	t.Setenv("C0WRK_MCP_TEST_EXTROOT", root)
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			PathExtensions: []string{"${C0WRK_MCP_TEST_EXTROOT}/wext"},
			Servers: map[string]BuilderMCPServer{
				"probe": {
					Transport: "stdio",
					Command:   command,
					Env: map[string]string{
						coreStdioHelperEnvVar:   coreStdioHelperWedge,
						coreStdioHelperPathFile: marker,
					},
				},
			},
		},
	}

	registry := tools.NewToolRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	gw, err := mcp.StartGateway(ctx, configToGatewayConfig(cfg), registry.ToolRegistry, os.ExpandEnv, nil)
	if err != nil {
		t.Fatalf("StartGateway: %v", err)
	}
	if gw == nil {
		t.Fatal("StartGateway returned a nil gateway with a configured server")
	}
	t.Cleanup(func() {
		if err := gw.Stop(); err != nil {
			t.Logf("gateway stop error (ignored): %v", err)
		}
	})

	srv := gw.GetServer("probe")
	if srv == nil {
		t.Fatal(`gateway has no "probe" server — its connect failed`)
	}
	if !srv.IsConnected() {
		t.Fatal("probe server is not connected: the bare command must resolve through the ${VAR} extension entry at dial time")
	}

	childPATHBytes, err := os.ReadFile(marker)
	if err != nil {
		t.Fatalf("the helper never ran (marker %s unreadable): %v", marker, err)
	}
	childPATH := string(childPATHBytes)
	// ToSlash on both sides: the entry's forward slash survives expansion,
	// while the composed child PATH and extDir may use either separator.
	if want := filepath.ToSlash(extDir); !strings.Contains(filepath.ToSlash(childPATH), want) {
		t.Errorf("child PATH = %q, want it to contain the expanded extension dir %q", childPATH, extDir)
	}
	if strings.Contains(childPATH, "${") {
		t.Errorf("child PATH = %q — the ${VAR} entry must be expanded before the child sees it", childPATH)
	}
}
