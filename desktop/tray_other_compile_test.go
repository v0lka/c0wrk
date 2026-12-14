// SPDX-License-Identifier: Apache-2.0
//
// Cross-build-context guards for the desktop package. The local gates
// (gofmt, golangci-lint, go test) compile only the HOST platform's file
// set, so regressions in build-tag-excluded files — a wrong API against
// one of their imports, or a package-level declaration colliding across
// contexts — are invisible to them and break only the excluded platform's
// CI leg. The contracts and rationale: specs/domains/tray.md, "Invariants".

package desktop

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// goToolEnv rebuilds the child environment for the cross-context go
// invocations: compiler knobs are dropped (a cross GOOS with cgo on
// compiles runtime/cgo with the HOST compiler — MinGW gcc against linux
// headers — a failure the guard would misreport as a source regression),
// duplicate env keys are avoided outright rather than relying on
// last-wins semantics (they differ between platforms), and cgo comes back
// as the caller needs: off for the pure-Go single-file builds, on for
// the go list contexts (the real legs build with cgo, and evaluating
// build constraints needs no compiler).
func goToolEnv(goos, goarch, cgo string) []string {
	dropPrefixes := []string{"GOOS=", "GOARCH=", "CGO_ENABLED=", "CC=", "CXX=", "CGO_"}
	env := make([]string, 0, len(os.Environ())+3)
	for _, kv := range os.Environ() {
		dropped := false
		for _, p := range dropPrefixes {
			if strings.HasPrefix(kv, p) {
				dropped = true
				break
			}
		}
		if !dropped {
			env = append(env, kv)
		}
	}
	return append(env, "CGO_ENABLED="+cgo, "GOOS="+goos, "GOARCH="+goarch)
}

// TestTrayOtherFileCompilesCrossPlatform: tray_other.go must build for
// linux and windows from any host. The file is self-contained (it defines
// the full set of shared platform shims tray.go compiles against on
// !darwin — the same five tray_darwin.go provides for darwin; imports
// only stdlib + godbus), so the single-file build is a complete
// type-check of it.
func TestTrayOtherFileCompilesCrossPlatform(t *testing.T) {
	// The go binary from the system PATH — the toolchain that launched
	// this test is on it (runtime.GOROOT is deprecated precisely because
	// it is not a reliable binary location).
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go binary not found on PATH: %v", err)
	}
	// go test runs the binary with the package source dir as cwd, so the
	// file path is package-relative and the module root resolves upward.
	const file = "tray_other.go"
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			cmd := exec.CommandContext(t.Context(), goBin, "build", "-o", os.DevNull, file)
			cmd.Env = goToolEnv(goos, "amd64", "0")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("tray_other.go does not compile for %s — no other local gate builds this file:\n%s",
					goos, out)
			}
		})
	}
}

// TestTrayThemeFilesCompileCrossPlatform: tray_theme.go (the Linux portal
// watcher; its godbus platform files are never exercised by the darwin
// host's gates) builds for linux and windows from any host, together with
// tray_icon.go (the variant types it references) — pure Go + stdlib +
// godbus, cgo off, same rationale as above.
func TestTrayThemeFilesCompileCrossPlatform(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go binary not found on PATH: %v", err)
	}
	files := []string{"tray_theme.go", "tray_icon.go"}
	for _, goos := range []string{"linux", "windows"} {
		t.Run(goos, func(t *testing.T) {
			args := append([]string{"build", "-o", os.DevNull}, files...)
			cmd := exec.CommandContext(t.Context(), goBin, args...)
			cmd.Env = goToolEnv(goos, "amd64", "0")
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v do not compile for %s — no other local gate compiles the godbus %s platform files:\n%s",
					files, goos, goos, out)
			}
		})
	}
}

// buildContextFiles asks the go tool for the exact file set a build
// context compiles: go list evaluates build constraints with the given
// GOOS/GOARCH/cgo exactly as a real build would — import "C" files
// (tray_darwin.go, window_activation_linux.go) included — without
// compiling anything. GoFiles, CgoFiles and the in-package TestGoFiles
// share one package scope (a test build compiles them together); the
// external _test package is a scope of its own.
func buildContextFiles(t *testing.T, goBin, goos, goarch string, tags []string) (inPkg, xtest []string) {
	t.Helper()
	args := []string{"list"}
	if len(tags) > 0 {
		args = append(args, "-tags", strings.Join(tags, ","))
	}
	args = append(args, "-f", "{{.GoFiles}}||{{.CgoFiles}}||{{.TestGoFiles}}||{{.XTestGoFiles}}", ".")
	cmd := exec.CommandContext(t.Context(), goBin, args...)
	cmd.Env = goToolEnv(goos, goarch, "1")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go list for the %s-%s (tags %v) context failed: %v\n%s", goos, goarch, tags, err, stderr.String())
	}
	parts := strings.Split(stdout.String(), "||")
	if len(parts) != 4 {
		t.Fatalf("go list -f returned %d lists, want 4: %q", len(parts), stdout.String())
	}
	list := func(s string) []string { return strings.Fields(strings.Trim(s, "[] \n\t")) }
	return append(append(list(parts[0]), list(parts[1])...), list(parts[2])...), list(parts[3])
}

// TestPackageDeclsDisjointPerBuildContext: within every build context,
// each package-level name is declared at most once across the files the
// context compiles together — a name declared twice fails that context's
// build and only that context's, so the host gates stay green while a CI
// leg breaks (the dbusDialSessionBus regression: an untagged file
// colliding with notifications_linux.go's linux-only seam). A full
// package cross-build cannot catch this locally (onnxruntime_go has no
// cgo-free build), so the contexts are enumerated instead: both
// non-darwin legs, both darwin arches, and the in-repo dev tag's file
// partition (csp.go vs csp_dev.go). Methods, blank names and init
// functions are the only legal redeclarations and are not package-scope
// names.
func TestPackageDeclsDisjointPerBuildContext(t *testing.T) {
	goBin, err := exec.LookPath("go")
	if err != nil {
		t.Skipf("go binary not found on PATH: %v", err)
	}
	for _, ctx := range []struct {
		goos, goarch string
		tags         []string
	}{
		{goos: "linux", goarch: "amd64"},
		{goos: "linux", goarch: "amd64", tags: []string{"dev"}},
		{goos: "windows", goarch: "amd64"},
		{goos: "windows", goarch: "amd64", tags: []string{"dev"}},
		{goos: "darwin", goarch: "amd64"},
		{goos: "darwin", goarch: "amd64", tags: []string{"dev"}},
		{goos: "darwin", goarch: "arm64"},
		{goos: "darwin", goarch: "arm64", tags: []string{"dev"}},
	} {
		name := ctx.goos + "-" + ctx.goarch
		if len(ctx.tags) > 0 {
			name += "-" + strings.Join(ctx.tags, "-")
		}
		t.Run(name, func(t *testing.T) {
			inPkg, xtest := buildContextFiles(t, goBin, ctx.goos, ctx.goarch, ctx.tags)
			auditPackageDecls(t, inPkg, name)
			if len(xtest) > 0 {
				auditPackageDecls(t, xtest, name+" (external test package)")
			}
		})
	}
}

// auditPackageDecls fails the test when two files of one scope declare
// the same package-level name.
func auditPackageDecls(t *testing.T, files []string, scope string) {
	t.Helper()
	fset := token.NewFileSet()
	declared := map[string]string{}
	for _, file := range files {
		f, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parsing %s for the %s scope: %v", file, scope, err)
		}
		for _, name := range packageLevelDeclNames(f) {
			if prev, dup := declared[name]; dup {
				t.Errorf("%s: package-level %q is declared in both %s and %s — the context compiles them into one package, which cannot build there",
					scope, name, prev, file)
			} else {
				declared[name] = file
			}
		}
	}
}

// packageLevelDeclNames lists the package-scope names a file declares:
// functions, variables, constants and types. Methods attach to their
// receiver, init functions to the runtime, and blank names are legal to
// redeclare — none of them collides.
func packageLevelDeclNames(f *ast.File) []string {
	var names []string
	for _, decl := range f.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Recv == nil && d.Name.Name != "init" && d.Name.Name != "_" {
				names = append(names, d.Name.Name)
			}
		case *ast.GenDecl:
			for _, spec := range d.Specs {
				switch s := spec.(type) {
				case *ast.ValueSpec:
					for _, n := range s.Names {
						if n.Name != "_" {
							names = append(names, n.Name)
						}
					}
				case *ast.TypeSpec:
					if s.Name.Name != "_" {
						names = append(names, s.Name.Name)
					}
				}
			}
		}
	}
	return names
}
