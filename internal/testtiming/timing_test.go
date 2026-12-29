package testtiming

import (
	"encoding/json"
	"flag"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
)

// Updating is an explicit reviewed migration operation, never a CI fallback.
var updateBaseline = flag.Bool("update-timing-baseline", false, "rewrite the reviewed legacy timing debt inventory")

type inventory map[string]int

func goRisks(source string) ([]string, error) {
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "test.go", source, 0)
	if err != nil {
		return nil, err
	}
	aliases := make(map[string]bool)
	runtimes := make(map[string]bool)
	bubbles := make(map[string]bool)
	for _, imp := range file.Imports {
		if imp.Path.Value == `"testing/synctest"` {
			name := "synctest"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			bubbles[name] = true
		}
		if imp.Path.Value == `"time"` {
			name := "time"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			aliases[name] = true
		}
		if imp.Path.Value == `"runtime"` {
			name := "runtime"
			if imp.Name != nil {
				name = imp.Name.Name
			}
			runtimes[name] = true
		}
	}
	isTimeCall := func(node ast.Node, name string) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return false
		}
		if id, ok := call.Fun.(*ast.Ident); ok {
			return aliases["."] && id.Name == name
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && aliases[id.Name]
	}
	isRuntimeCall := func(node ast.Node, name string) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return false
		}
		if id, ok := call.Fun.(*ast.Ident); ok {
			return runtimes["."] && id.Name == name
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != name {
			return false
		}
		id, ok := sel.X.(*ast.Ident)
		return ok && runtimes[id.Name]
	}
	// wallClockBound reports whether a loop condition reads the wall clock
	// (`time.Now().Before(deadline)`, `time.Now().After(deadline)`). Such a
	// bounded-retry loop is F-WAIT even when its sleep hides in a non-empty
	// `select` arm the two syntactic checks below cannot see.
	wallClockBound := func(cond ast.Expr) bool {
		if cond == nil {
			return false
		}
		bound := false
		ast.Inspect(cond, func(node ast.Node) bool {
			if bound {
				return false
			}
			sel, ok := node.(*ast.SelectorExpr)
			if !ok || (sel.Sel.Name != "Before" && sel.Sel.Name != "After") {
				return true
			}
			if inner, ok := sel.X.(*ast.CallExpr); ok && isTimeCall(inner, "Now") {
				bound = true
				return false
			}
			return true
		})
		return bound
	}
	// Only lexical bodies passed directly to the stdlib bubble are classified
	// as virtual. Helper sleeps and same-named unrelated APIs remain debt.
	type span struct{ start, end token.Pos }
	var virtual []span
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		bubble := false
		switch fn := call.Fun.(type) {
		case *ast.SelectorExpr:
			id, ok := fn.X.(*ast.Ident)
			bubble = ok && bubbles[id.Name] && fn.Sel.Name == "Test"
		case *ast.Ident:
			bubble = bubbles["."] && fn.Name == "Test"
		}
		if bubble && len(call.Args) == 2 {
			if body, ok := call.Args[1].(*ast.FuncLit); ok {
				virtual = append(virtual, span{start: body.Body.Pos(), end: body.Body.End()})
			}
		}
		return true
	})
	isVirtual := func(node ast.Node) bool {
		for _, body := range virtual {
			if node.Pos() >= body.start && node.End() <= body.end {
				return true
			}
		}
		return false
	}
	// The deadline of a wall-clock retry loop can live in the loop condition
	// (`for time.Now().Before(d)`) or in the body (`if time.Now().After(deadline)`).
	// The condition form is reported as `deadline-loop`; the body form is
	// `deadline-check` — counting the condition recursively would double-report
	// the same loop. A lone `<-time.After(d)` statement (`after-tick`) is the
	// third shape: the retry parks on the wall clock instead of on the effect.
	var loopConds []span
	ast.Inspect(file, func(node ast.Node) bool {
		loop, ok := node.(*ast.ForStmt)
		if ok && wallClockBound(loop.Cond) && !isVirtual(node) {
			loopConds = append(loopConds, span{start: loop.Cond.Pos(), end: loop.Cond.End()})
		}
		return true
	})
	inLoopCond := func(node ast.Node) bool {
		for _, cond := range loopConds {
			if node.Pos() >= cond.start && node.End() <= cond.end {
				return true
			}
		}
		return false
	}
	wallClockCheck := func(call *ast.CallExpr) bool {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || (sel.Sel.Name != "Before" && sel.Sel.Name != "After") {
			return false
		}
		now, ok := sel.X.(*ast.CallExpr)
		return ok && isTimeCall(now, "Now")
	}
	// A `case <-time.After(d):` arm whose body only leaves the surrounding
	// scope (`return`/`break`/`continue`/`goto`) proceeds on the timeout — an
	// absence sample, not a hang watchdog (which reports the hang). Those arms
	// are `grace-wait`. Arms inside a wall-clock-bounded loop are already
	// reported through the deadline kinds, so they are not double-counted.
	var wallLoops []span
	ast.Inspect(file, func(node ast.Node) bool {
		loop, ok := node.(*ast.ForStmt)
		if !ok || isVirtual(node) {
			return true
		}
		bounded := wallClockBound(loop.Cond)
		if !bounded {
			ast.Inspect(loop.Body, func(inner ast.Node) bool {
				if bounded {
					return false
				}
				if call, ok := inner.(*ast.CallExpr); ok && wallClockCheck(call) {
					bounded = true
				}
				return true
			})
		}
		if bounded {
			wallLoops = append(wallLoops, span{start: loop.Pos(), end: loop.End()})
		}
		return true
	})
	inWallLoop := func(node ast.Node) bool {
		for _, loop := range wallLoops {
			if node.Pos() >= loop.start && node.End() <= loop.end {
				return true
			}
		}
		return false
	}
	exitsOnTimeout := func(body []ast.Stmt) bool {
		for _, stmt := range body {
			switch s := stmt.(type) {
			case *ast.ReturnStmt:
			case *ast.BranchStmt:
				if s.Tok != token.BREAK && s.Tok != token.CONTINUE && s.Tok != token.GOTO {
					return false
				}
			default:
				return false
			}
		}
		return len(body) > 0
	}
	// A `case <-time.After(d):` select arm is a clamped wait (the empty-body
	// form is the legacy `negative-timeout`); only a standalone receive
	// statement is a retry tick. Remember the comm statements so they are not
	// double-classified.
	commStmts := make(map[token.Pos]bool)
	ast.Inspect(file, func(node ast.Node) bool {
		clause, ok := node.(*ast.CommClause)
		if ok && clause.Comm != nil {
			commStmts[clause.Comm.Pos()] = true
		}
		return true
	})
	var risks []string
	add := func(kind string, node ast.Node) {
		var out strings.Builder
		if err := printer.Fprint(&out, fset, node); err != nil {
			panic(err) // printer on parsed AST cannot fail with strings.Builder
		}
		risks = append(risks, kind+": "+out.String())
	}
	ast.Inspect(file, func(node ast.Node) bool {
		if isTimeCall(node, "Sleep") && !isVirtual(node) {
			add("sleep", node)
		}
		loop, isLoop := node.(*ast.ForStmt)
		if isLoop && wallClockBound(loop.Cond) && !isVirtual(node) {
			add("deadline-loop", loop.Cond)
		}
		if call, ok := node.(*ast.CallExpr); ok && wallClockCheck(call) && !isVirtual(node) && !inLoopCond(call) {
			add("deadline-check", call)
		}
		if stmt, ok := node.(*ast.ExprStmt); ok && !commStmts[stmt.Pos()] && !isVirtual(node) {
			if recv, ok := stmt.X.(*ast.UnaryExpr); ok && recv.Op == token.ARROW && isTimeCall(recv.X, "After") {
				add("after-tick", recv.X)
			}
		}
		if isRuntimeCall(node, "Gosched") && !isVirtual(node) {
			add("busy-poll", node)
		}
		clause, ok := node.(*ast.CommClause)
		if !ok {
			return true
		}
		expr, ok := clause.Comm.(*ast.ExprStmt)
		if !ok {
			return true
		}
		recv, ok := expr.X.(*ast.UnaryExpr)
		if !ok || recv.Op != token.ARROW || !isTimeCall(recv.X, "After") {
			return true
		}
		if len(clause.Body) == 0 {
			add("negative-timeout", recv.X)
			return true
		}
		if !isVirtual(node) && !inWallLoop(node) && exitsOnTimeout(clause.Body) {
			add("grace-wait", recv.X)
		}
		return true
	})
	return risks, nil
}

var promiseDelay = regexp.MustCompile(`new\s+Promise(?:<[^>]*>)?\s*\(\s*\(?\w+\)?\s*=>\s*setTimeout\([^)]*\)\s*\)`)

func scan(root string) (inventory, error) {
	found := make(inventory)
	err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			// Skip non-source trees. `.worktrees` holds linked git worktrees
			// (other branches of THIS repo): its files duplicate this tree's
			// sources, so walking it would report the baseline's own debt under
			// a second path. Go's own tooling skips dot-directories, and this
			// guard must agree.
			if entry.Name() == ".git" || entry.Name() == ".worktrees" || entry.Name() == "node_modules" || entry.Name() == ".cache" || entry.Name() == "build" || entry.Name() == "dist" {
				return filepath.SkipDir
			}
			return nil
		}
		goTest := strings.HasSuffix(path, "_test.go")
		tsTest := strings.HasSuffix(path, ".test.ts") || strings.HasSuffix(path, ".test.tsx")
		if !goTest && !tsTest {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var risks []string
		if goTest {
			risks, err = goRisks(string(data))
			if err != nil {
				return err
			}
		} else {
			for _, delay := range promiseDelay.FindAllString(string(data), -1) {
				risks = append(risks, "promise-delay: "+strings.Join(strings.Fields(delay), " "))
			}
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		for _, risk := range risks {
			found[filepath.ToSlash(rel)+" | "+risk]++
		}
		return nil
	})
	return found, err
}

func TestNoNewTimingDebt(t *testing.T) {
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("cannot locate timing guard source")
	}
	root := filepath.Clean(filepath.Join(filepath.Dir(file), "..", ".."))
	got, err := scan(root)
	if err != nil {
		t.Fatalf("scan timing debt: %v", err)
	}
	path := filepath.Join(filepath.Dir(file), "timing-debt.json")
	if *updateBaseline {
		data, err := json.MarshalIndent(got, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, append(data, '\n'), 0o600); err != nil {
			t.Fatal(err)
		}
		t.Logf("recorded %d legacy expressions; review every change, this is NOT an OS exemption", len(got))
		return
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read timing debt baseline: %v", err)
	}
	var want inventory
	if err := json.Unmarshal(data, &want); err != nil {
		t.Fatalf("decode timing debt baseline: %v", err)
	}
	for key, count := range got {
		if count > want[key] {
			t.Errorf("new forbidden timing debt (%d > %d): %s; use virtual time or lifecycle barriers", count, want[key], key)
		}
	}
	for key, count := range want {
		if got[key] < count {
			t.Errorf("remove resolved timing debt from baseline: %s", key)
		}
	}
	t.Logf("legacy timing debt remains visible: %d expressions (not a completed migration)", len(got))
}

func TestGoRiskDetection(t *testing.T) {
	for _, tc := range []struct {
		name string
		code string
		want int
	}{
		{"sleep", `package p; import "time"; func f(){ time.Sleep(time.Second) }`, 1},
		{"aliased sleep", `package p; import clock "time"; func f(){ clock.Sleep(clock.Second) }`, 1},
		{"dot import", `package p; import . "time"; func f(){ Sleep(Second) }`, 1},
		{"virtual sleep", `package p; import "time"; import "testing/synctest"; func f(){ synctest.Test(t, func(t *testing.T){ time.Sleep(time.Second) }) }`, 0},
		{"aliased bubble", `package p; import "time"; import bubble "testing/synctest"; func f(){ bubble.Test(t, func(t *testing.T){ time.Sleep(time.Second) }); time.Sleep(time.Second) }`, 1},
		{"dot bubble", `package p; import "time"; import . "testing/synctest"; func f(){ Test(t, func(t *testing.T){ time.Sleep(time.Second) }) }`, 0},
		{"helper remains debt", `package p; import "time"; import "testing/synctest"; func helper(){time.Sleep(time.Second)}; func f(){synctest.Test(t, func(t *testing.T){helper()})}`, 1},
		{"unrelated bubble name", `package p; import "time"; import "example/synctest"; func f(){ synctest.Test(t, func(t *testing.T){ time.Sleep(time.Second) }) }`, 1},
		{"negative timeout", `package p; import "time"; func f(){ select { case <-time.After(time.Second): } }`, 1},
		{"deadline loop with a non-empty after arm", `package p; import "time"; func f(){ d := time.Now().Add(time.Second); for time.Now().Before(d) { select { case <-ch: return; case <-time.After(100*time.Millisecond): if done() { return } } } }`, 1},
		{"deadline loop with a sleep counts both", `package p; import "time"; func f(){ for time.Now().Before(time.Now().Add(time.Second)) { time.Sleep(time.Millisecond) } }`, 2},
		{"deadline loop on a compound condition", `package p; import "time"; func f(){ for v.Load() < want && time.Now().Before(deadline) { if done() { break } } }`, 1},
		{"deadline loop in a synctest bubble", `package p; import "time"; import "testing/synctest"; func f(){ synctest.Test(t, func(t *testing.T){ for time.Now().Before(deadline) { time.Sleep(time.Millisecond) } }) }`, 0},
		{"timestamp comparison is not a deadline loop", `package p; import "time"; func f(){ if p.CreatedAt.Before(older.CreatedAt) { return } }`, 0},
		{"busy poll", `package p; import "runtime"; func f(){ for { if ready() { return }; runtime.Gosched() } }`, 1},
		{"body level deadline check", `package p; import "time"; func f(){ d := time.Now().Add(time.Second); for { if time.Now().After(d) { t.Fatal("hang") } } }`, 1},
		{"body level deadline with a retry tick counts both", `package p; import "time"; func f(){ for { if time.Now().After(deadline) { return }; <-time.After(20*time.Millisecond) } }`, 2},
		{"standalone after receive is a retry tick", `package p; import "time"; func f(){ <-time.After(20*time.Millisecond) }`, 1},
		{"deadline loop condition alone is one risk", `package p; import "time"; func f(){ for time.Now().Before(deadline) { } }`, 1},
		{"deadline loop condition plus body check counts both shapes", `package p; import "time"; func f(){ for time.Now().Before(deadline) { if time.Now().After(deadline) { return } } }`, 2},
		{"select arm after is a clamped wait not a retry tick", `package p; import "time"; func f(){ select { case <-ch: case <-time.After(time.Second): t.Fatal("hang") } }`, 0},
		{"body level deadline check in a synctest bubble", `package p; import "time"; import "testing/synctest"; func f(){ synctest.Test(t, func(t *testing.T){ if time.Now().After(deadline) { return } }) }`, 0},
		{"aliased busy poll", `package p; import rt "runtime"; func f(){ rt.Gosched() }`, 1},
		{"busy poll in a synctest bubble", `package p; import "runtime"; import "testing/synctest"; func f(){ synctest.Test(t, func(t *testing.T){ runtime.Gosched() }) }`, 0},
		{"watchdog", `package p; import "time"; func f(){ select { case <-time.After(time.Second): panic("hang") } }`, 0},
		{"grace wait arm returns the partial result", `package p; import "time"; func f(ch chan int) []int { var out []int; for range 2 { select { case v := <-ch: out = append(out, v); case <-time.After(200*time.Millisecond): return out } }; return out }`, 1},
		{"grace wait arm breaks out of the drain loop", `package p; import "time"; func f(ch chan int){ for { select { case <-ch: case <-time.After(time.Second): break } } }`, 1},
		{"release watchdog arm is not a grace wait", `package p; import "time"; type lk struct{}; func (l *lk) Unlock(){}; func f(ch chan int, l *lk){ select { case <-ch: case <-time.After(time.Second): l.Unlock() } }`, 0},
		{"grace wait arm in a synctest bubble", `package p; import "time"; import "testing/synctest"; func f(ch chan int){ synctest.Test(t, func(t *testing.T){ select { case <-ch: case <-time.After(time.Second): return } }) }`, 0},
		{"grace wait arm inside a deadline loop counts the loop once", `package p; import "time"; func f(ch chan int, d time.Time){ for time.Now().Before(d) { select { case <-ch: case <-time.After(100*time.Millisecond): return } } }`, 1},
		{"reader completion watchdog", `package p; import "time"; func f(){ select { case <-done: case <-time.After(time.Second): t.Fatal("reader did not join") } }`, 0},
		{"negative assertion after join", `package p; func f(){ <-done; select { case id := <-exited: t.Errorf("unexpected exit %s", id); default: } }`, 0},
		{"comment", "package p\n// time.Sleep(time.Second)\n", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := goRisks(tc.code)
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tc.want {
				t.Errorf("goRisks(%q) = %v, want %d risks", tc.code, got, tc.want)
			}
		})
	}
}

func TestScannerFindsNewFilesAndDuplicatePatterns(t *testing.T) {
	root := t.TempDir()
	goSource := `package p; import "time"; func f(){ time.Sleep(time.Second); time.Sleep(time.Second) }`
	if err := os.WriteFile(filepath.Join(root, "new_test.go"), []byte(goSource), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "new.test.ts"), []byte("await new Promise<void>(r => setTimeout(r, 10))"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := scan(root)
	if err != nil {
		t.Fatal(err)
	}
	if n := got["new_test.go | sleep: time.Sleep(time.Second)"]; n != 2 {
		t.Errorf("new Go risk count = %d, want 2", n)
	}
	if n := got["new.test.ts | promise-delay: new Promise<void>(r => setTimeout(r, 10))"]; n != 1 {
		t.Errorf("new TS risk count = %d, want 1", n)
	}
}

func TestPromiseDelayDetection(t *testing.T) {
	for _, code := range []string{
		"new Promise(resolve => setTimeout(resolve, 10))",
		"new Promise<void>(r => setTimeout(r, 20))",
	} {
		if !promiseDelay.MatchString(code) {
			t.Errorf("promise delay guard missed %q", code)
		}
	}
}
