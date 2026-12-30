package main

import (
	"context"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
)

const testMain = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const testSource = "cccccccccccccccccccccccccccccccccccccccc"
const testDev = "dddddddddddddddddddddddddddddddddddddddd"

type fixture struct {
	repo         repository
	main, dev    string
	workflows    map[string]workflow
	histories    map[string][]run
	live         map[int64]run
	attempts     map[int64]run
	jobLists     map[int64][]job
	files        map[string][]byte
	commits      map[string]commit
	reads        map[string]int
	override     func(string, int) (any, bool)
	denyAncestry map[string]bool
}

func newFixture(t *testing.T, mode string, p producer) *fixture {
	t.Helper()
	f := &fixture{
		repo: repository{ID: 123, FullName: "example/hikyo", DefaultBranch: "main"},
		main: testMain, dev: testDev,
		workflows: map[string]workflow{}, histories: map[string][]run{}, live: map[int64]run{},
		attempts: map[int64]run{}, jobLists: map[int64][]job{}, files: map[string][]byte{},
		reads: map[string]int{}, denyAncestry: map[string]bool{},
	}
	for index, definition := range append(append([]producer{}, mainProducers...), devProducer) {
		f.workflows[definition.File] = workflow{ID: int64(index + 21), Path: ".github/workflows/" + definition.File, Name: definition.Name, State: "active"}
		f.histories[definition.File] = []run{}
	}
	w := f.workflows[p.File]
	branch := p.Branch
	if p.Queue {
		branch = "gh-readonly-queue/main/pr-7-" + testMain
	}
	r := run{ID: 100, Attempt: 1, WorkflowID: w.ID, Name: p.Name, Path: w.Path, StartedAt: "2026-11-01T10:00:00Z",
		Event: p.Events[0], HeadSHA: testSource, HeadBranch: branch,
		Status: "completed", Conclusion: "success", Repository: f.repo, HeadRepository: f.repo}
	for _, path := range []string{".github/workflows/ci.yml", ".github/workflows/floor-bench.yml"} {
		if p.Legacy && path == ".github/workflows/ci.yml" {
			continue
		}
		r.References = append(r.References, workflowReference{Path: f.repo.FullName + "/" + path + "@" + testSource, Ref: "refs/heads/" + branch, SHA: testSource})
	}
	f.addRun(r, p)
	paths := append(append([]string{}, policyPaths...), w.Path)
	for _, path := range paths {
		data := []byte("approved immutable definition: " + path + "\n")
		if path == "scripts/ci/ci-job-registry.json" {
			var err error
			data, err = os.ReadFile(filepath.Join("..", "..", "..", path))
			if err != nil {
				t.Fatal(err)
			}
		}
		f.files[testMain+":"+path] = data
		f.files[testSource+":"+path] = data
	}
	return f
}

func (f *fixture) addRun(r run, p producer) {
	f.histories[p.File] = append(f.histories[p.File], r)
	f.live[r.ID], f.attempts[r.ID] = r, r
	selected := selectedRun{r, p, f.workflows[p.File]}
	names := make([]string, 0, len(expectedJobs(selected)))
	for name := range expectedJobs(selected) {
		names = append(names, name)
	}
	sort.Strings(names)
	jobs := make([]job, 0, len(names))
	for index, name := range names {
		expected := expectedJobs(selected)[name]
		steps := append([]string{}, expected.Steps...)
		if expected.Guard != "" {
			steps = append([]string{expected.Guard}, steps...)
		}
		current := job{ID: int64(index) + r.ID*1000, RunID: r.ID, Attempt: r.Attempt,
			HeadSHA: r.HeadSHA, Name: name, Status: "completed", Conclusion: "success", RunnerName: "GitHub Actions fixture",
			StartedAt: "2026-11-01T00:00:00Z", CompletedAt: "2026-11-01T00:01:00Z"}
		for number, name := range steps {
			current.Steps = append(current.Steps, step{Name: name, Number: number + 1, Status: "completed", Conclusion: "success", StartedAt: current.StartedAt, CompletedAt: current.CompletedAt})
		}
		jobs = append(jobs, current)
	}
	f.jobLists[r.ID] = jobs
}

func (f *fixture) mutateRun(mut func(*run)) {
	r := f.histories["ci-dev.yml"][0]
	mut(&r)
	f.histories["ci-dev.yml"][0] = r
	f.live[r.ID], f.attempts[r.ID] = r, r
}

func (f *fixture) mutateMain(mut func(*run)) {
	r := f.histories["ci-main.yml"][0]
	mut(&r)
	f.histories["ci-main.yml"][0] = r
	f.live[r.ID], f.attempts[r.ID] = r, r
}

func (f *fixture) read(_ context.Context, endpoint string, target any) error {
	f.reads[endpoint]++
	if f.override != nil {
		if data, ok := f.override(endpoint, f.reads[endpoint]); ok {
			return copyResponse(data, target)
		}
	}
	if endpoint == "repos/"+f.repo.FullName {
		return copyResponse(f.repo, target)
	}
	prefix := "repos/" + f.repo.FullName + "/"
	if !strings.HasPrefix(endpoint, prefix) {
		return fmt.Errorf("unexpected fixture repository: %s", endpoint)
	}
	parsed, err := url.Parse(strings.TrimPrefix(endpoint, prefix))
	if err != nil {
		return err
	}
	path, query := parsed.Path, parsed.Query()
	switch {
	case path == "git/ref/heads/main" || path == "git/ref/heads/dev":
		branch := strings.TrimPrefix(path, "git/ref/heads/")
		sha := f.main
		if branch == "dev" {
			sha = f.dev
		}
		return copyResponse(map[string]any{"ref": "refs/heads/" + branch, "object": map[string]any{"type": "commit", "sha": sha}}, target)
	case strings.HasPrefix(path, "git/commits/"):
		current, ok := f.commits[strings.TrimPrefix(path, "git/commits/")]
		if !ok {
			return errors.New("unknown fixture commit")
		}
		return copyResponse(current, target)
	case strings.HasPrefix(path, "compare/"):
		parts := strings.Split(strings.TrimPrefix(path, "compare/"), "...")
		if len(parts) != 2 {
			return errors.New("invalid fixture comparison")
		}
		mergeBase := parts[0]
		status := "ahead"
		if parts[0] == parts[1] {
			status = "identical"
		}
		if f.denyAncestry[parts[0]+"..."+parts[1]] {
			mergeBase, status = strings.Repeat("e", 40), "diverged"
		}
		return copyResponse(map[string]any{"status": status, "base_commit": map[string]any{"sha": parts[0]}, "merge_base_commit": map[string]any{"sha": mergeBase}}, target)
	case strings.HasPrefix(path, "actions/workflows/"):
		file := strings.TrimPrefix(path, "actions/workflows/")
		if !strings.HasSuffix(file, "/runs") {
			w, ok := f.workflows[file]
			if !ok {
				return errors.New("unknown workflow")
			}
			return copyResponse(w, target)
		}
		file = strings.TrimSuffix(file, "/runs")
		runs := []run{}
		for _, current := range f.histories[file] {
			if file == "macos-scan.yml" && query.Get("event") != current.Event {
				continue // GitHub filters; the other producers' tests want the wrong event served
			}
			if query.Get("head_sha") == "" || query.Get("head_sha") == current.HeadSHA {
				runs = append(runs, current)
			}
		}
		sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
		page, err := strconv.Atoi(query.Get("page"))
		if err != nil || page <= 0 || query.Get("per_page") != "100" {
			return errors.New("invalid run pagination query")
		}
		start, end := min((page-1)*100, len(runs)), min(page*100, len(runs))
		return copyResponse(map[string]any{"total_count": len(runs), "workflow_runs": runs[start:end]}, target)
	case strings.HasPrefix(path, "actions/runs/"):
		parts := strings.Split(strings.TrimPrefix(path, "actions/runs/"), "/")
		id, err := strconv.ParseInt(parts[0], 10, 64)
		if err != nil {
			return err
		}
		if len(parts) == 1 {
			return copyResponse(f.live[id], target)
		}
		if len(parts) < 3 || parts[1] != "attempts" || parts[2] != strconv.FormatInt(f.attempts[id].Attempt, 10) {
			return errors.New("wrong attempt requested")
		}
		if len(parts) == 3 {
			return copyResponse(f.attempts[id], target)
		}
		size, err := strconv.Atoi(query.Get("per_page"))
		if len(parts) != 4 || parts[3] != "jobs" || err != nil || (size != 100 && size != 50) {
			return errors.New("invalid job query")
		}
		page, err := strconv.Atoi(query.Get("page"))
		if err != nil || page <= 0 {
			return errors.New("invalid job pagination")
		}
		jobs := f.jobLists[id]
		start, end := min((page-1)*size, len(jobs)), min(page*size, len(jobs))
		return copyResponse(map[string]any{"total_count": len(jobs), "jobs": jobs[start:end]}, target)
	case strings.HasPrefix(path, "contents/"):
		name := strings.TrimPrefix(path, "contents/")
		data, ok := f.files[query.Get("ref")+":"+name]
		if !ok {
			return fmt.Errorf("unknown immutable fixture source %s", endpoint)
		}
		digest := sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(data))), data...))
		return copyResponse(map[string]any{"type": "file", "path": name, "sha": hex.EncodeToString(digest[:]), "encoding": "base64", "content": base64.StdEncoding.EncodeToString(data)}, target)
	default:
		return fmt.Errorf("unexpected fixture read %s", endpoint)
	}
}

func copyResponse(value any, target any) error {
	data, err := json.Marshal(value, jsonwire.Stable)
	if err != nil {
		return err
	}
	return decode(data, target)
}

func resolveFixture(f *fixture, opt options) (proof, error) {
	r := resolver{api: f, requested: f.repo.FullName}
	opt.Repository = f.repo.FullName
	return r.resolve(context.Background(), opt)
}

func TestFullSourceProofForApprovedProducers(t *testing.T) {
	for _, p := range append(append([]producer{}, mainProducers...), devProducer) {
		t.Run(p.Name, func(t *testing.T) {
			mode := "main"
			if p.File == "ci-dev.yml" {
				mode = "dev"
			}
			f := newFixture(t, mode, p)
			got, err := resolveFixture(f, options{Mode: mode, Commit: testSource, Authority: testMain})
			if err != nil {
				t.Fatal(err)
			}
			if got.Schema != proofSchema || got.Commit != testSource || got.AuthorityCommit != testMain || got.RunID != 100 || got.RunAttempt != 1 || len(got.ConfigurationSHA256) != 64 || got.WorkflowPath != ".github/workflows/"+p.File {
				t.Fatalf("wrong verified proof: %+v", got)
			}
			if got.Event != p.Events[0] || got.Ref != "refs/heads/"+f.live[100].HeadBranch {
				t.Fatal("receipt lost event/ref identity")
			}
			if f.reads["repos/example/hikyo/actions/runs/100"] != 2 {
				t.Fatal("source metadata was not independently reread")
			}
		})
	}
}

func TestFullSourceProofRejectsAdversarialEvidence(t *testing.T) {
	cases := map[string]func(*fixture){
		"wrong repository ID":   func(f *fixture) { f.mutateRun(func(r *run) { r.Repository.ID++ }) },
		"fork source":           func(f *fixture) { f.mutateRun(func(r *run) { r.HeadRepository.Fork = true }) },
		"wrong head repository": func(f *fixture) { f.mutateRun(func(r *run) { r.HeadRepository.ID++ }) },
		"PR producer":           func(f *fixture) { f.mutateRun(func(r *run) { r.Event = "pull_request" }) },
		"manual dev producer":   func(f *fixture) { f.mutateRun(func(r *run) { r.Event = "workflow_dispatch" }) },
		"wrong branch":          func(f *fixture) { f.mutateRun(func(r *run) { r.HeadBranch = "main" }) },
		"wrong workflow path":   func(f *fixture) { f.mutateRun(func(r *run) { r.Path = ".github/workflows/fake.yml" }) },
		"wrong workflow ID":     func(f *fixture) { f.mutateRun(func(r *run) { r.WorkflowID++ }) },
		"wrong workflow name":   func(f *fixture) { f.mutateRun(func(r *run) { r.Name = "fake" }) },
		"pending run":           func(f *fixture) { f.mutateRun(func(r *run) { r.Status, r.Conclusion = "in_progress", "" }) },
		"failed run":            func(f *fixture) { f.mutateRun(func(r *run) { r.Conclusion = "failure" }) },
		"cancelled run":         func(f *fixture) { f.mutateRun(func(r *run) { r.Conclusion = "cancelled" }) },
		"skipped run":           func(f *fixture) { f.mutateRun(func(r *run) { r.Conclusion = "skipped" }) },
		"zero run attempt":      func(f *fixture) { f.mutateRun(func(r *run) { r.Attempt = 0 }) },
		"duplicate run":         func(f *fixture) { f.histories["ci-dev.yml"] = append(f.histories["ci-dev.yml"], f.live[100]) },
		"disabled workflow": func(f *fixture) {
			w := f.workflows["ci-dev.yml"]
			w.State = "disabled_manually"
			f.workflows["ci-dev.yml"] = w
		},
		"foreign reusable source": func(f *fixture) {
			f.mutateRun(func(r *run) { r.References[0].Path = "foreign/repo/.github/workflows/ci.yml@" + testSource })
		},
		"wrong reusable digest":    func(f *fixture) { f.mutateRun(func(r *run) { r.References[0].SHA = testMain }) },
		"wrong reusable ref":       func(f *fixture) { f.mutateRun(func(r *run) { r.References[0].Ref = "refs/heads/main" }) },
		"missing reusable graph":   func(f *fixture) { f.mutateRun(func(r *run) { r.References = r.References[1:] }) },
		"duplicate reusable graph": func(f *fixture) { f.mutateRun(func(r *run) { r.References = append(r.References, r.References[0]) }) },
		"unapproved dev workflow":  func(f *fixture) { f.files[testSource+":.github/workflows/ci-dev.yml"] = []byte("forged graph") },
		"unapproved graph":         func(f *fixture) { f.files[testSource+":.github/workflows/ci.yml"] = []byte("forged graph") },
		"unapproved planner":       func(f *fixture) { f.files[testSource+":scripts/ci/analysis-shards-go/main.go"] = []byte("omit tests") },
		"unapproved registry":      func(f *fixture) { f.files[testSource+":scripts/ci/ci-job-registry.json"] = []byte(`{"version":2}`) },
		"missing execution job":    func(f *fixture) { f.jobLists[100] = f.jobLists[100][1:] },
		"duplicate execution name": func(f *fixture) { f.jobLists[100][1].Name = f.jobLists[100][0].Name },
		"duplicate execution ID":   func(f *fixture) { f.jobLists[100][1].ID = f.jobLists[100][0].ID },
		"wrong job attempt":        func(f *fixture) { f.jobLists[100][0].Attempt++ },
		"wrong job run":            func(f *fixture) { f.jobLists[100][0].RunID++ },
		"wrong job source":         func(f *fixture) { f.jobLists[100][0].HeadSHA = testMain },
		"skipped execution":        func(f *fixture) { f.jobLists[100][0].Conclusion = "skipped" },
		"synthetic execution":      func(f *fixture) { f.jobLists[100][0].RunnerName = "" },
		"missing positive step":    func(f *fixture) { f.jobLists[100][0].Steps = nil },
		"skipped positive step":    func(f *fixture) { f.jobLists[100][0].Steps[0].Conclusion = "skipped" },
		"duplicate step number":    func(f *fixture) { f.jobLists[100][0].Steps[1].Number = f.jobLists[100][0].Steps[0].Number },
		"failed execution step":    func(f *fixture) { f.jobLists[100][0].Steps[0].Conclusion = "failure" },
		"missing job interval":     func(f *fixture) { f.jobLists[100][0].StartedAt = "" },
		"source not on dev":        func(f *fixture) { f.denyAncestry[testSource+"..."+testDev] = true },
		"authority not on main":    func(f *fixture) { f.denyAncestry[testMain+"..."+testMain] = true },
		"newer failed attempt": func(f *fixture) {
			r := f.live[100]
			r.Attempt++
			r.Conclusion = "failure"
			f.live[100], f.attempts[100] = r, r
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, "dev", devProducer)
			mutate(f)
			if got, err := resolveFixture(f, options{Mode: "dev", Commit: testSource}); err == nil {
				t.Fatalf("accepted invalid evidence: %+v", got)
			}
		})
	}
}

func TestLatestDevKeepsGreenAncestorAndNeverRetargetsExactProof(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	newer := f.live[100]
	newer.ID, newer.HeadSHA, newer.Conclusion = 101, testDev, "failure"
	f.addRun(newer, devProducer)
	got, err := resolveFixture(f, options{Mode: "dev", Latest: true})
	if err != nil || got.Commit != testSource {
		t.Fatalf("last green ancestor lost behind a failed newer commit: %+v %v", got, err)
	}
	// A new source becoming green must not retarget an exact pinned source.
	newer.Conclusion = "success"
	f.histories["ci-dev.yml"][1] = newer
	f.live[101], f.attempts[101] = newer, newer
	for i := range f.jobLists[101] {
		f.jobLists[101][i].HeadSHA = testDev
	}
	got, err = resolveFixture(f, options{Mode: "dev", Commit: testSource})
	if err != nil || got.Commit != testSource || got.RunID != 100 {
		t.Fatalf("exact pin was retargeted: %+v %v", got, err)
	}
	// A newer failed execution for the same source invalidates its older pass.
	f.addRun(run{ID: 102, Attempt: 1, WorkflowID: f.workflows["ci-dev.yml"].ID, Name: "ci-dev", Path: ".github/workflows/ci-dev.yml", Event: "push", HeadSHA: testSource, HeadBranch: "dev", Status: "completed", Conclusion: "failure", Repository: f.repo, HeadRepository: f.repo}, devProducer)
	if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource}); err == nil {
		t.Fatal("older green source hid a newer same-source failure")
	}
}

// A docs-only dev push is green with every other job skipped. Promotion must fall
// back to the last complete run, never fail on the narrowed one or accept it. That
// holds with and without the macOS leg of scan-xplat.
func TestLatestDevLooksPastDocsOnlyRuns(t *testing.T) {
	const leg = "validation / scan-xplat (macos-latest)"
	for name, macOS := range map[string]bool{"with the macOS leg": true, "without the macOS leg": false} {
		t.Run(name, func(t *testing.T) {
			narrowed := func(kept ...string) *fixture {
				f := newFixture(t, "dev", devProducer)
				newer := f.live[100]
				newer.ID, newer.HeadSHA = 101, testDev
				newer.References = slices.Clone(newer.References)
				for i, reference := range newer.References {
					newer.References[i].Path, newer.References[i].SHA = strings.Replace(reference.Path, testSource, testDev, 1), testDev
				}
				f.addRun(newer, devProducer)
				for path, data := range f.files {
					if name, ok := strings.CutPrefix(path, testSource+":"); ok {
						f.files[testDev+":"+name] = data
					}
				}
				// Complete, this run is proof, so only the narrowing below can refuse it.
				if _, err := resolveFixture(f, options{Mode: "dev", Commit: testDev}); err != nil {
					t.Fatal(err)
				}
				for i, current := range f.jobLists[101] {
					if !slices.Contains(kept, strings.TrimPrefix(current.Name, "validation / ")) {
						f.jobLists[101][i].Conclusion, f.jobLists[101][i].RunnerName, f.jobLists[101][i].Steps = "skipped", "", nil
					}
				}
				for id, jobs := range f.jobLists {
					f.jobLists[id] = slices.DeleteFunc(jobs, func(j job) bool { return !macOS && j.Name == leg })
				}
				return f
			}
			f := narrowed("changes", "preflight", "docs", "ci-required")
			got, err := resolveFixture(f, options{Mode: "dev", Latest: true})
			if err != nil || got.Commit != testSource || got.RunID != 100 {
				t.Fatalf("latest dev did not fall back to the complete run: %+v %v", got, err)
			}
			if _, err := resolveFixture(f, options{Mode: "dev", Commit: testDev}); err == nil {
				t.Fatal("a docs-only run became source proof")
			}
			// Any other incomplete green run is unexplained and still stops promotion.
			if _, err := resolveFixture(narrowed("changes", "preflight", "docs", "ci-required", "test_core"), options{Mode: "dev", Latest: true}); err == nil {
				t.Fatal("an unexplained incomplete run was passed over")
			}
			if macOS {
				f := narrowed("changes", "preflight", "docs", "ci-required")
				f.jobLists[100][slices.IndexFunc(f.jobLists[100], func(j job) bool { return j.Name == leg })].Conclusion = "cancelled"
				if _, err := resolveFixture(f, options{Mode: "dev", Latest: true}); err == nil {
					t.Fatal("the run behind a docs-only run was accepted without its macOS leg passing")
				}
			}
		})
	}
}

func TestMainDoesNotHideNewerManualFailureBehindQueueProof(t *testing.T) {
	f := newFixture(t, "main", mainProducers[0])
	newer := f.live[100]
	newer.ID, newer.Name, newer.Path, newer.HeadBranch, newer.Event, newer.Conclusion = 101, "ci-main", ".github/workflows/ci-main.yml", "main", "workflow_dispatch", "failure"
	newer.WorkflowID = f.workflows["ci-main.yml"].ID
	f.addRun(newer, mainProducers[1])
	if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource}); err == nil {
		t.Fatal("older queue proof hid a newer manual failure")
	}
}

// Reruns keep their run ID, so an older run's later failed attempt must still
// supersede a newer run's earlier success.
func TestMainOrdersExecutionsByLatestAttemptNotRunID(t *testing.T) {
	setup := func(t *testing.T, conclusion, rerunStart string) *fixture {
		f := newFixture(t, "main", mainProducers[0])
		manual := f.live[100]
		manual.ID, manual.Name, manual.Path, manual.HeadBranch, manual.Event = 200, "ci-main", ".github/workflows/ci-main.yml", "main", "workflow_dispatch"
		manual.WorkflowID, manual.StartedAt = f.workflows["ci-main.yml"].ID, "2026-11-01T11:00:00Z"
		manual.References = append([]workflowReference{}, manual.References...)
		for index := range manual.References {
			manual.References[index].Ref = "refs/heads/main"
		}
		f.addRun(manual, mainProducers[1])
		f.files[testMain+":"+manual.Path] = []byte("approved immutable definition\n")
		f.files[testSource+":"+manual.Path] = f.files[testMain+":"+manual.Path]
		rerun := f.live[100]
		rerun.Attempt, rerun.Conclusion, rerun.StartedAt = 2, conclusion, rerunStart
		f.histories["ci-merge-group.yml"][0] = rerun
		f.live[100], f.attempts[100] = rerun, rerun
		return f
	}
	for name, tc := range map[string]struct {
		conclusion, start string
		want              int64
	}{
		"later failed rerun refuses":     {"failure", "2026-11-01T12:00:00Z", 0},
		"later cancelled rerun refuses":  {"cancelled", "2026-11-01T12:00:00Z", 0},
		"same-second failure is refused": {"failure", "2026-11-01T11:00:00Z", 0},
		"earlier failure stays older":    {"failure", "2026-11-01T10:30:00Z", 200},
		"later success selects rerun":    {"success", "2026-11-01T12:00:00Z", 100},
		"same-second success takes ID":   {"success", "2026-11-01T11:00:00Z", 200},
	} {
		t.Run(name, func(t *testing.T) {
			f := setup(t, tc.conclusion, tc.start)
			for index := range f.jobLists[100] {
				f.jobLists[100][index].Attempt = 2
			}
			got, err := resolveFixture(f, options{Mode: "main", Commit: testSource})
			if tc.want == 0 {
				if err == nil {
					t.Fatalf("selected run %d despite a newer unsuccessful execution", got.RunID)
				}
				return
			}
			if err != nil || got.RunID != tc.want {
				t.Fatalf("selected %d/%v, want %d", got.RunID, err, tc.want)
			}
		})
	}
	for _, startedAt := range []string{"", "yesterday"} {
		f := newFixture(t, "dev", devProducer)
		f.mutateRun(func(r *run) { r.StartedAt = startedAt })
		if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource}); err == nil {
			t.Fatalf("accepted attempt start time %q", startedAt)
		}
	}
}

func TestScheduledMainRunIsQualifyingEvidence(t *testing.T) {
	for conclusion, wantProof := range map[string]bool{"success": true, "failure": false} {
		t.Run(conclusion, func(t *testing.T) {
			f := newFixture(t, "main", mainProducers[1])
			f.mutateMain(func(r *run) { r.Event, r.Conclusion = "schedule", conclusion })
			got, err := resolveFixture(f, options{Mode: "main", Commit: testSource})
			if (err == nil) != wantProof {
				t.Fatalf("scheduled %s: %+v %v", conclusion, got, err)
			}
		})
	}
}

func TestLatestDevDoesNotEnumerateItsEntireLifetimeHistory(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	for id := int64(101); id <= 2201; id++ {
		old := f.live[100]
		old.ID, old.HeadSHA, old.Conclusion = id, fmt.Sprintf("%040x", id), "failure"
		f.histories["ci-dev.yml"] = append(f.histories["ci-dev.yml"], old)
	}
	newest := f.live[100]
	newest.ID = 2202
	f.addRun(newest, devProducer)
	got, err := resolveFixture(f, options{Mode: "dev", Latest: true})
	if err != nil || got.RunID != 2202 || got.Commit != testSource {
		t.Fatalf("large lifetime history hid a recent valid source: %+v %v", got, err)
	}
	for path := range f.reads {
		if strings.Contains(path, "/runs?per_page=100&branch=dev&event=push&page=2") {
			t.Fatal("recent source discovery enumerated unrelated old history")
		}
	}
}

func TestFinalReadbackRefusesChangedProofAndAuthority(t *testing.T) {
	for _, scenario := range []string{"run", "attempt", "jobs", "main", "dev-ancestry", "workflow", "repository"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "dev", devProducer)
			f.override = func(endpoint string, count int) (any, bool) {
				switch {
				case scenario == "run" && endpoint == "repos/example/hikyo/actions/runs/100" && count == 2:
					r := f.live[100]
					r.Conclusion = "failure"
					return r, true
				case scenario == "attempt" && endpoint == "repos/example/hikyo/actions/runs/100/attempts/1" && count == 2:
					r := f.live[100]
					r.Attempt++
					return r, true
				case scenario == "jobs" && strings.Contains(endpoint, "/jobs?") && count == 2:
					return map[string]any{"total_count": 59, "jobs": f.jobLists[100][1:]}, true
				case scenario == "main" && strings.HasSuffix(endpoint, "git/ref/heads/main") && count == 2:
					return map[string]any{"ref": "refs/heads/main", "object": map[string]any{"sha": testDev, "type": "commit"}}, true
				case scenario == "dev-ancestry" && strings.Contains(endpoint, "compare/"+testSource+"..."+testDev) && count == 2:
					return map[string]any{"status": "diverged", "base_commit": map[string]any{"sha": testSource}, "merge_base_commit": map[string]any{"sha": testMain}}, true
				case scenario == "workflow" && strings.HasSuffix(endpoint, "actions/workflows/ci-dev.yml") && count == 2:
					w := f.workflows["ci-dev.yml"]
					w.State = "disabled_manually"
					return w, true
				case scenario == "repository" && endpoint == "repos/example/hikyo" && count == 2:
					r := f.repo
					r.DefaultBranch = "dev"
					return r, true
				}
				return nil, false
			}
			_, err := resolveFixture(f, options{Mode: "dev", Commit: testSource})
			if err == nil {
				t.Fatal("accepted changed final proof")
			}
			// Moved authority is "could not look"; a changed proof is a definite "not green".
			var read readError
			if moved := scenario == "main" || scenario == "repository"; errors.As(err, &read) != moved {
				t.Fatalf("%s: lookup class = %v, want %v (%v)", scenario, !moved, moved, err)
			}
		})
	}
}

func TestCompleteJobPagination(t *testing.T) {
	for _, scenario := range []string{"complete", "missing-page", "duplicate-page", "changed-total"} {
		t.Run(scenario, func(t *testing.T) {
			f := newFixture(t, "dev", devProducer)
			original := f.jobLists[100][0]
			f.jobLists[100] = nil
			for i := 0; i < 201; i++ {
				current := original
				current.ID = int64(i + 1)
				f.jobLists[100] = append(f.jobLists[100], current)
			}
			f.override = func(endpoint string, _ int) (any, bool) {
				if !strings.Contains(endpoint, "/jobs?per_page=100&page=2") {
					return nil, false
				}
				switch scenario {
				case "missing-page":
					return map[string]any{"total_count": 201, "jobs": []job{}}, true
				case "duplicate-page":
					return map[string]any{"total_count": 201, "jobs": f.jobLists[100][:100]}, true
				case "changed-total":
					return map[string]any{"total_count": 101, "jobs": f.jobLists[100][100:200]}, true
				}
				return nil, false
			}
			r := resolver{api: f, repo: f.repo}
			jobs, err := r.jobs(context.Background(), f.live[100])
			if (err == nil) != (scenario == "complete") || (err == nil && len(jobs) != 201) {
				t.Fatalf("wrong pagination disposition: %d %v", len(jobs), err)
			}
		})
	}
}

func TestSyntheticChecksCannotSupplyJobCoverage(t *testing.T) {
	for _, name := range []string{"ci-queue-required", "ci-dev-required"} {
		f := newFixture(t, "main", mainProducers[0])
		j := job{ID: 999999, RunID: 100, Attempt: 1, HeadSHA: testSource, Name: name, Status: "completed", Conclusion: "success"}
		f.jobLists[100] = append(f.jobLists[100], j)
		if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource}); err != nil {
			t.Fatal(err)
		}
		f.jobLists[100] = f.jobLists[100][1:]
		if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource}); err == nil {
			t.Fatal("synthetic record filled a missing native execution")
		}
	}
}

func TestClosedRegistryAndExecutionInventory(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	// A dev push plans no race: the 19 race shards are the only difference from the 55 of main.
	if len(f.jobLists[100]) != 36 {
		t.Fatalf("dev schema must conserve 36 native executions: %d", len(f.jobLists[100]))
	}
	for _, name := range []string{"validation / web (desktop, 4)", "validation / web (mobile, 4)", "validation / isolation shard (2)", "validation / fuzz shard (2)", "validation / floor-bench / measure", "validation / scan-xplat (windows-latest)", "validation / source-artifact-security"} {
		found := false
		for _, current := range f.jobLists[100] {
			found = found || current.Name == name
		}
		if !found {
			t.Fatalf("lost mandatory execution %s", name)
		}
	}
	data := f.files[testMain+":scripts/ci/ci-job-registry.json"]
	if err := validateRegistry(data); err != nil {
		t.Fatal(err)
	}
	var registry map[string]any
	if err := json.Unmarshal(data, &registry); err != nil {
		t.Fatal(err)
	}
	registry["version"] = 3
	changed, _ := json.Marshal(registry, jsonwire.Stable)
	if err := validateRegistry(changed); err == nil {
		t.Fatal("unknown registry schema accepted")
	}
}

func TestStrictProviderJSON(t *testing.T) {
	for _, raw := range []string{`{"id":1,"id":2}`, `{"nested":{"a":1,"a":2}}`, `{} {}`, `{"a":1}junk`, `{"a":[{"x":1,"x":2}]}`} {
		var value any
		if err := decode([]byte(raw), &value); err == nil {
			t.Fatalf("accepted ambiguous JSON %s", raw)
		}
	}
	var value any
	if err := decode([]byte(`{"id":1,"nested":{"a":[1,2]}}`), &value); err != nil {
		t.Fatal(err)
	}
}

func TestCommandRejectsInvalidSelectorsBeforeProviderAccess(t *testing.T) {
	// A provider call would fail too, so make any such call visible.
	dir := t.TempDir()
	called := filepath.Join(dir, "called")
	stub := "#!/bin/sh\n: >\"" + called + "\"\nexit 1\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(stub), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_BIN", filepath.Join(dir, "gh"))
	t.Cleanup(func() {
		if _, err := os.Stat(called); err == nil {
			t.Fatal("invalid selectors reached the provider")
		}
	})
	for _, args := range [][]string{
		{}, {"--repository", "../bad", "--mode", "dev", "--latest"},
		{"--repository", "./bad", "--mode", "dev", "--latest"},
		{"--repository", "bad/..", "--mode", "dev", "--latest"},
		{"--repository", "bad/.", "--mode", "dev", "--latest"},
		{"--repository", "example/hikyo", "--mode", "main", "--latest"},
		{"--repository", "example/hikyo", "--mode", "macos", "--latest"},
		{"--repository", "example/hikyo", "--mode", "macos", "--commit", "main"},
		{"--repository", "example/hikyo", "--mode", "dev", "--latest", "--commit", testSource},
		{"--repository", "example/hikyo", "--mode", "dev", "--commit", "dev"},
		{"--repository", "example/hikyo", "--mode", "dev", "--latest", "--authority-commit", "main"},
	} {
		if err := execute(context.Background(), args, os.Stdout, nil); err == nil {
			t.Fatalf("accepted invalid selectors %v", args)
		}
	}
}

// A caller that runs the proof through "go run" cannot see its exit status, so a
// failed GitHub read is reported through the --failure-class file instead of text.
func TestFailedReadIsClassifiedForTheCaller(t *testing.T) {
	dir := t.TempDir()
	stub := filepath.Join(dir, "gh")
	if err := os.WriteFile(stub, []byte("#!/bin/sh\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_BIN", stub)
	class := filepath.Join(dir, "class")
	args := []string{"--repository", "example/hikyo", "--mode", "main", "--commit", testSource, "--failure-class", class}
	if err := execute(context.Background(), args, os.Stdout, nil); err == nil {
		t.Fatal("an unreadable GitHub answer was accepted")
	}
	if got, err := os.ReadFile(class); err != nil || string(got) != "lookup\n" {
		t.Fatalf("a failed read must be classified as a lookup failure: %q %v", got, err)
	}
	// A readable answer that holds no proof is a definite "not green", a different class.
	empty := filepath.Join(dir, "gh-empty")
	if err := os.WriteFile(empty, []byte("#!/bin/sh\necho '{}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GH_BIN", empty)
	verdict := filepath.Join(dir, "verdict")
	args = []string{"--repository", "example/hikyo", "--mode", "main", "--commit", testSource, "--failure-class", verdict}
	if err := execute(context.Background(), args, os.Stdout, nil); err == nil {
		t.Fatal("an answer without a proof was accepted")
	}
	if got, err := os.ReadFile(verdict); err != nil || string(got) != "not-green\n" {
		t.Fatalf("a definite refusal must be classified not-green: %q %v", got, err)
	}
	// A rule that says no (here: invalid selectors) is not a lookup failure.
	other := filepath.Join(dir, "other")
	bad := []string{"--repository", "example/hikyo", "--mode", "main", "--commit", "main", "--failure-class", other}
	if err := execute(context.Background(), bad, os.Stdout, nil); err == nil {
		t.Fatal("invalid selectors were accepted")
	}
	if _, err := os.Stat(other); err == nil {
		t.Fatal("a refusal that never read GitHub must not be classified as a failed read")
	}
}

// failingRead fails one chosen read of a fixture with a read error, as a flaky GitHub would.
type failingRead struct {
	inner    reader
	endpoint string
	nth      int
	seen     int
}

func (f *failingRead) read(ctx context.Context, endpoint string, target any) error {
	if strings.HasSuffix(endpoint, f.endpoint) {
		f.seen++
		if f.seen == f.nth {
			return readError{errors.New("flaky GitHub")}
		}
	}
	return f.inner.read(ctx, endpoint, target)
}

// A read that fails while the proof is re-checked is "could not look", never "not green".
func TestFailedRereadsAreLookupFailures(t *testing.T) {
	queue := func(t *testing.T) *fixture { return newFixture(t, "main", mainProducers[0]) }
	promotion := func(t *testing.T) *fixture {
		f := newPromotionFixture(t)
		f.main = testSource
		return f
	}
	for _, tt := range []struct {
		name, endpoint, authority string
		fixture                   func(*testing.T) *fixture
	}{
		{"queue run", "actions/workflows/ci-merge-group.yml", testMain, queue},
		{"main head", "git/ref/heads/main", testMain, queue},
		{"narrowed promotion's queue run", "actions/workflows/ci-merge-group.yml", testSource, promotion},
		{"narrowed promotion's dev run", "actions/workflows/ci-dev.yml", testSource, promotion},
	} {
		t.Run(tt.name, func(t *testing.T) {
			counter := &failingRead{inner: tt.fixture(t), endpoint: tt.endpoint}
			if _, err := (&resolver{api: counter, requested: "example/hikyo"}).resolve(context.Background(), options{Mode: "main", Commit: testSource, Authority: tt.authority, Repository: "example/hikyo"}); err != nil {
				t.Fatal(err)
			}
			// The last read of that endpoint is the final re-selection or the final main-head check.
			last := counter.seen
			if last < 2 {
				t.Fatalf("%s is read %d times; the final re-check is not exercised", tt.endpoint, last)
			}
			failing := &failingRead{inner: tt.fixture(t), endpoint: tt.endpoint, nth: last}
			class := filepath.Join(t.TempDir(), "class")
			args := []string{"--repository", "example/hikyo", "--mode", "main", "--commit", testSource, "--authority-commit", tt.authority, "--failure-class", class}
			if err := execute(context.Background(), args, os.Stdout, failing); err == nil {
				t.Fatal("a failed final read was accepted")
			}
			if got, err := os.ReadFile(class); err != nil || string(got) != "lookup\n" {
				t.Fatalf("a failed final read must be classified as a lookup failure: %q %v", got, err)
			}
		})
	}
}

type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

// Once the proof has passed, a failure to write its receipt or outputs says nothing about the commit.
func TestOutputFailuresAfterAPassingProofAreLookupFailures(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "no-such-directory", "out")
	for name, extra := range map[string][]string{
		"receipt":       {"--output", missing},
		"github output": {"--github-output", missing},
		"stdout":        nil,
	} {
		class := filepath.Join(t.TempDir(), "class")
		args := append([]string{"--repository", "example/hikyo", "--mode", "main", "--commit", testSource, "--authority-commit", testMain, "--failure-class", class}, extra...)
		var stdout io.Writer = io.Discard
		if name == "stdout" {
			stdout = failingWriter{}
		}
		if err := execute(context.Background(), args, stdout, newFixture(t, "main", mainProducers[0])); err == nil {
			t.Fatalf("%s: a failed write was accepted", name)
		}
		if got, err := os.ReadFile(class); err != nil || string(got) != "lookup\n" {
			t.Fatalf("%s: a failed write after a passing proof must be classified as a lookup failure: %q %v", name, got, err)
		}
	}
	// The same arguments with working outputs pass and classify nothing.
	class := filepath.Join(t.TempDir(), "class")
	args := []string{"--repository", "example/hikyo", "--mode", "main", "--commit", testSource, "--authority-commit", testMain, "--failure-class", class}
	if err := execute(context.Background(), args, io.Discard, newFixture(t, "main", mainProducers[0])); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(class); err == nil {
		t.Fatal("a passing proof must classify nothing")
	}
}

func TestReceiptContainsOnlyStableExactIdentity(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	a, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain})
	if err != nil {
		t.Fatal(err)
	}
	b, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain})
	if err != nil || !reflect.DeepEqual(a, b) {
		t.Fatalf("proof identity is nondeterministic: %+v %+v %v", a, b, err)
	}
}

// The closed shard inventory must follow the workflow planner counts; a count
// change that misses inventory.go would otherwise fail only post-merge proof.
func TestShardInventoryMatchesWorkflowPlanner(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("..", "..", "..", ".github/workflows/ci.yml"))
	if err != nil {
		t.Fatal(err)
	}
	count := func(name string) int {
		m := regexp.MustCompile(`(?m)^\s*`+name+`=([0-9]+)$`).FindAllSubmatch(data, -1)
		if len(m) != 1 {
			t.Fatalf("ci.yml must assign %s exactly once, found %d", name, len(m))
		}
		n, err := strconv.Atoi(string(m[0][1]))
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	want := map[string]int{"isolation shard (": count("shard_count"), "fuzz shard (": count("shard_count"), "race shard (": count("race_count")}
	got := map[string]int{}
	for name := range expectedJobs(selectedRun{}) {
		for family := range want {
			if strings.HasPrefix(name, "validation / "+family) {
				got[family]++
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("source-proof shard inventory %v differs from ci.yml planner counts %v", got, want)
	}
}

func TestCandidateIsNeverProof(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	f.dev = testSource
	args := []string{"--repository", f.repo.FullName, "--mode", "dev", "--candidate-only", "--commit", testSource, "--authority-commit", testMain}
	var output strings.Builder
	check := func(want bool, extra ...string) {
		t.Helper()
		err := execute(context.Background(), append(args, extra...), &output, f)
		if (err == nil) != want || output.Len() != 0 {
			t.Fatalf("eligibility=%v output=%q error=%v", want, output.String(), err)
		}
	}
	check(true)
	check(false, "--output", filepath.Join(t.TempDir(), "receipt"))
	f.dev = testDev
	check(false)
	f.dev = testSource
	f.files[testSource+":.github/workflows/ci.yml"] = []byte("changed")
	check(false)
}

// A queue producer proves the serial core and kind jobs per lane; every other
// producer proves the single unsplit job.
func TestExpectedJobsSplitLanesOnlyForTheQueueProducer(t *testing.T) {
	lanes := map[string][]string{"test_core_serial": {"app", "packaged", "lint"}, "k8s-e2e": {"operator", "chart", "replacements"}}
	for _, queue := range []bool{false, true} {
		wanted := expectedJobs(selectedRun{producer: producer{Queue: queue}})
		for job, names := range lanes {
			_, whole := wanted["validation / "+job]
			if whole == queue {
				t.Fatalf("queue=%v: unsplit %s present=%v", queue, job, whole)
			}
			for _, lane := range names {
				expected, split := wanted["validation / "+job+" ("+lane+")"]
				if split != queue || (queue && len(expected.Steps) == 0) {
					t.Fatalf("queue=%v: lane %s of %s present=%v steps=%v", queue, lane, job, split, expected.Steps)
				}
			}
		}
		if _, proof := wanted["merge-group-proof"]; proof != queue {
			t.Fatalf("queue=%v: merge-group-proof present=%v", queue, proof)
		}
	}
}

func raceShardNames(jobs []job) []string {
	var names []string
	for _, current := range jobs {
		if strings.Contains(current.Name, "race shard (") {
			names = append(names, current.Name)
		}
	}
	return names
}

// Only the dev-push producer drops race: the queue, ci-main and the legacy main run keep all 19.
func TestRaceShardsAreDemandedOutsideDevPushes(t *testing.T) {
	for _, p := range mainProducers {
		t.Run(p.Name, func(t *testing.T) {
			f := newFixture(t, "main", p)
			if got := len(raceShardNames(f.jobLists[100])); got != 19 {
				t.Fatalf("%s must expect 19 race shards, has %d", p.Name, got)
			}
			if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testMain}); err != nil {
				t.Fatal(err)
			}
			for index, current := range f.jobLists[100] {
				if current.Name == "validation / race shard (7)" || current.Name == "race shard (7)" {
					f.jobLists[100] = append(f.jobLists[100][:index:index], f.jobLists[100][index+1:]...)
					break
				}
			}
			if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testMain}); err == nil {
				t.Fatal("main proof accepted a missing race shard")
			}
		})
	}
	f := newFixture(t, "main", mainProducers[0])
	for index, current := range f.jobLists[100] {
		if current.Name == "validation / race shard (3)" {
			f.jobLists[100][index].Conclusion = "skipped"
		}
	}
	if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testMain}); err == nil {
		t.Fatal("main proof accepted a skipped race shard")
	}
}

func TestDevProofExpectsNoRaceShards(t *testing.T) {
	f := newFixture(t, "dev", devProducer)
	if got := raceShardNames(f.jobLists[100]); len(got) != 0 {
		t.Fatalf("dev must not expect race shards: %v", got)
	}
	if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain}); err != nil {
		t.Fatal(err)
	}
	skipped := job{ID: 998, RunID: 100, Attempt: 1, HeadSHA: testSource, Name: "validation / race shard (${{ matrix.shard }})", Status: "completed", Conclusion: "skipped"}
	f.jobLists[100] = append(f.jobLists[100], skipped)
	if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain}); err != nil {
		t.Fatalf("a skipped race matrix must not block dev proof: %v", err)
	}
	second := skipped
	second.ID = 997
	f.jobLists[100] = append(f.jobLists[100], second)
	if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain}); err == nil {
		t.Fatal("dev proof accepted two skipped race matrices")
	}
	f.jobLists[100] = f.jobLists[100][:len(f.jobLists[100])-1]
	executed := skipped
	executed.ID, executed.Name, executed.Conclusion, executed.RunnerName = 999, "validation / race shard (0)", "success", "GitHub Actions fixture"
	executed.StartedAt, executed.CompletedAt = "2026-11-01T00:00:00Z", "2026-11-01T00:01:00Z"
	f.jobLists[100] = append(f.jobLists[100][:len(f.jobLists[100])-1], executed)
	if _, err := resolveFixture(f, options{Mode: "dev", Commit: testSource, Authority: testMain}); err == nil {
		t.Fatal("dev proof accepted an executed race shard it did not plan")
	}
}

// A queue run whose race shards cover internal/app may drop both non-race app
// lanes and skip test_core's pool step (ci-coverage-cuts, cut 2). Half of that
// shape, or the shape outside the queue, stays incomplete.
func TestRaceCoveredQueueShape(t *testing.T) {
	const pool = "Test all packages except the sharded isolation suite"
	reduce := func(jobs []job, drop map[string]bool, skipPool bool) []job {
		var kept []job
		for _, current := range jobs {
			name := strings.TrimPrefix(current.Name, "validation / ")
			if drop[name] {
				continue
			}
			if skipPool && name == "test_core" {
				steps := slices.Clone(current.Steps)
				for i := range steps {
					if steps[i].Name == pool {
						steps[i].Conclusion = "skipped"
					}
				}
				current.Steps = steps
			}
			kept = append(kept, current)
		}
		return kept
	}
	both := map[string]bool{"test_core_serial (app)": true, "test_core_serial (packaged)": true, "test_core_serial": true}
	for _, tt := range []struct {
		name     string
		producer producer
		drop     map[string]bool
		skipPool bool
		accept   bool
	}{
		{name: "legacy queue shape", producer: mainProducers[0], accept: true},
		{name: "race-covered queue shape", producer: mainProducers[0], drop: both, skipPool: true, accept: true},
		{name: "race-covered queue that still ran the pool", producer: mainProducers[0], drop: both, accept: true},
		{name: "queue without the app lane only", producer: mainProducers[0], drop: map[string]bool{"test_core_serial (app)": true}, skipPool: true},
		{name: "queue without the packaged lane only", producer: mainProducers[0], drop: map[string]bool{"test_core_serial (packaged)": true}, skipPool: true},
		{name: "queue with app lanes but a skipped pool", producer: mainProducers[0], skipPool: true},
		{name: "queue without the lint lane", producer: mainProducers[0], drop: map[string]bool{"test_core_serial (app)": true, "test_core_serial (packaged)": true, "test_core_serial (lint)": true}, skipPool: true},
		{name: "weekly main run with a skipped pool", producer: mainProducers[1], skipPool: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newFixture(t, "main", tt.producer)
			f.jobLists[100] = reduce(f.jobLists[100], tt.drop, tt.skipPool)
			_, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testMain})
			if (err == nil) != tt.accept {
				t.Fatalf("accept=%v, got error %v", tt.accept, err)
			}
		})
	}
}

// Merge groups stop measuring the floor (ci-coverage-cuts, cut 3). A queue run
// may omit floor-bench; every other producer still has to prove it.
func TestFloorBenchOffQueueShape(t *testing.T) {
	for _, tt := range []struct {
		name     string
		producer producer
		drop     bool
		// placeholders are the skipped caller records GitHub lists for the
		// reusable workflow; executed marks one that claims a runner.
		placeholders int
		executed     bool
		accept       bool
	}{
		{name: "queue that measured the floor", producer: mainProducers[0], accept: true},
		{name: "queue without floor-bench", producer: mainProducers[0], drop: true, accept: true},
		{name: "queue with the skipped caller record", producer: mainProducers[0], drop: true, placeholders: 1, accept: true},
		{name: "queue with two skipped caller records", producer: mainProducers[0], drop: true, placeholders: 2},
		{name: "queue whose caller record ran on a runner", producer: mainProducers[0], drop: true, placeholders: 1, executed: true},
		{name: "queue that measured and has a caller record", producer: mainProducers[0], placeholders: 1},
		{name: "weekly main run with only the skipped caller record", producer: mainProducers[1], drop: true, placeholders: 1},
		{name: "weekly main run without floor-bench", producer: mainProducers[1], drop: true},
		{name: "weekly main run that measured the floor", producer: mainProducers[1], accept: true},
		{name: "dev push that measured the floor", producer: devProducer, accept: true},
		{name: "dev push without floor-bench", producer: devProducer, drop: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			mode := "main"
			if tt.producer.Dev {
				mode = "dev"
			}
			f := newFixture(t, mode, tt.producer)
			if tt.drop {
				f.jobLists[100] = slices.DeleteFunc(f.jobLists[100], func(current job) bool {
					return strings.HasSuffix(current.Name, "floor-bench / measure")
				})
			}
			for i := range tt.placeholders {
				// The same run identity as every other record, nothing executed.
				record := f.jobLists[100][0]
				record.ID, record.Name, record.Conclusion, record.RunnerName, record.Steps = 990+int64(i), "validation / floor-bench", "skipped", "", nil
				if tt.executed {
					record.RunnerName = "GitHub Actions 1"
				}
				f.jobLists[100] = append(f.jobLists[100], record)
			}
			opt := options{Mode: "main", Commit: testSource, Authority: testMain}
			if tt.producer.Dev {
				f.dev = testSource
				opt = options{Mode: "dev", Commit: testSource, Authority: testMain}
			}
			_, err := resolveFixture(f, opt)
			if (err == nil) != tt.accept {
				t.Fatalf("accept=%v, got error %v", tt.accept, err)
			}
		})
	}
}

// macOS left ci.yml for macos-scan.yml (ci-coverage-cuts, cut 5). A run without the leg is
// complete; a run that has it still needs it to have passed.
func TestMacOSLegShapes(t *testing.T) {
	for _, p := range append(append([]producer{}, mainProducers...), devProducer) {
		for name, tt := range map[string]struct {
			mutate func(*job) // nil removes the leg
			accept bool
		}{
			"passed leg":    {func(*job) {}, true},
			"no leg":        {nil, true},
			"failed leg":    {func(j *job) { j.Conclusion = "failure" }, false},
			"cancelled leg": {func(j *job) { j.Conclusion = "cancelled" }, false},
			"skipped leg":   {func(j *job) { j.Conclusion = "skipped" }, false},
			"leg that never got a runner": {func(j *job) {
				j.Conclusion, j.RunnerName, j.Steps = "cancelled", "", nil
			}, false},
			"leg without its tests": {func(j *job) { j.Steps = j.Steps[:1] }, false},
		} {
			t.Run(p.Name+"/"+name, func(t *testing.T) {
				mode := "main"
				if p.Dev {
					mode = "dev"
				}
				f := newFixture(t, mode, p)
				leg := slices.IndexFunc(f.jobLists[100], func(j job) bool { return strings.HasSuffix(j.Name, "scan-xplat (macos-latest)") })
				if leg < 0 {
					t.Fatal("the older shape lost its macOS leg")
				}
				if tt.mutate == nil {
					f.jobLists[100] = slices.Delete(f.jobLists[100], leg, leg+1)
				} else {
					tt.mutate(&f.jobLists[100][leg])
				}
				if _, err := resolveFixture(f, options{Mode: mode, Commit: testSource, Authority: testMain}); (err == nil) != tt.accept {
					t.Fatalf("accept=%v, got error %v", tt.accept, err)
				}
			})
		}
	}
	// The Windows leg stays required in every shape.
	f := newFixture(t, "main", mainProducers[0])
	f.jobLists[100] = slices.DeleteFunc(f.jobLists[100], func(j job) bool { return strings.Contains(j.Name, "scan-xplat") })
	if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testMain}); err == nil {
		t.Fatal("a run without the Windows leg was accepted")
	}
}

const macOSPath = ".github/workflows/macos-scan.yml"

// newMacOSFixture holds one passed macOS run of testSource. It ran main's definition, so its
// own head is main's, and only its name carries the commit it tested.
func newMacOSFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, "main", mainProducers[0])
	p := macOSProducer(testSource)
	f.workflows[p.File] = workflow{ID: 90, Path: macOSPath, Name: p.Name, State: "active"}
	f.addMacOSRun(500, "2026-11-01T10:00:00Z", testSource)
	f.files[testMain+":"+macOSPath] = []byte("approved macOS definition\n")
	return f
}

func (f *fixture) addMacOSRun(id int64, started, commit string) {
	f.addRun(run{ID: id, Attempt: 1, WorkflowID: 90, Name: "macos-scan " + commit, Path: macOSPath, StartedAt: started,
		Event: "workflow_dispatch", HeadSHA: testMain, HeadBranch: "main",
		Status: "completed", Conclusion: "success", Repository: f.repo, HeadRepository: f.repo}, macOSProducer(commit))
}

func (f *fixture) mutateMacOS(mut func(*run)) {
	history := f.histories["macos-scan.yml"]
	r := history[len(history)-1]
	mut(&r)
	history[len(history)-1] = r
	f.live[r.ID], f.attempts[r.ID] = r, r
}

func TestMacOSRunProvesExactlyItsCommit(t *testing.T) {
	for name, mutate := range map[string]func(*fixture){
		"dispatched run": func(*fixture) {},
		"daily run beside its other jobs": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Event = "schedule" })
			for i, name := range []string{"dispatch-dev", "report"} {
				other := f.jobLists[500][0]
				other.ID, other.Name, other.Steps = 9000+int64(i), name, nil
				f.jobLists[500] = append(f.jobLists[500], other)
			}
		},
		"runs of other commits, even malformed ones": func(f *fixture) {
			f.addMacOSRun(501, "2026-11-01T11:00:00Z", testDev)
			f.addMacOSRun(502, "2026-11-01T12:00:00Z", "main")
			f.mutateMacOS(func(r *run) { r.Conclusion = "failure" })
		},
		// Anyone can open a pull request from a fork's main branch that runs its own copy of the file.
		"foreign pull request run beside it": func(f *fixture) {
			f.addMacOSRun(501, "2026-11-01T11:00:00Z", testSource)
			f.mutateMacOS(func(r *run) {
				r.Event, r.Conclusion, r.HeadSHA = "pull_request", "action_required", testDev
				r.HeadRepository = repository{ID: 999, FullName: "someone/hikyo", Fork: true}
			})
		},
		"validation graph changed on main since": func(f *fixture) {
			f.files[testMain+":.github/workflows/ci.yml"] = []byte("newer graph\n")
			f.mutateMacOS(func(r *run) { r.HeadSHA = testDev })
			for i := range f.jobLists[500] {
				f.jobLists[500][i].HeadSHA = testDev
			}
			f.files[testDev+":"+macOSPath] = f.files[testMain+":"+macOSPath]
		},
		"pass after a cancelled run": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Conclusion = "cancelled" })
			f.addMacOSRun(501, "2026-11-01T11:00:00Z", testSource)
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			mutate(f)
			got, err := resolveFixture(f, options{Mode: "macos", Commit: testSource})
			if err != nil {
				t.Fatal(err)
			}
			if got.Commit != testSource || got.WorkflowPath != macOSPath || got.AuthorityCommit != testMain {
				t.Fatalf("the proof does not name the tested commit: %+v", got)
			}
			for path := range f.reads {
				if strings.Contains(path, "macos-scan.yml/runs?") && !strings.Contains(path, "&created=%3E%3D") {
					t.Fatalf("the listing over all commits is not bounded: %s", path)
				}
			}
		})
	}
}

// Each case is a reason to refuse a stable release. All of them are definite verdicts, so the
// release scripts print the dispatch command instead of "could not read GitHub".
func TestMacOSRunRefusals(t *testing.T) {
	cases := map[string]func(*fixture){
		"no run at all":                func(f *fixture) { f.histories["macos-scan.yml"] = []run{} },
		"run of another commit":        func(f *fixture) { f.mutateMacOS(func(r *run) { r.Name = "macos-scan " + testMain }) },
		"run named without its commit": func(f *fixture) { f.mutateMacOS(func(r *run) { r.Name = "macos-scan" }) },
		"failed run":                   func(f *fixture) { f.mutateMacOS(func(r *run) { r.Conclusion = "failure" }) },
		"cancelled run":                func(f *fixture) { f.mutateMacOS(func(r *run) { r.Conclusion = "cancelled" }) },
		"unfinished run":               func(f *fixture) { f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "in_progress", "" }) },
		"newer run without a pass": func(f *fixture) {
			f.addMacOSRun(501, "2026-11-01T11:00:00Z", testSource)
			f.mutateMacOS(func(r *run) { r.Conclusion = "cancelled" })
		},
		"newer failed attempt": func(f *fixture) {
			r := f.live[500]
			r.Attempt, r.Conclusion = 2, "failure"
			f.live[500], f.attempts[500] = r, r
		},
		"commit that is not on main": func(f *fixture) { f.denyAncestry[testSource+"..."+testMain] = true },
		// Trusted workflow file.
		"same names in another workflow file": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Path, r.WorkflowID = ".github/workflows/fake.yml", 91 })
		},
		"unapproved definition": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.HeadSHA = testDev })
			for i := range f.jobLists[500] {
				f.jobLists[500][i].HeadSHA = testDev
			}
			f.files[testDev+":"+macOSPath] = []byte("no tests\n")
		},
		"definition outside main's history": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.HeadSHA = testDev })
			for i := range f.jobLists[500] {
				f.jobLists[500][i].HeadSHA = testDev
			}
			f.files[testDev+":"+macOSPath] = f.files[testMain+":"+macOSPath]
			f.denyAncestry[testDev+"..."+testMain] = true
		},
		"disabled workflow": func(f *fixture) {
			w := f.workflows["macos-scan.yml"]
			w.State = "disabled_manually"
			f.workflows["macos-scan.yml"] = w
		},
		// Event, branch and repository.
		"pull request run":          func(f *fixture) { f.mutateMacOS(func(r *run) { r.Event = "pull_request" }) },
		"push run":                  func(f *fixture) { f.mutateMacOS(func(r *run) { r.Event = "push" }) },
		"run on dev":                func(f *fixture) { f.mutateMacOS(func(r *run) { r.HeadBranch = "dev" }) },
		"run from a fork":           func(f *fixture) { f.mutateMacOS(func(r *run) { r.HeadRepository.Fork = true }) },
		"run in another repository": func(f *fixture) { f.mutateMacOS(func(r *run) { r.Repository.ID++ }) },
		// Execution.
		"scan never got a runner": func(f *fixture) { f.jobLists[500][0].RunnerName = "" },
		"scan skipped":            func(f *fixture) { f.jobLists[500][0].Conclusion = "skipped" },
		"scan missing":            func(f *fixture) { f.jobLists[500] = []job{} },
		"scanner tests skipped":   func(f *fixture) { f.jobLists[500][0].Steps[0].Conclusion = "skipped" },
		"file synchronization tests missing": func(f *fixture) {
			f.jobLists[500][0].Steps = f.jobLists[500][0].Steps[:1]
		},
		"unexpected job": func(f *fixture) {
			extra := f.jobLists[500][0]
			extra.ID, extra.Name = 9000, "scan (2)"
			f.jobLists[500] = append(f.jobLists[500], extra)
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			mutate(f)
			class := filepath.Join(t.TempDir(), "class")
			err := execute(context.Background(), []string{"--repository", f.repo.FullName, "--mode", "macos", "--commit", testSource, "--failure-class", class}, io.Discard, f)
			if err == nil {
				t.Fatal("the release was not refused")
			}
			if got, _ := os.ReadFile(class); string(got) != "not-green\n" {
				t.Fatalf("class %q, want a definite refusal: %v", got, err)
			}
		})
	}
	// A run that turns red while it is being verified.
	f := newMacOSFixture(t)
	f.override = func(endpoint string, read int) (any, bool) {
		if strings.HasSuffix(endpoint, "/attempts/1/jobs?per_page=100&page=1") && strings.Contains(endpoint, "/runs/500/") && read == 1 {
			f.addMacOSRun(501, "2026-11-01T11:00:00Z", testSource)
			f.mutateMacOS(func(r *run) { r.Conclusion = "failure" })
		}
		return nil, false
	}
	if _, err := resolveFixture(f, options{Mode: "macos", Commit: testSource}); err == nil {
		t.Fatal("a newer failure during verification was missed")
	}
	// A macOS run must not stand in for full CI proof.
	f = newMacOSFixture(t)
	f.histories["ci-merge-group.yml"] = []run{}
	if _, err := resolveFixture(f, options{Mode: "main", Commit: testSource}); err == nil {
		t.Fatal("a macOS run was accepted as full source proof")
	}
}

const testPromoted = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// newPromotionFixture is a landed nightly promotion: queue run 100 kept race,
// supply-chain-checks and web-go, and dev push run 200 proved the rest of the
// same tree.
func newPromotionFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t, "main", mainProducers[0])
	// Written out, not taken from the inventory under test.
	names := []string{"validation / changes", "validation / preflight", "validation / supply-chain-checks",
		"validation / app-build", "validation / web-go", "validation / source-artifact-security",
		"validation / analysis_shards", "validation / ci-required", "merge-group-proof"}
	for shard := range 19 {
		names = append(names, fmt.Sprintf("validation / race shard (%d)", shard))
	}
	kept := []job{}
	for _, current := range f.jobLists[100] {
		if !slices.Contains(names, current.Name) {
			continue
		}
		switch current.Name {
		case "validation / preflight":
			for index := range current.Steps {
				if current.Steps[index].Name != "Validate the immutable caller revision" {
					current.Steps[index].Conclusion = "skipped"
				}
			}
		case "validation / supply-chain-checks":
			origins := current.Steps[0]
			origins.Name, origins.Number = moduleOriginsStep, len(current.Steps)+1
			current.Steps = append(current.Steps, origins)
		}
		kept = append(kept, current)
	}
	for index, name := range []string{"test_core", "lint", "floor-bench", "isolation shard (${{ matrix.shard }})"} {
		kept = append(kept, job{ID: 900 + int64(index), RunID: 100, Attempt: 1, HeadSHA: testSource, Name: "validation / " + name, Status: "completed", Conclusion: "skipped"})
	}
	f.jobLists[100] = kept
	f.commits = map[string]commit{
		testSource:   {SHA: testSource, Tree: object{strings.Repeat("1", 40)}, Parents: []object{{testMain}, {testPromoted}}},
		testPromoted: {SHA: testPromoted, Tree: object{strings.Repeat("1", 40)}, Parents: []object{{testDev}}},
	}
	dev := newFixture(t, "dev", devProducer).live[100]
	dev.ID, dev.HeadSHA = 200, testPromoted
	for index := range dev.References {
		dev.References[index].Path = strings.Replace(dev.References[index].Path, testSource, testPromoted, 1)
		dev.References[index].SHA = testPromoted
	}
	f.addRun(dev, devProducer)
	for key, data := range f.files {
		f.files[testPromoted+strings.TrimPrefix(strings.TrimPrefix(key, testMain), testSource)] = data
	}
	for _, sha := range []string{testMain, testPromoted} {
		f.files[sha+":.github/workflows/ci-dev.yml"] = []byte("approved dev caller\n")
	}
	return f
}

// A narrowed promotion is half a proof (ci-coverage-cuts, cut 7). It counts only
// with the complete dev push run of the identical tree under the queue base's
// definitions; any gap on either side leaves the landed commit unproved.
func TestNarrowedPromotionNeedsTheDevRunOfTheSameTree(t *testing.T) {
	dropJob := func(f *fixture, id int64, name string) {
		f.jobLists[id] = slices.DeleteFunc(f.jobLists[id], func(current job) bool { return current.Name == name })
	}
	editJob := func(f *fixture, id int64, name string, edit func(*job)) {
		for index := range f.jobLists[id] {
			if f.jobLists[id][index].Name == name {
				edit(&f.jobLists[id][index])
				return
			}
		}
		t.Fatalf("fixture lost job %q", name)
	}
	devRun := func(f *fixture, edit func(*run)) {
		r := f.live[200]
		edit(&r)
		f.histories["ci-dev.yml"] = []run{r}
		f.live[200], f.attempts[200] = r, r
	}
	skip := func(current *job) { current.Conclusion, current.RunnerName, current.Steps = "skipped", "", nil }
	resolve := func(f *fixture) (proof, error) {
		// Nightly and stable name the landed commit itself as the authority.
		f.main = testSource
		return resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testSource})
	}
	got, err := resolve(newPromotionFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != 100 || got.DevCommit != testPromoted || got.DevRunID != 200 || got.DevRunAttempt != 1 {
		t.Fatalf("receipt does not name both runs: %+v", got)
	}
	for name, mutate := range map[string]func(*fixture){
		"tree differs": func(f *fixture) {
			c := f.commits[testPromoted]
			c.Tree.SHA = strings.Repeat("2", 40)
			f.commits[testPromoted] = c
		},
		"first parent is not the queue base": func(f *fixture) {
			c := f.commits[testSource]
			c.Parents = []object{{testDev}, {testPromoted}}
			f.commits[testSource] = c
		},
		"more than one pull request": func(f *fixture) {
			c := f.commits[testSource]
			c.Parents = append(c.Parents, object{testDev})
			f.commits[testSource] = c
		},
		"no dev run":           func(f *fixture) { f.histories["ci-dev.yml"] = nil },
		"dev run failed":       func(f *fixture) { devRun(f, func(r *run) { r.Conclusion = "failure" }) },
		"dev run from a PR":    func(f *fixture) { devRun(f, func(r *run) { r.Event = "pull_request" }) },
		"dev run on a branch":  func(f *fixture) { devRun(f, func(r *run) { r.HeadBranch = "feature" }) },
		"dev run of a fork":    func(f *fixture) { devRun(f, func(r *run) { r.HeadRepository.ID++ }) },
		"promoted not on dev":  func(f *fixture) { f.denyAncestry[testPromoted+"..."+testDev] = true },
		"dev job failed":       func(f *fixture) { editJob(f, 200, "validation / test_core", func(j *job) { j.Conclusion = "failure" }) },
		"dev job skipped":      func(f *fixture) { editJob(f, 200, "validation / test_core", skip) },
		"dev job missing":      func(f *fixture) { dropJob(f, 200, "validation / web-go") },
		"base graph differs":   func(f *fixture) { f.files[testMain+":.github/workflows/ci.yml"] = []byte("older graph") },
		"base planner differs": func(f *fixture) { f.files[testMain+":scripts/ci/plan-merge-group.sh"] = []byte("older planner") },
		"queue caller differs": func(f *fixture) { f.files[testMain+":.github/workflows/ci-merge-group.yml"] = []byte("older caller") },
		"dev caller differs":   func(f *fixture) { f.files[testMain+":.github/workflows/ci-dev.yml"] = []byte("older caller") },
		"race shard skipped":   func(f *fixture) { editJob(f, 100, "validation / race shard (3)", skip) },
		"race shard missing":   func(f *fixture) { dropJob(f, 100, "validation / race shard (3)") },
		"supply chain skipped": func(f *fixture) { editJob(f, 100, "validation / supply-chain-checks", skip) },
		"vulnerability scan skipped": func(f *fixture) {
			editJob(f, 100, "validation / web-go", func(j *job) {
				for index := range j.Steps {
					if strings.HasPrefix(j.Steps[index].Name, "govulncheck") {
						j.Steps[index].Conclusion = "skipped"
					}
				}
			})
		},
		"web-go skipped": func(f *fixture) { editJob(f, 100, "validation / web-go", skip) },
		"gate missing":   func(f *fixture) { dropJob(f, 100, "validation / ci-required") },
		"skipped job repeated": func(f *fixture) {
			editJob(f, 100, "validation / lint", func(j *job) { j.Name = "validation / test_core" })
		},
		"skipped job was run": func(f *fixture) {
			editJob(f, 100, "validation / lint", func(j *job) { j.RunnerName = "GitHub Actions fixture" })
		},
		"unplanned job was run": func(f *fixture) { editJob(f, 100, "validation / lint", func(j *job) { j.Conclusion = "success" }) },
		"module origins not run": func(f *fixture) {
			editJob(f, 100, "validation / supply-chain-checks", func(j *job) { j.Steps[len(j.Steps)-1].Conclusion = "skipped" })
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromotionFixture(t)
			mutate(f)
			if got, err := resolve(f); err == nil {
				t.Fatalf("accepted a narrowed promotion without its other half: %+v", got)
			}
		})
	}
}

// A promotion that lost its last race shard is not a narrowed race, which may have
// fewer. The resolver would also miss the base's runs, so ask the inventory itself.
func TestNarrowedPromotionNeedsTheLastRaceShard(t *testing.T) {
	f := newPromotionFixture(t)
	selected := selectedRun{run: f.live[100], producer: mainProducers[0]}
	if err := validateJobs(selected, f.jobLists[100]); err != nil {
		t.Fatal(err)
	}
	last := fmt.Sprintf("validation / race shard (%d)", raceShards-1)
	jobs := slices.DeleteFunc(slices.Clone(f.jobLists[100]), func(current job) bool { return current.Name == last })
	if err := validateJobs(selected, jobs); err == nil {
		t.Fatal("accepted a narrowed promotion without its last race shard")
	}
}

// A run or attempt that starts while the dev half is read replaces the selected one,
// whatever its result, on either half.
func TestNarrowedPromotionRefusesAVerdictThatChangesMeanwhile(t *testing.T) {
	const later = "2026-11-01T12:00:00Z"
	rerun := func(id int64, file, status, conclusion string) func(*fixture) {
		return func(f *fixture) {
			r := f.live[id]
			r.Attempt, r.StartedAt, r.Status, r.Conclusion = 2, later, status, conclusion
			f.histories[file] = []run{r}
			f.live[id], f.attempts[id] = r, r
		}
	}
	newRun := func(from int64, file, conclusion string) func(*fixture) {
		return func(f *fixture) {
			r := f.live[from]
			r.ID, r.StartedAt, r.Conclusion = from+1, later, conclusion
			f.histories[file] = append(f.histories[file], r)
			f.live[r.ID], f.attempts[r.ID] = r, r
		}
	}
	for name, change := range map[string]func(*fixture){
		"nothing":                      nil,
		"dev rerun started":            rerun(200, "ci-dev.yml", "in_progress", ""),
		"dev rerun failed":             rerun(200, "ci-dev.yml", "completed", "failure"),
		"dev rerun passed":             rerun(200, "ci-dev.yml", "completed", "success"),
		"newer dev run failed":         newRun(200, "ci-dev.yml", "failure"),
		"newer dev run passed":         newRun(200, "ci-dev.yml", "success"),
		"queue rerun started":          rerun(100, "ci-merge-group.yml", "in_progress", ""),
		"queue rerun failed":           rerun(100, "ci-merge-group.yml", "completed", "failure"),
		"newer queue run failed":       newRun(100, "ci-merge-group.yml", "failure"),
		"dev left the promoted commit": func(f *fixture) { f.denyAncestry[testPromoted+"..."+testDev] = true },
	} {
		t.Run(name, func(t *testing.T) {
			f := newPromotionFixture(t)
			f.main = testSource
			reached := false
			f.override = func(endpoint string, _ int) (any, bool) {
				// The last read of the dev half's own verification.
				if strings.Contains(endpoint, "actions/runs/200/attempts/1/jobs") && !reached {
					reached = true
					if change != nil {
						change(f)
						return map[string]any{"total_count": len(f.jobLists[200]), "jobs": f.jobLists[200]}, true
					}
				}
				return nil, false
			}
			got, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testSource})
			if !reached {
				t.Fatalf("the dev half was not verified: %v", err)
			}
			if change == nil {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil {
				t.Fatalf("accepted a verdict that changed during verification: %+v", got)
			}
			if _, lookup := errors.AsType[readError](err); lookup {
				t.Fatalf("a changed verdict is not a failed read: %v", err)
			}
		})
	}
}

// The first job list decides whether other runs are needed, so the last one must agree.
func TestNarrowedRunCannotReplaceAFullJobList(t *testing.T) {
	full := newFixture(t, "main", mainProducers[0]).jobLists[100]
	for name, f := range map[string]*fixture{"promotion": newPromotionFixture(t), "race": newRaceChain(t, 1)} {
		f.main = testSource
		f.override = func(endpoint string, count int) (any, bool) {
			if strings.Contains(endpoint, "actions/runs/100/attempts/1/jobs") && count == 1 {
				return map[string]any{"total_count": len(full), "jobs": full}, true
			}
			return nil, false
		}
		if got, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testSource}); err == nil || !strings.Contains(err.Error(), "jobs changed") {
			t.Fatalf("accepted a narrowed %s without its other half: %+v %v", name, got, err)
		}
	}
}

// The release proofs share the repository's hourly API limit with the merge queue
// (docs/development/ci.md, "Promotions with a proven tree").
func TestReleaseProofReadsArePinned(t *testing.T) {
	macOS := func(dailies ...int64) *fixture {
		f := newMacOSFixture(t)
		f.mutateMacOS(func(r *run) { r.HeadSHA = testDev }) // main moved after the run's definition
		for i := range f.jobLists[500] {
			f.jobLists[500][i].HeadSHA = testDev
		}
		f.files[testDev+":"+macOSPath] = f.files[testMain+":"+macOSPath]
		for _, id := range dailies {
			f.addDailyRun(id, fmt.Sprintf("2026-11-01T%d:00:00Z", id-490))
		}
		return f
	}
	// What ci-macos-retry.yml can leave: every run took three attempts, and the first two got no Mac.
	retried := func(f *fixture) *fixture {
		earlier := map[string][]job{}
		for i, current := range f.histories["macos-scan.yml"] {
			for attempt := int64(1); attempt < 3; attempt++ {
				jobs := slices.Clone(f.jobLists[current.ID])
				for j := range jobs {
					jobs[j].Attempt = attempt
				}
				jobs[0].Conclusion, jobs[0].RunnerID, jobs[0].RunnerName, jobs[0].Steps = "cancelled", new(int64), "", []step{}
				earlier[fmt.Sprintf("/runs/%d/attempts/%d/jobs?", current.ID, attempt)] = jobs
			}
			current.Attempt = 3
			f.histories["macos-scan.yml"][i], f.live[current.ID], f.attempts[current.ID] = current, current, current
			for j := range f.jobLists[current.ID] {
				f.jobLists[current.ID][j].Attempt = 3
			}
		}
		f.override = func(endpoint string, _ int) (any, bool) {
			for path, jobs := range earlier {
				if strings.Contains(endpoint, path) {
					return map[string]any{"total_count": len(jobs), "jobs": jobs}, true
				}
			}
			return nil, false
		}
		return f
	}
	for _, tt := range []struct {
		name    string
		fixture *fixture
		opt     options
		want    int
	}{
		{"full queue run", newFixture(t, "main", mainProducers[0]), options{Mode: "main", Commit: testSource, Authority: testSource}, 35},
		{"narrowed promotion", newPromotionFixture(t), options{Mode: "main", Commit: testSource, Authority: testSource}, 73},
		{"one narrowed race", newRaceChain(t, 1), options{Mode: "main", Commit: testSource, Authority: testSource}, 65},
		{"most narrowed races", newRaceChain(t, maxNarrowedRuns), options{Mode: "main", Commit: testSource, Authority: testSource}, 181},
		{"queue plan of a promotion", newPromotionFixture(t), options{Mode: "dev", Commit: testPromoted, Authority: testMain}, 41},
		{"macOS pass", macOS(), options{Mode: "macos", Commit: testSource}, 28},
		{"macOS pass, then a daily run without a verdict", macOS(501), options{Mode: "macos", Commit: testSource}, 34},
		{"macOS pass, then two daily runs without a verdict", macOS(501, 502), options{Mode: "macos", Commit: testSource}, 40},
		{"macOS pass, then a daily run without a verdict, three attempts each", retried(macOS(501)), options{Mode: "macos", Commit: testSource}, 46},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if tt.opt.Mode == "main" {
				tt.fixture.main = testSource // nightly and stable name the landed commit as the authority
			}
			if _, err := resolveFixture(tt.fixture, tt.opt); err != nil {
				t.Fatal(err)
			}
			got := 0
			for _, count := range tt.fixture.reads {
				got += count
			}
			if got != tt.want {
				t.Fatalf("reads the API %d times, want %d: update the budget in docs/development/ci.md", got, tt.want)
			}
		})
	}
}

// The narrowed inventory must be what ci.yml runs under the promotion plan. A job
// or step it demands but the plan skips would show only after landing, as a main
// commit that nightly and stable cannot prove.
func TestNarrowedPromotionInventoryFollowsTheWorkflow(t *testing.T) {
	read := func(path string) []byte {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", "..", "..", path))
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	var registry struct {
		Jobs map[string]struct {
			Gate string   `json:"required_gate"`
			Plan []string `json:"plan_jobs"`
		} `json:"jobs"`
	}
	if err := json.Unmarshal(read("scripts/ci/ci-job-registry.json"), &registry); err != nil {
		t.Fatal(err)
	}
	type workflowStep struct {
		Name string `yaml:"name"`
		If   string `yaml:"if"`
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(read(".github/workflows/ci.yml"), &workflow); err != nil {
		t.Fatal(err)
	}
	planned := []string{"race", "supply-chain-checks", "web-go"}
	want := map[string]bool{"merge-group-proof": true}
	for name, rule := range registry.Jobs {
		if rule.Gate == "always" || rule.Gate == "aggregate" || slices.ContainsFunc(rule.Plan, func(domain string) bool { return slices.Contains(planned, domain) }) {
			want[name] = true
		}
	}
	wanted := expectedJobs(selectedRun{producer: mainProducers[0]})
	keepUnproved(wanted)
	got := map[string]bool{}
	for name, expected := range wanted {
		id := strings.TrimPrefix(name, "validation / ")
		if strings.HasPrefix(id, "race shard (") {
			id = "race_shard"
		}
		got[id] = true
		for _, required := range expected.Steps {
			if id == "merge-group-proof" {
				continue // ci-merge-group.yml, with no plan
			}
			index := slices.IndexFunc(workflow.Jobs[id].Steps, func(step workflowStep) bool { return step.Name == required })
			if index < 0 {
				t.Fatalf("%s has no step %q", id, required)
			}
			if condition := workflow.Jobs[id].Steps[index].If; condition != "" && condition != "github.event_name == 'merge_group'" && condition != "${{ !cancelled() }}" {
				t.Fatalf("%s demands %q, which the promotion plan can skip: %s", id, required, condition)
			}
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("narrowed inventory %v differs from the registry's %v", got, want)
	}
}

// writeResponses saves every answer the verifier reads, so a gh stub can replay
// them to a separate process under real commit IDs.
type writeResponses struct {
	inner    reader
	dir      string
	replacer *strings.Replacer
}

var endpointFile = regexp.MustCompile(`[^A-Za-z0-9]`)

func (w writeResponses) read(ctx context.Context, endpoint string, target any) error {
	var raw jsontext.Value
	if err := w.inner.read(ctx, endpoint, &raw); err != nil {
		return err
	}
	name := endpointFile.ReplaceAllString(w.replacer.Replace(endpoint), "_")
	if err := os.WriteFile(filepath.Join(w.dir, name), []byte(w.replacer.Replace(string(raw))), 0o600); err != nil {
		return err
	}
	return decode(raw, target)
}

// The real planner, run from the base commit, narrows only a nightly promotion
// whose exact tree has a complete dev push proof. It extracts and runs the base's
// verifier, so this also fails if the verifier gains an import the planner does
// not extract, which would otherwise turn every promotion into a full run.
func TestQueuePlannerNarrowsOnlyAProvedPromotion(t *testing.T) {
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	type scenario struct {
		dir, api       string
		fixture        *fixture
		metadata       map[string]any
		dev, main, env map[string]string
	}
	edit := func(s *scenario, key string, value any) { s.metadata[key] = value }
	head := func(s *scenario) map[string]any { return s.metadata["head"].(map[string]any) }
	// GitHub serves a definition from the commit's tree, so change both.
	definition := func(path string) func(*scenario) {
		return func(s *scenario) {
			s.dev[path] = "changed on dev\n"
			s.fixture.files[testSource+":"+path] = []byte(s.dev[path])
		}
	}
	for _, tt := range []struct {
		name, mode string
		mutate     func(*scenario)
	}{
		{name: "matching tree", mode: "promotion"},
		{name: "one byte changed on main", mode: "full", mutate: func(s *scenario) { s.main["main-only.txt"] = "x" }},
		{name: "only ci.yml changed on dev", mode: "full", mutate: definition(".github/workflows/ci.yml")},
		{name: "only the dev caller changed on dev", mode: "full", mutate: definition(".github/workflows/ci-dev.yml")},
		{name: "only the queue caller changed on dev", mode: "full", mutate: definition(".github/workflows/ci-merge-group.yml")},
		{name: "only the release proof changed on dev", mode: "full", mutate: definition("scripts/ci/source-proof/rules.go")},
		{name: "only a test of the release proof changed on dev", mode: "promotion", mutate: definition("scripts/ci/source-proof/rules_test.go")},
		{name: "main moved past the queue base", mode: "promotion", mutate: func(s *scenario) { s.fixture.main = testPromoted }},
		{name: "only a script the queue loads from its base changed on dev", mode: "full", mutate: definition("scripts/ci/test-race-packages.sh")},
		{name: "only a script the queue runs from the candidate changed on dev", mode: "promotion", mutate: definition("scripts/ci/helper.sh")},
		{name: "dev's module replaces the base's verifier", mode: "promotion", mutate: func(s *scenario) { s.dev["internal/jsonwire/broken.go"] = "not Go" }},
		{name: "failed dev job", mode: "full", mutate: func(s *scenario) { s.fixture.jobLists[100][0].Conclusion = "failure" }},
		{name: "skipped dev job", mode: "full", mutate: func(s *scenario) { s.fixture.jobLists[100][0].Conclusion = "skipped" }},
		{name: "failed dev run", mode: "full", mutate: func(s *scenario) { s.fixture.mutateRun(func(r *run) { r.Conclusion = "failure" }) }},
		{name: "unfinished dev run", mode: "full", mutate: func(s *scenario) {
			s.fixture.mutateRun(func(r *run) { r.Status, r.Conclusion = "in_progress", "" })
		}},
		{name: "pull_request run", mode: "full", mutate: func(s *scenario) { s.fixture.mutateRun(func(r *run) { r.Event = "pull_request" }) }},
		{name: "no dev run", mode: "full", mutate: func(s *scenario) { s.fixture.histories["ci-dev.yml"] = nil }},
		{name: "proof API error", mode: "full", mutate: func(s *scenario) { s.env["GH_FAIL"] = "attempts/1/jobs" }},
		{name: "PR API error", mode: "full", mutate: func(s *scenario) { s.env["GH_FAIL"] = "pulls" }},
		{name: "another author", mode: "full", mutate: func(s *scenario) {
			edit(s, "user", map[string]any{"id": 10, "login": "hikyo-nightly-release[bot]", "type": "Bot"})
		}},
		{name: "a user, not the App", mode: "full", mutate: func(s *scenario) {
			edit(s, "user", map[string]any{"id": 320493937, "login": "contributor", "type": "User"})
		}},
		{name: "hotfix branch", mode: "full", mutate: func(s *scenario) { head(s)["ref"] = "hotfix/up-to-date" }},
		{name: "branch names another commit", mode: "full", mutate: func(s *scenario) { head(s)["ref"] = "release/nightly-20261222-0000000" }},
		{name: "stable release branch", mode: "full", mutate: func(s *scenario) { head(s)["ref"] = "release/1.2.3" }},
		{name: "fork head", mode: "full", mutate: func(s *scenario) { head(s)["repo"] = map[string]any{"id": 999} }},
		{name: "PR head moved", mode: "full", mutate: func(s *scenario) { head(s)["sha"] = strings.Repeat("f", 40) }},
		{name: "force full", mode: "full", mutate: func(s *scenario) { edit(s, "labels", []any{map[string]any{"name": "ci:full"}}) }},
		{name: "another PR", mode: "full", mutate: func(s *scenario) { edit(s, "number", 8) }},
		{name: "closed PR", mode: "full", mutate: func(s *scenario) { edit(s, "state", "closed") }},
		{name: "PR to another branch", mode: "full", mutate: func(s *scenario) { s.metadata["base"].(map[string]any)["ref"] = "dev" }},
		{name: "PR in another repository", mode: "full", mutate: func(s *scenario) {
			s.metadata["base"].(map[string]any)["repo"] = map[string]any{"id": 123, "full_name": "example/other"}
		}},
		{name: "missing repository ID", mode: "full", mutate: func(s *scenario) { s.env["GITHUB_REPOSITORY_ID"] = "" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := &scenario{dir: t.TempDir(), api: t.TempDir(), fixture: newFixture(t, "dev", devProducer),
				dev: map[string]string{"internal/example/value.go": "package example\n"}, main: map[string]string{},
				env: map[string]string{"GITHUB_REPOSITORY_ID": "123"}}
			git := func(args ...string) string {
				t.Helper()
				out, err := exec.CommandContext(t.Context(), "git", append([]string{"-C", s.dir, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.test", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
				if err != nil {
					t.Fatalf("git %v: %v %s", args, err, out)
				}
				return strings.TrimSpace(string(out))
			}
			commitFiles := func(files map[string]string) string {
				t.Helper()
				for path, data := range files {
					path = filepath.Join(s.dir, path)
					if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
						t.Fatal(err)
					}
					if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
						t.Fatal(err)
					}
				}
				git("add", "-A")
				git("commit", "--allow-empty", "-qm", "fixture")
				return git("rev-parse", "HEAD")
			}
			shared := map[string]string{".github/workflows/ci.yml": "name: ci\n"}
			sources := []string{"go.mod", "go.sum", "scripts/ci/plan-merge-group.sh", "scripts/ci/classify-changed-paths.sh", "scripts/ci/ci-job-registry.json"}
			for _, pattern := range []string{"internal/jsonwire/*.go", "scripts/ci/source-proof/*.go"} {
				matches, err := filepath.Glob(filepath.Join(root, pattern))
				if err != nil {
					t.Fatal(err)
				}
				for _, match := range matches {
					path, err := filepath.Rel(root, match)
					if err != nil {
						t.Fatal(err)
					}
					sources = append(sources, path)
				}
			}
			for _, path := range sources {
				data, err := os.ReadFile(filepath.Join(root, path))
				if err != nil {
					t.Fatal(err)
				}
				shared[path] = string(data)
			}
			s.metadata = map[string]any{
				"number": 7, "state": "open", "labels": []any{},
				"base": map[string]any{"ref": "main", "repo": map[string]any{"id": 123, "full_name": "example/hikyo"}},
				"head": map[string]any{"repo": map[string]any{"id": 123}},
				"user": map[string]any{"id": 320493937, "login": "hikyo-nightly-release[bot]", "type": "Bot"},
			}
			if tt.mutate != nil {
				// Commit IDs exist only after the trees do, so apply the tree edits first.
				tt.mutate(s)
			}
			git("init", "-q", "-b", "main")
			fork := commitFiles(shared)
			git("checkout", "-q", "-b", "dev")
			promoted := commitFiles(s.dev)
			base := fork
			if len(s.main) > 0 {
				git("checkout", "-q", "main")
				base = commitFiles(s.main)
			}
			git("checkout", "-q", "--detach", base)
			git("merge", "-q", "--no-ff", "-m", "queue candidate", promoted)
			candidate := git("rev-parse", "HEAD")
			for key, value := range map[string]any{"sha": promoted, "ref": "release/nightly-20261222-" + promoted[:7]} {
				if _, set := head(s)[key]; !set {
					head(s)[key] = value
				}
			}

			replacer := strings.NewReplacer(testMain, base, testSource, promoted)
			recorder := resolver{api: writeResponses{s.fixture, s.api, replacer}, requested: "example/hikyo"}
			// The outcome is the planner's to report; this only records the reads.
			_, _ = recorder.resolve(context.Background(), options{Mode: "dev", Commit: testSource, Authority: testMain})
			pull, err := json.Marshal(s.metadata, jsonwire.Stable)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(s.api, "repos_example_hikyo_pulls_7"), pull, 0o600); err != nil {
				t.Fatal(err)
			}
			bin := t.TempDir()
			stub := "#!/bin/sh\nfor endpoint; do :; done\ncase \"${GH_FAIL:-}\" in '') ;; *) case \"$endpoint\" in *\"$GH_FAIL\"*) exit 1 ;; esac ;; esac\nexec cat \"$GH_API/$(printf %s \"$endpoint\" | tr -c 'A-Za-z0-9' _)\"\n"
			if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(stub), 0o700); err != nil {
				t.Fatal(err)
			}
			// The workflow runs a copy taken from the base, outside the checkout.
			tools := t.TempDir()
			for _, name := range []string{"plan-merge-group.sh", "classify-changed-paths.sh", "ci-job-registry.json"} {
				if err := os.WriteFile(filepath.Join(tools, name), []byte(shared["scripts/ci/"+name]), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.CommandContext(t.Context(), "bash", filepath.Join(tools, "plan-merge-group.sh"))
			cmd.Dir = s.dir
			cmd.Env = append(os.Environ(), "PATH="+bin+":"+os.Getenv("PATH"), "GH_BIN=", "GH_API="+s.api,
				"BASE_SHA="+base, "SOURCE_REVISION="+candidate, "GITHUB_REPOSITORY=example/hikyo",
				"GITHUB_REF=refs/heads/gh-readonly-queue/main/pr-7-"+base)
			for key, value := range s.env {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("plan: %v %s%s", err, out, stderr.String())
			}
			var decision struct {
				Mode   string          `json:"mode"`
				Reason string          `json:"reason"`
				Plan   map[string]bool `json:"plan"`
			}
			if err := json.Unmarshal(out, &decision); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			t.Logf("%s: %s\n%s", decision.Mode, decision.Reason, stderr.String())
			if decision.Mode != tt.mode {
				t.Fatalf("want %s", tt.mode)
			}
			for _, domain := range fullDomains {
				want := tt.mode == "full" || domain == "race" || domain == "supply-chain-checks" || domain == "web-go"
				if got, ok := decision.Plan[domain]; !ok || got != want {
					t.Fatalf("%s plan has %s=%v, want %v", decision.Mode, domain, got, want)
				}
			}
		})
	}
}

// addDailyRun adds a daily run of testSource, one hour after the pass of newMacOSFixture. It
// has the shape GitHub gives a finished run whose scan never got a runner.
func (f *fixture) addDailyRun(id int64, started string) {
	f.addMacOSRun(id, started, testSource)
	f.mutateMacOS(func(r *run) { r.Event, r.Conclusion = "schedule", "cancelled" })
	scan := &f.jobLists[id][0]
	noRunner := int64(0)
	scan.Conclusion, scan.RunnerID, scan.RunnerName, scan.Steps = "cancelled", &noRunner, "", []step{}
	for i, name := range []string{"dispatch-dev", "report"} {
		other := *scan
		other.ID, other.Name, other.Conclusion, other.RunnerName = id*1000+int64(i)+1, name, "success", "GitHub Actions fixture"
		f.jobLists[id] = append(f.jobLists[id], other)
	}
}

// startScan gives the daily run's scan a runner and the steps of a pass.
func startScan(f *fixture) *job {
	scan, runner := &f.jobLists[501][0], int64(77)
	scan.RunnerID, scan.RunnerName, scan.Steps = &runner, "GitHub Actions 77", slices.Clone(f.jobLists[500][0].Steps)
	return scan
}

// unfinished makes the daily run one that still waits or works. GitHub does not list report yet.
func unfinished(f *fixture, status string) *job {
	f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = status, "" })
	f.jobLists[501] = f.jobLists[501][:2]
	scan := &f.jobLists[501][0]
	scan.Status, scan.Conclusion, scan.CompletedAt, scan.RunnerID = status, "", "", nil
	return scan
}

// rerun makes the daily run's current jobs its second attempt, after one with the given scan.
func rerun(f *fixture, first func(*job)) {
	earlier := slices.Clone(f.jobLists[501])
	first(&earlier[0])
	f.mutateMacOS(func(r *run) { r.Attempt = 2 })
	for i := range f.jobLists[501] {
		f.jobLists[501][i].Attempt = 2
	}
	f.override = func(endpoint string, _ int) (any, bool) {
		if strings.Contains(endpoint, "/runs/501/attempts/1/jobs?") {
			return map[string]any{"total_count": len(earlier), "jobs": earlier}, true
		}
		return nil, false
	}
}

// editScan serves the daily run's scan as raw JSON fields, so that one can be absent or null.
func editScan(f *fixture, edit func(map[string]any)) {
	data, err := json.Marshal(f.jobLists[501], jsonwire.Stable)
	if err != nil {
		panic(err)
	}
	var jobs []map[string]any
	if err := json.Unmarshal(data, &jobs); err != nil {
		panic(err)
	}
	edit(jobs[0])
	f.override = func(endpoint string, _ int) (any, bool) {
		return map[string]any{"total_count": len(jobs), "jobs": jobs}, strings.Contains(endpoint, "/runs/501/attempts/1/jobs?")
	}
}

// failed is a scan that ran on a Mac and whose tests failed.
func failed(scan *job) {
	runner := int64(77)
	scan.Conclusion, scan.RunnerID, scan.RunnerName = "failure", &runner, "GitHub Actions 77"
	scan.Steps = []step{{Name: "Scanner tests", Number: 1, Status: "completed", Conclusion: "failure", StartedAt: scan.StartedAt, CompletedAt: scan.CompletedAt}}
}

// A daily run after the pass undoes it only with a verdict. Its shape decides, never its colour.
func TestDailyMacOSRunWithoutVerdictKeepsThePass(t *testing.T) {
	for name, mutate := range map[string]func(*fixture){
		"never got a runner":                   func(*fixture) {},
		"never got a runner, run is a failure": func(f *fixture) { f.mutateMacOS(func(r *run) { r.Conclusion = "failure" }) },
		"waiting":                              func(f *fixture) { unfinished(f, "queued") },
		"waiting, runner number 0":             func(f *fixture) { number := int64(0); unfinished(f, "queued").RunnerID = &number },
		"tests passed, report still works": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "in_progress", "" })
			startScan(f).Conclusion = "success"
			f.jobLists[501] = f.jobLists[501][:2]
		},
		"no runner, and the report still works": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "in_progress", "" })
			f.jobLists[501][2].Status, f.jobLists[501][2].Conclusion = "in_progress", ""
		},
		"tests passed, dispatch of dev failed": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Conclusion = "failure" })
			startScan(f).Conclusion = "success"
			f.jobLists[501][1].Conclusion = "failure"
		},
		"tests passed, report was cancelled": func(f *fixture) {
			startScan(f).Conclusion = "success"
			f.jobLists[501][2].Conclusion = "cancelled"
		},
		"waiting since before the pass": func(f *fixture) {
			unfinished(f, "queued")
			f.mutateMacOS(func(r *run) { r.StartedAt = "2026-11-01T09:00:00Z" })
		},
		"two in a row":             func(f *fixture) { f.addDailyRun(502, "2026-11-01T12:00:00Z") },
		"rerun without a runner":   func(f *fixture) { rerun(f, func(*job) {}) },
		"rerun waiting for a turn": func(f *fixture) { rerun(f, func(*job) {}); unfinished(f, "queued") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			f.addDailyRun(501, "2026-11-01T11:00:00Z")
			mutate(f)
			got, err := resolveFixture(f, options{Mode: "macos", Commit: testSource})
			if err != nil {
				t.Fatal(err)
			}
			if got.RunID != 500 || got.Commit != testSource {
				t.Fatalf("the proof is not the earlier pass: %+v", got)
			}
			// The same daily run is no pass by itself, and never leads to one of another commit.
			for i := range f.histories["macos-scan.yml"] {
				if r := &f.histories["macos-scan.yml"][i]; r.ID == 500 {
					r.Name = "macos-scan " + testMain
					f.live[500], f.attempts[500] = *r, *r
				}
			}
			if _, err := resolveFixture(f, options{Mode: "macos", Commit: testSource}); err == nil {
				t.Fatal("accepted without a pass of this commit")
			}
		})
	}
}

func TestDailyMacOSRunWithVerdictOrUnknownShapeBlocks(t *testing.T) {
	cases := map[string]func(*fixture){
		"tests failed": func(f *fixture) { failed(&f.jobLists[501][0]) },
		"tests failed, report was cancelled": func(f *fixture) {
			failed(&f.jobLists[501][0])
			f.jobLists[501][2].Conclusion = "cancelled"
		},
		"tests failed, report still works": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "in_progress", "" })
			failed(&f.jobLists[501][0])
			f.jobLists[501] = f.jobLists[501][:2]
		},
		"waiting with a runner number": func(f *fixture) { number := int64(77); unfinished(f, "queued").RunnerID = &number },
		"waiting with a runner name":   func(f *fixture) { unfinished(f, "queued").RunnerName = "GitHub Actions 77" },
		"waiting with a step": func(f *fixture) {
			unfinished(f, "queued").Steps = []step{{Name: "Set up job", Number: 1, Status: "queued"}}
		},
		"cancelled after it started on a Mac": func(f *fixture) { startScan(f) },
		"cancelled on a Mac before its first step": func(f *fixture) {
			startScan(f).Steps = []step{}
		},
		"timed out":                    func(f *fixture) { startScan(f).Conclusion = "timed_out" },
		"dispatched run without a Mac": func(f *fixture) { f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" }) },
		"dispatched run that waits": func(f *fixture) {
			unfinished(f, "queued")
			f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" })
		},
		// The run list still shows the first attempt, which got no runner.
		"failed rerun, outdated list": func(f *fixture) {
			r, first := f.live[501], f.jobLists[501]
			r.Attempt, r.Conclusion = 2, "failure"
			f.live[501], f.attempts[501] = r, r
			f.override = func(endpoint string, _ int) (any, bool) {
				return map[string]any{"total_count": len(first), "jobs": first}, strings.Contains(endpoint, "/runs/501/attempts/1/jobs?")
			}
		},
		// The same below a pass: D gets no Mac, P passes, and the rerun of D fails.
		"failed rerun, outdated list ranks it below the pass": func(f *fixture) {
			f.mutateMacOS(func(r *run) { r.StartedAt = "2026-11-01T09:00:00Z" })
			r := f.live[501]
			r.Attempt, r.Conclusion, r.StartedAt = 2, "failure", "2026-11-01T11:00:00Z"
			f.live[501], f.attempts[501] = r, r
		},
		"waiting without a start":       func(f *fixture) { unfinished(f, "queued").StartedAt = "" },
		"failed, then no runner":        func(f *fixture) { rerun(f, failed) },
		"failed, then waiting":          func(f *fixture) { rerun(f, failed); unfinished(f, "queued") },
		"older failure behind it":       func(f *fixture) { failed(&f.jobLists[501][0]); f.addDailyRun(502, "2026-11-01T12:00:00Z") },
		"passed scan without its tests": func(f *fixture) { scan := startScan(f); scan.Conclusion, scan.Steps = "success", scan.Steps[:1] },
		"passed scan with skipped tests": func(f *fixture) {
			scan := startScan(f)
			scan.Conclusion, scan.Steps[1].Conclusion = "success", "skipped"
		},
		"skipped scan": func(f *fixture) { f.jobLists[501][0].Conclusion = "skipped" },
		// Shapes that contradict themselves: each has one sign that a Mac or a verdict was there.
		"only a runner number":      func(f *fixture) { number := int64(77); f.jobLists[501][0].RunnerID = &number },
		"only a runner name":        func(f *fixture) { f.jobLists[501][0].RunnerName = "GitHub Actions 77" },
		"only a step":               func(f *fixture) { f.jobLists[501][0].Steps = slices.Clone(f.jobLists[500][0].Steps[:1]) },
		"waiting with a conclusion": func(f *fixture) { unfinished(f, "queued").Conclusion = "failure" },
		"waiting with an end":       func(f *fixture) { unfinished(f, "queued").CompletedAt = "2026-11-01T11:01:00Z" },
		"earlier attempt never ended": func(f *fixture) {
			rerun(f, func(scan *job) { scan.Status, scan.Conclusion, scan.CompletedAt = "queued", "", "" })
			unfinished(f, "queued")
		},
		// Unknown words.
		"unknown status": func(f *fixture) { unfinished(f, "queued").Status = "paused" },
		"finished run, open scan": func(f *fixture) {
			f.jobLists[501][0].Status, f.jobLists[501][0].Conclusion, f.jobLists[501][0].CompletedAt = "queued", "", ""
		},
		// More or fewer jobs than the workflow has.
		"no jobs":              func(f *fixture) { f.jobLists[501] = []job{} },
		"no scan":              func(f *fixture) { f.jobLists[501] = f.jobLists[501][1:] },
		"no dispatch":          func(f *fixture) { f.jobLists[501] = slices.Delete(f.jobLists[501], 1, 2) },
		"no report when done":  func(f *fixture) { f.jobLists[501] = f.jobLists[501][:2] },
		"other job for report": func(f *fixture) { f.jobLists[501][2].Name = "scan (2)" },
		"second scan":          func(f *fixture) { f.jobLists[501][2].Name = "scan" },
		"extra job": func(f *fixture) {
			extra := f.jobLists[501][1]
			extra.ID, extra.Name = 9000, "scan (2)"
			f.jobLists[501] = append(f.jobLists[501], extra)
		},
		"extra job, unfinished": func(f *fixture) {
			unfinished(f, "queued")
			extra := f.jobLists[501][1]
			extra.ID, extra.Name = 9000, "scan (2)"
			f.jobLists[501] = append(f.jobLists[501], extra)
		},
	}
	for _, field := range []string{"run_id", "run_attempt", "head_sha", "name", "status", "conclusion", "runner_id", "started_at", "completed_at", "steps"} {
		cases[field+" missing"] = func(f *fixture) { editScan(f, func(scan map[string]any) { delete(scan, field) }) }
		cases[field+" null"] = func(f *fixture) { editScan(f, func(scan map[string]any) { scan[field] = nil }) }
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			f.addDailyRun(501, "2026-11-01T11:00:00Z")
			mutate(f)
			class := filepath.Join(t.TempDir(), "class")
			err := execute(context.Background(), []string{"--repository", f.repo.FullName, "--mode", "macos", "--commit", testSource, "--failure-class", class}, io.Discard, f)
			if err == nil {
				t.Fatal("the release was not refused")
			}
			if got, _ := os.ReadFile(class); string(got) != "not-green\n" {
				t.Fatalf("class %q, want a definite refusal: %v", got, err)
			}
		})
	}
	// A run that works on a Mac refuses by name. Once it has passed, the release goes on.
	number := int64(77)
	getsMac := func(f *fixture, read int) {
		f.addDailyRun(501, "2026-11-01T11:00:00Z")
		unfinished(f, "queued")
		reads := 0
		f.override = func(endpoint string, _ int) (any, bool) {
			if strings.Contains(endpoint, "/runs/501/attempts/1/jobs?") {
				if reads++; reads == read {
					f.jobLists[501][0].Status = "in_progress"
				}
			}
			return nil, false
		}
	}
	cases = map[string]func(*fixture){
		"started after the pass": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T11:00:00Z")
			unfinished(f, "in_progress")
		},
		"started before the pass": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			unfinished(f, "in_progress")
		},
		"dispatched before the pass": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			unfinished(f, "in_progress")
			f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" })
		},
		"started before the pass, has a Mac but no step yet": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			unfinished(f, "queued").RunnerID = &number
		},
		"started before the pass, in an unknown state": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			unfinished(f, "queued").Status = "paused"
		},
		"started before the pass, no list of steps": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			unfinished(f, "queued").Steps = nil
		},
		"rerun after failed tests": func(f *fixture) {
			f.addDailyRun(501, "2026-11-01T11:00:00Z")
			rerun(f, failed)
			unfinished(f, "in_progress")
		},
	}
	for read := 1; read <= 6; read++ { // three reads in each of the two selections
		cases[fmt.Sprintf("gets its Mac before read %d", read)] = func(f *fixture) { getsMac(f, read) }
	}
	for name, mutate := range cases {
		f := newMacOSFixture(t)
		mutate(f)
		if _, err := resolveFixture(f, options{Mode: "macos", Commit: testSource}); err == nil || err.Error() != "macOS run 501 is testing this commit; wait until it is finished, then start this step again" {
			t.Errorf("a working run, %s: %v", name, err)
		}
	}
	working := newMacOSFixture(t)
	working.addDailyRun(501, "2026-11-01T11:00:00Z")
	working.mutateMacOS(func(r *run) { r.Conclusion = "success" })
	startScan(working).Conclusion = "success"
	if got, err := resolveFixture(working, options{Mode: "macos", Commit: testSource}); err != nil || got.RunID != 501 {
		t.Fatalf("a passed daily run: %+v, %v", got, err)
	}
	// The job list of the daily run cannot be read: nothing is decided.
	f := newMacOSFixture(t)
	f.addDailyRun(501, "2026-11-01T11:00:00Z")
	class := filepath.Join(t.TempDir(), "class")
	err := execute(context.Background(), []string{"--repository", f.repo.FullName, "--mode", "macos", "--commit", testSource, "--failure-class", class}, io.Discard, &failingRead{inner: f, endpoint: "/runs/501/attempts/1/jobs?per_page=100&page=1", nth: 1})
	if got, _ := os.ReadFile(class); err == nil || string(got) != "lookup\n" {
		t.Fatalf("class %q for a failed read: %v", got, err)
	}
}

// The pass of newMacOSFixture ends at 10:10 here. Run 501 started before it and got its Mac late.
func TestFailedMacOSTestsCountUntilALaterPass(t *testing.T) {
	const passedAt = "2026-11-01T10:10:00Z"
	ends := func(f *fixture, id int64, at string) { f.jobLists[id][0].CompletedAt = at }
	older := func(event, at string) func(*fixture) {
		return func(f *fixture) {
			failed(&f.jobLists[501][0])
			ends(f, 501, at)
			f.mutateMacOS(func(r *run) { r.Event, r.Conclusion = event, "failure" })
		}
	}
	laterPass := func(f *fixture, at string) {
		f.addMacOSRun(502, "2026-11-01T14:00:00Z", testSource)
		ends(f, 502, at)
	}
	for name, test := range map[string]struct {
		mutate func(*fixture)
		pass   int64 // 0: run 501 refuses by name; -1: it does not say when it failed
	}{
		"daily run fails after the pass":      {older("schedule", "2026-11-01T13:00:00Z"), 0},
		"dispatched run fails after the pass": {older("workflow_dispatch", "2026-11-01T13:00:00Z"), 0},
		"daily run fails at the same time":    {older("schedule", passedAt), 0},
		"dispatched run fails at that time":   {older("workflow_dispatch", passedAt), 0},
		"end is missing":                      {older("schedule", ""), -1},
		"end is unreadable":                   {older("schedule", "yesterday"), -1},
		"end is missing, a later run passed":  {func(f *fixture) { older("schedule", "")(f); laterPass(f, "2026-11-01T14:10:00Z") }, -1},
		"two test jobs, one of them failed": {func(f *fixture) {
			second := f.jobLists[501][0]
			second.ID = 9000
			failed(&f.jobLists[501][0])
			f.jobLists[501] = append(f.jobLists[501], second)
		}, -1},
		"another job of the pass ends after the failure": {func(f *fixture) {
			older("schedule", "2026-11-01T13:00:00Z")(f)
			other := f.jobLists[501][2]
			other.ID, other.RunID, other.CompletedAt = 9001, 500, "2026-11-01T14:00:00Z"
			f.jobLists[500] = append(f.jobLists[500], other)
		}, 0},
		"cancelled on its Mac after the pass": {func(f *fixture) { startScan(f); ends(f, 501, "2026-11-01T13:00:00Z") }, 0},
		"failed after the pass, rerun got no Mac": {func(f *fixture) {
			rerun(f, func(scan *job) { failed(scan); scan.CompletedAt = "2026-11-01T13:00:00Z" })
		}, 0},
		"failed after the pass, rerun waits": {func(f *fixture) {
			rerun(f, func(scan *job) { failed(scan); scan.CompletedAt = "2026-11-01T13:00:00Z" })
			unfinished(f, "queued")
		}, 0},
		"jobs without a test job": {func(f *fixture) { f.jobLists[501] = f.jobLists[501][1:] }, -1},

		"daily run failed before the pass ended":      {older("schedule", "2026-11-01T10:09:59Z"), 500},
		"dispatched run failed before the pass ended": {older("workflow_dispatch", "2026-11-01T10:09:59Z"), 500},
		"failed before it, its report ended after it": {func(f *fixture) {
			older("schedule", "2026-11-01T10:09:59Z")(f)
			f.jobLists[501][2].CompletedAt = "2026-11-01T13:00:00Z"
		}, 500},
		"a later run passed": {func(f *fixture) {
			older("schedule", "2026-11-01T13:00:00Z")(f)
			laterPass(f, "2026-11-01T14:10:00Z")
		}, 502},
		"got no Mac":            {func(f *fixture) { ends(f, 501, "2026-11-01T13:00:00Z") }, 500},
		"dispatched, got none":  {func(f *fixture) { f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" }) }, 500},
		"waits":                 {func(f *fixture) { unfinished(f, "queued") }, 500},
		"held back, no jobs":    {func(f *fixture) { f.jobLists[501] = []job{} }, 500},
		"passed, report failed": {func(f *fixture) { startScan(f).Conclusion = "success"; ends(f, 501, "2026-11-01T13:00:00Z") }, 500},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			ends(f, 500, passedAt)
			f.addDailyRun(501, "2026-11-01T09:00:00Z")
			test.mutate(f)
			got, err := resolveFixture(f, options{Mode: "macos", Commit: testSource})
			if test.pass > 0 {
				if err != nil || got.RunID != test.pass {
					t.Fatalf("run %d, %v; want the pass of %d", got.RunID, err, test.pass)
				}
				return
			}
			want := "the tests of macOS run 501 did not pass, and not clearly before run 500 passed; find the cause: release a newer commit if it is in the commit, or dispatch a new run and wait for it to pass"
			if test.pass == -1 {
				want = "macOS run 501 did not pass and does not say when, so no new run can outrank it; release a newer commit"
			}
			if err == nil || err.Error() != want {
				t.Fatalf("not refused by name: %v", err)
			}
		})
	}
	// The daily run fails while the check reads: the second selection names it.
	f := newMacOSFixture(t)
	ends(f, 500, passedAt)
	f.addDailyRun(501, "2026-11-01T09:00:00Z")
	unfinished(f, "queued")
	live := 0
	f.override = func(endpoint string, _ int) (any, bool) {
		if strings.HasSuffix(endpoint, "/runs/500/attempts/1") {
			if live++; live == 1 {
				f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "completed", "failure" })
				failed(&f.jobLists[501][0])
				f.jobLists[501][0].Status, f.jobLists[501][0].CompletedAt = "completed", "2026-11-01T13:00:00Z"
			}
		}
		return nil, false
	}
	if _, err := resolveFixture(f, options{Mode: "macos", Commit: testSource}); err == nil || !strings.Contains(err.Error(), "macOS run 501 did not pass") {
		t.Fatalf("failed meanwhile: %v", err)
	}
}

// The newest run decides, and the refusal names it. A failed first attempt does not count
// against the pass of its own rerun.
func TestNewestMacOSRunIsNamed(t *testing.T) {
	for name, test := range map[string]struct {
		mutate func(*fixture)
		want   string // empty: accepted
	}{
		"daily run failed": {func(f *fixture) { failed(&f.jobLists[501][0]) }, "macOS run 501 is the newest run of this commit and did not pass"},
		"dispatched run got no Mac": {func(f *fixture) { f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" }) },
			"macOS run 501 is the newest run of this commit and did not pass; if its test job got no Mac, re-run its failed jobs"},
		"dispatched run waits": {func(f *fixture) {
			unfinished(f, "queued")
			f.mutateMacOS(func(r *run) { r.Event = "workflow_dispatch" })
		}, "macOS run 501 is the newest run of this commit and is not finished; wait for it to pass"},
		"daily run lists no jobs": {func(f *fixture) { unfinished(f, "queued"); f.jobLists[501] = []job{} },
			"macOS run 501 is the newest run of this commit and is not finished; wait for it to pass"},
		"run changes after it was listed": {func(f *fixture) {
			unfinished(f, "queued")
			f.override = func(endpoint string, _ int) (any, bool) {
				current := f.live[501]
				current.Status = "in_progress"
				return current, strings.HasSuffix(endpoint, "/actions/runs/501")
			}
		}, "macOS run 501 changed while it was being read; repeat this after a minute"},
		"run changes before the second selection": {func(f *fixture) {
			unfinished(f, "queued")
			reads := 0
			f.override = func(endpoint string, _ int) (any, bool) {
				if !strings.HasSuffix(endpoint, "/actions/runs/501") {
					return nil, false
				}
				reads++
				current := f.live[501]
				current.Status = "in_progress"
				return current, reads == 2
			}
		}, "macOS run 501 changed while it was being read; repeat this after a minute"},
		"only a daily run that waits": {func(f *fixture) {
			unfinished(f, "queued")
			f.histories["macos-scan.yml"] = f.histories["macos-scan.yml"][1:]
		}, "macOS run 501 of this commit has not tested it and there is no other; wait until it has passed if it still waits for a Mac"},
		"only a daily run without a Mac": {func(f *fixture) { f.histories["macos-scan.yml"] = f.histories["macos-scan.yml"][1:] },
			"macOS run 501 of this commit has not tested it and there is no other"},
		"no run at all": {func(f *fixture) { f.histories["macos-scan.yml"] = nil }, "there is no macOS run of this commit from the last year; dispatch one"},
		"definition changed on main": {func(f *fixture) {
			f.histories["macos-scan.yml"] = f.histories["macos-scan.yml"][:1]
			f.mutateMacOS(func(r *run) { r.HeadSHA = testSource })
			f.jobLists[500][0].HeadSHA = testSource
			f.files[testSource+":"+macOSPath] = []byte("an older macOS definition\n")
		}, "macOS run 500 does not prove main's current tests, because .github/workflows/macos-scan.yml changed; dispatch a new run"},
		"passed in its second attempt": {func(f *fixture) {
			startScan(f).Conclusion = "success"
			f.jobLists[501][0].CompletedAt = "2026-11-01T13:00:00Z"
			rerun(f, func(scan *job) { failed(scan); scan.CompletedAt = "2026-11-01T12:00:00Z" })
			f.mutateMacOS(func(r *run) { r.Conclusion = "success" })
		}, ""},
	} {
		t.Run(name, func(t *testing.T) {
			f := newMacOSFixture(t)
			f.addDailyRun(501, "2026-11-01T11:00:00Z")
			test.mutate(f)
			got, err := resolveFixture(f, options{Mode: "macos", Commit: testSource})
			if test.want == "" && (err != nil || got.RunID != 501) || test.want != "" && (err == nil || !strings.HasPrefix(err.Error(), test.want)) {
				t.Fatalf("run %d, %v; want %q", got.RunID, err, test.want)
			}
		})
	}
}

// failNth fails the nth read of all.
type failNth struct {
	inner   reader
	nth     int
	reads   int
	failing string
}

func (f *failNth) read(ctx context.Context, endpoint string, target any) error {
	if f.reads++; f.reads == f.nth {
		f.failing = endpoint
		return readError{errors.New("flaky GitHub")}
	}
	return f.inner.read(ctx, endpoint, target)
}

// Whichever read of the macOS check fails, nothing is decided: it is never a refusal of the commit.
func TestEveryFailedMacOSReadIsALookupFailure(t *testing.T) {
	fixture := func() *fixture {
		f := newMacOSFixture(t)
		f.addDailyRun(501, "2026-11-01T09:00:00Z") // older, failed before the pass ended
		failed(&f.jobLists[501][0])
		f.jobLists[501][0].CompletedAt = "2026-11-01T00:00:30Z"
		f.addDailyRun(502, "2026-11-01T11:00:00Z") // newer, still waits
		f.mutateMacOS(func(r *run) { r.Status, r.Conclusion = "queued", "" })
		f.jobLists[502] = f.jobLists[502][:2]
		waiting := &f.jobLists[502][0]
		waiting.Status, waiting.Conclusion, waiting.CompletedAt, waiting.RunnerID = "queued", "", "", nil
		return f
	}
	all := &failNth{inner: fixture()}
	args := []string{"--repository", "example/hikyo", "--mode", "macos", "--commit", testSource, "--failure-class", filepath.Join(t.TempDir(), "class")}
	if err := execute(context.Background(), args, io.Discard, all); err != nil || all.reads < 20 {
		t.Fatalf("%d reads: %v", all.reads, err)
	}
	for nth := 1; nth <= all.reads; nth++ {
		f := &failNth{inner: fixture(), nth: nth}
		class := filepath.Join(t.TempDir(), "class")
		args[len(args)-1] = class
		err := execute(context.Background(), args, io.Discard, f)
		if got, _ := os.ReadFile(class); err == nil || string(got) != "lookup\n" {
			t.Errorf("read %d of %d (%s): class %q, %v", nth, all.reads, f.failing, got, err)
		}
	}
}

// chainCommit names the commits of a race chain: 0 is the landed one, each next
// one its queue base.
func chainCommit(index int) string { return strings.Repeat(string("c12345678"[index]), 40) }

// newRaceChain is a landed commit whose queue run, and the runs of the bases after
// it, raced only some packages. The run of commit narrowed raced them all.
func newRaceChain(t *testing.T, narrowed int) *fixture {
	t.Helper()
	f := newFixture(t, "main", mainProducers[0])
	template := f.live[100]
	f.histories["ci-merge-group.yml"] = nil
	f.files[testMain+":"+packageSelector] = []byte("selector")
	for index := range narrowed + 1 {
		r := template
		r.ID, r.HeadSHA = 100+int64(index), chainCommit(index)
		r.HeadBranch = "gh-readonly-queue/main/pr-7-" + chainCommit(index+1)
		r.References = nil
		for _, path := range []string{".github/workflows/ci.yml", ".github/workflows/floor-bench.yml"} {
			r.References = append(r.References, workflowReference{Path: f.repo.FullName + "/" + path + "@" + r.HeadSHA, Ref: "refs/heads/" + r.HeadBranch, SHA: r.HeadSHA})
		}
		f.addRun(r, mainProducers[0])
		for _, path := range append(slices.Clone(policyPaths), template.Path, packageSelector) {
			f.files[r.HeadSHA+":"+path] = f.files[testMain+":"+path]
		}
		if index < narrowed {
			// One run races nothing: its change reached no Go package.
			narrowRace(f, r.ID, 2-index%3)
		}
	}
	f.main = testSource
	return f
}

// narrowRace leaves run id the records of a cut 8 queue run with the given number
// of race shards.
func narrowRace(f *fixture, id int64, shards int) {
	jobs := slices.DeleteFunc(f.jobLists[id], func(current job) bool {
		var shard int
		if _, err := fmt.Sscanf(current.Name, "validation / race shard (%d)", &shard); err == nil {
			return shard >= shards
		}
		return current.Name == "validation / floor-bench / measure"
	})
	skipped := []string{"validation / floor-bench"}
	if shards == 0 {
		skipped = append(skipped, "validation / race shard (${{ matrix.shard }})")
	}
	for index, name := range skipped {
		jobs = append(jobs, job{ID: id*1000 + 900 + int64(index), RunID: id, Attempt: 1, HeadSHA: jobs[0].HeadSHA, Name: name, Status: "completed", Conclusion: "skipped"})
	}
	f.jobLists[id] = jobs
}

// A queue run that raced only what its change affects is half a proof
// (ci-coverage-cuts, cut 8). It counts only with the green queue runs of its bases,
// back to one that raced every package.
func TestNarrowedRaceNeedsTheQueueRunThatRacedEverything(t *testing.T) {
	resolve := func(f *fixture) (proof, error) {
		return resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testSource})
	}
	for narrowed := range maxNarrowedRuns + 1 {
		f := newRaceChain(t, narrowed)
		got, err := resolve(f)
		if err != nil {
			t.Fatalf("%d narrowed runs: %v", narrowed, err)
		}
		want := proof{RunID: 100}
		if narrowed > 0 {
			want.RaceCommit, want.RaceRunID, want.RaceRunAttempt = chainCommit(narrowed), 100+int64(narrowed), 1
		}
		if got.RunID != want.RunID || got.RaceCommit != want.RaceCommit || got.RaceRunID != want.RaceRunID || got.RaceRunAttempt != want.RaceRunAttempt || got.DevCommit != "" {
			t.Fatalf("%d narrowed runs: receipt does not name the run that raced everything: %+v", narrowed, got)
		}
	}
	if _, err := resolve(newRaceChain(t, maxNarrowedRuns+1)); err == nil {
		t.Fatal("accepted more narrowed runs than the bound")
	}
	// A newer full ci-main run on a base ends the chain there.
	f := newRaceChain(t, 2)
	full := newFixture(t, "main", mainProducers[1])
	r := full.live[100]
	r.ID, r.HeadSHA, r.StartedAt = 500, chainCommit(1), "2026-11-01T12:00:00Z"
	r.References = slices.Clone(r.References)
	for index := range r.References {
		r.References[index].Path = strings.Replace(r.References[index].Path, testSource, r.HeadSHA, 1)
		r.References[index].SHA = r.HeadSHA
	}
	f.addRun(r, mainProducers[1])
	for _, sha := range []string{testMain, r.HeadSHA} {
		f.files[sha+":"+r.Path] = []byte("full main workflow")
	}
	f.files[testSource+":"+r.Path] = []byte("full main workflow")
	if got, err := resolve(f); err != nil || got.RaceRunID != 500 || got.RaceCommit != chainCommit(1) {
		t.Fatalf("a full ci-main run on the first base must end the chain: %+v %v", got, err)
	}
	// A failed read of a base is "could not look", not a verdict.
	failing := &failingRead{inner: newRaceChain(t, 2), endpoint: "actions/runs/101", nth: 1}
	_, err := (&resolver{api: failing, requested: "example/hikyo"}).resolve(context.Background(), options{Mode: "main", Commit: testSource, Authority: testSource, Repository: "example/hikyo"})
	if _, lookup := errors.AsType[readError](err); !lookup {
		t.Fatalf("a failed read of a base run lost its class: %v", err)
	}
	edit := func(f *fixture, id int64, change func(*run)) {
		history := f.histories["ci-merge-group.yml"]
		for index := range history {
			if history[index].ID == id {
				change(&history[index])
				f.live[id], f.attempts[id] = history[index], history[index]
			}
		}
	}
	editJob := func(f *fixture, id int64, name string, change func(*job)) {
		index := slices.IndexFunc(f.jobLists[id], func(current job) bool { return current.Name == name })
		if index < 0 {
			t.Fatalf("fixture lost job %q", name)
		}
		change(&f.jobLists[id][index])
	}
	drop := func(f *fixture, id int64, name string) {
		f.jobLists[id] = slices.DeleteFunc(f.jobLists[id], func(current job) bool { return current.Name == name })
	}
	skip := func(current *job) { current.Conclusion, current.RunnerName, current.Steps = "skipped", "", nil }
	for name, mutate := range map[string]func(*fixture){
		"base run failed":       func(f *fixture) { edit(f, 102, func(r *run) { r.Conclusion = "failure" }) },
		"base run in progress":  func(f *fixture) { edit(f, 101, func(r *run) { r.Status, r.Conclusion = "in_progress", "" }) },
		"base never queued":     func(f *fixture) { edit(f, 102, func(r *run) { r.HeadSHA = testDev }) },
		"base run of a fork":    func(f *fixture) { edit(f, 101, func(r *run) { r.HeadRepository.ID++ }) },
		"base planner differs":  func(f *fixture) { f.files[chainCommit(1)+":scripts/ci/plan-merge-group.sh"] = []byte("older planner") },
		"base graph differs":    func(f *fixture) { f.files[chainCommit(2)+":.github/workflows/ci.yml"] = []byte("older graph") },
		"base selector differs": func(f *fixture) { f.files[chainCommit(2)+":"+packageSelector] = []byte("older selector") },
		"last base missed race": func(f *fixture) { drop(f, 102, "validation / race shard (18)") },
		"last base ran docs":    func(f *fixture) { editJob(f, 102, "validation / test_core", skip) },
		"race shard hole":       func(f *fixture) { drop(f, 100, "validation / race shard (0)") },
		"race shard failed": func(f *fixture) {
			editJob(f, 100, "validation / race shard (1)", func(j *job) { j.Conclusion = "failure" })
		},
		"app tests missing": func(f *fixture) { drop(f, 100, "validation / test_core_serial (app)") },
		"app and packaged tests": func(f *fixture) {
			drop(f, 100, "validation / test_core_serial (app)")
			drop(f, 100, "validation / test_core_serial (packaged)")
		},
		"plain pool skipped": func(f *fixture) {
			editJob(f, 100, "validation / test_core", func(j *job) {
				for index := range j.Steps {
					if j.Steps[index].Name == "Test all packages except the sharded isolation suite" {
						j.Steps[index].Conclusion = "skipped"
					}
				}
			})
		},
		"other job skipped":  func(f *fixture) { editJob(f, 100, "validation / isolation shard (2)", skip) },
		"fuzz shard skipped": func(f *fixture) { editJob(f, 100, "validation / fuzz shard (0)", skip) },
		"fuzz shard missing": func(f *fixture) { drop(f, 100, "validation / fuzz shard (2)") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newRaceChain(t, 2)
			mutate(f)
			if got, err := resolve(f); err == nil {
				t.Fatalf("accepted a narrowed race without its other half: %+v", got)
			}
		})
	}
	// The planner may not start a chain that this verifier refuses to follow.
	planner, err := os.ReadFile("../plan-merge-group.sh")
	if err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf(`git rev-list --first-parent -n %d "$BASE_SHA"`, maxNarrowedRuns); !strings.Contains(string(planner), want) {
		t.Fatalf("plan-merge-group.sh must bound the chain with %s", want)
	}
}

// A rerun that starts while the chain is read replaces a run the proof relies on,
// whatever its result.
func TestNarrowedRaceRefusesAVerdictThatChangesMeanwhile(t *testing.T) {
	for id := int64(99); id <= 102; id++ { // 99 changes nothing
		t.Run(fmt.Sprint(id), func(t *testing.T) {
			f := newRaceChain(t, 2)
			reached := false
			f.override = func(endpoint string, _ int) (any, bool) {
				// The last read of the run that raced everything.
				if !strings.Contains(endpoint, "actions/runs/102/attempts/1/jobs") || reached {
					return nil, false
				}
				reached = true
				for index, r := range f.histories["ci-merge-group.yml"] {
					if r.ID == id {
						r.Attempt, r.StartedAt, r.Status, r.Conclusion = 2, "2026-11-01T12:00:00Z", "in_progress", ""
						f.histories["ci-merge-group.yml"][index], f.live[id], f.attempts[id] = r, r, r
					}
				}
				return map[string]any{"total_count": len(f.jobLists[102]), "jobs": f.jobLists[102]}, true
			}
			got, err := resolveFixture(f, options{Mode: "main", Commit: testSource, Authority: testSource})
			if !reached || (err == nil) != (id == 99) {
				t.Fatalf("reached=%v, got %+v, %v", reached, got, err)
			}
			if _, lookup := errors.AsType[readError](err); lookup {
				t.Fatalf("a changed verdict is not a failed read: %v", err)
			}
		})
	}
}

// A stable release takes only a run that raced every package itself: a queue run, a
// narrowed promotion, or a ci-main run after the narrowed queue run.
func TestFullRaceRefusesANarrowedRace(t *testing.T) {
	promotion := newPromotionFixture(t)
	promotion.main = testSource
	rescued := newRaceChain(t, 1)
	later := newFixture(t, "main", mainProducers[1])
	run := later.histories["ci-main.yml"][0]
	run.ID, run.StartedAt = 400, "2026-11-01T12:00:00Z"
	rescued.addRun(run, mainProducers[1])
	maps.Copy(rescued.files, later.files)
	for name, tt := range map[string]struct {
		fixture *fixture
		want    int64
	}{
		"full queue run":     {newRaceChain(t, 0), 100},
		"narrowed promotion": {promotion, 100},
		"later ci-main run":  {rescued, run.ID},
		"narrowed race":      {newRaceChain(t, 1), 0},
	} {
		got, err := resolveFixture(tt.fixture, options{Mode: "main", Commit: testSource, Authority: testSource, FullRace: true})
		if _, lookup := errors.AsType[readError](err); got.RunID != tt.want || (err == nil) != (tt.want != 0) || lookup {
			t.Errorf("%s: run %d, %v; want run %d", name, got.RunID, err, tt.want)
		}
	}
	for mode, want := range map[string]string{"main": "raced only some packages", "macos": "require --repository"} {
		args := []string{"--repository", "example/hikyo", "--mode", mode, "--commit", testSource, "--authority-commit", testSource, "--full-race"}
		if err := execute(t.Context(), args, io.Discard, newRaceChain(t, 1)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("--mode %s --full-race: %v, want %q", mode, err, want)
		}
	}
}

// newRaceOnPromotion is a landed commit whose queue run 300 raced only some packages,
// on the narrowed promotion of run 100, whose tests ran in dev run 200.
func newRaceOnPromotion(t *testing.T) (*fixture, options) {
	t.Helper()
	f := newPromotionFixture(t)
	hotfix := f.live[100]
	hotfix.ID, hotfix.HeadSHA = 300, chainCommit(1)
	hotfix.HeadBranch = "gh-readonly-queue/main/pr-8-" + testSource
	hotfix.References = slices.Clone(hotfix.References)
	for index := range hotfix.References {
		hotfix.References[index].Path = strings.Replace(hotfix.References[index].Path, testSource, chainCommit(1), 1)
		hotfix.References[index].SHA, hotfix.References[index].Ref = chainCommit(1), "refs/heads/"+hotfix.HeadBranch
	}
	f.addRun(hotfix, mainProducers[0])
	f.files[chainCommit(1)+":"+packageSelector], f.files[testSource+":"+packageSelector] = []byte("selector"), []byte("selector")
	for _, path := range append(slices.Clone(policyPaths), hotfix.Path) {
		f.files[chainCommit(1)+":"+path] = f.files[testMain+":"+path]
	}
	narrowRace(f, 300, 1)
	f.main = chainCommit(1)
	return f, options{Mode: "main", Commit: chainCommit(1), Authority: chainCommit(1)}
}

// All evidence is read before any run is selected again, and every run is selected
// again after it. So a rerun is noticed both while dev's evidence is read and while
// the base is selected again.
func TestNarrowedRaceOnAPromotionSelectsEveryRunAgainAtTheEnd(t *testing.T) {
	for name, tt := range map[string]struct {
		file, during string
		read         int
		id           int64
	}{
		"base, while dev's evidence is read":   {"ci-merge-group.yml", "actions/runs/200/attempts/1/jobs", 1, 100},
		"dev, while the base is read again":    {"ci-dev.yml", "actions/runs/100/attempts/1", 2, 200},
		"landed, while the base is read again": {"ci-merge-group.yml", "actions/runs/100/attempts/1", 2, 300},
	} {
		t.Run(name, func(t *testing.T) {
			f, opt := newRaceOnPromotion(t)
			reached := false
			f.override = func(endpoint string, count int) (any, bool) {
				path, _, _ := strings.Cut(endpoint, "?")
				if count == tt.read && strings.HasSuffix(path, tt.during) {
					reached = true
					f.histories[tt.file] = slices.Clone(f.histories[tt.file])
					for index, r := range f.histories[tt.file] {
						if r.ID == tt.id {
							r.Attempt, r.StartedAt, r.Status, r.Conclusion = 2, "2026-11-01T12:00:00Z", "in_progress", ""
							f.histories[tt.file][index], f.live[tt.id], f.attempts[tt.id] = r, r, r
						}
					}
				}
				return nil, false
			}
			got, err := resolveFixture(f, opt)
			if _, lookup := errors.AsType[readError](err); !reached || err == nil || lookup {
				t.Fatalf("reached=%v, got %+v, %v", reached, got, err)
			}
		})
	}
}

// The chain can end at a narrowed promotion, which raced everything itself and
// takes the rest of its proof from dev.
func TestNarrowedRaceOnANarrowedPromotion(t *testing.T) {
	f, opt := newRaceOnPromotion(t)
	got, err := resolveFixture(f, opt)
	if err != nil {
		t.Fatal(err)
	}
	if got.RunID != 300 || got.RaceRunID != 100 || got.DevRunID != 200 {
		t.Fatalf("receipt does not name all three runs: %+v", got)
	}
	reads := 0
	for _, count := range f.reads {
		reads += count
	}
	if reads != 103 { // 65 for one narrowed race and 38 for the dev run
		t.Fatalf("reads the API %d times, want 103: update the budget in docs/development/ci.md", reads)
	}
	for nth := range reads {
		again, _ := newRaceOnPromotion(t)
		_, err := (&resolver{api: &failingRead{inner: again, nth: nth + 1}, requested: "example/hikyo"}).resolve(t.Context(), opt)
		if _, lookup := errors.AsType[readError](err); !lookup {
			t.Fatalf("failed read %d must be a lookup failure, got %v", nth+1, err)
		}
	}
	f.histories["ci-dev.yml"] = nil
	if got, err := resolveFixture(f, opt); err == nil {
		t.Fatalf("accepted the promotion without its dev run: %+v", got)
	}
}

// GitHub refuses some reruns' job lists in pages of 100 and serves them in pages of
// 50 (#2158). Only a 502 changes the page size, and a list that fits reads once.
func TestJobListFallsBackToSmallerPagesOnBadGateway(t *testing.T) {
	source := run{ID: 7, Attempt: 2, HeadSHA: testSource}
	all := make([]job, 61)
	for i := range all {
		all[i] = job{ID: int64(i + 1), RunID: 7, Attempt: 2, HeadSHA: testSource}
	}
	for name, tc := range map[string]struct {
		refused error
		reads   []int
		fails   bool
	}{
		"served":        {reads: []int{100}},
		"502":           {refused: errBadGateway, reads: []int{100, 50, 50}},
		"other failure": {refused: errors.New("HTTP 500"), reads: []int{100}, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			var reads []int
			api := readerFunc(func(_ context.Context, endpoint string, target any) error {
				parsed, err := url.Parse(endpoint)
				if err != nil {
					return err
				}
				size, _ := strconv.Atoi(parsed.Query().Get("per_page"))
				page, _ := strconv.Atoi(parsed.Query().Get("page"))
				reads = append(reads, size)
				if size == 100 && tc.refused != nil {
					return readError{tc.refused}
				}
				start, end := min((page-1)*size, len(all)), min(page*size, len(all))
				return copyResponse(map[string]any{"total_count": len(all), "jobs": all[start:end]}, target)
			})
			got, err := (&resolver{api: api}).jobs(context.Background(), source)
			if (err != nil) != tc.fails || !slices.Equal(reads, tc.reads) || (!tc.fails && len(got) != len(all)) {
				t.Fatalf("jobs %d, reads %v, err %v", len(got), reads, err)
			}
		})
	}
}

type readerFunc func(context.Context, string, any) error

func (f readerFunc) read(ctx context.Context, endpoint string, target any) error {
	return f(ctx, endpoint, target)
}

// The fallback depends on gh's status text reaching the sentinel, not the output.
func TestGitHubCLIMarksBadGateway(t *testing.T) {
	for status, want := range map[string]bool{"502": true, "500": false} {
		binary := filepath.Join(t.TempDir(), "gh")
		if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 'gh: Server Error (HTTP "+status+")' >&2\nexit 1\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		var target any
		err := githubCLI{binary: binary}.read(t.Context(), "repos/o/r", &target)
		if err == nil || errors.Is(err, errBadGateway) != want {
			t.Fatalf("HTTP %s: %v", status, err)
		}
	}
}
