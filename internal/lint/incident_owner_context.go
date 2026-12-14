package lint

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strconv"
)

// IncidentOwnerFiles are the incident owner functions (incident-containment
// ADR). They run inside the owner transaction and must pass its context to
// every query, so the transaction's deadline and cancellation reach each one.
const IncidentOwnerFiles = "internal/service/incident_owners*.go"

// detachedContexts are the context constructors that drop the caller's
// deadline or cancellation.
var detachedContexts = map[string]bool{"Background": true, "TODO": true, "WithoutCancel": true}

// CheckIncidentOwnerContexts refuses a detached context in the incident owner
// files under root: context.Background, context.TODO or context.WithoutCancel,
// under any import name, and a dot import of context, which would hide them.
func CheckIncidentOwnerContexts(root string) ([]string, error) {
	files, err := filepath.Glob(filepath.Join(root, IncidentOwnerFiles))
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no incident owner files match %s", IncidentOwnerFiles)
	}
	fset := token.NewFileSet()
	var findings []string
	for _, name := range files {
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		findings = append(findings, checkOwnerFileContexts(fset, root, file)...)
	}
	return findings, nil
}

func checkOwnerFileContexts(fset *token.FileSet, root string, file *ast.File) []string {
	where := func(pos token.Pos) string {
		p := fset.Position(pos)
		if rel, err := filepath.Rel(root, p.Filename); err == nil {
			p.Filename = filepath.ToSlash(rel)
		}
		return fmt.Sprintf("%s:%d", p.Filename, p.Line)
	}
	local := ""
	var findings []string
	for _, imp := range file.Imports {
		if path, _ := strconv.Unquote(imp.Path.Value); path != "context" {
			continue
		}
		local = "context"
		if imp.Name != nil {
			local = imp.Name.Name
		}
		if local == "." {
			findings = append(findings, where(imp.Pos())+": incident owner files must not dot-import context")
		}
	}
	if local == "" || local == "." || local == "_" {
		return findings
	}
	ast.Inspect(file, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || !detachedContexts[sel.Sel.Name] {
			return true
		}
		if id, ok := sel.X.(*ast.Ident); ok && id.Name == local {
			findings = append(findings, fmt.Sprintf("%s: incident owner uses context.%s; pass the owner transaction's context instead", where(sel.Pos()), sel.Sel.Name))
		}
		return true
	})
	return findings
}
