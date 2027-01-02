package lint

// The vet driver: the analyzers built into one go vet tool and run once per
// analysis context (lint-analysis driver ADR, decision 1).

import (
	"bytes"
	"cmp"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// vetDiagnostic is one entry of `go vet -json`, mirroring the JSON shapes of
// golang.org/x/tools/internal/analysis/driverutil; unknown fields fail the
// decode.
type vetDiagnostic struct {
	Category       string            `json:"category"`
	Posn           string            `json:"posn"`
	End            string            `json:"end"`
	Message        string            `json:"message"`
	Related        []vetRelated      `json:"related"`
	SuggestedFixes []vetSuggestedFix `json:"suggested_fixes"`
}

type vetRelated struct {
	Posn    string `json:"posn"`
	End     string `json:"end"`
	Message string `json:"message"`
}

type vetSuggestedFix struct {
	Message string        `json:"message"`
	Edits   []vetTextEdit `json:"edits"`
}

type vetTextEdit struct {
	Filename string `json:"filename"`
	Start    int    `json:"start"`
	End      int    `json:"end"`
	New      string `json:"new"`
}

// strictMembers makes an unknown member a decode error, as v1's
// DisallowUnknownFields did.
var strictMembers = json.RejectUnknownMembers(true)

// vetResult is one analyzer's output for one package: diagnostics, or the
// analyzer's own error.
type vetResult struct {
	Diagnostics []vetDiagnostic
	Err         string
}

func (r *vetResult) UnmarshalJSON(raw []byte) error {
	if bytes.HasPrefix(bytes.TrimSpace(raw), []byte("[")) {
		return json.Unmarshal(raw, &r.Diagnostics, strictMembers)
	}
	var failure struct {
		Error string `json:"error"`
	}
	if err := json.Unmarshal(raw, &failure, strictMembers); err != nil {
		return err
	}
	if failure.Error == "" {
		return errors.New("analyzer result is neither a diagnostic list nor an error")
	}
	r.Err = failure.Error
	return nil
}

// vetTree is package ID -> analyzer name -> result.
type vetTree map[string]map[string]vetResult

// vetOutcome is a decoded vet run: findings separated from summaries.
type vetOutcome struct {
	Findings []string
	// Targets is analyzer -> package paths its passes reported as analyzed.
	Targets   map[string]map[string]bool
	Summaries map[string][]Summary
	// Context is the analysis context the run used and Flags the analyzer flags
	// the run passed, so an aggregate judges what the passes saw.
	Context string
	Flags   []string
}

// goNotice reports whether line is one the go command prints beside vet's output:
// download progress on a cold module cache (#1870), or the warning for each
// symlinked directory under the pattern (such as pnpm's node_modules).
func goNotice(line []byte) bool {
	return bytes.HasPrefix(line, []byte("go: downloading ")) || bytes.HasPrefix(line, []byte("warning: ignoring symlink "))
}

// decodeVetOutput parses vet's concatenated JSON trees. go prefixes a package's
// output with a "# pkg" header line and adds its own notices; anything else that
// is not JSON is a tool failure and fails the decode. root is this
// checkout's: a result replayed from another one is reported there. The outcome is
// never nil: with an error it holds what the rest of the output reported.
func decodeVetOutput(raw []byte, root string) (*vetOutcome, error) {
	var kept []byte
	for line := range bytes.Lines(raw) {
		if bytes.HasPrefix(line, []byte("# ")) || goNotice(line) {
			continue
		}
		kept = append(kept, line...)
	}
	out := &vetOutcome{Targets: map[string]map[string]bool{}, Summaries: map[string][]Summary{}}
	var failures []error
	dec := jsontext.NewDecoder(bytes.NewReader(kept))
	for {
		value, err := dec.ReadValue()
		if errors.Is(err, io.EOF) {
			break
		}
		malformed := err != nil // input that is not JSON: there is no next value to resume at
		var tree vetTree
		if !malformed {
			err = json.Unmarshal(value, &tree, strictMembers)
		}
		if err != nil {
			off := int(dec.InputOffset())
			failures = append(failures, fmt.Errorf("decode vet output: %w\nnear offset %d:\n%s", err, off, kept[max(0, off-1500):min(len(kept), off+500)]))
			if malformed {
				break
			}
			continue
		}
		for pkg, analyzers := range tree {
			for analyzer, result := range analyzers {
				if result.Err != "" {
					failures = append(failures, fmt.Errorf("analyzer %s failed on %s: %s", analyzer, pkg, result.Err))
					continue
				}
				for _, d := range result.Diagnostics {
					if d.Category != SummaryCategory {
						finding := formatFinding(d.Posn, analyzer, d.Message)
						if checkout := checkoutRoot(pkg, d.Posn); checkout != "" && root != "" { // messages can hold paths too
							finding = strings.ReplaceAll(finding, checkout+"/", root+"/")
						}
						out.Findings = append(out.Findings, finding)
						continue
					}
					summary, err := parseSummary(d.Message)
					if err == nil {
						err = summary.validate(analyzer)
					}
					if err != nil {
						failures = append(failures, err)
						continue
					}
					out.Summaries[analyzer] = append(out.Summaries[analyzer], summary)
					if summary.Kind == summaryTarget {
						if out.Targets[analyzer] == nil {
							out.Targets[analyzer] = map[string]bool{}
						}
						out.Targets[analyzer][summary.Subject] = true
					}
				}
			}
		}
	}
	slices.Sort(out.Findings)
	return out, errors.Join(failures...)
}

// checkoutRoot is the root of the checkout that produced a diagnostic of package
// pkg, which vet may replay from another one: the position is in the package's
// directory. It is "" for a position elsewhere, such as a //line directive's.
func checkoutRoot(pkg, posn string) string {
	pkg, _, _ = strings.Cut(pkg, " [") // a test variant: "p [p.test]"
	file, _, _ := strings.Cut(filepath.ToSlash(posn), ".go:")
	for _, path := range []string{pkg, strings.TrimSuffix(pkg, "_test")} {
		if rel, ok := strings.CutPrefix(path, Module); ok {
			if root, ok := strings.CutSuffix(file[:max(0, strings.LastIndex(file, "/"))], rel); ok {
				return root
			}
		}
	}
	return ""
}

// feedbackGcflags is the feedback lanes' compiler flag. On the command line it
// overrides the contexts' own, for a build that links or that reuses the
// feedback seed's packages.
const feedbackGcflags = "-gcflags=all=-dwarf=false"

// buildVetTool builds the vet tool into the test's temp dir.
func buildVetTool(t *testing.T) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "lintvet")
	cmd := exec.CommandContext(t.Context(), "go", "build", feedbackGcflags, "-o", bin, Module+"/internal/lint/cmd/lintvet")
	cmd.Dir = moduleRoot()
	cmd.Env = Contexts[0].Env()
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build vet tool: %v\n%s", err, out)
	}
	return bin
}

// runVet runs `go vet -vettool` under one context. With -json vet exits zero
// when it reports diagnostics, so a non-zero exit is a tool or type-check
// failure, never findings.
func runVet(t *testing.T, bin string, ctx BuildContext, flags, patterns []string) *vetOutcome {
	t.Helper()
	return runVetArgs(t, bin, ctx, nil, flags, patterns)
}

// runRepoVet vets with the digests of the declared inputs as they are now.
// go vet caches a -json run's output even when it carries a refusal, so an
// input edited while a run read it would replay that digest-mismatch refusal
// after the edit is undone. If the inputs still hash to the digests passed,
// such a refusal is stale: one rerun with -a re-vets and replaces the cached
// entry. Inputs that changed during the run fail instead of retrying.
func runRepoVet(t *testing.T, bin string, ctx BuildContext, flags func() []string, patterns []string) *vetOutcome {
	t.Helper()
	passed := flags()
	out := runVet(t, bin, ctx, passed, patterns)
	if !hasDigestRefusal(out.Findings) {
		return out
	}
	if !slices.Equal(flags(), passed) {
		t.Fatalf("declared inputs changed during the vet run under %s; rerun the test", ctx.Name)
	}
	return runVetArgs(t, bin, ctx, []string{"-a"}, passed, patterns)
}

func hasDigestRefusal(findings []string) bool {
	return slices.ContainsFunc(findings, func(f string) bool { return strings.Contains(f, "inputs refused: "+ErrInputDigest.Error()) })
}

// vetResources is how wide go vet runs and the extra environment it gets. It
// changes speed and memory only, never findings. A developer machine keeps the
// small footprint. A hosted runner has 16 GB to itself: there go vet runs wider,
// and collects only near a heap size most of its short processes never reach.
// GITHUB_ACTIONS, not CI, because CI=1 is also set on developer machines.
func vetResources() (width string, env []string) {
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return "4", []string{"GOGC=off", "GOMEMLIMIT=512MiB"}
	}
	return "2", nil
}

func runVetArgs(t *testing.T, bin string, ctx BuildContext, goFlags, flags, patterns []string) *vetOutcome {
	t.Helper()
	outcome, err := vetOnce(t, bin, ctx, goFlags, flags, patterns)
	if err != nil {
		for _, finding := range outcome.Findings {
			t.Error(finding)
		}
		t.Fatal(err)
	}
	return outcome
}

// vetOnce is one go vet run. Its outcome is never nil: next to an error it holds
// the findings vet still reported.
func vetOnce(t *testing.T, bin string, ctx BuildContext, goFlags, flags, patterns []string) (*vetOutcome, error) {
	t.Helper()
	width, env := vetResources()
	args := append([]string{"vet", "-vettool=" + bin, "-json", "-p", width}, goFlags...)
	args = append(args, ctx.BuildFlags...)
	overlay, err := ctx.WriteOverlay(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if overlay != "" {
		args = append(args, "-overlay="+overlay)
	}
	flags = append(slices.Clone(flags), "-rawsql.context="+pinContext(ctx, flags))
	args = append(append(args, sharedRootFlags(flags)...), patterns...)
	cmd := exec.CommandContext(t.Context(), "go", args...)
	cmd.Dir = moduleRoot()
	// PWD makes vet name files under the same spelling of the root when a symlink leads here.
	cmd.Env = append(append(ctx.Env(), env...), rootEnv+"="+moduleRoot(), "PWD="+moduleRoot())
	command := "cd " + moduleRoot() + " && env"
	for _, kv := range cmd.Env {
		if name, _, _ := strings.Cut(kv, "="); slices.Contains([]string{"GOFLAGS", "GOOS", "CGO_ENABLED", rootEnv}, name) {
			command += " '" + kv + "'"
		}
	}
	command += " go " + strings.Join(args, " ")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	outcome, err := judgeVetRun(stdout.Bytes(), stderr.Bytes(), runErr, moduleRoot())
	outcome.Context, outcome.Flags = ctx.Name, flags
	if err != nil {
		err = fmt.Errorf("%s under %s: %w", command, ctx.Name, err)
	}
	return outcome, err
}

// judgeVetRun decodes a finished vet run. A package that does not type-check
// makes vet exit non-zero, but vet still reports the findings of every package
// that does, so those are decoded too. The error shows stderr alone: the JSON on
// stdout can be long enough to push the compile error out of the excerpt.
func judgeVetRun(stdout, stderr []byte, runErr error, root string) (*vetOutcome, error) {
	if runErr == nil {
		return decodeVetOutput(slices.Concat(stdout, stderr), root)
	}
	outcome, err := decodeVetOutput(stdout, root)
	var message strings.Builder
	for line := range bytes.Lines(stderr) {
		if !goNotice(line) {
			message.Write(line)
		}
	}
	return outcome, errors.Join(fmt.Errorf("%w\n%s", runErr, excerpt(message.String())), err)
}

// sharedRootFlags passes the repository's own root through the environment, which
// vet does not key on, so every checkout with the same sources shares one cached
// result. GitHub Actions, which builds without -trimpath, keeps the literal root.
func sharedRootFlags(flags []string) []string {
	flags = slices.Clone(flags)
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		return flags
	}
	for i, flag := range flags {
		if name, ok := strings.CutSuffix(flag, ".root="+moduleRoot()); ok {
			flags[i] = name + ".root=" + rootFromEnv
		}
	}
	return flags
}

// pinContext is the context name the tool judges the rawsql pins under. ui takes
// default's name while the pins do not tell the two apart: the name is part of
// every vet cache key, so vet then reuses default's result for each package the
// ui tag leaves unchanged.
func pinContext(ctx BuildContext, flags []string) string {
	root, native := flagValue(flags, "-rawsql.root="), cmp.Or(flagValue(flags, "-rawsql.native="), runtime.GOOS)
	if ctx.Name != "ui" || root == "" {
		return ctx.Name
	}
	ui, err := rawSQLConfig(osSource{}, root, "ui", native)
	if err != nil {
		return ctx.Name
	}
	base, err := rawSQLConfig(osSource{}, root, "default", native)
	if err != nil || !samePins(ui, base) {
		return ctx.Name
	}
	return "default"
}

// samePins is whether the protocols in force under ui and default are the same
// ones with the same helper dependencies.
func samePins(ui, base map[string]RawSQLProtocol) bool {
	return maps.EqualFunc(ui, base, func(a, b RawSQLProtocol) bool {
		return reflect.DeepEqual(a, b) && maps.Equal(rawSQLProtocolDependencies(a, "ui"), rawSQLProtocolDependencies(b, "default"))
	})
}

func excerpt(s string) string {
	const limit = 4000
	if len(s) > limit {
		return s[:limit] + "\n... truncated"
	}
	return s
}

// missingTargets renders the target-presence findings for the checks.
func missingTargets(out *vetOutcome, checks []Check) []string {
	var missing []string
	for _, c := range checks {
		missing = append(missing, targetFindings(c.Analyzer.Name, c.Targets, out.Targets[c.Analyzer.Name])...)
	}
	return missing
}

// repoVets are the whole-module outcomes repoVet has produced, by context name.
var repoVets = map[string]*vetOutcome{}

// repoVet vets the whole module under ctx once per test binary: every test that
// judges the repository reads the same run.
func repoVet(t *testing.T, bin string, ctx BuildContext) *vetOutcome {
	t.Helper()
	if repoVets[ctx.Name] == nil {
		repoVets[ctx.Name] = runRepoVet(t, bin, ctx, func() []string { return repoInputFlags(t) }, []string{Module + "/..."})
	}
	return repoVets[ctx.Name]
}

// The ported analyzers run over the whole module under every context. Test
// files are analyzed in every context, so the windows and darwin source sets
// are no longer production-only here.
func TestVetDriverRepo(t *testing.T) {
	ran := 0
	analyzed := map[string]bool{}
	exceptionSeen := false
	bin := buildVetTool(t)
	for _, ctx := range Contexts {
		t.Run(ctx.Name, func(t *testing.T) {
			out := repoVet(t, bin, ctx)
			for _, finding := range out.Findings {
				t.Error(finding)
			}
			ran++
			for _, finding := range missingTargets(out, Checks()) {
				t.Error(finding)
			}
			aggregated, err := rawSQLAggregate(out, moduleRoot())
			if err != nil {
				t.Fatal(err)
			}
			for _, finding := range aggregated {
				t.Error(finding)
			}
			files, exception := analyzedGoFiles(out)
			maps.Copy(analyzed, files)
			exceptionSeen = exceptionSeen || exception
			pins := pinSet(t, out.Summaries[RedactPins.Name])
			for _, finding := range compareRedactionPins(pins, SensitiveTypes) {
				t.Error(finding)
			}
		})
	}
	// Go files no context's packages contain are judged here, in the test process.
	if ran == len(Contexts) {
		for _, finding := range checkUnanalyzedGoFiles(moduleRoot(), analyzed, exceptionSeen) {
			t.Error(finding)
		}
	} else {
		t.Logf("ran %d of %d contexts: the unanalyzed Go file check needs every context", ran, len(Contexts))
	}
}

// TestVetDriverChangedPackages is the fast-feedback form of TestVetDriverRepo: the
// analyzers' per-package findings in the default context over only the packages named in
// HIKYO_VET_PACKAGES (space separated ./paths). The whole-module parts (target presence, the
// raw SQL aggregate, unanalyzed files, redaction pins) stay in TestVetDriverRepo.
func TestVetDriverChangedPackages(t *testing.T) {
	patterns := strings.Fields(os.Getenv("HIKYO_VET_PACKAGES"))
	if len(patterns) == 0 {
		t.Skip("HIKYO_VET_PACKAGES names no package")
	}
	bin := buildVetTool(t)
	ctx := Contexts[0]
	ctx.BuildFlags = append(slices.Clone(ctx.BuildFlags), feedbackGcflags)
	out := runRepoVet(t, bin, ctx, func() []string { return repoInputFlags(t) }, patterns)
	for _, finding := range out.Findings {
		t.Error(finding)
	}
}

// vetFixture is one negative fixture: the analyzer it exercises and its flags.
type vetFixture struct {
	name     string
	analyzer string
	patterns []string
	flags    []string
	targets  []string
	// inputsRoot is the fixture's repository root, relative to the module root,
	// for an analyzer that reads declared inputs; the driver adds its -root and
	// -inputs flags.
	inputsRoot string
	// aggregate returns the findings the test process adds to the vet run's
	// (see checkUnanalyzedGoFiles).
	aggregate func(out *vetOutcome) []string
	// wantAggregate, when set, is the exact aggregate the fixture must produce:
	// findings with no source line to carry a want comment.
	wantAggregate func(context string) []string
}

func TestDecodeVetOutputIgnoresDownloadProgressAndShowsTheFailure(t *testing.T) {
	ok := []byte("go: downloading golang.org/x/term v0.48.0\n{}\ngo: downloading k8s.io/client-go v0.37.3\n{}\n")
	if _, err := decodeVetOutput(ok, ""); err != nil {
		t.Fatalf("download progress broke decoding: %v", err)
	}
	_, err := decodeVetOutput([]byte("{}\nnot json here\n"), "")
	if err == nil || !strings.Contains(err.Error(), "not json here") {
		t.Fatalf("decode error does not show the failing input: %v", err)
	}
}

// ui may borrow default's name only while no pin tells them apart: a ui-only
// owner or helper must be judged as ui's.
func TestSamePinsSeparatesUIPins(t *testing.T) {
	shared := RawSQLProtocol{Hash: "h", BuildDependencies: map[string]map[string]string{"default": {"a.go:f": "1"}, "ui": {"a.go:f": "1"}}}
	uiHelper := RawSQLProtocol{Hash: "h", BuildDependencies: map[string]map[string]string{"default": {"a.go:f": "1"}, "ui": {"a.go:f": "2"}}}
	for _, tc := range []struct {
		name     string
		ui, base map[string]RawSQLProtocol
		want     bool
	}{
		{"equal", map[string]RawSQLProtocol{"o": shared}, map[string]RawSQLProtocol{"o": shared}, true},
		{"ui helper hash", map[string]RawSQLProtocol{"o": uiHelper}, map[string]RawSQLProtocol{"o": uiHelper}, false},
		{"ui-only owner", map[string]RawSQLProtocol{"o": shared}, map[string]RawSQLProtocol{}, false},
	} {
		if got := samePins(tc.ui, tc.base); got != tc.want {
			t.Errorf("%s: samePins = %t, want %t", tc.name, got, tc.want)
		}
	}
}

// The tool must not list -tags: go vet would put it in the cache key and vet
// the ui context from scratch (see lintvet's printFlags).
func TestVetToolFlagsLeaveBuildTagsOut(t *testing.T) {
	raw, err := exec.CommandContext(t.Context(), buildVetTool(t), "-flags").Output()
	if err != nil {
		t.Fatal(err)
	}
	var flags []struct {
		Name  string
		Bool  bool
		Usage string
	}
	if err := json.Unmarshal(raw, &flags); err != nil {
		t.Fatal(err)
	}
	listed := map[string]bool{}
	for _, f := range flags {
		listed[f.Name] = f.Bool
	}
	if _, ok := listed["tags"]; ok {
		t.Error("the tool lists -tags")
	}
	for _, c := range Analyzers() {
		if !listed[c.Name] {
			t.Errorf("the tool does not list -%s as a boolean flag", c.Name)
		}
	}
}
