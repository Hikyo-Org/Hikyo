package main

import (
	"context"
	"encoding/json/v2"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A callback starts its publisher without discovery, so the publisher finds the PR
// itself. The choice must equal discover-dev-prs.sh's: the lowest-numbered open PR on
// the exact head that dev judges. GitHub lists no PR in the callback of a fork's run.
func TestDevCallbackFindsItsPRInTheLiveList(t *testing.T) {
	const list = "pulls?state=open&per_page=100&page=1"
	stacked := func(p *pull, base string) {
		p.Base.Ref = "feat/lower"
		p.Stack.Base.Ref, p.Stack.Base.SHA = base, strings.Repeat("d", 40)
	}
	for _, tc := range []struct {
		name  string
		event string
		pulls func(p pull) []pull
		want  int
		fails bool
	}{
		{name: "same repository", pulls: func(p pull) []pull { return []pull{p} }, want: 7},
		{name: "fork", pulls: func(p pull) []pull {
			p.Head.Repo.ID, p.Head.Repo.FullName = 99, "contributor/hikyo"
			return []pull{p}
		}, want: 7},
		{name: "retargeted to dev", pulls: func(p pull) []pull { p.Base.Ref = "dev"; return []pull{p} }, want: 7},
		{name: "retargeted to main", pulls: func(p pull) []pull { p.Base.Ref = "main"; return []pull{p} }},
		{name: "two dev PRs on one head", pulls: func(p pull) []pull {
			other := p
			other.Number = 5
			return []pull{p, other}
		}, want: 5},
		{name: "a main PR on the same head", pulls: func(p pull) []pull {
			other := p
			other.Number, other.Base.Ref = 5, "main"
			return []pull{other, p}
		}, want: 7},
		{name: "stacked on dev", pulls: func(p pull) []pull { stacked(&p, "dev"); return []pull{p} }, want: 7},
		{name: "stacked on main", pulls: func(p pull) []pull { stacked(&p, "main"); return []pull{p} }},
		{name: "head moved on", pulls: func(p pull) []pull { p.Head.SHA = strings.Repeat("d", 40); return []pull{p} }},
		{name: "no open PR", pulls: func(pull) []pull { return []pull{} }},
		{name: "another event", event: "push", pulls: func(p pull) []pull { return []pull{p} }, fails: true},
		{name: "unreadable list, and no dev record that could admit a merge", fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newDevFixture(t)
			f.pr.Number = 7
			if tc.pulls != nil {
				f.api.responses[f.c.endpoint(list)] = tc.pulls(f.pr)
			} else {
				delete(f.api.responses, f.c.endpoint(list))
			}
			name := tc.event
			if name == "" {
				name = "workflow_run"
			}
			f.q.expectedHead = f.pr.Head.SHA
			got, err := f.q.devCallbackPR(context.Background(), name, event{Repository: f.pr.Base.Repo})
			if (err != nil) != tc.fails || got != tc.want {
				t.Fatalf("routed to PR %d (%v), want %d", got, err, tc.want)
			}
			if len(f.api.writes) != 0 {
				t.Fatalf("routing wrote: %+v", f.api.writes)
			}
		})
	}
}

// Two PRs on one head stay refused whichever of them routing names.
func TestDevCallbackOfAHeadSharedByTwoPRsPublishesNoSuccess(t *testing.T) {
	f := newDevFixture(t)
	other := f.pr
	other.Number++
	f.api.responses[f.c.endpoint("pulls?state=open&per_page=100&page=1")] = []pull{other, f.pr}
	f.c.repo.DefaultBranch = "main"
	repo := f.pr.Base.Repo
	repo.DefaultBranch = "main"
	e := event{Repository: repo, Run: run{Event: "pull_request", Path: feedbackWorkflowPath, Repository: repo, HeadSHA: f.pr.Head.SHA}}
	number, err := f.q.devCallbackPR(context.Background(), "workflow_run", e)
	if err != nil || number != f.pr.Number {
		t.Fatalf("routed to PR %d: %v", number, err)
	}
	if err := f.q.executeDev(context.Background(), "workflow_run", e, number); err != nil {
		t.Fatal(err)
	}
	f.assertNoSuccess(t)
}

// The old flow found the PR in another job, so a list the publisher could not read
// still ended in a blocking record. Routing in the publisher must not lose that: a
// rerun of green feedback whose callback fails here would keep the old success.
func TestDevCallbackThatCannotRouteBlocksAnEarlierSuccess(t *testing.T) {
	f := newDevFixture(t)
	if err := f.admit(); err != nil {
		t.Fatal(err)
	}
	if v := newestQueueCheck(f.api.checks); v == nil || v.Conclusion != "success" {
		t.Fatalf("fixture has no success to revoke: %+v", v)
	}
	delete(f.api.responses, f.c.endpoint("pulls?state=open&per_page=100&page=1"))
	f.q.expectedHead = f.pr.Head.SHA
	repo := f.pr.Base.Repo
	repo.DefaultBranch = "main"
	if number, err := f.q.devCallbackPR(context.Background(), "workflow_run", event{Repository: repo}); err == nil || number != 0 {
		t.Fatalf("an unreadable list routed to PR %d", number)
	}
	if v := newestQueueCheck(f.api.checks); !blockingQueueCheck(v) {
		t.Fatalf("an unrouted callback left the earlier success standing: %+v", v)
	}
}

// Routing and setup share the work clock, so it can run out before the pass reads
// anything. Any other failure of that first read still writes nothing.
func TestDevPassWithoutAWorkClockBlocksAnEarlierSuccess(t *testing.T) {
	for _, expired := range []bool{true, false} {
		t.Run(fmt.Sprintf("expired=%t", expired), func(t *testing.T) {
			f := newDevFixture(t)
			if err := f.admit(); err != nil {
				t.Fatal(err)
			}
			repo := f.pr.Base.Repo
			repo.DefaultBranch = "main"
			delete(f.api.responses, "repos/"+repo.FullName)
			f.c.repo = repository{}
			f.q.expectedHead = f.pr.Head.SHA
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if expired {
				cancel()
			}
			e := event{Repository: repo, Run: run{Event: "pull_request", Path: feedbackWorkflowPath, Repository: repo, HeadSHA: f.pr.Head.SHA}}
			if err := f.q.executeDev(ctx, "workflow_run", e, f.pr.Number); err == nil {
				t.Fatal("a pass without its first read passed")
			}
			if blocked := blockingQueueCheck(newestQueueCheck(f.api.checks)); blocked != expired {
				t.Fatalf("earlier success blocked = %t, want %t: %+v", blocked, expired, f.api.checks)
			}
		})
	}
}

// The workflow starts the publisher with --dev-pr 0 for every callback, and those runs
// cannot happen before main holds the workflow, so this runs main itself with a stub gh.
func TestDevMainRoutesACallbackBeforeTheReserveCheck(t *testing.T) {
	if args := os.Getenv("PRGATE_ROUTE_ARGS"); args != "" {
		os.Args = append([]string{"pr-gate"}, strings.Fields(args)...)
		main()
		return
	}
	f := newDevFixture(t)
	if err := f.admit(); err != nil {
		t.Fatal(err)
	}
	encode := func(v any) string {
		body, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	answer := func(nodes ...any) string {
		return encode(map[string]any{"data": map[string]any{"repository": map[string]any{"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": ""}, "nodes": append([]any{}, nodes...)}}}})
	}
	found := answer(graphQLPullFixture(f.pr))
	repo := f.pr.Base.Repo
	repo.DefaultBranch = "main"
	// The head holds the success that the fixture published.
	suites := encode(map[string]any{"data": map[string]any{"repository": map[string]any{"databaseId": repo.ID, "object": map[string]any{"oid": f.pr.Head.SHA, "checkSuites": map[string]any{"totalCount": 1}}}}})
	checks := encode(map[string]any{"total_count": len(f.api.checks), "check_runs": f.api.checks})
	for _, tc := range []struct {
		name, event, list string
		age               int64 // seconds since the job started; the work clock ends at 45
		remaining         int
		exit              int
		says              string
		reads             []string
	}{
		// Past the reserve check main reconciles the routed PR, whose first read the stub refuses.
		{"a dev PR", "workflow_run", found, 0, 5000, 1, "HTTP 404", []string{"list", "rate_limit", "repos/" + repo.FullName}},
		{"a dev PR in a spent window", "workflow_run", found, 0, 10, 1, "deferred:", []string{"list", "rate_limit"}},
		{"no dev PR", "workflow_run", answer(), 0, 10, 0, "nothing to publish", []string{"list"}},
		{"another event", "push", found, 0, 5000, 1, "only a feedback callback", nil},
		// The stub refuses both the new blocking record and the fallback that fails the old one.
		{"an unreadable list blocks the success", "workflow_run", "", 0, 5000, 1, "HTTP 404", []string{"list", "rate_limit", "POST", "PATCH"}},
		{"an unreadable list in a spent window", "workflow_run", "", 0, 10, 1, "deferred:", []string{"list", "rate_limit"}},
		{"so does a work clock that ran out", "workflow_run", found, 46, 5000, 1, "deadline exceeded", []string{"rate_limit", "POST", "PATCH"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			log := filepath.Join(dir, "reads")
			fakeGH(t, fmt.Sprintf(`case "$*" in
*pullRequests*) echo list >>%[1]q; [ -s %[2]q/list ] || { echo 'gh: Not Found (HTTP 404)' >&2; exit 1; }; cat %[2]q/list ;;
*--method*) echo "$3" >>%[1]q; echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
*checkSuites*) cat %[2]q/suites ;;
*check-runs*) cat %[2]q/checks ;;
*rate_limit*) echo rate_limit >>%[1]q; echo '{"resources":{"core":{"remaining":%[3]d},"graphql":{"remaining":%[3]d}}}' ;;
*) echo "$2" >>%[1]q; echo 'gh: Not Found (HTTP 404)' >&2; exit 1 ;;
esac`, log, dir, tc.remaining))
			payload := filepath.Join(dir, "event")
			body := encode(event{Repository: repo, Run: run{Event: "pull_request", Path: feedbackWorkflowPath, Repository: repo, HeadSHA: f.pr.Head.SHA}})
			for name, data := range map[string]string{"list": tc.list, "suites": suites, "checks": checks, "event": body} {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			started := time.Now().Unix() - tc.age
			cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDevMainRoutesACallbackBeforeTheReserveCheck$")
			cmd.Env = append(os.Environ(), "PRGATE_ROUTE_ARGS=--dev --dev-pr 0 --expected-head "+f.pr.Head.SHA,
				"GH_REPO="+repo.FullName, "GITHUB_EVENT_NAME="+tc.event, "GITHUB_EVENT_PATH="+payload, "GITHUB_RUN_ATTEMPT=1",
				"PR_GATE_STARTED_AT="+strconv.FormatInt(started, 10), "PR_GATE_DEADLINE="+strconv.FormatInt(started+admissionSeconds, 10))
			out, _ := cmd.CombinedOutput()
			reads, err := os.ReadFile(log)
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if cmd.ProcessState.ExitCode() != tc.exit || !strings.Contains(string(out), tc.says) || strings.Join(strings.Fields(string(reads)), " ") != strings.Join(tc.reads, " ") {
				t.Fatalf("exit %d after reads %q, want %d after %q:\n%s", cmd.ProcessState.ExitCode(), strings.Fields(string(reads)), tc.exit, tc.reads, out)
			}
		})
	}
}
