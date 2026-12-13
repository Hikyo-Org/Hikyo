package main

import (
	"bytes"
	"crypto/tls"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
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

func TestRunNeverLeavesTheProbedHTTPSURL(t *testing.T) {
	redirect := httptest.NewTLSServer(http.RedirectHandler("/elsewhere", http.StatusFound))
	defer redirect.Close()
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: redirect.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	for url, want := range map[string]string{redirect.URL: "status 302", "http://127.0.0.1:1/": "only https"} {
		if err := run(t.Context(), ca, url, io.Discard); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", url, err, want)
		}
	}
}
