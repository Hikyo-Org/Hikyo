package app

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"slices"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/diagnostics"
	"github.com/Hikyo-Org/hikyo/internal/service"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
)

// The applied certificate belongs to an immutable application generation.
// Bootstrap paths are imported once by configuration and never watched here.
type managedCertificate struct {
	pair *tls.Certificate
	// pq is the optional ML-DSA-65 chain (DEC-23). notAfter is the earlier
	// expiry of the two.
	pq       *tls.Certificate
	notAfter int64
	// profile is the listener's key-exchange policy for this generation. It
	// travels with the certificate so both are prepared, activated and replaced
	// together at the graph boundary.
	profile tlspolicy.Profile
	// observe receives each handshake that reaches verification. Nil discards.
	observe func(tlspolicy.Negotiation)
}

// withPQ adds the ML-DSA-65 chain served to clients that offer the scheme.
func (c *managedCertificate) withPQ(certPEM, keyPEM string) (*managedCertificate, error) {
	if certPEM == "" && keyPEM == "" {
		return c, nil
	}
	if c == nil {
		return nil, errors.New("a post-quantum TLS pair requires the primary TLS certificate pair")
	}
	pair, leaf, err := tlspolicy.ParsePQCertificatePEM([]byte(certPEM), []byte(keyPEM), time.Now())
	if err != nil {
		return nil, err
	}
	c.pq, c.notAfter = pair, min(c.notAfter, leaf.NotAfter.Unix())
	return c, nil
}

// certificateFor selects the chain per ClientHello (DEC-23): ML-DSA-65 when the
// client can use it, which includes offering the scheme in TLS 1.3 and asking
// for a name the chain covers, classical otherwise. The name condition lets a
// separate post-quantum name leave existing classical pins untouched.
func (c *managedCertificate) certificateFor(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	if c.pq != nil && hello.SupportsCertificate(c.pq) == nil && (hello.ServerName != "" || coversLocalAddress(c.pq.Leaf, hello.Conn)) {
		return c.pq, nil
	}
	return c.pair, nil
}

func newManagedCertificate(certPEM, keyPEM string, profile tlspolicy.Profile) (*managedCertificate, error) {
	if certPEM == "" && keyPEM == "" {
		// Fail closed under every path that builds a generation, not only config
		// parsing: strict on a plaintext listener would claim protection that no
		// connection has.
		// Anything other than compat fails closed, as Profile.Apply does.
		if profile != tlspolicy.ProfileCompat && profile != "" {
			return nil, errors.New("TLS profile other than compat requires a TLS certificate pair; the listener would serve plaintext")
		}
		return nil, nil
	}
	pair, leaf, err := tlspolicy.ParseCertificatePEM([]byte(certPEM), []byte(keyPEM), time.Now())
	if err != nil {
		return nil, err
	}
	return &managedCertificate{pair: pair, notAfter: leaf.NotAfter.Unix(), profile: profile}, nil
}

// coversLocalAddress is the name condition for a ClientHello without a server
// name, which SupportsCertificate does not check: Go clients send none when
// dialing an IP address.
// shortcut: behind NAT or a TCP load balancer the local address is not the one
// the client dialed, so such a client gets the classical chain; give it a name.
func coversLocalAddress(leaf *x509.Certificate, conn net.Conn) bool {
	if leaf == nil || conn == nil {
		return false
	}
	local, err := netip.ParseAddrPort(conn.LocalAddr().String())
	return err == nil && leaf.VerifyHostname(local.Addr().WithZone("").Unmap().String()) == nil
}

// sharedNames lists the names and addresses of one leaf that the other also
// covers, wildcards included.
func sharedNames(a, b *x509.Certificate) []string {
	var shared []string
	for _, pair := range [2][2]*x509.Certificate{{a, b}, {b, a}} {
		names := slices.Clone(pair[0].DNSNames)
		for _, ip := range pair[0].IPAddresses {
			names = append(names, ip.String())
		}
		for _, name := range names {
			if pair[1].VerifyHostname(name) == nil || slices.Contains(pair[1].DNSNames, name) {
				shared = append(shared, name)
			}
		}
	}
	slices.Sort(shared)
	return slices.Compact(shared)
}

// tlsConfig is the one place the listener policy is applied. Compat keeps the
// TLS 1.2 floor and Go's group defaults exactly as before. Strict handshakes
// refuse a classical-only peer before any request byte is read. Which chain
// authenticates the handshake is certificateFor's choice, not the profile's.
func (c *managedCertificate) tlsConfig() *tls.Config {
	cfg := &tls.Config{MinVersion: tls.VersionTLS12, GetCertificate: c.certificateFor}
	c.profile.Apply(cfg)
	if c.observe != nil {
		tlspolicy.Observe(cfg, tlspolicy.HopNativeListener, c.profile, c.observe)
	}
	return cfg
}

// observeTo logs every observed negotiation at debug level. Together with
// logConfigured it keeps two evidence classes apart (#1127): "configured" says
// what the active listener is set to enforce; "observed" is a handshake that
// reached verification in this process. VerifyConnection runs before the
// handshake finishes, so it may still fail afterwards. Values come from closed
// vocabularies. Authentication is not claimed here.
func (c *managedCertificate) observeTo(log *slog.Logger) {
	if c == nil || log == nil {
		return
	}
	c.observe = func(n tlspolicy.Negotiation) {
		log.Debug("native listener TLS negotiation", "hop", n.Hop, "profile", n.Profile, "version", n.Version, "group", n.Group, "resumed", n.Resumed, "evidence", "observed")
	}
}

// logConfigured is called when a generation becomes the active one, never while
// it is only prepared: a candidate that later fails must not leave a record of a
// profile that never activated.
func (c *managedCertificate) logConfigured(log *slog.Logger) {
	if c == nil || log == nil {
		return
	}
	if c.profile != tlspolicy.ProfileStrict {
		severity, message := diagnostics.ListenerTLS(c.profile, time.Now())
		log.Warn(message, "hop", tlspolicy.HopNativeListener, "profile", tlspolicy.ProfileCompat, "degraded", severity != "ok")
	}
	log.Info("native listener TLS policy", "hop", tlspolicy.HopNativeListener, "profile", c.profile, "evidence", "configured",
		"authentication", c.authentication())
	if c.pq != nil && c.pair != nil && c.pair.Leaf != nil && c.pq.Leaf != nil {
		if shared := sharedNames(c.pair.Leaf, c.pq.Leaf); len(shared) > 0 {
			log.Warn("the post-quantum and primary TLS certificates share names: clients that offer ML-DSA-65 get the post-quantum chain, so public-CA-only clients fail on the shared names, and primary-key pins, which check no names, fail on every name and address the post-quantum chain covers",
				"hop", tlspolicy.HopNativeListener, "names", shared)
		}
	}
}

// authentication describes what is configured, never what a client verified.
func (c *managedCertificate) authentication() string {
	if c.pq == nil {
		return "classical certificate chain; reported separately"
	}
	return "ML-DSA-65 chain for clients that can use it, classical chain otherwise"
}

func (c *managedCertificate) TLSMetrics() (int64, uint64) {
	// Failed candidates are reported by the Apply job; they never replace this
	// certificate or become a second, file-watcher configuration authority.
	return c.notAfter, 0
}

type operationalHealth struct {
	retention interface {
		OperationalHealth(context.Context) (service.PruneHealth, error)
	}
	tls *managedCertificate
}

func (h operationalHealth) OperationalHealth(ctx context.Context) (service.PruneHealth, error) {
	return h.retention.OperationalHealth(ctx)
}

func (h operationalHealth) TLSMetrics() (int64, uint64) {
	if h.tls == nil {
		return 0, 0
	}
	return h.tls.TLSMetrics()
}
