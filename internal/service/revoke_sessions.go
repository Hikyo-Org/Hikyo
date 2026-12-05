package service

import (
	"context"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// RevokeSessionsResult counts what an instance-wide revocation ended.
type RevokeSessionsResult struct {
	Principals           int
	Sessions             int64
	DeveloperCredentials int
}

// BreakGlassRevokeAllSessions ends every human session and developer
// delegation on the instance under local host authority: `hikyo admin
// revoke-sessions`. It is not a lockdown: passwords and factors are untouched,
// so people sign in again. Machine, SCIM and remote credentials are not
// sessions and keep their own owners.
//
// shortcut: one transaction over every human principal; batch it if an instance ever
// holds enough people for the write lock to matter.
func (s *Auth) BreakGlassRevokeAllSessions(ctx context.Context) (RevokeSessionsResult, error) {
	var out RevokeSessionsResult
	err := tx.Write(ctx, s.DB, func(ctx context.Context, _ store.Repos, az *authz.TxAuthorizer) error {
		out = RevokeSessionsResult{}
		principals, err := az.HumanPrincipals(ctx)
		if err != nil {
			return err
		}
		// The same row lock reset and every grant writer take, in sorted order.
		for _, p := range principals {
			if err := az.LockTargetPrincipal(ctx, p); err != nil {
				return err
			}
		}
		if out.Sessions, err = az.SessionCount(ctx); err != nil {
			return err
		}
		for _, p := range principals {
			// The generation advance also retires pending login challenges and
			// approvals that would otherwise still turn into a session.
			if err := az.AdvanceGeneration(ctx, p); err != nil {
				return err
			}
			if err := az.RevokeAllSessionsFor(ctx, p); err != nil {
				return err
			}
		}
		rows, err := az.RevokeDeveloperCredentials(ctx, "", domain.Scope{}, "", s.now())
		if err != nil {
			return err
		}
		for _, c := range rows {
			e, err := developerRevocationEvent(ctx, "", c, "instance-revocation")
			if err != nil {
				return err
			}
			e.Actor.Class = audit.ActorBreakGlass
			e.Origin = audit.OriginCLI
			if err := az.RecordAuthEvent(ctx, e); err != nil {
				return err
			}
		}
		out.Principals, out.DeveloperCredentials = len(principals), len(rows)
		e, err := newAuditEvent(ctx, audit.EventAuthInstanceSessionsRevoked, "",
			audit.Object{Type: "instance", ID: "sessions"}, audit.OutcomeSuccess, "",
			audit.Payload{
				"principals":                    int64(out.Principals),
				"sessions_revoked":              out.Sessions,
				"developer_credentials_revoked": int64(out.DeveloperCredentials),
			})
		if err != nil {
			return err
		}
		e.Actor.Class = audit.ActorBreakGlass
		e.Origin = audit.OriginCLI
		return az.RecordAuthEvent(ctx, e)
	})
	if err != nil {
		return RevokeSessionsResult{}, err
	}
	return out, nil
}
