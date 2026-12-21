package main

import (
	"bytes"
	"cmp"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/doc"
	"go/format"
	"go/parser"
	"go/token"
	"hash/fnv"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// stableJSON reproduces encoding/json (v1) output bytes. The planner is built
// as a lone file copied outside the module (see ci.yml), so it cannot import
// internal/jsonwire and keeps its own copy of those options; internal/lint fails
// when the two option lists differ.
var stableJSON = json.JoinOptions(
	json.Deterministic(true),
	json.FormatNilSliceAsNull(true),
	json.FormatNilMapAsNull(true),
	jsontext.EscapeForHTML(true),
	jsontext.EscapeForJS(true),
	jsontext.PreserveRawStrings(true),
)

type packageInfo struct {
	ImportPath   string
	Dir          string
	TestGoFiles  []string
	XTestGoFiles []string
	Module       *struct {
		Dir string
	}
	relativePath string
}

type fuzzTarget struct {
	packagePath string
	name        string
	relativeDir string
}

type isolationTest struct {
	name string
}

type options struct {
	root       string
	shard      int
	shardCount int
}

var preferredShards = map[string]map[string]int{
	"fuzz": {
		"internal/importer":      0,
		"internal/crypto":        1,
		"internal/crypto/backup": 1,
		"internal/compose":       2,
		"internal/samlsp":        2,
		"internal/scimproto":     2,
	},
}

func main() {
	if err := run(os.Args[1:], os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "analysis shards: %v\n", err)
		os.Exit(2)
	}
}

func run(args []string, output io.Writer) error {
	if len(args) == 1 && args[0] == "--supports-all-v1" {
		_, err := fmt.Fprintln(output, "analysis-shards-all-v1")
		return err
	}
	if len(args) > 0 && args[0] == "all" {
		return runAll(args[1:], output)
	}
	if len(args) > 0 && (args[0] == "check-race-timings" || args[0] == "race-weights") {
		return runRaceTimings(args[0], args[1:], output)
	}
	if len(args) > 0 && args[0] == "isolation-weights" {
		return runIsolationWeights(args[1:], output)
	}
	if len(args) == 0 || (args[0] != "race" && args[0] != "fuzz" && args[0] != "isolation" && args[0] != "isolation-race") {
		return errors.New("usage: analysis-shards race|fuzz|isolation|isolation-race --root DIR --shard N --shards N; all --root DIR --race-shards N --shards N; check-race-timings --root DIR --timings DIR; race-weights --root DIR --timings DIR --source TEXT; isolation-weights --root DIR --logs DIR --source TEXT")
	}
	kind := args[0]
	flags := flag.NewFlagSet(kind, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	var opts options
	flags.StringVar(&opts.root, "root", ".", "repository root")
	flags.IntVar(&opts.shard, "shard", -1, "zero-based shard index")
	flags.IntVar(&opts.shardCount, "shards", 0, "total shard count")
	if err := flags.Parse(args[1:]); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	if opts.shardCount < 1 {
		return errors.New("shards must be positive")
	}
	if opts.shard < 0 || opts.shard >= opts.shardCount {
		return fmt.Errorf("shard %d is outside [0,%d)", opts.shard, opts.shardCount)
	}

	packages, err := listPackages(opts.root)
	if err != nil {
		return err
	}
	switch kind {
	case "race":
		return writeRaceShard(output, packages, opts)
	case "fuzz":
		return writeFuzzShard(output, packages, opts)
	case "isolation":
		return writeIsolationShard(output, packages, opts, false)
	case "isolation-race":
		return writeIsolationShard(output, packages, opts, true)
	default:
		panic("unreachable analysis kind")
	}
}

type completePlan struct {
	RacePlan      [][]string `json:"race_plan"`
	FuzzPlan      [][]string `json:"fuzz_plan"`
	IsolationPlan [][]string `json:"isolation_plan"`
	RaceShards    []int      `json:"race_shards"`
	Shards        []int      `json:"shards"`
}

func runAll(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("all", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("root", ".", "repository root")
	raceCount := flags.Int("race-shards", 0, "number of race shards")
	shardCount := flags.Int("shards", 0, "number of fuzz and isolation shards")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 {
		return errors.New("unexpected positional arguments")
	}
	// Bound allocations before inventory construction. Empty assignments are
	// refused below rather than letting a matrix leg pass without work.
	if *raceCount < 1 || *raceCount > 256 || *shardCount < 1 || *shardCount > 256 {
		return errors.New("race-shards and shards must be between 1 and 256")
	}
	packages, err := listPackages(*root)
	if err != nil {
		return err
	}
	plan, err := planAll(packages, *raceCount, *shardCount)
	if err != nil {
		return err
	}
	// Construct and validate every family before writing any result. Discovery
	// errors cannot leave a partial JSON plan for downstream jobs to consume.
	b, err := json.Marshal(plan, stableJSON)
	if err != nil {
		return err
	}
	_, err = output.Write(append(b, '\n'))
	return err
}

func planAll(packages []packageInfo, raceCount, shardCount int) (completePlan, error) {
	races, err := planRace(packages, raceCount)
	if err != nil {
		return completePlan{}, err
	}
	fuzz, err := discoverFuzzTargets(packages)
	if err != nil {
		return completePlan{}, err
	}
	isolation, err := discoverIsolationTargets(packages, false)
	if err != nil {
		return completePlan{}, err
	}
	plan := completePlan{
		RacePlan: make([][]string, raceCount), FuzzPlan: make([][]string, shardCount),
		IsolationPlan: make([][]string, shardCount), RaceShards: make([]int, raceCount), Shards: make([]int, shardCount),
	}
	for index, shard := range races {
		plan.RacePlan[index] = raceShardLines(shard)
		plan.RaceShards[index] = index
	}
	fuzzShard := fuzzShards(fuzz, shardCount)
	for _, target := range fuzz {
		index := fuzzShard[target.relativeDir]
		plan.FuzzPlan[index] = append(plan.FuzzPlan[index], target.packagePath+"\t"+target.name)
	}
	plan.IsolationPlan = planIsolation(isolation, shardCount)
	for index := range plan.Shards {
		plan.Shards[index] = index
	}
	for _, family := range []struct {
		name   string
		shards [][]string
	}{{"race", plan.RacePlan}, {"fuzz", plan.FuzzPlan}, {"isolation", plan.IsolationPlan}} {
		for index, targets := range family.shards {
			if len(targets) == 0 {
				return completePlan{}, fmt.Errorf("%s shard %d is empty", family.name, index)
			}
		}
	}
	if err := checkPlanCoverage(packages, fuzz, isolation, plan); err != nil {
		return completePlan{}, err
	}
	return plan, nil
}

// checkPlanCoverage refuses a plan that does not run every target exactly
// once: each race package whole, or each of a split suite's targets; every
// fuzz target; every isolation test. It reads only the inventory and the
// rendered plan, never the placement, so a placement bug cannot hide here.
func checkPlanCoverage(packages []packageInfo, fuzz []fuzzTarget, isolation []isolationTest, plan completePlan) error {
	want := map[string]int{}
	for index := range packages {
		pkg := &packages[index]
		if raceExcluded[pkg.relativePath] {
			continue
		}
		if _, split := raceTargetSeconds[pkg.relativePath]; !split {
			want["race "+pkg.ImportPath] = 1
			continue
		}
		tests, err := discoverPackageTargets(*pkg, true)
		if err != nil {
			return err
		}
		for _, test := range tests {
			want["race "+pkg.ImportPath+"\t"+test.name]++
		}
	}
	for _, target := range fuzz {
		want["fuzz "+target.packagePath+"\t"+target.name]++
	}
	for _, test := range isolation {
		want["isolation "+test.name]++
	}
	got := map[string]int{}
	for _, shard := range plan.RacePlan {
		for _, line := range shard {
			pkg, filter, split := strings.Cut(line, "\t")
			if !split {
				got["race "+pkg]++
				continue
			}
			names, ok := strings.CutPrefix(filter, "^(")
			names, closed := strings.CutSuffix(names, ")$")
			if !ok || !closed {
				return fmt.Errorf("race plan line %q has a malformed filter", line)
			}
			for _, name := range strings.Split(names, "|") {
				got["race "+pkg+"\t"+name]++
			}
		}
	}
	for _, shard := range plan.FuzzPlan {
		for _, line := range shard {
			got["fuzz "+line]++
		}
	}
	for _, shard := range plan.IsolationPlan {
		for _, name := range shard {
			got["isolation "+name]++
		}
	}
	for key, count := range want {
		if got[key] != count {
			return fmt.Errorf("plan runs %s %d times, want %d", key, got[key], count)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			return fmt.Errorf("plan runs %s, which the inventory does not hold", key)
		}
	}
	return nil
}

func listPackages(root string) ([]packageInfo, error) {
	absoluteRoot, err := filepath.Abs(root)
	if err != nil {
		return nil, fmt.Errorf("resolve repository root: %w", err)
	}
	goBinary := os.Getenv("GO_BIN")
	if goBinary == "" {
		goBinary = "go"
	}
	command := exec.Command(goBinary, "list", "-json", "./...")
	command.Dir = absoluteRoot
	var stdout bytes.Buffer
	var stderr bytes.Buffer
	command.Stdout = &stdout
	command.Stderr = &stderr
	if err := command.Run(); err != nil {
		return nil, fmt.Errorf("go list failed: %w: %s", err, strings.TrimSpace(stderr.String()))
	}

	decoder := jsontext.NewDecoder(&stdout)
	packages := make([]packageInfo, 0)
	for {
		var pkg packageInfo
		if err := json.UnmarshalDecode(decoder, &pkg); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, fmt.Errorf("decode go list output: %w", err)
		}
		if pkg.Module == nil || pkg.Module.Dir == "" {
			return nil, fmt.Errorf("package %s has no module root", pkg.ImportPath)
		}
		relativePath, err := filepath.Rel(pkg.Module.Dir, pkg.Dir)
		if err != nil {
			return nil, fmt.Errorf("resolve package %s path: %w", pkg.ImportPath, err)
		}
		if relativePath == ".." || strings.HasPrefix(relativePath, ".."+string(filepath.Separator)) {
			return nil, fmt.Errorf("package %s escapes its module", pkg.ImportPath)
		}
		pkg.relativePath = filepath.ToSlash(relativePath)
		packages = append(packages, pkg)
	}
	if len(packages) == 0 {
		return nil, errors.New("go list returned no packages")
	}
	sort.Slice(packages, func(i, j int) bool {
		return packages[i].ImportPath < packages[j].ImportPath
	})
	return packages, nil
}

type raceUnit struct {
	pkg     *packageInfo
	target  string
	seconds float64
}

type raceShard struct {
	sequential float64
	pool       float64
	longest    float64
	seconds    map[string]float64
	targets    map[string][]string
}

// writeRaceShard lists one shard's packages longest first, so the scheduler's
// two-wide pool starts its long suites before the short ones.
func writeRaceShard(output io.Writer, packages []packageInfo, opts options) error {
	shards, err := planRace(packages, opts.shardCount)
	if err != nil {
		return err
	}
	for _, line := range raceShardLines(shards[opts.shard]) {
		if _, err := fmt.Fprintln(output, line); err != nil {
			return fmt.Errorf("write race shard: %w", err)
		}
	}
	return nil
}

func raceShardLines(shard raceShard) []string {
	paths := make([]string, 0, len(shard.seconds))
	for path := range shard.seconds {
		paths = append(paths, path)
	}
	sort.Slice(paths, func(i, j int) bool {
		if shard.seconds[paths[i]] != shard.seconds[paths[j]] {
			return shard.seconds[paths[i]] > shard.seconds[paths[j]]
		}
		return paths[i] < paths[j]
	})
	lines := make([]string, 0, len(paths))
	for _, path := range paths {
		line := path
		if names := shard.targets[path]; len(names) > 0 {
			sort.Strings(names)
			line += "\t^(" + strings.Join(names, "|") + ")$"
		}
		lines = append(lines, line)
	}
	return lines
}

// planRace packs whole packages and the top-level targets of the suites in
// raceTargetSeconds, longest first, each onto the shard whose modelled
// duration grows least (ties go to the lowest shard), keeping each package's
// invocation within its budget where any shard can. Split suites include fuzz
// seeds and runnable examples, which an unfiltered go test would execute too.
// The plan depends only on the source tree and the weights below.
func planRace(packages []packageInfo, shardCount int) ([]raceShard, error) {
	units := make([]raceUnit, 0, len(packages))
	for index := range packages {
		pkg := &packages[index]
		if raceExcluded[pkg.relativePath] {
			continue
		}
		weights, split := raceTargetSeconds[pkg.relativePath]
		if !split {
			units = append(units, raceUnit{pkg: pkg, seconds: raceSeconds(racePackageSeconds, pkg.relativePath)})
			continue
		}
		tests, err := discoverPackageTargets(*pkg, true)
		if err != nil {
			return nil, err
		}
		// Local target timings give proportions; scale them to the package's
		// CI total so split suites and whole packages share one unit. The
		// denominator is every weighted target, present here or not, so targets
		// this tree lacks cannot inflate the ones it has.
		measured := 0.0
		for _, seconds := range weights {
			measured += seconds
		}
		// With no weights left (every target measured at a second or less),
		// the discovered targets keep the one-second fallback.
		scale := 1.0
		if total, ok := racePackageSeconds[pkg.relativePath]; ok && measured > 0 {
			scale = total / measured
		}
		for _, test := range tests {
			units = append(units, raceUnit{pkg: pkg, target: test.name, seconds: raceSeconds(weights, test.name) * scale})
		}
	}
	sort.SliceStable(units, func(i, j int) bool {
		return units[i].seconds > units[j].seconds
	})

	shards := make([]raceShard, shardCount)
	for index := range shards {
		shards[index] = raceShard{seconds: map[string]float64{}, targets: map[string][]string{}}
	}
	for _, unit := range units {
		path := unit.pkg.ImportPath
		best := bestRaceShard(shards, unit)
		shards[best] = shards[best].with(unit)
		shards[best].seconds[path] += unit.seconds
		if unit.target != "" {
			shards[best].targets[path] = append(shards[best].targets[path], unit.target)
		}
	}
	return shards, nil
}

// bestRaceShard prefers shards where the unit's package invocation stays
// within raceInvocationBudgetSeconds, then the least modelled duration.
func bestRaceShard(shards []raceShard, unit raceUnit) int {
	best, bestCost, bestFits := 0, 0.0, false
	for index := range shards {
		fits := shards[index].seconds[unit.pkg.ImportPath]+unit.seconds+raceProcessSetupSeconds <= raceInvocationBudgetSeconds
		cost := shards[index].with(unit).cost()
		if index == 0 || fits && !bestFits || fits == bestFits && cost < bestCost {
			best, bestCost, bestFits = index, cost, fits
		}
	}
	return best
}

// with returns the shard's totals after adding unit. It leaves the shared maps
// alone, so probing a shard never changes it; the caller records a placement.
func (s raceShard) with(unit raceUnit) raceShard {
	seconds := unit.seconds
	// Split targets share one invocation within each package on a shard.
	// Charge startup once per package, including a whole package with no tests.
	if _, exists := s.seconds[unit.pkg.ImportPath]; !exists {
		seconds += raceProcessSetupSeconds
	}
	if raceSequentialSuites[unit.pkg.relativePath] {
		s.sequential += seconds
	} else {
		s.pool += seconds
		setup := raceProcessSetupSeconds
		s.longest = max(s.longest, s.seconds[unit.pkg.ImportPath]+unit.seconds+setup)
	}
	return s
}

// cost models test-race-packages.sh: sequential suites run one after another
// once a two-wide pool of every other entry has finished, and that pool lasts
// at least as long as its longest package.
func (s raceShard) cost() float64 {
	return s.sequential + max(s.pool/2, s.longest)
}

func raceSeconds(weights map[string]float64, name string) float64 {
	if seconds, ok := weights[name]; ok {
		return seconds
	}
	return 1
}

// raceUntimedLimitSeconds bounds the race time one invocation may spend in
// targets or packages the weight tables do not list. The planner charges each
// of those one second, so more unlisted work than this can push a shard past
// its job timeout without any change to the plan (#1746).
const raceUntimedLimitSeconds = 60.0

type goTestEvent struct {
	Time    time.Time
	Action  string
	Package string
	Test    string
	Elapsed float64
}

// raceInvocation is one go test -json stream that test-race-packages.sh tees
// into the race-timings artifact, keyed by the package's module-relative path.
type raceInvocation struct {
	file           string
	pkg            string
	packageSeconds float64
	finished       bool
	targets        map[string]float64
}

func runRaceTimings(kind string, args []string, output io.Writer) error {
	flags := flag.NewFlagSet(kind, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("root", ".", "repository root")
	timings := flags.String("timings", "", "directory holding race-timings invocation files")
	source := flags.String("source", "", "the ci-dev run the timings came from")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *timings == "" {
		return errors.New("usage: analysis-shards " + kind + " --root DIR --timings DIR")
	}
	if kind == "check-race-timings" {
		invocations, err := readRaceInvocations(*root, *timings)
		if err != nil {
			return err
		}
		if err := checkRaceTimings(invocations); err != nil {
			return err
		}
		_, err = fmt.Fprintf(output, "race timings: %d invocations, each within %.0fs of untimed work\n", len(invocations), raceUntimedLimitSeconds)
		return err
	}
	if *source == "" {
		return errors.New("race-weights needs --source naming the ci-dev run, commit and date")
	}
	packages, targets, err := regenerateRaceWeights(*root, *timings)
	if err != nil {
		return err
	}
	path := filepath.Join(*root, "scripts/ci/analysis-shards-go/main.go")
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	rendered, err := renderRaceWeights(current, packages, targets, *source)
	if err != nil {
		return err
	}
	temporary := path + ".race-weights"
	if err := os.WriteFile(temporary, rendered, 0o600); err != nil {
		return err
	}
	// Keep the planner source's own mode across the rename.
	if err := os.Chmod(temporary, info.Mode().Perm()); err != nil {
		return err
	}
	if err := os.Rename(temporary, path); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "race weights: rewrote %s\n", path)
	return err
}

func readRaceInvocations(root, timings string) ([]raceInvocation, error) {
	module, err := modulePath(root)
	if err != nil {
		return nil, err
	}
	var files []string
	err = filepath.WalkDir(timings, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if !entry.IsDir() && strings.HasPrefix(name, "invocation.") && strings.HasSuffix(name, ".json") && !strings.HasSuffix(name, ".wall.json") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("read race timings: %w", err)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no race invocation timings under %s", timings)
	}
	sort.Strings(files)
	invocations := make([]raceInvocation, 0, len(files))
	for _, file := range files {
		invocation, err := parseRaceInvocation(file, module)
		if err != nil {
			return nil, err
		}
		invocations = append(invocations, invocation)
	}
	return invocations, nil
}

func modulePath(root string) (string, error) {
	data, err := os.ReadFile(filepath.Join(root, "go.mod"))
	if err != nil {
		return "", fmt.Errorf("read module path: %w", err)
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		if rest, ok := strings.CutPrefix(strings.TrimSpace(line), "module "); ok {
			return strings.TrimSpace(rest), nil
		}
	}
	return "", errors.New("go.mod has no module line")
}

func parseRaceInvocation(file, module string) (raceInvocation, error) {
	data, err := os.ReadFile(file)
	if err != nil {
		return raceInvocation{}, err
	}
	// A job timeout can cut the stream mid-line, so the unterminated tail is
	// dropped; every complete line must still parse.
	lines := strings.Split(string(data), "\n")
	lines = lines[:len(lines)-1]
	invocation := raceInvocation{file: file, targets: map[string]float64{}}
	started, paused := map[string]time.Time{}, map[string]bool{}
	// A paused target waits for the sequential tests; that wait is not its
	// work, so a cut-off target counts only the time it was running.
	pausedAt, waited := map[string]time.Time{}, map[string]float64{}
	importPath := ""
	var first, last time.Time
	for number, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var event goTestEvent
		if err := json.Unmarshal([]byte(line), &event); err != nil {
			return raceInvocation{}, fmt.Errorf("%s:%d: %w", file, number+1, err)
		}
		if event.Package == "" {
			continue
		}
		if importPath == "" {
			importPath = event.Package
		} else if event.Package != importPath {
			return raceInvocation{}, fmt.Errorf("%s holds %s and %s; each invocation tests one package", file, importPath, event.Package)
		}
		if first.IsZero() || event.Time.Before(first) {
			first = event.Time
		}
		if event.Time.After(last) {
			last = event.Time
		}
		terminal := event.Action == "pass" || event.Action == "fail" || event.Action == "skip"
		switch {
		case event.Test == "":
			if terminal {
				invocation.packageSeconds, invocation.finished = event.Elapsed, true
			}
		case strings.Contains(event.Test, "/"):
		case event.Action == "run":
			started[event.Test] = event.Time
		case event.Action == "pause":
			paused[event.Test] = true
			pausedAt[event.Test] = event.Time
		case event.Action == "cont":
			if at, ok := pausedAt[event.Test]; ok {
				waited[event.Test] += event.Time.Sub(at).Seconds()
				delete(pausedAt, event.Test)
			}
		case terminal:
			invocation.targets[event.Test] = event.Elapsed
			delete(started, event.Test)
		}
	}
	if importPath == "" {
		// An invocation cancelled before go test printed anything did no
		// work; it is unfinished, so race-weights refuses it.
		return invocation, nil
	}
	switch relative, ok := strings.CutPrefix(importPath, module+"/"); {
	case importPath == module:
		invocation.pkg = "."
	case ok:
		invocation.pkg = relative
	default:
		return raceInvocation{}, fmt.Errorf("%s tests %s outside module %s", file, importPath, module)
	}
	// A target or package cut off by the job timeout ran at least until the
	// stream's last event.
	for name, at := range started {
		seconds := last.Sub(at).Seconds() - waited[name]
		if pause, ok := pausedAt[name]; ok {
			seconds -= last.Sub(pause).Seconds()
		}
		invocation.targets[name] = seconds
	}
	if !invocation.finished {
		invocation.packageSeconds = last.Sub(first).Seconds()
	}
	// Paused (parallel) targets keep the tables' four-wide allowance; the
	// quarter is taken before race-weights drops targets of one second or less.
	for name := range paused {
		invocation.targets[name] /= 4
	}
	return invocation, nil
}

func checkRaceTimings(invocations []raceInvocation) error {
	var problems []string
	for _, invocation := range invocations {
		untimed, slow := 0.0, map[string]float64{}
		if weights, split := raceTargetSeconds[invocation.pkg]; split {
			// The planner already weighs an unlisted target at one second, so
			// only the time beyond that is untimed.
			for name, seconds := range invocation.targets {
				if _, ok := weights[name]; !ok && seconds > 1 {
					untimed += seconds - 1
					slow[name] = seconds
				}
			}
		} else if _, ok := racePackageSeconds[invocation.pkg]; !ok && !raceExcluded[invocation.pkg] {
			// The same one-second fallback weighs an unlisted whole package.
			untimed = max(0, invocation.packageSeconds-1)
			slow["the whole package"] = invocation.packageSeconds
		}
		if untimed > raceUntimedLimitSeconds {
			names := slices.SortedFunc(maps.Keys(slow), func(a, b string) int { return cmp.Or(cmp.Compare(slow[b], slow[a]), strings.Compare(a, b)) })
			for index, name := range names {
				names[index] = fmt.Sprintf("%s %.0fs", name, slow[name])
			}
			problems = append(problems, fmt.Sprintf("%s (%s): %.0fs untimed: %s", invocation.pkg, filepath.Base(invocation.file), untimed, strings.Join(names, ", ")))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("race work the planner weighs at one second each exceeds %.0fs per invocation:\n  %s\n"+
		"Regenerate the weights from the race-timings-* artifacts of a run whose race invocations all passed (this check may be red):\n"+
		"  go run ./scripts/ci/analysis-shards-go race-weights --root . --timings DIR --source 'ci-dev run ID on dev SHA (DATE)'",
		raceUntimedLimitSeconds, strings.Join(problems, "\n  "))
}

// regenerateRaceWeights measures a passing run the way the tables describe:
// package elapsed summed across shards, top-level targets of split suites
// above one second, paused targets at a quarter. Unobserved entries keep their
// prior weights. The compiled tables are copied, never changed.
func regenerateRaceWeights(root, timings string) (map[string]float64, map[string]map[string]float64, error) {
	invocations, err := readRaceInvocations(root, timings)
	if err != nil {
		return nil, nil, err
	}
	shardCount, err := workflowRaceShardCount(root)
	if err != nil {
		return nil, nil, err
	}
	observed := map[string]float64{}
	targets := make(map[string]map[string]float64, len(raceTargetSeconds))
	for pkg, weights := range raceTargetSeconds {
		targets[pkg] = make(map[string]float64, len(weights))
		maps.Copy(targets[pkg], weights)
	}
	shards := map[int]bool{}
	ran := map[int]map[raceAssignment]bool{}
	for _, invocation := range invocations {
		index, err := raceShardIndex(timings, invocation.file)
		if err != nil {
			return nil, nil, err
		}
		shards[index] = true
		wall, err := os.ReadFile(strings.TrimSuffix(invocation.file, ".json") + ".wall.json")
		if err != nil {
			return nil, nil, fmt.Errorf("%s has no wall record, so its invocation did not finish: %w", invocation.file, err)
		}
		var record struct {
			raceAssignment
			ExitCode *int
		}
		if err := json.Unmarshal(wall, &record); err != nil {
			return nil, nil, fmt.Errorf("%s wall record: %w", invocation.file, err)
		}
		if record.ExitCode == nil || *record.ExitCode != 0 || !invocation.finished {
			return nil, nil, fmt.Errorf("%s did not pass; take weights from a run whose race shards all passed", invocation.file)
		}
		if ran[index] == nil {
			ran[index] = map[raceAssignment]bool{}
		}
		ran[index][record.raceAssignment] = true
		observed[invocation.pkg] += invocation.packageSeconds
		weights, split := targets[invocation.pkg]
		if !split {
			continue
		}
		for name, seconds := range invocation.targets {
			if seconds > 1 {
				weights[name] = roundWeight(seconds)
			} else {
				delete(weights, name)
			}
		}
	}
	for index := range shardCount {
		if !shards[index] {
			return nil, nil, fmt.Errorf("%s lacks race-timings-%d of %d race shards; download every race shard's timings", timings, index, shardCount)
		}
	}
	if len(shards) != shardCount {
		return nil, nil, fmt.Errorf("%s holds race-timings beyond the %d race shards ci.yml runs", timings, shardCount)
	}
	// A shard cut off mid-run still uploads the invocations that finished, so
	// each shard must show a passing wall record for every invocation it was
	// assigned; a partial sum would underweight the packages it never reached.
	for index := range shardCount {
		dir := filepath.Join(timings, fmt.Sprintf("race-timings-%d", index))
		data, err := os.ReadFile(filepath.Join(dir, "assigned.json"))
		if err != nil {
			return nil, nil, fmt.Errorf("%s has no assigned.json, so its assigned invocations are unknown: %w", dir, err)
		}
		var assigned []raceAssignment
		if err := json.Unmarshal(data, &assigned); err != nil {
			return nil, nil, fmt.Errorf("%s/assigned.json is not a list of assigned invocations: %w", dir, err)
		}
		if len(assigned) == 0 {
			return nil, nil, fmt.Errorf("%s/assigned.json lists no assigned invocations", dir)
		}
		for _, entry := range assigned {
			if !ran[index][entry] {
				return nil, nil, fmt.Errorf("%s did not finish its assigned %s %q; take weights from a run whose race shards ran every assigned invocation", dir, entry.Package, entry.Filter)
			}
		}
	}
	packages := maps.Clone(racePackageSeconds)
	for pkg, seconds := range observed {
		packages[pkg] = roundWeight(seconds)
	}
	return packages, targets, nil
}

// raceAssignment is one line of a race shard: a package and its target filter,
// as test-race-packages.sh lists it in assigned.json and names it in each wall record.
type raceAssignment struct {
	Package string
	Filter  string
}

// workflowRaceShardCount reads the race_count ci.yml's analysis_shards step
// passes to the planner, so weights come from every shard of a run.
func workflowRaceShardCount(root string) (int, error) {
	workflow, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yml"))
	if err != nil {
		return 0, err
	}
	matches := regexp.MustCompile(`(?m)^\s*race_count=(\d+)$`).FindAllSubmatch(workflow, -1)
	if len(matches) != 1 {
		return 0, errors.New("ci.yml must set race_count exactly once")
	}
	count, err := strconv.Atoi(string(matches[0][1]))
	if err != nil || count < 1 {
		return 0, fmt.Errorf("ci.yml race_count %q is not a shard count", matches[0][1])
	}
	return count, nil
}

// raceShardIndex reads N from the race-timings-N artifact directory holding file.
func raceShardIndex(timings, file string) (int, error) {
	dir := filepath.Dir(file)
	digits, ok := strings.CutPrefix(filepath.Base(dir), "race-timings-")
	index, err := strconv.Atoi(digits)
	if !ok || err != nil || index < 0 || filepath.Dir(dir) != filepath.Clean(timings) {
		return 0, fmt.Errorf("%s is not in a race-timings-N directory directly under %s", file, timings)
	}
	return index, nil
}

func roundWeight(seconds float64) float64 {
	return math.Round(seconds*1000) / 1000
}

var (
	racePackageTable = regexp.MustCompile(`(?ms)^var racePackageSeconds = map\[string\]float64\{\n.*?^\}\n`)
	raceTargetTable  = regexp.MustCompile(`(?ms)^var raceTargetSeconds = map\[string\]map\[string\]float64\{\n.*?^\}\n`)
	raceSourceLine   = regexp.MustCompile(`(?m)^const raceWeightsSource = .*$`)
)

// renderRaceWeights replaces the weight tables and their source in the
// planner's own source, which CI builds as a lone file.
func renderRaceWeights(source []byte, packages map[string]float64, targets map[string]map[string]float64, from string) ([]byte, error) {
	var packageTable, targetTable strings.Builder
	packageTable.WriteString("var racePackageSeconds = map[string]float64{\n")
	for _, pkg := range slices.Sorted(maps.Keys(packages)) {
		fmt.Fprintf(&packageTable, "\t%q: %s,\n", pkg, formatWeight(packages[pkg]))
	}
	packageTable.WriteString("}\n")
	targetTable.WriteString("var raceTargetSeconds = map[string]map[string]float64{\n")
	for _, pkg := range slices.Sorted(maps.Keys(targets)) {
		fmt.Fprintf(&targetTable, "\t%q: {\n", pkg)
		for _, name := range slices.Sorted(maps.Keys(targets[pkg])) {
			fmt.Fprintf(&targetTable, "\t\t%q: %s,\n", name, formatWeight(targets[pkg][name]))
		}
		targetTable.WriteString("\t},\n")
	}
	targetTable.WriteString("}\n")
	for _, pattern := range []*regexp.Regexp{racePackageTable, raceTargetTable, raceSourceLine} {
		if count := len(pattern.FindAllIndex(source, -1)); count != 1 {
			return nil, fmt.Errorf("planner source has %d matches for %s, want 1", count, pattern)
		}
	}
	source = racePackageTable.ReplaceAllLiteral(source, []byte(packageTable.String()))
	source = raceTargetTable.ReplaceAllLiteral(source, []byte(targetTable.String()))
	source = raceSourceLine.ReplaceAllLiteral(source, []byte("const raceWeightsSource = "+strconv.Quote(from)))
	return format.Source(source)
}

func formatWeight(seconds float64) string {
	text := strconv.FormatFloat(seconds, 'f', -1, 64)
	if !strings.Contains(text, ".") {
		text += ".0"
	}
	return text
}

func writeFuzzShard(output io.Writer, packages []packageInfo, opts options) error {
	targets, err := discoverFuzzTargets(packages)
	if err != nil {
		return err
	}
	if len(targets) == 0 {
		return errors.New("no Fuzz* target discovered")
	}
	fuzzShard := fuzzShards(targets, opts.shardCount)
	for _, target := range targets {
		if fuzzShard[target.relativeDir] != opts.shard {
			continue
		}
		if _, err := fmt.Fprintf(output, "%s\t%s\n", target.packagePath, target.name); err != nil {
			return fmt.Errorf("write fuzz shard: %w", err)
		}
	}
	return nil
}

func writeIsolationShard(output io.Writer, packages []packageInfo, opts options, includeRaceTargets bool) error {
	tests, err := discoverIsolationTargets(packages, includeRaceTargets)
	if err != nil {
		return err
	}
	if len(tests) == 0 {
		return errors.New("no runnable target discovered in internal/isolation")
	}
	// The race variant adds fuzz seeds and examples the weights never measured,
	// so it keeps its hash assignment.
	var assigned []string
	if includeRaceTargets {
		for _, test := range tests {
			if shardFor("isolation", test.name, opts.shardCount) == opts.shard {
				assigned = append(assigned, test.name)
			}
		}
	} else {
		assigned = planIsolation(tests, opts.shardCount)[opts.shard]
	}
	for _, name := range assigned {
		if _, err := fmt.Fprintln(output, name); err != nil {
			return fmt.Errorf("write isolation shard: %w", err)
		}
	}
	return nil
}

// planIsolation packs the tests longest first, each onto the lightest shard
// (ties go to the lowest shard), then lists each shard's tests by name. The
// plan depends only on the test names and isolationTestSeconds.
func planIsolation(tests []isolationTest, shardCount int) [][]string {
	ordered := slices.Clone(tests)
	sort.SliceStable(ordered, func(i, j int) bool {
		a, b := raceSeconds(isolationTestSeconds, ordered[i].name), raceSeconds(isolationTestSeconds, ordered[j].name)
		if a != b {
			return a > b
		}
		return ordered[i].name < ordered[j].name
	})
	plan := make([][]string, shardCount)
	load := make([]float64, shardCount)
	for _, test := range ordered {
		lightest := 0
		for index := range load {
			if load[index] < load[lightest] {
				lightest = index
			}
		}
		plan[lightest] = append(plan[lightest], test.name)
		load[lightest] += raceSeconds(isolationTestSeconds, test.name)
	}
	for _, names := range plan {
		sort.Strings(names)
	}
	return plan
}

func discoverIsolationTargets(packages []packageInfo, includeRaceTargets bool) ([]isolationTest, error) {
	for index := range packages {
		if packages[index].relativePath == "internal/isolation" {
			return discoverPackageTargets(packages[index], includeRaceTargets)
		}
	}
	return nil, errors.New("internal/isolation package was not found")
}

// discoverPackageTargets lists runnable top-level targets from source, so
// planning never depends on executing the suite it is intended to partition.
func discoverPackageTargets(pkg packageInfo, includeRaceTargets bool) ([]isolationTest, error) {
	tests := make([]isolationTest, 0)
	seen := make(map[string]string)
	files := append(append([]string(nil), pkg.TestGoFiles...), pkg.XTestGoFiles...)
	sort.Strings(files)
	for _, name := range files {
		path := filepath.Join(pkg.Dir, name)
		parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution|parser.ParseComments)
		if err != nil {
			return nil, fmt.Errorf("parse %s: %w", path, err)
		}
		for _, declaration := range parsed.Decls {
			function, ok := declaration.(*ast.FuncDecl)
			if !ok || function.Recv != nil || (!isTestName(function.Name.Name) && !(includeRaceTargets && isFuzzName(function.Name.Name))) {
				continue
			}
			if previous, exists := seen[function.Name.Name]; exists {
				return nil, fmt.Errorf("duplicate test %s in %s and %s", function.Name.Name, previous, path)
			}
			seen[function.Name.Name] = path
			tests = append(tests, isolationTest{name: function.Name.Name})
		}
		if includeRaceTargets {
			for _, example := range doc.Examples(parsed) {
				if example.Output == "" && !example.EmptyOutput {
					continue
				}
				name := "Example" + example.Name
				if previous, exists := seen[name]; exists {
					return nil, fmt.Errorf("duplicate test %s in %s and %s", name, previous, path)
				}
				seen[name] = path
				tests = append(tests, isolationTest{name: name})
			}
		}
	}
	sort.Slice(tests, func(i, j int) bool {
		return tests[i].name < tests[j].name
	})
	return tests, nil
}

func discoverFuzzTargets(packages []packageInfo) ([]fuzzTarget, error) {
	targets := make([]fuzzTarget, 0)
	seen := make(map[string]string)
	for _, pkg := range packages {
		files := append(append([]string(nil), pkg.TestGoFiles...), pkg.XTestGoFiles...)
		sort.Strings(files)
		for _, name := range files {
			path := filepath.Join(pkg.Dir, name)
			parsed, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
			if err != nil {
				return nil, fmt.Errorf("parse %s: %w", path, err)
			}
			for _, declaration := range parsed.Decls {
				function, ok := declaration.(*ast.FuncDecl)
				if !ok || function.Recv != nil || !isFuzzName(function.Name.Name) {
					continue
				}
				key := pkg.ImportPath + "\x00" + function.Name.Name
				if previous, exists := seen[key]; exists {
					return nil, fmt.Errorf("duplicate fuzz target %s in %s and %s", function.Name.Name, previous, path)
				}
				seen[key] = path
				targets = append(targets, fuzzTarget{
					packagePath: pkg.ImportPath,
					name:        function.Name.Name,
					relativeDir: pkg.relativePath,
				})
			}
		}
	}
	sort.Slice(targets, func(i, j int) bool {
		if targets[i].packagePath == targets[j].packagePath {
			return targets[i].name < targets[j].name
		}
		return targets[i].packagePath < targets[j].packagePath
	})
	return targets, nil
}

func isFuzzName(name string) bool {
	return isGoTargetName(name, "Fuzz")
}

func isTestName(name string) bool {
	return name != "TestMain" && isGoTargetName(name, "Test")
}

func isGoTargetName(name, prefix string) bool {
	if !strings.HasPrefix(name, prefix) || len(name) == len(prefix) {
		return false
	}
	first, _ := utf8.DecodeRuneInString(name[len(prefix):])
	return !unicode.IsLower(first)
}

// fuzzShards maps each fuzz package to its shard: by shardFor, then, while a
// shard is empty, the shard holding the most movable packages (ties to the
// lowest index) gives it its last one by path. A package preferredShards pins
// never moves. A count that hashing fills keeps the hash plan; at seven or more
// shards it left one empty, which the isolation shards share. A shard that
// cannot be filled stays empty and is refused.
func fuzzShards(targets []fuzzTarget, shardCount int) map[string]int {
	shard := map[string]int{}
	for _, target := range targets {
		shard[target.relativeDir] = shardFor("fuzz", target.relativeDir, shardCount)
	}
	dirs := slices.Sorted(maps.Keys(shard))
	for {
		held := make([][]string, shardCount)
		movable := make([][]string, shardCount)
		for _, dir := range dirs {
			held[shard[dir]] = append(held[shard[dir]], dir)
			if _, pinned := preferredShards["fuzz"][dir]; !pinned {
				movable[shard[dir]] = append(movable[shard[dir]], dir)
			}
		}
		// A donor keeps at least one package, so it never empties itself.
		donor := -1
		for index := range held {
			if len(held[index]) >= 2 && len(movable[index]) > 0 && (donor < 0 || len(movable[index]) > len(movable[donor])) {
				donor = index
			}
		}
		empty := slices.IndexFunc(held, func(dirs []string) bool { return len(dirs) == 0 })
		if empty < 0 || donor < 0 {
			return shard
		}
		shard[movable[donor][len(movable[donor])-1]] = empty
	}
}

func shardFor(kind, relativePath string, shardCount int) int {
	if preferred, ok := preferredShards[kind][relativePath]; ok {
		return preferred % shardCount
	}
	hash := fnv.New32a()
	_, _ = io.WriteString(hash, relativePath)
	return int(hash.Sum32() % uint32(shardCount))
}

// raceExcluded names the packages the race shards never run. The isolation
// suite has its own shards. internal/lint's tests type-check the repository
// through x/tools go/packages, whose per-package goroutines race inside Go's
// own go/types under Go 1.27 (Named.unpack against isComplete, golang/go#81122,
// open; go 1.26 is race-clean there): the detector fires on the toolchain, not
// on Hikyo code, and the analyzers themselves run on one goroutine. The package
// still runs in test_core. Re-include it once the toolchain go.mod pins carries
// the fix for #81122.
var raceExcluded = map[string]bool{
	"internal/isolation": true,
	"internal/lint":      true,
}

// raceSequentialSuites mirrors test-race-packages.sh, which runs these
// filtered suites one at a time after the concurrent pool.
var raceSequentialSuites = map[string]bool{
	"internal/app":     true,
	"internal/service": true,
}

// raceProcessSetupSeconds is a planning allowance for go test process startup,
// cached compilation and linking outside the package's reported test duration.
// It is deliberately an estimate, not a measured per-target duration. Hosted
// JSON/wall timing artifacts distinguish these costs for future recalibration.
const raceProcessSetupSeconds = 20.0

// raceInvocationBudgetSeconds caps one package's modelled go test invocation on
// a shard at half of test-race-packages.sh's -timeout=20m: hosted runs of one
// unchanged internal/app target list took from 779 s to over 1200 s. A unit
// that fits no shard goes to the cheapest one, as before. More shards help only
// split suites: a whole package nearing the budget (internal/upgradecustody, api,
// 558 s and 601 s with setup) must be split through test-race-packages.sh's split-suite
// allowlist and raceTargetSeconds entries.
const raceInvocationBudgetSeconds = 600.0

// raceWeightsSource names the passing ci-dev run whose race-timings artifacts
// last regenerated racePackageSeconds and raceTargetSeconds. Regenerate both
// with this planner's race-weights command, never by hand; the race shard
// job's check-race-timings step fails when untimed work outgrows
// raceUntimedLimitSeconds, which means the tables are stale again.
const raceWeightsSource = "ci-dev-race run 50689567662 on dev ce69066b3 (2026-12-20)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  365.007,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.802,
	"cmd/bench-scan":                       1.014,
	"cmd/hikyo":                            1.234,
	"cmd/hikyo-receiver-example":           1.167,
	"internal/adapter":                     1.04,
	"internal/adapter/awssm":               2.485,
	"internal/adapter/awssm/awssmtest":     1.042,
	"internal/adapter/cloudflare":          1.043,
	"internal/adapter/encryptedwebhook":    3.895,
	"internal/adapter/forgejo":             1.373,
	"internal/adapter/githubactions":       3.46,
	"internal/adapter/gitlab":              1.316,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.51,
	"internal/admission":                   1.805,
	"internal/app":                         5480.672,
	"internal/audit":                       1.049,
	"internal/auditexport":                 1.323,
	"internal/authz":                       4.548,
	"internal/authz/gen":                   4.318,
	"internal/backupreceipt":               1.601,
	"internal/bench":                       1.049,
	"internal/boundary":                    6.605,
	"internal/bridgerevocation":            5.347,
	"internal/buildcompat":                 1.081,
	"internal/cli":                         28.23,
	"internal/clientauth":                  1.044,
	"internal/clienterr":                   0.0,
	"internal/clienttrust":                 1.366,
	"internal/compose":                     1.406,
	"internal/config":                      6.601,
	"internal/configrollout":               17.865,
	"internal/conformance":                 161.084,
	"internal/console":                     1.015,
	"internal/crypto":                      4.91,
	"internal/crypto/backup":               38.488,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      12.802,
	"internal/definitions":                 1.172,
	"internal/delivery":                    1.013,
	"internal/deliverytarget":              3.254,
	"internal/devupgrade":                  3.803,
	"internal/diagnostics":                 1.011,
	"internal/disclose":                    1.042,
	"internal/domain":                      1.34,
	"internal/dotenv":                      1.063,
	"internal/dynamic":                     1.013,
	"internal/dynamic/postgres":            1.016,
	"internal/encryptedreceiver":           1.05,
	"internal/federationhttp":              1.33,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.705,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.033,
	"internal/importer":                    20.735,
	"internal/jsonwire":                    1.012,
	"internal/jwkssource":                  1.105,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.027,
	"internal/mail":                        1.461,
	"internal/mailtest":                    1.047,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   6.515,
	"internal/modroot":                     1.017,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.016,
	"internal/oauth2rp":                    1.046,
	"internal/oidcfed":                     1.71,
	"internal/oidcrp":                      15.719,
	"internal/oidctest":                    1.131,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.018,
	"internal/operator":                    17.182,
	"internal/operator/api/v1alpha1":       33.874,
	"internal/operator/client":             1.872,
	"internal/pairing":                     1.05,
	"internal/parameters":                  1.047,
	"internal/pathutil":                    1.018,
	"internal/pki":                         6.242,
	"internal/recoverybridge":              1.826,
	"internal/releaseidentity":             1.016,
	"internal/releasetrust":                110.033,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.486,
	"internal/repscan":                     1.665,
	"internal/runtimeconfig":               1.133,
	"internal/samlsp":                      1.879,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.063,
	"internal/scanning/bench":              1.011,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.013,
	"internal/schema":                      1.261,
	"internal/scimproto":                   1.049,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.018,
	"internal/securitydeployment":          18.344,
	"internal/securityfeed":                2.511,
	"internal/securitymaintenance":         4.13,
	"internal/securitystatus":              1.056,
	"internal/selfupdate":                  20.58,
	"internal/server":                      78.451,
	"internal/service":                     763.735,
	"internal/sshca":                       5.812,
	"internal/storagehealth":               1.318,
	"internal/store":                       702.855,
	"internal/store/auditrow":              1.016,
	"internal/store/authn":                 1.027,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               567.034,
	"internal/store/pggen":                 0.0,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    16.818,
	"internal/store/upgrade":               590.237,
	"internal/testutil/fixtureref":         1.183,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.015,
	"internal/tlspolicy":                   6.841,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.073,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 3.966,
	"internal/updater":                     1.076,
	"internal/upgradeassembly":             1.278,
	"internal/upgradebundle":               1.639,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               8.589,
	"internal/upgradecustody":              566.44,
	"internal/upgradegate":                 1998.057,
	"internal/upgradegate/testfixture":     28.684,
	"internal/webauthnrp":                  1.058,
	"internal/webauthntest":                1.018,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   2.087,
	"scripts/acceptance/mcp-fixture":       1.865,
	"scripts/ci":                           1204.397,
	"scripts/ci/analysis-shards-go":        59.963,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/autoretry":                 1.06,
	"scripts/ci/benchmark":                 5.24,
	"scripts/ci/chartdoctor":               3.554,
	"scripts/ci/chartfixture":              1.094,
	"scripts/ci/checksuites":               1.039,
	"scripts/ci/ci-auto-retry":             0.0,
	"scripts/ci/codspeed-budget":           0.001,
	"scripts/ci/codspeed-verify":           1.037,
	"scripts/ci/feedback-reuse-size":       1.013,
	"scripts/ci/host-upgrade-helper":       0.0,
	"scripts/ci/hybridget":                 1.03,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.015,
	"scripts/ci/pr-benchmark-control":      0.0,
	"scripts/ci/pr-gate":                   46.527,
	"scripts/ci/prepare-lint-cache":        1.046,
	"scripts/ci/qualification":             9.002,
	"scripts/ci/queue-report":              2.37,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.121,
	"scripts/ci/run-job-steps":             30.091,
	"scripts/ci/securitycomposerehearsal":  1.097,
	"scripts/ci/source-proof":              3.752,
	"scripts/ci/unattendedfixture":         1.101,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.026,
	"scripts/mcp-production-client":        1.183,
	"scripts/mcp-public-smoke":             1.263,
	"scripts/operator-floor":               2.553,
	"scripts/ops-floor":                    1.029,
	"scripts/release":                      1.255,
	"scripts/release/assemble-upgrade":     202.285,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  8.585,
	"scripts/release/nightly":              1.369,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               17.74,
	"scripts/security/alert-route":         1.792,
	"scripts/security/artifact-harness":    1.715,
	"scripts/security/release-evidence":    1.15,
	"scripts/self-config-inventory":        0.0,
}

// raceTargetSeconds holds hosted top-level target proportions from the same
// artifacts. Observed paused targets retain the existing
// four-wide parallel allowance; subtest events are excluded to avoid counting
// parent and child elapsed twice. Unobserved source targets keep prior weights.
// The planner discovers every target, including fuzz seeds and
// runnable examples, and gives missing weights its one-second fallback, so
// targets measured at one second or less are omitted. Each split suite is
// scaled to racePackageSeconds. Keep internal/lint whole so its repository
// load is not repeated across processes. api, scripts/ci and
// internal/upgradecustody are split because each outgrew the per-invocation
// budget as one process. Updating these estimates changes
// placement only, never the target union or DB scheduling.
var raceTargetSeconds = map[string]map[string]float64{
	"api": {
		"TestApigenUsesOmitzeroNotOmitempty":                                       28.83,
		"TestAuthorizationOperationArtifactEligibilityDerivesFromEmbeddedContract": 2.24,
		"TestCLILoginArtifactAdmission":                                            1.47,
		"TestDeveloperCredentialCeremoniesSupportFullCatalogue":                    8.01,
		"TestFreezeAllowsBothReauthAmendmentsTogether":                             6.52,
		"TestFreezeAllowsOnlyTheAccessReauthAmendment":                             37.26,
		"TestFreezeAllowsOnlyTheDynamicClassAmendment":                             38.39,
		"TestFreezeAllowsOnlyTheMLDSA65Amendment":                                  23.65,
		"TestFreezeAllowsOnlyTheMintReauthAmendment":                               38.72,
		"TestFreezeContractRefusesForbiddenChangesInTheRealSpec":                   38.83,
		"TestFreezeGateIsGreenAgainstAnIdenticalDocument":                          11.65,
		"TestFreezeKnownFalseRefusals":                                             19.47,
		"TestFreezeMemoConcurrentCallers":                                          4.218,
		"TestFreezeMemoLeavesSharedDocumentsUntouched":                             40.39,
		"TestFreezeRejectsPropertyRemovalsRegardlessOfSunset":                      1.28,
		"TestMLDSA65EnumLocations":                                                 2.88,
		"TestMatchRequestFailsLoudOnContractInvariantBreak":                        1.56,
		"TestMatchRequestResolvesTheContractRouteExactlyOnce":                      2.29,
		"TestOperationForDerivesArtifactEligibilityFromEmbeddedContract":           1.66,
		"TestParityRowsTheSPAReachesAreWebUIRows":                                  11.51,
		"TestParityWebUIRowsAreReachedByTheSPA":                                    3.28,
		"TestReauthEnumLocations":                                                  12.74,
		"TestWorkloadRevealHistoryWireSurfaceStaysPinBound":                        2.06,
	},
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           39.52,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 14.36,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        289.45,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      13.02,
		"TestAdminAuthResourceOwnership":                                                  12.46,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       8.448,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  27.81,
		"TestAdminCreateRequiresFreshServerSeed":                                          24.65,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 9.398,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     22.643,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     16.29,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          13.71,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        85.81,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.13,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         24.47,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               26.2,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       24.94,
		"TestBackupRestoreDiagnosticsLevels":                                              54.483,
		"TestBootDeadlineTurnsHealthzUnhealthyOnlyPastTheDeadline":                        24.22,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            23.88,
		"TestBootProbeResponsesSurviveInstallerTransitionBeforeServing":                   23.84,
		"TestBootResourceOwnershipOnFailure":                                              32.0,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               26.12,
		"TestBootWarmsOpenAPIBeforeListening":                                             24.18,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       26.81,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  22.86,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            10.518,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             10.263,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   25.783,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     21.81,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           14.78,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       9.518,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       20.06,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            1.618,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       16.9,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           39.698,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        22.15,
		"TestCompatRolloutAuthorityIsAudited":                                             15.89,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        24.29,
		"TestCoordinatorFollowsTheRouteItSaved":                                           24.48,
		"TestCustodyBackupPolicyAgainstRealVault":                                         4.15,
		"TestDevBootGeneratesAndReusesRootKey":                                            24.9,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  31.32,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       21.28,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   22.53,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 24.13,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              11.238,
		"TestDisposedCandidateRestoresTheRetiredProbeSocket":                              24.04,
		"TestEmailInvitationFailureCountedAcrossActivation":                               20.87,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  10.423,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 45.58,
		"TestEquivalentAddressSpellingReusesTheLiveEndpoint":                              13.79,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  18.03,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   14.763,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   67.98,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              9.753,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                13.75,
		"TestInstallDefaultTLSProfile":                                                    11.555,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   14.058,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      7.99,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            14.365,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            18.705,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         26.28,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             39.068,
		"TestMigrateNeedsNoRootKey":                                                       23.6,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        8.97,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            6.92,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              19.84,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            12.88,
		"TestNativeEnrollmentIsIdempotent":                                                13.788,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          14.16,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          14.678,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 15.94,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 33.628,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               17.548,
		"TestNativeRestoreAbortedRefusesAJournalOfAnotherOperation":                       1.6,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         75.458,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 29.355,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        9.475,
		"TestNativeRollbackResumesFromRollingBack":                                        5.245,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   17.815,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            75.12,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                22.97,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  13.428,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  14.34,
		"TestNextRootPreparationRejectsUnavailableSources":                                61.575,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 26.48,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           24.13,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              14.62,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             11.085,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               24.21,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                18.6,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         23.27,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     4.23,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   18.63,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          24.23,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                23.55,
		"TestOperationalListenerAnswersWhileMigrationIsBlocked":                           22.34,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               13.95,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             28.62,
		"TestOverlappingProbeSocketIsRetiredBeforeTheNarrowerPublicBind":                  18.26,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     24.47,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              24.4,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  24.45,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                17.42,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               24.42,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   25.09,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    24.23,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           10.143,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          25.4,
		"TestPassedFinalGateNeedsEveryCondition":                                          10.058,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  15.52,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              6.448,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  15.25,
		"TestPublicBindFailureReportsAFailedProbeRestore":                                 26.01,
		"TestPublicBindFailureRestoresTheRetiredProbeSocket":                              22.82,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           22.33,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                34.74,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             2.73,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           42.505,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              9.763,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   20.828,
		"TestRefusedBackupExportKeepsDueCheckError":                                       24.64,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          2.37,
		"TestRefusedBackupExportRecordsFailure":                                           20.57,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          25.068,
		"TestReplacementOperationalEndpointServesDuringBoot":                              23.95,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              1.573,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          21.28,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           1.695,
		"TestReusedProbeSocketStaysUnservedAsPublicAndCloseReturns":                       26.25,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             20.738,
		"TestRollbackJournaledResumesFromRollingBack":                                     29.295,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       3.398,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            1.813,
		"TestRollbackReadFailuresAreNotPermission":                                        20.728,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    16.048,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         41.068,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                47.22,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             17.98,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         120.61,
		"TestRotationSweepErrorsCarryTheirStage":                                          22.75,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              23.91,
		"TestRotationWorkerStopsWithItsContext":                                           19.4,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               10.623,
		"TestSchedulerHAThreeNodesOnePostgres":                                            1.72,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           23.99,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    327.2,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        18.373,
		"TestServeCancellationStopsBothListeners":                                         20.16,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             25.7,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      24.04,
		"TestServerDiagnosticsLevelsAndReadiness":                                         25.05,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                4.31,
		"TestSingletonReplacementBootUsesActualHAMode":                                    2.0,
		"TestStaleEndpointServeErrorDoesNotStopHealthyServers":                            24.36,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.1,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                62.368,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  32.748,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      18.878,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   1.198,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     19.545,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              18.685,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   28.885,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          26.075,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     70.938,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   51.97,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  20.745,
		"TestUpgradeDrillDiagnosticsLevels":                                               24.985,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        35.735,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    42.96,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           11.083,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             38.233,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   13.885,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        23.113,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  15.66,
	},
	"internal/service": {
		"TestAckTokenForeignKeyringRejected":                                            12.99,
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                       1.86,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                               25.79,
		"TestAdapterAdoptSharedEnvironmentConsumesSingleDecisionOnce":                   23.19,
		"TestAdapterCeremonyErrorClassification":                                        1.65,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                   24.44,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                         24.17,
		"TestAdapterCreateAtomicallyBootstrapsCredentialAndFirstTarget":                 24.11,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                       20.24,
		"TestAdapterMoveCredentialFailureRequiresAttentionAndCancelReconvergesOldRoute": 24.13,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                         4.17,
		"TestAdapterProviderGateUsesSecurityClock":                                      13.3,
		"TestAdapterTargetConnectionReauthorizesEveryProviderRequest":                   18.41,
		"TestAdapterTargetDestinationMoveScrubsOldRouteBeforePendingRouteActivation":    24.04,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                  1.36,
		"TestAdapterTargetKeepRemoteReleasesAndEnumeratesCustodyWithoutReveal":          19.85,
		"TestAdapterTargetMoveDeadCredentialReleasesOldCustodyThenActivates":            16.99,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":              3.073,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                   2.83,
		"TestBackupRetentionCeilingAndRecovery":                                         6.96,
		"TestBackupRetentionFailuresPersist":                                            6.05,
		"TestBackupRetentionUncertaintyPreservesCandidates":                             9.238,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                              1.758,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":          3.668,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":              1.823,
		"TestDeliveryPollWork": 8.05,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                      2.045,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                 1.84,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                           2.97,
		"TestDiagnosticsReportListenerTLSProfile":                                     1.09,
		"TestEmailInvitationDispatchOutcomes":                                         3.45,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                    21.86,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                          3.57,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                            13.7,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                1.3,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                    1.38,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                   1.01,
		"TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation":                   2.95,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                3.14,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                   3.9,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                            3.86,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                   4.61,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                 4.49,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                  1.863,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                 10.84,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                      11.208,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                   1.81,
		"TestPreparedServiceFixtureWritesStayInTheirCopy":                             1.17,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                    2.1,
		"TestPruneSweepsDeadExportDebris":                                             1.2,
		"TestRecordBackupRefusesChangedCiphertext":                                    1.97,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                        1.11,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                      1.18,
		"TestRootRotationReauthorizesAfterRootSourceRead":                             1.74,
		"TestRoutingPreflightAndCommitChargeOnce":                                     22.89,
		"TestRoutingPreflightHoldsOrgSlotBeforeProviderWork":                          24.33,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                            25.2,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                     3.66,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                       3.985,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                   3.025,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":            1.64,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":       1.248,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":           2.218,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":               2.003,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":     1.588,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                     7.225,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                  1.715,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                    1.765,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":         1.283,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                  1.783,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":               3.763,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":     2.06,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":           1.673,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                            2.478,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":           1.475,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation": 2.17,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                   1.343,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                     1.78,
		"TestSelfConfigOriginRecovery":                                                7.755,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":             1.34,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":          1.063,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                 2.438,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":         2.768,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                   2.745,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                5.675,
		"TestSelfConfigTrimsAStagedMailPassword":                                      1.38,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":            2.353,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                    1.48,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                         1.3,
	},
	"internal/store": {
		"TestAWSSharedKindAdoptionPostgres":                                 3.19,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     6.57,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              1.46,
		"TestAdapterAdoptionProvenancePostgres":                             1.233,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       8.758,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        9.198,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   10.18,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                5.15,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         16.39,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   1.235,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    1.41,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          11.263,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      30.17,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               1.88,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     16.388,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         8.283,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              6.063,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      6.55,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         7.9,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   6.59,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    3.24,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       12.275,
		"TestCanonicalOriginAdoptionPostgres":                               9.893,
		"TestCanonicalOriginAdoptionSQLite":                                 2.708,
		"TestCloudflareTargetsPostgres":                                     1.923,
		"TestCloudflareTargetsSQLite":                                       5.893,
		"TestConcurrentAWSOriginAdoptionPostgres":                           1.878,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        6.905,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       1.408,
		"TestCoordinationPostgres":                                          2.16,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       1.505,
		"TestCoordinationSQLite":                                            18.695,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  5.465,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    1.275,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         1.923,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     2.013,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         2.343,
		"TestGitLabAdoptionScopePostgres":                                   2.938,
		"TestGitLabAdoptionScopeSQLite":                                     6.5,
		"TestKeyRotationInvariantsPostgres":                                 1.568,
		"TestMoveReplacementUnsentReservationsPostgres":                     9.048,
		"TestMoveReplacementUnsentReservationsSQLite":                       10.128,
		"TestOriginMoveEndpointIdentityPostgres":                            1.835,
		"TestPausedAdapterMovesPostgres":                                    23.24,
		"TestPausedAdapterMovesSQLite":                                      22.2,
		"TestPostgresPoolSessionsDropDeadClients":                           1.895,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           1.12,
		"TestPostgresSourceProofBindsAliasAndExpires":                       2.108,
		"TestPostgresSourceProofRefusesRecoveryChange":                      1.918,
		"TestPostgresSourceProofRejectsClonedInstallation":                  1.15,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  3.068,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                2.97,
		"TestPostgresTimestampsAreUTC":                                      2.073,
		"TestPreparedPostgresPoolConcurrentCoordination":                    1.925,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                2.425,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      1.905,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      1.998,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   6.733,
		"TestPreparedPostgresPoolSQLitePolicy":                              1.11,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 14.673,
		"TestReleasedAdoptionRecoveryPostgres":                              10.595,
		"TestReleasedAdoptionRecoverySQLite":                                12.17,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          1.295,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  6.665,
		"TestSQLiteBeginFailuresReleaseOwnership":                           2.525,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        27.33,
		"TestSQLiteSettlementPoolsAndErrors":                                38.04,
		"TestSelfConfigPostgres":                                            5.58,
		"TestSelfConfigSQLite":                                              1.948,
		"TestTeardownMoveRefusalPostgres":                                   13.55,
		"TestTeardownMoveRefusalSQLite":                                     42.75,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         1.62,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           8.483,
		"TestVaultCrossSurfaceAdoptionPostgres":                             3.205,
		"TestVaultCrossSurfaceAdoptionSQLite":                               1.808,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           8.34,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    3.46,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       5.77,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.14,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        5.16,
		"TestCorruptControlStateRefuses":                                      1.38,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           6.58,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  35.34,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        70.38,
		"TestFreshReconciliationOnlyBeforePopulation":                         5.79,
		"TestLegacyGenesisAndMigrationTamper":                                 5.84,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            12.93,
		"TestManagedConfigurationMigrationBothDatabases":                      264.69,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.65,
		"TestPostgresNonTableCatalogDriftRefuses":                             2.7,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.27,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      6.24,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                5.06,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      30.86,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 4.24,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   3.57,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      3.52,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             38.31,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       3.23,
		"TestSnapshotRejectsAppliedHistoryDrift":                              3.57,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           7.19,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       34.6,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        5.84,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       34.74,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       77.17,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     52.6,
		"TestCustodyNeverReplacesExistingKeys":                       7.02,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           5.95,
		"TestCustodyRefusesUnsafePathsAndFiles":                      5.77,
		"TestEncryptedCustodyRoundTripAndClose":                      11.92,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       3.38,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       39.78,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              78.5,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 54.06,
		"TestRootRotationKeepsAHybridBackupIdentity":                 89.74,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     72.56,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  21.25,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  52.033,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          23.5,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 12.395,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     63.76,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           73.31,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         8.88,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          51.8,
		"TestGatePopulatedProcessCrashRoutes":                                              122.74,
		"TestGateProcessCrashRestart":                                                      62.62,
		"TestGateResumesAlongTheRouteItSaved":                                              39.54,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       18.92,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  40.79,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         9.123,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         3.575,
		"TestOperatorRotationJournalCrashResume":                                           28.548,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       16.14,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               15.43,
		"TestPackagedNightlyReleaseUpgrade":                                                56.11,
		"TestPostgresSignedGateCanonicalRendering":                                         10.0,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            51.16,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                86.71,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          15.613,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     36.775,
		"TestResumeRefusesATamperedRouteLength":                                            15.398,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               71.9,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           8.358,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 19.785,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     23.948,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          10.433,
	},
	"scripts/ci": {
		"TestAlertScriptFixtures":                                             2.05,
		"TestAppleNativeRunnerPolicy":                                         16.89,
		"TestAppleSigningPhaseTransferBindsSignedBytes":                       1.26,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":                    4.39,
		"TestCompatibilityUnchangedFixture":                                   6.62,
		"TestCompleteShardWorkflowProvenanceAndMigration":                     23.88,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":                   2.29,
		"TestCoverageInventoryRejectsExecutionReductions":                     22.24,
		"TestDesktopReleaseFixtures":                                          1.92,
		"TestDevActivationAndDiscoveryFixtures":                               2.3,
		"TestDevCloseIssuesScript":                                            1.75,
		"TestDockerBoundedClampsToJobDeadline":                                9.03,
		"TestDockerBoundedLeavesNoDockerBehindWhenItIgnoresTERM":              6.02,
		"TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization":    1.73,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":                 3.08,
		"TestEmulatorReadinessWindowClampsToJobDeadline":                      9.32,
		"TestEmulatorStartFailsFastWhenDockerCLIHangs":                        8.4,
		"TestEmulatorStartFailsFastWhenEndpointNeverAnswers":                  4.31,
		"TestEmulatorStartRemovesOnlyItsOwnLabelledLeftover":                  4.4,
		"TestFeedbackSupplyChainJobsAndMutations":                             1.4,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":                   2.7,
		"TestFlociEmulatorAdditionIsExact":                                    1.63,
		"TestGitOpsFixtureCoverageAdditionIsExact":                            3.28,
		"TestGoAffectedPackagesFixture":                                       2.97,
		"TestGoReuseDiskPreparationWorkflow":                                  1.56,
		"TestGolangciPackageSelectionFixture":                                 1.25,
		"TestInvariantsWorkflowRejectsMutations":                              2.71,
		"TestMailFixtureCoverageAdditionsAreExact":                            7.84,
		"TestMainOnlyConfiguration":                                           1.4,
		"TestModuleOriginFixtures":                                            1.41,
		"TestNightlyDesktopShimCheck":                                         5.18,
		"TestNoBareBashTestRelyingOnErrexit":                                  3.5,
		"TestPinnedToolReuseDrift":                                            1.8,
		"TestPinnedToolReuseNormalizationRequiresExactSteps":                  1.35,
		"TestPnpmReuseWorkflowRejectsRegressions":                             2.17,
		"TestPrePushHookFixture":                                              2.708,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":               3.98,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":                  2.66,
		"TestQueueRetryOnlyRerunsFailedHeadPublishers":                        1.58,
		"TestQueueRetryWaitDoesNotSleepPastItsOwnDeadline":                    1.09,
		"TestQueueRetryWaitKeepsTheReserveForGroupJobs":                       1.37,
		"TestQueueRetryWaitLeavesRoomForTheBudgetReadAfterItsSleep":           1.03,
		"TestQueueRetryWaitNeverRerunsAFailedDevRevokeOrTakesTheRunLevelPath": 2.34,
		"TestQueueRetryWaitRerunsOnlyTrustedRecentFailedRuns":                 1.18,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes":           2.22,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":                    2.26,
		"TestReleaseBinaryRetainsScannerSymbols":                              3.38,
		"TestReleaseFloorBenchImmutableSourceContract":                        1.92,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":                    2.13,
		"TestReuseBudgetModel":                                                37.74,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":                         7.55,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":                     9.57,
		"TestReusePolicyModulePathIsExact":                                    12.13,
		"TestReusePolicyNeverImportsYAMLFromTheCheckout":                      15.03,
		"TestReusePolicyParsesEverySaveStepForm":                              51.09,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                          6.07,
		"TestReusePolicyWriterGuardIsExact":                                   8.91,
		"TestReusePruneDeletesDeadEntriesOnly":                                1.22,
		"TestReusePruneHeadroom":                                              9.25,
		"TestReusePruneReseedsAnEvictedRaceSeed":                              1.15,
		"TestSecurityPatchPlanFixture":                                        4.753,
		"TestSharedGoReuseWorkflowRejectsRegressions":                         2.99,
		"TestSnapshotResourceBoundsPreserveCoverage":                          2.42,
		"TestSourceSecurityGateTrustedBaseMigration":                          1.65,
		"TestStaticInvariantsNeverSelectDatabaseSuites":                       1.45,
		"TestStaticInvariantsSelectTheRegistryAndBoundaryChecks":              1.67,
		"TestSupplyChainClassifierProbesConsumedData":                         11.19,
		"TestSupplyChainClassifierSendsImportedEmbedsToTest":                  9.55,
		"TestSupplyChainDataDirectoriesHaveASample":                           9.21,
		"TestSupplyChainDataHelpersMustNotRunArguments":                       13.43,
		"TestSupplyChainDirExemptionsHoldStructurally":                        97.45,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":                10.53,
		"TestSupplyChainExemptionsHoldStructurally":                           20.3,
		"TestSupplyChainFixtureInputsSelectTheJob":                            15.41,
		"TestSupplyChainGoExecsAreDeclared":                                   8.87,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":                     29.1,
		"TestSupplyChainGuardsFailIndependently":                              38.85,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":              103.16,
		"TestSupplyChainImportedEmbedsAreGuardedNotListed":                    9.08,
		"TestSupplyChainImportedEmbedsFailWhenGoListFails":                    8.65,
		"TestSupplyChainImportedPackagesNameNoScripts":                        19.18,
		"TestSupplyChainInputListCoversEveryInput":                            10.63,
		"TestSupplyChainNamedNotReadIsCurrent":                                10.58,
		"TestSupplyChainParityCallGuardRejectsAnEmptyRegistry":                27.74,
		"TestSupplyChainParityCallGuardRequiresANonEmptyArgument":             8.09,
		"TestSupplyChainPinnedToolsDirectoryIsListed":                         8.45,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":                         138.72,
		"TestSupplyChainRunScanFollowsLoopVariables":                          26.53,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":                  10.54,
		"TestTestCoreSerialTrustedBaseMigration":                              1.1,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":                    6.76,
		"TestVouchSyncFixture":                                                21.94,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":                  1.46,
		"TestWindowsAppTestsAdditionIsExact":                                  1.27,
		"TestWindowsVetAdditionIsExact":                                       2.61,
	},
}

// isolationWeightsSource names the runs whose isolation shard logs last
// regenerated isolationTestSeconds. Regenerate it with this planner's
// isolation-weights command, never by hand: save every isolation shard's job
// log of a green run (gh run view RUN --log --job JOB > DIR/sN.log) and pass
// the directory as --logs; the command refuses logs that miss any test.
// TestIsolationPlanStaysWithinBudget
// fails when new or slower tests push a shard past isolationShardBudgetSeconds.
const isolationWeightsSource = "merge-group runs 50489721084 on main 81ae4e324 and 50466364610 on main 5a43a0d98 (2026-12-19)"

// isolationShardBudgetSeconds is the modelled test time one isolation shard
// may carry: 75% of the roughly 885 s the shard's test binary gets, which is
// the job's 20 minute limit less the 90 s dump margin and the 3 to 4 minutes
// of checkout, PostgreSQL, cache restore and compile before it starts
// (ci.yml, isolation_shard).
const isolationShardBudgetSeconds = 660.0

// isolationTestSeconds holds each top-level isolation test's mean elapsed
// seconds from the -test.v logs of isolationWeightsSource. A test the table
// does not list yet weighs one second.
var isolationTestSeconds = map[string]float64{
	"TestACeremonyIsBoundToItsPurpose":                                        2.745,
	"TestAMachineNeverReauthenticates":                                        2.995,
	"TestAWSAuthenticatedAPIAndCLILifecycle":                                  19.53,
	"TestAWSEmulatorPolicyStripping":                                          0.0,
	"TestAWSPhysicalNamespaceCrossKindConcurrentReservations":                 1.945,
	"TestAWSPhysicalNamespaceCrossProjectAbsentRemote":                        1.57,
	"TestAWSRealConsentObservationGuards":                                     0.7,
	"TestAWSRealConvergenceAssertionVocabulary":                               0.0,
	"TestAWSRealConvergenceAttemptBudget":                                     2.73,
	"TestAWSRealConvergenceRetry":                                             2.66,
	"TestAWSRealConvergenceRetryRefusals":                                     0.0,
	"TestAWSRealConvergenceRetrySeparatesClocks":                              0.0,
	"TestAWSRealCreationIdentityVisibility":                                   1.26,
	"TestAWSRealDeletionObservationBounds":                                    0.6,
	"TestAWSRealDeletionVisibility":                                           3.065,
	"TestAWSRealDiagnosticsFromCreateFailure":                                 0.0,
	"TestAWSRealDiagnosticsRejectUnboundedDetails":                            0.0,
	"TestAWSRealDrainClock":                                                   3.99,
	"TestAWSRealFinishLossDrain":                                              2.45,
	"TestAWSRealFinishLossRefusalGuards":                                      0.0,
	"TestAWSRealFixtureBudgetBound":                                           0.0,
	"TestAWSRealFixtureCreationReservationsAreCumulative":                     0.0,
	"TestAWSRealFixtureDenyClassification":                                    0.01,
	"TestAWSRealFixtureEmulatorScope":                                         0.0,
	"TestAWSRealFixtureEndpointBinding":                                       0.0,
	"TestAWSRealFixtureExactResourceGuard":                                    0.0,
	"TestAWSRealFixturePrincipalBinding":                                      0.0,
	"TestAWSRealFixtureProtectedFiles":                                        0.0,
	"TestAWSRealFixtureScope":                                                 0.0,
	"TestAWSRealFixtureSharedCreationBudget":                                  0.0,
	"TestAWSRealFixtureSingleUseRunClaim":                                     0.0,
	"TestAWSRealFixtureSmokeScope":                                            0.0,
	"TestAWSRealLabeledVersionDelivery":                                       0.01,
	"TestAWSRealMarkerReplayReadRetry":                                        2.685,
	"TestAWSRealMetadataObservationBounds":                                    0.7,
	"TestAWSRealMetadataVisibility":                                           0.11,
	"TestAWSRealOracleReadGuards":                                             0.31,
	"TestAWSRealOracleValueVisibility":                                        0.4,
	"TestAWSRealPartialConflictConsentVisibility":                             6.78,
	"TestAWSRealPartialConflictFlow":                                          2.565,
	"TestAWSRealReplayCannotCreate":                                           0.0,
	"TestAWSRealReplayCustodyImport":                                          0.0,
	"TestAWSRealReplayReceiptGuards":                                          0.0,
	"TestAWSSandboxScriptAcceptsEmulatorEndpoints":                            0.075,
	"TestAWSSandboxScriptProvisionPrintsRecovery":                             0.03,
	"TestAWSSandboxScriptProvisionRefusesExistingAlias":                       0.02,
	"TestAWSSandboxScriptProvisionRefusesMaliciousKeyARN":                     0.135,
	"TestAWSSandboxScriptRefusals":                                            0.195,
	"TestAWSSandboxScriptTeardownRevokesFirstAndStaysInNamespace":             0.06,
	"TestAWSSandboxScriptTeardownSecretSweep":                                 0.035,
	"TestAWSSecretsManagerEmulatorAcceptance":                                 15.04,
	"TestAWSSecretsManagerEmulatorLifecycle":                                  3.76,
	"TestAWSSecretsManagerRealSmoke":                                          0.0,
	"TestAWSSecretsManagerReplayProcess":                                      0.0,
	"TestAWindowExpiringDuringACopyIsNotSpent":                                2.515,
	"TestAccessConcurrentApprovals":                                           2.4,
	"TestAccessEmergencyPolicyCannotBypassGrantorBound":                       2.205,
	"TestAccessEmergencyRejectsDurationOverflow":                              2.375,
	"TestAccessExpiryAcrossNodes":                                             1.875,
	"TestAccessLifecycle":                                                     3.0,
	"TestAccessOperationalCountsUseReadTransaction":                           1.82,
	"TestAccessQueueReusesAuthorityWithinOneRead":                             2.245,
	"TestAccessQueueSelfApprovalAffordance":                                   1.75,
	"TestAccessVoteRefusesSupersededPolicy":                                   4.57,
	"TestAccessWhoCanCLI":                                                     3.69,
	"TestAccessWireQueryTrace":                                                3.725,
	"TestAccessWireUniformity":                                                3.435,
	"TestAccountBackoffIsIndistinguishableFromUnknown":                        2.705,
	"TestAccountProfileSelfService":                                           3.42,
	"TestAccountSecurityCannotSelfAuthorize":                                  3.02,
	"TestAccountSecurityMutationsPreserveTheBrowserArtifact":                  2.91,
	"TestAccountThrottleSpansIdentifiers":                                     3.935,
	"TestAdapterAWSSecretsManagerLifecycle":                                   8.515,
	"TestAdapterAdditionFencesActualOriginAndCredentialChanges":               4.755,
	"TestAdapterAdoptionCommitRechecksTemporaryRevealBothEngines":             2.69,
	"TestAdapterAdoptionConflictCountBindsConsentAndOwningChain":              2.145,
	"TestAdapterAttemptDeadlineRetainsDurableCustodyAndRunsNextTenant":        123.625,
	"TestAdapterClaimedGenerationAbortPreservesChainAndLeaseOwner":            5.1,
	"TestAdapterConfigGeneratedFindingsLatestCompletedGeneration":             2.18,
	"TestAdapterCoreCredentialEraseRefusesForeignScope":                       2.23,
	"TestAdapterCoreGeneratedQueriesBindOwningChain":                          2.41,
	"TestAdapterCredentialChangesRetireWorkWithoutBlockingSyncOrPublish":      10.89,
	"TestAdapterDurableProgressRequiresExactAcknowledgedRevisionAndCustody":   2.58,
	"TestAdapterDurableRetryResumesAcknowledgedPrefixAndNewJobRedelivers":     1.955,
	"TestAdapterEncryptedWebhookProtocolTwoEndToEnd":                          4.275,
	"TestAdapterGeneratedQueriesBindOwningChain":                              1.975,
	"TestAdapterGeneratedSnapshotInsertBindsParentChain":                      2.115,
	"TestAdapterMoveGeneratedQueriesRejectForeignChain":                       2.075,
	"TestAdapterMultiTargetSync":                                              2.935,
	"TestAdapterOriginCustodyAWSAuthorityClasses":                             2.42,
	"TestAdapterOriginCustodyConcurrentAWSRegionalAliases":                    1.755,
	"TestAdapterOriginCustodyContinuesPastFirstCandidatePage":                 2.56,
	"TestAdapterOriginCustodyGuardsReserveAndPrepare":                         2.545,
	"TestAdapterOriginCustodyRechecksLeaseAfterBlockedMetadata":               3.04,
	"TestAdapterPausedTeardownStillScrubsAndErasesCredential":                 4.21,
	"TestAdapterPostgresAdditionRechecksAfterParentLockWait":                  1.455,
	"TestAdapterPostgresAdditionRechecksAuthorityAfterParentLockWait":         3.07,
	"TestAdapterPostgresAdoptionRechecksSessionAfterTargetLock":               1.25,
	"TestAdapterPostgresBlockedRetryHonorsParentShutdown":                     2.18,
	"TestAdapterPostgresPreparationDeadlineRollsBackThenQueuesRetry":          2.175,
	"TestAdapterPostgresReserveAndKeepRemoteRemovalShareTargetFirstFence":     1.465,
	"TestAdapterProductionAuthorityTimeoutRetriesButRevocationTerminates":     32.05,
	"TestAdapterProviderListWaitCannotResurrectKeepRemoteRemovedCustody":      2.48,
	"TestAdapterRateWaitPublishCannotConvergeNewSourceWithOldAcknowledgement": 2.105,
	"TestAdapterReauthTOTPMixedPolicy":                                        2.97,
	"TestAdapterReauthWebAuthnBindsFullEnvironmentSet":                        2.69,
	"TestAdapterReauthWindowExactBinding":                                     2.51,
	"TestAdapterRetireCredentialJobsBindsAdapterAndOwningChain":               2.315,
	"TestAdapterRuntimeDirectGeneratedQueriesBindOwningChain":                 2.185,
	"TestAdapterRuntimeGeneratedActivationScopeAndEnvironmentBridge":          1.755,
	"TestAdapterRuntimeGeneratedCredentialErasePreservesRetainedCustody":      3.525,
	"TestAdapterRuntimeGeneratedFinishJobMarksOnlyScopedMoveTargets":          2.235,
	"TestAdapterRuntimeGeneratedIndeterminateEffectsPreserveLiveCustody":      2.4,
	"TestAdapterRuntimeGeneratedJournalScopeAndLeaseRefusal":                  2.395,
	"TestAdapterSettlementMatchesStoredClaimIdentity":                         10.43,
	"TestAdapterStaleRefuseCannotDeleteNewGenerationReservation":              2.1,
	"TestAdapterTransientPreparationSQLFailureRollsBackAndRetries":            2.385,
	"TestAdapterUpdateTargetRoundTrip":                                        2.425,
	"TestAdapterVaultKVEndToEnd":                                              0.0,
	"TestAdapterWorkerLockCustodyTargetBindsLiveLeaseAndOwningChain":          2.41,
	"TestAllProjectsRules":                                                    2.645,
	"TestAllProjectsRulesBound":                                               4.13,
	"TestAllProjectsRulesBoundCountsNames":                                    2.875,
	"TestAllProjectsRulesBoundWire":                                           4.47,
	"TestAllProjectsRulesConcurrentLastProjectDeletes":                        1.725,
	"TestAllProjectsRulesCreateRacesLastProjectDelete":                        1.385,
	"TestAllProjectsRulesCreateRacesProjectCreate":                            2.24,
	"TestAllProjectsRulesFutureProjectsHoldNames":                             2.385,
	"TestAllProjectsRulesMoveWidening":                                        2.365,
	"TestAllProjectsRulesResolve":                                             2.34,
	"TestAllProjectsRulesWire":                                                3.02,
	"TestApprovalEdges":                                                       3.46,
	"TestApprovalExpiryBatches":                                               3.075,
	"TestApprovalExpiryRejectsExpiredAndReusedOwner":                          2.88,
	"TestApprovalExpirySchedulerTakeover":                                     3.065,
	"TestApprovalFenceSerializesTakeover":                                     2.67,
	"TestApprovalPolicyNames":                                                 2.515,
	"TestApprovalTargetMovementInvalidation":                                  1.83,
	"TestApprovalVoteRetryAcrossNodes":                                        2.505,
	"TestApprovalsLifecycle":                                                  2.515,
	"TestArtifactClassAdmissionWire":                                          3.14,
	"TestAttemptBucketChargeOrder":                                            2.605,
	"TestAttemptBucketsClearOnSuccessAndIgnoreUnknown":                        3.46,
	"TestAuditActorPreparedMutationDisablesReuse":                             0.805,
	"TestAuditActorReturningMutation":                                         2.495,
	"TestAuditActorSQLiteReturningBeforeScan":                                 0.8,
	"TestAuditActorTransactionOwnersAreIndependent":                           4.09,
	"TestAuditActorTransactionReuse":                                          4.91,
	"TestAuditCollectorProductRehearsal":                                      0.0,
	"TestAuditCore":                                                           54.095,
	"TestAuditExemptionsNameOnlyRegisteredEvents":                             0.0,
	"TestAuditExportDoesNotTruncateAboveThePageCap":                           0.895,
	"TestAuditExportReceiptWire":                                              3.655,
	"TestAuditExportSessionRevocationWire":                                    3.085,
	"TestAuditRefusalEmitterWaitsForStagingWriter":                            2.385,
	"TestAuditRetentionConcurrentExportFailsExplicitly":                       2.43,
	"TestAuditRetentionDrainsMultipleBatches":                                 2.67,
	"TestAuditRetentionExpiry":                                                2.445,
	"TestAuditRetentionPolicyFailurePreventsDeletion":                         2.395,
	"TestAuditRetentionReceiptFailureRollsBack":                               2.08,
	"TestAuditRetentionRejectsUnprovedDelete":                                 2.16,
	"TestAuditRetentionSnapshotWaitsForPruneReceiptCommit":                    1.925,
	"TestAuthenticationRefusalWireCompatibility":                              2.545,
	"TestAuthenticationRefusalWireUnconfirmedAccounting":                      2.995,
	"TestAuthorizeNeverReadsOrigins":                                          0.02,
	"TestAuthorizeReadsNarrowedGrants":                                        2.22,
	"TestAutomationPreviewLifecycle":                                          3.54,
	"TestBackupRestoreDrillHybridPostgres":                                    10.95,
	"TestBackupRestoreDrillHybridSQLite":                                      2.79,
	"TestBackupRestoreDrillPostgres":                                          11.205,
	"TestBackupRestoreDrillSQLite":                                            2.275,
	"TestBreakGlassGrant":                                                     2.35,
	"TestBreakGlassGrantHasNoNetworkRoute":                                    0.0,
	"TestBreakGlassHasNoNetworkRoute":                                         0.0,
	"TestBreakGlassResetFactors":                                              3.17,
	"TestBreakGlassRevokeAllSessions":                                         2.595,
	"TestBrowserFederationPreservesTheArtifact":                               3.405,
	"TestBrowserLoginMintsACSRFBoundSession":                                  2.23,
	"TestBulkWritesChargeTheDefaultBudgetBySize":                              2.875,
	"TestCLIAccessReauthHandoff":                                              2.51,
	"TestCLIAdapterReauthHandoff":                                             3.18,
	"TestCLIDisclosureHandoffPasskeyBinding":                                  2.985,
	"TestCLIDisclosureReauthHandoff":                                          2.935,
	"TestCLIHandoffPreservesProviderAssuranceWithLocalFactor":                 4.34,
	"TestCLIHandoffRechecksEnrolledFactor":                                    11.455,
	"TestCLILocalPasswordRequiresEnrolledFactor":                              3.29,
	"TestCLILocalPasswordWithPasskeyUsesBrowser":                              3.0,
	"TestCLILoginApprovalRevocation":                                          3.175,
	"TestCLILoginDevice":                                                      2.99,
	"TestCLILoginDeviceWireAdmission":                                         2.72,
	"TestCLILoginDoesNotDelegateCredentialEstablishment":                      10.145,
	"TestCLILoginExpiryAndConcurrentDevice":                                   3.07,
	"TestCLILoginFailureAudit":                                                2.765,
	"TestCLILoginFederated":                                                   1.89,
	"TestCLILoginLoopback":                                                    2.85,
	"TestCLILoginPasskey":                                                     2.97,
	"TestCLILoginRuntimeRecovery":                                             2.995,
	"TestCLILoginSAML":                                                        3.715,
	"TestCLILoginSuccessAudit":                                                5.575,
	"TestCLIMintReauthHandoff":                                                2.425,
	"TestCLIMintReauthHandoffTwoZeroWindowEnvironments":                       2.515,
	"TestCLISocialProviderAcceptance":                                         2.19,
	"TestCLISystemCARealAuthorizationConsumer":                                1.575,
	"TestCORSRequestsIssueNoAllowlistQueriesAfterSnapshot":                    0.845,
	"TestCacheDeclarationFindingsChecksExternalTestPackages":                  0.0,
	"TestCallbackAdmission":                                                   16.24,
	"TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded":                   2.515,
	"TestCataloguePresenceListAndDefinitions":                                 2.05,
	"TestChromeIdentityOrg":                                                   2.295,
	"TestChromeIdentityProject":                                               2.46,
	"TestChromeIdentityWire":                                                  3.605,
	"TestClaim":                                                               7.88,
	"TestClaimOIDCAssurance":                                                  2.43,
	"TestComposeCLIDeliveryPostgres":                                          1.415,
	"TestComposeCLIDeliverySQLite":                                            1.005,
	"TestComposeCLIReconcile":                                                 0.81,
	"TestComposeCLIReconcilePostgres":                                         1.825,
	"TestComposeCLIRenderAndDoctor":                                           1.025,
	"TestComposeCLISyncApplyPendingRetry":                                     0.945,
	"TestComposeCLISyncBlastRadius":                                           1.04,
	"TestComposeCLISyncRematerializesWipedRuntime":                            1.015,
	"TestComposeOfflineRecoveryPostgres":                                      23.255,
	"TestComposeOfflineRecoverySQLite":                                        82.38,
	"TestConcurrentApprovalVotes":                                             2.085,
	"TestConcurrentCeremoniesSupersede":                                       3.04,
	"TestConfiguredCatalogueLimits":                                           1.925,
	"TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting":               2.175,
	"TestContainmentAndPrivacyBothRequired":                                   3.55,
	"TestContainmentBetweenLoginReadAndWriteMintsNothing":                     3.13,
	"TestContainmentBetweenRecoveryReadAndWriteRefuses":                       2.83,
	"TestContainmentConsumesOutstandingAuthorities":                           3.785,
	"TestContainmentHidesEachAuthoritySource":                                 2.295,
	"TestContainmentHidesThePersonalOwnerFallback":                            3.09,
	"TestContainmentLookupsRefuseWithoutTheGenerationGate":                    3.205,
	"TestContainmentNetworkResetStillRefusesInstanceCapabilityHolder":         2.51,
	"TestContainmentNetworkResetSucceedsForOrgScopedCaller":                   2.91,
	"TestContainmentRacingResetMintsAnEstablishableAuthority":                 3.26,
	"TestContainmentRecoveryLookupServesResetAndEstablishmentOnly":            3.505,
	"TestContainmentRefusesEveryAuthorityAndReleaseNeverRevivesASession":      3.86,
	"TestContainmentReleaseNeverRevivesDelegationsOrSessions":                 3.26,
	"TestContainmentSurvivesRestore":                                          13.045,
	"TestContainmentSweepsAuthoritiesOfARestrictedPrincipal":                  3.03,
	"TestContractFormulasMatchTheOperationRegistry":                           0.0,
	"TestContractSecuredOperationsTakeAnArtifact":                             0.0,
	"TestCopyCommitsEachDestinationSeparately":                                2.04,
	"TestCopyFindingCapRefusesBeforeWriting":                                  2.34,
	"TestCopyRechecksStorageInTheDestinationTransaction":                      2.16,
	"TestCopyRefusesADestinationProtectedAfterItWasChecked":                   2.525,
	"TestCopyRefusesADestinationWhoseProtectionFlippedAfterItWasChecked":      2.32,
	"TestCopyRefusesAPartialKeyGroupBeforeWriting":                            1.7,
	"TestCopyRefusesForEveryDestinationBeforeWriting":                         1.96,
	"TestCopyRunsUnderOneDeadline":                                            2.61,
	"TestCopySourceTakesTheCeremony":                                          3.25,
	"TestCopyStoragePreflightCountsTheParameterContract":                      2.26,
	"TestCopyStoragePreflightJudgesTheNetChange":                              1.84,
	"TestCopyStoragePreflightRunsInCommitOrder":                               3.02,
	"TestCredentialEstablishCLIPolicyRefusal":                                 4.125,
	"TestCredentialEstablishIgnoresInertLocalProof":                           5.615,
	"TestCredentialEstablishInertPasswordCannotAuthorizeTOTP":                 5.355,
	"TestCredentialEstablishPasskeyAndPurposeWalls":                           5.25,
	"TestCredentialEstablishPasswordAndRecovery":                              5.205,
	"TestCredentialEstablishProviderRevocation":                               4.425,
	"TestCredentialEstablishStagedPasskeyExpires":                             5.13,
	"TestCredentialEstablishTOTPAndExpiry":                                    5.94,
	"TestCredentialEstablishTOTPIdentityAndPasskeyFloor":                      4.95,
	"TestCredentialEstablishTOTPSAMLLink":                                     3.015,
	"TestCredentialEstablishWrongIdentityAndLivePrecondition":                 4.535,
	"TestCredentialResetConcurrentDeveloperMint":                              2.57,
	"TestCredentialResetFootprintOrgA":                                        2.585,
	"TestCredentialResetFootprintOrgB":                                        2.575,
	"TestCredentialResetMFAMandatory":                                         2.905,
	"TestCredentialResetNetwork":                                              3.155,
	"TestCredentialResetTerminallyRevokesDeveloperCustody":                    6.57,
	"TestDEKCLICompletesRotation":                                             3.445,
	"TestDefinitions":                                                         3.445,
	"TestDefinitionsApplyAttributionKeepsKeySelectors":                        2.28,
	"TestDefinitionsApplyDeletingEveryEnvironmentWidens":                      2.01,
	"TestDefinitionsApplyEnvironmentChangesWidenTogether":                     1.905,
	"TestDefinitionsApplyEnvironmentDeleteAndRenameNarrows":                   2.05,
	"TestDefinitionsApplyEnvironmentDeleteLiveRows":                           2.34,
	"TestDefinitionsApplyEnvironmentDeleteWidening":                           2.085,
	"TestDefinitionsApplyEnvironmentNameWidening":                             1.75,
	"TestDefinitionsApplyGatesEachMachineOnce":                                2.115,
	"TestDefinitionsApplyIndependentWidenings":                                2.44,
	"TestDefinitionsApplyMoveIntoCreatedEnvironmentWidens":                    2.19,
	"TestDefinitionsApplyMoveIntoDeletedEnvironmentGainsNothing":              2.17,
	"TestDefinitionsApplySeveralMovesRefuseAsAPlan":                           2.32,
	"TestDefinitionsPlanAcceptsAStoredDirectionControl":                       2.37,
	"TestDefinitionsProjectDeletion":                                          2.305,
	"TestDeliveryAcknowledgedKeysAreRecorded":                                 2.28,
	"TestDeliveryAuthorizationMovementInvalidatesCursor":                      2.255,
	"TestDeliveryChangeTokenTracksTheManifest":                                0.725,
	"TestDeliveryConfigOnlyProjection":                                        2.26,
	"TestDeliveryCredentialExpiryIsFiniteOrAbsent":                            2.27,
	"TestDeliveryCursorFalsification":                                         2.46,
	"TestDeliveryCursorRoundTrip":                                             2.235,
	"TestDeliveryDeliversValuesUnderAuthority":                                2.395,
	"TestDeliveryPinnedCurrentBecomingHistoricalInvalidatesCursor":            2.395,
	"TestDeliveryPinnedNonCurrentRequiresRevealHistory":                       2.58,
	"TestDeliveryTargetLifecycle":                                             2.505,
	"TestDeliveryTargetListIsolation":                                         2.08,
	"TestDeliveryTargetQuotaNoticeAcrossEnvironments":                         3.15,
	"TestDeliveryTargetRefusals":                                              2.95,
	"TestDeliveryTargetUniformNotFound":                                       2.6,
	"TestDeliveryUnauthorizedIsIndistinguishable":                             2.2,
	"TestDemoFlow": 5.105,
	"TestDeveloperAccountRestrictionCannotBeReversedByRelease":                    3.13,
	"TestDeveloperConcurrentDisclosureAndRevocation":                              2.965,
	"TestDeveloperConcurrentMintCannotExceedInstanceCap":                          3.185,
	"TestDeveloperCredentialCurrentAuthorityAndExpiry":                            2.805,
	"TestDeveloperCredentialMintRefusalParity":                                    2.34,
	"TestDeveloperCredentialPasskeyMintAndClosedDelivery":                         2.87,
	"TestDeveloperDeliveryReadsTheAuthoritysOrgGrants":                            2.205,
	"TestDeveloperForeignScopeRefusalParity":                                      1.64,
	"TestDeveloperLifetimeCeilingReadRequiresOnlyEnvironmentRead":                 2.26,
	"TestDeveloperLogoutAndExplicitSessionRevocation":                             3.205,
	"TestDeveloperNarrowKeyRuleCannotConsentToFutureKeys":                         2.535,
	"TestDeveloperProtectionIsTerminalAndEnvironmentScoped":                       2.99,
	"TestDeveloperProviderRevocationSurvivesParentLogout":                         2.885,
	"TestDeveloperSCIMAccessLossIsTerminalAndOrgScoped":                           2.48,
	"TestDeveloperUnknownCredentialFloodBoundsDurableRefusals":                    2.13,
	"TestDeveloperWholeEnvironmentRulesAndTerminalAuthorityLoss":                  2.88,
	"TestDeveloperZeroWindowRequiresPasskeyAtOpeningAndMint":                      3.005,
	"TestDisabledRuleListsAndRevokes":                                             2.02,
	"TestDocumentRemoteOriginsRequireLiveDirectoryProof":                          2.14,
	"TestDynamicMintCheckedTTL":                                                   2.215,
	"TestDynamicRenewalAmbiguityAndOptIn":                                         1.855,
	"TestDynamicRenewalCeiling":                                                   2.525,
	"TestDynamicRenewalCheckedTTL":                                                2.215,
	"TestDynamicRenewalClaimFence":                                                2.025,
	"TestDynamicRenewalConcurrentCeilings":                                        2.385,
	"TestDynamicRenewalRealPostgresValidity":                                      2.615,
	"TestDynamicRenewalRetryAndAuthorization":                                     2.285,
	"TestDynamicRuntimeGeneratedFenceAndSubsecondDeadline":                        1.985,
	"TestDynamicTTLCorruptCeilingStillCleansUp":                                   9.65,
	"TestDynamicTTLCorruptQueuedRenewal":                                          2.265,
	"TestDynamicTTLCorruptUnknownRenewalWithoutCredential":                        2.32,
	"TestDynamicTTLLargestAndNormalLifetimes":                                     2.52,
	"TestDynamicTTLOmittedCorruptCeiling":                                         2.505,
	"TestElevationHonoursTheEnvironmentsOwnWindow":                                0.76,
	"TestEmailInvitations":                                                        3.24,
	"TestEmailLoginCanonicalThrottle":                                             3.5,
	"TestEnrolmentGateCredentialInventory":                                        5.655,
	"TestEnvironmentDeleteCertificates":                                           2.035,
	"TestEnvironmentDeleteLiveLease":                                              2.11,
	"TestEnvironmentDeleteOrphanConfigureFence":                                   2.155,
	"TestEnvironmentDeleteRefusalRollsBackCertificatePurge":                       1.715,
	"TestEnvironmentDeleteRefusalTruncates":                                       2.26,
	"TestEnvironmentDeleteReportsEveryBlockingKind":                               2.265,
	"TestEnvironmentDeleteWideningExceptRules":                                    2.27,
	"TestEnvironmentDeleteWideningShapes":                                         2.35,
	"TestEnvironmentDeletionReleasesOnlyScopedGrants":                             2.38,
	"TestEnvironmentNameWideningGatesMachines":                                    2.56,
	"TestEnvironmentNameWideningGatesMachinesOnOneDecision":                       2.365,
	"TestEnvironmentNameWideningGatesMixedDisclosureClasses":                      2.46,
	"TestEnvironmentNameWideningMachineGateNeedsSteppedUpInstanceAuthority":       2.375,
	"TestEnvironmentNameWideningMachinesWithoutSecretPlaintext":                   2.22,
	"TestEnvironmentNameWideningRefusesHistoricalPlaintextOnCreate":               2.49,
	"TestEnvironmentNamesWidenRules":                                              2.605,
	"TestEnvironmentParametersDeliveryAndHistory":                                 2.685,
	"TestEnvironmentRenameConfirmNeedsSteppedUpInstanceAuthority":                 2.1,
	"TestEnvironmentRenameConfirmsManageAccessGain":                               2.24,
	"TestEnvironmentRenameWideningKeepsKeySelectors":                              1.935,
	"TestEveryRouteIsConfinedByOpenAPIOrPinnedAsOperational":                      0.0,
	"TestExportAfterInterruptedExportPostgres":                                    25.56,
	"TestExportAfterInterruptedExportSQLite":                                      4.335,
	"TestExportAuditSeparatesPublicParametersFromSecretDisclosure":                1.9,
	"TestExternalAWSCallTypedErrorsAndPrivacy":                                    0.02,
	"TestFailedLoginWithDeadCookieKeepsDedicatedOwnershipAndNoProse":              1.85,
	"TestFederatedSignup":                                                         3.42,
	"TestFederatedSignupLandings":                                                 2.89,
	"TestFederatedSignupOneQueryPath":                                             1.885,
	"TestFederatedSignupRetryRefundsCharge":                                       2.47,
	"TestFederationAgainstEachIssuerType":                                         5.385,
	"TestFederationBindingImmutability":                                           2.475,
	"TestFederationBindingIsListedWithItsIdentity":                                1.9,
	"TestFederationCABundleCannotChangeMidFlight":                                 1.005,
	"TestFederationCABundleRoundTrip":                                             2.24,
	"TestFederationClaimTypeIsNotFolded":                                          1.0,
	"TestFederationDedicatedRefusalIsNotDuplicated":                               2.145,
	"TestFederationEditUndoneMidFlightIsRefused":                                  2.55,
	"TestFederationIssuerDeleteGuard":                                             2.24,
	"TestFederationIssuerGrammarRefusesNonIssuerURLs":                             0.97,
	"TestFederationIssuerPolicyCannotGoStale":                                     0.905,
	"TestFederationJWKSStalenessBound":                                            2.54,
	"TestFederationKeySourceChangeEndsCachedTrust":                                12.81,
	"TestFederationKeySourceRoundTrip":                                            2.28,
	"TestFederationOutageDoesNotSerializeIssuers":                                 1.155,
	"TestFederationPinsNestedKubernetesUID":                                       0.955,
	"TestFederationRefusesPlaintextJWKS":                                          0.885,
	"TestFederationRefusesPullRequestEvents":                                      2.11,
	"TestFederationRequiresImmutableIdentifiers":                                  1.3,
	"TestFederationRestorePredicate":                                              2.69,
	"TestFederationStaticJWKS":                                                    2.48,
	"TestFederationTokenAgeCannotExpireMidFlight":                                 2.6,
	"TestFederationTokenCaps":                                                     1.075,
	"TestFederationUnknownKIDRefreshIsRateLimited":                                2.115,
	"TestFileSyncCLIPostgres":                                                     6.805,
	"TestFileSyncCLISQLite":                                                       6.07,
	"TestFileTargetLifecycle":                                                     2.485,
	"TestFileTargetListKeepsSelectionsSeparate":                                   2.465,
	"TestFixturePythonEnrolledLoginAgainstCurrentServer":                          2.995,
	"TestForgedIdentifierCannotShareAnotherBucket":                                3.36,
	"TestForgejoRealLifecycle":                                                    0.0,
	"TestFormulaMatrix":                                                           5.585,
	"TestFrozenGeneratedClientAgainstCurrentServer":                               0.0,
	"TestFullRecoveryOrderOnLiveData":                                             2.1,
	"TestGeneratedIntegerWritesPreserveEngineRange":                               2.43,
	"TestGenerationRevocationRetiresApprovedWorkspaceProof":                       1.945,
	"TestGitLabActivationUsesExactConfiguredAndLedgerScope":                       4.66,
	"TestGitLabConfiguredMoveScopeConflicts":                                      3.935,
	"TestGitLabMovesRejectFlagChangesAndPreservePendingState":                     2.035,
	"TestGitLabOriginMoveScopesSurviveResume":                                     2.53,
	"TestGitLabPendingReservationUsesExactDestinationScope":                       4.505,
	"TestGitLabRealLifecycle":                                                     0.0,
	"TestGitLabScopeRepairMoveCanCancelThenExplicitlyResume":                      2.075,
	"TestGitLabTargetMovesScopeClaimsAndResume":                                   2.465,
	"TestGrantAuthority":                                                          2.325,
	"TestGrantDedup":                                                              2.46,
	"TestGrantLifecycleEvents":                                                    2.25,
	"TestGrantPerOrgCap":                                                          2.215,
	"TestGrantRevokeReleasesOneOrigin":                                            2.055,
	"TestGrantTargetFootprint":                                                    2.165,
	"TestGrantsInOrgMatchesTheFullRead":                                           1.925,
	"TestHeldBucketRefusalIsUniformAndDoesNotRenew":                               2.81,
	"TestHistoricalRecoveryAtAllProjectsSchemaReadsAsCurrent":                     1.99,
	"TestHistoricalRecoveryBeforeAllProjectsPostgres":                             1.26,
	"TestHistoricalRecoveryBeforeAllProjectsSQLite":                               0.615,
	"TestHistoricalRecoveryBeforeContainmentPostgres":                             1.875,
	"TestHistoricalRecoveryBeforeContainmentSQLite":                               0.48,
	"TestHistoryPageCostDoesNotGrowWithPageSize":                                  0.77,
	"TestHistoryPagingIsContiguous":                                               2.375,
	"TestHumanRequestAdmissionPrecedesProtectedWork":                              1.695,
	"TestIncidentAbsencePredicatesAuthorizeFirst":                                 2.265,
	"TestIncidentAccountContainBlocksAFootprintMovedToAnotherOrg":                 2.18,
	"TestIncidentAccountContainReadsOnlyItsOwnDelegations":                        2.17,
	"TestIncidentAccountContainRefusesAnotherAccount":                             2.405,
	"TestIncidentAccountContainRefusesForeignAndMissingPrincipalsAlike":           2.18,
	"TestIncidentAccountContainRunsUnderTheTransactionsContext":                   2.85,
	"TestIncidentAccountIncidentLeavesAnotherAuthoritysDelegation":                1.99,
	"TestIncidentAdapterScope":                                                    2.495,
	"TestIncidentAdapterWorkBlockedWithoutInspect":                                1.95,
	"TestIncidentAdapterWorkIsBounded":                                            2.86,
	"TestIncidentAttestOnlyWhatHikyoCannotObserve":                                2.575,
	"TestIncidentAttestRefusesARotationHaltEnumerationCut":                        1.63,
	"TestIncidentAuditTrail":                                                      1.945,
	"TestIncidentAuthorizationRefusals":                                           2.33,
	"TestIncidentBlockedForLimitedResponder":                                      2.07,
	"TestIncidentCLIExercise":                                                     2.67,
	"TestIncidentCapabilityLostAfterItsSourceRead":                                1.88,
	"TestIncidentCapabilityLostBeforeItsSourceRead":                               2.485,
	"TestIncidentCleanCloseNeedsEveryObservableItemConfirmed":                     2.41,
	"TestIncidentCleanCloseRefusedWhenOnlyABlockedItemIsOpen":                     2.665,
	"TestIncidentCloseHandsAHeldPrincipalToTheOtherOpenHolder":                    2.355,
	"TestIncidentCloseRefusesWhileItHoldsAContainedPrincipal":                     2.385,
	"TestIncidentCloseResiduals":                                                  2.37,
	"TestIncidentConcurrentReleasesSpendOneProofOnce":                             3.145,
	"TestIncidentContainAloneEndsTheAccountsSessionsAndDelegations":               2.275,
	"TestIncidentContainBlocksAnInstanceCapabilityAccount":                        1.59,
	"TestIncidentContainBlocksAnOrgResponderOnAMemberOfSeveralOrgs":               2.475,
	"TestIncidentContainRefusesAMemberOutsideTheIncidentOrg":                      2.45,
	"TestIncidentContainedAccountRefusesFederatedClaim":                           2.145,
	"TestIncidentContainedAccountRefusesRecoveryCodeEstablishment":                3.165,
	"TestIncidentContainedAuthorityRotationHaltsAtTheExecutorGate":                2.26,
	"TestIncidentDelegationListing":                                               2.4,
	"TestIncidentDeveloperRevokeEventLandsInItsOwnersTrail":                       2.395,
	"TestIncidentDeveloperRevokeReadsOnlyItsOwnRow":                               2.295,
	"TestIncidentDeveloperRevokeRecordsOneEventPerRow":                            2.22,
	"TestIncidentDeveloperRevokeRefusesAProjectDelegationWithoutManageIdentities": 2.21,
	"TestIncidentDeveloperRevokeRefusesAnotherPlacement":                          2.405,
	"TestIncidentDeveloperRevokeRunsUnderTheTransactionsContext":                  2.25,
	"TestIncidentEnumeratesAccountScope":                                          2.23,
	"TestIncidentEnumeratesFactorsAndRulesAsCensus":                               2.15,
	"TestIncidentEnumeratesOrgAndProjectScope":                                    2.575,
	"TestIncidentEnumerationIsBoundedByTheLookupBudget":                           2.55,
	"TestIncidentFailedScrubAndStoredOrphansStayOpenUntilAttested":                2.61,
	"TestIncidentHandoverDoesNotCarryEvidenceFromAnEarlierEpisode":                2.69,
	"TestIncidentHandoverNeedsAnEstablishmentWhileTheReceiverHolds":               2.81,
	"TestIncidentInstanceAccountIncidentListsAndHaltsRotations":                   5.14,
	"TestIncidentInvitationOwnerBlocksWhenTheOrgGrantIsLost":                      1.76,
	"TestIncidentInvitationOwnerBlocksWhenTheRevokeGrantIsLost":                   1.765,
	"TestIncidentInvitationRevokeNotFoundWhileItStillExists":                      2.505,
	"TestIncidentItemViewsMarkTheHeldContainment":                                 2.45,
	"TestIncidentLeaseAndTargetOwnersSettleAPlacementDeletedAfterThePreflight":    22.34,
	"TestIncidentLeaseAndTargetOwnersSettleAProjectDeletedBeforeThePreflight":     4.325,
	"TestIncidentLeaseOwnerBlocksWhenTheGrantIsLostAtEachStep":                    7.12,
	"TestIncidentLeaseOwnerBlocksWhenTheOrgGrantIsLostAtTheProbe":                 2.365,
	"TestIncidentLedgerRejectsOutsideTheClosedVocabulary":                         2.75,
	"TestIncidentListingsSkipDisabledRotationsAndExpiredDelegations":              2.055,
	"TestIncidentListsAdapterMovesAndScrubs":                                      2.845,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheOrgGrantIsLost":               2.51,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheRevokeGrantIsLost":            2.46,
	"TestIncidentMachineCredentialOwnerConfirmsWhenTheProjectIsDeleted":           1.83,
	"TestIncidentMachineCredentialOwnerSettlesAProjectDeletedBeforeThePreflight":  4.04,
	"TestIncidentMachineCredentialReaderIsBoundToItsProject":                      2.545,
	"TestIncidentNonTerminalLeaseListing":                                         2.505,
	"TestIncidentOfADeletedOrgOpensUnderInstanceAuthorityOnly":                    2.21,
	"TestIncidentOpenAuthorityLostBeforeTheWrite":                                 1.98,
	"TestIncidentOpenIsIdempotent":                                                2.58,
	"TestIncidentOrgClosesWithARestrictedMembersItemsAsResiduals":                 2.3,
	"TestIncidentOrgContainBlocksARestrictedMemberBeyondTheResponder":             4.455,
	"TestIncidentOrgContainConfirmsARestrictedMemberWithoutItsRowLock":            1.28,
	"TestIncidentOrgContainRefusesAnAccountTheIncidentDoesNotSelect":              2.49,
	"TestIncidentOrgContainResumesOnAContainedMember":                             1.6,
	"TestIncidentOrgEnumerationChargesSixLookupsPerMember":                        2.3,
	"TestIncidentOrgHaltsAnAlreadyContainedMembersRotation":                       4.625,
	"TestIncidentOrgHaltsOnlyItsOwnRotationOfAMemberItCannotContain":              5.88,
	"TestIncidentOrgLeavesOtherOrgsContainedMembersRotations":                     2.305,
	"TestIncidentOrgListsAndHaltsSelectedMembersRotations":                        2.57,
	"TestIncidentOrgMemberExistsMatchesTheOrgListingInOneQuery":                   1.955,
	"TestIncidentOrgOpenSkipsAContainedMemberPrivacyRestricted":                   1.99,
	"TestIncidentOrgOpenSkipsAnAlreadyContainedMember":                            2.235,
	"TestIncidentOrgOwnersLeaveARestrictedMemberUntouched":                        4.115,
	"TestIncidentOrgOwnersRefuseAMemberTheIncidentDoesNotSelect":                  7.65,
	"TestIncidentOrgReopenAddsAContainedMembersMissingRotation":                   2.085,
	"TestIncidentOrgReopenAddsNoItemForAMemberItContained":                        2.13,
	"TestIncidentOrgResumeConfirmsARestrictedMembersHaltByAnEarlierIncident":      2.385,
	"TestIncidentOrgResumeConfirmsWorkDoneBeforeAPrivacyRestriction":              4.835,
	"TestIncidentOrgRotationHaltRefusesANonMemberAlreadyHalted":                   6.75,
	"TestIncidentOrgRotationHaltRefusesAnAuthorityTheIncidentDoesNotSelect":       2.11,
	"TestIncidentOrgSessionItemIsInvalid":                                         2.48,
	"TestIncidentOrgTruncationNamesEveryUnreachedMember":                          3.425,
	"TestIncidentOrgTruncationTailNamesOnlyWhatTheListingNames":                   6.805,
	"TestIncidentOrgTruncationTailSkipsAContainedMemberAlreadyListed":             2.19,
	"TestIncidentOrgWithAContainedMembersRotationCloses":                          5.305,
	"TestIncidentOrgsHaveTheirOwnSlot":                                            2.595,
	"TestIncidentOwnerAdapterTargetPause":                                         2.435,
	"TestIncidentOwnerEmailInvitation":                                            2.355,
	"TestIncidentOwnerHaltsRotationsAndReleaseNeverResumes":                       2.09,
	"TestIncidentOwnerLease":                                                      1.96,
	"TestIncidentOwnerLeaseConfirmsOnlyWhenGoneFromTheInstance":                   1.71,
	"TestIncidentOwnerMachineCredential":                                          2.43,
	"TestIncidentOwnerRefusesAnItemOutsideTheIncidentOrg":                         2.665,
	"TestIncidentOwnerRefusesLastManager":                                         2.51,
	"TestIncidentOwnerRefusesSelfContainment":                                     2.545,
	"TestIncidentOwnerSCIMCredential":                                             2.22,
	"TestIncidentOwnerTargetConfirmsOnlyWhenGoneFromTheInstance":                  2.39,
	"TestIncidentOwnersConfirmAnAbsentObjectAtAGoneScope":                         2.33,
	"TestIncidentOwnersContainAccountEndToEnd":                                    2.06,
	"TestIncidentOwnersKeepAnObjectOfAnotherOrgLive":                              2.05,
	"TestIncidentOwnersRefuseAnIncidentClosedUnderThem":                           2.515,
	"TestIncidentOwnersRevokeConfirmsAmongManyLiveDelegations":                    2.695,
	"TestIncidentProjectScopeListsNoRotation":                                     1.995,
	"TestIncidentReadsOnlyTheRowsItAsksAbout":                                     1.985,
	"TestIncidentRefusedCloseDoesNotHandOver":                                     2.63,
	"TestIncidentRefusedCloseRollsBackAPartialHandover":                           2.355,
	"TestIncidentRefusedReleaseRelistsOnlyWhileTheIncidentHoldsTheTarget":         5.55,
	"TestIncidentReleaseAcceptsARealResetEstablishment":                           2.62,
	"TestIncidentReleaseCountsOnlyAnEstablishmentAfterContainment":                2.545,
	"TestIncidentReleaseCutDoesNotCoverAnIdentityLinkedAfterIt":                   2.45,
	"TestIncidentReleaseCutDoesNotStandInForAListedIdentity":                      2.06,
	"TestIncidentReleaseDoesNotNameAnUnreadableOtherIncident":                     2.29,
	"TestIncidentReleaseEvidenceDoesNotSurviveARecontainment":                     2.46,
	"TestIncidentReleaseIgnoresAClockAheadEstablishmentBeforeContainment":         2.655,
	"TestIncidentReleaseIgnoresAnOtherIncidentWhoseContainItemIsNotDone":          2.59,
	"TestIncidentReleaseKeepsContainmentsOrgBound":                                2.36,
	"TestIncidentReleaseNamesAnInstanceScopeHolderOnlyToAnInstanceCaller":         1.87,
	"TestIncidentReleaseNamesTheOtherHolderOnlyToACallerWhoCanReadIt":             2.985,
	"TestIncidentReleaseNeedsAFreshProof":                                         3.055,
	"TestIncidentReleaseNeedsEstablishmentForAPasswordAccount":                    2.49,
	"TestIncidentReleaseOnAClosedIncidentSaysSo":                                  2.535,
	"TestIncidentReleaseOrgIncidentWaitsForIdentityAttestation":                   2.395,
	"TestIncidentReleaseOverHTTPWithAValidProof":                                  3.36,
	"TestIncidentReleaseRefusesANonContainingIncident":                            2.625,
	"TestIncidentReleaseRefusesARealClockAheadEstablishmentBeforeContainment":     2.22,
	"TestIncidentReleaseRefusesAResponderWithNoProofCredentialOverHTTP":           2.43,
	"TestIncidentReleaseRefusesAnAccountWithNothingToReplace":                     2.535,
	"TestIncidentReleaseRefusesAnInstanceCapabilityTarget":                        2.3,
	"TestIncidentReleaseRefusesWhileTheContainmentItemIsOpen":                     1.835,
	"TestIncidentReleaseRequiresEstablishmentOrAttestation":                       2.075,
	"TestIncidentReleaseTruncationIsKeyedPerMember":                               1.89,
	"TestIncidentReleaseUnattestedCutHoldsEvenWhenEveryIdentityIsAttested":        2.365,
	"TestIncidentReleaseWaitsForAnotherOpenIncidentHoldingThePrincipal":           1.665,
	"TestIncidentReopenAfterFootprintGrowth":                                      2.085,
	"TestIncidentReopenAfterFootprintShrink":                                      2.06,
	"TestIncidentResumeAfterCrashBetweenOwnerCommitAndLedgerUpdate":               2.105,
	"TestIncidentResumeAfterProcessCrash":                                         2.415,
	"TestIncidentResumeNeedsAFreshProof":                                          2.46,
	"TestIncidentResumeOverHTTPWithAValidProof":                                   2.795,
	"TestIncidentResumeReadsEveryPageOfOpenItems":                                 3.775,
	"TestIncidentResumeRefusesAChangedOpenSetWithoutSpendingTheProof":             2.575,
	"TestIncidentResumeRefusesAResponderWithNoProofCredential":                    2.035,
	"TestIncidentResumeRefusesAnEmptyDigestBeforeSpendingAnything":                2.535,
	"TestIncidentResumeRunsOnlyOpenItemsAndOnlyConfirmedIsDone":                   2.05,
	"TestIncidentResumeRunsOnlyTheCheckedSnapshot":                                2.855,
	"TestIncidentRotationHaltBlocksARotationInTheSelfConfigOrg":                   2.375,
	"TestIncidentRotationHaltConfirmsADeletedRotation":                            2.22,
	"TestIncidentRotationHaltConfirmsARotationWhoseEnvironmentIsGone":             2.72,
	"TestIncidentRotationHaltConfirmsARotationWhoseOrgIsGone":                     2.19,
	"TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance":                 1.625,
	"TestIncidentRotationHaltNegativeControls":                                    2.625,
	"TestIncidentRotationHaltNeverRewritesAHalt":                                  2.415,
	"TestIncidentRotationHaltRefusesAProjectOrAdapterIncident":                    2.585,
	"TestIncidentRotationHaltRunsUnderTheTransactionsContext":                     2.48,
	"TestIncidentRotationListingIsBoundedByTheLookupBudget":                       39.535,
	"TestIncidentRotationViewGoneAndUnreadable":                                   2.565,
	"TestIncidentSCIMCredentialReaderIsBoundToItsOrg":                             1.76,
	"TestIncidentSCIMOwnerBlocksWhenTheOrgGrantIsLost":                            4.445,
	"TestIncidentSCIMOwnerBlocksWhenTheRevokeGrantIsLost":                         2.44,
	"TestIncidentSCIMOwnerWritesOnlyTheRevocationEvent":                           2.43,
	"TestIncidentSessionOwnerConfirmsOnlyWhenTheReReadDropsTheSession":            2.26,
	"TestIncidentSessionOwnerEndsTheSessionsDelegationsAndRecordsItsEvent":        1.62,
	"TestIncidentSessionOwnerLeavesAnotherPrincipalsSessionLive":                  2.405,
	"TestIncidentSessionOwnerRecordsTheWorkspaceRevocationEvent":                  1.825,
	"TestIncidentSessionRevokeAppliesTheAccountsCurrentFootprint":                 9.335,
	"TestIncidentSessionRevokeRunsUnderTheTransactionsContext":                    2.33,
	"TestIncidentStaleContainItemDoesNotContainAReleasedAccount":                  2.11,
	"TestIncidentTargetCannotAttestItsOwnIncident":                                2.42,
	"TestIncidentTargetOwnerDoesNotConfirmATargetThePauseCannotReach":             1.95,
	"TestIncidentTenantOwnersRefuseAnItemOfAnotherOrg":                            2.26,
	"TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone":                          2.37,
	"TestIncidentTenantOwnersSettleAnOrgDeletedBeforeTheReRead":                   20.08,
	"TestIncidentUnconfirmedOwnerNeverWritesDone":                                 2.2,
	"TestIncidentWireLifecycle":                                                   2.32,
	"TestIncidentWireRefusalsAreUniformAcrossTenants":                             3.48,
	"TestIncidentWireRefusedReopenedAndResidualShapes":                            2.455,
	"TestIncidentWireRefusesOtherArtifactsAndWeakSessions":                        2.575,
	"TestInstallProfileOfANewDatabase":                                            1.525,
	"TestInstanceAuditWire":                                                       3.87,
	"TestInstanceConnectionCredentialEndToEnd":                                    3.29,
	"TestInstanceConnectionCredentialReachesOnlyDirectoryServe":                   0.0,
	"TestInstanceConnectionRevocationBitesImmediately":                            0.865,
	"TestInstanceStepUpClonedPasskeyEndsSteppedUpSession":                         3.03,
	"TestInstanceStepUpFederatedSession":                                          3.595,
	"TestInstanceStepUpNewInstall":                                                2.585,
	"TestInstanceStepUpProtectedProfileUseIsRecorded":                             2.305,
	"TestInstanceStepUpRefusedUseIsNotRecorded":                                   1.995,
	"TestInstanceStepUpRefusesFederatedFactorCreation":                            1.925,
	"TestInstanceStepUpRefusesPublicChannelOverHTTP":                              2.715,
	"TestInstanceStepUpTOTPDerivedSessions":                                       2.64,
	"TestInstanceStepUpWindowAndDerivedSessions":                                  2.99,
	"TestInvalidReauthWindowBinding":                                              2.645,
	"TestInvariant01ClassificationTotality":                                       0.0,
	"TestInvariant02ProbeFixtureAxes":                                             0.0,
	"TestInvariant06OperationRegistryCompleteness":                                0.0,
	"TestInvariant06aFormulaPinning":                                              0.0,
	"TestInvariant11SelfConfigGenericMintingDenied":                               0.0,
	"TestInvariant11SystemProofEnumeration":                                       0.0,
	"TestInvariant12CacheDiscipline":                                              0.85,
	"TestInvariant13AllowlistPinning":                                             0.025,
	"TestInvariantAuditCompleteness":                                              0.04,
	"TestInvariantAuditFKException":                                               0.035,
	"TestInvariantAuditNoAggregates":                                              2.01,
	"TestInvariantAuditRegistryClosure":                                           0.0,
	"TestInviteRefusesDirectionControlInNames":                                    1.86,
	"TestIsolation": 3.19,
	"TestLegacyOriginPublicRetirementPostgres":                               1.43,
	"TestLegacyOriginPublicRetirementSQLite":                                 0.745,
	"TestListMineNeedsNoSecondFactor":                                        2.35,
	"TestListMineProjectsOnlyTheCallersOwnOrgs":                              2.335,
	"TestLocalSignup":                                                        2.735,
	"TestLocalSignupAccountRecoversByEmail":                                  2.74,
	"TestLocalSignupClosedAndFencedRequestsUncharged":                        2.33,
	"TestLocalSignupExpiredRowReplacementAndReaper":                          1.995,
	"TestLocalSignupFailedMailChargesBudget":                                 2.66,
	"TestLocalSignupFreshOrg":                                                2.72,
	"TestLocalSignupFreshOrgCap":                                             2.28,
	"TestLocalSignupInterruptedMailOutcome":                                  2.17,
	"TestLocalSignupRecoversOrphanMailIntent":                                2.255,
	"TestLocalSignupReissueRefusesDeletedPendingRow":                         2.46,
	"TestLocalSignupReleasesAdmissionBeforeSlowSMTP":                         2.145,
	"TestLocalSignupTokenRefusalsAndPolicyDelete":                            2.54,
	"TestLockoutCensus":                                                      2.35,
	"TestLockoutInvariant":                                                   1.89,
	"TestLoginChallengeFinishSerializesGenerationRevocation":                 2.88,
	"TestLoginDoesNotHoldTheWriteLockWhileDeriving":                          1.14,
	"TestLowerEffectiveWindowStranding":                                      2.34,
	"TestMCPCodexNative":                                                     0.0,
	"TestMCPCodexNativeReadOnly":                                             0.0,
	"TestMCPDefinitionsListKeysWithJSONSchema":                               4.82,
	"TestMCPDefinitionsPageMatchesList":                                      3.045,
	"TestMCPDeploymentFixture":                                               0.0,
	"TestMCPEnvironmentPageMatchesList":                                      1.625,
	"TestMCPFixtureRefusesNonScratchDatastores":                              0.0,
	"TestMCPInspectPageMatchesList":                                          2.51,
	"TestMCPPendingPageMatchesList":                                          2.285,
	"TestMCPPendingSecretDraftCarriesNoMaterial":                             2.595,
	"TestMCPRevisionsPageMatchesList":                                        2.39,
	"TestMCPToolsEndToEndCanaryAndDenial":                                    5.85,
	"TestMCPWriteSurfaceEndToEnd":                                            5.775,
	"TestMFAMandatorySetMatchesTheADR":                                       0.0,
	"TestMLDSA65OverHTTP":                                                    2.71,
	"TestMLDSA65ServiceLine":                                                 1.94,
	"TestMachineAccessRules":                                                 2.285,
	"TestMachineAllowlist":                                                   2.05,
	"TestMachineAuthIsUniform":                                               2.005,
	"TestMachineCredentialCap":                                               2.205,
	"TestMachineCredentialEpoch":                                             2.21,
	"TestMachineFormulaSatisfiabilityIncludesConditionalReveal":              0.0,
	"TestMachineGrantWidening":                                               2.405,
	"TestMachineIdentityIsolation":                                           2.25,
	"TestMachineIdentityLifecycle":                                           2.245,
	"TestMachineLifetimeControls":                                            2.25,
	"TestMachineRevealGrantRacingEnvironmentRenameFailsClosed":               7.305,
	"TestMachineRevealOptIn":                                                 2.665,
	"TestMachineRuleCreateRacingEnvironmentRenameFailsClosed":                6.245,
	"TestMachineScopeBounds":                                                 2.28,
	"TestMachineSubtreeConfinement":                                          2.375,
	"TestManagedMigrationAuditLifecycle":                                     2.65,
	"TestManualIncidentContainment":                                          3.53,
	"TestManualIncidentContainmentAllowedIdPCannotRemintAuthority":           2.955,
	"TestManualIncidentContainmentCLI":                                       3.435,
	"TestManualIncidentDynamicCleanupResumes":                                2.85,
	"TestMatrixCoversEveryProofMintingOperation":                             0.0,
	"TestMatrixPlannerRejectsUnfixtured":                                     0.0,
	"TestMaxKnownCredentialEpochCoversEveryEpochColumn":                      0.83,
	"TestMemberAccessRuleAtomicReplacement":                                  2.19,
	"TestMemberAccessRuleAtomicSelfChange":                                   2.05,
	"TestMemberAccessRules":                                                  3.53,
	"TestMemberAccessRulesNavigationPreservesLegacyReadUnion":                2.225,
	"TestMemberAccessRulesPerKeyPublishAndHistory":                           2.235,
	"TestMemberAccessRulesPublishChecksGroupClosure":                         2.17,
	"TestMemberAccessRulesPublishHidesUnmanagedGroupDrafts":                  2.18,
	"TestMemberAccessRulesRestorePreviewHidesUnmanagedGroupDrafts":           2.67,
	"TestMemberInvite":                                                       3.48,
	"TestMembershipListing":                                                  2.395,
	"TestMintDisclosureGate":                                                 2.12,
	"TestNarrowedGrantReadKeepsEveryGate":                                    0.02,
	"TestNarrowedGrantRowReadsMatchTheFullRead":                              2.46,
	"TestNetworkPolicySyntheticProviderCleanup":                              0.0,
	"TestNoBulkAcceptInTheAPISurface":                                        0.0,
	"TestNulUsernameLookupPerEngine":                                         2.55,
	"TestOAuth2ClaimAllowlistRefused":                                        2.01,
	"TestOAuth2EpochFence":                                                   2.01,
	"TestOAuth2Identity":                                                     2.48,
	"TestOAuth2ProviderAdministration":                                       2.425,
	"TestOAuth2ProviderWriteVersion":                                         2.23,
	"TestOIDCBinding":                                                        3.36,
	"TestOIDCBrowserOverloadMetadata":                                        3.235,
	"TestOIDCByteExactSubject":                                               4.03,
	"TestOIDCDisclosureAndCLIHandoff":                                        3.37,
	"TestOIDCIATRejected":                                                    2.425,
	"TestOIDCIssuerImmutable":                                                2.91,
	"TestOIDCLifecycleBanDeveloperCredentials":                               3.135,
	"TestOIDCLifecycleHTTP":                                                  2.785,
	"TestOIDCLifecycleKeepsPasskeyAccountQuiet":                              3.385,
	"TestOIDCLifecycleLastCredential":                                        3.335,
	"TestOIDCLifecycleProviderMatchRevokes":                                  3.115,
	"TestOIDCLifecycleResolution":                                            2.715,
	"TestOIDCLifecycleRotationDoesNotSweep":                                  3.345,
	"TestOIDCLifecycleSecretSealing":                                         3.11,
	"TestOIDCLifecycleSecretSurvivesDEKRotation":                             3.29,
	"TestOIDCLifecycleSweepBoundaries":                                       4.37,
	"TestOIDCLifecycleSweepScope":                                            3.385,
	"TestOIDCLifecycleSystemActor":                                           2.965,
	"TestOIDCLifecycleUniform":                                               3.395,
	"TestOIDCLoginProviderDeleteRace":                                        3.025,
	"TestOIDCLoginProviderRace":                                              3.37,
	"TestOIDCMixup":                                                          2.52,
	"TestOIDCProviderChangeSweeps":                                           3.045,
	"TestOIDCProviderDeleteCascade":                                          3.765,
	"TestOIDCProviderIssuerDepartures":                                       2.965,
	"TestOIDCReauthDowngrade":                                                2.995,
	"TestOIDCReauthEpochInert":                                               2.72,
	"TestOIDCReauthPossession":                                               3.765,
	"TestOIDCReauthProviderRace":                                             2.905,
	"TestOIDCReauthProviderRebind":                                           3.07,
	"TestOIDCReauthRefusals":                                                 3.015,
	"TestOIDCReauthZeroWindow":                                               3.285,
	"TestOIDCUnknownIdentityNeverCreatesAccount":                             3.04,
	"TestOfflineReceiptReplicaRotation":                                      2.21,
	"TestOfflineRecordReconciliation":                                        2.015,
	"TestOnlyEnvironmentSeeDoesNotNavigateUnselectedProject":                 2.265,
	"TestOpsDiagnosticsAuthorityAndEscrowEpoch":                              2.2,
	"TestOpsDiagnosticsPinTierBoundaries":                                    1.89,
	"TestOpsDiagnosticsReencryptCompletion":                                  2.25,
	"TestOpsVolumeDiagnosticsBoundaries":                                     1.96,
	"TestOpsVolumeMeasurementRunsOnlyAfterAuditCommit":                       2.125,
	"TestOrgRenameFormula":                                                   2.205,
	"TestOrgRenameRequiresScopedManageMembers":                               2.19,
	"TestOriginAddKeepsSessionAlive":                                         2.675,
	"TestPKICLIPostgres":                                                     27.145,
	"TestPKICLISQLite":                                                       21.005,
	"TestPKICRLSigningRetainsRestoreMaintenanceExclusion":                    2.39,
	"TestPKICertificateSANRecoveryPreservesCustodyAndFailSafeRevocation":     2.285,
	"TestPKICurrentDeletionFailsClosedWithoutCertificateStorage":             2.295,
	"TestPKIGeneratedQueryScopeAndBindingMembership":                         2.21,
	"TestPKIGeneratedRuntimeMicrosecondDeadlineAndStateCAS":                  2.255,
	"TestPKILifecycle":                                                       2.29,
	"TestPKIMLDSALifecycle":                                                  3.045,
	"TestPKIParentDeletionRetainsCertificateHistory":                         2.585,
	"TestPKIPurgeQueryKeepsLiveCertificates":                                 2.005,
	"TestPKIRenewalPreservesSecondPrecisionBounds":                           2.355,
	"TestPKIRestoreHoldBlocksFreshCRLSigning":                                1.81,
	"TestPKIRetirementRetainsRevocationCoverage":                             2.295,
	"TestPKIRevokedIntermediatePublishedInParentCRL":                         2.295,
	"TestPKIStoredDEKVersionRefusesCorruption":                               1.785,
	"TestPackageScopeNamesSkipsNestedTreesButSweepsIgnoredFiles":             0.0,
	"TestParameterContractPublicationBound":                                  1.715,
	"TestParameterCopyAndCloneUseLiveSource":                                 17.545,
	"TestParameterDeclarationWirePreservesAuthority":                         2.92,
	"TestParameterDraftReportsDeferredValidation":                            1.79,
	"TestParameterOptInPreservesExistingLiterals":                            2.17,
	"TestParameterRenderLimitIgnoresUnrevealedSecretBytes":                   2.575,
	"TestParameterizedExportConsentDoesNotDuplicateConfigDisclosure":         2.675,
	"TestParametersValidateResolvedSchemaAtomically":                         2.565,
	"TestPasswordConfigurationRejectsLockout":                                2.565,
	"TestPasswordReauthEvidenceRejectsReplacedCredential":                    2.645,
	"TestPasswordReplacementRetiresPendingLoginProof":                        3.1,
	"TestPasswordThenAuthenticator":                                          2.63,
	"TestPendingPerProjectCap":                                               2.315,
	"TestPerKeyApprovalGroupDriftDoesNotDiscloseSiblingDraft":                2.41,
	"TestPerKeyApprovalPublish":                                              2.245,
	"TestPerKeyDefinitionAffordances":                                        2.685,
	"TestPerKeyDefinitionMutations":                                          2.55,
	"TestPersonalAccountClonedPasskeyPurges":                                 3.65,
	"TestPersonalAccountFactorHolderKeepsValuesAfterReset":                   2.875,
	"TestPersonalAccountFederatedQualification":                              3.935,
	"TestPersonalAccountFederatedUnlinkNeedsProof":                           3.285,
	"TestPersonalAccountFederatedWindowBoundToOpener":                        3.77,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtConsumption":      3.835,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtMint":             3.35,
	"TestPersonalAccountPasswordOnFederatedAccountPurges":                    3.595,
	"TestPersonalAccountPlantedRecoveryCodeNeverReads":                       3.83,
	"TestPersonalAccountPrivacyEraseDeletesValuesAndNotices":                 2.98,
	"TestPersonalAccountSetPasswordOnFactorlessAccountPurges":                4.02,
	"TestPersonalAccountTOTPRemovalPurges":                                   3.78,
	"TestPersonalAccountUnlinkPurgesUnqualified":                             3.22,
	"TestPersonalOffboardingReport":                                          3.585,
	"TestPersonalOffboardingReportCLIPostgres":                               2.01,
	"TestPersonalOffboardingReportCLISQLite":                                 1.055,
	"TestPersonalOwnerListAndDeleteWhateverTheirGrants":                      3.3,
	"TestPersonalRequiredInDefinitionsRoundTripAndEnvironmentDelete":         3.31,
	"TestPersonalRequiredInDeliversMissing":                                  3.48,
	"TestPersonalRequiredInRulesAndAuthority":                                1.84,
	"TestPersonalValueApplyEnvironmentDeleteAuditsPerOwner":                  3.31,
	"TestPersonalValueApplyKeyDeleteAndRenameCascade":                        3.555,
	"TestPersonalValueCLIAgainstARealServerPostgres":                         2.4,
	"TestPersonalValueCLIAgainstARealServerSQLite":                           1.2,
	"TestPersonalValueCiphertextReadersAreConfined":                          0.285,
	"TestPersonalValueCountsMarksAndEligible":                                3.18,
	"TestPersonalValueExcludedFromSharedSurfaces":                            3.685,
	"TestPersonalValueFactorLossDeletesAndLeavesNotice":                      3.04,
	"TestPersonalValueForbiddenCascade":                                      3.395,
	"TestPersonalValueGateRefusesFederatedWindowAndProtectedEnvironment":     3.315,
	"TestPersonalValueKeyRenameAndDeleteCascade":                             3.475,
	"TestPersonalValueMovedToAnotherOwnerDoesNotOpen":                        3.31,
	"TestPersonalValueNoGrantPresetOrRuleReadsAnother":                       3.855,
	"TestPersonalValueOverlayAndAdministratorBlindness":                      3.9,
	"TestPersonalValueProjectCap":                                            3.68,
	"TestPersonalValueRecoveryCodeConsumptionPurges":                         3.335,
	"TestPersonalValueReencryptAfterDEKRotation":                             3.635,
	"TestPersonalValueRenderCapCountsOnlyPersonalValues":                     3.72,
	"TestPersonalValueRestorePurges":                                         12.905,
	"TestPersonalValueRetentionPausedWhileContained":                         3.335,
	"TestPersonalValueRetentionSweep":                                        3.415,
	"TestPersonalValueSameNameRenameKeepsAndEnvironmentDeleteAudits":         3.105,
	"TestPersonalValueStaysOutOfExport":                                      2.985,
	"TestPersonalValueWarningsNeverRefuseAndPublishIgnoresThem":              3.525,
	"TestPersonalValueWithheldWithoutConsentConfigOnlyOrQualification":       3.51,
	"TestPinReleaseConcurrentGC":                                             2.45,
	"TestPinReleaseRetentionConsequence":                                     2.745,
	"TestPolicyMemberFootprint":                                              4.415,
	"TestPostgresAuditExportCommitOrder":                                     1.58,
	"TestPostgresAuditExportCutoffRegistration":                              1.46,
	"TestPostgresDurabilityBootRefusal":                                      1.045,
	"TestPostgresInstanceAuditExportCommitOrder":                             1.545,
	"TestPreauthenticationCheapRejectsAndBrowserMutation":                    6.015,
	"TestPreauthenticationDeadArtifacts":                                     2.275,
	"TestPreauthenticationDeadSiblingArtifacts":                              2.255,
	"TestPreauthenticationDedicatedTransports":                               2.34,
	"TestPreauthenticationFederationKeepsItsDedicatedAdmission":              2.365,
	"TestPreauthenticationLegitimateTrafficIsChargedOnce":                    2.03,
	"TestPreauthenticationRealBearerResolution":                              3.31,
	"TestPreauthenticationRefusalsAreBoundedAndSecretFree":                   2.205,
	"TestPreauthenticationSharedNodesAndFailure":                             2.63,
	"TestPreauthenticationTrustedProxyAndDocument":                           2.38,
	"TestPrivacyConcurrentLastManagers":                                      2.345,
	"TestPrivacyExportDiscardsRetriedIdentitySnapshot":                       2.3,
	"TestPrivacyLocalAuthorityCallSites":                                     0.38,
	"TestPrivacyManagerDeletedBetweenReadAndLock":                            1.28,
	"TestPrivacyManagerRestrictedBetweenReadAndLock":                         1.225,
	"TestPrivacySubjectLifecycle":                                            3.03,
	"TestProbeKeyringRegistrationEvictsOnCleanup":                            0.0,
	"TestProbeKeyringRegistrationRejectsIncompleteState":                     0.0,
	"TestProfileChecksOnlyTheNamesAnEditChanges":                             2.97,
	"TestProjectCapacityAdmission":                                           2.225,
	"TestProjectCapacityConcurrentUpdates":                                   2.12,
	"TestProjectCapacityDefinitionsRecheck":                                  2.495,
	"TestProjectCapacityPolicy":                                              1.745,
	"TestProjectCheckBindsRulesFromOneEnvironmentRead":                       2.46,
	"TestProjectCryptoPreflightDoesNotMintPhantomKeys":                       2.685,
	"TestProjectDeleteDynamicProviders":                                      2.48,
	"TestProjectListingDoesNotReadSiblings":                                  2.485,
	"TestProjectRevisionsAggregatesLatestPerEnvironment":                     2.52,
	"TestProjectStorageHealthGroupsPayloadBytes":                             2.3,
	"TestProjectStorageHighWater":                                            2.37,
	"TestProtectedApprovalBypass":                                            2.635,
	"TestProtectedDeclareRequiresExactKeyCeremony":                           3.23,
	"TestProtectedDestinationRefusesAConfirmationFlag":                       3.07,
	"TestProtectedEnvironment":                                               2.265,
	"TestProtectedEnvironmentCapsTheWindowAtZero":                            2.825,
	"TestProtectedImportRequiresExactWrittenKeyCeremony":                     3.045,
	"TestProtectionGenerationCountsFlips":                                    2.27,
	"TestPruningKeepsDisabledRules":                                          1.955,
	"TestReauthConsumeInvalidationFailsClosed":                               2.65,
	"TestReauthConsumeSingleDecision":                                        2.805,
	"TestReauthConsumeSlidingHardCap":                                        3.235,
	"TestReauthGatedOperationsRefuseWithoutProof":                            4.43,
	"TestReauthSlideUsesEffectiveWindow":                                     2.245,
	"TestReauthTOTPRefusesSupersededEpochSeed":                               2.955,
	"TestReauthTOTPZeroWindow":                                               2.645,
	"TestReauthWebAuthnOpenClampsHardCap":                                    2.505,
	"TestRecordedPrincipalHoldsResolvesKey":                                  2.44,
	"TestRecoveryAcceptsEmailIdentifier":                                     2.865,
	"TestRecoveryCodeRegenerationTOTPReplay":                                 2.395,
	"TestRecoveryCompleteFlow":                                               3.095,
	"TestRecoveryEmailCanonicalThrottle":                                     2.25,
	"TestRecoveryLastCodePasswordless":                                       3.26,
	"TestReencryptGeneratedIntegerInputsRefuseNarrowing":                     2.235,
	"TestReencryptInstanceMovesCredentials":                                  2.89,
	"TestReencryptInstanceRejectsMalformedRemoteHeader":                      3.83,
	"TestReencryptInstanceRetireRefusesRemoteStraggler":                      2.01,
	"TestReencryptInstanceRetrySafe":                                         4.76,
	"TestReencryptMultiChunkRetrySafe":                                       4.175,
	"TestReencryptProjectMovesValueToActiveVersion":                          2.35,
	"TestReencryptProjectRetrySafe":                                          5.07,
	"TestReencryptRetireRefusesStraggler":                                    2.055,
	"TestReencryptRetireRefusesVersionRace":                                  1.76,
	"TestReencryptSweepReportsRetiringScopes":                                2.505,
	"TestRegistrationPolicy":                                                 1.865,
	"TestRegistrationPolicyReauth":                                           2.935,
	"TestReleaseKeepsTheClockOfAPrivacyRestrictedOwner":                      3.565,
	"TestReleasePrincipalContainmentBindsTheContainingIncident":              2.45,
	"TestReleaseRestartsRetentionWindowWithoutAnIntermediateSweep":           2.59,
	"TestRemoteCoalescingIsScoped":                                           2.465,
	"TestRemoteCorruptSnapshotFailsLoud":                                     2.12,
	"TestRemoteCountCapSQLite":                                               0.835,
	"TestRemoteLifecycle":                                                    2.145,
	"TestRemotePairingAutomaticIdentityAuthorization":                        1.965,
	"TestRemotePairingCodeIsSingleUse":                                       2.43,
	"TestRemotePairingConcurrentRedeemMintsOnce":                             2.56,
	"TestRemotePairingDualChainListener":                                     4.08,
	"TestRemotePairingInvitationAuthorityAndLifecycle":                       2.1,
	"TestRemotePairingLegacyConnectionWorksAndDegrades":                      4.515,
	"TestRemotePairingPreparationRefusesChosenSecrets":                       2.55,
	"TestRemotePairingPruneClearsDeadKeys":                                   2.46,
	"TestRemotePairingRedeemExpiringBehindLockSpendsNothing":                 2.205,
	"TestRemotePairingRedemptionRefusesRelayAndDowngrade":                    3.06,
	"TestRemotePairingReplayAdmissionIsolatesPeers":                          0.96,
	"TestRemotePairingRequesterCodePairsOneRemote":                           4.42,
	"TestRemotePairingRequesterExpiryDuringNetwork":                          6.205,
	"TestRemotePairingRestoreEpochExceedsArchivedPairingStamps":              2.005,
	"TestRemotePairingRestoreEpochSupportsHistoricalAbsentTables":            2.01,
	"TestRemotePairingRevocationClearsSealedKey":                             1.98,
	"TestRemotePairingSealedStateSurvivesInstanceReencryption":               2.04,
	"TestRemotePairingSupportedRestoreRetiresOldInvitation":                  12.16,
	"TestRemotePairingTwoInstancesAndProofBoundDirectory":                    4.315,
	"TestRequestRefusalAttributesProxyClientAcrossTransports":                2.83,
	"TestRequestRefusalBlockedDatastoreHonorsDeadline":                       2.285,
	"TestRequestRefusalCanonicalAdmissionSignal":                             2.27,
	"TestRequestRefusalCapturesNoCredentialOrRequestDataAnywhere":            2.645,
	"TestRequestRefusalCommitProxyPreservesTLSRequirement":                   0.005,
	"TestRequestRefusalConcurrentFloodIsBoundedAndNeverLocksOut":             2.84,
	"TestRequestRefusalConnectionAndWorkspaceWire":                           2.18,
	"TestRequestRefusalDeveloperRevokedKeepsDedicatedOwner":                  2.95,
	"TestRequestRefusalFailedDedicatedCommitDoesNotSuppressFallback":         2.305,
	"TestRequestRefusalFailedSealRetainsPendingAndSinkFailurePreservesWire":  1.955,
	"TestRequestRefusalLostPostgresCommitReceiptRetainsEvidence":             1.46,
	"TestRequestRefusalMCPArtifactStatesAreSignalledUniformly":               4.72,
	"TestRequestRefusalPostgresAbortsIdleTransactionServerSide":              2.63,
	"TestRequestRefusalPostgresAbortsLockedAttemptServerSide":                2.43,
	"TestRequestRefusalRevokedReplayIsRetainedAndCorrelated":                 2.175,
	"TestRequestRefusalSessionBudgetSignal":                                  2.26,
	"TestRequestRefusalSharedNodesCountEveryCommittedUpdate":                 2.57,
	"TestRequestRefusalSnapshotWaitsForPostgresSettlement":                   1.35,
	"TestRequestRefusalSupportedInstanceConsumers":                           2.085,
	"TestRequestRefusalSurvivesCancelledRequestContext":                      2.425,
	"TestRequestRefusalUnavailableDatabaseKeepsEarlyRefusal":                 2.405,
	"TestRequestRefusalWorkerRecoversQuietPendingWindow":                     2.46,
	"TestRestoreAfterRootRotationPostgres":                                   45.775,
	"TestRestoreAfterRootRotationSQLite":                                     4.09,
	"TestRestoreDistrustsArchiveEpochStampsPostgres":                         7.97,
	"TestRestoreDistrustsArchiveEpochStampsSQLite":                           1.24,
	"TestRestoreDrillVerbHybridPostgres":                                     7.79,
	"TestRestoreDrillVerbHybridSQLite":                                       1.42,
	"TestRestoreDrillVerbPostgres":                                           6.375,
	"TestRestoreDrillVerbSQLite":                                             1.61,
	"TestRestoreEpochSupportsAbsentPendingProofTables":                       2.24,
	"TestRestoreOutrunsInvitationEpochPostgres":                              8.88,
	"TestRestoreOutrunsInvitationEpochSQLite":                                1.43,
	"TestRestorePinAndProtectedPublishTakeCeremonies":                        2.83,
	"TestRestoreReconcileDoesNotLiftContainment":                             8.615,
	"TestRestoreRefusesImplausibleEpochStamps":                               0.7,
	"TestRestoreRetiresApprovedWorkspaceProof":                               12.62,
	"TestRestoreStatusReadsContainmentInOneStatement":                        12.71,
	"TestRestoredPasswordEstablishmentAuditsFirstCurrentCredential":          5.895,
	"TestRetentionCLIStartupSweepPostgres":                                   24.035,
	"TestRetentionCLIStartupSweepSQLite":                                     20.715,
	"TestRetentionDoctorFixtureKeepsOtherRefusalsBlocking":                   0.0,
	"TestRetentionFailedSweepAudit":                                          2.7,
	"TestRetentionFailedSweepCountsObservedCandidates":                       2.45,
	"TestRetentionGCC6":                                                      2.26,
	"TestRetentionGCReclaimsParameterContractBytes":                          2.58,
	"TestRetentionPinSubsecondBoundary":                                      2.26,
	"TestRetentionRankingReference":                                          2.17,
	"TestRetentionRankingScaling":                                            44.425,
	"TestRevealNeedsACeremony":                                               2.595,
	"TestRevocationIsImmediate":                                              2.23,
	"TestRevokeKillsSession":                                                 2.695,
	"TestRollbackToX25519KeepsHybridArchivesRestorablePostgres":              19.7,
	"TestRollbackToX25519KeepsHybridArchivesRestorableSQLite":                2.71,
	"TestRootRotationFinalizeRefusedWhenCustodyDoesNotOpen":                  4.125,
	"TestRootRotationInterruptedCommitHealsOnNextRotation":                   12.8,
	"TestRootRotationPromotesCustodyOnlyAfterKeyringFinalize":                8.015,
	"TestRootRotationReSealsCustodyAtEveryPhase":                             10.195,
	"TestRootRotationRefusedPrepareKeepsStagedCustody":                       6.745,
	"TestRootRotationRefusesPrepareWhenCustodyCannotBeStaged":                2.33,
	"TestRootRotationWithoutCustodySeam":                                     1.53,
	"TestRosterReadsActorAuthorityOnce":                                      1.54,
	"TestRotationAbandonAuditsOnlyChangedRows":                               2.51,
	"TestRotationAbandonDelaysTheCandidateReconcileByAProviderDeadline":      2.04,
	"TestRotationAbandonIsHumanOnly":                                         2.055,
	"TestRotationAbandonKeepsTheRestoreRefusal":                              2.165,
	"TestRotationAbandonOfAPublishedRunWaitsAFullDelayAfterTheCommit":        2.67,
	"TestRotationAbandonPublishedRunWithoutSupersededSettlesDone":            2.225,
	"TestRotationAbandonWritesRunOutcomeForDoneRun":                          2.405,
	"TestRotationAmbiguousExtendStaysPossiblyUntil":                          3.32,
	"TestRotationAssertionReadErrorDoesNotBlockAnExpiredRole":                3.0,
	"TestRotationAuthorityDraftRefusedAtStage":                               2.335,
	"TestRotationAuthorityDraftRefusedBeforeMint":                            3.01,
	"TestRotationAuthorityRestoreDraftRefused":                               2.11,
	"TestRotationCascadePauses":                                              2.82,
	"TestRotationCompleteRestoreHoldsRotations":                              2.3,
	"TestRotationConcurrentCreate":                                           1.755,
	"TestRotationConcurrentStartsRespectTheOrgLeaseCap":                      2.24,
	"TestRotationConfigurationLifecycle":                                     2.06,
	"TestRotationCreateRefusals":                                             1.83,
	"TestRotationCreateRefusesAuthorityDraft":                                2.21,
	"TestRotationCredentialExpiry":                                           2.475,
	"TestRotationCredentialExpiryMatchesEitherKeyRole":                       2.015,
	"TestRotationCredentialExpiryOverLongHistory":                            2.255,
	"TestRotationDefaultListKeepsDeletedRotationsThatOweADrop":               2.33,
	"TestRotationDeferredRotationYieldsToTheNextDue":                         2.325,
	"TestRotationDeferredThenStartedIsNotOverdue":                            2.085,
	"TestRotationDefinitionsApplyEnvironmentDelete":                          2.33,
	"TestRotationDeleteClearsRestoreHold":                                    3.565,
	"TestRotationDeleteRefusedWhileRestoreHeld":                              3.49,
	"TestRotationDisabledRowNeverKeepsAHold":                                 2.17,
	"TestRotationEnvironmentDelete":                                          2.285,
	"TestRotationEnvironmentDeleteBlockedByRuns":                             1.775,
	"TestRotationEnvironmentDeleteNamesEveryBlockingRotation":                2.255,
	"TestRotationErrorCodeIsAFixedWordInSummaryAndRunsList":                  2.16,
	"TestRotationExecutorAbandonPastPublish":                                 2.675,
	"TestRotationExecutorAuditAttribution":                                   2.27,
	"TestRotationExecutorAuthorityLoss":                                      2.42,
	"TestRotationExecutorAuthorityLossBeforePublish":                         1.945,
	"TestRotationExecutorCrashBeforePublish":                                 7.07,
	"TestRotationExecutorCrashDuringRevoke":                                  4.085,
	"TestRotationExecutorDelayedCommit":                                      6.085,
	"TestRotationExecutorDeliveryPath":                                       2.415,
	"TestRotationExecutorHappyPath":                                          2.65,
	"TestRotationExecutorOrphanedCandidate":                                  5.125,
	"TestRotationExecutorPause":                                              2.205,
	"TestRotationExecutorPauseBeforePublish":                                 1.935,
	"TestRotationExecutorProviderDeleteGuard":                                2.325,
	"TestRotationExecutorQuarantineExits":                                    4.81,
	"TestRotationExecutorRealPostgres":                                       0.0,
	"TestRotationExecutorRestoreHazard":                                      2.435,
	"TestRotationExecutorRetriesExhaustedFirstCycle":                         2.83,
	"TestRotationExecutorRunsAKeyNarrowedAuthority":                          2.155,
	"TestRotationExecutorSlackWindowAndExtend":                               3.215,
	"TestRotationExecutorSupersededAcrossRotations":                          2.405,
	"TestRotationExecutorUnconfirmedDropBlocksEnvironmentDelete":             2.265,
	"TestRotationExpiringGaugeBounds":                                        3.345,
	"TestRotationExtendAfterWindowParks":                                     1.83,
	"TestRotationExtendHeldAndAuthorityRefusedStaysDueAfterRelease":          2.285,
	"TestRotationExtendHoldLandingAfterTheHoldReadStaysDueAfterRelease":      1.835,
	"TestRotationExtendIntentCoversAPublishAfterTheSupersessionCheck":        3.04,
	"TestRotationExtendIntentIsDurableBeforeTheProviderOpens":                2.755,
	"TestRotationExtendIsGated":                                              2.84,
	"TestRotationExtendRacingARestoreHoldIsRetriedAfterRelease":              2.915,
	"TestRotationExtendSkippedBySupersessionClosesItsIntent":                 2.625,
	"TestRotationExtendStopsForAHaltWhileTheProviderOpens":                   9.365,
	"TestRotationFailedCycleLeavesDeliveredValuesAndRecordsNoCandidate":      2.055,
	"TestRotationGaugesCountWhatNeedsAnOperator":                             2.32,
	"TestRotationGroupedKeyHaltsAtTheGate":                                   2.195,
	"TestRotationGroupedKeyRefusedAtCreate":                                  2.37,
	"TestRotationGroupedKeyRefusedAtResume":                                  2.16,
	"TestRotationHaltAuditSkippedWhenPauseWon":                               2.315,
	"TestRotationHaltReasonIsAFixedWord":                                     2.29,
	"TestRotationHaltedSlot":                                                 2.205,
	"TestRotationHaltsWhenItsAuthorityIsContained":                           2.61,
	"TestRotationHealthReadIsBoundedAndSeparate":                             1.85,
	"TestRotationHeldPublishedRunIsWokenBeforeItsCredentialExpires":          3.53,
	"TestRotationHeldRevokeExtendsDeliveredCredentialThenHalts":              3.485,
	"TestRotationHeldRotationDoesNotReconcileCandidates":                     1.63,
	"TestRotationHeldRotationDoesNotRecoverInFlightRuns":                     5.075,
	"TestRotationHoldAfterTheClaimStopsRecovery":                             4.415,
	"TestRotationHoldAfterTheClaimStopsTheOrphanDrop":                        2.285,
	"TestRotationHoldAfterTheClaimStopsTheReconciler":                        5.615,
	"TestRotationHoldDuringAClaimedRunLeavesTheRotationAlone":                4.77,
	"TestRotationHoldDuringARunSkipsTheRollbackDrop":                         2.465,
	"TestRotationHoldDuringThePublishTransactionRollsItBack":                 1.415,
	"TestRotationIncidentHaltDuringExtendAuditsPossiblyUntil":                3.295,
	"TestRotationIncidentHaltDuringThePublishTransactionRollsItBack":         1.62,
	"TestRotationInfraFaultCounterIsSeparateFromAttempts":                    1.94,
	"TestRotationKeyClaimsAcrossRoles":                                       2.26,
	"TestRotationKeyNarrowedCreator":                                         2.33,
	"TestRotationKeyNarrowedTransitionsNeedEnvironmentRead":                  2.415,
	"TestRotationLastRunsQueryIsBounded":                                     3.095,
	"TestRotationListPaging":                                                 2.4,
	"TestRotationLocalPrincipalHumanOnly":                                    2.19,
	"TestRotationMutationResponsesCarryTheSummary":                           2.055,
	"TestRotationOperationsAdmitHumanSessionOnly":                            0.0,
	"TestRotationOtherPrincipalDraftDoesNotBreakRotation":                    2.25,
	"TestRotationOverdueSurvivesDeferral":                                    2.195,
	"TestRotationOverlapClampDoesNotShortenTheDelay":                         2.42,
	"TestRotationOverlapDeadlineCountsWorkAfterTheLockRefresh":               2.41,
	"TestRotationOverlapDeadlineFollowsPublicationTime":                      2.285,
	"TestRotationOverlapDeadlineIsCommitTimePlusDelayAfterLateWork":          2.33,
	"TestRotationOwedDropCountsStayInsideTheirChain":                         1.975,
	"TestRotationPauseAllowedWhileRestoreHeld":                               2.155,
	"TestRotationPerOrgClaimCap":                                             2.02,
	"TestRotationProviderDeleteGuardCountsSupersededRole":                    2.365,
	"TestRotationProviderDeleteGuardIgnoresUnpublishedFailedRun":             2.365,
	"TestRotationProviderLifecyclePausesRotations":                           2.68,
	"TestRotationPublishBudgetRechecksAfterTheProjectLock":                   2.52,
	"TestRotationPublishBudgetRechecksAtCommit":                              2.47,
	"TestRotationPublishOnlyPrincipal":                                       1.77,
	"TestRotationPublishRollbackRecordsHeld":                                 4.465,
	"TestRotationPublishedRecoveryStillRunsTheExtendStepFirst":               2.675,
	"TestRotationPublishedRecoveryWaitsAFullDelayAfterTheCommit":             2.555,
	"TestRotationReaderRefusalIsIndistinguishable":                           2.51,
	"TestRotationRecoveredOverlapIsVisitedAtTheExtendMargin":                 2.48,
	"TestRotationRecoveryRecordsPaused":                                      2.08,
	"TestRotationRefusesAttendedEnvironments":                                2.46,
	"TestRotationRefusesMachine":                                             2.195,
	"TestRotationReleaseHoldCallers":                                         2.61,
	"TestRotationReleaseHoldPreflight":                                       2.38,
	"TestRotationReleaseHoldRefusesNonSessions":                              2.28,
	"TestRotationReleaseHoldRoute":                                           1.755,
	"TestRotationReleaseHoldUsesTheGate":                                     2.185,
	"TestRotationReleaseLeavesARefusedRunAlone":                              2.555,
	"TestRotationRequiresCeremony":                                           2.3,
	"TestRotationRestoreAfterOwnsObjectsRefusalIsDetectedOnRetry":            2.475,
	"TestRotationRestoreAssertionHoldsOnRevisionRestore":                     2.39,
	"TestRotationRestoreAssertionPassesAbsentValue":                          2.91,
	"TestRotationRestoreAssertionPassesLaterRunsVersions":                    2.745,
	"TestRotationRestoreHold":                                                2.56,
	"TestRotationRestoreHoldClearsQueuedRunNow":                              2.545,
	"TestRotationRestoreHoldFallbackPausesWithoutTheColumn":                  2.04,
	"TestRotationRestoreRefusalClearsOnQuarantineOnceTheAssertionHoldsAgain": 2.7,
	"TestRotationRestoreRefusalClearsOnceTheAssertionHoldsAgain":             2.945,
	"TestRotationRestoreRefusalSurvivesExtendOutage":                         2.65,
	"TestRotationRestoreRefusalSurvivesProviderOutageOnRetry":                2.21,
	"TestRotationResumeAfterAuthorityLossKeepsCredentialValid":               2.6,
	"TestRotationResumeAfterExhaustionKeepsCredentialValid":                  3.59,
	"TestRotationResumeAuthorityLost":                                        2.045,
	"TestRotationResumeByAnotherOperatorRefusedWhileTheAuthorityIsContained": 4.64,
	"TestRotationResumeKeyMissing":                                           2.01,
	"TestRotationResumeNarrowedAuthority":                                    2.23,
	"TestRotationResumeRefusesAuthorityDraft":                                2.395,
	"TestRotationRevokedCredentialSettlesByExpiry":                           2.08,
	"TestRotationRevokedCredentialSettlesCandidateByExpiry":                  2.245,
	"TestRotationRuleOnlyMemberTransitions":                                  2.635,
	"TestRotationRunConstraints":                                             2.225,
	"TestRotationRunNowGateFailureHalts":                                     2.365,
	"TestRotationRunNowManualRun":                                            2.075,
	"TestRotationRunNowRefusals":                                             2.605,
	"TestRotationRunNowRefusedUnlessActive":                                  1.74,
	"TestRotationRunNowRequestClearedByDeleteAndSystemPause":                 2.22,
	"TestRotationRunNowSkipOverlapReportsConsumers":                          1.7,
	"TestRotationRunValidUntil":                                              2.165,
	"TestRotationRunValidUntilAfterRecreate":                                 2.475,
	"TestRotationRunsListing":                                                2.43,
	"TestRotationStartRunRechecksTheOrgLeaseCap":                             2.43,
	"TestRotationStartRunReselectsAfterRunNow":                               2.265,
	"TestRotationStopDuringExtendReportsPossiblyUntil":                       5.1,
	"TestRotationSummaryCountsOwedDropsAndLastRun":                           2.33,
	"TestRotationSupersededDeadNeedsTheSkewMargin":                           2.505,
	"TestRotationSupersededRoleDroppedOnMintingProvider":                     2.53,
	"TestRotationSupersededRoleRevokedThroughTombstonedProvider":             2.595,
	"TestRotationTakeoverWaitsAProviderDeadlinePastTheLease":                 2.22,
	"TestRotationTenantIsolation":                                            2.37,
	"TestRotationTransitionLookupNeedsNoRead":                                2.02,
	"TestRotationTransitionsAreKeyAware":                                     2.31,
	"TestRuleCensusIsConfinedToItsProject":                                   2.365,
	"TestRuleCreateBoundCountsDerivedNames":                                  2.065,
	"TestRuleCreateReadsOneProjectsEnvironmentsBeforeAuthorization":          2.485,
	"TestRuleCreateRefusalDoesNotProbeEnvironmentIDs":                        2.62,
	"TestRuleDelegation":                                                     2.645,
	"TestRuleDelegationAllEnvironmentsIgnoresEnvironmentGrants":              2.42,
	"TestRuleDelegationMissingKeyCapturesDenial":                             2.59,
	"TestRuleDelegationRefusalWorkHidesProjectExistence":                     2.485,
	"TestRuleDelegationRootFolderException":                                  1.64,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokePostgres":                  2.405,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokeSQLite":                    1.65,
	"TestRuleEnvNamesMigrationPostgres":                                      2.69,
	"TestRuleEnvNamesMigrationSQLite":                                        1.78,
	"TestRuleEnvNamesMigrationShapeProjectList":                              0.0,
	"TestRuleHiddenExceptionsOnlyFromManageableRules":                        2.595,
	"TestRuleListReadsEnvironmentsOnlyForShownNames":                         2.525,
	"TestRuleManagementRefusalQueryWork":                                     1.94,
	"TestRuleResolve":                                                        2.35,
	"TestRuleResolveAnswers":                                                 2.895,
	"TestRuleResolveIsolation":                                               2.27,
	"TestRuleResolveMatchesNamesAcrossProjects":                              5.075,
	"TestRuleResolveReadsOneProjectsEnvironments":                            2.365,
	"TestRuleWire":                                                          2.5,
	"TestRuleWireWideningNamesKeySelector":                                  2.79,
	"TestRulesManageableReadsOnlyTheAskedProject":                           2.635,
	"TestRulesManageableSharesCallerAndKeyMetadata":                         2.185,
	"TestRunHumanSessionDeliversThroughTheServerPostgres":                   1.985,
	"TestRunHumanSessionDeliversThroughTheServerSQLite":                     0.68,
	"TestSAMLArtifactsAreSingleUseAndDurable":                               0.625,
	"TestSAMLLoginReplay":                                                   4.13,
	"TestSAMLNameIDPolicyCannotJustifyCredentialRemoval":                    6.645,
	"TestSAMLProviderRecreation":                                            4.77,
	"TestSAMLSPKeyLifecycle":                                                4.175,
	"TestSCIMAdminMutationsMarkSerializedPhase":                             2.2,
	"TestSCIMAttentionStatePairs":                                           2.575,
	"TestSCIMAuditBlindsPredictableIdentity":                                2.21,
	"TestSCIMBindingLifecycle":                                              2.195,
	"TestSCIMBindingUniquenessRace":                                         2.3,
	"TestSCIMCaseVariantAttributesPersistOnce":                              2.465,
	"TestSCIMCaseVariantImmutableExtensionLeafPersistsOnce":                 2.195,
	"TestSCIMConcurrentDuplicateCreate":                                     2.35,
	"TestSCIMCreateIsOneQueryPath":                                          2.22,
	"TestSCIMCredentialIsRejectedOnNonSCIMOperations":                       2.1,
	"TestSCIMCredentialLifecycle":                                           1.75,
	"TestSCIMCriteriaMatrixIsComplete":                                      0.2,
	"TestSCIMDeactivatesAUserWithAStoredDirectionControl":                   1.915,
	"TestSCIMDeclaredExtensionsAreTheClosedTruth":                           2.055,
	"TestSCIMDiscoveryIsAnnotatedNotSilent":                                 2.365,
	"TestSCIMEligibilityIsRegistryDriven":                                   0.0,
	"TestSCIMEmailNeverLinks":                                               2.1,
	"TestSCIMEntraSequence":                                                 1.63,
	"TestSCIMGeneratedConnectionRetirementPreservesLiveOwners":              2.005,
	"TestSCIMGroupDisplayNameIsNotUnique":                                   2.15,
	"TestSCIMGroupMembershipCeilingIsAtomicAndLegacyReadsFailClosed":        2.345,
	"TestSCIMLockoutAcrossEveryReleasePathPostgres":                         8.495,
	"TestSCIMLockoutAcrossEveryReleasePathSQLite":                           3.505,
	"TestSCIMLockoutRetention":                                              2.22,
	"TestSCIMMakesNoOutboundCalls":                                          0.035,
	"TestSCIMManualRemainderWording":                                        1.77,
	"TestSCIMManualRemainsMeansManual":                                      2.235,
	"TestSCIMMappingNarrowingWithoutAuthorityDeltaDoesNotAdvance":           2.405,
	"TestSCIMMappingReconciliation":                                         1.8,
	"TestSCIMMappingWidenAndNarrow":                                         2.375,
	"TestSCIMMembershipUpdatesResourceTimestampOnlyWhenChanged":             2.16,
	"TestSCIMMultiGroupUnion":                                               2.365,
	"TestSCIMOktaSequence":                                                  2.565,
	"TestSCIMOperationsCarryTheirFormula":                                   0.0,
	"TestSCIMOrgChangesPreserveUnrelatedOrgSession":                         2.525,
	"TestSCIMOriginKindsAreNotHumanReleasable":                              0.0,
	"TestSCIMOriginTupleIsExact":                                            2.46,
	"TestSCIMPatchAtomicityOverTheWire":                                     2.35,
	"TestSCIMPatchMatrixOverTheWire":                                        2.785,
	"TestSCIMPayloadBoundsAreEnforcedAtWrite":                               0.0,
	"TestSCIMPayloadSchemasAreValidatedOnWrite":                             0.0,
	"TestSCIMPerBindingSerialization":                                       2.41,
	"TestSCIMPerBindingSerializationOrder":                                  2.54,
	"TestSCIMPresenceAndNoOp":                                               2.235,
	"TestSCIMProviderFailClosed":                                            2.34,
	"TestSCIMProvisionIsUngrantableThroughTheAPI":                           0.0,
	"TestSCIMProvisionThenLoginOIDC":                                        2.73,
	"TestSCIMProvisionThenLoginSAML":                                        3.14,
	"TestSCIMProvisionThenLoginSAMLEmailCarve":                              3.445,
	"TestSCIMPushEmitsPerEvent":                                             1.595,
	"TestSCIMPutReplacementSemantics":                                       2.22,
	"TestSCIMReconcileKeepsFreshOrigins":                                    9.785,
	"TestSCIMRedactsIdPStrings":                                             2.295,
	"TestSCIMRefusalOwnershipAcrossRealWire":                                2.545,
	"TestSCIMRefusesDirectionControlInUserName":                             2.28,
	"TestSCIMRestoreDrill":                                                  10.305,
	"TestSCIMRetirementUsesProofScopedBindingPrincipal":                     2.49,
	"TestSCIMStalenessThreshold":                                            2.16,
	"TestSCIMSyncInvalidatesSessions":                                       2.41,
	"TestSCIMTeardownPhaseOrder":                                            2.225,
	"TestSCIMTransitionTable":                                               2.17,
	"TestSCIMTwoBindingRace":                                                2.095,
	"TestSCIMUserLifecycle":                                                 2.285,
	"TestSCIMWireAdmission":                                                 1.995,
	"TestSCIMWireAdmissionOverHTTP":                                         4.555,
	"TestSCIMWireAttachIsIndistinguishable":                                 2.47,
	"TestSCIMWireIsNotMFAMandatory":                                         0.0,
	"TestSCIMWireMismatchOverDiscovery":                                     2.47,
	"TestSCIMWirePageMaterializationBound":                                  3.375,
	"TestSCIMWirePaging":                                                    2.37,
	"TestSCIMWireRefusesNothingBeforeAuthenticating":                        2.235,
	"TestSCIMZeroAuthorityOnCreate":                                         2.835,
	"TestSSHCertificatesLifecycle":                                          3.13,
	"TestSSHRotateCARefusesAnEarlierKey":                                    2.335,
	"TestScanningCanarySweep":                                               2.97,
	"TestScanningCriteriaMatrixIsComplete":                                  1.38,
	"TestSecretOccurrenceBatches":                                           2.23,
	"TestSecretOccurrenceRecordIsIdempotent":                                1.585,
	"TestSelectedDefinitionGroupCreationDoesNotRevealExcludedPresence":      2.515,
	"TestSelectedEnvironmentDefinitionAndInitialDraft":                      2.305,
	"TestSelfConfigCLIReauthPreservesExactDecision":                         2.195,
	"TestSelfConfigPasskeyRequiresUserVerification":                         2.92,
	"TestSelfConfigReauthExactDecision":                                     2.7,
	"TestSelfConfigSeedReencryptCAS":                                        2.085,
	"TestSelfConfigSeedReencryptRetireFence":                                4.335,
	"TestSelfConfigSeedReencryptRoundTrip":                                  2.025,
	"TestSelfConfigSetupCreatesAnOrdinaryProtectedProject":                  2.27,
	"TestSelfSessionSurfaceConfinesForeignArtifacts":                        0.92,
	"TestServiceAccountAggregateRollback":                                   2.57,
	"TestServiceAccountCreateAggregate":                                     1.91,
	"TestServiceAccountDeleteAggregate":                                     2.185,
	"TestServiceAccountDeleteSerializesMint":                                2.29,
	"TestSessionClockResolutionReuse":                                       3.325,
	"TestSharedLimiterWorkIsUniformForKnownAndUnknown":                      3.36,
	"TestSharingTheDirectoryFormulaDoesNotWidenTheCredential":               0.0,
	"TestShowHandoffFollowsEnvironmentNavigation":                           2.26,
	"TestShowHandoffReturnsBoundPolicy":                                     2.32,
	"TestSingleKeyGroupAssignmentDoesNotRevealOtherMembersPresence":         2.315,
	"TestSnapshotInsertsRetainProofBindingAndRollback":                      2.2,
	"TestStepUpBindingIsConsumed":                                           2.175,
	"TestStepUpDemandsARealFactorVerification":                              0.965,
	"TestStepUpElevates":                                                    2.91,
	"TestStepUpRefusesSupersededEpochTOTP":                                  2.735,
	"TestStepUpRevealIsSpentByValuePath":                                    2.215,
	"TestSupportedPostgresRestoreRejectsExhaustedSequences":                 7.225,
	"TestSupportedRestoreDestroysPendingAdapterMoveCredentials":             11.85,
	"TestTOTPConfirmSameStep":                                               2.685,
	"TestTOTPEnrolStartRevalidatesSession":                                  2.265,
	"TestTOTPOpensARevealWindow":                                            2.795,
	"TestTOTPStepUpReplay":                                                  2.9,
	"TestTargetFootprintRefusalWorkHidesExistence":                          2.32,
	"TestTemplateExpansion":                                                 2.45,
	"TestTenantRoutesDeclareForbiddenOnlyForMFA":                            0.025,
	"TestThePasskeyRouteIsNotAnEnvironmentOracle":                           2.975,
	"TestTheTOTPRouteIsNotAnEnvironmentOracle":                              3.04,
	"TestThrottleCrossingFollowsTheIdentifier":                              4.13,
	"TestThrottleCrossingResolvesEmailAccount":                              3.465,
	"TestTransitAdmissionLockAllowsForeignKeyChecksAndSerializesAdmissions": 2.265,
	"TestTransitConcurrentCreateHonorsEnvironmentLimit":                     2.045,
	"TestTransitEndToEnd":                                                   3.84,
	"TestTransitGeneratedStateListScopeAndCAS":                              2.32,
	"TestTransitKeyNamesOnlyTenantCallers":                                  2.165,
	"TestTransitMLDSA65APILifecycle":                                        3.035,
	"TestTransitMLDSA65EndToEnd":                                            3.065,
	"TestTransitPublicSurfaceMLDSA65Postgres":                               11.17,
	"TestTransitPublicSurfaceMLDSA65SQLite":                                 14.04,
	"TestTransitPurgeFencesDelayedCancellation":                             2.445,
	"TestTransitRotationCountsRetainedVersions":                             2.16,
	"TestTransitTrimFencesConfigurationAndPreservesUnprocessedMaterial":     1.58,
	"TestTransitVerifyCustodyAvailability":                                  2.285,
	"TestTwoInstancesDirectoryAndWorkspace":                                 1.81,
	"TestUnavailableExternalIdentityCannotAuthorizePasskeyRemoval":          7.835,
	"TestUnavailableExternalIdentityCannotAuthorizeUnlink":                  8.475,
	"TestUnenrolledAllowedByPolicy":                                         2.655,
	"TestUnenrolledIsGatedIntoSetup":                                        2.83,
	"TestUnicodeParameterContractChargesBytes":                              2.255,
	"TestUnknownLoginArtifactIsRefusedBeforeVerification":                   0.86,
	"TestValueCellNamesUpdatedBy":                                           2.425,
	"TestVaultConcurrentCrossSurfaceReservationsHaveOneWinner":              1.955,
	"TestVaultCrossSurfaceCustodyGuardsReserveAndPrepare":                   1.96,
	"TestWebAuthnCeremonyExpiry":                                            2.76,
	"TestWebAuthnClone":                                                     2.72,
	"TestWebAuthnDeleteAccountScoped":                                       2.78,
	"TestWebAuthnEnrolProof":                                                3.065,
	"TestWebAuthnLoginHandleMismatch":                                       2.425,
	"TestWebAuthnLoginNoAccountThrottle":                                    2.2,
	"TestWebAuthnPasskeyOnlyPostgres":                                       3.59,
	"TestWebAuthnPasskeyOnlySQLite":                                         2.295,
	"TestWebAuthnProofPossessionFirst":                                      3.31,
	"TestWebAuthnReauthBindingMismatch":                                     2.775,
	"TestWebAuthnRoundtrip":                                                 2.975,
	"TestWebAuthnStepUpReauth":                                              2.98,
	"TestWebAuthnStepUpThrottle":                                            2.35,
	"TestWebAuthnSyncedNotFlagged":                                          3.04,
	"TestWebAuthnUVRefused":                                                 2.76,
	"TestWorkloadRevealHistoryPin":                                          2.5,
	"TestWorkspaceApprovalSerializesGenerationRevocation":                   5.005,
	"TestWorkspaceAssuranceAndStepUp":                                       3.01,
	"TestWorkspaceConsentConcurrentApprovalAndConsumption":                  2.465,
	"TestWorkspaceConsentOriginAndLiveness":                                 2.42,
	"TestWorkspaceRedemptionSerializesGenerationRevocation":                 4.07,
	"TestWorkspaceSessionIsAdmittedOnlyByAuthenticateCaller":                0.915,
	"TestWorkspaceSessionRefusesAForeignOrigin":                             0.745,
	"TestWorkspaceSessionsAreBoundToTheirRequestingOrigin":                  0.815,
	"TestZeroRemotesOriginateZeroConnections":                               0.885,
	"TestZeroWindowForcesAPasskeyPerDisclosure":                             2.3,
}

var (
	isolationTestTable  = regexp.MustCompile(`(?ms)^var isolationTestSeconds = map\[string\]float64\{\n.*?^\}\n|^var isolationTestSeconds = map\[string\]float64\{\}\n`)
	isolationSourceLine = regexp.MustCompile(`(?m)^const isolationWeightsSource = .*$`)
	// Top-level results only: a subtest name holds a slash. Tests CI skips
	// (real-provider and tagged suites) count as measured at their near-zero cost.
	isolationResultLine = regexp.MustCompile(`(?m)(?:^|\s)--- (?:PASS|SKIP): (Test[^\s/]+) \(([0-9.]+)s\)\s*$`)
	// Go reports a test's elapsed without its parallel subtests: they run
	// after its body returns. A subtest that paused is one of those.
	isolationPauseLine   = regexp.MustCompile(`(?m)(?:^|\s)=== PAUSE (Test[^\s/]+/\S+)\s*$`)
	isolationSubtestLine = regexp.MustCompile(`(?m)(?:^|\s)--- (?:PASS|SKIP): ((Test[^\s/]+)/\S+) \(([0-9.]+)s\)\s*$`)
)

// isolationTestParallel is go test's default -test.parallel (GOMAXPROCS) on the
// 4-vCPU GitHub-hosted runners whose logs isolation-weights reads.
const isolationTestParallel = 4

// runIsolationWeights rewrites isolationTestSeconds from the -test.v logs of
// isolation shard jobs saved under --logs, one file per job.
func runIsolationWeights(args []string, output io.Writer) error {
	flags := flag.NewFlagSet("isolation-weights", flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	root := flags.String("root", ".", "repository root")
	logs := flags.String("logs", "", "directory holding isolation shard job logs")
	source := flags.String("source", "", "the runs the logs came from")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if flags.NArg() != 0 || *logs == "" || *source == "" {
		return errors.New("usage: analysis-shards isolation-weights --root DIR --logs DIR --source TEXT")
	}
	samples := map[string][]float64{}
	err := filepath.WalkDir(*logs, func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		text, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		// Kept in pause order: the slot model below assumes that resume order.
		var paused []string
		seen := map[string]bool{}
		for _, match := range isolationPauseLine.FindAllSubmatch(text, -1) {
			if name := string(match[1]); !seen[name] {
				seen[name] = true
				paused = append(paused, name)
			}
		}
		elapsed := map[string]float64{}
		children := map[string][]string{}
		for _, match := range isolationSubtestLine.FindAllSubmatch(text, -1) {
			seconds, err := strconv.ParseFloat(string(match[3]), 64)
			if err != nil {
				return err
			}
			elapsed[string(match[1])] = seconds
		}
		for _, name := range paused {
			// A subtest name may itself hold a slash (t.Run("a/b")), so the
			// parent is the nearest listed prefix, else the top-level test.
			parent := name
			for strings.Contains(parent, "/") {
				parent = parent[:strings.LastIndex(parent, "/")]
				if _, listed := elapsed[parent]; listed {
					break
				}
			}
			children[parent] = append(children[parent], name)
		}
		// Paused siblings add their wall time to their parent, at every depth
		// (#2009 weighted a 122 s test at 2.25 s): each starts, in pause order,
		// on the first of isolationTestParallel slots to free up. Go does not
		// promise that resume order, so this approximates the wall time.
		var wall func(name string, seconds float64) float64
		wall = func(name string, seconds float64) float64 {
			var slots [isolationTestParallel]float64
			for _, child := range children[name] {
				free := slices.Index(slots[:], slices.Min(slots[:]))
				slots[free] += wall(child, elapsed[child])
			}
			return seconds + slices.Max(slots[:])
		}
		for _, match := range isolationResultLine.FindAllSubmatch(text, -1) {
			seconds, err := strconv.ParseFloat(string(match[2]), 64)
			if err != nil {
				return err
			}
			samples[string(match[1])] = append(samples[string(match[1])], wall(string(match[1]), seconds))
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("read isolation logs: %w", err)
	}
	if len(samples) == 0 {
		return fmt.Errorf("no isolation test results under %s", *logs)
	}
	// Partial logs would drop the missing tests to the one-second fallback and
	// hide the longest ones, so refuse unless every discovered test was timed.
	packages, err := listPackages(*root)
	if err != nil {
		return err
	}
	inventory, err := discoverIsolationTargets(packages, false)
	if err != nil {
		return err
	}
	var missing []string
	for _, test := range inventory {
		if _, ok := samples[test.name]; !ok {
			missing = append(missing, test.name)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("logs lack %d of %d isolation tests; save the logs of every isolation shard of a green run. Missing: %s", len(missing), len(inventory), strings.Join(missing, ", "))
	}
	var table strings.Builder
	table.WriteString("var isolationTestSeconds = map[string]float64{\n")
	// Only discovered tests are written, so older runs' logs can be combined
	// without leaving weights for tests that no longer exist.
	names := make([]string, 0, len(inventory))
	for _, test := range inventory {
		names = append(names, test.name)
	}
	slices.Sort(names)
	for _, name := range slices.Compact(names) {
		total := 0.0
		for _, seconds := range samples[name] {
			total += seconds
		}
		fmt.Fprintf(&table, "\t%q: %s,\n", name, formatWeight(roundWeight(total/float64(len(samples[name])))))
	}
	table.WriteString("}\n")
	path := filepath.Join(*root, "scripts/ci/analysis-shards-go/main.go")
	current, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	for _, pattern := range []*regexp.Regexp{isolationTestTable, isolationSourceLine} {
		if count := len(pattern.FindAllIndex(current, -1)); count != 1 {
			return fmt.Errorf("planner source has %d matches for %s, want 1", count, pattern)
		}
	}
	current = isolationTestTable.ReplaceAllLiteral(current, []byte(table.String()))
	current = isolationSourceLine.ReplaceAllLiteral(current, []byte("const isolationWeightsSource = "+strconv.Quote(*source)))
	rendered, err := format.Source(current)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, rendered, 0o600); err != nil {
		return err
	}
	_, err = fmt.Fprintf(output, "isolation weights: rewrote %s from %d tests\n", path, len(samples))
	return err
}
