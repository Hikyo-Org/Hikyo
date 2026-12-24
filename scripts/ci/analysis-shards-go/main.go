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
const raceWeightsSource = "ci-main run 50659186421 on main 88f31089c (2026-12-20), over ci-dev-race run 50689567662 on dev ce69066b3 (2026-12-20)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  601.15,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.547,
	"cmd/bench-scan":                       1.017,
	"cmd/hikyo":                            1.152,
	"cmd/hikyo-receiver-example":           1.116,
	"internal/adapter":                     1.039,
	"internal/adapter/awssm":               2.362,
	"internal/adapter/awssm/awssmtest":     1.036,
	"internal/adapter/cloudflare":          1.049,
	"internal/adapter/encryptedwebhook":    5.241,
	"internal/adapter/forgejo":             1.691,
	"internal/adapter/githubactions":       3.776,
	"internal/adapter/gitlab":              1.322,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.445,
	"internal/admission":                   1.582,
	"internal/app":                         6805.811,
	"internal/audit":                       1.047,
	"internal/auditexport":                 1.182,
	"internal/authz":                       1.84,
	"internal/authz/gen":                   4.404,
	"internal/backupreceipt":               1.517,
	"internal/bench":                       1.058,
	"internal/boundary":                    6.97,
	"internal/bridgerevocation":            4.79,
	"internal/buildcompat":                 1.097,
	"internal/cli":                         17.265,
	"internal/clientauth":                  1.045,
	"internal/clienterr":                   0.0,
	"internal/clienttrust":                 1.492,
	"internal/compose":                     1.351,
	"internal/config":                      4.43,
	"internal/configrollout":               19.292,
	"internal/conformance":                 200.382,
	"internal/console":                     1.016,
	"internal/crypto":                      3.454,
	"internal/crypto/backup":               29.654,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      7.141,
	"internal/definitions":                 1.245,
	"internal/delivery":                    1.016,
	"internal/deliverytarget":              3.16,
	"internal/devupgrade":                  3.753,
	"internal/diagnostics":                 1.011,
	"internal/disclose":                    1.05,
	"internal/domain":                      1.352,
	"internal/dotenv":                      1.051,
	"internal/dynamic":                     1.027,
	"internal/dynamic/postgres":            1.019,
	"internal/encryptedreceiver":           1.035,
	"internal/federationhttp":              1.272,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.399,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.029,
	"internal/importer":                    21.671,
	"internal/jsonwire":                    1.012,
	"internal/jwkssource":                  1.111,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.026,
	"internal/mail":                        1.53,
	"internal/mailtest":                    1.079,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   4.41,
	"internal/modroot":                     1.01,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.013,
	"internal/oauth2rp":                    1.038,
	"internal/oidcfed":                     2.55,
	"internal/oidcrp":                      10.998,
	"internal/oidctest":                    1.127,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.029,
	"internal/operator":                    11.139,
	"internal/operator/api/v1alpha1":       35.296,
	"internal/operator/client":             4.284,
	"internal/pairing":                     1.06,
	"internal/parameters":                  1.029,
	"internal/pathutil":                    1.019,
	"internal/pki":                         7.195,
	"internal/recoverybridge":              2.117,
	"internal/releaseidentity":             1.012,
	"internal/releasetrust":                130.925,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.377,
	"internal/repscan":                     1.781,
	"internal/runtimeconfig":               1.152,
	"internal/samlsp":                      2.229,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.072,
	"internal/scanning/bench":              1.013,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.018,
	"internal/schema":                      1.213,
	"internal/scimproto":                   1.132,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.026,
	"internal/securitydeployment":          15.044,
	"internal/securityfeed":                2.428,
	"internal/securitymaintenance":         7.473,
	"internal/securitystatus":              1.036,
	"internal/selfupdate":                  17.556,
	"internal/server":                      72.639,
	"internal/service":                     2779.16,
	"internal/sshca":                       6.375,
	"internal/storagehealth":               1.482,
	"internal/store":                       3217.696,
	"internal/store/auditrow":              1.021,
	"internal/store/authn":                 1.02,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               519.741,
	"internal/store/pggen":                 0.0,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    49.087,
	"internal/store/upgrade":               655.231,
	"internal/testutil/fixtureref":         1.242,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.013,
	"internal/tlspolicy":                   6.719,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.105,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 3.364,
	"internal/updater":                     1.054,
	"internal/upgradeassembly":             2.3,
	"internal/upgradebundle":               1.427,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               12.62,
	"internal/upgradecustody":              413.627,
	"internal/upgradegate":                 2073.266,
	"internal/upgradegate/testfixture":     5.384,
	"internal/webauthnrp":                  1.07,
	"internal/webauthntest":                1.016,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   1.715,
	"scripts/acceptance/mcp-fixture":       1.903,
	"scripts/ci":                           1262.664,
	"scripts/ci/analysis-shards-go":        77.434,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/autoretry":                 1.049,
	"scripts/ci/benchmark":                 5.335,
	"scripts/ci/chartdoctor":               2.572,
	"scripts/ci/chartfixture":              1.093,
	"scripts/ci/checksuites":               1.049,
	"scripts/ci/ci-auto-retry":             0.0,
	"scripts/ci/codspeed-budget":           0.001,
	"scripts/ci/codspeed-verify":           1.047,
	"scripts/ci/feedback-reuse-size":       1.01,
	"scripts/ci/host-upgrade-helper":       0.0,
	"scripts/ci/hybridget":                 1.031,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.014,
	"scripts/ci/pr-benchmark-control":      0.0,
	"scripts/ci/pr-gate":                   53.738,
	"scripts/ci/prepare-lint-cache":        1.061,
	"scripts/ci/qualification":             11.621,
	"scripts/ci/queue-report":              1.98,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.099,
	"scripts/ci/run-job-steps":             30.114,
	"scripts/ci/securitycomposerehearsal":  1.056,
	"scripts/ci/source-proof":              3.172,
	"scripts/ci/unattendedfixture":         1.05,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.017,
	"scripts/mcp-production-client":        1.069,
	"scripts/mcp-public-smoke":             1.325,
	"scripts/operator-floor":               2.746,
	"scripts/ops-floor":                    1.053,
	"scripts/release":                      1.342,
	"scripts/release/assemble-upgrade":     160.303,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  7.565,
	"scripts/release/nightly":              1.495,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               13.91,
	"scripts/security/alert-route":         1.839,
	"scripts/security/artifact-harness":    1.707,
	"scripts/security/release-evidence":    1.095,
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
		"TestApigenUsesOmitzeroNotOmitempty":                                       39.18,
		"TestAuthorizationOperationArtifactEligibilityDerivesFromEmbeddedContract": 2.45,
		"TestCLILoginArtifactAdmission":                                            2.03,
		"TestDeveloperCredentialCeremoniesSupportFullCatalogue":                    1.28,
		"TestDeveloperCredentialWireRequiresConfirmedPositiveLifetime":             3.33,
		"TestFreezeAllowsBothReauthAmendmentsTogether":                             4.93,
		"TestFreezeAllowsOnlyTheAccessReauthAmendment":                             91.64,
		"TestFreezeAllowsOnlyTheDynamicClassAmendment":                             36.48,
		"TestFreezeAllowsOnlyTheMLDSA65Amendment":                                  152.25,
		"TestFreezeAllowsOnlyTheMintReauthAmendment":                               61.2,
		"TestFreezeContractRefusesForbiddenChanges":                                1.95,
		"TestFreezeContractRefusesForbiddenChangesInTheRealSpec":                   78.69,
		"TestFreezeGateIsGreenAgainstAnIdenticalDocument":                          6.17,
		"TestFreezeKnownFalseRefusals":                                             9.06,
		"TestFreezeMemoConcurrentCallers":                                          4.218,
		"TestFreezeMemoLeavesSharedDocumentsUntouched":                             40.39,
		"TestFreezeRejectsPropertyRemovalsRegardlessOfSunset":                      1.62,
		"TestFreezeRemovalDiagnosticsAreStable":                                    1.26,
		"TestMLDSA65EnumLocations":                                                 29.65,
		"TestMatchRequestFailsLoudOnContractInvariantBreak":                        1.6,
		"TestMatchRequestRefusesAnUndescribedPath":                                 2.13,
		"TestOperationForDerivesArtifactEligibilityFromEmbeddedContract":           2.1,
		"TestParityRowsTheSPAReachesAreWebUIRows":                                  4.64,
		"TestParityWebUIRowsAreReachedByTheSPA":                                    4.63,
		"TestReauthEnumLocations":                                                  48.7,
		"TestWorkloadRevealHistoryWireSurfaceStaysPinBound":                        2.06,
	},
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           47.94,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 14.82,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        181.36,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      19.66,
		"TestAdminAuthResourceOwnership":                                                  15.44,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       15.17,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  19.46,
		"TestAdminCreateRequiresFreshServerSeed":                                          27.6,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 17.588,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     41.605,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     20.873,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          24.875,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        379.73,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.15,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         13.63,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               25.74,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       25.53,
		"TestBackupRestoreDiagnosticsLevels":                                              35.245,
		"TestBootDeadlineTurnsHealthzUnhealthyOnlyPastTheDeadline":                        24.22,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            14.46,
		"TestBootProbeResponsesSurviveInstallerTransitionBeforeServing":                   23.84,
		"TestBootResourceOwnershipOnFailure":                                              40.605,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               26.12,
		"TestBootWarmsOpenAPIBeforeListening":                                             16.7,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       15.63,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  22.97,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            14.31,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.443,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             6.183,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   17.998,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     24.12,
		"TestBootstrapDeploymentRejectsReplacedAliasAndExpiredPrivateProof":               1.133,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           10.395,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       6.665,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       24.99,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            1.7,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       15.425,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           56.18,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        25.04,
		"TestCompatRolloutAuthorityIsAudited":                                             14.76,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        13.71,
		"TestCoordinatorFollowsTheRouteItSaved":                                           54.32,
		"TestCustodyBackupPolicyAgainstRealVault":                                         5.34,
		"TestDevBootGeneratesAndReusesRootKey":                                            24.99,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  25.73,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       24.19,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   24.25,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 24.27,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              11.873,
		"TestDisposedCandidateRestoresTheRetiredProbeSocket":                              24.04,
		"TestEmailInvitationFailureCountedAcrossActivation":                               25.59,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  10.125,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 36.19,
		"TestEquivalentAddressSpellingReusesTheLiveEndpoint":                              13.79,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  13.83,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   14.153,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   71.92,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              29.015,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                22.42,
		"TestInstallDefaultTLSProfile":                                                    15.523,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   19.193,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      9.77,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            19.948,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            31.543,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         15.21,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             59.028,
		"TestMigrateNeedsNoRootKey":                                                       13.43,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        14.568,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            5.648,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              28.628,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            16.928,
		"TestNativeEnrollmentIsIdempotent":                                                19.143,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          21.228,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          19.1,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 16.648,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 18.9,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               10.555,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         90.97,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 58.638,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        15.168,
		"TestNativeRollbackResumesFromRollingBack":                                        12.4,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   21.998,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            116.155,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                24.38,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  29.33,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  11.865,
		"TestNextRootPreparationRejectsUnavailableSources":                                48.635,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 24.38,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           19.03,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              22.84,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             14.785,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               21.36,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                24.55,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         27.63,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     2.83,
		"TestNodeRuntimePostgresPoolAppliesWithoutReplacingIdentity":                      1.23,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   24.68,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          25.43,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                24.92,
		"TestOperationalListenerAnswersWhileMigrationIsBlocked":                           22.34,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               22.48,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             20.763,
		"TestOverlappingProbeSocketIsRetiredBeforeTheNarrowerPublicBind":                  18.26,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     17.01,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              16.97,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  17.1,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                27.23,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               26.8,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   17.41,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    19.65,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           14.273,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          21.58,
		"TestPassedFinalGateNeedsEveryCondition":                                          30.853,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  11.47,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              6.69,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       23.85,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  24.41,
		"TestPublicBindFailureReportsAFailedProbeRestore":                                 26.01,
		"TestPublicBindFailureRestoresTheRetiredProbeSocket":                              22.82,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           29.63,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                63.365,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             3.103,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           46.825,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              10.568,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   31.098,
		"TestRefusedBackupExportKeepsDueCheckError":                                       16.71,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          25.83,
		"TestRefusedBackupExportRecordsFailure":                                           24.23,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          8.985,
		"TestReplacementOperationalEndpointServesDuringBoot":                              23.95,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              1.853,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          25.03,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           1.96,
		"TestReusedProbeSocketStaysUnservedAsPublicAndCloseReturns":                       26.25,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             25.51,
		"TestRollbackJournaledResumesFromRollingBack":                                     20.823,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       4.375,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            2.185,
		"TestRollbackReadFailuresAreNotPermission":                                        33.03,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    32.655,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         136.003,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                53.373,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             18.713,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         161.615,
		"TestRotationSweepErrorsCarryTheirStage":                                          23.9,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              24.53,
		"TestRotationWorkerStopsWithItsContext":                                           24.16,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               23.243,
		"TestSchedulerHAThreeNodesOnePostgres":                                            2.47,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           23.37,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    437.44,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        29.015,
		"TestServeCancellationStopsBothListeners":                                         26.24,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             26.28,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      22.51,
		"TestServerDiagnosticsLevelsAndReadiness":                                         26.968,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                4.67,
		"TestSingletonReplacementBootUsesActualHAMode":                                    2.743,
		"TestStaleEndpointServeErrorDoesNotStopHealthyServers":                            24.36,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.14,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                300.03,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  40.31,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      13.455,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   1.453,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     18.713,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              19.293,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   59.8,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          18.215,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     55.98,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   61.905,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  39.32,
		"TestUpgradeDrillDiagnosticsLevels":                                               62.778,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        39.563,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    68.07,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           28.568,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             109.415,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   30.848,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        39.253,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  23.45,
	},
	"internal/service": {
		"TestAckTokenForeignKeyringRejected":                                           1.21,
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                      2.37,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                              25.92,
		"TestAdapterAdoptSharedEnvironmentConsumesSingleDecisionOnce":                  24.31,
		"TestAdapterCeremonyErrorClassification":                                       4.34,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                  27.1,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                        23.75,
		"TestAdapterCreateAndAddTargetRefuseBeforeCredentialOrProviderWithoutCeremony": 1.27,
		"TestAdapterCreateAtomicallyBootstrapsCredentialAndFirstTarget":                13.93,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                      24.81,
		"TestAdapterManualSyncRequiresTargetRevealAndSupersedesNewest":                 1.14,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                        5.2,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":               1.31,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                           1.35,
		"TestAdapterProviderGateUsesSecurityClock":                                     19.62,
		"TestAdapterRoutingStateRoundTripsFromStore":                                   1.15,
		"TestAdapterTargetAddAuditsTransactionAuthorityTransition":                     23.29,
		"TestAdapterTargetConnectionReauthorizesEveryProviderRequest":                  24.21,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                 2.08,
		"TestAdapterTargetMoveDeadCredentialReleasesOldCustodyThenActivates":           24.12,
		"TestAdapterTargetMoveScrubCompletionQueuesPendingRouteActivation":             24.76,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":             32.87,
		"TestApplyTargetMutationClassifiesUpdateAndMove":                               1.37,
		"TestApplyTargetMutationKeepsMovePolicyInsideService":                          1.19,
		"TestApplyTargetMutationRequiresCeremonyForUpdateAndMove":                      1.52,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                  14.64,
		"TestBackupRetentionCeilingAndRecovery":                                        17.11,
		"TestBackupRetentionFailuresPersist":                                           41.95,
		"TestBackupRetentionUncertaintyPreservesCandidates":                            113.81,
		"TestBuildCurrentStatePresenceEquivalence":                                     2.4,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                             15.995,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":         32.48,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":             14.14,
		"TestDeliveryPollWork": 31.45,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                       16.928,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                  3.17,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                            2.84,
		"TestDiagnosticsReportListenerTLSProfile":                                      13.47,
		"TestEmailInvitationDispatchOutcomes":                                          25.63,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                     111.82,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                           18.54,
		"TestFillPageDensePaging":                                                      1.05,
		"TestGitLabAdapterPersistsTransportPolicyScopeAndFlags":                        1.16,
		"TestGitLabDisablingHiddenRequiresCeremony":                                    23.04,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                             22.39,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                 4.425,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":         11.43,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                     11.87,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                    1.53,
		"TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation":                    25.97,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                 14.25,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                    18.64,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                             16.05,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                    27.41,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                  58.93,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                   12.198,
		"TestPendingDraftViewEvaluatesTheTrimmedValue":                                 10.845,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                  7.01,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                       27.73,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                    1.54,
		"TestPreparedServiceFixtureWritesStayInTheirCopy":                              1.1,
		"TestPresenceIndexEquivalence":                                                 1.4,
		"TestProveValuesReadable":                                                      12.96,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                     25.04,
		"TestPruneSweepsDeadExportDebris":                                              23.64,
		"TestPublishTrimsAPaddedPendingMailPassword":                                   14.745,
		"TestRecordBackupRefusesChangedCiphertext":                                     22.05,
		"TestRestoreOfAPaddedRevisionMatchingLiveStagesNothing":                        7.713,
		"TestRootRotationAnonymousDoesNotExposeWrapperState":                           23.99,
		"TestRootRotationAnonymousOutcomeDoesNotExposeConfigurationOrPhase":            24.09,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                         20.56,
		"TestRootRotationPreconditionsAreConflictsWithTheirReason":                     23.85,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                       24.17,
		"TestRootRotationReauthorizesAfterRootSourceRead":                              23.04,
		"TestRoutingPreflightHoldsOrgSlotBeforeProviderWork":                           17.29,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                             14.25,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                      18.53,
		"TestSecurityMaintenanceReadAuthorizesLikeUpdateStatusAndAuditsTheRead":        23.78,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                        33.705,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                    7.09,
		"TestSelfConfigBootstrapLoadsItsPublishedConfiguration":                        7.343,
		"TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead":                      8.675,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":             13.84,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":        12.51,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":            12.145,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                17.308,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":      11.81,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                      31.29,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                   11.505,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                     9.46,
		"TestSelfConfigHAAdoptionRejectsDifferentSeedsAtomically":                      1.273,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":          1.405,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                   9.485,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                18.688,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":      16.863,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":            11.558,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":        12.025,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                             8.828,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":            16.188,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":  4.415,
		"TestSelfConfigInvalidMailPublishRetainsActiveConfiguration":                   6.07,
		"TestSelfConfigInvalidOwnerValuePublishNamesTheKey":                            15.75,
		"TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly":                     14.698,
		"TestSelfConfigKeysAreShownInReleaseFolders":                                   10.833,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                11.575,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                    15.853,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                      11.415,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                     11.713,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                      16.01,
		"TestSelfConfigOriginRecovery":                                                 64.92,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":              4.443,
		"TestSelfConfigPostgresLifecycle":                                              1.013,
		"TestSelfConfigPublishNeedsExplicitReauthenticatedApply":                       10.688,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":           12.403,
		"TestSelfConfigResolveRuntimeBundleDoesNotAcknowledgeOrAcceptNetworkAuthority": 7.96,
		"TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication":           15.848,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                  9.865,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":          17.428,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                    17.003,
		"TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable":                      14.753,
		"TestSelfConfigTestMailChargesFivePerPrincipalPerHour":                         5.078,
		"TestSelfConfigTestMailRecordsOutcomeAfterActorRevocation":                     10.83,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                 19.71,
		"TestSelfConfigTrimsAStagedMailPassword":                                       8.335,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":             16.525,
		"TestSessionCompletionCreatesFactorParity":                                     21.06,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                     47.28,
		"TestSessionCompletionRotationPreservesProjectionAndReplacesFactors":           23.62,
		"TestTLSDowngradeCause":                                                        14.61,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                          23.56,
		"TestUpdateOutcomeRetryAfterAcknowledgementFailureIsIdempotent":                22.02,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                        23.61,
		"TestUpdateRequestRequiresRecentHumanAuthenticationBeforeHelperContact":        12.92,
	},
	"internal/store": {
		"TestAWSMovesRefuseCrossKindCaseFoldedPendingClaim":                 14.24,
		"TestAWSSharedKindAdoptionPostgres":                                 6.52,
		"TestAWSSharedKindAdoptionSQLite":                                   47.84,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     17.26,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              1.6,
		"TestAdapterAdoptionLedgerCollisionIsConflictSQLite":                24.45,
		"TestAdapterAdoptionProvenancePostgres":                             1.74,
		"TestAdapterAdoptionProvenanceSQLite":                               25.5,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       40.21,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":           56.93,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        13.12,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   25.3,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                22.71,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         13.46,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   1.61,
		"TestAdapterConfigurationWriterAuthoritySQLite":                     21.53,
		"TestAdapterConflictInsertIdempotentAcrossRetries":                  16.6,
		"TestAdapterConflictsHideStaleGeneration":                           29.28,
		"TestAdapterDeadCredentialScrubTerminatesAndEnumeratesOrphans":      24.11,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":                 23.59,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    14.2,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          13.29,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      22.97,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               22.44,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":               23.62,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     13.35,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         24.56,
		"TestAdapterJournalFinishesUnsentIntentBeforeAuthorityAbort":        22.57,
		"TestAdapterJournalFinishesUnsentIntentBeforeGenerationAbort":       18.05,
		"TestAdapterJournalPUTNotFoundEndsEffectBeforeFreshCreateRetry":     24.13,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":             25.17,
		"TestAdapterJournalRefusesOwnedMissingCompletionAfterRelease":       24.35,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              27.7,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      17.87,
		"TestAdapterJournalReleasedStateRetainsLedgerRow":                   22.5,
		"TestAdapterOriginReusableAfterTombstonePostgres":                   2.34,
		"TestAdapterOriginReusableAfterTombstoneSQLite":                     23.8,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         14.57,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   16.9,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    22.64,
		"TestAdapterProviderSwitchRequiresHostContext":                      23.62,
		"TestAdapterReserveRebindsReleasedHistoryToActivatedRoute":          24.79,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                    21.37,
		"TestAdapterStaleWorkerIsFencedAfterReclaim":                        23.27,
		"TestAdapterStampsCompareLexicallyAcrossBridges":                    24.71,
		"TestAdapterSuccessPersistsProviderWarnings":                        24.31,
		"TestAdapterTargetKeysAndHealthCounts":                              16.52,
		"TestAdapterTargetSurfacesPossibleCaptureWithoutClaimingOwnership":  24.22,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       45.34,
		"TestCanonicalOriginAdoptionPostgres":                               28.47,
		"TestCanonicalOriginAdoptionSQLite":                                 275.41,
		"TestCloudflareTargetsPostgres":                                     1.65,
		"TestCloudflareTargetsSQLite":                                       24.17,
		"TestConcurrentAWSOriginAdoptionPostgres":                           2.38,
		"TestConcurrentAWSOriginAdoptionSQLite":                             16.84,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        7.78,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       2.35,
		"TestCoordinationPostgres":                                          3.29,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       1.62,
		"TestCoordinationSQLite":                                            14.72,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  45.6,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    25.68,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         2.15,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     2.67,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         17.76,
		"TestGitLabAdoptionScopePostgres":                                   6.01,
		"TestGitLabAdoptionScopeSQLite":                                     48.36,
		"TestKeyRotationInvariantsPostgres":                                 2.55,
		"TestKeyRotationInvariantsSQLite":                                   23.41,
		"TestMoveReplacementUnsentReservationsPostgres":                     21.98,
		"TestMoveReplacementUnsentReservationsSQLite":                       201.07,
		"TestOpenSQLiteCapsConnectionPools":                                 24.13,
		"TestOriginMoveEndpointIdentityPostgres":                            1.75,
		"TestOriginMoveEndpointIdentitySQLite":                              24.28,
		"TestPausedAdapterMovesPostgres":                                    10.32,
		"TestPausedAdapterMovesSQLite":                                      151.32,
		"TestPostgresPoolSessionsDropDeadClients":                           2.66,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           5.0,
		"TestPostgresSourceProofBindsAliasAndExpires":                       2.14,
		"TestPostgresSourceProofRefusesRecoveryChange":                      1.7,
		"TestPostgresSourceProofRejectsClonedInstallation":                  2.65,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  2.76,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                2.91,
		"TestPostgresTimestampsAreUTC":                                      2.61,
		"TestPreparedPostgresPoolConcurrentCoordination":                    2.8,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                5.5,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      2.81,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      3.38,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   13.3,
		"TestPreparedPostgresPoolSQLitePolicy":                              12.95,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                   47.88,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 13.92,
		"TestReleasedAdoptionRecoveryPostgres":                              26.19,
		"TestReleasedAdoptionRecoverySQLite":                                169.75,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          13.77,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations":   24.86,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":        78.8,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  16.92,
		"TestSQLiteBeginFailuresReleaseOwnership":                           134.97,
		"TestSQLiteCanceledSettlementRetainsAdmission":                      47.83,
		"TestSQLiteCommitRefusesCallerCancellationBeforeSQLPropagation":     82.06,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                   23.63,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        28.23,
		"TestSQLiteSettlementPoolsAndErrors":                                22.35,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":               44.95,
		"TestSelfConfigPostgres":                                            5.47,
		"TestSelfConfigSQLite":                                              26.34,
		"TestTeardownMoveRefusalPostgres":                                   8.81,
		"TestTeardownMoveRefusalSQLite":                                     126.12,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         2.81,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           40.77,
		"TestVaultCrossSurfaceAdoptionPostgres":                             9.39,
		"TestVaultCrossSurfaceAdoptionSQLite":                               104.51,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           3.67,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    5.86,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       3.26,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.15,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        2.95,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           3.83,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  17.19,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        37.02,
		"TestFreshReconciliationOnlyBeforePopulation":                         6.23,
		"TestLegacyGenesisAndMigrationTamper":                                 3.43,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            11.59,
		"TestManagedConfigurationMigrationBothDatabases":                      402.82,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.75,
		"TestMigrationResumeRejectsCorruptHistoryBeforeTargetEffects":         1.09,
		"TestPostgresNonTableCatalogDriftRefuses":                             1.74,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.37,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      5.32,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                7.25,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      27.32,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 6.72,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   4.6,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      4.61,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             39.57,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       5.16,
		"TestSnapshotRejectsAppliedHistoryDrift":                              5.82,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           4.37,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       21.58,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        3.21,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       50.04,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       47.16,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     21.57,
		"TestCustodyNeverReplacesExistingKeys":                       9.95,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           3.29,
		"TestCustodyRefusesUnsafePathsAndFiles":                      3.86,
		"TestEncryptedCustodyRoundTripAndClose":                      6.75,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       5.49,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       23.31,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              51.37,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 25.56,
		"TestRootRotationKeepsAHybridBackupIdentity":                 47.09,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     79.15,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  30.03,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  249.82,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          88.67,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 45.55,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     49.02,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           30.61,
		"TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects":                           29.86,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         66.64,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          13.83,
		"TestGatePopulatedProcessCrashRoutes":                                              250.89,
		"TestGateProcessCrashRestart":                                                      211.81,
		"TestGateResumesAlongTheRouteItSaved":                                              40.68,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       45.55,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  29.14,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         31.58,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         49.51,
		"TestOperatorRotationJournalCrashResume":                                           52.69,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       30.4,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               29.87,
		"TestPackagedNightlyReleaseUpgrade":                                                272.02,
		"TestPostgresSignedGateCanonicalRendering":                                         10.45,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            28.07,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                51.39,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          89.53,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     63.67,
		"TestResumeRefusesATamperedRouteLength":                                            29.48,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               81.86,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           14.31,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 13.97,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     38.57,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          21.61,
	},
	"scripts/ci": {
		"TestAlertScriptFixtures":                                                      2.04,
		"TestAppleNativeRunnerPolicy":                                                  15.65,
		"TestAppleSigningPhaseTransferBindsSignedBytes":                                1.25,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":                             5.77,
		"TestCompatibilityUnchangedFixture":                                            6.58,
		"TestCompleteShardWorkflowProvenanceAndMigration":                              21.42,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":                            2.26,
		"TestCoverageInventoryRejectsExecutionReductions":                              22.11,
		"TestDesktopReleaseFixtures":                                                   1.43,
		"TestDevActivationAndDiscoveryFixtures":                                        1.795,
		"TestDockerBoundedClampsToJobDeadline":                                         9.02,
		"TestDockerBoundedLeavesNoDockerBehindWhenItIgnoresTERM":                       6.02,
		"TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization":             2.14,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":                          2.3,
		"TestEmulatorReadinessWindowClampsToJobDeadline":                               10.21,
		"TestEmulatorStartFailsFastWhenDockerCLIHangs":                                 8.41,
		"TestEmulatorStartFailsFastWhenEndpointNeverAnswers":                           4.28,
		"TestEmulatorStartRemovesOnlyItsOwnLabelledLeftover":                           4.65,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":                            2.26,
		"TestGitOpsFixtureCoverageAdditionIsExact":                                     4.1,
		"TestGoAffectedPackagesFixture":                                                2.53,
		"TestGolangciPackageSelectionFixture":                                          1.31,
		"TestInvariantsWorkflowRejectsMutations":                                       3.44,
		"TestMailFixtureCoverageAdditionsAreExact":                                     10.11,
		"TestMainOnlyConfiguration":                                                    1.34,
		"TestMainValidationWorkflowPolicySecurityReleaseAuthenticatesImmutableCommits": 1.97,
		"TestModuleOriginFixtures":                                                     1.51,
		"TestNightlyDesktopShimCheck":                                                  1.34,
		"TestNoBareBashTestRelyingOnErrexit":                                           4.38,
		"TestPinnedToolReuseNormalizationRequiresExactSteps":                           1.29,
		"TestPnpmReuseWorkflowRejectsRegressions":                                      2.41,
		"TestPrePushHookFixture":                                                       2.68,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":                        4.12,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":                           2.36,
		"TestQueueRetryOnlyRerunsFailedHeadPublishers":                                 1.52,
		"TestQueueRetryWaitCountsInFlightRerunsAgainstTheBudget":                       1.07,
		"TestQueueRetryWaitDoesNotSleepPastItsOwnDeadline":                             1.3,
		"TestQueueRetryWaitLeavesRoomForTheBudgetReadAfterItsSleep":                    1.03,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes":                    2.32,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":                             2.57,
		"TestRaceSeedGuardRequiresFreshDefaultDirectory":                               1.33,
		"TestReleaseBinaryRetainsScannerSymbols":                                       1.91,
		"TestReleaseFloorBenchImmutableSourceContract":                                 1.56,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":                             2.24,
		"TestReuseBudgetModel":                                                         35.23,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":                                  7.05,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":                              12.69,
		"TestReusePolicyModulePathIsExact":                                             12.72,
		"TestReusePolicyNeverImportsYAMLFromTheCheckout":                               15.64,
		"TestReusePolicyParsesEverySaveStepForm":                                       51.28,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                                   5.21,
		"TestReusePolicyWriterGuardIsExact":                                            16.35,
		"TestReusePruneDeletesDeadEntriesOnly":                                         2.11,
		"TestReusePruneHeadroom":                                                       9.51,
		"TestReusePruneReseedsAnEvictedRaceSeed":                                       1.84,
		"TestSecurityPatchPlanFixture":                                                 8.14,
		"TestSharedGoReuseWorkflowRejectsRegressions":                                  3.13,
		"TestSnapshotResourceBoundsPreserveCoverage":                                   2.69,
		"TestSourceSecurityGateTrustedBaseMigration":                                   1.71,
		"TestStaticInvariantsNeverSelectDatabaseSuites":                                1.22,
		"TestStaticInvariantsSelectTheRegistryAndBoundaryChecks":                       1.73,
		"TestSupplyChainClassifierProbesConsumedData":                                  14.2,
		"TestSupplyChainClassifierSendsImportedEmbedsToTest":                           13.42,
		"TestSupplyChainDataDirectoriesHaveASample":                                    9.87,
		"TestSupplyChainDataHelpersMustNotRunArguments":                                15.71,
		"TestSupplyChainDirExemptionsHoldStructurally":                                 130.08,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":                         10.62,
		"TestSupplyChainExemptionsHoldStructurally":                                    19.38,
		"TestSupplyChainFixtureInputsSelectTheJob":                                     17.66,
		"TestSupplyChainGoExecsAreDeclared":                                            5.03,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":                              30.6,
		"TestSupplyChainGuardsFailIndependently":                                       39.91,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":                       93.37,
		"TestSupplyChainImportedEmbedsAreGuardedNotListed":                             9.88,
		"TestSupplyChainImportedEmbedsFailWhenGoListFails":                             9.81,
		"TestSupplyChainImportedPackagesNameNoScripts":                                 18.23,
		"TestSupplyChainInputListCoversEveryInput":                                     10.5,
		"TestSupplyChainNamedNotReadIsCurrent":                                         10.76,
		"TestSupplyChainParityCallGuardRejectsAnEmptyRegistry":                         35.99,
		"TestSupplyChainParityCallGuardRequiresANonEmptyArgument":                      9.83,
		"TestSupplyChainPinnedToolsDirectoryIsListed":                                  5.04,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":                                  166.98,
		"TestSupplyChainRunScanFollowsLoopVariables":                                   28.45,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":                           10.9,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":                             6.91,
		"TestValidationCheckoutWorkflowPolicy":                                         1.05,
		"TestVouchSyncFixture":                                                         8.94,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":                           1.7,
		"TestWindowsAppTestsAdditionIsExact":                                           1.08,
		"TestWindowsVetAdditionIsExact":                                                3.96,
	},
}

// isolationWeightsSource names the runs whose isolation shard logs last
// regenerated isolationTestSeconds. Regenerate it with this planner's
// isolation-weights command, never by hand: save every isolation shard's job
// log of a green run (gh run view RUN --log --job JOB > DIR/sN.log) and pass
// the directory as --logs; the command refuses logs that miss any test.
// TestIsolationPlanStaysWithinBudget
// fails when new or slower tests push a shard past isolationShardBudgetSeconds.
const isolationWeightsSource = "merge-group run 51493578632 on main 1fab9ba89 and ci-dev runs 51493211630, 51478616879 and 51470255370 (2026-12-24)"

// isolationShardBudgetSeconds is the modelled test time one isolation shard
// may carry: 75% of the roughly 885 s the shard's test binary gets, which is
// the job's 20 minute limit less the 90 s dump margin and the 3 to 4 minutes
// of checkout, PostgreSQL, cache restore and compile before it starts
// (ci.yml, isolation_shard).
const isolationShardBudgetSeconds = 660.0

// isolationTestSeconds holds the mean seconds each top-level isolation test adds
// to its shard's wall time, from the -test.v logs of isolationWeightsSource. A
// test that calls t.Parallel() shares the shard's isolationTestParallel slots, so
// it adds only its share. A test the table does not list yet weighs one second.
var isolationTestSeconds = map[string]float64{
	"TestACeremonyIsBoundToItsPurpose":                                        0.693,
	"TestAMachineNeverReauthenticates":                                        0.563,
	"TestAWSAuthenticatedAPIAndCLILifecycle":                                  5.217,
	"TestAWSEmulatorPolicyStripping":                                          0.0,
	"TestAWSPhysicalNamespaceCrossKindConcurrentReservations":                 0.393,
	"TestAWSPhysicalNamespaceCrossProjectAbsentRemote":                        0.383,
	"TestAWSRealConsentObservationGuards":                                     0.7,
	"TestAWSRealConvergenceAssertionVocabulary":                               0.0,
	"TestAWSRealConvergenceAttemptBudget":                                     0.526,
	"TestAWSRealConvergenceRetry":                                             0.789,
	"TestAWSRealConvergenceRetryRefusals":                                     0.0,
	"TestAWSRealConvergenceRetrySeparatesClocks":                              0.0,
	"TestAWSRealCreationIdentityVisibility":                                   1.263,
	"TestAWSRealDeletionObservationBounds":                                    0.6,
	"TestAWSRealDeletionVisibility":                                           0.754,
	"TestAWSRealDiagnosticsFromCreateFailure":                                 0.01,
	"TestAWSRealDiagnosticsRejectUnboundedDetails":                            0.0,
	"TestAWSRealDrainClock":                                                   0.871,
	"TestAWSRealFinishLossDrain":                                              0.608,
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
	"TestAWSRealMarkerReplayReadRetry":                                        0.561,
	"TestAWSRealMetadataObservationBounds":                                    0.7,
	"TestAWSRealMetadataVisibility":                                           0.11,
	"TestAWSRealOracleReadGuards":                                             0.31,
	"TestAWSRealOracleValueVisibility":                                        0.4,
	"TestAWSRealPartialConflictConsentVisibility":                             1.507,
	"TestAWSRealPartialConflictFlow":                                          0.592,
	"TestAWSRealReplayCannotCreate":                                           0.0,
	"TestAWSRealReplayCustodyImport":                                          0.0,
	"TestAWSRealReplayReceiptGuards":                                          0.0,
	"TestAWSSandboxScriptAcceptsEmulatorEndpoints":                            0.068,
	"TestAWSSandboxScriptProvisionPrintsRecovery":                             0.028,
	"TestAWSSandboxScriptProvisionRefusesExistingAlias":                       0.025,
	"TestAWSSandboxScriptProvisionRefusesMaliciousKeyARN":                     0.148,
	"TestAWSSandboxScriptRefusals":                                            0.188,
	"TestAWSSandboxScriptTeardownRevokesFirstAndStaysInNamespace":             0.055,
	"TestAWSSandboxScriptTeardownSecretSweep":                                 0.033,
	"TestAWSSecretsManagerEmulatorAcceptance":                                 6.578,
	"TestAWSSecretsManagerEmulatorLifecycle":                                  1.205,
	"TestAWSSecretsManagerRealSmoke":                                          0.0,
	"TestAWSSecretsManagerReplayProcess":                                      0.0,
	"TestAWindowExpiringDuringACopyIsNotSpent":                                0.608,
	"TestAccessConcurrentApprovals":                                           0.403,
	"TestAccessEmergencyPolicyCannotBypassGrantorBound":                       0.402,
	"TestAccessEmergencyRejectsDurationOverflow":                              0.414,
	"TestAccessExpiryAcrossNodes":                                             0.474,
	"TestAccessLifecycle":                                                     0.691,
	"TestAccessOperationalCountsUseReadTransaction":                           2.948,
	"TestAccessQueueReusesAuthorityWithinOneRead":                             3.018,
	"TestAccessQueueSelfApprovalAffordance":                                   0.324,
	"TestAccessVoteRefusesSupersededPolicy":                                   0.681,
	"TestAccessWhoCanCLI":                                                     0.554,
	"TestAccessWireQueryTrace":                                                4.218,
	"TestAccessWireUniformity":                                                0.587,
	"TestAccountBackoffIsIndistinguishableFromUnknown":                        1.111,
	"TestAccountProfileSelfService":                                           0.826,
	"TestAccountSecurityCannotSelfAuthorize":                                  0.763,
	"TestAccountSecurityMutationsPreserveTheBrowserArtifact":                  0.703,
	"TestAccountThrottleSpansIdentifiers":                                     0.802,
	"TestAdapterAWSSecretsManagerLifecycle":                                   1.779,
	"TestAdapterAdditionFencesActualOriginAndCredentialChanges":               1.558,
	"TestAdapterAdoptionCommitRechecksTemporaryRevealBothEngines":             0.401,
	"TestAdapterAdoptionConflictCountBindsConsentAndOwningChain":              0.298,
	"TestAdapterAttemptDeadlineRetainsDurableCustodyAndRunsNextTenant":        123.53,
	"TestAdapterClaimedGenerationAbortPreservesChainAndLeaseOwner":            0.729,
	"TestAdapterConfigGeneratedFindingsLatestCompletedGeneration":             0.302,
	"TestAdapterCoreCredentialEraseRefusesForeignScope":                       0.287,
	"TestAdapterCoreGeneratedQueriesBindOwningChain":                          0.398,
	"TestAdapterCredentialChangesRetireWorkWithoutBlockingSyncOrPublish":      2.179,
	"TestAdapterDurableProgressRequiresExactAcknowledgedRevisionAndCustody":   0.357,
	"TestAdapterDurableRetryResumesAcknowledgedPrefixAndNewJobRedelivers":     0.591,
	"TestAdapterEncryptedWebhookProtocolTwoEndToEnd":                          0.858,
	"TestAdapterGeneratedQueriesBindOwningChain":                              0.38,
	"TestAdapterGeneratedSnapshotInsertBindsParentChain":                      0.313,
	"TestAdapterMoveGeneratedQueriesRejectForeignChain":                       0.411,
	"TestAdapterMultiTargetSync":                                              0.712,
	"TestAdapterOriginCustodyAWSAuthorityClasses":                             0.436,
	"TestAdapterOriginCustodyConcurrentAWSRegionalAliases":                    0.339,
	"TestAdapterOriginCustodyContinuesPastFirstCandidatePage":                 0.475,
	"TestAdapterOriginCustodyGuardsReserveAndPrepare":                         0.483,
	"TestAdapterOriginCustodyRechecksLeaseAfterBlockedMetadata":               2.728,
	"TestAdapterPausedTeardownStillScrubsAndErasesCredential":                 0.647,
	"TestAdapterPostgresAdditionRechecksAfterParentLockWait":                  0.573,
	"TestAdapterPostgresAdditionRechecksAuthorityAfterParentLockWait":         2.45,
	"TestAdapterPostgresAdoptionRechecksSessionAfterTargetLock":               0.663,
	"TestAdapterPostgresBlockedRetryHonorsParentShutdown":                     1.677,
	"TestAdapterPostgresPreparationDeadlineRollsBackThenQueuesRetry":          1.532,
	"TestAdapterPostgresReserveAndKeepRemoteRemovalShareTargetFirstFence":     0.68,
	"TestAdapterProductionAuthorityTimeoutRetriesButRevocationTerminates":     7.75,
	"TestAdapterProviderListWaitCannotResurrectKeepRemoteRemovedCustody":      0.333,
	"TestAdapterRateWaitPublishCannotConvergeNewSourceWithOldAcknowledgement": 0.432,
	"TestAdapterReauthTOTPMixedPolicy":                                        0.588,
	"TestAdapterReauthWebAuthnBindsFullEnvironmentSet":                        0.716,
	"TestAdapterReauthWindowExactBinding":                                     0.579,
	"TestAdapterRetireCredentialJobsBindsAdapterAndOwningChain":               0.371,
	"TestAdapterRuntimeDirectGeneratedQueriesBindOwningChain":                 0.353,
	"TestAdapterRuntimeGeneratedActivationScopeAndEnvironmentBridge":          0.4,
	"TestAdapterRuntimeGeneratedCredentialErasePreservesRetainedCustody":      0.747,
	"TestAdapterRuntimeGeneratedFinishJobMarksOnlyScopedMoveTargets":          0.393,
	"TestAdapterRuntimeGeneratedIndeterminateEffectsPreserveLiveCustody":      0.378,
	"TestAdapterRuntimeGeneratedJournalScopeAndLeaseRefusal":                  0.465,
	"TestAdapterSettlementMatchesStoredClaimIdentity":                         1.531,
	"TestAdapterStaleRefuseCannotDeleteNewGenerationReservation":              0.388,
	"TestAdapterTransientPreparationSQLFailureRollsBackAndRetries":            0.352,
	"TestAdapterUpdateTargetRoundTrip":                                        0.321,
	"TestAdapterVaultKVEndToEnd":                                              0.0,
	"TestAdapterWorkerLockCustodyTargetBindsLiveLeaseAndOwningChain":          0.365,
	"TestAllProjectsRules":                                                    0.536,
	"TestAllProjectsRulesBound":                                               0.953,
	"TestAllProjectsRulesBoundCountsNames":                                    0.53,
	"TestAllProjectsRulesBoundWire":                                           0.806,
	"TestAllProjectsRulesConcurrentLastProjectDeletes":                        0.803,
	"TestAllProjectsRulesCreateRacesLastProjectDelete":                        0.725,
	"TestAllProjectsRulesCreateRacesProjectCreate":                            1.211,
	"TestAllProjectsRulesFutureProjectsHoldNames":                             0.413,
	"TestAllProjectsRulesMoveWidening":                                        0.428,
	"TestAllProjectsRulesResolve":                                             0.344,
	"TestAllProjectsRulesWire":                                                0.679,
	"TestAllowedNetworksAuthentication":                                       1.49,
	"TestAllowedNetworksAuthority":                                            0.393,
	"TestAllowedNetworksCallerAddress":                                        0.399,
	"TestAllowedNetworksConcurrentChanges":                                    0.486,
	"TestAllowedNetworksFloodDoesNotBlockRevocation":                          0.458,
	"TestAllowedNetworksOverMCP":                                              0.807,
	"TestAllowedNetworksRefusalSummaryBounds":                                 3.553,
	"TestApprovalEdges":                                                       0.725,
	"TestApprovalExpiryBatches":                                               0.771,
	"TestApprovalExpiryRejectsExpiredAndReusedOwner":                          0.617,
	"TestApprovalExpirySchedulerTakeover":                                     1.66,
	"TestApprovalFenceSerializesTakeover":                                     0.438,
	"TestApprovalPolicyNames":                                                 0.399,
	"TestApprovalRequestListKeepsActiveRowsAndBoundsHistory":                  1.071,
	"TestApprovalTargetMovementInvalidation":                                  0.518,
	"TestApprovalVoteRetryAcrossNodes":                                        0.476,
	"TestApprovalsLifecycle":                                                  0.428,
	"TestArtifactClassAdmissionWire":                                          0.634,
	"TestAttemptBucketChargeOrder":                                            0.905,
	"TestAttemptBucketsClearOnSuccessAndIgnoreUnknown":                        1.042,
	"TestAuditActorPreparedMutationDisablesReuse":                             0.335,
	"TestAuditActorReturningMutation":                                         0.655,
	"TestAuditActorSQLiteReturningBeforeScan":                                 0.053,
	"TestAuditActorTransactionOwnersAreIndependent":                           2.485,
	"TestAuditActorTransactionReuse":                                          1.425,
	"TestAuditCollectorProductRehearsal":                                      0.0,
	"TestAuditCore":                                                           52.128,
	"TestAuditExemptionsNameOnlyRegisteredEvents":                             0.0,
	"TestAuditExportDoesNotTruncateAboveThePageCap":                           0.31,
	"TestAuditExportReceiptWire":                                              1.022,
	"TestAuditExportSessionRevocationWire":                                    0.641,
	"TestAuditRefusalEmitterWaitsForStagingWriter":                            1.295,
	"TestAuditRetentionConcurrentExportFailsExplicitly":                       0.324,
	"TestAuditRetentionDrainsMultipleBatches":                                 0.576,
	"TestAuditRetentionExpiry":                                                0.386,
	"TestAuditRetentionPolicyFailurePreventsDeletion":                         0.396,
	"TestAuditRetentionReceiptFailureRollsBack":                               0.385,
	"TestAuditRetentionRejectsUnprovedDelete":                                 0.382,
	"TestAuditRetentionSnapshotWaitsForPruneReceiptCommit":                    0.94,
	"TestAuthenticationRefusalWireCompatibility":                              1.633,
	"TestAuthenticationRefusalWireUnconfirmedAccounting":                      1.24,
	"TestAuthorizeNeverReadsOrigins":                                          0.02,
	"TestAuthorizeReadsNarrowedGrants":                                        0.404,
	"TestAutomationPreviewLifecycle":                                          0.836,
	"TestBackupRestoreDrillHybridPostgres":                                    4.671,
	"TestBackupRestoreDrillHybridSQLite":                                      0.947,
	"TestBackupRestoreDrillPostgres":                                          4.964,
	"TestBackupRestoreDrillSQLite":                                            1.233,
	"TestBatchedListReadsMatchTheirPerRowReads":                               0.649,
	"TestBreakGlassGrant":                                                     0.366,
	"TestBreakGlassGrantHasNoNetworkRoute":                                    0.0,
	"TestBreakGlassHasNoNetworkRoute":                                         0.0,
	"TestBreakGlassResetFactors":                                              0.899,
	"TestBreakGlassRevokeAllSessions":                                         0.731,
	"TestBrowserFederationPreservesTheArtifact":                               0.826,
	"TestBrowserLoginMintsACSRFBoundSession":                                  0.599,
	"TestBulkWritesChargeTheDefaultBudgetBySize":                              1.253,
	"TestCLIAccessReauthHandoff":                                              0.723,
	"TestCLIAdapterReauthHandoff":                                             0.663,
	"TestCLIDisclosureHandoffPasskeyBinding":                                  0.635,
	"TestCLIDisclosureReauthHandoff":                                          0.882,
	"TestCLIHandoffPreservesProviderAssuranceWithLocalFactor":                 1.039,
	"TestCLIHandoffRechecksEnrolledFactor":                                    3.129,
	"TestCLILocalPasswordRequiresEnrolledFactor":                              1.064,
	"TestCLILocalPasswordWithPasskeyUsesBrowser":                              0.766,
	"TestCLILoginApprovalRevocation":                                          0.786,
	"TestCLILoginDevice":                                                      0.664,
	"TestCLILoginDeviceWireAdmission":                                         0.724,
	"TestCLILoginDoesNotDelegateCredentialEstablishment":                      2.026,
	"TestCLILoginExpiryAndConcurrentDevice":                                   0.66,
	"TestCLILoginFailureAudit":                                                0.654,
	"TestCLILoginFederated":                                                   0.436,
	"TestCLILoginLoopback":                                                    0.699,
	"TestCLILoginPasskey":                                                     0.683,
	"TestCLILoginRuntimeRecovery":                                             0.615,
	"TestCLILoginSAML":                                                        0.823,
	"TestCLILoginSuccessAudit":                                                1.131,
	"TestCLIMintReauthHandoff":                                                0.705,
	"TestCLIMintReauthHandoffTwoZeroWindowEnvironments":                       0.715,
	"TestCLISocialProviderAcceptance":                                         0.379,
	"TestCLISystemCARealAuthorizationConsumer":                                1.268,
	"TestCORSRequestsIssueNoAllowlistQueriesAfterSnapshot":                    0.038,
	"TestCacheDeclarationFindingsChecksExternalTestPackages":                  0.0,
	"TestCallbackAdmission":                                                   17.69,
	"TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded":                   0.39,
	"TestCataloguePresenceListAndDefinitions":                                 0.457,
	"TestCatalogueRevalidation":                                               0.459,
	"TestChromeIdentityOrg":                                                   0.457,
	"TestChromeIdentityProject":                                               0.43,
	"TestChromeIdentityWire":                                                  0.951,
	"TestClaim":                                                               3.013,
	"TestClaimOIDCAssurance":                                                  0.451,
	"TestComposeCLIDeliveryPostgres":                                          0.808,
	"TestComposeCLIDeliverySQLite":                                            1.065,
	"TestComposeCLIReconcile":                                                 1.628,
	"TestComposeCLIReconcilePostgres":                                         0.904,
	"TestComposeCLIRenderAndDoctor":                                           0.993,
	"TestComposeCLISyncApplyPendingRetry":                                     0.825,
	"TestComposeCLISyncBlastRadius":                                           1.005,
	"TestComposeCLISyncRematerializesWipedRuntime":                            0.783,
	"TestComposeOfflineRecoveryPostgres":                                      7.451,
	"TestComposeOfflineRecoverySQLite":                                        21.734,
	"TestConcurrentApprovalVotes":                                             0.414,
	"TestConcurrentCeremoniesSupersede":                                       0.637,
	"TestConfigFenceCost":                                                     6.89,
	"TestConfigFencePrecedesFederatedValidation":                              0.579,
	"TestConfigFenceReadFailureStaysUnavailable":                              0.664,
	"TestConfigFenceRefusesStaleRuntimes":                                     0.939,
	"TestConfigFenceUnderConcurrentCommit":                                    0.848,
	"TestConfiguredCatalogueLimits":                                           0.489,
	"TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting":               1.98,
	"TestContainmentAndPrivacyBothRequired":                                   0.861,
	"TestContainmentBetweenLoginReadAndWriteMintsNothing":                     0.991,
	"TestContainmentBetweenRecoveryReadAndWriteRefuses":                       0.857,
	"TestContainmentConsumesOutstandingAuthorities":                           1.089,
	"TestContainmentHidesEachAuthoritySource":                                 0.352,
	"TestContainmentHidesThePersonalOwnerFallback":                            1.083,
	"TestContainmentLookupsRefuseWithoutTheGenerationGate":                    0.718,
	"TestContainmentNetworkResetStillRefusesInstanceCapabilityHolder":         0.752,
	"TestContainmentNetworkResetSucceedsForOrgScopedCaller":                   0.743,
	"TestContainmentRacingResetMintsAnEstablishableAuthority":                 0.811,
	"TestContainmentRecoveryLookupServesResetAndEstablishmentOnly":            0.98,
	"TestContainmentRefusesEveryAuthorityAndReleaseNeverRevivesASession":      1.178,
	"TestContainmentReleaseNeverRevivesDelegationsOrSessions":                 0.855,
	"TestContainmentSurvivesRestore":                                          5.431,
	"TestContainmentSweepsAuthoritiesOfARestrictedPrincipal":                  0.672,
	"TestContractFormulasMatchTheOperationRegistry":                           0.0,
	"TestContractSecuredOperationsTakeAnArtifact":                             0.0,
	"TestCopyCommitsEachDestinationSeparately":                                0.413,
	"TestCopyFindingCapRefusesBeforeWriting":                                  0.508,
	"TestCopyRechecksStorageInTheDestinationTransaction":                      0.532,
	"TestCopyRefusesADestinationProtectedAfterItWasChecked":                   0.349,
	"TestCopyRefusesADestinationWhoseProtectionFlippedAfterItWasChecked":      0.433,
	"TestCopyRefusesAPartialKeyGroupBeforeWriting":                            0.544,
	"TestCopyRefusesForEveryDestinationBeforeWriting":                         0.357,
	"TestCopyRunsUnderOneDeadline":                                            0.412,
	"TestCopySourceTakesTheCeremony":                                          0.56,
	"TestCopyStoragePreflightCountsTheParameterContract":                      0.471,
	"TestCopyStoragePreflightJudgesTheNetChange":                              0.622,
	"TestCopyStoragePreflightRunsInCommitOrder":                               0.525,
	"TestCredentialEstablishCLIPolicyRefusal":                                 0.9,
	"TestCredentialEstablishIgnoresInertLocalProof":                           0.978,
	"TestCredentialEstablishInertPasswordCannotAuthorizeTOTP":                 1.026,
	"TestCredentialEstablishPasskeyAndPurposeWalls":                           0.82,
	"TestCredentialEstablishPasswordAndRecovery":                              1.664,
	"TestCredentialEstablishProviderRevocation":                               0.963,
	"TestCredentialEstablishStagedPasskeyExpires":                             0.746,
	"TestCredentialEstablishTOTPAndExpiry":                                    1.36,
	"TestCredentialEstablishTOTPIdentityAndPasskeyFloor":                      0.975,
	"TestCredentialEstablishTOTPSAMLLink":                                     0.778,
	"TestCredentialEstablishWrongIdentityAndLivePrecondition":                 0.763,
	"TestCredentialResetConcurrentDeveloperMint":                              0.719,
	"TestCredentialResetFootprintOrgA":                                        0.691,
	"TestCredentialResetFootprintOrgB":                                        0.626,
	"TestCredentialResetMFAMandatory":                                         0.494,
	"TestCredentialResetNetwork":                                              0.84,
	"TestCredentialResetTerminallyRevokesDeveloperCustody":                    1.728,
	"TestDEKCLICompletesRotation":                                             0.919,
	"TestDefinitions":                                                         0.934,
	"TestDefinitionsApplyAttributionKeepsKeySelectors":                        0.433,
	"TestDefinitionsApplyDeletingEveryEnvironmentWidens":                      0.313,
	"TestDefinitionsApplyEnvironmentChangesWidenTogether":                     0.456,
	"TestDefinitionsApplyEnvironmentDeleteAndRenameNarrows":                   0.423,
	"TestDefinitionsApplyEnvironmentDeleteLiveRows":                           0.441,
	"TestDefinitionsApplyEnvironmentDeleteWidening":                           0.326,
	"TestDefinitionsApplyEnvironmentNameWidening":                             0.391,
	"TestDefinitionsApplyGatesEachMachineOnce":                                0.423,
	"TestDefinitionsApplyIndependentWidenings":                                0.539,
	"TestDefinitionsApplyMoveIntoCreatedEnvironmentWidens":                    0.571,
	"TestDefinitionsApplyMoveIntoDeletedEnvironmentGainsNothing":              0.339,
	"TestDefinitionsApplySeveralMovesRefuseAsAPlan":                           0.37,
	"TestDefinitionsPlanAcceptsAStoredDirectionControl":                       0.387,
	"TestDefinitionsProjectDeletion":                                          0.36,
	"TestDeliveryAcknowledgedKeysAreRecorded":                                 0.359,
	"TestDeliveryAuthorizationMovementInvalidatesCursor":                      0.411,
	"TestDeliveryChangeTokenTracksTheManifest":                                0.059,
	"TestDeliveryConfigOnlyProjection":                                        0.368,
	"TestDeliveryCredentialExpiryIsFiniteOrAbsent":                            0.413,
	"TestDeliveryCursorFalsification":                                         0.444,
	"TestDeliveryCursorRoundTrip":                                             0.354,
	"TestDeliveryDeliversValuesUnderAuthority":                                0.383,
	"TestDeliveryOmitsSnapshotReceipts":                                       0.4,
	"TestDeliveryPinnedCurrentBecomingHistoricalInvalidatesCursor":            0.498,
	"TestDeliveryPinnedNonCurrentRequiresRevealHistory":                       0.459,
	"TestDeliveryTargetLifecycle":                                             0.425,
	"TestDeliveryTargetListIsolation":                                         0.459,
	"TestDeliveryTargetQuotaNoticeAcrossEnvironments":                         0.801,
	"TestDeliveryTargetRefusals":                                              0.766,
	"TestDeliveryTargetUniformNotFound":                                       0.446,
	"TestDeliveryUnauthorizedIsIndistinguishable":                             0.478,
	"TestDemoFlow": 2.733,
	"TestDeveloperAccountRestrictionCannotBeReversedByRelease":                    0.726,
	"TestDeveloperConcurrentDisclosureAndRevocation":                              0.624,
	"TestDeveloperConcurrentMintCannotExceedInstanceCap":                          0.876,
	"TestDeveloperCredentialCurrentAuthorityAndExpiry":                            0.776,
	"TestDeveloperCredentialListKeepsLiveRowsAndBoundsHistory":                    0.906,
	"TestDeveloperCredentialMintRefusalParity":                                    0.322,
	"TestDeveloperCredentialPasskeyMintAndClosedDelivery":                         0.686,
	"TestDeveloperDeliveryReadsTheAuthoritysOrgGrants":                            0.338,
	"TestDeveloperForeignScopeRefusalParity":                                      0.401,
	"TestDeveloperLifetimeCeilingReadRequiresOnlyEnvironmentRead":                 0.721,
	"TestDeveloperLogoutAndExplicitSessionRevocation":                             0.699,
	"TestDeveloperNarrowKeyRuleCannotConsentToFutureKeys":                         0.636,
	"TestDeveloperProtectionIsTerminalAndEnvironmentScoped":                       0.811,
	"TestDeveloperProviderRevocationSurvivesParentLogout":                         0.889,
	"TestDeveloperSCIMAccessLossIsTerminalAndOrgScoped":                           0.458,
	"TestDeveloperUnknownCredentialFloodBoundsDurableRefusals":                    0.484,
	"TestDeveloperWholeEnvironmentRulesAndTerminalAuthorityLoss":                  0.616,
	"TestDeveloperZeroWindowRequiresPasskeyAtOpeningAndMint":                      0.648,
	"TestDisabledRuleListsAndRevokes":                                             0.426,
	"TestDocumentRemoteOriginsRequireLiveDirectoryProof":                          0.396,
	"TestDynamicMintCheckedTTL":                                                   0.377,
	"TestDynamicRenewalAmbiguityAndOptIn":                                         0.426,
	"TestDynamicRenewalCeiling":                                                   0.498,
	"TestDynamicRenewalCheckedTTL":                                                0.361,
	"TestDynamicRenewalClaimFence":                                                0.443,
	"TestDynamicRenewalConcurrentCeilings":                                        0.389,
	"TestDynamicRenewalRealPostgresValidity":                                      0.646,
	"TestDynamicRenewalRetryAndAuthorization":                                     0.47,
	"TestDynamicRuntimeGeneratedFenceAndSubsecondDeadline":                        0.542,
	"TestDynamicTTLCorruptCeilingStillCleansUp":                                   1.613,
	"TestDynamicTTLCorruptQueuedRenewal":                                          0.386,
	"TestDynamicTTLCorruptUnknownRenewalWithoutCredential":                        0.435,
	"TestDynamicTTLLargestAndNormalLifetimes":                                     0.423,
	"TestDynamicTTLOmittedCorruptCeiling":                                         0.354,
	"TestElevationHonoursTheEnvironmentsOwnWindow":                                0.068,
	"TestEmailInvitations":                                                        0.861,
	"TestEmailLoginCanonicalThrottle":                                             0.764,
	"TestEnrolmentGateCredentialInventory":                                        1.043,
	"TestEnvironmentDeleteCertificates":                                           0.419,
	"TestEnvironmentDeleteLiveLease":                                              0.429,
	"TestEnvironmentDeleteOrphanConfigureFence":                                   0.322,
	"TestEnvironmentDeleteRefusalRollsBackCertificatePurge":                       0.404,
	"TestEnvironmentDeleteRefusalTruncates":                                       0.338,
	"TestEnvironmentDeleteReportsEveryBlockingKind":                               0.366,
	"TestEnvironmentDeleteWideningExceptRules":                                    0.409,
	"TestEnvironmentDeleteWideningShapes":                                         0.516,
	"TestEnvironmentDeletionReleasesOnlyScopedGrants":                             0.45,
	"TestEnvironmentNameWideningGatesMachines":                                    0.563,
	"TestEnvironmentNameWideningGatesMachinesOnOneDecision":                       0.457,
	"TestEnvironmentNameWideningGatesMixedDisclosureClasses":                      0.425,
	"TestEnvironmentNameWideningMachineGateNeedsSteppedUpInstanceAuthority":       0.418,
	"TestEnvironmentNameWideningMachinesWithoutSecretPlaintext":                   0.436,
	"TestEnvironmentNameWideningRefusesHistoricalPlaintextOnCreate":               0.454,
	"TestEnvironmentNamesWidenRules":                                              0.454,
	"TestEnvironmentParametersDeliveryAndHistory":                                 0.539,
	"TestEnvironmentRenameConfirmNeedsSteppedUpInstanceAuthority":                 0.528,
	"TestEnvironmentRenameConfirmsManageAccessGain":                               0.295,
	"TestEnvironmentRenameWideningKeepsKeySelectors":                              0.329,
	"TestEveryRouteIsConfinedByOpenAPIOrPinnedAsOperational":                      0.0,
	"TestExportAfterInterruptedExportPostgres":                                    9.793,
	"TestExportAfterInterruptedExportSQLite":                                      1.727,
	"TestExportAuditSeparatesPublicParametersFromSecretDisclosure":                0.379,
	"TestExternalAWSCallTypedErrorsAndPrivacy":                                    0.023,
	"TestFailedLoginWithDeadCookieKeepsDedicatedOwnershipAndNoProse":              1.095,
	"TestFederatedSignup":                                                         1.808,
	"TestFederatedSignupLandings":                                                 1.27,
	"TestFederatedSignupOneQueryPath":                                             0.987,
	"TestFederatedSignupRetryRefundsCharge":                                       1.113,
	"TestFederationAgainstEachIssuerType":                                         0.986,
	"TestFederationBindingImmutability":                                           0.499,
	"TestFederationBindingIsListedWithItsIdentity":                                0.457,
	"TestFederationCABundleCannotChangeMidFlight":                                 0.158,
	"TestFederationCABundleRoundTrip":                                             0.457,
	"TestFederationClaimTypeIsNotFolded":                                          0.225,
	"TestFederationDedicatedRefusalIsNotDuplicated":                               1.033,
	"TestFederationEditUndoneMidFlightIsRefused":                                  0.381,
	"TestFederationIssuerDeleteGuard":                                             0.442,
	"TestFederationIssuerGrammarRefusesNonIssuerURLs":                             0.168,
	"TestFederationIssuerPolicyCannotGoStale":                                     0.145,
	"TestFederationJWKSStalenessBound":                                            0.528,
	"TestFederationKeySourceChangeEndsCachedTrust":                                2.492,
	"TestFederationKeySourceRoundTrip":                                            0.423,
	"TestFederationOutageDoesNotSerializeIssuers":                                 0.323,
	"TestFederationPinsNestedKubernetesUID":                                       0.173,
	"TestFederationRefusesPlaintextJWKS":                                          0.543,
	"TestFederationRefusesPullRequestEvents":                                      0.441,
	"TestFederationRequiresImmutableIdentifiers":                                  0.514,
	"TestFederationRestorePredicate":                                              0.397,
	"TestFederationStaticJWKS":                                                    0.495,
	"TestFederationTokenAgeCannotExpireMidFlight":                                 0.613,
	"TestFederationTokenCaps":                                                     0.22,
	"TestFederationUnknownKIDRefreshIsRateLimited":                                0.489,
	"TestFileSyncCLIPostgres":                                                     2.296,
	"TestFileSyncCLISQLite":                                                       1.891,
	"TestFileTargetLifecycle":                                                     0.396,
	"TestFileTargetListKeepsSelectionsSeparate":                                   0.49,
	"TestFixturePythonEnrolledLoginAgainstCurrentServer":                          0.63,
	"TestForgedIdentifierCannotShareAnotherBucket":                                0.925,
	"TestForgejoRealLifecycle":                                                    0.0,
	"TestFormulaMatrix":                                                           2.011,
	"TestFrozenGeneratedClientAgainstCurrentServer":                               0.0,
	"TestFullRecoveryOrderOnLiveData":                                             0.326,
	"TestGeneratedIntegerWritesPreserveEngineRange":                               0.298,
	"TestGenerationRevocationRetiresApprovedWorkspaceProof":                       0.339,
	"TestGitLabActivationUsesExactConfiguredAndLedgerScope":                       0.674,
	"TestGitLabConfiguredMoveScopeConflicts":                                      0.659,
	"TestGitLabMovesRejectFlagChangesAndPreservePendingState":                     0.295,
	"TestGitLabOriginMoveScopesSurviveResume":                                     0.405,
	"TestGitLabPendingReservationUsesExactDestinationScope":                       0.887,
	"TestGitLabRealLifecycle":                                                     0.0,
	"TestGitLabScopeRepairMoveCanCancelThenExplicitlyResume":                      0.483,
	"TestGitLabTargetMovesScopeClaimsAndResume":                                   0.399,
	"TestGrantAuthority":                                                          0.397,
	"TestGrantDedup":                                                              0.297,
	"TestGrantLifecycleEvents":                                                    0.391,
	"TestGrantPerOrgCap":                                                          0.404,
	"TestGrantRevokeReleasesOneOrigin":                                            0.291,
	"TestGrantTargetFootprint":                                                    0.534,
	"TestGrantsInOrgMatchesTheFullRead":                                           0.409,
	"TestHeldBucketRefusalIsUniformAndDoesNotRenew":                               0.748,
	"TestHistoricalRecoveryAtAllProjectsSchemaReadsAsCurrent":                     0.417,
	"TestHistoricalRecoveryBeforeAllProjectsPostgres":                             0.455,
	"TestHistoricalRecoveryBeforeAllProjectsSQLite":                               0.543,
	"TestHistoricalRecoveryBeforeContainmentPostgres":                             0.43,
	"TestHistoricalRecoveryBeforeContainmentSQLite":                               0.453,
	"TestHistoryPageCostDoesNotGrowWithPageSize":                                  0.105,
	"TestHistoryPagingIsContiguous":                                               0.456,
	"TestHumanRequestAdmissionPrecedesProtectedWork":                              0.331,
	"TestIncidentAbsencePredicatesAuthorizeFirst":                                 0.355,
	"TestIncidentAccountContainBlocksAFootprintMovedToAnotherOrg":                 0.415,
	"TestIncidentAccountContainReadsOnlyItsOwnDelegations":                        0.375,
	"TestIncidentAccountContainRefusesAnotherAccount":                             0.414,
	"TestIncidentAccountContainRefusesForeignAndMissingPrincipalsAlike":           0.377,
	"TestIncidentAccountContainRunsUnderTheTransactionsContext":                   0.412,
	"TestIncidentAccountIncidentLeavesAnotherAuthoritysDelegation":                0.41,
	"TestIncidentAdapterScope":                                                    0.535,
	"TestIncidentAdapterWorkBlockedWithoutInspect":                                0.423,
	"TestIncidentAdapterWorkIsBounded":                                            1.093,
	"TestIncidentAttestOnlyWhatHikyoCannotObserve":                                0.541,
	"TestIncidentAttestRefusesARotationHaltEnumerationCut":                        0.409,
	"TestIncidentAuditTrail":                                                      0.384,
	"TestIncidentAuthorizationRefusals":                                           0.432,
	"TestIncidentBlockedForLimitedResponder":                                      0.397,
	"TestIncidentCLIExercise":                                                     0.466,
	"TestIncidentCapabilityLostAfterItsSourceRead":                                0.529,
	"TestIncidentCapabilityLostBeforeItsSourceRead":                               0.396,
	"TestIncidentCleanCloseNeedsEveryObservableItemConfirmed":                     0.349,
	"TestIncidentCleanCloseRefusedWhenOnlyABlockedItemIsOpen":                     0.373,
	"TestIncidentCloseHandsAHeldPrincipalToTheOtherOpenHolder":                    0.61,
	"TestIncidentCloseRefusesWhileItHoldsAContainedPrincipal":                     0.376,
	"TestIncidentCloseResiduals":                                                  0.357,
	"TestIncidentConcurrentReleasesSpendOneProofOnce":                             0.923,
	"TestIncidentContainAloneEndsTheAccountsSessionsAndDelegations":               0.337,
	"TestIncidentContainBlocksAnInstanceCapabilityAccount":                        0.345,
	"TestIncidentContainBlocksAnOrgResponderOnAMemberOfSeveralOrgs":               0.381,
	"TestIncidentContainRefusesAMemberOutsideTheIncidentOrg":                      0.41,
	"TestIncidentContainedAccountRefusesFederatedClaim":                           0.486,
	"TestIncidentContainedAccountRefusesRecoveryCodeEstablishment":                0.698,
	"TestIncidentContainedAuthorityRotationHaltsAtTheExecutorGate":                0.389,
	"TestIncidentDelegationListing":                                               0.503,
	"TestIncidentDeveloperRevokeEventLandsInItsOwnersTrail":                       0.408,
	"TestIncidentDeveloperRevokeReadsOnlyItsOwnRow":                               0.309,
	"TestIncidentDeveloperRevokeRecordsOneEventPerRow":                            0.467,
	"TestIncidentDeveloperRevokeRefusesAProjectDelegationWithoutManageIdentities": 0.425,
	"TestIncidentDeveloperRevokeRefusesAnotherPlacement":                          0.36,
	"TestIncidentDeveloperRevokeRunsUnderTheTransactionsContext":                  0.414,
	"TestIncidentEnumeratesAccountScope":                                          0.409,
	"TestIncidentEnumeratesFactorsAndRulesAsCensus":                               0.381,
	"TestIncidentEnumeratesOrgAndProjectScope":                                    0.329,
	"TestIncidentEnumerationIsBoundedByTheLookupBudget":                           0.391,
	"TestIncidentFailedScrubAndStoredOrphansStayOpenUntilAttested":                0.349,
	"TestIncidentHandoverDoesNotCarryEvidenceFromAnEarlierEpisode":                0.636,
	"TestIncidentHandoverNeedsAnEstablishmentWhileTheReceiverHolds":               0.561,
	"TestIncidentInstanceAccountIncidentListsAndHaltsRotations":                   0.859,
	"TestIncidentInvitationOwnerBlocksWhenTheOrgGrantIsLost":                      0.435,
	"TestIncidentInvitationOwnerBlocksWhenTheRevokeGrantIsLost":                   0.391,
	"TestIncidentInvitationRevokeNotFoundWhileItStillExists":                      0.384,
	"TestIncidentItemViewsMarkTheHeldContainment":                                 0.442,
	"TestIncidentLeaseAndTargetOwnersSettleAPlacementDeletedAfterThePreflight":    4.438,
	"TestIncidentLeaseAndTargetOwnersSettleAProjectDeletedBeforeThePreflight":     0.844,
	"TestIncidentLeaseOwnerBlocksWhenTheGrantIsLostAtEachStep":                    1.168,
	"TestIncidentLeaseOwnerBlocksWhenTheOrgGrantIsLostAtTheProbe":                 0.355,
	"TestIncidentLedgerRejectsOutsideTheClosedVocabulary":                         0.399,
	"TestIncidentListingsSkipDisabledRotationsAndExpiredDelegations":              0.441,
	"TestIncidentListsAdapterMovesAndScrubs":                                      0.438,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheOrgGrantIsLost":               0.347,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheRevokeGrantIsLost":            0.362,
	"TestIncidentMachineCredentialOwnerConfirmsWhenTheProjectIsDeleted":           0.459,
	"TestIncidentMachineCredentialOwnerSettlesAProjectDeletedBeforeThePreflight":  0.849,
	"TestIncidentMachineCredentialReaderIsBoundToItsProject":                      0.296,
	"TestIncidentNonTerminalLeaseListing":                                         0.394,
	"TestIncidentOfADeletedOrgOpensUnderInstanceAuthorityOnly":                    0.354,
	"TestIncidentOpenAuthorityLostBeforeTheWrite":                                 0.392,
	"TestIncidentOpenIsIdempotent":                                                0.373,
	"TestIncidentOrgClosesWithARestrictedMembersItemsAsResiduals":                 0.466,
	"TestIncidentOrgContainBlocksARestrictedMemberBeyondTheResponder":             0.813,
	"TestIncidentOrgContainConfirmsARestrictedMemberWithoutItsRowLock":            0.753,
	"TestIncidentOrgContainRefusesAnAccountTheIncidentDoesNotSelect":              0.544,
	"TestIncidentOrgContainResumesOnAContainedMember":                             0.424,
	"TestIncidentOrgEnumerationChargesSixLookupsPerMember":                        0.387,
	"TestIncidentOrgHaltsAnAlreadyContainedMembersRotation":                       1.133,
	"TestIncidentOrgHaltsOnlyItsOwnRotationOfAMemberItCannotContain":              0.716,
	"TestIncidentOrgLeavesOtherOrgsContainedMembersRotations":                     0.591,
	"TestIncidentOrgListsAndHaltsSelectedMembersRotations":                        0.394,
	"TestIncidentOrgMemberExistsMatchesTheOrgListingInOneQuery":                   0.363,
	"TestIncidentOrgOpenSkipsAContainedMemberPrivacyRestricted":                   0.341,
	"TestIncidentOrgOpenSkipsAnAlreadyContainedMember":                            0.453,
	"TestIncidentOrgOwnersLeaveARestrictedMemberUntouched":                        0.956,
	"TestIncidentOrgOwnersRefuseAMemberTheIncidentDoesNotSelect":                  1.314,
	"TestIncidentOrgReopenAddsAContainedMembersMissingRotation":                   0.374,
	"TestIncidentOrgReopenAddsNoItemForAMemberItContained":                        0.44,
	"TestIncidentOrgResumeConfirmsARestrictedMembersHaltByAnEarlierIncident":      0.422,
	"TestIncidentOrgResumeConfirmsWorkDoneBeforeAPrivacyRestriction":              1.049,
	"TestIncidentOrgRotationHaltRefusesANonMemberAlreadyHalted":                   1.27,
	"TestIncidentOrgRotationHaltRefusesAnAuthorityTheIncidentDoesNotSelect":       0.332,
	"TestIncidentOrgSessionItemIsInvalid":                                         0.367,
	"TestIncidentOrgTruncationNamesEveryUnreachedMember":                          0.552,
	"TestIncidentOrgTruncationTailNamesOnlyWhatTheListingNames":                   0.925,
	"TestIncidentOrgTruncationTailSkipsAContainedMemberAlreadyListed":             0.428,
	"TestIncidentOrgWithAContainedMembersRotationCloses":                          0.862,
	"TestIncidentOrgsHaveTheirOwnSlot":                                            0.394,
	"TestIncidentOwnerAdapterTargetPause":                                         0.387,
	"TestIncidentOwnerEmailInvitation":                                            0.399,
	"TestIncidentOwnerHaltsRotationsAndReleaseNeverResumes":                       0.462,
	"TestIncidentOwnerLease":                                                      0.339,
	"TestIncidentOwnerLeaseConfirmsOnlyWhenGoneFromTheInstance":                   0.418,
	"TestIncidentOwnerMachineCredential":                                          0.346,
	"TestIncidentOwnerRefusesAnItemOutsideTheIncidentOrg":                         0.403,
	"TestIncidentOwnerRefusesLastManager":                                         0.392,
	"TestIncidentOwnerRefusesSelfContainment":                                     0.409,
	"TestIncidentOwnerSCIMCredential":                                             0.456,
	"TestIncidentOwnerTargetConfirmsOnlyWhenGoneFromTheInstance":                  0.456,
	"TestIncidentOwnersConfirmAnAbsentObjectAtAGoneScope":                         0.348,
	"TestIncidentOwnersContainAccountEndToEnd":                                    0.426,
	"TestIncidentOwnersKeepAnObjectOfAnotherOrgLive":                              0.427,
	"TestIncidentOwnersRefuseAnIncidentClosedUnderThem":                           0.326,
	"TestIncidentOwnersRevokeConfirmsAmongManyLiveDelegations":                    0.513,
	"TestIncidentProjectScopeListsNoRotation":                                     0.438,
	"TestIncidentReadsOnlyTheRowsItAsksAbout":                                     0.116,
	"TestIncidentRefusedCloseDoesNotHandOver":                                     0.488,
	"TestIncidentRefusedCloseRollsBackAPartialHandover":                           0.477,
	"TestIncidentRefusedReleaseRelistsOnlyWhileTheIncidentHoldsTheTarget":         1.273,
	"TestIncidentReleaseAcceptsARealResetEstablishment":                           0.572,
	"TestIncidentReleaseCountsOnlyAnEstablishmentAfterContainment":                0.587,
	"TestIncidentReleaseCutDoesNotCoverAnIdentityLinkedAfterIt":                   0.438,
	"TestIncidentReleaseCutDoesNotStandInForAListedIdentity":                      0.423,
	"TestIncidentReleaseDoesNotNameAnUnreadableOtherIncident":                     0.419,
	"TestIncidentReleaseEvidenceDoesNotSurviveARecontainment":                     0.522,
	"TestIncidentReleaseIgnoresAClockAheadEstablishmentBeforeContainment":         0.494,
	"TestIncidentReleaseIgnoresAnOtherIncidentWhoseContainItemIsNotDone":          0.409,
	"TestIncidentReleaseKeepsContainmentsOrgBound":                                0.409,
	"TestIncidentReleaseNamesAnInstanceScopeHolderOnlyToAnInstanceCaller":         0.468,
	"TestIncidentReleaseNamesTheOtherHolderOnlyToACallerWhoCanReadIt":             0.634,
	"TestIncidentReleaseNeedsAFreshProof":                                         0.741,
	"TestIncidentReleaseNeedsEstablishmentForAPasswordAccount":                    0.451,
	"TestIncidentReleaseOnAClosedIncidentSaysSo":                                  0.433,
	"TestIncidentReleaseOrgIncidentWaitsForIdentityAttestation":                   0.404,
	"TestIncidentReleaseOverHTTPWithAValidProof":                                  0.7,
	"TestIncidentReleaseRefusesANonContainingIncident":                            0.456,
	"TestIncidentReleaseRefusesARealClockAheadEstablishmentBeforeContainment":     0.542,
	"TestIncidentReleaseRefusesAResponderWithNoProofCredentialOverHTTP":           0.604,
	"TestIncidentReleaseRefusesAnAccountWithNothingToReplace":                     0.435,
	"TestIncidentReleaseRefusesAnInstanceCapabilityTarget":                        0.461,
	"TestIncidentReleaseRefusesWhileTheContainmentItemIsOpen":                     0.464,
	"TestIncidentReleaseRequiresEstablishmentOrAttestation":                       0.596,
	"TestIncidentReleaseTruncationIsKeyedPerMember":                               0.454,
	"TestIncidentReleaseUnattestedCutHoldsEvenWhenEveryIdentityIsAttested":        0.396,
	"TestIncidentReleaseWaitsForAnotherOpenIncidentHoldingThePrincipal":           0.413,
	"TestIncidentReopenAfterFootprintGrowth":                                      0.308,
	"TestIncidentReopenAfterFootprintShrink":                                      0.4,
	"TestIncidentResumeAfterCrashBetweenOwnerCommitAndLedgerUpdate":               0.446,
	"TestIncidentResumeAfterProcessCrash":                                         0.399,
	"TestIncidentResumeNeedsAFreshProof":                                          0.629,
	"TestIncidentResumeOverHTTPWithAValidProof":                                   0.68,
	"TestIncidentResumeReadsEveryPageOfOpenItems":                                 0.996,
	"TestIncidentResumeRefusesAChangedOpenSetWithoutSpendingTheProof":             0.607,
	"TestIncidentResumeRefusesAResponderWithNoProofCredential":                    0.7,
	"TestIncidentResumeRefusesAnEmptyDigestBeforeSpendingAnything":                0.615,
	"TestIncidentResumeRunsOnlyOpenItemsAndOnlyConfirmedIsDone":                   0.328,
	"TestIncidentResumeRunsOnlyTheCheckedSnapshot":                                0.636,
	"TestIncidentRotationHaltBlocksARotationInTheSelfConfigOrg":                   0.421,
	"TestIncidentRotationHaltConfirmsADeletedRotation":                            0.349,
	"TestIncidentRotationHaltConfirmsARotationWhoseEnvironmentIsGone":             0.504,
	"TestIncidentRotationHaltConfirmsARotationWhoseOrgIsGone":                     0.399,
	"TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance":                 0.346,
	"TestIncidentRotationHaltNegativeControls":                                    0.451,
	"TestIncidentRotationHaltNeverRewritesAHalt":                                  0.419,
	"TestIncidentRotationHaltRefusesAProjectOrAdapterIncident":                    0.468,
	"TestIncidentRotationHaltRunsUnderTheTransactionsContext":                     0.423,
	"TestIncidentRotationListingIsBoundedByTheLookupBudget":                       7.043,
	"TestIncidentRotationViewGoneAndUnreadable":                                   0.424,
	"TestIncidentSCIMCredentialReaderIsBoundToItsOrg":                             0.429,
	"TestIncidentSCIMOwnerBlocksWhenTheOrgGrantIsLost":                            0.829,
	"TestIncidentSCIMOwnerBlocksWhenTheRevokeGrantIsLost":                         0.458,
	"TestIncidentSCIMOwnerWritesOnlyTheRevocationEvent":                           0.388,
	"TestIncidentSessionOwnerConfirmsOnlyWhenTheReReadDropsTheSession":            0.394,
	"TestIncidentSessionOwnerEndsTheSessionsDelegationsAndRecordsItsEvent":        0.421,
	"TestIncidentSessionOwnerLeavesAnotherPrincipalsSessionLive":                  0.42,
	"TestIncidentSessionOwnerRecordsTheWorkspaceRevocationEvent":                  0.376,
	"TestIncidentSessionRevokeAppliesTheAccountsCurrentFootprint":                 1.574,
	"TestIncidentSessionRevokeRunsUnderTheTransactionsContext":                    0.465,
	"TestIncidentStaleContainItemDoesNotContainAReleasedAccount":                  0.44,
	"TestIncidentTargetCannotAttestItsOwnIncident":                                0.411,
	"TestIncidentTargetOwnerDoesNotConfirmATargetThePauseCannotReach":             0.413,
	"TestIncidentTenantOwnersRefuseAnItemOfAnotherOrg":                            0.328,
	"TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone":                          0.381,
	"TestIncidentTenantOwnersSettleAnOrgDeletedBeforeTheReRead":                   3.905,
	"TestIncidentUnconfirmedOwnerNeverWritesDone":                                 0.321,
	"TestIncidentWireLifecycle":                                                   0.479,
	"TestIncidentWireRefusalsAreUniformAcrossTenants":                             0.656,
	"TestIncidentWireRefusedReopenedAndResidualShapes":                            0.344,
	"TestIncidentWireRefusesOtherArtifactsAndWeakSessions":                        0.507,
	"TestInstallProfileOfANewDatabase":                                            2.105,
	"TestInstanceAuditWire":                                                       0.885,
	"TestInstanceConnectionCredentialEndToEnd":                                    1.02,
	"TestInstanceConnectionCredentialReachesOnlyDirectoryServe":                   0.0,
	"TestInstanceConnectionRevocationBitesImmediately":                            0.083,
	"TestInstanceStepUpClonedPasskeyEndsSteppedUpSession":                         0.631,
	"TestInstanceStepUpFederatedSession":                                          0.851,
	"TestInstanceStepUpNewInstall":                                                0.702,
	"TestInstanceStepUpProtectedProfileUseIsRecorded":                             0.309,
	"TestInstanceStepUpRefusedUseIsNotRecorded":                                   0.416,
	"TestInstanceStepUpRefusesFederatedFactorCreation":                            0.52,
	"TestInstanceStepUpRefusesPublicChannelOverHTTP":                              0.776,
	"TestInstanceStepUpTOTPDerivedSessions":                                       0.589,
	"TestInstanceStepUpWindowAndDerivedSessions":                                  0.724,
	"TestInvalidReauthWindowBinding":                                              0.549,
	"TestInvariant01ClassificationTotality":                                       0.0,
	"TestInvariant02ProbeFixtureAxes":                                             0.0,
	"TestInvariant06OperationRegistryCompleteness":                                0.0,
	"TestInvariant06aFormulaPinning":                                              0.0,
	"TestInvariant11SelfConfigGenericMintingDenied":                               0.0,
	"TestInvariant11SystemProofEnumeration":                                       0.0,
	"TestInvariant12CacheDiscipline":                                              0.71,
	"TestInvariant13AllowlistPinning":                                             0.03,
	"TestInvariantAuditCompleteness":                                              0.038,
	"TestInvariantAuditFKException":                                               0.035,
	"TestInvariantAuditNoAggregates":                                              0.368,
	"TestInvariantAuditRegistryClosure":                                           0.0,
	"TestInviteRefusesDirectionControlInNames":                                    0.366,
	"TestIsolation": 0.809,
	"TestLeaseListKeepsLiveRowsAndBoundsHistory":                             0.871,
	"TestLegacyOriginPublicRetirementPostgres":                               0.64,
	"TestLegacyOriginPublicRetirementSQLite":                                 0.063,
	"TestListMineNeedsNoSecondFactor":                                        0.571,
	"TestListMineProjectsOnlyTheCallersOwnOrgs":                              0.389,
	"TestListReadsSendAFixedNumberOfStatements":                              2.742,
	"TestLocalSignup":                                                        0.664,
	"TestLocalSignupAccountRecoversByEmail":                                  0.534,
	"TestLocalSignupClosedAndFencedRequestsUncharged":                        0.454,
	"TestLocalSignupExpiredRowReplacementAndReaper":                          0.447,
	"TestLocalSignupFailedMailChargesBudget":                                 0.379,
	"TestLocalSignupFreshOrg":                                                0.669,
	"TestLocalSignupFreshOrgCap":                                             0.816,
	"TestLocalSignupInterruptedMailOutcome":                                  0.388,
	"TestLocalSignupRecoversOrphanMailIntent":                                0.32,
	"TestLocalSignupReissueRefusesDeletedPendingRow":                         0.316,
	"TestLocalSignupReleasesAdmissionBeforeSlowSMTP":                         0.76,
	"TestLocalSignupTokenRefusalsAndPolicyDelete":                            0.438,
	"TestLockoutCensus":                                                      0.349,
	"TestLockoutInvariant":                                                   0.387,
	"TestLoginChallengeFinishSerializesGenerationRevocation":                 1.54,
	"TestLoginDoesNotHoldTheWriteLockWhileDeriving":                          0.533,
	"TestLowerEffectiveWindowStranding":                                      0.402,
	"TestMCPCodexNative":                                                     0.0,
	"TestMCPCodexNativeReadOnly":                                             0.0,
	"TestMCPDefinitionsListKeysWithJSONSchema":                               0.782,
	"TestMCPDefinitionsPageMatchesList":                                      0.426,
	"TestMCPDeploymentFixture":                                               0.0,
	"TestMCPEnvironmentPageMatchesList":                                      0.291,
	"TestMCPFixtureRefusesNonScratchDatastores":                              0.0,
	"TestMCPInspectPageMatchesList":                                          0.412,
	"TestMCPPendingPageMatchesList":                                          0.339,
	"TestMCPPendingSecretDraftCarriesNoMaterial":                             0.333,
	"TestMCPRevisionsPageMatchesList":                                        0.523,
	"TestMCPToolsEndToEndCanaryAndDenial":                                    3.075,
	"TestMCPWriteSurfaceEndToEnd":                                            1.037,
	"TestMFAMandatorySetMatchesTheADR":                                       0.0,
	"TestMLDSA65OverHTTP":                                                    0.706,
	"TestMLDSA65ServiceLine":                                                 0.401,
	"TestMachineAccessRules":                                                 0.568,
	"TestMachineAllowlist":                                                   0.402,
	"TestMachineAuthIsUniform":                                               0.384,
	"TestMachineCredentialCap":                                               0.416,
	"TestMachineCredentialEpoch":                                             0.377,
	"TestMachineCredentialUseIsWrittenOncePerInterval":                       0.332,
	"TestMachineFormulaSatisfiabilityIncludesConditionalReveal":              0.0,
	"TestMachineGrantWidening":                                               0.431,
	"TestMachineIdentityIsolation":                                           0.334,
	"TestMachineIdentityLifecycle":                                           0.439,
	"TestMachineLifetimeControls":                                            0.362,
	"TestMachineRevealGrantRacingEnvironmentRenameFailsClosed":               3.558,
	"TestMachineRevealOptIn":                                                 0.471,
	"TestMachineRuleCreateRacingEnvironmentRenameFailsClosed":                1.041,
	"TestMachineScopeBounds":                                                 0.434,
	"TestMachineSubtreeConfinement":                                          0.452,
	"TestManagedMigrationAuditLifecycle":                                     1.063,
	"TestManualIncidentContainment":                                          1.406,
	"TestManualIncidentContainmentAllowedIdPCannotRemintAuthority":           0.673,
	"TestManualIncidentContainmentCLI":                                       0.906,
	"TestManualIncidentDynamicCleanupResumes":                                0.363,
	"TestMatrixCoversEveryProofMintingOperation":                             0.0,
	"TestMatrixPlannerRejectsUnfixtured":                                     0.0,
	"TestMaxKnownCredentialEpochCoversEveryEpochColumn":                      0.043,
	"TestMemberAccessRuleAtomicReplacement":                                  0.418,
	"TestMemberAccessRuleAtomicSelfChange":                                   0.456,
	"TestMemberAccessRules":                                                  0.632,
	"TestMemberAccessRulesNavigationPreservesLegacyReadUnion":                0.511,
	"TestMemberAccessRulesPerKeyPublishAndHistory":                           0.5,
	"TestMemberAccessRulesPublishChecksGroupClosure":                         0.486,
	"TestMemberAccessRulesPublishHidesUnmanagedGroupDrafts":                  0.48,
	"TestMemberAccessRulesRestorePreviewHidesUnmanagedGroupDrafts":           0.588,
	"TestMemberInvite":                                                       0.831,
	"TestMembershipListing":                                                  0.389,
	"TestMintDisclosureGate":                                                 0.501,
	"TestNarrowedGrantReadKeepsEveryGate":                                    0.02,
	"TestNarrowedGrantRowReadsMatchTheFullRead":                              0.461,
	"TestNetworkPolicySyntheticProviderCleanup":                              0.0,
	"TestNoBulkAcceptInTheAPISurface":                                        0.0,
	"TestNulUsernameLookupPerEngine":                                         0.444,
	"TestOAuth2ClaimAllowlistRefused":                                        0.424,
	"TestOAuth2EpochFence":                                                   0.327,
	"TestOAuth2Identity":                                                     0.596,
	"TestOAuth2ProviderAdministration":                                       0.418,
	"TestOAuth2ProviderWriteVersion":                                         0.357,
	"TestOIDCBinding":                                                        0.965,
	"TestOIDCBrowserOverloadMetadata":                                        0.733,
	"TestOIDCByteExactSubject":                                               1.034,
	"TestOIDCDisclosureAndCLIHandoff":                                        0.937,
	"TestOIDCIATRejected":                                                    0.614,
	"TestOIDCIssuerImmutable":                                                0.668,
	"TestOIDCLifecycleBanDeveloperCredentials":                               1.036,
	"TestOIDCLifecycleHTTP":                                                  1.004,
	"TestOIDCLifecycleKeepsPasskeyAccountQuiet":                              1.081,
	"TestOIDCLifecycleLastCredential":                                        0.875,
	"TestOIDCLifecycleProviderMatchRevokes":                                  0.774,
	"TestOIDCLifecycleResolution":                                            1.095,
	"TestOIDCLifecycleRotationDoesNotSweep":                                  0.979,
	"TestOIDCLifecycleSecretSealing":                                         0.827,
	"TestOIDCLifecycleSecretSurvivesDEKRotation":                             0.938,
	"TestOIDCLifecycleSweepBoundaries":                                       1.463,
	"TestOIDCLifecycleSweepScope":                                            0.908,
	"TestOIDCLifecycleSystemActor":                                           0.811,
	"TestOIDCLifecycleUniform":                                               0.954,
	"TestOIDCLoginProviderDeleteRace":                                        0.874,
	"TestOIDCLoginProviderRace":                                              0.763,
	"TestOIDCMixup":                                                          0.623,
	"TestOIDCProviderChangeSweeps":                                           0.697,
	"TestOIDCProviderDeleteCascade":                                          0.768,
	"TestOIDCProviderIssuerDepartures":                                       0.667,
	"TestOIDCReauthDowngrade":                                                0.793,
	"TestOIDCReauthEpochInert":                                               0.659,
	"TestOIDCReauthPossession":                                               1.039,
	"TestOIDCReauthProviderRace":                                             0.738,
	"TestOIDCReauthProviderRebind":                                           1.015,
	"TestOIDCReauthRefusals":                                                 1.181,
	"TestOIDCReauthZeroWindow":                                               0.701,
	"TestOIDCUnknownIdentityNeverCreatesAccount":                             0.717,
	"TestOfflineReceiptReplicaRotation":                                      0.893,
	"TestOfflineRecordReconciliation":                                        0.414,
	"TestOnlyEnvironmentSeeDoesNotNavigateUnselectedProject":                 0.577,
	"TestOpsDiagnosticsAuthorityAndEscrowEpoch":                              0.506,
	"TestOpsDiagnosticsPinTierBoundaries":                                    0.425,
	"TestOpsDiagnosticsReencryptCompletion":                                  0.412,
	"TestOpsVolumeDiagnosticsBoundaries":                                     0.361,
	"TestOpsVolumeMeasurementRunsOnlyAfterAuditCommit":                       0.366,
	"TestOrgRenameFormula":                                                   0.299,
	"TestOrgRenameRequiresScopedManageMembers":                               0.404,
	"TestOriginAddKeepsSessionAlive":                                         0.484,
	"TestPKICLIPostgres":                                                     31.717,
	"TestPKICLISQLite":                                                       12.183,
	"TestPKICRLSigningRetainsRestoreMaintenanceExclusion":                    0.404,
	"TestPKICertificateSANRecoveryPreservesCustodyAndFailSafeRevocation":     0.463,
	"TestPKICurrentDeletionFailsClosedWithoutCertificateStorage":             0.349,
	"TestPKIGeneratedQueryScopeAndBindingMembership":                         0.318,
	"TestPKIGeneratedRuntimeMicrosecondDeadlineAndStateCAS":                  0.38,
	"TestPKILifecycle":                                                       0.628,
	"TestPKIMLDSALifecycle":                                                  0.617,
	"TestPKIParentDeletionRetainsCertificateHistory":                         0.466,
	"TestPKIPurgeQueryKeepsLiveCertificates":                                 0.366,
	"TestPKIRenewalPreservesSecondPrecisionBounds":                           0.446,
	"TestPKIRestoreHoldBlocksFreshCRLSigning":                                0.402,
	"TestPKIRetirementRetainsRevocationCoverage":                             0.448,
	"TestPKIRevokedIntermediatePublishedInParentCRL":                         0.326,
	"TestPKIStoredDEKVersionRefusesCorruption":                               0.382,
	"TestPackageScopeNamesSkipsNestedTreesButSweepsIgnoredFiles":             0.0,
	"TestParameterContractPublicationBound":                                  0.573,
	"TestParameterCopyAndCloneUseLiveSource":                                 2.859,
	"TestParameterDeclarationWirePreservesAuthority":                         0.799,
	"TestParameterDraftReportsDeferredValidation":                            0.383,
	"TestParameterOptInPreservesExistingLiterals":                            0.443,
	"TestParameterRenderLimitIgnoresUnrevealedSecretBytes":                   0.446,
	"TestParameterizedExportConsentDoesNotDuplicateConfigDisclosure":         0.673,
	"TestParametersValidateResolvedSchemaAtomically":                         0.395,
	"TestPasswordConfigurationRejectsLockout":                                0.562,
	"TestPasswordReauthEvidenceRejectsReplacedCredential":                    0.554,
	"TestPasswordReplacementRetiresPendingLoginProof":                        0.98,
	"TestPasswordThenAuthenticator":                                          0.715,
	"TestPendingPerProjectCap":                                               0.356,
	"TestPerKeyApprovalGroupDriftDoesNotDiscloseSiblingDraft":                0.519,
	"TestPerKeyApprovalPublish":                                              0.491,
	"TestPerKeyDefinitionAffordances":                                        0.391,
	"TestPerKeyDefinitionMutations":                                          0.514,
	"TestPersonalAccountClonedPasskeyPurges":                                 0.982,
	"TestPersonalAccountFactorHolderKeepsValuesAfterReset":                   1.195,
	"TestPersonalAccountFederatedQualification":                              1.063,
	"TestPersonalAccountFederatedUnlinkNeedsProof":                           1.027,
	"TestPersonalAccountFederatedWindowBoundToOpener":                        1.055,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtConsumption":      1.098,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtMint":             0.888,
	"TestPersonalAccountPasswordOnFederatedAccountPurges":                    1.084,
	"TestPersonalAccountPlantedRecoveryCodeNeverReads":                       1.281,
	"TestPersonalAccountPrivacyEraseDeletesValuesAndNotices":                 1.0,
	"TestPersonalAccountSetPasswordOnFactorlessAccountPurges":                1.218,
	"TestPersonalAccountTOTPRemovalPurges":                                   1.165,
	"TestPersonalAccountUnlinkPurgesUnqualified":                             1.09,
	"TestPersonalOffboardingReport":                                          1.049,
	"TestPersonalOffboardingReportCLIPostgres":                               1.049,
	"TestPersonalOffboardingReportCLISQLite":                                 1.608,
	"TestPersonalOwnerListAndDeleteWhateverTheirGrants":                      1.024,
	"TestPersonalRequiredInDefinitionsRoundTripAndEnvironmentDelete":         0.854,
	"TestPersonalRequiredInDeliversMissing":                                  1.02,
	"TestPersonalRequiredInRulesAndAuthority":                                0.458,
	"TestPersonalValueApplyEnvironmentDeleteAuditsPerOwner":                  1.063,
	"TestPersonalValueApplyKeyDeleteAndRenameCascade":                        0.954,
	"TestPersonalValueCLIAgainstARealServerPostgres":                         1.003,
	"TestPersonalValueCLIAgainstARealServerSQLite":                           1.203,
	"TestPersonalValueCiphertextReadersAreConfined":                          0.355,
	"TestPersonalValueCountsMarksAndEligible":                                0.95,
	"TestPersonalValueExcludedFromSharedSurfaces":                            1.023,
	"TestPersonalValueFactorLossDeletesAndLeavesNotice":                      0.95,
	"TestPersonalValueForbiddenCascade":                                      0.871,
	"TestPersonalValueGateRefusesFederatedWindowAndProtectedEnvironment":     0.956,
	"TestPersonalValueKeyRenameAndDeleteCascade":                             1.065,
	"TestPersonalValueMovedToAnotherOwnerDoesNotOpen":                        0.909,
	"TestPersonalValueNoGrantPresetOrRuleReadsAnother":                       1.006,
	"TestPersonalValueOverlayAndAdministratorBlindness":                      1.111,
	"TestPersonalValueProjectCap":                                            0.859,
	"TestPersonalValueRecoveryCodeConsumptionPurges":                         1.113,
	"TestPersonalValueReencryptAfterDEKRotation":                             1.045,
	"TestPersonalValueRenderCapCountsOnlyPersonalValues":                     1.011,
	"TestPersonalValueRestorePurges":                                         5.309,
	"TestPersonalValueRetentionPausedWhileContained":                         1.143,
	"TestPersonalValueRetentionSweep":                                        0.943,
	"TestPersonalValueSameNameRenameKeepsAndEnvironmentDeleteAudits":         1.064,
	"TestPersonalValueStaysOutOfExport":                                      0.911,
	"TestPersonalValueWarningsNeverRefuseAndPublishIgnoresThem":              1.076,
	"TestPersonalValueWithheldWithoutConsentConfigOnlyOrQualification":       0.961,
	"TestPinReleaseConcurrentGC":                                             0.753,
	"TestPinReleaseRetentionConsequence":                                     0.434,
	"TestPolicyMemberFootprint":                                              0.983,
	"TestPostgresAuditExportCommitOrder":                                     0.763,
	"TestPostgresAuditExportCutoffRegistration":                              0.67,
	"TestPostgresDurabilityBootRefusal":                                      0.462,
	"TestPostgresInstanceAuditExportCommitOrder":                             0.683,
	"TestPostgresRowBatchSerializationFailureRetries":                        0.7,
	"TestPreauthenticationCheapRejectsAndBrowserMutation":                    4.41,
	"TestPreauthenticationDeadArtifacts":                                     1.12,
	"TestPreauthenticationDeadSiblingArtifacts":                              0.99,
	"TestPreauthenticationDedicatedTransports":                               0.84,
	"TestPreauthenticationFederationKeepsItsDedicatedAdmission":              0.491,
	"TestPreauthenticationLegitimateTrafficIsChargedOnce":                    0.411,
	"TestPreauthenticationRealBearerResolution":                              1.21,
	"TestPreauthenticationRefusalsAreBoundedAndSecretFree":                   0.933,
	"TestPreauthenticationSharedNodesAndFailure":                             0.915,
	"TestPreauthenticationTrustedProxyAndDocument":                           0.63,
	"TestPrivacyConcurrentLastManagers":                                      0.361,
	"TestPrivacyCorrectionRefusesAtSignUsername":                             0.424,
	"TestPrivacyExportDiscardsRetriedIdentitySnapshot":                       0.613,
	"TestPrivacyLocalAuthorityCallSites":                                     0.305,
	"TestPrivacyManagerDeletedBetweenReadAndLock":                            0.53,
	"TestPrivacyManagerRestrictedBetweenReadAndLock":                         0.555,
	"TestPrivacySubjectLifecycle":                                            1.443,
	"TestProbeKeyringRegistrationEvictsOnCleanup":                            0.0,
	"TestProbeKeyringRegistrationRejectsIncompleteState":                     0.0,
	"TestProfileChecksOnlyTheNamesAnEditChanges":                             0.679,
	"TestProjectCapacityAdmission":                                           0.444,
	"TestProjectCapacityConcurrentUpdates":                                   0.332,
	"TestProjectCapacityDefinitionsRecheck":                                  0.336,
	"TestProjectCapacityPolicy":                                              0.295,
	"TestProjectCheckBindsRulesFromOneEnvironmentRead":                       0.698,
	"TestProjectCryptoPreflightDoesNotMintPhantomKeys":                       0.367,
	"TestProjectDeleteDynamicProviders":                                      0.361,
	"TestProjectListingDoesNotReadSiblings":                                  0.339,
	"TestProjectRevisionsAggregatesLatestPerEnvironment":                     0.43,
	"TestProjectStorageHealthGroupsPayloadBytes":                             0.477,
	"TestProjectStorageHighWater":                                            0.398,
	"TestProtectedApprovalBypass":                                            0.598,
	"TestProtectedDeclareRequiresExactKeyCeremony":                           0.723,
	"TestProtectedDestinationRefusesAConfirmationFlag":                       0.648,
	"TestProtectedEnvironment":                                               0.351,
	"TestProtectedEnvironmentCapsTheWindowAtZero":                            0.726,
	"TestProtectedImportRequiresExactWrittenKeyCeremony":                     0.821,
	"TestProtectionGenerationCountsFlips":                                    0.354,
	"TestPruningKeepsDisabledRules":                                          0.314,
	"TestReauthConsumeInvalidationFailsClosed":                               0.654,
	"TestReauthConsumeSingleDecision":                                        0.593,
	"TestReauthConsumeSlidingHardCap":                                        0.533,
	"TestReauthGatedOperationsRefuseWithoutProof":                            1.115,
	"TestReauthSlideUsesEffectiveWindow":                                     0.686,
	"TestReauthTOTPRefusesSupersededEpochSeed":                               0.617,
	"TestReauthTOTPZeroWindow":                                               0.654,
	"TestReauthWebAuthnOpenClampsHardCap":                                    0.539,
	"TestRecordedPrincipalHoldsResolvesKey":                                  0.409,
	"TestRecoveryAcceptsEmailIdentifier":                                     0.649,
	"TestRecoveryCodeRegenerationTOTPReplay":                                 0.584,
	"TestRecoveryCompleteFlow":                                               0.731,
	"TestRecoveryEmailCanonicalThrottle":                                     0.441,
	"TestRecoveryLastCodePasswordless":                                       0.919,
	"TestReencryptGeneratedIntegerInputsRefuseNarrowing":                     0.394,
	"TestReencryptInstanceMovesCredentials":                                  0.408,
	"TestReencryptInstanceRejectsMalformedRemoteHeader":                      0.776,
	"TestReencryptInstanceRetireRefusesRemoteStraggler":                      0.434,
	"TestReencryptInstanceRetrySafe":                                         2.144,
	"TestReencryptMultiChunkRetrySafe":                                       2.315,
	"TestReencryptProjectMovesValueToActiveVersion":                          0.296,
	"TestReencryptProjectRetrySafe":                                          2.066,
	"TestReencryptRetireRefusesStraggler":                                    0.308,
	"TestReencryptRetireRefusesVersionRace":                                  0.418,
	"TestReencryptSweepReportsRetiringScopes":                                0.383,
	"TestRegistrationPolicy":                                                 0.464,
	"TestRegistrationPolicyReauth":                                           0.712,
	"TestReleaseKeepsTheClockOfAPrivacyRestrictedOwner":                      0.888,
	"TestReleasePrincipalContainmentBindsTheContainingIncident":              0.434,
	"TestReleaseRestartsRetentionWindowWithoutAnIntermediateSweep":           0.975,
	"TestRemoteCoalescingIsScoped":                                           0.379,
	"TestRemoteCorruptSnapshotFailsLoud":                                     0.435,
	"TestRemoteCountCapSQLite":                                               0.095,
	"TestRemoteLifecycle":                                                    0.371,
	"TestRemotePairingAutomaticIdentityAuthorization":                        0.409,
	"TestRemotePairingCodeIsSingleUse":                                       0.419,
	"TestRemotePairingConcurrentRedeemMintsOnce":                             0.381,
	"TestRemotePairingDualChainListener":                                     1.415,
	"TestRemotePairingInvitationAuthorityAndLifecycle":                       0.427,
	"TestRemotePairingLegacyConnectionWorksAndDegrades":                      1.488,
	"TestRemotePairingPreparationRefusesChosenSecrets":                       0.375,
	"TestRemotePairingPruneClearsDeadKeys":                                   0.398,
	"TestRemotePairingRedeemExpiringBehindLockSpendsNothing":                 0.475,
	"TestRemotePairingRedemptionRefusesRelayAndDowngrade":                    1.743,
	"TestRemotePairingReplayAdmissionIsolatesPeers":                          0.108,
	"TestRemotePairingRequesterCodePairsOneRemote":                           1.432,
	"TestRemotePairingRequesterExpiryDuringNetwork":                          2.629,
	"TestRemotePairingRestoreEpochExceedsArchivedPairingStamps":              0.327,
	"TestRemotePairingRestoreEpochSupportsHistoricalAbsentTables":            0.402,
	"TestRemotePairingRevocationClearsSealedKey":                             0.363,
	"TestRemotePairingSealedStateSurvivesInstanceReencryption":               0.503,
	"TestRemotePairingSupportedRestoreRetiresOldInvitation":                  5.883,
	"TestRemotePairingTwoInstancesAndProofBoundDirectory":                    3.218,
	"TestRequestRefusalAttributesProxyClientAcrossTransports":                1.54,
	"TestRequestRefusalBlockedDatastoreHonorsDeadline":                       0.91,
	"TestRequestRefusalCanonicalAdmissionSignal":                             0.668,
	"TestRequestRefusalCapturesNoCredentialOrRequestDataAnywhere":            1.275,
	"TestRequestRefusalCommitProxyPreservesTLSRequirement":                   0.003,
	"TestRequestRefusalConcurrentFloodIsBoundedAndNeverLocksOut":             1.455,
	"TestRequestRefusalConnectionAndWorkspaceWire":                           0.745,
	"TestRequestRefusalDeveloperRevokedKeepsDedicatedOwner":                  1.373,
	"TestRequestRefusalFailedDedicatedCommitDoesNotSuppressFallback":         0.823,
	"TestRequestRefusalFailedSealRetainsPendingAndSinkFailurePreservesWire":  0.815,
	"TestRequestRefusalLostPostgresCommitReceiptRetainsEvidence":             0.593,
	"TestRequestRefusalMCPArtifactStatesAreSignalledUniformly":               2.173,
	"TestRequestRefusalPostgresAbortsIdleTransactionServerSide":              2.088,
	"TestRequestRefusalPostgresAbortsLockedAttemptServerSide":                1.66,
	"TestRequestRefusalRevokedReplayIsRetainedAndCorrelated":                 0.94,
	"TestRequestRefusalSessionBudgetSignal":                                  0.763,
	"TestRequestRefusalSharedNodesCountEveryCommittedUpdate":                 0.913,
	"TestRequestRefusalSnapshotWaitsForPostgresSettlement":                   0.683,
	"TestRequestRefusalSupportedInstanceConsumers":                           2.76,
	"TestRequestRefusalSurvivesCancelledRequestContext":                      0.728,
	"TestRequestRefusalUnavailableDatabaseKeepsEarlyRefusal":                 0.563,
	"TestRequestRefusalWorkerRecoversQuietPendingWindow":                     0.78,
	"TestRestoreAfterRootRotationPostgres":                                   15.5,
	"TestRestoreAfterRootRotationSQLite":                                     2.005,
	"TestRestoreDistrustsArchiveEpochStampsPostgres":                         4.474,
	"TestRestoreDistrustsArchiveEpochStampsSQLite":                           1.63,
	"TestRestoreDrillVerbHybridPostgres":                                     2.643,
	"TestRestoreDrillVerbHybridSQLite":                                       0.693,
	"TestRestoreDrillVerbPostgres":                                           3.129,
	"TestRestoreDrillVerbSQLite":                                             0.733,
	"TestRestoreEpochSupportsAbsentPendingProofTables":                       0.437,
	"TestRestoreOutrunsInvitationEpochPostgres":                              4.074,
	"TestRestoreOutrunsInvitationEpochSQLite":                                1.515,
	"TestRestorePinAndProtectedPublishTakeCeremonies":                        0.568,
	"TestRestoreReconcileDoesNotLiftContainment":                             5.549,
	"TestRestoreRefusesImplausibleEpochStamps":                               1.02,
	"TestRestoreRetiresApprovedWorkspaceProof":                               5.626,
	"TestRestoreStatusReadsContainmentInOneStatement":                        5.568,
	"TestRestoredPasswordEstablishmentAuditsFirstCurrentCredential":          1.573,
	"TestRetentionCLIStartupSweepPostgres":                                   19.7,
	"TestRetentionCLIStartupSweepSQLite":                                     11.405,
	"TestRetentionDoctorFixtureKeepsOtherRefusalsBlocking":                   0.0,
	"TestRetentionFailedSweepAudit":                                          0.312,
	"TestRetentionFailedSweepCountsObservedCandidates":                       0.346,
	"TestRetentionGCC6":                                                      0.424,
	"TestRetentionGCReclaimsParameterContractBytes":                          0.431,
	"TestRetentionPinSubsecondBoundary":                                      0.402,
	"TestRetentionRankingReference":                                          0.432,
	"TestRetentionRankingScaling":                                            18.6,
	"TestRetentionSweepDoesNotDeadlockWithPublish":                           0.8,
	"TestRevealNeedsACeremony":                                               0.608,
	"TestRevocationIsImmediate":                                              0.366,
	"TestRevokeKillsSession":                                                 0.584,
	"TestRollbackToX25519KeepsHybridArchivesRestorablePostgres":              8.013,
	"TestRollbackToX25519KeepsHybridArchivesRestorableSQLite":                0.991,
	"TestRootRotationFinalizeRefusedWhenCustodyDoesNotOpen":                  1.542,
	"TestRootRotationInterruptedCommitHealsOnNextRotation":                   4.898,
	"TestRootRotationPromotesCustodyOnlyAfterKeyringFinalize":                2.603,
	"TestRootRotationReSealsCustodyAtEveryPhase":                             4.284,
	"TestRootRotationRefusedPrepareKeepsStagedCustody":                       2.256,
	"TestRootRotationRefusesPrepareWhenCustodyCannotBeStaged":                0.535,
	"TestRootRotationWithoutCustodySeam":                                     0.307,
	"TestRosterReadsActorAuthorityOnce":                                      0.76,
	"TestRotationAbandonAuditsOnlyChangedRows":                               0.333,
	"TestRotationAbandonDelaysTheCandidateReconcileByAProviderDeadline":      0.36,
	"TestRotationAbandonIsHumanOnly":                                         0.498,
	"TestRotationAbandonKeepsTheRestoreRefusal":                              0.489,
	"TestRotationAbandonOfAPublishedRunWaitsAFullDelayAfterTheCommit":        0.506,
	"TestRotationAbandonPublishedRunWithoutSupersededSettlesDone":            0.438,
	"TestRotationAbandonWritesRunOutcomeForDoneRun":                          0.433,
	"TestRotationAmbiguousExtendStaysPossiblyUntil":                          0.644,
	"TestRotationAssertionReadErrorDoesNotBlockAnExpiredRole":                0.528,
	"TestRotationAuthorityDraftRefusedAtStage":                               0.457,
	"TestRotationAuthorityDraftRefusedBeforeMint":                            0.388,
	"TestRotationAuthorityRestoreDraftRefused":                               0.382,
	"TestRotationCascadePauses":                                              0.503,
	"TestRotationCompleteRestoreHoldsRotations":                              0.326,
	"TestRotationConcurrentCreate":                                           0.405,
	"TestRotationConcurrentStartsRespectTheOrgLeaseCap":                      0.33,
	"TestRotationConfigurationLifecycle":                                     0.455,
	"TestRotationCreateRefusals":                                             0.341,
	"TestRotationCreateRefusesAuthorityDraft":                                0.406,
	"TestRotationCredentialExpiry":                                           0.38,
	"TestRotationCredentialExpiryMatchesEitherKeyRole":                       0.343,
	"TestRotationCredentialExpiryOverLongHistory":                            0.433,
	"TestRotationDefaultListKeepsDeletedRotationsThatOweADrop":               0.318,
	"TestRotationDeferredRotationYieldsToTheNextDue":                         0.392,
	"TestRotationDeferredThenStartedIsNotOverdue":                            0.441,
	"TestRotationDefinitionsApplyEnvironmentDelete":                          0.441,
	"TestRotationDeleteClearsRestoreHold":                                    0.336,
	"TestRotationDeleteRefusedWhileRestoreHeld":                              0.67,
	"TestRotationDisabledRowNeverKeepsAHold":                                 0.416,
	"TestRotationEnvironmentDelete":                                          0.341,
	"TestRotationEnvironmentDeleteBlockedByRuns":                             0.426,
	"TestRotationEnvironmentDeleteNamesEveryBlockingRotation":                0.343,
	"TestRotationErrorCodeIsAFixedWordInSummaryAndRunsList":                  0.479,
	"TestRotationExecutorAbandonPastPublish":                                 0.529,
	"TestRotationExecutorAuditAttribution":                                   0.416,
	"TestRotationExecutorAuthorityLoss":                                      0.392,
	"TestRotationExecutorAuthorityLossBeforePublish":                         0.42,
	"TestRotationExecutorCrashBeforePublish":                                 1.165,
	"TestRotationExecutorCrashDuringRevoke":                                  0.792,
	"TestRotationExecutorDelayedCommit":                                      1.259,
	"TestRotationExecutorDeliveryPath":                                       0.337,
	"TestRotationExecutorHappyPath":                                          0.444,
	"TestRotationExecutorOrphanedCandidate":                                  0.884,
	"TestRotationExecutorPause":                                              0.398,
	"TestRotationExecutorPauseBeforePublish":                                 0.45,
	"TestRotationExecutorProviderDeleteGuard":                                0.369,
	"TestRotationExecutorQuarantineExits":                                    0.867,
	"TestRotationExecutorRealPostgres":                                       0.0,
	"TestRotationExecutorRestoreHazard":                                      0.501,
	"TestRotationExecutorRetriesExhaustedFirstCycle":                         0.582,
	"TestRotationExecutorRollbackBehindLingeringLock":                        0.823,
	"TestRotationExecutorRunsAKeyNarrowedAuthority":                          0.345,
	"TestRotationExecutorSlackWindowAndExtend":                               0.66,
	"TestRotationExecutorSupersededAcrossRotations":                          0.463,
	"TestRotationExecutorUnconfirmedDropBlocksEnvironmentDelete":             0.416,
	"TestRotationExpiringGaugeBounds":                                        0.412,
	"TestRotationExtendAfterWindowParks":                                     0.428,
	"TestRotationExtendHeldAndAuthorityRefusedStaysDueAfterRelease":          0.558,
	"TestRotationExtendHoldLandingAfterTheHoldReadStaysDueAfterRelease":      0.437,
	"TestRotationExtendIntentCoversAPublishAfterTheSupersessionCheck":        0.764,
	"TestRotationExtendIntentIsDurableBeforeTheProviderOpens":                0.617,
	"TestRotationExtendIsGated":                                              0.57,
	"TestRotationExtendRacingARestoreHoldIsRetriedAfterRelease":              0.526,
	"TestRotationExtendSkippedBySupersessionClosesItsIntent":                 0.535,
	"TestRotationExtendStopsForAHaltWhileTheProviderOpens":                   1.947,
	"TestRotationFailedCycleLeavesDeliveredValuesAndRecordsNoCandidate":      0.419,
	"TestRotationGaugesCountWhatNeedsAnOperator":                             0.382,
	"TestRotationGroupedKeyHaltsAtTheGate":                                   0.326,
	"TestRotationGroupedKeyRefusedAtCreate":                                  0.401,
	"TestRotationGroupedKeyRefusedAtResume":                                  0.402,
	"TestRotationHaltAuditSkippedWhenPauseWon":                               0.551,
	"TestRotationHaltReasonIsAFixedWord":                                     0.343,
	"TestRotationHaltedSlot":                                                 0.404,
	"TestRotationHaltsWhenItsAuthorityIsContained":                           0.414,
	"TestRotationHealthReadIsBoundedAndSeparate":                             0.416,
	"TestRotationHeldPublishedRunIsWokenBeforeItsCredentialExpires":          0.596,
	"TestRotationHeldRevokeExtendsDeliveredCredentialThenHalts":              0.802,
	"TestRotationHeldRotationDoesNotReconcileCandidates":                     0.405,
	"TestRotationHeldRotationDoesNotRecoverInFlightRuns":                     0.939,
	"TestRotationHoldAfterTheClaimStopsRecovery":                             0.898,
	"TestRotationHoldAfterTheClaimStopsTheOrphanDrop":                        0.462,
	"TestRotationHoldAfterTheClaimStopsTheReconciler":                        0.673,
	"TestRotationHoldDuringAClaimedRunLeavesTheRotationAlone":                0.939,
	"TestRotationHoldDuringARunSkipsTheRollbackDrop":                         0.526,
	"TestRotationHoldDuringThePublishTransactionRollsItBack":                 0.717,
	"TestRotationIncidentHaltDuringExtendAuditsPossiblyUntil":                0.623,
	"TestRotationIncidentHaltDuringThePublishTransactionRollsItBack":         0.755,
	"TestRotationInfraFaultCounterIsSeparateFromAttempts":                    0.294,
	"TestRotationKeyClaimsAcrossRoles":                                       0.343,
	"TestRotationKeyNarrowedCreator":                                         0.434,
	"TestRotationKeyNarrowedTransitionsNeedEnvironmentRead":                  0.477,
	"TestRotationLastRunsQueryIsBounded":                                     0.337,
	"TestRotationListPaging":                                                 0.393,
	"TestRotationLocalPrincipalHumanOnly":                                    0.423,
	"TestRotationMutationResponsesCarryTheSummary":                           0.303,
	"TestRotationOperationsAdmitHumanSessionOnly":                            0.0,
	"TestRotationOtherPrincipalDraftDoesNotBreakRotation":                    0.353,
	"TestRotationOverdueSurvivesDeferral":                                    0.404,
	"TestRotationOverlapClampDoesNotShortenTheDelay":                         0.511,
	"TestRotationOverlapDeadlineCountsWorkAfterTheLockRefresh":               0.425,
	"TestRotationOverlapDeadlineFollowsPublicationTime":                      0.412,
	"TestRotationOverlapDeadlineIsCommitTimePlusDelayAfterLateWork":          0.328,
	"TestRotationOwedDropCountsStayInsideTheirChain":                         0.439,
	"TestRotationPauseAllowedWhileRestoreHeld":                               0.324,
	"TestRotationPerOrgClaimCap":                                             0.344,
	"TestRotationProviderDeleteGuardCountsSupersededRole":                    0.29,
	"TestRotationProviderDeleteGuardIgnoresUnpublishedFailedRun":             0.393,
	"TestRotationProviderLifecyclePausesRotations":                           0.371,
	"TestRotationPublishBudgetRechecksAfterTheProjectLock":                   0.452,
	"TestRotationPublishBudgetRechecksAtCommit":                              0.465,
	"TestRotationPublishOnlyPrincipal":                                       0.354,
	"TestRotationPublishRollbackRecordsHeld":                                 0.946,
	"TestRotationPublishedRecoveryStillRunsTheExtendStepFirst":               0.386,
	"TestRotationPublishedRecoveryWaitsAFullDelayAfterTheCommit":             0.488,
	"TestRotationReaderRefusalIsIndistinguishable":                           0.436,
	"TestRotationRecoveredOverlapIsVisitedAtTheExtendMargin":                 0.5,
	"TestRotationRecoveryRecordsPaused":                                      0.369,
	"TestRotationRefusesAttendedEnvironments":                                0.372,
	"TestRotationRefusesMachine":                                             0.413,
	"TestRotationReleaseHoldCallers":                                         0.345,
	"TestRotationReleaseHoldPreflight":                                       0.444,
	"TestRotationReleaseHoldRefusesNonSessions":                              0.385,
	"TestRotationReleaseHoldRoute":                                           0.307,
	"TestRotationReleaseHoldUsesTheGate":                                     0.422,
	"TestRotationReleaseLeavesARefusedRunAlone":                              0.475,
	"TestRotationRequiresCeremony":                                           0.411,
	"TestRotationRestoreAfterOwnsObjectsRefusalIsDetectedOnRetry":            0.387,
	"TestRotationRestoreAssertionHoldsOnRevisionRestore":                     0.446,
	"TestRotationRestoreAssertionPassesAbsentValue":                          0.478,
	"TestRotationRestoreAssertionPassesLaterRunsVersions":                    0.544,
	"TestRotationRestoreHold":                                                0.518,
	"TestRotationRestoreHoldClearsQueuedRunNow":                              0.35,
	"TestRotationRestoreHoldFallbackPausesWithoutTheColumn":                  0.444,
	"TestRotationRestoreRefusalClearsOnQuarantineOnceTheAssertionHoldsAgain": 0.535,
	"TestRotationRestoreRefusalClearsOnceTheAssertionHoldsAgain":             0.515,
	"TestRotationRestoreRefusalSurvivesExtendOutage":                         0.636,
	"TestRotationRestoreRefusalSurvivesProviderOutageOnRetry":                0.47,
	"TestRotationResumeAfterAuthorityLossKeepsCredentialValid":               0.462,
	"TestRotationResumeAfterExhaustionKeepsCredentialValid":                  0.583,
	"TestRotationResumeAuthorityLost":                                        0.354,
	"TestRotationResumeByAnotherOperatorRefusedWhileTheAuthorityIsContained": 0.943,
	"TestRotationResumeKeyMissing":                                           0.338,
	"TestRotationResumeNarrowedAuthority":                                    0.45,
	"TestRotationResumeRefusesAuthorityDraft":                                0.298,
	"TestRotationRevokedCredentialSettlesByExpiry":                           0.361,
	"TestRotationRevokedCredentialSettlesCandidateByExpiry":                  0.459,
	"TestRotationRuleOnlyMemberTransitions":                                  0.469,
	"TestRotationRunConstraints":                                             0.353,
	"TestRotationRunNowGateFailureHalts":                                     0.461,
	"TestRotationRunNowManualRun":                                            0.434,
	"TestRotationRunNowRefusals":                                             0.335,
	"TestRotationRunNowRefusedUnlessActive":                                  0.504,
	"TestRotationRunNowRequestClearedByDeleteAndSystemPause":                 0.427,
	"TestRotationRunNowSkipOverlapReportsConsumers":                          0.366,
	"TestRotationRunValidUntil":                                              0.451,
	"TestRotationRunValidUntilAfterRecreate":                                 0.545,
	"TestRotationRunsListing":                                                0.484,
	"TestRotationStartRunRechecksTheOrgLeaseCap":                             0.308,
	"TestRotationStartRunReselectsAfterRunNow":                               0.321,
	"TestRotationStopDuringExtendReportsPossiblyUntil":                       1.021,
	"TestRotationSummaryCountsOwedDropsAndLastRun":                           0.523,
	"TestRotationSupersededDeadNeedsTheSkewMargin":                           0.531,
	"TestRotationSupersededRoleDroppedOnMintingProvider":                     0.482,
	"TestRotationSupersededRoleRevokedThroughTombstonedProvider":             0.523,
	"TestRotationTakeoverWaitsAProviderDeadlinePastTheLease":                 0.33,
	"TestRotationTenantIsolation":                                            0.421,
	"TestRotationTransitionLookupNeedsNoRead":                                0.407,
	"TestRotationTransitionsAreKeyAware":                                     0.57,
	"TestRowBatchFailureRollsBackEveryRow":                                   0.337,
	"TestRowBatchKeepsOrder":                                                 0.465,
	"TestRuleCapabilityChecksReadOnlyTheAskedProject":                        0.356,
	"TestRuleCensusIsConfinedToItsProject":                                   0.427,
	"TestRuleCreateBoundCountsDerivedNames":                                  0.449,
	"TestRuleCreateReadsOneProjectsEnvironmentsBeforeAuthorization":          0.698,
	"TestRuleCreateRefusalDoesNotProbeEnvironmentIDs":                        0.353,
	"TestRuleDelegation":                                                     0.534,
	"TestRuleDelegationAllEnvironmentsIgnoresEnvironmentGrants":              0.444,
	"TestRuleDelegationMissingKeyCapturesDenial":                             0.336,
	"TestRuleDelegationRefusalWorkHidesProjectExistence":                     0.319,
	"TestRuleDelegationRootFolderException":                                  0.409,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokePostgres":                  0.677,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokeSQLite":                    0.334,
	"TestRuleEnvNamesMigrationPostgres":                                      1.004,
	"TestRuleEnvNamesMigrationSQLite":                                        1.105,
	"TestRuleEnvNamesMigrationShapeProjectList":                              0.0,
	"TestRuleHiddenExceptionsOnlyFromManageableRules":                        0.35,
	"TestRuleListReadsEnvironmentsOnlyForShownNames":                         0.69,
	"TestRuleManagementRefusalQueryWork":                                     0.37,
	"TestRuleResolve":                                                        0.454,
	"TestRuleResolveAnswers":                                                 0.776,
	"TestRuleResolveIsolation":                                               0.54,
	"TestRuleResolveMatchesNamesAcrossProjects":                              0.878,
	"TestRuleResolveReadsOneProjectsEnvironments":                            0.725,
	"TestRuleWire":                                                          0.718,
	"TestRuleWireWideningNamesKeySelector":                                  0.704,
	"TestRulesManageableReadsOnlyTheAskedProject":                           0.329,
	"TestRulesManageableSharesCallerAndKeyMetadata":                         0.426,
	"TestRunHumanSessionDeliversThroughTheServerPostgres":                   1.175,
	"TestRunHumanSessionDeliversThroughTheServerSQLite":                     1.465,
	"TestSAMLArtifactsAreSingleUseAndDurable":                               0.021,
	"TestSAMLLoginReplay":                                                   1.116,
	"TestSAMLNameIDPolicyCannotJustifyCredentialRemoval":                    1.954,
	"TestSAMLProviderRecreation":                                            1.404,
	"TestSAMLSPKeyLifecycle":                                                1.177,
	"TestSCIMAdminMutationsMarkSerializedPhase":                             0.763,
	"TestSCIMAttentionStatePairs":                                           0.627,
	"TestSCIMAuditBlindsPredictableIdentity":                                0.423,
	"TestSCIMBindingLifecycle":                                              0.411,
	"TestSCIMBindingUniquenessRace":                                         0.386,
	"TestSCIMCaseVariantAttributesPersistOnce":                              0.401,
	"TestSCIMCaseVariantImmutableExtensionLeafPersistsOnce":                 0.301,
	"TestSCIMConcurrentDuplicateCreate":                                     0.449,
	"TestSCIMCreateIsOneQueryPath":                                          0.93,
	"TestSCIMCredentialIsRejectedOnNonSCIMOperations":                       0.551,
	"TestSCIMCredentialLifecycle":                                           0.424,
	"TestSCIMCriteriaMatrixIsComplete":                                      0.185,
	"TestSCIMDeactivatesAUserWithAStoredDirectionControl":                   0.336,
	"TestSCIMDeclaredExtensionsAreTheClosedTruth":                           0.384,
	"TestSCIMDiscoveryIsAnnotatedNotSilent":                                 0.406,
	"TestSCIMEligibilityIsRegistryDriven":                                   0.0,
	"TestSCIMEmailNeverLinks":                                               0.398,
	"TestSCIMEntraSequence":                                                 0.509,
	"TestSCIMGeneratedConnectionRetirementPreservesLiveOwners":              0.434,
	"TestSCIMGroupDisplayNameIsNotUnique":                                   0.373,
	"TestSCIMGroupMembershipCeilingIsAtomicAndLegacyReadsFailClosed":        0.384,
	"TestSCIMLockoutAcrossEveryReleasePathPostgres":                         2.431,
	"TestSCIMLockoutAcrossEveryReleasePathSQLite":                           0.246,
	"TestSCIMLockoutRetention":                                              0.569,
	"TestSCIMMakesNoOutboundCalls":                                          0.028,
	"TestSCIMManualRemainderWording":                                        0.409,
	"TestSCIMManualRemainsMeansManual":                                      0.348,
	"TestSCIMMappingNarrowingWithoutAuthorityDeltaDoesNotAdvance":           0.3,
	"TestSCIMMappingReconciliation":                                         0.316,
	"TestSCIMMappingWidenAndNarrow":                                         0.314,
	"TestSCIMMembershipUpdatesResourceTimestampOnlyWhenChanged":             0.431,
	"TestSCIMMultiGroupUnion":                                               0.462,
	"TestSCIMOktaSequence":                                                  0.341,
	"TestSCIMOperationsCarryTheirFormula":                                   0.0,
	"TestSCIMOrgChangesPreserveUnrelatedOrgSession":                         0.613,
	"TestSCIMOriginKindsAreNotHumanReleasable":                              0.0,
	"TestSCIMOriginTupleIsExact":                                            0.406,
	"TestSCIMPatchAtomicityOverTheWire":                                     0.444,
	"TestSCIMPatchMatrixOverTheWire":                                        0.731,
	"TestSCIMPayloadBoundsAreEnforcedAtWrite":                               0.0,
	"TestSCIMPayloadSchemasAreValidatedOnWrite":                             0.0,
	"TestSCIMPerBindingSerialization":                                       0.389,
	"TestSCIMPerBindingSerializationOrder":                                  1.013,
	"TestSCIMPresenceAndNoOp":                                               0.419,
	"TestSCIMProviderFailClosed":                                            0.428,
	"TestSCIMProvisionIsUngrantableThroughTheAPI":                           0.0,
	"TestSCIMProvisionThenLoginOIDC":                                        0.522,
	"TestSCIMProvisionThenLoginSAML":                                        0.713,
	"TestSCIMProvisionThenLoginSAMLEmailCarve":                              0.87,
	"TestSCIMPushEmitsPerEvent":                                             0.358,
	"TestSCIMPutReplacementSemantics":                                       0.414,
	"TestSCIMReconcileKeepsFreshOrigins":                                    5.324,
	"TestSCIMRedactsIdPStrings":                                             0.445,
	"TestSCIMRefusalOwnershipAcrossRealWire":                                0.845,
	"TestSCIMRefusesDirectionControlInUserName":                             0.416,
	"TestSCIMRestoreDrill":                                                  4.481,
	"TestSCIMRetirementUsesProofScopedBindingPrincipal":                     0.431,
	"TestSCIMStalenessThreshold":                                            0.381,
	"TestSCIMSyncInvalidatesSessions":                                       0.369,
	"TestSCIMTeardownPhaseOrder":                                            0.845,
	"TestSCIMTransitionTable":                                               0.295,
	"TestSCIMTwoBindingRace":                                                0.574,
	"TestSCIMUserLifecycle":                                                 0.306,
	"TestSCIMWireAdmission":                                                 0.413,
	"TestSCIMWireAdmissionOverHTTP":                                         1.261,
	"TestSCIMWireAttachIsIndistinguishable":                                 0.428,
	"TestSCIMWireIsNotMFAMandatory":                                         0.0,
	"TestSCIMWireMismatchOverDiscovery":                                     0.304,
	"TestSCIMWirePageMaterializationBound":                                  2.48,
	"TestSCIMWirePaging":                                                    0.298,
	"TestSCIMWireRefusesNothingBeforeAuthenticating":                        0.438,
	"TestSCIMZeroAuthorityOnCreate":                                         0.651,
	"TestSSHCertificatesLifecycle":                                          0.893,
	"TestSSHRotateCARefusesAnEarlierKey":                                    0.414,
	"TestScanningCanarySweep":                                               0.812,
	"TestScanningCriteriaMatrixIsComplete":                                  1.225,
	"TestSecretOccurrenceBatches":                                           0.332,
	"TestSecretOccurrenceRecordIsIdempotent":                                0.443,
	"TestSelectedDefinitionGroupCreationDoesNotRevealExcludedPresence":      0.512,
	"TestSelectedEnvironmentDefinitionAndInitialDraft":                      0.494,
	"TestSelfConfigCLIReauthPreservesExactDecision":                         0.709,
	"TestSelfConfigPasskeyRequiresUserVerification":                         0.64,
	"TestSelfConfigReauthExactDecision":                                     0.553,
	"TestSelfConfigSeedReencryptCAS":                                        0.389,
	"TestSelfConfigSeedReencryptRetireFence":                                0.813,
	"TestSelfConfigSeedReencryptRoundTrip":                                  0.396,
	"TestSelfConfigSetupCreatesAnOrdinaryProtectedProject":                  0.343,
	"TestSelfSessionSurfaceConfinesForeignArtifacts":                        0.082,
	"TestServiceAccountAggregateRollback":                                   0.805,
	"TestServiceAccountCreateAggregate":                                     0.354,
	"TestServiceAccountDeleteAggregate":                                     0.45,
	"TestServiceAccountDeleteSerializesMint":                                0.71,
	"TestSessionClockResolutionReuse":                                       3.863,
	"TestSharedLimiterWorkIsUniformForKnownAndUnknown":                      0.838,
	"TestSharingTheDirectoryFormulaDoesNotWidenTheCredential":               0.0,
	"TestShowHandoffFollowsEnvironmentNavigation":                           0.441,
	"TestShowHandoffReturnsBoundPolicy":                                     0.463,
	"TestSingleKeyGroupAssignmentDoesNotRevealOtherMembersPresence":         0.458,
	"TestSnapshotInsertsRetainProofBindingAndRollback":                      0.405,
	"TestStepUpBindingIsConsumed":                                           0.376,
	"TestStepUpDemandsARealFactorVerification":                              0.45,
	"TestStepUpElevates":                                                    0.628,
	"TestStepUpRefusesSupersededEpochTOTP":                                  0.696,
	"TestStepUpRevealIsSpentByValuePath":                                    0.339,
	"TestSupportedPostgresRestoreRejectsExhaustedSequences":                 3.573,
	"TestSupportedRestoreDestroysPendingAdapterMoveCredentials":             5.253,
	"TestTOTPConfirmSameStep":                                               0.67,
	"TestTOTPEnrolStartRevalidatesSession":                                  0.629,
	"TestTOTPOpensARevealWindow":                                            0.727,
	"TestTOTPStepUpReplay":                                                  0.693,
	"TestTargetFootprintRefusalWorkHidesExistence":                          0.58,
	"TestTemplateExpansion":                                                 0.393,
	"TestTenantRoutesDeclareForbiddenOnlyForMFA":                            0.025,
	"TestThePasskeyRouteIsNotAnEnvironmentOracle":                           0.723,
	"TestTheTOTPRouteIsNotAnEnvironmentOracle":                              0.644,
	"TestThrottleCrossingFollowsTheIdentifier":                              1.176,
	"TestThrottleCrossingNamesTheSelectedAccount":                           0.859,
	"TestThrottleCrossingResolvesEmailAccount":                              0.873,
	"TestTransitAdmissionLockAllowsForeignKeyChecksAndSerializesAdmissions": 0.444,
	"TestTransitConcurrentCreateHonorsEnvironmentLimit":                     0.373,
	"TestTransitEndToEnd":                                                   0.811,
	"TestTransitGeneratedStateListScopeAndCAS":                              0.414,
	"TestTransitKeyNamesOnlyTenantCallers":                                  0.334,
	"TestTransitMLDSA65APILifecycle":                                        0.617,
	"TestTransitMLDSA65EndToEnd":                                            1.823,
	"TestTransitPublicSurfaceMLDSA65Postgres":                               24.22,
	"TestTransitPublicSurfaceMLDSA65SQLite":                                 9.063,
	"TestTransitPurgeFencesDelayedCancellation":                             0.37,
	"TestTransitRotationCountsRetainedVersions":                             0.449,
	"TestTransitTrimFencesConfigurationAndPreservesUnprocessedMaterial":     0.455,
	"TestTransitVerifyCustodyAvailability":                                  0.462,
	"TestTwoInstancesDirectoryAndWorkspace":                                 2.173,
	"TestUnavailableExternalIdentityCannotAuthorizePasskeyRemoval":          1.968,
	"TestUnavailableExternalIdentityCannotAuthorizeUnlink":                  2.108,
	"TestUnenrolledAllowedByPolicy":                                         0.451,
	"TestUnenrolledIsGatedIntoSetup":                                        0.628,
	"TestUnicodeParameterContractChargesBytes":                              0.514,
	"TestUnknownLoginArtifactIsRefusedBeforeVerification":                   0.23,
	"TestValueCellNamesUpdatedBy":                                           0.397,
	"TestVaultConcurrentCrossSurfaceReservationsHaveOneWinner":              0.289,
	"TestVaultCrossSurfaceCustodyGuardsReserveAndPrepare":                   0.349,
	"TestWebAuthnCeremonyExpiry":                                            0.702,
	"TestWebAuthnClone":                                                     0.622,
	"TestWebAuthnDeleteAccountScoped":                                       0.626,
	"TestWebAuthnEnrolProof":                                                0.875,
	"TestWebAuthnLoginHandleMismatch":                                       0.58,
	"TestWebAuthnLoginNoAccountThrottle":                                    0.727,
	"TestWebAuthnPasskeyOnlyPostgres":                                       1.196,
	"TestWebAuthnPasskeyOnlySQLite":                                         0.441,
	"TestWebAuthnProofPossessionFirst":                                      0.784,
	"TestWebAuthnReauthBindingMismatch":                                     0.519,
	"TestWebAuthnRoundtrip":                                                 0.716,
	"TestWebAuthnStepUpReauth":                                              0.701,
	"TestWebAuthnStepUpThrottle":                                            0.673,
	"TestWebAuthnSyncedNotFlagged":                                          0.745,
	"TestWebAuthnUVRefused":                                                 0.567,
	"TestWithinOneRefusalWindowRepeatsAfterTheWindowEnds":                   0.618,
	"TestWorkloadRevealHistoryPin":                                          0.459,
	"TestWorkspaceApprovalSerializesGenerationRevocation":                   1.49,
	"TestWorkspaceAssuranceAndStepUp":                                       0.434,
	"TestWorkspaceConsentConcurrentApprovalAndConsumption":                  0.406,
	"TestWorkspaceConsentOriginAndLiveness":                                 0.398,
	"TestWorkspaceRedemptionSerializesGenerationRevocation":                 1.483,
	"TestWorkspaceSessionIsAdmittedOnlyByAuthenticateCaller":                0.125,
	"TestWorkspaceSessionRefusesAForeignOrigin":                             0.058,
	"TestWorkspaceSessionsAreBoundToTheirRequestingOrigin":                  0.125,
	"TestZeroRemotesOriginateZeroConnections":                               0.61,
	"TestZeroWindowForcesAPasskeyPerDisclosure":                             0.743,
}

var (
	isolationTestTable  = regexp.MustCompile(`(?ms)^var isolationTestSeconds = map\[string\]float64\{\n.*?^\}\n|^var isolationTestSeconds = map\[string\]float64\{\}\n`)
	isolationSourceLine = regexp.MustCompile(`(?m)^const isolationWeightsSource = .*$`)
	// Top-level results only: a subtest name holds a slash. Tests CI skips
	// (real-provider and tagged suites) count as measured at their near-zero cost.
	isolationResultLine = regexp.MustCompile(`(?m)(?:^|\s)--- (?:PASS|SKIP): (Test[^\s/]+) \(([0-9.]+)s\)\s*$`)
	// Go reports a test's elapsed without its parallel subtests: they run
	// after its body returns. A subtest that paused is one of those. A top-level
	// test that paused runs beside the shard's other paused tests.
	isolationPauseLine   = regexp.MustCompile(`(?m)(?:^|\s)=== PAUSE (Test\S+)\s*$`)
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
			if !strings.Contains(name, "/") {
				continue
			}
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
		// Paused top-level tests keep every slot busy together, so one costs its
		// shard its slot time, paused subtests included, divided by the slots.
		// That leaves out the tail of a long test that starts last, which the
		// budget's margin covers.
		var slotTime func(name string, seconds float64) float64
		slotTime = func(name string, seconds float64) float64 {
			for _, child := range children[name] {
				seconds += slotTime(child, elapsed[child])
			}
			return seconds
		}
		for _, match := range isolationResultLine.FindAllSubmatch(text, -1) {
			seconds, err := strconv.ParseFloat(string(match[2]), 64)
			if err != nil {
				return err
			}
			name := string(match[1])
			cost := wall(name, seconds)
			if seen[name] {
				cost = slotTime(name, seconds) / isolationTestParallel
			}
			samples[name] = append(samples[name], cost)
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
