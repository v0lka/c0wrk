package backend

import (
	"context"
	"errors"
	"testing"

	"github.com/v0lka/c0wrk/core/vectorindex"
)

func TestFocusedVectorStatusPublishesSearchHealthInOrder(t *testing.T) {
	api := newVectorStatusAPI(t)
	vr := api.vectorRootsRegistry()
	const root = "/focus"
	vr.focus = root

	current := vectorindex.SearchStatusSnapshot{Vector: true, Lexical: true}
	readHealth := func() vectorindex.SearchStatusSnapshot { return current }
	entered, release := make(chan struct{}), make(chan struct{})
	emitted := make(chan VectorIndexStatus, 4)
	api.emitEvent = func(_ string, data ...any) {
		st, ok := data[0].(VectorIndexStatus)
		if !ok {
			return
		}
		if st.CurrentFile == "blocked.go" {
			close(entered)
			<-release
		}
		emitted <- st
	}

	progressDone, changedDone := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(progressDone)
		vr.emitFocusedStatus(root, nil, func() VectorIndexStatus { return VectorIndexStatus{CurrentFile: "blocked.go"} }, readHealth)
	}()
	<-entered
	// The older progress event has sampled healthy legs but hasn't reached the
	// consumer. A health-change publication must not pass it at this point.
	unlocked := vr.statusEmitMu.TryLock()
	if unlocked {
		vr.statusEmitMu.Unlock()
	}
	current.Lexical = false
	current.Legs = vectorindex.SearchLegHealth{OverlayDisabled: true, OverlayReason: "damaged"}
	go func() {
		defer close(changedDone)
		vr.emitFocusedStatus(root, nil, func() VectorIndexStatus { return VectorIndexStatus{State: "ready"} }, readHealth)
	}()
	close(release)
	<-progressDone
	<-changedDone
	if unlocked || len(emitted) != 2 {
		t.Fatalf("progress publication must hold the ordering lock until delivery; unlocked=%v, events=%d", unlocked, len(emitted))
	}
	first, last := <-emitted, <-emitted
	if first.CurrentFile != "blocked.go" || first.Legs != nil || last.Legs == nil || *last.Legs != current.Legs {
		t.Fatalf("progress must not overtake degradation: first=%+v last=%+v", first, last)
	}

	// A delayed progress payload must take current health, not an earlier
	// snapshot, including when a repair clears the warning.
	first.CurrentFile = "delayed.go"
	vr.emitFocusedStatus(root, nil, func() VectorIndexStatus { return first }, readHealth)
	if st := <-emitted; st.Legs == nil || *st.Legs != current.Legs {
		t.Fatalf("delayed healthy payload cleared the warning: %+v", st)
	}
	current = vectorindex.SearchStatusSnapshot{Vector: true, Lexical: true}
	vr.emitFocusedStatus(root, nil, func() VectorIndexStatus { return last }, readHealth)
	if st := <-emitted; st.Legs != nil || len(st.Indices) != 2 {
		t.Fatalf("repair must clear the old leg warning: %+v", st)
	}

	vr.LeaveFocus()
	vr.emitFocusedStatus(root, nil, func() VectorIndexStatus { return last }, readHealth)
	if len(emitted) != 0 {
		t.Fatal("an unfocused root emitted status")
	}
}

func TestFocusedVectorStatusInvalidatesSameRootOnDisableAndFactorySettlement(t *testing.T) {
	api := newVectorStatusAPI(t)
	vr := api.vectorRootsRegistry()
	var events []any
	api.emitEvent = func(_ string, data ...any) { events = append(events, data[0]) }
	root := canonicalRoot(t.TempDir())
	before := vr.changeStatusFocus(root)
	vr.Disable()
	disabled := api.GetVectorIndexStatus()
	if disabled.State != "disabled" || disabled.FocusGeneration <= before || vr.FocusRoot() != root {
		t.Fatalf("disable should retire the source without moving focus: %+v", disabled)
	}
	ready := make(chan struct{})
	close(ready)
	vr.SetFactory(nil, ready, nil)
	settled := api.GetVectorIndexStatus()
	if settled.State != "unavailable" || settled.FocusGeneration <= disabled.FocusGeneration {
		t.Fatalf("failed factory settlement should retire the disabled source: %+v", settled)
	}
	vr.emitStatusForVisit(root, before, nil, VectorIndexStatus{State: "ready"}, nil)
	vr.emitStatusForVisit(root, disabled.FocusGeneration, nil, disabled, nil)
	if len(events) != 3 || events[0] != (vectorStatusInvalidation{FocusGeneration: before}) ||
		events[1] != (vectorStatusInvalidation{FocusGeneration: disabled.FocusGeneration}) ||
		events[2] != (vectorStatusInvalidation{FocusGeneration: settled.FocusGeneration}) {
		t.Fatalf("expected only the three source invalidations, got %+v", events)
	}
}

func TestFocusedVectorStatusRejectsPreviousVisit(t *testing.T) {
	api := newVectorStatusAPI(t)
	vr := api.vectorRootsRegistry()
	var pushes []VectorIndexStatus
	api.emitEvent = func(_ string, data ...any) {
		if st, ok := data[0].(VectorIndexStatus); ok {
			pushes = append(pushes, st)
		}
	}
	a := t.TempDir()
	b := t.TempDir()
	targets := []string{a, b, a}
	wantWarnings := make([]miscExpectedDiagnostic, 0, len(targets))
	for _, root := range targets {
		wantWarnings = append(wantWarnings, miscExpectedDiagnostic{
			message: "vector roots: focus manager unavailable",
			attrs:   map[string]string{"root": canonicalRoot(root), "error": errVectorStillLoading.Error()},
		})
	}
	captureMiscDiagnostics(t, api, wantWarnings...)
	var previous uint64
	for i, root := range targets {
		if err := vr.ApplyFocus(context.Background(), root); !errors.Is(err, errVectorStillLoading) {
			t.Fatalf("ApplyFocus(%s) = %v, want loading", root, err)
		}
		st := api.GetVectorIndexStatus()
		if st.FocusGeneration <= previous || st.State != "loading" || st.ErrorKind != vectorErrorKindLoading {
			t.Fatalf("unexpected current focus RPC: %+v (previous generation %d)", st, previous)
		}
		if len(pushes) != i+1 || pushes[i].FocusGeneration != st.FocusGeneration {
			t.Fatalf("focus push and RPC generations disagree: pushes=%+v RPC=%+v", pushes, st)
		}
		previous = st.FocusGeneration
		if i > 0 {
			vr.emitStatusForVisit(canonicalRoot(a), pushes[0].FocusGeneration, nil, VectorIndexStatus{State: "ready"}, nil)
			if len(pushes) != i+1 {
				t.Fatalf("the first A visit emitted during focus visit %d", i+1)
			}
		}
	}
}

func TestFocusedVectorStatusDropsSnapshotBuiltAcrossFocusABA(t *testing.T) {
	api := newVectorStatusAPI(t)
	vr := api.vectorRootsRegistry()
	a, b := canonicalRoot(t.TempDir()), canonicalRoot(t.TempDir())
	first := vr.changeStatusFocus(a)
	pushes := make(chan VectorIndexStatus, 2)
	api.emitEvent = func(_ string, data ...any) {
		if st, ok := data[0].(VectorIndexStatus); ok {
			pushes <- st
		}
	}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		vr.emitFocusedStatus(a, nil, func() VectorIndexStatus {
			close(entered)
			<-release
			return VectorIndexStatus{CurrentFile: "old.go"}
		}, nil)
	}()
	<-entered
	vr.changeStatusFocus(b)
	current := vr.changeStatusFocus(a)
	close(release)
	<-done
	vr.emitFocusedStatus(a, nil, func() VectorIndexStatus {
		return VectorIndexStatus{CurrentFile: "current.go"}
	}, nil)
	if current <= first || len(pushes) != 1 {
		t.Fatalf("expected only the current visit to publish: first=%d current=%d pushes=%d", first, current, len(pushes))
	}
	if st := <-pushes; st.FocusGeneration != current || st.CurrentFile != "current.go" {
		t.Fatalf("unexpected current-visit status: %+v", st)
	}
}
