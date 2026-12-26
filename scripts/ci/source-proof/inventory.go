package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

var regexpQueue = regexp.MustCompile(`^gh-readonly-queue/main/pr-[1-9][0-9]*-[0-9a-f]{40}$`)

type step struct {
	Name        string `json:"name"`
	Number      int    `json:"number"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
}

type job struct {
	ID          int64  `json:"id"`
	RunID       int64  `json:"run_id"`
	Attempt     int64  `json:"run_attempt"`
	HeadSHA     string `json:"head_sha"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	RunnerID    *int64 `json:"runner_id"`
	RunnerName  string `json:"runner_name"`
	StartedAt   string `json:"started_at"`
	CompletedAt string `json:"completed_at"`
	Steps       []step `json:"steps"`
}

// jobs lists one attempt's jobs. GitHub can answer 502 for a page of 100 jobs of a
// rerun while the same list in pages of 50 works (#2158). Only a failed read pays
// for the smaller pages, so a proof that succeeds reads what it did before.
func (r *resolver) jobs(ctx context.Context, source run) ([]job, error) {
	all, err := r.jobPages(ctx, source, 100)
	var failed readError
	if errors.As(err, &failed) && ctx.Err() == nil {
		return r.jobPages(ctx, source, 50)
	}
	return all, err
}

func (r *resolver) jobPages(ctx context.Context, source run, size int) ([]job, error) {
	var all []job
	seen := map[int64]bool{}
	total := -1
	for page := 1; page <= maxPages*100/size; page++ {
		var response struct {
			Total int   `json:"total_count"`
			Jobs  []job `json:"jobs"`
		}
		endpoint := fmt.Sprintf("actions/runs/%d/attempts/%d/jobs?per_page=%d&page=%d", source.ID, source.Attempt, size, page)
		if err := r.api.read(ctx, r.endpoint(endpoint), &response); err != nil {
			return nil, err
		}
		if response.Jobs == nil || response.Total < 0 || response.Total > maxPages*100 || len(response.Jobs) > size || (total >= 0 && total != response.Total) {
			return nil, errors.New("incomplete or changing full-validation job pagination")
		}
		total = response.Total
		for _, current := range response.Jobs {
			if current.ID <= 0 || seen[current.ID] || current.RunID != source.ID || current.Attempt != source.Attempt || current.HeadSHA != source.HeadSHA {
				return nil, errors.New("job identity does not bind the selected source run and attempt")
			}
			seen[current.ID] = true
			all = append(all, current)
		}
		if len(all) > total || (len(response.Jobs) < size && len(all) != total) {
			return nil, errors.New("job listing does not conserve total_count")
		}
		if len(all) == total {
			return all, nil
		}
	}
	return nil, errors.New("full-validation job history exceeds complete discovery bound")
}

var fullDomains = []string{
	"client", "compose-demo", "docs", "floor-bench", "freeze-guard", "fuzz",
	"generated", "headline-guarantee", "k8s-e2e", "lint", "race", "release-snapshot",
	"supply-chain-checks", "test", "web", "web-go",
}

var singletonJobs = map[string][]string{
	"changes":                  {"Classify changed paths"},
	"lint":                     {"Shellcheck (pinned archive)", "Actionlint", "Trusted release admission contract fixtures"},
	"preflight":                {"Format", "Go import formatting", "Generated code is fresh", "Operator CRDs and deepcopy are fresh"},
	"supply-chain-checks":      {"Release trust and refusal fixtures", "CI job registry and workflow bijection fixture", "Nightly release fixture"},
	"app-build":                {"Verify and build the SPA", "Build the release-shaped app"},
	"release-snapshot":         {"Verify every native package payload", "Smoke the exact candidate image", "Classify complete snapshot manifest"},
	"client":                   {"Typecheck", "Frozen generated client against current server, both engines"},
	"docs":                     {"Typecheck, build, and assert O4-O6 policy content"},
	"compose-demo":             {"Real Compose delivery round-trip"},
	"web-closure":              {"Enforce flow-registry closure over the merged log"},
	"storybook":                {"Storybook story tests (dark, the default)", "Storybook story tests (light)", "Storybook production build"},
	"web-go":                   {"govulncheck (vulnerabilities reachable from the release-shaped binary)", "Go tests (transport, serving rules, browser session)", "Boot+idle originates zero outbound connections"},
	"source-artifact-security": {"Native artifact adversarial campaign on both datastores"},
	"test_core":                {"Build", "Vet", "Test all packages except the sharded isolation suite", "Exercise every benchmark once", "MCP 2026-07-28 upstream conformance"},
	"test_core_serial":         {"Test internal/app and internal/lint serially"},
	"k8s-e2e":                  {"Operator kind e2e"},
	"analysis_shards":          {"Plan complete test, race, and fuzz shards"},
	"headline-guarantee":       {"Container round-trip, stanza exclusivity and truncation refusal"},
	"ci-required":              {"Require every validation job"},
}

func validateRegistry(data []byte) error {
	var registry struct {
		Version  int                 `json:"version"`
		Workflow string              `json:"workflow"`
		Classes  map[string][]string `json:"path_classes"`
		Jobs     map[string]struct {
			Gate string   `json:"required_gate"`
			Plan []string `json:"plan_jobs"`
		} `json:"jobs"`
	}
	if err := decode(data, &registry); err != nil {
		return err
	}
	if registry.Version != 2 || registry.Workflow != ".github/workflows/ci.yml" || !reflect.DeepEqual(registry.Classes["full"], fullDomains) {
		return errors.New("unsupported full-validation registry schema or domains")
	}
	expected := make([]string, 0, len(singletonJobs)+6)
	for name := range singletonJobs {
		expected = append(expected, name)
	}
	expected = append(expected, "floor-bench", "web", "scan-xplat", "isolation_shard", "race_shard", "fuzz_shard")
	actual := make([]string, 0, len(registry.Jobs))
	for name, rule := range registry.Jobs {
		actual = append(actual, name)
		if rule.Gate == "" {
			return errors.New("incomplete validation registry gate")
		}
	}
	sort.Strings(expected)
	sort.Strings(actual)
	if !reflect.DeepEqual(actual, expected) {
		return errors.New("unsupported full-validation job inventory")
	}
	return nil
}

// raceShards is race_count in ci.yml.
const raceShards = 19

type expectedJob struct {
	Guard string
	Steps []string
}

func expectedJobs(selected selectedRun) map[string]expectedJob {
	if selected.producer.Tested != "" {
		return map[string]expectedJob{"scan": {Steps: []string{"Scanner tests", "File synchronization tests"}}}
	}
	prefix := "validation / "
	if selected.producer.Legacy {
		prefix = ""
	}
	wanted := map[string]expectedJob{}
	guard := "Validate the immutable caller revision"
	for name, steps := range singletonJobs {
		wanted[prefix+name] = expectedJob{Guard: guard, Steps: steps}
	}
	wanted[prefix+"floor-bench / measure"] = expectedJob{Guard: "Validate the immutable caller or tag revision", Steps: []string{"Measure and enforce the declared floor"}}
	for _, platform := range []string{"macos-latest", "windows-latest"} {
		wanted[prefix+"scan-xplat ("+platform+")"] = expectedJob{Guard: guard, Steps: []string{"Scanner tests"}}
	}
	for _, project := range []string{"desktop", "mobile"} {
		for group := 1; group <= 4; group++ {
			steps := []string{fmt.Sprintf("Flow suite (%s group %d)", project, group)}
			if project == "desktop" && group == 1 {
				steps = append(steps, "Cross-tab session ownership regression", "Authenticated browser security campaign and oracle controls")
			}
			wanted[fmt.Sprintf("%sweb (%s, %d)", prefix, project, group)] = expectedJob{Guard: guard, Steps: steps}
		}
	}
	for shard := 0; shard < 3; shard++ {
		wanted[fmt.Sprintf("%sisolation shard (%d)", prefix, shard)] = expectedJob{Guard: guard, Steps: []string{"Test assigned isolation cases on SQLite and PostgreSQL"}}
		wanted[fmt.Sprintf("%sfuzz shard (%d)", prefix, shard)] = expectedJob{Guard: guard, Steps: []string{"Fuzz every target for bounded work"}}
	}
	if !selected.producer.Dev {
		for shard := range raceShards {
			wanted[fmt.Sprintf("%srace shard (%d)", prefix, shard)] = expectedJob{Guard: guard, Steps: []string{"Race detector (all packages except the isolation suite)"}}
		}
	}
	if selected.producer.Queue {
		for job, lanes := range map[string][]string{
			"test_core_serial": {"app", "packaged", "lint"},
			"k8s-e2e":          {"operator", "chart", "replacements"},
		} {
			for _, lane := range lanes {
				wanted[prefix+job+" ("+lane+")"] = wanted[prefix+job]
			}
			delete(wanted, prefix+job)
		}
		wanted["merge-group-proof"] = expectedJob{Steps: []string{"Require trusted validation"}}
	}
	return wanted
}

// raceCoveredQueue reports a queue run without the non-race internal/app lanes
// (docs/adr/ci-coverage-cuts.md, cut 2): its race shards, still required, ran
// those packages, so test_core's non-race pool step was skipped too. A run with
// only one of the two lanes matches neither shape and stays incomplete.
func raceCoveredQueue(selected selectedRun, jobs []job) bool {
	if !selected.producer.Queue {
		return false
	}
	prefix := "validation / "
	for _, current := range jobs {
		if current.Name == prefix+"test_core_serial (app)" || current.Name == prefix+"test_core_serial (packaged)" {
			return false
		}
	}
	return true
}

// floorBenchOffQueue reports a queue run without floor-bench, which no longer
// runs in merge groups (docs/adr/ci-coverage-cuts.md, cut 3). Older queue runs
// that measured it keep their shape.
func floorBenchOffQueue(selected selectedRun, jobs []job) bool {
	return selected.producer.Queue && !slices.ContainsFunc(jobs, func(current job) bool {
		return current.Name == "validation / floor-bench / measure"
	})
}

// macOSLeg names the scan-xplat leg that left ci.yml (docs/adr/ci-coverage-cuts.md, cut 5).
func macOSLeg(selected selectedRun) string {
	if selected.producer.Legacy {
		return "scan-xplat (macos-latest)"
	}
	return "validation / scan-xplat (macos-latest)"
}

// narrowedPlan reports a run that plan-merge-group.sh narrowed: every complete run
// executes test_core. A green docs-only dev run proves no source, so the latest-dev
// search looks past it to the last complete run. Every other incomplete run still
// fails validateJobs.
func narrowedPlan(jobs []job) bool {
	return slices.ContainsFunc(jobs, func(current job) bool {
		return current.Name == "validation / test_core" && current.Conclusion == "skipped"
	})
}

// moduleOriginsStep runs only in merge groups, so no dev run can prove it. It is
// why a narrowed promotion keeps supply-chain-checks.
const moduleOriginsStep = "Verify new module pins against their VCS origins"

// narrowedPromotion reports a queue run that skipped the domains dev already
// proved for the identical tree (docs/adr/ci-coverage-cuts.md, cut 7). It is only
// half a proof: resolve must also accept promotedSource. A docs-only queue run
// skips test_core too, but lacks the race shards and stays incomplete.
func narrowedPromotion(selected selectedRun, jobs []job) bool {
	return selected.producer.Queue && narrowedPlan(jobs)
}

// keepUnproved reduces a full queue inventory to what a narrowed promotion runs.
// The three web-go jobs repeat a check: they scan the shipped binary for
// vulnerabilities published since the dev run.
func keepUnproved(wanted map[string]expectedJob) {
	maps.DeleteFunc(wanted, func(name string, _ expectedJob) bool {
		switch name {
		case "validation / changes", "validation / preflight", "validation / supply-chain-checks",
			"validation / app-build", "validation / web-go", "validation / source-artifact-security",
			"validation / analysis_shards", "validation / ci-required", "merge-group-proof":
			return false
		}
		return !strings.HasPrefix(name, "validation / race shard (")
	})
	// preflight always runs, but its checks belong to domains this plan skips.
	preflight := wanted["validation / preflight"]
	preflight.Steps = nil
	wanted["validation / preflight"] = preflight
	supply := wanted["validation / supply-chain-checks"]
	supply.Steps = append(slices.Clone(supply.Steps), moduleOriginsStep)
	wanted["validation / supply-chain-checks"] = supply
}

// narrowedRace reports a queue run that ran every test without the race detector and
// raced only the packages its change can affect (docs/adr/ci-coverage-cuts.md, cut 8).
// The queue runs of its bases raced the other packages with the same code, so resolve
// must also accept racedBase. ci.yml never gives such a run a full race's last shard.
func narrowedRace(selected selectedRun, jobs []job) bool {
	last := fmt.Sprintf("validation / race shard (%d)", raceShards-1)
	return selected.producer.Queue && !raceCoveredQueue(selected, jobs) &&
		!slices.ContainsFunc(jobs, func(current job) bool { return current.Name == last })
}

// keepRaced drops the race shards after the last one that ran. The gate repeated the
// plan that chose the packages, which may be none.
func keepRaced(wanted map[string]expectedJob, jobs []job) {
	raced := false
	for shard := raceShards - 1; shard >= 0 && !raced; shard-- {
		name := fmt.Sprintf("validation / race shard (%d)", shard)
		raced = slices.ContainsFunc(jobs, func(current job) bool { return current.Name == name })
		if !raced {
			delete(wanted, name)
		}
	}
}

func validateJobs(selected selectedRun, jobs []job) error {
	wanted := expectedJobs(selected)
	if selected.producer.Tested != "" {
		// The dev dispatch and the issue report run beside the scan. The run succeeded as a
		// whole; they add no evidence about the commit.
		jobs = slices.DeleteFunc(slices.Clone(jobs), func(current job) bool {
			return current.Name == "dispatch-dev" || current.Name == "report"
		})
	}
	// Older runs still have a macOS leg, and it must have passed there. Newer ones have none.
	if leg := macOSLeg(selected); !slices.ContainsFunc(jobs, func(current job) bool { return current.Name == leg }) {
		delete(wanted, leg)
	}
	offQueueFloor := floorBenchOffQueue(selected, jobs)
	if offQueueFloor {
		delete(wanted, "validation / floor-bench / measure")
	}
	fewerRaced := narrowedRace(selected, jobs)
	if fewerRaced {
		keepRaced(wanted, jobs)
	} else if raceCoveredQueue(selected, jobs) {
		prefix := "validation / "
		delete(wanted, prefix+"test_core_serial (app)")
		delete(wanted, prefix+"test_core_serial (packaged)")
		core := wanted[prefix+"test_core"]
		core.Steps = slices.DeleteFunc(slices.Clone(core.Steps), func(step string) bool {
			return step == "Test all packages except the sharded isolation suite"
		})
		wanted[prefix+"test_core"] = core
	}
	narrowed := narrowedPromotion(selected, jobs)
	if narrowed {
		keepUnproved(wanted)
	}
	seen, placeholders := map[string]bool{}, map[string]bool{}
	skippedRace, skippedFloor := 0, 0
	for _, current := range jobs {
		if (current.Name == "ci-queue-required" || current.Name == "ci-dev-required") && current.RunnerName == "" && len(current.Steps) == 0 {
			// The Actions API can include the trusted publisher's synthetic
			// record in this check suite. It supplies no execution evidence.
			// A backmerge publishes the dev check on main's tip.
			continue
		}
		if selected.producer.Dev && current.Conclusion == "skipped" && strings.HasPrefix(current.Name, "validation / race shard (") {
			// A dev push plans no race, so its matrix is skipped, never executed. It adds no
			// coverage, and only a skipped entry is tolerated: an executed one stays unexpected.
			// The skipped matrix appears once, so a second entry is refused.
			skippedRace++
			if skippedRace > 1 {
				return fmt.Errorf("duplicated skipped race matrix %q", current.Name)
			}
			continue
		}
		if _, required := wanted[current.Name]; (narrowed || fewerRaced) && !required && current.Conclusion == "skipped" && current.RunnerName == "" && len(current.Steps) == 0 {
			// Each skipped job or matrix leaves one placeholder. It adds no coverage.
			if placeholders[current.Name] {
				return fmt.Errorf("duplicated skipped job %q", current.Name)
			}
			placeholders[current.Name] = true
			continue
		}
		if offQueueFloor && current.Name == "validation / floor-bench" && current.Conclusion == "skipped" && current.RunnerName == "" && len(current.Steps) == 0 {
			// The skipped reusable-workflow caller leaves one placeholder record with
			// no runner or steps. It adds no coverage; a second one is refused.
			skippedFloor++
			if skippedFloor > 1 {
				return fmt.Errorf("duplicated skipped floor benchmark %q", current.Name)
			}
			continue
		}
		expected, ok := wanted[current.Name]
		if !ok || seen[current.Name] {
			return fmt.Errorf("unexpected or duplicated full-validation job %q", current.Name)
		}
		seen[current.Name] = true
		if current.Status != "completed" || current.Conclusion != "success" || strings.TrimSpace(current.RunnerName) == "" || !validInterval(current.StartedAt, current.CompletedAt) {
			return fmt.Errorf("full-validation job did not execute successfully: %s", current.Name)
		}
		executed := map[string]bool{}
		names := map[string]bool{}
		numbers := map[int]bool{}
		for _, step := range current.Steps {
			if step.Number <= 0 || numbers[step.Number] || step.Name == "" || names[step.Name] {
				return errors.New("invalid or duplicate source job step")
			}
			names[step.Name] = true
			numbers[step.Number] = true
			if step.Status != "completed" || (step.Conclusion != "success" && step.Conclusion != "skipped") {
				return errors.New("incomplete or failed full-validation step")
			}
			if step.Conclusion == "success" {
				if !validInterval(step.StartedAt, step.CompletedAt) {
					return errors.New("successful job step lacks execution timestamps")
				}
				executed[step.Name] = true
			}
		}
		steps := append([]string{}, expected.Steps...)
		if expected.Guard != "" {
			steps = append(steps, expected.Guard)
		}
		for _, required := range steps {
			if !executed[required] {
				return fmt.Errorf("full-validation execution is missing %s / %s", current.Name, required)
			}
		}
	}
	if len(seen) != len(wanted) {
		return errors.New("full-validation job closure is incomplete; selective proof cannot qualify")
	}
	return nil
}

// scanUndecided reports whether the scan of one daily macOS attempt says nothing against its
// commit: it never got a runner, it still waits for one, or it passed in a run that is red for
// another reason. A scan that works on a runner, and any other or incomplete shape, counts
// against the commit.
func scanUndecided(selected selectedRun, jobs []job, finished bool) bool {
	names := make([]string, 0, len(jobs))
	var scan job
	for _, current := range jobs {
		names = append(names, current.Name)
		if current.Name == "scan" {
			scan = current
		}
	}
	slices.Sort(names)
	// GitHub lists the report job only once the other two are done.
	if !slices.Equal(names, []string{"dispatch-dev", "report", "scan"}) && (finished || !slices.Equal(names, []string{"dispatch-dev", "scan"})) {
		return false
	}
	return scanHarmless(selected, scan, jobs, finished)
}

// scanHarmless judges the scan alone: it never got a runner, still waits for one, or passed.
func scanHarmless(selected selectedRun, scan job, jobs []job, finished bool) bool {
	if scan.Steps == nil { // absent, not empty
		return false
	}
	if scan.Status == "completed" {
		// GitHub cancels a job that no runner took, and then names no runner and no steps. A scan
		// that was cancelled on a runner has a runner number, so it is not such proof.
		neverRan := scan.Conclusion == "cancelled" && scan.RunnerID != nil && *scan.RunnerID == 0 && scan.RunnerName == "" &&
			len(scan.Steps) == 0 && validInterval(scan.StartedAt, scan.CompletedAt)
		return neverRan || validateJobs(selected, jobs) == nil
	}
	return !finished && waitsForRunner(scan)
}

// waitsForRunner reports whether a job is still queued and shows no trace of a runner.
func waitsForRunner(current job) bool {
	return slices.Contains([]string{"queued", "pending", "waiting", "requested"}, current.Status) &&
		current.Conclusion == "" && current.CompletedAt == "" && validStart(current.StartedAt) &&
		(current.RunnerID == nil || *current.RunnerID == 0) && current.RunnerName == "" && current.Steps != nil && len(current.Steps) == 0
}

func validInterval(start, end string) bool {
	a, err := time.Parse(time.RFC3339Nano, start)
	if err != nil {
		return false
	}
	b, err := time.Parse(time.RFC3339Nano, end)
	return err == nil && !a.IsZero() && !b.IsZero() && !b.Before(a)
}
