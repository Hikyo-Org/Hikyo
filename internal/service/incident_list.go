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

var incidentNameOps = map[string]authz.Operation{
	domain.ObjectKindServiceAccount:  authz.OpServiceAccountList,
	domain.ObjectKindDynamicProvider: authz.OpDynamicProviderInspect,
	domain.ObjectKindAdapter:         authz.OpAdapterInspect,
}

// wantedNames collects the listings that would name these items and that the
// caller may already read. It asks without recording a refusal: an unreadable
// object simply stays unnamed.
func wantedNames(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, views []IncidentItemView) ([]incidentNameSource, error) {
	var out []incidentNameSource
	seen := map[incidentNameSource]bool{}
	for i := range views {
		it := &views[i]
		op, named := incidentNameOps[it.ObjectKind]
		if !named {
			continue
		}
		scope, err := parseIncidentScope(it.Scope)
		if err != nil || scope.Project == "" {
			continue
		}
		source := incidentNameSource{kind: it.ObjectKind, scope: domain.Scope{Org: scope.Org, Project: scope.Project}}
		if seen[source] {
			continue
		}
		seen[source] = true
		holds, err := az.CallerHolds(ctx, caller, op, source.scope)
		if err != nil {
			return nil, err
		}
		if holds {
			out = append(out, source)
		}
	}
	return out, nil
}

// nameItems reads each wanted listing under the caller's own authority and
// names the items it covers.
func (s *Incidents) nameItems(ctx context.Context, actor Actor, sources []incidentNameSource, views []IncidentItemView) error {
	names := map[string]string{}
	for _, source := range sources {
		var err error
		switch source.kind {
		case domain.ObjectKindServiceAccount:
			if s.Identities == nil {
				continue
			}
			var accounts []ServiceAccountView
			accounts, err = s.Identities.ListServiceAccounts(ctx, actor, source.scope)
			for _, a := range accounts {
				names[source.kind+a.ID] = a.Name
			}
		case domain.ObjectKindDynamicProvider:
			if s.Dynamic == nil {
				continue
			}
			var providers []DynamicProviderView
			providers, err = s.Dynamic.List(ctx, actor, source.scope)
			for _, p := range providers {
				names[source.kind+p.ID] = p.Origin
			}
		case domain.ObjectKindAdapter:
			if s.Adapters == nil {
				continue
			}
			var adapters []AdapterView
			adapters, err = s.Adapters.List(ctx, actor, source.scope)
			for _, a := range adapters {
				names[source.kind+a.Adapter.ID] = fmt.Sprintf("%s %s", a.Adapter.Provider, a.Adapter.Origin)
			}
		}
		// Authority that moved since the ledger read leaves the items unnamed.
		if err != nil && !refusedRead(err) {
			return err
		}
	}
	for i := range views {
		if name, ok := names[views[i].ObjectKind+views[i].ObjectID]; ok {
			views[i].ObjectName = name
		}
	}
	return nil
}
