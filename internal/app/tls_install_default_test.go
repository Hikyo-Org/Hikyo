package app

import (
	"crypto/tls"
	"net/http"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/config"
)

// queryRow runs one statement through the served node's own write handle.
func queryRow(t *testing.T, srv *Server, dest any, query string, args ...any) {
	t.Helper()
	if err := srv.db.SQLiteWrite().QueryRowContext(t.Context(), query, args...).Scan(dest); err != nil {
		t.Fatal(err)
	}
}

func downgradeAudits(t *testing.T, srv *Server) (count int) {
	t.Helper()
	queryRow(t, srv, &count, "SELECT count(*) FROM audit_instance_events WHERE type = ?", string(audit.EventTransportTLSDowngraded))
	return count
}

func (f strictBootFixture) servesClassical(t *testing.T, srv *Server) bool {
	t.Helper()
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: f.roots, MaxVersion: tls.VersionTLS12}, DisableKeepAlives: true}}
	resp, err := client.Get("https://" + srv.Addr + "/api/v1/meta")
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

// No profile is selected anywhere: the stored install default decides, a new
// install is strict, and an install recorded as existing keeps compat, is warned
// and past the deadline reads degraded while still being served.
func TestInstallDefaultTLSProfile(t *testing.T) {
	unset := map[string]string{"HIKYO_TLS_PROFILE": ""}
	f := newStrictBootFixture(t)

	var updated string
	record := func(srv *Server, since string) {
		queryRow(t, srv, &updated, "UPDATE instance_identity SET tls_default_profile = 'compat', tls_policy_since = "+since+" RETURNING tls_default_profile")
	}

	srv, err := f.boot(t, "", true, unset)
	if err != nil {
		t.Fatal(err)
	}
	stop := serveUntilStopped(t, srv)
	f.requireHybridOnly(t, srv)
	if n := downgradeAudits(t, srv); n != 0 {
		t.Fatalf("strict install recorded %d downgrades", n)
	}
	stop()
	if strings.Contains(f.logs.String(), "level=WARN msg=\"Native listener TLS profile") {
		t.Fatalf("strict install warned: %s", f.logs.String())
	}

	// An explicit compat on a new install is served and audited.
	srv, err = f.boot(t, "", true, map[string]string{"HIKYO_TLS_PROFILE": "compat"})
	if err != nil {
		t.Fatal(err)
	}
	stop = serveUntilStopped(t, srv)
	if !f.servesClassical(t, srv) {
		t.Fatal("explicit compat refused a TLS 1.2 peer")
	}
	if n := downgradeAudits(t, srv); n != 1 {
		t.Fatalf("explicit compat recorded %d downgrades, want 1", n)
	}
	// From here the database is recorded as predating the policy, inside its deadline.
	record(srv, "strftime('%Y-%m-%dT%H:%M:%SZ','now')")
	stop()

	// Existing and inside the deadline: warned, not degraded.
	f.logs = &syncBuffer{}
	srv, err = f.boot(t, "", true, unset)
	if err != nil {
		t.Fatal(err)
	}
	stop = serveUntilStopped(t, srv)
	record(srv, "'2020-01-01T00:00:00Z'")
	stop()
	if logs := f.logs.String(); !strings.Contains(logs, "level=WARN msg=\"Native listener TLS profile is compat;") || strings.Contains(logs, "Degraded:") {
		t.Fatalf("missing startup warning inside the deadline: %s", logs)
	}

	// Past the deadline.
	f.logs = &syncBuffer{}
	srv, err = f.boot(t, "", true, unset)
	if err != nil {
		t.Fatalf("a degraded install must never be refused: %v", err)
	}
	defer serveUntilStopped(t, srv)()
	if srv.owner.current.graph.cfg.TLSProfile != config.TLSProfileCompat || !f.servesClassical(t, srv) {
		t.Fatal("an existing install must keep compat")
	}
	if logs := f.logs.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "Degraded:") || !strings.Contains(logs, "degraded=true") {
		t.Fatalf("missing degraded startup warning: %s", logs)
	}
	if n := downgradeAudits(t, srv); n != 1 {
		t.Fatalf("existing compat install is not a downgrade, audits = %d", n)
	}
}

// A plaintext new install (TLS terminated elsewhere) is not forced to hold a certificate.
func TestInstallDefaultLeavesPlaintextListenerServing(t *testing.T) {
	f := newStrictBootFixture(t)
	srv, err := f.boot(t, "", false, map[string]string{"HIKYO_TLS_PROFILE": ""})
	if err != nil {
		t.Fatal(err)
	}
	defer serveUntilStopped(t, srv)()
	resp, err := http.Get("http://" + srv.Addr + "/api/v1/meta")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}
