package ci_test

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// A Go package that ci.yml's supply-chain-checks job runs through `go test` is
// not scanned wholesale: a shell or Python file under it is an input only when
// a test that the job's -run filter selects can run it. The derivation reads the
// package's Go sources, starts from the selected tests plus everything that runs
// regardless of -run (TestMain, init, Example*, package-level initializers that
// call something), follows
// every package-level name they mention, and keeps each code file that any
// string literal (or run of Join arguments) in that closure names.
//
// An exec.Command call whose program is built at run time, or an interpreter
// call that names no tracked script, hides what it runs from a static read.
// Such a site must be declared in supplyChainGoExecs with the scripts it can
// run; a new one fails until it is, and a declaration with no such site left
// fails too. A data file (workflow YAML, registry JSON) is an input when a
// selected node reads it: it names a tracked path, or a filepath.Glob pattern that matches
// tracked files, and either calls a file-reading os/filepath primitive itself or passes the
// path to a package-level function that does. A node that reads nothing and merely names a
// path (planner samples, API paths) adds none.

// supplyChainGoExecs maps "file:function" of each opaque exec site to the
// repository scripts it may run (none: it runs only system tools or built binaries).

type goNode struct {
	name  string
	seed  bool
	file  string
	refs  map[string]bool
	lits  []string
	execs []goExec
	// reads: the node calls a file-reading primitive itself. helperLits: the literals it passes
	// to each package-level function it calls by name, which reads them when that function reads.
	reads      bool
	helperLits map[string][]string
}

type goExec struct {
	program   string // literal program, "" when built at run time
	args      []string
	allLit    bool // every argument after the program is a string literal
	hasTokens bool
	opaque    bool // exec.Cmd literal, os.StartProcess, syscall.Exec: nothing static to read
}

type goPackage struct {
	dir   string
	nodes map[string][]*goNode
	all   []*goNode
}

func goString(e ast.Expr) (string, bool) {
	l, ok := e.(*ast.BasicLit)
	if !ok || l.Kind != token.STRING {
		return "", false
	}
	s, err := strconv.Unquote(l.Value)
	return s, err == nil
}

func goSelector(e ast.Expr, pkgs ...string) (string, bool) {
	sel, ok := e.(*ast.SelectorExpr)
	if !ok {
		return "", false
	}
	id, ok := sel.X.(*ast.Ident)
	if !ok {
		return "", false
	}
	for _, p := range pkgs {
		if id.Name == p {
			return sel.Sel.Name, true
		}
	}
	return "", false
}

// goLiterals returns the string literals under n, plus each maximal run of
// literal arguments of a filepath.Join or path.Join call joined into one path.
func goLiterals(n ast.Node) (out []string) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.BasicLit:
			if s, ok := goString(x); ok {
				out = append(out, s)
			}
		case *ast.CallExpr:
			if name, ok := goSelector(x.Fun, "filepath", "path"); ok && name == "Join" {
				var run []string
				flush := func() {
					if len(run) > 1 {
						out = append(out, path.Join(run...))
					}
					run = nil
				}
				for _, a := range x.Args {
					if s, ok := goString(a); ok {
						run = append(run, s)
						continue
					}
					flush()
				}
				flush()
			}
		}
		return true
	})
	return out
}

// goReadPrimitives are the os, filepath and fs calls that read a repository path.
var goReadPrimitives = map[string]bool{"ReadFile": true, "Open": true, "OpenFile": true, "Stat": true, "Lstat": true, "ReadDir": true, "Glob": true, "Walk": true, "WalkDir": true}

func newGoNode(fset *token.FileSet, file, name string, seed bool, n ast.Node) *goNode {
	g := &goNode{name: name, seed: seed, file: file, refs: map[string]bool{}, lits: goLiterals(n), helperLits: map[string][]string{}}
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CompositeLit:
			// An exec.Cmd built field by field hides its Path and Args from a static read.
			if name, ok := goSelector(x.Type, "exec"); ok && name == "Cmd" {
				g.execs = append(g.execs, goExec{opaque: true})
			}
		case *ast.Ident:
			g.refs[x.Name] = true
		case *ast.CallExpr:
			if id, ok := x.Fun.(*ast.Ident); ok {
				for _, a := range x.Args {
					g.helperLits[id.Name] = append(g.helperLits[id.Name], goLiterals(a)...)
				}
			}
			if name, ok := goSelector(x.Fun, "os", "filepath", "fs"); ok && goReadPrimitives[name] {
				g.reads = true
			}
			if name, ok := goSelector(x.Fun, "os", "syscall"); ok && (name == "StartProcess" || name == "Exec" || name == "ForkExec") {
				g.execs = append(g.execs, goExec{opaque: true})
				return true
			}
			name, ok := goSelector(x.Fun, "exec")
			if !ok || (name != "Command" && name != "CommandContext") {
				return true
			}
			args := x.Args
			if name == "CommandContext" && len(args) > 0 {
				args = args[1:]
			}
			e := goExec{allLit: true}
			if len(args) > 0 {
				e.program, _ = goString(args[0])
			}
			for i, a := range args {
				e.args = append(e.args, goLiterals(a)...)
				if _, lit := goString(a); !lit && i > 0 {
					e.allLit = false
				}
			}
			g.execs = append(g.execs, e)
		}
		return true
	})
	return g
}

func parseGoPackage(r supplyChainRepo, dir string) (*goPackage, error) {
	pkg := &goPackage{dir: dir, nodes: map[string][]*goNode{}}
	fset := token.NewFileSet()
	var files []string
	for f := range r.files {
		if path.Dir(f) == dir && path.Ext(f) == ".go" {
			files = append(files, f)
		}
	}
	sort.Strings(files)
	add := func(n *goNode) {
		pkg.nodes[n.name] = append(pkg.nodes[n.name], n)
		pkg.all = append(pkg.all, n)
	}
	for _, f := range files {
		file, err := parser.ParseFile(fset, f, r.files[f], parser.SkipObjectResolution)
		if err != nil {
			return nil, err
		}
		for _, imp := range file.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == "os/exec" && imp.Name != nil {
				return nil, fmt.Errorf("%s imports os/exec as %s; the exec derivation matches the name exec", f, imp.Name.Name)
			}
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				seed := d.Recv == nil && (name == "init" || name == "TestMain" || strings.HasPrefix(name, "Example"))
				add(newGoNode(fset, f, name, seed, d))
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						for _, id := range v.Names {
							// An initializer that calls something runs whatever -run says.
							n := newGoNode(fset, f, id.Name, false, v)
							ast.Inspect(v, func(x ast.Node) bool {
								_, call := x.(*ast.CallExpr)
								n.seed = n.seed || call
								return true
							})
							add(n)
						}
					}
				}
			}
		}
	}
	return pkg, nil
}

// closure returns the nodes a go test run of the package reaches: the tests
// the filter selects (every test when nil), the always-running seeds, and what
// they mention.
func (p *goPackage) closure(filter *regexp.Regexp) []*goNode {
	seen := map[*goNode]bool{}
	var queue []*goNode
	push := func(n *goNode) {
		if !seen[n] {
			seen[n] = true
			queue = append(queue, n)
		}
	}
	for _, n := range p.all {
		// go test -run selects Fuzz targets too, running their seed corpora.
		isTest := strings.HasSuffix(n.file, "_test.go") && (strings.HasPrefix(n.name, "Test") || strings.HasPrefix(n.name, "Fuzz")) && n.name != "TestMain"
		if n.seed || (isTest && (filter == nil || filter.MatchString(n.name))) {
			push(n)
		}
	}
	for len(queue) > 0 {
		n := queue[0]
		queue = queue[1:]
		for ref := range n.refs {
			for _, m := range p.nodes[ref] {
				push(m)
			}
		}
	}
	var out []*goNode
	for n := range seen {
		out = append(out, n)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].file+out[i].name < out[j].file+out[j].name })
	return out
}

// goSystemTools run no repository code from a static read's point of view. git is accepted
// whatever its arguments: the tests run it on repositories they create under a temporary
// directory with ambient configuration isolated (hooks live in the repository's own config, and
// the job reaches the tracked hooks through the scripts its steps name). go is accepted only for
// subcommands that do not execute the repository's code (see goToolOK); go test, go run and
// go generate must be declared in supplyChainGoExecs.
var goSystemTools = map[string]bool{"git": true, "jq": true, "ps": true, "go": true}

var goPassiveSubcommands = map[string]bool{"list": true, "env": true, "build": true, "mod": true, "version": true, "vet": true}

func goToolOK(e goExec) bool {
	if e.opaque || !goSystemTools[e.program] {
		return false
	}
	if e.program != "go" {
		return true
	}
	return e.allLit && len(e.args) > 1 && goPassiveSubcommands[e.args[1]]
}

var goInterpreters = map[string]bool{"sh": true, "bash": true, "python3": true, "python": true, "/bin/sh": true, "/bin/bash": true}

// goScript returns the tracked code file a literal names, from the Go file's
// directory or the repository root.
func (r supplyChainRepo) goScript(lit, from string) (string, bool) {
	for _, token := range supplyChainToken.FindAllString(lit, -1) {
		if p, ok := r.resolve(token, from); ok && !r.isDir(p) && isCode(p) {
			return p, true
		}
	}
	return "", false
}

// dataLits are the literals of the node that a file read can reach: all of them when the node
// calls a read primitive itself (a path list it loops over, a Join run it reads), and only the
// arguments it passes to a package-level function that does (readRepoFile(t, "x")) when it does
// not. A path a test merely names, such as a planner sample, an API path or an expected-text
// list in a node that reads nothing itself, stays out. shortcut: a path reaching a reader
// through a variable of a node that reads nothing itself is missed; widen if one ever matters.
func (n *goNode) dataLits(pkg *goPackage) []string {
	if n.reads {
		return n.lits
	}
	var out []string
	for name, lits := range n.helperLits {
		for _, h := range pkg.nodes[name] {
			if h.reads {
				out = append(out, lits...)
				break
			}
		}
	}
	return out
}

// goDataFiles returns the tracked non-code files a string literal of the closure reads: the
// literal is a slash-containing path (a Join run is already one literal) that is a tracked
// file, or a filepath.Glob-style pattern that matches tracked files, from the repository
// root or from the Go file's directory. Code files are the exec derivation's business, and
// a single word is no path (it may be a map key or a flag). A pattern is a literal with a
// glob metacharacter and a slash.
func (r supplyChainRepo) goDataFiles(lit, from string) (out []string) {
	if !strings.Contains(lit, "/") || strings.ContainsAny(lit, " \t\n:") || strings.HasPrefix(lit, "/") {
		return nil
	}
	lit = strings.TrimPrefix(lit, "./")
	for _, base := range []string{"", path.Dir(from)} {
		pattern := path.Join(base, lit)
		if !strings.ContainsAny(lit, "*?[") {
			if _, ok := r.files[pattern]; ok && !isCode(pattern) && path.Ext(pattern) != ".go" {
				out = append(out, pattern)
			}
			continue
		}
		for f := range r.files {
			if ok, _ := path.Match(pattern, f); ok && !isCode(f) && path.Ext(f) != ".go" {
				out = append(out, f)
			}
		}
	}
	return out
}

type goExecResult struct {
	scripts map[string]string // tracked script -> origin
	data    map[string]string // tracked data file a selected test reads or globs -> origin
	opaque  map[string]bool   // "file:function" of each exec site a static read cannot see through
}

func (r supplyChainRepo) goExecs(dir string, filter *regexp.Regexp) (goExecResult, error) {
	pkg, err := parseGoPackage(r, dir)
	if err != nil {
		return goExecResult{}, err
	}
	res := goExecResult{scripts: map[string]string{}, data: map[string]string{}, opaque: map[string]bool{}}
	for _, n := range pkg.closure(filter) {
		for _, lit := range n.dataLits(pkg) {
			for _, p := range r.goDataFiles(lit, n.file) {
				if _, dup := res.data[p]; !dup {
					res.data[p] = fmt.Sprintf("go test ./%s reads it via %s in %s", dir, n.name, path.Base(n.file))
				}
			}
		}
		for _, lit := range n.lits {
			for _, token := range supplyChainToken.FindAllString(lit, -1) {
				if p, ok := r.resolve(token, n.file); ok && !r.isDir(p) && isCode(p) {
					if _, dup := res.scripts[p]; !dup {
						res.scripts[p] = fmt.Sprintf("go test ./%s via %s in %s", dir, n.name, path.Base(n.file))
					}
				}
			}
		}
		for _, e := range n.execs {
			site := n.file + ":" + n.name
			named := false
			for _, a := range e.args {
				_, ok := r.goScript(a, n.file)
				named = named || ok
			}
			// A system tool is fine unless it is go with a subcommand that runs repository code; any
			// other program must name a tracked script in its literal arguments.
			if e.opaque || (!goToolOK(e) && (goSystemTools[e.program] || e.program == "" || !named)) {
				res.opaque[site] = true
			}
		}
	}
	return res, nil
}

var supplyChainRunFlag = regexp.MustCompile(`-run[= ]\s*(?:'([^']*)'|"([^"]*)"|(\S+))`)

// supplyChainGoRuns maps each package directory a `go test` line names to the
// -run filter that line applies; nil means every test. Several lines for one
// package are alternatives: any unfiltered line makes the package unfiltered.
func supplyChainGoRuns(runs map[string]string) (map[string]*regexp.Regexp, error) {
	unfiltered := map[string]bool{}
	pats := map[string][]string{}
	for step, run := range runs {
		for _, line := range strings.Split(run, "\n") {
			if !strings.Contains(line, "go test") {
				continue
			}
			if strings.HasSuffix(strings.TrimSpace(line), `\`) {
				return nil, fmt.Errorf("step %q: a go test line continues past its end; write it on one line", step)
			}
			filter := ""
			// go test applies the last -run, so two on a line cannot be told apart statically.
			if ms := supplyChainRunFlag.FindAllStringSubmatch(line, -1); len(ms) > 1 {
				return nil, fmt.Errorf("step %q: go test line has %d -run flags; use one", step, len(ms))
			} else if len(ms) == 1 {
				m := ms[0]
				filter = m[1] + m[2] + m[3]
				if filter == "" || strings.ContainsAny(filter, "`") || strings.Contains(filter, "${") || strings.Contains(filter, "$(") || strings.Contains(filter, "/") {
					return nil, fmt.Errorf("step %q: go test -run %q is not a plain test-name filter", step, filter)
				}
			}
			for _, tok := range strings.Fields(line) {
				if !strings.HasPrefix(tok, "./") {
					continue
				}
				dir := path.Clean(tok)
				if filter == "" {
					unfiltered[dir] = true
				} else {
					pats[dir] = append(pats[dir], filter)
				}
			}
		}
	}
	out := map[string]*regexp.Regexp{}
	for dir, ps := range pats {
		if unfiltered[dir] {
			continue
		}
		re, err := regexp.Compile("(?:" + strings.Join(ps, ")|(?:") + ")")
		if err != nil {
			return nil, err
		}
		out[dir] = re
	}
	for dir := range unfiltered {
		out[dir] = nil
	}
	return out, nil
}

// system* sites run programs outside the repository (git, the built hikyo
// binary, cosign, the host bash); workflow* sites run a workflow step's shell,
// which is why the scripts the step names are listed.
var supplyChainGoExecs = map[string][]string{
	"scripts/ci/pr-gate/command.go:gateCommand":                                                                                  nil,
	"scripts/ci/pr-gate/queue_dco_reuse_test.go:newAdmissionDCOFixture":                                                          nil,
	"scripts/ci/pr-gate/queue_dco_test.go:TestQueueDCOIsolatesEveryGitSubprocessFromAmbientConfiguration":                        nil,
	"scripts/ci/pr-gate/queue_merge_test.go:TestQueueDCOCleanMergeHydratesFilteredObjectsWithoutCheckout":                        nil,
	"scripts/ci/pr-gate/queue_merge_test.go:newQueueMergeFixture":                                                                nil,
	"scripts/ci/pr-gate/read_retry_test.go:TestTransientGitHubRead":                                                              nil,
	"internal/app/automatic_bundle_format.go:checkAutomaticBundleFormat":                                                         nil,
	"internal/app/automatic_integration_test.go:Migrate":                                                                         nil,
	"internal/app/automatic_integration_test.go:StartCandidate":                                                                  nil,
	"internal/app/backup_upgrade.go:signUpgradeStatement":                                                                        nil,
	"internal/app/backup_upgrade_cli_test.go:upgradeCLISignsActualDrill":                                                         nil,
	"internal/app/security_maintenance_integration_test.go:proveBackup":                                                          nil,
	"internal/app/unattended_process.go:child":                                                                                   nil,
	"internal/releasetrust/cosign_interop_test.go:TestCosignLegacyBundleInProcessInterop":                                        nil,
	"scripts/ci/bash_fail_closed_test.go:checkBash":                                                                              nil,
	"scripts/ci/fuzz_reporting_workflow_test.go:TestMainFuzzReportingWorkflowPolicy":                                             nil,
	"scripts/ci/floor_bench_workflow_test.go:TestReleaseFloorBenchImmutableSourceContract":                                       nil,
	"scripts/ci/merge_group_workflow_test.go:TestMergeGroupWorkflowRetainsRequiredValidation":                                    nil,
	"scripts/ci/nightly_manual_workflow_test.go:TestMainValidationWorkflowPolicyNightlyManual":                                   nil,
	"scripts/ci/queue_retry_wait_test.go:run":                                                                                    nil,
	"scripts/ci/security_release_resolver_test.go:TestMainValidationWorkflowPolicySecurityReleaseAuthenticatesImmutableCommits":  nil,
	"scripts/ci/source_security_gate_workflow_test.go:TestMainValidationWorkflowPolicySourceArtifactCampaignUsesPrebuiltHarness": nil,
	"scripts/ci/validation_checkout_workflow_test.go:TestValidationCheckoutWorkflowPolicy":                                       nil,
	"scripts/ci/ci_dependency_workflow_test.go:testCoreValidationTrustedBaseMigration":                                           supplyChainRequiredJobsStep,
	"scripts/ci/ci_main_validation_workflow_test.go:TestMainValidationWorkflowPolicy":                                            supplyChainRequiredJobsStep,
	"scripts/ci/queue_plan_test.go:TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization":                             supplyChainRequiredJobsStep,
	"scripts/ci/queue_plan_test.go:TestDocsQueueWorkflowUsesTrustedPlanAndRecomputesGate":                                        supplyChainRequiredJobsStep,
}

// ci.yml's changes and ci-required steps run these three tools from the base commit.
var supplyChainRequiredJobsStep = []string{"scripts/ci/check-required-jobs.sh", "scripts/ci/classify-changed-paths.sh", "scripts/ci/plan-merge-group.sh"}

func goExecFixture(extra map[string]string) supplyChainRepo {
	files := map[string]string{
		"internal/app/a_test.go": `package app
import ("os/exec"; "testing")
func TestSelected(t *testing.T) { exec.Command("sh", "selected_test.sh") }
func TestOther(t *testing.T) { exec.Command("sh", "other_test.sh") }
`,
		"internal/app/selected_test.sh": "#!/bin/sh\n", "internal/app/other_test.sh": "#!/bin/sh\n", "internal/app/unreferenced.sh": "#!/bin/sh\n",
	}
	for k, v := range extra {
		files[k] = v
	}
	return newSupplyChainRepo(files)
}

var goExecFixtureRuns = map[string]string{"Go": "go test -count=1 ./internal/app -run '^TestSelected'"}

// A selected test's exec adds its script; an unselected test's and an
// unreferenced script add nothing; an opaque exec fails until it is declared,
// and its declared scripts then become inputs.
func TestSupplyChainGoExecDerivation(t *testing.T) {
	inputs, err := supplyChainInputs(goExecFixture(nil), goExecFixtureRuns)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := inputs["internal/app/selected_test.sh"]; !ok {
		t.Errorf("a selected test's exec was not derived: %v", inputs)
	}
	for _, not := range []string{"internal/app/other_test.sh", "internal/app/unreferenced.sh"} {
		if _, ok := inputs[not]; ok {
			t.Errorf("%s widened the trigger: %v", not, inputs)
		}
	}

	opaque := goExecFixture(map[string]string{"internal/app/b_test.go": `package app
import ("os/exec"; "testing")
func TestSelectedOpaque(t *testing.T) { exec.Command(program, "x") }
`})
	if _, err := supplyChainInputs(opaque, goExecFixtureRuns); err == nil || !strings.Contains(err.Error(), "internal/app/b_test.go:TestSelectedOpaque") {
		t.Fatalf("an undeclared opaque exec was accepted: %v", err)
	}
	declared := map[string][]string{"internal/app/b_test.go:TestSelectedOpaque": {"internal/app/unreferenced.sh"}}
	d, err := deriveSupplyChain(opaque, goExecFixtureRuns, declared)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.inputs["internal/app/unreferenced.sh"]; !ok || !d.opaque["internal/app/b_test.go:TestSelectedOpaque"] {
		t.Errorf("a declared exec was not applied: %v", d)
	}
	declared["internal/app/b_test.go:TestSelectedOpaque"] = []string{"internal/app/missing.sh"}
	if _, err := deriveSupplyChain(opaque, goExecFixtureRuns, declared); err == nil {
		t.Error("a declaration naming an untracked script was accepted")
	}

	// An init function runs whatever -run says, so its exec counts.
	withInit := goExecFixture(map[string]string{"internal/app/c_test.go": `package app
import "os/exec"
func init() { exec.Command("sh", "unreferenced.sh") }
`})
	if inputs, err := supplyChainInputs(withInit, goExecFixtureRuns); err != nil {
		t.Fatal(err)
	} else if _, ok := inputs["internal/app/unreferenced.sh"]; !ok {
		t.Errorf("an init exec was skipped: %v", inputs)
	}

	aliased := goExecFixture(map[string]string{"internal/app/d_test.go": "package app\nimport run \"os/exec\"\nvar _ = run.Command\n"})
	if _, err := supplyChainInputs(aliased, goExecFixtureRuns); err == nil {
		t.Error("an aliased os/exec import was accepted")
	}
	for _, run := range []string{`go test ./internal/app -run "^(${tests})$"`, "go test ./internal/app \\\n -run Test", "go test ./internal/app -run 'A/b'", "go test ./internal/app -run TestA -run TestB"} {
		if _, err := supplyChainGoRuns(map[string]string{"Go": run}); err == nil {
			t.Errorf("go test line %q was accepted", run)
		}
	}
}

// Process starters a static read cannot see through are opaque; passive tools and a Fuzz target
// that the -run filter selects are read like tests.
func TestSupplyChainGoExecOpaqueSitesAndFuzzSeeds(t *testing.T) {
	for name, tc := range map[string]struct {
		body   string
		opaque bool
	}{
		"go list":                   {`exec.Command("go", "list", "./...")`, false},
		"go env":                    {`exec.Command("go", "env", "GOMOD")`, false},
		"go test":                   {`exec.Command("go", "test", "./...")`, true},
		"go run":                    {`exec.Command("go", "run", "./tool")`, true},
		"go generate":               {`exec.Command("go", "generate")`, true},
		"go with a computed subcmd": {`exec.Command("go", sub)`, true},
		"go with a computed arg":    {`exec.Command("go", "list", pkg)`, true},
		"git":                       {`exec.Command("git", "status")`, false},
		"exec.Cmd literal":          {`_ = &exec.Cmd{Path: p}`, true},
		"os.StartProcess":           {`os.StartProcess(p, nil, nil)`, true},
		"syscall.Exec":              {`syscall.Exec(p, nil, nil)`, true},
	} {
		t.Run(name, func(t *testing.T) {
			repo := goExecFixture(map[string]string{"internal/app/o_test.go": "package app\nimport (\"os\"; \"os/exec\"; \"syscall\"; \"testing\")\nvar _, _ = os.Args, syscall.Getpid\nfunc TestSelectedProc(t *testing.T) { " + tc.body + " }\n"})
			_, err := supplyChainInputs(repo, goExecFixtureRuns)
			if got := err != nil && strings.Contains(err.Error(), "o_test.go:TestSelectedProc"); got != tc.opaque {
				t.Fatalf("opaque=%t, want %t (err %v)", got, tc.opaque, err)
			}
		})
	}
	fuzz := goExecFixture(map[string]string{"internal/app/f_test.go": "package app\nimport (\"os/exec\"; \"testing\")\nfunc FuzzSelectedSeed(f *testing.F) { exec.Command(\"sh\", \"unreferenced.sh\") }\nfunc FuzzOther(f *testing.F) { exec.Command(\"sh\", \"other_test.sh\") }\n"})
	inputs, err := supplyChainInputs(fuzz, map[string]string{"Go": "go test ./internal/app -run '^(TestSelected|FuzzSelected)'"})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := inputs["internal/app/unreferenced.sh"]; !ok {
		t.Errorf("a selected Fuzz target was not read: %v", inputs)
	}
	if _, ok := inputs["internal/app/other_test.sh"]; ok {
		t.Errorf("an unselected Fuzz target widened the trigger: %v", inputs)
	}
}

// A selected test's read of a data file, and the files its filepath.Glob pattern matches, are
// inputs. A path named by a node that reads nothing, a test that is not selected, a code or Go
// file, a single word and an untracked path are not.
func TestSupplyChainGoDataReads(t *testing.T) {
	repo := goExecFixture(map[string]string{
		"internal/app/data_test.go": `package app
import ("os"; "path/filepath"; "testing")
func TestSelectedReads(t *testing.T) {
	os.ReadFile(filepath.Join(root, ".github", "workflows", "one.yml"))
	filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	os.ReadFile(filepath.Join(root, "web/config.ts"))
	readRepoFile(t, "release/gate.json")
	os.Stat("untracked/file.json")
	os.Stat("word.json")
}
func TestSelectedNamesOnly(t *testing.T) { mention("docs/adr/sample.md") }
func TestOtherReads(t *testing.T) { os.ReadFile("other/data.json") }
func readRepoFile(t *testing.T, p string) { os.ReadFile(p) }
func mention(p string) {}
`,
		".github/workflows/one.yml": "", ".github/workflows/two.yml": "", ".github/workflows/readme.md": "",
		"web/config.ts": "", "release/gate.json": "", "docs/adr/sample.md": "", "other/data.json": "", "word.json": "",
	})
	runs := map[string]string{"Go": "go test -count=1 ./internal/app -run '^(TestSelected)'"}
	inputs, err := supplyChainInputs(repo, runs)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{".github/workflows/one.yml", ".github/workflows/two.yml", "web/config.ts", "release/gate.json"} {
		if _, ok := inputs[want]; !ok {
			t.Errorf("%s was not derived: %v", want, inputs)
		}
	}
	for _, not := range []string{".github/workflows/readme.md", "docs/adr/sample.md", "other/data.json", "word.json", "internal/app/data_test.go"} {
		if _, ok := inputs[not]; ok {
			t.Errorf("%s widened the trigger: %v", not, inputs)
		}
	}
}

// The job's go test lines and supplyChainGoPackages name the same packages, and
// supplyChainGoExecs lists exactly the opaque exec sites the selected tests reach.
func TestSupplyChainGoExecsAreDeclared(t *testing.T) {
	_, _, runs, derived := supplyChainDerived(t)
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		t.Fatal(err)
	}
	for dir := range goRuns {
		if !supplyChainGoPackages[dir] {
			t.Errorf("the job runs go test ./%s but supplyChainGoPackages does not list it", dir)
		}
	}
	for dir := range supplyChainGoPackages {
		if _, ok := goRuns[dir]; !ok {
			t.Errorf("supplyChainGoPackages lists %s but no go test line of the job names it", dir)
		}
	}
	for site := range derived.opaque {
		if _, ok := supplyChainGoExecs[site]; !ok {
			t.Errorf("opaque exec %s is not declared", site)
		}
	}
	for site := range supplyChainGoExecs {
		if !derived.opaque[site] {
			t.Errorf("supplyChainGoExecs declares %s, which no selected test reaches as an opaque exec", site)
		}
	}
}

// A repository package that the job's packages import is outside the closure.
// None names a script today; fail when one starts to.
func TestSupplyChainImportedPackagesNameNoScripts(t *testing.T) {
	root, repo, _, _ := supplyChainDerived(t)
	args := []string{"list", "-deps", "-test", "-f", "{{if not .Standard}}{{.Dir}}{{end}}"}
	for dir := range supplyChainGoPackages {
		args = append(args, "./"+dir)
	}
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = root
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, abs := range strings.Fields(string(out)) {
		rel, err := filepath.Rel(root, abs)
		if err != nil || strings.HasPrefix(rel, "..") || supplyChainGoPackages[rel] || seen[rel] {
			continue
		}
		seen[rel] = true
		entries, err := os.ReadDir(abs)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if e.IsDir() || path.Ext(e.Name()) != ".go" || strings.HasSuffix(e.Name(), "_test.go") {
				continue
			}
			src, err := os.ReadFile(filepath.Join(abs, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			file, err := parser.ParseFile(token.NewFileSet(), e.Name(), src, parser.SkipObjectResolution)
			if err != nil {
				t.Fatal(err)
			}
			for _, lit := range goLiterals(file) {
				if script, ok := repo.goScript(lit, path.Join(rel, e.Name())); ok {
					t.Errorf("imported package %s names script %s in %s; derive it or add the package to supplyChainGoPackages", rel, script, e.Name())
				}
			}
		}
	}
}
