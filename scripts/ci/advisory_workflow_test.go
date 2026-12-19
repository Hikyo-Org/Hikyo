package ci_test

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

func advisoryPaths(t *testing.T, name string) []string {
	t.Helper()
	var paths map[string][]string
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "scripts/ci/advisory-paths.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &paths); err != nil {
		t.Fatal(err)
	}
	return paths[name]
}

func TestAdvisoryScope(t *testing.T) {
	var router struct {
		On          map[string]map[string][]string `yaml:"on"`
		Permissions map[string]string              `yaml:"permissions"`
		Concurrency struct {
			Group  string `yaml:"group"`
			Cancel bool   `yaml:"cancel-in-progress"`
		} `yaml:"concurrency"`
		Jobs map[string]struct {
			Uses        string            `yaml:"uses"`
			Needs       string            `yaml:"needs"`
			If          string            `yaml:"if"`
			Outputs     map[string]string `yaml:"outputs"`
			Permissions map[string]string `yaml:"permissions"`
		} `yaml:"jobs"`
	}
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-advisory.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &router); err != nil {
		t.Fatal(err)
	}
	// Labels do not rerun the router: the label-only sibling calls it for `vouched`.
	want := map[string]map[string][]string{"pull_request": {"types": {"opened", "synchronize", "reopened"}}, "workflow_call": nil}
	if !reflect.DeepEqual(router.On, want) || router.Permissions == nil || len(router.Permissions) != 0 ||
		len(router.Jobs) != 8 || router.Concurrency.Group != "advisory-${{ github.event.pull_request.number }}" || !router.Concurrency.Cancel {
		t.Fatal("advisories need one unprivileged PR trigger that no label event reruns")
	}
	route := router.Jobs["route"]
	if route.If != prefilterGuard || route.Outputs["lanes"] != "${{ steps.paths.outputs.lanes }}" || route.Uses != "" {
		t.Fatal("the router must run its one runner job only behind the event-payload prefilter")
	}
	if !reflect.DeepEqual(route.Permissions, map[string]string{"contents": "read", "pull-requests": "read"}) {
		t.Fatalf("the workflow grants nothing; only the route job reads contents and pull requests: %v", route.Permissions)
	}
	if _, ok := router.Jobs["eligibility"]; ok {
		t.Fatal("the eligibility job was replaced by the prefilter")
	}
	for _, name := range []string{"ci-invariants", "ci-golangci", "ci-golangci-desktop", "ci-storybook", "ci-module-origins", "ci-dependency-compatibility", "ops-floor"} {
		job := router.Jobs[name]
		if job.Uses != "./.github/workflows/"+name+".yml" || job.Needs != "route" || len(advisoryPaths(t, name)) == 0 ||
			job.If != "needs.route.result == 'success' && contains(fromJSON(needs.route.outputs.lanes), '"+name+"')" ||
			!reflect.DeepEqual(job.Permissions, map[string]string{"contents": "read"}) {
			t.Errorf("missing or unguarded advisory %s", name)
		}
	}
}

// A vouch reruns the advisory suites through a label-only workflow, so no other
// label event and no opened, synchronize or reopened event reaches it.
func TestAdvisoryVouchedRunsOnlyForTheVouchedLabel(t *testing.T) {
	var vouched struct {
		Name        string                         `yaml:"name"`
		On          map[string]map[string][]string `yaml:"on"`
		Permissions map[string]string              `yaml:"permissions"`
		Jobs        map[string]struct {
			Uses        string            `yaml:"uses"`
			If          string            `yaml:"if"`
			Permissions map[string]string `yaml:"permissions"`
		} `yaml:"jobs"`
	}
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), ".github/workflows/ci-advisory-vouched.yml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(raw, &vouched); err != nil {
		t.Fatal(err)
	}
	job := vouched.Jobs["advise"]
	if vouched.Name != "ci-advisory-vouched" || !reflect.DeepEqual(vouched.On, map[string]map[string][]string{"pull_request": {"types": {"labeled"}}}) ||
		!reflect.DeepEqual(vouched.Permissions, map[string]string{"contents": "read", "pull-requests": "read"}) ||
		len(vouched.Jobs) != 1 || job.If != "github.event.label.name == 'vouched'" || job.Uses != "./.github/workflows/ci-advisory.yml" ||
		!reflect.DeepEqual(job.Permissions, map[string]string{"contents": "read", "pull-requests": "read"}) {
		t.Fatalf("the vouch rerun must be label-only, for `vouched`, and call the router: %+v", vouched)
	}
}
