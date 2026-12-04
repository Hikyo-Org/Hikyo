package client

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/testutil/pqtls"
)

// DEC-23: a CA bundle of ML-DSA-65 anchors makes the operator refuse any server
// that is not authenticated by an ML-DSA-65 chain.
func TestOperatorPostQuantumBundle(t *testing.T) {
	pq := pqtls.New(t, pqtls.MLDSA65, pqtls.MLDSA65)
	serve := func(chain pqtls.Chain) (string, *int) {
		hits := new(int)
		server := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { *hits++ }))
		server.TLS = &tls.Config{Certificates: []tls.Certificate{chain.Pair}}
		server.StartTLS()
		t.Cleanup(server.Close)
		return server.URL, hits
	}
	for name, tc := range map[string]struct {
		served pqtls.Chain
		bundle []byte
		pq, ok bool
	}{
		"ML-DSA chain":                      {pq, pq.AnchorPEM, true, true},
		"another ML-DSA anchor":             {pqtls.New(t, pqtls.MLDSA65, pqtls.MLDSA65), pq.AnchorPEM, true, false},
		"classical leaf under a PQ anchor":  {pqtls.Chain{}, nil, true, false},
		"mixed bundle stays classical mode": {pq, slices.Concat(pq.AnchorPEM, pqtls.New(t, pqtls.ECDSA, pqtls.ECDSA).AnchorPEM), false, true},
	} {
		t.Run(name, func(t *testing.T) {
			if tc.bundle == nil {
				tc.served = pqtls.New(t, pqtls.MLDSA65, pqtls.ECDSA)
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
		})
	}
}
