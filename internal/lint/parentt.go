package lint

import (
	"go/ast"
	"go/types"

	"golang.org/x/tools/go/analysis"
)

// ParentT is the parentt analyzer. In test files it reports a *testing.T that
// reaches, on another goroutine, a function that can end or skip the test, which
// testing allows only on the test's own goroutine. A goroutine is a go statement
// or a function literal given to a Go method (sync.WaitGroup, errgroup). "Can
// end" is judged for functions of the same package only, following their calls
// within it, and a T copied to another variable is not followed. Direct calls in
// a go statement are staticcheck SA2002's; it does not know Go methods.
var ParentT = newParentT()

// testEnders are the testing methods that call runtime.Goexit.
var testEnders = map[string]bool{"Fatal": true, "Fatalf": true, "FailNow": true, "Skip": true, "Skipf": true, "SkipNow": true}

func newParentT() *analysis.Analyzer {
	a := &analysis.Analyzer{Name: "parentt", Doc: "a goroutine is not handed a way to end the test"}
	a.Run = func(pass *analysis.Pass) (any, error) {
		if !inModule(pass.Pkg.Path()) {
			return nil, nil
		}
		funcs := map[*types.Func]*ast.FuncDecl{}
		var tests []*ast.File
		for _, file := range pass.Files {
			for _, decl := range file.Decls {
				if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil {
					if obj, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func); ok {
						funcs[obj] = fn
					}
				}
			}
			if isTestFile(fileName(pass, file.Package)) {
				tests = append(tests, file)
			}
		}
		for _, file := range tests {
			goroutineHandoffs(pass, file, funcs)
		}
		return nil, nil
	}
	return a
}

// goroutineHandoffs reports a *testing.T passed on another goroutine to a
// same-package function that can end the test.
func goroutineHandoffs(pass *analysis.Pass, file *ast.File, funcs map[*types.Func]*ast.FuncDecl) {
	report := func(call *ast.CallExpr, owns func(types.Object) bool) {
		callee := calledFunc(pass.TypesInfo, call)
		for i, arg := range call.Args {
			obj := testingTObject(pass.TypesInfo, arg)
			if obj != nil && !owns(obj) && canEndTest(pass.TypesInfo, funcs, callee, i, map[*types.Var]bool{}) {
				pass.Reportf(call.Pos(), "%s can end the test from this goroutine; return an error to the test goroutine instead", callee.Name())
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		lit, call := startedOn(node)
		if lit == nil {
			if call != nil { // go helper(t)
				report(call, func(types.Object) bool { return false })
			}
			return true
		}
		// The body can only own a T it declares, as t.Run's literal does. The
		// goroutine literal's own parameter is the caller's T.
		owns := func(obj types.Object) bool { return within(obj, lit.Body) }
		_, method := node.(*ast.CallExpr)
		var visit func(ast.Node) bool
		visit = func(node ast.Node) bool {
			// A goroutine started in this one is visited on its own, but its arguments
			// are evaluated here.
			if inner, call := startedOn(node); inner != nil || call != nil {
				if stmt, ok := node.(*ast.GoStmt); ok {
					if inner == nil {
						ast.Inspect(stmt.Call.Fun, visit)
					}
					for _, arg := range stmt.Call.Args {
						ast.Inspect(arg, visit)
					}
				}
				return false
			}
			if call, ok := node.(*ast.CallExpr); ok {
				report(call, owns)
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok && method && testEnders[sel.Sel.Name] {
					if obj := testingTObject(pass.TypesInfo, sel.X); obj != nil && !owns(obj) {
						pass.Reportf(call.Pos(), "%s ends the test from this goroutine; return an error to the test goroutine instead", sel.Sel.Name)
					}
				}
			}
			return true
		}
		ast.Inspect(lit.Body, visit)
		return true
	})
}

// startedOn is the function literal node runs on another goroutine, or the call
// it runs there when that is not a literal.
func startedOn(node ast.Node) (*ast.FuncLit, *ast.CallExpr) {
	switch n := node.(type) {
	case *ast.GoStmt:
		if lit, ok := n.Call.Fun.(*ast.FuncLit); ok {
			return lit, nil
		}
		return nil, n.Call
	case *ast.CallExpr:
		if sel, ok := n.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Go" && len(n.Args) == 1 {
			lit, _ := n.Args[0].(*ast.FuncLit)
			return lit, nil
		}
	}
	return nil, nil
}

// canEndTest reports whether fn can end the test passed as argument i, itself
// or through another function of this package.
func canEndTest(info *types.Info, funcs map[*types.Func]*ast.FuncDecl, fn *types.Func, i int, seen map[*types.Var]bool) bool {
	if fn == nil || funcs[fn] == nil {
		return false
	}
	params := fn.Signature().Params()
	if i >= params.Len() || seen[params.At(i)] {
		return false
	}
	param := params.At(i)
	seen[param] = true
	ends := false
	ast.Inspect(funcs[fn].Body, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return !ends
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && testEnders[sel.Sel.Name] && usesVar(info, sel.X, param) {
			ends = true
		}
		for j, arg := range call.Args {
			ends = ends || usesVar(info, arg, param) && canEndTest(info, funcs, calledFunc(info, call), j, seen)
		}
		return !ends
	})
	return ends
}

func usesVar(info *types.Info, expr ast.Expr, v *types.Var) bool {
	ident, ok := expr.(*ast.Ident)
	return ok && info.Uses[ident] == v
}

func calledFunc(info *types.Info, call *ast.CallExpr) *types.Func {
	var ident *ast.Ident
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		ident = fun
	case *ast.SelectorExpr:
		ident = fun.Sel
	case *ast.IndexExpr:
		ident, _ = fun.X.(*ast.Ident)
	}
	if ident == nil {
		return nil
	}
	fn, _ := info.Uses[ident].(*types.Func)
	if fn == nil {
		return nil
	}
	return fn.Origin()
}

// testingTObject is the variable expr names when it is a *testing.T.
func testingTObject(info *types.Info, expr ast.Expr) types.Object {
	ident, ok := expr.(*ast.Ident)
	if !ok || !isTestingT(info.TypeOf(ident)) {
		return nil
	}
	return info.Uses[ident]
}

func isTestingT(t types.Type) bool {
	pointer, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := pointer.Elem().(*types.Named)
	return ok && named.Obj().Name() == "T" && named.Obj().Pkg() != nil && named.Obj().Pkg().Path() == "testing"
}

func within(obj types.Object, node ast.Node) bool {
	return obj.Pos() >= node.Pos() && obj.Pos() < node.End()
}
