package tlspolicy

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/pki"
)

// Owned-client authentication (DEC-23 of the post-quantum migration ADR). Under
// the Tier A assumption classical asymmetric keys are forgeable, so only
// ML-DSA-65 material authenticates a server.

// IsPQLeaf reports whether cert carries an ML-DSA-65 key. TLS verifies the
// handshake signature against that key even when chain checks are replaced by a
// pin, so a pin on such a leaf authenticates the peer.
func IsPQLeaf(cert *x509.Certificate) bool {
	algorithm, err := pki.AlgorithmOf(cert.PublicKey)
	return err == nil && algorithm == pki.MLDSA65
}

// ParsePQAnchors parses a PEM bundle that admits only self-issued ML-DSA-65 CA
// certificates, so no classical anchor can enter a post-quantum trust set.
func ParsePQAnchors(raw []byte) ([]*x509.Certificate, error) {
	var anchors []*x509.Certificate
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		if block.Type != "CERTIFICATE" {
			return nil, errors.New("CA bundle must contain only certificates")
		}
		anchor, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("CA bundle certificate: %w", err)
		}
		if !anchor.IsCA {
			return nil, errors.New("post-quantum trust anchor is not a CA certificate")
		}
		if err := pki.CheckPQPath([]*x509.Certificate{anchor}); err != nil {
			return nil, fmt.Errorf("trust anchor is not a self-signed ML-DSA-65 CA: %w", err)
		}
		anchors = append(anchors, anchor)
	}
	if len(anchors) == 0 {
		return nil, errors.New("CA bundle contains no certificate")
	}
	return anchors, nil
}

// RequirePQChain makes cfg authenticate the server only through an ML-DSA-65
// chain to one of anchors: ordinary chain, validity and hostname verification
// against exactly those roots, then a walk that refuses any classical key or
// signature in the verified path. ML-DSA exists only in TLS 1.3. The platform
// verifier is not used because RootCAs is explicit.
func RequirePQChain(cfg *tls.Config, anchors []*x509.Certificate) {
	roots := x509.NewCertPool()
	for _, anchor := range anchors {
		roots.AddCert(anchor)
	}
	cfg.RootCAs = roots
	cfg.InsecureSkipVerify = false
	cfg.MinVersion = tls.VersionTLS13
	next := cfg.VerifyConnection
	// VerifyConnection also runs on resumed sessions.
	cfg.VerifyConnection = func(state tls.ConnectionState) error {
		err := errors.New("no verified certificate chain")
		for _, chain := range state.VerifiedChains {
			if err = pki.CheckPQPath(chain); err == nil {
				break
			}
		}
		if err != nil {
			return fmt.Errorf("server is not authenticated by an ML-DSA-65 chain: %w", err)
		}
		if next != nil {
			return next(state)
		}
		return nil
	}
}

// ParsePQCertificatePEM validates the listener's ML-DSA-65 pair: an ML-DSA-65
// leaf, signed with ML-DSA-65, and no classical certificate in the served chain.
func ParsePQCertificatePEM(certPEM, keyPEM []byte, now time.Time) (*tls.Certificate, *x509.Certificate, error) {
	pair, leaf, err := ParseCertificatePEM(certPEM, keyPEM, now)
	if err != nil {
		return nil, nil, err
	}
	chain := make([]*x509.Certificate, 0, len(pair.Certificate))
	for _, der := range pair.Certificate {
		cert, err := x509.ParseCertificate(der)
		if err != nil {
			return nil, nil, fmt.Errorf("TLS certificate chain: %w", err)
		}
		chain = append(chain, cert)
	}
	if !IsPQLeaf(leaf) || leaf.SignatureAlgorithm != x509.MLDSA65 {
		return nil, nil, errors.New("post-quantum TLS pair requires an ML-DSA-65 leaf signed with ML-DSA-65")
	}
	if err := pki.CheckPath(chain); err != nil {
		return nil, nil, fmt.Errorf("post-quantum TLS chain: %w", err)
	}
	return pair, leaf, nil
}
