package ci_test

import (
	"encoding/json/v2"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// Cut 8 of docs/adr/ci-coverage-cuts.md: a merge group that races only some
// packages must still run every test of the full race plan, without the detector.
// The plain lanes run here against the real package inventory with a go command that
// records its arguments, and each raced test must match one of the recorded runs.
func TestNarrowedRaceRunsEveryTestOfTheFullPlan(t *testing.T) {
	root := repositoryRoot(t)
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	planner := exec.CommandContext(t.Context(), realGo, "run", "./scripts/ci/analysis-shards-go", "all", "--root", ".", "--race-shards", "19", "--shards", "3")
	planner.Dir = root
	raw, err := planner.Output()
	if err != nil {
		t.Fatal(err)
	}
	var plan shardPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		t.Fatal(err)
	}

	work := t.TempDir()
	stub := "#!/bin/sh\ncase \"$1\" in\nlist) exec \"$REAL_GO\" \"$@\" ;;\ntest) shift; printf '%s\\t' \"$@\" >>\"$PLAIN_RUNS\"; echo >>\"$PLAIN_RUNS\" ;;\nrun) ;;\n*) exit 1 ;;\nesac\n"
	if err := os.WriteFile(filepath.Join(work, "go"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(work, "runs")
	lanes := regexp.MustCompile(`plan\)\.race && '\["lint"\]' \|\| '(\[[^']*\])'`)
	workflow, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	match := lanes.FindSubmatch(workflow)
	if match == nil {
		t.Fatal("test_core_serial lost its lanes for a queue plan without race")
	}
	modes := []string{}
	if err := json.Unmarshal(match[1], &modes); err != nil {
		t.Fatal(err)
	}
	for _, mode := range append(modes, "pool") {
		lane := exec.CommandContext(t.Context(), "bash", "scripts/ci/test-core-packages.sh", mode)
		lane.Dir = root
		lane.Env = append(os.Environ(), "PATH="+work+":"+os.Getenv("PATH"), "REAL_GO="+realGo, "PLAIN_RUNS="+record, "RUNNER_TEMP="+work)
		if out, err := lane.CombinedOutput(); err != nil {
			t.Fatalf("lane %s: %v %s", mode, err, out)
		}
	}

	type plainRun struct {
		packages  []string
		run, skip *regexp.Regexp
	}
	var runs []plainRun
	data, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(strings.TrimSpace(string(data)), "\n") {
		var current plainRun
		args := strings.Split(strings.TrimSuffix(line, "\t"), "\t")
		for index := 0; index < len(args); index++ {
			switch arg := args[index]; {
			case arg == "-run":
				index++
				current.run = regexp.MustCompile(args[index])
			case arg == "-skip":
				index++
				current.skip = regexp.MustCompile(args[index])
			case strings.HasPrefix(arg, "-count=") || strings.HasPrefix(arg, "-timeout="):
			case strings.HasPrefix(arg, "-"):
				t.Fatalf("a plain lane passes %s, which this test cannot judge", arg)
			default:
				current.packages = append(current.packages, arg)
			}
		}
		runs = append(runs, current)
	}
	// An empty name is a whole package, which only an unfiltered run covers.
	covered := func(pkg, name string) bool {
		return slices.ContainsFunc(runs, func(r plainRun) bool {
			if !slices.Contains(r.packages, pkg) {
				return false
			}
			if name == "" {
				return r.run == nil && r.skip == nil
			}
			return (r.run == nil || r.run.MatchString(name)) && (r.skip == nil || !r.skip.MatchString(name))
		})
	}
	checked := 0
	for _, shard := range plan.RacePlan {
		for _, line := range shard {
			pkg, filter, _ := strings.Cut(line, "\t")
			for _, name := range strings.Split(strings.TrimSuffix(strings.TrimPrefix(filter, "^("), ")$"), "|") {
				checked++
				if !covered(pkg, name) {
					t.Errorf("no plain lane runs %s %s", pkg, name)
				}
			}
		}
	}
	if checked < 1000 {
		t.Fatalf("compared only %d race plan entries", checked)
	}
	if covered("github.com/Hikyo-Org/hikyo/internal/none", "TestOne") {
		t.Fatal("the comparison accepts a package no lane runs")
	}
}
