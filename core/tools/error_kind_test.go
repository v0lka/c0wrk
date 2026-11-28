package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/printer"
	"go/token"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"

	sdktools "github.com/v0lka/sp4rk/tools"
)

// This file pins ADR-137 (specs/decisions/137-tool-error-classes.md): every
// c0wrk tool argument-contract refusal carries the typed invalid_call class
// (sdktools.InvalidCallResult), while environment failures, user denials and
// post-launch errors keep the unspecified zero kind of ErrorResult.

// refuseLauncher is a DelegationLauncher whose Launch must never be reached
// by a call that failed validation BEFORE launch.
type refuseLauncher struct {
	launched int
}

func (l *refuseLauncher) Launch(_ context.Context, _ []DelegationTask, _ *DelegationRegistry) []DelegationResult {
	l.launched++
	return nil
}

func (l *refuseLauncher) CompletedStep(_ string) (DelegationCompletedStep, bool) {
	return DelegationCompletedStep{}, false
}

func TestDelegateExecute_BadDependsOnIsInvalidCall(t *testing.T) {
	launcher := &refuseLauncher{}
	ctx := WithDelegationRegistry(context.Background(), NewDelegationRegistry())
	ctx = WithDelegationLauncher(ctx, launcher)

	input, _ := json.Marshal(delegateInput{Tasks: []DelegationTask{
		{ID: "a", Summary: "A", Task: "do a", DependsOn: []string{"ghost"}},
	}})
	res, err := NewDelegateTool().Execute(ctx, input)
	if err != nil {
		t.Fatalf("validation must be a tool result, got Go error %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "depends_on references unknown delegation") {
		t.Fatalf("expected the depends_on validation error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("bad depends_on ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}
	if launcher.launched != 0 {
		t.Errorf("a rejected delegate call must not launch, launched %d time(s)", launcher.launched)
	}
}

func TestDelegateExecute_EnvironmentFailuresKeepZeroKind(t *testing.T) {
	// No registry in context: the request was well-formed, the environment
	// could not serve it — the execution (zero) class, never invalid_call.
	input, _ := json.Marshal(delegateInput{Tasks: []DelegationTask{
		{ID: "a", Summary: "A", Task: "do a"},
	}})
	res, err := NewDelegateTool().Execute(context.Background(), input)
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "no delegation registry in context") {
		t.Fatalf("expected the missing-registry error, got %+v", res)
	}
	if res.ErrorKind != "" {
		t.Errorf("missing registry ErrorKind = %q, want the zero kind", res.ErrorKind)
	}
}

func TestCancelDelegation_ErrorKinds(t *testing.T) {
	registry := NewDelegationRegistry()
	ctx := WithDelegationRegistry(context.Background(), registry)

	// Empty id: an argument-contract refusal → invalid_call.
	empty, err := NewCancelDelegationTool().Execute(ctx, json.RawMessage(`{"id":""}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !empty.IsError || !strings.Contains(empty.Content, "id is required") {
		t.Fatalf("expected the id-required error, got %+v", empty)
	}
	if empty.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("empty id ErrorKind = %q, want %q", empty.ErrorKind, sdktools.ToolErrorInvalidCall)
	}

	// Unknown id: the request was well-formed, the registry has no such
	// delegation — the zero kind (an execution-class lookup miss).
	unknown, err := NewCancelDelegationTool().Execute(ctx, json.RawMessage(`{"id":"ghost"}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !unknown.IsError || !strings.Contains(unknown.Content, "unknown delegation id") {
		t.Fatalf("expected the unknown-id error, got %+v", unknown)
	}
	if unknown.ErrorKind != "" {
		t.Errorf("unknown id ErrorKind = %q, want the zero kind", unknown.ErrorKind)
	}
}

// fakePlanStepExecutor returns a canned error from the Conductor's executor
// so execute_plan's classification of the error can be pinned in isolation.
type fakePlanStepExecutor struct {
	err error
}

func (f *fakePlanStepExecutor) Execute(context.Context, []string) ([]PlanStepResult, error) {
	return nil, f.err
}

func TestExecutePlan_ErrorKinds(t *testing.T) {
	tool := NewExecutePlanTool()

	// The Conductor wraps ErrUnknownPlanStep for a step id the plan does not
	// contain — a malformed call the model must correct.
	unknown := fmt.Errorf("%w %q", ErrUnknownPlanStep, "ghost")
	if !errors.Is(unknown, ErrUnknownPlanStep) {
		t.Fatal("test setup: the wrapped sentinel must satisfy errors.Is")
	}
	res, err := tool.Execute(WithPlanStepExecutor(context.Background(), &fakePlanStepExecutor{err: unknown}), json.RawMessage(`{"steps":["ghost"]}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "unknown step") {
		t.Fatalf("expected the unknown-step error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("unknown step ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}

	// Any other executor error (a plan not declared in this run, a launch
	// failure) is an execution error: the zero kind.
	other := errors.New("execute_plan: the plan on the blackboard was not declared in this run")
	res, err = tool.Execute(WithPlanStepExecutor(context.Background(), &fakePlanStepExecutor{err: other}), nil)
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError {
		t.Fatalf("expected an error result, got %+v", res)
	}
	if res.ErrorKind != "" {
		t.Errorf("executor failure ErrorKind = %q, want the zero kind", res.ErrorKind)
	}

	// A malformed envelope is a parse failure → invalid_call, like
	// sdktools.ParseInputError.
	res, err = tool.Execute(WithPlanStepExecutor(context.Background(), &fakePlanStepExecutor{}), json.RawMessage(`{"steps": "not-an-array"}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "invalid input") {
		t.Fatalf("expected the invalid-input error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("invalid input ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}
}

func TestExecutePlan_NoExecutorKeepsZeroKind(t *testing.T) {
	res, err := NewExecutePlanTool().Execute(context.Background(), nil)
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "no plan step executor in context") {
		t.Fatalf("expected the missing-executor error, got %+v", res)
	}
	if res.ErrorKind != "" {
		t.Errorf("missing executor ErrorKind = %q, want the zero kind", res.ErrorKind)
	}
}

func TestDeclareStepComplete_MissingStepIDIsInvalidCall(t *testing.T) {
	called := false
	ctx := WithStepCompleteFunc(context.Background(), func(string, bool, string) { called = true })
	res, err := NewDeclareStepCompleteTool().Execute(ctx, json.RawMessage(`{"success":true}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "step_id is required") {
		t.Fatalf("expected the step_id-required error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("missing step_id ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}
	if called {
		t.Error("a rejected declare_step_complete must not reach the callback")
	}
}

func TestReflect_ScopeValidationIsInvalidCall(t *testing.T) {
	res, err := NewReflectTool().Execute(context.Background(), json.RawMessage(`{"scope":"bogus"}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "scope must be") {
		t.Fatalf("expected the scope validation error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("bad scope ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}

	res, err = NewReflectTool().Execute(context.Background(), json.RawMessage(`{"scope":"delegation"}`))
	if err != nil {
		t.Fatalf("unexpected Go error: %v", err)
	}
	if !res.IsError || !strings.Contains(res.Content, "delegation_id is required") {
		t.Fatalf("expected the delegation_id-required error, got %+v", res)
	}
	if res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("missing delegation_id ErrorKind = %q, want %q", res.ErrorKind, sdktools.ToolErrorInvalidCall)
	}
}

func TestGoalTools_ContractRefusalsAreInvalidCall(t *testing.T) {
	ctx := context.Background()

	// declare_goal_status: unknown status + met without evidence.
	res, _ := NewDeclareGoalStatusTool().Execute(ctx, json.RawMessage(`{"status":"bogus"}`))
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("unknown status = (%+v), want an invalid_call", res)
	}
	res, _ = NewDeclareGoalStatusTool().Execute(ctx, json.RawMessage(`{"status":"met","evidence":[{"type":"","ref":"","summary":""}]}`))
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("incomplete evidence = (%+v), want an invalid_call", res)
	}

	// declare_verification: confirmed without evidence.
	res, _ = NewDeclareVerificationTool().Execute(ctx, json.RawMessage(`{"confirmed":true}`))
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("confirmed without evidence = (%+v), want an invalid_call", res)
	}

	// propose_goal: unknown verification mode.
	res, _ = NewProposeGoalTool().Execute(ctx, json.RawMessage(`{"condition":"c","verify":"v","verification_mode":"bogus"}`))
	if !res.IsError || res.ErrorKind != sdktools.ToolErrorInvalidCall {
		t.Errorf("unknown verification mode = (%+v), want an invalid_call", res)
	}
}

// TestNoValidationErrorOnPlainErrorResult is the ADR-137 migration guard: no
// c0wrk tool may report an argument-contract refusal through a plain
// sdktools.ErrorResult or a bare ToolResult{IsError: true} — those
// constructors keep the zero kind, so the typed class would never reach the
// emitter and the tool card. Scope, exactly: (1) any string literal (or a
// fmt.Sprintf over one) starting with the SDK's "validation error" prefix,
// in every file of the package; (2) in the wait tools (wait*.go), whose
// refusals use their own `wait` / `wait_for_one` / `wait_for_all` prefixes, a
// literal with one of those prefixes that also carries a contract phrase
// ("must be" / "is required") — so the wait tools' EXECUTION failures under
// the same prefixes (no registry, unknown id) are not flagged. It is not a
// general class guard: a refusal phrased differently, or a Go error returned
// as a value, is pinned only by the per-tool ErrorKind tests. The scan is
// AST-based (comments and string literals that merely mention the pattern are
// ignored).
func TestNoValidationErrorOnPlainErrorResult(t *testing.T) {
	_, thisFile, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("runtime.Caller failed; cannot locate package directory")
	}
	pkgDir := filepath.Dir(thisFile)
	entries, err := os.ReadDir(pkgDir)
	if err != nil {
		t.Fatalf("read package dir: %v", err)
	}
	fset := token.NewFileSet()
	scanned := 0
	for _, entry := range entries {
		name := entry.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, filepath.Join(pkgDir, name), nil, 0)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		scanned++
		ast.Inspect(file, func(n ast.Node) bool {
			switch node := n.(type) {
			case *ast.CallExpr:
				sel, isSel := node.Fun.(*ast.SelectorExpr)
				if !isSel {
					return true
				}
				if sel.Sel.Name == "ErrorResult" && len(node.Args) > 0 && isArgumentContractLiteral(node.Args[0], name) {
					t.Errorf("%s: plain ErrorResult carries an argument-contract refusal (use sdktools.InvalidCallResult): %s",
						fset.Position(node.Pos()), renderNode(fset, node))
				}
			case *ast.CompositeLit:
				if !isToolResultType(node.Type) {
					return true
				}
				var contentIsContract, isErrorTrue bool
				for _, elt := range node.Elts {
					kv, isKV := elt.(*ast.KeyValueExpr)
					if !isKV {
						continue
					}
					key, _ := kv.Key.(*ast.Ident)
					if key == nil {
						continue
					}
					switch key.Name {
					case "Content":
						contentIsContract = isArgumentContractLiteral(kv.Value, name)
					case "IsError":
						isErrorTrue = isIdent(kv.Value, "true")
					}
				}
				if contentIsContract && isErrorTrue {
					t.Errorf("%s: bare ToolResult{IsError: true} carries an argument-contract refusal (use sdktools.InvalidCallResult): %s",
						fset.Position(node.Pos()), renderNode(fset, node))
				}
			}
			return true
		})
	}
	if scanned == 0 {
		t.Fatal("no source files scanned; the guard is not covering the package")
	}
}

// isToolResultType matches `ToolResult{…}` and `sdktools.ToolResult{…}`.
func isToolResultType(expr ast.Expr) bool {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name == "ToolResult"
	case *ast.SelectorExpr:
		return t.Sel.Name == "ToolResult"
	}
	return false
}

// waitToolSourcePrefixes are the wait tools' own refusal prefixes (their
// unit tests pin the ErrorKind of each); matched only in wait*.go files.
var waitToolSourcePrefixes = []string{"wait:", "wait_for_one:", "wait_for_all:"}

// isWaitToolSource reports whether a package file name is one of the wait
// tools' implementation files.
func isWaitToolSource(file string) bool {
	return strings.HasPrefix(file, "wait") && strings.HasSuffix(file, ".go")
}

// isArgumentContractLiteral reports whether expr is a string literal (or a
// fmt.Sprintf whose format is a string literal) that carries an
// argument-contract refusal — see TestNoValidationErrorOnPlainErrorResult
// for the exact scope.
func isArgumentContractLiteral(expr ast.Expr, file string) bool {
	msg, ok := literalString(expr)
	if !ok {
		return false
	}
	lower := strings.ToLower(strings.TrimSpace(msg))
	if strings.HasPrefix(lower, "validation error") {
		return true
	}
	if !isWaitToolSource(file) {
		return false
	}
	for _, prefix := range waitToolSourcePrefixes {
		if strings.HasPrefix(lower, prefix) && (strings.Contains(lower, "must") || strings.Contains(lower, "required")) {
			return true
		}
	}
	return false
}

// literalString extracts the unquoted string from a string literal, a
// fmt.Sprintf whose first argument is a string literal, or a parenthesized
// form of either; false when the expression is not a plain literal.
func literalString(expr ast.Expr) (string, bool) {
	switch e := expr.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return "", false
		}
		unquoted, err := strconv.Unquote(e.Value)
		return unquoted, err == nil
	case *ast.CallExpr:
		if len(e.Args) == 0 {
			return "", false
		}
		return literalString(e.Args[0])
	case *ast.ParenExpr:
		return literalString(e.X)
	}
	return "", false
}

func isIdent(expr ast.Expr, name string) bool {
	id, ok := expr.(*ast.Ident)
	return ok && id.Name == name
}

func renderNode(fset *token.FileSet, n ast.Node) string {
	var sb strings.Builder
	if err := printer.Fprint(&sb, fset, n); err != nil {
		return "<unprintable>"
	}
	return sb.String()
}

// TestArgumentContractGuard_Scope pins the guard's own classifier so its
// scope cannot drift silently: the SDK prefix anywhere, the wait tools'
// prefix+phrase form only in their files, and neither the wait tools'
// execution failures nor unrelated prose.
func TestArgumentContractGuard_Scope(t *testing.T) {
	lit := func(s string) ast.Expr {
		expr, err := parser.ParseExpr(strconv.Quote(s))
		if err != nil {
			t.Fatalf("parse %q: %v", s, err)
		}
		return expr
	}
	cases := []struct {
		file string
		msg  string
		want bool
	}{
		{"delegate.go", "validation error: tasks is required", true},
		{"wait.go", "Validation error: x", true},
		{"wait.go", "wait: seconds must be a positive number", true},
		{"wait_delegation.go", "wait_for_one: delegate_id is required", true},
		{"wait_delegation.go", "wait_for_all: delegates must list at least one delegation id", true},
		// The wait tools' execution failures share the prefixes but carry no
		// contract phrase — never flagged.
		{"wait_delegation.go", "wait_for_one: no delegation registry in context", false},
		{"wait_delegation.go", "wait_for_all: unknown delegation id(s): del_9", false},
		// The wait prefixes outside the wait tools' files are not in scope.
		{"delegate.go", "wait_for_one: delegate_id is required", false},
		// Non-literal / unrelated prose.
		{"wait.go", "something else entirely", false},
	}
	for _, tc := range cases {
		if got := isArgumentContractLiteral(lit(tc.msg), tc.file); got != tc.want {
			t.Errorf("isArgumentContractLiteral(%q, %s) = %v, want %v", tc.msg, tc.file, got, tc.want)
		}
	}
	// A fmt.Sprintf whose format is a literal is seen through, like before.
	call := &ast.CallExpr{Args: []ast.Expr{lit("validation error: %s is required"), ast.NewIdent("name")}}
	if !isArgumentContractLiteral(call, "delegate.go") {
		t.Error("fmt.Sprintf over a literal validation-error format must be recognized")
	}
}
