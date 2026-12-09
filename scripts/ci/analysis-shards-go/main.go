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
const raceWeightsSource = "ci-dev run 48033472786 on dev 04bba3db3 (2026-12-08)"

// racePackageSeconds holds package-level JSON elapsed, summed across all
// race-timings artifacts of raceWeightsSource.
// Parent package events and top-level target events are separate measurements;
// subtest elapsed is never added to either. Unobserved prior package estimates
// remain available; unlisted packages weigh one second plus process startup.
var racePackageSeconds = map[string]float64{
	"api":                                  445.111,
	"api/apigen":                           0.0,
	"api/omitzero":                         1.816,
	"cmd/bench-scan":                       1.017,
	"cmd/hikyo":                            1.208,
	"cmd/hikyo-receiver-example":           1.087,
	"internal/adapter":                     1.051,
	"internal/adapter/awssm":               2.319,
	"internal/adapter/awssm/awssmtest":     1.038,
	"internal/adapter/cloudflare":          1.046,
	"internal/adapter/encryptedwebhook":    4.141,
	"internal/adapter/forgejo":             1.232,
	"internal/adapter/githubactions":       3.273,
	"internal/adapter/gitlab":              1.244,
	"internal/adapter/sealedwebhook":       3.249,
	"internal/adapter/vaultkv":             1.297,
	"internal/admission":                   2.063,
	"internal/app":                         7984.18,
	"internal/audit":                       1.049,
	"internal/auditexport":                 1.24,
	"internal/authz":                       1.277,
	"internal/authz/gen":                   3.967,
	"internal/backupreceipt":               1.601,
	"internal/bench":                       1.042,
	"internal/boundary":                    5.233,
	"internal/bridgerevocation":            5.094,
	"internal/buildcompat":                 1.073,
	"internal/cli":                         17.453,
	"internal/clientauth":                  1.039,
	"internal/clienterr":                   0.0,
	"internal/clienttrust":                 1.419,
	"internal/compose":                     10.881,
	"internal/config":                      4.349,
	"internal/configrollout":               19.182,
	"internal/conformance":                 314.921,
	"internal/console":                     1.016,
	"internal/crypto":                      3.714,
	"internal/crypto/backup":               30.179,
	"internal/crypto/sealedhook":           8.523,
	"internal/crypto/webhookenvelope":      9.091,
	"internal/definitions":                 1.178,
	"internal/delivery":                    1.016,
	"internal/deliverytarget":              2.985,
	"internal/devupgrade":                  3.535,
	"internal/diagnostics":                 1.017,
	"internal/disclose":                    1.027,
	"internal/domain":                      1.459,
	"internal/dotenv":                      1.059,
	"internal/dynamic":                     1.013,
	"internal/dynamic/postgres":            1.014,
	"internal/encryptedreceiver":           1.042,
	"internal/federationhttp":              1.3,
	"internal/filedurability":              0.0,
	"internal/filesync":                    1.875,
	"internal/freetext":                    0.0,
	"internal/hostupgrade":                 1.018,
	"internal/importer":                    19.792,
	"internal/jsonwire":                    1.019,
	"internal/jwkssource":                  1.062,
	"internal/lint/cmd/lintvet":            0.0,
	"internal/localsocket":                 1.019,
	"internal/mail":                        1.418,
	"internal/mailtest":                    1.041,
	"internal/mailtest/cmd":                0.0,
	"internal/mcpserver":                   6.559,
	"internal/modroot":                     1.017,
	"internal/multicall":                   0.0,
	"internal/netpolicy":                   1.017,
	"internal/oauth2rp":                    1.045,
	"internal/oidcfed":                     1.485,
	"internal/oidcrp":                      13.661,
	"internal/oidctest":                    1.127,
	"internal/oidctest/cmd":                0.0,
	"internal/operation":                   1.021,
	"internal/operator":                    12.36,
	"internal/operator/api/v1alpha1":       21.824,
	"internal/operator/client":             1.566,
	"internal/pairing":                     1.033,
	"internal/parameters":                  1.039,
	"internal/pathutil":                    1.018,
	"internal/pki":                         16.302,
	"internal/recoverybridge":              2.488,
	"internal/releaseidentity":             1.014,
	"internal/releasetrust":                100.525,
	"internal/releasetrust/testfixture":    0.0,
	"internal/remotefetch":                 1.284,
	"internal/repscan":                     1.751,
	"internal/runtimeconfig":               1.155,
	"internal/samlsp":                      1.988,
	"internal/samltest":                    0.0,
	"internal/scanning":                    1.038,
	"internal/scanning/bench":              1.011,
	"internal/scanning/corpus":             0.0,
	"internal/scanning/gen":                1.016,
	"internal/schema":                      1.208,
	"internal/scimproto":                   1.03,
	"internal/sealedreceiver":              1.049,
	"internal/securefile":                  1.11,
	"internal/securitydeployment":          17.164,
	"internal/securityfeed":                2.286,
	"internal/securitymaintenance":         3.0,
	"internal/securitystatus":              1.038,
	"internal/selfupdate":                  29.946,
	"internal/server":                      74.45,
	"internal/service":                     2606.455,
	"internal/sshca":                       5.416,
	"internal/storagehealth":               1.343,
	"internal/store":                       3406.937,
	"internal/store/auditrow":              1.014,
	"internal/store/authn":                 1.017,
	"internal/store/keyring":               0.0,
	"internal/store/migrate":               537.798,
	"internal/store/pggen":                 0.001,
	"internal/store/sqlitegen":             0.0,
	"internal/store/tx":                    39.795,
	"internal/store/upgrade":               638.474,
	"internal/testutil/fixtureref":         1.211,
	"internal/testutil/reflectx":           0.0,
	"internal/testutil/sealfixture":        0.0,
	"internal/testutil/socketdir":          1.013,
	"internal/tlspolicy":                   6.607,
	"internal/tlstest":                     0.0,
	"internal/transit":                     1.06,
	"internal/transit/transittest":         0.0,
	"internal/updatecheck":                 4.555,
	"internal/updater":                     1.598,
	"internal/upgradeassembly":             1.202,
	"internal/upgradebundle":               1.724,
	"internal/upgradebundle/testfixture":   0.0,
	"internal/upgradecompat":               11.677,
	"internal/upgradecustody":              555.15,
	"internal/upgradegate":                 2842.065,
	"internal/upgradegate/testfixture":     0.0,
	"internal/webauthnrp":                  1.041,
	"internal/webauthntest":                1.027,
	"internal/webui":                       0.0,
	"scripts/acceptance/github-contract":   2.106,
	"scripts/acceptance/mcp-fixture":       2.121,
	"scripts/ci":                           426.017,
	"scripts/ci/analysis-shards-go":        32.719,
	"scripts/ci/api-freeze-guard":          0.0,
	"scripts/ci/benchmark":                 4.659,
	"scripts/ci/chartdoctor":               3.221,
	"scripts/ci/chartfixture":              1.085,
	"scripts/ci/checksuites":               1.039,
	"scripts/ci/codspeed-budget":           0.0,
	"scripts/ci/codspeed-verify":           1.049,
	"scripts/ci/feedback-reuse-size":       1.022,
	"scripts/ci/host-upgrade-helper":       0.0,
	"scripts/ci/hybridget":                 1.041,
	"scripts/ci/mcp-conformance-server":    0.0,
	"scripts/ci/networkpolicyfixture":      1.011,
	"scripts/ci/pr-benchmark-control":      0.0,
	"scripts/ci/pr-gate":                   56.613,
	"scripts/ci/prepare-lint-cache":        1.054,
	"scripts/ci/qualification":             10.526,
	"scripts/ci/queue-report":              1.824,
	"scripts/ci/registryfixture":           0.0,
	"scripts/ci/retire-runs":               1.106,
	"scripts/ci/securitycomposerehearsal":  1.084,
	"scripts/ci/source-proof":              3.258,
	"scripts/ci/unattendedfixture":         1.065,
	"scripts/ci/unattendedfixture/inspect": 0.0,
	"scripts/ci/workflow-lint":             1.029,
	"scripts/mcp-production-client":        1.104,
	"scripts/mcp-public-smoke":             1.275,
	"scripts/operator-floor":               2.257,
	"scripts/ops-floor":                    1.045,
	"scripts/release":                      1.322,
	"scripts/release/assemble-upgrade":     230.216,
	"scripts/release/compatibility":        0.0,
	"scripts/release/embed-compatibility":  38.336,
	"scripts/release/nightly":              1.42,
	"scripts/release/recovery-bridge":      0.0,
	"scripts/release/stable":               15.458,
	"scripts/security/alert-route":         1.662,
	"scripts/security/artifact-harness":    1.663,
	"scripts/security/release-evidence":    1.088,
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
// load is not repeated across processes. Updating these estimates changes
// placement only, never the target union or DB scheduling.
var raceTargetSeconds = map[string]map[string]float64{
	"internal/app": {
		"TestAbsentRevocationListFallsBackToExpiryWithAWarning":                           46.32,
		"TestActivatingStrictClosesClassicalKeepAliveAndServesOnlyHybrid":                 19.33,
		"TestActualDefaultDevCLIStartsAndRestarts":                                        263.71,
		"TestAdminAuthRefusesUnverifiedLegacySchema":                                      23.83,
		"TestAdminAuthResourceOwnership":                                                  40.32,
		"TestAdminAuthWarnsWhenRootRotationPending":                                       19.96,
		"TestAdminCreateAdoptsRunningServerSeedInsteadOfCommandDefaults":                  21.32,
		"TestAdminCreateRequiresFreshServerSeed":                                          27.07,
		"TestAdoptedProfileOutranksAndWarnsAboutADifferingBootstrapValue":                 19.88,
		"TestAutomaticCustodyPolicySeamOnRealSources":                                     56.29,
		"TestAutomaticPrewriteRetryMeasuresRealSQLiteAndRestoreProof":                     37.26,
		"TestAutomaticResumeKeepsTheJournaledRouteAfterNotAfter":                          46.61,
		"TestAutomaticUpgradePackagedNightlyRoute":                                        257.32,
		"TestAutomaticUpgradeRevocationProxyIsTheHostFiles":                               1.1,
		"TestBackupExportJobRecordsFailureLoudlyWithoutPlaintext":                         18.89,
		"TestBackupExportJobRunsOnceThenGatesOnTheInterval":                               19.65,
		"TestBackupPruneJobRemovesOnlyAgedArchives":                                       19.78,
		"TestBackupRestoreDiagnosticsLevels":                                              52.57,
		"TestBootLogsEffectiveSQLitePoolSizes":                                            24.28,
		"TestBootResourceOwnershipOnFailure":                                              89.68,
		"TestBootSuccessTransfersResourceOwnershipToServer":                               23.82,
		"TestBootWarmsOpenAPIBeforeListening":                                             22.08,
		"TestBootWithRootKeyFileAndWrongKeyRefused":                                       26.21,
		"TestBootWithStrictProfileServesOnlyHybridPeers":                                  18.92,
		"TestBootstrapDeploymentBootSeedsSelectorsAndKeepsPendingRepairFenced":            15.38,
		"TestBootstrapDeploymentDatabaseProofPrecedesSignedSubmitAndTransport":            1.62,
		"TestBootstrapDeploymentEnrollmentPinsStandaloneNode":                             16.54,
		"TestBootstrapDeploymentRefusesEveryOperationOnAPreRolloverRow":                   44.21,
		"TestBootstrapDeploymentRefusesSignerThatIsNotTheEnrolledKey":                     24.65,
		"TestBootstrapDeploymentRejectsReplacedAliasAndExpiredPrivateProof":               2.97,
		"TestBootstrapDeploymentRenewalPreservesCommittedAuthorityAfterRestart":           22.13,
		"TestBootstrapDeploymentRootPrepareIsSealedButNotPersisted":                       16.58,
		"TestBootstrapDeploymentStrictProfileSignsEveryDecisionAndRefusesOldRegime":       24.77,
		"TestBootstrapInitialHASourceCarriesUnchangedCorrespondenceAndReproof":            3.79,
		"TestBootstrapSingletonTopologyRequiresActualPrerequisites":                       20.78,
		"TestCandidateConfigurationFailureKeepsRestoreRequired":                           96.46,
		"TestCandidateHealthChecksEnrolledNextRootWithoutProvider":                        24.53,
		"TestCompatRolloutAuthorityIsAudited":                                             18.63,
		"TestConfiguredEvidenceIsLoggedAtActivationNotPreparation":                        23.88,
		"TestCoordinatorFollowsTheRouteItSaved":                                           41.98,
		"TestCustodyBackupPolicyAgainstRealVault":                                         3.1,
		"TestDevBootGeneratesAndReusesRootKey":                                            22.84,
		"TestDevBootSeparatesPublicAndOperationalRoutes":                                  15.69,
		"TestDevelopmentControlsCannotChangeDeploymentTrustContext":                       24.07,
		"TestDevelopmentNodeControlsChangeActualRuntimeAfterActivation":                   22.19,
		"TestDevelopmentProviderPreservesRemoteStateAcrossOrdinaryReloadAndRefusesSwitch": 20.21,
		"TestDevelopmentProviderSwitchRechecksConfigurationAfterPreparation":              16.11,
		"TestEmailInvitationFailureCountedAcrossActivation":                               19.44,
		"TestEnrolledSourceLoaderAcceptsOnlyExplicitSingletonHAIdentity":                  20.51,
		"TestEnrolledUpgradeWithTheCheckOffStillRefusesAStoredRevocation":                 34.91,
		"TestEscrowLocalCLIUsesAdmittedCurrentHierarchy":                                  18.61,
		"TestExplicitMigrateThenBootWithoutAutoMigrate":                                   23.92,
		"TestFreshBootstrapOriginAuthoritySurvivesBoot":                                   49.57,
		"TestGuardedBundleRefusesARevokedBridgeAndBackupCodeUsesNothingElse":              26.98,
		"TestInstallDefaultLeavesPlaintextListenerServing":                                18.29,
		"TestInstallDefaultTLSProfile":                                                    18.19,
		"TestLegacyDrillFixtureRefusesCLILoginEvidence":                                   36.8,
		"TestLegacyDrillFixtureRefusesPendingAuthenticationEvidence":                      26.59,
		"TestLegacyDrillFixtureRefusesProjectCapacityEvidence":                            41.41,
		"TestLiveSnapshotFloorUsesTheRowAndZeroOnlyWhenAbsent":                            48.28,
		"TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown":                         21.44,
		"TestMigrateDiagnosticsLevelsAndNoOp":                                             82.43,
		"TestMigrateNeedsNoRootKey":                                                       18.06,
		"TestMigrationRefusesUnverifiedExistingSchemaBeforeWrites":                        46.93,
		"TestNativeEnrollmentDoesNotAdoptAnExistingInstanceIntoAnUnboundVault":            16.16,
		"TestNativeEnrollmentFailureBeforeThePinLeavesNoPin":                              49.89,
		"TestNativeEnrollmentFreshHostCreatesBoundVaultAndPin":                            29.08,
		"TestNativeEnrollmentIsIdempotent":                                                42.03,
		"TestNativeEnrollmentLeavesAnUnfinishedHostUpgradeAlone":                          47.37,
		"TestNativeEnrollmentRefusesVaultBoundToAnotherInstance":                          43.1,
		"TestNativeEnrollmentResumesAfterFailedFirstBoot":                                 28.14,
		"TestNativeEnrollmentResumesAnInterruptedMigrate":                                 74.1,
		"TestNativeEnrollmentStartsServiceLeftUnhealthyByAnInterruptedBoot":               24.41,
		"TestNativeRollbackRefusesAnythingButTheSnapshotsOwnRows":                         225.02,
		"TestNativeRollbackReleasesAnUntouchedSourceUnderALaggingJournal":                 55.82,
		"TestNativeRollbackRestoresTheHealthySourceAndNothingElse":                        26.8,
		"TestNativeRollbackResumesFromRollingBack":                                        48.53,
		"TestNativeRollbackRunsTheHookBeforeTheSourceAcceptsTheJournal":                   47.55,
		"TestNativeRollbackStartsATargetPastItsFinalGateAgain":                            318.47,
		"TestNativeTLSBootServesHTTPSAndKeepsOpsPlaintext":                                13.03,
		"TestNewAdmissionDiscoveryRefusesARevokedBridge":                                  46.23,
		"TestNextRootLiveSelectionKeepsRotationSeparate":                                  22.95,
		"TestNextRootPreparationRejectsUnavailableSources":                                65.3,
		"TestNextRootSeedRequiresExactEnrolledProjection":                                 14.56,
		"TestNodeRuntimeCancelledActivationReleasesNewListener":                           23.88,
		"TestNodeRuntimeImportsTLSFilesOnce":                                              18.37,
		"TestNodeRuntimeInstallsIndependentCapacityAndPolicy":                             16.87,
		"TestNodeRuntimeListenerFailureKeepsOldGraphAndReleasesReservation":               12.85,
		"TestNodeRuntimeListenerMoveDrainsOldHTTPResponse":                                18.93,
		"TestNodeRuntimeManagedRestartDoesNotReadDeletedTLSFiles":                         17.69,
		"TestNodeRuntimeMissingHANodeBootsOnlyAdministrativeRecovery":                     2.73,
		"TestNodeRuntimePostgresPoolAppliesWithoutReplacingIdentity":                      1.46,
		"TestNodeRuntimeReservesMovesAndSwapsListeners":                                   13.05,
		"TestNodeRuntimeScheduledBackupUsesInstalledDestination":                          25.21,
		"TestNodeRuntimeTLSRotationAndPlaintextTransition":                                19.2,
		"TestOperationalListenerFailureStopsWholeLifecycle":                               14.28,
		"TestOrdinaryBackupPublicAdmissionAndDataOnlyRestore":                             51.01,
		"TestOwnerRuntimeActivationFailureResumesAdministrativeGraph":                     22.48,
		"TestOwnerRuntimeCanceledSQLiteSettlementCleanupWithoutRollbackHook":              23.91,
		"TestOwnerRuntimeDrainsRequestsBeforeInstalling":                                  20.97,
		"TestOwnerRuntimeFailedTargetFencesBusinessAndPreservesHTTPRepair":                22.57,
		"TestOwnerRuntimeInstallsHTTPAuthAndRetentionGraph":                               22.46,
		"TestOwnerRuntimeJoinsCanceledSQLiteSettlement":                                   17.28,
		"TestOwnerRuntimePreparationFailureAndMailOnlyKeepActiveGraph":                    25.18,
		"TestOwnerRuntimeRefusesPasswordCostChangeAfterCredentialEstablishment":           25.21,
		"TestOwnerRuntimeReloadsProjectKeyLimit":                                          26.93,
		"TestPassedFinalGateNeedsEveryCondition":                                          49.07,
		"TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives":                  14.67,
		"TestPostgresRestoreDestinationRefusesExpiredOwnerAndOccupiedTarget":              14.8,
		"TestProductionBackupCustodyRefusesBeforeDatabaseAdmission":                       23.1,
		"TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend":                                  18.12,
		"TestRealBootKeepsAdoptedStrictWhenTheNodeIsMissingFromTheNodeDocument":           39.57,
		"TestRecoveryCapabilityExpiresWithOwnerAndArchive":                                82.47,
		"TestRecoveryPostgresRollsBackWhenMigrationOwnerDies":                             4.14,
		"TestRecoveryTransactionsUseSchema65GrantProjection":                              47.79,
		"TestRecoveryTransactionsUseSchema87ContainmentFreeProjections":                   55.68,
		"TestRefusedBackupExportKeepsDueCheckError":                                       18.02,
		"TestRefusedBackupExportOnlyRecordsDueNonFencedFailures":                          19.5,
		"TestRefusedBackupExportRecordsFailure":                                           18.68,
		"TestReleaseCompatibilityMatchesActualBothEngineSchemas":                          32.79,
		"TestRestorePostgresRollsBackWhenMigrationOwnerDies":                              3.89,
		"TestRestoreRequiredRestartExposesOnlyOperationalHealth":                          24.59,
		"TestRestoreSchemaRechecksPreflightBeforeAnyGooseWrite":                           3.73,
		"TestRollbackJournaledLeavesAJournalTheSourceAccepts":                             35.18,
		"TestRollbackJournaledResumesFromRollingBack":                                     33.34,
		"TestRollbackPostgresRefusesWhileAnotherSessionIsConnected":                       6.93,
		"TestRollbackPreflightRefusesObjectsTheRoleDoesNotOwn":                            7.49,
		"TestRollbackReadFailuresAreNotPermission":                                        45.12,
		"TestRollbackRefusesAnArchiveFromAnotherRouteBeforePublishing":                    47.66,
		"TestRollbackRefusesAnythingButTheFencedSnapshotsOwnRows":                         170.26,
		"TestRollbackRestoredRowIsCheckedByDeploymentKind":                                97.61,
		"TestRollbackRestoresTheFencedSnapshotAndNothingElse":                             58.08,
		"TestRollbackSecurityImageReportsATargetPastItsFinalGate":                         404.97,
		"TestRotationSweepErrorsCarryTheirStage":                                          22.22,
		"TestRotationWorkerIsWiredAndStartedByTheGeneration":                              18.29,
		"TestRotationWorkerStopsWithItsContext":                                           23.9,
		"TestRouteDerivationsForAdmissionResumeAndRollback":                               40.24,
		"TestSchedulerHAThreeNodesOnePostgres":                                            1.57,
		"TestSchemaAheadOfBinaryRefusesToServe":                                           23.99,
		"TestSecurityMaintenanceAuthenticatedFeedAppliesPackagedRoute":                    276.42,
		"TestSecurityRollbackRouteCheckIgnoresExpiryAndRevocation":                        47.16,
		"TestServeCancellationStopsBothListeners":                                         26.1,
		"TestServeWithReadySignalsOnlyAfterHTTPServingStarts":                             26.03,
		"TestServerDiagnosticsDoNotClaimSuccessAfterListenerFailure":                      23.85,
		"TestServerDiagnosticsLevelsAndReadiness":                                         95.16,
		"TestSingletonHARestoreBootRetainsCoordinationThroughSourceRepair":                9.35,
		"TestSingletonReplacementBootUsesActualHAMode":                                    4.83,
		"TestUnattendedCredentialSealedRepeatedChildReads":                                1.13,
		"TestUnattendedPackagedEnrollmentUpgradeAndIntermediateCredential":                362.32,
		"TestUnattendedPreparingJournalRefusesAnotherRouteBeforeTheGate":                  83.58,
		"TestUnattendedRootCustodyFollowsEnrollment":                                      30.57,
		"TestUnattendedScratchPreservesUnownedDataAndReusesOwnedSchema":                   3.04,
		"TestUpgradeDrillActualBothEngineRecoveryAndConfigOnlyEscrow":                     104.94,
		"TestUpgradeDrillAppliedLedgerKeepsSourceAuthorityAndRotatesScratch":              33.73,
		"TestUpgradeDrillAutoCredentialScopeOnlyWhenOnlyTheProtectedOrganisationExists":   142.9,
		"TestUpgradeDrillAutoSelectionRefusesLostGrantAuthority":                          45.58,
		"TestUpgradeDrillAutoSelectionSkipsUnusableScopeBeforeCommit":                     171.86,
		"TestUpgradeDrillAutoWithoutCredentialScopeNeedsNoStoredSecret":                   158.85,
		"TestUpgradeDrillAutomaticallyProvesExistingCredentialAuthority":                  101.08,
		"TestUpgradeDrillDiagnosticsLevels":                                               110.25,
		"TestUpgradeDrillHybridBothEngineRecovery":                                        99.84,
		"TestUpgradeDrillHybridRefusesCustodyMismatch":                                    128.97,
		"TestUpgradeDrillManualSelectionStillRequiredByDefault":                           46.67,
		"TestUpgradeDrillRefusesMissingOrWrongPrivateCustody":                             190.27,
		"TestUpgradeExportAndDrillRefuseARevokedBridge":                                   48.15,
		"TestUpgradeExportDiagnosticsPreserveJSON":                                        97.91,
		"TestVerifiedMigrateSkipsBackupOnHealthyRestart":                                  24.1,
	},
	"internal/service": {
		"TestAdapterAddTargetRefusesObsoleteProviderVerification":                      15.16,
		"TestAdapterAdoptFinalWriteRechecksLiveAuthority":                              20.0,
		"TestAdapterCeremonyErrorClassification":                                       1.79,
		"TestAdapterConfigureFinalWriteRechecksAfterProviderResponse":                  26.38,
		"TestAdapterConfigureFinalWriteRechecksTemporaryReveal":                        14.36,
		"TestAdapterCreateAndAddTargetRefuseBeforeCredentialOrProviderWithoutCeremony": 1.2,
		"TestAdapterCreateAtomicallyBootstrapsCredentialAndFirstTarget":                23.8,
		"TestAdapterCreateCeremonyRechecksAfterWriterAcquisition":                      18.68,
		"TestAdapterMoveRecoveryRechecksAfterWriterAcquisition":                        27.42,
		"TestAdapterObservationFinalWriteRechecksAfterWriterAcquisition":               20.12,
		"TestAdapterOriginMoveKeepsOldRouteAndCredentialThroughScrubBarrier":           1.03,
		"TestAdapterProviderFenceRetryRechecksSecurityClock":                           13.92,
		"TestAdapterProviderGateUsesSecurityClock":                                     24.19,
		"TestAdapterTargetAddAuditsTransactionAuthorityTransition":                     22.16,
		"TestAdapterTargetAddRefusesDestinationEffectiveNameCollisionAtomically":       19.0,
		"TestAdapterTargetInPlaceClassificationAndReplacementConverge":                 1.52,
		"TestAdapterTargetMoveDeadCredentialReleasesOldCustodyThenActivates":           23.93,
		"TestAdoptionBindingRechecksSeedFreshnessWithCurrentDatabaseClock":             14.84,
		"TestBackupPruneCancellationHoldsDirectoryUntilUnlinkReturns":                  26.46,
		"TestBackupRetentionCeilingAndRecovery":                                        16.73,
		"TestBackupRetentionFailuresPersist":                                           61.69,
		"TestBackupRetentionUncertaintyPreservesCandidates":                            127.94,
		"TestBuildCurrentStatePresenceEquivalence":                                     1.66,
		"TestCLIReauthHandoffSchemaAdmitsEveryServicePair":                             9.055,
		"TestCommittedDeploymentCarriesStrictEnvelopeAcrossRenewalBothEngines":         20.948,
		"TestCommittedDeploymentRenewsUnseenSubmitAndRestoreWithoutNewMFA":             13.728,
		"TestDeliveryPollWork": 27.83,
		"TestDeploymentRenewalRejectsChangedDecisionAndStaleRow":                       14.22,
		"TestDeveloperMintBusinessRefusalsRemainAuditedAfterRollback":                  2.42,
		"TestDeveloperPolicyClampOnlyCountsLiveCredentials":                            2.06,
		"TestDiagnosticsReportListenerTLSProfile":                                      21.86,
		"TestEmailInvitationDispatchOutcomes":                                          25.96,
		"TestExportDirectorySyncFailurePreservesPublishedArtifact":                     92.45,
		"TestExportSyncsDirectoryAncestryWithoutOverwriting":                           15.09,
		"TestFillPageDensePaging":                                                      1.35,
		"TestGitLabAdapterPersistsTransportPolicyScopeAndFlags":                        1.2,
		"TestHostAdoptionPreservesLargeMailAndTLSSeed":                                 9.013,
		"TestHostAdoptionReadsFreshServerSeedWithoutEvaluatingCommandDefaults":         7.955,
		"TestHostAdoptionRechecksStandaloneDiscoveryBeforeBinding":                     10.185,
		"TestIncidentAdapterWorkRefusalBlocksClose":                                    1.08,
		"TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation":                 23.64,
		"TestInstanceMailOutcomeSurvivesActorRevocationBothEngines":                    20.79,
		"TestInstanceMailTestConcurrentRefusalBothEngines":                             25.35,
		"TestInstanceMailTestRequiresProofAndBoundsRateBothEngines":                    22.81,
		"TestInstanceMailTestUsesTLSSinkAndDurableOutcomeBothEngines":                  83.54,
		"TestOpenJobAcrossAReEnrollmentStaysOpenAndClearsTheRuntime":                   16.177,
		"TestPendingDraftViewEvaluatesTheTrimmedValue":                                 6.258,
		"TestPreparationExportUsesLiveSessionWithoutRuntimeAdmission":                  8.07,
		"TestPreparedPublisherPreservesOrdinaryPassphraseBackup":                       29.44,
		"TestPreparedServiceFixtureStillRequiresAuthenticAdmission":                    1.19,
		"TestProveValuesReadable":                                                      22.47,
		"TestPruneLoopStopsAfterFirstFailedUnlink":                                     19.9,
		"TestPruneSweepsDeadExportDebris":                                              13.86,
		"TestPublishTrimsAPaddedPendingMailPassword":                                   7.855,
		"TestRecordBackupRefusesChangedCiphertext":                                     14.96,
		"TestRestoreOfAPaddedRevisionMatchingLiveStagesNothing":                        8.42,
		"TestRootRotationAnonymousDoesNotExposeWrapperState":                           23.71,
		"TestRootRotationAnonymousOutcomeDoesNotExposeConfigurationOrPhase":            13.52,
		"TestRootRotationBudgetRefusesBeforeLockAndRootSource":                         19.0,
		"TestRootRotationPreflightRefusesBeforeLockOrRootSource":                       19.15,
		"TestRootRotationReauthorizesAfterRootSourceRead":                              13.06,
		"TestRoutingPreflightHoldsOrgSlotBeforeProviderWork":                           1.14,
		"TestRoutingPreflightRefusalsConsumeAdapterBudget":                             1.61,
		"TestSchemaPublishStorageChecksEverySnapshotAndRollsBack":                      26.15,
		"TestSecurityMaintenanceReadAuthorizesLikeUpdateStatusAndAuditsTheRead":        22.84,
		"TestSelfConfigApplyAuditsTLSDowngrade":                                        72.395,
		"TestSelfConfigApplyRetryReturnsOriginalJobAfterCollection":                    14.993,
		"TestSelfConfigBootstrapLoadsItsPublishedConfiguration":                        13.513,
		"TestSelfConfigCaptureKeepsTheCauseOfAFailedMetadataRead":                      4.045,
		"TestSelfConfigCaptureMarksPublicationPendingOnlyDuringActivation":             18.75,
		"TestSelfConfigDeploymentCommitsBeforeSendingAndRequiresApplicationAck":        8.933,
		"TestSelfConfigDeploymentConcurrentFinalizeInvalidatesPreparedRoot":            9.685,
		"TestSelfConfigDeploymentRestoreAllowsRepairThenAnotherRollout":                10.79,
		"TestSelfConfigDeploymentRestoreRequiresExactMFAAndJournalsBeforeSending":      16.18,
		"TestSelfConfigDeploymentRootPersistenceRequiresExactMFA":                      62.648,
		"TestSelfConfigExistingInstanceAdoptionIsExplicitAndDurable":                   8.375,
		"TestSelfConfigExpiredApplyRetryDoesNotRestartPreparation":                     15.903,
		"TestSelfConfigHARefusesStaleTrafficAndConvergesAfterActorRevocation":          1.538,
		"TestSelfConfigHostRecoveryNeedsQuiescenceAndRejectsNetwork":                   6.768,
		"TestSelfConfigIndependentOwnersKeepSeparateProjectsAndRuntime":                19.103,
		"TestSelfConfigInstallerActivationFailureFencesAndRetriesCommittedTarget":      14.248,
		"TestSelfConfigInstallerDisposesAbortedCandidateWithoutReplacement":            16.142,
		"TestSelfConfigInstallerDisposesAbortedSupersededAndShutdownCandidates":        16.588,
		"TestSelfConfigInstallerFailedTargetCanBeRepaired":                             16.073,
		"TestSelfConfigInstallerPreparationFailureAbortsBeforeTargetCommit":            14.095,
		"TestSelfConfigInstallerRetainsPreparationAndAcknowledgesOnlyAfterActivation":  8.63,
		"TestSelfConfigInvalidMailPublishRetainsActiveConfiguration":                   6.28,
		"TestSelfConfigInvalidOwnerValuePublishNamesTheKey":                            14.438,
		"TestSelfConfigInvalidSecretOwnerValuePublishNamesKeyOnly":                     11.008,
		"TestSelfConfigKeysAreShownInReleaseFolders":                                   15.263,
		"TestSelfConfigNextRootSelectorNeedsExactApply":                                16.575,
		"TestSelfConfigNodeSeedAdoptionImportsEncryptedLocalInputs":                    15.978,
		"TestSelfConfigNodeSeedChangeInvalidatesReviewedAdoption":                      4.783,
		"TestSelfConfigNormalKeyRotationPreservesRuntimeSnapshots":                     8.015,
		"TestSelfConfigOriginApplyRefusesRetiringPasskeyHostname":                      9.68,
		"TestSelfConfigOriginRecovery":                                                 86.785,
		"TestSelfConfigOriginReviewLoadsRetainedOriginWithoutActiveGraph":              10.158,
		"TestSelfConfigPublishNeedsExplicitReauthenticatedApply":                       15.528,
		"TestSelfConfigRepairScopeRequiresMFAInstanceAdminAndExactHierarchy":           9.173,
		"TestSelfConfigResolveRuntimeBundleDoesNotAcknowledgeOrAcceptNetworkAuthority": 15.568,
		"TestSelfConfigRestoreRequiresConfirmationBoundIntoReauthentication":           13.413,
		"TestSelfConfigRootFinalizationWaitsForRestoredRolloutRepair":                  16.045,
		"TestSelfConfigSingletonTopologyFencesOldIdentityAcrossOrdinaryApply":          12.59,
		"TestSelfConfigSingletonTopologyRestoreRequiresFreshRepair":                    17.065,
		"TestSelfConfigSuspensionKeepsRecoveryInterfaceAvailable":                      7.373,
		"TestSelfConfigTestMailChargesFivePerPrincipalPerHour":                         14.645,
		"TestSelfConfigTestMailRecordsOutcomeAfterActorRevocation":                     9.345,
		"TestSelfConfigTopologySurvivesSourceRestoreAndOrdinaryRepair":                 23.848,
		"TestSelfConfigTrimsAStagedMailPassword":                                       5.383,
		"TestSelfConfigUpgradeDeploymentRequiresExactMFAAndApplicationAck":             9.768,
		"TestSessionCompletionCreatesFactorParity":                                     12.75,
		"TestSessionCompletionPublishesOnlyCommittedAttemptTokens":                     36.7,
		"TestSessionCompletionRotationPreservesProjectionAndReplacesFactors":           13.28,
		"TestTLSDowngradeCause":                                                        8.59,
		"TestUpdateOutcomeReconcilesWithoutRequestingSession":                          23.31,
		"TestUpdateOutcomeRetryAfterAcknowledgementFailureIsIdempotent":                23.19,
		"TestUpdateRequestRefusesAndAuditsWithoutHelperContact":                        18.13,
		"TestUpdateRequestRequiresRecentHumanAuthenticationBeforeHelperContact":        22.82,
	},
	"internal/store": {
		"TestAWSMovesRefuseCrossKindCaseFoldedPendingClaim":                 22.68,
		"TestAWSSharedKindAdoptionPostgres":                                 4.47,
		"TestAWSSharedKindAdoptionSQLite":                                   38.12,
		"TestAdapterAdoptionClearsExpiredProviderFence":                     22.59,
		"TestAdapterAdoptionLedgerCollisionIsConflictPostgres":              1.92,
		"TestAdapterAdoptionLedgerCollisionIsConflictSQLite":                24.53,
		"TestAdapterAdoptionProvenancePostgres":                             2.79,
		"TestAdapterAdoptionProvenanceSQLite":                               25.08,
		"TestAdapterAdoptionRefusesStaleArtifactAndLiveProviderFence":       71.28,
		"TestAdapterAttemptsRecordRevisionErrorClassAndAttention":           24.75,
		"TestAdapterClaimDueReplaysExpiredLeaseOnly":                        26.62,
		"TestAdapterClaimDueSingleFlightsTargetAndCapsOrganizationAtFour":   22.62,
		"TestAdapterClaimSettlesCrashWindowAsUnknownOutcome":                24.73,
		"TestAdapterConcurrentAdoptionHasOneWinner":                         23.92,
		"TestAdapterConfigurationWriterAuthorityPostgres":                   2.49,
		"TestAdapterConfigurationWriterAuthoritySQLite":                     25.53,
		"TestAdapterConflictInsertIdempotentAcrossRetries":                  24.49,
		"TestAdapterConflictsHideStaleGeneration":                           24.24,
		"TestAdapterDeadCredentialScrubTerminatesAndEnumeratesOrphans":      35.28,
		"TestAdapterEnqueueClearsExpiredProviderWriteFence":                 24.83,
		"TestAdapterEnqueueRefusesAtPerTargetQueueDepth":                    24.56,
		"TestAdapterEnqueueSupersedesAndBumpsGenerationAtomically":          22.05,
		"TestAdapterEnqueueWaitsForProviderWriteFence":                      28.24,
		"TestAdapterFinishJobRequiresExactLeaseAndGeneration":               24.24,
		"TestAdapterFinishPreservesConcurrentReleasedCustody":               24.67,
		"TestAdapterGateRechecksAuthorityAndGeneration":                     23.49,
		"TestAdapterJournalCommitsIntentOutcomeAndLedgerAtomically":         20.6,
		"TestAdapterJournalFinishesUnsentIntentBeforeAuthorityAbort":        19.84,
		"TestAdapterJournalFinishesUnsentIntentBeforeGenerationAbort":       24.4,
		"TestAdapterJournalPUTNotFoundEndsEffectBeforeFreshCreateRetry":     20.53,
		"TestAdapterJournalPersistsOwnedMissingAndAuditFinding":             24.75,
		"TestAdapterJournalRefusesOwnedMissingCompletionAfterRelease":       24.6,
		"TestAdapterJournalRejectsTerminalWriteAfterLeaseLoss":              27.13,
		"TestAdapterJournalRejectsZeroCompletionWithoutDeletingLedger":      25.9,
		"TestAdapterJournalReleasedStateRetainsLedgerRow":                   24.16,
		"TestAdapterOriginReusableAfterTombstonePostgres":                   2.54,
		"TestAdapterOriginReusableAfterTombstoneSQLite":                     24.73,
		"TestAdapterPauseBlocksClaimsKeepsLedgerAndResumeCatchesUp":         24.44,
		"TestAdapterPlanArtifactAdoptionIsBoundAndAtomic":                   24.1,
		"TestAdapterProviderSwitchRefusesExistingOutboxAndConfiguration":    23.64,
		"TestAdapterProviderSwitchRequiresHostContext":                      22.83,
		"TestAdapterReserveRebindsReleasedHistoryToActivatedRoute":          16.58,
		"TestAdapterScrubLoadsLastTrustedSourceRevision":                    32.32,
		"TestAdapterStaleWorkerIsFencedAfterReclaim":                        24.51,
		"TestAdapterStampsCompareLexicallyAcrossBridges":                    22.74,
		"TestAdapterSuccessPersistsProviderWarnings":                        23.75,
		"TestAdapterTargetKeysAndHealthCounts":                              24.3,
		"TestAdapterTargetSurfacesPossibleCaptureWithoutClaimingOwnership":  24.64,
		"TestAuditCommitSeqAssignmentTakesNoCommitSeqIndexSIReadLock":       47.97,
		"TestCanonicalOriginAdoptionPostgres":                               28.58,
		"TestCanonicalOriginAdoptionSQLite":                                 237.85,
		"TestCloudflareTargetsPostgres":                                     2.79,
		"TestCloudflareTargetsSQLite":                                       24.73,
		"TestConcurrentAWSOriginAdoptionPostgres":                           2.32,
		"TestConcurrentAWSOriginAdoptionSQLite":                             24.42,
		"TestConcurrentMoveAndAdapterDeletePostgres":                        11.02,
		"TestCoordinationClaimCommitFailurePreservesProvisionalFence":       2.29,
		"TestCoordinationPostgres":                                          2.96,
		"TestCoordinationRetriesSerializationFailureAtAdmissionGuard":       1.99,
		"TestCoordinationSQLite":                                            25.55,
		"TestCrashReservationReleaseIsGenerationFencedAndLeavesNoConflict":  37.46,
		"TestEveryDirectRuntimeFamilyRefusesMaintenanceAndOldGeneration":    20.41,
		"TestExportPostgresManifestUsesCopySnapshotDuringMigration":         2.9,
		"TestExportPostgresRetriesSerializationFailureAtAdmissionGuard":     2.02,
		"TestExportSQLiteManifestUsesArchivedSchemaDuringMigration":         24.59,
		"TestGitLabAdoptionScopePostgres":                                   5.59,
		"TestGitLabAdoptionScopeSQLite":                                     40.52,
		"TestKeyRotationInvariantsPostgres":                                 2.63,
		"TestKeyRotationInvariantsSQLite":                                   25.11,
		"TestMoveReplacementUnsentReservationsPostgres":                     21.19,
		"TestMoveReplacementUnsentReservationsSQLite":                       351.42,
		"TestOpenSQLiteCapsConnectionPools":                                 24.82,
		"TestOriginMoveEndpointIdentityPostgres":                            2.86,
		"TestOriginMoveEndpointIdentitySQLite":                              25.1,
		"TestPausedAdapterMovesPostgres":                                    15.85,
		"TestPausedAdapterMovesSQLite":                                      137.73,
		"TestPostgresPoolSessionsDropDeadClients":                           2.07,
		"TestPostgresSerializedAdmissionHoldsLockUntilSettlement":           5.98,
		"TestPostgresSourceProofBindsAliasAndExpires":                       2.58,
		"TestPostgresSourceProofRefusesRecoveryChange":                      2.57,
		"TestPostgresSourceProofRejectsClonedInstallation":                  3.12,
		"TestPostgresSourceProofRequiresRuntimePrivileges":                  4.8,
		"TestPostgresSourceProofSanitizesFailuresAndTimeout":                2.28,
		"TestPostgresTimestampsAreUTC":                                      3.75,
		"TestPreparedPostgresPoolConcurrentCoordination":                    2.81,
		"TestPreparedPostgresPoolDefaultsAndStaleCandidates":                5.29,
		"TestPreparedPostgresPoolFailuresDoNotPublish":                      2.77,
		"TestPreparedPostgresPoolPreservesTransactionsAndCoordination":      2.75,
		"TestPreparedPostgresPoolRefusesChangedAdmission":                   20.72,
		"TestPreparedPostgresPoolSQLitePolicy":                              32.49,
		"TestProviderMoveClaimsUseSecretSurfaceForConfig":                   41.04,
		"TestPublishedGenerationSupersedesWithoutStealingLiveProviderFence": 24.54,
		"TestReleasedAdoptionRecoveryPostgres":                              19.79,
		"TestReleasedAdoptionRecoverySQLite":                                175.22,
		"TestReservationReleaseCannotDropOwnedOrDispatchedCustody":          24.84,
		"TestRestoreSQLiteDirectoryDurabilityPreservesCommittedMutations":   35.24,
		"TestRuntimeOpenRequiresActualGateAndSQLiteReadsCannotWrite":        33.71,
		"TestRuntimeTransactionPanicReleasesHostExclusion":                  33.87,
		"TestSQLiteBeginFailuresReleaseOwnership":                           161.42,
		"TestSQLiteCanceledSettlementRetainsAdmission":                      38.21,
		"TestSQLiteCommitRefusesCallerCancellationBeforeSQLPropagation":     25.05,
		"TestSQLiteConcurrentSettlementJoinsNativeCommit":                   20.77,
		"TestSQLiteRuntimeReaderBlocksOtherProcessAndRejectsAliases":        26.65,
		"TestSQLiteSettlementPoolsAndErrors":                                24.27,
		"TestSQLiteSnapshotStatementsEndWithTheirTransaction":               68.1,
		"TestSelfConfigPostgres":                                            4.67,
		"TestSelfConfigSQLite":                                              26.09,
		"TestTeardownMoveRefusalPostgres":                                   12.76,
		"TestTeardownMoveRefusalSQLite":                                     89.25,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoveryPostgres":         2.79,
		"TestVaultCrashHoldAndVersionBoundOperatorRecoverySQLite":           23.83,
		"TestVaultCrossSurfaceAdoptionPostgres":                             10.99,
		"TestVaultCrossSurfaceAdoptionSQLite":                               101.43,
	},
	"internal/store/upgrade": {
		"TestBackupFenceDrainsRuntimeAndSurvivesCoordinatorRestart":           5.02,
		"TestBackupFenceOperatorRotationRequiresRecoveryAndDropsOldIntent":    4.92,
		"TestBackupFenceRejectsWrongProofAndRollsBackFailedPublication":       4.64,
		"TestBuildScratchSchemaSerializesEmptyCheckWithDDL":                   5.14,
		"TestCatalogRejectsUnknownObjectsBeyondTables":                        4.48,
		"TestDomainCatalogAndSourceInspectionShareExactFingerprint":           6.65,
		"TestFreshHierarchyIsAtomicAndCannotBeReinitialized":                  23.41,
		"TestFreshHierarchyRefusesPopulationAndLegacy":                        51.95,
		"TestFreshReconciliationOnlyBeforePopulation":                         5.8,
		"TestLegacyGenesisAndMigrationTamper":                                 5.68,
		"TestLegacyProposalNonceBootstrapIsAtomic":                            11.66,
		"TestManagedConfigurationMigrationBothDatabases":                      356.55,
		"TestMigrationProcessCrashAfterIndividualCommits":                     1.87,
		"TestMigrationResumeRejectsCorruptHistoryBeforeTargetEffects":         1.04,
		"TestPostgresNonTableCatalogDriftRefuses":                             3.59,
		"TestPostgresRollbackAsAnUnprivilegedRole":                            2.37,
		"TestReleaseBackupFenceRestoresOnlyAFrozenSourceAndNothingLater":      5.72,
		"TestRestoreControlSchemaIsExactEmptyAndTransactional":                5.3,
		"TestRestoreMutationFailureDoesNotPublishSQLite":                      21.23,
		"TestRuntimeAdmissionDrainsTransactionsAndNeverRefreshesOldAuthority": 5.65,
		"TestSQLiteCatalogExcludesOnlyReservedSQLitePrefix":                   4.45,
		"TestSQLiteCatalogIncludesForgedReservedTrigger":                      4.02,
		"TestSameArchiveRestoresNewIncarnationsBeforePublication":             37.04,
		"TestSameReleaseRecoveryRequiresNewProofAndNeverRunsMigrations":       5.18,
		"TestSnapshotRejectsAppliedHistoryDrift":                              5.59,
		"TestSourceInspectionChecksActualIdentityAndStrongestEpoch":           6.86,
		"TestUnknownSchemaRefusesWithoutControlEffects":                       29.31,
	},
	"internal/upgradegate": {
		"TestActualCLIMigrateBootRestart":                                                  180.72,
		"TestAuthenticatedBackupPreparationPinsFinalTargetAndRefusesMissingProof":          103.56,
		"TestBackupPreparationMaintenanceFindsTheBridgedSourceAmongSameIdentityCandidates": 53.05,
		"TestBridgedRouteHaltedPastTheBridgeResumesFromItsRouteSource":                     47.72,
		"TestExpiredBridgeAdmitsNoNewUpgradeAndPreparesNoBackup":                           67.74,
		"TestFreshGateInvalidTrustAndRootHaveNoDatastoreEffects":                           21.65,
		"TestFreshGatePersistsSchemaOnlyAndRefusesDifferentResume":                         62.83,
		"TestGateGoesOnWhenTheRouteCannotBeSaved":                                          37.36,
		"TestGatePopulatedProcessCrashRoutes":                                              574.72,
		"TestGateProcessCrashRestart":                                                      317.89,
		"TestGateResumesAlongTheRouteItSaved":                                              46.49,
		"TestGateSavesTheRouteItAdmitsAfterARestore":                                       67.18,
		"TestInFlightBridgedUpgradeResumesAfterNotAfterButNotWhenRevoked":                  68.6,
		"TestMaintenanceConfigurationFindsTheJournaledSourceAmongSameIdentityCandidates":   25.19,
		"TestOperatorHistoricalRestoreRequiresCurrentPinAndEscrow":                         45.45,
		"TestOperatorInstallationPinPersistsWithoutBackupEvidence":                         50.38,
		"TestOperatorRotationJournalCrashResume":                                           102.06,
		"TestOperatorRotationPriorKeyAndLocalEscrow":                                       53.89,
		"TestOperatorUncommittedJournalAcceptsFreshAuthenticatedReplacement":               47.11,
		"TestPackagedNightlyReleaseUpgrade":                                                263.75,
		"TestPostgresSignedGateCanonicalRendering":                                         10.02,
		"TestReadSavedRouteIgnoresFilesItCannotTrustToBeItsOwn":                            38.74,
		"TestRecoveryBridgeNeedsAttestationAndThenSucceeds":                                59.67,
		"TestRecoveryBridgeRefusalsLeaveTheInstallationUnchanged":                          86.3,
		"TestResumeFindsTheJournaledSourceAmongSameIdentityCandidates":                     50.2,
		"TestResumeRefusesATamperedRouteLength":                                            45.26,
		"TestStartupCheckAcceptsOnlyTheAdmittedUpgradeAfterItsBridgeExpired":               68.27,
		"TestStartupCheckRefusesAnAdmittedRouteThroughAV1Bridge":                           48.83,
		"TestStrictReleaseTrustGatesStartupBeforeAnyWrite":                                 44.61,
		"TestUpgradeConfigurationPreflightPreservesInstalledAuthority":                     70.5,
		"TestUpgradeMaterialFingerprintSurvivesNextVerifiedBuildAndRecoveryFloor":          71.01,
	},
}
