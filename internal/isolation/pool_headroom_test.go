package isolation

import (
	"context"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// leaveOneConnection holds every pooled connection a read can use except one,
// until the test ends.
func leaveOneConnection(t *testing.T, db *store.DB) {
	t.Helper()
	if db.Engine() == store.EnginePostgres {
		for range db.PG().Config().MaxConns - 1 {
			conn, err := db.PG().Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(conn.Release)
		}
		return
	}
	for range db.ConnectionPoolLimits().ReadOnly - 1 {
		conn, err := db.SQLiteRead().Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}
}

// An operation that needs a second pooled connection while its transaction
// holds the first cannot finish once enough of them run together: each waits
// for a connection another one holds. So each must complete with only one free.
func TestOperationsNeedOnePooledConnection(t *testing.T) {
	forEngines(t, func(t *testing.T, db *store.DB) {
		me := service.LocalPrincipal(alice)
		transitSvc, _ := transitEnv(t, db, "")
		coordination := db.Coordination()
		transitSvc.Shared = coordination
		key := mustTransitKey(t, transitSvc, service.CreateTransitKeyRequest{Name: "headroom", Algorithm: "xchacha20-poly1305", Custody: "software"})

		// Under HA every sealer lookup revalidates the project key in the store.
		keyring := probeKeyring(t, db)
		keyring.SetHAFreshness(true)
		t.Cleanup(func() { keyring.SetHAFreshness(false) })
		publishRevisions(t, db, 1)
		revisions := &service.Revisions{DB: db, Keyring: keyring}

		// As in the app, the mailer predicate reads the runtime configuration row.
		registration := newRegistration(t, service.RegistrationConfig{DB: db, PublicOriginExplicit: true,
			MailConfigured: func(ctx context.Context) (bool, error) {
				_, err := coordination.CurrentSelfConfigGeneration(ctx)
				return err == nil, err
			}})
		policy := service.RegistrationPolicyInput{Landing: orgTemplateLanding(), Local: &service.RegistrationLocalEntry{}}
		if _, err := registration.Put(t.Context(), service.LocalPrincipal(orgAdmin), orgAReg, policy, ""); err != nil {
			t.Fatal(err)
		}

		instanceMail := &service.InstanceMail{DB: db, Capture: func(ctx context.Context) (*runtimeconfig.Bundle, error) {
			_, err := coordination.CurrentSelfConfigGeneration(ctx)
			return &runtimeconfig.Bundle{}, err
		}}

		leaveOneConnection(t, db)
		for _, op := range []struct {
			name string
			run  func(context.Context) error
		}{
			{"transit", func(ctx context.Context) error {
				_, err := transitSvc.Encrypt(ctx, me, transitScope, key.Name, []byte("value"), nil, 0)
				return err
			}},
			{"revision", func(ctx context.Context) error {
				_, err := revisions.Show(ctx, service.LocalPrincipal(custodian), transitScope, 0)
				return err
			}},
			{"policy edit", func(ctx context.Context) error {
				_, err := registration.Put(ctx, service.LocalPrincipal(orgAdmin), orgAReg, policy, "")
				return err
			}},
			{"mail status", func(ctx context.Context) error {
				_, err := instanceMail.Configured(ctx, service.LocalPrincipal(root))
				return err
			}},
			{"sign-up door", func(ctx context.Context) error {
				door, err := registration.SignupDoor(ctx, orgAReg)
				if err == nil && !door.Open {
					t.Errorf("door = %+v, want open", door)
				}
				return err
			}},
		} {
			t.Run(op.name, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
				defer cancel()
				if err := op.run(ctx); err != nil {
					t.Fatal(err)
				}
			})
		}
	})
}
