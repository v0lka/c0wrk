package session

import (
	"io"
	"log/slog"
	"slices"
	"testing"

	"github.com/v0lka/c0wrk/core"
	"github.com/v0lka/c0wrk/core/conductor"
)

func TestOpenCodeGoRouterIdentityAcrossSessionLifecycle(t *testing.T) {
	store, cleanup := setupTestStore(t)
	t.Cleanup(cleanup)
	workspace := t.TempDir()
	var ids []string
	factory := func(emitter core.Emitter, _ *slog.Logger, _, _ string, _ core.BlackboardFactory, _ io.Writer, _ *conductor.StepDumpTracker) (*core.Orchestrator, error) {
		source, ok := emitter.(interface{ SessionID() string })
		if !ok {
			t.Fatal("session factory did not receive a dialogue identity")
		}
		ids = append(ids, source.SessionID())
		return nil, nil
	}
	newManager := func() *Manager {
		m := NewManager(factory, func(Event) {}, runtimeTempDir(t))
		m.SetSessionStore(store)
		m.SetProjectResolver(func(string) (string, error) { return workspace, nil })
		return m
	}
	active := newManager()
	create := func() *SessionInfo {
		t.Helper()
		info, err := active.CreateSession(testProjectID, workspace)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	t.Cleanup(active.Shutdown)
	source, other := create(), create()
	if err := store.SaveSession(t.Context(), *source); err != nil {
		t.Fatal(err)
	}
	fork, err := store.ForkSession(t.Context(), source.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	active.Shutdown()
	restored := newManager()
	t.Cleanup(restored.Shutdown)
	for _, id := range []string{source.ID, fork.ID} {
		if _, ok := restored.GetSession(id); !ok {
			t.Fatalf("could not restore %q", id)
		}
	}
	if source.ID == "" || other.ID == "" || fork.ID == "" || source.ID == other.ID || source.ID == fork.ID || other.ID == fork.ID {
		t.Fatal("expected three distinct non-empty persistent IDs")
	}
	if want := []string{source.ID, other.ID, source.ID, fork.ID}; !slices.Equal(ids, want) {
		t.Fatalf("session factory identities = %q, want %q", ids, want)
	}
}
