package mcpserver

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Hikyo-Org/hikyo/internal/domain"
	"github.com/Hikyo-Org/hikyo/internal/jsonwire"
	"github.com/Hikyo-Org/hikyo/internal/localsocket"
	"github.com/Hikyo-Org/hikyo/internal/operation"
)

type echoInput struct {
	Value string `json:"value" jsonschema:"required"`
}

type echoOutput struct {
	Value string `json:"value"`
}

type fixedAdmission bool

func (a fixedAdmission) AllowDiscovery(string) bool { return bool(a) }

func testContract(t *testing.T, name string) operation.Contract {
	t.Helper()
	contract, err := operation.NewContract("mcp:"+name, "key.list", []string{"read@project"}, []string{operation.ArtifactMachineCredential})
	if err != nil {
		t.Fatal(err)
	}
	return contract
}

func testRegistry(t *testing.T, names ...string) (*Registry, <-chan string) {
	t.Helper()
	registry := NewRegistry()
	seen := make(chan string, 10)
	for _, name := range names {
		name := name
		err := Register(registry, ToolSpec{
			Name: name, Description: "Read one test value.",
			ServiceOperation: "service.Keys.List", Contract: testContract(t, name),
			AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
		}, func(ctx context.Context, bearer Bearer, input echoInput) (echoOutput, error) {
			contract, ok := operation.FromContext(ctx)
			if !ok || contract.ID != "mcp:"+name {
				return echoOutput{}, errors.New("operation contract missing")
			}
			seen <- bearer.raw()
			return echoOutput{Value: input.Value}, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	return registry, seen
}

func modernBody(id int, method, name, arguments string) []byte {
	params := `{"_meta":{"io.modelcontextprotocol/protocolVersion":"` + ProtocolVersion + `","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}}`
	if method == "tools/call" {
		params = `{"name":` + strconvQuote(name) + `,"arguments":` + arguments + `,"_meta":{"io.modelcontextprotocol/protocolVersion":"` + ProtocolVersion + `","io.modelcontextprotocol/clientCapabilities":{},"io.modelcontextprotocol/clientInfo":{"name":"test","version":"1"}}}`
	}
	return []byte(`{"jsonrpc":"2.0","id":` + strconvItoa(id) + `,"method":` + strconvQuote(method) + `,"params":` + params + `}`)
}

func strconvQuote(value string) string {
	b, _ := json.Marshal(value, jsonwire.Stable)
	return string(b)
}

func strconvItoa(value int) string { return strconv.FormatInt(int64(value), 10) }

func request(method, target, rpcMethod, name string, body []byte) *http.Request {
	req := httptest.NewRequest(method, target, bytes.NewReader(body))
	req.Host = "hikyo.example.com"
	if method == http.MethodPost {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
		req.Header.Set("Mcp-Protocol-Version", ProtocolVersion)
		req.Header.Set("Mcp-Method", rpcMethod)
		if name != "" {
			req.Header.Set("Mcp-Name", name)
		}
	}
	return req
}

// testSealer is a keyed cursor sealer for tests. It uses SHA-256 (unrestricted
// by the crypto chokepoint) rather than HMAC, which is confined to
// internal/crypto; production injects crypto.MCPCursorSealer. It is enough to
// exercise round-trips and tamper rejection.
type testSealer struct{ key string }

func (s testSealer) Seal(_ context.Context, payload []byte) (string, error) {
	sum := sha256.Sum256(append([]byte(s.key), payload...))
	return base64.RawURLEncoding.EncodeToString(append(slices.Clone(payload), sum[:]...)), nil
}

func (s testSealer) Open(_ context.Context, token string) ([]byte, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(raw) < sha256.Size {
		return nil, errors.New("mcpserver: invalid test cursor")
	}
	payload := raw[:len(raw)-sha256.Size]
	presented := raw[len(raw)-sha256.Size:]
	sum := sha256.Sum256(append([]byte(s.key), payload...))
	if subtle.ConstantTimeCompare(presented, sum[:]) != 1 {
		return nil, errors.New("mcpserver: invalid test cursor")
	}
	return payload, nil
}

// testCursorSealer authenticates pagination cursors in tests.
var testCursorSealer = testSealer{key: "mcp-test-cursor-key"}

func testHandler(t *testing.T, registry *Registry) http.Handler {
	t.Helper()
	h, err := New(Options{
		Registry:       registry,
		ExternalOrigin: "https://hikyo.example.com",
		AllowedOrigins: []string{"https://assistant.example.com"},
		Version:        "v-test",
		CursorSealer:   testCursorSealer,
	})
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func serve(t *testing.T, h http.Handler, req *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func decodeResponse(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("response is not JSON: %v: %q", err, rec.Body.String())
	}
	return body
}

func TestStatelessDiscoveryUsesOnlyPinnedProtocolAndCapabilities(t *testing.T) {
	registry, _ := testRegistry(t, "zeta", "alpha")
	h := testHandler(t, registry)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", modernBody(1, "server/discover", "", ""))
	// Static metadata never resolves or validates a presented bearer.
	req.Header.Add("Authorization", "Bearer ignored-one")
	req.Header.Add("Authorization", "Bearer ignored-two")
	rec := serve(t, h, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %q", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Mcp-Session-Id") != "" {
		t.Fatal("stateless discovery emitted a session id")
	}
	body := decodeResponse(t, rec)
	result := body["result"].(map[string]any)
	versions := result["supportedVersions"].([]any)
	if len(versions) != 1 || versions[0] != ProtocolVersion {
		t.Fatalf("supportedVersions = %v", versions)
	}
	capabilities := result["capabilities"].(map[string]any)
	if len(capabilities) != 1 || capabilities["tools"] == nil {
		t.Fatalf("capabilities = %v", capabilities)
	}
}

func TestAdapterPreservesOpaqueJSONRPCID(t *testing.T) {
	registry, seen := testRegistry(t, "echo")
	h := testHandler(t, registry)
	body := bytes.Replace(modernBody(1, "server/discover", "", ""), []byte(`"id":1`), []byte(`"id":9007199254740993`), 1)
	rec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", body))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":9007199254740993`) {
		t.Fatalf("discovery id = %d %q", rec.Code, rec.Body.String())
	}

	body = bytes.Replace(modernBody(1, "tools/call", "echo", `{"value":"ok"}`), []byte(`"id":1`), []byte(`"id":9007199254740993`), 1)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", body)
	req.Header.Set("Authorization", "Bearer token")
	rec = serve(t, h, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"id":9007199254740993`) {
		t.Fatalf("tool id = %d %q", rec.Code, rec.Body.String())
	}
	<-seen
}

func TestClosedToolCatalogIsDeterministicAndCallable(t *testing.T) {
	registry, seen := testRegistry(t, "zeta", "alpha")
	h := testHandler(t, registry)

	list := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", modernBody(1, "tools/list", "", "")))
	if list.Code != http.StatusOK {
		t.Fatalf("list status = %d: %q", list.Code, list.Body.String())
	}
	result := decodeResponse(t, list)["result"].(map[string]any)
	tools := result["tools"].([]any)
	var names []string
	for _, item := range tools {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if !slices.Equal(names, []string{"alpha", "zeta"}) {
		t.Fatalf("catalog order = %v", names)
	}

	call := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "alpha", modernBody(2, "tools/call", "alpha", `{"value":"ok"}`))
	call.Header.Set("Authorization", "Bearer raw-service-account-token")
	rec := serve(t, h, call)
	if rec.Code != http.StatusOK {
		t.Fatalf("call status = %d: %q", rec.Code, rec.Body.String())
	}
	select {
	case got := <-seen:
		if got != "raw-service-account-token" {
			t.Fatalf("bearer = %q", got)
		}
	default:
		t.Fatal("registered operation was not called")
	}
	if strings.Contains(rec.Body.String(), "raw-service-account-token") {
		t.Fatal("bearer leaked into response")
	}
	structured := decodeResponse(t, rec)["result"].(map[string]any)["structuredContent"].(map[string]any)
	if structured["value"] != "ok" {
		t.Fatalf("structuredContent = %v", structured)
	}

	unknown := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "missing", modernBody(3, "tools/call", "missing", `{}`))
	unknown.Header.Set("Authorization", "Bearer raw-service-account-token")
	unknownRec := serve(t, h, unknown)
	if unknownRec.Code != http.StatusBadRequest || !strings.Contains(unknownRec.Body.String(), `"code":-32602`) || !strings.Contains(unknownRec.Body.String(), "unknown tool") {
		t.Fatalf("unknown tool = %d %q", unknownRec.Code, unknownRec.Body.String())
	}
}

func TestTransportSecurityAndBounds(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	validBody := modernBody(1, "server/discover", "", "")

	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		rec := serve(t, h, request(method, "https://hikyo.example.com/mcp", "", "", nil))
		if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
			t.Errorf("%s = %d Allow %q", method, rec.Code, rec.Header().Get("Allow"))
		}
	}

	badHost := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", validBody)
	badHost.Host = "attacker.example.com"
	if rec := serve(t, h, badHost); rec.Code != http.StatusForbidden {
		t.Errorf("bad Host status = %d", rec.Code)
	}
	badOrigin := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", validBody)
	badOrigin.Header.Set("Origin", "https://attacker.example.com")
	if rec := serve(t, h, badOrigin); rec.Code != http.StatusForbidden || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("bad Origin = %d CORS %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}
	allowedOrigin := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", validBody)
	allowedOrigin.Header.Set("Origin", "https://assistant.example.com")
	if rec := serve(t, h, allowedOrigin); rec.Code != http.StatusOK || rec.Header().Get("Access-Control-Allow-Origin") != "" {
		t.Errorf("allowed Origin = %d CORS %q", rec.Code, rec.Header().Get("Access-Control-Allow-Origin"))
	}

	badType := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", validBody)
	badType.Header.Set("Content-Type", "text/plain")
	if rec := serve(t, h, badType); rec.Code != http.StatusUnsupportedMediaType {
		t.Errorf("content type status = %d", rec.Code)
	}
	badAccept := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", validBody)
	badAccept.Header.Set("Accept", "application/json")
	if rec := serve(t, h, badAccept); rec.Code != http.StatusBadRequest {
		t.Errorf("Accept status = %d", rec.Code)
	}
	over := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", bytes.Repeat([]byte("x"), MaxRequestBytes+1))
	if rec := serve(t, h, over); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("oversize status = %d", rec.Code)
	}
}

func TestTrustedProxyAuthorityIsExact(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	_, proxyNet, err := net.ParseCIDR("10.0.0.0/8")
	if err != nil {
		t.Fatal(err)
	}
	_, linkLocal, err := net.ParseCIDR("fe80::/10")
	if err != nil {
		t.Fatal(err)
	}
	h, err := New(Options{
		Registry: registry, ExternalOrigin: "https://hikyo.example.com",
		TrustedProxies: []*net.IPNet{proxyNet, linkLocal}, Version: "v-test", CursorSealer: testCursorSealer,
	})
	if err != nil {
		t.Fatal(err)
	}
	valid := request(http.MethodPost, "https://internal/mcp", "server/discover", "", modernBody(1, "server/discover", "", ""))
	valid.Host = "internal:8080"
	valid.RemoteAddr = "10.0.0.2:1234"
	valid.Header.Set("X-Forwarded-Host", "hikyo.example.com")
	valid.Header.Set("X-Forwarded-Proto", "https")
	if rec := serve(t, h, valid); rec.Code != http.StatusOK {
		t.Fatalf("trusted authority = %d %q", rec.Code, rec.Body.String())
	}
	// A link-local proxy is the same proxy with its zone.
	zoned := valid.Clone(valid.Context())
	zoned.Body = io.NopCloser(bytes.NewReader(modernBody(1, "server/discover", "", "")))
	zoned.RemoteAddr = "[fe80::1%eth0]:1234"
	if rec := serve(t, h, zoned); rec.Code != http.StatusOK {
		t.Fatalf("zoned proxy authority = %d %q", rec.Code, rec.Body.String())
	}

	for _, mutate := range []func(*http.Request){
		func(r *http.Request) { r.Header.Set("X-Forwarded-Host", "attacker.example.com") },
		func(r *http.Request) { r.Header.Add("X-Forwarded-Host", "hikyo.example.com") },
		func(r *http.Request) { r.Header.Del("X-Forwarded-Host") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "http") },
		func(r *http.Request) { r.Header.Set("X-Forwarded-Proto", "https,http") },
		func(r *http.Request) { r.Header.Del("X-Forwarded-Proto") },
	} {
		req := valid.Clone(valid.Context())
		req.Body = io.NopCloser(bytes.NewReader(modernBody(1, "server/discover", "", "")))
		mutate(req)
		if rec := serve(t, h, req); rec.Code != http.StatusForbidden {
			t.Fatalf("ambiguous forwarded authority = %d %q", rec.Code, rec.Body.String())
		}
	}

	untrusted := valid.Clone(valid.Context())
	untrusted.Body = io.NopCloser(bytes.NewReader(modernBody(1, "server/discover", "", "")))
	untrusted.RemoteAddr = "192.0.2.1:1234"
	if rec := serve(t, h, untrusted); rec.Code != http.StatusForbidden {
		t.Fatalf("untrusted forwarded authority = %d", rec.Code)
	}
}

func TestHandlerConfigurationRejectsNonCanonicalOrigins(t *testing.T) {
	for _, options := range []Options{
		{ExternalOrigin: "https://user@hikyo.example.com"},
		{ExternalOrigin: "ftp://hikyo.example.com"},
		{ExternalOrigin: "https://hikyo.example.com/path"},
		{ExternalOrigin: "https://hikyo.example.com", AllowedOrigins: []string{"*"}},
		{ExternalOrigin: "https://hikyo.example.com", AllowedOrigins: []string{"https://assistant.example.com/path"}},
	} {
		if _, err := New(options); err == nil {
			t.Fatalf("invalid options accepted: %#v", options)
		}
	}
}

func TestProtocolMirrorHeadersAreRequiredAndExact(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	base := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", modernBody(1, "server/discover", "", ""))

	cases := []struct {
		name   string
		mutate func(*http.Request)
	}{
		{name: "missing version", mutate: func(r *http.Request) { r.Header.Del("Mcp-Protocol-Version") }},
		{name: "missing method", mutate: func(r *http.Request) { r.Header.Del("Mcp-Method") }},
		{name: "mismatched method", mutate: func(r *http.Request) { r.Header.Set("Mcp-Method", "tools/list") }},
		{name: "ambiguous method", mutate: func(r *http.Request) { r.Header.Add("Mcp-Method", "server/discover") }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := base.Clone(base.Context())
			req.Body = io.NopCloser(bytes.NewReader(modernBody(1, "server/discover", "", "")))
			tc.mutate(req)
			rec := serve(t, h, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) {
				t.Fatalf("response = %d %q", rec.Code, rec.Body.String())
			}
		})
	}

	call := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "wrong", modernBody(2, "tools/call", "echo", `{"value":"ok"}`))
	call.Header.Set("Authorization", "Bearer token")
	if rec := serve(t, h, call); rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) {
		t.Fatalf("mismatched name = %d %q", rec.Code, rec.Body.String())
	}

	session := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", modernBody(3, "server/discover", "", ""))
	session.Header.Set("Mcp-Session-Id", "attacker-state")
	if rec := serve(t, h, session); rec.Code != http.StatusBadRequest || rec.Header().Get("Mcp-Session-Id") != "" {
		t.Fatalf("session header = %d response session %q", rec.Code, rec.Header().Get("Mcp-Session-Id"))
	}
}

func TestMissingModernRequestMetadataUsesInvalidParams(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	for _, body := range [][]byte{
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{}}`),
		[]byte(`{"jsonrpc":"2.0","id":1,"method":"server/discover","params":{"_meta":{"io.modelcontextprotocol/clientCapabilities":{}}}}`),
	} {
		req := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", body)
		rec := serve(t, h, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32602`) {
			t.Fatalf("missing metadata = %d %q", rec.Code, rec.Body.String())
		}
	}
}

func TestDiscoveryAdmissionAndToolConcurrencyAreBounded(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h, err := New(Options{
		Registry: registry, ExternalOrigin: "https://hikyo.example.com",
		Admission: fixedAdmission(false), Version: "v-test", MaxConcurrent: 1, CursorSealer: testCursorSealer,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{"server/discover", "tools/list"} {
		rec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", method, "", modernBody(1, method, "", "")))
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("%s admission = %d Retry-After %q", method, rec.Code, rec.Header().Get("Retry-After"))
		}
	}

	blocking := NewRegistry()
	started := make(chan struct{})
	release := make(chan struct{})
	if err := Register(blocking, ToolSpec{
		Name: "wait", Description: "Wait for release.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "wait"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) {
		close(started)
		<-release
		return echoOutput{Value: "ok"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h, err = New(Options{Registry: blocking, ExternalOrigin: "https://hikyo.example.com", Version: "v-test", MaxConcurrent: 1, CursorSealer: testCursorSealer})
	if err != nil {
		t.Fatal(err)
	}
	first := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "wait", modernBody(2, "tools/call", "wait", `{"value":"x"}`))
	first.Header.Set("Authorization", "Bearer token")
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, first)
		firstDone <- rec
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("first operation did not start")
	}
	second := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "wait", modernBody(3, "tools/call", "wait", `{"value":"x"}`))
	second.Header.Set("Authorization", "Bearer token")
	if rec := serve(t, h, second); rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Fatalf("concurrent call = %d Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
	}
	close(release)
	select {
	case rec := <-firstDone:
		if rec.Code != http.StatusOK {
			t.Fatalf("first response = %d %q", rec.Code, rec.Body.String())
		}
	case <-time.After(time.Second):
		t.Fatal("first operation did not return")
	}
}

func TestToolDeadlineAndAuthorizationHeaderAreBounded(t *testing.T) {
	registry := NewRegistry()
	remaining := make(chan time.Duration, 1)
	called := make(chan struct{}, 1)
	if err := Register(registry, ToolSpec{
		Name: "deadline", Description: "Report deadline.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "deadline"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(ctx context.Context, _ Bearer, _ echoInput) (echoOutput, error) {
		called <- struct{}{}
		deadline, ok := ctx.Deadline()
		if !ok {
			return echoOutput{}, errors.New("missing deadline")
		}
		remaining <- time.Until(deadline)
		return echoOutput{Value: "ok"}, nil
	}); err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)

	missing := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "deadline", modernBody(1, "tools/call", "deadline", `{"value":"x"}`))
	if rec := serve(t, h, missing); rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" {
		t.Fatalf("missing bearer = %d challenge %q", rec.Code, rec.Header().Get("WWW-Authenticate"))
	}
	select {
	case <-called:
		t.Fatal("missing bearer reached operation")
	default:
	}

	duplicate := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "deadline", modernBody(2, "tools/call", "deadline", `{"value":"x"}`))
	duplicate.Header.Add("Authorization", "Bearer one")
	duplicate.Header.Add("Authorization", "Bearer two")
	if rec := serve(t, h, duplicate); rec.Code != http.StatusUnauthorized {
		t.Fatalf("duplicate bearer = %d", rec.Code)
	}

	valid := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "deadline", modernBody(3, "tools/call", "deadline", `{"value":"x"}`))
	valid.Header.Set("Authorization", "Bearer token")
	if rec := serve(t, h, valid); rec.Code != http.StatusOK {
		t.Fatalf("valid call = %d %q", rec.Code, rec.Body.String())
	}
	select {
	case got := <-remaining:
		if got <= 29*time.Second || got > ToolExecutionTimeout {
			t.Fatalf("deadline remaining = %s", got)
		}
	case <-time.After(time.Second):
		t.Fatal("operation did not report deadline")
	}
}

func TestValidatedStaticNotificationReturns202WithoutBody(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	for _, method := range []string{"server/discover", "tools/list"} {
		body := bytes.Replace(modernBody(1, method, "", ""), []byte(`"id":1,`), nil, 1)
		rec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", method, "", body))
		if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
			t.Fatalf("%s notification = %d %q", method, rec.Code, rec.Body.String())
		}
	}

	malformed := bytes.Replace(modernBody(1, "tools/list", "", ""), []byte(`"id":1,`), nil, 1)
	malformed = bytes.Replace(malformed, []byte(`"params":{`), []byte(`"params":{"cursor":123,`), 1)
	rec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", malformed))
	if rec.Code == http.StatusAccepted || strings.Contains(rec.Body.String(), `"id":0`) {
		t.Fatalf("notification = %d %q", rec.Code, rec.Body.String())
	}

	largeRegistry := NewRegistry()
	if err := Register(largeRegistry, ToolSpec{
		Name: "large", Description: strings.Repeat("x", MaxStaticResponseBytes), ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "large"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) { return echoOutput{}, nil }); err != nil {
		t.Fatal(err)
	}
	largeHandler := testHandler(t, largeRegistry)
	largeBody := bytes.Replace(modernBody(1, "tools/list", "", ""), []byte(`"id":1,`), nil, 1)
	rec = serve(t, largeHandler, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", largeBody))
	if rec.Code != http.StatusInternalServerError || rec.Body.Len() > 256 {
		t.Fatalf("oversized notification = %d bytes=%d", rec.Code, rec.Body.Len())
	}
}

func TestLegacyAndUnregisteredMethodsAreExplicitlyRefused(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)

	legacy := modernBody(1, "server/discover", "", "")
	legacy = bytes.ReplaceAll(legacy, []byte(ProtocolVersion), []byte("2025-11-25"))
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "server/discover", "", legacy)
	req.Header.Set("Mcp-Protocol-Version", "2025-11-25")
	rec := serve(t, h, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32022`) || !strings.Contains(rec.Body.String(), ProtocolVersion) {
		t.Fatalf("legacy response = %d %q", rec.Code, rec.Body.String())
	}

	unknownBody := modernBody(2, "resources/list", "", "")
	unknown := request(http.MethodPost, "https://hikyo.example.com/mcp", "resources/list", "", unknownBody)
	unknownRec := serve(t, h, unknown)
	if unknownRec.Code != http.StatusNotFound || !strings.Contains(unknownRec.Body.String(), `"code":-32601`) {
		t.Fatalf("unregistered method = %d %q", unknownRec.Code, unknownRec.Body.String())
	}
}

func TestMalformedJSONRPCPrecedesUnknownMethodPolicy(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	validUnknown := modernBody(1, "resources/list", "", "")
	for _, body := range [][]byte{
		bytes.Replace(validUnknown, []byte(`"jsonrpc":"2.0"`), []byte(`"jsonrpc":"1.0"`), 1),
		bytes.Replace(validUnknown, []byte(`"jsonrpc":"2.0",`), nil, 1),
	} {
		req := request(http.MethodPost, "https://hikyo.example.com/mcp", "resources/list", "", body)
		rec := serve(t, h, req)
		if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), `"code":-32601`) {
			t.Fatalf("malformed unknown method = %d %q", rec.Code, rec.Body.String())
		}
	}
}

func TestLegacyFallbacksAreRejectedBeforeSDKDispatch(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)

	missingMetadata := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", missingMetadata)
	rec := serve(t, h, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32602`) {
		t.Fatalf("missing metadata = %d %q", rec.Code, rec.Body.String())
	}

	batch := []byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}},{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}]`)
	req = request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", batch)
	rec = serve(t, h, req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32600`) {
		t.Fatalf("batch = %d %q", rec.Code, rec.Body.String())
	}
}

func TestMediaVariantsCannotBypassDiscoveryAdmission(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h, err := New(Options{
		Registry: registry, ExternalOrigin: "https://hikyo.example.com",
		Admission: fixedAdmission(false), Version: "v-test", CursorSealer: testCursorSealer,
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, accept := range []string{"*/*", "Application/JSON, Text/Event-Stream"} {
		t.Run(accept, func(t *testing.T) {
			req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", modernBody(1, "tools/list", "", ""))
			req.Header.Set("Content-Type", "Application/JSON; charset=utf-8")
			req.Header.Set("Accept", accept)
			rec := serve(t, h, req)
			if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" || rec.Header().Get("Mcp-Session-Id") != "" {
				t.Fatalf("normalized discovery = %d headers %v body %q", rec.Code, rec.Header(), rec.Body.String())
			}
			for _, body := range []string{
				`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`,
				`[{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}]`,
			} {
				req = request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", []byte(body))
				req.Header.Set("Content-Type", "Application/JSON")
				req.Header.Set("Accept", accept)
				rec = serve(t, h, req)
				if rec.Code != http.StatusBadRequest || strings.Contains(rec.Body.String(), `"tools":`) || rec.Header().Get("Mcp-Session-Id") != "" {
					t.Fatalf("legacy media variant = %d %q", rec.Code, rec.Body.String())
				}
			}
			req = request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", bytes.Repeat([]byte("x"), MaxRequestBytes+1))
			req.Header.Set("Content-Type", "Application/JSON")
			req.Header.Set("Accept", accept)
			if rec := serve(t, h, req); rec.Code != http.StatusRequestEntityTooLarge {
				t.Fatalf("media variant body bound = %d", rec.Code)
			}
		})
	}
}

func TestToolErrorsAreSafeAndExecutionIsBounded(t *testing.T) {
	registry := NewRegistry()
	err := Register(registry, ToolSpec{
		Name: "failure", Description: "Fail safely.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "failure"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) {
		return echoOutput{}, errors.New("database row contains CANARY-SECRET")
	})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "failure", modernBody(1, "tools/call", "failure", `{"value":"x"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := serve(t, h, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), SafeOperationError) || strings.Contains(rec.Body.String(), "CANARY-SECRET") {
		t.Fatalf("safe error response = %d %q", rec.Code, rec.Body.String())
	}
}

func TestAuthenticatedRateLimitUsesUniformHTTPResponse(t *testing.T) {
	registry := NewRegistry()
	err := Register(registry, ToolSpec{
		Name: "limited", Description: "Refuse a limited call.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "limited"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) {
		return echoOutput{}, fmt.Errorf("CANARY-RATE-DETAIL: %w", ErrRateLimited)
	})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "limited", modernBody(1, "tools/call", "limited", `{"value":"x"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := serve(t, h, req)
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") != "60" ||
		strings.Contains(rec.Body.String(), "CANARY-RATE-DETAIL") {
		t.Fatalf("rate response = %d Retry-After %q body %q", rec.Code, rec.Header().Get("Retry-After"), rec.Body.String())
	}
}

func TestUnauthenticatedBearerUsesUniformHTTP401(t *testing.T) {
	registry := NewRegistry()
	err := Register(registry, ToolSpec{
		Name: "unauthenticated", Description: "Refuse an invalid bearer.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "unauthenticated"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(context.Context, Bearer, echoInput) (echoOutput, error) {
		return echoOutput{}, fmt.Errorf("CANARY-AUTH-DETAIL: %w", domain.ErrUnauthenticated)
	})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "unauthenticated", modernBody(1, "tools/call", "unauthenticated", `{"value":"x"}`))
	req.Header.Set("Authorization", "Bearer not-a-live-token")
	rec := serve(t, h, req)
	// The presented artifact is not live. That is the REST disposition for
	// domain.ErrUnauthenticated (HTTP 401, no detail), so an MCP client can
	// surface an authentication problem instead of retrying a tool error.
	if rec.Code != http.StatusUnauthorized || rec.Header().Get("WWW-Authenticate") != "Bearer" ||
		strings.Contains(rec.Body.String(), "CANARY-AUTH-DETAIL") || strings.Contains(rec.Body.String(), "jsonrpc") {
		t.Fatalf("unauthenticated response = %d WWW-Authenticate %q body %q", rec.Code, rec.Header().Get("WWW-Authenticate"), rec.Body.String())
	}
	missing := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "unauthenticated", modernBody(1, "tools/call", "unauthenticated", `{"value":"x"}`))
	missingRec := serve(t, h, missing)
	if missingRec.Code != rec.Code || missingRec.Body.String() != rec.Body.String() ||
		missingRec.Header().Get("WWW-Authenticate") != rec.Header().Get("WWW-Authenticate") {
		t.Fatalf("missing bearer = %d %q, invalid bearer = %d %q: must be identical", missingRec.Code, missingRec.Body.String(), rec.Code, rec.Body.String())
	}
}

func TestToolCallNotificationIsRefusedBeforeBearerHandling(t *testing.T) {
	registry, seen := testRegistry(t, "echo")
	h := testHandler(t, registry)
	body := bytes.Replace(modernBody(1, "tools/call", "echo", `{"value":"x"}`), []byte(`"id":1,`), nil, 1)

	withBearer := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", body)
	withBearer.Header.Set("Authorization", "Bearer not-a-live-token")
	bearerRec := serve(t, h, withBearer)
	missingRec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", body))
	if bearerRec.Code != http.StatusBadRequest || !strings.Contains(bearerRec.Body.String(), `"code":-32600`) ||
		!strings.Contains(bearerRec.Body.String(), `"id":null`) {
		t.Fatalf("tools/call notification = %d %q, want 400 -32600", bearerRec.Code, bearerRec.Body.String())
	}
	if missingRec.Code != bearerRec.Code || missingRec.Body.String() != bearerRec.Body.String() ||
		missingRec.Header().Get("WWW-Authenticate") != "" || bearerRec.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("missing bearer = %d %q, presented bearer = %d %q: must be identical and pre-auth",
			missingRec.Code, missingRec.Body.String(), bearerRec.Code, bearerRec.Body.String())
	}
	select {
	case bearer := <-seen:
		t.Fatalf("tool ran for a notification with bearer %q", bearer)
	default:
	}
}

func TestBase64SentinelMcpNameIsDecodedBeforeComparison(t *testing.T) {
	registry, seen := testRegistry(t, "echo")
	h := testHandler(t, registry)
	encoded := "=?base64?" + base64.StdEncoding.EncodeToString([]byte("echo")) + "?="
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", encoded, modernBody(1, "tools/call", "echo", `{"value":"ok"}`))
	req.Header.Set("Authorization", "Bearer token")
	rec := serve(t, h, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"value":"ok"`) {
		t.Fatalf("encoded Mcp-Name = %d %q", rec.Code, rec.Body.String())
	}
	<-seen

	for _, bad := range []string{
		"=?base64?" + base64.StdEncoding.EncodeToString([]byte("other")) + "?=",
		"=?base64?not*base64?=",
		"=?base64?" + base64.StdEncoding.EncodeToString([]byte("echo")),
	} {
		req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", bad, modernBody(1, "tools/call", "echo", `{"value":"ok"}`))
		req.Header.Set("Authorization", "Bearer token")
		rec := serve(t, h, req)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) {
			t.Fatalf("Mcp-Name %q = %d %q, want 400 -32020", bad, rec.Code, rec.Body.String())
		}
	}
}

// A tool name can itself look like an encoded header. It must be decoded once,
// so the answer is "unknown tool" and never the tool hidden inside the name.
func TestEncodedLookingToolNameIsDecodedOnce(t *testing.T) {
	encode := func(s string) string { return "=?base64?" + base64.StdEncoding.EncodeToString([]byte(s)) + "?=" }
	for _, name := range []string{encode("echo"), encode(encode("echo")), "=?base64?***?="} {
		registry, seen := testRegistry(t, "echo")
		h := testHandler(t, registry)
		modern := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", encode(name), modernBody(1, "tools/call", name, `{"value":"no"}`))
		codex := codexRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":` + strconvQuote(name) + `,"arguments":{"value":"no"}}}`)
		for _, req := range []*http.Request{modern, codex} {
			path := req.URL.Path
			req.Header.Set("Authorization", "Bearer token")
			rec := serve(t, h, req)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32602`) || !strings.Contains(rec.Body.String(), "unknown tool") {
				t.Errorf("%s name %q = %d %q, want 400 -32602 unknown tool", path, name, rec.Code, rec.Body.String())
			}
			if len(seen) != 0 {
				t.Fatalf("%s name %q ran a tool", path, name)
			}
		}
	}
}

func TestEmptyToolNameIsRefusedAfterTheBearerCheck(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	for _, header := range []string{"", "=?base64??="} {
		for bearer, want := range map[string]int{"": http.StatusUnauthorized, "Bearer token": http.StatusBadRequest} {
			req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "", modernBody(1, "tools/call", "", `{}`))
			req.Header.Set("Mcp-Name", header)
			if bearer != "" {
				req.Header.Set("Authorization", bearer)
			}
			rec := serve(t, h, req)
			if rec.Code != want || (want == http.StatusBadRequest && !strings.Contains(rec.Body.String(), `"code":-32020`)) {
				t.Errorf("Mcp-Name %q bearer %q = %d %q, want %d", header, bearer, rec.Code, rec.Body.String(), want)
			}
		}
	}
}

func TestEmptyNameRefusalAppliesOnlyToToolCalls(t *testing.T) {
	registry, seen := testRegistry(t, "echo")
	h := testHandler(t, registry)
	for _, method := range []string{"server/discover", "tools/list"} {
		body := modernBody(1, method, "", "")
		for _, sent := range [][]byte{body, bytes.Replace(body, []byte(`"params":{`), []byte(`"params":{"name":"",`), 1)} {
			rec := serve(t, h, request(http.MethodPost, "https://hikyo.example.com/mcp", method, "", sent))
			if rec.Code != http.StatusOK {
				t.Errorf("%s without a name = %d %q", method, rec.Code, rec.Body.String())
			}
		}
	}
	if rec := serve(t, h, codexRequest(`{"jsonrpc":"2.0","id":1,"method":"tools/list","params":{}}`)); rec.Code != http.StatusOK {
		t.Errorf("codex tools/list = %d %q", rec.Code, rec.Body.String())
	}
	call := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", modernBody(1, "tools/call", "echo", `{"value":"ok"}`))
	call.Header.Set("Authorization", "Bearer token")
	if rec := serve(t, h, call); rec.Code != http.StatusOK {
		t.Errorf("named call = %d %q", rec.Code, rec.Body.String())
	}
	<-seen
}

func TestNotificationStillRequiresMethodHeader(t *testing.T) {
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/list", "", bytes.Replace(modernBody(1, "tools/list", "", ""), []byte(`"id":1,`), nil, 1))
	req.Header.Del("Mcp-Method")
	rec := serve(t, testHandler(t, nil), req)
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), `"code":-32020`) ||
		!strings.Contains(rec.Body.String(), "protocol mirror headers do not match request") {
		t.Fatalf("notification without Mcp-Method = %d %q, want 400 -32020", rec.Code, rec.Body.String())
	}
}

func TestInitializeIsRefusedBeforeTheSDK(t *testing.T) {
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "initialize", "", modernBody(1, "initialize", "", ""))
	rec := serve(t, testHandler(t, nil), req)
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Body.String(), `"code":-32601`) {
		t.Fatalf("initialize = %d %q, want 404 -32601", rec.Code, rec.Body.String())
	}
}

func TestCancellationReachesRegisteredOperation(t *testing.T) {
	registry := NewRegistry()
	started := make(chan struct{})
	cancelled := make(chan struct{})
	err := Register(registry, ToolSpec{
		Name: "wait", Description: "Wait for cancellation.", ServiceOperation: "service.Keys.List",
		Contract: testContract(t, "wait"), AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
	}, func(ctx context.Context, _ Bearer, _ echoInput) (echoOutput, error) {
		close(started)
		<-ctx.Done()
		close(cancelled)
		return echoOutput{}, ctx.Err()
	})
	if err != nil {
		t.Fatal(err)
	}
	h := testHandler(t, registry)
	ctx, cancel := context.WithCancel(context.Background())
	req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "wait", modernBody(1, "tools/call", "wait", `{"value":"x"}`)).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer token")
	done := make(chan struct{})
	go func() {
		serve(t, h, req)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(time.Second):
		t.Fatal("operation did not start")
	}
	cancel()
	select {
	case <-cancelled:
	case <-time.After(time.Second):
		t.Fatal("request cancellation did not reach operation")
	}
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("cancelled request did not return")
	}
}

func TestSuccessiveRequestsCanAlternateReplicas(t *testing.T) {
	registryA, seenA := testRegistry(t, "echo")
	registryB, seenB := testRegistry(t, "echo")
	replicas := []http.Handler{testHandler(t, registryA), testHandler(t, registryB)}
	seen := []<-chan string{seenA, seenB}
	for i, replica := range replicas {
		req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", modernBody(i+1, "tools/call", "echo", `{"value":"ok"}`))
		req.Header.Set("Authorization", "Bearer token")
		rec := serve(t, replica, req)
		if rec.Code != http.StatusOK || rec.Header().Get("Mcp-Session-Id") != "" {
			t.Fatalf("replica %d = %d session %q", i, rec.Code, rec.Header().Get("Mcp-Session-Id"))
		}
		<-seen[i]
	}
}

func TestBearerFormattingAlwaysRedacts(t *testing.T) {
	b := newBearer("CANARY-TOKEN")
	for _, formatted := range []string{b.String(), fmt.Sprintf("%v", b), fmt.Sprintf("%#v", b)} {
		if strings.Contains(formatted, "CANARY-TOKEN") {
			t.Fatalf("bearer formatting leaked: %q", formatted)
		}
	}
}

// DEC-24 E-23 at the /mcp boundary: the tool's context carries the channel the
// request arrived on.
func TestMCPClassifiesTheAdminChannel(t *testing.T) {
	for name, test := range map[string]struct {
		peer                    string
		loopbackIsHost          bool
		wantPublic, wantRefused bool
	}{
		"remote peer":       {"192.0.2.10:4000", false, true, true},
		"loopback":          {"127.0.0.1:4000", false, true, true},
		"opted-in loopback": {"127.0.0.1:4000", true, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			registry := NewRegistry()
			var public, refused, called bool
			if err := Register(registry, ToolSpec{
				Name: "echo", Description: "Read one test value.",
				ServiceOperation: "service.Keys.List", Contract: testContract(t, "echo"),
				AuditDisposition: AuditDispositionNone, SecretPolicy: SecretPolicyNoSecretMaterial,
			}, func(ctx context.Context, _ Bearer, input echoInput) (echoOutput, error) {
				public, refused = localsocket.Public(ctx)
				called = true
				return echoOutput{Value: input.Value}, nil
			}); err != nil {
				t.Fatal(err)
			}
			h, err := New(Options{
				Registry: registry, ExternalOrigin: "https://hikyo.example.com", Version: "v-test",
				CursorSealer: testCursorSealer, RefusePublicAdmin: true, LoopbackIsHost: test.loopbackIsHost,
			})
			if err != nil {
				t.Fatal(err)
			}
			req := request(http.MethodPost, "https://hikyo.example.com/mcp", "tools/call", "echo", modernBody(1, "tools/call", "echo", `{"value":"x"}`))
			req.RemoteAddr = test.peer
			req.Header.Set("Authorization", "Bearer test-token")
			rec := serve(t, h, req)
			if !called {
				t.Fatalf("tool not reached: %d %s", rec.Code, rec.Body.String())
			}
			if public != test.wantPublic || refused != test.wantRefused {
				t.Fatalf("public=%v refused=%v", public, refused)
			}
		})
	}
}

func TestRequestIDLengthIsBounded(t *testing.T) {
	registry, seen := testRegistry(t, "echo")
	h := testHandler(t, registry)
	for length, want := range map[int]int{MaxRequestIDBytes: http.StatusOK, MaxRequestIDBytes + 1: http.StatusBadRequest} {
		id := `"` + strings.Repeat("a", length-2) + `"`
		body := bytes.Replace(modernBody(1, "tools/call", "echo", `{"value":"x"}`), []byte(`"id":1,`), []byte(`"id":`+id+`,`), 1)
		req := request(http.MethodPost, "https://hikyo.example.com"+Path, "tools/call", "echo", body)
		req.Header.Set("Authorization", "Bearer token")
		rec := serve(t, h, req)
		if rec.Code != want || strings.Contains(rec.Body.String(), id) != (want == http.StatusOK) {
			t.Fatalf("id of %d bytes: status %d, body %.200q", length, rec.Code, rec.Body.String())
		}
	}
	if len(seen) != 1 {
		t.Fatalf("tool ran %d times, want 1", len(seen))
	}
}

func TestUnadmittedToolResponseIsBounded(t *testing.T) {
	registry, _ := testRegistry(t, "echo")
	h := testHandler(t, registry)
	long := strings.Repeat("a", 64<<10)
	for name, call := range map[string]struct{ tool, arguments string }{
		"rejected arguments": {"echo", `{"` + long + `":1}`},
		"unknown tool":       {long[:8<<10], `{}`},
	} {
		req := request(http.MethodPost, "https://hikyo.example.com"+Path, "tools/call", call.tool,
			modernBody(1, "tools/call", call.tool, call.arguments))
		req.Header.Set("Authorization", "Bearer token")
		rec := serve(t, h, req)
		if rec.Code != http.StatusBadRequest || rec.Body.Len() > MaxUnadmittedResponseBytes {
			t.Fatalf("%s: status %d with %d bytes", name, rec.Code, rec.Body.Len())
		}
	}
}

func TestLeaseHandedOverAfterTheResponseReleasesAtOnce(t *testing.T) {
	released := 0
	release := func() error { released++; return nil }
	early := &callState{}
	early.handOver("key.list", release)
	if released != 0 {
		t.Fatal("lease released before the response was written")
	}
	early.finish()
	early.finish()
	late := &callState{}
	late.finish()
	late.handOver("key.list", release)
	if released != 2 {
		t.Fatalf("released %d leases, want 2", released)
	}
}
