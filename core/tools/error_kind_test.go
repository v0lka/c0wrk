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
// c0wrk tool may report a "validation error:" argument-contract refusal
// through a plain sdktools.ErrorResult or a bare ToolResult{IsError: true} —
// those constructors keep the zero kind, so the typed class would never reach
// the emitter and the tool card. The scan is AST-based (comments and string
// literals that merely mention the pattern are ignored).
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
				if sel.Sel.Name == "ErrorResult" && len(node.Args) > 0 && isValidationErrorLiteral(node.Args[0]) {
					t.Errorf("%s: plain ErrorResult carries a \"validation error\" text (use sdktools.InvalidCallResult): %s",
						fset.Position(node.Pos()), renderNode(fset, node))
				}
			case *ast.CompositeLit:
				if !isToolResultType(node.Type) {
					return true
				}
				var contentIsValidation, isErrorTrue bool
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
						contentIsValidation = isValidationErrorLiteral(kv.Value)
					case "IsError":
						isErrorTrue = isIdent(kv.Value, "true")
					}
				}
				if contentIsValidation && isErrorTrue {
					t.Errorf("%s: bare ToolResult{IsError: true} carries a \"validation error\" text (use sdktools.InvalidCallResult): %s",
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

// isValidationErrorLiteral reports whether expr is a string literal (or a
// fmt.Sprintf whose format is a string literal) starting with the
// "validation error" contract prefix.
func isValidationErrorLiteral(expr ast.Expr) bool {
	switch e := expr.(type) {
	case *ast.BasicLit:
		return e.Kind == token.STRING && isValidationErrorMessage(e.Value)
	case *ast.CallExpr:
		// fmt.Sprintf("validation error: …", …) — a bare Sprintf is accepted
		// too so the guard does not depend on the import alias.
		if len(e.Args) == 0 {
			return false
		}
		return isValidationErrorLiteral(e.Args[0])
	case *ast.ParenExpr:
		return isValidationErrorLiteral(e.X)
	}
	return false
}

func isValidationErrorMessage(quoted string) bool {
	unquoted, err := strconv.Unquote(quoted)
	if err != nil {
		return false
	}
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(unquoted)), "validation error")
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
