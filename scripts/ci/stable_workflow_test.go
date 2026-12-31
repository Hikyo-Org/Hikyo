package ci_test

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// sourceProofOutputs lists every value of the flag package's output flag: - or --,
// space or = separator, quoted or unquoted. Single quotes are kept: bash does not expand
// variables inside them. Values containing spaces are not supported.
func sourceProofOutputs(run string) []string {
	var values []string
	for _, match := range regexp.MustCompile(`(?:^|\s)--?output(?:=|\s+|$)(\S*)`).FindAllStringSubmatch(run, -1) {
		values = append(values, strings.Trim(match[1], `"`))
	}
	return values
}

func TestSourceProofOutputsMatchEveryFlagForm(t *testing.T) {
	for run, want := range map[string]int{
		`--mode main --output "$RUNNER_TEMP/a.json"`:                                  1,
		`--output "$RUNNER_TEMP/a.json" --output "$RUNNER_TEMP/b.json"`:               2,
		`--output "$RUNNER_TEMP/a.json" --output $RUNNER_TEMP/b.json`:                 2,
		`--output "$RUNNER_TEMP/a.json" --output=$RUNNER_TEMP/b.json`:                 2,
		`--output "$RUNNER_TEMP/a.json" -output "$RUNNER_TEMP/b.json"`:                2,
		`--output "$RUNNER_TEMP/a.json" --output=`:                                    2,
		`--output "$RUNNER_TEMP/a.json" --output`:                                     2,
		`--output="$RUNNER_TEMP/a.json"`:                                              1,
		`--mode main --commit "$GITHUB_SHA"`:                                          0,
		`--mode main --github-output "$GITHUB_OUTPUT" --output "$RUNNER_TEMP/a.json"`: 1,
	} {
		if got := sourceProofOutputs(run); len(got) != want {
			t.Errorf("%q: got %q, want %d output flags", run, got, want)
		}
	}
}

func TestSourceProofOutputsKeepSingleQuotes(t *testing.T) {
	got := sourceProofOutputs(`--output '$RUNNER_TEMP/a.json'`)
	if len(got) != 1 || got[0] != `'$RUNNER_TEMP/a.json'` {
		t.Fatalf("single-quoted value must stay quoted so it cannot equal an expanded path, got %q", got)
	}
}

func TestStableSigningAndPublicationStaySeparate(t *testing.T) {
	type step struct {
		ID   string            `yaml:"id"`
		Run  string            `yaml:"run"`
		If   string            `yaml:"if"`
		Uses string            `yaml:"uses"`
		With map[string]string `yaml:"with"`
	}
	type job struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []step            `yaml:"steps"`
	}
	type releaseWorkflow struct {
		On          map[string]yaml.Node `yaml:"on"`
		Permissions map[string]string    `yaml:"permissions"`
		Jobs        map[string]job       `yaml:"jobs"`
	}
	read := func(name string) releaseWorkflow {
		t.Helper()
		workflow, _ := decodeWorkflow[releaseWorkflow](t, name)
		if len(workflow.Permissions) != 1 || workflow.Permissions["contents"] != "read" {
			t.Fatal("workflow default must have only contents read permission")
		}
		return workflow
	}
	build := read("release.yml")
	if len(build.On) != 1 {
		t.Fatal("stable signing must only be tag push triggered")
	}
	if _, ok := build.On["push"]; !ok {
		t.Fatal("stable signing push trigger is missing")
	}
	var source, evidence *step
	for i := range build.Jobs["build-artifacts"].Steps {
		candidate := &build.Jobs["build-artifacts"].Steps[i]
		if candidate.ID == "release-source" {
			source = candidate
		}
		if candidate.With["name"] == "release-source-proof-${{ github.run_id }}-${{ github.run_attempt }}" {
			evidence = candidate
		}
	}
	if source == nil || !strings.Contains(source.Run, "./scripts/ci/source-proof") ||
		!strings.Contains(source.Run, `--mode main --commit "$GITHUB_SHA" --authority-commit "$GITHUB_SHA" --full-race`) ||
		strings.Contains(source.Run, "./scripts/release/test-source.sh") {
		t.Fatal("release source must revalidate complete exact-source proof without another ordinary source test pass")
	}
	if evidence == nil || evidence.If != "steps.release-source.outcome == 'success'" ||
		!strings.HasPrefix(evidence.Uses, "actions/upload-artifact@") || evidence.With["if-no-files-found"] != "error" ||
		evidence.With["path"] != "${{ runner.temp }}/release-source-proof.json" {
		t.Fatal("successful release source proof must be retained as exact small evidence")
	}
	outputs := sourceProofOutputs(source.Run)
	if len(outputs) != 1 || strings.ReplaceAll(outputs[0], "$RUNNER_TEMP", "${{ runner.temp }}") != evidence.With["path"] {
		t.Fatal("release source proof must have one --output, the exact file the evidence uploader retains")
	}
	signer := build.Jobs["build-signed-draft"]
	if signer.Permissions["id-token"] != "write" {
		t.Fatal("tag build requires OIDC")
	}
	var buildRun strings.Builder
	for _, step := range signer.Steps {
		buildRun.WriteString(step.Run)
		buildRun.WriteByte('\n')
	}
	for _, required := range []string{"require-signed-tag.sh", "stable preflight", "create-build-provenance.sh", "sign-stable-draft.sh", "--draft", "stable verify"} {
		if !strings.Contains(buildRun.String(), required) {
			t.Fatalf("stable draft gate missing: %s", required)
		}
	}
	for _, forbidden := range []string{"--draft=false", "--key ", "COSIGN_PASSWORD", "ceremony.sh"} {
		if strings.Contains(buildRun.String(), forbidden) {
			t.Fatalf("tag build must not publish or use private keys: %s", forbidden)
		}
	}
	if _, err := os.Stat(filepath.Join(repositoryRoot(t), ".github", "workflows", "release-publish.yml")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("publication requires the maintainer admin login, not an unsupported GITHUB_TOKEN workflow")
	}
	ceremony, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "release", "stable-ceremony.sh"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(ceremony)
	start, end := strings.Index(text, "\n\tpublish)"), strings.Index(text, "\n\tsync-trust)")
	if start < 0 || end <= start {
		t.Fatal("local publication ceremony is missing")
	}
	publish := text[start:end]
	for _, required := range []string{"clean_main", "download_verify", "confirm ", "publish-stable-draft.sh", "HIKYO_RELEASE_TRUST_STATE"} {
		if !strings.Contains(publish, required) {
			t.Fatalf("local publication guard missing: %s", required)
		}
	}
	for _, forbidden := range []string{"workflow run", "sign-stable-draft.sh", "signer", "sign-blob"} {
		if strings.Contains(publish, forbidden) {
			t.Fatalf("local publication must not sign or delegate unsupported permissions: %s", forbidden)
		}
	}
	// publish-stable-draft.sh refuses the staged placeholder by its prefix; keep both in step.
	workflow, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github", "workflows", "release.yml"))
	if err != nil {
		t.Fatal(err)
	}
	notes := regexp.MustCompile(`(?m)^[^#\n]*--notes "([^"]*)"`).FindAllSubmatch(workflow, -1)
	if len(notes) != 1 || !strings.HasPrefix(string(notes[0][1]), "Signed draft.") {
		t.Fatalf("release.yml must stage exactly one draft whose notes start with the guarded prefix, got %q", notes)
	}
	guard, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts", "release", "publish-stable-draft.sh"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`(?m)^jq -e .*startswith\("Signed draft\."\)`).Match(guard) {
		t.Fatal("publish-stable-draft.sh no longer refuses the staged placeholder prefix")
	}
}

// The version tag appears only after publication: the build pushes digests, and one small
// job with no signing or release authority names them.
func TestReleaseVersionTagsFollowPublication(t *testing.T) {
	type step struct {
		ID   string            `yaml:"id"`
		Run  string            `yaml:"run"`
		Uses string            `yaml:"uses"`
		With map[string]string `yaml:"with"`
	}
	type job struct {
		If          string            `yaml:"if"`
		Permissions map[string]string `yaml:"permissions"`
		Steps       []step            `yaml:"steps"`
	}
	type releaseWorkflow struct {
		On          map[string]map[string][]string `yaml:"on"`
		Permissions map[string]string              `yaml:"permissions"`
		Jobs        map[string]job                 `yaml:"jobs"`
	}
	type buildWorkflow struct {
		Jobs map[string]job `yaml:"jobs"`
	}
	build, _ := decodeWorkflow[buildWorkflow](t, "release.yml")
	var image *step
	guarded := false
	var runs strings.Builder
	for i, candidate := range build.Jobs["build-signed-draft"].Steps {
		runs.WriteString(candidate.Run + "\n")
		if strings.Contains(candidate.Run, `check-oci-unused.sh "$IMAGE:$VERSION"`) &&
			strings.Contains(candidate.Run, "select(.tag_name == env.TAG)") {
			guarded = image == nil
		}
		if strings.HasPrefix(candidate.Uses, "docker/build-push-action@") {
			image = &build.Jobs["build-signed-draft"].Steps[i]
		}
	}
	if image == nil || image.With["tags"] != "" || image.With["push"] != "" ||
		image.With["outputs"] != "type=image,name=${{ needs.build-artifacts.outputs.image }},push-by-digest=true,name-canonical=true,push=true" {
		t.Fatalf("the build must push the image by digest without a tag, got %+v", image)
	}
	if !guarded {
		t.Fatal("the build must refuse a used version and an existing release before it pushes")
	}
	if text := runs.String(); strings.Contains(text, "helm push") || strings.Contains(text, "publish-tags") ||
		!strings.Contains(text, `check-oci-unused.sh "$chart:$version"`) || !strings.Contains(text, "./scripts/release/oci push-chart ") {
		t.Fatal("the build must push the chart by digest without a tag")
	}

	tags, _ := decodeWorkflow[releaseWorkflow](t, "release-oci-tags.yml")
	if want := map[string]map[string][]string{"release": {"types": {"published"}}}; !reflect.DeepEqual(tags.On, want) {
		t.Fatalf("version tags are triggered by %v, want %v", tags.On, want)
	}
	if want := map[string]string{"contents": "read"}; !reflect.DeepEqual(tags.Permissions, want) {
		t.Fatalf("workflow permissions %v, want %v", tags.Permissions, want)
	}
	tagJob := tags.Jobs["tag"]
	if want := map[string]string{"contents": "read", "packages": "write"}; len(tags.Jobs) != 1 || !reflect.DeepEqual(tagJob.Permissions, want) {
		t.Fatalf("the one tag job has permissions %v, want %v", tagJob.Permissions, want)
	}
	if tagJob.If != "${{ startsWith(github.event.release.tag_name, 'v') && !contains(github.event.release.tag_name, '-nightly.') }}" {
		t.Fatalf("nightlies and desktop releases must be skipped, got %q", tagJob.If)
	}
	verified, loggedIn, tagged := -1, -1, -1
	for i, candidate := range tagJob.Steps {
		switch {
		case strings.Contains(candidate.Run, "./scripts/release/stable verify ") && strings.Contains(candidate.Run, `--commit "$GITHUB_SHA" --published`):
			verified = i
		case strings.HasPrefix(candidate.Uses, "docker/login-action@"):
			loggedIn = i
		case strings.Contains(candidate.Run, "./scripts/release/oci publish-tags "):
			tagged = i
		}
	}
	if verified < 0 || loggedIn <= verified || tagged <= loggedIn {
		t.Fatalf("steps verify %d, login %d, tag %d: the release must be verified before the registry login", verified, loggedIn, tagged)
	}
}
