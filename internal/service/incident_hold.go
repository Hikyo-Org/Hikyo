package service

import (
	"context"
	"errors"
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
			return &detailErr{err: ErrIncidentHold, detail: "an incident is open for this area; until it is closed, an incident responder has to make this change"}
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

// refuseGainsUnderIncident asks the hold for everybody who gains access through a rule
// or a grant that is already there, when what it reaches changes.
func refuseGainsUnderIncident(ctx context.Context, az *authz.TxAuthorizer, maker authz.Identity, gained []domain.PrincipalID, scope domain.Scope) error {
	if len(gained) == 0 {
		return nil
	}
	if open, err := incidentOpenFor(ctx, az, scope.Org); err != nil || !open {
		return err
	}
	for _, holder := range gained {
		if err := refuseUnderIncident(ctx, az, maker, holder, domain.Scope{Org: scope.Org, Project: scope.Project}); err != nil {
			return err
		}
	}
	return nil
}

// keyMove is one key that moves from one folder to another.
type keyMove struct{ id, from, to string }

// refuseMovesUnderIncident asks the hold for everybody who gains by the moves in an
// environment that is created later. Creating one gives a rule on all environments no new
// access, so nothing else asks.
func refuseMovesUnderIncident(ctx context.Context, az *authz.TxAuthorizer, maker authz.Identity, scope domain.Scope, moves []keyMove) error {
	if len(moves) == 0 {
		return nil
	}
	if open, err := incidentOpenFor(ctx, az, scope.Org); err != nil || !open {
		return err
	}
	rules, err := az.RulesForProject(ctx, scope.Org, scope.Project)
	if err != nil {
		return err
	}
	later := []string{string(domain.FutureEnvWitness)}
	var gains []WideningGain
	for _, m := range moves {
		gains = mergeGains(gains, moveGainsBeyond(moveReach(rules, scope, later, m.id, m.to), moveReach(rules, scope, later, m.id, m.from)))
	}
	return refuseGainsUnderIncident(ctx, az, maker, gainedPrincipals(gains), scope)
}

// incidentOpenFor reports whether any open incident could hold a change in org: one
// the org owns, or one the instance does.
func incidentOpenFor(ctx context.Context, az *authz.TxAuthorizer, org domain.OrgID) (bool, error) {
	for _, owner := range []domain.OrgID{org, ""} {
		incidents, err := az.ListOpenIncidentsOfOrg(ctx, owner, "", 1)
		if err != nil || len(incidents) > 0 {
			return len(incidents) > 0, err
		}
	}
	return false, nil
}

// refuseForAllUnderIncident asks the hold for a change that gives something to
// everybody who already holds a capability. gains tells whether one person does, and is
// asked only for the subjects of open account incidents.
func refuseForAllUnderIncident(ctx context.Context, az *authz.TxAuthorizer, maker authz.Identity, scope domain.Scope, gains func(domain.PrincipalID) (bool, error)) error {
	if err := refuseUnderIncident(ctx, az, maker, "", scope); err != nil {
		return err
	}
	for _, owner := range []domain.OrgID{scope.Org, ""} {
		after := ""
		for {
			page, err := az.ListOpenIncidentsOfOrg(ctx, owner, after, authz.MaxIncidentPage)
			if err != nil {
				return err
			}
			for _, inc := range page {
				after = inc.ID
				if inc.ScopeKind != domain.IncidentScopeAccount {
					continue
				}
				subject := domain.PrincipalID(inc.ScopeID)
				ok, err := gains(subject)
				if err != nil {
					return err
				}
				if ok {
					if err := refuseUnderIncident(ctx, az, maker, subject, scope); err != nil {
						return err
					}
				}
			}
			if len(page) < authz.MaxIncidentPage {
				break
			}
		}
	}
	return nil
}

// grantsWhenReleased is what one person's grants and temporary access give when nothing
// suspends them. The subject of an incident may be contained now and hold them again after a release.
func grantsWhenReleased(ctx context.Context, az *authz.TxAuthorizer, p domain.PrincipalID, covers func(domain.Grant) bool) (bool, error) {
	grants, err := az.GrantsForResetTarget(ctx, p)
	if err != nil || slices.ContainsFunc(grants, covers) {
		return err == nil, err
	}
	temporary, err := az.LiveAccessGrants(ctx, p, time.Now().UTC())
	return slices.ContainsFunc(temporary, func(g authz.AccessGrant) bool { return covers(g.Grant) }), err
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
// stays an item to revoke, and so does a replacement whose maker lost the authority,
// or was under suspicion in an incident still open when it was made or later: it may
// be the attacker's. One the ledger already lists to revoke stays that. It returns a
// copy, because a retried transaction asks again.
func setReplacementsApart(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, listed *collector) (*collector, error) {
	copied := *listed
	found := &copied
	found.cands = slices.Clone(listed.cands)
	responders := map[domain.PrincipalID]bool{}
	for i, c := range found.cands {
		if c.owner != domain.OwnerMachineCredential || c.maker == "" || !c.made.After(inc.OpenedAt) {
			continue
		}
		responder, asked := responders[c.maker]
		if !asked {
			var err error
			if responder, err = responderThroughout(ctx, az, inc, c.maker); err != nil {
				return nil, err
			}
			responders[c.maker] = responder
		}
		if !responder {
			continue
		}
		suspected, err := az.SuspectedSince(ctx, c.maker, c.made)
		if err != nil {
			return nil, err
		}
		listedToRevoke, err := az.IncidentLists(ctx, inc.ID, c.owner, c.kind, c.id)
		if err != nil {
			return nil, err
		}
		if !suspected && !listedToRevoke {
			found.cands[i].owner, found.cands[i].outcome, found.cands[i].reason = domain.OwnerConsumerAdoption, domain.ItemUnknown, domain.ReasonOwnerUnconfirmed
		}
	}
	return found, nil
}

// responderThroughout reports whether maker was a responder for inc before it opened
// and is one now.
func responderThroughout(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, maker domain.PrincipalID) (bool, error) {
	before, err := az.WasResponderAt(ctx, maker, inc.OrgID, inc.OpenedAt)
	if err != nil || !before {
		return false, err
	}
	// Only a project incident lists machine credentials, so an org owns inc.
	return az.RegistrationAuthorityHolds(ctx, maker, authz.OpIncidentOrg, domain.Scope{Org: inc.OrgID})
}

// ruleKeyFolders is the folder of each key that rules select, by project and key id.
type ruleKeyFolders map[domain.ProjectID]map[string]string

// readRuleKeyFolders reads them in the caller's transaction. A key that is gone is left
// out, and the comparison then refuses to call a rule narrower.
func readRuleKeyFolders(ctx context.Context, az *authz.TxAuthorizer, rules ...domain.Rule) (ruleKeyFolders, error) {
	out := ruleKeyFolders{}
	for _, rule := range rules {
		for project, items := range rule.Where.Keys {
			for _, item := range items {
				if item.IsFolder || out[project][item.KeyID] != "" {
					continue
				}
				key, err := az.ResolveRuleKey(ctx, string(rule.Org), string(project), item.KeyID, "")
				if errors.Is(err, domain.ErrNotFound) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if out[project] == nil {
					out[project] = map[string]string{}
				}
				out[project][item.KeyID] = key.Folder
			}
		}
	}
	return out, nil
}

// narrows reports whether putting next in the place of old only takes access away,
// now and for projects, environments and keys added later. It answers false when it
// cannot tell, as for a key that is gone. It compares the folders of now: a rule on a
// single key follows that key when it moves.
func narrows(old, next domain.Rule, folders ruleKeyFolders) bool {
	if old.Principal != next.Principal || old.Capability != next.Capability || old.Org != next.Org {
		return false
	}
	projects := next.Where.Projects
	if next.Where.AllProjects {
		projects = []domain.ProjectID{domain.FutureProjectWitness} // folders and names are the same everywhere
	}
	for _, project := range projects {
		if !old.Where.ContainsWhereInProject(next.Where, project, folders[project]) {
			return false
		}
	}
	return len(projects) > 0
}
