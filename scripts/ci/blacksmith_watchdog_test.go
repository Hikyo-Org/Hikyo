package ci_test

import (
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// blacksmithStub answers gh api from $STUB: one file per endpoint, or numbered files that advance
// with each call and then repeat the last. --jq runs the real filter.
const blacksmithStub = `#!/usr/bin/env bash
set -euo pipefail
filter=. url=
while (($#)); do case $1 in api) ;; --jq) filter=$2; shift ;; -X) url="$2 " ; shift ;; -f) url+=" $2"; shift ;; *) url+=$1 ;; esac; shift; done
case $url in
'POST repos/o/r/actions/workflows/ci-blacksmith-watchdog.yml/dispatches ref=main') name=dispatch ;;
rate_limit) name=rate ;;
*artifacts/*/zip) name=zip ;;
*artifacts*) name=artifacts ;;
*runs\?status=pending*) name=pending ;;
*runs\?status=queued*) name=queued ;;
*runs\?status=in_progress*) name=in_progress ;;
*ci-blacksmith-watchdog.yml/runs*) name=ticks ;;
*/jobs*) name=jobs ;;
*actions/runs/9) name=run ;;
*) echo "unexpected gh call: $url" >&2; exit 2 ;;
esac
echo "$name" >>"$STUB/calls"
n=$(grep -cx "$name" "$STUB/calls")
while [[ $n -gt 0 && ! -e $STUB/$name.$n ]]; do n=$((n - 1)); done
[[ $(<"$STUB/$name.$n") != fail ]] || { echo 'gh: Bad Gateway (HTTP 502)' >&2; exit 1; }
[[ $(<"$STUB/$name.$n") != gone ]] || { echo 'gh: Not Found (HTTP 404)' >&2; exit 1; }
jq -r "$filter" "$STUB/$name.$n"
`

// runBlacksmithStep runs one step's script as Actions does and returns its GITHUB_OUTPUT.
func runBlacksmithStep(t *testing.T, file, jobName, stepName string, responses map[string]string, env ...string) (string, string) {
	t.Helper()
	workflow, _ := readWorkflowFile(t, file)
	script := ""
	for _, value := range workflow["jobs"].(map[string]any)[jobName].(map[string]any)["steps"].([]any) {
		if step, _ := value.(map[string]any); step["name"] == stepName {
			script, _ = step["run"].(string)
		}
	}
	if script == "" {
		t.Fatalf("%s has no %q step in %s", file, stepName, jobName)
	}
	dir := t.TempDir()
	write := func(name, content string, mode os.FileMode) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
	}
	write("gh", blacksmithStub, 0o755)
	write("sleep", "#!/bin/sh\necho sleep >>\"$STUB/calls\"\n", 0o755)
	write("unzip", "#!/bin/sh\necho run 9 1\n", 0o755)
	write("zip.1", "{}", 0o644)
	write("rate.1", `{"resources":{"core":{"remaining":900},"graphql":{"remaining":900}}}`, 0o644)
	write("artifacts.1", `{"artifacts":[]}`, 0o644)
	for name, content := range responses {
		write(name, content, 0o644)
	}
	command := exec.CommandContext(t.Context(), "bash", "-e", "-c", script)
	command.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB="+dir,
		"RUNNER_TEMP="+dir, "GITHUB_OUTPUT="+filepath.Join(dir, "output"), "GH_REPO=o/r")
	command.Env = append(command.Env, env...)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", stepName, err, out)
	}
	output, err := os.ReadFile(filepath.Join(dir, "output"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "calls"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(output), string(calls)
}

func blacksmithRun(id int, event, status, conclusion string, age time.Duration) string {
	return fmt.Sprintf(`{"id":%d,"run_attempt":1,"event":%q,"status":%q,"conclusion":%s,"path":".github/workflows/ci-merge-group.yml","created_at":%q}`,
		id, event, status, conclusion, time.Now().Add(-age).UTC().Format(time.RFC3339))
}

func TestPickerWaitsForTheWatchdogItsRunStarted(t *testing.T) {
	ticks := func(runs ...string) string { return `{"workflow_runs":[` + strings.Join(runs, ",") + `]}` }
	verdict := func(conclusion string) string {
		return `{"jobs":[{"steps":[]},{"steps":[{"name":"Blacksmith available","conclusion":` + conclusion + `}]}]}`
	}
	running := blacksmithRun(7, "workflow_run", "in_progress", "null", time.Minute)
	for name, tc := range map[string]struct {
		responses  map[string]string
		env        string
		blacksmith bool
		sleeps     int
	}{
		"verdict of a tick whose next job still waits": {responses: map[string]string{"ticks.1": ticks(running), "jobs.1": verdict(`"success"`)}, blacksmith: true},
		"tick not created yet, then running, then available": {responses: map[string]string{
			"ticks.1": ticks(), "ticks.2": ticks(running), "jobs.1": verdict("null"), "jobs.2": verdict(`"success"`)}, blacksmith: true, sleeps: 2},
		"a refused trigger's skipped run is not the latest tick": {responses: map[string]string{
			"ticks.1": ticks(blacksmithRun(8, "workflow_run", "completed", `"skipped"`, 0), running), "jobs.1": verdict(`"success"`)}, blacksmith: true},
		"unavailable":             {responses: map[string]string{"ticks.1": ticks(running), "jobs.1": verdict(`"skipped"`)}},
		"finished with no answer": {responses: map[string]string{"ticks.1": ticks(blacksmithRun(7, "schedule", "completed", `"cancelled"`, time.Minute)), "jobs.1": verdict("null")}},
		"only a stale tick":       {responses: map[string]string{"ticks.1": ticks(blacksmithRun(7, "schedule", "completed", `"success"`, 46*time.Minute))}, sleeps: 8},
		"other event":             {responses: map[string]string{"ticks.1": ticks(blacksmithRun(7, "pull_request", "completed", `"success"`, time.Minute))}, sleeps: 8},
		"paused":                  {responses: map[string]string{"artifacts.1": `{"artifacts":[` + blacksmithRun(1, "", "", "null", time.Hour) + `]}`}},
		"paused during the wait": {responses: map[string]string{"ticks.1": ticks(), "ticks.2": ticks(running), "jobs.1": verdict(`"success"`),
			"artifacts.1": `{"artifacts":[]}`, "artifacts.2": `{"artifacts":[` + blacksmithRun(1, "", "", "null", time.Minute) + `]}`}, sleeps: 1},
		"near the reserve": {responses: map[string]string{"rate.1": `{"resources":{"core":{"remaining":519},"graphql":{"remaining":900}}}`}},
		"near the reserve after a wait": {responses: map[string]string{"ticks.1": ticks(), "ticks.2": ticks(running), "jobs.1": verdict(`"success"`),
			"rate.1": `{"resources":{"core":{"remaining":520}}}`, "rate.2": `{"resources":{"core":{"remaining":519}}}`}, sleeps: 1},
		"API error":      {responses: map[string]string{"ticks.1": "fail"}},
		"switched off":   {env: "SWITCH=off"},
		"daily race run": {env: "RACE_ONLY=true"},
		"workflow token": {env: "ACTOR=github-actions[bot]"},
		"rerun":          {env: "GITHUB_RUN_ATTEMPT=2"},
	} {
		t.Run(name, func(t *testing.T) {
			environment := []string{"SWITCH=on", "MACOS_SWITCH=", "RACE_ONLY=false", "ACTOR=someone", "GITHUB_RUN_ATTEMPT=1"}
			if tc.env != "" {
				environment = append(environment, tc.env) // the last value wins
				tc.responses = map[string]string{"ticks.1": ticks(running), "jobs.1": verdict(`"success"`)}
			}
			output, calls := runBlacksmithStep(t, "ci.yml", "changes", "Pick Blacksmith or GitHub-hosted", tc.responses, environment...)
			want := "linux=ubuntu-latest\n"
			if tc.blacksmith {
				want = "linux=blacksmith-4vcpu-ubuntu-2404\n"
			}
			want += "macos=macos-latest\n"
			if got := strings.Count(calls, "sleep\n"); output != want || got != tc.sleeps {
				t.Fatalf("output %q after %d waits, want %q after %d", output, got, want, tc.sleeps)
			}
		})
	}
}

// The macOS switch works alone: it reads no watchdog verdict and never moves a Linux job.
func TestPickerMovesTheMacLegOnItsOwnSwitch(t *testing.T) {
	const queue = "GITHUB_REF=refs/heads/gh-readonly-queue/main/pr-1-abc"
	paused := map[string]string{"artifacts.1": `{"artifacts":[` + blacksmithRun(1, "", "", "null", 23*time.Hour) + `]}`}
	for name, tc := range map[string]struct {
		env        []string
		responses  map[string]string
		blacksmith bool
	}{
		"merge group":         {blacksmith: true},
		"dev push":            {env: []string{"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/heads/dev"}, blacksmith: true},
		"an old pause":        {responses: map[string]string{"artifacts.1": `{"artifacts":[` + blacksmithRun(1, "", "", "null", 25*time.Hour) + `]}`}, blacksmith: true},
		"not set":             {env: []string{"MACOS_SWITCH="}},
		"switched off":        {env: []string{"MACOS_SWITCH=off"}},
		"only Linux is on":    {env: []string{"MACOS_SWITCH=", "SWITCH=on"}},
		"another value":       {env: []string{"MACOS_SWITCH=true"}},
		"manual main run":     {env: []string{"GITHUB_EVENT_NAME=workflow_dispatch", "GITHUB_REF=refs/heads/main"}},
		"weekly main run":     {env: []string{"GITHUB_EVENT_NAME=schedule", "GITHUB_REF=refs/heads/main"}},
		"tag push":            {env: []string{"GITHUB_EVENT_NAME=push", "GITHUB_REF=refs/tags/v1.2.3"}},
		"daily race run":      {env: []string{"RACE_ONLY=true"}},
		"workflow token":      {env: []string{"ACTOR=github-actions[bot]"}},
		"rerun":               {env: []string{"GITHUB_RUN_ATTEMPT=2"}},
		"paused":              {responses: paused},
		"pause list unread":   {responses: map[string]string{"artifacts.1": "fail"}},
		"rate limit unread":   {responses: map[string]string{"rate.1": "fail"}},
		"near the rate limit": {responses: map[string]string{"rate.1": `{"resources":{"core":{"remaining":519}}}`}},
	} {
		t.Run(name, func(t *testing.T) {
			environment := append([]string{"SWITCH=", "MACOS_SWITCH=on", "RACE_ONLY=false", "ACTOR=someone", "GITHUB_RUN_ATTEMPT=1",
				"GITHUB_EVENT_NAME=merge_group", queue}, tc.env...) // the last value wins
			responses := map[string]string{"ticks.1": `{"workflow_runs":[]}`}
			maps.Copy(responses, tc.responses)
			output, _ := runBlacksmithStep(t, "ci.yml", "changes", "Pick Blacksmith or GitHub-hosted", responses, environment...)
			want := "linux=ubuntu-latest\nmacos=macos-latest\n"
			if tc.blacksmith {
				want = "linux=ubuntu-latest\nmacos=blacksmith-6vcpu-macos-26\n"
			}
			if output != want {
				t.Fatalf("output %q, want %q", output, want)
			}
		})
	}
}

func TestWatchdogKeepsTickingWhileARunIsActive(t *testing.T) {
	runs := func(run string) string { return `{"workflow_runs":[` + run + `]}` }
	workflow, _ := readWorkflowFile(t, "ci-blacksmith-watchdog.yml")
	stuckJobs := workflow["jobs"].(map[string]any)["rescue"].(map[string]any)["env"].(map[string]any)["STUCK_JOBS"].(string)
	queuedOn := func(label string, age time.Duration) string {
		return fmt.Sprintf(`{"jobs":[{"id":1,"status":"queued","labels":[%q],"created_at":%q}]}`, label, time.Now().Add(-age).UTC().Format(time.RFC3339))
	}
	queuedJob := func(age time.Duration) string { return queuedOn("blacksmith-4vcpu-ubuntu-2404", age) }
	now := time.Now().UTC().Format(time.RFC3339)
	pause := fmt.Sprintf(`{"artifacts":[{"id":3,"expired":false,"created_at":%q,"workflow_run":{"head_branch":"main","head_repository_id":1,"repository_id":1}}]}`, now)
	recorded := func(event string) string {
		return strings.TrimSuffix(blacksmithRun(9, event, "completed", `"cancelled"`, time.Hour), "}") + fmt.Sprintf(`,"updated_at":%q}`, now)
	}
	for name, tc := range map[string]struct {
		responses     map[string]string
		active, found bool
	}{
		"nothing runs":             {},
		"a run waits its turn":     {responses: map[string]string{"pending.1": runs(blacksmithRun(5, "push", "pending", "null", time.Minute))}, active: true},
		"a run is queued":          {responses: map[string]string{"queued.1": runs(blacksmithRun(5, "push", "queued", "null", time.Minute))}, active: true},
		"a pull request's run":     {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "pull_request", "in_progress", "null", 20*time.Minute)), "jobs.1": queuedJob(11 * time.Minute)}},
		"a run just started":       {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "merge_group", "in_progress", "null", time.Minute))}, active: true},
		"an older run is fine":     {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "merge_group", "in_progress", "null", 20*time.Minute)), "jobs.1": queuedJob(time.Minute)}, active: true},
		"an older run is stuck":    {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "merge_group", "in_progress", "null", 20*time.Minute)), "jobs.1": queuedJob(11 * time.Minute)}, active: true, found: true},
		"a stuck macOS leg":        {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "merge_group", "in_progress", "null", 20*time.Minute)), "jobs.1": queuedOn("blacksmith-6vcpu-macos-26", 11*time.Minute)}, active: true, found: true},
		"GitHub's own Mac is late": {responses: map[string]string{"in_progress.1": runs(blacksmithRun(5, "merge_group", "in_progress", "null", 20*time.Minute)), "jobs.1": queuedOn("macos-latest", 11*time.Minute)}, active: true},
		"a rerun is owed":          {responses: map[string]string{"artifacts.1": pause, "run.1": recorded("merge_group")}, active: true},
		"a recorded pull request":  {responses: map[string]string{"artifacts.1": pause, "run.1": recorded("pull_request")}},
		"a recorded run is unread": {responses: map[string]string{"artifacts.1": pause, "run.1": "fail"}, active: true},
		"a recorded run is gone":   {responses: map[string]string{"artifacts.1": pause, "run.1": "gone"}},
		"a pause is unread":        {responses: map[string]string{"artifacts.1": pause, "zip.1": "fail"}, active: true},
		"a pause is gone":          {responses: map[string]string{"artifacts.1": pause, "zip.1": "gone"}},
		"deferred, so not known":   {responses: map[string]string{"rate.1": `{"resources":{"core":{"remaining":502}}}`}, active: true},
	} {
		t.Run(name, func(t *testing.T) {
			responses := map[string]string{"pending.1": runs(""), "queued.1": runs(""), "in_progress.1": runs("")}
			maps.Copy(responses, tc.responses)
			output, _ := runBlacksmithStep(t, "ci-blacksmith-watchdog.yml", "rescue", "Find runs stuck in the Blacksmith queue", responses, "STUCK_JOBS="+stuckJobs)
			got := map[string]string{}
			for _, line := range strings.Fields(output) {
				key, value, _ := strings.Cut(line, "=")
				got[key] = value // as Actions does, the last write wins
			}
			if got["active"] != fmt.Sprint(tc.active) || got["found"] != fmt.Sprint(tc.found) {
				t.Fatalf("active=%s found=%s, want %t and %t\n%s", got["active"], got["found"], tc.active, tc.found, output)
			}
		})
	}
}

func TestWatchdogRetriesTheNextTick(t *testing.T) {
	_, calls := runBlacksmithStep(t, "ci-blacksmith-watchdog.yml", "next", "Start the next tick in 11 minutes",
		map[string]string{"dispatch.1": "fail", "dispatch.2": "{}"})
	if want := "sleep\ndispatch\nsleep\ndispatch\n"; calls != want {
		t.Fatalf("calls %q, want %q", calls, want)
	}
}

// The watchdog holds the Blacksmith token and actions: write, and a pull request can start a run under
// any workflow name. So its triggers and everything around its jobs' steps are pinned whole: a change
// here is a reviewed security change (docs/development/ci.md, "Blacksmith runners").
func TestWatchdogTriggersAndPrivilegesArePinned(t *testing.T) {
	workflow, raw := readWorkflowFile(t, "ci-blacksmith-watchdog.yml")
	const (
		onMain  = "github.ref == 'refs/heads/main' && "
		trusted = `(github.event_name != 'workflow_run' || contains(fromJSON('["merge_group", "push", "schedule", "workflow_dispatch"]'), github.event.workflow_run.event))`
	)
	header := func(job map[string]any) map[string]any {
		out := maps.Clone(job)
		delete(out, "steps")
		delete(out, "env")
		if condition, ok := out["if"].(string); ok {
			out["if"] = strings.Join(strings.Fields(condition), " ")
		}
		return out
	}
	// Every other top-level key too: a workflow-level concurrency group could cancel a waiting next job.
	got := maps.Clone(workflow)
	delete(got, "jobs")
	for name, job := range workflow["jobs"].(map[string]any) {
		got[name] = header(job.(map[string]any))
	}
	write := map[string]any{"actions": "write"}
	want := map[string]any{
		"name": "ci-blacksmith-watchdog",
		"on": map[string]any{
			"schedule":          []any{map[string]any{"cron": "33 * * * *"}},
			"workflow_dispatch": nil,
			"workflow_run":      map[string]any{"workflows": []any{"trusted-merge-ci", "ci-dev", "ci-main"}, "types": []any{"requested"}},
		},
		"permissions": map[string]any{"contents": "read"},
		"limits": map[string]any{
			"if": "vars.CI_BLACKSMITH == 'on' && " + onMain + trusted, "runs-on": "ubuntu-latest", "timeout-minutes": 5,
			"permissions": map[string]any{}, "outputs": map[string]any{"available": "${{ steps.limits.outputs.available }}"},
		},
		"rescue": map[string]any{
			"needs": "limits", "if": "!cancelled() && (vars.CI_BLACKSMITH != '' || vars.CI_BLACKSMITH_MACOS != '') && " + onMain + trusted, "runs-on": "ubuntu-latest", "timeout-minutes": 15,
			"concurrency": map[string]any{"group": "ci-blacksmith-watchdog", "cancel-in-progress": false},
			"permissions": write, "outputs": map[string]any{"active": "${{ steps.stuck.outputs.active }}"},
		},
		"next": map[string]any{
			"needs":   "rescue",
			"if":      "!cancelled() && needs.rescue.result != 'skipped' && (github.event_name == 'workflow_run' || needs.rescue.outputs.active == 'true')",
			"runs-on": "ubuntu-latest", "timeout-minutes": 80,
			"concurrency": map[string]any{"group": "ci-blacksmith-watchdog-next", "cancel-in-progress": true},
			"permissions": write,
		},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("triggers or job privileges changed:\n got %v\nwant %v", got, want)
	}
	if strings.Count(strings.ToLower(string(raw)), "secrets") != 1 {
		t.Fatal("only the limits job may read a secret, once")
	}
	if strings.Count(string(raw), `| select(.event | IN("merge_group", "push", "schedule", "workflow_dispatch"))`) != 2 {
		t.Fatal("the scan and the replay must both ignore a pull request's run")
	}
	steps := workflow["jobs"].(map[string]any)["rescue"].(map[string]any)["steps"].([]any)
	verdict := map[string]any{
		"name": "Blacksmith available",
		"if":   "needs.limits.outputs.available == 'true' && steps.stuck.outputs.scanned == 'true' && steps.stuck.outputs.found == 'false'",
		"run":  `echo "Blacksmith runners are available to ci.yml."`,
	}
	if got := steps[len(steps)-1]; !reflect.DeepEqual(got, verdict) {
		t.Fatalf("the step ci.yml reads as the verdict changed:\n got %v\nwant %v", got, verdict)
	}
	for name, job := range workflow["jobs"].(map[string]any) {
		for _, value := range job.(map[string]any)["steps"].([]any) {
			step := value.(map[string]any)
			if script, _ := step["run"].(string); strings.Contains(script, "${{") {
				t.Errorf("%s: %v expands an expression inside its script", name, step["name"])
			}
			if uses, _ := step["uses"].(string); uses != "" && !strings.HasPrefix(uses, "actions/upload-artifact@") {
				t.Errorf("%s uses %s; it may only upload the pause artifact", name, uses)
			}
		}
	}
}
