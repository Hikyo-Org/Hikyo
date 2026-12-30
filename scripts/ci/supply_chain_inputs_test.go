package ci_test

import (
	"context"
	"fmt"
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

	"gopkg.in/yaml.v3"
)

// Contract: every input of a supply-chain-checks fixture must reach the
// fixtures on both paths that run them, and each is guarded on its own:
//   - PR CI (ci-feedback.yml, select-supply-chain-fixtures.sh) runs them when a
//     diff touches an entry of scripts/ci/supply-chain-fixture-inputs.txt.
//     TestSupplyChainInputListCoversEveryInput requires an entry for each input.
//   - The merge queue and ci-dev run them when the changed-path classifier
//     selects the job. TestSupplyChainFixtureInputsSelectTheJob requires that for
//     each input, so a path a fixture reads but the classifier narrows away (as
//     `*.go`, `docs/*` and the kind-script cases did) cannot skip the job there.
//
// Inputs are derived from the job itself, not listed: the repository paths each
// `run:` step names (scripts, directories, requirements), then, through every
// shell, Python or hook file reached that way, every tracked file it names,
// resolved from the repository root, from its own directory
// (`$(dirname "$0")/..`) or through a variable it assigns to that directory
// (`$script_dir/x`, `$repo_root/x`). Only code files (.sh, .py, .bash, hooks) are read for
// further names, so a data file is an input but not a source of more. The one
// exclusion is supplyChainSampleSources: the classifier fixture's sample paths.
// A directory a step names is read wholesale, except a Go package the job runs
// through `go test` (supplyChainGoPackages): there only the scripts its selected
// tests can run and the data files they read or glob are inputs
// (supply_chain_goexec_test.go).

const (
	supplyChainJob          = "supply-chain-checks"
	supplyChainValidateStep = "Validate the immutable caller revision"
	// A step that names no repository path cannot be proven covered, so a new
	// one must be recognized here or made to name its inputs.
	supplyChainInline = "Chart renders and carries release substitution anchors"
)

// Go packages run by the job compile most of the module; no path list can
// close that. A package must select the job or the test domain (`test` runs
// every package), which the contract asserts instead of the job alone. Each one
// must have a `go test` line in the job; TestSupplyChainGoExecsAreDeclared holds
// the two sets equal.
var supplyChainGoPackages = map[string]bool{
	"internal/app": true, "internal/releasetrust": true,
	"scripts/ci": true, "scripts/ci/pr-gate": true, "scripts/ci/queue-report": true,
	"scripts/ci/checksuites": true, "scripts/release": true,
}

// These scripts name repository paths as data: classifier patterns, planner
// samples and lane fixtures, not files they read. Only the code they reach is
// an input; their data paths are excluded on purpose, so a new script that
// merely mentions a path does not widen the trigger.
var supplyChainSampleSources = map[string]bool{
	"scripts/ci/classify-changed-paths.sh":      true,
	"scripts/ci/classify-changed-paths_test.sh": true,
	"scripts/ci/plan-merge-group.sh":            true,
	"scripts/ci/feedback-plan.sh":               true,
	"scripts/ci/fast-feedback.sh":               true,
	"scripts/ci/fast-feedback_test.sh":          true,
	"scripts/ci/fast-feedback-plan_test.sh":     true,
	"scripts/ci/fast-feedback-lanes_test.sh":    true,
	"scripts/ci/fast-feedback-deadline_test.sh": true,
	"scripts/ci/golangci-lint-new_test.sh":      true,
	// Comments and fixture payloads, not reads of the repository's own files.
	"scripts/ci/check-doc-status_test.sh":        true,
	"scripts/ci/discover-dev-prs.sh":             true,
	"scripts/ci/security-compose-rehearsal.sh":   true,
	"scripts/ci/security-pi-rehearsal.sh":        true,
	"scripts/release/prepare-image-root_test.sh": true,
	// Documentation hints, allowed-path lists and ledger payloads naming docs pages.
	"scripts/ci/check-docs-impact.sh":         true,
	"scripts/ci/check-docs-impact_test.sh":    true,
	"scripts/release/stable-ceremony.sh":      true,
	"scripts/release/stable-ceremony_test.sh": true,
}

// A text-only file is an input itself (a fixture greps it, a classifier sample or a Go test names or
// reads it) but the job runs it nowhere, so what it reads is not an input. check-cache-policy_test.sh
// only greps verify-docs.sh; classify-changed-paths_test.sh names k8s-e2e.sh as a sample path and
// pnpm_cache_workflow_test.go compares install-corepack.sh as text. One rule proves each:
// supplyChainRunMentions finds no step, no derived shell or Python input that is not text-only
// itself, and no selected Go test that may run it (the same rule the never-executed directory
// exemptions use), checked by TestSupplyChainExemptionsHoldStructurally.
var supplyChainTextOnly = map[string]bool{
	"scripts/ci/verify-docs.sh":      true,
	"scripts/ci/k8s-e2e.sh":          true,
	"scripts/ci/install-corepack.sh": true,
}

// supplyChainNamedNotRead lists, per script, tracked paths it names that no
// fixture of the job reads, so they are not inputs. Each is a production
// default or a destination the fixture replaces before use, and a script that
// is an input keeps all its other names. TestSupplyChainNamedNotReadIsCurrent
// holds every entry to a name the script still carries. If a fixture starts
// reading one of these files, delete its entry here and list the path.
var supplyChainNamedNotRead = map[string]map[string]string{
	// The fixture clones the repository and overwrites api/openapi.yaml with its
	// own base.yaml before any guard run that reads it; the guard script names the
	// real file as the production default.
	"scripts/ci/check-api-freeze_test.sh": {"api/openapi.yaml": "destination overwritten with the fixture's base.yaml and revised.yaml"},
	"scripts/ci/check-api-freeze.sh":      {"api/openapi.yaml": "production default; the fixture runs it on its own spec in a clone"},
	// The fixture always passes its own registry, so the default is never read.
	"scripts/ci/check-parity-issues.sh": {"api/parity.yaml": "production default; every fixture run passes its own registry"},
	// A link in the comment text the script posts, not a file it reads.
	"scripts/ci/report-dco.sh": {"CONTRIBUTING.md": "URL inside the posted comment"},
}

// LICENSE is named by a script the job's fixtures run (prepare-image-root.sh)
// and is also read by check-oss-policy.sh, which the docs job runs on every
// docs plan (ci.yml, verify-docs.sh). Selecting supply-chain-checks for it
// would end the docs-only merge-group fast path for no extra coverage, so the
// classifier guard accepts the docs plan for it. It still has a list entry: a
// PR that edits it runs the fixtures. The other root documents and the docs
// files check-oss-policy_test.sh copies are no longer inputs: that script is
// only stubbed by a Go test the job does not run.
var supplyChainCoveredByDocsJob = map[string]bool{"LICENSE": true}

// supplyChainGoDomain reports whether an input is Go code the feedback lanes
// already test: a listed package, or a single .go file. These select the job or
// the test domain in the classifier and have no entry in the input list.
func supplyChainGoDomain(p string) bool {
	return supplyChainGoPackages[p] || path.Ext(p) == ".go"
}

var supplyChainToken = regexp.MustCompile(`[A-Za-z0-9_.@/+-]+`)

var (
	// `var=...` at the start of a line, and a `$var/path` or `${var}/path` reference.
	supplyChainAssign = regexp.MustCompile(`(?m)^\s*(?:local\s+|export\s+|readonly\s+)?([A-Za-z_][A-Za-z0-9_]*)=(.*)$`)
	supplyChainVarRef = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?/([A-Za-z0-9_.@/+-]+)`)
	// The script's own directory plus an optional relative path (/.. climbs).
	supplyChainSelfDir = regexp.MustCompile(`\$\(dirname (?:-- )?"\$(?:0|\{BASH_SOURCE\[0\]\})"\)((?:/[A-Za-z0-9_.@+-]+)*)|\$\{(?:0|BASH_SOURCE\[0\])%/\*\}((?:/[A-Za-z0-9_.@+-]+)*)`)
	// An earlier directory variable climbed with /.. segments.
	supplyChainVarDir = regexp.MustCompile(`\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?((?:/\.\.)*)["\s]`)
	// A whole value that is an earlier directory variable plus a relative path.
	supplyChainVarJoin = regexp.MustCompile(`^"?\$\{?([A-Za-z_][A-Za-z0-9_]*)\}?((?:/[A-Za-z0-9_.@+-]+)*)"?\s*$`)
)

var (
	// Path(__file__)[.resolve()] followed by .parent, .parents[N] or .with_name("x"),
	// then joined string literals with `/` or .joinpath(...).
	pyBase    = `Path\(__file__\)(?:\.resolve\(\))?(?:\.parents\[(\d+)\]|((?:\.parent\b)+)|\.with_name\(\s*["']([^"']+)["']\s*\))`
	pyJoin    = `((?:\s*/\s*["'][^"']+["'])*)(?:\.joinpath\(([^)]*)\))?`
	pyExpr    = regexp.MustCompile(pyBase + pyJoin)
	pyAssign  = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*` + pyBase + pyJoin)
	pyLiteral = regexp.MustCompile(`["']([^"']+)["']`)
)

// pyResolve evaluates one pyBase+pyJoin match (groups from i) for a file to the
// path it names, and whether the expression is a reference worth checking: it
// has a join or a with_name (which names a sibling file or directory).
func pyResolve(file string, m []string, i int) (p string, joined bool) {
	switch {
	case m[i+2] != "":
		p = path.Join(path.Dir(file), m[i+2])
	case m[i+1] != "":
		p = path.Dir(file)
		for n := strings.Count(m[i+1], ".parent") - 1; n > 0; n-- {
			p = path.Dir(p)
		}
	default:
		n, _ := strconv.Atoi(m[i])
		p = path.Dir(file)
		for ; n > 0; n-- {
			p = path.Dir(p)
		}
	}
	for _, lit := range pyLiteral.FindAllStringSubmatch(m[i+3]+m[i+4], -1) {
		p, joined = path.Join(p, lit[1]), true
	}
	return p, joined || m[i+2] != ""
}

// pyRefs returns the paths a Python file names relative to __file__, directly
// or through a variable assigned from such an expression (with_name variables
// too: they may name a directory). A variable assigned two different paths has
// no single meaning at a use, so it is an error rather than a guess.
func pyRefs(file, content string) (refs []string, err error) {
	vars := map[string]string{}
	for _, m := range pyAssign.FindAllStringSubmatch(content, -1) {
		p, _ := pyResolve(file, m, 2)
		if prev, ok := vars[m[1]]; ok && prev != p {
			return nil, fmt.Errorf("%s assigns %s both %s and %s; give them distinct names", file, m[1], prev, p)
		}
		vars[m[1]] = p
	}
	for _, m := range pyExpr.FindAllStringSubmatch(content, -1) {
		if p, joined := pyResolve(file, m, 1); joined {
			refs = append(refs, p)
		}
	}
	for name, base := range vars {
		// A use is the bare name, not an attribute (self.root) or a longer word.
		use := regexp.MustCompile(`(?m)(?:^|[^\w.])` + regexp.QuoteMeta(name) + `((?:\s*/\s*["'][^"']+["'])+)`)
		for _, m := range use.FindAllStringSubmatch(content, -1) {
			p := base
			for _, lit := range pyLiteral.FindAllStringSubmatch(m[1], -1) {
				p = path.Join(p, lit[1])
			}
			refs = append(refs, p)
		}
	}
	return refs, nil
}

// scriptDirs follows each assignment of a variable in order: to the script's own
// directory or the repository root (git rev-parse --show-toplevel), or to
// something else, which stops it resolving until a later self-directory
// assignment. The returned lookup gives the directory at a byte offset.
func (r supplyChainRepo) scriptDirs(file, content string) (dirAt func(name string, at int) (string, bool), selfDirs func(name string) []string) {
	type event struct {
		at  int
		dir string // "" once reassigned to something that is not a directory of the repository
	}
	events := map[string][]event{}
	lookup := func(name string, at int) (string, bool) {
		var dir string
		for _, e := range events[name] {
			if e.at < at {
				dir = e.dir
			}
		}
		return dir, dir != ""
	}
	// Position is not control flow: a use above its assignment (a function
	// body), after a reassignment or in a branch may still mean the script
	// directory, so every directory a name is ever assigned stays a candidate.
	// Gap 3 of #1744 asked to fail rather than skip an unplaceable use; keeping all
	// candidates satisfies the no-silent-skip property differently: a use is never
	// dropped, it selects the tracked file under every candidate (over-selecting only
	// widens the trigger), and the strict error stays for uses placed by position.
	selfDirs = func(name string) (dirs []string) {
		for _, e := range events[name] {
			if e.dir != "" && !slices.Contains(dirs, e.dir) {
				dirs = append(dirs, e.dir)
			}
		}
		return dirs
	}
	for _, loc := range supplyChainAssign.FindAllStringSubmatchIndex(content, -1) {
		name, rhs := content[loc[2]:loc[3]], content[loc[4]:loc[5]]+" "
		dir := ""
		// A variable derived from another may hold a path under each directory that one may hold. The
		// one placed by position goes last, where lookup finds it.
		var others []string
		derive := func(from, rest string) {
			for _, base := range selfDirs(from) {
				others = append(others, path.Join(base, rest))
			}
			if base, ok := lookup(from, loc[0]); ok {
				dir = path.Join(base, rest)
			}
		}
		if g := supplyChainSelfDir.FindStringSubmatch(rhs); g != nil {
			dir = path.Join(path.Dir(file), g[1]+g[2])
		} else if strings.Contains(rhs, "git rev-parse --show-toplevel") {
			dir = "."
		} else if g := supplyChainVarJoin.FindStringSubmatch(rhs); g != nil {
			derive(g[1], g[2])
		} else if g := supplyChainVarDir.FindStringSubmatch(rhs); g != nil && strings.Contains(rhs, "pwd") {
			derive(g[1], g[2])
		}
		for _, dir := range append(others, dir) {
			if _, isFile := r.files[dir]; isFile {
				dir = "" // a trailing file path (x=$(dirname "$0")/x.sh) is not a directory
			}
			events[name] = append(events[name], event{loc[0], dir})
		}
	}
	return lookup, selfDirs
}

// varRefs returns the tracked paths a code file names through its own directory
// variables. A reference through one that no tracked path satisfies and that
// names a code file is an error, not a skip; variables the script does not
// assign that way (temporary and fixture directories) are not references.
func (r supplyChainRepo) varRefs(file, content string) ([]string, error) {
	refs, err := r.varRefsAt(file, content)
	paths := make([]string, len(refs))
	for i, ref := range refs {
		paths[i] = ref.path
	}
	return paths, err
}

// supplyChainRef is a tracked path a code file names through a directory variable, with the byte
// offset of the reference (-1 for Python, whose references carry no position).
type supplyChainRef struct {
	path string
	at   int
}

func (r supplyChainRepo) varRefsAt(file, content string) ([]supplyChainRef, error) {
	if path.Ext(file) == ".py" {
		var refs []supplyChainRef
		found, err := pyRefs(file, content)
		if err != nil {
			return nil, err
		}
		for _, p := range found {
			if _, ok := r.files[p]; ok || r.isDir(p) {
				refs = append(refs, supplyChainRef{p, -1})
			} else if isCode(p) {
				return nil, fmt.Errorf("%s names %s relative to __file__, which resolves to no tracked file", file, p)
			}
		}
		return refs, nil
	}
	dirOf, selfDirs := r.scriptDirs(file, content)
	var refs []supplyChainRef
	for _, loc := range supplyChainVarRef.FindAllStringSubmatchIndex(content, -1) {
		m := []string{content[loc[0]:loc[1]], content[loc[2]:loc[3]], content[loc[4]:loc[5]]}
		rest := strings.TrimRight(m[2], ".,:;")
		// The last assignment may be conditional, so count a tracked file or directory under any
		// directory the name was ever assigned. Only the one placed by position must exist: a name
		// cleared at this position is no error, which would refuse fixture copies the script
		// rebuilds under that name.
		for _, dir := range selfDirs(m[1]) {
			q := path.Join(dir, rest)
			if _, tracked := r.files[q]; tracked || r.isDir(q) {
				refs = append(refs, supplyChainRef{q, loc[0]})
			}
		}
		if base, ok := dirOf(m[1], loc[0]); ok {
			p := path.Join(base, rest)
			if _, tracked := r.files[p]; !tracked && !r.isDir(p) && isCode(p) {
				return nil, fmt.Errorf("%s names %s, which resolves to no tracked file (%s)", file, m[0], p)
			}
		}
	}
	return refs, nil
}

type supplyChainRepo struct {
	files map[string]string // tracked path -> content ("" for non-code)
	dirs  map[string]bool
}

func newSupplyChainRepo(files map[string]string) supplyChainRepo {
	r := supplyChainRepo{files: files, dirs: map[string]bool{}}
	for f := range files {
		for d := path.Dir(f); d != "."; d = path.Dir(d) {
			r.dirs[d] = true
		}
	}
	return r
}

func (r supplyChainRepo) isDir(p string) bool { return r.dirs[p] }

func isCode(p string) bool {
	switch path.Ext(p) {
	case ".sh", ".py", ".bash":
		return true
	}
	return strings.HasPrefix(p, ".githooks/")
}

// resolve maps a token to a tracked path, from the repository root or from the
// directory of the file that names it.
func (r supplyChainRepo) resolve(token, from string) (string, bool) {
	token = strings.TrimRight(token, ".,:;")
	var candidates []string
	if from != "" {
		candidates = append(candidates, path.Join(path.Dir(from), token))
	}
	root := token
	for strings.HasPrefix(root, "./") || strings.HasPrefix(root, "../") {
		root = strings.TrimPrefix(strings.TrimPrefix(root, "./"), "../")
	}
	root = strings.TrimRight(root, "/") // `web/` names the directory `web`
	candidates = append(candidates, root)
	for _, c := range candidates {
		if _, ok := r.files[c]; ok {
			return c, true
		}
		if r.isDir(c) {
			return c, true
		}
	}
	return "", false
}

// supplyChainStepInput keeps a path a `run:` step names. A bare word that
// resolves to a root directory (`chart`, `docs`, `release` in prose or flags) is
// excluded on purpose; a tracked root file (`fixture-policy.json`) is an input.
func supplyChainStepInput(r supplyChainRepo, p string) bool {
	if strings.Contains(p, "/") {
		return true
	}
	_, isFile := r.files[p]
	return isFile
}

// supplyChainFilesOf returns the tracked files an input stands for: the file itself, or every file under a directory.
func supplyChainFilesOf(r supplyChainRepo, p string) []string {
	if _, ok := r.files[p]; ok {
		return []string{p}
	}
	var files []string
	for f := range r.files {
		if strings.HasPrefix(f, p+"/") {
			files = append(files, f)
		}
	}
	return files
}

// supplyChainConsumedData names, per directory input that holds data, one file the job reads
// there. The classifier is probed with it, since a rule for that file alone leaves the directory's
// `dir/probe` fallback selecting the job. TestSupplyChainDataDirectoriesHaveASample keeps it complete.
var supplyChainConsumedData = map[string]string{
	"internal/releasetrust/testdata":                       "internal/releasetrust/testdata/stable-v1.1.0/release-manifest.json",
	".github/workflows":                                    ".github/workflows/ci.yml",
	"api/testdata/freeze/delete-deprecated-endpoint-fails": "api/testdata/freeze/delete-deprecated-endpoint-fails/base.yaml",
	"chart/hikyo":                                          "chart/hikyo/templates/networkpolicy.yaml",
	"chart/hikyo/crds":                                     "chart/hikyo/crds/hikyo.dev_hikyosecrets.yaml",
	"install/gitops":                                       "install/gitops/argo-cd.yaml",
	"install/testdata":                                     "install/testdata/stable-workflow-v1.1.0/metadata.json",
	"install/testdata/stable-workflow-v1.1.0":              "install/testdata/stable-workflow-v1.1.0/metadata.json",
	"release/trust":                                        "release/trust/root.json",
	"scripts/ci/managed-config-upgrade":                    "scripts/ci/managed-config-upgrade/requirements.txt",
	"scripts/ops/audit-collector":                          "scripts/ops/audit-collector/rehearsal.Dockerfile",
	"scripts/ops/audit-collector/systemd":                  "scripts/ops/audit-collector/systemd/hikyo-evidence-monitor.timer",
}

// supplyChainWithAllData returns d with every data file under each directory input as consumed, not
// only the sample: a classifier rule may narrow away any one of them. Each file costs a classifier
// run, so only the guard over the real tree uses it.
func supplyChainWithAllData(r supplyChainRepo, d supplyChainDerivation) supplyChainDerivation {
	consumed := map[string][]string{}
	for p := range d.inputs {
		consumed[p] = slices.Clone(d.consumed[p])
		if !r.isDir(p) || supplyChainGoPackages[p] {
			continue
		}
		for _, f := range supplyChainFilesOf(r, p) {
			if supplyChainIsData(f) && !slices.Contains(consumed[p], f) {
				consumed[p] = append(consumed[p], f)
			}
		}
	}
	d.consumed = consumed
	return d
}

// supplyChainDerivation is the result of reading the job: every input with the
// step or file that led to it, the files consumed under each directory
// input (what the job actually reads there), and the opaque Go exec sites met.
type supplyChainDerivation struct {
	inputs map[string]string
	// importedEmbeds maps a file embedded by a compiled, not tested, package to that package.
	importedEmbeds map[string]string
	consumed       map[string][]string
	opaque         map[string]bool
	// goDirs: Go package arguments of go build/run/test/list in a derived script, with the script
	// that names them. They are Go domain (any .go file selects the test domain), not listed.
	goDirs map[string]string
	// unresolved: the path-shaped literals of reading nodes that name nothing tracked, as met.
	unresolved map[string]bool
}

// supplyChainInputs returns every derived input path and the step that led to it.
func supplyChainInputs(r supplyChainRepo, runs map[string]string) (map[string]string, error) {
	d, err := deriveSupplyChain(r, runs, supplyChainGoExecs, supplyChainGoUnresolved)
	return d.inputs, err
}

func deriveSupplyChain(r supplyChainRepo, runs map[string]string, declared map[string][]string, declaredUnresolved map[string]string) (supplyChainDerivation, error) {
	d := supplyChainDerivation{inputs: map[string]string{}, consumed: map[string][]string{}, opaque: map[string]bool{}, unresolved: map[string]bool{}, goDirs: map[string]string{}}
	inputs := d.inputs
	goRuns, err := supplyChainGoRuns(runs)
	if err != nil {
		return d, err
	}
	var queue, undeclared []string
	add := func(p, origin string) {
		if _, ok := inputs[p]; !ok {
			inputs[p] = origin
			queue = append(queue, p)
		}
	}
	for name, run := range runs {
		found := false
		for _, token := range supplyChainTokens(run) {
			if p, ok := r.resolve(token, ""); ok && supplyChainStepInput(r, p) {
				add(p, name)
				found = true
			}
		}
		if !found && name != supplyChainInline {
			return d, fmt.Errorf("step %q names no repository path; name its inputs or extend the contract", name)
		}
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		if supplyChainGoPackages[p] && r.isDir(p) {
			// A Go package is run through go test: only the scripts its selected tests can run are read.
			filter, ok := goRuns[p]
			if !ok {
				return d, fmt.Errorf("Go package %s is an input but no go test line of the job names it", p)
			}
			res, err := r.goExecs(p, filter)
			if err != nil {
				return d, err
			}
			for site := range res.opaque {
				d.opaque[site] = true
				scripts, ok := declared[site]
				if !ok {
					return d, fmt.Errorf("go test ./%s execs something a static read cannot see at %s; declare what it runs in supplyChainGoExecs", p, site)
				}
				for _, script := range scripts {
					if _, tracked := r.files[script]; !tracked || !isCode(script) {
						return d, fmt.Errorf("supplyChainGoExecs[%s] names %s, which is not a tracked script", site, script)
					}
					res.scripts[script] = "declared exec at " + site
				}
			}
			for site := range res.unresolved {
				d.unresolved[site] = true
				if declaredUnresolved[site] == "" {
					undeclared = append(undeclared, site)
				}
			}
			for script, origin := range res.scripts {
				add(script, origin)
				d.consumed[p] = append(d.consumed[p], script)
			}
			for file, origin := range res.data {
				add(file, origin)
			}
			continue
		}
		if data := supplyChainConsumedData[p]; r.isDir(p) {
			if _, tracked := r.files[data]; tracked {
				d.consumed[p] = append(d.consumed[p], data)
			}
		}
		for _, code := range supplyChainFilesOf(r, p) {
			if !isCode(code) || supplyChainTextOnly[code] {
				continue
			}
			if r.isDir(p) {
				d.consumed[p] = append(d.consumed[p], code)
			}
			content := withoutCommentLines(code, r.files[code])
			for _, token := range supplyChainTokens(content) {
				q, ok := r.resolve(token, code)
				if !ok || r.isDir(q) || (!isCode(q) && supplyChainSampleSources[code]) || supplyChainNamedNotRead[code][q] != "" {
					continue
				}
				add(q, code)
			}
			names, err := r.dirNames(code, content)
			if err != nil {
				return d, err
			}
			for dir := range names.goDirs {
				d.goDirs[dir] = code
			}
			for dir := range names.read {
				if _, exempt := supplyChainDirNamedNotRead[code][dir]; !exempt && !supplyChainSampleSources[code] {
					add(dir, code)
				}
			}
			refs, err := r.varRefs(code, content)
			if err != nil {
				return d, err
			}
			for _, q := range refs {
				if !r.isDir(q) && (isCode(q) || !supplyChainSampleSources[code]) && supplyChainNamedNotRead[code][q] == "" {
					add(q, code)
				}
			}
		}
	}
	if sort.Strings(undeclared); len(undeclared) > 0 {
		return d, fmt.Errorf("selected Go tests read paths that name nothing tracked; declare each in supplyChainGoUnresolved with the reason:\n%s", strings.Join(undeclared, "\n"))
	}
	return d, nil
}

var supplyChainHeredoc = regexp.MustCompile(`<<(-?)\s*['"]?([A-Za-z_][A-Za-z0-9_]*)['"]?`)

// withoutCommentLines blanks full-line comments (shell and Python both use #),
// which name paths without reading them, keeping every byte offset so
// assignment positions still line up. A #-leading line inside a shell heredoc
// or a Python triple-quoted string is data and stays, as do shebangs and
// trailing comments.
func withoutCommentLines(file, s string) string {
	python := strings.HasSuffix(file, ".py")
	lines := strings.SplitAfter(s, "\n")
	var heredocs []string // pending terminators, in order
	stripTabs := map[string]bool{}
	quote := "" // the open Python triple quote, if any
	for i, line := range lines {
		body := strings.TrimRight(line, "\n")
		if len(heredocs) > 0 {
			end := body
			if stripTabs[heredocs[0]] {
				end = strings.TrimLeft(end, "\t")
			}
			if end == heredocs[0] {
				heredocs = heredocs[1:]
			}
			continue
		}
		if quote == "" {
			if t := strings.TrimSpace(body); strings.HasPrefix(t, "#") && !strings.HasPrefix(t, "#!") {
				lines[i] = strings.Repeat(" ", len(body)) + line[len(body):]
				continue
			}
		}
		if python {
			for rest := body; ; {
				if quote == "" {
					d, s := strings.Index(rest, `"""`), strings.Index(rest, "'''")
					if d < 0 && s < 0 {
						break
					}
					if s < 0 || (d >= 0 && d < s) {
						quote, rest = `"""`, rest[d+3:]
					} else {
						quote, rest = "'''", rest[s+3:]
					}
				} else {
					j := strings.Index(rest, quote)
					if j < 0 {
						break
					}
					quote, rest = "", rest[j+3:]
				}
			}
			continue
		}
		for _, m := range supplyChainHeredoc.FindAllStringSubmatch(strings.ReplaceAll(body, "<<<", "   "), -1) {
			heredocs = append(heredocs, m[2])
			stripTabs[m[2]] = m[1] == "-"
		}
	}
	return strings.Join(lines, "")
}

func supplyChainRuns(t *testing.T, ci []byte) map[string]string {
	t.Helper()
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(ci, &workflow); err != nil {
		t.Fatal(err)
	}
	runs := map[string]string{}
	for _, s := range workflow.Jobs[supplyChainJob].Steps {
		if s.Run != "" && s.Name != supplyChainValidateStep {
			runs[s.Name] = s.Run
		}
	}
	if len(runs) < 30 {
		t.Fatalf("%s lost its fixture steps: %d", supplyChainJob, len(runs))
	}
	return runs
}

func supplyChainRepository(t *testing.T, root string) supplyChainRepo {
	t.Helper()
	list, err := exec.CommandContext(context.Background(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range strings.Split(strings.TrimRight(string(list), "\x00"), "\x00") {
		if f == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			continue // tracked but deleted in this worktree
		}
		if isCode(f) || (path.Ext(f) == ".go" && supplyChainGoPackages[path.Dir(f)]) { // Go sources of a job-run package feed the exec derivation
			data, err := os.ReadFile(filepath.Join(root, f))
			if err != nil {
				t.Fatal(err)
			}
			files[f] = string(data)
		} else {
			files[f] = ""
		}
	}
	return newSupplyChainRepo(files)
}

// supplyChainUncovered classifies each input with the given classifier and
// returns those that do not select the job (or, for Go packages, the test
// domain). For a directory input it also probes the code files the job consumes
// under it (the derivation's consumed set, not every tracked file): a narrower
// classifier rule can exclude such a descendant while the directory's own
// fallback rule still selects `dir/probe`.
func supplyChainUncovered(t *testing.T, classifier, registry string, r supplyChainRepo, d supplyChainDerivation) []string {
	t.Helper()
	var bad []string
	probe := func(p, from string, want []string) {
		cmd := exec.CommandContext(context.Background(), "sh", classifier, "--files")
		cmd.Env = append(os.Environ(), "CI_JOB_REGISTRY="+registry)
		cmd.Stdin = strings.NewReader(p + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("classify %s: %v", p, err)
		}
		var plan map[string]bool
		if err := yaml.Unmarshal(out, &plan); err != nil {
			t.Fatal(err)
		}
		for _, job := range want {
			if plan[job] {
				return
			}
		}
		bad = append(bad, fmt.Sprintf("%s (%s) does not select %s", p, from, strings.Join(want, " or ")))
	}
	for p, origin := range d.inputs {
		target, want := p, []string{supplyChainJob}
		if r.isDir(p) {
			target = p + "/probe"
		}
		if supplyChainGoPackages[p] {
			target = p + "/probe.go"
		}
		if supplyChainGoDomain(p) {
			want = []string{supplyChainJob, "test"}
		}
		if supplyChainCoveredByDocsJob[p] {
			want = []string{"docs"}
		}
		probe(target, fmt.Sprintf("input %s from %s", p, origin), want)
		for _, f := range d.consumed[p] {
			if _, own := d.inputs[f]; !own {
				probe(f, fmt.Sprintf("consumed under directory input %s", p), []string{supplyChainJob})
			}
		}
	}
	sort.Strings(bad)
	return bad
}

// supplyChainUncoveredGoDirs probes `.go` files under the Go package arguments scripts of the job
// name: they are scoped to the job or the test domain rather than listed.
func supplyChainUncoveredGoDirs(t *testing.T, classifier, registry string, d supplyChainDerivation) []string {
	t.Helper()
	var bad []string
	for dir, origin := range d.goDirs {
		cmd := exec.CommandContext(context.Background(), "sh", classifier, "--files")
		cmd.Env = append(os.Environ(), "CI_JOB_REGISTRY="+registry)
		cmd.Stdin = strings.NewReader(dir + "/probe.go\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("classify %s: %v", dir, err)
		}
		var plan map[string]bool
		if err := yaml.Unmarshal(out, &plan); err != nil {
			t.Fatal(err)
		}
		if !plan[supplyChainJob] && !plan["test"] {
			bad = append(bad, fmt.Sprintf("%s/probe.go (Go package argument of %s) selects neither %s nor the test domain", dir, origin, supplyChainJob))
		}
	}
	sort.Strings(bad)
	return bad
}

func TestSupplyChainFixtureInputsSelectTheJob(t *testing.T) {
	t.Parallel()
	root, repo, _, derived := supplyChainDerived(t)
	inputs := derived.inputs
	for _, must := range []string{".githooks/pre-push", "scripts/git/install-hooks.sh", "scripts/ci/check-commit-signatures.sh", "scripts/release", "chart/hikyo/values.yaml"} {
		if _, ok := inputs[must]; !ok {
			t.Errorf("derivation lost known input %s (%d inputs)", must, len(inputs))
		}
	}
	classifier := filepath.Join(root, "scripts/ci/classify-changed-paths.sh")
	registry := filepath.Join(root, "scripts/ci/ci-job-registry.json")
	for _, bad := range supplyChainUncovered(t, classifier, registry, repo, supplyChainWithAllData(repo, derived)) {
		t.Error(bad)
	}
	for _, bad := range supplyChainUncoveredImportedEmbeds(t, classifier, registry, derived) {
		t.Error(bad)
	}
}
