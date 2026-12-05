package backend

import (
	"bytes"
	"errors"
	"log/slog"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/v0lka/c0wrk/backend/config"
	"github.com/v0lka/c0wrk/core/vectorindex"
)

// launcherTestLogger drops everything below Error level: the launcher's
// disabled/unavailable arms log Info/Warn diagnostics that are part of the
// behavior under test's happy path here, and a test-local handler (not a
// global redirect) keeps the package's real logging untouched.
func launcherTestLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelError}))
}

// launcherEmitRecorder is a thread-safe stand-in for the injected Emit seam
// that records every emitted (eventName, data) pair so tests can assert on
// event flow.
type launcherEmitRecorder struct {
	mu     sync.Mutex
	events []launcherEmittedEvent
}

type launcherEmittedEvent struct {
	Name string
	Data []any
}

func (r *launcherEmitRecorder) emit(eventName string, optionalData ...any) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.events = append(r.events, launcherEmittedEvent{Name: eventName, Data: optionalData})
}

func (r *launcherEmitRecorder) snapshot() []launcherEmittedEvent {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]launcherEmittedEvent, len(r.events))
	copy(out, r.events)
	return out
}

// newLauncherAPI builds a FrontendAPI carrying cfg (the launcher reads its
// knobs through the configMu-guarded snapshot accessor); newLauncher wires
// the launcher's Emit seam to the same recorder.
func newLauncherAPI(t *testing.T, cfg *config.Config, recorder *launcherEmitRecorder) (*FrontendAPI, *slog.Logger) {
	t.Helper()
	log := launcherTestLogger()
	api := NewFrontendAPI(FrontendAPIConfig{
		Config:     cfg,
		ConfigPath: filepath.Join(t.TempDir(), "config.yaml"),
		Logger:     log,
		EmitEvent:  recorder.emit,
	})
	return api, log
}

// newEnabledConfig returns an ApplyDefaults-resolved config; when disabled is
// set, vector_index.enabled is explicitly false.
func newEnabledConfig(disabled bool) *config.Config {
	cfg := &config.Config{}
	config.ApplyDefaults(cfg)
	faux := !disabled
	cfg.VectorIndex.Enabled = &faux
	return cfg
}

// TestVectorIndexLauncher_DisabledConfigParksRegistry pins the boot-time arm
// of the restartable init: a config with vector_index.enabled: false never
// loads the ONNX runtime — the per-root registry is parked (every path fails
// fast with the disabled error, FactoryReady reports false) and the off
// state is emitted on the vector_index:status stream.
func TestVectorIndexLauncher_DisabledConfigParksRegistry(t *testing.T) {
	recorder := &launcherEmitRecorder{}
	api, log := newLauncherAPI(t, newEnabledConfig(true), recorder)
	l := NewVectorIndexLauncher(api, t.TempDir(), log, VectorIndexLauncherDeps{Emit: recorder.emit})

	// Synchronous call — the disabled arm returns before any model-file or
	// ONNX work, so no goroutine timing is involved.
	l.runVectorIndexInit(1, make(chan struct{}))

	vr := api.Lifecycle().VectorRoots()
	if !vr.Disabled() {
		t.Fatal("registry must be parked when the config boots with indexing off")
	}
	if vr.FactoryReady() {
		t.Error("no factory may be wired while disabled")
	}

	emittedDisabled := false
	for _, ev := range recorder.snapshot() {
		if ev.Name != EventVectorIndexStatus || len(ev.Data) == 0 {
			continue
		}
		if st, ok := ev.Data[0].(VectorIndexStatus); ok && st.State == "disabled" {
			emittedDisabled = true
		}
	}
	if !emittedDisabled {
		t.Error("the disabled arm must emit a vector_index:status snapshot with state \"disabled\"")
	}
}

// Missing artifacts settle the current launch as unavailable, not disabled.
func TestVectorIndexLauncher_MissingModelsSettlesStatus(t *testing.T) {
	recorder := &launcherEmitRecorder{}
	api, log := newLauncherAPI(t, newEnabledConfig(false), recorder)
	// Empty agent dir: resolveModelPath finds no model files next to the
	// test binary (there is no app bundle) nor under the agent dir.
	l := NewVectorIndexLauncher(api, t.TempDir(), log, VectorIndexLauncherDeps{Emit: recorder.emit})

	vr := api.Lifecycle().VectorRoots()
	before := vr.changeStatusFocus(t.TempDir())
	epoch := l.epoch.Add(1)
	l.runVectorIndexInit(epoch, make(chan struct{}))

	if st := api.GetVectorIndexStatus(); st.State != "unavailable" || st.ErrorKind != "fatal" || st.FocusGeneration <= before {
		t.Fatalf("current launch failure not visible to status RPC: %+v", st)
	}
	if vr.Disabled() {
		t.Error("missing model files must NOT park the registry (that is the enabled=false state)")
	}
	if !vr.FactoryReady() {
		t.Error("missing artifacts must settle readiness without a factory")
	}

	foundUnavailable := false
	for _, ev := range recorder.snapshot() {
		if ev.Name != "vector_index:status" || len(ev.Data) == 0 {
			continue
		}
		if m, ok := ev.Data[0].(map[string]any); ok {
			if avail, isBool := m["available"].(bool); isBool && !avail {
				foundUnavailable = true
			}
		}
	}
	if !foundUnavailable {
		t.Error("the missing-models arm must emit an available:false status")
	}
}

// TestVectorIndexLauncher_WireIfCurrentSuperseded pins the epochal guard:
// only the CURRENT epoch may wire its factory into the registry. A disable
// (applyEnabledChange(false)) or a newer launch bumps the epoch, and the
// stale launch's wiring attempt is refused atomically — the registry keeps
// whatever the newer state installed instead of being resurrected.
func TestVectorIndexLauncher_WireIfCurrentSuperseded(t *testing.T) {
	recorder := &launcherEmitRecorder{}
	api, log := newLauncherAPI(t, newEnabledConfig(false), recorder)
	l := NewVectorIndexLauncher(api, t.TempDir(), log, VectorIndexLauncherDeps{Emit: recorder.emit})

	// Mimic launch()'s epoch assignment without running the init body.
	l.mu.Lock()
	epoch := l.epoch.Add(1)
	l.mu.Unlock()

	// errLauncherProbe marks the probe factory so a test that accidentally
	// builds a manager through it fails loudly instead of constructing a real
	// vectorindex.Manager.
	errLauncherProbe := errors.New("launcher probe factory must never be invoked")
	noopFactory := func() (*vectorindex.Manager, error) { return nil, errLauncherProbe }
	ready := make(chan struct{})
	closeEmbedder := func() error { return nil }

	// Current epoch: wiring succeeds and the registry can build managers.
	if !l.wireIfCurrent(epoch, noopFactory, ready, closeEmbedder) {
		t.Fatal("the current epoch must wire successfully")
	}
	vr := api.Lifecycle().VectorRoots()
	if !vr.FactoryReady() {
		t.Fatal("precondition: registry wired by the current epoch")
	}

	// Disable-side invalidation: the hook bumps the epoch; the STALE launch
	// must lose its wiring race and never reach the registry again.
	l.applyEnabledChange(false)
	if l.wireIfCurrent(epoch, noopFactory, ready, closeEmbedder) {
		t.Error("a stale epoch must not wire (disable or a newer launch superseded it)")
	}

	// A NEW launch (fresh epoch) wires again — the restart path.
	l.mu.Lock()
	nextEpoch := l.epoch.Add(1)
	l.mu.Unlock()
	if !l.wireIfCurrent(nextEpoch, noopFactory, ready, closeEmbedder) {
		t.Error("the fresh epoch must wire successfully")
	}
}

// TestVectorLauncher_DisableBumpSerializesWithWiring pins the ordering half
// of the epoch contract: the disable-side bump takes mu, so it can never
// land between wireIfCurrent's epoch check and SetVectorRootsFactory — the
// interleave where a lock-free bump wins that race and the Disable that
// follows the hook then watches the stale factory wire itself back in (and
// clear the disabled flag). Holding mu and asserting the bump does not
// complete is the direct probe: a lock-free Add would sail straight through;
// the 1 s watchdog is a bounded hang detector (the happy path never waits
// it out — the goroutine is either blocked on mu or already failed the
// assertion).
func TestVectorLauncher_DisableBumpSerializesWithWiring(t *testing.T) {
	recorder := &launcherEmitRecorder{}
	api, log := newLauncherAPI(t, newEnabledConfig(false), recorder)
	l := NewVectorIndexLauncher(api, t.TempDir(), log, VectorIndexLauncherDeps{Emit: recorder.emit})

	l.mu.Lock()
	done := make(chan struct{})
	go func() {
		l.applyEnabledChange(false)
		close(done)
	}()
	select {
	case <-done:
		// Unlock before Fatal: Goexit skips a deferred unlock, and the
		// spawned goroutine would stay blocked on mu for the rest of the
		// (already failing) run.
		l.mu.Unlock()
		t.Fatal("the disable-side epoch bump completed without taking mu — the disable-vs-wiring ordering is broken")
	case <-time.After(1 * time.Second):
		// Blocked on mu, as the contract requires.
		l.mu.Unlock()
	}
	// Join: with mu released the blocked bump completes and closes done.
	<-done
}

// TestSwappedEmbedderInfo_DropsStaleInstanceVerdicts pins the swap hook's
// staleness contract: CUDAVerified/OVDevice describe the instance their probe
// ran on, so a CPU-fallback restart must not keep advertising
// cuda_verified=true (or ov_device="gpu") against the CPU-running successor,
// and a restart that recovers the requested provider retires the old
// fallback text. swappedEmbedderInfo itself carries no probe — the re-probe
// is a second, separate write in the hook — so the derived info reads the
// verdicts as "unverified": the honest value for an unprobed instance.
func TestSwappedEmbedderInfo_DropsStaleInstanceVerdicts(t *testing.T) {
	verified := true
	base := VectorEmbedderInfo{
		EffectiveProvider: testProviderRequested,
		RequestedProvider: config.VectorIndexProviderCUDA,
		FallbackReason:    "",
		CUDAVerified:      &verified,
		OVDevice:          "gpu",
		DeviceID:          1,
	}

	// CPU-fallback swap: verdicts dropped, restart fallback recorded,
	// requested/device facts preserved.
	cpu := swappedEmbedderInfo(base, config.VectorIndexProviderCUDA, testProviderCPU)
	if cpu.EffectiveProvider != testProviderCPU {
		t.Errorf("effective = %q, want cpu", cpu.EffectiveProvider)
	}
	if cpu.CUDAVerified != nil {
		t.Errorf("CUDAVerified = %v after a CPU swap, want nil (the probe described the retired instance)", *cpu.CUDAVerified)
	}
	if cpu.OVDevice != "" {
		t.Errorf("OVDevice = %q after a CPU swap, want empty (the probe described the retired instance)", cpu.OVDevice)
	}
	if cpu.FallbackReason == "" {
		t.Error("a CPU swap under a hardware request must record the restart fallback reason")
	}
	if cpu.RequestedProvider != config.VectorIndexProviderCUDA || cpu.DeviceID != 1 {
		t.Errorf("requested/device facts must survive the swap: %+v", cpu)
	}

	// Requested provider recovered: the old fallback text retires.
	recovered := swappedEmbedderInfo(cpu, config.VectorIndexProviderCUDA, testProviderRequested)
	if recovered.FallbackReason != "" {
		t.Errorf("FallbackReason = %q after recovering the requested provider, want empty", recovered.FallbackReason)
	}
	if recovered.EffectiveProvider != testProviderRequested {
		t.Errorf("effective = %q, want the requested provider", recovered.EffectiveProvider)
	}
	if recovered.CUDAVerified != nil || recovered.OVDevice != "" {
		t.Errorf("a hardware swap without its probe yet must read unverified, got %+v", recovered)
	}

	// A CPU swap under a CPU request is no fallback: the reason stays as it
	// was (empty for a plain CPU setup).
	plainCPU := swappedEmbedderInfo(VectorEmbedderInfo{RequestedProvider: config.VectorIndexProviderCPU}, config.VectorIndexProviderCPU, testProviderCPU)
	if plainCPU.FallbackReason != "" {
		t.Errorf("FallbackReason = %q for cpu→cpu, want empty", plainCPU.FallbackReason)
	}
}
