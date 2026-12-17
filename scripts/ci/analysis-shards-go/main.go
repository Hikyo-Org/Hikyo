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
