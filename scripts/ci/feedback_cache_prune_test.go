package ci_test

import (
	"context"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The seed leaves one superseded set per day or per commit behind. The prune job removes them so
// the repository cache budget holds one set per family. It is a separate job so that the one that
// compiles keeps a read-only token; these tests pin that boundary and run the real script against a
// fake `gh`, so the deletion prefix is checked by what it deletes, not by how it reads.

const pruneStepName = "Delete the superseded seeds of this family and entry"

const pruneTrustedRefs = "!cancelled() && needs.seed.result != 'skipped' && (((github.event_name == 'workflow_dispatch' || github.event_name == 'schedule') && github.ref == 'refs/heads/main') || ((github.event_name == 'workflow_dispatch' || github.event_name == 'push') && github.ref == 'refs/heads/dev'))"

func requirePruneJob(workflow map[string]any) (string, error) {
	jobs, _ := workflow["jobs"].(map[string]any)
	prune, _ := jobs["prune"].(map[string]any)
	if prune == nil {
		return "", fmt.Errorf("the seed must prune what it supersedes")
	}
	if prune["needs"] != "seed" || prune["if"] != pruneTrustedRefs {
		return "", fmt.Errorf("prune must follow a successful seed and run only for trusted main and dev")
	}
	if !reflect.DeepEqual(prune["permissions"], map[string]any{"actions": "write"}) {
		return "", fmt.Errorf("prune must hold actions: write and nothing else")
	}
	for _, key := range []string{"container", "services", "continue-on-error", "defaults"} {
		if prune[key] != nil {
			return "", fmt.Errorf("prune must not set %s", key)
		}
	}
	if !reflect.DeepEqual(prune["strategy"], map[string]any{"fail-fast": false, "matrix": map[string]any{"entry": []any{"application", "cli", "tooling"}}}) {
		return "", fmt.Errorf("prune must visit exactly the seeded entries, one prefix each")
	}
	if !reflect.DeepEqual(prune["env"], map[string]any{
		"GH_TOKEN": "${{ github.token }}", "GH_REPO": "${{ github.repository }}",
		"ABI": "${{ needs.seed.outputs.abi }}", "SEED_DAY": "${{ needs.seed.outputs.day }}", "ENTRY": "${{ matrix.entry }}",
	}) {
		return "", fmt.Errorf("prune must take its identity from the seed run and the workflow token only")
	}
	steps, _ := prune["steps"].([]any)
	if len(steps) != 1 {
		return "", fmt.Errorf("prune is a single script step: no checkout, no action, no repository code")
	}
	step, _ := steps[0].(map[string]any)
	run, _ := step["run"].(string)
	if step["name"] != pruneStepName || run == "" || step["uses"] != nil || step["working-directory"] != nil || step["shell"] != nil || step["continue-on-error"] != nil || step["env"] != nil || step["if"] != nil {
		return "", fmt.Errorf("prune must run one inline script with nothing from the repository")
	}
	seed, _ := jobs["seed"].(map[string]any)
	if !reflect.DeepEqual(seed["outputs"], map[string]any{
		"abi": "${{ steps.runner-cache-abi.outputs.value }}", "day": "${{ steps.seed-day.outputs.value }}",
	}) {
		return "", fmt.Errorf("the seed must hand its ABI and day to prune")
	}
	return run, nil
}

type fakeReuseEntry struct{ id, key, created, ref string }

// runPrune executes the script with a fake gh. The fake serves the API's JSON page (actions_caches
// with id, key, ref and created_at) for every cache regardless of the requested key and ref, as a
// hostile or lagging server could, and applies the script's real --jq expression with jq.
func runPrune(script string, env map[string]string, caches []fakeReuseEntry, missing, broken string) (deleted []string, listed string, err error) {
	dir, err := os.MkdirTemp("", "prune-test")
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	type apiCache struct {
		ID      int    `json:"id"`
		Ref     string `json:"ref"`
		Key     string `json:"key"`
		Created string `json:"created_at"`
	}
	page := struct {
		Total  int        `json:"total_count"`
		Caches []apiCache `json:"actions_caches"`
	}{Total: len(caches)}
	for _, c := range caches {
		id, err := strconv.Atoi(c.id)
		if err != nil {
			return nil, "", err
		}
		page.Caches = append(page.Caches, apiCache{ID: id, Ref: c.ref, Key: c.key, Created: c.created})
	}
	raw, err := json.Marshal(page)
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "page.json"), raw, 0o600); err != nil {
		return nil, "", err
	}
	gh := `#!/bin/sh
[ "$1" = api ] || exit 64
shift
if [ "$1" = --paginate ]; then
	printf '%s\n' "$2" >"$FAKE_DIR/listed"
	[ "$3" = --jq ] || exit 66
	exec jq -r "$4" "$FAKE_DIR/page.json"
fi
[ "$1" = -X ] && [ "$2" = DELETE ] || exit 65
id=${3##*/}
case "$id" in
	"$FAKE_MISSING") echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
	"$FAKE_BROKEN") echo 'gh: Forbidden (HTTP 403)' >&2; exit 1 ;;
esac
printf '%s\n' "$id" >>"$FAKE_DIR/deleted"
`
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0o700); err != nil {
		return nil, "", err
	}
	cmd := exec.CommandContext(context.Background(), "bash", "-c", script)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "FAKE_DIR="+dir, "FAKE_MISSING="+missing, "FAKE_BROKEN="+broken, "RUNNER_TEMP="+dir, "RUNNER_OS=Linux", "RUNNER_ARCH=X64")
	for k, v := range env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	out, runErr := cmd.CombinedOutput()
	if raw, readErr := os.ReadFile(filepath.Join(dir, "deleted")); readErr == nil {
		deleted = strings.Fields(string(raw))
	}
	if raw, readErr := os.ReadFile(filepath.Join(dir, "listed")); readErr == nil {
		listed = strings.TrimSpace(string(raw))
	}
	if runErr != nil {
		return deleted, listed, fmt.Errorf("%w: %s", runErr, out)
	}
	return deleted, listed, nil
}

func pruneReuseEntries() []fakeReuseEntry {
	const base = "go-feedback-v2-Linux-X64-ubuntu24-"
	caches := []fakeReuseEntry{
		{"1", base + "main-application-h1-w1-shaNEW-2026-11-25", "2026-11-25T03:40:00Z", ""},
		{"2", base + "main-application-h1-w1-shaOLD-2026-11-24", "2026-11-24T03:40:00Z", ""},
		{"3", base + "main-application-h0-w0-shaOLDER-2026-11-20", "2026-11-20T03:40:00Z", ""},
		{"4", base + "dev-application-h1-w1-dev-2026-11-24", "2026-11-24T12:00:00Z", ""},
		{"5", base + "main-cli-h1-w1-shaOLD-2026-11-24", "2026-11-24T03:40:00Z", ""},
		{"6", base + "main-tooling-h1-w1-shaOLD-2026-11-24", "2026-11-24T03:40:00Z", ""},
		{"7", "go-feedback-v2-Linux-X64-ubuntu22-main-application-h1-w1-shaOLD-2026-11-01", "2026-11-01T03:40:00Z", ""},
		{"8", "go-test-v2-Linux-X64-ubuntu24-hash", "2026-11-24T03:40:00Z", ""},
		{"9", base + "main-applicationX-h1-w1-shaOLD-2026-11-24", "2026-11-24T03:40:00Z", ""},
		{"10", base + "main-application-h1-w1-shaOTHER-NEWER-2026-11-25", "2026-11-25T05:00:00Z", ""},
		{"11", base + "dev-application-h1-w1-dev-2026-11-25", "2026-11-25T08:00:00Z", ""},
		{"12", base + "dev-application-h1-w1-dev-2026-11-23", "2026-11-23T08:00:00Z", ""},
		{"13", base + "dev-tooling-h1-w1-dev-2026-11-23", "2026-11-23T08:00:00Z", ""},
		// The same prefix on a pull request's merge ref: not this run's ref, so never deleted, whatever
		// the server returns.
		{"14", base + "main-application-h1-w1-shaPR-2026-11-23", "2026-11-23T03:40:00Z", "refs/pull/9/merge"},
		{"15", base + "dev-application-h1-w1-dev-2026-11-22", "2026-11-22T08:00:00Z", "refs/pull/9/merge"},
		// A quiet main: the same commit seeded on two days. The daily component of the key makes the
		// save happen every day; the older day's entry is superseded though its sha is this run's.
		{"16", base + "main-cli-h1-w1-shaNEW-2026-11-24", "2026-11-24T13:20:00Z", ""},
		{"17", base + "main-cli-h1-w1-shaNEW-2026-11-25", "2026-11-25T13:20:00Z", ""},
		// Another commit seeded earlier the same day is superseded by this run's entry, which the day
		// alone must not protect.
		{"18", base + "main-tooling-h1-w1-shaOTHER-2026-11-25", "2026-11-25T02:00:00Z", ""},
		{"19", base + "main-tooling-h1-w1-shaNEW-2026-11-25", "2026-11-25T13:20:00Z", ""},
		// Dev's key has no commit, only the day: two entries of one day are two seeds, and only the newest stays.
		{"20", base + "dev-application-h1-w1-dev-2026-11-25", "2026-11-25T02:00:00Z", ""},
	}
	for i := range caches {
		if caches[i].ref != "" {
			continue
		}
		caches[i].ref = "refs/heads/main"
		if strings.Contains(caches[i].key, "-dev-") {
			caches[i].ref = "refs/heads/dev"
		}
	}
	return caches
}

func pruneEnv(ref, entry string) map[string]string {
	return map[string]string{
		"GH_TOKEN": "t", "GH_REPO": "o/r", "ABI": "ubuntu24", "SEED_DAY": "2026-11-25", "ENTRY": entry,
		"GITHUB_REF": ref, "GITHUB_SHA": "shaNEW",
	}
}

// requirePruneBehavior is the contract: which ids the script may delete for each context.
func requirePruneBehavior(script string) error {
	type scenario struct {
		name, ref, entry, wantList string
		wantDeleted                []string
	}
	for _, sc := range []scenario{
		// Main keeps the key it just saved and the newest entry; the older main sets go. Nothing of the
		// dev family, another entry, another ABI or another cache family is touched.
		{"main application", "refs/heads/main", "application", "key=go-feedback-v2-Linux-X64-ubuntu24-main-application-", []string{"2", "3"}},
		{"main cli", "refs/heads/main", "cli", "key=go-feedback-v2-Linux-X64-ubuntu24-main-cli-", []string{"16", "5"}},
		// Dev keeps only its newest entry, removes every other (the same day's older one too), and never touches a main entry.
		{"dev application", "refs/heads/dev", "application", "key=go-feedback-v2-Linux-X64-ubuntu24-dev-application-", []string{"20", "4", "12"}},
		{"main tooling", "refs/heads/main", "tooling", "key=go-feedback-v2-Linux-X64-ubuntu24-main-tooling-", []string{"18", "6"}},
		{"dev tooling", "refs/heads/dev", "tooling", "key=go-feedback-v2-Linux-X64-ubuntu24-dev-tooling-", nil},
	} {
		deleted, listed, err := runPrune(script, pruneEnv(sc.ref, sc.entry), pruneReuseEntries(), "", "")
		if err != nil {
			return fmt.Errorf("%s: %w", sc.name, err)
		}
		if !strings.Contains(listed, sc.wantList) || !strings.Contains(listed, "ref="+sc.ref+"&") {
			return fmt.Errorf("%s: lists %q, want the exact prefix %q on its own ref", sc.name, listed, sc.wantList)
		}
		if !reflect.DeepEqual(deleted, sc.wantDeleted) {
			return fmt.Errorf("%s: deleted %v, want %v", sc.name, deleted, sc.wantDeleted)
		}
	}
	// An entry that is already gone is success; any other failure is not.
	gone, _, err := runPrune(script, pruneEnv("refs/heads/main", "application"), pruneReuseEntries(), "2", "")
	if err != nil {
		return fmt.Errorf("a 404 on delete must count as deleted: %w", err)
	}
	// 2 is the 404; the delete after it (3) must still happen.
	if !reflect.DeepEqual(gone, []string{"3"}) {
		return fmt.Errorf("a 404 on delete must not stop the deletes after it: deleted %v, want [3]", gone)
	}
	if _, _, err := runPrune(script, pruneEnv("refs/heads/main", "application"), pruneReuseEntries(), "", "2"); err == nil {
		return fmt.Errorf("a failed delete must fail the job")
	}
	// Missing identity from the seed fails closed instead of building a short prefix.
	env := pruneEnv("refs/heads/main", "application")
	env["ABI"] = ""
	if _, _, err := runPrune(script, env, pruneReuseEntries(), "", ""); err == nil {
		return fmt.Errorf("prune without the seed's ABI must refuse")
	}
	return nil
}

func TestSeedPrunesSupersededEntriesOnly(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), backendSeedWorkflow))
	if err != nil {
		t.Fatal(err)
	}
	var workflow map[string]any
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	script, err := requirePruneJob(workflow)
	if err != nil {
		t.Fatal(err)
	}
	if err := requirePruneBehavior(script); err != nil {
		t.Fatal(err)
	}

	prune := func(w map[string]any) map[string]any { return w["jobs"].(map[string]any)["prune"].(map[string]any) }
	structural := map[string]func(map[string]any){
		"widened permissions":  func(w map[string]any) { prune(w)["permissions"].(map[string]any)["contents"] = "write" },
		"contents read added":  func(w map[string]any) { prune(w)["permissions"].(map[string]any)["contents"] = "read" },
		"no permissions block": func(w map[string]any) { delete(prune(w), "permissions") },
		"checks out the repository": func(w map[string]any) {
			prune(w)["steps"] = append([]any{map[string]any{"uses": "actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1"}}, prune(w)["steps"].([]any)...)
		},
		"runs repository code": func(w map[string]any) {
			prune(w)["steps"].([]any)[0].(map[string]any)["run"] = "./scripts/ci/prune.sh"
			prune(w)["steps"].([]any)[0].(map[string]any)["working-directory"] = "source"
		},
		"runs without the seed": func(w map[string]any) { delete(prune(w), "needs") },
		"runs for any ref":      func(w map[string]any) { prune(w)["if"] = "success()" },
		"runs after a failed seed": func(w map[string]any) {
			prune(w)["if"] = strings.Replace(pruneTrustedRefs, "!cancelled() && needs.seed.result != 'skipped' && ", "always() && ", 1)
		},
		// One failing leg must not leave the other legs' daily keys unpruned.
		"runs only after a clean seed": func(w map[string]any) {
			prune(w)["if"] = strings.Replace(pruneTrustedRefs, "!cancelled() && needs.seed.result != 'skipped' && ", "success() && ", 1)
		},
		"runs after a skipped seed": func(w map[string]any) {
			prune(w)["if"] = strings.Replace(pruneTrustedRefs, " && needs.seed.result != 'skipped'", "", 1)
		},
		"extra entry": func(w map[string]any) {
			prune(w)["strategy"].(map[string]any)["matrix"].(map[string]any)["entry"] = []any{"application", "cli", "tooling", ""}
		},
		"seed keeps write token": func(w map[string]any) {
			w["jobs"].(map[string]any)["seed"].(map[string]any)["permissions"] = map[string]any{"actions": "write"}
		},
		"seed hands over no ABI":    func(w map[string]any) { delete(w["jobs"].(map[string]any)["seed"].(map[string]any), "outputs") },
		"entry taken from the repo": func(w map[string]any) { prune(w)["env"].(map[string]any)["ENTRY"] = "${{ github.head_ref }}" },
	}
	for name, mutate := range structural {
		t.Run("structure/"+name, func(t *testing.T) {
			var changed map[string]any
			if err := yaml.Unmarshal(raw, &changed); err != nil {
				t.Fatal(err)
			}
			mutate(changed)
			_, pruneErr := requirePruneJob(changed)
			seedErr := requireBackendSeed(changed)
			if pruneErr == nil && seedErr == nil {
				t.Fatal("accepted a prune job outside its trust boundary")
			}
		})
	}
	scriptMutations := map[string]func(string) string{
		"prefix without the entry": func(s string) string { return strings.Replace(s, "-${family}-${ENTRY}-\"", "-${family}-\"", 1) },
		"prefix without the family": func(s string) string {
			return strings.Replace(s, "-${ABI}-${family}-${ENTRY}-", "-${ABI}-${ENTRY}-", 1)
		},
		"prefix without the ABI": func(s string) string { return strings.Replace(s, "${RUNNER_ARCH}-${ABI}-", "${RUNNER_ARCH}-", 1) },
		"server filter trusted": func(s string) string {
			return strings.Replace(s, "awk -F'\\t' -v p=\"$prefix\" 'index($2, p) == 1' | ", "", 1)
		},
		"loose prefix match": func(s string) string {
			return strings.Replace(s, "index($2, p) == 1", "index($2, \"-\" ENVIRON[\"ENTRY\"] \"-\") > 0", 1)
		},
		"ref not checked": func(s string) string { return strings.Replace(s, "select(.ref == env.GITHUB_REF) | ", "", 1) },
		"jq field renamed": func(s string) string {
			return strings.Replace(s, "[.id, .key, .created_at]", "[.id, .name, .created_at]", 1)
		},
		"jq output not tsv": func(s string) string { return strings.Replace(s, "| @tsv'", "| @csv'", 1) },
		"newest not kept":   func(s string) string { return strings.Replace(s, "[ \"$id\" != \"$newest\" ] || continue", "true", 1) },
		"just saved not kept": func(s string) string {
			return strings.Replace(s, "case \"$key\" in *\"-${suffix}\") continue ;; esac", "true", 1)
		},
		"not scoped to the ref": func(s string) string { return strings.Replace(s, "&ref=${GITHUB_REF}", "", 1) },
		"404 is failure": func(s string) string {
			return strings.Replace(s, "grep -q 'HTTP 404' \"${RUNNER_TEMP}/delete.err\" || ", "", 1)
		},
		"any failure is success": func(s string) string {
			return strings.Replace(s, "{ cat \"${RUNNER_TEMP}/delete.err\" >&2; exit 1; }", "true", 1)
		},
		"empty identity tolerated": func(s string) string {
			return strings.Replace(s, "[ -n \"$ABI\" ] && [ -n \"$SEED_DAY\" ] ||", "true ||", 1)
		},
		"keeps any entry of the day for main": func(s string) string {
			return strings.Replace(s, "suffix=$GITHUB_SHA-$SEED_DAY", "suffix=$SEED_DAY", 1)
		},
		"keeps dev's same-day entries": func(s string) string {
			s = strings.Replace(s, "then family=dev; fi", "then family=dev; suffix=dev-$SEED_DAY; fi", 1)
			return strings.Replace(s, `if [ "$family" = main ]; then case`, "if true; then case", 1)
		},
	}
	for name, mutate := range scriptMutations {
		t.Run("script/"+name, func(t *testing.T) {
			changed := mutate(script)
			if changed == script {
				t.Fatal("mutation changed nothing; the script text it targets moved")
			}
			if requirePruneBehavior(changed) == nil {
				t.Fatal("accepted a prune script that can delete the wrong entries")
			}
		})
	}
}

// The cache-policy fixture compares each writer's whole `if:` guard. A guard that merely contains
// the trusted one, or a dev ref outside the seed workflow, fails it.
func TestReusePolicyWriterGuardIsExact(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	const mainGuard = "(github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'"
	for _, tc := range []struct{ name, file, from, to string }{
		{"seed guard widened with an alternative", "ci-feedback-backend-cache.yml", "github.ref == 'refs/heads/dev')\n        uses:", "github.ref == 'refs/heads/dev' || github.event_name == 'pull_request')\n        uses:"},
		{"main guard widened with an alternative", "ci-lint-cache.yml", mainGuard + "\n        uses:", mainGuard + " || github.event_name == 'pull_request'\n        uses:"},
		{"main guard with a trailing alternative", "ci-race-cache.yml", "github.ref == 'refs/heads/main'\n        uses:", "github.ref == 'refs/heads/main' || true\n        uses:"},
		{"dev ref outside the seed", "ci-tool-cache.yml", mainGuard + "\n        uses:", "(" + mainGuard + " || (github.event_name == 'workflow_dispatch' || github.event_name == 'push') && github.ref == 'refs/heads/dev')\n        uses:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(root, ".github/workflows", tc.file)
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.WriteFile(path, original, 0o644) }()
			changed := strings.Replace(string(original), tc.from, tc.to, 1)
			if changed == string(original) {
				t.Fatal("mutation changed nothing; the guard text it targets moved")
			}
			if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			if err == nil || !strings.Contains(out, "cache writer without trusted-main exact-miss guard in "+tc.file) {
				t.Fatalf("accepted a cache writer guard that is not the exact trusted one: %v\n%s", err, out)
			}
		})
	}
}

// Every YAML spelling of a save step is judged by that step's own `if:` (#1657).
func TestReusePolicyParsesEverySaveStepForm(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	const guard = "success() && steps.seed.outputs.cache-hit != 'true' && (github.event_name == 'workflow_dispatch' || github.event_name == 'schedule' || github.event_name == 'repository_dispatch') && github.ref == 'refs/heads/main'"
	const save = "actions/cache/save@55cc8345863c7cc4c66a329aec7e433d2d1c52a9"
	// A guarded step first: its condition must not carry over to the next one.
	const job = "\n  forms:\n    runs-on: ubuntu-latest\n"
	const steps = job + "    steps:\n      - name: guarded\n        if: >-\n          " + guard + "\n        run: 'true'\n"
	path := filepath.Join(root, ".github/workflows/ci-tool-cache.yml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, job string
		accepted  bool
	}{
		{name: "guarded flow step", job: job + "    steps: [{uses: " + save + ", if: \"" + guard + "\"}]\n", accepted: true},
		{name: "guarded quoted key", job: steps + "      - if: >-\n          " + guard + "\n        \"uses\": " + save + "\n", accepted: true},
		{name: "inline step list", job: job + "    steps: [{uses: " + save + "}]\n"},
		{name: "flow mapping step", job: steps + "      - {uses: " + save + "}\n"},
		{name: "quoted key", job: steps + "      - if: >-\n          always()\n        \"uses\": " + save + "\n"},
		{name: "spaced key", job: steps + "      - if: >-\n          always()\n        uses : " + save + "\n"},
		{name: "guard under env", job: steps + "      - env:\n          if: >-\n            " + guard + "\n        uses: " + save + "\n"},
		{name: "guard under with", job: steps + "      - with:\n          if: >-\n            " + guard + "\n        uses: " + save + "\n"},
		{name: "aliased action", job: job + "    env:\n      ACTION: &u " + save + "\n    steps:\n      - uses: *u\n"},
		{name: "aliased step", job: job + "    env: &s\n      uses: " + save + "\n    steps:\n      - *s\n"},
		{name: "capitalised action", job: steps + "      - uses: Actions/cache/save@v6\n"},
		{name: "combined cache action", job: steps + "      - if: >-\n          " + guard + "\n        uses: Actions/cache@v6\n"},
		// A shared object is judged where it carries its own `if:`; a guard elsewhere never covers it.
		{name: "steps shared under a guarded and an unguarded job", job: job + "    if: >-\n      " + guard + "\n    steps: &shared [{uses: " + save + "}]\n  other:\n    runs-on: ubuntu-latest\n    steps: *shared\n"},
		{name: "action shared by a guarded and an unguarded step", job: steps + "      - if: >-\n          " + guard + "\n        uses: &action " + save + "\n      - uses: *action\n"},
		{name: "merge key", job: job + "    env: &base {A: b}\n    steps: [{<<: *base, run: 'true'}]\n"},
		{name: "unparsable workflow", job: job + "    steps: [\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(string(original)+tc.job), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			if tc.accepted {
				if err != nil {
					t.Fatalf("refused a guarded save: %v\n%s", err, out)
				}
			} else if tc.name == "combined cache action" && !strings.Contains(out, "not actions/cache\n") {
				t.Fatalf("no advice to split the combined action: %v\n%s", err, out)
			} else if err == nil || !strings.Contains(out, "cache writer without trusted-main exact-miss guard in ci-tool-cache.yml") {
				t.Fatalf("accepted an unguarded save: %v\n%s", err, out)
			}
		})
	}
}

// A checkout's own yaml.py must never judge its workflows, however the working directory gets onto
// sys.path: `-c` and `-` add it themselves, and PYTHONPATH can name it outright or by an empty entry.
func TestReusePolicyNeverImportsYAMLFromTheCheckout(t *testing.T) {
	t.Parallel()
	root, _ := reusePolicyFixture(t)
	workflow := filepath.Join(root, ".github/workflows/ci-tool-cache.yml")
	original, err := os.ReadFile(workflow)
	if err != nil {
		t.Fatal(err)
	}
	unguarded := "\n  decoy:\n    runs-on: ubuntu-latest\n    steps: [{uses: actions/cache/save@v6}]\n"
	if err := os.WriteFile(workflow, []byte(string(original)+unguarded), 0o644); err != nil {
		t.Fatal(err)
	}
	// The decoy records that it was imported and reads every workflow as empty.
	decoy := "open(__file__ + '.imported', 'w')\ndef safe_load(stream):\n    return {}\n"
	if err := os.WriteFile(filepath.Join(root, "yaml.py"), []byte(decoy), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, pythonPath := range []string{"", ".", "x:", root} {
		command := exec.CommandContext(context.Background(), "sh", "scripts/ci/check-cache-policy_test.sh")
		command.Dir = root
		command.Env = append(os.Environ(), "PYTHONPATH="+pythonPath, "PYTHONDONTWRITEBYTECODE=1")
		out, err := command.CombinedOutput()
		if err == nil || !strings.Contains(string(out), "cache writer without trusted-main exact-miss guard in ci-tool-cache.yml") {
			t.Errorf("PYTHONPATH=%q: accepted an unguarded save: %v\n%s", pythonPath, err, out)
		}
		if _, err := os.Stat(filepath.Join(root, "yaml.py.imported")); !errors.Is(err, fs.ErrNotExist) {
			t.Fatalf("PYTHONPATH=%q: the checkout's yaml.py was imported: %v", pythonPath, err)
		}
	}
}

// Aliases let a few lines reach the same containers 2^depth ways; the walk must visit each once.
// The count of walk calls is bounded, so an exponential walk fails at once instead of timing out.
func TestReusePolicyWalksEachAliasedContainerOnce(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/check-cache-policy_test.sh"))
	if err != nil {
		t.Fatal(err)
	}
	_, rest, found := strings.Cut(string(raw), "cat <<'PY'; }")
	_, rest, opened := strings.Cut(rest, "\n")
	policy, _, closed := strings.Cut(rest, "\nPY\n")
	if !found || !opened || !closed {
		t.Fatal("the policy's Python heredoc is not where this test expects it")
	}
	const driver = `import os, sys
calls = 0
def count(frame, event, arg):
    global calls
    if event == "call" and frame.f_code.co_name == "unguarded":
        calls += 1
        if calls > 1000:
            sys.exit("walk budget exceeded")
source = sys.stdin.read()
sys.setprofile(count)
exec(source, {"__name__": "__main__", "os": os, "sys": sys})`
	chain := "x:\n  - &l0 {k: v}\n"
	for level := 1; level <= 40; level++ {
		chain += fmt.Sprintf("  - &l%d {a: *l%d, b: *l%d}\n", level, level-1, level-1)
	}
	path := filepath.Join(t.TempDir(), "chain.yml")
	if err := os.WriteFile(path, []byte(chain), 0o600); err != nil {
		t.Fatal(err)
	}
	command := exec.CommandContext(context.Background(), "python3", "-c", driver, path)
	command.Stdin = strings.NewReader(policy)
	if out, err := command.CombinedOutput(); err != nil {
		t.Fatalf("a clean aliased chain must pass within the walk budget: %v\n%s", err, out)
	}
}

// reusePolicyFixture copies what the cache-policy script reads into a temporary tree and returns
// its root with a runner for the script; the unmodified tree must pass.
func reusePolicyFixture(t *testing.T) (string, func() (string, error)) {
	t.Helper()
	repo := repositoryRoot(t)
	root := t.TempDir()
	files := []string{"scripts/ci/check-cache-policy_test.sh", "scripts/ci/populate-go-module-cache.sh", "scripts/ci/go-tool-modules.txt", "scripts/ci/verify-docs.sh", "web/package.json", "docs/site/package.json"}
	entries, err := os.ReadDir(filepath.Join(repo, ".github/workflows"))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".yml") || strings.HasSuffix(entry.Name(), ".yaml") {
			files = append(files, filepath.Join(".github/workflows", entry.Name()))
		}
	}
	for _, name := range files {
		raw, err := os.ReadFile(filepath.Join(repo, name))
		if err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(target, raw, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	run := reusePolicyRun(root)
	if out, err := run(); err != nil {
		t.Fatalf("unmodified workflows refused: %v\n%s", err, out)
	}
	return root, run
}

func reusePolicyRun(root string) func() (string, error) {
	return func() (string, error) {
		out, err := exec.CommandContext(context.Background(), "sh", filepath.Join(root, "scripts/ci/check-cache-policy_test.sh")).CombinedOutput()
		return string(out), err
	}
}

// reusePolicyCopy copies a tree reusePolicyFixture already ran clean, so each case mutates its own copy
// without repeating that baseline run.
func reusePolicyCopy(t *testing.T, base string) (string, func() (string, error)) {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS(base)); err != nil {
		t.Fatal(err)
	}
	return root, reusePolicyRun(root)
}

// A folded `if:` ends where a key of the step's own indentation begins, so a key between the guard and `uses:`
// is not part of the guard.
func TestReusePolicyFoldedGuardEndsAtASiblingKey(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	path := filepath.Join(root, ".github/workflows/ci-race-cache.yml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	const guardEnd = "github.ref == 'refs/heads/main'\n        uses: actions/cache/save@"
	head, tail, ok := strings.Cut(string(original), "- name: Save race seed from trusted main only\n")
	if !ok || !strings.Contains(tail, guardEnd) {
		t.Fatal("ci-race-cache.yml no longer saves this way")
	}
	changed := head + "- name: Save race seed from trusted main only\n" + strings.Replace(tail, guardEnd, "github.ref == 'refs/heads/main'\n        timeout-minutes: 5\n        uses: actions/cache/save@", 1)
	if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
		t.Fatal(err)
	}
	if out, err := run(); err != nil {
		t.Fatalf("refused a guarded save step with a timeout between its guard and its action: %v\n%s", err, out)
	}
}

// A step may start with any key, so an unnamed save step must not pass on the guard of the step
// before it.
func TestReusePolicyGuardDoesNotCarryIntoTheNextStep(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	const saveName = "      - name: Save bounded feedback seed from a trusted branch only\n"
	const saveUses = "        uses: actions/cache/save@"
	for name, start := range map[string]string{
		"after a run step":   "        run: 'true'\n      - uses: actions/cache/save@",
		"step with id first": "        uses: actions/checkout@v7\n      - id: save\n        if: always()\n        uses: actions/cache/save@",
		"dash alone":         "        uses: actions/checkout@v7\n      -\n        uses: actions/cache/save@",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, ".github/workflows/ci-feedback-backend-cache.yml")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.WriteFile(path, original, 0o644) }()
			if strings.Count(string(original), saveName) != 1 || strings.Count(string(original), saveUses) != 1 {
				t.Fatal("ci-feedback-backend-cache.yml no longer saves this way")
			}
			// The named step keeps its trusted guard but no longer saves; the save becomes a new step.
			changed := strings.Replace(string(original), saveUses, start, 1)
			if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			if err == nil || !strings.Contains(out, "cache writer without trusted-main exact-miss guard in ci-feedback-backend-cache.yml") {
				t.Fatalf("accepted an unguarded save step: %v\n%s", err, out)
			}
		})
	}
}

// A step may start with any key, so an unnamed restore with a wrong path must not pass on the
// good named restore before it.
func TestReusePolicyReaderCheckSeesUnnamedSteps(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	path := filepath.Join(root, ".github/workflows/ci-golangci.yml")
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.WriteFile(path, original, 0o644) }()
	const after = "          restore-keys: go-mod-v2-${{ runner.os }}-\n"
	if strings.Count(string(original), after) != 1 {
		t.Fatal("ci-golangci.yml no longer restores the module cache this way")
	}
	for name, step := range map[string]string{
		"dash and uses": "      - uses: actions/cache/restore@v6\n",
		"dash alone":    "      -\n        uses: actions/cache/restore@v6\n",
	} {
		t.Run(name, func(t *testing.T) {
			unnamed := after + step + "        with:\n          path: ~/go/pkg/mod/cache\n          key: go-mod-v2-wrong\n"
			if err := os.WriteFile(path, []byte(strings.Replace(string(original), after, unnamed, 1)), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			if err == nil || !strings.Contains(out, "incompatible Go cache reader in ci-golangci.yml") {
				t.Fatalf("accepted an unnamed restore step with a wrong path and key: %v\n%s", err, out)
			}
		})
	}
}

// The module cache path is part of the cache version: a drifted spelling is a silent miss on every
// restore, so each module reader must carry the exact path line.
func TestReusePolicyModulePathIsExact(t *testing.T) {
	t.Parallel()
	root, run := reusePolicyFixture(t)
	const exact = "path: ~/go/pkg/mod/cache/download\n"
	for name, drifted := range map[string]string{
		"parent directory":        "path: ~/go/pkg/mod/cache\n",
		"trailing slash":          "path: ~/go/pkg/mod/cache/download/\n",
		"extracted tree":          "path: ~/go/pkg/mod\n",
		"extracted tree (quoted)": "path: \"~/go/pkg/mod\"\n",
		"different sub-path":      "path: ~/go/pkg/mod/cache/download-v2\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(root, ".github/workflows/ci-golangci.yml")
			original, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = os.WriteFile(path, original, 0o644) }()
			changed := strings.Replace(string(original), exact, drifted, 1)
			if changed == string(original) {
				t.Fatal("mutation changed nothing; ci-golangci.yml no longer restores the module cache this way")
			}
			if err := os.WriteFile(path, []byte(changed), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			// The whole-tree spelling is refused by its own earlier check, the rest by the reader check.
			want := "incompatible Go cache reader in ci-golangci.yml"
			if strings.HasPrefix(name, "extracted tree") {
				want = "archives the whole module tree"
			}
			if err == nil || !strings.Contains(out, want) {
				t.Fatalf("accepted a drifted module cache path: %v\n%s", err, out)
			}
		})
	}
}

// The watchdog scans and replays every caller of ci.yml except a race_only one, which ci.yml keeps
// off Blacksmith. Naming the race_only caller again, dropping ci.yml's race_only guard, or losing a
// caller that can route to Blacksmith is refused.
func TestReusePolicyWatchdogSkipsOnlyRaceOnlyCallers(t *testing.T) {
	t.Parallel()
	base, _ := reusePolicyFixture(t)
	watchdogList := `".github/workflows/ci-merge-group.yml")`
	for name, mutation := range map[string]struct{ file, old, new, refusal string }{
		"race_only caller scanned again": {".github/workflows/ci-blacksmith-watchdog.yml", watchdogList, `".github/workflows/ci-merge-group.yml", ".github/workflows/ci-dev-race.yml")`, "must not scan or replay ci-dev-race.yml"},
		"race_only guard dropped":        {".github/workflows/ci.yml", `"$RACE_ONLY" != true && `, "", "ci.yml must keep race_only runs off Blacksmith"},
		"Blacksmith caller not scanned":  {".github/workflows/ci-blacksmith-watchdog.yml", `, ".github/workflows/ci-merge-group.yml")`, ")", "must scan and replay ci-merge-group.yml"},
	} {
		t.Run(name, func(t *testing.T) {
			root, run := reusePolicyCopy(t, base)
			path := filepath.Join(root, mutation.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(raw), mutation.old) {
				t.Fatalf("%s no longer contains %q", mutation.file, mutation.old)
			}
			if err := os.WriteFile(path, []byte(strings.ReplaceAll(string(raw), mutation.old, mutation.new)), 0o644); err != nil {
				t.Fatal(err)
			}
			if out, err := run(); err == nil || !strings.Contains(out, mutation.refusal) {
				t.Fatalf("want refusal %q for %s, got err=%v:\n%s", mutation.refusal, name, err, out)
			}
		})
	}
}

// The watchdog's scan and replay filters are read from its parsed rescue step, as quoted-string lists that
// must each equal the ordinary callers of ci.yml: no comment, decoy, wrapped layout or stale entry can stand
// in for a missing one, and a name with a parenthesis is read whole.
func TestReusePolicyReadsWatchdogFiltersFromTheRescueStep(t *testing.T) {
	t.Parallel()
	base, _ := reusePolicyFixture(t)
	const merge = `".github/workflows/ci-merge-group.yml"`
	const scanList = `IN(".github/workflows/ci-dev.yml", ".github/workflows/ci-main.yml", ".github/workflows/ci-merge-group.yml")`
	dropFromReplay := func(w string) string {
		last := strings.LastIndex(w, ", "+merge)
		return w[:last] + w[last+len(", "+merge):]
	}
	for name, tc := range map[string]struct {
		mutate        func(string) string
		file, content string
		appendTo      bool
		refusal       string
	}{
		"comment quoting a dropped path": {
			mutate:  func(w string) string { return "# The replay filter also covers " + merge + ".\n" + dropFromReplay(w) },
			refusal: "must scan and replay ci-merge-group.yml (it calls ci.yml): missing from the replay filter",
		},
		"third filter in another step": {
			mutate: func(w string) string {
				return w + "      - run: |\n          jq 'select(.path | split(\"@\")[0] | " + scanList + ")'\n"
			},
			refusal: "has a split(\"@\") filter; only",
		},
		"wrapped replay filter and a decoy in the same step": {
			mutate: func(w string) string {
				w = strings.Replace(w, `, ".github/workflows/ci-main.yml"`, "", 2)
				w = strings.Replace(w, `".github/workflows/ci-dev.yml", ".github/workflows/ci-merge-group.yml"`, `".github/workflows/ci-dev.yml", ".github/workflows/ci-main.yml", ".github/workflows/ci-merge-group.yml"`, 1)
				last := strings.LastIndex(w, `split("@")[0] | IN(`)
				w = w[:last] + "split(\"@\")[0] |\n                IN(" + w[last+len(`split("@")[0] | IN(`):]
				return strings.Replace(w, "          for status in pending queued in_progress; do\n", "          : 'select(.path | split(\"@\")[0] | "+scanList+")'\n          for status in pending queued in_progress; do\n", 1)
			},
			refusal: "needs exactly two split(\"@\")[0] | IN(...) filters",
		},
		"decoy inside the rescue step": {
			mutate: func(w string) string {
				return strings.Replace(dropFromReplay(w), "          for status in pending queued in_progress; do\n", "          : 'split(\"@\")[0] | IN("+merge+")'\n          for status in pending queued in_progress; do\n", 1)
			},
			refusal: "needs exactly two split(\"@\")[0] | IN(...) filters",
		},
		"stale extra entry": {
			mutate: func(w string) string {
				return strings.Replace(w, merge+")", merge+`, ".github/workflows/ci-gone.yml")`, 1)
			},
			refusal: "lists .github/workflows/ci-gone.yml, which is not an ordinary caller of ci.yml",
		},
		"commented-out filter beside a rewritten replay filter": {
			mutate: func(w string) string {
				last := strings.LastIndex(w, `split("@")[0] | `+scanList)
				w = w[:last] + `sub("@.*"; "") | IN(".github/workflows/ci-dev.yml", ".github/workflows/ci-main.yml")` + w[last+len(`split("@")[0] | `+scanList):]
				return strings.Replace(w, "            state=$(gh api", "            # was: select(.path | split(\"@\")[0] | "+scanList+")\n            state=$(gh api", 1)
			},
			refusal: "needs exactly two split(\"@\")[0] | IN(...) filters",
		},
		"mixed caller listed in the watchdog": {
			mutate:   func(w string) string { return w + "\n" },
			file:     ".github/workflows/ci-main.yml",
			appendTo: true,
			content:  "  race-run:\n    uses: ./.github/workflows/ci.yml\n    with:\n      race_only: true\n",
			refusal:  "ci-main.yml mixes race_only and ordinary ci.yml jobs",
		},
		"caller named with a parenthesis": {
			mutate: func(w string) string {
				return strings.ReplaceAll(w, merge+")", merge+`, ".github/workflows/ci(dev).yml")`)
			},
			file:    ".github/workflows/ci(dev).yml",
			content: "name: paren\non: workflow_dispatch\njobs:\n  plain:\n    uses: ./.github/workflows/ci.yml\n",
		},
	} {
		t.Run(name, func(t *testing.T) {
			root, run := reusePolicyCopy(t, base)
			path := filepath.Join(root, ".github/workflows/ci-blacksmith-watchdog.yml")
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(raw), scanList) != 2 {
				t.Fatalf("watchdog no longer has its two filters as %s", scanList)
			}
			mutated := tc.mutate(string(raw))
			if mutated == string(raw) {
				t.Fatalf("mutation left the watchdog unchanged")
			}
			if err := os.WriteFile(path, []byte(mutated), 0o644); err != nil {
				t.Fatal(err)
			}
			if tc.file != "" {
				content := tc.content
				if tc.appendTo {
					existing, err := os.ReadFile(filepath.Join(root, tc.file))
					if err != nil {
						t.Fatal(err)
					}
					content = string(existing) + content
				}
				if err := os.WriteFile(filepath.Join(root, tc.file), []byte(content), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			out, err := run()
			switch {
			case tc.refusal == "" && err != nil:
				t.Fatalf("refused %s: %v\n%s", name, err, out)
			case tc.refusal != "" && (err == nil || !strings.Contains(out, tc.refusal)):
				t.Fatalf("want refusal %q for %s, got err=%v:\n%s", tc.refusal, name, err, out)
			}
		})
	}
}

// race_only is classified per ci.yml-calling job from the parsed YAML, with every scalar kept a string as
// GitHub reads it, so no spelling hides a call. A file that mixes the two modes is refused because the
// watchdog cannot exclude half a file. Only a literal `race_only: true` in the job's own `with:` exempts it.
func TestReusePolicyClassifiesRaceOnlyPerJob(t *testing.T) {
	t.Parallel()
	base, _ := reusePolicyFixture(t)
	const caller = ".github/workflows/ci-dev-race.yml"
	const mixed = "ci-dev-race.yml mixes race_only and ordinary ci.yml jobs"
	plain := func(job string) string { return "\n" + job + "\n\n  report:\n" }
	for name, tc := range map[string]struct {
		file, old, new, refusal string
	}{
		"extra spacing and a trailing comment":       {caller, "      race_only: true\n", "      race_only:  true # plan race alone\n", ""},
		"comment that mentions a ci.yml call":        {caller, "\n  report:\n", "\n  # uses: ./.github/workflows/ci.yml\n  report:\n", ""},
		"ordinary ci.yml job beside race_only":       {caller, "\n  report:\n", plain("  plain-run:\n    uses: ./.github/workflows/ci.yml"), mixed},
		"commented ordinary call beside race_only":   {caller, "\n  report:\n", plain("  plain-run:\n    uses: ./.github/workflows/ci.yml # ordinary"), mixed},
		"quoted uses key beside race_only":           {caller, "\n  report:\n", plain("  plain-run:\n    \"uses\": ./.github/workflows/ci.yml"), mixed},
		"quoted job ID after race_only":              {caller, "\n  report:\n", plain("  \"plain-run\":\n    uses: ./.github/workflows/ci.yml"), mixed},
		"uses value on the next line":                {caller, "\n  report:\n", plain("  plain-run:\n    uses:\n      ./.github/workflows/ci.yml"), mixed},
		"race_only on a job that is not ci.yml":      {caller, "      race_only: true\n", "\n  other:\n    runs-on: ubuntu-latest\n    with:\n      race_only: true\n", "must scan and replay ci-dev-race.yml"},
		"race_only from a matrix expression":         {caller, "      race_only: true\n", "      race_only: ${{ matrix.race_only }}\n    strategy:\n      matrix:\n        include:\n          - leg: race\n            race_only: true\n          - leg: plain\n            race_only: false\n", "must scan and replay ci-dev-race.yml"},
		"ci.yml called by another spelling":          {caller, "\n  report:\n", plain("  plain-run:\n    uses: Hikyo-Org/Hikyo/.github/workflows/ci.yml@main"), "call ci.yml as ./.github/workflows/ci.yml"},
		"four-space indentation":                     {".github/workflows/ci-extra.yml", "", "name: extra\non: workflow_dispatch\njobs:\n    race:\n        uses: ./.github/workflows/ci.yml\n        with:\n            race_only: true\n    plain:\n        uses: ./.github/workflows/ci.yml\n", "ci-extra.yml mixes race_only and ordinary ci.yml jobs"},
		"YAML 1.1 boolean job IDs":                   {".github/workflows/ci-extra.yml", "", "name: extra\non: workflow_dispatch\njobs:\n  on:\n    uses: ./.github/workflows/ci.yml\n  yes:\n    uses: ./.github/workflows/ci.yml\n    with:\n      race_only: true\n", "ci-extra.yml mixes race_only and ordinary ci.yml jobs"},
		"set tag on the jobs mapping":                {".github/workflows/ci-extra.yml", "", "name: extra\non: workflow_dispatch\njobs: !!set\n  plain:\n    uses: ./.github/workflows/ci.yml\n", "must scan and replay ci-extra.yml"},
		"race_only caller named with a space":        {".github/workflows/ci extra.yml", "", "name: extra\non: workflow_dispatch\njobs:\n  race:\n    uses: ./.github/workflows/ci.yml\n    with:\n      race_only: true\n", ""},
		"ordinary caller named with a leading space": {".github/workflows/ ci-dev.yml", "", "name: extra\non: workflow_dispatch\njobs:\n  plain:\n    uses: ./.github/workflows/ci.yml\n", "must scan and replay  ci-dev.yml"},
		"caller with a .yaml extension":              {".github/workflows/ci-extra.yaml", "", "name: extra\non: workflow_dispatch\njobs:\n  plain:\n    uses: ./.github/workflows/ci.yml\n", "must scan and replay ci-extra.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			root, run := reusePolicyCopy(t, base)
			path := filepath.Join(root, tc.file)
			content := tc.new
			if tc.old != "" {
				raw, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if strings.Count(string(raw), tc.old) != 1 {
					t.Fatalf("%s does not contain %q exactly once", tc.file, tc.old)
				}
				content = strings.Replace(string(raw), tc.old, tc.new, 1)
			}
			if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
			out, err := run()
			switch {
			case tc.refusal == "" && err != nil:
				t.Fatalf("refused %s: %v\n%s", name, err, out)
			case tc.refusal != "" && (err == nil || !strings.Contains(out, tc.refusal)):
				t.Fatalf("want refusal %q for %s, got err=%v:\n%s", tc.refusal, name, err, out)
			}
		})
	}
}
