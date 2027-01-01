package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/Hikyo-Org/hikyo/api"
	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Incident ledger service (incident-containment ADR, O5 option B; #1039 S2).
//
// Opening an incident enumerates what an incident leaves behind and writes it
// as one ledger. Resume re-reads the ledger and re-runs only the open items
// through their registered owners. The ledger orders and records; it never
// revokes anything itself, and it never writes `done` unless the owner of the
// object confirmed. Authorization is recomputed in every transaction: nothing
// the caller was allowed a moment ago is cached.

// ErrIncidentOpenItems refuses to close an incident that still has open items
// unless the caller asks for the explicit residual status.
var ErrIncidentOpenItems = fmt.Errorf("%w: incident still has open items; close with residuals to list them", domain.ErrConflict)

// IncidentOwnerResult is what an owner function reports for one item. The zero
// value is the safe one: unconfirmed never becomes done.
type IncidentOwnerResult int

const (
	// OwnerUnconfirmed means the owner could not confirm the object reached its
	// target state. The item becomes unknown.
	OwnerUnconfirmed IncidentOwnerResult = iota
	// OwnerConfirmed means the owner confirmed the object is in its target
	// state. Only this result writes done.
	OwnerConfirmed
	// OwnerFailed means the owner reported a definite refusal. The ledger row
	// keeps its open outcome and records the reason owner_failed, and the failure
	// is recorded in the trail.
	OwnerFailed
	// OwnerBlocked means the caller lacks the owner's capability. The item is
	// blocked: another operator must act, and nothing is performed on the
	// caller's behalf.
	OwnerBlocked
)

// IncidentOwner runs one owner function for one item. It authorizes under its
// own capability and must be idempotent: resume calls it again for an item
// whose earlier outcome never reached the ledger.
type IncidentOwner func(ctx context.Context, actor Actor, item authz.IncidentItem) (IncidentOwnerResult, error)

// IncidentTarget names what an incident is opened on.
type IncidentTarget struct {
	Kind domain.IncidentScopeKind
	// Principal is the account for an account incident.
	Principal domain.PrincipalID
	// Scope carries the org for an org incident, org and project for a project
	// incident, and the same for an adapter incident.
	Scope     domain.Scope
	AdapterID string
}

// IncidentView is an incident with its outcome counts.
type IncidentView struct {
	Incident authz.Incident
	Counts   map[domain.ItemOutcome]int64
	// Refused counts the open items an owner refused. The outcome counts include
	// them under pending, which also holds the items that have not run yet.
	Refused int64
	// Reopened is true when the scope already had an open incident, so the
	// enumeration ran again and added only the objects the ledger lacked.
	Reopened bool
	Added    int
	// Census counts the grants and rules the enumeration read. They decide the
	// footprint and are never work items. It is empty on a read of an existing
	// incident, since the ledger stores no census.
	Census IncidentCensus
}

// ResumeResult counts what one resume pass did.
type ResumeResult struct {
	Examined    int
	Confirmed   int
	Unconfirmed int
	Failed      int
	Blocked     int
	// Stale counts items whose owner result could not be recorded, because the
	// item changed or the incident closed while the owner ran, and items
	// replaced under a new id before their owner ran.
	Stale int
	// Skipped counts open items whose owner function is not registered.
	Skipped int
}

// Incidents owns the incident ledger service.
type Incidents struct {
	DB *store.DB
	// Adapters, Dynamic and SCIM are the existing tenant readers the
	// enumeration reuses. Each authorizes under its own capability in its own
	// transaction, so an object its capability does not cover is recorded as
	// blocked rather than read on the caller's behalf.
	Adapters *Adapters
	Dynamic  *Dynamic
	SCIM     *SCIM
	// Identities names service account items for a caller who may list them.
	Identities *Identities
	// Keys names a rotation item by its key, for a caller who may list keys.
	Keys *Keys
	// Auth verifies the fresh account-security proof Resume requires and spends a
	// one-time code.
	Auth *Auth
	// Owners maps an owner function to the code that performs and confirms it.
	// S2 registers none: the revocations arrive with the slices that own them.
	Owners map[string]IncidentOwner
	// Log reports an owner failure the ledger records only as a closed reason;
	// nil uses slog.Default.
	Log *slog.Logger
	// MaxLookups bounds the per-row lookups one enumeration performs; zero uses
	// the default. Tests lower it to reach the truncation path.
	MaxLookups int
	Now        func() time.Time
	// AfterSnapshot, when set, runs once Resume has checked and snapshotted the
	// open set and before it runs the first item. Tests use it to change the ledger
	// at exactly that point; production leaves it nil. Close runs it between its
	// listing and the transaction that closes.
	AfterSnapshot func()
	// AfterRefusedRelease, when set, runs after a release was refused for an unlisted
	// identity and before the relist transaction. Tests use it to change the
	// containment in between; production leaves it nil.
	AfterRefusedRelease func()
}

func (s *Incidents) now() time.Time { return nowOr(s.Now) }

// incidentAccess is the outcome of authorizing one incident target.
type incidentAccess struct {
	caller    authz.Identity
	kind      domain.IncidentScopeKind
	scopeID   string
	org       domain.OrgID
	scope     domain.Scope
	adapterID string
	account   authz.Account
	footprint []domain.OrgID
}

// authorizeOp authorizes the incident operation for an incident whose owning
// org is org (empty for an incident that spans orgs).
func authorizeIncidentOp(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, org domain.OrgID) (authz.Proof, error) {
	if org == "" {
		return az.Authorize(ctx, caller, authz.OpIncidentInstance, domain.Scope{})
	}
	return az.Authorize(ctx, caller, authz.OpIncidentOrg, domain.Scope{Org: org})
}

// authorizeTarget resolves the caller and decides which incident operation
// covers the target. It refuses uniformly (not found) for anything the caller
// may not open, so the answer is not an oracle for the target's grant shape.
func (s *Incidents) authorizeTarget(ctx context.Context, az *authz.TxAuthorizer, actor Actor, t IncidentTarget, now time.Time) (incidentAccess, error) {
	caller, err := actor.resolve(ctx, az, now)
	if err != nil {
		return incidentAccess{}, err
	}
	az.SetClock(now)
	out, err := s.authorizeResolved(ctx, az, caller, t)
	if err != nil && t.Kind == domain.IncidentScopeAccount && errors.Is(err, domain.ErrUnauthorized) {
		// One answer for an unknown target, a refused one and an unauthorized
		// caller: the response is no oracle for the target's grant shape.
		return incidentAccess{}, domain.ErrNotFound
	}
	return out, err
}

func (s *Incidents) authorizeResolved(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, t IncidentTarget) (incidentAccess, error) {
	out := incidentAccess{caller: caller, kind: t.Kind}
	switch t.Kind {
	case domain.IncidentScopeAccount:
		if t.Principal == "" {
			return incidentAccess{}, domain.ErrInvalid
		}
		out.scopeID = string(t.Principal)
		account, err := az.AccountByPrincipal(ctx, t.Principal)
		if err != nil {
			// An unknown principal and a machine principal answer alike; so does
			// a contained account, which the account gates treat as absent until
			// the owner decides otherwise (reported, not decided, in S2).
			if errors.Is(err, domain.ErrNotFound) {
				if _, aerr := az.Authorize(ctx, caller, authz.OpIncidentInstance, domain.Scope{}); aerr != nil {
					return incidentAccess{}, aerr
				}
			}
			return incidentAccess{}, err
		}
		out.account = account
		grants, err := az.GrantsForResetTarget(ctx, t.Principal)
		if err != nil {
			return incidentAccess{}, err
		}
		footprint, err := az.PrincipalFootprintOrgs(ctx, t.Principal)
		if err != nil {
			return incidentAccess{}, err
		}
		out.footprint = footprint
		org, instanceCap, orgCount := classifyResetTarget(grants, footprint)
		if instanceCap {
			// Instance-capability targets are host-local in every variant (ADR):
			// authorize first so a non-holder is refused identically, then refuse.
			if _, err := az.Authorize(ctx, caller, authz.OpIncidentInstance, domain.Scope{}); err != nil {
				return incidentAccess{}, err
			}
			return incidentAccess{}, domain.ErrNotFound
		}
		if orgCount == 1 {
			out.org = domain.OrgID(org)
		}
		if _, err := authorizeIncidentOp(ctx, az, caller, out.org); err != nil {
			return incidentAccess{}, err
		}
	case domain.IncidentScopeOrg:
		if t.Scope.Org == "" || t.Scope.Project != "" {
			return incidentAccess{}, domain.ErrInvalid
		}
		out.org, out.scope, out.scopeID = t.Scope.Org, domain.Scope{Org: t.Scope.Org}, string(t.Scope.Org)
		if _, err := az.Authorize(ctx, caller, authz.OpIncidentOrg, out.scope); err != nil {
			return incidentAccess{}, err
		}
	case domain.IncidentScopeProject, domain.IncidentScopeAdapter:
		if t.Scope.Org == "" || t.Scope.Project == "" || t.Scope.Env != "" {
			return incidentAccess{}, domain.ErrInvalid
		}
		out.org, out.scope = t.Scope.Org, domain.Scope{Org: t.Scope.Org, Project: t.Scope.Project}
		out.scopeID = string(t.Scope.Project)
		if _, err := az.Authorize(ctx, caller, authz.OpIncidentOrg, domain.Scope{Org: t.Scope.Org}); err != nil {
			return incidentAccess{}, err
		}
		// The project listing's own authorization also proves the project exists
		// inside the org; a project of another org answers as absent.
		if _, err := az.Authorize(ctx, caller, authz.OpIncidentLeasesProject, out.scope); err != nil {
			return incidentAccess{}, err
		}
		if t.Kind == domain.IncidentScopeAdapter {
			// Credential-reset at the org opens an adapter incident (O2). The
			// adapter id becomes the scope id, so it must be a plain Hikyo id
			// before it reaches the ledger. A caller without the adapter owner's
			// capability gets the adapter recorded blocked; one with it has the
			// adapter verified by the owner's own read.
			if !validIncidentObjectID(t.AdapterID) {
				return incidentAccess{}, domain.ErrInvalid
			}
			// The scope id carries the project, which the lease authorization
			// above proved belongs to the authorized org. An unverified adapter id
			// therefore cannot occupy another org's open-incident slot.
			out.adapterID, out.scopeID = t.AdapterID, string(t.Scope.Project)+"/"+t.AdapterID
		}
	default:
		return incidentAccess{}, domain.ErrInvalid
	}
	return out, nil
}

// validIncidentObjectID admits only the id alphabet Hikyo generates, bounded, so
// a caller-supplied adapter id cannot carry free text into the ledger.
func validIncidentObjectID(id string) bool {
	if id == "" || len(id) > 80 {
		return false
	}
	for _, r := range id {
		if r != '_' && r != '-' && (r < '0' || r > '9') && (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') {
			return false
		}
	}
	return true
}

// incidentAuthorityOrg is the org an incident operation on an incident of org is
// authorized at: org while it resolves, and none (the instance operation) once it
// does not. No org operation can be authorized at a deleted org, so without this
// an incident that outlives its org could be opened by nobody (the ADR's
// deleted-org rule).
func incidentAuthorityOrg(ctx context.Context, az *authz.TxAuthorizer, org domain.OrgID) (domain.OrgID, error) {
	if org == "" {
		return "", nil
	}
	_, err := az.ResolveChain(ctx, domain.Scope{Org: org})
	if errors.Is(err, domain.ErrNotFound) {
		return "", nil
	}
	return org, err
}

// incidentByID loads an incident and authorizes the caller for it. Every
// failure answers not found, so an incident id is not an existence oracle.
func (s *Incidents) incidentByID(ctx context.Context, az *authz.TxAuthorizer, actor Actor, id string, now time.Time) (authz.Identity, authz.Incident, error) {
	caller, err := actor.resolve(ctx, az, now)
	if err != nil {
		return authz.Identity{}, authz.Incident{}, err
	}
	az.SetClock(now)
	inc, err := az.IncidentByID(ctx, id)
	if errors.Is(err, domain.ErrNotFound) {
		// A missing id authorizes like an instance-scope incident, so it records
		// the same refusal a foreign one does: equal reads, equal security trail.
		if _, aerr := authorizeIncidentOp(ctx, az, caller, ""); aerr != nil && !errors.Is(aerr, domain.ErrUnauthorized) {
			return authz.Identity{}, authz.Incident{}, aerr
		}
		return authz.Identity{}, authz.Incident{}, domain.ErrNotFound
	}
	if err != nil {
		return authz.Identity{}, authz.Incident{}, err
	}
	owning, err := incidentAuthorityOrg(ctx, az, inc.OrgID)
	if err != nil {
		return authz.Identity{}, authz.Incident{}, err
	}
	if _, err := authorizeIncidentOp(ctx, az, caller, owning); err != nil {
		if errors.Is(err, domain.ErrUnauthorized) {
			return authz.Identity{}, authz.Incident{}, domain.ErrNotFound
		}
		return authz.Identity{}, authz.Incident{}, err
	}
	return caller, inc, nil
}

// incidentEvent builds an incident event. The incident id is the correlation id.
func incidentEvent(ctx context.Context, typ audit.EventType, actor domain.PrincipalID, incidentID string, outcome audit.Outcome, payload audit.Payload) (audit.Event, error) {
	return newAuditEvent(ctx, typ, actor, audit.Object{Type: "incident", ID: incidentID}, outcome, incidentID, payload)
}

func countsPayload(counts map[domain.ItemOutcome]int64) audit.Payload {
	return audit.Payload{
		"pending": int(counts[domain.ItemPending]), "done": int(counts[domain.ItemDone]),
		"unknown": int(counts[domain.ItemUnknown]), "attested": int(counts[domain.ItemAttested]),
		"blocked": int(counts[domain.ItemBlocked]), "out_of_scope": int(counts[domain.ItemOutOfScope]),
	}
}

// listUnlistedIdentities lists each identity the member holds now and the ledger does
// not list as its own open item. Attesting an enumeration cut never attests an
// identity: each one the cut left out becomes an unknown item the operator must
// attest explicitly, and an identity linked after this moment has no item at all
// until a release attempt lists it. Release reads coverage from those items alone, so
// no clock decides it and nothing the operator was not shown is covered.
func listUnlistedIdentities(ctx context.Context, az *authz.TxAuthorizer, by domain.PrincipalID, incidentID string, member domain.PrincipalID, scope string, now time.Time) error {
	accountID, err := az.ContainedAccountID(ctx, member)
	if errors.Is(err, domain.ErrNotFound) {
		return nil // a scope-level cut names no member
	}
	if err != nil {
		return err
	}
	identities, err := az.ExternalIdentitiesForAccount(ctx, accountID)
	if err != nil {
		return err
	}
	for _, x := range identities {
		itemID, err := newID("itm")
		if err != nil {
			return err
		}
		// An identity already listed keeps its item (the insert is a no-op).
		added, err := az.AddIncidentItem(ctx, authz.NewIncidentItem{
			ID: itemID, IncidentID: incidentID, OwnerFunction: domain.OwnerExternalIdentity, ObjectKind: domain.ObjectKindExternalIdentity,
			ObjectID: x.ID, Scope: scope, Outcome: domain.ItemUnknown, Reason: domain.ReasonNoRevokeOwner, At: now,
		})
		if err != nil {
			return err
		}
		if !added {
			continue
		}
		// A new ledger entry records who caused it, in the same transaction.
		payload := itemPayload(authz.IncidentItem{ID: itemID, OwnerFunction: domain.OwnerExternalIdentity, ObjectKind: domain.ObjectKindExternalIdentity, ObjectID: x.ID})
		payload["result"], payload["reason"] = "unknown", reasonPayload(domain.ReasonNoRevokeOwner)
		e, err := incidentEvent(ctx, audit.EventIncidentItemOutcome, by, incidentID, audit.OutcomeUnknown, payload)
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, e); err != nil {
			return err
		}
	}
	return nil
}

func itemPayload(it authz.IncidentItem) audit.Payload {
	return audit.Payload{
		"item_id": it.ID, "owner_function": it.OwnerFunction, "object_kind": it.ObjectKind, "object_id": it.ObjectID,
	}
}

func reasonPayload(r domain.ItemReason) string {
	if r == domain.ReasonNone {
		return "none"
	}
	return string(r)
}

// Open opens an incident on a scope, enumerates what it leaves behind and
// writes the enumeration. Opening a scope that already has an open incident
// enumerates again and adds only the objects the ledger does not hold, so a
// repeat never resets a recorded outcome.
//
// The enumeration reads in three steps so no transaction waits on another:
// the proofless readers inside one authorizing transaction, then each existing
// tenant reader in its own, then one writing transaction that authorizes again.
func (s *Incidents) Open(ctx context.Context, actor Actor, target IncidentTarget) (IncidentView, error) {
	now := s.now()
	var found *collector
	var first incidentAccess
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		access, err := s.authorizeTarget(ctx, az, actor, target, now)
		if err != nil {
			return err
		}
		first = access
		found, err = s.collect(ctx, r, az, access, now)
		return err
	})
	if err != nil {
		return IncidentView{}, err
	}
	if err := s.readTenantSources(ctx, actor, found); err != nil {
		return IncidentView{}, err
	}

	incidentID, err := newID("inc")
	if err != nil {
		return IncidentView{}, err
	}
	var out IncidentView
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		access, err := s.authorizeTarget(ctx, az, actor, target, now)
		if err != nil {
			return err
		}
		// The enumeration ran under the first authorization. If the target's owning
		// org or footprint moved since, what was enumerated no longer matches what
		// this transaction would own, so nothing is written and the caller retries.
		if !first.sameOwnership(access) {
			return fmt.Errorf("%w: the incident's scope changed while it was opened; open it again", domain.ErrConflict)
		}
		inc, created, err := az.OpenIncident(ctx, authz.NewIncident{
			ID: incidentID, ScopeKind: access.kind, ScopeID: access.scopeID, OrgID: access.org,
			OpenedBy: access.caller.Principal, OpenedAt: now,
		})
		if err != nil {
			return err
		}
		listed := found
		if !created {
			if listed, err = setReplacementsApart(ctx, az, inc, found); err != nil {
				return err
			}
		}
		added, err := addFound(ctx, az, inc, listed, now)
		if err != nil {
			return err
		}
		counts, err := recordOpened(ctx, az, access.caller, inc, listed, !created, added)
		if err != nil {
			return err
		}
		refused, err := az.IncidentRefusedCount(ctx, inc.ID)
		if err != nil {
			return err
		}
		out = IncidentView{Incident: inc, Counts: counts, Refused: refused, Reopened: !created, Added: added, Census: found.census}
		return nil
	})
	return out, err
}

// addFound writes the enumerated objects the ledger does not hold yet.
func addFound(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, found *collector, now time.Time) (int, error) {
	added := 0
	for _, c := range found.cands {
		itemID, err := newID("itm")
		if err != nil {
			return 0, err
		}
		ok, err := az.AddIncidentItem(ctx, authz.NewIncidentItem{
			ID: itemID, IncidentID: inc.ID, OwnerFunction: c.owner, ObjectKind: c.kind, ObjectID: c.id,
			Scope: c.scope, Outcome: c.outcome, Reason: c.reason, At: now,
		})
		if err != nil {
			return 0, err
		}
		if ok {
			added++
		}
	}
	return added, nil
}

// recordOpened writes incident.opened for one enumeration and returns the
// ledger's counts after it.
func recordOpened(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, inc authz.Incident, found *collector, reopened bool, added int) (map[domain.ItemOutcome]int64, error) {
	counts, err := az.IncidentItemCounts(ctx, inc.ID)
	if err != nil {
		return nil, err
	}
	payload := countsPayload(counts)
	payload["scope_kind"], payload["scope_id"] = string(inc.ScopeKind), inc.ScopeID
	if inc.OrgID != "" {
		payload["org"] = string(inc.OrgID)
	}
	payload["reopened"], payload["added"] = reopened, added
	payload["grants"], payload["rules"] = found.census.Grants, found.census.Rules
	e, err := incidentEvent(ctx, audit.EventIncidentOpened, caller.Principal, inc.ID, audit.OutcomeSuccess, payload)
	if err != nil {
		return nil, err
	}
	return counts, az.RecordAuthEvent(ctx, e)
}

// sameOwnership reports whether two authorizations of one target agree on who
// owns the incident and on the footprint the enumeration followed.
func (a incidentAccess) sameOwnership(b incidentAccess) bool {
	if a.kind != b.kind || a.scopeID != b.scopeID || a.org != b.org || len(a.footprint) != len(b.footprint) {
		return false
	}
	orgs := map[domain.OrgID]bool{}
	for _, o := range a.footprint {
		orgs[o] = true
	}
	for _, o := range b.footprint {
		if !orgs[o] {
			return false
		}
	}
	return true
}

// Get reads one incident with its outcome counts.
func (s *Incidents) Get(ctx context.Context, actor Actor, id string) (IncidentView, error) {
	now := s.now()
	var out IncidentView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		_, inc, err := s.incidentByID(ctx, az, actor, id, now)
		if err != nil {
			return err
		}
		counts, err := az.IncidentItemCounts(ctx, inc.ID)
		if err != nil {
			return err
		}
		refused, err := az.IncidentRefusedCount(ctx, inc.ID)
		if err != nil {
			return err
		}
		out = IncidentView{Incident: inc, Counts: counts, Refused: refused}
		return nil
	})
	return out, err
}

// Items pages one incident's items in id order. openOnly keeps the items that
// still need work.
func (s *Incidents) Items(ctx context.Context, actor Actor, id, afterID string, limit int, openOnly bool) ([]authz.IncidentItem, error) {
	now := s.now()
	var out []authz.IncidentItem
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		_, inc, err := s.incidentByID(ctx, az, actor, id, now)
		if err != nil {
			return err
		}
		out, err = az.IncidentItems(ctx, inc.ID, afterID, limit, openOnly)
		return err
	})
	return out, err
}

// IncidentItemView is a ledger item with what a surface needs beyond the row.
type IncidentItemView struct {
	authz.IncidentItem
	// ObjectState is the rotation's own state read live at presentation time, for
	// a rotation item only: active, paused, halted, disabled, or "gone" when the
	// rotation no longer exists. It is empty for every other kind and for a
	// rotation the caller cannot read. The ledger stores no copy of it.
	ObjectState string
	// Refused is true for an open item whose owner refused it (reason
	// owner_failed), as opposed to one that has not run yet.
	Refused bool
	// Attestable is true when Attest would accept this item now: it is open, in an
	// open incident, of a kind Hikyo cannot observe, and not the caller's own
	// containment. A surface offers the attest action only when it is true.
	Attestable bool
	// Held is true on an account containment item while this incident still holds
	// the account: a release clears it and leaves the done item as history.
	Held bool
	// ObjectName is what a tenant listing the caller may read calls the object,
	// empty where none names it.
	ObjectName string
	// keyID is a rotation item's key, to be named from the key list.
	keyID string
}

// ItemViews pages one incident's items like Items and adds each rotation item's
// live state (#1471), so the surface shows what the rotation is now rather than
// what it was when the incident was opened.
func (s *Incidents) ItemViews(ctx context.Context, actor Actor, id, afterID string, limit int, openOnly bool) ([]IncidentItemView, error) {
	now := s.now()
	var out []IncidentItemView
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, inc, err := s.incidentByID(ctx, az, actor, id, now)
		if err != nil {
			return err
		}
		items, err := az.IncidentItems(ctx, inc.ID, afterID, limit, openOnly)
		if err != nil {
			return err
		}
		out = make([]IncidentItemView, 0, len(items))
		reads := map[string]rotationRead{}
		for _, it := range items {
			// owner_failed pairs only with a pending outcome (ValidItemState).
			v := IncidentItemView{
				IncidentItem: it, Refused: it.Reason == domain.ReasonOwnerFailed,
				Attestable: attestable(it) && it.Outcome.Open() && inc.Status == domain.IncidentOpen && !ownIncident(caller, inc),
			}
			if it.ObjectKind == domain.ObjectKindRotation {
				v.ObjectState, v.keyID = rotationLiveState(ctx, r, az, caller, it, reads)
			}
			if it.OwnerFunction == domain.OwnerAccountContain && it.ObjectKind == domain.ObjectKindAccount {
				holder, err := az.PrincipalContainedIncident(ctx, domain.PrincipalID(it.ObjectID))
				if err != nil && !errors.Is(err, domain.ErrNotFound) {
					return err
				}
				v.Held = err == nil && holder == inc.ID
			}
			out = append(out, v)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	s.nameItems(ctx, actor, out)
	return out, nil
}

// rotationRead is the authority to read rotations in one scope, decided once per
// scope for a page: a page of rotation items shares few scopes, and authorizing
// each item separately repeats the same checks inside the one transaction.
type rotationRead struct {
	proof authz.Proof
	ok    bool
}

// rotationLiveState reads a rotation item's current state under the incident's own
// authority. A rotation the caller cannot read, or whose scope does not parse, has
// no state to show. The capability is probed first so a presentation read never
// records a denial.
func rotationLiveState(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, it authz.IncidentItem, reads map[string]rotationRead) (state, keyID string) {
	access, seen := reads[it.Scope]
	if !seen {
		access = rotationReadAccess(ctx, az, caller, it.Scope)
		reads[it.Scope] = access
	}
	if !access.ok {
		return "", ""
	}
	cur, err := r.Rotations().Get(ctx, access.proof, it.ObjectID)
	if errors.Is(err, domain.ErrNotFound) {
		return "gone", ""
	}
	if err != nil {
		return "", ""
	}
	return cur.State, cur.KeyID
}

func rotationReadAccess(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, itemScope string) rotationRead {
	scope, err := parseIncidentScope(itemScope)
	if err != nil || scope.Env == "" {
		return rotationRead{}
	}
	if holds, err := az.CallerHolds(ctx, caller, authz.OpIncidentRotationHalt, scope); err != nil || !holds {
		return rotationRead{}
	}
	proof, err := az.Authorize(ctx, caller, authz.OpIncidentRotationHalt, scope)
	if err != nil {
		return rotationRead{}
	}
	return rotationRead{proof: proof, ok: true}
}

const resumePage = 100

// errResumeNoProofCredential is ErrNoProofCredential with a stable wire detail, so
// the operator surface can tell a responder with neither a password nor a
// confirmed authenticator from any other refusal. Resume and release answer it. For
// resume, and only without a passkey, a fresh OIDC sign-in for the incident is the
// other way (#1590); otherwise a responder who has a proof has to act.
var errResumeNoProofCredential = &detailErr{err: ErrNoProofCredential, detail: "no_proof_credential"}

// incidentProof checks the account-security proof an incident act that changes
// containment needs (resume and release), after the caller is known to hold the
// incident: a caller who cannot see it gets the uniform answer, never a request
// for a proof. A host-local actor has no session and is exempt. The evidence is
// verified, not consumed: the caller spends it in its own write transaction, so a
// one-time code is spent by one call and no other operation, and a refusal in that
// transaction leaves it unspent. A password is checked fresh on each call.
func (s *Incidents) incidentProof(ctx context.Context, actor Actor, id, proof string) (ReauthEvidence, error) {
	evidence := ReauthEvidence{kind: reauthEvidenceExempt}
	if err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		_, _, err := s.incidentByID(ctx, az, actor, id, s.now())
		return err
	}); err != nil {
		return evidence, err
	}
	if actor.bearer == "" {
		return evidence, nil
	}
	if s.Auth == nil {
		return evidence, ErrReauthProofRequired
	}
	evidence, err := s.Auth.VerifyReauthProofNamingNoCredential(ctx, actor.bearer, proof)
	if errors.Is(err, ErrNoProofCredential) {
		return evidence, errResumeNoProofCredential
	}
	return evidence, err
}

// incidentReauthPrefix marks an OIDC reauthentication made to resume one
// incident: "incident:<id>" where an environment id would stand. No
// environment id has this form, so no disclosure can consume the window.
const incidentReauthPrefix = "incident:"

// isIncidentID reports whether id has exactly the form newID("inc") produces.
func isIncidentID(id string) bool {
	raw, ok := strings.CutPrefix(id, "inc_")
	parsed, err := uuid.Parse(raw)
	return ok && err == nil && parsed.String() == raw
}

// federatedResumeWindow finds the live, unspent OIDC sign-in that is the resume proof
// of an account with no password, authenticator or passkey (#1590). completeReauth
// checked auth_time and opened the window; only OIDC is accepted, not SAML.
func (s *Auth) federatedResumeWindow(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, incidentID string) (authz.ReauthWindow, error) {
	account, err := az.AccountByPrincipal(ctx, caller.Principal)
	if err != nil {
		return authz.ReauthWindow{}, err
	}
	local, err := localProofInventory(ctx, az, account.ID)
	if err != nil {
		return authz.ReauthWindow{}, err
	}
	if local.password || local.totp {
		return authz.ReauthWindow{}, ErrReauthProofRequired
	}
	// A passkey is not a resume proof, and no sign-in stands in for one.
	if local.passkey {
		return authz.ReauthWindow{}, errResumeNoProofCredential
	}
	w, err := az.ReauthWindowFor(ctx, caller.SessionID, incidentReauthPrefix+incidentID)
	if errors.Is(err, domain.ErrNotFound) {
		return authz.ReauthWindow{}, errResumeNoProofCredential
	}
	if err != nil {
		return authz.ReauthWindow{}, err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return authz.ReauthWindow{}, err
	}
	now := s.now()
	if w.Consumed || w.FactorClass != "oidc" || w.CredentialEpoch != epoch || !now.Before(w.WindowExpiresAt) || !now.Before(w.HardExpiresAt) {
		return authz.ReauthWindow{}, errResumeNoProofCredential
	}
	return w, nil
}

// spendFederatedResumeProof spends the sign-in that federatedResumeWindow found.
func (s *Auth) spendFederatedResumeProof(ctx context.Context, az *authz.TxAuthorizer, w authz.ReauthWindow) error {
	claimed, err := az.ConsumeSingleDecisionWindow(ctx, w.ID, s.now())
	if err != nil {
		return err
	}
	if !claimed {
		return errResumeNoProofCredential
	}
	return nil
}

// Resume re-reads the ledger and re-runs only the open items through their
// registered owners. Each item records its intent before the owner runs and its
// outcome after, in separate transactions, so a crash between the owner's own
// commit and the ledger update leaves the item open: the next resume asks the
// owner again, and the owner's own confirmation is what writes done.
//
// confirmed is the digest (api.IncidentItemsDigest) of the open item ids the
// operator listed and confirmed. When it is set and the incident's open items
// are not exactly that set, the call is a conflict that spends no proof: the
// set is read and compared in the transaction that spends the proof. The call
// then runs only the items of that snapshot, so an item reopened or added later
// never runs unseen. A nil digest is for in-process callers with no operator.
//
// Before anything runs, the scope is listed again. A new object of a kind the hold
// covers joins the ledger and the call is a conflict that spends no proof, so the
// operator sees it before the incident continues. Any other new object, a trusted
// responder's replacement (setReplacementsApart) included, joins the
// ledger too but waits for the next resume: people make those without a responder,
// so stopping for them would let a suspected account hold off its own containment
// by signing in again and again.
func (s *Incidents) Resume(ctx context.Context, actor Actor, id, proof string, confirmed *string) (ResumeResult, error) {
	var res ResumeResult
	// Resume performs the containment the ledger enumerated, so it needs a fresh
	// account-security proof of its own (ADR O2). A session that sends none may
	// have made a fresh OIDC sign-in for this incident instead, spent below.
	federated := proof == "" && actor.bearer != "" && s.Auth != nil
	var evidence ReauthEvidence
	var err error
	if !federated {
		evidence, err = s.incidentProof(ctx, actor, id, proof)
	} else {
		// Without a live sign-in nothing is listed again. The write below checks it again.
		err = tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
			caller, _, err := s.incidentByID(ctx, az, actor, id, s.now())
			if err != nil {
				return err
			}
			_, err = s.Auth.federatedResumeWindow(ctx, az, caller, id)
			return err
		})
	}
	if err != nil {
		return res, err
	}
	covered, later, err := s.relist(ctx, actor, id)
	if err != nil {
		return res, err
	}
	added := 0
	var ids []string
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		caller, inc, err := s.incidentByID(ctx, az, actor, id, s.now())
		if err != nil {
			return err
		}
		if inc.Status != domain.IncidentOpen {
			return fmt.Errorf("%w: incident is closed", domain.ErrConflict)
		}
		var window authz.ReauthWindow
		if federated {
			if window, err = s.Auth.federatedResumeWindow(ctx, az, caller, inc.ID); err != nil {
				return err
			}
		}
		// What appeared commits with this transaction, and the proof stays unspent.
		if added, err = addNew(ctx, az, caller, inc, covered, s.now()); err != nil || added > 0 {
			return err
		}
		switch {
		case federated:
			if err := s.Auth.spendFederatedResumeProof(ctx, az, window); err != nil {
				return err
			}
		case evidence.kind != reauthEvidenceExempt:
			if err := s.Auth.ConsumeReauthEvidence(ctx, az, evidence, caller.Principal); err != nil {
				return err
			}
		}
		if ids, err = openItemIDs(ctx, az, inc.ID); err != nil {
			return err
		}
		if confirmed != nil && api.IncidentItemsDigest(ids) != *confirmed {
			return fmt.Errorf("%w: the incident's open items are not the set you confirmed (it has %d now); list them again", domain.ErrConflict, len(ids))
		}
		_, err = addNew(ctx, az, caller, inc, later, s.now())
		return err
	})
	if err != nil {
		return res, err
	}
	if added > 0 {
		return res, newItemsRefusal(added)
	}
	if s.AfterSnapshot != nil {
		s.AfterSnapshot()
	}
	for _, itemID := range ids {
		if err := s.runItem(ctx, actor, id, itemID, &res); err != nil {
			return res, err
		}
	}
	return res, nil
}

// relist enumerates an open incident's scope again, as opening it again does. It
// writes nothing: covered are the objects of the kinds the hold covers, later is the
// rest and the replacements a responder made. A scope that is gone, an account that is contained and one whose owning org
// moved have nothing to list here. A source this caller may not read is left as the
// ledger has it. People given access since the opening are left out, with their
// linked identities: a responder or the host's recovery command added them, for
// instance as the clean manager a containment waits for, and containing them would
// undo that.
func (s *Incidents) relist(ctx context.Context, actor Actor, id string) (covered, later *collector, err error) {
	now := s.now()
	var found *collector
	var inc authz.Incident
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		found = nil
		caller, open, err := s.incidentByID(ctx, az, actor, id, now)
		if err != nil {
			return err
		}
		if inc = open; inc.Status != domain.IncidentOpen {
			return nil // the caller's own transaction refuses a closed incident
		}
		found, err = s.listAgain(ctx, r, az, caller, inc, now)
		return err
	})
	if err != nil || found == nil {
		return &collector{}, &collector{}, err
	}
	proofless := len(found.cands)
	err = s.readTenantSources(ctx, actor, found)
	if inc.ScopeKind == domain.IncidentScopeAdapter && errors.Is(err, domain.ErrNotFound) {
		return &collector{}, &collector{}, nil // the adapter was deleted
	}
	if err != nil {
		return nil, nil, err
	}
	for i := proofless; i < len(found.cands); i++ {
		found.cands[i].tenant = true
	}
	covered, later = splitListing(inc, found)
	return covered, later, nil
}

// listAgain is the part of relist that needs no tenant reader, in the caller's
// transaction. It returns nil when there is nothing to list here.
func (s *Incidents) listAgain(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, caller authz.Identity, inc authz.Incident, now time.Time) (*collector, error) {
	access, err := accessOfIncident(ctx, az, caller, inc)
	if errors.Is(err, domain.ErrNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	found, err := s.collect(ctx, r, az, access, now)
	if err != nil {
		return nil, err
	}
	if inc.ScopeKind == domain.IncidentScopeOrg {
		if err := withoutNewNames(ctx, az, inc, found); err != nil {
			return nil, err
		}
	}
	return setReplacementsApart(ctx, az, inc, found)
}

// withoutNewNames puts the org's id on each marker that says one member's rotations
// were not all read, unless the ledger already names that member: the member may be
// somebody added since the opening.
func withoutNewNames(ctx context.Context, az *authz.TxAuthorizer, inc authz.Incident, found *collector) error {
	for i, c := range found.cands {
		if c.kind != domain.ObjectKindEnumeration || c.owner != domain.OwnerRotationHalt {
			continue
		}
		named, err := az.IncidentLists(ctx, inc.ID, c.owner, c.kind, c.id)
		if err != nil {
			return err
		}
		if !named {
			found.cands[i].id = inc.ScopeID
		}
	}
	return nil
}

// splitListing sorts a repeated listing into what stops a resume and the rest. In an
// org incident it leaves out people and their linked identities, which a release lists
// itself.
func splitListing(inc authz.Incident, found *collector) (covered, later *collector) {
	covered, later = &collector{}, &collector{}
	covered.census, later.census = found.census, found.census
	for _, c := range found.cands {
		org := inc.ScopeKind == domain.IncidentScopeOrg
		switch {
		case c.unread:
		case org && (c.kind == domain.ObjectKindAccount || c.owner == domain.OwnerExternalIdentity):
		case heldKinds[c.kind] && c.owner != domain.OwnerConsumerAdoption:
			covered.cands = append(covered.cands, c)
		default:
			later.cands = append(later.cands, c)
		}
	}
	return covered, later
}

// closeStops are the objects of a repeated listing that keep an incident open. Nobody
// confirms a replacement after the close, so one that is new stops it too, as does a
// source that has grown past what the ledger lists.
func closeStops(covered, later *collector) []incidentCandidate {
	stops := slices.Clone(covered.cands)
	for _, c := range later.cands {
		if c.owner == domain.OwnerConsumerAdoption || c.kind == domain.ObjectKindEnumeration {
			stops = append(stops, c)
		}
	}
	return stops
}

// heldKinds are the ledger objects only a responder can add while the incident is
// open.
var heldKinds = map[string]bool{
	domain.ObjectKindDeveloperCred: true, domain.ObjectKindMachineCredential: true, domain.ObjectKindSCIMCredential: true,
	domain.ObjectKindEmailInvitation: true, domain.ObjectKindLease: true,
}

// addNew adds what the ledger lacks and records it as a repeated open does.
func addNew(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, inc authz.Incident, found *collector, now time.Time) (int, error) {
	added, err := addFound(ctx, az, inc, found, now)
	if err != nil || added == 0 {
		return added, err
	}
	_, err = recordOpened(ctx, az, caller, inc, found, true, added)
	return added, err
}

// accessOfIncident rebuilds what opening inc authorized, for a caller already
// authorized for it. domain.ErrNotFound means there is nothing to list again: the
// scope is gone, or an account is contained or no longer the owning org's alone.
func accessOfIncident(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, inc authz.Incident) (incidentAccess, error) {
	out := incidentAccess{caller: caller, kind: inc.ScopeKind, scopeID: inc.ScopeID, org: inc.OrgID}
	var err error
	if inc.ScopeKind == domain.IncidentScopeAccount {
		if inc.OrgID != "" {
			if _, err = az.ResolveChain(ctx, domain.Scope{Org: inc.OrgID}); err != nil {
				return out, err
			}
		}
		target := domain.PrincipalID(inc.ScopeID)
		if out.account, err = az.AccountByPrincipal(ctx, target); err != nil {
			return out, err
		}
		grants, err := az.GrantsForResetTarget(ctx, target)
		if err != nil {
			return out, err
		}
		if out.footprint, err = az.PrincipalFootprintOrgs(ctx, target); err != nil {
			return out, err
		}
		// The caller was authorized for the owning org. An account that has reached
		// further since then needs more, so opening it again decides.
		org, instanceCap, orgs := classifyResetTarget(grants, out.footprint)
		if instanceCap || inc.OrgID != "" && (orgs != 1 || domain.OrgID(org) != inc.OrgID) {
			return out, domain.ErrNotFound
		}
		return out, nil
	}
	project := ""
	switch inc.ScopeKind {
	case domain.IncidentScopeProject:
		project = inc.ScopeID
	case domain.IncidentScopeAdapter:
		project, out.adapterID, _ = strings.Cut(inc.ScopeID, "/")
	}
	out.scope = domain.Scope{Org: inc.OrgID, Project: domain.ProjectID(project)}
	_, err = az.ResolveChain(ctx, out.scope)
	return out, err
}

func newItemsRefusal(added int) error {
	return &detailErr{
		err:    fmt.Errorf("%w: %d new items appeared in the incident's scope", domain.ErrConflict, added),
		detail: fmt.Sprintf("%d new item(s) appeared since the incident was last listed and were added to it; nothing else was done. List the open items again and check them", added),
	}
}

// openItemIDs reads the ids of every open item of the incident, page by page.
func openItemIDs(ctx context.Context, az *authz.TxAuthorizer, incidentID string) ([]string, error) {
	var ids []string
	after := ""
	for {
		page, err := az.IncidentItems(ctx, incidentID, after, resumePage, true)
		if err != nil {
			return nil, err
		}
		for _, it := range page {
			ids = append(ids, it.ID)
		}
		if len(page) < resumePage {
			return ids, nil
		}
		after = page[len(page)-1].ID
	}
}

// runItem is one item's intent, owner call and outcome.
func (s *Incidents) runItem(ctx context.Context, actor Actor, incidentID, itemID string, res *ResumeResult) error {
	var item authz.IncidentItem
	var owner IncidentOwner
	skip, gone := false, false
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		caller, inc, err := s.incidentByID(ctx, az, actor, incidentID, s.now())
		if err != nil {
			return err
		}
		item, err = az.IncidentItemByID(ctx, inc.ID, itemID)
		// A later abandoned cleanup gives its item a new id: the snapshotted one
		// changed under this run, which is not a missing incident.
		if gone = errors.Is(err, domain.ErrNotFound); gone {
			return nil
		}
		if err != nil {
			return err
		}
		owner = s.Owners[item.OwnerFunction]
		// An unread-source marker names no object an owner could act on: asking the
		// owner about it would let a "nothing to resume" answer clear the marker.
		if !item.Outcome.Open() || owner == nil || inc.Status != domain.IncidentOpen || item.ObjectKind == domain.ObjectKindEnumeration {
			skip = true
			return nil
		}
		e, err := incidentEvent(ctx, audit.EventIncidentItemIntent, caller.Principal, inc.ID, audit.OutcomeIntent, itemPayload(item))
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return err
	}
	if gone {
		res.Stale++
		return nil
	}
	if skip {
		if (owner == nil || item.ObjectKind == domain.ObjectKindEnumeration) && item.Outcome.Open() {
			res.Skipped++
		}
		return nil
	}
	res.Examined++

	// The owner commits its own change in its own transaction. Whatever it
	// reports, only OwnerConfirmed can become done.
	// Every audit event an owner writes joins the incident through its id.
	wire := audit.FromContext(ctx)
	wire.CorrelationID = incidentID
	result, ownerErr := owner(audit.WithContext(ctx, wire), actor, item)
	if ownerErr != nil {
		// The ledger records only the closed reason; the log gets ids and a
		// classification, never the owner's error text, which the owner controls.
		log := s.Log
		if log == nil {
			log = slog.Default()
		}
		log.Error("incident owner reported an error", "incident", incidentID, "item", item.ID, "owner", item.OwnerFunction, "class", ownerErrClass(ownerErr))
		result = OwnerUnconfirmed
	}

	return tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		now := s.now()
		caller, inc, err := s.incidentByID(ctx, az, actor, incidentID, now)
		if err != nil {
			return err
		}
		next, reason, outcome, resultName := domain.ItemUnknown, domain.ReasonOwnerUnconfirmed, audit.OutcomeUnknown, "unknown"
		switch result {
		case OwnerConfirmed:
			next, reason, outcome, resultName = domain.ItemDone, domain.ReasonNone, audit.OutcomeSuccess, "done"
		case OwnerBlocked:
			next, reason, outcome, resultName = domain.ItemBlocked, domain.ReasonNeedsAnotherOperator, audit.OutcomeDenied, "blocked"
		case OwnerFailed:
			// A definite refusal keeps the item's open outcome and records the closed
			// reason owner_failed on the row, so a surface can tell a refused item from
			// one that has not run yet. Resume still runs it again, and a later
			// confirmation writes done with no reason.
			// Only a pending item pairs with owner_failed; an unknown or blocked item
			// keeps the reason it already has.
			next, reason, outcome, resultName = item.Outcome, domain.ReasonOwnerFailed, audit.OutcomeFailure, string(item.Outcome)
		}
		rowReason := reason
		if result == OwnerFailed && item.Outcome != domain.ItemPending {
			rowReason = item.Reason
		}
		applied, err := az.TransitionIncidentItem(ctx, authz.ItemTransition{
			ID: item.ID, IncidentID: inc.ID, ExpectedVersion: item.RowVersion, Outcome: next, Reason: rowReason, At: now,
		})
		if err != nil {
			return err
		}
		switch {
		case !applied:
			// The ledger row moved or the incident closed while the owner ran. The
			// item keeps its recorded state and the trail says the result is unknown.
			outcome, resultName = audit.OutcomeUnknown, "unknown"
			reason = domain.ReasonOwnerUnconfirmed
			res.Stale++
		case result == OwnerConfirmed:
			res.Confirmed++
		case result == OwnerBlocked:
			res.Blocked++
		case result == OwnerFailed:
			res.Failed++
		default:
			res.Unconfirmed++
		}
		payload := itemPayload(item)
		payload["result"], payload["reason"] = resultName, reasonPayload(reason)
		e, err := incidentEvent(ctx, audit.EventIncidentItemOutcome, caller.Principal, inc.ID, outcome, payload)
		if err != nil {
			return err
		}
		return az.RecordAuthEvent(ctx, e)
	})
}

// ownerErrClass names an owner failure for the log without repeating its text.
func ownerErrClass(err error) string {
	switch {
	case errors.Is(err, context.DeadlineExceeded):
		return "deadline"
	case errors.Is(err, context.Canceled):
		return "canceled"
	case errors.Is(err, domain.ErrNotFound):
		return "not_found"
	case errors.Is(err, domain.ErrConflict):
		return "conflict"
	case errors.Is(err, domain.ErrUnauthorized):
		return "unauthorized"
	}
	return "owner_error"
}

// ownIncident reports whether the caller is the account an incident was opened
// on. That person neither attests nor closes their own containment.
func ownIncident(caller authz.Identity, inc authz.Incident) bool {
	return inc.ScopeKind == domain.IncidentScopeAccount && inc.ScopeID == string(caller.Principal)
}

// attestable reports whether an operator may attest an item. Attested is for what
// Hikyo cannot observe (Vocabulary, O6 A): an upstream revocation, a consumer
// adopting a replacement, and a linked identity at its provider. An item Hikyo
// can observe, such as a factor row that still exists, is resolved only by an
// owner re-check that confirms it, and a blocked item needs the operator who
// holds its capability, so neither is attestable.
func attestable(it authz.IncidentItem) bool {
	// An enumeration marker stands for objects that were never listed, so no
	// operator statement can resolve it, except the cut of a member's linked
	// identities: those are resolved at the identity provider, which the operator
	// attests for the person the marker names.
	if it.Outcome == domain.ItemBlocked {
		return false
	}
	if it.ObjectKind == domain.ObjectKindEnumeration {
		return it.OwnerFunction == domain.OwnerExternalIdentity
	}
	if it.Reason == domain.ReasonUpstreamNotObservable {
		return true
	}
	switch it.OwnerFunction {
	case domain.OwnerAdapterUpstream, domain.OwnerDynamicUpstream, domain.OwnerConsumerAdoption,
		domain.OwnerExternalIdentity:
		return true
	}
	return false
}

// Attest records that an operator states an open item resolved outside Hikyo
// (an upstream revocation, a consumer adopting a new credential). It records who
// and when and carries no evidence text. Only an attestable item can be attested
// (see attestable), and the account an incident was opened on cannot attest its
// own items.
func (s *Incidents) Attest(ctx context.Context, actor Actor, incidentID, itemID string) error {
	var stale error
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		now := s.now()
		caller, inc, err := s.incidentByID(ctx, az, actor, incidentID, now)
		if err != nil {
			return err
		}
		item, err := az.IncidentItemByID(ctx, inc.ID, itemID)
		if err != nil {
			return err
		}
		if ownIncident(caller, inc) {
			return domain.ErrNotFound
		}
		if !item.Outcome.Open() || inc.Status != domain.IncidentOpen {
			return fmt.Errorf("%w: item is not open", domain.ErrConflict)
		}
		if !attestable(item) {
			return fmt.Errorf("%w: item is not attestable; only an outcome Hikyo cannot observe is", domain.ErrConflict)
		}
		reason := domain.ReasonNone
		if item.Reason == domain.ReasonUpstreamNotObservable {
			reason = item.Reason
		}
		e, err := incidentEvent(ctx, audit.EventIncidentItemIntent, caller.Principal, inc.ID, audit.OutcomeIntent, itemPayload(item))
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, e); err != nil {
			return err
		}
		ok, err := az.TransitionIncidentItem(ctx, authz.ItemTransition{
			ID: item.ID, IncidentID: inc.ID, ExpectedVersion: item.RowVersion, Outcome: domain.ItemAttested,
			Reason: reason, AttestedBy: caller.Principal, At: now,
		})
		if err != nil {
			return err
		}
		outcome, result := audit.OutcomeSuccess, "attested"
		if !ok {
			outcome, result = audit.OutcomeUnknown, "unknown"
		}
		payload := itemPayload(item)
		payload["result"], payload["reason"] = result, reasonPayload(reason)
		if !ok {
			payload["reason"] = reasonPayload(domain.ReasonOwnerUnconfirmed)
		}
		oe, err := incidentEvent(ctx, audit.EventIncidentItemOutcome, caller.Principal, inc.ID, outcome, payload)
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, oe); err != nil {
			return err
		}
		if !ok {
			// The unknown result is committed; the caller is told the row moved.
			stale = fmt.Errorf("%w: item changed while attesting", domain.ErrConflict)
			return nil
		}
		if item.ObjectKind == domain.ObjectKindEnumeration && item.OwnerFunction == domain.OwnerExternalIdentity {
			return listUnlistedIdentities(ctx, az, caller.Principal, inc.ID, domain.PrincipalID(item.ObjectID), item.Scope, now)
		}
		return nil
	})
	if err != nil {
		return err
	}
	return stale
}

// Close closes an incident. With open items it needs the explicit residual
// status, which lists them; a clean close with open items is refused.
func (s *Incidents) Close(ctx context.Context, actor Actor, id string, withResiduals bool) (IncidentView, error) {
	var out IncidentView
	// The scope is listed again before the incident ends, as before it continues: no
	// listed kind of credential may outlive it unseen, and neither may a replacement
	// whose maker came under suspicion after somebody attested it. The transaction that
	// closes lists again itself, so nothing slips in between.
	//
	// shortcut: SCIM credentials come from a tenant reader with its own transaction, so
	// one a responder makes right before the close is not seen; upgrade when that reader
	// can run in the closing transaction.
	covered, later, err := s.relist(ctx, actor, id)
	if err != nil {
		return out, err
	}
	var tenant []incidentCandidate
	for _, c := range closeStops(covered, later) {
		if c.tenant {
			tenant = append(tenant, c)
		}
	}
	if s.AfterSnapshot != nil {
		s.AfterSnapshot()
	}
	added := 0
	err = tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		now := s.now()
		caller, inc, err := s.incidentByID(ctx, az, actor, id, now)
		if err != nil {
			return err
		}
		if ownIncident(caller, inc) {
			return domain.ErrNotFound
		}
		if inc.Status != domain.IncidentOpen {
			return fmt.Errorf("%w: incident is already closed", domain.ErrConflict)
		}
		stops := &collector{cands: tenant, census: covered.census}
		found, err := s.listAgain(ctx, r, az, caller, inc, now)
		if err != nil {
			return err
		}
		if found != nil {
			nowCovered, nowLater := splitListing(inc, found)
			stops = &collector{cands: slices.Concat(closeStops(nowCovered, nowLater), tenant), census: found.census}
		}
		if added, err = addNew(ctx, az, caller, inc, stops, now); err != nil || added > 0 {
			return err
		}
		counts, err := az.IncidentItemCounts(ctx, inc.ID)
		if err != nil {
			return err
		}
		open := counts[domain.ItemPending] + counts[domain.ItemUnknown] + counts[domain.ItemBlocked]
		// Every refusal comes before anything is written, and each returns an error so
		// the transaction rolls back (a handover is never committed by a refused close).
		if open > 0 && !withResiduals {
			return ErrIncidentOpenItems
		}
		// A contained principal is released through its incident's ledger and nothing
		// else, so closing (with residuals too) would strand it contained for good. One
		// that another open incident also recorded contained is handed to that incident
		// (containment itself untouched); one nobody else holds must be released first.
		handed, err := az.HandOverContainedPrincipals(ctx, inc.ID, now)
		if err != nil {
			return err
		}
		held, err := az.CountPrincipalsContainedBy(ctx, inc.ID)
		if err != nil {
			return err
		}
		if held > 0 {
			return fmt.Errorf("%w: the incident still holds %d contained principal(s); release them first", domain.ErrConflict, held)
		}
		for _, h := range handed {
			e, err := incidentEvent(ctx, audit.EventIncidentPrincipalContained, caller.Principal, h.ToIncident, audit.OutcomeSuccess,
				audit.Payload{"principal": string(h.Principal)})
			if err != nil {
				return err
			}
			if err := az.RecordAuthEvent(ctx, e); err != nil {
				return err
			}
		}
		status := domain.IncidentClosed
		residuals := []string{}
		if open > 0 {
			status = domain.IncidentClosedWithResiduals
			after := ""
			for len(residuals) < audit.MaxIncidentResiduals {
				page, err := az.IncidentItems(ctx, inc.ID, after, authz.MaxIncidentPage, true)
				if err != nil {
					return err
				}
				for _, it := range page {
					if len(residuals) < audit.MaxIncidentResiduals {
						residuals = append(residuals, it.ID)
					}
				}
				if len(page) < authz.MaxIncidentPage {
					break
				}
				after = page[len(page)-1].ID
			}
		}
		ok, err := az.CloseIncident(ctx, inc.ID, inc.RowVersion, status, caller.Principal, now)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: incident changed while closing", domain.ErrConflict)
		}
		payload := countsPayload(counts)
		payload["status"], payload["residuals"] = string(status), residuals
		// The list is bounded; the open items past the bound are counted, so the
		// event never reads as the complete residual set when it is not.
		payload["residuals_omitted"] = max(0, int(open)-len(residuals))
		e, err := incidentEvent(ctx, audit.EventIncidentClosed, caller.Principal, inc.ID, audit.OutcomeSuccess, payload)
		if err != nil {
			return err
		}
		if err := az.RecordAuthEvent(ctx, e); err != nil {
			return err
		}
		inc.Status, inc.ClosedBy, inc.ClosedAt = status, caller.Principal, now
		refused, err := az.IncidentRefusedCount(ctx, inc.ID)
		if err != nil {
			return err
		}
		out = IncidentView{Incident: inc, Counts: counts, Refused: refused}
		return nil
	})
	if err != nil {
		return IncidentView{}, err
	}
	if added > 0 {
		return IncidentView{}, newItemsRefusal(added)
	}
	return out, nil
}

// NonTerminalLeases lists one page of dynamic leases that are not revoked,
// expired or failed, in id order. A project scope lists that project's leases
// and needs credential-reset at its org; the empty scope lists every org's and
// needs credential-reset at instance scope.
func (s *Incidents) NonTerminalLeases(ctx context.Context, actor Actor, scope domain.Scope, afterID string, limit int) ([]store.DynamicLeaseRef, error) {
	if limit < 1 || limit > authz.MaxIncidentPage || scope.Env != "" || scope.Org == "" && scope.Project != "" {
		return nil, domain.ErrInvalid
	}
	now := s.now()
	var out []store.DynamicLeaseRef
	err := tx.Write(ctx, s.DB, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, now)
		if err != nil {
			return err
		}
		az.SetClock(now)
		if scope == (domain.Scope{}) {
			proof, err := az.Authorize(ctx, caller, authz.OpIncidentLeasesInstance, domain.Scope{})
			if err != nil {
				return err
			}
			out, err = r.Dynamic().ListNonTerminalLeasesInInstance(ctx, proof, afterID, limit)
			return err
		}
		if scope.Project == "" {
			return domain.ErrInvalid
		}
		proof, err := az.Authorize(ctx, caller, authz.OpIncidentLeasesProject, scope)
		if err != nil {
			return err
		}
		out, err = r.Dynamic().ListNonTerminalLeasesInProject(ctx, proof, afterID, limit)
		return err
	})
	return out, err
}

// DelegationsInOrg lists one page of the live developer delegations minted
// inside an org, of every principal, in id order. It needs credential-reset at
// the org.
func (s *Incidents) DelegationsInOrg(ctx context.Context, actor Actor, org domain.OrgID, afterID string, limit int) ([]authz.DeveloperCredential, error) {
	if org == "" || limit < 1 || limit > authz.MaxIncidentPage {
		return nil, domain.ErrInvalid
	}
	now := s.now()
	var out []authz.DeveloperCredential
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, now)
		if err != nil {
			return err
		}
		az.SetClock(now)
		if _, err := az.Authorize(ctx, caller, authz.OpIncidentOrg, domain.Scope{Org: org}); err != nil {
			return err
		}
		out, err = az.LiveDeveloperCredentialsInOrg(ctx, org, "", afterID, limit, now)
		return err
	})
	return out, err
}
