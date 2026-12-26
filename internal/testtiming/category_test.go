package testtiming

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// quotedStressName matches a quoted `TestStress…` identifier in Go source.
var quotedStressName = regexp.MustCompile(`"TestStress[A-Za-z0-9_]+"`)

// stressNamesIn returns every distinct quoted `TestStress…` identifier in
// source, in first-occurrence order.
func stressNamesIn(source string) []string {
	seen := make(map[string]struct{})
	var names []string
	for _, quoted := range quotedStressName.FindAllString(source, -1) {
		name := strings.Trim(quoted, `"`)
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		names = append(names, name)
	}
	return names
}

// TestCategoryContract keeps the explicit bounded stress inventory and drivers
// in sync. No build tag or environment skip can make missing coverage green:
// the runner additionally requires actual run/pass events on every CI OS.
func TestCategoryContract(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate category guard")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	want := map[string]string{
		"TestStressReconfigureMCPProxyClient": "core/builder_mcp_test.go",
	}
	got := make(map[string]string)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case ".git", ".worktrees", "node_modules", ".cache", "build", "dist":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, "_test.go") {
			return nil
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
		if err != nil {
			return err
		}
		for _, decl := range parsed.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !strings.HasPrefix(fn.Name.Name, "TestStress") {
				continue
			}
			rel, err := filepath.Rel(root, path)
			if err != nil {
				return err
			}
			if prev, exists := got[fn.Name.Name]; exists {
				t.Errorf("duplicate stress test %s: %s and %s", fn.Name.Name, prev, rel)
			}
			got[fn.Name.Name] = filepath.ToSlash(rel)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("scan stress category: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("stress catalog = %v, want %v; update category and required runner coverage together", got, want)
	}
	read := func(path string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join(root, path))
		if err != nil {
			t.Fatalf("read %s: %v", path, err)
		}
		return string(data)
	}
	runner := read("internal/teststress/main.go")
	for name := range want {
		if !strings.Contains(runner, `"`+name+`"`) {
			t.Errorf("runner requires no events for %s", name)
		}
	}
	// The reverse direction too: every stress name the runner requires must
	// be a real catalog entry. A required name whose test was deleted (or
	// renamed) would otherwise pass this guard and surface only as a 0/0
	// coverage shortfall in `make test-stress`.
	for _, name := range stressNamesIn(runner) {
		if _, exists := want[name]; !exists {
			t.Errorf("runner requires %s, which is not a stress test in the catalog; update category and required runner coverage together", name)
		}
	}
	ci := read(".github/workflows/ci.yml")
	// The CI default-test step keeps -v (stray diagnostics from passing
	// tests must stay visible) but shows only the filtered view: the
	// unfiltered stream is written to a file first and pass markers are
	// dropped from the printed view, so a clean run logs nothing while
	// every failure, skip and stray diagnostic stays visible. A pipe
	// filter is deliberately avoided: its block-buffered tail was lost
	// when a failed run aborted the step (exit 1 with zero diagnostics on
	// the Windows leg). shell: bash is required: the Windows default
	// (pwsh) would mask the shell logic and the explicit exit status.
	compactGoTest := "shell: bash\n" +
		"        run: |\n" +
		"          log=\"$RUNNER_TEMP/gotest-default.log\"\n" +
		"          status=0\n" +
		"          go test -count=1 -v -skip '^TestStress' ./... >\"$log\" 2>&1 || status=$?"
	compactLogFilter := "          LC_ALL=C grep -avE '^( *--- PASS|=== (RUN|PAUSE|CONT|NAME)|PASS$|ok[[:space:]])' \"$log\""
	compactRawTail := "            tail -n 120 \"$log\" | tr -d '\\000' || true"
	compactExit := "          exit \"$status\""
	for _, job := range []string{"linux", "macos", "windows"} {
		t.Run(job, func(t *testing.T) {
			start := strings.Index(ci, "\n  "+job+":\n")
			if start < 0 {
				t.Fatalf("CI job %s is missing", job)
			}
			body := ci[start+len("\n  "+job+":\n"):]
			if next := regexp.MustCompile(`(?m)^ {2}[a-z]+:`).FindStringIndex(body); next != nil {
				body = body[:next[0]]
			}
			for _, command := range []string{compactGoTest, compactLogFilter, compactRawTail, compactExit, "run: go run ./internal/teststress", "if: ${{ !cancelled() }}"} {
				if !strings.Contains(body, command) {
					t.Errorf("CI job %s lacks required driver %q", job, command)
				}
			}
			if strings.Contains(body, "continue-on-error:") {
				t.Errorf("CI job %s must propagate test failures", job)
			}
		})
	}
	makefile := read("Makefile")
	for _, recipe := range []string{"test: test-go", "test-go:\n\tgo test -count=1 -v -skip '^TestStress' ./...", "test-stress:\n\tgo run ./internal/teststress"} {
		if !strings.Contains(makefile, recipe) {
			t.Errorf("Makefile lacks required category recipe %q", recipe)
		}
	}
}

// TestCILogFilterContract extracts the compact-log filter pattern from ci.yml
// and keeps it honest: only verbose pass markers may be dropped, while every
// failure, skip and stray diagnostic line stays in the CI log.
func TestCILogFilterContract(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate filter guard")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	data, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "ci.yml"))
	if err != nil {
		t.Fatalf("read ci.yml: %v", err)
	}
	ci := string(data)
	const marker = `LC_ALL=C grep -avE '^(`
	start := strings.Index(ci, marker)
	if start < 0 {
		t.Fatal("CI default-test log filter is missing")
	}
	rest := ci[start+len(marker):]
	end := strings.Index(rest, `)' "$log"`)
	if end < 0 {
		t.Fatal("CI default-test log filter is unterminated")
	}
	// The grep pattern is `^<regex>`; Go's RE2 accepts the same ERE body
	// (anchors, groups, alternation, POSIX classes), so compile the exact
	// text extracted from ci.yml to catch any drift in the workflow.
	filter, err := regexp.Compile("^(" + rest[:end] + ")")
	if err != nil {
		t.Fatalf("compile extracted filter %q: %v", rest[:end], err)
	}
	dropped := []string{
		"=== RUN   TestFoo",
		"=== RUN   TestFoo/sub",
		"=== PAUSE TestFoo",
		"=== CONT  TestFoo",
		"=== NAME  TestFoo",
		"--- PASS: TestFoo (0.10s)",
		"    --- PASS: TestFoo/sub (0.00s)",
		"        --- PASS: TestFoo/sub/deep (0.00s)",
		"PASS",
		"ok  \tgithub.com/v0lka/c0wrk/core\t1.23s",
		"ok\tsome/pkg\t1s",
	}
	kept := []string{
		"--- FAIL: TestFoo (0.10s)",
		"    --- FAIL: TestFoo/sub (0.00s)",
		"--- SKIP: TestFoo (0.00s)",
		"    foo_test.go:42: got 3, want 4",
		"stray stdout line from a passing test",
		"FAIL",
		"FAIL\tgithub.com/v0lka/c0wrk/core\t3.40s",
		"?    github.com/v0lka/c0wrk/cmd/x [no test files]",
		"panic: test timed out after 8m0s",
	}
	for _, line := range dropped {
		if !filter.MatchString(line) {
			t.Errorf("filter would keep verbose marker %q", line)
		}
	}
	for _, line := range kept {
		if filter.MatchString(line) {
			t.Errorf("filter would drop signal line %q", line)
		}
	}
}
