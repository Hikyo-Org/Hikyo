package client

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// DEC-23: a CA bundle of ML-DSA-65 anchors makes the operator refuse any server
// that is not authenticated by an ML-DSA-65 chain.
func TestOperatorPostQuantumBundle(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	serve := func(chain tlstest.Chain) (string, *int) {
		hits := new(int)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { *hits++ }))
		server.TLS = &tls.Config{Certificates: []tls.Certificate{chain.Pair}}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server.URL, hits
	}
	for name, tc := range map[string]struct {
		served tlstest.Chain
		bundle []byte
		pq, ok bool
	}{
		"ML-DSA chain":                     {pq, pq.AnchorPEM, true, true},
		"another ML-DSA anchor":            {tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65), pq.AnchorPEM, true, false},
		"classical leaf under a PQ anchor": {tlstest.Chain{}, nil, true, false},
		"classical bundle":                 {classical, classical.AnchorPEM, false, true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.bundle == nil {
				tc.served = tlstest.NewChain(t, tlstest.MLDSA65, tlstest.ECDSA)
				tc.bundle = tc.served.AnchorPEM
			}
			url, hits := serve(tc.served)
			c, err := NewClient(url, tc.bundle, "hikyo-operator/test")
			if err != nil {
				t.Fatal(err)
			}
			if c.PostQuantum() != tc.pq {
				t.Fatalf("post-quantum mode = %v, want %v", c.PostQuantum(), tc.pq)
			}
			_, _, err = c.Fetch(t.Context(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: operatorCanary})
			if delivered := *hits == 1; delivered != tc.ok {
				t.Fatalf("request delivered=%v, want %v (err=%v)", delivered, tc.ok, err)
			}
			// A refused chain, whether the PQ walk or x509 rejects it, is a trust failure.
			if !tc.ok && !errors.Is(err, ErrUntrusted) {
				t.Fatalf("err = %v, want it to wrap ErrUntrusted", err)
			}
		})
	}
}

// A bundle that could silently lose the ML-DSA-65 requirement is refused.
func TestOperatorRefusesAnAmbiguousBundle(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	weak := tlstest.NewChain(t, tlstest.MLDSA44, tlstest.MLDSA44)
	for name, bundle := range map[string][]byte{
		"classical root beside an ML-DSA root": slices.Concat(pq.AnchorPEM, classical.AnchorPEM),
		"ML-DSA leaf beside a classical root":  slices.Concat(classical.AnchorPEM, pq.CertPEM),
		"ML-DSA-44 root":                       weak.AnchorPEM,
		"private key beside an ML-DSA root":    slices.Concat(pq.AnchorPEM, pq.KeyPEM),
		"private key beside a classical root":  slices.Concat(classical.AnchorPEM, classical.KeyPEM),
		"malformed block after a root":         slices.Concat(pq.AnchorPEM, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")})),
		"ML-DSA leaf beside the root":          slices.Concat(pq.AnchorPEM, pq.CertPEM),
	} {
		if _, err := NewClient("https://hikyo.example.com", bundle, "hikyo-operator/test"); err == nil {
			t.Fatalf("%s: accepted", name)
		}
	}
}

// A damaged ML-DSA root beside a classical one must not leave the instance
// classical: pem.Decode alone would skip it.
func TestOperatorRefusesADamagedPEMBlock(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA).AnchorPEM
	damaged := []byte("-----BEGIN CERTIFICATE-----\n!!!!\n-----END CERTIFICATE-----\n")
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65).AnchorPEM
	// A damaged BEGIN line hides the whole ML-DSA root from pem.Decode and the BEGIN count.
	shortDash := bytes.Replace(pq, []byte("-----BEGIN"), []byte("----BEGIN"), 1)
	tab := bytes.Replace(pq, []byte("BEGIN "), []byte("BEGIN\t"), 1)
	for name, bundle := range map[string][]byte{
		"before":           slices.Concat(damaged, classical),
		"between":          slices.Concat(classical, damaged, classical),
		"after":            slices.Concat(classical, damaged),
		"short-dash BEGIN": slices.Concat(shortDash, classical),
		"tab BEGIN":        slices.Concat(classical, tab),
	} {
		if _, err := NewClient("https://hikyo.example.com", bundle, "hikyo-operator/test"); err == nil {
			t.Errorf("damaged block %s valid blocks: accepted", name)
		}
	}
}
