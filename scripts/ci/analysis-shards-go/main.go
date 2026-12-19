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
	return plan, nil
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
const raceWeightsSource = "ci-dev run 50137871364 on dev dd4342e37 (2026-12-17)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  601.207,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.557,
	"cmd/bench-scan":                       1.017,
	"cmd/hikyo":                            1.155,
	"cmd/hikyo-receiver-example":           1.109,
	"internal/adapter":                     1.073,
	"internal/adapter/awssm":               2.431,
	"internal/adapter/awssm/awssmtest":     1.042,
	"internal/adapter/cloudflare":          1.042,
	"internal/adapter/encryptedwebhook":    5.296,
	"internal/adapter/forgejo":             1.432,
	"internal/adapter/githubactions":       3.227,
	"internal/adapter/gitlab":              1.301,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.49,
	"internal/admission":                   2.121,
	"internal/app":                         6937.103,
	"internal/audit":                       1.06,
	"internal/auditexport":                 1.189,
	"internal/authz":                       2.653,
	"internal/authz/gen":                   5.139,
	"internal/backupreceipt":               1.49,
	"internal/bench":                       1.047,
	"internal/boundary":                    5.569,
	"internal/bridgerevocation":            7.226,
	"internal/buildcompat":                 1.061,
	"internal/cli":                         21.894,
	"internal/clientauth":                  1.043,
	"internal/clienterr":                   0.0,
	"internal/clienttrust":                 1.425,
	"internal/compose":                     1.448,
	"internal/config":                      4.957,
	"internal/configrollout":               18.815,
	"internal/conformance":                 205.019,
	"internal/console":                     1.013,
	"internal/crypto":                      4.014,
	"internal/crypto/backup":               25.264,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      12.152,
	"internal/definitions":                 1.167,
	"internal/delivery":                    1.011,
	"internal/deliverytarget":              2.914,
	"internal/devupgrade":                  3.21,
	"internal/diagnostics":                 1.01,
	"internal/disclose":                    1.295,
	"internal/domain":                      1.359,
	"internal/dotenv":                      1.05,
	"internal/dynamic":                     1.018,
	"internal/dynamic/postgres":            1.016,
	"internal/encryptedreceiver":           1.056,
	"internal/federationhttp":              1.282,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.492,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.017,
	"internal/importer":                    20.488,
	"internal/jsonwire":                    1.013,
	"internal/jwkssource":                  1.145,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.027,
	"internal/mail":                        1.621,
	"internal/mailtest":                    1.059,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   5.851,
	"internal/modroot":                     1.015,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.021,
	"internal/oauth2rp":                    1.042,
	"internal/oidcfed":                     1.834,
	"internal/oidcrp":                      11.474,
	"internal/oidctest":                    1.085,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.013,
	"internal/operator":                    14.126,
	"internal/operator/api/v1alpha1":       5.99,
	"internal/operator/client":             1.932,
	"internal/pairing":                     1.034,
	"internal/parameters":                  1.038,
	"internal/pathutil":                    1.019,
	"internal/pki":                         16.883,
	"internal/recoverybridge":              1.934,
	"internal/releaseidentity":             1.018,
	"internal/releasetrust":                164.206,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.421,
	"internal/repscan":                     1.655,
	"internal/runtimeconfig":               1.094,
	"internal/samlsp":                      1.906,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.061,
	"internal/scanning/bench":              1.011,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.018,
	"internal/schema":                      1.194,
	"internal/scimproto":                   1.062,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.033,
	"internal/securitydeployment":          18.707,
	"internal/securityfeed":                3.126,
	"internal/securitymaintenance":         3.567,
	"internal/securitystatus":              1.06,
	"internal/selfupdate":                  18.33,
	"internal/server":                      76.105,
	"internal/service":                     2879.14,
	"internal/sshca":                       5.167,
	"internal/storagehealth":               1.218,
	"internal/store":                       3297.821,
	"internal/store/auditrow":              1.017,
	"internal/store/authn":                 1.02,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               362.553,
	"internal/store/pggen":                 0.0,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    42.374,
	"internal/store/upgrade":               660.228,
	"internal/testutil/fixtureref":         1.155,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.01,
	"internal/tlspolicy":                   6.579,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.104,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 5.131,
	"internal/updater":                     1.091,
	"internal/upgradeassembly":             1.23,
	"internal/upgradebundle":               1.499,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               11.91,
	"internal/upgradecustody":              441.683,
	"internal/upgradegate":                 1878.445,
	"internal/upgradegate/testfixture":     0.0,
	"internal/webauthnrp":                  1.069,
	"internal/webauthntest":                1.022,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   1.895,
	"scripts/acceptance/mcp-fixture":       1.875,
	"scripts/ci":                           966.776,
	"scripts/ci/analysis-shards-go":        35.122,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/benchmark":                 5.062,
	"scripts/ci/chartdoctor":               3.103,
	"scripts/ci/chartfixture":              1.094,
	"scripts/ci/checksuites":               1.031,
	"scripts/ci/codspeed-budget":           0.0,
	"scripts/ci/codspeed-verify":           1.029,
	"scripts/ci/feedback-reuse-size":       1.018,
	"scripts/ci/host-upgrade-helper":       0.0,
	"scripts/ci/hybridget":                 1.036,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.014,
	"scripts/ci/pr-benchmark-control":      0.0,
	"scripts/ci/pr-gate":                   54.969,
	"scripts/ci/prepare-lint-cache":        1.058,
	"scripts/ci/qualification":             9.894,
	"scripts/ci/queue-report":              2.421,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.084,
	"scripts/ci/run-job-steps":             30.072,
	"scripts/ci/securitycomposerehearsal":  1.084,
	"scripts/ci/source-proof":              2.851,
	"scripts/ci/unattendedfixture":         1.052,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.025,
	"scripts/mcp-production-client":        1.171,
	"scripts/mcp-public-smoke":             1.288,
	"scripts/operator-floor":               2.3,
	"scripts/ops-floor":                    1.046,
	"scripts/release":                      1.322,
	"scripts/release/assemble-upgrade":     167.397,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  6.851,
	"scripts/release/nightly":              1.385,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               24.025,
	"scripts/security/alert-route":         1.871,
	"scripts/security/artifact-harness":    1.758,
	"scripts/security/release-evidence":    1.122,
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
		"TestApigenUsesOmitzeroNotOmitempty":                             35.74,
		"TestDeveloperCredentialCeremoniesSupportFullCatalogue":          1.19,
		"TestFreezeAllowsBothReauthAmendmentsTogether":                   6.02,
		"TestFreezeAllowsOnlyTheAccessReauthAmendment":                   80.16,
		"TestFreezeAllowsOnlyTheDynamicClassAmendment":                   39.22,
		"TestFreezeAllowsOnlyTheMLDSA65Amendment":                        154.53,
		"TestFreezeAllowsOnlyTheMintReauthAmendment":                     91.71,
		"TestFreezeContractRefusesForbiddenChanges":                      1.94,
		"TestFreezeContractRefusesForbiddenChangesInTheRealSpec":         78.39,
		"TestFreezeGateIsGreenAgainstAnIdenticalDocument":                6.17,
		"TestFreezeKnownFalseRefusals":                                   8.26,
		"TestFreezeRejectsPropertyRemovalsRegardlessOfSunset":            1.63,
		"TestMLDSA65EnumLocations":                                       29.97,
		"TestOperationForDerivesArtifactEligibilityFromEmbeddedContract": 2.18,
		"TestParityRowsTheSPAReachesAreWebUIRows":                        4.53,
		"TestParityWebUIRowsAreReachedByTheSPA":                          4.38,
		"TestReauthEnumLocations":                                        49.32,
	},
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           47.69,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 10.415,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        296.47,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      23.94,
		"TestAdminAuthResourceOwnership":                                                  27.853,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       5.493,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  26.52,
		"TestAdminCreateRequiresFreshServerSeed":                                          27.49,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 14.048,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     20.64,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     21.198,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          29.393,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        345.26,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.14,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         24.2,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               23.71,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       23.22,
		"TestBackupRestoreDiagnosticsLevels":                                              49.465,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            26.24,
		"TestBootResourceOwnershipOnFailure":                                              36.868,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               19.91,
		"TestBootWarmsOpenAPIBeforeListening":                                             19.55,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       22.17,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  24.27,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            15.36,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.035,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             12.01,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   23.203,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     21.7,
		"TestBootstrapDeploymentRejectsReplacedAliasAndExpiredPrivateProof":               1.05,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           10.87,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       11.155,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       24.83,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            1.128,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       15.248,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           53.703,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        23.02,
		"TestCompatRolloutAuthorityIsAudited":                                             7.638,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        16.89,
		"TestCoordinatorFollowsTheRouteItSaved":                                           43.17,
		"TestCustodyBackupPolicyAgainstRealVault":                                         3.39,
		"TestDevBootGeneratesAndReusesRootKey":                                            16.18,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  26.17,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       20.96,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   24.29,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 25.36,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              12.05,
		"TestEmailInvitationFailureCountedAcrossActivation":                               20.13,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  8.505,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 45.88,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  13.528,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   12.19,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   62.02,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              29.173,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                24.35,
		"TestInstallDefaultTLSProfile":                                                    11.458,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   15.725,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      6.373,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            14.98,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            17.293,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         20.26,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             27.715,
		"TestMigrateNeedsNoRootKey":                                                       18.35,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        20.155,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            5.548,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              21.643,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            10.845,
		"TestNativeEnrollmentIsIdempotent":                                                17.32,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          12.053,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          12.878,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 11.8,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 22.95,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               12.668,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         77.753,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 36.725,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        31.768,
		"TestNativeRollbackResumesFromRollingBack":                                        19.14,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   18.975,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            98.755,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                19.72,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  22.548,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  9.188,
		"TestNextRootPreparationRejectsUnavailableSources":                                60.745,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 19.77,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           18.04,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              26.21,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             12.243,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               19.03,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                19.26,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         21.1,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     3.41,
		"TestNodeRuntimePostgresPoolAppliesWithoutReplacingIdentity":                      1.003,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   24.71,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          17.76,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                24.81,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               16.83,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             23.788,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     13.57,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              24.94,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  16.97,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                18.78,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               24.49,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   21.84,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    16.75,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           11.003,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          22.42,
		"TestPassedFinalGateNeedsEveryCondition":                                          17.745,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  15.393,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              5.69,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       24.15,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  18.32,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           19.573,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                54.868,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             2.0,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           44.258,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              13.123,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   37.593,
		"TestRefusedBackupExportKeepsDueCheckError":                                       23.93,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          17.86,
		"TestRefusedBackupExportRecordsFailure":                                           14.05,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          16.75,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              1.405,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          19.42,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           1.163,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             20.593,
		"TestRollbackJournaledResumesFromRollingBack":                                     36.175,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       3.075,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            2.193,
		"TestRollbackReadFailuresAreNotPermission":                                        13.713,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    25.858,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         70.605,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                47.568,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             25.973,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         147.498,
		"TestRotationSweepErrorsCarryTheirStage":                                          18.82,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              16.93,
		"TestRotationWorkerStopsWithItsContext":                                           16.74,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               30.08,
		"TestSchedulerHAThreeNodesOnePostgres":                                            2.17,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           20.56,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    429.52,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        31.863,
		"TestServeCancellationStopsBothListeners":                                         22.43,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             26.44,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      24.24,
		"TestServerDiagnosticsLevelsAndReadiness":                                         25.59,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                5.003,
		"TestSingletonReplacementBootUsesActualHAMode":                                    2.393,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.09,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                333.52,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  31.245,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      14.498,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   1.04,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     42.348,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              22.0,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   44.068,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          29.588,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     74.098,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   47.905,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  58.82,
		"TestUpgradeDrillDiagnosticsLevels":                                               77.365,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        42.543,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    69.675,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           14.565,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             96.568,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   13.36,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        55.173,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  17.01,
	},
	"internal/service": {
		"TestAckTokenForeignKeyringRejected":                                                  1.17,
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                             24.26,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                                     20.61,
		"TestAdapterCeremonyErrorClassification":                                              2.66,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                         26.65,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                               23.71,
		"TestAdapterCreateAndAddTargetRefuseBeforeCredentialOrProviderWithoutCeremony":        1.24,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                             19.25,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                               5.53,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":                      1.35,
		"TestAdapterOriginMoveCredentialFailureRequiresAttentionAndCancelReconvergesOldRoute": 1.08,
		"TestAdapterOriginMoveKeepsOldRouteAndCredentialThroughScrubBarrier":                  1.07,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                                  1.59,
		"TestAdapterProviderGateUsesSecurityClock":                                            1.32,
		"TestAdapterTargetAddRefusesDestinationEffectiveNameCollisionAtomically":              20.17,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                        2.89,
		"TestAdapterTargetWidenRequiresRevealAcrossEveryAdapterEnvironment":                   22.46,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":                    19.69,
		"TestApplyTargetMutationClassifiesUpdateAndMove":                                      1.64,
		"TestApplyTargetMutationConcurrentChangesUseLockedGeneration":                         23.26,
		"TestApplyTargetMutationKeepsMovePolicyInsideService":                                 1.17,
		"TestApplyTargetMutationRequiresCeremonyForUpdateAndMove":                             1.32,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                         25.42,
		"TestBackupRetentionCeilingAndRecovery":                                               28.92,
		"TestBackupRetentionFailuresPersist":                                                  59.62,
		"TestBackupRetentionUncertaintyPreservesCandidates":                                   128.42,
		"TestBuildCurrentStatePresenceEquivalence":                                            2.42,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                                    12.048,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":                23.165,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":                    23.068,
		"TestDeliveryPollWork": 31.15,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                       14.563,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                  3.15,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                            2.59,
		"TestDiagnosticsReportListenerTLSProfile":                                      22.65,
		"TestEmailInvitationDispatchOutcomes":                                          21.05,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                     145.65,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                           25.81,
		"TestFillPageDensePaging":                                                      1.05,
		"TestGitLabAdapterPersistsTransportPolicyScopeAndFlags":                        1.15,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                             23.55,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                 15.65,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":         14.368,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                     16.503,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                    1.35,
		"TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation":                    25.08,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                 24.9,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                    26.74,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                             21.25,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                    25.18,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                  94.99,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                   11.703,
		"TestPendingDraftViewEvaluatesTheTrimmedValue":                                 13.683,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                  11.83,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                       45.37,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                    1.81,
		"TestPreparedServiceFixtureWritesStayInTheirCopy":                              1.17,
		"TestPresenceIndexEquivalence":                                                 1.39,
		"TestProveValuesReadable":                                                      19.68,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                     24.1,
		"TestPruneSweepsDeadExportDebris":                                              22.57,
		"TestPublishTrimsAPaddedPendingMailPassword":                                   11.745,
		"TestRecordBackupRefusesChangedCiphertext":                                     20.51,
		"TestRestoreOfAPaddedRevisionMatchingLiveStagesNothing":                        14.873,
		"TestRootRotationAnonymousDoesNotExposeWrapperState":                           22.3,
		"TestRootRotationAnonymousOutcomeDoesNotExposeConfigurationOrPhase":            22.93,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                         18.46,
		"TestRootRotationPreconditionsAreConflictsWithTheirReason":                     21.81,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                       22.9,
		"TestRootRotationReauthorizesAfterRootSourceRead":                              23.38,
		"TestRoutingPreflightHoldsOrgSlotBeforeProviderWork":                           21.73,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                             14.82,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                      25.05,
		"TestSecurityMaintenanceReadAuthorizesLikeUpdateStatusAndAuditsTheRead":        13.44,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                        31.458,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                    15.585,
		"TestSelfConfigBootstrapLoadsItsPublishedConfiguration":                        15.613,
		"TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead":                      13.57,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":             19.06,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":        16.528,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":            16.058,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                12.695,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":      12.32,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                      50.218,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                   14.453,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                     12.075,
		"TestSelfConfigHAAdoptionRejectsDifferentSeedsAtomically":                      1.008,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":          1.585,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                   11.353,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                21.33,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":      16.408,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":            16.087,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":        16.063,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                             12.318,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":            14.53,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":  16.058,
		"TestSelfConfigInvalidMailPublishRetainsActiveConfiguration":                   15.493,
		"TestSelfConfigInvalidOwnerValuePublishNamesTheKey":                            10.45,
		"TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly":                     14.76,
		"TestSelfConfigKeysAreShownInReleaseFolders":                                   15.555,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                10.23,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                    15.993,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                      8.875,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                     12.088,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                      16.548,
		"TestSelfConfigOriginRecovery":                                                 43.545,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":              14.49,
		"TestSelfConfigPostgresLifecycle":                                              1.453,
		"TestSelfConfigPublishNeedsExplicitReauthenticatedApply":                       15.063,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":           11.68,
		"TestSelfConfigResolveRuntimeBundleDoesNotAcknowledgeOrAcceptNetworkAuthority": 11.663,
		"TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication":           15.765,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                  8.263,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":          15.818,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                    16.638,
		"TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable":                      15.5,
		"TestSelfConfigTestMailChargesFivePerPrincipalPerHour":                         15.605,
		"TestSelfConfigTestMailRecordsOutcomeAfterActorRevocation":                     14.528,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                 34.11,
		"TestSelfConfigTrimsAStagedMailPassword":                                       8.98,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":             10.268,
		"TestSessionCompletionCreatesFactorParity":                                     22.84,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                     37.23,
		"TestSessionCompletionRotationPreservesProjectionAndReplacesFactors":           23.28,
		"TestTLSDowngradeCause":                                                        9.11,
		"TestTargetedKeyDeleteCascadesMembershipAndQueuesOwnedSlotPrune":               24.24,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                          22.85,
		"TestUpdateOutcomeRetryAfterAcknowledgementFailureIsIdempotent":                20.97,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                        23.36,
		"TestUpdateRequestRequiresRecentHumanAuthenticationBeforeHelperContact":        23.49,
	},
	"internal/store": {
		"TestAWSMovesRefuseCrossKindCaseFoldedPendingClaim":                 31.6,
		"TestAWSSharedKindAdoptionPostgres":                                 5.15,
		"TestAWSSharedKindAdoptionSQLite":                                   48.2,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     24.04,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              6.14,
		"TestAdapterAdoptionLedgerCollisionIsConflictSQLite":                19.75,
		"TestAdapterAdoptionProvenancePostgres":                             1.71,
		"TestAdapterAdoptionProvenanceSQLite":                               21.2,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       73.77,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":           25.74,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        18.94,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   16.63,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                29.7,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         24.3,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   1.65,
		"TestAdapterConfigurationWriterAuthoritySQLite":                     32.33,
		"TestAdapterConflictInsertIdempotentAcrossRetries":                  16.83,
		"TestAdapterConflictsHideStaleGeneration":                           24.8,
		"TestAdapterDeadCredentialScrubTerminatesAndEnumeratesOrphans":      23.92,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":                 19.37,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    26.54,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          24.28,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      32.4,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               18.84,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":               33.12,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     24.12,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         18.0,
		"TestAdapterJournalFinishesUnsentIntentBeforeAuthorityAbort":        14.48,
		"TestAdapterJournalFinishesUnsentIntentBeforeGenerationAbort":       19.58,
		"TestAdapterJournalPUTNotFoundEndsEffectBeforeFreshCreateRetry":     14.57,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":             16.55,
		"TestAdapterJournalRefusesOwnedMissingCompletionAfterRelease":       18.0,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              24.58,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      15.35,
		"TestAdapterJournalReleasedStateRetainsLedgerRow":                   19.86,
		"TestAdapterOriginReusableAfterTombstonePostgres":                   2.17,
		"TestAdapterOriginReusableAfterTombstoneSQLite":                     16.6,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         20.3,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   26.44,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    16.43,
		"TestAdapterProviderSwitchRequiresHostContext":                      19.24,
		"TestAdapterReserveRebindsReleasedHistoryToActivatedRoute":          24.13,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                    16.6,
		"TestAdapterStaleWorkerIsFencedAfterReclaim":                        34.65,
		"TestAdapterStampsCompareLexicallyAcrossBridges":                    20.64,
		"TestAdapterSuccessPersistsProviderWarnings":                        20.4,
		"TestAdapterTargetKeysAndHealthCounts":                              16.69,
		"TestAdapterTargetSurfacesPossibleCaptureWithoutClaimingOwnership":  25.66,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       28.27,
		"TestCanonicalOriginAdoptionPostgres":                               31.1,
		"TestCanonicalOriginAdoptionSQLite":                                 360.14,
		"TestCloudflareTargetsPostgres":                                     1.66,
		"TestCloudflareTargetsSQLite":                                       23.21,
		"TestConcurrentAWSOriginAdoptionPostgres":                           2.65,
		"TestConcurrentAWSOriginAdoptionSQLite":                             20.42,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        8.23,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       2.51,
		"TestCoordinationPostgres":                                          2.07,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       2.08,
		"TestCoordinationSQLite":                                            15.42,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  35.0,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    42.05,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         3.01,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     3.18,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         17.66,
		"TestGitLabAdoptionScopePostgres":                                   5.01,
		"TestGitLabAdoptionScopeSQLite":                                     33.42,
		"TestKeyRotationInvariantsPostgres":                                 1.83,
		"TestKeyRotationInvariantsSQLite":                                   33.52,
		"TestMoveReplacementUnsentReservationsPostgres":                     13.2,
		"TestMoveReplacementUnsentReservationsSQLite":                       214.21,
		"TestOpenSQLiteCapsConnectionPools":                                 25.86,
		"TestOriginMoveEndpointIdentityPostgres":                            2.63,
		"TestOriginMoveEndpointIdentitySQLite":                              20.33,
		"TestPausedAdapterMovesPostgres":                                    23.06,
		"TestPausedAdapterMovesSQLite":                                      198.74,
		"TestPostgresPoolSessionsDropDeadClients":                           1.6,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           7.31,
		"TestPostgresSourceProofBindsAliasAndExpires":                       3.8,
		"TestPostgresSourceProofRefusesRecoveryChange":                      3.69,
		"TestPostgresSourceProofRejectsClonedInstallation":                  3.15,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  2.54,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                2.74,
		"TestPostgresTimestampsAreUTC":                                      2.7,
		"TestPreparedPostgresPoolConcurrentCoordination":                    3.23,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                5.32,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      1.67,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      2.68,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   11.18,
		"TestPreparedPostgresPoolSQLitePolicy":                              25.76,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                   49.83,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 31.84,
		"TestReleasedAdoptionRecoveryPostgres":                              16.81,
		"TestReleasedAdoptionRecoverySQLite":                                197.56,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          20.74,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations":   39.05,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":        17.28,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  17.43,
		"TestSQLiteBeginFailuresReleaseOwnership":                           124.31,
		"TestSQLiteCanceledSettlementRetainsAdmission":                      47.06,
		"TestSQLiteCommitRefusesCallerCancellationBeforeSQLPropagation":     26.39,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                   37.39,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        21.32,
		"TestSQLiteSettlementPoolsAndErrors":                                29.1,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":               37.76,
		"TestSelfConfigPostgres":                                            5.34,
		"TestSelfConfigSQLite":                                              23.02,
		"TestTeardownMoveRefusalPostgres":                                   7.9,
		"TestTeardownMoveRefusalSQLite":                                     79.92,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         2.64,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           25.81,
		"TestVaultCrossSurfaceAdoptionPostgres":                             10.69,
		"TestVaultCrossSurfaceAdoptionSQLite":                               116.77,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           6.48,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    4.0,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       4.26,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.1,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        5.78,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           7.15,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  29.03,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        59.36,
		"TestFreshReconciliationOnlyBeforePopulation":                         6.37,
		"TestLegacyGenesisAndMigrationTamper":                                 4.55,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            13.86,
		"TestManagedConfigurationMigrationBothDatabases":                      365.7,
		"TestMigrationProcessCrashAfterIndividualCommits":                     2.45,
		"TestMigrationResumeRejectsCorruptHistoryBeforeTargetEffects":         1.71,
		"TestPostgresNonTableCatalogDriftRefuses":                             2.36,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.38,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      7.08,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                4.51,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      22.63,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 4.39,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   6.86,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      4.1,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             31.06,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       5.78,
		"TestSnapshotRejectsAppliedHistoryDrift":                              6.39,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           7.94,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       24.49,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        4.34,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       42.55,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       74.84,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     22.93,
		"TestCustodyNeverReplacesExistingKeys":                       8.54,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           3.67,
		"TestCustodyRefusesUnsafePathsAndFiles":                      3.71,
		"TestEncryptedCustodyRoundTripAndClose":                      9.17,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       4.31,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       22.24,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              69.32,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 26.15,
		"TestRootRotationKeepsAHybridBackupIdentity":                 59.84,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     55.77,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  26.26,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  194.18,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          110.51,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 38.74,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     32.62,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           75.21,
		"TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects":                           23.84,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         50.87,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          19.4,
		"TestGatePopulatedProcessCrashRoutes":                                              308.85,
		"TestGateProcessCrashRestart":                                                      207.92,
		"TestGateResumesAlongTheRouteItSaved":                                              29.12,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       30.48,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  39.79,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         24.8,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         40.75,
		"TestOperatorRotationJournalCrashResume":                                           78.99,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       25.14,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               20.0,
		"TestPackagedNightlyReleaseUpgrade":                                                163.19,
		"TestPostgresSignedGateCanonicalRendering":                                         6.41,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            17.31,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                40.18,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          63.04,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     23.17,
		"TestResumeRefusesATamperedRouteLength":                                            38.32,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               66.69,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           19.9,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 17.28,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     28.05,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          30.58,
	},
	"scripts/ci": {
		"TestAlertScriptFixtures":                                          1.9,
		"TestAppleNativeRunnerPolicy":                                      11.29,
		"TestAppleSigningPhaseTransferBindsSignedBytes":                    1.1,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":                 3.32,
		"TestCompatibilityUnchangedFixture":                                5.25,
		"TestCompleteShardWorkflowProvenanceAndMigration":                  82.59,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":                2.73,
		"TestCoverageInventoryRejectsExecutionReductions":                  18.53,
		"TestDesktopReleaseFixtures":                                       1.935,
		"TestDevActivationAndDiscoveryFixtures":                            2.338,
		"TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization": 1.41,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":              2.85,
		"TestDocsQueueWorkflowUsesTrustedPlanAndRecomputesGate":            1.69,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":                1.66,
		"TestGitOpsFixtureCoverageAdditionIsExact":                         2.51,
		"TestGoAffectedPackagesFixture":                                    2.11,
		"TestGolangciPackageSelectionFixture":                              1.29,
		"TestHomebrewNightlyPublisherFixtures":                             1.29,
		"TestInvariantsWorkflowRejectsMutations":                           2.99,
		"TestMailFixtureCoverageAdditionsAreExact":                         7.15,
		"TestMainOnlyConfiguration":                                        1.36,
		"TestModuleOriginFixtures":                                         1.58,
		"TestNoBareBashTestRelyingOnErrexit":                               4.04,
		"TestPnpmReuseWorkflowRejectsRegressions":                          1.61,
		"TestPrePushHookFixture":                                           2.135,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":            4.1,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":               2.24,
		"TestQueueRetryOnlyRerunsFailedHeadPublishers":                     1.36,
		"TestQueueRetryWaitDoesNotSleepPastItsOwnDeadline":                 1.39,
		"TestQueueRetryWaitKeepsTheReserveForGroupJobs":                    1.25,
		"TestQueueRetryWaitLeavesRoomForTheBudgetReadAfterItsSleep":        1.25,
		"TestQueueRetryWaitReleasesHeldGroupJobsAfterOneReset":             1.14,
		"TestQueueRetryWaitSendsNoRerunRequestAfterSixtySixMinutes":        1.03,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes":        2.03,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":                 2.23,
		"TestReleaseBinaryRetainsScannerSymbols":                           3.2,
		"TestReleaseFloorBenchImmutableSourceContract":                     1.45,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":                 2.03,
		"TestReuseBudgetModel":                                             19.59,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":                      6.17,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":                  7.78,
		"TestReusePolicyModulePathIsExact":                                 8.72,
		"TestReusePolicyNeverImportsYAMLFromTheCheckout":                   9.71,
		"TestReusePolicyParsesEverySaveStepForm":                           33.52,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                       3.22,
		"TestReusePolicyWriterGuardIsExact":                                10.72,
		"TestReusePruneDeletesDeadEntriesOnly":                             1.72,
		"TestReusePruneHeadroom":                                           6.87,
		"TestSecurityPatchPlanFixture":                                     9.33,
		"TestSeedPrunesSupersededEntriesOnly":                              1.09,
		"TestSharedGoReuseWorkflowRejectsRegressions":                      1.92,
		"TestSnapshotResourceBoundsPreserveCoverage":                       1.83,
		"TestSourceSecurityGateTrustedBaseMigration":                       1.64,
		"TestStaticInvariantsNeverSelectDatabaseSuites":                    1.11,
		"TestStaticInvariantsSelectTheRegistryAndBoundaryChecks":           1.9,
		"TestSupplyChainClassifierProbesConsumedData":                      8.69,
		"TestSupplyChainClassifierSendsImportedEmbedsToTest":               11.32,
		"TestSupplyChainDataDirectoriesHaveASample":                        8.99,
		"TestSupplyChainDataHelpersMustNotRunArguments":                    10.87,
		"TestSupplyChainDirExemptionsHoldStructurally":                     33.07,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":             11.44,
		"TestSupplyChainExemptionsHoldStructurally":                        19.49,
		"TestSupplyChainFixtureInputsSelectTheJob":                         13.5,
		"TestSupplyChainGoExecsAreDeclared":                                8.35,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":                  20.48,
		"TestSupplyChainGuardsFailIndependently":                           25.23,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":           72.32,
		"TestSupplyChainImportedEmbedsAreGuardedNotListed":                 10.1,
		"TestSupplyChainImportedEmbedsFailWhenGoListFails":                 9.94,
		"TestSupplyChainImportedPackagesNameNoScripts":                     13.57,
		"TestSupplyChainInputListCoversEveryInput":                         8.44,
		"TestSupplyChainNamedNotReadIsCurrent":                             7.43,
		"TestSupplyChainParityCallGuardRejectsAnEmptyRegistry":             7.02,
		"TestSupplyChainParityCallGuardRequiresANonEmptyArgument":          6.56,
		"TestSupplyChainPinnedToolsDirectoryIsListed":                      9.7,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":                      107.02,
		"TestSupplyChainRunScanFollowsLoopVariables":                       24.55,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":               10.48,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":                 5.42,
		"TestVouchSyncFixture":                                             5.35,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":               1.54,
		"TestWindowsAppTestsAdditionIsExact":                               1.31,
		"TestWindowsVetAdditionIsExact":                                    2.83,
	},
}

// isolationWeightsSource names the runs whose isolation shard logs last
// regenerated isolationTestSeconds. Regenerate it with this planner's
// isolation-weights command, never by hand: save every isolation shard's job
// log of a green run (gh run view RUN --log --job JOB > DIR/sN.log) and pass
// the directory as --logs; the command refuses logs that miss any test.
// TestIsolationPlanStaysWithinBudget
// fails when new or slower tests push a shard past isolationShardBudgetSeconds.
const isolationWeightsSource = "trusted-merge-ci runs 50456090233 and 50461613690 on main (2026-12-19)"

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
	"TestACeremonyIsBoundToItsPurpose":                                        2.435,
	"TestAMachineNeverReauthenticates":                                        3.07,
	"TestAWSAuthenticatedAPIAndCLILifecycle":                                  20.355,
	"TestAWSEmulatorPolicyStripping":                                          0.0,
	"TestAWSPhysicalNamespaceCrossKindConcurrentReservations":                 2.365,
	"TestAWSPhysicalNamespaceCrossProjectAbsentRemote":                        1.62,
	"TestAWSRealConsentObservationGuards":                                     0.7,
	"TestAWSRealConvergenceAssertionVocabulary":                               0.0,
	"TestAWSRealConvergenceAttemptBudget":                                     1.99,
	"TestAWSRealConvergenceRetry":                                             3.015,
	"TestAWSRealConvergenceRetryRefusals":                                     0.0,
	"TestAWSRealConvergenceRetrySeparatesClocks":                              0.0,
	"TestAWSRealCreationIdentityVisibility":                                   1.265,
	"TestAWSRealDeletionObservationBounds":                                    0.6,
	"TestAWSRealDeletionVisibility":                                           3.28,
	"TestAWSRealDiagnosticsFromCreateFailure":                                 0.0,
	"TestAWSRealDiagnosticsRejectUnboundedDetails":                            0.0,
	"TestAWSRealDrainClock":                                                   4.795,
	"TestAWSRealFinishLossDrain":                                              2.2,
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
	"TestAWSRealLabeledVersionDelivery":                                       0.005,
	"TestAWSRealMarkerReplayReadRetry":                                        2.135,
	"TestAWSRealMetadataObservationBounds":                                    0.7,
	"TestAWSRealMetadataVisibility":                                           0.105,
	"TestAWSRealOracleReadGuards":                                             0.31,
	"TestAWSRealOracleValueVisibility":                                        0.4,
	"TestAWSRealPartialConflictConsentVisibility":                             5.35,
	"TestAWSRealPartialConflictFlow":                                          2.295,
	"TestAWSRealReplayCannotCreate":                                           0.0,
	"TestAWSRealReplayCustodyImport":                                          0.0,
	"TestAWSRealReplayReceiptGuards":                                          0.0,
	"TestAWSSandboxScriptAcceptsEmulatorEndpoints":                            0.075,
	"TestAWSSandboxScriptProvisionPrintsRecovery":                             0.025,
	"TestAWSSandboxScriptProvisionRefusesExistingAlias":                       0.025,
	"TestAWSSandboxScriptProvisionRefusesMaliciousKeyARN":                     0.145,
	"TestAWSSandboxScriptRefusals":                                            0.24,
	"TestAWSSandboxScriptTeardownRevokesFirstAndStaysInNamespace":             0.06,
	"TestAWSSandboxScriptTeardownSecretSweep":                                 0.03,
	"TestAWSSecretsManagerEmulatorAcceptance":                                 15.47,
	"TestAWSSecretsManagerEmulatorLifecycle":                                  3.33,
	"TestAWSSecretsManagerRealSmoke":                                          0.0,
	"TestAWSSecretsManagerReplayProcess":                                      0.0,
	"TestAWindowExpiringDuringACopyIsNotSpent":                                1.94,
	"TestAccessConcurrentApprovals":                                           1.94,
	"TestAccessEmergencyPolicyCannotBypassGrantorBound":                       2.0,
	"TestAccessEmergencyRejectsDurationOverflow":                              2.325,
	"TestAccessExpiryAcrossNodes":                                             2.265,
	"TestAccessLifecycle":                                                     3.045,
	"TestAccessOperationalCountsUseReadTransaction":                           1.425,
	"TestAccessQueueReusesAuthorityWithinOneRead":                             1.92,
	"TestAccessQueueSelfApprovalAffordance":                                   1.485,
	"TestAccessVoteRefusesSupersededPolicy":                                   4.88,
	"TestAccessWhoCanCLI":                                                     3.065,
	"TestAccessWireQueryTrace":                                                2.17,
	"TestAccessWireUniformity":                                                3.195,
	"TestAccountBackoffIsIndistinguishableFromUnknown":                        2.525,
	"TestAccountProfileSelfService":                                           3.355,
	"TestAccountSecurityCannotSelfAuthorize":                                  2.72,
	"TestAccountSecurityMutationsPreserveTheBrowserArtifact":                  2.65,
	"TestAccountThrottleSpansIdentifiers":                                     3.685,
	"TestAdapterAWSSecretsManagerLifecycle":                                   6.33,
	"TestAdapterAdditionFencesActualOriginAndCredentialChanges":               5.435,
	"TestAdapterAdoptionCommitRechecksTemporaryRevealBothEngines":             1.895,
	"TestAdapterAdoptionConflictCountBindsConsentAndOwningChain":              1.64,
	"TestAdapterAttemptDeadlineRetainsDurableCustodyAndRunsNextTenant":        1.94,
	"TestAdapterClaimedGenerationAbortPreservesChainAndLeaseOwner":            3.755,
	"TestAdapterConfigGeneratedFindingsLatestCompletedGeneration":             1.835,
	"TestAdapterCoreCredentialEraseRefusesForeignScope":                       2.51,
	"TestAdapterCoreGeneratedQueriesBindOwningChain":                          2.435,
	"TestAdapterCredentialChangesRetireWorkWithoutBlockingSyncOrPublish":      9.115,
	"TestAdapterDurableProgressRequiresExactAcknowledgedRevisionAndCustody":   2.14,
	"TestAdapterDurableRetryResumesAcknowledgedPrefixAndNewJobRedelivers":     1.645,
	"TestAdapterEncryptedWebhookProtocolTwoEndToEnd":                          3.955,
	"TestAdapterGeneratedQueriesBindOwningChain":                              1.875,
	"TestAdapterGeneratedSnapshotInsertBindsParentChain":                      2.535,
	"TestAdapterMoveGeneratedQueriesRejectForeignChain":                       2.01,
	"TestAdapterMultiTargetSync":                                              3.13,
	"TestAdapterOriginCustodyAWSAuthorityClasses":                             1.94,
	"TestAdapterOriginCustodyConcurrentAWSRegionalAliases":                    1.53,
	"TestAdapterOriginCustodyContinuesPastFirstCandidatePage":                 2.19,
	"TestAdapterOriginCustodyGuardsReserveAndPrepare":                         1.845,
	"TestAdapterOriginCustodyRechecksLeaseAfterBlockedMetadata":               3.085,
	"TestAdapterPausedTeardownStillScrubsAndErasesCredential":                 3.76,
	"TestAdapterPostgresAdditionRechecksAfterParentLockWait":                  1.225,
	"TestAdapterPostgresAdditionRechecksAuthorityAfterParentLockWait":         2.535,
	"TestAdapterPostgresAdoptionRechecksSessionAfterTargetLock":               1.025,
	"TestAdapterPostgresBlockedRetryHonorsParentShutdown":                     2.195,
	"TestAdapterPostgresPreparationDeadlineRollsBackThenQueuesRetry":          1.925,
	"TestAdapterPostgresReserveAndKeepRemoteRemovalShareTargetFirstFence":     1.45,
	"TestAdapterProductionAuthorityTimeoutRetriesButRevocationTerminates":     32.03,
	"TestAdapterProviderListWaitCannotResurrectKeepRemoteRemovedCustody":      2.025,
	"TestAdapterRateWaitPublishCannotConvergeNewSourceWithOldAcknowledgement": 2.54,
	"TestAdapterReauthTOTPMixedPolicy":                                        3.21,
	"TestAdapterReauthWebAuthnBindsFullEnvironmentSet":                        2.445,
	"TestAdapterReauthWindowExactBinding":                                     2.085,
	"TestAdapterRetireCredentialJobsBindsAdapterAndOwningChain":               2.53,
	"TestAdapterRuntimeDirectGeneratedQueriesBindOwningChain":                 2.46,
	"TestAdapterRuntimeGeneratedActivationScopeAndEnvironmentBridge":          1.54,
	"TestAdapterRuntimeGeneratedCredentialErasePreservesRetainedCustody":      3.085,
	"TestAdapterRuntimeGeneratedFinishJobMarksOnlyScopedMoveTargets":          2.39,
	"TestAdapterRuntimeGeneratedIndeterminateEffectsPreserveLiveCustody":      1.71,
	"TestAdapterRuntimeGeneratedJournalScopeAndLeaseRefusal":                  2.67,
	"TestAdapterSettlementMatchesStoredClaimIdentity":                         10.375,
	"TestAdapterStaleRefuseCannotDeleteNewGenerationReservation":              1.875,
	"TestAdapterTransientPreparationSQLFailureRollsBackAndRetries":            2.62,
	"TestAdapterUpdateTargetRoundTrip":                                        1.695,
	"TestAdapterVaultKVEndToEnd":                                              0.0,
	"TestAdapterWorkerLockCustodyTargetBindsLiveLeaseAndOwningChain":          1.685,
	"TestAllProjectsRules":                                                    2.21,
	"TestAllProjectsRulesBound":                                               5.615,
	"TestAllProjectsRulesBoundCountsNames":                                    3.33,
	"TestAllProjectsRulesBoundWire":                                           3.74,
	"TestAllProjectsRulesConcurrentLastProjectDeletes":                        1.81,
	"TestAllProjectsRulesCreateRacesLastProjectDelete":                        1.08,
	"TestAllProjectsRulesCreateRacesProjectCreate":                            1.92,
	"TestAllProjectsRulesFutureProjectsHoldNames":                             1.855,
	"TestAllProjectsRulesMoveWidening":                                        2.95,
	"TestAllProjectsRulesResolve":                                             2.03,
	"TestAllProjectsRulesWire":                                                3.185,
	"TestApprovalEdges":                                                       2.755,
	"TestApprovalExpiryBatches":                                               3.865,
	"TestApprovalExpiryRejectsExpiredAndReusedOwner":                          2.52,
	"TestApprovalExpirySchedulerTakeover":                                     2.6,
	"TestApprovalFenceSerializesTakeover":                                     2.77,
	"TestApprovalPolicyNames":                                                 2.005,
	"TestApprovalTargetMovementInvalidation":                                  1.655,
	"TestApprovalVoteRetryAcrossNodes":                                        2.22,
	"TestApprovalsLifecycle":                                                  2.97,
	"TestArtifactClassAdmissionWire":                                          3.89,
	"TestAttemptBucketChargeOrder":                                            2.315,
	"TestAttemptBucketsClearOnSuccessAndIgnoreUnknown":                        4.3,
	"TestAuditActorPreparedMutationDisablesReuse":                             0.735,
	"TestAuditActorReturningMutation":                                         2.125,
	"TestAuditActorSQLiteReturningBeforeScan":                                 0.96,
	"TestAuditActorTransactionOwnersAreIndependent":                           4.88,
	"TestAuditActorTransactionReuse":                                          5.31,
	"TestAuditCollectorProductRehearsal":                                      0.0,
	"TestAuditCore":                                                           48.785,
	"TestAuditExemptionsNameOnlyRegisteredEvents":                             0.0,
	"TestAuditExportDoesNotTruncateAboveThePageCap":                           0.66,
	"TestAuditExportReceiptWire":                                              2.92,
	"TestAuditExportSessionRevocationWire":                                    2.26,
	"TestAuditRefusalEmitterWaitsForStagingWriter":                            2.25,
	"TestAuditRetentionConcurrentExportFailsExplicitly":                       1.865,
	"TestAuditRetentionDrainsMultipleBatches":                                 2.985,
	"TestAuditRetentionExpiry":                                                1.705,
	"TestAuditRetentionPolicyFailurePreventsDeletion":                         1.83,
	"TestAuditRetentionReceiptFailureRollsBack":                               1.66,
	"TestAuditRetentionRejectsUnprovedDelete":                                 2.505,
	"TestAuditRetentionSnapshotWaitsForPruneReceiptCommit":                    1.645,
	"TestAuthenticationRefusalWireCompatibility":                              1.92,
	"TestAuthenticationRefusalWireUnconfirmedAccounting":                      3.525,
	"TestAuthorizeNeverReadsOrigins":                                          0.02,
	"TestAuthorizeReadsNarrowedGrants":                                        2.37,
	"TestAutomationPreviewLifecycle":                                          2.84,
	"TestBackupRestoreDrillHybridPostgres":                                    8.2,
	"TestBackupRestoreDrillHybridSQLite":                                      2.005,
	"TestBackupRestoreDrillPostgres":                                          12.73,
	"TestBackupRestoreDrillSQLite":                                            2.425,
	"TestBreakGlassGrant":                                                     2.0,
	"TestBreakGlassGrantHasNoNetworkRoute":                                    0.0,
	"TestBreakGlassHasNoNetworkRoute":                                         0.0,
	"TestBreakGlassResetFactors":                                              3.66,
	"TestBreakGlassRevokeAllSessions":                                         3.09,
	"TestBrowserFederationPreservesTheArtifact":                               3.38,
	"TestBrowserLoginMintsACSRFBoundSession":                                  1.965,
	"TestBulkWritesChargeTheDefaultBudgetBySize":                              1.88,
	"TestCLIAccessReauthHandoff":                                              2.065,
	"TestCLIAdapterReauthHandoff":                                             2.43,
	"TestCLIDisclosureHandoffPasskeyBinding":                                  2.3,
	"TestCLIDisclosureReauthHandoff":                                          2.45,
	"TestCLIHandoffPreservesProviderAssuranceWithLocalFactor":                 3.22,
	"TestCLIHandoffRechecksEnrolledFactor":                                    10.06,
	"TestCLILocalPasswordRequiresEnrolledFactor":                              2.96,
	"TestCLILocalPasswordWithPasskeyUsesBrowser":                              3.24,
	"TestCLILoginApprovalRevocation":                                          3.41,
	"TestCLILoginDevice":                                                      2.585,
	"TestCLILoginDeviceWireAdmission":                                         2.53,
	"TestCLILoginDoesNotDelegateCredentialEstablishment":                      7.88,
	"TestCLILoginExpiryAndConcurrentDevice":                                   2.45,
	"TestCLILoginFailureAudit":                                                3.045,
	"TestCLILoginFederated":                                                   1.715,
	"TestCLILoginLoopback":                                                    2.44,
	"TestCLILoginPasskey":                                                     2.485,
	"TestCLILoginRuntimeRecovery":                                             2.35,
	"TestCLILoginSAML":                                                        2.985,
	"TestCLILoginSuccessAudit":                                                5.875,
	"TestCLIMintReauthHandoff":                                                2.11,
	"TestCLIMintReauthHandoffTwoZeroWindowEnvironments":                       2.095,
	"TestCLISocialProviderAcceptance":                                         1.66,
	"TestCLISystemCARealAuthorizationConsumer":                                1.223,
	"TestCORSRequestsIssueNoAllowlistQueriesAfterSnapshot":                    0.715,
	"TestCacheDeclarationFindingsChecksExternalTestPackages":                  0.0,
	"TestCallbackAdmission":                                                   15.365,
	"TestCallerGrantRowsReadsWithheldPostureOnlyWhenNeeded":                   1.98,
	"TestCataloguePresenceListAndDefinitions":                                 2.41,
	"TestChromeIdentityOrg":                                                   1.94,
	"TestChromeIdentityProject":                                               1.97,
	"TestChromeIdentityWire":                                                  3.03,
	"TestClaim":                                                               6.615,
	"TestClaimOIDCAssurance":                                                  1.95,
	"TestComposeCLIDeliveryPostgres":                                          1.13,
	"TestComposeCLIDeliverySQLite":                                            0.99,
	"TestComposeCLIReconcile":                                                 0.715,
	"TestComposeCLIReconcilePostgres":                                         1.73,
	"TestComposeCLIRenderAndDoctor":                                           0.795,
	"TestComposeCLISyncApplyPendingRetry":                                     1.055,
	"TestComposeCLISyncBlastRadius":                                           1.025,
	"TestComposeCLISyncRematerializesWipedRuntime":                            1.0,
	"TestComposeOfflineRecoveryPostgres":                                      23.825,
	"TestComposeOfflineRecoverySQLite":                                        82.46,
	"TestConcurrentApprovalVotes":                                             1.625,
	"TestConcurrentCeremoniesSupersede":                                       3.01,
	"TestConfiguredCatalogueLimits":                                           1.715,
	"TestConfirmedRefusalServesAgainAfterUnconfirmedAccounting":               2.755,
	"TestContainmentAndPrivacyBothRequired":                                   2.925,
	"TestContainmentBetweenLoginReadAndWriteMintsNothing":                     3.595,
	"TestContainmentBetweenRecoveryReadAndWriteRefuses":                       3.36,
	"TestContainmentConsumesOutstandingAuthorities":                           3.045,
	"TestContainmentHidesEachAuthoritySource":                                 1.96,
	"TestContainmentHidesThePersonalOwnerFallback":                            2.505,
	"TestContainmentLookupsRefuseWithoutTheGenerationGate":                    2.71,
	"TestContainmentNetworkResetStillRefusesInstanceCapabilityHolder":         2.12,
	"TestContainmentNetworkResetSucceedsForOrgScopedCaller":                   2.675,
	"TestContainmentRacingResetMintsAnEstablishableAuthority":                 2.68,
	"TestContainmentRecoveryLookupServesResetAndEstablishmentOnly":            2.955,
	"TestContainmentRefusesEveryAuthorityAndReleaseNeverRevivesASession":      4.335,
	"TestContainmentReleaseNeverRevivesDelegationsOrSessions":                 2.515,
	"TestContainmentSurvivesRestore":                                          11.245,
	"TestContainmentSweepsAuthoritiesOfARestrictedPrincipal":                  2.57,
	"TestContractFormulasMatchTheOperationRegistry":                           0.0,
	"TestContractSecuredOperationsTakeAnArtifact":                             0.0,
	"TestCopyCommitsEachDestinationSeparately":                                1.875,
	"TestCopyFindingCapRefusesBeforeWriting":                                  1.97,
	"TestCopyRefusesADestinationProtectedAfterItWasChecked":                   2.02,
	"TestCopyRefusesAPartialKeyGroupBeforeWriting":                            1.68,
	"TestCopyRefusesForEveryDestinationBeforeWriting":                         1.67,
	"TestCopySourceTakesTheCeremony":                                          3.175,
	"TestCredentialEstablishCLIPolicyRefusal":                                 5.35,
	"TestCredentialEstablishIgnoresInertLocalProof":                           4.005,
	"TestCredentialEstablishInertPasswordCannotAuthorizeTOTP":                 4.395,
	"TestCredentialEstablishPasskeyAndPurposeWalls":                           4.005,
	"TestCredentialEstablishPasswordAndRecovery":                              4.285,
	"TestCredentialEstablishProviderRevocation":                               5.31,
	"TestCredentialEstablishStagedPasskeyExpires":                             3.685,
	"TestCredentialEstablishTOTPAndExpiry":                                    6.625,
	"TestCredentialEstablishTOTPIdentityAndPasskeyFloor":                      4.26,
	"TestCredentialEstablishTOTPSAMLLink":                                     3.42,
	"TestCredentialEstablishWrongIdentityAndLivePrecondition":                 5.35,
	"TestCredentialResetConcurrentDeveloperMint":                              2.07,
	"TestCredentialResetFootprintOrgA":                                        2.32,
	"TestCredentialResetFootprintOrgB":                                        3.04,
	"TestCredentialResetMFAMandatory":                                         2.44,
	"TestCredentialResetNetwork":                                              3.78,
	"TestCredentialResetTerminallyRevokesDeveloperCustody":                    6.42,
	"TestDEKCLICompletesRotation":                                             2.65,
	"TestDefinitions":                                                         2.77,
	"TestDefinitionsApplyAttributionKeepsKeySelectors":                        2.51,
	"TestDefinitionsApplyDeletingEveryEnvironmentWidens":                      1.95,
	"TestDefinitionsApplyEnvironmentChangesWidenTogether":                     1.565,
	"TestDefinitionsApplyEnvironmentDeleteAndRenameNarrows":                   2.435,
	"TestDefinitionsApplyEnvironmentDeleteLiveRows":                           2.575,
	"TestDefinitionsApplyEnvironmentDeleteWidening":                           1.56,
	"TestDefinitionsApplyEnvironmentNameWidening":                             1.53,
	"TestDefinitionsApplyGatesEachMachineOnce":                                1.57,
	"TestDefinitionsApplyIndependentWidenings":                                2.93,
	"TestDefinitionsApplyMoveIntoCreatedEnvironmentWidens":                    1.76,
	"TestDefinitionsApplyMoveIntoDeletedEnvironmentGainsNothing":              1.74,
	"TestDefinitionsApplySeveralMovesRefuseAsAPlan":                           1.78,
	"TestDefinitionsPlanAcceptsAStoredDirectionControl":                       2.525,
	"TestDefinitionsProjectDeletion":                                          2.455,
	"TestDeliveryAcknowledgedKeysAreRecorded":                                 1.96,
	"TestDeliveryAuthorizationMovementInvalidatesCursor":                      1.79,
	"TestDeliveryChangeTokenTracksTheManifest":                                0.685,
	"TestDeliveryConfigOnlyProjection":                                        2.465,
	"TestDeliveryCredentialExpiryIsFiniteOrAbsent":                            2.565,
	"TestDeliveryCursorFalsification":                                         1.73,
	"TestDeliveryCursorRoundTrip":                                             2.075,
	"TestDeliveryDeliversValuesUnderAuthority":                                2.66,
	"TestDeliveryPinnedCurrentBecomingHistoricalInvalidatesCursor":            2.665,
	"TestDeliveryPinnedNonCurrentRequiresRevealHistory":                       2.645,
	"TestDeliveryTargetLifecycle":                                             2.485,
	"TestDeliveryTargetListIsolation":                                         2.505,
	"TestDeliveryTargetQuotaNoticeAcrossEnvironments":                         2.7,
	"TestDeliveryTargetRefusals":                                              3.19,
	"TestDeliveryTargetUniformNotFound":                                       1.72,
	"TestDeliveryUnauthorizedIsIndistinguishable":                             2.725,
	"TestDemoFlow": 4.72,
	"TestDeveloperAccountRestrictionCannotBeReversedByRelease":                    2.5,
	"TestDeveloperConcurrentDisclosureAndRevocation":                              3.08,
	"TestDeveloperConcurrentMintCannotExceedInstanceCap":                          2.745,
	"TestDeveloperCredentialCurrentAuthorityAndExpiry":                            2.49,
	"TestDeveloperCredentialMintRefusalParity":                                    2.0,
	"TestDeveloperCredentialPasskeyMintAndClosedDelivery":                         2.34,
	"TestDeveloperDeliveryReadsTheAuthoritysOrgGrants":                            2.02,
	"TestDeveloperForeignScopeRefusalParity":                                      1.57,
	"TestDeveloperLifetimeCeilingReadRequiresOnlyEnvironmentRead":                 1.96,
	"TestDeveloperLogoutAndExplicitSessionRevocation":                             2.555,
	"TestDeveloperNarrowKeyRuleCannotConsentToFutureKeys":                         3.07,
	"TestDeveloperProtectionIsTerminalAndEnvironmentScoped":                       2.54,
	"TestDeveloperProviderRevocationSurvivesParentLogout":                         3.67,
	"TestDeveloperSCIMAccessLossIsTerminalAndOrgScoped":                           1.775,
	"TestDeveloperUnknownCredentialFloodBoundsDurableRefusals":                    2.79,
	"TestDeveloperWholeEnvironmentRulesAndTerminalAuthorityLoss":                  2.49,
	"TestDeveloperZeroWindowRequiresPasskeyAtOpeningAndMint":                      3.515,
	"TestDisabledRuleListsAndRevokes":                                             1.54,
	"TestDocumentRemoteOriginsRequireLiveDirectoryProof":                          2.74,
	"TestDynamicMintCheckedTTL":                                                   2.61,
	"TestDynamicRenewalAmbiguityAndOptIn":                                         1.55,
	"TestDynamicRenewalCeiling":                                                   2.055,
	"TestDynamicRenewalCheckedTTL":                                                2.025,
	"TestDynamicRenewalClaimFence":                                                2.62,
	"TestDynamicRenewalConcurrentCeilings":                                        1.96,
	"TestDynamicRenewalRealPostgresValidity":                                      2.2,
	"TestDynamicRenewalRetryAndAuthorization":                                     2.06,
	"TestDynamicRuntimeGeneratedFenceAndSubsecondDeadline":                        2.43,
	"TestDynamicTTLCorruptCeilingStillCleansUp":                                   6.945,
	"TestDynamicTTLCorruptQueuedRenewal":                                          2.435,
	"TestDynamicTTLCorruptUnknownRenewalWithoutCredential":                        2.055,
	"TestDynamicTTLLargestAndNormalLifetimes":                                     2.085,
	"TestDynamicTTLOmittedCorruptCeiling":                                         2.38,
	"TestElevationHonoursTheEnvironmentsOwnWindow":                                0.94,
	"TestEmailInvitations":                                                        2.725,
	"TestEmailLoginCanonicalThrottle":                                             3.525,
	"TestEnrolmentGateCredentialInventory":                                        6.08,
	"TestEnvironmentDeleteCertificates":                                           1.775,
	"TestEnvironmentDeleteLiveLease":                                              2.015,
	"TestEnvironmentDeleteOrphanConfigureFence":                                   2.01,
	"TestEnvironmentDeleteRefusalRollsBackCertificatePurge":                       1.55,
	"TestEnvironmentDeleteRefusalTruncates":                                       2.56,
	"TestEnvironmentDeleteReportsEveryBlockingKind":                               2.015,
	"TestEnvironmentDeleteWideningExceptRules":                                    2.12,
	"TestEnvironmentDeleteWideningShapes":                                         2.195,
	"TestEnvironmentDeletionReleasesOnlyScopedGrants":                             2.655,
	"TestEnvironmentNameWideningGatesMachines":                                    2.205,
	"TestEnvironmentNameWideningGatesMachinesOnOneDecision":                       2.695,
	"TestEnvironmentNameWideningGatesMixedDisclosureClasses":                      2.51,
	"TestEnvironmentNameWideningMachineGateNeedsSteppedUpInstanceAuthority":       1.93,
	"TestEnvironmentNameWideningMachinesWithoutSecretPlaintext":                   2.705,
	"TestEnvironmentNameWideningRefusesHistoricalPlaintextOnCreate":               1.79,
	"TestEnvironmentNamesWidenRules":                                              2.75,
	"TestEnvironmentParametersDeliveryAndHistory":                                 2.055,
	"TestEnvironmentRenameConfirmNeedsSteppedUpInstanceAuthority":                 1.74,
	"TestEnvironmentRenameConfirmsManageAccessGain":                               2.41,
	"TestEnvironmentRenameWideningKeepsKeySelectors":                              1.535,
	"TestEveryRouteIsConfinedByOpenAPIOrPinnedAsOperational":                      0.0,
	"TestExportAfterInterruptedExportPostgres":                                    24.33,
	"TestExportAfterInterruptedExportSQLite":                                      2.9,
	"TestExportAuditSeparatesPublicParametersFromSecretDisclosure":                1.625,
	"TestExternalAWSCallTypedErrorsAndPrivacy":                                    0.03,
	"TestFailedLoginWithDeadCookieKeepsDedicatedOwnershipAndNoProse":              1.83,
	"TestFederatedSignup":                                                         3.985,
	"TestFederatedSignupLandings":                                                 2.11,
	"TestFederatedSignupOneQueryPath":                                             1.66,
	"TestFederatedSignupRetryRefundsCharge":                                       2.9,
	"TestFederationAgainstEachIssuerType":                                         5.54,
	"TestFederationBindingImmutability":                                           1.99,
	"TestFederationBindingIsListedWithItsIdentity":                                1.635,
	"TestFederationCABundleCannotChangeMidFlight":                                 0.825,
	"TestFederationCABundleRoundTrip":                                             1.86,
	"TestFederationClaimTypeIsNotFolded":                                          0.71,
	"TestFederationDedicatedRefusalIsNotDuplicated":                               2.015,
	"TestFederationEditUndoneMidFlightIsRefused":                                  1.86,
	"TestFederationIssuerDeleteGuard":                                             2.805,
	"TestFederationIssuerGrammarRefusesNonIssuerURLs":                             0.765,
	"TestFederationIssuerPolicyCannotGoStale":                                     0.8,
	"TestFederationJWKSStalenessBound":                                            2.845,
	"TestFederationKeySourceChangeEndsCachedTrust":                                13.915,
	"TestFederationKeySourceRoundTrip":                                            1.995,
	"TestFederationOutageDoesNotSerializeIssuers":                                 0.84,
	"TestFederationPinsNestedKubernetesUID":                                       1.07,
	"TestFederationRefusesPlaintextJWKS":                                          0.795,
	"TestFederationRefusesPullRequestEvents":                                      1.725,
	"TestFederationRequiresImmutableIdentifiers":                                  1.235,
	"TestFederationRestorePredicate":                                              2.12,
	"TestFederationStaticJWKS":                                                    2.96,
	"TestFederationTokenAgeCannotExpireMidFlight":                                 2.195,
	"TestFederationTokenCaps":                                                     1.065,
	"TestFederationUnknownKIDRefreshIsRateLimited":                                1.43,
	"TestFileSyncCLIPostgres":                                                     6.375,
	"TestFileSyncCLISQLite":                                                       6.065,
	"TestFileTargetLifecycle":                                                     2.625,
	"TestFileTargetListKeepsSelectionsSeparate":                                   2.48,
	"TestFixturePythonEnrolledLoginAgainstCurrentServer":                          2.58,
	"TestForgedIdentifierCannotShareAnotherBucket":                                3.015,
	"TestForgejoRealLifecycle":                                                    0.0,
	"TestFormulaMatrix":                                                           6.135,
	"TestFrozenGeneratedClientAgainstCurrentServer":                               0.0,
	"TestFullRecoveryOrderOnLiveData":                                             2.09,
	"TestGeneratedIntegerWritesPreserveEngineRange":                               1.87,
	"TestGenerationRevocationRetiresApprovedWorkspaceProof":                       1.74,
	"TestGitLabActivationUsesExactConfiguredAndLedgerScope":                       5.105,
	"TestGitLabConfiguredMoveScopeConflicts":                                      3.08,
	"TestGitLabMovesRejectFlagChangesAndPreservePendingState":                     1.93,
	"TestGitLabOriginMoveScopesSurviveResume":                                     1.94,
	"TestGitLabPendingReservationUsesExactDestinationScope":                       4.085,
	"TestGitLabRealLifecycle":                                                     0.0,
	"TestGitLabScopeRepairMoveCanCancelThenExplicitlyResume":                      1.745,
	"TestGitLabTargetMovesScopeClaimsAndResume":                                   2.435,
	"TestGrantAuthority":                                                          2.01,
	"TestGrantDedup":                                                              1.735,
	"TestGrantLifecycleEvents":                                                    2.035,
	"TestGrantPerOrgCap":                                                          2.405,
	"TestGrantRevokeReleasesOneOrigin":                                            2.585,
	"TestGrantTargetFootprint":                                                    2.06,
	"TestGrantsInOrgMatchesTheFullRead":                                           1.58,
	"TestHeldBucketRefusalIsUniformAndDoesNotRenew":                               2.585,
	"TestHistoricalRecoveryAtAllProjectsSchemaReadsAsCurrent":                     2.44,
	"TestHistoricalRecoveryBeforeAllProjectsPostgres":                             1.77,
	"TestHistoricalRecoveryBeforeAllProjectsSQLite":                               0.61,
	"TestHistoricalRecoveryBeforeContainmentPostgres":                             2.085,
	"TestHistoricalRecoveryBeforeContainmentSQLite":                               0.55,
	"TestHistoryPageCostDoesNotGrowWithPageSize":                                  0.605,
	"TestHistoryPagingIsContiguous":                                               1.81,
	"TestHumanRequestAdmissionPrecedesProtectedWork":                              1.61,
	"TestIncidentAbsencePredicatesAuthorizeFirst":                                 1.795,
	"TestIncidentAccountContainBlocksAFootprintMovedToAnotherOrg":                 1.95,
	"TestIncidentAccountContainReadsOnlyItsOwnDelegations":                        2.015,
	"TestIncidentAccountContainRefusesAnotherAccount":                             2.64,
	"TestIncidentAccountContainRefusesForeignAndMissingPrincipalsAlike":           1.7,
	"TestIncidentAccountContainRunsUnderTheTransactionsContext":                   2.595,
	"TestIncidentAccountIncidentLeavesAnotherAuthoritysDelegation":                2.57,
	"TestIncidentAdapterScope":                                                    2.055,
	"TestIncidentAdapterWorkBlockedWithoutInspect":                                1.71,
	"TestIncidentAdapterWorkIsBounded":                                            2.36,
	"TestIncidentAttestOnlyWhatHikyoCannotObserve":                                1.8,
	"TestIncidentAttestRefusesARotationHaltEnumerationCut":                        1.63,
	"TestIncidentAuditTrail":                                                      1.545,
	"TestIncidentAuthorizationRefusals":                                           1.86,
	"TestIncidentBlockedForLimitedResponder":                                      1.53,
	"TestIncidentCLIExercise":                                                     2.11,
	"TestIncidentCapabilityLostAfterItsSourceRead":                                1.615,
	"TestIncidentCapabilityLostBeforeItsSourceRead":                               1.985,
	"TestIncidentCleanCloseNeedsEveryObservableItemConfirmed":                     2.015,
	"TestIncidentCleanCloseRefusedWhenOnlyABlockedItemIsOpen":                     2.175,
	"TestIncidentCloseHandsAHeldPrincipalToTheOtherOpenHolder":                    1.945,
	"TestIncidentCloseRefusesWhileItHoldsAContainedPrincipal":                     2.15,
	"TestIncidentCloseResiduals":                                                  2.69,
	"TestIncidentConcurrentReleasesSpendOneProofOnce":                             3.765,
	"TestIncidentContainAloneEndsTheAccountsSessionsAndDelegations":               2.055,
	"TestIncidentContainBlocksAnInstanceCapabilityAccount":                        1.53,
	"TestIncidentContainBlocksAnOrgResponderOnAMemberOfSeveralOrgs":               2.39,
	"TestIncidentContainRefusesAMemberOutsideTheIncidentOrg":                      1.93,
	"TestIncidentContainedAccountRefusesFederatedClaim":                           2.69,
	"TestIncidentContainedAccountRefusesRecoveryCodeEstablishment":                3.49,
	"TestIncidentContainedAuthorityRotationHaltsAtTheExecutorGate":                1.735,
	"TestIncidentDelegationListing":                                               1.95,
	"TestIncidentDeveloperRevokeEventLandsInItsOwnersTrail":                       2.525,
	"TestIncidentDeveloperRevokeReadsOnlyItsOwnRow":                               2.02,
	"TestIncidentDeveloperRevokeRecordsOneEventPerRow":                            2.13,
	"TestIncidentDeveloperRevokeRefusesAProjectDelegationWithoutManageIdentities": 1.715,
	"TestIncidentDeveloperRevokeRefusesAnotherPlacement":                          2.42,
	"TestIncidentDeveloperRevokeRunsUnderTheTransactionsContext":                  2.55,
	"TestIncidentEnumeratesAccountScope":                                          2.6,
	"TestIncidentEnumeratesFactorsAndRulesAsCensus":                               1.73,
	"TestIncidentEnumeratesOrgAndProjectScope":                                    2.105,
	"TestIncidentEnumerationIsBoundedByTheLookupBudget":                           2.495,
	"TestIncidentFailedScrubAndStoredOrphansStayOpenUntilAttested":                2.765,
	"TestIncidentHandoverDoesNotCarryEvidenceFromAnEarlierEpisode":                2.19,
	"TestIncidentHandoverNeedsAnEstablishmentWhileTheReceiverHolds":               2.62,
	"TestIncidentInstanceAccountIncidentListsAndHaltsRotations":                   4.32,
	"TestIncidentInvitationOwnerBlocksWhenTheOrgGrantIsLost":                      1.6,
	"TestIncidentInvitationOwnerBlocksWhenTheRevokeGrantIsLost":                   1.595,
	"TestIncidentInvitationRevokeNotFoundWhileItStillExists":                      1.955,
	"TestIncidentItemViewsMarkTheHeldContainment":                                 2.725,
	"TestIncidentLeaseAndTargetOwnersSettleAPlacementDeletedAfterThePreflight":    19.805,
	"TestIncidentLeaseAndTargetOwnersSettleAProjectDeletedBeforeThePreflight":     4.255,
	"TestIncidentLeaseOwnerBlocksWhenTheGrantIsLostAtEachStep":                    5.2,
	"TestIncidentLeaseOwnerBlocksWhenTheOrgGrantIsLostAtTheProbe":                 1.73,
	"TestIncidentLedgerRejectsOutsideTheClosedVocabulary":                         2.42,
	"TestIncidentListingsSkipDisabledRotationsAndExpiredDelegations":              2.685,
	"TestIncidentListsAdapterMovesAndScrubs":                                      2.61,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheOrgGrantIsLost":               1.96,
	"TestIncidentMachineCredentialOwnerBlocksWhenTheRevokeGrantIsLost":            2.66,
	"TestIncidentMachineCredentialOwnerConfirmsWhenTheProjectIsDeleted":           1.575,
	"TestIncidentMachineCredentialOwnerSettlesAProjectDeletedBeforeThePreflight":  3.18,
	"TestIncidentMachineCredentialReaderIsBoundToItsProject":                      2.005,
	"TestIncidentNonTerminalLeaseListing":                                         2.065,
	"TestIncidentOfADeletedOrgOpensUnderInstanceAuthorityOnly":                    2.625,
	"TestIncidentOpenAuthorityLostBeforeTheWrite":                                 1.75,
	"TestIncidentOpenIsIdempotent":                                                2.55,
	"TestIncidentOrgClosesWithARestrictedMembersItemsAsResiduals":                 1.83,
	"TestIncidentOrgContainBlocksARestrictedMemberBeyondTheResponder":             3.53,
	"TestIncidentOrgContainConfirmsARestrictedMemberWithoutItsRowLock":            1.695,
	"TestIncidentOrgContainRefusesAnAccountTheIncidentDoesNotSelect":              2.6,
	"TestIncidentOrgContainResumesOnAContainedMember":                             1.56,
	"TestIncidentOrgEnumerationChargesSixLookupsPerMember":                        2.605,
	"TestIncidentOrgHaltsAnAlreadyContainedMembersRotation":                       4.66,
	"TestIncidentOrgHaltsOnlyItsOwnRotationOfAMemberItCannotContain":              4.07,
	"TestIncidentOrgLeavesOtherOrgsContainedMembersRotations":                     1.875,
	"TestIncidentOrgListsAndHaltsSelectedMembersRotations":                        2.155,
	"TestIncidentOrgMemberExistsMatchesTheOrgListingInOneQuery":                   2.325,
	"TestIncidentOrgOpenSkipsAContainedMemberPrivacyRestricted":                   1.62,
	"TestIncidentOrgOpenSkipsAnAlreadyContainedMember":                            1.76,
	"TestIncidentOrgOwnersLeaveARestrictedMemberUntouched":                        3.95,
	"TestIncidentOrgOwnersRefuseAMemberTheIncidentDoesNotSelect":                  8.19,
	"TestIncidentOrgReopenAddsAContainedMembersMissingRotation":                   1.815,
	"TestIncidentOrgReopenAddsNoItemForAMemberItContained":                        2.175,
	"TestIncidentOrgResumeConfirmsARestrictedMembersHaltByAnEarlierIncident":      2.82,
	"TestIncidentOrgResumeConfirmsWorkDoneBeforeAPrivacyRestriction":              4.255,
	"TestIncidentOrgRotationHaltRefusesANonMemberAlreadyHalted":                   5.895,
	"TestIncidentOrgRotationHaltRefusesAnAuthorityTheIncidentDoesNotSelect":       2.64,
	"TestIncidentOrgSessionItemIsInvalid":                                         1.885,
	"TestIncidentOrgTruncationNamesEveryUnreachedMember":                          2.68,
	"TestIncidentOrgTruncationTailNamesOnlyWhatTheListingNames":                   7.905,
	"TestIncidentOrgTruncationTailSkipsAContainedMemberAlreadyListed":             1.72,
	"TestIncidentOrgWithAContainedMembersRotationCloses":                          4.19,
	"TestIncidentOrgsHaveTheirOwnSlot":                                            2.08,
	"TestIncidentOwnerAdapterTargetPause":                                         2.64,
	"TestIncidentOwnerEmailInvitation":                                            1.755,
	"TestIncidentOwnerHaltsRotationsAndReleaseNeverResumes":                       2.71,
	"TestIncidentOwnerLease":                                                      1.545,
	"TestIncidentOwnerLeaseConfirmsOnlyWhenGoneFromTheInstance":                   1.6,
	"TestIncidentOwnerMachineCredential":                                          2.125,
	"TestIncidentOwnerRefusesAnItemOutsideTheIncidentOrg":                         2.735,
	"TestIncidentOwnerRefusesLastManager":                                         1.555,
	"TestIncidentOwnerRefusesSelfContainment":                                     1.915,
	"TestIncidentOwnerSCIMCredential":                                             2.7,
	"TestIncidentOwnerTargetConfirmsOnlyWhenGoneFromTheInstance":                  2.67,
	"TestIncidentOwnersConfirmAnAbsentObjectAtAGoneScope":                         1.71,
	"TestIncidentOwnersContainAccountEndToEnd":                                    1.995,
	"TestIncidentOwnersKeepAnObjectOfAnotherOrgLive":                              1.625,
	"TestIncidentOwnersRefuseAnIncidentClosedUnderThem":                           2.035,
	"TestIncidentOwnersRevokeConfirmsAmongManyLiveDelegations":                    2.99,
	"TestIncidentProjectScopeListsNoRotation":                                     1.58,
	"TestIncidentReadsOnlyTheRowsItAsksAbout":                                     1.84,
	"TestIncidentRefusedCloseDoesNotHandOver":                                     2.605,
	"TestIncidentRefusedCloseRollsBackAPartialHandover":                           2.755,
	"TestIncidentRefusedReleaseRelistsOnlyWhileTheIncidentHoldsTheTarget":         4.795,
	"TestIncidentReleaseAcceptsARealResetEstablishment":                           2.395,
	"TestIncidentReleaseCountsOnlyAnEstablishmentAfterContainment":                2.3,
	"TestIncidentReleaseCutDoesNotCoverAnIdentityLinkedAfterIt":                   2.6,
	"TestIncidentReleaseCutDoesNotStandInForAListedIdentity":                      2.545,
	"TestIncidentReleaseDoesNotNameAnUnreadableOtherIncident":                     1.755,
	"TestIncidentReleaseEvidenceDoesNotSurviveARecontainment":                     2.155,
	"TestIncidentReleaseIgnoresAClockAheadEstablishmentBeforeContainment":         2.21,
	"TestIncidentReleaseIgnoresAnOtherIncidentWhoseContainItemIsNotDone":          2.155,
	"TestIncidentReleaseKeepsContainmentsOrgBound":                                2.045,
	"TestIncidentReleaseNamesAnInstanceScopeHolderOnlyToAnInstanceCaller":         1.655,
	"TestIncidentReleaseNamesTheOtherHolderOnlyToACallerWhoCanReadIt":             3.395,
	"TestIncidentReleaseNeedsAFreshProof":                                         3.315,
	"TestIncidentReleaseNeedsEstablishmentForAPasswordAccount":                    2.905,
	"TestIncidentReleaseOnAClosedIncidentSaysSo":                                  2.07,
	"TestIncidentReleaseOrgIncidentWaitsForIdentityAttestation":                   1.98,
	"TestIncidentReleaseOverHTTPWithAValidProof":                                  3.67,
	"TestIncidentReleaseRefusesANonContainingIncident":                            2.055,
	"TestIncidentReleaseRefusesARealClockAheadEstablishmentBeforeContainment":     2.095,
	"TestIncidentReleaseRefusesAResponderWithNoProofCredentialOverHTTP":           2.065,
	"TestIncidentReleaseRefusesAnAccountWithNothingToReplace":                     1.76,
	"TestIncidentReleaseRefusesAnInstanceCapabilityTarget":                        2.64,
	"TestIncidentReleaseRefusesWhileTheContainmentItemIsOpen":                     1.595,
	"TestIncidentReleaseRequiresEstablishmentOrAttestation":                       2.61,
	"TestIncidentReleaseTruncationIsKeyedPerMember":                               1.715,
	"TestIncidentReleaseUnattestedCutHoldsEvenWhenEveryIdentityIsAttested":        2.1,
	"TestIncidentReleaseWaitsForAnotherOpenIncidentHoldingThePrincipal":           1.61,
	"TestIncidentReopenAfterFootprintGrowth":                                      2.495,
	"TestIncidentReopenAfterFootprintShrink":                                      2.5,
	"TestIncidentResumeAfterCrashBetweenOwnerCommitAndLedgerUpdate":               1.58,
	"TestIncidentResumeAfterProcessCrash":                                         2.53,
	"TestIncidentResumeNeedsAFreshProof":                                          2.05,
	"TestIncidentResumeOverHTTPWithAValidProof":                                   3.19,
	"TestIncidentResumeReadsEveryPageOfOpenItems":                                 3.84,
	"TestIncidentResumeRefusesAChangedOpenSetWithoutSpendingTheProof":             3.325,
	"TestIncidentResumeRefusesAResponderWithNoProofCredential":                    1.92,
	"TestIncidentResumeRefusesAnEmptyDigestBeforeSpendingAnything":                3.11,
	"TestIncidentResumeRunsOnlyOpenItemsAndOnlyConfirmedIsDone":                   2.19,
	"TestIncidentResumeRunsOnlyTheCheckedSnapshot":                                2.635,
	"TestIncidentRotationHaltBlocksARotationInTheSelfConfigOrg":                   2.645,
	"TestIncidentRotationHaltConfirmsADeletedRotation":                            2.0,
	"TestIncidentRotationHaltConfirmsARotationWhoseEnvironmentIsGone":             2.545,
	"TestIncidentRotationHaltConfirmsARotationWhoseOrgIsGone":                     2.685,
	"TestIncidentRotationHaltConfirmsOnlyWhenGoneFromTheInstance":                 1.58,
	"TestIncidentRotationHaltNegativeControls":                                    2.735,
	"TestIncidentRotationHaltNeverRewritesAHalt":                                  1.77,
	"TestIncidentRotationHaltRefusesAProjectOrAdapterIncident":                    2.75,
	"TestIncidentRotationHaltRunsUnderTheTransactionsContext":                     1.755,
	"TestIncidentRotationListingIsBoundedByTheLookupBudget":                       29.715,
	"TestIncidentRotationViewGoneAndUnreadable":                                   2.725,
	"TestIncidentSCIMCredentialReaderIsBoundToItsOrg":                             1.495,
	"TestIncidentSCIMOwnerBlocksWhenTheOrgGrantIsLost":                            5.29,
	"TestIncidentSCIMOwnerBlocksWhenTheRevokeGrantIsLost":                         1.945,
	"TestIncidentSCIMOwnerWritesOnlyTheRevocationEvent":                           2.0,
	"TestIncidentSessionOwnerConfirmsOnlyWhenTheReReadDropsTheSession":            2.545,
	"TestIncidentSessionOwnerEndsTheSessionsDelegationsAndRecordsItsEvent":        1.665,
	"TestIncidentSessionOwnerLeavesAnotherPrincipalsSessionLive":                  2.395,
	"TestIncidentSessionOwnerRecordsTheWorkspaceRevocationEvent":                  1.555,
	"TestIncidentSessionRevokeAppliesTheAccountsCurrentFootprint":                 10.17,
	"TestIncidentSessionRevokeRunsUnderTheTransactionsContext":                    2.05,
	"TestIncidentStaleContainItemDoesNotContainAReleasedAccount":                  1.55,
	"TestIncidentTargetCannotAttestItsOwnIncident":                                2.05,
	"TestIncidentTargetOwnerDoesNotConfirmATargetThePauseCannotReach":             1.61,
	"TestIncidentTenantOwnersRefuseAnItemOfAnotherOrg":                            2.62,
	"TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone":                          2.705,
	"TestIncidentTenantOwnersSettleAnOrgDeletedBeforeTheReRead":                   15.615,
	"TestIncidentUnconfirmedOwnerNeverWritesDone":                                 1.585,
	"TestIncidentWireLifecycle":                                                   2.505,
	"TestIncidentWireRefusalsAreUniformAcrossTenants":                             2.465,
	"TestIncidentWireRefusedReopenedAndResidualShapes":                            2.55,
	"TestIncidentWireRefusesOtherArtifactsAndWeakSessions":                        2.19,
	"TestInstallProfileOfANewDatabase":                                            1.485,
	"TestInstanceAuditWire":                                                       3.17,
	"TestInstanceConnectionCredentialEndToEnd":                                    3.595,
	"TestInstanceConnectionCredentialReachesOnlyDirectoryServe":                   0.0,
	"TestInstanceConnectionRevocationBitesImmediately":                            0.63,
	"TestInstanceStepUpClonedPasskeyEndsSteppedUpSession":                         2.48,
	"TestInstanceStepUpFederatedSession":                                          4.125,
	"TestInstanceStepUpNewInstall":                                                2.21,
	"TestInstanceStepUpProtectedProfileUseIsRecorded":                             1.785,
	"TestInstanceStepUpRefusedUseIsNotRecorded":                                   1.93,
	"TestInstanceStepUpRefusesFederatedFactorCreation":                            1.69,
	"TestInstanceStepUpRefusesPublicChannelOverHTTP":                              2.065,
	"TestInstanceStepUpTOTPDerivedSessions":                                       2.545,
	"TestInstanceStepUpWindowAndDerivedSessions":                                  3.1,
	"TestInvalidReauthWindowBinding":                                              2.72,
	"TestInvariant01ClassificationTotality":                                       0.0,
	"TestInvariant02ProbeFixtureAxes":                                             0.0,
	"TestInvariant06OperationRegistryCompleteness":                                0.0,
	"TestInvariant06aFormulaPinning":                                              0.0,
	"TestInvariant11SelfConfigGenericMintingDenied":                               0.0,
	"TestInvariant11SystemProofEnumeration":                                       0.0,
	"TestInvariant12CacheDiscipline":                                              0.725,
	"TestInvariant13AllowlistPinning":                                             0.02,
	"TestInvariantAuditCompleteness":                                              0.04,
	"TestInvariantAuditFKException":                                               0.03,
	"TestInvariantAuditNoAggregates":                                              1.645,
	"TestInvariantAuditRegistryClosure":                                           0.0,
	"TestInviteRefusesDirectionControlInNames":                                    1.495,
	"TestIsolation": 3.965,
	"TestLegacyOriginPublicRetirementPostgres":                               1.595,
	"TestLegacyOriginPublicRetirementSQLite":                                 0.555,
	"TestListMineNeedsNoSecondFactor":                                        3.03,
	"TestListMineProjectsOnlyTheCallersOwnOrgs":                              1.955,
	"TestLocalSignup":                                                        3.03,
	"TestLocalSignupAccountRecoversByEmail":                                  2.19,
	"TestLocalSignupClosedAndFencedRequestsUncharged":                        2.695,
	"TestLocalSignupExpiredRowReplacementAndReaper":                          1.94,
	"TestLocalSignupFailedMailChargesBudget":                                 2.255,
	"TestLocalSignupFreshOrg":                                                3.0,
	"TestLocalSignupFreshOrgCap":                                             2.125,
	"TestLocalSignupInterruptedMailOutcome":                                  1.7,
	"TestLocalSignupRecoversOrphanMailIntent":                                2.455,
	"TestLocalSignupReissueRefusesDeletedPendingRow":                         1.94,
	"TestLocalSignupReleasesAdmissionBeforeSlowSMTP":                         1.97,
	"TestLocalSignupTokenRefusalsAndPolicyDelete":                            1.7,
	"TestLockoutCensus":                                                      1.89,
	"TestLockoutInvariant":                                                   1.485,
	"TestLoginChallengeFinishSerializesGenerationRevocation":                 3.495,
	"TestLoginDoesNotHoldTheWriteLockWhileDeriving":                          1.09,
	"TestLowerEffectiveWindowStranding":                                      1.645,
	"TestMCPCodexNative":                                                     0.0,
	"TestMCPCodexNativeReadOnly":                                             0.0,
	"TestMCPDefinitionsListKeysWithJSONSchema":                               4.39,
	"TestMCPDefinitionsPageMatchesList":                                      1.96,
	"TestMCPDeploymentFixture":                                               0.0,
	"TestMCPEnvironmentPageMatchesList":                                      1.54,
	"TestMCPFixtureRefusesNonScratchDatastores":                              0.0,
	"TestMCPInspectPageMatchesList":                                          2.755,
	"TestMCPPendingPageMatchesList":                                          1.61,
	"TestMCPPendingSecretDraftCarriesNoMaterial":                             2.105,
	"TestMCPRevisionsPageMatchesList":                                        2.04,
	"TestMCPToolsEndToEndCanaryAndDenial":                                    4.535,
	"TestMCPWriteSurfaceEndToEnd":                                            4.665,
	"TestMFAMandatorySetMatchesTheADR":                                       0.0,
	"TestMLDSA65OverHTTP":                                                    3.59,
	"TestMLDSA65ServiceLine":                                                 1.68,
	"TestMachineAccessRules":                                                 2.965,
	"TestMachineAllowlist":                                                   1.96,
	"TestMachineAuthIsUniform":                                               1.575,
	"TestMachineCredentialCap":                                               1.795,
	"TestMachineCredentialEpoch":                                             2.36,
	"TestMachineFormulaSatisfiabilityIncludesConditionalReveal":              0.0,
	"TestMachineGrantWidening":                                               1.735,
	"TestMachineIdentityIsolation":                                           2.02,
	"TestMachineIdentityLifecycle":                                           2.06,
	"TestMachineLifetimeControls":                                            2.58,
	"TestMachineRevealGrantRacingEnvironmentRenameFailsClosed":               6.01,
	"TestMachineRevealOptIn":                                                 2.895,
	"TestMachineRuleCreateRacingEnvironmentRenameFailsClosed":                5.175,
	"TestMachineScopeBounds":                                                 1.725,
	"TestMachineSubtreeConfinement":                                          2.425,
	"TestManagedMigrationAuditLifecycle":                                     2.545,
	"TestManualIncidentContainment":                                          2.9,
	"TestManualIncidentContainmentAllowedIdPCannotRemintAuthority":           3.725,
	"TestManualIncidentContainmentCLI":                                       2.73,
	"TestManualIncidentDynamicCleanupResumes":                                2.07,
	"TestMatrixCoversEveryProofMintingOperation":                             0.0,
	"TestMatrixPlannerRejectsUnfixtured":                                     0.0,
	"TestMaxKnownCredentialEpochCoversEveryEpochColumn":                      0.72,
	"TestMemberAccessRuleAtomicReplacement":                                  2.275,
	"TestMemberAccessRuleAtomicSelfChange":                                   1.65,
	"TestMemberAccessRules":                                                  2.95,
	"TestMemberAccessRulesNavigationPreservesLegacyReadUnion":                2.725,
	"TestMemberAccessRulesPerKeyPublishAndHistory":                           2.68,
	"TestMemberAccessRulesPublishChecksGroupClosure":                         2.645,
	"TestMemberAccessRulesPublishHidesUnmanagedGroupDrafts":                  2.045,
	"TestMemberAccessRulesRestorePreviewHidesUnmanagedGroupDrafts":           2.41,
	"TestMemberInvite":                                                       3.12,
	"TestMembershipListing":                                                  1.72,
	"TestMintDisclosureGate":                                                 1.8,
	"TestNarrowedGrantReadKeepsEveryGate":                                    0.015,
	"TestNarrowedGrantRowReadsMatchTheFullRead":                              1.775,
	"TestNetworkPolicySyntheticProviderCleanup":                              0.0,
	"TestNoBulkAcceptInTheAPISurface":                                        0.0,
	"TestNulUsernameLookupPerEngine":                                         1.95,
	"TestOAuth2ClaimAllowlistRefused":                                        1.705,
	"TestOAuth2EpochFence":                                                   1.535,
	"TestOAuth2Identity":                                                     2.285,
	"TestOAuth2ProviderAdministration":                                       2.62,
	"TestOAuth2ProviderWriteVersion":                                         2.36,
	"TestOIDCBinding":                                                        2.64,
	"TestOIDCBrowserOverloadMetadata":                                        2.64,
	"TestOIDCByteExactSubject":                                               4.255,
	"TestOIDCDisclosureAndCLIHandoff":                                        3.6,
	"TestOIDCIATRejected":                                                    2.94,
	"TestOIDCIssuerImmutable":                                                2.19,
	"TestOIDCLifecycleBanDeveloperCredentials":                               2.725,
	"TestOIDCLifecycleHTTP":                                                  2.53,
	"TestOIDCLifecycleKeepsPasskeyAccountQuiet":                              2.705,
	"TestOIDCLifecycleLastCredential":                                        3.655,
	"TestOIDCLifecycleProviderMatchRevokes":                                  2.885,
	"TestOIDCLifecycleResolution":                                            2.195,
	"TestOIDCLifecycleRotationDoesNotSweep":                                  2.975,
	"TestOIDCLifecycleSecretSealing":                                         2.515,
	"TestOIDCLifecycleSecretSurvivesDEKRotation":                             2.62,
	"TestOIDCLifecycleSweepBoundaries":                                       3.825,
	"TestOIDCLifecycleSweepScope":                                            2.91,
	"TestOIDCLifecycleSystemActor":                                           2.875,
	"TestOIDCLifecycleUniform":                                               3.545,
	"TestOIDCLoginProviderDeleteRace":                                        2.895,
	"TestOIDCLoginProviderRace":                                              3.66,
	"TestOIDCMixup":                                                          2.38,
	"TestOIDCProviderChangeSweeps":                                           2.955,
	"TestOIDCProviderDeleteCascade":                                          2.81,
	"TestOIDCProviderIssuerDepartures":                                       3.165,
	"TestOIDCReauthDowngrade":                                                2.795,
	"TestOIDCReauthEpochInert":                                               2.115,
	"TestOIDCReauthPossession":                                               3.43,
	"TestOIDCReauthProviderRace":                                             3.555,
	"TestOIDCReauthProviderRebind":                                           3.495,
	"TestOIDCReauthRefusals":                                                 2.63,
	"TestOIDCReauthZeroWindow":                                               2.325,
	"TestOIDCUnknownIdentityNeverCreatesAccount":                             2.455,
	"TestOfflineReceiptReplicaRotation":                                      1.595,
	"TestOfflineRecordReconciliation":                                        1.63,
	"TestOnlyEnvironmentSeeDoesNotNavigateUnselectedProject":                 2.775,
	"TestOpsDiagnosticsAuthorityAndEscrowEpoch":                              2.65,
	"TestOpsDiagnosticsPinTierBoundaries":                                    1.615,
	"TestOpsDiagnosticsReencryptCompletion":                                  2.63,
	"TestOpsVolumeDiagnosticsBoundaries":                                     2.55,
	"TestOpsVolumeMeasurementRunsOnlyAfterAuditCommit":                       1.69,
	"TestOrgRenameFormula":                                                   2.46,
	"TestOrgRenameRequiresScopedManageMembers":                               2.495,
	"TestOriginAddKeepsSessionAlive":                                         3.105,
	"TestPKICLIPostgres":                                                     19.74,
	"TestPKICLISQLite":                                                       26.085,
	"TestPKICRLSigningRetainsRestoreMaintenanceExclusion":                    2.34,
	"TestPKICertificateSANRecoveryPreservesCustodyAndFailSafeRevocation":     1.79,
	"TestPKICurrentDeletionFailsClosedWithoutCertificateStorage":             1.87,
	"TestPKIGeneratedQueryScopeAndBindingMembership":                         2.45,
	"TestPKIGeneratedRuntimeMicrosecondDeadlineAndStateCAS":                  1.705,
	"TestPKILifecycle":                                                       2.12,
	"TestPKIMLDSALifecycle":                                                  3.32,
	"TestPKIParentDeletionRetainsCertificateHistory":                         2.695,
	"TestPKIPurgeQueryKeepsLiveCertificates":                                 2.465,
	"TestPKIRenewalPreservesSecondPrecisionBounds":                           1.9,
	"TestPKIRestoreHoldBlocksFreshCRLSigning":                                1.61,
	"TestPKIRetirementRetainsRevocationCoverage":                             2.065,
	"TestPKIRevokedIntermediatePublishedInParentCRL":                         2.13,
	"TestPKIStoredDEKVersionRefusesCorruption":                               1.495,
	"TestPackageScopeNamesSkipsNestedTreesButSweepsIgnoredFiles":             0.0,
	"TestParameterContractPublicationBound":                                  1.63,
	"TestParameterCopyAndCloneUseLiveSource":                                 14.2,
	"TestParameterDeclarationWirePreservesAuthority":                         3.405,
	"TestParameterDraftReportsDeferredValidation":                            1.525,
	"TestParameterOptInPreservesExistingLiterals":                            2.155,
	"TestParameterRenderLimitIgnoresUnrevealedSecretBytes":                   2.795,
	"TestParameterizedExportConsentDoesNotDuplicateConfigDisclosure":         2.04,
	"TestParametersValidateResolvedSchemaAtomically":                         2.02,
	"TestPasswordConfigurationRejectsLockout":                                2.94,
	"TestPasswordReauthEvidenceRejectsReplacedCredential":                    2.35,
	"TestPasswordReplacementRetiresPendingLoginProof":                        2.995,
	"TestPasswordThenAuthenticator":                                          2.03,
	"TestPendingPerProjectCap":                                               2.005,
	"TestPerKeyApprovalGroupDriftDoesNotDiscloseSiblingDraft":                2.855,
	"TestPerKeyApprovalPublish":                                              2.025,
	"TestPerKeyDefinitionAffordances":                                        2.135,
	"TestPerKeyDefinitionMutations":                                          2.295,
	"TestPersonalAccountClonedPasskeyPurges":                                 2.88,
	"TestPersonalAccountFactorHolderKeepsValuesAfterReset":                   2.735,
	"TestPersonalAccountFederatedQualification":                              4.42,
	"TestPersonalAccountFederatedUnlinkNeedsProof":                           3.39,
	"TestPersonalAccountFederatedWindowBoundToOpener":                        4.04,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtConsumption":      3.205,
	"TestPersonalAccountNetworkResetRefusesLinkedIdentityAtMint":             2.63,
	"TestPersonalAccountPasswordOnFederatedAccountPurges":                    4.06,
	"TestPersonalAccountPlantedRecoveryCodeNeverReads":                       3.355,
	"TestPersonalAccountPrivacyEraseDeletesValuesAndNotices":                 2.355,
	"TestPersonalAccountSetPasswordOnFactorlessAccountPurges":                3.49,
	"TestPersonalAccountTOTPRemovalPurges":                                   3.105,
	"TestPersonalAccountUnlinkPurgesUnqualified":                             3.82,
	"TestPersonalOffboardingReport":                                          3.775,
	"TestPersonalOffboardingReportCLIPostgres":                               1.63,
	"TestPersonalOffboardingReportCLISQLite":                                 0.935,
	"TestPersonalOwnerListAndDeleteWhateverTheirGrants":                      3.99,
	"TestPersonalRequiredInDefinitionsRoundTripAndEnvironmentDelete":         2.905,
	"TestPersonalRequiredInDeliversMissing":                                  2.75,
	"TestPersonalRequiredInRulesAndAuthority":                                1.53,
	"TestPersonalValueApplyEnvironmentDeleteAuditsPerOwner":                  3.645,
	"TestPersonalValueApplyKeyDeleteAndRenameCascade":                        2.935,
	"TestPersonalValueCLIAgainstARealServerPostgres":                         2.495,
	"TestPersonalValueCLIAgainstARealServerSQLite":                           1.35,
	"TestPersonalValueCiphertextReadersAreConfined":                          0.25,
	"TestPersonalValueCountsMarksAndEligible":                                2.445,
	"TestPersonalValueExcludedFromSharedSurfaces":                            3.01,
	"TestPersonalValueFactorLossDeletesAndLeavesNotice":                      2.765,
	"TestPersonalValueForbiddenCascade":                                      3.97,
	"TestPersonalValueGateRefusesFederatedWindowAndProtectedEnvironment":     3.275,
	"TestPersonalValueKeyRenameAndDeleteCascade":                             3.02,
	"TestPersonalValueMovedToAnotherOwnerDoesNotOpen":                        3.71,
	"TestPersonalValueNoGrantPresetOrRuleReadsAnother":                       3.095,
	"TestPersonalValueOverlayAndAdministratorBlindness":                      3.805,
	"TestPersonalValueProjectCap":                                            2.715,
	"TestPersonalValueRecoveryCodeConsumptionPurges":                         3.91,
	"TestPersonalValueReencryptAfterDEKRotation":                             3.635,
	"TestPersonalValueRenderCapCountsOnlyPersonalValues":                     3.605,
	"TestPersonalValueRestorePurges":                                         12.27,
	"TestPersonalValueRetentionPausedWhileContained":                         3.15,
	"TestPersonalValueRetentionSweep":                                        3.65,
	"TestPersonalValueSameNameRenameKeepsAndEnvironmentDeleteAudits":         3.645,
	"TestPersonalValueStaysOutOfExport":                                      2.865,
	"TestPersonalValueWarningsNeverRefuseAndPublishIgnoresThem":              3.195,
	"TestPersonalValueWithheldWithoutConsentConfigOnlyOrQualification":       2.845,
	"TestPinReleaseConcurrentGC":                                             2.075,
	"TestPinReleaseRetentionConsequence":                                     2.665,
	"TestPolicyMemberFootprint":                                              4.29,
	"TestPostgresAuditExportCommitOrder":                                     1.285,
	"TestPostgresAuditExportCutoffRegistration":                              1.21,
	"TestPostgresDurabilityBootRefusal":                                      0.86,
	"TestPostgresInstanceAuditExportCommitOrder":                             1.625,
	"TestPreauthenticationCheapRejectsAndBrowserMutation":                    4.62,
	"TestPreauthenticationDeadArtifacts":                                     1.995,
	"TestPreauthenticationDeadSiblingArtifacts":                              2.115,
	"TestPreauthenticationDedicatedTransports":                               1.855,
	"TestPreauthenticationFederationKeepsItsDedicatedAdmission":              2.81,
	"TestPreauthenticationLegitimateTrafficIsChargedOnce":                    2.64,
	"TestPreauthenticationRealBearerResolution":                              2.66,
	"TestPreauthenticationRefusalsAreBoundedAndSecretFree":                   1.77,
	"TestPreauthenticationSharedNodesAndFailure":                             1.835,
	"TestPreauthenticationTrustedProxyAndDocument":                           1.975,
	"TestPrivacyConcurrentLastManagers":                                      2.265,
	"TestPrivacyExportDiscardsRetriedIdentitySnapshot":                       2.475,
	"TestPrivacyLocalAuthorityCallSites":                                     0.45,
	"TestPrivacyManagerDeletedBetweenReadAndLock":                            1.57,
	"TestPrivacyManagerRestrictedBetweenReadAndLock":                         1.0,
	"TestPrivacySubjectLifecycle":                                            2.735,
	"TestProbeKeyringRegistrationEvictsOnCleanup":                            0.0,
	"TestProbeKeyringRegistrationRejectsIncompleteState":                     0.0,
	"TestProfileChecksOnlyTheNamesAnEditChanges":                             2.955,
	"TestProjectCapacityAdmission":                                           1.75,
	"TestProjectCapacityConcurrentUpdates":                                   1.875,
	"TestProjectCapacityDefinitionsRecheck":                                  1.915,
	"TestProjectCapacityPolicy":                                              1.5,
	"TestProjectCheckBindsRulesFromOneEnvironmentRead":                       2.42,
	"TestProjectCryptoPreflightDoesNotMintPhantomKeys":                       1.855,
	"TestProjectDeleteDynamicProviders":                                      2.49,
	"TestProjectListingDoesNotReadSiblings":                                  1.655,
	"TestProjectRevisionsAggregatesLatestPerEnvironment":                     1.985,
	"TestProjectStorageHealthGroupsPayloadBytes":                             2.055,
	"TestProjectStorageHighWater":                                            2.035,
	"TestProtectedApprovalBypass":                                            3.185,
	"TestProtectedDeclareRequiresExactKeyCeremony":                           2.435,
	"TestProtectedDestinationRefusesAConfirmationFlag":                       2.735,
	"TestProtectedEnvironment":                                               2.385,
	"TestProtectedEnvironmentCapsTheWindowAtZero":                            3.35,
	"TestProtectedImportRequiresExactWrittenKeyCeremony":                     3.425,
	"TestPruningKeepsDisabledRules":                                          1.735,
	"TestReauthConsumeInvalidationFailsClosed":                               3.115,
	"TestReauthConsumeSingleDecision":                                        2.92,
	"TestReauthConsumeSlidingHardCap":                                        3.18,
	"TestReauthGatedOperationsRefuseWithoutProof":                            3.515,
	"TestReauthSlideUsesEffectiveWindow":                                     2.0,
	"TestReauthTOTPRefusesSupersededEpochSeed":                               2.92,
	"TestReauthTOTPZeroWindow":                                               2.32,
	"TestReauthWebAuthnOpenClampsHardCap":                                    2.34,
	"TestRecordedPrincipalHoldsResolvesKey":                                  2.625,
	"TestRecoveryAcceptsEmailIdentifier":                                     2.575,
	"TestRecoveryCodeRegenerationTOTPReplay":                                 1.975,
	"TestRecoveryCompleteFlow":                                               3.615,
	"TestRecoveryEmailCanonicalThrottle":                                     2.37,
	"TestRecoveryLastCodePasswordless":                                       3.35,
	"TestReencryptGeneratedIntegerInputsRefuseNarrowing":                     2.03,
	"TestReencryptInstanceMovesCredentials":                                  2.405,
	"TestReencryptInstanceRejectsMalformedRemoteHeader":                      2.965,
	"TestReencryptInstanceRetireRefusesRemoteStraggler":                      2.705,
	"TestReencryptInstanceRetrySafe":                                         5.335,
	"TestReencryptMultiChunkRetrySafe":                                       4.16,
	"TestReencryptProjectMovesValueToActiveVersion":                          2.125,
	"TestReencryptProjectRetrySafe":                                          3.82,
	"TestReencryptRetireRefusesStraggler":                                    2.055,
	"TestReencryptRetireRefusesVersionRace":                                  1.5,
	"TestReencryptSweepReportsRetiringScopes":                                1.9,
	"TestRegistrationPolicy":                                                 1.555,
	"TestRegistrationPolicyReauth":                                           2.175,
	"TestReleaseKeepsTheClockOfAPrivacyRestrictedOwner":                      2.58,
	"TestReleasePrincipalContainmentBindsTheContainingIncident":              2.81,
	"TestReleaseRestartsRetentionWindowWithoutAnIntermediateSweep":           2.41,
	"TestRemoteCoalescingIsScoped":                                           1.9,
	"TestRemoteCorruptSnapshotFailsLoud":                                     1.7,
	"TestRemoteCountCapSQLite":                                               0.93,
	"TestRemoteLifecycle":                                                    2.035,
	"TestRemotePairingAutomaticIdentityAuthorization":                        1.72,
	"TestRemotePairingCodeIsSingleUse":                                       2.575,
	"TestRemotePairingConcurrentRedeemMintsOnce":                             1.515,
	"TestRemotePairingDualChainListener":                                     4.025,
	"TestRemotePairingInvitationAuthorityAndLifecycle":                       2.08,
	"TestRemotePairingLegacyConnectionWorksAndDegrades":                      3.875,
	"TestRemotePairingPreparationRefusesChosenSecrets":                       2.325,
	"TestRemotePairingPruneClearsDeadKeys":                                   2.625,
	"TestRemotePairingRedeemExpiringBehindLockSpendsNothing":                 2.015,
	"TestRemotePairingRedemptionRefusesRelayAndDowngrade":                    2.915,
	"TestRemotePairingReplayAdmissionIsolatesPeers":                          1.015,
	"TestRemotePairingRequesterCodePairsOneRemote":                           4.965,
	"TestRemotePairingRequesterExpiryDuringNetwork":                          5.1,
	"TestRemotePairingRestoreEpochExceedsArchivedPairingStamps":              2.6,
	"TestRemotePairingRestoreEpochSupportsHistoricalAbsentTables":            1.495,
	"TestRemotePairingRevocationClearsSealedKey":                             2.36,
	"TestRemotePairingSealedStateSurvivesInstanceReencryption":               2.455,
	"TestRemotePairingSupportedRestoreRetiresOldInvitation":                  13.805,
	"TestRemotePairingTwoInstancesAndProofBoundDirectory":                    3.365,
	"TestRequestRefusalAttributesProxyClientAcrossTransports":                2.975,
	"TestRequestRefusalBlockedDatastoreHonorsDeadline":                       2.6,
	"TestRequestRefusalCanonicalAdmissionSignal":                             1.74,
	"TestRequestRefusalCapturesNoCredentialOrRequestDataAnywhere":            3.155,
	"TestRequestRefusalCommitProxyPreservesTLSRequirement":                   0.0,
	"TestRequestRefusalConcurrentFloodIsBoundedAndNeverLocksOut":             2.365,
	"TestRequestRefusalConnectionAndWorkspaceWire":                           1.88,
	"TestRequestRefusalDeveloperRevokedKeepsDedicatedOwner":                  2.57,
	"TestRequestRefusalFailedDedicatedCommitDoesNotSuppressFallback":         2.465,
	"TestRequestRefusalFailedSealRetainsPendingAndSinkFailurePreservesWire":  2.525,
	"TestRequestRefusalLostPostgresCommitReceiptRetainsEvidence":             1.935,
	"TestRequestRefusalMCPArtifactStatesAreSignalledUniformly":               5.39,
	"TestRequestRefusalPostgresAbortsIdleTransactionServerSide":              2.57,
	"TestRequestRefusalPostgresAbortsLockedAttemptServerSide":                2.585,
	"TestRequestRefusalRevokedReplayIsRetainedAndCorrelated":                 1.885,
	"TestRequestRefusalSessionBudgetSignal":                                  1.86,
	"TestRequestRefusalSharedNodesCountEveryCommittedUpdate":                 2.15,
	"TestRequestRefusalSnapshotWaitsForPostgresSettlement":                   1.115,
	"TestRequestRefusalSupportedInstanceConsumers":                           1.695,
	"TestRequestRefusalSurvivesCancelledRequestContext":                      2.295,
	"TestRequestRefusalUnavailableDatabaseKeepsEarlyRefusal":                 2.325,
	"TestRequestRefusalWorkerRecoversQuietPendingWindow":                     1.97,
	"TestRestoreAfterRootRotationPostgres":                                   36.805,
	"TestRestoreAfterRootRotationSQLite":                                     5.16,
	"TestRestoreDistrustsArchiveEpochStampsPostgres":                         6.605,
	"TestRestoreDistrustsArchiveEpochStampsSQLite":                           1.22,
	"TestRestoreDrillVerbHybridPostgres":                                     6.52,
	"TestRestoreDrillVerbHybridSQLite":                                       1.65,
	"TestRestoreDrillVerbPostgres":                                           6.1,
	"TestRestoreDrillVerbSQLite":                                             1.21,
	"TestRestoreEpochSupportsAbsentPendingProofTables":                       1.93,
	"TestRestoreOutrunsInvitationEpochPostgres":                              10.395,
	"TestRestoreOutrunsInvitationEpochSQLite":                                1.03,
	"TestRestorePinAndProtectedPublishTakeCeremonies":                        2.335,
	"TestRestoreReconcileDoesNotLiftContainment":                             8.32,
	"TestRestoreRefusesImplausibleEpochStamps":                               0.685,
	"TestRestoreRetiresApprovedWorkspaceProof":                               9.015,
	"TestRestoreStatusReadsContainmentInOneStatement":                        11.15,
	"TestRestoredPasswordEstablishmentAuditsFirstCurrentCredential":          5.24,
	"TestRetentionCLIStartupSweepPostgres":                                   17.975,
	"TestRetentionCLIStartupSweepSQLite":                                     13.42,
	"TestRetentionDoctorFixtureKeepsOtherRefusalsBlocking":                   0.0,
	"TestRetentionFailedSweepAudit":                                          1.875,
	"TestRetentionFailedSweepCountsObservedCandidates":                       1.51,
	"TestRetentionGCC6":                                                      2.46,
	"TestRetentionGCReclaimsParameterContractBytes":                          2.0,
	"TestRetentionPinSubsecondBoundary":                                      1.98,
	"TestRetentionRankingReference":                                          2.405,
	"TestRetentionRankingScaling":                                            49.335,
	"TestRevealNeedsACeremony":                                               3.205,
	"TestRevocationIsImmediate":                                              2.335,
	"TestRevokeKillsSession":                                                 2.86,
	"TestRollbackToX25519KeepsHybridArchivesRestorablePostgres":              22.76,
	"TestRollbackToX25519KeepsHybridArchivesRestorableSQLite":                2.06,
	"TestRootRotationFinalizeRefusedWhenCustodyDoesNotOpen":                  3.295,
	"TestRootRotationInterruptedCommitHealsOnNextRotation":                   13.17,
	"TestRootRotationPromotesCustodyOnlyAfterKeyringFinalize":                7.04,
	"TestRootRotationReSealsCustodyAtEveryPhase":                             8.435,
	"TestRootRotationRefusedPrepareKeepsStagedCustody":                       5.205,
	"TestRootRotationRefusesPrepareWhenCustodyCannotBeStaged":                2.365,
	"TestRootRotationWithoutCustodySeam":                                     1.61,
	"TestRosterReadsActorAuthorityOnce":                                      1.49,
	"TestRotationAbandonAuditsOnlyChangedRows":                               2.685,
	"TestRotationAbandonDelaysTheCandidateReconcileByAProviderDeadline":      2.665,
	"TestRotationAbandonIsHumanOnly":                                         1.835,
	"TestRotationAbandonKeepsTheRestoreRefusal":                              1.905,
	"TestRotationAbandonOfAPublishedRunWaitsAFullDelayAfterTheCommit":        2.775,
	"TestRotationAbandonPublishedRunWithoutSupersededSettlesDone":            1.825,
	"TestRotationAbandonWritesRunOutcomeForDoneRun":                          1.97,
	"TestRotationAmbiguousExtendStaysPossiblyUntil":                          2.645,
	"TestRotationAssertionReadErrorDoesNotBlockAnExpiredRole":                2.77,
	"TestRotationAuthorityDraftRefusedAtStage":                               2.11,
	"TestRotationAuthorityDraftRefusedBeforeMint":                            2.075,
	"TestRotationAuthorityRestoreDraftRefused":                               1.98,
	"TestRotationCascadePauses":                                              2.28,
	"TestRotationCompleteRestoreHoldsRotations":                              2.095,
	"TestRotationConcurrentCreate":                                           1.535,
	"TestRotationConcurrentStartsRespectTheOrgLeaseCap":                      2.515,
	"TestRotationConfigurationLifecycle":                                     1.97,
	"TestRotationCreateRefusals":                                             1.54,
	"TestRotationCreateRefusesAuthorityDraft":                                2.1,
	"TestRotationCredentialExpiry":                                           2.735,
	"TestRotationCredentialExpiryMatchesEitherKeyRole":                       2.445,
	"TestRotationCredentialExpiryOverLongHistory":                            2.875,
	"TestRotationDefaultListKeepsDeletedRotationsThatOweADrop":               1.58,
	"TestRotationDeferredRotationYieldsToTheNextDue":                         2.675,
	"TestRotationDeferredThenStartedIsNotOverdue":                            1.955,
	"TestRotationDefinitionsApplyEnvironmentDelete":                          1.72,
	"TestRotationDeleteClearsRestoreHold":                                    1.795,
	"TestRotationDeleteRefusedWhileRestoreHeld":                              3.04,
	"TestRotationDisabledRowNeverKeepsAHold":                                 2.685,
	"TestRotationEnvironmentDelete":                                          1.835,
	"TestRotationEnvironmentDeleteBlockedByRuns":                             1.58,
	"TestRotationEnvironmentDeleteNamesEveryBlockingRotation":                2.865,
	"TestRotationErrorCodeIsAFixedWordInSummaryAndRunsList":                  2.66,
	"TestRotationExecutorAbandonPastPublish":                                 2.655,
	"TestRotationExecutorAuditAttribution":                                   2.55,
	"TestRotationExecutorAuthorityLoss":                                      2.67,
	"TestRotationExecutorAuthorityLossBeforePublish":                         1.56,
	"TestRotationExecutorCrashBeforePublish":                                 5.48,
	"TestRotationExecutorCrashDuringRevoke":                                  3.27,
	"TestRotationExecutorDelayedCommit":                                      5.425,
	"TestRotationExecutorDeliveryPath":                                       1.805,
	"TestRotationExecutorHappyPath":                                          2.83,
	"TestRotationExecutorOrphanedCandidate":                                  5.015,
	"TestRotationExecutorPause":                                              1.725,
	"TestRotationExecutorPauseBeforePublish":                                 1.535,
	"TestRotationExecutorProviderDeleteGuard":                                2.74,
	"TestRotationExecutorQuarantineExits":                                    5.405,
	"TestRotationExecutorRealPostgres":                                       0.0,
	"TestRotationExecutorRestoreHazard":                                      2.71,
	"TestRotationExecutorRetriesExhaustedFirstCycle":                         3.2,
	"TestRotationExecutorRunsAKeyNarrowedAuthority":                          2.005,
	"TestRotationExecutorSlackWindowAndExtend":                               3.585,
	"TestRotationExecutorSupersededAcrossRotations":                          2.65,
	"TestRotationExecutorUnconfirmedDropBlocksEnvironmentDelete":             1.82,
	"TestRotationExpiringGaugeBounds":                                        1.825,
	"TestRotationExtendAfterWindowParks":                                     1.545,
	"TestRotationExtendHeldAndAuthorityRefusedStaysDueAfterRelease":          2.785,
	"TestRotationExtendHoldLandingAfterTheHoldReadStaysDueAfterRelease":      1.595,
	"TestRotationExtendIntentCoversAPublishAfterTheSupersessionCheck":        2.655,
	"TestRotationExtendIntentIsDurableBeforeTheProviderOpens":                3.26,
	"TestRotationExtendIsGated":                                              2.935,
	"TestRotationExtendRacingARestoreHoldIsRetriedAfterRelease":              2.0,
	"TestRotationExtendSkippedBySupersessionClosesItsIntent":                 2.77,
	"TestRotationExtendStopsForAHaltWhileTheProviderOpens":                   6.525,
	"TestRotationFailedCycleLeavesDeliveredValuesAndRecordsNoCandidate":      1.865,
	"TestRotationGaugesCountWhatNeedsAnOperator":                             2.18,
	"TestRotationGroupedKeyHaltsAtTheGate":                                   1.905,
	"TestRotationGroupedKeyRefusedAtCreate":                                  1.755,
	"TestRotationGroupedKeyRefusedAtResume":                                  2.06,
	"TestRotationHaltAuditSkippedWhenPauseWon":                               2.065,
	"TestRotationHaltReasonIsAFixedWord":                                     1.975,
	"TestRotationHaltedSlot":                                                 1.96,
	"TestRotationHaltsWhenItsAuthorityIsContained":                           2.02,
	"TestRotationHealthReadIsBoundedAndSeparate":                             1.65,
	"TestRotationHeldPublishedRunIsWokenBeforeItsCredentialExpires":          1.955,
	"TestRotationHeldRevokeExtendsDeliveredCredentialThenHalts":              2.655,
	"TestRotationHeldRotationDoesNotReconcileCandidates":                     1.55,
	"TestRotationHeldRotationDoesNotRecoverInFlightRuns":                     3.875,
	"TestRotationHoldAfterTheClaimStopsRecovery":                             5.345,
	"TestRotationHoldAfterTheClaimStopsTheOrphanDrop":                        2.075,
	"TestRotationHoldAfterTheClaimStopsTheReconciler":                        5.315,
	"TestRotationHoldDuringAClaimedRunLeavesTheRotationAlone":                5.15,
	"TestRotationHoldDuringARunSkipsTheRollbackDrop":                         2.785,
	"TestRotationHoldDuringThePublishTransactionRollsItBack":                 1.135,
	"TestRotationIncidentHaltDuringExtendAuditsPossiblyUntil":                3.26,
	"TestRotationIncidentHaltDuringThePublishTransactionRollsItBack":         1.79,
	"TestRotationInfraFaultCounterIsSeparateFromAttempts":                    1.475,
	"TestRotationKeyClaimsAcrossRoles":                                       1.74,
	"TestRotationKeyNarrowedCreator":                                         2.12,
	"TestRotationKeyNarrowedTransitionsNeedEnvironmentRead":                  1.785,
	"TestRotationLastRunsQueryIsBounded":                                     2.495,
	"TestRotationListPaging":                                                 2.73,
	"TestRotationLocalPrincipalHumanOnly":                                    2.01,
	"TestRotationMutationResponsesCarryTheSummary":                           1.635,
	"TestRotationOperationsAdmitHumanSessionOnly":                            0.0,
	"TestRotationOtherPrincipalDraftDoesNotBreakRotation":                    2.78,
	"TestRotationOverdueSurvivesDeferral":                                    1.73,
	"TestRotationOverlapClampDoesNotShortenTheDelay":                         2.265,
	"TestRotationOverlapDeadlineCountsWorkAfterTheLockRefresh":               2.14,
	"TestRotationOverlapDeadlineFollowsPublicationTime":                      1.78,
	"TestRotationOverlapDeadlineIsCommitTimePlusDelayAfterLateWork":          2.565,
	"TestRotationOwedDropCountsStayInsideTheirChain":                         1.725,
	"TestRotationPauseAllowedWhileRestoreHeld":                               2.61,
	"TestRotationPerOrgClaimCap":                                             1.6,
	"TestRotationProviderDeleteGuardCountsSupersededRole":                    2.12,
	"TestRotationProviderDeleteGuardIgnoresUnpublishedFailedRun":             2.145,
	"TestRotationProviderLifecyclePausesRotations":                           2.2,
	"TestRotationPublishBudgetRechecksAfterTheProjectLock":                   2.1,
	"TestRotationPublishBudgetRechecksAtCommit":                              1.965,
	"TestRotationPublishOnlyPrincipal":                                       1.54,
	"TestRotationPublishRollbackRecordsHeld":                                 4.02,
	"TestRotationPublishedRecoveryStillRunsTheExtendStepFirst":               2.865,
	"TestRotationPublishedRecoveryWaitsAFullDelayAfterTheCommit":             2.045,
	"TestRotationReaderRefusalIsIndistinguishable":                           2.46,
	"TestRotationRecoveredOverlapIsVisitedAtTheExtendMargin":                 2.14,
	"TestRotationRecoveryRecordsPaused":                                      2.07,
	"TestRotationRefusesAttendedEnvironments":                                2.67,
	"TestRotationRefusesMachine":                                             2.675,
	"TestRotationReleaseHoldCallers":                                         2.815,
	"TestRotationReleaseHoldPreflight":                                       1.535,
	"TestRotationReleaseHoldRefusesNonSessions":                              2.5,
	"TestRotationReleaseHoldRoute":                                           1.51,
	"TestRotationReleaseHoldUsesTheGate":                                     2.045,
	"TestRotationReleaseLeavesARefusedRunAlone":                              2.9,
	"TestRotationRequiresCeremony":                                           1.77,
	"TestRotationRestoreAfterOwnsObjectsRefusalIsDetectedOnRetry":            1.96,
	"TestRotationRestoreAssertionHoldsOnRevisionRestore":                     2.065,
	"TestRotationRestoreAssertionPassesAbsentValue":                          2.23,
	"TestRotationRestoreAssertionPassesLaterRunsVersions":                    1.96,
	"TestRotationRestoreHold":                                                2.36,
	"TestRotationRestoreHoldClearsQueuedRunNow":                              2.655,
	"TestRotationRestoreHoldFallbackPausesWithoutTheColumn":                  1.51,
	"TestRotationRestoreRefusalClearsOnQuarantineOnceTheAssertionHoldsAgain": 2.305,
	"TestRotationRestoreRefusalClearsOnceTheAssertionHoldsAgain":             3.075,
	"TestRotationRestoreRefusalSurvivesExtendOutage":                         2.15,
	"TestRotationRestoreRefusalSurvivesProviderOutageOnRetry":                2.935,
	"TestRotationResumeAfterAuthorityLossKeepsCredentialValid":               1.855,
	"TestRotationResumeAfterExhaustionKeepsCredentialValid":                  2.87,
	"TestRotationResumeAuthorityLost":                                        1.95,
	"TestRotationResumeByAnotherOperatorRefusedWhileTheAuthorityIsContained": 4.3,
	"TestRotationResumeKeyMissing":                                           2.585,
	"TestRotationResumeNarrowedAuthority":                                    1.815,
	"TestRotationResumeRefusesAuthorityDraft":                                2.71,
	"TestRotationRevokedCredentialSettlesByExpiry":                           1.665,
	"TestRotationRevokedCredentialSettlesCandidateByExpiry":                  1.77,
	"TestRotationRuleOnlyMemberTransitions":                                  2.015,
	"TestRotationRunConstraints":                                             2.44,
	"TestRotationRunNowGateFailureHalts":                                     1.745,
	"TestRotationRunNowManualRun":                                            1.79,
	"TestRotationRunNowRefusals":                                             1.985,
	"TestRotationRunNowRefusedUnlessActive":                                  1.62,
	"TestRotationRunNowRequestClearedByDeleteAndSystemPause":                 1.92,
	"TestRotationRunNowSkipOverlapReportsConsumers":                          1.645,
	"TestRotationRunValidUntil":                                              1.645,
	"TestRotationRunValidUntilAfterRecreate":                                 2.06,
	"TestRotationRunsListing":                                                1.945,
	"TestRotationStartRunRechecksTheOrgLeaseCap":                             2.605,
	"TestRotationStartRunReselectsAfterRunNow":                               2.705,
	"TestRotationStopDuringExtendReportsPossiblyUntil":                       3.745,
	"TestRotationSummaryCountsOwedDropsAndLastRun":                           2.545,
	"TestRotationSupersededDeadNeedsTheSkewMargin":                           2.93,
	"TestRotationSupersededRoleDroppedOnMintingProvider":                     2.87,
	"TestRotationSupersededRoleRevokedThroughTombstonedProvider":             2.7,
	"TestRotationTakeoverWaitsAProviderDeadlinePastTheLease":                 2.69,
	"TestRotationTenantIsolation":                                            1.935,
	"TestRotationTransitionLookupNeedsNoRead":                                1.525,
	"TestRotationTransitionsAreKeyAware":                                     2.73,
	"TestRuleCensusIsConfinedToItsProject":                                   2.53,
	"TestRuleCreateBoundCountsDerivedNames":                                  2.46,
	"TestRuleCreateReadsOneProjectsEnvironmentsBeforeAuthorization":          2.015,
	"TestRuleCreateRefusalDoesNotProbeEnvironmentIDs":                        2.53,
	"TestRuleDelegation":                                                     1.885,
	"TestRuleDelegationAllEnvironmentsIgnoresEnvironmentGrants":              2.78,
	"TestRuleDelegationMissingKeyCapturesDenial":                             2.545,
	"TestRuleDelegationRefusalWorkHidesProjectExistence":                     2.125,
	"TestRuleDelegationRootFolderException":                                  1.585,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokePostgres":                  3.23,
	"TestRuleEnvNamesMigrationKeepsDelegatedRevokeSQLite":                    1.135,
	"TestRuleEnvNamesMigrationPostgres":                                      2.42,
	"TestRuleEnvNamesMigrationSQLite":                                        1.925,
	"TestRuleEnvNamesMigrationShapeProjectList":                              0.0,
	"TestRuleHiddenExceptionsOnlyFromManageableRules":                        2.805,
	"TestRuleListReadsEnvironmentsOnlyForShownNames":                         2.295,
	"TestRuleManagementRefusalQueryWork":                                     2.39,
	"TestRuleResolve":                                                        2.05,
	"TestRuleResolveAnswers":                                                 2.05,
	"TestRuleResolveIsolation":                                               2.78,
	"TestRuleResolveMatchesNamesAcrossProjects":                              3.58,
	"TestRuleResolveReadsOneProjectsEnvironments":                            2.145,
	"TestRuleWire":                                                          2.17,
	"TestRuleWireWideningNamesKeySelector":                                  2.33,
	"TestRulesManageableReadsOnlyTheAskedProject":                           2.12,
	"TestRulesManageableSharesCallerAndKeyMetadata":                         1.75,
	"TestRunHumanSessionDeliversThroughTheServerPostgres":                   1.705,
	"TestRunHumanSessionDeliversThroughTheServerSQLite":                     0.655,
	"TestSAMLArtifactsAreSingleUseAndDurable":                               0.58,
	"TestSAMLLoginReplay":                                                   3.895,
	"TestSAMLNameIDPolicyCannotJustifyCredentialRemoval":                    7.72,
	"TestSAMLProviderRecreation":                                            3.29,
	"TestSAMLSPKeyLifecycle":                                                3.975,
	"TestSCIMAdminMutationsMarkSerializedPhase":                             2.415,
	"TestSCIMAttentionStatePairs":                                           2.77,
	"TestSCIMAuditBlindsPredictableIdentity":                                2.47,
	"TestSCIMBindingLifecycle":                                              2.425,
	"TestSCIMBindingUniquenessRace":                                         1.885,
	"TestSCIMCaseVariantAttributesPersistOnce":                              2.55,
	"TestSCIMCaseVariantImmutableExtensionLeafPersistsOnce":                 1.98,
	"TestSCIMConcurrentDuplicateCreate":                                     1.76,
	"TestSCIMCreateIsOneQueryPath":                                          2.42,
	"TestSCIMCredentialIsRejectedOnNonSCIMOperations":                       1.9,
	"TestSCIMCredentialLifecycle":                                           1.565,
	"TestSCIMCriteriaMatrixIsComplete":                                      0.16,
	"TestSCIMDeactivatesAUserWithAStoredDirectionControl":                   1.505,
	"TestSCIMDeclaredExtensionsAreTheClosedTruth":                           2.49,
	"TestSCIMDiscoveryIsAnnotatedNotSilent":                                 1.905,
	"TestSCIMEligibilityIsRegistryDriven":                                   0.0,
	"TestSCIMEmailNeverLinks":                                               1.555,
	"TestSCIMEntraSequence":                                                 1.655,
	"TestSCIMGeneratedConnectionRetirementPreservesLiveOwners":              1.54,
	"TestSCIMGroupDisplayNameIsNotUnique":                                   1.785,
	"TestSCIMGroupMembershipCeilingIsAtomicAndLegacyReadsFailClosed":        2.09,
	"TestSCIMLockoutAcrossEveryReleasePathPostgres":                         6.685,
	"TestSCIMLockoutAcrossEveryReleasePathSQLite":                           3.425,
	"TestSCIMLockoutRetention":                                              2.565,
	"TestSCIMMakesNoOutboundCalls":                                          0.03,
	"TestSCIMManualRemainderWording":                                        1.63,
	"TestSCIMManualRemainsMeansManual":                                      2.49,
	"TestSCIMMappingNarrowingWithoutAuthorityDeltaDoesNotAdvance":           2.03,
	"TestSCIMMappingReconciliation":                                         1.595,
	"TestSCIMMappingWidenAndNarrow":                                         2.45,
	"TestSCIMMembershipUpdatesResourceTimestampOnlyWhenChanged":             1.92,
	"TestSCIMMultiGroupUnion":                                               2.095,
	"TestSCIMOktaSequence":                                                  2.09,
	"TestSCIMOperationsCarryTheirFormula":                                   0.0,
	"TestSCIMOrgChangesPreserveUnrelatedOrgSession":                         2.26,
	"TestSCIMOriginKindsAreNotHumanReleasable":                              0.0,
	"TestSCIMOriginTupleIsExact":                                            2.475,
	"TestSCIMPatchAtomicityOverTheWire":                                     2.065,
	"TestSCIMPatchMatrixOverTheWire":                                        2.85,
	"TestSCIMPayloadBoundsAreEnforcedAtWrite":                               0.0,
	"TestSCIMPayloadSchemasAreValidatedOnWrite":                             0.0,
	"TestSCIMPerBindingSerialization":                                       2.045,
	"TestSCIMPerBindingSerializationOrder":                                  2.045,
	"TestSCIMPresenceAndNoOp":                                               2.51,
	"TestSCIMProviderFailClosed":                                            2.44,
	"TestSCIMProvisionIsUngrantableThroughTheAPI":                           0.0,
	"TestSCIMProvisionThenLoginOIDC":                                        2.97,
	"TestSCIMProvisionThenLoginSAML":                                        3.57,
	"TestSCIMProvisionThenLoginSAMLEmailCarve":                              3.74,
	"TestSCIMPushEmitsPerEvent":                                             1.525,
	"TestSCIMPutReplacementSemantics":                                       1.76,
	"TestSCIMReconcileKeepsFreshOrigins":                                    8.14,
	"TestSCIMRedactsIdPStrings":                                             2.45,
	"TestSCIMRefusalOwnershipAcrossRealWire":                                2.025,
	"TestSCIMRefusesDirectionControlInUserName":                             2.55,
	"TestSCIMRestoreDrill":                                                  8.73,
	"TestSCIMRetirementUsesProofScopedBindingPrincipal":                     1.925,
	"TestSCIMStalenessThreshold":                                            2.065,
	"TestSCIMSyncInvalidatesSessions":                                       1.75,
	"TestSCIMTeardownPhaseOrder":                                            2.435,
	"TestSCIMTransitionTable":                                               2.475,
	"TestSCIMTwoBindingRace":                                                2.57,
	"TestSCIMUserLifecycle":                                                 2.095,
	"TestSCIMWireAdmission":                                                 1.895,
	"TestSCIMWireAdmissionOverHTTP":                                         5.45,
	"TestSCIMWireAttachIsIndistinguishable":                                 1.955,
	"TestSCIMWireIsNotMFAMandatory":                                         0.0,
	"TestSCIMWireMismatchOverDiscovery":                                     2.515,
	"TestSCIMWirePageMaterializationBound":                                  3.68,
	"TestSCIMWirePaging":                                                    2.11,
	"TestSCIMWireRefusesNothingBeforeAuthenticating":                        2.52,
	"TestSCIMZeroAuthorityOnCreate":                                         2.29,
	"TestSSHCertificatesLifecycle":                                          2.715,
	"TestSSHRotateCARefusesAnEarlierKey":                                    1.86,
	"TestScanningCanarySweep":                                               3.245,
	"TestScanningCriteriaMatrixIsComplete":                                  1.77,
	"TestSecretOccurrenceBatches":                                           2.44,
	"TestSecretOccurrenceRecordIsIdempotent":                                1.54,
	"TestSelectedDefinitionGroupCreationDoesNotRevealExcludedPresence":      2.17,
	"TestSelectedEnvironmentDefinitionAndInitialDraft":                      2.3,
	"TestSelfConfigCLIReauthPreservesExactDecision":                         2.145,
	"TestSelfConfigPasskeyRequiresUserVerification":                         2.4,
	"TestSelfConfigReauthExactDecision":                                     2.15,
	"TestSelfConfigSeedReencryptCAS":                                        1.67,
	"TestSelfConfigSeedReencryptRetireFence":                                4.16,
	"TestSelfConfigSeedReencryptRoundTrip":                                  1.905,
	"TestSelfConfigSetupCreatesAnOrdinaryProtectedProject":                  2.66,
	"TestSelfSessionSurfaceConfinesForeignArtifacts":                        0.76,
	"TestServiceAccountAggregateRollback":                                   2.125,
	"TestServiceAccountCreateAggregate":                                     1.525,
	"TestServiceAccountDeleteAggregate":                                     1.755,
	"TestServiceAccountDeleteSerializesMint":                                1.935,
	"TestSessionClockResolutionReuse":                                       2.565,
	"TestSharedLimiterWorkIsUniformForKnownAndUnknown":                      2.96,
	"TestSharingTheDirectoryFormulaDoesNotWidenTheCredential":               0.0,
	"TestShowHandoffFollowsEnvironmentNavigation":                           2.59,
	"TestShowHandoffReturnsBoundPolicy":                                     2.5,
	"TestSingleKeyGroupAssignmentDoesNotRevealOtherMembersPresence":         2.825,
	"TestSnapshotInsertsRetainProofBindingAndRollback":                      2.38,
	"TestStepUpBindingIsConsumed":                                           2.47,
	"TestStepUpDemandsARealFactorVerification":                              0.94,
	"TestStepUpElevates":                                                    2.395,
	"TestStepUpRefusesSupersededEpochTOTP":                                  2.305,
	"TestStepUpRevealIsSpentByValuePath":                                    2.215,
	"TestSupportedPostgresRestoreRejectsExhaustedSequences":                 9.4,
	"TestSupportedRestoreDestroysPendingAdapterMoveCredentials":             13.875,
	"TestTOTPConfirmSameStep":                                               3.075,
	"TestTOTPEnrolStartRevalidatesSession":                                  1.905,
	"TestTOTPOpensARevealWindow":                                            2.655,
	"TestTOTPStepUpReplay":                                                  2.925,
	"TestTargetFootprintRefusalWorkHidesExistence":                          2.42,
	"TestTemplateExpansion":                                                 2.135,
	"TestTenantRoutesDeclareForbiddenOnlyForMFA":                            0.025,
	"TestThePasskeyRouteIsNotAnEnvironmentOracle":                           2.545,
	"TestTheTOTPRouteIsNotAnEnvironmentOracle":                              2.415,
	"TestThrottleCrossingFollowsTheIdentifier":                              4.585,
	"TestThrottleCrossingResolvesEmailAccount":                              2.745,
	"TestTransitAdmissionLockAllowsForeignKeyChecksAndSerializesAdmissions": 2.12,
	"TestTransitConcurrentCreateHonorsEnvironmentLimit":                     2.105,
	"TestTransitEndToEnd":                                                   3.225,
	"TestTransitGeneratedStateListScopeAndCAS":                              2.025,
	"TestTransitKeyNamesOnlyTenantCallers":                                  2.545,
	"TestTransitMLDSA65APILifecycle":                                        3.255,
	"TestTransitMLDSA65EndToEnd":                                            3.47,
	"TestTransitPublicSurfaceMLDSA65Postgres":                               25.02,
	"TestTransitPublicSurfaceMLDSA65SQLite":                                 14.42,
	"TestTransitPurgeFencesDelayedCancellation":                             2.355,
	"TestTransitRotationCountsRetainedVersions":                             1.895,
	"TestTransitTrimFencesConfigurationAndPreservesUnprocessedMaterial":     1.51,
	"TestTransitVerifyCustodyAvailability":                                  1.835,
	"TestTwoInstancesDirectoryAndWorkspace":                                 1.82,
	"TestUnavailableExternalIdentityCannotAuthorizePasskeyRemoval":          8.55,
	"TestUnavailableExternalIdentityCannotAuthorizeUnlink":                  9.695,
	"TestUnenrolledAllowedByPolicy":                                         2.46,
	"TestUnenrolledIsGatedIntoSetup":                                        2.425,
	"TestUnicodeParameterContractChargesBytes":                              1.74,
	"TestUnknownLoginArtifactIsRefusedBeforeVerification":                   1.065,
	"TestValueCellNamesUpdatedBy":                                           2.37,
	"TestVaultConcurrentCrossSurfaceReservationsHaveOneWinner":              2.615,
	"TestVaultCrossSurfaceCustodyGuardsReserveAndPrepare":                   1.855,
	"TestWebAuthnCeremonyExpiry":                                            2.955,
	"TestWebAuthnClone":                                                     2.525,
	"TestWebAuthnDeleteAccountScoped":                                       3.04,
	"TestWebAuthnEnrolProof":                                                2.38,
	"TestWebAuthnLoginHandleMismatch":                                       2.515,
	"TestWebAuthnLoginNoAccountThrottle":                                    2.03,
	"TestWebAuthnPasskeyOnlyPostgres":                                       3.39,
	"TestWebAuthnPasskeyOnlySQLite":                                         2.025,
	"TestWebAuthnProofPossessionFirst":                                      2.59,
	"TestWebAuthnReauthBindingMismatch":                                     2.295,
	"TestWebAuthnRoundtrip":                                                 2.69,
	"TestWebAuthnStepUpReauth":                                              2.405,
	"TestWebAuthnStepUpThrottle":                                            1.925,
	"TestWebAuthnSyncedNotFlagged":                                          2.52,
	"TestWebAuthnUVRefused":                                                 2.5,
	"TestWorkloadRevealHistoryPin":                                          1.68,
	"TestWorkspaceApprovalSerializesGenerationRevocation":                   4.07,
	"TestWorkspaceAssuranceAndStepUp":                                       2.58,
	"TestWorkspaceConsentConcurrentApprovalAndConsumption":                  2.065,
	"TestWorkspaceConsentOriginAndLiveness":                                 2.46,
	"TestWorkspaceRedemptionSerializesGenerationRevocation":                 3.065,
	"TestWorkspaceSessionIsAdmittedOnlyByAuthenticateCaller":                0.725,
	"TestWorkspaceSessionRefusesAForeignOrigin":                             0.565,
	"TestWorkspaceSessionsAreBoundToTheirRequestingOrigin":                  0.71,
	"TestZeroRemotesOriginateZeroConnections":                               0.88,
	"TestZeroWindowForcesAPasskeyPerDisclosure":                             2.025,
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
		paused := map[string]bool{}
		for _, match := range isolationPauseLine.FindAllSubmatch(text, -1) {
			paused[string(match[1])] = true
		}
		elapsed := map[string]float64{}
		children := map[string][]string{}
		for _, match := range isolationSubtestLine.FindAllSubmatch(text, -1) {
			seconds, err := strconv.ParseFloat(string(match[3]), 64)
			if err != nil {
				return err
			}
			name := string(match[1])
			elapsed[name] = seconds
			if paused[name] {
				parent := name[:strings.LastIndex(name, "/")]
				children[parent] = append(children[parent], name)
			}
		}
		// Paused siblings run together, so the longest one is the wall time
		// they add to their parent, at every depth (#2009 weighted a 122 s
		// test at 2.25 s). shortcut: assumes all paused siblings run at once;
		// more of them than -test.parallel would need their sum over it.
		var wall func(name string, seconds float64) float64
		wall = func(name string, seconds float64) float64 {
			longest := 0.0
			for _, child := range children[name] {
				longest = max(longest, wall(child, elapsed[child]))
			}
			return seconds + longest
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
