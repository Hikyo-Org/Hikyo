package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestDevIntegrationKeepsOneActiveAndNewestPending(t *testing.T) {
	workflow, _ := decodeWorkflow[struct {
		On map[string]struct {
			Branches []string `yaml:"branches"`
		} `yaml:"on"`
		Permissions map[string]string `yaml:"permissions"`
		Concurrency struct {
			Group  string `yaml:"group"`
			Cancel bool   `yaml:"cancel-in-progress"`
			Queue  string `yaml:"queue"`
		} `yaml:"concurrency"`
		Jobs map[string]struct {
			Uses        string            `yaml:"uses"`
			If          string            `yaml:"if"`
			With        map[string]string `yaml:"with"`
			Permissions map[string]string `yaml:"permissions"`
		} `yaml:"jobs"`
	}](t, "ci-dev.yml")
	if len(workflow.On) != 1 || !reflect.DeepEqual(workflow.On["push"].Branches, []string{"dev"}) {
		t.Fatal("only a merged dev push may request development integration")
	}
	if workflow.Concurrency.Group != "ci-dev-${{ github.repository_id }}" || workflow.Concurrency.Cancel || workflow.Concurrency.Queue != "single" {
		t.Fatal("dev must finish its active immutable proof and retain only the newest pending run")
	}
	if !reflect.DeepEqual(workflow.Permissions, map[string]string{"actions": "read", "contents": "read"}) {
		t.Fatal("dev execution must not acquire privileged publication permissions")
	}
	validation := workflow.Jobs["validation"]
	if len(workflow.Jobs) != 1 || validation.Uses != "./.github/workflows/ci.yml" || validation.If != "vars.CI_QUEUE_FIRST != 'true' && github.ref == 'refs/heads/dev' && !github.event.deleted" ||
		!reflect.DeepEqual(validation.With, map[string]string{"revision": "${{ github.sha }}", "development": "true"}) ||
		!reflect.DeepEqual(validation.Permissions, map[string]string{"actions": "read", "contents": "read", "pull-requests": "read"}) {
		t.Fatal("dev must call the complete read-only graph with its exact push SHA")
	}
}

func TestDevSourceAuthorityRefusesOtherEventsAndRevisions(t *testing.T) {
	for _, filename := range []string{"ci.yml", "floor-bench.yml"} {
		workflow, _ := decodeWorkflow[mainValidationWorkflow](t, filename)
		job := "changes"
		if filename == "floor-bench.yml" {
			job = "measure"
		}
		guard := workflow.Jobs[job].Steps[0].Run
		for _, mutation := range []string{"valid", "wrong-source", "wrong-ref", "unadmitted-dev", "wrong-event", "wrong-default", "deleted"} {
			t.Run(filename+"/"+mutation, func(t *testing.T) {
				sha := strings.Repeat("a", 40)
				env := map[string]string{
					"GITHUB_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY": "Hikyo-Org/Hikyo", "EVENT_REPOSITORY_ID": "10",
					"GITHUB_EVENT_NAME": "push", "GITHUB_REF": "refs/heads/dev", "GITHUB_SHA": sha,
					"SOURCE_REVISION": sha, "DEVELOPMENT": "true", "DEFAULT_BRANCH": "main", "TAG_DELETED": "false",
				}
				switch mutation {
				case "wrong-source":
					env["SOURCE_REVISION"] = strings.Repeat("b", 40)
				case "wrong-ref":
					env["GITHUB_REF"] = "refs/heads/feature"
				case "unadmitted-dev":
					env["DEVELOPMENT"] = "false"
				case "wrong-event":
					env["GITHUB_EVENT_NAME"] = "repository_dispatch"
				case "wrong-default":
					env["DEFAULT_BRANCH"] = "dev"
				case "deleted":
					env["TAG_DELETED"] = "true"
				}
				cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", guard)
				cmd.Env = os.Environ()
				for key, value := range env {
					cmd.Env = append(cmd.Env, key+"="+value)
				}
				output, err := cmd.CombinedOutput()
				want := mutation == "valid"
				if (err == nil) != want {
					t.Fatalf("development authority allowed=%v, want=%v: %v %s", err == nil, want, err, output)
				}
			})
		}
	}
}

// A full dev run waits before it starts any other job while main's merge queue is testing an
// entry. The wait may only delay it: whatever the remote answers, the run goes on.
func TestDevRunLetsMainQueueGoFirst(t *testing.T) {
	workflow, _ := readWorkflowFile(t, "ci.yml")
	jobs := workflow["jobs"].(yamlMap)
	changes := jobs["changes"].(yamlMap)
	var names []string
	var wait yamlMap
	for _, value := range changes["steps"].([]any) {
		step := value.(yamlMap)
		name, _ := step["name"].(string)
		names = append(names, name)
		if name == "Let main's merge queue go first" {
			wait = step
		}
	}
	script, _ := wait["run"].(string)
	if classify := slices.Index(names, "Classify changed paths"); classify < 0 || script == "" || slices.Index(names, "Let main's merge queue go first") < classify {
		t.Fatalf("the wait must follow the plan it reads: %q", names)
	}
	// Merge groups, ci-main and releases pass development: false. A docs-only plan has
	// neither domain, and a rerun is how an operator skips the wait.
	if wait["if"] != "inputs.development && github.run_attempt == 1 && (fromJSON(steps.classify.outputs.plan).test || fromJSON(steps.classify.outputs.plan).race)" {
		t.Fatalf("the wait applies to other runs than full dev runs: %v", wait["if"])
	}
	// The script bounds itself. A shorter GitHub timeout would turn a wait into a red dev run.
	if wait["timeout-minutes"] != nil || changes["timeout-minutes"] != nil {
		t.Fatal("a GitHub timeout must not end the wait")
	}
	for name, value := range jobs {
		if name != "changes" && !slices.Contains(yamlNeedsOf(value.(yamlMap)), "changes") {
			t.Errorf("%s does not need changes, so it would start during the wait", name)
		}
	}

	// Each answer is one poll: b(usy), i(dle) or u(nreadable). The last one repeats. The clock
	// moves only in the sleep and git stubs.
	for name, tc := range map[string]struct {
		answers, seconds string
		polls            int
		want             string
	}{
		"idle":                           {"i", "1", 1, "idle; waited 1 seconds"},
		"busy, then idle":                {"bbbbi", "1", 5, "idle; waited 125 seconds"},
		"always busy":                    {"b", "0", 91, "::warning::Main's merge queue is still busy after 2700 seconds"},
		"always busy with slow reads":    {"b", "30", 46, "::warning::Main's merge queue is still busy after 2730 seconds"},
		"always unreadable":              {"u", "1", 3, "::warning::Could not read main's merge queue; starting after 63 seconds"},
		"unreadable twice, then busy":    {"uubi", "1", 4, "idle; waited 94 seconds"},
		"unreadable while it is busy":    {"bbuuu", "1", 5, "::warning::Could not read main's merge queue"},
		"unreadable reads do not add up": {"ubububi", "1", 7, "idle; waited 187 seconds"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			for file, content := range map[string]string{
				"clock": "1000", "polls": "",
				"date":    "#!/bin/sh\n[ \"$*\" = +%s ] && cat \"$STUB/clock\"\n",
				"sleep":   "#!/bin/sh\necho $(($(cat \"$STUB/clock\") + $1)) >\"$STUB/clock\"\n",
				"timeout": "#!/bin/sh\n[ \"$1\" = 30 ] || exit 9\nshift\nBOUNDED=yes exec \"$@\"\n",
				"git": `#!/bin/sh
[ "$BOUNDED" = yes ] || { echo 'unbounded read' >>"$STUB/polls"; exit 1; }
echo "$*" >>"$STUB/polls"
echo $(($(cat "$STUB/clock") + READ_SECONDS)) >"$STUB/clock"
n=$(wc -l <"$STUB/polls")
[ "$n" -le "${#ANSWERS}" ] || n=${#ANSWERS}
case $(printf %s "$ANSWERS" | cut -c "$((n))") in
b) printf 'aaaa\trefs/heads/gh-readonly-queue/main/pr-1-aaaa\n' ;;
i) ;;
*) exit 128 ;;
esac
`,
			} {
				if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", script)
			cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "STUB="+dir,
				"ANSWERS="+tc.answers, "READ_SECONDS="+tc.seconds, "GITHUB_SERVER_URL=https://github.com", "GITHUB_REPOSITORY=o/r")
			output, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the wait failed the run: %v\n%s", err, output)
			}
			if !strings.Contains(string(output), tc.want) {
				t.Fatalf("output %q, want %q", output, tc.want)
			}
			polls, err := os.ReadFile(filepath.Join(dir, "polls"))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Repeat("ls-remote https://github.com/o/r.git refs/heads/gh-readonly-queue/main/*\n", tc.polls); string(polls) != want {
				t.Fatalf("%d polls, want %d:\n%s", strings.Count(string(polls), "\n"), tc.polls, polls)
			}
		})
	}
}

// Checkout by SHA leaves no refs/heads/dev, so the guard has to run against real
// Git: a static or stubbed check passed while every dev run died on this line.
func TestDevPushGuardRunsAgainstDetachedCheckout(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci.yml")
	guard := ""
	const start, end = `if [ "$EVENT_NAME" = push ]; then`, `plan=$(./scripts/ci/classify-changed-paths.sh --all)`
	for _, step := range workflow.Jobs["changes"].Steps {
		if i := strings.Index(step.Run, start); i >= 0 {
			guard = step.Run[i:]
			guard = guard[:strings.Index(guard, end)] + "fi\n"
		}
	}
	if guard == "" {
		t.Fatal("dev push guard moved")
	}
	dir := t.TempDir()
	git := func(cwd string, args ...string) string {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = cwd
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	origin, clone := filepath.Join(dir, "origin"), filepath.Join(dir, "clone")
	git(dir, "init", "-q", "-b", "dev", origin)
	git(origin, "commit", "-q", "--allow-empty", "-m", "first")
	first := git(origin, "rev-parse", "HEAD")
	git(origin, "commit", "-q", "--allow-empty", "-m", "second")
	tip := git(origin, "rev-parse", "HEAD")
	git(origin, "switch", "-q", "--orphan", "other")
	git(origin, "commit", "-q", "--allow-empty", "-m", "unrelated")
	unrelated := git(origin, "rev-parse", "HEAD")
	git(origin, "switch", "-q", "dev")
	git(dir, "clone", "-q", origin, clone)
	git(clone, "checkout", "-q", "--detach", tip)
	git(clone, "branch", "-q", "-D", "dev")
	for name, tc := range map[string]struct {
		revision string
		want     bool
	}{"current tip": {tip, true}, "rerun after dev moved": {first, true}, "not on dev": {unrelated, false}} {
		t.Run(name, func(t *testing.T) {
			cmd := exec.Command("bash", "-e", "-o", "pipefail", "-c", guard)
			cmd.Dir = clone
			cmd.Env = append(os.Environ(), "EVENT_NAME=push", "DEVELOPMENT=true", "GITHUB_REF=refs/heads/dev", "SOURCE_REVISION="+tc.revision)
			if out, err := cmd.CombinedOutput(); (err == nil) != tc.want {
				t.Fatalf("guard for %s: %v\n%s", tc.revision, err, out)
			}
		})
	}
}

// Skipping feedback is safe only on canonical heads a full graph has covered. A
// fork naming its branch release/ or main must not reach this path.
func TestFeedbackSkipsOnlyCanonicalPromotions(t *testing.T) {
	workflow, _ := decodeWorkflow[mainValidationWorkflow](t, "ci-feedback.yml")
	const want = "${{ github.event.pull_request.head.repo.full_name == github.repository && ((github.event.pull_request.base.ref == 'main' && startsWith(github.event.pull_request.head.ref, 'release/')) || (github.event.pull_request.base.ref == 'dev' && github.event.pull_request.head.ref == 'main')) }}"
	for _, step := range workflow.Jobs["feedback"].Steps {
		if step.Name == "Select fast feedback domains" {
			if step.Env["PROMOTION"] != want || !strings.Contains(step.Run, `if [ "$PROMOTION" = true ]; then base=$FAST_FEEDBACK_HEAD; fi`) {
				t.Fatalf("feedback skip condition changed: %q", step.Env["PROMOTION"])
			}
			return
		}
	}
	t.Fatal("feedback plan step moved")
}
