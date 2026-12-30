package ci_test

import (
	"fmt"
	"maps"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// A scheduled or dispatched run on main holds a token for main's Actions cache, which
// every branch restores. Code it checks out can write that cache, so it must be the
// run's own revision (#1605). Each other ref is reviewed here: "file job ref".
var reviewedMainRunRefs = map[string]string{
	"ci-main-headroom.yml headroom ${{ steps.data.outputs.sha }}":                     "an ancestor of main, checked out as data only",
	"config-rollout-rehearsal.yml rehearsal ${{ inputs.revision }}":                   "refused unless on the dispatched branch before it runs",
	"macos-scan.yml scan ${{ inputs.revision || github.sha }}":                        "refused unless on the dispatched branch before the checkout",
	"nightly-desktop.yml desktop-main ${{ needs.heads.outputs.main }}":                "main's own head",
	"nightly.yml container ${{ needs.publish.outputs.commit }}":                       "the commit this run built from github.sha",
	"ops-floor.yml ops-floor ${{ github.event.pull_request.head.sha || github.sha }}": "a PR head only on pull_request, whose scope is the PR",
}

var ownRevisionRefs = []string{
	"", "${{ github.sha }}", "${{ github.ref }}", "refs/heads/main", "${{ github.event.repository.default_branch }}",
}

var envRef = regexp.MustCompile(`^\$\{\{ env\.([A-Za-z0-9_]+) \}\}$`)

func foreignMainCheckouts(workflows map[string]yamlMap) map[string]bool {
	found := map[string]bool{}
	for file, workflow := range workflows {
		triggers := asMap(workflow["on"])
		_, scheduled := triggers["schedule"]
		_, dispatched := triggers["workflow_dispatch"]
		if !scheduled && !dispatched {
			continue
		}
		for name, value := range jobsOf(workflow) {
			job := asMap(value)
			if job["if"] == "github.ref == 'refs/heads/dev'" {
				continue
			}
			for _, step := range stepsOf(job) {
				if uses, _ := step["uses"].(string); !strings.HasPrefix(uses, "actions/checkout@") {
					continue
				}
				ref := ""
				if with := asMap(step["with"]); with["ref"] != nil {
					ref = fmt.Sprint(with["ref"])
				}
				if match := envRef.FindStringSubmatch(ref); match != nil {
					if value := asMap(job["env"])[match[1]]; value != nil {
						ref = fmt.Sprint(value)
					}
				}
				if !slices.Contains(ownRevisionRefs, ref) {
					found[file+" "+name+" "+ref] = true
				}
			}
		}
	}
	return found
}

func TestMainRunsCheckOutOnlyReviewedRefs(t *testing.T) {
	read := func() map[string]yamlMap {
		paths, err := filepath.Glob(filepath.Join(repositoryRoot(t), ".github/workflows/*.yml"))
		if err != nil || len(paths) == 0 {
			t.Fatalf("no workflows: %v", err)
		}
		workflows := map[string]yamlMap{}
		for _, path := range paths {
			workflows[filepath.Base(path)] = readYAMLMap(t, filepath.Base(path))
		}
		return workflows
	}
	want := slices.Sorted(maps.Keys(reviewedMainRunRefs))
	if got := slices.Sorted(maps.Keys(foreignMainCheckouts(read()))); !slices.Equal(got, want) {
		t.Fatalf("main-scoped jobs check out refs that differ from the reviewed list:\n got %q\nwant %q", got, want)
	}
	leg := func(w map[string]yamlMap, name string) yamlMap {
		return asMap(jobsOf(w["nightly-desktop.yml"])[name])
	}
	for name, mutate := range map[string]func(map[string]yamlMap){
		"dev leg runs on main with the dev head": func(w map[string]yamlMap) {
			delete(leg(w, "desktop-dev"), "if")
			asMap(leg(w, "desktop-dev")["env"])["HEAD_SHA"] = "${{ needs.heads.outputs.dev }}"
		},
		"main leg takes the dev head": func(w map[string]yamlMap) {
			asMap(leg(w, "desktop-main")["env"])["HEAD_SHA"] = "${{ needs.heads.outputs.dev }}"
		},
		"a checkout names dev": func(w map[string]yamlMap) {
			stepsOf(leg(w, "desktop-main"))[0]["with"] = yamlMap{"ref": "dev"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			workflows := read()
			mutate(workflows)
			if slices.Equal(slices.Sorted(maps.Keys(foreignMainCheckouts(workflows))), want) {
				t.Fatal("mutation was accepted")
			}
		})
	}
}
