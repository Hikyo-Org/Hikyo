package main

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"
)

const maxPages = 20

type repository struct {
	ID            int64  `json:"id"`
	FullName      string `json:"full_name"`
	DefaultBranch string `json:"default_branch"`
	Fork          bool   `json:"fork"`
}

type workflow struct {
	ID    int64  `json:"id"`
	Path  string `json:"path"`
	Name  string `json:"name"`
	State string `json:"state"`
}

type workflowReference struct {
	Path string `json:"path"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
}

type run struct {
	ID             int64               `json:"id"`
	Attempt        int64               `json:"run_attempt"`
	WorkflowID     int64               `json:"workflow_id"`
	Name           string              `json:"name"`
	Path           string              `json:"path"`
	Event          string              `json:"event"`
	HeadSHA        string              `json:"head_sha"`
	HeadBranch     string              `json:"head_branch"`
	Status         string              `json:"status"`
	Conclusion     string              `json:"conclusion"`
	StartedAt      string              `json:"run_started_at"`
	Repository     repository          `json:"repository"`
	HeadRepository repository          `json:"head_repository"`
	References     []workflowReference `json:"referenced_workflows"`
}

type producer struct {
	File, Name, Branch string
	Events             []string
	Queue, Legacy      bool
	// Dev is the dev-push producer: its plan leaves race to the daily dev-tip run and the queue.
	Dev bool
	// Tested is set for a macOS run only: the commit it tested, which its run name carries.
	// The run's own head SHA is main's head when it started.
	Tested string
}

var mainProducers = []producer{
	{File: "ci-merge-group.yml", Name: "trusted-merge-ci", Events: []string{"merge_group"}, Queue: true},
	{File: "ci-main.yml", Name: "ci-main", Branch: "main", Events: []string{"workflow_dispatch", "schedule"}},
	{File: "ci.yml", Name: "ci", Branch: "main", Events: []string{"push", "workflow_dispatch"}, Legacy: true},
}

var devProducer = producer{File: "ci-dev.yml", Name: "ci-dev", Branch: "dev", Events: []string{"push"}, Dev: true}

// macOSProducer runs the macOS tests of one commit, daily or dispatched, outside the
// validation graph (docs/adr/ci-coverage-cuts.md, cut 5). Only a stable release asks for it.
func macOSProducer(commit string) producer {
	return producer{File: "macos-scan.yml", Name: "macos-scan", Branch: "main", Events: []string{"schedule", "workflow_dispatch"}, Tested: commit}
}

type selectedRun struct {
	run      run
	producer producer
	workflow workflow
}

type resolver struct {
	api       reader
	requested string
	repo      repository
	mainHead  string
	authority string
	files     map[string][]byte
}

func (r *resolver) endpoint(path string) string { return "repos/" + r.repo.FullName + "/" + path }

func (r *resolver) initialize(ctx context.Context, authority string) error {
	if err := r.api.read(ctx, "repos/"+r.requested, &r.repo); err != nil {
		return err
	}
	if r.repo.ID <= 0 || !validRepository(r.repo.FullName) || !strings.EqualFold(r.repo.FullName, r.requested) || r.repo.DefaultBranch != "main" || r.repo.Fork {
		return errors.New("source proof requires the canonical non-fork repository with main as default")
	}
	mainHead, err := r.branch(ctx, "main")
	if err != nil {
		return err
	}
	r.mainHead, r.authority = mainHead, authority
	if r.authority == "" {
		r.authority = mainHead
	}
	if err := r.ancestor(ctx, r.authority, mainHead); err != nil {
		return fmt.Errorf("approved authority is not on main: %w", err)
	}
	r.files = map[string][]byte{}
	return nil
}

// A candidate is only eligible to enter the queue. It cannot issue a proof.
func (r *resolver) candidate(ctx context.Context, opt options) error {
	if err := r.initialize(ctx, opt.Authority); err != nil {
		return err
	}
	head, err := r.branch(ctx, "dev")
	if err != nil {
		return err
	}
	if head != opt.Commit || r.mainHead != opt.Authority {
		return errors.New("promotion candidate or main authority changed")
	}
	_, err = r.configuration(ctx, head, ".github/workflows/ci-dev.yml", policyPaths)
	return err
}

func (r *resolver) resolve(ctx context.Context, opt options) (proof, error) {
	var empty proof
	if err := r.initialize(ctx, opt.Authority); err != nil {
		return empty, err
	}
	var err error
	var selected selectedRun
	if opt.Mode == "dev" {
		selected, err = r.selectDev(ctx, opt)
	} else if err = r.ancestor(ctx, opt.Commit, r.mainHead); err == nil {
		if opt.Mode == "macos" {
			selected, err = r.selectMacOS(ctx, opt.Commit)
		} else {
			selected, err = r.selectMain(ctx, opt.Commit)
		}
	}
	if err != nil {
		return empty, err
	}
	configuration, jobs, err := r.verify(ctx, selected)
	if err != nil {
		return empty, err
	}
	// Read the other runs first: the checks below then cover the time it takes.
	var dev, race selectedRun
	var bases []selectedRun
	last, lastJobs := selected, jobs
	if narrowedRace(selected, jobs) {
		// A tag names one commit for good, so its proof must not need the runs of others.
		if opt.FullRace {
			return empty, errors.New("this commit's own run raced only some packages")
		}
		if bases, lastJobs, err = r.racedBase(ctx, selected); err != nil {
			return empty, fmt.Errorf("narrowed race: %w", err)
		}
		race = bases[len(bases)-1]
		last = race
	}
	if narrowedPromotion(last, lastJobs) {
		if dev, err = r.promotedSource(ctx, last); err != nil {
			return empty, fmt.Errorf("narrowed promotion: %w", err)
		}
	}
	for _, base := range bases {
		if err := r.reselect(ctx, "main", base.run.HeadSHA, base); err != nil {
			return empty, fmt.Errorf("narrowed race: base %s: %w", base.run.HeadSHA, err)
		}
	}
	if dev.run.ID != 0 {
		if err := r.reselect(ctx, "dev", dev.run.HeadSHA, dev); err != nil {
			return empty, fmt.Errorf("narrowed promotion: %w", err)
		}
	}
	commit := selected.run.HeadSHA
	if opt.Mode == "macos" {
		commit = opt.Commit
	}
	if err := r.reselect(ctx, opt.Mode, commit, selected); err != nil {
		return empty, err
	}
	finalJobs, err := r.jobs(ctx, selected.run)
	if err != nil {
		return empty, err
	}
	if err := validateJobs(selected, finalJobs); err != nil {
		return empty, err
	}
	if narrowedPromotion(selected, finalJobs) != narrowedPromotion(selected, jobs) || narrowedRace(selected, finalJobs) != narrowedRace(selected, jobs) {
		return empty, errors.New("selected full-validation jobs changed during verification")
	}
	finalMain, err := r.branch(ctx, "main")
	var read readError
	if errors.As(err, &read) {
		return empty, err
	}
	if err != nil || finalMain != r.mainHead {
		// A moving main says nothing about the commit: "could not look", retried by the next run.
		return empty, readError{errors.New("main authority moved during source verification; retry with a fresh snapshot")}
	}
	var finalRepo repository
	if err := r.api.read(ctx, "repos/"+r.repo.FullName, &finalRepo); err != nil {
		return empty, err
	}
	if finalRepo != r.repo {
		return empty, readError{errors.New("repository authority changed during source verification")}
	}
	return proof{
		Schema: proofSchema, Repository: r.repo.FullName, RepositoryID: r.repo.ID,
		Commit: commit, Ref: "refs/heads/" + selected.run.HeadBranch,
		WorkflowPath: selected.run.Path, Event: selected.run.Event,
		RunID: selected.run.ID, RunAttempt: selected.run.Attempt, WorkflowID: selected.run.WorkflowID,
		AuthorityCommit: r.authority, ConfigurationSHA256: configuration,
		DevCommit: dev.run.HeadSHA, DevRunID: dev.run.ID, DevRunAttempt: dev.run.Attempt,
		RaceCommit: race.run.HeadSHA, RaceRunID: race.run.ID, RaceRunAttempt: race.run.Attempt,
	}, nil
}

// queueBase is the main commit a merge group was built on: its first parent.
func queueBase(selected selectedRun) string {
	return selected.run.HeadBranch[len(selected.run.HeadBranch)-40:]
}

// maxNarrowedRuns bounds the narrowed queue runs between a commit and the run that
// raced everything. plan-merge-group.sh plans no longer chain.
const maxNarrowedRuns = 5

// racedBase follows a narrowed queue run back to the run that raced every package,
// and returns the runs of its bases with that one, and its jobs, last
// (docs/adr/ci-coverage-cuts.md, cut 8). Each run on the way raced what its own
// change could affect, so together they cover the landed commit. All of them must
// still be green under the definitions the landed commit uses, and must have chosen
// the packages with approved main's selector.
func (r *resolver) racedBase(ctx context.Context, selected selectedRun) (bases []selectedRun, last []job, err error) {
	approved, err := r.file(ctx, packageSelector, r.authority)
	if err != nil {
		return nil, nil, err
	}
	for range maxNarrowedRuns {
		used, err := r.file(ctx, packageSelector, queueBase(selected))
		if err != nil {
			return nil, nil, err
		}
		if !bytes.Equal(approved, used) {
			return nil, nil, fmt.Errorf("package selector differs from approved main: %s", packageSelector)
		}
		base, err := r.selectMain(ctx, queueBase(selected))
		if err != nil {
			return nil, nil, fmt.Errorf("base %s: %w", queueBase(selected), err)
		}
		_, jobs, err := r.verify(ctx, base)
		if err != nil {
			return nil, nil, fmt.Errorf("base %s: %w", queueBase(selected), err)
		}
		bases = append(bases, base)
		if !narrowedRace(base, jobs) {
			return bases, jobs, nil
		}
		selected = base
	}
	return nil, nil, errors.New("too many narrowed queue runs since the last complete race")
}

// reselect resolves the same exact commit again, not the moving dev tip or a new
// "latest green" selection. Newer failed runs/attempts must invalidate selected.
func (r *resolver) reselect(ctx context.Context, mode, commit string, selected selectedRun) error {
	var final selectedRun
	var err error
	switch mode {
	case "dev":
		final, err = r.selectDev(ctx, options{Mode: "dev", Commit: commit})
	case "macos":
		final, err = r.selectMacOS(ctx, commit)
	default:
		final, err = r.selectMain(ctx, commit)
	}
	// A failed read is not a verdict: it keeps its class. Only a definite change is "not green".
	// A macOS run that began to work or failed meanwhile keeps its name.
	var read readError
	var refusal macOSRefusal
	if errors.As(err, &read) || errors.As(err, &refusal) {
		return err
	}
	if err != nil || !reflect.DeepEqual(selected, final) {
		return errors.New("selected full-validation run or attempt changed during verification")
	}
	return nil
}

// promotedSource finds the other half of a narrowed promotion's proof: the
// complete dev push run of the promoted commit, whose tree is the landed one
// (docs/adr/ci-coverage-cuts.md, cut 7). The queue base decided the narrowing, so
// both runs must have used the base's definitions, whatever authority was asked.
func (r *resolver) promotedSource(ctx context.Context, selected selectedRun) (selectedRun, error) {
	var none selectedRun
	base := queueBase(selected)
	landed, err := r.commit(ctx, selected.run.HeadSHA)
	if err != nil {
		return none, err
	}
	if len(landed.Parents) != 2 || landed.Parents[0].SHA != base {
		return none, errors.New("landed commit is not one pull request merged on its queue base")
	}
	promoted, err := r.commit(ctx, landed.Parents[1].SHA)
	if err != nil {
		return none, err
	}
	if promoted.Tree.SHA != landed.Tree.SHA {
		return none, errors.New("landed tree differs from the promoted dev commit")
	}
	dev, err := r.selectDev(ctx, options{Mode: "dev", Commit: promoted.SHA})
	if err != nil {
		return none, err
	}
	queue := *r
	queue.authority = base
	if _, err := queue.configuration(ctx, selected.run.HeadSHA, selected.workflow.Path, policyPaths); err != nil {
		return none, err
	}
	if _, _, err := queue.verify(ctx, dev); err != nil {
		return none, err
	}
	return dev, nil
}

type object struct {
	SHA string `json:"sha"`
}

type commit struct {
	SHA     string   `json:"sha"`
	Tree    object   `json:"tree"`
	Parents []object `json:"parents"`
}

func (r *resolver) commit(ctx context.Context, sha string) (commit, error) {
	var c commit
	if !shaPattern.MatchString(sha) {
		return c, errors.New("invalid commit identity")
	}
	if err := r.api.read(ctx, r.endpoint("git/commits/"+sha), &c); err != nil {
		return c, err
	}
	if c.SHA != sha || !shaPattern.MatchString(c.Tree.SHA) {
		return c, errors.New("invalid immutable commit identity")
	}
	return c, nil
}

func (r *resolver) branch(ctx context.Context, name string) (string, error) {
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := r.api.read(ctx, r.endpoint("git/ref/heads/"+url.PathEscape(name)), &ref); err != nil {
		return "", err
	}
	if ref.Ref != "refs/heads/"+name || ref.Object.Type != "commit" || !shaPattern.MatchString(ref.Object.SHA) {
		return "", errors.New("invalid immutable branch identity")
	}
	return ref.Object.SHA, nil
}

func (r *resolver) ancestor(ctx context.Context, base, head string) error {
	if !shaPattern.MatchString(base) || !shaPattern.MatchString(head) {
		return errors.New("invalid ancestry source")
	}
	var compare struct {
		Status string `json:"status"`
		Base   struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := r.api.read(ctx, r.endpoint("compare/"+base+"..."+head), &compare); err != nil {
		return err
	}
	if compare.Base.SHA != base || compare.MergeBase.SHA != base || (compare.Status != "ahead" && compare.Status != "identical") {
		return errors.New("source is not an ancestor of the protected branch")
	}
	return nil
}

func (r *resolver) loadWorkflow(ctx context.Context, p producer) (workflow, error) {
	var w workflow
	if err := r.api.read(ctx, r.endpoint("actions/workflows/"+p.File), &w); err != nil {
		return w, err
	}
	if w.ID <= 0 || w.Path != ".github/workflows/"+p.File || w.Name != p.Name || w.State == "" {
		return w, errors.New("unapproved producer workflow")
	}
	return w, nil
}

func (r *resolver) runs(ctx context.Context, p producer, w workflow, commit string) ([]run, error) {
	query := "actions/workflows/" + p.File + "/runs?per_page=100"
	if commit != "" {
		query += "&head_sha=" + commit
	}
	if p.Branch != "" {
		query += "&branch=" + p.Branch
	}
	if len(p.Events) == 1 {
		query += "&event=" + p.Events[0]
	}
	if p.Tested != "" {
		// This listing spans all commits, and GitHub returns at most 1,000 runs of one. A pass
		// older than a year no longer counts; the commit can be dispatched again.
		query += "&created=%3E%3D" + time.Now().AddDate(-1, 0, 0).Format(time.DateOnly)
	}
	var all []run
	seen := map[int64]bool{}
	total := -1
	for page := 1; page <= maxPages; page++ {
		var response struct {
			Total int   `json:"total_count"`
			Runs  []run `json:"workflow_runs"`
		}
		if err := r.api.read(ctx, r.endpoint(fmt.Sprintf("%s&page=%d", query, page)), &response); err != nil {
			return nil, err
		}
		if response.Runs == nil || response.Total < 0 || response.Total > maxPages*100 || len(response.Runs) > 100 || (total >= 0 && response.Total != total) {
			return nil, errors.New("incomplete or changing workflow-run pagination")
		}
		total = response.Total
		for _, current := range response.Runs {
			if seen[current.ID] || r.validateRun(current, p, w, commit) != nil {
				return nil, errors.New("duplicated or invalid producer run")
			}
			seen[current.ID] = true
			all = append(all, current)
		}
		if len(all) > total || (len(response.Runs) < 100 && len(all) != total) {
			return nil, errors.New("workflow-run list does not conserve total_count")
		}
		if len(all) == total {
			return all, nil
		}
	}
	return nil, errors.New("workflow-run history exceeds bounded complete discovery")
}

func (r *resolver) validateRun(current run, p producer, w workflow, commit string) error {
	// A macOS run is named after the commit it tested, so selectMacOS matches its name.
	if current.ID <= 0 || current.Attempt <= 0 || current.WorkflowID != w.ID || (p.Tested == "" && current.Name != p.Name) || current.Path != w.Path ||
		!shaPattern.MatchString(current.HeadSHA) || (commit != "" && current.HeadSHA != commit) || !validStart(current.StartedAt) ||
		!equalRepository(current.Repository, r.repo) || !equalRepository(current.HeadRepository, r.repo) || current.HeadRepository.Fork {
		return errors.New("invalid producer identity")
	}
	event := false
	for _, expected := range p.Events {
		event = event || current.Event == expected
	}
	if !event {
		return errors.New("producer event is not approved")
	}
	if p.Queue {
		if !regexpQueue.MatchString(current.HeadBranch) {
			return errors.New("unsupported main merge-group topology")
		}
	} else if current.HeadBranch != p.Branch {
		return errors.New("producer branch is not approved")
	}
	return nil
}

func latest(runs []selectedRun) (selectedRun, error) {
	if len(runs) == 0 {
		return selectedRun{}, errors.New("no qualifying full-validation source run")
	}
	// A rerun keeps its run ID, so only the latest attempt's start orders
	// executions. RFC 3339 UTC seconds from the API compare as parsed times.
	started := func(r selectedRun) time.Time {
		t, _ := time.Parse(time.RFC3339, r.run.StartedAt)
		return t
	}
	sort.Slice(runs, func(i, j int) bool {
		if a, b := started(runs[i]), started(runs[j]); !a.Equal(b) {
			return a.After(b)
		}
		return runs[i].run.ID > runs[j].run.ID
	})
	if len(runs) > 1 && runs[0].run.ID == runs[1].run.ID {
		return selectedRun{}, errors.New("ambiguous source run")
	}
	// One-second timestamps cannot order a same-second tie; never let it hide an
	// unsuccessful execution behind a success.
	for _, tied := range runs[1:] {
		if started(tied).Equal(started(runs[0])) && (tied.run.Status != "completed" || tied.run.Conclusion != "success") {
			return selectedRun{}, errors.New("ambiguous source run order")
		}
	}
	return runs[0], nil
}

func validStart(value string) bool {
	_, err := time.Parse(time.RFC3339, value)
	return err == nil
}

func (r *resolver) selectMain(ctx context.Context, commit string) (selectedRun, error) {
	var candidates []selectedRun
	for _, p := range mainProducers {
		w, err := r.loadWorkflow(ctx, p)
		if err != nil {
			return selectedRun{}, err
		}
		runs, err := r.runs(ctx, p, w, commit)
		if err != nil {
			return selectedRun{}, err
		}
		for _, current := range runs {
			candidates = append(candidates, selectedRun{current, p, w})
		}
	}
	chosen, err := latest(candidates)
	if err != nil {
		return chosen, err
	}
	return r.liveRun(ctx, chosen)
}

// selectMacOS finds the newest macOS run that tested commit. A daily run without a verdict
// does not hide the run before it; a dispatched one does.
func (r *resolver) selectMacOS(ctx context.Context, commit string) (selectedRun, error) {
	p := macOSProducer(commit)
	w, err := r.loadWorkflow(ctx, p)
	if err != nil {
		return selectedRun{}, err
	}
	var found []run
	for _, event := range p.Events {
		// One foreign run makes runs refuse a listing, and a fork's pull request can add a run of
		// this file that reports branch main. It cannot add one with these events.
		single := p
		single.Events = []string{event}
		runs, err := r.runs(ctx, single, w, "")
		if err != nil {
			return selectedRun{}, err
		}
		found = append(found, runs...)
	}
	found = slices.DeleteFunc(found, func(current run) bool { return current.Name != p.Name+" "+commit })
	if len(found) == 0 {
		return selectedRun{}, macOSRefusal("there is no macOS run of this commit from the last year; dispatch one and wait for it to pass")
	}
	candidates := selectedRuns(found, p, w)
	// An outdated list can show a run from before its rerun, and rank it below a pass.
	for _, candidate := range candidates {
		if err := r.unchanged(ctx, candidate); err != nil {
			var read readError
			if errors.As(err, &read) {
				return selectedRun{}, err
			}
			return selectedRun{}, macOSRefusal(fmt.Sprintf("macOS run %d changed while it was being read; repeat this after a minute", candidate.run.ID))
		}
		if candidate.run.Status != "completed" {
			if _, _, err := r.macOSJobs(ctx, candidate.run, candidate.run.Attempt); err != nil {
				return selectedRun{}, err
			}
		}
	}
	all := slices.Clone(candidates)
	chosen, err := latest(candidates)
	for err == nil && chosen.run.Event == "schedule" && (chosen.run.Status != "completed" || chosen.run.Conclusion != "success") {
		var undecided bool
		if undecided, err = r.undecided(ctx, chosen); err != nil || !undecided {
			break
		}
		candidates = slices.DeleteFunc(candidates, func(current selectedRun) bool { return current.run.ID == chosen.run.ID })
		if len(candidates) == 0 {
			return selectedRun{}, macOSRefusal(fmt.Sprintf("macOS run %d of this commit has not tested it and there is no other; wait until it has passed if it still waits for a Mac, otherwise dispatch a new run and wait for it to pass", chosen.run.ID))
		}
		chosen, err = latest(candidates)
	}
	if err != nil {
		return chosen, err
	}
	// A tag named main also reports branch main: the definition that ran must be in main's history.
	if err := r.ancestor(ctx, chosen.run.HeadSHA, r.mainHead); err != nil {
		return chosen, err
	}
	if chosen.run.Status != "completed" {
		return chosen, macOSRefusal(fmt.Sprintf("macOS run %d is the newest run of this commit and is not finished; wait for it to pass", chosen.run.ID))
	}
	if chosen.run.Conclusion != "success" {
		return chosen, macOSRefusal(fmt.Sprintf("macOS run %d is the newest run of this commit and did not pass; if its test job got no Mac, re-run its failed jobs, otherwise find the cause: release a newer commit if it is in the commit, or dispatch a new run and wait for it to pass", chosen.run.ID))
	}
	if chosen, err = r.liveRun(ctx, chosen); err != nil {
		return chosen, err
	}
	return chosen, r.refuseFailed(ctx, all, chosen)
}

// macOSRefusal names the macOS run that stands against a release and says what helps.
type macOSRefusal string

func (reason macOSRefusal) Error() string { return string(reason) }

// macOSJobs reads one attempt of a macOS run and whether that attempt is over. It refuses while
// the tests run, whenever the run started: nothing may be signed or published just before a
// verdict. An unknown state counts as working.
func (r *resolver) macOSJobs(ctx context.Context, listed run, attempt int64) ([]job, bool, error) {
	finished := attempt < listed.Attempt || listed.Status == "completed"
	listed.Attempt = attempt
	jobs, err := r.jobs(ctx, listed)
	if err == nil && !finished && slices.ContainsFunc(jobs, func(current job) bool {
		return current.Name == "scan" && current.Status != "completed" && !waitsForRunner(current)
	}) {
		err = macOSRefusal(fmt.Sprintf("macOS run %d is testing this commit; wait until it is finished, then start this step again", listed.ID))
	}
	return jobs, finished, err
}

// refuseFailed refuses a pass unless every failure of the same commit's macOS tests ended before
// the pass did. Runs are ranked by their start, so one that waited long for its Mac can fail
// after a pass that ranks above it. The scan's own end counts: other jobs can end much later.
func (r *resolver) refuseFailed(ctx context.Context, candidates []selectedRun, pass selectedRun) error {
	jobs, err := r.jobs(ctx, pass.run)
	if err != nil {
		return err
	}
	var passed time.Time
	for _, current := range jobs {
		if current.Name == "scan" {
			passed, _ = time.Parse(time.RFC3339Nano, current.CompletedAt) // zero: every failure counts
		}
	}
	for _, candidate := range candidates {
		for attempt := int64(1); attempt <= candidate.run.Attempt; attempt++ {
			jobs, finished, err := r.macOSJobs(ctx, candidate.run, attempt)
			if err != nil {
				return err
			}
			if len(jobs) == 0 { // GitHub lists none for a run that another one held back
				continue
			}
			scans := slices.DeleteFunc(slices.Clone(jobs), func(current job) bool { return current.Name != "scan" })
			if len(scans) == 1 && scanHarmless(candidate, scans[0], jobs, finished) {
				continue
			}
			var ended time.Time
			if len(scans) == 1 {
				ended, _ = time.Parse(time.RFC3339Nano, scans[0].CompletedAt)
			}
			if ended.IsZero() {
				return macOSRefusal(fmt.Sprintf("macOS run %d did not pass and does not say when, so no new run can outrank it; release a newer commit", candidate.run.ID))
			}
			if !ended.Before(passed) {
				return macOSRefusal(fmt.Sprintf("the tests of macOS run %d did not pass, and not clearly before run %d passed; find the cause: release a newer commit if it is in the commit, or dispatch a new run and wait for it to pass", candidate.run.ID, pass.run.ID))
			}
		}
	}
	return nil
}

// undecided reads every attempt of a daily macOS run: a rerun that got no runner must not hide
// an earlier attempt that failed.
func (r *resolver) undecided(ctx context.Context, selected selectedRun) (bool, error) {
	for attempt := int64(1); attempt <= selected.run.Attempt; attempt++ {
		jobs, finished, err := r.macOSJobs(ctx, selected.run, attempt)
		if err != nil {
			return false, err
		}
		if !scanUndecided(selected, jobs, finished) {
			return false, nil
		}
	}
	return true, nil
}

func (r *resolver) selectDev(ctx context.Context, opt options) (selectedRun, error) {
	devHead, err := r.branch(ctx, "dev")
	if err != nil {
		return selectedRun{}, err
	}
	w, err := r.loadWorkflow(ctx, devProducer)
	if err != nil {
		return selectedRun{}, err
	}
	if opt.Commit == "" {
		return r.latestDev(ctx, w)
	}
	runs, err := r.runs(ctx, devProducer, w, opt.Commit)
	if err != nil {
		return selectedRun{}, err
	}
	chosen, err := latest(selectedRuns(runs, devProducer, w))
	if err != nil {
		return chosen, err
	}
	if err := r.ancestor(ctx, chosen.run.HeadSHA, devHead); err != nil {
		return chosen, err
	}
	return r.liveRun(ctx, chosen)
}

// Search an authenticated descending prefix, then perform complete exact-SHA
// discovery. The repository's lifetime dev history need not fit a fixed page
// limit, while a missing page or newer same-SHA failure still cannot be hidden.
func (r *resolver) latestDev(ctx context.Context, w workflow) (selectedRun, error) {
	seenCommit := map[string]bool{}
	previousID := int64(0)
	total, visited := -1, 0
	for page := 1; page <= maxPages; page++ {
		var response struct {
			Total int   `json:"total_count"`
			Runs  []run `json:"workflow_runs"`
		}
		endpoint := fmt.Sprintf("actions/workflows/ci-dev.yml/runs?per_page=100&branch=dev&event=push&page=%d", page)
		if err := r.api.read(ctx, r.endpoint(endpoint), &response); err != nil {
			return selectedRun{}, err
		}
		if response.Runs == nil || response.Total < 0 || len(response.Runs) > 100 || (total >= 0 && response.Total != total) || visited+len(response.Runs) > response.Total || (len(response.Runs) < 100 && visited+len(response.Runs) != response.Total) {
			return selectedRun{}, errors.New("incomplete or changing dev source discovery")
		}
		total = response.Total
		for _, candidate := range response.Runs {
			if r.validateRun(candidate, devProducer, w, "") != nil || (previousID != 0 && candidate.ID >= previousID) {
				return selectedRun{}, errors.New("invalid or unordered dev source history")
			}
			previousID = candidate.ID
			if seenCommit[candidate.HeadSHA] {
				continue
			}
			seenCommit[candidate.HeadSHA] = true
			if candidate.Status != "completed" || candidate.Conclusion != "success" {
				continue
			}
			jobs, err := r.jobs(ctx, candidate)
			if err != nil {
				return selectedRun{}, err
			}
			if narrowedPlan(jobs) {
				continue
			}
			return r.selectDev(ctx, options{Mode: "dev", Commit: candidate.HeadSHA})
		}
		visited += len(response.Runs)
		if visited == total {
			break
		}
	}
	return selectedRun{}, errors.New("no completed successful dev source in bounded recent discovery")
}

func selectedRuns(runs []run, p producer, w workflow) []selectedRun {
	result := make([]selectedRun, 0, len(runs))
	for _, current := range runs {
		result = append(result, selectedRun{current, p, w})
	}
	return result
}

// unchanged refuses a listed run that is no longer what GitHub reports for it.
func (r *resolver) unchanged(ctx context.Context, selected selectedRun) error {
	var live run
	if err := r.api.read(ctx, r.endpoint(fmt.Sprintf("actions/runs/%d", selected.run.ID)), &live); err != nil {
		return err
	}
	if r.validateRun(live, selected.producer, selected.workflow, selected.run.HeadSHA) != nil || !reflect.DeepEqual(live, selected.run) {
		return errors.New("run identity or latest attempt changed after discovery")
	}
	return nil
}

func (r *resolver) liveRun(ctx context.Context, selected selectedRun) (selectedRun, error) {
	if selected.workflow.State != "active" {
		return selected, errors.New("selected full-validation producer is disabled")
	}
	if err := r.unchanged(ctx, selected); err != nil {
		return selected, err
	}
	var attempt run
	if err := r.api.read(ctx, r.endpoint(fmt.Sprintf("actions/runs/%d/attempts/%d", selected.run.ID, selected.run.Attempt)), &attempt); err != nil {
		return selected, err
	}
	if !reflect.DeepEqual(attempt, selected.run) || attempt.Status != "completed" || attempt.Conclusion != "success" {
		return selected, errors.New("latest exact-source full-validation attempt is not successful")
	}
	return selected, nil
}

func (r *resolver) file(ctx context.Context, path, commit string) ([]byte, error) {
	key := commit + ":" + path
	if data, ok := r.files[key]; ok {
		return data, nil
	}
	var content struct {
		Type     string `json:"type"`
		Path     string `json:"path"`
		SHA      string `json:"sha"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := r.api.read(ctx, r.endpoint("contents/"+path+"?ref="+commit), &content); err != nil {
		return nil, err
	}
	if content.Type != "file" || content.Path != path || content.Encoding != "base64" || !shaPattern.MatchString(content.SHA) {
		return nil, errors.New("invalid immutable source file metadata")
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(content.Content, "\n", ""))
	if err != nil || len(data) == 0 || len(data) > 1<<20 {
		return nil, errors.New("invalid immutable source file content")
	}
	encoded := append([]byte(fmt.Sprintf("blob %d\x00", len(data))), data...)
	digest := sha1.Sum(encoded)
	if hex.EncodeToString(digest[:]) != content.SHA {
		return nil, errors.New("immutable source blob hash mismatch")
	}
	r.files[key] = data
	return data, nil
}

// Definitions of the validation graph. A path must exist at main, or proof for an
// already landed commit could not read it. prepare-image-root.sh is the one
// release script the graph runs; nightly publication is not part of it.
var policyPaths = []string{
	".github/workflows/ci.yml", ".github/workflows/floor-bench.yml",
	"scripts/ci/ci-job-registry.json", "scripts/ci/check-required-jobs.sh",
	"scripts/ci/classify-changed-paths.sh", "scripts/ci/plan-merge-group.sh",
	"scripts/ci/analysis-shards-go/main.go", "scripts/ci/test-race-packages.sh",
	"scripts/ci/test-core-packages.sh", "scripts/release/prepare-image-root.sh",
}

// definitionDiffers is the path of a definition that is not main's approved one.
type definitionDiffers string

func (path definitionDiffers) Error() string {
	return "source validation definition differs from approved main: " + string(path)
}

// packageSelector chooses what a narrowed race runs. It is not in policyPaths because
// no dev push uses it; racedBase compares it instead.
const packageSelector = "scripts/ci/go-affected-packages.sh"

func (r *resolver) verify(ctx context.Context, selected selectedRun) (string, []job, error) {
	if err := validateReferences(r.repo.FullName, selected); err != nil {
		return "", nil, err
	}
	paths := policyPaths
	if selected.producer.Tested != "" {
		paths = nil // a macOS run executes nothing of the validation graph
	}
	digest, err := r.configuration(ctx, selected.run.HeadSHA, selected.workflow.Path, paths)
	var differs definitionDiffers
	if selected.producer.Tested != "" && errors.As(err, &differs) {
		return "", nil, macOSRefusal(fmt.Sprintf("macOS run %d does not prove main's current tests, because %s changed; dispatch a new run and wait for it to pass", selected.run.ID, string(differs)))
	}
	if err != nil {
		return "", nil, err
	}
	jobs, err := r.jobs(ctx, selected.run)
	if err != nil {
		return "", nil, err
	}
	if err := validateJobs(selected, jobs); err != nil {
		return "", nil, err
	}
	return digest, jobs, nil
}

func (r *resolver) configuration(ctx context.Context, commit, workflowPath string, policy []string) (string, error) {
	paths := append(append([]string{}, policy...), workflowPath)
	sort.Strings(paths)
	configuration := sha256.New()
	previous := ""
	for _, path := range paths {
		if path == previous {
			continue
		}
		previous = path
		approved, err := r.file(ctx, path, r.authority)
		if err != nil {
			return "", err
		}
		actual, err := r.file(ctx, path, commit)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(approved, actual) {
			return "", definitionDiffers(path)
		}
		if path == "scripts/ci/ci-job-registry.json" {
			if err := validateRegistry(actual); err != nil {
				return "", err
			}
		}
		digest := sha256.Sum256(actual)
		fmt.Fprintf(configuration, "%s\x00%x\n", path, digest)
	}
	return hex.EncodeToString(configuration.Sum(nil)), nil
}

func validateReferences(repo string, selected selectedRun) error {
	wanted := map[string]bool{".github/workflows/floor-bench.yml": false}
	if selected.producer.Tested != "" {
		wanted = nil // a macOS run calls no reusable workflow
	} else if !selected.producer.Legacy {
		wanted[".github/workflows/ci.yml"] = false
	}
	for _, reference := range selected.run.References {
		parts := strings.Split(reference.Path, "@")
		if len(parts) != 2 || !strings.HasPrefix(parts[0], repo+"/") || parts[1] != selected.run.HeadSHA || reference.SHA != selected.run.HeadSHA || reference.Ref != "refs/heads/"+selected.run.HeadBranch {
			return errors.New("reusable validation workflow source mismatch")
		}
		path := strings.TrimPrefix(parts[0], repo+"/")
		seen, ok := wanted[path]
		if !ok || seen {
			return errors.New("unexpected or duplicate reusable validation workflow")
		}
		wanted[path] = true
	}
	for _, seen := range wanted {
		if !seen {
			return errors.New("missing immutable reusable validation reference")
		}
	}
	return nil
}
