package core

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/tools"
	sdktools "github.com/v0lka/fl1nt/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// TestConfigToGatewayConfig_MCPTimeouts verifies the per-server timeout /
// call_timeout durations are copied from BuilderMCPServer into the fl1nt/tools/mcp
// mcp.ServerEntry the gateway consumes.
func TestConfigToGatewayConfig_MCPTimeouts(t *testing.T) {
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"srv": {
					Transport:   "http",
					URL:         "https://example.com/mcp",
					Timeout:     30 * time.Second,
					CallTimeout: 2 * time.Minute,
				},
			},
		},
	}

	gw := configToGatewayConfig(cfg)
	entry, ok := gw.Servers["srv"]
	if !ok {
		t.Fatal(`server "srv" missing from gateway config`)
	}
	if entry.Timeout != 30*time.Second {
		t.Errorf("ServerEntry.Timeout = %v, want 30s", entry.Timeout)
	}
	if entry.CallTimeout != 2*time.Minute {
		t.Errorf("ServerEntry.CallTimeout = %v, want 2m", entry.CallTimeout)
	}
}

// TestConfigToGatewayConfig_DisabledServerSkipped pins the never-dialed
// contract: a server disabled in BOTH contexts is omitted from the gateway
// config entirely (so no process spawns and no connection opens, at startup
// and on reconfigure alike), while any other combination — auto, manual,
// empty (the default), or a single-context disabled — stays. A one-context
// disabled server must remain dialable for the other context; its tools are
// withheld per task by the orchestrator's mode gating, not by skipping it
// here.
func TestConfigToGatewayConfig_DisabledServerSkipped(t *testing.T) {
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"auto":          {Transport: "stdio", Command: "cmd-a", ChatMode: "auto", CodeMode: "auto"},
				"manual":        {Transport: "stdio", Command: "cmd-m", ChatMode: "manual", CodeMode: "manual"},
				"empty":         {Transport: "stdio", Command: "cmd-e"},
				"chat-disabled": {Transport: "stdio", Command: "cmd-cd", ChatMode: "disabled", CodeMode: "manual"},
				"code-disabled": {Transport: "stdio", Command: "cmd-dd", ChatMode: "auto", CodeMode: "disabled"},
				"both-disabled": {Transport: "stdio", Command: "cmd-bd", ChatMode: "disabled", CodeMode: "disabled"},
			},
		},
	}

	gw := configToGatewayConfig(cfg)
	if _, ok := gw.Servers["both-disabled"]; ok {
		t.Error(`server disabled in both contexts must NOT be present in the gateway config — it is never dialed`)
	}
	for _, name := range []string{"auto", "manual", "empty", "chat-disabled", "code-disabled"} {
		if _, ok := gw.Servers[name]; !ok {
			t.Errorf("server %q missing from gateway config: only both-contexts-disabled is skipped", name)
		}
	}
}

// TestConfigToGatewayConfig_EmptyServersMap pins the empty-map zero
// regression: no servers configured produces an empty (non-nil-less) gateway
// server map with no dial attempts.
func TestConfigToGatewayConfig_EmptyServersMap(t *testing.T) {
	gw := configToGatewayConfig(&BuilderConfig{})
	if len(gw.Servers) != 0 {
		t.Errorf("gateway servers = %v, want empty for an empty builder config", gw.Servers)
	}
}

// TestComposeStdioPATH pins the pure PATH composition behind
// mcp.path_extensions: no extensions yields "" (the caller then leaves Env
// untouched), entries keep their order and join with the platform separator,
// and an empty base never leaves a trailing separator (which POSIX reads as
// the current directory).
func TestComposeStdioPATH(t *testing.T) {
	sep := string(os.PathListSeparator)
	cases := []struct {
		name       string
		extensions []string
		base       string
		want       string
	}{
		{"nil extensions", nil, "/usr/bin", ""},
		{"empty extensions", []string{}, "/usr/bin", ""},
		{"nil extensions, empty base", nil, "", ""},
		{"single", []string{"/opt/node/bin"}, "/usr/bin", "/opt/node/bin" + sep + "/usr/bin"},
		{"multiple keep order", []string{"/a", "/b"}, "/usr/bin", "/a" + sep + "/b" + sep + "/usr/bin"},
		{"empty base, no trailing separator", []string{"/a", "/b"}, "", "/a" + sep + "/b"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := composeStdioPATH(tc.extensions, tc.base); got != tc.want {
				t.Errorf("composeStdioPATH(%q, %q) = %q, want %q", tc.extensions, tc.base, got, tc.want)
			}
		})
	}
}

// TestConfigToGatewayConfig_PathExtensions pins the mcp.path_extensions
// projection: every stdio entry — explicit transport or the empty default —
// gets the extensions prepended in order before the inherited PATH; a
// per-server Env.PATH replaces the process PATH as the base (an explicitly
// empty one confines the server to the extensions); the source Env map is
// never mutated; an HTTP entry is untouched; and with no extensions the Env
// map is passed through as the very same map.
func TestConfigToGatewayConfig_PathExtensions(t *testing.T) {
	sep := string(os.PathListSeparator)
	// The inherited base is passed through verbatim — composeStdioPATH never
	// re-joins the base's own components — so the process PATH the test
	// installs must be spelled with the platform separator too (';' on
	// Windows, where a ':'-joined base would survive verbatim and never
	// match the expectation built with sep).
	t.Setenv("PATH", "/usr/bin"+sep+"/bin")
	ext := []string{"/ext/first", "/ext/second"}
	wantInherited := strings.Join([]string{"/ext/first", "/ext/second", "/usr/bin", "/bin"}, sep)

	perServerEnv := map[string]string{"FOO": "bar", "PATH": "/custom/bin"}
	httpEnv := map[string]string{"PATH": "/keep/bin"}
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			PathExtensions: ext,
			Servers: map[string]BuilderMCPServer{
				"explicit-stdio":  {Transport: "stdio", Command: "a"},
				"default-stdio":   {Command: "b"},
				"per-server-path": {Transport: "stdio", Command: "c", Env: perServerEnv},
				"empty-path":      {Transport: "stdio", Command: "d", Env: map[string]string{"PATH": ""}},
				"http":            {Transport: "http", URL: "https://example.com/mcp", Env: httpEnv},
			},
		},
	}

	gw := configToGatewayConfig(cfg)

	for _, name := range []string{"explicit-stdio", "default-stdio"} {
		if got := gw.Servers[name].Env["PATH"]; got != wantInherited {
			t.Errorf("%s: PATH = %q, want %q (extensions prepended before the inherited PATH)", name, got, wantInherited)
		}
	}

	// A per-server PATH is the base instead of the process PATH; the other
	// variables survive the clone.
	perServer := gw.Servers["per-server-path"]
	if want := "/ext/first" + sep + "/ext/second" + sep + "/custom/bin"; perServer.Env["PATH"] != want {
		t.Errorf("per-server-path: PATH = %q, want %q (per-server PATH as the base)", perServer.Env["PATH"], want)
	}
	if perServer.Env["FOO"] != "bar" {
		t.Errorf("per-server-path: FOO = %q, want %q preserved", perServer.Env["FOO"], "bar")
	}

	// An explicitly empty per-server PATH is honored as the base: extensions
	// only, nothing inherited.
	if want := "/ext/first" + sep + "/ext/second"; gw.Servers["empty-path"].Env["PATH"] != want {
		t.Errorf("empty-path: PATH = %q, want %q (explicit empty PATH confines the server)", gw.Servers["empty-path"].Env["PATH"], want)
	}

	// The operator's Env map is never mutated.
	if perServerEnv["PATH"] != "/custom/bin" {
		t.Errorf("source srv.Env[PATH] mutated: %q, want %q", perServerEnv["PATH"], "/custom/bin")
	}

	// An HTTP entry has no process environment: its Env is the same map,
	// untouched.
	httpEntry := gw.Servers["http"]
	if httpEntry.Env["PATH"] != "/keep/bin" {
		t.Errorf("http: PATH = %q, want %q untouched", httpEntry.Env["PATH"], "/keep/bin")
	}
	if reflect.ValueOf(httpEntry.Env).Pointer() != reflect.ValueOf(httpEnv).Pointer() {
		t.Error("http: Env must be passed through as the same map, not cloned")
	}

	// Zero regression: with no extensions the stdio Env is the very same map
	// and no PATH is injected.
	plainEnv := map[string]string{"FOO": "bar"}
	plain := configToGatewayConfig(&BuilderConfig{MCP: BuilderMCPConfig{
		Servers: map[string]BuilderMCPServer{"plain": {Transport: "stdio", Command: "a", Env: plainEnv}},
	}})
	if _, ok := plain.Servers["plain"].Env["PATH"]; ok {
		t.Error("no extensions must not inject PATH")
	}
	if reflect.ValueOf(plain.Servers["plain"].Env).Pointer() != reflect.ValueOf(plainEnv).Pointer() {
		t.Error("no extensions must pass srv.Env through as the same map")
	}

	// A nil Env with extensions yields a non-nil map carrying only PATH.
	nilEnv := configToGatewayConfig(&BuilderConfig{MCP: BuilderMCPConfig{
		PathExtensions: ext,
		Servers:        map[string]BuilderMCPServer{"nil-env": {Command: "a"}},
	}})
	if got := nilEnv.Servers["nil-env"].Env["PATH"]; got != wantInherited {
		t.Errorf("nil-env: PATH = %q, want %q", got, wantInherited)
	}
	if len(nilEnv.Servers["nil-env"].Env) != 1 {
		t.Errorf("nil-env: Env = %v, want exactly one entry (PATH)", nilEnv.Servers["nil-env"].Env)
	}
}

// TestStdioPATHKey pins the PATH-variable lookup behind mcp.path_extensions
// on both platform semantics: an exact "PATH" key everywhere, and — Windows
// matches environment names case-insensitively — any case-variant spelling
// there (`Path` is the process-typical one). On Unix a `Path` key is NOT the
// PATH variable and must not be picked up as one.
func TestStdioPATHKey(t *testing.T) {
	cases := []struct {
		name string
		env  map[string]string
		goos string
		want string
		ok   bool
	}{
		{"unix exact", map[string]string{"PATH": "/a"}, "darwin", "PATH", true},
		{"unix Path is not PATH", map[string]string{"Path": "/a"}, "darwin", "PATH", false},
		{"unix absent", map[string]string{"FOO": "bar"}, "linux", "PATH", false},
		{"windows Path", map[string]string{"Path": "/a"}, "windows", "Path", true},
		{"windows PATH", map[string]string{"PATH": "/a"}, "windows", "PATH", true},
		{"windows lowercase", map[string]string{"path": "/a"}, "windows", "path", true},
		{"windows absent", nil, "windows", "PATH", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			key, ok := stdioPATHKey(tc.env, tc.goos)
			if ok != tc.ok || (ok && key != tc.want) {
				t.Errorf("stdioPATHKey(%v, %q) = (%q, %v), want (%q, %v)", tc.env, tc.goos, key, ok, tc.want, tc.ok)
			}
		})
	}
}

// TestConfigToGatewayConfig_PathExtensionsWindowsCaseVariant pins the Windows
// spelling hazard: a per-server Env carrying the process-typical `Path` key
// is the base, the composed value overwrites that same key in place, and no
// second case-variant spelling is added — two of them would let exec's
// case-insensitive environment dedup (which keeps the last occurrence)
// resolve the child's PATH by Go's random map iteration order. CI's windows
// leg runs this; other platforms only compile it.
func TestConfigToGatewayConfig_PathExtensionsWindowsCaseVariant(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("Windows-only: exercises the case-insensitive PATH variable spelling")
	}
	env := map[string]string{"FOO": "bar", "Path": `C:\tools\bin`}
	cfg := &BuilderConfig{MCP: BuilderMCPConfig{
		PathExtensions: []string{`C:\ext\bin`},
		Servers:        map[string]BuilderMCPServer{"srv": {Transport: "stdio", Command: "a", Env: env}},
	}}

	gw := configToGatewayConfig(cfg)
	srv := gw.Servers["srv"]
	if want := `C:\ext\bin` + string(os.PathListSeparator) + `C:\tools\bin`; srv.Env["Path"] != want {
		t.Errorf("srv.Env[Path] = %q, want %q (extensions prepended to the per-server Path, same key kept)", srv.Env["Path"], want)
	}
	if srv.Env["FOO"] != "bar" {
		t.Errorf("srv.Env[FOO] = %q, want preserved", srv.Env["FOO"])
	}
	for k := range srv.Env {
		if k != "Path" && k != "FOO" {
			t.Errorf("srv.Env has stray key %q — a second case-variant PATH spelling must never be added", k)
		}
	}
	if len(srv.Env) != 2 {
		t.Errorf("srv.Env = %v, want exactly {FOO, Path}", srv.Env)
	}
}

// mustWriteFile and mustMkdirAll build the filesystem fixtures the
// path-extension resolution tests stat. Mode bits only matter on Unix hosts
// — Windows cannot observe them — which is exactly what the gated cases
// below document.
func mustWriteFile(t *testing.T, path, content string, mode os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatalf("write fixture %s: %v", path, err)
	}
}

func mustMkdirAll(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(path, 0o755); err != nil {
		t.Fatalf("mkdir fixture %s: %v", path, err)
	}
}

// TestResolveStdioCommand pins the bare-command resolution behind
// mcp.path_extensions: exec resolves a name without a path separator via
// exec.LookPath against the PARENT's PATH, so the extensions have to be
// walked at config time for the command to spawn at all. The table runs
// both platform semantics on every host — the resolver takes goos, and the
// Windows checks are existence-based, observable anywhere — except the
// Unix-execute-bit cases, which a Windows host cannot represent (Go's
// Windows Stat reports no mode bits) and which the dedicated
// configToGatewayConfig test covers natively there instead.
func TestResolveStdioCommand(t *testing.T) {
	root := t.TempDir()
	bin1 := filepath.Join(root, "bin1")
	bin2 := filepath.Join(root, "bin2")
	wext := filepath.Join(root, "wext")
	for _, d := range []string{bin1, bin2, wext} {
		mustMkdirAll(t, d)
	}
	mustWriteFile(t, filepath.Join(bin1, "probe"), "#!/bin/sh\n", 0o755)
	mustWriteFile(t, filepath.Join(bin1, "notexec"), "x", 0o644)
	mustMkdirAll(t, filepath.Join(bin1, "dirprobe"))
	mustWriteFile(t, filepath.Join(bin2, "second"), "#!/bin/sh\n", 0o755)
	mustWriteFile(t, filepath.Join(wext, "probe.bat"), "x", 0o644)
	mustWriteFile(t, filepath.Join(wext, "probe.bat.exe"), "x", 0o644)
	mustWriteFile(t, filepath.Join(wext, "npx.cmd"), "x", 0o644)
	mustWriteFile(t, filepath.Join(wext, "ghost.bat.exe"), "x", 0o644)
	mustWriteFile(t, filepath.Join(wext, "winprobe.exe"), "x", 0o644)

	// Deterministic PATHEXT order for the goos=windows cases — the resolver
	// reads the same variable exec's pathExt does.
	t.Setenv("PATHEXT", ".COM;.EXE;.BAT;.CMD")

	cases := []struct {
		name       string
		goos       string
		command    string
		extensions []string
		expandEnv  func(string) string
		want       string
	}{
		{"miss unchanged", "darwin", "missing", []string{bin1}, nil, "missing"},
		{"windows miss unchanged", "windows", "missing", []string{wext}, nil, "missing"},
		{"empty command unchanged", "darwin", "", []string{bin1}, nil, ""},
		{"unix absolute path unchanged", "darwin", filepath.Join(bin1, "probe"), []string{bin1}, nil, filepath.Join(bin1, "probe")},
		{"unix relative path unchanged", "darwin", "sub/probe", []string{bin1}, nil, "sub/probe"},
		{"windows drive-bearing unchanged", "windows", "C:tool", []string{wext}, nil, "C:tool"},
		{"windows backslash path unchanged", "windows", `C:\tools\npx.cmd`, []string{wext}, nil, `C:\tools\npx.cmd`},
		{"windows slash path unchanged", "windows", "sub/probe.bat", []string{wext}, nil, "sub/probe.bat"},
		{"directory skipped", "darwin", "dirprobe", []string{bin1}, nil, "dirprobe"},
		{"nil expander keeps the literal dir", "darwin", "probe", []string{"${ROOT}/bin1"}, nil, "probe"},
		// Windows-semantics twins of the gated ${VAR} cases below: the
		// expansion walk itself is platform-independent, and existence
		// checks observe the same fixtures on every host, so the Windows
		// CI leg still pins the env logic (the unix twins cannot run there
		// — their hit expectations need the execute bit). The command is
		// extension-less, so it resolves through a PATHEXT suffix: Windows
		// never tries a bare extension-less name (findExecutable, os/exec
		// lp_windows.go).
		{"windows expanded dir is walked", "windows", "npx", []string{"${ROOT}/wext"},
			func(s string) string { return strings.ReplaceAll(s, "${ROOT}", root) }, filepath.Join(wext, "npx.cmd")},
		{"windows directory expanding empty is skipped", "windows", "npx", []string{"${EMPTY}", wext},
			func(s string) string {
				if s == "${EMPTY}" {
					return ""
				}
				return s
			}, filepath.Join(wext, "npx.cmd")},
		{"windows PATHEXT suffix order", "windows", "npx", []string{wext}, nil, filepath.Join(wext, "npx.cmd")},
		{"windows own extension first", "windows", "probe.bat", []string{wext}, nil, filepath.Join(wext, "probe.bat")},
		{"windows appended extension for extensionful names", "windows", "ghost.bat", []string{wext}, nil, filepath.Join(wext, "ghost.bat.exe")},
		{"windows existence without an execute bit", "windows", "winprobe", []string{wext}, nil, filepath.Join(wext, "winprobe.exe")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveStdioCommand(tc.command, tc.extensions, tc.expandEnv, tc.goos)
			if got != tc.want {
				t.Errorf("resolveStdioCommand(%q, …, %q) = %q, want %q", tc.command, tc.goos, got, tc.want)
			}
		})
	}

	// The Unix walk — first match wins, list order preserved, the execute
	// bit required — runs only where mode bits are observable. The ${VAR}
	// cases live here (not in the table above) because their hit
	// expectations need that bit; the goos=windows twins in the table keep
	// the expansion logic covered on hosts stuck here.
	if runtime.GOOS != "windows" {
		unix := []struct {
			name       string
			command    string
			extensions []string
			expandEnv  func(string) string
			want       string
		}{
			{"first match wins", "probe", []string{bin1, bin2}, nil, filepath.Join(bin1, "probe")},
			{"list order preserved", "second", []string{bin1, bin2}, nil, filepath.Join(bin2, "second")},
			{"non-executable skipped", "notexec", []string{bin1}, nil, "notexec"},
			{"expanded dir is walked", "probe", []string{"${ROOT}/bin1"},
				func(s string) string { return strings.ReplaceAll(s, "${ROOT}", root) }, filepath.Join(bin1, "probe")},
			{"directory expanding empty is skipped", "probe", []string{"${EMPTY}", bin1},
				func(s string) string {
					if s == "${EMPTY}" {
						return ""
					}
					return s
				}, filepath.Join(bin1, "probe")},
		}
		for _, tc := range unix {
			t.Run("unix "+tc.name, func(t *testing.T) {
				got := resolveStdioCommand(tc.command, tc.extensions, tc.expandEnv, "darwin")
				if got != tc.want {
					t.Errorf("resolveStdioCommand(%q, …, darwin) = %q, want %q", tc.command, got, tc.want)
				}
			})
		}
	}
}

// TestConfigToGatewayConfig_ResolvesBareCommandThroughExtensions pins the
// config-time wiring: a bare stdio command is rewritten to the first
// executable found under the extension directories (the same precedence the
// composed PATH gives them), with ${VAR} expanded for the walk through the
// builder's ExpandEnvVars seam, while a path-bearing command, a miss, an
// HTTP entry, and every no-extension config keep the command exactly as
// configured.
func TestConfigToGatewayConfig_ResolvesBareCommandThroughExtensions(t *testing.T) {
	dir := t.TempDir()
	// The fixture must be findable under the HOST platform's match rules —
	// the execute bit on Unix, a PATHEXT suffix on Windows.
	bare := "gitlab-mcp"
	resolved := filepath.Join(dir, bare)
	if runtime.GOOS == "windows" {
		resolved = filepath.Join(dir, "gitlab-mcp.cmd")
		mustWriteFile(t, resolved, "", 0o644)
	} else {
		mustWriteFile(t, resolved, "#!/bin/sh\n", 0o755)
	}

	cfg := &BuilderConfig{MCP: BuilderMCPConfig{
		PathExtensions: []string{dir},
		Servers: map[string]BuilderMCPServer{
			"bare-resolved":  {Transport: "stdio", Command: bare},
			"miss-unchanged": {Transport: "stdio", Command: "absent-mcp"},
			"path-unchanged": {Transport: "stdio", Command: filepath.Join(dir, bare)},
			"http-untouched": {Transport: "http", URL: "https://example.com/mcp", Command: bare},
		},
	}}

	gw := configToGatewayConfig(cfg)
	if got := gw.Servers["bare-resolved"].Command; got != resolved {
		t.Errorf("bare-resolved: Command = %q, want the resolved %q", got, resolved)
	}
	if got := gw.Servers["miss-unchanged"].Command; got != "absent-mcp" {
		t.Errorf("miss-unchanged: Command = %q, want it unchanged (fallback to the app's own PATH)", got)
	}
	if got := gw.Servers["path-unchanged"].Command; got != filepath.Join(dir, bare) {
		t.Errorf("path-unchanged: Command = %q, want it unchanged (no PATH search for separator-bearing commands)", got)
	}
	if got := gw.Servers["http-untouched"].Command; got != bare {
		t.Errorf("http-untouched: Command = %q, want it unchanged (no process, no resolution)", got)
	}

	// ${VAR} in an extension directory is expanded for the walk through the
	// builder's ExpandEnvVars seam — config time precedes fl1nt's dial-time
	// env expansion, and the command is not a value fl1nt expands at all.
	expanded := configToGatewayConfig(&BuilderConfig{
		ExpandEnvVars: func(s string) string { return strings.ReplaceAll(s, "${EXT}", dir) },
		MCP: BuilderMCPConfig{
			PathExtensions: []string{"${EXT}"},
			Servers:        map[string]BuilderMCPServer{"srv": {Command: bare}},
		},
	})
	if got := expanded.Servers["srv"].Command; got != resolved {
		t.Errorf("expanded: Command = %q, want %q (${VAR} expanded for the walk)", got, resolved)
	}

	// The resolution rides the same gate as the PATH composition: with no
	// extensions the bare command is never rewritten.
	plain := configToGatewayConfig(&BuilderConfig{MCP: BuilderMCPConfig{
		Servers: map[string]BuilderMCPServer{"plain": {Command: bare}},
	}})
	if got := plain.Servers["plain"].Command; got != bare {
		t.Errorf("plain: Command = %q, want %q with no extensions configured", got, bare)
	}
}

// TestStdioPATHSpawnHelper is not a test: it is the helper process the
// spawn proof below copies into an extension directory and runs. The env
// gate keeps a normal suite run a no-op, mirroring os/exec's own
// TestHelperProcess pattern.
func TestStdioPATHSpawnHelper(t *testing.T) {
	if os.Getenv("C0WRK_STDIO_PROBE") != "1" {
		return
	}
	if _, err := fmt.Fprintln(os.Stdout, "spawn-ok"); err != nil {
		os.Exit(1)
	}
	os.Exit(0)
}

// TestConfigToGatewayConfig_PathExtensionsSpawnThroughComposedPATH is the
// end-to-end proof the review asked for: a real process spawn in which the
// executable's directory is reachable ONLY through mcp.path_extensions. It
// first pins the diagnosis — a bare command cannot be spawned from a PATH
// that exists only in cmd.Env, because exec's LookPath searches the
// parent's PATH — and then the fix: the gateway entry's rewritten command
// spawns under exactly the entry's composed environment, fl1nt's command
// factory in miniature.
func TestConfigToGatewayConfig_PathExtensionsSpawnThroughComposedPATH(t *testing.T) {
	dir := t.TempDir()
	// A directory that exists but holds no probe: the parent PATH points
	// here, so the extension directory is the only place the probe lives.
	emptyBin := filepath.Join(t.TempDir(), "empty-bin")
	mustMkdirAll(t, emptyBin)
	t.Setenv("PATH", emptyBin)

	bare := "c0wrk-probe"
	probePath := filepath.Join(dir, bare)
	if runtime.GOOS == "windows" {
		probePath += ".exe"
	}
	// The test binary itself becomes the probe — spawnable on every host,
	// and it answers "spawn-ok" through TestStdioPATHSpawnHelper. Byte-copy
	// preserves the host signature, and the exec bit is set explicitly for
	// Unix (WriteFile alone would leave 0666 under a umask).
	self, err := os.ReadFile(os.Args[0])
	if err != nil {
		t.Fatalf("read test binary %s: %v", os.Args[0], err)
	}
	if err := os.WriteFile(probePath, self, 0o755); err != nil {
		t.Fatalf("copy test binary to %s: %v", probePath, err)
	}

	cfg := &BuilderConfig{MCP: BuilderMCPConfig{
		PathExtensions: []string{dir},
		Servers:        map[string]BuilderMCPServer{"probe": {Transport: "stdio", Command: bare}},
	}}
	entry := configToGatewayConfig(cfg).Servers["probe"]
	if entry.Command == bare {
		t.Fatalf("command %q was not resolved through the extensions — the spawn below cannot work", bare)
	}

	childEnv := []string{"C0WRK_STDIO_PROBE=1", "PATH=" + entry.Env["PATH"]}
	// A bounded watchdog for both spawns below: a wedged helper must fail
	// the test, not hang it.
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	// The diagnosis, pinned: the extension directory IS in cmd.Env, yet the
	// bare command does not resolve — LookPath searches the parent's PATH,
	// which points at the empty directory.
	diag := exec.CommandContext(ctx, bare, "-test.run=TestStdioPATHSpawnHelper", "--")
	diag.Env = childEnv
	if _, diagErr := diag.Output(); !errors.Is(diagErr, exec.ErrNotFound) {
		t.Fatalf("bare command resolved from cmd.Env alone (err = %v) — exec must search the parent's PATH", diagErr)
	}

	// The fix, pinned: the rewritten absolute command spawns with the
	// composed environment — the essence of fl1nt's stdio command factory
	// (exec.CommandContext + cmd.Env) — even though the directory is on
	// neither the app's nor the test's PATH.
	cmd := exec.CommandContext(ctx, entry.Command, "-test.run=TestStdioPATHSpawnHelper", "--")
	cmd.Env = childEnv
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("spawn of the resolved command %q failed: %v", entry.Command, err)
	}
	if !strings.Contains(string(out), "spawn-ok") {
		t.Fatalf("probe output = %q, want the spawn-ok marker", out)
	}
}

// newFailingGateway returns a non-nil *mcp.Gateway backed by a stdio server
// whose command does not exist. StartGateway returns the gateway even when the
// underlying server fails to connect, so the returned gateway is usable for
// testing field writes (e.g. SetDefaultWorkDir) without performing any real I/O.
func newFailingGateway(t *testing.T) *mcp.Gateway {
	t.Helper()
	registry := tools.NewToolRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	gw, err := mcp.StartGateway(ctx, mcp.GatewayConfig{
		Servers: map[string]mcp.ServerEntry{
			"failing": {Transport: "stdio", Command: "/nonexistent/binary/that/does/not/exist"},
		},
	}, registry.ToolRegistry, func(s string) string { return s }, nil)
	if err != nil {
		t.Fatalf("StartGateway returned unexpected error: %v", err)
	}
	if gw == nil {
		t.Fatal("expected non-nil gateway even when server fails to start")
	}
	t.Cleanup(func() {
		if err := gw.Stop(); err != nil {
			t.Logf("gateway stop error (ignored): %v", err)
		}
	})
	return gw
}

// gatewayDefaultWorkDir reads the unexported defaultWorkDir field of an
// *mcp.Gateway via reflection. The field is private to the mcp package, so the
// core test package cannot access it directly; reflection lets us assert that
// the record-and-apply path propagated the work directory into the gateway.
func gatewayDefaultWorkDir(t *testing.T, gw *mcp.Gateway) string {
	t.Helper()
	v := reflect.ValueOf(gw).Elem()
	field := v.FieldByName("defaultWorkDir")
	if !field.IsValid() {
		t.Fatal("reflect: defaultWorkDir field not found on mcp.Gateway")
	}
	return field.String()
}

// TestSetMCPWorkDir_DoesNotBlock proves that SetMCPWorkDir returns immediately
// even when the MCP startup goroutine has not finished (mcpDone is still open)
// and no gateway has been assigned yet. The previous implementation called
// waitMCPReady, which would block up to 30s behind MCP server discovery.
func TestSetMCPWorkDir_DoesNotBlock(t *testing.T) {
	b := &OrchestratorBuilder{
		mcpDone: make(chan struct{}), // open — startup "in flight"
		// gateway == nil
	}

	done := make(chan struct{})
	start := time.Now()
	go func() {
		b.SetMCPWorkDir("/some/workdir")
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("SetMCPWorkDir blocked for >2s with open mcpDone and nil gateway")
	}
	if elapsed := time.Since(start); elapsed > 200*time.Millisecond {
		t.Errorf("SetMCPWorkDir took %v; expected to be near-instant (non-blocking)", elapsed)
	}

	b.mu.RLock()
	recorded := b.mcpWorkDir
	b.mu.RUnlock()
	if recorded != "/some/workdir" {
		t.Errorf("b.mcpWorkDir = %q, want %q", recorded, "/some/workdir")
	}
}

// TestSetMCPWorkDir_AppliesWhenGatewayPresent verifies that when the gateway is
// already assigned, SetMCPWorkDir applies the directory immediately to the
// gateway (not just records it for later).
func TestSetMCPWorkDir_AppliesWhenGatewayPresent(t *testing.T) {
	gw := newFailingGateway(t)

	b := &OrchestratorBuilder{
		mcpDone: make(chan struct{}),
		gateway: gw,
	}

	b.SetMCPWorkDir("/applied/workdir")

	if got := gatewayDefaultWorkDir(t, gw); got != "/applied/workdir" {
		t.Errorf("gateway defaultWorkDir = %q, want %q", got, "/applied/workdir")
	}

	// The recorded value must also be persisted.
	b.mu.RLock()
	recorded := b.mcpWorkDir
	b.mu.RUnlock()
	if recorded != "/applied/workdir" {
		t.Errorf("b.mcpWorkDir = %q, want %q", recorded, "/applied/workdir")
	}
}

// TestSetMCPWorkDir_RecordedBeforeGateway verifies the deferred-apply path: a
// SetMCPWorkDir call that arrives before the gateway exists records the value,
// and when runMCPInit later assigns the gateway it applies the recorded value.
func TestSetMCPWorkDir_RecordedBeforeGateway(t *testing.T) {
	b := &OrchestratorBuilder{
		mcpDone: make(chan struct{}), // open — gateway not yet assigned
	}

	// Recorded, but gateway == nil so it is NOT applied yet.
	b.SetMCPWorkDir("/deferred/workdir")

	// Sanity: recorded but no gateway to apply to.
	b.mu.RLock()
	recorded := b.mcpWorkDir
	b.mu.RUnlock()
	if recorded != "/deferred/workdir" {
		t.Fatalf("b.mcpWorkDir = %q, want %q before gateway assignment", recorded, "/deferred/workdir")
	}

	// Simulate runMCPInit finishing: create a real gateway and apply the
	// recorded work dir under b.mu, exactly as runMCPInit does.
	gw := newFailingGateway(t)

	b.mu.Lock()
	b.gateway = gw
	if gw != nil && b.mcpWorkDir != "" {
		gw.SetDefaultWorkDir(b.mcpWorkDir)
	}
	b.mu.Unlock()

	if got := gatewayDefaultWorkDir(t, gw); got != "/deferred/workdir" {
		t.Errorf("gateway defaultWorkDir = %q, want %q (deferred apply)", got, "/deferred/workdir")
	}
}

// TestMCPStartupDone verifies the non-blocking startup-completion signal.
func TestMCPStartupDone(t *testing.T) {
	// Open mcpDone → startup still in flight → false.
	b := &OrchestratorBuilder{mcpDone: make(chan struct{})}
	if b.MCPStartupDone() {
		t.Error("MCPStartupDone() = true, want false when mcpDone is open")
	}

	// Closed mcpDone → startup finished → true.
	close(b.mcpDone)
	if !b.MCPStartupDone() {
		t.Error("MCPStartupDone() = false, want true when mcpDone is closed")
	}
}

// TestWaitMCPStartup verifies the blocking counterpart: it returns nil once
// mcpDone is closed, and ctx.Err() when the context expires first.
func TestWaitMCPStartup(t *testing.T) {
	// 1. Already-closed mcpDone → returns immediately with nil.
	b := &OrchestratorBuilder{mcpDone: make(chan struct{})}
	close(b.mcpDone)
	if err := b.WaitMCPStartup(context.Background()); err != nil {
		t.Errorf("WaitMCPStartup = %v, want nil when mcpDone is already closed", err)
	}

	// 2. Open mcpDone + expiring context → ctx.Err().
	b2 := &OrchestratorBuilder{mcpDone: make(chan struct{})}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := b2.WaitMCPStartup(ctx); err == nil {
		t.Error("WaitMCPStartup = nil, want ctx.Err() when context expires before mcpDone closes")
	}

	// 3. Open mcpDone that closes mid-wait → unblocks with nil.
	b3 := &OrchestratorBuilder{mcpDone: make(chan struct{})}
	go func() {
		time.Sleep(20 * time.Millisecond)
		close(b3.mcpDone)
	}()
	if err := b3.WaitMCPStartup(context.Background()); err != nil {
		t.Errorf("WaitMCPStartup = %v, want nil when mcpDone closes mid-wait", err)
	}
}

// TestMCPGatewayNoWait verifies the three non-blocking return cases of
// MCPGatewayNoWait: nil while startup is in flight, nil when startup finished
// but no gateway was assigned, and the assigned gateway otherwise.
func TestMCPGatewayNoWait(t *testing.T) {
	// 1. mcpDone open → nil (startup in flight, do not block).
	b := &OrchestratorBuilder{mcpDone: make(chan struct{})}
	if gw := b.MCPGatewayNoWait(); gw != nil {
		t.Error("MCPGatewayNoWait() = non-nil, want nil while mcpDone is open")
	}

	// 2. mcpDone closed, gateway == nil → nil (started but no gateway / failed).
	close(b.mcpDone)
	if gw := b.MCPGatewayNoWait(); gw != nil {
		t.Error("MCPGatewayNoWait() = non-nil, want nil when gateway is nil and mcpDone is closed")
	}

	// 3. mcpDone closed, gateway assigned → that gateway.
	gw := newFailingGateway(t)
	b.mu.Lock()
	b.gateway = gw
	b.mu.Unlock()
	if got := b.MCPGatewayNoWait(); got != gw {
		t.Error("MCPGatewayNoWait() did not return the assigned gateway")
	}
}

// --- b.mu must not be held across MCP gateway network work ---

// hangingMCPServer returns an HTTPS-free test server that blocks every request
// until release is closed, plus a channel closed when the first request lands
// and a counter of requests received. It stands in for an MCP endpoint that
// went unreachable (the real-world case: a server that failed to connect while
// a proxy was on is retried on the next Reconfigure, silently and with no
// deadline of its own).
func hangingMCPServer(t *testing.T) (url string, entered <-chan struct{}, hits *atomic.Int32, release func()) {
	t.Helper()
	enteredCh := make(chan struct{})
	releaseCh := make(chan struct{})
	hits = &atomic.Int32{}
	var once sync.Once

	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		once.Do(func() { close(enteredCh) })
		select {
		case <-releaseCh:
		case <-r.Context().Done():
		}
		// Abort the connection rather than answering: the client must fail
		// fast once released, not sit waiting for a valid MCP handshake that
		// this stub cannot produce.
		panic(http.ErrAbortHandler)
	}))
	t.Cleanup(srv.Close)

	// Idempotent, so a test can release on a failure path and again at the
	// end. Callers MUST also `defer release()` in the test body: t.Cleanup
	// callbacks run LIFO, so a gateway registered after this helper would have
	// its Stop() run first — and Stop blocks on the gateway mutex that the
	// parked Reconfigure still holds. A body-level defer runs ahead of every
	// cleanup, including on the t.Fatal path (Goexit runs defers first).
	release = sync.OnceFunc(func() { close(releaseCh) })
	t.Cleanup(release)
	return srv.URL, enteredCh, hits, release
}

func hangingServerConfig(url string) *BuilderConfig {
	return &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"hang": {Transport: "http", URL: url},
			},
		},
		ExpandEnvVars: func(s string) string { return s },
	}
}

// closedChan returns an already-closed channel, standing in for "MCP startup
// finished" (mcpDone).
func closedChan() chan struct{} {
	ch := make(chan struct{})
	close(ch)
	return ch
}

// TestReconfigureMCP_DoesNotHoldBuilderLockDuringGatewayWork is the regression
// test for the settings-dialog freeze: ReconfigureMCP used to hold b.mu
// (WRITE) across gateway.Reconfigure, which connects to every changed and
// every previously-failed server. b.mu sits on the GetConfig path
// (configMu.RLock → b.mu.RLock via ModelRegistry), so an unreachable MCP
// endpoint froze the whole settings dialog for as long as the connect took —
// observed at 169 seconds in the field.
func TestReconfigureMCP_DoesNotHoldBuilderLockDuringGatewayWork(t *testing.T) {
	url, entered, _, release := hangingMCPServer(t)
	defer release()

	b := &OrchestratorBuilder{
		registry: tools.NewToolRegistry(),
		gateway:  newFailingGateway(t),
		mcpDone:  closedChan(),
	}

	reconfigureDone := make(chan struct{})
	go func() {
		defer close(reconfigureDone)
		_ = b.ReconfigureMCP(context.Background(), hangingServerConfig(url))
	}()

	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("the gateway reconfigure never reached the MCP endpoint")
	}

	// The reconfigure is now parked inside the network call. A config reader
	// must not be convoyed behind it: ModelRegistry is exactly what GetConfig
	// calls while holding configMu.RLock.
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_ = b.ModelRegistry()
	}()
	select {
	case <-readerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("ModelRegistry blocked while the MCP gateway was reconfiguring — b.mu is held across the network call")
	}

	// A writer must get in too: a queued writer is what stops every
	// subsequent reader under Go's RWMutex, so this is the stricter check.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		b.mu.Lock()
		b.mcpWorkDir = "/tmp/probe"
		b.mu.Unlock()
	}()
	select {
	case <-writerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("a builder writer blocked while the MCP gateway was reconfiguring")
	}

	release()
	select {
	case <-reconfigureDone:
	case <-time.After(20 * time.Second):
		t.Fatal("ReconfigureMCP did not return after the endpoint was released")
	}
}

// The start path (no gateway yet, i.e. startup failed earlier) also dials, so
// it must not hold b.mu either.
func TestReconfigureMCP_StartPathDoesNotHoldBuilderLock(t *testing.T) {
	url, entered, _, release := hangingMCPServer(t)
	defer release()

	b := &OrchestratorBuilder{
		registry: tools.NewToolRegistry(),
		mcpDone:  closedChan(), // gateway == nil: startup failed earlier
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = b.ReconfigureMCP(context.Background(), hangingServerConfig(url))
	}()

	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		t.Fatal("StartGateway never reached the MCP endpoint")
	}

	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		_ = b.ModelRegistry()
	}()
	select {
	case <-readerDone:
	case <-time.After(3 * time.Second):
		t.Fatal("ModelRegistry blocked while StartGateway was dialing — b.mu is held across the network call")
	}

	release()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatal("ReconfigureMCP did not return")
	}
}

// gatewayInitMu serializes the start path so two concurrent callers cannot
// each dial a gateway of their own and leave one orphaned (an orphan keeps its
// stdio subprocesses running). While the first caller is parked inside
// StartGateway, the second must not have reached the endpoint at all.
func TestReconfigureMCP_ConcurrentStartsSerialized(t *testing.T) {
	url, entered, hits, release := hangingMCPServer(t)
	defer release()

	b := &OrchestratorBuilder{
		registry: tools.NewToolRegistry(),
		mcpDone:  closedChan(),
	}

	var wg sync.WaitGroup
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = b.ReconfigureMCP(context.Background(), hangingServerConfig(url))
		}()
	}

	select {
	case <-entered:
	case <-time.After(15 * time.Second):
		release()
		wg.Wait()
		t.Fatal("no caller reached the MCP endpoint")
	}
	// Give the second caller a chance to (incorrectly) dial in parallel.
	time.Sleep(500 * time.Millisecond)
	if got := hits.Load(); got != 1 {
		release()
		wg.Wait()
		t.Fatalf("endpoint received %d requests while the first start was in flight, want 1 (the start path must be serialized)", got)
	}

	release()
	wg.Wait()

	b.mu.RLock()
	gw := b.gateway
	b.mu.RUnlock()
	if gw == nil {
		t.Error("no gateway was published after the start path completed")
	}
}

// TestStressReconfigureMCPProxyClient supplements the default controlled HTTP
// lock-release regressions. Interleavings remain probabilistic: run with -race.
// Finite reader/writer rounds and joins prove actual work, not scheduler dwell.
func TestStressReconfigureMCPProxyClient(t *testing.T) {
	b := &OrchestratorBuilder{
		registry: tools.NewToolRegistry(),
		gateway:  newFailingGateway(t),
		mcpDone:  closedChan(),
	}
	const rounds = 1000
	start := make(chan struct{})
	var reads, writes atomic.Int32
	var wg sync.WaitGroup
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		for range rounds {
			b.mu.Lock()
			b.proxyClient = &http.Client{}
			b.mu.Unlock()
			b.mu.Lock()
			b.proxyClient = nil
			b.mu.Unlock()
			writes.Add(1)
		}
	}()
	go func() {
		defer wg.Done()
		<-start
		for range rounds {
			if err := b.ReconfigureMCP(context.Background(), &BuilderConfig{}); err != nil {
				t.Errorf("ReconfigureMCP(empty) = %v, want nil", err)
				return
			}
			reads.Add(1)
		}
	}()
	close(start)
	wg.Wait() // finite loops, before gateway cleanup and assertions
	if got := reads.Load(); got != rounds {
		t.Errorf("ReconfigureMCP completions = %d, want %d", got, rounds)
	}
	if got := writes.Load(); got != rounds {
		t.Errorf("ProxyClient writer rounds = %d, want %d", got, rounds)
	}
}

// recordCapture is a slog handler that records every record for assertions on
// the shutdown-path diagnostics (severity, message, call count).
type recordCapture struct {
	mu      sync.Mutex
	records []slog.Record
}

func (c *recordCapture) Handle(_ context.Context, r slog.Record) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.records = append(c.records, r)
	return nil
}

func (c *recordCapture) Enabled(context.Context, slog.Level) bool { return true }

func (c *recordCapture) WithAttrs(attrs []slog.Attr) slog.Handler { return c }

func (c *recordCapture) WithGroup(name string) slog.Handler { return c }

func (c *recordCapture) snapshot() []slog.Record {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]slog.Record(nil), c.records...)
}

// nonNilTestGateway returns a real *mcp.Gateway with one unconnectable stdio
// server: StartGateway reports the connection failure as non-fatal and still
// returns the gateway, so tests get a concrete gateway whose Stop is cheap.
func nonNilTestGateway(t *testing.T) *mcp.Gateway {
	t.Helper()
	gw, err := mcp.StartGateway(context.Background(), mcp.GatewayConfig{
		Servers: map[string]mcp.ServerEntry{
			"bogus": {Transport: "stdio", Command: "/nonexistent/c0wrk-test-command"},
		},
	}, sdktools.NewToolRegistry(), func(s string) string { return s }, nil)
	if err != nil {
		t.Fatalf("StartGateway (expected a non-fatal failure with a non-nil gateway): %v", err)
	}
	if gw == nil {
		t.Fatal("StartGateway returned nil gateway")
	}
	return gw
}

// TestStopGateway_DoesNotWaitOutInFlightStartup pins the shutdown contract
// behind the observed multi-second quit freeze: a quit arriving while MCP
// startup is still building the gateway must not wait out the multi-second
// server-spawn sequence on the app-shutdown thread. Past the grace,
// StopGateway flags the startup goroutine (mcpStopping) and returns
// immediately; the startup goroutine owns stopping what it built
// (publishMCPGateway).
//
// mcpDone is deliberately never closed: the discarded builder has no
// goroutine, so nothing leaks and no join is needed.
func TestStopGateway_DoesNotWaitOutInFlightStartup(t *testing.T) {
	capture := &recordCapture{}
	b := &OrchestratorBuilder{initDone: make(chan struct{}), mcpDone: make(chan struct{}), logger: slog.New(capture)}

	start := time.Now()
	err := b.StopGateway()
	elapsed := time.Since(start)

	if err != nil {
		t.Fatalf("StopGateway during in-flight startup: %v", err)
	}
	if elapsed >= mcpStopStartupGrace+2*time.Second {
		t.Errorf("StopGateway waited %v; want about the %v grace, not the full startup", elapsed, mcpStopStartupGrace)
	}

	b.mu.RLock()
	stopping := b.mcpStopping
	published := b.gateway
	b.mu.RUnlock()
	if !stopping {
		t.Error("StopGateway must set mcpStopping when startup is still in flight")
	}
	if published != nil {
		t.Error("no gateway must be published while startup is still in flight")
	}

	// The early return is diagnostic-bearing behavior: intercept the record at
	// its source and assert severity, payload and call count.
	records := capture.snapshot()
	if len(records) != 1 {
		t.Fatalf("expected exactly one log record for the early return, got %d", len(records))
	}
	if records[0].Level != slog.LevelInfo {
		t.Errorf("log level = %v, want INFO", records[0].Level)
	}
	if want := "MCP gateway startup still in flight during shutdown; startup goroutine owns stopping the not-yet-published gateway"; records[0].Message != want {
		t.Errorf("log message = %q, want %q", records[0].Message, want)
	}
}

// TestStopGateway_AbortsInFlightStartupAndJoins pins finding 3: StopGateway
// cancels an in-flight MCP startup so the goroutine that owns the
// not-yet-published gateway stops it and closes mcpDone promptly, and the join
// returns well inside the grace rather than waiting out the full startup. No
// gateway is published and no child is left running.
func TestStopGateway_AbortsInFlightStartupAndJoins(t *testing.T) {
	b := &OrchestratorBuilder{initDone: make(chan struct{}), mcpDone: make(chan struct{})}
	initCtx, cancel := context.WithCancel(context.Background())
	b.mcpInitCtx, b.mcpInitCancel = initCtx, cancel

	// Fake the startup goroutine: it blocks until the builder's init context is
	// cancelled (as mcp.StartGateway's connect does on shutdown), then stops
	// the gateway it built through publishMCPGateway and closes mcpDone.
	gw := nonNilTestGateway(t)
	go func() {
		<-initCtx.Done()
		b.publishMCPGateway(gw, initCtx.Err())
		close(b.mcpDone)
	}()

	start := time.Now()
	if err := b.StopGateway(); err != nil {
		t.Fatalf("StopGateway: %v", err)
	}
	if elapsed := time.Since(start); elapsed > mcpStopStartupGrace+time.Second {
		t.Fatalf("StopGateway took %v; cancelling the startup should make the join prompt", elapsed)
	}

	b.mu.RLock()
	published := b.gateway
	stopping := b.mcpStopping
	b.mu.RUnlock()
	if published != nil {
		t.Error("a gateway must not be published once shutdown began during startup")
	}
	if !stopping {
		t.Error("StopGateway must flag mcpStopping")
	}
}

// TestPublishMCPGateway_SuppressedWhenStopping verifies the ownership handoff:
// a gateway whose build finished after StopGateway gave up waiting is stopped
// by the startup goroutine and NOT published — the shutdown decision wins even
// though the build itself succeeded.
func TestPublishMCPGateway_SuppressedWhenStopping(t *testing.T) {
	b := &OrchestratorBuilder{initDone: make(chan struct{}), mcpDone: make(chan struct{})}
	b.mu.Lock()
	b.mcpStopping = true
	b.mu.Unlock()

	gw := nonNilTestGateway(t)
	b.publishMCPGateway(gw, nil)

	b.mu.RLock()
	published := b.gateway
	b.mu.RUnlock()
	if published != nil {
		t.Fatal("gateway must not be published after StopGateway gave up on startup")
	}
	// The publisher stopped the fresh gateway: a second Stop is a cheap no-op
	// over the already-cleared maps.
	if err := gw.Stop(); err != nil {
		t.Fatalf("second stop of a gateway the publisher already stopped: %v", err)
	}
}

// TestStopGateway_StopsCompletedGateway keeps the non-degenerate path honest:
// when startup already finished, StopGateway stops the published gateway
// normally and returns promptly.
func TestStopGateway_StopsCompletedGateway(t *testing.T) {
	b := &OrchestratorBuilder{initDone: make(chan struct{}), mcpDone: make(chan struct{})}
	close(b.mcpDone)
	gw := nonNilTestGateway(t)
	b.mu.Lock()
	b.gateway = gw
	b.mu.Unlock()

	start := time.Now()
	if err := b.StopGateway(); err != nil {
		t.Fatalf("StopGateway of a completed gateway: %v", err)
	}
	if elapsed := time.Since(start); elapsed >= mcpStopStartupGrace+2*time.Second {
		t.Errorf("StopGateway took %v for an already-finished startup", elapsed)
	}

	// StopGateway always flags shutdown so nothing is published or
	// reconfigured afterwards — regardless of whether startup was still in
	// flight when it was called.
	b.mu.RLock()
	stopping := b.mcpStopping
	b.mu.RUnlock()
	if !stopping {
		t.Error("StopGateway must flag mcpStopping so no gateway is published or reconfigured after the stop decision")
	}
}

// TestReconfigureMCP_RejectedWhenStopping pins the guard that keeps a
// reconfigure from rebuilding a gateway after the shutdown path already
// declined to wait for the previous build.
func TestReconfigureMCP_RejectedWhenStopping(t *testing.T) {
	b := &OrchestratorBuilder{initDone: make(chan struct{}), mcpDone: make(chan struct{})}
	b.mu.Lock()
	b.mcpStopping = true
	b.mu.Unlock()

	err := b.ReconfigureMCP(context.Background(), &BuilderConfig{})
	if err == nil {
		t.Fatal("ReconfigureMCP must be rejected while the builder is shutting down")
	}
}
