// Package pqtls builds throwaway server chains for transport-authentication
// tests. Keys are generated per call and never persisted.
package pqtls

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/mldsa"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"testing"
	"time"
)

// Key algorithms a fixture certificate can hold.
type Key int

const (
	MLDSA65 Key = iota
	MLDSA44
	ECDSA
)

// Chain is an anchor and one server leaf it signed.
type Chain struct {
	AnchorPEM, CertPEM, KeyPEM []byte
	Leaf                       *x509.Certificate
	Pair                       tls.Certificate
}

func generate(t testing.TB, algorithm Key) crypto.Signer {
	t.Helper()
	var key crypto.Signer
	var err error
	switch algorithm {
	case MLDSA65:
		key, err = mldsa.GenerateKey(mldsa.MLDSA65())
	case MLDSA44:
		key, err = mldsa.GenerateKey(mldsa.MLDSA44())
	default:
		key, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	}
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// New issues an anchor of one algorithm and a leaf of another for names, which
// default to 127.0.0.1 and localhost.
func New(t testing.TB, anchor, leaf Key, names ...string) Chain {
	t.Helper()
	now := time.Now()
	anchorKey, leafKey := generate(t, anchor), generate(t, leaf)
	root := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "fixture anchor"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	rootDER, err := x509.CreateCertificate(rand.Reader, root, root, anchorKey.Public(), anchorKey)
	if err != nil {
		t.Fatal(err)
	}
	rootCert, err := x509.ParseCertificate(rootDER)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: "fixture server"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(12 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if len(names) == 0 {
		names = []string{"127.0.0.1", "localhost"}
	}
	for _, name := range names {
		if ip := net.ParseIP(name); ip != nil {
			template.IPAddresses = append(template.IPAddresses, ip)
		} else {
			template.DNSNames = append(template.DNSNames, name)
		}
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, template, rootCert, leafKey.Public(), anchorKey)
	if err != nil {
		t.Fatal(err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(leafKey)
	if err != nil {
		t.Fatal(err)
	}
	out := Chain{
		AnchorPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: rootDER}),
		CertPEM:   pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leafDER}),
		KeyPEM:    pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8}),
	}
	if out.Pair, err = tls.X509KeyPair(out.CertPEM, out.KeyPEM); err != nil {
		t.Fatal(err)
	}
	if out.Leaf, err = x509.ParseCertificate(leafDER); err != nil {
		t.Fatal(err)
	}
	return out
}
