package ci_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// The independent rebuild (DEC-26) proves nothing unless it builds with the
// publisher's exact recipe, holds no authority and takes no bytes from it.
func TestReleaseRebuildVerification(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/release.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow mainValidationWorkflow
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	build, rebuild := workflow.Jobs["build-artifacts"], workflow.Jobs["rebuild-verify"]
	if !reflect.DeepEqual(rebuild.Permissions, map[string]string{"contents": "read"}) || rebuild.If != "" {
		t.Fatal("rebuild must be unconditional and read-only")
	}
	find := func(steps []mainValidationStep, match string) mainValidationStep {
		t.Helper()
		for _, step := range steps {
			if step.Name == match || strings.HasPrefix(step.Uses, match) {
				return step
			}
		}
		t.Fatalf("missing step %s", match)
		return mainValidationStep{}
	}
	for _, match := range []string{
		"goreleaser/goreleaser-action@", "actions/setup-node@",
		"Build the SPA (the `ui` build tag embeds it)", "Encode stable updater trust material",
		"Generate exact compatibility from both migrated engines",
	} {
		if want, got := find(build.Steps, match), find(rebuild.Steps, match); !reflect.DeepEqual(want, got) {
			t.Fatalf("rebuild step %s drifted from the publisher: %+v != %+v", match, got, want)
		}
	}
	requirePinnedGoFirst(t, rebuild.Steps)
	for _, step := range rebuild.Steps {
		if strings.Contains(step.Uses, "-artifact@") || strings.Contains(step.Uses, "actions/cache") {
			t.Fatalf("rebuild must not exchange files or caches: %s", step.Uses)
		}
	}
	// Both comparisons must precede the first irreversible use of the bytes.
	index := func(job, match string) int {
		t.Helper()
		for i, step := range workflow.Jobs[job].Steps {
			if step.Name == match || strings.HasPrefix(step.Uses, match) {
				return i
			}
		}
		t.Fatalf("%s lacks step %s", job, match)
		return 0
	}
	const draftCompare = "Require published bytes to match the independent rebuild"
	for _, publish := range []string{"docker/build-push-action@", "Package and publish digest-pinned Helm chart"} {
		if index("build-signed-draft", draftCompare) > index("build-signed-draft", publish) {
			t.Fatalf("%s runs before the rebuild comparison", publish)
		}
	}
	const darwinCompare = "Require unsigned macOS archives to match the independent rebuild"
	if index("apple-sign", darwinCompare) > index("apple-sign", "Sign macOS binaries and disk images") {
		t.Fatal("macOS bytes are signed before the rebuild comparison")
	}
	darwin := find(workflow.Jobs["apple-sign"].Steps, darwinCompare)
	if darwin.If != "" || darwin.Env["DARWIN_DIGESTS"] != "${{ needs.rebuild-verify.outputs.darwin_digests }}" {
		t.Fatal("Apple signing must compare its input with the rebuild")
	}
	compare := find(workflow.Jobs["build-signed-draft"].Steps, draftCompare)
	if compare.If != "" || compare.Env["FINAL_DIGESTS"] != "${{ needs.rebuild-verify.outputs.final_digests }}" || compare.Env["VERIFIER_DIGESTS"] != "${{ needs.rebuild-verify.outputs.verifier_digests }}" {
		t.Fatal("publication must compare its bytes with the rebuild")
	}
}

// The nightly rebuild is evidence only: nothing waits for it, it holds no
// authority and it builds with the publisher's recipe.
func TestNightlyRebuildStaysAdvisory(t *testing.T) {
	raw, err := os.ReadFile("../../.github/workflows/nightly.yml")
	if err != nil {
		t.Fatal(err)
	}
	var workflow mainValidationWorkflow
	if err := yaml.Unmarshal(raw, &workflow); err != nil {
		t.Fatal(err)
	}
	build, rebuild := workflow.Jobs["build-artifacts"], workflow.Jobs["rebuild-verify"]
	if !reflect.DeepEqual(rebuild.Permissions, map[string]string{"actions": "read", "contents": "read"}) {
		t.Fatal("nightly rebuild must be read-only")
	}
	for name, job := range workflow.Jobs {
		if job.Needs.Kind == 0 {
			continue
		}
		needs, err := workflowNeeds(job.Needs)
		if err != nil {
			t.Fatal(err)
		}
		if contains(needs, "rebuild-verify") {
			t.Fatalf("%s must not wait for the advisory rebuild", name)
		}
	}
	requirePinnedGoFirst(t, rebuild.Steps)
	for _, step := range rebuild.Steps {
		if step.If != "" || strings.Contains(step.Uses, "actions/cache") || strings.Contains(step.Uses, "upload-artifact@") {
			t.Fatalf("nightly rebuild step %s%s may not be optional, cache or upload", step.Name, step.Uses)
		}
	}
	find := func(steps []mainValidationStep, match func(mainValidationStep) bool) mainValidationStep {
		t.Helper()
		for _, step := range steps {
			if match(step) {
				step.If = ""
				return step
			}
		}
		t.Fatal("nightly recipe step is missing")
		return mainValidationStep{}
	}
	for _, name := range []string{"Build tested embedded WebUI", "Embed mandatory production trust material"} {
		named := func(step mainValidationStep) bool { return step.Name == name }
		if want, got := find(build.Steps, named), find(rebuild.Steps, named); !reflect.DeepEqual(want, got) {
			t.Fatalf("nightly rebuild step %s drifted: %+v != %+v", name, got, want)
		}
	}
	for _, uses := range []string{"actions/setup-node@", "goreleaser/goreleaser-action@"} {
		used := func(step mainValidationStep) bool { return strings.HasPrefix(step.Uses, uses) }
		want, got := find(build.Steps, used), find(rebuild.Steps, used)
		// The rebuild has no identity steps of its own.
		if env := want.Env; env["HIKYO_RELEASE_VERSION"] != "" {
			env["HIKYO_RELEASE_VERSION"] = "${{ needs.build-artifacts.outputs.version }}"
			env["HIKYO_RELEASE_COMMIT"] = "${{ needs.build-artifacts.outputs.commit }}"
		}
		if !reflect.DeepEqual(want.With, got.With) || want.Uses != got.Uses || !reflect.DeepEqual(want.Env, got.Env) {
			t.Fatalf("nightly rebuild step %s drifted: %+v != %+v", uses, got, want)
		}
	}
}

// A rebuild through setup-go and the module proxy would share both inputs with
// the publisher, so the pinned install precedes every Go command.
func requirePinnedGoFirst(t *testing.T, steps []mainValidationStep) {
	t.Helper()
	installed := false
	for _, step := range steps {
		if strings.HasPrefix(step.Uses, "actions/setup-go@") {
			t.Fatal("rebuild must not take its toolchain from setup-go")
		}
		if step.Run == `./scripts/ci/install-pinned-go.sh "$RUNNER_TEMP/pinned-go"` && step.If == "" {
			installed = true
		}
		if !installed && (strings.HasPrefix(step.Uses, "goreleaser/") || strings.Contains(step.Run, "go run ") || strings.Contains(step.Run, "build-installer-verifiers.sh")) {
			t.Fatalf("Go runs before the pinned toolchain: %s%s", step.Name, step.Uses)
		}
		for key := range step.Env {
			if key == "GOPROXY" || key == "GOSUMDB" || key == "GOMODCACHE" || key == "GOTOOLCHAIN" {
				t.Fatalf("step %s%s overrides the rebuild's module source", step.Name, step.Uses)
			}
		}
	}
	if !installed {
		t.Fatal("rebuild lost its pinned Go toolchain")
	}
}

func TestArtifactDigestListRequiresTheCompleteSet(t *testing.T) {
	script, err := filepath.Abs("../release/artifact-digests.sh")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := exec.LookPath("sha256sum"); err != nil {
		t.Skip("sha256sum is not installed")
	}
	dist := t.TempDir()
	var names []string
	for _, os := range []string{"Linux", "Darwin", "Windows"} {
		for _, arch := range []string{"arm64", "x86_64"} {
			extension := ".tar.gz"
			if os == "Windows" {
				extension = ".zip"
			}
			names = append(names, "hikyo_1.2.3_"+os+"_"+arch+extension)
		}
	}
	for _, arch := range []string{"amd64", "arm64"} {
		names = append(names, "hikyo_1.2.3_"+arch+".deb", "hikyo-1.2.3-1."+arch+".rpm", "hikyo_1.2.3_"+arch+".apk", "hikyo-1.2.3-1-"+arch+".pkg.tar.zst")
	}
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(dist, name), []byte(name), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for mode, want := range map[string]int{"built": 14, "final": 12} {
		output, err := exec.CommandContext(t.Context(), "sh", script, dist, mode).CombinedOutput()
		if err != nil || strings.Count(string(output), "\n") != want {
			t.Fatalf("%s list: %v\n%s", mode, err, output)
		}
	}
	if err := os.Remove(filepath.Join(dist, names[0])); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.CommandContext(t.Context(), "sh", script, dist, "built").CombinedOutput(); err == nil {
		t.Fatalf("incomplete artifact set accepted:\n%s", output)
	}
}
