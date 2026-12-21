// Package autoretry implements the opt-in "retry failed CI" PR comment: a
// checkbox that lets trusted workflow code rerun failed PR checks and requeue a
// PR ejected from the merge queue, within fixed bounds.
package autoretry

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	botID       = 41898282 // GitHub's github-actions[bot], not a display name.
	marker      = "<!-- hikyo-ci-auto-retry"
	label       = "Automatically retry failed CI (rerun failed jobs; requeue after a merge-queue failure; at most 2 retries each)"
	maxAttempt  = 3 // keep in step with `run_attempt < 3` in ci-auto-retry.yml; a run is rerun only below this: two retries.
	maxRequeues = 2
	maxLog      = 5
	maxEntry    = 300
	casTries    = 4
	pageSize    = 100
	// Bounds per PR so one backfill step stays inside jobCost (53): pull 1, find
	// <=10 pages twice, POST 1, <=10 deletions = 32; a toggle's 4 tries cost <=48.
	maxPages   = 10
	maxDedupes = 10
)

var (
	repositoryPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)
	loginPattern      = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
	headSHAPattern    = regexp.MustCompile(`^[0-9a-f]{40}$`)
	statePattern      = regexp.MustCompile(`^<!-- hikyo-ci-auto-retry enabled_by=([A-Za-z0-9-]*) requeues=([0-9]+) -->\n`)
)

type pull struct {
	Number int    `json:"number"`
	State  string `json:"state"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
	Base struct {
		Ref string `json:"ref"`
	} `json:"base"`
}

type comment struct {
	ID   int64  `json:"id"`
	Body string `json:"body"`
	User struct {
		ID int64 `json:"id"`
	} `json:"user"`
}

type workflowRun struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	HeadSHA    string `json:"head_sha"`
	Event      string `json:"event"`
	Status     string `json:"status"`
	Conclusion string `json:"conclusion"`
	Attempt    int    `json:"run_attempt"`
	Path       string `json:"path"`
	Triggering struct {
		Login string `json:"login"`
	} `json:"triggering_actor"`
	PullRequests []struct {
		Number int `json:"number"`
	} `json:"pull_requests"`
}

type event struct {
	Action string `json:"action"`
	Number int    `json:"number"`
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
	PullRequest pull        `json:"pull_request"`
	WorkflowRun workflowRun `json:"workflow_run"`
}

// state is everything the comment remembers. Authorization lives only in
// enabledBy, which only the toggle path sets after a permission check; the
// visible checkbox is a request until then.
type state struct {
	enabledBy string
	requeues  int
	log       []string
	// box is the checkbox as the live comment shows it. Edits keep it, so a user
	// toggle that races a status write is never undone; only the toggle path
	// changes it.
	box bool
}

func parseState(body string) (state, error) {
	m := statePattern.FindStringSubmatch(body)
	if m == nil {
		return state{}, fmt.Errorf("invalid auto-retry comment identity")
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return state{}, err
	}
	s := state{enabledBy: m[1], requeues: n}
	for _, line := range strings.Split(body, "\n") {
		if entry, ok := strings.CutPrefix(line, "* "); ok {
			s.log = append(s.log, entry)
		}
	}
	return s, nil
}

func (s *state) add(format string, args ...any) {
	entry := strings.Join(strings.Fields(fmt.Sprintf(format, args...)), " ")
	if r := []rune(entry); len(r) > maxEntry {
		entry = string(r[:maxEntry]) + "..."
	}
	s.log = append(s.log, entry)
	if len(s.log) > maxLog {
		s.log = s.log[len(s.log)-maxLog:]
	}
}

func (s state) render() string {
	box, who := "- [ ] ", "Disabled."
	if s.box {
		box = "- [x] "
	}
	if s.enabledBy != "" {
		who = "Enabled by @" + s.enabledBy + "."
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s enabled_by=%s requeues=%d -->\n### CI auto-retry\n\n%s%s\n\n%s\n\nA maintainer with write access can tick this. Failed PR checks are rerun, and a PR ejected from the merge queue is queued again, at most twice each per enablement.\n", marker, s.enabledBy, s.requeues, box, label, who)
	if len(s.log) > 0 {
		b.WriteString("\nRecent actions:\n")
		for _, e := range s.log {
			b.WriteString("* " + e + "\n")
		}
	}
	return b.String()
}

func checked(body string) bool {
	for _, line := range strings.Split(body, "\n") {
		if line == "- [x] "+label {
			return true
		}
	}
	return false
}

type ctl struct {
	api  API
	repo string
}

func (c ctl) pull(number int) (pull, error) {
	var pr pull
	if number <= 0 {
		return pr, fmt.Errorf("invalid PR number")
	}
	if err := c.api.Get(fmt.Sprintf("repos/%s/pulls/%d", c.repo, number), &pr); err != nil {
		return pr, err
	}
	if pr.Number != number || (pr.State != "open" && pr.State != "closed") || !headSHAPattern.MatchString(pr.Head.SHA) {
		return pr, fmt.Errorf("invalid live PR identity")
	}
	return pr, nil
}

var errPageLimit = errors.New("list exceeds the page bound")

// listPages reads a list endpoint page by page, calling before ahead of each
// page, and stops at limit pages with errPageLimit and what it has.
func listPages[T any](api API, path string, limit int, before func() error) ([]T, error) {
	var all []T
	for n := 1; n <= limit; n++ {
		if before != nil {
			if err := before(); err != nil {
				return all, err
			}
		}
		var page []T
		if err := api.Page(path, n, &page); err != nil {
			return all, err
		}
		all = append(all, page...)
		if len(page) < pageSize {
			return all, nil
		}
	}
	return all, errPageLimit
}

// find returns the lowest-id marker comment by the bot and any duplicates. It
// reads at most maxPages pages: a longer history without a marker is refused (a
// second comment must not be posted), with one the rest is left to a later run.
func (c ctl) find(number int) (comment, []comment, error) {
	comments, err := listPages[comment](c.api, fmt.Sprintf("repos/%s/issues/%d/comments?per_page=%d", c.repo, number, pageSize), maxPages, nil)
	var found comment
	var duplicates []comment
	for _, cm := range comments {
		if cm.User.ID == botID && strings.HasPrefix(cm.Body, marker) {
			if found.ID == 0 || cm.ID < found.ID {
				found, cm = cm, found
			}
			if cm.ID != 0 {
				duplicates = append(duplicates, cm)
			}
		}
	}
	if errors.Is(err, errPageLimit) && found.ID != 0 {
		return found, duplicates, nil
	}
	return found, duplicates, err
}

// dedupe deletes at most maxDedupes duplicates; a later run takes the rest.
func (c ctl) dedupe(duplicates []comment) error {
	duplicates = duplicates[:min(len(duplicates), maxDedupes)]
	for _, d := range duplicates {
		if d.ID <= 0 || d.User.ID != botID {
			return fmt.Errorf("refusing to delete a non-bot auto-retry comment")
		}
		// Not found means another cleaner already deleted it.
		err := c.api.Send("DELETE", fmt.Sprintf("repos/%s/issues/comments/%d", c.repo, d.ID), nil)
		if err != nil && !errors.Is(err, errNotFound) {
			return err
		}
	}
	return nil
}

// post creates the comment when absent. An existing comment is never rewritten:
// it carries the user's choice.
func (c ctl) post(number int) error {
	pr, err := c.pull(number)
	if err != nil || pr.State != "open" {
		return err
	}
	existing, duplicates, err := c.find(number)
	if err != nil {
		return err
	}
	if existing.ID == 0 {
		if err := c.api.Send("POST", fmt.Sprintf("repos/%s/issues/%d/comments", c.repo, number), map[string]string{"body": (&state{}).render()}); err != nil {
			return err
		}
		// Racing creators may each post; all keep the lowest id.
		if _, duplicates, err = c.find(number); err != nil {
			return err
		}
	}
	return c.dedupe(duplicates)
}

// errDeferred reports a job that stopped below the reserve.
type errDeferred struct{ msg string }

func (e errDeferred) Error() string { return e.msg }

var errSkip = errors.New("no change")

var errNoComment = errors.New("PR has no auto-retry comment")

// mutate applies fn to the live comment with a compare-and-swap: the body is
// re-read just before the PATCH and the edit is recomputed if a user changed it
// meanwhile. shortcut: GitHub offers no conditional PATCH, so a change landing
// between the re-read and the write can still be lost; upgrade if that bites.
func (c ctl) mutate(number int, fn func(s *state, ticked bool) error) error {
	return c.mutateFrom(number, nil, fn)
}

// mutateFrom is mutate that survives a live comment whose state line was
// destroyed: it starts from *fallback instead, flagging the write as a repair.
func (c ctl) mutateFrom(number int, fallback *state, fn func(s *state, ticked bool) error) error {
	for range casTries {
		cm, _, err := c.find(number)
		if err != nil {
			return err
		}
		if cm.ID == 0 {
			return errNoComment
		}
		s, err := parseState(cm.Body)
		if err != nil {
			if fallback == nil {
				return err
			}
			s = *fallback
		}
		s.box = checked(cm.Body)
		if err := fn(&s, s.box); err != nil {
			if errors.Is(err, errSkip) {
				return nil
			}
			return err
		}
		path := fmt.Sprintf("repos/%s/issues/comments/%d", c.repo, cm.ID)
		var live comment
		if err := c.api.Get(path, &live); err != nil {
			return err
		}
		if live.Body != cm.Body {
			continue
		}
		return c.api.Send("PATCH", path, map[string]string{"body": s.render()})
	}
	return fmt.Errorf("auto-retry comment kept changing; not updated")
}

// record appends one status entry, tolerating a missing comment.
func (c ctl) record(number int, mutate func(*state)) error {
	err := c.mutate(number, func(s *state, _ bool) error { mutate(s); return nil })
	if errors.Is(err, errNoComment) {
		return nil
	}
	return err
}

func (c ctl) toggle(e event) error {
	if e.Action != "edited" || e.Issue.Pull == nil || e.Changes.Body == nil ||
		e.Comment.User.ID != botID || !strings.HasPrefix(e.Comment.Body, marker) {
		return nil
	}
	login := e.Sender.Login
	if !loginPattern.MatchString(login) {
		return fmt.Errorf("invalid toggle actor")
	}
	// Only this path may change enabled_by and only the bot may change requeues,
	// so a hand-edited state line is put back before the checkbox is judged.
	before, err := parseState(e.Changes.Body.From)
	if err != nil {
		return err
	}
	edited, err := parseState(e.Comment.Body)
	forged := err != nil || edited.enabledBy != before.enabledBy || edited.requeues != before.requeues
	// The edit's own before/after boxes are the user's intent: a status PATCH that
	// landed after the edit can have restored the old box in the live body. With
	// no box change (a state-line edit only) the live box is judged.
	// A rerun (attempt > 1) replays an old event over newer state, so it judges the live box.
	rerun := false
	if n, err := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT")); err == nil && n > 1 {
		rerun = true
	}
	moved := !rerun && checked(e.Changes.Body.From) != checked(e.Comment.Body)
	var permissionErr error
	err = c.mutateFrom(e.Issue.Number, &before, func(s *state, live bool) error {
		ticked := live
		if moved {
			ticked = checked(e.Comment.Body)
		}
		permissionErr = nil // a retried write judges the toggle afresh
		if forged {
			s.enabledBy, s.requeues = before.enabledBy, before.requeues
			s.add("State line restored")
		}
		switch {
		case ticked && s.enabledBy == "":
			var permission struct {
				Permission string `json:"permission"`
			}
			if err := c.api.Get("repos/"+c.repo+"/collaborators/"+login+"/permission", &permission); err != nil {
				// Revert the tick so the comment does not show a request that was never judged.
				permissionErr = err
				s.box = false
				s.add("Could not verify @%s: %v", login, err)
				return nil
			}
			switch permission.Permission {
			case "admin", "maintain", "write":
				s.enabledBy, s.requeues, s.box = login, 0, true
				s.add("Enabled by @%s", login)
			default:
				s.box = false
				s.add("Ignored: @%s needs write access to enable this", login)
			}
		case !ticked && s.enabledBy != "":
			s.enabledBy, s.box = "", false
			s.add("Disabled by @%s", login)
		case forged:
			s.box = s.enabledBy != ""
		default:
			if s.box == (s.enabledBy != "") {
				return errSkip
			}
			s.box = s.enabledBy != "" // a clobbered box follows the authorized state
		}
		return nil
	})
	if err != nil {
		return err
	}
	return permissionErr
}

// enabled reads the live comment: authorized by state and still ticked.
func (c ctl) enabled(number int) (state, bool, error) {
	cm, _, err := c.find(number)
	if err != nil || cm.ID == 0 {
		return state{}, false, err
	}
	s, err := parseState(cm.Body)
	if err != nil {
		return s, false, err
	}
	return s, s.enabledBy != "" && checked(cm.Body), nil
}

// pullFor finds the open PR whose current head is the run's head.
func (c ctl) pullFor(r workflowRun) (pull, bool, error) {
	var numbers []int
	for _, p := range r.PullRequests {
		numbers = append(numbers, p.Number)
	}
	if len(numbers) == 0 { // fork PRs report none
		var found []pull
		if err := c.api.Get(fmt.Sprintf("repos/%s/commits/%s/pulls", c.repo, r.HeadSHA), &found); err != nil {
			return pull{}, false, err
		}
		for _, p := range found {
			numbers = append(numbers, p.Number)
		}
	}
	for _, n := range numbers {
		pr, err := c.pull(n)
		if err != nil {
			return pr, false, err
		}
		if pr.State == "open" && pr.Head.SHA == r.HeadSHA {
			return pr, true, nil
		}
	}
	return pull{}, false, nil
}

// dispatchFor maps a PR to the targeted admission pass a successful automatic
// rerun wakes. A dev PR dispatches its gate; a main PR dispatches the trusted
// queue worker for its head directly (the gate's own dispatch job would read
// about 10 more times and could start a pass for every live merge-group head).
// Other bases have no gate to wake.
func dispatchFor(pr pull) (workflow string, fields map[string]string, ok bool) {
	switch pr.Base.Ref {
	case "dev":
		return "ci-dev-gate.yml", map[string]string{"ref": "main", "inputs[pr_number]": strconv.Itoa(pr.Number)}, true
	case "main":
		work := fmt.Sprintf(`[{"head":%q,"kind":"admission"}]`, pr.Head.SHA)
		return "ci-queue-worker.yml", map[string]string{"ref": "main", "inputs[work]": work}, true
	}
	return "", nil, false
}

// admitCandidate is the event payload alone (no request): a successful attempt
// above 1 of a pull_request run that the bot started, the only shape whose
// gate callbacks were skipped.
func admitCandidate(r workflowRun) bool {
	return r.Event == "pull_request" && r.Conclusion == "success" && r.Attempt >= 2 && r.Triggering.Login == "github-actions[bot]"
}

// admit dispatches the targeted admission pass after a ci-feedback rerun that
// auto-retry started has succeeded. Both gates skip the callbacks of such
// reruns (path ci-feedback.yml, attempt above 1, triggered by github-actions[bot]),
// and their scheduled sweeps run hours apart, so without this the PR's required
// check stays red until the next sweep. The live run proves that auto-retry
// started the attempt, so the checkbox is not asked again: an untick or a lost
// comment mid-rerun must not strand the PR. The comment, when present, only logs
// the dispatch and makes it once per attempt.
func (c ctl) admit(r workflowRun) error {
	if !admitCandidate(r) || !headSHAPattern.MatchString(r.HeadSHA) {
		return nil
	}
	var live workflowRun
	if err := c.api.Get(fmt.Sprintf("repos/%s/actions/runs/%d", c.repo, r.ID), &live); err != nil {
		return err
	}
	if live.ID != r.ID || live.Attempt != r.Attempt || live.Status != "completed" || live.Conclusion != "success" || live.HeadSHA != r.HeadSHA {
		fmt.Println("Run was superseded by a newer attempt; nothing to admit.")
		return nil
	}
	if live.Path != ".github/workflows/ci-feedback.yml" || live.Triggering.Login != "github-actions[bot]" {
		return nil // the gates did not skip this run's callbacks
	}
	pr, ok, err := c.pullFor(r)
	if err != nil || !ok {
		return err
	}
	workflow, fields, ok := dispatchFor(pr)
	if !ok {
		return nil
	}
	cm, _, err := c.find(pr.Number)
	if err != nil {
		return err
	}
	s, _ := parseState(cm.Body) // no comment or a destroyed state line: no log, dispatch anyway
	done := fmt.Sprintf("after run %d attempt %d", r.ID, r.Attempt)
	for _, entry := range s.log {
		if strings.Contains(entry, done) {
			return nil
		}
	}
	if err := c.api.Send("POST", fmt.Sprintf("repos/%s/actions/workflows/%s/dispatches", c.repo, workflow), fields); err != nil {
		// Not the dedupe text: re-running the red job must retry the dispatch.
		_ = c.record(pr.Number, func(s *state) {
			s.add("Dispatch of `%s` failed for run %d attempt %d: %v", workflow, r.ID, r.Attempt, err)
		})
		return err
	}
	return c.record(pr.Number, func(s *state) { s.add("Dispatched `%s` for this PR %s", workflow, done) })
}

func (c ctl) rerun(r workflowRun) error {
	if r.Conclusion == "success" {
		return c.admit(r)
	}
	// ci-feedback-retarget reruns are not accepted: their gate callbacks would be unpriced.
	if (r.Path != ".github/workflows/ci-feedback.yml" && r.Path != ".github/workflows/ci-advisory.yml") || r.Event != "pull_request" || r.Conclusion != "failure" || r.Attempt < 1 || r.Attempt >= maxAttempt || !headSHAPattern.MatchString(r.HeadSHA) {
		return nil
	}
	var live workflowRun
	if err := c.api.Get(fmt.Sprintf("repos/%s/actions/runs/%d", c.repo, r.ID), &live); err != nil {
		return err
	}
	if live.ID != r.ID || live.Attempt != r.Attempt || live.Status != "completed" || live.HeadSHA != r.HeadSHA {
		fmt.Println("Run was superseded by a newer attempt; nothing to rerun.")
		return nil
	}
	pr, ok, err := c.pullFor(r)
	if err != nil || !ok {
		return err
	}
	if _, on, err := c.enabled(pr.Number); err != nil || !on {
		return err
	}
	if err := c.api.Send("POST", fmt.Sprintf("repos/%s/actions/runs/%d/rerun-failed-jobs", c.repo, r.ID), nil); err != nil {
		_ = c.record(pr.Number, func(s *state) { s.add("Rerun of `%s` run %d failed: %v", r.Name, r.ID, err) })
		return err
	}
	return c.record(pr.Number, func(s *state) {
		s.add("Reran failed jobs of `%s` run %d (attempt %d → %d)", r.Name, r.ID, r.Attempt, r.Attempt+1)
	})
}

type queueState struct {
	Data struct {
		Repository struct {
			PullRequest struct {
				ID              string `json:"id"`
				State           string `json:"state"`
				Merged          bool   `json:"merged"`
				HeadRefOid      string `json:"headRefOid"`
				MergeQueueEntry *struct {
					ID string `json:"id"`
				} `json:"mergeQueueEntry"`
				TimelineItems struct {
					Nodes []struct {
						Type   string `json:"__typename"`
						ID     string `json:"id"`
						Reason string `json:"reason"`
					} `json:"nodes"`
				} `json:"timelineItems"`
			} `json:"pullRequest"`
		} `json:"repository"`
	} `json:"data"`
}

// requeue answers a dequeued PR. It trusts GitHub's recorded removal reason,
// not the webhook's, so a maintainer's manual dequeue is never undone, and it
// enqueues only the head the dequeued event carried.
func (c ctl) requeue(e event) error {
	number, head := e.PullRequest.Number, e.PullRequest.Head.SHA
	if e.Action != "dequeued" || number <= 0 || !headSHAPattern.MatchString(head) {
		return nil
	}
	_, on, err := c.enabled(number)
	if err != nil || !on {
		return err
	}
	owner, name, _ := strings.Cut(c.repo, "/")
	var q queueState
	query := fmt.Sprintf(`query($owner:String!,$name:String!){repository(owner:$owner,name:$name){pullRequest(number:%d){id state merged headRefOid mergeQueueEntry{id} timelineItems(last:1,itemTypes:[ADDED_TO_MERGE_QUEUE_EVENT,REMOVED_FROM_MERGE_QUEUE_EVENT]){nodes{__typename ... on RemovedFromMergeQueueEvent{id reason}}}}}}`, number)
	if err := c.api.GraphQL(query, map[string]string{"owner": owner, "name": name}, &q); err != nil {
		return err
	}
	pr := q.Data.Repository.PullRequest
	if pr.ID == "" || pr.State != "OPEN" || pr.Merged || pr.MergeQueueEntry != nil {
		fmt.Println("PR is closed, merged or already queued; not requeueing.")
		return nil
	}
	// The latest add or removal must be this removal; a lagging read that still
	// shows an older failed_checks removal before a newer add is not trusted.
	latest := pr.TimelineItems.Nodes
	if len(latest) == 0 || latest[0].Type != "RemovedFromMergeQueueEvent" {
		return c.record(number, func(s *state) {
			s.add("Not requeued: GitHub shows no merge-queue removal as the latest queue event yet")
		})
	}
	if reason := latest[0].Reason; !strings.EqualFold(reason, "failed_checks") {
		return c.record(number, func(s *state) { s.add("Not requeued: the merge queue removed it for %q, not a failed check", reason) })
	}
	if pr.HeadRefOid != head {
		return c.record(number, func(s *state) { s.add("Not requeued: a newer head was pushed after the queue failure") })
	}
	// The first attempt logs the removal and run it acts on. A replay (rerun of the
	// red job) may spend a slot only for that same removal, never for a later one.
	removal := fmt.Sprintf("(removal %s, run %s)", latest[0].ID, os.Getenv("GITHUB_RUN_ID"))
	replay := false
	if n, err := strconv.Atoi(os.Getenv("GITHUB_RUN_ATTEMPT")); err == nil && n > 1 {
		replay = true
	}
	// Without the app token the enqueue cannot succeed: report it, keep the slot.
	if !c.api.CanEnqueue() {
		if err := c.record(number, func(s *state) { s.add("Not requeued: no merge-queue app token (its slot stays free) %s", removal) }); err != nil {
			return err
		}
		return fmt.Errorf("requeue PR %d: %w", number, errNoEnqueueToken)
	}
	// Reserve the slot before enqueueing, so a failed comment write can never
	// leave an accepted enqueue uncounted. A failed enqueue keeps its slot too:
	// an error does not prove GitHub refused it.
	reserved := false
	if err := c.record(number, func(s *state) {
		if replay && !slices.ContainsFunc(s.log, func(e string) bool { return strings.Contains(e, removal) }) {
			s.add("Not requeued: this replayed job is not for the latest removal %s", removal)
			return
		}
		reserved = s.requeues < maxRequeues
		if !reserved {
			s.add("Not requeued: limit of %d requeues reached", maxRequeues)
			return
		}
		s.requeues++
		s.add("Requeueing after the merge queue removed it (failed checks), requeue %d of %d %s", s.requeues, maxRequeues, removal)
	}); err != nil || !reserved {
		return err
	}
	if err := c.api.Enqueue(pr.ID, head); err != nil {
		// Refused or no app token: surface it in the comment and the job.
		_ = c.record(number, func(s *state) { s.add("Requeue failed (its slot stays used): %v", err) })
		return fmt.Errorf("requeue PR %d: %w", number, err)
	}
	return nil
}

// Control runs one mode against the live GitHub API.
func Control(mode string) error {
	return control(mode, ghAPI{enqueueToken: os.Getenv("ENQUEUE_TOKEN")}, os.Getenv("GITHUB_REPOSITORY"), os.Getenv("GITHUB_EVENT_NAME"), os.Getenv("GITHUB_EVENT_PATH"), os.Getenv("PR_NUMBER"))
}

func control(mode string, api API, repository, eventName, eventPath, prNumber string) error {
	if !repositoryPattern.MatchString(repository) {
		return fmt.Errorf("invalid repository")
	}
	raw, err := os.ReadFile(eventPath)
	if err != nil {
		return err
	}
	var e event
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	c := ctl{api: api, repo: repository}
	if msg, deferred := c.deferForReserve(); deferred {
		fmt.Println(msg)
		// Nothing else may be spent below the reserve, not even a comment write, so
		// the red job is the record: re-running it retries the admission. Other
		// deferred work is dropped, as documented in ci.md.
		if mode == "rerun" && admitCandidate(e.WorkflowRun) {
			return fmt.Errorf("admission deferred, re-run this job after the rate limit resets: %s", msg)
		}
		return nil
	}
	need := func(name string) error {
		if eventName != name {
			return fmt.Errorf("%s requires %s context", mode, name)
		}
		return nil
	}
	switch mode {
	case "post":
		switch eventName {
		case "pull_request_target":
			return c.post(e.Number)
		case "workflow_dispatch":
			if prNumber != "" {
				n, err := strconv.Atoi(prNumber)
				if err != nil {
					return fmt.Errorf("invalid PR number")
				}
				return c.post(n)
			}
			// The reserve is checked before each page of the PR list and before each PR.
			defers := func() error {
				if msg, deferred := c.deferForReserve(); deferred {
					return errDeferred{msg}
				}
				return nil
			}
			pulls, err := listPages[pull](api, "repos/"+repository+"/pulls?state=open&per_page="+strconv.Itoa(pageSize), maxPages, defers)
			var deferred errDeferred
			if errors.As(err, &deferred) {
				fmt.Println(deferred.msg)
			} else if err != nil && !errors.Is(err, errPageLimit) {
				return err
			}
			var errs []error
			for _, p := range pulls {
				if err := defers(); err != nil {
					fmt.Println(err)
					break
				}
				if err := c.post(p.Number); err != nil {
					errs = append(errs, fmt.Errorf("PR %d: %w", p.Number, err))
				}
			}
			return errors.Join(errs...)
		}
		return fmt.Errorf("post requires pull_request_target or workflow_dispatch context")
	case "toggle":
		if err := need("issue_comment"); err != nil {
			return err
		}
		return c.toggle(e)
	case "rerun":
		if err := need("workflow_run"); err != nil {
			return err
		}
		return c.rerun(e.WorkflowRun)
	case "requeue":
		if err := need("pull_request_target"); err != nil {
			return err
		}
		return c.requeue(e)
	}
	return fmt.Errorf("unknown auto-retry mode %q", mode)
}
