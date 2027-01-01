package service

import (
	"context"
	"errors"
	"fmt"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// The tenant owner functions (#1039 S3). Each resolves the object in its own
// read, calls the existing service as the acting operator (so the owner's
// capability, audit event and retry behavior apply unchanged), then reads the
// object again. A service that answers not found is read again, since the
// object may already be gone, which is the target state.

// errPlacementGone is an owner service's re-read at a scope that no longer
// resolves: nothing was authorized, so it says nothing about the object. The
// owner settles it under its own authority (goneFromInstance).
var errPlacementGone = fmt.Errorf("%w: the placement no longer resolves", domain.ErrNotFound)

// tenantPreflight is what tenantScope found at the item's placement.
type tenantPreflight int

const (
	// tenantLive: the placement resolves and the caller holds the owner's capability.
	tenantLive tenantPreflight = iota
	// tenantBlocked: the placement resolves and the caller lacks the capability.
	tenantBlocked
	// tenantGone: the placement no longer resolves, so it holds nothing and the
	// item is settled by settleGone.
	tenantGone
)

// tenantScope parses an item's scope, authorizes the incident again and rejects
// an item outside the incident's org. It also probes the owner's own capability,
// so an operator without it gets blocked whatever way the owner's service words
// its refusal. The capability is probed only at a placement that resolves: one
// that does not reads as not held, which is not a lost grant, so it is reported
// as gone instead. The owner services open their own transactions and cannot join
// this one: the incident binding is checked here, the owner's authorization again
// inside the service, and a ledger row that moved or closed meanwhile is stale at
// the ledger's transition.
func (o *incidentOwners) tenantScope(ctx context.Context, actor Actor, item authz.IncidentItem, kind string, op authz.Operation) (scope domain.Scope, pre tenantPreflight, err error) {
	if item.ObjectKind != kind {
		return domain.Scope{}, tenantLive, domain.ErrInvalid
	}
	scope, err = parseIncidentScope(item.Scope)
	if err != nil {
		return domain.Scope{}, tenantLive, err
	}
	err = tx.Write(ctx, o.s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		caller, inc, err := o.s.incidentByID(ctx, az, actor, item.IncidentID, o.s.now())
		if err != nil {
			return err
		}
		if inc.Status != domain.IncidentOpen {
			return fmt.Errorf("%w: incident is closed", domain.ErrConflict)
		}
		if inc.OrgID != "" && scope.Org != inc.OrgID {
			return domain.ErrNotFound
		}
		pre = tenantLive
		if _, err := az.ResolveChain(ctx, scope); errors.Is(err, domain.ErrNotFound) {
			pre = tenantGone
			return nil
		} else if err != nil {
			return err
		}
		holds, err := az.CallerHolds(ctx, caller, op, scope)
		if err == nil && !holds {
			pre = tenantBlocked
		}
		return err
	})
	return scope, pre, err
}

// instanceProbe reports whether an object exists anywhere in the instance. It
// runs in the probe's own read after the incident operation incidentAbsence
// picks (the proof): the instance operation at an org that no longer resolves,
// the org operation otherwise.
type instanceProbe func(context.Context, store.ReadRepos, *authz.TxAuthorizer, authz.Proof) (bool, error)

// settleGone settles an item whose placement no longer resolves, found so by the
// preflight. The placement holds nothing, so the item is settled as for an object
// absent from a placement that still resolves (goneFromInstance): gone from the
// instance is confirmed, and held anywhere else stays unconfirmed (not found). A
// refusal of the operation the check takes (absenceAuthorizer) is blocked.
func (o *incidentOwners) settleGone(ctx context.Context, actor Actor, org domain.OrgID, exists instanceProbe) (IncidentOwnerResult, error) {
	err := o.goneFromInstance(ctx, actor, org, exists)
	if res, ok := ownerRefused(err); ok {
		return res, nil
	}
	return confirm(err == nil), err
}

// ownerRefused maps an owner service's refusal for want of its capability to a
// blocked item. Every other error leaves the item unknown.
func ownerRefused(err error) (IncidentOwnerResult, bool) {
	if errors.Is(err, domain.ErrUnauthorized) {
		return OwnerBlocked, true
	}
	return OwnerUnconfirmed, false
}

// machineCredentialRevoke revokes one service-account credential. The item names
// the credential; the service account is found by reading the project's.
func (o *incidentOwners) machineCredentialRevoke(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	return o.machineCredential(ctx, actor, item, true)
}

// replacementGone never revokes: it confirms a responder's replacement only once
// the credential is no longer live, so that one revoked by hand settles. Until then
// a person attests it, which a blocked item would not allow.
func (o *incidentOwners) replacementGone(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	res, err := o.machineCredential(ctx, actor, item, false)
	if res == OwnerBlocked {
		res = OwnerUnconfirmed
	}
	return res, err
}

func (o *incidentOwners) machineCredential(ctx context.Context, actor Actor, item authz.IncidentItem, revoke bool) (IncidentOwnerResult, error) {
	scope, pre, err := o.tenantScope(ctx, actor, item, domain.ObjectKindMachineCredential, authz.OpCredentialRevoke)
	if err != nil {
		return OwnerUnconfirmed, err
	}
	if pre == tenantBlocked {
		return OwnerBlocked, nil
	}
	if scope.Project == "" {
		return OwnerUnconfirmed, domain.ErrInvalid
	}
	if pre == tenantGone {
		return o.settleGone(ctx, actor, scope.Org, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer, _ authz.Proof) (bool, error) {
			return az.MachineCredentialExistsInInstance(ctx, item.ObjectID)
		})
	}
	saID, live, err := o.machineCredentialState(ctx, actor, scope, item.ObjectID)
	if err != nil {
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	if saID == "" {
		return OwnerConfirmed, nil
	}
	if live && !revoke {
		return OwnerUnconfirmed, nil
	}
	if live {
		// The revoke masks a lost grant as not found, so its not found is settled by
		// the confirming read, which takes the revoke's own operation.
		if err := o.svc.Identities.RevokeCredential(ctx, actor, scope, saID, item.ObjectID); err != nil && !errors.Is(err, domain.ErrNotFound) {
			if res, ok := ownerRefused(err); ok {
				return res, nil
			}
			return OwnerUnconfirmed, err
		}
	}
	_, live, err = o.machineCredentialState(ctx, actor, scope, item.ObjectID)
	if res, ok := ownerRefused(err); ok {
		return res, nil
	}
	return confirm(err == nil && !live), err
}

// machineCredentialState finds the credential's service account in the project
// and whether the credential is still live. An empty account id means no service
// account of the instance holds it; one held anywhere else (another project, or
// another org) is ErrNotFound. The reads run under the incident operation the
// deleted-org rule picks (authorizeAbsence). At a project that still resolves the
// revoke's own operation is authorized first, so a lost revoke grant is
// ErrUnauthorized (blocked), never a credential read as gone. A project or org
// deleted since the preflight holds no credential, so only the instance-wide
// check settles the item, and the revoke is not authorized at a scope that no
// longer exists.
func (o *incidentOwners) machineCredentialState(ctx context.Context, actor Actor, scope domain.Scope, id string) (saID string, live bool, err error) {
	err = tx.Read(ctx, o.s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		saID, live = "", false
		if err := o.authorizeAbsence(ctx, az, actor, scope.Org); err != nil {
			return err
		}
		absent := func() error { return machineCredentialAbsent(ctx, az, id) }
		if _, err := az.ResolveChain(ctx, scope); errors.Is(err, domain.ErrNotFound) {
			return absent()
		} else if err != nil {
			return err
		}
		if _, err := o.authorizeOwnerOp(ctx, az, actor, authz.OpCredentialRevoke, scope); err != nil {
			return err
		}
		epoch, err := az.CredentialEpoch(ctx)
		if err != nil {
			return err
		}
		c, err := az.MachineCredentialInProject(ctx, scope, id)
		if errors.Is(err, domain.ErrNotFound) {
			return absent()
		}
		if err != nil {
			return err
		}
		saID, live = c.ServiceAccountID, c.Live(o.s.now(), epoch)
		return nil
	})
	return saID, live, err
}

// machineCredentialAbsent settles a credential absent from its project. Gone from
// the instance (nil), it holds no authority; held by any other account
// (ErrNotFound), it is outside the item and stays live.
func machineCredentialAbsent(ctx context.Context, az *authz.TxAuthorizer, id string) error {
	elsewhere, err := az.MachineCredentialExistsInInstance(ctx, id)
	if err == nil && elsewhere {
		err = domain.ErrNotFound
	}
	return err
}

// invitationRevoke deletes one pending email invitation of the org. The revoke
// masks a lost grant as not found, so the re-read takes the revoke's own operation:
// a lost grant ends blocked, and only an authorized re-read confirms an invitation
// gone from the instance.
func (o *incidentOwners) invitationRevoke(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	scope, pre, err := o.tenantScope(ctx, actor, item, domain.ObjectKindEmailInvitation, authz.OpEmailInvitationRevoke)
	if err != nil {
		return OwnerUnconfirmed, err
	}
	if pre == tenantBlocked {
		return OwnerBlocked, nil
	}
	if scope.Org == "" || scope.Project != "" {
		return OwnerUnconfirmed, domain.ErrInvalid
	}
	if pre == tenantGone {
		return o.settleGone(ctx, actor, scope.Org, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer, _ authz.Proof) (bool, error) {
			return az.OrgEmailInvitationExistsInInstance(ctx, item.ObjectID)
		})
	}
	err = o.svc.Invites.Revoke(ctx, actor, scope.Org, item.ObjectID)
	if err != nil && !errors.Is(err, domain.ErrNotFound) {
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	var present bool
	err = tx.Read(ctx, o.s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		present = false
		if err := o.authorizeAbsence(ctx, az, actor, scope.Org); err != nil {
			return err
		}
		// Absent from the org (or the org deleted since the preflight). Gone from the
		// instance, it admits no one; held by another org, it is outside the item and
		// stays live.
		absent := func() error {
			elsewhere, err := az.OrgEmailInvitationExistsInInstance(ctx, item.ObjectID)
			if err == nil && elsewhere {
				err = domain.ErrNotFound
			}
			return err
		}
		if _, err := az.ResolveChain(ctx, scope); errors.Is(err, domain.ErrNotFound) {
			return absent()
		} else if err != nil {
			return err
		}
		if _, err := o.authorizeOwnerOp(ctx, az, actor, authz.OpEmailInvitationRevoke, scope); err != nil {
			return err
		}
		_, err := az.OrgEmailInvitationInOrg(ctx, item.ObjectID, scope.Org)
		present = err == nil
		if !errors.Is(err, domain.ErrNotFound) {
			return err
		}
		return absent()
	})
	if res, ok := ownerRefused(err); ok {
		return res, nil
	}
	return confirm(err == nil && !present), err
}

// scimCredentialRevoke revokes one SCIM bearer credential. The binding is read
// from the credential itself, by id within the org.
func (o *incidentOwners) scimCredentialRevoke(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	scope, pre, err := o.tenantScope(ctx, actor, item, domain.ObjectKindSCIMCredential, authz.OpSCIMCredentialRevoke)
	if err != nil {
		return OwnerUnconfirmed, err
	}
	if pre == tenantBlocked {
		return OwnerBlocked, nil
	}
	if scope.Org == "" || scope.Project != "" {
		return OwnerUnconfirmed, domain.ErrInvalid
	}
	if pre == tenantGone {
		return o.settleGone(ctx, actor, scope.Org, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer, _ authz.Proof) (bool, error) {
			return az.SCIMCredentialExistsInInstance(ctx, item.ObjectID)
		})
	}
	binding, live, err := o.scimCredentialState(ctx, actor, scope.Org, item.ObjectID)
	if err != nil {
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	if binding == "" {
		return OwnerConfirmed, nil
	}
	if live {
		// The revoke masks a lost grant as not found, so its not found is settled by
		// the confirming read, which takes the revoke's own operation.
		if err := o.svc.SCIM.RevokeCredential(ctx, actor, scope.Org, binding, item.ObjectID); err != nil && !errors.Is(err, domain.ErrNotFound) {
			if res, ok := ownerRefused(err); ok {
				return res, nil
			}
			return OwnerUnconfirmed, err
		}
	}
	_, live, err = o.scimCredentialState(ctx, actor, scope.Org, item.ObjectID)
	if res, ok := ownerRefused(err); ok {
		return res, nil
	}
	return confirm(err == nil && !live), err
}

// scimCredentialState reads the one credential the item names, by id within the
// org, under the owner's own operation: its binding and whether it is live. An
// empty binding means the instance holds no such credential; one held by another
// org is ErrNotFound. The instance-wide probe runs under the incident operation
// the deleted-org rule picks (authorizeAbsence), authorized first as for machine
// credentials; an org deleted since the preflight holds no credential, so only
// that probe settles the item. The read writes no audit row and refreshes no
// binding state.
func (o *incidentOwners) scimCredentialState(ctx context.Context, actor Actor, org domain.OrgID, id string) (binding string, live bool, err error) {
	err = tx.Write(ctx, o.s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		binding, live = "", false
		if err := o.authorizeAbsence(ctx, az, actor, org); err != nil {
			return err
		}
		absent := func() error {
			elsewhere, err := az.SCIMCredentialExistsInInstance(ctx, id)
			if err == nil && elsewhere {
				err = domain.ErrNotFound
			}
			return err
		}
		if _, err := az.ResolveChain(ctx, domain.Scope{Org: org}); errors.Is(err, domain.ErrNotFound) {
			return absent()
		} else if err != nil {
			return err
		}
		proof, err := o.authorizeOwnerOp(ctx, az, actor, authz.OpSCIMCredentialRevoke, domain.Scope{Org: org})
		if err != nil {
			return err
		}
		c, err := r.SCIM().CredentialInOrg(ctx, proof, id)
		if errors.Is(err, domain.ErrNotFound) {
			return absent()
		}
		if err != nil {
			return err
		}
		binding, live = c.BindingID, c.Live(o.s.now())
		return nil
	})
	return binding, live, err
}

// leaseRevoke asks the dynamic provider to revoke one lease. Revocation is
// asynchronous: the owner queues it and the lease worker drops the role, so the
// item is confirmed only when the lease itself reads revoked (or expired), and
// stays open, pending or unknown, until then.
func (o *incidentOwners) leaseRevoke(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	scope, pre, err := o.tenantScope(ctx, actor, item, domain.ObjectKindLease, authz.OpLeaseRevoke)
	if err != nil {
		return OwnerUnconfirmed, err
	}
	if pre == tenantBlocked {
		return OwnerBlocked, nil
	}
	if scope.Env == "" {
		return OwnerUnconfirmed, domain.ErrInvalid
	}
	exists := func(ctx context.Context, r store.ReadRepos, _ *authz.TxAuthorizer, p authz.Proof) (bool, error) {
		return r.Dynamic().LeaseExistsInInstance(ctx, p, item.ObjectID)
	}
	if pre == tenantGone {
		return o.settleGone(ctx, actor, scope.Org, exists)
	}
	return revokeLeaseFlow(
		func() (string, bool, error) {
			state, absent, err := o.svc.Dynamic.LeaseStateIfAuthorized(ctx, actor, scope, item.ObjectID)
			if errors.Is(err, errPlacementGone) {
				absent, err = true, nil
			}
			if err == nil && absent {
				err = o.goneFromInstance(ctx, actor, scope.Org, exists)
			}
			return state, absent, err
		},
		func() error {
			_, err := o.svc.Dynamic.RevokeLease(ctx, actor, scope, item.ObjectID)
			return err
		},
	)
}

// revokeLeaseFlow drives one lease to revoked through two reads and one revoke. The
// reads authorize first, so ErrNotFound is not what tells absence apart: absent is
// the reads' own answer and a lost grant is ErrUnauthorized, which ends blocked at
// every step. The revoke masks a lost grant as not found too, so its not found is
// settled by the confirming read rather than trusted. Its conflict means the lease
// left the revocable states after the first read (a concurrent revoke, or the
// worker settling it), so the confirming read settles that too.
func revokeLeaseFlow(read func() (state string, absent bool, err error), revoke func() error) (IncidentOwnerResult, error) {
	fail := func(err error) (IncidentOwnerResult, error) {
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	state, absent, err := read()
	if err != nil {
		return fail(err)
	}
	if absent || leaseTerminal(state) {
		// A lease that no longer exists holds no role.
		return OwnerConfirmed, nil
	}
	if state != "revoking" {
		if err := revoke(); err != nil && !errors.Is(err, domain.ErrNotFound) && !errors.Is(err, domain.ErrConflict) {
			return fail(err)
		}
	}
	state, absent, err = read()
	if err != nil {
		return fail(err)
	}
	return confirm(absent || leaseTerminal(state)), nil
}

func leaseTerminal(state string) bool {
	return state == "revoked" || state == "expired"
}

// targetPause pauses one adapter target. The pause is reversible by the target's
// own resume and touches no ledger, so it is the containment form for an adapter.
func (o *incidentOwners) targetPause(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error) {
	scope, pre, err := o.tenantScope(ctx, actor, item, domain.ObjectKindAdapterTarget, authz.OpAdapterConfigure)
	if err != nil {
		return OwnerUnconfirmed, err
	}
	if pre == tenantBlocked {
		return OwnerBlocked, nil
	}
	if scope.Project == "" || scope.Env != "" {
		return OwnerUnconfirmed, domain.ErrInvalid
	}
	exists := func(ctx context.Context, r store.ReadRepos, _ *authz.TxAuthorizer, p authz.Proof) (bool, error) {
		return r.Adapters().TargetExistsInInstance(ctx, p, item.ObjectID)
	}
	if pre == tenantGone {
		return o.settleGone(ctx, actor, scope.Org, exists)
	}
	return pauseTargetFlow(
		func() (bool, error) {
			t, err := o.svc.Adapters.PauseTarget(ctx, actor, scope, item.ObjectID)
			return t.PausedAt != nil, err
		},
		func() (bool, error) {
			absent, err := o.svc.Adapters.TargetAbsentIfAuthorized(ctx, actor, scope, item.ObjectID)
			if errors.Is(err, errPlacementGone) {
				absent, err = true, nil
			}
			if err == nil && absent {
				err = o.goneFromInstance(ctx, actor, scope.Org, exists)
			}
			return absent, err
		},
	)
}

// goneFromInstance settles an object absent from the item's placement. Gone from
// the instance, it holds nothing and the item is confirmed (nil); placed anywhere
// else (another project or another org), it is outside the item and stays live
// (ErrNotFound). The probe runs under the incident's org operation, or under the
// instance incident operation at an org that no longer resolves (absenceAuthorizer), so
// a refusal is ErrUnauthorized.
func (o *incidentOwners) goneFromInstance(ctx context.Context, actor Actor, org domain.OrgID, exists instanceProbe) error {
	return tx.Read(ctx, o.s.DB, func(ctx context.Context, r store.ReadRepos, az *authz.TxAuthorizer) error {
		authorize, err := o.incidentAbsence(ctx, az, actor, org)
		if err != nil {
			return err
		}
		proof, err := authorize()
		if err != nil {
			return err
		}
		elsewhere, err := exists(ctx, r, az, proof)
		if err == nil && elsewhere {
			err = domain.ErrNotFound
		}
		return err
	})
}

// pauseTargetFlow pauses a target. The pause masks a lost grant as not found, so its
// not found is settled by a read that authorizes first: only a target that is
// really gone is confirmed (it runs nothing), a lost grant ends blocked, and a
// target that exists but could not be paused is a conflict, never a confirmation.
func pauseTargetFlow(pause func() (paused bool, err error), absent func() (bool, error)) (IncidentOwnerResult, error) {
	paused, err := pause()
	if errors.Is(err, domain.ErrNotFound) {
		gone, err := absent()
		if err == nil && gone {
			return OwnerConfirmed, nil
		}
		if err == nil {
			err = fmt.Errorf("%w: the target could not be paused and is not absent", domain.ErrConflict)
		}
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	if err != nil {
		if res, ok := ownerRefused(err); ok {
			return res, nil
		}
		return OwnerUnconfirmed, err
	}
	return confirm(paused), nil
}

// incidentAbsence picks the incident operation an owner's existence check at org
// takes under the deleted-org rule (absenceAuthorizer): the org operation at an
// org that resolves, the instance operation at one that no longer does.
func (o *incidentOwners) incidentAbsence(ctx context.Context, az *authz.TxAuthorizer, actor Actor, org domain.OrgID) (func() (authz.Proof, error), error) {
	return absenceAuthorizer(ctx, az, org,
		func() (authz.Proof, error) {
			return o.authorizeOwnerOp(ctx, az, actor, authz.OpIncidentInstance, domain.Scope{})
		},
		func() (authz.Proof, error) { return o.authorizeIncidentOrg(ctx, az, actor, org) })
}

// authorizeAbsence authorizes that operation for an owner read whose checks
// take no proof. A refusal is ErrUnauthorized, so the item ends blocked.
func (o *incidentOwners) authorizeAbsence(ctx context.Context, az *authz.TxAuthorizer, actor Actor, org domain.OrgID) error {
	authorize, err := o.incidentAbsence(ctx, az, actor, org)
	if err == nil {
		_, err = authorize()
	}
	return err
}

// authorizeIncidentOrg authorizes the incident's org operation for an owner's own
// probe. The authorizer masks a refusal as not found; here it is ErrUnauthorized,
// so the item ends blocked rather than read as absent.
func (o *incidentOwners) authorizeIncidentOrg(ctx context.Context, az *authz.TxAuthorizer, actor Actor, org domain.OrgID) (authz.Proof, error) {
	return o.authorizeOwnerOp(ctx, az, actor, authz.OpIncidentOrg, domain.Scope{Org: org})
}

// authorizeOwnerOp authorizes an operation an owner's read takes: the incident's
// org operation, or the owner service's own. The authorizer masks a refusal as not
// found; here it is ErrUnauthorized, so the item ends blocked rather than read as
// absent, as tenantScope's
// preflight blocks the same refusal.
func (o *incidentOwners) authorizeOwnerOp(ctx context.Context, az *authz.TxAuthorizer, actor Actor, op authz.Operation, scope domain.Scope) (authz.Proof, error) {
	_, proof, err := authorize(ctx, az, actor, op, scope, o.s.now())
	if errors.Is(err, domain.ErrNotFound) {
		err = fmt.Errorf("%w: authority for %s was lost", domain.ErrUnauthorized, op)
	}
	return proof, err
}
