package service

import (
	"context"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// ErrNoSteppedUpAdmin refuses enforcement that no administrator could satisfy.
var ErrNoSteppedUpAdmin = fmt.Errorf(
	"%w: service: no instance administrator has a confirmed authenticator; sign in, enrol one with `hikyo account factor enrol-totp`, then require the step-up",
	domain.ErrConflict)

// SetInstanceStepUp changes the DEC-24 posture under local host authority; it
// has no network route, so a forged identity cannot downgrade it. changed is
// false when the instance already stood there, which keeps the compat deadline
// from restarting on a repeated command.
func (s *Auth) SetInstanceStepUp(ctx context.Context, required bool) (changed bool, err error) {
	err = tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		changed = false
		current, err := az.InstanceStepUp(ctx)
		if err != nil || current.Required == required {
			return err
		}
		if required {
			ready, err := az.InstanceAdminsWithTOTP(ctx)
			if err != nil {
				return err
			}
			if ready == 0 {
				return ErrNoSteppedUpAdmin
			}
		}
		if err := az.SetInstanceStepUp(ctx, authz.InstanceStepUp{Required: required, Since: s.now()}); err != nil {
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
			posture.Since.Add(authz.InstanceStepUpDeadline).UTC().Format(time.DateOnly)
		return nil
	})
	return warning, err
}

// auditPublicAdminStepUp records exception E-23: under enforcement, an
// instance administrator's session gained a qualifying factor over a channel
// that does not authenticate the client. Refused channels are audited by the
// denial they cause instead.
//
// shortcut: recorded when the session steps up, not on every later request.
func (s *Auth) auditPublicAdminStepUp(ctx context.Context, az *authz.TxAuthorizer, result LoginResult) error {
	public, refused := localsocket.Public(ctx)
	if !public || refused || !authz.SteppedUp(result.Assurance.Factors) {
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
