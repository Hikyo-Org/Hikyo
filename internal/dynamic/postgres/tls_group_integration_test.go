package postgres

import (
	"context"
	"crypto/tls"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// The server decides whether Hikyo's database connections are post-quantum
// (#1181). The dynamic provider offers the hybrid group, but PostgreSQL 18 does
// not enable it by default, so the default connection is classical. The group is
// the one the finished handshake negotiated, not a configured value.
// internal/isolation measures the primary store the same way.
func TestProviderTLSGroupIsDecidedByTheServer(t *testing.T) {
	provider, _ := targetProvider(t)
	// One session makes every change, unless its reset fails. It outlives a reload,
	// so the reset works even when the server refuses new connections from this client.
	setup, cancelSetup := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancelSetup()
	admin, err := provider.connect(setup)
	if err != nil {
		t.Fatal(err)
	}
	setGroups := func(statement string) error {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_, err := admin.Exec(ctx, statement)
		if err == nil {
			_, err = admin.Exec(ctx, "SELECT pg_reload_conf()")
		}
		return err
	}
	t.Cleanup(func() { _ = admin.Close(context.Background()) })
	// ssl_groups is server-wide. The store half in internal/isolation takes the
	// same lock, so runs with the same DSN wait for each other.
	if _, err := admin.Exec(setup, "SELECT pg_advisory_lock(1181)"); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		err := setGroups("ALTER SYSTEM RESET ssl_groups")
		if err == nil {
			return
		}
		t.Logf("reset through the first session: %v", err)
		// The session may be lost, and its lock with it: try once with a new one.
		_ = admin.Close(context.Background())
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
		defer cancel()
		fresh, err := provider.connect(ctx)
		if err != nil {
			t.Error(err)
			return
		}
		admin = fresh
		if _, err := admin.Exec(ctx, "SELECT pg_advisory_lock(1181)"); err != nil {
			t.Error(err)
			return
		}
		if err := setGroups("ALTER SYSTEM RESET ssl_groups"); err != nil {
			t.Error(err)
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()

	for _, tc := range []struct {
		name, statement, serverGroups, negotiated string
		classicalRefused                          bool
	}{
		{"server default", "ALTER SYSTEM RESET ssl_groups", "X25519:prime256v1", "x25519", false},
		{"hybrid preferred", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768:X25519:prime256v1'", "X25519MLKEM768:X25519:prime256v1", "x25519mlkem768", false},
		{"hybrid only", "ALTER SYSTEM SET ssl_groups = 'X25519MLKEM768'", "X25519MLKEM768", "x25519mlkem768", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := setGroups(tc.statement); err != nil {
				t.Fatal(err)
			}
			// The reload is asynchronous; a new session shows when it is in effect.
			var state tls.ConnectionState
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
					state = session.ConnectionState()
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

			version, group := tlspolicy.VersionName(state.Version), tlspolicy.GroupName(state.CurveID)
			t.Logf("server ssl_groups=%s negotiated version=%s group=%s", tc.serverGroups, version, group)
			if version != "tls1.3" || group != tc.negotiated {
				t.Errorf("negotiated %s %s, want tls1.3 %s", version, group, tc.negotiated)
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
