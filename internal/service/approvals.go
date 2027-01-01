package service

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Secret-change approvals (#151). The policy-bound review-and-merge engine.
//
// The load-bearing invariant, stated once: an approval authorises ONE exact
// reviewed change set and is never a second mutation path. Merge and emergency
// bypass do not live here at all -- they are conjuncts inside the ordinary
// publish (see approvalGate in publish.go), so a merge is the same validated
// materialization any publish is, re-authorising every participant at commit.
// This file owns policy administration, the request/vote read surfaces, voting,
// the expiry sweep, and the shared gate helpers publish.go calls.

const (
	// maxApprovalPurposeBytes bounds the free-text purpose a requester may attach.
	maxApprovalPurposeBytes = 1024
	// maxApprovalPolicyMembers bounds each policy member list before any writes.
	maxApprovalPolicyMembers = 100
)

// ErrApprovalRequired is the named refusal a publish returns when a policy
// covers the environment but no completed approval or bypass is presented. It
// wraps ErrConflict so the wire answers 409: the caller's selection is fine,
// but the environment's policy has not been satisfied yet.
var ErrApprovalRequired = fmt.Errorf("%w: service: this environment requires an approved change-request before publish", domain.ErrConflict)

// errApprovalRequiredFor is ErrApprovalRequired carrying the reason for the
// caller, who already addressed env and holds the operation.
func errApprovalRequiredFor(env domain.EnvID) error {
	return &detailErr{
		detail: fmt.Sprintf("environment %s requires an approved change request; stage the change as a draft and publish it through an approval request", env),
		err:    ErrApprovalRequired,
	}
}

// ErrApprovalNotSatisfied is returned when a named request cannot be merged:
// not enough approvals from currently-eligible approvers, or a reject stands.
var ErrApprovalNotSatisfied = fmt.Errorf("%w: service: the approval request has not reached its quorum", domain.ErrConflict)

// ErrApprovalGatedMultiEnv refuses a multi-environment publish that touches a
// policy-covered environment: a request pins exactly one environment's change
// set, so a covered publish must address that environment alone.
var ErrApprovalGatedMultiEnv = fmt.Errorf("%w: service: a publish into a policy-covered environment must address that environment alone", domain.ErrInvalid)

// errMultiEnvFor is ErrApprovalGatedMultiEnv naming the covered environment, for
// the caller who already addressed it and holds publish there.
func errMultiEnvFor(env domain.EnvID) error {
	return &detailErr{
		detail: fmt.Sprintf("environment %s is covered by an approval policy and must be published on its own; publish the other environments separately", env),
		err:    ErrApprovalGatedMultiEnv,
	}
}

// errRequestExpired names a request past its lifetime, swept or not.
func errRequestExpired() error {
	return &detailErr{
		detail: "the approval request has expired; publish again to create a new one",
		err:    fmt.Errorf("%w: the request has expired", domain.ErrConflict),
	}
}

// errRequestResolved refuses an action on a request that is no longer active.
func errRequestResolved(state store.ApprovalRequestState) error {
	if state == store.ApprovalStateExpired {
		return errRequestExpired()
	}
	return fmt.Errorf("%w: the request is %s", domain.ErrConflict, state)
}

// Approvals is the change-approval service.
type Approvals struct {
	DB   *store.DB
	Auth *Auth
	// Keyring recomputes the publish preview token when creating and merging a
	// request, so the pinned digest is derived exactly as the publish path
	// derives it. Nil is a wiring fault.
	Keyring *crypto.Keyring
	Now     func() time.Time
}

func (s *Approvals) now() time.Time {
	return nowOr(s.Now)
}

// ApprovalApproverSpec is one approver-set member as the admin surface states it.
type ApprovalApproverSpec struct {
	Kind      string // "principal" | "scim_group"
	SubjectID string
	BindingID string // SCIM binding, for a group approver
}

// ApprovalPolicyInput is a policy create/update request from the admin surface.
type ApprovalPolicyInput struct {
	EnvironmentID     string // "" = all environments in the project
	MinApprovals      int
	AllowSelfApproval bool
	RequestTTLSeconds int
	Enabled           bool
	Approvers         []ApprovalApproverSpec
	Bypassers         []string // principal ids
}

// ApprovalPolicyView is a policy as the admin surface reads it.
type ApprovalPolicyView struct {
	PrincipalNames    map[string]string
	ID                string
	EnvironmentID     string
	MinApprovals      int
	AllowSelfApproval bool
	RequestTTLSeconds int
	Enabled           bool
	Version           int64
	Approvers         []ApprovalApproverSpec
	Bypassers         []string
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

// ApprovalVoteView is one recorded vote.
type ApprovalVoteView struct {
	PrincipalName string
	PrincipalID   string
	Decision      string
	CreatedAt     time.Time
}

// selfApprovalError names the refusal of one's own approval. It is still an
// unauthorized outcome; only an eligible approver of their own request gets it,
// so the wire's 403 may carry the reason.
type selfApprovalError struct{ detail string }

func (e selfApprovalError) Error() string      { return "unauthorized: service: " + e.detail }
func (e selfApprovalError) Unwrap() error      { return domain.ErrUnauthorized }
func (e selfApprovalError) SafeDetail() string { return e.detail }

var (
	ErrApprovalSelfApproval error = selfApprovalError{"you cannot approve your own request under this policy"}
	// ErrAccessSelfApproval is the same refusal for temporary access.
	ErrAccessSelfApproval error = selfApprovalError{"you cannot approve your own access request under this policy"}
)

// ApprovalRequestView is a request as the review surface reads it.
type ApprovalRequestView struct {
	RequesterName    string
	ID               string
	EnvironmentID    string
	PolicyID         string
	PolicyVersion    int64
	Requester        string
	ChangeCount      int
	BaseRevision     int64
	Purpose          string
	State            string
	InvalidatedCause string
	CreatedAt        time.Time
	ExpiresAt        time.Time
	ResolvedAt       *time.Time
	MinApprovals     int
	Approvals        int
	KeyIDs           []string
	Votes            []ApprovalVoteView
	// SelfApprovalRefused is set in the list for the caller's own request
	// when its policy does not let them approve it.
	SelfApprovalRefused bool
	allowSelfApproval   *bool
}

// ApprovalCeremonyBinding is the approval-authorized preflight used by clients
// that hold publish without read. It carries no value material.
type ApprovalCeremonyBinding struct {
	KeyIDs []string
	Window RevealWindow
}

// approvalGatedTrigger reports whether a republish trigger is an out-of-band
// value change that must be refused when a policy covers the destination. The
// draft publishes ("values"/"restore") already ran the approval gate; the
// structural fan-outs ("environment-create", "key-create", "key-rename",
// "key-declaration" and the other schema triggers) are not value changes a
// policy governs. A supplied-value "declare" overwrites cells, so it is gated.
func approvalGatedTrigger(trigger string) bool {
	switch trigger {
	case "declare", "import", copyOpCopy, copyOpBulkApply, copyOpClone:
		return true
	}
	return false
}

// isActiveRequest reports whether a request is still open or approved (not yet
// resolved to a terminal state).
func isActiveRequest(state store.ApprovalRequestState) bool {
	return state == store.ApprovalStateOpen || state == store.ApprovalStateApproved
}

// approvalPreviewDigest is the pinned identity of a change set: the SHA-256 hex
// of the publish preview token. Storing the digest rather than the token keeps
// the request row free of the token's key material.
func approvalPreviewDigest(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// CreatePolicy adds a scoped policy. Project-scoped authority.
func (s *Approvals) CreatePolicy(ctx context.Context, actor Actor, scope domain.Scope, input ApprovalPolicyInput) (ApprovalPolicyView, error) {
	if err := validatePolicyInput(input); err != nil {
		return ApprovalPolicyView{}, err
	}
	now := s.now()
	var view ApprovalPolicyView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpApprovalPolicyWrite, scope, now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		if err := validatePolicyEnvironment(ctx, az, scope, input.EnvironmentID); err != nil {
			return err
		}
		named, kept := policyRosterPrincipals(input.Approvers, input.Bypassers, nil, nil)
		if err := checkNamedPrincipals(ctx, az, caller, scope.Org, named, kept); err != nil {
			return err
		}
		id, err := newID("apol")
		if err != nil {
			return err
		}
		if err := r.Approvals().InsertPolicy(ctx, p, store.NewApprovalPolicy{
			ID: id, EnvironmentID: input.EnvironmentID, MinApprovals: input.MinApprovals,
			AllowSelfApproval: input.AllowSelfApproval, RequestTTLSeconds: input.RequestTTLSeconds,
			Enabled: input.Enabled, CreatedBy: string(caller.Principal), CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := writePolicyMembers(ctx, r, p, id, input); err != nil {
			return err
		}
		if err := recordPolicyChange(ctx, r, p, caller.Principal, id, "created", input); err != nil {
			return err
		}
		if input.Enabled {
			// An unattended rotation publish would become an approval request
			// every cycle; pause the covered environment's rotations with the policy.
			if err := pauseRotationsForEnvironment(ctx, r, p, caller.Principal, input.EnvironmentID, rotationPauseApprovalPolicy, now); err != nil {
				return err
			}
		}
		view, err = loadPolicyView(ctx, r, p, id)
		return err
	})
	return view, err
}

// UpdatePolicy replaces a policy's fields and member sets, bumping its version
// (which fails every request pinned to the old version closed at merge/vote).
func (s *Approvals) UpdatePolicy(ctx context.Context, actor Actor, scope domain.Scope, id string, input ApprovalPolicyInput) (ApprovalPolicyView, error) {
	if err := validatePolicyInput(input); err != nil {
		return ApprovalPolicyView{}, err
	}
	now := s.now()
	var view ApprovalPolicyView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpApprovalPolicyWrite, scope, now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		current, err := r.Approvals().GetPolicy(ctx, p, id)
		if err != nil {
			return err
		}
		// Policy scope is immutable. Moving a policy would create a protection
		// gap between the old and new environments and would make requests pinned
		// to the old scope ambiguous. Replace it explicitly instead.
		if input.EnvironmentID != current.EnvironmentID {
			return fmt.Errorf("%w: an approval policy's environment cannot be changed; create a replacement policy", domain.ErrInvalid)
		}
		// Entries already stored are kept without re-checking; only new names
		// are confined to the actor's orgs.
		approvers, err := r.Approvals().ListApprovers(ctx, p, id)
		if err != nil {
			return err
		}
		bypassers, err := r.Approvals().ListBypassers(ctx, p, id)
		if err != nil {
			return err
		}
		named, kept := policyRosterPrincipals(input.Approvers, input.Bypassers, approvers, bypassers)
		if err := checkNamedPrincipals(ctx, az, caller, scope.Org, named, kept); err != nil {
			return err
		}
		updated, err := r.Approvals().UpdatePolicy(ctx, p, store.ApprovalPolicyUpdate{
			ID: id, MinApprovals: input.MinApprovals, AllowSelfApproval: input.AllowSelfApproval,
			RequestTTLSeconds: input.RequestTTLSeconds, Enabled: input.Enabled, UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		if !updated {
			return domain.ErrNotFound
		}
		if _, err := r.Approvals().ClearApprovers(ctx, p, id); err != nil {
			return err
		}
		if _, err := r.Approvals().ClearBypassers(ctx, p, id); err != nil {
			return err
		}
		if err := writePolicyMembers(ctx, r, p, id, input); err != nil {
			return err
		}
		if err := recordPolicyChange(ctx, r, p, caller.Principal, id, "updated", input); err != nil {
			return err
		}
		if input.Enabled {
			if err := pauseRotationsForEnvironment(ctx, r, p, caller.Principal, current.EnvironmentID, rotationPauseApprovalPolicy, now); err != nil {
				return err
			}
		}
		view, err = loadPolicyView(ctx, r, p, id)
		return err
	})
	return view, err
}

// DeletePolicy removes a policy and its member sets (FK cascade). Open requests
// pinned to it fail closed at merge/vote via the missing-coverage check.
func (s *Approvals) DeletePolicy(ctx context.Context, actor Actor, scope domain.Scope, id string) error {
	now := s.now()
	return tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpApprovalPolicyWrite, scope, now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		policy, err := r.Approvals().GetPolicy(ctx, p, id)
		if err != nil {
			return err
		}
		// The deletion record states what was removed: read the member sets
		// before the cascade takes them.
		approvers, err := r.Approvals().ListApprovers(ctx, p, id)
		if err != nil {
			return err
		}
		bypassers, err := r.Approvals().ListBypassers(ctx, p, id)
		if err != nil {
			return err
		}
		deleted, err := r.Approvals().DeletePolicy(ctx, p, id)
		if err != nil {
			return err
		}
		if !deleted {
			return domain.ErrNotFound
		}
		return recordPolicyChangeCounts(ctx, r, p, caller.Principal, id, "deleted", policy.EnvironmentID,
			policy.MinApprovals, policy.AllowSelfApproval, policy.Enabled, len(approvers), len(bypassers))
	})
}

// ListPolicies returns the project's policies. Project-scoped read.
func (s *Approvals) ListPolicies(ctx context.Context, actor Actor, scope domain.Scope) ([]ApprovalPolicyView, error) {
	now := s.now()
	var out []ApprovalPolicyView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpApprovalPolicyRead, scope, now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		policies, err := r.Approvals().ListPolicies(ctx, p)
		if err != nil {
			return err
		}
		out = make([]ApprovalPolicyView, 0, len(policies))
		for _, policy := range policies {
			view, err := policyViewWithMembers(ctx, r, p, policy)
			if err != nil {
				return err
			}
			names := newPrincipalNames()
			view.PrincipalNames = make(map[string]string)
			ids := slices.Clone(view.Bypassers)
			for _, approver := range view.Approvers {
				if approver.Kind == "principal" {
					ids = append(ids, approver.SubjectID)
				}
			}
			for _, id := range ids {
				visible, err := names.visibleInProject(ctx, az, domain.PrincipalID(id), scope)
				if err != nil {
					return err
				}
				if !visible {
					continue
				}
				name, err := names.get(ctx, az, domain.PrincipalID(id))
				if err != nil {
					return err
				}
				if name != "" {
					view.PrincipalNames[id] = name
				}
			}
			out = append(out, view)
		}
		ev, err := domainEvent(ctx, audit.EventApprovalPolicyRead, caller.Principal,
			audit.Object{Type: "project", ID: string(scope.Project)}, audit.Payload{"policy_count": len(policies)})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	})
	return out, err
}

// ListRequests returns every active approval request of an environment and its
// most recently finished ones, with their votes. The bool reports that older
// finished requests exist.
func (s *Approvals) ListRequests(ctx context.Context, actor Actor, scope domain.Scope) ([]ApprovalRequestView, bool, error) {
	now := s.now()
	var out []ApprovalRequestView
	var truncated bool
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorize(ctx, az, actor, authz.OpApprovalRequestRead, scope, now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		requests, cut, err := r.Approvals().ListRequests(ctx, p)
		if err != nil {
			return err
		}
		out, truncated = make([]ApprovalRequestView, 0, len(requests)), cut
		for _, req := range requests {
			view, err := requestViewWithVotes(ctx, r, az, p, scope, req)
			if err != nil {
				return err
			}
			// Past its lifetime is expired whether or not the sweep has run.
			if isActiveRequest(req.State) && !now.Before(req.ExpiresAt) {
				view.State = string(store.ApprovalStateExpired)
			}
			view.SelfApprovalRefused = isActiveRequest(req.State) && now.Before(req.ExpiresAt) &&
				view.Requester == string(caller.Principal) && view.allowSelfApproval != nil && !*view.allowSelfApproval
			out = append(out, view)
		}
		return nil
	})
	return out, truncated, err
}

// CeremonyBinding returns the exact key unit and window policy for a named
// approval decision. It is authorized by publish, matching vote, merge, and
// bypass, so clients never need read or reveal merely to prepare the ceremony.
func (s *Approvals) CeremonyBinding(ctx context.Context, actor Actor, scope domain.Scope, requestID string) (ApprovalCeremonyBinding, error) {
	if s.Auth == nil {
		return ApprovalCeremonyBinding{}, ErrNoCeremonySeam
	}
	if scope.Env == "" {
		return ApprovalCeremonyBinding{}, fmt.Errorf("%w: an approval ceremony addresses an environment", domain.ErrInvalid)
	}
	now := s.now()
	var out ApprovalCeremonyBinding
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, p, err := authorizeKey(ctx, az, actor, authz.OpApprovalVote, scope, authz.KeyApprovalRequest(requestID), now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		req, err := r.Approvals().GetRequest(ctx, p, requestID)
		if err != nil {
			return err
		}
		if err := authorizeApprovalKeys(ctx, az, caller, scope, req.KeyIDs); err != nil {
			return err
		}
		if req.EnvironmentID != string(scope.Env) {
			return domain.ErrNotFound
		}
		window, err := reauthWindowState(ctx, s.Auth, az, caller, scope)
		if err != nil {
			return err
		}
		out = ApprovalCeremonyBinding{KeyIDs: slices.Clone(req.KeyIDs), Window: window}
		return nil
	})
	return out, err
}

// Vote records one approver's decision. It re-authorises the voter as a
// currently-eligible approver, refuses self-approval unless the policy permits
// it, is idempotent on a repeated identical decision and a 409 on a conflicting
// one, and consumes a purpose-bound reauthentication ceremony first.
func (s *Approvals) Vote(ctx context.Context, actor Actor, scope domain.Scope, requestID, decisionRaw string) (ApprovalRequestView, error) {
	decision := store.ApprovalVoteDecision(decisionRaw)
	if decision != store.ApprovalDecisionApprove && decision != store.ApprovalDecisionReject {
		return ApprovalRequestView{}, fmt.Errorf("%w: a vote is approve or reject", domain.ErrInvalid)
	}
	now := s.now()
	var view ApprovalRequestView
	var refusal error
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		refusal = nil
		caller, p, err := authorizeKey(ctx, az, actor, authz.OpApprovalVote, scope, authz.KeyApprovalRequest(requestID), now)
		if err != nil {
			return err
		}
		if err := az.PreferIndexes(ctx); err != nil {
			return err
		}
		req, err := r.Approvals().GetRequest(ctx, p, requestID)
		if err != nil {
			return err
		}
		if err := authorizeApprovalKeys(ctx, az, caller, scope, req.KeyIDs); err != nil {
			return err
		}
		existing, existingErr := r.Approvals().GetVote(ctx, p, requestID, string(caller.Principal))
		if existingErr != nil && !errors.Is(existingErr, domain.ErrNotFound) {
			return existingErr
		}
		// A repeated identical decision remains idempotent after that decision
		// resolves the request. A different second decision is always a conflict.
		if req.State != store.ApprovalStateOpen && req.State != store.ApprovalStateApproved {
			if existingErr == nil {
				if existing.Decision != decision {
					return fmt.Errorf("%w: this approver already cast a %s vote", domain.ErrConflict, existing.Decision)
				}
				view, err = requestViewWithVotes(ctx, r, az, p, scope, req)
				return err
			}
			return errRequestResolved(req.State)
		}
		// The request must be live: open or approved, not resolved, not expired.
		if !now.Before(req.ExpiresAt) {
			return errRequestExpired()
		}
		policy, err := r.Approvals().GetPolicy(ctx, p, req.PolicyID)
		if err != nil {
			// A deleted policy cannot be voted under: fail closed. Commit the
			// invalidation and surface the refusal after the transaction.
			if errors.Is(err, domain.ErrNotFound) {
				if err := commitInvalidation(ctx, r, p, caller.Principal, req, "policy_changed", now); err != nil {
					return err
				}
				refusal = staleRefusal("policy_changed")
				return nil
			}
			return err
		}
		if policy.ID != req.PolicyID || policy.Version != req.PolicyVersion {
			if err := commitInvalidation(ctx, r, p, caller.Principal, req, "policy_changed", now); err != nil {
				return err
			}
			refusal = staleRefusal("policy_changed")
			return nil
		}
		approvers, err := r.Approvals().ListApprovers(ctx, p, req.PolicyID)
		if err != nil {
			return err
		}
		eligible, err := approverEligible(ctx, r.SCIM(), az, p, approvers, caller.Principal)
		if err != nil {
			return err
		}
		if !eligible {
			// Not an approver: the uniform forbidden, never a hint about the set.
			return domain.ErrUnauthorized
		}
		self := caller.Principal == domain.PrincipalID(req.RequesterPrincipalID)
		if decision == store.ApprovalDecisionApprove && self && !policy.AllowSelfApproval {
			return ErrApprovalSelfApproval
		}
		digest, err := s.requestPreviewDigest(ctx, r, az, caller, p, scope, req)
		if err != nil {
			if errors.Is(err, ErrStalePending) {
				cause := driftCause(ctx, r, p, req)
				if err := commitInvalidation(ctx, r, p, caller.Principal, req, cause, now); err != nil {
					return err
				}
				refusal = staleRefusal(cause)
				return nil
			}
			return err
		}
		if !constantTimeEqual(digest, req.PreviewTokenDigest) {
			cause := driftCause(ctx, r, p, req)
			if err := commitInvalidation(ctx, r, p, caller.Principal, req, cause, now); err != nil {
				return err
			}
			refusal = staleRefusal(cause)
			return nil
		}
		// Idempotency: a repeated identical decision is a no-op; a conflicting
		// one is a 409.
		if existingErr == nil {
			if existing.Decision == decision {
				view, err = requestViewWithVotes(ctx, r, az, p, scope, req)
				return err
			}
			return fmt.Errorf("%w: this approver already cast a %s vote", domain.ErrConflict, existing.Decision)
		}
		// The vote is a reauthenticated decision over the request's key set.
		var intent ReauthIntent
		if decision == store.ApprovalDecisionApprove {
			intent, err = NewApproveReauthIntent(req.EnvironmentID, req.KeyIDs)
		} else {
			intent, err = NewRejectReauthIntent(req.EnvironmentID, req.KeyIDs)
		}
		if err != nil {
			return err
		}
		if err := requireCeremony(ctx, s.Auth, az, caller, intent); err != nil {
			return err
		}
		voteID, err := newID("avote")
		if err != nil {
			return err
		}
		if err := r.Approvals().InsertVote(ctx, p, store.NewApprovalVote{
			ID: voteID, RequestID: requestID, PrincipalID: string(caller.Principal),
			Decision: decision, CreatedAt: now,
		}); err != nil {
			return err
		}
		if err := recordVote(ctx, r, p, caller.Principal, req, decision, self); err != nil {
			return err
		}
		// A reject resolves the request immediately; an approve advances it to
		// approved once the quorum of currently-eligible approvers is reached.
		if decision == store.ApprovalDecisionReject {
			if _, err := r.Approvals().UpdateRequestState(ctx, p, requestID, store.ApprovalStateRejected, "", &now); err != nil {
				return err
			}
		} else {
			approvals, err := countEligibleApprovals(ctx, r, az, p, scope, approvers, req, policy)
			if err != nil {
				return err
			}
			if approvals >= policy.MinApprovals && req.State != store.ApprovalStateApproved {
				if _, err := r.Approvals().UpdateRequestState(ctx, p, requestID, store.ApprovalStateApproved, "", nil); err != nil {
					return err
				}
			}
		}
		fresh, err := r.Approvals().GetRequest(ctx, p, requestID)
		if err != nil {
			return err
		}
		view, err = requestViewWithVotes(ctx, r, az, p, scope, fresh)
		return err
	})
	if err != nil {
		return ApprovalRequestView{}, err
	}
	if refusal != nil {
		return ApprovalRequestView{}, refusal
	}
	return view, err
}

// ExpireDue drains requests past expiry in batches of approvalExpiryBatch, at
// most 100 batches per run, so one backlog cannot hold the others for hours.
// Each batch commits on its own; the first batch error ends the run.
func (s *Approvals) ExpireDue(ctx context.Context) error {
	for range 100 {
		n, err := s.expireBatch(ctx)
		if err != nil {
			return err
		}
		if n < approvalExpiryBatch {
			return nil
		}
	}
	return nil
}

// approvalExpiryBatch is the LIMIT of SelectExpiredApprovalRequests.
const approvalExpiryBatch = 100

// expireBatch resolves one batch of active requests past expiry and emits a
// per-request event under scoped scheduler authority. It returns how many
// requests it selected. Under HA, tx.WriteResult validates the scheduler
// context's lease in this transaction, fencing expiry and its audit event
// together against stale leadership terms.
func (s *Approvals) expireBatch(ctx context.Context) (int, error) {
	now := store.CanonTime(s.now())
	return tx.WriteResult(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (int, error) {
		p, err := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if err != nil {
			return 0, err
		}
		// A whole-table read would lock the requests of every org.
		if err := az.PreferIndexes(ctx); err != nil {
			return 0, err
		}
		due, err := r.Approvals().SelectExpired(ctx, p, now)
		if err != nil {
			return 0, err
		}
		for _, row := range due {
			marked, err := r.Approvals().MarkExpired(ctx, p, row.ID, now)
			if err != nil {
				return 0, err
			}
			if !marked {
				continue
			}
			scoped, err := az.ScopedSystemAuthority(ctx, authz.SiteScheduler, domain.Scope{
				Org: domain.OrgID(row.OrgID), Project: domain.ProjectID(row.ProjectID), Env: domain.EnvID(row.EnvironmentID),
			})
			if err != nil {
				return 0, err
			}
			ev, err := newAuditEvent(ctx, audit.EventApprovalExpired, "",
				audit.Object{Type: "approval-request", ID: row.ID}, audit.OutcomeSuccess, "", audit.Payload{
					"policy_id": row.PolicyID, "expired_at": now.Format(time.RFC3339Nano),
				})
			if err != nil {
				return 0, err
			}
			ev.Actor.Class = audit.ActorSystem
			ev.OccurredAt = now
			if err := r.Audit().InsertTenant(ctx, scoped, ev); err != nil {
				return 0, err
			}
		}
		return len(due), nil
	})
}

// OperationalCounts returns the installation-wide active/expired request counts
// for the label-free /metrics gauges, read under scheduler authority. Best
// effort: a scrape reads it and reports zeros on error rather than failing.
func (s *Approvals) OperationalCounts(ctx context.Context) (active, expired int64, err error) {
	err = tx.Read(ctx, s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		p, pErr := authz.SystemAuthority(authz.SiteScheduler, az.Token())
		if pErr != nil {
			return pErr
		}
		active, expired, pErr = r.Approvals().OperationalCounts(ctx, p)
		return pErr
	})
	return active, expired, err
}

// --- shared helpers, also used by the publish gate ---

// validatePolicyInput requires positive int32 approval and review-duration
// values, bounded member lists, and subjects for each approver (plus a binding
// for SCIM groups). Invalid fields wrap domain.ErrInvalid; subject existence
// and quorum reachability are not checked here.
func validatePolicyInput(input ApprovalPolicyInput) error {
	// Both engines must store the same policy: postgres columns are int32, so
	// a larger value would wrap there and not in SQLite.
	if input.MinApprovals < 1 || input.MinApprovals > math.MaxInt32 {
		return fmt.Errorf("%w: min_approvals must be between 1 and %d", domain.ErrInvalid, math.MaxInt32)
	}
	if input.RequestTTLSeconds <= 0 || input.RequestTTLSeconds > math.MaxInt32 {
		return fmt.Errorf("%w: request_ttl_seconds must be between 1 and %d", domain.ErrInvalid, math.MaxInt32)
	}
	if len(input.Approvers) > maxApprovalPolicyMembers {
		return fmt.Errorf("%w: approvers cannot contain more than %d entries", domain.ErrInvalid, maxApprovalPolicyMembers)
	}
	if len(input.Bypassers) > maxApprovalPolicyMembers {
		return fmt.Errorf("%w: bypassers cannot contain more than %d entries", domain.ErrInvalid, maxApprovalPolicyMembers)
	}
	for _, a := range input.Approvers {
		switch a.Kind {
		case string(store.ApprovalApproverPrincipal):
			if a.SubjectID == "" {
				return fmt.Errorf("%w: a principal approver needs a subject", domain.ErrInvalid)
			}
		case string(store.ApprovalApproverSCIMGroup):
			if a.SubjectID == "" || a.BindingID == "" {
				return fmt.Errorf("%w: a SCIM-group approver needs a group and its binding", domain.ErrInvalid)
			}
		default:
			return fmt.Errorf("%w: unknown approver kind %q", domain.ErrInvalid, a.Kind)
		}
	}
	return nil
}

func validatePolicyEnvironment(ctx context.Context, az *authz.TxAuthorizer, scope domain.Scope, envID string) error {
	if envID == "" {
		return nil // project-wide
	}
	if _, err := az.ResolveChain(ctx, domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}); err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return fmt.Errorf("%w: environment %q is not in this project", domain.ErrInvalid, envID)
		}
		return err
	}
	return nil
}

// policyRosterPrincipals lists the principals a roster write names, and those of
// them kept: stored already in each role the write names them in. A SCIM group
// approver is not a principal. Moving a stored approver to bypasser names it
// anew, because only a bypasser row references the principal.
func policyRosterPrincipals(approvers []ApprovalApproverSpec, bypassers []string, storedApprovers []store.ApprovalApprover, storedBypassers []store.ApprovalBypasser) (named, kept []string) {
	var added []string
	for _, a := range approvers {
		if a.Kind != string(store.ApprovalApproverPrincipal) {
			continue
		}
		named = append(named, a.SubjectID)
		if !slices.ContainsFunc(storedApprovers, func(s store.ApprovalApprover) bool {
			return s.Kind == store.ApprovalApproverPrincipal && s.SubjectID == a.SubjectID
		}) {
			added = append(added, a.SubjectID)
		}
	}
	for _, id := range bypassers {
		named = append(named, id)
		if !slices.ContainsFunc(storedBypassers, func(s store.ApprovalBypasser) bool { return s.PrincipalID == id }) {
			added = append(added, id)
		}
	}
	kept = slices.DeleteFunc(slices.Clone(named), func(id string) bool { return slices.Contains(added, id) })
	return named, kept
}

func writePolicyMembers(ctx context.Context, r store.Repos, p authz.Proof, policyID string, input ApprovalPolicyInput) error {
	for _, a := range input.Approvers {
		id, err := newID("aapr")
		if err != nil {
			return err
		}
		if err := r.Approvals().InsertApprover(ctx, p, store.NewApprovalApprover{
			ID: id, PolicyID: policyID, Kind: store.ApprovalApproverKind(a.Kind),
			SubjectID: a.SubjectID, ScopeBindingID: a.BindingID,
		}); err != nil {
			return err
		}
	}
	for _, principalID := range input.Bypassers {
		id, err := newID("abyp")
		if err != nil {
			return err
		}
		if err := r.Approvals().InsertBypasser(ctx, p, store.NewApprovalBypasser{
			ID: id, PolicyID: policyID, PrincipalID: principalID,
		}); err != nil {
			return err
		}
	}
	return nil
}

func recordPolicyChange(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID, policyID, action string, input ApprovalPolicyInput) error {
	return recordPolicyChangeCounts(ctx, r, p, principal, policyID, action, input.EnvironmentID,
		input.MinApprovals, input.AllowSelfApproval, input.Enabled, len(input.Approvers), len(input.Bypassers))
}

func recordPolicyChangeCounts(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID,
	policyID, action, envID string, minApprovals int, selfApproval, enabled bool, approvers, bypassers int) error {
	ev, err := domainEvent(ctx, audit.EventApprovalPolicyChanged, principal,
		audit.Object{Type: "approval-policy", ID: policyID}, audit.Payload{
			"action": action, "environment": envID, "min_approvals": minApprovals,
			"self_approval": selfApproval, "enabled": enabled,
			"approver_count": approvers, "bypasser_count": bypassers,
		})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, p, ev)
}

func recordVote(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID,
	req store.ApprovalRequest, decision store.ApprovalVoteDecision, self bool) error {
	ev, err := domainEvent(ctx, audit.EventApprovalVoted, principal,
		audit.Object{Type: "approval-request", ID: req.ID}, audit.Payload{
			"decision": string(decision), "self_approval": self,
		})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, p, ev)
}

// commitInvalidation resolves a request as invalidated with a cause and emits
// the event. Used at vote and merge time when the pinned change set no longer
// matches (policy moved, drafts edited, environment advanced). It returns nil
// on success: the invalidation must COMMIT even though the operation refuses,
// so the caller commits this write and then surfaces staleRefusal AFTER the
// transaction, rather than returning an error here that would roll it back.
func commitInvalidation(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID,
	req store.ApprovalRequest, cause string, now time.Time) error {
	if _, err := r.Approvals().UpdateRequestState(ctx, p, req.ID, store.ApprovalStateInvalidated, cause, &now); err != nil {
		return err
	}
	ev, err := domainEvent(ctx, audit.EventApprovalInvalidated, principal,
		audit.Object{Type: "approval-request", ID: req.ID}, audit.Payload{"cause": cause})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, p, ev)
}

// staleRefusal is the caller-facing error for an invalidated request. It is
// returned after the invalidation has committed, never from inside the writing
// transaction (that would roll the invalidation back).
func staleRefusal(cause string) error {
	return fmt.Errorf("%w: the request was invalidated (%s)", domain.ErrConflict, cause)
}

// approverEligible reports whether principal is a currently-eligible approver:
// named directly, or an active member of a named SCIM group. A machine
// principal (no account) is never eligible.
func approverEligible(ctx context.Context, scim store.SCIMMembershipReader, az *authz.TxAuthorizer, p authz.Proof,
	approvers []store.ApprovalApprover, principal domain.PrincipalID) (bool, error) {
	for _, a := range approvers {
		if a.Kind == store.ApprovalApproverPrincipal && a.SubjectID == string(principal) {
			return true, nil
		}
	}
	account, err := az.AccountByPrincipal(ctx, principal)
	if err != nil {
		if errors.Is(err, domain.ErrNotFound) {
			return false, nil
		}
		return false, err
	}
	for _, a := range approvers {
		if a.Kind != store.ApprovalApproverSCIMGroup {
			continue
		}
		user, err := scim.UserByAccount(ctx, p, a.ScopeBindingID, account.ID)
		if errors.Is(err, domain.ErrNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if !user.Active {
			continue
		}
		members, err := scim.MembershipsForUser(ctx, p, a.ScopeBindingID, user.ID)
		if err != nil {
			return false, err
		}
		for _, m := range members {
			if m.GroupID == a.SubjectID {
				return true, nil
			}
		}
	}
	return false, nil
}

// countEligibleApprovals counts the approve votes cast by principals who are
// STILL eligible approvers, excluding the requester unless the policy permits
// self-approval. Recomputed live so an approver removed after voting no longer
// counts (a rejection would have already resolved the request).
func countEligibleApprovals(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, p authz.Proof,
	scope domain.Scope, approvers []store.ApprovalApprover, req store.ApprovalRequest, policy store.ApprovalPolicy) (int, error) {
	votes, err := r.Approvals().ListVotes(ctx, p, req.ID)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, v := range votes {
		if v.Decision != store.ApprovalDecisionApprove {
			continue
		}
		if v.PrincipalID == req.RequesterPrincipalID && !policy.AllowSelfApproval {
			continue
		}
		eligible, err := approverEligible(ctx, r.SCIM(), az, p, approvers, domain.PrincipalID(v.PrincipalID))
		if err != nil {
			return 0, err
		}
		if !eligible {
			continue
		}
		// Re-authorize the participant at execution time (AC): a voter whose
		// publish authority was revoked after voting no longer counts, exactly
		// as an approver removed from the set does not.
		holds, err := az.CallerHoldsApprovalKeys(ctx, authz.Identity{Principal: domain.PrincipalID(v.PrincipalID)}, scope, req.KeyIDs)
		if err != nil {
			return 0, err
		}
		if holds {
			count++
		}
	}
	return count, nil
}

// --- view builders ---

func policyViewWithMembers(ctx context.Context, r store.Repos, p authz.Proof, policy store.ApprovalPolicy) (ApprovalPolicyView, error) {
	approvers, err := r.Approvals().ListApprovers(ctx, p, policy.ID)
	if err != nil {
		return ApprovalPolicyView{}, err
	}
	bypassers, err := r.Approvals().ListBypassers(ctx, p, policy.ID)
	if err != nil {
		return ApprovalPolicyView{}, err
	}
	view := ApprovalPolicyView{
		ID: policy.ID, EnvironmentID: policy.EnvironmentID, MinApprovals: policy.MinApprovals,
		AllowSelfApproval: policy.AllowSelfApproval, RequestTTLSeconds: policy.RequestTTLSeconds,
		Enabled: policy.Enabled, Version: policy.Version, CreatedAt: policy.CreatedAt, UpdatedAt: policy.UpdatedAt,
	}
	for _, a := range approvers {
		view.Approvers = append(view.Approvers, ApprovalApproverSpec{Kind: string(a.Kind), SubjectID: a.SubjectID, BindingID: a.ScopeBindingID})
	}
	for _, b := range bypassers {
		view.Bypassers = append(view.Bypassers, b.PrincipalID)
	}
	return view, nil
}

func loadPolicyView(ctx context.Context, r store.Repos, p authz.Proof, id string) (ApprovalPolicyView, error) {
	policy, err := r.Approvals().GetPolicy(ctx, p, id)
	if err != nil {
		return ApprovalPolicyView{}, err
	}
	return policyViewWithMembers(ctx, r, p, policy)
}

// requestPreviewDigest rebuilds the request's exact publish selection from the
// requester's current pending state. Voting therefore pins a still-live review,
// not a digest that may already have drifted before the first decision.
func (s *Approvals) requestPreviewDigest(ctx context.Context, r store.Repos, az *authz.TxAuthorizer,
	caller authz.Identity, p authz.Proof, scope domain.Scope, req store.ApprovalRequest) (string, error) {
	selected, byID, err := resolveVersions(ctx, r, p, domain.PrincipalID(req.RequesterPrincipalID), req.VersionIDs)
	if err != nil {
		return "", err
	}
	groups, err := loadGroupMembershipIndex(ctx, r.Catalogue(), p)
	if err != nil {
		return "", err
	}
	selection, closed, err := selectVersions(ctx, r, p, domain.PrincipalID(req.RequesterPrincipalID), selected, byID, groups, func(envID, keyID string) error {
		// Membership can change after the reviewed request was pinned. Prove
		// every current member before reading another owner's pending marker
		// or returning a conflict that names an inaccessible sibling key.
		_, err := az.AuthorizeKey(ctx, caller, authz.OpApprovalVote, domain.Scope{Org: scope.Org, Project: scope.Project, Env: domain.EnvID(envID)}, authz.KeyByID(keyID))
		return err
	})
	if err != nil {
		return "", err
	}
	if !slices.Equal(sortedUnique(closed), sortedUnique(req.ClosedVersionIDs)) || len(selection) != 1 {
		return "", ErrStalePending
	}
	if _, ok := selection[req.EnvironmentID]; !ok {
		return "", ErrStalePending
	}
	token, err := publishPreviewToken(ctx, r, map[string]authz.Proof{req.EnvironmentID: p},
		s.Keyring, az, domain.PrincipalID(req.RequesterPrincipalID), scope, selection)
	if err != nil {
		return "", err
	}
	return approvalPreviewDigest(token), nil
}

func requestViewWithVotes(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, p authz.Proof,
	scope domain.Scope, req store.ApprovalRequest) (ApprovalRequestView, error) {
	votes, err := r.Approvals().ListVotes(ctx, p, req.ID)
	if err != nil {
		return ApprovalRequestView{}, err
	}
	view := requestView(req)
	names := newPrincipalNames()
	view.RequesterName, err = names.get(ctx, az, domain.PrincipalID(req.RequesterPrincipalID))
	if err != nil {
		return ApprovalRequestView{}, err
	}
	for _, v := range votes {
		name, err := names.get(ctx, az, domain.PrincipalID(v.PrincipalID))
		if err != nil {
			return ApprovalRequestView{}, err
		}
		view.Votes = append(view.Votes, ApprovalVoteView{PrincipalID: v.PrincipalID, PrincipalName: name, Decision: string(v.Decision), CreatedAt: v.CreatedAt})
	}
	// Report the same live quorum merge enforces. A recorded vote stops counting
	// when its principal loses approver membership or publish authority.
	if policy, err := r.Approvals().GetPolicy(ctx, p, req.PolicyID); err == nil {
		view.MinApprovals, view.allowSelfApproval = policy.MinApprovals, &policy.AllowSelfApproval
		approvers, err := r.Approvals().ListApprovers(ctx, p, req.PolicyID)
		if err != nil {
			return ApprovalRequestView{}, err
		}
		view.Approvals, err = countEligibleApprovals(ctx, r, az, p, scope, approvers, req, policy)
		if err != nil {
			return ApprovalRequestView{}, err
		}
	} else if !errors.Is(err, domain.ErrNotFound) {
		return ApprovalRequestView{}, err
	}
	return view, nil
}

func requestView(req store.ApprovalRequest) ApprovalRequestView {
	return ApprovalRequestView{
		ID: req.ID, EnvironmentID: req.EnvironmentID, PolicyID: req.PolicyID,
		PolicyVersion: req.PolicyVersion, Requester: req.RequesterPrincipalID,
		ChangeCount: len(req.VersionIDs) + len(req.ClosedVersionIDs), BaseRevision: req.BaseRevision,
		Purpose: req.Purpose, State: string(req.State), InvalidatedCause: req.InvalidatedCause,
		KeyIDs:    slices.Clone(req.KeyIDs),
		CreatedAt: req.CreatedAt, ExpiresAt: req.ExpiresAt, ResolvedAt: req.ResolvedAt,
	}
}

// sortedUnique returns the sorted, de-duplicated set.
func sortedUnique(in []string) []string {
	out := slices.Clone(in)
	slices.Sort(out)
	return slices.Compact(out)
}

// constantTimeEqual compares two digests without leaking length-independent
// timing.
func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// --- the publish gate (called from PublishPlanned) ---

// approvalOutcome is what approvalGate tells PublishPlanned to do. A zero value
// (gated=false) means no policy covers the publish and it proceeds normally.
type approvalOutcome struct {
	gated bool
	// created is non-nil when a request was created; the publish must NOT
	// materialize -- staging a request is the whole of what happened.
	created *store.ApprovalRequest
	// resolveID is set for a merge or bypass: after a successful materialize,
	// PublishPlanned flips this request to merged/bypassed and emits its event.
	resolveID     string
	bypass        bool
	reason        string
	previewDigest string
	coveredEnv    string
	approvals     int
	// refusal is set when a merge or bypass found the request stale and
	// committed its invalidation: PublishPlanned commits the transaction (so
	// the invalidation persists) and then returns this error.
	refusal error
}

// approvalGate is the live conjunct the permission-model amendment adds to
// publish: where a policy covers the addressed environment, a bare publish is
// refused, a named request is merged only if approved, and an emergency bypass
// is admitted only for a named bypasser with a reauthenticated reason. It runs
// inside the publish transaction on the publish proof, so approval is never a
// second mutation path.
func approvalGate(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, auth *Auth, keyring *crypto.Keyring,
	caller authz.Identity, scope domain.Scope, request PublishRequest, loadedReq *store.ApprovalRequest,
	selection map[string][]pendingApply, closed []string, proofs map[string]authz.Proof, now time.Time) (approvalOutcome, error) {
	// Find the covering policy. A gated publish must address exactly one
	// environment, so any covered environment in a multi-environment selection
	// is refused rather than partially gated.
	var coveredEnv string
	var policy store.ApprovalPolicy
	for envID, p := range proofs {
		pol, ok, err := r.Approvals().CoveringPolicy(ctx, p, envID)
		if err != nil {
			return approvalOutcome{}, err
		}
		if ok {
			coveredEnv = envID
			policy = pol
			break
		}
	}
	if coveredEnv == "" {
		// No policy covers the addressed environment. A bare publish proceeds;
		// but a merge or bypass that named a request whose policy has since been
		// deleted or disabled must NOT fall through to a normal publish — that
		// would commit the reviewed change with no live policy behind it. Fail
		// closed by invalidating the request.
		if loadedReq != nil && isActiveRequest(loadedReq.State) {
			gp, ok := proofs[loadedReq.EnvironmentID]
			if !ok {
				return approvalOutcome{}, fmt.Errorf("%w: the request environment is not in this publish", domain.ErrConflict)
			}
			if err := commitInvalidation(ctx, r, gp, caller.Principal, *loadedReq, "policy_changed", now); err != nil {
				return approvalOutcome{}, err
			}
			return approvalOutcome{gated: true, coveredEnv: loadedReq.EnvironmentID, refusal: staleRefusal("policy_changed")}, nil
		}
		return approvalOutcome{}, nil
	}
	if len(selection) > 1 {
		return approvalOutcome{}, errMultiEnvFor(domain.EnvID(coveredEnv))
	}
	p := proofs[coveredEnv]
	keyIDs := selectionKeyIDs(selection[coveredEnv])
	token, err := publishPreviewToken(ctx, r, proofs, keyring, az, caller.Principal, scope, selection)
	if err != nil {
		return approvalOutcome{}, err
	}
	digest := approvalPreviewDigest(token)

	switch {
	case request.Bypass != nil:
		return approvalBypassGate(ctx, r, az, auth, p, caller, policy, loadedReq, request, coveredEnv, keyIDs, digest, now)
	case request.ApprovalRequestID != "":
		return approvalMergeGate(ctx, r, az, p, scope, caller, policy, loadedReq, coveredEnv, digest, now)
	default:
		return approvalCreateGate(ctx, r, p, keyring, caller, policy, request, coveredEnv, keyIDs, digest, selection, closed, now)
	}
}

func approvalCreateGate(ctx context.Context, r store.Repos, p authz.Proof, _ *crypto.Keyring,
	caller authz.Identity, policy store.ApprovalPolicy, request PublishRequest, coveredEnv string,
	keyIDs []string, digest string, selection map[string][]pendingApply, closed []string, now time.Time) (approvalOutcome, error) {
	purpose, err := sanitizePurpose(request.Purpose)
	if err != nil {
		return approvalOutcome{}, err
	}
	base, err := currentRevision(ctx, r, p)
	if err != nil {
		return approvalOutcome{}, err
	}
	id, err := newID("areq")
	if err != nil {
		return approvalOutcome{}, err
	}
	req := store.NewApprovalRequest{
		ID: id, EnvironmentID: coveredEnv, PolicyID: policy.ID, PolicyVersion: policy.Version,
		RequesterPrincipalID: string(caller.Principal),
		VersionIDs:           sortedUnique(request.VersionIDs),
		ClosedVersionIDs:     sortedUnique(closed),
		KeyIDs:               keyIDs,
		PreviewTokenDigest:   digest, BaseRevision: base, Purpose: purpose,
		CreatedAt: now, ExpiresAt: now.Add(time.Duration(policy.RequestTTLSeconds) * time.Second),
	}
	if err := r.Approvals().InsertRequest(ctx, p, req); err != nil {
		return approvalOutcome{}, err
	}
	ev, err := domainEvent(ctx, audit.EventApprovalRequested, caller.Principal,
		audit.Object{Type: "approval-request", ID: id}, audit.Payload{
			"policy_id": policy.ID, "policy_version": policy.Version,
			"change_count":  len(req.VersionIDs) + len(req.ClosedVersionIDs),
			"base_revision": base, "preview_digest": digest,
		})
	if err != nil {
		return approvalOutcome{}, err
	}
	if err := r.Audit().InsertTenant(ctx, p, ev); err != nil {
		return approvalOutcome{}, err
	}
	stored := store.ApprovalRequest{
		ID: id, EnvironmentID: coveredEnv, PolicyID: policy.ID, PolicyVersion: policy.Version,
		RequesterPrincipalID: string(caller.Principal), VersionIDs: req.VersionIDs,
		ClosedVersionIDs: req.ClosedVersionIDs, KeyIDs: keyIDs, PreviewTokenDigest: digest,
		BaseRevision: base, Purpose: purpose, State: store.ApprovalStateOpen,
		CreatedAt: now, ExpiresAt: req.ExpiresAt,
	}
	return approvalOutcome{gated: true, created: &stored, coveredEnv: coveredEnv}, nil
}

func approvalMergeGate(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, p authz.Proof, scope domain.Scope, caller authz.Identity,
	policy store.ApprovalPolicy, req *store.ApprovalRequest, coveredEnv, digest string, now time.Time) (approvalOutcome, error) {
	if req == nil {
		return approvalOutcome{}, fmt.Errorf("%w: no approval request was loaded to merge", domain.ErrInvalid)
	}
	if req.EnvironmentID != coveredEnv {
		return approvalOutcome{}, fmt.Errorf("%w: the request does not belong to this environment", domain.ErrConflict)
	}
	if req.State != store.ApprovalStateOpen && req.State != store.ApprovalStateApproved {
		return approvalOutcome{}, errRequestResolved(req.State)
	}
	if !now.Before(req.ExpiresAt) {
		return approvalOutcome{}, errRequestExpired()
	}
	// The merger must be the proposer: publish materializes the caller's OWN
	// drafts, so only the requester can commit the reviewed set.
	if caller.Principal != domain.PrincipalID(req.RequesterPrincipalID) {
		return approvalOutcome{}, fmt.Errorf("%w: only the proposer may merge their reviewed change", domain.ErrUnauthorized)
	}
	if policy.ID != req.PolicyID || policy.Version != req.PolicyVersion {
		if err := commitInvalidation(ctx, r, p, caller.Principal, *req, "policy_changed", now); err != nil {
			return approvalOutcome{}, err
		}
		return approvalOutcome{gated: true, coveredEnv: coveredEnv, refusal: staleRefusal("policy_changed")}, nil
	}
	if !constantTimeEqual(digest, req.PreviewTokenDigest) {
		cause := driftCause(ctx, r, p, *req)
		if err := commitInvalidation(ctx, r, p, caller.Principal, *req, cause, now); err != nil {
			return approvalOutcome{}, err
		}
		return approvalOutcome{gated: true, coveredEnv: coveredEnv, refusal: staleRefusal(cause)}, nil
	}
	approvers, err := r.Approvals().ListApprovers(ctx, p, req.PolicyID)
	if err != nil {
		return approvalOutcome{}, err
	}
	approvals, err := countEligibleApprovals(ctx, r, az, p, scope, approvers, *req, policy)
	if err != nil {
		return approvalOutcome{}, err
	}
	if approvals < policy.MinApprovals {
		if req.State == store.ApprovalStateApproved {
			const cause = "approver_removed"
			if err := commitInvalidation(ctx, r, p, caller.Principal, *req, cause, now); err != nil {
				return approvalOutcome{}, err
			}
			return approvalOutcome{gated: true, coveredEnv: coveredEnv, refusal: staleRefusal(cause)}, nil
		}
		return approvalOutcome{}, ErrApprovalNotSatisfied
	}
	return approvalOutcome{gated: true, resolveID: req.ID, previewDigest: digest, coveredEnv: coveredEnv, approvals: approvals}, nil
}

func approvalBypassGate(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, auth *Auth, p authz.Proof, caller authz.Identity,
	policy store.ApprovalPolicy, req *store.ApprovalRequest, request PublishRequest, coveredEnv string,
	keyIDs []string, digest string, now time.Time) (approvalOutcome, error) {
	if req == nil {
		return approvalOutcome{}, fmt.Errorf("%w: emergency bypass names an existing request", domain.ErrInvalid)
	}
	// Bypass is a human, interactive ceremony: a machine identity has no second
	// factor to re-present and cannot bypass.
	if skipsCeremony(caller) {
		return approvalOutcome{}, fmt.Errorf("%w: emergency bypass requires an interactive reauthenticated session", domain.ErrUnauthorized)
	}
	if req.EnvironmentID != coveredEnv {
		return approvalOutcome{}, fmt.Errorf("%w: the request does not belong to this environment", domain.ErrConflict)
	}
	if req.State != store.ApprovalStateOpen && req.State != store.ApprovalStateApproved {
		return approvalOutcome{}, errRequestResolved(req.State)
	}
	if !now.Before(req.ExpiresAt) {
		return approvalOutcome{}, errRequestExpired()
	}
	if caller.Principal != domain.PrincipalID(req.RequesterPrincipalID) {
		return approvalOutcome{}, fmt.Errorf("%w: only the proposer may commit their own change set", domain.ErrUnauthorized)
	}
	if policy.ID != req.PolicyID || policy.Version != req.PolicyVersion {
		if err := commitInvalidation(ctx, r, p, caller.Principal, *req, "policy_changed", now); err != nil {
			return approvalOutcome{}, err
		}
		return approvalOutcome{gated: true, coveredEnv: coveredEnv, refusal: staleRefusal("policy_changed")}, nil
	}
	if !constantTimeEqual(digest, req.PreviewTokenDigest) {
		cause := driftCause(ctx, r, p, *req)
		if err := commitInvalidation(ctx, r, p, caller.Principal, *req, cause, now); err != nil {
			return approvalOutcome{}, err
		}
		return approvalOutcome{gated: true, coveredEnv: coveredEnv, refusal: staleRefusal(cause)}, nil
	}
	isBypasser, err := r.Approvals().IsBypasser(ctx, p, policy.ID, string(caller.Principal))
	if err != nil {
		return approvalOutcome{}, err
	}
	if !isBypasser {
		return approvalOutcome{}, fmt.Errorf("%w: not a named emergency bypasser of this policy", domain.ErrUnauthorized)
	}
	reason := audit.SanitizeFreeText(request.Bypass.Reason)
	if reason == "" {
		return approvalOutcome{}, fmt.Errorf("%w: emergency bypass requires a reason", domain.ErrInvalid)
	}
	if len(reason) > 512 {
		return approvalOutcome{}, fmt.Errorf("%w: the bypass reason is too long", domain.ErrInvalid)
	}
	intent, err := NewBypassReauthIntent(coveredEnv, keyIDs)
	if err != nil {
		return approvalOutcome{}, err
	}
	if err := requireCeremony(ctx, auth, az, caller, intent); err != nil {
		return approvalOutcome{}, err
	}
	return approvalOutcome{gated: true, resolveID: req.ID, bypass: true, reason: reason, previewDigest: digest, coveredEnv: coveredEnv}, nil
}

// resolveApprovalAfterPublish flips a merged or bypassed request to its
// terminal state and emits its event, AFTER the materialize has committed the
// revision. Called only when approvalOutcome.resolveID is set.
func resolveApprovalAfterPublish(ctx context.Context, r store.Repos, p authz.Proof, principal domain.PrincipalID,
	outcome approvalOutcome, revision int64, now time.Time) error {
	if outcome.bypass {
		if _, err := r.Approvals().UpdateRequestState(ctx, p, outcome.resolveID, store.ApprovalStateBypassed, "", &now); err != nil {
			return err
		}
		ev, err := domainEvent(ctx, audit.EventApprovalBypassed, principal,
			audit.Object{Type: "approval-request", ID: outcome.resolveID}, audit.Payload{
				"reason": outcome.reason, "revision": revision, "preview_digest": outcome.previewDigest,
			})
		if err != nil {
			return err
		}
		return r.Audit().InsertTenant(ctx, p, ev)
	}
	if _, err := r.Approvals().UpdateRequestState(ctx, p, outcome.resolveID, store.ApprovalStateMerged, "", &now); err != nil {
		return err
	}
	ev, err := domainEvent(ctx, audit.EventApprovalMerged, principal,
		audit.Object{Type: "approval-request", ID: outcome.resolveID}, audit.Payload{
			"revision": revision, "approvals": outcome.approvals, "preview_digest": outcome.previewDigest,
		})
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, p, ev)
}

// driftCause distinguishes an environment that advanced from a draft that was
// edited, for the invalidation cause. The base moving is the checkable one; a
// digest mismatch with an unchanged base means the drafts themselves changed.
func driftCause(ctx context.Context, r store.Repos, p authz.Proof, req store.ApprovalRequest) string {
	base, err := currentRevision(ctx, r, p)
	if err == nil && base != req.BaseRevision {
		return "env_advanced"
	}
	return "draft_edited"
}

func selectionKeyIDs(applies []pendingApply) []string {
	ids := make([]string, 0, len(applies))
	for _, a := range applies {
		ids = append(ids, a.keyID)
	}
	return sortedUnique(ids)
}

// sanitizePurpose bounds and cleans the requester's free-text purpose.
func sanitizePurpose(raw string) (string, error) {
	purpose := audit.SanitizeFreeText(raw)
	if len(purpose) > maxApprovalPurposeBytes {
		return "", fmt.Errorf("%w: the change purpose is too long", domain.ErrInvalid)
	}
	return purpose, nil
}

// authorizeApprovalKeys bounds decisions to every pinned key before policy,
// vote or ceremony detail is exposed. The first-key proof is only admission.
func authorizeApprovalKeys(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, scope domain.Scope, ids []string) error {
	if len(ids) == 0 {
		return domain.ErrNotFound
	}
	for i, id := range ids {
		if id == "" || slices.Contains(ids[:i], id) {
			return domain.ErrNotFound
		}
		if _, err := az.AuthorizeKey(ctx, caller, authz.OpApprovalVote, scope, authz.KeyByID(id)); err != nil {
			return err
		}
	}
	return nil
}
