package ci_test

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"
)

// The relay holds actions: write, so it may only ask main's own seed to run.
func TestFeedbackSeedModuleChangeDispatch(t *testing.T) {
	want := `
name: cache-seed-feedback-modules
on:
  push:
    branches: [main]
    paths: [go.mod, go.sum, scripts/ci/go-tool-modules.txt]
permissions: {}
jobs:
  dispatch:
    if: github.ref == 'refs/heads/main'
    runs-on: ubuntu-latest
    timeout-minutes: 5
    permissions:
      actions: write
    steps:
      - name: Dispatch the main feedback seed
        env:
          GH_TOKEN: ${{ github.token }}
          GH_REPO: ${{ github.repository }}
        run: gh workflow run ci-feedback-backend-cache.yml --ref main
`
	var reviewed map[string]any
	if err := yaml.Unmarshal([]byte(want), &reviewed); err != nil {
		t.Fatal(err)
	}
	got, _ := decodeWorkflow[map[string]any](t, "ci-feedback-seed-modules.yml")
	if !reflect.DeepEqual(got, reviewed) {
		t.Fatalf("ci-feedback-seed-modules.yml differs from the reviewed relay: %v", got)
	}
}
