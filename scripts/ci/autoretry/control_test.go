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

const head = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

// fake serves canned GETs and records every write. A write fails when its
// "METHOD path" is in fail.
type fake struct {
	t      *testing.T
	get    map[string]any
	body   string // live bot comment body, id 20
	calls  []string
	sent   map[string]map[string]string // fields of each Send, by call key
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
	if v, ok := f.get[path]; ok && n > 1 && v != nil {
		return f.decode([]any{}, target)
	}
	if strings.HasSuffix(path, "/comments?per_page=100") {
		if n > 1 {
			return f.decode([]comment{}, target)
		}
		return f.decode([]comment{{ID: 20, Body: f.body, User: struct {
			ID int64 `json:"id"`
		}{botID}}}, target)
	}
	v, ok := f.get[path]
	if !ok {
		f.t.Fatalf("unexpected page %s", path)
	}
	return f.decode(v, target)
}

func (f *fake) Send(method, path string, fields map[string]string) error {
	key := method + " " + path
	f.calls = append(f.calls, key)
	if f.sent == nil {
		f.sent = map[string]map[string]string{}
	}
	f.sent[key] = fields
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

func (f *fake) wrote(call string) bool {
	for _, c := range f.calls {
		if c == call {
			return true
		}
	}
	return false
}

func openPull(n int, sha string) map[string]any {
	return map[string]any{"number": n, "state": "open", "head": map[string]string{"sha": sha}}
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
	r := workflowRun{ID: 99, Name: "ci-feedback", HeadSHA: head, Event: "pull_request", Conclusion: "failure", Attempt: attempt, Path: ".github/workflows/ci-feedback.yml"}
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
	if err := (ctl{f, "o/r"}).rerun(failedRun(1)); err != nil {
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
		"disabled":      func() (*fake, workflowRun) { return rerunFake(t, state{}, head), failedRun(1) },
		"stale head":    func() (*fake, workflowRun) { return rerunFake(t, enabledState(), stale), failedRun(1) },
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
		"retarget run": func() (*fake, workflowRun) {
			r := failedRun(1)
			r.Path = ".github/workflows/ci-feedback-retarget.yml"
			return rerunFake(t, enabledState(), head), r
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
			if err := (ctl{f, "o/r"}).rerun(r); err != nil || len(f.calls) != 0 {
				t.Fatalf("must not rerun: %v %v", err, f.calls)
			}
		})
	}
}

func TestRerunFindsForkPRByHead(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	f.get["repos/o/r/commits/"+head+"/pulls"] = []any{openPull(7, head)}
	r := failedRun(1)
	r.PullRequests = nil
	if err := (ctl{f, "o/r"}).rerun(r); err != nil || !f.wrote("POST repos/o/r/actions/runs/99/rerun-failed-jobs") {
		t.Fatalf("%v %v", err, f.calls)
	}
}

func TestRerunFailureIsVisible(t *testing.T) {
	f := rerunFake(t, enabledState(), head)
	f.fail["POST repos/o/r/actions/runs/99/rerun-failed-jobs"] = errors.New("HTTP 403")
	if err := (ctl{f, "o/r"}).rerun(failedRun(1)); err == nil || !strings.Contains(f.body, "failed: HTTP 403") {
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
			return queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","reason":"manual"}]`), dequeued(head)
		},
		"merged": func() (*fake, event) {
			return queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","reason":"merged"}]`), dequeued(head)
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

func succeededRun(attempt int) workflowRun {
	r := botRerun(failedRun(attempt))
	r.Conclusion = "success"
	return r
}

// admitFake serves a PR on base whose comment log holds the given entries.
func admitFake(t *testing.T, base string, log ...string) *fake {
	s := enabledState()
	s.log = log
	f := newFake(t, s)
	f.get["repos/o/r/actions/runs/99"] = botRerun(workflowRun{ID: 99, HeadSHA: head, Status: "completed", Conclusion: "success", Attempt: 2})
	pr := openPull(7, head)
	pr["base"] = map[string]string{"ref": base}
	f.get["repos/o/r/pulls/7"] = pr
	return f
}

func botRerun(r workflowRun) workflowRun {
	r.Path = ".github/workflows/ci-feedback.yml"
	r.Triggering.Login = "github-actions[bot]"
	return r
}

const ownRerun = "Reran failed jobs of `ci-feedback` run 99 (attempt 1 → 2)"

func TestAdmitDispatchesTheGateAfterItsOwnSuccessfulRerun(t *testing.T) {
	for base, gate := range map[string]string{"dev": "ci-dev-gate.yml", "main": "ci-queue-worker.yml"} {
		f := admitFake(t, base, ownRerun)
		if err := (ctl{f, "o/r"}).rerun(succeededRun(2)); err != nil {
			t.Fatal(err)
		}
		call := "POST repos/o/r/actions/workflows/" + gate + "/dispatches"
		if len(f.calls) != 2 || !f.wrote(call) || !strings.Contains(f.body, "Dispatched `"+gate+"`") {
			t.Fatalf("%s: calls %v\n%s", base, f.calls, f.body)
		}
		sent := f.sent[call]
		if sent["ref"] != "main" {
			t.Fatalf("%s: must dispatch from main: %v", base, sent)
		}
		if base == "main" && sent["inputs[work]"] != `[{"head":"`+head+`","kind":"admission"}]` {
			t.Fatalf("main must dispatch the worker for its head only: %v", sent)
		}
		if base == "dev" && (sent["inputs[pr_number]"] != "7" || len(sent) != 2) {
			t.Fatalf("dev must dispatch the gate for PR 7 only: %v", sent)
		}
		// A replay of the same completed event dispatches nothing more.
		f.calls = nil
		if err := (ctl{f, "o/r"}).rerun(succeededRun(2)); err != nil || len(f.calls) != 0 {
			t.Fatalf("%s: replay dispatched again: %v %v", base, err, f.calls)
		}
	}
}

func TestAdmitSkips(t *testing.T) {
	cases := map[string]func() (*fake, workflowRun){
		"first attempt": func() (*fake, workflowRun) { return admitFake(t, "dev", ownRerun), succeededRun(1) },
		"failed rerun": func() (*fake, workflowRun) {
			r := succeededRun(2)
			r.Conclusion = "failure"
			return admitFake(t, "dev", ownRerun), r
		},
		"human rerun with a forged log": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			f.get["repos/o/r/actions/runs/99"] = workflowRun{ID: 99, HeadSHA: head, Status: "completed", Conclusion: "success", Attempt: 2, Path: ".github/workflows/ci-feedback.yml", Triggering: struct {
				Login string `json:"login"`
			}{"someone"}}
			return f, succeededRun(2)
		},
		"retarget rerun": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			live := botRerun(workflowRun{ID: 99, HeadSHA: head, Status: "completed", Conclusion: "success", Attempt: 2})
			live.Path = ".github/workflows/ci-feedback-retarget.yml"
			f.get["repos/o/r/actions/runs/99"] = live
			return f, succeededRun(2)
		},
		"already dispatched": func() (*fake, workflowRun) {
			return admitFake(t, "dev", "Dispatched `ci-dev-gate.yml` for this PR after run 99 attempt 2"), succeededRun(2)
		},
		"other base": func() (*fake, workflowRun) { return admitFake(t, "release/1", ownRerun), succeededRun(2) },
		"human payload": func() (*fake, workflowRun) {
			r := succeededRun(2)
			r.Triggering.Login = "someone"
			return admitFake(t, "dev", ownRerun), r
		},
		"not a pull_request run": func() (*fake, workflowRun) {
			r := succeededRun(2)
			r.Event = "push"
			return admitFake(t, "dev", ownRerun), r
		},
		"live attempt moved on": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			f.get["repos/o/r/actions/runs/99"] = botRerun(workflowRun{ID: 99, HeadSHA: head, Status: "completed", Conclusion: "success", Attempt: 3})
			return f, succeededRun(2)
		},
		"live run still running": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			f.get["repos/o/r/actions/runs/99"] = botRerun(workflowRun{ID: 99, HeadSHA: head, Status: "in_progress", Attempt: 2})
			return f, succeededRun(2)
		},
		"live head differs": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			f.get["repos/o/r/actions/runs/99"] = botRerun(workflowRun{ID: 99, HeadSHA: strings.Repeat("b", 40), Status: "completed", Conclusion: "success", Attempt: 2})
			return f, succeededRun(2)
		},
		"live conclusion differs": func() (*fake, workflowRun) {
			f := admitFake(t, "dev", ownRerun)
			f.get["repos/o/r/actions/runs/99"] = botRerun(workflowRun{ID: 99, HeadSHA: head, Status: "completed", Conclusion: "failure", Attempt: 2})
			return f, succeededRun(2)
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			f, r := setup()
			if err := (ctl{f, "o/r"}).admit(r); err != nil || len(f.calls) != 0 {
				t.Fatalf("must not dispatch: %v %v", err, f.calls)
			}
		})
	}
}

func TestAdmitDispatchFailureIsVisible(t *testing.T) {
	f := admitFake(t, "dev", ownRerun)
	f.fail["POST repos/o/r/actions/workflows/ci-dev-gate.yml/dispatches"] = errors.New("HTTP 403")
	if err := (ctl{f, "o/r"}).rerun(succeededRun(2)); err == nil || !strings.Contains(f.body, "failed for run 99 attempt 2: HTTP 403") || strings.Contains(f.body, "after run 99 attempt 2") {
		t.Fatalf("err=%v\n%s", err, f.body)
	}
	// Re-running the red job retries the dispatch.
	delete(f.fail, "POST repos/o/r/actions/workflows/ci-dev-gate.yml/dispatches")
	f.calls = nil
	if err := (ctl{f, "o/r"}).rerun(succeededRun(2)); err != nil || !f.wrote("POST repos/o/r/actions/workflows/ci-dev-gate.yml/dispatches") {
		t.Fatalf("retry did not dispatch: %v %v", err, f.calls)
	}
}

// The live run proves auto-retry started the attempt, so an untick or a missing
// comment mid-rerun must not strand the PR.
func TestAdmitDoesNotNeedTheCheckbox(t *testing.T) {
	const call = "POST repos/o/r/actions/workflows/ci-dev-gate.yml/dispatches"
	f := admitFake(t, "dev", ownRerun)
	f.body = strings.Replace(f.body, "- [x] ", "- [ ] ", 1)
	if err := (ctl{f, "o/r"}).admit(succeededRun(2)); err != nil || !f.wrote(call) {
		t.Fatalf("unticked comment: %v %v", err, f.calls)
	}
	g := admitFake(t, "dev", ownRerun)
	gone := &absentThenPresent{fake: g}
	if err := (ctl{gone, "o/r"}).admit(succeededRun(2)); err != nil || !g.wrote(call) {
		t.Fatalf("missing comment: %v %v", err, g.calls)
	}
}

func eventFile(t *testing.T, r workflowRun) string {
	t.Helper()
	raw, err := json.Marshal(event{WorkflowRun: r})
	if err != nil {
		t.Fatal(err)
	}
	path := t.TempDir() + "/event.json"
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// A success-admit deferred below the reserve spends nothing, not even a comment
// write, and fails the job so that re-running it retries.
func TestControlFailsADeferredAdmission(t *testing.T) {
	low := map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": groupReserve + jobCost - 1}}}
	f := admitFake(t, "dev", ownRerun)
	f.get["rate_limit"] = low
	err := control("rerun", f, "o/r", "workflow_run", eventFile(t, succeededRun(2)), "")
	if err == nil || !strings.Contains(err.Error(), "admission deferred") || len(f.calls) != 0 || strings.Contains(f.body, "after run 99 attempt 2") {
		t.Fatalf("a deferred admission must fail without spending or marking done: err=%v calls=%v\n%s", err, f.calls, f.body)
	}
	// Other deferred work (a failed-run rerun, a human's successful rerun) is dropped quietly.
	human := succeededRun(2)
	human.Triggering.Login = "someone"
	for _, r := range []workflowRun{failedRun(1), human} {
		g := admitFake(t, "dev", ownRerun)
		g.get["rate_limit"] = low
		if err := control("rerun", g, "o/r", "workflow_run", eventFile(t, r), ""); err != nil || len(g.calls) != 0 {
			t.Fatalf("must be dropped quietly: %v %v", err, g.calls)
		}
	}
	// Once the window resets the same event dispatches.
	f.get["rate_limit"] = map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": 5000}}}
	if err := control("rerun", f, "o/r", "workflow_run", eventFile(t, succeededRun(2)), ""); err != nil || !f.wrote("POST repos/o/r/actions/workflows/ci-dev-gate.yml/dispatches") {
		t.Fatalf("retry after the reset: %v %v", err, f.calls)
	}
}

// removalRun replays the job of removal RM_1 as attempt 2 of run 555.
func replaying(t *testing.T, attempt string) {
	t.Setenv("GITHUB_RUN_ID", "555")
	t.Setenv("GITHUB_RUN_ATTEMPT", attempt)
}

// A job replayed after a credential failure may spend the slot it preserved,
// only for the removal it first acted on.
func TestRequeueReplayIsBoundToItsRemoval(t *testing.T) {
	replaying(t, "1")
	f := queueFake(t, enabledState(), "null", failedRemoval)
	f.noApp = true
	if err := (ctl{f, "o/r"}).requeue(dequeued(head)); err == nil || enqueued(f) {
		t.Fatalf("first attempt without a token must fail: %v", err)
	}
	if !strings.Contains(f.body, "(removal RM_1, run 555)") {
		t.Fatalf("the first attempt must log its removal:\n%s", f.body)
	}
	// The token is back and the replay sees the same removal.
	replaying(t, "2")
	f.noApp = false
	if err := (ctl{f, "o/r"}).requeue(dequeued(head)); err != nil || !enqueued(f) {
		t.Fatalf("replay of the same removal must requeue: %v\n%s", err, f.body)
	}
	// A later removal (same head) must not borrow the preserved slot.
	g := queueFake(t, enabledState(), "null", `[{"__typename":"RemovedFromMergeQueueEvent","id":"RM_2","reason":"failed_checks"}]`)
	g.body = f.body
	g.body = strings.Replace(g.body, "requeues=1", "requeues=0", 1)
	if err := (ctl{g, "o/r"}).requeue(dequeued(head)); err != nil || enqueued(g) || !strings.Contains(g.body, "not for the latest removal") {
		t.Fatalf("a replay must not spend a later removal's slot: %v\n%s", err, g.body)
	}
}

func TestDedupeIsBounded(t *testing.T) {
	f := newFake(t, state{})
	var dups []comment
	for i := range maxDedupes + 5 {
		d := comment{ID: int64(100 + i)}
		d.User.ID = botID
		dups = append(dups, d)
	}
	if err := (ctl{f, "o/r"}).dedupe(dups); err != nil || len(f.calls) != maxDedupes {
		t.Fatalf("deletions must be capped at %d per run: %v %d", maxDedupes, err, len(f.calls))
	}
}

// fullPages answers every page with 100 unrelated comments.
type fullPages struct{ *fake }

func (p fullPages) Page(path string, n int, target any) error {
	page := make([]comment, pageSize)
	for i := range page {
		page[i] = comment{ID: int64(1000*n + i), Body: "chatter"}
	}
	return p.decode(page, target)
}

func TestFindIsPageBounded(t *testing.T) {
	f := newFake(t, state{})
	f.get["repos/o/r/pulls/7"] = openPull(7, head)
	pages := &countingPages{fullPages: fullPages{f}}
	// No marker within the bound: refuse, so a second comment is never posted.
	if _, _, err := (ctl{pages, "o/r"}).find(7); !errors.Is(err, errPageLimit) || pages.reads != maxPages {
		t.Fatalf("err=%v reads=%d (want %d)", err, pages.reads, maxPages)
	}
	if err := (ctl{pages, "o/r"}).post(7); err == nil {
		t.Fatal("post must not create a comment it cannot rule out")
	}
}

type countingPages struct {
	fullPages
	reads int
}

func (c *countingPages) Page(path string, n int, target any) error {
	c.reads++
	return c.fullPages.Page(path, n, target)
}

func TestBackfillPagesStopAtTheReserve(t *testing.T) {
	path := eventFile(t, workflowRun{})
	f := newFake(t, state{})
	f.get["repos/o/r/pulls?state=open&per_page=100"] = []any{openPull(7, head)}
	// Healthy for the job gate and the first page, low before the first PR.
	d := &drainsAfter{fake: f, healthy: 2}
	if err := control("post", d, "o/r", "workflow_dispatch", path, ""); err != nil || len(f.calls) != 0 {
		t.Fatalf("the walk must stop before posting once the reserve is gone: %v %v", err, f.calls)
	}
}

type drainsAfter struct {
	*fake
	healthy, reads int
}

func (d *drainsAfter) Get(path string, target any) error {
	if path == "rate_limit" {
		d.reads++
		remaining := 5000
		if d.reads > d.healthy {
			remaining = groupReserve + jobCost - 1
		}
		return d.decode(map[string]any{"resources": map[string]any{"core": map[string]int{"remaining": remaining}}}, target)
	}
	return d.fake.Get(path, target)
}
