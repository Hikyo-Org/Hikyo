package cli

import (
	"bytes"
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/api/apigen"
	"github.com/Hikyo-Org/hikyo/internal/repscan"
)

// A table cleans every cell as a name unless the column says otherwise.
func TestTableCellsAreCleanedAsNames(t *testing.T) {
	render := func(table Table, format Format) string {
		t.Helper()
		var out bytes.Buffer
		if err := Render(&out, format, table); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}

	list := apigen.EnvironmentList{Items: []apigen.Environment{
		{Id: "env_1", Name: "a\u200db"}, {Id: "env_2", Name: `a\u200db`},
	}}
	got := render(environmentTable(list), FormatTable)
	for _, want := range []string{`env_1  a\u200db `, `env_2  a\\u200db `} {
		if !strings.Contains(got, want) {
			t.Errorf("environment table lacks %q:\n%s", want, got)
		}
	}
	if got := render(environmentTable(list), FormatJSON); !strings.Contains(got, `"a\\u200db"`) || strings.Contains(got, `\\\\`) {
		t.Errorf("JSON names changed:\n%s", got)
	}

	name := "a\u200db"
	label := Table{Columns: []string{"PRINCIPAL"}, KeepBackslashes: []string{"PRINCIPAL"}, Rows: [][]string{{idWithName("usr_1", &name)}}}
	if got := render(label, FormatTable); !strings.Contains(got, `usr_1 (a\u200db)`) {
		t.Errorf("a cleaned label was cleaned again:\n%s", got)
	}

	found := render(scanTable([]repscan.Finding{{Path: `C:\users\xampp`, Line: 3}}), FormatTable)
	if !strings.Contains(found, `C:\users\xampp:3`) {
		t.Errorf("a file path changed:\n%s", found)
	}
}

// A renamed header must not drop its column from KeepBackslashes or Verbatim.
func TestTableColumnListsNameRealColumns(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	fset := token.NewFileSet()
	vars := map[string]ast.Expr{}
	var tables []*ast.CompositeLit
	for _, file := range files {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(fset, file, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		ast.Inspect(parsed, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.ValueSpec:
				for i, id := range n.Names {
					if i < len(n.Values) {
						vars[id.Name] = n.Values[i]
					}
				}
			case *ast.CompositeLit:
				if id, ok := n.Type.(*ast.Ident); ok && id.Name == "Table" {
					tables = append(tables, n)
				}
			}
			return true
		})
	}
	texts := func(expr ast.Expr) []string {
		if id, ok := expr.(*ast.Ident); ok {
			expr = vars[id.Name]
		}
		lit, ok := expr.(*ast.CompositeLit)
		if !ok {
			return nil
		}
		var out []string
		for _, element := range lit.Elts {
			if s, ok := element.(*ast.BasicLit); ok {
				text, err := strconv.Unquote(s.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, text)
			}
		}
		return out
	}
	checked := 0
	for _, table := range tables {
		fields := map[string][]string{}
		for _, element := range table.Elts {
			if kv, ok := element.(*ast.KeyValueExpr); ok {
				if key, ok := kv.Key.(*ast.Ident); ok {
					fields[key.Name] = texts(kv.Value)
				}
			}
		}
		for _, field := range []string{"KeepBackslashes", "Verbatim"} {
			for _, column := range fields[field] {
				checked++
				if !slices.Contains(fields["Columns"], column) {
					t.Errorf("%s: %s names %q, which is not a column", fset.Position(table.Pos()), field, column)
				}
			}
		}
	}
	if checked == 0 {
		t.Fatal("no column list found; the scan is broken")
	}
}
