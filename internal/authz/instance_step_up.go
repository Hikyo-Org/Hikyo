package authz

import (
	"context"
	"slices"
	"time"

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

// InstanceStepUpDeadline is DEC-05's grace period: an existing install still in
// compat after it is reported as degraded.
const InstanceStepUpDeadline = 180 * 24 * time.Hour

// The session factors that satisfy the step-up. Only Hikyo's own verification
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

// SteppedUp reports that Hikyo itself verified a qualifying factor.
func SteppedUp(factors []string) bool {
	return slices.Contains(factors, FactorTOTP) || slices.Contains(factors, FactorWebAuthnMLDSA)
}

// withholding names what stops this session from using instance authority under
// enforcement, or "". A session-less caller (machine, local host authority)
// presents no session.
func withholding(ctx context.Context, caller Identity) string {
	_, refused := localsocket.Public(ctx)
	switch {
	case caller.SessionID == "":
		return ""
	case !SteppedUp(caller.Assurance.Factors):
		return WithheldStepUp
	case refused:
		return WithheldChannel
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
	policy, err := a.r.InstanceStepUp(ctx)
	if err != nil || !policy.Required {
		return grants, "", err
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
// through it.
func (a *TxAuthorizer) CallerGrantRows(ctx context.Context, caller Identity) ([]GrantRow, error) {
	rows, err := a.GrantRowsForPrincipal(ctx, caller.Principal)
	if err != nil {
		return nil, err
	}
	grants, err := a.r.Grants(ctx, caller.Principal)
	if err != nil {
		return nil, err
	}
	_, withheld, err := a.sessionGrants(ctx, caller, grants)
	if err != nil || withheld == "" {
		return rows, err
	}
	return slices.DeleteFunc(rows, func(r GrantRow) bool { return instanceGrant(r.Grant) }), nil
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
