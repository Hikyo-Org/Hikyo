package ci_test

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

// The repository's Actions cache has a 10 GB limit that is not raised, by owner decision, and GitHub evicts by last
// access once it is passed. ci-cache-prune.yml removes the dead entries first: superseded entries of
// the listed regenerable families on main and dev, and idle pull-request entries. These tests pin its
// trust boundary and run the real script, with the real jq, against a fake `gh` that serves realistic
// API pages, so what it deletes is checked by what it deletes.

const (
	reusePruneWorkflow = ".github/workflows/ci-cache-prune.yml"
	reusePruneStep     = "Delete superseded and idle pull request caches"
	reusePruneReseed   = "Re-seed the race cache when it is missing"
	reusePruneGuard    = "(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || (github.event_name == 'workflow_run' && github.event.workflow_run.head_branch == 'main' && github.event.workflow_run.head_repository.full_name == github.repository)) && github.ref == 'refs/heads/main'"
)

// reusePruneWriters are the workflows whose completion on main triggers a prune: the writers of the
// listed families that either run PR code (ci-main reuses ci.yml) or are not ours to edit (CodeQL).
// The race and lint seeds are not here: they call the prune themselves right after their save (workflow_call).
var reusePruneWriters = []any{"CodeQL", "ci-main", "cache-seed-tools"}

func requireReusePruneWorkflow(workflow map[string]any) (string, error) {
	if !reflect.DeepEqual(workflow["on"], map[string]any{
		"workflow_dispatch": nil,
		"workflow_call":     nil,
		"schedule":          []any{map[string]any{"cron": "47 * * * *"}},
		"workflow_run":      map[string]any{"workflows": reusePruneWriters, "types": []any{"completed"}, "branches": []any{"main"}},
	}) {
		return "", fmt.Errorf("the prune runs only on a schedule, by hand or after a named cache writer finished, never on a pull request or a push")
	}
	if !reflect.DeepEqual(workflow["permissions"], map[string]any{}) {
		return "", fmt.Errorf("the workflow grants nothing by default")
	}
	if workflow["concurrency"] != nil {
		return "", fmt.Errorf("concurrency belongs to the job, after its guard, so skipped runs cannot replace a pending prune")
	}
	jobs, _ := workflow["jobs"].(map[string]any)
	if len(jobs) != 1 {
		return "", fmt.Errorf("the workflow is one prune job")
	}
	job, _ := jobs["prune"].(map[string]any)
	if job == nil || job["if"] != reusePruneGuard {
		return "", fmt.Errorf("prune must run only from a schedule or a manual run on main")
	}
	if !reflect.DeepEqual(job["concurrency"], map[string]any{"group": "ci-cache-prune-${{ github.workflow }}", "cancel-in-progress": false}) {
		return "", fmt.Errorf("runs must queue behind each other, not cancel a half-done prune")
	}
	if !reflect.DeepEqual(job["permissions"], map[string]any{"actions": "write"}) {
		return "", fmt.Errorf("prune must hold actions: write and nothing else")
	}
	for _, key := range []string{"needs", "container", "services", "strategy", "continue-on-error", "defaults"} {
		if job[key] != nil {
			return "", fmt.Errorf("prune must not set %s", key)
		}
	}
	if !reflect.DeepEqual(job["env"], map[string]any{"GH_TOKEN": "${{ github.token }}", "GH_REPO": "${{ github.repository }}"}) {
		return "", fmt.Errorf("prune takes the workflow token and repository only")
	}
	steps, _ := job["steps"].([]any)
	if len(steps) != 2 {
		return "", fmt.Errorf("prune is the prune script and the race re-seed: no checkout, no action, no repository code")
	}
	var runs []string
	// The re-seed runs only in the standalone prune: a seed's own call (workflow_call, where github.workflow is the
	// caller's name) must not fail that seed's run on a lookup error after its save and prune succeeded.
	guards := []any{nil, "github.workflow == 'cache-prune'"}
	for i, name := range []string{reusePruneStep, reusePruneReseed} {
		step, _ := steps[i].(map[string]any)
		run, _ := step["run"].(string)
		if step["name"] != name || run == "" || step["uses"] != nil || step["working-directory"] != nil || step["shell"] != nil || step["continue-on-error"] != nil || step["env"] != nil || step["if"] != guards[i] {
			return "", fmt.Errorf("prune must run its inline scripts with nothing from the repository: step %d", i)
		}
		runs = append(runs, run)
	}
	return runs[0], nil
}

// reusePruneReseedRun is the re-seed step's script, once requireReusePruneWorkflow has pinned its shape.
func reusePruneReseedRun(workflow map[string]any) string {
	steps := workflow["jobs"].(map[string]any)["prune"].(map[string]any)["steps"].([]any)
	return steps[1].(map[string]any)["run"].(string)
}

// runReseed runs the re-seed script against a fake gh that serves the race entries on main (the raw listing body)
// and the seed writers' run statuses through the real jq, and returns the dispatches it made and what it printed.
// A broken listing makes the fake gh fail the cache call.
func runReseed(script, listing string, statuses map[string][]string, broken bool) (dispatched []string, output string, err error) {
	dir, err := os.MkdirTemp("", "cache-reseed-test")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	files := map[string]string{"caches.json": listing}
	for _, workflow := range reseedWriters {
		runs := []map[string]string{}
		// A run is "<status>[:<conclusion>:<age>]", newest created first, as gh lists them; its age sets updatedAt, the
		// end of its last attempt.
		for _, run := range statuses[workflow] {
			fields := strings.Split(run+"::", ":")
			age, _ := time.ParseDuration(fields[2])
			runs = append(runs, map[string]string{"status": fields[0], "conclusion": fields[1], "updatedAt": time.Now().Add(-age).UTC().Format(time.RFC3339)})
		}
		raw, err := json.Marshal(runs)
		if err != nil {
			return nil, "", err
		}
		files[workflow+".json"] = string(raw)
	}
	files["gh"] = `#!/bin/sh
case "$*" in
	"api repos/o/r/actions/caches?ref=refs/heads/main&key=go-race-v2- --jq "*) [ -z "$FAKE_BROKEN" ] || exit 1; exec jq -r "$4" "$FAKE_DIR/caches.json" ;;
	"run list --workflow "*" --created >=2026-11-18 --limit 1000 --json "*" --jq "*) exec jq -r "${12}" "$FAKE_DIR/$4.json" ;;
	"workflow run "*) printf '%s\n' "$*" >>"$FAKE_DIR/dispatched" ;;
	*) echo "unexpected gh $*" >&2; exit 64 ;;
esac
`
	// Every run that can still be active or re-run was created in the last 31 days; any other window fails the fake.
	files["date"] = "#!/bin/sh\n[ \"$*\" = '-u -d 31 days ago +%F' ] || exit 64\necho 2026-11-18\n"
	for name, body := range files {
		if err := writeExecutable(filepath.Join(dir, name), []byte(body)); err != nil {
			return nil, "", err
		}
	}
	fault := ""
	if broken {
		fault = "1"
	}
	cmd := exec.CommandContext(context.Background(), "bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_DIR="+dir, "GH_TOKEN=t", "GH_REPO=o/r", "FAKE_BROKEN="+fault)
	out, runErr := cmd.CombinedOutput()
	if raw, readErr := os.ReadFile(filepath.Join(dir, "dispatched")); readErr == nil {
		dispatched = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	if runErr != nil {
		return dispatched, string(out), fmt.Errorf("%w: %s", runErr, out)
	}
	return dispatched, string(out), nil
}

// reseedWriters are the workflows of the ci-cache-seed-writers concurrency group, which the re-seed step must wait
// for; TestReusePruneReseedsAnEvictedRaceSeed ties the list to the workflows that hold that group.
var reseedWriters = []string{"ci-race-cache.yml", "ci-lint-cache.yml"}

func reseedListing(entries int) string {
	return fmt.Sprintf(`{"total_count": %d, "actions_caches": []}`, entries)
}

// requireReseedBehavior: an evicted race seed is asked for on main, once, with a warning, and only while no seed
// writer run is queued or running (a dispatch would replace a pending run of their shared group; a running one saves
// anyway). A listing that fails or answers something other than a count fails the step.
func requireReseedBehavior(script string) error {
	want := []string{"workflow run ci-race-cache.yml --ref main"}
	cases := []struct {
		name     string
		entries  int
		statuses map[string][]string
		want     []string
	}{
		{"race seed present", 1, nil, nil},
		{"race seed evicted", 0, map[string][]string{"ci-race-cache.yml": {"completed", "completed"}, "ci-lint-cache.yml": {"completed"}}, want},
		{"race seed queued", 0, map[string][]string{"ci-race-cache.yml": {"queued", "completed"}}, nil},
		{"race seed running", 0, map[string][]string{"ci-race-cache.yml": {"in_progress"}}, nil},
		{"lint seed pending in the shared group", 0, map[string][]string{"ci-lint-cache.yml": {"completed", "pending"}}, nil},
		{"lint seed running", 0, map[string][]string{"ci-lint-cache.yml": {"in_progress"}}, nil},
		{"race seed failed an hour ago", 0, map[string][]string{"ci-race-cache.yml": {"completed:failure:1h", "completed:success:20h"}}, nil},
		{"race seed failed seven hours ago", 0, map[string][]string{"ci-race-cache.yml": {"completed:failure:7h"}}, want},
		{"rerun of an older run failed an hour ago", 0, map[string][]string{"ci-race-cache.yml": {"completed:success:3h", "completed:failure:1h"}}, nil},
		{"race seed recovered after a failure", 0, map[string][]string{"ci-race-cache.yml": {"completed:success:1h", "completed:failure:2h"}}, want},
		{"race seed cancelled an hour ago", 0, map[string][]string{"ci-race-cache.yml": {"completed:cancelled:1h"}}, want},
		{"lint seed failed an hour ago", 0, map[string][]string{"ci-lint-cache.yml": {"completed:failure:1h"}}, want},
	}
	for _, c := range cases {
		got, out, err := runReseed(script, reseedListing(c.entries), c.statuses, false)
		if err != nil {
			return fmt.Errorf("%s: %w", c.name, err)
		}
		if !slices.Equal(got, c.want) {
			return fmt.Errorf("%s: dispatched %q, want %q", c.name, got, c.want)
		}
		if warned := strings.Contains(out, "::warning::no go-race-v2 entry on main: dispatching cache-seed-race"); warned != (c.want != nil) {
			return fmt.Errorf("%s: warning printed = %v, want it exactly when dispatching (output %q)", c.name, warned, out)
		}
		held := strings.Contains(out, "::warning::no go-race-v2 entry on main, but the last cache-seed-race attempt failed within six hours: not dispatching")
		if held != (c.name == "race seed failed an hour ago" || c.name == "rerun of an older run failed an hour ago") {
			return fmt.Errorf("%s: failure warning printed = %v (output %q)", c.name, held, out)
		}
	}
	for name, listing := range map[string]string{"a failed cache listing": reseedListing(0), "a listing without a count": `{"actions_caches": []}`} {
		got, _, err := runReseed(script, listing, nil, name == "a failed cache listing")
		if err == nil {
			return fmt.Errorf("%s must fail the step, but it succeeded (dispatched %q)", name, got)
		}
		if len(got) != 0 {
			return fmt.Errorf("%s must not dispatch, got %q: %w", name, got, err)
		}
	}
	return nil
}

func TestReusePruneReseedsAnEvictedRaceSeed(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, reusePruneWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	if _, err := requireReusePruneWorkflow(workflow); err != nil {
		t.Fatal(err)
	}
	script := reusePruneReseedRun(workflow)
	if err := requireReseedBehavior(script); err != nil {
		t.Fatal(err)
	}
	// The writers are listed before the cache is: a seed that publishes after a stale cache lookup must have been
	// running, so the writer listing sees it.
	if w, c := strings.Index(script, "for workflow in "), strings.Index(script, "actions/caches?"); w < 0 || c < 0 || w > c {
		t.Fatal("the re-seed step must list the seed writers before it looks the race cache up")
	}
	// The step waits for every workflow of the seed writers' group, and the fake serves those: a third writer in the
	// group must join the step's loop and this list.
	files, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var group []string
	for _, file := range files {
		w, _ := readWorkflowFile(t, filepath.Base(file))
		if c, _ := w["concurrency"].(map[string]any); c != nil && c["group"] == "ci-cache-seed-writers" {
			group = append(group, filepath.Base(file))
		}
	}
	loop := "for workflow in " + strings.Join(reseedWriters, " ") + "; do"
	if slices.Sort(group); !slices.Equal(group, slices.Sorted(slices.Values(reseedWriters))) || !strings.Contains(script, loop) {
		t.Fatalf("the re-seed step must wait for exactly the ci-cache-seed-writers workflows %q (%q in the step)", group, loop)
	}
	mutations := map[string]func(string) string{
		"dispatches while present": func(s string) string {
			return strings.Replace(s, `none "$races" || exit 0`, `none "$races" && exit 0`, 1)
		},
		"masks a failed listing": func(s string) string {
			return strings.Replace(s, `--jq .total_count)`, `--jq .total_count || echo 1)`, 1)
		},
		"reads a missing count as present": func(s string) string {
			return strings.Replace(s, `[[ $1 =~ ^[0-9]+$ ]] || {`, `true || {`, 1)
		},
		"silent dispatch": func(s string) string {
			return strings.Replace(s, "echo '::warning::no go-race-v2 entry on main: dispatching cache-seed-race'", "true", 1)
		},
		"ignores the lint seed": func(s string) string { return strings.Replace(s, " ci-lint-cache.yml; do", "; do", 1) },
		"ignores queued runs": func(s string) string {
			return strings.Replace(s, `.status != "completed"`, `.status == "in_progress"`, 1)
		},
		"dispatches on dev": func(s string) string { return strings.Replace(s, "--ref main", "--ref dev", 1) },
		"looks at any ref":  func(s string) string { return strings.Replace(s, "ref=refs/heads/main&", "", 1) },
		"writers by count, not by age": func(s string) string {
			return strings.Replace(s, `--created ">=$since" --limit 1000 --json status --jq`, `--limit 100 --json status --jq`, 1)
		},
		"dispatches another workflow": func(s string) string {
			return strings.Replace(s, "gh workflow run ci-race-cache.yml", "gh workflow run ci.yml", 1)
		},
		"no cooldown after a failure": func(s string) string {
			return strings.Replace(s, `none "$failed" ||`, `true ||`, 1)
		},
		"cooldown on any older failure": func(s string) string {
			return strings.Replace(s, `map(select(.status == "completed")) | sort_by(.updatedAt) | .[-1:] | `, ``, 1)
		},
		"cooldown from creation order": func(s string) string {
			return strings.Replace(s, `sort_by(.updatedAt) | .[-1:]`, `.[:1]`, 1)
		},
		"cooldown never ends": func(s string) string { return strings.Replace(s, " > now - 21600", "", 1) },
		"cooldown on a cancelled run": func(s string) string {
			return strings.Replace(s, `.conclusion == "failure"`, `.conclusion != "success"`, 1)
		},
		"race seed reseeds itself too": func(s string) string {
			return strings.Replace(s, "for workflow in ci-race-cache.yml ", "for workflow in ", 1)
		},
	}
	for name, mutate := range mutations {
		t.Run(name, func(t *testing.T) {
			changed := mutate(script)
			if changed == script {
				t.Fatal("mutation changed nothing; the script text it targets moved")
			}
			if requireReseedBehavior(changed) == nil {
				t.Fatal("accepted a re-seed step that dispatches when it must not, or not when it must")
			}
		})
	}
}

type apiReuseEntry struct {
	ID       int    `json:"id"`
	Ref      string `json:"ref"`
	Key      string `json:"key"`
	Created  string `json:"created_at"`
	Accessed string `json:"last_accessed_at"`
	Size     int64  `json:"size_in_bytes"`
	Version  string `json:"version"`
}

var reusePruneNow = time.Date(2026, 11, 25, 19, 10, 0, 0, time.UTC)

// runReusePrune serves the pages as the cache listing and records deletes. The fake date is fixed so
// idle times are exact.
func runReusePrune(script string, pages [][]apiReuseEntry, missing, broken string, extraEnv ...string) (deleted []int, listed []string, err error) {
	deleted, listed, _, err = runReusePruneOut(script, pages, missing, broken, extraEnv...)
	return deleted, listed, err
}

// runReusePruneOut is runReusePrune that also returns what the script printed, warnings included.
func runReusePruneOut(script string, pages [][]apiReuseEntry, missing, broken string, extraEnv ...string) (deleted []int, listed []string, output string, err error) {
	dir, err := os.MkdirTemp("", "cache-prune-test")
	if err != nil {
		return nil, nil, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	var served strings.Builder
	for _, page := range pages {
		raw, err := json.Marshal(map[string]any{"total_count": len(page), "actions_caches": page})
		if err != nil {
			return nil, nil, "", err
		}
		served.Write(raw)
		served.WriteString("\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "pages.json"), []byte(served.String()), 0o600); err != nil {
		return nil, nil, "", err
	}
	gh := `#!/bin/sh
[ "$1" = api ] || exit 64
shift
printf '%s\n' "$*" >>"$FAKE_DIR/calls"
if [ "$1" = --paginate ]; then
	cat "$FAKE_DIR/pages.json"
	[ -z "$FAKE_LISTING_FAILS" ] || { echo 'gh: Bad Gateway (HTTP 502)' >&2; exit 1; }
	exit 0
fi
[ "$1" = -X ] && [ "$2" = DELETE ] || exit 65
id=${3##*/}
case "$id" in
	"$FAKE_MISSING") echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
	"$FAKE_BROKEN") echo 'gh: Forbidden (HTTP 403)' >&2; exit 1 ;;
esac
printf '%s\n' "$id" >>"$FAKE_DIR/deleted"
`
	date := "#!/bin/sh\n[ \"$*\" = '-u +%s' ] || exit 64\necho \"$FAKE_NOW\"\n"
	for name, body := range map[string]string{"gh": gh, "date": date} {
		if err := writeExecutable(filepath.Join(dir, name), []byte(body)); err != nil {
			return nil, nil, "", err
		}
	}
	cmd := exec.CommandContext(context.Background(), "bash", "-c", script)
	// An inherited HEADROOM_* would turn every plain prune into a headroom run.
	var inherited []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "HEADROOM_PREFIXES=") && !strings.HasPrefix(kv, "HEADROOM_SKIP_KEY=") {
			inherited = append(inherited, kv)
		}
	}
	cmd.Env = append(inherited, "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_DIR="+dir, "FAKE_MISSING="+missing, "FAKE_BROKEN="+broken,
		"FAKE_NOW="+strconv.FormatInt(reusePruneNow.Unix(), 10), "RUNNER_TEMP="+dir, "GH_TOKEN=t", "GH_REPO=o/r")
	cmd.Env = append(cmd.Env, extraEnv...)
	out, runErr := cmd.CombinedOutput()
	if raw, readErr := os.ReadFile(filepath.Join(dir, "deleted")); readErr == nil {
		for _, field := range strings.Fields(string(raw)) {
			id, convErr := strconv.Atoi(field)
			if convErr != nil {
				return nil, nil, "", convErr
			}
			deleted = append(deleted, id)
		}
	}
	if raw, readErr := os.ReadFile(filepath.Join(dir, "calls")); readErr == nil {
		listed = strings.Split(strings.TrimSpace(string(raw)), "\n")
	}
	if runErr != nil {
		return deleted, listed, string(out), fmt.Errorf("%w: %s", runErr, out)
	}
	return deleted, listed, string(out), nil
}

func reusePrunePages() [][]apiReuseEntry {
	h := func(c string, n int) string { return strings.Repeat(c, n) }
	const (
		main = "refs/heads/main"
		dev  = "refs/heads/dev"
	)
	e := func(id int, ref, key, created, accessed string) apiReuseEntry {
		return apiReuseEntry{ID: id, Ref: ref, Key: key, Created: created, Accessed: accessed, Size: 1 << 20}
	}
	const live = "2026-11-25T18:50:06.706511Z"
	first := []apiReuseEntry{
		e(1, main, "go-lintdriver-v2-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W48", "2026-11-24T14:57:00.1Z", live),
		e(2, main, "go-lintdriver-v2-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W47", "2026-11-17T14:57:00.1Z", "2026-11-23T09:00:00Z"),
		e(3, main, "go-mod-v2-Linux-"+h("a", 64), "2026-11-15T19:40:11.2Z", "2026-11-22T09:00:00Z"),
		e(4, main, "go-mod-v2-Linux-"+h("b", 64), "2026-11-22T19:40:11.2Z", live),
		e(5, dev, "go-mod-v2-Linux-"+h("b", 64), "2026-11-22T19:40:11.2Z", live),
		e(6, main, "codeql-overlay-base-database-1-433570c23e836bda-go-2.27.6-"+h("a", 40)+"-111-1", "2026-11-25T10:23:00.3Z", "2026-11-25T11:36:00Z"),
		// The listing is paged: the newest of the stem above arrives on the second page.
	}
	second := []apiReuseEntry{
		e(7, main, "codeql-overlay-base-database-1-433570c23e836bda-go-2.27.6-"+h("b", 40)+"-222-1", "2026-11-25T14:34:34.579064Z", "2026-11-25T14:34:34.579064Z"),
		// Seeds are owned by the seed's own prune job: never listed here, so the older sets stay.
		e(8, main, "go-feedback-v2-Linux-X64-ubuntu26-main-application-"+h("c", 64)+"-"+h("d", 64)+"-"+h("e", 40), "2026-11-24T03:40:00Z", "2026-11-25T12:00:00Z"),
		e(9, main, "go-feedback-v2-Linux-X64-ubuntu26-main-application-"+h("c", 64)+"-"+h("d", 64)+"-"+h("f", 40), "2026-11-25T03:40:00Z", live),
		// An open pull request's fresh entry is kept, an idle one is not.
		e(10, "refs/pull/9/merge", "go-mod-v2-Linux-"+h("a", 64), "2026-11-24T08:00:00Z", "2026-11-25T18:00:00Z"),
		e(11, "refs/pull/7/merge", "go-test-v2-Linux-X64-ubuntu26-"+h("a", 64), "2026-11-23T08:00:00Z", "2026-11-24T10:00:00Z"),
		// Another branch's entries and families this job does not list are never touched, however old.
		e(12, "refs/heads/feature-x", "go-mod-v2-Linux-"+h("a", 64), "2026-11-01T08:00:00Z", "2026-11-01T08:00:00Z"),
		e(13, main, "custom-thing-v1-aaa", "2026-11-01T08:00:00Z", "2026-11-01T08:00:00Z"),
		e(14, main, "custom-thing-v1-bbb", "2026-11-20T08:00:00Z", "2026-11-20T08:00:00Z"),
		// Different stems (the shard number, the tool) each keep their newest.
		e(15, main, "go-fuzz-v2-shard-0-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W47", "2026-11-22T20:31:00Z", live),
		e(16, main, "go-fuzz-v2-shard-1-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W47", "2026-11-22T20:28:00Z", live),
		e(17, main, "pinned-tool-v1-Linux-helm-linux-amd64-"+h("a", 64), "2026-11-10T12:35:20.1Z", live),
		e(18, main, "pinned-tool-v1-Linux-helm-linux-amd64-"+h("b", 64), "2026-11-16T12:35:20.1Z", live),
		e(19, main, "buildx-dl-bin-0.36.1-linux-x64", "2026-11-25T12:28:00Z", live),
		// Two entries of one stem on a ref this job does not own (a branch, an open pull request): the
		// older one is not superseded by this job's rule, whatever its age.
		e(20, "refs/heads/feature-x", "go-mod-v2-Linux-"+h("b", 64), "2026-11-10T08:00:00Z", "2026-11-10T08:00:00Z"),
		e(21, "refs/pull/9/merge", "go-mod-v2-Linux-"+h("b", 64), "2026-11-20T08:00:00Z", "2026-11-25T18:00:00Z"),
		// A superseded pair on dev, kept apart from main's entries of the same key.
		e(22, dev, "go-test-v2-Linux-X64-ubuntu26-"+h("a", 64), "2026-11-20T08:00:00Z", "2026-11-22T08:00:00Z"),
		e(23, dev, "go-test-v2-Linux-X64-ubuntu26-"+h("b", 64), "2026-11-24T08:00:00Z", live),
		// An overlay saved by a rerun (attempt 2) is as superseded as one saved by attempt 1.
		e(24, main, "codeql-overlay-base-database-1-433570c23e836bda-go-2.27.6-"+h("c", 40)+"-111-2", "2026-11-25T09:00:00Z", "2026-11-25T09:30:00Z"),
		// A runner-image bump and a CodeQL bump change the lane's discriminators, not the lane: the old
		// image's newest entry and the old CLI's newest entry go with the rest.
		e(25, main, "go-test-v2-Linux-X64-ubuntu24-"+h("a", 64), "2026-11-10T08:00:00Z", "2026-11-12T08:00:00Z"),
		e(26, main, "codeql-overlay-base-database-1-0123456789abcdef-go-2.27.5-"+h("a", 40)+"-90-1", "2026-11-20T08:00:00Z", "2026-11-20T09:00:00Z"),
		e(27, main, "go-test-v2-Linux-X64-ubuntu26-"+h("b", 64), "2026-11-22T08:00:00Z", live),
		// The family match is anchored: a name that merely contains a listed one is not that family.
		e(28, main, "xgo-mod-v2-Linux-"+h("a", 64), "2026-11-10T08:00:00Z", "2026-11-10T08:00:00Z"),
		e(29, main, "xgo-mod-v2-Linux-"+h("b", 64), "2026-11-22T08:00:00Z", live),
		// The older generation was accessed later than the newer one (a restore of the old key just
		// before its replacement was saved): the newest is the newest created, not the last accessed.
		e(30, main, "go-generated-v2-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W47", "2026-11-10T08:00:00Z", live),
		e(31, main, "go-generated-v2-Linux-X64-ubuntu26-"+h("b", 64)+"-2026-W47", "2026-11-22T08:00:00Z", "2026-11-12T08:00:00Z"),
	}
	// CodeQL saves its dependency cache on a pull request that misses. The copy goes once main holds the same key
	// and cache version (33), not when the version differs (34), main's holder is itself superseded (35, 36), only dev holds it (37, 38), the
	// version is empty (39, 40), or main's holder is a feedback seed, which a headroom run may delete (41, 42).
	for _, c := range []struct {
		id                         int
		ref, hash, version, create string
	}{
		{32, main, "c", "v1", "2026-11-24T08:00:00Z"},
		{33, "refs/pull/9/head", "c", "v1", "2026-11-23T08:00:00Z"},
		{34, "refs/pull/9/head", "c", "v2", "2026-11-23T08:00:00Z"},
		{35, "refs/pull/9/head", "d", "v1", "2026-11-23T08:00:00Z"},
		{36, main, "d", "v1", "2026-11-20T08:00:00Z"},
		{37, "refs/heads/dev", "e", "v1", "2026-11-24T08:00:00Z"},
		{38, "refs/pull/9/head", "e", "v1", "2026-11-23T08:00:00Z"},
		{39, main, "", "", "2026-11-24T08:00:00Z"},
		{40, "refs/pull/9/head", "", "", "2026-11-23T08:00:00Z"},
		{41, main, "feedback", "v1", "2026-11-24T08:00:00Z"},
		{42, "refs/pull/9/head", "feedback", "v1", "2026-11-23T08:00:00Z"},
	} {
		key := "codeql-dependencies-1-Linux-go-" + h(c.hash, 64)
		switch c.hash {
		case "":
			key = "unversioned-v1-a"
		case "feedback":
			key = "go-feedback-v2-Linux-X64-ubuntu26-main-tooling-" + h("a", 64) + "-" + h("b", 40) + "-1-1"
		}
		entry := e(c.id, c.ref, key, c.create, live)
		entry.Version = c.version
		second = append(second, entry)
	}
	return [][]apiReuseEntry{first, second}
}

func requireReusePruneBehavior(script string) error {
	deleted, calls, err := runReusePrune(script, reusePrunePages(), "", "")
	if err != nil {
		return err
	}
	sort.Ints(deleted)
	// Superseded: 2 old week, 3 old go-mod, 6 and 24 old overlays (attempts 1 and 2), 17 old tool, 25 old
	// runner image, 26 old CodeQL CLI, 22 dev's older test entry, 30 the older generation although it was accessed later.
	// 36 main's older CodeQL dependencies. 11: idle pull request. 33: a pull request's copy of main's entry.
	if want := []int{2, 3, 6, 11, 17, 22, 24, 25, 26, 30, 33, 36}; !reflect.DeepEqual(deleted, want) {
		return fmt.Errorf("deleted %v, want %v", deleted, want)
	}
	if len(calls) != 1+len(deleted) || !strings.Contains(calls[0], "repos/o/r/actions/caches?per_page=100") {
		return fmt.Errorf("api calls %v: want one paged listing and one delete each", calls)
	}
	// An entry that is already gone is success; any other failure is not.
	got, _, err := runReusePrune(script, reusePrunePages(), "3", "")
	if err != nil {
		return fmt.Errorf("a 404 on delete must count as deleted and the rest still go: %w", err)
	}
	if len(got) != 11 {
		return fmt.Errorf("a 404 on delete must count as deleted and the rest still go: %v", got)
	}
	if _, _, err := runReusePrune(script, reusePrunePages(), "", "3"); err == nil {
		return fmt.Errorf("a failed delete must fail the job")
	}
	// A listing that breaks off after pages it already served deletes nothing.
	got, _, err = runReusePrune(script, reusePrunePages(), "", "", "FAKE_LISTING_FAILS=1")
	if err == nil || len(got) != 0 {
		return fmt.Errorf("a failed listing must fail the job and delete nothing: deleted %v, error %w", got, err)
	}
	// An entry that moved while the pages were read is listed twice; it does not supersede itself.
	newest := apiReuseEntry{ID: 50, Ref: "refs/heads/main", Key: "go-mod-v2-Linux-" + strings.Repeat("a", 64),
		Created: "2026-11-25T08:00:00Z", Accessed: "2026-11-25T18:00:00Z"}
	got, _, err = runReusePrune(script, [][]apiReuseEntry{{newest}, {newest}}, "", "")
	if err != nil || len(got) != 0 {
		return fmt.Errorf("an entry listed on two pages must stay: deleted %v, error %w", got, err)
	}
	// One run deletes at most 100 entries, so the API budget per run is bounded.
	var many []apiReuseEntry
	for i := 0; i < 131; i++ {
		many = append(many, apiReuseEntry{ID: 1000 + i, Ref: "refs/heads/main", Key: fmt.Sprintf("go-mod-v2-Linux-%064x", i),
			Created: fmt.Sprintf("2026-10-01T00:%02d:%02dZ", i/60, i%60), Accessed: "2026-11-25T18:00:00Z"})
	}
	got, _, err = runReusePrune(script, [][]apiReuseEntry{many}, "", "")
	if err != nil {
		return fmt.Errorf("one run must delete at most 100 entries: %w", err)
	}
	if len(got) != 100 {
		return fmt.Errorf("one run must delete at most 100 entries, got %d", len(got))
	}
	return nil
}

func TestReusePruneDeletesDeadEntriesOnly(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), reusePruneWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	script, err := requireReusePruneWorkflow(workflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := requireReusePruneBehavior(script); err != nil {
		t.Fatal(err)
	}

	job := func(w map[string]any) map[string]any { return w["jobs"].(map[string]any)["prune"].(map[string]any) }
	structural := map[string]func(map[string]any){
		"runs on pull requests": func(w map[string]any) { w["on"].(map[string]any)["pull_request"] = map[string]any{} },
		"runs on pull_request_target": func(w map[string]any) {
			w["on"].(map[string]any)["pull_request_target"] = map[string]any{}
		},
		"runs on pushes":          func(w map[string]any) { w["on"].(map[string]any)["push"] = map[string]any{} },
		"runs after any workflow": func(w map[string]any) { w["on"].(map[string]any)["workflow_run"] = map[string]any{} },
		"runs after a PR workflow": func(w map[string]any) {
			run := w["on"].(map[string]any)["workflow_run"].(map[string]any)
			run["workflows"] = append(run["workflows"].([]any), "trusted-ci")
		},
		"race seed prunes twice": func(w map[string]any) {
			run := w["on"].(map[string]any)["workflow_run"].(map[string]any)
			run["workflows"] = append(run["workflows"].([]any), "cache-seed-race")
		},
		"one group for every caller": func(w map[string]any) {
			job(w)["concurrency"].(map[string]any)["group"] = "ci-cache-prune"
		},
		"runs when a writer starts": func(w map[string]any) {
			w["on"].(map[string]any)["workflow_run"].(map[string]any)["types"] = []any{"requested"}
		},
		"guard accepts any triggering branch": func(w map[string]any) {
			job(w)["if"] = strings.Replace(reusePruneGuard, " && github.event.workflow_run.head_branch == 'main'", "", 1)
		},
		"guard accepts a fork": func(w map[string]any) {
			job(w)["if"] = strings.Replace(reusePruneGuard, " && github.event.workflow_run.head_repository.full_name == github.repository", "", 1)
		},
		"guard accepts any ref": func(w map[string]any) { job(w)["if"] = "github.event_name == 'schedule'" },
		"guard accepts a pull":  func(w map[string]any) { job(w)["if"] = reusePruneGuard + " || github.event_name == 'pull_request'" },
		"guard accepts dev": func(w map[string]any) {
			job(w)["if"] = strings.Replace(reusePruneGuard, "refs/heads/main", "refs/heads/dev", 1)
		},
		"widened permissions":      func(w map[string]any) { job(w)["permissions"].(map[string]any)["contents"] = "write" },
		"workflow-wide token":      func(w map[string]any) { w["permissions"] = map[string]any{"actions": "write"} },
		"no job permissions block": func(w map[string]any) { delete(job(w), "permissions") },
		"checks out the repository": func(w map[string]any) {
			job(w)["steps"] = append([]any{map[string]any{"uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"}}, job(w)["steps"].([]any)...)
		},
		"runs repository code": func(w map[string]any) {
			job(w)["steps"].([]any)[0].(map[string]any)["run"] = "./scripts/ci/prune.sh"
			job(w)["steps"].([]any)[0].(map[string]any)["working-directory"] = "source"
		},
		"re-seed runs an action": func(w map[string]any) {
			job(w)["steps"].([]any)[1].(map[string]any)["uses"] = "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"
		},
		"re-seed takes input from the event": func(w map[string]any) {
			job(w)["steps"].([]any)[1].(map[string]any)["env"] = map[string]any{"REF": "${{ github.head_ref }}"}
		},
		"re-seed dropped":              func(w map[string]any) { job(w)["steps"] = job(w)["steps"].([]any)[:1] },
		"re-seed in a seed's own call": func(w map[string]any) { delete(job(w)["steps"].([]any)[1].(map[string]any), "if") },
		"takes input from the event":   func(w map[string]any) { job(w)["env"].(map[string]any)["REF"] = "${{ github.head_ref }}" },
		"a second job": func(w map[string]any) {
			w["jobs"].(map[string]any)["other"] = map[string]any{"runs-on": "ubuntu-latest", "steps": []any{}}
		},
		"cancels a half-done prune": func(w map[string]any) { job(w)["concurrency"].(map[string]any)["cancel-in-progress"] = true },
		"concurrency before the guard": func(w map[string]any) {
			w["concurrency"] = job(w)["concurrency"]
			delete(job(w), "concurrency")
		},
		"fires for runs on any branch": func(w map[string]any) {
			delete(w["on"].(map[string]any)["workflow_run"].(map[string]any), "branches")
		},
		"fires for runs on dev": func(w map[string]any) {
			w["on"].(map[string]any)["workflow_run"].(map[string]any)["branches"] = []any{"main", "dev"}
		},
	}
	for name, mutate := range structural {
		t.Run("structure/"+name, func(t *testing.T) {
			var changed map[string]any
			if err := yaml.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			mutate(changed)
			if _, err := requireReusePruneWorkflow(changed); err == nil {
				t.Fatal("accepted a prune workflow outside its trust boundary")
			}
		})
	}
	scriptMutations := map[string]func(string) string{
		"newest by access, not creation": func(s string) string {
			return strings.Replace(s, "sort_by([.created_at, .id])", "sort_by([.last_accessed_at])", 1)
		},
		"newest of a stem deleted": func(s string) string { return strings.Replace(s, ".[1:][]", ".[]", 1) },
		"refs not restricted": func(s string) string {
			return strings.Replace(s, "(.ref == \"refs/heads/main\" or .ref == \"refs/heads/dev\") and ", "", 1)
		},
		"every family is regenerable": func(s string) string { return strings.Replace(s, " and (.key | regenerable)", "", 1) },
		"lanes ignore the ref": func(s string) string {
			return strings.Replace(s, "group_by([.ref, (.key | lane)])", "group_by([.key | lane])", 1)
		},
		"stem keeps the hash": func(s string) string {
			return strings.Replace(s, "sub(\"-[0-9a-f]{64}(-.*)?$\"; \"\") | ", "", 1)
		},
		"fresh pull request entries deleted":      func(s string) string { return strings.Replace(s, "($now - 86400)", "($now + 86400)", 1) },
		"an entry listed twice supersedes itself": func(s string) string { return strings.Replace(s, " | unique_by(.id)) as $all", ") as $all", 1) },
		"a failed listing is pruned anyway":       func(s string) string { return strings.Replace(s, "set -euo pipefail", "set -eu", 1) },
		"pull request copies of main's entries kept": func(s string) string {
			return strings.Replace(s, " or ([.key, .version] | IN($onMain[]))", "", 1)
		},
		"pull request copy matched without its version": func(s string) string {
			return strings.Replace(strings.Replace(s, "| [.key, .version]] as $onMain", "| .key] as $onMain", 1), "[.key, .version] | IN", ".key | IN", 1)
		},
		"pull request copy of an entry main is losing": func(s string) string {
			return strings.Replace(s, " and (.id | IN($superseded[].id) | not)) | [.key", ") | [.key", 1)
		},
		"pull request copy of an unversioned entry": func(s string) string { return strings.Replace(s, ` and (.version // "") != "" and `, " and ", 1) },
		"pull request copy of an entry only dev holds": func(s string) string {
			return strings.Replace(s, `select(.ref == "refs/heads/main" and (.version`, `select((.ref == "refs/heads/main" or .ref == "refs/heads/dev") and (.version`, 1)
		},
		"pull request copy of a feedback seed": func(s string) string {
			return strings.Replace(s, " and (.key | feedbackfam | not) and (.id", " and (.id", 1)
		},
		"idle test inverted": func(s string) string { return strings.Replace(s, "| epoch) < ($now", "| epoch) > ($now", 1) },
		"any ref counts as a pull request": func(s string) string {
			return strings.Replace(s, "^refs/pull/[0-9]+/(merge|head)$", ".*", 1)
		},
		"lane keeps the runner image": func(s string) string {
			return strings.Replace(s, ` | gsub("-ubuntu[0-9]+"; "")`, "", 1)
		},
		"lane keeps the tool version": func(s string) string {
			return strings.Replace(s, ` | gsub("-[0-9]+(\\.[0-9]+)+"; "")`, "", 1)
		},
		"lane keeps the config hash": func(s string) string {
			return strings.Replace(s, ` | gsub("-[0-9a-f]{16}(?=-)"; "")`, "", 1)
		},
		"attempt suffix is only the first": func(s string) string {
			return strings.Replace(s, "(-[0-9]+-[0-9]+)?$", "(-[0-9]+-1)?$", 1)
		},
		"family match unanchored": func(s string) string { return strings.Replace(s, `test("^(go-mod-v2`, `test("(go-mod-v2`, 1) },
		"dev ref dropped": func(s string) string {
			return strings.Replace(s, ` or .ref == "refs/heads/dev"`, "", 1)
		},
		"only the first page": func(s string) string { return strings.Replace(s, "jq -s -r", "jq -r", 1) },
		"no delete cap": func(s string) string {
			return strings.Replace(s, "$superseded + $idle | .[:100])", "$superseded + $idle)", 1)
		},
		"jq id renamed": func(s string) string { return strings.Replace(s, "[.id, .ref, .key]", "[.identifier, .ref, .key]", 1) },
		"404 is failure": func(s string) string {
			return strings.Replace(s, "grep -q 'HTTP 404' \"${RUNNER_TEMP}/delete.err\" || ", "", 1)
		},
		"any failure is success": func(s string) string {
			return strings.Replace(s, "{ cat \"${RUNNER_TEMP}/delete.err\" >&2; exit 1; }", "true", 1)
		},
	}
	for name, mutate := range scriptMutations {
		t.Run("script/"+name, func(t *testing.T) {
			changed := mutate(script)
			if changed == script {
				t.Fatal("mutation changed nothing; the script text it targets moved")
			}
			if requireReusePruneBehavior(changed) == nil {
				t.Fatal("accepted a prune script that can delete the wrong entries")
			}
		})
	}
}

// headroomPages is a cache of 10.9 GB around the seeds of one repository: main's race seed (id 2, 0.7 GB, the
// older generation 1 is superseded), the feedback seeds of both families (3 is older than main's newest 4, dev
// has only 5, the unfamilied 6 is never deleted), a fresh pull request entry (7), an entry idle for five days
// (8), two live entries (9 and 10), the lint driver (11), a pinned tool (12) and a branch's race entry (13).
// Sizes in MB; the old feedback seed is large on purpose, so that the 0.25 GB margin decides whether the pull
// request entry goes too.
func headroomPages() [][]apiReuseEntry {
	h := func(c string, n int) string { return strings.Repeat(c, n) }
	const (
		main = "refs/heads/main"
		dev  = "refs/heads/dev"
	)
	e := func(id int, ref, key, created, accessed string, mb int64) apiReuseEntry {
		return apiReuseEntry{ID: id, Ref: ref, Key: key, Created: created, Accessed: accessed, Size: mb * 1_000_000}
	}
	feedback := func(family, entry, tail string) string {
		return "go-feedback-v2-Linux-X64-ubuntu26-" + family + "-" + entry + "-" + h("c", 64) + "-" + h("d", 64) + "-" + h(tail, 40) + "-2026-11-2"
	}
	const live = "2026-11-25T18:50:06Z"
	return [][]apiReuseEntry{{
		e(1, main, "go-race-v2-Linux-X64-ubuntu26-"+h("a", 64), "2026-11-24T13:30:00Z", live, 700),
		e(2, main, "go-race-v2-Linux-X64-ubuntu26-"+h("b", 64), "2026-11-25T13:30:00Z", "2026-11-25T13:30:00Z", 700),
		e(3, main, feedback("main", "application", "e")+"4", "2026-11-24T13:20:00Z", "2026-11-19T13:20:00Z", 1000),
		e(4, main, feedback("main", "application", "f")+"5", "2026-11-25T13:20:00Z", "2026-11-19T13:20:00Z", 250),
		e(5, dev, feedback("dev", "application", "g")+"1", "2026-11-19T13:20:00Z", "2026-11-19T13:20:00Z", 250),
		e(6, main, "go-feedback-v2-Linux-X64-ubuntu26-"+h("c", 64)+"-"+h("d", 40), "2026-11-10T13:20:00Z", "2020-01-01T00:00:00Z", 300),
		e(7, "refs/pull/9/merge", "go-test-v2-Linux-X64-ubuntu26-"+h("a", 64), "2026-11-25T08:00:00Z", "2026-11-25T18:00:00Z", 250),
		e(8, main, "custom-thing-v1-aaa", "2026-11-10T08:00:00Z", "2026-11-20T08:00:00Z", 1000),
		e(9, main, "custom-thing-v1-bbb", "2026-11-12T08:00:00Z", "2026-11-24T08:00:00Z", 2000),
		e(10, main, "go-test-v2-Linux-X64-ubuntu26-"+h("a", 64), "2026-11-22T08:00:00Z", live, 3000),
		e(11, main, "go-lintdriver-v2-Linux-X64-ubuntu26-"+h("a", 64)+"-2026-W48", "2026-11-24T14:00:00Z", "2026-11-24T14:00:00Z", 1400),
		e(12, main, "pinned-tool-v1-Linux-helm-linux-amd64-"+h("a", 64), "2026-11-10T12:35:20Z", "2026-11-15T12:35:20Z", 50),
		// A branch's race entry, accessed just now: not a newest main seed, but a seed all the same, so it is not
		// least recently used material while fresh.
		e(13, "refs/heads/feature-x", "go-race-v2-Linux-X64-ubuntu26-"+h("c", 64), "2026-11-25T13:30:00Z", live, 90),
	}}
}

// requireHeadroomBehavior runs the script as a seed writer does, right before a save.
func requireHeadroomBehavior(script string) error {
	// The lane names no runner image: an image bump must not make the lane look empty.
	race := "HEADROOM_PREFIXES=go-race-v2-Linux-X64-"
	// The race seed saves 0.7 GB (the size of the entry it replaces): the superseded generation goes, and the
	// 1 GB older feedback seed then the pull request entry cover what is still over 9.75 GB (10.29 + 0.7); with
	// the margin dropped the older seed alone would do.
	// The order is fixed: older seeds, pull requests, idle for days, least recently used.
	got, _, err := runReusePrune(script, headroomPages(), "", "", race)
	if err != nil {
		return err
	}
	if want := []int{1, 3, 7}; !reflect.DeepEqual(got, want) {
		return fmt.Errorf("headroom for the race seed deleted %v, want %v", got, want)
	}
	// Without a save to make room for, only what is dead goes.
	got, _, err = runReusePrune(script, headroomPages(), "", "")
	if err != nil {
		return fmt.Errorf("without HEADROOM_PREFIXES the prune failed: %w", err)
	}
	if !reflect.DeepEqual(got, []int{1}) {
		return fmt.Errorf("without HEADROOM_PREFIXES the prune deletes %v, want [1]", got)
	}
	// A save larger than everything that may go: the whole order, never a newest seed (2, 4, 5, 11, 12) and
	// never an unfamilied feedback seed (6).
	// The save is the size of the lane's newest entry on main: here a 50 GB one, which makes the whole order go,
	// the oversized entry itself last.
	huge := headroomPages()
	huge[0] = append(huge[0], apiReuseEntry{ID: 14, Ref: "refs/heads/main", Key: "oversized-v1-x", Created: "2026-11-25T18:55:00Z", Accessed: "2026-11-25T18:55:00Z", Size: 50_000_000_000})
	// Main's CodeQL dependencies stay as well: without them every CodeQL pull-request run saves a copy of its own.
	huge[0] = append(huge[0], apiReuseEntry{ID: 15, Ref: "refs/heads/main", Key: "codeql-dependencies-1-Linux-go-" + strings.Repeat("a", 64), Created: "2026-11-18T18:55:00Z", Accessed: "2026-11-18T18:55:00Z", Size: 1})
	got, _, err = runReusePrune(script, huge, "", "", "HEADROOM_PREFIXES=oversized-")
	if err != nil {
		return err
	}
	if want := []int{1, 3, 7, 8, 9, 10, 14}; !reflect.DeepEqual(got, want) {
		return fmt.Errorf("an oversized save deleted %v, want %v in that order", got, want)
	}
	// A runner image bump: the entries on main are the old image's, the lane has no image, the save is sized
	// all the same.
	bumped := headroomPages()
	for i, e := range bumped[0] {
		bumped[0][i].Key = strings.ReplaceAll(e.Key, "ubuntu26", "ubuntu24")
	}
	got, _, err = runReusePrune(script, bumped, "", "", race)
	if err != nil {
		return fmt.Errorf("a lane of the old runner image must still size the save: %w", err)
	}
	if !reflect.DeepEqual(got, []int{1, 3, 7}) {
		return fmt.Errorf("a lane of the old runner image must still size the save: %v", got)
	}
	// A lane with no main entry is sized from its newest dev entry, then from a pull-request entry; with no entry
	// anywhere it takes the bytes after its prefix's `=` (an evicted race seed), and without them it is a warning,
	// never a failure. The 50 GB lane makes the size show in what is deleted.
	for _, tc := range []struct {
		name   string
		prefix string
		refs   []string // refs of the lane's entries, in listing order
		sizes  []int64
		want   []int
		warn   bool
	}{
		{"dev entry sizes it", "", []string{"refs/heads/dev", "refs/pull/9/merge"}, []int64{50_000_000_000, 1}, []int{1, 3, 7, 15, 8, 9, 10, 14}, false},
		{"dev entry beats the newer pull request entry", "", []string{"refs/heads/dev", "refs/pull/9/merge"}, []int64{2_000_000_000, 1}, []int{1, 3, 7, 15, 8, 9, 10}, false},
		{"pull request entry sizes it", "", []string{"refs/pull/9/merge"}, []int64{50_000_000_000}, []int{1, 3, 7, 14, 8, 9, 10}, false},
		// Only main, dev and pull-request refs size a save: any other ref is not a lane's entry here.
		{"another ref does not size it", "", []string{"refs/heads/feature"}, []int64{50_000_000_000}, []int{1}, true},
		{"no entry anywhere", "", nil, nil, []int{1}, true},
		{"no entry anywhere takes the reserved size", "oversized-=50000000000", nil, nil, []int{1, 3, 7, 8, 9, 10}, false},
		{"an entry beats the reserved size", "oversized-=50000000000", []string{"refs/heads/dev"}, []int64{1}, []int{1, 3}, false},
	} {
		pages := headroomPages()
		for i, ref := range tc.refs {
			pages[0] = append(pages[0], apiReuseEntry{ID: 14 + i, Ref: ref, Key: "oversized-v1-x", Created: "2026-11-25T18:55:00Z", Accessed: "2026-11-25T18:55:00Z", Size: tc.sizes[i]})
		}
		prefix := tc.prefix
		if prefix == "" {
			prefix = "oversized-"
		}
		got, _, out, err := runReusePruneOut(script, pages, "", "", "HEADROOM_PREFIXES="+prefix)
		if err != nil {
			return fmt.Errorf("absent lane, %s: %w", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			return fmt.Errorf("absent lane, %s: deleted %v, want %v", tc.name, got, tc.want)
		}
		if warned := slices.ContainsFunc(warningLines(out), func(l string) bool { return strings.Contains(l, "oversized-") && strings.Contains(l, "unreserved") }); warned != tc.warn {
			return fmt.Errorf("absent lane, %s: warning for the lane = %v, want %v (output %q)", tc.name, warned, tc.warn, out)
		}
	}
	// Any pull request can list an entry under the reserve's name; it must not shrink the reserve.
	squatted := headroomPages()
	squatted[0] = append(squatted[0], apiReuseEntry{ID: 14, Ref: "refs/pull/9/merge", Key: "unsized-saves-x", Created: "2026-11-25T18:55:00Z", Accessed: "2026-11-25T18:55:00Z", Size: 1})
	got, _, err = runReusePrune(script, squatted, "", "", "HEADROOM_PREFIXES=unsized-saves=50000000000")
	if err != nil {
		return err
	}
	if want := []int{1, 3, 7, 14, 8, 9, 10}; !reflect.DeepEqual(got, want) {
		return fmt.Errorf("a listed key replaced the fixed reserve: deleted %v, want %v", got, want)
	}
	// Nor add to it: counted as a lane, this 3 GB entry would make the save delete 8 and 9 too.
	squatted[0][len(squatted[0])-1].Size = 3_000_000_000
	got, _, err = runReusePrune(script, squatted, "", "", "HEADROOM_PREFIXES=unsized-saves=1")
	if err != nil {
		return err
	}
	if want := []int{1, 3, 7, 14}; !reflect.DeepEqual(got, want) {
		return fmt.Errorf("a listed key added to the fixed reserve: deleted %v, want %v", got, want)
	}
	if _, _, err := runReusePrune(script, headroomPages(), "", "", "HEADROOM_PREFIXES=oversized-=0.8GB"); err == nil {
		return fmt.Errorf("a reserved size that is not a byte count must fail the run, not reserve nothing")
	}
	// A skip key may hold one star for a part the caller cannot compute, and several keys skip only together.
	for _, tc := range []struct {
		name string
		skip string
		want []int
	}{
		// The key's only holder is the superseded id 1, which this run deletes: the save is then a miss.
		{"skip key held by a superseded entry", "go-race-v2-Linux-X64-ubuntu26-" + strings.Repeat("a", 64), []int{1, 3, 7}},
		{"star key that exists", "go-race-v2-Linux-X64-*-" + strings.Repeat("b", 64), []int{1}},
		{"star key of another hash", "go-race-v2-Linux-X64-*-" + strings.Repeat("d", 64), []int{1, 3, 7}},
		{"star ends that overlap in the key", "go-race-v2-Linux-X64-ubuntu26-" + strings.Repeat("b", 64) + "*" + strings.Repeat("b", 64), []int{1, 3, 7}},
		{"star key of another lane", "go-test-v2-Linux-X64-*-" + strings.Repeat("b", 64), []int{1, 3, 7}},
		{"every key exists", "go-race-v2-Linux-X64-*-" + strings.Repeat("b", 64) + " go-lintdriver-v2-Linux-X64-ubuntu26-" + strings.Repeat("a", 64) + "-2026-W48", []int{1}},
		{"one key missing", "go-race-v2-Linux-X64-*-" + strings.Repeat("b", 64) + " go-lintdriver-v2-Linux-X64-ubuntu26-" + strings.Repeat("d", 64) + "-2026-W48", []int{1, 3, 7}},
	} {
		got, _, err = runReusePrune(script, headroomPages(), "", "", race, "HEADROOM_SKIP_KEY="+tc.skip)
		if err != nil {
			return fmt.Errorf("skip keys, %s: %w", tc.name, err)
		}
		if !reflect.DeepEqual(got, tc.want) {
			return fmt.Errorf("skip keys, %s: deleted %v, want %v", tc.name, got, tc.want)
		}
	}
	// A second star is an error, not a silently ignored part, even after a key that is missing on main.
	for _, keys := range []string{"", "go-race-v2-missing "} {
		if _, _, err = runReusePrune(script, headroomPages(), "", "", race, "HEADROOM_SKIP_KEY="+keys+"go-race-v2-Linux-X64-*-"+strings.Repeat("b", 64)+"-*"); err == nil {
			return fmt.Errorf("a skip key with two stars must fail the job (keys before it: %q)", keys)
		}
	}
	// A save that will be a hit needs no room: the exact key exists on main (id 2's key), so nothing beyond the dead goes.
	got, _, err = runReusePrune(script, headroomPages(), "", "", race, "HEADROOM_SKIP_KEY=go-race-v2-Linux-X64-ubuntu26-"+strings.Repeat("b", 64))
	if err != nil {
		return fmt.Errorf("an existing exact key must skip the headroom: %w", err)
	}
	if !reflect.DeepEqual(got, []int{1}) {
		return fmt.Errorf("an existing exact key must skip the headroom: %v", got)
	}
	// ... but only on main: the same key on a branch is not this save's hit.
	got, _, err = runReusePrune(script, headroomPages(), "", "", race, "HEADROOM_SKIP_KEY=go-race-v2-Linux-X64-ubuntu26-"+strings.Repeat("c", 64))
	if err != nil {
		return fmt.Errorf("a key that exists only on a branch must not skip the headroom: %w", err)
	}
	if !reflect.DeepEqual(got, []int{1, 3, 7}) {
		return fmt.Errorf("a key that exists only on a branch must not skip the headroom: %v", got)
	}
	return nil
}

func warningLines(out string) []string {
	var lines []string
	for _, line := range strings.Split(out, "\n") {
		if strings.Contains(line, "::warning::") {
			lines = append(lines, line)
		}
	}
	return lines
}

// requireHeadroomCap pins what the 100-delete cap does to the plan: only the deletes that run are credited,
// headroom gets only the room the dead entries leave, and a shortfall is a warning, never a failure.
func requireHeadroomCap(script string) error {
	const mb = 1_000_000
	const budget = 9_750_000_000
	mod := func(id int, size int64) apiReuseEntry {
		return apiReuseEntry{ID: id, Ref: "refs/heads/main", Key: fmt.Sprintf("go-mod-v2-Linux-%064x", id),
			Created: fmt.Sprintf("2026-10-01T00:%02d:%02dZ", id%3600/60, id%60), Accessed: "2026-11-25T18:00:00Z", Size: size}
	}
	filler := func(id int, size int64, accessed string) apiReuseEntry {
		return apiReuseEntry{ID: id, Ref: "refs/pull/9/merge", Key: fmt.Sprintf("go-test-v2-Linux-X64-ubuntu26-%064x", id),
			Created: "2026-11-25T08:00:00Z", Accessed: accessed, Size: size}
	}
	protected := func(id int, size int64) apiReuseEntry {
		return apiReuseEntry{ID: id, Ref: "refs/heads/main", Key: fmt.Sprintf("go-feedback-v2-Linux-X64-ubuntu26-%064x-%040x", id, id),
			Created: "2026-11-10T13:20:00Z", Accessed: "2026-11-25T18:00:00Z", Size: size}
	}
	const prefix = "HEADROOM_PREFIXES=go-mod-v2-Linux-"
	warning := func(short int64) string {
		return fmt.Sprintf("::warning::cache headroom is short by %d bytes", short)
	}
	// 120 superseded entries, one newest: the cap credits 100 of them. 1 MB stays over the budget and no room is
	// left for headroom, so the run deletes the 100 and warns instead of failing.
	var many []apiReuseEntry
	for i := 0; i < 121; i++ {
		many = append(many, mod(1000+i, mb))
	}
	many = append(many, filler(900, budget+100*mb-121*mb, "2026-11-25T18:00:00Z"))
	got, _, out, err := runReusePruneOut(script, [][]apiReuseEntry{many}, "", "", prefix)
	if err != nil {
		return fmt.Errorf("a shortfall must never fail the job: %w", err)
	}
	if len(got) != 100 || !strings.Contains(out, warning(mb)) {
		return fmt.Errorf("100 dead entries credit 100 MB, not 120: deleted %d, want 100 and the warning %q, got %q", len(got), warning(mb), warningLines(out))
	}
	// 99 dead entries leave room for one headroom delete: of the two pull request entries the order reaches (4 MB
	// each, 6 MB to free), the second would be over the cap, so 2 MB stay uncovered.
	var some []apiReuseEntry
	for i := 0; i < 100; i++ {
		some = append(some, mod(2000+i, mb))
	}
	some = append(some, filler(901, 4*mb, "2026-11-25T10:00:00Z"), filler(902, 4*mb, "2026-11-25T11:00:00Z"), filler(903, 4*mb, "2026-11-25T12:00:00Z"),
		protected(950, budget-8*mb))
	got, _, out, err = runReusePruneOut(script, [][]apiReuseEntry{some}, "", "", prefix)
	if err != nil {
		return err
	}
	sort.Ints(got)
	if len(got) != 100 || !slices.Contains(got, 901) || slices.Contains(got, 902) || !strings.Contains(out, warning(2*mb)) {
		return fmt.Errorf("headroom is limited to the room under the cap: want 99 dead entries and 901 deleted with the warning %q, got %d deletes, warnings %q", warning(2*mb), len(got), warningLines(out))
	}
	// When what the plan may delete covers the need, nothing is said.
	_, _, out, err = runReusePruneOut(script, headroomPages(), "", "", "HEADROOM_PREFIXES=go-race-v2-Linux-X64-")
	if err != nil {
		return err
	}
	if strings.Contains(out, "::warning::") {
		return fmt.Errorf("a covered plan must not warn: %q", warningLines(out))
	}
	// Protected entries leave too few victims: everything open goes, the rest is the shortfall.
	huge := headroomPages()
	huge[0] = append(huge[0], apiReuseEntry{ID: 14, Ref: "refs/heads/main", Key: "oversized-v1-x", Created: "2026-11-25T18:55:00Z", Accessed: "2026-11-25T18:55:00Z", Size: 50_000_000_000})
	var total int64
	for _, e := range huge[0] {
		total += e.Size
	}
	freed := int64(700+1000+250+1000+2000+3000) * mb
	freed += 50_000_000_000
	short := total + 50_000_000_000 - budget - freed
	_, _, out, err = runReusePruneOut(script, huge, "", "", "HEADROOM_PREFIXES=oversized-")
	if err != nil {
		return fmt.Errorf("an unmeetable save must not fail the job: %w", err)
	}
	if !strings.Contains(out, warning(short)) {
		return fmt.Errorf("protected entries leave too few victims: want the warning %q, got %q", warning(short), warningLines(out))
	}
	return nil
}

// requireCombinedHeadroom pins what one call over two lanes does that two calls cannot: at 9.04 GB the 0.7 GB race
// save and the 0.4 GB module save each fit alone, and do not fit together.
func requireCombinedHeadroom(script string) error {
	const mb = 1_000_000
	pages := [][]apiReuseEntry{{
		{ID: 1, Ref: "refs/heads/main", Key: "go-race-v2-Linux-X64-ubuntu26-" + strings.Repeat("a", 64), Created: "2026-11-25T13:30:00Z", Accessed: "2026-11-25T13:30:00Z", Size: 700 * mb},
		{ID: 2, Ref: "refs/heads/main", Key: "go-mod-v2-Linux-" + strings.Repeat("a", 64), Created: "2026-11-25T13:00:00Z", Accessed: "2026-11-25T13:00:00Z", Size: 400 * mb},
		{ID: 3, Ref: "refs/pull/9/merge", Key: "go-test-v2-Linux-X64-ubuntu26-" + strings.Repeat("a", 64), Created: "2026-11-25T08:00:00Z", Accessed: "2026-11-25T18:00:00Z", Size: 500 * mb},
		{ID: 4, Ref: "refs/heads/main", Key: "custom-thing-v1-aaa", Created: "2026-11-10T08:00:00Z", Accessed: "2026-11-24T08:00:00Z", Size: 7440 * mb},
	}}
	for _, lane := range []string{"HEADROOM_PREFIXES=go-race-v2-Linux-X64-", "HEADROOM_PREFIXES=go-mod-v2-Linux-"} {
		got, _, err := runReusePrune(script, pages, "", "", lane)
		if err != nil {
			return fmt.Errorf("%s alone: %w", lane, err)
		}
		if len(got) != 0 {
			return fmt.Errorf("%s alone fits (9.04 GB + the lane): deleted %v", lane, got)
		}
	}
	got, _, err := runReusePrune(script, pages, "", "", "HEADROOM_PREFIXES=go-race-v2-Linux-X64- go-mod-v2-Linux-")
	if err != nil {
		return fmt.Errorf("both saves together: %w", err)
	}
	if !reflect.DeepEqual(got, []int{3}) {
		return fmt.Errorf("both saves together need 0.39 GB: deleted %v, want [3]", got)
	}
	return nil
}

func reusePruneScript(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), reusePruneWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	run, err := requireReusePruneWorkflow(workflow)
	if err != nil {
		t.Fatal(err)
	}
	return run
}

func TestReusePruneHeadroomCap(t *testing.T) {
	if err := requireHeadroomCap(reusePruneScript(t)); err != nil {
		t.Fatal(err)
	}
}

func TestReusePruneCombinedHeadroom(t *testing.T) {
	if err := requireCombinedHeadroom(reusePruneScript(t)); err != nil {
		t.Fatal(err)
	}
}

func TestReusePruneHeadroom(t *testing.T) {
	t.Parallel()
	root := repositoryRoot(t)
	raw, err := os.ReadFile(filepath.Join(root, reusePruneWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	run, err := requireReusePruneWorkflow(workflow)
	if err != nil {
		t.Fatal(err)
	}
	// One selector: the workflow's step is the script the seed writers run, verbatim after the shebang.
	file, err := os.ReadFile(filepath.Join(root, "scripts/ci/cache-prune.sh"))
	if err != nil {
		t.Fatal(err)
	}
	shebang, body, _ := strings.Cut(string(file), "\n")
	if shebang != "#!/usr/bin/env bash" || body != run {
		t.Fatal("the prune workflow's step must be scripts/ci/cache-prune.sh after its shebang line, byte for byte")
	}
	info, err := os.Stat(filepath.Join(root, "scripts/ci/cache-prune.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&0o111 == 0 {
		t.Fatal("scripts/ci/cache-prune.sh must be executable")
	}
	if err := requireHeadroomBehavior(run); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(string) string{
		"CodeQL's dependencies deletable": func(s string) string {
			return strings.Replace(s, "|pinned-tool-v1|codeql-dependencies)", "|pinned-tool-v1)", 1)
		},
		"headroom dropped": func(s string) string { return strings.Replace(s, "($regular + $headroom.list)[]", "$regular[]", 1) },
		"dead entry holds the skip key": func(s string) string {
			return strings.Replace(s, "(.id | IN($gone[]) | not) and .ref == \"refs/heads/main\" and (.key | matches($k))", ".ref == \"refs/heads/main\" and (.key | matches($k))", 1)
		},
		"headroom ignores the cap": func(s string) string {
			return strings.Replace(s, " | .[:(100 - ($regular | length))]", "", 1)
		},
		"shortfall silent": func(s string) string { return strings.Replace(s, `[ "$short" -eq 0 ] ||`, "true ||", 1) },
		"order inverted": func(s string) string {
			return strings.Replace(s, "$olderFeedback + $pullRequests + $idleDays + $leastRecent", "$leastRecent + $idleDays + $pullRequests + $olderFeedback", 1)
		},
		"newest seed deletable": func(s string) string {
			return strings.Replace(s, "[$left[] | select(.id | IN($newest[]) | not)] as $open", "$left as $open", 1)
		},
		"unfamilied deletable":     func(s string) string { return strings.Replace(s, " and (.key | untouchable | not)", "", 1) },
		"deletes more than needed": func(s string) string { return strings.Replace(s, "take($over)", "take(1e18)", 1) },
		"margin dropped": func(s string) string {
			return strings.Replace(s, "--argjson budget 9750000000", "--argjson budget 10000000000", 1)
		},
		"seeds are not seeds": func(s string) string { return strings.Replace(s, `select(.key | seed | not)`, `select(true)`, 1) },
		"incoming ignored":    func(s string) string { return strings.Replace(s, "+ $incoming - $budget", "- $budget", 1) },
		"fallback dropped": func(s string) string {
			return strings.Replace(s, " | sort_by(if .ref == \"refs/heads/main\" then 0 elif .ref == \"refs/heads/dev\" then 1 else 2 end)", " | map(select(.ref == \"refs/heads/main\"))", 1)
		},
		"fallback skips dev": func(s string) string {
			return strings.Replace(s, "elif .ref == \"refs/heads/dev\" then 1 else 2 end", "else 2 end", 1)
		},
		"fallback sizes from any ref": func(s string) string {
			return strings.Replace(s, "select(sized and (.key as $k", "select((.key as $k", 1)
		},
		"absent lane counts any ref": func(s string) string {
			return strings.Replace(s, "any($all[]; sized and (.key | startswith($p)))", "any($all[]; .key | startswith($p))", 1)
		},
		"reserved size ignored": func(s string) string {
			return strings.Replace(s, "($planned + ([$missing[].d // empty | tonumber] | add // 0))", "$planned", 1)
		},
		"bad reserved size accepted": func(s string) string {
			return strings.Replace(s, ` // error("bad headroom prefix: " + .)`, ` // {p: .}`, 1)
		},
		"absent lane silent": func(s string) string {
			return strings.Replace(s, `for lane in $absent; do`, `for lane in; do`, 1)
		},
		"lane size ignored": func(s string) string {
			return strings.Replace(s, "| add // 0) as $planned", "| length) as $planned", 1)
		},
		"reserve counted as a lane": func(s string) string {
			return strings.Replace(s, `| select(. != "unsized-saves")]`, "]", 1)
		},
		"skip key ignored": func(s string) string {
			return strings.Replace(s, "(($keys | length) > 0 and all(", "(false and all(", 1)
		},
		"skip key on any ref": func(s string) string {
			return strings.Replace(s, ".ref == \"refs/heads/main\" and (.key | matches($k))", "(.key | matches($k))", 1)
		},
		"skip star ignored":  func(s string) string { return strings.Replace(s, `($k | split("*"))`, "[$k]", 1) },
		"skip needs one key": func(s string) string { return strings.Replace(s, "all($keys[];", "any($keys[];", 1) },
		"skip star ends may overlap": func(s string) string {
			return strings.Replace(s, " and (length >= (($p[0] | length) + ($p[-1] | length)))", "", 1)
		},
		"second star ignored": func(s string) string {
			return strings.Replace(s, ` | if (split("*") | length) > 2 then error("skip key with more than one star: " + .) else . end]`, "]", 1)
		},
		"skip star too loose": func(s string) string {
			return strings.Replace(s, "startswith($p[0]) and endswith($p[-1])", "startswith($p[0])", 1)
		},
	} {
		t.Run(name, func(t *testing.T) {
			changed := mutate(run)
			if changed == run {
				t.Fatal("mutation changed nothing; the script text it targets moved")
			}
			if requireHeadroomBehavior(changed) == nil && requireHeadroomCap(changed) == nil {
				t.Fatal("accepted a headroom selection that can delete the wrong entries or too few")
			}
		})
	}
}

// pnpmLockHash is ci.yml's key hash of the pnpm stores: the files whose change makes the weekly run save new ones.
const pnpmLockHash = "${{ hashFiles('.nvmrc', 'web/package.json', 'web/pnpm-lock.yaml', 'web/pnpm-workspace.yaml', 'clients/ts/package.json', 'clients/ts/pnpm-lock.yaml', 'clients/ts/pnpm-workspace.yaml') }}"

// headroomDataPath is where ci-main-headroom.yml checks out the triggering run's commit: data to hash, never run.
const headroomDataPath = "triggering"

// headroomSparse lists the files the skip keys hash and nothing else.
const headroomSparse = `/go.mod
/go.sum
/scripts/ci/go-tool-modules.txt
/.nvmrc
/web/package.json
/web/pnpm-lock.yaml
/web/pnpm-workspace.yaml
/clients/ts/package.json
/clients/ts/pnpm-lock.yaml
/clients/ts/pnpm-workspace.yaml
`

// triggeringPnpmHash is pnpmLockHash read from the data checkout of ci-main-headroom.yml (path triggering).
const triggeringPnpmHash = "${{ hashFiles('triggering/.nvmrc', 'triggering/web/package.json', 'triggering/web/pnpm-lock.yaml', 'triggering/web/pnpm-workspace.yaml', 'triggering/clients/ts/package.json', 'triggering/clients/ts/pnpm-lock.yaml', 'triggering/clients/ts/pnpm-workspace.yaml') }}"

// triggeringGoKeys are the keys ci.yml's jobs save on a go.mod or go.sum change, read from the same data checkout.
const triggeringGoKeys = "go-mod-v2-${{ runner.os }}-${{ hashFiles('triggering/go.mod', 'triggering/go.sum', 'triggering/scripts/ci/go-tool-modules.txt') }}" +
	" go-test-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('triggering/go.mod', 'triggering/go.sum', 'triggering/scripts/ci/go-tool-modules.txt') }}" +
	" go-lint-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('triggering/go.mod', 'triggering/go.sum', 'triggering/scripts/ci/go-tool-modules.txt') }}" +
	" go-generated-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('triggering/go.mod', 'triggering/go.sum') }}" +
	" go-k8s-e2e-v2-${{ runner.os }}-${{ runner.arch }}-${{ steps.runner-cache-abi.outputs.value }}-${{ hashFiles('triggering/go.mod', 'triggering/go.sum') }}-nodwarf"

// headroomPickRun is the step of ci-main-headroom.yml that picks the commit the skip keys read: a workflow_run's
// head_sha only when the compare API proves it an ancestor of github.sha, github.sha otherwise.
const headroomPickRun = `set -euo pipefail
sha=$MAIN_SHA reason="$EVENT_NAME has no workflow run"
if [ "$EVENT_NAME" = workflow_run ]; then
  if [[ $HEAD_SHA =~ ^[0-9a-f]{40}$ ]]; then
    # On failure gh prints the error body to stdout; it must not become the status.
    if status=$(gh api "repos/$GH_REPO/compare/$HEAD_SHA...$MAIN_SHA" --jq .status); then
      case $status in
        ahead | identical) sha=$HEAD_SHA reason="head_sha is an ancestor of main (compare: $status)" ;;
        *) reason="head_sha is not an ancestor of main (compare: $status)" ;;
      esac
    else
      reason="compare failed, using github.sha"
    fi
  else
    reason='head_sha is not a commit id'
  fi
fi
echo "skip keys read $sha: $reason"
echo "sha=$sha" >>"$GITHUB_OUTPUT"
`

var (
	hashFilesCall = regexp.MustCompile(`hashFiles\([^)]*\)`)
	dataPathToken = regexp.MustCompile(`(^|[^A-Za-z0-9_.-])\.?/?` + headroomDataPath + `($|[^A-Za-z0-9_-])`)
)

// requireDataPathOnlyHashed fails on any string of the job that names the head_sha data path, except the data
// checkout's own path and hashFiles(...) arguments. at is the dotted position of v in the job.
func requireDataPathOnlyHashed(v any, at string) error {
	switch x := v.(type) {
	case map[string]any:
		for key, child := range x {
			if err := requireDataPathOnlyHashed(child, at+"."+key); err != nil {
				return err
			}
		}
	case []any:
		for i, child := range x {
			if err := requireDataPathOnlyHashed(child, at+"."+strconv.Itoa(i)); err != nil {
				return err
			}
		}
	case string:
		if at == ".steps.2.with.path" && x == headroomDataPath {
			return nil
		}
		if dataPathToken.MatchString(hashFilesCall.ReplaceAllString(x, "")) {
			return fmt.Errorf("%s names the head_sha data path %s/: it may only be the data checkout's path or hashed", at, headroomDataPath)
		}
	}
	return nil
}

// requireCIMainHeadroom pins ci-main-headroom.yml, the one place that frees room for the weekly ci-main writers.
// Their saves run in ci.yml's jobs, which run PR code in the pull-request workflows and so can never hold
// actions: write; and ci-main.yml is a promotion-proof producer whose job inventory the source proof checks, so
// the step lives in a workflow of its own that runs 45 minutes before ci-main's cron.
func requireCIMainHeadroom(workflow map[string]any) error {
	jobs, _ := workflow["jobs"].(map[string]any)
	if len(jobs) != 1 {
		return fmt.Errorf("ci-main-headroom is its one headroom job")
	}
	top := make([]string, 0, len(workflow))
	for key := range workflow {
		top = append(top, key)
	}
	sort.Strings(top)
	if !reflect.DeepEqual(top, []string{"jobs", "name", "on", "permissions"}) {
		return fmt.Errorf("ci-main-headroom sets only name, triggers, permissions and jobs (got %v)", top)
	}
	if !reflect.DeepEqual(workflow["permissions"], map[string]any{"contents": "read"}) {
		return fmt.Errorf("ci-main-headroom grants read only by default")
	}
	if workflow["concurrency"] != nil {
		return fmt.Errorf("concurrency belongs to the job, after its guard, so a skipped run cannot replace a pending trusted one")
	}
	triggers, _ := workflow["on"].(map[string]any)
	if len(triggers) != 3 {
		return fmt.Errorf("ci-main-headroom runs weekly, manually or on the request of a ci-main run")
	}
	if _, ok := triggers["workflow_dispatch"]; !ok {
		return fmt.Errorf("ci-main-headroom has no manual run")
	}
	if !reflect.DeepEqual(triggers["schedule"], []any{map[string]any{"cron": "38 12 * * 0"}}) {
		return fmt.Errorf("ci-main-headroom runs 45 minutes before ci-main's Sunday cron (13:23)")
	}
	// The request of a manual ci-main run: only main's own runs of ci-main (the trigger filters the branch, the
	// guard re-checks it and the repository, as ci-cache-prune.yml does) and only in this repository's default
	// branch's copy of this file. Type requested, not completed: the saves happen during the run.
	if !reflect.DeepEqual(triggers["workflow_run"], map[string]any{"workflows": []any{"ci-main"}, "types": []any{"requested"}, "branches": []any{"main"}}) {
		return fmt.Errorf("ci-main-headroom starts when a ci-main run on main is requested")
	}
	want := map[string]any{
		"if":              "(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || (github.event_name == 'workflow_run' && github.event.workflow_run.head_branch == 'main' && github.event.workflow_run.head_repository.full_name == github.repository && github.event.workflow_run.path == '.github/workflows/ci-main.yml')) && github.ref == 'refs/heads/main'",
		"runs-on":         "ubuntu-latest",
		"timeout-minutes": 10,
		"permissions":     map[string]any{"contents": "read", "actions": "write"},
		"concurrency":     map[string]any{"group": "ci-main-headroom", "cancel-in-progress": false},
		"steps": []any{
			map[string]any{
				"name": "Check out immutable trusted main without credentials",
				"uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
				"with": map[string]any{"ref": "${{ github.sha }}", "persist-credentials": false},
			},
			map[string]any{
				"name": "Pick the commit the skip keys read",
				"id":   "data",
				"env": map[string]any{
					"GH_TOKEN":   "${{ github.token }}",
					"GH_REPO":    "${{ github.repository }}",
					"EVENT_NAME": "${{ github.event_name }}",
					"HEAD_SHA":   "${{ github.event.workflow_run.head_sha }}",
					"MAIN_SHA":   "${{ github.sha }}",
				},
				"run": headroomPickRun,
			},
			map[string]any{
				"name": "Check out the files the skip keys hash",
				"uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
				"with": map[string]any{
					"ref":                       "${{ steps.data.outputs.sha }}",
					"path":                      "triggering",
					"persist-credentials":       false,
					"sparse-checkout-cone-mode": false,
					"sparse-checkout":           headroomSparse,
				},
			},
			map[string]any{"name": "Select runner cache ABI", "id": "runner-cache-abi", "run": "./scripts/ci/export-runner-cache-abi.sh"},
			map[string]any{
				"name": "Make room in the Actions cache for the weekly pnpm stores",
				"env": map[string]any{
					"GH_TOKEN":          "${{ github.token }}",
					"GH_REPO":           "${{ github.repository }}",
					"HEADROOM_PREFIXES": "pnpm-store-v2-",
					"HEADROOM_SKIP_KEY": "pnpm-store-v2-host-${{ runner.os }}-${{ runner.arch }}-*-" + triggeringPnpmHash + " pnpm-store-v2-playwright-${{ runner.os }}-${{ runner.arch }}-*-" + triggeringPnpmHash,
				},
				"run": "./scripts/ci/cache-prune.sh",
			},
			map[string]any{
				"name": "Make room in the Actions cache for the weekly writers",
				"env": map[string]any{
					"GH_TOKEN":          "${{ github.token }}",
					"GH_REPO":           "${{ github.repository }}",
					"HEADROOM_PREFIXES": "go-mod-v2- go-test-v2- go-lint-v2- go-generated-v2- go-k8s-e2e-v2- go-fuzz-v2- pnpm-store-v2-" + unsizedSaves,
					"HEADROOM_SKIP_KEY": triggeringGoKeys,
				},
				"run": "./scripts/ci/cache-prune.sh",
			},
		},
	}
	got, _ := jobs["headroom"].(map[string]any)
	if err := requireDataPathOnlyHashed(got, ""); err != nil {
		return err
	}
	// The pinned checkout action carries its version comment, which yaml drops; compare the rest exactly.
	steps, ok := got["steps"].([]any)
	if !ok || len(steps) != 6 {
		return fmt.Errorf("headroom is the main checkout, the pick, the data checkout, the ABI, the pnpm lane's script and the go lanes'")
	}
	data, _ := steps[2].(map[string]any)["with"].(map[string]any)
	if data["persist-credentials"] != false || data["sparse-checkout"] != headroomSparse || data["sparse-checkout-cone-mode"] != false || data["path"] != headroomDataPath {
		return fmt.Errorf("the data checkout is credential-less, sparse (no cone) and under %s/", headroomDataPath)
	}
	if !reflect.DeepEqual(got, want) {
		return fmt.Errorf("the ci-main headroom job differs from the reviewed one: %v", got)
	}
	return nil
}

func TestCIMainHeadroomWorkflow(t *testing.T) {
	read := func(name string) ([]byte, map[string]any) {
		raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows", name))
		if err != nil {
			t.Fatal(err)
		}
		var workflow map[string]any
		if err := yaml.Unmarshal(raw, &workflow); err != nil {
			t.Fatal(err)
		}
		return raw, workflow
	}
	raw, workflow := read("ci-main-headroom.yml")
	if err := requireCIMainHeadroom(workflow); err != nil {
		t.Fatal(err)
	}
	// ci-main.yml itself carries no headroom job and no actions: write: the source proof rejects job names it
	// does not know, and its writers' jobs run PR code.
	_, ciMain := read("ci-main.yml")
	mainJobs, _ := ciMain["jobs"].(map[string]any)
	if len(mainJobs) != 1 || mainJobs["validation"] == nil {
		t.Fatalf("ci-main.yml must keep validation as its only job (the promotion proof inventory), got %v", mainJobs)
	}
	if !reflect.DeepEqual(ciMain["permissions"], map[string]any{"actions": "read", "contents": "read"}) {
		t.Fatal("ci-main.yml grants read only")
	}
	// The go step's skip keys are the ones ci.yml looks up, with the hashed files read from the data checkout.
	ciRaw, _ := read("ci.yml")
	quoted := regexp.MustCompile(`'([^']+)'`)
	saved := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^ +key: (go-(?:mod|test|lint|generated|k8s-e2e)-v2-.*)$`).FindAllStringSubmatch(string(ciRaw), -1) {
		saved[quoted.ReplaceAllString(m[1], "'"+headroomDataPath+"/$1'")] = true
	}
	skipped := map[string]bool{}
	for _, key := range strings.Split(triggeringGoKeys, " go-") {
		skipped["go-"+strings.TrimPrefix(key, "go-")] = true
	}
	if !reflect.DeepEqual(saved, skipped) {
		t.Fatalf("ci.yml saves the go lanes under %v, the headroom skips on %v", saved, skipped)
	}
	job := func(w map[string]any) map[string]any { return w["jobs"].(map[string]any)["headroom"].(map[string]any) }
	step := func(w map[string]any, i int) map[string]any { return job(w)["steps"].([]any)[i].(map[string]any) }
	for name, mutate := range map[string]func(map[string]any){
		"token widened": func(w map[string]any) {
			job(w)["permissions"] = map[string]any{"contents": "write", "actions": "write"}
		},
		"no token":             func(w map[string]any) { job(w)["permissions"] = map[string]any{"contents": "read"} },
		"workflow token":       func(w map[string]any) { w["permissions"] = map[string]any{"contents": "read", "actions": "write"} },
		"any ref":              func(w map[string]any) { delete(job(w), "if") },
		"pull request trigger": func(w map[string]any) { w["on"].(map[string]any)["pull_request"] = nil },
		"completed, not requested": func(w map[string]any) {
			w["on"].(map[string]any)["workflow_run"].(map[string]any)["types"] = []any{"completed"}
		},
		"another workflow": func(w map[string]any) {
			w["on"].(map[string]any)["workflow_run"].(map[string]any)["workflows"] = []any{"ci"}
		},
		"every branch": func(w map[string]any) { delete(w["on"].(map[string]any)["workflow_run"].(map[string]any), "branches") },
		"no request trigger": func(w map[string]any) {
			delete(w["on"].(map[string]any), "workflow_run")
			w["on"].(map[string]any)["push"] = nil
		},
		"guard without the branch": func(w map[string]any) {
			job(w)["if"] = strings.Replace(job(w)["if"].(string), " && github.event.workflow_run.head_branch == 'main'", "", 1)
		},
		"guard without the repository": func(w map[string]any) {
			job(w)["if"] = strings.Replace(job(w)["if"].(string), " && github.event.workflow_run.head_repository.full_name == github.repository", "", 1)
		},
		"guard without the ref": func(w map[string]any) {
			job(w)["if"] = strings.Replace(job(w)["if"].(string), " && github.ref == 'refs/heads/main'", "", 1)
		},
		"another cron": func(w map[string]any) {
			w["on"].(map[string]any)["schedule"] = []any{map[string]any{"cron": "0 14 * * 0"}}
		},
		"cancelling group": func(w map[string]any) { job(w)["concurrency"].(map[string]any)["cancel-in-progress"] = true },
		"workflow-level group": func(w map[string]any) {
			w["concurrency"] = job(w)["concurrency"]
			delete(job(w), "concurrency")
		},
		"workflow-level group besides the job's": func(w map[string]any) { w["concurrency"] = job(w)["concurrency"] },
		"no group":                               func(w map[string]any) { delete(job(w), "concurrency") },
		"second job": func(w map[string]any) {
			w["jobs"].(map[string]any)["extra"] = map[string]any{"runs-on": "ubuntu-latest"}
		},
		"main checkout takes the triggering run": func(w map[string]any) {
			step(w, 0)["with"].(map[string]any)["ref"] = "${{ github.event.workflow_run.head_sha || github.sha }}"
		},
		"mutable checkout": func(w map[string]any) { step(w, 0)["with"].(map[string]any)["ref"] = "${{ github.ref }}" },
		"guard without the workflow file": func(w map[string]any) {
			job(w)["if"] = strings.Replace(job(w)["if"].(string), " && github.event.workflow_run.path == '.github/workflows/ci-main.yml'", "", 1)
		},
		"pick trusts head_sha": func(w map[string]any) { step(w, 1)["run"] = "echo \"sha=$HEAD_SHA\" >>\"$GITHUB_OUTPUT\"\n" },
		"pick accepts behind or diverged": func(w map[string]any) {
			step(w, 1)["run"] = strings.Replace(step(w, 1)["run"].(string), "ahead | identical", "ahead | identical | diverged | behind", 1)
		},
		"pick reads the event in the script": func(w map[string]any) {
			step(w, 1)["run"] = strings.Replace(step(w, 1)["run"].(string), "$HEAD_SHA", "${{ github.event.workflow_run.head_sha }}", 1)
		},
		"data checkout of the main sha":    func(w map[string]any) { step(w, 2)["with"].(map[string]any)["ref"] = "${{ github.sha }}" },
		"data checkout keeps credential":   func(w map[string]any) { step(w, 2)["with"].(map[string]any)["persist-credentials"] = true },
		"data checkout is full":            func(w map[string]any) { delete(step(w, 2)["with"].(map[string]any), "sparse-checkout") },
		"data checkout in cone mode":       func(w map[string]any) { step(w, 2)["with"].(map[string]any)["sparse-checkout-cone-mode"] = true },
		"data checkout over the workspace": func(w map[string]any) { delete(step(w, 2)["with"].(map[string]any), "path") },
		"checkout keeps credential":        func(w map[string]any) { step(w, 0)["with"].(map[string]any)["persist-credentials"] = true },
		"runs every week":                  func(w map[string]any) { delete(step(w, 5)["env"].(map[string]any), "HEADROOM_SKIP_KEY") },
		"another lane": func(w map[string]any) {
			step(w, 5)["env"].(map[string]any)["HEADROOM_PREFIXES"] = "go-mod-v2-" + unsizedSaves
		},
		"another script": func(w map[string]any) { step(w, 5)["run"] = "./scripts/ci/cache-prune.sh && true" },
		"k8s-e2e lane dropped": func(w map[string]any) {
			step(w, 5)["env"].(map[string]any)["HEADROOM_PREFIXES"] = "go-mod-v2- go-test-v2- go-lint-v2- go-generated-v2- go-fuzz-v2- pnpm-store-v2-" + unsizedSaves
		},
		"go step ignores the pnpm stores": func(w map[string]any) {
			step(w, 5)["env"].(map[string]any)["HEADROOM_PREFIXES"] = "go-mod-v2- go-test-v2- go-lint-v2- go-generated-v2- go-k8s-e2e-v2- go-fuzz-v2-" + unsizedSaves
		},
		"go step reserves nothing for unsized saves": func(w map[string]any) {
			env := step(w, 5)["env"].(map[string]any)
			env["HEADROOM_PREFIXES"] = strings.Replace(env["HEADROOM_PREFIXES"].(string), unsizedSaves, "", 1)
		},
		"go lanes dropped":     func(w map[string]any) { job(w)["steps"] = job(w)["steps"].([]any)[:5] },
		"pnpm lane dropped":    func(w map[string]any) { job(w)["steps"] = slices.Delete(job(w)["steps"].([]any), 4, 5) },
		"pnpm runs every week": func(w map[string]any) { delete(step(w, 4)["env"].(map[string]any), "HEADROOM_SKIP_KEY") },
		"pnpm skip ignores the locks": func(w map[string]any) {
			step(w, 4)["env"].(map[string]any)["HEADROOM_SKIP_KEY"] = step(w, 5)["env"].(map[string]any)["HEADROOM_SKIP_KEY"]
		},
		"pnpm skip on the host store only": func(w map[string]any) {
			step(w, 4)["env"].(map[string]any)["HEADROOM_SKIP_KEY"] = "pnpm-store-v2-host-${{ runner.os }}-${{ runner.arch }}-*-" + triggeringPnpmHash
		},
		"go skip on the test key only": func(w map[string]any) {
			step(w, 5)["env"].(map[string]any)["HEADROOM_SKIP_KEY"] = "go-" + strings.Split(triggeringGoKeys, " go-")[1]
		},
		"pnpm step after the go step": func(w map[string]any) {
			steps := job(w)["steps"].([]any)
			steps[4], steps[5] = steps[5], steps[4]
		},
		"repository code": func(w map[string]any) {
			job(w)["steps"] = append(job(w)["steps"].([]any), map[string]any{"run": "go run ./scripts/ci/prepare-lint-cache"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			var changed map[string]any
			if err := yaml.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			mutate(changed)
			if requireCIMainHeadroom(changed) == nil {
				t.Fatal("accepted a ci-main headroom workflow outside its trust boundary")
			}
		})
	}
}

// The data-path scan is the semantic guard behind the whole-job comparison, which is edited together with the job:
// each mutation must trip the scan's own message, not the comparison.
func TestCIMainHeadroomDataPathScan(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-main-headroom.yml"))
	if err != nil {
		t.Fatal(err)
	}
	job := func(w map[string]any) map[string]any { return w["jobs"].(map[string]any)["headroom"].(map[string]any) }
	step := func(w map[string]any, i int) map[string]any { return job(w)["steps"].([]any)[i].(map[string]any) }
	for name, mutate := range map[string]func(map[string]any){
		"script run from the data path": func(w map[string]any) {
			step(w, 4)["run"] = "./triggering/scripts/ci/cache-prune.sh"
		},
		"cd into the data path": func(w map[string]any) {
			step(w, 4)["run"] = "cd triggering && ./scripts/ci/cache-prune.sh"
		},
		"working directory in the data path": func(w map[string]any) { step(w, 4)["working-directory"] = "triggering" },
		"job default working directory": func(w map[string]any) {
			job(w)["defaults"] = map[string]any{"run": map[string]any{"working-directory": "triggering"}}
		},
		"action from the data path": func(w map[string]any) {
			job(w)["steps"] = append(job(w)["steps"].([]any), map[string]any{"uses": "./triggering/.github/actions/x"})
		},
		"action that is the data path": func(w map[string]any) { step(w, 4)["uses"] = "./triggering" },
		"env var holding the data path": func(w map[string]any) {
			step(w, 4)["env"].(map[string]any)["D"] = "triggering"
			step(w, 4)["run"] = "$D/scripts/ci/cache-prune.sh"
		},
		"data path outside the checkout step's path": func(w map[string]any) {
			step(w, 3)["with"] = map[string]any{"path": "triggering"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			var changed map[string]any
			if err := yaml.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			mutate(changed)
			err := requireCIMainHeadroom(changed)
			if err == nil || !strings.Contains(err.Error(), "names the head_sha data path") {
				t.Fatalf("want the data-path scan's error, got %v", err)
			}
		})
	}
}

// pickStepRun is the real workflow's "Pick the commit the skip keys read" script, so the test cannot drift from it.
func pickStepRun(t *testing.T) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-main-headroom.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	for _, step := range workflow.Jobs["headroom"].Steps {
		if step.Name == "Pick the commit the skip keys read" {
			return step.Run
		}
	}
	t.Fatal("the pick step is missing")
	return ""
}

func TestCIMainHeadroomPickBehavior(t *testing.T) {
	script := pickStepRun(t)
	head, main := strings.Repeat("a", 40), strings.Repeat("b", 40)
	compare := "repos/o/r/compare/" + head + "..." + main
	for _, tc := range []struct {
		name, event, head, gh string
		want                  string // the sha picked
		wantCall              bool
		reason                string
	}{
		{"ahead", "workflow_run", head, "ahead", head, true, "head_sha is an ancestor of main (compare: ahead)"},
		{"identical", "workflow_run", head, "identical", head, true, "head_sha is an ancestor of main (compare: identical)"},
		{"behind", "workflow_run", head, "behind", main, true, "head_sha is not an ancestor of main (compare: behind)"},
		{"diverged", "workflow_run", head, "diverged", main, true, "head_sha is not an ancestor of main (compare: diverged)"},
		{"gh fails with a body", "workflow_run", head, "fail", main, true, "compare failed, using github.sha"},
		{"head is not a commit id", "workflow_run", "refs/heads/main", "ahead", main, false, "head_sha is not a commit id"},
		{"upper case hex", "workflow_run", strings.Repeat("A", 40), "ahead", main, false, "head_sha is not a commit id"},
		{"schedule", "schedule", head, "ahead", main, false, "schedule has no workflow run"},
		{"dispatch", "workflow_dispatch", head, "ahead", main, false, "workflow_dispatch has no workflow run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			ghStub := `#!/bin/sh
printf '%s\n' "$*" >>"$FAKE_DIR/calls"
if [ "$FAKE_GH" = fail ]; then echo '{"message":"Not Found","status":"404"}'; echo 'gh: Not Found (HTTP 404)' >&2; exit 1; fi
echo "$FAKE_GH"
`
			if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(ghStub), 0o700); err != nil {
				t.Fatal(err)
			}
			output := filepath.Join(dir, "output")
			cmd := exec.CommandContext(context.Background(), "bash", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_DIR="+dir, "FAKE_GH="+tc.gh, "GITHUB_OUTPUT="+output,
				"GH_TOKEN=t", "GH_REPO=o/r", "EVENT_NAME="+tc.event, "HEAD_SHA="+tc.head, "MAIN_SHA="+main)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("pick step failed: %v\n%s", err, out)
			}
			written, _ := os.ReadFile(output)
			if string(written) != "sha="+tc.want+"\n" {
				t.Fatalf("picked %q, want sha=%s", written, tc.want)
			}
			if want := "skip keys read " + tc.want + ": " + tc.reason + "\n"; string(out) != want && !strings.HasSuffix(string(out), want) {
				t.Fatalf("logged %q, want it to end with %q", out, want)
			}
			if strings.Contains(string(out), "message") {
				t.Fatalf("the API error body leaked into the log: %s", out)
			}
			calls, _ := os.ReadFile(filepath.Join(dir, "calls"))
			if !tc.wantCall {
				if len(calls) != 0 {
					t.Fatalf("gh must not be called, got %q", calls)
				}
				return
			}
			if got := strings.Fields(string(calls)); len(got) < 2 || got[0] != "api" || got[1] != compare {
				t.Fatalf("gh called as %q, want api %s (head...main)", calls, compare)
			}
		})
	}
}

// The skip keys of the headroom are only as good as pnpmLockHash: if ci.yml hashes another file, the
// skip key never matches and the headroom sizes the stores every week.
func TestPnpmLockHashMatchesCIPnpmStoreKeys(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	host, playwright := 0, 0
	for _, line := range strings.Split(string(raw), "\n") {
		key, ok := strings.CutPrefix(strings.TrimSpace(line), "key: pnpm-store-v2-")
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(key, "host-"):
			host++
		case strings.HasPrefix(key, "playwright-"):
			playwright++
		default:
			t.Errorf("ci.yml pnpm store key %q is neither a host nor a playwright store", line)
		}
		if !strings.HasSuffix(key, "-"+pnpmLockHash) {
			t.Errorf("ci.yml pnpm store key %q does not end in the hash list the headroom skip key uses", line)
		}
	}
	if host != 2 || playwright != 2 {
		t.Fatalf("ci.yml has %d host and %d playwright pnpm store keys, want 2 and 2", host, playwright)
	}
}
