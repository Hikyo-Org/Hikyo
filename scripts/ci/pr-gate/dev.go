package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
)

const devCheckName = "ci-dev-required"
const devRulesetName = "dev requires trusted fast feedback"
const devGateWorkflowPath = ".github/workflows/ci-dev-gate.yml"

// Admission target and trusted authority are separate. Vouching, publisher code
// and workflow authority keep using the real default branch, which stays main.
func (c *controller) admissionBranch() string {
	if c.checkName == devCheckName {
		return "dev"
	}
	return c.repo.DefaultBranch
}

func newDevController(head string, dryRun bool) (*queueController, event, error) {
	var e event
	data, err := os.ReadFile(os.Getenv("GITHUB_EVENT_PATH"))
	if err != nil {
		return nil, e, err
	}
	if err := decode(data, &e); err != nil {
		return nil, e, err
	}
	c := &controller{api: controllerAPI(true, false), verify: verifyPolicy, repoName: os.Getenv("GH_REPO"), checkName: devCheckName, expectedHead: head, dryRun: dryRun, output: os.Stdout, diagnostics: os.Stderr}
	return &queueController{controller: c, targeted: true}, e, nil
}

func runDevCommand(number int, head string, dryRun bool) error {
	q, e, err := newDevController(head, dryRun)
	if err != nil {
		return err
	}
	budget, err := parseAdmissionBudget(os.Getenv("PR_GATE_STARTED_AT"), os.Getenv("PR_GATE_DEADLINE"), time.Now())
	if err != nil {
		return err
	}
	return q.withAdmissionBudget(context.Background(), budget, func(ctx context.Context) error {
		return q.executeDev(ctx, os.Getenv("GITHUB_EVENT_NAME"), e, number)
	})
}

// routeDevCallback finds the PR a feedback callback reconciles. It runs before the
// reserve check, so a head without a dev PR ends there instead of deferring.
func routeDevCallback(head string, dryRun bool) (int, error) {
	q, e, err := newDevController(head, dryRun)
	if err != nil {
		return 0, err
	}
	budget, err := parseAdmissionBudget(os.Getenv("PR_GATE_STARTED_AT"), os.Getenv("PR_GATE_DEADLINE"), time.Now())
	if err != nil {
		return 0, err
	}
	q.queueDeadline = budget.Deadline
	ctx, stop := context.WithDeadline(context.Background(), budget.Deadline.Add(-admissionReserve))
	defer stop()
	return q.devCallbackPR(ctx, os.Getenv("GITHUB_EVENT_NAME"), e)
}

// devCallbackPR picks the lowest-numbered open dev PR on the held head, or 0, as
// discover-dev-prs.sh does. The callback itself lists no PR for a fork. It is a
// routing hint: executeDev proves the PR, the head and the repository again.
func (q *queueController) devCallbackPR(ctx context.Context, name string, e event) (int, error) {
	if name != "workflow_run" {
		return 0, errors.New("only a feedback callback may leave its dev PR to routing")
	}
	q.repo = e.Repository
	pulls, err := q.openPRs(ctx)
	if err != nil {
		return 0, q.blockEarlierSuccess(ctx, e, err)
	}
	number := 0
	for _, p := range pulls {
		if p.Head.SHA == q.expectedHead && p.admission().Ref == "dev" && (number == 0 || p.Number < number) {
			number = p.Number
		}
	}
	return number, nil
}

// blockEarlierSuccess serves a job that fails before its pass starts. Like a pass that
// fails, it leaves no earlier success standing, and like every pass it first defers to the
// group reserve. A head without a dev record gets none: it may belong to a main PR.
func (q *queueController) blockEarlierSuccess(ctx context.Context, e event, cause error) error {
	q.repo = e.Repository
	reserve, stop := q.reserveContext(ctx)
	defer stop()
	if err := enforceReserve(reserve, q.api, true, false, false, false, ""); err != nil {
		return errors.Join(cause, err)
	}
	own, err := q.listOwnedChecks(reserve, q.expectedHead)
	if err != nil || len(own) == 0 {
		return errors.Join(cause, err)
	}
	return q.initializedFailure(reserve, e.Repository.ID, e.Repository.FullName, cause)
}

// devRevokeWindow bounds the whole first pass: one POST per head, at most 256 heads.
const devRevokeWindow = 2 * time.Minute

type devWork struct {
	PR   int    `json:"pr"`
	Head string `json:"head"`
}

// runDevRevoke is the first pass of a fan-out event (a push to main or dev, a
// dispatch for every PR). It publishes a blocking pending record on every routed
// head before the throttled per-head publishers start, so no stale success waits
// behind max-parallel. It never defers on the rate limit: revocation is the
// cheap, safety-critical half. Cost: repository read, open PR list, dev tip, and
// one create per head (3 + heads for a hundred or fewer open PRs).
func runDevRevoke(workJSON string, dryRun bool) error {
	var work []devWork
	if err := decode([]byte(workJSON), &work); err != nil {
		return err
	}
	q, e, err := newDevController("", dryRun)
	if err != nil {
		return err
	}
	ctx, stop := context.WithTimeout(context.Background(), devRevokeWindow)
	defer stop()
	return q.revokeDev(ctx, os.Getenv("GITHUB_EVENT_NAME"), e, work)
}

func (q *queueController) revokeDev(ctx context.Context, name string, e event, work []devWork) error {
	if q.checkName != devCheckName || len(work) > 256 {
		return errors.New("dev revocation requires its distinct context and at most 256 heads")
	}
	for _, w := range work {
		if w.PR <= 0 || !shaPattern.MatchString(w.Head) {
			return errors.New("dev revocation work has an invalid PR or head")
		}
	}
	if err := q.initRepository(ctx); err != nil {
		return err
	}
	if err := q.devRepoIdentity(e); err != nil {
		return err
	}
	switch name {
	case "push":
		if e.Ref != "refs/heads/main" && e.Ref != "refs/heads/dev" {
			return errors.New("dev revocation requires a protected branch push")
		}
	case "workflow_dispatch":
		if os.Getenv("GITHUB_REF") != "refs/heads/main" {
			return errors.New("dev revocation must execute from trusted main")
		}
	default:
		return errors.New("only a fan-out event revokes before reconciling")
	}
	if len(work) == 0 {
		return nil
	}
	pulls, err := q.openPRs(ctx)
	if err != nil {
		return err
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/dev"), &ref); err != nil {
		return err
	}
	if ref.Ref != "refs/heads/dev" || ref.Object.Type != "commit" || !shaPattern.MatchString(ref.Object.SHA) {
		return errors.New("invalid live dev ref")
	}
	live := make(map[int]pull, len(pulls))
	for _, p := range pulls {
		live[p.Number] = p
	}
	var failures []error
	for _, w := range work {
		p, ok := live[w.PR]
		// A head that moved or left dev has its own publisher run or retirement.
		if !ok || p.Head.SHA != w.Head || p.StackInvalid || p.admission().Ref != "dev" {
			continue
		}
		p.setLiveBase(ref.Object.SHA)
		q.expectedHead = w.Head
		b := newBinding(q.repo.ID, p, nil)
		if err := q.publish(ctx, p, b, nil, revoked("The dev publisher, dev's .github/ or main changed; this head is blocked until its exact-head reconciliation finishes.")); err != nil {
			failures = append(failures, fmt.Errorf("PR #%d: %w", w.PR, err))
		}
	}
	return errors.Join(failures...)
}

// devRepoIdentity is the authority check every dev publisher run starts with.
func (q *queueController) devRepoIdentity(e event) error {
	if q.repo.DefaultBranch != "main" || e.Repository.ID != q.repo.ID || !strings.EqualFold(e.Repository.FullName, q.repoName) || e.Repository.DefaultBranch != q.repo.DefaultBranch {
		return errors.New("dev publisher requires the authenticated main default branch")
	}
	return nil
}

func (q *queueController) executeDev(ctx context.Context, name string, e event, number int) error {
	if q.checkName != devCheckName || number <= 0 || !shaPattern.MatchString(q.expectedHead) {
		return errors.New("dev admission requires its distinct context, PR and held head")
	}
	if err := q.initRepository(ctx); err != nil {
		if ctx.Err() != nil { // Setup and routing used up the work clock; only the reserve is left.
			return q.blockEarlierSuccess(ctx, e, err)
		}
		return q.initializedFailure(ctx, e.Repository.ID, e.Repository.FullName, err)
	}
	if err := q.devRepoIdentity(e); err != nil {
		return err
	}
	switch name {
	case "pull_request_target":
		previous := e.Action == "synchronize" && e.Before == q.expectedHead && e.Before != e.Pull.Head.SHA
		if e.Number != number || e.Pull.Number != number || e.Pull.StackInvalid || e.Pull.admission().Ref != "dev" || e.Pull.Head.SHA != q.expectedHead && !previous {
			return errors.New("dev PR event differs from the held routing identity")
		}
	case "workflow_run":
		if e.Run.Event != "pull_request" || !isFeedbackPath(e.Run.Path) || e.Run.Repository.ID != q.repo.ID || e.Run.HeadSHA != q.expectedHead {
			return errors.New("dev callback is not exact-head PR feedback")
		}
	case "push":
		if e.Ref != "refs/heads/main" && e.Ref != "refs/heads/dev" {
			return errors.New("dev policy repair requires a protected branch push")
		}
	case "workflow_dispatch", "schedule":
		if os.Getenv("GITHUB_REF") != "refs/heads/main" {
			return errors.New("dev policy repair must execute from trusted main")
		}
	default:
		return errors.New("unsupported dev admission event")
	}
	return q.reassess(ctx, func(ctx context.Context) error {
		p, err := q.readPR(ctx, number)
		if err != nil {
			return err
		}
		if p.State != "open" || p.Head.SHA != q.expectedHead || p.admission().Ref != "dev" {
			return errors.Join(&staleHeadWork{expected: q.expectedHead}, q.reconciliation.retireHead(ctx, false))
		}
		return q.admitProof(ctx, number, nil, &p)
	})
}

func (q *queueController) devRoles(ctx context.Context, head string) (headRoles, error) {
	pulls, err := q.openPRs(ctx)
	if err != nil {
		return headRoles{}, err
	}
	roles := headRoles{AllPulls: make(map[int]pull, len(pulls))}
	for _, p := range pulls {
		roles.AllPulls[p.Number] = p
		if p.Head.SHA == head {
			// Include every base: one commit cannot borrow dev admission from
			// a different simultaneously open PR or a later retarget.
			roles.Pulls = append(roles.Pulls, p)
		}
	}
	return roles, nil
}

type devPolicyOwner struct {
	ID          int64            `json:"id"`
	Name        string           `json:"name"`
	Target      string           `json:"target"`
	Enforcement string           `json:"enforcement"`
	UpdatedAt   string           `json:"updated_at"`
	Bypass      []jsontext.Value `json:"bypass_actors"`
	Conditions  struct {
		Ref struct {
			Include []string `json:"include"`
			Exclude []string `json:"exclude"`
		} `json:"ref_name"`
	} `json:"conditions"`
	Rules []rule `json:"rules"`
}

func validateDevRules(rules []rule) error {
	if rules == nil {
		return errors.New("missing dev protection rules")
	}
	seen := make(map[string]int)
	for _, r := range rules {
		seen[r.Type]++
		switch r.Type {
		case "merge_queue":
			return errors.New("dev fast admission cannot be coupled to a merge queue")
		case "required_status_checks":
			var p struct {
				Strict *bool `json:"strict_required_status_checks_policy"`
				Create *bool `json:"do_not_enforce_on_create"`
				Checks []struct {
					Context     string `json:"context"`
					Integration int64  `json:"integration_id"`
				} `json:"required_status_checks"`
			}
			if err := decode(r.Parameters, &p); err != nil {
				return err
			}
			if p.Strict == nil || *p.Strict || p.Create == nil || *p.Create || len(p.Checks) != 1 || p.Checks[0].Context != devCheckName || p.Checks[0].Integration != actionsAppID {
				return errors.New("dev requires its distinct non-queue fast admission check")
			}
		case "pull_request":
			var p struct {
				Threads *bool    `json:"required_review_thread_resolution"`
				Stale   *bool    `json:"dismiss_stale_reviews_on_push"`
				Methods []string `json:"allowed_merge_methods"`
			}
			if err := decode(r.Parameters, &p); err != nil {
				return err
			}
			if p.Threads == nil || !*p.Threads || p.Stale == nil || !*p.Stale {
				return errors.New("dev protection lost review safeguards")
			}
			// Squash and rebase rewrite signed-off commits, which promotion's DCO
			// range check would refuse with no way to repair protected history.
			if len(p.Methods) != 1 || p.Methods[0] != "merge" {
				return errors.New("dev must preserve signed-off commits through merge commits")
			}
		}
	}
	for _, kind := range []string{"required_status_checks", "required_signatures", "pull_request", "deletion", "non_fast_forward"} {
		if seen[kind] != 1 {
			return fmt.Errorf("ambiguous or missing dev %s protection", kind)
		}
	}
	return nil
}

func (q *queueController) devPolicy(ctx context.Context) (liveQueuePolicy, error) {
	if q.repo.DefaultBranch != "main" {
		return liveQueuePolicy{}, errors.New("dev authority must remain on main")
	}
	// Main's tip and the publisher bytes at it do not depend on the ruleset
	// reads, so they are fetched meanwhile. Their result is judged after the
	// ruleset checks, in the order the serial code reached them.
	authorityCtx, stop := context.WithCancel(ctx)
	authority := make(chan struct{})
	var mainSHA string
	var trusted []byte
	var authorityErr error
	go func() {
		defer close(authority)
		var mainRef struct {
			Ref    string `json:"ref"`
			Object struct {
				Type string `json:"type"`
				SHA  string `json:"sha"`
			} `json:"object"`
		}
		if authorityErr = q.api.read(authorityCtx, q.endpoint("git/ref/heads/main"), &mainRef); authorityErr != nil {
			return
		}
		if mainRef.Ref != "refs/heads/main" || mainRef.Object.Type != "commit" || !shaPattern.MatchString(mainRef.Object.SHA) {
			authorityErr = errors.New("invalid trusted main identity for dev policy")
			return
		}
		mainSHA = mainRef.Object.SHA
		// A privileged base-branch publisher must not be editable through the fast
		// lane. CI policy changes land on main first, then flow back into dev.
		trusted, authorityErr = q.contents(authorityCtx, devGateWorkflowPath, mainSHA)
	}()
	defer func() {
		stop()
		<-authority
	}()
	seen := make(map[int64]bool)
	var id int64
	for page := 1; ; page++ {
		var list []devPolicyOwner
		if err := q.api.read(ctx, q.endpoint(fmt.Sprintf("rulesets?per_page=100&page=%d", page)), &list); err != nil {
			return liveQueuePolicy{}, err
		}
		if list == nil || len(list) > 100 || page > 20 {
			return liveQueuePolicy{}, errors.New("incomplete dev ruleset discovery")
		}
		for _, item := range list {
			if item.ID <= 0 || seen[item.ID] || item.Name == "" {
				return liveQueuePolicy{}, errors.New("invalid dev ruleset discovery identity")
			}
			seen[item.ID] = true
			if item.Name == devRulesetName {
				if id != 0 {
					return liveQueuePolicy{}, errors.New("ambiguous owning dev ruleset")
				}
				id = item.ID
			}
		}
		if len(list) < 100 {
			break
		}
	}
	if id == 0 {
		return liveQueuePolicy{}, errors.New("dev protection has not been activated")
	}
	var owner devPolicyOwner
	var effective []rule
	if err := parallelReads(ctx,
		func(ctx context.Context) error {
			return q.api.read(ctx, q.endpoint(fmt.Sprintf("rulesets/%d", id)), &owner)
		},
		func(ctx context.Context) error { return q.api.read(ctx, q.endpoint("rules/branches/dev"), &effective) },
	); err != nil {
		return liveQueuePolicy{}, err
	}
	if owner.ID != id || owner.Name != devRulesetName || owner.Target != "branch" || owner.Enforcement != "active" || len(owner.Bypass) != 0 || len(owner.Conditions.Ref.Include) != 1 || owner.Conditions.Ref.Include[0] != "refs/heads/dev" || len(owner.Conditions.Ref.Exclude) != 0 {
		return liveQueuePolicy{}, errors.New("invalid owning dev protection")
	}
	if err := validateDevRules(owner.Rules); err != nil {
		return liveQueuePolicy{}, err
	}
	if err := validateDevRules(effective); err != nil {
		return liveQueuePolicy{}, err
	}
	<-authority
	if authorityErr != nil {
		return liveQueuePolicy{}, authorityErr
	}
	body, err := json.Marshal(struct {
		Owner     devPolicyOwner
		Effective []rule
		Authority string
		Publisher []int // v1 encoded the [32]byte hash as numbers; v2 would use base64
	}{owner, effective, mainSHA, hashNumbers(sha256.Sum256(trusted))}, stableJSON)
	if err != nil {
		return liveQueuePolicy{}, err
	}
	return liveQueuePolicy{Enabled: true, Digest: sha256.Sum256(body)}, nil
}

// Source proof requires these bytes to match approved main (source-proof's
// policyPaths plus its dev producer). A change landing on dev first would stall
// every later dev proof until a promotion that itself starts from dev proof.
var devPolicyPaths = map[string]bool{
	".github/workflows/ci-dev.yml": true, ".github/workflows/ci.yml": true,
	".github/workflows/floor-bench.yml": true,
	"scripts/ci/ci-job-registry.json":   true, "scripts/ci/check-required-jobs.sh": true,
	"scripts/ci/classify-changed-paths.sh": true, "scripts/ci/plan-merge-group.sh": true,
	"scripts/ci/analysis-shards-go/main.go": true, "scripts/ci/test-race-packages.sh": true,
	"scripts/ci/test-core-packages.sh": true, "scripts/release/prepare-image-root.sh": true,
}

// GitHub lists at most 3000 files for a pull request.
const pullFilePages = 30

type pullFile struct {
	Name     string `json:"filename"`
	Previous string `json:"previous_filename"`
	Status   string `json:"status"`
}

func (q *queueController) pullFiles(ctx context.Context, p pull) ([]pullFile, bool, error) {
	var files []pullFile
	for page := 1; page <= pullFilePages; page++ {
		var list []pullFile
		if err := q.api.read(ctx, q.endpoint(fmt.Sprintf("pulls/%d/files?per_page=100&page=%d", p.Number, page)), &list); err != nil {
			return nil, false, err
		}
		files = append(files, list...)
		if len(list) < 100 {
			return files, true, nil
		}
	}
	return files, false, nil
}

// A stacked layer's own file list starts at the layer below, so it would hide a
// lower layer's CI edits that dev..head carries. Judge the range dev would merge:
// compare lists at most 300 files, and a longer or unusable list is incomplete.
const compareFileLimit = 300

func (q *queueController) admissionFiles(ctx context.Context, p pull) ([]pullFile, bool, error) {
	if !p.stackedOnDev() {
		return q.pullFiles(ctx, p)
	}
	tip := p.admission().SHA
	if !shaPattern.MatchString(tip) || !shaPattern.MatchString(p.Head.SHA) {
		return nil, false, errors.New("invalid dev tip or head for a stacked PR file list")
	}
	var compare struct {
		Status string     `json:"status"`
		Files  []pullFile `json:"files"`
	}
	if err := q.api.read(ctx, q.endpoint("compare/"+tip+"..."+p.Head.SHA), &compare); err != nil {
		return nil, false, err
	}
	switch compare.Status {
	case "ahead", "diverged", "identical":
	default:
		return nil, false, fmt.Errorf("unexpected compare status %q for a stacked PR", compare.Status)
	}
	// GitHub's schema makes files optional; an absent list is not an empty one.
	if compare.Files == nil {
		return nil, false, errors.New("compare for a stacked PR omitted its file list")
	}
	if len(compare.Files) >= compareFileLimit {
		return nil, false, nil
	}
	return compare.Files, true, nil
}

// A PR may carry a policy path only when it already matches main, as a backmerge
// does. The PR's file list starts at the merge base, so feature branches can lag a
// CI change on main.
func (q *queueController) devPolicyRefusal(ctx context.Context, p pull, fixturesSkipped bool) (string, error) {
	files, complete, err := q.admissionFiles(ctx, p)
	if err != nil {
		return "", err
	}
	if !complete {
		return "This PR changes too many files for GitHub to list, so CI definition changes cannot be ruled out.", nil
	}
	var mainRef struct {
		Object struct {
			SHA string `json:"sha"`
		} `json:"object"`
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/main"), &mainRef); err != nil {
		return "", err
	}
	if !shaPattern.MatchString(mainRef.Object.SHA) {
		return "", errors.New("invalid trusted main identity for dev policy paths")
	}
	refusal := func(path string) string {
		return "CI and publisher definitions land through main first, then a backmerge: " + path
	}
	reads := q.newPassReads()
	var pairs [][2]string
	for _, file := range files {
		// A removed file has no head copy: it is refused below without a read.
		if devPolicyPaths[file.Name] && file.Status != "removed" {
			pairs = append(pairs, [2]string{file.Name, mainRef.Object.SHA}, [2]string{file.Name, p.Head.SHA})
		}
	}
	reads.load(ctx, pairs...)
	for _, file := range files {
		if devPolicyPaths[file.Previous] {
			return refusal(file.Previous), nil
		}
		if !devPolicyPaths[file.Name] {
			continue
		}
		if file.Status == "removed" {
			return refusal(file.Name), nil
		}
		trusted, err := reads.contents(ctx, file.Name, mainRef.Object.SHA)
		if err != nil {
			return "", err
		}
		candidate, err := reads.contents(ctx, file.Name, p.Head.SHA)
		if err != nil {
			return "", err
		}
		if !bytes.Equal(trusted, candidate) {
			return refusal(file.Name), nil
		}
	}
	if fixturesSkipped {
		return q.supplyChainRefusal(ctx, p, files, reads)
	}
	return "", nil
}

// isVouchSyncBranch reports a vouch-sync per-author branch, automation/vouch/<login>
// with the lowercase login vouch-sync writes: its VOUCHED.td change reads from
// main, so dev cannot carry it. Nested or other names under the prefix are not
// vouch-sync's and route like any feature branch.
func isVouchSyncBranch(ref string) bool {
	login, ok := strings.CutPrefix(ref, "automation/vouch/")
	return ok && login != "" && strings.Trim(login, "abcdefghijklmnopqrstuvwxyz0123456789-") == ""
}

// Routing, not a trust boundary: anything let through still runs the full queue.
// Main takes promotions, hotfixes, Dependabot security updates (which ignore
// target-branch) and the CI definitions dev admission refuses. Refusing those here
// too would leave them no route at all.
func (q *queueController) mainRouteRefusal(ctx context.Context, p pull) (string, error) {
	if q.checkName != queueCheckName || p.User.Login == "dependabot[bot]" {
		return "", nil
	}
	if p.Head.Repo.ID == q.repo.ID && (strings.HasPrefix(p.Head.Ref, "release/") || strings.HasPrefix(p.Head.Ref, "hotfix/") || isVouchSyncBranch(p.Head.Ref)) {
		return "", nil
	}
	var dev struct {
		Ref string `json:"ref"`
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/dev"), &dev); err != nil {
		var failure *githubReadError
		if errors.As(err, &failure) && failure.status == 404 {
			return "", nil
		}
		return "", err
	}
	files, complete, err := q.pullFiles(ctx, p)
	if err != nil || !complete {
		return "", err
	}
	for _, file := range files {
		for _, path := range []string{file.Name, file.Previous} {
			if devPolicyPaths[path] || path == devGateWorkflowPath {
				return "", nil
			}
		}
	}
	return fmt.Sprintf("Feature PRs target dev. Retarget this one with: gh pr edit %d --base dev. This check stays red on this commit afterwards, which does not block dev; merge dev into the branch if its admission then fails. Main takes only same-repository release/ and hotfix/ branches, the automation/vouch/ branches and the CI definitions dev admission refuses.", p.Number), nil
}

// A verdict, not a failed read: another attempt would find the same bytes.
var errDevPublisherDiffers = errors.New("dev publisher differs from main")

// headContainsMain reports whether head has main's current head as an ancestor, read
// from the trusted base repository. A failed or malformed read is an error, not a verdict.
func (q *queueController) headContainsMain(ctx context.Context, main, head string) (bool, error) {
	if main == head {
		return true, nil
	}
	err := q.proveCurrentBase(ctx, main, head)
	var stale *staleQueueGroup
	if errors.As(err, &stale) {
		return false, nil
	}
	return err == nil, err
}

func (q *queueController) devPublisherContract(ctx context.Context, p pull) error {
	if q.checkName != devCheckName {
		return nil
	}
	var mainRef struct {
		Ref    string `json:"ref"`
		Object struct {
			Type string `json:"type"`
			SHA  string `json:"sha"`
		} `json:"object"`
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/main"), &mainRef); err != nil {
		return err
	}
	if mainRef.Ref != "refs/heads/main" || mainRef.Object.Type != "commit" || !shaPattern.MatchString(mainRef.Object.SHA) {
		return errors.New("invalid trusted publisher authority")
	}
	// The three copies are one batched read of one phase. Judge them in the
	// order the serial code did: main's, then the base's, then the head's.
	base := p.admission().SHA
	revisions := []string{mainRef.Object.SHA, base, p.Head.SHA}
	var copies [3][]byte
	var failures [3]error
	reads := q.newPassReads()
	reads.load(ctx, [2]string{devGateWorkflowPath, revisions[0]}, [2]string{devGateWorkflowPath, revisions[1]}, [2]string{devGateWorkflowPath, revisions[2]})
	for i, revision := range revisions {
		copies[i], failures[i] = reads.contents(ctx, devGateWorkflowPath, revision)
	}
	if failures[0] != nil {
		return failures[0]
	}
	trusted := copies[0]
	for i, revision := range []string{base, p.Head.SHA} {
		if failures[i+1] != nil {
			return failures[i+1]
		}
		candidate := copies[i+1]
		if !bytes.Equal(trusted, candidate) {
			// A main-side publisher repair must be able to flow back into dev
			// while dev still holds the older copy. Only a base copy may differ,
			// and only for a head that is main's exact head or contains it (a
			// backmerge, whose merge commit carries conflict fixes) with a copy
			// equal to main's, so the PR never brings its own publisher: the
			// head copy is compared unconditionally below. Main is the
			// authenticated ref read above, never PR-supplied data. A head that
			// holds only an older main is refused; the dev-revoke and
			// re-evaluation path (revokeDev, queue_publication.go) re-judges every
			// open head when main moves. The same-repository conditions stay: a
			// fork cannot be a backmerge, and its objects are not main's history.
			if revision == base && p.Head.Repo.ID == q.repo.ID && strings.EqualFold(p.Head.Repo.FullName, q.repoName) {
				if failures[2] != nil {
					return failures[2]
				}
				if bytes.Equal(trusted, copies[2]) {
					// The one added read, spent only where the base copy differs.
					contains, err := q.headContainsMain(ctx, mainRef.Object.SHA, p.Head.SHA)
					if err != nil {
						return err
					}
					if contains {
						continue
					}
				}
			}
			return errDevPublisherDiffers
		}
	}
	return nil
}

func hashNumbers(sum [sha256.Size]byte) []int {
	numbers := make([]int, len(sum))
	for i, b := range sum {
		numbers[i] = int(b)
	}
	return numbers
}
