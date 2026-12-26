package app

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/store/rowsec"
	"github.com/Hikyo-Org/hikyo/internal/testutil/socketdir"
	gatefixture "github.com/Hikyo-Org/hikyo/internal/upgradegate/testfixture"
)

// Fixtures connect as the table owner, which row-level security does not bind. A
// statement that forgets its org would pass here and fail on a server with
// HIKYO_DB_RUNTIME, so this package's tests treat it as an error.
func init() { rowsec.Strict.Store(true) }

func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// syncBuffer guards a bytes.Buffer so a background server goroutine can log
// through it while the test goroutine inspects what has been logged. A plain
// bytes.Buffer is not safe for concurrent Write and String.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// devConfig is a development config on a fresh SQLite store; the merge queue's
// race pass leaves its tests to the plain pass (gatefixture.SkipSQLiteUnderRace).
func devConfig(t *testing.T) *config.Config {
	t.Helper()
	gatefixture.SkipSQLiteUnderRace(t)
	return baseDevConfig(t)
}

// engineDevConfig picks the PostgreSQL node config or devConfig, so only the
// SQLite leg leaves the race pass.
func engineDevConfig(t *testing.T, postgres bool) *config.Config {
	t.Helper()
	if postgres {
		return nodePostgresConfig(t)
	}
	return devConfig(t)
}

// baseDevConfig builds devConfig without the SkipSQLiteUnderRace call, for helpers that
// replace its SQLite store with another engine before booting.
func baseDevConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, _, err := config.Load("server", []string{"--dev", "--listen", "127.0.0.1:0"},
		func(k string) string {
			switch k {
			case "HIKYO_DB":
				return "sqlite:" + filepath.Join(t.TempDir(), "hikyo.db")
			case "HIKYO_OPERATIONAL_LISTEN":
				return "localhost:0"
			}
			return ""
		}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func TestDevBootSeparatesPublicAndOperationalRoutes(t *testing.T) {
	cfg := devConfig(t)
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ServeWithReady(ctx, nil) }()
	t.Cleanup(func() { cancel(); <-done })

	for path, want := range map[string]int{"/healthz": 200, "/readyz": 200, "/metrics": 200, "/api/v1/meta": 404} {
		resp, err := http.Get("http://" + srv.OperationalAddr + path)
		if err != nil {
			t.Fatalf("GET %s: %v", path, err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("GET %s = %d, want %d", path, resp.StatusCode, want)
		}
	}
	resp, err := http.Get("http://" + srv.Addr + "/healthz")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("public /healthz = %d, want 404", resp.StatusCode)
	}
}

func TestProxyHTTPSOriginEmitsHSTSOnLoopbackBackend(t *testing.T) {
	cfg := devConfig(t)
	cfg.ExternalOrigin = "https://hikyo.example.com"
	cfg.ExternalOriginExplicit = true
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ServeWithReady(ctx, nil) }()
	t.Cleanup(func() { cancel(); <-done })

	resp, err := http.Get("http://" + srv.Addr + "/api/v1/meta")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got := resp.Header.Get("Strict-Transport-Security"); got != "max-age=31536000" {
		t.Fatalf("proxy HTTPS origin HSTS = %q, want max-age=31536000", got)
	}
}

func TestServeCancellationStopsBothListeners(t *testing.T) {
	srv, err := Boot(t.Context(), devConfig(t), testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ServeWithReady(ctx, nil) }()
	for _, address := range []string{srv.Addr, srv.OperationalAddr} {
		conn, err := net.DialTimeout("tcp", address, time.Second)
		if err != nil {
			t.Fatalf("listener %s did not start: %v", address, err)
		}
		conn.Close()
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Serve cancellation: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Serve did not stop both listeners within 2 seconds")
	}
	for _, address := range []string{srv.Addr, srv.OperationalAddr} {
		if conn, err := net.DialTimeout("tcp", address, 100*time.Millisecond); err == nil {
			conn.Close()
			t.Errorf("listener %s still accepts after shutdown", address)
		}
	}
}

func TestLocalCLISocketServesPublicAPIAndIsRemovedOnShutdown(t *testing.T) {
	directory := socketdir.New(t)
	cfg := devConfig(t)
	cfg.CLISocket = filepath.Join(directory, "cli.sock")
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- srv.ServeWithReady(ctx, nil) }()

	transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return localsocket.DialContext(ctx, cfg.CLISocket)
	}}
	client := &http.Client{Transport: transport, Timeout: time.Second}
	response, err := client.Get("http://127.0.0.1/api/v1/meta")
	if err != nil {
		cancel()
		<-done
		t.Fatal(err)
	}
	response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("local CLI meta = %d, want 200", response.StatusCode)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	transport.CloseIdleConnections()
	if _, err := os.Lstat(cfg.CLISocket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket remains after shutdown: %v", err)
	}
}

func startDrainTestServer(t *testing.T, handler http.Handler) (*managedHTTPServer, string, <-chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	httpServer := newHTTPServer(handler)
	done := make(chan error, 1)
	go func() { done <- httpServer.Serve(listener) }()
	return httpServer, "http://" + listener.Addr().String(), done
}

func TestMCPGracefulShutdownLetsActiveCallComplete(t *testing.T) {
	started := make(chan struct{})
	release := make(chan struct{})
	httpServer, baseURL, serveDone := startDrainTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		close(started)
		<-release
		w.WriteHeader(http.StatusNoContent)
	}))

	responseDone := make(chan error, 1)
	go func() {
		response, err := http.Post(baseURL+"/mcp", "application/json", strings.NewReader(`{}`))
		if err == nil {
			response.Body.Close()
			if response.StatusCode != http.StatusNoContent {
				err = errors.New("active MCP call returned an unexpected status")
			}
		}
		responseDone <- err
	}()
	<-started
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- shutdownHTTPServers(time.Second, httpServer) }()
	close(release)
	if err := <-responseDone; err != nil {
		t.Fatal(err)
	}
	if err := <-shutdownDone; err != nil {
		t.Fatalf("graceful MCP drain: %v", err)
	}
	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve() = %v, want http.ErrServerClosed", err)
	}
}

func TestMCPGracefulShutdownCancelsCallWhenDrainExpires(t *testing.T) {
	started := make(chan struct{})
	cancelled := make(chan struct{})
	finishCleanup := make(chan struct{})
	cleaned := make(chan struct{})
	httpServer, baseURL, serveDone := startDrainTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(started)
		<-r.Context().Done()
		close(cancelled)
		<-finishCleanup
		close(cleaned)
	}))

	responseDone := make(chan error, 1)
	go func() {
		response, err := http.Post(baseURL+"/mcp", "application/json", strings.NewReader(`{}`))
		if err == nil {
			response.Body.Close()
		}
		responseDone <- err
	}()
	<-started
	shutdownDone := make(chan error, 1)
	go func() { shutdownDone <- shutdownHTTPServers(25*time.Millisecond, httpServer) }()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("active MCP request context was not cancelled after drain expiry")
	}
	select {
	case err := <-shutdownDone:
		t.Fatalf("shutdown returned before active request cleanup: %v", err)
	case <-time.After(25 * time.Millisecond):
	}
	close(finishCleanup)
	<-cleaned
	err := <-shutdownDone
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("drain expiry = %v, want context deadline exceeded", err)
	}
	if err := <-responseDone; err == nil {
		t.Fatal("client unexpectedly received a successful response after forced MCP cancellation")
	}
	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		t.Fatalf("Serve() = %v, want http.ErrServerClosed", err)
	}
}

func TestServeWithReadySignalsOnlyAfterHTTPServingStarts(t *testing.T) {
	var logged syncBuffer
	log := slog.New(slog.NewTextHandler(&logged, nil))
	srv, err := Boot(t.Context(), devConfig(t), log)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logged.String(), "server ready") {
		srv.Close()
		t.Fatal("boot logged readiness before serving started")
	}

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	ready := make(chan struct{}, 1)
	go func() {
		done <- srv.ServeWithReady(ctx, func() {
			// Keep the callback as the readiness event. Probing an API route
			// here couples callback delivery to unrelated handler latency.
			ready <- struct{}{}
		})
	}()

	select {
	case <-ready:
	case <-time.After(2 * time.Second):
		cancel()
		<-done
		t.Fatal("ready callback was not called")
	}
	response, err := http.Get("http://" + srv.Addr + "/api/v1/meta")
	if err != nil {
		cancel()
		<-done
		t.Fatalf("HTTP server was unavailable after ready callback: %v", err)
	}
	response.Body.Close()
	if !strings.Contains(logged.String(), "server ready") {
		cancel()
		<-done
		t.Fatal("serving did not emit the structured ready log")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("ServeWithReady cancellation: %v", err)
	}
}

// The slow-client limits are stdlib machinery; what can regress silently is
// them being unset, so assert the configuration itself.
func TestHTTPServerSlowClientLimitsConfigured(t *testing.T) {
	srv := newHTTPServer(nil)
	if srv.ReadHeaderTimeout <= 0 {
		t.Error("ReadHeaderTimeout must be bounded")
	}
	if srv.ReadTimeout <= 0 {
		t.Error("ReadTimeout must be bounded")
	}
	if srv.IdleTimeout <= 0 {
		t.Error("IdleTimeout must be bounded")
	}
	if srv.MaxHeaderBytes <= 0 {
		t.Error("MaxHeaderBytes must be bounded")
	}
	if srv.WriteTimeout != 60*time.Second {
		t.Errorf("WriteTimeout = %s, want 60s", srv.WriteTimeout)
	}
	if srv.ReadHeaderTimeout != 10*time.Second || srv.ReadTimeout != 30*time.Second || srv.IdleTimeout != 120*time.Second || srv.MaxHeaderBytes != 64<<10 {
		t.Fatalf("HTTP limits = header timeout %s, max headers %d", srv.ReadHeaderTimeout, srv.MaxHeaderBytes)
	}
}

func TestServiceBudgetCanOnlyBeDisabledByExplicitDevConfig(t *testing.T) {
	cfg := &config.Config{}
	if !serviceBudget(cfg).Enabled() {
		t.Fatal("service budget disabled by default")
	}
	cfg.DevServiceBudgetsDisabled = true
	if !serviceBudget(cfg).Enabled() {
		t.Fatal("production service budget disabled by a development-only setting")
	}
	cfg.Dev = true
	if serviceBudget(cfg).Enabled() {
		t.Fatal("explicit development service-budget override was ignored")
	}
}

func TestDevAdmissionOverrideCoversDiscoveryTraffic(t *testing.T) {
	const override = 500
	cfg := devConfig(t)
	cfg.DevAdmissionPerIPPerMinute = override
	_, limiter, err := AuthComponents(cfg)
	if err != nil {
		t.Fatal(err)
	}
	for request := range override {
		if !limiter.AllowDiscovery("127.0.0.1") {
			t.Fatalf("discovery request %d was refused despite the development override", request+1)
		}
	}
	if limiter.AllowDiscovery("127.0.0.1") {
		t.Fatal("discovery request beyond the development override was admitted")
	}
}

func TestPendingMigrationsWithAutoMigrateOffRefusesToServe(t *testing.T) {
	cfg := devConfig(t)
	cfg.AutoMigrate = false
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err == nil {
		srv.Close()
		t.Fatal("boot with pending migrations and auto-migrate disabled must refuse to serve")
	}
}

func TestSchemaAheadOfBinaryRefusesToServe(t *testing.T) {
	cfg := devConfig(t)
	if err := RunMigrate(t.Context(), cfg, testLogger()); err != nil {
		t.Fatal(err)
	}
	// Simulate a newer binary having applied an unknown migration.
	db, err := sql.Open("sqlite", "file:"+cfg.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO goose_db_version (version_id, is_applied, tstamp) VALUES (99999, 1, CURRENT_TIMESTAMP)`); err != nil {
		t.Fatal(err)
	}
	db.Close()

	srv, err := Boot(t.Context(), cfg, testLogger())
	if err == nil {
		srv.Close()
		t.Fatal("a database migrated by a newer binary must refuse to serve")
	}
	if !strings.Contains(err.Error(), "schema differs from signed target") {
		t.Fatalf("refusal must name the unknown-schema cause, got: %v", err)
	}
}

func TestExplicitMigrateThenBootWithoutAutoMigrate(t *testing.T) {
	t.Parallel()
	cfg := devConfig(t)
	if err := RunMigrate(t.Context(), cfg, testLogger()); err != nil {
		t.Fatal(err)
	}
	cfg.AutoMigrate = false
	srv, err := Boot(t.Context(), cfg, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	srv.Close()
}

// This existing raw-driver fixture file owns isolated pending adapter state.
func seedDevelopmentConfigureFence(t *testing.T, srv *Server) {
	t.Helper()
	statements := []string{
		`INSERT INTO orgs(id,name,active,metadata,created_at) VALUES('org_dev_switch','Switch',TRUE,'{}','2026-09-01T00:00:00Z')`,
		`INSERT INTO projects(id,org_id,name,created_at) VALUES('prj_dev_switch','org_dev_switch','Switch','2026-09-01T00:00:00Z')`,
		`INSERT INTO environments(id,org_id,project_id,name,note,created_at,display_order) VALUES('env_dev_switch','org_dev_switch','prj_dev_switch','Dev','','2026-09-01T00:00:00Z',0)`,
		`INSERT INTO adapter_configure_fences(target_id,org_id,project_id,environment_id,destination_kind,destination_owner,destination_name,destination_environment,generation,effect_id,lease_expires_at,state,created_at) VALUES('tgt_dev_switch','org_dev_switch','prj_dev_switch','env_dev_switch','environment','dev','repo','dev',1,'effect_dev_switch','2099-09-01T00:00:00Z','leased','2026-09-01T00:00:00Z')`,
	}
	for _, statement := range statements {
		var err error
		if srv.db.SQLiteWrite() != nil {
			_, err = srv.db.SQLiteWrite().ExecContext(t.Context(), statement)
		} else {
			_, err = srv.db.PG().Exec(t.Context(), statement)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
}
