package ci_test

import (
	"errors"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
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

type publicationStep struct {
	Name            string            `yaml:"name"`
	Shell           string            `yaml:"shell"`
	Run             string            `yaml:"run"`
	If              string            `yaml:"if"`
	Uses            string            `yaml:"uses"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	With            map[string]string `yaml:"with"`
	Env             map[string]string `yaml:"env"`
}

type publicationJob struct {
	If              string            `yaml:"if"`
	ContinueOnError bool              `yaml:"continue-on-error"`
	Defaults        yaml.Node         `yaml:"defaults"`
	Permissions     map[string]string `yaml:"permissions"`
	Steps           []publicationStep `yaml:"steps"`
}

type publicationWorkflow struct {
	On          map[string]yaml.Node      `yaml:"on"`
	Defaults    yaml.Node                 `yaml:"defaults"`
	Permissions map[string]string         `yaml:"permissions"`
	Jobs        map[string]publicationJob `yaml:"jobs"`
}

// The build pushes the image and the chart by digest, so a failed build can be repeated once
// any draft it left is deleted, and nobody can pull a version before its release exists. This
// pins the one job that may write packages, that its steps always run in the default shell, their
// names after the registry login, the used-version guard, the inputs of the image push and the
// last commands of the chart push. It checks the other commands only against a list of known
// words, and does not read the scripts they call.
func TestReleaseBuildPushesNoVersionTag(t *testing.T) {
	build, _ := decodeWorkflow[publicationWorkflow](t, "release.yml")
	if build.Permissions["packages"] == "write" {
		t.Fatal("the workflow may not give every job permission to write packages")
	}
	for name, job := range build.Jobs {
		if name != "build-signed-draft" && job.Permissions["packages"] == "write" {
			t.Fatalf("job %s may write packages, only the draft build may", name)
		}
	}
	job := build.Jobs["build-signed-draft"]
	if !build.Defaults.IsZero() || !job.Defaults.IsZero() || job.If != "" || job.ContinueOnError {
		t.Fatalf("the draft build must always run, always count and use the default shell: %+v", job)
	}
	login, guard, image, chart, pushes := -1, -1, -1, -1, 0
	steps := job.Steps
	var afterLogin []string
	for i, step := range steps {
		if step.If != "" || step.ContinueOnError || step.Shell != "" || strings.Contains(step.Run, "set +e") {
			t.Fatalf("step %d of the draft build must always run and always count: %+v", i, step)
		}
		if login >= 0 {
			afterLogin = append(afterLogin, step.Name)
		} else if strings.HasPrefix(step.Uses, "docker/login-action@") {
			login = i
		}
		for _, forbidden := range []string{"helm push", "buildx", "imagetools", "docker build", "docker push", "docker tag", "docker image", "docker manifest", "skopeo", "crane", "cosign copy", "publish-tags"} {
			if strings.Contains(step.Run, forbidden) {
				t.Fatalf("step %d of the draft build can create a version tag: %s", i, forbidden)
			}
		}
		switch {
		case strings.Contains(step.Run, `check-oci-unused.sh "$IMAGE:$VERSION"`):
			guard = i
		case strings.HasPrefix(step.Uses, "docker/build-push-action@"):
			image = i
			pushes++
		case strings.Contains(step.Run, "oci push-chart"):
			chart = i
			pushes++
		}
	}
	if want := []string{
		"Refuse an already-used image version or an existing release", "Publish unsigned multi-arch image", "Smoke the published candidate image",
		"Published image SBOM", "Package and publish digest-pinned Helm chart", "Prepare OCI signing payloads", "Render installer with pinned trust root",
		"Build release manifest", "Sign draft and provenance with the tag workflow identity", "Stage signed draft for human review",
	}; !slices.Equal(afterLogin, want) {
		t.Fatalf("steps after the registry login %q, want %q", afterLogin, want)
	}
	if guard < 0 || image <= guard || chart <= image || pushes != 2 {
		t.Fatalf("guard %d, image %d, chart %d, %d pushes: the guard must come before the only two pushes", guard, image, chart, pushes)
	}
	if want := map[string]string{
		"context": ".", "file": "Dockerfile.release", "platforms": "linux/amd64,linux/arm64", "provenance": "false", "sbom": "false",
		"outputs": "type=image,name=${{ needs.build-artifacts.outputs.image }},push-by-digest=true,name-canonical=true,push=true",
		"labels": `org.opencontainers.image.source=https://github.com/${{ github.repository }}
org.opencontainers.image.revision=${{ needs.build-artifacts.outputs.commit }}
org.opencontainers.image.version=${{ needs.build-artifacts.outputs.version }}
`,
	}; !maps.Equal(steps[image].With, want) {
		t.Fatalf("the build must push the image by digest without a tag, got %v, want %v", steps[image].With, want)
	}
	if !strings.HasSuffix(steps[chart].Run, `
helm package "$chart_dir" --version "$version" --app-version "$version" --destination dist
chart=$(printf 'ghcr.io/%s/charts/hikyo' "$REPOSITORY_OWNER" | tr '[:upper:]' '[:lower:]')
./scripts/release/check-oci-unused.sh "$chart:$version"
chart_digest=$(go run ./scripts/release/oci push-chart "dist/hikyo-$version.tgz" "$chart")
printf '%s\n' "$chart_digest" | grep -Eq '^sha256:[0-9a-f]{64}$'
printf 'chart=%s\nchart_digest=%s\n' "$chart" "$chart_digest" >>"$GITHUB_OUTPUT"
`) {
		t.Fatal("the build must refuse a used chart version before it pushes the chart by digest")
	}

	if want := map[string]string{
		"IMAGE": "${{ needs.build-artifacts.outputs.image }}", "VERSION": "${{ needs.build-artifacts.outputs.version }}",
		"GH_TOKEN": "${{ github.token }}", "TAG": "${{ github.ref_name }}",
	}; !maps.Equal(steps[guard].Env, want) {
		t.Fatalf("the guard checks %v, want %v", steps[guard].Env, want)
	}
	dir := t.TempDir()
	write := func(name, content string) {
		t.Helper()
		file := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(content), 0o700); err != nil { // #nosec G306 -- An executable fixture in a private directory.
			t.Fatal(err)
		}
	}
	write("scripts/release/check-oci-unused.sh", "#!/bin/sh\n[ \"$1\" = registry/image:1.2.0 ] && [ \"$USED\" != true ]\n")
	write("bin/gh", `#!/bin/sh
[ "$1 $2 $3 $4" = "api --paginate repos/owner/repo/releases?per_page=100 --jq" ] || exit 2
[ "$RELEASES" != unreadable ] || exit 1
printf '%s' "$RELEASES" | jq -r "$5"
`)
	for label, test := range map[string]struct {
		releases, used string
		passes         bool
	}{
		"other releases only":       {`[{"tag_name":"v1.1.0","html_url":"old"},{"tag_name":"desktop-v1.2.0","html_url":"app"}]`, "false", true},
		"a draft of this tag":       {`[{"tag_name":"v1.2.0","draft":true,"html_url":"draft"}]`, "false", false},
		"a release of this tag":     {`[{"tag_name":"v1.2.0","draft":false,"html_url":"public"}]`, "false", false},
		"releases cannot be listed": {"unreadable", "false", false},
		"a used image version":      {"[]", "true", false},
	} {
		command := exec.CommandContext(t.Context(), "bash", "-e", "-c", steps[guard].Run)
		command.Dir = dir
		command.Env = []string{"PATH=" + filepath.Join(dir, "bin") + ":" + os.Getenv("PATH"), "GITHUB_REPOSITORY=owner/repo",
			"TAG=v1.2.0", "IMAGE=registry/image", "VERSION=1.2.0", "RELEASES=" + test.releases, "USED=" + test.used}
		if output, err := command.CombinedOutput(); (err == nil) != test.passes {
			t.Errorf("%s: %v, want pass %t: %s", label, err, test.passes, output)
		}
	}
}

// One job with no signing or release authority names the published digests.
func TestReleaseVersionTagsFollowPublication(t *testing.T) {
	workflow, _ := decodeWorkflow[publicationWorkflow](t, "release-oci-tags.yml")
	var release struct {
		Types []string `yaml:"types"`
	}
	trigger := workflow.On["release"]
	if err := trigger.Decode(&release); err != nil || len(workflow.On) != 1 || !slices.Equal(release.Types, []string{"published"}) {
		t.Fatalf("version tags must be triggered by a published release only: %v %v", release.Types, err)
	}
	if want := map[string]string{"contents": "read"}; !maps.Equal(workflow.Permissions, want) {
		t.Fatalf("workflow permissions %v, want %v", workflow.Permissions, want)
	}
	job := workflow.Jobs["tag"]
	if want := map[string]string{"contents": "read", "packages": "write"}; len(workflow.Jobs) != 1 || !maps.Equal(job.Permissions, want) {
		t.Fatalf("the one tag job has permissions %v, want %v", job.Permissions, want)
	}
	if job.ContinueOnError || job.If != "${{ startsWith(github.event.release.tag_name, 'v') && !contains(github.event.release.tag_name, '-nightly.') }}" {
		t.Fatalf("nightlies and desktop releases must be skipped, got %q", job.If)
	}
	var order []string
	for i, step := range job.Steps {
		if step.If != "" || step.ContinueOnError {
			t.Fatalf("step %d must always run and always count: %+v", i, step)
		}
		switch {
		case strings.HasPrefix(step.Uses, "actions/checkout@"):
			if step.With["ref"] != "${{ github.sha }}" || step.With["persist-credentials"] != "false" {
				t.Fatalf("the job must run the released commit without credentials: %v", step.With)
			}
			order = append(order, "checkout")
		case strings.HasPrefix(step.Uses, "actions/setup-go@"):
			order = append(order, "go")
		case strings.HasPrefix(step.Run, "mkdir -p \"$HOME/.cosign\"\n./scripts/ci/fetch-pinned-tool.sh cosign-linux-amd64 ") && strings.Count(step.Run, "\n") == 5:
			order = append(order, "cosign")
		case strings.Contains(step.Run, "stable verify"):
			order = append(order, "verify")
			if want := `release="$RUNNER_TEMP/release"
mkdir "$release"
gh release download "$TAG" --repo "$GITHUB_REPOSITORY" --dir "$release"
go run ./scripts/release/stable verify --trust release/trust --directory "$release" \
  --version "${TAG#v}" --commit "$GITHUB_SHA" --published
`; step.Run != want || step.Env["TAG"] != "${{ github.event.release.tag_name }}" {
				t.Fatalf("the published release must be verified in full, got %q for %q", step.Run, step.Env["TAG"])
			}
		case strings.HasPrefix(step.Uses, "docker/login-action@"):
			order = append(order, "login")
		case strings.Contains(step.Run, "publish-tags"):
			order = append(order, "tag")
			if want := `go run ./scripts/release/oci publish-tags "$RUNNER_TEMP/release/release-manifest.json"`; step.Run != want {
				t.Fatalf("the tags must come from the verified manifest, got %q", step.Run)
			}
		default:
			t.Fatalf("unexpected step %d in a job that may write packages: %+v", i, step)
		}
	}
	if want := []string{"checkout", "go", "cosign", "verify", "login", "tag"}; !slices.Equal(order, want) {
		t.Fatalf("steps %v, want %v: the release must be verified before the registry login", order, want)
	}
}
