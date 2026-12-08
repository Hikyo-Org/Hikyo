package ci_test

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Contract: every input of a supply-chain-checks fixture must reach the
// fixtures on both paths that run them, and each is guarded on its own:
//   - PR CI (ci-feedback.yml, select-supply-chain-fixtures.sh) runs them when a
//     diff touches an entry of scripts/ci/supply-chain-fixture-inputs.txt.
//     TestSupplyChainInputListCoversEveryInput requires an entry for each input.
//   - The merge queue and ci-dev run them when the changed-path classifier
//     selects the job. TestSupplyChainFixtureInputsSelectTheJob requires that for
//     each input, so a path a fixture reads but the classifier narrows away (as
//     `*.go`, `docs/*` and the kind-script cases did) cannot skip the job there.
//
// Inputs are derived from the job itself, not listed: the repository paths each
// `run:` step names (scripts, directories, requirements), then, through every
// shell, Python or hook file reached that way, every tracked file it names,
// resolved from the repository root or from its own directory
// (`$(dirname "$0")/..`). Only code files (.sh, .py, .bash, hooks) are read for
// further names, so a data file is an input but not a source of more. The one
// exclusion is supplyChainSampleSources: the classifier fixture's sample paths.

const (
	supplyChainJob          = "supply-chain-checks"
	supplyChainValidateStep = "Validate the immutable caller revision"
	// A step that names no repository path cannot be proven covered, so a new
	// one must be recognized here or made to name its inputs.
	supplyChainInline = "Chart renders and carries release substitution anchors"
)

// Go packages run by the job compile most of the module; no path list can
// close that. A package must select the job or the test domain (`test` runs
// every package), which the contract asserts instead of the job alone.
var supplyChainGoPackages = map[string]bool{
	"internal/app": true, "internal/releasetrust": true,
	"scripts/ci": true, "scripts/ci/pr-gate": true, "scripts/ci/queue-report": true,
	"scripts/ci/checksuites": true, "scripts/release": true,
}

// These scripts name repository paths as data: classifier patterns, planner
// samples and lane fixtures, not files they read. Only the code they reach is
// an input; their data paths are excluded on purpose, so a new script that
// merely mentions a path does not widen the trigger.
var supplyChainSampleSources = map[string]bool{
	"scripts/ci/classify-changed-paths.sh":      true,
	"scripts/ci/classify-changed-paths_test.sh": true,
	"scripts/ci/plan-merge-group.sh":            true,
	"scripts/ci/feedback-plan.sh":               true,
	"scripts/ci/fast-feedback.sh":               true,
	"scripts/ci/fast-feedback_test.sh":          true,
	"scripts/ci/fast-feedback-plan_test.sh":     true,
	"scripts/ci/fast-feedback-lanes_test.sh":    true,
	"scripts/ci/fast-feedback-deadline_test.sh": true,
	"scripts/ci/golangci-lint-new_test.sh":      true,
	// Comments and fixture payloads, not reads of the repository's own files.
	"scripts/ci/check-doc-status_test.sh":        true,
	"scripts/ci/discover-dev-prs.sh":             true,
	"scripts/ci/security-compose-rehearsal.sh":   true,
	"scripts/ci/security-pi-rehearsal.sh":        true,
	"scripts/release/prepare-image-root_test.sh": true,
	// Documentation hints, allowed-path lists and ledger payloads naming docs pages.
	"scripts/ci/check-docs-impact.sh":         true,
	"scripts/ci/check-docs-impact_test.sh":    true,
	"scripts/release/stable-ceremony.sh":      true,
	"scripts/release/stable-ceremony_test.sh": true,
}

// The root documents and LICENSE are read by check-oss-policy.sh, which the
// docs job also runs on every docs plan (ci.yml, verify-docs.sh). Selecting
// supply-chain-checks for them would end the docs-only merge-group fast path
// for no extra coverage, so the classifier guard accepts the docs plan for them.
// They still have list entries: a PR that edits one runs the fixtures.
var supplyChainCoveredByDocsJob = map[string]bool{
	"README.md": true, "CONTRIBUTING.md": true, "GOVERNANCE.md": true, "SECURITY.md": true,
	"SUPPORT.md": true, "TRADEMARK.md": true, "LICENSE": true,
}

// supplyChainGoDomain reports whether an input is Go code the feedback lanes
// already test: a listed package, or a single .go file. These select the job or
// the test domain in the classifier and have no entry in the input list.
func supplyChainGoDomain(p string) bool {
	return supplyChainGoPackages[p] || path.Ext(p) == ".go"
}

var supplyChainToken = regexp.MustCompile(`[A-Za-z0-9_.@/+-]+`)

// fetch-pinned-tool.sh reads pinned-tools/<name>.pin by a name built at run
// time, so no token names the pin; each call's <name> is the pin it needs.
// Any occurrence of the script outside a shell comment or a single-quoted string is a call, whatever
// precedes it (if, then, do, !, timeout, sudo, retry, {, bash -x, env A=1, "$dir"/, $(...)), and must name a literal
// tool with a pin file: a quoted or variable name, or a name without a pin, would otherwise drop the pin silently.
var (
	// A backslash-continued call is one call; the join happens before the scan.
	supplyChainContinuation = regexp.MustCompile(`\\\n[ \t]*`)
	supplyChainPinArgs      = regexp.MustCompile(`^"?[ \t]+(?:--prefetch[ \t]+)?([a-z0-9][a-z0-9._-]*)(?:[ \t]|$)`)
	supplyChainPinDir       = "scripts/ci/pinned-tools/"
)

const supplyChainPinScript = "fetch-pinned-tool.sh"

// supplyChainPinCalls returns the text after each call of the script. Quote state resets per line
// (shortcut: a quote spanning lines is not tracked; a heredoc apostrophe can only make the scan stricter).
func supplyChainPinCalls(text string) []string {
	var rest []string
	for _, line := range strings.Split(supplyChainContinuation.ReplaceAllString(text, " "), "\n") {
		single, double := false, false
		for i := 0; i < len(line); i++ {
			switch c := line[i]; {
			case c == '\\' && !single:
				i++
			case c == '\'' && !double:
				single = !single
			case c == '"' && !single:
				double = !double
			case c == '#' && !single && !double && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
				i = len(line)
			case !single && strings.HasPrefix(line[i:], supplyChainPinScript):
				rest = append(rest, line[i+len(supplyChainPinScript):])
			}
		}
	}
	return rest
}

func supplyChainPins(r supplyChainRepo, text string) ([]string, error) {
	var pins []string
	for _, after := range supplyChainPinCalls(text) {
		args := supplyChainPinArgs.FindStringSubmatch(after)
		if args == nil {
			return nil, fmt.Errorf("fetch-pinned-tool.sh call %q does not name a literal tool; write the name unquoted so its pin is derived", strings.TrimSpace(supplyChainPinScript+after))
		}
		pin := supplyChainPinDir + args[1] + ".pin"
		if !r.has(pin) {
			return nil, fmt.Errorf("fetch-pinned-tool.sh call %q names %q, which has no pin file %s", strings.TrimSpace(supplyChainPinScript+after), args[1], pin)
		}
		pins = append(pins, pin)
	}
	return pins, nil
}

func (r supplyChainRepo) has(p string) bool { _, ok := r.files[p]; return ok }

type supplyChainRepo struct {
	files map[string]string // tracked path -> content ("" for non-code)
	dirs  map[string]bool
}

func newSupplyChainRepo(files map[string]string) supplyChainRepo {
	r := supplyChainRepo{files: files, dirs: map[string]bool{}}
	for f := range files {
		for d := path.Dir(f); d != "."; d = path.Dir(d) {
			r.dirs[d] = true
		}
	}
	return r
}

func (r supplyChainRepo) isDir(p string) bool { return r.dirs[p] }

func isCode(p string) bool {
	switch path.Ext(p) {
	case ".sh", ".py", ".bash":
		return true
	}
	return strings.HasPrefix(p, ".githooks/")
}

// resolve maps a token to a tracked path, from the repository root or from the
// directory of the file that names it.
func (r supplyChainRepo) resolve(token, from string) (string, bool) {
	token = strings.TrimRight(token, ".,:;")
	var candidates []string
	if from != "" {
		candidates = append(candidates, path.Join(path.Dir(from), token))
	}
	root := token
	for strings.HasPrefix(root, "./") || strings.HasPrefix(root, "../") {
		root = strings.TrimPrefix(strings.TrimPrefix(root, "./"), "../")
	}
	candidates = append(candidates, root)
	for _, c := range candidates {
		if _, ok := r.files[c]; ok {
			return c, true
		}
		if r.isDir(c) {
			return c, true
		}
	}
	return "", false
}

// supplyChainStepInput keeps a path a `run:` step names. A bare word that
// resolves to a root directory (`chart`, `docs`, `release` in prose or flags) is
// excluded on purpose; a tracked root file (`fixture-policy.json`) is an input.
func supplyChainStepInput(r supplyChainRepo, p string) bool {
	if strings.Contains(p, "/") {
		return true
	}
	_, isFile := r.files[p]
	return isFile
}

// supplyChainInputs returns every derived input path and the step that led to it.
func supplyChainInputs(r supplyChainRepo, runs map[string]string) (map[string]string, error) {
	inputs := map[string]string{}
	var queue []string
	add := func(p, origin string) {
		if _, ok := inputs[p]; !ok {
			inputs[p] = origin
			queue = append(queue, p)
		}
	}
	for name, run := range runs {
		found := false
		for _, token := range supplyChainToken.FindAllString(run, -1) {
			if p, ok := r.resolve(token, ""); ok && supplyChainStepInput(r, p) {
				add(p, name)
				found = true
			}
		}
		pins, err := supplyChainPins(r, run)
		if err != nil {
			return nil, fmt.Errorf("step %q: %w", name, err)
		}
		for _, pin := range pins {
			add(pin, name)
			found = true
		}
		if !found && name != supplyChainInline {
			return nil, fmt.Errorf("step %q names no repository path; name its inputs or extend the contract", name)
		}
	}
	for len(queue) > 0 {
		p := queue[0]
		queue = queue[1:]
		var codes []string
		if _, ok := r.files[p]; ok {
			codes = []string{p}
		} else {
			for f := range r.files {
				if strings.HasPrefix(f, p+"/") {
					codes = append(codes, f)
				}
			}
		}
		for _, code := range codes {
			if !isCode(code) {
				continue
			}
			pins, err := supplyChainPins(r, r.files[code])
			if err != nil {
				return nil, fmt.Errorf("%s: %w", code, err)
			}
			for _, pin := range pins {
				add(pin, code)
			}
			for _, token := range supplyChainToken.FindAllString(r.files[code], -1) {
				q, ok := r.resolve(token, code)
				if !ok || r.isDir(q) || (!isCode(q) && supplyChainSampleSources[code]) {
					continue
				}
				add(q, code)
			}
		}
	}
	return inputs, nil
}

func supplyChainRuns(t *testing.T, ci []byte) map[string]string {
	t.Helper()
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				Name string `yaml:"name"`
				Run  string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(ci, &workflow); err != nil {
		t.Fatal(err)
	}
	runs := map[string]string{}
	for _, s := range workflow.Jobs[supplyChainJob].Steps {
		if s.Run != "" && s.Name != supplyChainValidateStep {
			runs[s.Name] = s.Run
		}
	}
	if len(runs) < 30 {
		t.Fatalf("%s lost its fixture steps: %d", supplyChainJob, len(runs))
	}
	return runs
}

func supplyChainRepository(t *testing.T, root string) supplyChainRepo {
	t.Helper()
	list, err := exec.CommandContext(context.Background(), "git", "-C", root, "ls-files", "-z").Output()
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range strings.Split(strings.TrimRight(string(list), "\x00"), "\x00") {
		if f == "" {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, f)); err != nil {
			continue // tracked but deleted in this worktree
		}
		if isCode(f) {
			data, err := os.ReadFile(filepath.Join(root, f))
			if err != nil {
				t.Fatal(err)
			}
			files[f] = string(data)
		} else {
			files[f] = ""
		}
	}
	return newSupplyChainRepo(files)
}

// supplyChainUncovered classifies each input with the given classifier and
// returns those that do not select the job (or, for Go packages, the test
// domain).
func supplyChainUncovered(t *testing.T, classifier, registry string, r supplyChainRepo, inputs map[string]string) []string {
	t.Helper()
	var bad []string
	for p, origin := range inputs {
		probe, want := p, []string{supplyChainJob}
		if r.isDir(p) {
			probe = p + "/probe"
		}
		if supplyChainGoPackages[p] {
			probe = p + "/probe.go"
		}
		if supplyChainGoDomain(p) {
			want = []string{supplyChainJob, "test"}
		}
		if supplyChainCoveredByDocsJob[p] {
			want = []string{"docs"}
		}
		cmd := exec.CommandContext(context.Background(), "sh", classifier, "--files")
		cmd.Env = append(os.Environ(), "CI_JOB_REGISTRY="+registry)
		cmd.Stdin = strings.NewReader(probe + "\n")
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("classify %s: %v", probe, err)
		}
		var plan map[string]bool
		if err := yaml.Unmarshal(out, &plan); err != nil {
			t.Fatal(err)
		}
		selected := false
		for _, job := range want {
			selected = selected || plan[job]
		}
		if !selected {
			bad = append(bad, fmt.Sprintf("%s (probe %s, from %s) does not select %s", p, probe, origin, strings.Join(want, " or ")))
		}
	}
	sort.Strings(bad)
	return bad
}

func TestSupplyChainFixtureInputsSelectTheJob(t *testing.T) {
	root := repositoryRoot(t)
	ci, err := os.ReadFile(filepath.Join(root, ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	repo := supplyChainRepository(t, root)
	runs := supplyChainRuns(t, ci)
	inputs, err := supplyChainInputs(repo, runs)
	if err != nil {
		t.Fatal(err)
	}
	for _, must := range []string{".githooks/pre-push", "scripts/git/install-hooks.sh", "scripts/ci/check-commit-signatures.sh", "scripts/release", "chart/hikyo/values.yaml", "scripts/ci/pinned-tools/cosign-linux-amd64.pin", "scripts/ci/pinned-tools/helm-linux-amd64.pin"} {
		if _, ok := inputs[must]; !ok {
			t.Errorf("derivation lost known input %s (%d inputs)", must, len(inputs))
		}
	}
	classifier := filepath.Join(root, "scripts/ci/classify-changed-paths.sh")
	registry := filepath.Join(root, "scripts/ci/ci-job-registry.json")
	for _, bad := range supplyChainUncovered(t, classifier, registry, repo, inputs) {
		t.Error(bad)
	}
}

// A fetch-pinned-tool.sh call whose pin cannot be derived must fail loudly, never drop out of the inputs.
func TestSupplyChainPinCallsMustResolveToAPinFile(t *testing.T) {
	r := newSupplyChainRepo(map[string]string{supplyChainPinDir + "helm-linux-amd64.pin": ""})
	for name, tc := range map[string]struct {
		text    string
		wantPin bool
		wantErr string
	}{
		"literal":            {text: "./scripts/ci/fetch-pinned-tool.sh helm-linux-amd64 \"$out\"", wantPin: true},
		"prefetch":           {text: "./scripts/ci/fetch-pinned-tool.sh --prefetch helm-linux-amd64", wantPin: true},
		"quoted path":        {text: "bash \"$DIR/fetch-pinned-tool.sh\" helm-linux-amd64 \"$out\"", wantPin: true},
		"continued literal":  {text: "./scripts/ci/fetch-pinned-tool.sh \\\n  helm-linux-amd64 \"$out\"", wantPin: true},
		"comment mention":    {text: "# ./scripts/ci/fetch-pinned-tool.sh is the helper\ndie 'usage: fetch-pinned-tool.sh <name>'"},
		"quoted name":        {text: "./scripts/ci/fetch-pinned-tool.sh \"helm-linux-amd64\" \"$out\"", wantErr: "literal tool"},
		"variable name":      {text: "./scripts/ci/fetch-pinned-tool.sh \"$tool\" \"$out\"", wantErr: "literal tool"},
		"expanded name":      {text: "./scripts/ci/fetch-pinned-tool.sh helm-linux-${arch} \"$out\"", wantErr: "literal tool"},
		"continued variable": {text: "./scripts/ci/fetch-pinned-tool.sh \\\n  \"$tool\" \"$out\"", wantErr: "literal tool"},
		"missing pin":        {text: "./scripts/ci/fetch-pinned-tool.sh kind-linux-amd64 \"$out\"", wantErr: "no pin file"},
	} {
		t.Run(name, func(t *testing.T) {
			pins, err := supplyChainPins(r, tc.text)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("want an error containing %q, got pins %v, err %v", tc.wantErr, pins, err)
				}
				return
			}
			if err != nil || (len(pins) == 1) != tc.wantPin {
				t.Fatalf("pins %v, err %v, want a pin: %v", pins, err, tc.wantPin)
			}
		})
	}
}

// Every occurrence outside a comment or single quotes is a call, whatever precedes it.
func TestSupplyChainPinCallsInEveryPositionAreChecked(t *testing.T) {
	r := newSupplyChainRepo(map[string]string{supplyChainPinDir + "helm-linux-amd64.pin": ""})
	const script = "./scripts/ci/fetch-pinned-tool.sh"
	for name, form := range map[string]string{
		"if":           "if " + script + " %s out; then",
		"then":         "then " + script + " %s out",
		"do":           "do " + script + " %s out",
		"if not":       "if ! " + script + " %s out; then",
		"timeout":      "timeout 60 " + script + " %s out",
		"sudo":         "sudo " + script + " %s out",
		"retry":        "retry 3 " + script + " %s out",
		"brace":        "{ " + script + " %s out; }",
		"bash -x":      "bash -x " + script + " %s out",
		"env":          "env A=1 " + script + " %s out",
		"dir var":      `"$dir"/fetch-pinned-tool.sh %s out`,
		"nested":       `A "$(` + script + ` %s o)"`,
		"nested twice": `A "$(` + script + ` helm-linux-amd64 o)" B "$(` + script + ` %s o)"`,
		"two on line":  script + " helm-linux-amd64 a; " + script + " %s b",
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := supplyChainPins(r, fmt.Sprintf(form, "nopin-y")); err == nil || !strings.Contains(err.Error(), "no pin file") {
				t.Fatalf("an unresolvable call must fail, got %v", err)
			}
			if _, err := supplyChainPins(r, fmt.Sprintf(form, `"$tool"`)); err == nil || !strings.Contains(err.Error(), "literal tool") {
				t.Fatalf("a variable name must fail, got %v", err)
			}
			pins, err := supplyChainPins(r, fmt.Sprintf(form, "helm-linux-amd64"))
			if err != nil || len(pins) == 0 || pins[len(pins)-1] != supplyChainPinDir+"helm-linux-amd64.pin" {
				t.Fatalf("a literal name must derive its pin, got %v, %v", pins, err)
			}
		})
	}
	for name, text := range map[string]string{
		"comment line":     "# " + script + " nopin-y out",
		"trailing comment": "true # " + script + " nopin-y out",
		"single quoted":    "'" + script + "' nopin-y out",
		"usage string":     "die 'usage: fetch-pinned-tool.sh <name>'",
	} {
		t.Run(name, func(t *testing.T) {
			if pins, err := supplyChainPins(r, text); err != nil || len(pins) != 0 {
				t.Fatalf("not a call: want nothing, got %v, %v", pins, err)
			}
		})
	}
}
