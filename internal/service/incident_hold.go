package service

import (
	"context"
	"fmt"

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
