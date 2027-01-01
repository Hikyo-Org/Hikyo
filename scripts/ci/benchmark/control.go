package benchmark

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const botID = 41898282 // GitHub's github-actions[bot], not a display name.
const marker = "<!-- hikyo-benchmark "
const checkbox = "- [x] Run benchmark"
const creditCheckbox = "- [x] Use confirmed credit"

type pull struct {
	Number       int    `json:"number"`
	State        string `json:"state"`
	Draft        bool   `json:"draft"`
	ChangedFiles int    `json:"changed_files"`
	Head         struct {
		SHA  string `json:"sha"`
		Repo struct {
			FullName string `json:"full_name"`
		} `json:"repo"`
	} `json:"head"`
	Base struct {
		SHA string `json:"sha"`
	} `json:"base"`
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

type controlEvent struct {
	Action string `json:"action"`
	Number int    `json:"number"`
	Pull   pull   `json:"pull_request"`
	Issue  struct {
		Number int `json:"number"`
		Pull   *struct {
			URL string `json:"url"`
		} `json:"pull_request"`
	} `json:"issue"`
	Comment comment `json:"comment"`
	Sender  struct {
		Login string `json:"login"`
	} `json:"sender"`
	Changes struct {
		Body *struct {
			From string `json:"from"`
		} `json:"body"`
	} `json:"changes"`
	WorkflowRun benchmarkRun `json:"workflow_run"`
}

type request struct {
	head      string
	run       int64
	attempt   int
	workloads workloads
}

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	runTitlePattern   = regexp.MustCompile(`^pr-benchmark #([1-9][0-9]*)$`)
	headSHAPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var requestPattern = regexp.MustCompile(`^<!-- hikyo-benchmark head=([0-9a-f]{40}) run=([0-9]+) attempt=([0-9]+)(?: workloads=([0-9]+))? -->\n`)

func parseRequest(body string) (request, error) {
	parts := requestPattern.FindStringSubmatch(body)
	if parts == nil {
		return request{}, fmt.Errorf("invalid benchmark comment identity")
	}
	runID, err := strconv.ParseInt(parts[2], 10, 64)
	if err != nil {
		return request{}, err
	}
	attempt, err := strconv.Atoi(parts[3])
	if err != nil {
		return request{}, err
	}
	var selected workloads
	if parts[4] != "" {
		value, err := strconv.ParseUint(parts[4], 10, 8)
		if err != nil || workloads(value)&^allPRWorkloads != 0 {
			return request{}, fmt.Errorf("invalid benchmark workload selection")
		}
		selected = workloads(value)
	}
	return request{head: parts[1], run: runID, attempt: attempt, workloads: selected}, nil
}

func checked(body, line string) bool {
	for _, candidate := range strings.Split(body, "\n") {
		if candidate == line {
			return true
		}
	}
	return false
}

func readAPI(path string, target any) error {
	command := exec.Command("gh", "api", path)
	command.Stderr = os.Stderr
	raw, err := command.Output()
	if err != nil {
		return fmt.Errorf("GitHub read %s: %w", path, err)
	}
	if err := json.Unmarshal(raw, target); err != nil {
		return fmt.Errorf("GitHub decode %s: %w", path, err)
	}
	return nil
}

func writeAPI(method, path, body string) error {
	args := []string{"api", "--method", method, path}
	if body != "" {
		args = append(args, "--field", "body="+body)
	}
	command := exec.Command("gh", args...)
	var stderr bytes.Buffer
	command.Stderr = io.MultiWriter(os.Stderr, &stderr)
	if _, err := command.Output(); err != nil {
		if strings.Contains(stderr.String(), "(HTTP 404)") {
			err = fmt.Errorf("%w: %w", errNotFound, err)
		}
		return fmt.Errorf("GitHub write %s: %w", path, err)
	}
	return nil
}

// errNotFound marks a write the API answered with 404; gh's stderr stays in the
// job log and out of error text, which decline copies into the PR comment.
var errNotFound = errors.New("not found")

func currentPull(repository string, number int) (pull, error) {
	var pr pull
	if number <= 0 {
		return pr, fmt.Errorf("invalid PR number")
	}
	if err := readAPI(fmt.Sprintf("repos/%s/pulls/%d", repository, number), &pr); err != nil {
		return pr, err
	}
	if pr.Number != number || (pr.State != "open" && pr.State != "closed") || !headSHAPattern.MatchString(pr.Head.SHA) {
		return pr, fmt.Errorf("invalid live PR identity")
	}
	return pr, nil
}

// botComments is read-only: verify jobs hold only pull-requests: read. It
// returns the lowest-id marker comment and any higher-id duplicates.
func botComments(repository string, number int) (comment, []comment, error) {
	var pages [][]comment
	if err := api(fmt.Sprintf("repos/%s/issues/%d/comments?per_page=100", repository, number), &pages); err != nil {
		return comment{}, nil, err
	}
	if len(pages) == 0 {
		return comment{}, nil, fmt.Errorf("GitHub returned no comment-history pages")
	}
	var found comment
	var duplicates []comment
	for _, page := range pages {
		if page == nil {
			return comment{}, nil, fmt.Errorf("GitHub returned incomplete comment history")
		}
		for _, c := range page {
			if c.User.ID == botID && strings.HasPrefix(c.Body, marker) {
				if found.ID == 0 || c.ID < found.ID {
					found, c = c, found
				}
				if c.ID != 0 {
					duplicates = append(duplicates, c)
				}
			}
		}
	}
	return found, duplicates, nil
}

func botComment(repository string, number int) (comment, error) {
	c, _, err := botComments(repository, number)
	return c, err
}

// dedupeBotComments is called only by writers (prepare). Racing creators may
// each post once; all keep the lowest id and delete the rest. A 404 means
// another cleaner already deleted it.
func dedupeBotComments(repository string, duplicates []comment) error {
	for _, d := range duplicates {
		if d.ID <= 0 || d.User.ID != botID {
			return fmt.Errorf("refusing to delete a non-bot benchmark comment")
		}
		err := writeAPI("DELETE", fmt.Sprintf("repos/%s/issues/comments/%d", repository, d.ID), "")
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	return nil
}

func commentBody(pr pull, r request, status string) string {
	selection := "Workloads are selected from this head's changed files when admitted."
	if r.run != 0 {
		selection = "Selected workloads: " + r.workloads.description() + "."
	}
	return fmt.Sprintf("<!-- hikyo-benchmark head=%s run=%d attempt=%d workloads=%d -->\n### Performance: PR #%d\n\nHead `%s`.\n\n%s\n\n%s\n\n- [ ] Run benchmark\n- [ ] Use confirmed credit\n\nAffected performance workloads run automatically. Go walltime runs require projected usage to fit the shared 600-minute allowance. Browser-only changes run the Matrix check without a Macro allocation. A maintainer can also tick **Run benchmark** for this head; documentation-only manual requests run representative Go and browser workloads. Narrow helpers and historical comparisons remain in daily/main diagnostic coverage. Go comparisons use the available daily main baseline on the same Graviton hardware; inherited partial-run results are not fresh measurements. Browser checks retain timing samples as run artifacts. This is optional and does not replace required CI. One walltime request runs at a time.\n\nAutomatic, daily and normal requested walltime runs share a 600-minute rolling 32-day allowance. Automatic PR admission also projects recent requested usage plus daily coverage over 32 days. Tick **Use confirmed credit** first to permit up to 156 extra minutes (about $5) over the last 32 days; account credit must be confirmed by an administrator.\n", r.head, r.run, r.attempt, r.workloads, pr.Number, r.head[:12], status, selection)
}

const declined = "Benchmark declined: "

// idle reports that the comment holds no claim, tick or refusal, so nothing in
// it goes out of date when the head moves.
func idle(c comment, r request) bool {
	return r.run == 0 && !checked(c.Body, checkbox) && !checked(c.Body, creditCheckbox) && !strings.Contains(c.Body, declined)
}

func updateComment(repository string, c comment, body string) error {
	if c.ID <= 0 || c.User.ID != botID {
		return fmt.Errorf("refusing to edit a non-bot benchmark comment")
	}
	return writeAPI("PATCH", fmt.Sprintf("repos/%s/issues/comments/%d", repository, c.ID), body)
}

func prepare(repository string, e controlEvent) error {
	pr, err := currentPull(repository, e.Number)
	if err != nil {
		return err
	}
	if pr.State != "open" {
		return nil
	}
	c, duplicates, err := botComments(repository, pr.Number)
	if err != nil {
		return err
	}
	if err := dedupeBotComments(repository, duplicates); err != nil {
		return err
	}
	body := commentBody(pr, request{head: pr.Head.SHA}, "_No benchmark requested._ Until a benchmark run or a tick uses this comment, pushes do not update it. If the head above is outdated, tick **Run benchmark** once to refresh it, then make your selection again.")
	// reconcile keeps a comment already for the live head (and any admitted
	// request on it) and an idle one for any head: every edit wakes agents and
	// tools watching the PR. It resets a claim, result, refusal or tick left on
	// an older head.
	var reconcile func(c comment, retry bool) error
	reconcile = func(c comment, retry bool) error {
		if r, err := parseRequest(c.Body); err == nil && (r.head == pr.Head.SHA || idle(c, r)) {
			return nil
		}
		// shortcut: no compare-and-swap on comments; re-checking the live head
		// narrows, but does not close, a stale reset over a newer head's comment.
		if latest, err := currentPull(repository, pr.Number); err != nil || latest.State != "open" || latest.Head.SHA != pr.Head.SHA {
			return err
		}
		err := updateComment(repository, c, body)
		if !errors.Is(err, errNotFound) {
			return err
		}
		// A 404 means another cleaner deleted this duplicate. Reconcile the
		// new survivor once.
		// shortcut: one retry; a second deletion is left to the next writer.
		if !retry {
			return nil
		}
		next, _, err := botComments(repository, pr.Number)
		if err != nil || next.ID == 0 || next.ID == c.ID {
			return err
		}
		return reconcile(next, false)
	}
	if c.ID != 0 {
		return reconcile(c, true)
	}
	if err := writeAPI("POST", fmt.Sprintf("repos/%s/issues/%d/comments", repository, pr.Number), body); err != nil {
		return err
	}
	// Re-read: a concurrent creator may have posted first, possibly for an
	// older head, so the surviving lowest id is reconciled too.
	c, duplicates, err = botComments(repository, pr.Number)
	if err != nil {
		return err
	}
	if err := dedupeBotComments(repository, duplicates); err != nil {
		return err
	}
	if c.ID == 0 {
		return nil // Listing lag; the next writer reconciles.
	}
	return reconcile(c, true)
}

func authorizedRequest(repository string, e controlEvent) (pull, comment, bool, error) {
	if e.Action != "edited" || e.Issue.Pull == nil || e.Comment.User.ID != botID || e.Changes.Body == nil ||
		checked(e.Changes.Body.From, checkbox) || !checked(e.Comment.Body, checkbox) {
		return pull{}, comment{}, false, nil
	}
	if !regexp.MustCompile(`^[A-Za-z0-9-]+$`).MatchString(e.Sender.Login) {
		return pull{}, comment{}, false, fmt.Errorf("invalid request actor")
	}
	var permission struct {
		Permission string `json:"permission"`
	}
	if err := readAPI("repos/"+repository+"/collaborators/"+e.Sender.Login+"/permission", &permission); err != nil {
		return pull{}, comment{}, false, err
	}
	if permission.Permission != "admin" && permission.Permission != "maintain" && permission.Permission != "write" {
		return pull{}, comment{}, false, fmt.Errorf("benchmark requests require maintainer permission")
	}
	pr, err := currentPull(repository, e.Issue.Number)
	if err != nil {
		return pr, comment{}, false, err
	}
	c, err := botComment(repository, pr.Number)
	if err != nil {
		return pr, c, false, err
	}
	if c.ID != e.Comment.ID || c.Body != e.Comment.Body || pr.State != "open" {
		return pr, c, false, fmt.Errorf("benchmark request changed or PR closed while queued")
	}
	r, err := parseRequest(c.Body)
	if err != nil || r.head != pr.Head.SHA {
		return pr, c, false, fmt.Errorf("benchmark request is for a stale PR head")
	}
	return pr, c, true, nil
}

type benchmarkRun struct {
	ID         int64  `json:"id"`
	Head       string `json:"head_sha"`
	Title      string `json:"display_title"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`
}

func completedMeasurement(repository string, r benchmarkRun, selected workloads) error {
	var pages []struct {
		Jobs []job `json:"jobs"`
	}
	if err := api(fmt.Sprintf("repos/%s/actions/runs/%d/attempts/%d/jobs?per_page=100", repository, r.ID, r.Attempt), &pages); err != nil {
		return err
	}
	goDone, browserDone := !selected.goMeasurement(), !selected.browserMeasurement()
	for _, page := range pages {
		for _, j := range page.Jobs {
			if j.Status != "completed" || j.Conclusion != "success" || j.RunnerName == "" {
				continue
			}
			if j.Name == "Requested PR browser performance / Large matrix browser performance" {
				browserDone = true
			}
			for _, label := range j.Labels {
				if label == macroLabel {
					goDone = true
				}
			}
		}
	}
	if !goDone || !browserDone {
		return fmt.Errorf("the workflow did not complete its assigned measurements (walltime=%t, browser=%t)", goDone, browserDone)
	}
	return nil
}

func report(repository string, r benchmarkRun) error {
	if r.ID <= 0 || r.Attempt <= 0 || r.Event != "pull_request" || r.Status != "completed" {
		return fmt.Errorf("invalid benchmark completion identity")
	}
	parts := runTitlePattern.FindStringSubmatch(r.Title)
	if parts == nil {
		return fmt.Errorf("invalid PR benchmark run title")
	}
	number, err := strconv.Atoi(parts[1])
	if err != nil {
		return err
	}
	pr, err := currentPull(repository, number)
	if err != nil {
		return err
	}
	if pr.State != "open" || pr.Head.SHA != r.Head {
		return nil
	}
	c, err := botComment(repository, number)
	if err != nil {
		return err
	}
	if c.ID == 0 {
		return nil
	}
	identity, err := parseRequest(c.Body)
	if err != nil {
		return err
	}
	if identity.head != r.Head || identity.run != r.ID || identity.attempt != r.Attempt {
		return nil
	}
	conclusion := r.Conclusion
	var measurementError error
	if conclusion == "success" {
		if err := completedMeasurement(repository, r, identity.workloads); err != nil {
			measurementError = err
			conclusion = "not measured"
		}
	}
	link := fmt.Sprintf("https://github.com/%s/actions/runs/%d/attempts/%d", repository, r.ID, r.Attempt)
	if err := updateComment(repository, c, commentBody(pr, identity, "Benchmark **"+conclusion+"**. [Selected workload results]("+link+").")); err != nil {
		return err
	}
	return measurementError
}

func findRun(repository string, pr pull) (benchmarkRun, error) {
	var pages []struct {
		Runs []benchmarkRun `json:"workflow_runs"`
	}
	path := fmt.Sprintf("repos/%s/actions/workflows/pr-benchmark.yml/runs?event=pull_request&head_sha=%s&per_page=100", repository, pr.Head.SHA)
	if err := api(path, &pages); err != nil {
		return benchmarkRun{}, err
	}
	var found benchmarkRun
	for _, page := range pages {
		for _, r := range page.Runs {
			if r.Event == "pull_request" && r.Head == pr.Head.SHA && r.Title == fmt.Sprintf("pr-benchmark #%d", pr.Number) && r.ID > found.ID {
				found = r
			}
		}
	}
	if found.ID == 0 || found.Attempt < 1 {
		return found, fmt.Errorf("no exact-head PR benchmark workflow exists yet; wait for its initial check")
	}
	if found.Status != "completed" {
		return found, fmt.Errorf("the exact-head PR benchmark workflow is still running")
	}
	return found, nil
}

type workflowMismatchError struct {
	workflow string
}

func (e *workflowMismatchError) Error() string {
	return fmt.Sprintf("PR benchmark workflow %s must match main; update the PR from main or merge workflow changes before benchmarking", e.workflow)
}

func checkWorkflow(repository string, pr pull) error {
	// A PR cannot redefine the job that receives runner admission. The workflow
	// must be byte-identical to main, even if the rest of the PR changes CI.
	for _, workflow := range []string{"pr-benchmark.yml", "matrix-performance.yml"} {
		var trusted, candidate struct {
			SHA string `json:"sha"`
		}
		path := "repos/" + repository + "/contents/.github/workflows/" + workflow + "?ref="
		if err := readAPI(path+"main", &trusted); err != nil {
			return err
		}
		if err := readAPI(path+pr.Head.SHA, &candidate); err != nil {
			return err
		}
		if trusted.SHA == "" || candidate.SHA == "" {
			return fmt.Errorf("PR benchmark workflow %s has missing GitHub content identity", workflow)
		}
		if trusted.SHA != candidate.SHA {
			return &workflowMismatchError{workflow: workflow}
		}
	}
	return nil
}

func requestBenchmark(repository string, e controlEvent) error {
	return runBenchmark(repository, e, false)
}

func runBenchmark(repository string, e controlEvent, automatic bool) error {
	check := authorizedRequest
	if automatic {
		check = automaticRequest
	}
	pr, c, requested, err := check(repository, e)
	if err != nil || !requested {
		return err
	}
	decline := func(reason error) error {
		if automatic {
			return reason // Nobody asked, so the failed job is the report.
		}
		latest, err := currentPull(repository, pr.Number)
		if err != nil {
			return err
		}
		if latest.State != "open" || latest.Head.SHA != pr.Head.SHA {
			return reason
		}
		current, err := botComment(repository, pr.Number)
		if err != nil {
			return err
		}
		identity, err := parseRequest(current.Body)
		if err != nil || current.ID != c.ID || identity.head != pr.Head.SHA {
			return reason
		}
		body := commentBody(pr, request{head: pr.Head.SHA}, declined+reason.Error())
		if err := updateComment(repository, current, body); err != nil {
			return err
		}
		return reason
	}
	if err := checkWorkflow(repository, pr); err != nil {
		var mismatch *workflowMismatchError
		if automatic && errors.As(err, &mismatch) {
			return skipAutomatic(pr, err.Error())
		}
		return decline(err)
	}
	selected, err := changedWorkloads(repository, pr)
	if err != nil {
		return decline(err)
	}
	if selected == 0 {
		if automatic {
			return skipAutomatic(pr, "no performance-relevant changes")
		}
		selected = allPRWorkloads
	}
	run, err := findRun(repository, pr)
	if automatic && run.ID != 0 && run.ID != e.WorkflowRun.ID {
		return nil // A newer discovery for the same head owns admission now.
	}
	if err != nil {
		return decline(err)
	}
	credit := !automatic && checked(c.Body, creditCheckbox)
	if selected.goMeasurement() && credit && os.Getenv("CODSPEED_CREDIT_CONFIRMED") != "true" {
		return decline(fmt.Errorf("CodSpeed credit has not been confirmed for this account"))
	}
	reason := "browser-only measurement uses no Macro minutes"
	if selected.goMeasurement() {
		u, f, err := collectForecast(repository, time.Now().UTC(), 0)
		if err != nil {
			return decline(err)
		}
		allowed, budgetReason := admit(u, "workflow_dispatch", credit)
		if automatic {
			allowed, budgetReason = admitAutomatic(u, f)
		}
		if !allowed {
			if automatic {
				return skipAutomatic(pr, budgetReason)
			}
			return decline(fmt.Errorf("%s (daily %d min; requested %d min)", budgetReason, u.automatic, u.manual))
		}
		reason = budgetReason
	}
	r := request{head: pr.Head.SHA, run: run.ID, attempt: run.Attempt + 1, workloads: selected}
	link := fmt.Sprintf("https://github.com/%s/actions/runs/%d", repository, run.ID)
	// Budget collection may take several API pages. Recheck the live request
	// immediately before changing the comment or triggering the old PR run.
	if _, _, stillRequested, err := check(repository, e); err != nil || !stillRequested {
		if err != nil {
			return err
		}
		if automatic {
			return nil // A newer head or pending manual claim superseded admission.
		}
		return fmt.Errorf("benchmark request was withdrawn")
	}
	status := "Benchmark queued. [Follow the run](" + link + ")."
	if automatic {
		status += " Automatic admission: " + reason + "."
	}
	claim := commentBody(pr, r, status)
	if err := updateComment(repository, c, claim); err != nil {
		return err
	}
	// shortcut: GitHub has no compare-and-swap on comments, so a comment job
	// PATCH landing after the live-head read below, before the rerun, can still
	// clobber the claim; upgrade if that is seen in practice (e.g. a lease or ETag).
	const unconfirmed = "the claim could not be confirmed."
	release := func(reason string) error {
		return updateComment(repository, c, commentBody(pr, request{head: pr.Head.SHA}, declined+reason))
	}
	// resetMoved reconciles the comment to the live head after the PR moved off
	// the claimed one, so no old-head claim stays over a newer head's reset.
	resetMoved := func() error {
		if err := prepare(repository, controlEvent{Number: pr.Number}); err != nil {
			return fmt.Errorf("reset benchmark comment after the PR moved off %s: %w", pr.Head.SHA[:12], err)
		}
		return nil
	}
	if after, err := botComment(repository, pr.Number); err != nil {
		// Never leave the claim: reset to the live head if the PR moved, else
		// release it (a stranded claim blocks automatic retry, also after a
		// reopen at this head).
		// shortcut: when the PR read fails the head is unknown, so the release is
		// written blind and can overwrite a newer head's reset with an old-head
		// body; the next prepare heals it. Upgrade if that is seen in practice.
		latest, lerr := currentPull(repository, pr.Number)
		if lerr == nil && latest.Head.SHA != pr.Head.SHA {
			return errors.Join(err, resetMoved())
		}
		return errors.Join(err, lerr, release(unconfirmed))
	} else if got, perr := parseRequest(after.Body); after.ID != c.ID || perr != nil || got != r {
		// Compare the claim identity, not bytes: GitHub may normalize whitespace.
		return nil // A concurrent writer replaced the claim; do not spend.
	}
	// A newer head's prepare may have reset the comment before our claim PATCH
	// overwrote it, which the comment re-read cannot see. Re-check the PR.
	latest, lerr := currentPull(repository, pr.Number)
	if lerr != nil {
		return errors.Join(lerr, release(unconfirmed)) // Blind release; see the shortcut above.
	}
	if latest.Head.SHA != pr.Head.SHA {
		return resetMoved()
	}
	if latest.State != "open" {
		return release(unconfirmed) // Closed at the same head: a reopen must be benchmarkable.
	}
	if err := writeAPI("POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun", repository, run.ID), ""); err != nil {
		// Nothing runs for this claim, so release it unless the PR moved, the
		// comment has a newer owner, or it cannot be read: a maintainer's tick
		// matters more than an outdated "queued" status or an automatic retry. The
		// failed job reports the refusal, and a tick or push clears the claim.
		latest, lerr := currentPull(repository, pr.Number)
		if lerr == nil && latest.Head.SHA != pr.Head.SHA {
			return errors.Join(err, resetMoved())
		}
		after, cerr := botComment(repository, pr.Number)
		if cerr != nil {
			return errors.Join(err, lerr, cerr)
		}
		if got, perr := parseRequest(after.Body); after.ID != c.ID || perr != nil || got != r || checked(after.Body, checkbox) {
			return err
		}
		return errors.Join(err, lerr, release(err.Error()))
	}
	// Hold the same workflow concurrency lease as daily main until the PR
	// measurement finishes. This avoids a reservation-to-run visibility race.
	deadline := time.Now().Add(25 * time.Minute)
	for time.Now().Before(deadline) {
		var current benchmarkRun
		if err := readAPI(fmt.Sprintf("repos/%s/actions/runs/%d", repository, run.ID), &current); err != nil {
			return err
		}
		if current.ID != run.ID || current.Head != pr.Head.SHA {
			return fmt.Errorf("benchmark run identity changed")
		}
		if current.Attempt == r.attempt && current.Status == "completed" {
			if err := report(repository, current); err != nil {
				return err
			}
			if current.Conclusion != "success" {
				return fmt.Errorf("PR benchmark %s", current.Conclusion)
			}
			if err := completedMeasurement(repository, current, selected); err != nil {
				return err
			}
			return nil
		}
		if current.Attempt > r.attempt {
			return fmt.Errorf("benchmark was rerun outside its authorized attempt")
		}
		time.Sleep(10 * time.Second)
	}
	if err := writeAPI("POST", fmt.Sprintf("repos/%s/actions/runs/%d/cancel", repository, run.ID), ""); err != nil {
		return err
	}
	return decline(fmt.Errorf("benchmark exceeded the queue/run window and cancellation was requested"))
}

func verifyRequest(repository string, e controlEvent) error {
	if os.Getenv("GITHUB_EVENT_NAME") != "pull_request" {
		return fmt.Errorf("benchmark execution requires pull_request context")
	}
	runID, err := strconv.ParseInt(os.Getenv("GITHUB_RUN_ID"), 10, 64)
	if err != nil || runID <= 0 {
		return fmt.Errorf("invalid run ID")
	}
	attempt, err := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT"))
	if err != nil || attempt <= 0 {
		return fmt.Errorf("invalid run attempt")
	}
	pr, err := currentPull(repository, e.Pull.Number)
	if err != nil {
		return err
	}
	c, err := botComment(repository, pr.Number)
	if err != nil {
		return err
	}
	allowed := false
	var selected workloads
	if c.ID != 0 {
		r, err := parseRequest(c.Body)
		if err != nil {
			return err
		}
		allowed = pr.State == "open" && pr.Head.SHA == e.Pull.Head.SHA && r.head == pr.Head.SHA && r.run == runID && r.attempt == attempt
		selected = r.workloads
	}
	if path := os.Getenv("GITHUB_OUTPUT"); path != "" {
		output := fmt.Sprintf("allowed=%t\n", allowed)
		if allowed {
			output += fmt.Sprintf("go=%t\nbrowser=%t\ncommand<<CODSPEED_COMMAND\n%s\nCODSPEED_COMMAND\n", selected.goMeasurement(), selected.browserMeasurement(), selected.command())
		}
		if err := appendFile(path, output); err != nil {
			return err
		}
	} else {
		return fmt.Errorf("GITHUB_OUTPUT is required")
	}
	if !allowed {
		fmt.Println("No authorized exact-head benchmark request for this attempt.")
	}
	return nil
}

func Control(mode string) error {
	repository := os.Getenv("GITHUB_REPOSITORY")
	if !repositoryPattern.MatchString(repository) {
		return fmt.Errorf("invalid repository")
	}
	raw, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH"))
	if err != nil {
		return err
	}
	var e controlEvent
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	switch mode {
	case "prepare":
		switch os.Getenv("GITHUB_EVENT_NAME") {
		case "pull_request_target":
			return prepare(repository, e)
		case "issue_comment":
			// Resetting a tick made on an older head here keeps it from waiting
			// for the shared walltime lease. One on the live head is left alone.
			// This job cancels a push's reset, so any edit of a ticked comment
			// must reconcile, not only the edit that ticked it.
			if e.Issue.Pull == nil || e.Comment.User.ID != botID || !checked(e.Comment.Body, checkbox) {
				return nil
			}
			return prepare(repository, controlEvent{Number: e.Issue.Number})
		default:
			return fmt.Errorf("comment preparation requires trusted PR metadata or comment context")
		}
	case "request":
		if os.Getenv("GITHUB_EVENT_NAME") != "issue_comment" {
			return fmt.Errorf("benchmark request requires comment context")
		}
		return requestBenchmark(repository, e)
	case "verify":
		return verifyRequest(repository, e)
	case "report":
		if os.Getenv("GITHUB_EVENT_NAME") != "workflow_run" {
			return fmt.Errorf("benchmark reporting requires trusted workflow_run context")
		}
		return report(repository, e.WorkflowRun)
	case "automatic":
		if os.Getenv("GITHUB_EVENT_NAME") != "workflow_run" {
			return fmt.Errorf("automatic benchmark admission requires trusted workflow_run context")
		}
		return runBenchmark(repository, e, true)
	default:
		return fmt.Errorf("unknown benchmark control mode %q", mode)
	}
}
