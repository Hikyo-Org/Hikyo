package isolation

import (
	"context"
	"crypto/tls"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/Hikyo-Org/hikyo/internal/crypto"
	"github.com/Hikyo-Org/hikyo/internal/releaseidentity"
	"github.com/Hikyo-Org/hikyo/internal/store"
	"github.com/Hikyo-Org/hikyo/internal/store/upgrade"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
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

// runPrimaryStoreTLSGroup is the store half of #1181: the server decides whether
// the primary store's pool is post-quantum, and PostgreSQL 18 does not enable the
// hybrid group by default. The group is the one each finished handshake
// negotiated. Migration and upgrade sessions open their own connections and are
// not measured.
func runPrimaryStoreTLSGroup(t *testing.T, target realPGTarget) {
	admin, err := target.adminConn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	dsn := admin.Config().ConnString()
	if err := admin.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	root, err := crypto.GenerateRootKey()
	if err != nil {
		t.Fatal(err)
	}
	admission, gated := gatefixture.PrepareTemplate(t, upgrade.Config{Engine: releaseidentity.Engine(store.EnginePostgres), DSN: dsn}, store.MigrationsFS, "migrations/postgres", root)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		target.admin(ctx, t, "ALTER SYSTEM RESET ssl_groups")
		target.admin(ctx, t, "SELECT pg_reload_conf()")
	})
	for _, tc := range []struct{ name, statement, serverGroups, negotiated string }{
		{"server default", "ALTER SYSTEM RESET ssl_groups", "X25519:prime256v1", "x25519"},
		{"hybrid preferred", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768:X25519'", "X25519MLKEM768:X25519", "x25519mlkem768"},
		{"hybrid only", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768'", "X25519MLKEM768", "x25519mlkem768"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target.admin(ctx, t, tc.statement)
			target.admin(ctx, t, "SELECT pg_reload_conf()")
			// The reload is asynchronous; a new session shows when it is in effect.
			for {
				conn, err := target.adminConn(ctx)
				if err != nil {
					t.Fatal(err)
				}
				var groups string
				if err := conn.QueryRow(ctx, "SHOW ssl_groups").Scan(&groups); err != nil {
					t.Fatal(err)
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
			for _, state := range tracer.states {
				version, group := tlspolicy.VersionName(state.Version), tlspolicy.GroupName(state.CurveID)
				if version != "tls1.3" || group != tc.negotiated {
					t.Errorf("negotiated %s %s, want tls1.3 %s", version, group, tc.negotiated)
				}
			}
			t.Logf("server ssl_groups=%s negotiated version=%s group=%s", tc.serverGroups,
				tlspolicy.VersionName(tracer.states[0].Version), tlspolicy.GroupName(tracer.states[0].CurveID))
		})
	}
}
