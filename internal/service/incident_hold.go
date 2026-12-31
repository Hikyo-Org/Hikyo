package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
)

// ErrIncidentHold refuses new access or a new credential in an area with an open
// incident, unless an incident responder makes it (#1835).
var ErrIncidentHold = fmt.Errorf("%w: service: an open incident holds new access and credentials in this area", domain.ErrConflict)

// refuseUnderIncident is the hold every writer of access or a credential asks
// before it writes: maker is who makes it, holder who gets it, scope where it
// applies. A responder is whoever could open and resume the incident with the
// session they use now. Someone whose own account is the incident's subject is not
// one for it: that account may be the attacker's.
func refuseUnderIncident(ctx context.Context, az *authz.TxAuthorizer, maker authz.Identity, holder domain.PrincipalID, scope domain.Scope) error {
	incidents, err := az.OpenIncidentsCovering(ctx, scope, maker.Principal, holder)
	if err != nil {
		return err
	}
	for _, inc := range incidents {
		responder := false
		if inc.ScopeKind != domain.IncidentScopeAccount || inc.ScopeID != string(maker.Principal) {
			if responder, err = mayRespond(ctx, az, maker, inc.OrgID); err != nil {
				return err
			}
		}
		if !responder {
			return &detailErr{err: ErrIncidentHold, detail: "an incident is open for this area; until it is closed, only an incident responder can add access or credentials here"}
		}
	}
	return nil
}

// mayRespond reports whether caller could authorize an incident owned by org. Like
// the incident itself, one whose org is gone belongs to the instance. It records
// nothing.
func mayRespond(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, org domain.OrgID) (bool, error) {
	owning, err := incidentAuthorityOrg(ctx, az, org)
	if err != nil {
		return false, err
	}
	if owning == "" {
		return az.HoldsInstanceCapability(ctx, caller, authz.OpIncidentInstance)
	}
	return az.CallerHolds(ctx, caller, authz.OpIncidentOrg, domain.Scope{Org: owning})
}

// refuseRuleUnderIncident asks the hold about every project a new rule covers.
func refuseRuleUnderIncident(ctx context.Context, az *authz.TxAuthorizer, maker authz.Identity, rule domain.Rule) error {
	scopes := []domain.Scope{{Org: rule.Org}} // all projects: the whole org
	if !rule.Where.AllProjects {
		scopes = scopes[:0]
		for _, project := range rule.Where.Projects {
			scopes = append(scopes, domain.Scope{Org: rule.Org, Project: project})
		}
	}
	for _, scope := range scopes {
		if err := refuseUnderIncident(ctx, az, maker, rule.Principal, scope); err != nil {
			return err
		}
	}
	return nil
}

// signupHeld reports whether an open incident holds the access a sign-up under
// policy would give. Whoever signs up is no responder yet, so any such incident
// does. It is asked where the policy is, before the budget and any write, so the
// refusal is the uniform one.
func signupHeld(ctx context.Context, az *authz.TxAuthorizer, policy authz.RegistrationPolicy) (bool, error) {
	if LandingKind(policy.Landing) != LandingOrgTemplate {
		return false, nil
	}
	incidents, err := az.OpenIncidentsCovering(ctx, domain.Scope{Org: policy.OrgID}, "", "")
	return len(incidents) > 0, err
}

// setReplacementsApart keeps a responder's replacements from being revoked by the
// incident they were made for. A machine credential issued after the incident
// opened, by someone who was a responder before that and still is, becomes an
// adoption item: listed, confirmed by a person and never revoked. Everything else
// stays an item to revoke, and so does a replacement whose maker lost the authority
// or came under suspicion since: it may be the attacker's. It returns a copy,
// because a retried transaction asks again.
func setReplacementsApart(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, listed *collector) (*collector, error) {
	copied := *listed
	found := &copied
	found.cands = slices.Clone(listed.cands)
	for i, c := range found.cands {
		if c.owner != domain.OwnerMachineCredential || c.maker == "" || !c.made.After(inc.OpenedAt) {
			continue
		}
		ok, err := madeByTrusted(ctx, az, inc, c.maker, c.made)
		if err != nil {
			return nil, err
		}
		if ok {
			found.cands[i].owner, found.cands[i].outcome, found.cands[i].reason = domain.OwnerConsumerAdoption, domain.ItemUnknown, domain.ReasonOwnerUnconfirmed
		}
	}
	return found, nil
}

func madeByTrusted(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, maker domain.PrincipalID, made time.Time) (bool, error) {
	before, err := az.WasResponderAt(ctx, maker, inc.OrgID, inc.OpenedAt)
	if err != nil || !before {
		return false, err
	}
	// Only a project incident lists machine credentials, so an org owns inc.
	holds, err := az.RegistrationAuthorityHolds(ctx, maker, authz.OpIncidentOrg, domain.Scope{Org: inc.OrgID})
	if err != nil || !holds {
		return false, err
	}
	suspected, err := az.SuspectedSince(ctx, maker, made)
	return !suspected, err
}

// narrows reports whether putting next in the place of old only takes access away,
// now and for projects, environments and keys added later. It answers false when it
// cannot tell, as for a single key whose folder decides.
func narrows(old, next domain.Rule) bool {
	if old.Principal != next.Principal || old.Capability != next.Capability || old.Org != next.Org {
		return false
	}
	projects := next.Where.Projects
	if next.Where.AllProjects {
		projects = []domain.ProjectID{domain.FutureProjectWitness} // folders and names are the same everywhere
	}
	for _, project := range projects {
		if !old.Where.ContainsWhereInProject(next.Where, project, nil) {
			return false
		}
	}
	return len(projects) > 0
}
