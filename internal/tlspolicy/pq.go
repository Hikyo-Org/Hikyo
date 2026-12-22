package tlspolicy

import (
	"bytes"
	"crypto/mldsa"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"time"
)

// Owned-client authentication (DEC-23 of the post-quantum migration ADR). Under
// the Tier A assumption classical asymmetric keys are forgeable, so only
// ML-DSA-65 material authenticates a server.

// IsPQLeaf reports whether cert carries an ML-DSA-65 key. TLS verifies the
// handshake signature against that key even when chain checks are replaced by a
// pin, so a pin on such a leaf authenticates the peer.
func IsPQLeaf(cert *x509.Certificate) bool { return isMLDSA65(cert.PublicKey) }

// PEMBlocks decodes every block of a bundle. pem.Decode silently skips a damaged
// block, so a bundle with more BEGIN or END markers than decoded blocks is
// refused; END catches a block whose BEGIN line itself is damaged.
func PEMBlocks(raw []byte) ([]*pem.Block, error) {
	var blocks []*pem.Block
	for block, rest := pem.Decode(raw); block != nil; block, rest = pem.Decode(rest) {
		blocks = append(blocks, block)
	}
	if len(blocks) != bytes.Count(raw, []byte("-----BEGIN ")) || len(blocks) != bytes.Count(raw, []byte("-----END ")) {
		return nil, errors.New("contains a damaged PEM block")
	}
	return blocks, nil
}

// ParsePQAnchors parses a PEM bundle that admits only self-issued ML-DSA-65 CA
// certificates, so no classical anchor can enter a post-quantum trust set.
func ParsePQAnchors(raw []byte) ([]*x509.Certificate, error) {
	blocks, err := PEMBlocks(raw)
	if err != nil {
		return nil, fmt.Errorf("CA bundle: %w", err)
	}
	var anchors []*x509.Certificate
	for _, block := range blocks {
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
		if err := CheckPQPath([]*x509.Certificate{anchor}); err != nil {
			return nil, fmt.Errorf("trust anchor is not a self-signed ML-DSA-65 CA: %w", err)
		}
		anchors = append(anchors, anchor)
	}
	if len(anchors) == 0 {
		return nil, errors.New("CA bundle contains no certificate")
	}
	return anchors, nil
}

// ErrNotPQChain is the refusal of a server whose verified chain is not
// ML-DSA-65 end to end; callers match it to report a trust failure.
var ErrNotPQChain = errors.New("server is not authenticated by an ML-DSA-65 chain")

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
			if err = CheckPQPath(chain); err == nil {
				break
			}
		}
		if err != nil {
			return fmt.Errorf("%w: %w", ErrNotPQChain, err)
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
		if now.Before(cert.NotBefore) || !cert.NotAfter.After(now) {
			return nil, nil, fmt.Errorf("post-quantum TLS chain: certificate %d is not currently valid", len(chain))
		}
		chain = append(chain, cert)
	}
	if !IsPQLeaf(leaf) || leaf.SignatureAlgorithm != x509.MLDSA65 {
		return nil, nil, errors.New("post-quantum TLS pair requires an ML-DSA-65 leaf signed with ML-DSA-65")
	}
	if err := CheckPath(chain); err != nil {
		return nil, nil, fmt.Errorf("post-quantum TLS chain: %w", err)
	}
	return pair, leaf, nil
}

// SignatureIsPQ reports whether a certificate signature is ML-DSA. Any
// ML-DSA parameter set counts, so a non-selected set still fails the path
// check below instead of passing as classical.
func SignatureIsPQ(algorithm x509.SignatureAlgorithm) bool {
	switch algorithm {
	case x509.MLDSA44, x509.MLDSA65, x509.MLDSA87:
		return true
	}
	return false
}

// CheckPath refuses a certificate path that mixes classical and post-quantum
// material (ADR D3, DEC-19). In a post-quantum path the subject key and the
// signature of every certificate, the trust anchor's self-signature included,
// must be ML-DSA-65; a classical path may contain no ML-DSA at all. A
// classical root over an ML-DSA intermediate would verify as X.509 yet is not
// a PQ-authenticated chain, so it is refused rather than labelled. certs is
// the issuer certificate followed by its chain, in any order.
func CheckPath(certs []*x509.Certificate) error {
	if len(certs) == 0 {
		return nil
	}
	pq := SignatureIsPQ(certs[0].SignatureAlgorithm)
	for i, cert := range certs {
		_, keyIsPQ := cert.PublicKey.(*mldsa.PublicKey)
		switch {
		case keyIsPQ != pq || SignatureIsPQ(cert.SignatureAlgorithm) != pq:
			return fmt.Errorf("the path mixes classical and post-quantum keys or signatures (certificate %d)", i)
		case pq && cert.SignatureAlgorithm != x509.MLDSA65:
			return fmt.Errorf("certificate %d is not signed with ML-DSA-65", i)
		case pq:
			if !isMLDSA65(cert.PublicKey) {
				return fmt.Errorf("certificate %d does not carry an ML-DSA-65 key", i)
			}
		}
	}
	return nil
}

// CheckPQPath is CheckPath that also requires the path to be post-quantum and
// to end at a real trust anchor: every signature and key ML-DSA-65, and the
// last certificate self-issued with a self-signature that verifies. Without the
// anchor rule a chain that merely stops early would pass: for a real path
// classical root, ML-DSA Y, X, I, the list [I, X] looks pure ML-DSA and X would
// be taken for the root. certs is the leaf or issuer first and the anchor last.
//
// Callers: pki.CheckPQPath (install and import of an ML-DSA issuer),
// ParsePQAnchors, and RequirePQChain, which owned clients run inside
// VerifyConnection (DEC-23). It lives here because client packages may not
// depend on internal/pki.
func CheckPQPath(certs []*x509.Certificate) error {
	if len(certs) == 0 || !SignatureIsPQ(certs[0].SignatureAlgorithm) {
		return errors.New("the path is not post-quantum (ML-DSA-65)")
	}
	if err := CheckPath(certs); err != nil {
		return err
	}
	anchor := certs[len(certs)-1]
	if !bytes.Equal(anchor.RawIssuer, anchor.RawSubject) {
		return errors.New("the path does not end at a self-issued trust anchor")
	}
	if err := anchor.CheckSignatureFrom(anchor); err != nil {
		return fmt.Errorf("the trust anchor's self-signature does not verify: %w", err)
	}
	return nil
}

func isMLDSA65(public any) bool {
	key, ok := public.(*mldsa.PublicKey)
	return ok && key.Parameters() == mldsa.MLDSA65()
}
