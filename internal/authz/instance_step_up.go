package authz

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store/authn"
)

// DEC-24 (post-quantum worst-case amendments): an OIDC token, a SAML assertion
// or a passkey alone never grants instance-admin authority, because all three
// can be forged if curves and RSA fall. Every instance-scoped grant is
// instance-admin authority (the rule credential reset already applies), and a
// human session may use one only after Hikyo itself verified a TOTP code or an
// ML-DSA passkey in it. DEC-23 names the channels that authenticate the client; of
// those only local host access is recognised so far, and any other channel is
// exception E-23: allowed and audited, or refused by operator choice.

// InstanceStepUp is the persisted posture.
type InstanceStepUp = authn.InstanceStepUp

// InstanceStepUpWindow is how long one step-up carries instance authority:
// like GitHub sudo mode, long enough for an administrative task, short enough
// that a session taken later no longer holds it.
const InstanceStepUpWindow = 2 * time.Hour

// The session factors whose verification starts the step-up window. Only Hikyo's own verification
// writes either: federated multi-factor claims are recorded as oidc-mfa or
// saml-mfa, and an ES256 or RS256 passkey records `webauthn` alone.
const (
	FactorTOTP          = "totp"
	FactorWebAuthnMLDSA = "webauthn-mldsa"
)

// Why instance authority is withheld from a session; also the audit reason.
const (
	WithheldStepUp  = "instance-step-up"
	WithheldChannel = "admin-channel"
)

// QualifyingFactor reports that a factor set names a factor that satisfies the
// step-up. It says nothing about when: authority follows Identity.SteppedUp.
func QualifyingFactor(factors []string) bool {
	return slices.Contains(factors, FactorTOTP) || slices.Contains(factors, FactorWebAuthnMLDSA)
}

// steppedUp reports that a step-up at that instant still carries authority.
func steppedUp(at, now time.Time) bool {
	return !at.IsZero() && now.Before(at.Add(InstanceStepUpWindow))
}

// withholding names what may stop this session from using instance authority,
// or "". A refused channel comes first: stepping up cannot cure it, and the
// operator's refusal holds in compat too. A missing or expired step-up counts
// only under enforcement. A session-less caller (machine, local host
// authority) presents no session.
func withholding(ctx context.Context, caller Identity) string {
	_, refused := localsocket.Public(ctx)
	switch {
	case caller.SessionID == "":
		return ""
	case refused:
		return WithheldChannel
	case !caller.SteppedUp:
		return WithheldStepUp
	}
	return ""
}

func instanceGrant(g domain.Grant) bool { return g.Scope == (domain.Scope{}) }

// sessionGrants returns the grants this session may use. A non-empty withheld
// reports that instance-scoped grants were removed, and why. The posture is
// read, in this transaction, only when there is something to withhold.
func (a *TxAuthorizer) sessionGrants(ctx context.Context, caller Identity, grants []domain.Grant) (usable []domain.Grant, withheld string, err error) {
	reason := withholding(ctx, caller)
	if reason == "" || !slices.ContainsFunc(grants, instanceGrant) {
		return grants, "", nil
	}
	if reason == WithheldStepUp {
		policy, err := a.r.InstanceStepUp(ctx)
		if err != nil || !policy.Required {
			return grants, "", err
		}
	}
	return slices.DeleteFunc(slices.Clone(grants), instanceGrant), reason, nil
}

// callerGrants is the caller's own usable grants.
func (a *TxAuthorizer) callerGrants(ctx context.Context, caller Identity) ([]domain.Grant, error) {
	grants, err := a.r.Grants(ctx, caller.Principal)
	if err != nil {
		return nil, err
	}
	usable, _, err := a.sessionGrants(ctx, caller, grants)
	return usable, err
}

// CallerGrantRows is GrantRowsForPrincipal for the acting caller, without the
// rows this session may not use. Every check of the caller's own authority reads
// through it or one of its narrowed forms below.
func (a *TxAuthorizer) CallerGrantRows(ctx context.Context, caller Identity) ([]GrantRow, error) {
	rows, err := a.GrantRowsForPrincipal(ctx, caller.Principal)
	if err != nil {
		return nil, err
	}
	return a.usableRows(ctx, caller, rows)
}

// CallerGrantRowsInOrg is CallerGrantRows narrowed to the rows that can cover
// a scope in org (instance scope only when org is empty).
func (a *TxAuthorizer) CallerGrantRowsInOrg(ctx context.Context, caller Identity, org domain.OrgID) ([]GrantRow, error) {
	rows, err := a.GrantRowsForPrincipalInOrg(ctx, caller.Principal, org)
	if err != nil {
		return nil, err
	}
	return a.usableNarrowedRows(ctx, caller, rows)
}

// CallerGrantRowsByCapability is CallerGrantRows narrowed to one capability.
func (a *TxAuthorizer) CallerGrantRowsByCapability(ctx context.Context, caller Identity, capability domain.Capability) ([]GrantRow, error) {
	rows, err := a.GrantRowsForPrincipalByCapability(ctx, caller.Principal, capability)
	if err != nil {
		return nil, err
	}
	return a.usableNarrowedRows(ctx, caller, rows)
}

// usableNarrowedRows is usableRows for the grant-write reads, which run once per
// capability: when the instance does not require step-up, an unstepped session
// withholds nothing, so the policy is read before the full grant set.
func (a *TxAuthorizer) usableNarrowedRows(ctx context.Context, caller Identity, rows []GrantRow) ([]GrantRow, error) {
	if withholding(ctx, caller) == WithheldStepUp && slices.ContainsFunc(rows, instanceRow) {
		policy, err := a.r.InstanceStepUp(ctx)
		if err != nil {
			return nil, err
		}
		if !policy.Required {
			return rows, nil
		}
		// sessionGrants' remaining question, asked without reading the
		// posture a second time.
		grants, err := a.r.GrantsInOrg(ctx, caller.Principal, "")
		if err != nil {
			return nil, err
		}
		if !slices.ContainsFunc(grants, instanceGrant) {
			return rows, nil
		}
		return slices.DeleteFunc(rows, instanceRow), nil
	}
	return a.usableRows(ctx, caller, rows)
}

func instanceRow(r GrantRow) bool { return instanceGrant(r.Grant) }

// usableRows drops the instance-scope rows a session may not use. The grants
// are read only when there is a row to drop.
func (a *TxAuthorizer) usableRows(ctx context.Context, caller Identity, rows []GrantRow) ([]GrantRow, error) {
	if withholding(ctx, caller) == "" || !slices.ContainsFunc(rows, instanceRow) {
		return rows, nil
	}
	// Whether anything is withheld depends on the instance-scope grants alone.
	grants, err := a.r.GrantsInOrg(ctx, caller.Principal, "")
	if err != nil {
		return nil, err
	}
	_, withheld, err := a.sessionGrants(ctx, caller, grants)
	if err != nil {
		return nil, err
	}
	if withheld == "" {
		return rows, nil
	}
	return slices.DeleteFunc(rows, instanceRow), nil
}

// InstanceAuthorityWithheld names why this session cannot use instance-admin
// authority its principal holds, or "".
func (a *TxAuthorizer) InstanceAuthorityWithheld(ctx context.Context, caller Identity) (string, error) {
	if withholding(ctx, caller) == "" {
		return "", nil
	}
	grants, err := a.r.Grants(ctx, caller.Principal)
	if err != nil {
		return "", err
	}
	_, withheld, err := a.sessionGrants(ctx, caller, grants)
	return withheld, err
}

// InstanceStepUpEnforcedFor reports that the instance enforces DEC-24 and this
// principal holds instance-admin authority, whatever the acting session.
func (a *TxAuthorizer) InstanceStepUpEnforcedFor(ctx context.Context, principal domain.PrincipalID) (bool, error) {
	grants, err := a.r.Grants(ctx, principal)
	if err != nil || !slices.ContainsFunc(grants, instanceGrant) {
		return false, err
	}
	policy, err := a.r.InstanceStepUp(ctx)
	return policy.Required, err
}

func (a *TxAuthorizer) InstanceStepUp(ctx context.Context) (InstanceStepUp, error) {
	return a.r.InstanceStepUp(ctx)
}

func (a *TxAuthorizer) SetInstanceStepUp(ctx context.Context, p InstanceStepUp) error {
	return a.r.SetInstanceStepUp(ctx, p)
}

func (a *TxAuthorizer) InstanceAdminsWithTOTP(ctx context.Context) (int64, error) {
	return a.r.InstanceAdminsWithTOTP(ctx)
}

func (a *TxAuthorizer) InstanceAdminPasskeys(ctx context.Context) ([][]byte, error) {
	return a.r.InstanceAdminPasskeys(ctx)
}

// StampSessionStepUp restarts the session's step-up window. Only a path that
// has just verified a qualifying factor in this session calls it.
func (a *TxAuthorizer) StampSessionStepUp(ctx context.Context, id string, at time.Time) error {
	return a.r.StampSessionStepUp(ctx, id, at)
}

// publicUseInterval rate-limits the use-time E-23 record per session.
const publicUseInterval = time.Hour

// shortcut: held per process, so each replica records once an interval and a
// restart records again; move it to the datastore if the trail must be exact.
var publicUse = struct {
	sync.Mutex
	recorded map[string]time.Time
}{recorded: map[string]time.Time{}}

func publicUseRecorded(session string, now time.Time) bool {
	publicUse.Lock()
	defer publicUse.Unlock()
	at, ok := publicUse.recorded[session]
	return ok && now.Sub(at) < publicUseInterval
}

func recordPublicUse(session string, now time.Time) {
	publicUse.Lock()
	defer publicUse.Unlock()
	maps.DeleteFunc(publicUse.recorded, func(_ string, at time.Time) bool { return now.Sub(at) >= publicUseInterval })
	publicUse.recorded[session] = now
}

// auditPublicInstanceUse records exception E-23 when an operation passes on
// instance authority a session used over a channel that does not authenticate
// the client. The record settles durably with the attempt, like a denial.
func (a *TxAuthorizer) auditPublicInstanceUse(ctx context.Context, caller Identity, formula Formula, chain domain.Scope, usable []domain.Grant) error {
	if caller.SessionID == "" || a.publicUseCaptured || !caller.SteppedUp {
		return nil
	}
	if public, refused := localsocket.Public(ctx); !public || refused {
		return nil
	}
	if !evaluate(formula, chain, usable) || evaluate(formula, chain, slices.DeleteFunc(slices.Clone(usable), instanceGrant)) {
		return nil
	}
	now := time.Now()
	if publicUseRecorded(caller.SessionID, now) {
		return nil
	}
	policy, err := a.r.InstanceStepUp(ctx)
	if err != nil || !policy.Required {
		return err
	}
	id, err := audit.NewEventID()
	if err != nil {
		return err
	}
	wire := audit.FromContext(ctx)
	a.publicUseCaptured = true
	a.denials = append(a.denials, Denial{
		Trail:    audit.TrailInstance,
		Recorded: func() { recordPublicUse(caller.SessionID, now) },
		Event: audit.Event{
			ID: id, Type: audit.EventAuthAdminPublicChannel, SchemaVersion: 1, OccurredAt: now.UTC(),
			Actor: a.deniedActor(caller.Principal), AuthorityID: wire.AuthorityID,
			Object: audit.Object{Type: "session", ID: caller.SessionID}, Outcome: audit.OutcomeSuccess,
			CorrelationID: wire.CorrelationID, Origin: cmp.Or(wire.Origin, audit.OriginAPI),
			SourceIP: wire.SourceIP, UserAgent: wire.UserAgent,
			Payload: audit.Payload{"session_id": caller.SessionID, "exception": "E-23"},
		},
	})
	return nil
}
