package authn

// Restore reconciliation storage (#76, ops spec § 11 restore checklist,
// threat model § Compromise assumptions).
//
// It sits on the resolution surface for the sharpest version of the reason
// everything else here does. A restore invalidates every authentication
// artifact in the restored state and leaves every grant inert; at that
// instant NO principal can authorize anything, so a reconciliation that
// itself required authorization could never run. The circularity is not
// awkward, it is total — which is why these four are local-host-authority
// operations reading and writing the same class=authn tables the session
// lifecycle does, and why the two writers are named in the pinned
// enumerated writer list (internal/lint.ResolutionSurfaceWriters).

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store/pggen"
	"github.com/Hikyo-Org/hikyo/internal/store/sqlitegen"
)

// RestoreState is the instance's restore posture.
//
// CredentialEpoch and RestoreEpoch are deliberately separate. Any epoch bump
// advances the first; only a restore advances the second. Equal values mean
// the current epoch was reached BY RESTORING and reconciliation is
// outstanding; RestoreEpoch of zero means this instance has never been
// restored at all.
type RestoreState struct {
	CredentialEpoch int64
	RestoreEpoch    int64
	// ReactivatedAt is the instant the restored instance came back, and the
	// zero time when it never was. It anchors the federated-token skew
	// predicate the machine-identities ADR fixes (iat > reactivated_at + 60 s).
	ReactivatedAt time.Time
}

// Restored reports whether reconciliation is outstanding for anybody.
func (s RestoreState) Restored() bool { return s.RestoreEpoch > 0 }

// PrincipalRef names a principal awaiting reconciliation. It carries the kind
// because the operator's decision differs by it: a human is re-established
// through the credential-establishment authority, a machine's bearer
// credentials are never re-activated and must be re-minted.
type PrincipalRef struct {
	ID   domain.PrincipalID
	Kind string
}

// RestoreState reads the instance's restore posture.
func (r *Resolver) RestoreState(ctx context.Context) (RestoreState, error) {
	if r.sq != nil {
		row, err := r.sq.GetRestoreState(ctx)
		if err != nil {
			return RestoreState{}, fmt.Errorf("authn: read restore state: %w", err)
		}
		out := RestoreState{CredentialEpoch: row.CredentialEpoch, RestoreEpoch: row.RestoreEpoch}
		if row.ReactivatedAt.Valid {
			if out.ReactivatedAt, err = decodeTime(row.ReactivatedAt.String); err != nil {
				return RestoreState{}, fmt.Errorf("authn: decode reactivated_at: %w", err)
			}
		}
		return out, nil
	}
	row, err := r.pg.GetRestoreState(ctx)
	if err != nil {
		return RestoreState{}, fmt.Errorf("authn: read restore state: %w", err)
	}
	out := RestoreState{CredentialEpoch: row.CredentialEpoch, RestoreEpoch: row.RestoreEpoch}
	if row.ReactivatedAt.Valid {
		out.ReactivatedAt = canon(row.ReactivatedAt.Time)
	}
	return out, nil
}

// AdvanceRestoreEpoch is the restore's single act of invalidation: one
// increment, and every artifact carrying a different epoch — password
// verifiers, TOTP seeds, recovery-code batches, WebAuthn credentials, browser
// and CLI sessions, machine bearer credentials, OIDC links, and every
// single-use artifact — becomes inert by predicate rather than by a sweep
// somebody could get half-way through.
//
// The new epoch is NOT the archive's counter + 1: it is one past the LARGEST
// epoch stamp found anywhere in the restored state, and every principal's
// reconciliation stamp is stripped. An archive is forgeable by anyone holding
// the PUBLIC recipient, so an epoch or reconciliation stamp inside it is
// attacker-controlled data; trusting either would let a forged archive plant
// a credential stamped one epoch ahead, or a principal stamped
// pre-reconciled, and have the restore itself activate them (K2: restored
// verifiers never trusted).
//
// It runs INSIDE the restore's own transaction (postgres) or against the
// staged database file before it is published (sqlite), so there is no
// instant at which restored rows are reachable under the old epoch.
func (r *Resolver) AdvanceRestoreEpoch(ctx context.Context, now time.Time) error {
	if r.sq != nil {
		next, err := r.restoreNextEpoch(ctx)
		if err != nil {
			return err
		}
		stamp := encodeTime(now)
		if err := r.sq.AdvanceRestoreEpoch(ctx, sqlitegen.AdvanceRestoreEpochParams{
			CredentialEpoch: next,
			RestoreEpoch:    next,
			ReactivatedAt:   sql.NullString{String: stamp, Valid: true},
			UpdatedAt:       stamp,
		}); err != nil {
			return fmt.Errorf("authn: advance restore epoch: %w", err)
		}
		if err := r.sq.MarkAllPrincipalsUnreconciled(ctx); err != nil {
			return fmt.Errorf("authn: mark principals unreconciled: %w", err)
		}
		return r.retireRestoredPendingHumanProofs(ctx)
	}
	next, err := r.restoreNextEpoch(ctx)
	if err != nil {
		return err
	}
	if err := r.pg.AdvanceRestoreEpoch(ctx, pggen.AdvanceRestoreEpochParams{
		CredentialEpoch: next,
		RestoreEpoch:    next,
		ReactivatedAt:   pgTimestamp(now),
		UpdatedAt:       pgTimestamp(now),
	}); err != nil {
		return fmt.Errorf("authn: advance restore epoch: %w", err)
	}
	if err := r.pg.MarkAllPrincipalsUnreconciled(ctx); err != nil {
		return fmt.Errorf("authn: mark principals unreconciled: %w", err)
	}
	return r.retireRestoredPendingHumanProofs(ctx)
}

// retireRestoredPendingHumanProofs removes proofs that carry assurance from the
// old epoch without carrying an epoch stamp themselves. Reconciliation cannot
// turn those proofs into a new session. Consumed rows remain as provenance.
func (r *Resolver) retireRestoredPendingHumanProofs(ctx context.Context) error {
	challenges, handoffs, err := r.restoredPendingHumanProofTables(ctx)
	if err != nil {
		return fmt.Errorf("authn: probe restored pending human proof tables: %w", err)
	}
	if r.sq != nil {
		if challenges {
			if err := r.sq.RetireRestoredPendingLoginChallenges(ctx); err != nil {
				return fmt.Errorf("authn: retire restored login challenges: %w", err)
			}
		}
		if handoffs {
			if err := r.sq.RetireRestoredApprovedWorkspaceHandoffs(ctx); err != nil {
				return fmt.Errorf("authn: retire restored workspace approvals: %w", err)
			}
		}
		return nil
	}
	if challenges {
		if err := r.pg.RetireRestoredPendingLoginChallenges(ctx); err != nil {
			return fmt.Errorf("authn: retire restored login challenges: %w", err)
		}
	}
	if handoffs {
		if err := r.pg.RetireRestoredApprovedWorkspaceHandoffs(ctx); err != nil {
			return fmt.Errorf("authn: retire restored workspace approvals: %w", err)
		}
	}
	return nil
}

// restoredPendingHumanProofTables probes the fixed historical schema before
// executing generated writes. Both required predicates have existed since each
// table's first migration (workspace 00020, login challenges 00056). PostgreSQL
// must never discover optional-table absence through a transaction-aborting write.
func (r *Resolver) restoredPendingHumanProofTables(ctx context.Context) (challenges, handoffs bool, err error) {
	if r.sq != nil {
		err = r.sqdb.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'login_challenges'),
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'workspace_handoffs')`).Scan(&challenges, &handoffs)
		return
	}
	err = r.pgdb.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('login_challenges')),
		EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('workspace_handoffs'))`).Scan(&challenges, &handoffs)
	return
}

// InvalidateRestoredAdapterCredentials destroys custody of every restored
// outbound provider credential. A PAT is checked by Forgejo, not Hikyo's
// credential epoch, so an epoch bump alone cannot make a restored PAT inert.
// It also cancels the open route moves and releases what they held.
func (r *Resolver) InvalidateRestoredAdapterCredentials(ctx context.Context, now time.Time) error {
	var moves bool
	var probeErr error
	if r.sq != nil {
		probeErr = r.sqdb.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM sqlite_master WHERE type='table' AND name='adapter_route_moves')`).Scan(&moves)
	} else {
		probeErr = r.pgdb.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r','p') AND oid=to_regclass('adapter_route_moves'))`).Scan(&moves)
	}
	if probeErr != nil {
		return fmt.Errorf("authn: probe restored adapter route moves: %w", probeErr)
	}
	if r.sq != nil {
		if err := r.sq.InvalidateRestoredAdapterCredentials(ctx); err != nil {
			return fmt.Errorf("authn: invalidate restored adapter credentials: %w", err)
		}
		if moves {
			if err := r.sq.InvalidateRestoredAdapterRouteMoves(ctx); err != nil {
				return fmt.Errorf("authn: invalidate restored adapter route credentials: %w", err)
			}
			return r.releaseRestoredAdapterMoves(ctx, now)
		}
		return nil
	}
	if err := r.pg.InvalidateRestoredAdapterCredentials(ctx); err != nil {
		return fmt.Errorf("authn: invalidate restored adapter credentials: %w", err)
	}
	if moves {
		if err := r.pg.InvalidateRestoredAdapterRouteMoves(ctx); err != nil {
			return fmt.Errorf("authn: invalidate restored adapter route credentials: %w", err)
		}
		return r.releaseRestoredAdapterMoves(ctx, now)
	}
	return nil
}

// releaseRestoredAdapterMoves puts the adapters and targets of the retired moves back in use on
// their old route. Without it no push, move or removal accepts them, and no job could finish them.
func (r *Resolver) releaseRestoredAdapterMoves(ctx context.Context, now time.Time) error {
	var steps []func(context.Context) error
	if r.sq != nil {
		steps = append(steps, func(ctx context.Context) error {
			return r.sq.SupersedeRestoredAdapterMoveJobs(ctx, sql.NullString{String: encodeTime(now), Valid: true})
		}, r.sq.ReleaseRestoredMovingAdapterTargets, r.sq.ReleaseRestoredMovingAdapters, r.sq.DeleteRestoredAdapterRouteClaims)
	} else {
		steps = append(steps, func(ctx context.Context) error {
			return r.pg.SupersedeRestoredAdapterMoveJobs(ctx, pgTimestamp(now))
		}, r.pg.ReleaseRestoredMovingAdapterTargets, r.pg.ReleaseRestoredMovingAdapters, r.pg.DeleteRestoredAdapterRouteClaims)
	}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return fmt.Errorf("authn: release restored adapter moves: %w", err)
		}
	}
	return nil
}

// InvalidateRestoredDynamicProviderCredentials destroys custody of every
// restored dynamic-secret provider admin credential, for the same reason as
// adapter PATs: it authenticates to an external engine with no local epoch.
func (r *Resolver) InvalidateRestoredDynamicProviderCredentials(ctx context.Context) error {
	if r.sq != nil {
		if err := r.sq.InvalidateRestoredDynamicProviderCredentials(ctx); err != nil {
			return fmt.Errorf("authn: invalidate restored dynamic provider credentials: %w", err)
		}
		return nil
	}
	if err := r.pg.InvalidateRestoredDynamicProviderCredentials(ctx); err != nil {
		return fmt.Errorf("authn: invalidate restored dynamic provider credentials: %w", err)
	}
	return nil
}

// InvalidateRestoredExternalCredentials destroys every restored credential
// whose verifier lives outside this instance's epoch boundary.
func (r *Resolver) InvalidateRestoredExternalCredentials(ctx context.Context, now time.Time) error {
	tables, err := r.restoredExternalCredentialTables(ctx)
	if err != nil {
		return fmt.Errorf("authn: probe restored external credential tables: %w", err)
	}
	if r.sq != nil {
		at := encodeTime(now)
		if tables.oidc {
			if err := r.sq.InvalidateRestoredOIDCProviderCredentials(ctx, at); err != nil {
				return fmt.Errorf("authn: invalidate restored OIDC credentials: %w", err)
			}
		}
		if tables.oauth2 {
			if err := r.sq.InvalidateRestoredOAuth2ProviderCredentials(ctx, at); err != nil {
				return fmt.Errorf("authn: invalidate restored OAuth2 credentials: %w", err)
			}
		}
		if tables.remotes {
			if err := r.sq.DeleteRestoredRemotes(ctx); err != nil {
				return fmt.Errorf("authn: delete restored remotes: %w", err)
			}
		}
		return nil
	}
	at := pgTimestamp(now)
	if tables.oidc {
		if err := r.pg.InvalidateRestoredOIDCProviderCredentials(ctx, at); err != nil {
			return fmt.Errorf("authn: invalidate restored OIDC credentials: %w", err)
		}
	}
	if tables.oauth2 {
		if err := r.pg.InvalidateRestoredOAuth2ProviderCredentials(ctx, at); err != nil {
			return fmt.Errorf("authn: invalidate restored OAuth2 credentials: %w", err)
		}
	}
	if tables.remotes {
		if err := r.pg.DeleteRestoredRemotes(ctx); err != nil {
			return fmt.Errorf("authn: delete restored remotes: %w", err)
		}
	}
	return nil
}

type restoredExternalTables struct {
	oidc    bool
	oauth2  bool
	remotes bool
}

// restoredExternalCredentialTables probes before issuing writes. PostgreSQL
// aborts a transaction after an undefined-table error, so catching that error
// after a write is too late for older archives whose migrations have not run.
func (r *Resolver) restoredExternalCredentialTables(ctx context.Context) (restoredExternalTables, error) {
	var tables restoredExternalTables
	if r.sq != nil {
		err := r.sqdb.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'oidc_providers'),
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'oauth2_providers'),
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'remotes')`).Scan(&tables.oidc, &tables.oauth2, &tables.remotes)
		return tables, err
	}
	err := r.pgdb.QueryRow(ctx, `SELECT
		EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('oidc_providers')),
		EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('oauth2_providers')),
		EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('remotes'))`).Scan(&tables.oidc, &tables.oauth2, &tables.remotes)
	return tables, err
}

// HoldRestoredPKIIssuers suspends minting on every restored CA issuer (#154,
// pki ADR D8): a restore can resurrect certificates revoked after the backup
// was taken, so no issuer mints again until an operator reconciles it. An
// archive older than migration 00064 has no pki_issuers table and nothing to
// hold; its presence is read from the restored catalog, like the post-legacy
// credential tables below.
func (r *Resolver) HoldRestoredPKIIssuers(ctx context.Context) error {
	var present int64
	var err error
	if r.sq != nil {
		err = r.sqdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'pki_issuers'`).Scan(&present)
	} else {
		err = r.pgdb.QueryRow(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('pki_issuers')`).Scan(&present)
	}
	if err != nil {
		return fmt.Errorf("authn: probe restored pki_issuers: %w", err)
	}
	if present == 0 {
		return nil
	}
	if r.sq != nil {
		err = r.sq.HoldRestoredPKIIssuers(ctx)
	} else {
		err = r.pg.HoldRestoredPKIIssuers(ctx)
	}
	if err != nil {
		return fmt.Errorf("authn: hold restored PKI issuers: %w", err)
	}
	return nil
}

// HoldRestoredRotations holds every restored scheduled rotation (#148,
// decision 9): a restored instance must not mint against a provider before its
// operator has reconciled grants, so no rotation starts a run until `rotation
// release-hold`. The closure runs against the archive's own schema, read from
// the restored catalog. An archive without the rotations table holds nothing; one
// that has the table but not the restore_hold column (migrations 00091 to 00093,
// pre-release builds) cannot be held, so its active rotations are paused instead,
// which the operator must resume by hand.
func (r *Resolver) HoldRestoredRotations(ctx context.Context, now time.Time) error {
	var table, column bool
	var err error
	if r.sq != nil {
		err = r.sqdb.QueryRowContext(ctx, `SELECT
			EXISTS(SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = 'rotations'),
			EXISTS(SELECT 1 FROM pragma_table_info('rotations') WHERE name = 'restore_hold')`).Scan(&table, &column)
	} else {
		err = r.pgdb.QueryRow(ctx, `SELECT
			EXISTS(SELECT 1 FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('rotations')),
			EXISTS(SELECT 1 FROM pg_catalog.pg_attribute WHERE attrelid = to_regclass('rotations') AND attname = 'restore_hold' AND NOT attisdropped)`).Scan(&table, &column)
	}
	if err != nil {
		return fmt.Errorf("authn: probe restored rotations: %w", err)
	}
	if !table {
		return nil
	}
	switch {
	case r.sq != nil && column:
		err = r.sq.HoldRestoredRotations(ctx, encodeTime(now))
	case r.sq != nil:
		err = r.sq.PauseRestoredRotations(ctx, encodeTime(now))
	case column:
		err = r.pg.HoldRestoredRotations(ctx, pgTimestamp(now))
	default:
		err = r.pg.PauseRestoredRotations(ctx, pgTimestamp(now))
	}
	if err != nil {
		return fmt.Errorf("authn: hold restored rotations: %w", err)
	}
	return nil
}

// restoreNextEpoch is one past the largest epoch stamp in the restored state.
// A restore runs against the ARCHIVE's schema before rolling forward, so the
// credential tables added after the pinned legacy genesis (00057:
// oauth2_transactions, registration_signups) exist only in an archive new
// enough to have them. Their presence is read from the restored catalog, not
// from the archive's claimed version: a table that is absent can hold no
// stamp, and one that is present is always scanned. They arrive in one
// migration, so a schema holding only one of them is not one this binary
// wrote and is refused.
func (r *Resolver) restoreNextEpoch(ctx context.Context) (int64, error) {
	var legacy any
	var err error
	if r.sq != nil {
		legacy, err = r.sq.MaxKnownCredentialEpoch(ctx)
	} else {
		legacy, err = r.pg.MaxKnownCredentialEpoch(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("authn: read max credential epoch: %w", err)
	}
	next, err := nextEpoch(legacy)
	if err != nil {
		return 0, err
	}
	present, err := r.restoredPostLegacyTables(ctx)
	if err != nil {
		return 0, fmt.Errorf("authn: probe post-legacy credential tables: %w", err)
	}
	switch present {
	case 0:
		return r.restoreDeveloperNextEpoch(ctx, next)
	case postLegacyEpochTables:
	default:
		return 0, fmt.Errorf("authn: restored schema carries %d of the %d post-legacy credential tables: refusing an unknown schema", present, postLegacyEpochTables)
	}
	var post any
	if r.sq != nil {
		post, err = r.sq.PostLegacyMaxCredentialEpoch(ctx)
	} else {
		post, err = r.pg.PostLegacyMaxCredentialEpoch(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("authn: read post-legacy max credential epoch: %w", err)
	}
	postNext, err := nextEpoch(post)
	if err != nil {
		return 0, err
	}
	return r.restoreDeveloperNextEpoch(ctx, max(next, postNext))
}

// restoreDeveloperNextEpoch scans 00074 credential stamps only when its table
// exists in the restored archive. Older archives remain valid without it.
func (r *Resolver) restoreDeveloperNextEpoch(ctx context.Context, next int64) (int64, error) {
	var present int64
	var err error
	if r.sq != nil {
		err = r.sqdb.QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name = 'developer_credentials'`).Scan(&present)
	} else {
		err = r.pgdb.QueryRow(ctx, `SELECT COUNT(*) FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid = to_regclass('developer_credentials')`).Scan(&present)
	}
	if err != nil {
		return 0, fmt.Errorf("authn: probe restored developer credentials: %w", err)
	}
	if present == 0 {
		return r.restorePairingNextEpoch(ctx, next)
	}
	var raw any
	if r.sq != nil {
		raw, err = r.sq.DeveloperMaxCredentialEpoch(ctx)
	} else {
		raw, err = r.pg.DeveloperMaxCredentialEpoch(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("authn: read restored developer credential epochs: %w", err)
	}
	developerNext, err := nextEpoch(raw)
	if err != nil {
		return 0, err
	}
	return r.restorePairingNextEpoch(ctx, max(next, developerNext))
}

// postLegacyEpochTables is how many tables PostLegacyMaxCredentialEpoch scans.
const postLegacyEpochTables = 2

// restoredPostLegacyTables counts the post-legacy credential tables present in
// the restored schema. sqlc cannot parse a catalog read, so this is the one
// raw statement here; it names tables, never data.
func (r *Resolver) restoredPostLegacyTables(ctx context.Context) (int64, error) {
	var present int64
	if r.sq != nil {
		err := r.sqdb.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM sqlite_master WHERE type = 'table' AND name IN ('oauth2_transactions', 'registration_signups')`).Scan(&present)
		return present, err
	}
	// Tables only, as sqlite's type = 'table': to_regclass would also resolve
	// a view or sequence of the same name.
	err := r.pgdb.QueryRow(ctx,
		`SELECT COUNT(*) FROM pg_catalog.pg_class WHERE relkind IN ('r', 'p') AND oid IN (to_regclass('oauth2_transactions'), to_regclass('registration_signups'))`).Scan(&present)
	return present, err
}

// maxSaneEpoch bounds the epoch a restore will accept from restored state.
// The stamps are archive data — attacker-writable — and an int64 stamp at
// MaxInt64 would wrap the +1 to MinInt64, an epoch value an attacker can also
// plant a credential at. One bump per restore never approaches 2^32 in any
// legitimate history, so anything above it is a forged counter and the
// restore refuses it by name instead of wrapping around it.
const maxSaneEpoch = int64(1) << 32

// nextEpoch parses the MAX() aggregate (sqlc types it any because an
// aggregate is nullable) and refuses shapes it does not recognise rather than
// defaulting: a wrong default here is a live pre-restore credential.
func nextEpoch(maxEpoch any) (int64, error) {
	switch v := maxEpoch.(type) {
	case int64:
		if v < 0 || v > maxSaneEpoch {
			return 0, fmt.Errorf("authn: credential epoch %d in restored state is outside the sane range [0, %d] — forged archive bookkeeping refused", v, maxSaneEpoch)
		}
		return v + 1, nil
	default:
		return 0, fmt.Errorf("authn: max credential epoch has unexpected type %T", maxEpoch)
	}
}

// ReconcilePrincipal commits one principal's reconciliation, restoring its
// grants to force. It takes ONE principal id and returns whether that
// principal existed; there is deliberately no variant taking a set, a filter
// or an "all" flag, at any layer above or below this one.
//
// The commit covers `manual` origins ONLY (#73, scim-provisioning ADR section
// 9.1). Every restored `scim` origin this principal holds is dropped in the
// SAME act, and a grant row whose last origin that was is dropped with it — so
// a user the identity provider deprovisioned after the backup was taken is
// never re-authorized, not even for the window between restore and the IdP's
// next cycle. Re-assertion rebuilds SCIM origins from live truth.
//
// The drop lives HERE, at the one statement every reconciliation routes
// through, rather than in the service: a second commit path added later would
// otherwise silently re-activate what this one refuses.
func (r *Resolver) ReconcilePrincipal(ctx context.Context, p domain.PrincipalID) (bool, error) {
	if err := r.dropRestoredSCIMOrigins(ctx, p); err != nil {
		return false, err
	}
	var n int64
	var err error
	if r.sq != nil {
		n, err = r.sq.ReconcilePrincipal(ctx, string(p))
	} else {
		n, err = r.pg.ReconcilePrincipal(ctx, string(p))
	}
	if err != nil {
		return false, fmt.Errorf("authn: reconcile principal: %w", err)
	}
	return n > 0, nil
}

// dropRestoredSCIMOrigins releases this principal's `scim` origins and deletes
// any grant row they were the last hold on.
//
// It runs unconditionally, not only when a restore is outstanding: a
// reconciliation that is not answering a restore reaches a principal holding
// no restored origins, so the statements match nothing and the act is a no-op.
// Gating it on the restore state would add a read whose only effect is to make
// the guarantee conditional on a second fact being right.
func (r *Resolver) dropRestoredSCIMOrigins(ctx context.Context, p domain.PrincipalID) error {
	// The principal-row lock every grant writer takes (#54 B14): the origin
	// arithmetic below is a read-modify-write over this principal's grant rows,
	// and it has to serialize against every other one.
	// An unknown principal is not an error HERE: ReconcilePrincipal's own row
	// count is what answers "did this principal exist", and reporting it twice
	// with two different shapes is how a caller ends up handling one of them.
	switch err := r.LockPrincipalRow(ctx, p); {
	case err == nil:
	case errors.Is(err, domain.ErrNotFound):
		return nil
	default:
		return err
	}
	if r.sq != nil {
		if _, err := r.sq.DropRestoredSCIMOrigins(ctx, string(p)); err != nil {
			return fmt.Errorf("authn: drop restored scim origins: %w", err)
		}
		if _, err := r.sq.DeleteOriginlessGrantsForPrincipal(ctx, string(p)); err != nil {
			return fmt.Errorf("authn: delete originless grants: %w", err)
		}
		return nil
	}
	if _, err := r.pg.DropRestoredSCIMOrigins(ctx, string(p)); err != nil {
		return fmt.Errorf("authn: drop restored scim origins: %w", err)
	}
	if _, err := r.pg.DeleteOriginlessGrantsForPrincipal(ctx, string(p)); err != nil {
		return fmt.Errorf("authn: delete originless grants: %w", err)
	}
	return nil
}

// UnreconciledPrincipals lists who is still inert. Reading the outstanding
// set is not accepting it — the operator needs to know who is waiting in
// order to reconcile them one at a time.
func (r *Resolver) UnreconciledPrincipals(ctx context.Context) ([]PrincipalRef, error) {
	var out []PrincipalRef
	if r.sq != nil {
		rows, err := r.sq.ListUnreconciledPrincipals(ctx)
		if err != nil {
			return nil, fmt.Errorf("authn: list unreconciled principals: %w", err)
		}
		for _, row := range rows {
			out = append(out, PrincipalRef{ID: domain.PrincipalID(row.ID), Kind: row.Kind})
		}
		return out, nil
	}
	rows, err := r.pg.ListUnreconciledPrincipals(ctx)
	if err != nil {
		return nil, fmt.Errorf("authn: list unreconciled principals: %w", err)
	}
	for _, row := range rows {
		out = append(out, PrincipalRef{ID: domain.PrincipalID(row.ID), Kind: row.Kind})
	}
	return out, nil
}
