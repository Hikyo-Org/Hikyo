package ci_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Cut 5 of docs/adr/ci-coverage-cuts.md moved the macOS leg of scan-xplat out of ci.yml into
// macos-scan.yml. These are the two steps that leg ran. The scanner step is still in ci.yml for
// Windows; the frozen scan-xplat digest covers both texts, so neither can drift from what the
// leg ran.
const (
	scannerTestsRun  = "go test -count=1 ./internal/scanning/... ./internal/repscan"
	fileSyncTestsRun = "go test -count=1 ./internal/filesync\ngo test -count=1 -run FileSync ./internal/cli\ngo test -count=1 -run '^TestFileSyncCLISQLite$' ./internal/isolation\n"
)

// restoreMacOSLeg requires the Windows-only matrix, then puts the leg back for hashing against
// the frozen inventory. TestMacOSScanWorkflow requires the same steps in macos-scan.yml.
func restoreMacOSLeg(job map[string]any) error {
	strategy, _ := job["strategy"].(map[string]any)
	matrix, _ := strategy["matrix"].(map[string]any)
	if !reflect.DeepEqual(matrix, map[string]any{"os": []any{"windows-latest"}}) {
		return fmt.Errorf("scan-xplat must run on exactly windows-latest: a missing Mac must not fail this graph")
	}
	matrix["os"] = []any{"macos-latest", "windows-latest"}
	steps, ok := job["steps"].([]any)
	if !ok {
		return fmt.Errorf("scan-xplat lost its steps")
	}
	job["steps"] = append(steps, map[string]any{
		"name": "File synchronization tests",
		"if":   "${{ runner.os == 'macOS' }}",
		"run":  fileSyncTestsRun,
	})
	return nil
}

func TestScanXplatHasNoMacOSLeg(t *testing.T) {
	for name, mutate := range map[string]func(map[string]any){
		"macOS leg returns": func(job map[string]any) {
			job["strategy"].(map[string]any)["matrix"] = map[string]any{"os": []any{"macos-latest", "windows-latest"}}
		},
		"Windows leg is lost": func(job map[string]any) {
			job["strategy"].(map[string]any)["matrix"] = map[string]any{"os": []any{}}
		},
		"leg added through include": func(job map[string]any) {
			job["strategy"].(map[string]any)["matrix"] = map[string]any{"os": []any{"windows-latest"}, "include": []any{map[string]any{"os": "macos-15"}}}
		},
	} {
		t.Run(name, func(t *testing.T) {
			raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github", "workflows", "ci.yml"))
			if err != nil {
				t.Fatal(err)
			}
			var workflow struct {
				Jobs map[string]map[string]any `yaml:"jobs"`
			}
			if err := yaml.Unmarshal(raw, &workflow); err != nil {
				t.Fatal(err)
			}
			mutate(workflow.Jobs["scan-xplat"])
			if err := restoreMacOSLeg(workflow.Jobs["scan-xplat"]); err == nil {
				t.Fatal("mutation was accepted")
			}
		})
	}
}

func checkMacOSScan(workflow yamlMap) error {
	const revision = "${{ inputs.revision || github.sha }}"
	if err := onlyKeys(workflow, "name", "run-name", "on", "permissions", "concurrency", "jobs"); err != nil {
		return fmt.Errorf("workflow: %w", err)
	}
	// The release gate reads the tested commit from this title, so the title and the checkout
	// below must name the same one.
	if workflow["name"] != "macos-scan" || workflow["run-name"] != "macos-scan "+revision {
		return fmt.Errorf("the run title must carry the tested commit")
	}
	triggers := asMap(workflow["on"])
	if err := onlyKeys(triggers, "schedule", "workflow_dispatch"); err != nil {
		return fmt.Errorf("triggers: %w", err)
	}
	schedules := asList(triggers["schedule"])
	if len(schedules) != 1 {
		return fmt.Errorf("the run needs one schedule")
	}
	if cron, _ := asMap(schedules[0])["cron"].(string); !dailyCron.MatchString(cron) {
		return fmt.Errorf("cron %q does not fire every day", cron)
	}
	input := asMap(asMap(asMap(triggers["workflow_dispatch"])["inputs"])["revision"])
	if input["required"] != true || input["type"] != "string" {
		return fmt.Errorf("a dispatch must name its revision")
	}
	if !reflect.DeepEqual(workflow["permissions"], yamlMap{"contents": "read"}) {
		return fmt.Errorf("workflow permissions must stay contents: read")
	}
	jobs := jobsOf(workflow)
	if err := onlyKeys(jobs, "dispatch-dev", "scan", "report"); err != nil {
		return fmt.Errorf("jobs: %w", err)
	}

	// No other keys: an if, a continue-on-error, a matrix or a job name would change what the
	// release gate reads.
	scan := asMap(jobs["scan"])
	if err := onlyKeys(scan, "runs-on", "timeout-minutes", "env", "steps"); err != nil {
		return fmt.Errorf("scan: %w", err)
	}
	if scan["runs-on"] != macFallback("latest") || !reflect.DeepEqual(scan["env"], yamlMap{"REVISION": revision}) {
		return fmt.Errorf("scan must test the titled revision on the free macOS runner except on attempt 3")
	}
	steps := stepsOf(scan)
	if len(steps) != 5 {
		return fmt.Errorf("scan must have exactly five steps, has %d", len(steps))
	}
	if err := onlyKeys(steps[0], "name", "env", "run"); err != nil {
		return fmt.Errorf("the revision guard must run first and unconditionally: %w", err)
	}
	for index, want := range []yamlMap{
		{"name": "Check out the exact revision", "uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
			"with": yamlMap{"ref": "${{ env.REVISION }}", "persist-credentials": false}},
		{"uses": "actions/setup-go@b7ad1dad31e06c5925ef5d2fc7ad053ef454303e", "with": yamlMap{"go-version-file": "go.mod", "cache": false}},
		{"name": "Scanner tests", "run": scannerTestsRun},
		{"name": "File synchronization tests", "run": fileSyncTestsRun},
	} {
		if !reflect.DeepEqual(steps[index+1], want) {
			return fmt.Errorf("scan step %d changed: %v", index+2, steps[index+1])
		}
	}

	dispatch := asMap(jobs["dispatch-dev"])
	if dispatch["if"] != "github.event_name == 'schedule'" || !reflect.DeepEqual(dispatch["permissions"], yamlMap{"actions": "write", "contents": "read"}) {
		return fmt.Errorf("dispatch-dev must run on the schedule only, with actions: write")
	}
	dispatchSteps := stepsOf(dispatch)
	if len(dispatchSteps) != 1 || dispatchSteps[0]["uses"] != nil ||
		!strings.Contains(fmt.Sprint(dispatchSteps[0]["run"]), `gh workflow run macos-scan.yml --ref dev -f revision="$sha"`) {
		return fmt.Errorf("dispatch-dev must only dispatch the dev head on dev: dev code never runs in main's cache scope (#1605)")
	}

	report := asMap(jobs["report"])
	if !reflect.DeepEqual(yamlNeedsOf(report), []string{"dispatch-dev", "scan"}) ||
		report["if"] != "always() && (github.event_name == 'schedule' || github.actor == 'github-actions[bot]')" ||
		!reflect.DeepEqual(report["permissions"], yamlMap{"actions": "read", "contents": "read", "issues": "write"}) {
		return fmt.Errorf("report must follow every daily run, whatever its result, and hold only issues: write")
	}
	reportSteps := stepsOf(report)
	if len(reportSteps) != 2 || !reflect.DeepEqual(reportSteps[0]["with"], yamlMap{"ref": "${{ github.event.repository.default_branch }}", "persist-credentials": false}) ||
		reportSteps[1]["run"] != "./scripts/ci/report-macos-scan-status.sh" || asMap(reportSteps[1]["env"])["DISPATCH"] != "${{ needs.dispatch-dev.result }}" {
		return fmt.Errorf("report must run main's copy of the reporter with the dispatch result")
	}
	for name, raw := range jobs {
		if asMap(raw)["continue-on-error"] != nil {
			return fmt.Errorf("%s fails open", name)
		}
		for _, step := range stepsOf(asMap(raw)) {
			if step["continue-on-error"] != nil || step["if"] != nil {
				return fmt.Errorf("%s has a conditional or fail-open step", name)
			}
		}
	}
	return nil
}

func TestMacOSScanWorkflow(t *testing.T) {
	if err := checkMacOSScan(readYAMLMap(t, "macos-scan.yml")); err != nil {
		t.Fatal(err)
	}
	job := func(w yamlMap, name string) yamlMap { return asMap(jobsOf(w)[name]) }
	for name, mutate := range map[string]func(yamlMap){
		"title without the commit":   func(w yamlMap) { w["run-name"] = "macos-scan" },
		"title of another commit":    func(w yamlMap) { w["run-name"] = "macos-scan ${{ github.sha }}" },
		"checkout of another commit": func(w yamlMap) { asMap(stepsOf(job(w, "scan"))[1]["with"])["ref"] = "main" },
		"tested revision differs":    func(w yamlMap) { job(w, "scan")["env"] = yamlMap{"REVISION": "${{ github.sha }}"} },
		"weekly instead of daily":    func(w yamlMap) { asMap(asList(asMap(w["on"])["schedule"])[0])["cron"] = "11 5 * * 1" },
		"pull request trigger":       func(w yamlMap) { asMap(w["on"])["pull_request"] = yamlMap{} },
		"scan always paid":           func(w yamlMap) { job(w, "scan")["runs-on"] = "blacksmith-6vcpu-macos-latest" },
		"scan on Linux":              func(w yamlMap) { job(w, "scan")["runs-on"] = "ubuntu-latest" },
		"scan may fail":              func(w yamlMap) { job(w, "scan")["continue-on-error"] = true },
		"scan is conditional":        func(w yamlMap) { job(w, "scan")["if"] = "github.event_name == 'schedule'" },
		"scanner tests narrowed":     func(w yamlMap) { stepsOf(job(w, "scan"))[3]["run"] = "go test ./internal/repscan" },
		"file sync tests fail open":  func(w yamlMap) { stepsOf(job(w, "scan"))[4]["run"] = fileSyncTestsRun + "true\n" },
		"file sync tests skipped":    func(w yamlMap) { stepsOf(job(w, "scan"))[4]["if"] = "false" },
		"dev code on main": func(w yamlMap) {
			stepsOf(job(w, "dispatch-dev"))[0]["run"] = "gh workflow run macos-scan.yml --ref main"
		},
		"report only after a pass":     func(w yamlMap) { job(w, "report")["if"] = "github.event_name == 'schedule'" },
		"report misses the dispatch":   func(w yamlMap) { delete(asMap(stepsOf(job(w, "report"))[1]["env"]), "DISPATCH") },
		"reporter from the dev branch": func(w yamlMap) { delete(asMap(stepsOf(job(w, "report"))[0]["with"]), "ref") },
	} {
		t.Run(name, func(t *testing.T) {
			workflow := readYAMLMap(t, "macos-scan.yml")
			mutate(workflow)
			if err := checkMacOSScan(workflow); err == nil {
				t.Fatal("mutation was accepted")
			}
		})
	}
}

// The guard runs before any checkout: a fork's commit is readable by SHA in this repository too.
func TestMacOSScanGuardRunsOnlyBranchCommits(t *testing.T) {
	guard, _ := stepsOf(asMap(jobsOf(readYAMLMap(t, "macos-scan.yml"))["scan"]))[0]["run"].(string)
	sha := strings.Repeat("a", 40)
	for name, tt := range map[string]struct {
		revision, ref, status string
		accept                bool
	}{
		"main's head":           {sha, "refs/heads/main", "identical", true},
		"older main commit":     {sha, "refs/heads/main", "ahead", true},
		"dev commit on dev":     {sha, "refs/heads/dev", "ahead", true},
		"fork commit":           {sha, "refs/heads/main", "diverged", false},
		"commit ahead of main":  {sha, "refs/heads/main", "behind", false},
		"unreadable comparison": {sha, "refs/heads/main", "", false},
		"feature branch":        {sha, "refs/heads/feature", "identical", false},
		"tag named main":        {sha, "refs/tags/main", "identical", false},
		"short SHA":             {"aaaaaaa", "refs/heads/main", "identical", false},
		"branch name":           {"main", "refs/heads/main", "identical", false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stub := "#!/bin/sh\n[ \"$2\" = \"repos/o/r/compare/$REVISION...$GITHUB_REF\" ] || exit 9\n[ -n \"$STATUS\" ] || exit 1\necho \"$STATUS\"\n"
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o755); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-c", guard)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"),
				"REVISION="+tt.revision, "GITHUB_REF="+tt.ref, "GITHUB_REF_NAME=x", "GH_REPO=o/r", "STATUS="+tt.status)
			if out, err := cmd.CombinedOutput(); (err == nil) != tt.accept {
				t.Fatalf("accept=%v, got %v: %s", tt.accept, err, out)
			}
		})
	}
}

// Every path to a stable release goes through require-green-main.sh, which requires the macOS
// run. Nightlies and promotions must not: a missing Mac may not stop them.
func TestOnlyStableReleasesRequireTheMacOSRun(t *testing.T) {
	read := func(path string) string {
		raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), path))
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	if !strings.Contains(read("scripts/release/require-green-main.sh"), "\nprove macos ") {
		t.Fatal("require-green-main.sh no longer requires the macOS run")
	}
	for path, call := range map[string]string{
		".github/workflows/release.yml":           `run: ./scripts/release/require-green-main.sh "$GITHUB_REPOSITORY" "$GITHUB_SHA"`,
		"scripts/release/stable-ceremony.sh":      "\n\t\t\"$script_dir/require-green-main.sh\" \"$repository\" \"$commit\"\n",
		"scripts/release/ceremony.sh":             "\n\t\"$script_dir/require-green-main.sh\" \"$repository\" \"$commit\"\n",
		"scripts/release/require-signed-tag.sh":   "\n\"$script_dir/require-green-main.sh\" \"$repository\" \"$commit\"\n",
		"scripts/release/publish-stable-draft.sh": "\n\"$script_dir/require-signed-tag.sh\" \"$repository\" \"$tag\" \"$commit\"\n",
		"scripts/release/security-patch-plan.sh":  `: "${GREEN_BIN:=$script_dir/require-green-main.sh}"`,
	} {
		if !strings.Contains(read(path), call) {
			t.Errorf("%s lost its call of the stable gate", path)
		}
	}
	for _, path := range []string{
		".github/workflows/ci.yml", ".github/workflows/ci-merge-group.yml", ".github/workflows/ci-dev.yml", ".github/workflows/ci-main.yml",
		".github/workflows/nightly.yml", ".github/workflows/nightly-manual.yml", ".github/workflows/nightly-promote.yml",
		"scripts/release/nightly-promote.sh", "scripts/release/promotion-health.sh", "scripts/release/configure-dev.sh",
	} {
		for _, banned := range []string{"/require-green-main", "/require-signed-tag", "--mode macos", "runs-on: macos-latest", "gh workflow run macos-scan"} {
			if strings.Contains(read(path), banned) {
				t.Errorf("%s contains %q: a missing Mac could stop it", path, banned)
			}
		}
	}
}
