package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

type sequenceWorkflow struct {
	Jobs map[string]struct {
		Outputs map[string]string `yaml:"outputs"`
		Steps   []struct {
			Uses string            `yaml:"uses"`
			Run  string            `yaml:"run"`
			With map[string]string `yaml:"with"`
			Env  map[string]string `yaml:"env"`
		} `yaml:"steps"`
	} `yaml:"jobs"`
}

// Nightlies and stable releases share one sequence line: a nightly signs ten
// times its run number, and a stable release is rederived from the tag history.
func TestReleaseSequenceWorkflowLine(t *testing.T) {
	// run returns the one script of the job that holds marker, and its SEQUENCE.
	run := func(file, job, marker string) (string, string) {
		t.Helper()
		workflow, _ := decodeWorkflow[sequenceWorkflow](t, file)
		var scripts, sequences []string
		for _, step := range workflow.Jobs[job].Steps {
			if strings.Contains(step.Run, marker) {
				scripts, sequences = append(scripts, step.Run), append(sequences, step.Env["SEQUENCE"])
			}
		}
		if len(scripts) != 1 {
			t.Fatalf("%s %s: %d steps hold %q", file, job, len(scripts), marker)
		}
		return scripts[0], sequences[0]
	}
	contains := func(script, want string) {
		t.Helper()
		if !strings.Contains(script, want) {
			t.Errorf("script lacks %q:\n%s", want, script)
		}
	}
	identity, _ := run("nightly.yml", "build-artifacts", "sequence=%s")
	contains(identity, `"$((GITHUB_RUN_NUMBER * 10))" >>"$GITHUB_OUTPUT"`)
	declaration, sequence := run("nightly.yml", "build-artifacts", "./scripts/release/compatibility --profile nightly/v1")
	contains(declaration, `--argjson sequence "$SEQUENCE"`)
	if sequence != "${{ steps.identity.outputs.sequence }}" {
		t.Errorf("nightly declaration sequence = %q", sequence)
	}
	manifest, sequence := run("nightly.yml", "publish", "create-nightly-manifest.sh")
	contains(manifest, `create-nightly-manifest.sh "$VERSION" "$COMMIT" "$SEQUENCE" `)
	if sequence != "${{ needs.build-artifacts.outputs.sequence }}" {
		t.Errorf("nightly manifest sequence = %q", sequence)
	}
	rederive, sequence := run("release.yml", "rebuild-verify", "stable candidate")
	contains(rederive, `--sequence "$SEQUENCE"`)
	if sequence != "${{ needs.build-artifacts.outputs.sequence }}" {
		t.Errorf("rebuild sequence = %q", sequence)
	}
	for _, file := range []string{"nightly.yml", "release.yml"} {
		workflow, _ := decodeWorkflow[sequenceWorkflow](t, file)
		if workflow.Jobs["build-artifacts"].Outputs["sequence"] == "" {
			t.Errorf("%s: build-artifacts must pass the sequence on", file)
		}
	}
	// The nightly tags of the history are only there in a full clone.
	for file, jobs := range map[string][]string{
		"release-compatibility-check.yml": {"check"},
		"release.yml":                     {"build-artifacts", "rebuild-verify", "build-signed-draft"},
	} {
		workflow, _ := decodeWorkflow[sequenceWorkflow](t, file)
		for _, job := range jobs {
			checkouts := 0
			for _, step := range workflow.Jobs[job].Steps {
				if strings.HasPrefix(step.Uses, "actions/checkout@") {
					checkouts++
					if step.With["fetch-depth"] != "0" {
						t.Errorf("%s %s: checkout must fetch the full history", file, job)
					}
				}
			}
			if checkouts == 0 {
				t.Errorf("%s %s: no checkout", file, job)
			}
		}
	}
}

// A refused candidate decided nothing, and the summary repeats the tool's reason.
func TestReleaseCompatibilityCheckWorkflowRefusedCandidate(t *testing.T) {
	workflow, _ := decodeWorkflow[sequenceWorkflow](t, "release-compatibility-check.yml")
	script := ""
	for _, step := range workflow.Jobs["check"].Steps {
		if strings.Contains(step.Run, "stable candidate") {
			script = step.Run
		}
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		"scripts/release/require-synced-trust.sh": "#!/bin/sh\n",
		"bin/go": "#!/bin/sh\ncase \"$*\" in *'stable candidate'*) echo 'stable release: nightly tag lookup: no tags' >&2; exit 1 ;; esac\n",
	} {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	summary := filepath.Join(dir, "summary")
	command := exec.CommandContext(t.Context(), "bash", "-e", "-o", "pipefail", "-c", script)
	command.Dir = dir
	command.Env = append(os.Environ(), "PATH="+filepath.Join(dir, "bin")+string(os.PathListSeparator)+os.Getenv("PATH"),
		"VERSION=1.2.0", "COMMIT="+strings.Repeat("a", 40), "REPOSITORY=o/r", "RUNNER_TEMP="+dir, "GITHUB_STEP_SUMMARY="+summary)
	output, err := command.CombinedOutput()
	if err == nil {
		t.Fatalf("a refused candidate must fail the run:\n%s", output)
	}
	got, err := os.ReadFile(summary)
	if err != nil {
		t.Fatalf("%v:\n%s", err, output)
	}
	if want := "nothing is decided. stable release: nightly tag lookup: no tags"; !strings.Contains(string(got), want) {
		t.Fatalf("summary %q lacks %q", got, want)
	}
}
