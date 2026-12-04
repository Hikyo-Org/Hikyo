package main

import (
	"bytes"
	"crypto/tls"
	"os"
	"path/filepath"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

func TestRunRequiresAHybridPeer(t *testing.T) {
	for name, tc := range map[string]struct {
		options tlstest.PeerOptions
		ok      bool
	}{
		"hybrid":    {tlstest.PeerOptions{}, true},
		"classical": {tlstest.PeerOptions{Curves: []tls.CurveID{tls.X25519}}, false},
	} {
		peer := tlstest.StartPeer(t, tc.options)
		ca := filepath.Join(t.TempDir(), "ca.pem")
		if err := os.WriteFile(ca, peer.CertPEM, 0o600); err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := run(t.Context(), ca, peer.URL, &out); (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}
