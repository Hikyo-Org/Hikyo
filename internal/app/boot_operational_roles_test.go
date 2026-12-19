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
	owner := &ownerRuntime{resources: defaultBootResources(), endpointErrors: make(chan endpointError, 4)}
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
	host, port, err := net.SplitHostPort(srv.OperationalAddr) // keep whichever family localhost bound
	if err != nil {
		t.Fatal(err)
	}
	next := *srv.owner.current.graph.cfg
	next.Listen = srv.Addr
	next.OperationalListen = net.JoinHostPort(host, "0"+port)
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

// A serve error from an endpoint that was later superseded must not stop the
// healthy current servers when serve() finally reads the queue.
func TestStaleEndpointServeErrorDoesNotStopHealthyServers(t *testing.T) {
	srv, err := boot(t.Context(), devConfig(t), testLogger(), defaultBootResources())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	early := srv.owner.operationalEndpoint
	_ = early.listener.Close() // terminal accept error in the early serve loop
	queued := <-srv.owner.endpointErrors
	srv.owner.endpointErrors <- queued // the error is queued; wait for it without sleeping
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = srv.Addr, availableNodeAddress(t)
	prepared, err := srv.owner.prepareEndpoints(&next, nil)
	if err != nil {
		t.Fatal(err)
	}
	prepared.activate(srv.owner)
	startOwnerServer(t, srv)
	if got := ownerHTTPStatus(t, srv, http.MethodGet, "/api/v1/meta"); got != http.StatusOK {
		t.Fatalf("current server after a stale endpoint error = %d", got)
	}
}

// A managed public address that overlaps, without being equivalent to, the
// wildcard probe socket keeps its own bind scope: the probe socket is retired
// before the narrower bind rather than reused (which would widen the public
// listener) or left to veto it.
func TestOverlappingProbeSocketIsRetiredBeforeTheNarrowerPublicBind(t *testing.T) {
	resources := defaultBootResources()
	listen := resources.listen
	var probe *runtimeEndpoint
	var probeLiveAtPublicBind = true
	var publicBindAddress string
	resources.listen = func(network, address string) (net.Listener, error) {
		if address == publicBindAddress && probe != nil {
			probeLiveAtPublicBind = !probe.retired.Load()
		}
		return listen(network, address)
	}
	cfg := devConfig(t)
	cfg.OperationalListen = "0.0.0.0:0"
	cfg.ManagedNodeInputs = map[string]string{"HIKYO_OPERATIONAL_LISTEN": "0.0.0.0:0"}
	srv, err := boot(t.Context(), cfg, testLogger(), resources)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	probe = srv.owner.operationalEndpoint
	_, port, err := net.SplitHostPort(probe.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	publicBindAddress = "127.0.0.1:" + port
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = publicBindAddress, availableNodeAddress(t)
	prepared, err := srv.owner.prepareEndpoints(&next, nil)
	if err != nil {
		t.Fatalf("overlapping managed public bind was vetoed: %v", err)
	}
	prepared.activate(srv.owner)
	if probeLiveAtPublicBind {
		t.Fatal("the wildcard probe socket was still live when the narrower public socket was bound")
	}
	if srv.Addr != publicBindAddress {
		t.Fatalf("public address = %s, want the managed %s", srv.Addr, publicBindAddress)
	}
}

// During boot, installer activation marks the owner as transitioning; the
// probe responses must not flip to unavailable until serve() has started.
func TestBootProbeResponsesSurviveInstallerTransitionBeforeServing(t *testing.T) {
	srv, err := boot(t.Context(), devConfig(t), testLogger(), defaultBootResources())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	srv.owner.mu.Lock()
	srv.owner.transitioning = true
	srv.owner.mu.Unlock()
	if code := getStatus(t, srv.OperationalAddr, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz during a boot-time transition = %d, want 200", code)
	}
	if code, body := probe(t, srv.OperationalAddr, "/readyz"); code != http.StatusServiceUnavailable || body != "migrating\n" {
		t.Fatalf("/readyz during a boot-time transition = %d %q, want 503 migrating", code, body)
	}
}

// Ports are compared as numbers: 08081 is 8081, and port 0 never overlaps.
func TestOverlapComparesPortsNumerically(t *testing.T) {
	for _, tc := range []struct {
		a, b string
		want bool
	}{
		{"0.0.0.0:8081", "127.0.0.1:08081", true},
		{"[::]:8081", "127.0.0.1:8081", true},
		{"0.0.0.0:8081", "127.0.0.1:8082", false},
		{"127.0.0.1:8081", "127.0.0.2:8081", false},
		{"0.0.0.0:0", "127.0.0.1:0", false},
	} {
		if got := overlapsListenAddress(tc.a, tc.b); got != tc.want {
			t.Errorf("overlapsListenAddress(%q, %q) = %v, want %v", tc.a, tc.b, got, tc.want)
		}
	}
}

// A prepared candidate that is disposed without activation must not leave the
// operational port dead after its prepare retired an overlapping probe socket.
func TestDisposedCandidateRestoresTheRetiredProbeSocket(t *testing.T) {
	cfg := devConfig(t)
	cfg.OperationalListen = "0.0.0.0:0"
	cfg.ManagedNodeInputs = map[string]string{"HIKYO_OPERATIONAL_LISTEN": "0.0.0.0:0"}
	srv, err := boot(t.Context(), cfg, testLogger(), defaultBootResources())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	_, port, err := net.SplitHostPort(srv.owner.operationalEndpoint.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = "127.0.0.1:"+port, availableNodeAddress(t)
	prepared, err := srv.owner.prepareEndpoints(&next, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.close(srv.owner); err != nil { // disposed, never activated
		t.Fatalf("restoring the probe socket failed: %v", err)
	}
	if code := getStatus(t, "127.0.0.1:"+port, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz after a disposed candidate = %d, want 200", code)
	}
	if code, body := probe(t, "127.0.0.1:"+port, "/readyz"); code != http.StatusServiceUnavailable || body != "migrating\n" {
		t.Fatalf("/readyz after a disposed candidate = %d %q", code, body)
	}
}

// bootWildcardProbe boots with a wildcard probe socket and returns the server,
// the probe's port and a switch that fails every later bind on the named addresses.
func bootWildcardProbe(t *testing.T) (*Server, string, map[string]bool) {
	t.Helper()
	resources := defaultBootResources()
	listen := resources.listen
	failing := map[string]bool{}
	resources.listen = func(network, address string) (net.Listener, error) {
		if failing[address] {
			return nil, errors.New("injected bind failure on " + address)
		}
		return listen(network, address)
	}
	cfg := devConfig(t)
	cfg.OperationalListen = "0.0.0.0:0"
	cfg.ManagedNodeInputs = map[string]string{"HIKYO_OPERATIONAL_LISTEN": "0.0.0.0:0"}
	srv, err := boot(t.Context(), cfg, testLogger(), resources)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Close() })
	_, port, err := net.SplitHostPort(srv.owner.operationalEndpoint.listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	return srv, port, failing
}

// The narrower public bind fails after prepare retired the overlapping probe:
// the probe address must answer again.
func TestPublicBindFailureRestoresTheRetiredProbeSocket(t *testing.T) {
	srv, port, failing := bootWildcardProbe(t)
	public := "127.0.0.1:" + port
	failing[public] = true
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = public, availableNodeAddress(t)
	if _, err := srv.owner.prepareEndpoints(&next, nil); err == nil || !strings.Contains(err.Error(), "injected bind failure") {
		t.Fatalf("prepare error = %v, want the injected public bind failure", err)
	}
	if code := getStatus(t, public, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz after a failed public bind = %d, want 200", code)
	}
}

// If the probe cannot be re-bound either, the error comes back with the bind failure.
func TestPublicBindFailureReportsAFailedProbeRestore(t *testing.T) {
	srv, port, failing := bootWildcardProbe(t)
	public := "127.0.0.1:" + port
	probeAddress := srv.owner.operationalEndpoint.listener.Addr().String()
	failing[public], failing[probeAddress] = true, true
	next := *srv.owner.current.graph.cfg
	next.Listen, next.OperationalListen = public, availableNodeAddress(t)
	_, err := srv.owner.prepareEndpoints(&next, nil)
	if err == nil || !strings.Contains(err.Error(), "injected bind failure") || !strings.Contains(err.Error(), "restore the operational probe socket") {
		t.Fatalf("prepare error = %v, want both the bind failure and the failed probe restore", err)
	}
}
