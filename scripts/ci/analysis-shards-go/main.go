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
	if len(args) == 0 || (args[0] != "race" && args[0] != "fuzz" && args[0] != "isolation" && args[0] != "isolation-race") {
		return errors.New("usage: analysis-shards race|fuzz|isolation|isolation-race --root DIR --shard N --shards N; all --root DIR --race-shards N --shards N; check-race-timings --root DIR --timings DIR; race-weights --root DIR --timings DIR --source TEXT")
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
	for _, target := range fuzz {
		index := shardFor("fuzz", target.relativeDir, shardCount)
		plan.FuzzPlan[index] = append(plan.FuzzPlan[index], target.packagePath+"\t"+target.name)
	}
	for _, test := range isolation {
		index := shardFor("isolation", test.name, shardCount)
		plan.IsolationPlan[index] = append(plan.IsolationPlan[index], test.name)
	}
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
	for _, target := range targets {
		if shardFor("fuzz", target.relativeDir, opts.shardCount) != opts.shard {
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
	for _, test := range tests {
		if shardFor("isolation", test.name, opts.shardCount) != opts.shard {
			continue
		}
		if _, err := fmt.Fprintln(output, test.name); err != nil {
			return fmt.Errorf("write isolation shard: %w", err)
		}
	}
	return nil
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
const raceWeightsSource = "ci-dev run 48476977709 on dev 1c6213077 (2026-12-10)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  414.383,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.648,
	"cmd/bench-scan":                       1.013,
	"cmd/hikyo":                            1.239,
	"cmd/hikyo-receiver-example":           1.177,
	"internal/adapter":                     1.042,
	"internal/adapter/awssm":               2.264,
	"internal/adapter/awssm/awssmtest":     1.032,
	"internal/adapter/cloudflare":          1.046,
	"internal/adapter/encryptedwebhook":    3.69,
	"internal/adapter/forgejo":             1.325,
	"internal/adapter/githubactions":       3.253,
	"internal/adapter/gitlab":              1.241,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.421,
	"internal/admission":                   2.064,
	"internal/app":                         7954.585,
	"internal/audit":                       1.039,
	"internal/auditexport":                 1.153,
	"internal/authz":                       1.26,
	"internal/authz/gen":                   3.347,
	"internal/backupreceipt":               2.149,
	"internal/bench":                       1.054,
	"internal/boundary":                    7.675,
	"internal/bridgerevocation":            5.605,
	"internal/buildcompat":                 1.081,
	"internal/cli":                         13.147,
	"internal/clientauth":                  1.056,
	"internal/clienterr":                   0.001,
	"internal/clienttrust":                 1.447,
	"internal/compose":                     1.371,
	"internal/config":                      4.9,
	"internal/configrollout":               23.193,
	"internal/conformance":                 249.643,
	"internal/console":                     1.016,
	"internal/crypto":                      4.034,
	"internal/crypto/backup":               37.672,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      8.342,
	"internal/definitions":                 1.145,
	"internal/delivery":                    1.011,
	"internal/deliverytarget":              2.436,
	"internal/devupgrade":                  3.215,
	"internal/diagnostics":                 1.01,
	"internal/disclose":                    1.026,
	"internal/domain":                      1.203,
	"internal/dotenv":                      1.044,
	"internal/dynamic":                     1.022,
	"internal/dynamic/postgres":            1.018,
	"internal/encryptedreceiver":           1.056,
	"internal/federationhttp":              1.287,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.242,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.023,
	"internal/importer":                    20.101,
	"internal/jsonwire":                    1.023,
	"internal/jwkssource":                  1.084,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.034,
	"internal/mail":                        1.469,
	"internal/mailtest":                    1.046,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   4.809,
	"internal/modroot":                     1.031,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.016,
	"internal/oauth2rp":                    1.032,
	"internal/oidcfed":                     1.495,
	"internal/oidcrp":                      8.676,
	"internal/oidctest":                    1.114,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.019,
	"internal/operator":                    8.41,
	"internal/operator/api/v1alpha1":       25.636,
	"internal/operator/client":             1.659,
	"internal/pairing":                     1.057,
	"internal/parameters":                  1.048,
	"internal/pathutil":                    1.015,
	"internal/pki":                         14.874,
	"internal/recoverybridge":              1.738,
	"internal/releaseidentity":             1.018,
	"internal/releasetrust":                94.979,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.498,
	"internal/repscan":                     1.783,
	"internal/runtimeconfig":               1.153,
	"internal/samlsp":                      2.183,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.043,
	"internal/scanning/bench":              1.012,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.01,
	"internal/schema":                      1.274,
	"internal/scimproto":                   1.032,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.012,
	"internal/securitydeployment":          15.474,
	"internal/securityfeed":                2.453,
	"internal/securitymaintenance":         4.257,
	"internal/securitystatus":              1.06,
	"internal/selfupdate":                  19.934,
	"internal/server":                      79.27,
	"internal/service":                     2805.346,
	"internal/sshca":                       5.345,
	"internal/storagehealth":               1.372,
	"internal/store":                       3313.999,
	"internal/store/auditrow":              1.021,
	"internal/store/authn":                 1.013,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               532.938,
	"internal/store/pggen":                 0.0,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    55.484,
	"internal/store/upgrade":               752.572,
	"internal/testutil/fixtureref":         1.122,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.015,
	"internal/tlspolicy":                   6.333,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.072,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 2.718,
	"internal/updater":                     1.109,
	"internal/upgradeassembly":             1.208,
	"internal/upgradebundle":               1.628,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               8.382,
	"internal/upgradecustody":              585.684,
	"internal/upgradegate":                 2767.544,
	"internal/upgradegate/testfixture":     0.0,
	"internal/webauthnrp":                  1.095,
	"internal/webauthntest":                1.026,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   2.112,
	"scripts/acceptance/mcp-fixture":       2.171,
	"scripts/ci":                           664.517,
	"scripts/ci/analysis-shards-go":        29.172,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/benchmark":                 5.378,
	"scripts/ci/chartdoctor":               2.576,
	"scripts/ci/chartfixture":              1.137,
	"scripts/ci/checksuites":               1.032,
	"scripts/ci/codspeed-budget":           0.0,
	"scripts/ci/codspeed-verify":           1.045,
	"scripts/ci/feedback-reuse-size":       1.014,
	"scripts/ci/host-upgrade-helper":       0.0,
	"scripts/ci/hybridget":                 1.049,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.017,
	"scripts/ci/pr-benchmark-control":      0.0,
	"scripts/ci/pr-gate":                   70.102,
	"scripts/ci/prepare-lint-cache":        1.055,
	"scripts/ci/qualification":             9.123,
	"scripts/ci/queue-report":              1.969,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.122,
	"scripts/ci/run-job-steps":             30.056,
	"scripts/ci/securitycomposerehearsal":  1.104,
	"scripts/ci/source-proof":              2.874,
	"scripts/ci/unattendedfixture":         1.054,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.021,
	"scripts/mcp-production-client":        1.094,
	"scripts/mcp-public-smoke":             1.235,
	"scripts/operator-floor":               2.685,
	"scripts/ops-floor":                    1.03,
	"scripts/release":                      1.18,
	"scripts/release/assemble-upgrade":     276.379,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  30.042,
	"scripts/release/nightly":              1.507,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               13.831,
	"scripts/security/alert-route":         1.475,
	"scripts/security/artifact-harness":    1.638,
	"scripts/security/release-evidence":    1.157,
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
	"api": {},
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           32.92,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 17.09,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        204.68,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      23.8,
		"TestAdminAuthResourceOwnership":                                                  33.33,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       24.83,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  19.35,
		"TestAdminCreateRequiresFreshServerSeed":                                          15.31,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 15.93,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     58.12,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     48.22,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          47.43,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        246.02,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.15,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         19.22,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               25.43,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       20.26,
		"TestBackupRestoreDiagnosticsLevels":                                              66.26,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            25.82,
		"TestBootResourceOwnershipOnFailure":                                              91.46,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               24.1,
		"TestBootWarmsOpenAPIBeforeListening":                                             23.84,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       22.79,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  24.14,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            26.1,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.56,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             18.86,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   28.29,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     24.06,
		"TestBootstrapDeploymentRejectsReplacedAliasAndExpiredPrivateProof":               3.36,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           24.71,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       24.18,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       25.03,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            3.04,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       19.35,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           51.47,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        26.62,
		"TestCompatRolloutAuthorityIsAudited":                                             24.76,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        24.23,
		"TestCoordinatorFollowsTheRouteItSaved":                                           41.21,
		"TestCustodyBackupPolicyAgainstRealVault":                                         5.32,
		"TestDevBootGeneratesAndReusesRootKey":                                            18.66,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  20.99,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       24.48,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   24.04,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 18.35,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              28.28,
		"TestEmailInvitationFailureCountedAcrossActivation":                               25.14,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  23.92,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 46.97,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  33.32,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   20.44,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   73.21,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              37.69,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                24.33,
		"TestInstallDefaultTLSProfile":                                                    26.2,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   53.54,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      18.58,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            53.51,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            49.8,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         26.5,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             67.26,
		"TestMigrateNeedsNoRootKey":                                                       23.64,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        47.59,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            15.8,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              63.13,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            37.0,
		"TestNativeEnrollmentIsIdempotent":                                                24.99,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          33.0,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          35.46,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 36.48,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 74.78,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               37.12,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         246.97,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 98.15,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        49.34,
		"TestNativeRollbackResumesFromRollingBack":                                        49.56,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   38.16,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            370.07,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                19.27,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  47.24,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  28.92,
		"TestNextRootPreparationRejectsUnavailableSources":                                92.46,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 24.02,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           23.88,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              17.01,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             24.44,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               24.11,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                19.29,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         25.42,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     3.29,
		"TestNodeRuntimePostgresPoolAppliesWithoutReplacingIdentity":                      2.51,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   24.44,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          19.68,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                17.37,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               19.0,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             55.68,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     24.3,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              13.75,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  24.48,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                19.56,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               13.14,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   25.08,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    19.31,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           13.84,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          27.07,
		"TestPassedFinalGateNeedsEveryCondition":                                          35.0,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  18.77,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              16.2,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       16.72,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  21.36,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           52.93,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                91.65,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             4.25,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           117.27,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              28.2,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   72.84,
		"TestRefusedBackupExportKeepsDueCheckError":                                       19.21,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          25.45,
		"TestRefusedBackupExportRecordsFailure":                                           23.92,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          37.7,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              4.55,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          24.49,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           4.05,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             40.9,
		"TestRollbackJournaledResumesFromRollingBack":                                     60.0,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       9.49,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            7.24,
		"TestRollbackReadFailuresAreNotPermission":                                        59.15,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    58.66,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         173.3,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                54.73,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             32.66,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         446.65,
		"TestRotationSweepErrorsCarryTheirStage":                                          18.91,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              16.98,
		"TestRotationWorkerStopsWithItsContext":                                           19.21,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               47.45,
		"TestSchedulerHAThreeNodesOnePostgres":                                            1.58,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           16.93,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    272.07,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        47.89,
		"TestServeCancellationStopsBothListeners":                                         26.71,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             18.28,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      23.99,
		"TestServerDiagnosticsLevelsAndReadiness":                                         67.54,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                9.34,
		"TestSingletonReplacementBootUsesActualHAMode":                                    5.13,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.13,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                223.9,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  106.54,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      28.35,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   3.02,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     74.13,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              32.96,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   139.29,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          28.56,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     121.77,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   91.89,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  84.31,
		"TestUpgradeDrillDiagnosticsLevels":                                               134.01,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        58.21,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    187.4,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           47.76,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             124.96,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   40.09,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        62.1,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  17.14,
	},
	"internal/service": {
		"TestAckTokenForeignKeyringRejected":                                                  1.5,
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                             1.34,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                                     15.74,
		"TestAdapterAdoptSharedEnvironmentConsumesSingleDecisionOnce":                         24.21,
		"TestAdapterCeremonyErrorClassification":                                              2.94,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                         26.4,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                               19.15,
		"TestAdapterCreateAndAddTargetRefuseBeforeCredentialOrProviderWithoutCeremony":        24.46,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                             13.19,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                               27.19,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":                      1.27,
		"TestAdapterOriginMoveCredentialFailureRequiresAttentionAndCancelReconvergesOldRoute": 1.03,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                                  13.76,
		"TestAdapterProviderGateUsesSecurityClock":                                            17.6,
		"TestAdapterTargetDestinationMoveKeepRemoteReleasesBeforeActivation":                  1.19,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                        1.84,
		"TestAdapterTargetMoveDeadCredentialReleasesOldCustodyThenActivates":                  13.35,
		"TestAdapterTargetMoveScrubCompletionQueuesPendingRouteActivation":                    23.94,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":                    17.848,
		"TestApplyTargetMutationClassifiesUpdateAndMove":                                      1.24,
		"TestApplyTargetMutationKeepsMovePolicyInsideService":                                 24.58,
		"TestApplyTargetMutationRequiresCeremonyForUpdateAndMove":                             1.58,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                         20.22,
		"TestBackupRetentionCeilingAndRecovery":                                               28.59,
		"TestBackupRetentionFailuresPersist":                                                  52.56,
		"TestBackupRetentionUncertaintyPreservesCandidates":                                   160.85,
		"TestBuildCurrentStatePresenceEquivalence":                                            2.9,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                                    9.17,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":                18.13,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":                    8.873,
		"TestDeliveryPollWork": 19.47,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                       9.305,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                  3.14,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                            2.56,
		"TestDiagnosticsReportListenerTLSProfile":                                      16.7,
		"TestEmailInvitationDispatchOutcomes":                                          15.68,
		"TestEnvironmentCreatePersistsGenerationFenceAndCorrelatedAudit":               18.99,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                     157.29,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                           24.88,
		"TestFillPageDensePaging":                                                      1.18,
		"TestGitLabAdapterPersistsTransportPolicyScopeAndFlags":                        1.21,
		"TestGitLabDisablingHiddenRequiresCeremony":                                    16.86,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                             23.69,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                 16.613,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":         4.613,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                     12.585,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                    1.69,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                 18.26,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                    14.83,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                             18.56,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                    26.81,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                  105.3,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                   11.675,
		"TestPendingDraftViewEvaluatesTheTrimmedValue":                                 14.918,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                  12.63,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                       37.82,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                    1.85,
		"TestPreparedServiceFixtureWritesStayInTheirCopy":                              1.14,
		"TestPresenceIndexEquivalence":                                                 1.72,
		"TestProveValuesReadable":                                                      23.38,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                     24.07,
		"TestPruneSweepsDeadExportDebris":                                              16.67,
		"TestPublishTrimsAPaddedPendingMailPassword":                                   14.805,
		"TestRecordBackupRefusesChangedCiphertext":                                     18.49,
		"TestRestoreOfAPaddedRevisionMatchingLiveStagesNothing":                        8.313,
		"TestRootRotationAnonymousDoesNotExposeWrapperState":                           23.91,
		"TestRootRotationAnonymousOutcomeDoesNotExposeConfigurationOrPhase":            16.7,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                         16.87,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                       18.23,
		"TestRootRotationReauthorizesAfterRootSourceRead":                              18.02,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                             17.69,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                      26.01,
		"TestSecurityMaintenanceReadAuthorizesLikeUpdateStatusAndAuditsTheRead":        23.21,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                        31.25,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                    11.88,
		"TestSelfConfigBootstrapLoadsItsPublishedConfiguration":                        8.233,
		"TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead":                      12.335,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":             13.88,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":        5.155,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":            16.025,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                6.928,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":      13.158,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                      64.498,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                   6.775,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                     8.823,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":          1.238,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                   9.458,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                12.858,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":      9.635,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":            10.045,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":        4.315,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                             17.238,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":            11.325,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":  6.76,
		"TestSelfConfigInvalidMailPublishRetainsActiveConfiguration":                   9.148,
		"TestSelfConfigInvalidOwnerValuePublishNamesTheKey":                            14.748,
		"TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly":                     10.635,
		"TestSelfConfigKeysAreShownInReleaseFolders":                                   10.813,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                9.498,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                    6.548,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                      6.443,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                     11.605,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                      9.49,
		"TestSelfConfigOriginRecovery":                                                 75.508,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":              8.813,
		"TestSelfConfigPostgresLifecycle":                                              1.218,
		"TestSelfConfigPublishNeedsExplicitReauthenticatedApply":                       12.5,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":           15.713,
		"TestSelfConfigResolveRuntimeBundleDoesNotAcknowledgeOrAcceptNetworkAuthority": 4.748,
		"TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication":           15.005,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                  16.578,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":          9.805,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                    10.595,
		"TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable":                      4.78,
		"TestSelfConfigTestMailChargesFivePerPrincipalPerHour":                         14.995,
		"TestSelfConfigTestMailRecordsOutcomeAfterActorRevocation":                     9.113,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                 29.13,
		"TestSelfConfigTrimsAStagedMailPassword":                                       16.267,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":             11.755,
		"TestSessionCompletionCreatesFactorParity":                                     13.67,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                     25.67,
		"TestSessionCompletionRotationPreservesProjectionAndReplacesFactors":           23.35,
		"TestTLSDowngradeCause":                                                        7.118,
		"TestTargetedKeyDeleteCascadesMembershipAndQueuesOwnedSlotPrune":               24.15,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                          18.86,
		"TestUpdateOutcomeRetryAfterAcknowledgementFailureIsIdempotent":                23.38,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                        17.75,
		"TestUpdateRequestRequiresRecentHumanAuthenticationBeforeHelperContact":        17.75,
	},
	"internal/store": {
		"TestAWSMovesRefuseCrossKindCaseFoldedPendingClaim":                 20.51,
		"TestAWSSharedKindAdoptionPostgres":                                 5.24,
		"TestAWSSharedKindAdoptionSQLite":                                   66.07,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     21.18,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              2.2,
		"TestAdapterAdoptionLedgerCollisionIsConflictSQLite":                24.34,
		"TestAdapterAdoptionProvenancePostgres":                             2.96,
		"TestAdapterAdoptionProvenanceSQLite":                               25.53,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       67.87,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":           24.57,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        23.87,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   21.68,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                23.84,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         20.67,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   2.62,
		"TestAdapterConfigurationWriterAuthoritySQLite":                     19.78,
		"TestAdapterConflictInsertIdempotentAcrossRetries":                  24.45,
		"TestAdapterConflictsHideStaleGeneration":                           24.19,
		"TestAdapterDeadCredentialScrubTerminatesAndEnumeratesOrphans":      24.27,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":                 24.79,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    24.78,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          22.6,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      18.75,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               24.29,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":               24.47,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     24.1,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         20.01,
		"TestAdapterJournalFinishesUnsentIntentBeforeAuthorityAbort":        19.54,
		"TestAdapterJournalFinishesUnsentIntentBeforeGenerationAbort":       24.23,
		"TestAdapterJournalPUTNotFoundEndsEffectBeforeFreshCreateRetry":     19.3,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":             24.82,
		"TestAdapterJournalRefusesOwnedMissingCompletionAfterRelease":       24.03,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              19.61,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      19.09,
		"TestAdapterJournalReleasedStateRetainsLedgerRow":                   24.13,
		"TestAdapterOriginReusableAfterTombstonePostgres":                   3.87,
		"TestAdapterOriginReusableAfterTombstoneSQLite":                     28.49,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         24.56,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   16.92,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    13.52,
		"TestAdapterProviderSwitchRequiresHostContext":                      19.54,
		"TestAdapterReserveRebindsReleasedHistoryToActivatedRoute":          19.51,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                    22.92,
		"TestAdapterStaleWorkerIsFencedAfterReclaim":                        24.06,
		"TestAdapterStampsCompareLexicallyAcrossBridges":                    20.86,
		"TestAdapterSuccessPersistsProviderWarnings":                        18.27,
		"TestAdapterTargetKeysAndHealthCounts":                              24.26,
		"TestAdapterTargetSurfacesPossibleCaptureWithoutClaimingOwnership":  24.52,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       42.39,
		"TestCanonicalOriginAdoptionPostgres":                               23.53,
		"TestCanonicalOriginAdoptionSQLite":                                 273.39,
		"TestCloudflareTargetsPostgres":                                     2.4,
		"TestCloudflareTargetsSQLite":                                       24.01,
		"TestConcurrentAWSOriginAdoptionPostgres":                           3.2,
		"TestConcurrentAWSOriginAdoptionSQLite":                             24.0,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        13.21,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       1.59,
		"TestCoordinationPostgres":                                          3.32,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       1.7,
		"TestCoordinationSQLite":                                            16.14,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  48.05,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    29.62,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         2.88,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     1.71,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         38.26,
		"TestGitLabAdoptionScopePostgres":                                   5.17,
		"TestGitLabAdoptionScopeSQLite":                                     39.52,
		"TestKeyRotationInvariantsPostgres":                                 2.61,
		"TestKeyRotationInvariantsSQLite":                                   24.55,
		"TestMoveReplacementUnsentReservationsPostgres":                     13.82,
		"TestMoveReplacementUnsentReservationsSQLite":                       173.37,
		"TestOpenSQLiteCapsConnectionPools":                                 24.1,
		"TestOriginMoveEndpointIdentityPostgres":                            3.66,
		"TestOriginMoveEndpointIdentitySQLite":                              25.1,
		"TestPausedAdapterMovesPostgres":                                    12.12,
		"TestPausedAdapterMovesSQLite":                                      150.63,
		"TestPostgresPoolSessionsDropDeadClients":                           1.73,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           7.47,
		"TestPostgresSourceProofBindsAliasAndExpires":                       4.96,
		"TestPostgresSourceProofRefusesRecoveryChange":                      2.41,
		"TestPostgresSourceProofRejectsClonedInstallation":                  2.72,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  2.58,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                3.77,
		"TestPostgresTimestampsAreUTC":                                      3.38,
		"TestPreparedPostgresPoolConcurrentCoordination":                    2.82,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                4.73,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      2.83,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      2.69,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   11.3,
		"TestPreparedPostgresPoolSQLitePolicy":                              23.67,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                   63.17,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 24.14,
		"TestReleasedAdoptionRecoveryPostgres":                              20.7,
		"TestReleasedAdoptionRecoverySQLite":                                395.78,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          24.55,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations":   27.07,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":        23.94,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  20.99,
		"TestSQLiteBeginFailuresReleaseOwnership":                           98.07,
		"TestSQLiteCanceledSettlementRetainsAdmission":                      34.35,
		"TestSQLiteCommitRefusesCallerCancellationBeforeSQLPropagation":     25.26,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                   28.39,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        22.39,
		"TestSQLiteSettlementPoolsAndErrors":                                25.55,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":               62.94,
		"TestSelfConfigPostgres":                                            5.48,
		"TestSelfConfigSQLite":                                              16.53,
		"TestTeardownMoveRefusalPostgres":                                   11.83,
		"TestTeardownMoveRefusalSQLite":                                     94.64,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         2.5,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           17.21,
		"TestVaultCrossSurfaceAdoptionPostgres":                             10.77,
		"TestVaultCrossSurfaceAdoptionSQLite":                               71.98,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           5.42,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    3.98,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       5.13,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.14,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        5.28,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           4.58,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  18.78,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        59.13,
		"TestFreshReconciliationOnlyBeforePopulation":                         4.3,
		"TestLegacyGenesisAndMigrationTamper":                                 4.72,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            8.4,
		"TestManagedConfigurationMigrationBothDatabases":                      465.67,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.67,
		"TestMigrationResumeRejectsCorruptHistoryBeforeTargetEffects":         1.3,
		"TestPostgresNonTableCatalogDriftRefuses":                             2.64,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.36,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      4.86,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                5.4,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      18.17,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 5.42,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   3.66,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      4.96,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             38.46,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       4.97,
		"TestSnapshotRejectsAppliedHistoryDrift":                              5.15,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           5.09,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       43.86,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        8.37,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       67.97,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       71.88,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     33.51,
		"TestCustodyNeverReplacesExistingKeys":                       15.55,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           5.71,
		"TestCustodyRefusesUnsafePathsAndFiles":                      5.98,
		"TestEncryptedCustodyRoundTripAndClose":                      15.81,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       6.36,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       37.82,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              67.17,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 40.1,
		"TestRootRotationKeepsAHybridBackupIdentity":                 79.58,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     79.86,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  48.72,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  160.44,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          111.24,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 66.17,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     43.79,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           72.42,
		"TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects":                           23.14,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         51.56,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          49.29,
		"TestGatePopulatedProcessCrashRoutes":                                              517.94,
		"TestGateProcessCrashRestart":                                                      348.18,
		"TestGateResumesAlongTheRouteItSaved":                                              39.13,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       39.18,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  76.42,
		"TestMaintenanceConfigurationFindsTheJournaledSourceAmongSameIdentityCandidates":   24.98,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         55.07,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         53.46,
		"TestOperatorRotationJournalCrashResume":                                           74.47,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       57.31,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               34.09,
		"TestPackagedNightlyReleaseUpgrade":                                                256.94,
		"TestPostgresSignedGateCanonicalRendering":                                         9.92,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            45.01,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                60.74,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          67.24,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     55.19,
		"TestResumeRefusesATamperedRouteLength":                                            39.76,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               105.19,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           48.28,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 38.67,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     61.83,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          63.65,
	},
	"scripts/ci": {
		"TestAlertScriptFixtures":                                   1.72,
		"TestAppleNativeRunnerPolicy":                               8.43,
		"TestAppleSigningPhaseTransferBindsSignedBytes":             1.27,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":          3.57,
		"TestCompatibilityUnchangedFixture":                         3.58,
		"TestCompleteShardWorkflowProvenanceAndMigration":           29.62,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":         1.63,
		"TestCoverageInventoryRejectsExecutionReductions":           12.36,
		"TestDesktopReleaseFixtures":                                1.425,
		"TestDevActivationAndDiscoveryFixtures":                     1.675,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":       1.73,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":         1.32,
		"TestGitOpsFixtureCoverageAdditionIsExact":                  2.54,
		"TestGoAffectedPackagesFixture":                             1.35,
		"TestInvariantsWorkflowRejectsMutations":                    2.41,
		"TestMailFixtureCoverageAdditionsAreExact":                  5.98,
		"TestNoBareBashTestRelyingOnErrexit":                        2.87,
		"TestPnpmReuseWorkflowRejectsRegressions":                   1.47,
		"TestPrePushHookFixture":                                    2.323,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":     3.69,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":        1.36,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes": 1.39,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":          1.49,
		"TestReleaseBinaryRetainsScannerSymbols":                    2.37,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":          1.29,
		"TestReuseBudgetModel":                                      20.57,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":               2.76,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":           5.2,
		"TestReusePolicyModulePathIsExact":                          5.07,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                2.94,
		"TestReusePolicyWriterGuardIsExact":                         6.58,
		"TestReusePruneDeletesDeadEntriesOnly":                      1.21,
		"TestReusePruneHeadroom":                                    4.61,
		"TestSecurityPatchPlanFixture":                              4.87,
		"TestSharedGoReuseWorkflowRejectsRegressions":               1.93,
		"TestSnapshotResourceBoundsPreserveCoverage":                1.52,
		"TestSupplyChainClassifierProbesConsumedData":               9.13,
		"TestSupplyChainClassifierSendsImportedEmbedsToTest":        8.03,
		"TestSupplyChainDataDirectoriesHaveASample":                 6.64,
		"TestSupplyChainDataHelpersMustNotRunArguments":             10.92,
		"TestSupplyChainDirExemptionsHoldStructurally":              34.01,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":      7.63,
		"TestSupplyChainExemptionsHoldStructurally":                 14.37,
		"TestSupplyChainFixtureInputsSelectTheJob":                  10.49,
		"TestSupplyChainGoExecsAreDeclared":                         7.56,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":           20.9,
		"TestSupplyChainGuardsFailIndependently":                    25.14,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":    63.65,
		"TestSupplyChainImportedEmbedsAreGuardedNotListed":          6.73,
		"TestSupplyChainImportedEmbedsFailWhenGoListFails":          6.75,
		"TestSupplyChainImportedPackagesNameNoScripts":              12.63,
		"TestSupplyChainInputListCoversEveryInput":                  7.57,
		"TestSupplyChainNamedNotReadIsCurrent":                      7.91,
		"TestSupplyChainParityCallGuardRejectsAnEmptyRegistry":      7.75,
		"TestSupplyChainParityCallGuardRequiresANonEmptyArgument":   6.96,
		"TestSupplyChainPinnedToolsDirectoryIsListed":               7.69,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":               75.99,
		"TestSupplyChainRunScanFollowsLoopVariables":                17.12,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":        7.89,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":          3.77,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":        1.09,
		"TestWindowsVetAdditionIsExact":                             2.11,
	},
}
