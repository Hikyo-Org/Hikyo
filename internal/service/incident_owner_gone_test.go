package service

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/authz"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/tx"
)

// settleGone at an org that no longer resolves (owner decision B of the #1538
// review). No org operation can be authorized there, so the check takes the
// instance incident operation, before anything is authorized at the org: a caller
// holding credential-reset at instance scope confirms an id gone from the instance,
// sees an id held elsewhere unconfirmed (not found), and records no denial. Any
// other caller, here one holding credential-reset in a live org, is blocked and the
// existence probe never runs. An owner cannot reach that last case end to end: an
// instance-scope incident is loaded only under the same instance authority
// (isolation TestIncidentTenantOwnersSettleAnItemWhoseOrgIsGone).
func TestIncidentSettleGoneAtADeletedOrgTakesTheInstanceOperation(t *testing.T) {
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			db, err := openServiceFixture(t, preparationDatabase(t, engine))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			ctx := t.Context()
			exec := func(q string) {
				t.Helper()
				var err error
				if db.Engine() == store.EnginePostgres {
					_, err = db.PG().Exec(ctx, q)
				} else {
					_, err = db.SQLiteWrite().ExecContext(ctx, q)
				}
				if err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			denials := func() int64 {
				t.Helper()
				const q = `SELECT (SELECT COUNT(*) FROM audit_tenant_events WHERE type='grant.denied') + (SELECT COUNT(*) FROM audit_instance_events WHERE type='grant.denied')`
				var n int64
				var err error
				if db.Engine() == store.EnginePostgres {
					err = db.PG().QueryRow(ctx, q).Scan(&n)
				} else {
					err = db.SQLiteWrite().QueryRowContext(ctx, q).Scan(&n)
				}
				if err != nil {
					t.Fatal(err)
				}
				return n
			}
			const ts = `'2026-08-17T00:00:00Z'`
			exec(`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_live','Live',TRUE,'{}',` + ts + `)`)
			exec(`INSERT INTO principals (id,kind,created_at) VALUES ('usr_gone_inst','human',` + ts + `)`)
			exec(`INSERT INTO principals (id,kind,created_at) VALUES ('usr_gone_org','human',` + ts + `)`)
			exec(`INSERT INTO grants (id,principal_id,capability,org_id,created_at) VALUES ('gr_gone_inst','usr_gone_inst','credential-reset',NULL,` + ts + `)`)
			exec(`INSERT INTO grants (id,principal_id,capability,org_id,created_at) VALUES ('gr_gone_org','usr_gone_org','credential-reset','org_live',` + ts + `)`)
			o := &incidentOwners{s: &Incidents{DB: db}}
			for _, tc := range []struct {
				name      string
				actor     domain.PrincipalID
				elsewhere bool
				want      IncidentOwnerResult
				wantErr   error
				probed    bool
			}{
				{"instance-gone", "usr_gone_inst", false, OwnerConfirmed, nil, true},
				{"instance-elsewhere", "usr_gone_inst", true, OwnerUnconfirmed, domain.ErrNotFound, true},
				{"org-caller", "usr_gone_org", false, OwnerBlocked, nil, false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					before := denials()
					probed := false
					res, err := o.settleGone(ctx, LocalPrincipal(tc.actor), "org_deleted", func(context.Context, store.ReadRepos, *authz.TxAuthorizer, authz.Proof) (bool, error) {
						probed = true
						return tc.elsewhere, nil
					})
					if res != tc.want || !errors.Is(err, tc.wantErr) || (tc.wantErr == nil && err != nil) {
						t.Errorf("settleGone = %v, %v; want %v, %v", res, err, tc.want, tc.wantErr)
					}
					if probed != tc.probed {
						t.Errorf("existence probe ran = %v, want %v", probed, tc.probed)
					}
					if tc.probed {
						if n := denials() - before; n != 0 {
							t.Errorf("an instance caller recorded %d grant.denied events, want 0", n)
						}
					}
				})
			}
		})
	}
}

// The rotation owner's org operation refuses like the tenant owners' does: blocked
// (ErrUnauthorized), not the masked not found. No owner reaches this today
// (incidentByID takes the same capability first), so it is driven here.
func TestIncidentRotationAbsentIsBlockedByARefusedOrgOperation(t *testing.T) {
	for _, engine := range []store.Engine{store.EngineSQLite, store.EnginePostgres} {
		t.Run(string(engine), func(t *testing.T) {
			db, err := openServiceFixture(t, preparationDatabase(t, engine))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db.Close() })
			ctx := t.Context()
			for _, q := range []string{
				`INSERT INTO orgs (id,name,active,metadata,created_at) VALUES ('org_live','Live',TRUE,'{}','2026-08-17T00:00:00Z')`,
				`INSERT INTO principals (id,kind,created_at) VALUES ('usr_no_grant','human','2026-08-17T00:00:00Z')`,
			} {
				if db.Engine() == store.EnginePostgres {
					_, err = db.PG().Exec(ctx, q)
				} else {
					_, err = db.SQLiteWrite().ExecContext(ctx, q)
				}
				if err != nil {
					t.Fatalf("%s: %v", q, err)
				}
			}
			if err := tx.Write(ctx, db, func(ctx context.Context, r store.Repos, az *authz.TxAuthorizer) error {
				caller, err := LocalPrincipal("usr_no_grant").resolve(ctx, az, time.Now())
				if err != nil {
					return err
				}
				az.SetClock(time.Now())
				_, err = ownerRun{r: r, az: az, caller: caller, scope: domain.Scope{Org: "org_live"}}.rotationAbsent(ctx, "rot_none")
				if !errors.Is(err, domain.ErrUnauthorized) {
					t.Errorf("rotationAbsent refused at a live org = %v, want ErrUnauthorized", err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
		})
	}
}
