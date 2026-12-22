package app

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/server"
)

// A socket survives a change between HTTP and HTTPS. Transport is selected for
// each newly accepted connection; existing connections are closed at the graph
// boundary so an old plaintext keep-alive cannot bypass newly required TLS.
type runtimeListener struct {
	net.Listener
	mu          sync.Mutex
	tls         *tls.Config
	connections map[*runtimeConnection]struct{}
}

type runtimeConnection struct {
	net.Conn
	listener *runtimeListener
}

func (c *runtimeConnection) Close() error {
	err := c.Conn.Close()
	c.listener.mu.Lock()
	delete(c.listener.connections, c)
	c.listener.mu.Unlock()
	return err
}

func (l *runtimeListener) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.mu.Lock()
	tracked := &runtimeConnection{Conn: conn, listener: l}
	l.connections[tracked] = struct{}{}
	transport := l.tls
	l.mu.Unlock()
	if transport != nil {
		return tls.Server(tracked, transport), nil
	}
	return tracked, nil
}

func (l *runtimeListener) replaceTransport(transport *tls.Config) {
	l.mu.Lock()
	l.tls = transport
	previous := make([]*runtimeConnection, 0, len(l.connections))
	for conn := range l.connections {
		previous = append(previous, conn)
	}
	l.mu.Unlock()
	for _, conn := range previous {
		_ = conn.Close()
	}
}

type runtimeEndpoint struct {
	listener    *runtimeListener
	address     string
	operational atomic.Bool
	retired     atomic.Bool
	server      *managedHTTPServer
	started     bool // owner changeMu
	responseMu  sync.Mutex
	responses   map[net.Conn]chan struct{}
}

func (o *ownerRuntime) newEndpoint(address string, operational bool, certificate *managedCertificate) (*runtimeEndpoint, error) {
	raw, err := o.resources.listen("tcp", address)
	if err != nil {
		return nil, err
	}
	endpoint := &runtimeEndpoint{address: address, listener: &runtimeListener{Listener: raw, connections: make(map[*runtimeConnection]struct{})}, responses: make(map[net.Conn]chan struct{})}
	endpoint.operational.Store(operational)
	if certificate != nil {
		endpoint.listener.tls = certificate.tlsConfig()
	}
	endpoint.server = newHTTPServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		operational := endpoint.operational.Load()
		if !operational && !o.isServing() {
			// A probe socket reused for the public role must not serve before serve().
			server.WriteRuntimeUnavailable(w, r)
			return
		}
		o.handler(operational).ServeHTTP(w, r)
	}))
	endpoint.server.ConnState = endpoint.trackResponse
	return endpoint, nil
}

// Handler return precedes net/http's final response flush. A transport change
// waits for these captured responses too, so closing an old TLS/plaintext
// connection does not truncate an otherwise gracefully completed response.
func (e *runtimeEndpoint) trackResponse(conn net.Conn, state http.ConnState) {
	e.responseMu.Lock()
	defer e.responseMu.Unlock()
	if state == http.StateActive {
		if e.responses[conn] == nil {
			e.responses[conn] = make(chan struct{})
		}
	} else if state == http.StateIdle || state == http.StateClosed || state == http.StateHijacked {
		if done := e.responses[conn]; done != nil {
			delete(e.responses, conn)
			close(done)
		}
	}
}

type drainingResponse struct {
	conn net.Conn
	done <-chan struct{}
}

func (p *preparedEndpoints) drainingResponses(o *ownerRuntime) []drainingResponse {
	if p.public == o.publicEndpoint && p.operational == o.operationalEndpoint && !p.resetPublic {
		return nil
	}
	var responses []drainingResponse
	for _, endpoint := range []*runtimeEndpoint{o.publicEndpoint, o.operationalEndpoint} {
		endpoint.responseMu.Lock()
		for conn, done := range endpoint.responses {
			responses = append(responses, drainingResponse{conn: conn, done: done})
		}
		endpoint.responseMu.Unlock()
	}
	return responses
}

func (o *ownerRuntime) startEndpoint(endpoint *runtimeEndpoint) {
	if endpoint.started {
		return
	}
	endpoint.started = true
	o.endpointWG.Add(1)
	go func() {
		defer o.endpointWG.Done()
		err := endpoint.server.Serve(endpoint.listener)
		if endpoint.retired.Load() {
			return
		}
		select {
		case o.endpointErrors <- endpointError{endpoint: endpoint, err: err}:
		default:
		}
	}()
}

func (o *ownerRuntime) retireEndpoint(endpoint *runtimeEndpoint) error {
	endpoint.retired.Store(true)
	if endpoint.started {
		return endpoint.server.Close()
	}
	return o.resources.closeListener(endpoint.listener)
}

type preparedEndpoints struct {
	public, operational *runtimeEndpoint
	created             []*runtimeEndpoint
	certificate         *managedCertificate
	resetPublic         bool
	retiredProbe        *runtimeEndpoint // overlapping probe retired by prepare, restored on dispose
}

// sameListenAddress compares TCP addresses by meaning, not spelling: the port
// numerically and an IP host in canonical form (127.0.0.1:08081 is 127.0.0.1:8081).
func sameListenAddress(a, b string) bool {
	return a == b || normalizeListenAddress(a) == normalizeListenAddress(b)
}

func normalizeListenAddress(address string) string {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return address
	}
	number, err := strconv.Atoi(port)
	if err != nil {
		return address
	}
	if ip := net.ParseIP(host); ip != nil {
		host = ip.String()
	}
	return net.JoinHostPort(strings.ToLower(host), strconv.Itoa(number))
}

// overlaps reports whether two TCP addresses can conflict at bind time without
// being the same socket: equal non-zero ports where either host is a wildcard.
func overlapsListenAddress(a, b string) bool {
	hostA, portA, errA := net.SplitHostPort(a)
	hostB, portB, errB := net.SplitHostPort(b)
	numberA, convA := strconv.Atoi(portA)
	numberB, convB := strconv.Atoi(portB)
	if errA != nil || errB != nil || convA != nil || convB != nil || numberA != numberB || numberA == 0 {
		return false
	}
	wildcard := func(host string) bool {
		ip := net.ParseIP(host)
		return host == "" || (ip != nil && ip.IsUnspecified())
	}
	return wildcard(hostA) || wildcard(hostB)
}

// retireOverlappingProbe frees the boot probe socket when a managed address
// would overlap it without being equivalent (a wildcard probe against one
// interface's public bind). Reusing the wildcard socket would widen the managed
// listener, and keeping it would veto a bind that worked before the early
// listener existed, so the probe is retired first; the operational replacement
// installed by activate restores probes, so the gap lasts from prepare until
// activate or dispose. Only before serving.
func (o *ownerRuntime) retireOverlappingProbe(address string) *runtimeEndpoint {
	probe := o.operationalEndpoint
	if o.serving || probe == nil || probe.retired.Load() || !probe.started {
		return nil
	}
	bound := probe.listener.Addr().String()
	if sameListenAddress(bound, address) || !overlapsListenAddress(bound, address) {
		return nil
	}
	_ = o.retireEndpoint(probe)
	return probe
}

// restoreProbe re-binds a probe socket that prepare retired when its candidate
// is disposed without activation, so the operational port keeps answering. A
// re-bind failure is returned; the candidate is already refused either way.
func (p *preparedEndpoints) restoreProbe(o *ownerRuntime) error {
	retired := p.retiredProbe
	p.retiredProbe = nil
	if retired == nil || o.operationalEndpoint != retired {
		return nil
	}
	restored, err := o.newEndpoint(retired.listener.Addr().String(), true, nil)
	if err != nil {
		return fmt.Errorf("restore the operational probe socket: %w", err)
	}
	o.operationalEndpoint = restored
	o.startEndpoint(restored)
	return nil
}

// Address changes reserve their sockets before touching the active graph.
// An exact role swap reuses both existing sockets without a bind gap.
func (o *ownerRuntime) prepareEndpoints(cfg *config.Config, certificate *managedCertificate) (*preparedEndpoints, error) {
	p := &preparedEndpoints{certificate: certificate}
	choose := func(address string, operational bool) (*runtimeEndpoint, error) {
		for _, endpoint := range []*runtimeEndpoint{o.publicEndpoint, o.operationalEndpoint} {
			if endpoint != nil && endpoint != p.public && !endpoint.retired.Load() && (sameListenAddress(endpoint.address, address) || sameListenAddress(endpoint.listener.Addr().String(), address)) {
				return endpoint, nil
			}
		}
		if probe := o.retireOverlappingProbe(address); probe != nil {
			p.retiredProbe = probe
		}
		var cert *managedCertificate
		if !operational {
			cert = certificate
		}
		endpoint, err := o.newEndpoint(address, operational, cert)
		if err == nil {
			p.created = append(p.created, endpoint)
		}
		return endpoint, err
	}
	var err error
	p.public, err = choose(cfg.Listen, false)
	if err != nil {
		return nil, errors.Join(err, p.restoreProbe(o))
	}
	p.operational, err = choose(cfg.OperationalListen, true)
	if err != nil {
		return nil, errors.Join(err, p.close(o))
	}
	if o.current != nil {
		old := o.current.graph.cfg
		p.resetPublic = listenerTransportChanged(old, cfg)
	}
	return p, nil
}

func (p *preparedEndpoints) close(o *ownerRuntime) error {
	var err error
	for _, endpoint := range p.created {
		err = errors.Join(err, o.retireEndpoint(endpoint))
	}
	p.created = nil
	return errors.Join(err, p.restoreProbe(o))
}

// activate runs after all graph requests/workers have drained. Listener binds
// and certificate parsing already succeeded; only ownership transfer remains.
func (p *preparedEndpoints) activate(o *ownerRuntime) {
	p.retiredProbe = nil // replaced by this activation, not restored
	oldPublic, oldOperational := o.publicEndpoint, o.operationalEndpoint
	if p.public.operational.Load() || p.resetPublic {
		var transport *tls.Config
		if p.certificate != nil {
			transport = p.certificate.tlsConfig()
		}
		p.public.listener.replaceTransport(transport)
	}
	if !p.operational.operational.Load() {
		p.operational.listener.replaceTransport(nil)
	}
	p.public.operational.Store(false)
	p.operational.operational.Store(true)
	o.publicEndpoint, o.operationalEndpoint = p.public, p.operational
	o.server.publicLn, o.server.operationalLn = p.public.listener, p.operational.listener
	o.server.Addr, o.server.OperationalAddr = p.public.listener.Addr().String(), p.operational.listener.Addr().String()
	// Probes are answered from the first moment an operational endpoint exists,
	// including a replacement installed during boot; the public endpoint (even
	// a reused probe socket) waits for serve().
	o.startEndpoint(p.operational)
	if o.serving {
		o.startEndpoint(p.public)
	}
	for _, old := range []*runtimeEndpoint{oldPublic, oldOperational} {
		if old != nil && old != p.public && old != p.operational && !old.retired.Load() {
			_ = o.retireEndpoint(old)
		}
	}
	p.created = nil
}

// startEarlyOperational binds and serves the bootstrap operational address
// before migrations. That address has no authority until the managed node
// configuration is adopted, so an unusable one only skips the early listener;
// the effective address is bound (or refused) in prepareEndpoints.
func (o *ownerRuntime) startEarlyOperational(cfg *config.Config, log *slog.Logger) {
	address, err := cfg.MaintenanceOperationalListen()
	if err != nil {
		log.Warn("early operational listener skipped: bootstrap address unusable", "err", err)
		return
	}
	endpoint, err := o.newEndpoint(address, true, nil)
	if err != nil {
		log.Warn("early operational listener skipped: bind failed", "err", err)
		return
	}
	o.operationalEndpoint = endpoint
	o.startEndpoint(endpoint)
}

// listenerTransportChanged reports whether the public listener must replace its
// transport and close existing connections. A profile change counts even when
// the certificate is identical, so a classical keep-alive cannot outlive strict.
func listenerTransportChanged(old, next *config.Config) bool {
	return old.TLSCertPEM != next.TLSCertPEM || old.TLSKeyPEM != next.TLSKeyPEM || old.TLSPQCertPEM != next.TLSPQCertPEM || old.TLSPQKeyPEM != next.TLSPQKeyPEM || old.TLSProfile != next.TLSProfile
}
