package ci_test

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A nightly promotion with a proven tree skips jobs because a dev push already ran
// them (docs/adr/ci-coverage-cuts.md, cut 6). Source proof compares only the
// definitions a queue run loads from its base, so two things must stay true: no
// other base file decides what dev ran, and nothing does less on a dev push than in
// the queue. Everything else is the same tree in both runs.

// promotionDomains is the plan of such a promotion.
var promotionDomains = []string{"race", "supply-chain-checks", "web-go"}

// eventVariables are the variables that tell a program which event started its run.
const eventVariables = `GITHUB_(EVENT|REF|BASE_REF|HEAD_REF|WORKFLOW)`

var (
	// Of the planned domains, a dev push leaves out only race.
	eventContext  = regexp.MustCompile(eventVariables + `|github\.(event|ref|base_ref|head_ref|workflow)|inputs\.(development|race_only)|\.race\b`)
	queueBaseFile = regexp.MustCompile(`\$\{?BASE_SHA\}?:([A-Za-z0-9._/-]+)`)
)

// reusedJobs returns every ci.yml job, and those a narrowed promotion skips on the
// strength of a dev run. The queue never runs a planned-off-queue job at all.
func reusedJobs(t *testing.T) (all map[string]map[string]any, reused map[string]bool) {
	t.Helper()
	workflow, _ := decodeWorkflow[struct {
		Env  map[string]any            `yaml:"env"`
		Jobs map[string]map[string]any `yaml:"jobs"`
	}](t, "ci.yml")
	if workflow.Env != nil {
		t.Fatal("ci.yml sets variables for every job; check them here too")
	}
	data, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/ci-job-registry.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rules registry
	if err := json.Unmarshal(data, &rules); err != nil {
		t.Fatal(err)
	}
	reused = map[string]bool{}
	for name := range workflow.Jobs {
		rule, ok := rules.Jobs[name]
		if !ok {
			t.Fatalf("the job registry has no %s", name)
		}
		reused[name] = !slices.Contains([]string{"always", "aggregate", "planned-off-queue"}, rule.RequiredGate) &&
			!slices.ContainsFunc(rule.PlanJobs, func(domain string) bool { return slices.Contains(promotionDomains, domain) })
	}
	return workflow.Jobs, reused
}

// baseGaps lists the uses of the queue base that the dev run did not share. A job
// with outputs steers other jobs, so dev's copy of its scripts decided what the
// reused jobs did: running that job again is not enough, and source proof must pin
// the files it loads from the base.
func baseGaps(jobs map[string]map[string]any, reused map[string]bool, pinned []string) []string {
	var gaps []string
	for name, job := range jobs {
		text := fmt.Sprint(job)
		if reused[name] && strings.Contains(strings.ToLower(text), "base_sha") {
			gaps = append(gaps, name+" uses the queue base, but a narrowed promotion skips it")
		}
		if job["outputs"] == nil {
			continue
		}
		for _, match := range queueBaseFile.FindAllStringSubmatch(text, -1) {
			if !slices.Contains(pinned, match[1]) {
				gaps = append(gaps, name+" loads "+match[1]+" from the queue base, but source proof does not pin it")
			}
		}
	}
	return gaps
}

// eventGaps lists every value in a reused job that depends on the event, except the
// kinds that cannot make a dev push do less.
func eventGaps(jobs map[string]map[string]any, reused map[string]bool) []string {
	// A dev push runs one lane where the queue runs several. These tests prove that it
	// covers them: test-core-packages_test.sh and TestK8sE2ELaneRouting.
	provenLanes := []string{"test_core_serial strategy matrix lane", "k8s-e2e strategy matrix lane"}
	var gaps []string
	var walk func(where, key string, value any)
	walk = func(where, key string, value any) {
		switch value := value.(type) {
		case map[string]any:
			if name, _ := value["name"].(string); name == "Validate the immutable caller revision" {
				return // It can only refuse the run.
			}
			for key, child := range value {
				walk(where+" "+key, key, child)
			}
		case []any:
			for _, child := range value {
				walk(where, key, child)
			}
		case string:
			switch {
			case !eventContext.MatchString(value), slices.Contains(provenLanes, where):
				return
			case key == "runs-on", key == "max-parallel": // where and how fast, not what
				return
			case key == "if" && !strings.Contains(value, "== 'merge_group'") && !strings.Contains(value, "inputs.") &&
				(strings.Contains(value, "github.event_name != 'merge_group'") || strings.Contains(value, "&& github.ref == 'refs/heads/main'")):
				return // Dev pushes run it and the queue does not, or neither does.
			}
			gaps = append(gaps, where+" depends on the event: "+value)
		}
	}
	for name, job := range jobs {
		if reused[name] {
			walk(name, "", job)
		}
	}
	return gaps
}

func TestPromotionReusesOnlyWhatTheQueueWouldRepeat(t *testing.T) {
	source, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/source-proof/resolve.go"))
	if err != nil {
		t.Fatal(err)
	}
	// Source proof is package main, so read the list from its source.
	block := regexp.MustCompile(`(?s)var policyPaths = \[\]string\{(.*?)\n\}`).FindSubmatch(source)
	if block == nil {
		t.Fatal("source-proof policy paths moved")
	}
	var pinned []string
	for _, match := range regexp.MustCompile(`"([^"]+)"`).FindAllSubmatch(block[1], -1) {
		pinned = append(pinned, string(match[1]))
	}
	jobs, reused := reusedJobs(t)
	if gaps := append(baseGaps(jobs, reused, pinned), eventGaps(jobs, reused)...); len(gaps) > 0 {
		t.Fatalf("a narrowed promotion would trust a dev run that can differ from the queue's:\n%s", strings.Join(gaps, "\n"))
	}

	for name, tt := range map[string]struct {
		job  string
		step map[string]any
		gaps int
	}{
		"kept job runs a base script":        {"supply-chain-checks", map[string]any{"run": `git show "$BASE_SHA:scripts/ci/new.sh"`}, 0},
		"planning job loads a pinned script": {"analysis_shards", map[string]any{"run": `git show "$BASE_SHA:scripts/ci/ci-job-registry.json"`}, 0},
		"planning job loads another script":  {"analysis_shards", map[string]any{"run": `git show "${BASE_SHA}:scripts/ci/new.sh"`}, 1},
		"reused job loads a base script":     {"test_core", map[string]any{"run": `git show "$BASE_SHA:scripts/ci/new.sh"`}, 1},
		"reused job checks out the base":     {"lint", map[string]any{"with": map[string]any{"ref": "${{ github.event.merge_group.base_sha }}"}}, 2},
		"reused job passes the event":        {"client", map[string]any{"env": map[string]any{"MODE": "${{ github.event_name }}"}}, 1},
		"reused job reads the event":         {"docs", map[string]any{"run": `[ "$GITHUB_EVENT_NAME" = push ] || ./all.sh`}, 1},
		"reused job knows it is dev":         {"fuzz_shard", map[string]any{"env": map[string]any{"SHORT": "${{ inputs.development }}"}}, 1},
		"queue-only step":                    {"web", map[string]any{"if": "github.event_name == 'merge_group'"}, 1},
		"queue-only step, also on main":      {"web", map[string]any{"if": "github.event_name == 'merge_group' || true && github.ref == 'refs/heads/main'"}, 1},
		"step without dev pushes":            {"web", map[string]any{"if": "${{ !inputs.development }}"}, 1},
		"step without the queue":             {"web", map[string]any{"if": "github.event_name != 'merge_group'"}, 0},
		"step for the race plan":             {"web", map[string]any{"if": "${{ fromJSON(needs.changes.outputs.plan).race }}"}, 1},
		"failure tolerated on dev":           {"web", map[string]any{"continue-on-error": "${{ inputs.development }}"}, 1},
		"another lane matrix":                {"web", map[string]any{"matrix": map[string]any{"lane": "${{ github.event_name }}"}}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			changed := maps.Clone(jobs)
			job := maps.Clone(jobs[tt.job])
			job["steps"] = append(slices.Clone(job["steps"].([]any)), tt.step)
			changed[tt.job] = job
			if gaps := append(baseGaps(changed, reused, pinned), eventGaps(changed, reused)...); len(gaps) != tt.gaps {
				t.Fatalf("want %d gaps, got %q", tt.gaps, gaps)
			}
		})
	}
}

// Every program that can tell a dev push from a merge group is written out here, and
// no job that a narrowed promotion skips may call one. Before adding a file, check
// that it cannot make a dev push validate less than the queue.
func TestProgramsThatReadTheEventStayOutOfReusedJobs(t *testing.T) {
	root := repositoryRoot(t)
	grep := func(args ...string) []string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "grep", "--untracked", "-lE"}, args...)...).Output()
		var exit *exec.ExitError
		if err != nil && (!errors.As(err, &exit) || exit.ExitCode() != 1) { // 1 is no match
			t.Fatal(err)
		}
		return strings.Fields(string(out))
	}
	readers := []string{
		// Jobs a narrowed promotion still runs: the queue plan and the race shards.
		"scripts/ci/plan-merge-group.sh", "scripts/ci/test-race-packages.sh",
		// Workflows of their own: admission, reports, retries, benchmarks and bots.
		"scripts/ci/advisory.py", "scripts/ci/autoretry/control.go",
		"scripts/ci/benchmark/budget.go", "scripts/ci/benchmark/control.go",
		"scripts/ci/discover-dev-prs.sh", "scripts/ci/pr-gate/check_retirement.go",
		"scripts/ci/pr-gate/check_retirement_discovery.go", "scripts/ci/pr-gate/dev.go",
		"scripts/ci/pr-gate/main.go", "scripts/ci/queue-report/main.go",
		"scripts/ci/retire-runs/main.go", "scripts/ci/routine_bot.py",
		// Publication.
		"scripts/release/apple_notary_state.py", "scripts/release/create-build-provenance.sh",
		"scripts/release/nightly-chart.sh", "scripts/release/sign-apple-artifacts.sh",
		"scripts/release/sign-stable-draft.sh", "scripts/release/stage-desktop-draft.sh",
	}
	got := grep(eventVariables, "--", ".", ":!.github", ":!*.md", ":!*_test.go", ":!*_test.sh", ":!*/testdata/*")
	slices.Sort(got)
	slices.Sort(readers)
	if !reflect.DeepEqual(got, readers) {
		t.Fatalf("programs that read the event changed:\n got %q\nwant %q", got, readers)
	}
	// Tests may set these variables for a program, but not act on the run's own.
	if got := grep(`(Getenv|LookupEnv)\("`+eventVariables, "--", "*_test.go"); len(got) > 0 {
		t.Fatalf("Go tests read the event: %q", got)
	}
	if got := grep(`\$\{?`+eventVariables, "--", "*_test.sh"); len(got) > 0 {
		t.Fatalf("shell tests read the event: %q", got)
	}
	jobs, reused := reusedJobs(t)
	for name, job := range jobs {
		if !reused[name] {
			continue
		}
		text := fmt.Sprint(job)
		for _, reader := range readers {
			program := regexp.QuoteMeta(reader)
			if path.Ext(reader) == ".go" {
				program = regexp.QuoteMeta("./"+path.Dir(reader)) + `(\s|$)`
			}
			if regexp.MustCompile(program).MatchString(text) {
				t.Errorf("%s runs %s, which reads the event", name, reader)
			}
		}
	}
}
