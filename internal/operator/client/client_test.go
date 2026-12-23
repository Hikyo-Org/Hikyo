package client

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/api/apigen"
)

func TestFetchReleasesPerReconcileConnections(t *testing.T) {
	closed := make(chan struct{}, 1)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"current":true,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[]}`))
	}))
	srv.Config.ConnState = func(_ net.Conn, state http.ConnState) {
		if state == http.StateClosed {
			select {
			case closed <- struct{}{}:
			default:
			}
		}
	}
	srv.StartTLS()
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "operator-floor-test")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := c.Fetch(t.Context(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "test"}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-closed:
	case <-time.After(time.Second):
		t.Fatal("completed reconcile retained its private idle TLS connection")
	}
}

// caPEM PEM-encodes a TLS test server's self-signed certificate so the client
// can be pointed at it with an explicit CA bundle (the instance-caBundle path).
func caPEM(t *testing.T, srv *httptest.Server) []byte {
	t.Helper()
	cert := srv.Certificate()
	if cert == nil {
		t.Fatal("test server has no certificate")
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
}

func TestFetchDecodesAndSendsParams(t *testing.T) {
	var gotAuth, gotUA, gotQuery, gotPath string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		gotUA = r.Header.Get("User-Agent")
		gotQuery = r.URL.RawQuery
		gotPath = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		// Include an unknown additive member to prove lenient decoding.
		_, _ = w.Write([]byte(`{
			"current": false,
			"cursor": "v1:abc",
			"change_token": "v1:tok",
			"schema_revision": 7,
			"pin_expired": false,
			"credential_expires_at": "2026-09-01T00:00:00Z",
			"keys": [
				{"name":"API_KEY","classification":"secret","presence":"set","value":"s3cr3t"},
				{"name":"LOG_LEVEL","classification":"config","presence":"set","value":"info"},
				{"name":"DB_PASSWORD","classification":"secret","presence":"set"}
			],
			"some_future_field": {"nested": true}
		}`))
	}))
	defer srv.Close()

	c, err := NewClient(srv.URL, caPEM(t, srv), "hikyo-operator/test")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	resp, outcome, err := c.Fetch(context.Background(), FetchRequest{
		Org: "o", Project: "p", Environment: "prod",
		Cursor: "v1:prev", Projection: "config-only",
		AcknowledgedKeys: []string{"PATH", "LD_PRELOAD"},
		Bearer:           "tok-123",
	})
	if err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if outcome != OutcomeOK {
		t.Fatalf("outcome = %v, want OutcomeOK", outcome)
	}
	if gotAuth != "Bearer tok-123" {
		t.Errorf("Authorization = %q", gotAuth)
	}
	if gotUA != "hikyo-operator/test" {
		t.Errorf("User-Agent = %q", gotUA)
	}
	if gotPath != "/api/v1/orgs/o/projects/p/environments/prod/delivery" {
		t.Errorf("path = %q", gotPath)
	}
	for _, want := range []string{"cursor=v1%3Aprev", "projection=config-only", "acknowledged_keys=PATH%2CLD_PRELOAD", "omit_snapshot_receipts=true"} {
		if !strings.Contains(gotQuery, want) {
			t.Errorf("query %q missing %q", gotQuery, want)
		}
	}
	if resp.Cursor != "v1:abc" || resp.ChangeToken != "v1:tok" || resp.SchemaRevision != 7 {
		t.Errorf("scalar fields wrong: %+v", resp)
	}
	if resp.CredentialExpiresAt == nil {
		t.Error("credential_expires_at not decoded")
	}
	if len(resp.Keys) != 3 {
		t.Fatalf("keys = %d, want 3", len(resp.Keys))
	}
	// Presence-only key must have a nil Value; delivered ones non-nil.
	if resp.Keys[0].Value == nil || *resp.Keys[0].Value != "s3cr3t" {
		t.Errorf("API_KEY value = %v", resp.Keys[0].Value)
	}
	if resp.Keys[2].Value != nil {
		t.Errorf("DB_PASSWORD should be presence-only (nil value), got %v", *resp.Keys[2].Value)
	}
}

func TestFetchInvalid200IsFetchFailed(t *testing.T) {
	// A 200 that is not a valid delivery must be retained (FetchFailed), never
	// treated as an authoritative empty delivery that drops managed data.
	cases := []struct {
		name string
		body string
	}{
		{"empty object missing required members", `{}`},
		{"missing keys member", `{"current":false,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false}`},
		{"current true but keys present", `{"current":true,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[{"name":"A","classification":"config","presence":"set","value":"v"}]}`},
		{"key missing classification", `{"current":false,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[{"name":"A","presence":"set"}]}`},
		{"invalid classification enum", `{"current":false,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[{"name":"A","classification":"public","presence":"set"}]}`},
		{"invalid presence enum", `{"current":false,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[{"name":"A","classification":"config","presence":"maybe"}]}`},
		{"malformed json", `{not-json`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()
			c, err := NewClient(srv.URL, caPEM(t, srv), "ua")
			if err != nil {
				t.Fatalf("NewClient: %v", err)
			}
			resp, outcome, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"})
			if outcome != OutcomeFetchFailed {
				t.Fatalf("invalid 200 outcome = %v, want OutcomeFetchFailed", outcome)
			}
			if resp != nil || err == nil {
				t.Fatalf("invalid 200 should return nil resp and an error; resp=%v err=%v", resp, err)
			}
		})
	}
}

func TestFetchOmitsEmptyAcknowledgedKeys(t *testing.T) {
	// The contract's acknowledged_keys array parameter forbids an empty value
	// ("empty value is not allowed"), so an empty list is encoded by OMITTING the
	// parameter — sending `acknowledged_keys=` is a 400 at the server's request
	// validator. A non-empty list is sent comma-joined.
	var gotQuery string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.RawQuery
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"current":true,"cursor":"c","change_token":"t","schema_revision":1,"pin_expired":false,"keys":[]}`))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "ua")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}

	// Empty list → parameter absent entirely.
	if _, _, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if strings.Contains(gotQuery, "acknowledged_keys") {
		t.Fatalf("empty acknowledged_keys must be omitted; query was %q", gotQuery)
	}

	// Non-empty list → sent comma-joined.
	if _, _, err := c.Fetch(context.Background(), FetchRequest{
		Org: "o", Project: "p", Environment: "e", Bearer: "t",
		AcknowledgedKeys: []string{"PATH", "LD_PRELOAD"},
	}); err != nil {
		t.Fatalf("Fetch: %v", err)
	}
	if !strings.Contains(gotQuery, "acknowledged_keys=PATH%2CLD_PRELOAD") {
		t.Fatalf("non-empty acknowledged_keys not sent comma-joined; query was %q", gotQuery)
	}
}

func TestFetchStatusMapping(t *testing.T) {
	cases := []struct {
		status int
		want   Outcome
	}{
		{http.StatusNotFound, OutcomeScrub},
		{http.StatusConflict, OutcomeNotMaterialized},
		{http.StatusUnauthorized, OutcomeFetchFailed},
		{http.StatusTooManyRequests, OutcomeFetchFailed},
		{http.StatusInternalServerError, OutcomeFetchFailed},
		{http.StatusBadGateway, OutcomeFetchFailed},
		{http.StatusTeapot, OutcomeFetchFailed}, // unrecognized → fail-safe retain
	}
	for _, tc := range cases {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if tc.status == http.StatusNotFound {
				w.Header().Set("X-Hikyo-Delivery-Refusal", "v1")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(`{"error":{"code":"not_found"}}`))
				return
			}
			w.WriteHeader(tc.status)
		}))
		c, err := NewClient(srv.URL, caPEM(t, srv), "hikyo-operator/test")
		if err != nil {
			srv.Close()
			t.Fatalf("NewClient: %v", err)
		}
		resp, outcome, err := c.Fetch(context.Background(), FetchRequest{
			Org: "o", Project: "p", Environment: "e", Bearer: "t",
		})
		srv.Close()
		if outcome != tc.want {
			t.Errorf("status %d: outcome = %v, want %v", tc.status, outcome, tc.want)
		}
		if resp != nil {
			t.Errorf("status %d: response should be nil on non-OK", tc.status)
		}
		if err == nil {
			t.Errorf("status %d: expected a descriptive error", tc.status)
		}
	}
}

func TestUnmarkedJSON404RetainsDeliveredData(t *testing.T) {
	for _, marker := range []string{"", "v2", "v1, v1"} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			if marker != "" {
				w.Header().Set("X-Hikyo-Delivery-Refusal", marker)
			}
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":{"code":"not_found","message":"not found"}}`))
		}))
		c, err := NewClient(srv.URL, caPEM(t, srv), "hikyo-operator/test")
		if err != nil {
			t.Fatal(err)
		}
		_, outcome, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"})
		srv.Close()
		if outcome != OutcomeFetchFailed || err == nil {
			t.Fatalf("marker %q outcome = %v, error %v", marker, outcome, err)
		}
	}
}

func TestNewClientRefusesHTTP(t *testing.T) {
	if _, err := NewClient("http://example.test", nil, "ua"); err == nil {
		t.Fatal("expected refusal of a non-https instance url")
	}
}

func TestNewClientRequiresCanonicalOrigin(t *testing.T) {
	for _, raw := range []string{
		"https://user@example.test",
		"https://example.test/api",
		"https://example.test?tenant=x",
		"https://example.test#fragment",
		"https://EXAMPLE.test",
	} {
		if _, err := NewClient(raw, nil, "ua"); err == nil {
			t.Fatalf("NewClient(%q) accepted a non-canonical origin", raw)
		}
	}
}

func TestFetchGeneric404RetainsDeliveredData(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte("default backend"))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "hikyo-operator/test")
	if err != nil {
		t.Fatal(err)
	}
	_, outcome, err := c.Fetch(t.Context(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"})
	if err == nil || outcome != OutcomeFetchFailed {
		t.Fatalf("generic 404 = %v, %v, want fetch failure", outcome, err)
	}
}

func TestFetchRefusesRedirect(t *testing.T) {
	// A server that 302s elsewhere must never see the operator follow it with the
	// credential attached.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Redirect(w, &http.Request{}, "https://evil.test/steal", http.StatusFound)
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "ua")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	_, outcome, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"})
	if err == nil {
		t.Fatal("expected a redirect refusal")
	}
	if outcome != OutcomeFetchFailed {
		t.Errorf("redirect refusal outcome = %v, want OutcomeFetchFailed (retain)", outcome)
	}
	if !strings.Contains(err.Error(), "redirect") {
		t.Errorf("error %q should mention the redirect refusal", err)
	}
}

func TestFetchRefusesWithoutBearer(t *testing.T) {
	c, err := NewClient("https://example.test", nil, "ua")
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	if _, _, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e"}); err == nil {
		t.Fatal("expected refusal to fetch without a credential")
	}
}

func TestCapabilitiesRequireTheMember(t *testing.T) {
	body := `{"server_version":"1.0.0","api_revision":5,"protocol_capabilities":["delivery-target-report/1"]}`
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/meta" || r.Header.Get("Authorization") != "" {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "test")
	if err != nil {
		t.Fatal(err)
	}
	caps, err := c.Capabilities(t.Context())
	if err != nil || len(caps) != 1 || caps[0] != "delivery-target-report/1" {
		t.Fatalf("capabilities = %v, %v", caps, err)
	}
	body = `{"server_version":"1.0.0","api_revision":5}`
	if _, err := c.Capabilities(t.Context()); err == nil {
		t.Fatal("a meta response without protocol_capabilities must not read as an empty set")
	}
}

func TestReportPostsUnderTheBearer(t *testing.T) {
	var gotAuth, gotPath, gotType string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth, gotPath, gotType = r.Header.Get("Authorization"), r.URL.Path, r.Header.Get("Content-Type")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()
	c, err := NewClient(srv.URL, caPEM(t, srv), "test")
	if err != nil {
		t.Fatal(err)
	}
	status, err := c.Report(t.Context(), "o", "p", "e", "tok", apigen.DeliveryTargetReportRequest{})
	if err != nil || status != http.StatusNotFound {
		t.Fatalf("report = %d, %v", status, err)
	}
	if gotAuth != "Bearer tok" || gotPath != "/api/v1/orgs/o/projects/p/environments/e/delivery-targets" || gotType != "application/json" {
		t.Fatalf("request = %q %q %q", gotAuth, gotPath, gotType)
	}
	if _, err := c.Tombstone(t.Context(), "o", "p", "e", "", apigen.DeliveryTargetTombstoneRequest{}); err == nil {
		t.Fatal("a tombstone without a credential must be refused")
	}
}

// A rejected credential and an untrusted certificate stay OutcomeFetchFailed
// (retain, backoff), carry their typed error for the reconciler's distinct
// reasons, and name their remedy in the message.
func TestFetchFailureMessagesNameTheRemedy(t *testing.T) {
	unauthorized := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) }))
	defer unauthorized.Close()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "unrelated CA"}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	unrelatedCA := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for _, tc := range []struct {
		name   string
		server *httptest.Server
		ca     []byte
		want   string
		is     error
		isNot  error
	}{
		{"401", unauthorized, caPEM(t, unauthorized), "the server rejected the credential", ErrUnauthorized, ErrUntrusted},
		{"wrong CA", unauthorized, unrelatedCA, "spec.caBundle", ErrUntrusted, ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewClient(tc.server.URL, tc.ca, "ua")
			if err != nil {
				t.Fatal(err)
			}
			_, outcome, err := c.Fetch(context.Background(), FetchRequest{Org: "o", Project: "p", Environment: "e", Bearer: "t"})
			if outcome != OutcomeFetchFailed || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("outcome=%v err=%v, want FetchFailed naming %q", outcome, err, tc.want)
			}
			if !errors.Is(err, tc.is) {
				t.Fatalf("err = %v, want it to wrap %v", err, tc.is)
			}
			if errors.Is(err, tc.isNot) {
				t.Fatalf("err = %v must not wrap %v", err, tc.isNot)
			}
		})
	}
}
