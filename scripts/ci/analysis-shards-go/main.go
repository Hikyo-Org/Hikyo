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
// split suites: a whole package nearing the budget (internal/upgradecustody,
// 558 s with setup) must be split through test-race-packages.sh's split-suite
// allowlist and raceTargetSeconds entries.
const raceInvocationBudgetSeconds = 600.0

// raceWeightsSource names the passing ci-dev run whose race-timings artifacts
// last regenerated racePackageSeconds and raceTargetSeconds. Regenerate both
// with this planner's race-weights command, never by hand; the race shard
// job's check-race-timings step fails when untimed work outgrows
// raceUntimedLimitSeconds, which means the tables are stale again.
const raceWeightsSource = "ci-dev run 49484685209 on dev 0ca9a3d8b (2026-12-15)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  397.004,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.525,
	"cmd/bench-scan":                       1.013,
	"cmd/hikyo":                            1.254,
	"cmd/hikyo-receiver-example":           1.143,
	"internal/adapter":                     1.047,
	"internal/adapter/awssm":               2.369,
	"internal/adapter/awssm/awssmtest":     1.037,
	"internal/adapter/cloudflare":          1.042,
	"internal/adapter/encryptedwebhook":    5.082,
	"internal/adapter/forgejo":             1.272,
	"internal/adapter/githubactions":       3.294,
	"internal/adapter/gitlab":              1.243,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.595,
	"internal/admission":                   1.72,
	"internal/app":                         6538.86,
	"internal/audit":                       1.05,
	"internal/auditexport":                 1.209,
	"internal/authz":                       2.462,
	"internal/authz/gen":                   3.528,
	"internal/backupreceipt":               1.571,
	"internal/bench":                       1.054,
	"internal/boundary":                    5.786,
	"internal/bridgerevocation":            5.322,
	"internal/buildcompat":                 1.067,
	"internal/cli":                         26.056,
	"internal/clientauth":                  1.037,
	"internal/clienterr":                   0.0,
	"internal/clienttrust":                 1.474,
	"internal/compose":                     1.203,
	"internal/config":                      4.242,
	"internal/configrollout":               20.414,
	"internal/conformance":                 140.965,
	"internal/console":                     1.012,
	"internal/crypto":                      3.244,
	"internal/crypto/backup":               21.005,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      11.241,
	"internal/definitions":                 1.163,
	"internal/delivery":                    1.015,
	"internal/deliverytarget":              2.78,
	"internal/devupgrade":                  3.776,
	"internal/diagnostics":                 1.01,
	"internal/disclose":                    1.024,
	"internal/domain":                      1.23,
	"internal/dotenv":                      1.042,
	"internal/dynamic":                     1.017,
	"internal/dynamic/postgres":            1.021,
	"internal/encryptedreceiver":           1.049,
	"internal/federationhttp":              1.311,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.853,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.018,
	"internal/importer":                    21.323,
	"internal/jsonwire":                    1.011,
	"internal/jwkssource":                  1.127,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.025,
	"internal/mail":                        1.495,
	"internal/mailtest":                    1.037,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   4.114,
	"internal/modroot":                     1.015,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.01,
	"internal/oauth2rp":                    1.044,
	"internal/oidcfed":                     1.941,
	"internal/oidcrp":                      11.294,
	"internal/oidctest":                    1.161,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.023,
	"internal/operator":                    9.391,
	"internal/operator/api/v1alpha1":       9.346,
	"internal/operator/client":             2.101,
	"internal/pairing":                     1.035,
	"internal/parameters":                  1.043,
	"internal/pathutil":                    1.012,
	"internal/pki":                         18.192,
	"internal/recoverybridge":              2.305,
	"internal/releaseidentity":             1.018,
	"internal/releasetrust":                135.833,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.397,
	"internal/repscan":                     1.751,
	"internal/runtimeconfig":               1.098,
	"internal/samlsp":                      1.819,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.09,
	"internal/scanning/bench":              1.013,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.012,
	"internal/schema":                      1.321,
	"internal/scimproto":                   1.041,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.018,
	"internal/securitydeployment":          19.914,
	"internal/securityfeed":                2.195,
	"internal/securitymaintenance":         3.667,
	"internal/securitystatus":              1.052,
	"internal/selfupdate":                  16.461,
	"internal/server":                      72.81,
	"internal/service":                     2525.438,
	"internal/sshca":                       4.658,
	"internal/storagehealth":               1.244,
	"internal/store":                       3100.22,
	"internal/store/auditrow":              1.021,
	"internal/store/authn":                 1.017,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               409.589,
	"internal/store/pggen":                 0.0,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    42.534,
	"internal/store/upgrade":               614.628,
	"internal/testutil/fixtureref":         1.195,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.012,
	"internal/tlspolicy":                   6.714,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.092,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 2.953,
	"internal/updater":                     1.071,
	"internal/upgradeassembly":             1.554,
	"internal/upgradebundle":               1.66,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               8.545,
	"internal/upgradecustody":              408.643,
	"internal/upgradegate":                 2632.44,
	"internal/upgradegate/testfixture":     0.0,
	"internal/webauthnrp":                  1.055,
	"internal/webauthntest":                1.03,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   1.759,
	"scripts/acceptance/mcp-fixture":       2.101,
	"scripts/ci":                           915.801,
	"scripts/ci/analysis-shards-go":        45.493,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/benchmark":                 5.934,
	"scripts/ci/chartdoctor":               3.147,
	"scripts/ci/chartfixture":              1.073,
	"scripts/ci/checksuites":               1.032,
	"scripts/ci/codspeed-budget":           0.0,
	"scripts/ci/codspeed-verify":           1.037,
	"scripts/ci/feedback-reuse-size":       1.015,
	"scripts/ci/host-upgrade-helper":       0.001,
	"scripts/ci/hybridget":                 1.029,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.015,
	"scripts/ci/pr-benchmark-control":      0.001,
	"scripts/ci/pr-gate":                   55.049,
	"scripts/ci/prepare-lint-cache":        1.049,
	"scripts/ci/qualification":             11.419,
	"scripts/ci/queue-report":              1.914,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.067,
	"scripts/ci/run-job-steps":             30.077,
	"scripts/ci/securitycomposerehearsal":  1.115,
	"scripts/ci/source-proof":              3.321,
	"scripts/ci/unattendedfixture":         1.042,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.018,
	"scripts/mcp-production-client":        1.111,
	"scripts/mcp-public-smoke":             1.23,
	"scripts/operator-floor":               1.967,
	"scripts/ops-floor":                    1.034,
	"scripts/release":                      1.236,
	"scripts/release/assemble-upgrade":     187.895,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  11.381,
	"scripts/release/nightly":              1.33,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               19.934,
	"scripts/security/alert-route":         2.056,
	"scripts/security/artifact-harness":    1.658,
	"scripts/security/release-evidence":    1.106,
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
// load is not repeated across processes. scripts/ci and
// internal/upgradecustody are split because each outgrew the per-invocation
// budget as one process. Updating these estimates changes
// placement only, never the target union or DB scheduling.
var raceTargetSeconds = map[string]map[string]float64{
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           33.13,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 10.975,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        190.12,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      23.82,
		"TestAdminAuthResourceOwnership":                                                  22.475,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       10.563,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  21.14,
		"TestAdminCreateRequiresFreshServerSeed":                                          17.95,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 11.418,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     25.633,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     13.67,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          26.215,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        419.42,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.12,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         15.95,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               25.81,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       25.6,
		"TestBackupRestoreDiagnosticsLevels":                                              33.903,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            18.24,
		"TestBootResourceOwnershipOnFailure":                                              45.495,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               24.01,
		"TestBootWarmsOpenAPIBeforeListening":                                             24.23,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       18.6,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  24.27,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            15.34,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.068,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             9.633,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   15.968,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     18.87,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           13.515,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       13.52,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       16.02,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            1.128,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       12.445,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           39.785,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        19.11,
		"TestCompatRolloutAuthorityIsAudited":                                             10.768,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        18.66,
		"TestCoordinatorFollowsTheRouteItSaved":                                           53.12,
		"TestCustodyBackupPolicyAgainstRealVault":                                         4.03,
		"TestDevBootGeneratesAndReusesRootKey":                                            21.87,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  22.47,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       23.76,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   16.88,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 24.28,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              16.015,
		"TestEmailInvitationFailureCountedAcrossActivation":                               14.81,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  12.928,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 37.76,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  14.22,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   9.858,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   72.43,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              23.645,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                15.42,
		"TestInstallDefaultTLSProfile":                                                    6.87,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   21.165,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      7.918,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            14.83,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            10.84,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         21.44,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             33.558,
		"TestMigrateNeedsNoRootKey":                                                       23.32,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        26.613,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            7.805,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              21.26,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            12.73,
		"TestNativeEnrollmentIsIdempotent":                                                18.57,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          11.898,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          20.763,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 10.053,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 36.713,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               9.458,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         90.743,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 47.668,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        24.783,
		"TestNativeRollbackResumesFromRollingBack":                                        18.898,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   21.225,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            120.14,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                24.59,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  30.155,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  12.665,
		"TestNextRootPreparationRejectsUnavailableSources":                                47.12,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 20.77,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           22.23,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              26.12,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             9.77,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               13.86,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                19.0,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         25.53,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     3.6,
		"TestNodeRuntimePostgresPoolAppliesWithoutReplacingIdentity":                      1.153,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   17.28,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          25.9,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                15.97,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               14.5,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             27.173,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     19.4,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              24.92,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  24.56,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                15.55,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               17.31,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   18.37,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    18.87,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           7.058,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          17.26,
		"TestPassedFinalGateNeedsEveryCondition":                                          24.188,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  12.403,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              4.653,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       16.84,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  26.58,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           22.878,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                52.803,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             2.007,
		"TestRecoveryStatusListsContainedPrincipalsWhenTheSchemaHasContainment":           35.678,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              11.655,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   24.15,
		"TestRefusedBackupExportKeepsDueCheckError":                                       23.97,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          20.49,
		"TestRefusedBackupExportRecordsFailure":                                           19.95,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          20.075,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              1.523,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          13.73,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           1.325,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             20.783,
		"TestRollbackJournaledResumesFromRollingBack":                                     37.383,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       3.345,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            2.445,
		"TestRollbackReadFailuresAreNotPermission":                                        29.95,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    33.845,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         60.675,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                28.69,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             20.085,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         143.285,
		"TestRotationSweepErrorsCarryTheirStage":                                          13.54,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              14.07,
		"TestRotationWorkerStopsWithItsContext":                                           24.04,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               18.205,
		"TestSchedulerHAThreeNodesOnePostgres":                                            1.87,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           15.98,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    356.77,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        31.965,
		"TestServeCancellationStopsBothListeners":                                         26.07,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             26.72,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      15.74,
		"TestServerDiagnosticsLevelsAndReadiness":                                         31.693,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                2.993,
		"TestSingletonReplacementBootUsesActualHAMode":                                    1.36,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.09,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                244.68,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  33.938,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      23.188,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   1.113,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     34.825,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              21.043,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   32.71,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          26.75,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     55.825,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   34.328,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  60.223,
		"TestUpgradeDrillDiagnosticsLevels":                                               58.78,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        34.848,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    41.665,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           15.995,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             109.153,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   11.135,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        42.798,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  24.66,
	},
	"internal/service": {
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                             19.81,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                                     15.29,
		"TestAdapterCeremonyErrorClassification":                                              2.94,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                         16.25,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                               17.07,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                             24.56,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                               3.68,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":                      1.67,
		"TestAdapterOriginMoveCredentialFailureRequiresAttentionAndCancelReconvergesOldRoute": 1.04,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                                  1.11,
		"TestAdapterTargetAddRefusesDestinationEffectiveNameCollisionAtomically":              24.05,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                        1.66,
		"TestAdapterTargetWidenRequiresRevealAcrossEveryAdapterEnvironment":                   23.64,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":                    24.153,
		"TestApplyTargetMutationClassifiesUpdateAndMove":                                      1.63,
		"TestApplyTargetMutationConcurrentChangesUseLockedGeneration":                         22.58,
		"TestApplyTargetMutationKeepsMovePolicyInsideService":                                 1.48,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                         24.52,
		"TestBackupRetentionCeilingAndRecovery":                                               28.0,
		"TestBackupRetentionFailuresPersist":                                                  44.73,
		"TestBackupRetentionUncertaintyPreservesCandidates":                                   94.35,
		"TestBuildCurrentStatePresenceEquivalence":                                            1.87,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                                    9.553,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":                22.003,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":                    14.22,
		"TestDeliveryPollWork": 19.74,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                       10.02,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                  3.23,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                            3.23,
		"TestDiagnosticsReportListenerTLSProfile":                                      16.11,
		"TestEmailInvitationDispatchOutcomes":                                          15.55,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                     121.94,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                           21.14,
		"TestFillPageDensePaging":                                                      1.06,
		"TestGitLabOnlyOptionsAreRefusedForOtherProviders":                             18.38,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                 9.623,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":         9.91,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                     14.973,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                    1.75,
		"TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation":                    20.23,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                 17.54,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                    16.48,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                             16.12,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                    28.95,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                  105.63,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                   15.323,
		"TestPendingDraftViewEvaluatesTheTrimmedValue":                                 11.208,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                  11.47,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                       37.62,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                    1.46,
		"TestPresenceIndexEquivalence":                                                 1.37,
		"TestProveValuesReadable":                                                      14.02,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                     23.91,
		"TestPruneSweepsDeadExportDebris":                                              24.27,
		"TestPublishTrimsAPaddedPendingMailPassword":                                   7.82,
		"TestRecordBackupRefusesChangedCiphertext":                                     15.97,
		"TestRestoreOfAPaddedRevisionMatchingLiveStagesNothing":                        10.028,
		"TestRootRotationAnonymousDoesNotExposeWrapperState":                           24.93,
		"TestRootRotationAnonymousOutcomeDoesNotExposeConfigurationOrPhase":            22.21,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                         14.12,
		"TestRootRotationPreconditionsAreConflictsWithTheirReason":                     18.27,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                       22.3,
		"TestRootRotationReauthorizesAfterRootSourceRead":                              18.37,
		"TestRoutingPreflightHoldsOrgSlotBeforeProviderWork":                           13.58,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                             20.33,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                      26.26,
		"TestSecurityMaintenanceReadAuthorizesLikeUpdateStatusAndAuditsTheRead":        19.15,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                        22.818,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                    18.968,
		"TestSelfConfigBootstrapLoadsItsPublishedConfiguration":                        15.33,
		"TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead":                      10.895,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":             14.04,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":        12.533,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":            10.795,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                16.308,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":      9.798,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                      36.625,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                   9.958,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                     15.888,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":          1.735,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                   15.145,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                16.043,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":      16.198,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":            10.765,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":        11.735,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                             15.895,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":            10.053,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":  11.488,
		"TestSelfConfigInvalidMailPublishRetainsActiveConfiguration":                   11.898,
		"TestSelfConfigInvalidOwnerValuePublishNamesTheKey":                            14.235,
		"TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly":                     10.418,
		"TestSelfConfigKeysAreShownInReleaseFolders":                                   11.945,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                11.955,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                    10.673,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                      11.775,
		"TestSelfConfigNodeSeedHAMixedCertificatesNamesTheRemedy":                      1.16,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                     9.58,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                      15.095,
		"TestSelfConfigOriginRecovery":                                                 52.993,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":              7.23,
		"TestSelfConfigPostgresLifecycle":                                              1.36,
		"TestSelfConfigPublishNeedsExplicitReauthenticatedApply":                       9.685,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":           15.643,
		"TestSelfConfigResolveRuntimeBundleDoesNotAcknowledgeOrAcceptNetworkAuthority": 14.945,
		"TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication":           15.535,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                  16.753,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":          8.38,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                    10.42,
		"TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable":                      15.395,
		"TestSelfConfigTestMailChargesFivePerPrincipalPerHour":                         14.223,
		"TestSelfConfigTestMailRecordsOutcomeAfterActorRevocation":                     10.533,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                 24.988,
		"TestSelfConfigTrimsAStagedMailPassword":                                       11.658,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":             12.04,
		"TestSessionCompletionCreatesFactorParity":                                     18.77,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                     27.75,
		"TestSessionCompletionRotationPreservesProjectionAndReplacesFactors":           14.05,
		"TestTLSDowngradeCause":                                                        10.665,
		"TestTargetedKeyDeleteCascadesMembershipAndQueuesOwnedSlotPrune":               15.38,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                          19.15,
		"TestUpdateOutcomeRetryAfterAcknowledgementFailureIsIdempotent":                23.33,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                        13.87,
		"TestUpdateRequestRequiresRecentHumanAuthenticationBeforeHelperContact":        15.97,
	},
	"internal/store": {
		"TestAWSMovesRefuseCrossKindCaseFoldedPendingClaim":                 18.58,
		"TestAWSSharedKindAdoptionPostgres":                                 4.13,
		"TestAWSSharedKindAdoptionSQLite":                                   47.07,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     16.6,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              3.54,
		"TestAdapterAdoptionLedgerCollisionIsConflictSQLite":                15.08,
		"TestAdapterAdoptionProvenancePostgres":                             2.38,
		"TestAdapterAdoptionProvenanceSQLite":                               27.74,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       46.74,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":           17.92,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        14.05,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   13.8,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                24.23,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         23.61,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   2.55,
		"TestAdapterConfigurationWriterAuthoritySQLite":                     23.76,
		"TestAdapterConflictInsertIdempotentAcrossRetries":                  13.8,
		"TestAdapterConflictsHideStaleGeneration":                           24.95,
		"TestAdapterDeadCredentialScrubTerminatesAndEnumeratesOrphans":      24.02,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":                 13.25,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    16.91,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          16.68,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      16.48,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               18.11,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":               20.86,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     29.96,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         13.88,
		"TestAdapterJournalFinishesUnsentIntentBeforeAuthorityAbort":        18.87,
		"TestAdapterJournalFinishesUnsentIntentBeforeGenerationAbort":       13.54,
		"TestAdapterJournalPUTNotFoundEndsEffectBeforeFreshCreateRetry":     18.78,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":             34.41,
		"TestAdapterJournalRefusesOwnedMissingCompletionAfterRelease":       15.38,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              16.67,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      18.89,
		"TestAdapterJournalReleasedStateRetainsLedgerRow":                   19.61,
		"TestAdapterOriginReusableAfterTombstonePostgres":                   3.39,
		"TestAdapterOriginReusableAfterTombstoneSQLite":                     13.73,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         17.98,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   24.72,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    14.29,
		"TestAdapterProviderSwitchRequiresHostContext":                      21.04,
		"TestAdapterReserveRebindsReleasedHistoryToActivatedRoute":          23.73,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                    15.36,
		"TestAdapterStaleWorkerIsFencedAfterReclaim":                        21.86,
		"TestAdapterStampsCompareLexicallyAcrossBridges":                    25.71,
		"TestAdapterSuccessPersistsProviderWarnings":                        19.15,
		"TestAdapterTargetKeysAndHealthCounts":                              13.9,
		"TestAdapterTargetSurfacesPossibleCaptureWithoutClaimingOwnership":  15.21,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       28.26,
		"TestCanonicalOriginAdoptionPostgres":                               29.4,
		"TestCanonicalOriginAdoptionSQLite":                                 430.41,
		"TestCloudflareTargetsPostgres":                                     1.66,
		"TestCloudflareTargetsSQLite":                                       26.66,
		"TestConcurrentAWSOriginAdoptionPostgres":                           1.66,
		"TestConcurrentAWSOriginAdoptionSQLite":                             14.33,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        13.96,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       2.49,
		"TestCoordinationPostgres":                                          3.63,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       1.57,
		"TestCoordinationSQLite":                                            19.14,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  31.66,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    31.69,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         1.68,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     1.6,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         19.51,
		"TestGitLabAdoptionScopePostgres":                                   5.75,
		"TestGitLabAdoptionScopeSQLite":                                     41.52,
		"TestKeyRotationInvariantsPostgres":                                 2.4,
		"TestKeyRotationInvariantsSQLite":                                   26.0,
		"TestMoveReplacementUnsentReservationsPostgres":                     22.78,
		"TestMoveReplacementUnsentReservationsSQLite":                       143.2,
		"TestOpenSQLiteCapsConnectionPools":                                 26.89,
		"TestOriginMoveEndpointIdentityPostgres":                            3.03,
		"TestOriginMoveEndpointIdentitySQLite":                              20.63,
		"TestPausedAdapterMovesPostgres":                                    19.39,
		"TestPausedAdapterMovesSQLite":                                      304.65,
		"TestPostgresPoolSessionsDropDeadClients":                           2.61,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           7.47,
		"TestPostgresSourceProofBindsAliasAndExpires":                       5.85,
		"TestPostgresSourceProofRefusesRecoveryChange":                      1.9,
		"TestPostgresSourceProofRejectsClonedInstallation":                  2.63,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  2.43,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                1.86,
		"TestPostgresTimestampsAreUTC":                                      3.77,
		"TestPreparedPostgresPoolConcurrentCoordination":                    2.62,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                5.22,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      2.06,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      2.79,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   10.49,
		"TestPreparedPostgresPoolSQLitePolicy":                              27.07,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                   46.65,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 22.13,
		"TestReleasedAdoptionRecoveryPostgres":                              17.05,
		"TestReleasedAdoptionRecoverySQLite":                                133.43,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          24.54,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations":   19.62,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":        14.96,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  19.26,
		"TestSQLiteBeginFailuresReleaseOwnership":                           148.33,
		"TestSQLiteCanceledSettlementRetainsAdmission":                      31.24,
		"TestSQLiteCommitRefusesCallerCancellationBeforeSQLPropagation":     13.7,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                   18.94,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        21.7,
		"TestSQLiteSettlementPoolsAndErrors":                                14.68,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":               38.82,
		"TestSelfConfigPostgres":                                            5.43,
		"TestSelfConfigSQLite":                                              28.91,
		"TestTeardownMoveRefusalPostgres":                                   13.47,
		"TestTeardownMoveRefusalSQLite":                                     96.14,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         2.44,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           24.25,
		"TestVaultCrossSurfaceAdoptionPostgres":                             10.75,
		"TestVaultCrossSurfaceAdoptionSQLite":                               64.71,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           4.45,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    5.1,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       3.79,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.13,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        3.25,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           4.04,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  18.5,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        36.79,
		"TestFreshReconciliationOnlyBeforePopulation":                         4.17,
		"TestLegacyGenesisAndMigrationTamper":                                 3.97,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            12.81,
		"TestManagedConfigurationMigrationBothDatabases":                      371.74,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.46,
		"TestPostgresNonTableCatalogDriftRefuses":                             2.71,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.37,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      7.44,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                3.92,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      27.89,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 6.73,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   2.72,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      5.16,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             30.88,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       3.77,
		"TestSnapshotRejectsAppliedHistoryDrift":                              4.26,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           4.59,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       22.14,
	},
	"internal/upgradecustody": {
		"TestAttestationSigningBindsInstallationKeyAndWindow":        5.58,
		"TestCommitRootRotationNeverPromotesAStaleStagedVault":       34.73,
		"TestCommitRootRotationPromotesRetiresAndIsIdempotent":       49.23,
		"TestCustodyHoldsHybridIdentityThroughRewrapAndRecovery":     21.76,
		"TestCustodyNeverReplacesExistingKeys":                       11.48,
		"TestCustodyRefusesUnsafeAncestorAndOversizedFile":           3.67,
		"TestCustodyRefusesUnsafePathsAndFiles":                      4.31,
		"TestEncryptedCustodyRoundTripAndClose":                      11.64,
		"TestLocalCustodyRefusesWeakPermissionsAndInvalidRoot":       3.48,
		"TestLocalCustodyUsesRootWrappingAndPreservesIdentity":       25.52,
		"TestLocalEnrollmentResumesAndBindsExactlyOnce":              47.19,
		"TestRewrapMigratesPassphraseCustodyWithoutChangingIdentity": 29.61,
		"TestRootRotationKeepsAHybridBackupIdentity":                 45.27,
		"TestRootRotationStagingKeepsCustodyOpenUnderEitherRoot":     85.86,
		"TestUnlockRejectsWrongPassphraseInstanceCorruptionAndCost":  21.07,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  251.6,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          154.52,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 39.94,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     56.95,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           50.25,
		"TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects":                           18.29,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         37.59,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          41.52,
		"TestGatePopulatedProcessCrashRoutes":                                              402.6,
		"TestGateProcessCrashRestart":                                                      367.86,
		"TestGateResumesAlongTheRouteItSaved":                                              58.7,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       62.53,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  42.06,
		"TestMaintenanceConfigurationFindsTheJournaledSourceAmongSameIdentityCandidates":   20.54,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         29.67,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         43.42,
		"TestOperatorRotationJournalCrashResume":                                           69.92,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       46.28,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               43.05,
		"TestPackagedNightlyReleaseUpgrade":                                                265.04,
		"TestPostgresSignedGateCanonicalRendering":                                         10.22,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            41.99,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                59.75,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          58.75,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     46.95,
		"TestResumeRefusesATamperedRouteLength":                                            44.99,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               84.82,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           27.67,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 37.5,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     53.71,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          51.25,
	},
	"scripts/ci": {
		"TestAlertScriptFixtures":                                          1.77,
		"TestAppleNativeRunnerPolicy":                                      11.89,
		"TestAppleSigningPhaseTransferBindsSignedBytes":                    1.47,
		"TestAuditCollectorFixtureCoverageAdditionIsExact":                 2.92,
		"TestCompatibilityUnchangedFixture":                                7.67,
		"TestCompleteShardWorkflowProvenanceAndMigration":                  22.55,
		"TestCoreValidationRunsAlongsideCrossPlatformProof":                2.76,
		"TestCoverageInventoryRejectsExecutionReductions":                  21.24,
		"TestDesktopReleaseFixtures":                                       2.2,
		"TestDevActivationAndDiscoveryFixtures":                            2.61,
		"TestDocsQueueFullValidationDoesNotRequireMetadataReauthorization": 1.19,
		"TestDocsQueuePlanFallsBackForEveryUncertainBoundary":              3.07,
		"TestFeedbackWorkflowRejectsSkippedOrFailOpenLanes":                2.19,
		"TestGitOpsFixtureCoverageAdditionIsExact":                         2.13,
		"TestGoAffectedPackagesFixture":                                    1.71,
		"TestGoReuseDiskPreparationWorkflow":                               1.01,
		"TestGolangciPackageSelectionFixture":                              1.99,
		"TestInvariantsWorkflowRejectsMutations":                           3.58,
		"TestMailFixtureCoverageAdditionsAreExact":                         9.44,
		"TestMainOnlyConfiguration":                                        1.23,
		"TestModuleOriginFixtures":                                         1.67,
		"TestNightlyDesktopShimCheck":                                      1.34,
		"TestNoBareBashTestRelyingOnErrexit":                               4.82,
		"TestPnpmReuseWorkflowRejectsRegressions":                          2.06,
		"TestPrePushHookFixture":                                           2.718,
		"TestQueueNativeToolchainSetupSharesAbsoluteWorkCutoff":            4.09,
		"TestQueuePublisherBootstrapAuthenticatesSetupClock":               2.43,
		"TestQueueRetryOnlyRerunsFailedHeadPublishers":                     1.43,
		"TestQueueRetryWaitDoesNotSleepPastItsOwnDeadline":                 1.14,
		"TestQueueRetryWaitKeepsTheReserveForGroupJobs":                    1.07,
		"TestQueueRetryWaitLeavesRoomForTheBudgetReadAfterItsSleep":        1.4,
		"TestQueueRetryWaitStopsStartingRerunsAfterSixtySixMinutes":        2.43,
		"TestRaceIsolationWorkflowPreservesPlannerFailure":                 2.46,
		"TestReleaseBinaryRetainsScannerSymbols":                           3.69,
		"TestReleaseFloorBenchImmutableSourceContract":                     1.45,
		"TestReleaseSnapshotReuseRemovalPreservesCoverage":                 1.4,
		"TestReuseBudgetModel":                                             19.16,
		"TestReusePolicyFoldedGuardEndsAtASiblingKey":                      9.53,
		"TestReusePolicyGuardDoesNotCarryIntoTheNextStep":                  13.54,
		"TestReusePolicyModulePathIsExact":                                 12.46,
		"TestReusePolicyNeverImportsYAMLFromTheCheckout":                   14.9,
		"TestReusePolicyParsesEverySaveStepForm":                           49.88,
		"TestReusePolicyReaderCheckSeesUnnamedSteps":                       5.72,
		"TestReusePolicyWriterGuardIsExact":                                12.35,
		"TestReusePruneDeletesDeadEntriesOnly":                             2.06,
		"TestReusePruneHeadroom":                                           8.19,
		"TestSecurityPatchPlanFixture":                                     5.703,
		"TestSeedPrunesSupersededEntriesOnly":                              1.35,
		"TestSharedGoReuseWorkflowRejectsRegressions":                      1.64,
		"TestSnapshotResourceBoundsPreserveCoverage":                       2.3,
		"TestSourceSecurityGateTrustedBaseMigration":                       1.88,
		"TestStaticInvariantsSelectTheRegistryAndBoundaryChecks":           1.25,
		"TestSupplyChainClassifierProbesConsumedData":                      9.89,
		"TestSupplyChainClassifierSendsImportedEmbedsToTest":               12.31,
		"TestSupplyChainDataDirectoriesHaveASample":                        10.96,
		"TestSupplyChainDataHelpersMustNotRunArguments":                    10.23,
		"TestSupplyChainDirExemptionsHoldStructurally":                     30.71,
		"TestSupplyChainDirMentionExemptsOnlyItsOwnOccurrence":             11.93,
		"TestSupplyChainExemptionsHoldStructurally":                        13.76,
		"TestSupplyChainFixtureInputsSelectTheJob":                         17.28,
		"TestSupplyChainGoExecsAreDeclared":                                6.02,
		"TestSupplyChainGoUnresolvedIsDeclaredPerLiteral":                  16.84,
		"TestSupplyChainGuardsFailIndependently":                           27.0,
		"TestSupplyChainHookExemptionsRestOnTheSignatureFixture":           50.46,
		"TestSupplyChainImportedEmbedsAreGuardedNotListed":                 10.26,
		"TestSupplyChainImportedEmbedsFailWhenGoListFails":                 7.32,
		"TestSupplyChainImportedPackagesNameNoScripts":                     18.25,
		"TestSupplyChainInputListCoversEveryInput":                         10.62,
		"TestSupplyChainNamedNotReadIsCurrent":                             6.36,
		"TestSupplyChainParityCallGuardRejectsAnEmptyRegistry":             6.65,
		"TestSupplyChainParityCallGuardRequiresANonEmptyArgument":          6.54,
		"TestSupplyChainPinnedToolsDirectoryIsListed":                      6.72,
		"TestSupplyChainRunScanFindsWrappedAndGoRuns":                      108.19,
		"TestSupplyChainRunScanFollowsLoopVariables":                       27.62,
		"TestSupplyChainTextOnlySourcesDoNotWidenTheTrigger":               10.99,
		"TestTrustedReleaseFixtureCoverageAdditionIsExact":                 5.51,
		"TestWebFlowMatrixWorkflowRejectsCoverageRegression":               1.75,
		"TestWindowsAppTestsAdditionIsExact":                               1.8,
		"TestWindowsVetAdditionIsExact":                                    3.65,
	},
}
