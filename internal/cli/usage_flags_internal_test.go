package cli

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// cliSources parses the package's non-test files, every build tag included.
func cliSources(t *testing.T) (*token.FileSet, []*ast.File) {
	t.Helper()
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	var files []*ast.File
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".go") || strings.HasSuffix(e.Name(), "_test.go") {
			continue
		}
		f, err := parser.ParseFile(fset, e.Name(), nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		files = append(files, f)
	}
	return fset, files
}

// flagNameArg maps each flag.FlagSet registration method to the position of
// its name argument.
var flagNameArg = map[string]int{
	"Bool": 0, "BoolFunc": 0, "Duration": 0, "Float64": 0, "Func": 0, "Int": 0, "Int64": 0,
	"String": 0, "Uint": 0, "Uint64": 0,
	"BoolVar": 1, "DurationVar": 1, "Float64Var": 1, "IntVar": 1, "Int64Var": 1, "StringVar": 1,
	"TextVar": 1, "UintVar": 1, "Uint64Var": 1, "Var": 1,
}

// unlistedFlags are the registered flags help leaves out on purpose.
var unlistedFlags = map[string]string{
	"adapter target --account":       "Cloudflare spelling of --owner",
	"adapter target --script":        "Cloudflare spelling of --repo",
	"adapter target --pages-project": "Cloudflare spelling of --repo",
}

// TestEveryFlagIsInUsage keeps help from omitting a flag. A flag whose verb is
// a literal (or starts with one, as in "org "+sub) must appear in that verb's
// help slice. A flag registered by a shared helper, or under a computed verb,
// only has to appear somewhere in the help. A slice covers a whole verb family,
// so a flag listed for one subverb satisfies its siblings.
func TestEveryFlagIsInUsage(t *testing.T) {
	t.Parallel()
	fset, files := cliSources(t)
	seen := 0
	for _, file := range files {
		var stack []ast.Node
		ast.Inspect(file, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, node)
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			sel, ok := call.Fun.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			// Every registration method takes at least three arguments, which
			// tells them apart from the String() and Int() methods of values.
			at, ok := flagNameArg[sel.Sel.Name]
			if !ok || len(call.Args) < 3 {
				return true
			}
			names := stringValues(call.Args[at], stack)
			if len(names) == 0 {
				t.Errorf("%s: flag name is not a string literal or a range over literals, so help cannot be checked", fset.Position(call.Pos()))
				return true
			}
			verb := flagVerb(stack)
			help := usageText + verbosityHelp
			if verb != "" {
				var b strings.Builder
				if !HelpFromText(&b, usageText, strings.Fields(verb)) {
					t.Errorf("%s: verb %q has no help entry", fset.Position(call.Pos()), verb)
				}
				help = b.String()
			}
			for _, name := range names {
				seen++
				if unlistedFlags[verb+" --"+name] != "" {
					continue
				}
				if !regexp.MustCompile(`(^|[^a-z0-9-])--?` + regexp.QuoteMeta(name) + `([^a-z0-9-]|$)`).MatchString(help) {
					t.Errorf("%s: help for %q does not mention --%s; add it to usageText", fset.Position(call.Pos()), verb, name)
				}
			}
			return true
		})
	}
	if seen == 0 {
		t.Fatal("found no flag registrations")
	}
}

// flagVerb is the literal command path of the parseCommon or flag.NewFlagSet
// call that owns the registration at the top of stack, or "" when there is none.
func flagVerb(stack []ast.Node) string {
	at := stack[len(stack)-1].Pos()
	for i := len(stack) - 1; i >= 0; i-- {
		if call, ok := stack[i].(*ast.CallExpr); ok && callName(call) == "parseCommon" {
			return literalPrefix(call.Args[0])
		}
		fn, ok := stack[i].(*ast.FuncDecl)
		if !ok {
			continue
		}
		verb := ""
		ast.Inspect(fn, func(node ast.Node) bool {
			// The nearest flag set before the registration owns it.
			if call, ok := node.(*ast.CallExpr); ok && callName(call) == "NewFlagSet" && call.Pos() < at {
				verb = strings.TrimPrefix(literalPrefix(call.Args[0]), "hikyo ")
			}
			return true
		})
		return verb
	}
	return ""
}

// literalPrefix is the leading string literal of expr, trimmed.
func literalPrefix(expr ast.Expr) string {
	for {
		binary, ok := expr.(*ast.BinaryExpr)
		if !ok {
			break
		}
		expr = binary.X
	}
	lit, ok := expr.(*ast.BasicLit)
	if !ok {
		return ""
	}
	value, _ := strconv.Unquote(lit.Value)
	return strings.TrimSpace(value)
}

// stringValues is what expr can name: itself when it is a literal, or every
// element when it is the value of an enclosing range over a literal list.
func stringValues(expr ast.Expr, stack []ast.Node) []string {
	if _, ok := expr.(*ast.BasicLit); ok {
		return []string{literalPrefix(expr)}
	}
	ident, ok := expr.(*ast.Ident)
	if !ok {
		return nil
	}
	for i := len(stack) - 1; i >= 0; i-- {
		loop, ok := stack[i].(*ast.RangeStmt)
		if !ok {
			continue
		}
		if value, ok := loop.Value.(*ast.Ident); !ok || value.Name != ident.Name {
			continue
		}
		list, ok := loop.X.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		var out []string
		for _, element := range list.Elts {
			out = append(out, literalPrefix(element))
		}
		return out
	}
	return nil
}

func callName(call *ast.CallExpr) string {
	switch fun := call.Fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// TestEveryParsingHandlerAccountsForPositionals keeps a handler from silently
// dropping a surplus argument. A function that parses flags must check or read
// the positionals itself, or hand its commonFlags to a function that does.
// Reading only the first one is not enough, and neither is a count in one case of
// the switch on the subverb: every case needs its own, or one before the switch.
func TestEveryParsingHandlerAccountsForPositionals(t *testing.T) {
	t.Parallel()
	fset, files := cliSources(t)
	var funcs []*ast.FuncDecl
	for _, file := range files {
		for _, decl := range file.Decls {
			// The two parsing primitives hand the positionals to their caller.
			if fn, ok := decl.(*ast.FuncDecl); ok && fn.Body != nil && fn.Name.Name != "parseCommon" && fn.Name.Name != "parseInterspersed" {
				funcs = append(funcs, fn)
			}
		}
	}
	// takers are the functions that receive commonFlags and account for them.
	takers := map[string]bool{}
	// accounts reports whether scope counts the positionals: outside any switch, or
	// in every case of the switch that chooses the subverb. Reading only the first
	// one, as positional() does, is how the others get lost. copies are the variables
	// that hold all of them.
	var accounts func(scope ast.Node, copies map[string]bool) bool
	accounts = func(scope ast.Node, copies map[string]bool) bool {
		found := false
		whole := func(expr ast.Expr) bool {
			switch e := expr.(type) {
			case *ast.Ident:
				return copies[e.Name]
			case *ast.SelectorExpr:
				return e.Sel.Name == "positionals"
			}
			return false
		}
		var switches []*ast.SwitchStmt
		ast.Inspect(scope, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.SwitchStmt:
				switches = append(switches, n)
				return false
			case *ast.IfStmt: // if sub == "x" { check } speaks for x only
				if onlyOneSubverb(n.Cond) && n.Else == nil {
					return false
				}
			case *ast.AssignStmt:
				call, ok := n.Rhs[0].(*ast.CallExpr)
				if ident, isIdent := n.Lhs[0].(*ast.Ident); isIdent && (whole(n.Rhs[0]) || ok && callName(call) == "parseInterspersed") {
					copies[ident.Name] = ident.Name != "_"
				}
			case *ast.CallExpr:
				switch name := callName(n); {
				case name == "checkNoPositionals", name == "checkTarget", name == "NArg", takers[name]:
					found = true
				default: // counted by len, or handed on whole
					found = found || slices.ContainsFunc(n.Args, whole)
				}
			}
			return true
		})
		for _, s := range switches {
			all := len(s.Body.List) > 0
			for _, clause := range s.Body.List {
				if c := clause.(*ast.CaseClause); c.List != nil { // the default refuses the subverb
					all = all && accounts(c, copies)
				}
			}
			found = found || all
		}
		return found
	}
	for grew := true; grew; {
		grew = false
		for _, fn := range funcs {
			if !takers[fn.Name.Name] && takesCommonFlags(fn) && accounts(fn.Body, map[string]bool{}) {
				takers[fn.Name.Name], grew = true, true
			}
		}
	}
	seen := 0
	for _, fn := range funcs {
		// The scopes that parse flags: the innermost case holding the call, or fn.
		var stack []ast.Node
		scopes := map[ast.Node]bool{}
		ast.Inspect(fn.Body, func(node ast.Node) bool {
			if node == nil {
				stack = stack[:len(stack)-1]
				return true
			}
			stack = append(stack, node)
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if name := callName(call); name != "parseCommon" && name != "parseInterspersed" && name != "NewFlagSet" {
				return true
			}
			var scope ast.Node = fn.Body
			for _, outer := range stack {
				if clause, ok := outer.(*ast.CaseClause); ok {
					scope = clause
				}
			}
			scopes[scope] = true
			return true
		})
		for scope := range scopes {
			seen++
			if !accounts(scope, map[string]bool{}) {
				t.Errorf("%s: %s parses flags and ignores surplus arguments; call flags.checkNoPositionals or read flags.positionals", fset.Position(scope.Pos()), fn.Name.Name)
			}
		}
	}
	if seen == 0 {
		t.Fatal("found no flag-parsing function")
	}
}

// onlyOneSubverb reports whether cond needs sub to equal one value.
func onlyOneSubverb(cond ast.Expr) bool {
	b, ok := cond.(*ast.BinaryExpr)
	if !ok {
		return false
	}
	if b.Op == token.LAND {
		return onlyOneSubverb(b.X) || onlyOneSubverb(b.Y)
	}
	ident, ok := b.X.(*ast.Ident)
	return ok && b.Op == token.EQL && ident.Name == "sub"
}

func takesCommonFlags(fn *ast.FuncDecl) bool {
	for _, field := range fn.Type.Params.List {
		if ident, ok := field.Type.(*ast.Ident); ok && ident.Name == "commonFlags" {
			return true
		}
	}
	return false
}
