package sdd_test

import (
	"maps"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/v0lka/c0wrk/core/sdd"
)

func TestProbeSignatures_Builtins(t *testing.T) {
	catalog, err := sdd.BuiltinDefinitions()
	if err != nil {
		t.Fatal(err)
	}
	const (
		meta         = "specs/META.md"
		index        = "specs/INDEX.md"
		feature      = "specs/001-feature/spec.md"
		constitution = ".specify/memory/constitution.md"
		capability   = "openspec/specs/auth/spec.md"
	)
	for _, tc := range []struct {
		name  string
		files []string
		dirs  []string
		want  []string
	}{
		{name: "shared roots", dirs: []string{"specs", ".specify", "openspec/specs"}},
		{name: "meta only", files: []string{meta}},
		{name: "index only", files: []string{index}},
		{name: "vibespec", files: []string{meta, index}, want: []string{"vibespec"}},
		{name: "spec kit feature only", files: []string{feature}},
		{name: "spec kit artifact only", files: []string{constitution}},
		{name: "unlisted specify artifact", files: []string{feature, ".specify/unrelated.md"}},
		{name: "artifact directory", files: []string{feature}, dirs: []string{constitution}},
		{name: "spec kit", files: []string{feature, constitution}, want: []string{"spec-kit"}},
		{name: "spec kit alternative", files: []string{feature, ".specify/templates/spec-template.md"}, want: []string{"spec-kit"}},
		{name: "spec kit active feature pointer", files: []string{feature, ".specify/feature.json"}, want: []string{"spec-kit"}},
		{name: "openspec config only", files: []string{"openspec/config.yaml"}},
		{name: "openspec artifact directory", dirs: []string{capability}},
		{name: "openspec unrelated change file", files: []string{"openspec/changes/auth/spec.md"}},
		{name: "openspec before first archive", files: []string{"openspec/changes/auth/proposal.md"}, want: []string{"openspec"}},
		{name: "openspec archived change only", files: []string{"openspec/changes/archive/2026-01-01-auth/proposal.md"}, want: []string{"openspec"}},
		{name: "too deep", files: []string{"openspec/specs/group/auth/spec.md"}},
		{name: "openspec", files: []string{capability}, want: []string{"openspec"}},
		{name: "multiple layouts", files: []string{meta, index, feature, constitution, capability}, want: []string{"vibespec", "spec-kit", "openspec"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			workspace := t.TempDir()
			for _, file := range tc.files {
				writeDefsFile(t, filepath.Join(workspace, file), "")
			}
			for _, dir := range tc.dirs {
				if err := os.MkdirAll(filepath.Join(workspace, dir), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			want := make(map[string]bool)
			for _, id := range tc.want {
				want[id] = true
			}
			if got := sdd.ProbeSignatures(workspace, catalog); !maps.Equal(got, want) {
				t.Errorf("ProbeSignatures() = %v, want %v", got, want)
			}
		})
	}
}

func TestProbeSignatures_Operator(t *testing.T) {
	workspace := t.TempDir()
	projectDoc := signatureDoc("    all_of: [demo/index.md, 'demo/*/nested/stamp.md']\n    any_of: [demo/local.yml, demo/shared.yml]\n")
	globalDoc := mutate(signatureDoc("    any_of: [demo/local.yml]\n"), "id: demo", "id: local-format")
	legacyDoc := mutate(minimalDoc, "id: demo", "id: legacy")
	definitions := t.TempDir()
	globalPath := writeDefsFile(t, filepath.Join(definitions, "global.yml"), globalDoc+"\n---\n"+legacyDoc)
	projectPath := writeDefsFile(t, filepath.Join(definitions, "project.yml"), projectDoc)
	loaded := sdd.Load(globalPath, projectPath)
	requireNoWarnings(t, loaded)

	check := func(want map[string]bool) {
		t.Helper()
		if got := sdd.ProbeSignatures(workspace, loaded.Frameworks); !maps.Equal(got, want) {
			t.Fatalf("ProbeSignatures() = %v, want %v", got, want)
		}
	}
	writeDefsFile(t, filepath.Join(workspace, "demo", "index.md"), "")
	writeDefsFile(t, filepath.Join(workspace, "demo", "a", "nested", "stamp.md"), "")
	check(nil)
	writeDefsFile(t, filepath.Join(workspace, "demo", "shared.yml"), "not YAML; contents are not read")
	check(map[string]bool{"demo": true})
	writeDefsFile(t, filepath.Join(workspace, "demo", "local.yml"), "")
	check(map[string]bool{"demo": true, "local-format": true})

	detected := sdd.DetectInstalled(loaded.Frameworks, sdd.Evidence{
		Skills: []sdd.InstalledSkill{{Name: "demo-init"}}, Roots: []string{"demo"},
	})
	for _, d := range detected.Frameworks {
		if d.ID == "legacy" && d.TreePresent() && d.Detect.Signature == nil {
			return
		}
	}
	t.Fatal("definition without a signature no longer works with legacy detection")
}

func TestParse_SignatureValidation(t *testing.T) {
	for _, tc := range []struct {
		body string
		want string
	}{
		{" {}\n", "detect.signature"},
		{"\n    all_of: []\n    any_of: []\n", "detect.signature"},
		{"\n    any_of: [ok.md]\n    any_off: [typo.md]\n", "field any_off not found"},
		{"\n    all_of: ok.md\n", "cannot unmarshal"},
		{"\n    all_of: [ok.md]\n    any_of: ['../outside.md']\n", "detect.signature.any_of[0]"},
	} {
		doc := mutate(minimalDoc, "detect:\n", "detect:\n  signature:"+tc.body)
		_, err := sdd.Parse("signature.yaml", []byte(doc))
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Parse signature %q error = %v, want %q", tc.body, err, tc.want)
		}
	}
	for _, invalid := range []string{
		"", ".", "../outside.md", "/etc/outside.md", "C:/outside.md", `\\server\share\outside.md`, "~/outside.md",
		"specs/../outside.md", "specs//file.md", "specs/./file.md", "specs/", "specs/file.md\x00", "specs/file.md ",
		"specs/**/spec.md", "specs/feat*/spec.md", "specs/[ab]/spec.md", "specs/feat?/spec.md", "specs/*", "specs/*/*/spec.md",
	} {
		doc := signatureDoc("    all_of: [" + strconv.Quote(invalid) + "]\n")
		if _, err := sdd.Parse("signature.yaml", []byte(doc)); err == nil || !strings.Contains(err.Error(), "detect.signature.all_of[0]") {
			t.Errorf("Parse pattern %q error = %v, want indexed signature error", invalid, err)
		}
	}
}

func TestProbeSignatures_SymlinkContainment(t *testing.T) {
	for _, tc := range []struct {
		name, pattern, link, target, artifact string
		want                                  bool
	}{
		{"literal file escape", "demo/stamp.md", "demo/stamp.md", "../../outside/stamp.md", "outside/stamp.md", false},
		{"literal parent escape", "demo/stamp.md", "demo", "../outside", "outside/stamp.md", false},
		{"wildcard parent escape", "demo/*/stamp.md", "demo", "../outside", "outside/a/stamp.md", false},
		{"wildcard child escape", "demo/*/stamp.md", "demo/a", "../../outside", "outside/stamp.md", false},
		{"wildcard file escape", "demo/*/stamp.md", "demo/a/stamp.md", "../../../outside/stamp.md", "outside/stamp.md", false},
		{"wildcard nested directory link", "demo/*/stamp.md", "demo/a", "../real", "workspace/real/stamp.md", false},
		{"literal nested directory link", "demo/a/stamp.md", "demo/a", "../real", "workspace/real/stamp.md", false},
		{"wildcard declared root link", "demo/*/stamp.md", "demo", "real", "workspace/real/a/stamp.md", true},
		{"wildcard file link inside workspace", "demo/*/stamp.md", "demo/a/stamp.md", "../../real/stamp.md", "workspace/real/stamp.md", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			workspace := filepath.Join(base, "workspace")
			writeDefsFile(t, filepath.Join(base, tc.artifact), "")
			link := filepath.Join(workspace, tc.link)
			if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.FromSlash(tc.target), link); err != nil {
				if os.IsPermission(err) {
					t.Skipf("symlink creation unavailable: %v", err)
				}
				t.Fatal(err)
			}
			fw, err := sdd.Parse("signature.yaml", []byte(signatureDoc("    all_of: ['"+tc.pattern+"']\n")))
			if err != nil {
				t.Fatal(err)
			}
			if got := sdd.ProbeSignatures(workspace, []sdd.Definition{{Framework: fw}})[fw.ID]; got != tc.want {
				t.Errorf("ProbeSignatures()[%q] = %t, want %t", fw.ID, got, tc.want)
			}
		})
	}
}

func signatureDoc(body string) string {
	return mutate(minimalDoc, "detect:\n", "detect:\n  signature:\n"+body)
}
