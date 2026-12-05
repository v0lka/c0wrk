package embeddedllm

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestMTPLXRuntimeOnlyUpgradeKeepsVerifiedPack(t *testing.T) {
	installer, _, layout, files, _ := mlxFlowFixture(t)
	ctx := t.Context()
	packDir, err := layout.MLXPackDir()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(packDir, 0o750); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"model.safetensors", "config.json"} {
		if err := os.WriteFile(filepath.Join(packDir, name), files[name], 0o640); err != nil {
			t.Fatal(err)
		}
	}
	weight := filepath.Join(packDir, "model.safetensors")
	before, err := os.Stat(weight)
	if err != nil {
		t.Fatal(err)
	}
	legacyPython, err := MLXServerPythonPath(filepath.Join(layout.RuntimesRoot, "mtplx-2.12.2"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(legacyPython), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacyPython, []byte("legacy interpreter"), 0o750); err != nil {
		t.Fatal(err)
	}
	manifestPath, err := layout.ManifestPath()
	if err != nil {
		t.Fatal(err)
	}
	legacy := Manifest{Engine: EngineMTPLX, RuntimeVersion: "2.12.2", PythonVersion: "3.12.15",
		Port: 41977, ModelFile: packDir, ContextSize: 20480}
	if err := writeManifest(manifestPath, legacy, discardLogger()); err != nil {
		t.Fatal(err)
	}
	m, err := ReadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	srv := NewServer(layout, discardLogger())
	launch, err := srv.launchSpec(ctx, m, m.Port)
	if err != nil || launch.Spec.ServerBinary != legacyPython {
		t.Fatalf("legacy launchSpec = %q, %v; want %q", launch.Spec.ServerBinary, err, legacyPython)
	}
	m.RuntimePinSet = "../" + currentMLXRuntimePinSet
	if _, err := srv.launchSpec(ctx, m, m.Port); !errors.Is(err, ErrLaunchSpecInvalid) {
		t.Errorf("launchSpec with malformed identity error = %v, want ErrLaunchSpecInvalid", err)
	}

	if err := installer.RemoveWithScope(ctx, RemoveRuntime); err != nil {
		t.Fatalf("RemoveWithScope(runtime): %v", err)
	}
	if pathExists(legacyPython) {
		t.Error("runtime-only removal left the legacy interpreter")
	}
	if _, err := ReadManifest(manifestPath); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("ReadManifest after runtime removal = %v, want ErrNotInstalled", err)
	}
	assets, err := mlxProvisionAssets(PlatformDarwinARM64)
	if err != nil {
		t.Fatal(err)
	}
	engine, _ := splitMLXAssets(assets)
	installer.Downloader.FreeSpace = func(string) (int64, error) {
		return RequiredFreeBytes(TotalBytes(engine)) + mlxProvisionHeadroomBytes, nil
	}
	report, err := installer.Install(ctx, InstallOptions{
		Engine: EngineMTPLX, Platform: PlatformDarwinARM64,
		Progress: func(p Progress) {
			if p.Component == ComponentMLXPack && p.Stage == StageDownloading {
				t.Error("Install attempted to download an unchanged pack")
			}
		},
	})
	if err != nil {
		t.Fatalf("Install after runtime-only removal: %v", err)
	}
	after, err := os.Stat(weight)
	if err != nil || !os.SameFile(before, after) {
		t.Fatalf("weight after reinstall = %v, %v; want the original file", after, err)
	}
	m, err = ReadManifest(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	if m.RuntimePinSet != currentMLXRuntimePinSet || m.PythonVersion != "3.12.16" {
		t.Errorf("reinstalled identity = %q, Python %q; want %q, Python 3.12.16", m.RuntimePinSet, m.PythonVersion, currentMLXRuntimePinSet)
	}
	launch, err = srv.launchSpec(ctx, m, m.Port)
	if err != nil || launch.Spec.ServerBinary != report.ServerBinary || launch.Spec.ServerBinary == legacyPython {
		t.Fatalf("launchSpec after reinstall = %q, %v; want new interpreter %q", launch.Spec.ServerBinary, err, report.ServerBinary)
	}
}

func TestMTPLXReinstallRejectsCorruptCachedPack(t *testing.T) {
	installer, _, _, files, _ := mlxFlowFixture(t)
	opts := InstallOptions{Engine: EngineMTPLX, Platform: PlatformDarwinARM64}
	report, err := installer.Install(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}
	const name = "config.json"
	file := filepath.Join(report.ModelFile, name)
	if err := os.WriteFile(file, bytes.Repeat([]byte("x"), len(files[name])), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := installer.Install(t.Context(), opts); err != nil {
		t.Fatalf("Install with corrupt cached pack: %v", err)
	}
	got, err := os.ReadFile(file)
	if err != nil || !bytes.Equal(got, files[name]) {
		t.Fatalf("reinstalled %s = %q, %v; want verified bytes %q", name, got, err, files[name])
	}
}
