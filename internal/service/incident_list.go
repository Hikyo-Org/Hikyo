package service

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// ListOpen pages the open incidents of one org, or the instance's own with an
// empty org, in id order. It asks for the authority reading one of those
// incidents asks for, and answers every refusal as not found (#1835).
func (s *Incidents) ListOpen(ctx context.Context, actor Actor, org domain.OrgID, afterID string, limit int) ([]IncidentView, error) {
	now := s.now()
	var out []IncidentView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		out = nil
		caller, err := actor.resolve(ctx, az, now)
		if err != nil {
			return err
		}
		az.SetClock(now)
		if _, err := authorizeIncidentOp(ctx, az, caller, org); err != nil {
			if errors.Is(err, domain.ErrUnauthorized) {
				return domain.ErrNotFound
			}
			return err
		}
		incidents, err := az.ListOpenIncidentsOfOrg(ctx, org, afterID, limit)
		if err != nil {
			return err
		}
		for _, inc := range incidents {
			counts, err := az.IncidentItemCounts(ctx, inc.ID)
			if err != nil {
				return err
			}
			refused, err := az.IncidentRefusedCount(ctx, inc.ID)
			if err != nil {
				return err
			}
			out = append(out, IncidentView{Incident: inc, Counts: counts, Refused: refused})
		}
		return nil
	})
	return out, err
}

// incidentNameSource is one existing tenant listing that knows an object kind's
// names.
type incidentNameSource struct {
	kind  string
	scope domain.Scope
}

// incidentNameOps is the authority that lets a caller see each named object,
// and so its name.
var incidentNameOps = map[string][]authz.Operation{
	domain.ObjectKindServiceAccount:    {authz.OpServiceAccountList},
	domain.ObjectKindMachineCredential: {authz.OpServiceAccountList, authz.OpCredentialList},
	domain.ObjectKindDynamicProvider:   {authz.OpDynamicProviderInspect},
	domain.ObjectKindAdapter:           {authz.OpAdapterInspect},
	domain.ObjectKindAdapterTarget:     {authz.OpAdapterInspect},
	domain.ObjectKindRotation:          {authz.OpKeyList},
}

// holdsAll asks for every operation at scope without recording a refusal.
func holdsAll(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, ops []authz.Operation, scope domain.Scope) (bool, error) {
	for _, op := range ops {
		holds, err := az.CallerHolds(ctx, caller, op, scope)
		if err != nil || !holds {
			return false, err
		}
	}
	return true, nil
}

// wantedNames names what the ledger's own transaction can, the service
// accounts behind credentials, and collects the tenant listings that would name
// the rest, only where the caller may already read them: an unreadable object
// stays unnamed. A rotation is named only when its state was readable.
func wantedNames(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, views []IncidentItemView) ([]incidentNameSource, error) {
	var out []incidentNameSource
	seen := map[incidentNameSource]bool{}
	credentials := map[string]string{}
	for i := range views {
		it := &views[i]
		ops, named := incidentNameOps[it.ObjectKind]
		if !named || it.ObjectKind == domain.ObjectKindRotation && it.keyID == "" {
			continue
		}
		scope, err := parseIncidentScope(it.Scope)
		if err != nil || scope.Project == "" {
			continue
		}
		kind := it.ObjectKind
		if kind == domain.ObjectKindAdapterTarget {
			kind = domain.ObjectKindAdapter
		}
		source := incidentNameSource{kind: kind, scope: domain.Scope{Org: scope.Org, Project: scope.Project}}
		if !seen[source] {
			seen[source] = true
			holds, err := holdsAll(ctx, az, caller, ops, source.scope)
			if err != nil {
				return nil, err
			}
			if holds && kind == domain.ObjectKindMachineCredential {
				accounts, err := az.ServiceAccountsIn(ctx, source.scope)
				if err != nil {
					return nil, err
				}
				for _, account := range accounts {
					creds, err := az.MachineCredentialsFor(ctx, account.ID)
					if err != nil {
						return nil, err
					}
					for _, cred := range creds {
						credentials[cred.ID] = account.Name
					}
				}
			} else if holds {
				out = append(out, source)
			}
		}
		if kind == domain.ObjectKindMachineCredential {
			it.ObjectName = credentials[it.ObjectID]
		}
	}
	return out, nil
}

// nameItems reads each wanted listing under the caller's own authority and
// names the items it covers. A name is optional: a listing that fails leaves
// its items unnamed and the ledger readable.
func (s *Incidents) nameItems(ctx context.Context, actor Actor, sources []incidentNameSource, views []IncidentItemView) {
	names := map[string]string{}
	for _, source := range sources {
		switch source.kind {
		case domain.ObjectKindServiceAccount:
			if s.Identities == nil {
				continue
			}
			accounts, _ := s.Identities.ListServiceAccounts(ctx, actor, source.scope)
			for _, a := range accounts {
				names[source.kind+a.ID] = a.Name
			}
		case domain.ObjectKindDynamicProvider:
			if s.Dynamic == nil {
				continue
			}
			providers, _ := s.Dynamic.List(ctx, actor, source.scope)
			for _, p := range providers {
				names[source.kind+p.ID] = p.Origin
			}
		case domain.ObjectKindAdapter:
			if s.Adapters == nil {
				continue
			}
			adapters, _ := s.Adapters.List(ctx, actor, source.scope)
			for _, a := range adapters {
				names[source.kind+a.Adapter.ID] = fmt.Sprintf("%s %s", a.Adapter.Provider, a.Adapter.Origin)
				for _, t := range a.Targets {
					names[domain.ObjectKindAdapterTarget+t.ID] = strings.Trim(t.DestinationOwner+"/"+t.DestinationName, "/")
				}
			}
		case domain.ObjectKindRotation:
			if s.Keys == nil {
				continue
			}
			keys, _, _ := s.Keys.List(ctx, actor, source.scope)
			for _, k := range keys {
				names[source.kind+k.ID] = k.Name
			}
		}
	}
	for i := range views {
		id := views[i].ObjectID
		if views[i].ObjectKind == domain.ObjectKindRotation {
			id = views[i].keyID
		}
		if name, ok := names[views[i].ObjectKind+id]; ok {
			views[i].ObjectName = name
		}
	}
}
