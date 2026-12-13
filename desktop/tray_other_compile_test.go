// SPDX-License-Identifier: Apache-2.0
//
// tray_other_compile_test.go — pins the BUILD of the build-tag-excluded
// platform file. Every local gate (gofmt, golangci-lint, go test) runs on
// the HOST platform, so desktop/tray_other.go — //go:build !darwin — is
// never compiled by them: a wrong API against one of its imports (the
// original regression: godbus v5 has no Conn.NameHasOwner, the correct
// call is the org.freedesktop.DBus.NameHasOwner bus method) shipped green
// through every check and only broke the linux/windows package build,
// masked further by the pre-existing onnxruntime cross-compile exclusion.
// This test builds the file for BOTH other target OSes through the
// single-file build (go build <file.go> synthesizes the
// command-line-arguments package with the module's import resolution), so
// the excluded file is compiled on every platform, on every run.

package desktop

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

// crossCompileEnv rebuilds the child environment for the single-file
// cross-builds: inherited CGO knobs are DROPPED (the CI windows leg sets
// CGO_ENABLED=1 module-wide for onnxruntime_go, and a cross GOOS with cgo
// on makes the go tool compile runtime/cgo for the target OS with the HOST
// compiler — MinGW gcc against linux headers, a guaranteed build failure
// that this test would report as a source regression), then cgo is forced
// off: tray_other.go is pure Go + godbus, so the check never needs it.
// Duplicate env keys are avoided outright rather than relying on
// last-wins semantics, which differ between platforms.
func crossCompileEnv(goos string) []string {
	dropPrefixes := []string{"CGO_ENABLED=", "CC=", "CXX=", "CGO_"}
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
	return append(env, "CGO_ENABLED=0", "GOOS="+goos, "GOARCH=amd64")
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
			cmd.Env = crossCompileEnv(goos)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("tray_other.go does not compile for %s — the host-platform gates never build this file, so this is the only local check:\n%s",
					goos, out)
			}
		})
	}
}
