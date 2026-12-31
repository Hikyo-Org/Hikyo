package postgres

import (
	"context"
	"crypto/tls"
	"errors"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// connTracer records the TLS state of the connection each query runs on.
type connTracer struct{ states []tls.ConnectionState }

func (c *connTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	if session, ok := conn.PgConn().Conn().(*tls.Conn); ok {
		c.states = append(c.states, session.ConnectionState())
	}
	return ctx
}

func (*connTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The server decides whether Hikyo's database connections are post-quantum
// (#1181). The primary store's pool and the dynamic provider offer the hybrid
// group, but PostgreSQL 18 does not enable it by default, so the default
// connection is classical. The group is the one the finished handshake
// negotiated, not a configured value. Migration and upgrade sessions open their
// own connections and are not measured.
func TestDatabaseTLSGroupIsDecidedByTheServer(t *testing.T) {
	provider, _ := targetProvider(t)
	dsn, err := url.Parse(os.Getenv("HIKYO_TEST_DYNAMIC_PG_DSN"))
	if err != nil {
		t.Fatal(err)
	}
	dsn.User = url.UserPassword(dsn.User.Username(), os.Getenv("HIKYO_TEST_DYNAMIC_PG_PASSWORD"))
	query := dsn.Query()
	query.Set("sslmode", "verify-full")
	query.Set("sslrootcert", os.Getenv("HIKYO_TEST_DYNAMIC_PG_CA"))
	dsn.RawQuery = query.Encode()
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	admission, gated := testfixture.PrepareTemplate(t, upgrade.Config{Engine: releaseidentity.Engine(store.EnginePostgres), DSN: dsn.String()}, store.MigrationsFS, "migrations/postgres", root)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	// Each change uses a fresh connection, so the reset cannot inherit a broken one.
	setGroups := func(ctx context.Context, statement string) error {
		admin, err := provider.connect(ctx)
		if err != nil {
			return err
		}
		_, err = admin.Exec(ctx, statement)
		if err == nil {
			_, err = admin.Exec(ctx, "SELECT pg_reload_conf()")
		}
		return errors.Join(err, admin.Close(ctx))
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := setGroups(ctx, "ALTER SYSTEM RESET ssl_groups"); err != nil {
			t.Error(err)
		}
	})

	for _, tc := range []struct {
		name, statement, serverGroups, negotiated string
		classicalRefused                          bool
	}{
		{"server default", "ALTER SYSTEM RESET ssl_groups", "X25519:prime256v1", "x25519", false},
		{"hybrid preferred", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768:X25519'", "X25519MLKEM768:X25519", "x25519mlkem768", false},
		{"hybrid only", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768'", "X25519MLKEM768", "x25519mlkem768", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := setGroups(ctx, tc.statement); err != nil {
				t.Fatal(err)
			}
			// The reload is asynchronous; a new session shows when it is in effect.
			var dynamicState tls.ConnectionState
			for {
				conn, err := provider.connect(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var groups string
				if err := conn.QueryRow(ctx, "SHOW ssl_groups").Scan(&groups); err != nil {
					t.Fatal(err)
				}
				if session, ok := conn.PgConn().Conn().(*tls.Conn); ok {
					dynamicState = session.ConnectionState()
				}
				if err := conn.Close(ctx); err != nil {
					t.Fatal(err)
				}
				if groups == tc.serverGroups {
					break
				}
				select {
				case <-ctx.Done():
					t.Fatalf("ssl_groups = %q, want %q", groups, tc.serverGroups)
				case <-time.After(50 * time.Millisecond):
				}
			}

			tracer := &connTracer{}
			db, err := store.Open(ctx, store.Config{Engine: store.EnginePostgres, DSN: gated.DSN, PostgresTracer: tracer}, admission)
			if err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Error(err)
			}
			if len(tracer.states) == 0 {
				t.Fatal("the primary store made no observed TLS connection")
			}
			for owner, states := range map[string][]tls.ConnectionState{"dynamic provider": {dynamicState}, "primary store": tracer.states} {
				for _, state := range states {
					version, group := tlspolicy.VersionName(state.Version), tlspolicy.GroupName(state.CurveID)
					if version != "tls1.3" || group != tc.negotiated {
						t.Errorf("%s negotiated %s %s, want tls1.3 %s", owner, version, group, tc.negotiated)
					}
				}
				t.Logf("%s: server ssl_groups=%s negotiated version=%s group=%s", owner, tc.serverGroups,
					tlspolicy.VersionName(states[0].Version), tlspolicy.GroupName(states[0].CurveID))
			}

			// The same client without its hybrid group.
			t.Setenv("GODEBUG", "tlsmlkem=0")
			classical, err := provider.connect(ctx)
			if err == nil {
				err = classical.Close(ctx)
			}
			if tc.classicalRefused {
				if err == nil || !strings.Contains(err.Error(), "handshake failure") {
					t.Errorf("a hybrid-only server answered a classical client with %v, want a handshake failure", err)
				}
			} else if err != nil {
				t.Errorf("a classical client was not accepted: %v", err)
			}
		})
	}
}
