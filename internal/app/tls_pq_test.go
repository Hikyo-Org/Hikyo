package app

import (
	"crypto/tls"
	"crypto/x509"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/config"
	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// DEC-23 dual chains: the listener picks per ClientHello, and an owned client
// that requires ML-DSA-65 gets nothing from a downgrade to the classical chain.
func TestListenerSelectsTheChainPerClientHello(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA, "localhost", "pq.localhost")
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65, "pq.localhost")
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(classical.AnchorPEM)
	roots.AppendCertsFromPEM(pq.AnchorPEM)
	anchors, err := tlspolicy.ParsePQAnchors(pq.AnchorPEM)
	if err != nil {
		t.Fatal(err)
	}
	for _, profile := range []tlspolicy.Profile{tlspolicy.ProfileCompat, tlspolicy.ProfileStrict} {
		base, err := newManagedCertificate(string(classical.CertPEM), string(classical.KeyPEM), profile)
		if err != nil {
			t.Fatal(err)
		}
		certificate, err := base.withPQ(string(pq.CertPEM), string(pq.KeyPEM))
		if err != nil {
			t.Fatal(err)
		}
		addr, _ := serveCertificate(t, certificate)
		dial := func(cfg *tls.Config) (*x509.Certificate, error) {
			conn, err := (&tls.Dialer{Config: cfg}).DialContext(t.Context(), "tcp", addr)
			if err != nil {
				return nil, err
			}
			defer func() { _ = conn.Close() }()
			return conn.(*tls.Conn).ConnectionState().PeerCertificates[0], nil
		}
		for name, tc := range map[string]struct {
			cfg  *tls.Config
			want *x509.Certificate
		}{
			"offers ML-DSA":     {&tls.Config{ServerName: "pq.localhost", RootCAs: roots}, pq.Leaf},
			"TLS 1.2 only":      {&tls.Config{ServerName: "pq.localhost", RootCAs: roots, MaxVersion: tls.VersionTLS12}, classical.Leaf},
			"name not on chain": {&tls.Config{ServerName: "localhost", RootCAs: roots}, classical.Leaf},
		} {
			// Strict refuses TLS 1.2 before any chain matters.
			if profile == tlspolicy.ProfileStrict && tc.cfg.MaxVersion == tls.VersionTLS12 {
				if _, err := dial(tc.cfg); err == nil {
					t.Fatalf("%s/%s: strict served TLS 1.2", profile, name)
				}
				continue
			}
			leaf, err := dial(tc.cfg)
			if err != nil || !leaf.Equal(tc.want) {
				t.Fatalf("%s/%s: wrong chain (err=%v)", profile, name, err)
			}
		}
		owned := &tls.Config{ServerName: "pq.localhost"}
		tlspolicy.RequirePQChain(owned, anchors)
		if leaf, err := dial(owned); err != nil || !leaf.Equal(pq.Leaf) {
			t.Fatalf("%s: owned client: %v", profile, err)
		}
		downgraded := owned.Clone()
		downgraded.ServerName = "localhost"
		if _, err := dial(downgraded); err == nil {
			t.Fatalf("%s: owned client accepted the classical chain", profile)
		}
	}
}

// A client dialing an IP address sends no server name, so the local address
// stands in for it (DEC-23).
func TestListenerSelectsTheChainWithoutAServerName(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	base, err := newManagedCertificate(string(classical.CertPEM), string(classical.KeyPEM), tlspolicy.ProfileStrict)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		names []string
		pq    bool
	}{
		"PQ chain names another host":  {[]string{"pq.localhost"}, false},
		"PQ chain covers the local IP": {[]string{"127.0.0.1"}, true},
	} {
		pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65, tc.names...)
		copied := *base
		certificate, err := copied.withPQ(string(pq.CertPEM), string(pq.KeyPEM))
		if err != nil {
			t.Fatal(err)
		}
		addr, _ := serveCertificate(t, certificate)
		roots := x509.NewCertPool()
		roots.AppendCertsFromPEM(classical.AnchorPEM)
		roots.AppendCertsFromPEM(pq.AnchorPEM)
		conn, err := (&tls.Dialer{Config: &tls.Config{RootCAs: roots}}).DialContext(t.Context(), "tcp", addr)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		state := conn.(*tls.Conn).ConnectionState()
		_ = conn.Close()
		want := classical.Leaf
		if tc.pq {
			want = pq.Leaf
		}
		if !state.PeerCertificates[0].Equal(want) {
			t.Fatalf("%s: served the wrong chain", name)
		}
	}
}

func TestSharedCertificateNames(t *testing.T) {
	leaf := func(names ...string) *x509.Certificate {
		return tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA, names...).Leaf
	}
	for name, tc := range map[string]struct {
		a, b *x509.Certificate
		want []string
	}{
		"exact and address": {leaf("a.example", "127.0.0.1"), leaf("a.example", "127.0.0.1"), []string{"127.0.0.1", "a.example"}},
		"wildcard covers":   {leaf("*.example"), leaf("pq.example"), []string{"pq.example"}},
		"disjoint":          {leaf("a.example"), leaf("pq.example"), nil},
	} {
		if got := sharedNames(tc.a, tc.b); !slices.Equal(got, tc.want) {
			t.Errorf("%s: shared = %v, want %v", name, got, tc.want)
		}
	}
}

func TestListenerWarnsAboutSharedCertificateNames(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA, "shared.example")
	for name, shared := range map[string]bool{"shared.example": true, "pq.example": false} {
		base, err := newManagedCertificate(string(classical.CertPEM), string(classical.KeyPEM), tlspolicy.ProfileStrict)
		if err != nil {
			t.Fatal(err)
		}
		pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65, name)
		certificate, err := base.withPQ(string(pq.CertPEM), string(pq.KeyPEM))
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		certificate.logConfigured(slog.New(slog.NewTextHandler(&out, nil)))
		if strings.Contains(out.String(), "share names") != shared {
			t.Fatalf("%s: log = %s", name, out.String())
		}
	}
}

func TestListenerRefusesAnUnusablePostQuantumPair(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	primary, err := newManagedCertificate(string(classical.CertPEM), string(classical.KeyPEM), tlspolicy.ProfileStrict)
	if err != nil {
		t.Fatal(err)
	}
	for name, chain := range map[string]tlstest.Chain{
		"classical leaf":              classical,
		"classical leaf, PQ anchor":   tlstest.NewChain(t, tlstest.MLDSA65, tlstest.ECDSA),
		"PQ leaf, classical issuer":   tlstest.NewChain(t, tlstest.ECDSA, tlstest.MLDSA65),
		"weaker ML-DSA parameter set": tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA44),
	} {
		if _, err := primary.withPQ(string(chain.CertPEM), string(chain.KeyPEM)); err == nil {
			t.Fatalf("%s: accepted as the post-quantum pair", name)
		}
	}
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	if _, err := primary.withPQ(string(slices.Concat(pq.CertPEM, tlstest.Expired(t))), string(pq.KeyPEM)); err == nil {
		t.Fatal("a post-quantum chain with an expired intermediate was accepted")
	}
	var plaintext *managedCertificate
	if _, err := plaintext.withPQ(string(pq.CertPEM), string(pq.KeyPEM)); err == nil {
		t.Fatal("a post-quantum pair without the primary pair must fail closed")
	}
	a := &config.Config{TLSCertPEM: "c", TLSKeyPEM: "k"}
	b := &config.Config{TLSCertPEM: "c", TLSKeyPEM: "k", TLSPQCertPEM: "p", TLSPQKeyPEM: "q"}
	if !listenerTransportChanged(a, b) || !listenerTransportChanged(b, a) {
		t.Fatal("adding or removing the post-quantum pair must replace the transport")
	}
}
