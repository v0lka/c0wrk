package core

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/fl1nt/tools/mcp"
)

// TestConfigToGatewayConfig_Tasks pins the mcp.tasks wiring: the master
// switch and the overall task budget are GLOBAL knobs projected onto EVERY
// server entry (c0wrk exposes no per-server task override — one switch, one
// budget; fl1nt's configChanged diffs both, so an effective flip is
// reconnect-worthy). An unset budget stays zero at this layer (the pure
// data conversion projects verbatim; the backend adapter resolves the
// default before a production BuilderConfig is built, so fl1nt's zero
// fallback answers only a hand-built config), like the elicitation budget.
func TestConfigToGatewayConfig_Tasks(t *testing.T) {
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"http-srv": {Transport: "http", URL: "https://example.com/mcp"},
				"stdio-srv": {
					Transport: "stdio",
					Command:   "cmd",
					// A single-context-disabled server stays in the gateway
					// config and must receive the task wiring like any
					// other entry (the dial rule skips only
					// both-contexts-disabled servers).
					ChatMode: "disabled",
					CodeMode: "auto",
				},
			},
			Tasks: BuilderTasksConfig{Enabled: true, Timeout: 45 * time.Minute},
		},
	}

	gw := configToGatewayConfig(cfg)
	if len(gw.Servers) != 2 {
		t.Fatalf("gateway servers = %v, want both entries", gw.Servers)
	}
	for name, entry := range gw.Servers {
		if !entry.TasksEnabled {
			t.Errorf("ServerEntry[%s].TasksEnabled = false, want true (mcp.tasks.enabled)", name)
		}
		if entry.TaskTimeout != 45*time.Minute {
			t.Errorf("ServerEntry[%s].TaskTimeout = %v, want 45m", name, entry.TaskTimeout)
		}
	}

	// The kill-switch: disabled leaves the extension undeclared on every
	// entry, and an unset budget travels as zero AT THIS LAYER — the pure
	// data conversion projects the value verbatim; the backend adapter
	// resolves the default before a production BuilderConfig ever gets
	// here, so the engine's own zero fallback (60s) answers only a
	// hand-built config's raw zero. Never a stale copy.
	cfg.MCP.Tasks = BuilderTasksConfig{}
	gw = configToGatewayConfig(cfg)
	for name, entry := range gw.Servers {
		if entry.TasksEnabled {
			t.Errorf("ServerEntry[%s].TasksEnabled = true, want false (the kill-switch)", name)
		}
		if entry.TaskTimeout != 0 {
			t.Errorf("ServerEntry[%s].TaskTimeout = %v, want 0 (unset travels as unset)", name, entry.TaskTimeout)
		}
	}
}

// taskWireCapture records what the hand-rolled modern-era server saw.
type taskWireCapture struct {
	mu         sync.Mutex
	callBodies [][]byte // tools/call request bodies, in arrival order
	gets       int      // tasks/get requests served
}

// taskWireScript configures the hand-rolled server's answers.
type taskWireScript struct {
	// callResult is the result object answered for tools/call (a flat
	// CreateTaskResult or any other result).
	callResult map[string]any
	// callError, when set, is the JSON-RPC error answered for tools/call.
	callError map[string]any
	// pollResults are the successive tasks/get answers; the last repeats.
	pollResults []map[string]any
}

// taskWireTaskID is the fixed task id the script speaks.
const taskWireTaskID = "0f0d0e60-5d61-4b0f-8e5f-0a1b2c3d4e5f"

// startTaskWireServer starts the hand-rolled modern-era JSON-RPC endpoint
// (the precedent fl1nt's own tasks tests set): it negotiates the 2026-07-28
// era through server/discover, serves one tool, and answers the task
// methods per the script. Notifications get the bare 202 the streamable
// transport accepts; subscriptions/listen is answered so the connection's
// tool-list refresh produces no warn noise.
func startTaskWireServer(t *testing.T, script *taskWireScript) (*httptest.Server, *taskWireCapture) {
	t.Helper()
	capture := &taskWireCapture{}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		var msg struct {
			ID     json.Number `json:"id"`
			Method string      `json:"method"`
		}
		if err := json.Unmarshal(body, &msg); err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if msg.ID == "" || msg.ID.String() == "null" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		id := msg.ID.String()
		switch msg.Method {
		case "server/discover":
			writeTaskWireJSON(w, id, map[string]any{
				"supportedVersions": []string{"2026-07-28"},
				"capabilities":      map[string]any{},
			}, nil)
		case "tools/list":
			writeTaskWireJSON(w, id, map[string]any{
				"tools": []map[string]any{{
					"name":        "ask",
					"description": "asks the server",
					"inputSchema": map[string]any{"type": "object"},
				}},
			}, nil)
		case "tools/call":
			capture.mu.Lock()
			capture.callBodies = append(capture.callBodies, body)
			capture.mu.Unlock()
			if script.callError != nil {
				writeTaskWireJSON(w, id, nil, script.callError)
				return
			}
			writeTaskWireJSON(w, id, script.callResult, nil)
		case "tasks/get":
			capture.mu.Lock()
			capture.gets++
			n := capture.gets
			capture.mu.Unlock()
			if len(script.pollResults) == 0 {
				writeTaskWireJSON(w, id, map[string]any{}, nil)
				return
			}
			writeTaskWireJSON(w, id, script.pollResults[min(n-1, len(script.pollResults)-1)], nil)
		case "tasks/cancel":
			writeTaskWireJSON(w, id, map[string]any{}, nil)
		case "subscriptions/listen":
			writeTaskWireJSON(w, id, map[string]any{}, nil)
		default:
			writeTaskWireJSON(w, id, nil, map[string]any{"code": -32601, "message": "method not found"})
		}
	})

	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, capture
}

// writeTaskWireJSON writes one JSON-RPC response: a result object, or an
// error object when rpcError is non-nil.
func writeTaskWireJSON(w http.ResponseWriter, id string, result any, rpcError map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	response := map[string]any{"jsonrpc": "2.0", "id": json.RawMessage(id)}
	if rpcError != nil {
		response["error"] = rpcError
	} else {
		response["result"] = result
	}
	encoded, err := json.Marshal(response)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(encoded)
}

// taskWireEnvelope builds one flat SEP-2663 task object with the given
// status and optional inlined payload (result / inputRequests).
func taskWireEnvelope(status string, payload map[string]any) map[string]any {
	now := "2026-12-09T12:00:00Z"
	envelope := map[string]any{
		"resultType":    "complete",
		"taskId":        taskWireTaskID,
		"status":        status,
		"createdAt":     now,
		"lastUpdatedAt": now,
		"ttlMs":         nil,
		"statusMessage": "",
	}
	for key, value := range payload {
		envelope[key] = value
	}
	return envelope
}

// taskWireSeam is the elicitation seam stand-in: the production default
// (mcp.mrtr.enabled, ADR-148) installs a host callback on the gateway, so
// the raw tools/call path is active even when tasks are disabled — the
// configuration under which the undeclared-extension contract is observable
// on the wire. The seam itself is never invoked by these scripts.
func taskWireSeam(context.Context, mcp.ElicitationQuestion) (mcp.ElicitationAnswer, error) {
	return mcp.ElicitationAnswer{Action: mcp.ElicitationActionDecline}, nil
}

// callTaskWireTool drives one tools/call through the REAL gateway built by
// configToGatewayConfig — the same conversion runMCPInit and ReconfigureMCP
// apply — pinning the whole c0wrk-side chain: the BuilderConfig task fields
// land on the ServerEntry, the gateway connects, and the registered tool
// executes against the hand-rolled server. The tool is invoked directly
// (the call the registry's allow-policy arm makes): the group-policy gates
// are orthogonal to the task wiring and default to user_confirm for MCP
// groups.
func callTaskWireTool(t *testing.T, url string, tasks BuilderTasksConfig, capture *taskWireCapture) (content string, isError bool) {
	t.Helper()
	cfg := &BuilderConfig{
		MCP: BuilderMCPConfig{
			Servers: map[string]BuilderMCPServer{
				"task-srv": {Transport: "http", URL: url},
			},
			Tasks: tasks,
		},
	}
	gwCfg := configToGatewayConfig(cfg)
	gwCfg.ElicitationFunc = taskWireSeam

	registry := tools.NewToolRegistry()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	gateway, err := mcp.StartGateway(ctx, gwCfg, registry.ToolRegistry, func(s string) string { return s }, nil)
	if err != nil {
		t.Fatalf("StartGateway: %v", err)
	}
	if gateway == nil {
		t.Fatal("StartGateway returned a nil gateway")
	}
	t.Cleanup(func() {
		if err := gateway.Stop(); err != nil {
			t.Logf("gateway stop error (ignored): %v", err)
		}
	})

	tool, ok := registry.Get("ask")
	if !ok {
		for _, st := range gateway.Status() {
			t.Logf("gateway status: %+v", st)
		}
		t.Fatalf("the gateway did not register the %q tool", "ask")
	}
	result, err := tool.Execute(ctx, json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("tool Execute: %v", err)
	}
	return result.Content, result.IsError
}

// taskWireDeclaredTasks reports whether one captured tools/call request
// declared the tasks extension capability in _meta.clientCapabilities.
func taskWireDeclaredTasks(t *testing.T, body []byte) bool {
	t.Helper()
	var msg struct {
		Params struct {
			Meta map[string]any `json:"_meta"`
		} `json:"params"`
	}
	if err := json.Unmarshal(body, &msg); err != nil {
		t.Fatalf("failed to decode captured tools/call body %s: %v", body, err)
	}
	caps, ok := msg.Params.Meta["io.modelcontextprotocol/clientCapabilities"].(map[string]any)
	if !ok {
		return false
	}
	extensions, ok := caps["extensions"].(map[string]any)
	if !ok {
		return false
	}
	_, declared := extensions["io.modelcontextprotocol/tasks"]
	return declared
}

// taskWireCallBodies snapshots the captured tools/call bodies.
func (c *taskWireCapture) taskWireCallBodies() [][]byte {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([][]byte(nil), c.callBodies...)
}

// taskWireGetCount snapshots the served tasks/get count.
func (c *taskWireCapture) taskWireGetCount() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets
}

// TestGatewayTasks_EnabledDeclaresExtensionAndDrivesTask pins the
// end-to-end happy path through the real gateway: with mcp.tasks enabled,
// every modern-era tools/call declares the tasks extension, a task-shaped
// answer is driven to its terminal state by the engine's polling loop, and
// the embedded result maps into the tool's own result — the c0wrk-side
// proof that the config values reach the wire.
func TestGatewayTasks_EnabledDeclaresExtensionAndDrivesTask(t *testing.T) {
	live, capture := startTaskWireServer(t, &taskWireScript{
		callResult: map[string]any{
			"resultType":     "task",
			"taskId":         taskWireTaskID,
			"status":         "working",
			"statusMessage":  "The operation is now in progress.",
			"createdAt":      "2026-12-09T12:00:00Z",
			"lastUpdatedAt":  "2026-12-09T12:00:01Z",
			"ttlMs":          60000,
			"pollIntervalMs": 5,
		},
		pollResults: []map[string]any{
			// The working observation re-advertises the 5ms poll interval
			// (the spec lets a task change it per observation); without it
			// the loop's wait falls back to the 1s default.
			taskWireEnvelope("working", map[string]any{"pollIntervalMs": 5}),
			taskWireEnvelope("completed", map[string]any{
				"result": map[string]any{
					"content": []map[string]any{{"type": "text", "text": "task done"}},
					"isError": false,
				},
			}),
		},
	})

	content, isError := callTaskWireTool(t, live.URL, BuilderTasksConfig{
		Enabled: true,
		Timeout: 30 * time.Second,
	}, capture)
	if isError {
		t.Fatalf("the task-driving call failed: %s", content)
	}
	if content != "task done" {
		t.Errorf("tool result = %q, want the embedded task result %q", content, "task done")
	}

	bodies := capture.taskWireCallBodies()
	if len(bodies) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1", len(bodies))
	}
	if !taskWireDeclaredTasks(t, bodies[0]) {
		t.Errorf("the tools/call request did not declare the tasks extension: %s", bodies[0])
	}
	if got := capture.taskWireGetCount(); got != 2 {
		t.Errorf("the server saw %d tasks/get requests, want 2 (one per observation)", got)
	}
}

// TestGatewayTasks_DisabledLeavesExtensionUndeclared pins the kill-switch
// wire form: with mcp.tasks disabled, the raw tools/call path stays active
// (the production default installs the MRTR elicitation seam) but declares
// NO tasks extension — and a task server then refuses the call with the
// spec's own JSON-RPC error -32021 (MISSING_REQUIRED_CLIENT_CAPABILITY,
// naming the undeclared extension in the error data), which mcp-go maps to
// a typed clean error. The tool call surfaces it as an error tool result:
// no hang, no retry loop, no unhealthy mark.
func TestGatewayTasks_DisabledLeavesExtensionUndeclared(t *testing.T) {
	live, capture := startTaskWireServer(t, &taskWireScript{
		callError: map[string]any{
			"code":    -32021,
			"message": "task creation requires the tasks extension capability",
			"data":    map[string]any{"capability": "io.modelcontextprotocol/tasks"},
		},
	})

	content, isError := callTaskWireTool(t, live.URL, BuilderTasksConfig{
		Enabled: false,
		Timeout: 30 * time.Second,
	}, capture)
	if !isError {
		t.Fatalf("the refused call returned a clean result %q, want the error tool result", content)
	}
	if want := `missing required client capability: "io.modelcontextprotocol/tasks"`; !strings.Contains(content, want) {
		t.Errorf("error result = %q, want the mapped -32021 error naming the undeclared extension (%q)", content, want)
	}

	bodies := capture.taskWireCallBodies()
	if len(bodies) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1 (a JSON-RPC error is terminal — no retry)", len(bodies))
	}
	if taskWireDeclaredTasks(t, bodies[0]) {
		t.Errorf("the tools/call request declared the tasks extension with mcp.tasks disabled: %s", bodies[0])
	}
	if got := capture.taskWireGetCount(); got != 0 {
		t.Errorf("the server saw %d tasks/get requests, want 0 (no task was created)", got)
	}
}

// TestGatewayTasks_DisabledTaskResultIsCapabilityError pins the other
// disabled-case terminal: a spec-violating server that answers a task
// result anyway (a task result to a client that did not declare the
// extension) fails with the engine's clean capability-contract error
// instead of silently dropping the handle.
func TestGatewayTasks_DisabledTaskResultIsCapabilityError(t *testing.T) {
	live, capture := startTaskWireServer(t, &taskWireScript{
		callResult: map[string]any{
			"resultType":     "task",
			"taskId":         taskWireTaskID,
			"status":         "working",
			"createdAt":      "2026-12-09T12:00:00Z",
			"lastUpdatedAt":  "2026-12-09T12:00:01Z",
			"pollIntervalMs": 5,
		},
	})

	content, isError := callTaskWireTool(t, live.URL, BuilderTasksConfig{
		Enabled: false,
		Timeout: 30 * time.Second,
	}, capture)
	if !isError {
		t.Fatalf("the task-shaped call returned a clean result %q, want the capability-contract error", content)
	}
	if want := "without the client declaring the tasks extension capability"; !strings.Contains(content, want) {
		t.Errorf("error result = %q, want it to name the capability contract (%q)", content, want)
	}

	bodies := capture.taskWireCallBodies()
	if len(bodies) != 1 {
		t.Fatalf("the server saw %d tools/call requests, want 1", len(bodies))
	}
	if taskWireDeclaredTasks(t, bodies[0]) {
		t.Errorf("the tools/call request declared the tasks extension with mcp.tasks disabled: %s", bodies[0])
	}
	if got := capture.taskWireGetCount(); got != 0 {
		t.Errorf("the server saw %d tasks/get requests, want 0 (no task loop without the declaration)", got)
	}
}
