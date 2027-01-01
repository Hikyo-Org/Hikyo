package lint

import (
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/callgraph"
	"golang.org/x/tools/go/callgraph/cha"
	"golang.org/x/tools/go/callgraph/vta"
	"golang.org/x/tools/go/packages"
	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// connectionExceptions are calls the static graph cannot clear. The search
// stops at each, so an entry must hold for every caller.
var connectionExceptions = map[string]string{
	"(*store.Coordination).CurrentSelfConfigGeneration": "a read uses the transaction its context carries",
	"crypto.VerifyExistingHierarchy":                    "escrow passes the open transaction's own key repository",
	"(*crypto.Keyring).ForProject$1$1":                  "the reader ForProject gives ProjectLookup.Sealer, which also runs a transaction's own reader; ForProject itself is still found through CreateTier3",
	"(*app.bootstrapDeployment).DecisionCommand":        "one background worker per node reconciles rollouts, one at a time",
}

// A transaction holds a pooled connection. Code that runs inside one and takes
// another can wait for connections held by callers waiting the same way, until
// the transaction deadline. Every function that receives a transaction, through
// its authorizer or a coordinationTx, is therefore followed through the module's
// call graph. Callbacks run by code outside the module are not followed.
func TestTransactionsTakeNoSecondConnection(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Dir: "../..", Mode: packages.NeedName | packages.NeedFiles |
		packages.NeedCompiledGoFiles | packages.NeedImports | packages.NeedExportFile | packages.NeedTypes |
		packages.NeedTypesSizes | packages.NeedTypesInfo | packages.NeedSyntax}, "./internal/...", "./cmd/hikyo")
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(pkgs) > 0 {
		t.Fatal("the module does not load")
	}
	program, _ := ssautil.Packages(pkgs, ssa.InstantiateGenerics)
	program.Build()
	graph := vta.CallGraph(ssautil.AllFunctions(program), cha.CallGraph(program))

	const module = "github.com/Hikyo-Org/hikyo/internal/"
	name := func(f *ssa.Function) string { return strings.ReplaceAll(f.String(), module, "") }
	inTransaction := func(f *ssa.Function) bool {
		return slices.ContainsFunc(f.Params, func(p *ssa.Parameter) bool {
			t := p.Type().String()
			return t == "*"+module+"authz.TxAuthorizer" || t == "*"+module+"store.coordinationTx"
		})
	}
	used := map[string]bool{}
	// reach returns the shortest call path from an edge to a pooled connection.
	reach := func(first *callgraph.Edge) []string {
		type step struct {
			node *callgraph.Node
			path []string
		}
		seen := map[*callgraph.Node]bool{}
		for queue := []step{{first.Callee, nil}}; len(queue) > 0; queue = queue[1:] {
			at := queue[0]
			f := at.node.Func
			// Functions inside a transaction are checked on their own.
			if seen[at.node] || inTransaction(f) || !strings.Contains(f.String(), module) {
				continue
			}
			seen[at.node] = true
			if connectionExceptions[name(f)] != "" {
				used[name(f)] = true
				continue
			}
			path := append(slices.Clone(at.path), name(f))
			if strings.HasPrefix(name(f), "(*store.postgresPool).") || strings.HasPrefix(name(f), "(*store.DB).Begin") {
				return path
			}
			for _, edge := range at.node.Out {
				queue = append(queue, step{edge.Callee, path})
			}
		}
		return nil
	}
	roots := 0
	for f, node := range graph.Nodes {
		if f == nil || !inTransaction(f) || strings.HasPrefix(name(f), "store/tx.") {
			continue
		}
		roots++
		for _, edge := range node.Out {
			if path := reach(edge); path != nil {
				t.Errorf("%s: %s takes a second pooled connection inside a transaction: %s",
					program.Fset.Position(edge.Pos()), name(f), strings.Join(path, " -> "))
			}
		}
	}
	if roots == 0 {
		t.Error("no transaction functions found; the check proves nothing")
	}
	for exception := range connectionExceptions {
		if !used[exception] {
			t.Errorf("exception %s is no longer reached; remove it", exception)
		}
	}
}
