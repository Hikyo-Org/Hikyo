package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

// macFallback is the only runs-on a macOS test job may have: GitHub's free Mac, except Blacksmith on attempt 3.
func macFallback(version string) string {
	return "${{ github.run_attempt == 3 && 'blacksmith-6vcpu-macos-" + version + "' || 'macos-" + version + "' }}"
}

// Nightly and stable releases hold the Apple signing key, so none of their jobs may leave GitHub.
func TestReleasesNeverUseTheFallbackRunner(t *testing.T) {
	for _, name := range []string{"nightly.yml", "release.yml"} {
		if _, raw := readWorkflowFile(t, name); strings.Contains(strings.ToLower(string(raw)), "blacksmith") {
			t.Errorf("%s names Blacksmith", name)
		}
	}
}

func TestMacOSRetryWorkflow(t *testing.T) {
	workflow := readYAMLMap(t, "ci-macos-retry.yml")
	job := asMap(jobsOf(workflow)["retry"])
	steps := stepsOf(job)
	if len(jobsOf(workflow)) != 1 || len(steps) != 1 || steps[0]["uses"] != nil ||
		!reflect.DeepEqual(workflow["permissions"], yamlMap{}) || !reflect.DeepEqual(job["permissions"], yamlMap{"actions": "write"}) {
		t.Fatal("the retry must be one step that checks nothing out and holds only actions: write")
	}
	trigger := yamlMap{
		"workflow_run": yamlMap{"workflows": []any{"ci-advisory", "macos-scan", "nightly-desktop", "nightly-release"}, "types": []any{"completed"}},
		"schedule":     []any{yamlMap{"cron": "47 */2 * * *"}},
	}
	if !reflect.DeepEqual(workflow["on"], trigger) || job["if"] !=
		"github.ref == 'refs/heads/main' && (github.event_name == 'schedule' || github.event.workflow_run.conclusion == 'failure')" {
		t.Fatal("the retry must follow every failed run of the four workflows and sweep on a schedule")
	}
	// Each name must exist, or its runs are silently never retried.
	names := map[any]bool{}
	files, err := filepath.Glob(filepath.Join(repositoryRoot(t), ".github/workflows/*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		names[readYAMLMap(t, filepath.Base(file))["name"]] = true
	}
	for _, name := range asList(asMap(asMap(workflow["on"])["workflow_run"])["workflows"]) {
		if !names[name] {
			t.Errorf("no workflow is named %v", name)
		}
	}
	script, _ := steps[0]["run"].(string)

	const (
		noMac   = `{"conclusion":"cancelled","runner_name":"","steps":[],"labels":["macos-15"]}`
		noLinux = `{"conclusion":"cancelled","runner_name":"","steps":[],"labels":["ubuntu-latest"]}`
		redMac  = `{"conclusion":"failure","runner_name":"GitHub Actions 1","steps":[{}],"labels":["macos-15"]}`
		stopped = `{"conclusion":"cancelled","runner_name":"GitHub Actions 1","steps":[{}],"labels":["macos-15"]}`
		first   = `"status":"completed","conclusion":"failure","run_attempt":1,"event":"schedule","path":".github/workflows/macos-scan.yml"`
		nightly = `"status":"completed","conclusion":"failure","run_attempt":1,"event":"schedule","path":".github/workflows/nightly.yml","workflow_id":5,"head_branch":"main","head_repository":{"id":7}`
		pull    = `"path":".github/workflows/ci-advisory.yml","status":"completed","conclusion":"failure","run_attempt":2,"event":"pull_request","workflow_id":5,"head_branch":"b","head_repository":{"id":7}`
	)
	for name, tt := range map[string]struct {
		id, run, jobs, newest, sweep, left string
		rerun, fails                       bool
	}{
		"no Mac":                     {id: "9", run: first, jobs: noMac, rerun: true},
		"no Mac and a red test":      {id: "9", run: first, jobs: noMac + "," + redMac, rerun: true},
		"sweep, dev scan":            {run: first, jobs: noMac, newest: "9", sweep: "macos-scan.yml/runs?branch=dev&actor=github-actions%5Bbot%5D", rerun: true},
		"sweep, main scan":           {run: first, jobs: noMac, newest: "9", sweep: "macos-scan.yml/runs?branch=main&event=schedule", rerun: true},
		"sweep, desktop":             {run: first, jobs: noMac, newest: "9", sweep: "nightly-desktop.yml/runs?branch=main", rerun: true},
		"sweep, manual nightly":      {run: first, jobs: noMac, newest: "9", sweep: "nightly.yml/runs?branch=main", rerun: true},
		"sweep finds no run":         {},
		"newest pull request run":    {id: "9", run: pull, jobs: noMac, newest: "9", rerun: true},
		"superseded pull request":    {id: "9", run: pull, jobs: noMac, newest: "10"},
		"tests failed on a Mac":      {id: "9", run: first, jobs: redMac},
		"job cancelled while it ran": {id: "9", run: first, jobs: stopped},
		"cancelled as it started":    {id: "9", run: first, jobs: strings.Replace(noMac, `{`, `{"runner_id":4,`, 1)},
		"no Linux runner":            {id: "9", run: first, jobs: noLinux},
		"third attempt":              {id: "9", run: strings.Replace(first, `:1`, `:3`, 1), jobs: noMac},
		"fifth nightly attempt":      {id: "9", run: strings.Replace(nightly, `:1`, `:5`, 1), jobs: noMac, newest: "9", rerun: true},
		"sixth nightly attempt":      {id: "9", run: strings.Replace(nightly, `:1`, `:6`, 1), jobs: noMac, newest: "9"},
		"superseded nightly":         {id: "9", run: nightly, jobs: noMac, newest: "10"},
		"scan of another commit":     {id: "9", run: first, jobs: noMac, newest: "10", rerun: true},
		"rerun already started":      {id: "9", run: strings.Replace(first, "completed", "queued", 1), jobs: noMac},
		"run was cancelled":          {id: "9", run: strings.Replace(first, "failure", "cancelled", 1), jobs: noMac},
		"API window nearly spent":    {id: "9", run: first, jobs: noMac, left: "517", fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			stub := `#!/usr/bin/env bash
set -euo pipefail
filter=. url=
while (($#)); do case $1 in api) ;; --jq) filter=$2; shift ;; -X) url="$2 "; shift ;; -f | -F) shift ;; *) url+=$1 ;; esac; shift; done
case $url in
rate_limit) body='{"resources":{"core":{"remaining":'$LEFT'},"graphql":{"remaining":1000}}}' ;;
"repos/o/r/actions/workflows/${SWEEP:-none}&per_page=1") body="{\"workflow_runs\":[{\"id\":$NEWEST}]}" ;;
# Another fork's newer run on the same branch name comes first.
'GET repos/o/r/actions/workflows/5/runs') body='{"workflow_runs":[{"id":11,"head_repository":{"id":8}}'${NEWEST:+",{\"id\":$NEWEST,\"head_repository\":{\"id\":7}}"}']}' ;;
repos/o/r/actions/runs/9) body="{$RUN}" ;;
repos/o/r/actions/runs/9/jobs*) body="{\"jobs\":[$JOBS]}" ;;
'POST repos/o/r/actions/runs/9/rerun-failed-jobs') touch "$RERUN"; exit ;;
*runs\?branch=*) body='{"workflow_runs":[]}' ;;
*) echo "unexpected gh call: $url" >&2; exit 2 ;;
esac
jq -r "$filter" <<<"$body"
`
			if err := writeExecutable(filepath.Join(dir, "gh"), []byte(stub)); err != nil {
				t.Fatal(err)
			}
			if tt.left == "" {
				tt.left = "1000"
			}
			cmd := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "GH_REPO=o/r",
				"RUN_ID="+tt.id, "RUN="+tt.run, "JOBS="+tt.jobs, "NEWEST="+tt.newest, "SWEEP="+tt.sweep, "LEFT="+tt.left, "RERUN="+filepath.Join(dir, "rerun"))
			out, err := cmd.CombinedOutput()
			if (err != nil) != tt.fails {
				t.Fatalf("fails=%v, got %v: %s", tt.fails, err, out)
			}
			if _, err := os.Stat(filepath.Join(dir, "rerun")); (err == nil) != tt.rerun {
				t.Fatalf("rerun=%v, got %v: %s", tt.rerun, err == nil, out)
			}
		})
	}
}
