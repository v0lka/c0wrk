package core

import (
	"context"
	"path/filepath"
	"testing"

	coretools "github.com/v0lka/c0wrk/core/tools"
	"github.com/v0lka/c0wrk/core/units"
	"github.com/v0lka/fl1nt/agents"
	"github.com/v0lka/fl1nt/llm"
	sdktools "github.com/v0lka/fl1nt/tools"
)

// TestResumeWave_RelaunchesProfileDelegation: the auto-resume wave relaunches
// a paused `agent:` delegation directly through the launcher, so the launcher
// context must carry the agent resolver just like runConductor's does —
// without it every resumed profile unit failed with "no agent resolver is
// configured" and the Conductor gave up on the requested subagent.
func TestResumeWave_RelaunchesProfileDelegation(t *testing.T) {
	ws := t.TempDir()
	writeAgentProfileToDisk(t, ws, "code-reviewer",
		"---\nname: code-reviewer\ndescription: Reviews code.\ntools: read-only\n---\nYou review code.\n")
	mgr := agents.NewAgentManager([]string{filepath.Join(ws, AgentsRelativePath)}, nil)
	if err := mgr.Scan(); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	caller := &mockLLMCaller{callFn: func(context.Context, llm.ChatRequest) (*llm.ChatResponse, error) {
		return executorFinishResponse("done"), nil
	}}
	o, emitter, _, _ := newFunnelOrchestrator(t, caller)
	o.agentManager = mgr
	store := &failingMCPStore{}
	o.SetTaskStore(store)
	bb := newUnitLedgerBB("task", store)
	bb.SetOriginalRequest("work")
	seedLedgerUnit(t, bb, "", "del_1", units.UnitKindSubagent, units.UnitStatusInterrupted, "", 0,
		coretools.DelegationTask{ID: "del_1", Task: "review", Agent: "code-reviewer"}, nil)

	if _, err := o.Resume(sdktools.WithWorkspacePath(context.Background(), ws), bb, nil, t.TempDir(), nil, nil, ""); err != nil {
		t.Fatalf("Resume = %v, want nil", err)
	}
	if got := emitter.launchCount("del_1"); got != 1 {
		t.Fatalf("resumed profile delegation launches = %d, want 1", got)
	}
	sr, ok := bb.GetStepResult("del_1")
	if !ok || sr.Error != nil {
		t.Fatalf("resumed del_1 result = (%+v, %v), want a settled success", sr, ok)
	}
}
