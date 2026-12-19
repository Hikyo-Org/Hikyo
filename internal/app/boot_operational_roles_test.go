package app

import (
	"bytes"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func getStatus(t *testing.T, address, path string) int {
	t.Helper()
	code, _ := probe(t, address, path)
	return code
}

// moved boots a server, then performs the boot-time endpoint installation for
// a managed address pair, exactly as boot does after adopting managed values.
func moved(t *testing.T, public, operational func(srv *Server) string) *Server {
	t.Helper()
	srv, err := boot(t.Context(), devConfig(t), testLogger(), defaultBootResources())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = public(srv), operational(srv)
	prepared, err := srv.owner.prepareEndpoints(&next, nil)
	if err != nil {
		t.Fatal(err)
	}
	prepared.activate(srv.owner)
	return srv
}

// An unusable bootstrap address must skip the early listener, not refuse boot:
// the managed address has the authority.
func TestUnusableBootstrapOperationalAddressSkipsEarlyListener(t *testing.T) {
	cfg := devConfig(t)
	cfg.ManagedNodeInputs = map[string]string{"HIKYO_OPERATIONAL_LISTEN": "not-an-address"}
	binds := 0
	owner := &ownerRuntime{resources: defaultBootResources(), endpointErrors: make(chan error, 4)}
	owner.resources.listen = func(string, string) (net.Listener, error) {
		binds++
		return nil, errors.New("must not bind")
	}
	var logged bytes.Buffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	owner.startEarlyOperational(cfg, log)
	if !strings.Contains(logged.String(), "early operational listener skipped: bootstrap address unusable") {
		t.Fatalf("skip was not logged with the documented message: %s", logged.String())
	}
	if binds != 0 || owner.operationalEndpoint != nil {
		t.Fatalf("early listener started for an unusable address: binds=%d endpoint=%v", binds, owner.operationalEndpoint)
	}
	// A bind failure skips it too; prepareEndpoints reports the effective address.
	cfg.ManagedNodeInputs = nil
	logged.Reset()
	owner.startEarlyOperational(cfg, log)
	if !strings.Contains(logged.String(), "early operational listener skipped: bind failed") {
		t.Fatalf("bind failure was not logged with the documented message: %s", logged.String())
	}
	if binds != 1 || owner.operationalEndpoint != nil {
		t.Fatalf("failed bind left an endpoint: binds=%d endpoint=%v", binds, owner.operationalEndpoint)
	}
}

// A moved operational address is served during boot, not only after serve();
// the retired early address stops answering and readiness waits for serve().
func TestReplacementOperationalEndpointServesDuringBoot(t *testing.T) {
	replacement := availableNodeAddress(t)
	var early string
	srv := moved(t,
		func(srv *Server) string { early = srv.OperationalAddr; return srv.Addr },
		func(*Server) string { return replacement })
	if srv.OperationalAddr != replacement {
		t.Fatalf("operational address = %s, want %s", srv.OperationalAddr, replacement)
	}
	if code := getStatus(t, replacement, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz on the replacement endpoint before serve = %d", code)
	}
	if code, body := probe(t, replacement, "/readyz"); code != http.StatusServiceUnavailable || body != "migrating\n" {
		t.Fatalf("/readyz before serve = %d %q, want 503 migrating", code, body)
	}
	if conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", early); err == nil {
		_ = conn.Close()
		t.Fatalf("retired early address %s still accepts", early)
	}
}

// When the managed public address equals the bootstrap operational address the
// live probe socket is reused for the public role. It must not serve public
// requests before serve(), and Close must return without serve() ever running.
func TestReusedProbeSocketStaysUnservedAsPublicAndCloseReturns(t *testing.T) {
	operational := availableNodeAddress(t)
	srv := moved(t,
		func(srv *Server) string { return srv.OperationalAddr },
		func(*Server) string { return operational })
	if code := getStatus(t, srv.Addr, "/api/v1/meta"); code != http.StatusServiceUnavailable {
		t.Fatalf("reused public socket before serve() = %d, want 503", code)
	}
	if code := getStatus(t, operational, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz on the new operational endpoint = %d", code)
	}
	if err := srv.Close(); err != nil {
		t.Fatal(err)
	}
}

// Boot deadline: /healthz stays 200 while a migration is within it and turns
// 503 past it, on an injected clock; /readyz stays "migrating" throughout.
func TestBootDeadlineTurnsHealthzUnhealthyOnlyPastTheDeadline(t *testing.T) {
	g := newGatedBoot(nil)
	t.Cleanup(g.unblock)
	var offset atomic.Int64
	start := time.Unix(1_000_000, 0)
	g.resources.now = func() time.Time { return start.Add(time.Duration(offset.Load())) }
	cfg := devConfig(t)
	cfg.BootDeadline = 10 * time.Minute
	booted := make(chan bootResult, 1)
	go func() {
		srv, err := boot(t.Context(), cfg, testLogger(), g.resources)
		booted <- bootResult{srv, err}
	}()
	address := g.await(t, booted)

	offset.Store(int64(10 * time.Minute)) // exactly at the deadline: still healthy
	if code := getStatus(t, address, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz at the deadline = %d, want 200", code)
	}
	offset.Store(int64(10*time.Minute + time.Second))
	if code, body := probe(t, address, "/healthz"); code != http.StatusServiceUnavailable {
		t.Fatalf("/healthz past the deadline = %d %q, want 503", code, body)
	}
	if code, body := probe(t, address, "/readyz"); code != http.StatusServiceUnavailable || body != "migrating\n" {
		t.Fatalf("/readyz past the deadline = %d %q", code, body)
	}

	g.unblock()
	result := <-booted
	if result.err != nil {
		t.Fatal(result.err)
	}
	startOwnerServer(t, result.srv)
	if code := getStatus(t, address, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz once serving = %d, want 200 regardless of the boot clock", code)
	}
}

// Addresses spelled differently but naming the same socket (a leading zero in
// the port) must reuse the live endpoint instead of binding a second time.
func TestEquivalentAddressSpellingReusesTheLiveEndpoint(t *testing.T) {
	srv, err := boot(t.Context(), devConfig(t), testLogger(), defaultBootResources())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	_, port, err := net.SplitHostPort(srv.OperationalAddr)
	if err != nil {
		t.Fatal(err)
	}
	next := *srv.owner.current.graph.cfg
	next.Listen = srv.Addr
	next.OperationalListen = "127.0.0.1:0" + port
	before := srv.owner.operationalEndpoint
	prepared, err := srv.owner.prepareEndpoints(&next, nil)
	if err != nil {
		t.Fatalf("equivalent spelling tried a second bind: %v", err)
	}
	if prepared.operational != before {
		_ = prepared.close(srv.owner)
		t.Fatal("equivalent spelling did not reuse the live operational endpoint")
	}
}
