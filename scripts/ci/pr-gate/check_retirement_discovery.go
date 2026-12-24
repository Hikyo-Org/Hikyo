package main

import (
	"context"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/Hikyo-Org/hikyo/scripts/ci/checksuites"
)

const retirementHistoryPages = 20
const retirementHistoryWindow = 1000
const retirementHistoryHeads = 100
const retirementReporterTargets = 100

type reporterRetirementTarget struct {
	Head    string `json:"head"`
	Run     int64  `json:"run"`
	Attempt int64  `json:"attempt"`
}

type retirementHistoryScope struct {
	Snapshot         string `json:"snapshot"`
	MaxCommits       int    `json:"max_commits"`
	ScannedCommits   int    `json:"scanned_commits"`
	CompleteAncestry bool   `json:"complete_ancestry"`
	WindowLimited    bool   `json:"window_limited"`
	NextCursor       string `json:"next_cursor,omitempty"`
}

type retirementTargets struct {
	HistoryScope       retirementHistoryScope     `json:"history_scope"`
	Queue              []string                   `json:"queue_heads"`
	Observation        []string                   `json:"observation_heads"`
	ObservationBatches [][]string                 `json:"observation_batches"`
	ReporterTargets    []reporterRetirementTarget `json:"reporter_targets"`
}

type retirementPageInfo struct {
	More *bool   `json:"hasNextPage"`
	End  *string `json:"endCursor"`
}

type retirementCount struct {
	Total *int `json:"totalCount"`
}

type retirementHistoryCommit struct {
	OID    string `json:"oid"`
	Rollup *struct {
		State    string `json:"state"`
		Contexts struct {
			Runs []struct {
				State string `json:"state"`
				Count *int   `json:"count"`
			} `json:"checkRunCountsByState"`
		} `json:"contexts"`
	} `json:"statusCheckRollup"`
	Suites *struct {
		Total *int `json:"totalCount"`
	} `json:"checkSuites"`
	Oldest struct {
		Nodes []struct {
			All  *retirementCount `json:"all"`
			Done *retirementCount `json:"done"`
		} `json:"nodes"`
	} `json:"oldest"`
}

// finished reports whether every owned check run on the commit finished. The
// rollup leaves out suites of events such as workflow_run, and GitHub puts the
// runs a publisher creates in the commit's oldest github-actions suite, so that
// suite's own counts must agree. Anything absent or unknown reads as unfinished,
// so the commit is read in full.
func (r retirementHistoryCommit) finished() bool {
	if len(r.Oldest.Nodes) != 1 {
		return false
	}
	if oldest := r.Oldest.Nodes[0]; oldest.All == nil || oldest.Done == nil || oldest.All.Total == nil || oldest.Done.Total == nil || *oldest.All.Total != *oldest.Done.Total {
		return false
	}
	total := 0
	for _, runs := range r.Rollup.Contexts.Runs {
		if runs.Count == nil || *runs.Count < 0 {
			return false
		}
		switch runs.State {
		case "ACTION_REQUIRED", "CANCELLED", "COMPLETED", "FAILURE", "NEUTRAL", "SKIPPED", "STALE", "STARTUP_FAILURE", "SUCCESS", "TIMED_OUT":
			total += *runs.Count
		default:
			if *runs.Count != 0 {
				return false
			}
		}
	}
	return total > 0
}

func (c *controller) retirementHistoryQuery(head, after string, first int) string {
	parts := strings.Split(c.repoName, "/")
	args := fmt.Sprintf("first:%d", first)
	if after != "" {
		args += fmt.Sprintf(",after:%q", after)
	}
	return fmt.Sprintf(`query{repository(owner:%q,name:%q){databaseId object(oid:%q){... on Commit{oid history(%s){nodes{oid statusCheckRollup{state contexts{checkRunCountsByState{state count}}} checkSuites{totalCount} oldest:checkSuites(first:1,filterBy:{appId:%d}){nodes{all:checkRuns(first:1,filterBy:{checkType:LATEST}){totalCount} done:checkRuns(first:1,filterBy:{checkType:LATEST,statuses:[COMPLETED]}){totalCount}}}} pageInfo{hasNextPage endCursor}}}}}}`, parts[0], parts[1], head, args, actionsAppID)
}

// This read-only scheduled scan never acquires a writer lease or publishes a
// verdict. It inspects at most the newest 1000 commits of an immutable main
// snapshot and explicitly reports when older ancestry remains outside that window.
// Each discovered head is merely a hint for the existing independent
// per-context ownership, live-role and readback proof under the proper lease.
func (c *controller) discoverRetirements(ctx context.Context, name string, e event) (targets retirementTargets, err error) {
	scan := newRetirementDiscoveryScan()
	defer func() {
		err = scan.deadlineDiagnostic(err)
		if reportErr := scan.report(c.diagnostics, err); reportErr != nil {
			err = errors.Join(err, reportErr)
		}
		if err != nil {
			targets = retirementTargets{}
		}
	}()
	targets = retirementTargets{Queue: []string{}, Observation: []string{}, ObservationBatches: [][]string{}, ReporterTargets: []reporterRetirementTarget{}}
	if err := c.initRepository(ctx); err != nil {
		return targets, err
	}
	reader := *c
	reader.api = retirementDiscoveryReadAPI{api: c.api, scan: scan}
	c = &reader
	trustedSource := name == "schedule" || name == "workflow_dispatch" && e.Ref == "refs/heads/"+c.repo.DefaultBranch && e.Inputs.Head == "" && e.Inputs.PR == "" && e.Inputs.Work == ""
	if !trustedSource || c.expectedHead != "" || e.Repository.ID != c.repo.ID || !strings.EqualFold(e.Repository.FullName, c.repoName) || e.Repository.DefaultBranch != c.repo.DefaultBranch || os.Getenv("GITHUB_REF") != "refs/heads/"+c.repo.DefaultBranch {
		return targets, errors.New("retirement discovery requires a trusted default-branch schedule or empty-head dispatch without a writer lease")
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := c.api.read(ctx, c.endpoint("git/ref/heads/"+c.repo.DefaultBranch), &ref); err != nil {
		return targets, err
	}
	if ref.Ref != "refs/heads/"+c.repo.DefaultBranch || ref.Object.Type != "commit" || !shaPattern.MatchString(ref.Object.SHA) {
		return targets, errors.New("retirement discovery could not authenticate current main")
	}
	head, after := ref.Object.SHA, ""
	scan.snapshot = head
	seenCommits, seenCursors := make(map[string]bool), make(map[string]bool)
	queue, observation := make(map[string]bool), make(map[string]bool)
	seenHeads := make(map[string]bool)
	reporters := make(map[string]reporterRetirementTarget)
	candidates := []string{}
	manySuites := make(map[string]bool)
	for page := 1; page <= retirementHistoryPages; page++ {
		first := min(100, retirementHistoryWindow-len(seenCommits))
		var response struct {
			Errors []jsontext.Value `json:"errors"`
			Data   struct {
				Repo *struct {
					ID     int64 `json:"databaseId"`
					Object *struct {
						OID     string `json:"oid"`
						History struct {
							Nodes []retirementHistoryCommit `json:"nodes"`
							Page  retirementPageInfo        `json:"pageInfo"`
						} `json:"history"`
					} `json:"object"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := c.api.read(ctx, "graphql:"+c.retirementHistoryQuery(head, after, first), &response); err != nil {
			return retirementTargets{}, fmt.Errorf("retirement history page %d: %w", page, err)
		}
		scan.historyPages++
		if len(response.Errors) != 0 {
			return retirementTargets{}, graphQLDiagnostic(response.Errors)
		}
		repo := response.Data.Repo
		if repo == nil || repo.ID != c.repo.ID || repo.Object == nil || repo.Object.OID != head || repo.Object.History.Nodes == nil || len(repo.Object.History.Nodes) > first || repo.Object.History.Page.More == nil {
			return retirementTargets{}, errors.New("incomplete or foreign retirement main-history snapshot")
		}
		part := repo.Object.History
		if len(part.Nodes) == 0 {
			return retirementTargets{}, errors.New("empty retirement history page cannot establish complete ancestry")
		}
		if page == 1 && part.Nodes[0].OID != head {
			return retirementTargets{}, errors.New("retirement history did not start at authenticated main")
		}
		for _, commit := range part.Nodes {
			scan.commitsExamined++
			if !shaPattern.MatchString(commit.OID) || seenCommits[commit.OID] {
				return retirementTargets{}, errors.New("duplicate or invalid retirement history commit")
			}
			seenCommits[commit.OID] = true
			if commit.Rollup == nil {
				continue
			}
			switch commit.Rollup.State {
			case "SUCCESS":
				continue
			case "ERROR", "EXPECTED", "FAILURE", "PENDING":
				// Only a count is read, so no foreign app object is traversed.
				if commit.Suites == nil || commit.Suites.Total == nil || *commit.Suites.Total < 0 {
					return retirementTargets{}, errors.New("incomplete retirement history check suite count")
				}
				many := *commit.Suites.Total > checksuites.Margin
				// Oversized commits are always scanned: the rollup was compared with
				// REST only within the margin.
				if !many && commit.finished() {
					continue
				}
				candidates = append(candidates, commit.OID)
				manySuites[commit.OID] = many
			default:
				return retirementTargets{}, errors.New("unknown aggregate retirement rollup state")
			}
		}
		if !*part.Page.More {
			targets.HistoryScope.CompleteAncestry = true
			break
		}
		if part.Page.End == nil || *part.Page.End == "" || len(*part.Page.End) > 1024 || seenCursors[*part.Page.End] {
			return retirementTargets{}, errors.New("missing or repeated retirement history cursor")
		}
		after = *part.Page.End
		seenCursors[after] = true
		if len(seenCommits) == retirementHistoryWindow {
			targets.HistoryScope.WindowLimited = true
			targets.HistoryScope.NextCursor = after
			break
		}
		if page == retirementHistoryPages {
			return retirementTargets{}, errors.New("retirement discovery could not complete its recent window within the 20-page read budget; operator review required")
		}
	}
	// One pool for the whole window: read page by page, the oversized commits of
	// different pages would queue up and spend the deadline.
	inventories, err := c.retirementCandidateInventories(ctx, candidates, manySuites, scan)
	if err != nil {
		return retirementTargets{}, err
	}
	for _, inventory := range inventories {
		if !inventory.queue && !inventory.observation && len(inventory.reporters) == 0 {
			continue
		}
		seenHeads[inventory.head] = true
		if len(seenHeads) > retirementHistoryHeads {
			return retirementTargets{}, errors.New("retirement discovery exceeds 100 heads; operator backfill required before retry")
		}
		if inventory.queue {
			queue[inventory.head] = true
		}
		if inventory.observation {
			observation[inventory.head] = true
		}
		for _, target := range inventory.reporters {
			key := fmt.Sprintf("%d:%d", target.Run, target.Attempt)
			if old, exists := reporters[key]; exists && old.Head != target.Head {
				return retirementTargets{}, errors.New("reporter source attempt has ambiguous discovery heads")
			}
			reporters[key] = target
			if len(reporters) > retirementReporterTargets {
				return retirementTargets{}, errors.New("reporter discovery exceeds 100 source attempts; operator backfill required")
			}
		}
	}
	targets.HistoryScope.Snapshot = head
	targets.HistoryScope.MaxCommits = retirementHistoryWindow
	targets.HistoryScope.ScannedCommits = len(seenCommits)
	for head := range queue {
		targets.Queue = append(targets.Queue, head)
	}
	for head := range observation {
		targets.Observation = append(targets.Observation, head)
	}
	sort.Strings(targets.Queue)
	sort.Strings(targets.Observation)
	targets.ObservationBatches = retirementObservationBatches(targets.Observation)
	for _, target := range reporters {
		targets.ReporterTargets = append(targets.ReporterTargets, target)
	}
	sort.Slice(targets.ReporterTargets, func(i, j int) bool {
		a, b := targets.ReporterTargets[i], targets.ReporterTargets[j]
		if a.Run != b.Run {
			return a.Run < b.Run
		}
		return a.Attempt < b.Attempt
	})
	return targets, nil
}

var errRetirementChecksChanged = errors.New("retirement check inventory changed during the read")

var errRetirementCheckOverflow = errors.New("retirement check inventory exceeds its complete 1000-record budget; operator review required")

// REST exposes each check's app identity without traversing a foreign app's
// GraphQL object, which can be denied by that app owner's IP allow list. Latest
// preserves effective-context discovery; the worker later authenticates all owned
// historical checks before cancellation. This returns every unfinished latest
// check on head, never a partial set.
//
// A commit can hold more than 1000 completed records forever, and no backfill
// lowers that count. REST also lists runs from only the newest 1000 check
// suites, so manySuites (more than checksuites.Margin) makes that listing
// partial however few records it shows. Either way, GraphQL finds the github-actions suites
// holding unfinished latest runs (filtered server-side, so no foreign app is
// traversed) and REST reads only those suites. Suite status cannot stand in:
// GitHub reports a suite completed while a synthetic run in it is queued.
func (c *controller) unfinishedRetirementChecks(ctx context.Context, head string, manySuites bool) ([]check, error) {
	var all []check
	err := errRetirementCheckOverflow
	if !manySuites {
		all, err = c.retirementCheckInventory(ctx, head, fmt.Sprintf("commits/%s/check-runs?filter=latest", head))
		if err == nil {
			// Suites may have grown past the margin since the history count, leaving an
			// older suite out of that listing, so the listing is no longer complete.
			var count int
			if count, err = checksuites.Count(ctx, c.suiteSource(), head); err == nil && count > checksuites.Margin {
				err = errRetirementCheckOverflow
			}
		}
	}
	// The suite scan also completes on a head that is still gaining checks.
	if errors.Is(err, errRetirementCheckOverflow) || errors.Is(err, errRetirementChecksChanged) {
		all, err = c.oversizedRetirementChecks(ctx, head)
	}
	if err != nil {
		return nil, err
	}
	unfinished := []check{}
	for _, check := range all {
		if check.Status != "completed" {
			unfinished = append(unfinished, check)
		}
	}
	return unfinished, nil
}

func (c *controller) oversizedRetirementChecks(ctx context.Context, head string) ([]check, error) {
	suites, err := checksuites.Find(ctx, c.suiteSource(), head, checksuites.Selector{})
	if err != nil {
		return nil, err
	}
	all := []check{}
	seen := make(map[int64]bool)
	for _, suite := range suites {
		checks, err := c.retirementCheckInventory(ctx, head, fmt.Sprintf("check-suites/%d/check-runs?filter=latest", suite))
		if err != nil {
			return nil, fmt.Errorf("retirement check suite %d: %w", suite, err)
		}
		for _, check := range checks {
			if seen[check.ID] || check.App.ID != actionsAppID {
				return nil, fmt.Errorf("duplicate or foreign retirement check on %s in a github-actions suite; operator review required", head)
			}
			seen[check.ID] = true
		}
		// A suite whose runs all finished since GraphQL counted them yields none here.
		all = append(all, checks...)
	}
	return all, nil
}

// retirementCheckInventory reads every check at base, a check-runs listing
// without paging parameters.
func (c *controller) retirementCheckInventory(ctx context.Context, head, base string) ([]check, error) {
	all := []check{}
	total := -1
	seen := make(map[int64]bool)
	for page := 1; page <= 10; page++ {
		var part struct {
			Total  *int    `json:"total_count"`
			Checks []check `json:"check_runs"`
		}
		path := fmt.Sprintf("%s&per_page=100&page=%d", base, page)
		if err := c.api.read(ctx, c.endpoint(path), &part); err != nil {
			return nil, fmt.Errorf("retirement checks for %s page %d: %w", head, page, err)
		}
		if part.Total == nil || *part.Total < 0 || part.Checks == nil || len(part.Checks) > 100 {
			return nil, fmt.Errorf("incomplete retirement check inventory at %s", base)
		}
		if total != -1 && total != *part.Total {
			return nil, fmt.Errorf("retirement checks on %s at %s: %w", head, base, errRetirementChecksChanged)
		}
		total = *part.Total
		if total > 1000 {
			return nil, fmt.Errorf("retirement checks on %s at %s: %w", head, base, errRetirementCheckOverflow)
		}
		for _, check := range part.Checks {
			if check.ID <= 0 || seen[check.ID] || check.HeadSHA != head || check.Name == "" || check.App.ID <= 0 || check.App.Slug == "" {
				return nil, errors.New("incomplete, duplicate or foreign retirement check identity")
			}
			seen[check.ID] = true
			switch check.Status {
			case "completed", "queued", "in_progress", "waiting", "pending", "requested":
			default:
				return nil, errors.New("unknown retirement check status")
			}
		}
		all = append(all, part.Checks...)
		if len(all) == total {
			return all, nil
		}
		if len(part.Checks) < 100 || len(all) > total {
			return nil, errors.New("incomplete retirement check pagination")
		}
	}
	return nil, errors.New("retirement checks exceed complete ten-page budget; operator review required")
}

func (c *controller) retirementPendingChecks(ctx context.Context, head string, manySuites bool) (bool, bool, []reporterRetirementTarget, error) {
	checks, err := c.unfinishedRetirementChecks(ctx, head, manySuites)
	if err != nil {
		// Up to four workers' errors are joined, so name the failing head.
		return false, false, nil, fmt.Errorf("retirement inventory for %s: %w", head, err)
	}
	queue, observation := false, false
	reporters := []reporterRetirementTarget{}
	for _, check := range checks {
		isReporter := strings.HasPrefix(check.Name, "Merge queue validation (run ") || strings.HasPrefix(check.ExternalID, "hikyo-queue-report:")
		if check.Name != queueCheckName && check.Name != "ci-required-next" && !isReporter || check.App.ID != actionsAppID || check.App.Slug != "github-actions" {
			continue
		}
		if isReporter {
			target, err := c.reporterRetirementHint(head, check)
			if err != nil {
				return false, false, nil, err
			}
			reporters = append(reporters, target)
			continue
		}
		b, err := decodeBinding(check.ExternalID)
		if err != nil || b.RepoID != c.repo.ID || b.Head != head {
			return false, false, nil, fmt.Errorf("unfinished synthetic context has ambiguous ownership on %s; operator review required", head)
		}
		if check.Name == queueCheckName {
			queue = true
		} else {
			observation = true
		}
	}
	return queue, observation, reporters, nil
}

func retirementObservationBatches(heads []string) [][]string {
	batches := [][]string{}
	for start := 0; start < len(heads); start += 10 {
		batches = append(batches, heads[start:min(start+10, len(heads))])
	}
	return batches
}

// This validates only a canonical routing hint. The reporter owner independently
// reauthenticates the source workflow/attempt, immutable merge parents, original
// PR-head check and terminal readback before mutating any record.
func (c *controller) reporterRetirementHint(head string, check check) (reporterRetirementTarget, error) {
	parts := strings.Split(check.ExternalID, ":")
	if len(parts) != 8 || parts[0] != "hikyo-queue-report" || parts[1] != "v1" || !shaPattern.MatchString(head) || !shaPattern.MatchString(parts[6]) || !shaPattern.MatchString(parts[7]) {
		return reporterRetirementTarget{}, errors.New("malformed reporter discovery binding; operator review required")
	}
	ids := make([]int64, 4)
	for i := range ids {
		n, err := strconv.ParseInt(parts[i+2], 10, 64)
		if err != nil || n <= 0 || strconv.FormatInt(n, 10) != parts[i+2] {
			return reporterRetirementTarget{}, errors.New("noncanonical reporter discovery identity")
		}
		ids[i] = n
	}
	if ids[0] != c.repo.ID || check.Name != fmt.Sprintf("Merge queue validation (run %d, attempt %d)", ids[2], ids[3]) {
		return reporterRetirementTarget{}, errors.New("foreign reporter discovery repository or context name")
	}
	return reporterRetirementTarget{Head: head, Run: ids[2], Attempt: ids[3]}, nil
}

// suiteSource reads this repository's check suites through GraphQL.
func (c *controller) suiteSource() checksuites.Source {
	owner, name, _ := strings.Cut(c.repoName, "/")
	return checksuites.Source{
		Owner: owner, Name: name, RepoID: c.repo.ID,
		Read:     func(ctx context.Context, query string, out any) error { return c.api.read(ctx, "graphql:"+query, out) },
		Diagnose: graphQLDiagnostic,
	}
}
