package postgres

import (
	"context"
	"crypto/tls"
	"errors"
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
