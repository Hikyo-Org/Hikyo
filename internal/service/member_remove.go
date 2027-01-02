package service

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Removing a member from an org (#1832): everything one principal holds there,
// revoked in one transaction or not at all.

var (
	// ErrNoSuchMember answers a principal who holds nothing in the org, whether
	// or not they exist elsewhere.
	ErrNoSuchMember = fmt.Errorf("%w: service: no such member", domain.ErrNotFound)
	// ErrMemberTemporaryAccess refuses a removal that includes temporary access
	// the caller could not revoke on its own.
	ErrMemberTemporaryAccess = fmt.Errorf("%w: service: the member holds temporary access the caller cannot revoke", domain.ErrConflict)
)

// RemovedMember counts what one removal revoked and locates the personal values
// it left in place. They are suspended with the person's access and deleted by
// the retention sweep, or sooner by an administrator (personal-values ADR,
// Offboarding).
type RemovedMember struct {
	Grants               int
	Rules                int
	TemporaryAccess      int
	DeveloperCredentials int
	PersonalValues       []store.PersonalLocation
}

// removableGrant is one grant row in the org with the origins holding it and
// the proof its revocation is recorded under.
type removableGrant struct {
	authz.GrantRow
	origins []authz.Origin
	level   domain.Level
	proof   authz.Proof
}

// RemoveMember revokes every grant, access rule, temporary access and developer
// credential target holds in org, closes their open access requests, withdraws
// their pending email invitations to it, and settles their sessions
// (settleAccessChange) when any of that authority was revoked. Grants, rules and
// temporary access are authorized under the operations that revoke them alone, so
// nobody removes a member whose authority they could not revoke by hand. Developer
// credentials need no authority of their own: removal ends every delegation of the
// person in the org, also one that authority from instance scope would keep alive.
// Cancelling an open request does not, so a removal that finds only requests leaves
// sessions and developer credentials alone. Each revoked grant, rule, temporary
// access and developer credential and each cancelled request is recorded as its own
// event. A grant held by SCIM or a
// lockout retention, or the org's last manage-members grant, refuses the whole
// removal. Grants in other orgs and at instance scope are untouched.
//
// Everything is authorized before the first write: removing yourself deletes
// the grants the later checks would read.
func (s *Grants) RemoveMember(ctx context.Context, actor Actor, org domain.OrgID, target domain.PrincipalID) (RemovedMember, error) {
	now := s.now()
	return tx.WriteResult(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) (RemovedMember, error) {
		var out RemovedMember
		scope := domain.Scope{Org: org}
		caller, p, err := authorize(ctx, az, actor, authz.OpMemberRemoveOrg, scope, now)
		if err != nil {
			return out, err
		}
		// The answer locates personal values, which no workspace session may
		// learn: its bearer is extractable by the viewing page (personal-values
		// ADR, Who can do what).
		if caller.Artifact == authz.WorkspaceArtifact {
			return out, domain.ErrNotFound
		}
		grants, err := s.lockRemovableGrants(ctx, az, caller, p, org, target)
		if err != nil {
			return out, err
		}
		type heldRule struct {
			stored authz.StoredRule
			proof  authz.Proof
		}
		var rules []heldRule
		lines, err := az.RuleLinesInOrg(ctx, org)
		if err != nil {
			return out, err
		}
		for _, line := range lines {
			if line.Principal != target {
				continue
			}
			stored, _, proof, err := prepareRuleRevoke(ctx, az, actor, org, line.ID, now)
			if err != nil {
				return out, err
			}
			rules = append(rules, heldRule{stored, proof})
		}
		requests, err := authorizeRequestRemoval(ctx, r, az, caller, p, org, target, now)
		if err != nil {
			return out, err
		}
		if len(grants)+len(rules)+len(requests) == 0 {
			return out, ErrNoSuchMember
		}
		if out.PersonalValues, err = readPersonalLocations(ctx, r, az, caller, p, org, target); err != nil {
			return out, err
		}

		for _, g := range grants {
			if err := removeGrant(ctx, r, az, caller.Principal, target, g); err != nil {
				return out, err
			}
		}
		for _, rule := range rules {
			if err := dropRule(ctx, r, az, rule.proof, caller, rule.stored, "revoked"); err != nil {
				return out, err
			}
		}
		for _, req := range requests {
			if err := endAccessRequest(ctx, r, az, caller.Principal, target, req, now); err != nil {
				return out, err
			}
			if req.State == store.AccessStateGranted {
				out.TemporaryAccess++
			}
		}
		// A pending email invitation would give access back. It stays listed and no event
		// names it: either would show which account an address belongs to.
		if err := az.UnbindOrgEmailInvitationsForPrincipal(ctx, org, target); err != nil {
			return out, err
		}
		out.Grants, out.Rules = len(grants), len(rules)
		if out.Grants+out.Rules+out.TemporaryAccess == 0 {
			return out, nil // only open requests: no authority changed
		}
		credentials, err := az.RevokeDeveloperCredentials(ctx, target, scope, "", now)
		if err != nil {
			return out, err
		}
		events := make([]audit.Event, 0, len(credentials))
		for _, credential := range credentials {
			ev, err := developerRevocationEvent(ctx, caller.Principal, credential, "member-removed")
			if err != nil {
				return out, err
			}
			events = append(events, ev)
		}
		if err := r.Audit().InsertTenant(ctx, p, events...); err != nil {
			return out, err
		}
		out.DeveloperCredentials = len(credentials)
		return out, settleAccessChange(ctx, az, caller, target, org)
	})
}

// lockRemovableGrants locks the target, with the org's member managers when the
// target is one, and returns the target's grants in the org, each authorized
// for revocation.
func (s *Grants) lockRemovableGrants(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, p authz.Proof, org domain.OrgID, target domain.PrincipalID) ([]removableGrant, error) {
	rows, err := az.GrantRowsForPrincipalInOrg(ctx, target, org)
	if err != nil {
		return nil, err
	}
	// Instance-scope rows are not the org's to revoke.
	rows = slices.DeleteFunc(rows, func(row authz.GrantRow) bool { return row.Grant.Scope.Org != org })
	manager := slices.ContainsFunc(rows, func(row authz.GrantRow) bool {
		return row.Grant.Capability == domain.CapManageMembers && row.Grant.Scope == domain.Scope{Org: org}
	})
	if err := lockForRevoke(ctx, az, target, manager, org); errors.Is(err, domain.ErrNotFound) {
		return nil, ErrNoSuchMember
	} else if err != nil {
		return nil, err
	}

	originRows, err := az.GrantOriginsForPrincipal(ctx, target)
	if err != nil {
		return nil, err
	}
	origins := map[string][]authz.Origin{}
	for _, o := range originRows {
		origins[o.ID] = append(origins[o.ID], o.Origin)
	}
	proofs := map[domain.Scope]authz.Proof{{Org: org}: p}
	out := make([]removableGrant, 0, len(rows))
	for _, row := range rows {
		g := removableGrant{GrantRow: row, origins: origins[row.ID]}
		if len(g.origins) == 0 || slices.ContainsFunc(g.origins, func(o authz.Origin) bool { return !domain.IsMintableOrigin(o.Kind) }) {
			return nil, removalRefusal(systemOriginRefusal(g.origins), row.Grant)
		}
		ops, level, err := opsFor(row.Grant.Scope)
		if err != nil {
			return nil, err
		}
		g.level = level
		if g.proof = proofs[row.Grant.Scope]; g.proof == nil {
			if g.proof, err = az.Authorize(ctx, caller, ops.revoke, row.Grant.Scope); err != nil {
				return nil, err
			}
			proofs[row.Grant.Scope] = g.proof
		}
		out = append(out, g)
	}
	if manager {
		if err := s.checkLockout(ctx, az, GrantSpec{Target: target, Capability: domain.CapManageMembers, Scope: domain.Scope{Org: org}}); errors.Is(err, ErrLastMemberManager) {
			return nil, &detailErr{err: err, detail: "this is the last member who can manage members of the organisation; give manage-members to someone else first. Nothing was changed."}
		} else if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// lockForRevoke locks the target and, when the revocation takes manage-members
// from it at org scope (instance scope: no org), every other holder. One sorted
// pass, so two revocations of the last two managers cannot deadlock;
// lockTargetAndManagers explains why reading before the lock is safe. Only a
// missing target is domain.ErrNotFound.
func lockForRevoke(ctx context.Context, az *authz.TxAuthorizer, target domain.PrincipalID, manager bool, org domain.OrgID) error {
	lock := []domain.PrincipalID{target}
	if manager {
		holders, err := az.ManageMembersHolders(ctx, string(org))
		if err != nil {
			return err
		}
		lock = append(lock, holders...)
	}
	slices.Sort(lock)
	for _, id := range slices.Compact(lock) {
		if err := az.LockTargetPrincipal(ctx, id); err != nil && (id == target || !errors.Is(err, domain.ErrNotFound)) {
			return err
		}
	}
	return nil
}

// removalRefusal says which grant stopped the removal and which lever releases
// it. The caller may already list every grant in the org.
func removalRefusal(err error, grant domain.Grant) error {
	var lever string
	switch {
	case errors.Is(err, ErrSCIMOriginOnly):
		lever = "is held by SCIM provisioning; remove the person from the group at the identity provider, or change the group mapping, first"
	case errors.Is(err, ErrLockoutRetained):
		lever = "is retained as the organisation's last manage-members grant; give manage-members to someone else first"
	case errors.Is(err, ErrStructuralGrant):
		lever = "belongs to a SCIM connection; delete the connection instead"
	default:
		// A row with no origin at all breaks the store's own invariant.
		return fmt.Errorf("service: grant %s at %s has no origin", grant.Capability, renderScope(grant.Scope))
	}
	return &detailErr{err: err, detail: fmt.Sprintf("the grant %s at %s %s. Nothing was changed.", grant.Capability, renderScope(grant.Scope), lever)}
}

// removeGrant releases every origin of one grant, deletes the row and records it
// as the revocation it is.
func removeGrant(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, actor, target domain.PrincipalID, g removableGrant) error {
	var kinds []string
	for _, o := range g.origins {
		ok, err := az.ReleaseGrantOrigin(ctx, g.ID, target, o)
		if err != nil {
			return err
		}
		if ok {
			kinds = append(kinds, string(o.Kind))
		}
	}
	slices.Sort(kinds)
	deleted, err := az.DeleteGrantRow(ctx, g.ID, target)
	if err != nil {
		return err
	}
	if !deleted {
		return fmt.Errorf("%w: the member's access changed during the removal", domain.ErrConflict)
	}
	spec := GrantSpec{Target: target, Capability: g.Grant.Capability, Scope: g.Grant.Scope}
	return insertGrantEvent(ctx, r, g.proof, actor, g.level, grantEventInput{
		typ:     audit.EventGrantRevoked,
		object:  audit.Object{Type: "grant", ID: g.ID},
		payload: revokePayload(spec, actor, slices.Compact(kinds), 0, audit.EventGrantRevoked),
	})
}

// removableRequest is one live access request and the proof that ends it.
type removableRequest struct {
	store.ActiveAccessRequest
	proof authz.Proof
}

// authorizeRequestRemoval finds the target's temporary access and open requests
// in the org and authorizes ending each. An open request is closed too: approved
// later, it would give access back to someone who was removed.
func authorizeRequestRemoval(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, p authz.Proof, org domain.OrgID, target domain.PrincipalID, now time.Time) ([]removableRequest, error) {
	active, err := r.Access().ActiveRequestsInOrg(ctx, p, string(target))
	if err != nil {
		return nil, err
	}
	out := make([]removableRequest, 0, len(active))
	for _, req := range active {
		op := authz.OpMemberCancelAccessRequest
		if req.State == store.AccessStateGranted {
			if accessExpired(req, now) {
				continue // already inert; the expiry sweep records its end
			}
			op = authz.OpAccessRevoke
		}
		proof, err := az.Authorize(ctx, caller, op, domain.Scope{Org: org, Project: domain.ProjectID(req.ProjectID), Env: domain.EnvID(req.EnvironmentID)})
		if op == authz.OpAccessRevoke && errors.Is(err, domain.ErrNotFound) {
			return nil, &detailErr{err: ErrMemberTemporaryAccess, detail: "this member also has temporary access in an environment you cannot read; ask someone who can read it to revoke that access first, or get read there. Nothing was changed."}
		}
		if err != nil {
			return nil, err
		}
		out = append(out, removableRequest{req, proof})
	}
	return out, nil
}

// accessExpired reports temporary access that is past its end.
func accessExpired(req store.ActiveAccessRequest, now time.Time) bool {
	return req.State == store.AccessStateGranted && req.ExpiresAt != nil && !now.Before(*req.ExpiresAt)
}

// endAccessRequest revokes granted access or cancels an open request.
func endAccessRequest(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, actor, target domain.PrincipalID, req removableRequest, now time.Time) error {
	to, typ, payload := store.AccessStateCancelled, audit.EventAccessCancelled, audit.Payload{"target_principal": string(target)}
	if req.State == store.AccessStateGranted {
		released, err := az.DeleteAccessGrantsForRequest(ctx, target, req.ID)
		if err != nil {
			return err
		}
		to, typ = store.AccessStateRevoked, audit.EventAccessRevoked
		payload = audit.Payload{
			"target_principal": string(target), "capabilities": req.Capabilities,
			"released_rows": released, "self_revoked": actor == target,
		}
	}
	moved, err := r.Access().ResolveRequest(ctx, req.proof, store.AccessResolution{
		ID: req.ID, From: req.State, To: to, ResolvedBy: string(actor), ResolvedAt: now,
	})
	if err != nil {
		return err
	}
	if !moved {
		return fmt.Errorf("%w: the request was resolved concurrently", domain.ErrConflict)
	}
	ev, err := domainEvent(ctx, typ, actor, audit.Object{Type: "access-request", ID: req.ID}, payload)
	if err != nil {
		return err
	}
	return r.Audit().InsertTenant(ctx, req.proof, ev)
}

// readPersonalLocations lists the personal values the target leaves behind, by
// name and place. Each is a holder read of that key, authorized and recorded as
// one: who holds a value is something a member manager may already see, its
// contents are not.
func readPersonalLocations(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, p authz.Proof, org domain.OrgID, target domain.PrincipalID) ([]store.PersonalLocation, error) {
	held, err := r.PersonalReport().HeldInOrg(ctx, p, string(target))
	if err != nil {
		return nil, err
	}
	proofs := map[string]authz.Proof{}
	events := map[string][]audit.Event{}
	var environments []string
	for _, v := range held {
		if proofs[v.EnvironmentID] == nil {
			proof, err := az.Authorize(ctx, caller, authz.OpPersonalValueMembers,
				domain.Scope{Org: org, Project: domain.ProjectID(v.ProjectID), Env: domain.EnvID(v.EnvironmentID)})
			if err != nil {
				return nil, err
			}
			proofs[v.EnvironmentID] = proof
			environments = append(environments, v.EnvironmentID)
		}
		ev, err := domainEvent(ctx, audit.EventPersonalValueHoldersRead, caller.Principal, audit.Object{Type: "key", ID: v.KeyID},
			audit.Payload{"key_id": v.KeyID, "name": audit.SanitizeFreeText(v.KeyName), "count": 1})
		if err != nil {
			return nil, err
		}
		events[v.EnvironmentID] = append(events[v.EnvironmentID], ev)
	}
	for _, env := range environments {
		if err := r.Audit().InsertTenant(ctx, proofs[env], events[env]...); err != nil {
			return nil, err
		}
	}
	return held, nil
}
