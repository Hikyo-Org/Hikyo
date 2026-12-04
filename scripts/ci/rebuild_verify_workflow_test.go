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
		"goreleaser/goreleaser-action@", "actions/setup-go@", "actions/setup-node@",
		"Build the SPA (the `ui` build tag embeds it)", "Encode stable updater trust material",
		"Generate exact compatibility from both migrated engines",
	} {
		if want, got := find(build.Steps, match), find(rebuild.Steps, match); !reflect.DeepEqual(want, got) {
			t.Fatalf("rebuild step %s drifted from the publisher: %+v != %+v", match, got, want)
		}
	}
	for _, step := range rebuild.Steps {
		if strings.Contains(step.Uses, "-artifact@") || strings.Contains(step.Uses, "actions/cache") {
			t.Fatalf("rebuild must not exchange files or caches: %s", step.Uses)
		}
	}
	compare := find(workflow.Jobs["build-signed-draft"].Steps, "Require published bytes to match the independent rebuild")
	if compare.If != "" || compare.Env["FINAL_DIGESTS"] != "${{ needs.rebuild-verify.outputs.final_digests }}" || compare.Env["VERIFIER_DIGESTS"] != "${{ needs.rebuild-verify.outputs.verifier_digests }}" {
		t.Fatal("publication must compare its bytes with the rebuild")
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
		output, err := exec.Command("sh", script, dist, mode).CombinedOutput()
		if err != nil || strings.Count(string(output), "\n") != want {
			t.Fatalf("%s list: %v\n%s", mode, err, output)
		}
	}
	if err := os.Remove(filepath.Join(dist, names[0])); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("sh", script, dist, "built").CombinedOutput(); err == nil {
		t.Fatalf("incomplete artifact set accepted:\n%s", output)
	}
}
