package main

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net/url"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/Hikyo-Org/hikyo/scripts/ci/checksuites"
)

const queueCheckName = "ci-queue-required"
const queueWorkflowPath = ".github/workflows/ci-merge-group.yml"
const queueRulesetID = 20539346
const feedbackWorkflowPath = ".github/workflows/ci-feedback.yml"

// ci-feedback-retarget runs ci-feedback for a base retarget. Its suites are
// never the oldest on a head, so a metadata edit cannot hide a gate record.
const retargetWorkflowPath = ".github/workflows/ci-feedback-retarget.yml"
const retargetJobName = "retarget"

// GitHub can skip a job before expanding its matrix/name expression, and may
// normalize its parentheses. Match only observed canonical spellings of this
// ignored job, never an arbitrary successful/skipped run. ci-feedback no longer
// runs on edited, but heads that ran an older copy (dev until its backmerge)
// still carry these skipped runs.
const feedbackNameExpression = "${{ github.event.action == 'edited' && github.event.changes.base.ref.from == '' && 'metadata (ignored)' || 'feedback' }} (${{ matrix.lane }})"

// The Actions API also returns this parenthesized serialization before matrix expansion.
const normalizedFeedbackNameExpression = normalizedSkippedFeedbackName
const skippedFeedbackName = "github.event.action == 'edited' && github.event.changes.base.ref.from == '' && 'metadata (ignored)' || 'feedback'"
const normalizedSkippedFeedbackName = "${{ (((github.event.action == 'edited') && (github.event.changes.base.ref.from == '') && 'metadata (ignored)') || 'feedback') }} (${{ matrix.lane }})"

func newBinding(repoID int64, p pull, r *run) binding {
	return (snapshot{PR: p, Run: r}).binding(repoID)
}

func (q *queueController) contents(ctx context.Context, path, revision string) ([]byte, error) {
	data, err := q.blobs(ctx, [][2]string{{path, revision}})
	if err != nil {
		return nil, err
	}
	return data[0], nil
}

// blobChunk bounds one blob query; a pass reads at most 24 files.
const blobChunk = 50

// blobs reads (path, revision) pairs at fixed commits through GraphQL, 50 to a query, so a
// pass spends one core-free request where REST spent one per file (#1598). Each file must be
// a regular blob whose git object ID hashes the returned text, which proves the bytes are the
// committed ones, untruncated; a binary or truncated blob costs one REST read of that file.
// GitHub rejects the whole query when a path is missing.
func (q *queueController) blobs(ctx context.Context, pairs [][2]string) ([][]byte, error) {
	out := make([][]byte, 0, len(pairs))
	for start := 0; start < len(pairs); start += blobChunk {
		chunk := pairs[start:min(start+blobChunk, len(pairs))]
		query, err := blobQuery(q.repoName, chunk)
		if err != nil {
			return nil, err
		}
		var response struct {
			Errors []jsontext.Value `json:"errors"`
			Data   struct {
				Repo map[string]*struct {
					File *graphQLFile `json:"file"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := q.api.read(ctx, query, &response); err != nil {
			return nil, err
		}
		if len(response.Errors) != 0 {
			return nil, graphQLDiagnostic(response.Errors)
		}
		for i := range chunk {
			entry := response.Data.Repo[fmt.Sprintf("f%d", i)]
			if entry == nil || !entry.File.regular() {
				return nil, errors.New("invalid immutable queue workflow contents")
			}
			object := entry.File.Object
			var data []byte
			if object.Text != nil {
				data = []byte(*object.Text)
			}
			if object.Text == nil || gitBlobOID(data) != object.OID {
				// GitHub sends no text for a binary blob and truncates text past 512,000 bytes.
				// REST returns those bytes (up to 1 MB); they must still hash to this blob ID.
				rest, err := q.restContents(ctx, chunk[i][0], chunk[i][1])
				if err != nil {
					return nil, err
				}
				data = rest
			}
			if len(data) == 0 || gitBlobOID(data) != object.OID {
				return nil, errors.New("invalid immutable queue workflow bytes")
			}
			out = append(out, data)
		}
	}
	return out, nil
}

type graphQLFile struct {
	Mode   int `json:"mode"`
	Object *struct {
		Type string  `json:"__typename"`
		OID  string  `json:"oid"`
		Text *string `json:"text"`
	} `json:"object"`
}

// regular accepts 0o100644 and 0o100755: a symlink, submodule or tree is not a trusted file.
func (f *graphQLFile) regular() bool {
	return f != nil && (f.Mode == 0o100644 || f.Mode == 0o100755) && f.Object != nil && f.Object.Type == "Blob"
}

// restContents is the REST read of one file, kept for the blobs GraphQL returns no exact text for.
func (q *queueController) restContents(ctx context.Context, path, revision string) ([]byte, error) {
	var file struct {
		Type     string `json:"type"`
		Path     string `json:"path"`
		Encoding string `json:"encoding"`
		Content  string `json:"content"`
	}
	if err := q.api.read(ctx, q.endpoint("contents/"+path+"?ref="+revision), &file); err != nil {
		return nil, err
	}
	if file.Type != "file" || file.Path != path || file.Encoding != "base64" {
		return nil, errors.New("invalid immutable queue workflow contents")
	}
	data, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(file.Content, "\n", ""))
	if err != nil {
		return nil, errors.New("invalid immutable queue workflow bytes")
	}
	return data, nil
}

// blobQuery names each pair fN, in order.
func blobQuery(repoName string, pairs [][2]string) (string, error) {
	var fields strings.Builder
	for i, p := range pairs {
		if !shaPattern.MatchString(p[1]) || p[0] == "" {
			return "", errors.New("invalid immutable queue workflow revision")
		}
		fmt.Fprintf(&fields, `f%d:object(oid:%q){...on Commit{file(path:%q){mode object{__typename ...on Blob{oid text}}}}} `, i, p[1], p[0])
	}
	return repositoryQuery(repoName, fields.String()), nil
}

// gitBlobOID is git's object ID for a blob with these bytes.
func gitBlobOID(data []byte) string {
	return fmt.Sprintf("%x", sha1.Sum(append([]byte(fmt.Sprintf("blob %d\x00", len(data))), data...)))
}

type queueController struct {
	*controller
	dco queueDCOVerifier
	// passKey names a pass-memo entry; nil means (path, revision). Tests set it to prove the revision matters.
	passKey  func(path, revision string) [2]string
	targeted bool
	// The failed pass ended on the GitHub rate limit, so no attempt count may turn it into a terminal refusal.
	rateLimited bool
	// The pass wrote a success its confirmation listing could not show: the record was put
	// back to blocking, which is not a verdict on the PR, so a final attempt must stay pending.
	unconfirmed bool
	// IDs of the records this process created with a POST, at any point of the pass. A created
	// record can sit above a revocation written between its listing and its creation; a record
	// found and patched in place keeps its ID, so a later revocation stays above it.
	created    map[int64]bool
	repairOnly bool
	admissions map[int]*admissionTrace
	// Validated feedback workflow definitions, read once per process: a file's ID,
	// path and name are not PR state. Run lists are never cached.
	workflows [len(feedbackSources)]atomic.Pointer[workflow]
}
type rule struct {
	Type       string         `json:"type"`
	Parameters jsontext.Value `json:"parameters"`
}
type queueParameters struct {
	Build    int    `json:"max_entries_to_build"`
	Minimum  int    `json:"min_entries_to_merge"`
	Maximum  int    `json:"max_entries_to_merge"`
	Wait     int    `json:"min_entries_to_merge_wait_minutes"`
	Timeout  int    `json:"check_response_timeout_minutes"`
	Strategy string `json:"grouping_strategy"`
	Method   string `json:"merge_method"`
}
type statusParameters struct {
	Strict *bool `json:"strict_required_status_checks_policy"`
	Checks []struct {
		Context string `json:"context"`
	} `json:"required_status_checks"`
}
type liveQueuePolicy struct {
	Enabled bool
	Digest  [sha256.Size]byte
}

func (q *queueController) policy(ctx context.Context) (liveQueuePolicy, error) {
	if q.checkName == devCheckName {
		return q.devPolicy(ctx)
	}
	var owner struct {
		ID          int              `json:"id"`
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
	var effective []rule
	if err := parallelReads(ctx,
		func(ctx context.Context) error {
			return q.api.read(ctx, q.endpoint(fmt.Sprintf("rulesets/%d", queueRulesetID)), &owner)
		},
		func(ctx context.Context) error {
			return q.api.read(ctx, q.endpoint("rules/branches/"+url.PathEscape(q.repo.DefaultBranch)), &effective)
		},
	); err != nil {
		return liveQueuePolicy{}, err
	}
	// GitHub redacts bypass_actors without ruleset write access. Unknown is not
	// empty: the operator proves zero bypass during activation/readback. A
	// bypass actor already bypasses both the legacy check and mandatory queue;
	// this runtime contract protects actors subject to the effective rules.
	if _, err := fmt.Fprintf(q.output, "Queue policy capability: bypass actors observable=%t; owning/effective rule metadata read.\n", owner.Bypass != nil); err != nil {
		return liveQueuePolicy{}, err
	}
	if owner.ID != queueRulesetID || owner.Target != "branch" || owner.Enforcement != "active" || len(owner.Bypass) != 0 || len(owner.Conditions.Ref.Include) != 1 || owner.Conditions.Ref.Include[0] != "refs/heads/"+q.repo.DefaultBranch || len(owner.Conditions.Ref.Exclude) != 0 {
		return liveQueuePolicy{}, errors.New("invalid owning merge-queue protection")
	}
	if effective == nil {
		return liveQueuePolicy{}, errors.New("missing effective branch protection")
	}
	enabled := false
	for _, r := range owner.Rules {
		if r.Type == "merge_queue" {
			enabled = true
		}
	}
	if enabled {
		for _, rules := range [][]rule{owner.Rules, effective} {
			seen := make(map[string]int)
			for _, r := range rules {
				seen[r.Type]++
				switch r.Type {
				case "merge_queue":
					var p queueParameters
					if err := decode(r.Parameters, &p); err != nil {
						return liveQueuePolicy{}, err
					}
					if p.Build != 1 || p.Minimum != 1 || p.Maximum != 1 || p.Wait != 0 || p.Timeout < 60 || p.Timeout > 360 || p.Strategy != "ALLGREEN" || p.Method != "MERGE" {
						return liveQueuePolicy{}, errors.New("unsafe merge-queue parameters")
					}
				case "required_status_checks":
					var p statusParameters
					if err := decode(r.Parameters, &p); err != nil {
						return liveQueuePolicy{}, err
					}
					if p.Strict == nil || *p.Strict || len(p.Checks) != 1 || p.Checks[0].Context != queueCheckName {
						return liveQueuePolicy{}, errors.New("queue admission is not protected by its distinct required context")
					}
				case "pull_request":
					var p struct {
						Threads *bool `json:"required_review_thread_resolution"`
						Stale   *bool `json:"dismiss_stale_reviews_on_push"`
					}
					if err := decode(r.Parameters, &p); err != nil {
						return liveQueuePolicy{}, err
					}
					if p.Threads == nil || !*p.Threads || p.Stale == nil || !*p.Stale {
						return liveQueuePolicy{}, errors.New("queue protection lost review safeguards")
					}
				}
			}
			for _, kind := range []string{"merge_queue", "required_status_checks", "required_signatures", "pull_request", "deletion", "non_fast_forward"} {
				if seen[kind] != 1 {
					return liveQueuePolicy{}, fmt.Errorf("ambiguous or missing effective %s protection", kind)
				}
			}
		}
	} else {
		for _, r := range effective {
			if r.Type == "merge_queue" {
				return liveQueuePolicy{}, errors.New("queue policy does not belong to its pinned no-bypass ruleset")
			}
		}
	}
	// Preserve every owning/effective rule parameter in the final publication
	// comparison, including protections not interpreted by this controller.
	encoded, err := json.Marshal(struct {
		Owner     any
		Effective []rule
	}{owner, effective}, stableJSON)
	if err != nil {
		return liveQueuePolicy{}, err
	}
	return liveQueuePolicy{Enabled: enabled, Digest: sha256.Sum256(encoded)}, nil
}

func (q *queueController) execute(ctx context.Context, name string, e event) error {
	if q.checkName != queueCheckName {
		return errors.New("queue publisher can only write the queue context")
	}
	if q.repairOnly && name != "workflow_dispatch" {
		return errors.New("group-only queue repair requires authenticated manual dispatch")
	}
	if q.targeted && (name != "pull_request_target" && name != "workflow_dispatch" && (name != "workflow_run" || e.Run.Event != "pull_request")) {
		return errors.New("targeted admission cannot execute a group or batch repair")
	}
	q.repo = repository{}
	if err := q.initRepository(ctx); err != nil {
		return q.initializedFailure(ctx, e.Repository.ID, e.Repository.FullName, err)
	}
	if e.Repository.ID != q.repo.ID || !strings.EqualFold(e.Repository.FullName, q.repoName) {
		return errors.New("queue event repository identity mismatch")
	}
	return q.reassessHeld(ctx, q.rereadsGroup(name == "workflow_run" && e.Run.Event == "merge_group"), func(ctx context.Context) error { return q.executeProof(ctx, name, e) })
}

// The one test for waiting on GitHub metadata, shared by the queue-gate group
// callback and the group head worker (isGroup). Targeted admission, group-only
// repair, schedule and every other worker role stay bounded and reassess once.
func (q *queueController) rereadsGroup(isGroup bool) bool {
	return isGroup && !q.targeted && !q.repairOnly
}

func (q *queueController) executeProof(ctx context.Context, name string, e event) error {
	if q.repairOnly {
		if name != "workflow_dispatch" {
			return errors.New("group-only queue repair requires authenticated manual dispatch")
		}
		return q.repairGroups(ctx)
	}
	if q.targeted && (name != "pull_request_target" && name != "workflow_dispatch" && (name != "workflow_run" || e.Run.Event != "pull_request")) {
		return errors.New("targeted admission cannot execute a group or batch repair")
	}
	if name == "workflow_run" && e.Run.Event == "merge_group" {
		return q.group(ctx, e.Run)
	}
	var numbers []int
	switch name {
	case "pull_request_target":
		if e.Number <= 0 || e.Pull.Number != e.Number {
			return errors.New("invalid queue PR event")
		}
		numbers = []int{e.Number}
	case "workflow_dispatch":
		n, err := strconv.Atoi(e.Inputs.PR)
		if err != nil || n <= 0 {
			return errors.New("queue dispatch requires PR number")
		}
		numbers = []int{n}
	case "workflow_run":
		if e.Run.Event != "pull_request" || !isFeedbackPath(e.Run.Path) || e.Run.Repository.ID != q.repo.ID || !shaPattern.MatchString(e.Run.HeadSHA) {
			return errors.New("invalid feedback callback")
		}
		// Routing is only a hint. Admission independently finds current exact-head
		// useful feedback and live PR authority, never trusting event associations.
		pulls, err := q.openPRs(ctx)
		if err != nil {
			return err
		}
		for _, p := range pulls {
			if p.Head.SHA == e.Run.HeadSHA {
				numbers = append(numbers, p.Number)
			}
		}
	case "schedule", "push":
		if name == "push" && e.Ref != "refs/heads/"+q.repo.DefaultBranch {
			return nil
		}
		pulls, err := q.openPRs(ctx)
		if err != nil {
			return err
		}
		for _, p := range pulls {
			numbers = append(numbers, p.Number)
		}
	default:
		return errors.New("unsupported queue publisher event")
	}
	var failures []error
	if name == "workflow_run" && len(numbers) == 0 {
		return q.reconciliation.retireHead(ctx, false)
	}
	for _, n := range numbers {
		if err := q.admit(ctx, n); err != nil {
			if !onlyStaleHeadWork(err) {
				failures = append(failures, fmt.Errorf("queue PR #%d: %w", n, err))
			}
		}
	}
	if !q.targeted && (name == "schedule" || name == "push" || name == "workflow_dispatch") {
		if err := q.repairGroups(ctx); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (q *queueController) admit(ctx context.Context, number int) error {
	return q.admitCaptured(ctx, number, nil)
}

func (q *queueController) admitCaptured(ctx context.Context, number int, captured *admissionSnapshot) error {
	return q.reassess(ctx, func(ctx context.Context) error { return q.admitProof(ctx, number, captured, nil) })
}

// admitProof starts from read when the caller already read the PR for its own
// routing. The final phase still re-reads the PR and compares it with that.
func (q *queueController) admitProof(ctx context.Context, number int, captured *admissionSnapshot, read *pull) error {
	dcoVerifier := q.dco
	if dcoVerifier == nil {
		var close func()
		dcoVerifier, close = admissionDCOVerifier(q.repoName)
		defer close()
	}
	var p pull
	var err error
	if read != nil {
		p = *read
	} else if p, err = q.readPR(ctx, number); err != nil {
		return err
	}
	if p.State != "open" {
		return q.reconciliation.retireHead(ctx, false)
	}
	if p.Head.SHA != q.expectedHead {
		return errors.Join(&staleHeadWork{expected: q.expectedHead}, q.reconciliation.retireHead(ctx, false))
	}
	if captured != nil {
		initial, exists := captured.roles.AllPulls[number]
		// A PR's Base.SHA may lag main; readPR above resolves the live branch.
		// Every other captured PR/actor/reference identity must still match.
		if !exists || !sameRolePull(initial, p) {
			return &staleHeadWork{expected: q.expectedHead}
		}
	}
	var trace *admissionTrace
	if q.targeted {
		if q.admissions == nil {
			q.admissions = make(map[int]*admissionTrace)
		}
		trace = &admissionTrace{PR: p}
		q.admissions[number] = trace
	}
	b := newBinding(q.repo.ID, p, nil)
	result := pending("Merge queue is not active; the main ruleset must require it before this PR can merge.")
	var policy liveQueuePolicy
	if captured != nil {
		policy = captured.policy
	} else {
		policy, err = q.policy(ctx)
		if err != nil {
			return err
		}
	}
	// Once the policy is live, the initial authority reads are independent of
	// one another: feedback, role inventory, route and publisher-contract checks
	// all depend only on the PR just read. They run at
	// once and are judged below in the order the serial code reached them; a
	// result the serial code would not have reached is dropped. The final phase
	// repeats the feedback, policy, verifier, DCO and role reads before a success is
	// published. The contract's copies stay bound by SHA and digest; the route is
	// routing, not a trust boundary, and is read once.
	if trace != nil {
		trace.PolicyRead = true
	}
	var initial *initialReads
	if policy.Enabled {
		initial = q.runInitialReads(ctx, p, captured == nil, trace != nil)
	}
	var earlyFeedback *run
	if trace != nil && policy.Enabled {
		trace.Policy = &policy
		earlyFeedback, err = initial.feedback, initial.feedbackErr
		if err != nil {
			return err
		}
		trace.Run, trace.FeedbackRead = earlyFeedback, true
	}
	var initialRoles headRoles
	if policy.Enabled {
		if captured != nil {
			initialRoles = captured.roles
		} else {
			initialRoles, err = initial.roles, initial.rolesErr
			if err != nil {
				return err
			}
			current, exists := initialRoles.AllPulls[number]
			if !exists || !sameRolePull(current, p) {
				return &staleHeadWork{expected: q.expectedHead}
			}
		}
		if initialRoles.Group && len(initialRoles.Pulls) > 0 {
			return q.roleCollision(ctx, initialRoles)
		}
	}
	var selectedRun *run
	if policy.Enabled {
		if p.admission().Ref != q.admissionBranch() {
			// Only main has a queue. Dev PRs have their own admission check, and
			// stacked PRs land on a feature branch. Feedback callbacks reach this
			// main gate for both, and must not leave a queue check on their head.
			if q.checkName == queueCheckName {
				return q.reconciliation.retireHead(ctx, false)
			}
			result = refused("Only the protected default branch can enter this merge queue.")
		} else if initial.routeErr != nil {
			return initial.routeErr
		} else if initial.route != "" {
			result = refused(initial.route)
		} else if errors.Is(initial.contractErr, errDevPublisherDiffers) {
			result = refused("This PR's or dev's copy of the dev publisher differs from main's. Merge dev into this branch. If dev is behind main, the main-to-dev backmerge lands first. Publisher changes land through main.")
		} else {
			if initial.contractErr != nil {
				return initial.contractErr
			}
			decision, err := q.verifyPR(ctx, p)
			if err != nil {
				return err
			}
			switch decision.Code {
			case 75:
				result = pending("Trusted exact-head admission policy is pending.")
			case 1:
				result = refused("Trusted exact-head admission policy refused this PR.")
			case 0:
				vouched, err := q.currentVouch(ctx, p)
				if err != nil {
					return err
				}
				if !vouched {
					result = refused("PR admission is not currently vouched.")
					break
				}
				collision := false
				for _, other := range initialRoles.Pulls {
					if other.Number != p.Number && other.Head.SHA == p.Head.SHA {
						collision = true
						break
					}
				}
				if collision {
					result = refused("This head belongs to multiple open PRs; commit-level admission is ambiguous.")
					break
				}
				r := earlyFeedback
				if trace == nil {
					r, err = q.feedback(ctx, p)
				}
				if err != nil {
					return err
				}
				selectedRun = r
				if r == nil {
					result = pending("No useful exact-head fast feedback exists yet.")
					break
				}
				b = newBinding(q.repo.ID, p, r)
				if err := q.reconciliation.changedBinding(ctx, p, b); err != nil {
					return err
				}
				if r.InconsistentJob != "" {
					if r.Status == "completed" {
						result = refused(fmt.Sprintf("Exact-head fast feedback job record stayed inconsistent for over %s: %s. Rerun that feedback run.", inconsistentJobLimitText, r.InconsistentJob))
					} else {
						result = pending(fmt.Sprintf("GitHub job metadata is inconsistent: %s. Admission stays pending; a reassessment more than %s after the job's time refuses it.", r.InconsistentJob, inconsistentJobLimitText))
						if q.checkName == devCheckName {
							result.Summary += fmt.Sprintf(" To reassess now: gh workflow run ci-dev-gate.yml -f pr_number=%d", p.Number)
						}
					}
					break
				}
				if r.Status != "completed" || r.Conclusion == "action_required" {
					result = pending("Exact-head fast feedback is still running or awaiting GitHub approval.")
					break
				}
				if r.Conclusion != "success" {
					result = refused("Exact-head fast feedback failed; queue admission remains blocked.")
					break
				}
				// Dev's CI-definition check reads only the PR's file list and main,
				// so it runs beside the DCO check. DCO is judged first.
				var code int
				var refusal string
				var refusalErr error
				if q.checkName == devCheckName {
					settle(ctx,
						func(ctx context.Context) { code, err = canonicalDCOResult(ctx, p, dcoVerifier) },
						func(ctx context.Context) { refusal, refusalErr = q.devPolicyRefusal(ctx, p, r.FixturesSkipped) },
					)
				} else {
					code, err = canonicalDCOResult(ctx, p, dcoVerifier)
				}
				if err != nil {
					return err
				}
				if code != 0 {
					result = refused("Canonical DCO sign-off is missing from this PR range.")
					break
				}
				result = outcome{Status: "completed", Conclusion: "success", Title: "Ready for protected merge queue", Summary: "Admission only. The mandatory queue must validate its current-base candidate against the trusted change plan before merging."}
				if q.checkName == devCheckName {
					if refusalErr != nil {
						return refusalErr
					}
					if refusal != "" {
						result = refused(refusal)
						break
					}
					result = outcome{Status: "completed", Conclusion: "success", Title: "Ready for dev integration", Summary: "Exact-head fast feedback, canonical DCO and current trusted admission policy passed. Dev integration is asynchronous; main promotion still requires full current-base queue validation."}
				}
			default:
				return errors.New("invalid queue policy verifier outcome")
			}
		}
	}
	// This scan also establishes a blocking barrier if a foreign green appears
	// before a later PR read fails. Its recovery side effect is required even
	// though the final publication independently repeats the ownership scan.
	_, err = q.ownedChecks(ctx, p)
	if err != nil {
		return err
	}
	// The final PR and policy reads are independent observations of one phase.
	// They run together and are judged in the serial order: a failed or closed
	// PR returns before the policy result is looked at.
	var final pull
	var finalPolicy liveQueuePolicy
	var policyErr error
	settle(ctx,
		func(ctx context.Context) { final, err = q.readPR(ctx, number) },
		func(ctx context.Context) { finalPolicy, policyErr = q.policy(ctx) },
	)
	if err != nil {
		return err
	}
	if final.State != "open" {
		return q.reconciliation.retireHead(ctx, false)
	}
	if policyErr != nil {
		return policyErr
	}
	if final.Head.SHA != p.Head.SHA || !final.sameBase(p) || finalPolicy != policy {
		return q.queueMovement(ctx, number)
	}
	if result.Conclusion == "success" {
		// The final authority checks are independent reads of one phase, so they
		// run together (the setup-inclusive budget has no room for ten serial
		// subprocesses). Each is a fresh read, none feeds another, and the
		// verdicts below are taken in the order the serial code reached them: a
		// failed or moved earlier check still returns before a later result is
		// looked at.
		var (
			decision  policyDecision
			verifyErr error
			vouched   bool
			vouchErr  error
			code      int
			dcoErr    error
			r         *run
			feedErr   error
		)
		settle(ctx,
			func(ctx context.Context) { decision, verifyErr = q.verifyPR(ctx, p) },
			func(ctx context.Context) {
				vouched, vouchErr = q.currentVouch(ctx, p)
			},
			func(ctx context.Context) { code, dcoErr = canonicalDCOResult(ctx, final, dcoVerifier) },
			func(ctx context.Context) { r, feedErr = q.feedback(ctx, final) },
		)
		if verifyErr != nil {
			return verifyErr
		}
		if decision.Code != 0 {
			return q.queueMovement(ctx, number)
		}
		if vouchErr != nil {
			return vouchErr
		}
		if !vouched {
			return q.queueMovement(ctx, number)
		}
		if dcoErr != nil {
			return dcoErr
		}
		if code != 0 {
			result = refused("Canonical DCO sign-off was refused during final admission verification.")
		}
		if feedErr != nil {
			return feedErr
		}
		if r == nil || selectedRun == nil || r.ID != selectedRun.ID || r.Attempt != selectedRun.Attempt || r.Status != "completed" || r.Conclusion != "success" {
			return q.queueMovement(ctx, number)
		}
		// The role inventory is read last, after the checks above, so it is the
		// newest observation before publication.
		if result.Conclusion == "success" {
			roles, err := q.roles(ctx, p.Head.SHA)
			if err != nil {
				return err
			}
			if roles.Group && len(roles.Pulls) > 0 {
				return q.roleCollision(ctx, roles)
			}
			present := false
			for _, current := range roles.Pulls {
				if current.Number == p.Number {
					if !sameRolePull(current, final) {
						return &staleHeadWork{expected: q.expectedHead}
					}
					present = true
				}
			}
			if !present {
				return &staleHeadWork{expected: q.expectedHead}
			}
			if len(roles.Pulls) != 1 {
				result = refused("This head now belongs to multiple open PRs; final role admission is ambiguous.")
			}
		}
	}
	if trace != nil && selectedRun != nil {
		created, parseErr := time.Parse(time.RFC3339, selectedRun.CreatedAt)
		if parseErr == nil && !created.After(time.Now()) {
			fmt.Fprintf(q.output, "Admission timing: PR #%d head=%s feedback_run=%d attempt=%d source_event_elapsed_seconds=%.0f (diagnostic age at this reconciliation, includes any authority wait; not a push timestamp or first-eligibility proof).\n", number, p.Head.SHA, selectedRun.ID, selectedRun.Attempt, time.Since(created).Seconds())
		} else {
			fmt.Fprintln(q.output, "Admission timing: authenticated useful source creation time unavailable; no event-to-eligibility claim.")
		}
	}
	return q.reconciliation.completeAdmission(ctx, p, b, result)
}
func (q *queueController) queueMovement(ctx context.Context, number int) error {
	if err := q.blockMovement(ctx, number, "queue admission final comparison"); err != nil {
		return err
	}
	// A dev push does not reassess open PRs, so the job fails to say what will.
	if q.checkName == devCheckName {
		return errors.New("admission state moved; the pending barrier stays until the head is reassessed: a rerun while attempts remain, a new push to this PR, a feedback result, a push to main, the schedule or a manual dispatch")
	}
	return nil
}
func (q *queueController) sharedHead(ctx context.Context, p pull) (bool, error) {
	all, err := q.openPRs(ctx)
	if err != nil {
		return false, err
	}
	for _, other := range all {
		if other.Number != p.Number && other.Head.SHA == p.Head.SHA {
			return true, nil
		}
	}
	return false, nil
}

// feedbackSource is one workflow whose runs carry fast feedback for a head.
// ci-feedback-retarget calls ci-feedback for a base retarget, so its lanes are
// named "retarget / feedback (go)" and a skipped metadata edit leaves one
// skipped "retarget" job.
type feedbackSource struct {
	file, path, name, prefix string
	skipped                  []string
}

var feedbackSources = [...]feedbackSource{
	{file: "ci-feedback.yml", path: feedbackWorkflowPath, name: "ci-feedback", skipped: []string{skippedFeedbackName, feedbackNameExpression, normalizedFeedbackNameExpression}},
	{file: "ci-feedback-retarget.yml", path: retargetWorkflowPath, name: "ci-feedback", prefix: retargetJobName + " / ", skipped: []string{retargetJobName}},
}

// isFeedbackPath reports whether a workflow_run callback came from a feedback source.
func isFeedbackPath(path string) bool {
	return slices.ContainsFunc(feedbackSources[:], func(s feedbackSource) bool { return s.path == path })
}

type sourcedRun struct {
	run
	source *feedbackSource
}

// feedbackRuns lists one source's exact-head runs and validates their identity.
// shortcut: it reads every page before any run is judged, so a head with 1000
// runs of one source fails closed; page the evaluation if a head ever nears that.
func (q *queueController) feedbackRuns(ctx context.Context, p pull, i int) ([]sourcedRun, error) {
	s := &feedbackSources[i]
	type runList struct {
		Runs  []run `json:"workflow_runs"`
		Total int   `json:"total_count"`
	}
	var first runList
	runsPath := func(page int) string {
		return q.endpoint(fmt.Sprintf("actions/workflows/%s/runs?event=pull_request&head_sha=%s&per_page=100&page=%d", s.file, p.Head.SHA, page))
	}
	// The definition and first run page are independent reads of the same
	// feedback phase. Join and validate both before trusting any run or job.
	readRuns := func(ctx context.Context) error { return q.api.read(ctx, runsPath(1), &first) }
	w := q.workflows[i].Load()
	var err error
	if w != nil {
		err = readRuns(ctx)
	} else {
		w = new(workflow)
		err = parallelReads(ctx, func(ctx context.Context) error {
			return q.api.read(ctx, q.endpoint("actions/workflows/"+s.file), w)
		}, readRuns)
	}
	if err != nil {
		return nil, err
	}
	if w.ID <= 0 || w.Path != s.path || w.Name != s.name {
		return nil, errors.New("invalid feedback workflow identity")
	}
	q.workflows[i].Store(w)
	var runs []sourcedRun
	for page := 1; page <= 10; page++ {
		list := first
		if page > 1 {
			list = runList{}
			if err := q.api.read(ctx, runsPath(page), &list); err != nil {
				return nil, err
			}
		}
		if list.Runs == nil || list.Total < 0 || list.Total > 1000 {
			return nil, errors.New("invalid feedback run list")
		}
		for _, r := range list.Runs {
			if r.ID <= 0 || r.Attempt <= 0 || r.WorkflowID != w.ID || r.Path != s.path || r.Event != "pull_request" || r.Repository.ID != q.repo.ID || !strings.EqualFold(r.Repository.FullName, q.repoName) || r.HeadSHA != p.Head.SHA || r.HeadRepository.ID != p.Head.Repo.ID || !strings.EqualFold(r.HeadRepository.FullName, p.Head.Repo.FullName) {
				return nil, errors.New("invalid exact-head feedback identity")
			}
			runs = append(runs, sourcedRun{r, s})
		}
		if len(list.Runs) < 100 {
			return runs, nil
		}
	}
	return nil, errors.New("feedback pagination limit reached")
}

func (q *queueController) feedback(ctx context.Context, p pull) (*run, error) {
	// Both sources are read at once so the second workflow adds no round trip.
	var lists [len(feedbackSources)][]sourcedRun
	read := func(i int) func(context.Context) error {
		return func(ctx context.Context) (err error) {
			lists[i], err = q.feedbackRuns(ctx, p, i)
			return err
		}
	}
	if err := parallelReads(ctx, read(0), read(1)); err != nil {
		return nil, err
	}
	runs := append(lists[0], lists[1]...)
	// Run IDs grow with creation, so the newest useful run of either source wins.
	sort.Slice(runs, func(i, j int) bool { return runs[i].ID > runs[j].ID })
	for _, sr := range runs {
		r, s := sr.run, sr.source
		if len(r.Pulls) == 0 {
			if err := q.sourceBoundForkFeedback(ctx, r, p); err != nil {
				return nil, err
			}
		} else if len(r.Pulls) != 1 || r.Pulls[0].Number != p.Number || r.Pulls[0].Head.SHA != p.Head.SHA || r.Pulls[0].Base.Ref != p.Base.Ref || r.Pulls[0].Head.Repo.ID != p.Head.Repo.ID || r.Pulls[0].Base.Repo.ID != p.Base.Repo.ID {
			return nil, errors.New("feedback has contradictory or ambiguous PR association")
		}
		switch r.Status {
		case "queued", "in_progress", "completed", "waiting", "pending", "requested":
		default:
			return nil, errors.New("invalid feedback run status")
		}
		if r.Status == "completed" && (r.Conclusion == "action_required" || r.Conclusion == "failure" || r.Conclusion == "cancelled" || r.Conclusion == "timed_out" || r.Conclusion == "startup_failure") {
			return &r, nil
		}
		jobs, err := q.jobs(ctx, r)
		if err != nil {
			return nil, err
		}
		// GitHub can complete a skipped workflow before creating its matrix
		// placeholder job. Until that job proves this was an ignored metadata
		// event, keep admission pending and do not reuse an older success.
		if r.Status == "completed" && r.Conclusion == "skipped" && len(jobs) == 0 {
			_, err := fmt.Fprintf(q.output, "PR #%d head=%s feedback_run=%d attempt=%d: waiting for GitHub skipped jobs to materialize; admission remains pending.\n", p.Number, r.HeadSHA, r.ID, r.Attempt)
			// A failed diagnostic write is an operational error. The caller
			// still verifies an authenticated blocking barrier before return.
			return nil, err
		}
		jobs, supply := splitSupplyChainJobs(jobs, s.prefix)
		usefulLanes := map[string]bool{s.prefix + "feedback (go)": true, s.prefix + "feedback (frontend)": true}
		// Only ci-feedback's own edited runs had metadata lanes; the retarget
		// caller skips metadata edits before calling it.
		ignoredLanes := map[string]bool{}
		if s.prefix == "" {
			ignoredLanes = map[string]bool{"metadata (ignored) (go)": true, "metadata (ignored) (frontend)": true}
		}
		if q.checkName == devCheckName {
			usefulLanes[s.prefix+"feedback (tooling)"] = true
			if s.prefix == "" {
				ignoredLanes["metadata (ignored) (tooling)"] = true
			}
		}
		// Only records this gate judges can hold the run: the lanes, and the
		// supply-chain jobs on dev or on a metadata-only run.
		var judged []job
		useful := false
		for _, j := range jobs {
			useful = useful || usefulLanes[j.Name]
			if usefulLanes[j.Name] || ignoredLanes[j.Name] || slices.Contains(s.skipped, j.Name) {
				judged = append(judged, j)
			}
		}
		if q.checkName == devCheckName || !useful {
			judged = append(judged, supply...)
		}
		// A consistent failure of a completed run refuses now; the readers below do that.
		failed := r.Status == "completed" && slices.ContainsFunc(judged, func(j job) bool {
			// A metadata-only run skips its ignored lanes and both supply-chain jobs.
			expectedSkip := j.Conclusion == "skipped" && (ignoredLanes[j.Name] || slices.Contains(s.skipped, j.Name) || j.Name == s.prefix+supplyChainFixturesName || !useful && j.Name == s.prefix+supplyChainSelectName)
			return j.Status == "completed" && j.Conclusion != "success" && !expectedSkip
		})
		if detail, expired := inconsistentJob(r.ID, judged, time.Now()); detail != "" && !failed {
			// Every reader of this run sees it as unfinished, or failed once expired.
			r.InconsistentJob, r.Status, r.Conclusion = detail, "in_progress", ""
			if expired {
				r.Status, r.Conclusion = "completed", "failure"
			}
			return &r, nil
		}
		if len(jobs) == 1 && slices.Contains(s.skipped, jobs[0].Name) && jobs[0].Status == "completed" && jobs[0].Conclusion == "skipped" {
			if err := ignoredSupplyChain(supply); err != nil {
				return nil, err
			}
			continue
		}
		admitted, ignored := 0, 0
		lanes := make(map[string]int)
		for _, j := range jobs {
			lanes[j.Name]++
			if ignoredLanes[j.Name] {
				if j.Status != "completed" || j.Conclusion != "skipped" {
					return nil, errors.New("invalid ignored metadata feedback")
				}
				ignored++
			}
			if usefulLanes[j.Name] {
				admitted++
				if j.HeadSHA != r.HeadSHA {
					return nil, errors.New("feedback job source mismatch")
				}
				if r.Status == "completed" && (j.Status != "completed" || j.Conclusion != "success") {
					r.Conclusion = "failure"
				}
			}
		}
		completeLanes := func(expected map[string]bool) bool {
			for lane := range expected {
				if lanes[lane] != 1 {
					return false
				}
			}
			return true
		}
		if len(ignoredLanes) > 0 && ignored == len(ignoredLanes) && admitted == 0 && completeLanes(ignoredLanes) {
			if err := ignoredSupplyChain(supply); err != nil {
				return nil, err
			}
			continue
		}
		if r.Status == "completed" && allJobsSkipped(jobs, supply) {
			// Every job of the run was skipped. That proves nothing about the
			// head, and it is not an ignored metadata edit (those were
			// recognized above), so do not fall through to an older success or
			// to the missing-lane error: admission is pending.
			_, err := fmt.Fprintf(q.output, "PR #%d head=%s feedback_run=%d attempt=%d: every job was skipped; admission remains pending.\n", p.Number, r.HeadSHA, r.ID, r.Attempt)
			return nil, err
		}
		if r.Status == "completed" && (admitted != len(usefulLanes) || !completeLanes(usefulLanes)) {
			return nil, errors.New("missing or duplicated useful feedback lane")
		}
		if r.Status == "completed" && q.checkName == devCheckName {
			failed, skipped, err := judgeSupplyChain(supply, r.HeadSHA, s.prefix)
			if err != nil {
				return nil, err
			}
			r.FixturesSkipped = skipped
			if failed {
				r.Conclusion = "failure"
			}
		}
		return &r, nil
	}
	return nil, nil
}

// A contradictory job record older than this, counted from the job's own completion
// (or start) time, is refused by the next pass that reads it. Until then, or until a
// sweep or event reaches the PR (gate-dev sweeps only 5 PRs a run, hours apart), the
// record stays pending. One hour is well past the 20-minute longest feedback job.
const (
	inconsistentJobLimit     = time.Hour
	inconsistentJobLimitText = "1 hour"
	// A completion or start time further ahead than this dates nothing.
	inconsistentJobSkew = 5 * time.Minute
)

// inconsistentJob describes the first contradictory record, preferring one past
// the limit. A record with no readable time cannot be bounded, so it is expired.
func inconsistentJob(runID int64, jobs []job, now time.Time) (detail string, expired bool) {
	for _, j := range jobs {
		if !j.inconsistent() {
			continue
		}
		stamp := j.CompletedAt
		if stamp == "" {
			stamp = j.StartedAt
		}
		since, err := time.Parse(time.RFC3339, stamp)
		old := err != nil || since.After(now.Add(inconsistentJobSkew)) || now.Sub(since) > inconsistentJobLimit
		if detail == "" || old && !expired {
			detail = fmt.Sprintf("run %d job %d (%s) is reported %q with conclusion %q", runID, j.ID, j.Name, j.Status, j.Conclusion)
			expired = old
		}
	}
	return detail, expired
}

// allJobsSkipped reports whether every job of a completed run, lanes and
// supply-chain jobs alike, was skipped. A run in which something ran is judged
// by its lanes instead. The caller has already set aside the recognized
// ignored-metadata shapes, so the remaining all-skipped run is not evidence.
func allJobsSkipped(lanes, supply []job) bool {
	all := append(slices.Clone(lanes), supply...)
	return len(lanes) > 0 && !slices.ContainsFunc(all, func(j job) bool { return j.Status != "completed" || j.Conclusion != "skipped" })
}

func (q *queueController) sourceBoundForkFeedback(ctx context.Context, r run, p pull) error {
	// GitHub omits associations for some fork runs. Reuse exact source-head
	// feedback, not a claim about which historical PR triggered it. Current PR
	// uniqueness/refs, independent authority/vouch/DCO and the full queue-group
	// proof remain mandatory. Never fall back from contradictory associations.
	if p.Mergeable == nil && p.MergeCommitSHA == "" {
		// GraphQL names no merge commit while GitHub recomputes mergeability. REST may still name
		// it, and the refs and parents below prove it.
		var rest pull
		if err := q.api.read(ctx, q.endpoint(fmt.Sprintf("pulls/%d", p.Number)), &rest); err != nil {
			return err
		}
		if rest.Number != p.Number || rest.Head.SHA != p.Head.SHA {
			return errors.New("fork feedback source moved while its merge commit was read")
		}
		p.Mergeable, p.MergeCommitSHA = rest.Mergeable, rest.MergeCommitSHA
	}
	if p.Head.Repo.ID == q.repo.ID || r.HeadBranch == "" || r.HeadBranch != p.Head.Ref || (p.MergeCommitSHA != "" && !shaPattern.MatchString(p.MergeCommitSHA)) {
		return errors.New("fork feedback lacks a usable current source binding")
	}
	// Exact refs and immutable parents bind this source even while GitHub
	// recomputes its mergeability field. Missing source proof is an error.
	if p.MergeCommitSHA == "" || p.Mergeable != nil && !*p.Mergeable {
		return errors.New("fork feedback lacks a usable current source binding")
	}
	shared, err := q.sharedHead(ctx, p)
	if err != nil {
		return err
	}
	if shared {
		return errors.New("fork feedback source belongs to multiple open PRs")
	}
	for _, kind := range []string{"head", "merge"} {
		expected := p.Head.SHA
		if kind == "merge" {
			expected = p.MergeCommitSHA
		}
		var ref struct {
			Ref    string `json:"ref"`
			Object struct {
				Type string `json:"type"`
				SHA  string `json:"sha"`
			} `json:"object"`
		}
		path := fmt.Sprintf("pull/%d/%s", p.Number, kind)
		if err := q.api.read(ctx, q.endpoint("git/ref/"+path), &ref); err != nil {
			return err
		}
		if ref.Ref != "refs/"+path || ref.Object.Type != "commit" || ref.Object.SHA != expected {
			return errors.New("fork feedback current PR ref mismatch")
		}
	}
	var commit struct {
		SHA     string `json:"sha"`
		Parents []struct {
			SHA string `json:"sha"`
		} `json:"parents"`
	}
	if err := q.api.read(ctx, q.endpoint("git/commits/"+p.MergeCommitSHA), &commit); err != nil {
		return err
	}
	if commit.SHA != p.MergeCommitSHA || len(commit.Parents) != 2 || commit.Parents[0].SHA != p.Base.SHA || commit.Parents[1].SHA != p.Head.SHA {
		return errors.New("fork feedback current integration identity mismatch")
	}
	return nil
}

// Queue metadata is API data only. Entries are not artifacts and cannot
// provide executable instructions to the privileged controller.
type queueEntry struct {
	ID       string `json:"id"`
	Position int    `json:"position"`
	State    string `json:"state"`
	Head     struct {
		OID string `json:"oid"`
	} `json:"headCommit"`
	Base struct {
		OID string `json:"oid"`
	} `json:"baseCommit"`
	PR struct {
		Number int    `json:"number"`
		Head   string `json:"headRefOid"`
		Base   string `json:"baseRefName"`
	} `json:"pullRequest"`
}
type queueSnapshot struct {
	ID      string
	Entries []queueEntry
	Base    string
	Digest  [sha256.Size]byte
}

type queueData struct {
	ID      string `json:"id"`
	Entries struct {
		Nodes []queueEntry `json:"nodes"`
		Page  struct {
			More *bool   `json:"hasNextPage"`
			End  *string `json:"endCursor"`
		} `json:"pageInfo"`
	} `json:"entries"`
}

func graphQLDiagnostic(raw []jsontext.Value) error {
	var first struct {
		Message    string `json:"message"`
		Type       string `json:"type"`
		Path       []any  `json:"path"`
		Extensions struct {
			Code string `json:"code"`
		} `json:"extensions"`
	}
	if len(raw) == 0 || decode(raw[0], &first) != nil || strings.TrimSpace(first.Message) == "" {
		return errors.New("GitHub GraphQL errors: missing or malformed server error detail")
	}
	// Render only known diagnostic fields, never the response or arbitrary
	// extensions. Quote controls, bound output, and redact known auth values.
	field := func(value string, limit int) string {
		for _, key := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
			if token := os.Getenv(key); token != "" {
				value = strings.ReplaceAll(value, token, "[REDACTED]")
			}
		}
		runes := []rune(value)
		if len(runes) > limit {
			return string(runes[:limit]) + "...[truncated]"
		}
		return value
	}
	path := "<absent>"
	validPath := true
	for _, component := range first.Path {
		switch component.(type) {
		case string, float64:
		default:
			validPath = false
		}
	}
	if validPath && first.Path != nil {
		encoded, _ := json.Marshal(first.Path, stableJSON)
		path = string(encoded)
	} else if !validPath {
		path = "<invalid>"
	}
	return fmt.Errorf("GitHub GraphQL errors (%d): message=%q type=%q code=%q path=%q", len(raw), field(first.Message, 256), field(first.Type, 64), field(first.Extensions.Code, 64), field(path, 256))
}

func (q *queueController) readQueueSnapshot(ctx context.Context) (*queueData, error) {
	parts := strings.Split(q.repoName, "/")
	live := &queueData{}
	seenCursors := make(map[string]bool)
	seenEntries := make(map[string]bool)
	seenPRs := make(map[int]bool)
	seenPositions := make(map[int]bool)
	after := ""
	// Bound work without treating a truncated queue as an authoritative prefix.
	// Every group proof and repair uses the same complete snapshot reader.
	for page := 1; page <= 20; page++ {
		args := "first:100"
		if after != "" {
			args += fmt.Sprintf(",after:%q", after)
		}
		query := fmt.Sprintf(`query{repository(owner:%q,name:%q){mergeQueue(branch:%q){id entries(%s){nodes{id position state headCommit{oid} baseCommit{oid} pullRequest{number headRefOid baseRefName}} pageInfo{hasNextPage endCursor}}}}}`, parts[0], parts[1], q.repo.DefaultBranch, args)
		var response struct {
			Errors []jsontext.Value `json:"errors"`
			Data   struct {
				Repo struct {
					Queue *queueData `json:"mergeQueue"`
				} `json:"repository"`
			} `json:"data"`
		}
		if err := q.api.read(ctx, "graphql:"+query, &response); err != nil {
			return nil, fmt.Errorf("reading merge queue page %d: %w", page, err)
		}
		if len(response.Errors) != 0 {
			return nil, fmt.Errorf("reading merge queue page %d: %w", page, graphQLDiagnostic(response.Errors))
		}
		part := response.Data.Repo.Queue
		if part == nil || part.ID == "" || part.Entries.Nodes == nil || part.Entries.Page.More == nil || len(part.Entries.Nodes) > 100 {
			return nil, errors.New("missing or incomplete authenticated queue membership")
		}
		if page == 1 {
			live.ID = part.ID
		} else if live.ID != part.ID {
			return nil, &queueSnapshotChanged{reason: "merge queue identity changed between pages"}
		}
		pageEntries, pagePRs, pagePositions := make(map[string]bool), make(map[int]bool), make(map[int]bool)
		for _, entry := range part.Entries.Nodes {
			if entry.ID == "" || entry.PR.Number <= 0 || entry.Position <= 0 || pageEntries[entry.ID] || pagePRs[entry.PR.Number] || pagePositions[entry.Position] {
				return nil, errors.New("duplicate or invalid paginated queue entry")
			}
			pageEntries[entry.ID], pagePRs[entry.PR.Number], pagePositions[entry.Position] = true, true, true
		}
		// A malformed page stays fatal even if an earlier entry also repeated
		// across pages. Only movement between otherwise valid pages is retried.
		for _, entry := range part.Entries.Nodes {
			if seenEntries[entry.ID] || seenPRs[entry.PR.Number] || seenPositions[entry.Position] {
				return nil, &queueSnapshotChanged{reason: fmt.Sprintf("queue entry repeated across pages: page=%d position=%d PR=%d", page, entry.Position, entry.PR.Number)}
			}
			seenEntries[entry.ID], seenPRs[entry.PR.Number], seenPositions[entry.Position] = true, true, true
		}
		live.Entries.Nodes = append(live.Entries.Nodes, part.Entries.Nodes...)
		if !*part.Entries.Page.More {
			if live.Entries.Nodes == nil {
				live.Entries.Nodes = []queueEntry{}
			}
			for position := 1; position <= len(live.Entries.Nodes); position++ {
				if !seenPositions[position] {
					return nil, incompleteQueuePositions(live, page, position)
				}
			}
			return live, nil
		}
		if len(part.Entries.Nodes) == 0 || part.Entries.Page.End == nil || *part.Entries.Page.End == "" || len(*part.Entries.Page.End) > 1024 || seenCursors[*part.Entries.Page.End] {
			return nil, errors.New("missing or repeated merge queue cursor")
		}
		after = *part.Entries.Page.End
		seenCursors[after] = true
	}
	return nil, errors.New("merge queue pagination limit reached")
}
func (q *queueController) queue(ctx context.Context, head string) (queueSnapshot, error) {
	live, err := q.liveQueue(ctx)
	if err != nil {
		return queueSnapshot{}, err
	}
	return q.snapshotQueue(live, head)
}

func (q *queueController) snapshotQueue(live *queueData, head string) (queueSnapshot, error) {
	sort.Slice(live.Entries.Nodes, func(i, j int) bool { return live.Entries.Nodes[i].Position < live.Entries.Nodes[j].Position })
	snap := queueSnapshot{ID: live.ID}
	seen := make(map[string]bool)
	seenPR := make(map[int]bool)
	found := false
	matching := 0
	for _, entry := range live.Entries.Nodes {
		if entry.Head.OID == head {
			matching++
		}
	}
	if matching > 1 {
		return queueSnapshot{}, errors.New("ambiguous authenticated group-head membership")
	}
	for i, entry := range live.Entries.Nodes {
		if entry.State != "QUEUED" && entry.State != "AWAITING_CHECKS" && entry.State != "MERGEABLE" && entry.State != "UNMERGEABLE" && entry.State != "LOCKED" {
			return queueSnapshot{}, errors.New("invalid authenticated queue entry state")
		}
		// An absent group may have a queued successor with no group commit yet.
		// Still validate all membership identities before reporting absence. A
		// successor cannot supply the missing commits of an active group prefix.
		waiting := matching == 0 && entry.State == "QUEUED" && entry.Head.OID == "" && (entry.Base.OID == "" || shaPattern.MatchString(entry.Base.OID))
		if entry.ID == "" || seen[entry.ID] || seenPR[entry.PR.Number] || entry.Position != i+1 || entry.PR.Number <= 0 || entry.PR.Base != q.repo.DefaultBranch || !shaPattern.MatchString(entry.PR.Head) || !waiting && (!shaPattern.MatchString(entry.Head.OID) || !shaPattern.MatchString(entry.Base.OID)) {
			return queueSnapshot{}, fmt.Errorf("invalid ordered merge queue entry: position=%d expected=%d PR=%d state=%q id_present=%t duplicate_id=%t duplicate_pr=%t base_ref_matches=%t pr_head_valid=%t group_head_valid=%t base_commit_valid=%t", entry.Position, i+1, entry.PR.Number, entry.State, entry.ID != "", seen[entry.ID], seenPR[entry.PR.Number], entry.PR.Base == q.repo.DefaultBranch, shaPattern.MatchString(entry.PR.Head), shaPattern.MatchString(entry.Head.OID), shaPattern.MatchString(entry.Base.OID))
		}
		seen[entry.ID] = true
		seenPR[entry.PR.Number] = true
		snap.Entries = append(snap.Entries, entry)
		if i == 0 {
			snap.Base = entry.Base.OID
		}
		if entry.Head.OID == head {
			found = true
			break
		}
	}
	if !found {
		return queueSnapshot{}, &staleQueueGroup{reason: "tested group is absent from the live queue"}
	}
	encoded, err := json.Marshal(struct {
		ID      string
		Entries []queueEntry
	}{snap.ID, snap.Entries}, stableJSON)
	if err != nil {
		return snap, err
	}
	snap.Digest = sha256.Sum256(encoded)
	return snap, nil
}

func (q *queueController) group(ctx context.Context, hint run) error {
	if q.repo.ID == 0 {
		if err := q.initRepository(ctx); err != nil {
			return err
		}
	}
	if hint.ID <= 0 || hint.Attempt <= 0 || hint.Event != "merge_group" || hint.Path != queueWorkflowPath || hint.Repository.ID != q.repo.ID || !shaPattern.MatchString(hint.HeadSHA) || !strings.HasPrefix(hint.HeadBranch, "gh-readonly-queue/"+q.repo.DefaultBranch+"/") {
		return errors.New("invalid merge group callback")
	}
	if hint.HeadSHA != q.expectedHead {
		return &staleHeadWork{expected: q.expectedHead}
	}
	return q.reassess(ctx, func(ctx context.Context) error { return q.groupProof(ctx, hint) })
}

func (q *queueController) groupProof(ctx context.Context, hint run) (err error) {
	defer func() {
		var stale *staleQueueGroup
		if errors.As(err, &stale) {
			_, writeErr := fmt.Fprintln(q.output, "Merge group pending:", stale.reason)
			err = errors.Join(writeErr, q.reconciliation.retireHead(ctx, true))
			return
		}
		err = q.reconciliation.retireMovedGroup(ctx, err)
	}()

	// A valid callback establishes held-head identity. Final proof adds queue
	// membership; any incomplete or uncertain exit verifies a blocking verdict.
	p := pull{Number: 1, State: "open", Head: reference{SHA: hint.HeadSHA, Repo: q.repo}, Base: reference{SHA: hint.HeadSHA, Ref: hint.HeadBranch, Repo: q.repo}}
	policy, err := q.policy(ctx)
	if err != nil {
		return err
	}
	if !policy.Enabled {
		return nil
	}
	roles, err := q.roles(ctx, hint.HeadSHA)
	if err != nil {
		return err
	}
	if roles.Group && len(roles.Pulls) > 0 {
		return q.roleCollision(ctx, roles)
	}
	if !roles.Group && len(roles.Pulls) == 0 {
		return q.reconciliation.retireHead(ctx, false)
	}
	current, err := q.latestGroup(ctx, hint.HeadSHA)
	if err != nil {
		return err
	}
	if current == nil {
		return errors.New("no authenticated merge-group source exists")
	}
	r := *current
	var w workflow
	if err := q.api.read(ctx, q.endpoint("actions/workflows/ci-merge-group.yml"), &w); err != nil {
		return err
	}
	if w.ID != r.WorkflowID || w.Path != queueWorkflowPath || w.Name != "trusted-merge-ci" {
		return errors.New("merge group workflow identity mismatch")
	}
	if r.Status != "completed" {
		return nil
	}
	snap, err := q.queue(ctx, r.HeadSHA)
	if err != nil {
		return err
	}
	if err := q.reconciliation.observeGroup(&finishedGroupProof{run: r, policy: policy, snapshot: snap}); err != nil {
		return err
	}
	p.Number = snap.Entries[len(snap.Entries)-1].PR.Number
	members, authorized, err := q.groupMembers(ctx, snap)
	_, authorityPending := err.(*groupAuthorityPending)
	if err != nil && !authorityPending {
		return err
	}
	p.Base.SHA = members[0].Base.SHA
	// Contents at a fixed SHA cannot change, so the final proof reuses the initial reads.
	reads := q.newPassReads()
	b := newBinding(q.repo.ID, p, &r)
	b.BaseRef = sha256.Sum256(append(snap.Digest[:], []byte(r.HeadBranch)...))
	if err := q.reconciliation.changedBinding(ctx, p, b); err != nil {
		return err
	}
	if err := q.proveCurrentBase(ctx, p.Base.SHA, r.HeadSHA); err != nil {
		return err
	}
	if err := q.compatibleDefinition(ctx, reads, snap.Base, p.Base.SHA); err != nil {
		return err
	}
	var ref struct {
		Ref    string `json:"ref"`
		Object struct {
			SHA  string `json:"sha"`
			Type string `json:"type"`
		} `json:"object"`
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/"+url.PathEscape(r.HeadBranch)), &ref); err != nil {
		var failure *githubReadError
		if errors.As(err, &failure) && failure.status == 404 {
			return &staleQueueGroup{reason: "tested merge group ref was deleted"}
		}
		return err
	}
	if ref.Ref != "refs/heads/"+r.HeadBranch || ref.Object.Type != "commit" || ref.Object.SHA != r.HeadSHA {
		return errors.New("merge group ref was deleted or rebuilt")
	}
	if err := q.groupSource(ctx, reads, r, p.Base.SHA, authorized); err != nil {
		return err
	}
	jobs, err := q.jobs(ctx, r)
	if err != nil {
		return err
	}
	summary := summarizeProofJobs(jobs, r)
	if len(summary.unsettled) > 0 {
		return &groupProofIncomplete{jobs: summary.unsettled, run: r}
	}
	counts, ok := summary.counts, summary.ok
	if counts["validation / ci-required"] != 1 || counts["merge-group-proof"] != 1 {
		return errors.New("missing or duplicated full merge-group proof")
	}
	result := refused("Required merge-group validation failed; queue merge remains blocked.")
	if ok && r.Conclusion == "success" && authorityPending {
		result = refused("Validation finished but exact-head group member authority could not be established; retry after resolving the policy failure.")
	} else if ok && r.Conclusion == "success" {
		result = outcome{Status: "completed", Conclusion: "success", Title: "Merge group validated", Summary: fmt.Sprintf("All domains required by the trusted plan passed on %s; authenticated queue membership, current base, source run %d attempt %d and authority verified.", r.HeadSHA, r.ID, r.Attempt)}
	}
	finalPolicy, err := q.policy(ctx)
	if err != nil {
		return err
	}
	final, err := q.queue(ctx, r.HeadSHA)
	if err != nil {
		return err
	}
	if finalPolicy != policy {
		return errors.New("merge queue policy changed before publication")
	}
	if final.Digest != snap.Digest {
		return &queueSnapshotChanged{reason: "merge queue changed before publication"}
	}
	finalMembers, finalAuthorized, err := q.groupMembers(ctx, final)
	_, finalAuthorityPending := err.(*groupAuthorityPending)
	if err != nil && !finalAuthorityPending {
		return err
	}
	if finalAuthorityPending && result.Conclusion == "success" {
		result = refused("Validation finished but exact-head group member authority could not be established; retry after resolving the policy failure.")
	}
	if len(members) != len(finalMembers) {
		return errors.New("merge-group members changed")
	}
	for i := range members {
		if members[i].Head.SHA != finalMembers[i].Head.SHA || members[i].Base.SHA != finalMembers[i].Base.SHA {
			return errors.New("merge-group member identity changed")
		}
	}
	if err := q.groupSource(ctx, reads, r, finalMembers[0].Base.SHA, finalAuthorized); err != nil {
		return err
	}
	if err := q.api.read(ctx, q.endpoint("git/ref/heads/"+url.PathEscape(r.HeadBranch)), &ref); err != nil {
		var failure *githubReadError
		if errors.As(err, &failure) && failure.status == 404 {
			return &staleQueueGroup{reason: "tested merge group ref was deleted before publication"}
		}
		return err
	}
	if ref.Ref != "refs/heads/"+r.HeadBranch || ref.Object.Type != "commit" || ref.Object.SHA != r.HeadSHA {
		return errors.New("merge group ref changed before publication")
	}
	// No second compare: finalMembers[0].Base.SHA equals the base proven above (checked
	// in the member identity loop), and ancestry between two fixed SHAs cannot change.
	if err := q.compatibleDefinition(ctx, reads, final.Base, finalMembers[0].Base.SHA); err != nil {
		return err
	}
	last, err := q.latestGroup(ctx, r.HeadSHA)
	if err != nil {
		return err
	}
	if last == nil || !sameSourceEvent(r, *last) || last.HeadBranch != r.HeadBranch || last.Status != r.Status || last.Conclusion != r.Conclusion {
		return errors.New("merge group attempt changed before publication")
	}
	roles, err = q.roles(ctx, r.HeadSHA)
	if err != nil {
		return err
	}
	if roles.Group && len(roles.Pulls) > 0 {
		return q.roleCollision(ctx, roles)
	}
	if roles.Snapshot == nil || roles.Snapshot.Digest != final.Digest {
		return &staleQueueGroup{reason: "final role snapshot no longer contains the exact tested group membership"}
	}
	for _, member := range finalMembers {
		current, present := roles.AllPulls[member.Number]
		if !present || !sameRolePull(current, member) {
			return &staleQueueGroup{reason: "current member changed in final role snapshot"}
		}
	}
	return q.reconciliation.completeGroup(ctx, p, b, result)
}

// groupProofIncomplete means the completed successful run's proof jobs are not
// yet listed as finished. It never authorizes a verdict; callers may only wait.
// run is the identity-checked run whose jobs lag, for a jobs-only poll.
type groupProofIncomplete struct {
	jobs []string
	run  run
}

func (e *groupProofIncomplete) Error() string {
	return "merge-group proof jobs are not yet final in GitHub job metadata: " + strings.Join(e.jobs, ", ")
}

type proofJobSummary struct {
	counts    map[string]int
	ok        bool     // every listed proof job succeeded on this head
	unsettled []string // set only for lag: waiting could still change the verdict
}

// summarizeProofJobs is the one definition of "lagging". A successful run whose
// proof jobs are still listed as unfinished or are not listed yet is GitHub
// metadata lag. Only a failed, mismatched or duplicated proof job is a verdict
// that waiting cannot change.
func summarizeProofJobs(jobs []job, r run) proofJobSummary {
	s := proofJobSummary{counts: make(map[string]int), ok: true}
	definite := false
	var unsettled []string
	for _, j := range jobs {
		if j.Name == "validation / ci-required" || j.Name == "merge-group-proof" {
			s.counts[j.Name]++
			good := j.Status == "completed" && j.Conclusion == "success" && j.HeadSHA == r.HeadSHA
			s.ok = s.ok && good
			switch {
			case good:
			case r.Conclusion == "success" && j.HeadSHA == r.HeadSHA && j.inconsistent():
				// Unsettled like lag; the group reread window bounds it.
				unsettled = append(unsettled, fmt.Sprintf("%s (run %d job %d reported %q with conclusion %q)", j.Name, r.ID, j.ID, j.Status, j.Conclusion))
			case r.Conclusion == "success" && lagging(j, r.HeadSHA):
				unsettled = append(unsettled, j.Name+" ("+j.Status+")")
			default:
				definite = true
			}
		}
	}
	if s.counts["validation / ci-required"] <= 1 && s.counts["merge-group-proof"] <= 1 && !definite && r.Conclusion == "success" {
		for _, name := range []string{"validation / ci-required", "merge-group-proof"} {
			if s.counts[name] == 0 {
				unsettled = append(unsettled, name+" (missing)")
			}
		}
		s.unsettled = unsettled
	}
	return s
}

// lagging reports a job of this exact head that GitHub still lists as unfinished.
func lagging(j job, head string) bool {
	if j.HeadSHA != head || j.Conclusion != "" {
		return false
	}
	switch j.Status {
	case "queued", "in_progress", "waiting", "pending", "requested":
		return true
	}
	return false
}

func (q *queueController) groupChecks(ctx context.Context, p pull) ([]check, error) {
	listings, err := checksuites.Listings(ctx, q.suiteSource(), p.Head.SHA, q.checkName)
	if err != nil {
		return nil, err
	}
	foreign, local, err := q.sameNameByCommit(ctx, p.Head.SHA, listings)
	if err != nil {
		return nil, err
	}
	if len(foreign) != 0 {
		return nil, errors.New("foreign merge-group required-check identity")
	}
	checks := []check{}
	seen := make(map[int64]bool)
	for _, listing := range listings {
		var all struct {
			Checks []check `json:"check_runs"`
			Total  int     `json:"total_count"`
		}
		path := q.endpoint(fmt.Sprintf("%s?check_name=%s&filter=all&per_page=100&page=1", listing, q.checkName))
		if err := q.api.read(ctx, path, &all); err != nil {
			return nil, err
		}
		if all.Checks == nil || all.Total < 0 || all.Total > 100 || len(all.Checks) != all.Total || len(checks)+all.Total > 100 {
			return nil, errors.New("incomplete group check identities")
		}
		for _, v := range all.Checks {
			decoded, err := decodeBinding(v.ExternalID)
			if err != nil || v.ID <= 0 || seen[v.ID] || v.HeadSHA != p.Head.SHA || v.App.ID != actionsAppID || v.App.Slug != "github-actions" || decoded.RepoID != q.repo.ID || decoded.Head != p.Head.SHA || v.Name != q.checkName {
				return nil, errors.New("foreign merge-group required-check identity")
			}
			seen[v.ID] = true
		}
		checks = append(checks, all.Checks...)
	}
	if err := checksuites.Recheck(ctx, q.suiteSource(), p.Head.SHA, listings); err != nil {
		return nil, err
	}
	for _, v := range local {
		if !seen[v.ID] {
			return nil, errors.New("merge-group required check missing from the check suite inventory")
		}
	}
	return checks, nil
}

// A pending canonical policy can accompany complete member identity, but never
// supplies workflow-change authority or authorizes a successful group verdict.
type groupAuthorityPending struct{}

func (*groupAuthorityPending) Error() string { return "queue member exact-head authority is pending" }

func (q *queueController) groupMembers(ctx context.Context, s queueSnapshot) ([]pull, bool, error) {
	var members []pull
	authorized, authorityPending := false, false
	for _, entry := range s.Entries {
		p, err := q.readPR(ctx, entry.PR.Number)
		if err != nil {
			return nil, false, err
		}
		if p.State != "open" || p.Head.SHA != entry.PR.Head || p.Base.Ref != q.repo.DefaultBranch || p.Base.SHA == q.expectedHead || (len(members) > 0 && p.Base.SHA != members[0].Base.SHA) {
			return nil, false, &staleQueueGroup{reason: "queue member or current base differs from tested group"}
		}
		decision, err := q.verify(ctx, p.Number, p.Head.SHA)
		if err != nil {
			return nil, false, err
		}
		switch decision.Code {
		case 0:
			authorized = authorized || decision.WorkflowChangeAuthorized
		case 75:
			authorityPending = true
		default:
			return nil, false, errors.New("queue member exact-head authority is not approved")
		}
		vouched, err := q.currentVouch(ctx, p)
		if err != nil {
			return nil, false, err
		}
		if !vouched {
			return nil, false, errors.New("queue member vouch was revoked")
		}
		code, err := q.dcoResult(ctx, p)
		if err != nil {
			return nil, false, err
		}
		if code != 0 {
			return nil, false, errors.New("queue member canonical DCO sign-off is missing")
		}
		members = append(members, p)
	}
	if authorityPending {
		return members, authorized, &groupAuthorityPending{}
	}
	return members, authorized, nil
}
func (q *queueController) groupSource(ctx context.Context, reads *passReads, r run, base string, authorized bool) error {
	count := 0
	for _, ref := range r.References {
		parts := strings.Split(ref.Path, "@")
		if len(parts) == 2 && strings.EqualFold(parts[0], q.repoName+"/.github/workflows/ci.yml") {
			count++
			if ref.SHA != r.HeadSHA || parts[1] != r.HeadSHA || ref.Ref != "refs/heads/"+r.HeadBranch {
				return errors.New("full merge-group workflow source mismatch")
			}
		}
	}
	if count != 1 {
		return errors.New("ambiguous merge-group reusable source")
	}
	paths := []string{queueWorkflowPath, ".github/workflows/ci.yml"}
	reads.load(ctx, [2]string{paths[0], base}, [2]string{paths[0], r.HeadSHA}, [2]string{paths[1], base}, [2]string{paths[1], r.HeadSHA})
	for _, path := range paths {
		a, err := reads.contents(ctx, path, base)
		if err != nil {
			return err
		}
		b, err := reads.contents(ctx, path, r.HeadSHA)
		if err != nil {
			return err
		}
		if string(a) != string(b) && !authorized {
			return errors.New("merge group changes unapproved validation contract")
		}
	}
	return nil
}

func (q *queueController) latestGroup(ctx context.Context, head string) (*run, error) {
	var list struct {
		Runs  []run `json:"workflow_runs"`
		Total int   `json:"total_count"`
	}
	if err := q.api.read(ctx, q.endpoint("actions/workflows/ci-merge-group.yml/runs?event=merge_group&head_sha="+head+"&per_page=100&page=1"), &list); err != nil {
		return nil, err
	}
	if list.Runs == nil || list.Total < 0 || list.Total > 100 || len(list.Runs) != list.Total {
		return nil, errors.New("incomplete current merge-group runs")
	}
	var latest *run
	for _, r := range list.Runs {
		if r.ID <= 0 || r.Attempt <= 0 || r.Event != "merge_group" || r.Path != queueWorkflowPath || r.HeadSHA != head || r.Repository.ID != q.repo.ID || !strings.EqualFold(r.Repository.FullName, q.repoName) || !strings.HasPrefix(r.HeadBranch, "gh-readonly-queue/"+q.repo.DefaultBranch+"/") {
			return nil, errors.New("invalid current merge-group source")
		}
		if latest == nil || r.ID > latest.ID {
			copy := r
			latest = &copy
		}
	}
	if latest == nil {
		return nil, nil
	}
	var live run
	if err := q.api.read(ctx, q.endpoint(fmt.Sprintf("actions/runs/%d", latest.ID)), &live); err != nil {
		return nil, err
	}
	if live.ID != latest.ID || live.Attempt < latest.Attempt || live.HeadSHA != latest.HeadSHA || live.HeadBranch != latest.HeadBranch || live.Event != latest.Event || live.Path != latest.Path || live.Repository.ID != latest.Repository.ID || live.WorkflowID != latest.WorkflowID {
		return nil, errors.New("current merge-group run identity changed")
	}
	return &live, nil
}
func (q *queueController) proveCurrentBase(ctx context.Context, base, head string) error {
	var compare struct {
		Status string `json:"status"`
		Base   struct {
			SHA string `json:"sha"`
		} `json:"base_commit"`
		MergeBase struct {
			SHA string `json:"sha"`
		} `json:"merge_base_commit"`
	}
	if err := q.api.read(ctx, q.endpoint("compare/"+base+"..."+head), &compare); err != nil {
		return err
	}
	if compare.Base.SHA != base || !shaPattern.MatchString(compare.MergeBase.SHA) || (compare.Status != "ahead" && compare.Status != "identical" && compare.Status != "behind" && compare.Status != "diverged") {
		return errors.New("invalid authenticated current-main ancestry response")
	}
	if compare.MergeBase.SHA != base || (compare.Status != "ahead" && compare.Status != "identical") {
		return &staleQueueGroup{reason: "tested group does not contain the authenticated current main"}
	}
	return nil
}
func (q *queueController) compatibleDefinition(ctx context.Context, reads *passReads, original, current string) error {
	if original == current {
		return nil
	}
	// The reusable workflow executes the group version, compared with current
	// main by groupSource. Planning/aggregate tools come from the original base.
	paths := []string{"scripts/ci/classify-changed-paths.sh", "scripts/ci/ci-job-registry.json", "scripts/ci/check-required-jobs.sh", "scripts/ci/plan-merge-group.sh", "scripts/ci/go-affected-packages.sh", "scripts/ci/analysis-shards-go/main.go", "scripts/ci/test-race-packages.sh"}
	var pairs [][2]string
	for _, path := range paths {
		pairs = append(pairs, [2]string{path, original}, [2]string{path, current})
	}
	reads.load(ctx, pairs...)
	for _, path := range paths {
		a, err := reads.contents(ctx, path, original)
		if err != nil {
			return err
		}
		b, err := reads.contents(ctx, path, current)
		if err != nil {
			return err
		}
		if string(a) != string(b) {
			return errors.New("current-main validation definition changed; a fresh merge group is required")
		}
	}
	return nil
}

// Only authenticated obsolete group observations are expected pending. API,
// schema, authority, collision and write failures keep their error identity.
type staleQueueGroup struct{ reason string }

func (e *staleQueueGroup) Error() string { return e.reason }
func (q *queueController) repairGroups(ctx context.Context) error {
	policy, err := q.policy(ctx)
	if err != nil {
		return err
	}
	if !policy.Enabled {
		return nil
	}
	live, err := q.liveQueue(ctx)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var failures []error
	for _, entry := range live.Entries.Nodes {
		if entry.Head.OID == "" && entry.State == "QUEUED" {
			if _, err := fmt.Fprintf(q.output, "PR #%d queue entry %q (position %d, QUEUED): waiting for GitHub to create a merge-group commit; no group proof can be published yet.\n", entry.PR.Number, entry.ID, entry.Position); err != nil {
				return err
			}
			continue
		}
		if !shaPattern.MatchString(entry.Head.OID) || seen[entry.Head.OID] {
			return errors.New("invalid group repair identity")
		}
		seen[entry.Head.OID] = true
		// Complete queue identity still validates above. A held-head writer
		// cannot repair another head; discovery routes that work separately.
		if entry.Head.OID != q.expectedHead {
			continue
		}
		r, err := q.latestGroup(ctx, entry.Head.OID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if r == nil {
			continue
		}
		if err := q.group(ctx, *r); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (q *queueController) dcoResult(ctx context.Context, p pull) (int, error) {
	verifier := q.dco
	if verifier == nil {
		verifier = func(ctx context.Context, p pull) (int, error) { return verifyQueueDCO(ctx, q.repoName, p) }
	}
	return canonicalDCOResult(ctx, p, verifier)
}
func canonicalDCOResult(ctx context.Context, p pull, verifier queueDCOVerifier) (int, error) {
	code, err := verifier(ctx, p)
	if err != nil {
		return 0, err
	}
	if code != 0 && code != 1 {
		return 0, errors.New("invalid canonical DCO verifier result")
	}
	return code, nil
}
