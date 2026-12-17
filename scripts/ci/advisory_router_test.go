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
		Jobs        map[string]struct {
			Uses        string            `yaml:"uses"`
			Needs       string            `yaml:"needs"`
			If          string            `yaml:"if"`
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
	want := map[string]map[string][]string{"pull_request": {"types": {"opened", "synchronize", "reopened", "labeled", "unlabeled"}}}
	if !reflect.DeepEqual(router.On, want) || !reflect.DeepEqual(router.Permissions, map[string]string{"contents": "read", "pull-requests": "read"}) ||
		router.Jobs["eligibility"].Uses != "./.github/workflows/ci-eligibility.yml" || len(router.Jobs) != 8 {
		t.Fatal("advisories need one unprivileged PR trigger and the eligibility gate")
	}
	for _, name := range []string{"ci-invariants", "ci-golangci", "ci-golangci-desktop", "ci-storybook", "ci-module-origins", "ci-dependency-compatibility", "ops-floor"} {
		job := router.Jobs[name]
		if job.Uses != "./.github/workflows/"+name+".yml" || job.Needs != "eligibility" || len(advisoryPaths(t, name)) == 0 ||
			job.If != "needs.eligibility.outputs.allowed == 'true' && contains(fromJSON(needs.eligibility.outputs.lanes), '"+name+"')" ||
			!reflect.DeepEqual(job.Permissions, map[string]string{"contents": "read"}) {
			t.Errorf("missing or unguarded advisory %s", name)
		}
	}
}
