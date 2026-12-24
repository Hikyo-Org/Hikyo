package isolation

import (
	"bufio"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/mcpserver"
	"github.com/Hikyo-Org/hikyo/internal/schema"
	"github.com/Hikyo-Org/hikyo/internal/server"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/store"
)

// pipeServer serves the public router over unbuffered in-memory connections, so
// a response the client has not read blocks the server's write on every
// platform, without depending on kernel socket buffers.
type pipeServer struct {
	conns  chan net.Conn
	closed chan struct{}
	once   sync.Once
}

func (p *pipeServer) Accept() (net.Conn, error) {
	select {
	case c := <-p.conns:
		return c, nil
	case <-p.closed:
		return nil, net.ErrClosed
	}
}

func (p *pipeServer) Close() error {
	p.once.Do(func() { close(p.closed) })
	return nil
}

func (p *pipeServer) Addr() net.Addr { return &net.TCPAddr{IP: net.IPv4(192, 0, 2, 1)} }

// deadlineConn remembers the write deadline in force on the server side.
type deadlineConn struct {
	net.Conn
	mu       sync.Mutex
	deadline time.Time
}

func (c *deadlineConn) SetWriteDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetWriteDeadline(t)
}

func (c *deadlineConn) SetDeadline(t time.Time) error {
	c.mu.Lock()
	c.deadline = t
	c.mu.Unlock()
	return c.Conn.SetDeadline(t)
}

func (c *deadlineConn) writeDeadline() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadline
}

func startPipeServer(t *testing.T, mcpHandler http.Handler) *pipeServer {
	t.Helper()
	p := &pipeServer{conns: make(chan net.Conn), closed: make(chan struct{})}
	metrics := server.NewMetrics(nil)
	srv := &http.Server{
		Handler: server.NewPublic(&server.API{Metrics: metrics}, nil, server.PublicOptions{
			ExternalOrigin: "https://hikyo.example.com", MCP: mcpHandler,
		}),
		WriteTimeout: server.ResponseWriteTimeout,
	}
	go func() { _ = srv.Serve(p) }()
	t.Cleanup(func() { _ = srv.Close() })
	return p
}

// send writes one tools/call and reads only the first byte of the reply, so the
// server has started writing and the rest stays unread until the test ends.
func (p *pipeServer) send(t *testing.T, token, tool, arguments string) (*bufio.Reader, *deadlineConn) {
	t.Helper()
	client, accepted := net.Pipe()
	serverSide := &deadlineConn{Conn: accepted}
	t.Cleanup(func() { _ = client.Close() })
	p.conns <- serverSide
	if err := client.SetDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"` + tool + `","arguments":` + arguments +
		`,"_meta":{"io.modelcontextprotocol/protocolVersion":"` + mcpserver.ProtocolVersion +
		`","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}}}`
	_, err := fmt.Fprintf(client, "POST %s HTTP/1.1\r\nHost: hikyo.example.com\r\nContent-Type: application/json\r\n"+
		"Accept: application/json, text/event-stream\r\nMcp-Protocol-Version: %s\r\nMcp-Method: tools/call\r\nMcp-Name: %s\r\n"+
		"Authorization: Bearer %s\r\nContent-Length: %d\r\n\r\n%s",
		mcpserver.Path, mcpserver.ProtocolVersion, tool, token, len(body), body)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(client)
	if _, err := reader.Peek(1); err != nil {
		t.Fatal(err)
	}
	return reader, serverSide
}

func (p *pipeServer) status(t *testing.T, token, tool, arguments string) int {
	t.Helper()
	reader, _ := p.send(t, token, tool, arguments)
	response, err := http.ReadResponse(reader, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = response.Body.Close() }()
	if _, err := io.Copy(io.Discard, response.Body); err != nil {
		t.Fatal(err)
	}
	return response.StatusCode
}

func unreadFixture(t *testing.T, db *store.DB, record func(context.Context)) (handler http.Handler, token string) {
	t.Helper()
	kr := probeKeyring(t, db)
	auth := authService(t, db)
	keys := &service.Keys{DB: db, Keyring: kr}
	project := scopeProject(orgA, prjA1)
	execRaw(t, db, `INSERT INTO grants (id, principal_id, capability, org_id, project_id, env_id, created_at) VALUES (`+
		`'g_cu_mid', 'usr_custodian', 'manage-identities', 'org_a', NULL, NULL, `+ts+`)`)
	// Enough definitions for one page to exceed the server's write buffer.
	for i := range 60 {
		mustCreateKey(t, keys, project, fmt.Sprintf("CFG_%02d", i), schema.Config)
	}
	sealer, err := kr.MCPCursorSealer()
	if err != nil {
		t.Fatal(err)
	}
	values := &service.Values{DB: db, Keyring: kr, Auth: auth}
	revisions := &service.Revisions{DB: db, Keyring: kr, Auth: auth}
	registry := mcpserver.NewRegistry()
	if err := mcpserver.RegisterProductionTools(registry, mcpserver.ProductionServices{
		Admission:   &service.MCPAdmission{DB: db},
		Definitions: keys, Environments: &service.Environments{DB: db, Keyring: kr}, Configuration: values,
		Pending: revisions, Revisions: revisions,
	}); err != nil {
		t.Fatal(err)
	}
	options := mcpserver.Options{Registry: registry, ExternalOrigin: "https://hikyo.example.com", Version: "unread", CursorSealer: sealer}
	if record != nil {
		options.RecordMachineUse = func(ctx context.Context, _ string, _ service.CallerActivity) { record(ctx) }
	}
	handler, err = mcpserver.New(options)
	if err != nil {
		t.Fatal(err)
	}
	return handler, mintMCPAutomation(t, db, auth, project, "mcp-reader", true).token
}

const unreadArguments = `{"org_id":"org_a","project_id":"prj_a1","page_size":100}`

// TestMCPUnreadResponseKeepsItsAdmission pins that a response still being
// written counts against its caller's own bounds and ends before they lapse.
func TestMCPUnreadResponseKeepsItsAdmission(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		handler, token := unreadFixture(t, db, nil)
		srv := startPipeServer(t, handler)
		for range store.MCPPrincipalLimit {
			reader, conn := srv.send(t, token, mcpserver.ToolListDefinitions, unreadArguments)
			status, err := reader.Peek(len("HTTP/1.1 200"))
			if err != nil || !strings.HasSuffix(string(status), "200") {
				t.Fatalf("status line = %q, %v", status, err)
			}
			// The newest lease is this call's. Reading the deadline first makes
			// the comparison stricter, and both are remaining times, so a
			// database clock offset does not matter.
			left := time.Until(conn.writeDeadline())
			if lease := newestLeaseLeft(t, db); lease-left < time.Second/2 || left <= 30*time.Second {
				t.Errorf("write deadline has %v left, its lease %v", left, lease)
			}
		}
		if got := srv.status(t, token, mcpserver.ToolListDefinitions, unreadArguments); got != http.StatusTooManyRequests {
			t.Fatalf("call beyond the principal limit with unread responses = %d, want 429", got)
		}
		if got := srv.status(t, "not-a-credential", mcpserver.ToolListDefinitions, unreadArguments); got != http.StatusUnauthorized {
			t.Fatalf("another caller = %d, want 401", got)
		}
	})
}

func newestLeaseLeft(t *testing.T, db *store.DB) time.Duration {
	t.Helper()
	query := `SELECT (julianday(max(expires_at)) - julianday('now')) * 86400.0 FROM mcp_inflight`
	var seconds float64
	var err error
	if db.Engine() == store.EnginePostgres {
		query = `SELECT extract(epoch FROM max(expires_at) - clock_timestamp())::float8 FROM mcp_inflight`
		err = db.PG().QueryRow(t.Context(), query).Scan(&seconds)
	} else {
		err = db.SQLiteRead().QueryRowContext(t.Context(), query).Scan(&seconds)
	}
	if err != nil {
		t.Fatal(err)
	}
	return time.Duration(seconds * float64(time.Second))
}

// TestMCPMachineUseIsRecordedUnderAdmission pins that the stamp written after
// the response still holds the call's lease and ends before it lapses.
func TestMCPMachineUseIsRecordedUnderAdmission(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		// The stamp waits while the test goroutine reads the leases, so a query
		// failure is reported there.
		recorded, checked := make(chan time.Duration, 1), make(chan struct{})
		handler, token := unreadFixture(t, db, func(ctx context.Context) {
			deadline, _ := ctx.Deadline()
			recorded <- time.Until(deadline)
			<-checked
		})
		srv := startPipeServer(t, handler)
		defer close(checked)
		// The end of the response is flushed only when the handler returns, so
		// drain it beside the check.
		reader, _ := srv.send(t, token, mcpserver.ToolListDefinitions, unreadArguments)
		go func() { _, _ = io.Copy(io.Discard, reader) }()
		select {
		case left := <-recorded:
			leases := queryInt(t, db, `SELECT count(*) FROM mcp_inflight`)
			if leases != 1 || left <= 0 || left > 5*time.Second {
				t.Errorf("stamp ran with %d leases and %v left, want 1 lease and at most 5s", leases, left)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("machine use was not recorded")
		}
	})
}

// TestMCPUnreadRefusalsHoldNoSlot pins that calls answered without a lease
// never wait for their reader while holding an instance slot.
func TestMCPUnreadRefusalsHoldNoSlot(t *testing.T) {
	forEnginesSequential(t, func(t *testing.T, db *store.DB) {
		handler, token := unreadFixture(t, db, nil)
		srv := startPipeServer(t, handler)
		long := `{"` + strings.Repeat("a", 64<<10) + `":1}`
		for range mcpserver.DefaultInstanceConcurrency {
			srv.send(t, "not-a-credential", mcpserver.ToolListDefinitions, long)
		}
		if got := srv.status(t, token, mcpserver.ToolListDefinitions, unreadArguments); got != http.StatusOK {
			t.Fatalf("authorized caller = %d, want 200", got)
		}
	})
}
