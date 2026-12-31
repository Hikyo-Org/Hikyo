package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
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

// wantedNames collects the tenant listings that would name these items, only
// where the caller may already read them: an unreadable object stays unnamed. A
// rotation is named only when its state was readable.
func wantedNames(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, views []IncidentItemView) ([]incidentNameSource, error) {
	var out []incidentNameSource
	seen := map[incidentNameSource]bool{}
	for _, it := range views {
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
		if seen[source] {
			continue
		}
		seen[source] = true
		holds, err := holdsAll(ctx, az, caller, ops, source.scope)
		if err != nil {
			return nil, err
		}
		if holds {
			out = append(out, source)
		}
	}
	return out, nil
}

// listingNames reads one listing under the caller's own authority and returns
// the names it gives, keyed by object kind and id. An error returns none: a
// listing whose audit record failed names nothing.
func (s *Incidents) listingNames(ctx context.Context, actor Actor, source incidentNameSource) (map[string]string, error) {
	names := map[string]string{}
	switch {
	case source.kind == domain.ObjectKindServiceAccount && s.Identities != nil:
		accounts, err := s.Identities.ListServiceAccounts(ctx, actor, source.scope)
		if err != nil {
			return nil, err
		}
		for _, a := range accounts {
			names[source.kind+a.ID] = a.Name
		}
	case source.kind == domain.ObjectKindMachineCredential && s.Identities != nil:
		credentials, err := s.Identities.CredentialAccountNames(ctx, actor, source.scope)
		if err != nil {
			return nil, err
		}
		for id, name := range credentials {
			names[source.kind+id] = name
		}
	case source.kind == domain.ObjectKindDynamicProvider && s.Dynamic != nil:
		providers, err := s.Dynamic.List(ctx, actor, source.scope)
		if err != nil {
			return nil, err
		}
		for _, p := range providers {
			names[source.kind+p.ID] = p.Origin
		}
	case source.kind == domain.ObjectKindAdapter && s.Adapters != nil:
		adapters, err := s.Adapters.List(ctx, actor, source.scope)
		if err != nil {
			return nil, err
		}
		for _, a := range adapters {
			names[source.kind+a.Adapter.ID] = fmt.Sprintf("%s %s", a.Adapter.Provider, a.Adapter.Origin)
			for _, t := range a.Targets {
				names[domain.ObjectKindAdapterTarget+t.ID] = strings.Trim(t.DestinationOwner+"/"+t.DestinationName, "/")
			}
		}
	case source.kind == domain.ObjectKindRotation && s.Keys != nil:
		keys, _, err := s.Keys.List(ctx, actor, source.scope)
		if err != nil {
			return nil, err
		}
		for _, k := range keys {
			names[source.kind+k.ID] = k.Name
		}
	}
	return names, nil
}

// nameItems names the items the wanted listings cover. A name is optional: a
// listing that fails leaves its items unnamed and the ledger readable.
// The probes run in their own transaction, after the ledger's: a statement that
// fails aborts its transaction on PostgreSQL, and a name must not take the
// ledger read with it.
func (s *Incidents) nameItems(ctx context.Context, actor Actor, views []IncidentItemView) {
	log := s.Log
	if log == nil {
		log = slog.Default()
	}
	now := s.now()
	var sources []incidentNameSource
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, now)
		if err != nil {
			return err
		}
		az.SetClock(now)
		sources, err = wantedNames(ctx, az, caller, views)
		return err
	})
	if err != nil {
		log.Warn("incident items left unnamed", "error", err)
		return
	}
	names := map[string]string{}
	for _, source := range sources {
		found, err := s.listingNames(ctx, actor, source)
		if err != nil {
			log.Warn("incident items left unnamed", "kind", source.kind, "project", source.scope.Project, "error", err)
			continue
		}
		maps.Copy(names, found)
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
