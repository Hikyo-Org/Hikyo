package v1alpha1_test

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"gopkg.in/yaml.v3"
)

// A schema default is also applied to stored objects when they are read, so it
// would switch every existing instance. The field must stay optional without one.
func TestInstanceTLSProfileAdmission(t *testing.T) {
	data, err := os.ReadFile(filepath.Join(repoRoot(t), "chart/hikyo/crds/hikyo.dev_hikyoinstances.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	type schema struct {
		Default    any               `yaml:"default"`
		Enum       []string          `yaml:"enum"`
		Required   []string          `yaml:"required"`
		Properties map[string]schema `yaml:"properties"`
	}
	var crd struct {
		Spec struct {
			Versions []struct {
				Schema struct {
					OpenAPIV3Schema schema `yaml:"openAPIV3Schema"`
				} `yaml:"schema"`
			} `yaml:"versions"`
		} `yaml:"spec"`
	}
	if err := yaml.Unmarshal(data, &crd); err != nil {
		t.Fatal(err)
	}
	for _, version := range crd.Spec.Versions {
		spec := version.Schema.OpenAPIV3Schema.Properties["spec"]
		profile, ok := spec.Properties["tlsProfile"]
		if !ok || !slices.Equal(profile.Enum, []string{"compat", "strict"}) {
			t.Fatalf("spec.tlsProfile schema = %+v", profile)
		}
		if profile.Default != nil || spec.Default != nil || slices.Contains(spec.Required, "tlsProfile") {
			t.Fatal("spec.tlsProfile must stay optional without a default: existing instances may not change")
		}
	}
}
