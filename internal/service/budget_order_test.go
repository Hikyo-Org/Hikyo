package service

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Every function that takes budget must authorize the caller first, because an
// org or instance bound is shared by everyone else who is admitted to it. The
// check is textual order inside one function: one of these calls has to appear
// above the first acquire. budget.go owns the primitives and is excluded.
// chargeTransit charges for its caller, so the check applies where it is called.
func TestBudgetIsAcquiredAfterAuthorization(t *testing.T) {
	authorizers := []string{"authorize", "authorizeKey", "AuthorizeKey", "authorizeAuditActor", "preflightAuthorize", "prepareTargetMutation", "Authorize"}
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	fset := token.NewFileSet()
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") || file == "budget.go" {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range parsed.Decls {
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Name.Name == "chargeTransit" {
				continue
			}
			var acquired, authorized token.Pos
			ast.Inspect(decl, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				var name string
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					name = fun.Name
				case *ast.SelectorExpr:
					name = fun.Sel.Name
				}
				if (name == "acquire" || name == "acquireWeighted" || name == "holdOnce" || name == "chargeTransit") && (!acquired.IsValid() || call.Pos() < acquired) {
					acquired = call.Pos()
				}
				if slices.Contains(authorizers, name) && (!authorized.IsValid() || call.Pos() < authorized) {
					authorized = call.Pos()
				}
				return true
			})
			if !acquired.IsValid() {
				continue
			}
			checked++
			if !authorized.IsValid() || authorized > acquired {
				t.Errorf("%s: budget acquired before the caller is authorized", fset.Position(acquired))
			}
		}
	}
	// The scan must keep finding the call sites it exists to check.
	if checked < 5 {
		t.Fatalf("found %d functions that acquire budget, want at least 5", checked)
	}
}
