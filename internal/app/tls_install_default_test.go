package app

import (
	"crypto/tls"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/audit"
	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/runtimeconfig"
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
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://"+srv.Addr+"/api/v1/meta", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return true
}

// No profile is selected anywhere: the stored install default decides, a new
// install is strict, and an install recorded as existing keeps compat, is warned
// and is still served. The fixed cut-off itself is covered with an explicit
// clock in service.TestDiagnosticsReportListenerTLSProfile.
func TestInstallDefaultTLSProfile(t *testing.T) {
	t.Parallel()
	unset := map[string]string{"HIKYO_TLS_PROFILE": ""}
	f := newStrictBootFixture(t)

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
	// From here the database is recorded as predating the policy.
	var updated string
	queryRow(t, srv, &updated, "UPDATE instance_identity SET tls_default_profile = 'compat' RETURNING tls_default_profile")
	stop()

	f.logs = &syncBuffer{}
	degraded := !time.Now().Before(domain.PQCompatDegradedFrom)
	srv, err = f.boot(t, "", true, unset)
	if err != nil {
		t.Fatalf("an existing install must never be refused: %v", err)
	}
	defer serveUntilStopped(t, srv)()
	if srv.owner.current.graph.cfg.TLSProfile != config.TLSProfileCompat || !f.servesClassical(t, srv) {
		t.Fatal("an existing install must keep compat")
	}
	if logs := f.logs.String(); !strings.Contains(logs, "level=WARN") || !strings.Contains(logs, "profile is ") || !strings.Contains(logs, fmt.Sprintf("degraded=%t", degraded)) {
		t.Fatalf("missing compat startup warning: %s", logs)
	}
	if n := downgradeAudits(t, srv); n != 1 {
		t.Fatalf("existing compat install is not a downgrade, audits = %d", n)
	}
}

// A new install adopted while plaintext must not persist compat: neither the
// seed nor a later release migration may choose it, so a node that brings a
// certificate afterwards serves strict.
func TestPlaintextNewInstallStaysUnselectedUntilACertificateArrives(t *testing.T) {
	t.Parallel()
	unset := map[string]string{"HIKYO_TLS_PROFILE": ""}
	f := newStrictBootFixture(t)
	bundle := f.adopt(t, false, unset, func(srv *Server) {
		var version int64
		queryRow(t, srv, &version, "SELECT migration_version FROM self_config_binding WHERE id = 1")
		if version != runtimeconfig.MigrationVersion {
			t.Fatalf("adoption recorded configuration migration %d, want %d", version, runtimeconfig.MigrationVersion)
		}
	})
	if profile, selected := bundle.OwnerValues()[config.TLSProfileKey]; selected {
		t.Fatalf("plaintext adoption persisted profile %q", profile)
	}
	srv, err := f.boot(t, "node-with-certificate", true, unset)
	if err != nil {
		t.Fatal(err)
	}
	defer serveUntilStopped(t, srv)()
	f.requireHybridOnly(t, srv)
}

// A plaintext new install (TLS terminated elsewhere) is not forced to hold a certificate.
func TestInstallDefaultLeavesPlaintextListenerServing(t *testing.T) {
	f := newStrictBootFixture(t)
	srv, err := f.boot(t, "", false, map[string]string{"HIKYO_TLS_PROFILE": ""})
	if err != nil {
		t.Fatal(err)
	}
	defer serveUntilStopped(t, srv)()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+srv.Addr+"/api/v1/meta", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
}
