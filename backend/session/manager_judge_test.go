package session

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/project"
	"github.com/v0lka/c0wrk/core"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// workDirsSessionStore wraps the restore mock to serve fixed session-scoped
// work directories from ListSessionWorkDirs.
type workDirsSessionStore struct {
	*mockSessionStoreForRestore
	dirs []project.WorkDirectoryRecord
}

func (s *workDirsSessionStore) ListSessionWorkDirs(_ context.Context, _ string) ([]project.WorkDirectoryRecord, error) {
	return s.dirs, nil
}

// TestJudgeContext_UnknownSession_ReturnsUnchanged verifies the graceful
// degradation path: a session that cannot be resolved leaves the context
// untouched (no workspace, no roots) instead of failing.
func TestJudgeContext_UnknownSession_ReturnsUnchanged(t *testing.T) {
	m, _, _ := testManager(t)

	captureManagerDiagnostics(t, m, warningDiagnostic("judge context: session not found", map[string]string{"session_id": "missing-session"}))

	ctx := m.JudgeContext(context.Background(), "missing-session")

	if got := sdktools.WorkspacePathFrom(ctx); got != "" {
		t.Errorf("WorkspacePathFrom = %q for unknown session; want empty", got)
	}
	if roots := sdktools.SessionRoots(ctx); len(roots) != 0 {
		t.Errorf("SessionRoots = %v for unknown session; want none", roots)
	}
}

// TestJudgeContext_SetsSessionScope verifies that the judge context carries
// the same security scope a live task gets: workspace path, session temp
// directory, EnvInfo, and the auxiliary work directories (explicit +
// implicit temp roots) as allowed roots, plus the prompt-facing directory
// list with descriptions.
func TestJudgeContext_SetsSessionScope(t *testing.T) {
	ws := testWorkspacePath(t)
	auxDir := "/aux/judge-scope"
	if runtime.GOOS == "windows" {
		auxDir = `C:\aux\judge-scope`
	}

	m, _, _ := testManager(t)
	m.SetSessionStore(&workDirsSessionStore{
		mockSessionStoreForRestore: newMockSessionStore(),
		dirs: []project.WorkDirectoryRecord{
			{ID: "wdir-1", Path: auxDir, Description: "shared SDK checkout"},
		},
	})
	m.SetEnvInfo(&sdktools.EnvInfo{OS: "TestOS", Arch: "testarch"})

	info, err := m.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	sess, ok := m.GetSession(info.ID)
	if !ok {
		t.Fatal("GetSession failed after CreateSession")
	}

	ctx := m.JudgeContext(context.Background(), info.ID)

	if got := sdktools.WorkspacePathFrom(ctx); got != ws {
		t.Errorf("WorkspacePathFrom = %q; want %q", got, ws)
	}
	if got := sdktools.TempDirFrom(ctx); got != sess.TempDir {
		t.Errorf("TempDirFrom = %q; want %q", got, sess.TempDir)
	}
	if info := sdktools.EnvInfoFrom(ctx); info == nil || info.OS != "TestOS" {
		t.Errorf("EnvInfoFrom = %+v; want OS TestOS", info)
	}

	roots := sdktools.SessionRoots(ctx)
	if !containsRoot(roots, ws) {
		t.Errorf("session roots %v missing workspace %q", roots, ws)
	}
	if !containsRoot(roots, auxDir) {
		t.Errorf("session roots %v missing aux work dir %q", roots, auxDir)
	}
	for _, want := range []string{"/tmp", os.TempDir()} {
		if runtime.GOOS == "windows" && want == "/tmp" {
			continue
		}
		if !containsRoot(roots, want) {
			t.Errorf("session roots %v missing implicit temp root %q", roots, want)
		}
	}

	dirs := core.WorkDirectoriesFrom(ctx)
	if len(dirs) != 1 || dirs[0].Path != auxDir || dirs[0].Description != "shared SDK checkout" {
		t.Errorf("WorkDirectoriesFrom = %+v; want the aux dir with description", dirs)
	}
}

// TestJudgeContext_EscalationRootsReplaceReconstruction pins the
// escalation-time capture contract: when the judge request carries the live
// task's session roots (captured at the moment the confirmation fired — aux
// work dirs, implicit temp roots, AND the active-skill directories the
// store-based reconstruction cannot see), those roots REPLACE the
// reconstructed allowed roots, so the judge evaluates against the exact
// scope the live task used — its session-roots fast-path fires for a
// skill-directory path and its roots block lists the skill directory.
func TestJudgeContext_EscalationRootsReplaceReconstruction(t *testing.T) {
	ws := testWorkspacePath(t)
	skillDir := t.TempDir()
	staleAux := "/aux/stale-after-escalation"
	if runtime.GOOS == "windows" {
		staleAux = `C:\aux\stale-after-escalation`
	}

	m, _, _ := testManager(t)
	// A work directory added to the store AFTER the escalation: the captured
	// scope must win over the reconstruction, or the judge would reason over
	// a root the live task never had.
	m.SetSessionStore(&workDirsSessionStore{
		mockSessionStoreForRestore: newMockSessionStore(),
		dirs: []project.WorkDirectoryRecord{
			{ID: "wdir-late", Path: staleAux, Description: "added after the task"},
		},
	})

	info, err := m.CreateSession(testProjectID, ws)
	if err != nil {
		t.Fatalf("CreateSession failed: %v", err)
	}

	// The escalation-time capture a live task would produce: workspace,
	// temp, the as-of-then aux dirs, implicit temp roots, and the skill dir.
	liveTemp, err := os.MkdirTemp("", "judge-escalation-temp-*")
	if err != nil {
		t.Fatalf("MkdirTemp: %v", err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(liveTemp) })
	captured := []string{ws, liveTemp, skillDir}

	ctx := m.JudgeContext(context.Background(), info.ID, captured...)

	roots := sdktools.SessionRoots(ctx)
	if !containsRoot(roots, ws) {
		t.Errorf("session roots %v missing workspace %q", roots, ws)
	}
	if !containsRoot(roots, skillDir) {
		t.Errorf("session roots %v missing the active-skill directory %q the live task carried", roots, skillDir)
	}
	if !containsRoot(roots, liveTemp) {
		t.Errorf("session roots %v missing the captured temp root %q", roots, liveTemp)
	}
	if containsRoot(roots, staleAux) {
		t.Errorf("session roots %v contain the post-escalation work dir %q — the capture must replace the reconstruction", roots, staleAux)
	}
	if allowed := sdktools.AllowedRootsFrom(ctx); len(allowed) != len(captured) {
		t.Errorf("AllowedRootsFrom = %v; want exactly the captured set %v", allowed, captured)
	}

	// The judge's session-roots fast-path fires for a skill-directory path —
	// the parity the capture exists for (with the reconstruction alone the
	// path reads as outside the session roots).
	skillFile := filepath.Join(skillDir, "references", "forms.md")
	input := fmt.Sprintf(`{"skill":"forms","path":%q}`, skillFile)
	if !sdktools.AllPathsInSessionRoots(ctx, json.RawMessage(input)) {
		t.Errorf("AllPathsInSessionRoots = false for the skill-dir path %q; want true under the captured scope", skillFile)
	}

	// The prompt-facing work-directory list rides only the reconstruction
	// path; under the capture the judge's scope is the roots channel.
	if dirs := core.WorkDirectoriesFrom(ctx); len(dirs) != 0 {
		t.Errorf("WorkDirectoriesFrom = %+v under the captured scope; want none (no reconstruction ran)", dirs)
	}
}

// TestJudgeContext_EscalationRootsUnknownSessionIgnored pins the graceful
// degradation order: an unresolvable session returns the context unchanged
// even when escalation roots were supplied — the judge is advisory, and a
// missing session still degrades rather than synthesizing a half scope.
func TestJudgeContext_EscalationRootsUnknownSessionIgnored(t *testing.T) {
	m, _, _ := testManager(t)
	captureManagerDiagnostics(t, m, warningDiagnostic("judge context: session not found", map[string]string{"session_id": "missing-session"}))

	ctx := m.JudgeContext(context.Background(), "missing-session", "/captured/root")

	if roots := sdktools.SessionRoots(ctx); len(roots) != 0 {
		t.Errorf("SessionRoots = %v for unknown session; want none", roots)
	}
}

// TestEmitJudgePhase_RoutesThroughSessionEmitter verifies the strict-judge
// (Smart Approve) phase events flow through the live session's emitter — so
// they reach the UI AND the activity tracker that backs the runtime-status
// snapshot read on session switches.
func TestEmitJudgePhase_RoutesThroughSessionEmitter(t *testing.T) {
	manager, _, _ := testManager(t)

	var captured []Event
	emitter := NewEventEmitter("sess-judge", func(e Event) { captured = append(captured, e) })
	manager.mu.Lock()
	manager.sessions["sess-judge"] = &Session{ID: "sess-judge", emitter: emitter}
	manager.mu.Unlock()

	manager.EmitJudgePhase("sess-judge", true, "bash_exec")
	manager.EmitJudgePhase("sess-judge", false, "bash_exec")

	if len(captured) != 2 {
		t.Fatalf("expected 2 emitted events, got %d: %+v", len(captured), captured)
	}
	if captured[0].Type != "tool_judge_started" || captured[1].Type != "tool_judge_finished" {
		t.Errorf("event types = [%s %s], want [tool_judge_started tool_judge_finished]",
			captured[0].Type, captured[1].Type)
	}
	for _, evt := range captured {
		if tool, _ := evt.Data.(map[string]any)["tool"].(string); tool != "bash_exec" {
			t.Errorf("event %s tool = %q, want bash_exec", evt.Type, tool)
		}
	}
	// The emitter's activity tracker advanced through both phases.
	if got := emitter.LastActivity(); got != "Running tool: bash_exec..." {
		t.Errorf("LastActivity after finished phase = %q, want %q", got, "Running tool: bash_exec...")
	}
}

// TestEmitJudgePhase_FallsBackToRawPipeline verifies a session without a live
// emitter still emits through the raw pipeline (UI delivery without activity
// tracking) instead of silently dropping the phase event.
func TestEmitJudgePhase_FallsBackToRawPipeline(t *testing.T) {
	manager, eventChan, _ := testManager(t)

	manager.EmitJudgePhase("sess-unknown", true, "bash_exec")

	select {
	case evt := <-eventChan:
		if evt.Type != "tool_judge_started" {
			t.Errorf("fallback event type = %q, want tool_judge_started", evt.Type)
		}
		if evt.SessionID != "sess-unknown" {
			t.Errorf("fallback event session = %q, want sess-unknown", evt.SessionID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("expected the fallback event on the raw emit pipeline")
	}
}
