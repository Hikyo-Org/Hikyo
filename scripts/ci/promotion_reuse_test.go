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
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A nightly promotion with a proven tree skips jobs because a dev push already ran
// them (docs/adr/ci-coverage-cuts.md, cut 7). Source proof compares only the
// definitions that plan, schedule and check the graph, so two things must stay true:
// no other queue-base file decides what dev ran, and nothing does less on a dev push
// than in the queue. Everything else is the same tree in both runs.

// promotionDomains is the plan of such a promotion.
var promotionDomains = []string{"race", "supply-chain-checks", "web-go"}

// eventVariables are the variables that tell a program which event started its run.
const eventVariables = `GITHUB_(EVENT|REF|BASE_REF|HEAD_REF|WORKFLOW)`

var (
	// Of the planned domains, a dev push leaves out only race.
	eventContext = regexp.MustCompile(`(?i)` + eventVariables + `|github\.(event|ref|base_ref|head_ref|workflow|actor|triggering_actor)` +
		`|\b(github|inputs|matrix|needs)\[|\((github|inputs|matrix|needs)\)|inputs\.(development|race_only)|matrix\.lane|\.race\b|\['race'\]|needs\.changes\b|\bplan\.\*`)
	// Expressions allow spaces around these.
	spacedAccess = regexp.MustCompile(`\s*([.\[\]()])\s*`)
	// A condition that is negated, compared or passed to a function can hold in the
	// queue instead of on dev.
	negation = regexp.MustCompile(`!\s*\(|\b(true|false)\b|\)\s*[!=]=|[!=]=\s*\(|[<>,]|\w\([^)]*$`)
	// A check of one output, joined by && or ||, inverts nothing beside it.
	outputCheck = regexp.MustCompile(`^[\w.-]+ == 'true'$`)
	conjunction = regexp.MustCompile(` (&&|\|\|) `)
	// In a merge group, main is the queue base under another name.
	queueBase = regexp.MustCompile(`(?i)\S*(base_sha|(origin|upstream)/main\b)\S*`)
)

// Neither a dev push nor the queue is this, so both do the same.
const trustedMain = `(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'`

// moreOnDev are the conditions that hold on a dev push. As a whole operand of && or ||
// they make a step do more on dev.
var moreOnDev = []string{"github.event_name != 'merge_group'", "!fromJSON(needs.changes.outputs.plan).race"}

// laneCalls and devLanes give a dev push one lane where the queue runs several.
// test-core-packages_test.sh and TestK8sE2ELaneRouting prove that it covers them all.
var laneCalls = []string{`./scripts/ci/test-core-packages.sh "$LANE"`, `./scripts/ci/k8s-e2e.sh "$LANE"`}
var devLanes = []string{
	`${{ fromJSON(github.event_name == 'merge_group' && (fromJSON(needs.changes.outputs.plan).race && '["lint"]' || '["app","packaged","lint"]') || '["serial"]') }}`,
	`${{ fromJSON(github.event_name == 'merge_group' && '["operator","chart","replacements"]' || '["all"]') }}`,
	"${{ matrix.lane != 'lint' }}", "${{ matrix.lane == 'serial' || matrix.lane == 'lint' }}",
}

// reusedJobs returns every ci.yml job, and those whose dev result a narrowed
// promotion relies on. That includes preflight, which always runs but then skips its
// checks, and app-build, whose dev artifact the browser jobs tested. The planning
// jobs depend on the event by design: source proof demands every job whatever
// changes planned, and analysis_shards_workflow_test.go fixes how analysis_shards
// plans the shards.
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
	reused = map[string]bool{"preflight": true}
	for name := range workflow.Jobs {
		rule, ok := rules.Jobs[name]
		if !ok {
			t.Fatalf("the job registry has no %s", name)
		}
		// The queue never runs a planned-off-queue job.
		if rule.RequiredGate != "planned-off-queue" && name != "analysis_shards" &&
			slices.ContainsFunc(rule.PlanJobs, func(domain string) bool { return !slices.Contains(promotionDomains, domain) }) {
			reused[name] = true
		}
	}
	return workflow.Jobs, reused
}

// baseGaps lists the uses of the queue base that the dev run did not share. A job
// with outputs steers other jobs, so dev's copy of its scripts decided what the
// reused jobs did: running that job again is not enough, and source proof must pin
// the files it loads from the base. Such a job may name the base only as BASE_SHA,
// and only to load one pinned file at a time. The ancestry check can only refuse the run.
func baseGaps(jobs map[string]map[string]any, reused map[string]bool, pinned []string) []string {
	var gaps []string
	for name, job := range jobs {
		text := fmt.Sprint(job)
		if reused[name] && queueBase.MatchString(text) {
			gaps = append(gaps, name+" uses the queue base, but a narrowed promotion skips it")
		}
		if job["outputs"] == nil {
			continue
		}
		for _, allowed := range []string{"BASE_SHA:${{ github.event.merge_group.base_sha }}", `is missing at $BASE_SHA"`, `--is-ancestor "$SOURCE_REVISION" refs/remotes/origin/main`} {
			text = strings.ReplaceAll(text, allowed, "")
		}
		for _, file := range pinned {
			text = strings.ReplaceAll(text, `"$BASE_SHA:`+file+`"`, "")
		}
		for _, use := range queueBase.FindAllString(text, -1) {
			gaps = append(gaps, name+" uses the queue base in "+use+`. To load a file, write "$BASE_SHA:FILE" and add FILE to policyPaths in scripts/ci/source-proof/resolve.go. If this use cannot change what a dev push runs, allow its exact text in baseGaps`)
		}
	}
	return gaps
}

// eventGaps lists every value in a reused job that depends on the event, unless a
// dev push then does the same as the queue, or more.
func eventGaps(jobs map[string]map[string]any, reused map[string]bool) []string {
	var gaps []string
	var walk func(where, key string, value any)
	walk = func(where, key string, value any) {
		switch value := value.(type) {
		case map[string]any:
			if name, _ := value["name"].(string); name == "Validate the immutable caller revision" {
				return // It can only refuse the run.
			}
			run, _ := value["run"].(string)
			for key, child := range value {
				if env, _ := child.(map[string]any); slices.Contains(laneCalls, run) && env["LANE"] == "${{ matrix.lane }}" {
					env = maps.Clone(env)
					delete(env, "LANE")
					child = env
				}
				walk(where+" "+key, key, child)
			}
		case []any:
			for _, child := range value {
				walk(where, key, child)
			}
		case string:
			job, _, _ := strings.Cut(where, " ")
			if where == job+" name" || key == "max-parallel" || (key == "if" || key == "lane") && slices.Contains(devLanes, value) {
				return
			}
			rest := strings.ReplaceAll(strings.Join(strings.Fields(value), " "), trustedMain, "")
			if key == "if" {
				operands := conjunction.Split(strings.TrimSuffix(strings.TrimPrefix(rest, "${{ "), " }}"), -1)
				if !slices.ContainsFunc(operands, func(operand string) bool {
					return !outputCheck.MatchString(operand) && negation.MatchString(operand)
				}) {
					rest = strings.Join(slices.DeleteFunc(operands, func(operand string) bool { return slices.Contains(moreOnDev, operand) }), " && ")
				}
			}
			// changes decides two things: the plan, read one domain at a time, and the runner label.
			rest = strings.NewReplacer("fromJSON(needs.changes.outputs.plan).", "plan.", "fromJSON(needs.changes.outputs.plan)[", "plan[", "needs.changes.outputs.linux", "").Replace(rest)
			if eventContext.MatchString(spacedAccess.ReplaceAllString(rest, "$1")) {
				gaps = append(gaps, where+" depends on the event: "+value)
			}
		}
	}
	for name := range reused {
		walk(name, "", jobs[name])
	}
	return gaps
}

// callsProgram reports whether a job calls a program directly.
func callsProgram(job map[string]any, program string) bool {
	if path.Ext(program) == ".go" {
		program = "./" + path.Dir(program)
	}
	return regexp.MustCompile(regexp.QuoteMeta(program) + `\b`).MatchString(fmt.Sprint(job))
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
		slices.Sort(gaps)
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
		"planning job quotes only the base":  {"analysis_shards", map[string]any{"run": `git show "$BASE_SHA":scripts/ci/new.sh`}, 1},
		"planning job checks a file out":     {"changes", map[string]any{"run": `git checkout "$BASE_SHA" -- scripts/ci/new.sh`}, 1},
		"planning job loads a list of files": {"changes", map[string]any{"run": `for f in $files; do git show "$BASE_SHA:$f"; done`}, 1},
		"planning job archives two files":    {"changes", map[string]any{"run": `git archive "$BASE_SHA" scripts/ci/ci-job-registry.json scripts/ci/new.sh`}, 1},
		"planning job renames the base":      {"changes", map[string]any{"env": map[string]any{"TRUSTED": "${{ github.event.merge_group.base_sha }}"}}, 1},
		"planning job checks out the base":   {"changes", map[string]any{"with": map[string]any{"ref": "${{ github.event.merge_group.base_sha }}"}}, 1},
		"planning job loads a file of main":  {"changes", map[string]any{"run": `git show origin/main:scripts/ci/new.sh`}, 1},
		"reused job loads a file of main":    {"test_core", map[string]any{"run": `git show refs/remotes/origin/main:scripts/ci/new.sh`}, 1},
		"reused job loads a base script":     {"test_core", map[string]any{"run": `git show "$BASE_SHA:scripts/ci/new.sh"`}, 1},
		"reused job checks out the base":     {"lint", map[string]any{"with": map[string]any{"ref": "${{ github.event.merge_group.base_sha }}"}}, 2},
		"reused job passes the event":        {"client", map[string]any{"env": map[string]any{"MODE": "${{ github.event_name }}"}}, 1},
		"reused job passes the branch":       {"client", map[string]any{"env": map[string]any{"MODE": "${{ github.ref_name }}"}}, 1},
		"reused job reads the event":         {"docs", map[string]any{"run": `[ "$GITHUB_EVENT_NAME" = push ] || ./all.sh`}, 1},
		"reused job knows it is dev":         {"fuzz_shard", map[string]any{"env": map[string]any{"SHORT": "${{ inputs.development }}"}}, 1},
		"preflight does less on dev":         {"preflight", map[string]any{"if": "github.event_name == 'merge_group'"}, 1},
		"app-build does less on dev":         {"app-build", map[string]any{"if": "github.event_name == 'merge_group'"}, 1},
		"queue-only step, also on main":      {"web", map[string]any{"if": "github.event_name == 'merge_group' || " + trustedMain}, 1},
		"main-only step":                     {"web", map[string]any{"if": "success() && " + trustedMain}, 0},
		"step that only dev skips":           {"web", map[string]any{"if": "github.event_name != 'push' || success() && github.ref == 'refs/heads/main'"}, 1},
		"step without dev pushes":            {"web", map[string]any{"if": "${{ !inputs.development && github.event_name != 'merge_group' }}"}, 1},
		"step without the queue":             {"web", map[string]any{"if": "github.event_name != 'merge_group'"}, 0},
		"step for the race plan":             {"web", map[string]any{"if": "${{ fromJSON(needs.changes.outputs.plan).race }}"}, 1},
		"step for one queue lane":            {"k8s-e2e", map[string]any{"if": "${{ matrix.lane == 'chart' }}"}, 1},
		"step for the lint lane only":        {"test_core_serial", map[string]any{"if": "${{ matrix.lane == 'lint' }}"}, 1},
		"negated condition":                  {"web", map[string]any{"if": "${{ !(github.event_name != 'merge_group') }}"}, 1},
		"negated condition after a space":    {"web", map[string]any{"if": "${{ ! (github.event_name != 'merge_group') }}"}, 1},
		"condition compared with false":      {"web", map[string]any{"if": "${{ (github.event_name != 'merge_group') == false }}"}, 1},
		"event by index":                     {"web", map[string]any{"if": "github['event_name'] == 'merge_group'"}, 1},
		"event with spaces":                  {"web", map[string]any{"if": "github . event_name == 'merge_group'"}, 1},
		"whole github context with spaces":   {"web", map[string]any{"env": map[string]any{"CONTEXT": "${{ toJSON( github ) }}"}}, 1},
		"dev input by index":                 {"web", map[string]any{"if": "${{ !inputs['development'] }}"}, 1},
		"race-only input":                    {"web", map[string]any{"if": "${{ !inputs.race_only }}"}, 1},
		"all inputs":                         {"web", map[string]any{"env": map[string]any{"INPUTS": "${{ toJSON(inputs) }}"}}, 1},
		"all needs":                          {"web", map[string]any{"env": map[string]any{"NEEDS": "${{ toJSON(needs) }}"}}, 1},
		"plan through indexed needs":         {"web", map[string]any{"env": map[string]any{"PLAN": "${{ needs['changes'].outputs.plan }}"}}, 1},
		"race plan by index":                 {"web", map[string]any{"if": "${{ fromJSON(needs.changes.outputs.plan)['race'] }}"}, 1},
		"another domain of the plan":         {"web", map[string]any{"if": "${{ fromJSON(needs.changes.outputs.plan)['web'] }}"}, 0},
		"lane by index":                      {"k8s-e2e", map[string]any{"if": "${{ matrix['lane'] == 'chart' }}"}, 1},
		"name of the calling workflow":       {"web", map[string]any{"if": "github.workflow == 'trusted-merge-ci'"}, 1},
		"off-queue step after an output":     {"web", map[string]any{"if": "steps.setup.outputs.found == 'true' && github.event_name != 'merge_group'"}, 0},
		"off-queue step after two outputs":   {"web", map[string]any{"if": "${{ steps.a.outputs.found == 'true' && steps.b.outputs.found == 'true' && github.event_name != 'merge_group' }}"}, 0},
		"condition unequal to an output":     {"web", map[string]any{"if": "(steps.setup.outputs.found == 'true') != (github.event_name != 'merge_group')"}, 1},
		"condition equal to an output":       {"web", map[string]any{"if": "steps.setup.outputs.found == 'true' == (github.event_name != 'merge_group')"}, 1},
		"condition below a number":           {"web", map[string]any{"if": "steps.setup.outputs.found == 'true' && (github.event_name != 'merge_group') < 1"}, 1},
		"condition compared twice":           {"web", map[string]any{"if": "steps.setup.outputs.found == 'true' && github.event_name != 'merge_group' != 1"}, 1},
		"condition passed to a function":     {"web", map[string]any{"if": "startsWith(format('{0}', env.A && steps.setup.outputs.found == 'true' && github.event_name != 'merge_group' && env.B), 'f')"}, 1},
		"condition converted and negated":    {"web", map[string]any{"if": "steps.setup.outputs.found == 'true' && !fromJSON(toJSON(env.A && github.event_name != 'merge_group' && env.B))"}, 1},
		"condition compared with a variable": {"web", map[string]any{"if": "(github.event_name != 'merge_group') == env.WANTED"}, 1},
		"all of changes":                     {"web", map[string]any{"env": map[string]any{"CHANGES": "${{ toJSON(needs.changes) }}"}}, 1},
		"plan through indexed outputs":       {"web", map[string]any{"env": map[string]any{"PLAN": "${{ needs.changes['outputs'].plan }}"}}, 1},
		"any domain of the plan":             {"web", map[string]any{"if": "${{ contains(fromJSON(needs.changes.outputs.plan).*, false) }}"}, 1},
		"condition compared with 'false'":    {"web", map[string]any{"if": "format('{0}', github.event_name != 'merge_group') == 'false'"}, 1},
		"event in other case":                {"web", map[string]any{"if": "github.Event_Name == 'merge_group'"}, 1},
		"whole github context":               {"web", map[string]any{"env": map[string]any{"CONTEXT": "${{ toJSON(github) }}"}}, 1},
		"step for the queue's actor":         {"web", map[string]any{"if": "github.actor == 'github-merge-queue[bot]'"}, 1},
		"whole plan":                         {"web", map[string]any{"env": map[string]any{"PLAN": "${{ needs.changes.outputs.plan }}"}}, 1},
		"another lane call":                  {"k8s-e2e", map[string]any{"env": map[string]any{"LANE": "${{ matrix.lane }}"}, "run": `[ "$LANE" != chart ] || ./more.sh`}, 1},
		"another output of changes":          {"fuzz_shard", map[string]any{"env": map[string]any{"TIME": "${{ needs.changes.outputs.fuzztime }}"}}, 1},
		"artifact named by event":            {"web", map[string]any{"with": map[string]any{"name": "${{ github.event_name }}"}}, 1},
		"failure tolerated on dev":           {"web", map[string]any{"continue-on-error": "${{ github.event_name != 'merge_group' }}"}, 1},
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
// no job whose dev result a promotion reuses may call one. A script that calls one of
// them for such a job, or finds the event another way, is not detected.
func TestProgramsThatReadTheEventStayOutOfReusedJobs(t *testing.T) {
	root := repositoryRoot(t)
	grep := func(args ...string) []string {
		t.Helper()
		out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", root, "grep", "--untracked", "--no-color", "-lE"}, args...)...).Output()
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
	got := grep(eventVariables, "--", ".", ":!.github/workflows", ":!*.md", ":!*.mdx", ":!*_test.go", ":!*_test.sh", ":!*/testdata/*")
	for _, program := range got {
		if !slices.Contains(readers, program) {
			t.Errorf("%s reads the event. Check that it cannot make a dev push validate less than the queue, then add it to readers", program)
		}
	}
	for _, program := range readers {
		if !slices.Contains(got, program) {
			t.Errorf("%s no longer reads the event; remove it from readers", program)
		}
	}
	// Tests may set these variables for a program, but not act on the run's own.
	if got := grep(`(Getenv|LookupEnv)\("`+eventVariables, "--", "*_test.go"); len(got) > 0 {
		t.Errorf("Go tests read the event: %q", got)
	}
	if got := grep(`\$\{?`+eventVariables, "--", "*_test.sh"); len(got) > 0 {
		t.Errorf("shell tests read the event: %q", got)
	}
	jobs, reused := reusedJobs(t)
	for name := range reused {
		for _, program := range readers {
			if callsProgram(jobs[name], program) {
				t.Errorf("%s runs %s, which reads the event", name, program)
			}
		}
	}
	for run, program := range map[string]string{
		"go run ./scripts/ci/benchmark":        "scripts/ci/benchmark/budget.go",
		"go test ./scripts/ci/pr-gate/...":     "scripts/ci/pr-gate/main.go",
		"./scripts/ci/test-race-packages.sh 1": "scripts/ci/test-race-packages.sh",
		"bash scripts/ci/plan-merge-group.sh":  "scripts/ci/plan-merge-group.sh",
	} {
		if !callsProgram(map[string]any{"steps": []any{map[string]any{"run": run}}}, program) {
			t.Errorf("%q is not recognised as a call of %s", run, program)
		}
	}
}
