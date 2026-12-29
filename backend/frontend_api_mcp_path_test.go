package backend

import (
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// --- GetMCPPathExtensions ---

// TestGetMCPPathExtensions pins the read surface: the wire shape is always
// an array (never nil) — on a nil config, an empty list and a populated
// list alike — and the returned slice is a copy, so a caller cannot mutate
// the stored config through it.
func TestGetMCPPathExtensions(t *testing.T) {
	f, _, _ := newTestAPI(t)

	if got := f.GetMCPPathExtensions(); got == nil || len(got) != 0 {
		t.Errorf("empty config: GetMCPPathExtensions() = %#v, want an empty non-nil slice", got)
	}

	want := []string{"/opt/nvm/bin", "/usr/local/bin"}
	f.config.MCP.PathExtensions = []string{"/opt/nvm/bin", "/usr/local/bin"}
	got := f.GetMCPPathExtensions()
	if len(got) != len(want) || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("GetMCPPathExtensions() = %q, want %q", got, want)
	}
	got[0] = "/mutated"
	if f.config.MCP.PathExtensions[0] != "/opt/nvm/bin" {
		t.Error("GetMCPPathExtensions() aliased the stored slice — mutating the result changed the config")
	}

	f.config = nil
	if got := f.GetMCPPathExtensions(); got == nil || len(got) != 0 {
		t.Errorf("nil config: GetMCPPathExtensions() = %#v, want an empty non-nil slice", got)
	}
}

// --- UpdateMCPPathExtensions ---

// yamlMCPPathExtensions reads the persisted config file and returns the
// raw mcp.path_extensions list (nil when the key is absent), for key-level
// assertions on what reached disk.
func yamlMCPPathExtensions(t *testing.T, path string) []string {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read persisted config: %v", err)
	}
	var doc struct {
		MCP struct {
			PathExtensions []string `yaml:"path_extensions"`
		} `yaml:"mcp"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse persisted config: %v", err)
	}
	return doc.MCP.PathExtensions
}

// TestUpdateMCPPathExtensions_PersistsAndReconfigures pins the happy path:
// a valid list is stored, written to disk under mcp.path_extensions, and
// pushed to the gateway exactly once — with a bounded context, since the
// reconfigure reconnects every stdio server and has no deadline of its own.
func TestUpdateMCPPathExtensions_PersistsAndReconfigures(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	paths := []string{"~/.nvm/versions/node/v20/bin", "/opt/tools/bin"}

	if err := f.UpdateMCPPathExtensions(paths); err != nil {
		t.Fatalf("UpdateMCPPathExtensions: %v", err)
	}
	if mock.reconfigureMCPCalls != 1 {
		t.Errorf("ReconfigureMCP called %d times, want 1 (a PATH change is topology: stdio servers must reconnect)", mock.reconfigureMCPCalls)
	}
	stored := f.config.MCP.PathExtensions
	if len(stored) != 2 || stored[0] != paths[0] || stored[1] != paths[1] {
		t.Errorf("stored PathExtensions = %q, want %q (verbatim; tilde resolution is the adapter's job)", stored, paths)
	}
	// The stored config keeps the operator's spelling — `~` is resolved at
	// builder time, never rewritten into the YAML.
	if got := yamlMCPPathExtensions(t, cfgPath); len(got) != 2 || got[0] != paths[0] || got[1] != paths[1] {
		t.Errorf("persisted mcp.path_extensions = %q, want %q", got, paths)
	}

	ctx := mock.ReconfigureMCPCtx()
	if ctx == nil {
		t.Fatal("ReconfigureMCP received no context")
	}
	if _, ok := ctx.Deadline(); !ok {
		t.Fatal("ReconfigureMCP received a context with no deadline — one unreachable MCP endpoint can stall the update indefinitely")
	}
	// The getter serves what was stored.
	if got := f.GetMCPPathExtensions(); len(got) != 2 || got[0] != paths[0] {
		t.Errorf("GetMCPPathExtensions() = %q after update, want the stored list", got)
	}
}

// TestUpdateMCPPathExtensions_ReadersNotBlockedDuringReconfigure mirrors
// TestUpdateMCPServers_ReadersNotBlockedDuringReconfigure: the propagation
// phase runs OUTSIDE configMu, so a reader observes the applied mutation
// promptly and a queued writer gets in — never a lock convoy behind an
// unreachable endpoint.
func TestUpdateMCPPathExtensions_ReadersNotBlockedDuringReconfigure(t *testing.T) {
	f, mock, _ := newTestAPI(t)

	reconfigureStarted := make(chan struct{})
	release := make(chan struct{})
	mock.reconfigureMCPHook = func() {
		select {
		case <-reconfigureStarted:
		default:
			close(reconfigureStarted)
		}
		<-release // hold the propagation phase open
	}

	updateDone := make(chan error, 1)
	go func() {
		updateDone <- f.UpdateMCPPathExtensions([]string{"/opt/nvm/bin"})
	}()

	select {
	case <-reconfigureStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("MCP reconfigure phase never started")
	}

	readerDone := make(chan []string, 1)
	go func() { readerDone <- f.GetMCPPathExtensions() }()
	select {
	case got := <-readerDone:
		if len(got) != 1 || got[0] != "/opt/nvm/bin" {
			t.Errorf("GetMCPPathExtensions did not observe the applied mutation: %q", got)
		}
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("GetMCPPathExtensions blocked while UpdateMCPPathExtensions was in its reconfigure phase — configMu lock convoy present")
	}

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		f.configMu.Lock()
		f.configLoadErrors = nil
		f.configMu.Unlock()
	}()
	select {
	case <-writerDone:
	case <-time.After(3 * time.Second):
		close(release)
		t.Fatal("a config writer blocked while UpdateMCPPathExtensions was in its reconfigure phase")
	}

	close(release)
	select {
	case err := <-updateDone:
		if err != nil {
			t.Fatalf("UpdateMCPPathExtensions: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("UpdateMCPPathExtensions did not return after the hook was released")
	}
}

// TestUpdateMCPPathExtensions_InvalidRejected pins the fail-closed gate:
// anything the load path would have to heal is refused up front, the stored
// config is untouched, nothing reaches disk, and the gateway is never
// reconfigured.
func TestUpdateMCPPathExtensions_InvalidRejected(t *testing.T) {
	sep := string(os.PathListSeparator)
	cases := []struct {
		name  string
		paths []string
		want  string
	}{
		{"empty entry", []string{"/opt/bin", ""}, "mcp.path_extensions[1] is empty"},
		{"separator inside an entry", []string{"/opt/bin" + sep + "/usr/bin"}, "not a single directory"},
		{"surrounding whitespace", []string{" /opt/bin "}, "surrounding whitespace"},
		{"duplicate", []string{"/opt/bin", "/opt/bin"}, "duplicates"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, mock, cfgPath := newTestAPI(t)
			f.config.MCP.PathExtensions = []string{"/keep"}

			err := f.UpdateMCPPathExtensions(tc.paths)
			if err == nil {
				t.Fatal("expected a validation error")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error = %q, want it to mention %q", err.Error(), tc.want)
			}
			if got := f.config.MCP.PathExtensions; len(got) != 1 || got[0] != "/keep" {
				t.Errorf("stored PathExtensions = %q after a rejected update, want the previous list untouched", got)
			}
			if mock.reconfigureMCPCalls != 0 {
				t.Errorf("ReconfigureMCP called %d times on invalid input, want 0", mock.reconfigureMCPCalls)
			}
			if _, statErr := os.Stat(cfgPath); !errors.Is(statErr, os.ErrNotExist) {
				t.Errorf("a rejected update must not write the config file (stat error = %v, want not-exist)", statErr)
			}
		})
	}
}

// TestUpdateMCPPathExtensions_DeepCopy pins that the stored list never
// aliases the caller's slice.
func TestUpdateMCPPathExtensions_DeepCopy(t *testing.T) {
	f, _, _ := newTestAPI(t)
	paths := []string{"/opt/bin", "/usr/local/bin"}

	if err := f.UpdateMCPPathExtensions(paths); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	paths[0] = "/MUTATED"
	if got := f.config.MCP.PathExtensions[0]; got != "/opt/bin" {
		t.Errorf("stored PathExtensions[0] = %q after mutating the caller's slice — deep copy missing", got)
	}
}

// TestUpdateMCPPathExtensions_EmptyClears pins the clearing semantics: an
// empty payload removes the setting — stored as nil (the load normalizer's
// shape), absent from the YAML, and still pushed to the gateway so the
// servers reconnect with their original PATH.
func TestUpdateMCPPathExtensions_EmptyClears(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	f.config.MCP.PathExtensions = []string{"/opt/bin"}

	if err := f.UpdateMCPPathExtensions(nil); err != nil {
		t.Fatalf("UpdateMCPPathExtensions(nil): %v", err)
	}
	if f.config.MCP.PathExtensions != nil {
		t.Errorf("stored PathExtensions = %q, want nil after clearing", f.config.MCP.PathExtensions)
	}
	if got := yamlMCPPathExtensions(t, cfgPath); got != nil {
		t.Errorf("persisted mcp.path_extensions = %q, want the key absent (omitempty)", got)
	}
	if mock.reconfigureMCPCalls != 1 {
		t.Errorf("ReconfigureMCP called %d times, want 1 (servers must drop the extension from their PATH)", mock.reconfigureMCPCalls)
	}
	if got := f.GetMCPPathExtensions(); got == nil || len(got) != 0 {
		t.Errorf("GetMCPPathExtensions() = %#v after clearing, want an empty non-nil slice", got)
	}
}

// TestUpdateMCPPathExtensions_ReconfigureErrorSurfaced pins that a failed
// propagation is reported to the caller — after the edit was persisted, the
// same ordering as UpdateMCPServers (the config is the durable truth; the
// gateway catches up at the next reconfigure or restart).
func TestUpdateMCPPathExtensions_ReconfigureErrorSurfaced(t *testing.T) {
	f, mock, cfgPath := newTestAPI(t)
	mock.reconfigureMCPErr = errors.New("dial boom")

	err := f.UpdateMCPPathExtensions([]string{"/opt/bin"})
	if err == nil {
		t.Fatal("expected the reconfigure failure to surface")
	}
	if !strings.Contains(err.Error(), "failed to reconfigure MCP gateway") || !strings.Contains(err.Error(), "dial boom") {
		t.Errorf("error = %q, want the wrapped reconfigure failure", err.Error())
	}
	if got := yamlMCPPathExtensions(t, cfgPath); len(got) != 1 || got[0] != "/opt/bin" {
		t.Errorf("persisted mcp.path_extensions = %q, want the edit persisted despite the reconfigure failure", got)
	}
}

// TestUpdateMCPPathExtensions_NilConfig pins the uninitialized-config guard.
func TestUpdateMCPPathExtensions_NilConfig(t *testing.T) {
	f, mock, _ := newTestAPI(t)
	f.config = nil

	err := f.UpdateMCPPathExtensions([]string{"/opt/bin"})
	if err == nil || !strings.Contains(err.Error(), "config not initialized") {
		t.Fatalf("error = %v, want %q", err, "config not initialized")
	}
	if mock.reconfigureMCPCalls != 0 {
		t.Errorf("ReconfigureMCP called %d times without a config, want 0", mock.reconfigureMCPCalls)
	}
}

// TestUpdateMCPPathExtensions_RelativeAndVarEntriesAccepted pins that the
// gate is shape-only: `~`-prefixed and `${VAR}`-prefixed entries are legal
// (resolved later), and a relative entry is not this gate's business.
func TestUpdateMCPPathExtensions_RelativeAndVarEntriesAccepted(t *testing.T) {
	f, _, _ := newTestAPI(t)
	paths := []string{"~/.nvm/versions/node/v20/bin", "${NVM_DIR}/bin", "relative/bin"}

	if err := f.UpdateMCPPathExtensions(paths); err != nil {
		t.Fatalf("UpdateMCPPathExtensions(%q): unexpected error %v", paths, err)
	}
	stored := f.config.MCP.PathExtensions
	if len(stored) != len(paths) {
		t.Fatalf("stored %d entries, want %d", len(stored), len(paths))
	}
	for i := range paths {
		if stored[i] != paths[i] {
			t.Errorf("stored[%d] = %q, want %q", i, stored[i], paths[i])
		}
	}
}
