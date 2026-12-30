package autoretry

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

const (
	head     = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	headRepo = 501
)

// fake serves canned GETs and records every write. A write fails when its
// "METHOD path" is in fail.
type fake struct {
	t      *testing.T
	get    map[string]any
	body   string // live bot comment body, id 20
	calls  []string
	fail   map[string]error
	gql    []string
	gqlOut map[string]string // substring of query to response JSON
	noApp  bool              // the merge-queue app token is absent
}

func newFake(t *testing.T, s state) *fake {
	f := &fake{t: t, get: map[string]any{}, fail: map[string]error{}, gqlOut: map[string]string{}}
	f.body = s.render()
	return f
}

func (f *fake) CanEnqueue() bool { return !f.noApp }

func (f *fake) Get(path string, target any) error {
	if _, ok := f.get[path]; path == "rate_limit" && !ok {
		return f.decode(map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": 5000}}}, target)
	}
	if path == "repos/o/r/issues/comments/20" {
		return f.decode(comment{ID: 20, Body: f.body}, target)
	}
	v, ok := f.get[path]
	if !ok {
		f.t.Fatalf("unexpected GET %s", path)
	}
	return f.decode(v, target)
}

func (f *fake) decode(v, target any) error {
	raw, _ := json.Marshal(v)
	return json.Unmarshal(raw, target)
}

func (f *fake) Page(path string, n int, target any) error {
	if n > 1 {
		f.t.Fatalf("unexpected page %d of %s", n, path)
	}
	if strings.HasSuffix(path, "/comments?per_page=100") {
		return f.decode([]comment{botComment(20, f.body)}, target)
	}
	return f.Get(path, target)
}

func (f *fake) Send(method, path string, fields map[string]string) error {
	key := method + " " + path
	f.calls = append(f.calls, key)
	if err := f.fail[key]; err != nil {
		return err
	}
	if method == "PATCH" {
		f.body = fields["body"]
	}
	return nil
}

func (f *fake) GraphQL(query string, vars map[string]string, target any) error {
	f.gql = append(f.gql, query)
	for sub, out := range f.gqlOut {
		if strings.Contains(query, sub) {
			if target == nil {
				return nil
			}
			return json.Unmarshal([]byte(out), target)
		}
	}
	f.t.Fatalf("unexpected GraphQL %s", query)
	return nil
}

func (f *fake) Enqueue(id, oid string) error {
	f.gql = append(f.gql, "enqueuePullRequest "+id+" "+oid)
	return f.fail["enqueue"]
}

func botComment(id int64, body string) comment {
	cm := comment{ID: id, Body: body}
	cm.User.ID = botID
	return cm
}

func (f *fake) wrote(call string) bool {
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func openPull(n int, sha string) map[string]any {
	return map[string]any{"number": n, "state": "open", "head": map[string]any{"sha": sha, "repo": map[string]any{"id": headRepo}}}
}

func enabledState() state { return state{enabledBy: "marc", box: true} }

func TestStateRoundTripAndBoundedLog(t *testing.T) {
	s := state{enabledBy: "marc", requeues: 1, box: true}
	for i := range 8 {
		s.add("entry %d\nwith newline", i)
	}
	back, err := parseState(s.render())
	if err != nil || back.enabledBy != "marc" || back.requeues != 1 || len(back.log) != maxLog || back.log[maxLog-1] != "entry 7 with newline" {
		t.Fatalf("round trip: %+v %v", back, err)
	}
	if !checked(s.render()) || checked((&state{}).render()) {
		t.Fatal("checkbox must follow box")
	}
	s.add("%s", strings.Repeat("x", 1000))
	if len(s.log[len(s.log)-1]) > maxEntry+3 {
		t.Fatal("entry must be truncated")
	}
}

func toggleEvent(body string) event {
	var e event
	e.Action = "edited"
	e.Issue.Number = 7
	e.Issue.Pull = &struct {
		URL string `json:"url"`
	}{"u"}
	e.Comment = comment{ID: 20, Body: body}
	e.Comment.User.ID = botID
	e.Sender.Login = "marc"
	e.Changes.Body = &struct {
		From string `json:"from"`
	}{body}
	return e
}

func ticked() string {
	return strings.Replace((&state{}).render(), "- [ ] ", "- [x] ", 1)
}

func TestToggleAuthorizedTickEnables(t *testing.T) {
	f := newFake(t, state{})
	f.body = ticked()
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "write"}
	if err := (ctl{f, "o/r"}).toggle(toggleEvent(f.body)); err != nil {
		t.Fatal(err)
	}
	s, _ := parseState(f.body)
	if s.enabledBy != "marc" || !checked(f.body) || !strings.Contains(f.body, "Enabled by @marc.") {
		t.Fatalf("not enabled:\n%s", f.body)
	}
}

func TestToggleUnauthorizedTickIsReverted(t *testing.T) {
	f := newFake(t, state{})
	f.body = ticked()
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "read"}
	if err := (ctl{f, "o/r"}).toggle(toggleEvent(f.body)); err != nil {
		t.Fatal(err)
	}
	s, _ := parseState(f.body)
	if s.enabledBy != "" || checked(f.body) || len(s.log) != 1 {
		t.Fatalf("must revert:\n%s", f.body)
	}
}

func TestToggleUntickDisables(t *testing.T) {
	f := newFake(t, enabledState())
	f.body = strings.Replace(f.body, "- [x] ", "- [ ] ", 1)
	if err := (ctl{f, "o/r"}).toggle(toggleEvent(f.body)); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "" || checked(f.body) {
		t.Fatalf("not disabled:\n%s", f.body)
	}
}

func TestToggleIgnoresOtherCommentsAndPermissionErrorsFail(t *testing.T) {
	f := newFake(t, state{})
	e := toggleEvent(ticked())
	e.Comment.User.ID = 1
	if err := (ctl{f, "o/r"}).toggle(e); err != nil || len(f.calls) != 0 {
		t.Fatalf("foreign comment must be ignored: %v %v", err, f.calls)
	}
	e = toggleEvent(ticked())
	e.Sender.Login = "bad login"
	if err := (ctl{f, "o/r"}).toggle(e); err == nil {
		t.Fatal("invalid actor must fail")
	}
}

func TestMutateRetriesWhenUserEditsConcurrently(t *testing.T) {
	f := newFake(t, enabledState())
	original := f.body
	race := &racing{fake: f, flip: strings.Replace(original, "- [x] ", "- [ ] ", 1)}
	err := (ctl{race, "o/r"}).record(7, func(s *state) { s.add("hello") })
	if err != nil {
		t.Fatal(err)
	}
	// The concurrent untick must survive: the second pass starts from it.
	if s, _ := parseState(f.body); s.enabledBy != "marc" || !strings.Contains(f.body, "hello") || race.reads < 2 {
		t.Fatalf("expected recompute after race (reads=%d):\n%s", race.reads, f.body)
	}
	if !strings.Contains(f.body, "- [ ] ") {
		t.Fatalf("user's concurrent edit was clobbered:\n%s", f.body)
	}
}

// racing changes the comment once between the first listing and the re-read.
type racing struct {
	*fake
	flip  string
	reads int
	done  bool
}

func (r *racing) Page(path string, n int, target any) error {
	r.reads++
	return r.fake.Page(path, n, target)
}

func (r *racing) Get(path string, target any) error {
	if !r.done && path == "repos/o/r/issues/comments/20" {
		r.done = true
		r.fake.body = r.flip
	}
	return r.fake.Get(path, target)
}

func failedRun(attempt int) workflowRun {
	r := workflowRun{ID: 99, Name: "ci-feedback", HeadSHA: head, Event: "pull_request", Conclusion: "failure", Attempt: attempt, HeadBranch: "fix/a&b"}
	r.HeadRepository.ID = headRepo
	r.HeadRepository.Owner.Login = "forker"
	r.PullRequests = []struct {
		Number int `json:"number"`
	}{{7}}
	return r
}

func rerunFake(t *testing.T, s state, prHead string) *fake {
	f := newFake(t, s)
	f.get["repos/o/r/actions/runs/99"] = workflowRun{ID: 99, HeadSHA: head, Status: "completed", Attempt: 1}
	f.get["repos/o/r/pulls/7"] = openPull(7, prHead)
	return f
}

func TestRerunWhenEnabledAndHeadCurrent(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	if err := (ctl{f, "o/r"}).rerun(failedRun(1), 7); err != nil {
		t.Fatal(err)
	}
	if !f.wrote("POST repos/o/r/actions/runs/99/rerun-failed-jobs") || !strings.Contains(f.body, "attempt 1 → 2") {
		t.Fatalf("calls %v\n%s", f.calls, f.body)
	}
}

func TestRerunSkips(t *testing.T) {
	stale := strings.Repeat("b", 40)
	unticked := enabledState()
	cases := map[string]func() (*fake, workflowRun){
		"disabled":   func() (*fake, workflowRun) { return rerunFake(t, state{}, head), failedRun(1) },
		"stale head": func() (*fake, workflowRun) { return rerunFake(t, enabledState(), stale), failedRun(1) },
		// Another fork can open a PR on the same commit.
		"foreign repository": func() (*fake, workflowRun) {
			f, r := rerunFake(t, enabledState(), head), failedRun(1)
			r.HeadRepository.ID = headRepo + 1
			return f, r
		},
		"deleted fork": func() (*fake, workflowRun) {
			f, r := rerunFake(t, enabledState(), head), failedRun(1)
			r.HeadRepository.ID = 0
			gone := openPull(7, head)
			gone["head"].(map[string]any)["repo"] = nil
			f.get["repos/o/r/pulls/7"] = gone
			return f, r
		},
		"attempt bound": func() (*fake, workflowRun) { return rerunFake(t, enabledState(), head), failedRun(3) },
		"cancelled": func() (*fake, workflowRun) {
			r := failedRun(1)
			r.Conclusion = "cancelled"
			return rerunFake(t, enabledState(), head), r
		},
		"checkbox unticked": func() (*fake, workflowRun) {
			f := rerunFake(t, unticked, head)
			f.body = strings.Replace(f.body, "- [x] ", "- [ ] ", 1)
			return f, failedRun(1)
		},
		"newer attempt": func() (*fake, workflowRun) {
			f := rerunFake(t, enabledState(), head)
			f.get["repos/o/r/actions/runs/99"] = workflowRun{ID: 99, HeadSHA: head, Status: "in_progress", Attempt: 2}
			return f, failedRun(1)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f, r := setup()
			if err := (ctl{f, "o/r"}).rerun(r, 7); err != nil || len(f.calls) != 0 {
				t.Fatalf("must not rerun: %v %v", err, f.calls)
			}
			// All but the live attempt, which rerun alone reads, already stop the first job.
			if n, err := (ctl{f, "o/r"}).locate(r); err != nil || n != 0 && name != "newer attempt" {
				t.Fatalf("must not locate a PR: %d %v", n, err)
			}
		})
	}
}

const forkList = "repos/o/r/pulls?head=forker%3Afix%2Fa%26b&state=open&per_page=100"

// GitHub lists no PR in the run of a fork, and its commit endpoint knows no open fork PR.
func TestLocateFindsForkPRByHeadBranch(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	f.get["repos/o/r/commits/"+head+"/pulls"] = []any{}
	f.get[forkList] = []any{openPull(6, strings.Repeat("b", 40)), openPull(7, head)}
	f.get["repos/o/r/pulls/6"] = openPull(6, strings.Repeat("b", 40))
	r := failedRun(1)
	r.PullRequests = nil
	if n, err := (ctl{f, "o/r"}).locate(r); err != nil || n != 7 || len(f.calls) != 0 {
		t.Fatalf("got PR %d: %v %v", n, err, f.calls)
	}
	// Without a branch the filter would match every open PR.
	r.HeadBranch = ""
	if n, err := (ctl{f, "o/r"}).locate(r); err != nil || n != 0 {
		t.Fatalf("a run without a head branch names no PR: %d %v", n, err)
	}
}

func TestControlLocatesThenReruns(t *testing.T) {
	path := eventFile(t, event{WorkflowRun: failedRun(1)})
	output := t.TempDir() + "/output"
	if err := os.WriteFile(output, []byte("before=1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GITHUB_OUTPUT", output)
	for _, s := range []state{{}, enabledState()} { // the PR that did not opt in names nothing
		if err := control("locate", rerunFake(t, s, head), "o/r", "workflow_run", path, ""); err != nil {
			t.Fatal(err)
		}
	}
	if raw, err := os.ReadFile(output); err != nil || string(raw) != "before=1\nnumber=7\n" {
		t.Fatalf("output %q: %v", raw, err)
	}
	f := rerunFake(t, enabledState(), head)
	if err := control("rerun", f, "o/r", "workflow_run", path, "7"); err != nil || !f.wrote("POST repos/o/r/actions/runs/99/rerun-failed-jobs") {
		t.Fatalf("%v %v", err, f.calls)
	}
	for _, number := range []string{"", "0", "7x"} {
		f := rerunFake(t, enabledState(), head)
		if err := control("rerun", f, "o/r", "workflow_run", path, number); err == nil || len(f.calls) != 0 {
			t.Fatalf("PR number %q must be refused: %v", number, f.calls)
		}
	}
}

func eventFile(t *testing.T, e event) string {
	t.Helper()
	raw, err := json.Marshal(e)
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/event.json"
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRerunFailureIsVisible(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	f.fail["POST repos/o/r/actions/runs/99/rerun-failed-jobs"] = errors.New("HTTP 403")
	if err := (ctl{f, "o/r"}).rerun(failedRun(1), 7); err == nil || !strings.Contains(f.body, "failed: HTTP 403") {
		t.Fatalf("err=%v\n%s", err, f.body)
	}
}

func dequeued(sha string) event {
	var e event
	e.Action = "dequeued"
	e.PullRequest = pull{Number: 7}
	e.PullRequest.Head.SHA = sha
	return e
}

func queueFake(t *testing.T, s state, entry, reasons string) *fake {
	t.Setenv("GITHUB_RUN_ATTEMPT", "1") // CI may itself be a re-run
	f := newFake(t, s)
	f.gqlOut["pullRequest(number:7)"] = `{"data":{"repository":{"pullRequest":{"id":"PR_1","state":"OPEN","merged":false,"headRefOid":"` + head + `","mergeQueueEntry":` + entry + `,"timelineItems":{"nodes":` + reasons + `}}}}}`
	return f
}

const failedRemoval = `[{"__typename":"RemovedFromMergeQueueEvent","id":"RM_1","reason":"failed_checks"}]`

func enqueued(f *fake) bool {
	for _, q := range f.gql {
		if strings.HasPrefix(q, "enqueuePullRequest") {
			return true
		}
	}
	return false
}

func TestRequeueEnqueuesAndCounts(t *testing.T) {
	f := queueFake(t, enabledState(), "null", failedRemoval)
	if err := (ctl{f, "o/r"}).requeue(dequeued(head)); err != nil {
		t.Fatal(err)
	}
	s, _ := parseState(f.body)
	if !enqueued(f) || s.requeues != 1 || !strings.Contains(f.body, "requeue 1 of 2") {
		t.Fatalf("enqueued=%v\n%s", enqueued(f), f.body)
	}
	if got := f.gql[len(f.gql)-1]; got != "enqueuePullRequest PR_1 "+head {
		t.Fatalf("must bind the dequeued head: %s", got)
	}
}

func TestRequeueSkips(t *testing.T) {
	other := strings.Repeat("c", 40)
	cases := map[string]func() (*fake, event){
		"disabled": func() (*fake, event) { return queueFake(t, state{}, "null", failedRemoval), dequeued(head) },
		"already in": func() (*fake, event) {
			return queueFake(t, enabledState(), `{"id":"E"}`, failedRemoval), dequeued(head)
		},
		"manual dequeue": func() (*fake, event) {
			return queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","id":"RM_1","reason":"manual"}]`), dequeued(head)
		},
		"merged": func() (*fake, event) {
			return queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","id":"RM_1","reason":"merged"}]`), dequeued(head)
		},
		"no removal": func() (*fake, event) { return queueFake(t, enabledState(), "null", `[]`), dequeued(head) },
		// A lagging read whose latest queue event is an add, not this removal.
		"stale read": func() (*fake, event) {
			return queueFake(t, enabledState(), "null", `[{"__typename":"AddedToMergeQueueEvent"}]`), dequeued(head)
		},
		"limit": func() (*fake, event) {
			return queueFake(t, state{enabledBy: "marc", requeues: maxRequeues, box: true}, "null", failedRemoval), dequeued(head)
		},
		"head moved": func() (*fake, event) { return queueFake(t, enabledState(), "null", failedRemoval), dequeued(other) },
		"removal without an id": func() (*fake, event) {
			return queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","reason":"failed_checks"}]`), dequeued(head)
		},
		"wrong action": func() (*fake, event) {
			e := dequeued(head)
			e.Action = "enqueued"
			return queueFake(t, enabledState(), "null", failedRemoval), e
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f, e := setup()
			if err := (ctl{f, "o/r"}).requeue(e); err != nil || enqueued(f) {
				t.Fatalf("must not enqueue: %v", err)
			}
		})
	}
}

func TestRequeueRefusalFailsVisibly(t *testing.T) {
	f := queueFake(t, enabledState(), "null", failedRemoval)
	f.fail["enqueue"] = errors.New("Resource not accessible by integration")
	err := (ctl{f, "o/r"}).requeue(dequeued(head))
	s, _ := parseState(f.body)
	// The slot was reserved before the enqueue and stays used.
	if err == nil || s.requeues != 1 || !strings.Contains(f.body, "Resource not accessible") {
		t.Fatalf("err=%v\n%s", err, f.body)
	}
}

// A comment write that fails before the enqueue must stop it: the budget is
// persisted first, so an uncounted enqueue cannot happen.
func TestRequeueReservesBeforeEnqueue(t *testing.T) {
	f := queueFake(t, enabledState(), "null", failedRemoval)
	f.fail["PATCH repos/o/r/issues/comments/20"] = errors.New("HTTP 502")
	if err := (ctl{f, "o/r"}).requeue(dequeued(head)); err == nil || enqueued(f) {
		t.Fatalf("enqueued without a persisted slot: %v", err)
	}
}

func TestToggleRestoresForgedState(t *testing.T) {
	// An editor rewrites the hidden line to enable the retry and bump nothing else.
	f := newFake(t, state{})
	from := f.body
	forged := strings.Replace(from, "enabled_by= requeues=0", "enabled_by=mallory requeues=0", 1)
	forged = strings.Replace(forged, "- [ ] ", "- [x] ", 1)
	f.body = forged
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "read"}
	e := toggleEvent(forged)
	e.Changes.Body.From = from
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	s, _ := parseState(f.body)
	if s.enabledBy != "" || checked(f.body) || !strings.Contains(f.body, "State line restored") {
		t.Fatalf("forged state survived:\n%s", f.body)
	}
	// Resetting a spent requeue count by hand is undone too.
	spent := state{enabledBy: "marc", requeues: 2, box: true}
	f = newFake(t, spent)
	from = f.body
	f.body = strings.Replace(from, "requeues=2", "requeues=0", 1)
	e = toggleEvent(f.body)
	e.Changes.Body.From = from
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.requeues != 2 || s.enabledBy != "marc" || !checked(f.body) {
		t.Fatalf("requeue count was reset:\n%s", f.body)
	}
}

func TestTogglePermissionLookupErrorRevertsTick(t *testing.T) {
	f := newFake(t, state{})
	f.body = ticked()
	// No canned permission response: fake.Get would Fatal, so serve an error.
	g := &failingGet{fake: f}
	err := (ctl{g, "o/r"}).toggle(toggleEvent(f.body))
	if err == nil || checked(f.body) || !strings.Contains(f.body, "Could not verify") {
		t.Fatalf("err=%v\n%s", err, f.body)
	}
}

type failingGet struct{ *fake }

func (g *failingGet) Get(path string, target any) error {
	if strings.Contains(path, "/permission") {
		return errors.New("HTTP 500")
	}
	return g.fake.Get(path, target)
}

func TestDedupeToleratesOnlyNotFound(t *testing.T) {
	dup := comment{ID: 21}
	dup.User.ID = botID
	f := newFake(t, state{})
	f.fail["DELETE repos/o/r/issues/comments/21"] = errNotFound
	if err := (ctl{f, "o/r"}).dedupe([]comment{dup}); err != nil {
		t.Fatal(err)
	}
	f.fail["DELETE repos/o/r/issues/comments/21"] = errors.New("HTTP 500")
	if err := (ctl{f, "o/r"}).dedupe([]comment{dup}); err == nil {
		t.Fatal("other delete errors must surface")
	}
}

func TestTruncationKeepsRunesWhole(t *testing.T) {
	var s state
	s.add("%s", strings.Repeat("é", maxEntry+10))
	if e := s.log[0]; !utf8.ValidString(e) || utf8.RuneCountInString(e) != maxEntry+3 {
		t.Fatalf("bad truncation: %d runes", utf8.RuneCountInString(e))
	}
}

func TestPostCreatesWhenAbsent(t *testing.T) {
	f := newFake(t, state{})
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	absent := &absentThenPresent{fake: f}
	if err := (ctl{absent, "o/r"}).post(7); err != nil {
		t.Fatal(err)
	}
	if !f.wrote("POST repos/o/r/issues/7/comments") {
		t.Fatalf("comment not created: %v", f.calls)
	}
	if s, err := parseState(absent.created); err != nil || s.enabledBy != "" || checked(absent.created) {
		t.Fatalf("new comment must start disabled: %v\n%s", err, absent.created)
	}
}

// absentThenPresent lists no comment until one is POSTed.
type absentThenPresent struct {
	*fake
	created string
}

func (a *absentThenPresent) Send(method, path string, fields map[string]string) error {
	if method == "POST" {
		a.created = fields["body"]
	}
	return a.fake.Send(method, path, fields)
}

func (a *absentThenPresent) Page(path string, n int, target any) error {
	if a.created == "" {
		return a.fake.decode([]comment{}, target)
	}
	return a.fake.Page(path, n, target)
}

func TestPostCreatesOnlyWhenAbsent(t *testing.T) {
	f := newFake(t, state{})
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	if err := (ctl{f, "o/r"}).post(7); err != nil || len(f.calls) != 0 {
		t.Fatalf("existing comment must be left alone: %v %v", err, f.calls)
	}
}

func TestControlDispatchesByEvent(t *testing.T) {
	dir := t.TempDir()
	path := dir + "/event.json"
	if err := os.WriteFile(path, []byte(`{"number":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(t, state{})
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	if err := control("post", f, "o/r", "pull_request_target", path, ""); err != nil {
		t.Fatal(err)
	}
	if err := control("rerun", f, "o/r", "issue_comment", path, ""); err == nil {
		t.Fatal("wrong event context must fail")
	}
	if err := control("nope", f, "o/r", "x", path, ""); err == nil || !strings.Contains(fmt.Sprint(err), "unknown") {
		t.Fatal("unknown mode must fail")
	}
}

func TestToggleFollowsTheEditNotTheClobberedBody(t *testing.T) {
	// A status PATCH restored the ticked body after the maintainer unticked it.
	t.Setenv("GITHUB_RUN_ATTEMPT", "1") // a rerun judges the live box instead
	f := newFake(t, enabledState())
	live := f.body
	e := toggleEvent(strings.Replace(live, "- [x] ", "- [ ] ", 1))
	e.Changes.Body.From = live
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "" || checked(f.body) {
		t.Fatalf("a clobbered untick must still disable:\n%s", f.body)
	}
	// The same race on a tick: the live body shows the old, unticked box.
	f = newFake(t, state{})
	from := f.body
	e = toggleEvent(ticked())
	e.Changes.Body.From = from
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "write"}
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "marc" || !checked(f.body) {
		t.Fatalf("a clobbered tick must still enable:\n%s", f.body)
	}
	// An unauthorized tick stays refused even though the live box shows unticked.
	f = newFake(t, state{})
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "read"}
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "" || checked(f.body) {
		t.Fatalf("an unauthorized tick must not enable:\n%s", f.body)
	}
}

func TestRequeueWithoutAppTokenKeepsItsSlot(t *testing.T) {
	f := queueFake(t, enabledState(), "null", failedRemoval)
	f.noApp = true
	err := (ctl{f, "o/r"}).requeue(dequeued(head))
	s, _ := parseState(f.body)
	if err == nil || enqueued(f) || s.requeues != 0 || !strings.Contains(f.body, "no merge-queue app token") {
		t.Fatalf("err=%v\n%s", err, f.body)
	}
}

func TestControlDefersBelowTheReserve(t *testing.T) {
	path := t.TempDir() + "/event.json"
	if err := os.WriteFile(path, []byte(`{"number":7}`), 0o600); err != nil {
		t.Fatal(err)
	}
	for bucket, remaining := range map[string]int{"core": groupReserve + jobCost - 1, "graphql": 0} {
		f := newFake(t, state{})
		f.get["rate_limit"] = map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": 5000}, "graphql": map[string]int{"remaining": 5000}}}
		f.get["rate_limit"].(map[string]any)["resources"].(map[string]any)[bucket] = map[string]int{"remaining": remaining}
		if err := control("post", f, "o/r", "pull_request_target", path, ""); err != nil || len(f.calls) != 0 {
			t.Fatalf("%s: a deferred job must spend nothing: %v %v", bucket, err, f.calls)
		}
	}
	// Exactly at the reserve after its own cost the job still runs.
	f := newFake(t, state{})
	f.get["rate_limit"] = map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": groupReserve + jobCost}, "graphql": map[string]int{"remaining": groupReserve + jobCost}}}
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	if err := control("post", &absentThenPresent{fake: f}, "o/r", "pull_request_target", path, ""); err != nil || !f.wrote("POST repos/o/r/issues/7/comments") {
		t.Fatalf("a job that exactly fits must run: %v %v", err, f.calls)
	}
}

// A dropped untick or forged state line would leave an authorization in force.
func TestToggleNeverDefers(t *testing.T) {
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	f := newFake(t, enabledState())
	f.get["rate_limit"] = map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": groupReserve}}}
	live := f.body
	f.body = strings.Replace(live, "- [x] ", "- [ ] ", 1)
	e := toggleEvent(f.body)
	e.Changes.Body.From = live
	raw, err := json.Marshal(map[string]any{
		"action": e.Action, "sender": map[string]any{"login": "marc"},
		"issue":   map[string]any{"number": 7, "pull_request": map[string]any{"url": "u"}},
		"comment": map[string]any{"id": 20, "body": e.Comment.Body, "user": map[string]any{"id": botID}},
		"changes": map[string]any{"body": map[string]any{"from": live}},
	})
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/event.json"
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := control("toggle", f, "o/r", "issue_comment", path, ""); err != nil {
		t.Fatal(err)
	}
	if s, err := parseState(f.body); err != nil || s.enabledBy != "" {
		t.Fatalf("an untick below the reserve must clear the authorization: %+v %v", s, err)
	}
}

func TestToggleRerunJudgesTheLiveBoxNotTheOldEvent(t *testing.T) {
	// An old tick event is re-run from the Actions UI after a later untick.
	t.Setenv("GITHUB_RUN_ATTEMPT", "2")
	f := newFake(t, state{})
	from := f.body
	e := toggleEvent(ticked())
	e.Changes.Body.From = from
	f.get["repos/o/r/collaborators/marc/permission"] = map[string]string{"permission": "write"}
	if err := (ctl{f, "o/r"}).toggle(e); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "" || checked(f.body) {
		t.Fatalf("a re-run must not re-apply the old tick:\n%s", f.body)
	}
}

// drains reports a healthy reserve once, then one too low for another job.
type drains struct {
	*fake
	reads int
}

func (d *drains) Get(path string, target any) error {
	if path == "rate_limit" {
		d.reads++
		remaining := 5000
		if d.reads > 1 {
			remaining = groupReserve + jobCost - 1
		}
		return d.decode(map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": remaining}}}, target)
	}
	return d.fake.Get(path, target)
}

func TestBackfillStopsWhenTheReserveRunsOut(t *testing.T) {
	path := t.TempDir() + "/event.json"
	if err := os.WriteFile(path, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	f := newFake(t, state{})
	f.get["repos/o/r/pulls?state=open&per_page=100"] = []any{openPull(7, head), openPull(8, head)}
	d := &drains{fake: f}
	if err := control("post", d, "o/r", "workflow_dispatch", path, ""); err != nil || len(f.calls) != 0 {
		t.Fatalf("the backfill must stop before the first PR once the reserve is gone: %v %v", err, f.calls)
	}
}

// A re-run requeue job may only finish what its first attempt started: a later
// removal has its own job.
func TestRequeueReplayIsBoundToItsRemoval(t *testing.T) {
	t.Setenv("GITHUB_RUN_ID", "555")
	attempt := func(f *fake, n string) error {
		t.Setenv("GITHUB_RUN_ATTEMPT", n)
		return (ctl{f, "o/r"}).requeue(dequeued(head))
	}
	later := `[{"__typename":"RemovedFromMergeQueueEvent","id":"RM_2","reason":"failed_checks"}]`

	f := queueFake(t, enabledState(), "null", failedRemoval)
	f.noApp = true
	if err := attempt(f, "1"); err == nil || enqueued(f) {
		t.Fatalf("the first attempt has no app token and must fail: %v", err)
	}
	first := f.body
	f.noApp = false
	if err := attempt(f, "2"); err != nil || !enqueued(f) {
		t.Fatalf("a re-run for the same removal must requeue: %v\n%s", err, f.body)
	}

	// The PR was queued and removed again. Neither the first re-run nor the next
	// one may adopt that removal, with or without the app token.
	g := queueFake(t, enabledState(), "null", later)
	g.body = first
	for _, noApp := range []bool{true, false, false} {
		g.noApp = noApp
		if err := attempt(g, "2"); err != nil || enqueued(g) {
			t.Fatalf("a re-run used a later removal: %v\n%s", err, g.body)
		}
	}
	if s, _ := parseState(g.body); s.requeues != 0 || !strings.Contains(g.body, "Not requeued: this re-run job") {
		t.Fatalf("the refusal must be visible and use no slot:\n%s", g.body)
	}

	// A first attempt that recorded nothing leaves nothing to finish.
	h := queueFake(t, enabledState(), "null", failedRemoval)
	if err := attempt(h, "2"); err != nil || enqueued(h) {
		t.Fatalf("a re-run without a recorded removal must not requeue: %v\n%s", err, h.body)
	}
}

// longHistory serves full comment pages, with the control comment on page 1 when marked.
type longHistory struct {
	*fake
	marked bool
	reads  int
}

func (l *longHistory) Page(path string, n int, target any) error {
	if !strings.HasSuffix(path, "/comments?per_page=100") {
		return l.fake.Page(path, n, target)
	}
	if l.reads++; l.reads > 40 {
		return errors.New("unbounded listing")
	}
	page := make([]comment, pageSize)
	for i := range page {
		page[i] = comment{ID: int64(1000*n + i), Body: "chatter"}
	}
	if l.marked && n == 1 {
		page[0] = botComment(20, l.body)
	}
	return l.decode(page, target)
}

func TestCommentListingLimitFailsSafe(t *testing.T) {
	t.Setenv("GITHUB_RUN_ATTEMPT", "1")
	untick := func(f *fake) event {
		e := toggleEvent(strings.Replace(f.body, "- [x] ", "- [ ] ", 1))
		e.Changes.Body.From = f.body
		return e
	}
	for name, act := range map[string]func(c ctl, f *fake) error{
		"post":    func(c ctl, _ *fake) error { return c.post(7) },
		"locate":  func(c ctl, _ *fake) error { _, err := c.locate(failedRun(1)); return err },
		"rerun":   func(c ctl, _ *fake) error { return c.rerun(failedRun(1), 7) },
		"requeue": func(c ctl, _ *fake) error { return c.requeue(dequeued(head)) },
		"toggle":  func(c ctl, f *fake) error { return c.toggle(untick(f)) },
		"record":  func(c ctl, _ *fake) error { return c.record(7, func(s *state) { s.add("x") }) },
	} {
		f := rerunFake(t, enabledState(), head)
		l := &longHistory{fake: f}
		if err := act(ctl{l, "o/r"}, f); !errors.Is(err, errPageLimit) || l.reads != 10 || len(f.calls) != 0 || len(f.gql) != 0 {
			t.Errorf("%s must fail without a write: err=%v reads=%d calls=%v", name, err, l.reads, f.calls)
		}
	}
	// The control comment is among the pages read, so a long tail changes nothing.
	f := rerunFake(t, enabledState(), head)
	l := &longHistory{fake: f, marked: true}
	if err := (ctl{l, "o/r"}).toggle(untick(f)); err != nil {
		t.Fatal(err)
	}
	if s, _ := parseState(f.body); s.enabledBy != "" {
		t.Fatalf("the untick was lost:\n%s", f.body)
	}
}

func TestForkPullListingLimitFailsSafe(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	full := make([]any, pageSize)
	for i := range full {
		full[i] = openPull(7, head)
	}
	f.get["repos/o/r/commits/"+head+"/pulls"] = full
	f.get[forkList] = full
	r := failedRun(1)
	r.PullRequests = nil
	if n, err := (ctl{f, "o/r"}).locate(r); !errors.Is(err, errPageLimit) || n != 0 {
		t.Fatalf("a list that may be incomplete must name no PR: %d %v", n, err)
	}
}

func TestDedupeIsBounded(t *testing.T) {
	f := newFake(t, state{})
	var duplicates []comment
	for i := range 15 {
		duplicates = append(duplicates, botComment(int64(100+i), marker))
	}
	if err := (ctl{f, "o/r"}).dedupe(duplicates); err != nil || len(f.calls) != 10 {
		t.Fatalf("one run must delete at most 10 duplicates: %v %d", err, len(f.calls))
	}
}

// manyPulls lists full pages of one open PR.
type manyPulls struct {
	*absentThenPresent
	reads int
}

func (m *manyPulls) Page(path string, n int, target any) error {
	if path != "repos/o/r/pulls?state=open&per_page=100" {
		return m.absentThenPresent.Page(path, n, target)
	}
	if m.reads++; m.reads > 40 {
		return errors.New("unbounded listing")
	}
	page := make([]any, pageSize)
	for i := range page {
		page[i] = openPull(7, head)
	}
	return m.decode(page, target)
}

func TestBackfillListingLimitIsVisible(t *testing.T) {
	f := newFake(t, state{})
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	m := &manyPulls{absentThenPresent: &absentThenPresent{fake: f}}
	if err := control("post", m, "o/r", "workflow_dispatch", eventFile(t, event{}), ""); !errors.Is(err, errPageLimit) || m.reads != 10 {
		t.Fatalf("the backfill must fail at the limit: %v after %d pages", err, m.reads)
	}
	if !f.wrote("POST repos/o/r/issues/7/comments") {
		t.Fatalf("the PRs it did list must still get the comment: %v", f.calls)
	}
}
