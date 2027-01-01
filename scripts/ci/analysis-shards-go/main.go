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
		return errors.New("usage: analysis-shards race|fuzz|isolation|isolation-race --root DIR --shard N --shards N; all --root DIR --race-shards N --shards N [--race-packages PATH,...]; check-race-timings --root DIR --timings DIR; race-weights --root DIR --timings DIR --source TEXT; isolation-weights --root DIR --logs DIR --source TEXT")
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
	only := flags.String("race-packages", "", "comma-separated import paths to race, in at most race-shards shards (default: every package)")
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
	raced := packages
	if *only != "" {
		if raced, err = selectPackages(packages, strings.Split(*only, ",")); err != nil {
			return err
		}
		if *raceCount, err = raceShardsNeeded(raced, *raceCount); err != nil {
			return err
		}
	}
	plan, err := planAll(packages, raced, *raceCount, *shardCount)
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

// selectPackages returns the named packages in inventory order.
func selectPackages(packages []packageInfo, names []string) ([]packageInfo, error) {
	selected := slices.DeleteFunc(slices.Clone(packages), func(pkg packageInfo) bool {
		return !slices.Contains(names, pkg.ImportPath)
	})
	if len(selected) != len(names) {
		return nil, fmt.Errorf("race-packages names %d packages, the inventory holds %d of them", len(names), len(selected))
	}
	return selected, nil
}

// raceShardsNeeded returns the fewest shards, up to limit, whose longest one fits
// raceInvocationBudgetSeconds. A package that alone exceeds the budget gets the
// fewest shards that shorten the plan, so no shard is ever empty.
func raceShardsNeeded(packages []packageInfo, limit int) (int, error) {
	best, bestCost := 1, math.Inf(1)
	for count := 1; count <= limit && bestCost > raceInvocationBudgetSeconds; count++ {
		shards, err := planRace(packages, count)
		if err != nil {
			return 0, err
		}
		longest := 0.0
		for _, shard := range shards {
			longest = max(longest, shard.cost())
		}
		if longest < bestCost {
			best, bestCost = count, longest
		}
	}
	return best, nil
}

// planAll plans the race family over raced and the others over all packages.
func planAll(packages, raced []packageInfo, raceCount, shardCount int) (completePlan, error) {
	races, err := planRace(raced, raceCount)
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
	if err := checkPlanCoverage(raced, fuzz, isolation, plan); err != nil {
		return completePlan{}, err
	}
	return plan, nil
}

// checkPlanCoverage refuses a plan that does not run every target exactly
// once: each race package whole, or each of a split suite's targets; every
// fuzz target; every isolation test. It reads only the inventory and the
// rendered plan, never the placement, so a placement bug cannot hide here.
func checkPlanCoverage(raced []packageInfo, fuzz []fuzzTarget, isolation []isolationTest, plan completePlan) error {
	want := map[string]int{}
	for index := range raced {
		pkg := &raced[index]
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
		// Added in name order: a float sum in map order differs in its last
		// bits between runs, and nearly equal shards would then swap.
		measured := 0.0
		for _, name := range slices.Sorted(maps.Keys(weights)) {
			measured += weights[name]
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
	// running are the targets the stream was cut off in while they ran: it holds
	// no later time for them, so what targets records is only a lower bound.
	running []string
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
		} else if !invocation.finished {
			invocation.running = append(invocation.running, name)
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
		// Work the planner does not weigh whose end the stream never saw.
		var open []string
		if weights, split := raceTargetSeconds[invocation.pkg]; split {
			// The planner already weighs an unlisted target at one second, so
			// only the time beyond that is untimed.
			for name, seconds := range invocation.targets {
				if _, ok := weights[name]; !ok && seconds > 1 {
					untimed += seconds - 1
					slow[name] = seconds
				}
			}
			for _, name := range invocation.running {
				if _, ok := weights[name]; !ok {
					open = append(open, name)
				}
			}
		} else if _, ok := racePackageSeconds[invocation.pkg]; !ok && !raceExcluded[invocation.pkg] {
			// The same one-second fallback weighs an unlisted whole package.
			untimed = max(0, invocation.packageSeconds-1)
			slow["the whole package"] = invocation.packageSeconds
			// A stream cut off before any output names no package and did no work.
			if !invocation.finished && invocation.pkg != "" {
				open = []string{"the whole package"}
			}
		}
		if untimed > raceUntimedLimitSeconds {
			names := slices.SortedFunc(maps.Keys(slow), func(a, b string) int { return cmp.Or(cmp.Compare(slow[b], slow[a]), strings.Compare(a, b)) })
			for index, name := range names {
				names[index] = fmt.Sprintf("%s %.0fs", name, slow[name])
			}
			problems = append(problems, fmt.Sprintf("%s (%s): %.0fs untimed: %s", invocation.pkg, filepath.Base(invocation.file), untimed, strings.Join(names, ", ")))
		}
		if len(open) > 0 {
			slices.Sort(open)
			problems = append(problems, fmt.Sprintf("%s (%s): incomplete timing coverage, cut off while running: %s", invocation.pkg, filepath.Base(invocation.file), strings.Join(open, ", ")))
		}
	}
	if len(problems) == 0 {
		return nil
	}
	return fmt.Errorf("race work the planner weighs at one second each exceeds %.0fs per invocation, or could not be timed:\n  %s\n"+
		"A cut-off invocation alone needs no new weights. Otherwise regenerate them from the race-timings-* artifacts of a run whose race invocations all passed (this check may be red):\n"+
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
// split suites: a whole package nearing the budget must be split through
// test-race-packages.sh's split-suite allowlist and raceTargetSeconds entries.
const raceInvocationBudgetSeconds = 600.0

// raceWeightsSource names the passing full race runs whose race-timings
// artifacts last regenerated racePackageSeconds and raceTargetSeconds, the
// last-applied run first: a run's observed entries replace the earlier run's,
// and entries only the earlier run observed keep its weights. Regenerate both
// with this planner's race-weights command, never by hand; the race shard
// job's check-race-timings step fails when untimed work outgrows
// raceUntimedLimitSeconds, which means the tables are stale again.
const raceWeightsSource = "ci-dev-race run 53064910166 on dev 51d02d3a5 (2027-01-01)"

// racePackageSeconds holds package-level JSON elapsed, summed across the
// race-timings artifacts of the last-applied raceWeightsSource run that observed
// the package.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                         322.751,
	"api/apigen":                                  0.0,
	"api/omitzero":                                1.601,
	"cmd/bench-scan":                              1.028,
	"cmd/hikyo":                                   1.264,
	"cmd/hikyo-receiver-example":                  1.062,
	"internal/adapter":                            1.046,
	"internal/adapter/awssm":                      2.518,
	"internal/adapter/awssm/awssmtest":            1.046,
	"internal/adapter/cloudflare":                 1.038,
	"internal/adapter/encryptedwebhook":           14.819,
	"internal/adapter/forgejo":                    1.379,
	"internal/adapter/githubactions":              5.341,
	"internal/adapter/gitlab":                     1.261,
	"internal/adapter/sealedwebhook":              3.249,
	"internal/adapter/vaultkv":                    1.368,
	"internal/admission":                          2.112,
	"internal/app":                                5974.15,
	"internal/audit":                              1.042,
	"internal/auditexport":                        1.154,
	"internal/authz":                              3.899,
	"internal/authz/gen":                          4.808,
	"internal/backupreceipt":                      1.641,
	"internal/bench":                              1.04,
	"internal/boundary":                           7.002,
	"internal/bridgerevocation":                   6.218,
	"internal/buildcompat":                        1.087,
	"internal/cli":                                23.986,
	"internal/clientauth":                         1.074,
	"internal/clienterr":                          0.0,
	"internal/clienttrust":                        1.391,
	"internal/compose":                            1.51,
	"internal/config":                             4.473,
	"internal/configrollout":                      17.361,
	"internal/conformance":                        227.471,
	"internal/console":                            1.012,
	"internal/crypto":                             8.749,
	"internal/crypto/backup":                      35.025,
	"internal/crypto/sealedhook":                  8.523,
	"internal/crypto/webhookenvelope":             8.884,
	"internal/definitions":                        1.153,
	"internal/delivery":                           1.014,
	"internal/deliverytarget":                     3.347,
	"internal/devupgrade":                         3.304,
	"internal/diagnostics":                        1.016,
	"internal/disclose":                           1.021,
	"internal/domain":                             1.273,
	"internal/dotenv":                             1.035,
	"internal/dynamic":                            1.023,
	"internal/dynamic/postgres":                   1.012,
	"internal/encryptedreceiver":                  1.05,
	"internal/federationhttp":                     1.3,
	"internal/filedurability":                     0.0,
	"internal/filesync":                           1.625,
	"internal/freetext":                           1.015,
	"internal/hostupgrade":                        1.02,
	"internal/importer":                           19.478,
	"internal/jsonwire":                           1.01,
	"internal/jwkssource":                         1.073,
	"internal/lint/cmd/lintvet":                   0.0,
	"internal/localsocket":                        1.022,
	"internal/mail":                               1.465,
	"internal/mailtest":                           1.043,
	"internal/mailtest/cmd":                       0.0,
	"internal/mcpserver":                          5.786,
	"internal/modroot":                            1.015,
	"internal/multicall":                          0.0,
	"internal/netpolicy":                          1.018,
	"internal/oauth2rp":                           1.029,
	"internal/oidcfed":                            1.814,
	"internal/oidcrp":                             14.576,
	"internal/oidctest":                           1.305,
	"internal/oidctest/cmd":                       0.0,
	"internal/operation":                          1.017,
	"internal/operator":                           20.398,
	"internal/operator/api/v1alpha1":              35.525,
	"internal/operator/client":                    1.612,
	"internal/pairing":                            1.041,
	"internal/parameters":                         1.038,
	"internal/pathutil":                           1.015,
	"internal/pki":                                20.75,
	"internal/recoverybridge":                     2.222,
	"internal/releaseidentity":                    1.016,
	"internal/releasetrust":                       107.238,
	"internal/releasetrust/testfixture":           0.0,
	"internal/remotefetch":                        1.488,
	"internal/repscan":                            1.686,
	"internal/runtimeconfig":                      1.239,
	"internal/samlsp":                             2.479,
	"internal/samltest":                           0.0,
	"internal/scanning":                           1.042,
	"internal/scanning/bench":                     1.015,
	"internal/scanning/corpus":                    0.0,
	"internal/scanning/gen":                       1.024,
	"internal/schema":                             1.195,
	"internal/scimproto":                          1.068,
	"internal/sealedreceiver":                     1.049,
	"internal/securefile":                         1.015,
	"internal/securitydeployment":                 18.68,
	"internal/securityfeed":                       2.538,
	"internal/securitymaintenance":                3.418,
	"internal/securitystatus":                     1.056,
	"internal/selfupdate":                         58.455,
	"internal/server":                             15.225,
	"internal/service":                            802.646,
	"internal/sshca":                              4.774,
	"internal/storagehealth":                      1.391,
	"internal/store":                              625.36,
	"internal/store/auditrow":                     1.014,
	"internal/store/authn":                        1.016,
	"internal/store/keyring":                      0.0,
	"internal/store/migrate":                      663.276,
	"internal/store/pgbatch":                      1.009,
	"internal/store/pggen":                        0.0,
	"internal/store/rowsec":                       2.396,
	"internal/store/sqlitegen":                    0.0,
	"internal/store/tx":                           21.751,
	"internal/store/upgrade":                      1576.911,
	"internal/testutil/fixtureref":                1.171,
	"internal/testutil/reflectx":                  0.001,
	"internal/testutil/sealfixture":               0.0,
	"internal/testutil/socketdir":                 1.021,
	"internal/tlspolicy":                          6.807,
	"internal/tlstest":                            0.0,
	"internal/transit":                            1.087,
	"internal/transit/transittest":                0.0,
	"internal/updatecheck":                        3.601,
	"internal/updater":                            1.06,
	"internal/upgradeassembly":                    1.208,
	"internal/upgradebundle":                      1.486,
	"internal/upgradebundle/testfixture":          0.0,
	"internal/upgradecompat":                      9.002,
	"internal/upgradecustody":                     574.98,
	"internal/upgradegate":                        2975.872,
	"internal/upgradegate/testfixture":            69.529,
	"internal/upgradegate/testfixture/racesqlite": 0.0,
	"internal/webauthnrp":                         1.073,
	"internal/webauthntest":                       1.025,
	"internal/webui":                              0.0,
	"scripts/acceptance/github-contract":          2.185,
	"scripts/acceptance/mcp-fixture":              1.672,
	"scripts/ci":                                  1091.076,
	"scripts/ci/analysis-shards-go":               103.28,
	"scripts/ci/api-freeze-guard":                 0.0,
	"scripts/ci/autoretry":                        1.886,
	"scripts/ci/benchmark":                        6.485,
	"scripts/ci/chartdoctor":                      3.322,
	"scripts/ci/chartfixture":                     1.084,
	"scripts/ci/checksuites":                      1.062,
	"scripts/ci/ci-auto-retry":                    0.0,
	"scripts/ci/codspeed-budget":                  0.0,
	"scripts/ci/codspeed-verify":                  1.05,
	"scripts/ci/feedback-reuse-size":              1.013,
	"scripts/ci/host-upgrade-helper":              0.0,
	"scripts/ci/hybridget":                        1.044,
	"scripts/ci/mcp-conformance-server":           0.0,
	"scripts/ci/networkpolicyfixture":             1.011,
	"scripts/ci/pr-benchmark-control":             0.0,
	"scripts/ci/pr-gate":                          54.111,
	"scripts/ci/prepare-lint-cache":               1.055,
	"scripts/ci/qualification":                    12.017,
	"scripts/ci/queue-report":                     1.907,
	"scripts/ci/registryfixture":                  0.0,
	"scripts/ci/retire-runs":                      1.134,
	"scripts/ci/review-lint":                      21.626,
	"scripts/ci/run-job-steps":                    4.227,
	"scripts/ci/securitycomposerehearsal":         1.07,
	"scripts/ci/source-proof":                     47.185,
	"scripts/ci/unattendedfixture":                1.07,
	"scripts/ci/unattendedfixture/inspect":        0.0,
	"scripts/ci/workflow-lint":                    1.023,
	"scripts/mcp-production-client":               1.072,
	"scripts/mcp-public-smoke":                    1.271,
	"scripts/operator-floor":                      2.927,
	"scripts/ops-floor":                           1.031,
	"scripts/release":                             1.249,
	"scripts/release/assemble-upgrade":            254.34,
	"scripts/release/compatibility":               0.0,
	"scripts/release/embed-compatibility":         28.028,
	"scripts/release/nightly":                     1.473,
	"scripts/release/oci":                         3.669,
	"scripts/release/recovery-bridge":             0.0,
	"scripts/release/stable":                      32.303,
	"scripts/security/alert-route":                1.611,
	"scripts/security/artifact-harness":           1.661,
	"scripts/security/release-evidence":           1.116,
	"scripts/self-config-inventory":               0.0,
}

// raceTargetSeconds holds hosted top-level target proportions from the same
// artifacts. Observed paused targets retain the existing
// four-wide parallel allowance; subtest events are excluded to avoid counting
// parent and child elapsed twice. Unobserved source targets keep prior weights.
// The planner discovers every target, including fuzz seeds and
// runnable examples, and gives missing weights its one-second fallback, so
// targets measured at one second or less are omitted. Each split suite is
// scaled to racePackageSeconds. Keep internal/lint whole so its repository
// load is not repeated across processes. api, scripts/ci,
// internal/store/migrate and internal/upgradecustody are split because each
// outgrew the per-invocation budget as one process. Updating these estimates changes
// placement only, never the target union or DB scheduling.
var raceTargetSeconds = map[string]map[string]float64{
	"api": {
		"TestAuthorizationOperationArtifactEligibilityDerivesFromEmbeddedContract": 2.55,
		"TestDeveloperCredentialCeremoniesSupportFullCatalogue":                    1.8,
		"TestFreezeAllowsBothReauthAmendmentsTogether":                             6.02,
		"TestFreezeAllowsOnlyTheAccessReauthAmendment":                             31.71,
		"TestFreezeAllowsOnlyTheDeclaredClassChanges":                              32.92,
		"TestFreezeAllowsOnlyTheDynamicClassAmendment":                             15.69,
		"TestFreezeAllowsOnlyTheMLDSA65Amendment":                                  32.67,
		"TestFreezeAllowsOnlyTheMintReauthAmendment":                               40.41,
		"TestFreezeContractRefusesForbiddenChanges":                                1.19,
		"TestFreezeContractRefusesForbiddenChangesInTheRealSpec":                   58.84,
		"TestFreezeGateIsGreenAgainstAnIdenticalDocument":                          3.79,
		"TestFreezeKnownFalseRefusals":                                             7.0,
		"TestFreezeMemoConcurrentCallers":                                          1.673,
		"TestFreezeMemoLeavesSharedDocumentsUntouched":                             30.0,
		"TestFreezeRejectsPropertyRemovalsRegardlessOfSunset":                      1.35,
		"TestMLDSA65EnumLocations":                                                 5.81,
		"TestMatchRequestRefusesAnUndescribedPath":                                 1.17,
		"TestMatchRequestResolvesTheContractRouteExactlyOnce":                      1.64,
		"TestNoServerSideProxyEndpointExists":                                      1.89,
		"TestOperationForDerivesArtifactEligibilityFromEmbeddedContract":           2.35,
		"TestParityExceptionClassPredicatesAreDisjointOnTheContract":               1.67,
		"TestParityGeneratedNameRuleMatchesTheClient":                              1.51,
		"TestParityRegistryCoversEveryOperationExactlyOnce":                        2.21,
		"TestParityRowsTheSPAReachesAreWebUIRows":                                  5.18,
		"TestParityWebUIRowsAreReachedByTheSPA":                                    4.97,
		"TestPreFreezeOpenEnums":                                                   1.13,
		"TestReauthEnumLocations":                                                  9.12,
		"TestSAMLContractSurfaceIsLocked":                                          1.83,
		"TestSAMLProviderInputHasNoJITSurface":                                     2.43,
		"TestSAMLProviderWarningsAreRequiredAndCodesAreOpen":                       1.53,
		"TestWorkloadRevealHistoryWireSurfaceStaysPinBound":                        1.66,
	},
	"internal/app": {
		"TestAManagedChangeBelowTheProtocolFloorKeepsTheServedGeneration":                 6.213,
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           46.51,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 10.888,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        196.45,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      24.53,
		"TestAdminAuthResourceOwnership":                                                  15.885,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       11.598,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  21.33,
		"TestAdminCreateRequiresFreshServerSeed":                                          28.29,
		"TestAdoptedBootNamesDifferingStartupInputs":                                      11.408,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 16.028,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     31.918,
		"TestAutomaticCustodyRefusesAKeyTheInstallationDoesNotPin":                        33.585,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     16.23,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          17.793,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        72.378,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.09,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         14.45,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               2.25,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       26.51,
		"TestBackupRestoreDiagnosticsLevels":                                              25.968,
		"TestBootDeadlineTurnsHealthzUnhealthyOnlyPastTheDeadline":                        18.72,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            27.47,
		"TestBootProbeResponsesSurviveInstallerTransitionBeforeServing":                   25.03,
		"TestBootRefusesARegistryBelowTheProtocolFloor":                                   11.525,
		"TestBootResourceOwnershipOnFailure":                                              26.058,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               25.02,
		"TestBootWarmsOpenAPIBeforeListening":                                             22.65,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       20.55,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  19.09,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            7.548,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.268,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             8.975,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   17.458,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     13.4,
		"TestBootstrapDeploymentRejectsReplacedAliasAndExpiredPrivateProof":               1.258,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           10.9,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       8.883,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       24.54,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       8.28,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           26.843,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        20.08,
		"TestCompatRolloutAuthorityIsAudited":                                             13.895,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        24.84,
		"TestCoordinatorFollowsTheRouteItSaved":                                           32.39,
		"TestCustodyBackupPolicyAgainstRealVault":                                         3.2,
		"TestDevBootGeneratesAndReusesRootKey":                                            19.45,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  24.84,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       20.74,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   13.13,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 18.53,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              16.665,
		"TestDisposedCandidateRestoresTheRetiredProbeSocket":                              20.49,
		"TestEmailInvitationFailureCountedAcrossActivation":                               19.79,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  8.123,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 50.59,
		"TestEquivalentAddressSpellingReusesTheLiveEndpoint":                              18.61,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  10.018,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   8.18,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   39.91,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              18.685,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                19.19,
		"TestInstallDefaultTLSProfile":                                                    14.765,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   19.838,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      5.198,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            9.443,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            25.353,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         26.99,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             25.38,
		"TestMigrateNeedsNoRootKey":                                                       24.09,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        27.075,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            7.96,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              15.273,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            16.128,
		"TestNativeEnrollmentIsIdempotent":                                                18.728,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          16.675,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          11.883,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 10.758,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 30.67,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               17.34,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         38.14,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 28.92,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        17.843,
		"TestNativeRollbackResumesFromRollingBack":                                        16.99,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   19.105,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            87.118,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                25.18,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  19.063,
		"TestNewerImageNamesTheResetOnlyForItsOwnEnrollment":                              15.51,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  15.168,
		"TestNextRootPreparationRejectsUnavailableSources":                                31.205,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 15.32,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           13.08,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              17.41,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             11.77,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               19.23,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                25.15,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         26.1,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     4.44,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   13.17,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          15.05,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                25.18,
		"TestOnlyTheHostUpgradeAsksForAnApplyBeforeItStarts":                              33.9,
		"TestOperationalListenerAnswersWhileMigrationIsBlocked":                           27.03,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               18.63,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             27.11,
		"TestOverlappingProbeSocketIsRetiredBeforeTheNarrowerPublicBind":                  20.62,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     17.4,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              14.52,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  22.83,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                25.16,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               17.49,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   25.24,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    17.41,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           6.97,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          13.81,
		"TestPassedFinalGateNeedsEveryCondition":                                          19.668,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  9.365,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              4.8,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       20.28,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  23.34,
		"TestPublicBindFailureReportsAFailedProbeRestore":                                 22.12,
		"TestPublicBindFailureRestoresTheRetiredProbeSocket":                              19.94,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           19.058,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                28.415,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             1.775,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           32.1,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              12.385,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   16.76,
		"TestRefusedBackupExportKeepsDueCheckError":                                       25.58,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          1.6,
		"TestRefusedFirstStartConfigurationBootsOnceCorrected":                            34.693,
		"TestRefusedTLSKeyModeOnEmptyStoreBootsOnceFixed":                                 13.993,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          17.093,
		"TestReplacementOperationalEndpointServesDuringBoot":                              15.35,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              1.253,
		"TestRestoreRefusesAnotherReleaseTrustBeforeWriting":                              14.06,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          19.23,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           1.065,
		"TestReusedProbeSocketStaysUnservedAsPublicAndCloseReturns":                       26.56,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             11.353,
		"TestRollbackJournaledResumesFromRollingBack":                                     23.593,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       2.553,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            1.998,
		"TestRollbackReadFailuresAreNotPermission":                                        24.01,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    21.333,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         84.968,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                27.028,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             22.945,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         129.93,
		"TestRotationSweepErrorsCarryTheirStage":                                          19.29,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              24.91,
		"TestRotationWorkerStopsWithItsContext":                                           24.47,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               9.46,
		"TestSchedulerHAThreeNodesOnePostgres":                                            1.61,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           19.54,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    407.04,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        15.22,
		"TestSecurityStageRefusesAHybridPolicyWhileTheSourceServes":                       83.91,
		"TestServeCancellationStopsBothListeners":                                         22.1,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             21.98,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      24.76,
		"TestServerDiagnosticsLevelsAndReadiness":                                         32.667,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                3.65,
		"TestSingletonReplacementBootUsesActualHAMode":                                    1.755,
		"TestSmallContainerDoesNotFailCandidateHealth":                                    23.61,
		"TestStaleEndpointServeErrorDoesNotStopHealthyServers":                            14.97,
		"TestStoredDefaultBudgetFollowsTheContainer":                                      19.08,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.09,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                121.578,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  23.448,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      20.72,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   1.48,
		"TestUnattendedUpgradeCheckRefusesASmallContainer":                                25.5,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     31.33,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              11.015,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   42.41,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          17.588,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     57.733,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   53.783,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  37.485,
		"TestUpgradeDrillDiagnosticsLevels":                                               29.648,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        37.593,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    62.608,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           8.705,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             74.738,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   9.665,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        23.528,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  24.92,
	},
	"internal/service": {
		"TestAckTokenForeignKeyringRejected":                                            14.72,
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                       17.69,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                               20.97,
		"TestAdapterAdoptSharedEnvironmentConsumesSingleDecisionOnce":                   13.54,
		"TestAdapterCeremonyErrorClassification":                                        1.82,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                   22.45,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                         1.18,
		"TestAdapterCreateAndAddTargetRefuseBeforeCredentialOrProviderWithoutCeremony":  1.3,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                       17.33,
		"TestAdapterMoveCredentialFailureRequiresAttentionAndCancelReconvergesOldRoute": 1.13,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                         4.35,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":                1.65,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                            1.64,
		"TestAdapterProviderGateUsesSecurityClock":                                      25.14,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                  2.46,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":              1.62,
		"TestApplyTargetMutationClassifiesUpdateAndMove":                                1.69,
		"TestApplyTargetMutationKeepsMovePolicyInsideService":                           1.29,
		"TestApplyTargetMutationRequiresCeremonyForUpdateAndMove":                       1.64,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                   3.72,
		"TestBackupRetentionCeilingAndRecovery":                                         6.15,
		"TestBackupRetentionFailuresPersist":                                            5.58,
		"TestBackupRetentionUncertaintyPreservesCandidates":                             6.515,
		"TestBuildCurrentStatePresenceEquivalence":                                      1.24,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":          3.035,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":              1.745,
		"TestCompleteRestoreClearsEveryRestoredOutboundCredential":                      18.87,
		"TestConcurrentFirstUseMintsOneKeyPerProject":                                   3.49,
		"TestDeliveryPollWork":                                                          6.14,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                        1.54,
		"TestDeveloperCredentialMintCapAndRevocation":                                   16.9,
		"TestDeveloperCredentialMintRequiresFreshCeremony":                              24.11,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                   2.26,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                             3.28,
		"TestEmailInvitationDispatchOutcomes":                                           3.19,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                      17.9,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                            2.12,
		"TestFillPageDensePaging":                                                       1.03,
		"TestFirstUseMintsAndRunsAgainOnce":                                             3.18,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                              12.98,
		"TestGroupMembershipIndexDoesNotReadPresence":                                   24.44,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                  1.13,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":          6.468,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                      1.325,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                     1.19,
		"TestIncidentCensusCountsRulesOfAGatedTarget":                                   18.91,
		"TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation":                     1.94,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                  2.96,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                     5.23,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                              2.11,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                     2.63,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                   4.373,
		"TestMintAndRerunIsBounded":                                                     1.19,
		"TestOrganizationSelectedRepositoryIDsAreVerifiedBeforeRoutingCommit":           24.45,
		"TestPostgresRoundTripsDoNotGrowPerKey":                                         3.65,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                   8.41,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                        14.235,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                     1.54,
		"TestPreparedServiceFixtureWritesStayInTheirCopy":                               1.1,
		"TestPresenceIndexEquivalence":                                                  1.07,
		"TestProjectSealerRequiresTheProjectsOwnProof":                                  5.03,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                      1.26,
		"TestRecordBackupRefusesChangedCiphertext":                                      2.46,
		"TestRefusalWorkHidesTheProjectKey":                                             24.44,
		"TestRerunAfterMintSeesAnExpiredSession":                                        2.99,
		"TestRotationOnAnotherNodeUnderHAFreshness":                                     3.87,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                              18.58,
		"TestRoutingPreflightRefusesStoredCredentialByShape":                            24.74,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                       1.98,
		"TestSealedOperationsUseOneTransaction":                                         7.49,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                         2.69,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                     3.555,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":              1.23,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":         1.033,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":             1.053,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                 1.208,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":       1.125,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                       3.493,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":           1.065,
		"TestSelfConfigHostRecoveryAuditsTLSDowngrade":                                  2.025,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                    1.275,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                 4.428,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":       1.065,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":             1.053,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":         1.315,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                              1.258,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":   1.065,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                 1.278,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                     1.255,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                       1.173,
		"TestSelfConfigNodeSeedHAMixedCertificatesNamesTheRemedy":                       1.12,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                      1.15,
		"TestSelfConfigOriginRecovery":                                                  10.76,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":               1.33,
		"TestSelfConfigPostgresLifecycle":                                               1.525,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                   1.125,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":           1.415,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                     1.41,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                  2.538,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                      1.52,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                         24.19,
		"TestVaultKVAdapterCreatePersistsMountIdentityAndMapsPaths":                     14.3,
	},
	"internal/store": {
		"TestAJobOfAClosedMoveSettles":                                    12.025,
		"TestAWSSharedKindAdoptionPostgres":                               1.163,
		"TestAdapterAdoptionClearsExpiredProviderFence":                   5.813,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":         4.215,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":               5.66,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":             5.69,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":           5.693,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                  5.658,
		"TestAdapterSlowWriteKeepsTheLock":                                1.695,
		"TestAdapterSuccessPersistsProviderWarnings":                      4.9,
		"TestAdapterWriteReplaysShareTheirWaits":                          1.633,
		"TestAdapterWritesPassAHeldLockForOneMinute":                      2.275,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":     12.155,
		"TestBackupHoldsThePolicies":                                      1.115,
		"TestCanonicalOriginAdoptionPostgres":                             6.243,
		"TestCanonicalOriginAdoptionSQLite":                               4.395,
		"TestCloudflareTargetsSQLite":                                     4.96,
		"TestConcurrentMoveAndAdapterDeletePostgres":                      3.32,
		"TestCoordinationPostgres":                                        1.013,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":     1.62,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":  1.325,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":   2.67,
		"TestGitLabAdoptionScopePostgres":                                 1.245,
		"TestKeyRotationInvariantsPostgres":                               1.108,
		"TestMoveReplacementUnsentReservationsPostgres":                   5.183,
		"TestMoveReplacementUnsentReservationsSQLite":                     2.52,
		"TestOpenSQLiteCapsConnectionPools":                               7.178,
		"TestOriginMoveEndpointIdentitySQLite":                            8.055,
		"TestPausedAdapterMovesPostgres":                                  12.41,
		"TestPausedAdapterMovesSQLite":                                    21.82,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":         1.995,
		"TestPostgresSerializedAdmissionRecoversFromFailedFenceLock":      1.318,
		"TestPostgresSourceProofBindsAliasAndExpires":                     1.22,
		"TestPostgresSourceProofRefusesRecoveryChange":                    1.905,
		"TestPostgresSourceProofRejectsClonedInstallation":                1.275,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                2.453,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":              5.16,
		"TestPostgresTimestampsAreUTC":                                    1.36,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":              1.64,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":    1.035,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                 5.058,
		"TestProjectLockReadsSmallTablesThroughIndexes":                   1.375,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                 6.6,
		"TestReleasedAdoptionRecoveryPostgres":                            5.318,
		"TestReleasedAdoptionRecoverySQLite":                              3.54,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations": 1.083,
		"TestRowSecurityKeepsPagePlans":                                   11.47,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":      4.925,
		"TestRuntimeRoleCannotChangeSchemaOrAudit":                        1.205,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                6.458,
		"TestSQLiteBeginFailuresReleaseOwnership":                         1.028,
		"TestSQLiteCanceledSettlementRetainsAdmission":                    6.863,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                 8.24,
		"TestSQLiteLookupsDoNotScanPrincipalsOrSnapshots":                 5.205,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":      23.73,
		"TestSQLiteSettlementPoolsAndErrors":                              20.75,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":             44.95,
		"TestSelfConfigPostgres":                                          5.39,
		"TestSelfConfigSQLite":                                            8.833,
		"TestStoppedMoveCanBeCanceledPostgres":                            3.94,
		"TestStoppedMoveCanBeCanceledSQLite":                              8.293,
		"TestTeardownMoveRefusalPostgres":                                 5.47,
		"TestTeardownMoveRefusalSQLite":                                   18.66,
		"TestTwoNodesRecordTheFirstWebhookProtocolFloor":                  1.193,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":       1.453,
		"TestVaultCrossSurfaceAdoptionPostgres":                           2.48,
		"TestVaultCrossSurfaceAdoptionSQLite":                             1.5,
	},
	"internal/store/migrate": {
		"TestAWSAdapterMigrationPostgres":                             1.28,
		"TestAWSAdapterMigrationSQLite":                               19.68,
		"TestAdapterAdoptionIndexesPostgres":                          1.06,
		"TestAdapterAdoptionIndexesSQLite":                            28.12,
		"TestAdapterCustodyRepairsPostgres":                           4.25,
		"TestAdapterCustodyRepairsSQLite":                             43.55,
		"TestAdapterEnvironmentChainRefusalPostgres":                  1.96,
		"TestAdapterEnvironmentChainRefusalSQLite":                    19.15,
		"TestAuditScopeIndexesPostgres":                               2.84,
		"TestAuditScopeIndexesSQLite":                                 25.19,
		"TestAuthorizationPendingIndexesPostgres":                     2.37,
		"TestAuthorizationPendingIndexesSQLite":                       40.51,
		"TestCLIReauthAccessHandoffMigrationSQLite":                   15.12,
		"TestCLIReauthMintHandoffMigrationPostgres":                   1.05,
		"TestCLIReauthMintHandoffMigrationSQLite":                     15.36,
		"TestEnvironmentEntryDeleteUsesSnapshotIndexPostgres":         1.38,
		"TestEnvironmentEntryDeleteUsesSnapshotIndexSQLite":           27.88,
		"TestGitHubAdapterSQLiteMigrationIsAtomicAndRetrySafe":        38.67,
		"TestIncidentAndCredentialIndexesPostgres":                    1.17,
		"TestIncidentAndCredentialIndexesSQLite":                      20.83,
		"TestInstallProfileMigrationPostgres":                         2.0,
		"TestInstallProfileMigrationSQLite":                           43.67,
		"TestMCPAuditOriginMigrationRollsBackSQLite":                  5.25,
		"TestPrincipalDeleteIndexesPostgres":                          1.47,
		"TestPrincipalDeleteIndexesSQLite":                            25.54,
		"TestProjectStorageReadsOneRowPostgres":                       1.02,
		"TestProjectStorageReadsOneRowSQLite":                         19.49,
		"TestProjectStorageSQLite":                                    23.32,
		"TestRetiredProviderPolicyMigrationPostgres":                  3.02,
		"TestRetiredProviderPolicyMigrationSQLite":                    5.86,
		"TestSCIMUsersAccountIndexPostgres":                           2.29,
		"TestSCIMUsersAccountIndexSQLite":                             45.42,
		"TestSQLiteAdapterTimestampMigrationNormalizesLexicalColumns": 18.96,
		"TestSealedWebhookProviderMigrationPostgres":                  1.2,
		"TestSealedWebhookProviderMigrationSQLite":                    36.73,
		"TestSocialSigninEmailValidityParitySQLite":                   8.75,
		"TestSocialSigninMigrationSQLite":                             9.06,
		"TestTransitMLDSA65MigrationPostgres":                         1.33,
		"TestTransitMLDSA65MigrationSQLite":                           19.39,
		"TestUpgradeOldToNewSQLite":                                   19.43,
		"TestWritePathIndexesPostgres":                                2.15,
		"TestWritePathIndexesSQLite":                                  46.82,
	},
	"internal/store/upgrade": {
		"TestAdmissionAfterFenceReadsTheCommittedState":                       3.26,
		"TestAdmissionRefusesChangedIdentityOrEpoch":                          1.18,
		"TestAdmissionStatesReadWriteByDefault":                               1.22,
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           6.1,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    5.88,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       6.67,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.15,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        5.86,
		"TestConfigurationIsCheckedEarlyExactlyAsLate":                        48.41,
		"TestConfigurationUnconvergedByJobsAndHops":                           554.67,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           4.75,
		"TestFenceStepsAsideForLongTransactions":                              2.43,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  22.38,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        55.91,
		"TestFreshReconciliationOnlyBeforePopulation":                         4.46,
		"TestLegacyGenesisAndMigrationTamper":                                 4.24,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            12.67,
		"TestManagedConfigurationMigrationAddsSettingsBothDatabases":          190.95,
		"TestManagedConfigurationMigrationBothDatabases":                      468.37,
		"TestManagedConfigurationMigrationKeepsValuesBothDatabases":           88.61,
		"TestManagedConfigurationMigrationRefusalsBothDatabases":              222.41,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.31,
		"TestMigrationRefreshesStoredDescriptions":                            26.94,
		"TestMigrationResumeRejectsCorruptHistoryBeforeTargetEffects":         1.37,
		"TestPostgresAdmissionBelongsToOneDatabase":                           1.45,
		"TestPostgresNonTableCatalogDriftRefuses":                             2.93,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.43,
		"TestRefreshTrustDoesNotFenceRuntimes":                                1.05,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      4.99,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                6.74,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      23.08,
		"TestRestoredConfigurationSetsThePendingRevisionAside":                134.42,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 6.04,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   3.33,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      4.83,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             41.54,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       4.09,
		"TestSnapshotRejectsAppliedHistoryDrift":                              4.49,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           7.6,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       35.5,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        4.84,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       48.3,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       53.93,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     38.74,
		"TestCustodyNeverReplacesExistingKeys":                       20.28,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           10.83,
		"TestCustodyRefusesUnsafePathsAndFiles":                      4.02,
		"TestEncryptedCustodyRoundTripAndClose":                      16.26,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       6.1,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       37.9,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              89.07,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 43.77,
		"TestRootRotationKeepsAHybridBackupIdentity":                 91.18,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     64.07,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  37.2,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  6.535,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          49.623,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 12.91,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     59.74,
		"TestBundleRefusesAnotherInstallation":                                             20.205,
		"TestCustodyBundleGivesANewHostTheSameCustody":                                     10.815,
		"TestCustodyBundleHoldsTheRevocationRecordsOfOneMoment":                            14.228,
		"TestDecodeCustodyBundleRefusesAChangedBundle":                                     6.725,
		"TestDraftOperatorRotation":                                                        10.663,
		"TestDraftOperatorRotationNeedsAHealthyRelease":                                    15.288,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           130.48,
		"TestFailedSchemaWriteStepsWork":                                                   21.25,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         26.208,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          56.02,
		"TestGatePopulatedProcessCrashRoutes":                                              109.833,
		"TestGateProcessCrashRestart":                                                      40.978,
		"TestGateResumesAlongTheRouteItSaved":                                              84.66,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       21.113,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  83.2,
		"TestInstallCustodyKeepsAnExistingInstallation":                                    10.665,
		"TestInstallCustodyRefusesBeforeItWrites":                                          14.12,
		"TestInterruptedRootTransitionFinishesOnlyUnderTheNewRoot":                         71.48,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         22.973,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         8.185,
		"TestOperatorRotationCreatesNoDatabase":                                            5.31,
		"TestOperatorRotationJournalCrashResume":                                           14.905,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       9.928,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               15.208,
		"TestPackagedNightlyReleaseUpgrade":                                                54.113,
		"TestPostgresSignedGateCanonicalRendering":                                         6.88,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            43.12,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                72.31,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          35.043,
		"TestRefusedFirstStartKeepsStoredAdministrator":                                    15.938,
		"TestRefusedFirstStartWritesNothingAndBootsOnceCorrected":                          21.393,
		"TestRestoreAcrossARootChange":                                                     312.67,
		"TestRestoredStoreAndStartedUpgradeAreNotAskedForAnApply":                          93.76,
		"TestRestoredStoreKeepsItsRootUntilItRanAgain":                                     37.04,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     22.075,
		"TestResumeRefusesATamperedRouteLength":                                            22.38,
		"TestRootTransitionExportAndOfflineDrill":                                          97.66,
		"TestRootTransitionNeedsItsStatementAndThenRewritesTheRoot":                        84.14,
		"TestRootTransitionWithStaleConfigurationNeedsBothProofsAndKeepsTheFence":          58.45,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               82.51,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           13.34,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 19.468,
		"TestUnappliedConfigurationStopsAnUpgradeBeforeItWrites":                           101.66,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     18.235,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          17.703,
	},
	"scripts/ci": {
		"TestAffectedQueueGateRepeatsTheRacedPackages":                     2.64,
		"TestAppleNativeRunnerPolicy":                                      8.77,
		"TestAppleSigningPhaseTransferBindsSignedBytes":                    1.58,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":                 8.34,
		"TestCompatibilityUnchangedFixture":                                1.783,
		"TestCompleteShardWorkflowProvenanceAndMigration":                  9.215,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":                1.37,
		"TestCoverageInventoryRejectsExecutionReductions":                  8.858,
		"TestDesktopIsOffTheRequiredPaths":                                 1.06,
		"TestDesktopReleaseFixtures":                                       2.548,
		"TestDevActivationAndDiscoveryFixtures":                            3.533,
		"TestDevCloseIssuesScript":                                         2.1,
		"TestDevPushNarrowsOnlyADocsDeltaSinceTheLastCompleteGreenRun":     2.74,
		"TestDevRunLetsMainQueueGoFirst":                                   4.61,
		"TestDockerBoundedClampsToJobDeadline":                             9.02,
		"TestDockerBoundedLeavesNoDockerBehindWhenItIgnoresTERM":           6.02,
		"TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization": 2.24,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":              1.338,
		"TestEmulatorReadinessWindowClampsToJobDeadline":                   10.14,
		"TestEmulatorStartFailsFastWhenDockerCLIHangs":                     7.56,
		"TestEmulatorStartFailsFastWhenEndpointNeverAnswers":               4.36,
		"TestEmulatorStartRemovesOnlyItsOwnLabelledLeftover":               4.31,
		"TestFeedbackSupplyChainJobsAndMutations":                          1.28,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":                3.05,
		"TestGitOpsFixtureCoverageAdditionIsExact":                         4.82,
		"TestGoAffectedPackagesFixture":                                    1.47,
		"TestGoReuseDiskPreparationWorkflow":                               1.26,
		"TestInvariantsWorkflowRejectsMutations":                           3.64,
		"TestMailFixtureCoverageAdditionsAreExact":                         15.13,
		"TestMainOnlyConfiguration":                                        1.64,
		"TestMainRunsCheckOutOnlyReviewedRefs":                             2.04,
		"TestNarrowedRaceRunsEveryTestOfTheFullPlan":                       21.11,
		"TestNightlyDesktopShimCheck":                                      1.34,
		"TestNoBareBashTestRelyingOnErrexit":                               3.1,
		"TestPickerWaitsForTheWatchdogItsRunStarted":                       1.43,
		"TestPinnedToolReuseNormalizationRequiresExactSteps":               1.47,
		"TestPnpmReuseWorkflowRejectsRegressions":                          2.37,
		"TestPrePushHookFixture":                                           7.148,
		"TestPromotionQueueGateRecomputesTheBasePlan":                      1.09,
		"TestPromotionReusesOnlyWhatTheQueueWouldRepeat":                   19.44,
		"TestQueueBootstrapStatusConsistency":                              1.16,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":            3.71,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":               1.44,
		"TestQueueRetryOnlyRerunsFailedHeadPublishers":                     1.58,
		"TestQueueRetryWaitDoesNotSleepPastItsOwnDeadline":                 1.63,
		"TestQueueRetryWaitKeepsTheReserveForGroupJobs":                    1.54,
		"TestQueueRetryWaitLeavesRoomForTheBudgetReadAfterItsSleep":        1.39,
		"TestQueueRetryWaitReleasesHeldGroupJobsAfterOneReset":             1.09,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes":        2.22,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":                 2.25,
		"TestReleaseBinaryRetainsScannerSymbols":                           3.41,
		"TestReleaseFloorBenchImmutableSourceContract":                     2.01,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":                 2.12,
		"TestReuseBudgetModel":                                             60.64,
		"TestReusePolicyClassifiesRaceOnlyPerJob":                          8.47,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":                      4.378,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":                  8.388,
		"TestReusePolicyModulePathIsExact":                                 7.555,
		"TestReusePolicyNeverImportsYAMLFromTheCheckout":                   7.963,
		"TestReusePolicyParsesEverySaveStepForm":                           18.34,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                       5.068,
		"TestReusePolicyReadsWatchdogFiltersFromTheRescueStep":             7.983,
		"TestReusePolicyWatchdogSkipsOnlyRaceOnlyCallers":                  2.765,
		"TestReusePolicyWriterGuardIsExact":                                10.193,
		"TestReusePruneDeletesDeadEntriesOnly":                             1.593,
		"TestReusePruneHeadroom":                                           5.633,
		"TestSecurityPatchPlanFixture":                                     8.057,
		"TestSeedPrunesSupersededEntriesOnly":                              1.09,
		"TestSharedGoReuseWorkflowRejectsRegressions":                      3.06,
		"TestSnapshotResourceBoundsPreserveCoverage":                       2.23,
		"TestStartupWatchdogCoversEveryPullRequestTargetWorkflow":          1.43,
		"TestStaticInvariantsNeverSelectDatabaseSuites":                    1.58,
		"TestStaticInvariantsSelectTheRegistryAndBoundaryChecks":           1.51,
		"TestSupplyChainClassifierProbesConsumedData":                      1.948,
		"TestSupplyChainDataDirectoriesHaveASample":                        7.26,
		"TestSupplyChainDataHelpersMustNotRunArguments":                    5.2,
		"TestSupplyChainDirExemptionsHoldStructurally":                     27.525,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":             10.22,
		"TestSupplyChainExemptionsHoldStructurally":                        9.42,
		"TestSupplyChainFixtureInputsSelectTheJob":                         2.453,
		"TestSupplyChainGoExecsAreDeclared":                                9.48,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":                  33.73,
		"TestSupplyChainGuardsFailIndependently":                           14.813,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":           28.2,
		"TestSupplyChainImportedPackagesNameNoScripts":                     15.7,
		"TestSupplyChainNamedNotReadIsCurrent":                             11.81,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":                      72.285,
		"TestSupplyChainRunScanFollowsLoopVariables":                       5.413,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":               9.8,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":                 6.21,
		"TestVouchSyncFixture":                                             7.428,
		"TestWatchdogKeepsTickingWhileARunIsActive":                        2.37,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":               1.52,
		"TestWindowsVetAdditionIsExact":                                    2.69,
	},
}

// isolationWeightsSource names the runs whose isolation shard logs last
// regenerated isolationTestSeconds. Regenerate it with this planner's
// isolation-weights command, never by hand: save every isolation shard's job
// log of a green run (gh run view RUN --log --job JOB > DIR/sN.log) and pass
// the directory as --logs; the command refuses logs that miss any test.
// TestIsolationPlanStaysWithinBudget
// fails when new or slower tests push a shard past isolationShardBudgetSeconds.
const isolationWeightsSource = "run 51506427504 on main 9ca3132dc at three shards, isolation twice (2026-12-24)"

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
	"TestACeremonyIsBoundToItsPurpose":                                        0.758,
	"TestAMachineNeverReauthenticates":                                        0.753,
	"TestAWSAuthenticatedAPIAndCLILifecycle":                                  6.195,
	"TestAWSEmulatorPolicyStripping":                                          0.0,
	"TestAWSPhysicalNamespaceCrossKindConcurrentReservations":                 0.416,
	"TestAWSPhysicalNamespaceCrossProjectAbsentRemote":                        0.439,
	"TestAWSRealConsentObservationGuards":                                     0.7,
	"TestAWSRealConvergenceAssertionVocabulary":                               0.0,
	"TestAWSRealConvergenceAttemptBudget":                                     0.69,
	"TestAWSRealConvergenceRetry":                                             0.8,
	"TestAWSRealConvergenceRetryRefusals":                                     0.0,
	"TestAWSRealConvergenceRetrySeparatesClocks":                              0.0,
	"TestAWSRealCreationIdentityVisibility":                                   1.26,
	"TestAWSRealDeletionObservationBounds":                                    0.6,
	"TestAWSRealDeletionVisibility":                                           0.824,
	"TestAWSRealDiagnosticsFromCreateFailure":                                 0.0,
	"TestAWSRealDiagnosticsRejectUnboundedDetails":                            0.0,
	"TestAWSRealDrainClock":                                                   0.87,
	"TestAWSRealFinishLossDrain":                                              0.45,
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
	"TestAWSRealFixtureSingleUseRunClaim":                                     0.005,
	"TestAWSRealFixtureSmokeScope":                                            0.0,
	"TestAWSRealLabeledVersionDelivery":                                       0.01,
	"TestAWSRealMarkerReplayReadRetry":                                        0.654,
	"TestAWSRealMetadataObservationBounds":                                    0.7,
	"TestAWSRealMetadataVisibility":                                           0.11,
	"TestAWSRealOracleReadGuards":                                             0.31,
	"TestAWSRealOracleValueVisibility":                                        0.405,
	"TestAWSRealPartialConflictConsentVisibility":                             1.649,
	"TestAWSRealPartialConflictFlow":                                          0.843,
	"TestAWSRealReplayCannotCreate":                                           0.0,
	"TestAWSRealReplayCustodyImport":                                          0.0,
	"TestAWSRealReplayReceiptGuards":                                          0.0,
	"TestAWSSandboxScriptAcceptsEmulatorEndpoints":                            0.08,
	"TestAWSSandboxScriptProvisionPrintsRecovery":                             0.025,
	"TestAWSSandboxScriptProvisionRefusesExistingAlias":                       0.025,
	"TestAWSSandboxScriptProvisionRefusesMaliciousKeyARN":                     0.14,
	"TestAWSSandboxScriptRefusals":                                            0.205,
	"TestAWSSandboxScriptTeardownRevokesFirstAndStaysInNamespace":             0.06,
	"TestAWSSandboxScriptTeardownSecretSweep":                                 0.035,
	"TestAWSSecretsManagerEmulatorAcceptance":                                 5.815,
	"TestAWSSecretsManagerEmulatorLifecycle":                                  1.186,
	"TestAWSSecretsManagerRealSmoke":                                          0.0,
	"TestAWSSecretsManagerReplayProcess":                                      0.0,
	"TestAWindowExpiringDuringACopyIsNotSpent":                                0.693,
	"TestAccessConcurrentApprovals":                                           0.604,
	"TestAccessEmergencyPolicyCannotBypassGrantorBound":                       0.55,
	"TestAccessEmergencyRejectsDurationOverflow":                              0.383,
	"TestAccessExpiryAcrossNodes":                                             0.568,
	"TestAccessLifecycle":                                                     0.805,
	"TestAccessOperationalCountsUseReadTransaction":                           2.685,
	"TestAccessQueueReusesAuthorityWithinOneRead":                             3.485,
	"TestAccessQueueSelfApprovalAffordance":                                   0.351,
	"TestAccessVoteRefusesSupersededPolicy":                                   1.007,
	"TestAccessWhoCanCLI":                                                     0.903,
	"TestAccessWireQueryTrace":                                                1.46,
	"TestAccessWireUniformity":                                                0.708,
	"TestAccountBackoffIsIndistinguishableFromUnknown":                        1.166,
	"TestAccountProfileSelfService":                                           0.888,
	"TestAccountSecurityCannotSelfAuthorize":                                  0.795,
	"TestAccountSecurityMutationsPreserveTheBrowserArtifact":                  0.818,
	"TestAccountThrottleSpansIdentifiers":                                     1.023,
	"TestAdapterAWSSecretsManagerLifecycle":                                   2.979,
	"TestAdapterAdditionFencesActualOriginAndCredentialChanges":               1.835,
	"TestAdapterAdoptionCommitRechecksTemporaryRevealBothEngines":             0.415,
	"TestAdapterAdoptionConflictCountBindsConsentAndOwningChain":              0.414,
	"TestAdapterAttemptDeadlineRetainsDurableCustodyAndRunsNextTenant":        122.825,
	"TestAdapterClaimedGenerationAbortPreservesChainAndLeaseOwner":            0.837,
	"TestAdapterConfigGeneratedFindingsLatestCompletedGeneration":             0.43,
	"TestAdapterCoreCredentialEraseRefusesForeignScope":                       0.397,
	"TestAdapterCoreGeneratedQueriesBindOwningChain":                          0.391,
	"TestAdapterCredentialChangesRetireWorkWithoutBlockingSyncOrPublish":      2.488,
	"TestAdapterDurableProgressRequiresExactAcknowledgedRevisionAndCustody":   0.46,
	"TestAdapterDurableRetryResumesAcknowledgedPrefixAndNewJobRedelivers":     0.474,
	"TestAdapterEncryptedWebhookProtocolTwoEndToEnd":                          1.453,
	"TestAdapterGeneratedQueriesBindOwningChain":                              0.375,
	"TestAdapterGeneratedSnapshotInsertBindsParentChain":                      0.376,
	"TestAdapterMoveGeneratedQueriesRejectForeignChain":                       0.405,
	"TestAdapterMultiTargetSync":                                              0.628,
	"TestAdapterOriginCustodyAWSAuthorityClasses":                             0.466,
	"TestAdapterOriginCustodyConcurrentAWSRegionalAliases":                    0.433,
	"TestAdapterOriginCustodyContinuesPastFirstCandidatePage":                 0.817,
	"TestAdapterOriginCustodyGuardsReserveAndPrepare":                         0.504,
	"TestAdapterOriginCustodyRechecksLeaseAfterBlockedMetadata":               2.745,
	"TestAdapterPausedTeardownStillScrubsAndErasesCredential":                 1.198,
	"TestAdapterPostgresAdditionRechecksAfterParentLockWait":                  0.76,
	"TestAdapterPostgresAdditionRechecksAuthorityAfterParentLockWait":         1.69,
	"TestAdapterPostgresAdoptionRechecksSessionAfterTargetLock":               1.925,
	"TestAdapterPostgresBlockedRetryHonorsParentShutdown":                     1.67,
	"TestAdapterPostgresPreparationDeadlineRollsBackThenQueuesRetry":          1.7,
	"TestAdapterPostgresReserveAndKeepRemoteRemovalShareTargetFirstFence":     0.695,
	"TestAdapterProductionAuthorityTimeoutRetriesButRevocationTerminates":     7.953,
	"TestAdapterProviderListWaitCannotResurrectKeepRemoteRemovedCustody":      0.474,
	"TestAdapterRateWaitPublishCannotConvergeNewSourceWithOldAcknowledgement": 0.47,
	"TestAdapterReauthTOTPMixedPolicy":                                        0.609,
	"TestAdapterReauthWebAuthnBindsFullEnvironmentSet":                        0.641,
	"TestAdapterReauthWindowExactBinding":                                     0.526,
	"TestAdapterRetireCredentialJobsBindsAdapterAndOwningChain":               0.375,
	"TestAdapterRuntimeDirectGeneratedQueriesBindOwningChain":                 0.456,
	"TestAdapterRuntimeGeneratedActivationScopeAndEnvironmentBridge":          0.461,
	"TestAdapterRuntimeGeneratedCredentialErasePreservesRetainedCustody":      0.693,
	"TestAdapterRuntimeGeneratedFinishJobMarksOnlyScopedMoveTargets":          0.416,
	"TestAdapterRuntimeGeneratedIndeterminateEffectsPreserveLiveCustody":      0.391,
	"TestAdapterRuntimeGeneratedJournalScopeAndLeaseRefusal":                  0.439,
	"TestAdapterSettlementMatchesStoredClaimIdentity":                         1.338,
	"TestAdapterStaleRefuseCannotDeleteNewGenerationReservation":              0.423,
	"TestAdapterTransientPreparationSQLFailureRollsBackAndRetries":            0.546,
	"TestAdapterUpdateTargetRoundTrip":                                        0.399,
	"TestAdapterVaultKVEndToEnd":                                              0.0,
	"TestAdapterWorkerLockCustodyTargetBindsLiveLeaseAndOwningChain":          0.399,
	"TestAllProjectsRules":                                                    0.636,
	"TestAllProjectsRulesBound":                                               1.215,
	"TestAllProjectsRulesBoundCountsNames":                                    0.578,
	"TestAllProjectsRulesBoundWire":                                           1.078,
	"TestAllProjectsRulesConcurrentLastProjectDeletes":                        0.86,
	"TestAllProjectsRulesCreateRacesLastProjectDelete":                        0.775,
	"TestAllProjectsRulesCreateRacesProjectCreate":                            1.159,
	"TestAllProjectsRulesFutureProjectsHoldNames":                             0.446,
	"TestAllProjectsRulesMoveWidening":                                        0.38,
	"TestAllProjectsRulesResolve":                                             0.415,
	"TestAllProjectsRulesWire":                                                0.88,
	"TestAllowedNetworksAuthentication":                                       1.655,
	"TestAllowedNetworksAuthority":                                            0.373,
	"TestAllowedNetworksCallerAddress":                                        0.591,
	"TestAllowedNetworksConcurrentChanges":                                    0.545,
	"TestAllowedNetworksFloodDoesNotBlockRevocation":                          0.845,
	"TestAllowedNetworksOverMCP":                                              0.965,
	"TestAllowedNetworksRefusalSummaryBounds":                                 4.11,
	"TestApprovalEdges":                                                       0.746,
	"TestApprovalExpiryBatches":                                               0.828,
	"TestApprovalExpiryRejectsExpiredAndReusedOwner":                          0.446,
	"TestApprovalExpirySchedulerTakeover":                                     1.945,
	"TestApprovalFenceSerializesTakeover":                                     0.509,
	"TestApprovalPolicyNames":                                                 0.84,
	"TestApprovalRequestListKeepsActiveRowsAndBoundsHistory":                  0.864,
	"TestApprovalTargetMovementInvalidation":                                  0.51,
	"TestApprovalVoteRetryAcrossNodes":                                        0.535,
	"TestApprovalsLifecycle":                                                  0.53,
	"TestArtifactClassAdmissionWire":                                          0.763,
	"TestAttemptBucketChargeOrder":                                            0.963,
	"TestAttemptBucketsClearOnSuccessAndIgnoreUnknown":                        1.469,
	"TestAuditActorPreparedMutationDisablesReuse":                             0.05,
	"TestAuditActorReturningMutation":                                         0.63,
	"TestAuditActorSQLiteReturningBeforeScan":                                 0.045,
	"TestAuditActorTransactionOwnersAreIndependent":                           3.185,
	"TestAuditActorTransactionReuse":                                          1.41,
	"TestAuditCollectorProductRehearsal":                                      0.0,
	"TestAuditCore":                                                           57.92,
	"TestAuditExemptionsNameOnlyRegisteredEvents":                             0.0,
	"TestAuditExportDoesNotTruncateAboveThePageCap":                           0.105,
	"TestAuditExportReceiptWire":                                              1.288,
	"TestAuditExportSessionRevocationWire":                                    1.078,
	"TestAuditRefusalEmitterWaitsForStagingWriter":                            1.285,
	"TestAuditRetentionConcurrentExportFailsExplicitly":                       0.646,
	"TestAuditRetentionDrainsMultipleBatches":                                 0.486,
	"TestAuditRetentionExpiry":                                                0.401,
	"TestAuditRetentionPolicyFailurePreventsDeletion":                         0.671,
	"TestAuditRetentionReceiptFailureRollsBack":                               0.775,
	"TestAuditRetentionRejectsUnprovedDelete":                                 0.453,
	"TestAuditRetentionSnapshotWaitsForPruneReceiptCommit":                    1.335,
	"TestAuthenticationRefusalWireCompatibility":                              1.7,
	"TestAuthenticationRefusalWireUnconfirmedAccounting":                      2.21,
	"TestAuthorizeNeverReadsOrigins":                                          0.02,
	"TestAuthorizeReadsNarrowedGrants":                                        0.445,
	"TestAutomationPreviewLifecycle":                                          0.931,
	"TestBackupRestoreDrillHybridPostgres":                                    5.425,
	"TestBackupRestoreDrillHybridSQLite":                                      1.465,
	"TestBackupRestoreDrillPostgres":                                          5.485,
	"TestBackupRestoreDrillSQLite":                                            1.05,
	"TestBatchedListReadsMatchTheirPerRowReads":                               0.569,
	"TestBreakGlassGrant":                                                     0.488,
	"TestBreakGlassGrantHasNoNetworkRoute":                                    0.0,
	"TestBreakGlassHasNoNetworkRoute":                                         0.0,
	"TestBreakGlassResetFactors":                                              0.847,
	"TestBreakGlassRevokeAllSessions":                                         0.76,
	"TestBrowserFederationPreservesTheArtifact":                               0.576,
	"TestBrowserLoginMintsACSRFBoundSession":                                  0.785,
	"TestBulkWritesChargeTheDefaultBudgetBySize":                              1.361,
	"TestCLIAccessReauthHandoff":                                              0.89,
	"TestCLIAdapterReauthHandoff":                                             0.848,
	"TestCLIDisclosureHandoffPasskeyBinding":                                  0.649,
	"TestCLIDisclosureReauthHandoff":                                          0.778,
	"TestCLIHandoffPreservesProviderAssuranceWithLocalFactor":                 1.053,
	"TestCLIHandoffRechecksEnrolledFactor":                                    2.355,
	"TestCLILocalPasswordRequiresEnrolledFactor":                              1.125,
	"TestCLILocalPasswordWithPasskeyUsesBrowser":                              0.706,
	"TestCLILoginApprovalRevocation":                                          0.821,
	"TestCLILoginDevice":                                                      0.718,
	"TestCLILoginDeviceWireAdmission":                                         0.475,
	"TestCLILoginDoesNotDelegateCredentialEstablishment":                      2.064,
	"TestCLILoginExpiryAndConcurrentDevice":                                   0.846,
	"TestCLILoginFailureAudit":                                                0.513,
	"TestCLILoginFederated":                                                   0.484,
	"TestCLILoginLoopback":                                                    0.843,
	"TestCLILoginPasskey":                                                     0.702,
	"TestCLILoginRuntimeRecovery":                                             0.701,
	"TestCLILoginSAML":                                                        1.12,
	"TestCLILoginSuccessAudit":                                                1.479,
	"TestCLIMintReauthHandoff":                                                0.529,
	"TestCLIMintReauthHandoffTwoZeroWindowEnvironments":                       0.921,
	"TestCLISocialProviderAcceptance":                                         0.434,
	"TestCLISystemCARealAuthorizationConsumer":                                1.51,
	"TestCORSRequestsIssueNoAllowlistQueriesAfterSnapshot":                    0.05,
	"TestCacheDeclarationFindingsChecksExternalTestPackages":                  0.0,
	"TestCallbackAdmission":                                                   15.77,
	"TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded":                   0.313,
	"TestCataloguePresenceListAndDefinitions":                                 0.518,
	"TestCatalogueRevalidation":                                               0.45,
	"TestChromeIdentityOrg":                                                   0.541,
	"TestChromeIdentityProject":                                               0.483,
	"TestChromeIdentityWire":                                                  0.988,
	"TestClaim":                                                               2.934,
	"TestClaimOIDCAssurance":                                                  0.45,
	"TestComposeCLIDeliveryPostgres":                                          0.736,
	"TestComposeCLIDeliverySQLite":                                            2.185,
	"TestComposeCLIReconcile":                                                 0.895,
	"TestComposeCLIReconcilePostgres":                                         0.995,
	"TestComposeCLIRenderAndDoctor":                                           1.195,
	"TestComposeCLISyncApplyPendingRetry":                                     2.035,
	"TestComposeCLISyncBlastRadius":                                           0.955,
	"TestComposeCLISyncRematerializesWipedRuntime":                            0.91,
	"TestComposeOfflineRecoveryPostgres":                                      7.19,
	"TestComposeOfflineRecoverySQLite":                                        21.628,
	"TestConcurrentApprovalVotes":                                             0.57,
	"TestConcurrentCeremoniesSupersede":                                       0.873,
	"TestConfigFenceCost":                                                     5.855,
	"TestConfigFencePrecedesFederatedValidation":                              0.805,
	"TestConfigFenceReadFailureStaysUnavailable":                              0.789,
	"TestConfigFenceRefusesStaleRuntimes":                                     1.044,
	"TestConfigFenceUnderConcurrentCommit":                                    1.116,
	"TestConfiguredCatalogueLimits":                                           0.418,
	"TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting":               1.92,
	"TestContainmentAndPrivacyBothRequired":                                   1.153,
	"TestContainmentBetweenLoginReadAndWriteMintsNothing":                     1.045,
	"TestContainmentBetweenRecoveryReadAndWriteRefuses":                       1.001,
	"TestContainmentConsumesOutstandingAuthorities":                           1.315,
	"TestContainmentHidesEachAuthoritySource":                                 0.535,
	"TestContainmentHidesThePersonalOwnerFallback":                            1.186,
	"TestContainmentLookupsRefuseWithoutTheGenerationGate":                    0.82,
	"TestContainmentNetworkResetStillRefusesInstanceCapabilityHolder":         0.73,
	"TestContainmentNetworkResetSucceedsForOrgScopedCaller":                   0.809,
	"TestContainmentRacingResetMintsAnEstablishableAuthority":                 0.748,
	"TestContainmentRecoveryLookupServesResetAndEstablishmentOnly":            1.24,
	"TestContainmentRefusesEveryAuthorityAndReleaseNeverRevivesASession":      1.244,
	"TestContainmentReleaseNeverRevivesDelegationsOrSessions":                 0.888,
	"TestContainmentSurvivesRestore":                                          6.359,
	"TestContainmentSweepsAuthoritiesOfARestrictedPrincipal":                  0.939,
	"TestContractFormulasMatchTheOperationRegistry":                           0.0,
	"TestContractSecuredOperationsTakeAnArtifact":                             0.0,
	"TestCopyCommitsEachDestinationSeparately":                                0.491,
	"TestCopyFindingCapRefusesBeforeWriting":                                  0.616,
	"TestCopyRechecksStorageInTheDestinationTransaction":                      0.387,
	"TestCopyRefusesADestinationProtectedAfterItWasChecked":                   0.481,
	"TestCopyRefusesADestinationWhoseProtectionFlippedAfterItWasChecked":      0.538,
	"TestCopyRefusesAPartialKeyGroupBeforeWriting":                            0.526,
	"TestCopyRefusesForEveryDestinationBeforeWriting":                         0.613,
	"TestCopyRunsUnderOneDeadline":                                            0.46,
	"TestCopySourceTakesTheCeremony":                                          0.745,
	"TestCopyStoragePreflightCountsTheParameterContract":                      0.42,
	"TestCopyStoragePreflightJudgesTheNetChange":                              0.705,
	"TestCopyStoragePreflightRunsInCommitOrder":                               0.805,
	"TestCredentialEstablishCLIPolicyRefusal":                                 0.804,
	"TestCredentialEstablishIgnoresInertLocalProof":                           1.118,
	"TestCredentialEstablishInertPasswordCannotAuthorizeTOTP":                 0.996,
	"TestCredentialEstablishPasskeyAndPurposeWalls":                           0.955,
	"TestCredentialEstablishPasswordAndRecovery":                              1.654,
	"TestCredentialEstablishProviderRevocation":                               1.024,
	"TestCredentialEstablishStagedPasskeyExpires":                             0.921,
	"TestCredentialEstablishTOTPAndExpiry":                                    1.84,
	"TestCredentialEstablishTOTPIdentityAndPasskeyFloor":                      0.961,
	"TestCredentialEstablishTOTPSAMLLink":                                     0.834,
	"TestCredentialEstablishWrongIdentityAndLivePrecondition":                 0.804,
	"TestCredentialResetConcurrentDeveloperMint":                              0.784,
	"TestCredentialResetFootprintOrgA":                                        0.684,
	"TestCredentialResetFootprintOrgB":                                        0.685,
	"TestCredentialResetMFAMandatory":                                         0.624,
	"TestCredentialResetNetwork":                                              1.079,
	"TestCredentialResetTerminallyRevokesDeveloperCustody":                    1.375,
	"TestDEKCLICompletesRotation":                                             0.811,
	"TestDefinitions":                                                         1.11,
	"TestDefinitionsApplyAttributionKeepsKeySelectors":                        0.348,
	"TestDefinitionsApplyDeletingEveryEnvironmentWidens":                      0.515,
	"TestDefinitionsApplyEnvironmentChangesWidenTogether":                     0.534,
	"TestDefinitionsApplyEnvironmentDeleteAndRenameNarrows":                   0.415,
	"TestDefinitionsApplyEnvironmentDeleteLiveRows":                           0.488,
	"TestDefinitionsApplyEnvironmentDeleteWidening":                           0.423,
	"TestDefinitionsApplyEnvironmentNameWidening":                             0.424,
	"TestDefinitionsApplyGatesEachMachineOnce":                                0.383,
	"TestDefinitionsApplyIndependentWidenings":                                0.439,
	"TestDefinitionsApplyMoveIntoCreatedEnvironmentWidens":                    0.456,
	"TestDefinitionsApplyMoveIntoDeletedEnvironmentGainsNothing":              0.379,
	"TestDefinitionsApplySeveralMovesRefuseAsAPlan":                           0.406,
	"TestDefinitionsPlanAcceptsAStoredDirectionControl":                       0.336,
	"TestDefinitionsProjectDeletion":                                          0.41,
	"TestDeliveryAcknowledgedKeysAreRecorded":                                 0.453,
	"TestDeliveryAuthorizationMovementInvalidatesCursor":                      0.486,
	"TestDeliveryChangeTokenTracksTheManifest":                                0.061,
	"TestDeliveryConfigOnlyProjection":                                        0.454,
	"TestDeliveryCredentialExpiryIsFiniteOrAbsent":                            0.531,
	"TestDeliveryCursorFalsification":                                         0.441,
	"TestDeliveryCursorRoundTrip":                                             0.411,
	"TestDeliveryDeliversValuesUnderAuthority":                                0.493,
	"TestDeliveryOmitsSnapshotReceipts":                                       0.479,
	"TestDeliveryPinnedCurrentBecomingHistoricalInvalidatesCursor":            0.577,
	"TestDeliveryPinnedNonCurrentRequiresRevealHistory":                       0.593,
	"TestDeliveryTargetLifecycle":                                             0.524,
	"TestDeliveryTargetListIsolation":                                         0.645,
	"TestDeliveryTargetQuotaNoticeAcrossEnvironments":                         0.966,
	"TestDeliveryTargetRefusals":                                              0.643,
	"TestDeliveryTargetUniformNotFound":                                       0.415,
	"TestDeliveryUnauthorizedIsIndistinguishable":                             0.481,
	"TestDemoFlow": 3.075,
	"TestDeveloperAccountRestrictionCannotBeReversedByRelease":                    0.709,
	"TestDeveloperConcurrentDisclosureAndRevocation":                              0.888,
	"TestDeveloperConcurrentMintCannotExceedInstanceCap":                          0.89,
	"TestDeveloperCredentialCurrentAuthorityAndExpiry":                            0.713,
	"TestDeveloperCredentialListKeepsLiveRowsAndBoundsHistory":                    0.738,
	"TestDeveloperCredentialMintRefusalParity":                                    0.515,
	"TestDeveloperCredentialPasskeyMintAndClosedDelivery":                         0.749,
	"TestDeveloperDeliveryReadsTheAuthoritysOrgGrants":                            0.565,
	"TestDeveloperForeignScopeRefusalParity":                                      0.41,
	"TestDeveloperLifetimeCeilingReadRequiresOnlyEnvironmentRead":                 0.664,
	"TestDeveloperLogoutAndExplicitSessionRevocation":                             0.756,
	"TestDeveloperNarrowKeyRuleCannotConsentToFutureKeys":                         0.712,
	"TestDeveloperProtectionIsTerminalAndEnvironmentScoped":                       0.689,
	"TestDeveloperProviderRevocationSurvivesParentLogout":                         0.958,
	"TestDeveloperSCIMAccessLossIsTerminalAndOrgScoped":                           0.433,
	"TestDeveloperUnknownCredentialFloodBoundsDurableRefusals":                    0.476,
	"TestDeveloperWholeEnvironmentRulesAndTerminalAuthorityLoss":                  0.775,
	"TestDeveloperZeroWindowRequiresPasskeyAtOpeningAndMint":                      0.998,
	"TestDisabledRuleListsAndRevokes":                                             0.41,
	"TestDocumentRemoteOriginsRequireLiveDirectoryProof":                          0.361,
	"TestDynamicMintCheckedTTL":                                                   0.42,
	"TestDynamicRenewalAmbiguityAndOptIn":                                         0.491,
	"TestDynamicRenewalCeiling":                                                   0.474,
	"TestDynamicRenewalCheckedTTL":                                                0.473,
	"TestDynamicRenewalClaimFence":                                                0.449,
	"TestDynamicRenewalConcurrentCeilings":                                        0.455,
	"TestDynamicRenewalRealPostgresValidity":                                      0.819,
	"TestDynamicRenewalRetryAndAuthorization":                                     0.456,
	"TestDynamicRuntimeGeneratedFenceAndSubsecondDeadline":                        0.496,
	"TestDynamicTTLCorruptCeilingStillCleansUp":                                   1.915,
	"TestDynamicTTLCorruptQueuedRenewal":                                          0.46,
	"TestDynamicTTLCorruptUnknownRenewalWithoutCredential":                        0.449,
	"TestDynamicTTLLargestAndNormalLifetimes":                                     0.453,
	"TestDynamicTTLOmittedCorruptCeiling":                                         0.396,
	"TestElevationHonoursTheEnvironmentsOwnWindow":                                0.105,
	"TestEmailInvitations":                                                        1.061,
	"TestEmailLoginCanonicalThrottle":                                             0.909,
	"TestEnrolmentGateCredentialInventory":                                        1.001,
	"TestEnvironmentDeleteCertificates":                                           0.425,
	"TestEnvironmentDeleteLiveLease":                                              0.488,
	"TestEnvironmentDeleteOrphanConfigureFence":                                   0.51,
	"TestEnvironmentDeleteRefusalRollsBackCertificatePurge":                       0.451,
	"TestEnvironmentDeleteRefusalTruncates":                                       0.448,
	"TestEnvironmentDeleteReportsEveryBlockingKind":                               0.518,
	"TestEnvironmentDeleteWideningExceptRules":                                    0.53,
	"TestEnvironmentDeleteWideningShapes":                                         0.491,
	"TestEnvironmentDeletionReleasesOnlyScopedGrants":                             0.469,
	"TestEnvironmentNameWideningGatesMachines":                                    0.424,
	"TestEnvironmentNameWideningGatesMachinesOnOneDecision":                       0.428,
	"TestEnvironmentNameWideningGatesMixedDisclosureClasses":                      0.449,
	"TestEnvironmentNameWideningMachineGateNeedsSteppedUpInstanceAuthority":       0.48,
	"TestEnvironmentNameWideningMachinesWithoutSecretPlaintext":                   0.465,
	"TestEnvironmentNameWideningRefusesHistoricalPlaintextOnCreate":               0.413,
	"TestEnvironmentNamesWidenRules":                                              0.734,
	"TestEnvironmentParametersDeliveryAndHistory":                                 0.549,
	"TestEnvironmentRenameConfirmNeedsSteppedUpInstanceAuthority":                 0.453,
	"TestEnvironmentRenameConfirmsManageAccessGain":                               0.449,
	"TestEnvironmentRenameWideningKeepsKeySelectors":                              0.415,
	"TestEveryRouteIsConfinedByOpenAPIOrPinnedAsOperational":                      0.0,
	"TestExportAfterInterruptedExportPostgres":                                    9.317,
	"TestExportAfterInterruptedExportSQLite":                                      2.005,
	"TestExportAuditSeparatesPublicParametersFromSecretDisclosure":                0.493,
	"TestExternalAWSCallTypedErrorsAndPrivacy":                                    0.02,
	"TestFailedLoginWithDeadCookieKeepsDedicatedOwnershipAndNoProse":              1.625,
	"TestFederatedSignup":                                                         2.075,
	"TestFederatedSignupLandings":                                                 1.31,
	"TestFederatedSignupOneQueryPath":                                             1.035,
	"TestFederatedSignupRetryRefundsCharge":                                       1.335,
	"TestFederationAgainstEachIssuerType":                                         0.688,
	"TestFederationBindingImmutability":                                           0.525,
	"TestFederationBindingIsListedWithItsIdentity":                                0.568,
	"TestFederationCABundleCannotChangeMidFlight":                                 0.145,
	"TestFederationCABundleRoundTrip":                                             0.291,
	"TestFederationClaimTypeIsNotFolded":                                          0.13,
	"TestFederationDedicatedRefusalIsNotDuplicated":                               0.98,
	"TestFederationEditUndoneMidFlightIsRefused":                                  0.408,
	"TestFederationIssuerDeleteGuard":                                             0.541,
	"TestFederationIssuerGrammarRefusesNonIssuerURLs":                             0.16,
	"TestFederationIssuerPolicyCannotGoStale":                                     0.71,
	"TestFederationJWKSStalenessBound":                                            0.305,
	"TestFederationKeySourceChangeEndsCachedTrust":                                3.235,
	"TestFederationKeySourceRoundTrip":                                            0.586,
	"TestFederationOutageDoesNotSerializeIssuers":                                 0.305,
	"TestFederationPinsNestedKubernetesUID":                                       0.18,
	"TestFederationRefusesPlaintextJWKS":                                          0.325,
	"TestFederationRefusesPullRequestEvents":                                      0.606,
	"TestFederationRequiresImmutableIdentifiers":                                  0.351,
	"TestFederationRestorePredicate":                                              0.656,
	"TestFederationStaticJWKS":                                                    0.59,
	"TestFederationTokenAgeCannotExpireMidFlight":                                 0.601,
	"TestFederationTokenCaps":                                                     0.3,
	"TestFederationUnknownKIDRefreshIsRateLimited":                                0.4,
	"TestFileSyncCLIPostgres":                                                     2.16,
	"TestFileSyncCLISQLite":                                                       1.688,
	"TestFileTargetLifecycle":                                                     0.617,
	"TestFileTargetListKeepsSelectionsSeparate":                                   0.513,
	"TestFixturePythonEnrolledLoginAgainstCurrentServer":                          0.739,
	"TestForgedIdentifierCannotShareAnotherBucket":                                0.969,
	"TestForgejoRealLifecycle":                                                    0.0,
	"TestFormulaMatrix":                                                           1.804,
	"TestFrozenGeneratedClientAgainstCurrentServer":                               0.0,
	"TestFullRecoveryOrderOnLiveData":                                             0.405,
	"TestGeneratedIntegerWritesPreserveEngineRange":                               0.493,
	"TestGenerationRevocationRetiresApprovedWorkspaceProof":                       0.439,
	"TestGitLabActivationUsesExactConfiguredAndLedgerScope":                       1.088,
	"TestGitLabConfiguredMoveScopeConflicts":                                      0.845,
	"TestGitLabMovesRejectFlagChangesAndPreservePendingState":                     0.578,
	"TestGitLabOriginMoveScopesSurviveResume":                                     0.506,
	"TestGitLabPendingReservationUsesExactDestinationScope":                       0.983,
	"TestGitLabRealLifecycle":                                                     0.0,
	"TestGitLabScopeRepairMoveCanCancelThenExplicitlyResume":                      0.544,
	"TestGitLabTargetMovesScopeClaimsAndResume":                                   0.424,
	"TestGrantAuthority":                                                          0.581,
	"TestGrantDedup":                                                              0.506,
	"TestGrantLifecycleEvents":                                                    0.59,
	"TestGrantPerOrgCap":                                                          0.364,
	"TestGrantRevokeReleasesOneOrigin":                                            0.425,
	"TestGrantTargetFootprint":                                                    0.523,
	"TestGrantsInOrgMatchesTheFullRead":                                           0.617,
	"TestHeldBucketRefusalIsUniformAndDoesNotRenew":                               0.734,
	"TestHistoricalRecoveryAtAllProjectsSchemaReadsAsCurrent":                     0.43,
	"TestHistoricalRecoveryBeforeAllProjectsPostgres":                             0.6,
	"TestHistoricalRecoveryBeforeAllProjectsSQLite":                               0.765,
	"TestHistoricalRecoveryBeforeContainmentPostgres":                             0.51,
	"TestHistoricalRecoveryBeforeContainmentSQLite":                               0.535,
	"TestHistoryPageCostDoesNotGrowWithPageSize":                                  0.19,
	"TestHistoryPagingIsContiguous":                                               0.419,
	"TestHumanRequestAdmissionPrecedesProtectedWork":                              0.329,
	"TestIncidentAbsencePredicatesAuthorizeFirst":                                 0.411,
	"TestIncidentAccountContainBlocksAFootprintMovedToAnotherOrg":                 0.396,
	"TestIncidentAccountContainReadsOnlyItsOwnDelegations":                        0.459,
	"TestIncidentAccountContainRefusesAnotherAccount":                             0.4,
	"TestIncidentAccountContainRefusesForeignAndMissingPrincipalsAlike":           0.583,
	"TestIncidentAccountContainRunsUnderTheTransactionsContext":                   0.441,
	"TestIncidentAccountIncidentLeavesAnotherAuthoritysDelegation":                0.397,
	"TestIncidentAdapterScope":                                                    0.48,
	"TestIncidentAdapterWorkBlockedWithoutInspect":                                0.434,
	"TestIncidentAdapterWorkIsBounded":                                            0.958,
	"TestIncidentAttestOnlyWhatHikyoCannotObserve":                                0.484,
	"TestIncidentAttestRefusesARotationHaltEnumerationCut":                        0.497,
	"TestIncidentAuditTrail":                                                      0.469,
	"TestIncidentAuthorizationRefusals":                                           0.57,
	"TestIncidentBlockedForLimitedResponder":                                      0.423,
	"TestIncidentCLIExercise":                                                     0.461,
	"TestIncidentCapabilityLostAfterItsSourceRead":                                0.438,
	"TestIncidentCapabilityLostBeforeItsSourceRead":                               0.386,
	"TestIncidentCleanCloseNeedsEveryObservableItemConfirmed":                     0.444,
	"TestIncidentCleanCloseRefusedWhenOnlyABlockedItemIsOpen":                     0.461,
	"TestIncidentCloseHandsAHeldPrincipalToTheOtherOpenHolder":                    0.513,
	"TestIncidentCloseRefusesWhileItHoldsAContainedPrincipal":                     0.491,
	"TestIncidentCloseResiduals":                                                  0.5,
	"TestIncidentConcurrentReleasesSpendOneProofOnce":                             1.114,
	"TestIncidentContainAloneEndsTheAccountsSessionsAndDelegations":               0.515,
	"TestIncidentContainBlocksAnInstanceCapabilityAccount":                        0.499,
	"TestIncidentContainBlocksAnOrgResponderOnAMemberOfSeveralOrgs":               0.428,
	"TestIncidentContainRefusesAMemberOutsideTheIncidentOrg":                      0.499,
	"TestIncidentContainedAccountRefusesFederatedClaim":                           0.601,
	"TestIncidentContainedAccountRefusesRecoveryCodeEstablishment":                0.779,
	"TestIncidentContainedAuthorityRotationHaltsAtTheExecutorGate":                0.381,
	"TestIncidentDelegationListing":                                               0.416,
	"TestIncidentDeveloperRevokeEventLandsInItsOwnersTrail":                       0.448,
	"TestIncidentDeveloperRevokeReadsOnlyItsOwnRow":                               0.424,
	"TestIncidentDeveloperRevokeRecordsOneEventPerRow":                            0.37,
	"TestIncidentDeveloperRevokeRefusesAProjectDelegationWithoutManageIdentities": 0.731,
	"TestIncidentDeveloperRevokeRefusesAnotherPlacement":                          0.436,
	"TestIncidentDeveloperRevokeRunsUnderTheTransactionsContext":                  0.433,
	"TestIncidentEnumeratesAccountScope":                                          0.399,
	"TestIncidentEnumeratesFactorsAndRulesAsCensus":                               0.436,
	"TestIncidentEnumeratesOrgAndProjectScope":                                    0.428,
	"TestIncidentEnumerationIsBoundedByTheLookupBudget":                           0.405,
	"TestIncidentFailedScrubAndStoredOrphansStayOpenUntilAttested":                0.49,
	"TestIncidentHandoverDoesNotCarryEvidenceFromAnEarlierEpisode":                0.47,
	"TestIncidentHandoverNeedsAnEstablishmentWhileTheReceiverHolds":               0.748,
	"TestIncidentInstanceAccountIncidentListsAndHaltsRotations":                   0.919,
	"TestIncidentInvitationOwnerBlocksWhenTheOrgGrantIsLost":                      0.4,
	"TestIncidentInvitationOwnerBlocksWhenTheRevokeGrantIsLost":                   0.396,
	"TestIncidentInvitationRevokeNotFoundWhileItStillExists":                      0.444,
	"TestIncidentItemViewsMarkTheHeldContainment":                                 0.396,
	"TestIncidentLeaseAndTargetOwnersSettleAPlacementDeletedAfterThePreflight":    5.188,
	"TestIncidentLeaseAndTargetOwnersSettleAProjectDeletedBeforeThePreflight":     0.783,
	"TestIncidentLeaseOwnerBlocksWhenTheGrantIsLostAtEachStep":                    1.338,
	"TestIncidentLeaseOwnerBlocksWhenTheOrgGrantIsLostAtTheProbe":                 0.406,
	"TestIncidentLedgerRejectsOutsideTheClosedVocabulary":                         0.368,
	"TestIncidentListingsSkipDisabledRotationsAndExpiredDelegations":              0.485,
	"TestIncidentListsAdapterMovesAndScrubs":                                      0.502,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheOrgGrantIsLost":               0.47,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheRevokeGrantIsLost":            0.358,
	"TestIncidentMachineCredentialOwnerConfirmsWhenTheProjectIsDeleted":           0.435,
	"TestIncidentMachineCredentialOwnerSettlesAProjectDeletedBeforeThePreflight":  0.916,
	"TestIncidentMachineCredentialReaderIsBoundToItsProject":                      0.399,
	"TestIncidentNonTerminalLeaseListing":                                         0.46,
	"TestIncidentOfADeletedOrgOpensUnderInstanceAuthorityOnly":                    0.398,
	"TestIncidentOpenAuthorityLostBeforeTheWrite":                                 0.405,
	"TestIncidentOpenIsIdempotent":                                                0.438,
	"TestIncidentOrgClosesWithARestrictedMembersItemsAsResiduals":                 0.541,
	"TestIncidentOrgContainBlocksARestrictedMemberBeyondTheResponder":             0.856,
	"TestIncidentOrgContainConfirmsARestrictedMemberWithoutItsRowLock":            0.725,
	"TestIncidentOrgContainRefusesAnAccountTheIncidentDoesNotSelect":              0.544,
	"TestIncidentOrgContainResumesOnAContainedMember":                             0.418,
	"TestIncidentOrgEnumerationChargesSixLookupsPerMember":                        0.397,
	"TestIncidentOrgHaltsAnAlreadyContainedMembersRotation":                       1.169,
	"TestIncidentOrgHaltsOnlyItsOwnRotationOfAMemberItCannotContain":              1.03,
	"TestIncidentOrgLeavesOtherOrgsContainedMembersRotations":                     0.494,
	"TestIncidentOrgListsAndHaltsSelectedMembersRotations":                        0.438,
	"TestIncidentOrgMemberExistsMatchesTheOrgListingInOneQuery":                   0.356,
	"TestIncidentOrgOpenSkipsAContainedMemberPrivacyRestricted":                   0.479,
	"TestIncidentOrgOpenSkipsAnAlreadyContainedMember":                            0.34,
	"TestIncidentOrgOwnersLeaveARestrictedMemberUntouched":                        0.889,
	"TestIncidentOrgOwnersRefuseAMemberTheIncidentDoesNotSelect":                  1.465,
	"TestIncidentOrgReopenAddsAContainedMembersMissingRotation":                   0.483,
	"TestIncidentOrgReopenAddsNoItemForAMemberItContained":                        0.535,
	"TestIncidentOrgResumeConfirmsARestrictedMembersHaltByAnEarlierIncident":      0.514,
	"TestIncidentOrgResumeConfirmsWorkDoneBeforeAPrivacyRestriction":              0.924,
	"TestIncidentOrgRotationHaltRefusesANonMemberAlreadyHalted":                   1.308,
	"TestIncidentOrgRotationHaltRefusesAnAuthorityTheIncidentDoesNotSelect":       0.523,
	"TestIncidentOrgSessionItemIsInvalid":                                         0.385,
	"TestIncidentOrgTruncationNamesEveryUnreachedMember":                          0.713,
	"TestIncidentOrgTruncationTailNamesOnlyWhatTheListingNames":                   1.233,
	"TestIncidentOrgTruncationTailSkipsAContainedMemberAlreadyListed":             0.507,
	"TestIncidentOrgWithAContainedMembersRotationCloses":                          1.063,
	"TestIncidentOrgsHaveTheirOwnSlot":                                            0.474,
	"TestIncidentOwnerAdapterTargetPause":                                         0.46,
	"TestIncidentOwnerEmailInvitation":                                            0.43,
	"TestIncidentOwnerHaltsRotationsAndReleaseNeverResumes":                       0.436,
	"TestIncidentOwnerLease":                                                      0.326,
	"TestIncidentOwnerLeaseConfirmsOnlyWhenGoneFromTheInstance":                   0.374,
	"TestIncidentOwnerMachineCredential":                                          0.341,
	"TestIncidentOwnerRefusesAnItemOutsideTheIncidentOrg":                         0.426,
	"TestIncidentOwnerRefusesLastManager":                                         0.418,
	"TestIncidentOwnerRefusesSelfContainment":                                     0.456,
	"TestIncidentOwnerSCIMCredential":                                             0.408,
	"TestIncidentOwnerTargetConfirmsOnlyWhenGoneFromTheInstance":                  0.428,
	"TestIncidentOwnersConfirmAnAbsentObjectAtAGoneScope":                         0.475,
	"TestIncidentOwnersContainAccountEndToEnd":                                    0.48,
	"TestIncidentOwnersKeepAnObjectOfAnotherOrgLive":                              0.484,
	"TestIncidentOwnersRefuseAnIncidentClosedUnderThem":                           0.405,
	"TestIncidentOwnersRevokeConfirmsAmongManyLiveDelegations":                    0.601,
	"TestIncidentProjectScopeListsNoRotation":                                     0.443,
	"TestIncidentReadsOnlyTheRowsItAsksAbout":                                     0.174,
	"TestIncidentRefusedCloseDoesNotHandOver":                                     0.445,
	"TestIncidentRefusedCloseRollsBackAPartialHandover":                           0.431,
	"TestIncidentRefusedReleaseRelistsOnlyWhileTheIncidentHoldsTheTarget":         1.466,
	"TestIncidentReleaseAcceptsARealResetEstablishment":                           0.764,
	"TestIncidentReleaseCountsOnlyAnEstablishmentAfterContainment":                0.53,
	"TestIncidentReleaseCutDoesNotCoverAnIdentityLinkedAfterIt":                   0.444,
	"TestIncidentReleaseCutDoesNotStandInForAListedIdentity":                      0.41,
	"TestIncidentReleaseDoesNotNameAnUnreadableOtherIncident":                     0.473,
	"TestIncidentReleaseEvidenceDoesNotSurviveARecontainment":                     0.751,
	"TestIncidentReleaseIgnoresAClockAheadEstablishmentBeforeContainment":         0.508,
	"TestIncidentReleaseIgnoresAnOtherIncidentWhoseContainItemIsNotDone":          0.643,
	"TestIncidentReleaseKeepsContainmentsOrgBound":                                0.466,
	"TestIncidentReleaseNamesAnInstanceScopeHolderOnlyToAnInstanceCaller":         0.448,
	"TestIncidentReleaseNamesTheOtherHolderOnlyToACallerWhoCanReadIt":             0.736,
	"TestIncidentReleaseNeedsAFreshProof":                                         0.893,
	"TestIncidentReleaseNeedsEstablishmentForAPasswordAccount":                    0.625,
	"TestIncidentReleaseOnAClosedIncidentSaysSo":                                  0.426,
	"TestIncidentReleaseOrgIncidentWaitsForIdentityAttestation":                   0.498,
	"TestIncidentReleaseOverHTTPWithAValidProof":                                  0.941,
	"TestIncidentReleaseRefusesANonContainingIncident":                            0.789,
	"TestIncidentReleaseRefusesARealClockAheadEstablishmentBeforeContainment":     0.763,
	"TestIncidentReleaseRefusesAResponderWithNoProofCredentialOverHTTP":           0.755,
	"TestIncidentReleaseRefusesAnAccountWithNothingToReplace":                     0.67,
	"TestIncidentReleaseRefusesAnInstanceCapabilityTarget":                        0.531,
	"TestIncidentReleaseRefusesWhileTheContainmentItemIsOpen":                     0.494,
	"TestIncidentReleaseRequiresEstablishmentOrAttestation":                       0.536,
	"TestIncidentReleaseTruncationIsKeyedPerMember":                               0.488,
	"TestIncidentReleaseUnattestedCutHoldsEvenWhenEveryIdentityIsAttested":        0.421,
	"TestIncidentReleaseWaitsForAnotherOpenIncidentHoldingThePrincipal":           0.478,
	"TestIncidentReopenAfterFootprintGrowth":                                      0.461,
	"TestIncidentReopenAfterFootprintShrink":                                      0.438,
	"TestIncidentResumeAfterCrashBetweenOwnerCommitAndLedgerUpdate":               0.392,
	"TestIncidentResumeAfterProcessCrash":                                         0.444,
	"TestIncidentResumeNeedsAFreshProof":                                          0.658,
	"TestIncidentResumeOverHTTPWithAValidProof":                                   0.626,
	"TestIncidentResumeReadsEveryPageOfOpenItems":                                 1.134,
	"TestIncidentResumeRefusesAChangedOpenSetWithoutSpendingTheProof":             0.679,
	"TestIncidentResumeRefusesAResponderWithNoProofCredential":                    0.73,
	"TestIncidentResumeRefusesAnEmptyDigestBeforeSpendingAnything":                0.556,
	"TestIncidentResumeRunsOnlyOpenItemsAndOnlyConfirmedIsDone":                   0.453,
	"TestIncidentResumeRunsOnlyTheCheckedSnapshot":                                0.815,
	"TestIncidentRotationHaltBlocksARotationInTheSelfConfigOrg":                   0.421,
	"TestIncidentRotationHaltConfirmsADeletedRotation":                            0.389,
	"TestIncidentRotationHaltConfirmsARotationWhoseEnvironmentIsGone":             0.444,
	"TestIncidentRotationHaltConfirmsARotationWhoseOrgIsGone":                     0.458,
	"TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance":                 0.378,
	"TestIncidentRotationHaltNegativeControls":                                    0.431,
	"TestIncidentRotationHaltNeverRewritesAHalt":                                  0.484,
	"TestIncidentRotationHaltRefusesAProjectOrAdapterIncident":                    0.536,
	"TestIncidentRotationHaltRunsUnderTheTransactionsContext":                     0.451,
	"TestIncidentRotationListingIsBoundedByTheLookupBudget":                       7.089,
	"TestIncidentRotationViewGoneAndUnreadable":                                   0.426,
	"TestIncidentSCIMCredentialReaderIsBoundToItsOrg":                             0.418,
	"TestIncidentSCIMOwnerBlocksWhenTheOrgGrantIsLost":                            0.911,
	"TestIncidentSCIMOwnerBlocksWhenTheRevokeGrantIsLost":                         0.505,
	"TestIncidentSCIMOwnerWritesOnlyTheRevocationEvent":                           0.459,
	"TestIncidentSessionOwnerConfirmsOnlyWhenTheReReadDropsTheSession":            0.465,
	"TestIncidentSessionOwnerEndsTheSessionsDelegationsAndRecordsItsEvent":        0.44,
	"TestIncidentSessionOwnerLeavesAnotherPrincipalsSessionLive":                  0.416,
	"TestIncidentSessionOwnerRecordsTheWorkspaceRevocationEvent":                  0.429,
	"TestIncidentSessionRevokeAppliesTheAccountsCurrentFootprint":                 1.866,
	"TestIncidentSessionRevokeRunsUnderTheTransactionsContext":                    0.376,
	"TestIncidentStaleContainItemDoesNotContainAReleasedAccount":                  0.491,
	"TestIncidentTargetCannotAttestItsOwnIncident":                                0.438,
	"TestIncidentTargetOwnerDoesNotConfirmATargetThePauseCannotReach":             0.653,
	"TestIncidentTenantOwnersRefuseAnItemOfAnotherOrg":                            0.483,
	"TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone":                          0.395,
	"TestIncidentTenantOwnersSettleAnOrgDeletedBeforeTheReRead":                   3.818,
	"TestIncidentUnconfirmedOwnerNeverWritesDone":                                 0.431,
	"TestIncidentWireLifecycle":                                                   0.469,
	"TestIncidentWireRefusalsAreUniformAcrossTenants":                             0.859,
	"TestIncidentWireRefusedReopenedAndResidualShapes":                            0.493,
	"TestIncidentWireRefusesOtherArtifactsAndWeakSessions":                        0.499,
	"TestInstallProfileOfANewDatabase":                                            2.375,
	"TestInstanceAuditWire":                                                       0.939,
	"TestInstanceConnectionCredentialEndToEnd":                                    1.011,
	"TestInstanceConnectionCredentialReachesOnlyDirectoryServe":                   0.0,
	"TestInstanceConnectionRevocationBitesImmediately":                            0.125,
	"TestInstanceStepUpClonedPasskeyEndsSteppedUpSession":                         0.778,
	"TestInstanceStepUpFederatedSession":                                          1.046,
	"TestInstanceStepUpNewInstall":                                                0.781,
	"TestInstanceStepUpProtectedProfileUseIsRecorded":                             0.489,
	"TestInstanceStepUpRefusedUseIsNotRecorded":                                   0.476,
	"TestInstanceStepUpRefusesFederatedFactorCreation":                            0.493,
	"TestInstanceStepUpRefusesPublicChannelOverHTTP":                              0.651,
	"TestInstanceStepUpTOTPDerivedSessions":                                       0.739,
	"TestInstanceStepUpWindowAndDerivedSessions":                                  0.764,
	"TestInvalidReauthWindowBinding":                                              0.661,
	"TestInvariant01ClassificationTotality":                                       0.0,
	"TestInvariant02ProbeFixtureAxes":                                             0.0,
	"TestInvariant06OperationRegistryCompleteness":                                0.0,
	"TestInvariant06aFormulaPinning":                                              0.0,
	"TestInvariant11SelfConfigGenericMintingDenied":                               0.0,
	"TestInvariant11SystemProofEnumeration":                                       0.0,
	"TestInvariant12CacheDiscipline":                                              0.815,
	"TestInvariant13AllowlistPinning":                                             0.02,
	"TestInvariantAuditCompleteness":                                              0.025,
	"TestInvariantAuditFKException":                                               0.035,
	"TestInvariantAuditNoAggregates":                                              0.348,
	"TestInvariantAuditRegistryClosure":                                           0.0,
	"TestInviteRefusesDirectionControlInNames":                                    0.378,
	"TestIsolation": 0.98,
	"TestLeaseListKeepsLiveRowsAndBoundsHistory":                             0.731,
	"TestLegacyOriginPublicRetirementPostgres":                               0.51,
	"TestLegacyOriginPublicRetirementSQLite":                                 0.045,
	"TestListMineNeedsNoSecondFactor":                                        0.556,
	"TestListMineProjectsOnlyTheCallersOwnOrgs":                              0.379,
	"TestListReadsSendAFixedNumberOfStatements":                              2.945,
	"TestLocalSignup":                                                        0.626,
	"TestLocalSignupAccountRecoversByEmail":                                  0.599,
	"TestLocalSignupClosedAndFencedRequestsUncharged":                        0.41,
	"TestLocalSignupExpiredRowReplacementAndReaper":                          0.406,
	"TestLocalSignupFailedMailChargesBudget":                                 0.479,
	"TestLocalSignupFreshOrg":                                                0.634,
	"TestLocalSignupFreshOrgCap":                                             0.758,
	"TestLocalSignupInterruptedMailOutcome":                                  0.5,
	"TestLocalSignupRecoversOrphanMailIntent":                                0.464,
	"TestLocalSignupReissueRefusesDeletedPendingRow":                         0.428,
	"TestLocalSignupReleasesAdmissionBeforeSlowSMTP":                         0.89,
	"TestLocalSignupTokenRefusalsAndPolicyDelete":                            0.395,
	"TestLockoutCensus":                                                      0.51,
	"TestLockoutInvariant":                                                   0.397,
	"TestLoginChallengeFinishSerializesGenerationRevocation":                 1.675,
	"TestLoginDoesNotHoldTheWriteLockWhileDeriving":                          0.435,
	"TestLowerEffectiveWindowStranding":                                      0.371,
	"TestMCPCodexNative":                                                     0.0,
	"TestMCPCodexNativeReadOnly":                                             0.0,
	"TestMCPDefinitionsListKeysWithJSONSchema":                               0.934,
	"TestMCPDefinitionsPageMatchesList":                                      0.406,
	"TestMCPDeploymentFixture":                                               0.0,
	"TestMCPEnvironmentPageMatchesList":                                      0.401,
	"TestMCPFixtureRefusesNonScratchDatastores":                              0.0,
	"TestMCPInspectPageMatchesList":                                          0.486,
	"TestMCPPendingPageMatchesList":                                          0.456,
	"TestMCPPendingSecretDraftCarriesNoMaterial":                             0.478,
	"TestMCPRevisionsPageMatchesList":                                        0.491,
	"TestMCPToolsEndToEndCanaryAndDenial":                                    2.755,
	"TestMCPWriteSurfaceEndToEnd":                                            1.169,
	"TestMFAMandatorySetMatchesTheADR":                                       0.0,
	"TestMLDSA65OverHTTP":                                                    0.763,
	"TestMLDSA65ServiceLine":                                                 0.391,
	"TestMachineAccessRules":                                                 0.609,
	"TestMachineAllowlist":                                                   0.446,
	"TestMachineAuthIsUniform":                                               0.5,
	"TestMachineCredentialCap":                                               0.433,
	"TestMachineCredentialEpoch":                                             0.485,
	"TestMachineCredentialUseIsWrittenOncePerInterval":                       0.406,
	"TestMachineFormulaSatisfiabilityIncludesConditionalReveal":              0.0,
	"TestMachineGrantWidening":                                               0.43,
	"TestMachineIdentityIsolation":                                           0.476,
	"TestMachineIdentityLifecycle":                                           0.508,
	"TestMachineLifetimeControls":                                            0.533,
	"TestMachineRevealGrantRacingEnvironmentRenameFailsClosed":               3.81,
	"TestMachineRevealOptIn":                                                 0.551,
	"TestMachineRuleCreateRacingEnvironmentRenameFailsClosed":                1.275,
	"TestMachineScopeBounds":                                                 0.494,
	"TestMachineSubtreeConfinement":                                          0.468,
	"TestManagedMigrationAuditLifecycle":                                     1.259,
	"TestManualIncidentContainment":                                          1.213,
	"TestManualIncidentContainmentAllowedIdPCannotRemintAuthority":           0.833,
	"TestManualIncidentContainmentCLI":                                       0.956,
	"TestManualIncidentDynamicCleanupResumes":                                0.431,
	"TestMatrixCoversEveryProofMintingOperation":                             0.0,
	"TestMatrixPlannerRejectsUnfixtured":                                     0.0,
	"TestMaxKnownCredentialEpochCoversEveryEpochColumn":                      0.045,
	"TestMemberAccessRuleAtomicReplacement":                                  0.475,
	"TestMemberAccessRuleAtomicSelfChange":                                   0.463,
	"TestMemberAccessRules":                                                  0.825,
	"TestMemberAccessRulesNavigationPreservesLegacyReadUnion":                0.497,
	"TestMemberAccessRulesPerKeyPublishAndHistory":                           0.631,
	"TestMemberAccessRulesPublishChecksGroupClosure":                         0.459,
	"TestMemberAccessRulesPublishHidesUnmanagedGroupDrafts":                  0.496,
	"TestMemberAccessRulesRestorePreviewHidesUnmanagedGroupDrafts":           0.545,
	"TestMemberInvite":                                                       0.853,
	"TestMembershipListing":                                                  0.384,
	"TestMintDisclosureGate":                                                 0.483,
	"TestNarrowedGrantReadKeepsEveryGate":                                    0.02,
	"TestNarrowedGrantRowReadsMatchTheFullRead":                              0.603,
	"TestNetworkPolicySyntheticProviderCleanup":                              0.0,
	"TestNoBulkAcceptInTheAPISurface":                                        0.0,
	"TestNulUsernameLookupPerEngine":                                         0.615,
	"TestOAuth2ClaimAllowlistRefused":                                        0.516,
	"TestOAuth2EpochFence":                                                   0.521,
	"TestOAuth2Identity":                                                     0.545,
	"TestOAuth2ProviderAdministration":                                       0.453,
	"TestOAuth2ProviderWriteVersion":                                         0.414,
	"TestOIDCBinding":                                                        0.939,
	"TestOIDCBrowserOverloadMetadata":                                        0.899,
	"TestOIDCByteExactSubject":                                               1.129,
	"TestOIDCDisclosureAndCLIHandoff":                                        0.881,
	"TestOIDCIATRejected":                                                    0.758,
	"TestOIDCIssuerImmutable":                                                0.728,
	"TestOIDCLifecycleBanDeveloperCredentials":                               1.041,
	"TestOIDCLifecycleHTTP":                                                  1.116,
	"TestOIDCLifecycleKeepsPasskeyAccountQuiet":                              1.004,
	"TestOIDCLifecycleLastCredential":                                        0.935,
	"TestOIDCLifecycleProviderMatchRevokes":                                  0.994,
	"TestOIDCLifecycleResolution":                                            0.903,
	"TestOIDCLifecycleRotationDoesNotSweep":                                  0.92,
	"TestOIDCLifecycleSecretSealing":                                         0.909,
	"TestOIDCLifecycleSecretSurvivesDEKRotation":                             0.924,
	"TestOIDCLifecycleSweepBoundaries":                                       1.378,
	"TestOIDCLifecycleSweepScope":                                            0.999,
	"TestOIDCLifecycleSystemActor":                                           1.004,
	"TestOIDCLifecycleUniform":                                               0.847,
	"TestOIDCLoginProviderDeleteRace":                                        0.849,
	"TestOIDCLoginProviderRace":                                              0.871,
	"TestOIDCMixup":                                                          0.81,
	"TestOIDCProviderChangeSweeps":                                           0.849,
	"TestOIDCProviderDeleteCascade":                                          0.841,
	"TestOIDCProviderIssuerDepartures":                                       0.636,
	"TestOIDCReauthDowngrade":                                                0.876,
	"TestOIDCReauthEpochInert":                                               0.889,
	"TestOIDCReauthPossession":                                               1.339,
	"TestOIDCReauthProviderRace":                                             0.925,
	"TestOIDCReauthProviderRebind":                                           1.038,
	"TestOIDCReauthRefusals":                                                 1.214,
	"TestOIDCReauthZeroWindow":                                               0.853,
	"TestOIDCUnknownIdentityNeverCreatesAccount":                             0.659,
	"TestOfflineReceiptReplicaRotation":                                      0.995,
	"TestOfflineRecordReconciliation":                                        0.495,
	"TestOnlyEnvironmentSeeDoesNotNavigateUnselectedProject":                 0.495,
	"TestOpsDiagnosticsAuthorityAndEscrowEpoch":                              0.505,
	"TestOpsDiagnosticsPinTierBoundaries":                                    0.571,
	"TestOpsDiagnosticsReencryptCompletion":                                  0.509,
	"TestOpsVolumeDiagnosticsBoundaries":                                     0.548,
	"TestOpsVolumeMeasurementRunsOnlyAfterAuditCommit":                       0.516,
	"TestOrgRenameFormula":                                                   0.295,
	"TestOrgRenameRequiresScopedManageMembers":                               0.375,
	"TestOriginAddKeepsSessionAlive":                                         0.674,
	"TestPKICLIPostgres":                                                     31.91,
	"TestPKICLISQLite":                                                       15.86,
	"TestPKICRLSigningRetainsRestoreMaintenanceExclusion":                    0.42,
	"TestPKICertificateSANRecoveryPreservesCustodyAndFailSafeRevocation":     0.511,
	"TestPKICurrentDeletionFailsClosedWithoutCertificateStorage":             0.461,
	"TestPKIGeneratedQueryScopeAndBindingMembership":                         0.617,
	"TestPKIGeneratedRuntimeMicrosecondDeadlineAndStateCAS":                  0.32,
	"TestPKILifecycle":                                                       0.711,
	"TestPKIMLDSALifecycle":                                                  0.79,
	"TestPKIParentDeletionRetainsCertificateHistory":                         0.424,
	"TestPKIPurgeQueryKeepsLiveCertificates":                                 0.428,
	"TestPKIRenewalPreservesSecondPrecisionBounds":                           0.445,
	"TestPKIRestoreHoldBlocksFreshCRLSigning":                                0.481,
	"TestPKIRetirementRetainsRevocationCoverage":                             0.493,
	"TestPKIRevokedIntermediatePublishedInParentCRL":                         0.439,
	"TestPKIStoredDEKVersionRefusesCorruption":                               0.401,
	"TestPackageScopeNamesSkipsNestedTreesButSweepsIgnoredFiles":             0.0,
	"TestParameterContractPublicationBound":                                  0.684,
	"TestParameterCopyAndCloneUseLiveSource":                                 3.806,
	"TestParameterDeclarationWirePreservesAuthority":                         0.71,
	"TestParameterDraftReportsDeferredValidation":                            0.505,
	"TestParameterOptInPreservesExistingLiterals":                            0.678,
	"TestParameterRenderLimitIgnoresUnrevealedSecretBytes":                   0.535,
	"TestParameterizedExportConsentDoesNotDuplicateConfigDisclosure":         0.811,
	"TestParametersValidateResolvedSchemaAtomically":                         0.559,
	"TestPasswordConfigurationRejectsLockout":                                0.578,
	"TestPasswordReauthEvidenceRejectsReplacedCredential":                    0.643,
	"TestPasswordReplacementRetiresPendingLoginProof":                        0.88,
	"TestPasswordThenAuthenticator":                                          0.666,
	"TestPendingPerProjectCap":                                               0.392,
	"TestPerKeyApprovalGroupDriftDoesNotDiscloseSiblingDraft":                0.553,
	"TestPerKeyApprovalPublish":                                              0.599,
	"TestPerKeyDefinitionAffordances":                                        0.546,
	"TestPerKeyDefinitionMutations":                                          0.631,
	"TestPersonalAccountClonedPasskeyPurges":                                 1.129,
	"TestPersonalAccountFactorHolderKeepsValuesAfterReset":                   1.131,
	"TestPersonalAccountFederatedQualification":                              1.204,
	"TestPersonalAccountFederatedUnlinkNeedsProof":                           1.105,
	"TestPersonalAccountFederatedWindowBoundToOpener":                        1.145,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtConsumption":      1.356,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtMint":             1.018,
	"TestPersonalAccountPasswordOnFederatedAccountPurges":                    1.003,
	"TestPersonalAccountPlantedRecoveryCodeNeverReads":                       1.166,
	"TestPersonalAccountPrivacyEraseDeletesValuesAndNotices":                 1.148,
	"TestPersonalAccountSetPasswordOnFactorlessAccountPurges":                1.172,
	"TestPersonalAccountTOTPRemovalPurges":                                   1.254,
	"TestPersonalAccountUnlinkPurgesUnqualified":                             1.098,
	"TestPersonalOffboardingReport":                                          1.015,
	"TestPersonalOffboardingReportCLIPostgres":                               1.119,
	"TestPersonalOffboardingReportCLISQLite":                                 1.285,
	"TestPersonalOwnerListAndDeleteWhateverTheirGrants":                      1.033,
	"TestPersonalRequiredInDefinitionsRoundTripAndEnvironmentDelete":         0.986,
	"TestPersonalRequiredInDeliversMissing":                                  1.171,
	"TestPersonalRequiredInRulesAndAuthority":                                0.511,
	"TestPersonalValueApplyEnvironmentDeleteAuditsPerOwner":                  1.086,
	"TestPersonalValueApplyKeyDeleteAndRenameCascade":                        1.179,
	"TestPersonalValueCLIAgainstARealServerPostgres":                         1.523,
	"TestPersonalValueCLIAgainstARealServerSQLite":                           1.505,
	"TestPersonalValueCiphertextReadersAreConfined":                          0.27,
	"TestPersonalValueCountsMarksAndEligible":                                1.1,
	"TestPersonalValueExcludedFromSharedSurfaces":                            1.402,
	"TestPersonalValueFactorLossDeletesAndLeavesNotice":                      1.01,
	"TestPersonalValueForbiddenCascade":                                      0.954,
	"TestPersonalValueGateRefusesFederatedWindowAndProtectedEnvironment":     1.021,
	"TestPersonalValueKeyRenameAndDeleteCascade":                             1.065,
	"TestPersonalValueMovedToAnotherOwnerDoesNotOpen":                        1.059,
	"TestPersonalValueNoGrantPresetOrRuleReadsAnother":                       1.114,
	"TestPersonalValueOverlayAndAdministratorBlindness":                      1.11,
	"TestPersonalValueProjectCap":                                            1.115,
	"TestPersonalValueRecoveryCodeConsumptionPurges":                         1.215,
	"TestPersonalValueReencryptAfterDEKRotation":                             1.273,
	"TestPersonalValueRenderCapCountsOnlyPersonalValues":                     1.149,
	"TestPersonalValueRestorePurges":                                         6.175,
	"TestPersonalValueRetentionPausedWhileContained":                         1.109,
	"TestPersonalValueRetentionSweep":                                        1.089,
	"TestPersonalValueSameNameRenameKeepsAndEnvironmentDeleteAudits":         0.991,
	"TestPersonalValueStaysOutOfExport":                                      1.215,
	"TestPersonalValueWarningsNeverRefuseAndPublishIgnoresThem":              1.064,
	"TestPersonalValueWithheldWithoutConsentConfigOnlyOrQualification":       1.06,
	"TestPinReleaseConcurrentGC":                                             0.83,
	"TestPinReleaseRetentionConsequence":                                     0.544,
	"TestPolicyMemberFootprint":                                              1.335,
	"TestPostgresAuditExportCommitOrder":                                     0.85,
	"TestPostgresAuditExportCutoffRegistration":                              0.675,
	"TestPostgresDurabilityBootRefusal":                                      0.48,
	"TestPostgresInstanceAuditExportCommitOrder":                             0.68,
	"TestPostgresRowBatchSerializationFailureRetries":                        0.805,
	"TestPreauthenticationCheapRejectsAndBrowserMutation":                    5.655,
	"TestPreauthenticationDeadArtifacts":                                     0.895,
	"TestPreauthenticationDeadSiblingArtifacts":                              1.005,
	"TestPreauthenticationDedicatedTransports":                               0.945,
	"TestPreauthenticationFederationKeepsItsDedicatedAdmission":              0.502,
	"TestPreauthenticationLegitimateTrafficIsChargedOnce":                    0.456,
	"TestPreauthenticationRealBearerResolution":                              1.305,
	"TestPreauthenticationRefusalsAreBoundedAndSecretFree":                   0.795,
	"TestPreauthenticationSharedNodesAndFailure":                             1.01,
	"TestPreauthenticationTrustedProxyAndDocument":                           0.985,
	"TestPrivacyConcurrentLastManagers":                                      0.306,
	"TestPrivacyCorrectionRefusesAtSignUsername":                             0.566,
	"TestPrivacyExportDiscardsRetriedIdentitySnapshot":                       0.7,
	"TestPrivacyLocalAuthorityCallSites":                                     0.39,
	"TestPrivacyManagerDeletedBetweenReadAndLock":                            0.515,
	"TestPrivacyManagerRestrictedBetweenReadAndLock":                         0.63,
	"TestPrivacySubjectLifecycle":                                            1.635,
	"TestProbeKeyringRegistrationEvictsOnCleanup":                            0.0,
	"TestProbeKeyringRegistrationRejectsIncompleteState":                     0.0,
	"TestProfileChecksOnlyTheNamesAnEditChanges":                             0.732,
	"TestProjectCapacityAdmission":                                           0.404,
	"TestProjectCapacityConcurrentUpdates":                                   0.473,
	"TestProjectCapacityDefinitionsRecheck":                                  0.415,
	"TestProjectCapacityPolicy":                                              0.491,
	"TestProjectCheckBindsRulesFromOneEnvironmentRead":                       0.955,
	"TestProjectCryptoPreflightDoesNotMintPhantomKeys":                       0.496,
	"TestProjectDeleteDynamicProviders":                                      0.405,
	"TestProjectListingDoesNotReadSiblings":                                  0.45,
	"TestProjectRevisionsAggregatesLatestPerEnvironment":                     0.436,
	"TestProjectStorageHealthGroupsPayloadBytes":                             0.392,
	"TestProjectStorageHighWater":                                            0.391,
	"TestProtectedApprovalBypass":                                            0.683,
	"TestProtectedDeclareRequiresExactKeyCeremony":                           0.763,
	"TestProtectedDestinationRefusesAConfirmationFlag":                       0.701,
	"TestProtectedEnvironment":                                               0.413,
	"TestProtectedEnvironmentCapsTheWindowAtZero":                            0.686,
	"TestProtectedImportRequiresExactWrittenKeyCeremony":                     0.825,
	"TestProtectionGenerationCountsFlips":                                    0.413,
	"TestPruningKeepsDisabledRules":                                          0.419,
	"TestReauthConsumeInvalidationFailsClosed":                               0.791,
	"TestReauthConsumeSingleDecision":                                        0.754,
	"TestReauthConsumeSlidingHardCap":                                        0.683,
	"TestReauthGatedOperationsRefuseWithoutProof":                            1.35,
	"TestReauthSlideUsesEffectiveWindow":                                     0.565,
	"TestReauthTOTPRefusesSupersededEpochSeed":                               0.689,
	"TestReauthTOTPZeroWindow":                                               0.626,
	"TestReauthWebAuthnOpenClampsHardCap":                                    0.826,
	"TestRecordedPrincipalHoldsResolvesKey":                                  0.541,
	"TestRecoveryAcceptsEmailIdentifier":                                     0.755,
	"TestRecoveryCodeRegenerationTOTPReplay":                                 0.674,
	"TestRecoveryCompleteFlow":                                               0.768,
	"TestRecoveryEmailCanonicalThrottle":                                     0.449,
	"TestRecoveryLastCodePasswordless":                                       0.786,
	"TestReencryptGeneratedIntegerInputsRefuseNarrowing":                     0.336,
	"TestReencryptInstanceMovesCredentials":                                  0.414,
	"TestReencryptInstanceRejectsMalformedRemoteHeader":                      0.899,
	"TestReencryptInstanceRetireRefusesRemoteStraggler":                      0.433,
	"TestReencryptInstanceRetrySafe":                                         2.836,
	"TestReencryptMultiChunkRetrySafe":                                       2.424,
	"TestReencryptProjectMovesValueToActiveVersion":                          0.5,
	"TestReencryptProjectRetrySafe":                                          2.715,
	"TestReencryptRetireRefusesStraggler":                                    0.409,
	"TestReencryptRetireRefusesVersionRace":                                  0.354,
	"TestReencryptSweepReportsRetiringScopes":                                0.415,
	"TestRegistrationPolicy":                                                 0.389,
	"TestRegistrationPolicyReauth":                                           0.774,
	"TestReleaseKeepsTheClockOfAPrivacyRestrictedOwner":                      1.083,
	"TestReleasePrincipalContainmentBindsTheContainingIncident":              0.474,
	"TestReleaseRestartsRetentionWindowWithoutAnIntermediateSweep":           0.863,
	"TestRemoteCoalescingIsScoped":                                           0.399,
	"TestRemoteCorruptSnapshotFailsLoud":                                     0.489,
	"TestRemoteCountCapSQLite":                                               0.105,
	"TestRemoteLifecycle":                                                    0.628,
	"TestRemotePairingAutomaticIdentityAuthorization":                        0.359,
	"TestRemotePairingCodeIsSingleUse":                                       0.346,
	"TestRemotePairingConcurrentRedeemMintsOnce":                             0.35,
	"TestRemotePairingDualChainListener":                                     1.586,
	"TestRemotePairingInvitationAuthorityAndLifecycle":                       0.414,
	"TestRemotePairingLegacyConnectionWorksAndDegrades":                      1.816,
	"TestRemotePairingPreparationRefusesChosenSecrets":                       0.34,
	"TestRemotePairingPruneClearsDeadKeys":                                   0.471,
	"TestRemotePairingRedeemExpiringBehindLockSpendsNothing":                 0.397,
	"TestRemotePairingRedemptionRefusesRelayAndDowngrade":                    1.789,
	"TestRemotePairingReplayAdmissionIsolatesPeers":                          0.145,
	"TestRemotePairingRequesterCodePairsOneRemote":                           1.691,
	"TestRemotePairingRequesterExpiryDuringNetwork":                          2.739,
	"TestRemotePairingRestoreEpochExceedsArchivedPairingStamps":              0.434,
	"TestRemotePairingRestoreEpochSupportsHistoricalAbsentTables":            0.319,
	"TestRemotePairingRevocationClearsSealedKey":                             0.434,
	"TestRemotePairingSealedStateSurvivesInstanceReencryption":               0.43,
	"TestRemotePairingSupportedRestoreRetiresOldInvitation":                  6.146,
	"TestRemotePairingTwoInstancesAndProofBoundDirectory":                    4.12,
	"TestRequestRefusalAttributesProxyClientAcrossTransports":                0.905,
	"TestRequestRefusalBlockedDatastoreHonorsDeadline":                       0.935,
	"TestRequestRefusalCanonicalAdmissionSignal":                             1.115,
	"TestRequestRefusalCapturesNoCredentialOrRequestDataAnywhere":            1.08,
	"TestRequestRefusalCommitProxyPreservesTLSRequirement":                   0.0,
	"TestRequestRefusalConcurrentFloodIsBoundedAndNeverLocksOut":             1.5,
	"TestRequestRefusalConnectionAndWorkspaceWire":                           0.605,
	"TestRequestRefusalDeveloperRevokedKeepsDedicatedOwner":                  1.52,
	"TestRequestRefusalFailedDedicatedCommitDoesNotSuppressFallback":         0.76,
	"TestRequestRefusalFailedSealRetainsPendingAndSinkFailurePreservesWire":  0.75,
	"TestRequestRefusalLostPostgresCommitReceiptRetainsEvidence":             0.98,
	"TestRequestRefusalMCPArtifactStatesAreSignalledUniformly":               2.34,
	"TestRequestRefusalPostgresAbortsIdleTransactionServerSide":              2.155,
	"TestRequestRefusalPostgresAbortsLockedAttemptServerSide":                1.625,
	"TestRequestRefusalRevokedReplayIsRetainedAndCorrelated":                 0.725,
	"TestRequestRefusalSessionBudgetSignal":                                  0.865,
	"TestRequestRefusalSharedNodesCountEveryCommittedUpdate":                 0.925,
	"TestRequestRefusalSnapshotWaitsForPostgresSettlement":                   0.94,
	"TestRequestRefusalSupportedInstanceConsumers":                           0.87,
	"TestRequestRefusalSurvivesCancelledRequestContext":                      0.725,
	"TestRequestRefusalUnavailableDatabaseKeepsEarlyRefusal":                 0.955,
	"TestRequestRefusalWorkerRecoversQuietPendingWindow":                     0.955,
	"TestRestoreAfterRootRotationPostgres":                                   17.128,
	"TestRestoreAfterRootRotationSQLite":                                     2.671,
	"TestRestoreDistrustsArchiveEpochStampsPostgres":                         4.889,
	"TestRestoreDistrustsArchiveEpochStampsSQLite":                           2.625,
	"TestRestoreDrillVerbHybridPostgres":                                     3.436,
	"TestRestoreDrillVerbHybridSQLite":                                       0.837,
	"TestRestoreDrillVerbPostgres":                                           3.483,
	"TestRestoreDrillVerbSQLite":                                             0.758,
	"TestRestoreEpochSupportsAbsentPendingProofTables":                       0.581,
	"TestRestoreOutrunsInvitationEpochPostgres":                              3.853,
	"TestRestoreOutrunsInvitationEpochSQLite":                                2.005,
	"TestRestorePinAndProtectedPublishTakeCeremonies":                        0.74,
	"TestRestoreReconcileDoesNotLiftContainment":                             5.255,
	"TestRestoreRefusesImplausibleEpochStamps":                               1.045,
	"TestRestoreRetiresApprovedWorkspaceProof":                               6.289,
	"TestRestoreStatusReadsContainmentInOneStatement":                        5.801,
	"TestRestoredPasswordEstablishmentAuditsFirstCurrentCredential":          1.514,
	"TestRetentionCLIStartupSweepPostgres":                                   30.315,
	"TestRetentionCLIStartupSweepSQLite":                                     18.28,
	"TestRetentionDoctorFixtureKeepsOtherRefusalsBlocking":                   0.0,
	"TestRetentionFailedSweepAudit":                                          0.385,
	"TestRetentionFailedSweepCountsObservedCandidates":                       0.434,
	"TestRetentionGCC6":                                                      0.459,
	"TestRetentionGCReclaimsParameterContractBytes":                          0.548,
	"TestRetentionPinSubsecondBoundary":                                      0.429,
	"TestRetentionRankingReference":                                          0.508,
	"TestRetentionRankingScaling":                                            20.665,
	"TestRetentionSweepDoesNotDeadlockWithPublish":                           0.84,
	"TestRevealNeedsACeremony":                                               0.691,
	"TestRevocationIsImmediate":                                              0.399,
	"TestRevokeKillsSession":                                                 0.79,
	"TestRollbackToX25519KeepsHybridArchivesRestorablePostgres":              8.01,
	"TestRollbackToX25519KeepsHybridArchivesRestorableSQLite":                1.279,
	"TestRootRotationFinalizeRefusedWhenCustodyDoesNotOpen":                  1.491,
	"TestRootRotationInterruptedCommitHealsOnNextRotation":                   5.081,
	"TestRootRotationPromotesCustodyOnlyAfterKeyringFinalize":                2.005,
	"TestRootRotationReSealsCustodyAtEveryPhase":                             4.445,
	"TestRootRotationRefusedPrepareKeepsStagedCustody":                       2.621,
	"TestRootRotationRefusesPrepareWhenCustodyCannotBeStaged":                0.586,
	"TestRootRotationWithoutCustodySeam":                                     0.306,
	"TestRosterReadsActorAuthorityOnce":                                      0.645,
	"TestRotationAbandonAuditsOnlyChangedRows":                               0.404,
	"TestRotationAbandonDelaysTheCandidateReconcileByAProviderDeadline":      0.619,
	"TestRotationAbandonIsHumanOnly":                                         0.413,
	"TestRotationAbandonKeepsTheRestoreRefusal":                              0.578,
	"TestRotationAbandonOfAPublishedRunWaitsAFullDelayAfterTheCommit":        0.673,
	"TestRotationAbandonPublishedRunWithoutSupersededSettlesDone":            0.369,
	"TestRotationAbandonWritesRunOutcomeForDoneRun":                          0.583,
	"TestRotationAmbiguousExtendStaysPossiblyUntil":                          0.668,
	"TestRotationAssertionReadErrorDoesNotBlockAnExpiredRole":                0.653,
	"TestRotationAuthorityDraftRefusedAtStage":                               0.444,
	"TestRotationAuthorityDraftRefusedBeforeMint":                            0.444,
	"TestRotationAuthorityRestoreDraftRefused":                               0.486,
	"TestRotationCascadePauses":                                              0.513,
	"TestRotationCompleteRestoreHoldsRotations":                              0.399,
	"TestRotationConcurrentCreate":                                           0.439,
	"TestRotationConcurrentStartsRespectTheOrgLeaseCap":                      0.513,
	"TestRotationConfigurationLifecycle":                                     0.429,
	"TestRotationCreateRefusals":                                             0.353,
	"TestRotationCreateRefusesAuthorityDraft":                                0.553,
	"TestRotationCredentialExpiry":                                           0.449,
	"TestRotationCredentialExpiryMatchesEitherKeyRole":                       0.355,
	"TestRotationCredentialExpiryOverLongHistory":                            0.454,
	"TestRotationDefaultListKeepsDeletedRotationsThatOweADrop":               0.445,
	"TestRotationDeferredRotationYieldsToTheNextDue":                         0.419,
	"TestRotationDeferredThenStartedIsNotOverdue":                            0.395,
	"TestRotationDefinitionsApplyEnvironmentDelete":                          0.415,
	"TestRotationDeleteClearsRestoreHold":                                    0.404,
	"TestRotationDeleteRefusedWhileRestoreHeld":                              0.713,
	"TestRotationDisabledRowNeverKeepsAHold":                                 0.36,
	"TestRotationEnvironmentDelete":                                          0.435,
	"TestRotationEnvironmentDeleteBlockedByRuns":                             0.369,
	"TestRotationEnvironmentDeleteNamesEveryBlockingRotation":                0.425,
	"TestRotationErrorCodeIsAFixedWordInSummaryAndRunsList":                  0.391,
	"TestRotationExecutorAbandonPastPublish":                                 0.505,
	"TestRotationExecutorAuditAttribution":                                   0.389,
	"TestRotationExecutorAuthorityLoss":                                      0.458,
	"TestRotationExecutorAuthorityLossBeforePublish":                         0.443,
	"TestRotationExecutorCrashBeforePublish":                                 1.256,
	"TestRotationExecutorCrashDuringRevoke":                                  0.845,
	"TestRotationExecutorDelayedCommit":                                      1.326,
	"TestRotationExecutorDeliveryPath":                                       0.423,
	"TestRotationExecutorHappyPath":                                          0.499,
	"TestRotationExecutorOrphanedCandidate":                                  0.962,
	"TestRotationExecutorPause":                                              0.41,
	"TestRotationExecutorPauseBeforePublish":                                 0.355,
	"TestRotationExecutorProviderDeleteGuard":                                0.529,
	"TestRotationExecutorQuarantineExits":                                    0.84,
	"TestRotationExecutorRealPostgres":                                       0.924,
	"TestRotationExecutorRestoreHazard":                                      0.454,
	"TestRotationExecutorRetriesExhaustedFirstCycle":                         0.625,
	"TestRotationExecutorRollbackBehindLingeringLock":                        0.63,
	"TestRotationExecutorRunsAKeyNarrowedAuthority":                          0.462,
	"TestRotationExecutorSlackWindowAndExtend":                               0.834,
	"TestRotationExecutorSupersededAcrossRotations":                          0.501,
	"TestRotationExecutorUnconfirmedDropBlocksEnvironmentDelete":             0.64,
	"TestRotationExpiringGaugeBounds":                                        0.504,
	"TestRotationExtendAfterWindowParks":                                     0.405,
	"TestRotationExtendHeldAndAuthorityRefusedStaysDueAfterRelease":          0.498,
	"TestRotationExtendHoldLandingAfterTheHoldReadStaysDueAfterRelease":      0.391,
	"TestRotationExtendIntentCoversAPublishAfterTheSupersessionCheck":        0.661,
	"TestRotationExtendIntentIsDurableBeforeTheProviderOpens":                0.615,
	"TestRotationExtendIsGated":                                              0.595,
	"TestRotationExtendRacingARestoreHoldIsRetriedAfterRelease":              0.526,
	"TestRotationExtendSkippedBySupersessionClosesItsIntent":                 0.654,
	"TestRotationExtendStopsForAHaltWhileTheProviderOpens":                   2.068,
	"TestRotationFailedCycleLeavesDeliveredValuesAndRecordsNoCandidate":      0.397,
	"TestRotationGaugesCountWhatNeedsAnOperator":                             0.515,
	"TestRotationGroupedKeyHaltsAtTheGate":                                   0.448,
	"TestRotationGroupedKeyRefusedAtCreate":                                  0.519,
	"TestRotationGroupedKeyRefusedAtResume":                                  0.476,
	"TestRotationHaltAuditSkippedWhenPauseWon":                               0.643,
	"TestRotationHaltReasonIsAFixedWord":                                     0.483,
	"TestRotationHaltedSlot":                                                 0.596,
	"TestRotationHaltsWhenItsAuthorityIsContained":                           0.406,
	"TestRotationHealthReadIsBoundedAndSeparate":                             0.371,
	"TestRotationHeldPublishedRunIsWokenBeforeItsCredentialExpires":          0.498,
	"TestRotationHeldRevokeExtendsDeliveredCredentialThenHalts":              0.785,
	"TestRotationHeldRotationDoesNotReconcileCandidates":                     0.341,
	"TestRotationHeldRotationDoesNotRecoverInFlightRuns":                     0.85,
	"TestRotationHoldAfterTheClaimStopsRecovery":                             0.809,
	"TestRotationHoldAfterTheClaimStopsTheOrphanDrop":                        0.373,
	"TestRotationHoldAfterTheClaimStopsTheReconciler":                        0.824,
	"TestRotationHoldDuringAClaimedRunLeavesTheRotationAlone":                0.898,
	"TestRotationHoldDuringARunSkipsTheRollbackDrop":                         0.424,
	"TestRotationHoldDuringThePublishTransactionRollsItBack":                 0.7,
	"TestRotationIncidentHaltDuringExtendAuditsPossiblyUntil":                0.732,
	"TestRotationIncidentHaltDuringThePublishTransactionRollsItBack":         0.795,
	"TestRotationInfraFaultCounterIsSeparateFromAttempts":                    0.483,
	"TestRotationKeyClaimsAcrossRoles":                                       0.358,
	"TestRotationKeyNarrowedCreator":                                         0.41,
	"TestRotationKeyNarrowedTransitionsNeedEnvironmentRead":                  0.429,
	"TestRotationLastRunsQueryIsBounded":                                     0.425,
	"TestRotationListPaging":                                                 0.58,
	"TestRotationLocalPrincipalHumanOnly":                                    0.37,
	"TestRotationMutationResponsesCarryTheSummary":                           0.346,
	"TestRotationOperationsAdmitHumanSessionOnly":                            0.0,
	"TestRotationOtherPrincipalDraftDoesNotBreakRotation":                    0.419,
	"TestRotationOverdueSurvivesDeferral":                                    0.443,
	"TestRotationOverlapClampDoesNotShortenTheDelay":                         0.475,
	"TestRotationOverlapDeadlineCountsWorkAfterTheLockRefresh":               0.394,
	"TestRotationOverlapDeadlineFollowsPublicationTime":                      0.441,
	"TestRotationOverlapDeadlineIsCommitTimePlusDelayAfterLateWork":          0.483,
	"TestRotationOwedDropCountsStayInsideTheirChain":                         0.491,
	"TestRotationPauseAllowedWhileRestoreHeld":                               0.387,
	"TestRotationPerOrgClaimCap":                                             0.524,
	"TestRotationProviderDeleteGuardCountsSupersededRole":                    0.375,
	"TestRotationProviderDeleteGuardIgnoresUnpublishedFailedRun":             0.428,
	"TestRotationProviderLifecyclePausesRotations":                           0.423,
	"TestRotationPublishBudgetRechecksAfterTheProjectLock":                   0.455,
	"TestRotationPublishBudgetRechecksAtCommit":                              0.453,
	"TestRotationPublishOnlyPrincipal":                                       0.443,
	"TestRotationPublishRollbackRecordsHeld":                                 0.965,
	"TestRotationPublishedRecoveryStillRunsTheExtendStepFirst":               0.45,
	"TestRotationPublishedRecoveryWaitsAFullDelayAfterTheCommit":             0.624,
	"TestRotationReaderRefusalIsIndistinguishable":                           0.399,
	"TestRotationRecoveredOverlapIsVisitedAtTheExtendMargin":                 0.646,
	"TestRotationRecoveryRecordsPaused":                                      0.371,
	"TestRotationRefusesAttendedEnvironments":                                0.421,
	"TestRotationRefusesMachine":                                             0.401,
	"TestRotationReleaseHoldCallers":                                         0.546,
	"TestRotationReleaseHoldPreflight":                                       0.421,
	"TestRotationReleaseHoldRefusesNonSessions":                              0.416,
	"TestRotationReleaseHoldRoute":                                           0.415,
	"TestRotationReleaseHoldUsesTheGate":                                     0.399,
	"TestRotationReleaseLeavesARefusedRunAlone":                              0.495,
	"TestRotationRequiresCeremony":                                           0.343,
	"TestRotationRestoreAfterOwnsObjectsRefusalIsDetectedOnRetry":            0.644,
	"TestRotationRestoreAssertionHoldsOnRevisionRestore":                     0.479,
	"TestRotationRestoreAssertionPassesAbsentValue":                          0.444,
	"TestRotationRestoreAssertionPassesLaterRunsVersions":                    0.45,
	"TestRotationRestoreHold":                                                0.474,
	"TestRotationRestoreHoldClearsQueuedRunNow":                              0.489,
	"TestRotationRestoreHoldFallbackPausesWithoutTheColumn":                  0.568,
	"TestRotationRestoreRefusalClearsOnQuarantineOnceTheAssertionHoldsAgain": 0.484,
	"TestRotationRestoreRefusalClearsOnceTheAssertionHoldsAgain":             0.725,
	"TestRotationRestoreRefusalSurvivesExtendOutage":                         0.958,
	"TestRotationRestoreRefusalSurvivesProviderOutageOnRetry":                0.731,
	"TestRotationResumeAfterAuthorityLossKeepsCredentialValid":               0.563,
	"TestRotationResumeAfterExhaustionKeepsCredentialValid":                  1.089,
	"TestRotationResumeAuthorityLost":                                        0.396,
	"TestRotationResumeByAnotherOperatorRefusedWhileTheAuthorityIsContained": 1.07,
	"TestRotationResumeKeyMissing":                                           0.363,
	"TestRotationResumeNarrowedAuthority":                                    0.615,
	"TestRotationResumeRefusesAuthorityDraft":                                0.443,
	"TestRotationRevokedCredentialSettlesByExpiry":                           0.428,
	"TestRotationRevokedCredentialSettlesCandidateByExpiry":                  0.458,
	"TestRotationRuleOnlyMemberTransitions":                                  0.394,
	"TestRotationRunConstraints":                                             0.408,
	"TestRotationRunNowGateFailureHalts":                                     0.497,
	"TestRotationRunNowManualRun":                                            0.613,
	"TestRotationRunNowRefusals":                                             0.601,
	"TestRotationRunNowRefusedUnlessActive":                                  0.418,
	"TestRotationRunNowRequestClearedByDeleteAndSystemPause":                 0.375,
	"TestRotationRunNowSkipOverlapReportsConsumers":                          0.445,
	"TestRotationRunValidUntil":                                              0.483,
	"TestRotationRunValidUntilAfterRecreate":                                 0.419,
	"TestRotationRunsListing":                                                0.433,
	"TestRotationStartRunRechecksTheOrgLeaseCap":                             0.369,
	"TestRotationStartRunReselectsAfterRunNow":                               0.48,
	"TestRotationStopDuringExtendReportsPossiblyUntil":                       1.33,
	"TestRotationSummaryCountsOwedDropsAndLastRun":                           0.428,
	"TestRotationSupersededDeadNeedsTheSkewMargin":                           0.526,
	"TestRotationSupersededRoleDroppedOnMintingProvider":                     0.556,
	"TestRotationSupersededRoleRevokedThroughTombstonedProvider":             0.496,
	"TestRotationTakeoverWaitsAProviderDeadlinePastTheLease":                 0.549,
	"TestRotationTenantIsolation":                                            0.47,
	"TestRotationTransitionLookupNeedsNoRead":                                0.394,
	"TestRotationTransitionsAreKeyAware":                                     0.566,
	"TestRowBatchFailureRollsBackEveryRow":                                   0.394,
	"TestRowBatchKeepsOrder":                                                 0.423,
	"TestRuleCapabilityChecksReadOnlyTheAskedProject":                        0.408,
	"TestRuleCensusIsConfinedToItsProject":                                   0.458,
	"TestRuleCreateBoundCountsDerivedNames":                                  0.395,
	"TestRuleCreateReadsOneProjectsEnvironmentsBeforeAuthorization":          0.955,
	"TestRuleCreateRefusalDoesNotProbeEnvironmentIDs":                        0.494,
	"TestRuleDelegation":                                                     0.392,
	"TestRuleDelegationAllEnvironmentsIgnoresEnvironmentGrants":              0.426,
	"TestRuleDelegationMissingKeyCapturesDenial":                             0.374,
	"TestRuleDelegationRefusalWorkHidesProjectExistence":                     0.374,
	"TestRuleDelegationRootFolderException":                                  0.415,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokePostgres":                  0.715,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokeSQLite":                    0.313,
	"TestRuleEnvNamesMigrationPostgres":                                      0.984,
	"TestRuleEnvNamesMigrationSQLite":                                        0.789,
	"TestRuleEnvNamesMigrationShapeProjectList":                              0.0,
	"TestRuleHiddenExceptionsOnlyFromManageableRules":                        0.471,
	"TestRuleListReadsEnvironmentsOnlyForShownNames":                         0.97,
	"TestRuleManagementRefusalQueryWork":                                     0.43,
	"TestRuleResolve":                                                        0.461,
	"TestRuleResolveAnswers":                                                 0.799,
	"TestRuleResolveIsolation":                                               0.553,
	"TestRuleResolveMatchesNamesAcrossProjects":                              0.879,
	"TestRuleResolveReadsOneProjectsEnvironments":                            0.7,
	"TestRuleWire":                                                          0.803,
	"TestRuleWireWideningNamesKeySelector":                                  0.82,
	"TestRulesManageableReadsOnlyTheAskedProject":                           0.415,
	"TestRulesManageableSharesCallerAndKeyMetadata":                         0.418,
	"TestRunHumanSessionDeliversThroughTheServerPostgres":                   0.925,
	"TestRunHumanSessionDeliversThroughTheServerSQLite":                     1.725,
	"TestSAMLArtifactsAreSingleUseAndDurable":                               0.021,
	"TestSAMLLoginReplay":                                                   1.306,
	"TestSAMLNameIDPolicyCannotJustifyCredentialRemoval":                    2.093,
	"TestSAMLProviderRecreation":                                            1.199,
	"TestSAMLSPKeyLifecycle":                                                1.149,
	"TestSCIMAdminMutationsMarkSerializedPhase":                             0.83,
	"TestSCIMAttentionStatePairs":                                           0.515,
	"TestSCIMAuditBlindsPredictableIdentity":                                0.425,
	"TestSCIMBindingLifecycle":                                              0.433,
	"TestSCIMBindingUniquenessRace":                                         0.46,
	"TestSCIMCaseVariantAttributesPersistOnce":                              0.343,
	"TestSCIMCaseVariantImmutableExtensionLeafPersistsOnce":                 0.419,
	"TestSCIMConcurrentDuplicateCreate":                                     0.644,
	"TestSCIMCreateIsOneQueryPath":                                          0.77,
	"TestSCIMCredentialIsRejectedOnNonSCIMOperations":                       0.556,
	"TestSCIMCredentialLifecycle":                                           0.554,
	"TestSCIMCriteriaMatrixIsComplete":                                      0.18,
	"TestSCIMDeactivatesAUserWithAStoredDirectionControl":                   0.378,
	"TestSCIMDeclaredExtensionsAreTheClosedTruth":                           0.424,
	"TestSCIMDiscoveryIsAnnotatedNotSilent":                                 0.44,
	"TestSCIMEligibilityIsRegistryDriven":                                   0.0,
	"TestSCIMEmailNeverLinks":                                               0.431,
	"TestSCIMEntraSequence":                                                 0.495,
	"TestSCIMGeneratedConnectionRetirementPreservesLiveOwners":              0.423,
	"TestSCIMGroupDisplayNameIsNotUnique":                                   0.383,
	"TestSCIMGroupMembershipCeilingIsAtomicAndLegacyReadsFailClosed":        0.48,
	"TestSCIMLockoutAcrossEveryReleasePathPostgres":                         2.756,
	"TestSCIMLockoutAcrossEveryReleasePathSQLite":                           0.234,
	"TestSCIMLockoutRetention":                                              0.455,
	"TestSCIMMakesNoOutboundCalls":                                          0.03,
	"TestSCIMManualRemainderWording":                                        0.459,
	"TestSCIMManualRemainsMeansManual":                                      0.415,
	"TestSCIMMappingNarrowingWithoutAuthorityDeltaDoesNotAdvance":           0.521,
	"TestSCIMMappingReconciliation":                                         0.525,
	"TestSCIMMappingWidenAndNarrow":                                         0.464,
	"TestSCIMMembershipUpdatesResourceTimestampOnlyWhenChanged":             0.609,
	"TestSCIMMultiGroupUnion":                                               0.381,
	"TestSCIMOktaSequence":                                                  0.497,
	"TestSCIMOperationsCarryTheirFormula":                                   0.0,
	"TestSCIMOrgChangesPreserveUnrelatedOrgSession":                         0.505,
	"TestSCIMOriginKindsAreNotHumanReleasable":                              0.0,
	"TestSCIMOriginTupleIsExact":                                            0.409,
	"TestSCIMPatchAtomicityOverTheWire":                                     0.486,
	"TestSCIMPatchMatrixOverTheWire":                                        0.722,
	"TestSCIMPayloadBoundsAreEnforcedAtWrite":                               0.0,
	"TestSCIMPayloadSchemasAreValidatedOnWrite":                             0.0,
	"TestSCIMPerBindingSerialization":                                       0.551,
	"TestSCIMPerBindingSerializationOrder":                                  1.065,
	"TestSCIMPresenceAndNoOp":                                               0.443,
	"TestSCIMProviderFailClosed":                                            0.401,
	"TestSCIMProvisionIsUngrantableThroughTheAPI":                           0.0,
	"TestSCIMProvisionThenLoginOIDC":                                        0.631,
	"TestSCIMProvisionThenLoginSAML":                                        0.9,
	"TestSCIMProvisionThenLoginSAMLEmailCarve":                              0.806,
	"TestSCIMPushEmitsPerEvent":                                             0.441,
	"TestSCIMPutReplacementSemantics":                                       0.43,
	"TestSCIMReconcileKeepsFreshOrigins":                                    5.575,
	"TestSCIMRedactsIdPStrings":                                             0.595,
	"TestSCIMRefusalOwnershipAcrossRealWire":                                0.765,
	"TestSCIMRefusesDirectionControlInUserName":                             0.394,
	"TestSCIMRestoreDrill":                                                  5.428,
	"TestSCIMRetirementUsesProofScopedBindingPrincipal":                     0.469,
	"TestSCIMStalenessThreshold":                                            0.528,
	"TestSCIMSyncInvalidatesSessions":                                       0.516,
	"TestSCIMTeardownPhaseOrder":                                            0.88,
	"TestSCIMTransitionTable":                                               0.478,
	"TestSCIMTwoBindingRace":                                                0.692,
	"TestSCIMUserLifecycle":                                                 0.548,
	"TestSCIMWireAdmission":                                                 0.458,
	"TestSCIMWireAdmissionOverHTTP":                                         0.911,
	"TestSCIMWireAttachIsIndistinguishable":                                 0.411,
	"TestSCIMWireIsNotMFAMandatory":                                         0.0,
	"TestSCIMWireMismatchOverDiscovery":                                     0.295,
	"TestSCIMWirePageMaterializationBound":                                  1.945,
	"TestSCIMWirePaging":                                                    0.45,
	"TestSCIMWireRefusesNothingBeforeAuthenticating":                        0.468,
	"TestSCIMZeroAuthorityOnCreate":                                         0.732,
	"TestSSHCertificatesLifecycle":                                          1.009,
	"TestSSHRotateCARefusesAnEarlierKey":                                    0.386,
	"TestScanningCanarySweep":                                               0.71,
	"TestScanningCriteriaMatrixIsComplete":                                  1.35,
	"TestSecretOccurrenceBatches":                                           0.433,
	"TestSecretOccurrenceRecordIsIdempotent":                                0.483,
	"TestSelectedDefinitionGroupCreationDoesNotRevealExcludedPresence":      0.854,
	"TestSelectedEnvironmentDefinitionAndInitialDraft":                      0.851,
	"TestSelfConfigCLIReauthPreservesExactDecision":                         0.755,
	"TestSelfConfigPasskeyRequiresUserVerification":                         0.675,
	"TestSelfConfigReauthExactDecision":                                     0.663,
	"TestSelfConfigSeedReencryptCAS":                                        0.446,
	"TestSelfConfigSeedReencryptRetireFence":                                0.885,
	"TestSelfConfigSeedReencryptRoundTrip":                                  0.443,
	"TestSelfConfigSetupCreatesAnOrdinaryProtectedProject":                  0.443,
	"TestSelfSessionSurfaceConfinesForeignArtifacts":                        0.08,
	"TestServiceAccountAggregateRollback":                                   0.82,
	"TestServiceAccountCreateAggregate":                                     0.524,
	"TestServiceAccountDeleteAggregate":                                     0.467,
	"TestServiceAccountDeleteSerializesMint":                                0.69,
	"TestSessionClockResolutionReuse":                                       1.93,
	"TestSharedLimiterWorkIsUniformForKnownAndUnknown":                      0.863,
	"TestSharingTheDirectoryFormulaDoesNotWidenTheCredential":               0.0,
	"TestShowHandoffFollowsEnvironmentNavigation":                           0.473,
	"TestShowHandoffReturnsBoundPolicy":                                     0.402,
	"TestSingleKeyGroupAssignmentDoesNotRevealOtherMembersPresence":         0.7,
	"TestSnapshotInsertsRetainProofBindingAndRollback":                      0.384,
	"TestStepUpBindingIsConsumed":                                           0.4,
	"TestStepUpDemandsARealFactorVerification":                              0.415,
	"TestStepUpElevates":                                                    0.774,
	"TestStepUpRefusesSupersededEpochTOTP":                                  0.635,
	"TestStepUpRevealIsSpentByValuePath":                                    0.34,
	"TestSupportedPostgresRestoreRejectsExhaustedSequences":                 3.964,
	"TestSupportedRestoreDestroysPendingAdapterMoveCredentials":             5.724,
	"TestTOTPConfirmSameStep":                                               0.65,
	"TestTOTPEnrolStartRevalidatesSession":                                  0.691,
	"TestTOTPOpensARevealWindow":                                            0.686,
	"TestTOTPStepUpReplay":                                                  0.728,
	"TestTargetFootprintRefusalWorkHidesExistence":                          0.725,
	"TestTemplateExpansion":                                                 0.571,
	"TestTenantRoutesDeclareForbiddenOnlyForMFA":                            0.03,
	"TestThePasskeyRouteIsNotAnEnvironmentOracle":                           0.693,
	"TestTheTOTPRouteIsNotAnEnvironmentOracle":                              0.859,
	"TestThrottleCrossingFollowsTheIdentifier":                              1.463,
	"TestThrottleCrossingNamesTheSelectedAccount":                           0.949,
	"TestThrottleCrossingResolvesEmailAccount":                              0.94,
	"TestTransitAdmissionLockAllowsForeignKeyChecksAndSerializesAdmissions": 0.351,
	"TestTransitConcurrentCreateHonorsEnvironmentLimit":                     0.389,
	"TestTransitEndToEnd":                                                   1.069,
	"TestTransitGeneratedStateListScopeAndCAS":                              0.384,
	"TestTransitKeyNamesOnlyTenantCallers":                                  0.497,
	"TestTransitMLDSA65APILifecycle":                                        0.585,
	"TestTransitMLDSA65EndToEnd":                                            1.46,
	"TestTransitPublicSurfaceMLDSA65Postgres":                               30.32,
	"TestTransitPublicSurfaceMLDSA65SQLite":                                 20.495,
	"TestTransitPurgeFencesDelayedCancellation":                             0.364,
	"TestTransitRotationCountsRetainedVersions":                             0.45,
	"TestTransitTrimFencesConfigurationAndPreservesUnprocessedMaterial":     0.355,
	"TestTransitVerifyCustodyAvailability":                                  0.53,
	"TestTwoInstancesDirectoryAndWorkspace":                                 1.945,
	"TestUnavailableExternalIdentityCannotAuthorizePasskeyRemoval":          1.985,
	"TestUnavailableExternalIdentityCannotAuthorizeUnlink":                  2.358,
	"TestUnenrolledAllowedByPolicy":                                         0.535,
	"TestUnenrolledIsGatedIntoSetup":                                        0.699,
	"TestUnicodeParameterContractChargesBytes":                              0.516,
	"TestUnknownLoginArtifactIsRefusedBeforeVerification":                   0.17,
	"TestValueCellNamesUpdatedBy":                                           0.39,
	"TestVaultConcurrentCrossSurfaceReservationsHaveOneWinner":              0.609,
	"TestVaultCrossSurfaceCustodyGuardsReserveAndPrepare":                   0.391,
	"TestWebAuthnCeremonyExpiry":                                            0.671,
	"TestWebAuthnClone":                                                     0.744,
	"TestWebAuthnDeleteAccountScoped":                                       0.713,
	"TestWebAuthnEnrolProof":                                                0.863,
	"TestWebAuthnLoginHandleMismatch":                                       0.71,
	"TestWebAuthnLoginNoAccountThrottle":                                    0.734,
	"TestWebAuthnPasskeyOnlyPostgres":                                       1.061,
	"TestWebAuthnPasskeyOnlySQLite":                                         0.364,
	"TestWebAuthnProofPossessionFirst":                                      0.861,
	"TestWebAuthnReauthBindingMismatch":                                     0.716,
	"TestWebAuthnRoundtrip":                                                 0.665,
	"TestWebAuthnStepUpReauth":                                              0.646,
	"TestWebAuthnStepUpThrottle":                                            0.749,
	"TestWebAuthnSyncedNotFlagged":                                          0.714,
	"TestWebAuthnUVRefused":                                                 0.732,
	"TestWithinOneRefusalWindowRepeatsAfterTheWindowEnds":                   0.895,
	"TestWorkloadRevealHistoryPin":                                          0.529,
	"TestWorkspaceApprovalSerializesGenerationRevocation":                   1.44,
	"TestWorkspaceAssuranceAndStepUp":                                       0.416,
	"TestWorkspaceConsentConcurrentApprovalAndConsumption":                  0.414,
	"TestWorkspaceConsentOriginAndLiveness":                                 0.554,
	"TestWorkspaceRedemptionSerializesGenerationRevocation":                 1.56,
	"TestWorkspaceSessionIsAdmittedOnlyByAuthenticateCaller":                0.195,
	"TestWorkspaceSessionRefusesAForeignOrigin":                             0.115,
	"TestWorkspaceSessionsAreBoundToTheirRequestingOrigin":                  0.065,
	"TestZeroRemotesOriginateZeroConnections":                               0.88,
	"TestZeroWindowForcesAPasskeyPerDisclosure":                             0.753,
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
