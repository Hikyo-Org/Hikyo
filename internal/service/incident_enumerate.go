package service

import (
	"context"
	"errors"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// Incident enumeration (incident-containment ADR, "Enumerating unresolved
// cleanup"). Every source reuses an existing reader: the grant and rule census,
// the session, developer-credential, service-account, machine-credential,
// invitation, linked-identity, factor and passkey readers on the resolution
// surface, the existing adapter, dynamic-provider and SCIM service readers, and
// the two new bounded lease and delegation listings. An object whose owner
// capability the caller lacks is listed as blocked, not read on the caller's
// behalf and not omitted.
//
// Grants and rules are census, not work: they decide the footprint and appear as
// counts. Containment keeps them and release never regrants (O1 B, O4 A), so no
// item revokes one.
//
// Every row carries Hikyo ids and closed vocabulary only. Names, issuers,
// subjects, usernames, addresses and adapter names never reach the ledger.

const (
	// maxSourceItems bounds one source's rows. A source with more is recorded
	// with an unknown, enumeration-truncated item so the ledger never claims a
	// complete census it did not take.
	maxSourceItems = 2000
	// maxScanPages bounds how many pages a filtered scan reads.
	maxScanPages = 20
	// maxLookups bounds the per-row follow-up reads one enumeration makes inside
	// its authorizing transaction (a selection, containment, grant, footprint,
	// account and linked-identity read per member, a credential read per service
	// account, a read per page of a member's rotations, and an account check per
	// member the rotation listing did not reach). When it is spent the source
	// stops and records an enumeration_truncated item.
	maxLookups = 4000
)

// IncidentCensus counts the access rows the enumeration read. They decide the
// footprint; no item revokes them.
type IncidentCensus struct {
	Grants int
	Rules  int
}

// incidentCandidate is one row the enumeration found.
type incidentCandidate struct {
	owner, kind, id, scope string
	outcome                domain.ItemOutcome
	reason                 domain.ItemReason
	// unread marks a source the caller may not read, not an object.
	unread bool
	// maker and made are who issued a machine credential and when, as the server
	// recorded them.
	maker domain.PrincipalID
	made  time.Time
	// tenant marks an object a tenant reader found, in a transaction of its own.
	tenant bool
}

// tenantRead is one existing tenant reader to run after the proofless step. The
// owner capabilities are probed in the authorizing transaction, so each item the
// tenant reader finds is pending only when the caller holds its owner's
// capability and blocked otherwise.
type tenantRead struct {
	source string
	scope  domain.Scope
	// adapterID narrows an adapter incident to its one adapter.
	adapterID string
	// verify makes a missing object an answer of not found.
	verify bool
	// configure and credentialRevoke are the owner capabilities of the items the
	// reader lists: pausing and moving targets, clearing or revoking credentials.
	configure        bool
	credentialRevoke bool
}

// adapterJobFailed is the adapter outbox state of a job that ended without
// success; the adapter store has no exported constant for it.
const adapterJobFailed = "failed"

const (
	srcAdapters = "adapters"
	srcDynamic  = "dynamic"
	srcSCIM     = "scim"
)

type collector struct {
	cands  []incidentCandidate
	seen   map[string]bool
	reads  []tenantRead
	census IncidentCensus
	// probed remembers each capability probe by operation and scope, so a source
	// with many objects under one scope asks once.
	probed  map[string]bool
	lookups int
	budget  int
	// rotationRows counts the rotation items the whole enumeration listed, across
	// every member an org incident selects, so one source's cap holds for the
	// source and not per member. rotationsCut records that the cap was reached.
	rotationRows int
	rotationsCut bool
}

func newCollector(budget int) *collector {
	if budget <= 0 {
		budget = maxLookups
	}
	return &collector{seen: map[string]bool{}, probed: map[string]bool{}, budget: budget}
}

// spend takes n lookups from the enumeration's budget. It reports false, and
// takes nothing, when the budget cannot cover them.
func (c *collector) spend(n int) bool {
	if c.lookups+n > c.budget {
		return false
	}
	c.lookups += n
	return true
}

// holds reports whether the caller holds an owner's capability at a scope,
// without recording an operation or a denial, asking once per operation and scope.
func (c *collector) holds(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, op authz.Operation, scope domain.Scope) (bool, error) {
	key := string(op) + "\x00" + renderScope(scope)
	if v, ok := c.probed[key]; ok {
		return v, nil
	}
	var v bool
	var err error
	if scope == (domain.Scope{}) {
		v, err = az.HoldsInstanceCapability(ctx, caller, op)
	} else {
		v, err = az.CallerHolds(ctx, caller, op, scope)
	}
	if err != nil {
		return false, err
	}
	c.probed[key] = v
	return v, nil
}

func (c *collector) add(owner, kind, id string, scope domain.Scope, holds bool) {
	outcome, reason := domain.ItemPending, domain.ReasonNone
	if !holds {
		outcome, reason = domain.ItemBlocked, domain.ReasonNeedsAnotherOperator
	}
	c.put(incidentCandidate{owner: owner, kind: kind, id: id, scope: renderScope(scope), outcome: outcome, reason: reason})
}

func (c *collector) put(x incidentCandidate) {
	key := x.owner + "\x00" + x.kind + "\x00" + x.id
	if c.seen[key] {
		return
	}
	c.seen[key] = true
	c.cands = append(c.cands, x)
}

// unknown records an object whose state Hikyo cannot observe.
func (c *collector) unknown(owner, kind, id string, scope domain.Scope, reason domain.ItemReason) {
	c.put(incidentCandidate{owner: owner, kind: kind, id: id, scope: renderScope(scope), outcome: domain.ItemUnknown, reason: reason})
}

// truncated records that a source held more rows than the ledger takes.
func (c *collector) truncated(owner, id string, scope domain.Scope) {
	c.unknown(owner, domain.ObjectKindEnumeration, id, scope, domain.ReasonEnumerationTruncated)
}

// outOfScope lists, for one scope, what no workflow revokes. The five classes
// are the ADR's list and are the same for every scope kind: delivered plaintext,
// local copies, running processes, external sessions and issued certificates in
// use all outlive any one scope's cleanup.
func (c *collector) outOfScope(id string, scope domain.Scope) {
	for _, o := range []struct {
		kind   string
		reason domain.ItemReason
	}{
		{domain.ObjectKindDeliveredPlaintext, domain.ReasonDeliveredPlaintext},
		{domain.ObjectKindLocalCopy, domain.ReasonLocalCopy},
		{domain.ObjectKindRunningProcess, domain.ReasonRunningProcess},
		{domain.ObjectKindExternalSession, domain.ReasonExternalSession},
		{domain.ObjectKindIssuedCertificate, domain.ReasonIssuedCertificateUsed},
	} {
		c.put(incidentCandidate{owner: domain.OwnerNone, kind: o.kind, id: id, scope: renderScope(scope), outcome: domain.ItemOutOfScope, reason: o.reason})
	}
}

// blockedSource records a whole source the caller may not read.
func (c *collector) blockedSource(owner, kind, id string, scope domain.Scope) {
	c.put(incidentCandidate{owner: owner, kind: kind, id: id, scope: renderScope(scope), outcome: domain.ItemBlocked, reason: domain.ReasonNeedsAnotherOperator, unread: true})
}

// noRevokeOwner records an object Hikyo holds and cannot remove administratively
// today (a linked identity, a factor, a passkey). It stays open: no owner confirms
// its removal. Only a linked identity can be attested resolved; a factor or a
// passkey cannot, because Hikyo can observe whether it is still there (attestable).
func (c *collector) noRevokeOwner(owner, kind, id string, scope domain.Scope) {
	c.unknown(owner, kind, id, scope, domain.ReasonNoRevokeOwner)
}

// pageDeveloperCredentials scans one org's live delegations in id order. keep
// narrows them; it reports whether the scan stopped early.
func pageDeveloperCredentials(ctx context.Context, az *authz.TxAuthorizer, org domain.OrgID, authority domain.PrincipalID, now time.Time,
	keep func(authz.DeveloperCredential) bool, add func(authz.DeveloperCredential) error) (bool, error) {
	after, kept := "", 0
	for page := 0; page < maxScanPages; page++ {
		rows, err := az.LiveDeveloperCredentialsInOrg(ctx, org, authority, after, authz.MaxIncidentPage, now)
		if err != nil {
			return false, err
		}
		for _, c := range rows {
			if !keep(c) {
				continue
			}
			if kept >= maxSourceItems {
				return true, nil
			}
			kept++
			if err := add(c); err != nil {
				return false, err
			}
		}
		if len(rows) < authz.MaxIncidentPage {
			return false, nil
		}
		after = rows[len(rows)-1].ID
	}
	return true, nil
}

// rotationLister reads the live scheduled rotations whose recorded authority
// principal is a given account (#1471). An org-bounded incident reads its own org;
// an incident that spans orgs needs, and has, instance scope. An account incident
// whose footprint is one org lists only that org's rotations: a rotation in an org
// the account no longer belongs to has lost its recorded authority and halts by
// effect at its next gate (the executor reads the grants, which a contained
// principal does not load). Each is halted under the credential-reset the incident
// was opened with, so the opener holds the owner's capability by construction.
type rotationLister struct {
	read  func(context.Context, authz.Proof, domain.PrincipalID, string, int) ([]store.RotationAuthorityRef, error)
	proof authz.Proof
	scope domain.Scope
}

func newRotationLister(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, a incidentAccess) (rotationLister, error) {
	l := rotationLister{read: r.Rotations().ListByAuthorityInInstance, scope: domain.Scope{}}
	op := authz.OpIncidentRotationsInstance
	if a.org != "" {
		l.read, l.scope, op = r.Rotations().ListByAuthorityInOrg, domain.Scope{Org: a.org}, authz.OpIncidentRotationsOrg
	}
	proof, err := az.Authorize(ctx, a.caller, op, l.scope)
	l.proof = proof
	return l, err
}

// page adds the target's rotations as ledger items, spending one lookup per page
// read from the budget and marking the source truncated when it runs out.
func (l rotationLister) page(ctx context.Context, a incidentAccess, target domain.PrincipalID, c *collector) error {
	after := ""
	for {
		if c.rotationsCut {
			return nil
		}
		if !c.spend(1) {
			c.truncated(domain.OwnerRotationHalt, string(target), l.scope)
			return nil
		}
		rows, err := l.read(ctx, l.proof, target, after, authz.MaxIncidentPage)
		if err != nil {
			return err
		}
		for _, x := range rows {
			if c.rotationRows >= maxSourceItems {
				// One scope row for the source, since the cap is the source's: it covers this
				// member's remaining rotations and those of every member the listing reaches
				// after it. If the budget or the account cap stops the listing later,
				// truncateUnreachedRotations still names the members it did not reach.
				c.rotationsCut = true
				c.truncated(domain.OwnerRotationHalt, a.scopeID, l.scope)
				return nil
			}
			c.rotationRows++
			c.add(domain.OwnerRotationHalt, domain.ObjectKindRotation, x.ID,
				domain.Scope{Org: domain.OrgID(x.OrgID), Project: domain.ProjectID(x.ProjectID), Env: domain.EnvID(x.EnvironmentID)}, true)
		}
		if len(rows) < authz.MaxIncidentPage {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

// collect runs every proofless reader the target's scope names, inside the
// authorizing transaction, and records which tenant readers still have to run.
func (s *Incidents) collect(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, a incidentAccess, now time.Time) (*collector, error) {
	c := newCollector(s.MaxLookups)
	var err error
	switch a.kind {
	case domain.IncidentScopeAccount:
		if err = s.collectAccount(ctx, az, a, now, c); err == nil {
			var l rotationLister
			if l, err = newRotationLister(ctx, r, az, a); err == nil {
				err = l.page(ctx, a, domain.PrincipalID(a.scopeID), c)
			}
		}
	case domain.IncidentScopeOrg:
		err = s.collectOrg(ctx, r, az, a, now, c)
	case domain.IncidentScopeProject:
		err = s.collectProject(ctx, r, az, a, now, c)
	case domain.IncidentScopeAdapter:
		err = s.collectAdapter(ctx, az, a, c)
	}
	if err != nil {
		return nil, err
	}
	return c, nil
}

func (s *Incidents) collectAccount(ctx context.Context, az *authz.TxAuthorizer, a incidentAccess, now time.Time, c *collector) error {
	target := domain.PrincipalID(a.scopeID)
	instance := domain.Scope{}

	// Grants and rules are census: they decided the footprint and are counted.
	// Containment keeps them, so neither becomes a work item.
	grants, err := az.GrantRowsForPrincipal(ctx, target)
	if err != nil {
		return err
	}
	// Rules are counted from the stored rows of the footprint orgs, which are not
	// gated on privacy or containment: a contained or restricted target is exactly
	// when the count matters, and the gated rule reader answers none then.
	rules := 0
	for _, org := range a.footprint {
		if org == "" || (a.org != "" && org != a.org) {
			continue
		}
		n, err := az.IncidentRuleCount(ctx, org, target)
		if err != nil {
			return err
		}
		rules += int(n)
	}
	c.census = IncidentCensus{Grants: len(grants), Rules: rules}

	// The target itself is contained first: the principal state is what fences
	// sign-in and every later mint, and release never revives the rest.
	if _, err := az.AccountByPrincipal(ctx, target); err == nil {
		ok, err := s.memberCanContain(ctx, az, a.caller, c, target)
		if err != nil {
			return err
		}
		c.add(domain.OwnerAccountContain, domain.ObjectKindAccount, string(target), instance, ok)
	} else if !errors.Is(err, domain.ErrNotFound) {
		return err
	}

	// Ending a person's sessions and delegations is the credential-reset
	// operation the incident itself was authorized under (O2: a holder who can
	// reset a password could already end that person's sessions), so the opener
	// holds those owners' capability by construction and no per-row probe applies.
	sessions, err := az.SessionsForPrincipal(ctx, target)
	if err != nil {
		return err
	}
	for i, ss := range sessions {
		if i >= maxSourceItems {
			c.truncated(domain.OwnerSessionRevoke, a.scopeID, instance)
			break
		}
		c.add(domain.OwnerSessionRevoke, domain.ObjectKindSession, ss.ID, instance, true)
	}

	orgs := a.footprint
	if a.org != "" {
		orgs = []domain.OrgID{a.org}
	}
	for _, org := range orgs {
		stopped, err := pageDeveloperCredentials(ctx, az, org, target, now,
			func(authz.DeveloperCredential) bool { return true },
			func(d authz.DeveloperCredential) error { return s.addDeveloperCredential(ctx, az, a.caller, c, d) })
		if err != nil {
			return err
		}
		if stopped {
			c.truncated(domain.OwnerDeveloperRevoke, string(org), domain.Scope{Org: org})
		}
	}

	// Linked identities, the TOTP factor and passkeys: Hikyo holds them and has
	// no administrative removal, so each is an open ledger item, not a pending
	// revocation (ADR, Credential replacement). An operator can attest only a
	// linked identity resolved (noRevokeOwner).
	identities, err := az.ExternalIdentitiesForAccount(ctx, a.account.ID)
	if err != nil {
		return err
	}
	for i, x := range identities {
		if i >= maxSourceItems {
			c.truncated(domain.OwnerExternalIdentity, a.scopeID, instance)
			break
		}
		c.noRevokeOwner(domain.OwnerExternalIdentity, domain.ObjectKindExternalIdentity, x.ID, instance)
	}
	totp, err := az.ConfirmedTOTP(ctx, a.account.ID)
	switch {
	case err == nil:
		c.noRevokeOwner(domain.OwnerFactorRemoval, domain.ObjectKindTOTPFactor, totp.ID, instance)
	case !errors.Is(err, domain.ErrNotFound):
		return err
	}
	passkeys, err := az.WebAuthnCredentialsForAccount(ctx, a.account.ID)
	if err != nil {
		return err
	}
	for i, k := range passkeys {
		if i >= maxSourceItems {
			c.truncated(domain.OwnerFactorRemoval, a.scopeID, instance)
			break
		}
		if k.Disabled {
			continue
		}
		c.noRevokeOwner(domain.OwnerFactorRemoval, domain.ObjectKindPasskey, k.ID, instance)
	}

	// The created-by relation of the offboarding report: machine principals the
	// account created are listed, not revoked unless selected.
	after, seen := "", 0
	for {
		rows, err := az.ServiceAccountsCreatedBy(ctx, target, a.org, after, authz.MaxIncidentPage)
		if err != nil {
			return err
		}
		for _, sa := range rows {
			if seen >= maxSourceItems {
				c.truncated(domain.OwnerServiceAccountReview, a.scopeID, instance)
				rows = nil
				break
			}
			seen++
			scope := domain.Scope{Org: sa.Org, Project: sa.Project}
			ok, err := c.holds(ctx, az, a.caller, authz.OpServiceAccountDelete, scope)
			if err != nil {
				return err
			}
			c.add(domain.OwnerServiceAccountReview, domain.ObjectKindServiceAccount, sa.ID, scope, ok)
		}
		if len(rows) < authz.MaxIncidentPage {
			break
		}
		after = rows[len(rows)-1].ID
	}

	c.outOfScope(a.scopeID, instance)
	return nil
}

func (s *Incidents) addDeveloperCredential(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, c *collector, d authz.DeveloperCredential) error {
	// An org-level delegation is revoked under the credential-reset the incident
	// was authorized with; a project-level one needs the project owner's revoke.
	ok := true
	if d.Scope.Project != "" {
		var err error
		ok, err = c.holds(ctx, az, caller, authz.OpDeveloperCredentialRevokeProject, domain.Scope{Org: d.Scope.Org, Project: d.Scope.Project})
		if err != nil {
			return err
		}
	}
	c.add(domain.OwnerDeveloperRevoke, domain.ObjectKindDeveloperCred, d.ID, d.Scope, ok)
	return nil
}

// memberCanContain reports whether the caller may contain one org member: the
// same classification credential-reset applies. A target with an instance grant
// is host-local, one whose footprint is exactly one org needs credential-reset
// there, and one whose footprint is several orgs or none needs instance scope.
func (s *Incidents) memberCanContain(ctx context.Context, az *authz.TxAuthorizer, caller authz.Identity, c *collector, p domain.PrincipalID) (bool, error) {
	grants, err := az.GrantsForResetTarget(ctx, p)
	if err != nil {
		return false, err
	}
	footprint, err := az.PrincipalFootprintOrgs(ctx, p)
	if err != nil {
		return false, err
	}
	org, instanceCap, orgCount := classifyResetTarget(grants, footprint)
	switch {
	case instanceCap:
		return false, nil
	case orgCount == 1:
		return c.holds(ctx, az, caller, authz.OpIncidentOrg, domain.Scope{Org: domain.OrgID(org)})
	}
	return c.holds(ctx, az, caller, authz.OpIncidentInstance, domain.Scope{})
}

// addMemberIdentities lists one member's linked identities while the org's identity
// rows stay under the source cap. A member whose identities no longer fit gets one
// truncation row keyed to that member, so release stays decidable per member:
// attesting it covers that member's unlisted identities and holds no other member.
// It returns the running count of identity rows.
func (c *collector) addMemberIdentities(p domain.PrincipalID, identities []authz.ExternalIdentity, used int, scope domain.Scope) int {
	if used+len(identities) > maxSourceItems {
		if len(identities) > 0 {
			c.truncated(domain.OwnerExternalIdentity, string(p), scope)
		}
		return used
	}
	for _, x := range identities {
		c.noRevokeOwner(domain.OwnerExternalIdentity, domain.ObjectKindExternalIdentity, x.ID, scope)
	}
	return used + len(identities)
}

// tailCheckLookups is what one isAccount check of the truncation tail costs: one
// read of the selection (selectedAccount).
const tailCheckLookups = 1

// truncateUnreachedRotations records, for each member the lookup budget or the
// source cap never reached, an open truncation row under the rotation owner: the
// member's rotations were not checked. Past the cap one row at the scope's own id
// covers the members left over, so the cut is never silent and the row count stays
// bounded. A member already reached was read and is skipped, and so is a
// principal the incident does not select (a service account or a machine holds
// grants but owns no scheduled rotation), which isAccount tells.
//
// shortcut: one account check (tailCheckLookups) per unreached candidate,
// each charged to the lookup budget (past it one scope row covers the rest),
// upgrade to a batched read when an org has far more unreached non-accounts than
// accounts.
func (c *collector) truncateUnreachedRotations(rest []domain.PrincipalID, reached map[domain.PrincipalID]bool, scopeID string, scope domain.Scope, isAccount func(domain.PrincipalID) (bool, error)) error {
	seen, n := map[domain.PrincipalID]bool{}, 0
	for _, p := range rest {
		if seen[p] || reached[p] {
			continue
		}
		seen[p] = true
		// Each account read is charged to the same lookup budget as every other read,
		// so a huge unreached tail cannot run past it; when it runs out, one scope row
		// covers the members left.
		if !c.spend(tailCheckLookups) {
			c.truncated(domain.OwnerRotationHalt, scopeID, scope)
			return nil
		}
		ok, err := isAccount(p)
		if err != nil {
			return err
		}
		if !ok {
			continue
		}
		if n >= maxSourceItems {
			c.truncated(domain.OwnerRotationHalt, scopeID, scope)
			return nil
		}
		c.truncated(domain.OwnerRotationHalt, string(p), scope)
		n++
	}
	return nil
}

// orgMemberCandidates reads the principals an org incident selects from: every
// principal with a grant or a rule in the org, so a member who holds rules and no
// grants is a candidate too. Machine principals hold grants too; selectedAccount
// keeps only human accounts.
func orgMemberCandidates(ctx context.Context, az *authz.TxAuthorizer, org domain.OrgID) ([]authz.GrantLine, []authz.RuleLine, []domain.PrincipalID, error) {
	lines, err := az.GrantLinesInOrg(ctx, string(org))
	if err != nil {
		return nil, nil, nil, err
	}
	ruleLines, err := az.RuleLinesInOrg(ctx, org)
	if err != nil {
		return nil, nil, nil, err
	}
	candidates := make([]domain.PrincipalID, 0, len(lines)+len(ruleLines))
	for _, l := range lines {
		candidates = append(candidates, l.Principal)
	}
	for _, l := range ruleLines {
		candidates = append(candidates, l.Principal)
	}
	return lines, ruleLines, candidates, nil
}

// selectedAccount reports whether a candidate of an org incident is an account
// the incident selects: a human principal with an account row whose privacy is
// active. It reads no containment: an owner resumed after account.contain still
// finds its member, and collectOrg still lists a contained member's rotations.
func selectedAccount(ctx context.Context, az *authz.TxAuthorizer, p domain.PrincipalID) (bool, error) {
	account, active, err := az.IncidentMemberAccountExists(ctx, p)
	return account && active, err
}

// incidentMember is the owners' check against an org incident's selection. A
// member is a candidate (a grant or rule in the org) that is a human principal
// with an account row; the incident selects it while its privacy is active
// (selectedAccount, the predicate collectOrg selects by). The owners answer not found for a principal that is no member. A
// member whose privacy was restricted after the incident listed it is no longer
// selected: its owners write nothing to it and confirm only what is already in
// place (account.contain an account already contained, rotation.halt a rotation
// already halted with the incident reason, by this incident or an earlier one,
// since a rotation does not record which), and answer not found otherwise.
// rotation.halt confirms a rotation gone from the instance before this check.
// account.contain answers blocked first when the member holds an instance
// capability or the caller lacks the member's owning authority. So a resume after a
// lost ledger update still finishes the item, and the restriction is left as it is
// (privacy erasure of a contained account wins). An item left open is a residual
// when the incident closes: it is not attestable.
//
// Candidacy is read for this principal alone (orgMemberCandidates' predicate), so
// an owner's cost does not grow with the org's membership. It is read per item:
// a cached answer could be stale.
func incidentMember(ctx context.Context, az *authz.TxAuthorizer, org domain.OrgID, p domain.PrincipalID) (member, selected bool, err error) {
	// shortcut: reads this principal's grant and rule rows in every org via
	// grants_principal/rules_principal; add an (org_id, principal_id) index if a
	// principal's cross-org row count becomes observable.
	candidate, err := az.IncidentOrgMemberExists(ctx, org, p)
	if err != nil || !candidate {
		return false, false, err
	}
	account, active, err := az.IncidentMemberAccountExists(ctx, p)
	return account, account && active, err
}

func (s *Incidents) collectOrg(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, a incidentAccess, now time.Time, c *collector) error {
	scope := a.scope

	// The members come from the org's grants and rules, which are counted, not
	// revoked; only human accounts are listed.
	lines, ruleLines, candidates, err := orgMemberCandidates(ctx, az, a.org)
	if err != nil {
		return err
	}
	ruleIDs := map[string]bool{}
	for _, l := range ruleLines {
		ruleIDs[l.ID] = true
	}
	c.census = IncidentCensus{Grants: len(lines), Rules: len(ruleIDs)}

	rotations, err := newRotationLister(ctx, r, az, a)
	if err != nil {
		return err
	}
	members, reached, listed, idItems := map[domain.PrincipalID]bool{}, map[domain.PrincipalID]bool{}, 0, 0
	for i, p := range candidates {
		if members[p] {
			continue
		}
		members[p] = true
		if listed >= maxSourceItems || !c.spend(6) {
			c.truncated(domain.OwnerAccountContain, a.scopeID, scope)
			// The unreached members are named by the listing's own selection.
			isAccount := func(p domain.PrincipalID) (bool, error) { return selectedAccount(ctx, az, p) }
			if err := c.truncateUnreachedRotations(candidates[i:], reached, a.scopeID, scope, isAccount); err != nil {
				return err
			}
			break
		}
		reached[p] = true
		// The owners check the same selection (incidentMember).
		if ok, err := selectedAccount(ctx, az, p); err != nil {
			return err
		} else if !ok {
			continue
		}
		_, contained, err := az.PrincipalContainedAt(ctx, p)
		if err != nil {
			return err
		}
		// An account already contained is not listed again; its rotations are, because
		// containment alone does not halt them (owner answer A2, 2026-12-03).
		if !contained {
			// Pending or blocked by grant shape is the same information the
			// account-open path already reveals to a credential-reset holder.
			ok, err := s.memberCanContain(ctx, az, a.caller, c, p)
			if err != nil {
				return err
			}
			listed++
			c.add(domain.OwnerAccountContain, domain.ObjectKindAccount, string(p), scope, ok)
			// A member's linked identities are listed too, as account scope lists them:
			// release waits on their attestation whichever incident contains the member.
			// An already contained account resolves to no account, so its identities
			// were listed by the incident that contained it.
			account, err := az.AccountByPrincipal(ctx, p)
			if err != nil {
				return err
			}
			identities, err := az.ExternalIdentitiesForAccount(ctx, account.ID)
			if err != nil {
				return err
			}
			idItems = c.addMemberIdentities(p, identities, idItems, scope)
		}
		// Org scope inherits through the accounts it selects (#1471, option B).
		if err := rotations.page(ctx, a, p, c); err != nil {
			return err
		}
	}

	stopped, err := pageDeveloperCredentials(ctx, az, a.org, "", now,
		func(authz.DeveloperCredential) bool { return true },
		func(d authz.DeveloperCredential) error { return s.addDeveloperCredential(ctx, az, a.caller, c, d) })
	if err != nil {
		return err
	}
	if stopped {
		c.truncated(domain.OwnerDeveloperRevoke, a.scopeID, scope)
	}

	invitations, err := az.ListLiveOrgEmailInvitations(ctx, a.org, now)
	if err != nil {
		return err
	}
	if len(invitations) > 0 {
		ok, err := c.holds(ctx, az, a.caller, authz.OpEmailInvitationRevoke, scope)
		if err != nil {
			return err
		}
		for i, inv := range invitations {
			if i >= maxSourceItems {
				c.truncated(domain.OwnerEmailInvitation, a.scopeID, scope)
				break
			}
			c.add(domain.OwnerEmailInvitation, domain.ObjectKindEmailInvitation, inv.ID, scope, ok)
		}
	}

	canList, err := c.holds(ctx, az, a.caller, authz.OpSCIMBindingList, scope)
	if err != nil {
		return err
	}
	canRevoke, err := c.holds(ctx, az, a.caller, authz.OpSCIMCredentialRevoke, scope)
	if err != nil {
		return err
	}
	if canList {
		c.reads = append(c.reads, tenantRead{source: srcSCIM, scope: scope, credentialRevoke: canRevoke})
	} else {
		c.blockedSource(domain.OwnerSCIMCredential, domain.ObjectKindOrg, a.scopeID, scope)
	}

	c.outOfScope(a.scopeID, scope)
	return nil
}

func (s *Incidents) collectProject(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, a incidentAccess, now time.Time, c *collector) error {
	scope := a.scope

	// The project's grants and rules are census: counted, never revoked.
	lines, err := az.GrantLinesInProject(ctx, string(a.org), string(scope.Project))
	if err != nil {
		return err
	}
	c.census.Grants = len(lines)
	rules, err := az.RulesForProject(ctx, a.org, scope.Project)
	if err != nil {
		return err
	}
	c.census.Rules = len(rules)

	// Service accounts and their live credentials.
	accounts, err := az.ServiceAccountsIn(ctx, scope)
	if err != nil {
		return err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return err
	}
	ok, err := c.holds(ctx, az, a.caller, authz.OpCredentialRevoke, scope)
	if err != nil {
		return err
	}
	listed := 0
scan:
	for _, sa := range accounts {
		if !c.spend(1) {
			c.truncated(domain.OwnerMachineCredential, a.scopeID, scope)
			break
		}
		creds, err := az.MachineCredentialsFor(ctx, sa.ID)
		if err != nil {
			return err
		}
		for _, cred := range creds {
			if !cred.Live(now, epoch) {
				continue
			}
			if listed >= maxSourceItems {
				c.truncated(domain.OwnerMachineCredential, a.scopeID, scope)
				break scan
			}
			listed++
			c.add(domain.OwnerMachineCredential, domain.ObjectKindMachineCredential, cred.ID, scope, ok)
			c.cands[len(c.cands)-1].maker, c.cands[len(c.cands)-1].made = cred.CreatedBy, cred.CreatedAt
		}
	}

	stopped, err := pageDeveloperCredentials(ctx, az, a.org, "", now,
		func(d authz.DeveloperCredential) bool { return d.Scope.Project == scope.Project },
		func(d authz.DeveloperCredential) error { return s.addDeveloperCredential(ctx, az, a.caller, c, d) })
	if err != nil {
		return err
	}
	if stopped {
		c.truncated(domain.OwnerDeveloperRevoke, a.scopeID, scope)
	}

	// Non-terminal leases, through the new bounded project listing.
	proof, err := az.Authorize(ctx, a.caller, authz.OpIncidentLeasesProject, scope)
	if err != nil {
		return err
	}
	if err := pageProjectLeases(ctx, r, az, proof, a, c); err != nil {
		return err
	}

	if err := s.probeAdapters(ctx, az, a, c, ""); err != nil {
		return err
	}
	providers, err := c.holds(ctx, az, a.caller, authz.OpDynamicProviderInspect, scope)
	if err != nil {
		return err
	}
	if providers {
		revoke, err := c.holds(ctx, az, a.caller, authz.OpDynamicProviderCredentialRevoke, scope)
		if err != nil {
			return err
		}
		c.reads = append(c.reads, tenantRead{source: srcDynamic, scope: scope, credentialRevoke: revoke})
	} else {
		c.blockedSource(domain.OwnerDynamicCredential, domain.ObjectKindProject, a.scopeID, scope)
	}

	c.outOfScope(a.scopeID, scope)
	return nil
}

// probeAdapters decides whether the adapter reader runs and under which owner
// capabilities. A caller who may not inspect adapters still opens the incident
// (credential-reset at the org does, O2); the adapters are then recorded as
// blocked for another operator rather than read on the caller's behalf.
func (s *Incidents) probeAdapters(ctx context.Context, az *authz.TxAuthorizer, a incidentAccess, c *collector, adapterID string) error {
	inspect, err := c.holds(ctx, az, a.caller, authz.OpAdapterInspect, a.scope)
	if err != nil {
		return err
	}
	if !inspect {
		if adapterID != "" {
			c.blockedSource(domain.OwnerAdapterTargetPause, domain.ObjectKindAdapter, adapterID, a.scope)
		} else {
			c.blockedSource(domain.OwnerAdapterTargetPause, domain.ObjectKindProject, a.scopeID, a.scope)
		}
		return nil
	}
	configure, err := c.holds(ctx, az, a.caller, authz.OpAdapterConfigure, a.scope)
	if err != nil {
		return err
	}
	revoke, err := c.holds(ctx, az, a.caller, authz.OpAdapterCredentialRevoke, a.scope)
	if err != nil {
		return err
	}
	c.reads = append(c.reads, tenantRead{
		source: srcAdapters, scope: a.scope, adapterID: adapterID, verify: adapterID != "",
		configure: configure, credentialRevoke: revoke,
	})
	return nil
}

// pageProjectLeases lists a project's non-terminal leases a page at a time
// through the new bounded listing.
func pageProjectLeases(ctx context.Context, r store.Repos, az *authz.TxAuthorizer, proof authz.Proof, a incidentAccess, c *collector) error {
	after, seen := "", 0
	for {
		rows, err := r.Dynamic().ListNonTerminalLeasesInProject(ctx, proof, after, authz.MaxIncidentPage)
		if err != nil {
			return err
		}
		for _, l := range rows {
			if seen >= maxSourceItems {
				c.truncated(domain.OwnerLeaseRevoke, a.scopeID, a.scope)
				return nil
			}
			seen++
			scope := domain.Scope{Org: domain.OrgID(l.OrgID), Project: domain.ProjectID(l.ProjectID), Env: domain.EnvID(l.EnvironmentID)}
			ok, err := c.holds(ctx, az, a.caller, authz.OpLeaseRevoke, scope)
			if err != nil {
				return err
			}
			c.add(domain.OwnerLeaseRevoke, domain.ObjectKindLease, l.ID, scope, ok)
		}
		if len(rows) < authz.MaxIncidentPage {
			return nil
		}
		after = rows[len(rows)-1].ID
	}
}

func (s *Incidents) collectAdapter(ctx context.Context, az *authz.TxAuthorizer, a incidentAccess, c *collector) error {
	if err := s.probeAdapters(ctx, az, a, c, a.adapterID); err != nil {
		return err
	}
	c.outOfScope(a.scopeID, a.scope)
	return nil
}

// readTenantSources runs each existing tenant reader in its own transaction
// under its own capability. A reader that refuses (the capability moved since
// the probe) records the source as blocked; any other failure fails the open.
func (s *Incidents) readTenantSources(ctx context.Context, actor Actor, c *collector) error {
	for _, r := range c.reads {
		var err error
		switch r.source {
		case srcAdapters:
			err = s.readAdapters(ctx, actor, c, r)
		case srcDynamic:
			err = s.readDynamic(ctx, actor, c, r)
		case srcSCIM:
			err = s.readSCIM(ctx, actor, c, r)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func refusedRead(err error) bool {
	return errors.Is(err, domain.ErrNotFound) || errors.Is(err, domain.ErrUnauthorized)
}

func (s *Incidents) readAdapters(ctx context.Context, actor Actor, c *collector, r tenantRead) error {
	if s.Adapters == nil {
		return errIncidentUnwired
	}
	views, err := s.Adapters.List(ctx, actor, r.scope)
	if refusedRead(err) {
		if r.verify {
			c.blockedSource(domain.OwnerAdapterTargetPause, domain.ObjectKindAdapter, r.adapterID, r.scope)
		} else {
			c.blockedSource(domain.OwnerAdapterTargetPause, domain.ObjectKindProject, string(r.scope.Project), r.scope)
		}
		return nil
	}
	if err != nil {
		return err
	}
	found := false
	for _, v := range views {
		if r.adapterID != "" && v.Adapter.ID != r.adapterID {
			continue
		}
		found = true
		id := v.Adapter.ID
		if v.Adapter.CredentialPresent {
			c.add(domain.OwnerAdapterCredential, domain.ObjectKindAdapter, id, r.scope, r.credentialRevoke)
		}
		// The upstream PAT lives at the provider: Hikyo can only be told it was
		// revoked there.
		c.unknown(domain.OwnerAdapterUpstream, domain.ObjectKindAdapter, id, r.scope, domain.ReasonUpstreamNotObservable)
		for i, t := range v.Targets {
			if i >= maxSourceItems {
				c.truncated(domain.OwnerAdapterTargetPause, id, r.scope)
				break
			}
			c.add(domain.OwnerAdapterTargetPause, domain.ObjectKindAdapterTarget, t.ID, r.scope, r.configure)
		}
	}
	if r.verify && !found {
		return domain.ErrNotFound
	}
	return s.readAdapterWork(ctx, actor, c, r)
}

// readAdapterWork lists the non-terminal route moves, the queued or running
// scrub jobs, the failed scrub jobs and the route moves that stored orphaned
// remote names of the source's project (one adapter's, for an adapter
// incident) through the bounded store listings. A move or a live scrub is a pending item
// its owner resumes or completes. A failed scrub and stored orphans are names
// that may still sit at the provider, which Hikyo cannot see being removed, so
// each is an unknown item only an operator attests. The read runs under the
// adapter inspect formula, which the probe already proved the caller holds; a
// refusal now (the capability moved) records the source as blocked. Rows beyond
// the bound leave one open enumeration_truncated row per source, so an incident
// never closes clean over work it did not list.
func (s *Incidents) readAdapterWork(ctx context.Context, actor Actor, c *collector, r tenantRead) error {
	var moves, orphans []string
	var scrubs []store.AdapterScrubRef
	var movesCut, scrubsCut, orphansCut bool
	now := s.now()
	err := tx.Read(ctx, s.DB, func(ctx context.Context, repos store.ReadRepos, az *authz.TxAuthorizer) error {
		caller, err := actor.resolve(ctx, az, now)
		if err != nil {
			return err
		}
		az.SetClock(now)
		proof, err := az.Authorize(ctx, caller, authz.OpIncidentAdapterWork, r.scope)
		if err != nil {
			return err
		}
		moves, movesCut, err = pageBounded(maxSourceItems, func(id string) string { return id },
			func(after string) ([]string, error) {
				return repos.Adapters().ListOpenMoves(ctx, proof, r.adapterID, after, authz.MaxIncidentPage)
			})
		if err != nil {
			return err
		}
		scrubs, scrubsCut, err = pageBounded(maxSourceItems, func(j store.AdapterScrubRef) string { return j.ID },
			func(after string) ([]store.AdapterScrubRef, error) {
				return repos.Adapters().ListScrubs(ctx, proof, r.adapterID, after, authz.MaxIncidentPage)
			})
		if err != nil {
			return err
		}
		orphans, orphansCut, err = pageBounded(maxSourceItems, func(id string) string { return id },
			func(after string) ([]string, error) {
				return repos.Adapters().ListOrphanedMoves(ctx, proof, r.adapterID, after, authz.MaxIncidentPage)
			})
		return err
	})
	// An unread source keeps its own enumeration row: the object-kind rows the
	// adapter reader adds under the same owner would otherwise absorb it.
	marker := string(r.scope.Project)
	if r.adapterID != "" {
		marker = r.adapterID
	}
	if refusedRead(err) {
		c.blockedSource(domain.OwnerAdapterMove, domain.ObjectKindEnumeration, marker, r.scope)
		return nil
	}
	if err != nil {
		return err
	}
	for _, m := range moves {
		c.add(domain.OwnerAdapterMove, domain.ObjectKindAdapterMove, m, r.scope, r.configure)
	}
	for _, j := range scrubs {
		if j.State == adapterJobFailed {
			c.unknown(domain.OwnerAdapterOrphan, domain.ObjectKindAdapterScrub, j.ID, r.scope, domain.ReasonUpstreamNotObservable)
			continue
		}
		c.add(domain.OwnerAdapterScrub, domain.ObjectKindAdapterScrub, j.ID, r.scope, r.configure)
	}
	for _, m := range orphans {
		c.unknown(domain.OwnerAdapterOrphan, domain.ObjectKindAdapterMove, m, r.scope, domain.ReasonUpstreamNotObservable)
	}
	if movesCut {
		c.truncated(domain.OwnerAdapterMove, marker, r.scope)
	}
	if scrubsCut {
		c.truncated(domain.OwnerAdapterScrub, marker, r.scope)
	}
	if orphansCut {
		c.truncated(domain.OwnerAdapterOrphan, marker, r.scope)
	}
	return nil
}

// pageBounded reads pages of at most authz.MaxIncidentPage rows until the
// source ends or holds more than limit rows. It returns the first limit rows
// and whether any were left out.
func pageBounded[T any](limit int, id func(T) string, next func(after string) ([]T, error)) ([]T, bool, error) {
	var out []T
	after := ""
	for {
		rows, err := next(after)
		if err != nil {
			return nil, false, err
		}
		for _, row := range rows {
			if len(out) >= limit {
				return out, true, nil
			}
			out = append(out, row)
		}
		if len(rows) < authz.MaxIncidentPage {
			return out, false, nil
		}
		after = id(rows[len(rows)-1])
	}
}

func (s *Incidents) readDynamic(ctx context.Context, actor Actor, c *collector, r tenantRead) error {
	if s.Dynamic == nil {
		return errIncidentUnwired
	}
	views, err := s.Dynamic.List(ctx, actor, r.scope)
	if refusedRead(err) {
		c.blockedSource(domain.OwnerDynamicCredential, domain.ObjectKindProject, string(r.scope.Project), r.scope)
		return nil
	}
	if err != nil {
		return err
	}
	for i, v := range views {
		if i >= maxSourceItems {
			c.truncated(domain.OwnerDynamicCredential, string(r.scope.Project), r.scope)
			break
		}
		c.add(domain.OwnerDynamicCredential, domain.ObjectKindDynamicProvider, v.ID, r.scope, r.credentialRevoke)
		c.unknown(domain.OwnerDynamicUpstream, domain.ObjectKindDynamicProvider, v.ID, r.scope, domain.ReasonUpstreamNotObservable)
	}
	return nil
}

func (s *Incidents) readSCIM(ctx context.Context, actor Actor, c *collector, r tenantRead) error {
	if s.SCIM == nil {
		return errIncidentUnwired
	}
	org := r.scope.Org
	bindings, err := s.SCIM.ListBindings(ctx, actor, org)
	if refusedRead(err) {
		c.blockedSource(domain.OwnerSCIMCredential, domain.ObjectKindOrg, string(org), r.scope)
		return nil
	}
	if err != nil {
		return err
	}
	listed := 0
	for _, b := range bindings {
		creds, err := s.SCIM.ListCredentials(ctx, actor, org, b.ID)
		if refusedRead(err) {
			c.blockedSource(domain.OwnerSCIMCredential, domain.ObjectKindSCIMBinding, b.ID, r.scope)
			continue
		}
		if err != nil {
			return err
		}
		for _, cred := range creds {
			if !cred.Live {
				continue
			}
			if listed >= maxSourceItems {
				c.truncated(domain.OwnerSCIMCredential, string(org), r.scope)
				return nil
			}
			listed++
			c.add(domain.OwnerSCIMCredential, domain.ObjectKindSCIMCredential, cred.ID, r.scope, r.credentialRevoke)
		}
	}
	return nil
}

var errIncidentUnwired = errors.New("service: incident enumeration is not wired to its tenant readers")
