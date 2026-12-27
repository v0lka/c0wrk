package providerauth

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/backend/config"
)

// The per-instance storage contract: one SecretStore key and one
// region-rejection marker per typed instance, with the pre-instances
// artifacts (the shared keychain record and the shared rejection marker)
// inherited by the provider's default instance only.

// mustSecretKey resolves the profile's SecretStore key for tests, failing
// the test on a name-contract violation (the fail-closed re-check).
func mustSecretKey(t *testing.T, p Profile) string {
	t.Helper()
	key, err := p.secretKey()
	if err != nil {
		t.Fatalf("secretKey: %v", err)
	}
	return key
}

func TestProfileSecretKey_InstanceScoped(t *testing.T) {
	legacy := ChatGPT()
	key, err := legacy.secretKey()
	if err != nil {
		t.Fatalf("legacy secretKey: %v", err)
	}
	if got, want := key, "providerauth:chatgpt"; got != want {
		t.Errorf("legacy secretKey = %q, want %q", got, want)
	}
	if got, want := legacy.legacySecretKey(), "providerauth:chatgpt"; got != want {
		t.Errorf("legacySecretKey = %q, want %q", got, want)
	}
	scoped := KimiForRegion(KimiRegionMainlandCN)
	scoped.Instance = "work"
	key, err = scoped.secretKey()
	if err != nil {
		t.Fatalf("instance secretKey: %v", err)
	}
	if got, want := key, "providerauth:kimi:work"; got != want {
		t.Errorf("instance secretKey = %q, want %q", got, want)
	}
	invalid := ChatGPT()
	invalid.Instance = "1bad name"
	if _, err := invalid.secretKey(); err == nil {
		t.Error("an instance name violating the name contract must fail secretKey closed")
	}
	if got, want := scoped.legacySecretKey(), "providerauth:kimi"; got != want {
		t.Errorf("instance legacySecretKey = %q, want %q", got, want)
	}
	if scoped.legacyInstance() {
		t.Error("instance \"work\" must not count as the provider's legacy instance")
	}
	if legacy.legacyInstance() {
		t.Error("an unbound profile is not an instance and must not claim the legacy inheritance path")
	}
	defaultInstance := ChatGPT()
	defaultInstance.Instance = defaultInstance.ProviderID
	if !defaultInstance.legacyInstance() {
		t.Error("the provider's default instance (instance name = provider id) is the legacy heir")
	}
}

// TestTokenManager_MigratesLegacyKeychainRecordIntoDefaultInstance pins the
// upgrade path: the pre-instances keychain record moves into the default
// instance's scoped key on the first restore (copy + delete), and no other
// instance ever inherits it.
func TestTokenManager_MigratesLegacyKeychainRecordIntoDefaultInstance(t *testing.T) {
	issuer := newManagerIssuer(t, "")
	const legacyKey = "providerauth:chatgpt-test"
	seed := `{"version":2,"provider":"chatgpt-test","refresh_token":"rt-1","identity":{"email":"dev@example.com"}}`

	t.Run("default instance inherits the legacy record", func(t *testing.T) {
		store := NewMemorySecretStore()
		if err := store.Set(legacyKey, seed); err != nil {
			t.Fatal(err)
		}
		profile := testProfile(issuer.URL, 0)
		profile.Instance = profile.ProviderID // the default instance is the heir
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, HTTPClient: issuer.Client(),
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if !m.Status().SignedIn {
			t.Fatal("the migrated record did not restore the account")
		}
		migrated, err := store.Get(legacyKey + ":" + profile.ProviderID)
		if err != nil {
			t.Fatalf("the migrated record is missing: %v", err)
		}
		if migrated != seed {
			t.Errorf("migrated record = %q, want the verbatim seed", migrated)
		}
		if _, err := store.Get(legacyKey); !errors.Is(err, ErrSecretNotFound) {
			t.Errorf("legacy record err = %v, want ErrSecretNotFound after the migration", err)
		}
	})

	t.Run("a non-default instance never inherits the legacy record", func(t *testing.T) {
		store := NewMemorySecretStore()
		if err := store.Set(legacyKey, seed); err != nil {
			t.Fatal(err)
		}
		profile := testProfile(issuer.URL, 0)
		profile.Instance = "work"
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, HTTPClient: issuer.Client(),
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn {
			t.Fatal("a non-default instance restored the legacy record")
		}
		if _, err := store.Get(legacyKey); err != nil {
			t.Errorf("legacy record err = %v, want it left in place for the default instance", err)
		}
	})

	t.Run("a leftover legacy copy is cleaned up once the scoped record exists", func(t *testing.T) {
		store := NewMemorySecretStore()
		profile := testProfile(issuer.URL, 0)
		profile.Instance = profile.ProviderID
		scopedKey, err := profile.secretKey()
		if err != nil {
			t.Fatalf("secretKey: %v", err)
		}
		fresh := `{"version":2,"provider":"chatgpt-test","refresh_token":"rt-2"}`
		if err := store.Set(scopedKey, fresh); err != nil {
			t.Fatal(err)
		}
		if err := store.Set(legacyKey, seed); err != nil {
			t.Fatal(err)
		}
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, HTTPClient: issuer.Client(),
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if got, err := store.Get(scopedKey); err != nil || got != fresh {
			t.Errorf("scoped record = %q (%v), want the fresh sign-in's verbatim record", got, err)
		}
		if _, err := store.Get(legacyKey); !errors.Is(err, ErrSecretNotFound) {
			t.Errorf("stale legacy copy err = %v, want ErrSecretNotFound", err)
		}
		if !m.Status().SignedIn {
			t.Errorf("status = %+v, want the fresh scoped record restored", m.Status())
		}
	})
}

// TestKimiRegionRejectionMarker_PerInstance pins the marker's per-instance
// scoping: a region mismatch writes and clears the instance-scoped marker,
// the pre-instances shared marker is consumed (and removed) by the default
// instance only, and one instance's marker never fires for another.
func TestKimiRegionRejectionMarker_PerInstance(t *testing.T) {
	const globalSeed = `{"version":2,"provider":"kimi","refresh_token":"rt-global","region":"global"}`

	t.Run("a region mismatch writes the instance-scoped marker", func(t *testing.T) {
		agentDir := t.TempDir()
		store := NewMemorySecretStore()
		if err := store.Set("providerauth:kimi:kimi", globalSeed); err != nil {
			t.Fatal(err)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "kimi"
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn {
			t.Fatal("mismatched regional credential restored")
		}
		if !containsAll(m.LoadWarning(), "region", "sign in again") {
			t.Errorf("load warning = %q", m.LoadWarning())
		}
		if _, rejected, err := readRegionRejection(agentDir, "kimi"); err != nil || !rejected {
			t.Errorf("instance marker read = (rejected %v, err %v), want the rejection recorded", rejected, err)
		}
		if _, rejected, err := readRegionRejection(agentDir, ""); err != nil || rejected {
			t.Errorf("legacy marker read = (rejected %v, err %v), want no legacy-path write", rejected, err)
		}

		// The marker fires for this instance regardless of the selected
		// region until the next sign-in (or a sign-out) clears it.
		profile2 := KimiForRegion(KimiRegionGlobal)
		profile2.Instance = "kimi"
		m2, err := NewTokenManager(ManagerConfig{
			Profile: profile2, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager (global region): %v", err)
		}
		if m2.Status().SignedIn || !containsAll(m2.LoadWarning(), "rejected") {
			t.Errorf("post-mismatch restore = (signed in %v, warning %q)", m2.Status().SignedIn, m2.LoadWarning())
		}

		// Sign-out clears the marker with the credential.
		if err := m2.SignOut(); err != nil {
			t.Fatalf("SignOut: %v", err)
		}
		if _, rejected, err := readRegionRejection(agentDir, "kimi"); err != nil || rejected {
			t.Errorf("marker after sign-out = (rejected %v, err %v), want it cleared", rejected, err)
		}
	})

	t.Run("one instance's marker never fires for another", func(t *testing.T) {
		agentDir := t.TempDir()
		store := NewMemorySecretStore()
		if err := store.Set("providerauth:kimi:work", globalSeed); err != nil {
			t.Fatal(err)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "work"
		if _, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		}); err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		other := KimiForRegion(KimiRegionGlobal)
		other.Instance = "kimi"
		if err := store.Set("providerauth:kimi:kimi", globalSeed); err != nil {
			t.Fatal(err)
		}
		m, err := NewTokenManager(ManagerConfig{
			Profile: other, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if !m.Status().SignedIn || m.LoadWarning() != "" {
			t.Errorf("status = (signed in %v, warning %q), want instance \"kimi\" untouched by \"work\"'s rejection",
				m.Status().SignedIn, m.LoadWarning())
		}
	})

	t.Run("the pre-instances shared marker is consumed by the default instance only", func(t *testing.T) {
		agentDir := t.TempDir()
		store := NewMemorySecretStore()
		if err := store.Set("providerauth:kimi", globalSeed); err != nil {
			t.Fatal(err)
		}
		if err := writeRegionRejection(agentDir, "", KimiRegionGlobal); err != nil {
			t.Fatal(err)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "kimi"
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn || !containsAll(m.LoadWarning(), "rejected") {
			t.Errorf("status = (signed in %v, warning %q), want the legacy rejection consumed", m.Status().SignedIn, m.LoadWarning())
		}
		if _, err := os.Stat(config.KimiAuthRegionRejectionPath(agentDir)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("legacy marker stat err = %v, want it removed once consumed", err)
		}
		for _, key := range []string{"providerauth:kimi", "providerauth:kimi:kimi"} {
			if _, err := store.Get(key); !errors.Is(err, ErrSecretNotFound) {
				t.Errorf("keychain %q err = %v, want ErrSecretNotFound (rejection cleared the migrated credential)", key, err)
			}
		}

		// A non-default instance ignores the legacy artifacts entirely.
		other := KimiForRegion(KimiRegionMainlandCN)
		other.Instance = "work"
		if err := store.Set("providerauth:kimi", globalSeed); err != nil {
			t.Fatal(err)
		}
		if err := writeRegionRejection(agentDir, "", KimiRegionGlobal); err != nil {
			t.Fatal(err)
		}
		m2, err := NewTokenManager(ManagerConfig{
			Profile: other, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		if err != nil {
			t.Fatalf("NewTokenManager (non-default): %v", err)
		}
		if m2.Status().SignedIn || m2.LoadWarning() != "" {
			t.Errorf("status = (signed in %v, warning %q), want a clean signed-out start for a non-default instance",
				m2.Status().SignedIn, m2.LoadWarning())
		}
	})
}

func containsAll(s string, subs ...string) bool {
	for _, sub := range subs {
		if !strings.Contains(s, sub) {
			return false
		}
	}
	return true
}

// TestRegionRejectionPath_FailsClosedOnInvalidInstance pins the guard on the
// region-rejection filename: the instance segment feeds a path, so an invalid
// name must fail every marker operation with an error — and write nothing —
// instead of reaching the filesystem.
func TestRegionRejectionPath_FailsClosedOnInvalidInstance(t *testing.T) {
	invalid := []string{
		"../evil",   // traversal
		"..",        // traversal
		"a/b",       // separator
		".hidden",   // leading dot
		"1st",       // leading digit
		"-dash",     // leading dash
		"has space", // forbidden character
		"has.dot",   // forbidden character
		"región",    // non-ASCII
	}
	for _, name := range invalid {
		t.Run(name, func(t *testing.T) {
			agentDir := t.TempDir()
			_, pathErr := regionRejectionPath(agentDir, name)
			if pathErr == nil {
				t.Fatalf("regionRejectionPath(%q) succeeded, want an error", name)
			}
			if !containsAll(pathErr.Error(), name) {
				t.Errorf("regionRejectionPath(%q) error = %q, want it to name the offending instance", name, pathErr)
			}
			if err := writeRegionRejection(agentDir, name, KimiRegionGlobal); err == nil {
				t.Errorf("writeRegionRejection(%q) succeeded, want a fail-closed error", name)
			}
			if _, _, err := readRegionRejection(agentDir, name); err == nil {
				t.Errorf("readRegionRejection(%q) succeeded, want a fail-closed error", name)
			}
			if err := clearRegionRejection(agentDir, name); err == nil {
				t.Errorf("clearRegionRejection(%q) succeeded, want a fail-closed error", name)
			}
			entries, err := os.ReadDir(agentDir)
			if err != nil {
				t.Fatalf("ReadDir(agentDir): %v", err)
			}
			if len(entries) != 0 {
				t.Errorf("agentDir = %v, want no marker written for an invalid instance", entries)
			}
		})
	}

	t.Run("valid names still resolve", func(t *testing.T) {
		agentDir := t.TempDir()
		path, err := regionRejectionPath(agentDir, "work-1")
		if err != nil {
			t.Fatalf("regionRejectionPath(valid): %v", err)
		}
		want, err := config.KimiAuthRegionInstanceRejectionPath(agentDir, "work-1")
		if err != nil {
			t.Fatalf("KimiAuthRegionInstanceRejectionPath(valid): %v", err)
		}
		if path != want {
			t.Errorf("regionRejectionPath(valid) = %q, want %q", path, want)
		}
		if err := writeRegionRejection(agentDir, "work-1", KimiRegionGlobal); err != nil {
			t.Fatalf("writeRegionRejection(valid): %v", err)
		}
		if region, rejected, err := readRegionRejection(agentDir, "work-1"); err != nil || !rejected || region != KimiRegionGlobal {
			t.Errorf("readRegionRejection(valid) = (%q, %v, %v), want the written region", region, rejected, err)
		}
	})
}

// TestTokenManager_CorruptRegionRejectionMarkerDegradesToSignedOut pins the
// recoverable-in-app contract for an unusable advisory marker: a truncated
// or region-less marker (a crash mid-write leaves exactly such a file — the
// marker is written non-atomically during restore) must NOT fail
// construction — that would brick every auth RPC behind a hand-delete of
// the file — but degrade fail-closed: signed out, the stored credential
// cleared, the corruption named in the load warning. A valid marker keeps
// forcing the sign-in (unchanged), and a non-corrupt marker error (the
// invalid-instance-name fail-closed path guard) still fails construction.
func TestTokenManager_CorruptRegionRejectionMarkerDegradesToSignedOut(t *testing.T) {
	// A credential whose region MATCHES the selected one: without a marker
	// the manager restores signed in, so the corrupt-marker sign-out below
	// is the marker's doing, not a region mismatch.
	seed := `{"version":2,"provider":"kimi","region":"mainland_cn","refresh_token":"rt-1","identity":{"email":"dev@example.com"}}`

	newManager := func(t *testing.T, agentDir, instance, marker string) (*TokenManager, *MemorySecretStore, error) {
		t.Helper()
		store := NewMemorySecretStore()
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = instance
		if instance != "" {
			// An invalid instance name cannot seed a credential (the name
			// contract fails the key derivation first); the
			// construction-failure subtest below relies on the fail-closed
			// paths further down instead.
			if key, kerr := profile.secretKey(); kerr == nil {
				if err := store.Set(key, seed); err != nil {
					t.Fatal(err)
				}
			}
		}
		if marker != "" {
			path, err := regionRejectionPath(agentDir, instance)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(marker), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		m, err := NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, AgentDir: agentDir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
		return m, store, err
	}

	t.Run("truncated json marker", func(t *testing.T) {
		dir := t.TempDir()
		m, store, err := newManager(t, dir, "kimi", `{"regi`)
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn {
			t.Error("status is signed in; a corrupt marker must sign the manager out")
		}
		w := m.LoadWarning()
		if !strings.Contains(w, "corrupt") || !strings.Contains(w, "sign in again") {
			t.Errorf("LoadWarning = %q, want the corruption named with the sign-in remediation", w)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "kimi"
		if _, err := store.Get(mustSecretKey(t, profile)); !errors.Is(err, ErrSecretNotFound) {
			t.Errorf("credential behind the corrupt marker err = %v, want ErrSecretNotFound (the interrupted rejection completes)", err)
		}
	})

	t.Run("region-less marker", func(t *testing.T) {
		dir := t.TempDir()
		m, store, err := newManager(t, dir, "kimi", `{}`)
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn {
			t.Error("status is signed in; a corrupt marker must sign the manager out")
		}
		if w := m.LoadWarning(); !strings.Contains(w, "corrupt") {
			t.Errorf("LoadWarning = %q, want the corruption named", w)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "kimi"
		if _, err := store.Get(mustSecretKey(t, profile)); !errors.Is(err, ErrSecretNotFound) {
			t.Errorf("credential behind the corrupt marker err = %v, want ErrSecretNotFound", err)
		}
	})

	t.Run("valid marker still forces the sign-in", func(t *testing.T) {
		dir := t.TempDir()
		m, store, err := newManager(t, dir, "kimi", `{"region":"global"}`)
		if err != nil {
			t.Fatalf("NewTokenManager: %v", err)
		}
		if m.Status().SignedIn {
			t.Error("status is signed in; a region-rejected credential must stay signed out")
		}
		if w := m.LoadWarning(); !strings.Contains(w, "were rejected") || strings.Contains(w, "corrupt") {
			t.Errorf("LoadWarning = %q, want the rejection wording and no corruption claim", w)
		}
		profile := KimiForRegion(KimiRegionMainlandCN)
		profile.Instance = "kimi"
		if _, err := store.Get(mustSecretKey(t, profile)); !errors.Is(err, ErrSecretNotFound) {
			t.Errorf("region-rejected credential err = %v, want ErrSecretNotFound", err)
		}
	})

	t.Run("non-corrupt marker error still fails construction", func(t *testing.T) {
		dir := t.TempDir()
		m, _, err := newManager(t, dir, "../evil", "")
		if err == nil || m != nil {
			t.Fatal("NewTokenManager succeeded for an invalid instance name; the fail-closed path guard must keep failing construction")
		}
	})
}

// TestTokenManager_CorruptLegacyRegionRejectionMarkerSignsOutOnce pins the
// no-loop contract for the PRE-INSTANCES SHARED marker the provider's
// default instance inherits: a corrupt legacy file signs the manager out
// fail-closed (the interrupted rejection completes, the corruption is named)
// AND removes the poison itself — unlike the scoped path, which persist and
// SignOut clear on their own, nothing else ever deletes the shared file, so
// a re-sign-in must survive the next restart instead of being undone by the
// same marker again.
// TestTokenManager_SignOutCleanupFailureLeavesManagerSignedOut pins the
// sign-out ordering: the keychain delete lands first and the in-memory
// state clears BEFORE the region-rejection marker cleanup, so a failing
// cleanup reports its error but cannot leave a signed-in manager whose
// next refresh would resurrect the deleted record through a re-persist —
// the residue is the marker file only, finished by a retried sign-out.
func TestTokenManager_SignOutCleanupFailureLeavesManagerSignedOut(t *testing.T) {
	agentDir := t.TempDir()
	store := NewMemorySecretStore()
	if err := store.Set("providerauth:kimi:kimi", `{"version":2,"provider":"kimi","refresh_token":"rt-global","region":"global"}`); err != nil {
		t.Fatal(err)
	}
	profile := KimiForRegion(KimiRegionGlobal)
	profile.Instance = "kimi"
	m, err := NewTokenManager(ManagerConfig{
		Profile: profile, Store: store, AgentDir: agentDir,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
	})
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	if !m.Status().SignedIn {
		t.Fatal("the matched regional credential failed to restore")
	}

	// A non-empty directory at the marker path makes the cleanup's
	// os.Remove fail deterministically; the matched seed wrote no marker,
	// so nothing else occupies the path.
	markerPath, err := config.KimiAuthRegionInstanceRejectionPath(agentDir, "kimi")
	if err != nil {
		t.Fatalf("KimiAuthRegionInstanceRejectionPath: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(markerPath, "stub"), 0o700); err != nil {
		t.Fatal(err)
	}

	if err := m.SignOut(); err == nil {
		t.Fatal("SignOut with a failing marker cleanup must report the error")
	}
	if st := m.Status(); st.SignedIn {
		t.Fatalf("status after the failed-cleanup sign-out = %+v, want signed out", st)
	}
	if _, err := store.Get("providerauth:kimi:kimi"); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("stored secret after sign-out err = %v, want ErrSecretNotFound", err)
	}

	// Clearing the obstruction lets a retried sign-out finish the cleanup.
	if err := os.RemoveAll(markerPath); err != nil {
		t.Fatal(err)
	}
	if err := m.SignOut(); err != nil {
		t.Fatalf("retried SignOut: %v", err)
	}
}

func TestTokenManager_CorruptLegacyRegionRejectionMarkerSignsOutOnce(t *testing.T) {
	// A credential whose region MATCHES the selected one: without a marker
	// the manager restores signed in, so the sign-out below is the corrupt
	// legacy marker's doing, not a region mismatch.
	seed := `{"version":2,"provider":"kimi","region":"mainland_cn","refresh_token":"rt-1","identity":{"email":"dev@example.com"}}`
	dir := t.TempDir()
	store := NewMemorySecretStore()
	profile := KimiForRegion(KimiRegionMainlandCN)
	profile.Instance = profile.ProviderID
	if err := store.Set(mustSecretKey(t, profile), seed); err != nil {
		t.Fatal(err)
	}
	legacyPath, err := regionRejectionPath(dir, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPath, []byte(`{"regi`), 0o600); err != nil {
		t.Fatal(err)
	}

	newManager := func() (*TokenManager, error) {
		return NewTokenManager(ManagerConfig{
			Profile: profile, Store: store, AgentDir: dir,
			Logger: slog.New(slog.NewTextHandler(io.Discard, nil)), Now: newManualClock().Now,
		})
	}

	m, err := newManager()
	if err != nil {
		t.Fatalf("NewTokenManager: %v", err)
	}
	if m.Status().SignedIn {
		t.Error("status is signed in; a corrupt legacy marker must sign the manager out")
	}
	if w := m.LoadWarning(); !strings.Contains(w, "corrupt") || !strings.Contains(w, "sign in again") {
		t.Errorf("LoadWarning = %q, want the corruption named with the sign-in remediation", w)
	}
	if _, err := store.Get(mustSecretKey(t, profile)); !errors.Is(err, ErrSecretNotFound) {
		t.Errorf("credential behind the corrupt legacy marker err = %v, want ErrSecretNotFound (the interrupted rejection completes)", err)
	}
	if _, rejected, err := readRegionRejection(dir, ""); err != nil || rejected {
		t.Errorf("legacy marker after load = (rejected %v, err %v), want the corrupt file removed", rejected, err)
	}

	// The operator signs in again (the persisted credential lands in the
	// same keychain the manager reads): the next restore must be clean.
	// This is the pin that fails for as long as the corrupt shared file
	// survives — the pre-fix loop signed the fresh credential out here.
	if err := store.Set(mustSecretKey(t, profile), seed); err != nil {
		t.Fatal(err)
	}
	m2, err := newManager()
	if err != nil {
		t.Fatalf("NewTokenManager after re-sign-in: %v", err)
	}
	if !m2.Status().SignedIn {
		t.Error("status is signed out after re-sign-in; the corrupt legacy marker must not fire twice")
	}
	if w := m2.LoadWarning(); w != "" {
		t.Errorf("LoadWarning after re-sign-in = %q, want empty", w)
	}
}
