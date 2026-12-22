package app

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"sync"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/upgradegate"
)

func probe(t *testing.T, address, path string) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://"+address+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("GET %s: %v", path, err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	return res.StatusCode, string(body)
}

// gatedBoot holds the migration gate closed until release is closed and exposes
// the operational address bound before it.
type gatedBoot struct {
	resources   bootResources
	entered     chan struct{}
	release     chan struct{}
	operational chan string
	publicBinds chan struct{}
	once        sync.Once
}

// unblock releases the gate at most once.
func (g *gatedBoot) unblock() { g.once.Do(func() { close(g.release) }) }

func newGatedBoot(gateErr error) *gatedBoot {
	g := &gatedBoot{resources: defaultBootResources(), entered: make(chan struct{}), release: make(chan struct{}),
		operational: make(chan string, 1), publicBinds: make(chan struct{}, 4)}
	listen, gate := g.resources.listen, g.resources.databaseGate
	first := true
	g.resources.listen = func(network, address string) (net.Listener, error) {
		ln, err := listen(network, address)
		if err == nil && first {
			first = false
			g.operational <- ln.Addr().String()
		} else if err == nil {
			g.publicBinds <- struct{}{}
		}
		return ln, err
	}
	g.resources.databaseGate = func(ctx context.Context, cfg *config.Config, root []byte, mode upgradegate.Mode) (upgradegate.Result, error) {
		close(g.entered)
		<-g.release
		if gateErr != nil {
			return upgradegate.Result{}, gateErr
		}
		return gate(ctx, cfg, root, mode)
	}
	return g
}

type bootResult struct {
	srv *Server
	err error
}

// await returns the operational address once boot is blocked in the migration
// gate, or fails with boot's own error if boot returns first.
func (g *gatedBoot) await(t *testing.T, booted <-chan bootResult) string {
	t.Helper()
	select {
	case <-g.entered:
	case r := <-booted:
		t.Fatalf("boot returned before the migration gate: %v", r.err)
	}
	return <-g.operational // bound before the gate, already buffered
}

func TestOperationalListenerAnswersWhileMigrationIsBlocked(t *testing.T) {
	g := newGatedBoot(nil)
	t.Cleanup(g.unblock) // never strand the blocked gate on a failed assertion
	booted := make(chan bootResult, 1)
	cfg := devConfig(t) // on the test goroutine: devConfig may skip or fail the test
	go func() {
		srv, err := boot(t.Context(), cfg, testLogger(), g.resources)
		booted <- bootResult{srv, err}
	}()
	address := g.await(t, booted)
	if code, body := probe(t, address, "/healthz"); code != http.StatusOK || body != "ok" {
		t.Fatalf("/healthz during migration = %d %q, want 200 ok", code, body)
	}
	if code, body := probe(t, address, "/readyz"); code != http.StatusServiceUnavailable || body != server.ReadyzMigrating+"\n" {
		t.Fatalf("/readyz during migration = %d %q, want 503 %q", code, body, server.ReadyzMigrating)
	}
	select {
	case <-g.publicBinds:
		t.Fatal("public listener bound before migrations finished")
	default:
	}

	g.unblock()
	result := <-booted
	if result.err != nil {
		t.Fatal(result.err)
	}
	if result.srv.OperationalAddr != address {
		t.Fatalf("operational address changed across boot: %s -> %s", address, result.srv.OperationalAddr)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	serving := make(chan struct{})
	go func() { done <- result.srv.ServeWithReady(ctx, func() { close(serving) }) }()
	select {
	case <-serving: // both endpoints are serving
	case err := <-done:
		t.Fatalf("serve returned before ready: %v", err)
	}
	if code, _ := probe(t, address, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz after boot = %d", code)
	}
	if code, body := probe(t, address, "/readyz"); code != http.StatusOK {
		t.Fatalf("/readyz after migration = %d %q, want 200", code, body)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestMigrationFailureReleasesEarlyOperationalListener(t *testing.T) {
	injected := errors.New("injected migration failure")
	g := newGatedBoot(injected)
	t.Cleanup(g.unblock)
	booted := make(chan bootResult, 1)
	cfg := devConfig(t) // on the test goroutine: devConfig may skip or fail the test
	go func() {
		srv, err := boot(t.Context(), cfg, testLogger(), g.resources)
		booted <- bootResult{srv, err}
	}()
	address := g.await(t, booted)
	if code, _ := probe(t, address, "/healthz"); code != http.StatusOK {
		t.Fatalf("/healthz during migration = %d", code)
	}
	g.unblock()
	if r := <-booted; !errors.Is(r.err, injected) {
		t.Fatalf("boot error = %v, want injected migration failure", r.err)
	}
	if conn, err := (&net.Dialer{}).DialContext(t.Context(), "tcp", address); err == nil {
		_ = conn.Close()
		t.Fatalf("operational listener %s still accepting after failed boot", address)
	}
}
