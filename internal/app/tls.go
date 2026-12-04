package app

import (
	"context"
	"crypto/tls"
	"errors"
	"log/slog"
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
	// compatSince anchors the compat deadline for the activation log.
	compatSince time.Time
	// observe receives each handshake that reaches verification. Nil discards.
	observe func(tlspolicy.Negotiation)
}

// anchoredAt carries the persisted compat deadline anchor. A nil certificate (a
// plaintext listener) stays nil.
func (c *managedCertificate) anchoredAt(since time.Time) *managedCertificate {
	if c != nil {
		c.compatSince = since
	}
	return c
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
	if c.pq != nil && hello.SupportsCertificate(c.pq) == nil {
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
		severity, message := diagnostics.ListenerTLS(c.profile, c.compatSince, time.Now())
		log.Warn(message, "hop", tlspolicy.HopNativeListener, "profile", tlspolicy.ProfileCompat, "degraded", severity != "ok")
	}
	log.Info("native listener TLS policy", "hop", tlspolicy.HopNativeListener, "profile", c.profile, "evidence", "configured",
		"authentication", c.authentication())
}

// authentication describes what is configured, never what a client verified.
func (c *managedCertificate) authentication() string {
	if c.pq == nil {
		return "classical certificate chain only; owned clients cannot authenticate this listener against a post-quantum attacker"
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
