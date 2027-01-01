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
	"slices"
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
// fails too. A data file (workflow YAML, registry JSON) is an input when a selected node reads it:
// a path-shaped literal inside the arguments of a read primitive (os, filepath, fs, ioutil,
// template.ParseFiles) or of a package-level function or method that reads, at any depth, names a
// tracked file, a glob (a Sprintf format counts as one) or a directory (a whole-path argument
// selects every file under it; a directory joined to a variable selects the files of the node's
// other literals under it). Every tracked file of a //go:embed pattern in any file of a package the
// job runs, and the package's own testdata directory, are inputs whatever -run selects. A path
// literal in such an argument that names nothing tracked must be declared in
// supplyChainGoUnresolved. A node that reads nothing and merely names a path (planner samples, API
// paths) adds none.
//
// shortcut: a path reaching a reader through a local variable (a table-driven `tc.path`, a variable
// handed to a reader helper) or a field, a whole-argument absolute path and a path an imported
// package reads at run time (its embedded files select the test job, supply_chain_embeds_test.go) are not seen, and the guards cannot prove them absent. Failing closed
// on every non-literal, non-const argument of a reader-helper call flags about 750 sites of the
// selected tests today (the helper test is name-based and transitive, so `reader` covers most
// calls), none of them a repository read we know of; upgrade by resolving which parameter of a
// helper reaches its read primitive and flagging only that argument, when a missed read bites.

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
	reads bool
	// readArgs: the arguments of the read primitives themselves, the ones whose failure to name a
	// tracked path is checked. helperArgs: those of each called function, checked when it reads.
	readArgs   []goReadArg
	helperArgs map[string][]goReadArg
	rebinds    bool // assigns a .Path or .Args field
	helperLits map[string][]string
	// helperRefs: the identifiers passed to each called function (a const path). value: a
	// package-level const or var rather than a function. reader: it reads, or passes to a reader.
	helperRefs map[string][]string
	value      bool
	reader     bool
	// execer: it execs something itself, or hands arguments to a package-level function that does
	// (gateCommand), so a script name among its literals may be run.
	execer bool
	method bool
}

// goReadArg is what one argument of a call names. Its parts are one path, so a part that names
// nothing by itself is judged with the others of its argument and with no other argument.
type goReadArg struct {
	whole []string // an argument that is a whole path: a literal, a Join of literals
	part  []string // literals inside a compound argument (a Join with a variable, a concatenation)
	refs  []string // identifiers, which may be a const path
}

type goExec struct {
	program string // literal program, "" when built at run time
	args    []string
	allLit  bool // every argument after the program is a string literal
	opaque  bool // exec.Cmd literal, os.StartProcess, syscall.Exec: nothing static to read
}

type goPackage struct {
	dir    string
	nodes  map[string][]*goNode
	all    []*goNode
	embeds []goEmbed
}

// goEmbed is one //go:embed pattern, resolved from its file's directory. Embedding is compile
// time, so it counts for every package the job runs whatever -run selects.
type goEmbed struct{ file, pattern string }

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
func goLiterals(n ast.Node) []string { return goLiteralsIn(n, false) }

func goLiteralsIn(n ast.Node, skipFuncs bool) (out []string) {
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.FuncLit:
			// A callback's body (a WalkDir visitor) is not a path handed to the call.
			if skipFuncs {
				return false
			}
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

// goWholePath reports whether an argument is a path by itself: a string literal, a name, or a
// Join of literals only.
func goWholePath(a ast.Expr) bool {
	switch a := a.(type) {
	case *ast.BasicLit, *ast.Ident:
		return true
	case *ast.CallExpr:
		if name, ok := goSelector(a.Fun, "filepath", "path"); ok && name == "Join" {
			for _, arg := range a.Args {
				if _, lit := goString(arg); !lit {
					return false
				}
			}
			return true
		}
	}
	return false
}

// goReadPrimitives are the calls that read a repository path, and goReadPackages the package
// names they are called through (an aliased import of one is refused, so the names are exact).
// ParseFiles and ParseGlob are text/template and html/template; DirFS roots a read in a directory.
var goReadPrimitives = map[string]bool{"ReadFile": true, "Open": true, "OpenFile": true, "Stat": true, "Lstat": true, "ReadDir": true, "Glob": true, "Walk": true, "WalkDir": true, "ParseFiles": true, "ParseGlob": true, "DirFS": true, "Sub": true}
var goReadPackages = []string{"os", "filepath", "fs", "ioutil", "template"}

// goStrictImports are refused when imported under another name: the derivation matches their names.
var goStrictImports = map[string]bool{"os": true, "os/exec": true, "syscall": true, "path/filepath": true, "io/fs": true, "io/ioutil": true, "text/template": true, "html/template": true}

func newGoNode(fset *token.FileSet, file, name string, seed bool, n ast.Node) *goNode {
	g := &goNode{name: name, seed: seed, file: file, refs: map[string]bool{}, lits: goLiterals(n), helperArgs: map[string][]goReadArg{}, helperLits: map[string][]string{}, helperRefs: map[string][]string{}}
	idents := func(a ast.Expr) (out []string) {
		ast.Inspect(a, func(y ast.Node) bool {
			if id, ok := y.(*ast.Ident); ok {
				out = append(out, id.Name)
			}
			return true
		})
		return out
	}
	ast.Inspect(n, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CompositeLit:
			// An exec.Cmd built field by field hides its Path and Args from a static read.
			if name, ok := goSelector(x.Type, "exec"); ok && name == "Cmd" {
				g.execs = append(g.execs, goExec{opaque: true})
			}
		case *ast.ValueSpec:
			// var c exec.Cmd: filled field by field later.
			if name, ok := goSelector(x.Type, "exec"); ok && name == "Cmd" {
				g.execs = append(g.execs, goExec{opaque: true})
			}
		case *ast.AssignStmt:
			// cmd.Path = p after exec.Command("git") replaces the program the call names.
			for _, l := range x.Lhs {
				if sel, ok := l.(*ast.SelectorExpr); ok && (sel.Sel.Name == "Path" || sel.Sel.Name == "Args") {
					g.rebinds = true
				}
			}
		case *ast.Ident:
			g.refs[x.Name] = true
		case *ast.CallExpr:
			// A function or method called by name (h.read("x") too: a method is matched by its name).
			callee := ""
			switch f := x.Fun.(type) {
			case *ast.Ident:
				callee = f.Name
				if f.Name == "new" && len(x.Args) == 1 {
					if name, ok := goSelector(x.Args[0], "exec"); ok && name == "Cmd" {
						g.execs = append(g.execs, goExec{opaque: true}) // new(exec.Cmd)
					}
				}
			case *ast.SelectorExpr:
				callee = "." + f.Sel.Name // a method: matched against methods only
			}
			if callee != "" {
				for _, a := range x.Args {
					arg := goReadArg{whole: goLiteralsIn(a, true), refs: idents(a)}
					g.helperArgs[callee] = append(g.helperArgs[callee], arg)
					g.helperLits[callee] = append(g.helperLits[callee], arg.whole...)
					g.helperRefs[callee] = append(g.helperRefs[callee], arg.refs...)
				}
			}
			if name, ok := goSelector(x.Fun, goReadPackages...); ok && goReadPrimitives[name] {
				g.reads = true
				for _, a := range x.Args {
					arg := goReadArg{refs: idents(a)}
					if goWholePath(a) {
						arg.whole = goLiteralsIn(a, true)
					} else {
						arg.part = goLiteralsIn(a, true)
					}
					g.readArgs = append(g.readArgs, arg)
				}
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
	// cmd.Path = p, cmd.Args = a next to an exec call can swap the program the call names.
	if g.rebinds && len(g.execs) > 0 {
		g.execs = append(g.execs, goExec{opaque: true})
	}
	return g
}

// goEmbedPatterns splits the arguments of a //go:embed line as the compiler does: separated by
// space, each either bare or a Go string (double- or back-quoted) that may hold spaces.
func goEmbedPatterns(args string) (out []string, err error) {
	for args = strings.TrimSpace(args); args != ""; args = strings.TrimSpace(args) {
		end := strings.IndexAny(args, " \t")
		if end < 0 {
			end = len(args)
		}
		pattern := args[:end]
		if args[0] == '"' || args[0] == '`' {
			quoted, err := strconv.QuotedPrefix(args)
			if err != nil {
				return nil, err
			}
			end = len(quoted)
			if pattern, err = strconv.Unquote(quoted); err != nil {
				return nil, err
			}
		}
		out, args = append(out, pattern), args[end:]
	}
	return out, nil
}

// goEmbedFiles returns the tracked non-Go files a pattern of a file in dir embeds: those it names
// or globs, and every file under a directory it names or globs.
func (r supplyChainRepo) goEmbedFiles(dir, pattern string) (out []string) {
	pattern, all := strings.CutPrefix(pattern, "all:")
	p := path.Join(dir, pattern)
	for f := range r.files {
		for q := f; q != dir && q != "."; q = path.Dir(q) {
			if ok, _ := path.Match(p, q); ok || q == p {
				// Under a matched directory go:embed skips . and _ names, unless the pattern has all:.
				hidden := slices.ContainsFunc(strings.Split(strings.TrimPrefix(f, q+"/"), "/"), func(e string) bool { return strings.HasPrefix(e, ".") || strings.HasPrefix(e, "_") })
				if path.Ext(f) != ".go" && (all || q == f || !hidden) {
					out = append(out, f)
				}
				break
			}
		}
	}
	return out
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
		file, err := parser.ParseFile(fset, f, r.files[f], parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, err
		}
		for _, imp := range file.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); goStrictImports[p] && imp.Name != nil && imp.Name.Name != "_" {
				return nil, fmt.Errorf("%s imports %s as %s; the derivation matches the package's own name", f, p, imp.Name.Name)
			}
		}
		for _, group := range file.Comments {
			for _, c := range group.List {
				if rest, ok := strings.CutPrefix(c.Text, "//go:embed "); ok {
					patterns, err := goEmbedPatterns(rest)
					if err != nil {
						return nil, fmt.Errorf("%s: //go:embed %s: %w", f, rest, err)
					}
					for _, pattern := range patterns {
						pkg.embeds = append(pkg.embeds, goEmbed{f, pattern})
					}
				}
			}
		}
		for _, d := range file.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				name := d.Name.Name
				seed := d.Recv == nil && (name == "init" || name == "TestMain" || strings.HasPrefix(name, "Example"))
				g := newGoNode(fset, f, name, seed, d)
				g.method = d.Recv != nil
				add(g)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if v, ok := s.(*ast.ValueSpec); ok {
						for _, id := range v.Names {
							// An initializer that calls something runs whatever -run says.
							n := newGoNode(fset, f, id.Name, false, v)
							n.value = true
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
	// reader: reads itself, or passes something to a package-level function that does (any depth).
	for changed := true; changed; {
		changed = false
		for _, n := range pkg.all {
			ok := n.reads
			for name := range n.helperLits {
				for _, h := range pkg.callees(name) {
					ok = ok || h.reader
				}
			}
			if ok && !n.reader {
				n.reader, changed = true, true
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, n := range pkg.all {
			ok := len(n.execs) > 0
			for name := range n.helperLits {
				for _, h := range pkg.callees(name) {
					ok = ok || h.execer
				}
			}
			if ok && !n.execer {
				n.execer, changed = true, true
			}
		}
	}
	return pkg, nil
}

// callees returns the package-level functions (or, for a key starting with a dot, methods) a call
// key names; a method is matched by its name alone, which over-approximates and never misses.
func (p *goPackage) callees(key string) (out []*goNode) {
	name, method := strings.CutPrefix(key, ".")
	for _, h := range p.nodes[name] {
		if h.method == method {
			out = append(out, h)
		}
	}
	return out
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

// dataLits are the literals of the node that a file read can reach: all of them, and those of the
// package-level consts and vars it mentions, when the node calls a read primitive itself (a path
// list it loops over, a Join run it reads); and only the arguments it passes to a package-level
// function that reads (readRepoFile(t, "x"), through any depth of helpers, functions and
// methods alike) when it does not. A path a test merely names, such as a planner sample, an API
// path or an expected-text list in a node that reads nothing itself, stays out. shortcut: a
// path reaching a reader through a local variable of a node that reads nothing itself is missed
// (the unresolved-read guard sees a literal that names nothing, not one that never reaches a
// reader); widen if one ever matters.
func (n *goNode) dataLits(pkg *goPackage) []string {
	var out []string
	if n.reads {
		out = append(out, n.lits...)
		for ref := range n.refs {
			out = append(out, pkg.valueLits(ref, map[string]bool{})...)
		}
	}
	for name, lits := range n.helperLits {
		for _, h := range pkg.callees(name) {
			if h.reader {
				out = append(out, lits...)
				for _, ref := range n.helperRefs[name] {
					out = append(out, pkg.valueLits(ref, map[string]bool{})...)
				}
				break
			}
		}
	}
	return out
}

// checkedArgs are the arguments whose literals must name something tracked: those of a read
// primitive and those passed to a package-level reader, each with the consts it mentions among its
// whole paths. A literal a node merely holds (an expected-text list, an action reference) is not
// checked.
func (n *goNode) checkedArgs(pkg *goPackage) []goReadArg {
	args := slices.Clone(n.readArgs)
	for name, helper := range n.helperArgs {
		if slices.ContainsFunc(pkg.callees(name), func(h *goNode) bool { return h.reader }) {
			args = append(args, helper...)
		}
	}
	for i, arg := range args {
		args[i].whole = slices.Clone(arg.whole)
		for _, ref := range arg.refs {
			args[i].whole = append(args[i].whole, pkg.valueLits(ref, map[string]bool{})...)
		}
	}
	return args
}

// valueLits returns the literals of the package-level const or var name and of the ones it mentions.
func (p *goPackage) valueLits(name string, seen map[string]bool) (out []string) {
	if seen[name] {
		return nil
	}
	seen[name] = true
	for _, v := range p.nodes[name] {
		if v.value {
			out = append(out, v.lits...)
			for ref := range v.refs {
				out = append(out, p.valueLits(ref, seen)...)
			}
		}
	}
	return out
}

var goFormatVerb = regexp.MustCompile(`%[-+# 0-9.]*[a-zA-Z]`)

var goDataExts = map[string]bool{".json": true, ".yml": true, ".yaml": true, ".md": true, ".txt": true, ".toml": true, ".pub": true, ".tmpl": true, ".conf": true, ".jq": true, ".sql": true, ".csv": true, ".mjs": true, ".ts": true}

// goReadMode says where a literal sits: anywhere in a node that reads, as a whole path argument of
// a read primitive or reader helper, or inside a compound argument (Join(root, "dir", name)).
type goReadMode int

const (
	goNodeWide goReadMode = iota
	goWholeArg
	goPartArg
)

// goPathShaped reports whether a literal reads as a repository path: a slash-containing relative
// path, or (in an argument of a read) a name with a data extension. A single word, an absolute
// path, a URL and text with spaces are not.
func goPathShaped(lit string, mode goReadMode) bool {
	if lit == "" || strings.ContainsAny(lit, " \t\n:") || strings.HasPrefix(lit, "/") {
		return false
	}
	return strings.Contains(lit, "/") || (mode != goNodeWide && goDataExts[path.Ext(lit)])
}

// goDataFiles returns the tracked files a string literal of a reading node reads, from the
// repository root or from the Go file's directory: the file it names, the files a glob pattern (a
// literal with a metacharacter, or a Sprintf format whose verbs read as *) matches and, for a whole
// path argument of a read, every file under a tracked directory it names (a walk or ReadDir reads
// them all). A directory inside a compound argument is returned in dirs instead: the node reads
// some file under it. Go files are the test domain's business and excluded. unresolved reports a
// path-shaped argument literal that names nothing tracked at all, which supplyChainGoUnresolved
// must declare.
func (r supplyChainRepo) goDataFiles(lit, from string, mode goReadMode) (out, dirs []string, unresolved bool) {
	// root + "/docs/x.md" and Join(root, "/docs/x.md") name a path under a variable root: one leading
	// slash is the separator there. A whole-path argument that starts with one is absolute.
	if mode != goWholeArg {
		lit = strings.TrimPrefix(lit, "/")
	}
	// os.ReadDir("fixtures"), os.ReadFile("NOTICE"): a bare word that is a whole path argument and
	// names a tracked directory or file beside the test reads it, as "./fixtures" does.
	bare := mode == goWholeArg && lit != "." && lit != ".." && !strings.Contains(lit, "/")
	if bare {
		sibling := path.Join(path.Dir(from), lit)
		_, tracked := r.files[sibling]
		bare = tracked || r.isDir(sibling)
	}
	if !bare && !goPathShaped(lit, mode) {
		return nil, nil, false
	}
	pat := goFormatVerb.ReplaceAllString(strings.TrimPrefix(lit, "./"), "*")
	matched := false
	add := func(f string) {
		matched = true
		if path.Ext(f) != ".go" {
			out = append(out, f)
		}
	}
	bases := []string{"", path.Dir(from)}
	if !strings.Contains(pat, "/") {
		bases = bases[1:] // a bare name is relative to the test's directory, never the repository root
	}
	for _, base := range bases {
		p := path.Join(base, pat)
		switch {
		case strings.ContainsAny(pat, "*?["):
			for f := range r.files {
				if ok, _ := path.Match(p, f); ok {
					add(f)
				}
			}
		case mode == goWholeArg && r.isDir(p):
			for f := range r.files {
				if strings.HasPrefix(f, p+"/") {
					add(f)
				}
			}
		case mode == goPartArg && r.isDir(p):
			matched = true
			dirs = append(dirs, p)
		default:
			if _, ok := r.files[p]; ok {
				add(p)
			}
		}
	}
	return out, dirs, mode != goNodeWide && !matched
}

type goExecResult struct {
	scripts map[string]string // tracked script -> origin
	data    map[string]string // tracked data file a selected test reads or globs -> origin
	opaque  map[string]bool   // "file:function" of each exec site a static read cannot see through
	// unresolved: "file:function \"literal\"" of each path-shaped literal a node reads that names
	// nothing tracked (a path built at run time, a temporary file, a synthetic name).
	unresolved map[string]bool
}

// goUnresolvedKey names one unresolved read: the node and the literal that names nothing tracked.
func goUnresolvedKey(site, lit string) string { return site + " " + strconv.Quote(lit) }

func (r supplyChainRepo) goExecs(dir string, filter *regexp.Regexp) (goExecResult, error) {
	pkg, err := parseGoPackage(r, dir)
	if err != nil {
		return goExecResult{}, err
	}
	res := goExecResult{scripts: map[string]string{}, data: map[string]string{}, opaque: map[string]bool{}, unresolved: map[string]bool{}}
	// Compile-time inputs of the package: a //go:embed breaks the build of every test, and testdata
	// is the directory its tests read by a name built at run time ("testdata/" + name).
	for _, e := range pkg.embeds {
		files := r.goEmbedFiles(path.Dir(e.file), e.pattern)
		if len(files) == 0 {
			return goExecResult{}, fmt.Errorf("%s embeds %q, which names no tracked file", e.file, e.pattern)
		}
		for _, p := range files {
			res.data[p] = fmt.Sprintf("go:embed %s in %s", e.pattern, path.Base(e.file))
		}
	}
	for f := range r.files {
		if strings.HasPrefix(f, dir+"/testdata/") {
			if _, dup := res.data[f]; !dup {
				res.data[f] = fmt.Sprintf("testdata of go test ./%s", dir)
			}
		}
	}
	for _, n := range pkg.closure(filter) {
		note := func(p string) {
			if _, dup := res.data[p]; !dup {
				res.data[p] = fmt.Sprintf("go test ./%s reads it via %s in %s", dir, n.name, path.Base(n.file))
			}
		}
		for _, arg := range n.checkedArgs(pkg) {
			var partDirs, pending, resolved []string
			for _, set := range []struct {
				lits []string
				mode goReadMode
			}{{arg.whole, goWholeArg}, {arg.part, goPartArg}} {
				for _, lit := range set.lits {
					files, dirs, unresolved := r.goDataFiles(lit, n.file, set.mode)
					for _, p := range files {
						note(p)
					}
					resolved = append(resolved, files...)
					partDirs = append(partDirs, dirs...)
					if unresolved {
						pending = append(pending, lit)
					}
				}
			}
			// A word joined to a directory in a compound argument (Join(root, "scripts/ci", name)): the
			// read is under that directory, so every literal of the node that names a file there is read.
			for _, d := range partDirs {
				for _, lit := range n.lits {
					if q := path.Join(d, lit); path.Ext(q) != ".go" {
						if _, ok := r.files[q]; ok {
							note(q)
						}
					}
				}
			}
			for _, lit := range pending {
				found := false
				// A component of a Join that resolved as a whole (".github", "workflows", "ci.yml") is no read of its own.
				for _, f := range resolved {
					found = found || strings.HasSuffix(f, "/"+lit)
				}
				for _, d := range partDirs {
					if _, ok := r.files[path.Join(d, lit)]; ok {
						found = true
						break
					}
				}
				if !found {
					res.unresolved[goUnresolvedKey(n.file+":"+n.name, lit)] = true
				}
			}
		}
		for _, lit := range n.dataLits(pkg) {
			files, _, _ := r.goDataFiles(lit, n.file, goNodeWide)
			for _, p := range files {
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

var supplyChainRunFlag = regexp.MustCompile(`-run[= ]\s*(?:'([^']*)'|"([^"]*)"|([^\s;&|()]+))`)

// supplyChainShellExpansion is a `$` or backtick the shell expands, including ANSI-C and locale
// quoting (`$'...'`, `$"..."`), or a backslash the shell removes (`"^X\$"`); the `$` that anchors a
// regex (before `)`, `|`, a closing quote or the end) is not one.
var supplyChainShellExpansion = regexp.MustCompile("`|\\\\|\\$[A-Za-z0-9_{(@*#?!$'\"-]")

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
			if ms := supplyChainRunFlag.FindAllStringSubmatchIndex(line, -1); len(ms) > 1 {
				return nil, fmt.Errorf("step %q: go test line has %d -run flags; use one", step, len(ms))
			} else if len(ms) == 1 && strings.Count(line, "go test") > 1 {
				return nil, fmt.Errorf("step %q: a -run line holds more than one go test command; put each on its own line", step)
			} else if len(ms) == 1 {
				m := supplyChainRunFlag.FindStringSubmatch(line)
				filter = m[1] + m[2] + m[3]
				// Single quotes expand nothing. Text glued to a closing quote is part of the word.
				if rest := line[ms[0][1]:]; supplyChainShellExpansion.MatchString(m[2]+m[3]) || (rest != "" && !strings.ContainsRune(" \t;)|&", rune(rest[0]))) {
					return nil, fmt.Errorf("step %q: go test -run %s is not a literal filter; write the test names", step, line[ms[0][0]:])
				}
				if filter == "" || strings.ContainsAny(filter, "`") || strings.Contains(filter, "${") || strings.Contains(filter, "$(") || strings.Contains(filter, "/") {
					return nil, fmt.Errorf("step %q: go test -run %q is not a plain test-name filter", step, filter)
				}
			}
			// Quotes, and punctuation glued to a word (`./internal/app;`), are not part of the package.
			for _, tok := range strings.FieldsFunc(line, func(c rune) bool { return strings.ContainsRune(" \t;&|()'\"", c) }) {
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
	"scripts/ci/pr-gate/dev_route_test.go:TestDevMainRoutesACallbackBeforeTheReserveCheck":                                       nil,
	"scripts/ci/pr-gate/main_test.go:TestVouchPRMainRejectsEveryOtherRoleFlag":                                                   nil,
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

// supplyChainGoUnresolved declares, per `file:function "literal"`, a path-shaped literal that a
// read primitive or reader helper of a selected test is given and that names nothing tracked, with
// the reason that is no input. A new one fails the derivation until it is declared, even in a node
// that has another declared, and an entry no selected test reaches fails
// TestSupplyChainGoExecsAreDeclared.
var supplyChainGoUnresolved = map[string]string{
	"internal/app/backup_upgrade_cli_test.go:upgradeCLISignsActualDrill \".pub\"":                                                                                 "state a test writes into its own temporary directory, then reads back",
	"internal/app/backup_upgrade_cli_test.go:upgradeCLISignsActualDrill \"upgrade-attestation-*.json\"":                                                           "state a test writes into its own temporary directory, then reads back",
	"internal/app/backup_upgrade_drill_test.go:newUpgradeDrillFixtureWith \"migrations/\"":                                                                        "a path inside store.MigrationsFS, an embedded filesystem of an imported package; its files select the test job as imported embeds",
	"internal/app/root_custody.go:vault \"enrollment.json\"":                                                                                                      "state a test writes into its own temporary directory, then reads back",
	"internal/app/security_native_driver.go:NoFinalGate \"operation.json\"":                                                                                       "state a test writes into its own temporary directory, then reads back",
	"internal/app/security_native_driver.go:Prepare \"operation.json\"":                                                                                           "state a test writes into its own temporary directory, then reads back",
	"internal/app/security_native_enrollment.go:requireNoUnfinishedUpgrade \"operation.json\"":                                                                    "state a test writes into its own temporary directory, then reads back",
	"internal/app/unattended_upgrade.go:readUnattendedImage \"image.json\"":                                                                                       "state a test writes into its own temporary directory, then reads back",
	"internal/releasetrust/cosign_interop_test.go:TestCosignLegacyBundleInProcessInterop \".pub\"":                                                                "state a test writes into its own temporary directory, then reads back",
	"scripts/ci/consolidated_workflow_test.go:readConsolidatedWorkflow \".yml\"":                                                                                  "the extension of a workflow file named by a Join under .github/workflows, which the same node names and the list holds whole",
	"scripts/ci/pr-gate/dev_stack_test.go:TestMalformedStackDoesNotStallMainQueue \"live-pull-1245.json\"":                                                        "a file of the package's testdata directory, an input of every package the job runs",
	"scripts/ci/pr-gate/dev_stack_test.go:stackedFixture \"live-pull-1245.json\"":                                                                                 "a file of the package's testdata directory, an input of every package the job runs",
	"scripts/ci/pr-gate/dev_stack_test.go:stackedFixture \"live-run-42402392631-pull_requests.json\"":                                                             "a file of the package's testdata directory, an input of every package the job runs",
	"scripts/ci/queue_plan_test.go:TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization \"SUPPORT.md\"":                                               "state a test writes into its own temporary directory, then reads back",
	"scripts/ci/queue_plan_test.go:TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization \"bin/gh\"":                                                   "state a test writes into its own temporary directory, then reads back",
	"scripts/ci/queue_plan_test.go:TestDocsQueueWorkflowUsesTrustedPlanAndRecomputesGate \"SUPPORT.md\"":                                                          "a path the test writes into its own temporary repository, then reads back",
	"scripts/ci/source_security_gate_workflow_test.go:TestMainValidationWorkflowPolicySourceArtifactCampaignUsesPrebuiltHarness \"source-artifact-attacks.json\"": "state a test writes into its own temporary directory, then reads back",
	"scripts/ci/stable_workflow_test.go:TestStableSigningAndPublicationStaySeparate \".github/workflows/release-publish.yml\"":                                    "release-publish.yml is asserted absent",
	"scripts/ci/stable_workflow_test.go:TestStableSigningAndPublicationStaySeparate \"release-publish.yml\"":                                                      "release-publish.yml is asserted absent",
}

// ci.yml's changes and ci-required steps run these tools from the base commit. A narrowed race also
// runs go-affected-packages.sh, whose fixture is in the shared input list.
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
	d, err := deriveSupplyChain(opaque, goExecFixtureRuns, declared, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := d.inputs["internal/app/unreferenced.sh"]; !ok || !d.opaque["internal/app/b_test.go:TestSelectedOpaque"] {
		t.Errorf("a declared exec was not applied: %v", d)
	}
	declared["internal/app/b_test.go:TestSelectedOpaque"] = []string{"internal/app/missing.sh"}
	if _, err := deriveSupplyChain(opaque, goExecFixtureRuns, declared, nil); err == nil {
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
		"var exec.Cmd":              {`var c exec.Cmd; _ = c`, true},
		"new(exec.Cmd)":             {`_ = new(exec.Cmd)`, true},
		"Path reassigned":           {`c := exec.Command("git"); c.Path = p`, true},
		"Args reassigned":           {`c := exec.Command("git"); c.Args = a`, true},
		"git alone":                 {`_ = exec.Command("git")`, false},
	} {
		t.Run(name, func(t *testing.T) {
			repo := goExecFixture(map[string]string{"internal/app/o_test.go": "package app\nimport (\"os\"; \"os/exec\"; \"syscall\"; \"testing\")\nvar _, _ = os.Args, syscall.Getpid\nfunc TestSelectedProc(t *testing.T) { " + tc.body + " }\n"})
			_, err := supplyChainInputs(repo, goExecFixtureRuns)
			if got := err != nil && strings.Contains(err.Error(), "o_test.go:TestSelectedProc"); got != tc.opaque || (err != nil && !tc.opaque) {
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
	for site := range supplyChainGoUnresolved {
		if !derived.unresolved[site] {
			t.Errorf("supplyChainGoUnresolved declares %s, which no selected test reaches with an unresolved read", site)
		}
	}
	for site := range supplyChainGoExecs {
		if !derived.opaque[site] {
			t.Errorf("supplyChainGoExecs declares %s, which no selected test reaches as an opaque exec", site)
		}
	}
}

// goListDirs splits the output of go list -f {{.Dir}}, one directory per line.
func goListDirs(out string) []string { return strings.Split(strings.TrimSpace(out), "\n") }

func TestSupplyChainGoListDirsKeepSpaces(t *testing.T) {
	want := []string{"/tmp/my checkout/internal/app", "/tmp/my checkout/scripts/ci"}
	if got := goListDirs(strings.Join(want, "\n") + "\n"); !slices.Equal(got, want) {
		t.Errorf("goListDirs = %q, want %q", got, want)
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
	for _, abs := range goListDirs(string(out)) {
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

// A Go file that imports os, syscall or another primitive package under another name hides its
// calls from a derivation that matches the names, so it is refused like an aliased os/exec.
func TestSupplyChainGoAliasedPrimitiveImportsAreRefused(t *testing.T) {
	for _, imp := range []string{`o "os"`, `sc "syscall"`, `fp "path/filepath"`, `. "os"`, `x "io/ioutil"`} {
		repo := goExecFixture(map[string]string{"internal/app/d_test.go": "package app\nimport " + imp + "\n"})
		if _, err := supplyChainInputs(repo, goExecFixtureRuns); err == nil {
			t.Errorf("import %s was accepted", imp)
		}
	}
}

// The ways a selected test reads a data file or directory that a literal path does not show:
// directory literals (ReadDir, WalkDir), a package const, helpers of two levels and methods,
// Sprintf formats, ioutil and template.ParseFiles, a word joined to a directory, //go:embed in a
// file no test selects, and the package's own testdata directory.
func TestSupplyChainGoDataReadShapes(t *testing.T) {
	for name, tc := range map[string]struct {
		src     string
		tracked []string
		want    []string
		not     []string
	}{
		"ReadDir of a directory literal": {
			`import "os"
func TestSelectedDir(t *testing.T) { os.ReadDir("../../data/dir") }`,
			[]string{"data/dir/a.json", "data/dir/sub/b.json", "data/other/c.json"},
			[]string{"data/dir/a.json", "data/dir/sub/b.json"}, []string{"data/other/c.json"}},
		"WalkDir of a directory literal with a callback": {
			`import ("io/fs"; "path/filepath")
func TestSelectedWalk(t *testing.T) {
	filepath.WalkDir("data/dir", func(p string, d fs.DirEntry, err error) error { _ = "docs/unrelated"; return nil })
}`,
			[]string{"data/dir/a.json", "docs/unrelated/x.md"}, []string{"data/dir/a.json"}, []string{"docs/unrelated/x.md"}},
		"package const": {
			`import "os"
const flowsDir = "data/flows"
func TestSelectedConst(t *testing.T) { os.ReadDir(flowsDir) }`,
			[]string{"data/flows/a.json"}, []string{"data/flows/a.json"}, nil},
		"helper of two levels": {
			`import "os"
func TestSelectedTwo(t *testing.T) { outer(t, "data/two.json") }
func outer(t *testing.T, p string) { inner(t, p) }
func inner(t *testing.T, p string) { os.ReadFile(p) }`,
			[]string{"data/two.json"}, []string{"data/two.json"}, nil},
		"method helper": {
			`import "os"
type reader struct{}
func (reader) read(p string) { os.ReadFile(p) }
func TestSelectedMethod(t *testing.T) { reader{}.read("data/m.json") }`,
			[]string{"data/m.json"}, []string{"data/m.json"}, nil},
		"Sprintf format": {
			`import ("fmt"; "os")
func TestSelectedFormat(t *testing.T) { os.ReadFile(fmt.Sprintf("data/%s.json", "x")) }`,
			[]string{"data/x.json", "data/y.json", "data/z.md"}, []string{"data/x.json", "data/y.json"}, []string{"data/z.md"}},
		"ioutil": {
			`import "io/ioutil"
func TestSelectedIoutil(t *testing.T) { ioutil.ReadFile("data/io.json") }`,
			[]string{"data/io.json"}, []string{"data/io.json"}, nil},
		"template.ParseFiles": {
			`import "text/template"
func TestSelectedTemplate(t *testing.T) { template.ParseFiles("data/t.tmpl") }`,
			[]string{"data/t.tmpl"}, []string{"data/t.tmpl"}, nil},
		"a word joined to a directory": {
			`import ("os"; "path/filepath")
func TestSelectedJoined(t *testing.T) {
	for _, name := range []string{"w.json"} {
		os.ReadFile(filepath.Join(root, "data/dir", name))
	}
}`,
			[]string{"data/dir/w.json", "data/dir/other.json"}, []string{"data/dir/w.json"}, []string{"data/dir/other.json"}},
		"a leading-slash part of a concatenation": {
			`import "os"
func TestSelectedConcat(t *testing.T) { os.ReadFile(root + "/data/concat.json"); os.ReadFile(filepath.Join(root, "/data/joined.json")) }`,
			[]string{"data/concat.json", "data/joined.json", "data/other.json"}, []string{"data/concat.json", "data/joined.json"}, []string{"data/other.json"}},
		"a directory named outside a read": {
			`import "os"
func TestSelectedCopy(t *testing.T) { os.ReadFile(p); os.MkdirAll(filepath.Join(w, "data/dir"), 0o700) }`,
			[]string{"data/dir/a.json"}, nil, []string{"data/dir/a.json"}},
		"go:embed in a file no test selects": {
			"import _ \"embed\"\n//go:embed assets/*.txt\nvar e string",
			[]string{"internal/app/assets/a.txt", "internal/app/assets/b.txt", "internal/app/assets/c.md"},
			[]string{"internal/app/assets/a.txt", "internal/app/assets/b.txt"}, []string{"internal/app/assets/c.md"}},
		"the package testdata directory": {
			`import "os"
func TestSelectedTestdata(t *testing.T) { os.ReadFile("testdata/" + name) }
func TestOther(t *testing.T) {}`,
			[]string{"internal/app/testdata/x.json", "internal/app/testdata/sub/y.json", "internal/other/testdata/z.json"},
			[]string{"internal/app/testdata/x.json", "internal/app/testdata/sub/y.json"}, []string{"internal/other/testdata/z.json"}},
	} {
		t.Run(name, func(t *testing.T) {
			extra := map[string]string{"internal/app/r_test.go": "package app\nimport \"testing\"\n" + tc.src + "\nvar _ testing.T\n"}
			for _, f := range tc.tracked {
				extra[f] = ""
			}
			inputs, err := supplyChainInputs(goExecFixture(extra), goExecFixtureRuns)
			if err != nil {
				t.Fatal(err)
			}
			for _, want := range tc.want {
				if _, ok := inputs[want]; !ok {
					t.Errorf("%s was not derived: %v", want, inputs)
				}
			}
			for _, not := range tc.not {
				if _, ok := inputs[not]; ok {
					t.Errorf("%s widened the trigger: %v", not, inputs)
				}
			}
		})
	}
	// An embed that matches nothing breaks the build of the package, so it fails the derivation.
	broken := goExecFixture(map[string]string{"internal/app/e.go": "package app\nimport _ \"embed\"\n//go:embed gone/*.txt\nvar e string\n"})
	if _, err := supplyChainInputs(broken, goExecFixtureRuns); err == nil {
		t.Error("a //go:embed pattern naming no tracked file was accepted")
	}
}

// A path an argument of a read names that is tracked nowhere must be declared with a reason; the
// declaration is per node, and a literal a node merely holds is never checked.
func TestSupplyChainGoUnresolvedReadsMustBeDeclared(t *testing.T) {
	repo := goExecFixture(map[string]string{"internal/app/u_test.go": `package app
import ("os"; "testing")
func TestSelectedGone(t *testing.T) { os.ReadFile("data/gone.json") }
func TestSelectedHolds(t *testing.T) { os.ReadFile(p); _ = "data/held.json"; _ = "word.json" }
func TestSelectedSlash(t *testing.T) { os.ReadFile(root + "/data/gone-slash.json") }
`})
	const site = `internal/app/u_test.go:TestSelectedGone "data/gone.json"`
	_, err := deriveSupplyChain(repo, goExecFixtureRuns, nil, nil)
	if err == nil || !strings.Contains(err.Error(), site) || strings.Contains(err.Error(), "TestSelectedHolds") {
		t.Fatalf("an undeclared unresolved read must name its node and only it: %v", err)
	}
	if _, err := deriveSupplyChain(repo, goExecFixtureRuns, nil, map[string]string{site: "synthetic"}); err == nil || !strings.Contains(err.Error(), `u_test.go:TestSelectedSlash "/data/gone-slash.json"`) {
		t.Fatalf("a leading-slash part naming nothing tracked must be unresolved: %v", err)
	}
	d, err := deriveSupplyChain(repo, goExecFixtureRuns, nil, map[string]string{site: "synthetic", `internal/app/u_test.go:TestSelectedSlash "/data/gone-slash.json"`: "synthetic"})
	if err != nil || !d.unresolved[site] {
		t.Fatalf("a declared unresolved read failed: %v %v", err, d.unresolved)
	}
}

// Mutation (finding 8): a new read inside a node whose other unresolved read is already declared
// must still fail until its own literal is declared. readConsolidatedWorkflow is declared for its
// workflow literals; a docs read added to it names a literal nobody declared.
func TestSupplyChainGoUnresolvedIsDeclaredPerLiteral(t *testing.T) {
	_, repo, runs, _ := supplyChainDerived(t)
	const file = "scripts/ci/consolidated_workflow_test.go"
	head := regexp.MustCompile(`func readConsolidatedWorkflow\([^\n]*\{\n`)
	loc := head.FindStringIndex(repo.files[file])
	if loc == nil {
		t.Fatalf("%s lost readConsolidatedWorkflow, the node this mutation anchors to", file)
	}
	files := map[string]string{}
	for k, v := range repo.files {
		files[k] = v
	}
	files[file] = repo.files[file][:loc[1]] + "\td := \"docs/development\"\n\t_, _ = os.ReadFile(filepath.Join(root, d, \"ci.md\"))\n" + repo.files[file][loc[1]:]
	_, err := deriveSupplyChain(newSupplyChainRepo(files), runs, supplyChainGoExecs, supplyChainGoUnresolved)
	if err == nil || !strings.Contains(err.Error(), "readConsolidatedWorkflow") || !strings.Contains(err.Error(), "ci.md") {
		t.Fatalf("a new unresolved read inside a declared node was accepted: %v", err)
	}
	if _, err := deriveSupplyChain(repo, runs, supplyChainGoExecs, supplyChainGoUnresolved); err != nil {
		t.Fatalf("the unmodified tree failed: %v", err)
	}
}
