package authn

import (
	"context"
	"crypto/subtle"
	"time"

	"github.com/jackc/pgx/v5/pgtype"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// RemotePairingInvite is finite administrative consent, not a public request.
// Sealed state and capability verifiers never leave the authentication boundary
// except as ciphertext for the instance keyring's service owner.
type RemotePairingInvite struct {
	ID, Label, Origin, SPKIPin                                       string
	CapabilityVerifier, PAKESealed                                   []byte
	CredentialEpoch                                                  int64
	CreatedBy                                                        domain.PrincipalID
	CreatedAt, ExpiresAt, CredentialExpiresAt, RevokedAt, ConsumedAt time.Time
}

func (i RemotePairingInvite) Live(now time.Time, epoch int64) bool {
	return i.CredentialEpoch == epoch && i.RevokedAt.IsZero() && i.ConsumedAt.IsZero() && now.Before(i.ExpiresAt) && now.Before(i.CredentialExpiresAt)
}

// RemotePairedConnection binds a connection to its proof of possession. A v1
// row holds an Ed25519 public key; a v2 row holds the sealed pairing key and a
// thumbprint that only partitions the replay store.
type RemotePairedConnection struct {
	ConnectionID, PublicJWK, Thumbprint, Origin string
	Protocol                                    int64
	PoPKeySealed                                []byte
}

func sqlitePairingInvite(x sqlitegen.RemotePairingInvite) (RemotePairingInvite, error) {
	out := RemotePairingInvite{ID: x.ID, Label: x.Label, Origin: x.Origin, SPKIPin: x.SpkiPin, CapabilityVerifier: x.CapabilityVerifier, PAKESealed: x.PakeSealed, CredentialEpoch: x.CredentialEpoch, CreatedBy: domain.PrincipalID(x.CreatedBy)}
	var err error
	if out.CreatedAt, err = decodeTime(x.CreatedAt); err != nil {
		return out, err
	}
	if out.ExpiresAt, err = decodeTime(x.ExpiresAt); err != nil {
		return out, err
	}
	if out.CredentialExpiresAt, err = decodeTime(x.CredentialExpiresAt); err != nil {
		return out, err
	}
	if out.RevokedAt, err = decodeNullTime(x.RevokedAt); err != nil {
		return out, err
	}
	out.ConsumedAt, err = decodeNullTime(x.ConsumedAt)
	return out, err
}
func pgPairingInvite(x pggen.RemotePairingInvite) RemotePairingInvite {
	return RemotePairingInvite{ID: x.ID, Label: x.Label, Origin: x.Origin, SPKIPin: x.SpkiPin, CapabilityVerifier: x.CapabilityVerifier, PAKESealed: x.PakeSealed, CredentialEpoch: x.CredentialEpoch, CreatedBy: domain.PrincipalID(x.CreatedBy), CreatedAt: canon(x.CreatedAt.Time), ExpiresAt: canon(x.ExpiresAt.Time), CredentialExpiresAt: canon(x.CredentialExpiresAt.Time), RevokedAt: nullablePGTime(x.RevokedAt), ConsumedAt: nullablePGTime(x.ConsumedAt)}
}
func (r *Resolver) CreateRemotePairingInvite(ctx context.Context, i RemotePairingInvite) error {
	if r.sq != nil {
		return r.sq.CreateRemotePairingInvite(ctx, sqlitegen.CreateRemotePairingInviteParams{ID: i.ID, Label: i.Label, Origin: i.Origin, SpkiPin: i.SPKIPin, CapabilityVerifier: i.CapabilityVerifier, PakeSealed: i.PAKESealed, CredentialEpoch: i.CredentialEpoch, CreatedBy: string(i.CreatedBy), CreatedAt: encodeTime(i.CreatedAt), ExpiresAt: encodeTime(i.ExpiresAt), CredentialExpiresAt: encodeTime(i.CredentialExpiresAt)})
	}
	return r.pg.CreateRemotePairingInvite(ctx, pggen.CreateRemotePairingInviteParams{ID: i.ID, Label: i.Label, Origin: i.Origin, SpkiPin: i.SPKIPin, CapabilityVerifier: i.CapabilityVerifier, PakeSealed: i.PAKESealed, CredentialEpoch: i.CredentialEpoch, CreatedBy: string(i.CreatedBy), CreatedAt: pgTimestamp(i.CreatedAt), ExpiresAt: pgTimestamp(i.ExpiresAt), CredentialExpiresAt: pgTimestamp(i.CredentialExpiresAt)})
}
func (r *Resolver) RemotePairingInviteByCapability(ctx context.Context, v []byte) (RemotePairingInvite, error) {
	var i RemotePairingInvite
	if r.sq != nil {
		x, err := r.sq.RemotePairingInviteByCapability(ctx, v)
		if err != nil {
			return i, notFoundOr(err)
		}
		var err2 error
		i, err2 = sqlitePairingInvite(x)
		if err2 != nil {
			return i, err2
		}
	} else {
		x, err := r.pg.RemotePairingInviteByCapability(ctx, v)
		if err != nil {
			return i, notFoundOr(err)
		}
		i = pgPairingInvite(x)
	}
	if subtle.ConstantTimeCompare(v, i.CapabilityVerifier) != 1 {
		return RemotePairingInvite{}, domain.ErrNotFound
	}
	return i, nil
}
func (r *Resolver) ListRemotePairingInvites(ctx context.Context) ([]RemotePairingInvite, error) {
	out := []RemotePairingInvite{}
	if r.sq != nil {
		xs, err := r.sq.ListRemotePairingInvites(ctx)
		if err != nil {
			return nil, err
		}
		for _, x := range xs {
			i, err := sqlitePairingInvite(sqlitegen.RemotePairingInvite{ID: x.ID, Label: x.Label, Origin: x.Origin, SpkiPin: x.SpkiPin, CredentialEpoch: x.CredentialEpoch, CreatedBy: x.CreatedBy, CreatedAt: x.CreatedAt, ExpiresAt: x.ExpiresAt, CredentialExpiresAt: x.CredentialExpiresAt, RevokedAt: x.RevokedAt, ConsumedAt: x.ConsumedAt})
			if err != nil {
				return nil, err
			}
			out = append(out, i)
		}
	} else {
		xs, err := r.pg.ListRemotePairingInvites(ctx)
		if err != nil {
			return nil, err
		}
		for _, x := range xs {
			out = append(out, pgPairingInvite(pggen.RemotePairingInvite{ID: x.ID, Label: x.Label, Origin: x.Origin, SpkiPin: x.SpkiPin, CredentialEpoch: x.CredentialEpoch, CreatedBy: x.CreatedBy, CreatedAt: x.CreatedAt, ExpiresAt: x.ExpiresAt, CredentialExpiresAt: x.CredentialExpiresAt, RevokedAt: x.RevokedAt, ConsumedAt: x.ConsumedAt}))
		}
	}
	return out, nil
}
func (r *Resolver) CountLiveRemotePairingInvites(ctx context.Context, now time.Time) (int64, error) {
	if r.sq != nil {
		return r.sq.CountLiveRemotePairingInvites(ctx, encodeTime(now))
	}
	return r.pg.CountLiveRemotePairingInvites(ctx, pgTimestamp(now))
}
func (r *Resolver) RevokeRemotePairingInvite(ctx context.Context, id string, now time.Time) (bool, error) {
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.RevokeRemotePairingInvite(ctx, sqlitegen.RevokeRemotePairingInviteParams{Now: nullTimeString(now), ID: id})
	} else {
		n, err = r.pg.RevokeRemotePairingInvite(ctx, pggen.RevokeRemotePairingInviteParams{Now: pgTimestamp(now), ID: id})
	}
	return n == 1, err
}
func (r *Resolver) ConsumeRemotePairingInvite(ctx context.Context, id string, now time.Time, epoch int64) (bool, error) {
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.ConsumeRemotePairingInvite(ctx, sqlitegen.ConsumeRemotePairingInviteParams{Now: nullTimeString(now), ID: id, Epoch: epoch})
	} else {
		n, err = r.pg.ConsumeRemotePairingInvite(ctx, pggen.ConsumeRemotePairingInviteParams{Now: pgTimestamp(now), ID: id, Epoch: epoch})
	}
	return n == 1, err
}
func (r *Resolver) BindRemotePairedConnection(ctx context.Context, c RemotePairedConnection) error {
	if r.sq != nil {
		return r.sq.BindRemotePairedConnection(ctx, sqlitegen.BindRemotePairedConnectionParams{ConnectionID: c.ConnectionID, PublicJwk: c.PublicJWK, Thumbprint: c.Thumbprint, Origin: c.Origin, Protocol: c.Protocol, PopKeySealed: c.PoPKeySealed})
	}
	return r.pg.BindRemotePairedConnection(ctx, pggen.BindRemotePairedConnectionParams{ConnectionID: c.ConnectionID, PublicJwk: c.PublicJWK, Thumbprint: c.Thumbprint, Origin: c.Origin, Protocol: c.Protocol, PopKeySealed: c.PoPKeySealed})
}
func (r *Resolver) RemotePairedConnectionByID(ctx context.Context, id string) (RemotePairedConnection, error) {
	if r.sq != nil {
		x, err := r.sq.RemotePairedConnectionByID(ctx, id)
		return RemotePairedConnection{x.ConnectionID, x.PublicJwk, x.Thumbprint, x.Origin, x.Protocol, x.PopKeySealed}, notFoundOr(err)
	}
	x, err := r.pg.RemotePairedConnectionByID(ctx, id)
	return RemotePairedConnection{x.ConnectionID, x.PublicJwk, x.Thumbprint, x.Origin, x.Protocol, x.PopKeySealed}, notFoundOr(err)
}

// ClaimRemotePairingCode records a code's verifier and reports false when the
// code already opened an invitation.
func (r *Resolver) ClaimRemotePairingCode(ctx context.Context, verifier []byte) (bool, error) {
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.ClaimRemotePairingCode(ctx, verifier)
	} else {
		n, err = r.pg.ClaimRemotePairingCode(ctx, verifier)
	}
	return n == 1, err
}

// RemotePairingCodeClaimed reports whether ClaimRemotePairingCode already
// recorded this verifier.
func (r *Resolver) RemotePairingCodeClaimed(ctx context.Context, verifier []byte) (bool, error) {
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.CountRemotePairingCodeClaims(ctx, verifier)
	} else {
		n, err = r.pg.CountRemotePairingCodeClaims(ctx, verifier)
	}
	return n > 0, err
}
func (r *Resolver) ClaimRemotePairingReplay(ctx context.Context, thumbprint string, v []byte, expires time.Time) (bool, error) {
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.ClaimRemotePairingReplay(ctx, sqlitegen.ClaimRemotePairingReplayParams{Thumbprint: thumbprint, JtiVerifier: v, ExpiresAt: encodeTime(expires)})
	} else {
		n, err = r.pg.ClaimRemotePairingReplay(ctx, pggen.ClaimRemotePairingReplayParams{Thumbprint: thumbprint, JtiVerifier: v, ExpiresAt: pgTimestamp(expires)})
	}
	return n == 1, err
}
func (r *Resolver) CountRemotePairingReplays(ctx context.Context) (int64, error) {
	if r.sq != nil {
		return r.sq.CountRemotePairingReplays(ctx)
	}
	return r.pg.CountRemotePairingReplays(ctx)
}
func (r *Resolver) CountRemotePairingReplaysForKey(ctx context.Context, thumbprint string) (int64, error) {
	if r.sq != nil {
		return r.sq.CountRemotePairingReplaysForKey(ctx, thumbprint)
	}
	return r.pg.CountRemotePairingReplaysForKey(ctx, thumbprint)
}
func (r *Resolver) PruneRemotePairingState(ctx context.Context, now time.Time) error {
	if r.sq != nil {
		if err := r.sq.PruneRemotePairingReplays(ctx, encodeTime(now)); err != nil {
			return err
		}
		if err := r.sq.ClearDeadRemotePairedKeys(ctx, encodeTime(now)); err != nil {
			return err
		}
		return r.sq.PruneRemotePairingInvites(ctx, encodeTime(now))
	}
	if err := r.pg.PruneRemotePairingReplays(ctx, pgTimestamp(now)); err != nil {
		return err
	}
	if err := r.pg.ClearDeadRemotePairedKeys(ctx, pgTimestamp(now)); err != nil {
		return err
	}
	return r.pg.PruneRemotePairingInvites(ctx, pgTimestamp(now))
}

// restorePairingNextEpoch supports archives predating the pairing schema.
func (r *Resolver) restorePairingNextEpoch(ctx context.Context, next int64) (int64, error) {
	var n int64
	var err error
	if r.sq != nil {
		err = r.sqdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='remote_pairing_invites'`).Scan(&n)
	} else {
		err = r.pgdb.QueryRow(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_class WHERE relkind IN ('r','p') AND oid=to_regclass('remote_pairing_invites')`).Scan(&n)
	}
	if err != nil {
		return 0, err
	}
	if n == 0 {
		return r.restoreEmailInvitationNextEpoch(ctx, next)
	}
	var raw any
	if r.sq != nil {
		raw, err = r.sq.RemotePairingMaxCredentialEpoch(ctx)
	} else {
		raw, err = r.pg.RemotePairingMaxCredentialEpoch(ctx)
	}
	if err != nil {
		return 0, err
	}
	v, err := nextEpoch(raw)
	if err != nil {
		return 0, err
	}
	return r.restoreEmailInvitationNextEpoch(ctx, max(next, v))
}

func nullablePGTime(t pgtype.Timestamptz) time.Time {
	if !t.Valid {
		return time.Time{}
	}
	return canon(t.Time)
}
