package service

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
	"github.com/Hikyo-Org/hikyo/internal/webauthnrp"
)

// ErrNoSteppedUpAdmin refuses enforcement that no administrator could satisfy.
var ErrNoSteppedUpAdmin = fmt.Errorf(
	"%w: service: no instance administrator holds a confirmed authenticator or ML-DSA passkey; sign in, enrol one (for example with `hikyo account factor enrol-totp`), then require the step-up",
	domain.ErrConflict)

// SetInstanceStepUp changes the DEC-24 posture under local host authority; it
// has no network route, so a forged identity cannot downgrade it. changed is
// false when the instance already stood there.
func (s *Auth) SetInstanceStepUp(ctx context.Context, required bool) (changed bool, err error) {
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		changed = false
		current, err := az.InstanceStepUp(ctx)
		if err != nil || current.Required == required {
			return err
		}
		if required {
			ready, err := instanceAdminCanStepUp(ctx, az)
			if err != nil {
				return err
			}
			if !ready {
				return ErrNoSteppedUpAdmin
			}
		}
		if err := az.SetInstanceStepUp(ctx, authz.InstanceStepUp{Required: required}); err != nil {
			return err
		}
		e, err := newAuditEvent(ctx, audit.EventInstanceStepUpChanged, "",
			audit.Object{Type: "instance", ID: "instance"}, audit.OutcomeSuccess, "",
			audit.Payload{"mode": stepUpMode(required), "authority": "local-host"})
		if err != nil {
			return err
		}
		e.Actor.Class = audit.ActorBreakGlass
		e.Origin = audit.OriginCLI
		changed = true
		return az.RecordAuthEvent(ctx, e)
	})
	return changed, err
}

// instanceAdminCanStepUp reports that at least one instance administrator
// holds a factor the step-up accepts.
func instanceAdminCanStepUp(ctx context.Context, az *authz.TxAuthorizer) (bool, error) {
	totp, err := az.InstanceAdminsWithTOTP(ctx)
	if err != nil || totp > 0 {
		return totp > 0, err
	}
	keys, err := az.InstanceAdminPasskeys(ctx)
	return slices.ContainsFunc(keys, webauthnrp.IsMLDSA), err
}

// holdsStepUpPasskey reports a usable ML-DSA passkey on the principal's account.
func holdsStepUpPasskey(ctx context.Context, az *authz.TxAuthorizer, principal domain.PrincipalID) (bool, error) {
	account, err := az.AccountByPrincipal(ctx, principal)
	if err != nil {
		return false, err
	}
	epoch, err := az.CredentialEpoch(ctx)
	if err != nil {
		return false, err
	}
	keys, err := az.WebAuthnCredentialsForAccount(ctx, account.ID)
	return slices.ContainsFunc(keys, func(k authz.WebAuthnCredential) bool {
		return !k.Disabled && k.CredentialEpoch == epoch && webauthnrp.IsMLDSA(k.PublicKey)
	}), err
}

func stepUpMode(required bool) string {
	if required {
		return "required"
	}
	return "compat"
}

// InstanceStepUpWarning is the boot warning for an existing install still in
// compat, or "". An uninitialized instance has nothing to warn about yet.
func (s *Auth) InstanceStepUpWarning(ctx context.Context) (string, error) {
	var warning string
	err := tx.Read(ctx, s.DB, func(ctx context.Context, _ store.ReadRepos, az *authz.TxAuthorizer) error {
		accounts, err := az.AccountCount(ctx)
		if err != nil || accounts == 0 {
			return err
		}
		posture, err := az.InstanceStepUp(ctx)
		if err != nil || posture.Required {
			return err
		}
		warning = "instance-admin step-up is in compat: run `hikyo admin instance-step-up --mode required`; diagnostics report this install as degraded from " +
			authz.InstanceStepUpDegradedAfter.Format(time.DateOnly)
		return nil
	})
	return warning, err
}

// auditPublicAdminStepUp records exception E-23: under enforcement, an
// instance administrator's session gained a qualifying factor over a channel
// that does not authenticate the client. Refused channels are audited by the
// denial they cause instead.
//
// Later use is audited at the authorization check.
func (s *Auth) auditPublicAdminStepUp(ctx context.Context, az *authz.TxAuthorizer, result LoginResult) error {
	public, refused := localsocket.Public(ctx)
	if !public || refused || !result.SteppedUp {
		return nil
	}
	enforced, err := az.InstanceStepUpEnforcedFor(ctx, result.Principal)
	if err != nil || !enforced {
		return err
	}
	e, err := newAuditEvent(ctx, audit.EventAuthAdminPublicChannel, result.Principal,
		audit.Object{Type: "session", ID: result.SessionID}, audit.OutcomeSuccess, "",
		audit.Payload{"session_id": result.SessionID, "exception": "E-23"})
	if err != nil {
		return err
	}
	return az.RecordAuthEvent(ctx, e)
}
