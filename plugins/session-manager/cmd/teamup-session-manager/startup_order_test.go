package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"testing"
)

// Pin the real entrypoint's startup boundary: recovery must finish (and abort
// startup on error) before either background reconcilers or service admission.
func TestRestartRecoveryPrecedesServiceAdmission(t *testing.T) {
	file, err := parser.ParseFile(token.NewFileSet(), "main.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var body *ast.BlockStmt
	for _, decl := range file.Decls {
		if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "runService" {
			body = fn.Body
		}
	}
	if body == nil {
		t.Fatal("missing runService")
	}
	recovered, admission := false, false
	for _, stmt := range body.List {
		if branch, ok := stmt.(*ast.IfStmt); ok && hasCall(branch.Init, "native", "ReconcileRestart") {
			if recovered || len(branch.Body.List) != 1 || !returnsErr(branch.Body.List[0]) {
				t.Fatal("recovery error must abort startup")
			}
			binary, ok := branch.Cond.(*ast.BinaryExpr)
			if !ok || binary.Op != token.NEQ || !isIdent(binary.X, "err") || !isIdent(binary.Y, "nil") {
				t.Fatal("recovery result must be checked")
			}
			recovered = true
		}
		_, background := stmt.(*ast.GoStmt)
		serves := hasCall(stmt, "service", "Run")
		if (background || serves) && !recovered {
			t.Fatal("admission/reconciler started before restart recovery")
		}
		admission = admission || serves
	}
	if !recovered || !admission {
		t.Fatal("missing explicit recovery/admission boundary")
	}
}

func hasCall(node ast.Node, receiver, method string) bool {
	if node == nil {
		return false
	}
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if ok && isIdent(sel.X, receiver) && sel.Sel.Name == method {
			found = true
		}
		return true
	})
	return found
}
func isIdent(node ast.Node, want string) bool {
	id, ok := node.(*ast.Ident)
	return ok && id.Name == want
}
func returnsErr(stmt ast.Stmt) bool {
	ret, ok := stmt.(*ast.ReturnStmt)
	return ok && len(ret.Results) == 1 && isIdent(ret.Results[0], "err")
}
