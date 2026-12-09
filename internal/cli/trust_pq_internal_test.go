package cli

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/Hikyo-Org/hikyo/internal/tlspolicy"
	"github.com/Hikyo-Org/hikyo/internal/tlstest"
)

// pqServer serves one fixture pair and counts requests that reached it.
func pqServer(t *testing.T, chain tlstest.Chain) (string, *atomic.Int32) {
	t.Helper()
	var requests atomic.Int32
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	server.TLS = &tls.Config{Certificates: []tls.Certificate{chain.Pair}}
	server.StartTLS()
	t.Cleanup(server.Close)
	return server.URL, &requests
}

func get(t *testing.T, entry TrustEntry) (*Client, error) {
	t.Helper()
	client, err := NewClient(entry, "bearer")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.HTTP.CloseIdleConnections)
	return client, client.Do(t.Context(), http.MethodGet, "/x", nil, nil)
}

// DEC-23: pq-ca trust accepts only an ML-DSA-65 path to its own anchor, and a
// downgraded or substituted server never receives a request.
func TestPQCATrust(t *testing.T) {
	good := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	for name, tc := range map[string]struct {
		served tlstest.Chain
		anchor []byte
		ok     bool
	}{
		"ml-dsa chain":                   {good, good.AnchorPEM, true},
		"classical server (downgrade)":   {tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA), good.AnchorPEM, false},
		"other ml-dsa anchor":            {tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65), good.AnchorPEM, false},
		"classical leaf under pq anchor": {},
		"unselected parameter set (44)":  {},
		"hostname mismatch":              {},
	} {
		switch name {
		case "hostname mismatch":
			elsewhere := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65, "elsewhere.example")
			tc.served, tc.anchor = elsewhere, elsewhere.AnchorPEM
		case "classical leaf under pq anchor":
			mixed := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.ECDSA)
			tc.served, tc.anchor = mixed, mixed.AnchorPEM
		case "unselected parameter set (44)":
			weak := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA44)
			tc.served, tc.anchor = weak, weak.AnchorPEM
		}
		for _, profile := range []tlspolicy.Profile{tlspolicy.ProfileStrict, tlspolicy.ProfileCompat} {
			t.Run(name+"/"+string(profile), func(t *testing.T) {
				origin, requests := pqServer(t, tc.served)
				entry := TrustEntry{Name: "pq", Origin: origin, TLSMode: TLSModePQCA, CAPEM: string(tc.anchor), TLSProfile: TLSProfile(profile)}
				_, err := get(t, entry)
				want := int32(0)
				if tc.ok {
					want = 1
				}
				if (err == nil) != tc.ok || requests.Load() != want {
					t.Fatalf("err = %v, requests = %d, want accepted = %v", err, requests.Load(), tc.ok)
				}
			})
		}
	}
}

func TestPQCAEntryValidation(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	base := TrustEntry{Name: "a", Origin: "https://hikyo.example", TLSMode: TLSModePQCA, CAPEM: string(pq.AnchorPEM)}
	if err := validateTrustEntry("a", base); err != nil {
		t.Fatal(err)
	}
	for name, mutate := range map[string]func(*TrustEntry){
		"classical anchor": func(e *TrustEntry) { e.CAPEM = string(classical.AnchorPEM) },
		"mixed anchors":    func(e *TrustEntry) { e.CAPEM += string(classical.AnchorPEM) },
		"leaf as anchor":   func(e *TrustEntry) { e.CAPEM = string(pq.CertPEM) },
		"no anchor":        func(e *TrustEntry) { e.CAPEM = "" },
		"pin beside ca":    func(e *TrustEntry) { e.SPKIPin = SPKIFingerprint(pq.Leaf) },
		"ca on system-ca":  func(e *TrustEntry) { e.TLSMode = TLSModeSystemCA },
	} {
		entry := base
		mutate(&entry)
		if err := validateTrustEntry("a", entry); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}

// DEC-23: under strict a classical SPKI pin is refused even though it matches; a
// pin on an ML-DSA-65 leaf works; compat keeps the old pin and reports it.
func TestSPKIPinAlgorithm(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	other := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	for name, tc := range map[string]struct {
		served, pinned tlstest.Chain
		profile        tlspolicy.Profile
		ok, degraded   bool
	}{
		"strict ml-dsa pin":              {pq, pq, tlspolicy.ProfileStrict, true, false},
		"strict ml-dsa pin mismatch":     {other, pq, tlspolicy.ProfileStrict, false, false},
		"strict ml-dsa pin downgraded":   {classical, pq, tlspolicy.ProfileStrict, false, false},
		"strict classical pin refused":   {classical, classical, tlspolicy.ProfileStrict, false, false},
		"compat classical pin degraded":  {classical, classical, tlspolicy.ProfileCompat, true, true},
		"compat ml-dsa pin not degraded": {pq, pq, tlspolicy.ProfileCompat, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			origin, requests := pqServer(t, tc.served)
			client, err := NewClient(TrustEntry{Name: "p", Origin: origin, SPKIPin: SPKIFingerprint(tc.pinned.Leaf), TLSProfile: TLSProfile(tc.profile)}, "bearer")
			if err != nil {
				t.Fatal(err)
			}
			defer client.HTTP.CloseIdleConnections()
			var warnings strings.Builder
			client.warn = &warnings
			for range 2 {
				err = client.Do(t.Context(), http.MethodGet, "/x", nil, nil)
			}
			want := int32(0)
			if tc.ok {
				want = 2
			}
			if (err == nil) != tc.ok || requests.Load() != want {
				t.Fatalf("err = %v, requests = %d, want accepted = %v", err, requests.Load(), tc.ok)
			}
			if got := strings.Count(warnings.String(), "degraded"); got > 1 && !tc.degraded || (strings.Count(warnings.String(), "warning:") == 1) != tc.degraded {
				t.Fatalf("warnings = %q, want degraded = %v", warnings.String(), tc.degraded)
			}
			if name == "strict classical pin refused" && !strings.Contains(err.Error(), "--tls-mode pq-ca") {
				t.Fatalf("refusal names no migration path: %v", err)
			}
		})
	}
}

// New pins: interactive establishment refuses a classical key under the strict
// default before anything is recorded, and a provisioned classical pin is
// refused before the first request. pq-ca establishment records the anchor.
func TestEstablishOwnedTrust(t *testing.T) {
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	origin, requests := pqServer(t, classical)

	ios, state := pqTrustIO(t)
	if _, err := establishWithTLSMode(ios, state, origin, "c", "", "", TLSModeSPKI, "", ""); err == nil || !strings.Contains(err.Error(), "refuses a classical SPKI pin") {
		t.Fatalf("classical pin establishment: %v", err)
	}
	if entries, err := state.Trust().Load(); err != nil || len(entries) != 0 {
		t.Fatalf("entries = %v, %v", entries, err)
	}

	bundle := filepath.Join(t.TempDir(), "bundle.json")
	if err := os.WriteFile(bundle, []byte(`{"name":"b","origin":"`+origin+`","spki_pin":"`+SPKIFingerprint(classical.Leaf)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	entry, err := establishWithTLSMode(ios, state, origin, "", bundle, "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := get(t, entry); err == nil || !strings.Contains(err.Error(), "refuses a classical SPKI pin") || !strings.Contains(err.Error(), `"tls_profile": "compat"`) || requests.Load() != 0 {
		t.Fatalf("provisioned classical pin: %v, requests = %d", err, requests.Load())
	}

	anchor := filepath.Join(t.TempDir(), "anchor.pem")
	if err := os.WriteFile(anchor, pq.AnchorPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	ios, state = pqTrustIO(t)
	if _, err := establishWithTLSMode(ios, state, origin, "q", "", "", TLSModePQCA, "", anchor); err == nil {
		t.Fatal("pq-ca established against a classical server")
	}
	pqOrigin, _ := pqServer(t, pq)
	ios, state = pqTrustIO(t)
	entry, err = establishWithTLSMode(ios, state, pqOrigin, "q", "", "", TLSModePQCA, "", anchor)
	if err != nil {
		t.Fatal(err)
	}
	if entry.CAPEM != string(pq.AnchorPEM) || entry.SPKIPin != "" || entry.TLSProfile != TLSProfile(tlspolicy.ProfileStrict) {
		t.Fatalf("entry = %+v", entry)
	}
	if _, err := get(t, entry); err != nil {
		t.Fatal(err)
	}
}

func pqTrustIO(t *testing.T) (IO, *State) {
	t.Helper()
	ios, _ := firstContactIO(t, "y\n")
	state, err := NewState(ios.Env)
	if err != nil {
		t.Fatal(err)
	}
	return ios, state
}

// Rewrapped or reordered anchors are the same trust; a different set is not.
func TestSameAnchorsIgnoresEncoding(t *testing.T) {
	a := string(tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65).AnchorPEM)
	b := string(tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65).AnchorPEM)
	entry := TrustEntry{Name: "a", CAPEM: a + b}
	if err := requireSameCA(b+"\n"+a, entry); err != nil {
		t.Fatalf("reordered anchors refused: %v", err)
	}
	if requireSameCA(a, entry) == nil {
		t.Fatal("a different anchor set was accepted")
	}
}

// DEC-23: strict system-ca trust keeps working on a classical chain, but each
// command says that the server is authenticated only classically.
func TestSystemCADegradedWarning(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	classical := tlstest.NewChain(t, tlstest.ECDSA, tlstest.ECDSA)
	classicalRoot := tlstest.NewChain(t, tlstest.ECDSA, tlstest.MLDSA65)
	state := func(chain tlstest.Chain) *tls.ConnectionState {
		block, _ := pem.Decode(chain.AnchorPEM)
		anchor, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			t.Fatal(err)
		}
		return &tls.ConnectionState{PeerCertificates: []*x509.Certificate{chain.Leaf}, VerifiedChains: [][]*x509.Certificate{{chain.Leaf, anchor}}}
	}
	for name, tc := range map[string]struct {
		chain    tlstest.Chain
		profile  tlspolicy.Profile
		degraded bool
	}{
		"strict classical chain":             {classical, tlspolicy.ProfileStrict, true},
		"strict ML-DSA leaf, classical root": {classicalRoot, tlspolicy.ProfileStrict, true},
		"strict ML-DSA chain":                {pq, tlspolicy.ProfileStrict, false},
		"compat classical chain":             {classical, tlspolicy.ProfileCompat, false},
	} {
		var warnings strings.Builder
		client := &Client{Entry: TrustEntry{Name: "s", Origin: "https://hikyo.example", TLSMode: TLSModeSystemCA, TLSProfile: TLSProfile(tc.profile)}, warn: &warnings}
		response := &http.Response{TLS: state(tc.chain)}
		client.warnClassicalTrust(response)
		client.warnClassicalTrust(response)
		if got := strings.Count(warnings.String(), "warning: degraded"); (got == 1) != tc.degraded || got > 1 {
			t.Errorf("%s: warnings = %q", name, warnings.String())
		}
	}
}

// An explicit --ca-file that names nothing confirms nothing, so it is refused.
func TestEmptyCAFileIsRefused(t *testing.T) {
	pq := tlstest.NewChain(t, tlstest.MLDSA65, tlstest.MLDSA65)
	ios, state := pqTrustIO(t)
	if err := state.Trust().Put(TrustEntry{Name: "e", Origin: "https://hikyo.example", TLSMode: TLSModePQCA, CAPEM: string(pq.AnchorPEM)}); err != nil {
		t.Fatal(err)
	}
	empty := filepath.Join(t.TempDir(), "empty.pem")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := establishWithTLSMode(ios, state, "e", "", "", "", TLSModePQCA, "", empty); err == nil {
		t.Fatal("an empty CA file confirmed established trust")
	}
	if code := Run(t.Context(), ios, []string{"context", "create", "c", "--instance", "e", "--ca-file="}); code != ExitRefused {
		t.Fatalf("empty --ca-file flag: exit = %d", code)
	}
}
