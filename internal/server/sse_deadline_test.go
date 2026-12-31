package server

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/service"
)

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	deadlines     []time.Time
	deadlineError error
}

func (w *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return w.deadlineError
}

func TestEventStreamBoundsEveryFrameThroughMiddleware(t *testing.T) {
	events := make(chan service.AdvisoryEvent, 2)
	events <- service.AdvisoryEvent{Type: "revision"}
	events <- service.AdvisoryEvent{Type: "revision"}
	close(events)
	w := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	start := time.Now()
	stream := eventStream{ctx: t.Context(), events: events, retry: advisoryRetryBase}
	if err := stream.VisitWatchProjectEventsResponse(newResponseWriter(newResponseWriter(w))); err != nil {
		t.Fatal(err)
	}
	if len(w.deadlines) != 6 || !w.Flushed {
		t.Fatalf("frame deadlines = %d, flushed = %t", len(w.deadlines), w.Flushed)
	}
	for index, deadline := range w.deadlines {
		if index%2 == 1 {
			if !deadline.IsZero() {
				t.Fatal("completed frame kept an idle deadline")
			}
			continue
		}
		if deadline.Before(start.Add(30*time.Second)) || deadline.After(time.Now().Add(30*time.Second)) {
			t.Fatalf("deadline does not bound the frame to 30s: %s", deadline)
		}
	}
}

func TestEventStreamRefusesUnboundedWrites(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	stream := eventStream{ctx: ctx, events: make(chan service.AdvisoryEvent)}
	for _, w := range []http.ResponseWriter{
		httptest.NewRecorder(),
		&deadlineRecorder{ResponseRecorder: httptest.NewRecorder(), deadlineError: errors.New("deadline unavailable")},
	} {
		if err := stream.VisitWatchProjectEventsResponse(w); err == nil {
			t.Fatal("stream accepted a writer without an enforceable deadline")
		}
	}
}

// connListener accepts the connections sent to it until it is closed.
type connListener chan net.Conn

func (l connListener) Accept() (net.Conn, error) {
	conn, ok := <-l
	if !ok {
		return nil, net.ErrClosed
	}
	return conn, nil
}
func (l connListener) Close() error   { close(l); return nil }
func (l connListener) Addr() net.Addr { return &net.TCPAddr{} }

// The virtual clock runs the real 30s bound without waiting for it. A pipe has
// no buffer, so the first frame stalls as soon as the peer stops reading.
func TestStalledEventStreamDisconnectsAtWriteDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		done := make(chan time.Duration, 1)
		events := make(chan service.AdvisoryEvent, 1)
		// Larger than net/http's and the reader's buffers together.
		events <- service.AdvisoryEvent{Type: "revision", KeyID: "key", KeyName: strings.Repeat("a", 64<<10)}
		close(events)
		srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			start := time.Now()
			stream := eventStream{ctx: r.Context(), events: events, retry: advisoryRetryBase}
			_ = stream.VisitWatchProjectEventsResponse(newResponseWriter(w))
			done <- time.Since(start)
		})}
		defer func() { _ = srv.Close() }()
		conn, serverConn := net.Pipe()
		defer func() { _ = conn.Close() }()
		listener := make(connListener, 1)
		listener <- serverConn
		go func() { _ = srv.Serve(listener) }()
		if _, err := fmt.Fprint(conn, "GET / HTTP/1.1\r\nHost: localhost\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		reader := bufio.NewReader(conn)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatal(err)
			}
			if line == "\r\n" {
				break
			}
		}
		// The peer deliberately reads no further.
		if elapsed := <-done; elapsed != SSEWriteTimeout {
			t.Fatalf("stalled peer release = %s, want the %s deadline", elapsed, SSEWriteTimeout)
		}
	})
}

// slowFlush takes a moment per flush. The write deadline and the heartbeat are
// both 30s; without it they would fall on the same instant of the virtual clock,
// and a deadline left on the idle stream could go unnoticed.
type slowFlush struct{ http.ResponseWriter }

func (w slowFlush) FlushError() error {
	time.Sleep(time.Millisecond)
	return http.NewResponseController(w.ResponseWriter).Flush()
}
func (w slowFlush) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func TestHTTP2EventStreamSurvivesIdleHeartbeat(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		srv := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			stream := eventStream{ctx: r.Context(), events: make(chan service.AdvisoryEvent), retry: advisoryRetryBase}
			_ = stream.VisitWatchProjectEventsResponse(slowFlush{newResponseWriter(w)})
		}))
		srv.EnableHTTP2 = true
		srv.Config.WriteTimeout = ResponseWriteTimeout
		// A stream without the heartbeat fails here instead of running on forever.
		ctx, cancel := context.WithTimeout(t.Context(), SSEHeartbeat+time.Second)
		defer cancel()
		// The test client sends every request to srv, whatever its host.
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.ProtoMajor != 2 {
			t.Fatalf("fixture did not negotiate HTTP/2: %s", resp.Proto)
		}
		reader := bufio.NewReader(resp.Body)
		for {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("healthy HTTP/2 stream ended before heartbeat: %v", err)
			}
			if line == ": heartbeat\n" {
				break
			}
		}
		if waited := time.Since(start); waited < SSEHeartbeat || waited > SSEHeartbeat+time.Second {
			t.Fatalf("heartbeat after %s, want about %s", waited, SSEHeartbeat)
		}
	})
}
