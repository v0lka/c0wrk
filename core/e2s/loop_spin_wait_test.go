package e2s

import (
	"context"
	"testing"

	"github.com/v0lka/fl1nt/llm"
)

// TestRun_AntiSpinExemptsWaitTools pins ADR-136's parity with the executor's
// identical-repeat detector: the SAME wait re-issued many times is a poll,
// not a spin — every call dispatches, no nudge, no spin_stop — and a wait
// between identical non-wait actions RESETS the tracker, so the count is
// never inherited by the action that follows the poll.
func TestRun_AntiSpinExemptsWaitTools(t *testing.T) {
	const nudgeEvent = "Diagnostic:spin_nudge"
	read := func() *llm.ChatResponse { return stepResponse(`{}`, "read_file", `{"path":"a.txt"}`) }
	wait := func() *llm.ChatResponse { return stepResponse(`{}`, "wait", `{"seconds":5}`) }
	finish := stepResponse(`{}`, "finish", `{"answer":"done"}`)

	t.Run("identical waits never trip the detector", func(t *testing.T) {
		// Six identical waits — past the default abort threshold of 5 — then finish.
		responses := []*llm.ChatResponse{wait(), wait(), wait(), wait(), wait(), wait(), finish}
		reg := &mockRegistry{}
		em := &recordingEmitter{}
		res, err := New(&scriptedCaller{responses: responses}, reg, em, testConfig()).Run(context.Background())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Status != RunStatusFinished {
			t.Fatalf("status = %s, want finished (a repeated wait is a poll, not a spin)", res.Status)
		}
		if d := reg.dispatched(); len(d) != 6 {
			t.Errorf("dispatch count = %d, want 6 (every wait executes)", len(d))
		}
		for _, ev := range em.eventList() {
			if ev == nudgeEvent || ev == "Diagnostic:spin_stop" {
				t.Errorf("anti-spin fired on a wait poll: %s", ev)
			}
		}
	})

	t.Run("a wait resets the repeat tracker", func(t *testing.T) {
		// Six identical read_file actions — never more than two in a row
		// because a wait sits between each pair — then finish. With the reset
		// the count never reaches the nudge threshold (3).
		responses := []*llm.ChatResponse{read(), read(), wait(), read(), read(), wait(), read(), read(), finish}
		reg := &mockRegistry{}
		em := &recordingEmitter{}
		res, err := New(&scriptedCaller{responses: responses}, reg, em, testConfig()).Run(context.Background())
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
		if res.Status != RunStatusFinished {
			t.Fatalf("status = %s, want finished (the waits break the identical run)", res.Status)
		}
		if d := reg.dispatched(); len(d) != 8 {
			t.Errorf("dispatch count = %d, want 8 (6 reads + 2 waits, none skipped)", len(d))
		}
		for _, ev := range em.eventList() {
			if ev == nudgeEvent || ev == "Diagnostic:spin_stop" {
				t.Errorf("anti-spin fired although no three identical actions were consecutive: %s", ev)
			}
		}
	})
}
